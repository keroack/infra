package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func extractionRepairCatalog(t *testing.T) map[string]any {
	t.Helper()
	body, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	document["schema"] = 4
	delete(document, "actions")
	delete(document, "apt_snapshot_lag")
	for _, section := range []string{"packages", "artifacts"} {
		for _, entry := range document[section].([]any) {
			delete(entry.(map[string]any), "upstream")
		}
	}
	return document
}

func writeExtractionRepairCatalog(t *testing.T, document map[string]any) (string, []byte) {
	t.Helper()
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join(t.TempDir(), "original catalogue.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, body
}

func TestExtractionMetadataRepairLoadsOriginalSchemaAndDigest(t *testing.T) {
	path, original := writeExtractionRepairCatalog(t, extractionRepairCatalog(t))
	cat, err := LoadForExtractionMetadataRepair(path)
	if err != nil {
		t.Fatalf("original schema4 catalogue refused: %v", err)
	}
	if cat.Schema != 4 || cat.CommandRestriction != CommandsExtractionRepairOnly || cat.Digest != fmt.Sprintf("%x", sha256.Sum256(original)) {
		t.Fatalf("schema or raw-byte digest changed: %#v", cat)
	}
	if _, err := cat.ResolveSelectionName("flutter", "linux-x64"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("original catalogue bytes changed")
	}
	if _, err := Load(path); err == nil {
		t.Fatal("ordinary load accepted schema4")
	}
	current, err := LoadForExtractionMetadataRepair(repoCatalogPath(t))
	if err != nil || current.Schema != Schema || current.CommandRestriction != CommandsOrdinary {
		t.Fatalf("current schema repair rejected: %v", err)
	}
}

func TestExtractionMetadataRepairCatalogRejectsUnsupportedSemantics(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"old schema":                func(d map[string]any) { d["schema"] = 3 },
		"future schema":             func(d map[string]any) { d["schema"] = 6 },
		"schema5 without metadata":  func(d map[string]any) { d["schema"] = Schema },
		"schema4 actions":           func(d map[string]any) { d["actions"] = []any{} },
		"schema4 null actions":      func(d map[string]any) { d["ACTIONS"] = nil },
		"schema4 package upstream":  func(d map[string]any) { d["packages"].([]any)[0].(map[string]any)["upstream"] = []any{} },
		"schema4 artifact upstream": func(d map[string]any) { d["artifacts"].([]any)[0].(map[string]any)["UPSTREAM"] = nil },
		"unknown field":             func(d map[string]any) { d["new_semantics"] = true },
		"unknown nested field":      func(d map[string]any) { d["packages"].([]any)[0].(map[string]any)["force"] = true },
		"duplicate ID":              func(d map[string]any) { d["packages"] = append(d["packages"].([]any), d["packages"].([]any)[0]) },
		"dependency cycle":          func(d map[string]any) { d["packages"].([]any)[0].(map[string]any)["dependencies"] = []any{"act"} },
		"unknown dependency": func(d map[string]any) {
			d["packages"].([]any)[0].(map[string]any)["dependencies"] = []any{"unknown-package"}
		},
		"unknown strategy": func(d map[string]any) { d["packages"].([]any)[0].(map[string]any)["strategy"] = "other" },
		"incompatible probe": func(d map[string]any) {
			d["packages"].([]any)[0].(map[string]any)["probe"].(map[string]any)["kind"] = "docker-readiness"
		},
		"missing requirements": func(d map[string]any) { d["packages"].([]any)[0].(map[string]any)["requirements"] = map[string]any{} },
		"unsafe path": func(d map[string]any) {
			d["artifacts"].([]any)[0].(map[string]any)["installed_executable"] = "../escape"
		},
	} {
		t.Run(name, func(t *testing.T) {
			document := extractionRepairCatalog(t)
			mutate(document)
			path, _ := writeExtractionRepairCatalog(t, document)
			if _, err := LoadForExtractionMetadataRepair(path); err == nil {
				t.Fatal("unsupported repair catalogue accepted")
			}
		})
	}
	path, valid := writeExtractionRepairCatalog(t, extractionRepairCatalog(t))
	for name, body := range map[string][]byte{
		"duplicate key": []byte(strings.Replace(string(valid), `"schema":4`, `"schema":4,"schema":4`, 1)),
		"malformed":     []byte("{\n"),
		"oversize":      append(bytes.Repeat([]byte(" "), 2*1024*1024), '\n'),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadForExtractionMetadataRepair(path); err == nil {
				t.Fatal("invalid wire catalogue accepted")
			}
		})
	}
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := LoadForExtractionMetadataRepair(link); err == nil {
		t.Fatal("repair followed catalogue symlink")
	}
}

