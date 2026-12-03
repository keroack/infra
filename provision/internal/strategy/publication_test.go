package strategy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/win32"
)

func TestWindowsBashProfileResolvesPublishedPaths(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires native Git Bash path conversion")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("Git Bash unavailable")
	}
	dir := t.TempDir()
	first := filepath.Join(dir, "first root's", "bin")
	second := filepath.Join(dir, "second root", "bin")
	for index, root := range []string{first, second} {
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		value := []string{"first", "second"}[index]
		if err := os.WriteFile(filepath.Join(root, "keroack-profile-probe"), []byte("#!/bin/bash\nprintf '%s\\n' "+shellQuote(value)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	variables := [][2]string{{"JAVA_HOME", filepath.Join(dir, "JDK root's")}, {"KEROACK_SCALAR", `literal C:\value $PATH 'quoted'`}}
	paths := []string{first, second, `Z:\custom root's\bin`, `\\example.invalid\share\root's`}
	publisher := DefaultPublisher{Layout: Layout{
		PlatformOS: "windows",
		Profiles: []ShellProfile{
			{Path: filepath.Join(dir, "profile.bash"), Shell: ShellBash},
			{Path: filepath.Join(dir, "profile.ps1"), Shell: ShellPowerShell},
		},
	}}
	request := PublicationRequest{Owner: "probe", Variables: variables, PathEntries: paths, Hook: Hook{Bash: "keroack-profile-probe"}}
	files, err := publisher.prepareFiles(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || !bytes.Equal(files[1].after, renderPowerShellBlock(request.Owner, variables, paths, "")) {
		t.Fatal("Windows Bash rendering changed PowerShell publication")
	}
	script := "set -euo pipefail\nexport PATH='/usr/bin:/bin:/inherited root'\n"
	script += "expected=\"$(/usr/bin/cygpath -u -p -- " + shellQuote(strings.Join(paths, ";")) + "):$PATH\"\n"
	script += string(files[0].after)
	script += `[[ "$PATH" == "$expected" ]]` + "\n"
	script += `[[ ! -v _keroack_profile_path ]]` + "\n"
	script += `[[ "$(command -v keroack-profile-probe)" -ef ` + shellQuote(filepath.Join(first, "keroack-profile-probe")) + " ]]\n"
	for _, pair := range variables {
		script += `[[ "$` + pair[0] + `" == ` + shellQuote(pair[1]) + " ]]\n"
	}
	script += "keroack-profile-probe\n"
	command := exec.Command(bash, "--noprofile", "--norc", "-s")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil || strings.ReplaceAll(string(output), "\r\n", "\n") != "first\nfirst\n" {
		t.Fatalf("Git Bash publication failed: %v\n%s", err, output)
	}
}

func TestWindowsBashProfilePreservesPathOnConversionFailure(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("Bash unavailable")
	}
	script := "set -euo pipefail\nexport PATH='/inherited root:/usr/bin'\nfunction /usr/bin/cygpath() { return 19; }\n"
	script += string(renderProfileBlock("probe", nil, []string{`C:\managed root's\bin`}, "", true))
	script += "[[ $PATH == '/inherited root:/usr/bin' ]]\n[[ ! -v _keroack_profile_path ]]\n"
	command := exec.Command(bash, "--noprofile", "--norc", "-s")
	command.Stdin = strings.NewReader(script)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("failed conversion changed PATH: %v\n%s", err, output)
	}
}

func TestPublisherWritesEachShellsOwnHook(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bashProfile := filepath.Join(dir, ".bashrc")
	zshProfile := filepath.Join(dir, ".zshrc")
	publisher := DefaultPublisher{
		Layout: Layout{
			State:      filepath.Join(dir, "state"),
			PlatformOS: "linux",
			Profiles: []ShellProfile{
				{Path: bashProfile, Shell: ShellBash},
				{Path: zshProfile, Shell: ShellZsh},
			},
		},
	}
	err := publisher.Publish(PublicationRequest{
		Owner: "direnv",
		Hook: Hook{
			Bash: `eval "$(/managed/direnv hook bash)"`,
			Zsh:  `eval "$(/managed/direnv hook zsh)"`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bash := readText(t, bashProfile)
	zsh := readText(t, zshProfile)
	if !strings.Contains(bash, "hook bash") || strings.Contains(bash, "hook zsh") {
		t.Fatalf("bash profile has the wrong hook:\n%s", bash)
	}
	if !strings.Contains(zsh, "hook zsh") || strings.Contains(zsh, "hook bash") {
		t.Fatalf("zsh profile has the wrong hook:\n%s", zsh)
	}
}

// Two Infra versions publishing one owner into the same profile leave the block another
// version wrote; setup re-owns it and keeps what preceded its first publication.
func TestPublisherReownsItsDriftedBlock(t *testing.T) {
	t.Parallel()
	const begin, end = "# >>> keroack rust >>>\n", "# <<< keroack rust <<<\n"
	older := begin + "export PATH='/roots/older/rust':\"$PATH\"\n" + end
	for drift, edit := range map[string]func(block string) string{
		"rewritten": func(block string) string { return strings.ReplaceAll(block, "/roots/first/", "/roots/other/") },
		"removed":   func(string) string { return "" },
	} {
		t.Run(drift, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			profile := filepath.Join(dir, ".bashrc")
			if err := os.WriteFile(profile, []byte("# user line\n"+older), 0o644); err != nil {
				t.Fatal(err)
			}
			publisher := DefaultPublisher{Layout: Layout{State: filepath.Join(dir, "state"), PlatformOS: "linux",
				Profiles: []ShellProfile{{Path: profile, Shell: ShellBash}}}}
			publish := func(root string) error {
				return publisher.Publish(PublicationRequest{Owner: "rust", PathEntries: []string{root}})
			}
			if err := publish("/roots/first/rust"); err != nil {
				t.Fatal(err)
			}
			published := readText(t, profile)
			start, stop := strings.Index(published, begin), strings.Index(published, end)+len(end)
			if err := os.WriteFile(profile, []byte(published[:start]+edit(published[start:stop])+published[stop:]), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := publish("/roots/next/rust"); err != nil {
				t.Fatalf("setup refused its own %s block: %v", drift, err)
			}
			got := readText(t, profile)
			start, stop = strings.Index(got, begin), strings.Index(got, end)+len(end)
			if !strings.HasPrefix(got, "# user line\n") || strings.Count(got, begin) != 1 || !strings.Contains(got, "/roots/next/rust") ||
				strings.Contains(got, "/roots/first/") || strings.Contains(got, "/roots/other/") {
				t.Fatalf("the block was not re-owned:\n%s", got)
			}
			record, _, _, err := publisher.readPublicationOwnership("rust")
			if err != nil {
				t.Fatal(err)
			}
			if len(record.Profiles) != 1 || string(record.Profiles[0].Before) != older || string(record.Profiles[0].After) != got[start:stop] {
				t.Fatalf("re-owning recorded %+v", record.Profiles)
			}
			// Retiring the block after the same drift puts back what preceded Infra's block in
			// its place, and nothing where the block is gone.
			if err := os.WriteFile(profile, []byte(got[:start]+edit(got[start:stop])+got[stop:]), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := publisher.Retract(PublicationRequest{Owner: "rust"}); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"rewritten": "# user line\n" + older, "removed": "# user line\n"}[drift]
			if retired := readText(t, profile); retired != want {
				t.Fatalf("retirement left %q, want %q", retired, want)
			}
		})
	}
}

func TestPublisherRejectsMalformedOwnerBlockBeforeWriting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	if err := os.WriteFile(first, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("# >>> keroack tool >>>\nunterminated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	publisher := DefaultPublisher{Layout: Layout{
		State: filepath.Join(dir, "state"),
		Profiles: []ShellProfile{
			{Path: first, Shell: ShellBash},
			{Path: second, Shell: ShellZsh},
		},
	}}
	err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}})
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("expected malformed owner block error, got %v", err)
	}
	if got := readText(t, first); got != "original\n" {
		t.Fatalf("preflight partially wrote the first profile: %q", got)
	}
}

