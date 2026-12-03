package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestDocumentReadsTheSubsetAndRefusesTheRest(t *testing.T) {
	doc, err := parseDocument("# note\nschema = 1 # kept\n\n[cache]\nroot = \"/r \\\"x\\\"\"\noffline = true\n[cache.uv]\npath = '/u'\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Value{
		"schema":        {Kind: Integer, Number: 1},
		"cache.root":    StringValue(`/r "x"`),
		"cache.offline": {Kind: Boolean, Boolean: true},
		"cache.uv.path": StringValue("/u"),
	}
	if got := doc.values(); !reflect.DeepEqual(got, want) {
		t.Fatalf("values = %#v", got)
	}
	for _, text := range []string{
		"a = 1\na = 2\n",
		"[t]\n[t]\n",
		"a = [1]\n",
		"a.b = 1\n",
		"a = 1.5\n",
		"[[t]]\n",
		"a = \"open\n",
		"a = 1 trailing\n",
		"a = 01\n",
		"[a]\nb = 1\n[a.b]\n",
	} {
		if _, err := parseDocument(text); err == nil {
			t.Errorf("parsed %q", text)
		}
	}
}

func TestEditsKeepEveryOtherLine(t *testing.T) {
	text := "# head\nschema = 1\n\n[cache] # policy\n# the root\nroot = \"\" # empty means default\n\n[cache.uv]\npath = \"\"\n"
	doc, _ := parseDocument(text)
	out := doc.set("cache.root", StringValue("/c"))
	if want := strings.Replace(text, `root = "" #`, `root = "/c" #`, 1); out != want {
		t.Fatalf("replace:\n%s", out)
	}
	doc, _ = parseDocument(out)
	out = doc.set("cache.offline", Value{Kind: Boolean, Boolean: true})
	if !strings.Contains(out, "root = \"/c\" # empty means default\noffline = true\n\n[cache.uv]") {
		t.Fatalf("insert in table:\n%s", out)
	}
	doc, _ = parseDocument(out)
	out = doc.set("cache.pub.path", StringValue("/pub"))
	if !strings.HasSuffix(out, "path = \"\"\n\n[cache.pub]\npath = \"/pub\"\n") {
		t.Fatalf("new table:\n%s", out)
	}
	doc, _ = parseDocument(out)
	out, removed := doc.unset("cache.offline")
	if !removed || strings.Contains(out, "offline") || !strings.Contains(out, "# the root\n") {
		t.Fatalf("unset:\n%s", out)
	}
	if v := StringValue("a\"b\\c\n\x01"); v.Literal() != `"a\"b\\c\n\u0001"` {
		t.Fatalf("literal = %s", v.Literal())
	}
	round, _, err := parseValue(StringValue("a\"b\\c\n\x01").Literal())
	if err != nil || round.Text != "a\"b\\c\n\x01" {
		t.Fatalf("round trip = %q %v", round.Text, err)
	}
}

