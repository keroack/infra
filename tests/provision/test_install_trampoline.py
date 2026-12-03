import hashlib
import io
import json
import os
import re
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import time
import zipfile
from collections.abc import Mapping
from pathlib import Path

import pytest

from conftest import BASH, REPOSITORY_ROOT, make_executable, posix


def sh_posix(path: Path) -> str:
    text = path.resolve().as_posix()
    if os.name == "nt" and len(text) >= 2 and text[1] == ":":
        return f"/{text[0].lower()}{text[2:]}"
    return text


INSTALL_SH = REPOSITORY_ROOT / "install.sh"


def resolve_sh() -> str | None:
    if os.name != "nt":
        return shutil.which("sh")
    if BASH is None:
        return None
    candidate = Path(BASH).with_name("sh.exe")
    return os.fspath(candidate) if candidate.is_file() else BASH


SH = resolve_sh()
POWERSHELL_HOSTS = tuple(
    executable
    for executable in ("pwsh", "nativepowershell", "powershell.exe")
    if shutil.which(executable) is not None
)
requires_sh = pytest.mark.skipif(SH is None, reason="POSIX sh is not installed")
requires_powershell = pytest.mark.skipif(
    os.name != "nt", reason="native PowerShell 5.1 trampoline contract"
)


def _isolate_env(home: Path, extra: Mapping[str, str] | None = None) -> dict[str, str]:
    # The cache placement and the configuration's per-key variables place caches too: a test
    # names those it means, and the host's never reach it.
    environment = {
        name: value
        for name, value in os.environ.items()
        if not name.startswith(("KEROACK_CACHE_", "KEROACK_CONFIG", "KEROACK_JOB_IMAGE_"))
    }
    for name in (
        "KEROACK_PROVISION_LAUNCHER",
        "KEROACK_ENGINE_CACHE",
        "GITHUB_ACTIONS",
        "XDG_CONFIG_HOME",
        "XDG_STATE_HOME",
    ):
        environment.pop(name, None)
    environment["HOME"] = os.fspath(home)
    environment["XDG_CACHE_HOME"] = os.fspath(home / "cache")
    environment["CAPTURE_PATH"] = os.fspath(home / "captured arguments")
    environment["ENGINE_STATUS"] = "0"
    if extra:
        environment.update(extra)
    return environment


