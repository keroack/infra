package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

// SDKCacheTool names the SDK whose incremental caches a tool project keeps outside it:
// dart, or flutter, which embeds dart's SDK and adds its own caches.
type SDKCacheTool string

const (
	SDKDart    SDKCacheTool = "dart"
	SDKFlutter SDKCacheTool = "flutter"
)

// SDKRuntime is the identity a workspace's SDK caches are keyed by: the registered SDK
// build (its tool and pin), the catalog whose pin installed it, and the runner that runs
// it. Runner names the path view the caches' embedded paths take: empty on the host, an act
// runtime key (act.RuntimeKey) in a container, so the same physical SDK under another view
// keeps another runtime's caches. Carry these facts from where they are registered across
// any translation; never infer them from path strings, which a mount can make equal for
// different directories.
type SDKRuntime struct {
	Tool    SDKCacheTool
	Version string
	Catalog string
	Runner  string
}

// SDKWorkspace is a tool project's directory: a project's root, a component's own
// directory, or one checkout's linked worktree, each keeping its own caches. Its identity
// is the canonical physical directory, so a path through symlinks names the directory it
// resolves to.
type SDKWorkspace struct {
	Dir string
}

// SDKCacheBinding is one fixed cache leaf and the admitted external directory it binds to:
// the leaf, named from the workspace root, and the target an alias of the leaf resolves to.
type SDKCacheBinding struct {
	Leaf    string `json:"leaf"`
	Purpose string `json:"purpose"`
	Target  string `json:"target"`
}

// sdkBuildDirLeaf prefixes the table's leaves that live under the Flutter build tree,
// resolved against the effective build directory.
const sdkBuildDirLeaf = "<build-dir>/"

// sdkCacheLeaves is the one binding table: the fixed Dart/Flutter leaves a tool project
// may keep outside itself, and the purpose directory each binds to beneath its own tree.
// Unlisted leaves stay in the checkout.
type sdkCacheLeaf struct {
	// flutterOnly marks the leaves only a Flutter project writes; every other leaf serves
	// both tools, since Flutter embeds Dart's SDK.
	flutterOnly   bool
	leaf, purpose string
}

var sdkCacheLeaves = []sdkCacheLeaf{
	{leaf: ".dart_tool/test", purpose: "test"},
	// Only pub's executable snapshots bind; the workspace's resolution records stay local.
	{leaf: ".dart_tool/pub/bin", purpose: "pub-bin"},
	{leaf: ".dart_tool/hooks_runner", purpose: "hooks-runner"},
	{flutterOnly: true, leaf: ".dart_tool/flutter_build", purpose: "flutter-build"},
	{flutterOnly: true, leaf: sdkBuildDirLeaf + "test_cache", purpose: "flutter-test-cache"},
	// Each native build tree binds whole, one purpose per platform, so the tree's logical
	// product paths keep resolving through its alias.
	{flutterOnly: true, leaf: sdkBuildDirLeaf + "linux", purpose: "native-linux"},
	{flutterOnly: true, leaf: sdkBuildDirLeaf + "windows", purpose: "native-windows"},
	{flutterOnly: true, leaf: sdkBuildDirLeaf + "macos", purpose: "native-macos"},
	{flutterOnly: true, leaf: sdkBuildDirLeaf + "ios", purpose: "native-ios"},
}

