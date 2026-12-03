package strategy

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestDirectExecutablePlacesInstalledName(t *testing.T) {
	t.Parallel()
	payload := []byte("jq-bytes")
	artifact, server := serveBytes(t, payload)
	layout := testLayout(t)
	cat := &catalog.Catalog{Artifacts: map[string]catalog.Artifact{"jq": artifact}}
	runtime := newTestProduction(cat, layout)
	runtime.HTTP = server.Client()
	name := "jq"
	if hostIsWindows() {
		name = "jq.exe"
	}
	pkg := catalog.Package{ID: "jq", Strategy: "direct-executable", Artifacts: []string{"jq"}, Pin: ptr("1.8.2"), RootUnit: ptr("jq")}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	cat.RootUnits = map[string]catalog.RootUnit{"jq": {ID: "jq", Override: true, Exception: "none"}}
	artifactCopy := artifact
	artifactCopy.InstalledExecutable = &name
	cat.Artifacts["jq"] = artifactCopy
	result := runtime.installPackage(pkg, artifact.Platform, nil, nil)
	if !result.Installed {
		t.Fatalf("%#v", result)
	}
	root, err := runtime.Layout.packageRoot(cat, pkg, artifact.Platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	placed := filepath.Join(root, name)
	body, err := os.ReadFile(placed)
	if err != nil {
		t.Fatalf("installed executable missing: %s", placed)
	}
	if string(body) != "jq-bytes" {
		t.Fatalf("installed executable bytes %q", body)
	}
}

func TestArchiveExtractPlacesInstalledExecutable(t *testing.T) {
	t.Parallel()
	payload, sum := goArchive(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	layout := testLayout(t)
	installed := "bin/go"
	if hostIsWindows() {
		installed = "bin/go.exe"
	}
	format := "tar-gz"
	mode := "implicit"
	rootName := "go"
	artifact := catalog.Artifact{
		ID: "go", Platform: hostPlatform(), URL: server.URL + "/go.tgz", SHA256: sum,
		Archive: &format, ArchiveRootName: &rootName, ArchiveRootMode: &mode, InstalledExecutable: &installed,
	}
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"go": artifact},
		RootUnits: map[string]catalog.RootUnit{"go": {ID: "go", Override: true, Exception: "none"}},
	}
	runtime := newTestProduction(cat, layout)
	runtime.HTTP = server.Client()
	pkg := catalog.Package{ID: "go", Strategy: "direct-archive", Artifacts: []string{"go"}, Pin: ptr("1.27.1"), RootUnit: ptr("go"), Probe: catalog.Probe{Kind: catalog.ProbeFileIdentity, Executable: "bin/go"}}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	result := runtime.installPackage(pkg, artifact.Platform, nil, nil)
	if !result.Installed {
		t.Fatalf("%#v", result)
	}
	root, err := runtime.Layout.packageRoot(cat, pkg, artifact.Platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	extracted := filepath.Join(root, filepath.FromSlash(installed))
	body, err := os.ReadFile(extracted)
	if err != nil {
		t.Fatalf("extracted executable missing under %s", root)
	}
	if string(body) != "go-toolchain" {
		t.Fatalf("extracted bytes %q", body)
	}
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tgz") || strings.HasSuffix(entry.Name(), ".zip") {
			t.Fatalf("raw archive left in root: %s", entry.Name())
		}
	}
	probe := runtime.probePackage(pkg, artifact.Platform, nil)
	if probe.State != engine.ProbeReady {
		t.Fatalf("probe %v", probe)
	}
}

func TestChromeArchiveInstallsLinuxRuntimeBeforeVersionProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, events := chromeArchiveTestProduction(t)
	pkg := cat.Packages["chrome"]
	root, err := production.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil {
		t.Fatal(err)
	}
	markerObserved := false
	production.Run = func(name string, args []string, _ []string) (CommandResult, error) {
		*events = append(*events, name+" "+strings.Join(args, " "))
		stage := production.pendingReplacement.Roots[0].Stage
		_, markerErr := os.Lstat(filepath.Join(stage, ".keroack-incomplete-chrome"))
		markerObserved = markerErr == nil
		return CommandResult{}, nil
	}
	stderr := &bytes.Buffer{}
	provisioner := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: production, Stderr: stderr}
	summary, err := provisioner.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 0 {
		t.Fatalf("Chrome install failed: summary=%#v err=%v stderr=%q", summary, err, stderr.String())
	}
	if len(*events) != 11 || (*events)[0] != "/fake/dpkg-query -W -f=${db:Status-Abbrev} libnspr4" || (*events)[2] != (*events)[0] || (*events)[3] != (*events)[1] || (*events)[4] != "/fake/apt-get -o DPkg::Lock::Timeout=600 install -y libnspr4 libnss3" || !strings.HasSuffix((*events)[7], "/chrome --version") || (*events)[10] != root+"/chrome --version" {
		t.Fatalf("Chrome runtime install/probe order %#v", *events)
	}
	if !markerObserved {
		t.Fatal("Chrome runtime install ran outside the package publication guard")
	}
	*events = nil
	summary, err = provisioner.Execute(engine.Request{Action: "verify", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 0 {
		t.Fatalf("Chrome verify failed: summary=%#v err=%v", summary, err)
	}
	if len(*events) != 3 || !strings.HasPrefix((*events)[0], "/fake/dpkg-query ") || !strings.HasSuffix((*events)[2], "/chrome --version") {
		t.Fatalf("Chrome verify performed a mutation: %#v", *events)
	}
}

func TestPowerShellArchiveInstallVerifyAndRepair(t *testing.T) {
	t.Parallel()
	cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	platform := hostPlatform()
	pkg := cat.Packages["powershell"]
	artifact := cat.Artifacts["powershell-"+platform]
	files := map[string][]byte{}
	for i := range artifact.CriticalFiles {
		critical := &artifact.CriticalFiles[i]
		files[critical.Path] = []byte("fake " + critical.Path)
		critical.SHA256 = sha256Hex(files[critical.Path])
	}
	var payload []byte
	if *artifact.Archive == "zip" {
		payload = zipBytes(t, files, 0o755)
	} else {
		payload = tarGzBytes(t, files)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	artifact.URL, artifact.SHA256 = server.URL+"/powershell", sha256Hex(payload)
	size := int64(len(payload))
	artifact.Size = &size
	cat.Artifacts[artifact.ID] = artifact
	p := newTestProduction(cat, layout)
	p.HTTP = server.Client()
	base := filepath.Join(layout.Home, "PowerShell root with spaces")
	root := base
	roots := map[string]string{"powershell": base}
	p.ReadFile = func(path string, limit int64) ([]byte, error) {
		if path != "/etc/os-release" || limit != maxOSReleaseBytes {
			t.Fatalf("unexpected read %s", path)
		}
		return []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), nil
	}
	p.LookPath = func(name string) (string, error) {
		if name != "dpkg-query" {
			t.Fatalf("managed PowerShell used ambient command %s", name)
		}
		return "/fake/dpkg-query", nil
	}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("ready system prerequisites triggered installation")
		return CommandResult{}, nil
	}
	version := "PowerShell " + *pkg.Pin + "\n"
	p.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
		if _, bounded := ctx.Deadline(); !bounded {
			t.Fatal("unbounded probe")
		}
		if name == "/fake/dpkg-query" {
			return CommandResult{Stdout: "ii "}, nil
		}
		if name != filepath.Join(root, *artifact.InstalledExecutable) || !slices.Equal(args, []string{"--version"}) {
			t.Fatalf("unexpected version probe %s %v", name, args)
		}
		return CommandResult{Stdout: version}, nil
	}
	install := func() {
		t.Helper()
		if result := p.installPackage(pkg, platform, nil, roots); !result.Installed {
			t.Fatalf("installation failed: %#v", result)
		}
		if result := p.probePackage(pkg, platform, roots); result.State != engine.ProbeReady {
			t.Fatalf("installed PowerShell not ready: %#v", result)
		}
	}
	install()
	receipt := filepath.Join(root, ".keroack-receipts", "powershell")
	before, err := os.Stat(receipt)
	if err != nil {
		t.Fatal(err)
	}
	install()
	after, err := os.Stat(receipt)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("ready install rewrote receipt: %v", err)
	}
	_, paths, _, err := p.environmentFor(pkg, platform, roots, root)
	if err != nil || !slices.Equal(paths, []string{root}) {
		t.Fatalf("PowerShell PATH publication: %v %v", paths, err)
	}
	for _, versionOutput := range []string{"PowerShell 7.6.0\n", "PowerShell " + *pkg.Pin + "-preview.1\n", "PowerShell " + *pkg.Pin + "\nunexpected output\n"} {
		version = versionOutput
		if result := p.probePackage(pkg, platform, roots); result.State == engine.ProbeReady {
			t.Fatalf("invalid identity accepted: %q", versionOutput)
		}
	}
	version = "PowerShell " + *pkg.Pin + "\n"
	for _, critical := range artifact.CriticalFiles {
		path := filepath.Join(root, critical.Path)
		if err := os.WriteFile(path, []byte("damaged"), 0o755); err != nil {
			t.Fatal(err)
		}
		if result := p.probePackage(pkg, platform, roots); result.State == engine.ProbeReady {
			t.Fatalf("corrupt critical file accepted: %s", critical.Path)
		}
		if body, err := os.ReadFile(path); err != nil || string(body) != "damaged" {
			t.Fatalf("verify repaired critical file: %s %v", critical.Path, err)
		}
		install()
	}
	if err := os.Remove(receipt); err != nil {
		t.Fatal(err)
	}
	if result := p.probePackage(pkg, platform, roots); result.State == engine.ProbeReady {
		t.Fatal("missing receipt accepted")
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatalf("verify recreated receipt: %v", err)
	}
}

func TestChromeArchivePrerequisiteFailureDiscardsPrivateStage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, events := chromeArchiveTestProduction(t)
	production.Run = func(name string, args []string, _ []string) (CommandResult, error) {
		*events = append(*events, name+" "+strings.Join(args, " "))
		return CommandResult{}, errors.New("apt failed")
	}
	provisioner := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: production}
	summary, err := provisioner.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 1 {
		t.Fatalf("Chrome prerequisite failure: summary=%#v err=%v", summary, err)
	}
	root, rootErr := production.Layout.packageRoot(cat, cat.Packages["chrome"], "linux-x64", nil)
	if rootErr != nil {
		t.Fatal(rootErr)
	}
	if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
		t.Fatalf("Chrome prerequisite failure exposed active runtime: %v", statErr)
	}
	for _, absent := range []string{"chrome", filepath.Join(".keroack-receipts", "chrome")} {
		if _, statErr := os.Lstat(filepath.Join(root, absent)); !os.IsNotExist(statErr) {
			t.Errorf("Chrome prerequisite failure published %s: %v", absent, statErr)
		}
	}
	if len(*events) != 5 || (*events)[4] != "/fake/apt-get -o DPkg::Lock::Timeout=600 install -y libnspr4 libnss3" || (*events)[0] != (*events)[2] || (*events)[1] != (*events)[3] {
		t.Fatalf("commands after Chrome prerequisite failure: %#v", *events)
	}
}

func TestChromeArchiveRepairsOnlyMissingPrerequisitesWithoutReplacingReceipt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, _ := chromeArchiveTestProduction(t)
	pkg := cat.Packages["chrome"]
	if err := production.installDirectArchive(pkg, "linux-x64", nil); err != nil {
		t.Fatal(err)
	}
	root, _ := production.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	receiptPath := production.packageReceiptPath(root, pkg.ID)
	before, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	missing := true
	originalProbe := production.RunProbe
	production.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
		if name != "/fake/dpkg-query" {
			return originalProbe(ctx, name, args)
		}
		id := args[len(args)-1]
		if id == "libnss3" || !missing {
			return CommandResult{Stdout: "hi \n"}, nil
		}
		return CommandResult{ExitCode: 1}, nil
	}
	production.Run = func(_ string, args []string, _ []string) (CommandResult, error) {
		if strings.Join(args, " ") != "-o DPkg::Lock::Timeout=600 install -y libnspr4" {
			return CommandResult{}, fmt.Errorf("unexpected repair: %v", args)
		}
		missing = false
		return CommandResult{}, nil
	}
	production.HTTP = &http.Client{Transport: challengeTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("archive download must not run during prerequisite repair")
	})}
	if err := production.installDirectArchive(pkg, "linux-x64", nil); err != nil {
		t.Fatal(err)
	}
	if probe := production.probePackage(pkg, "linux-x64", nil); missing || probe.State != engine.ProbeReady {
		t.Fatalf("prerequisite repair did not restore readiness: missing=%v probe=%#v", missing, probe)
	}
	after, err := os.ReadFile(receiptPath)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("receipt changed during prerequisite repair: %v", err)
	}
	afterInfo, err := os.Stat(receiptPath)
	if err != nil || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("receipt identity changed during prerequisite repair: %v", err)
	}
}

func TestChromeArchiveRepairsFailedSemanticProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	for _, missingPrerequisite := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing-prerequisite-%t", missingPrerequisite), func(t *testing.T) {
			testChromeArchiveRepairsFailedSemanticProbe(t, missingPrerequisite)
		})
	}
}

