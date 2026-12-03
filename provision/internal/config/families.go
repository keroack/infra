package config

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/platform"
)

// A family is one tool's cache, set through the tool's own variables and cleaned by the
// tool's own mechanism where it has one.
type Family struct {
	Name    string
	Shared  string
	Cleanup Cleanup
	// folder names the family's directory beneath the root when it is not the family's name.
	folder string
	// variables maps the family's directory, and its own settings (Cargo's clean-every), to the
	// tool's own variables. A family the environment does not carry yet has none.
	variables func(directory string, setting func(name string) string) map[string]string
}

var Families = []Family{
	{Name: "downloads", Shared: "repositories, host and containers", Cleanup: Aged{}, folder: "infra",
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"KEROACK_DOWNLOAD_CACHE": d}
		}},
	{Name: "toolchains", Shared: "repositories on one catalog", Cleanup: Provisioned{"cache", "retire", "--apply"}},
	{Name: "uv", Shared: "repositories, host and containers", Cleanup: ToolCommand{"uv", "cache", "prune"},
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"UV_CACHE_DIR": d} }},
	{Name: "pub", Shared: "repositories, host and containers", Cleanup: ToolCommand{"dart", "pub", "cache", "gc", "--force"},
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"PUB_CACHE": d} }},
	// The host's pre-commit gc never sees a container runtime's home, which retirement removes whole.
	{Name: "pre-commit", Shared: "repositories on one runtime", Cleanup: Each{LockedCommand{"pre-commit", "gc"}, Provisioned{"cache", "retire", "--apply"}},
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"PRE_COMMIT_HOME": d}
		}},
	// ruff keys its entries by project, so one cache serves every checkout, outside each; mypy
	// keys its cache by module name alone and keeps its own in each project.
	{Name: "ruff", Shared: "repositories, host and containers", Cleanup: Aged{},
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"RUFF_CACHE_DIR": d} }},
	{Name: "cargo", Shared: "repositories, host and containers", Cleanup: Own("Cargo's global-cache GC"),
		variables: func(d string, setting func(string) string) map[string]string {
			return map[string]string{"CARGO_HOME": d, "CARGO_CACHE_AUTO_CLEAN_FREQUENCY": cargoFrequency(setting("clean-every"))}
		}},
	// Cargo keeps its intermediates in each workspace's own build directory, target/ by
	// default, so a fixed checkout keeps them warm and a removed one takes them along; what
	// builds per checkout path kept here ages out by access time.
	{Name: "cargo-build", Shared: "none: legacy per-path build directories", Cleanup: Aged{}},
	{Name: "sccache", Shared: "repositories, host and containers", Cleanup: Own("sccache's own size cap"),
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"SCCACHE_DIR": d} }},
	{Name: "go-mod", Shared: "repositories, host and containers", Cleanup: Own("kept whole: setup.sh doctor reports its size"),
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"GOMODCACHE": d} }},
	{Name: "go-build", Shared: "repositories, host and containers", Cleanup: Own("Go's own trimming"),
		variables: func(d string, _ func(string) string) map[string]string { return map[string]string{"GOCACHE": d} }},
	{Name: "gradle", Shared: "repositories, host and containers", Cleanup: Own("Gradle's own cleanup"),
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"GRADLE_USER_HOME": d}
		}},
	{Name: "npm", Shared: "repositories, host and containers", Cleanup: ToolCommand{"npm", "cache", "verify"},
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"npm_config_cache": d}
		}},
	// Infra's test-impact maps, <project id>/<tree>/map-<schema>.json, which selections read and lanes,
	// in their containers too, merge into.
	{Name: "impact", Shared: "checkouts of one project", Cleanup: Aged{},
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"KEROACK_CACHE_IMPACT_PATH": d}
		}},
	// Retirement removes act's state of a repository that is gone. act's images are Docker's: a
	// scope's superseded prerequisites image dangles, and Docker's own prune removes the dangling
	// images act's family labels, never another's.
	{Name: "act", Shared: "act runs (actions); one repository (cache servers)", Cleanup: Each{Provisioned{"cache", "retire", "--apply"},
		ToolCommand{"docker", "image", "prune", "--force", "--filter", "label=io.keroack.cache.family=act"}}},
	// Python mirrors each source directory beneath its bytecode prefix; this one replaces the
	// prefix a managed Python publishes.
	{Name: "generated", Shared: "per runtime", Cleanup: Aged{},
		variables: func(d string, _ func(string) string) map[string]string {
			return map[string]string{"PYTHONPYCACHEPREFIX": d + "/python-bytecode"}
		}},
}

