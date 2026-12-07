package project_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

var scafRendTokenRe = regexp.MustCompile(`__[A-Z][A-Z0-9_]*__`)

type scafRendUVLock struct {
	Packages []scafRendUVLockPackage `toml:"package"`
}

type scafRendUVLockPackage struct {
	Name            string                      `toml:"name"`
	Version         *string                     `toml:"version"`
	Source          map[string]string           `toml:"source"`
	DevDependencies map[string][]map[string]any `toml:"dev-dependencies"`
}

func scafRendMakeObservedSetupSource(t *testing.T, parent string) string {
	t.Helper()
	source := infratest.MakeIsolatedSource(t, parent, "", nil)
	infratest.WriteExecutable(t, filepath.Join(source, "tools", "cmd", "project", "setup.sh"), `#!/bin/bash
set -euo pipefail
[[ "$1" == "$(cd -- "$SETUP_EXPECTED_ROOT" && pwd -P)" ]] || exit 91
shift
printf '%s\0' "$@" > "$SETUP_ARGUMENTS_FILE"
exit 23
`)
	infratest.WriteText(t, filepath.Join(source, "fixture.txt"), "recorded fixture\n")
	infratest.Git(t, source, "add", "--all")
	infratest.Git(t, source, "commit", "-q", "-m", "observe shared setup arguments")
	return source
}

func scafRendTemporaryLeftovers(t *testing.T, temporary string) []string {
	t.Helper()
	root := filepath.Join(temporary, "infra")
	entries, err := os.ReadDir(temporary)
	if err != nil {
		t.Fatalf("readdir %s: %v", temporary, err)
	}
	var leftovers []string
	for _, entry := range entries {
		p := filepath.Join(temporary, entry.Name())
		if p != root {
			leftovers = append(leftovers, p)
		}
	}
	if info, err := os.Stat(root); err == nil && info.IsDir() {
		sub, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("readdir %s: %v", root, err)
		}
		for _, entry := range sub {
			leftovers = append(leftovers, filepath.Join(root, entry.Name()))
		}
	}
	return leftovers
}

func scafRendReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func scafRendLexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func scafRendGlob(t *testing.T, pattern string) []string {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	slices.Sort(matches)
	return matches
}

func TestHeavyRenderedWorkflowsReachNoActionsCache(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			infra := filepath.Join(project, "third_party", "keroack", "infra")
			pin := strings.TrimSpace(infratest.Git(t, project, "rev-parse", "HEAD:third_party/keroack/infra").Stdout)
			visited := map[string]bool{}

			var inspect func(value any, repository string)
			inspect = func(value any, repository string) {
				switch v := value.(type) {
				case []any:
					for _, child := range v {
						inspect(child, repository)
					}
				case map[string]any:
					for key, child := range v {
						if key != "uses" {
							inspect(child, repository)
							continue
						}
						usesStr, ok := child.(string)
						if !ok {
							continue
						}
						name, revision, _ := strings.Cut(usesStr, "@")
						parts := strings.Split(strings.ToLower(name), "/")
						if len(parts) >= 2 && parts[0] == "actions" && parts[1] == "cache" {
							t.Fatalf("rendered workflow reaches actions/cache: %s", usesStr)
						}
						nextRepo := repository
						var action string
						switch {
						case strings.HasPrefix(name, "./"):
							action = filepath.Join(repository, filepath.FromSlash(name))
						case strings.HasPrefix(name, "keroack/infra/"):
							if revision != pin {
								t.Fatalf("expected revision %q for %q, got %q", pin, usesStr, revision)
							}
							nextRepo = infra
							action = filepath.Join(infra, filepath.FromSlash(strings.TrimPrefix(name, "keroack/infra/")))
						default:
							continue
						}
						definition := action
						if info, err := os.Stat(action); err == nil && info.IsDir() {
							matches := scafRendGlob(t, filepath.Join(action, "action.y*ml"))
							if len(matches) == 0 {
								t.Fatalf("no action.y*ml found in %s", action)
							}
							definition = matches[0]
						}
						definition = filepath.Clean(definition)
						if !visited[definition] {
							visited[definition] = true
							inspect(infratest.ReadYAMLAny(t, definition), nextRepo)
						}
					}
				}
			}

			workflows := scafRendGlob(t, filepath.Join(project, ".github", "workflows", "*.y*ml"))
			if len(workflows) == 0 {
				t.Fatalf("no workflows found in %s", project)
			}
			for _, workflow := range workflows {
				inspect(infratest.ReadYAMLAny(t, workflow), project)
			}
			bakeAction := filepath.Clean(filepath.Join(infra, ".github", "actions", "bake", "action.yaml"))
			if !visited[bakeAction] {
				t.Fatalf("expected %s to be visited, got %v", bakeAction, visited)
			}
		})
	}
}

func TestHeavyEachStarterRendersBothSetupStubsAsTheyAre(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	for _, starter := range infratest.GeneratedStarters {
		t.Run(starter, func(t *testing.T) {
			project := fleet.Project(t, starter)
			for _, name := range []string{"setup.sh", "setup.ps1"} {
				template := infratest.RepoPath(t, "scaffold", "templates", "base", name)
				got := scafRendReadBytes(t, filepath.Join(project, name))
				want := scafRendReadBytes(t, template)
				if !bytes.Equal(got, want) {
					t.Fatalf("%s/%s drifted from %s", starter, name, template)
				}
			}
		})
	}
}

