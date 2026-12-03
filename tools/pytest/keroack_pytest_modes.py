"""Keroack's pytest test modes, a plugin a repository loads in two lines: its pytest
configuration's `pythonpath` names this directory in the pinned Infra
(`third_party/keroack/infra/tools/pytest`), and its `tests/conftest.py` says
`pytest_plugins = ["keroack_pytest_modes"]`.

A test is light unless a mode marks it: contract, heavy, host, e2e, billable or quarantine (the
registry's modes table says what each is for). Membership follows the lanes' exclusions,
including cassette replay in contract. The configuration's addopts, `-m "not contract and not heavy
and not host and not e2e and not billable and not quarantine"`, makes a bare run light;
a command-line `-m` replaces it. A hook that gives a test its mode marks it before pytest's own `-m`
deselection, in a `tryfirst` `pytest_collection_modifyitems` or earlier: what is deselected cannot
be marked after. A lane told its part's modes, KEROACK_TEST_MODES (light among them, which the
plan sets where the project manifest declares `modes`), fails before any test runs where a
collected test, selected or deselected, belongs to a mode the part does not declare, naming
KEROACK_TEST_SCOPE (root by default). A billable test fails before its setup unless
KEROACK_BILLABLE_TESTS=1, the
user's grant, whatever selected it. In a granted run with a budget, KEROACK_BILLABLE_BUDGET_USD's US
dollars, each names the most one run of it may spend, `@pytest.mark.billable(usd=0.05)`, and
reserves it before its setup from the run's ledger, KEROACK_BILLABLE_LEDGER when the caller
names one (a night's, which each of its runs reserves from), else the run's own; one whose
reservation would pass the budget fails there instead. A billable test marked cassette replays,
in a run without the grant (the contract lane), the responses a billable run recorded with
vcrpy, the project's dev dependency, into cassettes/<module>/<test>.yaml beside its module,
and skips without them; a billable run replays a cassette under a week old, recorded from its
test's source as it stands, and records the others again. A recording keeps credentials out: headers
and query parameters named for them read <redacted>, and each value of a variable
`.secret.example` names, from the environment or `.secret`, reads <NAME>, as does what a replay
sends in its place; a replay answers with the run's own value, where it has one, in a response's
<NAME>. A lane runs its light tests with the network off.
In a read-only lane (KEROACK_READ_ONLY=1, which its plan sets), a test that writes a file,
runs a subprocess or opens a socket fails, naming which, even when it swallows the error;
KEROACK_READ_ONLY=report runs the tests as they are and names, at the end, each one a
read-only lane would refuse. KEROACK_REPORT names the file a run reports each test's outcome
in, and the tests that passed on a retry, which its lane's coordinator reads; the tests' own
runs do not inherit it. A run that loses an xdist worker before it finished, crashed, killed or
disconnected, in collection or in its tests, exits 3, pytest's internal error, whatever its
tests did, and its report says it is not complete.
KEROACK_IMPACT_RECORD names the directory for JSON partials written by recording processes.
The impact map uses them to select a change's tests: which repository files
(under KEROACK_IMPACT_ROOT, outside the environment) each repository file the run loaded imports
or names in pytest_plugins, reads or lists (`dir/`, the root `./`), each test file's conftests,
and each test file's count of the run's tests of KEROACK_IMPACT_MODE. A read or a listing
belongs to the innermost repository code that asked for it."""

import ast
import copy
import datetime
import functools
import hashlib
import importlib.util
import inspect
import itertools
import json
import math
import os
import re
import stat
import sys
import tempfile
import time
import urllib.parse
from collections import Counter, defaultdict
from collections.abc import Callable, Container, Generator, Iterable
from contextlib import contextmanager, suppress
from pathlib import Path, PurePath, PurePosixPath
from types import FrameType, ModuleType
from typing import Any

import pytest
from _pytest import pathlib as pytest_pathlib
from _pytest import tmpdir as pytest_tmpdir

MODES = {
    "contract": "tests that read committed fixtures: schemas, recorded responses, golden files",
    "heavy": "hermetic integration tests: files, subprocesses, local containers, no internet",
    "host": "heavy tests that need this machine's own services, such as its user systemd",
    "e2e": "tests of the whole system: built binaries, browsers, simulators, local clusters",
    "billable": "tests requiring explicit opt-in to metered APIs or quota use",
    "quarantine": "an unreliable heavy, end-to-end or billable test, apart until it is fixed",
}


def cleanup_dead_symlinks(root: Path) -> None:
    for entry in root.iterdir():
        with suppress(FileNotFoundError):
            if entry.is_symlink() and not entry.resolve().exists():
                entry.unlink()


