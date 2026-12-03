package strategy

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func TestManagedSDKMetadataChecksExactVersionsWithoutRunningSDK(t *testing.T) {
	for _, id := range []string{"go", "flutter", "jdk"} {
		t.Run(id, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "managed SDK with spaces")
			write := func(name, body string) {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			pkg := catalog.Package{ID: id}
			var metadata, good, bad string
			switch id {
			case "go":
				pkg.Probe = catalog.Probe{Kind: "command-version", Expected: []catalog.ProbeExpected{{Name: "version", Value: "1.27.1"}}}
				metadata, good, bad = "VERSION", "go1.27.1\ntime 2026-08-01T00:00:00Z\n", "go1.26.4\n"
			case "flutter":
				pkg.Probe = catalog.Probe{Kind: "flutter-sdk", Expected: []catalog.ProbeExpected{{Name: "flutter-version", Value: "3.47.4"}, {Name: "dart-version", Value: "3.13.3"}}}
				metadata, good, bad = "bin/cache/flutter.version.json", `{"frameworkVersion":"3.47.4","dartSdkVersion":"3.13.3"}`, `{"frameworkVersion":"3.47.4","dartSdkVersion":"3.13.1"}`
				write("bin/cache/dart-sdk/version", "3.13.3\n")
				write("bin/cache/dart-sdk/bin/dart", "dart")
			case "jdk":
				pkg.Probe = catalog.Probe{Kind: "jdk", Expected: []catalog.ProbeExpected{{Name: "jdk-version", Value: "17.0.20.1+1"}, {Name: "java-specification", Value: "17"}}}
				metadata, good, bad = "release", "JAVA_VERSION=\"17.0.20\"\nJAVA_RUNTIME_VERSION=\"17.0.20.1+1\"\n", "JAVA_VERSION=\"17.0.20\"\nJAVA_RUNTIME_VERSION=\"17.0.20+7\"\n"
			}
			p := newTestProduction(&catalog.Catalog{}, Layout{State: root})
			p.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
				t.Fatal("SDK metadata probe executed a process")
				return CommandResult{}, nil
			}
			write(metadata, good)
			if !p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("exact SDK rejected")
			}
			if id == "jdk" {
				write(metadata, strings.ReplaceAll(good, "\n", "\r\n"))
				if !p.managedIdentityReady(pkg, "windows-x64", root) {
					t.Fatal("exact Windows SDK rejected")
				}
			}
			write(metadata, bad)
			if p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("wrong SDK version accepted")
			}
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(metadata))); err != nil {
				t.Fatal(err)
			}
			if p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("missing SDK metadata accepted")
			}
		})
	}
}

