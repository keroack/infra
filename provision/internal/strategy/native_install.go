package strategy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

const (
	maxNativeKeyBytes    = 1024 * 1024
	maxNativeSourceBytes = 16 * 1024
	maxOSReleaseBytes    = 64 * 1024
)

type windowsNativeInstallResult struct {
	result    engine.InstallResult
	completed bool
}

type privilegedNativeCommand struct {
	production *Production
	sudo       string
	root       bool
}

func readBoundedNativeFile(path string, limit int64) ([]byte, error) {
	if path == "/etc/os-release" {
		return readBoundedOSRelease(path, "/usr/lib/os-release", limit)
	}
	return readBoundedPhysicalNativeFile(path, limit)
}

func readBoundedOSRelease(primary, fallback string, limit int64) ([]byte, error) {
	selected := primary
	if _, err := os.Lstat(primary); errors.Is(err, os.ErrNotExist) {
		selected = fallback
	} else if err != nil {
		return nil, fmt.Errorf("cannot inspect OS release file %s: %w", primary, err)
	}
	resolved, err := filepath.EvalSymlinks(selected)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve OS release file %s: %w", selected, err)
	}
	return readBoundedPhysicalNativeFile(resolved, limit)
}

func readBoundedPhysicalNativeFile(path string, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("invalid native file size limit")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("native file is not a physical regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("native file exceeds size limit: %s", path)
	}
	return body, nil
}

func nativeCurrentUser() (string, error) {
	current, err := user.Current()
	if err != nil {
		return "", err
	}
	return current.Username, nil
}

func aptListsPresent() bool {
	matches, err := filepath.Glob("/var/lib/apt/lists/*_InRelease")
	return err == nil && len(matches) > 0
}

func (p *Production) installNativePackage(pkg catalog.Package, platformID string, requestedVersion *string) engine.InstallResult {
	switch {
	case strings.HasPrefix(platformID, "linux-"):
		return p.installLinuxNativePackage(pkg, platformID, requestedVersion)
	case strings.HasPrefix(platformID, "macos-"):
		return p.installMacOSNativePackage(pkg, platformID, requestedVersion)
	case strings.HasPrefix(platformID, "windows-"):
		return p.installWindowsNativePackage(pkg, platformID, requestedVersion).result
	default:
		return nativeInstallBlocked(pkg.ID, "unsupported platform for native package install")
	}
}

func (p *Production) installLinuxNativePackage(pkg catalog.Package, platformID string, requestedVersion *string) engine.InstallResult {
	binding := pkg.PlatformBindings[platformID]
	if binding.Backend != "apt" {
		return nativeInstallBlocked(pkg.ID, "unsupported Linux native backend "+string(binding.Backend))
	}
	if requestedVersion != nil {
		return nativeInstallBlocked(pkg.ID, "Linux native package version request is unsupported")
	}
	ids, suite, err := p.linuxNativeInstallIDs(pkg, binding)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	if binding.DockerAptRepository != nil {
		// A container's Docker is its host's daemon, reached through the socket the container
		// mounts, as local act jobs do: an engine installed inside it would serve nothing.
		if p.InContainer() {
			return nativeInstallBlocked(pkg.ID, "Docker inside a container is its host's: mount the host daemon's socket instead of installing an engine")
		}
		if p.dockerRootlessReady() {
			return p.installDockerRootless()
		}
		return p.installDockerAptPackage(pkg, binding, ids, suite)
	}
	return p.installLinuxAptPackageIDs(pkg.ID, ids)
}

func (p *Production) installLinuxArchivePrerequisites(pkg catalog.Package, platformID string) error {
	missing, err := p.missingLinuxArchivePrerequisites(pkg, platformID)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		return nil
	}
	result := p.installLinuxAptPackageIDs(pkg.ID, missing)
	if result.Blocked || !result.Installed {
		return errors.New(result.Detail)
	}
	return nil
}

