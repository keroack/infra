import errno
import fcntl
import os
import select
import signal
import struct
import sys
import termios
import time
from typing import Never

OUTPUT_DIAGNOSTIC_LIMIT = 4096


def render_pty_output(output: bytearray) -> str:
    value = bytes(output)
    if len(value) <= OUTPUT_DIAGNOSTIC_LIMIT:
        return repr(value)
    edge = OUTPUT_DIAGNOSTIC_LIMIT // 2
    omitted = len(value) - OUTPUT_DIAGNOSTIC_LIMIT
    return f"{value[:edge]!r} <{omitted} bytes omitted> {value[-edge:]!r}"


def scenario_failure(
    *,
    name: str,
    phase: str,
    message: str,
    expected_exit_code: int,
    output: bytearray,
    raw_wait_status: int | None = None,
    actual_exit_code: int | None = None,
    before: object = "not captured",
    raw: object = "not captured",
    after: object = "not captured",
) -> RuntimeError:
    return RuntimeError(
        "\n".join(
            (
                f"PTY scenario {name!r} failed during {phase}: {message}",
                "exit status: "
                f"expected={expected_exit_code}, raw_wait_status={raw_wait_status!r}, "
                f"decoded_exit_code={actual_exit_code!r}",
                f"termios before: {before!r}",
                f"termios raw: {raw!r}",
                f"termios after: {after!r}",
                f"PTY output ({len(output)} bytes): {render_pty_output(output)}",
            )
        )
    )


def set_window_size(descriptor: int, width: int, height: int) -> None:
    value = struct.pack("HHHH", height, width, 0, 0)
    fcntl.ioctl(descriptor, termios.TIOCSWINSZ, value)


def read_available(descriptor: int, output: bytearray, timeout: float) -> None:
    ready, _, _ = select.select([descriptor], [], [], timeout)
    while ready:
        try:
            chunk = os.read(descriptor, 65536)
        except OSError as error:
            if error.errno == errno.EIO:
                return
            raise
        if not chunk:
            return
        output.extend(chunk)
        ready, _, _ = select.select([descriptor], [], [], 0)


def wait_for_output(descriptor: int, output: bytearray, expected: bytes, timeout: float) -> None:
    deadline = time.monotonic() + timeout
    while expected not in output:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise RuntimeError(f"timed out waiting for {expected!r}")
        read_available(descriptor, output, min(remaining, 0.1))


def wait_for_exit(
    process_id: int, descriptor: int, output: bytearray, timeout: float
) -> tuple[int, int]:
    deadline = time.monotonic() + timeout
    while True:
        read_available(descriptor, output, 0.05)
        completed, status = os.waitpid(process_id, os.WNOHANG)
        if completed == process_id:
            for _ in range(4):
                read_available(descriptor, output, 0.02)
            return status, os.waitstatus_to_exitcode(status)
        if time.monotonic() >= deadline:
            raise RuntimeError("timed out waiting for the terminal application to exit")


