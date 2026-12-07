package infratest

import (
	"encoding/json"
	"os"
	"testing"
)

// Catalog is a test-facing view of provision/catalog.json replacing tests/catalog_json.py.
// Because internal/infratest is shared by both provision/... and tools/..., it reads
// catalog.json directly without importing provision/internal/catalog.
type Catalog struct {
	Schema         int                 `json:"schema"`
	AptSnapshot    string              `json:"apt_snapshot"`
	AptSnapshotLag *CatalogLag         `json:"apt_snapshot_lag,omitempty"`
	Agreements     []CatalogAgreement  `json:"agreements,omitempty"`
	Platforms      []CatalogPlatform   `json:"platforms"`
	RootUnits      []CatalogRootUnit   `json:"root_units"`
	Artifacts      []CatalogArtifact   `json:"artifacts"`
	Capabilities   []CatalogCapability `json:"capabilities"`
	Packages       []CatalogPackage    `json:"packages"`
	Actions        []CatalogAction     `json:"actions,omitempty"`
	Raw            map[string]any      `json:"-"`
}

// CatalogLag records a documented lag behind upstream.
type CatalogLag struct {
	Reason string `json:"reason"`
	Until  string `json:"until,omitempty"`
	Event  string `json:"event,omitempty"`
}

// CatalogAgreement represents one agreement entry in catalog.json.
type CatalogAgreement struct {
	ID   string `json:"id"`
	Text string `json:"text,omitempty"`
}

// CatalogPlatform represents one supported platform in catalog.json.
type CatalogPlatform struct {
	ID           string `json:"id"`
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}

// CatalogRootUnit represents one root_units entry in catalog.json.
type CatalogRootUnit struct {
	ID        string `json:"id"`
	Override  bool   `json:"override"`
	Exception string `json:"exception"`
}

// CatalogArtifact represents one downloadable or OCI artifact in catalog.json.
type CatalogArtifact struct {
	ID                  string            `json:"id"`
	Version             string            `json:"version"`
	Kind                string            `json:"kind"`
	Platform            string            `json:"platform"`
	Architecture        string            `json:"architecture"`
	URL                 string            `json:"url"`
	SHA256              string            `json:"sha256"`
	Size                *int64            `json:"size"`
	Archive             *string           `json:"archive"`
	ArchiveRootName     *string           `json:"archive_root_name"`
	ArchiveRootMode     *string           `json:"archive_root_mode"`
	ArchiveSubroot      *string           `json:"archive_subroot"`
	InstalledExecutable *string           `json:"installed_executable"`
	Upstream            []CatalogUpstream `json:"upstream,omitempty"`
}

// CatalogCapability represents one capability entry in catalog.json.
type CatalogCapability struct {
	ID              string   `json:"id"`
	Supplier        string   `json:"supplier"`
	DirectPlatforms []string `json:"direct_platforms"`
}

// CatalogProbeExpected represents one expected probe key/value pair.
type CatalogProbeExpected struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// CatalogProbe describes how a package is probed.
type CatalogProbe struct {
	Kind       string                 `json:"kind"`
	Executable string                 `json:"executable"`
	Expected   []CatalogProbeExpected `json:"expected"`
}

// CatalogUpstream tracks an upstream feed and optional lag metadata.
type CatalogUpstream struct {
	Tracks string         `json:"tracks,omitempty"`
	Feed   map[string]any `json:"feed,omitempty"`
	Lag    *CatalogLag    `json:"lag,omitempty"`
}

// CatalogPackage represents one package entry in catalog.json.
type CatalogPackage struct {
	ID               string                    `json:"id"`
	InstallUnit      string                    `json:"install_unit"`
	Strategy         string                    `json:"strategy"`
	VersionPolicy    string                    `json:"version_policy"`
	VersionArguments map[string]string         `json:"version_arguments"`
	Pin              *string                   `json:"pin"`
	Pins             map[string]string         `json:"pins"`
	Baselines        map[string]string         `json:"baselines"`
	Capabilities     []string                  `json:"capabilities"`
	Dependencies     []string                  `json:"dependencies"`
	Platforms        []string                  `json:"platforms"`
	RootUnit         *string                   `json:"root_unit"`
	CompanionRoots   map[string][]string       `json:"companion_roots"`
	Artifacts        []string                  `json:"artifacts"`
	Probe            CatalogProbe              `json:"probe"`
	Agreements       []string                  `json:"agreements"`
	PlatformBindings map[string]map[string]any `json:"platform_bindings"`
	Requirements     map[string]map[string]any `json:"requirements"`
	GeneratedCaches  []string                  `json:"generated_caches,omitempty"`
	Upstream         []CatalogUpstream         `json:"upstream,omitempty"`
}

// ProbeExpected returns the package's probe.expected slice as a name->value map
// (matching catalog_json.probe_expected).
func (p CatalogPackage) ProbeExpected() map[string]string {
	out := make(map[string]string, len(p.Probe.Expected))
	for _, item := range p.Probe.Expected {
		out[item.Name] = item.Value
	}
	return out
}

// EffectivePin returns the package's global pin or platform-specific pin if set.
func (p CatalogPackage) EffectivePin(platformID string) string {
	if p.Pin != nil {
		return *p.Pin
	}
	return p.Pins[platformID]
}

// CatalogAction represents one pinned GitHub Action entry in catalog.json.
type CatalogAction struct {
	Repository string            `json:"repository"`
	SHA        string            `json:"sha"`
	Version    string            `json:"version"`
	Upstream   []CatalogUpstream `json:"upstream,omitempty"`
}