func TestLoadRealCatalog(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	if cat.Schema != 5 {
		t.Fatalf("schema %d", cat.Schema)
	}
	if len(cat.Digest) != 64 {
		t.Fatalf("digest %s", cat.Digest)
	}
	encoded, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct{ AptSnapshotLag *Lag }
	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		t.Fatal(err)
	}
	want := Lag{Reason: "The act prerequisite image's Ubuntu package set advances only with native runner qualification.", Event: "a newer snapshot passes native act prerequisite-image and runner qualification"}
	if cat.AptSnapshot != "20261216T000000Z" || snapshot.AptSnapshotLag == nil || *snapshot.AptSnapshotLag != want {
		t.Fatalf("snapshot %q, lag %+v; want selected checkpoint and qualification hold", cat.AptSnapshot, snapshot.AptSnapshotLag)
	}
	if _, ok := cat.Platforms["linux-x64"]; !ok {
		t.Fatal("linux platform missing")
	}
	pkg, err := cat.ResolveSelectionName("dart", "linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.ID != "dart" {
		t.Fatalf("dart supplier %s", pkg.ID)
	}
	if capabilities := cat.Packages["flutter"].Capabilities; !slices.Equal(capabilities, []string{"flutter"}) {
		t.Errorf("flutter supplies %v, want flutter alone", capabilities)
	}
}

