package act

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

// Prerequisites renders the common apt packages and the checkout's selected Ubuntu apt packages
// for each release. Installed packages live outside the cache mounts, so the runner image carries
// them. With a snapshot, apt reads only Ubuntu's sources as they stood at that snapshot.
func Prerequisites(cat *catalog.Catalog, selected ...catalog.Package) string {
	var bindings []catalog.PlatformBinding
	releases := map[string]bool{}
	for _, pkg := range cat.Packages {
		binding, ok := pkg.PlatformBindings["linux-x64"]
		if ok && (binding.Backend == catalog.BackendAPT || binding.Backend == catalog.BackendManagedDirect) && binding.DockerAptRepository == nil {
			if binding.Backend == catalog.BackendAPT && len(binding.InstallIDs) == 0 &&
				slices.ContainsFunc(selected, func(other catalog.Package) bool { return other.ID == pkg.ID }) {
				binding.InstallIDs = binding.NativeInstallIDs(pkg.ID)
			}
			bindings = append(bindings, binding)
			for release := range binding.ReleaseOverrides {
				releases[release] = true
			}
		}
	}
	packages := func(release string) string {
		set := map[string]bool{}
		for _, binding := range bindings {
			ids, ok := binding.ReleaseOverrides[release]
			if !ok {
				ids = binding.InstallIDs
			}
			for _, id := range ids {
				set[id] = true
			}
		}
		return strings.Join(slices.Sorted(maps.Keys(set)), " ")
	}
	if packages("") == "" {
		return ""
	}
	setup, options := "", ""
	if cat.AptSnapshot != "" {
		// Ubuntu's dated archive serves both architectures. APT can refresh live
		// ports lists without making those lists available to a snapshot install.
		setup = fmt.Sprintf(`snapshot_sources=$(mktemp --suffix=.sources) || exit
function clean_snapshot() {
  local status=$?
  if ! unlink -- "$snapshot_sources" && ((status == 0)); then status=1; fi
  exit "$status"
}
trap clean_snapshot EXIT
awk -v uri='https://snapshot.ubuntu.com/ubuntu/%s/' '
  tolower($0) ~ /^uris[[:blank:]]*:/ { print "URIs: " uri; folded = 1; next }
  /^#/ { print; next }
  folded && /^[[:blank:]]/ { next }
  { folded = 0; print }
' /etc/apt/sources.list.d/ubuntu.sources > "$snapshot_sources" || exit
`, cat.AptSnapshot)
		options = ` -o Dir::Etc::sourcelist="$snapshot_sources" -o Dir::Etc::sourceparts=- -o APT::Update::Error-Mode=any`
	}
	lines := []string{
		"# Native gap: The catalog's apt bindings select packages by Ubuntu release.",
		"# shellcheck shell=bash",
		". /etc/os-release",
		`case "${VERSION_CODENAME:-}" in`,
	}
	for _, release := range slices.Sorted(maps.Keys(releases)) {
		lines = append(lines, "  "+release+") set -- "+packages(release)+" ;;")
	}
	return strings.Join(append(lines, "  *) set -- "+packages("")+" ;;", "esac",
		"export DEBIAN_FRONTEND=noninteractive",
		setup+"function apt_get() {", "  apt-get"+options+` "$@"`, "}",
		`apt_get install -y -qq --no-install-recommends "$@" > /dev/null ||`,
		`  { apt_get update -qq && apt_get install -y -qq --no-install-recommends "$@" > /dev/null; }`), "\n") + "\n"
}

// ImagePins are the shared system stage's catalog inputs.
func ImagePins(cat *catalog.Catalog) (runner, frontend string, buildx catalog.Artifact, err error) {
	runner = strings.TrimPrefix(cat.Artifacts["runner-image-linux-x64"].URL, "oci://")
	frontend = strings.TrimPrefix(cat.Artifacts["dockerfile-frontend-image-linux-x64"].URL, "oci://")
	buildx = cat.Artifacts["buildx-linux-x64"]
	if runner == "" || frontend == "" || buildx.URL == "" || buildx.SHA256 == "" {
		err = fmt.Errorf("the catalog names no runner image, Dockerfile frontend or verified Buildx client")
	}
	return
}

const systemStage = "system"

func systemRecipe(runner, frontend string, buildx catalog.Artifact, scriptPath, mounts string) string {
	return fmt.Sprintf("# syntax=%s\n", frontend) + buildxStage(runner, systemStage, buildx) + prerequisitesStep(scriptPath, mounts)
}

