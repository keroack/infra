package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const Schema = 5

type catalogSchema struct {
	restricted      bool
	versionMetadata bool
}

var catalogSchemas = map[int]catalogSchema{
	4:      {restricted: true},
	Schema: {versionMetadata: true},
}

var (
	sha256Pattern   = regexp.MustCompile(`\A[0-9a-f]{64}\z`)
	versionToken    = regexp.MustCompile(`\A[0-9A-Za-z][0-9A-Za-z.+,:_~-]{0,127}\z`)
	installUnitName = regexp.MustCompile(`\A[a-z][a-z0-9]*(?:-[a-z0-9]+)*\z`)
	// UTC timestamp in a dated Ubuntu archive URI.
	aptSnapshotPattern = regexp.MustCompile(`\A[0-9]{8}T[0-9]{6}Z\z`)
)

type Error struct{ Msg string }

func (e Error) Error() string { return e.Msg }

func ValidVersionToken(value string) bool { return versionToken.MatchString(value) }

func ValidInstallUnit(value string) bool { return installUnitName.MatchString(value) }

type Artifact struct {
	ID                  string         `json:"id"`
	Version             string         `json:"version"`
	Kind                string         `json:"kind"`
	Platform            string         `json:"platform"`
	Architecture        string         `json:"architecture"`
	URL                 string         `json:"url"`
	SHA256              string         `json:"sha256"`
	Size                *int64         `json:"size"`
	Archive             *string        `json:"archive"`
	ArchiveRootName     *string        `json:"archive_root_name"`
	ArchiveRootMode     *string        `json:"archive_root_mode"`
	ArchiveSubroot      *string        `json:"archive_subroot"`
	InstalledExecutable *string        `json:"installed_executable"`
	CriticalFiles       []CriticalFile `json:"critical_files,omitempty"`
	// Upstream is a container image's: its tag, whose digest moves, and the feed its version
	// ("version") follows, when it tracks one.
	Upstream []Upstream `json:"upstream,omitempty"`
}

// Upstream is where a version the catalog records comes from: the feed naming the newest, and,
// when the version lags it on purpose, why and until when.
type Upstream struct {
	// Tracks names the version: the package's pin (the default), the version its artifacts share
	// ("artifacts"), or a value its probe expects ("expected:" and its name).
	Tracks string `json:"tracks,omitempty"`
	Feed   Feed   `json:"feed"`
	Lag    *Lag   `json:"lag,omitempty"`
}

type FeedKind string

const (
	FeedGitHubReleases    FeedKind = "github-releases"
	FeedGitHubTags        FeedKind = "github-tags"
	FeedJSONIndex         FeedKind = "json-index"
	FeedOCITag            FeedKind = "oci-tag"
	FeedOCITags           FeedKind = "oci-tags"
	FeedAndroidRepository FeedKind = "android-repository"
	FeedProperties        FeedKind = "properties"
)

// FeedKinds are every kind a feed may be.
var FeedKinds = []FeedKind{FeedGitHubReleases, FeedGitHubTags, FeedJSONIndex, FeedOCITag, FeedOCITags, FeedAndroidRepository, FeedProperties}

// Feed is an upstream as data, its kind deciding which fields it reads: a GitHub repository's
// latest release, or its newest tag, either spelling {version} as tag does; a JSON index at a
// URL, its items (a JSON pointer), the pointers each must match in where ("*" for any true
// value), the pointer to its version and a prefix to drop; an OCI repository's tag, through its
// manifest for platform (os/architecture) when it names one, or its newest tag spelling {version}
// as tag does; the Android repository's stable packages at path, its version the rest of their
// path when path ends with ";" or "-"; or a key=value file at a URL, its version the value of the
// key version names.
type Feed struct {
	Kind       FeedKind       `json:"kind"`
	Repository string         `json:"repository,omitempty"`
	Tag        string         `json:"tag,omitempty"`
	URL        string         `json:"url,omitempty"`
	Items      string         `json:"items,omitempty"`
	Where      map[string]any `json:"where,omitempty"`
	Version    string         `json:"version,omitempty"`
	Prefix     string         `json:"prefix,omitempty"`
	Platform   string         `json:"platform,omitempty"`
	Path       string         `json:"path,omitempty"`
}

