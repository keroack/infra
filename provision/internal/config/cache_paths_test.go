package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	_ "github.com/keroack/infra/provision/internal/gittest"
)

func cacheRepository(t *testing.T, root string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func TestHeavyCachePathAdmission(t *testing.T) {
	base := t.TempDir()
	checkout := filepath.Join(base, "checkout")
	cacheRepository(t, checkout, "init", "-q")
	safe := filepath.Join(base, "safe cache")
	if err := os.MkdirAll(filepath.Join(safe, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(checkout, "alias")
	if err := os.Symlink(filepath.Join(safe, "nested"), alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(safe, "missing", "suffix")
	ordered := alias + string(filepath.Separator) + ".." + string(filepath.Separator) + "cache"
	// Preserve capacity as well as values: admission must not append into caller storage.
	storage := []string{missing, alias, safe, alias, ordered, "sentinel"}
	paths := storage[:5]
	checkouts := []string{checkout}
	original := slices.Clone(storage)
	if err := AdmitCachePaths(paths, checkouts...); err != nil {
		t.Fatal(err)
	}
	physicalSafe, err := filepath.EvalSymlinks(safe)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(physicalSafe, "missing", "suffix"), filepath.Join(physicalSafe, "nested"), physicalSafe, filepath.Join(physicalSafe, "nested"), filepath.Join(physicalSafe, "cache")}
	admitted, err := AdmitPhysicalCachePaths(paths, checkouts...)
	if err != nil || !slices.Equal(admitted, want) {
		t.Fatalf("physical candidates = %q, %v; want %q", admitted, err, want)
	}
	if !slices.Equal(storage, original) || checkouts[0] != checkout {
		t.Fatalf("admission changed caller inputs: %q, %q", storage, checkouts)
	}
	if _, err := os.Lstat(filepath.Join(safe, "missing")); !os.IsNotExist(err) {
		t.Fatalf("admission created a missing suffix: %v", err)
	}
	physicalCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, path, diagnostic string
	}{
		{"empty", "", "cannot establish cache placement from an empty path"},
		{"relative", "relative", "cannot establish cache placement for relative: an absolute host path is required"},
		{"overlap", checkout, "cache path overlaps the checkout or its Git metadata: " + physicalCheckout + " (" + physicalCheckout + ")"},
	} {
		t.Run(test.name, func(t *testing.T) {
			batch := []string{missing, test.path}
			if err := AdmitCachePaths(batch, checkouts...); err == nil || err.Error() != test.diagnostic {
				t.Fatalf("admission error = %v; want %q", err, test.diagnostic)
			}
			if got, err := AdmitPhysicalCachePaths(batch, checkouts...); got != nil || err == nil || err.Error() != test.diagnostic {
				t.Fatalf("failed physical admission = %q, %v; want nil, %q", got, err, test.diagnostic)
			}
			if batch[0] != missing || batch[1] != test.path || checkouts[0] != checkout {
				t.Fatalf("failed admission changed caller inputs: %q, %q", batch, checkouts)
			}
		})
	}
	for _, checkout := range []string{"", "relative"} {
		if err := AdmitCachePaths(paths, checkout); err == nil {
			t.Fatalf("admitted invalid checkout %q", checkout)
		}
		if got, err := AdmitPhysicalCachePaths(paths, checkout); got != nil || err == nil {
			t.Fatalf("invalid checkout %q produced %q, %v", checkout, got, err)
		}
	}
	facts := fixture(t, nil)
	facts.Checkouts = checkouts
	cfg, err := Load(facts, []string{"cache.uv.path=" + alias})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"host", "container"} {
		env, err := cfg.Env(target, Locations{}, Runtime{Runner: "runner", Catalog: "catalog"})
		if err != nil || env.Variables["UV_CACHE_DIR"] != alias {
			t.Fatalf("%s environment changed alias spelling: %q, %v", target, env.Variables["UV_CACHE_DIR"], err)
		}
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(safe, alias); err != nil {
		t.Fatal(err)
	}
	if got, err := AdmitPhysicalCachePaths([]string{alias}, checkouts...); err != nil || !slices.Equal(got, []string{physicalSafe}) {
		t.Fatalf("changed safe alias produced %q, %v; want %q", got, err, physicalSafe)
	}
	if !slices.Equal(admitted, want) {
		t.Fatalf("later admission changed the snapshot: %q", admitted)
	}
	admitted[0] = "caller-owned snapshot"
	if got, err := AdmitPhysicalCachePaths([]string{missing}, checkouts...); err != nil || !slices.Equal(got, want[:1]) {
		t.Fatalf("mutating a result affected later admission: %q, %v", got, err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}
	if err := AdmitCachePaths(paths, checkouts...); err == nil || !strings.Contains(err.Error(), "overlaps the checkout") {
		t.Fatalf("admission reused a changed alias: %v", err)
	}
	if got, err := AdmitPhysicalCachePaths(paths, checkouts...); got != nil || err == nil || !strings.Contains(err.Error(), "overlaps the checkout") {
		t.Fatalf("changed unsafe alias produced %q, %v", got, err)
	}
}

func TestHeavyCacheEnvironmentGitDiscoveryBound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Git tracing wrapper")
	}
	repo := filepath.Join(t.TempDir(), "checkout")
	cacheRepository(t, repo, "init", "-q")
	cacheRepository(t, repo, "-c", "user.name=t", "-c", "user.email=t@invalid", "commit", "-q", "--allow-empty", "-m", "init")
	linked := filepath.Join(repo, "worktrees", "linked")
	cacheRepository(t, repo, "worktree", "add", "-q", "--detach", linked)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	record := filepath.Join(bin, "calls")
	wrapper := "#!/bin/sh\nprintf 'git\\n' >> " + ShellQuote(record) + "\nexec " + ShellQuote(realGit) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, checkout := range []string{repo, linked} {
		for _, target := range []string{"host", "container"} {
			t.Run(filepath.Base(checkout)+"/"+target, func(t *testing.T) {
				facts := fixture(t, nil)
				facts.Checkouts = []string{checkout}
				uv := filepath.Join(t.TempDir(), "uv")
				cfg, err := Load(facts, []string{"cache.uv.path=" + uv})
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := os.WriteFile(record, nil, 0o644); err != nil {
						t.Fatal(err)
					}
					if _, err := cfg.Env(target, Locations{}, Runtime{Runner: "runner", Catalog: "catalog"}); err != nil {
						t.Fatal(err)
					}
					calls, err := os.ReadFile(record)
					if err != nil {
						t.Fatal(err)
					}
					if count := strings.Count(string(calls), "git\n"); count < 1 || count > 2 {
						t.Errorf("one %s resolution used %d Git discoveries; want 1–2", target, count)
					}
				}
				if err := os.Symlink(repo, uv); err != nil {
					t.Fatal(err)
				}
				if _, err := cfg.Env(target, Locations{}, Runtime{Runner: "runner", Catalog: "catalog"}); err == nil || !strings.Contains(err.Error(), "overlaps the checkout") {
					t.Errorf("environment reused admission after placement changed: %v", err)
				}
				if _, err := cfg.Family(Families[slices.IndexFunc(Families, func(f Family) bool { return f.Name == "uv" })], Locations{}); err == nil {
					t.Error("standalone family admitted checkout overlap")
				}
				if _, err := cfg.Set(ScopeUser, "cache.offline", Value{Kind: Boolean, Boolean: true}); err == nil {
					t.Error("configuration edit reused admission after placement changed")
				}
				if _, err := os.Lstat(filepath.Dir(cfg.Paths.User)); !os.IsNotExist(err) {
					t.Errorf("edit created config/lock directory before fresh admission: %v", err)
				}
			})
		}
	}
}

