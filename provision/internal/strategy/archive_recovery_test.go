package strategy

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func challengeWrite(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestChallengeRollbackKeepsSameInodeEdit(t *testing.T) {
	dir := t.TempDir()
	selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
	for _, name := range []string{"first", "second"} {
		challengeWrite(t, filepath.Join(selected, name), "new-"+name)
		challengeWrite(t, filepath.Join(destination, name), "old-"+name)
	}
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(filepath.ToSlash(oldName), "/new/") && newName == "second" {
			challengeWrite(t, filepath.Join(destination, "first"), "concurrent-in-place")
			return errors.New("late publication failure")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"first", "second"}, true, rename)
	if err == nil {
		t.Fatal("failure was not injected")
	}
	body, readErr := os.ReadFile(filepath.Join(destination, "first"))
	if readErr != nil || string(body) != "concurrent-in-place" {
		t.Fatalf("concurrent edit lost: bytes=%q read=%v install=%v", body, readErr, err)
	}
}

func TestChallengeRollbackKeepsNewNestedFile(t *testing.T) {
	dir := t.TempDir()
	selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
	challengeWrite(t, filepath.Join(selected, "bin", "tool"), "new-tool")
	challengeWrite(t, filepath.Join(selected, "second"), "new-second")
	challengeWrite(t, filepath.Join(destination, "bin", "tool"), "old-tool")
	challengeWrite(t, filepath.Join(destination, "second"), "old-second")
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(filepath.ToSlash(oldName), "/new/") && newName == "second" {
			challengeWrite(t, filepath.Join(destination, "bin", "user-config"), "concurrent-user-data")
			return errors.New("late publication failure")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"bin", "second"}, true, rename)
	if err == nil {
		t.Fatal("failure was not injected")
	}
	body, readErr := os.ReadFile(filepath.Join(destination, "bin", "user-config"))
	if readErr != nil || string(body) != "concurrent-user-data" {
		t.Fatalf("concurrent nested data lost: bytes=%q read=%v install=%v", body, readErr, err)
	}
}

func TestChallengeFreshPublicationKeepsLateCollision(t *testing.T) {
	dir := t.TempDir()
	selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
	challengeWrite(t, filepath.Join(selected, "tool"), "download")
	if err := os.Mkdir(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(filepath.ToSlash(oldName), "/new/") {
			challengeWrite(t, filepath.Join(destination, "tool"), "concurrent-unowned")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"tool"}, false, rename)
	if err == nil {
		t.Fatal("late unowned collision was not refused")
	}
	body, readErr := os.ReadFile(filepath.Join(destination, "tool"))
	if readErr != nil || string(body) != "concurrent-unowned" {
		t.Fatalf("unowned late collision overwritten: bytes=%q read=%v install=%v", body, readErr, err)
	}
}

