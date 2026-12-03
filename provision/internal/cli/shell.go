package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/platform"
	"github.com/keroack/infra/provision/internal/project"
)

var (
	shellName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	forbiddenName = regexp.MustCompile(`^(PATH|WATCH_FILE|DONE|ERROR|HOME|SHELL|PWD|OLDPWD|IFS|ENV|BASH_ENV|CDPATH|GLOBIGNORE|PROMPT_COMMAND|SHELLOPTS|BASHOPTS|PS[0-9]|BASH_.*|LD_.*|DYLD_.*|DIRENV_.*)$`)
)

// writeShell writes the environment as a script that exports each variable over any value the
// shell inherited, so a stale one never outlives a pin. For direnv (`env --format direnv`) it
// names what to watch and puts the package directories at the head of PATH through direnv's own
// stdlib; with a project root it adds the root's Git metadata to the watches, PROJECT_VERSION
// from version.txt and the project's virtual environment. For a plain shell (`--format sh`) it
// exports PATH too, replacing the shell's, and fails with the environment. Either drops billable
// tests' opt-in, which belongs to the one command a grant names, never to a shell that held it.
func writeShell(stdout io.Writer, environment engine.Environment, format, root, infraRoot string) error {
	quote := config.ShellQuote
	var lines []string
	if format == "sh" && environment.Error != "" {
		return errors.New(environment.Error)
	}
	if format == "direnv" {
		watches := environment.WatchFiles
		if root != "" {
			watches = append(watches, filepath.Join(root, "version.txt"),
				filepath.Join(root, ".keroack", "project.toml"),
				filepath.Join(root, ".venv", "pyvenv.cfg"))
			watches = append(watches, gitWatches(root)...)
		}
		quoted := make([]string, 0, len(watches))
		for _, watch := range watches {
			quoted = append(quoted, quote(hostPath(watch, true)))
		}
		if len(quoted) > 0 {
			lines = append(lines, "watch_file "+strings.Join(quoted, " "))
		}
		if environment.Error != "" {
			lines = append(lines, "log_status "+quote("package defaults unavailable ("+environment.Error+") - run 'bash setup.sh development'"))
		}
	}
	names := make([]string, 0, len(environment.Variables))
	for name := range environment.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := environment.Variables[name]
		if !shellName.MatchString(name) || forbiddenName.MatchString(name) || strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("the environment names a variable a shell must not take: %s", name)
		}
		lines = append(lines, "export "+name+"="+quote(hostPath(value, false)))
	}
	lines = append(lines, "unset KEROACK_BILLABLE_TESTS")
	var directories []string
	for _, directory := range environment.Paths {
		directory = hostPath(directory, true)
		if !strings.HasPrefix(directory, "/") || strings.Contains(directory, ":") {
			return fmt.Errorf("the environment names a PATH entry a shell cannot take: %s", directory)
		}
		if !slices.Contains(directories, directory) {
			directories = append(directories, directory)
		}
	}
	if len(directories) > 0 {
		quoted := make([]string, len(directories))
		for index, directory := range directories {
			quoted[index] = quote(directory)
		}
		if format == "direnv" {
			lines = append(lines, "PATH_add "+strings.Join(quoted, " "))
		} else {
			lines = append(lines, "export PATH="+quote(strings.Join(directories, ":"))+`"${PATH:+:$PATH}"`)
		}
	}
	if format == "direnv" && root != "" {
		registryPath := ""
		if infraRoot != "" {
			registryPath = filepath.Join(infraRoot, "scaffold", "templates", "registry.toml")
		}
		lines = append(lines, projectLines(root, registryPath)...)
	}
	_, err := io.WriteString(stdout, strings.Join(lines, "\n")+"\n")
	return err
}

// projectLines are the project's version and virtual environment.
func projectLines(root, registryPath string) []string {
	quote := config.ShellQuote
	var lines []string
	version := filepath.Join(root, "version.txt")
	info, statErr := os.Lstat(version)
	switch {
	case statErr == nil && info.Mode().IsRegular():
		content, err := os.ReadFile(version)
		if err == nil {
			if parsed, parseErr := project.ParseVersionBytes(content); parseErr == nil {
				lines = append(lines, "export PROJECT_VERSION="+quote(parsed.Raw))
				break
			}
		}
		lines = append(lines, "unset PROJECT_VERSION",
			"log_status 'version.txt must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version - PROJECT_VERSION unset'")
	case errors.Is(statErr, os.ErrNotExist) && project.IsComponentOnlyRoot(root, registryPath):
		lines = append(lines, "unset PROJECT_VERSION")
	default:
		lines = append(lines, "unset PROJECT_VERSION",
			"log_status 'version.txt must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version - PROJECT_VERSION unset'")
	}
	venv := filepath.Join(root, ".venv")
	for _, bin := range []string{"bin", "Scripts"} {
		for _, python := range []string{"python", "python.exe"} {
			if info, err := os.Stat(filepath.Join(venv, bin, python)); err == nil && info.Mode().IsRegular() {
				return append(lines, "export VIRTUAL_ENV="+quote(hostPath(venv, false)),
					"PATH_add "+quote(hostPath(filepath.Join(venv, bin), true)))
			}
		}
	}
	return append(lines, "log_status \"no .venv yet - run 'bash setup.sh development'\"")
}

// gitWatches is the Git metadata that moves when a checkout switches commits or its
// configuration changes, read with no ambient Git configuration. Not the index or the branch,
// which every commit moves: the environment reads neither, and its own inputs (version.txt, the
// virtual environment, the engine and its catalog) are watched themselves.
func gitWatches(repository string) []string {
	if _, err := os.Lstat(filepath.Join(repository, ".git")); err != nil {
		return nil
	}
	run := func(args ...string) []string {
		command := exec.Command("git", append([]string{"-c", "core.fsmonitor=false", "-C", repository}, args...)...)
		command.Env = []string{"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull, "PATH=" + os.Getenv("PATH")}
		if key := processPolicy.CommandEnvironmentKey; key != "" {
			command.Env = append(command.Env, key+"="+os.Getenv(key))
		}
		output, err := command.Output()
		if err != nil {
			return nil
		}
		return strings.Fields(strings.TrimSpace(string(output)))
	}
	return run("rev-parse", "--path-format=absolute", "--git-path", "HEAD", "--git-path", "packed-refs",
		"--git-path", "config", "--git-path", "config.worktree", "--git-path", "info/attributes")
}

// hostPath spells a Windows path as Git Bash takes it: POSIX for PATH and watches (/c/...),
// mixed for tools (C:/...). Anything else, and every value elsewhere, stays as it is.
func hostPath(value string, posix bool) string { return hostPathOn(runtime.GOOS, value, posix) }

var processPolicy, _ = platform.ForNativeOS(runtime.GOOS)

func hostPathOn(goos, value string, posix bool) string {
	policy, err := platform.ForNativeOS(goos)
	if err != nil {
		return value
	}
	return policy.ShellPath(value, posix)
}
