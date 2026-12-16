package strategy

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/win32"
)

func TestSuccessfulRootOverridePersistsAcrossInvocations(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	artifact, server := serveBytes(t, []byte("fake pinned jq executable"))
	platformID := hostPlatform()
	artifact.ID = "jq-" + platformID
	cat.Artifacts[artifact.ID] = artifact
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	p.HTTP = server.Client()
	custom := filepath.Join(layout.Home, "custom root")
	e := engine.Engine{Catalog: cat, Platform: platformID, Runtime: p}
	first, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: "jq", Roots: map[string]string{"jq": custom}})
	if err != nil || first.Failures != 0 || len(first.Installed) != 1 {
		t.Fatalf("install failed: %#v %v", first, err)
	}
	e.Runtime = newTestProduction(cat, layout)
	second, err := e.Execute(engine.Request{Action: engine.ActionVerify, SelectionKind: engine.SelectionPackage, Selection: "jq"})
	if err != nil || second.Failures != 0 {
		t.Fatalf("custom root lost: %#v %v", second, err)
	}
	state, _, err := p.readRootBases(platformID)
	if err != nil || state["jq"] != custom {
		t.Fatalf("selected root lost: %#v %v", state, err)
	}
	other := filepath.Join(layout.Home, "another root")
	if _, err := p.ResolveRoots([]catalog.Package{cat.Packages["jq"]}, platformID, map[string]string{"jq": other}); err == nil {
		t.Fatal("selected root relocated")
	}
	if _, err := os.Lstat(other); !os.IsNotExist(err) {
		t.Fatal("relocation touched destination")
	}
}

func TestAnInstalledRootServesTheNextCatalogThatWantsItsIdentity(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	artifact, server := serveBytes(t, []byte("fake pinned jq executable"))
	platformID := hostPlatform()
	artifact.ID = "jq-" + platformID
	cat.Artifacts[artifact.ID] = artifact
	layout := testLayout(t)
	install := func(cat *catalog.Catalog, roots map[string]string) {
		t.Helper()
		p := newTestProduction(cat, layout)
		p.HTTP = server.Client()
		e := engine.Engine{Catalog: cat, Platform: platformID, Runtime: p}
		if result, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: "jq", Roots: roots}); err != nil || result.Failures != 0 {
			t.Fatalf("install failed: %#v %v", result, err)
		}
	}
	resolve := func(cat *catalog.Catalog) string {
		t.Helper()
		roots, err := newTestProduction(cat, layout).ResolveRoots([]catalog.Package{cat.Packages["jq"]}, platformID, nil)
		if err != nil {
			t.Fatal(err)
		}
		return roots["jq"]
	}
	custom := filepath.Join(layout.Home, "custom root")
	install(cat, map[string]string{"jq": custom})
	defaultRoot := filepath.Join(layout.Packages, "jq", packageVersion(cat.Packages["jq"], platformID))

	// A pin bump that leaves jq's identity alone keeps it where it is installed.
	next := *cat
	next.Digest = strings.Repeat("f", 64)
	if got := resolve(&next); got != custom {
		t.Fatalf("the next catalog lost the installed root: %s", got)
	}
	e := engine.Engine{Catalog: &next, Platform: platformID, Runtime: newTestProduction(&next, layout)}
	if result, err := e.Execute(engine.Request{Action: engine.ActionVerify, SelectionKind: engine.SelectionPackage, Selection: "jq"}); err != nil || result.Failures != 0 {
		t.Fatalf("the next catalog cannot verify the installed root: %#v %v", result, err)
	}

	// A catalog that wants another identity does not adopt it.
	changed := next
	changed.Digest = strings.Repeat("e", 64)
	changed.Artifacts = maps.Clone(cat.Artifacts)
	other := artifact
	other.SHA256 = strings.Repeat("0", 64)
	changed.Artifacts[artifact.ID] = other
	if got := resolve(&changed); got != defaultRoot {
		t.Fatalf("a catalog adopted a root with another identity: %s", got)
	}

	// A root a catalog remembers stays its own.
	own := next
	own.Digest = strings.Repeat("0", 64)
	ownRoot := filepath.Join(layout.Home, "own root")
	install(&own, map[string]string{"jq": ownRoot})
	if got := resolve(&own); got != ownRoot {
		t.Fatalf("another catalog's root displaced this catalog's remembered root: %s", got)
	}

	// An install at the catalog's default stays what selects it.
	install(&next, map[string]string{"jq": defaultRoot})
	if got := resolve(&next); got != defaultRoot {
		t.Fatalf("another catalog's root displaced this catalog's default install: %s", got)
	}
}