func TestPlatformValidation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		id, os, architecture string
		invalid              bool
	}{
		{"linux-x64", "linux", "x64", false},
		{"linux-arm64", "linux", "arm64", false},
		{"macos-x64", "macos", "x64", false},
		{"macos-arm64", "macos", "arm64", false},
		{"windows-x64", "windows", "x64", false},
		{"windows-arm64", "windows", "arm64", false},
		{"freebsd-x64", "freebsd", "x64", true},
		{"darwin-arm64", "darwin", "arm64", true},
		{"linux-amd64", "linux", "amd64", true},
		{"linux-386", "linux", "386", true},
		{"Linux-x64", "Linux", "x64", true},
		{"windows-ARM64", "windows", "ARM64", true},
		{"linux-x64", "windows", "x64", true},
		{"linux-x64-extra", "linux", "x64", true},
		{"linux-x64", "linux", "arm64", true},
		{"", "linux", "x64", true},
		{"-x64", "", "x64", true},
		{"linux-", "linux", "", true},
	} {
		t.Run(test.id+"/"+test.os+"/"+test.architecture, func(t *testing.T) {
			cat := Catalog{Platforms: map[string]Platform{test.id: {ID: test.id, OS: test.os, Architecture: test.architecture}}}
			err := cat.validate()
			if test.invalid {
				if err == nil || err.Error() != "invalid catalog platform: "+test.id {
					t.Fatalf("want invalid platform, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("valid platform rejected: %v", err)
			}
		})
	}
}

func TestCatalogPlatformWireIdentityAndAvailability(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct{ Platforms []Platform }
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	cat := loadRepoCatalog(t)
	if cat.Digest != fmt.Sprintf("%x", sha256.Sum256(body)) || len(cat.Platforms) != len(wire.Platforms) {
		t.Fatal("raw digest or platform inventory changed")
	}
	for _, platform := range wire.Platforms {
		if cat.Platforms[platform.ID] != platform {
			t.Fatalf("platform record changed: %s", platform.ID)
		}
		encoded, err := json.Marshal(cat.Platforms[platform.ID])
		want := fmt.Sprintf(`{"id":%q,"os":%q,"architecture":%q}`, platform.ID, platform.OS, platform.Architecture)
		if err != nil || string(encoded) != want {
			t.Fatalf("platform wire shape: %s, %v; want %s", encoded, err, want)
		}
	}
	if _, err := cat.ResolveSelectionName("jq", "linux-x64"); err != nil {
		t.Fatal(err)
	}
	delete(cat.Platforms, "linux-x64")
	if _, err := cat.ResolveSelectionName("jq", "linux-x64"); err == nil || err.Error() != `unknown platform "linux-x64"` {
		t.Fatalf("selection did not follow catalog inventory: %v", err)
	}
}

func TestAptSnapshotLagMetadata(t *testing.T) {
	for _, test := range []struct {
		name     string
		snapshot string
		lag      *Lag
		invalid  bool
	}{
		{name: "event", snapshot: "20261020T000000Z", lag: &Lag{Reason: "qualification", Event: "runner passes"}},
		{name: "date", snapshot: "20261020T000000Z", lag: &Lag{Reason: "qualification", Until: "2026-11-01"}},
		{name: "optional", snapshot: "20261020T000000Z"},
		{name: "absent snapshot"},
		{name: "orphan", lag: &Lag{Reason: "qualification", Event: "runner passes"}, invalid: true},
		{name: "no reason", snapshot: "20261020T000000Z", lag: &Lag{Event: "runner passes"}, invalid: true},
		{name: "no end", snapshot: "20261020T000000Z", lag: &Lag{Reason: "qualification"}, invalid: true},
		{name: "two ends", snapshot: "20261020T000000Z", lag: &Lag{Reason: "qualification", Until: "2026-11-01", Event: "runner passes"}, invalid: true},
		{name: "invalid date", snapshot: "20261020T000000Z", lag: &Lag{Reason: "qualification", Until: "soon"}, invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, err := os.ReadFile(repoCatalogPath(t))
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(body, &document); err != nil {
				t.Fatal(err)
			}
			document["apt_snapshot"], document["apt_snapshot_lag"] = test.snapshot, test.lag
			path, _ := writeExtractionRepairCatalog(t, document)
			cat, err := Load(path)
			if test.invalid {
				if err == nil || !strings.Contains(err.Error(), "apt snapshot lag") {
					t.Fatalf("want invalid apt snapshot lag, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid snapshot metadata refused: %v", err)
			}
			encoded, err := json.Marshal(cat)
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ AptSnapshotLag *Lag }
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if (got.AptSnapshotLag == nil) != (test.lag == nil) || test.lag != nil && *got.AptSnapshotLag != *test.lag {
				t.Fatalf("lag %+v, want %+v", got.AptSnapshotLag, test.lag)
			}
		})
	}
}

func TestSchema4RejectsAptSnapshotLagPresence(t *testing.T) {
	for _, field := range []string{"apt_snapshot_lag", "APT_SNAPSHOT_LAG", "Apt_Snapshot_Lag"} {
		for _, lag := range []any{nil, map[string]any{"reason": "qualification", "event": "runner passes"}} {
			t.Run(fmt.Sprintf("%s/%v", field, lag), func(t *testing.T) {
				document := extractionRepairCatalog(t)
				document[field] = lag
				path, _ := writeExtractionRepairCatalog(t, document)
				if _, err := LoadForExtractionMetadataRepair(path); err == nil || !strings.Contains(err.Error(), "apt_snapshot_lag is unsupported by this catalog schema") {
					t.Fatalf("want schema4 metadata rejection, got %v", err)
				}
			})
		}
	}
}

func TestEnvironmentActivationHasNoContextOverride(t *testing.T) {
	t.Parallel()
	binding := PlatformBinding{EnvironmentActivation: ActivationDirenvShellHooks}
	if got := binding.EnvironmentActivation; got != ActivationDirenvShellHooks {
		t.Fatalf("activation %q", got)
	}
}

func TestRealCatalogKeepsDirenvActivationByPlatform(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	pkg, ok := cat.Packages["direnv"]
	if !ok {
		t.Fatal("direnv package missing")
	}
	for platformID := range cat.Platforms {
		binding := pkg.PlatformBindings[platformID]
		if got := binding.EnvironmentActivation; got != ActivationDirenvShellHooks {
			t.Errorf("%s activation %q", platformID, got)
		}
	}
}