// A job mounts a borrowed object store alone at its own path, which leaves the store's
// repository a .git directory holding nothing but the mount, in which Git finds no repository.
func TestCacheAdmissionAroundAMountedObjectStore(t *testing.T) {
	base := t.TempDir()
	repository := filepath.Join(base, "host checkout")
	store := filepath.Join(repository, ".git", "objects")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := AdmitCachePaths([]string{filepath.Join(base, "cache")}, store); err != nil {
		t.Fatalf("a cache beside a mounted object store was refused: %v", err)
	}
	if err := AdmitCachePaths([]string{filepath.Join(repository, "cache")}, store); err == nil || !strings.Contains(err.Error(), "overlaps the checkout") {
		t.Fatalf("a cache in a mounted object store's repository was not refused as an overlap: %v", err)
	}
}

func TestHeavyGeneratedPublicationAdmission(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "checkout")
	cacheRepository(t, checkout, "init", "-q")
	generated := t.TempDir()
	prefix := filepath.Join(generated, "python-bytecode")
	if err := os.Symlink(checkout, prefix); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(fixture(t, nil), []string{"cache.generated.path=" + generated})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"host", "container"} {
		if env, err := cfg.Env(target, Locations{}, Runtime{Runner: "runner", Catalog: "catalog"}); err == nil {
			t.Errorf("%s published an overlapping bytecode destination: %s", target, env.Variables["PYTHONPYCACHEPREFIX"])
		}
	}
	if err := os.Remove(prefix); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, prefix); err != nil {
		t.Fatal(err)
	}
	env, err := cfg.Env("host", Locations{}, Runtime{})
	if err != nil || env.Variables["PYTHONPYCACHEPREFIX"] != prefix {
		t.Errorf("external bytecode destination: %+v, %v", env, err)
	}
}

