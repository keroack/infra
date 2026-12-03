import json
import os
import re
import shlex
import subprocess
import time
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, read_toml

# Each filter runs jq, a subprocess.
pytestmark = pytest.mark.heavy

REGISTRY = read_toml(REPOSITORY_ROOT / "scaffold/templates/registry.toml")


@pytest.mark.parametrize(
    ("extra_source", "broken_file", "interrupted"),
    [
        ("", None, False),
        ("const invalid =\n", "broken.test.mjs", False),
        ("process.exit(7);\n", "exit.test.mjs", False),
        ("", None, True),
    ],
    ids=["cases", "syntax", "process-exit", "interrupted"],
)
def test_node_report_accounts_for_cases_and_requires_the_root_summary(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    extra_source: str,
    broken_file: str | None,
    interrupted: bool,
) -> None:
    (tmp_path / "a.test.mjs").write_text(
        r"""
import { describe, test } from 'node:test';
import assert from 'node:assert/strict';
test('a.test.mjs', () => assert.fail('real test named like the file'));
describe('empty suite', () => {});
describe('repeat', () => describe('repeat', () => {
    test('hash # slash \\ angle >', () => {});
    test('new\nline', () => {});
    test('new\\nline', () => {});
}));
test('skip', { skip: '' }, () => {});
test('todo', { todo: 'later' }, () => assert.fail('todo'));
test('throws', () => { throw new Error('boom'); });
test('only child fails', async (t) => await t.test('asserts', () => assert.fail('child')));
test('body fails too', async (t) => {
    await t.test('asserts', () => assert.fail('child'));
    throw new Error('parent');
});
test('dup', () => {});
""",
        encoding="utf-8",
    )
    (tmp_path / "b.test.mjs").write_text(
        "import { test } from 'node:test'; test('dup', () => {});\n", encoding="utf-8"
    )
    files = ["a.test.mjs", "b.test.mjs"]
    if broken_file:
        (tmp_path / broken_file).write_text(extra_source, encoding="utf-8")
        files.append(broken_file)

    node = REGISTRY["toolchains"]["node-tests"]["tests"]
    reporter = REGISTRY["reports"][node["report"]]
    monkeypatch.setenv("KEROACK_REPORT", str(tmp_path / "report.json"))
    monkeypatch.setenv("NODE_OPTIONS", "--test-isolation=none")
    command = (
        node["run"].replace("{report}", reporter["record"]).replace("{selected}", shlex.join(files))
    )
    recorded = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", command],
        cwd=tmp_path,
        capture_output=True,
        text=True,
        check=False,
    )
    assert recorded.returncode == 1, recorded.stderr

    raw = (tmp_path / "report.json.raw").read_text(encoding="utf-8")
    cases = [
        ("a.test.mjs", "failed", "assertion"),
        (r"repeat > repeat > hash # slash \\ angle \>", "passed", ""),
        ("repeat > repeat > new\nline", "passed", ""),
        (r"repeat > repeat > new\\nline", "passed", ""),
        ("skip", "skipped", ""),
        ("todo", "skipped", ""),
        ("throws", "failed", "error"),
        ("only child fails > asserts", "failed", "assertion"),
        ("body fails too > asserts", "failed", "assertion"),
        ("body fails too", "failed", "error"),
        ("dup", "passed", ""),
        ("dup", "passed", ""),
    ]
    expected = {
        "tests": [
            {"id": name, "outcome": outcome, **({"phase": "call", "kind": kind} if kind else {})}
            for name, outcome, kind in cases
        ],
        "flaky": [],
        "complete": True,
        "build": "failed" if broken_file else "passed",
        **({"build_cause": "other"} if broken_file else {}),
    }
    if interrupted:
        # The file summaries and cases survive when the report ends before the root summary.
        raw = raw.rstrip("\n").rsplit("\n", 1)[0] + "\n"
        expected["complete"] = False
    normalized = json.loads(
        subprocess.run(
            ["jq", "-nR", "--arg", "checkout", f"{tmp_path}/", reporter["filter"]],
            input=raw,
            capture_output=True,
            text=True,
            check=True,
        ).stdout
    )
    assert normalized["complete"] is expected["complete"]
    assert normalized == expected

    monkeypatch.delenv("NODE_OPTIONS")
    stock = subprocess.run(
        ["node", "--test", "--test-reporter=spec", *files],
        cwd=tmp_path,
        capture_output=True,
        text=True,
        check=False,
    )
    assert stock.returncode == recorded.returncode, stock.stderr
    timing = r"(?<=\()\d+(?:\.\d+)?(?=ms\))|(?<=duration_ms )\d+(?:\.\d+)?"
    assert re.sub(timing, "", recorded.stdout) == re.sub(timing, "", stock.stdout)
    assert recorded.stderr == stock.stderr