func TestHeavyEveryStartersSetupComesFromOneSource(t *testing.T) {
	templates := infratest.RepoPath(t, "scaffold", "templates")
	for _, name := range []string{"setup.sh", "setup.ps1"} {
		t.Run(name, func(t *testing.T) {
			shared := filepath.Join(templates, "base", name)
			content := infratest.ReadText(t, shared)
			if tokens := scafRendTokenRe.FindAllString(content, -1); len(tokens) > 0 {
				t.Fatalf("shared %s must not contain template tokens, found %v", name, tokens)
			}
			var overriding []string
			err := filepath.WalkDir(templates, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Name() == name && filepath.Clean(path) != filepath.Clean(shared) {
					rel, relErr := filepath.Rel(templates, path)
					if relErr != nil {
						return relErr
					}
					overriding = append(overriding, filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walk %s: %v", templates, err)
			}
			slices.Sort(overriding)
			if len(overriding) > 0 {
				t.Fatalf("found overriding %s templates: %v", name, overriding)
			}
		})
	}
}

func TestHeavyRenderedSetupVerifiesRealInfraBeforeForwardingEachKind(t *testing.T) {
	for _, action := range []string{"development", "plan", "verify"} {
		t.Run(action, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := scafRendMakeObservedSetupSource(t, tmpDir)
			arguments := []string{action, "--elevation", "never", "uv=/path with spaces", ""}
			for _, starter := range infratest.GeneratedStarters {
				project := filepath.Join(tmpDir, "projects with spaces", starter)
				infratest.IsolatedCreate(t, source, project, starter, infratest.IsolatedCreateOptions{})
				infratest.GitCommitAll(t, project, "scaffold consumer")
				observed := filepath.Join(tmpDir, starter+" arguments")
				res := infratest.TryBash(t, infratest.CmdOptions{
					Dir: tmpDir,
					Env: map[string]string{
						"SETUP_EXPECTED_ROOT":  infratest.PosixPath(project),
						"SETUP_ARGUMENTS_FILE": infratest.PosixPath(observed),
					},
				}, filepath.Join(project, "setup.sh"), arguments...)
				if res.ExitCode != 23 {
					t.Fatalf("starter %s: expected exit 23, got %d\nstderr:\n%s", starter, res.ExitCode, res.Stderr)
				}
				raw := scafRendReadBytes(t, observed)
				parts := bytes.Split(raw, []byte{0})
				if len(parts) == 0 || len(parts[len(parts)-1]) != 0 {
					t.Fatalf("starter %s: unexpected NUL framing in %q", starter, raw)
				}
				gotArgs := make([]string, 0, len(parts)-1)
				for _, p := range parts[:len(parts)-1] {
					gotArgs = append(gotArgs, string(p))
				}
				if !slices.Equal(gotArgs, arguments) {
					t.Fatalf("starter %s: forwarded args = %q, want %q", starter, gotArgs, arguments)
				}
			}
		})
	}
}

func TestHeavyRenderedSetupEnforcesImmutableInfraTrust(t *testing.T) {
	cases := []struct {
		state      string
		diagnostic string
	}{
		{"missing", "must be a regular, non-symlinked directory"},
		{"wrong-checkout", "is not checked out at its recorded gitlink"},
		{"dirty", "worktree is not clean"},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := scafRendMakeObservedSetupSource(t, tmpDir)
			project := filepath.Join(tmpDir, "consumer with spaces")
			infratest.IsolatedCreate(t, source, project, "python-workspace", infratest.IsolatedCreateOptions{})
			infratest.GitCommitAll(t, project, "scaffold consumer")
			infra := filepath.Join(project, "third_party", "keroack", "infra")
			observed := filepath.Join(tmpDir, "shared runner arguments")
			env := map[string]string{
				"SETUP_EXPECTED_ROOT":  infratest.PosixPath(project),
				"SETUP_ARGUMENTS_FILE": infratest.PosixPath(observed),
			}
			baseline := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir, Env: env}, filepath.Join(project, "setup.sh"), "verify")
			if baseline.ExitCode != 23 {
				t.Fatalf("baseline expected exit 23, got %d\nstderr:\n%s", baseline.ExitCode, baseline.Stderr)
			}
			if err := os.Remove(observed); err != nil {
				t.Fatalf("remove %s: %v", observed, err)
			}

			switch tc.state {
			case "missing":
				if err := os.Rename(infra, filepath.Join(tmpDir, "preserved uninitialized checkout")); err != nil {
					t.Fatalf("rename infra: %v", err)
				}
			case "wrong-checkout":
				infratest.Git(t, infra, "commit", "-q", "--allow-empty", "-m", "unrecorded checkout commit")
			case "dirty":
				infratest.WriteText(t, filepath.Join(infra, "fixture.txt"), "consumer patch\n")
			default:
				t.Fatalf("unknown state %q", tc.state)
			}
			before := infratest.TreeDigest(t, project)

			res := infratest.TryBash(t, infratest.CmdOptions{Dir: tmpDir, Env: env}, filepath.Join(project, "setup.sh"), "install")

			if got := infratest.TreeDigest(t, project); got != before {
				t.Fatalf("project mutated on rejected setup (%s): digest %s != %s", tc.state, got, before)
			}
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit for state %s", tc.state)
			}
			if !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("expected diagnostic %q in stderr, got:\n%s", tc.diagnostic, res.Stderr)
			}
			if scafRendLexists(observed) {
				t.Fatalf("shared runner must not execute for state %s", tc.state)
			}
		})
	}
}

func TestHeavyRenderedSetupRunsOnceGitRestoresItsInfra(t *testing.T) {
	tmpDir := t.TempDir()
	source := scafRendMakeObservedSetupSource(t, tmpDir)
	project := filepath.Join(tmpDir, "maintenance consumer with spaces")
	infratest.IsolatedCreate(t, source, project, "python-workspace", infratest.IsolatedCreateOptions{})
	infratest.GitCommitAll(t, project, "scaffold consumer")
	infra := filepath.Join(project, "third_party", "keroack", "infra")
	if err := os.Rename(infra, filepath.Join(tmpDir, "preserved checkout")); err != nil {
		t.Fatalf("rename infra: %v", err)
	}
	infratest.Git(t, project, "config", "submodule.keroack/infra.url", infratest.PosixPath(source))
	infratest.Git(t, project, "submodule", "update", "--init", "--recursive")

	info, err := os.Stat(infra)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected restored infra dir at %s, err=%v", infra, err)
	}
	observed := filepath.Join(tmpDir, "maintenance shared runner arguments")
	res := infratest.TryBash(t, infratest.CmdOptions{
		Dir: tmpDir,
		Env: map[string]string{
			"SETUP_EXPECTED_ROOT":  infratest.PosixPath(project),
			"SETUP_ARGUMENTS_FILE": infratest.PosixPath(observed),
		},
	}, filepath.Join(project, "setup.sh"), "refresh")
	if res.ExitCode != 23 {
		t.Fatalf("expected exit 23, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if got := scafRendReadBytes(t, observed); !bytes.Equal(got, []byte("refresh\x00")) {
		t.Fatalf("observed args = %q, want %q", got, "refresh\x00")
	}
}

