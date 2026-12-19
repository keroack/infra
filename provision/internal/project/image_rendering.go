package project

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	qualityWorkflow  = ".github/workflows/quality.yaml"
	imageWorkflow    = ".github/workflows/build-image.yaml"
	arcRunnerToken   = "__ARC_RUNNER__"
	defaultARCRunner = "ubuntu-24.04-2c-3g"
)

var (
	imageTargetPattern        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$`)
	arcRunnerPattern          = regexp.MustCompile(`^ubuntu-24\.04-[1-9][0-9]*c-[1-9][0-9]*g$`)
	workflowRunnerDescriptors = map[string]string{
		qualityWorkflow: ciDescriptor,
		imageWorkflow:   imageDescriptor,
	}
)

func parseARCRunner(descriptorPath string, data []byte) (string, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return "", fmt.Errorf("%s: %w", descriptorPath, err)
	}
	if raw == nil {
		return "", fmt.Errorf("%s: expected JSON object", descriptorPath)
	}
	value, ok := raw["runner"]
	if !ok {
		return defaultARCRunner, nil
	}
	var runner string
	if err := json.Unmarshal(value, &runner); err != nil || !arcRunnerPattern.MatchString(runner) {
		return "", fmt.Errorf("%s: invalid runner %s: must match %s", descriptorPath, bytes.TrimSpace(value), arcRunnerPattern.String())
	}
	return runner, nil
}

func readDescriptorRunner(root, descriptorPath string) (string, error) {
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(descriptorPath))); os.IsNotExist(err) {
		return defaultARCRunner, nil
	}
	path, err := PhysicalFile(root, descriptorPath)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return parseARCRunner(descriptorPath, data)
}

func renderARCRunner(data []byte, runner string) ([]byte, error) {
	if !arcRunnerPattern.MatchString(runner) {
		return nil, fmt.Errorf("invalid ARC runner %q: must match %s", runner, arcRunnerPattern.String())
	}
	if bytes.Count(data, []byte(arcRunnerToken)) != 1 {
		return nil, fmt.Errorf("workflow template must contain exactly one %s token", arcRunnerToken)
	}
	return bytes.ReplaceAll(data, []byte(arcRunnerToken), []byte(runner)), nil
}

func imageStageEntry(inventory []byte, name string) (mode, oid string) {
	for record := range bytes.SplitSeq(inventory, []byte{0}) {
		metadata, path, _ := bytes.Cut(record, []byte{'\t'})
		if string(path) == name {
			if fields := strings.Fields(string(metadata)); len(fields) == 3 && fields[2] == "0" {
				return fields[0], fields[1]
			}
			break
		}
	}
	return "", ""
}

type stageImageDescriptor struct {
	Images map[string]struct {
		Paths []json.RawMessage `json:"build_paths"`
	}
}

func readStagedImageDescriptor(root string, git []string) (inventory, blob []byte, descriptor stageImageDescriptor, ok bool, err error) {
	inventory, err = readGit(root, git, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, nil, descriptor, false, err
	}
	mode, oid := imageStageEntry(inventory, imageDescriptor)
	if mode != "100644" && mode != "100755" {
		return inventory, nil, descriptor, false, nil
	}
	blob, err = readGit(root, git, "cat-file", "blob", oid)
	if err != nil {
		return nil, nil, descriptor, false, err
	}
	// Legacy rendering accepts descriptor presence without validating its contents.
	_ = json.Unmarshal(blob, &descriptor)
	return inventory, blob, descriptor, true, nil
}

func multiImageTargets(descriptor stageImageDescriptor) []string {
	if len(descriptor.Images) <= 1 {
		return nil
	}
	targets := slices.Sorted(maps.Keys(descriptor.Images))
	for _, target := range targets {
		if !imageTargetPattern.MatchString(target) {
			return nil
		}
	}
	return targets
}

func hasScopedBuildPaths(descriptor stageImageDescriptor) bool {
	for _, target := range descriptor.Images {
		for _, path := range target.Paths {
			if bytes.HasPrefix(bytes.TrimSpace(path), []byte{'{'}) {
				return true
			}
		}
	}
	return false
}

// Scoped rendering and its workflow drift check share one index inventory.
// Multi-image repositories without scoped siblings render per-target archive uploads
// natively from the working tree when present (falling back to the staged descriptor
// only when absent) without requiring jq or stage-zero workflow staging.
func scopedImageWorkflow(root string, git []string, selected source) (data []byte, drift bool, err error) {
	inventory, blob, descriptor, ok, err := readStagedImageDescriptor(root, git)
	if err != nil {
		return nil, false, err
	}
	if ok && hasScopedBuildPaths(descriptor) {
		return renderScopedImageWorkflow(root, git, selected, inventory)
	}
	descriptorData := blob
	if _, statErr := os.Lstat(filepath.Join(root, filepath.FromSlash(imageDescriptor))); statErr == nil {
		path, err := PhysicalFile(root, imageDescriptor)
		if err != nil {
			return nil, false, err
		}
		descriptorData, err = os.ReadFile(path)
		if err != nil {
			return nil, false, err
		}
	} else if !os.IsNotExist(statErr) {
		return nil, false, statErr
	}
	if descriptorData == nil {
		return nil, false, nil
	}
	var active stageImageDescriptor
	_ = json.Unmarshal(descriptorData, &active)
	if targets := multiImageTargets(active); len(targets) > 0 {
		runner, err := parseARCRunner(imageDescriptor, descriptorData)
		if err != nil {
			return nil, false, err
		}
		workflow, err := renderMultiImageWorkflow(selected, targets, runner)
		return workflow, false, err
	}
	return nil, false, nil
}

func renderMultiImageWorkflow(selected source, targets []string, runner string) ([]byte, error) {
	template, err := selected.read("scaffold/templates/toolchain/images/" + imageWorkflow)
	if err != nil {
		return nil, fmt.Errorf("pinned Infra image workflow template: %w", err)
	}
	renderedTemplate, err := renderARCRunner(template.data, runner)
	if err != nil {
		return nil, err
	}
	pin := selected.revision()
	lines := strings.Split(strings.TrimSuffix(string(renderedTemplate), "\n"), "\n")
	var out strings.Builder
	dispatches, actions, uploads := 0, 0, 0
	inUpload, uploadUses := false, ""
	for _, line := range lines {
		if inUpload {
			if strings.HasPrefix(line, "        uses: actions/upload-artifact@") {
				uploadUses = line
				continue
			}
			if line == "      - name: Upload the image receipt" {
				if uploadUses == "" {
					return nil, fmt.Errorf("invalid image workflow template: missing upload-artifact action")
				}
				for _, target := range targets {
					fmt.Fprintf(&out, "      - name: Upload the %s image archive\n", target)
					fmt.Fprintf(&out, "        if: fromJSON(steps.images.outputs.archives || '{}')['%s'] != null\n", target)
					out.WriteString(uploadUses + "\n")
					out.WriteString("        with:\n")
					fmt.Fprintf(&out, "          path: ${{ fromJSON(steps.images.outputs.archives || '{}')['%s'] }}\n", target)
					out.WriteString("          archive: false\n")
					out.WriteString("          retention-days: 1\n")
					out.WriteString("          if-no-files-found: error\n")
				}
				inUpload = false
				out.WriteString(line + "\n")
				continue
			}
			continue
		}
		if line == "    inputs:" {
			dispatches++
			out.WriteString(line + "\n")
			out.WriteString("      targets:\n")
			out.WriteString("        description: Space-separated image targets to build; empty builds every declared image.\n")
			out.WriteString("        required: false\n")
			out.WriteString("        default: \"\"\n")
			out.WriteString("        type: string\n")
			continue
		}
		if line == "      - name: Upload the image archive" {
			uploads++
			inUpload = true
			continue
		}
		out.WriteString(strings.ReplaceAll(line, "__INFRA_COMMIT__", pin) + "\n")
		if strings.HasPrefix(line, "          verify-reproducibility: ") {
			actions++
			out.WriteString("          targets: ${{ inputs.targets }}\n")
		}
	}
	if dispatches != 1 || actions != 1 || uploads != 1 || inUpload || uploadUses == "" {
		return nil, fmt.Errorf("invalid image workflow template")
	}
	return []byte(out.String()), nil
}

func renderScopedImageWorkflow(root string, git []string, selected source, inventory []byte) ([]byte, bool, error) {
	paths := []string{"tools/internal/images/scoped.sh", "tools/cmd/images/descriptor.jq", "scaffold/templates/toolchain/images/" + imageWorkflow}
	var files []sourceFile
	for _, name := range paths {
		file, err := selected.read(name)
		if err != nil {
			return nil, false, fmt.Errorf("pinned Infra scoped image inputs: %w", err)
		}
		files = append(files, file)
	}
	cmd := exec.Command("bash", "--noprofile", "--norc", "-euo", "pipefail", "-c",
		string(files[0].data)+"\nscoped_render_index \"$@\"", filepath.Base(paths[0]), string(files[1].data), string(files[2].data), selected.revision())
	cmd.Dir = root
	cmd.Env = append(git, "BASH_ENV=")
	cmd.Stdin = bytes.NewReader(inventory)
	var diagnostics strings.Builder
	cmd.Stderr = &diagnostics
	workflow, err := cmd.Output()
	if err != nil {
		return nil, false, fmt.Errorf("render scoped image workflow: %w: %s", err, strings.TrimSpace(diagnostics.String()))
	}
	mode, oid := imageStageEntry(inventory, imageWorkflow)
	if mode != fmt.Sprintf("100%03o", files[2].mode.Perm()) {
		return workflow, true, nil
	}
	staged, err := readGit(root, git, "cat-file", "blob", oid)
	return workflow, !bytes.Equal(staged, workflow), err
}
