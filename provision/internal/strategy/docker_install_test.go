package strategy

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestDockerWindowsUserInstallNeverElevatesWhenWSLReady(t *testing.T) {
	for _, checksumValid := range []bool{true, false} {
		t.Run(map[bool]string{true: "verified", false: "bad-checksum"}[checksumValid], func(t *testing.T) {
			artifact, server := serveBytes(t, []byte("verified Docker installer"))
			artifact.Platform, artifact.Version = "windows-x64", "4.85.0"
			if !checksumValid {
				artifact.SHA256 = strings.Repeat("0", 64)
			}
			p := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{"docker": artifact}}, testLayout(t))
			p.HTTP, p.Elevation = server.Client(), "never"
			p.IsRoot = func() bool { return false }
			p.LookPath = func(name string) (string, error) { return filepath.Join(p.Layout.Home, name), nil }
			p.RunProbe = func(_ context.Context, _ string, args []string) (CommandResult, error) {
				if slices.Equal(args, []string{"--version"}) {
					return CommandResult{Stdout: "WSL version: 2.6.0.0\nKernel version: 6.6.0"}, nil
				}
				return CommandResult{}, nil
			}
			p.RunElevated = func(string, []string, []string) (CommandResult, error) {
				t.Fatal("per-user install requested UAC")
				return CommandResult{}, nil
			}
			var calls int
			p.Run = func(name string, args, env []string) (CommandResult, error) {
				calls++
				body, err := os.ReadFile(name)
				if err != nil || string(body) != "verified Docker installer" {
					t.Fatalf("unverified installer: %q %v", body, err)
				}
				if !slices.Equal(args, []string{"install", "--user", "--quiet", "--accept-license", "--backend=wsl-2", "--no-windows-containers"}) || len(env) != 0 {
					t.Fatalf("unexpected user install: %v %v", args, env)
				}
				return CommandResult{}, nil
			}
			pkg := catalog.Package{ID: "docker", Artifacts: []string{"docker"}}
			result := p.installDockerWindows(pkg, "windows-x64", nil).result
			if checksumValid && (!result.Installed || calls != 1 || !result.SessionRefreshRequired) {
				t.Fatalf("user install: %#v calls=%d", result, calls)
			}
			if !checksumValid && (!result.Blocked || calls != 0) {
				t.Fatalf("checksum failure executed installer: %#v calls=%d", result, calls)
			}
			entries, err := os.ReadDir(p.Layout.Cache)
			if err != nil || len(entries) != 0 {
				t.Fatalf("private installer was retained: %v %v", entries, err)
			}
		})
	}
}

func TestDockerWindowsElevationIsLimitedToWSLHostOperation(t *testing.T) {
	for _, policy := range []string{"never", "allow", "ask"} {
		t.Run(policy, func(t *testing.T) {
			p := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{"docker": {Platform: "windows-x64", Version: "4.85.0"}}}, testLayout(t))
			p.Elevation, p.IsRoot = policy, func() bool { return false }
			p.IsAdministrator = func() bool { return false }
			p.LookPath = func(name string) (string, error) { return filepath.Join(p.Layout.Home, name), nil }
			p.RunProbe = func(context.Context, string, []string) (CommandResult, error) { return CommandResult{ExitCode: 1}, nil }
			p.Run = func(string, []string, []string) (CommandResult, error) {
				t.Fatal("Docker installer ran before WSL ready")
				return CommandResult{}, nil
			}
			calls := 0
			p.RunElevated = func(name string, args, env []string) (CommandResult, error) {
				calls++
				if filepath.Base(name) != "wsl.exe" || !slices.Equal(args, []string{"--install", "--no-distribution", "--no-launch"}) || len(env) != 0 {
					t.Fatalf("broadened elevation: %s %v %v", name, args, env)
				}
				return CommandResult{ExitCode: 3010}, nil
			}
			result := p.installDockerWindows(catalog.Package{ID: "docker", Artifacts: []string{"docker"}}, "windows-x64", nil).result
			if policy == "allow" {
				if calls != 1 || !result.RebootRequired || !result.Installed {
					t.Fatalf("host operation result: %#v calls=%d", result, calls)
				}
			} else if calls != 0 || !result.Blocked {
				t.Fatalf("unapproved host operation: %#v calls=%d", result, calls)
			}
			if _, err := os.Lstat(p.Layout.Cache); !os.IsNotExist(err) {
				t.Fatalf("download before WSL preflight: %v", err)
			}
		})
	}
}