func TestHeavyContainerToolchainDestinationAdmission(t *testing.T) {
	checkout := filepath.Join(t.TempDir(), "checkout")
	cacheRepository(t, checkout, "init", "-q")
	for _, destination := range []struct{ leaf, variable string }{{"data-versioned", "XDG_DATA_HOME"}, {"state", "XDG_STATE_HOME"}} {
		t.Run(destination.leaf, func(t *testing.T) {
			family := t.TempDir()
			mounted := filepath.Join(family, "runner", "catalog")
			if err := os.MkdirAll(mounted, 0o755); err != nil {
				t.Fatal(err)
			}
			published := filepath.Join(mounted, destination.leaf)
			if err := os.Symlink(checkout, published); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(fixture(t, nil), []string{"cache.toolchains.path=" + family})
			if err != nil {
				t.Fatal(err)
			}
			for _, containerRoot := range []string{"", "/var/cache/keroack"} {
				if env, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner", Catalog: "catalog", Root: containerRoot}); err == nil {
					t.Errorf("published overlapping destination with container root %q: %s", containerRoot, env.Variables[destination.variable])
				}
			}
			if err := os.Remove(published); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), published); err != nil {
				t.Fatal(err)
			}
			for _, containerRoot := range []string{"", "/var/cache/keroack"} {
				env, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner", Catalog: "catalog", Root: containerRoot})
				want := published
				if containerRoot != "" {
					want = filepath.Join(containerRoot, "toolchains", destination.leaf)
				}
				if err != nil || env.Variables[destination.variable] != want {
					t.Errorf("external destination with container root %q: %q, %v; want %q", containerRoot, env.Variables[destination.variable], err, want)
				}
			}
		})
	}
}