func TestArchivePublicationRetainsReplacedCapture(t *testing.T) {
	for _, existing := range []string{"", "independent replacement", "verified source"} {
		t.Run("existing="+existing, func(t *testing.T) {
			base := t.TempDir()
			selected, destination := filepath.Join(base, "selected"), filepath.Join(base, "destination")
			challengeWrite(t, filepath.Join(selected, "bin", "tool"), "verified source")
			if err := os.Mkdir(destination, 0o700); err != nil {
				t.Fatal(err)
			}
			if existing != "" {
				challengeWrite(t, filepath.Join(destination, "bin", "tool"), existing)
			}
			selectedRoot, err := physicalDirectory(selected, false)
			if err != nil {
				t.Fatal(err)
			}
			defer selectedRoot.Close()
			var capturedPath string
			validateCaptured := func(captured *os.Root) error {
				if err := validateArchiveLinks(captured); err != nil {
					return err
				}
				entries, err := os.ReadDir(destination)
				if err != nil {
					return err
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".keroack-publish-") {
						capturedPath = filepath.Join(destination, entry.Name(), "new")
						break
					}
				}
				if capturedPath == "" {
					return fmt.Errorf("publication capture was not created")
				}
				if err := os.Rename(capturedPath, capturedPath+"-detached"); err != nil {
					return err
				}
				challengeWrite(t, filepath.Join(capturedPath, "bin", "tool"), "independent replacement")
				challengeWrite(t, filepath.Join(capturedPath, "valuable-user-file"), "independent user data")
				return nil
			}
			installErr := publishArchiveEntriesWithCommit(selectedRoot, destination, []string{"bin"}, false, existing != "", archiveRenameNoReplace, validateCaptured, nil)
			if installErr == nil || !strings.Contains(installErr.Error(), "recovery data retained") {
				t.Fatalf("replaced capture was accepted or discarded: %v", installErr)
			}
			for name, expected := range map[string]string{
				filepath.Join(capturedPath+"-detached", "bin", "tool"): "verified source",
				filepath.Join(capturedPath, "valuable-user-file"):      "independent user data",
			} {
				body, err := os.ReadFile(name)
				if err != nil || string(body) != expected {
					t.Fatalf("capture conflict lost %s: %q, %v", name, body, err)
				}
			}
			replacement := filepath.Join(capturedPath, "bin", "tool")
			body, err := os.ReadFile(replacement)
			if os.IsNotExist(err) {
				body, err = os.ReadFile(filepath.Join(destination, "bin", "tool"))
			}
			if err != nil || string(body) != "independent replacement" {
				t.Fatalf("capture conflict lost replacement bytes: %q, %v", body, err)
			}
		})
	}
}

func TestChallengeRejectsReplacedAncestor(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "authority")
	selected, destination := filepath.Join(parent, "selected"), filepath.Join(parent, "destination")
	challengeWrite(t, filepath.Join(selected, "tool"), "download")
	challengeWrite(t, filepath.Join(destination, "tool"), "old-tool")
	swapped := false
	rename := func(root *os.Root, oldName, newName string) error {
		if !swapped && strings.Contains(filepath.ToSlash(oldName), "/new/") {
			swapped = true
			if err := os.Rename(parent, parent+"-detached"); err != nil {
				return err
			}
			challengeWrite(t, filepath.Join(destination, "user"), "user-data")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"tool"}, true, rename)
	_, namedErr := os.Stat(filepath.Join(destination, "tool"))
	detached, _ := os.ReadFile(filepath.Join(parent+"-detached", "destination", "tool"))
	if err == nil {
		t.Fatalf("publication succeeded after ancestor replacement: named-tool=%v detached-tool=%q", namedErr, detached)
	}
}

type challengeTransport func(*http.Request) (*http.Response, error)

