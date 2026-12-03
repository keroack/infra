package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/sccache"
	"github.com/keroack/infra/provision/internal/strategy"
)

type packageExecutionPolicy struct {
	sccache func(engine, infra string) strategy.SccacheActivation
}

var packageExecutionPolicies = map[string]packageExecutionPolicy{
	"host": {sccache: func(engine, infra string) strategy.SccacheActivation {
		return strategy.ManagedSccache{EnginePath: engine, InfraRoot: infra}
	}},
	"ci": {sccache: func(string, string) strategy.SccacheActivation { return strategy.RawSccache{} }},
}

func packageExecution(args []string, options *Options) ([]string, error) {
	policy := packageExecutionPolicies["host"]
	switch args[0] {
	case "install", "verify", "plan", "env":
	default:
		options.packagePolicy = policy
		return args, nil
	}
	kept, selected := []string{args[0]}, false
	for index := 1; index < len(args); index++ {
		if args[index] != "--package-execution" && !strings.HasPrefix(args[index], "--package-execution=") {
			kept = append(kept, args[index])
			continue
		}
		value, next, err := consumeValue(args, index, "--package-execution")
		if err != nil {
			return nil, err
		}
		var known bool
		policy, known = packageExecutionPolicies[value]
		if selected || !known {
			return nil, Error{Msg: "package execution accepts one host or ci policy"}
		}
		selected, index = true, next-1
	}
	options.packagePolicy = policy
	return kept, nil
}

var nativeSccacheRealms = map[string]sccache.Realm{
	"linux": sccache.NativeLinux, "macos": sccache.NativeMacOS, "windows": sccache.NativeWindows,
}

var sccacheAttachments = map[string]bool{"": false, "1": true}

