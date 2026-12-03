package project

import (
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
)

// An SDK cache fixture: a tool project beside the generated family's external directory,
// with the runtime a pinned catalog registers.
type sdkFixture struct {
	workspace string
	family    string
	runtime   SDKRuntime
}

func sdkWorkspaceDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sdkGeneratedFamilyDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "generated")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSDKFixture(t *testing.T) sdkFixture {
	t.Helper()
	return sdkFixture{workspace: sdkWorkspaceDir(t), family: sdkGeneratedFamilyDir(t),
		runtime: SDKRuntime{Tool: SDKFlutter, Version: "3.47.8", Catalog: "0123456789abcdef"}}
}

func (f sdkFixture) plan(t *testing.T, buildDir string) []SDKCacheBinding {
	t.Helper()
	bindings, err := PlanSDKCaches(f.family, SDKWorkspace{Dir: f.workspace}, f.runtime, buildDir)
	if err != nil {
		t.Fatal(err)
	}
	return bindings
}

func sdkGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

// sdkBound asserts the leaf is an alias resolving to exactly the admitted
// target, an alias by the host platform's own judgment: a junction's pinned-Go
// mode is ModeIrregular, not ModeSymlink.
func sdkBound(t *testing.T, leaf, target string) {
	t.Helper()
	links, err := sdkCacheAdapter(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(leaf)
	if err != nil {
		t.Fatalf("leaf %s: %v", leaf, err)
	}
	if !links.isLink(info) {
		t.Fatalf("leaf %s is not an alias", leaf)
	}
	if text, err := os.Readlink(leaf); err != nil || text != target {
		t.Fatalf("leaf %s reads %s (%v), want %s", leaf, text, err, target)
	}
	resolved, err := os.Stat(leaf)
	if err != nil || !resolved.IsDir() {
		t.Fatalf("leaf %s does not resolve to a directory (%v)", leaf, err)
	}
	aim, err := os.Stat(target)
	if err != nil || !aim.IsDir() || !os.SameFile(resolved, aim) {
		t.Fatalf("leaf %s does not resolve to its target %s", leaf, target)
	}
}

func sdkLeavesOf(bindings []SDKCacheBinding) []string {
	leaves := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		leaves = append(leaves, binding.Leaf)
	}
	return leaves
}

func TestSDKCachePlanBindsTheFixedLeavesOutsideTheToolProject(t *testing.T) {
	workspace := sdkWorkspaceDir(t)
	dart, err := PlanSDKCaches(sdkGeneratedFamilyDir(t), SDKWorkspace{Dir: workspace}, SDKRuntime{Tool: SDKDart, Version: "3.13.7"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if leaves := sdkLeavesOf(dart); !slices.Equal(leaves, []string{".dart_tool/test", ".dart_tool/pub/bin", ".dart_tool/hooks_runner"}) {
		t.Errorf("a dart tool project binds exactly its three fixed leaves: %v", leaves)
	}
	family := sdkGeneratedFamilyDir(t)
	runtime := SDKRuntime{Tool: SDKFlutter, Version: "3.47.8"}
	flutter, err := PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	if leaves := sdkLeavesOf(flutter); !slices.Equal(leaves, []string{
		".dart_tool/test", ".dart_tool/pub/bin", ".dart_tool/hooks_runner", ".dart_tool/flutter_build",
		"build/test_cache", "build/linux", "build/windows", "build/macos", "build/ios"}) {
		t.Errorf("a flutter tool project binds exactly its nine fixed leaves: %v", leaves)
	}
	physical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(family, "runtimes", sdkRuntimeKey(runtime), "workspaces", sdkWorkspaceKey(physical))
	for _, binding := range flutter {
		if want := filepath.Join(base, binding.Purpose); binding.Target != want {
			t.Errorf("%s binds %s, want %s", binding.Leaf, binding.Target, want)
		}
	}
	again, err := PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, runtime, "")
	if err != nil || !reflect.DeepEqual(flutter, again) {
		t.Errorf("the same facts plan the same bindings twice: %v %v", err, again)
	}
	moved, err := PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, runtime, "out/x")
	if err != nil {
		t.Fatal(err)
	}
	if moved[4].Leaf != "out/x/test_cache" || moved[4].Target != flutter[4].Target {
		t.Errorf("an effective build directory moves the leaf, not the target: %+v", moved[4])
	}
}