func (f challengeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func challengeArchiveProduction(t *testing.T) (*Production, catalog.Package, string) {
	t.Helper()
	payload, sum := goArchive(t)
	layout := testLayout(t)
	executable := "bin/go"
	if hostIsWindows() {
		executable += ".exe"
	}
	artifact := catalog.Artifact{ID: "go", Platform: hostPlatform(), URL: "https://fake.invalid/go", SHA256: sum,
		Archive: ptr("tar-gz"), ArchiveRootName: ptr("go"), ArchiveRootMode: ptr("implicit"), InstalledExecutable: &executable}
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"go": artifact},
		RootUnits: map[string]catalog.RootUnit{"go": {ID: "go"}},
	}
	pkg := catalog.Package{ID: "go", Strategy: "direct-archive", Pin: ptr("1.27.1"), RootUnit: ptr("go"), Artifacts: []string{"go"}, Probe: catalog.Probe{Kind: catalog.ProbeFileIdentity, Executable: executable}}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	p := newTestProduction(cat, layout)
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(payload))), ContentLength: int64(len(payload))}, nil
	})}
	root, err := layout.packageRoot(cat, pkg, hostPlatform(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, pkg, root
}

func TestChallengeFirstReceiptFailureCanRetry(t *testing.T) {
	p, pkg, root := challengeArchiveProduction(t)
	blocker := p.packageReceiptPath(root, pkg.ID)
	if err := os.MkdirAll(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	first := p.installPackage(pkg, hostPlatform(), nil, nil)
	if first.Installed || !first.Blocked {
		t.Fatalf("expected receipt failure: %#v", first)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	second := p.installPackage(pkg, hostPlatform(), nil, nil)
	if !second.Installed {
		t.Fatalf("cleared receipt fault but retry is unrecoverable: first=%#v second=%#v", first, second)
	}
}

func TestChallengeCrashChild(t *testing.T) {
	dir := os.Getenv("KEROACK_CHALLENGE_CRASH_DIR")
	if dir == "" {
		return
	}
	rename := func(root *os.Root, oldName, newName string) error {
		if err := archiveRenameNoReplace(root, oldName, newName); err != nil {
			return err
		}
		if strings.Contains(filepath.ToSlash(oldName), "/new/") && newName == "bin" {
			os.Exit(73)
		}
		return nil
	}
	if err := publishArchiveEntriesWithRename(filepath.Join(dir, "selected"), filepath.Join(dir, "root"), []string{"bin", "lib"}, true, rename); err != nil {
		t.Fatal(err)
	}
	t.Fatal("crash point did not execute")
}

func TestChallengeCrashCannotLeaveReadyReceipt(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	challengeWrite(t, filepath.Join(root, "bin", "tool"), "corrupt-tool")
	challengeWrite(t, filepath.Join(root, "lib", "needed"), "corrupt-library")
	challengeWrite(t, filepath.Join(dir, "selected", "bin", "tool"), "pinned-tool")
	challengeWrite(t, filepath.Join(dir, "selected", "lib", "needed"), "pinned-library")
	artifact := catalog.Artifact{ID: "tool", Platform: "linux-x64", SHA256: strings.Repeat("a", 64), InstalledExecutable: ptr("bin/tool"), CriticalFiles: []catalog.CriticalFile{{Path: "bin/tool", SHA256: sha256Hex([]byte("pinned-tool"))}}}
	cat := &catalog.Catalog{Artifacts: map[string]catalog.Artifact{"tool": artifact}, RootUnits: map[string]catalog.RootUnit{"tool": {ID: "tool"}}}
	pkg := catalog.Package{ID: "tool", Strategy: "direct-archive", Pin: ptr("1"), RootUnit: ptr("tool"), Artifacts: []string{"tool"}, Probe: catalog.Probe{Kind: catalog.ProbeFileIdentity, Executable: "bin/tool"}}
	pkg = validTestPackage(pkg, "linux-x64")
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	p := newTestProduction(cat, testLayout(t))
	if err := writeReceipt(p.packageReceiptPath(root, pkg.ID), p.packageReceiptContents(pkg, "linux-x64")); err != nil {
		t.Fatal(err)
	}
	if p.probePackage(pkg, "linux-x64", map[string]string{"tool": root}).State == engine.ProbeReady {
		t.Fatal("fixture was already ready")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestChallengeCrashChild$")
	cmd.Env = append(os.Environ(), "KEROACK_CHALLENGE_CRASH_DIR="+dir)
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("crash helper: %v", err)
	}
	probe := p.probePackage(pkg, "linux-x64", map[string]string{"tool": root})
	library, _ := os.ReadFile(filepath.Join(root, "lib", "needed"))
	if probe.State == engine.ProbeReady {
		t.Fatalf("partial crashed publication is ready: probe=%#v library=%q", probe, library)
	}
}

func TestChallengePythonMustHaveReportedInterpreter(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "missing", "bin", "python")
	document := fmt.Sprintf(`[{"version":"3.14.7","implementation":"cpython","path":%q}]`, path)
	if found := managedPythonPath(document, root, "3.14.7"); found != "" {
		t.Fatalf("nonexistent interpreter accepted: %q", found)
	}
}

func TestChallengeRollbackFailureRetainsPriorBytes(t *testing.T) {
	dir := t.TempDir()
	selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
	for _, name := range []string{"first", "second"} {
		challengeWrite(t, filepath.Join(selected, name), "new-"+name)
		challengeWrite(t, filepath.Join(destination, name), "old-"+name)
	}
	defer os.Chmod(destination, 0o755)
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(filepath.ToSlash(oldName), "/new/") && newName == "second" {
			if err := os.Chmod(destination, 0o500); err != nil {
				return err
			}
			return errors.New("late publication permission failure")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"first", "second"}, true, rename)
	if err == nil {
		t.Fatal("no injected failure")
	}
	if chmodErr := os.Chmod(destination, 0o755); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	found := map[string]bool{}
	_ = filepath.WalkDir(destination, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr == nil && entry.Type().IsRegular() {
			body, _ := os.ReadFile(name)
			found[string(body)] = true
		}
		return nil
	})
	if !found["old-first"] || !found["old-second"] {
		t.Fatalf("rollback lost backed-up originals: surviving=%v returned=%v", found, err)
	}
}