func TestHeavyTemplatePreflightRejectsCorruptIsolatedSourcesWithoutDestinationMutation(t *testing.T) {
	tmpDir := t.TempDir()
	base := infratest.MakeIsolatedSource(t, tmpDir, "base source", nil)

	type writtenFile struct {
		rel     string
		content []byte
	}
	cases := []struct {
		name       string
		diagnostic string
		removed    string
		written    []writtenFile
	}{
		{"missing-base", "source layer scaffold/templates/base is missing", "base", nil},
		{"missing-toolchain", "source layer scaffold/templates/toolchain/python is missing", "toolchain/python", nil},
		{"missing-starter", "source layer scaffold/templates/starter/python-workspace is missing", "starter/python-workspace", nil},
		{"unknown-content-token", "contains unresolved token '__UNKNOWN_TOKEN__'", "", []writtenFile{{"base/unknown.txt", []byte("__UNKNOWN_TOKEN__\n")}}},
		{"unknown-path-token", "contains an unresolved token", "", []writtenFile{{"base/__UNKNOWN_TOKEN__.txt", []byte("unknown path token\n")}}},
		{"tokenized-nul", "contains tokens in a non-text file", "", []writtenFile{{"base/tokenized-nul.bin", []byte("__PROJECT_NAME__\x00binary")}}},
		{"tokenized-invalid-utf8", "with tokens must be valid UTF-8 text", "", []writtenFile{{"base/tokenized-invalid.bin", []byte("__PROJECT_NAME__\xff")}}},
		{"duplicate-target", "template layer 'base' renders duplicate target", "", []writtenFile{
			{"base/__PROJECT_NAME__.txt", []byte("tokenized\n")},
			{"base/duplicate-target.txt", []byte("literal\n")},
		}},
		{"casefold-target", "case-folded template collision", "", []writtenFile{
			{"base/__PROJECT_NAME__.TXT", []byte("upper\n")},
			{"starter/python-workspace/casefold-target.txt", []byte("lower\n")},
		}},
		{"prefix-target", "template file/directory-prefix collision", "", []writtenFile{
			{"base/collision", []byte("file\n")},
			{"starter/python-workspace/collision/child", []byte("child\n")},
		}},
		{"casefold-prefix-target", "template file/directory-prefix collision", "", []writtenFile{
			{"base/Collision", []byte("file\n")},
			{"starter/python-workspace/collision/child", []byte("child\n")},
		}},
		{"reserved-managed-target", "collides with managed path '.gitmodules'", "", []writtenFile{{"base/.gitmodules", []byte("reserved\n")}}},
	}

	destinations := filepath.Join(tmpDir, "destinations with spaces")
	if err := os.MkdirAll(destinations, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", destinations, err)
	}
	for _, tc := range cases {
		source := filepath.Join(tmpDir, "source "+tc.name)
		infratest.Git(t, tmpDir, "clone", "-q", "--no-local", infratest.PosixPath(base), infratest.PosixPath(source))
		templates := filepath.Join(source, "scaffold", "templates")
		if tc.removed != "" {
			target := filepath.Join(templates, filepath.FromSlash(tc.removed))
			if err := os.RemoveAll(target); err != nil {
				t.Fatalf("remove %s: %v", target, err)
			}
		}
		for _, wf := range tc.written {
			infratest.WriteFile(t, filepath.Join(templates, filepath.FromSlash(wf.rel)), wf.content, 0o644)
		}
		infratest.Git(t, source, "add", "--all")
		infratest.Git(t, source, "commit", "-q", "-m", "corrupt committed template: "+tc.name)
		temporary := filepath.Join(tmpDir, "temporary workspaces", tc.name)
		if err := os.MkdirAll(temporary, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", temporary, err)
		}
		destination := filepath.Join(destinations, tc.name)
		res := infratest.IsolatedCreate(t, source, destination, "python-workspace", infratest.IsolatedCreateOptions{
			Env:          map[string]string{"TMPDIR": infratest.PosixPath(temporary)},
			AllowFailure: true,
		})
		if res.ExitCode == 0 {
			t.Fatalf("case %s: expected non-zero exit", tc.name)
		}
		if !strings.Contains(res.Stderr, tc.diagnostic) {
			t.Fatalf("case %s: expected diagnostic %q in stderr, got:\n%s", tc.name, tc.diagnostic, res.Stderr)
		}
		if scafRendLexists(destination) {
			t.Fatalf("case %s: destination %s should not exist", tc.name, destination)
		}
		if leftovers := scafRendTemporaryLeftovers(t, temporary); len(leftovers) > 0 {
			t.Fatalf("case %s: temporary leftovers %v", tc.name, leftovers)
		}
		if probes := scafRendGlob(t, filepath.Join(destinations, ".keroack-symlink-probe.*")); len(probes) > 0 {
			t.Fatalf("case %s: symlink probes left behind: %v", tc.name, probes)
		}
	}
}

func TestHeavyLayerMappingCopiesTokenFreeBinaryAndModeWithoutInvokingSDKs(t *testing.T) {
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	templates := filepath.Join(source, "scaffold", "templates")
	additions := map[string][]byte{
		"base/layers/base.txt":                      []byte("base\n"),
		"toolchain/dart/layers/dart.txt":            []byte("dart toolchain\n"),
		"toolchain/flutter/layers/profile.txt":      []byte("flutter profile\n"),
		"starter/flutter-app/layers/starter.txt":    []byte("flutter starter\n"),
		"base/layers/refined.txt":                   []byte("base refined\n"),
		"toolchain/flutter/layers/refined.txt":      []byte("profile refined\n"),
		"starter/flutter-app/layers/refined.txt":    []byte("starter refined\n"),
		"toolchain/python/layers/wrong-profile.txt": []byte("wrong profile\n"),
		"starter/dart-tui/layers/wrong-starter.txt": []byte("wrong starter\n"),
	}
	for rel, content := range additions {
		infratest.WriteFile(t, filepath.Join(templates, filepath.FromSlash(rel)), content, 0o644)
	}
	binary := []byte("\x00\xfftoken-free\r\n__not_a_renderer_token__\x00")
	binaryRel := "scaffold/templates/base/assets/opaque.bin"
	infratest.WriteFile(t, filepath.Join(source, filepath.FromSlash(binaryRel)), binary, 0o644)
	infratest.WriteFile(t, filepath.Join(source, "scaffold", "templates", "base", "assets", "tokenized.txt"), []byte("before\r\n__PROJECT_NAME__\r\nEOF"), 0o644)
	attributes := filepath.Join(templates, "base", ".gitattributes")
	infratest.WriteText(t, attributes, infratest.ReadText(t, attributes)+"assets/tokenized.txt -text\n")

	infratest.Git(t, source, "add", "--all")
	infratest.Git(t, source, "update-index", "--chmod=+x", "--", binaryRel)
	infratest.Git(t, source, "commit", "-q", "-m", "layer and binary sentinels")

	fakeBin := filepath.Join(tmpDir, "failing SDK commands")
	for _, cmd := range []string{"dart", "flutter"} {
		infratest.WriteStub(t, fakeBin, cmd, fmt.Sprintf("#!/bin/sh\necho '%s was invoked' >&2\nexit 97\n", cmd))
	}
	temporary := filepath.Join(tmpDir, "preflight temporary")
	if err := os.MkdirAll(temporary, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", temporary, err)
	}
	destinationParent := filepath.Join(tmpDir, "destination parent with spaces")
	if err := os.MkdirAll(destinationParent, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", destinationParent, err)
	}
	destination := filepath.Join(destinationParent, "intl")
	infratest.IsolatedCreate(t, source, destination, "flutter-app", infratest.IsolatedCreateOptions{
		Env: map[string]string{
			"PATH":   fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
			"TMPDIR": infratest.PosixPath(temporary),
		},
	})

	layerEntries, err := os.ReadDir(filepath.Join(destination, "layers"))
	if err != nil {
		t.Fatalf("readdir layers: %v", err)
	}
	gotLayers := map[string]string{}
	for _, entry := range layerEntries {
		gotLayers[entry.Name()] = string(scafRendReadBytes(t, filepath.Join(destination, "layers", entry.Name())))
	}
	wantLayers := map[string]string{
		"base.txt":    "base\n",
		"dart.txt":    "dart toolchain\n",
		"profile.txt": "flutter profile\n",
		"starter.txt": "flutter starter\n",
		"refined.txt": "starter refined\n",
	}
	if !maps.Equal(gotLayers, wantLayers) {
		t.Fatalf("layers = %#v, want %#v", gotLayers, wantLayers)
	}
	if got := scafRendReadBytes(t, filepath.Join(destination, "assets", "opaque.bin")); !bytes.Equal(got, binary) {
		t.Fatalf("opaque.bin bytes mismatch: got %q, want %q", got, binary)
	}
	if got := scafRendReadBytes(t, filepath.Join(destination, "assets", "tokenized.txt")); !bytes.Equal(got, []byte("before\r\nintl\r\nEOF")) {
		t.Fatalf("tokenized.txt bytes mismatch: got %q", got)
	}
	opaqueEntry := infratest.Git(t, destination, "ls-files", "--stage", "--", "assets/opaque.bin").Stdout
	if !strings.HasPrefix(opaqueEntry, "100755 ") {
		t.Fatalf("expected 100755 mode for opaque.bin, got %q", opaqueEntry)
	}
	pubspec := infratest.ReadYAML[map[string]any](t, filepath.Join(destination, "pubspec.yaml"))
	if pubspec["name"] != "project_intl" || pubspec["description"] != "Intl application" {
		t.Fatalf("unexpected pubspec: %#v", pubspec)
	}
	pyMeta := infratest.ReadTOMLMap(t, filepath.Join(destination, "pyproject.toml"))
	if pyProj, ok := pyMeta["project"].(map[string]any); !ok || pyProj["name"] != "project-intl" {
		t.Fatalf("unexpected pyproject.toml: %#v", pyMeta)
	}
	lock := infratest.ReadTOML[scafRendUVLock](t, filepath.Join(destination, "uv.lock"))
	var rootPkg *scafRendUVLockPackage
	for i := range lock.Packages {
		if lock.Packages[i].Name == "project-intl" {
			rootPkg = &lock.Packages[i]
			break
		}
	}
	if rootPkg == nil {
		t.Fatalf("project-intl package not found in uv.lock")
	}
	if !maps.Equal(rootPkg.Source, map[string]string{"virtual": "."}) {
		t.Fatalf("root package source = %#v, want virtual=.", rootPkg.Source)
	}
	devDeps := rootPkg.DevDependencies["dev"]
	if len(rootPkg.DevDependencies) != 1 || len(devDeps) != 1 || devDeps[0]["name"] != "pre-commit" || len(devDeps[0]) != 1 {
		t.Fatalf("root package dev-dependencies = %#v, want dev=[{name: pre-commit}]", rootPkg.DevDependencies)
	}
	android := infratest.ReadText(t, filepath.Join(destination, "android", "app", "build.gradle.kts"))
	if !strings.Contains(android, `applicationId = "xyz.keroack.project_intl"`) {
		t.Fatalf("missing expected applicationId in build.gradle.kts")
	}
	apple := infratest.ReadText(t, filepath.Join(destination, "macos", "Runner", "Configs", "AppInfo.xcconfig"))
	if !strings.Contains(apple, "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.projectIntl") {
		t.Fatalf("missing expected PRODUCT_BUNDLE_IDENTIFIER in AppInfo.xcconfig")
	}
	if leftovers := scafRendTemporaryLeftovers(t, temporary); len(leftovers) > 0 {
		t.Fatalf("temporary leftovers: %v", leftovers)
	}
	if probes := scafRendGlob(t, filepath.Join(destinationParent, ".keroack-symlink-probe.*")); len(probes) > 0 {
		t.Fatalf("symlink probes left behind: %v", probes)
	}
}