func (p *Production) missingLinuxArchivePrerequisites(pkg catalog.Package, platformID string) ([]string, error) {
	if !strings.HasPrefix(platformID, "linux-") {
		return nil, nil
	}
	binding := pkg.PlatformBindings[platformID]
	if len(binding.InstallIDs) == 0 && len(binding.ReleaseOverrides) == 0 {
		return nil, nil
	}
	if binding.Backend != catalog.BackendManagedDirect {
		return nil, fmt.Errorf("unsupported Linux archive backend %s", binding.Backend)
	}
	ids, _, err := p.linuxNativeInstallIDs(pkg, binding)
	if err != nil {
		return nil, err
	}
	if err := validateAptPackageIDs(ids); err != nil {
		return nil, err
	}
	dpkgQuery, err := p.LookPath("dpkg-query")
	if err != nil || dpkgQuery == "" {
		return nil, fmt.Errorf("dpkg-query is unavailable")
	}
	missing := make([]string, 0, len(ids))
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		result, runErr := p.RunProbe(ctx, dpkgQuery, []string{"-W", "-f=${db:Status-Abbrev}", id})
		if contextErr := ctx.Err(); contextErr != nil {
			runErr = contextErr
		}
		cancel()
		var exitError *exec.ExitError
		// dpkg-query uses exit 1 for an absent package and exit 2 for fatal errors.
		if runErr != nil && !(errors.As(runErr, &exitError) && exitError.ExitCode() == 1 && result.ExitCode == 1) {
			return nil, fmt.Errorf("cannot inspect Linux archive prerequisite %s: %w", id, runErr)
		}
		if result.ExitCode != 0 && result.ExitCode != 1 {
			return nil, fmt.Errorf("cannot inspect Linux archive prerequisite %s: dpkg-query exited %d", id, result.ExitCode)
		}
		status := strings.TrimSuffix(result.Stdout, "\n")
		if result.ExitCode != 0 || len(status) != 3 || status[1] != 'i' || status[2] != ' ' {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

func (p *Production) linuxNativeInstallIDs(pkg catalog.Package, binding catalog.PlatformBinding) ([]string, string, error) {
	ids := binding.NativeInstallIDs(pkg.ID)
	if len(binding.ReleaseOverrides) == 0 && binding.DockerAptRepository == nil {
		return ids, "", nil
	}
	suite, err := p.ubuntuSuite()
	if err != nil {
		return nil, "", err
	}
	if override, ok := binding.ReleaseOverrides[suite]; ok {
		ids = append([]string(nil), override...)
	} else if pkg.Strategy == "direct-archive" && len(binding.ReleaseOverrides) > 0 {
		return nil, "", fmt.Errorf("unsupported Ubuntu release %s", suite)
	}
	return ids, suite, nil
}

func (p *Production) installLinuxAptPackageIDs(packageID string, ids []string) engine.InstallResult {
	if err := validateAptPackageIDs(ids); err != nil {
		return nativeInstallBlocked(packageID, err.Error())
	}
	privileged, aptGet, err := p.nativeAptCommand()
	if err != nil {
		return nativeInstallBlocked(packageID, err.Error())
	}
	env := []string{"DEBIAN_FRONTEND=noninteractive"}
	if !p.aptListsReady() {
		if result, runErr := privileged.update(aptGet, env); runErr != nil || result.ExitCode != 0 {
			return nativeCommandFailure(packageID, "apt-get update", result, runErr)
		}
	}
	installArgs := append([]string{"install", "-y"}, ids...)
	result, runErr := privileged.apt(aptGet, installArgs, env)
	if runErr == nil && result.ExitCode != 0 {
		if update, updateErr := privileged.update(aptGet, env); updateErr != nil || update.ExitCode != 0 {
			return nativeCommandFailure(packageID, "apt-get update after failed install", update, updateErr)
		}
		result, runErr = privileged.apt(aptGet, installArgs, env)
	}
	if runErr != nil || result.ExitCode != 0 {
		return nativeCommandFailure(packageID, "apt-get install", result, runErr)
	}
	return engine.InstallResult{PackageID: packageID, Installed: true, Detail: "installed"}
}

func (p *Production) installMacOSNativePackage(pkg catalog.Package, platformID string, requestedVersion *string) engine.InstallResult {
	binding := pkg.PlatformBindings[platformID]
	if binding.Backend == catalog.BackendDockerDesktop {
		return p.installDockerMacOS(pkg, platformID, requestedVersion)
	}
	if binding.Backend != "homebrew-formula" && binding.Backend != "homebrew-cask" && binding.Backend != "docker-desktop" && binding.Backend != "homebrew" {
		return nativeInstallBlocked(pkg.ID, "unsupported macOS native backend "+string(binding.Backend))
	}
	if requestedVersion != nil {
		return nativeInstallBlocked(pkg.ID, "macOS native package version request is unsupported")
	}
	brew, err := p.resolveNativeExecutable("brew")
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	args := []string{"install"}
	if binding.Backend == "homebrew-cask" || binding.Backend == "docker-desktop" {
		args = append(args, "--cask")
	}
	args = append(args, binding.NativeInstallIDs(pkg.ID)...)
	result, runErr := p.Run(brew, args, nil)
	return nativeCommandResult(pkg.ID, "brew", result, runErr)
}

func (p *Production) installWindowsNativePackage(pkg catalog.Package, platformID string, requestedVersion *string) windowsNativeInstallResult {
	binding := pkg.PlatformBindings[platformID]
	if binding.Backend == catalog.BackendDockerDesktop {
		if err := dockerWindowsHostSupported(); err != nil {
			return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, err.Error()), completed: true}
		}
		return p.installDockerWindows(pkg, platformID, requestedVersion)
	}
	if binding.Backend != "winget" && binding.Backend != "visual-studio" && binding.Backend != "docker-desktop" {
		return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, "unsupported Windows native backend "+string(binding.Backend)), completed: true}
	}
	ids := binding.NativeInstallIDs(pkg.ID)
	if len(ids) != 1 {
		return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, "winget requires one exact package ID"), completed: true}
	}
	winget, err := p.resolveNativeExecutable("winget")
	if err != nil {
		return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, err.Error()), completed: true}
	}
	args := []string{"install", "--exact", "--id", ids[0], "--disable-interactivity", "--accept-package-agreements", "--accept-source-agreements"}
	if binding.InstallScope != "none" && binding.InstallScope != "" {
		args = append(args, "--scope", binding.InstallScope)
	}
	if requestedVersion != nil {
		if pkg.VersionArguments[platformID] != "observational-request" {
			return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, "Windows native package version request is unsupported"), completed: true}
		}
		args = append(args, "--version", *requestedVersion)
	}
	if binding.Backend == "visual-studio" {
		args = append(args, "--override", "--wait --passive --norestart --add Microsoft.VisualStudio.Workload.VCTools --includeRecommended")
	}
	if binding.InstallScope == "machine" || binding.Backend == catalog.BackendVisualStudio {
		if err := p.checkPrivilege("administrator"); err != nil {
			return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, err.Error()), completed: true}
		}
	}
	// WinGet elevates only the machine installer; its caller remains the originating user.
	result, runErr := p.Run(winget, args, nil)
	if result.ExitCode == 3010 && runErr == nil {
		return windowsNativeInstallResult{
			result:    engine.InstallResult{PackageID: pkg.ID, Installed: true, RebootRequired: true, Detail: "reboot-required"},
			completed: true,
		}
	}
	return windowsNativeInstallResult{
		result:    nativeCommandResult(pkg.ID, "winget", result, runErr),
		completed: runErr == nil && result.ExitCode >= 0,
	}
}