@pytest.mark.skipif(os.name != "posix", reason="Node handles SIGTERM on POSIX")
def test_node_interruption_keeps_a_flushed_root_summary_incomplete(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    (tmp_path / "a.test.mjs").write_text(
        "import test from 'node:test'; test('finished', () => {});\n", encoding="utf-8"
    )
    (tmp_path / "b.test.mjs").write_text(
        """
import test from 'node:test';
import { writeFileSync } from 'node:fs';
import { setTimeout } from 'node:timers/promises';
test('pending', async () => {
    writeFileSync('ready', '');
    await setTimeout(15000);
});
""",
        encoding="utf-8",
    )
    # Node forcibly exits after its signal handler. Let its report stream flush during teardown.
    (tmp_path / "setup.mjs").write_text(
        "export const globalTeardown = () => new Promise(resolve => setTimeout(resolve, 100));\n",
        encoding="utf-8",
    )
    raw = tmp_path / "report.json.raw"
    monkeypatch.setenv("KEROACK_REPORT", str(tmp_path / "report.json"))
    reporter = REGISTRY["reports"][REGISTRY["toolchains"]["node-tests"]["tests"]["report"]]
    node = "exec node --test --test-concurrency=1 --test-global-setup=setup.mjs"
    ready = tmp_path / "ready"
    with subprocess.Popen(
        ["bash", "-euo", "pipefail", "-c", f"{node} {reporter['record']} a.test.mjs b.test.mjs"],
        cwd=tmp_path,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    ) as runner:
        try:
            deadline = time.monotonic() + 10
            while not ready.exists() and runner.poll() is None and time.monotonic() < deadline:
                time.sleep(0.01)
            assert ready.exists(), "Node did not reach the pending case"
            assert runner.poll() is None
            runner.terminate()
            stdout, stderr = runner.communicate(timeout=10)
        finally:
            if runner.poll() is None:
                runner.kill()
                runner.communicate()
    assert runner.returncode == 1, stderr
    assert "Interrupted while running:" in stdout

    events = [json.loads(line) for line in raw.read_text(encoding="utf-8").splitlines()]
    assert events[-1]["type"] == "test:summary", events
    assert "file" not in events[-1]
    report = json.loads(
        subprocess.run(
            ["jq", "-nR", "--arg", "checkout", f"{tmp_path}/", reporter["filter"], raw],
            capture_output=True,
            text=True,
            check=True,
        ).stdout
    )
    assert report["complete"] is False
    assert report["tests"] == [{"id": "finished", "outcome": "passed"}]
    assert "test:interrupted" in [event["type"] for event in events[:-1]]


# Each runner's own record of one run, as it writes it, trimmed to what the filter reads.
GO_RECORD = """\
{"Action":"start","Package":"example.com/demo/sub"}
{"Action":"run","Package":"example.com/demo/sub","Test":"TestPass"}
{"Action":"output","Package":"example.com/demo/sub","Test":"TestPass/inner","Output":"ok\\n"}
{"Action":"pass","Package":"example.com/demo/sub","Test":"TestPass/inner","Elapsed":0}
{"Action":"pass","Package":"example.com/demo/sub","Test":"TestPass","Elapsed":0}
{"Action":"fail","Package":"example.com/demo/sub","Test":"TestFail","Elapsed":0}
{"Action":"skip","Package":"example.com/demo/sub","Test":"TestSkip","Elapsed":0}
{"Action":"fail","Package":"example.com/demo/sub","Elapsed":0.003}
"""
# libtest's lines, with cargo's on stderr naming each test binary: two binaries, a library's and an
# integration test's, of two packages may each hold a test of the same name. Cargo 1.100's build
# directory puts each binary beneath its package's folder, which the suite does not read.
LIBTEST_OUTPUT = """\
     Running unittests src/lib.rs (/t/debug/build/a-one/1f96734e4293f773/out/a_one-1f96734e4293f773)

running 3 tests
test tests::ignored ... ignored, later
test tests::passes ... ok
test tests::fails ... FAILED

failures:
    tests::fails

test result: FAILED. 1 passed; 1 failed; 1 ignored; 0 measured; 0 filtered out; finished in 0.00s
     Running unittests src/lib.rs (/t/debug/build/b/8a70af0a0e67161a/out/b-8a70af0a0e67161a)

running 1 test
test tests::passes ... ok
     Running tests/loading.rs (/t/debug/build/b/c67d37330fa609df/out/loading-c67d37330fa609df)

running 1 test
test tests::passes ... ok
   Doc-tests a_one

running 1 test
test crates/a-one/src/lib.rs - f (line 1) ... ok
"""
CTEST_OUTPUT = """\
Test project /work/build
    Start 1: passes
1/5 Test #1: passes ...........................   Passed    0.00 sec
    Start 2: fails
2/5 Test #2: fails ............................***Failed    0.00 sec
3/5 Test #3: skipped ..........................***Skipped   0.00 sec
4/5 Test #4: disabled .........................***Not Run (Disabled)   0.00 sec
Unable to find executable: /nonexistent/x
5/5 Test #5: missing ..........................***Not Run   0.00 sec

The following tests FAILED:
"""
CHECKOUT = "/runner/slot-3/checkout/app/"
DART_RECORD = "".join(
    json.dumps(event) + "\n"
    for event in (
        {"type": "start", "protocolVersion": "0.1.1"},
        # Flutter names a suite by its absolute path, in whichever checkout ran it.
        {
            "type": "suite",
            "suite": {"id": 0, "platform": "vm", "path": f"{CHECKOUT}test/a_test.dart"},
        },
        {"type": "testStart", "test": {"id": 1, "name": "loading test/a_test.dart", "suiteID": 0}},
        {"type": "testDone", "testID": 1, "result": "success", "skipped": False, "hidden": True},
        {"type": "testStart", "test": {"id": 4, "name": "g passes", "suiteID": 0}},
        {"type": "testDone", "testID": 4, "result": "success", "skipped": False, "hidden": False},
        {"type": "testStart", "test": {"id": 5, "name": "fails", "suiteID": 0}},
        {"type": "error", "testID": 5, "error": "boom", "isFailure": True},
        {"type": "testDone", "testID": 5, "result": "failure", "skipped": False, "hidden": False},
        # A test its metadata retries reports the failed attempt's error, then passes.
        {"type": "testStart", "test": {"id": 7, "name": "retried", "suiteID": 0}},
        {"type": "error", "testID": 7, "error": "flake", "isFailure": True},
        {"type": "print", "testID": 7, "messageType": "print", "message": "Retry: retried"},
        {"type": "testDone", "testID": 7, "result": "success", "skipped": False, "hidden": False},
        {"type": "testStart", "test": {"id": 6, "name": "skipped", "suiteID": 0}},
        {"type": "testDone", "testID": 6, "result": "success", "skipped": True, "hidden": False},
        # A VM test's own @ is escaped, so it names no platform.
        {"type": "testStart", "test": {"id": 8, "name": "passes@chrome", "suiteID": 0}},
        {"type": "testDone", "testID": 8, "result": "success", "skipped": False, "hidden": False},
        # A second run in the same record numbers its suites and tests afresh.
        {"type": "start", "protocolVersion": "0.1.1"},
        {"type": "suite", "suite": {"id": 0, "platform": "chrome", "path": "test/b_test.dart"}},
        {"type": "testStart", "test": {"id": 2, "name": "g passes", "suiteID": 0}},
        {"type": "testDone", "testID": 2, "result": "success", "skipped": False, "hidden": False},
        {"type": "testStart", "test": {"id": 1, "name": "crashes", "suiteID": 0}},
        {"type": "testDone", "testID": 1, "result": "error", "skipped": False, "hidden": False},
        {"type": "testStart", "test": {"id": 7, "name": "passes", "suiteID": 0}},
        {"type": "testDone", "testID": 7, "result": "success", "skipped": False, "hidden": False},
    )
)


@pytest.mark.parametrize(
    ("toolchains", "record", "tests"),
    [
        (
            ["go"],
            GO_RECORD,
            [
                ("example.com/demo/sub::TestPass/inner", "passed"),
                ("example.com/demo/sub::TestPass", "passed"),
                ("example.com/demo/sub::TestFail", "failed"),
                ("example.com/demo/sub::TestSkip", "skipped"),
            ],
        ),
        (
            ["rust"],
            LIBTEST_OUTPUT,
            [
                ("a_one/src/lib.rs::tests::ignored", "skipped"),
                ("a_one/src/lib.rs::tests::passes", "passed"),
                ("a_one/src/lib.rs::tests::fails", "failed"),
                ("b/src/lib.rs::tests::passes", "passed"),
                ("loading/tests/loading.rs::tests::passes", "passed"),
                ("a_one/doc-tests::crates/a-one/src/lib.rs - f (line 1)", "passed"),
            ],
        ),
        (
            ["cmake"],
            CTEST_OUTPUT,
            [
                ("passes", "passed"),
                ("fails", "failed"),
                ("skipped", "skipped"),
                ("disabled", "skipped"),
                ("missing", "failed"),
            ],
        ),
        (
            ["dart", "dart-tests", "flutter", "flutter-tests"],
            DART_RECORD,
            [
                ("test/a_test.dart::g passes", "passed"),
                ("test/a_test.dart::fails", "failed"),
                ("test/a_test.dart::retried", "passed"),
                ("test/a_test.dart::skipped", "skipped"),
                ("test/a_test.dart::passes\\@chrome", "passed"),
                ("test/b_test.dart::g passes@chrome", "passed"),
                ("test/b_test.dart::crashes@chrome", "failed"),
                ("test/b_test.dart::passes@chrome", "passed"),
            ],
        ),
    ],
    ids=["go", "libtest", "ctest", "dart"],
)
def test_each_toolchains_report_filter_reads_its_runners_record(
    toolchains: list[str], record: str, tests: list[tuple[str, str]]
) -> None:
    for toolchain in toolchains:
        report = subprocess.run(
            [
                "jq",
                "-nR",
                "--arg",
                "checkout",
                CHECKOUT,
                REGISTRY["reports"][REGISTRY["toolchains"][toolchain]["tests"]["report"]]["filter"],
            ],
            input=record,
            capture_output=True,
            text=True,
            check=True,
        ).stdout
        # A test that failed an attempt, then passed, is flaky, as Python's plugin reports it.
        flaky = ["test/a_test.dart::retried"] if record == DART_RECORD else []
        reported = json.loads(report)
        assert [(test["id"], test["outcome"]) for test in reported["tests"]] == tests, toolchain
        assert reported["flaky"] == flaky, toolchain


def _events(*events: dict[str, object]) -> str:
    return "".join(json.dumps(event) + "\n" for event in events)


# Each runner's record says how far its run got, whether its tests built or loaded, and how each
# failed test failed: an assertion (Go's Error or Fatal, a Rust assert, Dart's expect) or an error.
@pytest.mark.parametrize(
    ("toolchain", "record", "complete", "build", "failures"),
    [
        (
            "go",
            _events(
                {"Action": "start", "Package": "p"},
                {"Action": "run", "Package": "p", "Test": "TestAsserts"},
                {
                    "Action": "output",
                    "Package": "p",
                    "Test": "TestAsserts",
                    "Output": "    a_test.go:9: want 2\n",
                    "OutputType": "error",
                },
                {"Action": "fail", "Package": "p", "Test": "TestAsserts", "Elapsed": 0},
                {"Action": "run", "Package": "p", "Test": "TestPanics"},
                {
                    "Action": "output",
                    "Package": "p",
                    "Test": "TestPanics",
                    "Output": "panic: boom\n",
                },
                {"Action": "fail", "Package": "p", "Test": "TestPanics", "Elapsed": 0},
                {"Action": "fail", "Package": "p", "Elapsed": 0.01},
            ),
            True,
            "passed",
            {"p::TestAsserts": "assertion", "p::TestPanics": "error"},
        ),
        (
            "go",
            _events(
                {
                    "ImportPath": "p [p.test]",
                    "Action": "build-output",
                    "Output": "a_test.go:3: undefined: x\n",
                },
                {"ImportPath": "p [p.test]", "Action": "build-fail"},
                {"Action": "start", "Package": "p"},
                {"Action": "fail", "Package": "p", "Elapsed": 0, "FailedBuild": "p [p.test]"},
            ),
            True,
            "failed",
            {},
        ),
        (
            "go",
            _events(
                {"Action": "start", "Package": "p"},
                {"Action": "run", "Package": "p", "Test": "TestHangs"},
            ),
            False,
            "passed",
            {},
        ),
        (
            "rust",
            """\
     Running unittests src/lib.rs (/t/debug/build/a/1f96734e4293f773/out/a-1f96734e4293f773)

running 2 tests
test tests::asserts ... FAILED
test tests::panics ... FAILED

failures:

---- tests::asserts stdout ----

thread 'tests::asserts' panicked at src/lib.rs:9:9:
assertion `left == right` failed
  left: 1
 right: 2

---- tests::panics stdout ----

thread 'tests::panics' panicked at src/lib.rs:14:9:
boom

failures:
    tests::asserts
    tests::panics

test result: FAILED. 0 passed; 2 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
""",
            True,
            "passed",
            {"a/src/lib.rs::tests::asserts": "assertion", "a/src/lib.rs::tests::panics": "error"},
        ),
        (
            "rust",
            """\
   Compiling a v0.1.0 (/work/a)
error[E0425]: cannot find value `x` in this scope
error: could not compile `a` (lib test) due to 1 previous error
""",
            False,
            "failed",
            {},
        ),
        (
            "dart",
            _events(
                {"type": "start", "protocolVersion": "0.1.1"},
                {"type": "suite", "suite": {"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
                {"type": "testStart", "test": {"id": 1, "name": "expects", "suiteID": 0}},
                {"type": "error", "testID": 1, "error": "Expected: 2", "isFailure": True},
                {
                    "type": "testDone",
                    "testID": 1,
                    "result": "failure",
                    "skipped": False,
                    "hidden": False,
                },
                {"type": "testStart", "test": {"id": 2, "name": "throws", "suiteID": 0}},
                {"type": "error", "testID": 2, "error": "StateError", "isFailure": False},
                {
                    "type": "testDone",
                    "testID": 2,
                    "result": "error",
                    "skipped": False,
                    "hidden": False,
                },
                {"type": "done", "success": False},
            ),
            True,
            "passed",
            {"test/a_test.dart::expects": "assertion", "test/a_test.dart::throws": "error"},
        ),
        (
            "dart",
            _events(
                {"type": "start", "protocolVersion": "0.1.1"},
                {"type": "suite", "suite": {"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
                {
                    "type": "testStart",
                    "test": {"id": 1, "name": "loading test/a_test.dart", "suiteID": 0},
                },
                {
                    "type": "error",
                    "testID": 1,
                    "error": "Error: undefined name",
                    "isFailure": False,
                },
                {
                    "type": "testDone",
                    "testID": 1,
                    "result": "error",
                    "skipped": False,
                    "hidden": False,
                },
            ),
            False,
            "failed",
            {},
        ),
    ],
    ids=["go", "go-build", "go-interrupted", "libtest", "cargo-build", "dart", "dart-load"],
)
def test_each_report_says_how_far_its_run_got_and_how_its_tests_failed(
    toolchain: str, record: str, complete: bool, build: str, failures: dict[str, str]
) -> None:
    report = json.loads(
        subprocess.run(
            [
                "jq",
                "-nR",
                "--arg",
                "checkout",
                CHECKOUT,
                REGISTRY["reports"][REGISTRY["toolchains"][toolchain]["tests"]["report"]]["filter"],
            ],
            input=record,
            capture_output=True,
            text=True,
            check=True,
        ).stdout
    )
    assert (report.get("complete"), report.get("build")) == (complete, build)
    assert {
        test["id"]: (test.get("phase"), test.get("kind"))
        for test in report["tests"]
        if test["outcome"] == "failed" and test["id"] in failures
    } == {id: ("call", failure) for id, failure in failures.items()}


@pytest.mark.parametrize("toolchain", ["dart", "flutter"])
def test_a_windows_dart_suite_is_named_by_its_checkout_relative_slash_path(toolchain: str) -> None:
    """On Windows, Dart names a suite by its native path, absolute or relative, and Bash names
    the checkout its own way: both name test/w_test.dart."""
    record = "".join(
        json.dumps(event) + "\n"
        for suite, path in enumerate(["D:\\runner\\app\\test\\w_test.dart", "test\\r_test.dart"])
        for event in (
            {"type": "suite", "suite": {"id": suite, "platform": "vm", "path": path}},
            {"type": "testStart", "test": {"id": suite + 10, "name": "works", "suiteID": suite}},
            {"type": "testDone", "testID": suite + 10, "result": "success", "hidden": False},
        )
    )
    report = subprocess.run(
        [
            "jq",
            "-nR",
            "--arg",
            "checkout",
            "/d/runner/app/",
            REGISTRY["reports"][REGISTRY["toolchains"][toolchain]["tests"]["report"]]["filter"],
        ],
        input=record,
        capture_output=True,
        text=True,
        check=True,
    ).stdout
    assert [test["id"] for test in json.loads(report)["tests"]] == [
        "test/w_test.dart::works",
        "test/r_test.dart::works",
    ]


def _compiler_message(code: str | None, message: str, level: str = "error") -> dict[str, object]:
    """One of cargo's JSON messages, as rustc gave it (spans and renderings elided)."""
    return {
        "reason": "compiler-message",
        "target": {"kind": ["test"], "name": "a"},
        "message": {"code": code and {"code": code}, "level": level, "message": message},
    }


def _analyzed(*codes: str) -> dict[str, object]:
    """dart analyze --format=json's account, as the analyzer gave it (locations elided)."""
    return {
        "version": 1,
        "diagnostics": [
            {"code": code, "severity": "ERROR", "type": "COMPILE_TIME_ERROR"} for code in codes
        ]
        + [{"code": "unused_local_variable", "severity": "WARNING", "type": "STATIC_WARNING"}],
    }


_UNCOMPILED = 'error: could not compile `r` (test "a") due to 2 previous errors\n'
_DART_LOAD_FAILURE = _events(
    {"type": "start", "protocolVersion": "0.1.1"},
    {"type": "suite", "suite": {"id": 0, "platform": "vm", "path": "test/a_test.dart"}},
    {"type": "testStart", "test": {"id": 1, "name": "loading test/a_test.dart", "suiteID": 0}},
    {"type": "error", "testID": 1, "error": "Error: Undefined name 'x'.", "isFailure": False},
    {"type": "testDone", "testID": 1, "result": "error", "skipped": False, "hidden": False},
    {"type": "done", "success": False},
)


# A Go package whose tests failed to build, and the cause the engine says go/types' codes give.
def _go_failed(package: str) -> str:
    built = f"{package} [{package}.test]"
    return _events(
        {"ImportPath": built, "Action": "build-fail"},
        {"Action": "start", "Package": package},
        {"Action": "fail", "Package": package, "Elapsed": 0, "FailedBuild": built},
    )


def _go_cause(package: str, cause: str) -> str:
    return _events({"ImportPath": f"{package} [{package}.test]", "BuildCause": cause})


# A failed build says why, from its compiler's own structured diagnostics: unresolved where every
# error left a name, type, import or method unresolved, a test of a change on the code before it;
# else, or where its record holds none, other.
@pytest.mark.parametrize(
    ("toolchain", "record", "cause"),
    [
        (
            "rust",
            _events(
                _compiler_message("E0432", "unresolved import `r::missing`"),
                _compiler_message("E0425", "cannot find function `undefined_fn` in this scope"),
                _compiler_message("E0433", "cannot find module or crate `nocrate` in this scope"),
                _compiler_message("E0405", "cannot find trait `NoTrait` in this scope"),
                _compiler_message("E0422", "cannot find struct, variant or union type `Missing`"),
                # Before Rust 1.99, a type it cannot find.
                _compiler_message("E0412", "cannot find type `Nope` in this scope"),
                _compiler_message("E0599", "no method named `nomethod` found for type `u8`"),
                _compiler_message(None, "Some errors have detailed explanations", "failure-note"),
            )
            + _UNCOMPILED,
            "unresolved",
        ),
        (
            "rust",
            _events(
                _compiler_message("E0425", "cannot find function `undefined_fn` in this scope"),
                _compiler_message("E0308", "mismatched types"),
            )
            + _UNCOMPILED,
            "other",
        ),
        (
            "rust",
            _events(_compiler_message(None, "expected expression, found `;`")) + _UNCOMPILED,
            "other",
        ),
        ("rust", _UNCOMPILED, "other"),
        (
            "go",
            _events(
                {
                    "ImportPath": "p [p.test]",
                    "Action": "build-output",
                    "Output": "./p_test.go:5:32: undefined: undefinedName\n",
                },
                {"ImportPath": "p [p.test]", "Action": "build-fail"},
                {"Action": "start", "Package": "p"},
                {"Action": "fail", "Package": "p", "Elapsed": 0, "FailedBuild": "p [p.test]"},
            ),
            "other",
        ),
        ("go", _go_failed("p") + _go_cause("p", "unresolved"), "unresolved"),
        (
            "go",
            _go_failed("p")
            + _go_failed("q")
            + _go_cause("p", "unresolved")
            + _go_cause("q", "other"),
            "other",
        ),
        (
            "go",
            _go_failed("p")
            + _events({"ImportPath": "q", "Action": "build-fail"})
            + _go_cause("p", "unresolved"),
            "other",
        ),
        (
            "go",
            _go_failed("p")
            + _events({"Action": "fail", "Package": "q", "Elapsed": 0, "FailedBuild": "q"})
            + _go_cause("p", "unresolved"),
            "other",
        ),
        (
            "go",
            # A main package's malformed default profile fails before any package compiles: its
            # failure names no package, so no unresolved cause can account for it.
            _events(
                {"ImportPath": "", "Action": "build-output", "Output": "# m/default.pgo\n"},
                {"ImportPath": "", "Action": "build-fail"},
                {"Action": "start", "Package": "m"},
                {"Action": "fail", "Package": "m", "Elapsed": 0},
            )
            + _go_cause("m", "unresolved"),
            "other",
        ),
        (
            "dart",
            _DART_LOAD_FAILURE
            + _events(
                _analyzed(
                    "uri_does_not_exist",
                    "undefined_class",
                    "undefined_function",
                    "undefined_identifier",
                    "undefined_method",
                    "undefined_getter",
                    "undefined_setter",
                    "undefined_prefixed_name",
                )
            ),
            "unresolved",
        ),
        (
            "flutter",
            _DART_LOAD_FAILURE + _events(_analyzed("undefined_identifier", "invalid_assignment")),
            "other",
        ),
        ("dart", _DART_LOAD_FAILURE, "other"),
    ],
    ids=[
        "rust",
        "rust-mismatched",
        "rust-syntax",
        "rust-text",
        "go",
        "go-unresolved",
        "go-one-of-two",
        "go-unbuilt",
        "go-failed",
        "go-profile",
        "dart",
        "flutter-mismatched",
        "dart-unanalyzed",
    ],
)
def test_a_failed_build_says_whether_it_failed_on_unresolved_names(
    toolchain: str, record: str, cause: str
) -> None:
    report = json.loads(
        subprocess.run(
            [
                "jq",
                "-nR",
                "--arg",
                "checkout",
                CHECKOUT,
                REGISTRY["reports"][REGISTRY["toolchains"][toolchain]["tests"]["report"]]["filter"],
            ],
            input=record,
            capture_output=True,
            text=True,
            check=True,
        ).stdout
    )
    assert (report["build"], report.get("build_cause")) == ("failed", cause)