func TestSchemaCoversExactlyTheDefaults(t *testing.T) {
	schema, err := LoadSchema()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseDocument(defaultsTOML)
	if err != nil {
		t.Fatal(err)
	}
	var defaults []string
	for key := range doc.values() {
		defaults = append(defaults, key)
	}
	sort.Strings(defaults)
	if !reflect.DeepEqual(defaults, schema.Keys()) {
		t.Fatalf("defaults %v, schema %v", defaults, schema.Keys())
	}
	if err := schema.Validate(doc.values(), true); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, family := range Families {
		names = append(names, family.Name)
		if _, ok := schema.Key("cache." + family.Name + ".path"); !ok {
			t.Errorf("schema lacks family %s", family.Name)
		}
	}
	// Settings that are not a family's: the registry mirrors.
	names = append(names, "mirror")
	for _, key := range schema.Keys() {
		if parts := strings.Split(key, "."); len(parts) == 3 && !contains(names, parts[1]) {
			t.Errorf("schema family %s has no definition", parts[1])
		}
	}
	for _, bad := range []struct {
		key  string
		text string
	}{{"cache.min-free", "30"}, {"cache.min-free", "0G"}, {"cache.offline", "yes"}, {"cache.uv.path", "relative"}, {"cache.gc-every", "1w"}, {"cache.nope", "x"}, {"cache.docker.keep", "2"}, {"cache.docker.budget", "40G"},
		{"cache.mirror.docker-io", "mirror:5000"}, {"cache.mirror.ghcr-io", "http://mirror:5000/path"}} {
		if _, err := schema.Parse(bad.key, bad.text); err == nil {
			t.Errorf("accepted %s=%s", bad.key, bad.text)
		}
	}
	// config.toml holds no budgets, and a max-age only where systemd-tmpfiles or retirement reads it.
	for _, family := range Families {
		if _, ok := schema.Key("cache." + family.Name + ".budget"); ok {
			t.Errorf("%s takes a budget", family.Name)
		}
		_, aged := schema.Key("cache." + family.Name + ".max-age")
		if read := family.Cleanup.Ages() || slices.Contains([]string{"toolchains", "pre-commit"}, family.Name); aged != read {
			t.Errorf("%s takes a max-age: %t, read: %t", family.Name, aged, read)
		}
	}
	if _, err := schema.Parse("cache.uv.path", `C:\cache`); err != nil {
		t.Errorf("Windows path refused: %v", err)
	}
	if err := schema.Validate(map[string]Value{"cache.offline": {Kind: Boolean}}, true); err == nil {
		t.Error("a file without schema validated")
	}
	if err := schema.Validate(map[string]Value{"schema": {Kind: Integer, Number: 2}}, true); err == nil {
		t.Error("schema 2 validated")
	}
}

func contains(list []string, item string) bool {
	for _, entry := range list {
		if entry == item {
			return true
		}
	}
	return false
}

func TestLayerPathsFollowEachPlatform(t *testing.T) {
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	for _, test := range []struct {
		facts Facts
		want  Paths
		root  string
	}{
		{Facts{Platform: "linux-x64", Home: "/h", Getenv: env(nil)}, Paths{System: "/etc/keroack/config.toml", User: "/h/.config/keroack/config.toml"}, "/h/.cache/keroack"},
		{Facts{Platform: "linux-arm64", Home: "/h", XDGConfigHome: "/x", XDGCacheHome: "/xc", Getenv: env(map[string]string{"KEROACK_CONFIG": "/f.toml"})}, Paths{System: "/etc/keroack/config.toml", User: "/x/keroack/config.toml", File: "/f.toml"}, "/xc/keroack"},
		{Facts{Platform: "macos-arm64", Home: "/Users/u"}, Paths{System: "/Library/Application Support/xyz.keroack.infra/config.toml", User: "/Users/u/Library/Application Support/xyz.keroack.infra/config.toml"}, "/Users/u/Library/Caches/xyz.keroack.infra"},
		{Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}, Paths{System: `C:\ProgramData\Keroack\config.toml`, User: `C:\Users\u\AppData\Local\Keroack\config.toml`}, `C:\Users\u\AppData\Local\Keroack\Cache`},
	} {
		got, err := LayerPaths(test.facts)
		if err != nil || got != test.want {
			t.Errorf("%s: %+v %v", test.facts.Platform, got, err)
		}
		root, err := DefaultRoot(test.facts)
		if err != nil || root != test.root {
			t.Errorf("%s root: %s %v", test.facts.Platform, root, err)
		}
	}
	for _, facts := range []Facts{
		{Platform: "linux-x64", Home: "relative"},
		{Platform: "linux-x64", Home: "/h", XDGConfigHome: "x"},
		{Platform: "windows-x64", LocalAppData: `C:\l`},
		{Platform: "linux-x64", Home: "/h", Getenv: env(map[string]string{"KEROACK_CONFIG": "rel.toml"})},
		{Platform: "plan9-x64", Home: "/h"},
	} {
		if _, err := LayerPaths(facts); err == nil {
			t.Errorf("accepted %+v", facts)
		}
	}
}