// A flutter tool project binds each of its four native build trees beneath the same
// runtime/workspace namespace, one stable distinct purpose each.
func TestSDKCachePlanBindsFlutterNativeBuildTrees(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	physical, err := filepath.EvalSymlinks(fixture.workspace)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(fixture.family, "runtimes", sdkRuntimeKey(fixture.runtime),
		"workspaces", sdkWorkspaceKey(physical))
	byLeaf := map[string]SDKCacheBinding{}
	for _, binding := range bindings {
		byLeaf[binding.Leaf] = binding
	}
	targets := map[string]bool{}
	for _, platform := range []string{"linux", "windows", "macos", "ios"} {
		binding, bound := byLeaf["build/"+platform]
		if !bound {
			t.Fatalf("a flutter tool project does not bind its %s build tree", platform)
		}
		if binding.Purpose != "native-"+platform {
			t.Errorf("the %s tree binds purpose %q, want %q", platform, binding.Purpose, "native-"+platform)
		}
		if want := filepath.Join(base, binding.Purpose); binding.Target != want {
			t.Errorf("the %s tree binds %s, want %s", platform, binding.Target, want)
		}
		if targets[binding.Target] {
			t.Errorf("the %s tree shares another binding's target: %s", platform, binding.Target)
		}
		targets[binding.Target] = true
	}
}

// An effective build directory moves every build-tree leaf, spaces included, without
// writing anything or touching the runtime/workspace targets the family already holds.
func TestSDKCachePlanMovesBuildTreeLeavesWithTheEffectiveBuildDirectory(t *testing.T) {
	fixture := newSDKFixture(t)
	defaults := fixture.plan(t, "")
	for _, buildDir := range []string{"out/x", "build dir"} {
		moved, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, fixture.runtime, buildDir)
		if err != nil {
			t.Fatalf("%q: %v", buildDir, err)
		}
		if len(moved) != len(defaults) {
			t.Fatalf("%q plans %d bindings, want %d", buildDir, len(moved), len(defaults))
		}
		byPurpose := map[string]SDKCacheBinding{}
		for _, binding := range moved {
			byPurpose[binding.Purpose] = binding
		}
		for _, platform := range []string{"linux", "windows", "macos", "ios"} {
			if binding := byPurpose["native-"+platform]; binding.Leaf != path.Join(buildDir, platform) {
				t.Errorf("%q binds the %s tree at %q, want %q", buildDir, platform, binding.Leaf, path.Join(buildDir, platform))
			}
		}
		for index := range moved {
			if moved[index].Purpose != defaults[index].Purpose || moved[index].Target != defaults[index].Target {
				t.Errorf("%q moves %s's target to %s", buildDir, moved[index].Purpose, moved[index].Target)
			}
		}
	}
	for _, created := range []string{"build", "out", "build dir", ".dart_tool"} {
		if _, err := os.Lstat(filepath.Join(fixture.workspace, created)); !os.IsNotExist(err) {
			t.Errorf("planning created %s in the workspace", created)
		}
	}
	if entries, err := os.ReadDir(fixture.family); err != nil || len(entries) != 0 {
		t.Errorf("planning wrote beneath the family: %d entries (%v)", len(entries), err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	spaces, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, fixture.runtime, "build dir")
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, spaces); err != nil {
		t.Fatal(err)
	}
	product := filepath.Join(fixture.workspace, "build dir", "macos", "Build", "Products", "Release", "app.app")
	if err := os.MkdirAll(filepath.Dir(product), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("product"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, binding := range spaces {
		if binding.Purpose != "native-macos" {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(binding.Target, "Build", "Products", "Release", "app.app"))
		if readErr != nil || string(data) != "product" {
			t.Errorf("a product written through a spaced build directory is not in the external tree: %v", readErr)
		}
	}
}

func TestSDKCachePlanRefusesUnsafeInputs(t *testing.T) {
	family, workspace := sdkGeneratedFamilyDir(t), sdkWorkspaceDir(t)
	dart := SDKRuntime{Tool: SDKDart, Version: "1"}
	for name, plan := range map[string]func() ([]SDKCacheBinding, error){
		"unknown tool": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, SDKRuntime{Tool: "swift", Version: "1"}, "")
		},
		"unpinned runtime": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, SDKRuntime{Tool: SDKDart}, "")
		},
		"escaping build directory": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, dart, "../out")
		},
		"absolute build directory": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, dart, "/out")
		},
		"root build directory": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: workspace}, dart, ".")
		},
		"relative family": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches("cache/generated", SDKWorkspace{Dir: workspace}, dart, "")
		},
		"unclean family": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family+string(filepath.Separator), SDKWorkspace{Dir: workspace}, dart, "")
		},
		"missing workspace": func() ([]SDKCacheBinding, error) {
			return PlanSDKCaches(family, SDKWorkspace{Dir: filepath.Join(t.TempDir(), "absent")}, dart, "")
		},
	} {
		if bindings, err := plan(); err == nil {
			t.Errorf("%s plans %+v", name, bindings)
		}
	}
}