func TestDockerWindowsRepairsWSLWithoutInventingRebootState(t *testing.T) {
	for _, scenario := range []string{"outdated", "unavailable", "status-failed", "unrecognized"} {
		t.Run(scenario, func(t *testing.T) {
			p := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{"docker": {Platform: "windows-x64", Version: "4.85.0"}}}, testLayout(t))
			p.Elevation, p.IsAdministrator = "allow", func() bool { return false }
			p.LookPath = func(name string) (string, error) { return filepath.Join(p.Layout.Home, name), nil }
			p.RunProbe = func(_ context.Context, _ string, args []string) (CommandResult, error) {
				if slices.Equal(args, []string{"--version"}) {
					switch scenario {
					case "outdated":
						return CommandResult{Stdout: "WSL version: 2.1.4.0"}, nil
					case "status-failed":
						return CommandResult{Stdout: "WSL version: 2.6.0.0"}, nil
					case "unrecognized":
						return CommandResult{Stdout: "unexpected successful output"}, nil
					}
				}
				return CommandResult{ExitCode: 1}, nil
			}
			p.Run = func(string, []string, []string) (CommandResult, error) {
				t.Fatal("Docker installer ran without WSL readiness")
				return CommandResult{}, nil
			}
			var calls int
			p.RunElevated = func(_ string, args, _ []string) (CommandResult, error) {
				calls++
				want := []string{"--install", "--no-distribution", "--no-launch"}
				if scenario == "outdated" {
					want = []string{"--update"}
				}
				if !slices.Equal(args, want) {
					t.Fatalf("WSL repair %v; want %v", args, want)
				}
				return CommandResult{}, nil
			}
			result := p.installDockerWindows(catalog.Package{ID: "docker", Artifacts: []string{"docker"}}, "windows-x64", nil).result
			wantCalls := 1
			if scenario == "status-failed" || scenario == "unrecognized" {
				wantCalls = 0
			}
			if !result.Blocked || result.RebootRequired || result.Installed || calls != wantCalls {
				t.Fatalf("invalid WSL handoff: %#v calls=%d", result, calls)
			}
			if _, err := os.Lstat(p.Layout.Cache); !os.IsNotExist(err) {
				t.Fatalf("download before readiness: %v", err)
			}
		})
	}
}

func TestDockerUnhealthyWSLBlocksPlanAndPreflightBeforeElevation(t *testing.T) {
	p := newTestProduction(&catalog.Catalog{}, testLayout(t))
	p.IsRoot, p.IsAdministrator = func() bool { return false }, func() bool { return false }
	p.LookPath = func(name string) (string, error) { return filepath.Join(p.Layout.Home, name), nil }
	p.RunProbe = func(_ context.Context, _ string, args []string) (CommandResult, error) {
		if slices.Equal(args, []string{"--version"}) {
			return CommandResult{Stdout: "WSL version: 2.6.0.0"}, nil
		}
		return CommandResult{ExitCode: 1}, nil
	}
	p.ConfirmElevation = func(string) bool {
		t.Fatal("unhealthy WSL requested elevation approval")
		return false
	}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("unhealthy WSL started a host operation")
		return CommandResult{}, nil
	}
	pkg := catalog.Package{ID: "docker", Requirements: map[string]catalog.Requirement{
		"windows-x64": {Privilege: "none"},
	}, PlatformBindings: map[string]catalog.PlatformBinding{
		"windows-x64": {Backend: catalog.BackendDockerDesktop},
	}}
	if action, err := p.dockerWSLAction(); err == nil || len(action) != 0 {
		t.Fatalf("unhealthy WSL classified as repairable: %v %v", action, err)
	}
	if _, err := p.PlanPackage(pkg, "windows-x64", nil, engine.ProbeResult{State: engine.ProbeAbsent}); err == nil {
		t.Fatal("plan accepted known-unhealthy WSL")
	}
	if err := p.Preflight([]catalog.Package{pkg}, "windows-x64", nil); err == nil {
		t.Fatal("preflight accepted known-unhealthy WSL")
	}
}

