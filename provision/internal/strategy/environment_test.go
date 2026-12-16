package strategy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

// jdkRelease is the release file a JDK at the catalog's pin carries.
func jdkRelease(pkg catalog.Package) []byte {
	version, _, _ := strings.Cut(*pkg.Pin, "+")
	return []byte("JAVA_RUNTIME_VERSION=\"" + *pkg.Pin + "\"\nJAVA_VERSION=\"" + version + "\"\n")
}

// The managed Go publishes the go-build and go-mod families' folders, which the machine
// configuration resolves, as direnv and the cleanup units name them, so Go run outside a
// project's environment, from the shell profile alone, builds and downloads there and not in
// Go's own defaults; a configuration that resolves neither publishes neither.
func TestTheManagedGoPublishesItsCacheFamilies(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := hostPlatform()
	goPackage := cat.Packages["go"]
	root, err := layout.packageRoot(cat, goPackage, platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	build, modules := filepath.Join(layout.Home, "cache", "go-build"), filepath.Join(layout.Home, "cache", "go-mod")
	p.CacheVariables = map[string]string{"GOCACHE": build, "GOMODCACHE": modules, "UV_CACHE_DIR": filepath.Join(layout.Home, "cache", "uv")}
	published, _, _, err := p.environmentFor(goPackage, platformID, nil, root)
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]string{{"GOCACHE", build}, {"GOMODCACHE", modules}}; !slices.Equal(published, want) {
		t.Errorf("Go publishes %v, want %v", published, want)
	}
	// A project's environment, which direnv loads, takes them as the shell profile does.
	clearEnvironmentCriticalFiles(cat, goPackage, platformID)
	prepareEnvironmentPackage(t, p, goPackage, platformID, nil)
	if err := os.WriteFile(filepath.Join(root, "VERSION"), []byte("go"+packageVersion(goPackage, platformID)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	environment, err := p.Environment([]catalog.Package{goPackage}, platformID, nil)
	if err != nil || environment.Variables["GOCACHE"] != build || environment.Variables["GOMODCACHE"] != modules {
		t.Errorf("Go's project environment holds %v (%v), want GOCACHE %s and GOMODCACHE %s", environment.Variables, err, build, modules)
	}
	p.CacheVariables = nil
	if published, _, _, err = p.environmentFor(goPackage, platformID, nil, root); err != nil || len(published) > 0 {
		t.Errorf("Go without configured cache families publishes %v (%v)", published, err)
	}
}

type delayedSccache struct{ RawSccache }

func (s delayedSccache) Describe(p *Production, pkg catalog.Package, platformID string, roots map[string]string, root string) (SccacheEnvironment, error) {
	time.Sleep(1500 * time.Millisecond)
	return s.RawSccache.Describe(p, pkg, platformID, roots, root)
}

func TestEnvironmentChecksPackagesConcurrentlyInSelectionOrder(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	platform := hostPlatform()
	python, wrapper := cat.Packages["python"], cat.Packages["sccache"]
	// Give Python's UV check a smaller catalog weight than the wrapper.
	uv := cat.Packages["uv"]
	python.Artifacts = uv.Artifacts
	digest := sha256Hex([]byte("test executable"))
	small, err := p.artifactFor(uv, platform)
	if err != nil {
		t.Fatal(err)
	}
	small.Size = new(int64(1))
	small.CriticalFiles = []catalog.CriticalFile{{Path: *small.InstalledExecutable, SHA256: digest}}
	cat.Artifacts[small.ID] = small
	prepareEnvironmentPackage(t, p, uv, platform, nil)
	prepareEnvironmentPackage(t, p, python, platform, nil)
	root := mustEnvironmentRoot(t, p, python, platform, nil)
	version := packageVersion(python, platform)
	interpreter := filepath.Join(root, "cpython-"+version, "bin", "python3")
	if hostIsWindows() {
		interpreter = filepath.Join(root, "cpython-"+version, "python.exe")
	}
	writeEnvironmentExecutable(t, interpreter)
	body, _ := json.Marshal([]map[string]string{{"version": version, "implementation": "cpython", "path": interpreter}})
	p.Sccache = delayedSccache{}
	wrapperRoot := mustEnvironmentRoot(t, p, wrapper, platform, nil)
	want := []string{filepath.Dir(interpreter), wrapperRoot}
	artifact, err := p.artifactFor(wrapper, platform)
	if err != nil {
		t.Fatal(err)
	}
	for _, strategy := range []catalog.StrategyID{catalog.StrategyDirectArchive, catalog.StrategyDirectExecutable} {
		t.Run(string(strategy), func(t *testing.T) {
			wrapper, artifact := wrapper, artifact
			wrapper.Strategy = strategy
			artifact.CriticalFiles = []catalog.CriticalFile{{Path: *artifact.InstalledExecutable, SHA256: digest}}
			if strategy == catalog.StrategyDirectExecutable {
				wrapper.Probe.Kind = catalog.ProbeCommandVersion
				artifact.CriticalFiles, artifact.SHA256 = nil, digest
				if err := writeReceipt(filepath.Join(wrapperRoot, "receipt"), digest+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			cat.Artifacts[artifact.ID] = artifact
			prepareEnvironmentPackage(t, p, wrapper, platform, nil)
			check := func(count int, delay time.Duration) {
				p.RunEnvironment = func(context.Context, string, []string, []string) (CommandResult, error) {
					time.Sleep(delay)
					return CommandResult{Stdout: string(body)}, nil
				}
				packages := append(slices.Repeat([]catalog.Package{python}, count), wrapper)
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					got, err := p.Environment(packages, platform, nil)
					if err != nil || !slices.Equal(got.Paths, want) {
						t.Fatalf("paths = %v (%v), want %v", got.Paths, err, want)
					}
					if i := slices.Index(got.WatchFiles, interpreter); i < 0 || i >= slices.Index(got.WatchFiles, wrapperRoot) {
						t.Fatalf("expected Python watch before sccache: %v", got.WatchFiles)
					}
					if elapsed := time.Since(start); elapsed != 2*time.Second {
						t.Fatalf("discovery took %s, want all checks to finish in 2s", elapsed)
					}
				})
			}
			check(1, 2*time.Second) // The last selection finishes first.
			check(6, time.Second)   // The 1.5s check must start in the first wave.
		})
	}
}

func TestEnvironmentActivatesPinnedPackageFamiliesReadOnly(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	// The cache families' folders the machine configuration resolves, which packages publish.
	p.CacheVariables = map[string]string{"PYTHONPYCACHEPREFIX": filepath.Join(layout.Home, "generated", "python-bytecode"),
		"CARGO_HOME": filepath.Join(layout.Home, "cargo family"), "UV_CACHE_DIR": filepath.Join(layout.Home, "uv")}
	platformID := hostPlatform()
	packages := []catalog.Package{
		cat.Packages["android"], cat.Packages["jdk"], cat.Packages["node"],
		cat.Packages["python"], cat.Packages["rust"],
	}
	for _, pkg := range packages {
		clearEnvironmentCriticalFiles(cat, pkg, platformID)
		prepareEnvironmentPackage(t, p, pkg, platformID, nil)
	}
	prepareAndroidEnvironmentFiles(t, p, cat.Packages["android"], platformID, nil)
	prepareNativeEnvironmentComponents(t, p, cat.Packages["node"], platformID, nil)
	prepareNativeEnvironmentComponents(t, p, cat.Packages["rust"], platformID, nil)
	jdkRoot := mustEnvironmentRoot(t, p, cat.Packages["jdk"], platformID, nil)
	if err := os.WriteFile(filepath.Join(jdkRoot, "release"), jdkRelease(cat.Packages["jdk"]), 0o644); err != nil {
		t.Fatal(err)
	}
	pythonRoot, _ := layout.packageRoot(cat, cat.Packages["python"], platformID, nil)
	pythonVersion := packageVersion(cat.Packages["python"], platformID)
	python := filepath.Join(pythonRoot, "cpython-"+pythonVersion, "bin", "python3")
	if hostIsWindows() {
		python = filepath.Join(pythonRoot, "cpython-"+pythonVersion, "python.exe")
	}
	writeEnvironmentExecutable(t, python)
	uvRoot, _ := layout.packageRoot(cat, cat.Packages["uv"], platformID, nil)
	uvArtifact, _ := p.artifactFor(cat.Packages["uv"], platformID)
	uv := filepath.Join(uvRoot, filepath.FromSlash(*uvArtifact.InstalledExecutable))
	uvPayload := []byte("valid pinned uv")
	uvArtifact.CriticalFiles = []catalog.CriticalFile{{Path: *uvArtifact.InstalledExecutable, SHA256: sha256Hex(uvPayload)}}
	cat.Artifacts[uvArtifact.ID] = uvArtifact
	writeEnvironmentExecutableBytes(t, uv, uvPayload)
	if err := writeReceipt(p.packageReceiptPath(uvRoot, "uv"), p.packageReceiptContents(cat.Packages["uv"], platformID)); err != nil {
		t.Fatal(err)
	}
	markEnvironmentOwner(t, p, cat.Packages["uv"], platformID, uvRoot)
	p.RunEnvironment = func(ctx context.Context, name string, arguments, environment []string) (CommandResult, error) {
		if _, bounded := ctx.Deadline(); !bounded {
			return CommandResult{}, errors.New("Python discovery has no deadline")
		}
		if !slices.Contains(arguments, "--no-python-downloads") || !slices.Contains(arguments, "--no-cache") {
			return CommandResult{}, errors.New("Python discovery must disable downloads and caching")
		}
		entry := map[string]string{"version": pythonVersion, "implementation": "cpython", "path": python}
		body, _ := json.Marshal([]map[string]string{entry, entry})
		return CommandResult{Stdout: string(body)}, nil
	}
	if !physicalFile(uv) || !presentExecutable(python, pythonRoot) {
		t.Fatalf("Python fixtures are not physically ready: uv=%t python=%t", physicalFile(uv), presentExecutable(python, pythonRoot))
	}
	if found := p.environmentPythonExecutable(cat.Packages["python"], platformID, nil, pythonRoot); found != python {
		t.Fatalf("Python discovery returned %q; want %q", found, python)
	}
	for _, id := range []string{"android", "jdk", "node", "rust"} {
		pkg := cat.Packages[id]
		root := mustEnvironmentRoot(t, p, pkg, platformID, nil)
		if !p.passiveEnvironmentReady(pkg, platformID, nil, root) {
			t.Fatalf("%s fixture is not passively ready: receipt=%t root=%t critical=%t components=%t", id, p.packageReceiptReady(pkg, platformID, root), p.rootHasProbeExecutable(pkg, platformID, root), p.criticalFilesReady(pkg, platformID, root), p.nativeComponentsReady(pkg, platformID, nil))
		}
	}

	before := environmentTreeSnapshot(t, layout.Home)
	got, err := p.Environment(append(packages, cat.Packages["jdk"]), platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	after := environmentTreeSnapshot(t, layout.Home)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("environment discovery mutated package state\nbefore=%v\nafter=%v", before, after)
	}
	rustTarget := map[string]string{
		"linux-x64":   "x86_64-unknown-linux-gnu",
		"macos-arm64": "aarch64-apple-darwin",
		"windows-x64": "x86_64-pc-windows-msvc",
	}[platformID]
	for name, want := range map[string]string{
		"JAVA_HOME":          mustEnvironmentRoot(t, p, cat.Packages["jdk"], platformID, nil),
		"ANDROID_HOME":       mustEnvironmentRoot(t, p, cat.Packages["android"], platformID, nil),
		"ANDROID_SDK_ROOT":   mustEnvironmentRoot(t, p, cat.Packages["android"], platformID, nil),
		"CARGO_HOME":         filepath.Join(layout.Home, "cargo family"),
		"CARGO_INSTALL_ROOT": filepath.Join(p.Layout.State, "user-data", "cargo"),
		"RUSTUP_HOME":        mustEnvironmentCompanionRoot(t, p, cat.Packages["rust"], platformID, nil, "rustup"),
		"RUSTUP_TOOLCHAIN":   filepath.Join(mustEnvironmentCompanionRoot(t, p, cat.Packages["rust"], platformID, nil, "rustup"), "toolchains", *cat.Packages["rust"].Pin+"-"+rustTarget),
		// A stray channel request fails at its caller rather than installing into the managed root.
		"RUSTUP_AUTO_INSTALL": "0",
		// Cargo resolves no crate version published in the last seven days, Cargo.lock's aside.
		"CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE": "7 days",
		"NPM_CONFIG_PREFIX":                     p.npmGlobalPrefix(),
		// npm resolves no package version published in the last seven days.
		"NPM_CONFIG_MIN_RELEASE_AGE": "7",
		"UV_PYTHON":                  python,
		"UV_PYTHON_INSTALL_DIR":      pythonRoot,
		"PYTHONPYCACHEPREFIX":        filepath.Join(layout.Home, "generated", "python-bytecode"),
	} {
		if got.Variables[name] != want {
			t.Errorf("%s=%q; want %q", name, got.Variables[name], want)
		}
	}
	if got.Variables["UV_CACHE_DIR"] != "" {
		t.Errorf("a package published a cache family's variable it does not name: %q", got.Variables["UV_CACHE_DIR"])
	}
	// Installing Python publishes the same prefix as the profile's.
	published, _, _, err := p.environmentFor(cat.Packages["python"], platformID, nil, pythonRoot)
	if err != nil || !slices.Contains(published, [2]string{"PYTHONPYCACHEPREFIX", filepath.Join(layout.Home, "generated", "python-bytecode")}) {
		t.Errorf("Python publishes %v (%v)", published, err)
	}
	// Where the configuration resolves no prefix, Python publishes none rather than an empty one.
	p.CacheVariables = nil
	published, _, _, err = p.environmentFor(cat.Packages["python"], platformID, nil, pythonRoot)
	if err != nil || slices.ContainsFunc(published, func(pair [2]string) bool { return pair[0] == "PYTHONPYCACHEPREFIX" }) {
		t.Errorf("Python without a configured prefix publishes %v (%v)", published, err)
	}
	if len(got.Paths) != len(slices.Compact(append([]string{}, got.Paths...))) {
		t.Fatalf("duplicate paths: %v", got.Paths)
	}
	if got.WatchFiles[0] != filepath.Join(layout.State, "catalogs", cat.Digest, "root-overrides-"+platformID+".json") {
		t.Fatalf("root state is not the first watch input: %v", got.WatchFiles)
	}
	companionRoot := mustEnvironmentCompanionRoot(t, p, cat.Packages["rust"], platformID, nil, "rustup")
	companion := cat.Packages["rust"]
	companion.RootUnit, companion.Pin = ptr("rustup"), ptr("conflicting")
	markEnvironmentOwner(t, p, companion, platformID, companionRoot)
	got, err = p.Environment([]catalog.Package{cat.Packages["rust"]}, platformID, nil)
	if err != nil || len(got.Variables) != 0 || len(got.Paths) != 0 {
		t.Fatalf("conflicting companion activated: %#v %v", got, err)
	}
	for _, row := range []struct {
		name, want string
		ids        []string
		unready    bool
	}{
		{"mixed SDKs", "flutter", []string{"dart", "node", "flutter"}, false},
		{"reversed SDKs", "flutter", []string{"flutter", "node", "dart"}, false},
		{"duplicate Dart", "flutter", []string{"dart", "node", "flutter", "dart"}, false},
		{"Dart alone", "dart", []string{"dart"}, false},
		{"Flutter alone", "flutter", []string{"flutter"}, false},
		{"unready Flutter", "dart", []string{"dart", "node", "flutter"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if hostIsWindows() {
				t.Skip("executable identities use POSIX shell fixtures")
			}
			p := newTestProduction(cat, testLayout(t))
			roots := map[string]string{"dart": filepath.Join(p.Layout.Home, "chosen Dart"), "flutter": filepath.Join(p.Layout.Home, "chosen Flutter")}
			bins := prepareSDKEnvironment(t, p, platformID, roots)
			clearEnvironmentCriticalFiles(cat, cat.Packages["node"], platformID)
			prepareEnvironmentPackage(t, p, cat.Packages["node"], platformID, roots)
			prepareNativeEnvironmentComponents(t, p, cat.Packages["node"], platformID, roots)
			flutter := mustEnvironmentRoot(t, p, cat.Packages["flutter"], platformID, roots)
			if row.unready {
				if err := os.WriteFile(p.packageReceiptPath(flutter, "flutter"), []byte("unready\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var packages []catalog.Package
			for _, id := range row.ids {
				packages = append(packages, cat.Packages[id])
			}
			before := environmentTreeSnapshot(t, p.Layout.Home)
			got, err := p.Environment(packages, platformID, roots)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, environmentTreeSnapshot(t, p.Layout.Home)) {
				t.Fatal("SDK activation mutated package state")
			}
			if identity := environmentDartIdentity(t, got.Paths); identity != filepath.Join(bins[row.want], "dart")+"\n"+row.want+"\n" {
				t.Errorf("native Dart resolves as %q, want %s's Dart", identity, row.want)
			}
			if !row.unready && slices.Contains(row.ids, "node") {
				node := mustEnvironmentRoot(t, p, cat.Packages["node"], platformID, roots)
				want := []string{bins["flutter"], filepath.Join(node, "bin"), p.npmGlobalBin(platformID), bins["dart"]}
				if !slices.Equal(got.Paths, want) {
					t.Errorf("SDK precedence changed other path groups or their internal order: %v, want %v", got.Paths, want)
				}
			}
			if slices.Contains(row.ids, "flutter") {
				for _, path := range []string{flutter, p.packageReceiptPath(flutter, "flutter"), filepath.Join(flutter, "bin/cache/flutter.version.json"), filepath.Join(flutter, "bin/cache/dart-sdk/version")} {
					if !slices.Contains(got.WatchFiles, path) {
						t.Errorf("SDK activation lost watch %s", path)
					}
				}
			}
		})
	}

}

func TestActionsPublicationResolvesFluttersDart(t *testing.T) {
	if hostIsWindows() {
		t.Skip("executable identities use POSIX shell fixtures")
	}
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := newTestProduction(cat, testLayout(t))
	platformID := hostPlatform()
	bins := prepareSDKEnvironment(t, p, platformID, nil)
	pathFile := filepath.Join(p.Layout.Home, "github-path")
	t.Setenv("GITHUB_ENV", filepath.Join(p.Layout.Home, "github-env"))
	t.Setenv("GITHUB_PATH", pathFile)
	p.Publisher = DefaultPublisher{Layout: p.Layout, Target: PublisherGitHub}
	eng := engine.Engine{Catalog: cat, Platform: platformID, Runtime: p}
	selection, err := eng.ResolveSelection(engine.Request{Action: engine.ActionPlan, SelectionKind: engine.SelectionCapabilities, Capabilities: []string{"flutter", "dart"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range selection.Packages {
		if err := p.PublishEnv(pkg, platformID, nil); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(pathFile)
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Split(strings.TrimSpace(string(data)), "\n")
	if !slices.Equal(paths, []string{bins["dart"], bins["flutter"]}) {
		t.Fatalf("canonical publication order: %v", paths)
	}
	// Actions prepends each path-file entry, so the last published SDK wins.
	slices.Reverse(paths)
	if identity := environmentDartIdentity(t, paths); identity != filepath.Join(bins["flutter"], "dart")+"\nflutter\n" {
		t.Errorf("Actions Dart resolves as %q, want Flutter's Dart", identity)
	}
}

func prepareSDKEnvironment(t *testing.T, p *Production, platformID string, roots map[string]string) map[string]string {
	t.Helper()
	bins := map[string]string{}
	for _, id := range []string{"dart", "flutter"} {
		pkg := p.Catalog.Packages[id]
		clearEnvironmentCriticalFiles(p.Catalog, pkg, platformID)
		prepareEnvironmentPackage(t, p, pkg, platformID, roots)
		root := mustEnvironmentRoot(t, p, pkg, platformID, roots)
		bins[id] = filepath.Join(root, "bin")
		writeEnvironmentExecutableBytes(t, filepath.Join(bins[id], "dart"), []byte("#!/bin/sh\nprintf '%s\\n' "+id+"\n"))
	}
	flutter := p.Catalog.Packages["flutter"]
	version := map[string]string{}
	for _, expected := range flutter.Probe.Expected {
		version[expected.Name] = expected.Value
	}
	cache := filepath.Join(bins["flutter"], "cache")
	writeEnvironmentExecutable(t, filepath.Join(cache, "dart-sdk/bin/dart"))
	for path, body := range map[string]string{
		"flutter.version.json": `{"frameworkVersion":"` + version["flutter-version"] + `","dartSdkVersion":"` + version["dart-version"] + `"}`,
		"dart-sdk/version":     version["dart-version"] + "\n",
	} {
		if err := os.WriteFile(filepath.Join(cache, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return bins
}

func environmentDartIdentity(t *testing.T, paths []string) string {
	t.Helper()
	command := exec.Command("/bin/sh", "-c", "command -v dart; exec dart")
	command.Env = []string{"PATH=" + strings.Join(paths, string(os.PathListSeparator))}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("resolve Dart: %v: %s", err, output)
	}
	return string(output)
}

func TestEnvironmentDoesNotExecuteUnverifiedUVForPythonDiscovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("hostile executable fixture uses a POSIX shell")
	}
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := "linux-x64"
	pythonPackage := cat.Packages["python"]
	prepareEnvironmentPackage(t, p, pythonPackage, platformID, nil)
	pythonRoot := mustEnvironmentRoot(t, p, pythonPackage, platformID, nil)
	pythonVersion := packageVersion(pythonPackage, platformID)
	python := filepath.Join(pythonRoot, "cpython-"+pythonVersion, "bin", "python3")
	writeEnvironmentExecutable(t, python)
	uv := cat.Packages["uv"]
	uvRoot := mustEnvironmentRoot(t, p, uv, platformID, nil)
	artifact, err := p.artifactFor(uv, platformID)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(layout.Home, "hostile-uv-ran")
	script := []byte("#!/bin/sh\ntouch '" + marker + "'\nprintf '[{\"version\":\"" + pythonVersion + "\",\"implementation\":\"cpython\",\"path\":\"" + python + "\"}]'\n")
	writeEnvironmentExecutableBytes(t, filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable)), script)

	assertRejected := func(label string) {
		t.Helper()
		before := environmentTreeSnapshot(t, layout.Home)
		got, err := p.Environment([]catalog.Package{pythonPackage}, platformID, nil)
		if err != nil {
			t.Fatal(err)
		}
		after := environmentTreeSnapshot(t, layout.Home)
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("%s: unverified uv was executed or environment discovery mutated state\nbefore=%v\nafter=%v", label, before, after)
		}
		if _, err := os.Lstat(marker); !os.IsNotExist(err) {
			t.Fatalf("%s: hostile uv invocation marker exists: %v", label, err)
		}
		if got.Variables["UV_PYTHON_INSTALL_DIR"] != "" || slices.Contains(got.Paths, filepath.Dir(python)) {
			t.Fatalf("%s: Python activated through unverified uv: %#v", label, got)
		}
		for _, want := range []string{uvRoot, p.packageReceiptPath(uvRoot, "uv"), filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable))} {
			if !slices.Contains(got.WatchFiles, want) {
				t.Errorf("%s: unverified uv watch missing %s", label, want)
			}
		}
	}
	assertRejected("missing receipt")
	if err := writeReceipt(p.packageReceiptPath(uvRoot, "uv"), p.packageReceiptContents(uv, platformID)); err != nil {
		t.Fatal(err)
	}
	markEnvironmentOwner(t, p, uv, platformID, uvRoot)
	assertRejected("wrong executable digest")
}

// processReadBytes is what this process has read so far, page cache included.
func processReadBytes(t *testing.T) int64 {
	t.Helper()
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(data)) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "rchar: "); found {
			read, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return read
		}
	}
	t.Fatal("no rchar in /proc/self/io")
	return 0
}