def _artifact_for_sh() -> str:
    assert SH is not None
    probe = subprocess.run(
        (SH, "-c", 'printf "%s:%s\\n" "$(command -p uname -s)" "$(command -p uname -m)"'),
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    if probe.returncode != 0:
        pytest.skip("uname is unavailable to the POSIX trampoline")
    identity = probe.stdout.strip()
    operating_system, _, architecture = identity.partition(":")
    arch = {"x86_64": "x64", "amd64": "x64", "arm64": "arm64", "aarch64": "arm64"}.get(architecture)
    if arch is not None:
        if operating_system == "Linux":
            return f"keroack-provision-linux-{arch}"
        if operating_system == "Darwin":
            return f"keroack-provision-macos-{arch}"
        if operating_system.startswith(("MINGW", "MSYS", "CYGWIN")):
            return f"keroack-provision-windows-{arch}.exe"
    pytest.skip(f"unsupported trampoline platform: {identity}")


def _write_forbidden_curl(bin_dir: Path) -> None:
    bin_dir.mkdir(parents=True, exist_ok=True)
    curl = bin_dir / "curl"
    wget = bin_dir / "wget"
    script = (
        "#!/bin/sh\nprintf 'error: network is forbidden in this test: %s\\n' \"$*\" >&2\nexit 91\n"
    )
    for path in (curl, wget):
        path.write_text(script, encoding="ascii", newline="\n")
        path.chmod(path.stat().st_mode | stat.S_IXUSR)


def _write_fixture_downloader(bin_dir: Path, fixture: Path, log: Path, executable: str) -> None:
    bin_dir.mkdir(parents=True, exist_ok=True)
    script = (
        "#!/bin/sh\n"
        "set -eu\n"
        ': "${CURL_LOG:?}"\n'
        ': "${CURL_FIXTURE:?}"\n'
        "url=''\n"
        'for argument in "$@"; do\n'
        "  case $argument in\n"
        "    https://*) url=$argument ;;\n"
        "  esac\n"
        "done\n"
        '[ -n "$url" ] || exit 92\n'
        'printf "%s\\n" "$url" >> "$CURL_LOG"\n'
        "base=${url##*/}\n"
        'if [ "${CURL_STREAM_FOREVER-}" = 1 ]; then\n'
        '  printf "%s\\n" "$$" > "$CURL_PID_MARKER"\n'
        '  printf "started\\n" > "$CURL_STARTED_MARKER"\n'
        '  trap \'printf "terminated\\n" > "$CURL_TERM_MARKER"; exit 143\' TERM\n'
        "  trap '' PIPE\n"
        "  while :; do\n"
        '    printf "0000000000000000000000000000000000000000000000000000000000000000" '
        "2> /dev/null || :\n"
        "  done\n"
        "fi\n"
        'if [ "${CURL_WAIT_FOREVER-}" = 1 ]; then\n'
        '  printf "%s\\n" "$$" > "$CURL_PID_MARKER"\n'
        '  printf "started\\n" > "$CURL_STARTED_MARKER"\n'
        '  trap \'printf "terminated\\n" > "$CURL_TERM_MARKER"; exit 143\' TERM\n'
        "  while :; do :; done\n"
        "fi\n"
        'if [ "${CURL_EMPTY-}" = 1 ]; then exit 0; fi\n'
        'cat "$CURL_FIXTURE/$base"\n'
        'exit "${CURL_STATUS:-0}"\n'
    )
    make_executable(bin_dir / executable, script)
    log.write_text("", encoding="ascii")
    if not fixture.is_dir():
        raise AssertionError("curl fixture directory is missing")


def _write_fixture_curl(bin_dir: Path, fixture: Path, log: Path) -> None:
    _write_fixture_downloader(bin_dir, fixture, log, "curl")


def _isolated_posix_tool_path(bin_dir: Path) -> str:
    for name in (
        "awk",
        "basename",
        "cat",
        "chmod",
        "cp",
        "dd",
        "dirname",
        "find",
        "head",
        "mkdir",
        "mkfifo",
        "mktemp",
        "mv",
        "od",
        "rm",
        "shasum",
        "sha256sum",
        "sort",
        "tr",
        "wc",
    ):
        target = shutil.which(name)
        if target is not None and not (bin_dir / name).exists():
            (bin_dir / name).symlink_to(target)
    return sh_posix(bin_dir)


def _write_failing_head(bin_dir: Path) -> None:
    make_executable(bin_dir / "head", "#!/bin/sh\ndd bs=1 count=1 >/dev/null 2>&1 || :\nexit 74\n")


def _write_recording_wc(bin_dir: Path, log: Path) -> None:
    real_wc = shutil.which("wc")
    if real_wc is None:
        pytest.skip("wc is unavailable")
    script = (
        "#!/bin/sh\n"
        f'result=$("{sh_posix(Path(real_wc))}" -c)\n'
        'printf "%s\\n" "$result" >> "$WC_LOG"\n'
        'printf "%s\\n" "$result"\n'
    )
    make_executable(bin_dir / "wc", script)
    log.write_text("", encoding="ascii")


def _launcher_kind_for_sh() -> str:
    return "git-bash" if _artifact_for_sh().endswith(".exe") else "sh"


def _run_sh(
    *arguments: str, cwd: Path, env: dict[str, str], stdin: bytes | None = None
) -> subprocess.CompletedProcess[str]:
    assert SH is not None
    command: list[str] = [SH]
    if stdin is None:
        command.extend(arguments)
    else:
        command.extend(("-s", "--", *arguments))
    with subprocess.Popen(
        command,
        cwd=cwd,
        env=env,
        stdin=subprocess.PIPE if stdin is not None else None,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        start_new_session=os.name != "nt",
        text=True,
        encoding="utf-8",
        errors="replace",
    ) as process:
        try:
            stdout, stderr = process.communicate(
                None if stdin is None else stdin.decode("ascii"), timeout=15
            )
        except subprocess.TimeoutExpired:
            if os.name == "nt":
                process.kill()
            else:
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            process.communicate()
            raise
        result = subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
    if os.name == "nt" and result.returncode != 0 and "WSL (" in result.stderr:
        pytest.skip("POSIX sh is not functional on this Windows host")
    return result


# A Go toolchain whose build records its command line and environment, then writes an engine
# that captures its arguments and launcher.
FAKE_GO = r"""#!/bin/sh
set -eu
printf 'go %s\n' "$*" >> "$GO_LOG"
for name in CGO_ENABLED GOTOOLCHAIN GOWORK GOENV GOFLAGS GOCACHE GOMODCACHE GOOS GOARCH; do
  eval "value=\${$name-unset}"
  printf '%s=%s\n' "$name" "$value" >> "$GO_LOG"
done
printf 'PWD=%s\n' "$(pwd -P)" >> "$GO_LOG"
out=''
while [ $# -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; fi
  shift
done
[ -n "$out" ] || exit 2
if [ "${WINDOWS_SIMULATION-}" = 1 ]; then out=$(cygpath -u "$out"); fi
cat > "$out" << 'ENGINE'
#!/bin/sh
printf "%s\0" "$@" > "$CAPTURE_PATH"
if [ -n "${LAUNCHER_CAPTURE-}" ]; then
  printf "%s\n" "${KEROACK_PROVISION_LAUNCHER-}" > "$LAUNCHER_CAPTURE"
fi
if [ -n "${ENGINE_ENV_CAPTURE-}" ]; then
  printf '%s\n' "${GOOS-unset}" "${CGO_ENABLED-unset}" \
    "${MSYS2_ARG_CONV_EXCL-unset}" "${MSYS_NO_PATHCONV-unset}" > "$ENGINE_ENV_CAPTURE"
fi
if [ -n "${DOWNLOAD_CACHE_CAPTURE-}" ]; then
  printf '%s\n' "${KEROACK_DOWNLOAD_CACHE-unset}" > "$DOWNLOAD_CACHE_CAPTURE"
fi
exit "${ENGINE_STATUS:-0}"
ENGINE
chmod +x "$out"
"""


def _platform_for_sh() -> str:
    return _artifact_for_sh().removeprefix("keroack-provision-").removesuffix(".exe")


def _write_go_archive(
    path: Path, platform: str | None = None, *, valid: bool = True, toolchain: str = FAKE_GO
) -> str:
    """A Go release archive holding the fake toolchain; its SHA-256."""
    path.parent.mkdir(parents=True, exist_ok=True)
    script_bytes = toolchain.encode("ascii")
    if (platform or _platform_for_sh()).startswith("windows-"):
        with zipfile.ZipFile(path, "w") as archive:
            zip_member = zipfile.ZipInfo("go/bin/go.exe" if valid else "go/bin/other.exe")
            zip_member.external_attr = (stat.S_IFREG | 0o755) << 16
            archive.writestr(zip_member, script_bytes)
        return hashlib.sha256(path.read_bytes()).hexdigest()
    with tarfile.open(path, "w:gz") as archive:
        for name, mode, data in (
            ("go", 0o755, None),
            ("go/bin", 0o755, None),
            ("go/bin/go", 0o755, script_bytes),
        ):
            member = tarfile.TarInfo(name)
            member.mode = mode
            if data is None:
                member.type = tarfile.DIRTYPE
                archive.addfile(member)
            else:
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _write_infra_checkout(
    root: Path, go_sha256: str, artifact_platform: str | None = None, size: int | None = None
) -> None:
    """A checkout holding the trampoline, a catalog naming the host's Go, and engine inputs."""
    platform = artifact_platform or _platform_for_sh()
    windows = platform.startswith("windows-")
    root.mkdir(parents=True)
    shutil.copy2(INSTALL_SH, root / "install.sh")
    catalog = {
        "schema": 1,
        "artifacts": [
            {
                "id": f"go-{platform}",
                "version": "1.27.1",
                "kind": "archive",
                "platform": platform,
                "url": "https://go.example.test/" + ("go.zip" if windows else "go.tar.gz"),
                "sha256": go_sha256,
                "size": size,
                "archive": "zip" if windows else "tar-gz",
                "archive_root_name": "go",
                "installed_executable": "bin/go.exe" if windows else "bin/go",
            }
        ],
    }
    (root / "provision").mkdir()
    (root / "provision" / "catalog.json").write_text(
        json.dumps(catalog, indent=2) + "\n", encoding="utf-8", newline="\n"
    )
    for name, text in {
        "provision/cmd/keroack-provision/main.go": "package main\n\nfunc main() {}\n",
        "provision/internal/part/part.go": "package part\n",
        "provision/internal/part/part_test.go": "package part\n",
        "provision/internal/part/testdata/case.txt": "case\n",
        "go.mod": "module example.test/infra\n\ngo 1.27.1\n",
        "go.sum": "",
    }.items():
        (root / name).parent.mkdir(parents=True, exist_ok=True)
        (root / name).write_text(text, encoding="utf-8", newline="\n")


def _bootstrap_environment(tmp_path: Path) -> dict[str, str]:
    home = tmp_path / "home"
    home.mkdir()
    forbidden = tmp_path / "forbidden-bin"
    _write_forbidden_curl(forbidden)
    environment = _isolate_env(home)
    for name in ("GOCACHE", "GOMODCACHE", "GOFLAGS", "GOROOT", "KEROACK_CACHE_ROOT"):
        environment.pop(name, None)
    environment["KEROACK_DOWNLOAD_CACHE"] = os.fspath(tmp_path / "downloads")
    environment["GO_LOG"] = os.fspath(tmp_path / "go.log")
    environment["PATH"] = os.pathsep.join((os.fspath(forbidden), environment.get("PATH", "")))
    return environment


def _seed_go(environment: dict[str, str], archive: Path, sha256: str) -> Path:
    cached = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"go-{_platform_for_sh()}-{sha256}"
    cached.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(archive, cached)
    return cached


def _builds(environment: dict[str, str]) -> int:
    log = Path(environment["GO_LOG"])
    return log.read_text(encoding="utf-8").count("go build ") if log.exists() else 0


def _captured(environment: dict[str, str]) -> list[bytes]:
    return Path(environment["CAPTURE_PATH"]).read_bytes().split(b"\0")


def _engine_info_records(stdout: str | bytes) -> list[tuple[str, str]]:
    """The tagged records engine-info prints: NUL-delimited tag/value pairs, complete or
    absent, so a successful stdout is exactly one whole record."""
    raw = stdout.encode("utf-8") if isinstance(stdout, str) else stdout
    fields = raw.split(b"\0")
    assert fields[-1] == b"", "the record stream must end with NUL"
    fields = fields[:-1]
    assert len(fields) % 2 == 0, "the record stream must pair each tag with one value"
    return [
        (fields[index].decode("utf-8"), fields[index + 1].decode("utf-8"))
        for index in range(0, len(fields), 2)
    ]


def _windows_bootstrap(
    tmp_path: Path, *, machine: str = "34404", valid: bool = True
) -> tuple[Path, dict[str, str], str]:
    """Synthetic OS adapters with real ZIP extraction and the existing fake Go."""
    platform = "windows-arm64" if machine == "43620" else "windows-x64"
    archive = tmp_path / "fixture/go.zip"
    digest = _write_go_archive(archive, platform, valid=valid)
    root = tmp_path / "checkout with spaces"
    _write_infra_checkout(root, digest, artifact_platform=platform)
    launcher = root / "install.sh"
    # command -p bypasses PATH; substitute only that OS observation.
    launcher.write_text(launcher.read_text().replace("command -p uname", "uname"), encoding="ascii")
    environment = _bootstrap_environment(tmp_path)
    adapters = tmp_path / "adapters"
    adapters.mkdir()
    make_executable(
        adapters / "uname",
        "#!/bin/sh\ncase $1 in -s) echo MINGW64_NT-10.0 ;; -m) echo x86_64 ;; esac\n",
    )
    make_executable(
        adapters / "cygpath",
        f"#!{sys.executable}\n"
        "import os, posixpath, sys\n"
        "mode, value = sys.argv[1:]\n"
        "value = value.replace('\\\\', '/')\n"
        # CSIDL 35 is the ProgramData Known Folder, which cygpath prints as a POSIX path.
        "if mode == '-F' and value == '35': value = os.environ['KNOWN_SHARED']\n"
        "elif mode == '-u':\n"
        f"    if value == 'W:/': value = '{tmp_path}/'\n"
        "    elif len(value) > 2 and value[1:3] == ':/': value = value[2:]\n"
        "    if value.startswith('/w/'): value = value[2:]\n"
        "    value = posixpath.normpath(value) + ('/' if value.endswith('/') else '')\n"
        "else: value = 'W:' + value\n"
        "print(value)\n",
    )
    make_executable(
        adapters / "powershell.exe",
        f"#!{sys.executable}\n"
        "import os, sys\n"
        "code = sys.argv[-1]\n"
        "if 'IsWow64Process2' in code:\n"
        "    if os.environ.get('FACTS_FAIL'): sys.exit(1)\n"
        "    print(os.environ['NATIVE_MACHINE'])\n"
        "    if 'GetFolderPath' in code: print(os.environ['KNOWN_LOCAL'])\n"
        "elif 'ReparsePoint' in code:\n"
        "    path = os.environ['KEROACK_INSTALL_PATH']\n"
        "    if os.environ.get('REPARSE_PATH', '!') in path: sys.exit(1)\n"
        "else: sys.exit('unexpected PowerShell operation')\n",
    )
    _write_fixture_curl(adapters, archive.parent, tmp_path / "download-urls")
    for name in ("MSYS2_ARG_CONV_EXCL", "MSYS_NO_PATHCONV", "GOOS", "CGO_ENABLED"):
        environment.pop(name, None)
    staging = tmp_path / "staging"
    staging.mkdir()
    environment.update(
        PATH=os.pathsep.join((str(adapters), environment["PATH"])),
        WINDOWS_SIMULATION="1",
        NATIVE_MACHINE=machine,
        KNOWN_LOCAL=f"W:{tmp_path}/Known Földers/Local",
        KNOWN_SHARED=f"/w{tmp_path}/Known Földers/Shared",
        LOCALAPPDATA=str(tmp_path / "untrusted ambient"),
        CURL_LOG=str(tmp_path / "download-urls"),
        CURL_FIXTURE=str(archive.parent),
        ENGINE_ENV_CAPTURE=str(tmp_path / "engine-env"),
        TMPDIR=str(staging),
    )
    return root, environment, digest


def _macos_bootstrap(tmp_path: Path) -> tuple[Path, dict[str, str]]:
    """A checkout whose trampoline sees macOS on Apple silicon through a uname adapter, with
    its Go archive in the download cache."""
    archive = tmp_path / "go.tar.gz"
    digest = _write_go_archive(archive, "macos-arm64")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, digest, artifact_platform="macos-arm64")
    launcher = root / "install.sh"
    # command -p uname bypasses PATH; substitute only that OS observation.
    launcher.write_text(launcher.read_text().replace("command -p uname", "uname"), encoding="ascii")
    environment = _bootstrap_environment(tmp_path)
    adapters = tmp_path / "adapters"
    adapters.mkdir()
    make_executable(
        adapters / "uname", "#!/bin/sh\ncase $1 in -s) echo Darwin ;; -m) echo arm64 ;; esac\n"
    )
    environment["PATH"] = os.pathsep.join((str(adapters), environment["PATH"]))
    cached = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"go-macos-arm64-{digest}"
    cached.parent.mkdir(parents=True)
    shutil.copy2(archive, cached)
    return root, environment


