package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/keroack/infra/provision/internal/buildcause"
	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/host"
	"github.com/keroack/infra/provision/internal/outdated"
	"github.com/keroack/infra/provision/internal/strategy"
	"github.com/keroack/infra/provision/internal/win32"
)

const Usage = `Package provisioning tasks

Usage: keroack-provision install|verify|plan [--capability NAME... | PACKAGE [VERSION] | all]
                         [--root INSTALL_UNIT=ABSOLUTE_PATH]...
                         [--package-execution host|ci] (host by default)
       install accepts --elevation ask|never|allow
       install accepts --runner-command-files for existing Actions step files
       install accepts --require-ready to publish only an already-ready complete selection
       install PACKAGE --root INSTALL_UNIT=ABSOLUTE_PATH --repair-extraction-metadata
         repairs one ready, receipt-owned direct archive using verified cached supply only
       install flutter --root flutter=ABSOLUTE_PATH --fresh-frozen-flutter --elevation never
         installs only the exact frozen schema4 Flutter supply into an absent root on linux-x64
       plan accepts --format human|json
       keroack-provision env [--format json|nul|sh | --format direnv [--root DIR]] [--cache]
                            [--package-execution host|ci]
       keroack-provision config|cache ... (keroack-provision config help)
       keroack-provision project plan|describe|schema ... (keroack-provision project help)
       keroack-provision act config|doctor ... (keroack-provision act help)
       keroack-provision catalog outdated (each recorded version against its upstream's newest, JSON)
       keroack-provision confine [--network off] [--read-only [--writable PATH]...] -- COMMAND [ARGUMENT]...
       keroack-provision go-build-cause PATTERN... (each test package that failed to compile, JSON lines)
       keroack-provision hook claude|codex|grok|qwen|antigravity --root PROJECT_ROOT (an event on standard input)`

type Options struct {
	CatalogPath    string
	RepositoryRoot string
	Launcher       string
	Runtime        engine.Runtime
	GOOS           string
	GOARCH         string
	// Upstreams answers catalog outdated: the internet's unless given.
	Upstreams *outdated.Client
	// Engine is the engine executable this process runs as, which a child it starts as the
	// engine runs: the running engine, or the verified engine copy a native frontend names.
	Engine        string
	packagePolicy packageExecutionPolicy
}

func Run(args []string, stdout, stderr io.Writer) int {
	return RunWith(args, stdout, stderr, Options{})
}

func RunWith(args []string, stdout, stderr io.Writer, options Options) int {
	var err error
	if len(args) > 0 && args[0] == "sccache-server" {
		if err := runSccacheServer(args[1:]); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %s\n", err)
			return 1
		}
		return 0
	}
	args, err = infraArgument(args, &options)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", err)
		return 1
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "error: an action is required")
		return 1
	}
	status, err := dispatch(args, stdout, stderr, options)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %s\n", err)
		if status == 0 {
			return 1
		}
		return status
	}
	return status
}

var imageCatalogDigest = regexp.MustCompile("^[0-9a-f]{64}$")