// PlanSDKCaches resolves the leaves the workspace's SDK writes beneath the generated
// family's resolved directory, as
// <family>/runtimes/<runtime>/workspaces/<workspace>/<purpose>. It reads and writes
// nothing; ValidateSDKCaches and PrepareSDKCaches enforce the targets against the
// workspace. buildDir is Flutter's effective build directory, "build" when empty, an
// existing setting the caller preserves and never rewrites.
func PlanSDKCaches(family string, workspace SDKWorkspace, runtime SDKRuntime, buildDir string) ([]SDKCacheBinding, error) {
	root, err := sdkFamilyDir(family)
	if err != nil {
		return nil, err
	}
	dir, err := workspace.physical()
	if err != nil {
		return nil, err
	}
	if runtime.Tool != SDKDart && runtime.Tool != SDKFlutter {
		return nil, fmt.Errorf("SDK caches key a dart or flutter runtime: %s", runtime.Tool)
	}
	if runtime.Version == "" {
		return nil, fmt.Errorf("SDK caches key a runtime by its registered pin")
	}
	if buildDir == "" {
		buildDir = "build"
	}
	if err := sdkInsideDir(buildDir); err != nil {
		return nil, fmt.Errorf("the effective build directory: %w", err)
	}
	base := filepath.Join(root, "runtimes", sdkRuntimeKey(runtime), "workspaces", sdkWorkspaceKey(dir))
	bindings := make([]SDKCacheBinding, 0, len(sdkCacheLeaves))
	for _, leaf := range sdkCacheLeaves {
		if leaf.flutterOnly && runtime.Tool == SDKDart {
			continue
		}
		name := leaf.leaf
		if rest, ok := strings.CutPrefix(name, sdkBuildDirLeaf); ok {
			name = path.Join(buildDir, rest)
		}
		bindings = append(bindings, SDKCacheBinding{Leaf: name, Purpose: leaf.purpose, Target: filepath.Join(base, leaf.purpose)})
	}
	return bindings, nil
}

// SDKCacheLock is the file an invocation serializes SDK cache changes through, per
// workspace, beneath the family but outside every runtime's tree and cache entry, so
// runtime changes and collection leave it. Open it as a regular file and hold an exclusive
// fcntl lock (posixlock) from before preparation until the SDK has exited; managed clean
// takes the same lock before invalidating the workspace's owned entries.
func SDKCacheLock(family string, workspace SDKWorkspace) (string, error) {
	root, err := sdkFamilyDir(family)
	if err != nil {
		return "", err
	}
	dir, err := workspace.physical()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "sdk-cache-locks", sdkWorkspaceKey(dir)+".lock"), nil
}

// ValidateSDKCaches fails closed unless every binding is already prepared: each leaf an
// alias resolving to exactly its admitted target, and every target a physically external
// directory, outside the workspace and its Git metadata by the config family admission. It
// reads only, through the host platform's directory-link adapter.
func ValidateSDKCaches(workspace SDKWorkspace, bindings []SDKCacheBinding) error {
	links, err := sdkCacheAdapter(runtime.GOOS)
	if err != nil {
		return err
	}
	dir, leaves, err := sdkBindingRoots(workspace, bindings)
	if err != nil {
		return err
	}
	if err := config.AdmitCachePaths(sdkTargets(bindings), dir); err != nil {
		return err
	}
	for _, binding := range bindings {
		if err := sdkTargetDirectory(binding.Target); err != nil {
			return err
		}
		bound, err := sdkBoundState(links, leaves[binding.Leaf], binding.Target)
		if err != nil {
			return err
		}
		if !bound {
			return fmt.Errorf("SDK caches are not prepared: %s is missing", leaves[binding.Leaf])
		}
	}
	return nil
}

// sdkFamilyDir requires the generated family's resolved directory: the one input whose
// admission already placed it outside every checkout.
func sdkFamilyDir(family string) (string, error) {
	if family == "" || !filepath.IsAbs(family) || filepath.Clean(family) != family {
		return "", fmt.Errorf("the generated family's resolved directory is required: %s", family)
	}
	return family, nil
}

// physical resolves the workspace to its canonical physical directory, which is its
// identity.
func (ws SDKWorkspace) physical() (string, error) {
	if ws.Dir == "" {
		return "", fmt.Errorf("an SDK workspace needs its tool project's directory")
	}
	absolute, err := filepath.Abs(ws.Dir)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("SDK workspace must be an existing directory: %w", err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("SDK workspace must be an existing directory: %s", ws.Dir)
	}
	return dir, nil
}

// sdkWorkspaceKey and sdkRuntimeKey derive the layout's two keys, each 16 hex digits, so
// equal facts name equal directories and any differing fact separates caches that must
// not mix.
func sdkWorkspaceKey(dir string) string { return sdkKey("keroack-sdk-workspace\x00" + dir) }
func sdkRuntimeKey(rt SDKRuntime) string {
	return sdkKey("keroack-sdk-runtime\x00" + string(rt.Tool) + "\x00" + rt.Version + "\x00" + rt.Catalog + "\x00" + rt.Runner)
}

func sdkKey(facts string) string {
	sum := sha256.Sum256([]byte(facts))
	return hex.EncodeToString(sum[:8])
}

