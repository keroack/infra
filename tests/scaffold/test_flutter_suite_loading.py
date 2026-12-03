import json
import os
import shlex
import shutil
import subprocess
import tomllib
from pathlib import Path

import pytest

from conftest import BASH, REPOSITORY_ROOT

FIXTURES = Path(__file__).with_name("fixtures") / "flutter_suite_loading"


@pytest.mark.heavy
def test_chrome_loading_timeout_and_fail_fast_close_paths_in_the_selected_runner(
    tmp_path: Path,
) -> None:
    flutter = shutil.which("flutter")
    assert flutter is not None, "The selected installed Flutter toolchain is required"
    assert BASH is not None, "Bash is required for the SDK adapter"
    sdk = Path(flutter).resolve().parent.parent
    packages = sdk / "packages/flutter_tools/.dart_tool/package_config.json"
    dart = sdk / "bin/cache/dart-sdk/bin" / ("dart.exe" if os.name == "nt" else "dart")
    assert packages.is_file(), "Prepare the selected Flutter toolchain first"
    assert dart.is_file(), "Prepare the selected Flutter toolchain first"
    registry = tomllib.loads(
        (REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text(encoding="utf-8")
    )
    command = registry["toolchains"]["flutter"]["targets"]["web"]["checks"]["modes"]["light"][0]
    record = registry["reports"]["dart"]["record"].replace(
        "$KEROACK_REPORT", "build/quality-web-1.json"
    )
    words = shlex.split(command.replace("{report}", record))
    # Flutter owns these two options; package:test owns the remaining real registry options,
    # before the share of files the probe names itself.
    arguments = [
        word
        for word in words[words.index("flutter") + 2 : words.index("{files}")]
        if word != "--no-pub" and not word.startswith("--dart-define=")
    ]
    shutil.copytree(FIXTURES, tmp_path, dirs_exist_ok=True)
    result = subprocess.run(
        [
            BASH or "bash",
            str(REPOSITORY_ROOT / "tools/cmd/project/run-sdk.sh"),
            "dart",
            f"--packages={packages}",
            str(tmp_path / "browser_close_probe.dart"),
            *arguments,
        ],
        cwd=tmp_path,
        env={**os.environ, "PATH": f"{dart.parent}{os.pathsep}{os.environ['PATH']}"},
        capture_output=True,
        text=True,
        timeout=120,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    witness = json.loads(result.stdout.splitlines()[-1])
    assert witness == {
        "success": False,
        "loads": 2,
        "ephemeralClosed": True,
        "platformClosed": True,
        "runnerClosed": True,
        "settledLoads": 2,
        "configuredTimeoutMilliseconds": 300000,
        "injectedTimeoutMilliseconds": 0,
        "bodyFailure": {
            "success": False,
            "executions": 1,
            "ephemeralClosed": True,
            "platformClosed": True,
        },
    }
    events = [
        json.loads(line)
        for line in (tmp_path / "build/quality-web-1.json.raw").read_text().splitlines()
    ]
    assert any(event["type"] == "error" and "Timeout" in event["error"] for event in events)
    assert any(event["type"] == "testDone" and event["result"] == "error" for event in events)
    assert events[-1]["type"] == "done"
    assert events[-1]["success"] is False
    body_events = [
        json.loads(line)
        for line in (tmp_path / "build/chrome-body-failure-events.jsonl").read_text().splitlines()
    ]
    assert any(
        event["type"] == "error" and "injected assertion failure" in event["error"]
        for event in body_events
    )
    assert body_events[-1]["type"] == "done"
    assert body_events[-1]["success"] is False
