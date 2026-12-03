package strategy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestLinuxArchivePrerequisiteProbeDistinguishesAbsenceFromFailure(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"installed-package", "exit1", "exit2", "missing-executable", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			p := newTestProduction(&catalog.Catalog{}, testLayout(t))
			pkg := catalog.Package{ID: "powershell", Strategy: catalog.StrategyDirectArchive, PlatformBindings: map[string]catalog.PlatformBinding{
				"linux-x64": {Backend: catalog.BackendManagedDirect, InstallIDs: []string{"libicu74"}},
			}}
			p.LookPath = func(string) (string, error) { return os.Args[0], nil }
			p.RunProbe = func(ctx context.Context, name string, args []string) (CommandResult, error) {
				if !slices.Equal(args, []string{"-W", "-f=${db:Status-Abbrev}", "libicu74"}) {
					t.Fatalf("unexpected prerequisite query: %v", args)
				}
				if scenario == "missing-executable" {
					name = filepath.Join(t.TempDir(), "missing command")
				}
				if scenario == "cancelled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				return boundedProbe(ctx, name, []string{"-test.run=^TestDirectProbeProcess$", "--", scenario})
			}
			missing, err := p.missingLinuxArchivePrerequisites(pkg, "linux-x64")
			switch scenario {
			case "installed-package":
				if err != nil || len(missing) != 0 {
					t.Fatalf("installed prerequisite rejected: %v %v", missing, err)
				}
			case "exit1":
				if err != nil || !slices.Equal(missing, []string{"libicu74"}) {
					t.Fatalf("absent prerequisite blocked repair: %v %v", missing, err)
				}
			default:
				if err == nil || len(missing) != 0 {
					t.Fatalf("failed prerequisite query allowed repair: %v %v", missing, err)
				}
			}
		})
	}
}

func TestReadBoundedOSReleasePrecedenceAndMissingFallback(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "root with spaces")
	primary := filepath.Join(root, "etc", "os-release")
	fallback := filepath.Join(root, "usr", "lib", "os-release")
	for _, directory := range []string{filepath.Dir(primary), filepath.Dir(fallback), filepath.Join(root, "vendor files")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	primaryTarget := filepath.Join(root, "vendor files", "primary release")
	if err := os.WriteFile(primaryTarget, []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fallback, []byte("ID=ubuntu\nVERSION_CODENAME=resolute\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "vendor files", "primary release"), primary); err != nil {
		t.Fatal(err)
	}
	body, err := readBoundedOSRelease(primary, fallback, maxOSReleaseBytes)
	if err != nil || !strings.Contains(string(body), "noble") {
		t.Fatalf("primary OS release: %q, %v", body, err)
	}
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	fallbackTarget := filepath.Join(root, "vendor files", "fallback release")
	if err := os.WriteFile(fallbackTarget, []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fallback); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "vendor files", "fallback release"), fallback); err != nil {
		t.Fatal(err)
	}
	body, err = readBoundedOSRelease(primary, fallback, maxOSReleaseBytes)
	if err != nil || !strings.Contains(string(body), "noble") {
		t.Fatalf("fallback OS release: %q, %v", body, err)
	}
}

func TestReadBoundedOSReleaseRejectsInvalidTargetsAndOversize(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		setup func(string, string) error
		limit int64
	}{
		{"dangling-primary", func(primary, _ string) error { return os.Symlink("missing release", primary) }, maxOSReleaseBytes},
		{"cycle", func(primary, _ string) error {
			loop := filepath.Join(filepath.Dir(primary), "loop")
			if err := os.Symlink("loop", primary); err != nil {
				return err
			}
			return os.Symlink("os-release", loop)
		}, maxOSReleaseBytes},
		{"directory", func(primary, _ string) error {
			target := filepath.Join(filepath.Dir(primary), "release directory")
			if err := os.Mkdir(target, 0o755); err != nil {
				return err
			}
			return os.Symlink("release directory", primary)
		}, maxOSReleaseBytes},
		{"oversize", func(primary, _ string) error {
			target := filepath.Join(filepath.Dir(primary), "large release")
			if err := os.WriteFile(target, []byte("12345"), 0o644); err != nil {
				return err
			}
			return os.Symlink("large release", primary)
		}, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			primary := filepath.Join(root, "etc with spaces", "os-release")
			fallback := filepath.Join(root, "usr", "lib", "os-release")
			if err := os.MkdirAll(filepath.Dir(primary), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(fallback), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fallback, []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := test.setup(primary, fallback); err != nil {
				t.Fatal(err)
			}
			if _, err := readBoundedOSRelease(primary, fallback, test.limit); err == nil {
				t.Fatal("invalid primary OS release fell back or was accepted")
			}
		})
	}
}

