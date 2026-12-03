package strategy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
)

func (p *Production) managedIdentityReady(pkg catalog.Package, platformID, root string) bool {
	expected := map[string]string{}
	for _, item := range pkg.Probe.Expected {
		expected[item.Name] = item.Value
	}
	switch pkg.Probe.Kind {
	case "flutter-sdk":
		body, err := managedMetadata(root, "bin/cache/flutter.version.json")
		if err != nil {
			return false
		}
		var version struct {
			Framework string `json:"frameworkVersion"`
			Dart      string `json:"dartSdkVersion"`
		}
		if json.Unmarshal(body, &version) != nil || version.Framework != expected["flutter-version"] || version.Dart != expected["dart-version"] {
			return false
		}
		dart, err := managedMetadata(root, "bin/cache/dart-sdk/version")
		if err != nil || strings.TrimSpace(string(dart)) != expected["dart-version"] {
			return false
		}
		name := "bin/cache/dart-sdk/bin/dart"
		if strings.HasPrefix(platformID, "windows-") {
			name += ".exe"
		}
		return presentExecutable(filepath.Join(root, filepath.FromSlash(name)), root)
	case "jdk":
		body, err := managedMetadata(root, "release")
		if err != nil {
			return false
		}
		properties := map[string]string{}
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSuffix(line, "\r")
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			if _, duplicate := properties[key]; duplicate {
				return false
			}
			properties[key] = strings.Trim(value, `"`)
		}
		// The catalog names a JDK by its version and build; a vendor may add JEP 223's optional
		// tag, as Temurin's LTS builds do with -LTS.
		runtime, _, _ := strings.Cut(properties["JAVA_RUNTIME_VERSION"], "-")
		return runtime == expected["jdk-version"] && strings.Split(properties["JAVA_VERSION"], ".")[0] == expected["java-specification"]
	case "command-version":
		version := expected["version"]
		if version == "" {
			version = packageVersion(pkg, platformID)
		}
		if version == "" {
			return false
		}
		if pkg.ID == "go" {
			body, err := managedMetadata(root, "VERSION")
			line, _, _ := strings.Cut(string(body), "\n")
			return err == nil && strings.TrimSpace(line) == "go"+version
		}
		artifact, err := p.artifactFor(pkg, platformID)
		if err != nil {
			return false
		}
		name := pkg.Probe.Executable
		if artifact.InstalledExecutable != nil {
			name = *artifact.InstalledExecutable
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if !presentExecutable(path, root) {
			return false
		}
		if pkg.ID == "chrome" && strings.HasPrefix(platformID, "windows-") {
			actual, err := executableFileVersion(path)
			return err == nil && actual == version
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, runErr := p.RunProbe(ctx, path, []string{"--version"})
		return runErr == nil && result.ExitCode == 0 && managedVersionMatches(pkg.ID, version, result.Stdout)
	case "android-sdk", "docker-readiness", "file-identity", "kubectl-kustomize", "native-prerequisites", "package-manager":
		return true
	default:
		return false
	}
}

func (p *Production) managedRuntimeReady(pkg catalog.Package, platformID string, roots map[string]string, root string) bool {
	if !p.managedIdentityReady(pkg, platformID, root) {
		return false
	}
	if pkg.Probe.Kind != "file-identity" || pkg.Strategy != "native-manager" {
		return true
	}
	if !p.nativeComponentsReady(pkg, platformID, roots) {
		return false
	}
	expected := map[string]string{}
	for _, item := range pkg.Probe.Expected {
		expected[item.Name] = item.Value
	}
	switch pkg.ID {
	case "rust":
		return p.rustIdentityReady(pkg, platformID, roots, expected)
	default:
		return false
	}
}

func (p *Production) nativeComponentsReady(pkg catalog.Package, platformID string, roots map[string]string) bool {
	version := packageVersion(pkg, platformID)
	for _, component := range pkg.PlatformBindings[platformID].NativeComponents {
		componentPkg := pkg
		componentPkg.RootUnit = &component.RootUnit
		root, err := p.Layout.packageRoot(p.Catalog, componentPkg, platformID, roots)
		if err != nil {
			return false
		}
		expand := strings.NewReplacer("{version}", version, "{target}", stringValue(component.ManagerTarget))
		for _, name := range component.CriticalPaths {
			if !presentManagedFile(filepath.Join(root, filepath.FromSlash(expand.Replace(name))), root, false) {
				return false
			}
		}
		if component.Executable != nil {
			path := filepath.Join(root, filepath.FromSlash(expand.Replace(*component.Executable)))
			if !presentExecutable(path, root) {
				return false
			}
		}
	}
	return true
}

func (p *Production) rustIdentityReady(pkg catalog.Package, platformID string, roots map[string]string, expected map[string]string) bool {
	paths := map[string]string{}
	homes := map[string]string{}
	version := packageVersion(pkg, platformID)
	for _, component := range pkg.PlatformBindings[platformID].NativeComponents {
		if component.Executable == nil || (component.ID != "rust-toolchain" && component.ID != "rustup-proxies") {
			continue
		}
		componentPkg := pkg
		componentPkg.RootUnit = &component.RootUnit
		root, err := p.Layout.packageRoot(p.Catalog, componentPkg, platformID, roots)
		if err != nil {
			return false
		}
		expand := strings.NewReplacer("{version}", version, "{target}", stringValue(component.ManagerTarget))
		paths[component.ID] = filepath.Join(root, filepath.FromSlash(expand.Replace(*component.Executable)))
		homes[component.ID] = root
	}
	toolchain, err := p.rustToolchainRoot(pkg, platformID, roots)
	if err != nil || homes["rustup-proxies"] == "" || homes["rust-toolchain"] == "" {
		return false
	}
	env := []string{"CARGO_HOME=" + homes["rustup-proxies"], "RUSTUP_HOME=" + homes["rust-toolchain"], "RUSTUP_TOOLCHAIN=" + toolchain}
	return p.managedExactVersion(paths["rust-toolchain"], []string{"--version"}, env, expected["rust-version"], func(output string) bool {
		fields := strings.Fields(strings.TrimSpace(output))
		return len(fields) >= 2 && fields[0] == "rustc" && fields[1] == expected["rust-version"]
	}) && p.managedExactVersion(paths["rustup-proxies"], []string{"--version"}, env, expected["rustup-version"], func(output string) bool {
		fields := strings.Fields(strings.TrimSpace(output))
		return len(fields) >= 2 && fields[0] == "rustup" && fields[1] == expected["rustup-version"]
	})
}

func (p *Production) managedExactVersion(executable string, args, env []string, version string, matches func(string) bool) bool {
	if executable == "" || version == "" || p.RunEnvironment == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := p.RunEnvironment(ctx, executable, args, env)
	return err == nil && result.ExitCode == 0 && matches(result.Stdout)
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func managedMetadata(root, name string) ([]byte, error) {
	directory, err := physicalDirectory(root, false)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	file, err := directFile(directory, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil || len(body) > 65536 {
		return nil, fmt.Errorf("invalid managed metadata: %s", name)
	}
	return body, nil
}

func managedVersionMatches(id, version, output string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	fields := strings.Fields(line)
	switch id {
	case "act", "gitleaks":
		return len(fields) == 3 && fields[0] == id && fields[1] == "version" && fields[2] == version
	case "gh":
		return len(fields) >= 3 && fields[0] == "gh" && fields[1] == "version" && fields[2] == version
	case "golangci-lint":
		return len(fields) >= 4 && fields[0] == id && fields[1] == "has" && fields[2] == "version" && fields[3] == version
	case "ripgrep":
		return len(fields) >= 2 && fields[0] == "ripgrep" && fields[1] == version
	case "chrome":
		return line == "Google Chrome for Testing "+version || line == "Google Chrome "+version || line == "Chromium "+version
	case "node":
		return line == "v"+version
	case "dart":
		return len(fields) >= 4 && fields[0] == "Dart" && fields[1] == "SDK" && fields[2] == "version:" && fields[3] == version
	case "powershell":
		return strings.TrimSpace(output) == "PowerShell "+version
	default:
		return false
	}
}