// Locations are the directories the engine names, which families default to where the design
// keeps them: the download cache KEROACK_DOWNLOAD_CACHE names and Cargo's home.
type Locations struct {
	Downloads string
	CargoHome string
	// BillableLedgers holds each budgeted run's ledger, the one its caller names.
	BillableLedgers string
	// Placement is the cache placement file config apply writes and the bootstrap reads.
	Placement string
}

type Resolved struct {
	Name      string            `json:"name"`
	Path      string            `json:"path"`
	Source    string            `json:"source"`
	Shared    string            `json:"shared"`
	Owner     string            `json:"owner"`
	Variables map[string]string `json:"variables,omitempty"`
}

type Mount struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// Runtime keys what a container keeps apart from the host: Runner names its image, whose
// interpreters pre-commit's hook environments embed, and Catalog the pins its toolchains
// come from, so containers on different catalogs never replace each other's packages.
type Runtime struct {
	Runner  string
	Catalog string
	// Root, when set, places each mount beneath it rather than at the host's own path: a
	// Windows host's paths cannot name a Linux container's.
	Root string
}

var runtimeKey = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,127}$`)

type Environment struct {
	Schema    int               `json:"schema"`
	For       string            `json:"for"`
	Root      string            `json:"root"`
	Offline   bool              `json:"offline"`
	Families  []Resolved        `json:"families"`
	Variables map[string]string `json:"variables"`
	Mounts    []Mount           `json:"mounts,omitempty"`
	Files     []string          `json:"files"`
	// BillableLedgers is where a caller names a budgeted run's ledger, which a container reaches
	// at its own path.
	BillableLedgers string `json:"billable_ledgers,omitempty"`
}

// Root is the cache root: cache.root, else the platform's default.
func (c *Config) Root() (string, error) {
	root := c.String("cache.root")
	if root == "" {
		var err error
		root, err = DefaultRoot(c.Facts)
		if err != nil {
			return "", err
		}
	}
	if !absolute(c.Facts.Platform, root) {
		return "", fmt.Errorf("cache.root must be an absolute path")
	}
	if err := c.admitCachePaths(root); err != nil {
		return "", err
	}
	return root, nil
}

// Engines is the engines' folder, where the trampoline builds them: KEROACK_ENGINE_CACHE, else
// the root's engine.
func (c *Config) Engines() (string, error) {
	if engines := c.Facts.env("KEROACK_ENGINE_CACHE"); engines != "" {
		return engines, nil
	}
	root, err := c.Root()
	return join(c.Facts.Platform, root, "engine"), err
}

// Family resolves one family's directory: its configured path, else the engine's location
// for downloads and Cargo, else its folder beneath the root.
func (c *Config) Family(family Family, locations Locations) (Resolved, error) {
	key := "cache." + family.Name
	path, source, _ := c.Get(key + ".path")
	resolved := Resolved{Name: family.Name, Path: path.Text, Source: source, Shared: family.Shared, Owner: family.Cleanup.Owner()}
	if resolved.Path == "" {
		switch {
		case family.Name == "downloads" && locations.Downloads != "":
			resolved.Path = locations.Downloads
		case family.Name == "cargo" && locations.CargoHome != "":
			resolved.Path = locations.CargoHome
		default:
			root, err := c.Root()
			if err != nil {
				return Resolved{}, err
			}
			resolved.Path = join(c.Facts.Platform, root, cmp.Or(family.folder, family.Name))
		}
	}
	if !absolute(c.Facts.Platform, resolved.Path) {
		return Resolved{}, fmt.Errorf("%s.path must be an absolute path", key)
	}
	if err := c.admitCachePaths(resolved.Path); err != nil {
		return Resolved{}, err
	}
	if family.variables != nil {
		resolved.Variables = family.variables(resolved.Path, func(name string) string { return c.String(key + "." + name) })
		for _, value := range resolved.Variables {
			if absolute(c.Facts.Platform, value) {
				if err := c.admitCachePaths(value); err != nil {
					return Resolved{}, err
				}
			}
		}
	}
	return resolved, nil
}

// cargoFrequency spells an interval such as 1d the way Cargo's cache.auto-clean-frequency
// reads it (1 day).
func cargoFrequency(every string) string {
	if every == "" || every == "never" || every == "always" {
		return every
	}
	units := map[byte]string{'s': "second", 'm': "minute", 'h': "hour", 'd': "day"}
	number, unit := every[:len(every)-1], units[every[len(every)-1]]
	if number != "1" {
		unit += "s"
	}
	return number + " " + unit
}

// offlineVariables are the tools' own offline switches.
var offlineVariables = map[string]string{
	"UV_OFFLINE":         "1",
	"CARGO_NET_OFFLINE":  "true",
	"npm_config_offline": "true",
	"GOPROXY":            "off",
	"GOFLAGS":            "-mod=mod",
	"KEROACK_OFFLINE":    "1",
}

// Env is what a consumer exports: every family's variables, the offline switches when
// cache.offline is set, and for a container each directory it uses mounted at its own path,
// with pre-commit's hook environments kept per runner image and the engine's packages and
// state kept per runner image and catalog.
func (c *Config) Env(target string, locations Locations, runtime Runtime) (Environment, error) {
	if target != "host" && target != "container" {
		return Environment{}, fmt.Errorf("cache env is for host or container")
	}
	if target == "container" && (!runtimeKey.MatchString(runtime.Runner) || !runtimeKey.MatchString(runtime.Catalog)) {
		return Environment{}, fmt.Errorf("a container's cache env needs its runner and catalog keys")
	}
	if runtime.Root != "" && (!strings.HasPrefix(runtime.Root, "/") || path.Clean(runtime.Root) != runtime.Root) {
		return Environment{}, fmt.Errorf("a container root is a clean absolute POSIX path")
	}
	resolution := *c
	resolution.admissionPaths = []string{}
	root, err := resolution.Root()
	if err != nil {
		return Environment{}, err
	}
	env := Environment{Schema: 1, For: target, Root: root, Offline: c.Bool("cache.offline"), Variables: map[string]string{}, Files: c.Files()}
	engines, err := resolution.Engines()
	if err != nil {
		return Environment{}, err
	}
	folders := [][2]string{{"engine", engines}}
	for _, family := range Families {
		resolved, err := resolution.Family(family, locations)
		if err != nil {
			return Environment{}, err
		}
		folders = append(folders, [2]string{family.Name, resolved.Path})
		if target == "container" {
			mounted := resolved.Path
			switch family.Name {
			case "pre-commit":
				// Hook environments link the Python of the catalog's toolchain, which only a
				// container of that catalog mounts.
				mounted = join(c.Facts.Platform, resolved.Path, "runtimes", runtime.Runner, runtime.Catalog[:min(len(runtime.Catalog), 16)])
				resolved.Variables = map[string]string{"PRE_COMMIT_HOME": mounted}
			case "toolchains":
				mounted = join(c.Facts.Platform, resolved.Path, runtime.Runner, runtime.Catalog[:min(len(runtime.Catalog), 16)])
				resolved.Variables = map[string]string{
					"XDG_DATA_HOME":  join(c.Facts.Platform, mounted, "data-versioned"),
					"XDG_STATE_HOME": join(c.Facts.Platform, mounted, "state"),
				}
			}
			paths := []string{mounted}
			for _, value := range resolved.Variables {
				if absolute(c.Facts.Platform, value) {
					paths = append(paths, value)
				}
			}
			if err := resolution.admitCachePaths(paths...); err != nil {
				return Environment{}, err
			}
			if resolved.Variables != nil {
				target := mounted
				if runtime.Root != "" {
					target = path.Join(runtime.Root, family.Name)
					for name, value := range resolved.Variables {
						if rest, ok := strings.CutPrefix(value, mounted); ok {
							resolved.Variables[name] = target + strings.ReplaceAll(rest, `\`, "/")
						}
					}
				}
				env.Mounts = append(env.Mounts, Mount{Source: mounted, Target: target})
			}
		}
		env.Families = append(env.Families, resolved)
		for name, value := range resolved.Variables {
			if _, clash := env.Variables[name]; clash {
				return Environment{}, fmt.Errorf("two families set %s", name)
			}
			env.Variables[name] = value
		}
	}
	if err := refuseNestedFolders(c.Facts.Platform, folders); err != nil {
		return Environment{}, err
	}
	if env.Offline {
		for name, value := range offlineVariables {
			env.Variables[name] = value
		}
	}
	env.BillableLedgers = locations.BillableLedgers
	if target == "container" && runtime.Root == "" && env.BillableLedgers != "" {
		env.Mounts = append(env.Mounts, Mount{Source: env.BillableLedgers, Target: env.BillableLedgers})
	}
	if err := c.admitCachePaths(resolution.admissionPaths...); err != nil {
		return Environment{}, err
	}
	return env, nil
}

// refuseNestedFolders refuses a cache folder that is or holds another, the engine's included:
// each folder's cleaner would sweep the other's entries.
func refuseNestedFolders(target string, folders [][2]string) error {
	policy := platform.RootSyntax(target)
	for i, outer := range folders {
		for _, inner := range folders[i+1:] {
			if policy.Within(inner[1], outer[1]) || policy.Within(outer[1], inner[1]) {
				return fmt.Errorf("cache folders must not nest: %s (%s) and %s (%s)", outer[0], outer[1], inner[0], inner[1])
			}
		}
	}
	return nil
}

// Records are the variables as name/value pairs in name order, for the NUL and shell forms.
func (e Environment) Records() [][2]string {
	names := make([]string, 0, len(e.Variables))
	for name := range e.Variables {
		names = append(names, name)
	}
	sort.Strings(names)
	records := make([][2]string, 0, len(names))
	for _, name := range names {
		records = append(records, [2]string{name, e.Variables[name]})
	}
	return records
}

func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// Bytes reads a size such as 30G as a byte count.
func Bytes(size string) (int64, error) {
	if size == "" {
		return 0, nil
	}
	unit := map[byte]int64{'K': 1 << 10, 'M': 1 << 20, 'G': 1 << 30, 'T': 1 << 40}[size[len(size)-1]]
	number, err := strconv.ParseInt(size[:len(size)-1], 10, 64)
	if unit == 0 || err != nil || number <= 0 {
		return 0, fmt.Errorf("invalid size: %s", size)
	}
	return number * unit, nil
}

// Duration reads an interval such as 14d.
func Duration(every string) (time.Duration, error) {
	if every == "" {
		return 0, nil
	}
	units := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour}
	unit, ok := units[every[len(every)-1]]
	var number int64
	if _, err := fmt.Sscanf(every[:len(every)-1], "%d", &number); err != nil || !ok || number <= 0 {
		return 0, fmt.Errorf("invalid duration: %s", every)
	}
	return time.Duration(number) * unit, nil
}