// Temurin's JDK 25 builds name their runtime 25.0.4.1+1-LTS, which an exact comparison with the
// catalog's 25.0.4.1+1 refused, so neither a host nor a lane could install it (2026-10-22).
func TestJDKIdentityLeavesOutTheVendorsOptionalTag(t *testing.T) {
	root := filepath.Join(t.TempDir(), "jdk")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := catalog.Package{ID: "jdk", Probe: catalog.Probe{Kind: "jdk", Expected: []catalog.ProbeExpected{{Name: "jdk-version", Value: "25.0.4.1+1"}, {Name: "java-specification", Value: "25"}}}}
	p := newTestProduction(&catalog.Catalog{}, Layout{State: root})
	for release, ready := range map[string]bool{
		"JAVA_VERSION=\"25.0.4.1\"\nJAVA_RUNTIME_VERSION=\"25.0.4.1+1-LTS\"\n": true,
		"JAVA_VERSION=\"25.0.4.1\"\nJAVA_RUNTIME_VERSION=\"25.0.4.1+2-LTS\"\n": false,
		"JAVA_VERSION=\"25.0.4\"\nJAVA_RUNTIME_VERSION=\"25.0.4+7-LTS\"\n":     false,
	} {
		if err := os.WriteFile(filepath.Join(root, "release"), []byte(release), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := p.managedIdentityReady(pkg, "linux-x64", root); got != ready {
			t.Errorf("%q: ready %v", release, got)
		}
	}
}

func TestManagedFileIdentityRequiresCompleteComponentsAndExactVersions(t *testing.T) {
	for _, id := range []string{"rust"} {
		t.Run(id, func(t *testing.T) {
			repo, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
			if err != nil {
				t.Fatal(err)
			}
			pkg := repo.Packages[id]
			layout := testLayout(t)
			production := newTestProduction(repo, layout)
			roots := map[string]string{
				"cargo":  filepath.Join(layout.Home, "staged cargo home"),
				"rustup": filepath.Join(layout.Home, "staged rustup home"),
			}
			root, err := layout.packageRoot(repo, pkg, "linux-x64", roots)
			if err != nil {
				t.Fatal(err)
			}
			entrypoint := "bin/rustc"
			writeManagedProbeFile(t, root, entrypoint)
			if err := writeReceipt(production.packageReceiptPath(root, id), production.packageReceiptContents(pkg, "linux-x64")); err != nil {
				t.Fatal(err)
			}
			if probe := production.probePackage(pkg, "linux-x64", roots); probe.State == engine.ProbeReady {
				t.Fatalf("receipt plus one stub entrypoint reported ready: %#v", probe)
			}

			for _, component := range pkg.PlatformBindings["linux-x64"].NativeComponents {
				componentPkg := pkg
				componentPkg.RootUnit = &component.RootUnit
				componentRoot, err := layout.packageRoot(repo, componentPkg, "linux-x64", roots)
				if err != nil {
					t.Fatal(err)
				}
				expand := strings.NewReplacer("{version}", packageVersion(pkg, "linux-x64"), "{target}", stringValue(component.ManagerTarget))
				for _, name := range component.CriticalPaths {
					writeManagedProbeFile(t, componentRoot, expand.Replace(name))
				}
			}
			production.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
			production.RunProbe = func(context.Context, string, []string) (CommandResult, error) {
				t.Fatal("Rust probe inherited ambient manager homes")
				return CommandResult{}, nil
			}
			production.RunEnvironment = func(ctx context.Context, executable string, args, env []string) (CommandResult, error) {
				if _, bounded := ctx.Deadline(); !bounded {
					t.Fatal("unbounded Rust version probe")
				}
				toolchain, err := production.rustToolchainRoot(pkg, "linux-x64", roots)
				if err != nil {
					t.Fatal(err)
				}
				for _, required := range []string{"CARGO_HOME=" + roots["cargo"], "RUSTUP_HOME=" + roots["rustup"], "RUSTUP_TOOLCHAIN=" + toolchain} {
					if !slices.Contains(env, required) {
						t.Fatalf("Rust probe lost selected root %q: %v", required, env)
					}
				}
				expected := map[string]string{}
				for _, value := range pkg.Probe.Expected {
					expected[value.Name] = value.Value
				}
				switch {
				case filepath.Base(executable) == "rustc":
					return CommandResult{Stdout: "rustc " + expected["rust-version"] + " (fake)\n"}, nil
				default:
					return CommandResult{Stdout: "rustup " + expected["rustup-version"] + " (fake)\n"}, nil
				}
			}
			if probe := production.probePackage(pkg, "linux-x64", roots); probe.State != engine.ProbeReady {
				t.Fatalf("complete exact %s runtime rejected: %#v", id, probe)
			}
		})
	}
}

func writeManagedProbeFile(t *testing.T, root, name string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestManagedCommandProbeRejectsWrongVersionAndFailure(t *testing.T) {
	for _, row := range []struct{ id, version, wrongVersion, prefix string }{
		{"act", "0.2.89", "0.2.88", "act version "},
		{"gitleaks", "8.30.1", "8.30.0", "gitleaks version "},
		{"golangci-lint", "2.15.0", "2.14.0", "golangci-lint has version "},
		{"powershell", "7.6.6", "7.6.6-preview.1", "PowerShell "},
	} {
		t.Run(row.id, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, row.id)
			if err := os.WriteFile(path, []byte(row.id), 0o755); err != nil {
				t.Fatal(err)
			}
			name := row.id
			pkg := catalog.Package{ID: row.id, Artifacts: []string{row.id}, Probe: catalog.Probe{Kind: "command-version", Executable: row.id, Expected: []catalog.ProbeExpected{{Name: "version", Value: row.version}}}}
			p := newTestProduction(&catalog.Catalog{Artifacts: map[string]catalog.Artifact{row.id: {ID: row.id, Platform: "linux-x64", InstalledExecutable: &name}}}, Layout{State: root})
			output := row.prefix + row.version + "\n"
			exitCode := 0
			p.RunProbe = func(ctx context.Context, executable string, args []string) (CommandResult, error) {
				if executable != path || len(args) != 1 || args[0] != "--version" {
					t.Fatalf("unexpected probe %s %v", executable, args)
				}
				if _, bounded := ctx.Deadline(); !bounded {
					t.Fatal("unbounded version probe")
				}
				return CommandResult{Stdout: output, ExitCode: exitCode}, nil
			}
			if !p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("exact version rejected")
			}
			output = row.prefix + row.wrongVersion + "\n"
			if p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("wrong version accepted")
			}
			output, exitCode = row.prefix+row.version+"\n", 1
			if p.managedIdentityReady(pkg, "linux-x64", root) {
				t.Fatal("failed command accepted")
			}
		})
	}
}

func TestManagedVersionOutputMustIdentifyTheCommand(t *testing.T) {
	for _, row := range []struct{ id, version, output string }{
		{"act", "0.2.89", "act version 0.2.89"},
		{"gh", "2.100.0", "gh version 2.100.0 (2026-08-01)"},
		{"gitleaks", "8.30.1", "gitleaks version 8.30.1"},
		{"golangci-lint", "2.15.0", "golangci-lint has version 2.15.0 built with go1.27.0 from 25c5369a on 2026-10-16T11:03:09Z"},
		{"ripgrep", "15.2.0", "ripgrep 15.2.0"},
		{"chrome", "153.0.8010.36", "Google Chrome for Testing 153.0.8010.36"},
		{"node", "24.21.0", "v24.21.0"},
		{"powershell", "7.6.6", "PowerShell 7.6.6\r\n"},
	} {
		if !managedVersionMatches(row.id, row.version, row.output) {
			t.Fatalf("valid %s output rejected", row.id)
		}
		if managedVersionMatches(row.id, row.version, "error: "+row.output) || managedVersionMatches(row.id, row.version+"0", row.output) {
			t.Fatalf("wrong %s output accepted", row.id)
		}
	}
}

func TestDartCommandVersionProbeReadsTheArchiveVersion(t *testing.T) {
	for _, test := range []struct {
		output string
		valid  bool
	}{
		{`Dart SDK version: 3.13.7 (stable) (Thu Oct 22 14:28:57 2026 -0700) on "linux_x64"`, true},
		{"Dart SDK is unavailable", false},
		{"Dart SDK version: 3.13.70", false},
	} {
		if got := managedVersionMatches("dart", "3.13.7", test.output); got != test.valid {
			t.Errorf("Dart probe reads %q as version 3.13.7: %t, want %t", test.output, got, test.valid)
		}
	}
}