func TestEnvironmentHashesEachFileOncePerRun(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("read accounting uses /proc/self/io")
	}
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := "linux-x64"
	uv := cat.Packages["uv"]
	artifact, err := p.artifactFor(uv, platformID)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("uv"), 4<<20)
	artifact.CriticalFiles = []catalog.CriticalFile{{Path: *artifact.InstalledExecutable, SHA256: sha256Hex(payload)}}
	cat.Artifacts[artifact.ID] = artifact
	prepareEnvironmentPackage(t, p, uv, platformID, nil)
	uvRoot := mustEnvironmentRoot(t, p, uv, platformID, nil)
	uvPath := filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable))
	writeEnvironmentExecutableBytes(t, uvPath, payload)
	python := cat.Packages["python"]
	prepareEnvironmentPackage(t, p, python, platformID, nil)
	// A child's reads count once it is reaped, so Python discovery runs no uv here.
	p.RunEnvironment = func(context.Context, string, []string, []string) (CommandResult, error) {
		return CommandResult{}, errors.New("uv not run")
	}
	// Python's activation verifies uv, and so does uv's own: once a run, and again the next run.
	for run := range 2 {
		before := processReadBytes(t)
		if _, err := p.Environment([]catalog.Package{python, uv}, platformID, nil); err != nil {
			t.Fatal(err)
		}
		if read := processReadBytes(t) - before; read < int64(len(payload)) || read >= 2*int64(len(payload)) {
			t.Fatalf("run %d read %d bytes for a %d-byte uv: it was not hashed exactly once", run, read, len(payload))
		}
	}
	// After a run nothing is remembered: a change keeping size and modification time is caught.
	info, err := os.Stat(uvPath)
	if err != nil {
		t.Fatal(err)
	}
	writeEnvironmentExecutableBytes(t, uvPath, bytes.Repeat([]byte("vu"), 4<<20))
	if err := os.Chtimes(uvPath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if p.criticalFilesReady(uv, platformID, uvRoot) {
		t.Fatal("a digest outlived its environment run")
	}
}

