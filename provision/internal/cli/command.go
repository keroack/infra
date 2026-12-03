package cli

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/engine"
	"github.com/keroack/infra/provision/internal/platform"
)

type Error struct{ Msg string }

func (e Error) Error() string { return e.Msg }

var errSelectionRequired = &Error{Msg: "a package, --capability, or all is required"}

type RootOverride struct {
	InstallUnit string
	Path        string
}

func ParseCommand(arguments []string, platformID string) (request engine.Request, parseErr error) {
	if len(arguments) == 0 {
		return engine.Request{}, Error{Msg: "an action is required"}
	}
	var action engine.Action
	switch arguments[0] {
	case "install":
		action = engine.ActionInstall
	case "verify":
		action = engine.ActionVerify
	case "plan":
		action = engine.ActionPlan
	case "env":
		if len(arguments) == 1 {
			return engine.Request{Action: engine.ActionEnv, Format: "json"}, nil
		}
		if len(arguments) == 3 && arguments[1] == "--format" && (arguments[2] == "json" || arguments[2] == "nul") {
			return engine.Request{Action: engine.ActionEnv, Format: arguments[2]}, nil
		}
		if len(arguments) == 2 && strings.HasPrefix(arguments[1], "--format=") {
			format := strings.TrimPrefix(arguments[1], "--format=")
			if format == "json" || format == "nul" {
				return engine.Request{Action: engine.ActionEnv, Format: format}, nil
			}
		}
		return engine.Request{}, Error{Msg: "env accepts only --format json|nul"}
	default:
		return engine.Request{}, Error{Msg: "unknown action: " + arguments[0]}
	}
	var capabilities []string
	var roots []RootOverride
	var positional []string
	var format, elevation string
	var repairExtractionMetadata, freshFrozenFlutter, requireReady, runnerCommandFiles bool
	defer func() {
		if parseErr == nil {
			request.Format = format
			request.Elevation = elevation
			request.RepairExtractionMetadata = repairExtractionMetadata
			request.FreshFrozenFlutter = freshFrozenFlutter
			request.RequireReady = requireReady
			request.RunnerCommandFiles = runnerCommandFiles
		}
	}()
	for i := 1; i < len(arguments); {
		argument := arguments[i]
		if argument == "--runner-command-files" {
			if action != engine.ActionInstall || runnerCommandFiles {
				return engine.Request{}, Error{Msg: "install accepts one --runner-command-files"}
			}
			runnerCommandFiles = true
			i++
			continue
		}
		if argument == "--require-ready" {
			if action != engine.ActionInstall || requireReady {
				return engine.Request{}, Error{Msg: "install accepts one --require-ready"}
			}
			requireReady = true
			i++
			continue
		}
		if argument == "--fresh-frozen-flutter" {
			if action != engine.ActionInstall || freshFrozenFlutter {
				return engine.Request{}, Error{Msg: "install accepts one --fresh-frozen-flutter"}
			}
			freshFrozenFlutter = true
			i++
			continue
		}
		if argument == "--repair-extraction-metadata" {
			if action != engine.ActionInstall || repairExtractionMetadata {
				return engine.Request{}, Error{Msg: "install accepts one --repair-extraction-metadata"}
			}
			repairExtractionMetadata = true
			i++
			continue
		}
		if argument == "--format" || strings.HasPrefix(argument, "--format=") {
			value, next, err := consumeValue(arguments, i, "--format")
			if err != nil {
				return engine.Request{}, err
			}
			if action != engine.ActionPlan || format != "" || (value != "human" && value != "json") {
				return engine.Request{}, Error{Msg: "plan accepts one --format human|json"}
			}
			format, i = value, next
			continue
		}
		if argument == "--elevation" || strings.HasPrefix(argument, "--elevation=") {
			value, next, err := consumeValue(arguments, i, "--elevation")
			if err != nil {
				return engine.Request{}, err
			}
			if action != engine.ActionInstall || elevation != "" || (value != "ask" && value != "never" && value != "allow") {
				return engine.Request{}, Error{Msg: "install accepts one --elevation ask|never|allow"}
			}
			elevation, i = value, next
			continue
		}
		if argument == "--capability" || strings.HasPrefix(argument, "--capability=") {
			value, next, err := consumeValue(arguments, i, "--capability")
			if err != nil {
				return engine.Request{}, err
			}
			capabilities = append(capabilities, value)
			i = next
			continue
		}
		if argument == "--root" || strings.HasPrefix(argument, "--root=") {
			value, next, err := consumeValue(arguments, i, "--root")
			if err != nil {
				return engine.Request{}, err
			}
			root, err := parseRoot(value, platformID)
			if err != nil {
				return engine.Request{}, err
			}
			roots = append(roots, root)
			i = next
			continue
		}
		if strings.HasPrefix(argument, "-") {
			return engine.Request{}, Error{Msg: "unknown option: " + argument}
		}
		positional = append(positional, argument)
		i++
	}
	seen := map[string]int{}
	for _, root := range roots {
		seen[root.InstallUnit]++
		if seen[root.InstallUnit] > 1 {
			return engine.Request{}, Error{Msg: "duplicate root override: " + root.InstallUnit}
		}
	}
	for i, first := range roots {
		for _, second := range roots[i+1:] {
			if overlappingRoots(first.Path, second.Path) {
				return engine.Request{}, Error{Msg: "root units " + first.InstallUnit + " and " + second.InstallUnit + " overlap"}
			}
		}
	}
	if requireReady && (repairExtractionMetadata || freshFrozenFlutter || len(positional) > 1) {
		return engine.Request{}, Error{Msg: "--require-ready cannot be combined with a version, repair, or fresh installation"}
	}
	if freshFrozenFlutter && (platformID != "linux-x64" || repairExtractionMetadata || elevation != "never" || len(capabilities) != 0 || len(positional) != 1 || positional[0] != "flutter" || len(roots) != 1 || roots[0].InstallUnit != "flutter") {
		return engine.Request{}, Error{Msg: "frozen Flutter fresh installation requires install flutter --root flutter=ABSOLUTE_PATH --elevation never on linux-x64"}
	}
	if repairExtractionMetadata && (len(capabilities) != 0 || len(positional) != 1 || positional[0] == "all") {
		return engine.Request{}, Error{Msg: "extraction metadata repair requires one explicit package without a version"}
	}
	if len(capabilities) != 0 {
		if len(positional) != 0 {
			return engine.Request{}, Error{Msg: "--capability cannot be combined with a package, version, or all"}
		}
		return engine.Request{Action: action, SelectionKind: engine.SelectionCapabilities, Capabilities: capabilities, Roots: rootMap(roots)}, nil
	}
	maximum := 1
	if action == engine.ActionInstall || action == engine.ActionPlan {
		maximum = 2
	}
	if len(positional) > maximum {
		return engine.Request{}, Error{Msg: "unexpected argument: " + positional[maximum]}
	}
	if len(positional) == 0 {
		return engine.Request{}, errSelectionRequired
	}
	requested := positional[0]
	var version *string
	if len(positional) == 2 {
		version = &positional[1]
	}
	if requested == "all" {
		if version != nil {
			return engine.Request{}, Error{Msg: "a version applies to a single package: " + *version}
		}
		return engine.Request{Action: action, SelectionKind: engine.SelectionAll, Selection: "all", Roots: rootMap(roots)}, nil
	}
	if version != nil {
		if action == engine.ActionVerify {
			return engine.Request{}, Error{Msg: "unexpected argument: " + *version}
		}
		if !catalog.ValidVersionToken(*version) {
			return engine.Request{}, Error{Msg: "invalid version: " + *version}
		}
	}
	return engine.Request{
		Action:           action,
		SelectionKind:    engine.SelectionPackage,
		Selection:        requested,
		RequestedVersion: version,
		Roots:            rootMap(roots),
	}, nil
}

