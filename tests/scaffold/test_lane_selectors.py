"""Each runner's selectors, as the registry names them, follow its native selection and
exclusions: a bare run is light, and a
quarantined billable test runs only with the user's grant. A mode's tests run confined as its row
says, the runner writing its toolchain's scratch alone where the mode is read-only. Each probe
records itself when it runs."""

import json
import os
import shutil
import subprocess
import tomllib
from collections.abc import Callable
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, lane_confinement

pytestmark = pytest.mark.heavy

REGISTRY = tomllib.loads(
    (REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text(encoding="utf-8")
)
Lanes = dict[tuple[str, bool], set[str]]
# What each mode's lane runs of the probes a name says the mode of; a runner that marks tests
# with sets of labels also has probes with two, which run in their last one's lane.
NAMED: Lanes = {
    ("light", False): {"light"},
    ("contract", False): {"contract"},
    ("heavy", False): {"heavy"},
    ("host", False): {"host"},
    ("e2e", False): {"e2e"},
    ("billable", True): {"billable"},
    ("quarantine", False): {"quarantined"},
    ("quarantine", True): {"quarantined", "quarantined_billable"},
}
LABELED: Lanes = {
    **NAMED,
    ("heavy", False): {"heavy", "heavy_contract"},
    ("host", False): {"host", "heavy_host", "contract_host"},
    ("billable", True): {"billable", "both"},
}
# libtest filters match within a test's path: a light test in a module whose name starts as a
# mode's prefix still runs in light.
# A host test whose name holds a contract test's prefix runs in the host lane alone.
RUST_LANES: Lanes = {
    **NAMED,
    ("light", False): {"light", "light_in_host_module"},
    ("host", False): {"host", "host_contract"},
}

GO_PROBES = {
    "light": "TestLight",
    "contract": "TestContractProbe",
    "heavy": "TestHeavyProbe",
    "host": "TestHostProbe",
    "e2e": "TestE2EProbe",
    "billable": "TestBillableProbe",
    "quarantined": "TestQuarantineProbe",
    "quarantined_billable": "TestQuarantineBillableProbe",
}
RUST_PROBES = {
    "light": ("light", False),
    "contract": ("contract_probe", True),
    "heavy": ("slow_probe", True),
    "host": ("host_probe", True),
    "host_contract": ("host_contract_probe", True),
    "e2e": ("e2e_probe", True),
    "billable": ("billable_probe", True),
    "quarantined": ("quarantine_probe", True),
    "quarantined_billable": ("quarantine_billable_probe", True),
}
NODE_PROBES = {
    "light": "light",
    "contract": "contract: probe",
    "heavy": "heavy: probe",
    "host": "host: probe",
    "e2e": "e2e: probe",
    "billable": "billable: probe",
    "quarantined": "quarantine: probe",
    "quarantined_billable": "quarantine: billable: probe",
}
CTEST_PROBES = {
    "light": [],
    "contract": ["contract"],
    "heavy": ["heavy"],
    "heavy_contract": ["contract", "heavy"],
    "host": ["host"],
    "heavy_host": ["heavy", "host"],
    "contract_host": ["contract", "host"],
    "e2e": ["e2e"],
    "billable": ["billable"],
    "both": ["heavy", "billable"],
    "quarantined": ["heavy", "quarantine"],
    "quarantined_billable": ["billable", "quarantine"],
}


def go_project(root: Path, record: Path) -> None:
    (root / "go.mod").write_text("module probe\n\ngo 1.25\n", encoding="utf-8")
    source = (
        'package probe\n\nimport (\n\t"os"\n\t"path/filepath"\n\t"testing"\n)\n\n'
        "func record(t *testing.T, name string) {\n"
        '\tif err := os.WriteFile(filepath.Join(os.Getenv("PROBE_RECORD"), name), nil, 0o644); '
        "err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"
    )
    for probe, name in GO_PROBES.items():
        source += f'\nfunc {name}(t *testing.T) {{ record(t, "{probe}") }}\n'
    (root / "probe_test.go").write_text(source, encoding="utf-8")


def rust_project(root: Path, record: Path) -> None:
    (root / "Cargo.toml").write_text(
        '[package]\nname = "probe"\nversion = "0.0.0"\nedition = "2024"\n'
        '\n[lib]\npath = "lib.rs"\n',
        encoding="utf-8",
    )
    source = (
        "#[cfg(test)]\nmod tests {\n    fn record(name: &str) {\n"
        "        assert!(std::env::vars_os().all(|(key, _)| !key.to_string_lossy()\n"
        '            .starts_with("SCCACHE_")), "selector probe inherited sccache controls");\n'
        '        let record = std::env::var("PROBE_RECORD").unwrap();\n'
        '        std::fs::write(std::path::Path::new(&record).join(name), b"").unwrap();\n    }\n'
    )
    for probe, (name, ignored) in RUST_PROBES.items():
        source += "\n    #[test]\n" + ("    #[ignore]\n" if ignored else "")
        source += f'    fn {name}() {{\n        record("{probe}");\n    }}\n'
    source += (
        "\n    mod host_update {\n        #[test]\n        fn light_in_host_module() {\n"
        '            super::record("light_in_host_module");\n        }\n    }\n'
    )
    (root / "lib.rs").write_text(source + "}\n", encoding="utf-8")
    subprocess.run(["cargo", "generate-lockfile", "--offline"], cwd=root, check=True)


def node_project(root: Path, record: Path) -> None:
    source = (
        "import { test } from 'node:test';\nimport { writeFileSync } from 'node:fs';\n"
        "import { join } from 'node:path';\n\n"
        "const record = (name) => writeFileSync(join(process.env.PROBE_RECORD, name), '');\n"
    )
    for probe, name in NODE_PROBES.items():
        source += f"test({json.dumps(name)}, () => record({json.dumps(probe)}));\n"
    (root / "probes.test.mjs").write_text(source, encoding="utf-8")


def ctest_project(root: Path, record: Path) -> None:
    source = "cmake_minimum_required(VERSION 3.25)\nproject(probe NONE)\nenable_testing()\n"
    for probe, labels in CTEST_PROBES.items():
        source += f'add_test(NAME {probe} COMMAND ${{CMAKE_COMMAND}} -E touch "{record / probe}")\n'
        if labels:
            source += f'set_tests_properties({probe} PROPERTIES LABELS "{";".join(labels)}")\n'
    (root / "CMakeLists.txt").write_text(source, encoding="utf-8")
    presets = {
        "version": 6,
        "configurePresets": [{"name": "default", "binaryDir": "build", "generator": "Ninja"}],
        "buildPresets": [{"name": "default", "configurePreset": "default"}],
        "testPresets": [{"name": "default", "configurePreset": "default"}],
    }
    (root / "CMakePresets.json").write_text(json.dumps(presets), encoding="utf-8")
    for command in REGISTRY["toolchains"]["cmake"]["lane"]["commands"]:
        subprocess.run(["bash", "-euo", "pipefail", "-c", command], cwd=root, check=True)


# Each runner: its toolchain, whose lane runs its light tests, the tools it needs, how it lays a
# probe project out and what each lane runs.
RUNNERS: dict[str, tuple[str, tuple[str, ...], Callable[[Path, Path], None], Lanes]] = {
    "go": ("go", ("go",), go_project, NAMED),
    "rust": ("rust", ("cargo",), rust_project, RUST_LANES),
    "node": ("node-tests", ("node",), node_project, NAMED),
    "ctest": ("cmake", ("cmake", "ctest", "ninja"), ctest_project, LABELED),
}


def test_rust_selector_confinement_preserves_optional_build_directory(tmp_path: Path) -> None:
    target = str(tmp_path / "target directory")
    prefix = str(tmp_path / "build cache with spaces")
    for value, expected in (
        (prefix, prefix),
        (prefix + "/{workspace-path-hash}/build/{target-triple}", prefix + "/"),
        ("", None),
        (None, None),
    ):
        environment = {**os.environ, "CARGO_TARGET_DIR": target}
        environment.pop("CARGO_BUILD_BUILD_DIR", None)
        if value is not None:
            environment["CARGO_BUILD_BUILD_DIR"] = value
        try:
            command = lane_confinement("rust", "light", tmp_path, environment)
        except subprocess.CalledProcessError as error:
            pytest.fail(f"optional Rust scratch expansion failed: {error.stderr}")
        writable = [
            command[index + 1] for index, word in enumerate(command) if word == "--writable"
        ]
        assert writable == [target, *([expected] if expected is not None else [])]
        assert "--read-only" in command


@pytest.mark.parametrize("runner", RUNNERS)
def test_each_runners_lanes_share_its_tests_out_by_their_marks(
    tmp_path: Path, runner: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    persistent = tmp_path / "persistent cargo family"
    persistent.mkdir()
    retained = persistent / "retained"
    retained.write_text("existing cache", encoding="utf-8")
    monkeypatch.setenv("CARGO_BUILD_BUILD_DIR", str(persistent / "{workspace-path-hash}"))
    toolchain, tools, lay_out, lanes = RUNNERS[runner]
    missing = [tool for tool in tools if shutil.which(tool) is None]
    if missing:
        pytest.skip(f"{runner} requires {', '.join(missing)}")
    root, record = tmp_path / "probe", tmp_path / "record"
    root.mkdir()
    record.mkdir()
    monkeypatch.setenv("CARGO_BUILD_BUILD_DIR", str(tmp_path / "cargo-build"))
    lay_out(root, record)
    definition = REGISTRY["toolchains"][toolchain]
    # Each command records its tests, as the plan fills it, in a report of its own.
    record_tests = REGISTRY["reports"][definition["tests"]["report"]]["record"]
    reports = tmp_path / "reports"
    reports.mkdir()
    for (mode, granted), expected in lanes.items():
        tests = definition["lane"] if mode == "light" else definition["modes"][mode]
        for probe in record.iterdir():
            probe.unlink()
        # Go would replay a cached result, which records nothing, where a fresh container's
        # temporary paths repeat an earlier run's.
        environment = {**os.environ, "PROBE_RECORD": str(record), "GOFLAGS": "-count=1"}
        environment.pop("KEROACK_BILLABLE_TESTS", None)
        if granted:
            environment["KEROACK_BILLABLE_TESTS"] = "1"
        environment["KEROACK_REPORT"] = str(reports / f"{mode}.json")
        for command in tests["tests"]:
            command = command.replace("{select}", tests.get("select", ""))
            # A whole run selects nothing, as project run fills {selected}.
            command = command.replace("{selected}", "")
            result = subprocess.run(
                [
                    *lane_confinement(toolchain, mode, root, environment, [record, reports]),
                    *("bash", "-euo", "pipefail", "-c", command.replace("{report}", record_tests)),
                ],
                cwd=root,
                env=environment,
                capture_output=True,
                text=True,
                check=False,
                timeout=300,
            )
            assert result.returncode == 0, f"{command}\n{result.stdout}{result.stderr}"
        ran = {probe.name for probe in record.iterdir()}
        assert ran == expected, (mode, granted, tests["tests"])
    assert set(persistent.iterdir()) == {retained}, "temporary Rust fixture grew the caller's cache"
