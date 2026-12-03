import hashlib
import json
import platform
import shutil
import stat
from pathlib import Path

import pytest
import yaml

from catalog_json import artifact, load_catalog, package
from conftest import REPOSITORY_ROOT, bash, make_executable

pytestmark = pytest.mark.heavy

ACTION = REPOSITORY_ROOT / ".github/actions/provision-tools"


@pytest.mark.skipif(platform.system() != "Linux", reason="fixture uses the Linux package layout")
@pytest.mark.parametrize("directory_mode", [0o755, 0o777], ids=["0755", "0777"])
def test_native_action_preserves_runner_command_files(tmp_path: Path, directory_mode: int) -> None:
    home = tmp_path.resolve()
    catalog = load_catalog()
    node = package(catalog, "node")
    arch = {"aarch64": "arm64", "x86_64": "x64"}[platform.machine()]
    selected = artifact(catalog, f"node-linux-{arch}")
    data, state = home / "data", home / "state"
    root = data / "keroack" / "packages" / "node" / node["pin"]
    (root / "bin").mkdir(parents=True)
    make_executable(root / "bin" / "node", f"#!/bin/sh\nprintf 'v{node['pin']}\\n'\n")
    policy = json.dumps(
        {"Probe": node["probe"], "NativeBootstrap": None, "NativeComponents": None},
        separators=(",", ":"),
    ).encode()
    receipts = root / ".keroack-receipts"
    receipts.mkdir()
    (receipts / "node").write_text(
        f"package:node\nversion:{node['pin']}\npolicy:{hashlib.sha256(policy).hexdigest()}\n"
        f"artifact:{selected['id']}:{selected['sha256']}\n",
        encoding="ascii",
    )
    binding = node["platform_bindings"][selected["platform"]]
    binding_fields = (
        "backend",
        "install_ids",
        "environment_activation",
        "observe_id",
        "installer_profile",
        "install_scope",
        "docker_apt_repository",
        "disk_destinations",
    )
    identity = json.dumps(
        {
            "Version": node["pin"],
            "Probe": node["probe"],
            "Binding": {key: binding[key] for key in binding_fields},
            "Artifacts": [selected],
            "GeneratedCaches": None,
        },
        separators=(",", ":"),
    ).encode()
    files: list[dict[str, str | int]] = []
    for path in sorted(root.rglob("*")):
        relative = path.relative_to(root).as_posix()
        mode = stat.S_IMODE(path.stat().st_mode)
        if path.is_dir():
            files.append({"path": relative, "mode": mode | (1 << 31)})
        else:
            files.append(
                {
                    "path": relative,
                    "mode": mode,
                    "digest": hashlib.sha256(path.read_bytes()).hexdigest(),
                }
            )
    (root / ".keroack-managed.json").write_text(
        json.dumps(
            {
                "schema": 2,
                "package": "node",
                "unit": "node",
                "platform": selected["platform"],
                "version": node["pin"],
                "identity": hashlib.sha256(identity).hexdigest(),
                "transaction": "runner-command-file-fixture",
                "files": files,
            },
            separators=(",", ":"),
        ),
        encoding="ascii",
    )
    commands = home / "step files"
    commands.mkdir()
    commands.chmod(directory_mode)
    env_file, path_file = commands / "env", commands / "path"
    for path, prefix in [(env_file, b"EARLIER=kept\n"), (path_file, b"/earlier/bin\n")]:
        path.write_bytes(prefix)
        path.chmod(0o646)
    before = [path.stat() for path in (env_file, path_file)]

    env = {
        "CAPABILITIES": "node",
        "ELEVATION": "never",
        "HOME": str(home),
        "XDG_DATA_HOME": str(data),
        "XDG_STATE_HOME": str(state),
        "XDG_CONFIG_HOME": str(home / "config"),
        "KEROACK_CACHE_ROOT": str(home / "cache"),
        "GITHUB_ACTIONS": "true",
        "GITHUB_ENV": str(env_file),
        "GITHUB_PATH": str(path_file),
        "KEROACK_JOB_IMAGE_CATALOG": hashlib.sha256(
            (REPOSITORY_ROOT / "provision/catalog.json").read_bytes()
        ).hexdigest(),
        "HTTPS_PROXY": "http://127.0.0.1:1",
        "NO_PROXY": "",
    }
    refused = bash(
        ACTION / "install.sh",
        cwd=home,
        check=False,
        env=env | {"KEROACK_JOB_IMAGE_CATALOG": "0" * 64},
    )
    assert refused.returncode == 1
    assert "the job image was built for catalog" in refused.stderr
    assert "tools reused" not in refused.stderr
    assert env_file.read_bytes() == b"EARLIER=kept\n"
    assert path_file.read_bytes() == b"/earlier/bin\n"

    result = bash(ACTION / "install.sh", cwd=home, check=False, env=env)
    assert result.returncode == 0, result.stderr
    assert "1 of 1 tools reused; installed here: none" in result.stderr
    npm = state / "keroack" / "infra" / "user-data" / "npm"
    assert (
        env_file.read_bytes()
        == f"EARLIER=kept\nNPM_CONFIG_PREFIX={npm}\nNPM_CONFIG_MIN_RELEASE_AGE=7\n".encode()
    )
    assert path_file.read_bytes() == f"/earlier/bin\n{root / 'bin'}\n{npm / 'bin'}\n".encode()
    for path, original in zip((env_file, path_file), before, strict=True):
        after = path.stat()
        assert after.st_ino == original.st_ino
        assert (after.st_dev, after.st_uid, after.st_gid, after.st_mode) == (
            original.st_dev,
            original.st_uid,
            original.st_gid,
            original.st_mode,
        )
    assert sorted(path.name for path in commands.iterdir()) == ["env", "path"]
    assert stat.S_IMODE(commands.stat().st_mode) == directory_mode


