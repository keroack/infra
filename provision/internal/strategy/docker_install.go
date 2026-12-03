package strategy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
)

func (p *Production) dockerUserCLI(platformID string) string {
	if strings.HasPrefix(platformID, "windows-") {
		return filepath.Join(p.Layout.LocalAppData, "Programs", "DockerDesktop", "resources", "bin", "docker.exe")
	}
	if strings.HasPrefix(platformID, "macos-") {
		return filepath.Join(p.Layout.Home, "Applications", "Docker.app", "Contents", "Resources", "bin", "docker")
	}
	return ""
}

func (p *Production) dockerExecutable(platformID string) (string, error) {
	if executable := p.dockerUserCLI(platformID); executable != "" {
		if err := validatePhysicalAncestors(executable); err == nil {
			if info, err := os.Lstat(executable); err == nil && info.Mode().IsRegular() {
				return executable, nil
			}
		}
	}
	return p.resolveNativeExecutable("docker")
}

func (p *Production) probeNative(name string, args ...string) (CommandResult, error) {
	executable, err := p.resolveNativeExecutable(name)
	if err != nil {
		return CommandResult{ExitCode: -1}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.RunProbe(ctx, executable, args)
}

func (p *Production) dockerRootlessReady() bool {
	if p.IsRoot == nil || p.IsRoot() {
		return false
	}
	result, err := p.probeNative("dockerd-rootless-setuptool.sh", "check", "--force")
	return err == nil && result.ExitCode == 0
}

func (p *Production) installDockerRootless() engine.InstallResult {
	setup, err := p.resolveNativeExecutable("dockerd-rootless-setuptool.sh")
	if err != nil {
		return nativeInstallBlocked("docker", err.Error())
	}
	result, err := p.Run(setup, []string{"install", "--force"}, nil)
	return nativeCommandResult("docker", "Docker rootless setup", result, err)
}

var wslVersion = regexp.MustCompile(`(?m)(?:^|[^0-9])([0-9]+)\.([0-9]+)\.([0-9]+)(?:\.[0-9]+)?`)

func (p *Production) dockerWSLReady() bool {
	arguments, err := p.dockerWSLAction()
	return err == nil && len(arguments) == 0
}

func (p *Production) dockerWSLAction() ([]string, error) {
	result, err := p.probeNative("wsl.exe", "--version")
	if err != nil {
		return nil, fmt.Errorf("WSL version query failed: %w", err)
	}
	if result.ExitCode != 0 {
		return []string{"--install", "--no-distribution", "--no-launch"}, nil
	}
	match := wslVersion.FindStringSubmatch(decodeWSLOutput(result.Stdout))
	if len(match) != 4 {
		return nil, fmt.Errorf("WSL version could not be identified")
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	patch, _ := strconv.Atoi(match[3])
	if major < 2 || major == 2 && (minor < 1 || minor == 1 && patch < 5) {
		return []string{"--update"}, nil
	}
	status, err := p.probeNative("wsl.exe", "--status")
	if err != nil || status.ExitCode != 0 {
		return nil, fmt.Errorf("WSL is installed but its status check failed; resolve the reported Windows/virtualization prerequisites before retrying")
	}
	return nil, nil
}

func decodeWSLOutput(text string) string {
	if strings.HasPrefix(text, "\xff\xfe") {
		text = text[2:]
	} else if !strings.ContainsRune(text, '\x00') {
		return text
	}
	if len(text)%2 != 0 {
		return ""
	}
	units := make([]uint16, len(text)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16([]byte(text[i*2 : i*2+2]))
	}
	return string(utf16.Decode(units))
}

func (p *Production) installDockerWindows(pkg catalog.Package, platformID string, requestedVersion *string) windowsNativeInstallResult {
	failed := func(detail string) windowsNativeInstallResult {
		return windowsNativeInstallResult{result: nativeInstallBlocked(pkg.ID, detail), completed: true}
	}
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return failed(err.Error())
	}
	if requestedVersion != nil && *requestedVersion != artifact.Version {
		return failed("Docker Desktop accepts only its verified installer version " + artifact.Version)
	}
	arguments, err := p.dockerWSLAction()
	if err != nil {
		return failed(err.Error())
	}
	if len(arguments) > 0 {
		wsl, err := p.resolveNativeExecutable("wsl.exe")
		if err != nil {
			return failed("Windows 11 with wsl.exe is required; Docker Desktop is not supported on Windows Server")
		}
		result, err := p.runWindowsHostOperation(wsl, arguments)
		if err != nil || result.ExitCode != 0 && result.ExitCode != 3010 {
			return windowsNativeInstallResult{result: nativeCommandFailure(pkg.ID, "WSL host enablement", result, err), completed: windowsHostOperationSettled(err)}
		}
		if result.ExitCode == 3010 {
			return windowsNativeInstallResult{result: engine.InstallResult{PackageID: pkg.ID, Installed: true, RebootRequired: true, Detail: "WSL host enablement requires restart; rerun Docker installation afterward"}, completed: true}
		}
		if !p.dockerWSLReady() {
			return failed("WSL host operation completed but readiness is still unsatisfied; inspect wsl.exe --version and --status before retrying")
		}
	}
	_, installer, cleanup, err := p.downloadNativeInstaller(artifact, "Docker Desktop Installer.exe")
	if err != nil {
		return failed(err.Error())
	}
	defer cleanup()
	result, runErr := p.Run(installer, []string{"install", "--user", "--quiet", "--accept-license", "--backend=wsl-2", "--no-windows-containers"}, nil)
	installed := nativeCommandResult(pkg.ID, "Docker Desktop per-user install", result, runErr)
	if installed.Installed {
		installed.SessionRefreshRequired = true
		installed.Detail = "installed for the originating user; start Docker Desktop, then rerun verification"
	}
	return windowsNativeInstallResult{result: installed, completed: runErr == nil}
}

func (p *Production) downloadNativeInstaller(artifact catalog.Artifact, name string) (string, string, func(), error) {
	if err := requirePhysicalDirectory(p.Layout.Cache, true); err != nil {
		return "", "", nil, err
	}
	directory, err := os.MkdirTemp(p.Layout.Cache, ".native-install-")
	if err != nil {
		return "", "", nil, err
	}
	installer := filepath.Join(directory, name)
	cleanup := func() { _ = os.Remove(installer); _ = os.Remove(directory) }
	if err := downloadVerified(p.HTTP, artifact.URL, artifact.SHA256, installer, artifactDownloadLimit(artifact)); err != nil {
		cleanup()
		return "", "", nil, err
	}
	return directory, installer, cleanup, nil
}

func (p *Production) installDockerMacOS(pkg catalog.Package, platformID string, requestedVersion *string) (result engine.InstallResult) {
	if requestedVersion != nil {
		return nativeInstallBlocked(pkg.ID, "macOS Docker version arguments are unsupported")
	}
	applications := filepath.Join(p.Layout.Home, "Applications")
	app := filepath.Join(applications, "Docker.app")
	if err := validatePhysicalAncestors(app); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	if _, err := os.Lstat(app); !errors.Is(err, os.ErrNotExist) {
		return nativeInstallBlocked(pkg.ID, "preserving existing Docker.app; start it and verify Docker readiness")
	}
	artifact, err := p.artifactFor(pkg, platformID)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	directory, installer, cleanup, err := p.downloadNativeInstaller(artifact, "Docker.dmg")
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	defer cleanup()
	mount := filepath.Join(directory, "volume")
	if err := os.Mkdir(mount, 0o700); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	defer os.Remove(mount)
	hdiutil, err := p.resolveNativeExecutable("hdiutil")
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	attached, err := p.Run(hdiutil, []string{"attach", "-readonly", "-nobrowse", "-mountpoint", mount, installer}, nil)
	if err != nil || attached.ExitCode != 0 {
		return nativeCommandFailure(pkg.ID, "mount verified Docker image", attached, err)
	}
	defer func() {
		detached, err := p.Run(hdiutil, []string{"detach", mount}, nil)
		if err != nil || detached.ExitCode != 0 {
			result.Blocked = true
			result.Detail += "; verified installer mount retained at " + mount
		}
	}()
	if err := requirePhysicalDirectory(applications, true); err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	stage, err := os.MkdirTemp(applications, ".docker-install-")
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	defer os.Remove(stage)
	stagedApp := filepath.Join(stage, "Docker.app")
	for _, command := range []struct {
		name string
		args []string
	}{
		{"ditto", []string{filepath.Join(mount, "Docker.app"), stagedApp}},
		{"codesign", []string{"--verify", "--deep", "--strict", stagedApp}},
		{"spctl", []string{"--assess", "--type", "execute", stagedApp}},
	} {
		executable, err := p.resolveNativeExecutable(command.name)
		if err != nil {
			return nativeInstallBlocked(pkg.ID, err.Error()+"; staged app preserved at "+stage)
		}
		checked, err := p.Run(executable, command.args, nil)
		if err != nil || checked.ExitCode != 0 {
			failure := nativeCommandFailure(pkg.ID, command.name, checked, err)
			failure.Detail += "; staged app preserved at " + stage
			return failure
		}
	}
	appRoot, err := physicalDirectory(applications, false)
	if err != nil {
		return nativeInstallBlocked(pkg.ID, err.Error())
	}
	defer appRoot.Close()
	if err := archiveRenameNoReplace(appRoot, filepath.Join(filepath.Base(stage), "Docker.app"), "Docker.app"); err != nil {
		return nativeInstallBlocked(pkg.ID, fmt.Sprintf("Docker app publication failed; staged app preserved at %s: %v", stage, err))
	}
	return engine.InstallResult{PackageID: pkg.ID, Installed: true, SessionRefreshRequired: true,
		Detail: "installed in user Applications; start Docker Desktop with advanced user-directory CLI settings and without privileged port mapping, then rerun verification"}
}