func TestHeavyDirtyStagedAndIgnoredSourceFilesDoNotChangeCommittedOutput(t *testing.T) {
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	base := filepath.Join(source, "scaffold", "templates", "base")

	var segments []string
	for i := range 5 {
		segments = append(segments, fmt.Sprintf("segment-%d-%s", i, strings.Repeat("x", 40)))
	}
	longRelative := strings.Join(segments, "/") + "/value.txt"
	blobSource := filepath.Join(source, "long-template-content")
	infratest.WriteText(t, blobSource, "committed long path\n")
	blob := strings.TrimSpace(infratest.Git(t, source, "hash-object", "-w", "--", filepath.Base(blobSource)).Stdout)
	if err := os.Remove(blobSource); err != nil {
		t.Fatalf("remove %s: %v", blobSource, err)
	}
	infratest.Git(t, source, "update-index", "--add", "--cacheinfo", fmt.Sprintf("100644,%s,scaffold/templates/base/%s", blob, longRelative))
	infratest.Git(t, source, "commit", "-q", "-m", "add long committed template path")

	trackedNames := []string{
		".gitattributes",
		"LICENSE",
		"version.txt",
		".claude/settings.json",
		".worktreeinclude",
	}
	committed := map[string][]byte{}
	for _, name := range trackedNames {
		committed[name] = scafRendReadBytes(t, filepath.Join(base, filepath.FromSlash(name)))
	}

	if err := os.Remove(filepath.Join(base, "LICENSE")); err != nil {
		t.Fatalf("remove LICENSE: %v", err)
	}
	infratest.WriteText(t, filepath.Join(base, "version.txt"), "dirty source\n")
	worktreeDecoy := filepath.Join(base, "worktree-decoy")
	infratest.WriteText(t, worktreeDecoy, "uncommitted symlink target\n")
	if err := os.Remove(filepath.Join(base, ".gitattributes")); err != nil {
		t.Fatalf("remove .gitattributes: %v", err)
	}
	if err := os.Symlink(filepath.Base(worktreeDecoy), filepath.Join(base, ".gitattributes")); err != nil {
		t.Fatalf("symlink .gitattributes: %v", err)
	}
	infratest.WriteText(t, filepath.Join(base, "staged.txt"), "staged source\n")
	infratest.WriteText(t, filepath.Join(base, ".claude", "settings.json"), "staged settings\n")
	infratest.Git(t, source, "add", "--", "scaffold/templates/base/staged.txt", "scaffold/templates/base/.claude/settings.json")
	infratest.WriteText(t, filepath.Join(base, ".claude", "settings.json"), "dirty settings\n")
	infratest.WriteText(t, filepath.Join(base, ".worktreeinclude"), "dirty inclusion\n")
	infratest.WriteText(t, filepath.Join(source, ".git", "info", "exclude"), "scaffold/templates/base/ignored.txt\n")
	infratest.WriteText(t, filepath.Join(base, "ignored.txt"), "ignored source\n")

	destination := filepath.Join(tmpDir, "committed-only")
	infratest.IsolatedCreate(t, source, destination, "python-workspace", infratest.IsolatedCreateOptions{
		Env: map[string]string{
			"GIT_CONFIG_COUNT":   "2",
			"GIT_CONFIG_KEY_1":   "core.longpaths",
			"GIT_CONFIG_VALUE_1": "false",
		},
	})

	for name, content := range committed {
		if got := scafRendReadBytes(t, filepath.Join(destination, filepath.FromSlash(name))); !bytes.Equal(got, content) {
			t.Fatalf("file %s differed from committed blob", name)
		}
	}
	if got := infratest.Git(t, destination, "-c", "core.longpaths=true", "show", ":"+longRelative).Stdout; got != "committed long path\n" {
		t.Fatalf("long relative blob = %q, want committed long path", got)
	}
	for _, absent := range []string{"staged.txt", "ignored.txt", filepath.Base(worktreeDecoy)} {
		if scafRendLexists(filepath.Join(destination, absent)) {
			t.Fatalf("uncommitted/ignored file %s leaked into destination", absent)
		}
	}
	if stage := infratest.Git(t, destination, "ls-files", "--stage", "third_party/keroack/infra").Stdout; !strings.HasPrefix(stage, "160000 ") {
		t.Fatalf("expected submodule gitlink 160000, got %q", stage)
	}

	for _, rel := range []string{".claude/settings.json", ".worktreeinclude"} {
		infratest.WriteFile(t, filepath.Join(destination, filepath.FromSlash(rel)), []byte("customized output\n"), 0o644)
	}
	infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", destination)

	for _, rel := range []string{".claude/settings.json", ".worktreeinclude"} {
		if got := scafRendReadBytes(t, filepath.Join(destination, filepath.FromSlash(rel))); !bytes.Equal(got, committed[rel]) {
			t.Fatalf("refresh did not restore %s on disk", rel)
		}
		if got := []byte(infratest.Git(t, destination, "show", ":"+rel).Stdout); !bytes.Equal(got, committed[rel]) {
			t.Fatalf("refresh did not restore %s in git index", rel)
		}
	}
}

