package strategy

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

// environmentVariableNames are the variables a package may publish, each true where its value
// is a path.
var environmentVariableNames = map[string]bool{
	"JAVA_HOME": true, "ANDROID_HOME": true, "ANDROID_SDK_ROOT": true, "ANDROID_NDK_HOME": true,
	"ANDROID_NDK_ROOT": true, "CARGO_HOME": true, "CARGO_INSTALL_ROOT": true, "RUSTUP_HOME": true,
	"RUSTUP_TOOLCHAIN": true, "RUSTUP_AUTO_INSTALL": false, "CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE": false, "RUSTC_WRAPPER": true,
	"PYTHONPYCACHEPREFIX": true, "UV_PYTHON": true, "UV_PYTHON_INSTALL_DIR": true,
	"NPM_CONFIG_PREFIX": true, "NPM_CONFIG_MIN_RELEASE_AGE": false, "GOCACHE": true, "GOMODCACHE": true,
}

func (p *Production) EnvironmentFailure(platformID string, cause error) (engine.Environment, error) {
	path, err := p.rootBasesPath(platformID)
	if err != nil {
		return engine.Environment{}, err
	}
	if !filepath.IsAbs(path) || strings.ContainsRune(path, '\x00') {
		return engine.Environment{}, fmt.Errorf("root override state path must be an absolute native path")
	}
	diagnostic := strings.NewReplacer("\x00", `\x00`, "\r", `\r`, "\n", `\n`).Replace(cause.Error())
	return engine.Environment{
		Variables:  map[string]string{},
		Paths:      []string{},
		WatchFiles: []string{filepath.Clean(path)},
		Error:      diagnostic,
	}, nil
}

func (p *Production) Environment(packages []catalog.Package, platformID string, roots map[string]string) (engine.Environment, error) {
	result := engine.Environment{Variables: map[string]string{}, Paths: []string{}, WatchFiles: []string{}, ManagedSccache: p.Sccache.Authority()}
	p.digests = &fileDigests{}
	defer func() { p.digests = nil }()
	pathSeen := map[string]struct{}{}
	pathGroups := map[string][2]int{}
	watchSeen := map[string]struct{}{}
	add := func(values *[]string, seen map[string]struct{}, value string) error {
		if value == "" {
			return nil
		}
		if !filepath.IsAbs(value) || strings.ContainsRune(value, '\x00') {
			return fmt.Errorf("environment path must be an absolute native path: %s", value)
		}
		value = filepath.Clean(value)
		if _, ok := seen[value]; !ok {
			seen[value] = struct{}{}
			*values = append(*values, value)
		}
		return nil
	}
	rootState, err := p.rootBasesPath(platformID)
	if err != nil {
		return engine.Environment{}, err
	}
	if err := add(&result.WatchFiles, watchSeen, rootState); err != nil {
		return engine.Environment{}, err
	}
	// Start larger hashes first. Archive size estimates work only where
	// activation hashes critical files. Keep the merge in selection order.
	type job struct {
		index int
		size  int64
	}
	queue := make([]job, len(packages))
	for i, pkg := range packages {
		queue[i].index = i
		artifact, _ := p.artifactFor(pkg, platformID)
		if artifact.Size != nil && (pkg.Strategy == catalog.StrategyDirectExecutable || len(artifact.CriticalFiles) != 0) {
			queue[i].size = *artifact.Size
		}
	}
	slices.SortStableFunc(queue, func(a, b job) int { return cmp.Compare(b.size, a.size) })
	checks := make([]packageActivation, len(packages))
	var workers sync.WaitGroup
	jobs := make(chan int)
	for range min(len(packages), 4) {
		workers.Go(func() {
			for i := range jobs {
				checks[i] = p.packageActivation(packages[i], platformID, roots)
			}
		})
	}
	for _, next := range queue {
		jobs <- next.index
	}
	close(jobs)
	workers.Wait()
	for i, check := range checks {
		if check.wrapperChecked {
			result.ManagedSccache = check.guarded
		}
		for _, path := range check.watches {
			if err := add(&result.WatchFiles, watchSeen, path); err != nil {
				return engine.Environment{}, err
			}
		}
		for _, pair := range check.variables {
			if _, ok := environmentVariableNames[pair[0]]; !ok {
				return engine.Environment{}, fmt.Errorf("unsupported package environment variable: %s", pair[0])
			}
			if current, exists := result.Variables[pair[0]]; exists && current != pair[1] {
				return engine.Environment{}, fmt.Errorf("conflicting package environment variable: %s", pair[0])
			}
			if strings.ContainsRune(pair[1], '\x00') || environmentVariableNames[pair[0]] && !filepath.IsAbs(pair[1]) {
				return engine.Environment{}, fmt.Errorf("package environment variable must contain an absolute native path: %s", pair[0])
			}
			if result.Variables[pair[0]] = pair[1]; environmentVariableNames[pair[0]] {
				result.Variables[pair[0]] = filepath.Clean(pair[1])
			}
		}
		first := len(result.Paths)
		for _, path := range check.paths {
			if err := add(&result.Paths, pathSeen, path); err != nil {
				return engine.Environment{}, err
			}
		}
		if first < len(result.Paths) {
			pathGroups[packages[i].ID] = [2]int{first, len(result.Paths)}
		}
	}
	// Flutter supplies Dart when both SDK path groups have passed admission.
	dart, hasDart := pathGroups["dart"]
	flutter, hasFlutter := pathGroups["flutter"]
	if hasDart && hasFlutter && dart[0] < flutter[0] {
		paths := result.Paths
		result.Paths = slices.Concat(paths[:dart[0]], paths[flutter[0]:flutter[1]],
			paths[dart[1]:flutter[0]], paths[dart[0]:dart[1]], paths[flutter[1]:])
	}
	return result, nil
}