type challengeCloseHook struct {
	io.Reader
	closed int
	hook   func()
}

func (body *challengeCloseHook) Close() error {
	body.closed++
	if body.closed == 1 {
		body.hook()
	}
	return nil
}

func TestChallengeArchiveConsumesOnlyVerifiedCacheBytes(t *testing.T) {
	p, pkg, root := challengeArchiveProduction(t)
	verified, _ := goArchive(t)
	artifact := p.Catalog.Artifacts["go"]
	replacement := tarGzBytes(t, map[string][]byte{"go/" + *artifact.InstalledExecutable: []byte("unverified-replacement")})
	replaced := false
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		body := &challengeCloseHook{Reader: strings.NewReader(string(verified)), hook: func() {
			replaced = true
			challengeWrite(t, filepath.Join(p.Layout.Cache, archiveCacheFileName(artifact)), string(replacement))
		}}
		return &http.Response{StatusCode: 200, Body: body, ContentLength: int64(len(verified))}, nil
	})}
	result := p.installPackage(pkg, hostPlatform(), nil, nil)
	if !replaced {
		t.Fatal("cache replacement schedule did not execute")
	}
	installed, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable)))
	probe := p.probePackage(pkg, hostPlatform(), nil)
	if string(installed) != "go-toolchain" {
		t.Fatalf("published bytes differ from verified download: installed=%q result=%#v probe=%#v", installed, result, probe)
	}
}

func TestArchiveCacheRetainsDigestVersions(t *testing.T) {
	payloads := map[string][]byte{
		"/a": tarGzBytes(t, map[string][]byte{"tool/bin/tool": []byte("version-a")}),
		"/b": tarGzBytes(t, map[string][]byte{"tool/bin/tool": []byte("version-b")}),
	}
	requests := make(map[string]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		payload, ok := payloads[request.URL.Path]
		if !ok {
			http.NotFound(w, request)
			return
		}
		requests[request.URL.Path]++
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	p := newTestProduction(&catalog.Catalog{}, testLayout(t))
	p.HTTP = server.Client()
	artifact := func(path string) catalog.Artifact {
		payload := payloads[path]
		return catalog.Artifact{ID: "tool:archive", URL: server.URL + path, SHA256: sha256Hex(payload)}
	}
	a, b := artifact("/a"), artifact("/b")
	legacy := filepath.Join(p.Layout.Cache, "tool_archive")
	challengeWrite(t, legacy, "legacy-cache")

	for _, current := range []catalog.Artifact{a, b, a} {
		archive, cleanup, err := p.downloadArtifact(current)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(archive)
		cleanup()
		if readErr != nil || sha256Hex(body) != current.SHA256 {
			t.Fatalf("verified archive %s: digest=%s read=%v", current.URL, sha256Hex(body), readErr)
		}
	}
	if requests["/a"] != 1 || requests["/b"] != 1 {
		t.Fatalf("digest cache requests: %v", requests)
	}
	for _, current := range []catalog.Artifact{a, b} {
		body, err := os.ReadFile(filepath.Join(p.Layout.Cache, "tool_archive-"+current.SHA256))
		if err != nil || sha256Hex(body) != current.SHA256 {
			t.Fatalf("retained cache %s: digest=%s read=%v", current.SHA256, sha256Hex(body), err)
		}
	}
	if body, err := os.ReadFile(legacy); err != nil || string(body) != "legacy-cache" {
		t.Fatalf("legacy cache changed: bytes=%q read=%v", body, err)
	}
}

func TestArchiveCacheRepairsCorruptionBeforeExtraction(t *testing.T) {
	p, pkg, root := challengeArchiveProduction(t)
	artifact := p.Catalog.Artifacts["go"]
	cachePath := filepath.Join(p.Layout.Cache, "go-"+artifact.SHA256)
	challengeWrite(t, cachePath, "corrupted-cache")
	payload, _ := goArchive(t)
	requests := 0
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(payload))), ContentLength: int64(len(payload))}, nil
	})}

	result := p.installPackage(pkg, hostPlatform(), nil, nil)
	if !result.Installed || requests != 1 {
		t.Fatalf("corrupt cache recovery: result=%#v requests=%d", result, requests)
	}
	installed, installErr := os.ReadFile(filepath.Join(root, *artifact.InstalledExecutable))
	if installErr != nil || string(installed) != "go-toolchain" {
		t.Fatalf("installed corrupt cache bytes: bytes=%q read=%v", installed, installErr)
	}
	cached, cacheErr := os.ReadFile(cachePath)
	if cacheErr != nil || sha256Hex(cached) != artifact.SHA256 {
		t.Fatalf("cache was not repaired from verified download: digest=%s read=%v", sha256Hex(cached), cacheErr)
	}
}

