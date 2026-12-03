package strategy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

func TestMacosGNUPathsUseFormulaCommandDirectories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binding := catalog.PlatformBinding{InstallIDs: []string{"bash", "coreutils", "findutils", "git", "gnu-sed", "grep"}}
	p := newTestProduction(&catalog.Catalog{}, Layout{State: root})
	p.LookPath = func(name string) (string, error) {
		if name != "brew" {
			return "", fmt.Errorf("missing %s", name)
		}
		return "/fake/brew", nil
	}
	var want []string
	for _, formula := range binding.InstallIDs {
		relative := "bin"
		switch formula {
		case "coreutils", "findutils", "gnu-sed", "grep":
			relative = filepath.Join("libexec", "gnubin")
		}
		directory := filepath.Join(root, "brew prefix", formula, relative)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		want = append(want, directory)
	}
	p.Run = func(name string, args, environment []string) (CommandResult, error) {
		if name != "/fake/brew" || len(args) != 2 || args[0] != "--prefix" {
			t.Fatalf("unexpected command: %s %v", name, args)
		}
		if !reflect.DeepEqual(environment, []string{"NONINTERACTIVE=1", "HOMEBREW_NO_AUTO_UPDATE=1"}) {
			t.Fatalf("brew environment: %v", environment)
		}
		return CommandResult{Stdout: filepath.Join(root, "brew prefix", args[1]) + "\n"}, nil
	}
	got, err := p.macosGNUPaths(binding)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths %v; want %v", got, want)
	}
	p.Run = func(string, []string, []string) (CommandResult, error) {
		return CommandResult{Stdout: "relative/path"}, nil
	}
	if _, err := p.macosGNUPaths(binding); err == nil {
		t.Fatal("untrusted relative brew output accepted")
	}
}

func TestNativeCommandProbesRejectNonGNUOrOldBash(t *testing.T) {
	t.Parallel()
	p := newTestProduction(&catalog.Catalog{}, Layout{State: t.TempDir()})
	p.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	pkg := catalog.Package{PlatformBindings: map[string]catalog.PlatformBinding{"linux-x64": {CommandProbes: []catalog.CommandProbe{{Executable: "bash", Invocation: "version-flag", Parser: "bash-version"}, {Executable: "git", Invocation: "version-flag", Parser: "git-version"}}}}}
	bashVersion := "GNU bash, version 5.3.0(1)-release\n"
	p.RunProbe = func(_ context.Context, name string, _ []string) (CommandResult, error) {
		if filepath.Base(name) == "bash" {
			return CommandResult{Stdout: bashVersion}, nil
		}
		return CommandResult{Stdout: "git version 2.53.0\n"}, nil
	}
	ready, err := p.nativeCommandsReady(pkg, "linux-x64")
	if err != nil || !ready {
		t.Fatal("valid toolchain rejected")
	}
	for _, invalid := range []string{"GNU bash, version 3.2.57(1)-release\n", "unexpected output", ""} {
		bashVersion = invalid
		ready, err := p.nativeCommandsReady(pkg, "linux-x64")
		if err != nil || ready {
			t.Fatalf("invalid Bash accepted: %q", invalid)
		}
	}
	if nativeVersionMatches("gnu-version", "BSD date 1.0\n") || nativeVersionMatches("git-version", "an error mentioning git version 2.53.0") {
		t.Fatal("malformed native probe accepted")
	}
}