type packageActivation struct {
	variables      [][2]string
	paths, watches []string
	wrapperChecked bool
	guarded        *engine.ManagedSccache
}

func (p *Production) packageActivation(pkg catalog.Package, platformID string, roots map[string]string) (out packageActivation) {
	binding, supported := pkg.PlatformBindings[platformID]
	if !supported || runtimeAdmission(pkg, platformID, "runtime") != nil {
		return out
	}
	if pkg.RootUnit == nil {
		if pkg.ID == "docker" {
			if executable := p.dockerUserCLI(platformID); executable != "" {
				out.watches = append(out.watches, executable)
				if err := validatePhysicalAncestors(executable); err == nil {
					if info, err := os.Lstat(executable); err == nil && info.Mode().IsRegular() {
						out.paths = []string{filepath.Dir(executable)}
					}
				}
			}
		} else if binding.EnvironmentActivation == catalog.ActivationMacOSGNUToolchain {
			if paths, err := p.environmentMacOSGNUPaths(binding); err == nil {
				out.paths, out.watches = paths, paths
			}
		}
		return out
	}
	root, rootErr := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if rootErr != nil {
		out.wrapperChecked = binding.EnvironmentActivation == catalog.ActivationRustcWrapper
		return out
	}
	if binding.EnvironmentActivation == catalog.ActivationRustcWrapper {
		_, err := os.Lstat(root)
		out.wrapperChecked = !os.IsNotExist(err)
	}
	receipt := p.packageReceiptPath(root, pkg.ID)
	if pkg.Strategy == catalog.StrategyDirectExecutable {
		receipt = filepath.Join(root, "receipt")
	}
	out.watches = append(out.watches, root, receipt)
	for _, unit := range pkg.CompanionRoots[platformID] {
		companion := pkg
		companion.ID = unit
		companion.RootUnit = &unit
		companionRoot, err := p.Layout.packageRoot(p.Catalog, companion, platformID, roots)
		if err != nil {
			return out
		}
		out.watches = append(out.watches, companionRoot)
		if owner, err := readOwner(companionRoot, pkg.ID, unit, platformID); err != nil || owner.Identity != desiredManagedIdentity(p, pkg, platformID) {
			return out
		}
	}
	out.watches = append(out.watches, p.environmentWatchPaths(pkg, platformID, roots, root)...)
	out.watches = append(out.watches, p.environmentIdentityWatchPaths(pkg, platformID, roots, root)...)
	if owner, err := readOwner(root, pkg.ID, *pkg.RootUnit, platformID); err != nil || owner.Identity != desiredManagedIdentity(p, pkg, platformID) {
		return out
	}
	var variables [][2]string
	var paths []string
	if pkg.ID == "python" {
		if archivePublicationIncomplete(root) || !receiptMatches(receipt, "python:"+packageVersion(pkg, platformID)+"\n") {
			return out
		}
		uv, ok := p.Catalog.Packages["uv"]
		if !ok {
			return out
		}
		uvRoot, err := p.Layout.packageRoot(p.Catalog, uv, platformID, roots)
		if err != nil || !p.passiveEnvironmentReady(uv, platformID, roots, uvRoot) {
			return out
		}
		python := p.environmentPythonExecutable(pkg, platformID, roots, root)
		if python == "" {
			return out
		}
		out.watches = append(out.watches, python)
		variables = append([][2]string{{"UV_PYTHON_INSTALL_DIR", root}, {"UV_PYTHON", python}}, p.cacheVariable("PYTHONPYCACHEPREFIX")...)
		paths = []string{filepath.Dir(python)}
	} else if !p.passiveEnvironmentReady(pkg, platformID, roots, root) {
		return out
	} else if binding.EnvironmentActivation == catalog.ActivationRustcWrapper {
		environment, err := p.Sccache.Describe(p, pkg, platformID, roots, root)
		out.watches = append(out.watches, environment.WatchFiles...)
		if err != nil {
			return out
		}
		variables = [][2]string{{"RUSTC_WRAPPER", environment.Wrapper}}
		paths, root = []string{filepath.Dir(environment.Wrapper)}, environment.Root
		out.wrapperChecked, out.guarded = true, environment.Guarded
	} else {
		var err error
		variables, paths, _, err = p.environmentFor(pkg, platformID, roots, root)
		if err != nil {
			return out
		}
	}
	for _, path := range paths {
		if (binding.EnvironmentActivation == catalog.ActivationNodeDirect && path == p.npmGlobalBin(platformID)) || (pkg.ID == "rust" && path == filepath.Join(p.Layout.State, "user-data", "cargo", "bin")) {
			if err := validatePhysicalAncestors(path); err != nil {
				return out
			}
		} else if !environmentPathReady(path, root) {
			return out
		}
	}
	out.watches = append(out.watches, paths...)
	out.paths, out.variables = paths, variables
	return out
}

