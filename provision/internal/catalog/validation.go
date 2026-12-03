package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/platform"
)

type packagePolicy struct {
	probes   map[ProbeKind]bool
	backends map[BackendID]bool
}

func values[T comparable](items ...T) map[T]bool {
	result := make(map[T]bool, len(items))
	for _, item := range items {
		result[item] = true
	}
	return result
}

var packagePolicies = map[StrategyID]packagePolicy{
	StrategyDirectArchive: {
		probes:   values(ProbeCommandVersion, ProbeFileIdentity, ProbeFlutterSDK, ProbeJDK),
		backends: values(BackendManagedDirect),
	},
	StrategyDirectExecutable: {
		probes:   values(ProbeCommandVersion, ProbeKubectlKustomize),
		backends: values(BackendManagedDirect),
	},
	StrategyComponentSet: {
		probes:   values(ProbeAndroidSDK),
		backends: values(BackendManagedComponent),
	},
	StrategyVendorApplication: {
		probes:   values(ProbeDockerReadiness),
		backends: values(BackendAPT, BackendDockerDesktop),
	},
	StrategyPackageManager: {
		probes:   values(ProbeNativePrerequisites, ProbePackageManager),
		backends: values(BackendAPT, BackendHomebrewFormula, BackendVisualStudio, BackendWinget),
	},
	StrategyNativeManager: {
		probes:   values(ProbeCommandVersion, ProbeFileIdentity),
		backends: values(BackendNativeManager),
	},
	StrategyManagedRuntime: {
		probes:   values(ProbeCommandVersion),
		backends: values(BackendManagedRuntime),
	},
}

func ValidRuntimePolicy(strategy StrategyID, probe ProbeKind, backend BackendID) bool {
	policy, ok := packagePolicies[strategy]
	return ok && policy.probes[probe] && policy.backends[backend]
}

func (p Package) ValidRuntimePolicy(platformID string) bool {
	binding, ok := p.PlatformBindings[platformID]
	unit := ""
	if p.RootUnit != nil {
		unit = *p.RootUnit
	}
	return ok && ValidRuntimePolicy(p.Strategy, p.Probe.Kind, binding.Backend) && p.validActivationPolicy(binding) && ValidGeneratedCaches(p.ID, unit, p.GeneratedCaches)
}

func ValidActivation(value ActivationID) bool {
	return validActivation(value)
}

func validateJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value func(int) error
	value = func(depth int) error {
		if depth > 32 {
			return Error{Msg: "catalog JSON nesting exceeds 32"}
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, composite := token.(json.Delim)
		if !composite {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok || seen[name] {
					return Error{Msg: "catalog contains a duplicate object key"}
				}
				seen[name] = true
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		default:
			return Error{Msg: "invalid catalog JSON delimiter"}
		}
		_, err = decoder.Token()
		return err
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Error{Msg: "catalog must contain one JSON document"}
	}
	return nil
}

func uniqueIDs[T any](values []T, id func(T) string, kind string) error {
	if len(values) == 0 {
		return Error{Msg: "catalog has no " + kind}
	}
	seen := map[string]bool{}
	for _, value := range values {
		name := id(value)
		if !ValidInstallUnit(name) || seen[name] {
			return Error{Msg: fmt.Sprintf("invalid or duplicate %s ID: %s", kind, name)}
		}
		seen[name] = true
	}
	return nil
}

func validateIDs(w wireCatalog) error {
	checks := []error{
		uniqueIDs(w.Platforms, func(v Platform) string { return v.ID }, "platform"),
		uniqueIDs(w.RootUnits, func(v RootUnit) string { return v.ID }, "root unit"),
		uniqueIDs(w.Agreements, func(v Agreement) string { return v.ID }, "agreement"),
		uniqueIDs(w.Artifacts, func(v Artifact) string { return v.ID }, "artifact"),
		uniqueIDs(w.Capabilities, func(v Capability) string { return v.ID }, "capability"),
		uniqueIDs(w.Packages, func(v Package) string { return v.ID }, "package"),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	return nil
}

func safeRelative(value string) bool {
	return value != "" && value != "." && !strings.Contains(value, "\\") && !strings.Contains(value, ":") && !strings.HasPrefix(value, "/") && path.Clean(value) == value && value != ".." && !strings.HasPrefix(value, "../")
}

func httpsURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}

func (c *Catalog) validate() error {
	return c.validateWithMetadata(true)
}

