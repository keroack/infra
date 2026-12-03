package strategy

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

const androidPropertyLimit = 64 * 1024

type androidComponents struct {
	buildTools               string
	commandLineTools         string
	commandLineToolsRevision string
	ndk                      string
	platformAPI              string
	platformTools            string
}

func (p *Production) installAndroidSDKComponents(pkg catalog.Package, platformID string, roots map[string]string, root string) error {
	components, err := p.androidComponentContract(pkg, platformID)
	if err != nil {
		return err
	}
	cli, err := p.androidCLI(platformID, roots)
	if err != nil {
		return err
	}
	if p.Run == nil {
		return fmt.Errorf("command runner is unavailable")
	}
	// The CLI unpacks its runtime and keeps its settings in its user home: a private one leaves
	// the user's alone and goes with the run.
	home, err := os.MkdirTemp("", "keroack-android-cli-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	arguments := []string{"--sdk=" + root, "--no-metrics", "sdk", "install",
		"build-tools/" + components.buildTools,
		"platforms/android-" + components.platformAPI,
		"ndk/" + components.ndk,
	}
	environment := []string{"ANDROID_HOME=" + root, "ANDROID_SDK_ROOT=" + root, "ANDROID_USER_HOME=" + home}
	result, err := p.Run(cli, arguments, environment)
	if err != nil {
		return fmt.Errorf("install Android SDK components: %w", err)
	}
	if result.ExitCode != 0 {
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(result.Stdout)
		}
		if detail == "" {
			detail = fmt.Sprintf("exit %d", result.ExitCode)
		}
		return fmt.Errorf("install Android SDK components: android sdk install failed: %s", detail)
	}
	if ready, detail := p.androidSDKReady(pkg, platformID, roots, root); !ready {
		return fmt.Errorf("installed Android SDK is incomplete: %s", detail)
	}
	return nil
}

// androidCLI is the managed Android CLI's executable: the command-line tools' own launcher
// downloads its latest build, which no pin holds.
func (p *Production) androidCLI(platformID string, roots map[string]string) (string, error) {
	cli, ok := p.Catalog.Packages["android-cli"]
	if !ok {
		return "", fmt.Errorf("Android requires the cataloged Android CLI")
	}
	artifact, err := p.artifactFor(cli, platformID)
	if err != nil {
		return "", err
	}
	name, err := directExecutableName(cli, artifact, platformID)
	if err != nil {
		return "", err
	}
	root, err := p.Layout.packageRoot(p.Catalog, cli, platformID, roots)
	if err != nil {
		return "", fmt.Errorf("Android CLI root: %w", err)
	}
	directory, err := physicalDirectory(root, false)
	if err != nil {
		return "", fmt.Errorf("Android CLI root: %w", err)
	}
	defer directory.Close()
	if err := requireAndroidExecutable(directory, name, strings.HasPrefix(platformID, "windows-")); err != nil {
		return "", fmt.Errorf("managed Android CLI: %w", err)
	}
	return filepath.Join(root, name), nil
}

func (p *Production) androidSDKReady(pkg catalog.Package, platformID string, _ map[string]string, root string) (bool, string) {
	components, err := p.androidComponentContract(pkg, platformID)
	if err != nil {
		return false, err.Error()
	}
	sdk, err := physicalDirectory(root, false)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "absent"
	}
	if err != nil {
		return false, err.Error()
	}
	defer sdk.Close()
	windows := strings.HasPrefix(platformID, "windows-")
	requiredFiles := []string{
		filepath.Join("platforms", "android-"+components.platformAPI, "android.jar"),
	}
	var requiredExecutables []string
	if windows {
		requiredExecutables = append(requiredExecutables,
			filepath.Join("cmdline-tools", "latest", "bin", "sdkmanager.bat"),
			filepath.Join("platform-tools", "adb.exe"),
			filepath.Join("build-tools", components.buildTools, "aapt2.exe"),
			filepath.Join("ndk", components.ndk, "ndk-build.cmd"),
		)
	} else {
		requiredExecutables = append(requiredExecutables,
			filepath.Join("cmdline-tools", "latest", "bin", "sdkmanager"),
			filepath.Join("platform-tools", "adb"),
			filepath.Join("build-tools", components.buildTools, "aapt2"),
			filepath.Join("ndk", components.ndk, "ndk-build"),
		)
	}
	for _, name := range requiredFiles {
		file, fileErr := directFile(sdk, name)
		if fileErr != nil {
			return false, fmt.Sprintf("required Android SDK file %s: %v", filepath.ToSlash(name), fileErr)
		}
		file.Close()
	}
	for _, name := range requiredExecutables {
		if executableErr := requireAndroidExecutable(sdk, name, windows); executableErr != nil {
			return false, executableErr.Error()
		}
	}
	properties := []struct {
		path  string
		name  string
		value string
	}{
		{filepath.Join("cmdline-tools", "latest", "source.properties"), "Pkg.Revision", components.commandLineTools},
		{filepath.Join("platform-tools", "source.properties"), "Pkg.Revision", components.platformTools},
		{filepath.Join("build-tools", components.buildTools, "source.properties"), "Pkg.Revision", components.buildTools},
		{filepath.Join("platforms", "android-"+components.platformAPI, "source.properties"), "AndroidVersion.ApiLevel", components.platformAPI},
		{filepath.Join("ndk", components.ndk, "source.properties"), "Pkg.Revision", components.ndk},
	}
	for _, expected := range properties {
		values, propertyErr := readAndroidProperties(sdk, expected.path)
		if propertyErr != nil {
			return false, propertyErr.Error()
		}
		if values[expected.name] != expected.value {
			return false, fmt.Sprintf("Android SDK component %s expected %s=%s", filepath.ToSlash(expected.path), expected.name, expected.value)
		}
	}
	return true, "components"
}