func fixture(t *testing.T, env map[string]string) Facts {
	t.Helper()
	home := t.TempDir()
	return Facts{Platform: "linux-x64", Home: home, XDGConfigHome: filepath.Join(home, "config"), XDGCacheHome: filepath.Join(home, "cache"), Getenv: func(k string) string { return env[k] }}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLayersApplyLowestFirst(t *testing.T) {
	env := map[string]string{}
	facts := fixture(t, env)
	named := filepath.Join(facts.Home, "named.toml")
	env["KEROACK_CONFIG"] = named
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := cfg.Paths.User
	write(t, user, "schema = 1\n[cache]\nmin-free = \"10G\"\ngc-every = \"2h\"\noffline = true\n[cache.uv]\npath = \"/user/uv\"\n")
	write(t, named, "schema = 1\n[cache]\ngc-every = \"3h\"\n[cache.uv]\npath = \"/named/uv\"\n")
	env["KEROACK_CACHE_UV_PATH"] = "/env/uv"
	env["KEROACK_CACHE_OFFLINE"] = "false"
	cfg, err = Load(facts, []string{"cache.uv.path=/flag/uv"})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ key, value, source string }{
		{"cache.root", "", "default"},
		{"cache.min-free", "10G", "user"},
		{"cache.gc-every", "3h", "file"},
		{"cache.offline", "false", "environment"},
		{"cache.uv.path", "/flag/uv", "flag"},
	} {
		value, source, err := cfg.Get(check.key)
		if err != nil || value.Plain() != check.value || source != check.source {
			t.Errorf("%s = %s from %s (%v)", check.key, value.Plain(), source, err)
		}
	}
	env["KEROACK_CACHE_OFFLINE"] = "maybe"
	if _, err := Load(facts, nil); err == nil {
		t.Error("an invalid environment value loaded")
	}
	delete(env, "KEROACK_CACHE_OFFLINE")
	write(t, named, "schema = 1\n[cache]\nsurprise = 1\n")
	if _, err := Load(facts, nil); err == nil || !strings.Contains(err.Error(), "unknown configuration key") {
		t.Errorf("an unknown key loaded: %v", err)
	}
	os.Remove(named)
	if err := os.Symlink(user, named); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(facts, nil); err == nil {
		t.Error("a symlinked layer loaded")
	}
}

func TestWritesKeepCommentsAndSerialize(t *testing.T) {
	facts := fixture(t, map[string]string{})
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	path, created, err := cfg.Init(ScopeUser)
	if err != nil || !created || path != cfg.Paths.User {
		t.Fatalf("init: %s %v %v", path, created, err)
	}
	if _, created, _ := cfg.Init(ScopeUser); created {
		t.Fatal("init rewrote an existing file")
	}
	if _, err := cfg.Set(ScopeUser, "cache.uv.path", StringValue("/mnt/uv")); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "# uv's cache (UV_CACHE_DIR).") || !strings.Contains(string(data), "[cache.uv]\npath = \"/mnt/uv\"\n") {
		t.Fatalf("set lost the file's notes:\n%s", data)
	}
	if _, err := cfg.Set(ScopeUser, "cache.uv.path", StringValue("relative")); err == nil {
		t.Fatal("an invalid value was written")
	}
	if _, err := cfg.Set(ScopeUser, "schema", Value{Kind: Integer, Number: 1}); err == nil {
		t.Fatal("schema was set by hand")
	}
	var wait sync.WaitGroup
	paths := []string{"/c/1", "/c/2", "/c/3", "/c/4", "/c/5", "/c/6", "/c/7", "/c/8"}
	families := []string{"pub", "npm", "gradle", "go-mod", "go-build", "act", "generated", "toolchains"}
	for i := range paths {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := cfg.Set(ScopeUser, "cache."+families[i]+".path", StringValue(paths[i])); err != nil {
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	reloaded, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, family := range families {
		if value, source, _ := reloaded.Get("cache." + family + ".path"); value.Text != paths[i] || source != "user" {
			t.Errorf("%s path = %s from %s", family, value.Text, source)
		}
	}
	if _, err := reloaded.Unset(ScopeUser, "cache.uv.path"); err != nil {
		t.Fatal(err)
	}
	reloaded, _ = Load(facts, nil)
	// The key's line is gone, so the defaults' value applies again.
	if value, source, _ := reloaded.Get("cache.uv.path"); value.Text != "" || source != "default" {
		t.Errorf("unset left %q from %s", value.Text, source)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".config.toml.") {
			t.Errorf("left a temporary file: %s", entry.Name())
		}
	}
}

