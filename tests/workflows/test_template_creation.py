import os
from pathlib import Path

import pytest
import yaml

from conftest import REPOSITORY_ROOT, bash, bash_pwd, make_executable

pytestmark = pytest.mark.heavy


@pytest.mark.parametrize(
    ("job", "starter", "platform", "runner_os", "directory"),
    [
        ("dart-template", "dart-tui", "linux", "Linux", "dart-template"),
        ("dart-template", "dart-tui", "macos", "macOS", "dart-template"),
        ("dart-template", "dart-tui", "windows", "Windows", "dart-template"),
        ("flutter-template-quality", "flutter-app", "all", "Linux", "flutter-template"),
        ("flutter-template-build", "flutter-app", "android", "Linux", "flutter-template"),
        ("flutter-template-build", "flutter-app", "ios", "macOS", "flutter-template"),
        ("flutter-template-build", "flutter-app", "linux", "Linux", "flutter-template"),
        ("flutter-template-build", "flutter-app", "macos", "macOS", "flutter-template"),
        ("flutter-template-build", "flutter-app", "web", "Linux", "flutter-template"),
        ("flutter-template-build", "flutter-app", "windows", "Windows", "flutter-template"),
    ],
)
@pytest.mark.parametrize(("installer_status", "engine_status"), [(0, 0), (41, 0), (0, 42)])
def test_hosted_creation_uses_the_checkout_engine_without_an_application_sdk(
    tmp_path: Path,
    job: str,
    starter: str,
    platform: str,
    runner_os: str,
    directory: str,
    installer_status: int,
    engine_status: int,
) -> None:
    jobs = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]
    family = "Dart" if starter == "dart-tui" else "Flutter"
    step = next(
        step
        for step in jobs[job]["steps"]
        if step["name"] == f"Scaffold {family} template without an application SDK"
    )
    checkout = tmp_path / "infra checkout with spaces"
    checkout.mkdir()
    source = bash_pwd(checkout)
    installer_log = tmp_path / "installer arguments"
    engine_log = tmp_path / "engine arguments"
    forbidden_log = tmp_path / "unexpected commands"
    git_log = tmp_path / "git arguments"
    make_executable(
        checkout / "install.sh",
        "#!/bin/sh\n"
        'printf \'%s\\0\' "$@" > "$INSTALLER_LOG"\n'
        "printf '%s\\n' \"$ENGINE_PATH\"\n"
        'exit "$INSTALLER_STATUS"\n',
    )
    engine = tmp_path / "engine cache with spaces" / "keroack-provision"
    engine.parent.mkdir()
    make_executable(
        engine, '#!/bin/bash\nprintf \'%s\\0\' "$@" > "$ENGINE_LOG"\nexit "$ENGINE_STATUS"\n'
    )
    commands = tmp_path / "fake commands"
    commands.mkdir()
    for command in ("dart", "flutter", "keroack-provision"):
        make_executable(
            commands / command, '#!/bin/bash\nprintf \'%s\\n\' "$0" >> "$FORBIDDEN_LOG"\nexit 91\n'
        )
    # The engine's create makes the project with its every file staged, which the step commits.
    make_executable(commands / "git", '#!/bin/bash\nprintf \'%s\\0\' "$@" > "$GIT_LOG"\n')
    runner_temp = str(tmp_path / "runner temp with spaces")
    destination = f"{runner_temp}/{directory}"
    expected_source = source
    expected_destination = destination
    if runner_os == "Windows":
        runner_temp = r"D:\runner temp with spaces"
        destination = f"{runner_temp}/{directory}"
        expected_source = "C:/infra checkout with spaces"
        expected_destination = f"D:/runner temp with spaces/{directory}"
    make_executable(
        commands / "cygpath",
        "#!/bin/bash\n"
        '[[ "$1" == -am && "$2" == -- ]] || exit 92\n'
        'case "$3" in\n'
        '  "$SOURCE") printf \'%s\\n\' "$NATIVE_SOURCE" ;;\n'
        '  "$DESTINATION") printf \'%s\\n\' "$NATIVE_DESTINATION" ;;\n'
        "  *) exit 93 ;;\n"
        "esac\n",
    )
    script = tmp_path / "create.sh"
    script.write_text(
        "#!/bin/bash\nset -e -o pipefail\n" + step["run"] + '\nprintf "step completed\\n"\n'
    )
    result = bash(
        script,
        cwd=checkout,
        env={
            "PATH": f"{commands}{os.pathsep}{os.environ['PATH']}",
            "RUNNER_OS": runner_os,
            "RUNNER_TEMP": runner_temp,
            **{
                key: value.replace("${{ matrix.platform }}", platform)
                for key, value in step.get("env", {}).items()
            },
            "INSTALLER_LOG": str(installer_log),
            "ENGINE_LOG": str(engine_log),
            "FORBIDDEN_LOG": str(forbidden_log),
            "GIT_LOG": str(git_log),
            "ENGINE_PATH": str(engine),
            "INSTALLER_STATUS": str(installer_status),
            "ENGINE_STATUS": str(engine_status),
            "SOURCE": source,
            "DESTINATION": destination,
            "NATIVE_SOURCE": expected_source,
            "NATIVE_DESTINATION": expected_destination,
        },
        check=False,
    )
    assert result.returncode == (installer_status or engine_status), result.stderr
    assert installer_log.is_file(), result.stderr
    assert installer_log.read_bytes().split(b"\0") == [
        b"--checkout",
        source.encode(),
        b"engine-path",
        b"",
    ]
    assert not forbidden_log.exists()
    if installer_status or engine_status:
        assert not git_log.exists()
    else:
        assert git_log.read_bytes().split(b"\0") == [
            argument.encode()
            for argument in (
                "-C",
                expected_destination,
                "-c",
                "user.name=CI",
                "-c",
                "user.email=ci@example.invalid",
                "commit",
                "-qm",
                "Scaffold the template",
                "",
            )
        ]
    if installer_status:
        assert not engine_log.exists()
    else:
        assert engine_log.is_file(), result.stderr
        assert engine_log.read_bytes().split(b"\0") == [
            argument.encode()
            for argument in (
                "--infra",
                expected_source,
                "project",
                "create",
                "--root",
                expected_destination,
                "--name",
                "scaffold",
                "--starter",
                starter,
                "--platforms",
                platform,
                "",
            )
        ]
    assert ("step completed" in result.stdout) is (installer_status == engine_status == 0)