func (p *Production) androidComponentContract(pkg catalog.Package, platformID string) (androidComponents, error) {
	if pkg.ID != "android" || pkg.Probe.Kind != "android-sdk" {
		return androidComponents{}, fmt.Errorf("invalid Android package contract")
	}
	if !androidValuePresent(pkg.Dependencies, "android-cli") {
		return androidComponents{}, fmt.Errorf("Android requires the cataloged Android CLI dependency")
	}
	if !androidValuePresent(pkg.Agreements, "android-sdk-license") {
		return androidComponents{}, fmt.Errorf("Android requires the cataloged SDK license agreement")
	}
	values := map[string]string{}
	for _, expected := range pkg.Probe.Expected {
		if _, duplicate := values[expected.Name]; duplicate {
			return androidComponents{}, fmt.Errorf("duplicate Android component %s", expected.Name)
		}
		values[expected.Name] = expected.Value
	}
	required := []string{"build-tools", "command-line-tools", "command-line-tools-revision", "ndk", "platform-api", "platform-tools"}
	for _, name := range required {
		if values[name] == "" {
			return androidComponents{}, fmt.Errorf("Android component %s is not cataloged", name)
		}
	}
	components := androidComponents{
		buildTools:               values["build-tools"],
		commandLineTools:         values["command-line-tools"],
		commandLineToolsRevision: values["command-line-tools-revision"],
		ndk:                      values["ndk"],
		platformAPI:              values["platform-api"],
		platformTools:            values["platform-tools"],
	}
	var commandLineArtifact, platformToolsArtifact bool
	for _, id := range pkg.Artifacts {
		artifact, ok := p.Catalog.Artifacts[id]
		if !ok || artifact.Platform != platformID || artifact.ArchiveRootName == nil {
			continue
		}
		switch *artifact.ArchiveRootName {
		case "cmdline-tools":
			commandLineArtifact = artifact.Version == components.commandLineToolsRevision
		case "platform-tools":
			platformToolsArtifact = artifact.Version == components.platformTools
		}
	}
	if !commandLineArtifact || !platformToolsArtifact {
		return androidComponents{}, fmt.Errorf("Android component artifacts do not match the cataloged versions")
	}
	return components, nil
}

func androidValuePresent(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func requireAndroidExecutable(root *os.Root, name string, windows bool) error {
	file, err := directFile(root, name)
	if err != nil {
		return fmt.Errorf("Android SDK executable %s: %w", filepath.ToSlash(name), err)
	}
	defer file.Close()
	if windows {
		return nil
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("Android SDK executable is not executable: %s", filepath.ToSlash(name))
	}
	return nil
}

func readAndroidProperties(root *os.Root, name string) (map[string]string, error) {
	file, err := directFile(root, name)
	if err != nil {
		return nil, fmt.Errorf("Android SDK properties %s: %w", filepath.ToSlash(name), err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, androidPropertyLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > androidPropertyLimit {
		return nil, fmt.Errorf("Android SDK properties exceed %d bytes: %s", androidPropertyLimit, filepath.ToSlash(name))
	}
	values := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if _, duplicate := values[key]; duplicate {
			return nil, fmt.Errorf("Android SDK properties repeat %s: %s", key, filepath.ToSlash(name))
		}
		values[key] = value
	}
	return values, nil
}