func resolveCatalogPath(t testing.TB, path []string) string {
	t.Helper()
	if len(path) > 0 && path[0] != "" {
		return path[0]
	}
	return RepoPath(t, "provision", "catalog.json")
}

func readASCIIFile(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read catalog %s: %v", path, err)
	}
	for i, b := range data {
		if b > 0x7f {
			t.Fatalf("catalog %s contains non-ASCII byte 0x%02x at offset %d", path, b, i)
		}
	}
	return data
}

// LoadCatalog reads provision/catalog.json (or an explicit path) enforcing ASCII
// content and returns a typed Catalog with Raw populated.
func LoadCatalog(t testing.TB, path ...string) *Catalog {
	t.Helper()
	catalogPath := resolveCatalogPath(t, path)
	data := readASCIIFile(t, catalogPath)
	var cat Catalog
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatalf("unmarshal catalog %s: %v", catalogPath, err)
	}
	if err := json.Unmarshal(data, &cat.Raw); err != nil {
		t.Fatalf("unmarshal raw catalog %s: %v", catalogPath, err)
	}
	return &cat
}

// LoadCatalogRaw reads provision/catalog.json (or an explicit path) as an untyped map.
func LoadCatalogRaw(t testing.TB, path ...string) map[string]any {
	t.Helper()
	return LoadCatalog(t, path...).Raw
}

// FindPackage looks up a package by ID without failing the test.
func (c *Catalog) FindPackage(id string) (CatalogPackage, bool) {
	for _, pkg := range c.Packages {
		if pkg.ID == id {
			return pkg, true
		}
	}
	return CatalogPackage{}, false
}

// Package returns the package with id or fails the test (matching catalog_json.package).
func (c *Catalog) Package(t testing.TB, id string) CatalogPackage {
	t.Helper()
	pkg, ok := c.FindPackage(id)
	if !ok {
		t.Fatalf("catalog package %q not found", id)
	}
	return pkg
}

// FindArtifact looks up an artifact by ID without failing the test.
func (c *Catalog) FindArtifact(id string) (CatalogArtifact, bool) {
	for _, art := range c.Artifacts {
		if art.ID == id {
			return art, true
		}
	}
	return CatalogArtifact{}, false
}

// Artifact returns the artifact with id or fails the test (matching catalog_json.artifact).
func (c *Catalog) Artifact(t testing.TB, id string) CatalogArtifact {
	t.Helper()
	art, ok := c.FindArtifact(id)
	if !ok {
		t.Fatalf("catalog artifact %q not found", id)
	}
	return art
}

// FindCapability looks up a capability by ID without failing the test.
func (c *Catalog) FindCapability(id string) (CatalogCapability, bool) {
	for _, cap := range c.Capabilities {
		if cap.ID == id {
			return cap, true
		}
	}
	return CatalogCapability{}, false
}

// Capability returns the capability with id or fails the test.
func (c *Catalog) Capability(t testing.TB, id string) CatalogCapability {
	t.Helper()
	cap, ok := c.FindCapability(id)
	if !ok {
		t.Fatalf("catalog capability %q not found", id)
	}
	return cap
}

// FindRootUnit looks up a root unit by ID without failing the test.
func (c *Catalog) FindRootUnit(id string) (CatalogRootUnit, bool) {
	for _, unit := range c.RootUnits {
		if unit.ID == id {
			return unit, true
		}
	}
	return CatalogRootUnit{}, false
}

// RootUnit returns the root unit with id or fails the test.
func (c *Catalog) RootUnit(t testing.TB, id string) CatalogRootUnit {
	t.Helper()
	unit, ok := c.FindRootUnit(id)
	if !ok {
		t.Fatalf("catalog root unit %q not found", id)
	}
	return unit
}

// FindAction looks up a pinned GitHub Action by repository without failing the test.
func (c *Catalog) FindAction(repository string) (CatalogAction, bool) {
	for _, act := range c.Actions {
		if act.Repository == repository {
			return act, true
		}
	}
	return CatalogAction{}, false
}

// Action returns the pinned GitHub Action for repository or fails the test.
func (c *Catalog) Action(t testing.TB, repository string) CatalogAction {
	t.Helper()
	act, ok := c.FindAction(repository)
	if !ok {
		t.Fatalf("catalog action %q not found", repository)
	}
	return act
}

// Identities returns all catalog identity IDs grouped by kind
// (matching catalog_json.identities).
func (c *Catalog) Identities() map[string][]string {
	out := map[string][]string{
		"package":    make([]string, 0, len(c.Packages)),
		"capability": make([]string, 0, len(c.Capabilities)),
		"root_unit":  make([]string, 0, len(c.RootUnits)),
		"artifact":   make([]string, 0, len(c.Artifacts)),
		"agreement":  make([]string, 0, len(c.Agreements)),
	}
	for _, item := range c.Packages {
		out["package"] = append(out["package"], item.ID)
	}
	for _, item := range c.Capabilities {
		out["capability"] = append(out["capability"], item.ID)
	}
	for _, item := range c.RootUnits {
		out["root_unit"] = append(out["root_unit"], item.ID)
	}
	for _, item := range c.Artifacts {
		out["artifact"] = append(out["artifact"], item.ID)
	}
	for _, item := range c.Agreements {
		out["agreement"] = append(out["agreement"], item.ID)
	}
	return out
}