func (schema catalogSchema) validateFields(data []byte) error {
	if schema.versionMetadata {
		return nil
	}
	// RawMessage distinguishes an absent field from an explicit null/empty field,
	// including spellings encoding/json otherwise matches case-insensitively.
	type metadataFields struct {
		Upstream json.RawMessage `json:"upstream"`
	}
	var document struct {
		AptSnapshotLag json.RawMessage  `json:"apt_snapshot_lag"`
		Actions        json.RawMessage  `json:"actions"`
		Packages       []metadataFields `json:"packages"`
		Artifacts      []metadataFields `json:"artifacts"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	if document.Actions != nil {
		return Error{Msg: "actions is unsupported by this catalog schema"}
	}
	if document.AptSnapshotLag != nil {
		return Error{Msg: "apt_snapshot_lag is unsupported by this catalog schema"}
	}
	for _, entries := range [][]metadataFields{document.Packages, document.Artifacts} {
		for _, entry := range entries {
			if entry.Upstream != nil {
				return Error{Msg: "upstream is unsupported by this catalog schema"}
			}
		}
	}
	return nil
}

func (c *Catalog) validateWithMetadata(versionMetadata bool) error {
	invalid := func(kind, id string) error { return Error{Msg: fmt.Sprintf("invalid catalog %s: %s", kind, id)} }
	if c.AptSnapshot != "" && !aptSnapshotPattern.MatchString(c.AptSnapshot) {
		return invalid("apt snapshot", c.AptSnapshot)
	}
	if c.AptSnapshotLag != nil && (c.AptSnapshot == "" || !validLag(c.AptSnapshotLag)) {
		return invalid("apt snapshot lag", c.AptSnapshot)
	}
	for id, record := range c.Platforms {
		_, err := platform.ForOS(platform.OS(record.OS))
		if err != nil || !platform.Architecture(record.Architecture).Valid() || id != record.OS+"-"+record.Architecture {
			return invalid("platform", id)
		}
	}
	for id, agreement := range c.Agreements {
		if agreement.Version == "" || !httpsURL(agreement.URL) || len(agreement.Mechanisms) == 0 {
			return invalid("agreement", id)
		}
		for platform, mechanism := range agreement.Mechanisms {
			if _, ok := c.Platforms[platform]; !ok || mechanism == "" {
				return invalid("agreement mechanism", id)
			}
		}
	}
	for id, unit := range c.RootUnits {
		if !slices.Contains([]string{"none", "android-sdk", "macos-jdk", "rust-homes", "uv-python"}, unit.Exception) {
			return invalid("root unit exception", id)
		}
	}
	for id, artifact := range c.Artifacts {
		platform, ok := c.Platforms[artifact.Platform]
		if !ok || artifact.Architecture != platform.Architecture || !ValidVersionToken(artifact.Version) || !sha256Pattern.MatchString(artifact.SHA256) || (artifact.Size != nil && *artifact.Size <= 0) {
			return invalid("artifact", id)
		}
		if artifact.Kind == "container-image" {
			if !strings.HasSuffix(artifact.URL, "@sha256:"+artifact.SHA256) {
				return invalid("container digest", id)
			}
		} else if !slices.Contains([]string{"archive", "executable", "disk-image"}, artifact.Kind) || !httpsURL(artifact.URL) {
			return invalid("artifact source", id)
		}
		if artifact.Kind == "archive" {
			if artifact.Archive == nil || !slices.Contains([]string{"tar-gz", "tar-xz", "zip"}, *artifact.Archive) || artifact.ArchiveRootName == nil || !safeRelative(*artifact.ArchiveRootName) || artifact.ArchiveRootMode == nil || !slices.Contains([]string{"implicit", "synthetic"}, *artifact.ArchiveRootMode) {
				return invalid("archive layout", id)
			}
		}
		for _, value := range []*string{artifact.ArchiveSubroot, artifact.InstalledExecutable} {
			if value != nil && !safeRelative(*value) {
				return invalid("artifact path", id)
			}
		}
		seen := map[string]bool{}
		for _, file := range artifact.CriticalFiles {
			if !safeRelative(file.Path) || !sha256Pattern.MatchString(file.SHA256) || seen[file.Path] || (file.Size != nil && *file.Size < 0) {
				return invalid("critical file", id)
			}
			seen[file.Path] = true
		}
	}
	for id, cap := range c.Capabilities {
		pkg, ok := c.Packages[cap.Supplier]
		if !ok || !slices.Contains(pkg.Capabilities, id) {
			return invalid("capability supplier", id)
		}
		for _, platform := range cap.DirectPlatforms {
			if !slices.Contains(pkg.Platforms, platform) {
				return invalid("direct platform", id)
			}
		}
	}
	for id, pkg := range c.Packages {
		unit := ""
		if pkg.RootUnit != nil {
			unit = *pkg.RootUnit
		}
		if !ValidGeneratedCaches(pkg.ID, unit, pkg.GeneratedCaches) {
			return invalid("generated cache declaration", id)
		}
		policy, supportedStrategy := packagePolicies[pkg.Strategy]
		if !ValidInstallUnit(pkg.InstallUnit) || len(pkg.Platforms) == 0 || len(pkg.Capabilities) == 0 || !supportedStrategy || !policy.probes[pkg.Probe.Kind] || !slices.Contains([]string{"exact", "component-exact", "observational"}, pkg.VersionPolicy) || !safeRelative(pkg.Probe.Executable) {
			return invalid("package", id)
		}
		if pkg.RootUnit != nil {
			if _, ok := c.RootUnits[*pkg.RootUnit]; !ok {
				return invalid("package root", id)
			}
		}
		for _, capability := range pkg.Capabilities {
			if cap, ok := c.Capabilities[capability]; !ok || cap.Supplier != id {
				return invalid("package capability", id)
			}
		}
		for _, agreement := range pkg.Agreements {
			if _, ok := c.Agreements[agreement]; !ok {
				return invalid("package agreement", id)
			}
		}
		for _, artifactID := range pkg.Artifacts {
			if artifact, ok := c.Artifacts[artifactID]; !ok || !slices.Contains(pkg.Platforms, artifact.Platform) {
				return invalid("package artifact", id)
			}
		}
		for _, platform := range pkg.Platforms {
			units := append([]string{}, pkg.CompanionRoots[platform]...)
			if pkg.RootUnit != nil {
				units = append(units, *pkg.RootUnit)
			}
			for _, unit := range units {
				if _, err := c.RootOwner(unit, platform); err != nil {
					return err
				}
			}
			if _, ok := c.Platforms[platform]; !ok {
				return invalid("package platform", id)
			}
			binding, ok := pkg.PlatformBindings[platform]
			if !ok || !policy.backends[binding.Backend] || !pkg.validActivationPolicy(binding) || !slices.Contains([]string{"none", "docker-desktop-accept-license", "visual-studio-vctools"}, binding.InstallerProfile) || !slices.Contains([]string{"none", "machine", "user"}, binding.InstallScope) {
				return invalid("platform binding", id)
			}
			requirement, ok := pkg.Requirements[platform]
			if !ok || requirement.DiskBytes < 0 || !slices.Contains([]string{"none", "user-elevation", "administrator"}, requirement.Privilege) {
				return invalid("package requirement", id)
			}
			versionPolicy, ok := pkg.VersionArguments[platform]
			if !ok || !slices.Contains([]string{"exact-pin", "none", "observational-request"}, versionPolicy) {
				return invalid("version argument", id)
			}
			if pkg.VersionPolicy != "observational" {
				pin := pkg.EffectivePin(platform)
				if pin == nil || !ValidVersionToken(*pin) {
					return invalid("package pin", id)
				}
			}
			for _, depID := range pkg.Dependencies {
				dep, ok := c.Packages[depID]
				if !ok || !slices.Contains(dep.Platforms, platform) {
					return invalid("dependency", id)
				}
			}
			for _, root := range pkg.CompanionRoots[platform] {
				if _, ok := c.RootUnits[root]; !ok {
					return invalid("companion root", id)
				}
			}
			if binding.NativeBootstrap != nil {
				bootstrap := binding.NativeBootstrap
				artifact, ok := c.Artifacts[bootstrap.ArtifactID]
				if !ok || artifact.Platform != platform || artifact.Kind != "executable" || !safeRelative(bootstrap.Executable) {
					return invalid("native bootstrap", id)
				}
			}
			if repository := binding.DockerAptRepository; repository != nil {
				if !httpsURL(repository.RepositoryURL) || !httpsURL(repository.KeyURL) || !sha256Pattern.MatchString(repository.KeySHA256) || len(repository.PrimaryFingerprint) != 40 || len(repository.Suites) == 0 {
					return invalid("apt repository", id)
				}
			}
			for _, component := range binding.NativeComponents {
				if !ValidInstallUnit(component.ID) {
					return invalid("native component", id)
				}
				if _, ok := c.RootUnits[component.RootUnit]; !ok {
					return invalid("native component root", id)
				}
				if component.ArtifactID != nil {
					artifact, ok := c.Artifacts[*component.ArtifactID]
					if !ok || artifact.Platform != platform || !slices.Contains(pkg.Artifacts, *component.ArtifactID) {
						return invalid("native component artifact", id)
					}
				}
				if component.ActivationRootUnit != nil {
					if _, ok := c.RootUnits[*component.ActivationRootUnit]; !ok {
						return invalid("activation root", id)
					}
				}
				for _, value := range append(append([]string{}, component.IncludePaths...), component.CriticalPaths...) {
					if !safeRelative(value) {
						return invalid("component path", id)
					}
				}
			}
		}
		for platform := range pkg.PlatformBindings {
			if !slices.Contains(pkg.Platforms, platform) {
				return invalid("extra platform binding", id)
			}
		}
		if versionMetadata && (pkg.VersionPolicy == "observational") != (len(pkg.Upstream) == 0) {
			return invalid("package upstream", id)
		}
		for _, upstream := range pkg.Upstream {
			if !c.tracked(pkg, upstream.Tracks) || !validUpstream(upstream) {
				return invalid("package upstream", id)
			}
		}
	}
	// An image's digest follows its tag (oci-tag), and its version, when it has one to track, any
	// other feed.
	for id, artifact := range c.Artifacts {
		digests := 0
		for _, upstream := range artifact.Upstream {
			digest := upstream.Tracks == "" && upstream.Feed.Kind == FeedOCITag
			version := upstream.Tracks == "version" && upstream.Feed.Kind != FeedOCITag
			if !(digest || version) || !validUpstream(upstream) {
				return invalid("artifact upstream", id)
			}
			if digest {
				digests++
			}
		}
		if versionMetadata && (artifact.Kind == "container-image") != (digests == 1) || len(artifact.Upstream) > 2 {
			return invalid("artifact upstream", id)
		}
	}
	for _, action := range c.Actions {
		if !actionRepositoryPattern.MatchString(action.Repository) || !commitPattern.MatchString(action.SHA) || !ValidVersionToken(action.Version) || len(action.Upstream) != 1 || action.Upstream[0].Tracks != "" || !validUpstream(action.Upstream[0]) {
			return invalid("action", action.Repository)
		}
	}
	ids := make([]string, 0, len(c.Packages))
	for id := range c.Packages {
		ids = append(ids, id)
	}
	if _, err := c.TopologicalPackages(ids); err != nil {
		return err
	}
	return nil
}

func validActivation(value ActivationID) bool {
	return slices.Contains([]ActivationID{ActivationDirenvShellHooks, ActivationMacOSGNUToolchain, ActivationManagedCommand, ActivationNodeDirect, ActivationNone, ActivationRustcWrapper, ActivationUVPythonInterpreter}, value)
}

var (
	actionRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
	commitPattern           = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ociRepositoryPattern    = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)+$`)
	datePattern             = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// tracked reports whether the package records the version tracks names.
func (c *Catalog) tracked(pkg Package, tracks string) bool {
	switch {
	case tracks == "" || tracks == "pin":
		return pkg.Pin != nil
	case tracks == "artifacts":
		return len(pkg.Artifacts) > 0
	}
	name, expected := strings.CutPrefix(tracks, "expected:")
	return expected && slices.ContainsFunc(pkg.Probe.Expected, func(value ProbeExpected) bool { return value.Name == name })
}

// validUpstream reports whether a feed has the fields its kind reads, and its lag a reason and
// one end.
func validUpstream(upstream Upstream) bool {
	feed := upstream.Feed
	pointer := func(value string) bool { return value == "" || strings.HasPrefix(value, "/") }
	var fields bool
	switch feed.Kind {
	case FeedGitHubReleases, FeedGitHubTags:
		fields = actionRepositoryPattern.MatchString(feed.Repository) && strings.Count(feed.Tag, "{version}") == 1
	case FeedJSONIndex:
		fields = httpsURL(feed.URL) && pointer(feed.Items) && strings.HasPrefix(feed.Version, "/")
		for key, value := range feed.Where {
			switch value.(type) {
			case string, bool:
				fields = fields && pointer(key)
			default:
				fields = false
			}
		}
	case FeedOCITag:
		fields = ociRepositoryPattern.MatchString(feed.Repository) && feed.Tag != ""
	case FeedOCITags:
		fields = ociRepositoryPattern.MatchString(feed.Repository) && strings.Count(feed.Tag, "{version}") == 1
	case FeedAndroidRepository:
		fields = httpsURL(feed.URL) && feed.Path != ""
	case FeedProperties:
		fields = httpsURL(feed.URL) && feed.Version != "" && !strings.ContainsAny(feed.Version, "=/\n")
	}
	return fields && validLag(upstream.Lag)
}

func validLag(lag *Lag) bool {
	return lag == nil || lag.Reason != "" && (lag.Until == "") != (lag.Event == "") && (lag.Until == "" || datePattern.MatchString(lag.Until))
}