def scratch_root() -> Path:
    """The pytest scratch every run shares in Infra's per-user temporary root,
    `<system temp>/infra`, where pytest's own retention removes old sessions, whichever checkout
    ran them. The root's fixed name is shared by every user of the host, so a link, another
    user's directory, or one others can write is refused."""
    root = Path(tempfile.gettempdir()).resolve() / "infra"
    with suppress(FileExistsError):
        root.mkdir(mode=0o700)
    metadata = root.lstat()
    if (
        not stat.S_ISDIR(metadata.st_mode)
        or getattr(metadata, "st_reparse_tag", 0) & 0x20000000
        or (os.name != "nt" and (metadata.st_uid != os.geteuid() or metadata.st_mode & 0o022))
    ):
        raise pytest.UsageError(f"temporary root is not a private directory: {root}")
    return root / "scratch"


# The audit events by which a test touches the world, as a read-only lane names them; an open
# event touches it when it writes.
TOUCHING = {
    "os.mkdir": "writes",
    "os.remove": "writes",
    "os.rename": "writes",
    "os.rmdir": "writes",
    "os.link": "writes",
    "os.symlink": "writes",
    "os.truncate": "writes",
    "shutil.rmtree": "writes",
    "subprocess.Popen": "runs a subprocess",
    "os.system": "runs a subprocess",
    "os.exec": "runs a subprocess",
    "os.posix_spawn": "runs a subprocess",
    "os.spawn": "runs a subprocess",
    "socket.connect": "opens a socket",
    "socket.bind": "opens a socket",
}
WRITING_FLAGS = os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_APPEND | os.O_TRUNC
TOUCHED = pytest.StashKey[list[str]]()
# The test whose setup, call or teardown runs, in a read-only lane.
running: list[pytest.Item] = []
READ_ONLY = os.environ.get("KEROACK_READ_ONLY", "")
REFUSED = "tests a read-only lane refuses"


def touched(event: str, args: tuple[object, ...]) -> str | None:
    """How an audit event touches the world, if it does: a write, a subprocess or a socket."""
    if event == "open":
        path, mode, flags = args
        writes = isinstance(mode, str) and any(letter in mode for letter in "wax+")
        if (writes or (isinstance(flags, int) and flags & WRITING_FLAGS)) and path != os.devnull:
            return f"writes {path}"
        return None
    what = TOUCHING.get(event)
    # Each writing event names its path first.
    return f"{what} {args[0]}" if what == "writes" else what


def audit(event: str, args: tuple[object, ...]) -> None:
    if not running:
        return
    what = touched(event, args)
    if what is None:
        return
    running[-1].stash.setdefault(TOUCHED, []).append(what)
    if READ_ONLY == "1":
        raise PermissionError(f"a read-only lane's test {what}: mark it heavy")


IMPACT_RECORD = "KEROACK_IMPACT_RECORD"
IMPACT_COLLECTION = "KEROACK_IMPACT_COLLECTION_RECORD"
# The version of what a recording attributes, which an impact map names: a map recorded by
# another version is rebuilt.
IMPACT_RECORDER = 4
LISTINGS = ("os.listdir", "os.scandir")


def callers(frame: FrameType | None) -> Generator[str]:
    while frame is not None:
        yield frame.f_code.co_filename
        frame = frame.f_back