func testChromeArchiveRepairsFailedSemanticProbe(t *testing.T, missingPrerequisite bool) {
	t.Helper()
	production, cat, _ := chromeArchiveTestProduction(t)
	pkg := cat.Packages["chrome"]
	if err := production.installDirectArchive(pkg, "linux-x64", nil); err != nil {
		t.Fatal(err)
	}
	root, err := production.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(root, "chrome")
	if err := os.WriteFile(executable, []byte("broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	originalProbe := production.RunProbe
	missing := missingPrerequisite
	production.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
		if name == "/fake/dpkg-query" && args[len(args)-1] == "libnspr4" && missing {
			return CommandResult{ExitCode: 1}, nil
		}
		if name == executable {
			body, err := os.ReadFile(executable)
			if err != nil || string(body) != "chrome" {
				return CommandResult{ExitCode: 1}, err
			}
		}
		return originalProbe(ctx, name, args)
	}
	repairs := 0
	production.Run = func(name string, args []string, _ []string) (CommandResult, error) {
		if !missing || name != "/fake/apt-get" || strings.Join(args, " ") != "-o DPkg::Lock::Timeout=600 install -y libnspr4" {
			t.Fatalf("unexpected prerequisite repair: %s %v", name, args)
		}
		repairs++
		missing = false
		return CommandResult{}, nil
	}
	if probe := production.probePackage(pkg, "linux-x64", nil); probe.State != engine.ProbeAbsent {
		t.Fatalf("broken executable was not detected: %#v", probe)
	}
	if result := production.installPackage(pkg, "linux-x64", nil, nil); !result.Installed || result.Blocked {
		t.Fatalf("low-level semantic repair failed: %#v", result)
	}
	if body, err := os.ReadFile(executable); err != nil || string(body) != "chrome" {
		t.Fatalf("archive bytes were not restored: %q %v", body, err)
	}
	if missing || (missingPrerequisite && repairs != 1) || (!missingPrerequisite && repairs != 0) {
		t.Fatalf("unexpected prerequisite repair result: missing=%v repairs=%d", missing, repairs)
	}
}

func TestChromePrerequisiteOnlyRepairHonorsArchiveLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, _ := chromeArchiveTestProduction(t)
	pkg := cat.Packages["chrome"]
	if err := production.installDirectArchive(pkg, "linux-x64", nil); err != nil {
		t.Fatal(err)
	}
	root, err := production.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil {
		t.Fatal(err)
	}
	before := directTree(t, root)
	authority, err := physicalDirectory(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer authority.Close()
	release, err := acquireArchiveLock(authority, root)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		return CommandResult{ExitCode: 1}, nil
	}
	production.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("prerequisite mutation ran without the archive lock")
		return CommandResult{}, nil
	}
	result := production.installPackage(pkg, "linux-x64", nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "already running") {
		t.Fatalf("busy prerequisite repair was not blocked: %#v", result)
	}
	if after := directTree(t, root); !reflect.DeepEqual(before, after) {
		t.Fatalf("busy repair changed archive state: before=%v after=%v", before, after)
	}
}

func TestChromeArchiveActivePublicationBlocksBeforePrerequisites(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, events := chromeArchiveTestProduction(t)
	pkg := cat.Packages["chrome"]
	root, err := production.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil {
		t.Fatal(err)
	}
	publication, err := production.beginPackagePublication(pkg, "linux-x64", root)
	if err != nil {
		t.Fatal(err)
	}
	defer publication.close()
	provisioner := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: production}
	summary, err := provisioner.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 1 {
		t.Fatalf("active Chrome publication: summary=%#v err=%v", summary, err)
	}
	if len(*events) != 0 {
		t.Fatalf("active Chrome publication allowed native mutation: %#v", *events)
	}
	if err := unchangedDirectFile(publication.root, publication.marker, publication.markerBefore); err != nil {
		t.Fatalf("competing Chrome install changed the active marker: %v", err)
	}
}

func TestChromeArchiveChecksumFailureBlocksBeforePrerequisites(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, events := chromeArchiveTestProduction(t)
	for id, artifact := range cat.Artifacts {
		artifact.SHA256 = strings.Repeat("0", 64)
		cat.Artifacts[id] = artifact
	}
	provisioner := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: production}
	summary, err := provisioner.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 1 {
		t.Fatalf("Chrome checksum failure: summary=%#v err=%v", summary, err)
	}
	if !slices.Equal(*events, []string{"/fake/dpkg-query -W -f=${db:Status-Abbrev} libnspr4", "/fake/dpkg-query -W -f=${db:Status-Abbrev} libnss3"}) {
		t.Fatalf("Chrome checksum failure allowed native mutation: %#v", *events)
	}
}

func TestChromeArchiveUnsupportedReleaseBlocksBeforeMutation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux archive runtime prerequisites")
	}
	production, cat, events := chromeArchiveTestProduction(t)
	production.ReadFile = func(path string, limit int64) ([]byte, error) {
		if path != "/etc/os-release" || limit != maxOSReleaseBytes {
			return nil, fmt.Errorf("unexpected native read %s at %d bytes", path, limit)
		}
		return []byte("ID=ubuntu\nVERSION_CODENAME=questing\n"), nil
	}
	var stderr bytes.Buffer
	provisioner := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: production, Stderr: &stderr}
	summary, err := provisioner.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackageID, Selection: "chrome"})
	if err != nil || summary.Failures != 1 || !strings.Contains(stderr.String(), "unsupported Ubuntu release: questing") {
		t.Fatalf("unsupported Chrome release: summary=%#v err=%v stderr=%q", summary, err, stderr.String())
	}
	if len(*events) != 0 {
		t.Fatalf("commands ran for unsupported Chrome release: %#v", *events)
	}
}

func TestArchiveRuntimePrerequisitesDoNotRunOutsideLinux(t *testing.T) {
	t.Parallel()
	production := newTestProduction(&catalog.Catalog{}, testLayout(t))
	production.Run = func(string, []string, []string) (CommandResult, error) {
		return CommandResult{}, errors.New("native package command ran")
	}
	pkg := catalog.Package{PlatformBindings: map[string]catalog.PlatformBinding{
		"macos-arm64": {Backend: "managed-direct", InstallIDs: []string{"linux-only"}},
		"windows-x64": {Backend: "managed-direct", InstallIDs: []string{"linux-only"}},
	}}
	for _, platformID := range []string{"macos-arm64", "windows-x64"} {
		if err := production.installLinuxArchivePrerequisites(pkg, platformID); err != nil {
			t.Errorf("%s archive prerequisites: %v", platformID, err)
		}
	}
}

func chromeArchiveTestProduction(t *testing.T) (*Production, *catalog.Catalog, *[]string) {
	t.Helper()
	payload := zipBytes(t, map[string][]byte{"chrome": []byte("chrome")}, 0o755)
	artifact, server := serveBytes(t, payload)
	format, rootName, mode, installed := "zip", "chrome-linux64", "synthetic", "chrome"
	artifact.ID, artifact.Platform = "chrome-linux-x64", "linux-x64"
	artifact.Archive, artifact.ArchiveRootName = &format, &rootName
	artifact.ArchiveRootMode, artifact.InstalledExecutable = &mode, &installed
	layout := testLayout(t)
	t.Setenv("GITHUB_ENV", filepath.Join(t.TempDir(), "github-env"))
	t.Setenv("GITHUB_PATH", filepath.Join(t.TempDir(), "github-path"))
	pkg := catalog.Package{
		ID: "chrome", Strategy: "direct-archive", Pin: ptr("153.0.8010.36"), RootUnit: ptr("chrome"),
		Artifacts: []string{artifact.ID}, Platforms: []string{"linux-x64"},
		Probe:        catalog.Probe{Kind: "command-version", Executable: "chrome", Expected: []catalog.ProbeExpected{{Name: "version", Value: "153.0.8010.36"}}},
		Requirements: map[string]catalog.Requirement{"linux-x64": {DiskBytes: 1, Privilege: "none"}},
		PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {
			Backend: "managed-direct", InstallIDs: []string{"libnspr4", "libnss3"}, DiskDestinations: []string{"managed-root"},
			ReleaseOverrides: map[string][]string{"noble": {"libnspr4", "libnss3"}},
		}},
	}
	pkg = validTestPackage(pkg, "linux-x64")
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{artifact.ID: artifact}, Packages: map[string]catalog.Package{"chrome": pkg},
		Platforms: map[string]catalog.Platform{"linux-x64": {ID: "linux-x64", OS: "linux", Architecture: "x86_64"}},
		RootUnits: map[string]catalog.RootUnit{"chrome": {ID: "chrome", Override: true, Exception: "none"}},
	}
	production := newTestProduction(cat, layout)
	production.HTTP = server.Client()
	production.ReadFile = func(path string, limit int64) ([]byte, error) {
		if path != "/etc/os-release" || limit != maxOSReleaseBytes {
			return nil, fmt.Errorf("unexpected native read %s at %d bytes", path, limit)
		}
		return []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), nil
	}
	production.IsRoot = func() bool { return true }
	production.AptListsPresent = func() bool { return true }
	production.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	events := []string{}
	prerequisitesInstalled := false
	production.Run = func(name string, args []string, _ []string) (CommandResult, error) {
		events = append(events, name+" "+strings.Join(args, " "))
		return CommandResult{}, nil
	}
	production.RunProbe = func(_ context.Context, name string, args []string) (CommandResult, error) {
		events = append(events, name+" "+strings.Join(args, " "))
		if len(args) > 0 && args[0] == "-W" {
			for _, event := range events {
				prerequisitesInstalled = prerequisitesInstalled || strings.Contains(event, "apt-get -o DPkg::Lock::Timeout=600 install")
			}
			if prerequisitesInstalled {
				return CommandResult{Stdout: "hi \n"}, nil
			}
			return CommandResult{ExitCode: 1}, nil
		}
		return CommandResult{Stdout: "Google Chrome for Testing 153.0.8010.36\n"}, nil
	}
	return production, cat, &events
}

func TestRootOverrideIsInstallDestination(t *testing.T) {
	t.Parallel()
	payload, sum := goArchive(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	layout := testLayout(t)
	installed := "bin/go"
	if hostIsWindows() {
		installed = "bin/go.exe"
	}
	format := "tar-gz"
	mode := "implicit"
	rootName := "go"
	artifact := catalog.Artifact{
		ID: "go", Platform: hostPlatform(), URL: server.URL, SHA256: sum,
		Archive: &format, ArchiveRootName: &rootName, ArchiveRootMode: &mode, InstalledExecutable: &installed,
	}
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"go": artifact},
		RootUnits: map[string]catalog.RootUnit{"go": {ID: "go", Override: true, Exception: "none"}},
	}
	runtime := newTestProduction(cat, layout)
	runtime.HTTP = server.Client()
	override := filepath.Join(t.TempDir(), "custom-go")
	pkg := catalog.Package{ID: "go", Strategy: "direct-archive", Artifacts: []string{"go"}, Pin: ptr("1.27.1"), RootUnit: ptr("go")}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	roots := map[string]string{"go": override}
	result := runtime.installPackage(pkg, artifact.Platform, nil, roots)
	if !result.Installed {
		t.Fatalf("%#v", result)
	}
	destination := override
	body, err := os.ReadFile(filepath.Join(destination, filepath.FromSlash(installed)))
	if err != nil {
		t.Fatalf("override root was not used: %s", destination)
	}
	if string(body) != "go-toolchain" {
		t.Fatalf("override extract bytes %q", body)
	}
	defaultRoot, err := runtime.Layout.packageRoot(cat, pkg, artifact.Platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	if physicalFile(filepath.Join(defaultRoot, filepath.FromSlash(installed))) {
		t.Fatal("package was installed to the default root despite --root")
	}
}

func TestManagedRootsSelectOwningPackageVersions(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	layout := testLayout(t)
	for _, platform := range []string{"linux-x64", "linux-arm64", "macos-x64", "macos-arm64", "windows-x64", "windows-arm64"} {
		for _, id := range []string{"node", "python", "rust", "android", "go"} {
			pkg := cat.Packages[id]
			if !slices.Contains(pkg.Platforms, platform) {
				continue
			}
			root, err := layout.packageRoot(cat, pkg, platform, nil)
			if err != nil || root != filepath.Join(layout.Packages, *pkg.RootUnit, packageVersion(pkg, platform)) {
				t.Fatalf("%s/%s manager home: %q %v", platform, id, root, err)
			}
			custom := filepath.Join(layout.Home, "custom home")
			root, err = layout.packageRoot(cat, pkg, platform, map[string]string{*pkg.RootUnit: custom})
			if err != nil || root != custom {
				t.Fatalf("%s/%s manager override: %q %v", platform, id, root, err)
			}
		}
	}
	goPackage := cat.Packages["go"]
	goPackage.Pin = ptr("1.99.0")
	cat.Packages["go"] = goPackage
	root, err := layout.packageRoot(cat, goPackage, "linux-x64", nil)
	if err != nil || root != filepath.Join(layout.Packages, "go", "1.99.0") {
		t.Fatalf("versioned managed root lost: %q %v", root, err)
	}
	layout.PlatformOS = "macos"
	jdk := cat.Packages["jdk"]
	base := filepath.Join(layout.Home, "custom jdk")
	root, err = layout.packageRoot(cat, jdk, "macos-arm64", map[string]string{"jdk": base})
	if err != nil || root != base {
		t.Fatalf("macOS JDK bundle layout: %q %v", root, err)
	}
}