func (p *Production) installDockerAptPackage(pkg catalog.Package, binding catalog.PlatformBinding, ids []string, suite string) engine.InstallResult {
	repository := binding.DockerAptRepository
	if err := validateDockerAptRepository(repository, ids, suite); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	privileged, aptGet, err := p.nativeAptCommand()
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	source := []byte(fmt.Sprintf("deb [arch=%s signed-by=%s] %s %s %s\n", repository.Architecture, repository.KeyringPath, repository.RepositoryURL, repository.Suites[suite], repository.Component))
	sourceExists, err := p.requireAbsentOrExact(repository.SourcePath, source, maxNativeSourceBytes)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, "preserving Docker apt source: "+err.Error())
	}
	if err := p.rejectAlternateDockerAptFiles(repository); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	key, keyExists, err := p.existingDockerKey(repository)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, "preserving Docker apt key: "+err.Error())
	}
	requiredCommands := []string{"systemctl"}
	if !sourceExists || !keyExists {
		requiredCommands = append(requiredCommands, "chmod", "ln", "mkdir", "mktemp", "rm", "sh")
	}
	resolved, err := p.resolveNativeExecutables(requiredCommands)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	env := []string{"DEBIAN_FRONTEND=noninteractive"}
	if result, runErr := privileged.update(aptGet, env); runErr != nil || result.ExitCode != 0 {
		return nativeCommandFailure(pkg.ID, "apt-get update before Docker prerequisites", result, runErr)
	}
	if len(repository.Prerequisites) > 0 {
		result, runErr := privileged.apt(aptGet, append([]string{"install", "-y"}, repository.Prerequisites...), env)
		if runErr != nil || result.ExitCode != 0 {
			return nativeCommandFailure(pkg.ID, "apt-get install Docker prerequisites", result, runErr)
		}
	}
	if !keyExists {
		key, err = p.downloadDockerKey(repository)
		if err != nil {
			return nativeInstallBlocked(pkg.ID, err.Error())
		}
	}
	if err := p.verifyDockerKeyFingerprint(repository, key); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	if !keyExists {
		if err := privileged.writeNewFile(resolved, repository.KeyringPath, key); err != nil {
			return nativeInstallBlocked(pkg.ID, "Docker apt key publication failed: "+err.Error())
		}
	}
	if !sourceExists {
		if err := privileged.writeNewFile(resolved, repository.SourcePath, source); err != nil {
			return nativeInstallBlocked(pkg.ID, "Docker apt source publication failed: "+err.Error())
		}
	}
	if result, runErr := privileged.update(aptGet, env); runErr != nil || result.ExitCode != 0 {
		return nativeCommandFailure(pkg.ID, "apt-get update for Docker repository", result, runErr)
	}
	result, runErr := privileged.apt(aptGet, append([]string{"install", "-y"}, ids...), env)
	if runErr != nil || result.ExitCode != 0 {
		return nativeCommandFailure(pkg.ID, "apt-get install Docker", result, runErr)
	}
	if !privileged.root {
		return p.installDockerRootless()
	}
	service, serviceErr := privileged.run(resolved["systemctl"], []string{"enable", "--now", repository.Service}, nil)
	return nativeCommandResult(pkg.ID, "Docker service activation", service, serviceErr)
}