func environmentPathReady(path, root string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || rejectUnsafePath(root, resolved) != nil {
		return false
	}
	info, err := os.Lstat(resolved)
	return err == nil && info.IsDir()
}

func (p *Production) passiveEnvironmentReady(pkg catalog.Package, platformID string, roots map[string]string, root string) bool {
	if pkg.Strategy == catalog.StrategyDirectExecutable {
		artifact, err := p.artifactFor(pkg, platformID)
		if err != nil {
			return false
		}
		name, err := directExecutableName(pkg, artifact, platformID)
		if err != nil {
			return false
		}
		directory, err := p.openDirectRoot(pkg, roots, root, false)
		if err != nil {
			return false
		}
		defer directory.Close()
		receipt, err := directReceipt(directory, artifact.SHA256)
		if err != nil || !receipt {
			return false
		}
		file, err := directFile(directory, name)
		if err != nil {
			return false
		}
		defer file.Close()
		digest, err := directDigest(file)
		return err == nil && digest == artifact.SHA256 && directExecutableAccess(filepath.Join(root, name)) == nil
	}
	if !p.packageReceiptReady(pkg, platformID, root) {
		return false
	}
	if !p.rootHasProbeExecutable(pkg, platformID, root) || !p.criticalFilesReady(pkg, platformID, root) {
		return false
	}
	if pkg.ID == "android" {
		ready, _ := p.androidSDKReady(pkg, platformID, roots, root)
		return ready
	}
	if pkg.Strategy == catalog.StrategyNativeManager && !p.nativeComponentsReady(pkg, platformID, roots) {
		return false
	}
	if pkg.ID == "go" || pkg.ID == "jdk" || pkg.ID == "flutter" {
		return p.managedIdentityReady(pkg, platformID, root)
	}
	return true
}

func (p *Production) environmentPythonExecutable(pkg catalog.Package, platformID string, roots map[string]string, root string) string {
	if p.RunEnvironment == nil {
		return ""
	}
	run := func(name string, args, env []string) (CommandResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return p.RunEnvironment(ctx, name, args, env)
	}
	return p.pythonExecutableUsing(pkg, platformID, roots, root, run)
}