// Lag holds a version behind its upstream: why, and until a date or an event.
type Lag struct {
	Reason string `json:"reason"`
	Until  string `json:"until,omitempty"`
	Event  string `json:"event,omitempty"`
}

// Action is a GitHub Action the workflows and actions pin to a commit, with the release it is.
type Action struct {
	Repository string     `json:"repository"`
	SHA        string     `json:"sha"`
	Version    string     `json:"version"`
	Upstream   []Upstream `json:"upstream"`
}

type Capability struct {
	ID              string   `json:"id"`
	Supplier        string   `json:"supplier"`
	DirectPlatforms []string `json:"direct_platforms"`
}

type ProbeExpected struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Probe struct {
	Kind       ProbeKind       `json:"kind"`
	Executable string          `json:"executable"`
	Expected   []ProbeExpected `json:"expected"`
}

type StrategyID string
type ProbeKind string
type BackendID string
type ActivationID string

const (
	StrategyDirectArchive     StrategyID = "direct-archive"
	StrategyDirectExecutable  StrategyID = "direct-executable"
	StrategyComponentSet      StrategyID = "component-set"
	StrategyVendorApplication StrategyID = "vendor-application"
	StrategyPackageManager    StrategyID = "package-manager"
	StrategyNativeManager     StrategyID = "native-manager"
	StrategyManagedRuntime    StrategyID = "managed-runtime"
)

const (
	ProbeAndroidSDK          ProbeKind = "android-sdk"
	ProbeCommandVersion      ProbeKind = "command-version"
	ProbeDockerReadiness     ProbeKind = "docker-readiness"
	ProbeFileIdentity        ProbeKind = "file-identity"
	ProbeFlutterSDK          ProbeKind = "flutter-sdk"
	ProbeJDK                 ProbeKind = "jdk"
	ProbeKubectlKustomize    ProbeKind = "kubectl-kustomize"
	ProbeNativePrerequisites ProbeKind = "native-prerequisites"
	ProbePackageManager      ProbeKind = "package-manager"
)

const (
	BackendAPT              BackendID = "apt"
	BackendDockerDesktop    BackendID = "docker-desktop"
	BackendHomebrewFormula  BackendID = "homebrew-formula"
	BackendManagedComponent BackendID = "managed-component"
	BackendManagedDirect    BackendID = "managed-direct"
	BackendManagedRuntime   BackendID = "managed-runtime"
	BackendNativeManager    BackendID = "native-manager"
	BackendVisualStudio     BackendID = "visual-studio"
	BackendWinget           BackendID = "winget"
)

const (
	ActivationDirenvShellHooks    ActivationID = "direnv-shell-hooks"
	ActivationMacOSGNUToolchain   ActivationID = "macos-gnu-toolchain"
	ActivationManagedCommand      ActivationID = "managed-command"
	ActivationNodeDirect          ActivationID = "node-direct"
	ActivationNone                ActivationID = "none"
	ActivationRustcWrapper        ActivationID = "rustc-wrapper"
	ActivationUVPythonInterpreter ActivationID = "uv-python-interpreter"
)

type Package struct {
	ID               string                     `json:"id"`
	InstallUnit      string                     `json:"install_unit"`
	Strategy         StrategyID                 `json:"strategy"`
	VersionPolicy    string                     `json:"version_policy"`
	VersionArguments map[string]string          `json:"version_arguments"`
	Pin              *string                    `json:"pin"`
	Pins             map[string]string          `json:"pins"`
	Baselines        map[string]string          `json:"baselines"`
	Capabilities     []string                   `json:"capabilities"`
	Dependencies     []string                   `json:"dependencies"`
	Platforms        []string                   `json:"platforms"`
	RootUnit         *string                    `json:"root_unit"`
	CompanionRoots   map[string][]string        `json:"companion_roots"`
	Artifacts        []string                   `json:"artifacts"`
	Probe            Probe                      `json:"probe"`
	Agreements       []string                   `json:"agreements"`
	PlatformBindings map[string]PlatformBinding `json:"platform_bindings"`
	Requirements     map[string]Requirement     `json:"requirements"`
	GeneratedCaches  []GeneratedCachePolicy     `json:"generated_caches,omitempty"`
	Upstream         []Upstream                 `json:"upstream,omitempty"`
}