// The pipeline's tools are exact executables at their package's pin, sized, and kubectl's probe
// expects that pin.
func TestRealCatalogPipelineToolPins(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	for _, id := range []string{"kind", "kubectl", "yq"} {
		pkg, ok := cat.Packages[id]
		if !ok || pkg.Pin == nil {
			t.Errorf("package %s pin = %#v", id, pkg.Pin)
			continue
		}
		for _, artifactID := range pkg.Artifacts {
			artifact := cat.Artifacts[artifactID]
			if artifact.Version != *pkg.Pin || artifact.Kind != "executable" || artifact.Size == nil || *artifact.Size <= 0 {
				t.Errorf("artifact %s = %#v", artifactID, artifact)
			}
		}
	}
	kubectl := cat.Packages["kubectl"]
	if len(kubectl.Probe.Expected) != 2 || kubectl.Probe.Expected[0] != (ProbeExpected{Name: "kubectl-version", Value: *kubectl.Pin}) ||
		kubectl.Probe.Expected[1].Name != "kustomize-version" {
		t.Errorf("kubectl probe = %#v", kubectl.Probe.Expected)
	}
}

// rustc reports the pin, rustup the version its bootstrap executables share, and the pin's channel
// manifest, which names the toolchain's archives, is pinned by its SHA-256.
func TestRealCatalogRustProbeExpectsItsPins(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	rust := cat.Packages["rust"]
	for _, id := range rust.Artifacts {
		want := []ProbeExpected{{Name: "rust-version", Value: *rust.Pin}, {Name: "rustup-version", Value: cat.Artifacts[id].Version}, {Name: "channel-manifest-sha256"}}
		got := slices.Clone(rust.Probe.Expected)
		if len(got) == len(want) && sha256Pattern.MatchString(got[2].Value) {
			got[2].Value = ""
		}
		if !slices.Equal(got, want) {
			t.Errorf("rust probe = %#v, want %#v from %s", rust.Probe.Expected, want, id)
		}
	}
}

// Rust's pin moves with its channel manifest's digest: the value static.rust-lang.org publishes as
// dist/channel-rust-VERSION.toml.sha256, read when the pin was set.
func TestRealCatalogRustChannelManifestFollowsThePin(t *testing.T) {
	t.Parallel()
	const version, digest = "1.100.1", "5b7037aed7436905b9c8ebc5af92554df9e045408a294a8f08f216ff7687d273"
	rust := loadRepoCatalog(t).Packages["rust"]
	pinned := ""
	for _, expected := range rust.Probe.Expected {
		if expected.Name == "channel-manifest-sha256" {
			pinned = expected.Value
		}
	}
	if *rust.Pin != version || pinned != digest {
		t.Fatalf("Rust %s pins channel manifest %q; record channel-rust-%s.toml's digest here and in the catalog", *rust.Pin, pinned, *rust.Pin)
	}
}