func TestChallengePythonProbeRejectsMissingPath(t *testing.T) {
	layout := testLayout(t)
	cat := &catalog.Catalog{RootUnits: map[string]catalog.RootUnit{
		"uv":     {ID: "uv"},
		"python": {ID: "python"},
	}}
	uv := catalog.Package{ID: "uv", Platforms: []string{hostPlatform()}, RootUnit: ptr("uv"), Pin: ptr("1")}
	pkg := catalog.Package{ID: "python", Platforms: []string{hostPlatform()}, Strategy: "managed-runtime", RootUnit: ptr("python"), Pin: ptr("3.14.7")}
	cat.Packages = map[string]catalog.Package{"uv": uv, "python": pkg}
	p := newTestProduction(cat, layout)
	uvRoot, _ := layout.packageRoot(cat, uv, hostPlatform(), nil)
	root, _ := layout.packageRoot(cat, pkg, hostPlatform(), nil)
	challengeWrite(t, filepath.Join(uvRoot, "uv"), "fake uv executable")
	if err := writeReceipt(p.packageReceiptPath(root, pkg.ID), "python:3.14.7\n"); err != nil {
		t.Fatal(err)
	}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		return CommandResult{Stdout: fmt.Sprintf(`[{"version":"3.14.7","implementation":"cpython","path":%q}]`, filepath.Join(root, "missing", "bin", "python"))}, nil
	}
	probe := p.probePackage(pkg, hostPlatform(), nil)
	if probe.State == engine.ProbeReady {
		t.Fatalf("missing interpreter is ready: %#v", probe)
	}
}

func TestChallengeArchiveProbeRequiresExecutableAccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX execute bits do not govern Windows executable access")
	}
	p, pkg, root := challengeArchiveProduction(t)
	result := p.installPackage(pkg, hostPlatform(), nil, nil)
	if !result.Installed {
		t.Fatalf("fixture install: %#v", result)
	}
	artifact := p.Catalog.Artifacts["go"]
	artifact.CriticalFiles = []catalog.CriticalFile{{Path: "bin/go", SHA256: sha256Hex([]byte("go-toolchain"))}}
	p.Catalog.Artifacts["go"] = artifact
	path := filepath.Join(root, "bin", "go")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	probe := p.probePackage(pkg, hostPlatform(), nil)
	if probe.State == engine.ProbeReady {
		t.Fatalf("nonexecutable exact-hash tool is ready: %#v", probe)
	}
}

