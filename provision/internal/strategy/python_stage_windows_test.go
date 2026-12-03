package strategy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"golang.org/x/sys/windows"
)

func TestPythonStageRemovesOnlyExactMinorAlias(t *testing.T) {
	for _, kind := range []string{"expected", "directory", "foreign", "dangling", "symlink", "unstaged"} {
		t.Run(kind, func(t *testing.T) {
			cat, err := catalog.Load(filepath.Join(repoRoot(t), "provision", "catalog.json"))
			if err != nil {
				t.Fatal(err)
			}
			p := newTestProduction(cat, testLayout(t))
			p.stagingManaged = kind != "unstaged"
			pkg := cat.Packages["python"]
			root := mustEnvironmentRoot(t, p, pkg, "windows-x64", nil)
			version := packageVersion(pkg, "windows-x64")
			installation := filepath.Join(root, "cpython-"+version+"-windows-x86_64-none")
			python := filepath.Join(installation, "python.exe")
			minor := strings.Join(strings.Split(version, ".")[:2], ".")
			alias := filepath.Join(root, "cpython-"+minor+"-windows-x86_64-none")
			outside := filepath.Join(t.TempDir(), "user Python")
			writeEnvironmentExecutableBytes(t, filepath.Join(outside, "personal.txt"), []byte("user data"))
			outsideAlias := filepath.Join(filepath.Dir(outside), "user alias")
			createPythonTestJunction(t, outsideAlias, outside)
			uv := mustEnvironmentRoot(t, p, cat.Packages["uv"], "windows-x64", nil)
			writeEnvironmentExecutable(t, filepath.Join(uv, "uv.exe"))
			p.Run = func(_ string, args, _ []string) (CommandResult, error) {
				if containsArg(args, "install") {
					writeEnvironmentExecutableBytes(t, python, []byte("pinned interpreter"))
					switch kind {
					case "directory":
						writeEnvironmentExecutableBytes(t, filepath.Join(alias, "personal.txt"), []byte("user alias data"))
					case "foreign":
						createPythonTestJunction(t, alias, outside)
					case "dangling":
						createPythonTestJunction(t, alias, filepath.Join(outside, "missing"))
					case "symlink":
						if err := os.Symlink(installation, alias); err != nil {
							t.Fatal(err)
						}
					default:
						createPythonTestJunction(t, alias, installation)
					}
					return CommandResult{}, nil
				}
				body, err := json.Marshal([]map[string]string{{"version": version, "implementation": "cpython", "path": python}})
				return CommandResult{Stdout: string(body)}, err
			}
			err = p.installPython(pkg, "windows-x64", nil)
			if kind == "expected" || kind == "unstaged" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("unexpected minor alias was accepted")
			}
			if kind == "expected" {
				if _, err := os.Lstat(alias); !os.IsNotExist(err) {
					t.Fatalf("minor alias survived staged normalization: %v", err)
				}
				if _, err := ownershipSnapshot(root); err != nil {
					t.Fatalf("normalized Python stage cannot be owned: %v", err)
				}
			} else if _, err := os.Lstat(alias); err != nil {
				t.Fatalf("unexpected or unstaged alias was removed: %v", err)
			}
			for name, want := range map[string]string{python: "pinned interpreter", filepath.Join(outside, "personal.txt"): "user data"} {
				if body, err := os.ReadFile(name); err != nil || string(body) != want {
					t.Fatalf("payload changed at %s: %q, %v", name, body, err)
				}
			}
			if _, err := os.Lstat(outsideAlias); err != nil {
				t.Fatalf("outside alias changed: %v", err)
			}
			if kind == "directory" {
				if body, err := os.ReadFile(filepath.Join(alias, "personal.txt")); err != nil || string(body) != "user alias data" {
					t.Fatalf("physical alias directory changed: %q, %v", body, err)
				}
			}
		})
	}
}

