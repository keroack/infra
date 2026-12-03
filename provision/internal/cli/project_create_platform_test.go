package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// platformCreationSource commits a toolchain whose templates carry platform trees and
// platform blocks, the contract platform selection owns.
func platformCreationSource(t *testing.T) string {
	t.Helper()
	source := creationSource(t)
	registry := strings.Replace(refreshRegistry, "[[modes]]", `[platforms.linux]
label = "Linux"
runner = "ubuntu-24.04"
host = "linux"
timeout = 20

[platforms.web]
label = "Web"
runner = "ubuntu-24.04"
host = "linux"
timeout = 20

[[modes]]`, 1)
	registry = strings.Replace(registry, "[toolchains.alpha]", `[toolchains.multi]
markers = [{ file = "multi.toml" }]
validation = ["scaffold/agents/multi.md"]
layers = ["toolchain/multi"]
trees = true
[toolchains.multi.targets.linux]
commands = ["true"]
[toolchains.multi.targets.web]
commands = ["true"]
[starters.multi]
toolchain = "multi"
layers = ["starter/multi"]
[toolchains.alpha]`, 1)
	refreshWrite(t, source, "scaffold/templates/registry.toml", registry)
	for name, text := range map[string]string{
		"scaffold/agents/multi.md":                              "multi\n",
		"scaffold/templates/starter/multi/multi.toml":           "",
		"scaffold/templates/toolchain/multi/.keroack/agents.md": "## __PROJECT_TITLE__\n",
		"scaffold/templates/toolchain/multi/pyproject.toml":     "[project]\nname = \"__PYTHON_DISTRIBUTION_NAME__\"\nversion = \"0.0.0\"\nrequires-python = \">=3.14\"\n",
		"scaffold/templates/toolchain/multi/README.md":          "# __PROJECT_TITLE__\n# __IF_PLATFORM_LINUX__\nlinux only\n# __END_PLATFORM__\n# __IF_PLATFORM_WEB__\nweb only\n# __END_PLATFORM__\n",
		"scaffold/templates/toolchain/multi/linux/runner.txt":   "linux runner\n",
		"scaffold/templates/toolchain/multi/web/runner.txt":     "web runner\n",
	} {
		refreshWrite(t, source, name, text)
	}
	refreshGit(t, source, "add", ".")
	refreshGit(t, source, "commit", "-qm", "platform source")
	return source
}

// Creation selects platforms through the committed registry and committed templates
// only: dirty, staged and ignored source worktree files change nothing.
func TestHeavyProjectCreateUsesCommittedPlatformSource(t *testing.T) {
	source := platformCreationSource(t)
	registry := filepath.Join(source, "scaffold/templates/registry.toml")
	dirty := strings.Replace(string(fileContent(t, registry)), "[toolchains.alpha]", "[toolchains.multi.targets.windows]\n[toolchains.alpha]", 1)
	if err := os.WriteFile(registry, []byte(dirty), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshWrite(t, source, "scaffold/templates/toolchain/multi/windows/runner.txt", "dirty windows runner\n")
	refreshWrite(t, source, "scaffold/templates/toolchain/multi/web/runner.txt", "staged web runner\n")
	refreshGit(t, source, "add", "--", "scaffold/templates/toolchain/multi/web/runner.txt")
	refreshWrite(t, source, "scaffold/templates/toolchain/multi/README.md", "# dirty README\n")
	refreshWrite(t, source, ".git/info/exclude", "scaffold/templates/toolchain/multi/ignored.txt\n")
	refreshWrite(t, source, "scaffold/templates/toolchain/multi/ignored.txt", "ignored decoy\n")
	root := filepath.Join(t.TempDir(), "project")
	status, _, stderr := creationRun(t, source, root, "multi", "--platforms", "web")
	if status != 0 {
		t.Fatalf("creation: %d %s", status, stderr)
	}
	if marker := string(fileContent(t, filepath.Join(root, ".keroack/project.toml"))); strings.Contains(marker, "platforms") {
		t.Fatalf("the marker stores the selection its trees hold: %s", marker)
	}
	for name, want := range map[string]string{
		"web/runner.txt": "web runner\n",
		"README.md":      "# Project\nweb only\n",
	} {
		if got := string(fileContent(t, filepath.Join(root, filepath.FromSlash(name)))); got != want {
			t.Fatalf("%s: %q", name, got)
		}
	}
	for _, name := range []string{"linux/runner.txt", "windows/runner.txt", "ignored.txt"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Fatalf("%s rendered from an uncommitted source", name)
		}
	}
}

// Creation starts no Git maintenance: a detached one would outlive it, repacking objects in a
// project a test or a caller then reads or removes.
func TestHeavyProjectCreateStartsNoGitMaintenance(t *testing.T) {
	source := platformCreationSource(t)
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	root := filepath.Join(t.TempDir(), "project")
	if status, _, stderr := creationRun(t, source, root, "multi", "--platforms", "web"); status != 0 {
		t.Fatalf("creation: %d %s", status, stderr)
	}
	for _, line := range strings.Split(string(fileContent(t, trace)), "\n") {
		if strings.Contains(line, "run_command:") && (strings.Contains(line, " maintenance ") || strings.Contains(line, " gc ")) {
			t.Errorf("creation started %s", line)
		}
	}
}

func fileContent(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
