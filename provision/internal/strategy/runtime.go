package strategy

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

type CommandResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type Production struct {
	Catalog                  *catalog.Catalog
	Layout                   Layout
	HTTP                     *http.Client
	ReadFile                 func(string, int64) ([]byte, error)
	CurrentUser              func() (string, error)
	IsRoot                   func() bool
	IsAdministrator          func() bool
	InContainer              func() bool
	AptListsPresent          func() bool
	LookPath                 func(string) (string, error)
	Run                      func(name string, args []string, env []string) (CommandResult, error)
	RunElevated              func(name string, args []string, env []string) (CommandResult, error)
	RunInput                 func(name string, args []string, env []string, stdin io.Reader) (CommandResult, error)
	RunProbe                 func(context.Context, string, []string) (CommandResult, error)
	RunEnvironment           func(context.Context, string, []string, []string) (CommandResult, error)
	Sleep                    func(time.Duration)
	CurrentBoot              func() (bootIdentity, error)
	NativeDestination        func(string) (string, error)
	Publisher                DefaultPublisher
	Elevation                string
	ConfirmElevation         func(string) bool
	AuthorizeElevation       func(string) error
	Sccache                  SccacheActivation
	elevationApproved        bool
	rootSnapshot             map[string]string
	pendingReplacement       *managedReplacement
	stagingManaged           bool
	extractionMetadataRepair *archiveExtractionMetadataRepair
	frozenFlutterFresh       *frozenFlutterFreshInstall
	installRoots             *rootLocks
	publicationLock          func(Layout) (func() error, error)
	replacementCheckpoint    func(string, string)
	digests                  *fileDigests
	// CacheVariables are the cache families' variables the machine configuration resolves; a
	// package publishes those it names, such as Python's bytecode prefix and Cargo's home.
	CacheVariables map[string]string
}

func NewProduction(cat *catalog.Catalog, layout Layout, target PublisherTarget) *Production {
	if layout.State == "" {
		layout.State = filepath.Join(os.TempDir(), "keroack", "infra")
	}
	if layout.Packages == "" {
		layout.Packages = filepath.Join(layout.State, "packages")
	}
	if layout.Cache == "" {
		layout.Cache = filepath.Join(layout.State, "cache")
	}
	return &Production{
		Catalog:         cat,
		Layout:          layout,
		HTTP:            &http.Client{Timeout: 10 * time.Minute},
		ReadFile:        readBoundedNativeFile,
		CurrentUser:     nativeCurrentUser,
		IsRoot:          runningAsRoot,
		InContainer:     runningInContainer,
		AptListsPresent: aptListsPresent,
		LookPath:        exec.LookPath,
		Run:             defaultRun,
		RunInput:        defaultRunInput,
		RunProbe:        boundedProbe,
		RunEnvironment: func(ctx context.Context, name string, args, env []string) (CommandResult, error) {
			return runCommandInput(ctx, name, args, env, nil)
		},
		Sleep:              time.Sleep,
		CurrentBoot:        currentBootIdentity,
		NativeDestination:  nativeDestination,
		AuthorizeElevation: authorizeSudo,
		Publisher: DefaultPublisher{
			Layout: layout,
			Target: target,
		},
		Sccache: RawSccache{},
	}
}

// runningInContainer reports a container's markers: Docker's and Podman's files, and the
// variable systemd and Podman set for their containers.
func runningInContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return os.Getenv("container") != ""
}

func (p *Production) BeginInstall(request engine.Request) (func() error, error) {
	var selection engine.ResolvedSelection
	if request.FreshFrozenFlutter || p.Catalog != nil && p.Catalog.CommandRestriction == catalog.CommandsFrozenFlutterFreshOnly {
		if p.Layout.PlatformOS != "linux" {
			return nil, fmt.Errorf("frozen Flutter fresh installation requires a Linux runtime")
		}
		var err error
		selection, err = (&engine.Engine{Catalog: p.Catalog, Platform: "linux-x64"}).ResolveSelection(request)
		if err != nil {
			return nil, err
		}
	}
	release, err := acquireInstallationLock(p.Layout)
	if err != nil {
		return nil, err
	}
	p.installRoots = &rootLocks{held: map[string]bool{}}
	end := func() error {
		err := p.installRoots.release()
		p.installRoots, p.frozenFlutterFresh = nil, nil
		if p.Publisher.runnerFiles != nil {
			err = errors.Join(err, p.Publisher.runnerFiles.close())
			p.Publisher.runnerFiles = nil
		}
		return errors.Join(err, release())
	}
	if request.RequireReady {
		err = p.refusePendingReplacements()
	} else if !request.FreshFrozenFlutter {
		err = p.recoverReplacements()
	}
	if err != nil {
		return nil, errors.Join(err, end())
	}
	if p.Publisher.Target == PublisherRunnerFiles {
		p.Publisher.runnerFiles, err = openRunnerCommandFiles()
		if err != nil {
			return nil, errors.Join(err, end())
		}
	}
	if request.FreshFrozenFlutter {
		roots, err := p.ResolveRoots(selection.Packages, "linux-x64", request.Roots)
		if err == nil {
			err = p.beginFrozenFlutterFreshInstall(roots["flutter"], catalog.FrozenFlutterArchiveBytes)
		}
		if err != nil {
			return nil, errors.Join(err, end())
		}
	}
	return end, nil
}

func defaultRun(name string, args []string, env []string) (CommandResult, error) {
	return defaultRunInput(name, args, env, nil)
}

func defaultRunInput(name string, args []string, env []string, stdin io.Reader) (CommandResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	return runCommandInput(ctx, name, args, env, stdin)
}

func runCommandInput(ctx context.Context, name string, args []string, env []string, stdin io.Reader) (CommandResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdin = stdin
	var stdout, stderr probeOutput
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	err := cmd.Run()
	result := CommandResult{Stdout: stdout.buffer.String(), Stderr: stderr.buffer.String()}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return result, contextErr
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return result, nil
		}
		return result, err
	}
	return result, nil
}

func (p *Production) Probe(pkg catalog.Package, platformID string, roots map[string]string) engine.ProbeResult {
	if err := runtimeAdmission(pkg, platformID, "runtime"); err != nil {
		return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
	}
	if pkg.RootUnit != nil && !p.stagingManaged {
		for _, unit := range packageRootUnits(pkg, platformID) {
			unitPackage := pkg
			unitPackage.RootUnit = &unit
			root, err := p.Layout.packageRoot(p.Catalog, unitPackage, platformID, roots)
			if err == nil {
				err = p.validateDefaultIdentity(pkg, unit, platformID, root)
			}
			if err != nil {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
			}
		}
		root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
		if err != nil {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
		}
		if _, err := os.Lstat(root); err == nil {
			if _, err := readOwner(root, pkg.ID, *pkg.RootUnit, platformID); err != nil {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: "unsupported or unowned managed root; preserving existing bytes: " + err.Error()}
			}
		} else if !os.IsNotExist(err) {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
		}
	}
	return p.probePackage(pkg, platformID, roots)
}