func TestHeavyCachePlacement(t *testing.T) {
	base := t.TempDir()
	repo, metadata := filepath.Join(base, "checkout"), filepath.Join(base, "external", "metadata")
	if err := os.Mkdir(filepath.Dir(metadata), 0o755); err != nil {
		t.Fatal(err)
	}
	cacheRepository(t, repo, "init", "-q", "--separate-git-dir", metadata)
	cacheRepository(t, repo, "-c", "user.name=t", "-c", "user.email=t@invalid", "commit", "-q", "--allow-empty", "-m", "init")
	linked := filepath.Join(base, "linked")
	cacheRepository(t, repo, "worktree", "add", "-q", "--detach", linked)
	child := filepath.Join(repo, "module")
	cacheRepository(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", repo, child)
	alias := filepath.Join(base, "links", "alias")
	if err := os.Mkdir(filepath.Dir(alias), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, alias); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(base, "gone"), dangling); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	cases := map[string]string{
		"checkout":                 repo,
		"absent suffix":            filepath.Join(repo, "absent", "nested"),
		"ancestor":                 base,
		"symlink":                  filepath.Join(alias, "cache"),
		"noncanonical":             alias + "/../checkout/cache",
		"external metadata":        filepath.Join(metadata, "cache"),
		"external common ancestor": filepath.Dir(metadata),
		"linked checkout":          filepath.Join(linked, "cache"),
		"linked metadata":          filepath.Join(metadata, "worktrees", "linked", "cache"),
		"submodule":                filepath.Join(child, "cache"),
		"dangling ancestor":        filepath.Join(dangling, "cache"),
		"file ancestor":            filepath.Join(file, "cache"),
	}
	for name, candidate := range cases {
		t.Run(name, func(t *testing.T) {
			if err := AdmitCachePaths([]string{candidate}, repo); err == nil {
				t.Fatalf("public admission accepted unsafe path: %s", candidate)
			}
			if got, err := AdmitPhysicalCachePaths([]string{filepath.Join(base, "safe"), candidate}, repo); got != nil || err == nil {
				t.Fatalf("public physical admission returned unsafe batch: %q, %v", got, err)
			}
			cfg, err := Load(fixture(t, nil), []string{"cache.root=" + candidate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Root(); err == nil {
				t.Errorf("unsafe root admitted: %s", candidate)
			} else if name == "checkout" && !strings.Contains(err.Error(), "overlaps the checkout or its Git metadata") {
				t.Errorf("checkout overlap diagnostic changed: %v", err)
			}
			cfg, err = Load(fixture(t, nil), []string{"cache.uv.path=" + candidate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Env("host", Locations{}, Runtime{}); err == nil {
				t.Errorf("unsafe family admitted: %s", candidate)
			}
		})
	}
	t.Run("ambient Git metadata", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "other")
		cacheRepository(t, other, "init", "-q")
		t.Setenv("GIT_COMMON_DIR", filepath.Join(other, ".git"))
		t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
		cfg, err := Load(fixture(t, nil), []string{"cache.root=" + filepath.Dir(metadata)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Root(); err == nil {
			t.Fatal("ambient Git metadata hid the checkout's common directory")
		}
	})
	cfg, err := Load(fixture(t, nil), []string{"cache.root=" + filepath.Join(base, "external", "absent")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Env("host", Locations{}, Runtime{}); err != nil {
		t.Fatalf("external cache: %v", err)
	}
}

func TestHeavyCacheMountPlacement(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "checkout")
	cacheRepository(t, repo, "init", "-q")
	family := filepath.Join(base, "toolchains")
	if err := os.Mkdir(family, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, filepath.Join(family, "runner")); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(fixture(t, nil), []string{"cache.toolchains.path=" + family})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Env("container", Locations{}, Runtime{Runner: "runner", Catalog: "catalog"}); err == nil {
		t.Fatal("a derived mount into a checkout was admitted")
	}
}

func TestHeavyCacheEditAdmissionBeforeMutation(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "checkout")
	cacheRepository(t, repo, "init", "-q")
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "existing"}[existing], func(t *testing.T) {
			facts := fixture(t, nil)
			cfg, err := Load(facts, nil)
			if err != nil {
				t.Fatal(err)
			}
			original := "schema = 1\n# keep\n"
			if existing {
				write(t, cfg.Paths.User, original)
			}
			for _, key := range []string{"cache.root", "cache.uv.path"} {
				if _, err := cfg.Set(ScopeUser, key, StringValue(filepath.Join(repo, "cache"))); err == nil {
					t.Errorf("unsafe %s saved", key)
				}
			}
			if existing {
				data, err := os.ReadFile(cfg.Paths.User)
				if err != nil || string(data) != original {
					t.Fatalf("configuration changed: %q, %v", data, err)
				}
			} else if _, err := os.Lstat(filepath.Dir(cfg.Paths.User)); !os.IsNotExist(err) {
				t.Errorf("config/lock parent created before rejection: %v", err)
			}
			entries, _ := filepath.Glob(cfg.Paths.User + ".*")
			if len(entries) != 0 {
				t.Errorf("lock or temporary files created: %v", entries)
			}
		})
	}
	// An unrelated edit must still reject an unsafe effective cache policy.
	facts := fixture(t, nil)
	paths, _ := LayerPaths(facts)
	facts.Getenv = func(k string) string {
		if k == "KEROACK_CONFIG" {
			return filepath.Join(facts.Home, "override.toml")
		}
		return ""
	}
	write(t, paths.User, "schema = 1\n[cache]\nroot = "+StringValue(repo).Literal()+"\n")
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Set(ScopeUser, "cache.offline", Value{Kind: Boolean, Boolean: true}); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("unrelated edit persisted unsafe policy: %v", err)
	}
}

