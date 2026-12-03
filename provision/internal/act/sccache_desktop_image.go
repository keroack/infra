package act

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/catalog"
	"github.com/keroack/infra/provision/internal/project"
)

// These are source inputs, not an additional toolchain definition. The existing
// installer reads the included catalog, verifies supply and builds the engine.
var desktopRequiredInputs = []string{"install.sh", "go.mod", "go.sum", "version.txt", "provision/catalog.json", "provision/cmd/keroack-provision/main.go"}
var desktopPinnedImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:+-]*@sha256:[a-f0-9]{64}$`)

func desktopSource(name string) bool {
	if path.Clean(name) != name || strings.ContainsAny(name, "\\\x00\r\n") || strings.HasPrefix(name, "/") {
		return false
	}
	if slices.Contains(desktopRequiredInputs, name) {
		return true
	}
	return (strings.HasPrefix(name, "provision/cmd/") || strings.HasPrefix(name, "provision/internal/")) &&
		!strings.Contains(name, "/testdata/") && !strings.HasSuffix(name, "_test.go") &&
		slices.Contains([]string{".go", ".json", ".toml"}, path.Ext(name))
}

// ReadDesktopImageInputs reads only tracked production inputs from an already
// admitted pinned checkout. It neither admits a checkout nor reads ignored settings.
func ReadDesktopImageInputs(root string) (map[string][]byte, error) {
	tracked, err := git(root, "ls-files", "--cached", "-z", "--", "install.sh", "go.mod", "go.sum", "version.txt", "provision/catalog.json", "provision/cmd/", "provision/internal/")
	if err != nil {
		return nil, err
	}
	inputs := map[string][]byte{}
	for _, name := range strings.Split(tracked, "\x00") {
		if !desktopSource(name) {
			continue
		}
		file, err := project.PhysicalFile(root, name)
		if err != nil {
			return nil, err
		}
		body, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		inputs[name] = body
	}
	return inputs, nil
}

// PlanDesktopImage snapshots an explicit tracked-input set. Only the existing act
// Linux/amd64 runner arrangement is supported until another platform is qualified. Its tag names
// the act scope it serves, as the prerequisites image's does, so a scope's next build leaves the
// one before dangling for Docker's own prune of act's images, while other scopes keep theirs.
func PlanDesktopImage(runner, frontend, platform, version, scope string, inputs map[string][]byte) (DesktopImage, error) {
	if !desktopPinnedImage.MatchString(runner) || !desktopPinnedImage.MatchString(frontend) || platform != "linux/amd64" || !desktopVersion.MatchString(version) || scope == "" {
		return DesktopImage{}, fmt.Errorf("Desktop sccache prerequisite: pinned runner/frontend, qualified linux/amd64 payload and its act scope")
	}
	for _, name := range desktopRequiredInputs {
		if _, ok := inputs[name]; !ok {
			return DesktopImage{}, fmt.Errorf("Desktop sccache prerequisite: tracked input %s", name)
		}
	}
	var pins struct{ Artifacts []catalog.Artifact }
	if err := json.Unmarshal(inputs["provision/catalog.json"], &pins); err != nil {
		return DesktopImage{}, err
	}
	digest := ""
	for _, artifact := range pins.Artifacts {
		if artifact.ID == "sccache-linux-x64" && artifact.Version == version {
			for _, file := range artifact.CriticalFiles {
				if file.Path == "sccache" {
					digest = file.SHA256
				}
			}
		}
	}
	if !desktopDigest.MatchString(digest) {
		return DesktopImage{}, fmt.Errorf("Desktop sccache prerequisite: catalog's pinned Linux executable digest/version")
	}
	recipe := "# syntax=" + frontend + "\n" +
		"# Native gap: the persistent Desktop controller needs the pinned installer payload and engine.\n" +
		"FROM " + runner + "\nCOPY . /opt/keroack/infra/\nWORKDIR /opt/keroack/infra\n" +
		"ENV KEROACK_CACHE_ROOT=/var/cache/keroack\n" +
		"RUN --mount=type=cache,id=keroack-sccache-bootstrap,target=/var/cache/keroack,sharing=locked \\\n" +
		"    sh install.sh --checkout /opt/keroack/infra install sccache --elevation never --root sccache=/opt/keroack/sccache \\\n" +
		"    && cp \"$(sh install.sh --checkout /opt/keroack/infra engine-path)\" /opt/keroack/engine\n"
	names := make([]string, 0, len(inputs))
	for name := range inputs {
		if !desktopSource(name) {
			return DesktopImage{}, fmt.Errorf("Desktop sccache input outside tracked production sources: %q", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	write := func(name string, body []byte) error {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			return err
		}
		_, err := archive.Write(body)
		return err
	}
	if err := write("Dockerfile", []byte(recipe)); err != nil {
		return DesktopImage{}, err
	}
	for _, name := range names {
		if err := write(name, inputs[name]); err != nil {
			return DesktopImage{}, err
		}
	}
	if err := archive.Close(); err != nil {
		return DesktopImage{}, err
	}
	key := hash(platform + ":" + buffer.String())
	return DesktopImage{tag: "keroack.invalid/sccache-desktop:" + hash(scope)[:32], key: key, version: version, platform: platform, digest: digest, context: buffer.Bytes()}, nil
}
