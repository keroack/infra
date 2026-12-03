package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/strategy"
)

const ConfigUsage = `Machine configuration and caches

Usage: keroack-provision config path|show|schema
       keroack-provision config get KEY
       keroack-provision config set [--scope user|system] KEY VALUE
       keroack-provision config set [--scope user|system] --unset KEY
       keroack-provision config validate [FILE]
       keroack-provision config init [--scope user|system]
       keroack-provision config apply [--check] (writes the tools' own files from the configuration: direnv's Bash and whitelist, the user's tmpfiles rules, the cache placement and cache cleanup units; --check names each that differs instead)
       keroack-provision cache env [--for host|container --runtime RUNNER [--container-root DIR]] [--format json|nul|sh]
       keroack-provision cache status [--format human|json] [--sizes [--size-time SECONDS]]
       keroack-provision cache retire [--repo DIR|PATTERN]... [--apply] [--format human|json]
       keroack-provision cache mirror show [--format human|json]
       show, get and cache accept --set KEY=VALUE (the flag layer); show and status accept --format human|json`

// ConfigFacts are the host facts the configuration's paths derive from.
func ConfigFacts(platformID string, checkouts ...string) config.Facts {
	facts := strategy.FactsFromEnvironment()
	cwd, _ := os.Getwd()
	out := config.Facts{
		Checkouts:     []string{cwd},
		Platform:      platformID,
		Home:          facts.Home,
		XDGConfigHome: facts.XDGConfigHome,
		XDGCacheHome:  facts.XDGCacheHome,
		LocalAppData:  facts.LocalAppData,
		ProgramData:   facts.ProgramData,
		Getenv:        os.Getenv,
	}
	for directory, err := filepath.EvalSymlinks(cwd); err == nil; directory = filepath.Dir(directory) {
		if _, err := os.Lstat(filepath.Join(directory, ".git")); !os.IsNotExist(err) {
			break
		}
		if filepath.Dir(directory) == directory {
			out.Checkouts = []string{}
			break
		}
	}
	for _, root := range checkouts {
		if root != "" {
			out.Checkouts = append(out.Checkouts, root)
		}
	}

	return out
}

// CacheLocations are the directories the engine itself names: the download cache
// KEROACK_DOWNLOAD_CACHE names, the Cargo home it publishes and its cache placement file.
func CacheLocations(platformID string) (config.Locations, error) {
	layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
	if err != nil {
		return config.Locations{}, err
	}
	locations := config.Locations{
		CargoHome:       filepath.Join(layout.State, "user-data", "cargo"),
		BillableLedgers: filepath.Join(layout.State, "billable"),
		Placement:       layout.Placement,
	}
	if os.Getenv("KEROACK_DOWNLOAD_CACHE") != "" {
		locations.Downloads = layout.Cache
	}
	return locations, nil
}

type configOptions struct {
	scope   config.Scope
	format  string
	target  string
	unset   bool
	runtime string
	// containerRoot places a container's mounts beneath one directory (Windows hosts).
	containerRoot string
	sets          []string
	operand       []string
	// repos name the repositories whose pins retirement keeps; apply runs its plan, and
	// sizeTime bounds each family's size walk in seconds.
	repos    []string
	apply    bool
	check    bool
	sizes    bool
	sizeTime int
}

func parseConfigOptions(args []string, allowed string) (configOptions, error) {
	options := configOptions{scope: config.ScopeUser, target: "host"}
	for i := 0; i < len(args); i++ {
		argument := args[i]
		name, value, inline := strings.Cut(argument, "=")
		if !strings.HasPrefix(argument, "--") {
			options.operand = append(options.operand, argument)
			continue
		}
		if !strings.Contains(" "+allowed+" ", " "+name+" ") {
			return configOptions{}, Error{Msg: "unknown option: " + name}
		}
		if name == "--unset" || name == "--apply" || name == "--sizes" || name == "--check" {
			if inline {
				return configOptions{}, Error{Msg: name + " takes no value"}
			}
			options.unset = options.unset || name == "--unset"
			options.apply = options.apply || name == "--apply"
			options.sizes = options.sizes || name == "--sizes"
			options.check = options.check || name == "--check"
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				return configOptions{}, Error{Msg: name + " requires a value"}
			}
			i++
			value = args[i]
		}
		switch name {
		case "--scope":
			if value != "user" && value != "system" {
				return configOptions{}, Error{Msg: "--scope is user or system"}
			}
			options.scope = config.Scope(value)
		case "--format":
			options.format = value
		case "--for":
			options.target = value
		case "--set":
			options.sets = append(options.sets, value)
		case "--runtime":
			options.runtime = value
		case "--container-root":
			options.containerRoot = value
		case "--repo":
			options.repos = append(options.repos, value)
		case "--size-time":
			seconds, err := strconv.Atoi(value)
			if err != nil || seconds <= 0 {
				return configOptions{}, Error{Msg: "--size-time takes whole seconds"}
			}
			options.sizeTime = seconds
		}
	}
	return options, nil
}