func TestADefaultRootIsNotRememberedAndStaysSelectedByItsInstall(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	artifact, server := serveBytes(t, []byte("fake pinned jq executable"))
	platformID := hostPlatform()
	artifact.ID = "jq-" + platformID
	cat.Artifacts[artifact.ID] = artifact
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	p.HTTP = server.Client()
	// A remembered default root goes at the next write.
	statePath, err := p.rootBasesPath(platformID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"schema":1,"roots":[{"unit":"jq","base":"` + strings.ReplaceAll(filepath.Join(layout.Packages, "jq", packageVersion(cat.Packages["jq"], platformID)), `\`, `\\`) + `"}]}` + "\n"
	if err := os.WriteFile(statePath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	e := engine.Engine{Catalog: cat, Platform: platformID, Runtime: p}
	result, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: "jq"})
	if err != nil || result.Failures != 0 || len(result.Installed) != 1 {
		t.Fatalf("install failed: %#v %v", result, err)
	}
	state, _, err := p.readRootBases(platformID)
	if err != nil || len(state) != 0 {
		t.Fatalf("a default root was remembered: %#v %v", state, err)
	}
	// Installed at its default, the unit is not relocated by a later override.
	other := filepath.Join(layout.Home, "another root")
	if _, err := newTestProduction(cat, layout).ResolveRoots([]catalog.Package{cat.Packages["jq"]}, platformID, map[string]string{"jq": other}); err == nil || !strings.Contains(err.Error(), "relocation is not supported") {
		t.Fatalf("a default install relocated: %v", err)
	}
}

func TestRememberedRootsOutliveTheEnginesThatShareThem(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	artifact, server := serveBytes(t, []byte("fake pinned jq executable"))
	platformID := hostPlatform()
	artifact.ID = "jq-" + platformID
	cat.Artifacts[artifact.ID] = artifact
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	p.HTTP = server.Client()
	statePath, err := p.rootBasesPath(platformID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		t.Fatal(err)
	}
	// A newer engine's unit this catalog lacks, and an older engine's record of a default root.
	newer := filepath.Join(layout.Home, "newer tool")
	quote := func(path string) string { return strings.ReplaceAll(path, `\`, `\\`) }
	shared := `{"schema":1,"roots":[{"unit":"newer-tool","base":"` + quote(newer) + `"},{"unit":"sccache","base":"` + quote(filepath.Join(layout.Packages, "sccache", packageVersion(cat.Packages["sccache"], platformID))) + `"}]}` + "\n"
	if err := os.WriteFile(statePath, []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}
	e := engine.Engine{Catalog: cat, Platform: platformID, Runtime: p}
	result, err := e.Execute(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionPackage, Selection: "jq", Roots: map[string]string{"jq": filepath.Join(layout.Home, "custom root")}})
	if err != nil || result.Failures != 0 || len(result.Installed) != 1 {
		t.Fatalf("a record this catalog lacks stopped the install: %#v %v", result, err)
	}
	state, _, err := p.readRootBases(platformID)
	if err != nil || state["newer-tool"] != newer || state["jq"] == "" {
		t.Fatalf("a newer engine's record was lost: %#v %v", state, err)
	}
	if _, recorded := state["sccache"]; recorded {
		t.Fatal("an older engine's record of a default root survived the next write")
	}
}

// legacyRootUnits are the root units of the oldest Infra pin (e8e5e333), the only ones the
// machine-wide root state could relocate.
var legacyRootUnits = map[string]bool{
	"act": true, "android": true, "buf": true, "cargo": true, "chrome": true, "direnv": true,
	"flutter": true, "gh": true, "gitleaks": true, "go": true, "helm": true, "jdk": true, "jq": true,
	"kind": true, "kubectl": true, "node": true, "powershell": true, "python": true, "ripgrep": true,
	"rustup": true, "uv": true, "yq": true,
}

func TestRootUnitsOlderPinsLackMoveFromTheirDefaultRoot(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	overrides := map[string]string{}
	for unit := range cat.RootUnits {
		if !legacyRootUnits[unit] {
			overrides[unit] = filepath.Join(layout.Home, "custom "+unit)
		}
	}
	if len(overrides) == 0 {
		t.Fatal("every catalog root unit is one the oldest pin reads")
	}
	roots, err := newTestProduction(cat, layout).ResolveRoots([]catalog.Package{cat.Packages["sccache"]}, hostPlatform(), overrides)
	if err != nil {
		t.Fatalf("a catalog unit stayed at its default: %v", err)
	}
	for unit, base := range overrides {
		if roots[unit] != base {
			t.Fatalf("%s resolved to %s, not %s", unit, roots[unit], base)
		}
	}
}

func TestRememberedRootsBelongToTheirCatalog(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	otherCatalog := *cat
	otherCatalog.Digest = strings.Repeat("f", 64)
	layout := testLayout(t)
	pkg := cat.Packages["jq"]
	const platform = "linux-x64"
	legacyPath := filepath.Join(layout.State, "root-overrides-"+platform+".json")
	legacy := `{"schema":1,"roots":[{"unit":"jq","base":"` + strings.ReplaceAll(filepath.Join(layout.Home, "older pin"), `\`, `\\`) + `"}]}` + "\n"
	if err := os.MkdirAll(layout.State, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	remember := func(p *Production, base string) string {
		t.Helper()
		roots, err := p.ResolveRoots([]catalog.Package{pkg}, platform, map[string]string{"jq": base})
		if err != nil {
			t.Fatalf("another catalog's root selection constrained this one: %v", err)
		}
		if err := p.PublishEnv(pkg, platform, roots); err != nil {
			t.Fatal(err)
		}
		environment, err := p.Environment([]catalog.Package{pkg}, platform, roots)
		if err != nil {
			t.Fatal(err)
		}
		state, err := os.ReadFile(environment.WatchFiles[0])
		if err != nil || !strings.Contains(string(state), strings.ReplaceAll(base, `\`, `\\`)) {
			t.Fatalf("watched root state %s does not hold its catalog's root: %q %v", environment.WatchFiles[0], state, err)
		}
		return environment.WatchFiles[0]
	}
	first, second := newTestProduction(cat, layout), newTestProduction(&otherCatalog, layout)
	firstState := remember(first, filepath.Join(layout.Home, "first catalog"))
	firstBytes, err := os.ReadFile(firstState)
	if err != nil {
		t.Fatal(err)
	}
	if defaults, err := second.ResolveRoots([]catalog.Package{pkg}, platform, nil); err != nil || defaults["jq"] != filepath.Join(layout.Packages, "jq", packageVersion(cat.Packages["jq"], platform)) {
		t.Fatalf("another catalog's selection leaked: %#v %v", defaults, err)
	}
	secondState := remember(second, filepath.Join(layout.Home, "second catalog"))
	if secondState == firstState || secondState == legacyPath {
		t.Fatalf("catalogs share root state: %s", secondState)
	}
	if after, err := os.ReadFile(firstState); err != nil || string(after) != string(firstBytes) {
		t.Fatalf("another catalog changed this catalog's roots: %q %v", after, err)
	}
	if after, err := os.ReadFile(legacyPath); err != nil || string(after) != legacy {
		t.Fatalf("legacy root state changed: %q %v", after, err)
	}
	if _, err := second.ResolveRoots([]catalog.Package{pkg}, platform, map[string]string{"jq": filepath.Join(layout.Home, "moved")}); err == nil || !strings.Contains(err.Error(), "relocation is not supported") {
		t.Fatalf("a catalog's remembered root relocated: %v", err)
	}
}

func TestRootOverrideStateRejectsSymlinkedDirectories(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{"", "catalogs", filepath.Join("catalogs", cat.Digest)} {
		layout := testLayout(t)
		linked := filepath.Join(layout.State, relative)
		if err := os.MkdirAll(filepath.Dir(linked), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), linked); err != nil {
			t.Skip("symlinks unavailable")
		}
		p := newTestProduction(cat, layout)
		path, _ := p.rootBasesPath("linux-x64")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{\"schema\":1,\"roots\":[]}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := p.ResolveRoots([]catalog.Package{cat.Packages["jq"]}, "linux-x64", nil); err == nil {
			t.Fatalf("root selection followed a symlinked directory: %s", linked)
		}
	}
}

func TestRootOverrideStateRejectsCorruptionWithoutMutation(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`not-json`, `[{"unit":"jq","base":"relative"}]`, `[{"unit":"retired-tool","base":"relative"}]`, `[{"unit":"../retired-tool","base":"/tmp/base"}]`, `[{"unit":"retired-tool","base":"/tmp/base;command"}]`, `[{"unit":"retired-tool","base":"/tmp/first"},{"unit":"retired-tool","base":"/tmp/second"}]`, strings.Repeat("x", 65537)} {
		t.Run(body[:min(len(body), 25)], func(t *testing.T) {
			p := newTestProduction(cat, testLayout(t))
			path, _ := p.rootBasesPath("linux-x64")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			e := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: p}
			for _, action := range []engine.Action{engine.ActionVerify, engine.ActionInstall} {
				result, err := e.Execute(engine.Request{Action: action, SelectionKind: engine.SelectionPackage, Selection: "jq"})
				if err == nil || len(result.Probed) != 0 || len(result.Installed) != 0 {
					t.Fatalf("corrupt state allowed work: %#v %v", result, err)
				}
			}
			after, _ := os.ReadFile(path)
			if string(after) != body {
				t.Fatal("corrupt state was replaced")
			}
		})
	}
}

func TestRootOverridePublicationPreservesConcurrentSelection(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
	pkg := cat.Packages["jq"]
	base := filepath.Join(layout.Home, "first")
	other := filepath.Join(layout.Home, "second")
	for _, p := range []*Production{first, second} {
		if _, err := p.ResolveRoots([]catalog.Package{pkg}, "linux-x64", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := second.persistRootBases(pkg, "linux-x64", map[string]string{"jq": other}); err != nil {
		t.Fatal(err)
	}
	if err := first.persistRootBases(pkg, "linux-x64", map[string]string{"jq": base}); err == nil {
		t.Fatal("concurrent selected root was replaced")
	}
	saved, _, err := first.readRootBases("linux-x64")
	if err != nil || saved["jq"] != other {
		t.Fatalf("concurrent root not preserved: %#v %v", saved, err)
	}
}

func TestPublishEnvRejectsStaleRootsWithoutChangingEnvironment(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	pkg := cat.Packages["jq"]

	t.Run("shell profile", func(t *testing.T) {
		layout := testLayout(t)
		first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
		firstRoots, winningRoots := resolveConflictingRoots(t, first, second, pkg, "linux-x64")
		if err := second.PublishEnv(pkg, "linux-x64", winningRoots); err != nil {
			t.Fatal(err)
		}
		profile := layout.Profiles[0].Path
		winningProfile, err := os.ReadFile(profile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(winningProfile), winningRoots["jq"]) {
			t.Fatalf("winning shell profile does not use saved root: %s", winningProfile)
		}
		if err := first.PublishEnv(pkg, "linux-x64", firstRoots); err == nil {
			t.Fatal("stale-root publisher unexpectedly succeeded")
		}
		assertWinningRoot(t, second, "linux-x64", winningRoots["jq"])
		after, err := os.ReadFile(profile)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(winningProfile) {
			t.Fatal("rejected stale root publication changed the winning shell profile")
		}
	})

	t.Run("GitHub Actions files", func(t *testing.T) {
		layout := testLayout(t)
		layout.Profiles = nil
		envFile := filepath.Join(layout.Home, "github-env")
		pathFile := filepath.Join(layout.Home, "github-path")
		if err := os.WriteFile(envFile, []byte("EXISTING=value\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pathFile, []byte("/existing/path\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GITHUB_ENV", envFile)
		t.Setenv("GITHUB_PATH", pathFile)
		first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
		first.Publisher.Target, second.Publisher.Target = PublisherGitHub, PublisherGitHub
		firstRoots, winningRoots := resolveConflictingRoots(t, first, second, pkg, "linux-x64")
		if err := second.PublishEnv(pkg, "linux-x64", winningRoots); err != nil {
			t.Fatal(err)
		}
		winningEnv, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		winningPath, err := os.ReadFile(pathFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(winningPath), winningRoots["jq"]) {
			t.Fatalf("winning Actions path does not use saved root: %s", winningPath)
		}
		if err := first.PublishEnv(pkg, "linux-x64", firstRoots); err == nil {
			t.Fatal("stale-root publisher unexpectedly succeeded")
		}
		assertWinningRoot(t, second, "linux-x64", winningRoots["jq"])
		afterEnv, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		afterPath, err := os.ReadFile(pathFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterEnv) != string(winningEnv) || string(afterPath) != string(winningPath) {
			t.Fatal("rejected stale root publication changed the winning Actions environment")
		}
	})

	t.Run("Windows profiles and registry", func(t *testing.T) {
		layout := testLayout(t)
		layout.PlatformOS = "windows"
		layout.Profiles = []ShellProfile{{Path: filepath.Join(layout.Home, "profile.ps1"), Shell: ShellPowerShell}}
		store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{
			"Path": {Value: `C:\Windows`, Kind: win32.RegistryExpandString, Exists: true},
		})
		first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
		first.Publisher = DefaultPublisher{Layout: layout, Target: PublisherUser, userEnvironment: store}
		second.Publisher = DefaultPublisher{Layout: layout, Target: PublisherUser, userEnvironment: store}
		firstRoots, winningRoots := resolveConflictingRoots(t, first, second, pkg, "windows-x64")
		if err := second.PublishEnv(pkg, "windows-x64", winningRoots); err != nil {
			t.Fatal(err)
		}
		profile := layout.Profiles[0].Path
		winningProfile, err := os.ReadFile(profile)
		if err != nil {
			t.Fatal(err)
		}
		winningPath, err := store.Get("Path")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(winningProfile), winningRoots["jq"]) || !strings.Contains(winningPath.Value, winningRoots["jq"]) {
			t.Fatalf("winning Windows environment does not use saved root: profile=%s Path=%q", winningProfile, winningPath.Value)
		}
		if err := first.PublishEnv(pkg, "windows-x64", firstRoots); err == nil {
			t.Fatal("stale-root publisher unexpectedly succeeded")
		}
		assertWinningRoot(t, second, "windows-x64", winningRoots["jq"])
		afterProfile, err := os.ReadFile(profile)
		if err != nil {
			t.Fatal(err)
		}
		afterPath, err := store.Get("Path")
		if err != nil {
			t.Fatal(err)
		}
		if string(afterProfile) != string(winningProfile) || afterPath != winningPath {
			t.Fatal("rejected stale root publication changed the winning Windows environment")
		}
	})
}

func TestPublishEnvRollsBackEnvironmentWhenRootStateCannotCommit(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	const original = "user profile\n"
	if err := os.WriteFile(layout.Profiles[0].Path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, layout)
	pkg := cat.Packages["jq"]
	roots, err := p.ResolveRoots([]catalog.Package{pkg}, "linux-x64", map[string]string{
		"jq": filepath.Join(layout.Home, "custom root"),
	})
	if err != nil {
		t.Fatal(err)
	}
	rootState, err := p.rootBasesPath("linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	p.Publisher = DefaultPublisher{
		Layout:          layout,
		Target:          PublisherUser,
		userEnvironment: newFakeUserEnvironment(nil),
		beforeCommit: func(kind, target string, index int) error {
			if kind == "file" && target == rootState {
				return errors.New("injected root-state failure")
			}
			return nil
		},
	}
	if err := p.PublishEnv(pkg, "linux-x64", roots); err == nil || !strings.Contains(err.Error(), "injected root-state failure") {
		t.Fatalf("root-state failure was not returned: %v", err)
	}
	if profile, err := os.ReadFile(layout.Profiles[0].Path); err != nil || string(profile) != original {
		t.Fatalf("environment was not rolled back: %q, %v", profile, err)
	}
	if _, err := os.Lstat(rootState); !os.IsNotExist(err) {
		t.Fatalf("failed root state was published: %v", err)
	}
}

func TestPublishEnvCommitsEnvironmentAndRootStateTogether(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	pkg := cat.Packages["jq"]
	roots, err := p.ResolveRoots([]catalog.Package{pkg}, "linux-x64", map[string]string{
		"jq": filepath.Join(layout.Home, "custom root"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.PublishEnv(pkg, "linux-x64", roots); err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile(layout.Profiles[0].Path)
	if err != nil || !strings.Contains(string(profile), shellQuote(roots["jq"])+":") {
		t.Fatalf("published environment = %q, %v", profile, err)
	}
	assertWinningRoot(t, p, "linux-x64", roots["jq"])
}

func TestRootOnlyPublicationPreservesExistingOwnerBlock(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	pkg := cat.Packages["git"]
	pkg.CompanionRoots = map[string][]string{"linux-x64": {"jq"}}
	if err := p.Publisher.Publish(PublicationRequest{Owner: pkg.ID, PathEntries: []string{filepath.Join(layout.Home, "existing git")}}); err != nil {
		t.Fatal(err)
	}
	profile := layout.Profiles[0].Path
	before, err := os.ReadFile(profile)
	if err != nil {
		t.Fatal(err)
	}
	roots, err := p.ResolveRoots([]catalog.Package{pkg}, "linux-x64", map[string]string{"jq": filepath.Join(layout.Home, "root only")})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.PublishEnv(pkg, "linux-x64", roots); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(profile); err != nil || string(after) != string(before) {
		t.Fatalf("root-only publication rewrote owner block: %q %v", after, err)
	}
	assertWinningRoot(t, p, "linux-x64", roots["jq"])
	if p.rootSnapshot["jq"] != roots["jq"] {
		t.Fatal("committed root was not retained in the runtime snapshot")
	}
}

func resolveConflictingRoots(t *testing.T, first, second *Production, pkg catalog.Package, platformID string) (map[string]string, map[string]string) {
	t.Helper()
	firstBase := filepath.Join(first.Layout.Home, "first base")
	winningBase := filepath.Join(first.Layout.Home, "winning base")
	firstRoots, err := first.ResolveRoots([]catalog.Package{pkg}, platformID, map[string]string{"jq": firstBase})
	if err != nil {
		t.Fatal(err)
	}
	winningRoots, err := second.ResolveRoots([]catalog.Package{pkg}, platformID, map[string]string{"jq": winningBase})
	if err != nil {
		t.Fatal(err)
	}
	return firstRoots, winningRoots
}

func assertWinningRoot(t *testing.T, production *Production, platformID, want string) {
	t.Helper()
	saved, _, err := production.readRootBases(platformID)
	if err != nil {
		t.Fatal(err)
	}
	if saved["jq"] != want {
		t.Fatalf("saved jq root = %q, want %q", saved["jq"], want)
	}
}

func TestDefaultRootPublicationRejectsNewConcurrentOverride(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
	pkg := cat.Packages["jq"]
	platform := hostPlatform()
	defaults, err := first.ResolveRoots([]catalog.Package{pkg}, platform, nil)
	if err != nil || defaults["jq"] != filepath.Join(layout.Packages, "jq", packageVersion(cat.Packages["jq"], platform)) {
		t.Fatalf("default root selection: %v %v", defaults, err)
	}
	winner := filepath.Join(layout.Home, "winning root")
	selected, err := second.ResolveRoots([]catalog.Package{pkg}, platform, map[string]string{"jq": winner})
	if err != nil {
		t.Fatal(err)
	}
	second.Publisher.Target = PublisherGitHub
	envFile, pathFile := filepath.Join(layout.Home, "env"), filepath.Join(layout.Home, "path")
	t.Setenv("GITHUB_ENV", envFile)
	t.Setenv("GITHUB_PATH", pathFile)
	if err := second.PublishEnv(pkg, platform, selected); err != nil {
		t.Fatal(err)
	}
	if err := first.PublishEnv(pkg, platform, defaults); err == nil || !strings.Contains(err.Error(), "root override changed") {
		t.Fatalf("stale default selection published: %v", err)
	}
	assertWinningRoot(t, first, platform, winner)
	if _, err := os.Lstat(layout.Profiles[0].Path); !os.IsNotExist(err) {
		t.Fatalf("rejected default selection changed user profile: %v", err)
	}
}

func TestEarlierPublicationDoesNotAcceptChangedLaterRoot(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	first, second := newTestProduction(cat, layout), newTestProduction(cat, layout)
	jq, uv := cat.Packages["jq"], cat.Packages["uv"]
	platform := hostPlatform()
	defaults, err := first.ResolveRoots([]catalog.Package{jq, uv}, platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := second.ResolveRoots([]catalog.Package{uv}, platform, map[string]string{"uv": filepath.Join(layout.Home, "concurrent uv")})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.PublishEnv(uv, platform, selected); err != nil {
		t.Fatal(err)
	}
	if err := first.PublishEnv(jq, platform, defaults); err != nil {
		t.Fatalf("unrelated package publication failed: %v", err)
	}
	before, err := os.ReadFile(layout.Profiles[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.PublishEnv(uv, platform, defaults); err == nil || !strings.Contains(err.Error(), "root override changed") {
		t.Fatalf("earlier publication accepted a stale later root: %v", err)
	}
	after, err := os.ReadFile(layout.Profiles[0].Path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("stale later root changed the user environment: %v", err)
	}
}

func TestHeavyRootAddressKeepsPhysicalAncestorsAndTargetCase(t *testing.T) {
	base := t.TempDir()
	physical := filepath.Join(base, "Physical")
	alias := filepath.Join(base, "Alias")
	if err := os.Mkdir(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	// Canonicalize the temporary directory too (for hosts whose temp root is an alias).
	physical, err := filepath.EvalSymlinks(physical)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"linux-s390x", "macos-arm64", "windows-x64", "windows-s390x", "windows", "unknown"} {
		want := filepath.Join(physical, "Missing", "SDK")
		if runtime.GOOS == "windows" || strings.HasPrefix(target, "windows-") {
			want = strings.ToLower(want)
		}
		got, err := rootAddress(filepath.Join(alias, "Missing", "SDK"), target)
		if err != nil || got != want {
			t.Errorf("%s: %q %v; want %q", target, got, err, want)
		}
	}
	// The replaceable payload itself is never followed, even when it exists as a link.
	payload := filepath.Join(physical, "Payload")
	if err := os.Symlink(base, payload); err != nil {
		t.Fatal(err)
	}
	want := payload
	if runtime.GOOS == "windows" {
		want = strings.ToLower(want)
	}
	if got, err := rootAddress(filepath.Join(alias, "Payload"), "linux-x64"); err != nil || got != want {
		t.Fatalf("payload followed: %q %v; want %q", got, err, want)
	}
}
