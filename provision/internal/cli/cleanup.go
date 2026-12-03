package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/strategy"
)

// The machine's cache cleanup: a systemd user service, and the timer that starts it as often as
// cache.gc-every says, which run each family's own cleanup (config.Families). config apply
// writes them, and config apply --check says whether the installed ones still run the cleanup.
// Only Linux has them so far.
const cleanupUnit = "keroack-cache-cleanup"

// systemPath is what follows the managed tools on the cleanup's PATH: systemd's own default.
const systemPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// packageActivation is this engine's package environment (env --format json) for the Infra
// checkout at root, which the engine no longer sits in.
var packageActivation = func(executable, root string) ([]byte, error) {
	arguments := []string{"env", "--format", "json"}
	if root != "" {
		arguments = append([]string{"--infra", root}, arguments...)
	}
	return exec.Command(executable, arguments...).Output()
}

// unitDirectory is where the user's systemd reads the user's own units.
func unitDirectory() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "systemd", "user")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user")
}

// cleanupTools finds what the cleanup service runs: the managed tools this engine's package
// activation publishes, then the host's on systemd's own PATH, the versions the Infra checkout's uv.lock pins, and this engine's copy
// with that checkout's catalog, published beneath its state, so that the service outlives the
// checkout and every checkout of one Infra renders the same units.
type cleanupTools struct {
	copy      strategy.ProvisionerCopy
	paths     []string
	variables map[string]string
	locked    map[string]string
}

func newCleanupTools(platformID, infra string) (cleanupTools, error) {
	tools := cleanupTools{locked: map[string]string{}}
	if infra == "" {
		return tools, Error{Msg: "the cache cleanup runs the provisioner an Infra checkout serves"}
	}
	executable, err := os.Executable()
	if err != nil {
		return tools, err
	}
	layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
	if err != nil {
		return tools, err
	}
	tools.copy, err = strategy.NewProvisionerCopy(layout.State, executable, filepath.Join(infra, "provision", "catalog.json"))
	if err != nil {
		return tools, err
	}
	tools.paths, tools.variables = packageEnvironment(infra)
	tools.paths = append(tools.paths, filepath.SplitList(systemPath)...)
	var lock struct {
		Package []struct{ Name, Version string } `toml:"package"`
	}
	if _, err := toml.DecodeFile(filepath.Join(infra, "uv.lock"), &lock); err == nil {
		for _, pkg := range lock.Package {
			tools.locked[pkg.Name] = pkg.Version
		}
	}
	return tools, nil
}

func (t cleanupTools) Executable(name string) string {
	for _, directory := range t.paths {
		if path, err := exec.LookPath(filepath.Join(directory, name)); err == nil {
			return path
		}
	}
	return ""
}

func (t cleanupTools) Locked(name string) string { return t.locked[name] }

func (t cleanupTools) Provisioner(arguments ...string) []string {
	return slices.Concat([]string{t.copy.Engine, "--infra", t.copy.Root}, arguments)
}

// cleanupUnits are the service and timer that run, every cache.gc-every, each family's own
// cleanup through tools. The service
// carries the families' variables and the managed tools' PATH, since units run outside direnv,
// and each command may fail without stopping the next.
func cleanupUnits(cfg *config.Config, locations config.Locations, tools cleanupTools) (string, string, error) {
	every := cfg.String("cache.gc-every")
	interval, err := config.Duration(every)
	if err != nil || interval == 0 {
		return "", "", Error{Msg: "cache.gc-every must be an interval"}
	}
	commands := config.CleanupCommands(tools)
	env, err := cfg.Env("host", locations, config.Runtime{})
	if err != nil {
		return "", "", err
	}
	variables := map[string]string{}
	for name, value := range tools.variables {
		variables[name] = value
	}
	for name, value := range env.Variables {
		variables[name] = value
	}
	variables["PATH"] = strings.Join(tools.paths, string(os.PathListSeparator))
	var service strings.Builder
	service.WriteString("[Unit]\nDescription=Keroack cache cleanup: each tool's own and the provisioner's retirement\n\n" +
		"[Service]\nType=oneshot\nNice=10\nIOSchedulingClass=idle\n")
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		service.WriteString("Environment=" + systemdEnvironment(name+"="+variables[name]) + "\n")
	}
	for _, command := range commands {
		quoted := make([]string, len(command))
		for i, word := range command {
			quoted[i] = systemdQuote(word)
		}
		service.WriteString("ExecStart=-" + strings.Join(quoted, " ") + "\n")
	}
	timer := fmt.Sprintf("[Unit]\nDescription=Run Keroack's cache cleanup every %s\n\n[Timer]\nOnBootSec=15min\nOnUnitActiveSec=%ds\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n",
		every, int64(interval.Seconds()))
	return service.String(), timer, nil
}

// installCleanup publishes the provisioner copy the units run, writes each unit that differs
// from the installed one, then removes the copies no unit runs any more. It says whether anything changed, naming each file it wrote or removed on out.
func installCleanup(tools cleanupTools, service, timer string, out io.Writer) (bool, error) {
	if err := tools.copy.Publish(); err != nil {
		return false, err
	}
	written, err := writeCleanupUnits(unitDirectory(), service, timer)
	for _, path := range written {
		fmt.Fprintf(out, "wrote %s\n", path)
	}
	changed := len(written) > 0
	if err == nil && changed {
		err = tools.copy.RemoveOthers()
	}
	return changed, err
}

// exitCode is a command's status for err.
func exitCode(err error) int {
	if err != nil {
		return 1
	}
	return 0
}

