package act

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/config"
)

func TestHeavyPrerequisitesRewriteAndRemoveSnapshotSource(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Ubuntu recipe uses GNU mktemp")
	}
	for _, test := range []struct {
		name        string
		aptStatus   int
		failCleanup bool
		wantStatus  int
	}{
		{"success", 0, false, 0},
		{"cleanup-fails", 0, true, 1},
		{"apt-fails", 42, false, 42},
		{"both-fail", 42, true, 42},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkSnapshotSource(t, test.aptStatus, test.failCleanup, test.wantStatus)
		})
	}
}

func checkSnapshotSource(t *testing.T, aptStatus int, failCleanup bool, wantStatus int) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TEST_APT_STATUS", strconv.Itoa(aptStatus))
	if failCleanup {
		if err := os.WriteFile(filepath.Join(dir, "unlink"), []byte("#!/bin/sh\nexit 73\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASH_ENV", "")
	t.Setenv("APT_WITNESS", filepath.Join(dir, "apt-witness"))
	const ports = "http://ports.ubuntu.com/ubuntu-ports/"
	const sources = `Types: deb
URIs: ` + ports + `
  https://archive.ubuntu.com/ubuntu/
# Preserve the comment without keeping the continuation below it.
	https://security.ubuntu.com/ubuntu/
Suites: noble noble-updates noble-backports
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
uris:
	` + ports + `
Suites: noble-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
`
	input := filepath.Join(dir, "ubuntu.sources")
	if err := os.WriteFile(input, []byte(sources), 0o644); err != nil {
		t.Fatal(err)
	}
	const fakeAPT = `#!/bin/bash
set -eu
[[ "$*" == *'Dir::Etc::sourceparts=-'* && "$*" == *'APT::Update::Error-Mode=any'* ]]
source=${2#Dir::Etc::sourcelist=}
[[ $source == "$TMPDIR/"*.sources && $source != "$TMPDIR/ubuntu.sources" ]]
if [[ ! -f $APT_WITNESS ]]; then
  printf '%s\n' "$source" > "$APT_WITNESS"
  cp -- "$source" "$APT_WITNESS.sources"
  exit 1
fi
[[ $source == "$(cat "$APT_WITNESS")" ]]
printf '%s\n' "$7" >> "$APT_WITNESS.calls"
if [[ $7 == install ]]; then
  exit "$TEST_APT_STATUS"
fi
`
	if err := os.WriteFile(filepath.Join(dir, "apt-get"), []byte(fakeAPT), 0o755); err != nil {
		t.Fatal(err)
	}
	const snapshot = "20261119T000000Z"
	script := Prerequisites(&catalog.Catalog{AptSnapshot: snapshot, Packages: map[string]catalog.Package{
		"bubblewrap": {PlatformBindings: map[string]catalog.PlatformBinding{
			"linux-x64": {Backend: catalog.BackendAPT, InstallIDs: []string{"bubblewrap"}},
		}},
	}})
	script = strings.Replace(script, "/etc/apt/sources.list.d/ubuntu.sources", config.ShellQuote(input), 1)
	cmd := exec.Command("bash")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantStatus {
		t.Errorf("snapshot install: %v, want exit %d\n%s", err, wantStatus, output)
	}
	captured, err := os.ReadFile(filepath.Join(dir, "apt-witness.sources"))
	const snapshotURI = "https://snapshot.ubuntu.com/ubuntu/" + snapshot + "/"
	const want = `Types: deb
URIs: ` + snapshotURI + `
# Preserve the comment without keeping the continuation below it.
Suites: noble noble-updates noble-backports
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: ` + snapshotURI + `
Suites: noble-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
`
	if err != nil || string(captured) != want {
		t.Errorf("rewritten sources = %q, want %q: %v", captured, want, err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "apt-witness.calls"))
	if err != nil || string(calls) != "update\ninstall\n" {
		t.Errorf("APT retry calls = %q, want update then install: %v", calls, err)
	}
	used, err := os.ReadFile(filepath.Join(dir, "apt-witness"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSpace(string(used))); (failCleanup && err != nil) ||
		(!failCleanup && !os.IsNotExist(err)) {
		t.Errorf("temporary APT source stat: %v, cleanup failure injected: %t", err, failCleanup)
	}
}

// fakeDocker stands in for Docker's image store: a build or a tag names an image by its
// prerequisites label, which inspect prints and a label filter lists. It returns the file
// recording each call.
func fakeDocker(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX script stands in for Docker")
	}
	state := t.TempDir()
	for _, directory := range []string{"images", "tags"} {
		if err := os.Mkdir(filepath.Join(state, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
state='` + state + `'
printf '%s\n' "$*" >> "$state/calls"
name() { printf '%s' "$1" | tr '/:' '__'; }
case "$1 $2" in
'image inspect') cat "$state/tags/$(name "$6")" 2> /dev/null ;;
'image ls') [ ! -f "$state/images/${5##*=}" ] || echo "id-${5##*=}" ;;
'image tag') cp "$state/images/${3#id-}" "$state/tags/$(name "$4")" ;;
build*)
  for last; do :; done
  cp "$last/Dockerfile" "$state/Dockerfile"
  cp -p "$last/install.sh" "$state/install.sh"
  while [ $# -gt 0 ]; do
    case "$1" in
    -t) tag=$2 ;;
    io.keroack.act.prerequisites=*) key=${1#*=} ;;
    esac
    shift
  done
  echo "$key" > "$state/images/$key"
  cp "$state/images/$key" "$state/tags/$(name "$tag")"
  ;;
esac
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	return filepath.Join(state, "calls")
}