func (p *Production) probePackage(pkg catalog.Package, platformID string, roots map[string]string) engine.ProbeResult {
	if err := runtimeAdmission(pkg, platformID, "runtime"); err != nil {
		return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
	}
	if isWindowsNativePackage(pkg, platformID) {
		status, _, err := p.pendingReboot(pkg, platformID, roots)
		if err != nil {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
		}
		if status == rebootWaiting {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: "reboot-required"}
		}
	}
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
	}
	if pkg.RootUnit != nil && !p.stagingManaged {
		owner, ownerErr := readOwner(root, pkg.ID, *pkg.RootUnit, platformID)
		if ownerErr == nil && owner.Identity != desiredManagedIdentity(p, pkg, platformID) {
			if err := verifyOwnedRoot(root, pkg.ID, *pkg.RootUnit, platformID); err != nil {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
			}
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeMismatch, Detail: "managed version differs from requested pin"}
		}
		if ownerErr != nil && !errors.Is(ownerErr, os.ErrNotExist) {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: ownerErr.Error()}
		}
	}
	if pkg.Strategy == "managed-runtime" && pkg.ID == "python" {
		if p.pythonReady(pkg, platformID, roots, root) {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeReady, Detail: "receipt"}
		}
		return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "absent"}
	}
	if pkg.Strategy == "direct-executable" {
		return p.probeDirectExecutable(pkg, platformID, roots, root)
	}
	if pkg.RootUnit == nil && (pkg.Strategy == "package-manager" || pkg.Strategy == "vendor-application") {
		if len(pkg.PlatformBindings[platformID].CommandProbes) > 0 {
			ready, probeErr := p.nativeCommandsReady(pkg, platformID)
			if probeErr != nil {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: probeErr.Error()}
			}
			if ready {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeReady, Detail: "native-commands"}
			}
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "native command requirements are not satisfied"}
		}
		return p.probeNativePackage(pkg, platformID)
	}
	if err := p.preflightPackageMetadata(pkg, platformID, root); err != nil {
		return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: err.Error()}
	}
	if pkg.Probe.Kind == "android-sdk" {
		if !p.packageReceiptReady(pkg, platformID, root) {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "receipt unavailable"}
		}
		ready, detail := p.androidSDKReady(pkg, platformID, roots, root)
		state := engine.ProbeAbsent
		if ready {
			state = engine.ProbeReady
		}
		return engine.ProbeResult{PackageID: pkg.ID, State: state, Detail: detail}
	}
	if p.packageReceiptReady(pkg, platformID, root) && p.rootHasProbeExecutable(pkg, platformID, root) && p.criticalFilesReady(pkg, platformID, root) {
		if pkg.Strategy == catalog.StrategyDirectArchive {
			missing, prerequisiteErr := p.missingLinuxArchivePrerequisites(pkg, platformID)
			if prerequisiteErr != nil {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeBlocked, Detail: prerequisiteErr.Error()}
			}
			if len(missing) != 0 {
				return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "Linux archive prerequisites require repair: " + strings.Join(missing, ", ")}
			}
		}
		if p.managedRuntimeReady(pkg, platformID, roots, root) {
			return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeReady, Detail: "receipt"}
		}
	}
	return engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "absent"}
}

func (p *Production) criticalFilesReady(pkg catalog.Package, platformID, root string) bool {
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return false
	}
	physicalRoot, err := physicalDirectory(root, false)
	if err != nil {
		return false
	}
	defer physicalRoot.Close()
	for _, critical := range artifact.CriticalFiles {
		file, fileErr := directFile(physicalRoot, filepath.FromSlash(critical.Path))
		if fileErr != nil {
			return false
		}
		digest, digestErr := p.digest(file)
		info, statErr := file.Stat()
		file.Close()
		if digestErr != nil || statErr != nil || digest != critical.SHA256 || (critical.Size != nil && info.Size() != *critical.Size) {
			return false
		}
	}
	return true
}

