package project

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var projectNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
var normalizeName = regexp.MustCompile(`[^a-z0-9]+`)
var templateToken = regexp.MustCompile(`__[A-Z][A-Z0-9_]*__`)

// infraCommitToken renders, at creation and at refresh alike, as the full commit of the Infra a
// project renders from: create's captured commit, then the consumer's recorded gitlink.
const infraCommitToken = "__INFRA_COMMIT__"

func validProjectName(name string) bool {
	return len(name) <= 63 && projectNamePattern.MatchString(name)
}

// identityTokens are a new project's names, its package's prefixed where it would take a name its
// starter reserves, a Dart keyword or a digit, and the platforms it builds for.
func identityTokens(marker *Marker, reserved []string, editable bool, platforms []string) *strings.Replacer {
	name := marker.Project.Name
	pkg := strings.ReplaceAll(name, "-", "_")
	keywords := strings.Fields("abstract as assert async await base break case catch class const continue covariant default deferred do dynamic else enum export extends extension external factory false final finally for get hide if implements import in interface is late library mixin new null of on operator part required rethrow return sealed set show static super switch sync this throw true try type typedef var void when while with yield")
	if pkg[0] >= '0' && pkg[0] <= '9' || slices.Contains(reserved, strings.ReplaceAll(pkg, "_", "-")) || slices.Contains(keywords, pkg) {
		pkg = "project_" + pkg
	}
	title := strings.Split(name, "-")
	for i, word := range title {
		if word != "" {
			title[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	bundle := strings.Split(pkg, "_")
	for i, word := range bundle {
		if i > 0 && word != "" {
			bundle[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	lockSource := "virtual"
	if editable {
		lockSource = "editable"
	}
	return strings.NewReplacer("__PROJECT_NAME__", name, "__PROJECT_TITLE__", strings.Join(title, " "), "__PACKAGE_NAME__", pkg, "__PYTHON_DISTRIBUTION_NAME__", strings.ReplaceAll(pkg, "_", "-"), "__PYTHON_LOCK_SOURCE__", lockSource, "__PYTHON_LOCK_VERSION__", "0.0.0", "__APPLE_BUNDLE_NAME__", strings.Join(bundle, ""), "__PROJECT_PLATFORMS__", strings.Join(platforms, " "))
}

func validateIdentity(marker *Marker) error {
	if !validProjectName(marker.Project.Name) {
		return fmt.Errorf("invalid project.name: needs at most 63 lowercase characters")
	}
	return nil
}