func TestUbuntuSuiteDoesNotFallbackAfterPrimaryRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body []byte
		err  error
	}{
		{"malformed", []byte("not-an-assignment\n"), nil},
		{"permission", nil, os.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			production := newTestProduction(&catalog.Catalog{}, testLayout(t))
			calls := 0
			production.ReadFile = func(path string, limit int64) ([]byte, error) {
				calls++
				if path != "/etc/os-release" || limit != maxOSReleaseBytes {
					t.Fatalf("unexpected OS release read %s at %d", path, limit)
				}
				return test.body, test.err
			}
			if _, err := production.ubuntuSuite(); err == nil {
				t.Fatal("invalid primary OS release accepted")
			}
			if calls != 1 {
				t.Fatalf("OS release fallback calls %d", calls)
			}
		})
	}
}

func TestBoundedNativeFileStillRejectsSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "apt source")
	link := filepath.Join(root, "apt source link")
	if err := os.WriteFile(target, []byte("native metadata"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedNativeFile(link, maxNativeSourceBytes); err == nil {
		t.Fatal("generic native metadata reader accepted a symlink")
	}
}

func TestLinuxNativeUsesReleaseOverrideFromBoundedHostFacts(t *testing.T) {
	t.Parallel()
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	var readLimit int64
	prod.ReadFile = func(path string, limit int64) ([]byte, error) {
		if path != "/etc/os-release" {
			return nil, os.ErrNotExist
		}
		readLimit = limit
		return []byte("ID=ubuntu\nVERSION_CODENAME=noble\nUBUNTU_CODENAME=noble\n"), nil
	}
	prod.IsRoot = func() bool { return false }
	prod.AptListsPresent = func() bool { return false }
	prod.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	var calls []string
	prod.Run = func(name string, args []string, _ []string) (CommandResult, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return CommandResult{}, nil
	}
	pkg := catalog.Package{
		ID: "flutter-native", Strategy: "package-manager",
		PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {
			Backend: "apt", InstallIDs: []string{"clang", "libstdc++-14-dev"},
			ReleaseOverrides: map[string][]string{"noble": {"clang", "libstdc++-12-dev"}},
		}},
	}
	pkg = validTestPackage(pkg, "linux-x64")
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Installed {
		t.Fatalf("noble install failed: %#v", result)
	}
	if readLimit != maxOSReleaseBytes {
		t.Fatalf("/etc/os-release limit=%d want %d", readLimit, maxOSReleaseBytes)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "/fake/sudo -n /fake/apt-get -o DPkg::Lock::Timeout=600 update") || !strings.Contains(joined, "install -y clang libstdc++-12-dev") {
		t.Fatalf("release override/order missing:\n%s", joined)
	}
	if strings.Contains(joined, "libstdc++-14-dev") {
		t.Fatalf("default package leaked into noble install:\n%s", joined)
	}
}

func TestLinuxHeavyToolsInstallByPackageIDAndReuseReadyCommands(t *testing.T) {
	cat, err := catalog.Load("../../catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"strace", "cloud-init"} {
		t.Run(id, func(t *testing.T) {
			prod := newTestProduction(cat, testLayout(t))
			prod.IsRoot = func() bool { return true }
			prod.AptListsPresent = func() bool { return true }
			ready := false
			prod.LookPath = func(name string) (string, error) {
				if name == id && !ready {
					return "", os.ErrNotExist
				}
				return "/fake/" + name, nil
			}
			var calls []string
			prod.Run = func(name string, args []string, _ []string) (CommandResult, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				ready = true
				return CommandResult{}, nil
			}
			eng := engine.Engine{Catalog: cat, Platform: "linux-x64", Runtime: prod}
			all, err := eng.ResolveSelection(engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionAll, Selection: "all"})
			if err != nil || !slices.ContainsFunc(all.Packages, func(pkg catalog.Package) bool { return pkg.ID == id }) {
				t.Fatalf("Linux install all lacks %s: %v", id, err)
			}
			request := engine.Request{Action: engine.ActionInstall, SelectionKind: engine.SelectionCapabilities, Capabilities: []string{id}}
			if _, err := eng.Execute(request); err != nil || !slices.Equal(calls, []string{"/fake/apt-get -o DPkg::Lock::Timeout=600 install -y " + id}) {
				t.Fatalf("install %s: %v, commands %v", id, err, calls)
			}
			calls = nil
			if _, err := eng.Execute(request); err != nil || len(calls) > 0 {
				t.Fatalf("reuse %s: %v, commands %v", id, err, calls)
			}
		})
	}
}

