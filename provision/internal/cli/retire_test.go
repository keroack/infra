package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/strategy"
)

// retirementFixture is an Infra checkout serving the test's catalog, with git alone on PATH:
// retirement runs no tool.
func retirementFixture(t *testing.T) (Options, string, []byte, strategy.Layout) {
	t.Helper()
	configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	body, err := os.ReadFile(options.CatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "infra")
	writeFixture(t, filepath.Join(own, "provision", "catalog.json"), body)
	options.RepositoryRoot = own
	layout, err := strategy.ResolveLayout("linux-x64", strategy.FactsFromEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(git))
	return options, own, body, layout
}

// observeUnreferenced records, two days ago, that no catalog holds the roots now installed.
func observeUnreferenced(t *testing.T, own string, body []byte, layout strategy.Layout, maxAge time.Duration) {
	t.Helper()
	snapshot := config.CatalogSnapshot{Holder: own, Source: filepath.Join(own, "provision", "catalog.json"), Bytes: body}
	planner, err := strategy.NewPackageRetentionPlanner(snapshot, layout)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planner.PlanPackageRetention("linux-x64", []config.CatalogSnapshot{snapshot}, 1, true, maxAge, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := planner.ApplyPackageRetention(plan); err != nil {
		t.Fatal(err)
	}
}

type retirementReport struct {
	Schema            int                           `json:"schema"`
	Catalogs          int                           `json:"catalogs"`
	Repositories      int                           `json:"repositories"`
	InventoryComplete bool                          `json:"inventory_complete"`
	Packages          strategy.PackageRetentionPlan `json:"packages"`
	Toolchains        []action                      `json:"toolchains"`
	Folders           []action                      `json:"folders"`
	Failures          []string                      `json:"failures"`
}

func TestHeavyRetireRetiresOnlyExpiredPackages(t *testing.T) {
	for _, mode := range []string{"direct", "exact", "configured"} {
		t.Run(mode, func(t *testing.T) {
			options, own, body, layout := retirementFixture(t)
			orphan := filepath.Join(layout.Packages, "jq", "0.0.1")
			if mode == "exact" {
				orphan = filepath.Join(t.TempDir(), "old unit", "exact selected payload")
				encoded, _ := json.Marshal(orphan)
				writeFixture(t, filepath.Join(layout.State, "catalogs", strings.Repeat("b", 64), "root-overrides-linux-x64.json"), []byte(`{"schema":1,"roots":[{"unit":"jq","base":`+string(encoded)+`}]}`))
			}
			writePackageOwner(t, orphan, "jq", "jq", "0.0.1")
			observeUnreferenced(t, own, body, layout, time.Hour)
			args := []string{"cache", "retire", "--apply", "--format", "json"}
			if mode == "configured" {
				// The machine's configuration names the repositories whose pins hold packages.
				t.Setenv("KEROACK_CACHE_TOOLCHAINS_REPOS", own)
			} else {
				args = append(args, "--repo", own)
			}
			code, out, diagnostic := run(t, options, args...)
			if code != 0 {
				t.Fatalf("retire: %d %s %s", code, out, diagnostic)
			}
			if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
				t.Fatalf("cache retire --apply left expired package: %v; %s", err, out)
			}
			var report retirementReport
			if json.Unmarshal([]byte(out), &report) != nil || report.Schema != 1 || report.Repositories != 1 || len(report.Packages.Roots) != 1 || report.Packages.Roots[0].Status != "retired" {
				t.Fatalf("retirement report: %s", out)
			}
		})
	}
}