func runManagedSccache(args []string, stdout, stderr io.Writer, platformID, infra string, cat *catalog.Catalog, engineExecutable string) (int, error) {
	if len(args) < 4 || args[0] != "--managed" || args[1] != "--raw-executable" || args[3] != "--" {
		return 1, Error{Msg: "sccache requires verified --managed --raw-executable PATH -- dispatch"}
	}
	attachment := os.Getenv(engine.SccacheAttachOnlyVariable)
	if _, known := sccacheAttachments[attachment]; !known {
		return 1, Error{Msg: "managed sccache attach-only control must be 1 or unset"}
	}
	layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
	if err != nil {
		return 1, err
	}
	p := strategy.NewProduction(cat, layout, strategy.PublisherUser)
	pkg, known := cat.Packages["sccache"]
	if !known || pkg.PlatformBindings[platformID].EnvironmentActivation != catalog.ActivationRustcWrapper {
		return 1, Error{Msg: "native sccache requires the catalog compiler-wrapper activation"}
	}
	roots, err := p.ResolveRoots([]catalog.Package{pkg}, platformID, nil)
	if err != nil {
		return 1, err
	}
	raw, err := p.DescribeSccacheExecutable(pkg, platformID, roots)
	if err != nil {
		return 1, err
	}
	if raw.Path != args[2] {
		return 1, Error{Msg: "native sccache raw executable differs from the selected verified payload"}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	directory, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return 1, err
	}
	// The families resolve against Infra's checkout. A directory among Cargo's dependency sources
	// in the cargo family's folder, as a git dependency's checkout is, holds that family's
	// content: no checkout to keep the caches from, nor a root. Every family is still admitted
	// against its own ancestors, so none may lie inside a checkout, and a checkout inside any
	// other folder of a family's is refused.
	facts := ConfigFacts(platformID, infra)
	cached := facts
	cached.Checkouts = []string{infra}
	cfg, err := config.Load(cached, nil)
	if err != nil {
		return 1, err
	}
	locations, err := CacheLocations(platformID)
	if err != nil {
		return 1, err
	}
	environment, err := cfg.Env("host", locations, config.Runtime{Catalog: cat.Digest})
	if err != nil {
		return 1, err
	}
	paths, sources, cacheIndex := []string{}, []string{}, -1
	for index, family := range environment.Families {
		paths = append(paths, family.Path)
		switch family.Name {
		case "sccache":
			cacheIndex = index
		case "cargo":
			sources = []string{filepath.Join(family.Path, "git", "checkouts"), filepath.Join(family.Path, "registry", "src")}
		}
	}
	if slices.ContainsFunc(sources, func(folder string) bool {
		physical, err := filepath.EvalSymlinks(folder)
		relative, relErr := filepath.Rel(physical, directory)
		return err == nil && relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
	}) {
		facts = cached
	}
	paths, err = config.AdmitPhysicalCachePaths(paths, facts.Checkouts...)
	if err != nil {
		return 1, err
	}
	if cacheIndex < 0 {
		return 1, Error{Msg: "native sccache cache family is unavailable"}
	}
	// The directory stays a checkout only below a .git, as the configuration's walk found, and
	// outside the families: elsewhere it registers no root, and Git is not asked.
	var checkouts []string
	if slices.Contains(facts.Checkouts, cwd) {
		checkouts = sccache.CheckoutRoots(directory, paths)
	}
	if slices.ContainsFunc(checkouts, func(root string) bool { return strings.ContainsRune(root, filepath.ListSeparator) }) {
		return 1, Error{Msg: "native sccache root cannot contain the path-list separator"}
	}
	// The managed server runs as the engine itself: a frontend starting it as itself would
	// dispatch again as the frontend.
	if engineExecutable == "" {
		return 1, Error{Msg: "managed sccache requires the engine it runs as"}
	}
	c := sccache.Context{PhysicalCache: paths[cacheIndex], Version: pkg.EffectiveVersion(platformID), Executable: raw,
		Realm: nativeSccacheRealms[cat.Platforms[platformID].OS], Roots: checkouts, CollectionTargets: paths}
	planned, err := c.Plan()
	if err != nil {
		return 1, err
	}
	derived := []string{planned.Payload, planned.Coordination}
	physical, err := config.AdmitPhysicalCachePaths(derived, facts.Checkouts...)
	if err != nil {
		return 1, err
	}
	for index, path := range physical {
		if path != derived[index] {
			return 1, Error{Msg: "native sccache payload and coordination paths must be physical"}
		}
	}
	launcher := sccache.Launcher{Context: c, Helper: sccache.HelperCommand{Path: engineExecutable, Args: []string{"sccache-server"}}, Timeout: 30 * time.Second}
	guest := sccacheAttachments[attachment]
	if len(args) == 5 && args[4] == engine.SccachePrepareGuardedOption {
		err := launcher.Ensure(context.Background(), guest, os.Environ())
		if err != nil {
			return 1, err
		}
		return 0, nil
	}
	return runSccache(context.Background(), launcher, guest,
		sccache.Invocation{Args: args[4:], Env: os.Environ(), Stdin: os.Stdin, Stdout: stdout, Stderr: stderr})
}

func runSccacheServer(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("sccache server helper requires exactly one executable path")
	}
	return sccache.ExecServer(args[0])
}

type sccacheLauncher interface {
	Run(context.Context, bool, sccache.Invocation) (int, error)
	Ensure(context.Context, bool, []string) error
	Stop(context.Context, []string) error
}

// runSccache consumes an already-admitted sccache.Launcher and caller handles.
// Only singleton native lifecycle requests are intercepted; Run owns validation
// of mixed options and the compiler boundary, including an initial --.
func runSccache(ctx context.Context, launcher sccacheLauncher, guest bool, in sccache.Invocation) (int, error) {
	status := 0
	var err error
	if len(in.Args) == 1 && (in.Args[0] == "--start-server" || in.Args[0] == "--stop-server") {
		if guest {
			return 1, Error{Msg: "sccache guest cannot control the managed server lifecycle"}
		}
		if in.Args[0] == "--start-server" {
			err = launcher.Ensure(ctx, false, in.Env)
		} else {
			err = launcher.Stop(ctx, in.Env)
		}
	} else {
		status, err = launcher.Run(ctx, guest, in)
	}
	if err != nil && status == 0 {
		status = 1
	}
	return status, err
}