func TestSDKCachePlanSeparatesProjectsComponentsAndWorktrees(t *testing.T) {
	fixture := newSDKFixture(t)
	component := filepath.Join(fixture.workspace, "app")
	if err := os.MkdirAll(component, 0o755); err != nil {
		t.Fatal(err)
	}
	sdkGit(t, fixture.workspace, "init", "-q")
	sdkGit(t, fixture.workspace, "-c", "user.name=t", "-c", "user.email=t@invalid", "commit", "-q", "--allow-empty", "-m", "init")
	worktree := filepath.Join(t.TempDir(), "worktree")
	sdkGit(t, fixture.workspace, "worktree", "add", "-q", "--detach", worktree)

	project := fixture.plan(t, "")
	componentPlan, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: component}, fixture.runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	worktreePlan, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: worktree}, fixture.runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []struct {
		name     string
		bindings []SDKCacheBinding
	}{{"component", componentPlan}, {"worktree", worktreePlan}} {
		if slices.Equal(sdkTargets(project), sdkTargets(other.bindings)) {
			t.Errorf("a %s shares its project's caches", other.name)
		}
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(fixture.workspace, linked); err != nil {
		t.Fatal(err)
	}
	through, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: linked}, fixture.runtime, "")
	if err != nil || !reflect.DeepEqual(project, through) {
		t.Errorf("a path through a link names the workspace it resolves to: %v %v", err, through)
	}
}

func TestSDKCachePlanSeparatesSDKRuntimesAndPathViews(t *testing.T) {
	fixture := newSDKFixture(t)
	base := fixture.plan(t, "")
	for _, changed := range []SDKRuntime{
		{Tool: SDKFlutter, Version: "3.47.9", Catalog: fixture.runtime.Catalog},
		{Tool: SDKFlutter, Version: fixture.runtime.Version, Catalog: "fedcba9876543210"},
		{Tool: SDKFlutter, Version: fixture.runtime.Version, Catalog: fixture.runtime.Catalog, Runner: "0123456789abcdef"},
		{Tool: SDKDart, Version: fixture.runtime.Version, Catalog: fixture.runtime.Catalog},
	} {
		variant, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, changed, "")
		if err != nil {
			t.Fatal(err)
		}
		if slices.Equal(sdkTargets(base), sdkTargets(variant)) {
			t.Errorf("runtime %+v shares another runtime's caches", changed)
		}
	}
	host, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace},
		SDKRuntime{Tool: SDKDart, Version: fixture.runtime.Version}, "")
	if err != nil {
		t.Fatal(err)
	}
	container, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace},
		SDKRuntime{Tool: SDKDart, Version: fixture.runtime.Version, Runner: "0123456789abcdef"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(sdkTargets(host), sdkTargets(container)) {
		t.Error("the host and a container share one path view's caches")
	}
}