func TestPythonStageAliasCaptureRejectsSubstitution(t *testing.T) {
	path := t.TempDir()
	target := filepath.Join(path, "pinned Python")
	writeEnvironmentExecutableBytes(t, filepath.Join(target, "python.exe"), []byte("pinned interpreter"))
	alias := filepath.Join(path, "minor alias")
	createPythonTestJunction(t, alias, target)
	root, err := physicalDirectory(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	expected, err := root.Lstat(filepath.Base(alias))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(alias, alias+"-original"); err != nil {
		t.Fatal(err)
	}
	createPythonTestJunction(t, alias, target)
	file, err := capturePythonMinorAlias(root, filepath.Base(alias), target, expected)
	if err == nil {
		file.Close()
		t.Fatal("substituted same-target junction was captured for deletion")
	}
	for _, name := range []string{alias, alias + "-original"} {
		if _, err := os.Lstat(name); err != nil {
			t.Fatalf("substitution changed %s: %v", name, err)
		}
	}
}

func TestPythonStageAliasCapturePreservesRetargetedJunction(t *testing.T) {
	path := t.TempDir()
	target, outside := filepath.Join(path, "pinned Python"), filepath.Join(t.TempDir(), "user Python")
	writeEnvironmentExecutableBytes(t, filepath.Join(target, "python.exe"), []byte("pinned interpreter"))
	writeEnvironmentExecutableBytes(t, filepath.Join(outside, "personal.txt"), []byte("user data"))
	alias, foreign := filepath.Join(path, "minor alias"), filepath.Join(path, "foreign alias")
	createPythonTestJunction(t, alias, target)
	createPythonTestJunction(t, foreign, outside)
	originalData := readPythonTestReparse(t, alias)
	foreignData := readPythonTestReparse(t, foreign)
	if err := setPythonTestReparse(alias, windows.GENERIC_WRITE, foreignData); err != nil {
		t.Fatalf("uncaptured junction could not be retargeted: %v", err)
	}
	if err := setPythonTestReparse(alias, windows.GENERIC_WRITE, originalData); err != nil {
		t.Fatal(err)
	}
	root, err := physicalDirectory(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	expected, err := root.Lstat(filepath.Base(alias))
	if err != nil {
		t.Fatal(err)
	}
	file, err := capturePythonMinorAlias(root, filepath.Base(alias), target, expected)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Rename(alias, alias+"-substituted"); err == nil {
		t.Fatal("captured junction was renamed")
	}
	if err := setPythonTestReparse(alias, windows.GENERIC_WRITE, foreignData); err == nil {
		t.Fatal("captured junction allowed ordinary write access")
	}
	if err := setPythonTestReparse(alias, windows.FILE_WRITE_ATTRIBUTES, foreignData); err != nil {
		t.Fatalf("attribute retarget fixture did not execute: %v", err)
	}
	if err := removeCapturedPythonMinorAlias(file, target); err == nil {
		t.Fatal("retargeted captured junction was accepted for deletion")
	}
	actual, err := pythonJunctionTarget(file)
	if err != nil || actual != `\??\`+outside {
		t.Fatalf("retargeted junction was not preserved: %q, %v", actual, err)
	}
	if current, err := root.Lstat(filepath.Base(alias)); err != nil || !os.SameFile(expected, current) {
		t.Fatalf("retargeted alias identity changed: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(outside, "personal.txt")); err != nil || string(body) != "user data" {
		t.Fatalf("outside data changed: %q, %v", body, err)
	}
}

func readPythonTestReparse(t *testing.T, path string) []byte {
	t.Helper()
	encoded, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(encoded, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	data := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var size uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &data[0], uint32(len(data)), &size, nil); err != nil {
		t.Fatal(err)
	}
	return data[:size]
}

func setPythonTestReparse(path string, access uint32, data []byte) error {
	encoded, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(encoded, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var size uint32
	return windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &size, nil)
}

func createPythonTestJunction(t *testing.T, alias, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", alias, target)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create junction: %s: %v", strings.TrimSpace(string(output)), err)
	}
}