func (p *Production) probeNativePackage(pkg catalog.Package, platformID string) engine.ProbeResult {
	result := engine.ProbeResult{PackageID: pkg.ID, State: engine.ProbeAbsent, Detail: "absent"}
	if pkg.Probe.Kind == "docker-readiness" {
		if p.dockerReady(platformID) {
			result.State, result.Detail = engine.ProbeReady, "docker daemon, buildx, compose and architecture verified"
		}
		return result
	}
	if pkg.Probe.Kind == "native-prerequisites" && pkg.Probe.Executable == "native-toolchain" {
		if p.nativePrerequisitesReady(pkg, platformID) {
			result.State, result.Detail = engine.ProbeReady, "native-toolchain"
		}
		return result
	}
	binding := pkg.PlatformBindings[platformID]
	if len(binding.CommandProbes) == 0 {
		if pkg.Probe.Executable != "" && p.commandReady(pkg.Probe.Executable) {
			result.State, result.Detail = engine.ProbeReady, "command"
		}
		return result
	}
	for _, probe := range binding.CommandProbes {
		resolved, err := p.LookPath(probe.Executable)
		if err != nil || resolved == "" {
			return result
		}
		args := []string{"--version"}
		if probe.Invocation != "version-flag" {
			result.State, result.Detail = engine.ProbeBlocked, "unsupported command probe invocation"
			return result
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		probeResult, runErr := p.RunProbe(ctx, resolved, args)
		cancel()
		if runErr != nil || probeResult.ExitCode != 0 || strings.TrimSpace(probeResult.Stdout+probeResult.Stderr) == "" {
			return result
		}
	}
	result.State, result.Detail = engine.ProbeReady, "catalog command probes passed"
	return result
}

func (p *Production) dockerReady(platformID string) bool {
	docker, err := p.dockerExecutable(platformID)
	if err != nil || docker == "" {
		return false
	}
	checks := [][]string{
		{"version", "--format", "{{.Server.Version}}"},
		{"buildx", "version"},
		{"compose", "version"},
		{"info", "--format", "{{.OSType}}/{{.Architecture}}"},
	}
	for index, args := range checks {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		result, runErr := p.RunProbe(ctx, docker, args)
		cancel()
		if runErr != nil || result.ExitCode != 0 || strings.TrimSpace(result.Stdout) == "" {
			return false
		}
		if index == len(checks)-1 && !dockerLinuxServer(strings.TrimSpace(result.Stdout)) {
			return false
		}
	}
	return true
}

func dockerLinuxServer(value string) bool {
	return value == "linux/amd64" || value == "linux/x86_64" || value == "linux/arm64" || value == "linux/aarch64"
}

func (p *Production) rootHasProbeExecutable(pkg catalog.Package, platformID, root string) bool {
	if artifact, err := p.artifactFor(pkg, platformID); err == nil && artifact.InstalledExecutable != nil && *artifact.InstalledExecutable != "" {
		return presentExecutable(filepath.Join(root, filepath.FromSlash(*artifact.InstalledExecutable)), root)
	}
	if pkg.Probe.Executable == "" {
		return false
	}
	name := pkg.Probe.Executable
	baseCandidate := filepath.Join(root, filepath.FromSlash(name))
	candidates := []string{baseCandidate}
	if runtime.GOOS == "windows" || strings.HasPrefix(platformID, "windows-") {
		candidates = append(candidates, baseCandidate+".exe", baseCandidate+".bat")
	}
	if !strings.ContainsAny(name, `/\`) {
		candidates = append(candidates, filepath.Join(root, "bin", name))
		if runtime.GOOS == "windows" || strings.HasPrefix(platformID, "windows-") {
			candidates = append(candidates, filepath.Join(root, "bin", name+".exe"), filepath.Join(root, "bin", name+".bat"))
		}
	}
	for _, candidate := range candidates {
		if presentExecutable(candidate, root) {
			return true
		}
	}
	return false
}

func presentExecutable(path, root string) bool {
	return presentManagedFile(path, root, true)
}

func presentManagedFile(path, root string, executable bool) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(relative) {
		return false
	}
	authority, err := physicalDirectory(root, false)
	if err != nil {
		return false
	}
	defer authority.Close()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || rejectUnsafePath(root, resolved) != nil {
		return false
	}
	relative, err = filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(relative) {
		return false
	}
	file, err := directFile(authority, relative)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err := file.Stat()
	current, currentErr := os.Stat(resolved)
	return err == nil && currentErr == nil && os.SameFile(opened, current) && (!executable || directExecutableAccess(resolved) == nil)
}

func (p *Production) commandReady(name string) bool {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") && !strings.ContainsAny(name, `/\`) {
		if path, err := p.LookPath(name + ".exe"); err == nil && path != "" {
			return true
		}
	}
	path, err := p.LookPath(name)
	return err == nil && path != ""
}

var managedInstallers = map[catalog.StrategyID]func(*Production, catalog.Package, string, map[string]string) error{
	catalog.StrategyDirectExecutable: (*Production).installDirectExecutable,
	catalog.StrategyDirectArchive:    (*Production).installDirectArchive,
	catalog.StrategyManagedRuntime:   (*Production).installPython,
	catalog.StrategyNativeManager:    (*Production).installNativeManager,
	catalog.StrategyComponentSet:     (*Production).installComponentSet,
}

func (p *Production) Install(pkg catalog.Package, platformID string, requestedVersion *string, roots map[string]string) engine.InstallResult {
	if err := runtimeAdmission(pkg, platformID, "runtime"); err != nil {
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
	}
	if pkg.RootUnit != nil && !p.stagingManaged {
		return p.installManagedReplacement(pkg, platformID, requestedVersion, roots)
	}
	return p.installPackage(pkg, platformID, requestedVersion, roots)
}

func (p *Production) installPackage(pkg catalog.Package, platformID string, requestedVersion *string, roots map[string]string) engine.InstallResult {
	if err := runtimeAdmission(pkg, platformID, "runtime"); err != nil {
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
	}
	if isWindowsNativePackage(pkg, platformID) {
		status, digest, err := p.pendingReboot(pkg, platformID, roots)
		if err != nil {
			return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
		}
		if status == rebootWaiting {
			return engine.InstallResult{PackageID: pkg.ID, Blocked: true, RebootRequired: true, Detail: "reboot-required"}
		}
		if status == rebootSatisfied {
			if err := p.removePendingReboot(pkg, digest); err != nil {
				return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: "pending reboot state removal failed: " + err.Error()}
			}
		}
	}
	switch pkg.Strategy {
	case catalog.StrategyDirectArchive, catalog.StrategyComponentSet, catalog.StrategyNativeManager:
		root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
		if err != nil {
			return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
		}
		if err := p.preflightPackageMetadata(pkg, platformID, root); err != nil {
			return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
		}
		return p.installManaged(pkg, platformID, roots)
	case catalog.StrategyDirectExecutable, catalog.StrategyManagedRuntime:
		return p.installManaged(pkg, platformID, roots)
	case catalog.StrategyPackageManager, catalog.StrategyVendorApplication:
		pendingDigest := ""
		if isWindowsNativePackage(pkg, platformID) {
			var err error
			pendingDigest, err = p.writePendingReboot(pkg, platformID, roots)
			if err != nil {
				return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: "pending state reservation failed: " + err.Error()}
			}
		}
		result := engine.InstallResult{}
		installerCompleted := true
		if pendingDigest != "" {
			windowsResult := p.installWindowsNativePackage(pkg, platformID, requestedVersion)
			result = windowsResult.result
			installerCompleted = windowsResult.completed
		} else {
			result = p.installNativePackage(pkg, platformID, requestedVersion)
		}
		if pendingDigest != "" && installerCompleted && !result.RebootRequired {
			if err := p.removePendingReboot(pkg, pendingDigest); err != nil {
				result.Blocked = true
				result.Detail += "; pending state removal failed: " + err.Error()
			}
		}
		return result
	default:
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: "unknown strategy " + string(pkg.Strategy)}
	}
}

func (p *Production) installManaged(pkg catalog.Package, platformID string, roots map[string]string) engine.InstallResult {
	if err := managedInstallers[pkg.Strategy](p, pkg, platformID, roots); err != nil {
		return engine.InstallResult{PackageID: pkg.ID, Blocked: true, Detail: err.Error()}
	}
	return engine.InstallResult{PackageID: pkg.ID, Installed: true, Detail: "installed"}
}

func (p *Production) PublishEnv(pkg catalog.Package, platformID string, roots map[string]string) (result error) {
	if err := runtimeAdmission(pkg, platformID, "publication"); err != nil {
		return err
	}
	if isWindowsNativePackage(pkg, platformID) {
		status, digest, err := p.pendingReboot(pkg, platformID, roots)
		if err != nil {
			return err
		}
		if status == rebootWaiting {
			return fmt.Errorf("reboot-required")
		}
		if status == rebootSatisfied {
			if err := p.removePendingReboot(pkg, digest); err != nil {
				return fmt.Errorf("pending reboot state removal failed: %w", err)
			}
		}
	}
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		if pkg.RootUnit == nil {
			if pkg.ID == "docker" {
				if executable := p.dockerUserCLI(platformID); executable != "" {
					if info, statErr := os.Lstat(executable); statErr == nil && info.Mode().IsRegular() {
						return p.Publisher.Publish(PublicationRequest{Owner: pkg.ID, PathEntries: []string{filepath.Dir(executable)}})
					}
				}
			}
			return nil
		}
		return err
	}
	if pkg.PlatformBindings[platformID].EnvironmentActivation == catalog.ActivationRustcWrapper {
		if err := p.Sccache.Prepare(p, pkg, platformID, roots, root); err != nil {
			return err
		}
	}
	variables, paths, hook, err := p.environmentFor(pkg, platformID, roots, root)
	if err != nil {
		return err
	}
	activation := pkg.PlatformBindings[platformID].EnvironmentActivation
	identity, err := p.publicationIdentity(pkg, platformID, roots)
	if err != nil {
		return err
	}
	request := PublicationRequest{Owner: pkg.ID, Identity: identity, Variables: variables, PathEntries: paths, Hook: hook}
	if activation == catalog.ActivationNodeDirect {
		if err := requirePhysicalDirectory(p.npmGlobalBin(platformID), true); err != nil {
			return err
		}
	}
	if pkg.ID == "rust" {
		if err := requirePhysicalDirectory(filepath.Join(p.Layout.State, "user-data", "cargo", "bin"), true); err != nil {
			return err
		}
	}
	lock := acquirePublicationLock
	if p.publicationLock != nil {
		lock = p.publicationLock
	}
	unlock, err := lock(p.Layout)
	if err != nil {
		return err
	}
	defer func() {
		unlockErr := unlock()
		if p.pendingReplacement.runnerPublicationCommitted() {
			unlockErr = runnerPostPublicationError("publication lock release failed", unlockErr)
		}
		result = errors.Join(result, unlockErr)
	}()
	rootMutations, savedRoots, err := p.prepareRootBases(pkg, platformID, roots)
	if err != nil {
		return err
	}
	publisher := p.Publisher
	if p.pendingReplacement != nil {
		publisher.beforeMutations = func(files []fileMutation, registry []registryMutation) error {
			return p.prepareReplacementPublication(request, rootMutations, files, registry)
		}
		publisher.setRunnerPhase = p.setReplacementPublicationPhase
	}
	if err := publisher.publishLocked(request, rootMutations); err != nil {
		return err
	}
	if err := p.commitReplacementPublication(); err != nil {
		if p.pendingReplacement.Phase == appendingRunnerFiles {
			return fmt.Errorf("commit package publication after all requested runner appends completed; preserving pending transaction: %w", err)
		}
		return err
	}
	if savedRoots != nil {
		p.acceptRootSnapshot(pkg, platformID, savedRoots)
	}
	return nil
}

func direnvPosixHook(root, shell string) string {
	return "eval \"$(" + shellQuote(filepath.Join(root, "direnv")) + " hook " + shell + ")\""
}

// direnvGitBashHook repairs PATH after every export. The native Windows direnv
// hands Bash a ';'-separated Windows PATH, which Bash splits on ':' and cannot
// search; cygpath is addressed absolutely because PATH is unusable until the
// conversion runs. No MSYS conversion-exclusion variable suppresses this.
func direnvGitBashHook(root string) string {
	direnv := shellQuote(filepath.ToSlash(filepath.Join(root, "direnv.exe")))
	return strings.Join([]string{
		"# direnv returns a Windows PATH here; convert it back after each export.",
		"_keroack_direnv_path() {",
		"  local status=$? converted",
		"  case \"$PATH\" in",
		"    *';'*)",
		"      converted=\"$(/usr/bin/cygpath -p -u \"$PATH\")\" && PATH=\"$converted\"",
		"      ;;",
		"  esac",
		"  return \"$status\"",
		"}",
		"eval \"$(" + direnv + " hook bash)\"",
		"PROMPT_COMMAND=\"${PROMPT_COMMAND:+$PROMPT_COMMAND;}_keroack_direnv_path\"",
	}, "\n")
}

// direnvPowerShellHook chains onto the prompt rather than using `direnv hook
// pwsh`, which refuses to load below PowerShell 7.2 and whose
// LocationChangedAction never fires in a session that starts inside a project.
// Removals are applied before assignments because direnv evaluates .envrc
// through Git Bash, which upper-cases Windows variable names: the diff both
// removes 'Path' and adds 'PATH', this environment is case-insensitive, and Go
// emits the pair in random order, so the removal otherwise deletes the value
// just assigned about half the time.
func direnvPowerShellHook(root string) string {
	direnv := powerShellQuote(filepath.ToSlash(filepath.Join(root, "direnv.exe")))
	return strings.Join([]string{
		"if (-not $env:HOME) { $env:HOME = $env:USERPROFILE }",
		"if (-not $global:__keroackDirenvPrompt) {",
		"    $global:__keroackDirenvPrompt = $function:prompt",
		"    $global:__keroackDirenvRemoval = [regex]\"Remove-Item -LiteralPath 'env:/([^']*)';?\"",
		"    function global:prompt {",
		"        $export = & " + direnv + " export pwsh",
		"        if ($export) {",
		"            $joined = $export -join \"`n\"",
		"            foreach ($entry in $global:__keroackDirenvRemoval.Matches($joined)) {",
		"                [Environment]::SetEnvironmentVariable($entry.Groups[1].Value, $null)",
		"            }",
		"            Invoke-Expression $global:__keroackDirenvRemoval.Replace($joined, '')",
		"        }",
		"        & $global:__keroackDirenvPrompt",
		"    }",
		"}",
	}, "\n")
}

func (p *Production) environmentFor(pkg catalog.Package, platformID string, roots map[string]string, root string) ([][2]string, []string, Hook, error) {
	binding := pkg.PlatformBindings[platformID]
	activation := binding.EnvironmentActivation
	if !catalog.ValidActivation(activation) {
		return nil, nil, Hook{}, fmt.Errorf("unsupported environment activation %s", activation)
	}
	switch activation {
	case catalog.ActivationManagedCommand:
		return nil, nil, Hook{}, activationRuntimeError(activation)
	case "macos-gnu-toolchain":
		paths, err := p.macosGNUPaths(binding)
		return nil, paths, Hook{}, err
	case "direnv-shell-hooks":
		if strings.HasPrefix(platformID, "windows-") {
			return nil, []string{root}, Hook{Bash: direnvGitBashHook(root), PowerShell: direnvPowerShellHook(root)}, nil
		}
		return nil, []string{root}, Hook{Bash: direnvPosixHook(root, "bash"), Zsh: direnvPosixHook(root, "zsh")}, nil
	case "node-direct":
		paths := []string{filepath.Join(root, "bin"), p.npmGlobalBin(platformID)}
		if strings.HasPrefix(platformID, "windows-") {
			paths[0] = root
		}
		// npm resolves no package version published in the last seven days (its days).
		return [][2]string{{"NPM_CONFIG_PREFIX", p.npmGlobalPrefix()}, {"NPM_CONFIG_MIN_RELEASE_AGE", "7"}}, paths, Hook{}, nil
	case "rustc-wrapper":
		artifact, err := p.Sccache.Describe(p, pkg, platformID, roots, root)
		if err != nil {
			return nil, nil, Hook{}, err
		}
		return [][2]string{{"RUSTC_WRAPPER", artifact.Wrapper}}, []string{filepath.Dir(artifact.Wrapper)}, Hook{}, nil
	case "uv-python-interpreter", "uv-verified-python-interpreter":
		vars := append([][2]string{{"UV_PYTHON_INSTALL_DIR", root}}, p.cacheVariable("PYTHONPYCACHEPREFIX")...)
		if python := p.pythonExecutable(pkg, platformID, roots, root); python != "" {
			vars = append(vars, [2]string{"UV_PYTHON", python})
			return vars, []string{filepath.Dir(python)}, Hook{}, nil
		}
		return vars, nil, Hook{}, nil
	case "none":
	}
	if pkg.RootUnit != nil {
		if spec, ok := p.Catalog.RootUnits[*pkg.RootUnit]; ok {
			switch spec.Exception {
			case "android-sdk":
				version := packageVersion(pkg, platformID)
				ndk := filepath.Join(root, "ndk", version)
				return [][2]string{
					{"ANDROID_HOME", root},
					{"ANDROID_SDK_ROOT", root},
					{"ANDROID_NDK_HOME", ndk},
					{"ANDROID_NDK_ROOT", ndk},
				}, []string{filepath.Join(root, "cmdline-tools", "latest", "bin"), filepath.Join(root, "platform-tools")}, Hook{}, nil
			case "rust-homes":
				rustup := roots["rustup"]
				if rustup == "" {
					rustupPkg := catalog.Package{ID: "rustup", RootUnit: ptr("rustup"), Pin: pkg.Pin, Pins: pkg.Pins}
					if companion, err := p.Layout.packageRoot(p.Catalog, rustupPkg, platformID, roots); err == nil {
						rustup = companion
					}
				}
				if rustup == "" {
					return nil, nil, Hook{}, fmt.Errorf("Rust activation requires the rustup companion root")
				}
				userCargo := filepath.Join(p.Layout.State, "user-data", "cargo")
				toolchain, err := p.rustToolchainRoot(pkg, platformID, roots)
				if err != nil {
					return nil, nil, Hook{}, err
				}
				// Cargo resolves no crate version published in the last seven days unless Cargo.lock
				// holds it: the environment outranks every configuration file.
				return append(p.cacheVariable("CARGO_HOME"), [][2]string{{"CARGO_INSTALL_ROOT", userCargo}, {"RUSTUP_HOME", rustup}, {"RUSTUP_TOOLCHAIN", toolchain}, {"RUSTUP_AUTO_INSTALL", "0"}, {"CARGO_REGISTRY_GLOBAL_MIN_PUBLISH_AGE", "7 days"}}...), []string{filepath.Join(root, "bin"), filepath.Join(userCargo, "bin")}, Hook{}, nil
			case "uv-python":
				vars := [][2]string{{"UV_PYTHON_INSTALL_DIR", root}}
				if python := p.pythonExecutable(pkg, platformID, roots, root); python != "" {
					return vars, []string{filepath.Dir(python)}, Hook{}, nil
				}
				return vars, nil, Hook{}, nil
			}
		}
	}
	if pkg.RootUnit == nil {
		return nil, nil, Hook{}, nil
	}
	path := root
	if artifact, err := p.artifactFor(pkg, platformID); err == nil && artifact.InstalledExecutable != nil {
		rel := filepath.FromSlash(*artifact.InstalledExecutable)
		if dir := filepath.Dir(rel); dir != "." {
			path = filepath.Join(root, dir)
		}
	}
	var variables [][2]string
	switch {
	case pkg.Probe.Kind == "jdk":
		variables = [][2]string{{"JAVA_HOME", root}}
	case pkg.ID == "go":
		// Go names the go-build and go-mod families' folders as direnv and the units do, so a
		// shell outside a project's environment builds and downloads there too.
		variables = append(p.cacheVariable("GOCACHE"), p.cacheVariable("GOMODCACHE")...)
	}
	return variables, []string{path}, Hook{}, nil
}

func (p *Production) installDirectExecutable(pkg catalog.Package, platformID string, roots map[string]string) error {
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return err
	}
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return err
	}
	return p.installVerifiedExecutable(pkg, artifact, platformID, roots, root)
}

func (p *Production) installDirectArchive(pkg catalog.Package, platformID string, roots map[string]string) error {
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return err
	}
	if artifact.Archive == nil || artifact.ArchiveRootName == nil || artifact.ArchiveRootMode == nil {
		return fmt.Errorf("the selected archive has no extraction layout")
	}
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return err
	}
	if p.packageReceiptReady(pkg, platformID, root) && p.rootHasProbeExecutable(pkg, platformID, root) && p.criticalFilesReady(pkg, platformID, root) {
		missing, prerequisiteErr := p.missingLinuxArchivePrerequisites(pkg, platformID)
		if prerequisiteErr != nil {
			return prerequisiteErr
		}
		if len(missing) == 0 && p.managedRuntimeReady(pkg, platformID, roots, root) {
			return nil
		}
		if len(missing) > 0 {
			ready, err := p.repairArchivePrerequisites(pkg, platformID, roots, root)
			if err != nil || ready {
				return err
			}
		}
	}
	var archive *os.File
	var cleanup func()
	if p.extractionMetadataRepair != nil {
		archive, cleanup = p.extractionMetadataRepair.archive, func() {}
	} else {
		archive, cleanup, err = p.downloadArtifact(artifact)
	}
	if err != nil {
		return err
	}
	defer cleanup()
	owned := p.packageReceiptOwned(pkg, platformID, root)
	publication, err := p.beginPackagePublication(pkg, platformID, root)
	if err != nil {
		return err
	}
	defer publication.close()
	if p.extractionMetadataRepair == nil {
		if err := p.installLinuxArchivePrerequisites(pkg, platformID); err != nil {
			return err
		}
	}
	commit := func(destination *os.Root) error {
		if p.extractionMetadataRepair != nil {
			if err := p.extractionMetadataRepair.validate(pkg, platformID, destination); err != nil {
				return err
			}
		}
		if artifact.InstalledExecutable != nil && *artifact.InstalledExecutable != "" {
			executable, err := directFile(destination, filepath.FromSlash(*artifact.InstalledExecutable))
			if err != nil {
				return fmt.Errorf("installed executable missing: %w", err)
			}
			executable.Close()
			if !p.rootHasProbeExecutable(pkg, platformID, root) {
				return fmt.Errorf("installed executable has no executable access")
			}
		}
		return publication.writeReceipt()
	}
	if err := publication.extract(archive, artifact, root, true, owned, commit); err != nil {
		return err
	}
	return publication.complete()
}