func TestSDKCachePlansFollowTheConfiguredGeneratedFamily(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path separators in the configured override")
	}
	workspace := sdkWorkspaceDir(t)
	home := t.TempDir()
	facts := config.Facts{Platform: "linux-x64", Home: home, XDGConfigHome: filepath.Join(home, "config"),
		XDGCacheHome: filepath.Join(home, "cache"), Checkouts: []string{workspace}, Getenv: func(string) string { return "" }}
	generated := slices.IndexFunc(config.Families, func(family config.Family) bool { return family.Name == "generated" })
	if generated < 0 {
		t.Fatal("the generated family is registered")
	}
	defaulted, err := config.Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := defaulted.Family(config.Families[generated], config.Locations{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(facts.XDGCacheHome, "keroack", "generated"); resolved.Path != want {
		t.Fatalf("the generated family defaults beneath the cache root: %s", resolved.Path)
	}
	override := filepath.Join(t.TempDir(), "elsewhere", "generated")
	configured, err := config.Load(facts, []string{"cache.generated.path=" + override})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = configured.Family(config.Families[generated], config.Locations{})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Path != override {
		t.Fatalf("the configured family override wins: %s", resolved.Path)
	}
	bindings, err := PlanSDKCaches(resolved.Path, SDKWorkspace{Dir: workspace}, newSDKFixture(t).runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range bindings {
		if !strings.HasPrefix(binding.Target, override+string(filepath.Separator)) {
			t.Errorf("%s binds outside the configured family: %s", binding.Leaf, binding.Target)
		}
	}
}

func TestPrepareSDKCachesCreatesAdmittedTargetsAndAliases(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	for _, binding := range bindings {
		sdkBound(t, filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf)), binding.Target)
		info, err := os.Lstat(binding.Target)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("target %s is not a real directory (%v)", binding.Target, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(fixture.workspace, ".dart_tool"))
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"flutter_build", "hooks_runner", "pub", "test"}) {
		t.Errorf("only the fixed leaves and their parent enter .dart_tool, got %v (%v)", names, err)
	}
	entries, err = os.ReadDir(filepath.Join(fixture.workspace, "build"))
	names = make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"ios", "linux", "macos", "test_cache", "windows"}) {
		t.Errorf("only the fixed leaves and their parent enter the build tree, got %v (%v)", names, err)
	}
	if err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
}

// Preparing binds each native build tree whole, outside the checkout and its Git metadata:
// representative nested intermediate and product files written through a tree's logical
// path land in the external tree and stay readable where the SDK contracts them.
func TestPrepareSDKCachesBindsWholeNativeBuildTrees(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the POSIX preparation adapter")
	}
	fixture := newSDKFixture(t)
	sdkGit(t, fixture.workspace, "init", "-q")
	bindings := fixture.plan(t, "")
	byLeaf := map[string]SDKCacheBinding{}
	for _, binding := range bindings {
		byLeaf[binding.Leaf] = binding
	}
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(fixture.workspace, ".git")
	for _, tree := range []struct{ platform, intermediate, product string }{
		{"linux", "x64/release/obj/main.o", "x64/release/bundle/app"},
		{"windows", "x64/release/obj/main.obj", "x64/runner/Release/app.exe"},
		{"macos", "Build/Intermediates.noindex/app.build/main.o", "Build/Products/Release/app.app"},
		{"ios", "Release-iphoneos/app.build/main.o", "Release-iphoneos/app.app"},
	} {
		binding := byLeaf["build/"+tree.platform]
		logical := filepath.Join(fixture.workspace, "build", tree.platform)
		sdkBound(t, logical, binding.Target)
		for _, outside := range []string{fixture.workspace, git} {
			if strings.HasPrefix(binding.Target, outside+string(filepath.Separator)) {
				t.Errorf("the %s tree's target sits inside the checkout's %s: %s", tree.platform, outside, binding.Target)
			}
		}
		for _, name := range []string{tree.intermediate, tree.product} {
			file := filepath.Join(logical, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(tree.platform+" "+name), 0o644); err != nil {
				t.Fatal(err)
			}
			data, readErr := os.ReadFile(filepath.Join(binding.Target, filepath.FromSlash(name)))
			if readErr != nil || string(data) != tree.platform+" "+name {
				t.Errorf("the %s tree's %s is not in the external tree: %v", tree.platform, name, readErr)
			}
			if data, readErr := os.ReadFile(file); readErr != nil || string(data) != tree.platform+" "+name {
				t.Errorf("the %s tree's %s is not readable at its logical path: %v", tree.platform, name, readErr)
			}
		}
	}
	if err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
}

func TestPreparingTwiceReusesTheIdenticalAlias(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	var before []os.FileInfo
	for _, binding := range bindings {
		info, err := os.Lstat(filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf)))
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, info)
	}
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	for index, binding := range bindings {
		leaf := filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf))
		info, err := os.Lstat(leaf)
		if err != nil || !info.ModTime().Equal(before[index].ModTime()) {
			t.Errorf("preparing again republished %s", leaf)
		}
		sdkBound(t, leaf, binding.Target)
	}
}