func TestHeavyDependencyCollisionsPrefixEffectiveNamesForAllStarters(t *testing.T) {
	cases := []struct {
		starter    string
		name       string
		prefix     bool
		lockSource string
	}{
		{"python-workspace", "pytest", true, "virtual"},
		{"python-library", "hatchling", true, "editable"},
		{"python-service", "pre-commit", true, "editable"},
		{"dart-tui", "test", true, "virtual"},
		{"flutter-app", "go-router", true, "virtual"},
		{"python-workspace", "class", true, "virtual"},
		{"python-library", "await", true, "editable"},
		{"python-service", "yield", true, "editable"},
		{"dart-tui", "switch", true, "virtual"},
		{"flutter-app", "enum", true, "virtual"},
		{"go-module", "pre-commit", true, "virtual"},
		{"rust-workspace", "pre-commit", true, "virtual"},
		{"cmake-project", "all", true, "virtual"},
		{"dart-tui", "123-client", true, "virtual"},
	}
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	for i, tc := range cases {
		destination := filepath.Join(tmpDir, fmt.Sprintf("identity-%d", i))
		infratest.IsolatedCreate(t, source, destination, tc.starter, infratest.IsolatedCreateOptions{Name: tc.name})
		pkg := strings.ReplaceAll(tc.name, "-", "_")
		if tc.prefix {
			pkg = "project_" + pkg
		}
		distribution := strings.ReplaceAll(pkg, "_", "-")
		manifest := infratest.ReadTOMLMap(t, filepath.Join(destination, "pyproject.toml"))
		projSection, ok := manifest["project"].(map[string]any)
		if !ok || projSection["name"] != distribution {
			t.Fatalf("case %d (%s/%s): pyproject project.name = %#v, want %q", i, tc.starter, tc.name, projSection["name"], distribution)
		}
		lock := infratest.ReadTOML[scafRendUVLock](t, filepath.Join(destination, "uv.lock"))
		var found *scafRendUVLockPackage
		for j := range lock.Packages {
			if lock.Packages[j].Name == distribution {
				found = &lock.Packages[j]
				break
			}
		}
		if found == nil {
			t.Fatalf("case %d (%s/%s): distribution %q missing from uv.lock", i, tc.starter, tc.name, distribution)
		}
		if !maps.Equal(found.Source, map[string]string{tc.lockSource: "."}) {
			t.Fatalf("case %d (%s/%s): uv.lock source = %#v, want %s=.", i, tc.starter, tc.name, found.Source, tc.lockSource)
		}
		wantVersion := tc.lockSource == "virtual"
		if (found.Version != nil) != wantVersion {
			t.Fatalf("case %d (%s/%s): uv.lock version present=%v, want %v", i, tc.starter, tc.name, found.Version != nil, wantVersion)
		}
	}
}

func TestHeavyFlutterDefaultMediaMatchesNativeOracle(t *testing.T) {
	fleet := infratest.SharedFleet(t)
	var oracle struct {
		SHA256 map[string]string `json:"sha256"`
	}
	oracle = infratest.ReadJSON[struct {
		SHA256 map[string]string `json:"sha256"`
	}](t, infratest.RepoPath(t, "provision", "internal", "project", "testdata", "fixtures", "flutter_default_assets.json"))

	var reg struct {
		Toolchains struct {
			Flutter struct {
				Targets map[string]any `toml:"targets"`
			} `toml:"flutter"`
		} `toml:"toolchains"`
	}
	reg = infratest.ReadTOML[struct {
		Toolchains struct {
			Flutter struct {
				Targets map[string]any `toml:"targets"`
			} `toml:"flutter"`
		} `toml:"toolchains"`
	}](t, filepath.Join(fleet.Source(t), "scaffold", "templates", "registry.toml"))
	targets := slices.Sorted(maps.Keys(reg.Toolchains.Flutter.Targets))

	for _, selection := range []string{"all", "linux", "windows,web,ios", "android,macos"} {
		t.Run(selection, func(t *testing.T) {
			var project string
			selected := map[string]bool{}
			if selection == "all" {
				project = fleet.Project(t, "flutter-app")
				for _, target := range targets {
					selected[target] = true
				}
			} else {
				project = filepath.Join(t.TempDir(), "selected Flutter defaults")
				sel := selection
				infratest.IsolatedCreate(t, fleet.Source(t), project, "flutter-app", infratest.IsolatedCreateOptions{
					Platforms: &sel,
				})
				for p := range strings.SplitSeq(selection, ",") {
					selected[p] = true
				}
			}
			actual := map[string]string{}
			for _, platform := range targets {
				platformDir := filepath.Join(project, platform)
				if _, err := os.Stat(platformDir); errors.Is(err, os.ErrNotExist) {
					continue
				}
				err := filepath.WalkDir(platformDir, func(path string, d fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if d.IsDir() {
						return nil
					}
					ext := filepath.Ext(path)
					if ext != ".png" && ext != ".ico" {
						return nil
					}
					info, statErr := os.Stat(path)
					if statErr != nil || !info.Mode().IsRegular() {
						return statErr
					}
					rel, relErr := filepath.Rel(project, path)
					if relErr != nil {
						return relErr
					}
					actual[filepath.ToSlash(rel)] = infratest.FileSHA256(t, path)
					return nil
				})
				if err != nil {
					t.Fatalf("walk %s: %v", platformDir, err)
				}
			}
			want := map[string]string{}
			for path, digest := range oracle.SHA256 {
				plat, _, _ := strings.Cut(path, "/")
				if selected[plat] {
					want[path] = digest
				}
			}
			if !maps.Equal(actual, want) {
				t.Fatalf("selection %s: media digests mismatch\ngot (%d): %v\nwant (%d): %v", selection, len(actual), actual, len(want), want)
			}
		})
	}
}