windows_simulation = pytest.mark.skipif(os.name == "nt", reason="synthetic Windows OS adapters")
linux_layers = pytest.mark.skipif(sys.platform != "linux", reason="the Linux configuration layers")


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize(("machine", "arch"), [("34404", "amd64"), ("43620", "arm64")])
def test_windows_cold_zip_build_uses_native_facts_and_preserves_boundaries(
    tmp_path: Path, machine: str, arch: str
) -> None:
    root, environment, digest = _windows_bootstrap(tmp_path, machine=machine)
    arguments = ("project", "--root", "W:/project path", "", 'a"b', "tail\\", "雪")
    environment["ENGINE_STATUS"] = "194"

    result = _run_sh(str(root / "install.sh"), *arguments, cwd=root, env=environment)

    assert result.returncode == 194, result.stderr
    cache = tmp_path / "Known Földers/Local/Keroack/Cache"
    engines = list((cache / "engine").glob("*/keroack-provision.exe"))
    assert len(engines) == 1
    assert not (tmp_path / "untrusted ambient").exists()
    assert _captured(environment) == [
        b"--infra",
        f"W:{root}".encode(),
        *(value.encode() for value in arguments),
        b"",
    ]
    log = Path(environment["GO_LOG"]).read_text()
    for setting in (
        "GOOS=windows",
        f"GOARCH={arch}",
        "CGO_ENABLED=0",
        "GOENV=off",
        "GOWORK=off",
        "GOTOOLCHAIN=local",
        f"GOCACHE=W:{cache}/go-build",
        f"GOMODCACHE=W:{cache}/go-mod",
    ):
        assert setting in log.splitlines()
    assert (tmp_path / "engine-env").read_text().splitlines() == ["unset"] * 4
    cached = (
        Path(environment["KEROACK_DOWNLOAD_CACHE"])
        / f"go-windows-{'x64' if arch == 'amd64' else arch}-{digest}"
    )
    assert zipfile.is_zipfile(cached)
    assert not cached.suffix
    assert list((tmp_path / "staging").iterdir()) == []
    environment["ENGINE_STATUS"] = "0"
    result = _run_sh(str(root / "install.sh"), "engine-path", cwd=root, env=environment)
    assert result.returncode == 0, result.stderr
    assert result.stdout == f"{engines[0]}\n"
    assert _builds(environment) == 1

    # A drive root is absolute, even though this host's root is not an Infra checkout.
    result = _run_sh(
        "--checkout",
        "W:/",
        "plan",
        "all",
        cwd=tmp_path,
        env=environment,
        stdin=(root / "install.sh").read_bytes(),
    )
    assert result.returncode == 1
    assert "provision catalog" in result.stderr
    assert (tmp_path / "download-urls").read_text().count("https:") == 1


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("spelling", ["drive", "mixed", "git-bash", "unc", "unc-backslash"])
def test_windows_normalizes_checkout_and_all_cache_overrides(tmp_path: Path, spelling: str) -> None:
    root, environment, _ = _windows_bootstrap(tmp_path)

    def spell(path: Path) -> str:
        value = str(path)
        return {
            "drive": ("W:" + value).replace("/", "\\"),
            "mixed": "W:" + value,
            "git-bash": "/w" + value,
            "unc": "/" + value,
            "unc-backslash": ("/" + value).replace("/", "\\"),
        }[spelling]

    cache = tmp_path / "explicit cache"
    downloads = tmp_path / "explicit downloads"
    engines = tmp_path / "explicit engines"
    environment.update(
        KEROACK_CACHE_ROOT=spell(cache),
        KEROACK_DOWNLOAD_CACHE=spell(downloads),
        KEROACK_ENGINE_CACHE=spell(engines),
    )
    result = _run_sh(
        "--checkout",
        spell(root),
        "engine-path",
        cwd=tmp_path,
        env=environment,
        stdin=(root / "install.sh").read_bytes(),
    )

    assert result.returncode == 0, result.stderr
    assert len(list(engines.glob("*/keroack-provision.exe"))) == 1
    assert result.stdout.startswith("//" if spelling.startswith("unc") else "/")
    assert Path(result.stdout.strip()).is_file()
    assert len(list(downloads.glob("go-windows-*"))) == 1
    assert (
        f"GOCACHE=W:{'/' if spelling.startswith('unc') else ''}{cache}/go-build"
        in Path(environment["GO_LOG"]).read_text()
    )
    # sh -c supplies a native $0 without asking this POSIX test host to open it.
    for self_path in (spell(root / "install.sh"), "./checkout with spaces/install.sh"):
        result = _run_sh(
            "-c",
            (root / "install.sh").read_text(),
            self_path,
            "engine-path",
            cwd=tmp_path,
            env=environment,
        )
        assert result.returncode == 0, result.stderr
        assert Path(result.stdout.strip()).is_file()
    assert _builds(environment) == 1


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("target", ["checkout", "cache", "downloads", "engines"])
def test_windows_unsafe_paths_fail_before_download_or_mutation(tmp_path: Path, target: str) -> None:
    root, environment, _ = _windows_bootstrap(tmp_path)
    arguments = [str(root / "install.sh")]
    paths = [
        "W:" + str(root if target == "checkout" else tmp_path / "never-created") + suffix
        for suffix in ("/bad:stream", "/bad.", "/../other", "/./other", "//other", "\n")
    ] + ["W:relative", "\\root-relative", "/\\root-relative", "//server", "//?/C:/cache"]
    for unsafe in paths:
        if target == "checkout":
            invocation = [*arguments, "--checkout", unsafe]
        else:
            name = {
                "cache": "KEROACK_CACHE_ROOT",
                "downloads": "KEROACK_DOWNLOAD_CACHE",
                "engines": "KEROACK_ENGINE_CACHE",
            }[target]
            environment[name] = unsafe
            invocation = arguments
        result = _run_sh(*invocation, "plan", "all", cwd=root, env=environment)

        assert result.returncode == 1
        assert "unsafe component" in result.stderr or "absolute" in result.stderr
        assert (tmp_path / "download-urls").read_text() == ""
        assert not (tmp_path / "never-created").exists()
        assert list((tmp_path / "staging").iterdir()) == []
    if target == "checkout":
        result = _run_sh(
            posix(INSTALL_SH),
            "--checkout",
            "/" + root.as_posix(),
            "plan",
            "all",
            cwd=root,
            env=_isolate_env(tmp_path),
        )
        assert result.returncode == 1
        assert "unsafe component" in result.stderr


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize(
    ("kind", "target"),
    [
        ("symlink", "checkout"),
        ("symlink", "cache"),
        ("reparse", "launcher"),
        ("reparse", "checkout"),
        ("reparse", "cache"),
    ],
)
def test_windows_refuses_linked_ancestors_before_resolution(
    tmp_path: Path, target: str, kind: str
) -> None:
    root, environment, _ = _windows_bootstrap(tmp_path)
    linked = tmp_path / "linked ancestor"
    if kind == "symlink":
        linked.symlink_to(root, target_is_directory=True)
    else:
        # A junction may be invisible to sh's -L; the native adapter must still refuse it.
        shutil.copytree(root, linked)
        environment["REPARSE_PATH"] = str(linked)
    launcher = linked / "install.sh" if target == "launcher" else root / "install.sh"
    arguments = [str(launcher)]
    if target == "checkout":
        arguments += ["--checkout", "W:" + str(linked)]
    if target == "cache":
        environment["KEROACK_DOWNLOAD_CACHE"] = "W:" + str(linked / "downloads")
    result = _run_sh(*arguments, "plan", "all", cwd=root, env=environment)
    assert result.returncode == 1
    assert "symbolic link" in result.stderr or "reparse" in result.stderr
    assert (tmp_path / "download-urls").read_text() == ""
    assert not (linked / "downloads").exists()


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("failure", ["missing-go", "missing-unzip", "linked-go", "directory-go"])
def test_windows_zip_failures_never_promote_a_toolchain(tmp_path: Path, failure: str) -> None:
    root, environment, digest = _windows_bootstrap(tmp_path, valid=failure != "missing-go")
    if failure == "missing-unzip":
        environment["PATH"] = _isolated_posix_tool_path(tmp_path / "adapters")
    elif failure in {"linked-go", "directory-go"}:
        archive = tmp_path / "fixture/go.zip"
        with zipfile.ZipFile(archive, "w") as zipped:
            if failure == "linked-go":
                target = zipfile.ZipInfo("go/bin/real-go.exe")
                target.external_attr = (stat.S_IFREG | 0o755) << 16
                zipped.writestr(target, FAKE_GO)
                member = zipfile.ZipInfo("go/bin/go.exe")
                member.external_attr = (stat.S_IFLNK | 0o777) << 16
                zipped.writestr(member, "real-go.exe")
            else:
                member = zipfile.ZipInfo("go/bin/go.exe/")
                member.external_attr = (stat.S_IFDIR | 0o755) << 16
                zipped.writestr(member, "")
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        catalog = root / "provision/catalog.json"
        data = json.loads(catalog.read_text())
        data["artifacts"][0]["sha256"] = digest
        catalog.write_text(json.dumps(data, indent=2))
    result = _run_sh(str(root / "install.sh"), "plan", "all", cwd=root, env=environment)
    assert result.returncode == 1
    assert {
        "missing-go": "holds no go/bin/go.exe",
        "linked-go": "holds no go/bin/go.exe",
        "directory-go": "holds no go/bin/go.exe",
        "missing-unzip": "unzip is required",
    }[failure] in result.stderr
    assert not list(tmp_path.rglob("go-" + digest))
    assert _builds(environment) == 0
    assert list((tmp_path / "staging").iterdir()) == []


@pytest.mark.heavy
@requires_sh
@windows_simulation
def test_windows_native_facts_fail_before_download(tmp_path: Path) -> None:
    root, environment, _ = _windows_bootstrap(tmp_path)
    for overrides in ({"KNOWN_LOCAL": ""}, {"NATIVE_MACHINE": "0"}, {"FACTS_FAIL": "1"}):
        result = _run_sh(
            str(root / "install.sh"), "plan", "all", cwd=root, env=environment | overrides
        )
        assert result.returncode == 1
        assert "native Windows" in result.stderr or "LocalApplicationData" in result.stderr
        assert (tmp_path / "download-urls").read_text() == ""


