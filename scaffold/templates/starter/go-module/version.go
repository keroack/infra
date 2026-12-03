// Package __PACKAGE_NAME__ names the project's version: version.txt's release and the commit the
// build came from, which `go build` records in a Git checkout.
package __PACKAGE_NAME__

import (
	_ "embed"
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
)

//go:embed version.txt
var release string

var semverRelease = regexp.MustCompile(`^v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-(?:alpha|beta|rc)\.(?:0|[1-9][0-9]*))?)$`)

// Version is MAJOR.MINOR.PATCH[-(alpha|beta|rc).N]+<oid>[.dirty]: the commit's first 12 hex digits,
// as Go's pseudo-versions abbreviate it, and .dirty when the build had uncommitted changes. A build
// that recorded no commit, as go run's and go test's do not, reports +unknown.
func Version() string {
	match := semverRelease.FindStringSubmatch(strings.TrimSuffix(release, "\n"))
	if match == nil {
		panic(fmt.Sprintf("version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line, got %q", release))
	}
	version := match[1] + "+"
	revision, modified := "", ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
	}
	if len(revision) < 12 {
		return version + "unknown"
	}
	version += revision[:12]
	if modified == "true" {
		version += ".dirty"
	}
	return version
}
