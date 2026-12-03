package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/act"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/strategy"
)

func TestHeavyActToolchainsPreserveLegacyOwnedPayloads(t *testing.T) {
	home := configHome(t)
	options := testOptions(t, engine.NewRecordingRuntime())
	cat := loadCatalog(t)
	runner, _, _, _, err := actPins(cat)
	if err != nil {
		t.Fatal(err)
	}
	mounted := filepath.Join(home, "cache", "keroack", "toolchains", act.RuntimeKey(runner), cat.Digest[:16])
	legacyData := filepath.Join(mounted, "data")
	state := filepath.Join(mounted, "state", "keroack", "infra")
	preserved := map[string]string{
		filepath.Join(state, "root-overrides-linux-x64.json"): `{"schema":1,"roots":[]}`,
		filepath.Join(state, "replacements", "pending.json"):  "pending transaction from an older engine\n",
	}
	for _, id := range []string{"act", "gitleaks"} {
		root := filepath.Join(legacyData, "keroack", "packages", id)
		payload := "legacy " + id + " payload\n"
		receipt := "legacy receipt\n"
		digest := sha256.Sum256([]byte(payload))
		receiptDigest := sha256.Sum256([]byte(receipt))
		owner, err := json.Marshal(map[string]any{
			"schema": 1, "package": id, "unit": id, "platform": "linux-x64",
			"identity": strings.Repeat("a", 64), "transaction": strings.Repeat("b", 32),
			"files": []map[string]any{
				{"path": id, "mode": 0o644, "digest": hex.EncodeToString(digest[:])},
				{"path": ".keroack-receipts", "mode": os.ModeDir | 0o755},
				{"path": ".keroack-receipts/" + id, "mode": 0o644, "digest": hex.EncodeToString(receiptDigest[:])},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		preserved[filepath.Join(root, id)] = payload
		preserved[filepath.Join(root, ".keroack-managed.json")] = string(owner)
		preserved[filepath.Join(root, ".keroack-receipts", id)] = receipt
	}
	for path, body := range preserved {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Use the supported cache env interface and the same identities as act config.
	code, out, diagnostic := run(t, options, "cache", "env", "--for", "container", "--runtime", act.RuntimeKey(runner))
	var env config.Environment
	if code != 0 || json.Unmarshal([]byte(out), &env) != nil {
		t.Fatalf("container environment: %d %s %s", code, out, diagnostic)
	}
	production := func(data string) *strategy.Production {
		layout, err := strategy.ResolveLayout("linux-x64", strategy.PathFacts{Home: home, XDGDataHome: data, XDGStateHome: env.Variables["XDG_STATE_HOME"]})
		if err != nil {
			t.Fatal(err)
		}
		return strategy.NewProduction(cat, layout, strategy.PublisherUser)
	}
	for _, id := range []string{"act", "gitleaks"} {
		pkg := cat.Packages[id]
		// The old environment still refuses nested installation: retain the guard.
		if _, err := production(legacyData).ResolveRoots([]catalog.Package{pkg}, "linux-x64", nil); err == nil || !strings.Contains(err.Error(), "legacy or nested managed parent") {
			t.Fatalf("legacy %s parent was not refused: %v", id, err)
		}
		p := production(env.Variables["XDG_DATA_HOME"])
		roots, err := p.ResolveRoots([]catalog.Package{pkg}, "linux-x64", nil)
		if err != nil {
			t.Fatalf("container %s preparation still selects legacy payload: %v", id, err)
		}
		item, err := p.PlanPackage(pkg, "linux-x64", roots, engine.ProbeResult{State: engine.ProbeAbsent})
		want := filepath.Join(mounted, "data-versioned", "keroack", "packages", id, pkg.EffectiveVersion("linux-x64"))
		if err != nil || roots[id] != want || item.Root != want {
			t.Fatalf("%s plan: roots=%v item=%+v err=%v; want %s", id, roots, item, err, want)
		}
	}
	if env.Variables["XDG_STATE_HOME"] != filepath.Join(mounted, "state") {
		t.Fatalf("state moved: %s", env.Variables["XDG_STATE_HOME"])
	}
	for path, want := range preserved {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("legacy bytes changed at %s: %q, %v", path, got, err)
		}
	}
}