func TestPublisherRejectsSymlinkAncestorBeforeWriting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	physical := filepath.Join(dir, "physical")
	if err := os.Mkdir(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "linked")
	if err := os.Symlink(physical, linked); err != nil {
		t.Skip("symlinks unavailable")
	}
	publisher := DefaultPublisher{Layout: Layout{
		State:    filepath.Join(dir, "state"),
		Profiles: []ShellProfile{{Path: filepath.Join(linked, ".bashrc"), Shell: ShellBash}},
	}}
	err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}})
	if err == nil || !strings.Contains(err.Error(), "physical directory") {
		t.Fatalf("expected symlink ancestor refusal, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(physical, ".bashrc")); !os.IsNotExist(err) {
		t.Fatalf("publication wrote through the symlink: %v", err)
	}
}

func TestPublisherAllowsTrustedDirectoryBelowSymlinkedSystemAncestor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	physicalRoot := filepath.Join(dir, "physical")
	trusted := filepath.Join(physicalRoot, "trusted")
	if err := os.MkdirAll(trusted, 0o755); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(dir, "system-link")
	if err := os.Symlink(physicalRoot, linkedRoot); err != nil {
		t.Skip("symlinks unavailable")
	}
	profile := filepath.Join(linkedRoot, "trusted", ".bashrc")
	publisher := DefaultPublisher{Layout: Layout{
		State:    filepath.Join(dir, "state"),
		Profiles: []ShellProfile{{Path: profile, Shell: ShellBash}},
	}}
	if err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, profile); !strings.Contains(got, "/managed/bin") {
		t.Fatalf("profile was not published: %q", got)
	}
}