func TestDockerWindowsCancelledElevationCanRetryWithoutReboot(t *testing.T) {
	if err := dockerWindowsHostSupported(); err != nil {
		t.Skipf("native Docker Desktop capability unavailable: %v", err)
	}
	for _, scenario := range []string{"cancelled", "not-started", "interrupted"} {
		t.Run(scenario, func(t *testing.T) {
			pkg := validTestPackage(catalog.Package{
				ID: "docker", Strategy: catalog.StrategyVendorApplication,
				Artifacts:        []string{"docker"},
				PlatformBindings: map[string]catalog.PlatformBinding{"windows-x64": {Backend: catalog.BackendDockerDesktop}},
			}, "windows-x64")
			cat := &catalog.Catalog{Packages: map[string]catalog.Package{"docker": pkg}, Artifacts: map[string]catalog.Artifact{"docker": {Platform: "windows-x64", Version: "4.85.0"}}}
			p := rebootProduction(cat, testLayout(t), bootIdentity{Marker: "same-boot", StartedAtUnixNano: 1}, false)
			p.Elevation, p.IsAdministrator = "allow", func() bool { return false }
			p.LookPath = func(name string) (string, error) { return filepath.Join(p.Layout.Home, name), nil }
			p.RunProbe = func(context.Context, string, []string) (CommandResult, error) { return CommandResult{ExitCode: 1}, nil }
			calls := 0
			p.RunElevated = func(string, []string, []string) (CommandResult, error) {
				calls++
				err := error(context.DeadlineExceeded)
				switch scenario {
				case "cancelled":
					err = fmt.Errorf("host elevation cancelled or failed: %w", syscall.Errno(1223))
				case "not-started":
					err = hostOperationNotStarted(os.ErrNotExist)
				}
				return CommandResult{ExitCode: -1}, err
			}
			for attempt := 0; attempt < 2; attempt++ {
				result := p.Install(pkg, "windows-x64", nil, nil)
				wantReboot := scenario == "interrupted" && attempt == 1
				if !result.Blocked || result.RebootRequired != wantReboot {
					t.Fatalf("attempt %d: %#v", attempt, result)
				}
			}
			wantCalls := 2
			if scenario == "interrupted" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("elevation requests: %d; want %d", calls, wantCalls)
			}
		})
	}
}

func TestDockerRootlessReadyAvoidsMachineInstallation(t *testing.T) {
	p := newTestProduction(&catalog.Catalog{}, testLayout(t))
	p.Elevation, p.IsRoot = "never", func() bool { return false }
	p.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	p.ReadFile = func(string, int64) ([]byte, error) { return []byte("ID=ubuntu\nVERSION_CODENAME=noble\n"), nil }
	p.RunProbe = func(_ context.Context, name string, args []string) (CommandResult, error) {
		if filepath.Base(name) != "dockerd-rootless-setuptool.sh" || !slices.Equal(args, []string{"check", "--force"}) {
			t.Fatalf("unexpected probe %s %v", name, args)
		}
		return CommandResult{}, nil
	}
	var calls int
	p.Run = func(name string, args, env []string) (CommandResult, error) {
		calls++
		if filepath.Base(name) != "dockerd-rootless-setuptool.sh" || !slices.Equal(args, []string{"install", "--force"}) || len(env) != 0 {
			t.Fatalf("rootless operation changed machine state: %s %v", name, args)
		}
		return CommandResult{}, nil
	}
	pkg := dockerAptTestPackage([]byte("key"), "https://example.invalid")
	pkg.Requirements = map[string]catalog.Requirement{"linux-x64": {Privilege: "user-elevation"}}
	_, requirement, prerequisites, err := p.conditionalRequirements(pkg, "linux-x64")
	if err != nil || requirement.Privilege != "none" || len(prerequisites) != 0 {
		t.Fatalf("unprivileged plan: %v %v %v", requirement, prerequisites, err)
	}
	result := p.installLinuxNativePackage(pkg, "linux-x64", nil)
	if !result.Installed || calls != 1 {
		t.Fatalf("rootless installation: %#v calls=%d", result, calls)
	}
}

