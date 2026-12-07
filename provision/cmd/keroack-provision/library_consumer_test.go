package main_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
)

func TestHeavyLibraryConsumerFullOIDNonEditableUV(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	library := filepath.Join(tmpDir, "shared library")
	libraryOID := infratest.InitGitRepo(t, library, map[string]string{
		"pyproject.toml": "[project]\n" +
			`name = "shared-library"` + "\n" +
			`version = "0.1.0"` + "\n" +
			`requires-python = ">=3.14"` + "\n" +
			"\n" +
			"[build-system]\n" +
			`requires = ["hatchling"]` + "\n" +
			`build-backend = "hatchling.build"` + "\n" +
			"\n" +
			"[tool.hatch.build.targets.wheel]\n" +
			`packages = ["src/shared_library"]` + "\n",
		"src/shared_library/__init__.py": `VALUE = "library-ok"` + "\n",
	})

	consumer := filepath.Join(tmpDir, "consumer with spaces")
	infratest.InitGitRepo(t, consumer, map[string]string{
		"pyproject.toml": "[project]\n" +
			`name = "consumer"` + "\n" +
			`version = "0.1.0"` + "\n" +
			`requires-python = ">=3.14"` + "\n" +
			`dependencies = ["shared-library"]` + "\n" +
			"\n" +
			"[tool.uv]\n" +
			"package = false\n" +
			"\n" +
			"[tool.uv.sources]\n" +
			`shared-library = { path = "third_party/acme/shared-library", editable = false }` + "\n",
	})

	infratest.Git(
		t,
		consumer,
		"submodule",
		"add",
		"--name",
		"acme/shared-library",
		infratest.PosixPath(library),
		"third_party/acme/shared-library",
	)
	infratest.GitCommitAll(t, consumer, "add full-oid library dependency")

	env := map[string]string{
		"UV_PROJECT_ENVIRONMENT": filepath.Join(tmpDir, "consumer environment"),
	}
	infratest.RunCmd(t, infratest.CmdOptions{Dir: consumer, Env: env}, "uv", "lock", "--directory", consumer)
	infratest.RunCmd(t, infratest.CmdOptions{Dir: consumer, Env: env}, "uv", "sync", "--directory", consumer, "--locked")
	imported := infratest.RunCmd(
		t,
		infratest.CmdOptions{Dir: consumer, Env: env},
		"uv",
		"run",
		"--directory",
		consumer,
		"--locked",
		"python",
		"-c",
		"import shared_library; print(shared_library.VALUE)",
	)

	stage := infratest.Git(t, consumer, "ls-files", "--stage", "third_party/acme/shared-library").Stdout
	wantPrefix := fmt.Sprintf("160000 %s 0\t", libraryOID)
	if !strings.HasPrefix(stage, wantPrefix) {
		t.Fatalf("expected gitlink stage prefix %q, got %q", wantPrefix, stage)
	}
	if got := strings.TrimSpace(imported.Stdout); got != "library-ok" {
		t.Fatalf("expected imported VALUE %q, got %q", "library-ok", got)
	}
}