type GeneratedCachePolicy string

const (
	CacheFlutterBin       GeneratedCachePolicy = "flutter-bin-cache"
	CachePythonBytecode   GeneratedCachePolicy = "python-bytecode"
	CacheChromeExtensions GeneratedCachePolicy = "chrome-extensions"
)

// The package each policy belongs to, installed as the root unit of the same name.
var generatedCacheOwners = map[GeneratedCachePolicy]string{
	CacheFlutterBin:       "flutter",
	CachePythonBytecode:   "python",
	CacheChromeExtensions: "chrome",
}

func ValidGeneratedCaches(packageID, unit string, policies []GeneratedCachePolicy) bool {
	seen := map[GeneratedCachePolicy]bool{}
	for _, policy := range policies {
		if owner, ok := generatedCacheOwners[policy]; seen[policy] || !ok || owner != packageID || unit != packageID {
			return false
		}
		seen[policy] = true
	}
	return true
}

type PlatformBinding struct {
	Backend               BackendID            `json:"backend"`
	InstallIDs            []string             `json:"install_ids"`
	EnvironmentActivation ActivationID         `json:"environment_activation"`
	NativeBootstrap       *NativeBootstrap     `json:"native_bootstrap,omitempty"`
	ObserveID             *string              `json:"observe_id"`
	InstallerProfile      string               `json:"installer_profile"`
	InstallScope          string               `json:"install_scope"`
	DockerAptRepository   *DockerAptRepository `json:"docker_apt_repository"`
	DiskDestinations      []string             `json:"disk_destinations"`
	ReleaseOverrides      map[string][]string  `json:"release_overrides,omitempty"`
	CommandProbes         []CommandProbe       `json:"command_probes,omitempty"`
	NativeComponents      []NativeComponent    `json:"native_components,omitempty"`
}

// NativeInstallIDs returns the native installer's default package IDs before release overrides.
func (b PlatformBinding) NativeInstallIDs(packageID string) []string {
	if len(b.InstallIDs) == 0 {
		return []string{packageID}
	}
	return slices.Clone(b.InstallIDs)
}

type NativeBootstrap struct {
	ArtifactID string   `json:"artifact_id"`
	Executable string   `json:"executable"`
	Profile    string   `json:"profile"`
	Components []string `json:"components"`
}

func (p Package) EffectivePin(platformID string) *string {
	if p.Pin != nil {
		return p.Pin
	}
	if p.Pins == nil {
		return nil
	}
	if value, ok := p.Pins[platformID]; ok {
		copied := value
		return &copied
	}
	return nil
}

func (p Package) EffectiveVersionArgument(platformID string) (string, error) {
	if p.VersionArguments == nil {
		return "", Error{Msg: fmt.Sprintf("package %q has no version-argument policy for platform %q", p.ID, platformID)}
	}
	value, ok := p.VersionArguments[platformID]
	if !ok {
		return "", Error{Msg: fmt.Sprintf("package %q has no version-argument policy for platform %q", p.ID, platformID)}
	}
	return value, nil
}

type RootUnit struct {
	ID        string `json:"id"`
	Override  bool   `json:"override"`
	Exception string `json:"exception"`
}

type Platform struct {
	ID           string `json:"id"`
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}

type wireCatalog struct {
	Schema         int          `json:"schema"`
	AptSnapshot    string       `json:"apt_snapshot"`
	AptSnapshotLag *Lag         `json:"apt_snapshot_lag"`
	Agreements     []Agreement  `json:"agreements"`
	Platforms      []Platform   `json:"platforms"`
	RootUnits      []RootUnit   `json:"root_units"`
	Artifacts      []Artifact   `json:"artifacts"`
	Capabilities   []Capability `json:"capabilities"`
	Packages       []Package    `json:"packages"`
	Actions        []Action     `json:"actions"`
}