func TestValidateSDKCachesFailsClosedWithoutPreparation(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
	if err == nil || !strings.Contains(err.Error(), "not prepared") {
		t.Fatalf("validation without preparation succeeds: %v", err)
	}
	if entries, readErr := os.ReadDir(fixture.family); readErr != nil || len(entries) != 0 {
		t.Errorf("validation wrote beneath the family: %d entries (%v)", len(entries), readErr)
	}
	if _, readErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(readErr) {
		t.Error("validation wrote into the workspace")
	}
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	occupied := filepath.Join(fixture.workspace, ".dart_tool", "test")
	if err := os.Remove(occupied); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(occupied, []byte("foreign"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err == nil || !strings.Contains(err.Error(), occupied) {
		t.Fatalf("validation accepts a foreign occupant: %v", err)
	}
	if data, readErr := os.ReadFile(occupied); readErr != nil || string(data) != "foreign" {
		t.Errorf("validation disturbed the foreign occupant: %q %v", data, readErr)
	}
}

func TestValidateSDKCachesRefusesATargetThatIsNotARealDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plants a POSIX target symlink")
	}
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings); err != nil {
		t.Fatal(err)
	}
	victim := bindings[0].Target
	elsewhere := filepath.Join(fixture.family, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, victim); err != nil {
		t.Fatal(err)
	}
	err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
	if err == nil || !strings.Contains(err.Error(), victim) {
		t.Fatalf("validation accepts a target that is not a real directory: %v", err)
	}
}

func TestPrepareSDKCachesRefusesForeignOccupantsBeforeCreating(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plants POSIX symlink occupants")
	}
	elsewhere := t.TempDir()
	for name, plant := range map[string]func(*sdkFixture){
		"an occupied directory": func(f *sdkFixture) {
			leaf := filepath.Join(f.workspace, ".dart_tool", "test")
			os.MkdirAll(leaf, 0o755)
			os.WriteFile(filepath.Join(leaf, "kept"), []byte("bytes"), 0o644)
		},
		"an occupied file": func(f *sdkFixture) {
			os.MkdirAll(filepath.Join(f.workspace, ".dart_tool"), 0o755)
			os.WriteFile(filepath.Join(f.workspace, ".dart_tool", "test"), []byte("bytes"), 0o644)
		},
		"a foreign alias": func(f *sdkFixture) {
			os.MkdirAll(filepath.Join(f.workspace, ".dart_tool"), 0o755)
			os.Symlink(elsewhere, filepath.Join(f.workspace, ".dart_tool", "test"))
		},
		"a dangling alias": func(f *sdkFixture) {
			os.MkdirAll(filepath.Join(f.workspace, ".dart_tool"), 0o755)
			os.Symlink(filepath.Join(elsewhere, "absent"), filepath.Join(f.workspace, ".dart_tool", "test"))
		},
		"an alias cycle": func(f *sdkFixture) {
			dart := filepath.Join(f.workspace, ".dart_tool")
			os.MkdirAll(dart, 0o755)
			os.Symlink(filepath.Join(dart, "pub"), filepath.Join(dart, "test"))
			os.Symlink(filepath.Join(dart, "test"), filepath.Join(dart, "pub"))
		},
		"a family inside the checkout": func(f *sdkFixture) {
			f.family = filepath.Join(f.workspace, "generated")
		},
		"a family inside Git metadata": func(f *sdkFixture) {
			sdkGit(t, f.workspace, "init", "-q")
			f.family = filepath.Join(f.workspace, ".git", "generated")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newSDKFixture(t)
			plant(&fixture)
			bindings, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, fixture.runtime, "")
			if err != nil {
				t.Fatal(err)
			}
			err = PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
			if err == nil {
				t.Fatalf("%s is prepared", name)
			}
			conflict := filepath.Join(fixture.workspace, ".dart_tool", "test")
			if !strings.Contains(err.Error(), conflict) && !strings.Contains(err.Error(), fixture.family) {
				t.Errorf("the refusal names the conflicting path: %v", err)
			}
			if _, readErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool", "hooks_runner")); !os.IsNotExist(readErr) {
				t.Error("a refused workspace still gained aliases")
			}
			if name == "an occupied directory" {
				if data, readErr := os.ReadFile(filepath.Join(conflict, "kept")); readErr != nil || string(data) != "bytes" {
					t.Errorf("the foreign content was disturbed: %v", readErr)
				}
			}
			if _, readErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(readErr) {
				t.Error("a refused preparation created external targets")
			}
		})
	}
}