func TestDockerMacOSPreservesExistingApplication(t *testing.T) {
	p := newTestProduction(&catalog.Catalog{}, testLayout(t))
	app := filepath.Join(p.Layout.Home, "Applications", "Docker.app")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(app, "user-data")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		t.Fatal("existing app was changed")
		return CommandResult{}, nil
	}
	result := p.installDockerMacOS(catalog.Package{ID: "docker"}, "macos-arm64", nil)
	if !result.Blocked || !strings.Contains(result.Detail, "preserving existing") {
		t.Fatalf("%#v", result)
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "keep" {
		t.Fatalf("foreign app changed: %q %v", body, err)
	}
}

func TestDockerMacOSPublishesOnlyVerifiedUserApplication(t *testing.T) {
	for _, scenario := range []string{"verified", "signature-rejected", "concurrent-app"} {
		t.Run(scenario, func(t *testing.T) {
			artifact, server := serveBytes(t, []byte("verified disk image"))
			artifact.Platform = "macos-arm64"
			p := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{"docker": artifact}}, testLayout(t))
			p.HTTP, p.Elevation = server.Client(), "never"
			p.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
			app := filepath.Join(p.Layout.Home, "Applications", "Docker.app")
			var operations []string
			p.Run = func(name string, args, _ []string) (CommandResult, error) {
				op := filepath.Base(name)
				operations = append(operations, op+" "+args[0])
				switch op {
				case "hdiutil":
					if args[0] == "attach" {
						if !slices.Equal(args[:4], []string{"attach", "-readonly", "-nobrowse", "-mountpoint"}) {
							t.Fatalf("unsafe mount: %v", args)
						}
						if bytes, err := os.ReadFile(args[5]); err != nil || string(bytes) != "verified disk image" {
							t.Fatalf("unverified image: %q %v", bytes, err)
						}
					}
				case "ditto":
					if err := os.MkdirAll(args[1], 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(args[1], "verified-payload"), []byte("Docker"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "codesign":
					if scenario == "signature-rejected" {
						return CommandResult{ExitCode: 1}, nil
					}
					if scenario == "concurrent-app" {
						if err := os.Mkdir(app, 0o700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(app, "foreign"), []byte("keep"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				case "spctl":
				default:
					t.Fatalf("unexpected host operation: %s %v", name, args)
				}
				return CommandResult{}, nil
			}
			result := p.installDockerMacOS(catalog.Package{ID: "docker", Artifacts: []string{"docker"}}, "macos-arm64", nil)
			if operations[len(operations)-1] != "hdiutil detach" {
				t.Fatalf("installer image not detached: %v", operations)
			}
			if scenario == "verified" {
				if !result.Installed || result.Blocked || !result.SessionRefreshRequired {
					t.Fatalf("%#v", result)
				}
				if body, err := os.ReadFile(filepath.Join(app, "verified-payload")); err != nil || string(body) != "Docker" {
					t.Fatalf("bad active payload: %q %v", body, err)
				}
				if !slices.Contains(operations, "spctl --assess") {
					t.Fatalf("missing system signature assessment: %v", operations)
				}
			} else {
				if !result.Blocked {
					t.Fatalf("unsafe publication succeeded: %#v", result)
				}
				if _, err := os.Lstat(filepath.Join(app, "verified-payload")); !os.IsNotExist(err) {
					t.Fatalf("rejected payload published: %v", err)
				}
				if scenario == "concurrent-app" {
					if body, err := os.ReadFile(filepath.Join(app, "foreign")); err != nil || string(body) != "keep" {
						t.Fatalf("foreign app damaged: %q %v", body, err)
					}
				}
			}
			entries, err := os.ReadDir(p.Layout.Cache)
			if err != nil || len(entries) != 0 {
				t.Fatalf("private download leaked: %v %v", entries, err)
			}
		})
	}
}

func TestWSLOutputDecodesUTF16BeforeVersionProbe(t *testing.T) {
	want := "Version WSL : 2.6.0.0\r\nVersion du noyau : 6.6.0"
	units := utf16.Encode([]rune(want))
	bytes := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(bytes[i*2:], unit)
	}
	for _, prefix := range []string{"", "\xff\xfe"} {
		if got := decodeWSLOutput(prefix + string(bytes)); got != want {
			t.Fatalf("decoded WSL output: %q", got)
		}
	}
}