@pytest.mark.parametrize(
    ("action_name", "name", "env", "run_command"),
    [
        (
            "provision-tools",
            "Provision tools",
            {"CAPABILITIES": "${{ inputs.capabilities }}", "ELEVATION": "${{ inputs.elevation }}"},
            'bash "$GITHUB_ACTION_PATH/install.sh"',
        ),
        (
            "lane",
            "Provision the lane's tools",
            {
                "INFRA_CHECKOUT": "${{ steps.pin.outputs.infra }}",
                "CAPABILITIES": "${{ join(fromJSON(inputs.entry).capabilities, ' ') }}",
                "ELEVATION": "${{ inputs.elevation }}",
            },
            'bash "$INFRA_CHECKOUT/.github/actions/provision-tools/install.sh"',
        ),
    ],
)
def test_actions_use_one_unconditional_bash_installer(
    action_name: str, name: str, env: dict[str, str], run_command: str
) -> None:
    action = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions" / action_name / "action.yaml").read_text(
            encoding="utf-8"
        )
    )
    installers = [step for step in action["runs"]["steps"] if "install." in step.get("run", "")]
    assert installers == [{"name": name, "shell": "bash", "env": env, "run": run_command}]


def test_powershell_action_adapter_is_retired() -> None:
    assert not (ACTION / "install.ps1").exists()


@pytest.mark.parametrize(
    ("capabilities", "selection"),
    [
        (
            "dart  flutter-native dart",
            ["--capability", "dart", "--capability", "flutter-native", "--capability", "dart"],
        ),
        ("all", ["all"]),
    ],
)
def test_install_action_passes_capabilities_as_distinct_arguments(
    tmp_path: Path, capabilities: str, selection: list[str]
) -> None:
    root = tmp_path / "action checkout with spaces"
    action = root / ".github/actions/provision-tools"
    shutil.copytree(ACTION, action)
    provision = root / "provision"
    provision.mkdir()
    capture = tmp_path / "arguments"
    environment = {
        "GITHUB_ACTION_PATH": str(action),
        "CAPABILITIES": capabilities,
        "ELEVATION": "allow",
        "CAPTURE_PATH": str(capture),
    }
    make_executable(
        provision / "packages.sh", '#!/bin/bash\nprintf "%s\\n" "$@" > "$CAPTURE_PATH"\nexit 17\n'
    )
    result = bash(action / "install.sh", cwd=tmp_path, env=environment, check=False)
    assert result.returncode == 17, result.stderr
    expected = [
        "install",
        "--package-execution",
        "ci",
        "--runner-command-files",
        *selection,
        "--elevation",
        "allow",
    ]
    assert capture.read_text(encoding="utf-8").splitlines() == expected


@pytest.mark.parametrize(
    ("capabilities", "elevation"),
    [
        ("", "never"),
        ("../escape", "never"),
        ("dart\nflutter", "never"),
        ("dart\tflutter", "never"),
        ("--root", "never"),
        ("dart", "ask"),
    ],
)
def test_install_action_rejects_invalid_selection_before_launcher(
    tmp_path: Path, capabilities: str, elevation: str
) -> None:
    root = tmp_path / "rejected checkout with spaces"
    action = root / ".github/actions/provision-tools"
    shutil.copytree(ACTION, action)
    provision = root / "provision"
    provision.mkdir()
    capture = tmp_path / "called"
    environment = {
        "GITHUB_ACTION_PATH": str(action),
        "CAPABILITIES": capabilities,
        "ELEVATION": elevation,
        "CAPTURE_PATH": str(capture),
    }
    make_executable(provision / "packages.sh", '#!/bin/bash\ntouch "$CAPTURE_PATH"\n')
    result = bash(action / "install.sh", cwd=tmp_path, env=environment, check=False)
    assert result.returncode != 0
    assert result.stderr
    assert not capture.exists()
