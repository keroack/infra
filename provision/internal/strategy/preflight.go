package strategy

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

type volumeCapacity struct {
	ID        string
	Available uint64
}

func (p *Production) Preflight(packages []catalog.Package, platformID string, roots map[string]string) error {
	var operations []string
	for _, pkg := range packages {
		if pkg.Requirements[platformID].Privilege != "none" || pkg.ID == "docker" && strings.HasPrefix(platformID, "windows-") {
			operations = append(operations, pkg.ID)
		}
	}
	confirm := p.ConfirmElevation
	if confirm != nil {
		p.ConfirmElevation = func(requirement string) bool {
			return confirm(requirement + " for required host operations in " + strings.Join(operations, ", "))
		}
		defer func() { p.ConfirmElevation = confirm }()
	}
	return p.preflight(packages, platformID, roots, destinationCapacity, p.checkPrivilege)
}

// agreementMechanisms are the tools and installers that put an agreement before its user.
var agreementMechanisms = []string{"android-cli", "docker-desktop", "visual-studio", "winget-package", "winget-source"}

func (p *Production) preflight(packages []catalog.Package, platformID string, roots map[string]string, capacity func(string) (volumeCapacity, error), privilege func(string) error) error {
	required := map[string]uint64{}
	available := map[string]uint64{}
	for _, pkg := range packages {
		switch pkg.Strategy {
		case catalog.StrategyDirectArchive, catalog.StrategyComponentSet, catalog.StrategyNativeManager:
			root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
			if err != nil {
				return err
			}
			if err := p.preflightPackageMetadata(pkg, platformID, root); err != nil {
				return err
			}
		case catalog.StrategyDirectExecutable, catalog.StrategyManagedRuntime, catalog.StrategyPackageManager, catalog.StrategyVendorApplication:
		}
		pkg, requirement, _, err := p.conditionalRequirements(pkg, platformID)
		if err != nil {
			return err
		}
		binding := pkg.PlatformBindings[platformID]
		if binding.Backend == "not-applicable" {
			continue
		}
		for _, agreementID := range pkg.Agreements {
			agreement, ok := p.Catalog.Agreements[agreementID]
			if !ok {
				return fmt.Errorf("unknown agreement: %s", agreementID)
			}
			mechanism, applicable := agreement.Mechanisms[platformID]
			if !applicable {
				continue
			}
			if !slices.Contains(agreementMechanisms, mechanism) {
				return fmt.Errorf("unsupported-agreement: %s", agreementID)
			}
		}
		if err := privilege(requirement.Privilege); err != nil {
			return fmt.Errorf("%s: %w", pkg.ID, err)
		}
		if requirement.DiskBytes == 0 {
			continue
		}
		destinations, err := p.diskDestinations(pkg, platformID, roots)
		if err != nil {
			return err
		}
		if len(destinations) == 0 {
			return fmt.Errorf("unknown disk destinations for %s", pkg.ID)
		}
		packageVolumes := map[string]bool{}
		for _, destination := range destinations {
			volume, err := capacity(destination)
			if err != nil || volume.ID == "" {
				return fmt.Errorf("disk facts unavailable for %s at %s: %v", pkg.ID, destination, err)
			}
			if packageVolumes[volume.ID] {
				continue
			}
			packageVolumes[volume.ID] = true
			amount := uint64(requirement.DiskBytes)
			if amount > math.MaxUint64-required[volume.ID] {
				return fmt.Errorf("disk requirement overflow")
			}
			required[volume.ID] += amount
			if current, seen := available[volume.ID]; !seen || volume.Available < current {
				available[volume.ID] = volume.Available
			}
		}
	}
	for id, amount := range required {
		if amount > available[id] {
			return fmt.Errorf("insufficient disk on %s: need %d bytes, available %d", id, amount, available[id])
		}
	}
	return nil
}