func TestPublishEnvWritesProfileBlock(t *testing.T) {
	t.Parallel()
	payload := []byte("jq")
	artifact, server := serveBytes(t, payload)
	name := "jq"
	if hostIsWindows() {
		name = "jq.exe"
	}
	artifact.InstalledExecutable = &name
	layout := testLayout(t)
	layout.PlatformOS = "linux"
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"jq": artifact},
		Platforms: map[string]catalog.Platform{artifact.Platform: {ID: artifact.Platform}},
		RootUnits: map[string]catalog.RootUnit{"jq": {ID: "jq", Override: true, Exception: "none"}},
	}
	runtime := newTestProduction(cat, layout)
	runtime.HTTP = server.Client()
	runtime.Publisher = DefaultPublisher{Layout: layout, Target: PublisherUser, userEnvironment: newFakeUserEnvironment(nil)}
	pkg := catalog.Package{ID: "jq", Strategy: "direct-executable", Artifacts: []string{"jq"}, Pin: ptr("1.8.2"), RootUnit: ptr("jq")}
	pkg = validTestPackage(pkg, artifact.Platform)
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	if result := runtime.installPackage(pkg, artifact.Platform, nil, nil); !result.Installed {
		t.Fatalf("%#v", result)
	}
	if err := runtime.PublishEnv(pkg, artifact.Platform, nil); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(layout.Profiles[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := runtime.Layout.packageRoot(cat, pkg, artifact.Platform, nil)
	if !bytes.Contains(content, []byte("# >>> keroack jq >>>")) || !bytes.Contains(content, []byte(root)) {
		t.Fatalf("profile block missing: %s", content)
	}
}

func TestManagedPythonIsFoundByUvsLayoutWithoutAskingUv(t *testing.T) {
	root := t.TempDir()
	write := func(relative string) string {
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("python"), 0o755); err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	if got := managedPythonInRoot(root, "3.14.8"); got != "" {
		t.Fatalf("an empty root found %q", got)
	}
	interpreter := write("cpython-3.14.8-linux-x86_64-gnu/bin/python3.14")
	write("cpython-3.14.7-linux-x86_64-gnu/bin/python3.14")
	write("cpython-3.14.8+freethreaded-linux-x86_64-gnu/bin/python3.14")
	if got := managedPythonInRoot(root, "3.14.8"); got != interpreter {
		t.Fatalf("found %q, want %q", got, interpreter)
	}
	// Two interpreters of the version leave the answer to uv.
	write("cpython-3.14.8-linux-x86_64-musl/bin/python3.14")
	if got := managedPythonInRoot(root, "3.14.8"); got != "" {
		t.Fatalf("an ambiguous root found %q", got)
	}
}

func TestCatalogPythonManagedRuntimeInstall(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	platform := hostPlatform()
	uvBytes := []byte("uv-fake")
	var archive []byte
	var format, rootName, mode, installed string
	if hostIsWindows() {
		archive = zipBytes(t, map[string][]byte{"uv.exe": uvBytes})
		format, rootName, mode, installed = "zip", "uv-release", "synthetic", "uv.exe"
	} else {
		archive = tarGzBytes(t, map[string][]byte{"uv-linux/uv": uvBytes})
		format, rootName, mode, installed = "tar-gz", "uv-linux", "implicit", "uv"
	}
	archiveSum := sha256Hex(archive)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	}))
	t.Cleanup(server.Close)
	repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	uvArtifactID := "uv-" + platform
	uvArtifact := repo.Artifacts[uvArtifactID]
	uvArtifact.URL = server.URL + "/uv"
	uvArtifact.SHA256 = archiveSum
	uvArtifact.Archive = &format
	uvArtifact.ArchiveRootName = &rootName
	uvArtifact.ArchiveRootMode = &mode
	uvArtifact.InstalledExecutable = &installed
	uvArtifact.CriticalFiles[0].Path = installed
	uvArtifact.CriticalFiles[0].SHA256 = sha256Hex(uvBytes)
	repo.Artifacts[uvArtifactID] = uvArtifact
	runtime := newTestProduction(repo, layout)
	runtime.HTTP = server.Client()
	pythonPkg := repo.Packages["python"]
	uvPkg := repo.Packages["uv"]
	pythonVersion := packageVersion(pythonPkg, platform)
	installation := "cpython-" + pythonVersion + "-test"
	var recorded [][]string
	runtime.Run = func(name string, args []string, env []string) (CommandResult, error) {
		recorded = append(recorded, append([]string{name}, args...))
		recorded = append(recorded, env)
		if containsArg(args, "install") {
			installDir := ""
			for _, item := range env {
				if strings.HasPrefix(item, "UV_PYTHON_INSTALL_DIR=") {
					installDir = strings.TrimPrefix(item, "UV_PYTHON_INSTALL_DIR=")
				}
			}
			for i, arg := range args {
				if arg == "--install-dir" && i+1 < len(args) {
					installDir = args[i+1]
				}
			}
			if installDir == "" {
				return CommandResult{ExitCode: 1, Stderr: "missing install dir"}, nil
			}
			bin := "python"
			if hostIsWindows() {
				bin = "python.exe"
			}
			dest := filepath.Join(installDir, installation, bin)
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return CommandResult{}, err
			}
			if err := os.WriteFile(dest, []byte("python"), 0o755); err != nil {
				return CommandResult{}, err
			}
			return CommandResult{}, nil
		}
		if containsArg(args, "list") {
			root, err := runtime.Layout.packageRoot(repo, pythonPkg, platform, nil)
			if err != nil {
				return CommandResult{}, err
			}
			bin := "python"
			if hostIsWindows() {
				bin = "python.exe"
			}
			path := filepath.Join(root, installation, bin)
			body, err := json.Marshal([]map[string]string{{
				"version":        pythonVersion,
				"implementation": "cpython",
				"path":           path,
			}})
			if err != nil {
				return CommandResult{}, err
			}
			return CommandResult{Stdout: string(body)}, nil
		}
		return CommandResult{ExitCode: 1, Stderr: "unexpected uv invocation"}, nil
	}
	uvResult := runtime.installPackage(uvPkg, platform, nil, nil)
	if !uvResult.Installed {
		t.Fatalf("uv %#v", uvResult)
	}
	if probe := runtime.probePackage(uvPkg, platform, nil); probe.State != engine.ProbeReady {
		t.Fatalf("verified uv binary is not ready: %#v", probe)
	}
	result := runtime.installPackage(pythonPkg, platform, nil, nil)
	if !result.Installed {
		t.Fatalf("python %#v recorded %v", result, recorded)
	}
	if !containsArg(recorded[0], "python") || !containsArg(recorded[0], "install") || !containsArg(recorded[0], pythonVersion) {
		t.Fatalf("uv python install argv %v", recorded)
	}
	root, err := runtime.Layout.packageRoot(repo, pythonPkg, platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	dirArg, envVar, archiveCache := false, false, false
	for i, arg := range recorded[0] {
		if arg == "--install-dir" && i+1 < len(recorded[0]) && recorded[0][i+1] == root {
			dirArg = true
		}
	}
	if len(recorded) > 1 {
		for _, item := range recorded[1] {
			if item == "UV_PYTHON_INSTALL_DIR="+root {
				envVar = true
			}
			// The interpreter archive stays in the download cache, so a fresh root, such
			// as a CI container's, installs it without fetching it again.
			if item == "UV_PYTHON_CACHE_DIR="+filepath.Join(layout.Cache, "uv-python") {
				archiveCache = true
			}
		}
	}
	if !dirArg || !envVar {
		t.Fatalf("python root not passed to uv: %v %s", recorded, root)
	}
	if !archiveCache {
		t.Fatalf("python archive cache not passed to uv: %v", recorded)
	}
	bin := "python"
	if hostIsWindows() {
		bin = "python.exe"
	}
	if _, err := os.ReadFile(filepath.Join(root, installation, bin)); err != nil {
		t.Fatal("managed python interpreter missing")
	}
	if runtime.pythonExecutable(pythonPkg, platform, nil, root) == "" {
		t.Fatal("managed python interpreter missing")
	}
	if err := runtime.PublishEnv(pythonPkg, platform, nil); err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile(layout.Profiles[0].Path)
	if err != nil || !strings.Contains(string(profile), "UV_PYTHON_INSTALL_DIR=") || !strings.Contains(string(profile), root) {
		t.Fatalf("python env %q want %s: %v", profile, root, err)
	}
	probe := runtime.probePackage(pythonPkg, platform, nil)
	if probe.State != engine.ProbeReady {
		t.Fatalf("python probe %v", probe)
	}
	uvRoot, err := layout.packageRoot(repo, uvPkg, platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uvRoot, installed), []byte("corrupt uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if probe := runtime.probePackage(uvPkg, platform, nil); probe.State == engine.ProbeReady {
		t.Fatal("corrupt uv binary reported ready")
	}
}

func TestPackageManagerInvokesNativeManager(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	runtime := newTestProduction(&catalog.Catalog{Packages: map[string]catalog.Package{}}, layout)
	var ran []string
	runtime.LookPath = func(name string) (string, error) {
		return filepath.Join(layout.Cache, name), nil
	}
	runtime.Run = func(name string, args []string, env []string) (CommandResult, error) {
		ran = append(ran, name)
		ran = append(ran, args...)
		return CommandResult{}, nil
	}
	pkg := catalog.Package{
		ID:       "git",
		Strategy: "package-manager",
		PlatformBindings: map[string]catalog.PlatformBinding{
			"linux-x64":   {Backend: "apt", InstallIDs: []string{"git"}},
			"windows-x64": {Backend: "winget", InstallIDs: []string{"Git.Git"}},
			"macos-arm64": {Backend: catalog.BackendHomebrewFormula, InstallIDs: []string{"git"}},
		},
	}
	pkg = validTestPackage(pkg, hostPlatform())
	result := runtime.installPackage(pkg, hostPlatform(), nil, nil)
	if !result.Installed {
		t.Fatalf("%#v", result)
	}
	if strings.Contains(result.Detail, "not yet ported") {
		t.Fatal(result.Detail)
	}
	if len(ran) == 0 {
		t.Fatal("native package manager was not invoked")
	}
}

func TestArchiveTraversalRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "evil.zip")
	if err := os.WriteFile(archive, zipBytes(t, map[string][]byte{"../evil": []byte("x")}), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "out")
	if err := extractArchive(archive, "zip", dest, "root", "synthetic", nil, true, false); err == nil {
		t.Fatal("zip slip must be refused")
	}
	tarball := filepath.Join(dir, "evil.tgz")
	symlinkTar := tarGzWithSymlink(t, "go/bin", "/tmp")
	if err := os.WriteFile(tarball, symlinkTar, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractArchive(tarball, "tar-gz", dest, "go", "implicit", nil, true, false); err == nil {
		t.Fatal("absolute tar symlink must be refused")
	}
}

func TestArchiveRejectsSymlinkDestination(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive.tgz")
	if err := os.WriteFile(archive, tarGzBytes(t, map[string][]byte{"root/bin/tool": []byte("tool")}), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "destination")
	if err := os.Symlink(outside, destination); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := extractArchive(archive, "tar-gz", destination, "root", "implicit", nil, true, false); err == nil {
		t.Fatal("symlink destination was accepted")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("archive wrote through destination symlink: %v %v", entries, err)
	}
}

func TestArchiveNonFlattenPublishesDeclaredRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive.tgz")
	if err := os.WriteFile(archive, tarGzBytes(t, map[string][]byte{"root/bin/tool": []byte("tool")}), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "destination")
	if err := extractArchive(archive, "tar-gz", destination, "root", "implicit", nil, false, false); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(destination, "root", "bin", "tool")); err != nil || string(body) != "tool" {
		t.Fatalf("declared root was not published: %q %v", body, err)
	}
}

