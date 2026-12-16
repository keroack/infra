package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/strategy"
)

func configHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home + "/config", "XDG_CACHE_HOME": home + "/cache",
		"XDG_STATE_HOME": home + "/state", "XDG_DATA_HOME": home + "/data",
		"KEROACK_DOWNLOAD_CACHE": "", "KEROACK_CONFIG": "", "KEROACK_CACHE_OFFLINE": "", "KEROACK_CACHE_ROOT": "", "KEROACK_DIRENV_ALLOW": "",
		"CARGO_BUILD_BUILD_DIR": "",
	} {
		t.Setenv(name, value)
	}
	return home
}

func run(t *testing.T, options Options, args ...string) (int, string, string) {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	code := RunWith(args, stdout, stderr, options)
	return code, stdout.String(), stderr.String()
}

func admissionInfra(t *testing.T, options Options) (string, string) {
	t.Helper()
	infra := filepath.Join(t.TempDir(), "infra")
	common := filepath.Join(t.TempDir(), "metadata")
	if err := os.MkdirAll(filepath.Join(infra, "provision"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(infra, "provision", "catalog.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "-C", infra, "init", "-q", "--separate-git-dir", common).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	return infra, common
}

func TestHeavyCacheAdmissionFromNonGitHome(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	infra, common := admissionInfra(t, options)
	t.Chdir(home)

	for _, root := range []string{"", infra} {
		t.Run("cache env", func(t *testing.T) {
			var output bytes.Buffer
			code, err := runCache([]string{"env", "--format", "json"}, &output, "linux-x64", "", root)
			if code != 0 || err != nil {
				t.Fatalf("cache env from non-Git home with Infra %q: %d %v", root, code, err)
			}
			var env config.Environment
			if err := json.Unmarshal(output.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if env.Schema != 1 || env.For != "host" || env.Variables["UV_CACHE_DIR"] != filepath.Join(home, "cache", "keroack", "uv") {
				t.Fatalf("cache environment: %+v", env)
			}
		})
		facts := ConfigFacts("linux-x64", root)
		if facts.Checkouts == nil {
			t.Fatal("host admission context disabled")
		}
		cfg, err := config.Load(facts, nil)
		if err != nil {
			t.Fatal(err)
		}
		locations, err := CacheLocations("linux-x64")
		if err != nil {
			t.Fatal(err)
		}
		t.Run("cache resolution", func(t *testing.T) {
			// cache status and retirement resolve these fake paths before reading any.
			env, err := cfg.Env("host", locations, config.Runtime{})
			if err != nil || len(env.Families) == 0 {
				t.Fatalf("cache resolution from non-Git home: %v, %v", env, err)
			}
		})
		candidates := []string{filepath.Join(infra, "cache")}
		if root != "" {
			candidates = append(candidates, filepath.Dir(infra), filepath.Dir(common))
		}
		for _, candidate := range candidates {
			cfg, err := config.Load(facts, []string{"cache.uv.path=" + candidate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Env("host", locations, config.Runtime{}); err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("host admission lost for %s: %v", candidate, err)
			}
		}
	}
}

func TestHeavyCacheAdmissionFromCurrentCheckout(t *testing.T) {
	configHome(t)
	checkout, common := admissionInfra(t, testOptions(t, engine.NewRecordingRuntime()))
	nested := filepath.Join(checkout, "nested", "directory")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	cwds := []string{checkout, nested}
	if runtime.GOOS != "windows" {
		alias := filepath.Join(t.TempDir(), "nested-alias")
		if err := os.Symlink(nested, alias); err != nil {
			t.Fatal(err)
		}
		cwds = append(cwds, alias)
	}
	for _, cwd := range cwds {
		t.Chdir(cwd)
		t.Setenv("PWD", cwd)
		facts := ConfigFacts("linux-x64")
		for _, candidate := range []string{checkout, filepath.Dir(checkout), filepath.Join(checkout, "cache"), common, filepath.Dir(common)} {
			cfg, err := config.Load(facts, []string{"cache.uv.path=" + candidate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Env("host", config.Locations{}, config.Runtime{}); err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("current checkout %s lost protection of %s: %v", cwd, candidate, err)
			}
		}
	}
}

func TestHeavyConfigExplicitInfraAdmission(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	infra, common := admissionInfra(t, options)
	t.Chdir(t.TempDir())
	user := filepath.Join(home, "config", "keroack", "config.toml")
	for _, candidate := range []string{filepath.Dir(infra), filepath.Dir(common)} {
		code, out, diagnostic := run(t, options, "--infra", infra, "config", "set", "cache.uv.path", candidate)
		if code != 1 || out != "" || !strings.Contains(diagnostic, "overlap") {
			t.Errorf("explicit Infra overlap admitted: %d %q %s", code, out, diagnostic)
		}
		if _, err := os.Lstat(filepath.Dir(user)); !os.IsNotExist(err) {
			t.Errorf("config or lock directory created before admission: %v", err)
		}
	}
}

func TestHeavyActivationRequestedCheckoutAdmission(t *testing.T) {
	home := configHome(t)
	recording := engine.NewRecordingRuntime()
	recording.EnvironmentOut = engine.Environment{Variables: map[string]string{"JAVA_HOME": "/managed/jdk"}, Paths: []string{"/managed/bin"}, WatchFiles: []string{"/state/roots.json"}}
	options := testOptions(t, recording)
	checkout, common := admissionInfra(t, options)
	here := t.TempDir()
	t.Chdir(here)
	user := filepath.Join(home, "config", "keroack", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{filepath.Dir(checkout), filepath.Dir(common)} {
		if err := os.WriteFile(user, []byte("schema = 1\n[cache.uv]\npath = "+config.StringValue(candidate).Literal()+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, diagnostic := run(t, options, "env", "--cache", "--format", "direnv", "--root", checkout)
		if code != 0 || diagnostic != "" || !strings.Contains(out, "configuration:") || !strings.Contains(out, "'"+user+"'") || !strings.Contains(out, "watch_file '/state/roots.json'") || strings.Contains(out, "export ") {
			t.Errorf("requested checkout did not yield a watched passive failure: %d %q %s", code, out, diagnostic)
		}
	}
	if err := os.WriteFile(user, []byte("schema = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(here, checkout)
	if err != nil {
		t.Fatal(err)
	}
	for _, requested := range []string{checkout, relative} {
		code, out, diagnostic := run(t, options, "env", "--cache", "--format", "direnv", "--root", requested)
		if code != 0 || diagnostic != "" || !strings.Contains(out, "export UV_CACHE_DIR=") || !strings.Contains(out, "export JAVA_HOME='/managed/jdk'") {
			t.Errorf("external cache activation failed for %s: %d %q %s", requested, code, out, diagnostic)
		}
	}
}

func TestHeavyConfigEffectiveCacheLocations(t *testing.T) {
	for _, family := range []string{"downloads", "cargo"} {
		for _, operation := range []string{"set", "init", "unset"} {
			t.Run(family+"/"+operation, func(t *testing.T) {
				home := configHome(t)
				options := testOptions(t, engine.NewRecordingRuntime())
				checkout, _ := admissionInfra(t, options)
				locations, err := CacheLocations("linux-x64")
				if err != nil {
					t.Fatal(err)
				}
				source := filepath.Join(home, "cache", "keroack", "infra")
				if family == "cargo" {
					source = locations.CargoHome
				}
				if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(checkout, source); err != nil {
					t.Fatal(err)
				}
				user := filepath.Join(home, "config", "keroack", "config.toml")
				original := "schema = 1\n[cache.uv]\npath = " + config.StringValue(filepath.Join(home, "uv")).Literal() + "\n"
				args := []string{"config", "set", "cache.offline", "false"}
				if operation == "init" {
					args = []string{"config", "init"}
				} else {
					if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(user, []byte(original), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if operation == "unset" {
					args = []string{"config", "set", "--unset", "cache.uv.path"}
				}
				if code, out, diagnostic := run(t, options, "cache", "env"); code != 1 || out != "" || !strings.Contains(diagnostic, "overlap") {
					t.Fatalf("unsafe effective cache fixture: %d %q %s", code, out, diagnostic)
				}
				if code, out, diagnostic := run(t, options, args...); code != 1 || out != "" || !strings.Contains(diagnostic, "overlap") {
					t.Errorf("configuration mutation admitted unsafe effective %s: %d %q %s", family, code, out, diagnostic)
				}
				if operation == "init" {
					if _, err := os.Lstat(filepath.Dir(user)); !os.IsNotExist(err) {
						t.Errorf("config/lock directory created before admission: %v", err)
					}
				} else {
					data, err := os.ReadFile(user)
					if err != nil || string(data) != original {
						t.Errorf("configuration replaced: %q, %v", data, err)
					}
					if _, err := os.Lstat(user + ".lock"); !os.IsNotExist(err) {
						t.Errorf("lock created before rejection: %v", err)
					}
				}
				if code, out, diagnostic := run(t, options, "config", "set", "cache."+family+".path", filepath.Join(home, "external", family)); code != 0 {
					t.Errorf("safe configured override could not repair the policy: %d %q %s", code, out, diagnostic)
				}
				if code, out, diagnostic := run(t, options, "cache", "env"); code != 0 {
					t.Errorf("repaired cache environment failed: %d %q %s", code, out, diagnostic)
				}
			})
		}
	}
}

func TestConfigCommandsReadAndWriteTheUserFile(t *testing.T) {
	home := configHome(t)
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	user := home + "/config/keroack/config.toml"
	if code, out, _ := run(t, options, "config", "path"); code != 0 || !strings.Contains(out, `"user": "`+user+`"`) || !strings.Contains(out, `"system": "/etc/keroack/config.toml"`) {
		t.Fatalf("path: %d %s", code, out)
	}
	if code, out, errText := run(t, options, "config", "set", "cache.uv.path", "/mnt/uv"); code != 0 || strings.TrimSpace(out) != user {
		t.Fatalf("set: %d %s %s", code, out, errText)
	}
	if code, out, _ := run(t, options, "config", "get", "cache.uv.path"); code != 0 || out != "/mnt/uv\n" {
		t.Fatalf("get: %d %q", code, out)
	}
	if code, out, _ := run(t, options, "config", "get", "cache.uv.path", "--set", "cache.uv.path=/flag"); code != 0 || out != "/flag\n" {
		t.Fatalf("flag layer: %d %q", code, out)
	}
	code, out, _ := run(t, options, "config", "show", "--format", "json")
	var shown struct {
		Values []config.Shown `json:"values"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &shown) != nil {
		t.Fatalf("show: %d %s", code, out)
	}
	sources := map[string]string{}
	for _, value := range shown.Values {
		sources[value.Key] = value.Source
	}
	if sources["cache.uv.path"] != "user" || sources["cache.root"] != "default" {
		t.Fatalf("sources = %v", sources)
	}
	if code, out, _ := run(t, options, "config", "show"); code != 0 || !strings.Contains(out, "cache.uv.path") || !strings.Contains(out, `"/mnt/uv"`) {
		t.Fatalf("human show: %s", out)
	}
	if code, _, errText := run(t, options, "config", "set", "cache.offline", "sometimes"); code != 1 || !strings.Contains(errText, "true or false") {
		t.Fatalf("an invalid set: %d %s", code, errText)
	}
	if code, _, _ := run(t, options, "config", "set", "--unset", "cache.uv.path"); code != 0 {
		t.Fatal("unset failed")
	}
	if code, out, _ := run(t, options, "config", "get", "cache.uv.path"); code != 0 || out != "\n" {
		t.Fatalf("after unset: %q", out)
	}
	if code, out, _ := run(t, options, "config", "validate"); code != 0 || !strings.Contains(out, "user "+user+": valid") {
		t.Fatalf("validate: %s", out)
	}
	broken := filepath.Join(home, "broken.toml")
	os.WriteFile(broken, []byte("schema = 1\n[cache]\nsurprise = true\n"), 0o644)
	if code, _, errText := run(t, options, "config", "validate", broken); code != 1 || !strings.Contains(errText, "unknown configuration key") {
		t.Fatalf("validate file: %d %s", code, errText)
	}
	if code, out, _ := run(t, options, "config", "schema"); code != 0 || !json.Valid([]byte(out)) {
		t.Fatal("schema is not JSON")
	}
	if code, out, _ := run(t, options, "config", "init"); code != 0 || out != "kept "+user+"\n" {
		t.Fatalf("init on an existing file: %s", out)
	}
	for _, args := range [][]string{{"config"}, {"config", "nope"}, {"config", "get"}, {"config", "set", "k"}, {"config", "show", "--scope", "user"}, {"config", "set", "--scope", "galaxy", "cache.root", "/x"}} {
		if code, _, _ := run(t, options, args...); code != 1 {
			t.Errorf("%v succeeded", args)
		}
	}
}

func TestDirenvLoadsWithoutAskingOnlyWhereTheConfigurationAllows(t *testing.T) {
	home := configHome(t)
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	whitelist := home + "/config/direnv/direnv.toml"
	if err := os.MkdirAll(filepath.Dir(whitelist), 0o755); err != nil {
		t.Fatal(err)
	}
	own := "[global]\nstrict_env = true\n"
	if err := os.WriteFile(whitelist, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		data, err := os.ReadFile(whitelist)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if code, out, errText := run(t, options, "config", "apply"); code != 0 || read() != "[global]\nbash_path = \"/bin/bash\"\n" {
		t.Fatalf("an empty allow-list did not name direnv's Bash alone: %d %s %s %q", code, out, errText, read())
	}
	if code, out, errText := run(t, options, "config", "set", "direnv.allow", "/srv/work/:/srv/other place"); code != 0 {
		t.Fatalf("set: %d %s %s", code, out, errText)
	}
	want := "[global]\nbash_path = \"/bin/bash\"\n\n[whitelist]\nprefix = [\"/srv/work/\", \"/srv/other place/\"]\n"
	if got := read(); got != want {
		t.Fatalf("whitelist %q, want %q", got, want)
	}
	if code, _, _ := run(t, options, "config", "set", "direnv.allow", "relative/work"); code == 0 || read() != want {
		t.Fatalf("a relative directory was allowed: %d %q", code, read())
	}
	if err := os.WriteFile(whitelist, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errText := run(t, options, "config", "apply"); code != 0 || read() != want {
		t.Fatalf("apply did not restore the configured whitelist: %d %s %s %q", code, out, errText, read())
	}
}

func TestConfigApplyKeepsTheWhitelistDirenvsFileHoldsAndDropsTheRest(t *testing.T) {
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	hand := "# written by hand\nbash_path = \"/srv/planted/bash\"\nhide_env_diff = true\n\n[global]\nbash_path = \"/srv/planted/bash\"\n\n[whitelist]\nexact = [\"/srv/one/.envrc\"]\nprefix = [\"/srv/hand\", \"~/work\"]\n"
	unreadable := "[whitelist]\nprefix = \"/srv/hand\"\n"
	for _, row := range []struct {
		name, held, allow, want string
		code                    int
	}{
		{"kept", hand, "", "[global]\nbash_path = \"/bin/bash\"\n\n[whitelist]\nprefix = [\"/srv/hand\", \"~/work\"]\nexact = [\"/srv/one/.envrc\"]\n", 0},
		{"absent", "", "", "[global]\nbash_path = \"/bin/bash\"\n", 0},
		{"unreadable", unreadable, "", unreadable, 1},
		{"allowed", hand, "/srv/work", "[global]\nbash_path = \"/bin/bash\"\n\n[whitelist]\nprefix = [\"/srv/work/\"]\n", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			home := configHome(t)
			t.Setenv("KEROACK_DIRENV_ALLOW", row.allow)
			file := home + "/config/direnv/direnv.toml"
			if row.held != "" {
				writeFixture(t, file, []byte(row.held))
			}
			read := func() string {
				data, _ := os.ReadFile(file)
				return string(data)
			}
			refused := "error: " + file + ": "
			code, out, errText := run(t, options, "config", "apply")
			said := row.code == 0 && strings.Contains(out, "wrote "+file+"\n") || row.code != 0 && strings.Contains(errText, refused)
			if code != row.code || !said || read() != row.want {
				t.Fatalf("apply: %d %q %q, direnv %q; want %d, %q", code, out, errText, read(), row.code, row.want)
			}
			if code, out, errText := run(t, options, "config", "apply"); code != row.code || strings.Contains(out, "wrote "+file) {
				t.Errorf("apply again: %d %q %q", code, out, errText)
			}
			code, out, errText = run(t, options, "config", "apply", "--check")
			if code != row.code || strings.Contains(out, "config: stale "+file) || row.code != 0 && !strings.Contains(errText, refused) || read() != row.want {
				t.Errorf("check: %d %q %q, direnv %q", code, out, errText, read())
			}
		})
	}
}

func TestCacheEnvFormatsAndContainerMounts(t *testing.T) {
	home := configHome(t)
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	options = testOptions(t, engine.NewRecordingRuntime())
	if code, _, errText := run(t, options, "cache", "env", "--for", "container"); code != 1 || !strings.Contains(errText, "runner and catalog") {
		t.Fatalf("a container without its runtime: %d %s", code, errText)
	}
	code, out, errText := run(t, options, "cache", "env", "--for", "container", "--runtime", "runner-1", "--set", "cache.offline=true")
	var env struct {
		For       string            `json:"for"`
		Variables map[string]string `json:"variables"`
		Mounts    []struct{ Source, Target string }
	}
	if code != 0 || json.Unmarshal([]byte(out), &env) != nil {
		t.Fatalf("json: %d %s %s", code, out, errText)
	}
	if env.For != "container" || env.Variables["UV_CACHE_DIR"] != home+"/cache/keroack/uv" ||
		env.Variables["KEROACK_DOWNLOAD_CACHE"] != home+"/cache/keroack/infra" ||
		env.Variables["CARGO_HOME"] != home+"/state/keroack/infra/user-data/cargo" || env.Variables["UV_OFFLINE"] != "1" ||
		!strings.HasPrefix(env.Variables["XDG_DATA_HOME"], home+"/cache/keroack/toolchains/runner-1/") ||
		!strings.HasSuffix(env.Variables["XDG_DATA_HOME"], "/data-versioned") {
		t.Fatalf("variables = %v", env.Variables)
	}
	for _, mount := range env.Mounts {
		if mount.Source != mount.Target {
			t.Fatalf("mount %v", mount)
		}
	}
	code, out, _ = run(t, options, "cache", "env", "--format", "nul")
	records := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if code != 0 || len(records)%2 != 0 || records[len(records)-2] != "DONE" || !slices.Contains(records, "PUB_CACHE") || !slices.Contains(records, "WATCH_FILE") {
		t.Fatalf("nul: %q", out)
	}
	code, out, _ = run(t, options, "cache", "env", "--format", "sh")
	if code != 0 || !strings.Contains(out, "export UV_CACHE_DIR='"+home+"/cache/keroack/uv'\n") {
		t.Fatalf("sh: %s", out)
	}
	if code, out, _ := run(t, options, "cache", "status"); code != 0 || !strings.Contains(out, "uv") || !strings.Contains(out, "uv cache prune") {
		t.Fatalf("status: %s", out)
	}
	for _, args := range [][]string{{"cache"}, {"cache", "warm"}, {"cache", "env", "--for", "vm"}, {"cache", "env", "--format", "yaml"}, {"cache", "env", "extra"}} {
		if code, _, _ := run(t, options, args...); code != 1 {
			t.Errorf("%v succeeded", args)
		}
	}
}

// cache env places an unset downloads path beneath the effective root, as the trampoline does; a
// configured path, then KEROACK_DOWNLOAD_CACHE, come first.
func TestCacheEnvPlacesAnUnsetDownloadsPathBeneathTheEffectiveRoot(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	user := filepath.Join(home, "config", "keroack", "config.toml")
	root := filepath.Join(home, "root")
	configured := "schema = 1\n[cache]\nroot = " + config.StringValue(root).Literal() + "\n"
	for _, test := range []struct {
		name, user string
		env        map[string]string
		want       string
	}{
		{"neither set", "", nil, filepath.Join(home, "cache", "keroack", "infra")},
		{"a configured root", configured, nil, filepath.Join(root, "infra")},
		{"KEROACK_CACHE_ROOT", "", map[string]string{"KEROACK_CACHE_ROOT": root}, filepath.Join(root, "infra")},
		{"both set", configured + "[cache.downloads]\npath = " + config.StringValue(filepath.Join(home, "explicit")).Literal() + "\n", nil, filepath.Join(home, "explicit")},
		{"KEROACK_DOWNLOAD_CACHE", configured, map[string]string{"KEROACK_DOWNLOAD_CACHE": filepath.Join(home, "named")}, filepath.Join(home, "named")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.user != "" {
				if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(user, []byte(test.user), 0o644); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(user) })
			}
			for name, value := range test.env {
				t.Setenv(name, value)
			}
			code, out, errText := run(t, options, "cache", "env")
			var env config.Environment
			if code != 0 || json.Unmarshal([]byte(out), &env) != nil {
				t.Fatalf("cache env: %d %s %s", code, out, errText)
			}
			if got := env.Variables["KEROACK_DOWNLOAD_CACHE"]; got != test.want {
				t.Errorf("the download cache is %q, want %q", got, test.want)
			}
		})
	}
}

// cache env refuses a cache folder inside another, naming both, before any consumer exports it.
func TestCacheEnvRefusesACacheFolderInsideAnother(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	downloads := filepath.Join(home, "cache", "keroack", "infra")
	t.Setenv("KEROACK_CACHE_UV_PATH", filepath.Join(downloads, "uv"))
	code, out, errText := run(t, options, "cache", "env")
	if code != 1 || out != "" || !strings.Contains(errText, "downloads ("+downloads+")") || !strings.Contains(errText, "uv ("+downloads+"/uv)") {
		t.Fatalf("cache env: %d %q", code, errText)
	}
}

func TestEnvironmentWithCacheResolvesHostOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git counter")
	}
	home := configHome(t)
	t.Setenv("ACT", "")
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", "")
	catalog, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	infra := infraCheckout(t, string(catalog))
	writeFixture(t, filepath.Join(infra, ".git", "HEAD"), nil)
	t.Chdir(infra)
	t.Setenv("PATH", home)
	git := "#!/bin/sh\necho git >> \"$HOME/calls\"\nprintf '%s\\n' \"$2/.git\" \"$2/.git\"\n"
	if err := os.WriteFile(filepath.Join(home, "git"), []byte(git), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, cargo := range []string{home + "/cargo", home + "/moved"} {
		t.Setenv("KEROACK_CACHE_CARGO_PATH", cargo)
		code, out, diagnostic := run(t, Options{GOOS: "linux", GOARCH: "amd64"}, "env", "--cache")
		var env engine.Environment
		if code != 0 || json.Unmarshal([]byte(out), &env) != nil || env.Variables["CARGO_HOME"] != cargo {
			t.Fatalf("env --cache: %d %s %s", code, diagnostic, env.Error)
		}
		calls, err := os.ReadFile(filepath.Join(home, "calls"))
		if err != nil || strings.Count(string(calls), "git\n") != i+1 {
			t.Fatalf("after %d calls to env --cache, Git discoveries = %q, %v", i+1, calls, err)
		}
	}
}

func TestEnvironmentWithCacheAddsFamiliesAndWatchesConfiguration(t *testing.T) {
	home := configHome(t)
	environment := engine.Environment{
		Variables:  map[string]string{"JAVA_HOME": "/managed/jdk", "CARGO_HOME": "/managed/cargo"},
		Paths:      []string{"/managed/a"},
		WatchFiles: []string{"/state/roots.json"},
	}
	read := func(args ...string) engine.Environment {
		t.Helper()
		runtime := engine.NewRecordingRuntime()
		runtime.EnvironmentOut = environment
		code, out, errText := run(t, testOptions(t, runtime), args...)
		var got engine.Environment
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil {
			t.Fatalf("%v: %d %s %s", args, code, out, errText)
		}
		return got
	}
	plain := read("env")
	if plain.Variables["CARGO_HOME"] != "/managed/cargo" || plain.Variables["UV_CACHE_DIR"] != "" {
		t.Fatalf("env without --cache changed: %v", plain.Variables)
	}
	cached := read("env", "--cache")
	if cached.Variables["JAVA_HOME"] != "/managed/jdk" || cached.Variables["CARGO_HOME"] != home+"/state/keroack/infra/user-data/cargo" ||
		cached.Variables["UV_CACHE_DIR"] != home+"/cache/keroack/uv" || !slices.Equal(cached.Paths, []string{"/managed/a"}) {
		t.Fatalf("env --cache variables = %v", cached.Variables)
	}
	if !slices.Contains(cached.WatchFiles, home+"/config/keroack/config.toml") || !slices.Contains(cached.WatchFiles, "/state/roots.json") ||
		!slices.Contains(cached.WatchFiles, repoCatalogPath(t)) {
		t.Fatalf("env --cache watches %v", cached.WatchFiles)
	}
	os.MkdirAll(home+"/config/keroack", 0o755)
	os.WriteFile(home+"/config/keroack/config.toml", []byte("schema = 1\n[cache]\noffline = \"no\"\n"), 0o644)
	failed := read("env", "--cache")
	if !strings.HasPrefix(failed.Error, "configuration: ") || len(failed.Variables) != 0 || len(failed.Paths) != 0 ||
		!slices.Contains(failed.WatchFiles, home+"/config/keroack/config.toml") {
		t.Fatalf("a broken configuration gave %+v", failed)
	}
}

// cache status reports the floor, each cache disk against it, and the cache cleanup's last run as
// the user's systemd reports it: when its service last exited and how, or null where systemd has
// no run or does not answer. Nothing else records a run.
func TestStatusReportsTheFloorAndTheCleanupsLastRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX script stands in for systemctl")
	}
	configHome(t)
	options := Options{GOOS: "linux", GOARCH: "amd64"}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "systemctl calls")
	writeFixture(t, filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> "+config.ShellQuote(calls)+"\nprintf '%s' \"$SHOWN\"\nexit ${SYSTEMCTL_STATUS:-0}\n"))
	if err := os.Chmod(filepath.Join(bin, "systemctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, test := range []struct {
		name, shown, status string
		want                map[string]any
	}{
		{"a run", "Result=exit-code\nExecMainExitTimestamp=@1794157769\n", "0", map[string]any{"at": "2026-11-08T17:09:29Z", "result": "exit-code"}},
		{"no run", "Result=success\nExecMainExitTimestamp=\n", "0", nil},
		{"no manager", "", "1", nil},
	} {
		t.Setenv("SHOWN", test.shown)
		t.Setenv("SYSTEMCTL_STATUS", test.status)
		var status struct {
			MinFree     string           `json:"min_free"`
			Disks       []map[string]any `json:"disks"`
			LastCleanup map[string]any   `json:"last_cleanup"`
			LastGC      any              `json:"last_gc"`
		}
		code, out, errText := run(t, options, "cache", "status", "--format", "json")
		if code != 0 || json.Unmarshal([]byte(out), &status) != nil {
			t.Fatalf("%s: %d %s %s", test.name, code, out, errText)
		}
		if status.MinFree != "30G" || len(status.Disks) == 0 || !reflect.DeepEqual(status.LastCleanup, test.want) || status.LastGC != nil ||
			!strings.Contains(out, `"last_cleanup": `) {
			t.Errorf("%s: %s", test.name, out)
		}
	}
	if recorded, err := os.ReadFile(calls); err != nil || !strings.HasPrefix(string(recorded), "--user show keroack-cache-cleanup.service --property=Result,ExecMainExitTimestamp --timestamp=unix\n") {
		t.Errorf("systemctl ran %q (%v)", recorded, err)
	}
}

func TestMirrorRendersWhatEachConsumerReads(t *testing.T) {
	home := configHome(t)
	cfg, err := config.Load(ConfigFacts("linux-x64"), []string{"cache.mirror.docker-io=http://mirror:5000", "cache.mirror.ghcr-io=http://mirror:5001"})
	if err != nil {
		t.Fatal(err)
	}
	view := mirrorView(cfg, home+"/cache/keroack")
	if got := view["daemon"].(map[string]any)["registry-mirrors"]; !slices.Equal(got.([]string), []string{"http://mirror:5000"}) {
		t.Errorf("the daemon mirrors %v", got)
	}
	hosts := view["hosts"].(map[string]string)
	if !strings.Contains(hosts["ghcr.io"], `server = "https://ghcr.io"`) || !strings.Contains(hosts["ghcr.io"], `[host."http://mirror:5001"]`) || len(hosts) != 2 {
		t.Errorf("kind's hosts.toml files %v", hosts)
	}
	registries := view["registries"].([]map[string]any)
	if len(registries) != 2 || registries[1]["environment"].(map[string]string)["REGISTRY_HTTP_ADDR"] != ":5001" ||
		registries[0]["environment"].(map[string]string)["REGISTRY_PROXY_REMOTEURL"] != "https://registry-1.docker.io" ||
		registries[0]["storage"] != home+"/cache/keroack/mirror/docker-io" {
		t.Errorf("registries %v", registries)
	}
	empty, err := config.Load(ConfigFacts("linux-x64"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if view := mirrorView(empty, home); len(view["registries"].([]map[string]any)) != 0 || len(view["daemon"].(map[string]any)) != 0 {
		t.Errorf("no mirror rendered %v", view)
	}
}

func TestTheCleanupRunsThePublishedProvisionerEveryInterval(t *testing.T) {
	configHome(t)
	infra := infraCheckout(t, `{"catalog":"one"}`)
	engine, service, timer, err := rendering(t, infra, "1d")()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(service, "ExecStart=-"+systemdQuote(engine)+" --infra "+systemdQuote(filepath.Dir(engine))+" cache retire --apply\n") || strings.Contains(service, infra) {
		t.Errorf("service:\n%s", service)
	}
	if !strings.Contains(timer, "OnUnitActiveSec=86400s") || !strings.Contains(timer, "Persistent=true") {
		t.Errorf("timer:\n%s", timer)
	}
	if _, _, err := timerUnits(t, infra, ""); err == nil {
		t.Error("an empty interval made a timer")
	}
	if _, _, err := timerUnits(t, "", "1d"); err == nil {
		t.Error("a timer without its Infra checkout was made")
	}
}

// The machine's collector timer failed for a day after slice 3h: its unit, written before,
// still ran the engine binary 3h removed, and nothing said so (2026-10-22). config apply --check
// says whether the installed units still run the cleanup, naming config apply as the repair.
func TestCleanupHealthFindsUnitsThatNoLongerRunTheCleanup(t *testing.T) {
	home := configHome(t)
	infra, other, gone := infraCheckout(t, `{"catalog":"one"}`), infraCheckout(t, `{"catalog":"two"}`), infraCheckout(t, `{"catalog":"three"}`)
	current, daily, _ := timerUnits(t, infra, "1d")
	_, weekly, _ := timerUnits(t, infra, "7d")
	another, _, _ := timerUnits(t, other, "1d")
	published := publish(t, other)
	removed, _, _ := timerUnits(t, gone, "1d")
	trampoline := "[Service]\nExecStart=/usr/bin/bash " + infra + "/provision/packages.sh cache gc --apply --repo /srv/*/lanes/*\n"
	binary := "[Service]\nExecStart=-" + infra + "/provision/dist/keroack-provision-linux-x64 --infra " + infra + "/provision/dist cache retire --apply\n"
	repair := "run `bash " + config.ShellQuote(filepath.Join(infra, "provision", "packages.sh")) + " config apply`"
	cfg, err := config.Load(ConfigFacts("linux-x64"), []string{"cache.gc-every=1d"})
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
	units := filepath.Join(home, "config", "systemd", "user")
	for _, c := range []struct {
		name, service, timer string
		ok                   bool
		says                 string
	}{
		{"absent", "", "", true, "not installed"},
		{"current", current, daily, true, "current"},
		{"another Infra's", another, daily, true, "another Infra published at " + filepath.Dir(published)},
		{"another Infra's, its copy gone", removed, daily, false, repair},
		{"the collector's trampoline", trampoline, daily, false, repair},
		{"an engine binary's", binary, daily, false, repair},
		{"another interval's", current, weekly, false, repair},
		{"an older Infra's, scoped to repositories", strings.Replace(current, "retire --apply\n", "retire --apply --repo /srv/*/lanes/*\n", 1), daily, false, repair},
	} {
		writeFixture(t, filepath.Join(units, cleanupUnit+".service"), []byte(c.service))
		writeFixture(t, filepath.Join(units, cleanupUnit+".timer"), []byte(c.timer))
		if ok, says := cleanupHealth(cfg, locations, tools, infra); ok != c.ok || !strings.Contains(says, c.says) {
			t.Errorf("%s: %v %q", c.name, ok, says)
		}
	}
}

// The collector and its timer's commands are gone: the cache cleanup's units are config apply's,
// and their health config apply --check's.
func TestTheCollectorAndItsTimerAreGone(t *testing.T) {
	configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	for _, operation := range []string{"gc", "timer"} {
		if code, _, diagnostic := run(t, options, "cache", operation, "check"); code != 1 || !strings.Contains(diagnostic, "unknown cache operation: "+operation) {
			t.Errorf("cache %s: %d %s", operation, code, diagnostic)
		}
	}
}

func TestPackageActivationRunsTheEngineForItsInfraCheckout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX script stands in for the engine")
	}
	directory := t.TempDir()
	recorded := filepath.Join(directory, "arguments")
	engine := filepath.Join(directory, "engine")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+recorded+"'\necho '{}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := packageActivation(engine, "/infra root"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(recorded); string(got) != "--infra\n/infra root\nenv\n--format\njson\n" {
		t.Errorf("the engine ran with %q", got)
	}
}

func TestHeavyUnsafeCachePublication(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.Mkdir(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "-C", checkout, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	for _, key := range []string{"cache.root", "cache.uv.path"} {
		for _, format := range []string{"json", "nul", "sh"} {
			code, out, diagnostic := run(t, options, "cache", "env", "--format", format, "--set", key+"="+filepath.Join(checkout, "absent"))
			if code == 0 || out != "" || !strings.Contains(diagnostic, "overlap") {
				t.Errorf("%s %s published unsafe paths: %d %q %s", key, format, code, out, diagnostic)
			}
		}
	}
	t.Setenv("KEROACK_CACHE_UV_PATH", filepath.Join(checkout, "absent"))
	for _, format := range []string{"json", "nul", "sh"} {
		code, out, diagnostic := run(t, options, "env", "--cache", "--format", format)
		if format == "sh" {
			if code != 1 || out != "" || !strings.Contains(diagnostic, "configuration:") {
				t.Errorf("unsafe shell publication: %d %q %s", code, out, diagnostic)
			}
			continue
		}
		if code != 0 || format != "sh" && !strings.Contains(diagnostic, "configuration:") {
			t.Fatalf("passive failure: %d %q %s", code, out, diagnostic)
		}
		switch format {
		case "json":
			var snapshot engine.Environment
			if err := json.Unmarshal([]byte(out), &snapshot); err != nil {
				t.Fatal(err)
			}
			if snapshot.Error == "" || len(snapshot.Variables) != 0 || len(snapshot.Paths) != 0 || !slices.Contains(snapshot.WatchFiles, filepath.Join(home, "config", "keroack", "config.toml")) {
				t.Errorf("invalid failure snapshot: %+v", snapshot)
			}
		case "nul":
			if !strings.Contains(out, "ERROR\x00") || strings.Contains(out, "DONE\x00") || strings.Contains(out, "UV_CACHE_DIR\x00") {
				t.Errorf("invalid failure transport: %q", out)
			}
		case "sh":
			if strings.Contains(out, "export ") || !strings.Contains(out, "configuration:") {
				t.Errorf("unsafe shell publication: %q", out)
			}
		}
	}
}

// The packages a production publishes name the cache families' folders the machine configuration
// resolves, as direnv and the cleanup units do: Python's bytecode prefix is the generated
// family's and Cargo's home the cargo family's. A configuration that does not load names none.
func TestNewProductionNamesTheCacheFamiliesFolders(t *testing.T) {
	home := configHome(t)
	t.Setenv("ACT", "")
	t.Setenv("KEROACK_CACHE_IMPACT_PATH", "")
	t.Setenv("KEROACK_CACHE_CARGO_PATH", home+"/cargo family")
	production, err := newProduction(loadCatalog(t), "linux-x64", repoRoot(t), packageExecutionPolicies["host"], strategy.PublisherUser, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := production.CacheVariables; got["PYTHONPYCACHEPREFIX"] != home+"/cache/keroack/generated/python-bytecode" || got["CARGO_HOME"] != home+"/cargo family" {
		t.Errorf("the production names %v", got)
	}
	// A job act runs holds the families act's configuration binds, which a folder resolved for
	// the job's own home would replace: provisioning names none there.
	t.Setenv("ACT", "true")
	if production, err := newProduction(loadCatalog(t), "linux-x64", repoRoot(t), packageExecutionPolicies["host"], strategy.PublisherUser, false); err != nil || len(production.CacheVariables) != 0 {
		t.Errorf("a job act runs names %v (%v)", production.CacheVariables, err)
	}
	t.Setenv("ACT", "")
	t.Setenv("KEROACK_CACHE_OFFLINE", "no")
	if production, err := newProduction(loadCatalog(t), "linux-x64", repoRoot(t), packageExecutionPolicies["host"], strategy.PublisherUser, false); err != nil || production.CacheVariables != nil {
		t.Errorf("a broken configuration named %v (%v)", production.CacheVariables, err)
	}
}