func buildxStage(runner, stage string, buildx catalog.Artifact) string {
	return fmt.Sprintf(`FROM %s AS %s
ADD --checksum=sha256:%s --chmod=755 %s /usr/local/lib/docker/cli-plugins/docker-buildx
`, runner, stage, buildx.SHA256, buildx.URL)
}

func prerequisitesStep(scriptPath, mounts string) string {
	return fmt.Sprintf(`RUN --mount=type=bind,source=%s,target=/tmp/keroack-prerequisites.sh \
%s    bash /tmp/keroack-prerequisites.sh
`, scriptPath, mounts)
}

type imageRecipe struct {
	dockerfile, script, target string
}

func (r imageRecipe) reuseLabel(platform string) string {
	return hash(strings.Join([]string{"act-prerequisites", r.dockerfile, r.script, r.target, platform}, "\x00"))
}

// JobImage is the image jobs run on: the runner image with the prerequisites installed and the
// image pipeline's pinned Buildx client, built once per package set by BuildKit, through the
// catalog's Dockerfile frontend, with apt's lists and downloads bound in, so it holds neither. Its
// tag names the act scope it serves, so a scope's next package set leaves the one before dangling
// for Docker's own prune of act's images, while other scopes keep theirs; an image of the package
// set another scope built serves without a build. It is the runner image when there is nothing to
// install, or when the scope's image is neither present nor built (offline, or the build failed);
// tag names the prerequisites image whenever there is one to want.
func JobImage(runner, frontend string, buildx catalog.Artifact, common, script, scope string, build bool, lists, archives string, stderr io.Writer) (image, tag string) {
	if script == "" {
		return runner, ""
	}
	tag = "keroack.invalid/act-prerequisites:" + hash(scope)[:32]
	const mounts = `    --mount=type=bind,from=lists,target=/var/lib/apt/lists,rw \
    --mount=type=bind,from=archives,target=/var/cache/apt/archives,rw \
`
	recipe := imageRecipe{systemRecipe(runner, frontend, buildx, "install.sh", mounts), script, systemStage}
	if common != "" && common != script {
		// Keep the first RUN identical across checkouts. Apt skips packages already installed.
		recipe.script = common
		recipe.dockerfile += "RUN \\\n" + mounts + "    <<'KEROACK_APT' bash\n" + script + "KEROACK_APT\n"
	}
	return reusePrerequisites(runner, tag, recipe, jobPlatform, build, lists, archives, stderr), tag
}

func reusePrerequisites(runner, tag string, recipe imageRecipe, platform string, build bool, lists, archives string, stderr io.Writer) string {
	key := recipe.reuseLabel(platform)
	held, err := exec.Command("docker", "image", "inspect", "--format", `{{index .Config.Labels "io.keroack.act.prerequisites"}}`, "--", tag).Output()
	if err == nil && strings.TrimSpace(string(held)) == key {
		return tag
	}
	if !build {
		return runner
	}
	built, _ := exec.Command("docker", "image", "ls", "--quiet", "--filter", "label=io.keroack.act.prerequisites="+key).Output()
	if ids := strings.Fields(string(built)); len(ids) > 0 && exec.Command("docker", "image", "tag", ids[0], tag).Run() == nil {
		return tag
	}
	fmt.Fprintf(stderr, "act: preinstalling the runner image prerequisites as %s\n", tag)
	context, err := os.MkdirTemp("", "act-prerequisites.")
	if err != nil {
		return runner
	}
	defer os.RemoveAll(context)
	// BuildKit includes the bind source mode in the cache key. Keep it stable across umasks.
	if os.WriteFile(filepath.Join(context, "install.sh"), []byte(recipe.script), 0o600) != nil ||
		os.WriteFile(filepath.Join(context, "Dockerfile"), []byte(recipe.dockerfile), 0o644) != nil {
		return runner
	}
	if os.MkdirAll(lists, 0o755) != nil || os.MkdirAll(filepath.Join(archives, "partial"), 0o755) != nil {
		return runner
	}
	command := exec.Command("docker", "build", "-q", "--platform", platform, "--target", recipe.target, "--label", "io.keroack.cache.family=act",
		"--label", "io.keroack.act.prerequisites="+key, "--build-context", "lists="+lists,
		"--build-context", "archives="+archives, "-t", tag, context)
	command.Stderr = stderr
	if command.Run() == nil {
		return tag
	}
	fmt.Fprintln(stderr, "act: the prerequisites image could not be built; jobs install them themselves")
	return runner
}