func TestArchivePublicationPreservesUnownedCollision(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	selected := filepath.Join(dir, "selected")
	destination := filepath.Join(dir, "destination")
	for _, path := range []string{selected, destination} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(selected, "owned"), []byte("download"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(selected, "later"), []byte("later"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "owned"), []byte("user"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publishArchiveEntries(selected, destination, []string{"owned", "later"}, false); err == nil || !strings.Contains(err.Error(), "unowned") {
		t.Fatalf("unowned collision result: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(destination, "owned")); err != nil || string(body) != "user" {
		t.Fatalf("unowned collision was replaced: %q %v", body, err)
	}
	if _, err := os.Lstat(filepath.Join(destination, "later")); !os.IsNotExist(err) {
		t.Fatalf("partial archive entry was published: %v", err)
	}
}

func TestArchivePublicationRollsBackLateEntryFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	selected := filepath.Join(dir, "selected")
	destination := filepath.Join(dir, "destination")
	for _, path := range []string{selected, destination} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(selected, name), []byte("new-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destination, name), []byte("old-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	published := 0
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(oldName, filepath.Join("new", "")) {
			published++
			if published == 2 {
				return errors.New("injected late failure")
			}
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	if err := publishArchiveEntriesWithRename(selected, destination, []string{"first", "second"}, true, rename); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("late failure result: %v", err)
	}
	for _, name := range []string{"first", "second"} {
		body, err := os.ReadFile(filepath.Join(destination, name))
		if err != nil || string(body) != "old-"+name {
			t.Fatalf("%s was not rolled back: %q %v", name, body, err)
		}
	}
}

func TestArchivePublicationRejectsReplacedDestinationAuthority(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	selected := filepath.Join(dir, "selected")
	destination := filepath.Join(dir, "destination")
	detached := filepath.Join(dir, "detached")
	for _, path := range []string{selected, destination} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(selected, "tool"), []byte("download"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "tool"), []byte("owned"), 0o644); err != nil {
		t.Fatal(err)
	}
	swapped := false
	rootPinned := false
	rename := func(root *os.Root, oldName, newName string) error {
		if !swapped && strings.Contains(oldName, filepath.Join("new", "")) {
			swapped = true
			if hostIsWindows() {
				before, err := root.Stat(".")
				if err != nil {
					return err
				}
				renameErr := os.Rename(destination, detached)
				if !errors.Is(renameErr, syscall.Errno(32)) {
					t.Fatalf("open Windows destination was not pinned: %v", renameErr)
				}
				after, err := os.Stat(destination)
				if err != nil || !os.SameFile(before, after) {
					t.Fatalf("pinned destination identity changed: %v", err)
				}
				rootPinned = true
				if err := os.WriteFile(filepath.Join(destination, "user"), []byte("user"), 0o644); err != nil {
					return err
				}
				return renameErr
			}
			if err := os.Rename(destination, detached); err != nil {
				return err
			}
			if err := os.Mkdir(destination, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(destination, "user"), []byte("user"), 0o644); err != nil {
				return err
			}
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"tool"}, true, rename)
	if rootPinned {
		if !errors.Is(err, syscall.Errno(32)) {
			t.Fatalf("pinned destination result: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "destination changed") {
		t.Fatalf("replaced destination result: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(destination, "user")); err != nil || string(body) != "user" {
		t.Fatalf("replacement destination was modified: %q %v", body, err)
	}
	if rootPinned {
		if got := readText(t, filepath.Join(destination, "tool")); got != "owned" {
			t.Fatalf("pinned destination was not rolled back: %q", got)
		}
		if _, err := os.Lstat(detached); !os.IsNotExist(err) {
			t.Fatalf("pinned destination was moved: %v", err)
		}
		return
	}
	if _, err := os.Lstat(filepath.Join(destination, "tool")); !os.IsNotExist(err) {
		t.Fatalf("download was published into replacement destination: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(detached, "tool")); err != nil || string(body) != "owned" {
		t.Fatalf("original destination was not rolled back: %q %v", body, err)
	}
}

func TestArchiveRollbackPreservesConcurrentEntryReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	selected := filepath.Join(dir, "selected")
	destination := filepath.Join(dir, "destination")
	for _, path := range []string{selected, destination} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(selected, name), []byte("new-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destination, name), []byte("old-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	published := 0
	rename := func(root *os.Root, oldName, newName string) error {
		if strings.Contains(oldName, filepath.Join("new", "")) {
			published++
			if published == 2 {
				replacement := filepath.Join(destination, "replacement")
				if err := os.WriteFile(replacement, []byte("concurrent"), 0o644); err != nil {
					return err
				}
				if err := os.Rename(replacement, filepath.Join(destination, "first")); err != nil {
					return err
				}
				return errors.New("injected late failure")
			}
		}
		return archiveRenameNoReplace(root, oldName, newName)
	}
	err := publishArchiveEntriesWithRename(selected, destination, []string{"first", "second"}, true, rename)
	if err == nil || !strings.Contains(err.Error(), "prior entries preserved") {
		t.Fatalf("concurrent rollback result: %v", err)
	}
	if body, readErr := os.ReadFile(filepath.Join(destination, "first")); readErr != nil || string(body) != "concurrent" {
		t.Fatalf("concurrent bytes were overwritten: %q %v", body, readErr)
	}
	entries, readErr := os.ReadDir(destination)
	if readErr != nil {
		t.Fatal(readErr)
	}
	preservedOld := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".keroack-preserved-") {
			body, readErr := os.ReadFile(filepath.Join(destination, entry.Name()))
			if readErr == nil && string(body) == "old-first" {
				preservedOld = true
			}
		}
	}
	if !preservedOld {
		t.Fatal("prior managed bytes were not retained after concurrent replacement")
	}
	if body, readErr := os.ReadFile(filepath.Join(destination, "second")); readErr != nil || string(body) != "old-second" {
		t.Fatalf("second entry was not rolled back: %q %v", body, readErr)
	}
}

func TestDownloadVerifiedRejectsOversizeWithoutReplacingCache(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("too-large"))
	}))
	t.Cleanup(server.Close)
	destination := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(destination, []byte("preserved"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := downloadVerified(server.Client(), server.URL, sha256Hex([]byte("too-large")), destination, 3); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversize download result: %v", err)
	}
	body, err := os.ReadFile(destination)
	if err != nil || string(body) != "preserved" {
		t.Fatalf("existing cache was replaced: %q %v", body, err)
	}
}

func TestDownloadVerifiedPreservesConcurrentCacheReplacement(t *testing.T) {
	t.Parallel()
	destination := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(destination, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := []byte("download")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		replacement := destination + ".user"
		if err := os.WriteFile(replacement, []byte("user"), 0o644); err != nil {
			t.Error(err)
		}
		if err := os.Rename(replacement, destination); err != nil {
			t.Error(err)
		}
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	if err := downloadVerified(server.Client(), server.URL, sha256Hex(payload), destination, int64(len(payload))); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("concurrent replacement result: %v", err)
	}
	body, err := os.ReadFile(destination)
	if err != nil || string(body) != "user" {
		t.Fatalf("concurrent cache bytes were replaced: %q %v", body, err)
	}
}

func TestSharedRootReceiptsRemainPackageSpecific(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	prod := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{
		"first-artifact":  {ID: "first-artifact", Platform: "linux-x64", SHA256: strings.Repeat("1", 64)},
		"second-artifact": {ID: "second-artifact", Platform: "linux-x64", SHA256: strings.Repeat("2", 64)},
	}}, testLayout(t))
	first := catalog.Package{ID: "first", Artifacts: []string{"first-artifact"}}
	second := catalog.Package{ID: "second", Artifacts: []string{"second-artifact"}}
	if err := writeReceipt(prod.packageReceiptPath(root, first.ID), prod.packageReceiptContents(first, "linux-x64")); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(prod.packageReceiptPath(root, second.ID), prod.packageReceiptContents(second, "linux-x64")); err != nil {
		t.Fatal(err)
	}
	if !prod.packageReceiptReady(first, "linux-x64", root) || !prod.packageReceiptReady(second, "linux-x64", root) {
		t.Fatal("one shared-root receipt clobbered the other")
	}
	if err := writeReceipt(prod.packageReceiptPath(root, second.ID), "changed\n"); err != nil {
		t.Fatal(err)
	}
	if !prod.packageReceiptReady(first, "linux-x64", root) || prod.packageReceiptReady(second, "linux-x64", root) {
		t.Fatal("receipt identity was not isolated by package")
	}
	first.Pin = ptr("different")
	if prod.packageReceiptReady(first, "linux-x64", root) {
		t.Fatal("receipt accepted a different package version")
	}
}

func TestCriticalFileProbeRequiresCatalogDigest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "bin", "tool")
	if err := os.WriteFile(path, []byte("pinned"), 0o755); err != nil {
		t.Fatal(err)
	}
	artifact := catalog.Artifact{ID: "tool", Platform: "linux-x64", CriticalFiles: []catalog.CriticalFile{{Path: "bin/tool", SHA256: sha256Hex([]byte("pinned"))}}}
	pkg := catalog.Package{ID: "tool", Artifacts: []string{"tool"}}
	prod := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{"tool": artifact}}, testLayout(t))
	if !prod.criticalFilesReady(pkg, "linux-x64", root) {
		t.Fatal("matching critical file was rejected")
	}
	if err := os.WriteFile(path, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if prod.criticalFilesReady(pkg, "linux-x64", root) {
		t.Fatal("changed critical file was accepted")
	}
}

func TestPythonProbeRejectsUnverifiedInterpreterFallback(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	platform := hostPlatform()
	uvName := "uv"
	if hostIsWindows() {
		uvName = "uv.exe"
	}
	cat := &catalog.Catalog{
		Artifacts: map[string]catalog.Artifact{"uv": {ID: "uv", Platform: platform, InstalledExecutable: &uvName}},
		RootUnits: map[string]catalog.RootUnit{
			"uv":     {ID: "uv"},
			"python": {ID: "python"},
		},
	}
	uv := catalog.Package{ID: "uv", Platforms: []string{hostPlatform()}, RootUnit: ptr("uv"), Pin: ptr("1.0.0"), Artifacts: []string{"uv"}}
	python := catalog.Package{ID: "python", Platforms: []string{hostPlatform()}, Strategy: "managed-runtime", RootUnit: ptr("python"), Pin: ptr("3.14.3")}
	cat.Packages = map[string]catalog.Package{"uv": uv, "python": python}
	prod := newTestProduction(cat, layout)
	uvRoot, _ := layout.packageRoot(cat, uv, platform, nil)
	pythonRoot, _ := layout.packageRoot(cat, python, platform, nil)
	if err := os.MkdirAll(uvRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uvRoot, uvName), []byte("uv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pythonRoot, "unrelated", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pythonRoot, "unrelated", "bin", "python"), []byte("wrong"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeReceipt(prod.packageReceiptPath(pythonRoot, python.ID), "python:3.14.3\n"); err != nil {
		t.Fatal(err)
	}
	prod.Run = func(string, []string, []string) (CommandResult, error) {
		return CommandResult{Stdout: "not-json"}, nil
	}
	if probe := prod.probePackage(python, platform, nil); probe.State == engine.ProbeReady {
		t.Fatalf("unverified fallback interpreter was ready: %#v", probe)
	}
}

func TestManagedPythonPathDeduplicatesAliasesAndRejectsDistinctInterpreters(t *testing.T) {
	for _, aliasKind := range []string{"duplicate", "hardlink", "symlink"} {
		t.Run(aliasKind, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "managed Python with spaces")
			python := filepath.Join(root, "bin", "python3.14")
			writeEnvironmentExecutable(t, python)
			alias := python
			switch aliasKind {
			case "hardlink":
				alias = filepath.Join(root, "bin", "python3")
				if err := os.Link(python, alias); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				alias = filepath.Join(root, "bin", "python")
				if err := os.Symlink(filepath.Base(python), alias); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			discover := func(paths ...string) string {
				entries := make([]map[string]string, 0, len(paths))
				for _, path := range paths {
					entries = append(entries, map[string]string{"version": "3.14.7", "implementation": "cpython", "path": path})
				}
				body, err := json.Marshal(entries)
				if err != nil {
					t.Fatal(err)
				}
				return managedPythonPath(string(body), root, "3.14.7")
			}
			if found := discover(python, alias); found != python {
				t.Fatalf("same interpreter aliases were ambiguous: %q", found)
			}
			if aliasKind == "symlink" {
				if found := discover(alias, python); found != python {
					t.Fatalf("alias order changed physical interpreter: %q", found)
				}
			}
			other := filepath.Join(root, "other", "python3.14")
			writeEnvironmentExecutable(t, other)
			if found := discover(python, alias, other); found != "" {
				t.Fatalf("different interpreters with equal bytes were deduplicated: %q", found)
			}
			outside := filepath.Join(t.TempDir(), "python3.14")
			if err := os.Link(python, outside); err != nil {
				t.Fatal(err)
			}
			if found := discover(outside); found != "" {
				t.Fatalf("external alias bypassed managed containment: %q", found)
			}
		})
	}
}

func TestManagedPythonPathResolvesReportedPathsFromWorkingDirectory(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	root := filepath.Join(cwd, "managed Python with spaces")
	python := filepath.Join(root, "bin", "python")
	writeEnvironmentExecutable(t, python)
	outside := filepath.Join(cwd, "bin", "python")
	writeEnvironmentExecutable(t, outside)
	for _, row := range []struct{ path, want string }{
		{filepath.Join("managed Python with spaces", "bin", "python"), python},
		{filepath.Join("bin", "python"), ""},
	} {
		body, err := json.Marshal([]map[string]string{{"version": "3.14.7", "implementation": "cpython", "path": row.path}})
		if err != nil {
			t.Fatal(err)
		}
		if found := managedPythonPath(string(body), root, "3.14.7"); found != row.want {
			t.Errorf("discovery of %q returned %q; want %q", row.path, found, row.want)
		}
	}
}

func TestDockerProbeRequiresDaemonPluginsAndLinuxServer(t *testing.T) {
	t.Parallel()
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	prod.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	var calls [][]string
	architecture := "linux/amd64\n"
	prod.RunProbe = func(_ context.Context, _ string, args []string) (CommandResult, error) {
		calls = append(calls, append([]string(nil), args...))
		output := "ready\n"
		if len(args) > 0 && args[0] == "info" {
			output = architecture
		}
		return CommandResult{Stdout: output}, nil
	}
	pkg := catalog.Package{ID: "docker", Strategy: "vendor-application", Probe: catalog.Probe{Kind: "docker-readiness", Executable: "docker"}}
	pkg = validTestPackage(pkg, "linux-x64")
	for _, architecture = range []string{"linux/amd64\n", "linux/x86_64\n", "linux/arm64\n", "linux/aarch64\n"} {
		calls = nil
		if probe := prod.probePackage(pkg, "linux-x64", nil); probe.State != engine.ProbeReady || len(calls) != 4 {
			t.Fatalf("docker probe rejected architecture %q: %#v calls=%v", architecture, probe, calls)
		}
	}
	prod.RunProbe = func(_ context.Context, _ string, args []string) (CommandResult, error) {
		if len(args) > 0 && args[0] == "compose" {
			return CommandResult{ExitCode: 1}, nil
		}
		return CommandResult{Stdout: "ready\n"}, nil
	}
	if probe := prod.probePackage(pkg, "linux-x64", nil); probe.State == engine.ProbeReady {
		t.Fatalf("docker without compose was ready: %#v", probe)
	}
}