func writeJSON(stdout io.Writer, value any) error {
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	_, err := stdout.Write(output.Bytes())
	return err
}

func runConfig(args []string, stdout, stderr io.Writer, platformID, root string) (int, error) {
	if len(args) == 0 {
		return 1, Error{Msg: "config requires an operation"}
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, ConfigUsage)
		return 0, nil
	}
	operation, rest := args[0], args[1:]
	allowed := map[string]string{
		"path": "", "schema": "", "show": "--set --format", "get": "--set",
		"set": "--scope --unset", "validate": "", "init": "--scope", "apply": "--check",
	}[operation]
	if _, known := map[string]bool{"path": true, "schema": true, "show": true, "get": true, "set": true, "validate": true, "init": true, "apply": true}[operation]; !known {
		return 1, Error{Msg: "unknown config operation: " + operation}
	}
	options, err := parseConfigOptions(rest, allowed)
	if err != nil {
		return 1, err
	}
	if operation == "schema" {
		if len(options.operand) != 0 {
			return 1, Error{Msg: "schema takes no arguments"}
		}
		_, err := stdout.Write(config.SchemaJSON())
		return 0, err
	}
	facts := ConfigFacts(platformID, root)
	if operation == "validate" {
		if len(options.operand) > 1 {
			return 1, Error{Msg: "validate takes at most one file"}
		}
		if len(options.operand) == 1 {
			if err := config.ValidateFile(options.operand[0]); err != nil {
				return 1, err
			}
			fmt.Fprintf(stdout, "%s is valid\n", options.operand[0])
			return 0, nil
		}
	}
	cfg, err := config.Load(facts, options.sets)
	if err != nil {
		return 1, err
	}
	if operation == "set" || operation == "init" {
		cfg.Locations, err = CacheLocations(platformID)
		if err != nil {
			return 1, err
		}
	}
	switch operation {
	case "validate":
		for _, layer := range cfg.Layers {
			if layer.Path != "" {
				state := "absent"
				if layer.Exists {
					state = "valid"
				}
				fmt.Fprintf(stdout, "%s %s: %s\n", layer.Name, layer.Path, state)
			}
		}
		return 0, nil
	case "path":
		if len(options.operand) != 0 {
			return 1, Error{Msg: "path takes no arguments"}
		}
		return 0, writeJSON(stdout, map[string]string{"system": cfg.Paths.System, "user": cfg.Paths.User, "file": cfg.Paths.File})
	case "show":
		if len(options.operand) != 0 {
			return 1, Error{Msg: "show takes no arguments"}
		}
		if options.format == "json" {
			return 0, writeJSON(stdout, map[string]any{"schema": 1, "files": cfg.Layers[1:4], "values": cfg.Show()})
		}
		if options.format != "" && options.format != "human" {
			return 1, Error{Msg: "show accepts --format human|json"}
		}
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		for _, shown := range cfg.Show() {
			value, _, _ := cfg.Get(shown.Key)
			fmt.Fprintf(table, "%s\t%s\t%s\n", shown.Key, value.Literal(), shown.Source)
		}
		return 0, table.Flush()
	case "get":
		if len(options.operand) != 1 {
			return 1, Error{Msg: "get takes one key"}
		}
		value, _, err := cfg.Get(options.operand[0])
		if err != nil {
			return 1, err
		}
		fmt.Fprintln(stdout, value.Plain())
		return 0, nil
	case "set":
		var path string
		if options.unset {
			if len(options.operand) != 1 {
				return 1, Error{Msg: "set --unset takes one key"}
			}
			path, err = cfg.Unset(options.scope, options.operand[0])
		} else {
			if len(options.operand) != 2 {
				return 1, Error{Msg: "set takes a key and a value"}
			}
			var value config.Value
			value, err = cfg.Schema.Parse(options.operand[0], options.operand[1])
			if err == nil {
				path, err = cfg.Set(options.scope, options.operand[0], value)
			}
		}
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(stdout, "%s\n", path)
		if applied, err := config.Load(facts, options.sets); err != nil {
			return 1, err
		} else if _, err := applied.ApplyDirenv(); err != nil {
			return 1, err
		}
		return 0, nil
	case "apply":
		if len(options.operand) != 0 {
			return 1, Error{Msg: "apply takes no arguments"}
		}
		locations, err := CacheLocations(platformID)
		if err != nil {
			return 1, err
		}
		cfg.Checking = options.check
		stale := 0
		for _, apply := range []func() (string, error){cfg.ApplyDirenv, func() (string, error) { return cfg.ApplyTmpfiles(locations) },
			func() (string, error) { return cfg.ApplyPlacement(locations) }} {
			path, err := apply()
			if err != nil {
				return 1, err
			}
			if path != "" && options.check {
				fmt.Fprintf(stdout, "config: stale %s\n", path)
				stale = 1
			} else if path != "" {
				fmt.Fprintf(stdout, "wrote %s\n", path)
			}
		}
		if options.check && stale == 0 {
			fmt.Fprintln(stdout, "config: ok the files config apply writes")
		}
		if !cfg.UserSystemd() || root == "" {
			return stale, nil
		}
		tools, err := newCleanupTools(platformID, root)
		if err != nil {
			return 1, err
		}
		if options.check {
			ok, says := cleanupHealth(cfg, locations, tools, root)
			if !ok {
				fmt.Fprintln(stdout, "cleanup: stale "+says)
				return 1, nil
			}
			fmt.Fprintln(stdout, "cleanup: ok "+says)
			return stale, nil
		}
		if err != nil {
			return 1, err
		}
		service, timer, err := cleanupUnits(cfg, locations, tools)
		if err != nil {
			return 1, err
		}
		// Units another checkout of this Infra wrote are these: nothing to write or reload.
		if changed, err := installCleanup(tools, service, timer, stdout); err != nil || !changed {
			return exitCode(err), err
		}
		// A container or a session without the user's manager keeps the files for its next start.
		if err := enableCleanup(stdout); err != nil {
			fmt.Fprintf(stderr, "warning: the user's systemd did not take the cache cleanup (%v): run `systemctl --user daemon-reload && systemctl --user enable --now %s.timer systemd-tmpfiles-clean.timer`\n", err, cleanupUnit)
		}
		return 0, nil
	case "init":
		if len(options.operand) != 0 {
			return 1, Error{Msg: "init takes no arguments"}
		}
		path, created, err := cfg.Init(options.scope)
		if err != nil {
			return 1, err
		}
		if created {
			fmt.Fprintf(stdout, "wrote %s\n", path)
		} else {
			fmt.Fprintf(stdout, "kept %s\n", path)
		}
		return 0, nil
	}
	return 1, Error{Msg: "unknown config operation: " + operation}
}