func (p *Production) repairArchivePrerequisites(pkg catalog.Package, platformID string, roots map[string]string, root string) (bool, error) {
	physicalRoot, err := physicalDirectory(root, false)
	if err != nil {
		return false, err
	}
	defer physicalRoot.Close()
	identity, err := physicalRoot.Stat(".")
	if err != nil {
		return false, err
	}
	release, err := acquireArchiveLock(physicalRoot, root)
	if err != nil {
		return false, err
	}
	defer release()
	if err := directoryPathMatches(root, identity); err != nil {
		return false, err
	}
	if !p.packageReceiptReady(pkg, platformID, root) || !p.rootHasProbeExecutable(pkg, platformID, root) || !p.criticalFilesReady(pkg, platformID, root) {
		return false, fmt.Errorf("archive identity changed before prerequisite repair")
	}
	if err := p.installLinuxArchivePrerequisites(pkg, platformID); err != nil {
		return false, err
	}
	ready := p.managedRuntimeReady(pkg, platformID, roots, root)
	return ready, directoryPathMatches(root, identity)
}

func (p *Production) installPython(pkg catalog.Package, platformID string, roots map[string]string) (resultErr error) {
	version := packageVersion(pkg, platformID)
	if version == "" {
		return fmt.Errorf("managed Python requires an exact catalog pin")
	}
	uvPkg, ok := p.Catalog.Packages["uv"]
	if !ok {
		return fmt.Errorf("managed Python requires the uv package")
	}
	uvRoot, err := p.Layout.packageRoot(p.Catalog, uvPkg, platformID, roots)
	if err != nil {
		return err
	}
	uvBin := filepath.Join(uvRoot, "uv")
	if strings.HasPrefix(platformID, "windows-") || runtime.GOOS == "windows" {
		if physicalFile(uvBin + ".exe") {
			uvBin += ".exe"
		}
	}
	if artifact, err := p.artifactFor(uvPkg, platformID); err == nil && artifact.InstalledExecutable != nil {
		candidate := filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable))
		if physicalFile(candidate) {
			uvBin = candidate
		}
	}
	if !physicalFile(uvBin) {
		return fmt.Errorf("uv is not installed at %s", uvBin)
	}
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return err
	}
	release, err := acquireManagerLocks(root)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, release()) }()
	// The interpreter archive stays in the download cache beside the verified archives, so a
	// fresh root, such as a CI container's, installs it without fetching it again.
	env := []string{"UV_PYTHON_INSTALL_DIR=" + root, "UV_PYTHON_CACHE_DIR=" + filepath.Join(p.Layout.Cache, "uv-python")}
	result, err := p.Run(uvBin, []string{"python", "install", "--no-config", "--no-cache", "--install-dir", root, "--no-bin", "--no-registry", version}, env)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("uv python install exited %d: %s", result.ExitCode, result.Stderr)
	}
	python := p.pythonExecutable(pkg, platformID, roots, root)
	if python == "" {
		return fmt.Errorf("uv python install did not place a managed interpreter")
	}
	if p.stagingManaged {
		if err := normalizePythonStage(root, python, version); err != nil {
			return err
		}
	}
	return writeReceipt(p.packageReceiptPath(root, pkg.ID), "python:"+version+"\n")
}