type CommandRestriction string

const (
	CommandsOrdinary               CommandRestriction = ""
	CommandsExtractionRepairOnly   CommandRestriction = "extraction-repair-only"
	CommandsFrozenFlutterFreshOnly CommandRestriction = "frozen-flutter-fresh-only"
)

type Catalog struct {
	Schema             int
	CommandRestriction CommandRestriction
	// AptSnapshot is the snapshot.ubuntu.com state Infra's images install Ubuntu packages from;
	// none leaves them on the live archives. With one, apt reads Ubuntu's own sources alone.
	AptSnapshot    string
	AptSnapshotLag *Lag
	Agreements     map[string]Agreement
	Digest         string
	Platforms      map[string]Platform
	RootUnits      map[string]RootUnit
	Artifacts      map[string]Artifact
	Capabilities   map[string]Capability
	Packages       map[string]Package
	Actions        []Action
}

func (c *Catalog) ResolveSelectionName(name, platformID string) (Package, error) {
	if _, ok := c.Platforms[platformID]; !ok {
		return Package{}, Error{Msg: fmt.Sprintf("unknown platform %q", platformID)}
	}
	capability, ok := c.Capabilities[name]
	if !ok || !slices.Contains(capability.DirectPlatforms, platformID) {
		return Package{}, Error{Msg: fmt.Sprintf("%q is not a direct package operation on %q", name, platformID)}
	}
	pkg, ok := c.Packages[capability.Supplier]
	if !ok {
		return Package{}, Error{Msg: fmt.Sprintf("unknown package %q", capability.Supplier)}
	}
	return pkg, nil
}

func (c *Catalog) TopologicalPackages(packageIDs []string) ([]Package, error) {
	selected := map[string]struct{}{}
	var include func(string, []string) error
	include = func(packageID string, trail []string) error {
		for _, item := range trail {
			if item == packageID {
				return Error{Msg: "package dependency cycle: " + strings.Join(append(append([]string{}, trail...), packageID), " -> ")}
			}
		}
		if _, ok := selected[packageID]; ok {
			return nil
		}
		pkg, ok := c.Packages[packageID]
		if !ok {
			return Error{Msg: fmt.Sprintf("unknown package %q", packageID)}
		}
		next := append(append([]string{}, trail...), packageID)
		for _, dependency := range pkg.Dependencies {
			if err := include(dependency, next); err != nil {
				return err
			}
		}
		selected[packageID] = struct{}{}
		return nil
	}
	unique := slices.Compact(slices.Sorted(slices.Values(packageIDs)))
	for _, packageID := range unique {
		if err := include(packageID, nil); err != nil {
			return nil, err
		}
	}
	incoming := map[string]map[string]struct{}{}
	for packageID := range selected {
		incoming[packageID] = map[string]struct{}{}
		for _, dependency := range c.Packages[packageID].Dependencies {
			if _, ok := selected[dependency]; ok {
				incoming[packageID][dependency] = struct{}{}
			}
		}
	}
	var ready []string
	for packageID, deps := range incoming {
		if len(deps) == 0 {
			ready = append(ready, packageID)
		}
	}
	sort.Strings(ready)
	var ordered []Package
	for len(ready) > 0 {
		packageID := ready[0]
		ready = ready[1:]
		ordered = append(ordered, c.Packages[packageID])
		for candidate, deps := range incoming {
			if _, ok := deps[packageID]; !ok {
				continue
			}
			delete(deps, packageID)
			if len(deps) == 0 && !slices.ContainsFunc(ordered, func(p Package) bool { return p.ID == candidate }) && !slices.Contains(ready, candidate) {
				ready = append(ready, candidate)
				sort.Strings(ready)
			}
		}
	}
	if len(ordered) != len(selected) {
		return nil, Error{Msg: "package dependency graph is cyclic"}
	}
	return ordered, nil
}

func Load(path string) (*Catalog, error) {
	return loadCatalog(path, CommandsOrdinary)
}

