package cli

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/act"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

func TestHeavyActExplicitInfraAdmission(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	infra, common := admissionInfra(t, options)
	checkout, _ := admissionInfra(t, options)
	cat, err := catalog.Load(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, version, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\necho 'act version "+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_ACT_PREREQUISITES_IMAGE", "0")
	t.Chdir(t.TempDir())
	for _, candidate := range []string{filepath.Dir(infra), filepath.Dir(common)} {
		for _, root := range []string{"", checkout} {
			args := []string{"--infra", infra, "act", "config", "--write", "--set", "cache.uv.path=" + candidate}
			if root != "" {
				args = append(args, "--root", root)
			}
			code, out, diagnostic := run(t, options, args...)
			if code != 1 || out != "" || !strings.Contains(diagnostic, "overlap") {
				t.Errorf("act admitted explicit Infra overlap: %d %q %s", code, out, diagnostic)
			}
			for _, path := range []string{filepath.Join(home, "cache", "keroack", "act"), filepath.Join(home, "config", "act", "actrc")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("act state written before rejection: %s: %v", path, err)
				}
			}
		}
	}
}

func TestHeavyActMachineAdmissionBeforeStateWrites(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	cat, err := catalog.Load(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	runner, _, _, version, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\necho 'act version "+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_ACT_PREREQUISITES_IMAGE", "0")
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "-C", checkout, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	family := filepath.Join(home, "cache", "keroack", "act")
	layout := act.Layout{Family: family, Scope: act.Machine, Runtime: act.RuntimeKey(runner)}
	if err := os.MkdirAll(filepath.Dir(layout.State()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, layout.State()); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := run(t, options, "act", "config", "--write")
	if code == 0 || out != "" || !strings.Contains(diagnostic, "symlinked") {
		t.Errorf("machine state link admitted: %d %q %s", code, out, diagnostic)
	}
	for _, path := range []string{layout.Actions(), layout.AptLists(), filepath.Join(checkout, "empty-policy"), filepath.Join(home, "config", "act", "actrc")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("state written before rejection at %s: %v", path, err)
		}
	}
	if err := os.Remove(layout.State()); err != nil {
		t.Fatal(err)
	}
	ambient := filepath.Join(home, ".actrc")
	if err := os.WriteFile(ambient, []byte("--container-options -v /:/host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, diagnostic := run(t, options, "act", "config", "--write"); code == 0 || out != "" || !strings.Contains(diagnostic, "comments only") {
		t.Errorf("ambient machine configuration admitted: %d %q %s", code, out, diagnostic)
	}
	if err := os.WriteFile(ambient, []byte("# comments only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, diagnostic := run(t, options, "act", "config", "--write"); code != 0 || strings.TrimSpace(out) != filepath.Join(home, "config", "act", "actrc") {
		t.Errorf("valid machine configuration refused: %d %q %s", code, out, diagnostic)
	}

}
func TestActHelpNamesConfigAndDoctor(t *testing.T) {
	var output bytes.Buffer
	status, err := runAct([]string{"help"}, &output, &output, "linux-x64", "", nil)
	if err != nil || status != 0 || !strings.Contains(output.String(), "checkout's in its Git directory and the repository's git act") || !strings.Contains(Usage, "act config|doctor ") {
		t.Fatalf("help names no checkout configuration: %s", output.String())
	}
	// git act runs act itself: the engine supervises no run, and what a wrapper took per run
	// comes from the run's own environment.
	if _, err := runAct([]string{"run", "--", "workflow_dispatch"}, &output, &output, "linux-x64", "", nil); err == nil || !strings.Contains(err.Error(), "config or doctor") {
		t.Fatalf("act run: %v", err)
	}
	for _, removed := range []string{"--copy-workspace", "--pinned", "--require", "--share", "--cgroup-parent"} {
		if _, err := parseAct([]string{"config", "--root", ".", removed, "x"}); err == nil || !strings.Contains(err.Error(), "unknown act option: "+removed) {
			t.Errorf("%s: %v", removed, err)
		}
	}
}

// A cache family over a store the checkout borrows would let jobs write what they may only read.
func TestHeavyActRefusesACacheOverABorrowedStore(t *testing.T) {
	configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	cat, err := catalog.Load(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, version, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\necho 'act version "+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_ACT_PREREQUISITES_IMAGE", "0")
	checkout := t.TempDir()
	if output, err := exec.Command("git", "-C", checkout, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	pool := t.TempDir()
	objects := filepath.Join(pool, "objects")
	if err := os.MkdirAll(filepath.Join(objects, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git/objects/info/alternates"), []byte(objects+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	storeAlias := filepath.Join(t.TempDir(), "objects-alias")
	if err := os.Symlink(objects, storeAlias); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	for _, cache := range []string{objects, filepath.Join(objects, "info"), pool, storeAlias} {
		output.Reset()
		args := []string{"config", "--root", checkout, "--set", "cache.uv.path=" + cache, "--write"}
		if _, err := runAct(args, &output, &diagnostic, "linux-x64", options.RepositoryRoot, cat); err == nil || !strings.Contains(err.Error(), "overlap") || output.Len() != 0 {
			t.Errorf("admitted a writable cache over a borrowed store alias %s: %v %s", cache, err, output.String())
		}
	}
	if _, err := os.Stat(filepath.Join(checkout, ".git", "keroack")); !os.IsNotExist(err) {
		t.Errorf("a refusal wrote the checkout's configuration: %v", err)
	}
}

func TestHeavyActNativeDiscoveryAndFakeCommandBoundaries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake commands")
	}
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	cat, err := catalog.Load(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	runner, _, _, version, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	actLog, dockerLog := filepath.Join(bin, "act-args"), filepath.Join(bin, "docker-args")
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+actLog+"'\necho 'act version "+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+dockerLog+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "foreign-local"))
	for _, disabled := range []string{"0", "1"} {
		t.Setenv("KEROACK_ACT_PREREQUISITES_IMAGE", disabled)
		var output, diagnostic bytes.Buffer
		status, err := runAct([]string{"config"}, &output, &diagnostic, "linux-x64", options.RepositoryRoot, cat)
		if err != nil || status != 0 {
			t.Fatalf("config: %d %v %s", status, err, diagnostic.String())
		}
		for _, want := range []string{"--container-architecture linux/amd64\n", "--platform ubuntu-24.04=" + runner + "\n", filepath.Join(home, "cache", "keroack", "uv") + ":" + filepath.Join(home, "cache", "keroack", "uv")} {
			if !strings.Contains(output.String(), want) {
				t.Errorf("missing %q in %s", want, output.String())
			}
		}
		calls, readErr := os.ReadFile(dockerLog)
		if disabled == "0" && !os.IsNotExist(readErr) {
			t.Fatalf("disabled prerequisites called docker: %s %v", calls, readErr)
		}
		if disabled == "1" && (readErr != nil || !strings.HasPrefix(string(calls), "image inspect --format ") || !strings.Contains(string(calls), " -- keroack.invalid/act-prerequisites:") || strings.Count(string(calls), "\n") != 1) {
			t.Fatalf("read-only prerequisites: %s %v", calls, readErr)
		}
	}
	// A checkout's act scope wants a prerequisites image of its own, apart from a bare act's.
	checkout := t.TempDir()
	if output, err := exec.Command("git", "-C", checkout, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	if status, err := runAct([]string{"config", "--root", checkout}, io.Discard, io.Discard, "linux-x64", options.RepositoryRoot, cat); err != nil || status != 0 {
		t.Fatalf("checkout config: %d %v", status, err)
	}
	inspected, _ := os.ReadFile(dockerLog)
	var tags []string
	for line := range strings.Lines(string(inspected)) {
		words := strings.Fields(line)
		tags = append(tags, words[len(words)-1])
	}
	if len(tags) != 2 || tags[0] == tags[1] {
		t.Errorf("a checkout and the machine want one prerequisites image: %s", inspected)
	}
	calls, err := os.ReadFile(actLog)
	if err != nil || string(calls) != "--version\n--version\n--version\n" {
		t.Fatalf("act boundary: %q %v", calls, err)
	}
	// An injected Windows target cannot acquire Windows Known Folders on this process.
	var output, diagnostic bytes.Buffer
	status, err := runAct([]string{"config"}, &output, &diagnostic, "windows-x64", options.RepositoryRoot, cat)
	if status != 1 || err == nil || !strings.Contains(err.Error(), "Known Folders") || output.Len() != 0 {
		t.Fatalf("foreign target: %d %v %s", status, err, output.String())
	}
	after, err := os.ReadFile(actLog)
	if err != nil || string(after) != string(calls) {
		t.Fatalf("foreign target reached act: %q %v", after, err)
	}
	for _, name := range []string{filepath.Join(home, "cache", "keroack", "act"), filepath.Join(home, "config", "act")} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Errorf("read-only config wrote %s: %v", name, err)
		}
	}
	for _, override := range []string{filepath.Join(home, "config"), "relative/config"} {
		t.Setenv("XDG_CONFIG_HOME", override)
		if got, err := actConfigHome(); err != nil || got != override {
			t.Errorf("XDG override: %q %v", got, err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	want := filepath.Join(home, ".config")
	if runtime.GOOS == "darwin" {
		want = filepath.Join(home, "Library", "Application Support")
	}
	if got, err := actConfigHome(); err != nil || got != want {
		t.Fatalf("native act discovery: %q %v want %q", got, err, want)
	}
	t.Setenv("HOME", "")
	if _, err := actConfigHome(); err == nil {
		t.Fatal("missing native home accepted")
	}
}

func TestHeavyActConfigMapsCanonicalSubmoduleAndDoctorHonorsExactPin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake commands")
	}
	configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	cat, err := catalog.Load(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, version, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "act"), []byte("#!/bin/sh\necho 'act version "+version+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("KEROACK_ACT_PREREQUISITES_IMAGE", "0")

	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "protocol.file.allow=always"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	upstream := t.TempDir()
	gitRun(upstream, "init", "-q", "-b", "main")
	for _, relative := range []string{"scaffold/templates/registry.toml", "provision/catalog.json"} {
		source, err := os.ReadFile(filepath.Join(options.RepositoryRoot, relative))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(upstream, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, source, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(upstream, "version.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(upstream, "add", "-A")
	gitRun(upstream, "commit", "-qm", "pin 1")
	pin1 := gitRun(upstream, "rev-parse", "HEAD")

	consumer := t.TempDir()
	gitRun(consumer, "init", "-q", "-b", "main")
	for rel, content := range map[string]string{
		".keroack/project.toml":           "[project]\nschema = 1\nname = \"consumer\"\n",
		".github/workflows/quality.yaml":  "jobs:\n  checks:\n    steps:\n      - uses: keroack/infra/.github/actions/bake@" + pin1 + "\n",
		".github/workflows/unmapped.yaml": "jobs:\n  other:\n    steps:\n      - uses: keroack/infra/.github/actions/bake@" + strings.Repeat("d", 40) + "\n      - uses: actions/cache@" + strings.Repeat("c", 40) + "\n",
	} {
		full := filepath.Join(consumer, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(consumer, "submodule", "add", "-q", "--name", "keroack/infra", "--", upstream, "third_party/keroack/infra")
	gitRun(consumer, "config", "-f", ".gitmodules", "submodule.keroack/infra.url", "https://github.com/keroack/infra.git")
	gitRun(consumer, "add", "-A")
	gitRun(consumer, "commit", "-qm", "consumer")
	checkout, err := filepath.EvalSymlinks(filepath.Join(consumer, "third_party/keroack/infra"))
	if err != nil {
		t.Fatal(err)
	}

	var machineOut, consumerOut, docOut bytes.Buffer
	if status, err := runAct([]string{"config"}, &machineOut, io.Discard, "linux-x64", options.RepositoryRoot, cat); err != nil || status != 0 {
		t.Fatalf("machine config: %d %v", status, err)
	}
	if strings.Contains(machineOut.String(), "--local-repository") {
		t.Errorf("machine config emitted --local-repository:\n%s", machineOut.String())
	}
	callerCatalog := *cat
	callerCatalog.Digest = strings.Repeat("a", 64)
	if status, err := runAct([]string{"config", "--root", consumer}, &consumerOut, io.Discard, "linux-x64", t.TempDir(), &callerCatalog); err != nil || status != 0 {
		t.Fatalf("consumer stdout config: %d %v", status, err)
	}
	if !strings.Contains(consumerOut.String(), cat.Digest[:16]) || strings.Contains(consumerOut.String(), callerCatalog.Digest[:16]) {
		t.Errorf("consumer config used the caller's catalog namespace:\n%s", consumerOut.String())
	}
	wantMap := "--local-repository keroack/infra@" + pin1 + "=" + checkout
	if !strings.Contains(consumerOut.String(), wantMap) {
		t.Errorf("consumer config missing %q:\n%s", wantMap, consumerOut.String())
	}
	consumerOut.Reset()
	if status, err := runAct([]string{"config", "--root", consumer, "--write"}, &consumerOut, io.Discard, "linux-x64", options.RepositoryRoot, cat); err != nil || status != 0 {
		t.Fatalf("consumer config: %d %v", status, err)
	}
	rcPath := filepath.Join(consumer, ".git", "keroack", "act", "actrc")
	rcBytes, err := os.ReadFile(rcPath)
	if err != nil || !strings.Contains(string(rcBytes), wantMap) {
		t.Errorf("written actrc missing %q (%v):\n%s", wantMap, err, rcBytes)
	}

	// Doctor accepts exact mapped remote action without action cache, while still missing unmapped refs/repos.
	_, _ = runAct([]string{"doctor", "--root", consumer}, &docOut, io.Discard, "linux-x64", options.RepositoryRoot, cat)
	for _, want := range []string{
		"offline: ok action keroack/infra@" + pin1,
		"offline: missing action keroack/infra@" + strings.Repeat("d", 40),
		"offline: missing action actions/cache@" + strings.Repeat("c", 40),
	} {
		if !strings.Contains(docOut.String(), want) {
			t.Errorf("doctor output missing %q:\n%s", want, docOut.String())
		}
	}

	// Moving the pin updates the mapping without keeping the stale pin.
	gitRun(upstream, "commit", "--allow-empty", "-qm", "pin 2")
	pin2 := gitRun(upstream, "rev-parse", "HEAD")
	gitRun(checkout, "fetch", "-q", upstream, pin2)
	gitRun(checkout, "checkout", "-q", "--detach", pin2)
	gitRun(consumer, "add", "third_party/keroack/infra")
	gitRun(consumer, "commit", "-qm", "move pin")
	consumerOut.Reset()
	if status, err := runAct([]string{"config", "--root", consumer, "--write"}, &consumerOut, io.Discard, "linux-x64", options.RepositoryRoot, cat); err != nil || status != 0 {
		t.Fatalf("moved pin config: %d %v", status, err)
	}
	wantMap2 := "--local-repository keroack/infra@" + pin2 + "=" + checkout
	rcBytes2, err := os.ReadFile(rcPath)
	if err != nil || !strings.Contains(string(rcBytes2), wantMap2) || strings.Contains(string(rcBytes2), pin1) {
		t.Errorf("actrc did not replace mapping (%v):\n%s", err, rcBytes2)
	}

	// Defect rejections run before writing state: reset HOME/state cleanly for each defect.
	gitRun(checkout, "checkout", "-q", "--detach", pin1)
	badHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(badHome, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(badHome, "cache"))
	t.Setenv("HOME", badHome)
	if status, err := runAct([]string{"config", "--root", consumer, "--write"}, io.Discard, io.Discard, "linux-x64", options.RepositoryRoot, cat); err == nil || status == 0 {
		t.Fatalf("wrong-HEAD consumer was not refused")
	}
	gitRun(checkout, "checkout", "-q", "--detach", pin2)
	if err := os.WriteFile(filepath.Join(checkout, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(checkout, "config", "status.showUntrackedFiles", "no")
	consumerOut.Reset()
	if status, err := runAct([]string{"config", "--root", consumer, "--write"}, &consumerOut, io.Discard, "linux-x64", options.RepositoryRoot, cat); err == nil || status == 0 {
		t.Fatalf("dirty consumer was not refused")
	}
	for _, untouched := range []string{filepath.Join(badHome, "state"), filepath.Join(badHome, "cache")} {
		if _, statErr := os.Lstat(untouched); !os.IsNotExist(statErr) {
			t.Errorf("refusal created state dir %s: %v", untouched, statErr)
		}
	}
}