func (p *Production) nativeAptCommand() (privilegedNativeCommand, string, error) {
	aptGet, err := p.resolveNativeExecutable("apt-get")
	if err != nil {
		return privilegedNativeCommand{}, "", err
	}
	isRoot := runningAsRoot()
	if p.IsRoot != nil {
		isRoot = p.IsRoot()
	}
	command := privilegedNativeCommand{production: p, root: isRoot}
	if !isRoot {
		command.sudo, err = p.resolveNativeExecutable("sudo")
		if err != nil {
			return privilegedNativeCommand{}, "", err
		}
	}
	return command, aptGet, nil
}

// aptLockWait is how long apt-get waits for another run's lock, as long as a lane may, instead
// of failing on it: apt's own DPkg::Lock::Timeout waits for dpkg's lock, and an update, whose
// lists lock apt never waits for, runs again every aptListsRetry.
const aptLockWait = 600 * time.Second

const aptListsRetry = 5 * time.Second

// aptListsLock is the lock an update takes, which every message about it names in any language.
const aptListsLock = "/var/lib/apt/lists/lock"

func (c privilegedNativeCommand) apt(aptGet string, args, env []string) (CommandResult, error) {
	timeout := "DPkg::Lock::Timeout=" + strconv.Itoa(int(aptLockWait.Seconds()))
	return c.run(aptGet, append([]string{"-o", timeout}, args...), env)
}