// writeCleanupUnits writes each of the cleanup's units that differs from the installed one,
// returning the files it wrote.
func writeCleanupUnits(directory, service, timer string) (written []string, err error) {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, err
	}
	for _, unit := range [][2]string{{cleanupUnit + ".service", service}, {cleanupUnit + ".timer", timer}} {
		path := filepath.Join(directory, unit[0])
		if installed, err := os.ReadFile(path); err == nil && string(installed) == unit[1] {
			continue
		}
		if err := os.WriteFile(path, []byte(unit[1]), 0o644); err != nil {
			return written, err
		}
		written = append(written, path)
	}
	return written, nil
}

// enableCleanup has the user's manager load the cleanup's units and start its timer, and
// systemd-tmpfiles' own, which ages what the user's tmpfiles rules name.
func enableCleanup(stdout io.Writer) error {
	if err := systemctlErr(stdout, "daemon-reload"); err != nil {
		return err
	}
	return systemctlErr(stdout, "enable", "--now", cleanupUnit+".timer", "systemd-tmpfiles-clean.timer")
}

// packageEnvironment is this engine's package environment for the Infra checkout at root: its PATH
// entries and variables, or none where the engine cannot say.
func packageEnvironment(root string) ([]string, map[string]string) {
	var published struct {
		Paths     []string          `json:"paths"`
		Variables map[string]string `json:"variables"`
	}
	if executable, err := os.Executable(); err == nil {
		if output, err := packageActivation(executable, root); err == nil {
			_ = json.Unmarshal(output, &published)
		}
	}
	return published.Paths, published.Variables
}

// cleanupHealth says whether the installed units still run the cleanup. Units naming this Infra's
// provisioner copy must match what it writes now; units naming a copy another Infra published,
// which config apply replaced it with, still run while that copy is there. Any other are stale.
// The answer names the command that repairs them.
func cleanupHealth(cfg *config.Config, locations config.Locations, tools cleanupTools, infra string) (bool, string) {
	directory := unitDirectory()
	service, _ := os.ReadFile(filepath.Join(directory, cleanupUnit+".service"))
	timer, _ := os.ReadFile(filepath.Join(directory, cleanupUnit+".timer"))
	if len(service) == 0 && len(timer) == 0 {
		return true, "the cleanup's units are not installed"
	}
	repair := "run `bash " + config.ShellQuote(filepath.Join(infra, "provision", "packages.sh")) + " config apply`"
	var command []string
	for line := range strings.SplitSeq(string(service), "\n") {
		if rest, found := strings.CutPrefix(line, "ExecStart=-"); found {
			if words := systemdWords(rest); slices.Equal(words[min(1, len(words)):], []string{"--infra", filepath.Dir(words[0]), "cache", "retire", "--apply"}) {
				command = words
			}
		}
	}
	if command == nil {
		return false, "the cleanup's units run no provisioner's retirement: " + repair
	}
	wantService, wantTimer, err := cleanupUnits(cfg, locations, tools)
	if err != nil {
		return false, "this Infra renders no cleanup (" + err.Error() + "): " + repair
	}
	if command[0] == tools.copy.Engine {
		if string(service) != wantService || string(timer) != wantTimer {
			return false, "the cleanup's units differ from what this Infra writes: " + repair
		}
		return true, "the cleanup's units are current"
	}
	if filepath.Dir(filepath.Dir(command[0])) == filepath.Dir(filepath.Dir(tools.copy.Engine)) {
		if info, err := os.Stat(command[0]); err == nil && info.Mode().IsRegular() {
			return true, "the cleanup's units run the provisioner another Infra published at " + filepath.Dir(command[0])
		}
		return false, fmt.Sprintf("the cleanup's units run %s, which is gone: %s", command[0], repair)
	}
	return false, fmt.Sprintf("the cleanup's units run %q, not a published provisioner: %s", strings.Join(command, " "), repair)
}

// lastCleanup is the cache cleanup's last run as the user's systemd reports it: when its service
// last exited and its result, or nil where systemd has no run or does not answer.
func lastCleanup() any {
	shown, err := exec.Command("systemctl", "--user", "show", cleanupUnit+".service", "--property=Result,ExecMainExitTimestamp", "--timestamp=unix").Output()
	if err != nil {
		return nil
	}
	properties := map[string]string{}
	for line := range strings.SplitSeq(string(shown), "\n") {
		if name, value, found := strings.Cut(line, "="); found {
			properties[name] = value
		}
	}
	seconds, err := strconv.ParseInt(strings.TrimPrefix(properties["ExecMainExitTimestamp"], "@"), 10, 64)
	if err != nil || seconds <= 0 {
		return nil
	}
	return map[string]string{"at": time.Unix(seconds, 0).UTC().Format(time.RFC3339), "result": properties["Result"]}
}

// systemdWords splits an ExecStart command into the words systemdQuote wrote.
func systemdWords(line string) []string {
	words := []string{}
	var word strings.Builder
	quoted, inWord := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quoted && c == '\\' && i+1 < len(line):
			i++
			word.WriteByte(line[i])
		case quoted && (c == '$' || c == '%') && i+1 < len(line) && line[i+1] == c:
			i++
			word.WriteByte(c)
		case c == '"':
			quoted, inWord = !quoted, true
		case !quoted && (c == ' ' || c == '\t'):
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// systemdQuote quotes a word for an ExecStart line.
func systemdQuote(word string) string {
	if word != "" && !strings.ContainsAny(word, " \t\"'\\$%;") {
		return word
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`, `%`, `%%`).Replace(word) + `"`
}

// systemdEnvironment quotes an assignment for an Environment line, where only specifiers expand.
func systemdEnvironment(assignment string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(assignment) + `"`
}

func systemctlErr(stdout io.Writer, words ...string) error {
	command := exec.Command("systemctl", append([]string{"--user"}, words...)...)
	command.Stdout, command.Stderr = stdout, os.Stderr
	return command.Run()
}
