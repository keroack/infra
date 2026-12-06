import hashlib
import io
import json
import os
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

import pytest

from catalog_json import artifact, load_catalog, package
from conftest import BASH, HOST_ENGINE, REPOSITORY_ROOT, run

pytestmark = pytest.mark.skipif(
    BASH is None or sys.platform != "linux", reason="Linux provisioning tests"
)

requires_linux_x64 = pytest.mark.skipif(
    platform.machine() not in {"x86_64", "amd64"},
    reason="runs the Linux x64 engine this checkout builds",
)
ENGINE = REPOSITORY_ROOT / HOST_ENGINE


def provision_environment(tmp_path: Path) -> dict[str, str]:
    home = tmp_path / "home with spaces"
    home.mkdir()
    return {
        "HOME": str(home),
        "XDG_DATA_HOME": str(home / "data"),
        "XDG_STATE_HOME": str(home / "state"),
        "XDG_CACHE_HOME": str(home / "cache"),
        "XDG_CONFIG_HOME": str(home / "config"),
        "KEROACK_DOWNLOAD_CACHE": str(tmp_path / "shared download cache"),
        "GITHUB_ACTIONS": "true",
        "GITHUB_ENV": str(home / "github-env"),
        "GITHUB_PATH": str(home / "github-path"),
    }


def test_helm_catalog_pins_the_official_linux_x64_archive() -> None:
    catalog = load_catalog()
    helm = package(catalog, "helm")
    pin = helm["pin"]
    assert helm["strategy"] == "direct-archive"
    assert helm["version_policy"] == "exact"
    assert re.fullmatch(r"\d+\.\d+\.\d+", pin)
    assert helm["version_arguments"] == {"linux-x64": "exact-pin"}
    assert helm["platforms"] == ["linux-x64"]
    assert helm["root_unit"] == helm["install_unit"] == "helm"
    assert helm["artifacts"] == ["helm-linux-x64"]
    assert helm["probe"] == {
        "kind": "file-identity",
        "executable": "helm",
        "expected": [{"name": "version", "value": pin}],
    }
    archive = artifact(catalog, "helm-linux-x64")
    assert re.fullmatch(r"[0-9a-f]{64}", archive.pop("sha256"))
    assert archive.pop("size") > 0
    assert archive == {
        "id": "helm-linux-x64",
        "version": pin,
        "kind": "archive",
        "platform": "linux-x64",
        "architecture": "x64",
        "url": f"https://get.helm.sh/helm-v{pin}-linux-amd64.tar.gz",
        "archive": "tar-gz",
        "archive_root_name": "linux-amd64",
        "archive_root_mode": "implicit",
        "archive_subroot": None,
        "installed_executable": "helm",
    }


def test_docker_compose_catalog_pins_the_official_linux_executables() -> None:
    """Compose is a consumer's explicit choice: the release's own executable at its exact pin, on
    Linux alone, which nothing selects by default."""
    catalog = load_catalog()
    assert {
        "id": "docker-compose",
        "supplier": "docker-compose",
        "direct_platforms": ["linux-arm64", "linux-x64"],
    } in catalog["capabilities"]
    assert {"id": "docker-compose", "override": True, "exception": "none"} in catalog["root_units"]
    compose = package(catalog, "docker-compose")
    platforms = ["linux-arm64", "linux-x64"]
    assert (compose["strategy"], compose["version_policy"], compose["pin"]) == (
        "direct-executable",
        "exact",
        "5.7.0",
    )
    assert compose["platforms"] == platforms
    assert compose["version_arguments"] == dict.fromkeys(platforms, "exact-pin")
    assert compose["capabilities"] == ["docker-compose"]
    assert compose["root_unit"] == compose["install_unit"] == "docker-compose"
    assert compose["probe"] == {
        "kind": "command-version",
        "executable": "docker-compose",
        "expected": [{"name": "version", "value": "5.7.0"}],
    }
    assert compose["upstream"] == [
        {"feed": {"kind": "github-releases", "repository": "docker/compose", "tag": "v{version}"}}
    ]
    assert [artifact(catalog, item) for item in compose["artifacts"]] == [
        {
            "id": f"docker-compose-{platform}",
            "version": "5.7.0",
            "kind": "executable",
            "platform": platform,
            "architecture": platform.removeprefix("linux-"),
            "url": "https://github.com/docker/compose/releases/download/v5.7.0/"
            f"docker-compose-linux-{machine}",
            "sha256": sha256,
            "size": size,
            "archive": None,
            "archive_root_name": None,
            "archive_root_mode": None,
            "archive_subroot": None,
            "installed_executable": "docker-compose",
        }
        for platform, machine, size, sha256 in (
            (
                "linux-arm64",
                "aarch64",
                31_996_098,
                "15861535d14e26555736b49376c95e14bfd94285366c8446bfac7156a972e76f",
            ),
            (
                "linux-x64",
                "x86_64",
                34_125_466,
                "7758048ad38e580f22559603312874fec8bb638d021a9e64182385fc17cc12a2",
            ),
        )
    ]
    # Nothing else selects it: no package depends on it, and no default or warm list names it.
    assert [
        item["id"] for item in catalog["packages"] if "docker-compose" in item["dependencies"]
    ] == []
    for selections in (
        "scaffold/templates/registry.toml",
        "tools/cmd/images/job/warming/inputs.json",
    ):
        assert "docker-compose" not in (REPOSITORY_ROOT / selections).read_text(encoding="utf-8")