// Review finding 3 (8 Nov): a container toolchain holds the managed markers of its own
// installations, so the collector's removal of one never passed its marker check, and that
// conflict held package retirement incomplete and cleared its age history on every run. The
// provisioner, whose markers they are, retires a container toolchain of a catalog no pin uses
// past max-age whole, keeps one a host root lies in, and the host's retirement goes on.
func TestHeavyRetireRetiresContainerToolchainsOfCatalogsNoPinUses(t *testing.T) {
	options, own, body, layout := retirementFixture(t)
	toolchains := t.TempDir()
	t.Setenv("KEROACK_CACHE_TOOLCHAINS_PATH", toolchains)
	container := func(catalog string) string { return filepath.Join(toolchains, "runner", catalog) }
	pinned := container(config.CatalogSnapshot{Bytes: body}.Digest()[:16])
	unpinned, fresh, hosted := container(strings.Repeat("f", 16)), container(strings.Repeat("e", 16)), container(strings.Repeat("d", 16))
	old := time.Now().Add(-72 * time.Hour)
	for _, root := range []string{pinned, unpinned, fresh, hosted} {
		writePackageOwner(t, filepath.Join(root, "data-versioned", "keroack", "packages", "jq", "0.0.1"), "jq", "jq", "0.0.1")
		if root != fresh {
			for _, path := range []string{filepath.Join(root, "data-versioned"), root} {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// A host package root an override placed where a container toolchain would lie.
	encoded, _ := json.Marshal(hosted)
	writeFixture(t, filepath.Join(layout.State, "catalogs", strings.Repeat("b", 64), "root-overrides-linux-x64.json"), []byte(`{"schema":1,"roots":[{"unit":"jq","base":`+string(encoded)+`}]}`))
	if err := os.Chtimes(hosted, old, old); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(layout.Packages, "jq", "0.0.1")
	writePackageOwner(t, orphan, "jq", "jq", "0.0.1")
	observeUnreferenced(t, own, body, layout, time.Hour)

	code, out, diagnostic := run(t, options, "cache", "retire", "--repo", own, "--apply", "--format", "json")
	if code != 0 {
		t.Fatalf("retire: %d %s %s", code, out, diagnostic)
	}
	if _, err := os.Lstat(unpinned); !os.IsNotExist(err) {
		t.Errorf("a catalog no pin uses kept its container toolchain: %v", err)
	}
	for _, root := range []string{pinned, fresh, hosted} {
		if _, err := os.Stat(filepath.Join(root, "data-versioned", "keroack", "packages", "jq", "0.0.1", ".keroack-managed.json")); err != nil {
			t.Errorf("%s was retired: %v", root, err)
		}
	}
	var report retirementReport
	if json.Unmarshal([]byte(out), &report) != nil || !report.Packages.Complete {
		t.Fatalf("container toolchains held host retirement: %s", out)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Errorf("the host's expired package stayed: %v; %s", err, out)
	}
	if !slices.ContainsFunc(report.Toolchains, func(toolchain action) bool {
		return toolchain.Path == hosted && toolchain.Kind == "keep" && strings.Contains(toolchain.Why, "ownership-aware")
	}) {
		t.Errorf("the host root in a container toolchain's place was not kept: %s", out)
	}
}

// A pin that turns live between planning and retirement keeps its root: retirement rediscovers
// the catalogs under its lock. A git wrapper rewrites the catalog once a run has read it as often
// as planning reads it.
func TestHeavyRetireRediscoversALivePin(t *testing.T) {
	options, own, body, layout := retirementFixture(t)
	catalogPath := filepath.Join(own, "provision", "catalog.json")
	orphan := filepath.Join(layout.Packages, "jq", "0.0.1")
	writePackageOwner(t, orphan, "jq", "jq", "0.0.1")
	observeUnreferenced(t, own, body, layout, time.Hour)
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	for _, raw := range wire["packages"].([]any) {
		if pkg := raw.(map[string]any); pkg["id"] == "jq" {
			pkg["pin"] = "0.0.1"
		}
	}
	live, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(t.TempDir(), "live catalog")
	writeFixture(t, replacement, live)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	quote := config.ShellQuote
	wrapper := func(after int) {
		script := "#!/bin/sh\necho >> " + quote(calls) + "\n"
		if after > 0 {
			script += "PATH=/usr/bin:/bin\n[ $(wc -l < " + quote(calls) + ") -lt " + strconv.Itoa(after) + " ] || cp " + quote(replacement) + " " + quote(catalogPath) + "\n"
		}
		writeFixture(t, filepath.Join(bin, "git"), []byte(script+"exec "+quote(git)+" \"$@\"\n"))
		if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A Git checkout, so that each discovery reads its worktrees through git.
	for _, arguments := range [][]string{{"init", "-q"}, {"-c", "user.name=fixture", "-c", "user.email=fixture@invalid", "commit", "-q", "--allow-empty", "-m", "fixture"}} {
		if output, err := exec.Command(git, append([]string{"-C", own}, arguments...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", arguments, err, output)
		}
	}
	wrapper(0)
	t.Setenv("PATH", bin)
	if code, out, diagnostic := run(t, options, "cache", "retire", "--repo", own, "--format", "json"); code != 0 {
		t.Fatalf("retire plan: %d %s %s", code, out, diagnostic)
	}
	planning, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(calls); err != nil {
		t.Fatal(err)
	}
	wrapper(strings.Count(string(planning), "\n"))
	code, out, diagnostic := run(t, options, "cache", "retire", "--repo", own, "--apply", "--format", "json")
	if code != 1 || !strings.Contains(out, "liveness or retention changed") {
		t.Fatalf("rediscovery conflict absent: %d %s %s", code, out, diagnostic)
	}
	if _, err := os.Stat(filepath.Join(orphan, ".keroack-managed.json")); err != nil {
		t.Fatal("new pin did not protect installed root", err)
	}
	var report retirementReport
	if json.Unmarshal([]byte(out), &report) != nil || len(report.Packages.Roots) != 1 || report.Packages.Roots[0].Status != "keep" {
		t.Fatalf("fresh report missing: %s", out)
	}
}

func TestHeavyRetireCorruptRetentionStatePreservesExactManagedPayload(t *testing.T) {
	for _, detached := range []bool{false, true} {
		for _, stateName := range []string{"package-retention-linux-x64.json", "package-retirement-linux-x64.json"} {
			t.Run(stateName+map[bool]string{false: "/active", true: "/detached"}[detached], func(t *testing.T) {
				options, own, _, layout := retirementFixture(t)
				cache := t.TempDir()
				root := filepath.Join(cache, "unit", "exact payload")
				writePackageOwner(t, root, "jq", "jq", "0.0.1")
				encoded, _ := json.Marshal(root)
				writeFixture(t, filepath.Join(layout.State, "catalogs", strings.Repeat("b", 64), "root-overrides-linux-x64.json"), []byte(`{"schema":1,"roots":[{"unit":"jq","base":`+string(encoded)+`}]}`))
				writeFixture(t, filepath.Join(layout.State, stateName), []byte(`{"schema":99}`))
				if detached {
					sibling := root + ".retired-unproven"
					if err := os.Rename(root, sibling); err != nil {
						t.Fatal(err)
					}
					root = sibling
				}
				old := time.Now().Add(-72 * time.Hour)
				for _, path := range []string{filepath.Join(root, ".keroack-managed.json"), root} {
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("KEROACK_CACHE_TOOLCHAINS_PATH", cache)
				code, out, diagnostic := run(t, options, "cache", "retire", "--repo", own, "--apply", "--format", "json")
				if code != 1 {
					t.Fatalf("corrupt state was accepted: %d %s %s", code, out, diagnostic)
				}
				if _, err := os.Stat(filepath.Join(root, ".keroack-managed.json")); err != nil {
					t.Fatal("corrupt retention authority removed the exact root", err)
				}
			})
		}
	}
}

func TestHeavyRetirePackageRetentionReportAndCheckpoint(t *testing.T) {
	options, own, _, layout := retirementFixture(t)
	root := filepath.Join(layout.Packages, "jq", "0.0.1")
	ownerBytes := []byte(`{"schema":2,"package":"jq","unit":"jq","platform":"linux-x64","version":"0.0.1","identity":"` + strings.Repeat("a", 64) + `","transaction":"installation","files":[]}`)
	writeFixture(t, filepath.Join(root, ".keroack-managed.json"), ownerBytes)
	state := filepath.Join(layout.State, "package-retention-linux-x64.json")
	for _, format := range []string{"json", "human"} {
		code, out, diagnostic := run(t, options, "cache", "retire", "--format", format, "--repo", own)
		if code != 0 {
			t.Fatalf("retire dry run: %d %s %s", code, out, diagnostic)
		}
		if !strings.Contains(out, root) {
			t.Fatalf("package omitted from %s report: %s", format, out)
		}
		if format == "json" {
			var report retirementReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			if report.Schema != 1 || !report.Packages.Complete || len(report.Packages.Roots) != 1 || report.Packages.Roots[0].Status != "keep" {
				t.Fatalf("package plan: %+v", report)
			}
		}
		if _, err := os.Stat(state); !os.IsNotExist(err) {
			t.Fatalf("dry run wrote checkpoint: %v", err)
		}
	}
	code, out, diagnostic := run(t, options, "cache", "retire", "--format", "json", "--repo", own, "--apply")
	if code != 0 {
		t.Fatalf("retire apply: %d %s %s", code, out, diagnostic)
	}
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatalf("applied observation absent: %v", err)
	}
	code, out, diagnostic = run(t, options, "cache", "retire", "--format", "json", "--repo", own)
	if code != 0 || !strings.Contains(out, "unreferenced_since") {
		t.Fatalf("persisted age missing: %d %s %s", code, out, diagnostic)
	}
	after, err := os.ReadFile(state)
	if err != nil || string(before) != string(after) {
		t.Fatal("dry report changed applied observation")
	}
	if got, err := os.ReadFile(filepath.Join(root, ".keroack-managed.json")); err != nil || string(got) != string(ownerBytes) {
		t.Fatal("applied planner modified payload")
	}
	writeFixture(t, state, []byte(`{"schema":99,"generation":1,"observations":[]}`))
	code, out, diagnostic = run(t, options, "cache", "retire", "--format", "json", "--repo", own, "--apply")
	var failed retirementReport
	if code != 1 || json.Unmarshal([]byte(out), &failed) != nil || len(failed.Failures) != 1 || !strings.Contains(failed.Failures[0], "unsupported package retention checkpoint") {
		t.Fatalf("applied failure omitted: %d %s %s", code, out, diagnostic)
	}
	if got, err := os.ReadFile(filepath.Join(root, ".keroack-managed.json")); err != nil || string(got) != string(ownerBytes) {
		t.Fatal("failed checkpoint modified payload")
	}
}

func TestHeavyRetirePackageRetentionReportsExpiryAndLiveDependencies(t *testing.T) {
	options, own, body, layout := retirementFixture(t)
	snapshot := config.CatalogSnapshot{Holder: own, Source: filepath.Join(own, "provision", "catalog.json"), Bytes: body}
	planner, err := strategy.NewPackageRetentionPlanner(snapshot, layout)
	if err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(layout.Packages, "jq", "0.0.1")
	roots := map[string]string{}
	for _, unit := range []string{"python", "uv", "android", "android-cli", "cargo", "rustup", "jq"} {
		pkg, err := planner.Catalog.RootOwner(unit, "linux-x64")
		if err != nil {
			t.Fatal(err)
		}
		version := pkg.EffectiveVersion("linux-x64")
		root := filepath.Join(layout.Packages, unit, version)
		if unit == "uv" {
			root = filepath.Join(t.TempDir(), "exact uv with spaces")
		}
		roots[unit] = root
		writePackageOwner(t, root, pkg.ID, unit, version)
	}
	writePackageOwner(t, orphan, "jq", "jq", "0.0.1")
	base, _ := json.Marshal(roots["uv"])
	selection := filepath.Join(layout.State, "catalogs", snapshot.Digest(), "root-overrides-linux-x64.json")
	writeFixture(t, selection, []byte(`{"schema":1,"roots":[{"unit":"uv","base":`+string(base)+`}]}`))
	observeUnreferenced(t, own, body, layout, 24*time.Hour)
	checkpoint := filepath.Join(layout.State, "package-retention-linux-x64.json")
	before, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{true, false} {
		args := []string{"cache", "retire", "--format", "json"}
		if explicit {
			args = append(args, "--repo", own)
		}
		code, out, diagnostic := run(t, options, args...)
		var report retirementReport
		if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("retire: %d %s %s", code, out, diagnostic)
		}
		if len(report.Packages.Roots) != len(roots)+1 {
			t.Fatalf("managed roots omitted: %+v", report.Packages)
		}
		for _, item := range report.Packages.Roots {
			want := "keep"
			if explicit && item.Path == orphan {
				want = "expired"
			}
			if item.Status != want {
				t.Fatalf("root report: %+v; want %s", item, want)
			}
		}
	}
	after, err := os.ReadFile(checkpoint)
	if err != nil || string(before) != string(after) {
		t.Fatal("dry CLI reports changed checkpoint")
	}
}

// The inventory's reach shows in the report: this engine's catalog alone without a repository,
// and each named one beside it.
func TestHeavyRetireReportExposesTheInventory(t *testing.T) {
	options, _, _, _ := retirementFixture(t)
	repository := t.TempDir()
	writeFixture(t, filepath.Join(repository, "provision", "catalog.json"), []byte(`{"artifacts":[]}`))
	var report retirementReport
	code, out, diagnostic := run(t, options, "cache", "retire", "--format", "json", "--repo", repository)
	if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("retire: %d %s %s", code, out, diagnostic)
	}
	if report.Catalogs != 2 || report.Repositories != 1 || !report.InventoryComplete {
		t.Errorf("catalogs %d, repositories %d, complete %t: %s", report.Catalogs, report.Repositories, report.InventoryComplete, out)
	}
	code, out, _ = run(t, options, "cache", "retire", "--format", "json")
	if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("retire without --repo: %d %s", code, out)
	}
	if report.Catalogs != 1 || report.Repositories != 0 || !report.InventoryComplete {
		t.Errorf("without --repo: catalogs %d, repositories %d, complete %t", report.Catalogs, report.Repositories, report.InventoryComplete)
	}
}

// Retirement removes whole the folders only it can prove unused, which no tool of theirs collects:
// act's state of a repository that is gone (each server folder records its repository's Git
// directory, and its action sources share its key), and a container runtime's pre-commit home
// unused past cache.pre-commit.max-age, which the host's pre-commit gc never sees. It keeps a
// repository still there, a server recording none, a host's hook environments and a fresh home;
// without --apply it only plans.
func TestHeavyRetireRemovesTheFoldersOfGoneRepositoriesAndUnusedRuntimes(t *testing.T) {
	options, _, _, _ := retirementFixture(t)
	act, hooks := t.TempDir(), t.TempDir()
	t.Setenv("KEROACK_CACHE_ACT_PATH", act)
	t.Setenv("KEROACK_CACHE_PRE_COMMIT_PATH", hooks)
	t.Setenv("KEROACK_CACHE_PRE_COMMIT_MAX_AGE", "30d")
	old := time.Now().Add(-40 * 24 * time.Hour)
	folder := func(path string, used time.Time) string {
		writeFixture(t, filepath.Join(path, "f"), []byte("x"))
		for _, at := range []string{filepath.Join(path, "f"), path} {
			if err := os.Chtimes(at, used, used); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	server := func(key, repository string) string {
		path := folder(filepath.Join(act, "servers", key), time.Now())
		writeFixture(t, filepath.Join(path, "repository"), []byte(repository+"\n"))
		return path
	}
	gone, goneActions := server("gone", filepath.Join(t.TempDir(), "removed repository")), folder(filepath.Join(act, "actions", "gone"), time.Now())
	live, liveActions := server("live", t.TempDir()), folder(filepath.Join(act, "actions", "live"), old)
	blank := server("blank", "")
	machine := folder(filepath.Join(act, "servers", "machine"), old)
	unused := folder(filepath.Join(hooks, "runtimes", "runner", "0123456789abcdef"), old)
	fresh := folder(filepath.Join(hooks, "runtimes", "runner", "fedcba9876543210"), time.Now())
	earlier := folder(filepath.Join(hooks, "runtimes", "runner", "repoabcd1234"), old)
	host := folder(filepath.Join(hooks, "repo1234"), old)
	removed := []string{gone, goneActions, unused}
	kept := []string{live, liveActions, blank, machine, fresh, earlier, host}

	var report retirementReport
	code, out, diagnostic := run(t, options, "cache", "retire", "--format", "json")
	if code != 0 || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("retire: %d %s %s", code, out, diagnostic)
	}
	var planned []string
	for _, folder := range report.Folders {
		if folder.Kind == "remove" {
			planned = append(planned, folder.Path)
		}
	}
	slices.Sort(planned)
	if want := slices.Sorted(slices.Values(removed)); !slices.Equal(planned, want) {
		t.Errorf("retirement plans removing %v, want %v", planned, want)
	}
	for _, path := range removed {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("a plan removed %s: %v", path, err)
		}
	}
	if _, human, _ := run(t, options, "cache", "retire"); !strings.Contains(human, "act remove "+gone+": its repository is gone") {
		t.Errorf("the plan does not name act's folder:\n%s", human)
	}
	if code, out, diagnostic = run(t, options, "cache", "retire", "--apply", "--format", "json"); code != 0 {
		t.Fatalf("retire --apply: %d %s %s", code, out, diagnostic)
	}
	for _, path := range removed {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s stays: %v", path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
	// Without a max-age, no runtime's home goes.
	stale := folder(filepath.Join(hooks, "runtimes", "runner", "00112233445566ff"), old)
	if code, out, diagnostic = run(t, options, "cache", "retire", "--apply", "--format", "json", "--set", "cache.pre-commit.max-age="); code != 0 {
		t.Fatalf("retire --apply: %d %s %s", code, out, diagnostic)
	}
	if _, err := os.Lstat(stale); err != nil {
		t.Errorf("a runtime's home went without a max-age: %v", err)
	}
}

func writePackageOwner(t *testing.T, root, pkg, unit, version string) {
	t.Helper()
	body, err := json.Marshal(struct {
		Schema      int    `json:"schema"`
		Package     string `json:"package"`
		Unit        string `json:"unit"`
		Platform    string `json:"platform"`
		Version     string `json:"version"`
		Identity    string `json:"identity"`
		Transaction string `json:"transaction"`
		Files       []any  `json:"files"`
	}{2, pkg, unit, "linux-x64", version, strings.Repeat("a", 64), "installation", []any{}})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(root, ".keroack-managed.json"), body)
	old := time.Unix(1, 0)
	if err := os.Chtimes(root, old, old); err != nil {
		t.Fatal(err)
	}
}
