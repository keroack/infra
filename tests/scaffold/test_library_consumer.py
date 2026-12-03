from pathlib import Path

import pytest

from conftest import commit_all, git, initialize_repository, posix, run


@pytest.mark.heavy
def test_full_oid_noneditable_uv_library_consumer(tmp_path: Path) -> None:
    library = tmp_path / "shared library"
    library_oid = initialize_repository(
        library,
        {
            "pyproject.toml": (
                "[project]\n"
                'name = "shared-library"\n'
                'version = "0.1.0"\n'
                'requires-python = ">=3.14"\n'
                "\n"
                "[build-system]\n"
                'requires = ["hatchling"]\n'
                'build-backend = "hatchling.build"\n'
                "\n"
                "[tool.hatch.build.targets.wheel]\n"
                'packages = ["src/shared_library"]\n'
            ),
            "src/shared_library/__init__.py": 'VALUE = "library-ok"\n',
        },
    )
    consumer = tmp_path / "consumer with spaces"
    initialize_repository(
        consumer,
        {
            "pyproject.toml": (
                "[project]\n"
                'name = "consumer"\n'
                'version = "0.1.0"\n'
                'requires-python = ">=3.14"\n'
                'dependencies = ["shared-library"]\n'
                "\n"
                "[tool.uv]\n"
                "package = false\n"
                "\n"
                "[tool.uv.sources]\n"
                "shared-library = { path = "
                '"third_party/acme/shared-library", editable = false }\n'
            )
        },
    )

    git(
        consumer,
        "submodule",
        "add",
        "--name",
        "acme/shared-library",
        posix(library),
        "third_party/acme/shared-library",
    )
    commit_all(consumer, "add full-oid library dependency")

    environment = {"UV_PROJECT_ENVIRONMENT": str(tmp_path / "consumer environment")}
    run(["uv", "lock", "--directory", consumer], cwd=consumer, env=environment)
    run(["uv", "sync", "--directory", consumer, "--locked"], cwd=consumer, env=environment)
    imported = run(
        [
            "uv",
            "run",
            "--directory",
            consumer,
            "--locked",
            "python",
            "-c",
            "import shared_library; print(shared_library.VALUE)",
        ],
        cwd=consumer,
        env=environment,
    )

    stage = git(consumer, "ls-files", "--stage", "third_party/acme/shared-library").stdout
    assert stage.startswith(f"160000 {library_oid} 0\t")
    assert imported.stdout.strip() == "library-ok"
