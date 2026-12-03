package strategy

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
)

var bashVersionPattern = regexp.MustCompile(`(?m)^GNU bash, version ([0-9]+)\.[0-9]+`)
var gitVersionPattern = regexp.MustCompile(`\Agit version [0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[ .+-][0-9A-Za-z().-]+)*\s*\z`)

func (p *Production) macosGNUPaths(binding catalog.PlatformBinding) ([]string, error) {
	return p.macosGNUPathsUsing(binding, p.Run)
}

func (p *Production) macosGNUPathsUsing(binding catalog.PlatformBinding, run func(string, []string, []string) (CommandResult, error)) ([]string, error) {
	brew, err := p.LookPath("brew")
	if err != nil {
		return nil, fmt.Errorf("Homebrew is unavailable")
	}
	var paths []string
	for _, formula := range binding.InstallIDs {
		result, err := run(brew, []string{"--prefix", formula}, []string{"NONINTERACTIVE=1", "HOMEBREW_NO_AUTO_UPDATE=1"})
		prefix := strings.TrimSpace(result.Stdout)
		if err != nil || result.ExitCode != 0 || !filepath.IsAbs(prefix) || strings.ContainsAny(prefix, "\r\n") {
			return nil, fmt.Errorf("Homebrew prefix unavailable for %s", formula)
		}
		relative := "bin"
		switch formula {
		case "coreutils", "findutils", "gnu-sed", "grep":
			relative = filepath.Join("libexec", "gnubin")
		}
		directory, err := filepath.EvalSymlinks(filepath.Join(prefix, relative))
		if err != nil {
			return nil, fmt.Errorf("Homebrew command directory unavailable for %s", formula)
		}
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("Homebrew command directory is invalid for %s", formula)
		}
		paths = append(paths, directory)
	}
	return paths, nil
}

func (p *Production) nativeCommandsReady(pkg catalog.Package, platformID string) (bool, error) {
	binding := pkg.PlatformBindings[platformID]
	if err := activationRuntimeError(binding.EnvironmentActivation); err != nil {
		return false, err
	}
	if len(binding.CommandProbes) == 0 {
		return false, nil
	}
	var paths []string
	if binding.EnvironmentActivation == "macos-gnu-toolchain" {
		var err error
		paths, err = p.macosGNUPaths(binding)
		if err != nil {
			return false, nil
		}
	}
	for _, probe := range binding.CommandProbes {
		if probe.Invocation != "version-flag" {
			return false, nil
		}
		var executable string
		if len(paths) > 0 {
			for _, directory := range paths {
				candidate := filepath.Join(directory, probe.Executable)
				info, err := os.Stat(candidate)
				if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
					executable = candidate
					break
				}
			}
		} else {
			var err error
			executable, err = p.LookPath(probe.Executable)
			if err != nil {
				return false, nil
			}
		}
		if executable == "" {
			return false, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		result, err := p.RunProbe(ctx, executable, []string{"--version"})
		cancel()
		if err != nil {
			return false, fmt.Errorf("native command probe failed for %s: %w", probe.Executable, err)
		}
		if result.ExitCode != 0 || !nativeVersionMatches(probe.Parser, result.Stdout) {
			return false, nil
		}
	}
	return true, nil
}

func nativeVersionMatches(parser, output string) bool {
	switch parser {
	case "bash-version":
		match := bashVersionPattern.FindStringSubmatch(output)
		if len(match) != 2 {
			return false
		}
		major, err := strconv.Atoi(match[1])
		return err == nil && major >= 5
	case "git-version":
		return gitVersionPattern.MatchString(output)
	case "gnu-version":
		return strings.Contains(strings.SplitN(output, "\n", 2)[0], "GNU")
	default:
		return false
	}
}