func TestHeavySelectedPlatformsRenderOnlyOwnedTargetsAndMetadata(t *testing.T) {
	cases := []struct {
		starter   string
		selection string
		expected  string
	}{
		{"flutter-app", "linux", "linux"},
		{"flutter-app", "windows,web,ios", "ios web windows"},
		{"flutter-app", "all", "android ios linux macos web windows"},
		{"dart-tui", "windows,linux", "linux windows"},
	}
	for _, tc := range cases {
		t.Run(tc.starter+"-"+tc.selection, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			project := filepath.Join(tmpDir, "selected project with spaces")
			sel := tc.selection
			infratest.IsolatedCreate(t, source, project, tc.starter, infratest.IsolatedCreateOptions{
				Platforms: &sel,
			})

			markerMap := infratest.ReadTOMLMap(t, filepath.Join(project, ".keroack", "project.toml"))
			projTable, _ := markerMap["project"].(map[string]any)
			if _, hasPlatforms := projTable["platforms"]; hasPlatforms {
				t.Fatalf("project.toml must not store platforms, got %#v", projTable)
			}
			described := infratest.RunEngine(t, nil, source, "--infra", source, "project", "describe", "--root", project)
			var descDoc struct {
				Selected []string `json:"selected"`
			}
			if err := json.Unmarshal([]byte(described.Stdout), &descDoc); err != nil {
				t.Fatalf("decode describe json: %v\n%s", err, described.Stdout)
			}
			expectedList := strings.Fields(tc.expected)
			if !slices.Equal(descDoc.Selected, expectedList) {
				t.Fatalf("described selected = %v, want %v", descDoc.Selected, expectedList)
			}
			readme := infratest.ReadText(t, filepath.Join(project, "README.md"))
			if !strings.Contains(readme, fmt.Sprintf("selected platforms: `%s`", tc.expected)) {
				t.Fatalf("README missing selected platforms `%s`", tc.expected)
			}

			if tc.starter == "flutter-app" {
				allPlatforms := []string{"android", "ios", "linux", "macos", "web", "windows"}
				for _, platform := range allPlatforms {
					info, err := os.Stat(filepath.Join(project, platform))
					isDir := err == nil && info.IsDir()
					wantDir := slices.Contains(expectedList, platform)
					if isDir != wantDir {
						t.Fatalf("platform dir %s exists=%v, want %v", platform, isDir, wantDir)
					}
				}
				var meta struct {
					Migration struct {
						Platforms []struct {
							Platform string `yaml:"platform"`
						} `yaml:"platforms"`
						UnmanagedFiles []string `yaml:"unmanaged_files"`
					} `yaml:"migration"`
				}
				meta = infratest.ReadYAML[struct {
					Migration struct {
						Platforms []struct {
							Platform string `yaml:"platform"`
						} `yaml:"platforms"`
						UnmanagedFiles []string `yaml:"unmanaged_files"`
					} `yaml:"migration"`
				}](t, filepath.Join(project, ".metadata"))
				var gotPlatforms []string
				for _, entry := range meta.Migration.Platforms {
					gotPlatforms = append(gotPlatforms, entry.Platform)
				}
				wantPlatforms := append([]string{"root"}, expectedList...)
				if !slices.Equal(gotPlatforms, wantPlatforms) {
					t.Fatalf(".metadata platforms = %v, want %v", gotPlatforms, wantPlatforms)
				}
				wantUnmanaged := []string{"lib/main.dart"}
				if slices.Contains(expectedList, "ios") {
					wantUnmanaged = append(wantUnmanaged, "ios/Runner.xcodeproj/project.pbxproj")
				}
				if !slices.Equal(meta.Migration.UnmanagedFiles, wantUnmanaged) {
					t.Fatalf(".metadata unmanaged_files = %v, want %v", meta.Migration.UnmanagedFiles, wantUnmanaged)
				}
				for _, platform := range allPlatforms {
					cmd := platform
					if platform == "android" {
						cmd = "apk"
					}
					hasBuild := strings.Contains(readme, fmt.Sprintf("flutter build %s --release", cmd))
					wantBuild := slices.Contains(expectedList, platform)
					if hasBuild != wantBuild {
						t.Fatalf("README flutter build %s --release present=%v, want %v", cmd, hasBuild, wantBuild)
					}
				}
				hasChrome := strings.Contains(readme, "flutter test --platform chrome")
				wantChrome := slices.Contains(expectedList, "web")
				if hasChrome != wantChrome {
					t.Fatalf("README flutter test --platform chrome present=%v, want %v", hasChrome, wantChrome)
				}
			}

			for _, rel := range []string{"README.md", "AGENTS.md", ".keroack/project.toml"} {
				text := infratest.ReadText(t, filepath.Join(project, filepath.FromSlash(rel)))
				if m := scafRendTokenRe.FindString(text); m != "" {
					t.Fatalf("%s contains unresolved token %q", rel, m)
				}
			}
			for _, rel := range []string{"README.md", "AGENTS.md"} {
				text := infratest.ReadText(t, filepath.Join(project, filepath.FromSlash(rel)))
				if strings.Contains(text, "\n\n\n") {
					t.Fatalf("%s contains triple newline", rel)
				}
			}

			infratest.GitCommitAll(t, project, "selected platform scaffold")
			before := infratest.TreeDigest(t, project)
			infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project)
			if got := infratest.TreeDigest(t, project); got != before {
				t.Fatalf("refresh was not idempotent: %s != %s", got, before)
			}

			if err := os.Remove(filepath.Join(project, "README.md")); err != nil {
				t.Fatalf("remove README.md: %v", err)
			}
			infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project)
			if scafRendLexists(filepath.Join(project, "README.md")) {
				t.Fatalf("refresh unexpectedly recreated deleted README.md")
			}

			markerPath := filepath.Join(project, ".keroack", "project.toml")
			infratest.WriteText(t, markerPath, infratest.ReadText(t, markerPath)+"platforms = \"unsupported\"\n")
			before = infratest.TreeDigest(t, project)
			infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project)
			if got := infratest.TreeDigest(t, project); got != before {
				t.Fatalf("refresh with retired platforms line mutated tree: %s != %s", got, before)
			}
		})
	}
}

func TestHeavyUnselectedPlatformSourcesStillReceiveFullPreflight(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		diagnostic string
	}{
		{"unknown-token", "__UNKNOWN_TOKEN__\n", "contains unresolved token"},
		{"missing-end", "# __IF_PLATFORM_WINDOWS__\nmissing end\n", "contains invalid platform blocks"},
		{
			"nested-blocks",
			"# __IF_PLATFORM_WINDOWS__\n# __IF_PLATFORM_LINUX__\n# __END_PLATFORM__\n# __END_PLATFORM__\n",
			"contains invalid platform blocks",
		},
		{"orphan-end", "# __END_PLATFORM__\n", "contains invalid platform blocks"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			infratest.WriteText(t, filepath.Join(source, "scaffold", "templates", "starter", "flutter-app", "windows", "invalid.txt"), tc.content)
			infratest.GitCommitAll(t, source, "malformed unselected platform source")
			project := filepath.Join(tmpDir, "selected linux")
			linux := "linux"
			res := infratest.IsolatedCreate(t, source, project, "flutter-app", infratest.IsolatedCreateOptions{
				Platforms:    &linux,
				AllowFailure: true,
			})
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit")
			}
			if !strings.Contains(res.Stderr, tc.diagnostic) {
				t.Fatalf("expected diagnostic %q in stderr, got:\n%s", tc.diagnostic, res.Stderr)
			}
			if scafRendLexists(project) {
				t.Fatalf("project %s must not exist on preflight failure", project)
			}
		})
	}
}