func dispatch(args []string, stdout, stderr io.Writer, options Options) (int, error) {
	goos := options.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := options.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	platformID, err := host.Detect(goos, goarch)
	if err != nil {
		return 1, err
	}
	switch args[0] {
	case "config":
		return runConfig(args[1:], stdout, stderr, platformID, options.RepositoryRoot)
	case "confine":
		return runConfine(args[1:], stderr)
	case "go-build-cause":
		return 0, buildcause.Go("", args[1:], stdout)
	case "hook":
		infra, err := repositoryRoot(options)
		if err != nil {
			return 1, err
		}
		return runHook(args[1:], os.Stdin, stdout, stderr, platformID, infra)
	case "project":
		root, err := repositoryRoot(options)
		if err != nil {
			return 1, err
		}
		return runProject(args[1:], stdout, stderr, platformID, root, options)
	}
	args, err = packageExecution(args, &options)
	if err != nil {
		return 1, err
	}
	// env --cache adds the cache families' variables and the configuration files to the
	// package activation, in the same call; --format direnv|sh writes it as a script, which
	// --root completes with the project's own environment.
	withCache := false
	shellFormat, shellRoot := "", ""
	if args[0] == "env" {
		kept := []string{args[0]}
		for index := 1; index < len(args); index++ {
			argument := args[index]
			switch {
			case argument == "--cache" && !withCache:
				withCache = true
			case argument == "--format" && index+1 < len(args) && shellFormat == "" &&
				(args[index+1] == "direnv" || args[index+1] == "sh"):
				shellFormat = args[index+1]
				index++
			case argument == "--root" && index+1 < len(args) && shellRoot == "":
				shellRoot = args[index+1]
				index++
			default:
				kept = append(kept, argument)
			}
		}
		args = kept
		if shellRoot != "" && shellFormat != "direnv" {
			return 1, Error{Msg: "env --root completes --format direnv"}
		}
	}
	root, rootErr := repositoryRoot(options)
	catalogPath := options.CatalogPath
	if catalogPath == "" {
		if rootErr != nil {
			return 1, rootErr
		}
		catalogPath = filepath.Join(root, "provision", "catalog.json")
	}
	var command engine.Request
	loadCatalog := catalog.Load
	if args[0] == "install" {
		command, err = ParseCommand(args, platformID)
		if err != nil {
			return 1, err
		}
		if command.FreshFrozenFlutter {
			loadCatalog = catalog.LoadForFrozenFlutterFreshInstall
		}
		if command.RepairExtractionMetadata {
			loadCatalog = catalog.LoadForExtractionMetadataRepair
		}
	}
	cat, err := loadCatalog(catalogPath)
	if err != nil {
		return 1, err
	}
	imageCatalog, imageDeclared := os.LookupEnv("KEROACK_JOB_IMAGE_CATALOG")
	if command.Action == engine.ActionInstall && imageDeclared {
		if !imageCatalogDigest.MatchString(imageCatalog) {
			return 1, fmt.Errorf("KEROACK_JOB_IMAGE_CATALOG must be a full lowercase SHA-256 digest")
		}
		if imageCatalog != cat.Digest {
			return 1, fmt.Errorf("the job image was built for catalog %.16s and this checkout pins catalog %.16s: pin an Infra commit that selects an image for it", imageCatalog, cat.Digest)
		}
	}
	if args[0] == "cache" {
		return runCache(args[1:], stdout, platformID, cat.Digest, root)
	}
	if args[0] == "act" {
		return runAct(args[1:], stdout, stderr, platformID, root, cat)
	}
	if args[0] == "catalog" {
		return runCatalog(args[1:], stdout, cat, options.Upstreams)
	}
	if args[0] == "sccache" {
		return runManagedSccache(args[1:], stdout, stderr, platformID, root, cat, options.Engine)
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if len(args) != 1 {
			return 1, Error{Msg: "help takes no arguments"}
		}
		var output bytes.Buffer
		fmt.Fprintln(&output, Usage)
		fmt.Fprintln(&output, "\nCapabilities:")
		capabilities := []string{"all"}
		for name := range cat.Capabilities {
			if _, err := (&engine.Engine{Catalog: cat, Platform: platformID}).ResolveSelection(engine.Request{Action: engine.ActionPlan, SelectionKind: engine.SelectionCapabilities, Capabilities: []string{name}}); err == nil {
				capabilities = append(capabilities, name)
			}
		}
		sort.Strings(capabilities)
		for _, name := range capabilities {
			fmt.Fprintln(&output, "  "+name)
		}
		_, err := stdout.Write(output.Bytes())
		return 0, err
	}
	if command.Action == "" {
		command, err = ParseCommand(args, platformID)
		if err != nil {
			return 1, err
		}
	}
	if command.SelectionKind == engine.SelectionAll {
		cfg, err := config.Load(ConfigFacts(platformID), nil)
		if err != nil {
			return 1, err
		}
		command.Provided = strings.Fields(cfg.String("provision.host"))
	}
	launcher := options.Launcher
	if launcher == "" {
		launcher = os.Getenv("KEROACK_PROVISION_LAUNCHER")
	}
	if launcher == "" {
		launcher = processPolicy.DefaultLauncher
	}
	if launcher != "powershell" && launcher != "git-bash" && launcher != "sh" {
		return 1, Error{Msg: "unknown launcher: " + launcher}
	}
	runtimeImpl := options.Runtime
	if runtimeImpl == nil {
		publisher := strategy.PublisherUser
		if command.Action == engine.ActionInstall {
			publisher, err = strategy.ResolvePublisher(nil, command.RunnerCommandFiles)
			if err != nil {
				return 1, err
			}
		}
		production, err := newProduction(cat, platformID, root, options.packagePolicy, publisher)
		if err != nil {
			return 1, err
		}
		production.Elevation = command.Elevation
		production.ConfirmElevation = func(requirement string) bool {
			info, err := os.Stdin.Stat()
			if err != nil || info.Mode()&os.ModeCharDevice == 0 {
				return false
			}
			fmt.Fprintf(stderr, "A selected host prerequisite requires %s. Allow elevation for this installation? [y/N] ", requirement)
			line, err := bufio.NewReader(io.LimitReader(os.Stdin, 128)).ReadString('\n')
			return err == nil && (strings.TrimSpace(line) == "y" || strings.TrimSpace(line) == "yes")
		}
		runtimeImpl = production
	}
	eng := engine.Engine{Catalog: cat, Platform: platformID, Runtime: runtimeImpl, Stderr: stderr}
	if command.Action == engine.ActionPlan {
		plan, err := eng.Plan(command)
		if err != nil {
			return 1, err
		}
		var output bytes.Buffer
		if command.Format == "json" {
			if err := json.NewEncoder(&output).Encode(plan); err != nil {
				return 1, err
			}
		} else {
			fmt.Fprintf(&output, "Plan %s on %s (catalog %s)\n", plan.SelectionIdentity, plan.Platform, plan.CatalogSHA256)
			for _, pkg := range plan.Packages {
				fmt.Fprintf(&output, "%s %s: %s; mutation=%t; privilege=%s", pkg.PackageID, pkg.Version, pkg.State, pkg.Mutation, pkg.Requirements.Privilege)
				if pkg.Root != "" {
					fmt.Fprintf(&output, "; root=%s", pkg.Root)
				}
				fmt.Fprintln(&output)
			}
		}
		if _, err := stdout.Write(output.Bytes()); err != nil {
			return 1, err
		}
		if plan.Blocked {
			return 1, nil
		}
		return 0, nil
	}
	if command.Action == engine.ActionEnv {
		environment, err := eng.Environment()
		if err != nil {
			return 1, err
		}
		if withCache && environment.Error == "" {
			projectRoot := shellRoot
			if projectRoot != "" {
				projectRoot, err = filepath.Abs(projectRoot)
				if err != nil {
					return 1, err
				}
			}
			addCacheEnvironment(&environment, platformID, catalogPath, root, projectRoot)
		}
		if environment.Error != "" && (len(environment.Variables) != 0 || len(environment.Paths) != 0 || environment.ManagedSccache != nil || len(environment.WatchFiles) == 0 || strings.ContainsRune(environment.Error, '\x00')) {
			return 1, fmt.Errorf("environment failure snapshot is structurally invalid")
		}
		if shellFormat != "" {
			projectRoot := ""
			if shellRoot != "" {
				if projectRoot, err = filepath.Abs(shellRoot); err == nil {
					projectRoot, err = filepath.EvalSymlinks(projectRoot)
				}
				if err != nil {
					return 1, err
				}
			}
			if err := writeShell(stdout, environment, shellFormat, projectRoot, root); err != nil {
				return 1, err
			}
			return 0, nil
		}
		var output bytes.Buffer
		if command.Format == "nul" {
			for _, entry := range environment.Paths {
				output.WriteString("PATH\x00" + entry + "\x00")
			}
			for _, entry := range environment.WatchFiles {
				output.WriteString("WATCH_FILE\x00" + entry + "\x00")
			}
			names := make([]string, 0, len(environment.Variables))
			for name := range environment.Variables {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				output.WriteString(name + "\x00" + environment.Variables[name] + "\x00")
			}
			if environment.Error != "" {
				output.WriteString("ERROR\x00" + environment.Error + "\x00")
			} else {
				output.WriteString("DONE\x00\x00")
			}
		} else {
			encoder := json.NewEncoder(&output)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(environment); err != nil {
				return 1, err
			}
		}
		if _, err := stdout.Write(output.Bytes()); err != nil {
			return 1, err
		}
		if environment.Error != "" {
			_, _ = fmt.Fprintf(stderr, "error: %s\n", environment.Error)
		}
		return 0, nil
	}
	summary, err := eng.Execute(command)
	if err != nil {
		return 1, err
	}
	status := ExitStatus(summary, launcher, stderr)
	if status == 0 && command.Action == engine.ActionInstall && imageDeclared {
		selected := len(summary.Published)
		if command.RepairExtractionMetadata || command.FreshFrozenFlutter {
			// Restricted installs publish only the target. Probes cover the closure and
			// repeat the target's check after a successful mutation.
			packages := make(map[string]struct{})
			for _, probe := range summary.Probed {
				packages[probe.PackageID] = struct{}{}
			}
			selected = len(packages)
		}
		installed := make([]string, 0, len(summary.Installed))
		if !command.RepairExtractionMetadata {
			for _, id := range summary.Installed {
				installed = append(installed, id+" "+cat.Packages[id].EffectiveVersion(platformID))
			}
		}
		detail := "none"
		if len(installed) > 0 {
			detail = strings.Join(installed, ", ")
		}
		fmt.Fprintf(stderr, "::notice::job image: %d of %d tools reused; installed here: %s\n", selected-len(installed), selected, detail)
	}
	return status, nil
}