func TestProductionRejectsInvalidRuntimePolicyBeforeHostWork(t *testing.T) {
	platformID := "linux-x64"
	base := validTestPackage(catalog.Package{
		ID: "jq", Strategy: catalog.StrategyDirectExecutable,
		Probe: catalog.Probe{Kind: catalog.ProbeCommandVersion, Executable: "jq"},
	}, platformID)
	for name, mutate := range map[string]func(*catalog.Package){
		"zero strategy":    func(pkg *catalog.Package) { pkg.Strategy = "" },
		"unknown strategy": func(pkg *catalog.Package) { pkg.Strategy = "magic" },
		"zero probe":       func(pkg *catalog.Package) { pkg.Probe.Kind = "" },
		"unknown probe":    func(pkg *catalog.Package) { pkg.Probe.Kind = "magic" },
		"zero backend": func(pkg *catalog.Package) {
			binding := pkg.PlatformBindings[platformID]
			binding.Backend = ""
			pkg.PlatformBindings[platformID] = binding
		},
		"unknown backend": func(pkg *catalog.Package) {
			binding := pkg.PlatformBindings[platformID]
			binding.Backend = "magic"
			pkg.PlatformBindings[platformID] = binding
		},
		"zero activation": func(pkg *catalog.Package) {
			binding := pkg.PlatformBindings[platformID]
			binding.EnvironmentActivation = ""
			pkg.PlatformBindings[platformID] = binding
		},
		"unknown activation": func(pkg *catalog.Package) {
			binding := pkg.PlatformBindings[platformID]
			binding.EnvironmentActivation = "magic"
			pkg.PlatformBindings[platformID] = binding
		},
	} {
		t.Run(name, func(t *testing.T) {
			pkg := base
			pkg.PlatformBindings = map[string]catalog.PlatformBinding{platformID: base.PlatformBindings[platformID]}
			mutate(&pkg)
			production := newTestProduction(&catalog.Catalog{}, testLayout(t))
			hostCalls := 0
			production.LookPath = func(string) (string, error) { hostCalls++; return "", nil }
			production.Run = func(string, []string, []string) (CommandResult, error) { hostCalls++; return CommandResult{}, nil }
			production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
				hostCalls++
				return CommandResult{}, nil
			}
			if result := production.probePackage(pkg, platformID, nil); result.State != engine.ProbeBlocked || result.Detail != "unsupported catalog runtime policy" {
				t.Fatalf("probe accepted invalid policy: %#v", result)
			}
			if result := production.installPackage(pkg, platformID, nil, nil); !result.Blocked || result.Detail != "unsupported catalog runtime policy" {
				t.Fatalf("install accepted invalid policy: %#v", result)
			}
			if err := production.PublishEnv(pkg, platformID, nil); err == nil || err.Error() != "unsupported catalog publication policy" {
				t.Fatalf("publication did not reject invalid policy: %v", err)
			}
			if hostCalls != 0 {
				t.Fatalf("invalid policy reached host work %d times", hostCalls)
			}
		})
	}
}

func TestDpkgPrerequisiteStatusUsesInstalledColumnAndRejectsErrorFlag(t *testing.T) {
	pkg := validTestPackage(catalog.Package{ID: "archive", Strategy: catalog.StrategyDirectArchive}, "linux-x64")
	binding := pkg.PlatformBindings["linux-x64"]
	binding.InstallIDs = []string{"dependency"}
	pkg.PlatformBindings["linux-x64"] = binding
	for status, missing := range map[string]bool{"ii ": false, "ii \n": false, "hi ": false, "iiR": true} {
		t.Run(strings.TrimSpace(status), func(t *testing.T) {
			production := newTestProduction(&catalog.Catalog{}, testLayout(t))
			production.LookPath = func(string) (string, error) { return "/fake/dpkg-query", nil }
			production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
				return CommandResult{Stdout: status}, nil
			}
			got, err := production.missingLinuxArchivePrerequisites(pkg, "linux-x64")
			if err != nil || (len(got) != 0) != missing {
				t.Fatalf("status %q missing=%v err=%v", status, got, err)
			}
		})
	}
}

type nativeProbeFailureRuntime struct {
	*Production
	installs int
}

func (r *nativeProbeFailureRuntime) Preflight([]catalog.Package, string, map[string]string) error {
	return nil
}

func (r *nativeProbeFailureRuntime) Install(pkg catalog.Package, _ string, _ *string, _ map[string]string) engine.InstallResult {
	r.installs++
	return engine.InstallResult{PackageID: pkg.ID, Installed: true}
}

func TestNativeCommandProbeErrorPreventsInstallation(t *testing.T) {
	repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	production := newTestProduction(repo, testLayout(t))
	production.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	production.RunProbe = func(_ context.Context, name string, _ []string) (CommandResult, error) {
		if filepath.Base(name) == "bash" {
			return CommandResult{Stdout: "GNU bash, version 5.3.0"}, nil
		}
		return CommandResult{}, context.DeadlineExceeded
	}
	runtime := &nativeProbeFailureRuntime{Production: production}
	executor := engine.Engine{Catalog: repo, Platform: "linux-x64", Runtime: runtime}
	result, err := executor.Execute(engine.Request{Action: "install", SelectionKind: engine.SelectionPackage, Selection: "git"})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.installs != 0 || result.Failures != 1 || result.Probed[0].State != engine.ProbeBlocked {
		t.Fatalf("native probe error authorized installation: installs=%d result=%#v", runtime.installs, result)
	}
}

func TestWingetUsesExactScopedPackageAndAgreementFlags(t *testing.T) {
	t.Parallel()
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	prod.LookPath = func(name string) (string, error) { return "C:/" + name + ".exe", nil }
	var invoked []string
	prod.Run = func(_ string, args []string, _ []string) (CommandResult, error) {
		invoked = append([]string(nil), args...)
		return CommandResult{}, nil
	}
	pkg := catalog.Package{ID: "git", Strategy: "package-manager", PlatformBindings: map[string]catalog.PlatformBinding{
		"windows-x64": {Backend: "winget", InstallIDs: []string{"Git.Git"}, InstallScope: "user"},
	}}
	pkg = validTestPackage(pkg, "windows-x64")
	version := "2.53.0"
	pkg.VersionArguments = map[string]string{"windows-x64": "observational-request"}
	if result := prod.installPackage(pkg, "windows-x64", &version, nil); !result.Installed {
		t.Fatalf("winget install failed: %#v", result)
	}
	joined := strings.Join(invoked, " ")
	for _, required := range []string{"--exact --id Git.Git", "--scope user", "--version 2.53.0", "--accept-package-agreements", "--accept-source-agreements"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("winget invocation lacks %q: %s", required, joined)
		}
	}
}

func TestResolveLayoutRejectsRelativeManagedRoots(t *testing.T) {
	t.Parallel()
	if _, err := ResolveLayout("linux-x64", PathFacts{Home: "relative"}); err == nil {
		t.Fatal("relative home was accepted")
	}
	if _, err := ResolveLayout("linux-x64", PathFacts{Home: t.TempDir(), XDGCacheHome: "relative"}); err == nil {
		t.Fatal("relative XDG cache root was accepted")
	}
}

func TestResolveLayoutUsesCurrentDefaultNamespaces(t *testing.T) {
	t.Setenv("KEROACK_DOWNLOAD_CACHE", "")
	home := t.TempDir()
	localAppData := filepath.Join(home, "local")
	for _, test := range []struct {
		platform string
		packages string
		state    string
		cache    string
	}{
		{
			platform: "linux-x64",
			packages: filepath.Join(home, ".local", "share", "keroack", "packages"),
			state:    filepath.Join(home, ".local", "state", "keroack", "infra"),
			cache:    filepath.Join(home, ".cache", "keroack", "infra"),
		},
		{
			platform: "macos-arm64",
			packages: filepath.Join(home, ".local", "share", "keroack", "packages"),
			state:    filepath.Join(home, "Library", "Application Support", "xyz.keroack.infra"),
			cache:    filepath.Join(home, "Library", "Caches", "xyz.keroack.infra", "infra"),
		},
		{
			platform: "windows-x64",
			packages: filepath.Join(localAppData, "Keroack", "Packages"),
			state:    filepath.Join(localAppData, "Keroack", "State"),
			cache:    filepath.Join(localAppData, "Keroack", "Cache", "infra"),
		},
	} {
		for _, arch := range []string{"x64", "arm64"} {
			platform := strings.Split(test.platform, "-")[0] + "-" + arch
			t.Run(platform, func(t *testing.T) {
				layout, err := ResolveLayout(platform, PathFacts{Home: home, LocalAppData: localAppData})
				if err != nil {
					t.Fatal(err)
				}
				if layout.Packages != test.packages || layout.State != test.state || layout.Cache != test.cache {
					t.Fatalf("layout roots: packages=%q state=%q cache=%q", layout.Packages, layout.State, layout.Cache)
				}
				data := filepath.Join(home, "custom-data")
				custom, err := ResolveLayout(platform, PathFacts{Home: home, LocalAppData: localAppData, XDGDataHome: data})
				want := filepath.Join(data, "keroack", "packages")
				if strings.HasPrefix(platform, "windows-") {
					want = test.packages
				}
				if err != nil || custom.Packages != want {
					t.Fatalf("XDG data selection: %q %v; want %q", custom.Packages, err, want)
				}
			})
		}
	}
}

func TestManagedRootIgnoresPATH(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	prod := newTestProduction(&catalog.Catalog{
		RootUnits: map[string]catalog.RootUnit{"jq": {ID: "jq"}},
		Artifacts: map[string]catalog.Artifact{"jq": {ID: "jq", Platform: hostPlatform(), SHA256: strings.Repeat("0", 64)}},
	}, layout)
	prod.LookPath = func(name string) (string, error) {
		t.Fatalf("managed root probe searched PATH for %s", name)
		return "", nil
	}
	pkg := catalog.Package{ID: "jq", Strategy: "direct-executable", Artifacts: []string{"jq"}, RootUnit: ptr("jq"), Pin: ptr("1.8.2"), Probe: catalog.Probe{Executable: "jq"}}
	pkg = validTestPackage(pkg, hostPlatform())
	prod.Catalog.Packages = map[string]catalog.Package{pkg.ID: pkg}
	probe := prod.probePackage(pkg, hostPlatform(), nil)
	if probe.State != engine.ProbeAbsent {
		t.Fatalf("PATH must not mark a managed root ready: %v", probe)
	}
}

func TestDirectInstallRejectsDigestMismatch(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tampered"))
	}))
	t.Cleanup(server.Close)
	layout := testLayout(t)
	cat := &catalog.Catalog{Artifacts: map[string]catalog.Artifact{
		"jq": {ID: "jq", Platform: hostPlatform(), URL: server.URL, SHA256: hex.EncodeToString(make([]byte, 32))},
	}}
	runtime := newTestProduction(cat, layout)
	runtime.HTTP = server.Client()
	pkg := catalog.Package{ID: "jq", Strategy: "direct-executable", Artifacts: []string{"jq"}}
	pkg = validTestPackage(pkg, hostPlatform())
	cat.Packages = map[string]catalog.Package{pkg.ID: pkg}
	result := runtime.installPackage(pkg, hostPlatform(), nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "download checksum mismatch") {
		t.Fatalf("expected block, got %#v", result)
	}
}

func TestLookPathReadyProbeWithoutRoot(t *testing.T) {
	t.Parallel()
	runtime := newTestProduction(&catalog.Catalog{}, testLayout(t))
	runtime.LookPath = func(name string) (string, error) {
		if name == "git" || name == "git.exe" {
			return filepath.Join("bin", name), nil
		}
		return "", os.ErrNotExist
	}
	pkg := catalog.Package{ID: "git", Strategy: "package-manager", Probe: catalog.Probe{Kind: catalog.ProbePackageManager, Executable: "git"}}
	pkg = validTestPackage(pkg, hostPlatform())
	probe := runtime.probePackage(pkg, hostPlatform(), nil)
	if probe.State != engine.ProbeReady {
		t.Fatalf("%v", probe)
	}
}

func serveBytes(t *testing.T, payload []byte) (catalog.Artifact, *httptest.Server) {
	t.Helper()
	sum := sha256Hex(payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	name := "jq"
	if hostIsWindows() {
		name = "jq.exe"
	}
	return catalog.Artifact{ID: "jq", Platform: hostPlatform(), URL: server.URL + "/" + name, SHA256: sum, InstalledExecutable: &name}, server
}

func goArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	name := "go/bin/go"
	if hostIsWindows() {
		name = "go/bin/go.exe"
	}
	payload := tarGzBytes(t, map[string][]byte{name: []byte("go-toolchain")})
	return payload, sha256Hex(payload)
}