class Recorder:
    """Which repository files each file a run loads imports, reads or lists, and each test
    file's count of the run's tests, for the impact map that selects a change's tests."""

    def __init__(
        self,
        root: str,
        mode: str,
        record: Path,
        *,
        environment: str = sys.prefix,
        plugin: str = __file__,
        component: str = "",
        context: str = "",
        command: int | None = None,
        worker: bool = False,
    ) -> None:
        self.root, self.mode, self.record = root, mode, record
        self.environment, self.plugin = environment, plugin
        self.component = component
        self.context, self.command = context, command
        self.worker = worker
        self.collection_finished = False
        self.collection_failed = False
        self.pending_workers: set[str] | None = None
        self.edges: defaultdict[str, set[str]] = defaultdict(set)
        self.deselected: set[str] = set()
        self.collected: set[str] = set()
        self.repository = functools.cache(self.relative)

    def relative(self, path: str) -> str | None:
        """A repository file's path as a map names it; not one in the environment."""
        within = PurePath(path)
        if not within.is_relative_to(self.root) or within.is_relative_to(self.environment):
            return None
        return within.relative_to(self.root).as_posix()

    def reader(self, files: Iterable[str]) -> str | None:
        """The innermost repository file among a read's frames, the plugin's own aside."""
        return next(
            (path for name in files if name != self.plugin and (path := self.repository(name))),
            None,
        )

    def audit(self, event: str, args: tuple[object, ...]) -> None:
        if event == "open" and touched(event, args) is None:
            name, listing = args[0], ""
        # The import system lists a package's directory to find its modules, which imports
        # already depend on.
        elif event in LISTINGS and not sys._getframe(1).f_code.co_filename.startswith("<frozen"):
            name, listing = args[0], "/"
        else:
            return
        if not isinstance(name, str):
            return
        if name.endswith(".pyc"):
            with suppress(ValueError):
                name = importlib.util.source_from_cache(name)
        target = self.repository(os.path.abspath(name))
        if target and (reader := self.reader(callers(sys._getframe()))):
            self.edges[reader].add(target + listing)

    def pytest_deselected(self, items: list[pytest.Item]) -> None:
        self.deselected.update(str(item.path) for item in items)

    def pytest_collectreport(self, report: pytest.CollectReport) -> None:
        self.collection_failed |= report.failed

    def pytest_collection_finish(self) -> None:
        self.collection_finished = True

    @pytest.hookimpl(optionalhook=True)
    def pytest_configure_node(self, node: Any) -> None:
        if self.pending_workers is None:
            self.pending_workers = set()
        self.pending_workers.add(node.gateway.id)

    @pytest.hookimpl(optionalhook=True)
    def pytest_xdist_node_collection_finished(self, node: Any) -> None:
        if self.pending_workers is not None:
            self.pending_workers.discard(node.gateway.id)

    @pytest.hookimpl(wrapper=True)
    def pytest_make_collect_report(
        self, collector: pytest.Collector
    ) -> Generator[None, pytest.CollectReport, pytest.CollectReport]:
        report = yield
        if isinstance(collector, pytest.File) and report.passed:
            self.collected.add(str(collector.path))
        return report

    def pytest_sessionfinish(self, session: pytest.Session) -> None:
        counts = Counter(str(item.path) for item in session.items)
        units = {
            unit: counts[name]
            for name in self.collected | self.deselected | counts.keys()
            if (unit := self.repository(name))
        }
        for unit in units:
            for directory in PurePosixPath(unit).parents:
                if Path(self.root, directory, "conftest.py").is_file():
                    self.edges[unit].add((directory / "conftest.py").as_posix())
        # pytest unloads a conftest outside a package when it loads the next one.
        loaded = [*sys.modules.values(), *session.config.pluginmanager.get_plugins()]
        sources = {
            source: module
            for module in loaded
            if (source := self.repository(getattr(module, "__file__", None) or ""))
            and source.endswith(".py")
        }
        for source, module in sources.items():
            text = Path(self.root, source).read_bytes()
            for name in imported(text, module.__package__ or "", sys.modules):
                if target := self.repository(getattr(sys.modules[name], "__file__", None) or ""):
                    self.edges[source].add(target)
        partial = {
            "recorder": IMPACT_RECORDER,
            "mode": self.mode,
            "component": self.component,
            "context": self.context,
            "command": self.command,
            "worker": self.worker,
            "collection_complete": (
                (
                    self.collection_finished
                    if self.pending_workers is None
                    else not self.pending_workers
                )
                and not self.collection_failed
                and session.exitstatus
                in (
                    pytest.ExitCode.OK,
                    pytest.ExitCode.TESTS_FAILED,
                    pytest.ExitCode.NO_TESTS_COLLECTED,
                )
            ),
            "units": units,
            "edges": {source: sorted(targets) for source, targets in self.edges.items()},
        }
        with tempfile.NamedTemporaryFile(
            mode="w",
            encoding="utf-8",
            prefix=f"{self.mode}-{os.getpid()}-",
            suffix=".json",
            dir=self.record,
            delete=False,
        ) as output:
            output.write(json.dumps(partial, indent=1) + "\n")


class FileInventory:
    """The test files holding a test the lane's command selects, as pytest's own collection under
    its marker expression lists them."""

    def __init__(self, root: Path, record: Path, context: str, component: str, mode: str) -> None:
        self.root, self.record = root, record
        self.context, self.component, self.mode = context, component, mode

    def pytest_sessionfinish(self, session: pytest.Session) -> None:
        if session.exitstatus not in (pytest.ExitCode.OK, pytest.ExitCode.NO_TESTS_COLLECTED):
            return
        partial = {
            "schema": 1,
            "context": self.context,
            "component": self.component,
            "mode": self.mode,
            "units": sorted(
                {item.path.relative_to(self.root).as_posix() for item in session.items}
            ),
        }
        path = self.record / f"{self.mode}-{os.getpid()}.json"
        path.write_text(json.dumps(partial, indent=1) + "\n", encoding="utf-8")


def imported(source: bytes, package: str, loaded: Container[str]) -> set[str]:
    """The loaded modules a module's imports name, with each package on their way, and the
    plugins its pytest_plugins names."""
    names: list[str] = []
    for node in ast.walk(ast.parse(source)):
        if isinstance(node, ast.Import):
            names += [alias.name for alias in node.names]
        elif isinstance(node, ast.ImportFrom):
            try:
                base = importlib.util.resolve_name("." * node.level + (node.module or ""), package)
            except ImportError:
                # A relative import past the top-level package, which never ran.
                continue
            names += [base, *(f"{base}.{alias.name}" for alias in node.names)]
        elif isinstance(node, ast.Assign) and any(
            isinstance(target, ast.Name) and target.id == "pytest_plugins"
            for target in node.targets
        ):
            names += [
                plugin.value
                for plugin in ast.walk(node.value)
                if isinstance(plugin, ast.Constant) and isinstance(plugin.value, str)
            ]
    return {
        prefix
        for name in names
        for prefix in itertools.accumulate(name.split("."), lambda a, b: f"{a}.{b}")
        if prefix in loaded
    }