func TestPublisherRollsBackFilesAndWindowsEnvironment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.ps1")
	if err := os.WriteFile(profile, []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config", "profile.ps1")
	store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{
		"Existing": {Value: "before", Kind: win32.RegistryString, Exists: true},
		"Path":     {Value: `C:\\Windows`, Kind: win32.RegistryExpandString, Exists: true},
	})
	publisher := DefaultPublisher{
		Layout: Layout{
			State:      filepath.Join(dir, "state"),
			PlatformOS: "windows",
			Profiles:   []ShellProfile{{Path: profile, Shell: ShellPowerShell}, {Path: config, Shell: ShellPowerShell}},
		},
		userEnvironment: store,
		beforeCommit: func(kind, target string, index int) error {
			if kind == "registry" && strings.EqualFold(target, "New") {
				value, _ := store.Get("Path")
				if !strings.HasPrefix(value.Value, "C:") || !strings.Contains(value.Value, "Managed") {
					t.Fatal("failure injection did not follow Path publication")
				}
				return errors.New("injected registry failure")
			}
			return nil
		},
	}
	err := publisher.Publish(PublicationRequest{
		Owner:       "direnv",
		Variables:   [][2]string{{"Path", ""}, {"Existing", "after"}, {"New", "value"}},
		PathEntries: []string{`C:\\Managed`},
		Hook:        Hook{PowerShell: "# hook"},
	})
	if err == nil || !strings.Contains(err.Error(), "injected registry failure") {
		t.Fatalf("expected injected failure, got %v", err)
	}
	if got := readText(t, profile); got != "original\n" {
		t.Fatalf("profile was not rolled back: %q", got)
	}
	info, err := os.Stat(profile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("profile mode was not restored: %o", info.Mode().Perm())
	}
	if _, err := os.Lstat(config); !os.IsNotExist(err) {
		t.Fatalf("created config was not rolled back: %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(config)); !os.IsNotExist(err) {
		t.Fatalf("created config directory was not rolled back: %v", err)
	}
	assertEnvironmentValue(t, store, "Existing", win32.EnvironmentValue{Value: "before", Kind: win32.RegistryString, Exists: true})
	assertEnvironmentValue(t, store, "Path", win32.EnvironmentValue{Value: `C:\\Windows`, Kind: win32.RegistryExpandString, Exists: true})
}

func TestPublisherPreservesConcurrentEditDuringRollback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	if err := os.WriteFile(first, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	publisher := DefaultPublisher{
		Layout: Layout{
			State: filepath.Join(dir, "state"),
			Profiles: []ShellProfile{
				{Path: first, Shell: ShellBash},
				{Path: second, Shell: ShellZsh},
			},
		},
		beforeCommit: func(kind, target string, index int) error {
			if target != second {
				return nil
			}
			if err := os.WriteFile(first, []byte("concurrent\n"), 0o644); err != nil {
				return err
			}
			return errors.New("injected second-file failure")
		},
	}
	err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}})
	if err == nil || !strings.Contains(err.Error(), "preserved a concurrent edit") {
		t.Fatalf("expected rollback conflict, got %v", err)
	}
	if got := readText(t, first); got != "concurrent\n" {
		t.Fatalf("concurrent edit was overwritten: %q", got)
	}
	if got := readText(t, second); got != "original\n" {
		t.Fatalf("uncommitted second profile changed: %q", got)
	}
	// The retained authority re-owns the block the concurrent edit removed, after that edit.
	publisher.beforeCommit = nil
	if err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{first, second} {
		if got := readText(t, path); !strings.Contains(got, "/managed/bin") || strings.Count(got, "# >>> keroack tool >>>") != 1 {
			t.Fatalf("%s was not re-owned: %q", path, got)
		}
	}
	if got := readText(t, first); !strings.HasPrefix(got, "concurrent\n") {
		t.Fatalf("the concurrent edit was lost: %q", got)
	}
}