func (p *Production) pythonReady(pkg catalog.Package, platformID string, roots map[string]string, root string) bool {
	version := packageVersion(pkg, platformID)
	if !receiptMatches(p.packageReceiptPath(root, pkg.ID), "python:"+version+"\n") {
		return false
	}
	python := p.pythonExecutable(pkg, platformID, roots, root)
	if python == "" {
		return false
	}
	// A root staged before its stage dropped uv's minor-version link holds it dangling: installing
	// it again repairs it.
	if installation, alias, ok := pythonMinorAlias(root, python, version); ok {
		if _, err := os.Lstat(filepath.Join(root, alias)); err == nil {
			aliased, aliasErr := os.Stat(filepath.Join(root, alias))
			installed, installErr := os.Stat(filepath.Join(root, installation))
			if aliasErr != nil || installErr != nil || !os.SameFile(aliased, installed) {
				return false
			}
		}
	}
	return true
}

// pythonMinorAlias names, relative to root, the installation that holds python and uv's
// minor-version alias beside it, such as cpython-3.14.9-linux-x86_64-gnu and
// cpython-3.14-linux-x86_64-gnu.
func pythonMinorAlias(root, python, version string) (installation, alias string, ok bool) {
	relative, err := filepath.Rel(root, python)
	if err != nil {
		return "", "", false
	}
	installation, _, inside := strings.Cut(filepath.ToSlash(relative), "/")
	parts := strings.Split(version, ".")
	suffix, named := strings.CutPrefix(installation, "cpython-"+version+"-")
	if !inside || !named || suffix == "" || len(parts) != 3 {
		return "", "", false
	}
	return installation, "cpython-" + parts[0] + "." + parts[1] + "-" + suffix, true
}