class Declared:
    """Fails the run where a collected test, deselected ones included, belongs to a lane outside
    the part's declared modes."""

    def __init__(self, modes: set[str]) -> None:
        self.modes, self.deselected = modes, list[pytest.Item]()

    def pytest_deselected(self, items: list[pytest.Item]) -> None:
        self.deselected.extend(items)

    def pytest_collection_finish(self, session: pytest.Session) -> None:
        undeclared: defaultdict[str, list[str]] = defaultdict(list)
        for item in [*session.items, *self.deselected]:
            for mode in laned(item) - self.modes:
                undeclared[mode].append(item.nodeid)
        if undeclared:
            # A collection error, which xdist's workers report to their controller too, and no
            # item for it to run.
            session.items.clear()
            scope = os.environ.get("KEROACK_TEST_SCOPE", "root")
            message = "\n".join(
                f"{scope} holds a {mode} test and does not declare that mode: add it to its modes\n"
                + "\n".join(sorted(undeclared[mode]))
                for mode in MODES
                if mode in undeclared
            )
            session.ihook.pytest_collectreport(
                report=pytest.CollectReport(session.nodeid, "failed", message, [])
            )


def laned(item: pytest.Item) -> set[str]:
    """Effective non-light membership in MODES order, with the lanes' exclusions and replay."""
    marked = {mode for mode in MODES if item.get_closest_marker(mode)}
    membership = set([mode for mode in MODES if mode in marked][-1:])
    if {"quarantine", "billable"} <= marked and os.environ.get(GRANT) != "1":
        membership.clear()
    if item.get_closest_marker("cassette") and not marked & {"heavy", "host", "e2e", "quarantine"}:
        membership.add("contract")
    return membership


def light(item: pytest.Item) -> bool:
    return not any(item.get_closest_marker(mode) for mode in MODES)


GRANT = "KEROACK_BILLABLE_TESTS"
BUDGET = "KEROACK_BILLABLE_BUDGET_USD"
LEDGER = "KEROACK_BILLABLE_LEDGER"
# What the run's ledger held when the run began.
HELD_AT_START = pytest.StashKey[float]()


def budget() -> float | None:
    """The US dollars a budgeted run's billable tests may spend."""
    value = os.environ.get(BUDGET, "")
    return float(value) if value else None


@contextmanager
def unaudited() -> Generator[None]:
    """The plugin's own writes, which are not the running test's."""
    held = running[:]
    running.clear()
    try:
        yield
    finally:
        running.extend(held)


@contextmanager
def locked(ledger: Path) -> Generator[None]:
    """The ledger to one process: a directory beside it, made atomically, which each of the
    run's processes, and of a night's runs, makes before it reads and removes once it wrote."""
    lock = ledger.with_name(ledger.name + ".lock")
    deadline = time.monotonic() + 60
    while True:
        try:
            lock.mkdir()
            break
        except FileExistsError:
            if time.monotonic() > deadline:
                raise pytest.UsageError(f"the billable ledger stays locked: {lock}") from None
            time.sleep(0.01)
    try:
        yield
    finally:
        lock.rmdir()


def held(ledger: Path) -> float:
    """The US dollars the ledger's reservations hold."""
    if not ledger.exists():
        return 0.0
    return sum(float(entry["usd"]) for entry in json.loads(ledger.read_text(encoding="utf-8")))


def reserve(item: pytest.Item, usd: float, limit: float) -> None:
    """Reserves the most a billable test may spend before its setup, or fails it there when the
    reservation would pass the budget."""
    ledger = Path(os.environ[LEDGER])
    with unaudited(), locked(ledger):
        entries = json.loads(ledger.read_text(encoding="utf-8")) if ledger.exists() else []
        spent = sum(float(entry["usd"]) for entry in entries)
        if spent + usd > limit + 1e-9:
            pytest.fail(
                f"the billable budget is spent: ${spent:.2f} of ${limit:.2f} reserved, and "
                f"{item.name} would take ${usd:.2f}",
                pytrace=False,
            )
        entries.append({"test": item.nodeid, "usd": usd})
        staged = ledger.with_name(ledger.name + ".new")
        staged.write_text(json.dumps(entries, indent=1) + "\n", encoding="utf-8")
        staged.replace(ledger)


# A cassette test's mode in a run, replay or record, and its source's digest.
CASSETTE = pytest.StashKey[tuple[str, str]]()
CASSETTE_AGE = datetime.timedelta(days=7)
# The names of headers and query parameters that carry credentials.
CREDENTIAL = re.compile(r"auth|key|token|secret|cookie|session|signature|password", re.IGNORECASE)
REDACTED = "<redacted>"


def vcrpy() -> ModuleType:
    """vcrpy, a cassette test's project's dev dependency."""
    try:
        import vcr  # type: ignore[import-untyped]
    except ImportError:
        pytest.fail("a cassette test needs vcrpy in its project's dev group", pytrace=False)
    return vcr


def cassette_path(item: pytest.Item) -> Path:
    """Where a cassette test's responses lie: cassettes/<module>/<test>.yaml beside its module."""
    module = Path(item.path)
    name = re.sub(r"[^A-Za-z0-9_.-]+", "-", item.name).strip("-")
    return module.parent / "cassettes" / module.stem / f"{name}.yaml"