func TestPublisherDoesNotAdoptEditAfterFileReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile")
	if err := os.WriteFile(profile, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	publisher := DefaultPublisher{
		Layout: Layout{
			State:    filepath.Join(dir, "state"),
			Profiles: []ShellProfile{{Path: profile, Shell: ShellBash}},
		},
		afterFileReplace: func(path string) error {
			return os.WriteFile(path, []byte("concurrent\n"), 0o644)
		},
	}
	err := publisher.Publish(PublicationRequest{Owner: "tool", PathEntries: []string{"/managed/bin"}})
	if err == nil || !strings.Contains(err.Error(), "changed during commit") || !strings.Contains(err.Error(), "preserved a concurrent edit") {
		t.Fatalf("expected commit and rollback conflicts, got %v", err)
	}
	if got := readText(t, profile); got != "concurrent\n" {
		t.Fatalf("concurrent edit was overwritten: %q", got)
	}
}

func TestPublisherUsesOnePathSnapshot(t *testing.T) {
	t.Parallel()
	original := win32.EnvironmentValue{Value: "C:/original/", Kind: win32.RegistryExpandString, Exists: true}
	concurrent := win32.EnvironmentValue{Value: "C:/concurrent/;;", Kind: win32.RegistryExpandString, Exists: true}
	store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": original})
	reads := 0
	store.afterGet = func(name string, value win32.EnvironmentValue) {
		if strings.EqualFold(name, "Path") {
			reads++
			if reads == 1 {
				store.values["path"] = concurrent
			}
		}
	}
	publisher := DefaultPublisher{
		Layout:          Layout{State: filepath.Join(t.TempDir(), "state"), PlatformOS: "windows"},
		userEnvironment: store,
	}
	err := publisher.Publish(PublicationRequest{Owner: "direnv", PathEntries: []string{"C:/managed"}})
	if err == nil || !strings.Contains(err.Error(), "changed before commit") {
		t.Fatalf("concurrent Path was not rejected: %v", err)
	}
	assertEnvironmentValue(t, store, "Path", concurrent)
}

func TestPublisherPreservesConcurrentRegistryEditDuringRollback(t *testing.T) {
	t.Parallel()
	concurrent := win32.EnvironmentValue{Value: "C:/external/;;", Kind: win32.RegistryExpandString, Exists: true}
	store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{
		"Path": {Value: "C:/original", Kind: win32.RegistryExpandString, Exists: true},
	})
	publisher := DefaultPublisher{
		Layout:          Layout{State: filepath.Join(t.TempDir(), "state"), PlatformOS: "windows"},
		userEnvironment: store,
		beforeCommit: func(kind, target string, index int) error {
			if kind == "registry" && target == "Later" {
				store.values["path"] = concurrent
				return errors.New("injected later failure")
			}
			return nil
		},
	}
	err := publisher.Publish(PublicationRequest{
		Owner: "direnv", Variables: [][2]string{{"Path", ""}, {"Later", "value"}}, PathEntries: []string{"C:/managed"},
	})
	if err == nil || !strings.Contains(err.Error(), "preserved a concurrent user-environment edit") {
		t.Fatalf("registry rollback did not report the conflict: %v", err)
	}
	assertEnvironmentValue(t, store, "Path", concurrent)
	assertEnvironmentValue(t, store, "Later", win32.EnvironmentValue{})
}