func (p *Production) environmentMacOSGNUPaths(binding catalog.PlatformBinding) ([]string, error) {
	if p.RunEnvironment == nil {
		return nil, fmt.Errorf("bounded environment runner is unavailable")
	}
	run := func(name string, args, env []string) (CommandResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return p.RunEnvironment(ctx, name, args, env)
	}
	return p.macosGNUPathsUsing(binding, run)
}

func (p *Production) environmentWatchPaths(pkg catalog.Package, platformID string, roots map[string]string, root string) []string {
	activation := pkg.PlatformBindings[platformID].EnvironmentActivation
	switch activation {
	case catalog.ActivationManagedCommand:
		return nil
	case catalog.ActivationDirenvShellHooks:
		return []string{root}
	case catalog.ActivationNodeDirect:
		return []string{root, p.npmGlobalPrefix(), p.npmGlobalBin(platformID)}
	case catalog.ActivationUVPythonInterpreter:
		paths := []string{root}
		if uv, ok := p.Catalog.Packages["uv"]; ok {
			if uvRoot, err := p.Layout.packageRoot(p.Catalog, uv, platformID, roots); err == nil {
				paths = append(paths, uvRoot, p.packageReceiptPath(uvRoot, uv.ID))
				if artifact, err := p.artifactFor(uv, platformID); err == nil && artifact.InstalledExecutable != nil {
					paths = append(paths, filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable)))
					for _, critical := range artifact.CriticalFiles {
						paths = append(paths, filepath.Join(uvRoot, filepath.FromSlash(critical.Path)))
					}
				}
			}
		}
		return paths
	case catalog.ActivationMacOSGNUToolchain, catalog.ActivationNone, catalog.ActivationRustcWrapper:
	}
	if pkg.RootUnit == nil {
		return nil
	}
	if spec, ok := p.Catalog.RootUnits[*pkg.RootUnit]; ok {
		switch spec.Exception {
		case "android-sdk":
			return []string{filepath.Join(root, "cmdline-tools", "latest", "bin"), filepath.Join(root, "platform-tools")}
		case "rust-homes":
			return []string{filepath.Join(root, "bin")}
		}
	}
	path := root
	if artifact, err := p.artifactFor(pkg, platformID); err == nil && artifact.InstalledExecutable != nil {
		if directory := filepath.Dir(filepath.FromSlash(*artifact.InstalledExecutable)); directory != "." {
			path = filepath.Join(root, directory)
		}
	}
	return []string{path}
}

func (p *Production) environmentIdentityWatchPaths(pkg catalog.Package, platformID string, roots map[string]string, root string) []string {
	var paths []string
	if artifact, err := p.artifactFor(pkg, platformID); err == nil {
		if artifact.InstalledExecutable != nil {
			paths = append(paths, filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable)))
		}
		for _, critical := range artifact.CriticalFiles {
			paths = append(paths, filepath.Join(root, filepath.FromSlash(critical.Path)))
		}
	}
	version := packageVersion(pkg, platformID)
	for _, component := range pkg.PlatformBindings[platformID].NativeComponents {
		componentPackage := pkg
		componentPackage.RootUnit = &component.RootUnit
		componentRoot, err := p.Layout.packageRoot(p.Catalog, componentPackage, platformID, roots)
		if err != nil {
			continue
		}
		expand := strings.NewReplacer("{version}", version, "{target}", stringValue(component.ManagerTarget))
		for _, name := range component.CriticalPaths {
			paths = append(paths, filepath.Join(componentRoot, filepath.FromSlash(expand.Replace(name))))
		}
	}
	switch pkg.ID {
	case "go":
		paths = append(paths, filepath.Join(root, "VERSION"))
	case "jdk":
		paths = append(paths, filepath.Join(root, "release"))
	case "flutter":
		paths = append(paths, filepath.Join(root, "bin", "cache", "flutter.version.json"), filepath.Join(root, "bin", "cache", "dart-sdk", "version"))
	case "android":
		if components, err := p.androidComponentContract(pkg, platformID); err == nil {
			paths = append(paths,
				filepath.Join(root, "cmdline-tools", "latest", "source.properties"),
				filepath.Join(root, "platform-tools", "source.properties"),
				filepath.Join(root, "build-tools", components.buildTools, "source.properties"),
				filepath.Join(root, "platforms", "android-"+components.platformAPI, "source.properties"),
				filepath.Join(root, "ndk", components.ndk, "source.properties"),
			)
		}
	}
	return paths
}