func (p *Production) pythonExecutable(pkg catalog.Package, platformID string, roots map[string]string, root string) string {
	return p.pythonExecutableUsing(pkg, platformID, roots, root, p.Run)
}

func (p *Production) pythonExecutableUsing(pkg catalog.Package, platformID string, roots map[string]string, root string, run func(string, []string, []string) (CommandResult, error)) string {
	uvPkg, ok := p.Catalog.Packages["uv"]
	if !ok {
		return ""
	}
	uvRoot, err := p.Layout.packageRoot(p.Catalog, uvPkg, platformID, roots)
	if err != nil {
		return ""
	}
	uvBin := filepath.Join(uvRoot, "uv")
	if physicalFile(uvBin + ".exe") {
		uvBin += ".exe"
	}
	if artifact, err := p.artifactFor(uvPkg, platformID); err == nil && artifact.InstalledExecutable != nil {
		candidate := filepath.Join(uvRoot, filepath.FromSlash(*artifact.InstalledExecutable))
		if physicalFile(candidate) {
			uvBin = candidate
		}
	}
	if !physicalFile(uvBin) {
		return ""
	}
	version := packageVersion(pkg, platformID)
	if path := managedPythonInRoot(root, version); path != "" {
		return path
	}
	result, err := run(uvBin, []string{"python", "list", version, "--only-installed", "--managed-python", "--no-python-downloads", "--no-cache", "--output-format", "json", "--no-config"}, []string{"UV_PYTHON_INSTALL_DIR=" + root})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	if path := managedPythonPath(result.Stdout, root, version); path != "" {
		return path
	}
	return ""
}