func TestRealCatalogLinuxX64MeasuredInstallBounds(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	const platform = "linux-x64"
	const smallTools = "the small-tools trial of 16 November 2026"
	const decemberTrial = "the isolated Linux x64 install of 15 December 2026"
	for _, row := range []struct {
		id, version string
		peak        int64
		receipt     string
	}{
		{"act", "0.2.99", 39_034_880, decemberTrial},
		{"android", "30.0.16248370", 4_155_691_008, "the Android cold install of 18 November 2026"},
		{"android-cli", "1.1.17205650", 66_195_456, decemberTrial},
		{"buf", "1.76.0", 50_626_560, decemberTrial},
		{"dart", "3.14.4", 1_283_858_432, decemberTrial},
		{"direnv", "2.38.2", 15_527_936, smallTools},
		{"flutter", "3.50.3", 5_732_327_424, decemberTrial},
		{"gh", "2.107.0", 73_248_768, decemberTrial},
		{"gitleaks", "8.30.1", 38_543_360, smallTools},
		{"go", "1.27.5", 437_870_592, decemberTrial},
		{"golangci-lint", "2.16.0", 64_483_328, decemberTrial},
		{"helm", "4.3.3", 107_167_744, decemberTrial},
		{"jdk", "25.0.5.1+2", 600_182_784, decemberTrial},
		{"jq", "1.8.2", 2_338_816, smallTools},
		{"kind", "0.33.0", 10_608_640, smallTools},
		{"kubectl", "1.38.0", 60_854_272, "the isolated Linux x64 install of 16 December 2026"},
		{"node", "26.15.0", 312_778_752, decemberTrial},
		{"opentofu", "1.13.11", 184_573_952, smallTools},
		{"python", "3.14.11", 138_661_888, decemberTrial},
		{"ripgrep", "16.0.0", 9_019_392, decemberTrial},
		{"rust", "1.100.1", 966_451_200, decemberTrial},
		{"sccache", "0.21.0", 74_715_136, decemberTrial},
		{"uv", "0.13.16", 75_898_880, "the isolated Linux x64 install of 16 December 2026"},
		{"yq", "4.55.1", 15_601_664, decemberTrial},
	} {
		t.Run(row.id, func(t *testing.T) {
			pkg := cat.Packages[row.id]
			if got := pkg.EffectiveVersion(platform); got != row.version {
				t.Fatalf("%s version = %q, want %q from %s", platform, got, row.version, row.receipt)
			}
			const mib = 1 << 20
			// Add 25% to the measured peak and round up to a whole MiB.
			want := ((5*row.peak + 4*mib - 1) / (4 * mib)) * mib
			if got := pkg.Requirements[platform].DiskBytes; got != want {
				t.Errorf("%s %s disk_bytes = %d, want %d for peak %d from %s", platform, row.version, got, want, row.peak, row.receipt)
			}
		})
	}
}

func TestRealCatalogChromeLinuxRuntimeRequirements(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	pkg := cat.Packages["chrome"]
	linux := pkg.PlatformBindings["linux-x64"]
	wantCurrent := []string{
		"ca-certificates", "fonts-liberation", "libasound2t64", "libatk-bridge2.0-0t64",
		"libatk1.0-0t64", "libatspi2.0-0t64", "libc6", "libcairo2", "libcups2t64",
		"libcurl4t64", "libdbus-1-3", "libexpat1", "libgbm1", "libglib2.0-0t64",
		"libgtk-3-0t64", "libnspr4", "libnss3", "libpango-1.0-0", "libudev1",
		"libvulkan1", "libx11-6", "libxcb1", "libxcomposite1", "libxdamage1",
		"libxext6", "libxfixes3", "libxkbcommon0", "libxrandr2", "wget", "xdg-utils",
	}
	if !slices.Equal(linux.InstallIDs, wantCurrent) {
		t.Fatalf("Chrome Linux runtime packages %#v", linux.InstallIDs)
	}
	for _, suite := range []string{"noble", "resolute"} {
		if !slices.Equal(linux.ReleaseOverrides[suite], wantCurrent) {
			t.Errorf("Chrome %s runtime packages %#v", suite, linux.ReleaseOverrides[suite])
		}
	}
	if requirement := pkg.Requirements["linux-x64"]; requirement.Privilege != "user-elevation" {
		t.Errorf("Chrome Linux privilege %q", requirement.Privilege)
	}
	if !slices.Equal(linux.DiskDestinations, []string{"linux-apt", "managed-root"}) {
		t.Errorf("Chrome Linux disk destinations %#v", linux.DiskDestinations)
	}
	for _, platformID := range []string{"macos-arm64", "windows-x64"} {
		binding := pkg.PlatformBindings[platformID]
		if len(binding.InstallIDs) != 0 || len(binding.ReleaseOverrides) != 0 {
			t.Errorf("Chrome Linux dependencies leaked into %s: %#v", platformID, binding)
		}
		if requirement := pkg.Requirements[platformID]; requirement.Privilege != "none" {
			t.Errorf("Chrome %s privilege %q", platformID, requirement.Privilege)
		}
	}
}

func TestLoadRejectsSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	physical := filepath.Join(dir, "catalog.json")
	if err := os.WriteFile(physical, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(physical, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := Load(link); err == nil {
		t.Fatal("expected symlink refusal")
	}
}

func loadRepoCatalog(t *testing.T) *Catalog {
	t.Helper()
	cat, err := Load(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func repoCatalogPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := filepath.Dir(file)
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "provision", "catalog.json")
		if _, err := os.Lstat(candidate); err == nil {
			return candidate
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("provision/catalog.json not found")
	return ""
}

func TestLoadRejectsInvalidSchemaAndGraph(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(repoCatalogPath(t))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(map[string]any){
		"unknown field":            func(c map[string]any) { c["unrecognized_policy"] = true },
		"undated apt snapshot":     func(c map[string]any) { c["apt_snapshot"] = "latest" },
		"unknown nested field":     func(c map[string]any) { c["packages"].([]any)[0].(map[string]any)["ignore_failures"] = true },
		"legacy platform contexts": func(c map[string]any) { c["platforms"].([]any)[0].(map[string]any)["contexts"] = []any{"host-linux"} },
		"legacy root defaults": func(c map[string]any) {
			c["root_units"].([]any)[0].(map[string]any)["defaults"] = map[string]any{"host-linux": "/tmp"}
		},
		"legacy root version owner": func(c map[string]any) { c["root_units"].([]any)[0].(map[string]any)["version_owner"] = "act" },
		"unknown root exception":    func(c map[string]any) { c["root_units"].([]any)[0].(map[string]any)["exception"] = "magic" },
		"profiles":                  func(c map[string]any) { c["profiles"] = []any{} },
		"duplicate identity":        func(c map[string]any) { c["packages"] = append(c["packages"].([]any), c["packages"].([]any)[0]) },
		"missing supplier":          func(c map[string]any) { c["capabilities"].([]any)[0].(map[string]any)["supplier"] = "missing" },
		"dependency cycle":          func(c map[string]any) { c["packages"].([]any)[0].(map[string]any)["dependencies"] = []any{"act"} },
		"missing requirement":       func(c map[string]any) { c["packages"].([]any)[0].(map[string]any)["requirements"] = map[string]any{} },
		"invalid archive path": func(c map[string]any) {
			c["artifacts"].([]any)[0].(map[string]any)["installed_executable"] = "../escape"
		},
		"unverified artifact": func(c map[string]any) { c["artifacts"].([]any)[0].(map[string]any)["sha256"] = "" },
		"insecure source":     func(c map[string]any) { c["artifacts"].([]any)[0].(map[string]any)["url"] = "http://example.test/a" },
		"unknown strategy":    func(c map[string]any) { c["packages"].([]any)[0].(map[string]any)["strategy"] = "magic" },
		"unknown probe": func(c map[string]any) {
			c["packages"].([]any)[0].(map[string]any)["probe"].(map[string]any)["kind"] = "magic"
		},
		"unsupported strategy probe": func(c map[string]any) {
			c["packages"].([]any)[0].(map[string]any)["probe"].(map[string]any)["kind"] = "docker-readiness"
		},
		"unsupported strategy backend": func(c map[string]any) {
			pkg := c["packages"].([]any)[0].(map[string]any)
			for _, binding := range pkg["platform_bindings"].(map[string]any) {
				binding.(map[string]any)["backend"] = "apt"
			}
		},
		"unknown activation": func(c map[string]any) {
			pkg := c["packages"].([]any)[0].(map[string]any)
			for _, binding := range pkg["platform_bindings"].(map[string]any) {
				binding.(map[string]any)["environment_activation"] = "magic"
			}
		},
		"legacy context activation": func(c map[string]any) {
			pkg := c["packages"].([]any)[0].(map[string]any)
			for _, binding := range pkg["platform_bindings"].(map[string]any) {
				binding.(map[string]any)["context_activations"] = map[string]any{"host-linux": "none"}
			}
		},
		"pin without an upstream": func(c map[string]any) { delete(c["packages"].([]any)[0].(map[string]any), "upstream") },
		"unknown feed": func(c map[string]any) {
			firstUpstream(c)["feed"].(map[string]any)["kind"] = "magic"
		},
		"feed without its fields": func(c map[string]any) {
			delete(firstUpstream(c)["feed"].(map[string]any), "repository")
		},
		"untracked version": func(c map[string]any) { firstUpstream(c)["tracks"] = "expected:nothing" },
		"lag without a reason": func(c map[string]any) {
			firstUpstream(c)["lag"] = map[string]any{"until": "2026-11-01"}
		},
		"lag until and after an event": func(c map[string]any) {
			firstUpstream(c)["lag"] = map[string]any{"reason": "r", "until": "2026-11-01", "event": "e"}
		},
		"undated lag": func(c map[string]any) { firstUpstream(c)["lag"] = map[string]any{"reason": "r", "until": "soon"} },
		"image without an upstream": func(c map[string]any) {
			for _, artifact := range c["artifacts"].([]any) {
				delete(artifact.(map[string]any), "upstream")
			}
		},
		"action without its commit": func(c map[string]any) { c["actions"].([]any)[0].(map[string]any)["sha"] = "v7" },
		"where of another type": func(c map[string]any) {
			upstreamOf(c, "go")["feed"].(map[string]any)["where"] = map[string]any{"/stable": 1}
		},
		"version without a pointer": func(c map[string]any) { upstreamOf(c, "go")["feed"].(map[string]any)["version"] = "version" },
		"android feed without its path": func(c map[string]any) {
			delete(upstreamOf(c, "android")["feed"].(map[string]any), "path")
		},
		"image without its digest's upstream": func(c map[string]any) {
			for _, artifact := range c["artifacts"].([]any) {
				if upstream, ok := artifact.(map[string]any)["upstream"]; ok {
					artifact.(map[string]any)["upstream"] = append([]any{}, map[string]any{"tracks": "version", "feed": upstream.([]any)[0].(map[string]any)["feed"]})
				}
			}
		},
		"image upstream of another kind": func(c map[string]any) {
			for _, artifact := range c["artifacts"].([]any) {
				if upstream, ok := artifact.(map[string]any)["upstream"]; ok {
					upstream.([]any)[0].(map[string]any)["feed"] = map[string]any{"kind": "github-releases", "repository": "a/b", "tag": "{version}"}
				}
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var document map[string]any
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			mutate(document)
			changed, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			filename := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(filename, append(changed, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(filename); err == nil {
				t.Fatal("invalid catalog accepted")
			}
		})
	}
}

// firstUpstream is the first package's first upstream, the act package's pin.
func firstUpstream(c map[string]any) map[string]any {
	return upstreamOf(c, "act")
}

// upstreamOf is a package's first upstream.
func upstreamOf(c map[string]any, id string) map[string]any {
	for _, pkg := range c["packages"].([]any) {
		if pkg.(map[string]any)["id"] == id {
			return pkg.(map[string]any)["upstream"].([]any)[0].(map[string]any)
		}
	}
	return nil
}

func TestEveryPinKnowsItsUpstream(t *testing.T) {
	t.Parallel()
	cat := loadRepoCatalog(t)
	for id, pkg := range cat.Packages {
		if (pkg.VersionPolicy == "observational") != (len(pkg.Upstream) == 0) {
			t.Errorf("package %s (%s) declares %d upstreams", id, pkg.VersionPolicy, len(pkg.Upstream))
		}
	}
	for id, artifact := range cat.Artifacts {
		if (artifact.Kind == "container-image") != (len(artifact.Upstream) > 0) {
			t.Errorf("artifact %s (%s) declares %d upstreams", id, artifact.Kind, len(artifact.Upstream))
		}
	}
	if len(cat.Actions) == 0 {
		t.Error("no action is pinned")
	}
}

func TestLoadRejectsDuplicateJSONKeysAndOversize(t *testing.T) {
	t.Parallel()
	for name, data := range map[string][]byte{
		"duplicate": []byte("{\"schema\":1,\"schema\":1}\n"),
		"oversize":  append(bytes.Repeat([]byte(" "), 2*1024*1024), '\n'),
	} {
		t.Run(name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(filename, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(filename); err == nil {
				t.Fatal("invalid wire catalog accepted")
			}
		})
	}
}
