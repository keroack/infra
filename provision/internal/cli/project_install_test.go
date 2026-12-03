package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/engine"
)

func projectInstallRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".keroack"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := "[project]\nschema = 1\nname = \"install-test\"\n[project.tools]\nlight = \"go rsync sqlite3\"\n"
	if err := errors.Join(os.WriteFile(filepath.Join(root, ".keroack", "project.toml"), []byte(marker), 0o644),
		os.WriteFile(filepath.Join(root, "pytest.ini"), []byte("[pytest]\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestProjectInstallArgumentsUseDefaultsWithoutChangingExplicitArgv(t *testing.T) {
	root := projectInstallRoot(t)
	defaults := []string{"install"}
	for _, capability := range []string{"bash", "direnv", "gh", "git", "go", "jq", "node", "pwsh", "python", "ripgrep", "rsync", "sqlite3", "uv"} {
		defaults = append(defaults, "--capability", capability)
	}
	for _, test := range []struct {
		name string
		args []string
		want []string
	}{
		{"defaults", nil, defaults},
		{"default options", []string{"--elevation=never", "--root", "jq=/chosen path"}, append(slices.Clone(defaults), "--elevation=never", "--root", "jq=/chosen path")},
		{"package", []string{"jq", "--root", "jq=/chosen '\"path\\", "1.8.1"}, []string{"install", "jq", "--root", "jq=/chosen '\"path\\", "1.8.1"}},
		{"capabilities", []string{"--capability=jq", "--capability", "go", "--elevation", "allow"}, []string{"install", "--capability=jq", "--capability", "go", "--elevation", "allow"}},
		{"all", []string{"all"}, []string{"install", "all"}},
		{"repair", []string{"jq", "--root=jq=/chosen", "--repair-extraction-metadata"}, []string{"install", "jq", "--root=jq=/chosen", "--repair-extraction-metadata"}},
		{"frozen", []string{"flutter", "--root", "flutter=/chosen", "--fresh-frozen-flutter", "--elevation=never"}, []string{"install", "flutter", "--root", "flutter=/chosen", "--fresh-frozen-flutter", "--elevation=never"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := append([]string{"project", "install-args", "--root", root, "--"}, test.args...)
			status := RunWith(args, &stdout, &stderr, Options{RepositoryRoot: "../../..", GOOS: "linux", GOARCH: "amd64"})
			want := strings.Join(test.want, "\x00") + "\x00"
			if status != 0 || stdout.String() != want {
				t.Fatalf("status=%d output=%q want=%q stderr=%s", status, stdout.String(), want, &stderr)
			}
		})
	}
}

func TestProjectInstallArgumentsUseLinuxHeavyToolsOnlyOnLinux(t *testing.T) {
	root := projectInstallRoot(t)
	marker := "[project]\nschema = 1\nname = \"install-test\"\nmodes = [\"heavy\"]\n[project.tools]\nheavy = \"jq\"\nheavy-linux = \"strace\"\n"
	if err := os.WriteFile(filepath.Join(root, ".keroack", "project.toml"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"linux", "darwin", "windows"} {
		t.Run(host, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			options := testOptions(t, engine.NewRecordingRuntime())
			options.GOOS = host
			args := []string{"project", "install-args", "--root", root, "--"}
			if status := RunWith(args, &stdout, &stderr, options); status != 0 {
				t.Fatalf("implicit setup status=%d: %s", status, &stderr)
			}
			if got, want := strings.Contains(stdout.String(), "\x00strace\x00"), host == "linux"; got != want ||
				!strings.Contains(stdout.String(), "\x00jq\x00") {
				t.Fatalf("unexpected implicit setup argv: %q", stdout.String())
			}
			if host == "linux" {
				return
			}
			for _, tool := range []string{"strace", "cloud-init"} {
				stderr.Reset()
				if status := RunWith([]string{"install", "--capability", tool}, io.Discard, &stderr, options); status == 0 ||
					!strings.Contains(stderr.String(), "unavailable") {
					t.Errorf("explicit %s: status=%d stderr=%s", tool, status, &stderr)
				}
			}
		})
	}
}

func TestProjectInstallArgumentsRejectInvalidGrammarWithoutPartialOutput(t *testing.T) {
	root := projectInstallRoot(t)
	for _, args := range [][]string{
		{"--elevation", "automatic"}, {"--capability"}, {"--unknown"},
		{"jq", "--root", "jq=relative"}, {"--capability", ""},
		{"--root", "jq=/first", "--root", "jq=/second"},
		{"--root", "jq=/first", "--root", "go=/first/nested"},
		{"--format=json"}, {"jq", "--capability=go"}, {"jq", "", "extra"},
		{"--repair-extraction-metadata"}, {"--fresh-frozen-flutter"},
	} {
		var stdout, stderr bytes.Buffer
		command := append([]string{"project", "install-args", "--root", root, "--"}, args...)
		status := RunWith(command, &stdout, &stderr, Options{RepositoryRoot: "../../..", GOOS: "linux", GOARCH: "amd64"})
		_, nativeErr := ParseCommand(append([]string{"install"}, args...), "linux-x64")
		if nativeErr == nil || status == 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), nativeErr.Error()) {
			t.Errorf("%v: status=%d output=%q stderr=%s native error=%v", args, status, stdout.String(), &stderr, nativeErr)
		}
	}
}