func TestHeavyCacheInitializationAdmission(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "checkout")
	cacheRepository(t, repo, "init", "-q")
	facts := fixture(t, nil)
	facts.XDGCacheHome = repo
	cfg, err := Load(facts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cfg.Init(ScopeUser); err == nil {
		t.Error("initialization persisted an unsafe default cache root")
	}
	if _, err := os.Lstat(filepath.Dir(cfg.Paths.User)); !os.IsNotExist(err) {
		t.Errorf("initialization created config/lock directory before admission: %v", err)
	}
	// The preflight must not report creating a file another initializer wrote
	// while this initializer waited for the lock.
	cfg, err = Load(fixture(t, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	results := make(chan bool, 4)
	for range 4 {
		go func() {
			<-started
			_, created, err := cfg.Init(ScopeUser)
			if err != nil {
				t.Error(err)
			}
			results <- created
		}()
	}
	close(started)
	created := 0
	for range 4 {
		if <-results {
			created++
		}
	}
	if created != 1 {
		t.Errorf("%d initializers reported creating one configuration", created)
	}
}

func TestHeavyCacheEditAliasedLayerAdmission(t *testing.T) {
	for _, spelling := range []string{"exact", "noncanonical", "symlink"} {
		t.Run(spelling, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "checkout")
			cacheRepository(t, repo, "init", "-q")
			env := map[string]string{}
			facts := fixture(t, env)
			paths, _ := LayerPaths(facts)
			original := "schema = 1\n[cache]\nroot = " + StringValue(t.TempDir()).Literal() + "\n"
			write(t, paths.User, original)
			env["KEROACK_CONFIG"] = paths.User
			if spelling == "noncanonical" {
				env["KEROACK_CONFIG"] = filepath.Dir(paths.User) + "/../keroack/config.toml"
			} else if spelling == "symlink" {
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(paths.User), alias); err != nil {
					t.Fatal(err)
				}
				env["KEROACK_CONFIG"] = filepath.Join(alias, FileName)
			}
			cfg, err := Load(facts, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cfg.Set(ScopeUser, "cache.root", StringValue(repo)); err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Fatalf("aliased configuration admitted unsafe replacement: %v", err)
			}
			if data, err := os.ReadFile(paths.User); err != nil || string(data) != original {
				t.Fatalf("rejected edit changed configuration: %q, %v", data, err)
			}
			if matches, _ := filepath.Glob(paths.User + ".*"); len(matches) != 0 {
				t.Fatalf("rejected edit created lock or temporary files: %v", matches)
			}
		})
	}
}