func (p *Production) conditionalRequirements(pkg catalog.Package, platformID string) (catalog.Package, catalog.Requirement, []string, error) {
	requirement, ok := pkg.Requirements[platformID]
	if !ok {
		return pkg, requirement, nil, fmt.Errorf("missing requirements for %s", pkg.ID)
	}
	binding := pkg.PlatformBindings[platformID]
	prerequisites := slices.Clone(binding.InstallIDs)
	if prerequisites == nil {
		prerequisites = []string{}
	}
	if pkg.ID == "docker" {
		switch {
		case strings.HasPrefix(platformID, "linux-") && p.dockerRootlessReady():
			requirement.Privilege = "none"
			prerequisites = []string{}
			binding.DiskDestinations = []string{"user-home"}
		case strings.HasPrefix(platformID, "windows-"):
			if err := dockerWindowsHostSupported(); err != nil {
				return pkg, requirement, prerequisites, err
			}
			arguments, err := p.dockerWSLAction()
			if err != nil {
				return pkg, requirement, prerequisites, err
			}
			if len(arguments) == 0 {
				requirement.Privilege = "none"
				prerequisites = []string{}
			} else {
				requirement.Privilege = "administrator"
				prerequisites = []string{"wsl-2"}
			}
		}
		pkg.PlatformBindings = maps.Clone(pkg.PlatformBindings)
		pkg.PlatformBindings[platformID] = binding
	}
	if pkg.Strategy == catalog.StrategyDirectArchive && strings.HasPrefix(platformID, "linux-") && (len(binding.InstallIDs) > 0 || len(binding.ReleaseOverrides) > 0) {
		missing, err := p.missingLinuxArchivePrerequisites(pkg, platformID)
		if err != nil {
			return pkg, requirement, nil, fmt.Errorf("%s: %w", pkg.ID, err)
		}
		prerequisites = missing
		if len(missing) == 0 {
			prerequisites = []string{}
			if requirement.Privilege == "user-elevation" {
				requirement.Privilege = "none"
			}
			binding.DiskDestinations = slices.DeleteFunc(slices.Clone(binding.DiskDestinations), func(destination string) bool {
				return destination == "linux-apt"
			})
			pkg.PlatformBindings = maps.Clone(pkg.PlatformBindings)
			pkg.PlatformBindings[platformID] = binding
		}
	}
	return pkg, requirement, prerequisites, nil
}

func (p *Production) PlanPackage(pkg catalog.Package, platformID string, roots map[string]string, probe engine.ProbeResult) (engine.PlannedPackage, error) {
	item := engine.PlannedPackage{PackageID: pkg.ID, State: probe.State, Detail: probe.Detail, Prerequisites: []string{}}
	if pkg.RootUnit != nil {
		root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
		if err != nil {
			return item, err
		}
		item.Root = root
	}
	if probe.State == engine.ProbeReady {
		item.Requirements = catalog.Requirement{Privilege: "none"}
		return item, nil
	}
	_, requirements, prerequisites, err := p.conditionalRequirements(pkg, platformID)
	item.Requirements, item.Prerequisites = requirements, prerequisites
	return item, err
}