// managedPythonInRoot is the managed interpreter of version beneath root, by uv's own layout
// (cpython-<version>-<platform>/bin/python<major>.<minor>, python.exe on Windows), found
// without asking uv: uv probes every interpreter on PATH to answer, which made each
// environment load take a second. It is empty unless exactly one interpreter answers, and uv
// is asked then.
func managedPythonInRoot(root, version string) string {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	directories, err := filepath.Glob(filepath.Join(root, "cpython-"+version+"-*"))
	if err != nil {
		return ""
	}
	found := ""
	for _, directory := range directories {
		for _, candidate := range []string{
			filepath.Join(directory, "bin", "python"+parts[0]+"."+parts[1]),
			filepath.Join(directory, "python.exe"),
		} {
			if !presentExecutable(candidate, root) {
				continue
			}
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil || (found != "" && found != resolved) {
				return ""
			}
			found = resolved
		}
	}
	return found
}

func managedPythonPath(document, root, version string) string {
	var entries []struct {
		Version        string `json:"version"`
		Implementation string `json:"implementation"`
		Path           string `json:"path"`
	}
	if err := json.Unmarshal([]byte(document), &entries); err != nil {
		return ""
	}
	var selected string
	var selectedIdentity os.FileInfo
	for _, entry := range entries {
		if entry.Version != version || entry.Implementation != "cpython" || entry.Path == "" {
			continue
		}
		path := entry.Path
		if !filepath.IsAbs(path) {
			var err error
			path, err = filepath.Abs(path)
			if err != nil {
				continue
			}
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || !filepath.IsLocal(rel) || !presentExecutable(path, root) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !presentExecutable(resolved, root) {
			continue
		}
		identity, err := os.Stat(resolved)
		if err != nil {
			continue
		}
		if selectedIdentity != nil && !os.SameFile(selectedIdentity, identity) {
			return ""
		}
		if selected == "" {
			selected, selectedIdentity = resolved, identity
		}
	}
	return selected
}

func (p *Production) installNativeManager(pkg catalog.Package, platformID string, roots map[string]string) error {
	if pkg.ID == "rust" {
		return p.installRustup(pkg, platformID, roots)
	}
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return err
	}
	if artifact.Kind == "executable" || artifact.Archive == nil {
		return p.installDirectExecutable(pkg, platformID, roots)
	}
	return p.installDirectArchive(pkg, platformID, roots)
}

const rustMirrorName = ".keroack-rust-dist"