func TestArchiveRollbackRetainsInaccessibleBackupDirectory(t *testing.T) {
	dir := t.TempDir()
	selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
	for _, name := range []string{"first", "second"} {
		challengeWrite(t, filepath.Join(selected, name), "new-"+name)
		challengeWrite(t, filepath.Join(destination, name), "old-"+name)
	}
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(filepath.ToSlash(oldName), "/new/") && newName == "second" {
			transaction := strings.Split(filepath.ToSlash(oldName), "/")[0]
			if err := root.Rename(filepath.Join(transaction, "old"), filepath.Join(transaction, "backup")); err != nil {
				return err
			}
			if err := root.Symlink("backup", filepath.Join(transaction, "old")); err != nil {
				return err
			}
			return errors.New("late failure after backup directory changed")
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"first", "second"}, true, rename)
	if err == nil || !strings.Contains(err.Error(), "restore prior") || !strings.Contains(err.Error(), "recovery data retained") {
		t.Fatalf("rollback error was not reported: %v", err)
	}
	found := map[string]bool{}
	walkErr := filepath.WalkDir(destination, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			found[string(body)] = true
		}
		return nil
	})
	if walkErr != nil || !found["old-first"] || !found["old-second"] {
		t.Fatalf("prior bytes were destroyed: %v, %v", found, walkErr)
	}
}

func TestAStagedDownloadHasNoNameAKilledRunWouldLeave(t *testing.T) {
	// A download stages its verified copy in the download cache for the extraction to read;
	// named there, a run killed meanwhile left it behind: four such copies held 4.8 GB.
	if hostIsWindows() {
		t.Skip("Windows keeps an open file's name; the run removes it")
	}
	p, _, _ := challengeArchiveProduction(t)
	archive, cleanup, err := p.downloadArtifact(p.Catalog.Artifacts["go"])
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	entries, err := os.ReadDir(p.Layout.Cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-verified-") {
			t.Errorf("the staged copy is named while it is read: %s", entry.Name())
		}
	}
	if _, err := archive.Read(make([]byte, 1)); err != nil {
		t.Errorf("the staged copy is unreadable: %v", err)
	}
}