func TestEnvSetsEachFamilysOwnVariables(t *testing.T) {
	env := map[string]string{}
	facts := fixture(t, env)
	locations := Locations{Downloads: "/engine/downloads", CargoHome: "/engine/cargo", BillableLedgers: "/engine/billable"}
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	host, err := cfg.Env("host", locations, Runtime{})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(facts.XDGCacheHome, "keroack")
	want := map[string]string{
		"KEROACK_DOWNLOAD_CACHE":           "/engine/downloads",
		"CARGO_HOME":                       "/engine/cargo",
		"CARGO_CACHE_AUTO_CLEAN_FREQUENCY": "1 day",
		"UV_CACHE_DIR":                     root + "/uv",
		"PUB_CACHE":                        root + "/pub",
		"PRE_COMMIT_HOME":                  root + "/pre-commit",
		"PYTHONPYCACHEPREFIX":              root + "/generated/python-bytecode",
		"RUFF_CACHE_DIR":                   root + "/ruff",
		"SCCACHE_DIR":                      root + "/sccache",
		"GOMODCACHE":                       root + "/go-mod",
		"GOCACHE":                          root + "/go-build",
		"GRADLE_USER_HOME":                 root + "/gradle",
		"npm_config_cache":                 root + "/npm",
		"KEROACK_CACHE_IMPACT_PATH":        root + "/impact",
	}
	if !reflect.DeepEqual(host.Variables, want) {
		t.Fatalf("host variables = %v", host.Variables)
	}
	if host.Mounts != nil || host.Root != root || len(host.Families) != len(Families) {
		t.Fatalf("host = %+v", host)
	}
	env["KEROACK_CACHE_OFFLINE"] = "true"
	env["KEROACK_CACHE_ROOT"] = "/r"
	cfg, _ = Load(facts, []string{"cache.uv.path=/disk/uv"})
	runtime := Runtime{Runner: "runner-1", Catalog: "0123456789abcdef"}
	container, err := cfg.Env("container", locations, runtime)
	if err != nil {
		t.Fatal(err)
	}
	if container.Variables["UV_CACHE_DIR"] != "/disk/uv" || container.Variables["PUB_CACHE"] != "/r/pub" ||
		container.Variables["UV_OFFLINE"] != "1" || container.Variables["CARGO_NET_OFFLINE"] != "true" ||
		container.Variables["PRE_COMMIT_HOME"] != "/r/pre-commit/runtimes/runner-1/0123456789abcdef" ||
		container.Variables["XDG_DATA_HOME"] != "/r/toolchains/runner-1/0123456789abcdef/data-versioned" ||
		container.Variables["XDG_STATE_HOME"] != "/r/toolchains/runner-1/0123456789abcdef/state" {
		t.Fatalf("container variables = %v", container.Variables)
	}
	// Cargo builds in each checkout's own build directory, on the host and in a container.
	for _, env := range []Environment{host, container} {
		if built, set := env.Variables["CARGO_BUILD_BUILD_DIR"]; set {
			t.Errorf("%s builds Cargo per checkout path in %s", env.For, built)
		}
	}
	mounted := map[string]bool{}
	for _, mount := range container.Mounts {
		if mount.Source != mount.Target {
			t.Errorf("mount %+v is not at its own path", mount)
		}
		mounted[mount.Source] = true
	}
	// A run's billable ledger lies in one directory the engine names, which its jobs reach at its
	// own path.
	if host.BillableLedgers != "/engine/billable" || container.BillableLedgers != "/engine/billable" {
		t.Errorf("billable ledgers named %q on the host, %q in a container", host.BillableLedgers, container.BillableLedgers)
	}
	// A lane's recording merges into the impact family, which its job reaches at its own path.
	for _, path := range []string{"/disk/uv", "/r/pre-commit/runtimes/runner-1/0123456789abcdef", "/r/toolchains/runner-1/0123456789abcdef", "/engine/downloads", "/engine/billable", "/r/impact"} {
		if !mounted[path] {
			t.Errorf("%s is not mounted: %v", path, container.Mounts)
		}
	}
	if mounted["/r/pre-commit"] || mounted["/r/toolchains"] || mounted["/r/cargo-build"] {
		t.Errorf("a runtime family is mounted whole: %v", container.Mounts)
	}
	if _, err := cfg.Env("vm", locations, runtime); err == nil {
		t.Error("an unknown target")
	}
	windows := Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}
	wincfg, err := Load(windows, nil)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := wincfg.Env("container", Locations{Downloads: `C:\Users\u\AppData\Local\Keroack\Cache\infra`}, Runtime{Runner: "runner-1", Catalog: "0123456789abcdef", Root: "/var/cache/keroack"})
	if err != nil {
		t.Fatal(err)
	}
	if mapped.Variables["UV_CACHE_DIR"] != "/var/cache/keroack/uv" || mapped.Variables["KEROACK_DOWNLOAD_CACHE"] != "/var/cache/keroack/downloads" ||
		mapped.Variables["XDG_DATA_HOME"] != "/var/cache/keroack/toolchains/data-versioned" || mapped.Variables["PRE_COMMIT_HOME"] != "/var/cache/keroack/pre-commit" {
		t.Fatalf("mapped variables = %v", mapped.Variables)
	}
	for _, mount := range mapped.Mounts {
		if !strings.HasPrefix(mount.Target, "/var/cache/keroack/") || !strings.HasPrefix(mount.Source, `C:\`) {
			t.Errorf("mapped mount %+v", mount)
		}
	}
	for _, bad := range []Runtime{{}, {Runner: "runner-1"}, {Runner: "../up", Catalog: "0123456789abcdef"}, {Runner: "Runner", Catalog: "c"}, {Runner: "r", Catalog: "c", Root: "relative"}, {Runner: "r", Catalog: "c", Root: "/a/../b"}} {
		if _, err := cfg.Env("container", locations, bad); err == nil {
			t.Errorf("container runtime %+v accepted", bad)
		}
	}
	env["KEROACK_CACHE_ROOT"] = "relative"
	if _, err := Load(facts, nil); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load(facts, nil)
	if _, err := cfg.Env("host", locations, Runtime{}); err == nil {
		t.Error("a relative root")
	}
}

// An unset downloads path is the effective root's infra on every platform; a configured path,
// then the download cache the engine names, come first.
func TestAnUnsetDownloadsPathLiesBeneathTheEffectiveRoot(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "root")
	configured := "schema = 1\n[cache]\nroot = " + StringValue(root).Literal() + "\n"
	explicit := configured + "[cache.downloads]\npath = " + StringValue(filepath.Join(home, "explicit")).Literal() + "\n"
	linux := Facts{Platform: "linux-x64", Home: home}
	xdg := Facts{Platform: "linux-x64", Home: home, XDGCacheHome: filepath.Join(home, "xdg")}
	macos := Facts{Platform: "macos-arm64", Home: "/Users/u"}
	windows := Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}
	for _, test := range []struct {
		name      string
		facts     Facts
		user      string
		env       map[string]string
		locations Locations
		want      string
	}{
		{"neither set", linux, "", nil, Locations{}, filepath.Join(home, ".cache", "keroack", "infra")},
		{"neither set, XDG_CACHE_HOME", xdg, "", nil, Locations{}, filepath.Join(home, "xdg", "keroack", "infra")},
		{"a configured root", linux, configured, nil, Locations{}, filepath.Join(root, "infra")},
		{"KEROACK_CACHE_ROOT", linux, "", map[string]string{"KEROACK_CACHE_ROOT": root}, Locations{}, filepath.Join(root, "infra")},
		{"both set", linux, explicit, nil, Locations{}, filepath.Join(home, "explicit")},
		{"KEROACK_CACHE_DOWNLOADS_PATH", linux, configured, map[string]string{"KEROACK_CACHE_DOWNLOADS_PATH": filepath.Join(home, "variable")}, Locations{}, filepath.Join(home, "variable")},
		{"the download cache the engine names", linux, configured, nil, Locations{Downloads: filepath.Join(home, "named")}, filepath.Join(home, "named")},
		{"a configured path before the engine's", linux, explicit, nil, Locations{Downloads: filepath.Join(home, "named")}, filepath.Join(home, "explicit")},
		{"macOS, neither set", macos, "", nil, Locations{}, "/Users/u/Library/Caches/xyz.keroack.infra/infra"},
		{"macOS, KEROACK_CACHE_ROOT", macos, "", map[string]string{"KEROACK_CACHE_ROOT": "/Volumes/cache"}, Locations{}, "/Volumes/cache/infra"},
		{"Windows, neither set", windows, "", nil, Locations{}, `C:\Users\u\AppData\Local\Keroack\Cache\infra`},
		{"Windows, KEROACK_CACHE_ROOT", windows, "", map[string]string{"KEROACK_CACHE_ROOT": `D:\cache`}, Locations{}, `D:\cache\infra`},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := test.facts
			facts.Getenv = func(name string) string { return test.env[name] }
			if test.user != "" {
				user := filepath.Join(home, ".config", "keroack", "config.toml")
				write(t, user, test.user)
				t.Cleanup(func() { _ = os.Remove(user) })
			}
			cfg, err := Load(facts, nil)
			if err != nil {
				t.Fatal(err)
			}
			env, err := cfg.Env("host", test.locations, Runtime{})
			if got := env.Variables["KEROACK_DOWNLOAD_CACHE"]; err != nil || got != test.want {
				t.Errorf("the download cache is %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

// A container mounts the download cache alone, never the cache root that holds every other family.
func TestAContainerMountsTheDownloadCacheNotTheCacheRoot(t *testing.T) {
	for _, test := range []struct {
		facts     Facts
		root      string
		downloads string
	}{
		{Facts{Platform: "macos-arm64", Home: "/Users/u"}, "", "/Users/u/Library/Caches/xyz.keroack.infra/infra"},
		{Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}, "/var/cache/keroack", `C:\Users\u\AppData\Local\Keroack\Cache\infra`},
	} {
		cfg, err := Load(test.facts, nil)
		if err != nil {
			t.Fatal(err)
		}
		env, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner-1", Catalog: "0123456789abcdef", Root: test.root})
		if err != nil {
			t.Fatal(err)
		}
		sources := []string{}
		for _, mount := range env.Mounts {
			sources = append(sources, mount.Source)
		}
		if !slices.Contains(sources, test.downloads) || slices.Contains(sources, env.Root) {
			t.Errorf("%s mounts %v, want the download cache %s and not the root %s", test.facts.Platform, sources, test.downloads, env.Root)
		}
	}
}

// No resolved cache folder, the engine's included, equals or holds another: a cleaner of one would
// sweep the other's entries. The cache root holds them all and is no family's folder.
func TestNestedCacheFoldersAreRefused(t *testing.T) {
	macos := Facts{Platform: "macos-arm64", Home: "/Users/u"}
	windows := Facts{Platform: "windows-x64", Home: `C:\Users\u`, LocalAppData: `C:\Users\u\AppData\Local`, ProgramData: `C:\ProgramData`}
	for _, test := range []struct {
		name  string
		facts Facts
		sets  []string
		env   map[string]string
		outer string
		inner string
	}{
		{"the default layout, Linux", Facts{}, nil, nil, "", ""},
		{"the default layout, macOS", macos, nil, nil, "", ""},
		{"the default layout, Windows", windows, nil, nil, "", ""},
		{"families placed beside the root and elsewhere", Facts{}, []string{"cache.root=/r", "cache.downloads.path=/r/infra", "cache.uv.path=/disk/uv", "cache.pub.path=/home/u/.pub-cache"}, nil, "", ""},
		{"downloads at the root", Facts{}, []string{"cache.root=/r", "cache.downloads.path=/r"}, nil, "downloads (/r)", "engine (/r/engine)"},
		{"a family inside the download cache", Facts{}, []string{"cache.root=/r", "cache.uv.path=/r/infra/uv"}, nil, "downloads (/r/infra)", "uv (/r/infra/uv)"},
		{"two families in one folder", Facts{}, []string{"cache.npm.path=/disk/shared", "cache.pub.path=/disk/shared"}, nil, "pub (/disk/shared)", "npm (/disk/shared)"},
		{"a family inside the engine folder", Facts{}, []string{"cache.root=/r", "cache.go-build.path=/r/engine/go-build"}, nil, "go-build (/r/engine/go-build)", "engine (/r/engine)"},
		{"the engine folder KEROACK_ENGINE_CACHE names inside a family", Facts{}, []string{"cache.root=/r"}, map[string]string{"KEROACK_ENGINE_CACHE": "/r/generated/engine"}, "generated (/r/generated)", "engine (/r/generated/engine)"},
		{"a Windows family inside another, spelled otherwise", windows, []string{`cache.root=D:\r`, `cache.uv.path=d:/R/Infra/uv`}, nil, `downloads (D:\r\infra)`, "uv (d:/R/Infra/uv)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			facts := test.facts
			if facts.Platform == "" {
				facts = fixture(t, test.env)
			} else {
				facts.Getenv = func(name string) string { return test.env[name] }
			}
			cfg, err := Load(facts, test.sets)
			if err != nil {
				t.Fatal(err)
			}
			_, err = cfg.Env("host", Locations{}, Runtime{})
			if test.outer == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.outer) || !strings.Contains(err.Error(), test.inner) {
				t.Fatalf("got %v, want a refusal naming %s and %s", err, test.outer, test.inner)
			}
		})
	}
}

func TestSizes(t *testing.T) {
	for size, want := range map[string]int64{"": 0, "1K": 1024, "30G": 30 << 30, "2T": 2 << 40} {
		if got, err := Bytes(size); err != nil || got != want {
			t.Errorf("%s = %d %v", size, got, err)
		}
	}
	for _, size := range []string{"G", "1X", "-1G"} {
		if _, err := Bytes(size); err == nil {
			t.Errorf("accepted %s", size)
		}
	}
	if EnvironmentName("cache.pre-commit.path") != "KEROACK_CACHE_PRE_COMMIT_PATH" {
		t.Error(EnvironmentName("cache.pre-commit.path"))
	}
	if ShellQuote("it's") != `'it'\''s'` {
		t.Error(ShellQuote("it's"))
	}
}

func TestCargoFrequencyIsCargosOwnSpelling(t *testing.T) {
	for every, want := range map[string]string{"1d": "1 day", "7d": "7 days", "12h": "12 hours", "1m": "1 minute", "never": "never", "always": "always"} {
		if got := cargoFrequency(every); got != want {
			t.Errorf("cargoFrequency(%q) = %q, want %q", every, got, want)
		}
	}
	facts := fixture(t, map[string]string{})
	if _, err := Load(facts, []string{"cache.cargo.clean-every=1w"}); err == nil {
		t.Error("an interval Cargo cannot read was accepted")
	}
	cfg, err := Load(facts, []string{"cache.cargo.clean-every=never"})
	if err != nil {
		t.Fatal(err)
	}
	host, err := cfg.Env("host", Locations{}, Runtime{})
	if err != nil {
		t.Fatal(err)
	}
	if host.Variables["CARGO_CACHE_AUTO_CLEAN_FREQUENCY"] != "never" {
		t.Errorf("clean-every never gave %q", host.Variables["CARGO_CACHE_AUTO_CLEAN_FREQUENCY"])
	}
}