func rustMirrorFileURL(path string, windows bool) string {
	location := url.URL{Scheme: "file", Path: path}
	if windows {
		path = strings.ReplaceAll(path, `\`, "/")
		if unc, ok := strings.CutPrefix(path, "//"); ok {
			host, path, _ := strings.Cut(unc, "/")
			location.Host, location.Path = host, "/"+path
		} else {
			location.Path = "/" + path
		}
	}
	return location.String()
}

func (p *Production) installRustup(pkg catalog.Package, platformID string, roots map[string]string) (resultErr error) {
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return err
	}
	cargoRoot, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return err
	}
	rustupPkg := catalog.Package{ID: "rustup", RootUnit: ptr("rustup"), Pin: pkg.Pin, Pins: pkg.Pins}
	rustupRoot, err := p.Layout.packageRoot(p.Catalog, rustupPkg, platformID, roots)
	if err != nil {
		return err
	}
	// Record freshness before acquiring the locks, which may create lock files in the homes.
	freshErr := errors.Join(requireFreshRustHome(cargoRoot, p.pendingReplacement), requireFreshRustHome(rustupRoot, p.pendingReplacement))
	release, err := acquireManagerLocks(cargoRoot, rustupRoot)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, release()) }()
	if freshErr != nil {
		return freshErr
	}
	if err := requirePhysicalDirectory(p.Layout.Cache, true); err != nil {
		return err
	}
	bootstrap := pkg.PlatformBindings[platformID].NativeBootstrap
	if bootstrap == nil {
		return fmt.Errorf("rust on %s declares no rustup bootstrap", platformID)
	}
	initPath := filepath.Join(p.Layout.Cache, cmp.Or(bootstrap.Executable, cacheFileName(artifact.ID)))
	if err := downloadVerified(p.HTTP, artifact.URL, artifact.SHA256, initPath, artifactDownloadLimit(artifact)); err != nil {
		return err
	}
	_ = os.Chmod(initPath, 0o755)
	version := packageVersion(pkg, platformID)
	digest, target := "", ""
	for _, expected := range pkg.Probe.Expected {
		if expected.Name == "channel-manifest-sha256" {
			digest = expected.Value
		}
	}
	for _, component := range pkg.PlatformBindings[platformID].NativeComponents {
		if component.ID == "rust-toolchain" {
			target = stringValue(component.ManagerTarget)
		}
	}
	mirror := filepath.Join(rustupRoot, rustMirrorName)
	if err := os.Mkdir(mirror, 0o700); err != nil {
		return err
	}
	defer func() {
		if mirror != "" {
			resultErr = errors.Join(resultErr, os.RemoveAll(mirror))
		}
	}()
	published := filepath.Join(mirror, "dist", "channel-rust-"+version+".toml")
	if err := p.populateRustMirror(mirror, published, digest, target, *bootstrap); err != nil {
		return err
	}
	origin := rustMirrorFileURL(mirror, runtime.GOOS == "windows")
	env := []string{"CARGO_HOME=" + cargoRoot, "RUSTUP_HOME=" + rustupRoot,
		"RUSTUP_DIST_SERVER=" + origin, "RUSTUP_DIST_ROOT=" + origin + "/dist", "RUSTUP_UPDATE_ROOT=" + origin + "/rustup"}
	args := []string{"-y", "--no-modify-path", "--default-toolchain", version, "--profile", bootstrap.Profile}
	if len(bootstrap.Components) > 0 {
		args = append(args, "--component", strings.Join(bootstrap.Components, ","))
	}
	result, err := p.Run(initPath, args, env)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("rustup-init exited %d: %s", result.ExitCode, result.Stderr)
	}
	if err := os.RemoveAll(mirror); err != nil {
		return err
	}
	mirror = ""
	return writeReceipt(p.packageReceiptPath(cargoRoot, pkg.ID), p.packageReceiptContents(pkg, platformID))
}

func (p *Production) installComponentSet(pkg catalog.Package, platformID string, roots map[string]string) error {
	root, err := p.Layout.packageRoot(p.Catalog, pkg, platformID, roots)
	if err != nil {
		return err
	}
	owned := p.packageReceiptOwned(pkg, platformID, root)
	publication, err := p.beginPackagePublication(pkg, platformID, root)
	if err != nil {
		return err
	}
	defer publication.close()
	publication.adoptAdditional = pkg.Probe.Kind == "android-sdk" && publication.resuming
	if publication.adoptAdditional {
		owned = false
	}
	var installed bool
	for _, id := range pkg.Artifacts {
		artifact, ok := p.Catalog.Artifacts[id]
		if !ok || artifact.Platform != platformID {
			continue
		}
		if artifact.Archive == nil || artifact.ArchiveRootName == nil || artifact.ArchiveRootMode == nil {
			return fmt.Errorf("component artifact %s has no extraction layout", id)
		}
		archive, cleanup, err := p.downloadArtifact(artifact)
		if err != nil {
			return err
		}
		dest := root
		flatten := false
		if pkg.ID == "android" && *artifact.ArchiveRootName == "cmdline-tools" {
			dest = filepath.Join(root, "cmdline-tools", "latest")
			flatten = true
		}
		err = publication.extract(archive, artifact, dest, flatten, owned, nil)
		cleanup()
		if err != nil {
			return err
		}
		installed = true
	}
	if !installed {
		return fmt.Errorf("no artifact for %s on %s", pkg.ID, platformID)
	}
	if pkg.Probe.Kind == "android-sdk" {
		if err := p.installAndroidSDKComponents(pkg, platformID, roots, root); err != nil {
			return err
		}
	}
	if err := publication.writeReceipt(); err != nil {
		return err
	}
	return publication.complete()

}

func (p *Production) nativePrerequisitesReady(pkg catalog.Package, platformID string) bool {
	switch {
	case strings.HasPrefix(platformID, "linux-"):
		for _, cmd := range []string{"clang", "cmake", "ninja", "pkg-config"} {
			if !p.commandReady(cmd) {
				return false
			}
		}
		pkgConfig, err := p.LookPath("pkg-config")
		if err != nil || pkgConfig == "" {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, runErr := p.RunProbe(ctx, pkgConfig, []string{"--exists", "gtk+-3.0", "ayatana-appindicator3-0.1", "libsecret-1"})
		return runErr == nil && result.ExitCode == 0
	case strings.HasPrefix(platformID, "macos-"):
		return p.macOSFlutterNativeReady()
	case strings.HasPrefix(platformID, "windows-"):
		return p.windowsFlutterNativeReady(platformID)
	default:
		return false
	}
}

func writeReceipt(path, content string) error {
	if err := requirePhysicalDirectory(filepath.Dir(path), true); err != nil {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(content))
	return replaceDirectFile(root, name, io.NopCloser(strings.NewReader(content)), hex.EncodeToString(sum[:]), int64(len(content)), 0o644, before)
}

func (p *Production) artifactFor(pkg catalog.Package, platformID string) (catalog.Artifact, error) {
	for _, id := range pkg.Artifacts {
		artifact, ok := p.Catalog.Artifacts[id]
		if ok && artifact.Platform == platformID {
			return artifact, nil
		}
	}
	return catalog.Artifact{}, fmt.Errorf("no artifact for %s on %s", pkg.ID, platformID)
}

func (p *Production) packageReceiptPath(root, packageID string) string {
	return filepath.Join(root, ".keroack-receipts", packageID)
}

func (p *Production) packageReceiptReady(pkg catalog.Package, platformID, root string) bool {
	if archivePublicationIncomplete(root) {
		return false
	}
	contents := p.packageReceiptContents(pkg, platformID)
	if contents == "" {
		return false
	}
	return receiptMatches(p.packageReceiptPath(root, pkg.ID), contents)
}

func (p *Production) packageReceiptOwned(pkg catalog.Package, platformID, root string) bool {
	if contents := p.packageReceiptContents(pkg, platformID); contents != "" && receiptMatches(p.packageReceiptPath(root, pkg.ID), contents) {
		return true
	}
	return false
}

func (p *Production) packageReceiptContents(pkg catalog.Package, platformID string) string {
	binding := pkg.PlatformBindings[platformID]
	policy, err := json.Marshal(struct {
		Probe            catalog.Probe
		NativeBootstrap  *catalog.NativeBootstrap
		NativeComponents []catalog.NativeComponent
	}{Probe: pkg.Probe, NativeBootstrap: binding.NativeBootstrap, NativeComponents: binding.NativeComponents})
	if err != nil {
		return ""
	}
	policyDigest := sha256.Sum256(policy)
	lines := []string{"package:" + pkg.ID, "version:" + packageVersion(pkg, platformID), "policy:" + hex.EncodeToString(policyDigest[:])}
	artifacts := 0
	for _, id := range pkg.Artifacts {
		artifact, ok := p.Catalog.Artifacts[id]
		if !ok || artifact.Platform != platformID {
			continue
		}
		lines = append(lines, "artifact:"+artifact.ID+":"+artifact.SHA256)
		artifacts++
	}
	if artifacts == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func receiptMatches(path, expected string) bool {
	root, err := physicalDirectory(filepath.Dir(path), false)
	if err != nil {
		return false
	}
	defer root.Close()
	file, err := directFile(root, filepath.Base(path))
	if err != nil {
		return false
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, int64(len(expected)+1)))
	return err == nil && string(body) == expected
}

func physicalFile(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false
	}
	return true
}

func artifactDownloadLimit(artifact catalog.Artifact) int64 {
	if artifact.Size != nil && *artifact.Size > 0 {
		return *artifact.Size
	}
	return maxArchiveBytes
}

// DownloadVerified fetches url into destination unless the file there already has the expected
// digest, and replaces it only with at most limit bytes of that digest.
func DownloadVerified(client *http.Client, url, expected, destination string, limit int64) error {
	return downloadVerified(client, url, expected, destination, limit)
}

// VerifiedFile fails unless destination, beneath real directories, is a regular file with the
// expected digest.
func VerifiedFile(destination, expected string) error {
	root, err := physicalDirectory(filepath.Dir(destination), false)
	if err != nil {
		return err
	}
	defer root.Close()
	snapshot, err := snapshotDirectFile(root, filepath.Base(destination))
	if err != nil {
		return err
	}
	if snapshot.hash != expected {
		return fmt.Errorf("%s is missing or does not match its digest", filepath.Base(destination))
	}
	return nil
}

func downloadVerified(client *http.Client, url, expected, destination string, limit int64) error {
	if limit <= 0 {
		return fmt.Errorf("invalid download size limit")
	}
	if err := requirePhysicalDirectory(filepath.Dir(destination), true); err != nil {
		return err
	}
	root, err := physicalDirectory(filepath.Dir(destination), false)
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(destination)
	before, err := snapshotDirectFile(root, name)
	if err != nil {
		return err
	}
	if before.hash == expected {
		return nil
	}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return fmt.Errorf("download status %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		resp.Body.Close()
		return fmt.Errorf("download exceeds artifact size limit")
	}
	return replaceDirectFile(root, name, resp.Body, expected, limit, 0o644, before)
}

func cacheFileName(id string) string {
	replacer := strings.NewReplacer(`\`, "_", `/`, "_", `:`, "_", `*`, "_", `?`, "_", `"`, "_", `<`, "_", `>`, "_", `|`, "_")
	name := replacer.Replace(id)
	if name == "" {
		return "artifact"
	}
	return name
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