@pytest.mark.heavy
@requires_sh
def test_a_checkout_builds_its_engine_with_the_catalogs_go_and_runs_it(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout with spaces"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    environment["KEROACK_PROVISION_LAUNCHER"] = "powershell"
    environment["LAUNCHER_CAPTURE"] = os.fspath(tmp_path / "captured launcher")

    result = _run_sh(
        posix(root / "install.sh"),
        "install",
        "--root",
        "python=/root with spaces",
        "python",
        "3.14.7",
        cwd=root,
        env=environment,
    )

    assert result.returncode == 0, result.stderr
    assert _captured(environment) == [
        b"--infra",
        os.fsencode(sh_posix(root)),
        b"install",
        b"--root",
        b"python=/root with spaces",
        b"python",
        b"3.14.7",
        b"",
    ]
    assert (tmp_path / "captured launcher").read_text(
        encoding="ascii"
    ).strip() == _launcher_kind_for_sh()
    log = Path(environment["GO_LOG"]).read_text(encoding="utf-8")
    cache = Path(environment["XDG_CACHE_HOME"]) / "keroack"
    built = list((cache / "engine").glob("*/keroack-provision"))
    assert len(built) == 1, sorted(cache.rglob("*"))
    assert "go build -trimpath -buildvcs=false -ldflags -s -w -buildid= -o " in log
    assert log.rstrip().splitlines()[0].endswith(" ./provision/cmd/keroack-provision")
    for setting in (
        "CGO_ENABLED=0",
        "GOTOOLCHAIN=local",
        "GOWORK=off",
        "GOENV=off",
        "GOFLAGS=unset",
        f"GOCACHE={sh_posix(cache / 'go-build')}",
        f"GOMODCACHE={sh_posix(cache / 'go-mod')}",
        f"PWD={sh_posix(root)}",
    ):
        assert setting in log.splitlines(), log


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="POSIX permissions and symlink fixtures")
@pytest.mark.parametrize("kind", ["non-executable", "directory", "symlink", "dangling-symlink"])
def test_job_image_existing_unusable_engine_is_not_rebuilt(tmp_path: Path, kind: str) -> None:
    archive = tmp_path / "go.tar.gz"
    sha256 = _write_go_archive(archive)
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, archive, sha256)
    launcher = posix(root / "install.sh")
    built = _run_sh(launcher, "engine-path", cwd=root, env=environment)
    assert built.returncode == 0, built.stderr
    engine = Path(built.stdout.strip())
    if kind == "non-executable":
        engine.chmod(0o644)
    else:
        moved = engine.with_name("moved-engine")
        engine.rename(moved)
        if kind == "directory":
            engine.mkdir()
        else:
            engine.symlink_to(moved if kind == "symlink" else moved.with_name("missing"))

    environment["KEROACK_JOB_IMAGE_CATALOG"] = "a" * 64
    result = _run_sh(launcher, "install", "go", cwd=root, env=environment)
    diagnostic = "symbolic link" if kind.endswith("symlink") else "cached provision engine"
    assert result.returncode == 1, result
    assert diagnostic in result.stderr
    assert _builds(environment) == 1
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_job_image_engine_build_notice_is_phase_scoped(tmp_path: Path) -> None:
    archive = tmp_path / "go.tar.gz"
    go = FAKE_GO.replace("out=''", 'test "${FAIL_BUILD:-0}" != 1 || exit 33\n' + "out=''")
    sha256 = _write_go_archive(archive, toolchain=go)
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, archive, sha256)
    launcher = posix(root / "install.sh")
    notice = "::notice::provision engine built in this job: its image holds none for this key"

    ordinary = _run_sh(launcher, "install", "go", cwd=root, env=environment)
    assert ordinary.returncode == 0, ordinary
    assert notice not in ordinary.stderr

    environment["KEROACK_JOB_IMAGE_CATALOG"] = "a" * 64
    source = root / "provision/internal/part/part.go"
    source.write_text("package part\n// different engine key\n", encoding="utf-8")
    built = _run_sh(launcher, "install", "go", cwd=root, env=environment)
    assert built.returncode == 0, built
    assert _builds(environment) == 2
    assert built.stderr.splitlines().count(notice) == 1, built.stderr

    reused = _run_sh(launcher, "install", "go", cwd=root, env=environment)
    assert reused.returncode == 0, reused
    assert _builds(environment) == 2
    assert notice not in reused.stderr

    source.write_text("package part\n// failing engine key\n", encoding="utf-8")
    failed = _run_sh(launcher, "install", "go", cwd=root, env={**environment, "FAIL_BUILD": "1"})
    assert failed.returncode == 1, failed
    assert _builds(environment) == 3
    assert "could not build the provision engine" in failed.stderr
    assert notice not in failed.stderr


@pytest.mark.heavy
@requires_sh
def test_job_image_failing_executable_engine_is_run_once(tmp_path: Path) -> None:
    archive = tmp_path / "go.tar.gz"
    sha256 = _write_go_archive(archive)
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, archive, sha256)
    launcher = posix(root / "install.sh")
    built = _run_sh(launcher, "engine-path", cwd=root, env=environment)
    assert built.returncode == 0, built.stderr
    engine = Path(built.stdout.strip())
    engine.write_text('#!/bin/sh\nprintf "ran\\n" >> "$CAPTURE_PATH"\nexit 43\n', encoding="utf-8")
    environment["KEROACK_JOB_IMAGE_CATALOG"] = "a" * 64

    result = _run_sh(launcher, "install", "go", cwd=root, env=environment)
    assert result.returncode == 43, result
    assert Path(environment["CAPTURE_PATH"]).read_text().splitlines() == ["ran"]
    assert _builds(environment) == 1
    assert "::notice::provision engine" not in result.stderr


@pytest.mark.heavy
@requires_sh
def test_the_built_engine_serves_until_an_input_changes(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    def run() -> int:
        result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)
        assert result.returncode == 0, result.stderr
        return _builds(environment)

    assert run() == 1
    assert run() == 1
    (root / "provision/internal/part/part_test.go").write_text(
        "package part // changed\n", encoding="utf-8"
    )
    (root / "provision/internal/part/testdata/case.txt").write_text("changed\n", encoding="utf-8")
    assert run() == 1, "tests and their data build nothing"
    (root / "provision/internal/part/part.go").write_text(
        "package part // changed\n", encoding="utf-8"
    )
    assert run() == 2
    (root / "go.sum").write_text("example.test/dependency v1.0.0 h1:x\n", encoding="utf-8")
    assert run() == 3


