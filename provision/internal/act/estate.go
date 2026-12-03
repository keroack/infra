package act

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
)

const estateRecipe = "tools/cmd/images/job"

type warmingInputs struct {
	ClusterCommit string            `json:"cluster_commit"`
	SHA256        map[string]string `json:"sha256"`
	Capabilities  []string          `json:"capabilities"`
}

var gitCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// EstateImage renders the committed recipe against its frozen cluster inputs and Infra catalog.
func EstateImage(root string, check bool) error {
	cat, err := catalog.Load(filepath.Join(root, "provision", "catalog.json"))
	if err != nil {
		return err
	}
	runner, frontend, buildx, err := ImagePins(cat)
	if err != nil {
		return err
	}
	armRunner := strings.TrimPrefix(cat.Artifacts["runner-image-linux-arm64"].URL, "oci://")
	armBuildx := cat.Artifacts["buildx-linux-arm64"]
	if armRunner == "" || armBuildx.URL == "" || armBuildx.SHA256 == "" || armBuildx.Version != buildx.Version {
		return fmt.Errorf("the catalog requires an arm64 runner image and verified Buildx at the estate version")
	}
	dir := filepath.Join(root, estateRecipe)
	record, err := os.ReadFile(filepath.Join(dir, "warming", "inputs.json"))
	if err != nil {
		return err
	}
	var inputs warmingInputs
	if err := json.Unmarshal(record, &inputs); err != nil {
		return fmt.Errorf("warming inputs.json: %w", err)
	}
	files := []string{".pre-commit-config.yaml", "pyproject.toml", "uv.lock"}
	if !gitCommit.MatchString(inputs.ClusterCommit) || len(inputs.SHA256) != len(files) ||
		len(inputs.Capabilities) == 0 || !slices.IsSorted(inputs.Capabilities) ||
		len(slices.Compact(slices.Clone(inputs.Capabilities))) != len(inputs.Capabilities) {
		return fmt.Errorf("warming inputs.json requires a full cluster commit, three raw digests and sorted unique capabilities")
	}
	var checks strings.Builder
	for _, file := range files {
		bytes, err := os.ReadFile(filepath.Join(dir, "warming", file))
		if err != nil {
			return err
		}
		digest := hash(string(bytes))
		if inputs.SHA256[file] != digest {
			return fmt.Errorf("frozen warming input %s differs from inputs.json", file)
		}
		fmt.Fprintf(&checks, "%s  %s\n", digest, file)
	}
	fmt.Fprintf(&checks, "%s  inputs.json\n%s  /mnt/keroack-infra/provision/catalog.json\n", hash(string(record)), cat.Digest)
	var selection strings.Builder
	for _, capability := range inputs.Capabilities {
		if _, ok := cat.Capabilities[capability]; !ok {
			return fmt.Errorf("unknown warming capability %q", capability)
		}
		selection.WriteString(" --capability " + capability)
	}
	dockerfile := fmt.Sprintf("# syntax=%s\n", frontend) +
		buildxStage(runner, "system-amd64", buildx) + buildxStage(armRunner, "system-arm64", armBuildx) +
		"FROM system-${TARGETARCH} AS " + systemStage + "\n" + prerequisitesStep(estateRecipe+"/install.sh", "") +
		fmt.Sprintf(estateStage, systemStage, cat.Digest, inputs.SHA256["uv.lock"], estateRecipe, checks.String(), selection.String())
	for _, output := range []struct{ name, contents string }{
		{"Dockerfile", dockerfile}, {"install.sh", Prerequisites(cat)},
	} {
		path := filepath.Join(dir, output.name)
		if check {
			actual, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if string(actual) != output.contents {
				return fmt.Errorf("generated recipe drift: %s", path)
			}
		} else if err := os.WriteFile(path, []byte(output.contents), 0o644); err != nil {
			return err
		}
	}
	return nil
}

const estateStage = `
FROM %s AS job
ENV HOME=/var/tmp/keroack-job-image/home \
    XDG_DATA_HOME=/var/tmp/keroack-job-image/data \
    XDG_STATE_HOME=/var/tmp/keroack-job-image/state \
    KEROACK_CACHE_ROOT=/var/tmp/keroack-job-image/cache
ENV XDG_CACHE_HOME=${KEROACK_CACHE_ROOT} \
    KEROACK_JOB_IMAGE_CATALOG=%s \
    KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256=%s \
    KEROACK_JOB_IMAGE_HOOK_HOME=${KEROACK_CACHE_ROOT}/pre-commit
ENV PRE_COMMIT_HOME=${KEROACK_JOB_IMAGE_HOOK_HOME}

USER root
RUN install -d -o 1002 -g 1002 "$HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$KEROACK_CACHE_ROOT" "$PRE_COMMIT_HOME"
COPY --chown=1002:1002 %s/warming/ /var/tmp/keroack-job-image/warming/
USER 1002:1002

RUN --mount=type=bind,source=.,target=/mnt/keroack-infra <<'WARM'
#!/bin/bash
# Native gap: Warming requires the native provisioner and locked pre-commit in their final paths.
set -euo pipefail
cd /var/tmp/keroack-job-image/warming
sha256sum --check --strict <<'INPUTS'
%sINPUTS
git init -q

publication="$(mktemp -d "$KEROACK_CACHE_ROOT/publication.XXXXXX")"
trap 'rm -rf -- "$publication"' EXIT
: > "$publication/env"
: > "$publication/path"
GITHUB_ACTIONS=true GITHUB_ENV="$publication/env" GITHUB_PATH="$publication/path" \
  bash /mnt/keroack-infra/provision/packages.sh install --package-execution ci --elevation never%s
bash /mnt/keroack-infra/provision/packages.sh engine-info > "$XDG_STATE_HOME/provision-engine.info"

while IFS= read -r directory; do
  export PATH="$directory:$PATH"
done < "$publication/path"
unset UV_PYTHON UV_PYTHON_INSTALL_DIR
while IFS='=' read -r name value; do
  case "$name" in
    UV_PYTHON|UV_PYTHON_INSTALL_DIR) export "$name=$value" ;;
  esac
done < "$publication/env"
: "${UV_PYTHON:?}" "${UV_PYTHON_INSTALL_DIR:?}"
export UV_PROJECT_ENVIRONMENT="$PWD/.venv"
uv sync --locked
uv run --locked pre-commit install-hooks
WARM
`