func TestAptUpdateRunsAgainWhileAnotherRunHoldsTheListsLock(t *testing.T) {
	t.Parallel()
	held := CommandResult{ExitCode: 100, Stderr: "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 4242 (apt-get)\nE: Unable to lock directory /var/lib/apt/lists/\n"}
	broken := CommandResult{ExitCode: 100, Stderr: "E: The repository 'https://example.invalid noble Release' does not have a Release file.\n"}
	for _, scenario := range []struct {
		name      string
		failures  []CommandResult
		installed bool
		updates   int
		waited    time.Duration
	}{
		{name: "released", failures: []CommandResult{held, held}, installed: true, updates: 3, waited: 10 * time.Second},
		{name: "held throughout", failures: slices.Repeat([]CommandResult{held}, 1000), updates: 121, waited: 600 * time.Second},
		{name: "another failure", failures: []CommandResult{broken}, updates: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
			prod.IsRoot = func() bool { return true }
			prod.AptListsPresent = func() bool { return false }
			prod.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
			updates := 0
			prod.Run = func(_ string, args []string, _ []string) (CommandResult, error) {
				if args[len(args)-1] != "update" {
					return CommandResult{}, nil
				}
				updates++
				if updates <= len(scenario.failures) {
					return scenario.failures[updates-1], nil
				}
				return CommandResult{}, nil
			}
			var waited time.Duration
			prod.Sleep = func(wait time.Duration) { waited += wait }
			pkg := validTestPackage(catalog.Package{ID: "clang", Strategy: "package-manager", PlatformBindings: map[string]catalog.PlatformBinding{
				"linux-x64": {Backend: "apt", InstallIDs: []string{"clang"}},
			}}, "linux-x64")
			result := prod.Install(pkg, "linux-x64", nil, nil)
			if result.Installed != scenario.installed || updates != scenario.updates || waited != scenario.waited {
				t.Fatalf("installed=%v after %d updates and %s waited; want %v, %d and %s: %#v", result.Installed, updates, waited, scenario.installed, scenario.updates, scenario.waited, result)
			}
		})
	}
}

func TestDockerAptInstallPinsRepositoryAndStartsUserDaemon(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(key)
	}))
	t.Cleanup(server.Close)
	prod, files, events := dockerAptTestProduction(t, key, server.URL)
	prod.HTTP = server.Client()
	pkg := dockerAptTestPackage(key, server.URL)
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Installed || result.SessionRefreshRequired {
		t.Fatalf("Docker install result: %#v", result)
	}
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	expectedSource := "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] " + server.URL + " noble stable\n"
	if string(files[repository.KeyringPath]) != string(key) || string(files[repository.SourcePath]) != expectedSource {
		t.Fatalf("published files: %#v", files)
	}
	joined := strings.Join(*events, "\n")
	for _, required := range []string{
		"apt-get -o DPkg::Lock::Timeout=600 update",
		"apt-get -o DPkg::Lock::Timeout=600 install -y ca-certificates curl gnupg",
		"gpg --batch",
		"apt-get -o DPkg::Lock::Timeout=600 install -y containerd.io docker-ce docker-ce-cli",
		"dockerd-rootless-setuptool.sh install --force",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("Docker install lacks %q:\n%s", required, joined)
		}
	}
	if strings.Contains(joined, "usermod") || strings.Contains(joined, "systemctl enable") {
		t.Fatalf("user installation changed machine-wide Docker access: %s", joined)
	}
	if strings.Index(joined, "gpg --batch") > strings.Index(joined, "docker.asc") || strings.Index(joined, "docker.asc") > strings.LastIndex(joined, "apt-get -o DPkg::Lock::Timeout=600 update") {
		t.Fatalf("Docker trust publication order is wrong:\n%s", joined)
	}
}

func TestDockerAptInstallPreservesDifferentExistingSourceBeforeMutation(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	prod, files, events := dockerAptTestProduction(t, key, "https://docker.invalid/linux/ubuntu")
	pkg := dockerAptTestPackage(key, "https://docker.invalid/linux/ubuntu")
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	files[repository.SourcePath] = []byte("deb https://example.invalid user-owned stable\n")
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "preserving Docker apt source") {
		t.Fatalf("different source was not preserved: %#v", result)
	}
	if len(*events) != 0 {
		t.Fatalf("commands ran before preserving source: %v", *events)
	}
}