func TestPublisherPreservesRecreatedDirectoryDuringRollback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configDirectory := filepath.Join(dir, "new config")
	config := filepath.Join(configDirectory, "profile.ps1")
	moved := filepath.Join(dir, "external move")
	var replacement os.FileInfo
	publisher := DefaultPublisher{
		Layout:          Layout{State: filepath.Join(dir, "state"), PlatformOS: "windows", Profiles: []ShellProfile{{Path: config, Shell: ShellPowerShell}}},
		userEnvironment: newFakeUserEnvironment(nil),
		beforeCommit: func(kind, target string, index int) error {
			if kind != "registry" {
				return nil
			}
			if err := os.Rename(configDirectory, moved); err != nil {
				return err
			}
			if err := os.Mkdir(configDirectory, 0o755); err != nil {
				return err
			}
			directory, err := os.Open(configDirectory)
			if err != nil {
				return err
			}
			replacement, err = directory.Stat()
			if closeErr := directory.Close(); err != nil || closeErr != nil {
				return errors.Join(err, closeErr)
			}
			return errors.New("injected failure after directory replacement")
		},
	}
	err := publisher.Publish(PublicationRequest{
		Owner: "direnv", Variables: [][2]string{{"Later", "value"}},
	})
	if err == nil || !strings.Contains(err.Error(), "concurrently replaced directory") {
		t.Errorf("directory rollback did not report the conflict: %v", err)
	}
	if info, err := os.Lstat(configDirectory); err != nil || !info.IsDir() || replacement == nil || !os.SameFile(info, replacement) {
		t.Fatalf("external directory was removed: %v", err)
	}
	if got := readText(t, filepath.Join(moved, "profile.ps1")); !strings.Contains(got, "# >>> keroack direnv >>>") {
		t.Fatalf("externally moved bytes changed: %q", got)
	}
}