def run_scenario(
    executable: str,
    title: str,
    name: str,
    expected_exit_code: int,
    trigger: str,
    expected_output: bytes | None = None,
) -> None:
    master, slave = os.openpty()
    before = termios.tcgetattr(master)
    expects_isig = trigger != "ctrl-c"
    if not expects_isig:
        before[3] &= ~termios.ISIG
        termios.tcsetattr(master, termios.TCSANOW, before)
        before = termios.tcgetattr(master)
    set_window_size(master, 80, 24)
    process_id = os.fork()
    if process_id == 0:
        try:
            os.setsid()
            fcntl.ioctl(slave, termios.TIOCSCTTY, 0)
            os.dup2(slave, 0)
            os.dup2(slave, 1)
            os.dup2(slave, 2)
            if master > 2:
                os.close(master)
            if slave > 2:
                os.close(slave)
            os.environ["TERM"] = "xterm-256color"
            os.execv(executable, [executable])
        except OSError:
            os._exit(127)

    output = bytearray()
    reaped = False
    raw: object = "not captured"
    after: object = "not captured"
    raw_wait_status: int | None = None
    actual_exit_code: int | None = None

    def fail(phase: str, message: str, cause: Exception | None = None) -> Never:
        error = scenario_failure(
            name=name,
            phase=phase,
            message=message,
            expected_exit_code=expected_exit_code,
            output=output,
            raw_wait_status=raw_wait_status,
            actual_exit_code=actual_exit_code,
            before=before,
            raw=raw,
            after=after,
        )
        if cause is not None:
            raise error from cause
        raise error

    try:
        os.set_blocking(master, False)
        try:
            wait_for_output(master, output, title.encode("utf-8"), 15)
        except RuntimeError as error:
            fail("wait-for-application-output", str(error), error)
        raw = termios.tcgetattr(master)
        local_flags = raw[3]
        if local_flags & termios.ICANON or local_flags & termios.ECHO:
            fail("verify-raw-termios", "application did not enter raw terminal mode")
        isig_enabled = bool(local_flags & termios.ISIG)
        if isig_enabled != expects_isig:
            fail("verify-raw-termios", f"unexpected ISIG state {isig_enabled!r}")

        try:
            if trigger == "resize":
                set_window_size(master, 101, 37)
                os.kill(process_id, signal.SIGWINCH)
                wait_for_output(master, output, b"Terminal: 101 x 37", 5)
                os.write(master, b"q")
            elif trigger == "ctrl-c":
                os.write(master, b"\x03")
            elif trigger == "sigint":
                os.kill(process_id, signal.SIGINT)
            elif trigger == "sighup":
                os.kill(process_id, signal.SIGHUP)
            elif trigger == "sigterm":
                os.kill(process_id, signal.SIGTERM)
            elif trigger == "runtime-failure":
                os.write(master, b"x")
            else:
                raise ValueError(f"unsupported trigger: {trigger}")
        except (OSError, RuntimeError, ValueError) as error:
            fail(f"trigger-{trigger}", str(error), error)

        try:
            raw_wait_status, actual_exit_code = wait_for_exit(process_id, master, output, 10)
        except RuntimeError as error:
            fail("wait-for-exit", str(error), error)
        reaped = True
        if actual_exit_code != expected_exit_code:
            fail("verify-exit", f"exited {actual_exit_code}, expected {expected_exit_code}")
        try:
            after = termios.tcgetattr(master)
        except OSError as error:
            after = f"error={error!r}"
            fail("capture-after-termios", str(error), error)
        if after != before:
            fail("verify-restored-termios", "application did not restore terminal attributes")
        if expected_output is not None and expected_output not in output:
            fail("verify-expected-output", f"omitted {expected_output!r}")
        for sequence in (b"\x1b[?1049h", b"\x1b[?25l", b"\x1b[?1049l", b"\x1b[?25h"):
            if sequence not in output:
                fail("verify-terminal-sequences", f"omitted terminal sequence {sequence!r}")
    finally:
        if not reaped:
            completed, _ = os.waitpid(process_id, os.WNOHANG)
            if completed == 0:
                os.kill(process_id, signal.SIGKILL)
                os.waitpid(process_id, 0)
        os.close(master)
        os.close(slave)


def main() -> int:
    if len(sys.argv) != 4:
        raise ValueError("expected application executable, failure executable, and project title")
    executable = os.path.abspath(sys.argv[1])
    failure_executable = os.path.abspath(sys.argv[2])
    for path in (executable, failure_executable):
        if not os.path.isfile(path):
            raise ValueError(f"executable does not exist: {path}")
    title = sys.argv[3]
    run_scenario(executable, title, "resize-and-quit", 0, "resize")
    run_scenario(executable, title, "raw-ctrl-c", 130, "ctrl-c")
    run_scenario(executable, title, "sigint", 130, "sigint")
    run_scenario(executable, title, "sighup", 129, "sighup")
    run_scenario(executable, title, "sigterm", 143, "sigterm")
    run_scenario(
        failure_executable,
        title,
        "runtime-failure",
        1,
        "runtime-failure",
        b"injected runtime failure",
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