func TestDockerAptInstallPreservesOfficialDeb822SourceBeforeMutation(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	prod, files, events := dockerAptTestProduction(t, key, "https://docker.invalid/linux/ubuntu")
	pkg := dockerAptTestPackage(key, "https://docker.invalid/linux/ubuntu")
	files["/etc/apt/sources.list.d/docker.sources"] = []byte("Types: deb\nURIs: https://docker.invalid/linux/ubuntu\n")
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "alternate Docker apt configuration") {
		t.Fatalf("Deb822 source was not preserved: %#v", result)
	}
	if len(*events) != 0 {
		t.Fatalf("commands ran before preserving Deb822 source: %v", *events)
	}
}

func TestDockerAptInstallRejectsFingerprintBeforeRepositoryPublication(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(key)
	}))
	t.Cleanup(server.Close)
	prod, files, events := dockerAptTestProduction(t, key, server.URL)
	prod.HTTP = server.Client()
	prod.RunInput = func(name string, args []string, _ []string, input io.Reader) (CommandResult, error) {
		*events = append(*events, nativeTestInvocation(name, args))
		if strings.HasSuffix(name, "/gpg") {
			return CommandResult{Stdout: "f" + "pr:::::::::0000000000000000000000000000000000000000:\n"}, nil
		}
		return CommandResult{}, errors.New("unexpected write before fingerprint validation")
	}
	pkg := dockerAptTestPackage(key, server.URL)
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "fingerprint mismatch") {
		t.Fatalf("fingerprint mismatch result: %#v", result)
	}
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	if _, ok := files[repository.KeyringPath]; ok {
		t.Fatal("key was published before fingerprint validation")
	}
	if _, ok := files[repository.SourcePath]; ok {
		t.Fatal("source was published before fingerprint validation")
	}
	if strings.Contains(strings.Join(*events, "\n"), "docker-ce") {
		t.Fatalf("Docker packages installed after fingerprint failure: %v", *events)
	}
}

func TestDockerInsideAContainerIsTheHostsAndNeverInstalled(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	prod, files, events := dockerAptTestProduction(t, key, "https://docker.invalid/linux/ubuntu")
	prod.InContainer = func() bool { return true }
	pkg := dockerAptTestPackage(key, "https://docker.invalid/linux/ubuntu")
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Blocked || !strings.Contains(result.Detail, "host daemon's socket") {
		t.Fatalf("container Docker result: %#v", result)
	}
	if len(*events) != 0 {
		t.Fatalf("commands ran installing Docker inside a container: %v", *events)
	}
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	if _, ok := files[repository.SourcePath]; ok {
		t.Fatal("Docker apt source published inside a container")
	}
}

func TestDockerKeyFingerprintVerificationUsesAPrivateHomeItRemoves(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	prod, _, _ := dockerAptTestProduction(t, key, "https://docker.invalid/linux/ubuntu")
	pkg := dockerAptTestPackage(key, "https://docker.invalid/linux/ubuntu")
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	home := ""
	prod.RunInput = func(_ string, args []string, _ []string, _ io.Reader) (CommandResult, error) {
		for index, arg := range args {
			if arg == "--homedir" && index+1 < len(args) {
				home = args[index+1]
			}
		}
		// gpg with --no-options never creates its home: a user without ~/.gnupg fails.
		info, err := os.Stat(home)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			return CommandResult{ExitCode: 2, Stderr: "gpg: Fatal: home directory does not exist!"}, nil
		}
		return CommandResult{Stdout: "f" + "pr:::::::::9DC858229FC7DD38854AE2D88D81803C0EBFCD88:\n"}, nil
	}
	if err := prod.verifyDockerKeyFingerprint(repository, key); err != nil {
		t.Fatalf("verification: %v", err)
	}
	if home == "" {
		t.Fatal("gpg ran without a home of its own")
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private gpg home left behind: %s", home)
	}
}

func TestDockerAptInstallReusesExactRepositoryFiles(t *testing.T) {
	t.Parallel()
	key := []byte("pinned Docker signing key")
	prod, files, events := dockerAptTestProduction(t, key, "https://docker.invalid/linux/ubuntu")
	pkg := dockerAptTestPackage(key, "https://docker.invalid/linux/ubuntu")
	repository := pkg.PlatformBindings["linux-x64"].DockerAptRepository
	files[repository.KeyringPath] = append([]byte(nil), key...)
	files[repository.SourcePath] = []byte("deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://docker.invalid/linux/ubuntu noble stable\n")
	prod.Run = dockerAptRunRecorder(events, "alice docker sudo", "alice docker sudo")
	result := prod.Install(pkg, "linux-x64", nil, nil)
	if !result.Installed || result.SessionRefreshRequired {
		t.Fatalf("idempotent Docker result: %#v", result)
	}
	joined := strings.Join(*events, "\n")
	if strings.Contains(joined, "/fake/sh ") || strings.Contains(joined, "/fake/install ") || strings.Contains(joined, "/fake/usermod ") {
		t.Fatalf("exact repository state was rewritten:\n%s", joined)
	}
}