// sdkInsideDir accepts a slash directory that names a place inside the tool project.
func sdkInsideDir(dir string) error {
	if dir == "" || path.IsAbs(dir) || strings.HasPrefix(path.Clean(dir), "..") || path.Clean(dir) != dir || path.Clean(dir) == "." {
		return fmt.Errorf("%q is not a directory inside the tool project", dir)
	}
	return nil
}

// sdkBindingRoots validates the bindings' shapes — a leaf naming a place inside the
// workspace, a one-segment purpose, an absolute clean target, none repeated — and returns
// the workspace's physical directory with each leaf's absolute path.
func sdkBindingRoots(workspace SDKWorkspace, bindings []SDKCacheBinding) (string, map[string]string, error) {
	dir, err := workspace.physical()
	if err != nil {
		return "", nil, err
	}
	if len(bindings) == 0 {
		return "", nil, fmt.Errorf("SDK caches need at least one binding")
	}
	leaves := make(map[string]string, len(bindings))
	purposes := map[string]bool{}
	targets := map[string]bool{}
	for _, binding := range bindings {
		if !fs.ValidPath(binding.Leaf) || binding.Leaf == "." {
			return "", nil, fmt.Errorf("binding leaf must name a path inside the tool project: %q", binding.Leaf)
		}
		if binding.Purpose == "" || strings.ContainsAny(binding.Purpose, "/\\") || binding.Purpose == "." || binding.Purpose == ".." {
			return "", nil, fmt.Errorf("binding purpose must be one path segment: %q", binding.Purpose)
		}
		if !filepath.IsAbs(binding.Target) || filepath.Clean(binding.Target) != binding.Target {
			return "", nil, fmt.Errorf("binding target must be an absolute clean path: %q", binding.Target)
		}
		if _, repeated := leaves[binding.Leaf]; repeated || purposes[binding.Purpose] || targets[binding.Target] {
			return "", nil, fmt.Errorf("binding leaf, purpose and target must each name one cache: %q", binding.Leaf)
		}
		leaves[binding.Leaf] = filepath.Join(dir, filepath.FromSlash(binding.Leaf))
		purposes[binding.Purpose] = true
		targets[binding.Target] = true
	}
	return dir, leaves, nil
}

// sdkTargets are the bindings' external directories, in binding order.
func sdkTargets(bindings []SDKCacheBinding) []string {
	targets := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		targets = append(targets, binding.Target)
	}
	return targets
}

// sdkBoundState reports whether leaf is an alias resolving to exactly the admitted target,
// proven an alias by the platform's directory-link adapter. An absent leaf is not an error;
// everything else about an existing leaf — an ordinary file or directory, a dangling,
// cyclic or foreign link, on Windows a reparse point the adapter does not own — refuses,
// naming the conflicting path. An existing link is accepted only by the directory it
// resolves to, never by its spelling.
func sdkBoundState(links sdkLinkAdapter, leaf, target string) (bool, error) {
	info, err := os.Lstat(leaf)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !links.isLink(info) {
		return false, fmt.Errorf("%s is occupied by a path that is not the expected alias", leaf)
	}
	if err := links.checkLink(leaf); err != nil {
		return false, err
	}
	return sdkResolvesTo(leaf, target)
}

// sdkResolvesTo requires the alias leaf to resolve to exactly the physical directory
// target: a dangling, cyclic, escaping or retargeted alias refuses, naming the leaf.
func sdkResolvesTo(leaf, target string) (bool, error) {
	resolved, err := os.Stat(leaf)
	if err != nil {
		return false, fmt.Errorf("%s does not resolve to its admitted target: %w", leaf, err)
	}
	aim, err := os.Stat(target)
	if err != nil {
		return false, fmt.Errorf("%s's admitted target is unavailable: %w", leaf, err)
	}
	if !resolved.IsDir() || !os.SameFile(resolved, aim) {
		return false, fmt.Errorf("%s must resolve to its admitted target %s", leaf, target)
	}
	return true, nil
}

// sdkTargetDirectory refuses a target that exists as anything but a real directory: an
// alias must never hand the SDK a link's or a file's place.
func sdkTargetDirectory(target string) error {
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("admitted target exists but is not a real directory: %s", target)
	}
	return nil
}