def source_digest(item: pytest.Function) -> str:
    return hashlib.sha256(inspect.getsource(item.function).encode()).hexdigest()


def today() -> datetime.date:
    return datetime.datetime.now(datetime.UTC).date()


def fresh(source: str, path: Path) -> bool:
    """A cassette under a week old, recorded from its test's source as it stands."""
    import yaml  # vcrpy's own dependency

    stamp = (yaml.safe_load(path.read_text(encoding="utf-8")) or {}).get("keroack", {})
    try:
        recorded = datetime.date.fromisoformat(str(stamp.get("recorded")))
    except ValueError:
        return False
    return stamp.get("source") == source and today() - recorded < CASSETTE_AGE


def assignments(path: Path) -> dict[str, str]:
    """A dotenv file's NAME=value lines."""
    found: dict[str, str] = {}
    if path.is_file():
        for line in path.read_text(encoding="utf-8").splitlines():
            name, assigned, value = line.strip().removeprefix("export ").partition("=")
            if assigned and name and not name.startswith("#"):
                found[name.strip()] = value.strip().strip("'\"")
    return found


def secrets(root: Path) -> dict[str, str]:
    """The values a cassette keeps out: each variable .secret.example names, from the
    environment or .secret, eight characters or more."""
    stored = assignments(root / ".secret")
    values = {}
    for name in assignments(root / ".secret.example"):
        value = os.environ.get(name) or stored.get(name, "")
        if len(value) >= 8:
            values[name] = value
    return values


def forms(value: str) -> set[str]:
    """How a request or a response carries a value: as is, percent-encoded or JSON-escaped."""
    return {value, urllib.parse.quote(value, safe=""), json.dumps(value)[1:-1]}


def masked(text: str, values: dict[str, str]) -> str:
    for name, value in values.items():
        for form in forms(value):
            text = text.replace(form, f"<{name}>")
    return text


def scrub_request(values: dict[str, str]) -> Callable[[Any], Any]:
    """vcrpy's request filter, applied to a copy of each request it records or matches."""

    def scrub(request: Any) -> Any:
        for name in list(request.headers):
            redacted = CREDENTIAL.search(name)
            request.headers[name] = REDACTED if redacted else masked(request.headers[name], values)
        parts = urllib.parse.urlsplit(request.uri)
        query = "&".join(
            f"{pair.partition('=')[0]}={REDACTED}"
            if CREDENTIAL.search(urllib.parse.unquote_plus(pair.partition("=")[0]))
            else pair
            for pair in parts.query.split("&")
        )
        request.uri = masked(urllib.parse.urlunsplit(parts._replace(query=query)), values)
        if isinstance(request.body, bytes):
            with suppress(UnicodeDecodeError):
                request.body = masked(request.body.decode("utf-8"), values)
        return request

    return scrub


def scrub_response(values: dict[str, str]) -> Callable[[dict[str, Any]], dict[str, Any]]:
    """vcrpy's response filter; its client reads the response as it came."""

    def scrub(response: dict[str, Any]) -> dict[str, Any]:
        response = copy.deepcopy(response)
        headers = response.get("headers", {})
        for name in list(headers):
            headers[name] = [
                REDACTED if CREDENTIAL.search(name) else masked(value, values)
                for value in headers[name]
            ]
        body = response.get("body", {}).get("string")
        if isinstance(body, bytes):
            with suppress(UnicodeDecodeError):
                scrubbed = masked(body.decode("utf-8"), values).encode("utf-8")
                response["body"]["string"] = scrubbed
                for name in headers:
                    if name.lower() == "content-length":
                        headers[name] = [str(len(scrubbed))]
        return response

    return scrub


def restored(response: dict[str, Any], values: dict[str, str]) -> dict[str, Any]:
    """A replayed response, which answers with the run's own value where it holds a secret's
    placeholder: JSON-escaped in a JSON body, whose strings held it so."""

    def put_back(text: str, escape: Callable[[str], str] = str) -> str:
        for name, value in values.items():
            text = text.replace(f"<{name}>", escape(value))
        return text

    headers = response.get("headers", {})
    for name in headers:
        headers[name] = [put_back(value) for value in headers[name]]
    kinds = [value for name in headers if name.lower() == "content-type" for value in headers[name]]
    escape = (
        (lambda value: json.dumps(value)[1:-1]) if any("json" in kind for kind in kinds) else str
    )
    body = response.get("body", {})
    if isinstance(body.get("string"), str) and body["string"] != put_back(body["string"], escape):
        body["string"] = put_back(body["string"], escape)
        for name in headers:
            if name.lower() == "content-length":
                headers[name] = [str(len(body["string"].encode("utf-8")))]
    return response


def strings(value: object) -> Generator[str]:
    """Each string a loaded cassette holds."""
    if isinstance(value, dict):
        for key, item in value.items():
            yield from strings(key)
            yield from strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from strings(item)
    elif isinstance(value, bytes):
        yield value.decode("utf-8", "replace")
    elif isinstance(value, str):
        yield value