func dockerAptTestPackage(key []byte, repositoryURL string) catalog.Package {
	sum := sha256.Sum256(key)
	return validTestPackage(catalog.Package{
		ID: "docker", Strategy: "vendor-application",
		PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {
			Backend: "apt", InstallIDs: []string{"containerd.io", "docker-ce", "docker-ce-cli"},
			DockerAptRepository: &catalog.DockerAptRepository{
				RepositoryURL: repositoryURL, KeyURL: repositoryURL + "/gpg", KeySHA256: hex.EncodeToString(sum[:]),
				PrimaryFingerprint: "9DC858229FC7DD38854AE2D88D81803C0EBFCD88", Component: "stable", Architecture: "amd64",
				Prerequisites: []string{"ca-certificates", "curl", "gnupg"}, KeyringPath: "/etc/apt/keyrings/docker.asc",
				SourcePath: "/etc/apt/sources.list.d/docker.list", Service: "docker",
				Suites: map[string]string{"noble": "noble"},
			},
		}},
	}, "linux-x64")
}

func dockerAptTestProduction(t *testing.T, key []byte, repositoryURL string) (*Production, map[string][]byte, *[]string) {
	t.Helper()
	if hostIsWindows() {
		t.Skip("Docker apt repository validation requires native POSIX /etc paths")
	}
	files := map[string][]byte{"/etc/os-release": []byte("ID=ubuntu\nVERSION_CODENAME=noble\n")}
	events := []string{}
	prod := newTestProduction(&catalog.Catalog{}, testLayout(t))
	prod.IsRoot = func() bool { return false }
	prod.CurrentUser = func() (string, error) { return "alice", nil }
	prod.AptListsPresent = func() bool { return true }
	prod.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	prod.ReadFile = func(path string, _ int64) ([]byte, error) {
		body, ok := files[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return append([]byte(nil), body...), nil
	}
	prod.Run = dockerAptRunRecorder(&events, "alice sudo", "alice sudo")
	prod.RunInput = func(name string, args []string, _ []string, input io.Reader) (CommandResult, error) {
		events = append(events, nativeTestInvocation(name, args))
		if strings.HasSuffix(name, "/gpg") {
			return CommandResult{Stdout: "f" + "pr:::::::::9DC858229FC7DD38854AE2D88D81803C0EBFCD88:\n"}, nil
		}
		if name == "/fake/sudo" && len(args) > 5 && args[1] == "/fake/sh" && strings.HasPrefix(args[3], "tmp=") {
			body, err := io.ReadAll(input)
			if err != nil {
				return CommandResult{}, err
			}
			path := args[5]
			if _, exists := files[path]; exists {
				return CommandResult{ExitCode: 1, Stderr: "exists"}, nil
			}
			files[path] = body
			return CommandResult{}, nil
		}
		if name == "/fake/sudo" && len(args) > 3 && args[1] == "/fake/sh" {
			return CommandResult{}, nil
		}
		return CommandResult{}, errors.New("unexpected native stdin command")
	}
	prod.HTTP = &http.Client{}
	_ = key
	_ = repositoryURL
	return prod, files, &events
}

func dockerAptRunRecorder(events *[]string, memberships, activeGroups string) func(string, []string, []string) (CommandResult, error) {
	return func(name string, args []string, _ []string) (CommandResult, error) {
		*events = append(*events, nativeTestInvocation(name, args))
		actual := name
		actualArgs := args
		if name == "/fake/sudo" && len(args) >= 2 {
			actual = args[1]
			actualArgs = args[2:]
		}
		if actual == "/fake/getent" {
			return CommandResult{Stdout: "docker:x:999:\n"}, nil
		}
		if actual == "/fake/id" && slices.Equal(actualArgs, []string{"-nG", "alice"}) {
			return CommandResult{Stdout: memberships + "\n"}, nil
		}
		if actual == "/fake/id" && slices.Equal(actualArgs, []string{"-nG"}) {
			return CommandResult{Stdout: activeGroups + "\n"}, nil
		}
		return CommandResult{}, nil
	}
}

func nativeTestInvocation(name string, args []string) string {
	parts := append([]string{name}, args...)
	return strings.Join(parts, " ")
}