// The prerequisites image is tagged for the act scope it serves, so a scope's next build leaves
// its superseded one dangling, which Docker's own prune of act's images removes, while another
// scope at another pin keeps its own. An image of the same package set serves another scope
// without a build.
func TestThePrerequisitesImageIsTaggedForTheScopeItServes(t *testing.T) {
	calls := fakeDocker(t)
	lists, archives := t.TempDir(), t.TempDir()
	buildx := catalog.Artifact{URL: "https://buildx.invalid/docker-buildx", SHA256: strings.Repeat("b", 64)}
	steps := []struct {
		name, scope, script, frontend, platform string
		buildx                                  catalog.Artifact
		build                                   bool
		image, call                             string
	}{
		{"first build", "one", "install one", "frontend", "linux/amd64", buildx, true, "tag", "build"},
		{"identical inputs on the default Docker platform", "one", "install one", "frontend", "", buildx, true, "tag", ""},
		{"exact image across scopes", "two", "install one", "frontend", "linux/amd64", buildx, true, "tag", "image tag id-"},
		{"different frontend offline", "one", "install one", "new-frontend", "linux/amd64", buildx, false, "runner", ""},
		{"different frontend", "one", "install one", "new-frontend", "linux/amd64", buildx, true, "tag", "build"},
		{"different Buildx URL", "one", "install one", "new-frontend", "linux/amd64", catalog.Artifact{URL: "https://mirror.invalid/docker-buildx", SHA256: buildx.SHA256}, true, "tag", "build"},
		{"different Buildx checksum", "two", "install one", "frontend", "linux/amd64", catalog.Artifact{URL: buildx.URL, SHA256: strings.Repeat("c", 64)}, true, "tag", "build"},
		{"different apt script", "three", "install two", "frontend", "linux/amd64", buildx, true, "tag", "build"},
		{"Docker platform override offline", "three", "install two", "frontend", "linux/arm64", buildx, false, "tag", ""},
		{"Docker platform override online", "three", "install two", "frontend", "linux/arm64", buildx, true, "tag", ""},
	}
	tags := map[string]string{}
	for index, step := range steps {
		before, _ := os.ReadFile(calls)
		t.Setenv("DOCKER_DEFAULT_PLATFORM", step.platform)
		image, tag := JobImage("runner", step.frontend, step.buildx, steps[0].script+"\n", step.script+"\n", step.scope, step.build, lists, archives, io.Discard)
		after, _ := os.ReadFile(calls)
		if index == 0 {
			script, err := os.Stat(filepath.Join(filepath.Dir(calls), "install.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if script.Mode().Perm() != 0o600 {
				t.Errorf("apt bind mode %o differs from a private build under umask 077", script.Mode().Perm())
			}
			want := "ADD --checksum=sha256:" + strings.Repeat("b", 64) + " --chmod=755 https://buildx.invalid/docker-buildx /usr/local/lib/docker/cli-plugins/docker-buildx\n"
			if dockerfile, _ := os.ReadFile(filepath.Join(filepath.Dir(calls), "Dockerfile")); !strings.Contains(string(dockerfile), want) {
				t.Errorf("%s: the Dockerfile\n%s\nholds no %q", step.name, dockerfile, want)
			}
		}
		if !regexp.MustCompile(`^keroack\.invalid/act-prerequisites:[0-9a-f]{32}$`).MatchString(tag) {
			t.Fatalf("%s: tag %q", step.name, tag)
		}
		if previous, seen := tags[step.scope]; seen && previous != tag {
			t.Errorf("%s: the scope's tag moved from %s to %s", step.name, previous, tag)
		}
		tags[step.scope] = tag
		if want := map[string]string{"tag": tag, "runner": "runner"}[step.image]; image != want {
			t.Errorf("%s: jobs run on %q, want %q", step.name, image, want)
		}
		changes := ""
		for line := range strings.SplitSeq(strings.TrimPrefix(string(after), string(before)), "\n") {
			if strings.HasPrefix(line, "build") || strings.HasPrefix(line, "image tag") {
				changes += line + "\n"
			}
		}
		names := strings.Contains(strings.ReplaceAll(changes, "\n", " "), " "+tag+" ")
		if step.call == "" && changes != "" || step.call != "" && (!strings.HasPrefix(changes, step.call) || !names || step.call == "build" &&
			(!strings.Contains(changes, "--label io.keroack.cache.family=act") || !strings.Contains(changes, "--platform linux/amd64 "))) {
			t.Errorf("%s: docker changed %q, want %q naming %s", step.name, changes, step.call, tag)
		}
	}
	if tags["one"] == tags["two"] {
		t.Errorf("two scopes share %s", tags["one"])
	}
}

func TestPrerequisitesImageReuseRefusesChangedRecipeBytesOrTarget(t *testing.T) {
	calls := fakeDocker(t)
	lists, archives := t.TempDir(), t.TempDir()
	const tag = "keroack.invalid/act-prerequisites:scope"
	original := imageRecipe{"FROM scratch AS system\nFROM system AS extra\n", "install one\n", "system"}
	if got := reusePrerequisites("runner", tag, original, "linux/amd64", true, lists, archives, io.Discard); got != tag {
		t.Fatalf("fixture cannot seed a scope image: %s", got)
	}
	if actual, _ := os.ReadFile(calls); !strings.Contains(string(actual), "--target "+original.target+" ") {
		t.Fatalf("missing selected target in Docker arguments: %s", actual)
	}
	for _, file := range []struct{ name, contents string }{
		{"Dockerfile", original.dockerfile}, {"install.sh", original.script},
	} {
		actual, err := os.ReadFile(filepath.Join(filepath.Dir(calls), file.name))
		if err != nil || string(actual) != file.contents {
			t.Fatalf("Docker received %s = %q, %v", file.name, actual, err)
		}
	}
	for _, changed := range []imageRecipe{
		{original.dockerfile + "# different instructions\n", original.script, original.target},
		{original.dockerfile, original.script + "\n", original.target},
		{original.dockerfile, original.script, "extra"},
	} {
		if got := reusePrerequisites("runner", tag, changed, "linux/amd64", false, lists, archives, io.Discard); got != "runner" {
			t.Errorf("a changed recipe reused the stale scope tag: %+v", changed)
		}
	}
	if got := reusePrerequisites("runner", tag, original, "linux/arm64", false, lists, archives, io.Discard); got != "runner" {
		t.Errorf("a changed build platform reused the stale scope tag: %s", got)
	}
}

// doctor reports the prerequisites image missing when the scope's tag holds another package
// set's, as jobs then run on the runner image.
func TestDoctorMissesThePrerequisitesImageJobsDoNotRunOn(t *testing.T) {
	bin := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Skip("a POSIX script stands in for Docker")
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var report strings.Builder
	tag := "keroack.invalid/act-prerequisites:0123456789abcdef0123456789abcdef"
	Doctor(&report, Checkout{Root: t.TempDir()}, Settings{Image: "runner"}, Layout{}, "runner", tag, nil)
	if !strings.Contains(report.String(), "offline: missing the prerequisites image "+tag+"\n") {
		t.Errorf("doctor:\n%s", report.String())
	}
}