class Stamped:
    """vcrpy's YAML serializer, with when a cassette was recorded and from which version of its
    test's source; it refuses a cassette that would still hold a secret's value."""

    def __init__(self, source: str, values: dict[str, str]) -> None:
        self.source, self.values = source, values

    def serialize(self, cassette: dict[str, Any]) -> str:
        import yaml
        from vcr.serializers import yamlserializer  # type: ignore[import-untyped]

        stamp = {"recorded": today().isoformat(), "source": self.source}
        text: str = yamlserializer.serialize({**cassette, "keroack": stamp})
        held = list(strings(yaml.safe_load(text)))
        for name, value in self.values.items():
            if any(form in string for string in held for form in forms(value)):
                raise ValueError(f"a cassette would hold the value of {name}")
        return text

    def deserialize(self, text: str) -> dict[str, Any]:
        from vcr.serializers import yamlserializer  # type: ignore[import-untyped]

        loaded: dict[str, Any] = yamlserializer.deserialize(text)
        for interaction in loaded.get("interactions", []):
            interaction["response"] = restored(interaction["response"], self.values)
        return loaded


def close_quietly(response: Any) -> None:
    response._closed = True


@pytest.fixture(autouse=True)
def keroack_cassette(request: pytest.FixtureRequest) -> Generator[None]:
    """A cassette test's requests, replayed from its cassette or recorded into it."""
    if CASSETTE not in request.node.stash:
        yield
        return
    mode, source = request.node.stash[CASSETTE]
    vcr = vcrpy()
    path = cassette_path(request.node)
    root = request.config.rootpath
    with pytest.MonkeyPatch.context() as patch:
        if mode == "record":
            path.unlink(missing_ok=True)
        else:
            # A replay sends a secret's placeholder in its place, as its cassette holds it, in
            # whatever form the request carries it.
            for name in assignments(root / ".secret.example"):
                if name not in os.environ:
                    patch.setenv(name, f"<{name}>")
        values = secrets(root)
        # vcrpy filters what it loads as it filters what it records: a replay's requests match
        # the cassette's as recorded, and its responses keep the values the serializer put back.
        recorder = vcr.VCR(
            record_mode="all" if mode == "record" else "none",
            decode_compressed_response=True,
            before_record_request=scrub_request(values),
            before_record_response=scrub_response(values) if mode == "record" else None,
        )
        recorder.register_serializer("keroack", Stamped(source, values))
        # vcrpy's replayed response returns True from close(), which IOBase's __exit__ returns,
        # so a with block around it would swallow its test's failure.
        patch.setattr(vcr.stubs.VCRHTTPResponse, "close", close_quietly)
        with recorder.use_cassette(str(path), serializer="keroack"):
            yield


# pytest-xdist's loadgroup names a grouped test with its group appended ("test_x@slow"), which
# selects nothing when its lane runs it alone; a parameter's own "@" sits inside its brackets.
# The user property that says how a failed phase failed, which xdist's reports carry.
FAILURE = "keroack_failure"
# Why a collector failed, which an xdist worker's report carries to its controller: unresolved
# where its module's import raised one of UNRESOLVED itself, else other.
BUILD_CAUSE = "keroack_build_cause"
UNRESOLVED = (ImportError, ModuleNotFoundError, NameError, AttributeError)
XDIST_GROUP = re.compile(r"@[\w.-]+$")
# Whether xdist's controller lost a worker before it finished, in its collection or its tests.
LOST_WORKER = pytest.StashKey[bool]()


class Reporter:
    """Each test's outcome, its workers' included, in the file the run's lane names, by the id
    that runs it alone: one that failed in any phase failed, with the phase it first failed in
    and whether by an assertion, else one that skipped skipped; the flaky ones, which passed on
    pytest-rerunfailures' retry; whether the run ran to its end, and its collection built, and
    where it did not, whether every module that failed to import left a name unresolved."""

    def __init__(self, path: Path) -> None:
        self.path = path
        self.outcomes: dict[str, str] = {}
        self.failures: dict[str, dict[str, str]] = {}
        self.retried: set[str] = set()
        self.build_causes: set[str] = set()

    def pytest_collectreport(self, report: pytest.CollectReport) -> None:
        if report.failed:
            self.build_causes.add(getattr(report, BUILD_CAUSE, "other"))

    def pytest_runtest_logreport(self, report: pytest.TestReport) -> None:
        test = XDIST_GROUP.sub("", report.nodeid)
        if report.outcome == "rerun":
            self.retried.add(test)
        elif report.failed:
            self.outcomes[test] = "failed"
            self.failures.setdefault(
                test,
                {
                    "phase": report.when,
                    "kind": str(dict(report.user_properties).get(FAILURE, "error")),
                },
            )
        elif report.skipped and self.outcomes.get(test) != "failed":
            self.outcomes[test] = "skipped"
        elif report.when == "call" and test not in self.outcomes:
            self.outcomes[test] = "passed"

    def pytest_sessionfinish(self, session: pytest.Session) -> None:
        tests = [
            {
                "id": test,
                "outcome": outcome,
                **(self.failures.get(test, {}) if outcome == "failed" else {}),
            }
            for test, outcome in sorted(self.outcomes.items())
        ]
        flaky = sorted(test for test in self.retried if self.outcomes.get(test) == "passed")
        ended = session.exitstatus not in (
            pytest.ExitCode.INTERRUPTED,
            pytest.ExitCode.INTERNAL_ERROR,
            pytest.ExitCode.USAGE_ERROR,
        )
        report = {
            "tests": tests,
            "flaky": flaky,
            "complete": ended and not session.shouldstop,
            "build": "failed" if self.build_causes else "passed",
        }
        if self.build_causes:
            report["build_cause"] = "unresolved" if self.build_causes == {"unresolved"} else "other"
        with unaudited():
            self.path.parent.mkdir(parents=True, exist_ok=True)
            self.path.write_text(json.dumps(report, indent=1) + "\n", encoding="utf-8")


