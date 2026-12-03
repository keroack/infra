package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/strategy"
)

// Retirement's whole-folder removals never reach what the provisioner installed: a folder a
// managed package root is, holds or lies in stays, as does every folder while root discovery is
// uncertain, and a folder it cannot inspect fails the run; the rest still goes.
func TestHeavyRetireRememberedRootDiscoveryGuardsFolderRemoval(t *testing.T) {
	for _, mode := range []string{"corrupt-roots", "missing-roots", "lost-directory", "lost-catalogs", "unrecorded", "nested-unrecorded", "descendant-unrecorded", "unrecorded-stage", "unrecorded-cleanup", "unrecorded-invalid-owner", "uninspectable-unrecorded", "empty-roots", "no-record", "invalid-owner", "known-roots", "no-repositories", "corrupt-checkpoint", "corrupt-retirement"} {
		t.Run(mode, func(t *testing.T) {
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
			// act's state of a repository that is gone, where a managed root lies.
			cache := t.TempDir()
			server := filepath.Join(cache, "servers", "external managed root")
			if mode == "empty-roots" || mode == "no-record" {
				cache = layout.Packages
				server = filepath.Join(cache, "servers", "0.0.1")
			}
			root := server
			// A managed root inside the server's folder; unreadable, it keeps its server's record
			// readable.
			if mode == "nested-unrecorded" || mode == "uninspectable-unrecorded" {
				root = filepath.Join(root, "sdk")
			}
			if mode == "descendant-unrecorded" {
				root = filepath.Join(cache, "servers")
			}
			writePackageOwner(t, root, "jq", "jq", "0.0.1")
			payload := filepath.Join(root, "payload")
			if mode == "descendant-unrecorded" {
				payload = filepath.Join(root, "old cache", "payload")
			}
			writeFixture(t, payload, []byte("preserve managed bytes"))
			writeFixture(t, filepath.Join(server, "repository"), []byte(filepath.Join(t.TempDir(), "removed repository")+"\n"))
			ownership := filepath.Join(root, ".keroack-managed.json")
			if mode == "invalid-owner" || mode == "unrecorded-invalid-owner" {
				writeFixture(t, filepath.Join(root, ".keroack-managed.json"), []byte(`{"schema":99}`))
			}
			marker := map[string]string{"unrecorded-stage": ".keroack-stage", "unrecorded-cleanup": filepath.Join(".keroack-removal", "owner")}[mode]
			if marker != "" {
				target := filepath.Join(root, marker)
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(ownership, target); err != nil {
					t.Fatal(err)
				}
				ownership = target
			}
			encoded, err := json.Marshal(root)
			if err != nil {
				t.Fatal(err)
			}
			digest := strings.Repeat("b", 64)
			record := []byte(`{"schema":1,"roots":[{"unit":"jq","base":` + string(encoded) + `}]}`)
			if mode == "corrupt-roots" {
				record = []byte(strings.Replace(string(record), `"schema":1`, `"schema":99`, 1))
			}
			selection := filepath.Join(layout.State, "catalogs", digest, "root-overrides-linux-x64.json")
			if mode == "empty-roots" {
				record = []byte(`{"schema":1,"roots":[]}`)
			}
			if mode != "no-record" && !strings.Contains(mode, "unrecorded") {
				writeFixture(t, selection, record)
			}
			boundaryConflict := mode == "lost-directory" || mode == "lost-catalogs" || strings.Contains(mode, "unrecorded")
			if mode == "missing-roots" || mode == "lost-directory" || mode == "lost-catalogs" {
				if err := os.Remove(selection); err != nil {
					t.Fatal(err)
				}
				if mode != "missing-roots" {
					if err := os.Remove(filepath.Dir(selection)); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "lost-catalogs" {
					if err := os.Remove(filepath.Dir(filepath.Dir(selection))); err != nil {
						t.Fatal(err)
					}
				}
			}
			stateName := map[string]string{"corrupt-checkpoint": "package-retention-linux-x64.json", "corrupt-retirement": "package-retirement-linux-x64.json"}[mode]
			if stateName != "" {
				writeFixture(t, filepath.Join(layout.State, stateName), []byte(`{"schema":99}`))
			}
			ordinary := t.TempDir()
			unused := filepath.Join(ordinary, "runtimes", "runner", "0123456789abcdef")
			writeFixture(t, filepath.Join(unused, "payload"), []byte("ordinary cached bytes"))
			linkDirectory := filepath.Join(unused, "links")
			if mode == "known-roots" {
				if err := os.MkdirAll(linkDirectory, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(root, filepath.Join(linkDirectory, "managed link")); err != nil {
					t.Skip(err)
				}
			}
			old := time.Now().Add(-72 * time.Hour)
			for _, path := range []string{payload, filepath.Dir(payload), ownership, filepath.Dir(ownership), root, filepath.Dir(root), filepath.Join(unused, "payload"), unused} {
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "known-roots" {
				if err := os.Chtimes(linkDirectory, old, old); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "uninspectable-unrecorded" {
				t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
				if err := os.Chmod(root, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadDir(root); !os.IsPermission(err) {
					t.Skipf("directory read protection is unavailable: %v", err)
				}
			}
			t.Setenv("KEROACK_CACHE_ACT_PATH", cache)
			t.Setenv("KEROACK_CACHE_PRE_COMMIT_PATH", ordinary)
			t.Setenv("KEROACK_CACHE_PRE_COMMIT_MAX_AGE", "1d")
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(git))
			args := []string{"cache", "retire", "--apply", "--format", "json"}
			if mode != "no-repositories" {
				args = append(args, "--repo", own)
			}
			code, out, diagnostic := run(t, options, args...)
			if mode == "uninspectable-unrecorded" {
				if err := os.Chmod(root, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.ReadFile(payload); err != nil || string(got) != "preserve managed bytes" {
				t.Fatalf("root discovery uncertainty reached generic deletion: %q %v; %s", got, err, out)
			}
			var report struct {
				Failures []string `json:"failures"`
				Actions  []action `json:"folders"`
			}
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			if mode == "corrupt-roots" || mode == "missing-roots" {
				want := map[string]string{"corrupt-roots": "unsupported root override schema", "missing-roots": "missing root override state for linux-x64"}[mode]
				if code != 1 || !strings.Contains(diagnostic, want) || !strings.Contains(diagnostic, digest) || len(report.Failures) != 1 {
					t.Fatalf("discovery failure is not precise: %d %s %s", code, out, diagnostic)
				}
				for _, folder := range report.Actions {
					if folder.Kind == "remove" {
						t.Fatalf("uncertain exclusions authorized generic removal: %+v", folder)
					}
				}
				if _, err := os.Stat(filepath.Join(unused, "payload")); err != nil {
					t.Fatal("incomplete root exclusions allowed destructive collection", err)
				}
			} else {
				if boundaryConflict {
					want := "managed installation state"
					wantCode, wantFailures := 0, 0
					if mode == "uninspectable-unrecorded" {
						want = "permission denied"
						wantCode, wantFailures = 1, 1
					}
					if code != wantCode || len(report.Failures) != wantFailures || wantCode != 0 && (!strings.Contains(diagnostic, want) || !strings.Contains(diagnostic, root)) {
						t.Fatalf("removal boundary conflict missing: %d %s %s", code, out, diagnostic)
					}
					guarded := false
					for _, folder := range report.Actions {
						if folder.Kind == "keep" && strings.Contains(folder.Why, want) {
							guarded = true
						}
					}
					if !guarded {
						t.Fatalf("managed payload reached generic removal: %s", out)
					}
				} else if stateName != "" {
					if code != 1 || !strings.Contains(diagnostic, stateName) {
						t.Fatalf("retention state failure missing: %d %s %s", code, out, diagnostic)
					}
				} else if code != 0 {
					t.Fatalf("safe ordinary collection failed: %d %s %s", code, out, diagnostic)
				}
				if _, err := os.Stat(unused); !os.IsNotExist(err) {
					t.Fatal("safe ordinary collection was unnecessarily blocked", err)
				}
			}
		})
	}
}