func TestArchiveReceiptFailureRollsBackAndRetryCompletes(t *testing.T) {
	p, pkg, path := challengeArchiveProduction(t)
	publication, err := p.beginPackagePublication(pkg, hostPlatform(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer publication.close()
	archive, cleanup, err := p.downloadArtifact(p.Catalog.Artifacts["go"])
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	commit := func(*os.Root) error {
		if err := publication.root.Mkdir(publication.receipt, 0o755); err != nil {
			return err
		}
		return publication.writeReceipt()
	}
	err = publication.extract(archive, p.Catalog.Artifacts["go"], path, true, false, commit)
	if err == nil {
		t.Fatal("late receipt fault was ignored")
	}
	if _, err := os.Lstat(filepath.Join(path, "bin")); !os.IsNotExist(err) {
		t.Fatalf("first publication survived failed receipt: %v", err)
	}
	if err := publication.root.Remove(publication.receipt); err != nil {
		t.Fatal(err)
	}
	if err := publication.close(); err != nil {
		t.Fatal(err)
	}
	if result := p.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
		t.Fatalf("retry could not recover: %#v", result)
	}
	if probe := p.probePackage(pkg, hostPlatform(), nil); probe.State != engine.ProbeReady {
		t.Fatalf("successful retry is not ready: %#v", probe)
	}
}

func TestPackagePublicationRefusesConcurrentWriter(t *testing.T) {
	p, pkg, root := challengeArchiveProduction(t)
	publication, err := p.beginPackagePublication(pkg, hostPlatform(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer publication.close()
	second, err := p.beginPackagePublication(pkg, hostPlatform(), root)
	if err == nil {
		second.close()
		t.Fatal("second publication acquired the active package root")
	}
	if err := unchangedDirectFile(publication.root, publication.marker, publication.markerBefore); err != nil {
		t.Fatalf("second publication changed the active marker: %v", err)
	}
	if err := publication.complete(); err == nil {
		t.Fatal("publication completed without a receipt")
	}
}

func TestArchiveRetryAdoptsOnlyExactPublishedTree(t *testing.T) {
	for _, concurrent := range []bool{false, true} {
		t.Run(fmt.Sprint(concurrent), func(t *testing.T) {
			dir := t.TempDir()
			selected, destination := filepath.Join(dir, "selected"), filepath.Join(dir, "destination")
			for _, path := range []string{selected, destination} {
				challengeWrite(t, filepath.Join(path, "bin", "tool"), "verified-tool")
			}
			if concurrent {
				challengeWrite(t, filepath.Join(destination, "bin", "user"), "user-data")
			}
			err := publishArchiveEntries(selected, destination, []string{"bin"}, false)
			if concurrent {
				if err == nil {
					t.Fatal("adopted an unverified descendant")
				}
				if body, err := os.ReadFile(filepath.Join(destination, "bin", "user")); err != nil || string(body) != "user-data" {
					t.Fatalf("concurrent descendant lost: %q %v", body, err)
				}
			} else if err != nil {
				t.Fatalf("exact interrupted publication was not adoptable: %v", err)
			}
		})
	}
}

func TestArchiveRetryCompletesInterruptedFirstInstall(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"go/bin/tool": []byte("pinned-tool"), "go/lib/needed": []byte("pinned-library")}
	for name, body := range files {
		challengeWrite(t, filepath.Join(dir, "selected", strings.TrimPrefix(name, "go/")), string(body))
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(self, "-test.run=^TestChallengeCrashChild$")
	command.Env = append(os.Environ(), "KEROACK_CHALLENGE_CRASH_DIR="+dir)
	err = command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("crash helper: %v", err)
	}
	payload := tarGzBytes(t, files)
	p, pkg, _ := challengeArchiveProduction(t)
	artifact := p.Catalog.Artifacts["go"]
	artifact.SHA256, artifact.InstalledExecutable = sha256Hex(payload), ptr("bin/tool")
	p.Catalog.Artifacts["go"] = artifact
	p.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(payload))), ContentLength: int64(len(payload))}, nil
	})}
	if result := p.installPackage(pkg, hostPlatform(), nil, map[string]string{"go": root}); !result.Installed {
		t.Fatalf("interrupted first install cannot retry: %#v", result)
	}
	for name, expected := range files {
		if body, err := os.ReadFile(filepath.Join(root, strings.TrimPrefix(name, "go/"))); err != nil || string(body) != string(expected) {
			t.Fatalf("retry lost %s: %q %v", name, body, err)
		}
	}
	if probe := p.probePackage(pkg, hostPlatform(), map[string]string{"go": root}); probe.State != engine.ProbeReady {
		t.Fatalf("retry is not ready: %#v", probe)
	}
}

func TestArchivePreservesUnsupportedReceiptsWithMatchingFiles(t *testing.T) {
	for _, kind := range []string{"root receipt", "historical package receipt", "historical incomplete marker"} {
		t.Run(kind, func(t *testing.T) {
			p, pkg, root := challengeArchiveProduction(t)
			if result := p.installPackage(pkg, hostPlatform(), nil, nil); !result.Installed {
				t.Fatalf("fixture install: %#v", result)
			}
			receipt := p.packageReceiptPath(root, pkg.ID)
			if err := os.Remove(receipt); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "root receipt":
				challengeWrite(t, filepath.Join(root, "receipt"), p.Catalog.Artifacts[pkg.Artifacts[0]].SHA256+"\n")
			case "historical package receipt":
				challengeWrite(t, receipt, "package:go\nversion:1.26.0\n")
			case "historical incomplete marker":
				challengeWrite(t, filepath.Join(root, ".keroack-incomplete-go"), "package:go\nversion:1.26.0\n")
			}
			before := environmentTreeSnapshot(t, root)
			if probe := p.probePackage(pkg, hostPlatform(), nil); probe.State != engine.ProbeBlocked {
				t.Fatalf("unsupported metadata accepted: %#v", probe)
			}
			if result := p.installPackage(pkg, hostPlatform(), nil, nil); result.Installed || !result.Blocked {
				t.Fatalf("unsupported metadata adopted: %#v", result)
			}
			if !reflect.DeepEqual(before, environmentTreeSnapshot(t, root)) {
				t.Fatal("unsupported installation changed")
			}
		})
	}
}