func runCache(args []string, stdout io.Writer, platformID, catalogDigest, root string) (int, error) {
	if len(args) == 0 {
		return 1, Error{Msg: "cache requires an operation"}
	}
	operation, rest := args[0], args[1:]
	if operation == "mirror" {
		return runMirror(rest, stdout, platformID)
	}
	var allowed string
	switch operation {
	case "env":
		allowed = "--for --format --set --runtime --container-root"
	case "status":
		allowed = "--format --set --sizes --size-time"
	case "retire":
		allowed = "--format --set --repo --apply"
	default:
		return 1, Error{Msg: "unknown cache operation: " + operation}
	}
	options, err := parseConfigOptions(rest, allowed)
	if err != nil {
		return 1, err
	}
	if len(options.operand) != 0 {
		return 1, Error{Msg: operation + " takes no arguments"}
	}
	facts := ConfigFacts(platformID, root)
	cfg, err := config.Load(facts, options.sets)
	if err != nil {
		return 1, err
	}
	locations, err := CacheLocations(platformID)
	if err != nil {
		return 1, err
	}
	if operation == "retire" {
		return runRetire(cfg, locations, options, stdout, platformID, root)
	}
	target := options.target
	if operation == "status" {
		target = "host"
	}
	runtime := config.Runtime{Runner: options.runtime, Root: options.containerRoot}
	if len(catalogDigest) >= 16 {
		runtime.Catalog = catalogDigest
	}
	env, err := cfg.Env(target, locations, runtime)
	if err != nil {
		return 1, err
	}
	if operation == "status" {
		return 0, writeStatus(stdout, cfg, env, options)
	}
	switch options.format {
	case "", "json":
		return 0, writeJSON(stdout, env)
	case "nul":
		var output bytes.Buffer
		for _, record := range env.Records() {
			output.WriteString(record[0] + "\x00" + record[1] + "\x00")
		}
		for _, file := range env.Files {
			output.WriteString("WATCH_FILE\x00" + file + "\x00")
		}
		output.WriteString("DONE\x00\x00")
		_, err := stdout.Write(output.Bytes())
		return 0, err
	case "sh":
		var output bytes.Buffer
		for _, record := range env.Records() {
			fmt.Fprintf(&output, "export %s=%s\n", record[0], config.ShellQuote(record[1]))
		}
		_, err := stdout.Write(output.Bytes())
		return 0, err
	}
	return 1, Error{Msg: "cache env accepts --format json|nul|sh"}
}

