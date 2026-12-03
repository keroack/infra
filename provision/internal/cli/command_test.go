package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractionMetadataRepairGrammar(t *testing.T) {
	if _, err := ParseCommand([]string{"install", "go", "--root", "go=/owned/sdk", "--repair-extraction-metadata", "--elevation=never"}, "linux-x64"); err != nil {
		t.Fatalf("explicit extraction metadata repair rejected: %v", err)
	}
	for _, args := range [][]string{
		{"verify", "go", "--repair-extraction-metadata"},
		{"plan", "go", "--repair-extraction-metadata"},
		{"env", "--repair-extraction-metadata"},
		{"install", "--repair-extraction-metadata"},
		{"install", "all", "--repair-extraction-metadata"},
		{"install", "--capability", "go", "--repair-extraction-metadata"},
		{"install", "go", "1.27.1", "--repair-extraction-metadata"},
		{"install", "go", "--repair-extraction-metadata", "--repair-extraction-metadata"},
	} {
		if _, err := ParseCommand(args, "linux-x64"); err == nil {
			t.Fatalf("invalid repair accepted: %v", args)
		}
	}
}

func TestFrozenFlutterFreshInstallGrammar(t *testing.T) {
	valid := []string{"install", "flutter", "--root", "flutter=/owned path/flutter", "--fresh-frozen-flutter", "--elevation=never"}
	if _, err := ParseCommand(valid, "linux-x64"); err != nil {
		t.Fatalf("explicit frozen fresh installation rejected: %v", err)
	}
	for _, args := range [][]string{
		{"verify", "flutter", "--fresh-frozen-flutter"},
		{"plan", "flutter", "--fresh-frozen-flutter"},
		{"env", "--fresh-frozen-flutter"},
		{"help", "--fresh-frozen-flutter"},
		{"install", "flutter", "--root", "flutter=/sdk", "--fresh-frozen-flutter"},
		{"install", "flutter", "--root", "flutter=/sdk", "--fresh-frozen-flutter", "--elevation=allow"},
		{"install", "flutter", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "flutter", "--root", "flutter=relative", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "all", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "--capability", "flutter", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "dart", "--root", "flutter=/sdk", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "go", "--root", "go=/sdk", "--fresh-frozen-flutter", "--elevation=never"},
		{"install", "flutter", "3.47.4", "--root", "flutter=/sdk", "--fresh-frozen-flutter", "--elevation=never"},
		append(append([]string{}, valid...), "--fresh-frozen-flutter"),
		append(append([]string{}, valid...), "--repair-extraction-metadata"),
		append(append([]string{}, valid...), "--root", "go=/other"),
		append(append([]string{}, valid...), "--root", "flutter=/sdk"),
		append(append([]string{}, valid...), "--elevation=never"),
	} {
		if _, err := ParseCommand(args, "linux-x64"); err == nil {
			t.Fatalf("invalid frozen installation accepted: %v", args)
		}
	}
	for _, platform := range []string{"linux-arm64", "macos-arm64", "macos-x64", "windows-x64", "windows-arm64"} {
		if _, err := ParseCommand(valid, platform); err == nil {
			t.Fatalf("frozen installation accepted on %s", platform)
		}
	}
}

func TestRootSyntaxPrecedesTargetAvailability(t *testing.T) {
	for _, target := range []string{"linux-s390x", "unknown", "darwin", ""} {
		request, err := ParseCommand([]string{"install", "go", "--root", "go=/sdk//go/."}, target)
		if err != nil || request.Roots["go"] != "/sdk/go" {
			t.Errorf("syntax-only target %q: roots=%v err=%v", target, request.Roots, err)
		}
	}
}

func TestTargetRootGrammarAndNativeCleaning(t *testing.T) {
	for _, row := range []struct{ target, unit, path, want, diagnostic string }{
		{"windows", "go", `C:\SDK\go`, filepath.Clean(`C:\SDK\go`), ""},
		{"windows-s390x", "go", `z:/SDK//go/.`, filepath.Clean(`z:/SDK//go/.`), ""},
		{"windows-x64", "go", `\\server\share\go`, filepath.Clean(`\\server\share\go`), ""},
		{"windows-x64", "go", `1:\SDK`, filepath.Clean(`1:\SDK`), ""},
		{"windows-x64", "go", `C:SDK`, "", "must be absolute"},
		{"windows-x64", "go", `/SDK`, "", "must be absolute"},
		{"windows-x64", "go", `C:\SDK\..\go`, "", "must not contain .."},
		{"windows-x64", "go", `C:\SDK;$x`, "", "unsafe characters"},
		{"windows-x64", "flutter", `C:\SDK\flutter-3.47_4`, filepath.Clean(`C:\SDK\flutter-3.47_4`), ""},
		{"windows-x64", "flutter", `C:\ABCDEFGHIJKLMNOPQRSTUVWXYZ\abcdefghijklmnopqrstuvwxyz\0123456789\.-_`, filepath.Clean(`C:\ABCDEFGHIJKLMNOPQRSTUVWXYZ\abcdefghijklmnopqrstuvwxyz\0123456789\.-_`), ""},
		{"windows-x64", "flutter", `C:\SDK(1)\flutter`, "", "only ASCII"},
		{"windows-x64", "flutter", `C:\café\flutter`, "", "only ASCII"},
		{"windows-x64", "flutter", `C:\SDK path\flutter`, "", "only ASCII"},
		{"windows-x64", "flutter", `\\server\share\flutter`, "", "only ASCII"},
		{"linux-s390x", "go", `/sdk:go`, "", "unsafe characters"},
		{"linux-s390x", "go", `C:\SDK`, "", "must be absolute"},
		{"macos-arm64", "flutter", `/SDK path//flutter/.`, "/SDK path/flutter", ""},
		{"windows-x64", "dart", `relative`, "", "must be absolute"},
		{"linux-x64", "bad unit", `relative`, "", "unknown install unit"},
	} {
		t.Run(row.target+"/"+row.unit+"/"+row.path, func(t *testing.T) {
			root, err := parseRoot(row.unit+"="+row.path, row.target)
			if row.diagnostic != "" {
				if err == nil || !strings.Contains(err.Error(), row.diagnostic) {
					t.Fatalf("root=%+v err=%v; want %s", root, err, row.diagnostic)
				}
			} else if err != nil || root.Path != row.want || root.InstallUnit != row.unit {
				t.Fatalf("root=%+v err=%v; want %q", root, err, row.want)
			}
		})
	}
	for _, target := range []string{"windows", "windows-x64", "linux-s390x"} {
		for _, value := range []string{"/sdk\n", "C:\\sdk\r", "\\\\server\x00"} {
			if absolutePath(value, target) {
				t.Errorf("control character accepted: %q on %s", value, target)
			}
		}
	}
}