// A pre-existing occupied native-tree path or foreign alias is preserved and refused
// before preparation mutates another binding.
func TestPrepareSDKCachesRefusesOccupiedNativeTreesBeforeCreating(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the POSIX preparation adapter")
	}
	elsewhere := t.TempDir()
	for name, plant := range map[string]func(*sdkFixture){
		"an occupied native tree": func(f *sdkFixture) {
			tree := filepath.Join(f.workspace, "build", "linux")
			os.MkdirAll(tree, 0o755)
			os.WriteFile(filepath.Join(tree, "CMakeCache.txt"), []byte("kept"), 0o644)
		},
		"a foreign native-tree alias": func(f *sdkFixture) {
			os.MkdirAll(filepath.Join(f.workspace, "build"), 0o755)
			os.Symlink(elsewhere, filepath.Join(f.workspace, "build", "linux"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newSDKFixture(t)
			plant(&fixture)
			bindings, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace}, fixture.runtime, "")
			if err != nil {
				t.Fatal(err)
			}
			conflict := filepath.Join(fixture.workspace, "build", "linux")
			err = PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
			if err == nil || !strings.Contains(err.Error(), conflict) {
				t.Fatalf("%s is prepared: %v", name, err)
			}
			if _, readErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(readErr) {
				t.Error("a refused workspace still gained aliases")
			}
			for _, platform := range []string{"windows", "macos", "ios"} {
				if _, readErr := os.Lstat(filepath.Join(fixture.workspace, "build", platform)); !os.IsNotExist(readErr) {
					t.Errorf("a refused preparation published the %s tree", platform)
				}
			}
			if name == "an occupied native tree" {
				if data, readErr := os.ReadFile(filepath.Join(conflict, "CMakeCache.txt")); readErr != nil || string(data) != "kept" {
					t.Errorf("the foreign content was disturbed: %v", readErr)
				}
			}
			if _, readErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(readErr) {
				t.Error("a refused preparation created external targets")
			}
		})
	}
}

func TestPrepareSDKCachesRefusesAnotherRuntimesBindingUntilClean(t *testing.T) {
	fixture := newSDKFixture(t)
	first := fixture.plan(t, "")
	if err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, first); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first[0].Target, "kernel.dill"), []byte("compiled"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := PlanSDKCaches(fixture.family, SDKWorkspace{Dir: fixture.workspace},
		SDKRuntime{Tool: fixture.runtime.Tool, Version: "3.47.9", Catalog: fixture.runtime.Catalog}, "")
	if err != nil {
		t.Fatal(err)
	}
	err = PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, second)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(fixture.workspace, ".dart_tool", "test")) {
		t.Fatalf("another runtime's binding replaces the first: %v", err)
	}
	if err := ValidateSDKCaches(SDKWorkspace{Dir: fixture.workspace}, first); err != nil {
		t.Errorf("the first runtime's binding did not survive: %v", err)
	}
	if data, readErr := os.ReadFile(filepath.Join(first[0].Target, "kernel.dill")); readErr != nil || string(data) != "compiled" {
		t.Errorf("the first runtime's cache was disturbed: %v", readErr)
	}
}

func TestAFailedPreparationCleansOnlyWhatItCreated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plants a POSIX symlink")
	}
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	// A dangling foreign build-tree symlink fails directory creation after the earlier
	// aliases published, regardless of this process's filesystem privileges.
	foreign := filepath.Join(t.TempDir(), "missing")
	if err := os.Symlink(foreign, filepath.Join(fixture.workspace, "build")); err != nil {
		t.Fatal(err)
	}
	err := PrepareSDKCaches(SDKWorkspace{Dir: fixture.workspace}, bindings)
	if err == nil {
		t.Fatal("preparation succeeds where it cannot publish an alias")
	}
	if _, readErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(readErr) {
		t.Error("the workspace keeps aliases a failed preparation published")
	}
	if link, readErr := os.Readlink(filepath.Join(fixture.workspace, "build")); readErr != nil || link != foreign {
		t.Errorf("the foreign symlink was disturbed: %q %v", link, readErr)
	}
	if _, readErr := os.Lstat(foreign); !os.IsNotExist(readErr) {
		t.Error("a failed preparation created the foreign symlink's target")
	}
	if _, readErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(readErr) {
		t.Error("a failed preparation leaves external targets behind")
	}
}