func (p *Production) checkPrivilege(requirement string) error {
	if requirement != "none" && (p.IsRoot == nil || !p.IsRoot()) {
		if requirement == "administrator" && p.isAdministrator() {
			return nil
		}
		switch p.Elevation {
		case "never":
			return fmt.Errorf("privilege-required: elevation is disabled")
		case "allow":
		case "", "ask":
			if !p.elevationApproved {
				if p.ConfirmElevation == nil || !p.ConfirmElevation(requirement) {
					return fmt.Errorf("privilege-required: elevation was not approved; use --elevation allow for explicitly authorized unattended installation")
				}
				p.elevationApproved = true
			}
		default:
			return fmt.Errorf("invalid elevation policy: %s", p.Elevation)
		}
	}
	switch requirement {
	case "none":
		return nil
	case "administrator":
		return nil
	case "user-elevation":
		if p.IsRoot != nil && p.IsRoot() {
			return nil
		}
		sudo, err := p.LookPath("sudo")
		if err != nil {
			return fmt.Errorf("privilege-required: sudo -n is unavailable")
		}
		physical, err := filepath.EvalSymlinks(sudo)
		if err != nil {
			return fmt.Errorf("privilege-required: sudo could not be resolved")
		}
		info, err := os.Lstat(physical)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("privilege-required: sudo is not a physical executable")
		}
		result, err := p.Run(physical, []string{"-n", "true"}, nil)
		if err != nil || result.ExitCode != 0 {
			if p.AuthorizeElevation == nil {
				return fmt.Errorf("privilege-required: noninteractive sudo is unavailable")
			}
			if err := p.AuthorizeElevation(physical); err != nil {
				return fmt.Errorf("privilege-required: sudo authorization failed: %w", err)
			}
			result, err = p.Run(physical, []string{"-n", "true"}, nil)
			if err != nil || result.ExitCode != 0 {
				return fmt.Errorf("privilege-required: authorized sudo is unavailable")
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown privilege requirement: %s", requirement)
	}
}

func (p *Production) diskDestinations(pkg catalog.Package, platformID string, roots map[string]string) ([]string, error) {
	var paths []string
	for _, destination := range pkg.PlatformBindings[platformID].DiskDestinations {
		switch destination {
		case "managed-root":
			root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
			if err != nil {
				return nil, err
			}
			paths = append(paths, root)
			for _, unit := range pkg.CompanionRoots[platformID] {
				companion := pkg
				companion.RootUnit = &unit
				root, err := p.Layout.packageRoot(p.Catalog, companion, platformID, roots)
				if err != nil {
					return nil, err
				}
				paths = append(paths, root)
			}
		case "linux-apt":
			paths = append(paths, "/usr", "/var/lib/dpkg", "/var/cache/apt")
		case "linux-docker-storage":
			docker, err := p.LookPath("docker")
			if err != nil {
				return nil, fmt.Errorf("Docker storage destination unavailable")
			}
			result, err := p.Run(docker, []string{"info", "--format", "{{.DockerRootDir}}"}, nil)
			directory := strings.TrimSpace(result.Stdout)
			if err != nil || result.ExitCode != 0 || !filepath.IsAbs(directory) || strings.ContainsAny(directory, "\r\n") {
				return nil, fmt.Errorf("Docker storage destination unavailable")
			}
			paths = append(paths, directory)
		case "macos-applications":
			paths = append(paths, "/Applications")
		case "user-home":
			paths = append(paths, p.Layout.Home)
		case "user-applications":
			paths = append(paths, filepath.Join(p.Layout.Home, "Applications"))
		case "macos-user-library":
			paths = append(paths, filepath.Join(p.Layout.Home, "Library"))
		case "macos-homebrew-cask", "macos-homebrew-formula":
			brew, err := p.LookPath("brew")
			if err != nil {
				return nil, fmt.Errorf("Homebrew destination unavailable")
			}
			result, err := p.Run(brew, []string{"--prefix"}, []string{"NONINTERACTIVE=1"})
			prefix := strings.TrimSpace(result.Stdout)
			if err != nil || result.ExitCode != 0 || !filepath.IsAbs(prefix) || strings.ContainsAny(prefix, "\r\n") {
				return nil, fmt.Errorf("Homebrew destination unavailable")
			}
			paths = append(paths, prefix)
		case "windows-local-app-data":
			paths = append(paths, p.Layout.LocalAppData)
		case "windows-program-data", "windows-program-files", "windows-program-files-x86":
			directory, err := nativeDestination(destination)
			if err != nil {
				return nil, err
			}
			paths = append(paths, directory)
		default:
			return nil, fmt.Errorf("unknown disk destination: %s", destination)
		}
	}
	return paths, nil
}

func existingDestination(directory string) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", fmt.Errorf("disk destination must be absolute")
	}
	for {
		info, err := os.Stat(directory)
		if err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("disk destination is not a directory")
			}
			return filepath.EvalSymlinks(directory)
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", err
		}
		directory = parent
	}
}
