package cli

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// infraCheckout is an Infra checkout serving catalog, whose uv.lock pins pre-commit.
func infraCheckout(t *testing.T, catalog string) string {
	t.Helper()
	infra := filepath.Join(t.TempDir(), "infra checkout")
	writeFixture(t, filepath.Join(infra, "provision", "packages.sh"), nil)
	writeFixture(t, filepath.Join(infra, "provision", "catalog.json"), []byte(catalog))
	writeFixture(t, filepath.Join(infra, "uv.lock"), []byte("version = 1\n\n[[package]]\nname = \"cfgv\"\nversion = \"3.5.0\"\n\n[[package]]\nname = \"pre-commit\"\nversion = \"4.7.0\"\n"))
	return infra
}

// cleanupFixture is an Infra checkout, and the package activation that publishes uv, dart, npm
// and docker: the tools the cleanup service runs.
func cleanupFixture(t *testing.T) (home, infra, tools string) {
	t.Helper()
	home = configHome(t)
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", "")
	infra = infraCheckout(t, `{"catalog":"one"}`)
	tools = filepath.Join(t.TempDir(), "managed tools")
	for _, name := range []string{"uv", "dart", "npm", "docker"} {
		writeFixture(t, filepath.Join(tools, name), []byte("#!/bin/sh\n"))
		if err := os.Chmod(filepath.Join(tools, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	saved := packageActivation
	t.Cleanup(func() { packageActivation = saved })
	packageActivation = func(string, string) ([]byte, error) {
		return []byte(`{"paths":["` + tools + `"],"variables":{"UV_PYTHON":"/managed/python"}}`), nil
	}
	return home, infra, tools
}

// golden compares got, with the test's directories spelled as placeholders, to testdata/name.
func golden(t *testing.T, name, got string, placeholders [][2]string) {
	t.Helper()
	for _, placeholder := range placeholders {
		got = strings.ReplaceAll(got, placeholder[1], placeholder[0])
	}
	file := filepath.Join("testdata", name)
	if *update {
		writeFixture(t, file, []byte(got))
	}
	want, err := os.ReadFile(file)
	if err != nil || string(want) != got {
		t.Fatalf("%s differs; rerun with -update and review the diff:\n%s", file, got)
	}
}

// timerUnits are the cleanup units for infra, every as cache.gc-every, and the packages this
// engine publishes none.
func timerUnits(t *testing.T, infra, every string) (string, string, error) {
	t.Helper()
	_, service, timer, err := rendering(t, infra, every)()
	return service, timer, err
}

// rendering renders the cleanup units for infra as config apply does, naming the engine copy they
// run.
func rendering(t *testing.T, infra, every string) func() (string, string, string, error) {
	t.Helper()
	saved := packageActivation
	t.Cleanup(func() { packageActivation = saved })
	packageActivation = func(string, string) ([]byte, error) { return []byte("{}"), nil }
	return func() (string, string, string, error) {
		cfg, err := config.Load(ConfigFacts("linux-x64"), []string{"cache.gc-every=" + every})
		if err != nil {
			return "", "", "", err
		}
		locations, err := CacheLocations("linux-x64")
		if err != nil {
			return "", "", "", err
		}
		tools, err := newCleanupTools("linux-x64", infra)
		if err != nil {
			return "", "", "", err
		}
		service, timer, err := cleanupUnits(cfg, locations, tools)
		return tools.copy.Engine, service, timer, err
	}
}

// publish publishes the provisioner copy infra's units run, returning its engine.
func publish(t *testing.T, infra string) string {
	t.Helper()
	tools, err := newCleanupTools("linux-x64", infra)
	if err != nil {
		t.Fatal(err)
	}
	if err := tools.copy.Publish(); err != nil {
		t.Fatal(err)
	}
	return tools.copy.Engine
}

// renderedCleanup is what config apply writes for the fixture, and the provisioner copy it runs.
func renderedCleanup(t *testing.T, infra string) (string, string, string) {
	t.Helper()
	cfg, err := config.Load(ConfigFacts("linux-x64"), nil)
	if err != nil {
		t.Fatal(err)
	}
	locations, err := CacheLocations("linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	tools, err := newCleanupTools("linux-x64", infra)
	if err != nil {
		t.Fatal(err)
	}
	service, timer, err := cleanupUnits(cfg, locations, tools)
	if err != nil {
		t.Fatal(err)
	}
	return service, timer, tools.copy.Root
}

// One service runs each tool's own cleanup with its family's variables, since units run outside
// direnv: uv's prune, pub's collection, pre-commit's at the version Infra locks and npm's
// verification and Docker's prune of act's dangling images, each run whatever the one before it
// did, after the provisioner's retirement; one timer starts it every cache.gc-every.
func TestCleanupUnitsRunEachFamilysOwnCleanup(t *testing.T) {
	home, infra, tools := cleanupFixture(t)
	service, timer, provisioner := renderedCleanup(t, infra)
	if strings.Contains(service, infra) {
		t.Errorf("the units name the checkout that rendered them:\n%s", service)
	}
	placeholders := [][2]string{{"$PROVISIONER", provisioner}, {"$TOOLS", tools}, {"$HOME", home}}
	golden(t, "units/keroack-cache-cleanup.service", service, placeholders)
	golden(t, "units/keroack-cache-cleanup.timer", timer, placeholders)
}

// A tool the host provides, such as its Docker, runs from the cleanup service's PATH, where
// systemd's own directories follow the managed tools.
func TestTheCleanupFindsTheHostsToolsOnItsPath(t *testing.T) {
	_, infra, _ := cleanupFixture(t)
	tools, err := newCleanupTools("linux-x64", infra)
	if err != nil {
		t.Fatal(err)
	}
	if found := tools.Executable("sh"); !slices.Contains(filepath.SplitList(systemPath), filepath.Dir(found)) {
		t.Errorf("sh resolved to %q", found)
	}
}

// systemd itself reads the rendered units: systemd-analyze verify finds no fault in them.
func TestHostCleanupUnitsPassSystemdAnalyzeVerify(t *testing.T) {
	analyze, err := exec.LookPath("systemd-analyze")
	if err != nil || runtime.GOOS != "linux" {
		t.Skip("no systemd-analyze")
	}
	home, infra, _ := cleanupFixture(t)
	publish(t, infra)
	service, timer, _ := renderedCleanup(t, infra)
	units := filepath.Join(home, "config", "systemd", "user")
	var paths []string
	for name, text := range map[string]string{"keroack-cache-cleanup.service": service, "keroack-cache-cleanup.timer": timer} {
		writeFixture(t, filepath.Join(units, name), []byte(text))
		paths = append(paths, filepath.Join(units, name))
	}
	slices.Sort(paths)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(analyze, append([]string{"--user", "verify"}, paths...)...)
	command.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_RUNTIME_DIR="+filepath.Join(home, "run"))
	output, err := command.CombinedOutput()
	if err != nil || strings.Contains(string(output), "keroack-cache-cleanup") {
		t.Fatalf("systemd-analyze verify: %v\n%s", err, output)
	}
}

// config apply installs the cleanup units, and enables them and systemd-tmpfiles' cleaning where
// the user's manager answers; where it does not, it says so and still succeeds, as in a container.
func TestConfigApplyInstallsTheCleanup(t *testing.T) {
	home, infra, _ := cleanupFixture(t)
	units := filepath.Join(home, "config", "systemd", "user")
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "systemctl calls")
	writeFixture(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> "+config.ShellQuote(calls)+"\nexit ${SYSTEMCTL_STATUS:-0}\n"))
	if err := os.Chmod(filepath.Join(bin, "systemctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	options := testOptions(t, engine.NewRecordingRuntime())
	options.RepositoryRoot = infra
	code, out, diagnostic := run(t, options, "config", "apply")
	if code != 0 {
		t.Fatalf("apply: %d %s %s", code, out, diagnostic)
	}
	service, timer, _ := renderedCleanup(t, infra)
	for name, want := range map[string]string{"keroack-cache-cleanup.service": service, "keroack-cache-cleanup.timer": timer} {
		if got, err := os.ReadFile(filepath.Join(units, name)); err != nil || string(got) != want || !strings.Contains(out, "wrote "+filepath.Join(units, name)) {
			t.Errorf("%s: %v %q", name, err, out)
		}
	}
	recorded, err := os.ReadFile(calls)
	if want := "--user daemon-reload\n--user enable --now keroack-cache-cleanup.timer systemd-tmpfiles-clean.timer\n"; err != nil || string(recorded) != want {
		t.Errorf("systemctl ran %q, want %q (%v)", recorded, want, err)
	}
	if _, err := os.Stat(filepath.Join(home, "config", "user-tmpfiles.d", "keroack-cache.conf")); err != nil {
		t.Errorf("no tmpfiles rules: %v", err)
	}
	// The check reads what config apply wrote.
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 0 || out != "config: ok the files config apply writes\ncleanup: ok the cleanup's units are current\n" {
		t.Errorf("check after apply: %d %q %s", code, out, diagnostic)
	}
	// macOS has no user systemd: its configuration writes no units and runs no systemctl.
	if err := os.RemoveAll(units); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	macos := options
	macos.GOOS, macos.GOARCH = "darwin", "arm64"
	if code, out, diagnostic := run(t, macos, "config", "apply"); code != 0 || strings.Contains(out, cleanupUnit) {
		t.Errorf("macOS: %d %s %s", code, out, diagnostic)
	}
	if _, err := os.Lstat(units); !os.IsNotExist(err) {
		t.Errorf("macOS wrote units: %v", err)
	}
	if _, err := os.Lstat(calls); !os.IsNotExist(err) {
		t.Errorf("macOS ran systemctl: %v", err)
	}
	t.Setenv("SYSTEMCTL_STATUS", "1")
	if code, out, diagnostic := run(t, options, "config", "apply"); code != 0 || !strings.Contains(diagnostic, "systemctl --user enable --now keroack-cache-cleanup.timer systemd-tmpfiles-clean.timer") {
		t.Errorf("a user manager that does not answer: %d %s %s", code, out, diagnostic)
	}
}

// setup.sh development runs config apply in every checkout, agents' worktrees included: every
// checkout of one Infra writes the same units, which run that Infra's provisioner copy and so
// outlive the checkout, and the second neither rewrites nor reloads them. Another Infra's units
// replace them, and its copy the one no unit runs any more.
func TestConfigApplyFromAnyCheckoutOfOneInfraWritesTheSameUnits(t *testing.T) {
	home, first, _ := cleanupFixture(t)
	second := infraCheckout(t, `{"catalog":"one"}`)
	units := filepath.Join(home, "config", "systemd", "user")
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "systemctl calls")
	writeFixture(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> "+config.ShellQuote(calls)+"\n"))
	if err := os.Chmod(filepath.Join(bin, "systemctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	apply := func(infra string) string {
		t.Helper()
		options := testOptions(t, engine.NewRecordingRuntime())
		options.RepositoryRoot = infra
		code, out, diagnostic := run(t, options, "config", "apply")
		if code != 0 {
			t.Fatalf("apply from %s: %d %s %s", infra, code, out, diagnostic)
		}
		return out
	}
	apply(first)
	service := filepath.Join(units, cleanupUnit+".service")
	written, err := os.ReadFile(service)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(service)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(home, "config", "user-tmpfiles.d", "keroack-cache.conf")
	ruled, err := os.Stat(rules)
	if err != nil {
		t.Fatal(err)
	}
	if out := apply(second); out != "" {
		t.Errorf("the same Infra's files were written again: %s", out)
	}
	if after, err := os.Stat(rules); err != nil || !os.SameFile(ruled, after) {
		t.Errorf("the tmpfiles rules were rewritten: %v", err)
	}
	if again, err := os.ReadFile(service); err != nil || string(again) != string(written) {
		t.Errorf("another checkout of one Infra wrote other units: %v\n%s", err, again)
	}
	if after, err := os.Stat(service); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the units were rewritten: %v", err)
	}
	if _, err := os.Lstat(calls); !os.IsNotExist(err) {
		t.Errorf("unchanged units were reloaded: %v", err)
	}
	// The units outlive the checkout that rendered them: they run the copy beneath the state.
	if err := os.RemoveAll(first); err != nil {
		t.Fatal(err)
	}
	_, _, copied := renderedCleanup(t, second)
	if strings.Contains(string(written), first) || !strings.Contains(string(written), "--infra "+systemdQuote(copied)+" cache retire --apply") {
		t.Errorf("the units do not run the published copy:\n%s", written)
	}
	if catalog, err := os.ReadFile(filepath.Join(copied, "provision", "catalog.json")); err != nil || string(catalog) != `{"catalog":"one"}` {
		t.Errorf("the copy's catalog: %q %v", catalog, err)
	}
	options := testOptions(t, engine.NewRecordingRuntime())
	options.RepositoryRoot = second
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 0 || !strings.Contains(out, "cleanup: ok the cleanup's units are current") {
		t.Errorf("check from the other checkout: %d %q %s", code, out, diagnostic)
	}
	// Another Infra's units replace them, and its copy the one no unit runs any more.
	third := infraCheckout(t, `{"catalog":"two"}`)
	if out := apply(third); !strings.Contains(out, "wrote "+service) {
		t.Errorf("another Infra kept the units: %s", out)
	}
	_, _, replacing := renderedCleanup(t, third)
	if _, err := os.Stat(filepath.Join(replacing, "provision", "catalog.json")); err != nil {
		t.Errorf("the other Infra's copy: %v", err)
	}
	if _, err := os.Lstat(copied); !os.IsNotExist(err) {
		t.Errorf("the copy no unit runs stays: %v", err)
	}
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 0 || !strings.Contains(out, "another Infra published at "+replacing) {
		t.Errorf("check beside another Infra's units: %d %q %s", code, out, diagnostic)
	}
}

// config apply writes the cache placement beneath the engine's state on every platform, where the
// bootstrap reads it before any engine can read the configuration, and again only when the
// placement changes. Without an Infra checkout it writes no units, so no systemctl runs.
func TestConfigApplyWritesTheCachePlacementTheBootstrapReads(t *testing.T) {
	home := configHome(t)
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", "")
	t.Setenv("KEROACK_ENGINE_CACHE", "")
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	writeFixture(t, filepath.Join(home, "config", "keroack", "config.toml"), []byte("schema = 1\n[cache]\nroot = "+config.StringValue(home+"/placed root").Literal()+"\n"))
	macos := options
	macos.GOOS, macos.GOARCH = "darwin", "arm64"
	for _, test := range []struct {
		options   Options
		placement string
		root      string
	}{
		{options, filepath.Join(home, "state", "keroack", "infra", "cache-placement.env"), home + "/placed root"},
		{macos, filepath.Join(home, "Library", "Application Support", "xyz.keroack.infra", "cache-placement.env"), home + "/Library/Caches/xyz.keroack.infra"},
	} {
		code, out, diagnostic := run(t, test.options, "config", "apply")
		written, err := os.ReadFile(test.placement)
		if code != 0 || err != nil || !strings.Contains(out, "wrote "+test.placement+"\n") ||
			!strings.Contains(string(written), "\nKEROACK_CACHE_ROOT="+test.root+"\n") || !strings.Contains(string(written), "\nKEROACK_ENGINE_CACHE="+test.root+"/engine\n") {
			t.Fatalf("apply: %d %q %s; %s holds %q (%v)", code, out, diagnostic, test.placement, written, err)
		}
		if code, out, diagnostic := run(t, test.options, "config", "apply"); code != 0 || strings.Contains(out, test.placement) {
			t.Errorf("an unchanged placement was written again: %d %q %s", code, out, diagnostic)
		}
	}
	t.Setenv("KEROACK_CACHE_ROOT", home+"/moved root")
	placement := filepath.Join(home, "state", "keroack", "infra", "cache-placement.env")
	code, out, diagnostic := run(t, options, "config", "apply")
	if written, err := os.ReadFile(placement); code != 0 || !strings.Contains(out, "wrote "+placement+"\n") || !strings.Contains(string(written), "\nKEROACK_CACHE_ROOT="+home+"/moved root\n") {
		t.Errorf("a moved root: %d %q %s; %q %v", code, out, diagnostic, written, err)
	}
}

// config apply --check compares each file config apply writes with what it would write now and
// names each that differs, writing nothing, not even the folders that would hold them.
func TestConfigApplyCheckNamesEachFileThatDiffersWithoutWriting(t *testing.T) {
	home := configHome(t)
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", "")
	t.Setenv("KEROACK_ENGINE_CACHE", "")
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	files := []string{
		filepath.Join(home, "config", "direnv", "direnv.toml"),
		filepath.Join(home, "config", "user-tmpfiles.d", "keroack-cache.conf"),
		filepath.Join(home, "state", "keroack", "infra", "cache-placement.env"),
	}
	code, out, diagnostic := run(t, options, "config", "apply", "--check")
	if code != 1 {
		t.Errorf("check before any apply: %d %q %s", code, out, diagnostic)
	}
	for _, file := range files {
		if !strings.Contains(out, "config: stale "+file+"\n") {
			t.Errorf("check does not name %s: %q", file, out)
		}
		if _, err := os.Lstat(filepath.Dir(file)); !os.IsNotExist(err) {
			t.Errorf("check made %s: %v", filepath.Dir(file), err)
		}
	}
	if code, out, diagnostic := run(t, options, "config", "apply"); code != 0 {
		t.Fatalf("apply: %d %q %s", code, out, diagnostic)
	}
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 0 || out != "config: ok the files config apply writes\n" {
		t.Errorf("check after apply: %d %q %s", code, out, diagnostic)
	}
	writeFixture(t, files[2], []byte("KEROACK_CACHE_ROOT=/elsewhere\n"))
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 1 || out != "config: stale "+files[2]+"\n" {
		t.Errorf("check beside a changed placement: %d %q %s", code, out, diagnostic)
	}
	if kept, err := os.ReadFile(files[2]); err != nil || string(kept) != "KEROACK_CACHE_ROOT=/elsewhere\n" {
		t.Errorf("check rewrote the placement: %q %v", kept, err)
	}
}

// With an Infra checkout, config apply --check also says whether the installed cleanup units
// still run the cleanup.
func TestConfigApplyCheckReadsTheCleanupUnits(t *testing.T) {
	home, infra, _ := cleanupFixture(t)
	bin := t.TempDir()
	writeFixture(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"))
	if err := os.Chmod(filepath.Join(bin, "systemctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	options := testOptions(t, engine.NewRecordingRuntime())
	options.RepositoryRoot = infra
	if code, out, diagnostic := run(t, options, "config", "apply"); code != 0 {
		t.Fatalf("apply: %d %q %s", code, out, diagnostic)
	}
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 0 || !strings.Contains(out, "cleanup: ok the cleanup's units are current\n") {
		t.Errorf("check after apply: %d %q %s", code, out, diagnostic)
	}
	placement := filepath.Join(home, "state", "keroack", "infra", "cache-placement.env")
	writeFixture(t, placement, []byte("KEROACK_CACHE_ROOT=/elsewhere\n"))
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 1 || out != "config: stale "+placement+"\ncleanup: ok the cleanup's units are current\n" {
		t.Errorf("check beside a changed placement and current units: %d %q %s", code, out, diagnostic)
	}
	writeFixture(t, filepath.Join(home, "config", "systemd", "user", cleanupUnit+".timer"), []byte("[Timer]\n"))
	if code, out, diagnostic := run(t, options, "config", "apply", "--check"); code != 1 || !strings.Contains(out, "cleanup: stale the cleanup's units differ") {
		t.Errorf("check beside a changed timer: %d %q %s", code, out, diagnostic)
	}
}