// hostCache is the host's cache environment the configuration resolves from facts.
func hostCache(facts config.Facts, platformID string) (config.Environment, error) {
	cfg, err := config.Load(facts, nil)
	if err != nil {
		return config.Environment{}, err
	}
	locations, err := CacheLocations(platformID)
	if err != nil {
		return config.Environment{}, err
	}
	return cfg.Env("host", locations, config.Runtime{})
}

// addCacheEnvironment merges the host's cache variables into a package activation; a family
// variable replaces a package's (Cargo's home). It also watches the configuration files and
// the engine's own inputs, its catalog and executable, so a pin bump or a rebuild reloads. A
// configuration that fails to load turns the snapshot into a failure that still watches the
// configuration files, as a broken package state does.
func addCacheEnvironment(environment *engine.Environment, platformID, catalogPath string, checkouts ...string) {
	facts := ConfigFacts(platformID, checkouts...)
	if root, err := RepositoryRootFrom(filepath.Dir(catalogPath)); err == nil {
		facts.Checkouts = append(facts.Checkouts, root)
	}
	paths, pathErr := config.LayerPaths(facts)
	env, err := hostCache(facts, platformID)
	if err != nil {
		environment.Variables = map[string]string{}
		environment.Paths = nil
		environment.ManagedSccache = nil
		environment.Error = "configuration: " + err.Error()
		if pathErr == nil {
			for _, file := range []string{paths.System, paths.User, paths.File} {
				if file != "" {
					environment.WatchFiles = append(environment.WatchFiles, file)
				}
			}
		}
		return
	}
	if environment.Variables == nil {
		environment.Variables = map[string]string{}
	}
	for name, value := range env.Variables {
		environment.Variables[name] = value
	}
	environment.WatchFiles = append(environment.WatchFiles, env.Files...)
	inputs := []string{catalogPath}
	if executable, err := os.Executable(); err == nil {
		inputs = append(inputs, executable)
	}
	for _, input := range inputs {
		if filepath.IsAbs(input) {
			environment.WatchFiles = append(environment.WatchFiles, filepath.Clean(input))
		}
	}
}

// A familySize is how much a family's folder holds; complete says whether its walk finished.
type familySize struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Complete bool   `json:"complete"`
}

// writeStatus writes each family's place and owner and, with --sizes, its size; as JSON also each
// cache disk against cache.min-free and the cache cleanup's last run.
func writeStatus(stdout io.Writer, cfg *config.Config, env config.Environment, options configOptions) error {
	var sizes []familySize
	if options.sizes {
		walk := 30 * time.Second
		if options.sizeTime > 0 {
			walk = time.Duration(options.sizeTime) * time.Second
		}
		for _, family := range env.Families {
			bytes, complete := sizeOf(family.Path, time.Now().Add(walk))
			sizes = append(sizes, familySize{Name: family.Name, Path: family.Path, Bytes: bytes, Complete: complete})
		}
	}
	switch options.format {
	case "json":
		floor, _ := config.Bytes(cfg.String("cache.min-free"))
		return writeJSON(stdout, map[string]any{"schema": 1, "root": env.Root, "offline": env.Offline, "families": env.Families,
			"sizes": sizes, "min_free": cfg.String("cache.min-free"), "disks": freeSpace(env.Families, floor), "last_cleanup": lastCleanup()})
	case "", "human":
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintf(table, "family\tpath\tsize\tsource\towner\n")
		for i, family := range env.Families {
			size := "-"
			if i < len(sizes) {
				size = humanBytes(sizes[i].Bytes, sizes[i].Complete)
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", family.Name, family.Path, size, family.Source, family.Owner)
		}
		return table.Flush()
	}
	return Error{Msg: "status accepts --format human|json"}
}

// freeSpace is each family disk's free space against the floor; a family not created yet is
// measured at its nearest existing parent.
func freeSpace(families []config.Resolved, floor int64) []map[string]any {
	seen := map[string]bool{}
	disks := []map[string]any{}
	for _, family := range families {
		path := family.Path
		for {
			if _, err := os.Stat(path); err == nil || filepath.Dir(path) == path {
				break
			}
			path = filepath.Dir(path)
		}
		free, device, err := diskFree(path)
		if err != nil || seen[device] {
			continue
		}
		seen[device] = true
		disks = append(disks, map[string]any{"path": family.Path, "free": free, "below_floor": floor > 0 && free < floor})
	}
	return disks
}

// humanBytes writes a size in binary multiples; an incomplete walk reads as a lower bound.
func humanBytes(value int64, complete bool) string {
	prefix := ""
	if !complete {
		prefix = ">="
	}
	units := []string{"B", "K", "M", "G", "T"}
	size := float64(value)
	unit := 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%s%d%s", prefix, value, units[unit])
	}
	return fmt.Sprintf("%s%.1f%s", prefix, size, units[unit])
}