func TestHeavyEngineCreatesEveryStarterAndEmptyInitializedRepository(t *testing.T) {
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	sourceHead := strings.TrimSpace(infratest.Git(t, source, "rev-parse", "HEAD").Stdout)
	for _, starter := range infratest.GeneratedStarters {
		project := filepath.Join(tmpDir, starter)
		if starter == "python-library" {
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", project, err)
			}
			infratest.Git(t, project, "init", "-q", "-b", "different")
		}
		infratest.IsolatedCreate(t, source, project, starter, infratest.IsolatedCreateOptions{})
		markerMap := infratest.ReadTOMLMap(t, filepath.Join(project, ".keroack", "project.toml"))
		marker, _ := markerMap["project"].(map[string]any)
		if _, hasKind := marker["kind"]; hasKind {
			t.Fatalf("%s: project.toml must not contain kind: %#v", starter, marker)
		}
		if marker["id"] != starter {
			t.Fatalf("%s: project.toml id = %#v, want %q", starter, marker["id"], starter)
		}
		if head := strings.TrimSpace(infratest.Git(t, project, "symbolic-ref", "HEAD").Stdout); head != "refs/heads/main" {
			t.Fatalf("%s: HEAD = %q, want refs/heads/main", starter, head)
		}
		originURL := strings.TrimSpace(infratest.Git(t, filepath.Join(project, "third_party", "keroack", "infra"), "config", "--get", "remote.origin.url").Stdout)
		if originURL != "https://github.com/keroack/infra.git" {
			t.Fatalf("%s: submodule origin = %q", starter, originURL)
		}
		stage := infratest.Git(t, project, "ls-files", "--stage", "third_party/keroack/infra").Stdout
		wantPrefix := "160000 " + sourceHead + " 0\t"
		if !strings.HasPrefix(stage, wantPrefix) {
			t.Fatalf("%s: gitlink stage = %q, want prefix %q", starter, stage, wantPrefix)
		}
		infratest.RunCmd(t, infratest.CmdOptions{Dir: project}, "uv", "lock", "--directory", project, "--check")
		infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project, "--check")
		gotSettings := scafRendReadBytes(t, filepath.Join(project, ".vscode", "settings.json"))
		wantSettings := scafRendReadBytes(t, filepath.Join(project, ".vscode", "settings_recommended.json"))
		if !bytes.Equal(gotSettings, wantSettings) {
			t.Fatalf("%s: .vscode/settings.json differs from settings_recommended.json", starter)
		}
		if tracked := strings.TrimSpace(infratest.Git(t, project, "ls-files", ".vscode/settings.json").Stdout); tracked != "" {
			t.Fatalf("%s: .vscode/settings.json must not be tracked, got %q", starter, tracked)
		}
	}
}

func TestHeavyEngineCreationSignalCleansCandidateBeforePublication(t *testing.T) {
	cases := []struct {
		signalName     string
		expectedStatus int
	}{
		{"HUP", 129},
		{"INT", 130},
		{"TERM", 143},
	}
	for _, tc := range cases {
		t.Run(tc.signalName, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			fakeBin := filepath.Join(tmpDir, "fake tools")
			infratest.WriteStub(t, fakeBin, "uv", fmt.Sprintf("#!/bin/sh\nkill -s %s \"$PPID\"\nexec sleep 5\n", tc.signalName))
			temporary := filepath.Join(tmpDir, "temporaries")
			if err := os.MkdirAll(temporary, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", temporary, err)
			}
			destination := filepath.Join(tmpDir, "destination")
			res := infratest.IsolatedCreate(t, source, destination, "python-workspace", infratest.IsolatedCreateOptions{
				AllowFailure: true,
				Env: map[string]string{
					"PATH":   fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
					"TMPDIR": infratest.PosixPath(temporary),
				},
			})
			if res.ExitCode != tc.expectedStatus {
				t.Fatalf("signal %s: expected exit %d, got %d\nstderr:\n%s", tc.signalName, tc.expectedStatus, res.ExitCode, res.Stderr)
			}
			if scafRendLexists(destination) {
				t.Fatalf("signal %s: destination should not exist", tc.signalName)
			}
			tempEntries, err := os.ReadDir(temporary)
			if err != nil {
				t.Fatalf("readdir %s: %v", temporary, err)
			}
			if len(tempEntries) > 0 {
				t.Fatalf("signal %s: temporary dir not empty: %v", tc.signalName, tempEntries)
			}
			if probes := scafRendGlob(t, filepath.Join(tmpDir, ".keroack-symlink-probe-*")); len(probes) > 0 {
				t.Fatalf("signal %s: symlink probes left behind: %v", tc.signalName, probes)
			}
		})
	}
}

func TestHeavyEngineCreationDestinationRacePreservesForeignTreeAndIndex(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%v", existing), func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			fakeBin := filepath.Join(tmpDir, "fake tools")
			destination := filepath.Join(tmpDir, "destination")
			if existing {
				if err := os.MkdirAll(destination, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", destination, err)
				}
				infratest.Git(t, destination, "init", "-q", "-b", "original")
			}
			infratest.WriteStub(t, fakeBin, "uv",
				"#!/bin/sh\nmkdir -p \"$RACE_DESTINATION\"\nprintf foreign > \"$RACE_DESTINATION/foreign\"\nexit 0\n")
			res := infratest.IsolatedCreate(t, source, destination, "python-workspace", infratest.IsolatedCreateOptions{
				AllowFailure: true,
				Env: map[string]string{
					"PATH":             fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
					"RACE_DESTINATION": infratest.PosixPath(destination),
				},
			})
			if res.ExitCode == 0 {
				t.Fatalf("expected non-zero exit on destination race")
			}
			if got := scafRendReadBytes(t, filepath.Join(destination, "foreign")); !bytes.Equal(got, []byte("foreign")) {
				t.Fatalf("foreign file = %q, want foreign", got)
			}
			entries, err := os.ReadDir(destination)
			if err != nil {
				t.Fatalf("readdir %s: %v", destination, err)
			}
			var gotNames []string
			for _, e := range entries {
				gotNames = append(gotNames, e.Name())
			}
			slices.Sort(gotNames)
			wantNames := []string{"foreign"}
			if existing {
				wantNames = []string{".git", "foreign"}
			}
			if !slices.Equal(gotNames, wantNames) {
				t.Fatalf("destination entries = %v, want %v", gotNames, wantNames)
			}
			if existing {
				if head := strings.TrimSpace(infratest.Git(t, destination, "symbolic-ref", "HEAD").Stdout); head != "refs/heads/original" {
					t.Fatalf("HEAD = %q, want refs/heads/original", head)
				}
				if tracked := strings.TrimSpace(infratest.Git(t, destination, "ls-files").Stdout); tracked != "" {
					t.Fatalf("expected empty index, got %q", tracked)
				}
			}
		})
	}
}