func TestConcurrentPreparationPublishesOneIdenticalAliasSet(t *testing.T) {
	fixture := newSDKFixture(t)
	bindings := fixture.plan(t, "")
	workspace := SDKWorkspace{Dir: fixture.workspace}
	var group sync.WaitGroup
	failures := make([]error, 8)
	for index := range failures {
		group.Add(1)
		go func() {
			defer group.Done()
			failures[index] = PrepareSDKCaches(workspace, bindings)
		}()
	}
	group.Wait()
	for index, err := range failures {
		if err != nil {
			t.Errorf("preparation %d failed: %v", index, err)
		}
	}
	for _, binding := range bindings {
		sdkBound(t, filepath.Join(fixture.workspace, filepath.FromSlash(binding.Leaf)), binding.Target)
	}
}

func TestRollbackRemovesAnAliasWithoutTouchingItsTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plants a POSIX symlink")
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(target, "kernel.dill")
	if err := os.WriteFile(kept, []byte("compiled"), 0o644); err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(t.TempDir(), "leaf")
	if err := os.Symlink(target, leaf); err != nil {
		t.Fatal(err)
	}
	err := sdkRollback(errors.New("failure"), []string{leaf}, []string{target})
	if err == nil || !strings.Contains(err.Error(), "failure") {
		t.Fatalf("rollback hid its failure: %v", err)
	}
	if _, statErr := os.Lstat(leaf); !os.IsNotExist(statErr) {
		t.Errorf("the published alias stays: %v", statErr)
	}
	if data, readErr := os.ReadFile(kept); readErr != nil || string(data) != "compiled" {
		t.Errorf("removal traversed the alias into its target: %v", readErr)
	}
}

func TestSDKCacheLockSitsOutsideEveryRuntimeTree(t *testing.T) {
	fixture := newSDKFixture(t)
	lock, err := SDKCacheLock(fixture.family, SDKWorkspace{Dir: fixture.workspace})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(fixture.family, "sdk-cache-locks"); filepath.Dir(lock) != want {
		t.Fatalf("the lock sits at %s, want %s", filepath.Dir(lock), want)
	}
	for _, binding := range fixture.plan(t, "") {
		if strings.HasPrefix(binding.Target, lock) || strings.HasPrefix(lock, binding.Target) {
			t.Errorf("the lock overlaps the cache entry %s", binding.Target)
		}
	}
	component := filepath.Join(fixture.workspace, "app")
	if err := os.MkdirAll(component, 0o755); err != nil {
		t.Fatal(err)
	}
	other, err := SDKCacheLock(fixture.family, SDKWorkspace{Dir: component})
	if err != nil {
		t.Fatal(err)
	}
	if other == lock {
		t.Error("another workspace shares its lock")
	}
}

func TestPreparationFailsClosedWhereNoAdapterLanded(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "windows"} {
		if _, err := sdkCacheAdapter(platform); err != nil {
			t.Errorf("a %s host prepares SDK caches: %v", platform, err)
		}
	}
	_, err := sdkCacheAdapter("plan9")
	if err == nil || !strings.Contains(err.Error(), "plan9") {
		t.Errorf("plan9 does not fail closed: %v", err)
	}
	fixture := newSDKFixture(t)
	err = prepareSDKCaches("plan9", SDKWorkspace{Dir: fixture.workspace}, fixture.plan(t, ""))
	if err == nil || !strings.Contains(err.Error(), "plan9") {
		t.Fatalf("preparation on plan9 does not fail closed: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(statErr) {
		t.Error("a refused platform still created aliases")
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(statErr) {
		t.Error("a refused platform still created external targets")
	}
}

// Windows preparation reaches its native link adapter wherever its platform row
// is selected; off its host the native link itself refuses at the exact leaf,
// and the failure leaves neither an in-tree alias nor an external target.
func TestWindowsPreparationOffItsHostRefusesAtTheLeafItPublishes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a windows host runs the native windows preparation tests")
	}
	fixture := newSDKFixture(t)
	err := prepareSDKCaches("windows", SDKWorkspace{Dir: fixture.workspace}, fixture.plan(t, ""))
	if err == nil || !strings.Contains(err.Error(), filepath.Join(fixture.workspace, ".dart_tool", "test")) {
		t.Fatalf("windows preparation off its host does not refuse at its first leaf: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.workspace, ".dart_tool")); !os.IsNotExist(statErr) {
		t.Error("an off-host windows preparation still created aliases")
	}
	if _, statErr := os.Lstat(filepath.Join(fixture.family, "runtimes")); !os.IsNotExist(statErr) {
		t.Error("an off-host windows preparation still created external targets")
	}
}