// LoadForExtractionMetadataRepair additionally accepts schema4's runtime contract,
// without the release-tracking metadata introduced in schema5. A schema4 result
// authorizes only repair and retains the original catalogue digest.
func LoadForExtractionMetadataRepair(path string) (*Catalog, error) {
	return loadCatalog(path, CommandsExtractionRepairOnly)
}

func loadCatalog(path string, restriction CommandRestriction) (*Catalog, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, Error{Msg: "catalog is unavailable: " + path}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, Error{Msg: "catalog must be a physical regular file: " + path}
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, Error{Msg: "catalog could not be opened"}
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, Error{Msg: "catalog changed while opening"}
	}
	data, err := io.ReadAll(io.LimitReader(file, 2*1024*1024+1))
	if err != nil {
		return nil, Error{Msg: "catalog could not be read"}
	}
	if err := validateWire(data); err != nil {
		return nil, err
	}
	if err := validateJSON(data); err != nil {
		return nil, Error{Msg: "catalog JSON is invalid: " + err.Error()}
	}
	var wire wireCatalog
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return nil, Error{Msg: "catalog JSON is invalid"}
	}
	schema, supported := catalogSchemas[wire.Schema]
	if !supported || schema.restricted && restriction == CommandsOrdinary {
		return nil, Error{Msg: "unsupported catalog schema"}
	}
	if err := schema.validateFields(data); err != nil {
		return nil, err
	}
	if err := validateIDs(wire); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	catalog := &Catalog{
		Schema:         wire.Schema,
		AptSnapshot:    wire.AptSnapshot,
		AptSnapshotLag: wire.AptSnapshotLag,
		Agreements:     map[string]Agreement{},
		Digest:         hex.EncodeToString(sum[:]),
		Platforms:      map[string]Platform{},
		RootUnits:      map[string]RootUnit{},
		Artifacts:      map[string]Artifact{},
		Capabilities:   map[string]Capability{},
		Packages:       map[string]Package{},
	}
	for _, agreement := range wire.Agreements {
		catalog.Agreements[agreement.ID] = agreement
	}
	for _, platform := range wire.Platforms {
		catalog.Platforms[platform.ID] = platform
	}
	for _, unit := range wire.RootUnits {
		catalog.RootUnits[unit.ID] = unit
	}
	for _, artifact := range wire.Artifacts {
		if artifact.SHA256 != "" && !sha256Pattern.MatchString(artifact.SHA256) {
			return nil, Error{Msg: "invalid artifact SHA-256: " + artifact.ID}
		}
		catalog.Artifacts[artifact.ID] = artifact
	}
	for _, capability := range wire.Capabilities {
		catalog.Capabilities[capability.ID] = capability
	}
	for _, pkg := range wire.Packages {
		if pkg.VersionArguments == nil {
			pkg.VersionArguments = map[string]string{}
		}
		if pkg.Pins == nil {
			pkg.Pins = map[string]string{}
		}
		if pkg.PlatformBindings == nil {
			pkg.PlatformBindings = map[string]PlatformBinding{}
		}
		catalog.Packages[pkg.ID] = pkg
	}
	catalog.Actions = wire.Actions
	if err := catalog.validateWithMetadata(schema.versionMetadata); err != nil {
		return nil, err
	}
	if schema.restricted {
		catalog.CommandRestriction = restriction
	}
	return catalog, nil
}

func LoadAdjacent(start string) (*Catalog, error) {
	dir := start
	for i := 0; i < 8; i++ {
		candidate := filepath.Join(dir, "provision", "catalog.json")
		if _, err := os.Lstat(candidate); err == nil {
			return Load(candidate)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil, Error{Msg: "catalog.json was not found beside the engine"}
}

func validateWire(data []byte) error {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return Error{Msg: "catalog must end with LF"}
	}
	if len(data) > 2*1024*1024 {
		return Error{Msg: "catalog exceeds 2097152 bytes"}
	}
	for _, b := range data {
		if b == '\r' {
			return Error{Msg: "catalog must use LF line endings"}
		}
		if b != '\n' && (b < 0x20 || b > 0x7e) {
			return Error{Msg: "catalog must contain only printable ASCII and LF"}
		}
	}
	return nil
}