func TestHeavyANewStarterRendersItsToolchainsCommittedValidation(t *testing.T) {
	tmpDir := t.TempDir()
	source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
	registryPath := filepath.Join(source, "scaffold", "templates", "registry.toml")
	infratest.WriteText(t, registryPath, infratest.ReadText(t, registryPath)+
		"\n[starters.python-tool]\ntoolchain = \"python\"\nlayers = [\"starter/python-workspace\"]\n")
	infratest.GitCommitAll(t, source, "declare a starter of an existing toolchain")
	infratest.WriteText(t, filepath.Join(source, "scaffold", "agents", "python.md"), "dirty worktree instructions\n")

	project := filepath.Join(tmpDir, "new project")
	infratest.IsolatedCreate(t, source, project, "python-tool", infratest.IsolatedCreateOptions{})
	if scafRendLexists(filepath.Join(source, "scaffold", "agents", "python-tool.md")) {
		t.Fatalf("python-tool.md should not exist")
	}
	agents := infratest.ReadText(t, filepath.Join(project, "AGENTS.md"))
	header, rendered, ok := strings.Cut(agents, "\n\n")
	if !ok || !strings.HasPrefix(header, "<!-- Rendered by Infra.") {
		t.Fatalf("unexpected AGENTS.md header: %q", header)
	}
	parts := []string{
		infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "agents", "base.md")),
		"## Validation",
		infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "agents", "python.md")),
		infratest.ReadText(t, filepath.Join(project, ".keroack", "agents.md")),
	}
	for i := range parts {
		parts[i] = strings.TrimRight(parts[i], "\n")
	}
	want := strings.Join(parts, "\n\n") + "\n"
	if rendered != want {
		t.Fatalf("rendered AGENTS.md mismatch:\ngot:\n%s\nwant:\n%s", rendered, want)
	}
}

func TestHeavyRefreshWritesAPackageComponentsVersionModuleOnlyWhereItMay(t *testing.T) {
	for _, existing := range []string{"absent", "earlier rendering", "hand-written", "mentioning Infra"} {
		t.Run(existing, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			project := filepath.Join(tmpDir, "components project")
			infratest.IsolatedCreate(t, source, project, "python-workspace", infratest.IsolatedCreateOptions{})
			rendered := scafRendReadBytes(t, infratest.RepoPath(t, "scaffold", "templates", "toolchain", "python-package", "version.py"))
			component := filepath.Join(project, "services", "core")
			if err := os.MkdirAll(component, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", component, err)
			}
			infratest.WriteText(t, filepath.Join(component, "pyproject.toml"),
				"[project]\nname = \"core\"\ndynamic = [\"version\"]\n\n[tool.pytest.ini_options]\n\n"+
					"[tool.hatch.version]\npath = \"version.py\"\n")
			infratest.WriteText(t, filepath.Join(component, "uv.lock"), "version = 1\n")
			infratest.WriteText(t, filepath.Join(component, "version.txt"), "v0.2.0\n")

			module := filepath.Join(component, "version.py")
			own := []byte("__version__ = \"0.2.0\"\n")
			if existing == "mentioning Infra" {
				own = append(own, []byte("# Not the module Infra renders this file from.\n")...)
			}
			switch existing {
			case "earlier rendering":
				infratest.WriteFile(t, module, bytes.Replace(rendered, []byte("__version__ ="), []byte("# an earlier revision\n__version__ ="), 1), 0o644)
			case "hand-written", "mentioning Infra":
				infratest.WriteFile(t, module, own, 0o644)
			}
			marker := filepath.Join(project, ".keroack", "project.toml")
			infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[components.core]\npath = \"services/core\"\n")
			infratest.GitCommitAll(t, project, "a package component")

			named := "services/core/version.py is the component's own"
			refreshed := infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project)
			checked := infratest.TryEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project, "--check")
			if checked.ExitCode != 0 {
				t.Fatalf("refresh --check failed (exit %d):\n%s%s", checked.ExitCode, checked.Stdout, checked.Stderr)
			}
			if existing == "hand-written" || existing == "mentioning Infra" {
				if got := scafRendReadBytes(t, module); !bytes.Equal(got, own) {
					t.Fatalf("hand-written version.py was overwritten")
				}
				if !strings.Contains(refreshed.Stderr, named) {
					t.Fatalf("expected %q in refresh stderr:\n%s", named, refreshed.Stderr)
				}
				if !strings.Contains(checked.Stderr, named) {
					t.Fatalf("expected %q in refresh --check stderr:\n%s", named, checked.Stderr)
				}
			} else {
				if got := scafRendReadBytes(t, module); !bytes.Equal(got, rendered) {
					t.Fatalf("version.py was not rendered from Infra template")
				}
				if !strings.Contains(refreshed.Stdout, "refreshed services/core/version.py") {
					t.Fatalf("expected 'refreshed services/core/version.py' in stdout:\n%s", refreshed.Stdout)
				}
				if strings.Contains(refreshed.Stderr+checked.Stderr, named) {
					t.Fatalf("unexpected %q in stderr:\n%s\n%s", named, refreshed.Stderr, checked.Stderr)
				}
			}
		})
	}
}

func TestHeavyRefreshWritesAComponentsVersionModuleOnlyBesideItsVersionTxt(t *testing.T) {
	for _, version := range []string{"missing", "linked"} {
		t.Run(version, func(t *testing.T) {
			tmpDir := t.TempDir()
			source := infratest.MakeIsolatedSource(t, tmpDir, "", nil)
			project := filepath.Join(tmpDir, "components project")
			infratest.IsolatedCreate(t, source, project, "python-workspace", infratest.IsolatedCreateOptions{})
			component := filepath.Join(project, "services", "core")
			if err := os.MkdirAll(component, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", component, err)
			}
			infratest.WriteText(t, filepath.Join(component, "pyproject.toml"),
				"[project]\nname = \"core\"\ndynamic = [\"version\"]\n\n[tool.pytest.ini_options]\n\n"+
					"[tool.hatch.version]\npath = \"version.py\"\n")
			infratest.WriteText(t, filepath.Join(component, "uv.lock"), "version = 1\n")
			if version == "linked" {
				infratest.WriteText(t, filepath.Join(component, "released.txt"), "v0.2.0\n")
				if err := os.Symlink("released.txt", filepath.Join(component, "version.txt")); err != nil {
					t.Fatalf("symlink version.txt: %v", err)
				}
			}
			marker := filepath.Join(project, ".keroack", "project.toml")
			infratest.WriteText(t, marker, infratest.ReadText(t, marker)+"\n[components.core]\npath = \"services/core\"\n")
			infratest.GitCommitAll(t, project, "a package component with its version.txt "+version)

			refreshed := infratest.RunEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project)
			checked := infratest.TryEngine(t, nil, source, "--infra", source, "project", "refresh", "--root", project, "--check")
			named := "services/core has no version.txt for Infra's version.py to read"
			if version == "linked" {
				info, err := os.Stat(filepath.Join(component, "version.py"))
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("expected version.py regular file, err=%v", err)
				}
				if checked.ExitCode != 0 {
					t.Fatalf("refresh --check failed:\n%s%s", checked.Stdout, checked.Stderr)
				}
				if strings.Contains(refreshed.Stdout+checked.Stdout, named) {
					t.Fatalf("unexpected %q in stdout:\n%s\n%s", named, refreshed.Stdout, checked.Stdout)
				}
			} else {
				if scafRendLexists(filepath.Join(component, "version.py")) {
					t.Fatalf("version.py must not be created when version.txt is missing")
				}
				if !strings.Contains(refreshed.Stdout, named) {
					t.Fatalf("expected %q in refresh stdout:\n%s", named, refreshed.Stdout)
				}
				if checked.ExitCode == 0 {
					t.Fatalf("expected refresh --check to fail when version.txt is missing")
				}
				if !strings.Contains(checked.Stdout, "drift: "+named) {
					t.Fatalf("expected 'drift: %s' in check stdout:\n%s", named, checked.Stdout)
				}
			}
		})
	}
}