func tarGzWithSymlink(t *testing.T, name, target string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	header := &tar.Header{Name: name, Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: target}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarGzBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		header := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipBytes(t *testing.T, files map[string][]byte, modes ...os.FileMode) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		header := &zip.FileHeader{Name: name}
		if len(modes) > 0 {
			header.SetMode(modes[0])
		}
		writer, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func testLayout(t *testing.T) Layout {
	t.Helper()
	dir := t.TempDir()
	osName := "linux"
	if hostIsWindows() {
		osName = "windows"
	}
	if runtime.GOOS == "darwin" {
		osName = "macos"
	}
	return Layout{
		Home:         dir,
		Packages:     filepath.Join(dir, "packages"),
		State:        filepath.Join(dir, "state"),
		Cache:        filepath.Join(dir, "cache"),
		XDGDataHome:  filepath.Join(dir, "share"),
		AppData:      filepath.Join(dir, "appdata"),
		LocalAppData: filepath.Join(dir, "local"),
		Profiles:     []ShellProfile{{Path: filepath.Join(dir, "profile.sh"), Shell: ShellPOSIX}},

		PlatformOS: osName,
	}
}

func newTestProduction(cat *catalog.Catalog, layout Layout) *Production {
	production := NewProduction(cat, layout, PublisherUser)
	production.Publisher.userEnvironment = newFakeUserEnvironment(nil)
	// The suite runs on hosts and in local act job containers alike.
	production.InContainer = func() bool { return false }
	return production
}

func validTestPackage(pkg catalog.Package, platformID string) catalog.Package {
	if !slices.Contains(pkg.Platforms, platformID) {
		pkg.Platforms = append(pkg.Platforms, platformID)
	}
	if pkg.PlatformBindings == nil {
		pkg.PlatformBindings = map[string]catalog.PlatformBinding{}
	}
	binding := pkg.PlatformBindings[platformID]
	if pkg.Probe.Kind == "" {
		switch pkg.Strategy {
		case catalog.StrategyDirectArchive:
			pkg.Probe.Kind = catalog.ProbeFileIdentity
		case catalog.StrategyDirectExecutable, catalog.StrategyManagedRuntime, catalog.StrategyNativeManager:
			pkg.Probe.Kind = catalog.ProbeCommandVersion
		case catalog.StrategyPackageManager:
			pkg.Probe.Kind = catalog.ProbePackageManager
		case catalog.StrategyVendorApplication:
			pkg.Probe.Kind = catalog.ProbeDockerReadiness
		case catalog.StrategyComponentSet:
			pkg.Probe.Kind = catalog.ProbeAndroidSDK
		}
	}
	if binding.Backend == "" {
		switch pkg.Strategy {
		case catalog.StrategyDirectArchive, catalog.StrategyDirectExecutable:
			binding.Backend = catalog.BackendManagedDirect
		case catalog.StrategyManagedRuntime:
			binding.Backend = catalog.BackendManagedRuntime
		case catalog.StrategyNativeManager:
			binding.Backend = catalog.BackendNativeManager
		case catalog.StrategyComponentSet:
			binding.Backend = catalog.BackendManagedComponent
		case catalog.StrategyVendorApplication:
			if strings.HasPrefix(platformID, "linux-") {
				binding.Backend = catalog.BackendAPT
			} else {
				binding.Backend = catalog.BackendDockerDesktop
			}
		case catalog.StrategyPackageManager:
			switch {
			case strings.HasPrefix(platformID, "linux-"):
				binding.Backend = catalog.BackendAPT
			case strings.HasPrefix(platformID, "macos-"):
				binding.Backend = catalog.BackendHomebrewFormula
			default:
				binding.Backend = catalog.BackendWinget
			}
		}
	}
	if binding.EnvironmentActivation == "" {
		binding.EnvironmentActivation = catalog.ActivationNone
	}
	pkg.PlatformBindings[platformID] = binding
	return pkg
}

func TestHeavyRustupInstallsFromVerifiedMirror(t *testing.T) {
	const platform = "linux-x64"
	const target = "x86_64-unknown-linux-gnu"
	repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	base := repo.Packages["rust"]
	version := *base.Pin
	manifestName := "dist/channel-rust-" + version + ".toml"
	const compiler = "dist/2026-11-12/rustc.tar.xz"
	const compilerZstd = "dist/2026-11-12/rustc.tar.zst"
	const compilerGzip = "dist/rustc.tar.gz"
	const formatter = "dist/2026-11-12/rustfmt.tar.xz"
	const linter = "dist/2026-11-12/clippy.tar.xz"
	archives := map[string]string{compiler: "compiler bytes", formatter: "formatter bytes", linter: "linter bytes"}
	alternates := map[string]string{compilerZstd: "zstd compiler bytes", compilerGzip: "gzip compiler bytes"}
	pinned := fmt.Sprintf(`manifest-version = "2"
[profiles]
minimal = ["rustc", "rust-mingw"]
[renames]
clippy = { to = "clippy-preview" }
[pkg.rust.target.%s]
available = true
components = [{ pkg = "rustc", target = "%s" }]
extensions = [{ pkg = "clippy-preview", target = "%s" }, { pkg = "rustfmt", target = "*" }]
[pkg.rustc.target.%s]
available = true
url = "https://static.rust-lang.org/dist/rustc.tar.gz"
xz_url = "https://static.rust-lang.org/%s"
xz_hash = "%s"
[pkg.clippy-preview.target.%s]
available = true
xz_url = "https://static.rust-lang.org/%s"
xz_hash = "%s"
[pkg.rustfmt.target."*"]
available = true
xz_url = "https://static.rust-lang.org/%s"
xz_hash = "%s"
`, target, target, target, target, compiler, sha256Hex([]byte(archives[compiler])),
		target, linter, sha256Hex([]byte(archives[linter])), formatter, sha256Hex([]byte(archives[formatter])))
	xzURL := "xz_url = \"https://static.rust-lang.org/" + compiler + "\"\n"
	xzHash := "xz_hash = \"" + sha256Hex([]byte(archives[compiler])) + "\"\n"
	zstdURL := "zst_url = \"https://static.rust-lang.org/" + compilerZstd + "\"\n"
	zstdHash := "zst_hash = \"" + sha256Hex([]byte(alternates[compilerZstd])) + "\"\n"
	gzipHash := "hash = \"" + sha256Hex([]byte(alternates[compilerGzip])) + "\"\n"
	withGzip := strings.Replace(pinned, xzURL, gzipHash+xzURL, 1)
	gzipOnly := strings.Replace(withGzip, xzURL+xzHash, "", 1)
	installer := "stand-in rustup-init"
	artifact := repo.Artifacts[base.PlatformBindings[platform].NativeBootstrap.ArtifactID]
	artifact.SHA256 = sha256Hex([]byte(installer))
	repo.Artifacts[artifact.ID] = artifact
	initURL, err := url.Parse(artifact.URL)
	if err != nil {
		t.Fatal(err)
	}

	cargoFiles := map[string]string{"bin/rustup": "stand-in binary", "env": "stand-in environment"}
	const settingsName, settingsBody = "settings.toml", "version = \"12\"\n"
	for _, test := range []struct {
		name, manifest, compiler, refusal string
		interruptedRoots                  []string
		cleanCargo, writeRustup           bool
		selectedArchive                   string
		seedUnit, seedPath                string
		exitCode                          int
	}{
		{name: "selected archives", manifest: pinned, compiler: archives[compiler]},
		{name: "wrong manifest", manifest: pinned, compiler: archives[compiler], refusal: "checksum mismatch"},
		{name: "wrong archive", manifest: pinned, compiler: "other bytes", refusal: "checksum mismatch"},
		{name: "unavailable component", manifest: strings.Replace(pinned, "available = true\nurl", "available = false\nurl", 1), compiler: archives[compiler], refusal: "unavailable"},
		{name: "missing archive", manifest: strings.Replace(pinned, xzURL, "", 1), compiler: archives[compiler], refusal: "archive"},
		{name: "zstd before xz", manifest: strings.Replace(pinned, xzURL, zstdURL+zstdHash+xzURL, 1), selectedArchive: compilerZstd},
		{name: "xz before gzip", manifest: withGzip, compiler: archives[compiler]},
		{name: "gzip only", manifest: gzipOnly, selectedArchive: compilerGzip},
		{name: "preferred pair missing hash", manifest: strings.Replace(gzipOnly, gzipHash, zstdURL+gzipHash, 1), selectedArchive: compilerGzip},
		{name: "preferred pair missing URL", manifest: strings.Replace(gzipOnly, gzipHash, xzHash+gzipHash, 1), selectedArchive: compilerGzip},
		{name: "wrong zstd archive", manifest: strings.Replace(pinned, xzURL, zstdURL+zstdHash+xzURL, 1), selectedArchive: compilerZstd, compiler: "other bytes", refusal: "checksum mismatch"},
		{name: "alternate origin", manifest: strings.Replace(pinned, "url = \"https://static.rust-lang.org/dist/rustc.tar.gz\"", "zst_url = \"https://example.invalid/dist/rustc.tar.zst\"\nzst_hash = \""+strings.Repeat("a", 64)+"\"", 1), compiler: archives[compiler], refusal: "outside the distribution"},
		{name: "installer failure", manifest: pinned, compiler: archives[compiler], exitCode: 1, refusal: "rustup-init exited 1"},
		{name: "interrupted install", manifest: pinned, compiler: archives[compiler], interruptedRoots: []string{"rustup"}},
		{name: "interrupted same-version repair", manifest: pinned, compiler: archives[compiler], interruptedRoots: []string{"cargo", "rustup"}},
		{name: "interrupted with clean Cargo stage", manifest: pinned, compiler: archives[compiler], interruptedRoots: []string{"cargo", "rustup"}, cleanCargo: true, writeRustup: true},
		{name: "interrupted after writing both homes", manifest: pinned, compiler: archives[compiler], interruptedRoots: []string{"cargo", "rustup"}, writeRustup: true},
		{name: "existing toolchain", manifest: pinned, compiler: archives[compiler], seedUnit: "rustup",
			seedPath: "toolchains/" + version + "-" + target + "/bin/rustc", refusal: "rustup can keep an existing toolchain"},
		{name: "existing Cargo data", manifest: pinned, compiler: archives[compiler], seedUnit: "cargo",
			seedPath: "config.toml", refusal: "rustup can keep an existing toolchain"},
		{name: "foreign stage marker", manifest: pinned, compiler: archives[compiler], seedUnit: "rustup",
			seedPath: replacementMarker, refusal: "rustup can keep an existing toolchain"},
	} {
		t.Run(test.name, func(t *testing.T) {
			digest := sha256Hex([]byte(test.manifest))
			served := maps.Clone(archives)
			maps.Copy(served, alternates)
			wantArchives := maps.Clone(archives)
			if test.selectedArchive != "" {
				delete(wantArchives, compiler)
				wantArchives[test.selectedArchive] = alternates[test.selectedArchive]
				if test.compiler != "" {
					served[test.selectedArchive] = test.compiler
				}
			} else {
				served[compiler] = test.compiler
			}
			served[manifestName] = test.manifest
			served[strings.TrimPrefix(initURL.Path, "/")] = installer
			if test.name == "wrong manifest" {
				served[manifestName] += "\n"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, ok := served[strings.TrimPrefix(r.URL.Path, "/")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(server.Close)
			p := newTestProduction(repo, testLayout(t))
			p.Layout.Packages = filepath.Join(p.Layout.Packages, "path with spaces")
			const childLayout = "KEROACK_TEST_INTERRUPTED_RUST_LAYOUT"
			if value := os.Getenv(childLayout); value != "" {
				if err := json.Unmarshal([]byte(value), &p.Layout); err != nil {
					t.Fatal(err)
				}
			}
			p.HTTP = &http.Client{Transport: challengeTransport(func(r *http.Request) (*http.Response, error) {
				local := r.Clone(r.Context())
				local.URL.Scheme, local.URL.Host = "http", server.Listener.Addr().String()
				return server.Client().Transport.RoundTrip(local)
			})}
			pkg := base
			pkg.Probe.Expected = slices.Clone(base.Probe.Expected)
			for i, expected := range pkg.Probe.Expected {
				if expected.Name == "channel-manifest-sha256" {
					pkg.Probe.Expected[i].Value = digest
				}
			}
			ran := false
			p.Run = func(name string, args, env []string) (CommandResult, error) {
				ran = true
				if want := []string{"-y", "--no-modify-path", "--default-toolchain", version, "--profile", "minimal", "--component", "clippy,rustfmt"}; !slices.Equal(args, want) {
					t.Errorf("rustup-init arguments = %q, want %q", args, want)
				}
				vars := map[string]string{}
				for _, entry := range env {
					key, value, _ := strings.Cut(entry, "=")
					vars[key] = value
				}
				origin := vars["RUSTUP_DIST_SERVER"]
				location, err := url.Parse(origin)
				if err != nil || location.Scheme != "file" || location.Path == "" {
					t.Errorf("RUSTUP_DIST_SERVER = %q, want a local file URL", origin)
					return CommandResult{}, fmt.Errorf("stand-in cannot read %q", origin)
				}
				if vars["RUSTUP_DIST_ROOT"] != origin+"/dist" || vars["RUSTUP_UPDATE_ROOT"] != origin+"/rustup" {
					t.Errorf("rustup origins = %q, want file URLs under %s", env, origin)
				}
				mirror := filepath.FromSlash(location.Path)
				if hostIsWindows() {
					mirror = filepath.FromSlash(strings.TrimPrefix(location.Path, "/"))
				}
				info, err := os.Stat(mirror)
				if err != nil || filepath.Dir(mirror) != vars["RUSTUP_HOME"] || (!hostIsWindows() && info.Mode().Perm() != 0o700) {
					t.Errorf("mirror %q is outside the Rustup home or has unsafe permissions: %v", mirror, err)
				}
				read := map[string]string{}
				err = fs.WalkDir(os.DirFS(mirror), ".", func(path string, entry fs.DirEntry, walkErr error) error {
					if walkErr != nil || entry.IsDir() {
						return walkErr
					}
					body, err := os.ReadFile(filepath.Join(mirror, filepath.FromSlash(path)))
					read[path] = string(body)
					return err
				})
				want := maps.Clone(wantArchives)
				want[manifestName] = test.manifest
				want[manifestName+".sha256"] = digest + "  " + filepath.Base(manifestName) + "\n"
				if err != nil || !maps.Equal(read, want) {
					t.Errorf("mirror files or bytes differ: got %v, want %v: %v",
						slices.Sorted(maps.Keys(read)), slices.Sorted(maps.Keys(want)), err)
				}
				if payload, err := os.ReadFile(name); err != nil || string(payload) != installer {
					t.Errorf("installer payload = %q, %v", payload, err)
				}
				if len(test.interruptedRoots) != 0 && !t.Failed() {
					cargoHome := vars["CARGO_HOME"]
					if filepath.Dir(cargoHome) != filepath.Join(p.Layout.Packages, "cargo") {
						t.Fatalf("stand-in Cargo home is outside the test layout: %q", cargoHome)
					}
					if !test.cleanCargo {
						for name, body := range cargoFiles {
							challengeWrite(t, filepath.Join(cargoHome, filepath.FromSlash(name)), body)
						}
					}
					if test.writeRustup {
						challengeWrite(t, filepath.Join(filepath.Dir(mirror), settingsName), settingsBody)
					}
					fmt.Println(mirror)
					select {}
				}
				return CommandResult{ExitCode: test.exitCode}, nil
			}
			if len(test.interruptedRoots) != 0 {
				if os.Getenv(childLayout) != "" {
					t.Fatalf("install returned before interruption: %#v", p.Install(pkg, platform, nil, nil))
				}
				activeRoots := make(map[string]string, len(test.interruptedRoots))
				for _, unit := range test.interruptedRoots {
					active, err := p.Layout.defaultRoot(repo, unit, platform)
					if err != nil {
						t.Fatal(err)
					}
					activeRoots[unit] = active
					challengeWrite(t, filepath.Join(active, "active-file"), "active")
					files, err := ownershipSnapshot(active)
					if err != nil {
						t.Fatal(err)
					}
					owner := managedOwner{Schema: 2, Package: "rust", Unit: unit, Platform: platform,
						Version: version, Identity: desiredManagedIdentity(p, pkg, platform), Transaction: "previous", Files: files}
					body, err := json.Marshal(owner)
					if err != nil {
						t.Fatal(err)
					}
					if err := writeReceipt(filepath.Join(active, managedOwnerFile), string(body)+"\n"); err != nil {
						t.Fatal(err)
					}
				}
				layout, err := json.Marshal(p.Layout)
				if err != nil {
					t.Fatal(err)
				}
				executable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, executable, "-test.run=^"+strings.Replace(t.Name(), "/", "$/^", 1)+"$")
				cmd.Env = append(os.Environ(), childLayout+"="+string(layout))
				cmd.Stderr = os.Stderr
				started, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				line, readErr := bufio.NewReader(started).ReadString('\n')
				killErr := cmd.Process.Kill()
				waitErr := cmd.Wait()
				if readErr != nil || killErr != nil || waitErr == nil {
					t.Fatalf("could not interrupt rustup: %q, read=%v kill=%v wait=%v", line, readErr, killErr, waitErr)
				}
				mirror := strings.TrimSpace(line)
				if _, err := os.Stat(filepath.Join(mirror, filepath.FromSlash(manifestName))); err != nil {
					t.Fatalf("killed install left no mirror: %v", err)
				}
				foreign := filepath.Join(p.Layout.Packages, "rustup", "unowned", ".keroack-rust-dist", "sentinel")
				challengeWrite(t, foreign, "preserve")
				rustupStage := filepath.Dir(mirror)
				var cargoStage string
				if cargo, ok := activeRoots["cargo"]; ok {
					cargoStage = cargo + strings.TrimPrefix(rustupStage, activeRoots["rustup"])
				}
				if test.cleanCargo {
					if _, err := os.Stat(filepath.Join(cargoStage, replacementMarker)); err != nil {
						t.Fatalf("interrupted install left no clean Cargo stage: %v", err)
					}
				}
				if !test.writeRustup {
					marker := filepath.Join(rustupStage, replacementMarker)
					original, err := os.ReadFile(marker)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(marker, []byte("foreign\n"), 0o644); err != nil {
						t.Fatal(err)
					}
					if release, err := p.BeginInstall(engine.Request{}); err == nil {
						_ = release()
						t.Fatal("recovery accepted a foreign stage marker")
					}
					if _, err := os.Stat(mirror); err != nil {
						t.Fatalf("recovery removed a foreign mirror: %v", err)
					}
					if err := os.WriteFile(marker, original, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				release, err := p.BeginInstall(engine.Request{})
				if release != nil {
					err = errors.Join(err, release())
				}
				if cargoStage != "" {
					if test.cleanCargo {
						if _, err := os.Lstat(cargoStage); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("recovery left the clean Cargo stage: %v", err)
						}
					} else {
						if !errors.Is(err, errUnrecognizedCleanup) || !strings.Contains(err.Error(), cargoStage) {
							t.Errorf("recovery of the unsealed Cargo stage returned %v", err)
						}
						for name, want := range cargoFiles {
							if body, err := os.ReadFile(filepath.Join(cargoStage, filepath.FromSlash(name))); err != nil || string(body) != want {
								t.Errorf("recovery changed staged Cargo file %s: %q, %v", name, body, err)
							}
						}
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if test.writeRustup {
					if !errors.Is(err, errUnrecognizedCleanup) || !strings.Contains(err.Error(), rustupStage) {
						t.Errorf("recovery of the unsealed Rustup stage returned %v", err)
					}
					if body, err := os.ReadFile(filepath.Join(rustupStage, settingsName)); err != nil || string(body) != settingsBody {
						t.Errorf("recovery changed staged Rustup settings: %q, %v", body, err)
					}
					var saved managedReplacement
					if err := readManagedJSON(p.replacementPath("rust", platform), &saved, maxPublicationJournalBytes); err != nil || saved.Phase != "rolled-back" {
						t.Errorf("recovery journal phase = %q, want rolled-back: %v", saved.Phase, err)
					}
				}
				if _, err := os.Lstat(mirror); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("next install left the interrupted mirror: %v", err)
				}
				if body, err := os.ReadFile(foreign); err != nil || string(body) != "preserve" {
					t.Errorf("recovery changed an unrelated directory: %q, %v", body, err)
				}
				for unit, active := range activeRoots {
					if body, err := os.ReadFile(filepath.Join(active, "active-file")); err != nil || string(body) != "active" {
						t.Errorf("recovery changed the active %s root: %q, %v", unit, body, err)
					}
				}
				return
			}
			if test.seedUnit != "" {
				home, err := p.Layout.defaultRoot(repo, test.seedUnit, platform)
				if err != nil {
					t.Fatal(err)
				}
				challengeWrite(t, filepath.Join(home, filepath.FromSlash(test.seedPath)), "preserve")
			}
			installErr := p.installRustup(pkg, platform, nil)
			if test.refusal == "" {
				if installErr != nil {
					t.Errorf("install failed: %v", installErr)
				}
			} else if installErr == nil || !strings.Contains(installErr.Error(), test.refusal) {
				t.Errorf("install error = %v, want %q", installErr, test.refusal)
			}
			if want := test.refusal == "" || test.exitCode != 0; ran != want {
				t.Errorf("installer ran = %t, want %t", ran, want)
			}
			root, err := p.Layout.packageRoot(repo, pkg, platform, nil)
			if err != nil {
				t.Fatal(err)
			}
			receipt := p.packageReceiptPath(root, pkg.ID)
			if _, err := os.Stat(receipt); test.refusal == "" {
				if err != nil || !p.packageReceiptReady(pkg, platform, root) {
					t.Errorf("receipt does not match the installed policy: %v", err)
				}
				for i, expected := range pkg.Probe.Expected {
					if expected.Name == "channel-manifest-sha256" {
						pkg.Probe.Expected[i].Value = strings.Repeat("b", 64)
					}
				}
				if p.packageReceiptReady(pkg, platform, root) {
					t.Error("receipt accepted another manifest digest")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("failed install left a receipt: %v", err)
			}
			entries, err := os.ReadDir(p.Layout.Cache)
			if test.seedUnit == "" && (err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(initURL.Path)) {
				t.Errorf("cache after install = %v, want only the installer: %v", entries, err)
			}
			rustupHome, err := p.Layout.defaultRoot(repo, "rustup", platform)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(rustupHome, ".keroack-rust-dist")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("mirror remained after install: %v", err)
			}
		})
	}
}

func TestRustMirrorFileURL(t *testing.T) {
	// RFC 8089 E.2 and E.3 cover drive letters and UNC shares. RFC 3986 2.1
	// covers percent-encoding. Rustup 1.29.2 reads these paths via Url::to_file_path.
	for _, test := range []struct {
		name, path, want string
		windows          bool
	}{
		{"drive letter", `C:\Rust\mirror`, "file:///C:/Rust/mirror", true},
		{"network share", `\\server\share\Rust\mirror`, "file://server/share/Rust/mirror", true},
		{"space", "/opt/Rust tools/mirror", "file:///opt/Rust%20tools/mirror", false},
		{"percent", "/opt/Rust%20tools/mirror", "file:///opt/Rust%2520tools/mirror", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rustMirrorFileURL(test.path, test.windows); got != test.want {
				t.Errorf("file URL for %q = %q, want %q", test.path, got, test.want)
			}
		})
	}
}

func TestRustupRunsPlatformInstallerName(t *testing.T) {
	for _, test := range []struct{ platform, target, name string }{
		{"linux-x64", "x86_64-unknown-linux-gnu", "rustup-init"},
		{"windows-x64", "x86_64-pc-windows-msvc", "rustup-init.exe"},
	} {
		t.Run(test.platform, func(t *testing.T) {
			repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
			if err != nil {
				t.Fatal(err)
			}
			pkg := repo.Packages["rust"]
			binding := pkg.PlatformBindings[test.platform]
			bootstrap := *binding.NativeBootstrap
			bootstrap.Components = nil
			binding.NativeBootstrap = &bootstrap
			pkg.PlatformBindings[test.platform] = binding
			const installer = "stand-in rustup-init"
			artifact := repo.Artifacts[bootstrap.ArtifactID]
			artifact.SHA256 = sha256Hex([]byte(installer))
			repo.Artifacts[artifact.ID] = artifact
			manifest := fmt.Sprintf("[profiles]\nminimal = []\n[pkg.rust.target.%s]\navailable = true\n", test.target)
			for i, expected := range pkg.Probe.Expected {
				if expected.Name == "channel-manifest-sha256" {
					pkg.Probe.Expected[i].Value = sha256Hex([]byte(manifest))
				}
			}
			served := map[string]string{artifact.URL: installer,
				"https://static.rust-lang.org/dist/channel-rust-" + *pkg.Pin + ".toml": manifest}
			p := newTestProduction(repo, testLayout(t))
			p.HTTP = &http.Client{Transport: challengeTransport(func(request *http.Request) (*http.Response, error) {
				body, ok := served[request.URL.String()]
				if !ok {
					return nil, fmt.Errorf("unexpected download %s", request.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			stop := errors.New("stand-in reached")
			ran := ""
			p.Run = func(name string, _, _ []string) (CommandResult, error) {
				ran = filepath.Base(name)
				return CommandResult{}, stop
			}
			if err := p.installRustup(pkg, test.platform, nil); !errors.Is(err, stop) || ran != test.name {
				t.Errorf("installer = %q, want %q, install result = %v", ran, test.name, err)
			}
		})
	}
}

// rustup installs the profile and components a platform's bootstrap declares; a platform that
// declares none installs nothing.
func TestRustupRefusesAPlatformWithoutItsBootstrap(t *testing.T) {
	t.Parallel()
	repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	pkg := repo.Packages["rust"]
	pkg.PlatformBindings = maps.Clone(pkg.PlatformBindings)
	binding := pkg.PlatformBindings["linux-x64"]
	binding.NativeBootstrap = nil
	pkg.PlatformBindings["linux-x64"] = binding
	p := newTestProduction(repo, testLayout(t))
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("rustup-init ran without a bootstrap")
		return CommandResult{}, nil
	}
	if err := p.installRustup(pkg, "linux-x64", nil); err == nil || !strings.Contains(err.Error(), "declares no rustup bootstrap") {
		t.Fatalf("err = %v", err)
	}
}

func TestAndroidProbeExecutableWindowsSeparatorBatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	androidBat := filepath.Join(root, "cmdline-tools", "latest", "bin", "sdkmanager.bat")
	if err := os.MkdirAll(filepath.Dir(androidBat), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(androidBat, []byte("@echo off\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	pkg := catalog.Package{
		ID:    "android",
		Probe: catalog.Probe{Executable: "cmdline-tools/latest/bin/sdkmanager"},
	}
	if !prod.rootHasProbeExecutable(pkg, "windows-x64", root) {
		t.Fatalf("expected rootHasProbeExecutable to recognize sdkmanager.bat on windows-x64")
	}
}

func TestFlutterNativeProbe(t *testing.T) {
	t.Parallel()
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	pkg := catalog.Package{
		ID:       "flutter-native",
		Strategy: "package-manager",
		Probe: catalog.Probe{
			Kind:       "native-prerequisites",
			Executable: "native-toolchain",
		},
	}
	pkg = validTestPackage(pkg, "linux-x64")
	// With no tools available, probe should be absent
	prod.LookPath = func(file string) (string, error) {
		return "", errors.New("not found")
	}
	prod.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
		return CommandResult{}, nil
	}
	probe := prod.probePackage(pkg, "linux-x64", nil)
	if probe.State != engine.ProbeAbsent {
		t.Fatalf("expected ProbeAbsent when tools missing, got %s", probe.State)
	}

	// With all linux native tools available, probe should be ready
	prod.LookPath = func(file string) (string, error) {
		switch file {
		case "clang", "cmake", "ninja", "pkg-config":
			return "/usr/bin/" + file, nil
		default:
			return "", errors.New("not found")
		}
	}
	probe = prod.probePackage(pkg, "linux-x64", nil)
	if probe.State != engine.ProbeReady {
		t.Fatalf("expected ProbeReady when linux native tools present, got %s", probe.State)
	}
}

func TestAndroidInstallPlacesCmdlineToolsInLatest(t *testing.T) {
	t.Parallel()
	for _, changedBase := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed-base-%t", changedBase), func(t *testing.T) {
			testAndroidInstallRetry(t, changedBase)
		})
	}
}

func testAndroidInstallRetry(t *testing.T, changedBase bool) {
	t.Helper()
	platformID := hostPlatform()
	manager, adb := "sdkmanager", "adb"
	if hostIsWindows() {
		manager, adb = "sdkmanager.bat", "adb.exe"
	}
	fixture, pkg, roots, previousRoot, _ := androidSDKFixture(t, platformID)
	root := filepath.Join(filepath.Dir(previousRoot), "fresh sdk")
	roots["android"] = root
	archives := map[string][]byte{}
	for id, files := range map[string]map[string]string{
		"android-command-line-tools-" + platformID: {
			"cmdline-tools/bin/" + manager:    "launcher",
			"cmdline-tools/source.properties": "Pkg.Revision = 22.0\n",
		},
		"android-platform-tools-" + platformID: {
			"platform-tools/" + adb:            "adb",
			"platform-tools/source.properties": "Pkg.Revision = 37.0.0\n",
		},
	} {
		var buffer bytes.Buffer
		archive := zip.NewWriter(&buffer)
		for name, contents := range files {
			header := &zip.FileHeader{Name: name, Method: zip.Deflate}
			header.SetMode(0o755)
			entry, err := archive.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(entry, contents); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		archives[id] = buffer.Bytes()
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contents, ok := archives[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(contents)
	}))
	defer server.Close()
	for id, artifact := range fixture.Catalog.Artifacts {
		artifact.URL = server.URL + "/" + id
		artifact.SHA256 = sha256Hex(archives[id])
		artifact.Archive = ptr("zip")
		artifact.ArchiveRootMode = ptr("implicit")
		fixture.Catalog.Artifacts[id] = artifact
	}
	production := newTestProduction(fixture.Catalog, testLayout(t))
	production.HTTP = server.Client()
	calls := 0
	failCLI := true
	production.Run = func(_ string, args []string, _ []string) (CommandResult, error) {
		calls++
		if _, err := os.Stat(filepath.Join(root, "cmdline-tools", "latest", "bin", manager)); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "cmdline-tools", "latest", "cmdline-tools")); !os.IsNotExist(err) {
			t.Fatalf("nested command-line tools: %v", err)
		}
		if _, err := os.Stat(production.packageReceiptPath(root, pkg.ID)); !os.IsNotExist(err) {
			t.Fatalf("receipt published before SDK completion: %v", err)
		}
		if failCLI {
			writeAndroidFile(t, filepath.Join(root, "platform-tools", "package.xml"), "<repository/>", 0o644)
			writeAndroidFile(t, filepath.Join(root, "platform-tools", "user-notes"), "keep user data", 0o600)
			return CommandResult{ExitCode: 7, Stderr: "network unreachable"}, nil
		}
		if !slices.Contains(args, "install") {
			t.Fatalf("missing component install: %v", args)
		}
		writeInstalledAndroidComponents(t, root, platformID)
		return CommandResult{}, nil
	}
	failed := production.installPackage(pkg, platformID, nil, roots)
	if !failed.Blocked || failed.Installed || calls != 1 {
		t.Fatalf("a failed Android CLI run did not stop SDK publication: %#v, calls=%d", failed, calls)
	}
	if probe := production.probePackage(pkg, platformID, roots); probe.State == engine.ProbeReady {
		t.Fatal("incomplete SDK reported ready")
	}
	failCLI, calls = false, 0
	if changedBase {
		writeAndroidFile(t, filepath.Join(root, "platform-tools", adb), "user changed adb", 0o755)
	}
	result := production.installPackage(pkg, platformID, nil, roots)
	if changedBase {
		if !result.Blocked || result.Installed || calls != 0 {
			t.Fatalf("changed archive base was accepted: %#v, Android CLI calls=%d", result, calls)
		}
		for name, expected := range map[string]string{adb: "user changed adb", "package.xml": "<repository/>", "user-notes": "keep user data"} {
			if body, err := os.ReadFile(filepath.Join(root, "platform-tools", name)); err != nil || string(body) != expected {
				t.Fatalf("rejected retry changed %s: %q %v", name, body, err)
			}
		}
		if probe := production.probePackage(pkg, platformID, roots); probe.State == engine.ProbeReady {
			t.Fatal("rejected SDK retry reported ready")
		}
		return
	}
	if result.Blocked || !result.Installed {
		t.Fatalf("install failed: %s", result.Detail)
	}
	if calls != 1 {
		t.Fatalf("Android CLI calls = %d, want 1", calls)
	}
	for name, expected := range map[string]string{"package.xml": "<repository/>", "user-notes": "keep user data"} {
		if body, err := os.ReadFile(filepath.Join(root, "platform-tools", name)); err != nil || string(body) != expected {
			t.Fatalf("retry changed %s: %q %v", name, body, err)
		}
	}
	probe := production.probePackage(pkg, platformID, roots)
	if probe.State != engine.ProbeReady {
		t.Fatalf("installed SDK state=%s detail=%s", probe.State, probe.Detail)
	}
}

func TestExtractTarWithPaxGlobalHeader(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	paxHdr := &tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		PAXRecords: map[string]string{"comment": "git-commit-hash"},
	}
	if err := tw.WriteHeader(paxHdr); err != nil {
		t.Fatal(err)
	}

	fileHdr := &tar.Header{
		Name:     "archive-root/payload.sh",
		Mode:     0o755,
		Size:     int64(len("#!/bin/sh\n")),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(fileHdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("#!/bin/sh\n")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	tarPath := filepath.Join(t.TempDir(), "payload.tar.gz")
	if err := os.WriteFile(tarPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "extracted")
	if err := extractArchive(tarPath, "tar-gz", dest, "archive-root", "implicit", nil, true, false); err != nil {
		t.Fatalf("expected successful extraction ignoring PAX header, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "payload.sh")); err != nil {
		t.Fatalf("expected payload.sh to be extracted, got: %v", err)
	}
}

func hostPlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "windows-x64"
	case "darwin":
		return "macos-arm64"
	default:
		return "linux-x64"
	}
}

func hostIsWindows() bool { return runtime.GOOS == "windows" }

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := filepath.Dir(file)
	for i := 0; i < 8; i++ {
		if _, err := os.Lstat(filepath.Join(dir, "provision", "catalog.json")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("repository root not found")
	return ""
}

func direnvPackage() catalog.Package {
	return catalog.Package{
		ID:        "direnv",
		Platforms: []string{"linux-x64", "windows-x64"},
		Strategy:  catalog.StrategyDirectExecutable,
		Pin:       ptr("2.37.1"),
		RootUnit:  ptr("direnv"),
		Probe:     catalog.Probe{Kind: catalog.ProbeCommandVersion, Executable: "direnv"},
		PlatformBindings: map[string]catalog.PlatformBinding{
			"windows-x64": {Backend: catalog.BackendManagedDirect, EnvironmentActivation: catalog.ActivationDirenvShellHooks},
			"linux-x64":   {Backend: catalog.BackendManagedDirect, EnvironmentActivation: catalog.ActivationDirenvShellHooks},
		},
	}
}

func direnvCatalog(_ string) *catalog.Catalog {
	return &catalog.Catalog{Packages: map[string]catalog.Package{"direnv": direnvPackage()}, RootUnits: map[string]catalog.RootUnit{
		"direnv": {ID: "direnv", Override: true, Exception: "none"},
	}}
}

func TestDirenvWindowsActivationServesBashAndPowerShell(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	layout.PlatformOS = "windows"
	cat := direnvCatalog("windows-x64")
	prod := newTestProduction(cat, layout)
	pkg := direnvPackage()
	root, err := prod.Layout.packageRoot(cat, pkg, "windows-x64", nil)
	if err != nil {
		t.Fatal(err)
	}

	_, paths, hook, err := prod.environmentFor(pkg, "windows-x64", nil, root)
	if err != nil {
		t.Fatal(err)
	}

	if len(paths) != 1 || paths[0] != root {
		t.Fatalf("paths %v", paths)
	}
	if !strings.Contains(hook.Bash, "cygpath -p -u") || !strings.Contains(hook.Bash, "hook bash") {
		t.Fatalf("Git Bash hook must repair the Windows PATH: %s", hook.Bash)
	}
	// `direnv hook pwsh` throws below 7.2 and never fires for a session that
	// starts inside a project, so the prompt must be chained instead.
	if strings.Contains(hook.PowerShell, "hook pwsh") {
		t.Fatalf("PowerShell hook must not use direnv's own hook: %s", hook.PowerShell)
	}
	if !strings.Contains(hook.PowerShell, "function global:prompt") {
		t.Fatalf("PowerShell hook must chain the prompt: %s", hook.PowerShell)
	}
	// The environment is case-insensitive and direnv emits "remove Path" and
	// "add PATH" in random order, so removals must be applied first or the
	// removal deletes the PATH just assigned.
	removal := strings.Index(hook.PowerShell, "SetEnvironmentVariable")
	assignment := strings.Index(hook.PowerShell, "Invoke-Expression")
	if removal < 0 || assignment < 0 || removal > assignment {
		t.Fatalf("removals must precede assignments: %s", hook.PowerShell)
	}
}

func TestDirenvPosixActivationsMatchEachShell(t *testing.T) {
	t.Parallel()
	layout := testLayout(t)
	layout.PlatformOS = "linux"
	cat := direnvCatalog("linux-x64")
	prod := newTestProduction(cat, layout)
	pkg := direnvPackage()
	root, err := prod.Layout.packageRoot(cat, pkg, "linux-x64", nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _, hook, err := prod.environmentFor(pkg, "linux-x64", nil, root)
	if err != nil {
		t.Fatal(err)
	}

	wantBash := "eval \"$(" + shellQuote(filepath.Join(root, "direnv")) + " hook bash)\""
	if hook.Bash != wantBash {
		t.Fatalf("bash hook %q want %q", hook.Bash, wantBash)
	}
	wantZsh := "eval \"$(" + shellQuote(filepath.Join(root, "direnv")) + " hook zsh)\""
	if hook.Zsh != wantZsh {
		t.Fatalf("zsh hook %q want %q", hook.Zsh, wantZsh)
	}
	if hook.PowerShell != "" {
		t.Fatalf("POSIX activation must not emit a PowerShell hook: %q", hook.PowerShell)
	}
}

func TestPublishWritesEveryProfileWithItsOwnShellSyntax(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	layout := testLayout(t)
	layout.PlatformOS = "linux"
	bashProfile := filepath.Join(dir, "shell rc", ".bashrc")
	powerShellProfile := filepath.Join(dir, "shell rc", "profile.ps1")
	layout.Profiles = []ShellProfile{{Path: bashProfile, Shell: ShellBash}, {Path: powerShellProfile, Shell: ShellPowerShell}}
	publisher := DefaultPublisher{Layout: layout, Target: PublisherUser, userEnvironment: newFakeUserEnvironment(nil)}

	hook := Hook{POSIX: "eval bash-hook", PowerShell: "Invoke-Expression pwsh-hook"}
	request := PublicationRequest{Owner: "direnv", PathEntries: []string{filepath.Join(dir, "root")}, Hook: hook}
	if err := publisher.Publish(request); err != nil {
		t.Fatal(err)
	}

	bashContent, err := os.ReadFile(bashProfile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(bashContent, []byte("export PATH=")) || !bytes.Contains(bashContent, []byte("eval bash-hook")) {
		t.Fatalf("bash profile %s", bashContent)
	}
	powerShellContent, err := os.ReadFile(powerShellProfile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(powerShellContent, []byte("${env:PATH} = @(")) {
		t.Fatalf("PowerShell profile must use PowerShell syntax: %s", powerShellContent)
	}
	if bytes.Contains(powerShellContent, []byte("export ")) || bytes.Contains(powerShellContent, []byte("eval bash-hook")) {
		t.Fatalf("PowerShell profile carries POSIX syntax: %s", powerShellContent)
	}

	// Publication is convergent, so a second run rewrites identical bytes.
	if err := publisher.Publish(request); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(bashProfile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bashContent, again) {
		t.Fatalf("republish changed bytes:\n%s\n%s", bashContent, again)
	}
}

func TestPublishSkipsProfilesWithNothingToSay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	layout := testLayout(t)
	layout.PlatformOS = "linux"
	powerShellProfile := filepath.Join(dir, "profile.ps1")
	layout.Profiles = []ShellProfile{{Path: filepath.Join(dir, ".bashrc"), Shell: ShellBash}, {Path: powerShellProfile, Shell: ShellPowerShell}}
	publisher := DefaultPublisher{Layout: layout, Target: PublisherUser, userEnvironment: newFakeUserEnvironment(nil)}

	if err := publisher.Publish(PublicationRequest{Owner: "direnv", Hook: Hook{POSIX: "eval bash-hook"}}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(powerShellProfile); !os.IsNotExist(err) {
		t.Fatalf("a profile with no hook of its own must not be created: %v", err)
	}
}

func TestGeneratedDirenvBashHookParses(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash unavailable")
	}
	root := filepath.Join(t.TempDir(), "managed root's")
	script := filepath.Join(t.TempDir(), "profile.sh")
	content := renderProfileBlock("direnv", nil, []string{root}, direnvPosixHook(root, "bash"), false)
	if err := os.WriteFile(script, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(bash, "-n", script).CombinedOutput(); err != nil {
		t.Fatalf("bash rejected generated hook: %v\n%s", err, output)
	}
}

func TestGeneratedDirenvZshHookParses(t *testing.T) {
	t.Parallel()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh unavailable")
	}
	root := filepath.Join(t.TempDir(), "managed root's")
	script := filepath.Join(t.TempDir(), "profile.zsh")
	content := renderProfileBlock("direnv", nil, []string{root}, direnvPosixHook(root, "zsh"), false)
	if err := os.WriteFile(script, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(zsh, "-n", script).CombinedOutput(); err != nil {
		t.Fatalf("zsh rejected generated hook: %v\n%s", err, output)
	}
}

func TestGeneratedDirenvPowerShellHookParses(t *testing.T) {
	t.Parallel()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh unavailable")
	}
	root := filepath.Join(t.TempDir(), "managed root's")
	script := filepath.Join(t.TempDir(), "profile.ps1")
	content := renderPowerShellBlock("direnv", nil, []string{root}, direnvPowerShellHook(root))
	if err := os.WriteFile(script, content, 0o644); err != nil {
		t.Fatal(err)
	}
	command := `[void][scriptblock]::Create([IO.File]::ReadAllText(` + powerShellQuote(script) + `))`
	if output, err := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-Command", command).CombinedOutput(); err != nil {
		t.Fatalf("PowerShell rejected generated hook: %v\n%s", err, output)
	}
}