func consumeValue(arguments []string, index int, option string) (string, int, error) {
	argument := arguments[index]
	prefix := option + "="
	if strings.HasPrefix(argument, prefix) {
		value := argument[len(prefix):]
		if value == "" {
			return "", 0, Error{Msg: option + " requires a value"}
		}
		return value, index + 1, nil
	}
	if argument != option {
		return "", 0, Error{Msg: "internal option parser error: " + argument}
	}
	if index+1 >= len(arguments) {
		return "", 0, Error{Msg: option + " requires a value"}
	}
	value := arguments[index+1]
	if value == "" || strings.HasPrefix(value, "--") {
		return "", 0, Error{Msg: option + " requires a value"}
	}
	return value, index + 2, nil
}

func parseRoot(specification, platformID string) (RootOverride, error) {
	if strings.Count(specification, "=") != 1 {
		return RootOverride{}, Error{Msg: "invalid root override: " + specification}
	}
	unit, path, _ := strings.Cut(specification, "=")
	if !catalog.ValidInstallUnit(unit) {
		return RootOverride{}, Error{Msg: "unknown install unit: " + unit}
	}
	path, err := platform.RootSyntax(platformID).RootPath(unit, path)
	if err != nil {
		return RootOverride{}, Error{Msg: err.Error()}
	}
	return RootOverride{InstallUnit: unit, Path: path}, nil
}

func overlappingRoots(first, second string) bool {
	first, second = filepath.Clean(first), filepath.Clean(second)
	if first == second {
		return true
	}
	rel, err := filepath.Rel(first, second)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	rel, err = filepath.Rel(second, first)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	return false
}

func absolutePath(value, platformID string) bool {
	return platform.RootSyntax(platformID).AbsolutePath(value)
}

func RepositoryRootFrom(start string) (string, error) {
	dir := start
	for i := 0; i < 8; i++ {
		if _, err := os.Lstat(filepath.Join(dir, "provision", "catalog.json")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", Error{Msg: "the physically verified repository root is required"}
}