def test_b2_catalog_pins_the_official_executables() -> None:
    """Backblaze B2 CLI is an explicit opt-in capability: standalone executables on every
    official upstream platform (Linux x64/ARM64, Windows x64), which nothing selects by default."""
    catalog = load_catalog()
    platforms = ["linux-arm64", "linux-x64", "windows-x64"]
    assert {"id": "b2", "supplier": "b2", "direct_platforms": platforms} in catalog["capabilities"]
    assert {"id": "b2", "override": True, "exception": "none"} in catalog["root_units"]
    b2 = package(catalog, "b2")
    assert (b2["strategy"], b2["version_policy"], b2["pin"]) == (
        "direct-executable",
        "exact",
        "5.0.4",
    )
    assert b2["platforms"] == platforms
    assert b2["version_arguments"] == dict.fromkeys(platforms, "exact-pin")
    assert b2["capabilities"] == ["b2"]
    assert b2["root_unit"] == b2["install_unit"] == "b2"
    assert b2["probe"] == {
        "kind": "command-version",
        "executable": "b2",
        "expected": [{"name": "version", "value": "5.0.4"}],
    }
    assert b2["upstream"] == [
        {
            "feed": {
                "kind": "github-releases",
                "repository": "Backblaze/B2_Command_Line_Tool",
                "tag": "v{version}",
            }
        }
    ]
    assert [artifact(catalog, item) for item in b2["artifacts"]] == [
        {
            "id": f"b2-{platform}",
            "version": "5.0.4",
            "kind": "executable",
            "platform": platform,
            "architecture": arch,
            "url": f"https://github.com/Backblaze/B2_Command_Line_Tool/releases/download/v5.0.4/{asset}",
            "sha256": sha256,
            "size": size,
            "archive": None,
            "archive_root_name": None,
            "archive_root_mode": None,
            "archive_subroot": None,
            "installed_executable": executable,
        }
        for platform, arch, asset, executable, size, sha256 in (
            (
                "linux-arm64",
                "arm64",
                "b2-linux-aarch64",
                "b2",
                17_335_792,
                "de148d75aa6090be1a2fa3d16397bf95650513036ebddd221e984f94f888ae61",
            ),
            (
                "linux-x64",
                "x64",
                "b2-linux",
                "b2",
                18_118_632,
                "e464d3e94e4a86a23178d67f9fb42dc70ab3c3b9b16a5081a628281b2d631cdf",
            ),
            (
                "windows-x64",
                "x64",
                "b2-windows.exe",
                "b2.exe",
                18_473_112,
                "d14f994e6fd665379d86c72b3496b26c8e095464712591afc88980217a4913fb",
            ),
        )
    ]
    assert [item["id"] for item in catalog["packages"] if "b2" in item["dependencies"]] == []
    assert not re.search(
        r'"b2"', (REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text(encoding="utf-8")
    )
    warming = json.loads(
        (REPOSITORY_ROOT / "tools/cmd/images/job/warming/inputs.json").read_text(encoding="utf-8")
    )
    assert "b2" not in warming["capabilities"]


def test_cntb_catalog_pins_the_official_archives() -> None:
    """Contabo CLI is an explicit opt-in capability: official archives on every upstream
    platform (Linux/macOS x64/ARM64, Windows x64), probed by file identity."""
    catalog = load_catalog()
    platforms = ["linux-arm64", "linux-x64", "macos-arm64", "macos-x64", "windows-x64"]
    assert {"id": "cntb", "supplier": "cntb", "direct_platforms": platforms} in catalog[
        "capabilities"
    ]
    assert {"id": "cntb", "override": True, "exception": "none"} in catalog["root_units"]
    cntb = package(catalog, "cntb")
    assert (cntb["strategy"], cntb["version_policy"], cntb["pin"]) == (
        "direct-archive",
        "exact",
        "1.7",
    )
    assert cntb["platforms"] == platforms
    assert cntb["version_arguments"] == dict.fromkeys(platforms, "exact-pin")
    assert cntb["capabilities"] == ["cntb"]
    assert cntb["root_unit"] == cntb["install_unit"] == "cntb"
    assert cntb["probe"] == {
        "kind": "file-identity",
        "executable": "cntb",
        "expected": [{"name": "version", "value": "1.7"}],
    }
    assert cntb["upstream"] == [
        {"feed": {"kind": "github-releases", "repository": "contabo/cntb", "tag": "v{version}"}}
    ]
    assert [artifact(catalog, item) for item in cntb["artifacts"]] == [
        {
            "id": f"cntb-{platform}",
            "version": "1.7",
            "kind": "archive",
            "platform": platform,
            "architecture": arch,
            "url": f"https://github.com/contabo/cntb/releases/download/v1.7/{asset}",
            "sha256": sha256,
            "size": size,
            "archive": archive_kind,
            "archive_root_name": "cntb-release",
            "archive_root_mode": "synthetic",
            "archive_subroot": None,
            "installed_executable": executable,
        }
        for platform, arch, asset, archive_kind, executable, size, sha256 in (
            (
                "linux-arm64",
                "arm64",
                "cntb_v1.7_linux_arm64.tar.gz",
                "tar-gz",
                "cntb",
                5_066_844,
                "2987525454a345ccb984ec3a6c5a0691eadd42021af32a11bf8706bbe23326db",
            ),
            (
                "linux-x64",
                "x64",
                "cntb_v1.7_linux_amd64.tar.gz",
                "tar-gz",
                "cntb",
                5_626_152,
                "9ac98e6c384dcc47074d2e8c46316a49d1440f1baaaa1a7dd27e8147ecf312a8",
            ),
            (
                "macos-arm64",
                "arm64",
                "cntb_v1.7_darwin_arm64.tar.gz",
                "tar-gz",
                "cntb",
                5_264_154,
                "f6d45636b9a55a5ed62c4bc6c8526721f777acb90a96213c49f59c74010c76b6",
            ),
            (
                "macos-x64",
                "x64",
                "cntb_v1.7_darwin_amd64.tar.gz",
                "tar-gz",
                "cntb",
                5_704_168,
                "6200ebb4bd36239259fcf15c76f48f81d6fdaca34c6d9aa9d6e38af7b5f4f43d",
            ),
            (
                "windows-x64",
                "x64",
                "cntb_v1.7_windows_amd64.zip",
                "zip",
                "cntb.exe",
                5_782_527,
                "de34caeec1a632588c8ef16615923f7875580225fb7c60357196a19fa57ad612",
            ),
        )
    ]
    assert [item["id"] for item in catalog["packages"] if "cntb" in item["dependencies"]] == []
    assert not re.search(
        r'"cntb"',
        (REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text(encoding="utf-8"),
    )
    warming = json.loads(
        (REPOSITORY_ROOT / "tools/cmd/images/job/warming/inputs.json").read_text(encoding="utf-8")
    )
    assert "cntb" not in warming["capabilities"]


@pytest.mark.heavy
@requires_linux_x64
@pytest.mark.parametrize(
    ("capability", "supplier"),
    [
        ("b2", "b2"),
        ("cntb", "cntb"),
        ("helm", "helm"),
        ("tofu", "opentofu"),
        ("docker-compose", "docker-compose"),
    ],
)
def test_a_consumer_tool_resolves_to_its_exact_managed_package(
    tmp_path: Path, capability: str, supplier: str
) -> None:
    """What a consumer's project.toml names in tools plans its supplier's pinned root."""
    environment = provision_environment(tmp_path)
    result = run(
        [ENGINE, "plan", "--capability", capability, "--format", "json"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )
    plan = json.loads(result.stdout)
    assert plan["capabilities"] == [capability]
    pin = package(load_catalog(), supplier)["pin"]
    assert [(row["package"], row["version"]) for row in plan["packages"]] == [(supplier, pin)]
    assert plan["packages"][0]["root"] == str(
        Path(environment["XDG_DATA_HOME"]) / "keroack/packages" / supplier / pin
    )
    assert not Path(environment["GITHUB_PATH"]).exists()


@pytest.mark.heavy
@requires_linux_x64
@pytest.mark.parametrize(
    ("pkg", "pin", "version"),
    [
        ("docker-compose", "5.7.0", "5.6.0"),
        ("docker-compose", "5.7.0", "5.7"),
        ("docker-compose", "5.7.0", "latest"),
        ("b2", "5.0.4", "5.0.3"),
        ("b2", "5.0.4", "latest"),
        ("cntb", "1.7", "1.6"),
        ("cntb", "1.7", "latest"),
    ],
)
def test_opt_in_tools_refuse_a_version_other_than_their_pin(
    tmp_path: Path, pkg: str, pin: str, version: str
) -> None:
    environment = provision_environment(tmp_path)
    refused = run(
        [ENGINE, "install", pkg, version, "--elevation", "never"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert refused.returncode != 0
    assert f"{pkg} accepts only the catalog version: {pin}" in refused.stderr
    assert not (Path(environment["XDG_DATA_HOME"]) / "keroack/packages" / pkg).exists()


@pytest.mark.heavy
@requires_linux_x64
def test_an_ordinary_consumer_plans_and_probes_as_before_compose(tmp_path: Path) -> None:
    """Characterization: a Go project's development capabilities (provisioning.md's lists) plan
    and probe the same package rows with Compose cataloged as without it; only the catalogue's
    digest differs."""
    before = load_catalog()
    for kind in ("root_units", "capabilities", "packages"):
        before[kind] = [item for item in before[kind] if item["id"] != "docker-compose"]
    before["artifacts"] = [
        item for item in before["artifacts"] if not item["id"].startswith("docker-compose-")
    ]
    synthetic = tmp_path / "infra before compose"
    (synthetic / "provision").mkdir(parents=True)
    (synthetic / "provision/catalog.json").write_text(json.dumps(before) + "\n", encoding="ascii")
    environment = provision_environment(tmp_path)
    consumer = "bash direnv gh git go golangci-lint jq node pwsh python ripgrep uv".split()
    selection = [f"--capability={item}" for item in consumer]
    infras: list[list[str | Path]] = [[], ["--infra", synthetic]]
    plans = [
        json.loads(
            run(
                [ENGINE, *infra, "plan", *selection, "--format", "json"],
                cwd=REPOSITORY_ROOT,
                env=environment,
            ).stdout
        )
        for infra in infras
    ]
    assert plans[0]["catalog_sha256"] != plans[1]["catalog_sha256"]
    assert plans[0]["packages"] == plans[1]["packages"]
    assert "docker-compose" not in [row["package"] for row in plans[0]["packages"]]


BEYOND_LINUX = ["macos-x64", "macos-arm64", "windows-x64", "windows-arm64"]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("capability", "supplier", "refused"),
    [
        ("b2", "b2", ["macos-x64", "macos-arm64", "windows-arm64"]),
        ("cntb", "cntb", ["windows-arm64"]),
        ("helm", "helm", ["linux-arm64", *BEYOND_LINUX]),
        ("tofu", "opentofu", ["linux-arm64", *BEYOND_LINUX]),
        ("docker-compose", "docker-compose", BEYOND_LINUX),
    ],
)
def test_a_consumer_tool_refuses_its_unsupported_platforms_before_runtime_side_effects(
    tmp_path: Path, capability: str, supplier: str, refused: list[str]
) -> None:
    """A tool pinned on Linux alone refuses every other platform before the engine reads a root
    or takes a lock."""
    if shutil.which("go") is None:
        pytest.skip("Go is required for the platform runtime double")
    module = tmp_path / "platform double with spaces"
    module.mkdir()
    (module / "go.mod").write_text(
        "module github.com/keroack/infra/provision/helmtest\n\n"
        f"go {package(load_catalog(), 'go')['pin']}\n\n"
        "require github.com/keroack/infra v0.0.0\n\n"
        f"replace github.com/keroack/infra => {json.dumps(str(REPOSITORY_ROOT))}\n",
        encoding="utf-8",
    )
    (module / "main.go").write_text(
        """package main

import (
    "fmt"
    "os"

    "github.com/keroack/infra/provision/internal/catalog"
    "github.com/keroack/infra/provision/internal/engine"
)

// Any runtime access, including root reads, panics through the nil embedded interface.
type forbiddenRuntime struct { engine.Runtime }
func (forbiddenRuntime) BeginInstall(engine.Request) (func() error, error) {
    panic("installation lock accessed")
}

func main() {
    cat, err := catalog.Load(os.Args[1])
    if err != nil { panic(err) }
    for _, platform := range os.Args[4:] {
        eng := engine.Engine{Catalog: cat, Platform: platform, Runtime: forbiddenRuntime{}}
        _, err := eng.Execute(engine.Request{
            Action: engine.ActionInstall, SelectionKind: engine.SelectionCapabilities,
            Capabilities: []string{os.Args[2]},
        })
        expected := "capability " + os.Args[2] + " requires package " + os.Args[3] +
            ", which is unavailable on " + platform
        if err == nil || err.Error() != expected { panic(fmt.Sprintf("%s: %v", platform, err)) }
        fmt.Println(platform)
    }
}
""",
        encoding="utf-8",
    )
    result = run(
        [
            "go",
            "run",
            "-mod=mod",
            ".",
            REPOSITORY_ROOT / "provision/catalog.json",
            capability,
            supplier,
            *refused,
        ],
        cwd=module,
        env={"GOTOOLCHAIN": "local", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off"},
    )
    assert result.stdout.splitlines() == refused


@pytest.mark.heavy
@requires_linux_x64
def test_helm_cached_archive_installs_with_file_identity_and_publishes_path(tmp_path: Path) -> None:
    catalog = load_catalog()
    helm_artifact = artifact(catalog, "helm-linux-x64")
    environment = provision_environment(tmp_path)
    payload = b"synthetic Helm executable; must never be invoked\n"
    archive_bytes = io.BytesIO()
    with tarfile.open(fileobj=archive_bytes, mode="w:gz") as archive:
        for name, contents, mode in (
            ("helm", payload, 0o755),
            ("LICENSE", b"synthetic license\n", 0o644),
        ):
            member = tarfile.TarInfo(f"linux-amd64/{name}")
            member.size = len(contents)
            member.mode = mode
            archive.addfile(member, io.BytesIO(contents))
    digest = hashlib.sha256(archive_bytes.getvalue()).hexdigest()
    helm_artifact["sha256"] = digest
    # A cache miss cannot fall through to a real download.
    helm_artifact["url"] = "https://helm.invalid/helm-linux-amd64.tar.gz"
    synthetic = tmp_path / "synthetic infra"
    (synthetic / "provision").mkdir(parents=True)
    (synthetic / "provision" / "catalog.json").write_text(
        json.dumps(catalog) + "\n", encoding="ascii"
    )
    cache = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"helm-linux-x64-{digest}"
    cache.parent.mkdir()
    cache.write_bytes(archive_bytes.getvalue())
    command: list[str | Path] = [ENGINE, "--infra", synthetic]

    run(
        [*command, "install", "--capability", "helm", "--elevation", "never"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )

    root = (
        Path(environment["XDG_DATA_HOME"])
        / "keroack/packages/helm"
        / package(catalog, "helm")["pin"]
    )
    executable = root / "helm"
    assert executable.read_bytes() == payload
    assert executable.stat().st_mode & 0o111 == 0o111
    assert not (root / "linux-amd64").exists()
    receipt = root / ".keroack-receipts/helm"
    assert f"version:{package(catalog, 'helm')['pin']}\n" in receipt.read_text(encoding="utf-8")
    assert f"artifact:helm-linux-x64:{digest}\n" in receipt.read_text(encoding="utf-8")
    assert Path(environment["GITHUB_PATH"]).read_text(encoding="utf-8").splitlines() == [str(root)]
    assert cache.read_bytes() == archive_bytes.getvalue()
    run([*command, "verify", "--capability", "helm"], cwd=REPOSITORY_ROOT, env=environment)
    activated = run([*command, "env", "--format", "json"], cwd=REPOSITORY_ROOT, env=environment)
    assert json.loads(activated.stdout)["paths"] == [str(root)]

    executable.chmod(0o644)
    refused = run(
        [*command, "verify", "--capability", "helm"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert refused.returncode != 0
    activated = run([*command, "env", "--format", "json"], cwd=REPOSITORY_ROOT, env=environment)
    assert json.loads(activated.stdout)["paths"] == []
    executable.chmod(0o755)
    receipt.write_text("version:4.2.0\n", encoding="utf-8")
    refused = run(
        [*command, "verify", "--capability", "helm"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert refused.returncode != 0


@pytest.mark.heavy
@requires_linux_x64
def test_cntb_cached_archive_installs_with_file_identity_and_publishes_path(tmp_path: Path) -> None:
    catalog = load_catalog()
    cntb_artifact = artifact(catalog, "cntb-linux-x64")
    environment = provision_environment(tmp_path)
    payload = b"synthetic cntb executable; must never be invoked\n"
    archive_bytes = io.BytesIO()
    with tarfile.open(fileobj=archive_bytes, mode="w:gz") as archive:
        for name, contents, mode in (
            ("cntb", payload, 0o755),
            ("LICENSE", b"synthetic license\n", 0o644),
            ("README.md", b"synthetic readme\n", 0o644),
        ):
            member = tarfile.TarInfo(name)
            member.size = len(contents)
            member.mode = mode
            archive.addfile(member, io.BytesIO(contents))
    digest = hashlib.sha256(archive_bytes.getvalue()).hexdigest()
    cntb_artifact["sha256"] = digest
    cntb_artifact["url"] = "https://cntb.invalid/cntb-linux-amd64.tar.gz"
    synthetic = tmp_path / "synthetic infra"
    (synthetic / "provision").mkdir(parents=True)
    (synthetic / "provision" / "catalog.json").write_text(
        json.dumps(catalog) + "\n", encoding="ascii"
    )
    cache = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"cntb-linux-x64-{digest}"
    cache.parent.mkdir()
    cache.write_bytes(archive_bytes.getvalue())
    command: list[str | Path] = [ENGINE, "--infra", synthetic]

    run(
        [*command, "install", "--capability", "cntb", "--elevation", "never"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )

    pin = package(catalog, "cntb")["pin"]
    root = Path(environment["XDG_DATA_HOME"]) / "keroack/packages/cntb" / pin
    executable = root / "cntb"
    assert executable.read_bytes() == payload
    assert executable.stat().st_mode & 0o111 == 0o111
    receipt = root / ".keroack-receipts/cntb"
    assert f"version:{pin}\n" in receipt.read_text(encoding="utf-8")
    assert f"artifact:cntb-linux-x64:{digest}\n" in receipt.read_text(encoding="utf-8")
    assert Path(environment["GITHUB_PATH"]).read_text(encoding="utf-8").splitlines() == [str(root)]
    run([*command, "verify", "--capability", "cntb"], cwd=REPOSITORY_ROOT, env=environment)
    activated = run([*command, "env", "--format", "json"], cwd=REPOSITORY_ROOT, env=environment)
    assert json.loads(activated.stdout)["paths"] == [str(root)]

    executable.chmod(0o644)
    refused = run(
        [*command, "verify", "--capability", "cntb"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert refused.returncode != 0


def test_sccache_catalog_pins_official_archives_that_wrap_rustc() -> None:
    catalog = load_catalog()
    sccache = package(catalog, "sccache")
    version = sccache["pin"]
    assert "sccache" in package(catalog, "rust")["dependencies"]
    assert sccache["strategy"] == "direct-archive"
    assert sccache["version_policy"] == "exact"
    assert sccache["root_unit"] == sccache["install_unit"] == "sccache"
    assert sorted(sccache["platforms"]) == sorted(item["id"] for item in catalog["platforms"])
    assert sccache["probe"]["kind"] == "file-identity"
    assert {
        binding["environment_activation"] for binding in sccache["platform_bindings"].values()
    } == {"rustc-wrapper"}
    for artifact_id in sccache["artifacts"]:
        archive = artifact(catalog, artifact_id)
        executable = "sccache.exe" if archive["platform"].startswith("windows-") else "sccache"
        extension = ".zip" if archive["archive"] == "zip" else ".tar.gz"
        assert archive["version"] == version
        assert archive["url"] == (
            f"https://github.com/mozilla/sccache/releases/download/v{version}/"
            f"{archive['archive_root_name']}{extension}"
        )
        assert archive["archive_root_mode"] == "implicit"
        assert archive["installed_executable"] == executable
        assert [file["path"] for file in archive["critical_files"]] == [executable]


def test_golangci_lint_catalog_pins_official_archives() -> None:
    catalog = load_catalog()
    golangci_lint = package(catalog, "golangci-lint")
    version = golangci_lint["pin"]
    assert golangci_lint["strategy"] == "direct-archive"
    assert golangci_lint["version_policy"] == "exact"
    assert golangci_lint["root_unit"] == golangci_lint["install_unit"] == "golangci-lint"
    assert sorted(golangci_lint["platforms"]) == sorted(item["id"] for item in catalog["platforms"])
    assert golangci_lint["probe"]["kind"] == "command-version"
    for artifact_id in golangci_lint["artifacts"]:
        archive = artifact(catalog, artifact_id)
        windows = archive["platform"].startswith("windows-")
        assert archive["version"] == version
        assert archive["url"] == (
            f"https://github.com/golangci/golangci-lint/releases/download/v{version}/"
            f"{archive['archive_root_name']}{'.zip' if windows else '.tar.gz'}"
        )
        assert archive["archive_root_mode"] == "implicit"
        assert archive["installed_executable"] == (
            "golangci-lint.exe" if windows else "golangci-lint"
        )


def test_opentofu_catalog_pins_the_official_linux_x64_archive() -> None:
    """A tools table naming tofu installs OpenTofu's own archive, which holds tofu at its top;
    like Helm, only on Linux x64 (owner, 8 Nov)."""
    catalog = load_catalog()
    suppliers = {item["id"]: item for item in catalog["capabilities"]}
    assert suppliers.get("tofu", {}).get("supplier") == "opentofu"
    assert suppliers["tofu"]["direct_platforms"] == ["linux-x64"]
    opentofu = package(catalog, "opentofu")
    pin = opentofu["pin"]
    assert opentofu["strategy"] == "direct-archive"
    assert opentofu["version_policy"] == "exact"
    assert re.fullmatch(r"\d+\.\d+\.\d+", pin)
    assert opentofu["version_arguments"] == {"linux-x64": "exact-pin"}
    assert opentofu["capabilities"] == ["tofu"]
    assert opentofu["platforms"] == ["linux-x64"]
    assert opentofu["root_unit"] == opentofu["install_unit"] == "opentofu"
    assert opentofu["artifacts"] == ["opentofu-linux-x64"]
    assert opentofu["probe"] == {
        "kind": "file-identity",
        "executable": "tofu",
        "expected": [{"name": "version", "value": pin}],
    }
    assert opentofu["upstream"] == [
        {
            "feed": {
                "kind": "github-releases",
                "repository": "opentofu/opentofu",
                "tag": "v{version}",
            }
        }
    ]
    archive = artifact(catalog, "opentofu-linux-x64")
    assert re.fullmatch(r"[0-9a-f]{64}", archive.pop("sha256"))
    assert archive.pop("size") > 0
    assert archive == {
        "id": "opentofu-linux-x64",
        "version": pin,
        "kind": "archive",
        "platform": "linux-x64",
        "architecture": "x64",
        "url": f"https://github.com/opentofu/opentofu/releases/download/v{pin}/"
        f"tofu_{pin}_linux_amd64.tar.gz",
        "archive": "tar-gz",
        "archive_root_name": "opentofu-release",
        "archive_root_mode": "synthetic",
        "archive_subroot": None,
        "installed_executable": "tofu",
    }


@pytest.mark.heavy
@requires_linux_x64
def test_golangci_lint_capability_installs_go_before_the_linter(tmp_path: Path) -> None:
    environment = provision_environment(tmp_path)
    result = run(
        [ENGINE, "plan", "--capability", "golangci-lint", "--format", "json"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )
    plan = json.loads(result.stdout)
    assert [row["package"] for row in plan["packages"]] == ["go", "golangci-lint"]


@pytest.mark.heavy
@requires_linux_x64
def test_rust_capability_installs_sccache_before_the_toolchain(tmp_path: Path) -> None:
    environment = provision_environment(tmp_path)
    result = run(
        [ENGINE, "plan", "--capability", "rust", "--format", "json"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )
    plan = json.loads(result.stdout)
    assert [row["package"] for row in plan["packages"]] == ["sccache", "rust"]


@pytest.mark.heavy
@requires_linux_x64
@pytest.mark.parametrize(
    ("execution", "admission", "watch_damage"),
    [
        ("host", "payload_alias", "absent_frontend"),
        ("host", "root_separator", "foreign_frontend"),
        ("host", "payload_alias", "absent_record"),
        ("host", "root_separator", "foreign_record"),
        ("host", "attach_only", "foreign_frontend"),
        ("host", "invalid_control", "absent_record"),
        ("host", "bound_cargo", "absent_frontend"),
        ("ci", None, None),
    ],
)
def test_sccache_cached_archive_installs_and_publishes_rustc_wrapper(
    tmp_path: Path, execution: str, admission: str | None, watch_damage: str | None
) -> None:
    catalog = load_catalog()
    sccache_artifact = artifact(catalog, "sccache-linux-x64")
    environment = provision_environment(tmp_path)
    environment["KEROACK_SCCACHE_ATTACH_ONLY"] = ""
    payload = (
        b"#!/bin/sh\n"
        b"# Native gap: the fixture records managed server startup without a real cache daemon.\n"
        b'printf "%s\\n" "$SCCACHE_DIR" "$SCCACHE_SERVER_UDS" "$SCCACHE_BASEDIRS" '
        b'"$SCCACHE_START_SERVER" "$SCCACHE_NO_DAEMON" "$SCCACHE_IDLE_TIMEOUT" "$#" '
        b'> "$HOME/sccache-server-started"\nexit 17\n'
    )
    archive_bytes = io.BytesIO()
    with tarfile.open(fileobj=archive_bytes, mode="w:gz") as archive:
        for name, contents, mode in (
            ("sccache", payload, 0o755),
            ("LICENSE", b"synthetic license\n", 0o644),
        ):
            member = tarfile.TarInfo(f"{sccache_artifact['archive_root_name']}/{name}")
            member.size = len(contents)
            member.mode = mode
            archive.addfile(member, io.BytesIO(contents))
    digest = hashlib.sha256(archive_bytes.getvalue()).hexdigest()
    sccache_artifact["sha256"] = digest
    sccache_artifact["size"] = len(archive_bytes.getvalue())
    sccache_artifact["critical_files"] = [
        {"path": "sccache", "sha256": hashlib.sha256(payload).hexdigest()}
    ]
    # A cache miss cannot fall through to a real download.
    sccache_artifact["url"] = "https://sccache.invalid/sccache-linux-x64.tar.gz"
    synthetic = tmp_path / "synthetic infra"
    (synthetic / "provision").mkdir(parents=True)
    (synthetic / "provision" / "catalog.json").write_text(
        json.dumps(catalog) + "\n", encoding="ascii"
    )
    cache = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"sccache-linux-x64-{digest}"
    cache.parent.mkdir()
    cache.write_bytes(archive_bytes.getvalue())
    command: list[str | Path] = [ENGINE, "--infra", synthetic]
    policy = [] if execution == "host" else ["--package-execution", execution]

    installed = run(
        [*command, "install", *policy, "--capability", "sccache", "--elevation", "never"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert installed.returncode == 0, installed.stderr

    pin = package(catalog, "sccache")["pin"]
    root = Path(environment["XDG_DATA_HOME"]) / "keroack/packages/sccache" / pin
    raw = root / "sccache"
    assert raw.read_bytes() == payload
    started = Path(environment["HOME"]) / "sccache-server-started"
    assert not started.exists()
    published = Path(environment["GITHUB_ENV"]).read_text(encoding="utf-8").splitlines()
    assert len(published) == 1
    assert published[0].startswith("RUSTC_WRAPPER=")
    wrapper = Path(published[0].removeprefix("RUSTC_WRAPPER="))
    if execution == "host":
        assert wrapper != raw, "native activation still publishes the raw shared-endpoint client"
        assert wrapper.is_relative_to(Path(environment["XDG_STATE_HOME"]))
        record = json.loads((wrapper.parent / ".keroack-managed-commands.json").read_text())
        assert record["commands"][0]["raw"]["path"] == str(raw)
        assert not list(Path(environment["XDG_STATE_HOME"]).rglob("publication.json"))
    else:
        assert wrapper == raw
    assert Path(environment["GITHUB_ENV"]).read_text(encoding="utf-8").splitlines() == [
        f"RUSTC_WRAPPER={wrapper}"
    ]
    assert Path(environment["GITHUB_PATH"]).read_text(encoding="utf-8").splitlines() == [
        str(wrapper.parent)
    ]
    run(
        [*command, "verify", *policy, "--capability", "sccache"],
        cwd=REPOSITORY_ROOT,
        env=environment,
    )
    activated = run(
        [*command, "env", *policy, "--format", "json"], cwd=REPOSITORY_ROOT, env=environment
    )
    assert json.loads(activated.stdout)["variables"] == {"RUSTC_WRAPPER": str(wrapper)}
    assert json.loads(activated.stdout)["paths"] == [str(wrapper.parent)]
    if execution == "ci":
        assert "managed_sccache" not in json.loads(activated.stdout)
    if execution == "host":
        watched = json.loads(activated.stdout)["watch_files"]
        assert str(wrapper) in watched
        assert str(wrapper.parent / ".keroack-managed-commands.json") in watched
        assert record["commands"][0]["engine"]["path"] in watched
        original = wrapper.read_bytes()
        target = (
            wrapper
            if watch_damage in {"absent_frontend", "foreign_frontend"}
            else wrapper.parent / ".keroack-managed-commands.json"
        )
        target_bytes, target_mode = target.read_bytes(), target.stat().st_mode & 0o777
        if watch_damage in {"absent_frontend", "absent_record"}:
            target.unlink()
        else:
            assert watch_damage in {"foreign_frontend", "foreign_record"}
            target.write_bytes(b"foreign frontend or record; preserve\n")
        state = Path(environment["XDG_STATE_HOME"])
        before = {path: path.read_bytes() for path in state.rglob("*") if path.is_file()}
        for action in [
            ["plan", "sccache", "--format", "json"],
            ["verify", "sccache"],
            ["env", "--format", "json"],
        ]:
            observed = run([*command, *action], cwd=REPOSITORY_ROOT, env=environment)
            if action[0] == "env":
                assert json.loads(observed.stdout)["variables"] == {}
                assert json.loads(observed.stdout)["paths"] == []
                assert "managed_sccache" not in json.loads(observed.stdout)
                assert {
                    str(wrapper),
                    str(wrapper.parent / ".keroack-managed-commands.json"),
                    record["commands"][0]["engine"]["path"],
                    str(raw),
                } <= set(json.loads(observed.stdout)["watch_files"])
        assert before == {path: path.read_bytes() for path in state.rglob("*") if path.is_file()}
        target.write_bytes(target_bytes)
        target.chmod(target_mode)
        repaired = run([*command, "env", "--format", "json"], cwd=REPOSITORY_ROOT, env=environment)
        assert json.loads(repaired.stdout)["variables"] == {"RUSTC_WRAPPER": str(wrapper)}
        assert json.loads(repaired.stdout)["paths"] == [str(wrapper.parent)]
        wrapper.write_bytes(b"foreign frontend; preserve\n")
        refused = run(
            [*command, "install", "sccache", "--elevation", "never"],
            cwd=REPOSITORY_ROOT,
            env=environment,
            check=False,
        )
        assert refused.returncode != 0
        assert "preserving foreign" in refused.stderr
        assert wrapper.read_bytes() == b"foreign frontend; preserve\n"
        assert raw.read_bytes() == payload
        wrapper.write_bytes(original)
        with tempfile.TemporaryDirectory(prefix="sccache-bridge-", dir="/tmp") as scratch:
            physical = Path(scratch).resolve()
            # A compiler call registers the Git working tree it runs in, none outside one.
            checkout = physical / "repo"
            checkout.mkdir()
            run(
                ["git", "-c", "init.templateDir=", "init", "--quiet", checkout],
                cwd=physical,
                env=environment,
            )
            mismatch = run(
                [
                    *command,
                    "sccache",
                    "--managed",
                    "--raw-executable",
                    str(root / "wrong-selected-client"),
                    "--",
                    "compiler",
                ],
                cwd=physical,
                env={**environment, "KEROACK_CACHE_ROOT": str(physical / "cache")},
                check=False,
            )
            assert mismatch.returncode == 1
            assert "differs from the selected verified payload" in mismatch.stderr
            assert not started.exists()
            refused = run(
                [wrapper, "compiler", "", "雪", "--package-execution", "invalid"],
                cwd=checkout,
                env={
                    **environment,
                    "KEROACK_CACHE_ROOT": str(physical / "cache"),
                    "SCCACHE_DIR": "/forged-payload",
                    "SCCACHE_SERVER_UDS": "/forged-endpoint",
                    "SCCACHE_BASEDIRS": "/forged-root",
                },
                check=False,
            )
            assert refused.returncode == 1
            assert "foreground server exited before readiness" in refused.stderr
            assert started.read_text().splitlines() == [
                str(physical / "cache/sccache"),
                str(physical / f"cache/sccache.keroack-sccache/{pin}/server.sock"),
                str(checkout),
                "1",
                "1",
                "0",
                "0",
            ]
            started.unlink()
            preparation = run(
                [wrapper, "--prepare-guarded"],
                cwd=checkout,
                env={**environment, "KEROACK_CACHE_ROOT": str(physical / "cache")},
                check=False,
            )
            assert preparation.returncode == 1
            assert "foreground server exited before readiness" in preparation.stderr
            assert started.exists(), "explicit guarded preparation did not start admitted storage"
            started.unlink()
            invocation_root = checkout
            invocation_env = {**environment, "KEROACK_CACHE_ROOT": str(physical / "cache")}
            invocation: list[str | Path] = [wrapper, "compiler"]
            if admission == "payload_alias":
                # The server's coordination folder, which Infra names beside the family's, is an
                # alias of another: the engine stores and coordinates in physical folders alone,
                # and refuses before it starts anything.
                legacy = physical / "cache/sccache-coordination-elsewhere"
                (physical / "cache/sccache.keroack-sccache").rename(legacy)
                (legacy / "retained").write_text("legacy cache payload\n")
                (physical / "cache/sccache.keroack-sccache").symlink_to(
                    legacy, target_is_directory=True
                )
            elif admission == "root_separator":
                invocation_root = physical / f"repo{os.pathsep}split"
                invocation_root.mkdir()
                run(
                    ["git", "-c", "init.templateDir=", "init", "--quiet", invocation_root],
                    cwd=physical,
                    env=environment,
                )
            elif admission == "bound_cargo":
                invocation_root = physical / "owner"
                invocation_root.mkdir()
                run(
                    ["git", "-c", "init.templateDir=", "init", "--quiet", invocation_root],
                    cwd=physical,
                    env=environment,
                )
                invocation = [
                    *command,
                    "cache",
                    "cargo-build",
                    "run",
                    "--owner",
                    invocation_root,
                    "--",
                    wrapper,
                    "compiler",
                ]
            else:
                assert admission in {"attach_only", "invalid_control"}
                invocation_env["KEROACK_SCCACHE_ATTACH_ONLY"] = (
                    "1" if admission == "attach_only" else "invalid"
                )
            coordination = physical / "cache/sccache.keroack-sccache"
            before = {path: path.read_bytes() for path in coordination.rglob("*") if path.is_file()}
            refused = run(invocation, cwd=invocation_root, env=invocation_env, check=False)
            assert not started.exists(), f"{admission} reached managed server startup"
            assert refused.returncode == 1
            assert before == {
                path: path.read_bytes() for path in coordination.rglob("*") if path.is_file()
            }
            if admission == "payload_alias":
                assert (legacy / "retained").read_text() == "legacy cache payload\n"
        assert json.loads(activated.stdout).get("managed_sccache") == {
            "schema": 1,
            "state": "managed",
            "ensure": [str(wrapper), "--prepare-guarded"],
            "compiler_environment": [["KEROACK_SCCACHE_ATTACH_ONLY", "1"]],
            "bindings": {"RUSTC_WRAPPER": str(wrapper)},
            "path": str(wrapper.parent),
        }

    raw.write_bytes(payload + b"# tampered executable\n")
    refused = run(
        [*command, "verify", *policy, "--capability", "sccache"],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert refused.returncode != 0
    activated = run(
        [*command, "env", *policy, "--format", "json"], cwd=REPOSITORY_ROOT, env=environment
    )
    assert json.loads(activated.stdout)["variables"] == {}
    assert json.loads(activated.stdout)["paths"] == []
    assert "managed_sccache" not in json.loads(activated.stdout)
    if execution == "host":
        with tempfile.TemporaryDirectory(prefix="sccache-identity-", dir="/tmp") as scratch:
            refused = run(
                [wrapper, "compiler"],
                cwd=Path(scratch),
                env={**environment, "KEROACK_CACHE_ROOT": str(Path(scratch) / "cache")},
                check=False,
            )
            assert refused.returncode == 1
            # The frontend verifies the raw executable before it dispatches to the engine.
            assert "has an unverified raw executable" in refused.stderr
            assert not started.exists()


def pinned_sccache() -> Path:
    """The pinned sccache executable this machine provisions: the one PATH names, or the raw
    executable of the managed frontend PATH names, as the record beside it says."""
    found = shutil.which("sccache")
    if found is None:
        pytest.skip("sccache is not provisioned")
    record = Path(found).parent / ".keroack-managed-commands.json"
    if record.is_file():
        for command in json.loads(record.read_text(encoding="utf-8"))["commands"]:
            if command["name"] == "sccache":
                return Path(command["raw"]["path"])
    return Path(found)


def published_frontend(tmp_path: Path) -> tuple[dict[str, str], Path]:
    """A provisioning environment and the managed sccache frontend the engine publishes there,
    over the real pinned sccache, from a synthetic catalog naming its archive in the download
    cache."""
    raw_payload = pinned_sccache().read_bytes()
    catalog = load_catalog()
    sccache_artifact = artifact(catalog, "sccache-linux-x64")
    environment = provision_environment(tmp_path)
    archive_bytes = io.BytesIO()
    with tarfile.open(fileobj=archive_bytes, mode="w:gz") as archive:
        member = tarfile.TarInfo(f"{sccache_artifact['archive_root_name']}/sccache")
        member.size, member.mode = len(raw_payload), 0o755
        archive.addfile(member, io.BytesIO(raw_payload))
    digest = hashlib.sha256(archive_bytes.getvalue()).hexdigest()
    sccache_artifact["sha256"], sccache_artifact["size"] = digest, len(archive_bytes.getvalue())
    sccache_artifact["critical_files"] = [
        {"path": "sccache", "sha256": hashlib.sha256(raw_payload).hexdigest()}
    ]
    sccache_artifact["url"] = "https://sccache.invalid/sccache-linux-x64.tar.gz"
    synthetic = tmp_path / "synthetic infra"
    (synthetic / "provision").mkdir(parents=True)
    (synthetic / "provision" / "catalog.json").write_text(json.dumps(catalog) + "\n", "ascii")
    cache = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"sccache-linux-x64-{digest}"
    cache.parent.mkdir()
    cache.write_bytes(archive_bytes.getvalue())
    installed = run(
        [
            ENGINE,
            "--infra",
            synthetic,
            "install",
            "--capability",
            "sccache",
            "--elevation",
            "never",
        ],
        cwd=REPOSITORY_ROOT,
        env=environment,
        check=False,
    )
    assert installed.returncode == 0, installed.stderr
    published = Path(environment["GITHUB_ENV"]).read_text(encoding="utf-8").splitlines()
    return environment, Path(published[0].removeprefix("RUSTC_WRAPPER="))


@pytest.mark.heavy
@requires_linux_x64
def test_the_managed_frontend_cold_starts_its_server_and_builds_cargo_binaries(
    tmp_path: Path,
) -> None:
    """The published frontend cold-starts the real pinned sccache as its managed server, then
    compiles through it a crate whose integration test reads its hyphenated binary's path from
    CARGO_BIN_EXE_<bin>, which reaches the compiler only where no shell stands between them. The
    crate lies in no working tree, which the frontend's walk to its .git already knows, so no
    compilation asks Git for a top level."""
    cargo, git = shutil.which("cargo"), shutil.which("git")
    if cargo is None or git is None:
        pytest.skip("cargo and git are not provisioned")
    shim = tmp_path / "git shim"
    shim.mkdir()
    asked = tmp_path / "git calls"
    (shim / "git").write_text(f'#!/bin/sh\necho "$*" >> "{asked}"\nexec "{git}" "$@"\n')
    (shim / "git").chmod(0o755)
    environment, wrapper = published_frontend(tmp_path)
    crate = tmp_path / "crate"
    for name, text in {
        "Cargo.toml": '[package]\nname = "probe"\nversion = "0.1.0"\nedition = "2021"\n\n'
        '[[bin]]\nname = "probe-check"\npath = "src/main.rs"\n',
        "src/main.rs": "fn main() {}\n",
        "tests/bin.rs": "#[test]\nfn the_binary_is_built() {\n    assert!(std::path::Path::new("
        'env!("CARGO_BIN_EXE_probe-check")).is_file());\n}\n',
    }.items():
        (crate / name).parent.mkdir(parents=True, exist_ok=True)
        (crate / name).write_text(text, encoding="utf-8")
    building = {
        **environment,
        "PATH": os.pathsep.join([str(shim), os.environ["PATH"]]),
        "CARGO_HOME": str(tmp_path / "cargo home"),
        "CARGO_TARGET_DIR": str(tmp_path / "target"),
        "CARGO_INCREMENTAL": "0",
        "CARGO_BUILD_JOBS": "2",
        **{
            name: os.environ[name]
            for name in ("RUSTUP_HOME", "RUSTUP_TOOLCHAIN")
            if name in os.environ
        },
    }
    run([cargo, "generate-lockfile", "--offline"], cwd=crate, env=building)
    # The server's socket lies beneath the cache root, within the Unix socket pathname limit.
    with tempfile.TemporaryDirectory(prefix="sccache-cold-", dir="/tmp") as scratch:
        building["KEROACK_CACHE_ROOT"] = str(Path(scratch).resolve() / "cache")
        try:
            built = run(
                [cargo, "test", "--no-run", "--locked", "--offline"],
                cwd=crate,
                env={**building, "RUSTC_WRAPPER": str(wrapper)},
                check=False,
            )
            assert built.returncode == 0, built.stderr
        finally:
            run([wrapper, "--stop-server"], cwd=crate, env=building, check=False)
    calls = asked.read_text(encoding="utf-8").splitlines() if asked.exists() else []
    assert not [call for call in calls if "--show-toplevel" in call]


# Where the crate a build starts from lies, whether it is a Git checkout, and whether the
# frontend admits its compiles; Cargo's home is the cargo family's folder but where moved.
PLACEMENTS = {
    "cargo family": ("crate", False, True),
    "cargo home in a checkout": ("crate", False, False),
    "checkout in a family": ("downloads/project", True, False),
    "checkout in the cargo family": ("cargo/project", True, False),
    "registry sources": ("cargo/registry/src/index.example-0123456789abcdef/vendored", True, True),
}


@pytest.mark.heavy
@requires_linux_x64
@pytest.mark.parametrize("placement", PLACEMENTS)
def test_the_managed_frontend_compiles_a_git_dependency_in_cargos_home(
    tmp_path: Path, placement: str
) -> None:
    """Cargo compiles a git dependency from its own checkout in Cargo's home, the cargo family's
    folder, and a registry dependency from its sources there, even one that ships a .git: those
    working trees among Cargo's dependency sources are that family's content, which the frontend
    compiles through its server, offline, registering no root for them and asking Git nothing
    about them. A Cargo home placed inside a project's checkout is no admitted cache folder, and a
    project's checkout elsewhere in a family's folder, the cargo family's included, is no family's
    content."""
    cargo, git = shutil.which("cargo"), shutil.which("git")
    if cargo is None or git is None:
        pytest.skip("cargo and git are not provisioned")
    shim = tmp_path / "git shim"
    shim.mkdir()
    asked = tmp_path / "git calls"
    (shim / "git").write_text(f'#!/bin/sh\necho "$*" >> "{asked}"\nexec "{git}" "$@"\n')
    (shim / "git").chmod(0o755)
    environment, wrapper = published_frontend(tmp_path)
    location, checkout, admitted = PLACEMENTS[placement]
    # The cargo family's folder, where provisioning points Cargo's home, unless placed.
    home = Path(environment["XDG_STATE_HOME"]) / "keroack/infra/user-data/cargo"
    if placement == "cargo home in a checkout":
        run([git, "-c", "init.templateDir=", "init", "-q", tmp_path / "project"], cwd=tmp_path)
        home = tmp_path / "project/.cache/cargo"
        environment["KEROACK_CACHE_CARGO_PATH"] = str(home)
    folders = {"cargo": home, "downloads": Path(environment["KEROACK_DOWNLOAD_CACHE"])}
    first, _, rest = location.partition("/")
    crate = folders[first] / rest if first in folders else tmp_path / location
    dependency = tmp_path / "dependency"
    for root, manifest, source in (
        (dependency, "", "pub fn answer() -> u32 {\n    42\n}\n"),
        (
            crate,
            f'\n[dependencies]\ndependency = {{ git = "{dependency.as_uri()}" }}\n',
            "pub fn answer() -> u32 {\n    dependency::answer()\n}\n",
        ),
    ):
        (root / "src").mkdir(parents=True)
        (root / "src/lib.rs").write_text(source, encoding="utf-8")
        (root / "Cargo.toml").write_text(
            f'[package]\nname = "{root.name}"\nversion = "0.1.0"\nedition = "2024"\n{manifest}',
            encoding="utf-8",
        )
    run([git, "-c", "init.templateDir=", "init", "-q", dependency], cwd=tmp_path)
    run([git, "add", "-A"], cwd=dependency)
    run([git, "commit", "-q", "-m", "dependency"], cwd=dependency)
    if checkout:
        run([git, "-c", "init.templateDir=", "init", "-q", crate], cwd=tmp_path)
    building = {
        **environment,
        "PATH": os.pathsep.join([str(shim), os.environ["PATH"]]),
        "CARGO_HOME": str(home),
        "CARGO_TARGET_DIR": str(tmp_path / "target"),
        "CARGO_INCREMENTAL": "0",
        **{
            name: os.environ[name]
            for name in ("RUSTUP_HOME", "RUSTUP_TOOLCHAIN")
            if name in os.environ
        },
    }
    # Cargo fetches a file:// dependency from the disk.
    run([cargo, "generate-lockfile"], cwd=crate, env=building)
    asked.unlink(missing_ok=True)
    with tempfile.TemporaryDirectory(prefix="sccache-git-", dir="/tmp") as scratch:
        cache = Path(scratch).resolve() / "cache"
        building["KEROACK_CACHE_ROOT"] = str(cache)
        try:
            built = run(
                [cargo, "build", "--locked", "--offline"],
                cwd=crate,
                env={**building, "RUSTC_WRAPPER": str(wrapper)},
                check=False,
            )
            roots = cache / "sccache.keroack-sccache" / package(load_catalog(), "sccache")["pin"]
            recorded = roots / "roots.json"
            registered = json.loads(recorded.read_text()) if recorded.exists() else []
        finally:
            run([wrapper, "--stop-server"], cwd=crate, env=building, check=False)
    if not admitted:
        assert built.returncode != 0
        assert "cache path overlaps the checkout or its Git metadata" in built.stderr
        return
    assert built.returncode == 0, built.stderr
    assert registered == []
    calls = asked.read_text(encoding="utf-8").splitlines() if asked.exists() else []
    assert not [call for call in calls if str(home) in call]


@pytest.mark.heavy
def test_public_bootstrap_help_exposes_package_execution_policy(tmp_path: Path) -> None:
    assert BASH is not None
    result = run([BASH, REPOSITORY_ROOT / "install.sh", "--help"], cwd=tmp_path)
    assert "[--package-execution host|ci] (host by default)" in result.stdout
    assert any(
        line.strip().startswith("env ") and "--package-execution host|ci" in line
        for line in result.stdout.splitlines()
    )


@pytest.mark.heavy
@requires_linux_x64
def test_native_no_service_is_authoritative_but_ci_and_failure_are_unqualified(
    tmp_path: Path,
) -> None:
    environment = provision_environment(tmp_path)
    native = run([ENGINE, "env"], cwd=REPOSITORY_ROOT, env=environment)
    assert json.loads(native.stdout).get("managed_sccache") == {"schema": 1, "state": "none"}
    ci = run([ENGINE, "env", "--package-execution", "ci"], cwd=REPOSITORY_ROOT, env=environment)
    assert "managed_sccache" not in json.loads(ci.stdout)
    config = tmp_path / "invalid-config.toml"
    config.write_text("schema=999\n")
    invalid = run(
        [ENGINE, "env", "--cache"],
        cwd=REPOSITORY_ROOT,
        env={**environment, "KEROACK_CONFIG": str(config)},
        check=False,
    )
    assert invalid.returncode == 0, invalid.stderr
    snapshot = json.loads(invalid.stdout)
    assert snapshot["error"]
    assert "managed_sccache" not in snapshot
    root = (
        Path(environment["XDG_DATA_HOME"])
        / "keroack/packages/sccache"
        / package(load_catalog(), "sccache")["pin"]
    )
    root.mkdir(parents=True)
    (root / "foreign").write_text("unowned compiler root\n")
    foreign = run([ENGINE, "env"], cwd=REPOSITORY_ROOT, env=environment)
    assert "managed_sccache" not in json.loads(foreign.stdout)
    digest = hashlib.sha256((REPOSITORY_ROOT / "provision/catalog.json").read_bytes()).hexdigest()
    state = (
        Path(environment["XDG_STATE_HOME"])
        / "keroack/infra/catalogs"
        / digest
        / "root-overrides-linux-x64.json"
    )
    state.parent.mkdir(parents=True)
    state.write_text('{"schema":99,"roots":[]}\n')
    failed = run([ENGINE, "env"], cwd=REPOSITORY_ROOT, env=environment)
    snapshot = json.loads(failed.stdout)
    assert snapshot["error"]
    assert "managed_sccache" not in snapshot


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("capability", "distribution"),
    [
        ("rsync", "rsync"),
        ("certutil", "libnss3-tools"),
        ("bwrap", "bubblewrap"),
        ("sqlite3", "sqlite3"),
    ],
)
def test_a_distribution_capability_resolves_to_its_package(
    capability: str, distribution: str
) -> None:
    """rsync, NSS's certutil, which builds a browser's trust store, bubblewrap's bwrap, which
    gives a native browser suite its private mounts, and sqlite3, which copies a database in use
    with its .backup command, come from the distribution's packages."""
    result = subprocess.run(
        [
            BASH or "bash",
            str(REPOSITORY_ROOT / "provision/packages.sh"),
            "plan",
            "--capability",
            "git",
            "--capability",
            capability,
            "--format",
            "json",
        ],
        capture_output=True,
        text=True,
        check=False,
        timeout=60,
    )
    assert result.returncode == 0, result.stderr
    plan = json.loads(result.stdout)
    assert plan["capabilities"] == sorted(["git", capability])
    assert capability in [row["package"] for row in plan["packages"]]
    catalog = json.loads((REPOSITORY_ROOT / "provision/catalog.json").read_text(encoding="utf-8"))
    package = next(entry for entry in catalog["packages"] if entry["id"] == capability)
    assert package["strategy"] == "package-manager"
    assert package["platform_bindings"]["linux-x64"]["install_ids"] == [distribution]