@pytest.hookimpl(optionalhook=True, tryfirst=True)
def pytest_xdist_auto_num_workers(config: pytest.Config) -> int | None:
    """xdist's `-n auto` runs the caller's allocation, PYTEST_XDIST_AUTO_NUM_WORKERS, which xdist
    reads, or four workers where it gives none, whatever the host's processors."""
    return None if os.environ.get("PYTEST_XDIST_AUTO_NUM_WORKERS") else 4


@pytest.hookimpl(optionalhook=True)
def pytest_testnodedown(node: Any, error: object | None) -> None:
    """xdist's controller says why a worker went down before it finished: crashed, killed or
    disconnected; nothing where it finished."""
    if error is not None:
        node.config.stash[LOST_WORKER] = True


@pytest.hookimpl(tryfirst=True)
def pytest_sessionfinish(session: pytest.Session) -> None:
    """A run that lost a worker did not run to its end, whatever its tests did: xdist fails no
    test where the worker held none, and the status would read as a pass or as nothing
    collected."""
    if session.config.stash.get(LOST_WORKER, False):
        session.exitstatus = pytest.ExitCode.INTERNAL_ERROR


def pytest_configure(config: pytest.Config) -> None:
    """Registers the markers and installs retention-safe cleanup and a scratch temproot."""
    for mode, description in MODES.items():
        config.addinivalue_line("markers", f"{mode}: {description}")
    config.addinivalue_line(
        "markers",
        "cassette: a billable test the contract lane replays from the responses a billable run "
        "recorded, sanitized",
    )
    if os.environ.get("KEROACK_TEST_MODES"):
        config.pluginmanager.register(Declared(set(os.environ["KEROACK_TEST_MODES"].split())))
    if os.environ.get(IMPACT_COLLECTION):
        config.pluginmanager.register(
            FileInventory(
                Path(os.environ["KEROACK_IMPACT_ROOT"]),
                Path(os.environ[IMPACT_COLLECTION]),
                os.environ["KEROACK_IMPACT_CONTEXT"],
                os.environ["KEROACK_IMPACT_COMPONENT"],
                os.environ["KEROACK_IMPACT_MODE"],
            )
        )
    elif os.environ.get(IMPACT_RECORD):
        recorder = Recorder(
            os.environ["KEROACK_IMPACT_ROOT"],
            os.environ["KEROACK_IMPACT_MODE"],
            Path(os.environ[IMPACT_RECORD]),
            component=os.environ.get("KEROACK_IMPACT_COMPONENT", ""),
            context=os.environ.get("KEROACK_IMPACT_CONTEXT", ""),
            command=(
                int(os.environ["KEROACK_IMPACT_COMMAND"])
                if "KEROACK_IMPACT_COMMAND" in os.environ
                else None
            ),
            worker=hasattr(config, "workerinput"),
        )
        sys.addaudithook(recorder.audit)
        config.pluginmanager.register(recorder)
    if READ_ONLY in ("1", "report"):
        # An import during a test writes no bytecode, which would read as the test's write.
        sys.dont_write_bytecode = True
        sys.addaudithook(audit)
    patch = pytest.MonkeyPatch()
    config.add_cleanup(patch.undo)
    if os.environ.get("KEROACK_REPORT") and not hasattr(config, "workerinput"):
        config.pluginmanager.register(Reporter(Path(os.environ["KEROACK_REPORT"])))
        patch.delenv("KEROACK_REPORT")
    limit = os.environ.get(BUDGET, "")
    if limit:
        try:
            dollars = float(limit)
        except ValueError:
            dollars = -1.0
        if not math.isfinite(dollars) or dollars < 0:
            raise pytest.UsageError(f"{BUDGET} must be US dollars: {limit!r}")
        # The controller's ledger, which its xdist workers inherit.
        if not hasattr(config, "workerinput"):
            if not os.environ.get(LEDGER):
                handle, own = tempfile.mkstemp(prefix="keroack-billable-", suffix=".json")
                with os.fdopen(handle, "w", encoding="utf-8") as stream:
                    stream.write("[]\n")
                config.add_cleanup(lambda: Path(own).unlink(missing_ok=True))
                patch.setenv(LEDGER, own)
            config.stash[HELD_AT_START] = held(Path(os.environ[LEDGER]))
    patch.setattr(pytest_pathlib, "cleanup_dead_symlinks", cleanup_dead_symlinks)
    patch.setattr(pytest_tmpdir, "cleanup_dead_symlinks", cleanup_dead_symlinks)
    if config.getoption("basetemp", None) or os.environ.get("PYTEST_DEBUG_TEMPROOT"):
        return
    scratch = scratch_root()
    scratch.mkdir(mode=0o700, parents=True, exist_ok=True)
    patch.setenv("PYTEST_DEBUG_TEMPROOT", str(scratch))


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_setup(item: pytest.Item) -> None:
    """A billable test fails before its fixtures spend anything, unless the user granted the run;
    in a granted run with a budget, it reserves the most it may spend first."""
    item.stash.setdefault(pytest_tmpdir.tmppath_result_key, {"call": False})
    marker = item.get_closest_marker("billable")
    cassette = item.get_closest_marker("cassette")
    if cassette is not None and marker is None:
        pytest.fail(
            "a cassette test records live responses in a billable run: mark it billable too",
            pytrace=False,
        )
    if marker is None:
        return
    limit = budget()
    live = os.environ.get(GRANT) == "1"
    if cassette is not None and isinstance(item, pytest.Function):
        path, source = cassette_path(item), source_digest(item)
        if not path.exists() and not live:
            pytest.skip("no cassette yet: a billable run records it")
        if path.exists() and (not live or fresh(source, path)):
            # A replay spends nothing.
            item.stash[CASSETTE] = ("replay", source)
            return
        item.stash[CASSETTE] = ("record", source)
    if not live:
        pytest.fail(
            "a billable test runs only with KEROACK_BILLABLE_TESTS=1, which the user grants",
            pytrace=False,
        )
    if limit is not None:
        usd = marker.kwargs.get("usd")
        if isinstance(usd, bool) or not isinstance(usd, int | float) or usd <= 0:
            pytest.fail(
                "a budgeted run's billable test names the most one run of it may spend: "
                "@pytest.mark.billable(usd=...)",
                pytrace=False,
            )
        reserve(item, float(usd), limit)


