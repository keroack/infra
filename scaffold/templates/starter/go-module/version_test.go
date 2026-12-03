package __PACKAGE_NAME__

import (
	"regexp"
	"testing"
)

func TestVersionNamesTheReleaseAndTheBuildsCommit(t *testing.T) {
	// go test records no commit; go build in a Git checkout does.
	if !regexp.MustCompile(`^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-(?:alpha|beta|rc)\.(?:0|[1-9]\d*))?\+(unknown|[0-9a-f]{12}(\.dirty)?)$`).MatchString(Version()) {
		t.Errorf("version %q", Version())
	}
}