func TestPrependWindowsPathPreservesExistingSpelling(t *testing.T) {
	t.Parallel()
	current := `C:\Windows\;C:\Raw\\;;%USERPROFILE%\bin\`
	got := prependWindowsPath(current, []string{`c:\windows`, `D:\Managed\`})
	want := `D:\Managed\;` + current
	if got != want {
		t.Fatalf("Path %q, want %q", got, want)
	}
}

type fakeUserEnvironment struct {
	values   map[string]win32.EnvironmentValue
	afterGet func(string, win32.EnvironmentValue)
}

func newFakeUserEnvironment(values map[string]win32.EnvironmentValue) *fakeUserEnvironment {
	store := &fakeUserEnvironment{values: map[string]win32.EnvironmentValue{}}
	for name, value := range values {
		store.values[strings.ToLower(name)] = value
	}
	return store
}

func (f *fakeUserEnvironment) Get(name string) (win32.EnvironmentValue, error) {
	value, ok := f.values[strings.ToLower(name)]
	if f.afterGet != nil {
		f.afterGet(name, value)
	}
	if !ok {
		return win32.EnvironmentValue{}, nil
	}
	return value, nil
}

func (f *fakeUserEnvironment) Restore(name string, value win32.EnvironmentValue) error {
	key := strings.ToLower(name)
	if !value.Exists {
		delete(f.values, key)
		return nil
	}
	f.values[key] = value
	return nil
}

func assertEnvironmentValue(t *testing.T, store *fakeUserEnvironment, name string, want win32.EnvironmentValue) {
	t.Helper()
	got, err := store.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s = %#v, want %#v", name, got, want)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPublisherPreservesConcurrentStageEdits(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "in-place", true: "replacement"}[replacement], func(t *testing.T) {
			dir := t.TempDir()
			profile := filepath.Join(dir, ".bashrc")
			if err := os.WriteFile(profile, []byte("original\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var staged string
			publisher := DefaultPublisher{
				Layout: Layout{State: filepath.Join(dir, "state"), Profiles: []ShellProfile{{Path: profile, Shell: ShellBash}}},
				beforeCommit: func(kind, target string, index int) error {
					if target != profile {
						return nil
					}
					ownership := filepath.Join(dir, "state", "publication-ownership", "direnv.json")
					if _, err := os.Stat(ownership); err != nil {
						t.Errorf("profile commit omitted prior durable ownership: %v", err)
						return err
					}
					paths, err := filepath.Glob(filepath.Join(dir, ".keroack-publication-*"))
					if err != nil || len(paths) != 1 {
						t.Fatalf("expected one stage: %v %v", paths, err)
					}
					staged = paths[0]
					if replacement {
						if err := os.Rename(staged, staged+".held"); err != nil {
							t.Fatal(err)
						}
					}
					return os.WriteFile(staged, []byte("foreign stage bytes\n"), 0o600)
				},
			}
			err := publisher.Publish(PublicationRequest{Owner: "direnv", Hook: Hook{Bash: "# intended hook"}})
			if err == nil || !strings.Contains(err.Error(), "stage changed before commit") || !strings.Contains(err.Error(), "preserved a concurrent stage edit") {
				t.Fatalf("expected stage and cleanup conflicts, got %v", err)
			}
			if got := readText(t, profile); got != "original\n" {
				t.Fatalf("original profile changed: %q", got)
			}
			if got := readText(t, staged); got != "foreign stage bytes\n" {
				t.Fatalf("concurrent stage edit lost: %q", got)
			}
		})
	}
}

func TestPublicationReplacesOnlyInsertedWindowsPaths(t *testing.T) {
	dir := t.TempDir()
	baseline := win32.EnvironmentValue{Value: `c:\USER\bin\;C:\Windows;;%TOOLS%`, Kind: win32.RegistryExpandString, Exists: true}
	store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": baseline})
	publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows"}, userEnvironment: store}
	if err := publisher.Publish(PublicationRequest{Owner: "jq", PathEntries: []string{`C:\user\bin`, `C:\jq\1`}}); err != nil {
		t.Fatal(err)
	}
	// A second State layout still publishes to the same user's Registry.
	publisher.Layout.State = filepath.Join(dir, "other-state")
	current, _ := store.Get("Path")
	current.Value += `;C:\added-by-user`
	_ = store.Restore("Path", current)
	if err := publisher.Publish(PublicationRequest{Owner: "jq", PathEntries: []string{`C:\user\bin`, `C:\jq\2`}}); err != nil {
		t.Fatal(err)
	}
	want := baseline
	want.Value = `C:\jq\2;` + baseline.Value + `;C:\added-by-user`
	assertEnvironmentValue(t, store, "Path", want)
}

func TestPublicationRejectsChangedOwnedReferences(t *testing.T) {
	// A changed profile block is Infra's to re-own (TestPublisherReownsItsDriftedBlock).
	for _, target := range []string{"registry", "path-spelling", "path-duplicate", "path-type"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			profile := filepath.Join(dir, "profile.ps1")
			store := newFakeUserEnvironment(nil)
			publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows", Profiles: []ShellProfile{{Path: profile, Shell: ShellPowerShell}}}, userEnvironment: store}
			request := PublicationRequest{Owner: "jq", Variables: [][2]string{{"UV_PYTHON", "first"}}, PathEntries: []string{`C:\jq\1`}}
			if err := publisher.Publish(request); err != nil {
				t.Fatal(err)
			}
			switch target {
			case "registry":
				_ = store.Restore("UV_PYTHON", win32.EnvironmentValue{Value: "user-edit", Kind: win32.RegistryString, Exists: true})
			case "path-spelling", "path-duplicate", "path-type":
				value, _ := store.Get("Path")
				switch target {
				case "path-spelling":
					value.Value = strings.ToLower(value.Value)
				case "path-duplicate":
					value.Value += ";" + value.Value
				case "path-type":
					value.Kind = win32.RegistryExpandString
				}
				_ = store.Restore("Path", value)
			}
			before := readText(t, profile)
			values := map[string]win32.EnvironmentValue{}
			for name, value := range store.values {
				values[name] = value
			}
			request.Variables[0][1] = "second"
			request.PathEntries = []string{`C:\jq\2`}
			if err := publisher.Publish(request); err == nil {
				t.Fatal("changed owned reference was overwritten")
			}
			if readText(t, profile) != before {
				t.Fatal("conflict changed profile")
			}
			for name, value := range values {
				assertEnvironmentValue(t, store, name, value)
			}
		})
	}
}

func TestPublicationRetractsOriginalBaselineAfterVersions(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.ps1")
	if err := os.WriteFile(profile, []byte("user prefix without newline"), 0o600); err != nil {
		t.Fatal(err)
	}
	baselinePath := win32.EnvironmentValue{Value: `c:\Preexisting\;C:\Windows;;%TOOLS%`, Kind: win32.RegistryExpandString, Exists: true}
	baselinePython := win32.EnvironmentValue{Value: "%ORIGINAL%", Kind: win32.RegistryExpandString, Exists: true}
	store := newFakeUserEnvironment(map[string]win32.EnvironmentValue{"Path": baselinePath, "UV_PYTHON": baselinePython})
	publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows", Profiles: []ShellProfile{{Path: profile, Shell: ShellPowerShell}}}, userEnvironment: store}
	request := PublicationRequest{Owner: "python", Variables: [][2]string{{"UV_PYTHON", "first"}, {"UV_PYTHON_INSTALL_DIR", "first-root"}}, PathEntries: []string{`C:\preexisting`, `C:\python\1`}}
	if err := publisher.Publish(request); err != nil {
		t.Fatal(err)
	}
	request.Variables[0][1], request.Variables[1][1] = "second", "second-root"
	request.PathEntries[1] = `C:\python\2`
	if err := publisher.Publish(request); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(profile, 0o640); err != nil {
		t.Fatal(err)
	}
	content := readText(t, profile) + "unrelated suffix\n"
	if err := os.WriteFile(profile, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	current, _ := store.Get("Path")
	current.Value += `;C:\user-added`
	_ = store.Restore("Path", current)
	retractor, ok := any(publisher).(interface {
		Retract(PublicationRequest) error
	})
	if !ok {
		t.Fatal("publisher cannot retract proven ownership")
	}
	if err := retractor.Retract(PublicationRequest{Owner: "python"}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, profile); got != "user prefix without newlineunrelated suffix\n" {
		t.Fatalf("baseline or unrelated content changed: %q", got)
	}
	info, err := os.Stat(profile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("retraction changed user mode: %o", info.Mode().Perm())
	}
	assertEnvironmentValue(t, store, "UV_PYTHON", baselinePython)
	assertEnvironmentValue(t, store, "UV_PYTHON_INSTALL_DIR", win32.EnvironmentValue{})
	baselinePath.Value += `;C:\user-added`
	assertEnvironmentValue(t, store, "Path", baselinePath)
}

func TestPublicationRetractionPreservesConflictsAndRollsBack(t *testing.T) {
	for _, fault := range []string{"superseded", "registry", "commit"} {
		t.Run(fault, func(t *testing.T) {
			dir := t.TempDir()
			profile := filepath.Join(dir, "profile.ps1")
			store := newFakeUserEnvironment(nil)
			publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows", Profiles: []ShellProfile{{Path: profile, Shell: ShellPowerShell}}}, userEnvironment: store}
			request := PublicationRequest{Owner: "python", Variables: [][2]string{{"UV_PYTHON", "owned"}}, PathEntries: []string{`C:\python`}}
			if err := publisher.Publish(request); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "superseded":
				if err := json.Unmarshal([]byte(`{"Identity":{"version":"another"}}`), &request); err != nil {
					t.Fatal(err)
				}
			case "registry":
				_ = store.Restore("UV_PYTHON", win32.EnvironmentValue{Value: "changed", Kind: win32.RegistryString, Exists: true})
			case "commit":
				publisher.beforeCommit = func(kind, target string, _ int) error {
					if kind == "registry" {
						return errors.New("injected retraction failure")
					}
					return nil
				}
			}
			before := readText(t, profile)
			retractor, ok := any(publisher).(interface {
				Retract(PublicationRequest) error
			})
			if !ok {
				t.Fatal("publisher cannot retract proven ownership")
			}
			if err := retractor.Retract(request); err == nil {
				t.Fatal("uncertain retraction succeeded")
			}
			if readText(t, profile) != before {
				t.Fatal("failed retraction changed the profile")
			}
			if fault == "commit" {
				publisher.beforeCommit = nil
				retractor = any(publisher).(interface {
					Retract(PublicationRequest) error
				})
				if err := retractor.Retract(request); err != nil {
					t.Fatalf("rolled-back ownership could not retract: %v", err)
				}
			}
		})
	}
}

func TestPublicationRejectsUncertainOwnership(t *testing.T) {
	for _, body := range []string{`{}`, `{"schema":9,"owner":"jq"}`, `{"schema":1,"owner":"jq","future":true}`} {
		t.Run(body, func(t *testing.T) {
			dir := t.TempDir()
			profile := filepath.Join(dir, "profile")
			publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), Profiles: []ShellProfile{{Path: profile, Shell: ShellPOSIX}}}}
			request := PublicationRequest{Owner: "jq", PathEntries: []string{"/jq/1"}}
			if err := publisher.Publish(request); err != nil {
				t.Fatal(err)
			}
			ownership := filepath.Join(dir, ".local", "state", "keroack", "infra", "publication-ownership", "jq.json")
			if _, err := os.Stat(ownership); err != nil {
				t.Fatalf("successful publication omitted durable ownership: %v", err)
			}
			if err := os.WriteFile(ownership, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			before := readText(t, profile)
			request.PathEntries = []string{"/jq/2"}
			if err := publisher.Publish(request); err == nil {
				t.Fatal("uncertain ownership was replaced")
			}
			if readText(t, profile) != before || readText(t, ownership) != body {
				t.Fatal("uncertain ownership changed publication")
			}
		})
	}
}

func TestPublicationBoundsOwnershipBeforeWriting(t *testing.T) {
	for _, target := range []string{"profiles", "registry", "paths"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			store := newFakeUserEnvironment(nil)
			publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows"}, userEnvironment: store}
			request := PublicationRequest{Owner: "python", PathEntries: []string{`C:\python`}}
			for i := range 33 {
				switch target {
				case "profiles":
					publisher.Layout.Profiles = append(publisher.Layout.Profiles, ShellProfile{Path: filepath.Join(dir, fmt.Sprint("profile", i)), Shell: ShellPowerShell})
				case "registry":
					request.Variables = append(request.Variables, [2]string{fmt.Sprint("NAME", i), "value"})
				case "paths":
				}
			}
			if target == "paths" {
				for i := range 129 {
					request.PathEntries = append(request.PathEntries, fmt.Sprint(`C:\tool`, i))
				}
			}
			if err := publisher.Publish(request); err == nil {
				t.Fatal("publication wrote unbounded ownership")
			}
			if len(store.values) != 0 {
				t.Fatal("rejected publication changed Registry")
			}
			for _, profile := range publisher.Layout.Profiles {
				if _, err := os.Lstat(profile.Path); !os.IsNotExist(err) {
					t.Fatalf("rejected publication wrote a profile: %v", err)
				}
			}
		})
	}
}

func TestPublicationRestoresPreexistingOwnerBlock(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile")
	original := "# user prefix\n# >>> keroack jq >>>\noriginal_activation\n# <<< keroack jq <<<\n# user suffix\n"
	if err := os.WriteFile(profile, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), Profiles: []ShellProfile{{Path: profile, Shell: ShellPOSIX}}}}
	for _, path := range []string{"/jq/1", "/jq/2"} {
		if err := publisher.Publish(PublicationRequest{Owner: "jq", PathEntries: []string{path}}); err != nil {
			t.Fatal(err)
		}
	}
	retractor, ok := any(publisher).(interface {
		Retract(PublicationRequest) error
	})
	if !ok {
		t.Fatal("publisher cannot retract proven ownership")
	}
	if err := retractor.Retract(PublicationRequest{Owner: "jq"}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, profile); got != original {
		t.Fatalf("original user block changed: %q", got)
	}
}

func TestPublicationInterruptedRetractionKeepsAuthority(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile.ps1")
	store := newFakeUserEnvironment(nil)
	publisher := DefaultPublisher{Layout: Layout{Home: dir, State: filepath.Join(dir, "state"), PlatformOS: "windows", Profiles: []ShellProfile{{Path: profile, Shell: ShellPowerShell}}}, userEnvironment: store}
	request := PublicationRequest{Owner: "python", Variables: [][2]string{{"UV_PYTHON", "owned"}}}
	if err := publisher.Publish(request); err != nil {
		t.Fatal(err)
	}
	publisher.beforeCommit = func(kind, _ string, _ int) error {
		if kind == "registry" {
			panic("interrupted retraction")
		}
		return nil
	}
	retractor, ok := any(publisher).(interface {
		Retract(PublicationRequest) error
	})
	if !ok {
		t.Fatal("publisher cannot retract proven ownership")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("interruption checkpoint not reached")
			}
		}()
		_ = retractor.Retract(request)
	}()
	if _, state, _, err := publisher.readPublicationOwnership("python"); err != nil || !state.exists {
		t.Fatalf("interrupted retraction discarded authority while references remained: %v", err)
	}
	assertEnvironmentValue(t, store, "UV_PYTHON", win32.EnvironmentValue{Value: "owned", Kind: win32.RegistryString, Exists: true})
	// The block it already removed is no conflict: the next retraction finishes the rest.
	publisher.beforeCommit = nil
	retractor = any(publisher).(interface {
		Retract(PublicationRequest) error
	})
	if err := retractor.Retract(request); err != nil {
		t.Fatalf("retraction could not finish what an interrupted one began: %v", err)
	}
	assertEnvironmentValue(t, store, "UV_PYTHON", win32.EnvironmentValue{})
}