@pytest.mark.heavy
@requires_sh
def test_engine_path_prints_the_engine_the_checkout_builds_without_running_it(
    tmp_path: Path,
) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    result = _run_sh(posix(root / "install.sh"), "engine-path", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    built = list(
        (Path(environment["XDG_CACHE_HOME"]) / "keroack" / "engine").glob("*/keroack-provision")
    )
    assert result.stdout == f"{sh_posix(built[0])}\n"
    assert _builds(environment) == 1
    assert not Path(environment["CAPTURE_PATH"]).exists()
    assert (
        _run_sh(
            posix(root / "install.sh"), "engine-path", "x", cwd=root, env=environment
        ).returncode
        == 1
    )


@pytest.mark.heavy
@requires_sh
@pytest.mark.parametrize(
    "name", ["asset ünicode.txt", "asset ünicode\\path.txt", "asset ünicode\npath.txt"]
)
def test_engine_info_reports_the_engines_path_key_platform_toolchain_and_inputs(
    tmp_path: Path, name: str
) -> None:
    if os.name == "nt" and ("\\" in name or "\n" in name):
        pytest.skip("POSIX filenames containing backslash or newline")
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout ünicode with spaces"
    _write_infra_checkout(root, sha256)
    relative = f"provision/internal/part/{name}"
    (root / relative).write_text("embedded input\n", encoding="utf-8")
    environment = _bootstrap_environment(tmp_path)
    if checksum := shutil.which("sha256sum"):
        make_executable(
            tmp_path / "forbidden-bin/sha256sum",
            f'#!/bin/sh\nexec "{sh_posix(Path(checksum))}" -b "$@"\n',
        )
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    result = _run_sh(posix(root / "install.sh"), "engine-info", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    built = list(
        (Path(environment["XDG_CACHE_HOME"]) / "keroack" / "engine").glob("*/keroack-provision")
    )
    assert len(built) == 1, sorted((Path(environment["XDG_CACHE_HOME"]) / "keroack").rglob("*"))
    records = _engine_info_records(result.stdout)
    assert records == [
        ("engine", sh_posix(built[0])),
        ("key", built[0].parent.name),
        ("platform", _platform_for_sh()),
        ("go", sha256),
        ("input", "go.mod"),
        ("input", "go.sum"),
        ("input", "provision/cmd/keroack-provision/main.go"),
        ("input", relative),
        ("input", "provision/internal/part/part.go"),
    ]
    assert b"".join(
        tag.encode("utf-8") + b"\0" + value.encode("utf-8") + b"\0" for tag, value in records
    ) == result.stdout.encode("utf-8")
    assert _builds(environment) == 1
    assert not Path(environment["CAPTURE_PATH"]).exists()

    warm = _run_sh(posix(root / "install.sh"), "engine-info", cwd=root, env=environment)
    assert warm.returncode == 0, warm.stderr
    assert warm.stdout == result.stdout
    assert _builds(environment) == 1
    assert (
        _run_sh(posix(root / "install.sh"), "engine-path", cwd=root, env=environment).stdout
        == f"{sh_posix(built[0])}\n"
    )
    assert _builds(environment) == 1
    assert not Path(environment["CAPTURE_PATH"]).exists()

    grammar = _run_sh(posix(root / "install.sh"), "--help", cwd=root, env=environment)
    assert grammar.returncode == 0, grammar.stderr
    assert (
        "engine-info (NUL tag/value pairs: engine, key, platform, go, repeated relative input)"
        in grammar.stdout
    )
    assert _builds(environment) == 1


@pytest.mark.heavy
@requires_sh
def test_engine_info_identity_follows_inputs_and_toolchain_not_tests_or_location(
    tmp_path: Path,
) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    def query(checkout: Path) -> tuple[dict[str, str], list[str]]:
        result = _run_sh(
            posix(checkout / "install.sh"), "engine-info", cwd=checkout, env=environment
        )
        assert result.returncode == 0, result.stderr
        head: dict[str, str] = {}
        inputs: list[str] = []
        for tag, value in _engine_info_records(result.stdout):
            if tag == "input":
                inputs.append(value)
            else:
                head[tag] = value
        return head, inputs

    cold, cold_inputs = query(root)

    (root / "provision/internal/part/part_test.go").write_text(
        "package part // changed\n", encoding="utf-8"
    )
    (root / "provision/internal/part/testdata/case.txt").write_text("changed\n", encoding="utf-8")
    excluded, excluded_inputs = query(root)
    assert excluded == cold
    assert excluded_inputs == cold_inputs
    assert _builds(environment) == 1, "tests and their data change no reported identity"

    (root / "provision/internal/part/part.go").write_text(
        "package part // changed\n", encoding="utf-8"
    )
    changed, changed_inputs = query(root)
    assert changed["key"] != cold["key"]
    assert changed["engine"] != cold["engine"]
    assert Path(changed["engine"]).parent.name == changed["key"]
    assert changed_inputs == cold_inputs
    assert _builds(environment) == 2

    relocated_root = tmp_path / "relocated with spaces"
    shutil.copytree(root, relocated_root)
    relocated, relocated_inputs = query(relocated_root)
    assert relocated == changed
    assert relocated_inputs == changed_inputs
    assert _builds(environment) == 2

    other_sha256 = _write_go_archive(
        tmp_path / "other.tar.gz", toolchain=FAKE_GO + "# a second toolchain\n"
    )
    catalog = root / "provision" / "catalog.json"
    data = json.loads(catalog.read_text(encoding="utf-8"))
    data["artifacts"][0]["sha256"] = other_sha256
    catalog.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8", newline="\n")
    _seed_go(environment, tmp_path / "other.tar.gz", other_sha256)
    retooled, retooled_inputs = query(root)
    assert retooled["go"] == other_sha256
    assert retooled["key"] != changed["key"]
    assert retooled["platform"] == changed["platform"]
    assert Path(retooled["engine"]).parent.name == retooled["key"]
    assert retooled_inputs == changed_inputs
    assert _builds(environment) == 3


@pytest.mark.heavy
@requires_sh
def test_engine_info_rejects_extra_arguments_before_bootstrap_side_effects(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)

    result = _run_sh(posix(root / "install.sh"), "engine-info", "extra", cwd=root, env=environment)

    assert result.returncode == 1
    assert "engine-info does not take additional arguments" in result.stderr
    assert result.stdout == ""
    assert _builds(environment) == 0
    assert not Path(environment["CAPTURE_PATH"]).exists()
    assert not (Path(environment["XDG_CACHE_HOME"]) / "keroack").exists()


@pytest.mark.heavy
@requires_sh
@pytest.mark.parametrize("failure", ["missing", "enumeration"])
def test_engine_info_fails_with_nothing_on_stdout_when_the_checkout_lacks_engine_inputs(
    tmp_path: Path, failure: str
) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    if failure == "missing":
        (root / "go.sum").unlink()
    environment = _bootstrap_environment(tmp_path)
    if failure == "enumeration":
        make_executable(tmp_path / "forbidden-bin/find", "#!/bin/sh\nexit 1\n")
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    result = _run_sh(posix(root / "install.sh"), "engine-info", cwd=root, env=environment)

    assert result.returncode == 1
    assert (
        "lacks the engine's go.sum" if failure == "missing" else "could not read engine inputs"
    ) in result.stderr
    assert result.stdout == ""
    assert _builds(environment) == 0
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
@windows_simulation
def test_windows_engine_info_separates_identity_by_native_platform(tmp_path: Path) -> None:
    shared = tmp_path / "shared engines"
    identities: dict[str, dict[str, str]] = {}
    for machine, platform in (("34404", "windows-x64"), ("43620", "windows-arm64")):
        base = tmp_path / f"windows {machine}"
        root, environment, digest = _windows_bootstrap(base, machine=machine)
        environment["KEROACK_ENGINE_CACHE"] = f"W:{shared}"

        result = _run_sh(str(root / "install.sh"), "engine-info", cwd=root, env=environment)

        assert result.returncode == 0, result.stderr
        records = _engine_info_records(result.stdout)
        assert [tag for tag, _ in records[:4]] == ["engine", "key", "platform", "go"]
        assert all(tag == "input" for tag, _ in records[4:])
        head = dict(records[:4])
        assert head["platform"] == platform
        assert head["go"] == digest
        engine = Path(head["engine"])
        assert engine.is_file()
        assert engine.parent.name == head["key"]
        assert [value for _, value in records[4:]] == [
            "go.mod",
            "go.sum",
            "provision/cmd/keroack-provision/main.go",
            "provision/internal/part/part.go",
        ]

        warm = _run_sh(str(root / "install.sh"), "engine-info", cwd=root, env=environment)
        assert warm.returncode == 0, warm.stderr
        assert warm.stdout == result.stdout
        assert _builds(environment) == 1
        identities[platform] = head

    assert identities["windows-x64"]["go"] == identities["windows-arm64"]["go"]
    assert identities["windows-x64"]["key"] != identities["windows-arm64"]["key"]
    assert {head["key"] for head in identities.values()} == {
        engine.parent.name for engine in shared.glob("*/keroack-provision.exe")
    }


@pytest.mark.heavy
@requires_sh
def test_engines_live_where_keroack_engine_cache_names_whatever_the_home(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    environment["KEROACK_ENGINE_CACHE"] = os.fspath(tmp_path / "engines")
    assert (
        _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment).returncode
        == 0
    )
    other_home = tmp_path / "other home"
    other_home.mkdir()
    environment.update(HOME=os.fspath(other_home), XDG_CACHE_HOME=os.fspath(other_home / "cache"))

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert _builds(environment) == 1
    assert len(list((tmp_path / "engines").glob("*/keroack-provision"))) == 1
    assert not (other_home / "cache").exists()


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("platform", ["linux", "macos", "windows"])
def test_a_build_retires_a_superseded_go_and_where_no_tmpfiles_runs_other_engines(
    tmp_path: Path, platform: str
) -> None:
    if platform == "windows":
        root, environment, _ = _windows_bootstrap(tmp_path)
    elif platform == "macos":
        root, environment = _macos_bootstrap(tmp_path)
    else:
        sha256 = _write_go_archive(tmp_path / "go.tar.gz")
        root = tmp_path / "checkout"
        _write_infra_checkout(root, sha256)
        environment = _bootstrap_environment(tmp_path)
        _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    engines = tmp_path / "engines"
    environment["KEROACK_ENGINE_CACHE"] = ("W:" if platform == "windows" else "") + str(engines)
    # Another checkout's engine, built long ago and still run: Linux's systemd-tmpfiles ages it by
    # access time, while macOS and Windows have only this sweep. An extracted Go works only whole,
    # so a superseded one goes whole everywhere.
    other_engine = engines / ("e" * 64) / "keroack-provision"
    superseded_go = engines / ("go-" + "f" * 64) / "go/bin/go"
    month_ago = time.time() - 30 * 24 * 3600
    for path in (other_engine, superseded_go):
        path.parent.mkdir(parents=True)
        path.write_bytes(b"")
        for entry in (path, *path.relative_to(engines).parents):
            os.utime(engines / entry, (month_ago, month_ago))

    result = _run_sh(str(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert _builds(environment) == 1
    assert other_engine.is_file() == (platform == "linux")
    assert not superseded_go.parents[2].exists()


PLACEMENT = ".local/state/keroack/infra/cache-placement.env"


def _place(path: Path, **folders: str) -> None:
    """The cache placement config apply writes at path: each folder under its variable."""
    path.parent.mkdir(parents=True, exist_ok=True)
    lines = [f"{name}={folder}\n" for name, folder in folders.items()]
    path.write_bytes(("# Written by keroack-provision config apply\n" + "".join(lines)).encode())


def _placement_checkout(tmp_path: Path) -> tuple[Path, dict[str, str]]:
    """A checkout run as an agent's shell or a Git hook runs it, without XDG_CACHE_HOME, its
    Go archive in the download cache."""
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    environment.pop("XDG_CACHE_HOME")
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    return root, environment


@pytest.mark.heavy
@requires_sh
@linux_layers
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize("families", ["beneath the root", "placed apart", "named verbatim"])
def test_the_cache_placement_holds_the_engine_its_go_and_their_caches(
    tmp_path: Path, families: str
) -> None:
    root, environment, staging, _ = _downloading(tmp_path)
    for name in ("XDG_CACHE_HOME", "KEROACK_DOWNLOAD_CACHE"):
        environment.pop(name)
    # A line holds its folder verbatim to its end, = and quotes included.
    placed = tmp_path / ("root #\"' \\" if families == "named verbatim" else "placed root")
    go_caches = {"placed apart": tmp_path / "apart", "named verbatim": tmp_path / "go =x"}.get(
        families, placed
    )
    engines = (tmp_path / "apart" if families == "placed apart" else placed) / "engine"
    home = Path(environment["HOME"])
    _place(
        home / PLACEMENT,
        KEROACK_CACHE_ROOT=str(placed),
        KEROACK_CACHE_DOWNLOADS_PATH=f"{placed}/infra",
        KEROACK_CACHE_GO_MOD_PATH=f"{go_caches}/go-mod",
        KEROACK_CACHE_GO_BUILD_PATH=f"{go_caches}/go-build",
        KEROACK_ENGINE_CACHE=str(engines),
    )
    environment["DOWNLOAD_CACHE_CAPTURE"] = os.fspath(tmp_path / "engine download cache")

    for _ in range(2):
        result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)
        assert result.returncode == 0, result.stderr

    assert not (home / ".cache").exists(), sorted((home / ".cache").rglob("*"))
    assert _builds(environment) == 1
    assert len(list(engines.glob("*/keroack-provision"))) == 1
    assert len(list(engines.glob("go-*/go/bin/go"))) == 1
    assert len(list((placed / "infra").glob(f"go-{_platform_for_sh()}-*"))) == 1
    log = Path(environment["GO_LOG"]).read_text(encoding="utf-8").splitlines()
    assert f"GOCACHE={go_caches}/go-build" in log
    assert f"GOMODCACHE={go_caches}/go-mod" in log
    # The engine reads the same placement for its own downloads: nothing overrides it.
    assert (tmp_path / "engine download cache").read_text(encoding="utf-8") == "unset\n"
    assert list(staging.iterdir()) == []


@pytest.mark.heavy
@requires_sh
@linux_layers
@pytest.mark.parametrize(
    ("placed_root", "chosen", "go_build"),
    [
        pytest.param("{tmp}/exported", "exported", "{tmp}/apart go", id="the placement's own root"),
        pytest.param("{tmp}/placed", "exported", "{tmp}/exported/go-build", id="another root"),
    ],
)
def test_an_exported_root_sets_aside_a_placement_for_another_root(
    tmp_path: Path, placed_root: str, chosen: str, go_build: str
) -> None:
    root, environment = _placement_checkout(tmp_path)
    placed = placed_root.format(tmp=tmp_path)
    _place(
        tmp_path / "home" / PLACEMENT,
        KEROACK_CACHE_ROOT=placed,
        KEROACK_CACHE_GO_BUILD_PATH=f"{tmp_path}/apart go",
        KEROACK_ENGINE_CACHE=f"{placed}/engine",
    )
    environment["KEROACK_CACHE_ROOT"] = f"{tmp_path}/exported"

    result = _run_sh(posix(root / "install.sh"), "engine-path", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert Path(result.stdout.strip()).parents[2] == tmp_path / chosen
    log = Path(environment["GO_LOG"]).read_text(encoding="utf-8").splitlines()
    assert f"GOCACHE={go_build.format(tmp=tmp_path)}" in log


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("platform", ["macos", "windows"])
def test_each_platform_reads_its_own_cache_placement(tmp_path: Path, platform: str) -> None:
    placed = tmp_path / "placed"
    if platform == "macos":
        root, environment = _macos_bootstrap(tmp_path)
        directory = Path(environment["HOME"]) / "Library/Application Support/xyz.keroack.infra"
        spelling = str(placed)
    else:
        root, environment, _ = _windows_bootstrap(tmp_path)
        directory = tmp_path / "Known Földers/Local/Keroack/State"
        spelling = "W:" + str(placed).replace("/", "\\")
    _place(directory / "cache-placement.env", KEROACK_CACHE_ROOT=spelling)

    result = _run_sh(str(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert len(list((placed / "engine").glob("*/keroack-provision*"))) == 1


@pytest.mark.heavy
@requires_sh
@linux_layers
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize(
    ("placement", "variables", "downloads", "engine_sees"),
    [
        pytest.param(False, {}, "{tmp}/home/cache/keroack/infra", None, id="neither"),
        pytest.param(
            False,
            {"KEROACK_CACHE_ROOT": "{tmp}/root"},
            "{tmp}/root/infra",
            None,
            id="KEROACK_CACHE_ROOT",
        ),
        pytest.param(
            False,
            {"KEROACK_DOWNLOAD_CACHE": "{tmp}/named"},
            "{tmp}/named",
            None,
            id="KEROACK_DOWNLOAD_CACHE",
        ),
        pytest.param(True, {}, "{tmp}/placed", "unset", id="a placement"),
        pytest.param(
            True,
            {"KEROACK_DOWNLOAD_CACHE": "{tmp}/named"},
            "{tmp}/placed",
            "{tmp}/named",
            id="a placement and KEROACK_DOWNLOAD_CACHE",
        ),
    ],
)
def test_the_downloads_are_the_placements_else_the_variables_else_the_roots_infra(
    tmp_path: Path,
    placement: bool,
    variables: dict[str, str],
    downloads: str,
    engine_sees: str | None,
) -> None:
    root, environment, _, _ = _downloading(tmp_path)
    environment.pop("KEROACK_DOWNLOAD_CACHE")
    if placement:
        _place(tmp_path / "home" / PLACEMENT, KEROACK_CACHE_DOWNLOADS_PATH=f"{tmp_path}/placed")
    environment.update({name: value.format(tmp=tmp_path) for name, value in variables.items()})
    environment["DOWNLOAD_CACHE_CAPTURE"] = os.fspath(tmp_path / "engine download cache")

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    expected = downloads.format(tmp=tmp_path)
    assert len(list(Path(expected).glob(f"go-{_platform_for_sh()}-*"))) == 1
    # Without a placement the engine is told the folder; with one it reads the placement itself,
    # and a caller's own KEROACK_DOWNLOAD_CACHE reaches it as given.
    seen = expected if engine_sees is None else engine_sees.format(tmp=tmp_path)
    assert (tmp_path / "engine download cache").read_text(encoding="utf-8") == f"{seen}\n"


@pytest.mark.heavy
@requires_sh
@windows_simulation
@pytest.mark.parametrize("platform", ["macos", "windows"])
def test_on_macos_and_windows_the_downloads_are_the_roots_infra(
    tmp_path: Path, platform: str
) -> None:
    configured = tmp_path / "configured"
    downloads = configured / "infra"
    if platform == "macos":
        root, environment = _macos_bootstrap(tmp_path)
        spelling = str(configured)
        engine_spelling = str(downloads)
        # Its downloads are forbidden: the Go archive waits where the root's infra keeps them.
        downloads.mkdir(parents=True)
        for archive in Path(environment.pop("KEROACK_DOWNLOAD_CACHE")).glob("go-*"):
            archive.rename(downloads / archive.name)
    else:
        root, environment, _ = _windows_bootstrap(tmp_path)
        environment.pop("KEROACK_DOWNLOAD_CACHE")
        spelling = "W:" + str(configured).replace("/", "\\")
        engine_spelling = f"W:{downloads}"
    environment["KEROACK_CACHE_ROOT"] = spelling
    environment["DOWNLOAD_CACHE_CAPTURE"] = os.fspath(tmp_path / "engine download cache")

    result = _run_sh(str(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert len(list(downloads.glob("go-*"))) == 1
    assert (tmp_path / "engine download cache").read_text(encoding="utf-8") == (
        f"{engine_spelling}\n"
    )


@pytest.mark.heavy
@requires_sh
def test_a_copy_of_the_inputs_elsewhere_runs_the_same_build(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    first = tmp_path / "first"
    _write_infra_checkout(first, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    assert (
        _run_sh(posix(first / "install.sh"), "plan", "all", cwd=first, env=environment).returncode
        == 0
    )
    second = tmp_path / "second"
    shutil.copytree(first, second)

    result = _run_sh(posix(second / "install.sh"), "plan", "all", cwd=second, env=environment)

    assert result.returncode == 0, result.stderr
    assert _builds(environment) == 1
    assert _captured(environment)[:2] == [b"--infra", os.fsencode(sh_posix(second))]


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_go_is_downloaded_verified_and_kept_where_the_engine_keeps_archives(tmp_path: Path) -> None:
    fixture = tmp_path / "fixture"
    sha256 = _write_go_archive(fixture / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    downloader = tmp_path / "downloader-bin"
    _write_fixture_curl(downloader, fixture, tmp_path / "curl.log")
    environment["PATH"] = os.pathsep.join((os.fspath(downloader), environment["PATH"]))
    environment["CURL_LOG"] = os.fspath(tmp_path / "curl.log")
    environment["CURL_FIXTURE"] = os.fspath(fixture)

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert (tmp_path / "curl.log").read_text(
        encoding="ascii"
    ) == "https://go.example.test/go.tar.gz\n"
    cached = Path(environment["KEROACK_DOWNLOAD_CACHE"]) / f"go-{_platform_for_sh()}-{sha256}"
    assert cached.read_bytes() == (fixture / "go.tar.gz").read_bytes()
    assert _builds(environment) == 1


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize("fresh", ["correct", "wrong-digest", "download-failure"])
def test_a_corrupt_cached_go_archive_is_replaced_once(tmp_path: Path, fresh: str) -> None:
    fixture = tmp_path / "fixture"
    archive = fixture / "go.tar.gz"
    sha256 = _write_go_archive(archive)
    expected = archive.read_bytes()
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256, size=len(expected))
    environment = _bootstrap_environment(tmp_path)
    cached = _seed_go(environment, archive, sha256)
    cached.write_bytes(b"corrupt cached archive")
    if fresh == "wrong-digest":
        archive.write_bytes(b"wrong fresh archive")
    downloader = tmp_path / "downloader-bin"
    log = tmp_path / "curl.log"
    _write_fixture_curl(downloader, fixture, log)
    environment.update(
        PATH=os.pathsep.join((os.fspath(downloader), environment["PATH"])),
        CURL_LOG=os.fspath(log),
        CURL_FIXTURE=os.fspath(fixture),
        CURL_STATUS="22" if fresh == "download-failure" else "0",
    )

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert (
        f"cached Go archive failed SHA-256 verification: {cached}; downloading once"
        in result.stderr
    )
    assert log.read_text().splitlines() == ["https://go.example.test/go.tar.gz"]
    if fresh == "correct":
        assert result.returncode == 0, result.stderr
        assert cached.read_bytes() == expected
        assert _builds(environment) == 1
        assert _captured(environment) == [
            b"--infra",
            os.fsencode(sh_posix(root)),
            b"plan",
            b"all",
            b"",
        ]
    else:
        assert result.returncode != 0
        diagnostic = {
            "wrong-digest": "downloaded Go archive failed SHA-256 verification:",
            "download-failure": "could not download:",
        }[fresh]
        assert diagnostic + " https://go.example.test/go.tar.gz" in result.stderr
        assert cached.read_bytes() == b"corrupt cached archive"
        assert _builds(environment) == 0
        assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps checksum tools ahead of PATH stubs")
@pytest.mark.parametrize("trailing", [b"", b"bytes outside the catalog bound"])
def test_go_extraction_uses_the_private_verified_archive(tmp_path: Path, trailing: bytes) -> None:
    archive = tmp_path / "go.tar.gz"
    sha256 = _write_go_archive(archive)
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256, size=archive.stat().st_size)
    environment = _bootstrap_environment(tmp_path)
    cached = _seed_go(environment, archive, sha256)
    with cached.open("ab") as stream:
        stream.write(trailing)
    replacement = tmp_path / "replacement.tar.gz"
    _write_go_archive(
        replacement, toolchain=FAKE_GO.replace("printf 'go %s", "printf 'replacement %s")
    )
    replacement_bytes = replacement.read_bytes()
    barrier = tmp_path / "verification-barrier"
    checksum = tmp_path / "checksums/sha256sum"
    checksum.parent.mkdir()
    make_executable(
        checksum,
        f"#!{sys.executable}\n"
        + """import hashlib, json, sys
from pathlib import Path
control = json.loads(Path(__file__).with_suffix('.json').read_text())
payload = sys.stdin.buffer.read()
digest = hashlib.sha256(payload).hexdigest()
if digest == control['digest'] and not Path(control['barrier']).exists():
    Path(control['replacement']).replace(control['cache'])
    Path(control['barrier']).write_text(str(len(payload)))
print(digest + '  -')
""",
    )
    checksum.with_suffix(".json").write_text(
        json.dumps(
            {
                "digest": sha256,
                "cache": str(cached),
                "replacement": str(replacement),
                "barrier": str(barrier),
            }
        )
    )
    environment["PATH"] = os.pathsep.join((str(checksum.parent), environment["PATH"]))

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert barrier.exists(), "the cache replacement must happen after hashing the selected archive"
    assert int(barrier.read_text()) == archive.stat().st_size
    assert cached.read_bytes() == replacement_bytes
    builds = _builds(environment)
    assert builds == 1, "extraction consumed the replacement shared pathname"
    assert _captured(environment)[-3:] == [b"plan", b"all", b""]


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_go_cache_publication_never_follows_a_staging_symlink(tmp_path: Path) -> None:
    archive = tmp_path / "fixture/go.tar.gz"
    sha256 = _write_go_archive(archive)
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    downloads = Path(environment["KEROACK_DOWNLOAD_CACHE"])
    downloads.mkdir()
    victim = tmp_path / "unrelated"
    victim.write_bytes(b"must survive")
    downloader = tmp_path / "downloader-bin"
    log = tmp_path / "curl.log"
    _write_fixture_curl(downloader, archive.parent, log)
    curl = downloader / "curl"
    stage = downloads / f"go-{_platform_for_sh()}-{sha256}.keroack-"
    curl.write_text(
        curl.read_text().replace("set -eu\n", f'set -eu\nln -s "{victim}" "{stage}$PPID"\n', 1)
    )
    environment.update(
        PATH=os.pathsep.join((str(downloader), environment["PATH"])),
        CURL_LOG=str(log),
        CURL_FIXTURE=str(archive.parent),
    )

    _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert list(downloads.glob("*.keroack-*")) or list(downloads.glob("go-*")), (
        "the staging collision must occur"
    )
    assert victim.read_bytes() == b"must survive"


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize("staging", ["fifo", "fifo link", "regular link", "dangling link"])
def test_go_cache_publication_replaces_a_staging_object_by_rename(
    tmp_path: Path, staging: str
) -> None:
    archive = tmp_path / "fixture/go.tar.gz"
    sha256 = _write_go_archive(archive)
    expected = archive.read_bytes()
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    downloads = Path(environment["KEROACK_DOWNLOAD_CACHE"])
    downloads.mkdir()
    victim = tmp_path / "unrelated"
    victim.write_bytes(b"must survive")
    fifo, dangling = tmp_path / "unrelated-fifo", tmp_path / "absent-victim"
    if staging == "fifo link":
        os.mkfifo(fifo)
    downloader, log = tmp_path / "downloader-bin", tmp_path / "curl.log"
    _write_fixture_curl(downloader, archive.parent, log)
    marker = tmp_path / "staging-collision"
    cached = downloads / f"go-{_platform_for_sh()}-{sha256}"
    commands = {
        "fifo": 'mkfifo "$cache_staging"',
        "fifo link": f'ln -s {shlex.quote(str(fifo))} "$cache_staging"',
        "regular link": f'ln -s {shlex.quote(str(victim))} "$cache_staging"',
        "dangling link": f'ln -s {shlex.quote(str(dangling))} "$cache_staging"',
    }
    collision = (
        f"cache_staging={shlex.quote(str(cached) + '.keroack-')}$PPID\n"
        + commands[staging]
        + "\n"
        + f'printf "%s\\n" "$cache_staging" > {shlex.quote(str(marker))}\n'
    )
    curl = downloader / "curl"
    curl.write_text(curl.read_text().replace("set -eu\n", "set -eu\n" + collision, 1))
    environment.update(
        PATH=os.pathsep.join((str(downloader), environment["PATH"])),
        CURL_LOG=str(log),
        CURL_FIXTURE=str(archive.parent),
    )
    try:
        result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)
    except subprocess.TimeoutExpired:
        pytest.fail(f"Go archive publication blocked on the {staging} staging object")
    assert marker.is_file(), "the downloader must construct the staging collision"
    assert result.returncode == 0, result.stderr
    assert victim.read_bytes() == b"must survive"
    assert not dangling.exists()
    if staging == "fifo link":
        assert fifo.is_fifo()
    assert cached.read_bytes() == expected
    assert _builds(environment) == 1
    stage = Path(marker.read_text().strip())
    assert not stage.exists()
    assert not stage.is_symlink()


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_a_go_download_that_fails_its_digest_builds_nothing(tmp_path: Path) -> None:
    fixture = tmp_path / "fixture"
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    fixture.mkdir()
    (fixture / "go.tar.gz").write_bytes(b"tampered archive")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    downloader = tmp_path / "downloader-bin"
    _write_fixture_curl(downloader, fixture, tmp_path / "curl.log")
    environment["PATH"] = os.pathsep.join((os.fspath(downloader), environment["PATH"]))
    environment["CURL_LOG"] = os.fspath(tmp_path / "curl.log")
    environment["CURL_FIXTURE"] = os.fspath(fixture)

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "failed SHA-256 verification" in result.stderr
    assert not any(Path(environment["KEROACK_DOWNLOAD_CACHE"]).glob("go-*"))
    assert _builds(environment) == 0
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_a_catalog_without_the_hosts_go_is_refused(tmp_path: Path) -> None:
    root = tmp_path / "checkout"
    _write_infra_checkout(root, "0" * 64, artifact_platform="plan9-x64")
    environment = _bootstrap_environment(tmp_path)

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert f"go-{_platform_for_sh()}" in result.stderr
    assert not Path(environment["CAPTURE_PATH"]).exists()


@requires_powershell
@pytest.mark.parametrize("source", [INSTALL_SH])
def test_bash_native_architecture_probe_runs_on_windows_powershell(
    source: Path, tmp_path: Path
) -> None:
    probes = re.findall(
        r"powershell\.exe -NoProfile -NonInteractive -Command '([^']+)'",
        source.read_text(encoding="utf-8"),
    )
    probes = [probe for probe in probes if "IsWow64Process2" in probe]
    assert len(probes) == 1
    result = subprocess.run(
        ("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", probes[0]),
        cwd=tmp_path,
        env=_isolate_env(tmp_path),
        capture_output=True,
        check=False,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=30,
    )
    assert result.returncode == 0, result.stderr + result.stdout
    lines = result.stdout.splitlines()
    assert len(lines) == 2
    assert lines[0] in {"34404", "43620"}
    assert Path(lines[1]).is_absolute()
    assert "\ufffd" not in lines[1]


@pytest.mark.heavy
@pytest.mark.parametrize("powershell", POWERSHELL_HOSTS)
def test_native_facts_probe_emits_utf8_known_folder_with_emulated_native_arm64(
    powershell: str, tmp_path: Path
) -> None:
    probe = next(
        probe
        for probe in re.findall(
            r"powershell\.exe -NoProfile -NonInteractive -Command '([^']+)'",
            INSTALL_SH.read_text(encoding="ascii"),
        )
        if "IsWow64Process2" in probe
    )
    # Exercise the actual PowerShell serialization with only OS facts substituted.
    probe = re.sub(
        r"Add-Type -MemberDefinition [^\n]+",
        """Add-Type -TypeDefinition @"
namespace KeroackInstall {
  public static class NativeArchitecture {
    public static bool IsWow64Process2(System.IntPtr process, out ushort current,
                                      out ushort native) {
      current = 34404; native = 43620; return true;
    }
  }
}
"@""",
        probe,
    ).replace('[Environment]::GetFolderPath("LocalApplicationData")', "$env:KNOWN_LOCAL")
    environment = _isolate_env(tmp_path, {"KNOWN_LOCAL": "C:\\Users\\雪 Földers\\Local"})
    result = subprocess.run(
        (
            powershell,
            "-NoProfile",
            "-NonInteractive",
            "-Command",
            probe + "\n[Console]::Error.Write([Console]::OutputEncoding.CodePage)",
        ),
        env=environment,
        cwd=tmp_path,
        capture_output=True,
        check=False,
        timeout=30,
    )

    assert result.returncode == 0, result.stderr
    assert result.stdout.decode("utf-8").splitlines() == ["43620", environment["KNOWN_LOCAL"]]
    assert result.stderr == b"65001"


@pytest.mark.heavy
@requires_sh
def test_file_backed_trampoline_refuses_a_checkout_without_a_catalog_without_network(
    tmp_path: Path,
) -> None:
    root = tmp_path / "empty checkout"
    launcher = root / "install.sh"
    root.mkdir()
    shutil.copy2(INSTALL_SH, launcher)
    environment = _bootstrap_environment(tmp_path)

    result = _run_sh(
        posix(launcher), "install", "--capability", "python", cwd=root, env=environment
    )

    assert result.returncode == 1
    assert "provision catalog" in result.stderr
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_piped_trampoline_needs_a_checkout(tmp_path: Path) -> None:
    environment = _bootstrap_environment(tmp_path)

    result = _run_sh("plan", "all", cwd=tmp_path, env=environment, stdin=INSTALL_SH.read_bytes())

    assert result.returncode == 1
    assert "pass --checkout PATH" in result.stderr
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_piped_trampoline_without_arguments_requires_an_explicit_selection(tmp_path: Path) -> None:
    forbidden = tmp_path / "forbidden-bin"
    _write_forbidden_curl(forbidden)
    home = tmp_path / "home"
    home.mkdir()
    environment = _isolate_env(home)
    environment["PATH"] = os.pathsep.join((os.fspath(forbidden), environment.get("PATH", "")))

    result = _run_sh(cwd=tmp_path, env=environment, stdin=INSTALL_SH.read_bytes())

    assert result.returncode == 1
    assert "requires an explicit package, capability, or all selection" in result.stderr
    assert not Path(environment["CAPTURE_PATH"]).exists()


def _downloading(
    tmp_path: Path,
    downloader: str = "curl",
    size: int | None = None,
    sizes: Path | None = None,
    **extra: str,
) -> tuple[Path, dict[str, str], Path, Path]:
    """A checkout whose Go is fetched by a fixture downloader; its staging and download logs."""
    fixture = tmp_path / "fixture"
    sha256 = _write_go_archive(fixture / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256, size=size)
    environment = _bootstrap_environment(tmp_path)
    bin_dir = tmp_path / "bin"
    log = tmp_path / "download-urls"
    _write_fixture_downloader(bin_dir, fixture, log, downloader)
    if sizes is not None:
        _write_recording_wc(bin_dir, sizes)
        extra["WC_LOG"] = sh_posix(sizes)
    staging = tmp_path / "staging"
    staging.mkdir()
    if downloader == "wget":
        environment["PATH"] = _isolated_posix_tool_path(bin_dir)
    else:
        environment["PATH"] = f"{sh_posix(bin_dir)}:/usr/bin:/bin"
    environment["TMPDIR"] = sh_posix(staging)
    environment["CURL_LOG"] = sh_posix(log)
    environment["CURL_FIXTURE"] = sh_posix(fixture)
    environment["CURL_PID_MARKER"] = sh_posix(tmp_path / "downloader-pid")
    environment["CURL_STARTED_MARKER"] = sh_posix(tmp_path / "downloader-started")
    environment["CURL_TERM_MARKER"] = sh_posix(tmp_path / "downloader-terminated")
    environment.update(extra)
    return root, environment, staging, bin_dir


def _nothing_kept(environment: dict[str, str], staging: Path) -> None:
    assert list(staging.iterdir()) == []
    assert not Path(environment["KEROACK_DOWNLOAD_CACHE"]).exists()
    assert not (Path(environment["XDG_CACHE_HOME"]) / "keroack").exists()
    assert _builds(environment) == 0


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize("downloader", ["curl", "wget"])
def test_the_go_download_is_bounded_by_its_catalog_size_for_each_downloader(
    tmp_path: Path, downloader: str
) -> None:
    root, environment, staging, _ = _downloading(
        tmp_path, downloader, size=1024, sizes=tmp_path / "sizes", CURL_STREAM_FOREVER="1"
    )

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "download size is outside the allowed bound" in result.stderr
    assert (tmp_path / "download-urls").read_text(encoding="ascii").splitlines() == [
        "https://go.example.test/go.tar.gz"
    ]
    assert int((tmp_path / "sizes").read_text(encoding="ascii").splitlines()[0]) == 1025
    assert (tmp_path / "downloader-terminated").is_file()
    _nothing_kept(environment, staging)


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_a_failed_consumer_terminates_the_download_and_cleans_staging(tmp_path: Path) -> None:
    root, environment, staging, bin_dir = _downloading(tmp_path, CURL_STREAM_FOREVER="1")
    _write_failing_head(bin_dir)

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "download could not be bounded" in result.stderr
    assert (tmp_path / "downloader-terminated").is_file()
    _nothing_kept(environment, staging)


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_an_empty_go_download_is_rejected_and_cleans_staging(tmp_path: Path) -> None:
    root, environment, staging, _ = _downloading(tmp_path, CURL_EMPTY="1")

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "download size is outside the allowed bound" in result.stderr
    _nothing_kept(environment, staging)


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="POSIX process signaling contract")
def test_term_to_trampoline_pid_reaps_transfer_and_cleans_staging(tmp_path: Path) -> None:
    assert SH is not None
    root, environment, staging, _ = _downloading(tmp_path, CURL_WAIT_FOREVER="1")
    started = tmp_path / "downloader-started"
    stderr_path = tmp_path / "trampoline-stderr"
    downloader_pid: int | None = None
    with stderr_path.open("wb") as stderr:
        process = subprocess.Popen(
            (SH, posix(root / "install.sh"), "plan", "all"),
            cwd=root,
            env=environment,
            stdout=subprocess.DEVNULL,
            stderr=stderr,
        )
        try:
            deadline = time.monotonic() + 5
            while not started.exists() and time.monotonic() < deadline:
                time.sleep(0.01)
            assert started.is_file(), stderr_path.read_text(encoding="utf-8", errors="replace")
            downloader_pid = int((tmp_path / "downloader-pid").read_text(encoding="ascii").strip())
            process.terminate()
            assert process.wait(timeout=5) == 143
            with pytest.raises(ProcessLookupError):
                os.kill(downloader_pid, 0)
        finally:
            if process.poll() is None:
                process.kill()
                process.wait(timeout=5)
            if downloader_pid is not None:
                try:
                    os.kill(downloader_pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

    assert (tmp_path / "downloader-terminated").is_file()
    _nothing_kept(environment, staging)


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
def test_a_downloader_failure_after_a_body_fails_the_download(tmp_path: Path) -> None:
    root, environment, staging, _ = _downloading(tmp_path, CURL_STATUS="73")

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "could not download" in result.stderr
    _nothing_kept(environment, staging)


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Git Bash keeps mingw curl ahead of PATH stubs")
@pytest.mark.parametrize("cache_kind", ["relative", "symlink"])
def test_an_unsafe_download_cache_is_refused_before_download_or_mutation(
    tmp_path: Path, cache_kind: str
) -> None:
    root, environment, staging, _ = _downloading(tmp_path)
    if cache_kind == "relative":
        environment["KEROACK_DOWNLOAD_CACHE"] = "relative-cache"
        forbidden_root = root / "relative-cache"
    else:
        physical = tmp_path / "physical cache"
        physical.mkdir()
        linked = tmp_path / "linked cache"
        try:
            linked.symlink_to(physical, target_is_directory=True)
        except OSError:
            pytest.skip("symlinks are unavailable")
        environment["KEROACK_DOWNLOAD_CACHE"] = (linked / "downloads").as_posix()
        forbidden_root = physical / "downloads"

    result = _run_sh(posix(root / "install.sh"), "plan", "all", cwd=root, env=environment)

    assert result.returncode == 1
    assert "absolute" in result.stderr or "symbolic link" in result.stderr
    assert (tmp_path / "download-urls").read_text(encoding="ascii") == ""
    assert not forbidden_root.exists()
    assert list(staging.iterdir()) == []


@pytest.mark.heavy
@requires_sh
def test_internal_runner_contract_stays_private(tmp_path: Path) -> None:
    root = tmp_path / "checkout"
    root.mkdir()
    shutil.copy2(INSTALL_SH, root / "install.sh")
    environment = _bootstrap_environment(tmp_path)

    result = _run_sh(posix(root / "install.sh"), "runner-contract", cwd=root, env=environment)

    assert result.returncode == 1
    assert (
        "public package action must be install, verify, plan, env, config, cache, lock, confine, "
        "hook, project, act, or catalog" in result.stderr
    )
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_help_without_an_engine_prints_grammar_only(tmp_path: Path) -> None:
    root = tmp_path / "checkout"
    launcher = root / "install.sh"
    root.mkdir()
    shutil.copy2(INSTALL_SH, launcher)
    forbidden = tmp_path / "forbidden-bin"
    _write_forbidden_curl(forbidden)
    home = tmp_path / "home"
    home.mkdir()
    environment = _isolate_env(home)
    environment["PATH"] = os.pathsep.join((os.fspath(forbidden), environment.get("PATH", "")))

    result = _run_sh(posix(launcher), "--help", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert result.stdout.startswith("Package provisioning trampoline\n")
    assert "install|verify" in result.stdout
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
def test_help_in_a_buildable_checkout_prints_the_grammar_and_builds_nothing(tmp_path: Path) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "checkout"
    _write_infra_checkout(root, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    result = _run_sh(posix(root / "install.sh"), "--help", cwd=root, env=environment)

    assert result.returncode == 0, result.stderr
    assert result.stdout.startswith("Package provisioning trampoline\n")
    assert "install|verify" in result.stdout
    assert _builds(environment) == 0
    assert not Path(environment["CAPTURE_PATH"]).exists()


@pytest.mark.heavy
@requires_sh
@pytest.mark.skipif(os.name == "nt", reason="Windows follows trampoline $0 through the symlink")
def test_symlink_trampoline_is_refused(tmp_path: Path) -> None:
    root = tmp_path / "checkout"
    root.mkdir()
    physical = root / "install.sh"
    linked = root / "link-dir" / "install.sh"
    linked.parent.mkdir()
    shutil.copy2(INSTALL_SH, physical)
    try:
        linked.symlink_to(physical)
    except OSError:
        pytest.skip("symlinks are unavailable")
    home = tmp_path / "home"
    home.mkdir()
    environment = _isolate_env(home)

    # posix() resolves, which would run the physical script; only the parent may resolve,
    # so the invoked path keeps its symlinked final component.
    result = _run_sh(f"{posix(linked.parent)}/{linked.name}", "install", cwd=root, env=environment)

    assert result.returncode == 1
    assert "physical regular file" in result.stderr


@pytest.mark.heavy
@requires_sh
@pytest.mark.parametrize(
    "arguments",
    [("install", "all"), ("confine", "--network", "off", "--", "true")],
    ids=["install", "confine"],
)
def test_checkout_flag_uses_the_named_tree(tmp_path: Path, arguments: tuple[str, ...]) -> None:
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    checkout = tmp_path / "named checkout"
    _write_infra_checkout(checkout, sha256)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)

    result = _run_sh(
        "--checkout",
        posix(checkout),
        *arguments,
        cwd=tmp_path,
        env=environment,
        stdin=INSTALL_SH.read_bytes(),
    )

    assert result.returncode == 0, result.stderr
    assert _captured(environment) == [
        b"--infra",
        os.fsencode(sh_posix(checkout)),
        *(argument.encode() for argument in arguments),
        b"",
    ]


def test_install_script_is_posix_sh() -> None:
    script = INSTALL_SH.read_text(encoding="ascii")
    assert script.splitlines()[0] == "#!/bin/sh"
    assert "#!/bin/bash" not in script
    assert "bootstrap.lock" not in script
    # Channel neutrality: the trampoline may name no host.
    assert "github.com" not in script