// The windows adapter's leaf inspection fails closed for everything it cannot
// verify through its native reparse point: an ordinary occupant never stands in
// for the admitted target, and off its host neither does a link it cannot read.
func TestWindowsLeafInspectionFailsClosedForWhatItCannotVerify(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a windows host runs the native windows preparation tests")
	}
	links, err := sdkCacheAdapter("windows")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if bound, err := sdkBoundState(links, filepath.Join(t.TempDir(), "absent"), target); bound || err != nil {
		t.Fatalf("an absent leaf is not preparable: %v %v", bound, err)
	}
	occupied := filepath.Join(t.TempDir(), "occupied")
	if err := os.MkdirAll(occupied, 0o755); err != nil {
		t.Fatal(err)
	}
	// An occupant whose Go mode is not ModeSymlink must still reach the
	// windows adapter's own reparse proof: since Go 1.23 a junction maps to
	// ModeIrregular, not ModeSymlink, so a mode gate would refuse the
	// adapter's own junction aliases on a native host. The refusal comes
	// through the adapter's link judgment, naming the occupant.
	_, err = sdkBoundState(links, occupied, target)
	if err == nil || !strings.Contains(err.Error(), occupied) || !strings.Contains(err.Error(), "not a supported directory link") {
		t.Fatalf("an ordinary occupant does not reach the adapter's link judgment: %v", err)
	}
	foreign := filepath.Join(t.TempDir(), "foreign")
	if err := os.Symlink(target, foreign); err != nil {
		t.Fatal(err)
	}
	if _, err := sdkBoundState(links, foreign, target); err == nil || !strings.Contains(err.Error(), foreign) {
		t.Fatalf("a link whose reparse point cannot be read is accepted: %v", err)
	}
}

func TestSDKCacheBindingsRefuseUnsafeShapes(t *testing.T) {
	fixture := newSDKFixture(t)
	workspace := SDKWorkspace{Dir: fixture.workspace}
	binding := SDKCacheBinding{Leaf: ".dart_tool/test", Purpose: "test", Target: filepath.Join(fixture.family, "t")}
	for name, mutated := range map[string]func(SDKCacheBinding) SDKCacheBinding{
		"escaping leaf":     func(b SDKCacheBinding) SDKCacheBinding { b.Leaf = "../test"; return b },
		"absolute leaf":     func(b SDKCacheBinding) SDKCacheBinding { b.Leaf = "/tmp/test"; return b },
		"segmented purpose": func(b SDKCacheBinding) SDKCacheBinding { b.Purpose = "a/b"; return b },
		"relative target":   func(b SDKCacheBinding) SDKCacheBinding { b.Target = "generated/t"; return b },
	} {
		if err := ValidateSDKCaches(workspace, []SDKCacheBinding{mutated(binding)}); err == nil {
			t.Errorf("validation accepts a %s", name)
		}
		if PrepareSDKCaches(workspace, []SDKCacheBinding{mutated(binding)}) == nil {
			t.Errorf("preparation accepts a %s", name)
		}
	}
	if err := ValidateSDKCaches(workspace, []SDKCacheBinding{binding, binding}); err == nil {
		t.Error("validation accepts one leaf bound twice")
	}
	sharing := binding
	sharing.Leaf, sharing.Purpose = ".dart_tool/other", "other"
	if err := ValidateSDKCaches(workspace, []SDKCacheBinding{binding, sharing}); err == nil {
		t.Error("validation accepts two leaves sharing one target")
	}
	if err := ValidateSDKCaches(workspace, nil); err == nil {
		t.Error("validation accepts no bindings")
	}
}