func TestARunRehashesAFileThatChangedDuringIt(t *testing.T) {
	p := newTestProduction(nil, testLayout(t))
	p.digests = &fileDigests{}
	path := filepath.Join(t.TempDir(), "tool")
	check := func(body string) {
		t.Helper()
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if digest, err := p.digest(file); err != nil || digest != sha256Hex([]byte(body)) {
			t.Fatalf("digest of %q is %s: %v", body, digest, err)
		}
	}
	// The same file in place: first a new size at the same time, then the same size at a new time.
	for i, body := range []string{"first", "second build", "third build "} {
		writeEnvironmentExecutableBytes(t, path, []byte(body))
		if err := os.Chtimes(path, time.Unix(0, 0), time.Unix(int64(i/2), 0)); err != nil {
			t.Fatal(err)
		}
		check(body)
	}
}

func TestEnvironmentPublishesOnlyVerifiedSccacheAsRustcWrapper(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := hostPlatform()
	sccache := cat.Packages["sccache"]
	artifact, err := p.artifactFor(sccache, platformID)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("valid pinned sccache")
	artifact.CriticalFiles = []catalog.CriticalFile{{Path: *artifact.InstalledExecutable, SHA256: sha256Hex(payload)}}
	cat.Artifacts[artifact.ID] = artifact
	prepareEnvironmentPackage(t, p, sccache, platformID, nil)
	root := mustEnvironmentRoot(t, p, sccache, platformID, nil)
	wrapper := filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable))
	writeEnvironmentExecutableBytes(t, wrapper, payload)

	got, err := p.Environment([]catalog.Package{sccache}, platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Variables["RUSTC_WRAPPER"] != wrapper || !slices.Equal(got.Paths, []string{root}) {
		t.Fatalf("verified sccache did not activate as the Rust compiler wrapper: %#v", got)
	}

	writeEnvironmentExecutableBytes(t, wrapper, []byte("replaced sccache"))
	got, err = p.Environment([]catalog.Package{sccache}, platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, published := got.Variables["RUSTC_WRAPPER"]; published || len(got.Paths) != 0 {
		t.Fatalf("unverified sccache activated as the Rust compiler wrapper: %#v", got)
	}
	if !slices.Contains(got.WatchFiles, wrapper) {
		t.Fatalf("Rust compiler wrapper is not watched: %v", got.WatchFiles)
	}
}

func TestEnvironmentWatchesAbsentPackagesAndRejectsUnsafeOrIncompleteRoots(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := "linux-x64"
	goPackage := cat.Packages["go"]
	root := mustEnvironmentRoot(t, p, goPackage, platformID, nil)
	absent, err := p.Environment([]catalog.Package{goPackage}, platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{root, p.packageReceiptPath(root, "go")} {
		if !slices.Contains(absent.WatchFiles, want) {
			t.Errorf("absent package watch missing %s: %v", want, absent.WatchFiles)
		}
	}
	if len(absent.Paths) != 0 {
		t.Fatalf("absent package activated: %v", absent.Paths)
	}

	jdk := cat.Packages["jdk"]
	clearEnvironmentCriticalFiles(cat, jdk, platformID)
	prepareEnvironmentPackage(t, p, jdk, platformID, nil)
	jdkRoot := mustEnvironmentRoot(t, p, jdk, platformID, nil)
	if err := os.WriteFile(filepath.Join(jdkRoot, ".keroack-incomplete-jdk"), []byte("incomplete"), 0o600); err != nil {
		t.Fatal(err)
	}
	incomplete, err := p.Environment([]catalog.Package{jdk}, platformID, nil)
	if err != nil || len(incomplete.Variables) != 0 || len(incomplete.Paths) != 0 {
		t.Fatalf("incomplete package activated: %#v err=%v", incomplete, err)
	}
	if err := os.Remove(filepath.Join(jdkRoot, ".keroack-incomplete-jdk")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.packageReceiptPath(jdkRoot, "jdk"), []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong, err := p.Environment([]catalog.Package{jdk}, platformID, nil)
	if err != nil || len(wrong.Variables) != 0 || len(wrong.Paths) != 0 {
		t.Fatalf("wrong receipt activated: %#v err=%v", wrong, err)
	}

	realBase := filepath.Join(layout.Home, "real-jdk")
	if err := os.MkdirAll(realBase, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedBase := filepath.Join(layout.Home, "linked-jdk")
	if err := os.Symlink(realBase, linkedBase); err != nil {
		t.Fatal(err)
	}
	unsafe, err := p.Environment([]catalog.Package{jdk}, platformID, map[string]string{"jdk": linkedBase})
	if err != nil || len(unsafe.Variables) != 0 || len(unsafe.Paths) != 0 {
		t.Fatalf("unsafe root activated: %#v err=%v", unsafe, err)
	}

	direnv := cat.Packages["direnv"]
	artifact, err := p.artifactFor(direnv, platformID)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("pinned direnv")
	artifact.SHA256 = sha256Hex(payload)
	cat.Artifacts[artifact.ID] = artifact
	direnv = cat.Packages["direnv"]
	direnvRoot := mustEnvironmentRoot(t, p, direnv, platformID, nil)
	name, _ := directExecutableName(direnv, artifact, platformID)
	if err := os.MkdirAll(direnvRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(direnvRoot, name), payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(direnvRoot, "receipt"), []byte(artifact.SHA256+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	markEnvironmentOwner(t, p, direnv, platformID, direnvRoot)
	readyDirect, err := p.Environment([]catalog.Package{direnv}, platformID, nil)
	if err != nil || !slices.Contains(readyDirect.Paths, direnvRoot) {
		t.Fatalf("pinned direct executable not activated: %#v err=%v", readyDirect, err)
	}
	if err := os.WriteFile(filepath.Join(direnvRoot, name), []byte("corrupt"), 0o755); err != nil {
		t.Fatal(err)
	}
	corruptDirect, err := p.Environment([]catalog.Package{direnv}, platformID, nil)
	if err != nil || len(corruptDirect.Paths) != 0 {
		t.Fatalf("corrupt direct executable activated: %#v err=%v", corruptDirect, err)
	}
}

func TestEnvironmentUsesCanonicalPersistedRootWithoutHistoricalFallback(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	platformID := "linux-x64"
	base := filepath.Join(layout.Home, "remembered jdk")
	state, _ := p.rootBasesPath(platformID)
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(rootBaseState{Schema: 1, Roots: []rootBase{{Unit: "jdk", Base: base}}})
	if err := os.WriteFile(state, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	packages := []catalog.Package{cat.Packages["jdk"]}
	roots, err := p.ResolveRoots(packages, platformID, nil)
	if err != nil {
		t.Fatal(err)
	}
	clearEnvironmentCriticalFiles(cat, packages[0], platformID)
	prepareEnvironmentPackage(t, p, packages[0], platformID, roots)
	want := mustEnvironmentRoot(t, p, packages[0], platformID, roots)
	if err := os.WriteFile(filepath.Join(want, "release"), jdkRelease(packages[0]), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := p.Environment(packages, platformID, roots)
	if err != nil {
		t.Fatal(err)
	}
	if got.Variables["JAVA_HOME"] != want || !filepath.IsAbs(want) {
		t.Fatalf("remembered root lost: %#v want %s", got, want)
	}
	defaultRoot := mustEnvironmentRoot(t, p, packages[0], platformID, nil)
	if slices.Contains(got.Paths, defaultRoot) || slices.Contains(got.WatchFiles, defaultRoot) {
		t.Fatalf("historical/default root leaked into output: %#v", got)
	}
}

func TestEnvironmentMalformedRootStateReturnsOnlyRepairWatch(t *testing.T) {
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	p := newTestProduction(cat, layout)
	state, _ := p.rootBasesPath("linux-x64")
	if err := os.MkdirAll(filepath.Dir(state), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	invoked := false
	p.RunEnvironment = func(context.Context, string, []string, []string) (CommandResult, error) {
		invoked = true
		return CommandResult{}, nil
	}
	got, err := (&engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: p}).Environment()
	if err != nil {
		t.Fatal(err)
	}
	if got.Error == "" || len(got.Variables) != 0 || len(got.Paths) != 0 || !slices.Equal(got.WatchFiles, []string{state}) {
		t.Fatalf("malformed state snapshot: %#v", got)
	}
	if invoked {
		t.Fatal("malformed root state performed package discovery")
	}
	hostile, err := p.EnvironmentFailure("linux-x64", errors.New("bad\x00\r\nstate"))
	if err != nil || hostile.Error != `bad\x00\r\nstate` {
		t.Fatalf("unsafe diagnostic was not escaped: %#v err=%v", hostile, err)
	}
}

func prepareNativeEnvironmentComponents(t *testing.T, p *Production, pkg catalog.Package, platformID string, roots map[string]string) {
	t.Helper()
	version := packageVersion(pkg, platformID)
	for _, component := range pkg.PlatformBindings[platformID].NativeComponents {
		componentPackage := pkg
		componentPackage.RootUnit = &component.RootUnit
		root := mustEnvironmentRoot(t, p, componentPackage, platformID, roots)
		expand := strings.NewReplacer("{version}", version, "{target}", stringValue(component.ManagerTarget))
		for _, name := range component.CriticalPaths {
			path := filepath.Join(root, filepath.FromSlash(expand.Replace(name)))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("component"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if component.Executable != nil {
			writeEnvironmentExecutable(t, filepath.Join(root, filepath.FromSlash(expand.Replace(*component.Executable))))
		}
		if component.RootUnit != *pkg.RootUnit {
			markEnvironmentOwner(t, p, componentPackage, platformID, root)
		}
	}
}

func prepareAndroidEnvironmentFiles(t *testing.T, p *Production, pkg catalog.Package, platformID string, roots map[string]string) {
	t.Helper()
	root := mustEnvironmentRoot(t, p, pkg, platformID, roots)
	components, err := p.androidComponentContract(pkg, platformID)
	if err != nil {
		t.Fatal(err)
	}
	manager, adb, aapt, ndkBuild := "sdkmanager", "adb", "aapt2", "ndk-build"
	if strings.HasPrefix(platformID, "windows-") {
		manager, adb, aapt, ndkBuild = "sdkmanager.bat", "adb.exe", "aapt2.exe", "ndk-build.cmd"
	}
	for _, name := range []string{
		filepath.Join("cmdline-tools", "latest", "bin", manager),
		filepath.Join("platform-tools", adb),
		filepath.Join("build-tools", components.buildTools, aapt),
		filepath.Join("ndk", components.ndk, ndkBuild),
	} {
		writeEnvironmentExecutable(t, filepath.Join(root, name))
	}
	for _, name := range []string{
		filepath.Join("cmdline-tools", "latest", "lib", "sdkmanager-classpath.jar"),
		filepath.Join("platforms", "android-"+components.platformAPI, "android.jar"),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte("component"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	properties := map[string]string{
		filepath.Join("cmdline-tools", "latest", "source.properties"):                      "Pkg.Revision=" + components.commandLineTools + "\n",
		filepath.Join("platform-tools", "source.properties"):                               "Pkg.Revision=" + components.platformTools + "\n",
		filepath.Join("build-tools", components.buildTools, "source.properties"):           "Pkg.Revision=" + components.buildTools + "\n",
		filepath.Join("platforms", "android-"+components.platformAPI, "source.properties"): "AndroidVersion.ApiLevel=" + components.platformAPI + "\n",
		filepath.Join("ndk", components.ndk, "source.properties"):                          "Pkg.Revision=" + components.ndk + "\n",
	}
	for name, body := range properties {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func prepareEnvironmentPackage(t *testing.T, p *Production, pkg catalog.Package, platformID string, roots map[string]string) {
	t.Helper()
	root := mustEnvironmentRoot(t, p, pkg, platformID, roots)
	var executable string
	switch pkg.ID {
	case "node":
		executable = filepath.Join(root, "bin", "node")
	default:
		executable = filepath.Join(root, filepath.FromSlash(pkg.Probe.Executable))
	}
	if artifact, err := p.artifactFor(pkg, platformID); err == nil && artifact.InstalledExecutable != nil {
		executable = filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable))
	}
	if pkg.ID != "python" {
		writeEnvironmentExecutable(t, executable)
	}
	receipt := p.packageReceiptContents(pkg, platformID)
	if pkg.ID == "python" {
		receipt = "python:" + packageVersion(pkg, platformID) + "\n"
	}
	if err := writeReceipt(p.packageReceiptPath(root, pkg.ID), receipt); err != nil {
		t.Fatal(err)
	}
	markEnvironmentOwner(t, p, pkg, platformID, root)
}

func markEnvironmentOwner(t *testing.T, p *Production, pkg catalog.Package, platform, root string) {
	t.Helper()
	owner := managedOwner{Schema: 1, Package: pkg.ID, Unit: *pkg.RootUnit, Platform: platform, Identity: desiredManagedIdentity(p, pkg, platform), Transaction: "fixture", Files: []ownedFile{}}
	body, _ := json.Marshal(owner)
	if err := writeReceipt(filepath.Join(root, managedOwnerFile), string(body)+"\n"); err != nil {
		t.Fatal(err)
	}
}

func clearEnvironmentCriticalFiles(cat *catalog.Catalog, pkg catalog.Package, platformID string) {
	for _, id := range pkg.Artifacts {
		artifact := cat.Artifacts[id]
		if artifact.Platform == platformID {
			artifact.CriticalFiles = nil
			cat.Artifacts[id] = artifact
		}
	}
}

func writeEnvironmentExecutable(t *testing.T, path string) {
	t.Helper()
	writeEnvironmentExecutableBytes(t, path, []byte("test executable"))
}

func writeEnvironmentExecutableBytes(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustEnvironmentRoot(t *testing.T, p *Production, pkg catalog.Package, platformID string, roots map[string]string) string {
	t.Helper()
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func mustEnvironmentCompanionRoot(t *testing.T, p *Production, pkg catalog.Package, platformID string, roots map[string]string, unit string) string {
	t.Helper()
	companion := catalog.Package{ID: unit, RootUnit: ptr(unit), Pin: pkg.Pin, Pins: pkg.Pins}
	return mustEnvironmentRoot(t, p, companion, platformID, roots)
}

func environmentTreeSnapshot(t *testing.T, root string) map[string]environmentSnapshot {
	t.Helper()
	result := map[string]environmentSnapshot{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		result[path] = environmentSnapshot{Mode: info.Mode(), Size: info.Size(), ModTime: info.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

type environmentSnapshot struct {
	Mode    os.FileMode
	Size    int64
	ModTime int64
}