func (c privilegedNativeCommand) update(aptGet string, env []string) (CommandResult, error) {
	for waited := time.Duration(0); ; waited += aptListsRetry {
		result, err := c.apt(aptGet, []string{"update"}, env)
		if err != nil || result.ExitCode == 0 || !strings.Contains(result.Stderr, aptListsLock) || waited >= aptLockWait {
			return result, err
		}
		c.production.Sleep(aptListsRetry)
	}
}

func (c privilegedNativeCommand) run(executable string, args, env []string) (CommandResult, error) {
	if c.root {
		return c.production.Run(executable, args, env)
	}
	return c.production.Run(c.sudo, append([]string{"-n", executable}, args...), env)
}

func (c privilegedNativeCommand) runInput(executable string, args, env []string, input io.Reader) (CommandResult, error) {
	if c.root {
		return c.production.RunInput(executable, args, env, input)
	}
	return c.production.RunInput(c.sudo, append([]string{"-n", executable}, args...), env, input)
}

func (c privilegedNativeCommand) writeNewFile(executables map[string]string, path string, body []byte) error {
	parent := filepath.Dir(path)
	parentScript := `if [ -L "$1" ]; then exit 73; fi; "$2" --parents --mode=0755 -- "$1" || exit; [ -d "$1" ] && [ ! -L "$1" ]`
	result, err := c.runInput(executables["sh"], []string{"-c", parentScript, "keroack-provision", parent, executables["mkdir"]}, nil, nil)
	if err != nil || result.ExitCode != 0 {
		return nativeCommandError("prepare physical native directory", result, err)
	}
	script := `tmp=$("$2" "${1}.keroack.XXXXXXXX") || exit; trap '"$5" -f -- "$tmp"' EXIT HUP INT TERM; cat > "$tmp" || exit; "$3" 0644 -- "$tmp" || exit; "$4" -- "$tmp" "$1"`
	args := []string{"-c", script, "keroack-provision", path, executables["mktemp"], executables["chmod"], executables["ln"], executables["rm"]}
	result, err = c.runInput(executables["sh"], args, nil, strings.NewReader(string(body)))
	if err != nil || result.ExitCode != 0 {
		if exact, readErr := c.production.requireAbsentOrExact(path, body, int64(len(body))); readErr == nil && exact {
			return nil
		}
		return nativeCommandError("create native file", result, err)
	}
	exact, err := c.production.requireAbsentOrExact(path, body, int64(len(body)))
	if err != nil {
		return err
	}
	if !exact {
		return fmt.Errorf("native file was not published: %s", path)
	}
	return nil
}

func (p *Production) rejectAlternateDockerAptFiles(repository *catalog.DockerAptRepository) error {
	read := p.ReadFile
	if read == nil {
		read = readBoundedNativeFile
	}
	alternates := []struct {
		path  string
		limit int64
	}{
		{path: "/etc/apt/sources.list.d/docker.sources", limit: maxNativeSourceBytes},
		{path: "/etc/apt/keyrings/docker.gpg", limit: maxNativeKeyBytes},
	}
	for _, alternate := range alternates {
		if alternate.path == repository.SourcePath || alternate.path == repository.KeyringPath {
			continue
		}
		if _, err := read(alternate.path, alternate.limit); err == nil {
			return fmt.Errorf("preserving alternate Docker apt configuration: %s", alternate.path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot safely inspect alternate Docker apt configuration %s: %w", alternate.path, err)
		}
	}
	return nil
}

func (p *Production) ubuntuSuite() (string, error) {
	read := p.ReadFile
	if read == nil {
		read = readBoundedNativeFile
	}
	body, err := read("/etc/os-release", maxOSReleaseBytes)
	if err != nil {
		return "", fmt.Errorf("cannot read bounded /etc/os-release: %w", err)
	}
	fields := map[string]string{}
	for lineNumber, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return "", fmt.Errorf("malformed /etc/os-release line %d", lineNumber+1)
		}
		if key != "ID" && key != "VERSION_CODENAME" && key != "UBUNTU_CODENAME" {
			continue
		}
		if _, duplicate := fields[key]; duplicate {
			return "", fmt.Errorf("duplicate %s in /etc/os-release", key)
		}
		decoded, decodeErr := decodeOSReleaseValue(value)
		if decodeErr != nil {
			return "", fmt.Errorf("invalid %s in /etc/os-release", key)
		}
		fields[key] = decoded
	}
	if fields["ID"] != "ubuntu" {
		return "", fmt.Errorf("Docker apt repository requires Ubuntu host identity")
	}
	suite := fields["UBUNTU_CODENAME"]
	if suite == "" {
		suite = fields["VERSION_CODENAME"]
	} else if versionSuite := fields["VERSION_CODENAME"]; versionSuite != "" && versionSuite != suite {
		return "", fmt.Errorf("conflicting Ubuntu release codenames in /etc/os-release")
	}
	if !safeNativeToken(suite) {
		return "", fmt.Errorf("invalid Ubuntu release codename")
	}
	if suite != "noble" && suite != "resolute" {
		return "", fmt.Errorf("unsupported Ubuntu release: %s; Ubuntu 24.04 or 26.04 is required", suite)
	}
	return suite, nil
}