// repositoryRoot is the Infra checkout the engine runs from.
func repositoryRoot(options Options) (string, error) {
	if options.RepositoryRoot != "" {
		return options.RepositoryRoot, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return RepositoryRootFrom(wd)
}

// infraArgument takes a leading --infra ROOT: the Infra checkout the engine serves, which the
// trampoline names, since the engine it builds lives outside that checkout.
func infraArgument(args []string, options *Options) ([]string, error) {
	if len(args) == 0 || args[0] != "--infra" {
		return args, nil
	}
	if len(args) < 2 || !filepath.IsAbs(args[1]) {
		return nil, Error{Msg: "--infra takes an Infra checkout's absolute path"}
	}
	if _, err := os.Lstat(filepath.Join(args[1], "provision", "catalog.json")); err != nil {
		return nil, Error{Msg: "--infra names no Infra checkout: " + args[1]}
	}
	options.RepositoryRoot = args[1]
	return args[2:], nil
}

func ExitStatus(summary engine.Summary, launcher string, stderr io.Writer) int {
	if summary.RebootRequired {
		if launcher == "powershell" {
			return win32.RebootRequiredExit
		}
		if launcher == "git-bash" {
			return 194
		}
		_, _ = fmt.Fprintln(stderr, "reboot-required: reboot and rerun provisioning")
		return 1
	}
	if summary.SessionRefreshRequired {
		_, _ = fmt.Fprintln(stderr, "session-refresh-required: complete the reported application or login-session handoff, then rerun provisioning")
		return 1
	}
	if summary.Failures > 255 {
		return 255
	}
	return summary.Failures
}

func rootMap(roots []RootOverride) map[string]string {
	if len(roots) == 0 {
		return nil
	}
	out := make(map[string]string, len(roots))
	for _, root := range roots {
		out[root.InstallUnit] = root.Path
	}
	return out
}

// newProduction is the runtime that provisions this host's packages from cat under policy.
func newProduction(cat *catalog.Catalog, platformID, root string, policy packageExecutionPolicy, publisher strategy.PublisherTarget) (*strategy.Production, error) {
	layout, err := strategy.ResolveLayout(platformID, strategy.FactsFromEnvironment())
	if err != nil {
		return nil, err
	}
	production := strategy.NewProduction(cat, layout, publisher)
	// Packages publish the cache families' folders direnv and the units name; a configuration
	// that does not load names none, as direnv's failure snapshot sets none. A job act runs
	// holds the folders act's configuration binds, which one resolved for the job's own home
	// would replace: it names none either.
	if os.Getenv("ACT") != "true" {
		cache, _ := hostCache(ConfigFacts(platformID, root), platformID)
		production.CacheVariables = cache.Variables
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	production.Sccache = policy.sccache(executable, root)
	return production, nil
}