func TestProjectInstallArgumentsKeepNativeSelectionAndRootValidation(t *testing.T) {
	root := projectInstallRoot(t)
	for _, selection := range [][]string{
		{"--capability=unknown"}, {"unknown-package"}, {"jq", "--root", "go=/unselected"},
		{"jq", "0.0.0"}, {"jq", "--root", "jq=/chosen"},
	} {
		var stdout, stderr bytes.Buffer
		options := Options{RepositoryRoot: "../../..", GOOS: "linux", GOARCH: "amd64", Runtime: engine.NewRecordingRuntime()}
		args := append([]string{"project", "install-args", "--root", root, "--"}, selection...)
		if status := RunWith(args, &stdout, &stderr, options); status != 0 {
			t.Fatalf("argv: %v: status=%d stderr=%s", selection, status, &stderr)
		}
		forwarded := strings.Split(strings.TrimSuffix(stdout.String(), "\x00"), "\x00")
		stdout.Reset()
		status := RunWith(forwarded, &stdout, &stderr, options)
		runtime := options.Runtime.(*engine.RecordingRuntime)
		if selection[0] == "jq" && slices.Contains(selection, "jq=/chosen") {
			if status != 0 || len(runtime.Installs) != 1 || (len(runtime.SeenRoots) == 0 || runtime.SeenRoots[0]["jq"] != "/chosen") {
				t.Fatalf("requested root lost: status=%d runtime=%+v stderr=%s", status, runtime, &stderr)
			}
		} else if status == 0 || len(runtime.Installs) != 0 || len(runtime.Probes) != 0 {
			t.Fatalf("invalid selection reached runtime: %v status=%d runtime=%+v stderr=%s", selection, status, runtime, &stderr)
		}
	}
}

func TestProjectInstallArgumentsRequireAValidProjectAndSeparator(t *testing.T) {
	root := projectInstallRoot(t)
	if status, out, _ := runProjectVerb(t, "help"); status != 0 || !strings.Contains(out, "project install-args --root DIR --") {
		t.Fatalf("missing install-args usage: status=%d output=%q", status, out)
	}
	for _, args := range [][]string{
		{"install-args"}, {"install-args", "--root", root},
		{"install-args", "--root", root, "--execution", "host", "--"},
	} {
		if status, out, _ := runProjectVerb(t, args...); status == 0 || out != "" {
			t.Fatalf("invalid operation accepted: %v status=%d output=%q", args, status, out)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".keroack", "project.toml"), []byte("invalid marker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, out, _ := runProjectVerb(t, "install-args", "--root", root, "--", "jq"); status == 0 || out != "" {
		t.Fatalf("invalid project accepted: status=%d output=%q", status, out)
	}
}