func decodeOSReleaseValue(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		if strings.Contains(value[1:len(value)-1], "'") {
			return "", fmt.Errorf("unsupported single-quoted value")
		}
		return value[1 : len(value)-1], nil
	}
	if strings.HasPrefix(value, `"`) || strings.HasSuffix(value, `"`) {
		return strconv.Unquote(value)
	}
	return value, nil
}

func (p *Production) requireAbsentOrExact(path string, expected []byte, limit int64) (bool, error) {
	read := p.ReadFile
	if read == nil {
		read = readBoundedNativeFile
	}
	body, err := read(path, limit)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if string(body) != string(expected) {
		return false, fmt.Errorf("existing file differs or is uncertain: %s", path)
	}
	return true, nil
}

func (p *Production) existingDockerKey(repository *catalog.DockerAptRepository) ([]byte, bool, error) {
	read := p.ReadFile
	if read == nil {
		read = readBoundedNativeFile
	}
	body, err := read(repository.KeyringPath, maxNativeKeyBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != strings.ToLower(repository.KeySHA256) {
		return nil, false, fmt.Errorf("existing key does not match catalog SHA-256")
	}
	return body, true, nil
}

func (p *Production) downloadDockerKey(repository *catalog.DockerAptRepository) ([]byte, error) {
	response, err := p.HTTP.Get(repository.KeyURL)
	if err != nil {
		return nil, fmt.Errorf("Docker apt key download failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Docker apt key download returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maxNativeKeyBytes {
		return nil, fmt.Errorf("Docker apt key exceeds size limit")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxNativeKeyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("Docker apt key download failed: %w", err)
	}
	if len(body) > maxNativeKeyBytes {
		return nil, fmt.Errorf("Docker apt key exceeds size limit")
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != strings.ToLower(repository.KeySHA256) {
		return nil, fmt.Errorf("Docker apt key checksum mismatch")
	}
	return body, nil
}

func (p *Production) verifyDockerKeyFingerprint(repository *catalog.DockerAptRepository, key []byte) error {
	gpg, err := p.resolveNativeExecutable("gpg")
	if err != nil {
		return err
	}
	// --no-options never creates a home directory: a user without ~/.gnupg, such as a fresh
	// host account or a container's root, would fail. A private one serves this check alone.
	home, err := os.MkdirTemp("", "keroack-gpg-")
	if err != nil {
		return fmt.Errorf("Docker apt key fingerprint verification: %w", err)
	}
	defer os.RemoveAll(home)
	result, runErr := p.RunInput(gpg, []string{"--batch", "--no-options", "--no-autostart", "--homedir", home, "--no-default-keyring", "--keyring", "/dev/null", "--with-colons", "--import-options", "show-only", "--import"}, nil, strings.NewReader(string(key)))
	if runErr != nil || result.ExitCode != 0 {
		return nativeCommandError("Docker apt key fingerprint verification", result, runErr)
	}
	fingerprint := ""
	for _, line := range strings.Split(result.Stdout, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) > 9 && fields[0] == "fpr" { // codespell:ignore fpr
			fingerprint = strings.ToUpper(fields[9])
			break
		}
	}
	if fingerprint != strings.ToUpper(repository.PrimaryFingerprint) {
		return fmt.Errorf("Docker apt key primary fingerprint mismatch")
	}
	return nil
}

func (p *Production) resolveNativeExecutable(name string) (string, error) {
	resolved, err := p.LookPath(name)
	if err != nil || resolved == "" {
		return "", fmt.Errorf("%s is unavailable", name)
	}
	return resolved, nil
}

func (p *Production) resolveNativeExecutables(names []string) (map[string]string, error) {
	resolved := make(map[string]string, len(names))
	for _, name := range names {
		path, err := p.resolveNativeExecutable(name)
		if err != nil {
			return nil, err
		}
		resolved[name] = path
	}
	return resolved, nil
}

func (p *Production) aptListsReady() bool {
	if p.AptListsPresent == nil {
		return aptListsPresent()
	}
	return p.AptListsPresent()
}

func validateDockerAptRepository(repository *catalog.DockerAptRepository, ids []string, suite string) error {
	if repository == nil {
		return fmt.Errorf("Docker apt repository is missing")
	}
	if !strings.HasPrefix(repository.RepositoryURL, "https://") || !strings.HasPrefix(repository.KeyURL, "https://") {
		return fmt.Errorf("Docker apt repository requires HTTPS URLs")
	}
	if _, err := hex.DecodeString(repository.KeySHA256); err != nil || len(repository.KeySHA256) != sha256.Size*2 {
		return fmt.Errorf("Docker apt key SHA-256 is invalid")
	}
	if decoded, err := hex.DecodeString(repository.PrimaryFingerprint); err != nil || len(decoded) != 20 {
		return fmt.Errorf("Docker apt primary fingerprint is invalid")
	}
	if filepath.Dir(repository.KeyringPath) != "/etc/apt/keyrings" || filepath.Dir(repository.SourcePath) != "/etc/apt/sources.list.d" {
		return fmt.Errorf("Docker apt repository paths are outside owned apt configuration directories")
	}
	if repository.Suites[suite] == "" {
		return fmt.Errorf("Docker apt repository does not support Ubuntu suite %s", suite)
	}
	for _, value := range []string{repository.Architecture, repository.Component, repository.Suites[suite], repository.Service} {
		if !safeNativeToken(value) {
			return fmt.Errorf("Docker apt repository contains an unsafe token")
		}
	}
	if err := validateAptPackageIDs(repository.Prerequisites); err != nil {
		return err
	}
	return validateAptPackageIDs(ids)
}

func validateAptPackageIDs(ids []string) error {
	if len(ids) == 0 {
		return fmt.Errorf("apt package IDs must be non-empty")
	}
	for _, id := range ids {
		if !safeAptPackageID(id) {
			return fmt.Errorf("unsafe apt package ID: %s", id)
		}
	}
	return nil
}

func safeAptPackageID(value string) bool {
	if value == "" || value[0] == '-' {
		return false
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("+.-", char) {
			continue
		}
		return false
	}
	return true
}

func safeNativeToken(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func safeLinuxAccount(value string) bool {
	if value == "" || value[0] == '-' {
		return false
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("_.-$", char) {
			continue
		}
		return false
	}
	return true
}

func nativeCommandResult(packageID, name string, result CommandResult, err error) engine.InstallResult {
	if err != nil || result.ExitCode != 0 {
		return nativeCommandFailure(packageID, name, result, err)
	}
	return engine.InstallResult{PackageID: packageID, Installed: true, Detail: "installed"}
}

func nativeCommandFailure(packageID, operation string, result CommandResult, err error) engine.InstallResult {
	return nativeInstallBlocked(packageID, nativeCommandError(operation, result, err).Error())
}

func nativeCommandError(operation string, result CommandResult, err error) error {
	if err != nil {
		return fmt.Errorf("%s failed: %w", operation, err)
	}
	return fmt.Errorf("%s exited %d: %s", operation, result.ExitCode, strings.TrimSpace(result.Stderr))
}

func nativeInstallBlocked(packageID, detail string) engine.InstallResult {
	return engine.InstallResult{PackageID: packageID, Blocked: true, Detail: detail}
}