@pytest.hookimpl(wrapper=True)
def pytest_runtest_protocol(item: pytest.Item) -> Generator[None, object, object]:
    running.append(item)
    try:
        return (yield)
    finally:
        running.pop()


@pytest.hookimpl(wrapper=True)
def pytest_make_collect_report(
    collector: pytest.Collector,
) -> Generator[None, pytest.CollectReport, pytest.CollectReport]:
    report = yield
    call = report.__dict__.get("call")
    if report.failed and call is not None and call.excinfo is not None:
        # pytest raises a module's ImportError, and a conftest's error, from it.
        error = call.excinfo.value.__cause__ or call.excinfo.value
        setattr(report, BUILD_CAUSE, "unresolved" if type(error) in UNRESOLVED else "other")
    return report


@pytest.hookimpl(wrapper=True)
def pytest_runtest_makereport(
    item: pytest.Item, call: pytest.CallInfo[None]
) -> Generator[None, pytest.TestReport, pytest.TestReport]:
    report = yield
    # A failure is an assertion's where the phase raised one, or failed the test explicitly.
    if report.failed and call.excinfo is not None:
        assertion = call.excinfo.errisinstance((AssertionError, pytest.fail.Exception))
        report.user_properties.append((FAILURE, "assertion" if assertion else "error"))
    # A phase's report answers for what the test touched in that phase.
    touches = item.stash.get(TOUCHED, [])
    if touches:
        del item.stash[TOUCHED]
        report.user_properties.append((REFUSED, touches[0]))
    if READ_ONLY == "1" and report.passed and touches:
        report.outcome = "failed"
        report.longrepr = f"a read-only lane's test {touches[0]}: mark it heavy"
    return report


def pytest_terminal_summary(terminalreporter: pytest.TerminalReporter) -> None:
    """Names each test a read-only lane refuses, once, with the first thing it touched, and what
    a budgeted run reserved."""
    limit = budget()
    if limit is not None and HELD_AT_START in terminalreporter.config.stash:
        total = held(Path(os.environ[LEDGER]))
        spent = total - terminalreporter.config.stash[HELD_AT_START]
        terminalreporter.section("billable spend")
        terminalreporter.write_line(
            f"this run reserved ${spent:.2f}; "
            f"its ledger holds ${total:.2f} of a ${limit:.2f} budget"
        )
    refused: dict[str, str] = {}
    for reports in terminalreporter.stats.values():
        for report in reports:
            for name, what in getattr(report, "user_properties", ()):
                if name == REFUSED:
                    refused.setdefault(report.nodeid, what)
    if refused:
        terminalreporter.section(REFUSED)
        for nodeid in sorted(refused):
            terminalreporter.write_line(f"{nodeid}: {refused[nodeid]}")
