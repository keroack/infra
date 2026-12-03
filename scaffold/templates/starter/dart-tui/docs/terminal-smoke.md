# Terminal lifecycle smoke protocol

This protocol is the release evidence for terminal behavior that native
compilation and injected tests cannot prove. Generating the project does not
execute these checks. Record every row as `not run` until a maintainer performs
it on a selected host and terminal. This project selects `__PROJECT_PLATFORMS__`.
Apply the host-specific instructions below only to those selected platforms.

## Evidence record

Record the operating-system version, terminal application and version, shell,
Dart SDK output, executable SHA-256, date, and operator. Run the Windows cases
in Windows Terminal and a Console Host window. Run the Unix cases in at least
one representative terminal on macOS and Linux.

Use one row per host and scenario:

| Host and terminal | Scenario | Before mode | During observation |    Exit | After mode | Cursor, screen, and prompt | Result    |
| ----------------- | -------- | ----------- | ------------------ | ------: | ---------- | -------------------------- | --------- |
| Not recorded      | Not run  | Not run     | Not run            | Not run | Not run    | Not run                    | `not run` |

For every interactive scenario, the exact after-mode value must equal the
before-mode value. The cursor must be visible, the original screen must return,
and the ordinary shell prompt must begin on a fresh line. Type and edit a short
command after the application exits; characters must echo, Backspace must edit
the line, and Enter must submit it normally.

## Build the probes

Resolve the locked graph and compile both the application and the injected
runtime-failure probe:

```bash
dart pub get --enforce-lockfile
mkdir -p build
dart compile exe bin/__PACKAGE_NAME__.dart -o build/__PACKAGE_NAME__
dart compile exe test/support/runtime_failure_driver.dart \
  -o build/__PACKAGE_NAME__-runtime-failure
```

On Windows, use `.exe` suffixes for the two output paths. Run the executables
directly rather than through `dart run` so the recorded exit status belongs to
the compiled application.

## Capture exact terminal modes

### Windows

Open PowerShell in the terminal under test and define an exact console input
mode probe. This is external smoke instrumentation, not an application
dependency. Dart's [`Stdin.echoMode`](https://api.dart.dev/dart-io/Stdin/echoMode.html)
contract requires line mode before enabling echo. This application owns the
snapshot and restoration boundary around its terminal program:

```powershell
Add-Type @'
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;

public static class ConsoleInputModeProbe
{
    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern IntPtr GetStdHandle(int handle);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool GetConsoleMode(IntPtr handle, out uint mode);

    public static string Read()
    {
        uint mode;
        if (!GetConsoleMode(GetStdHandle(-10), out mode))
        {
            throw new Win32Exception(Marshal.GetLastWin32Error());
        }
        return $"0x{mode:X8}";
    }
}
'@

$beforeMode = [ConsoleInputModeProbe]::Read()
& .\build\__PACKAGE_NAME__.exe
$scenarioExit = $LASTEXITCODE
$afterMode = [ConsoleInputModeProbe]::Read()
[pscustomobject]@{
    Before = $beforeMode
    Exit = $scenarioExit
    After = $afterMode
    Restored = $beforeMode -ceq $afterMode
}
```

Repeat the four assignments and result object around every scenario. Record the
full hexadecimal value without masking flags. The relevant input bits are
processed `0x0001`, line `0x0002`, echo `0x0004`, window `0x0008`, mouse
`0x0010`, insert `0x0020`, quick edit `0x0040`, extended `0x0080`, and virtual
terminal input `0x0200`. The before and after values must match exactly,
including flags not listed here.

### macOS and Linux

Run each scenario between exact `stty` snapshots from the controlling terminal:

```bash
before_mode="$(stty -g < /dev/tty)"
./build/__PACKAGE_NAME__
scenario_exit=$?
after_mode="$(stty -g < /dev/tty)"
printf 'before=%s\nexit=%s\nafter=%s\n' \
  "$before_mode" "$scenario_exit" "$after_mode"
test "$before_mode" = "$after_mode"
```

Do not substitute `stty -a` for the equality check. Preserve the exact `stty -g`
strings in the evidence record.

## Interactive scenarios

Run each scenario from a fresh ordinary prompt and capture the modes around it.

| Scenario        | Action and during-run observation                                                                                                                                                                    | Expected exit |
| --------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------: |
| Resize tiers    | Resize through `30 x 24`, `50 x 24`, `90 x 24`, and `90 x 4`. Confirm the displayed dimensions update and the narrow, medium, wide, and short-height layouts remain readable and bounded. Press `Q`. |           `0` |
| Normal quit     | Change and reset the counter, then press `Q`.                                                                                                                                                        |           `0` |
| Raw Ctrl+C      | Press `Ctrl+C` while the application owns raw input. It must cancel without a shell traceback or forced console termination.                                                                         |         `130` |
| Runtime failure | Run the runtime-failure probe and press any key. Confirm `injected runtime failure` is reported.                                                                                                     |           `1` |

During each run, confirm the application enters the alternate screen and hides
the cursor. After each run, confirm it exits the alternate screen, shows the
cursor, restores the preceding screen contents, and leaves one normal prompt on
a fresh line.

## Unix signal scenarios

Run these only on macOS and Linux. In terminal A, capture `before_mode`, create a
PID file, and replace a foreground subshell with the application:

```bash
before_mode="$(stty -g < /dev/tty)"
pid_file="$(mktemp)"
printf 'PID file: %s\n' "$pid_file"
(
  printf '%s\n' "$BASHPID" > "$pid_file"
  exec ./build/__PACKAGE_NAME__
)
scenario_exit=$?
after_mode="$(stty -g < /dev/tty)"
printf 'before=%s\nexit=%s\nafter=%s\n' \
  "$before_mode" "$scenario_exit" "$after_mode"
test "$before_mode" = "$after_mode"
rm -f -- "$pid_file"
```

While the application is foregrounded, use the printed PID-file path in
terminal B. Run one signal per fresh application launch:

```bash
kill -HUP "$(cat -- /path/printed/by/terminal-a)"
kill -INT "$(cat -- /path/printed/by/terminal-a)"
kill -TERM "$(cat -- /path/printed/by/terminal-a)"
```

`SIGHUP` must return `129`, `SIGINT` must return `130`, and `SIGTERM` must return
`143`. Apply the same cursor, alternate-screen, exact-mode, and prompt checks as
the interactive scenarios.

## Noninteractive exit statuses

Verify the remaining command-line statuses without counting them as terminal
lifecycle evidence:

| Command                                                             | Expected exit |
| ------------------------------------------------------------------- | ------------: |
| Compiled application with `--help`                                  |           `0` |
| Compiled application with `unexpected`                              |          `64` |
| Invocation with stdin redirected from a regular file or null device |          `64` |

The complete status contract is `0` for help or normal quit, `64` for usage,
platform, or TTY rejection, `129` for `SIGHUP`, `130` for raw Ctrl+C or
`SIGINT`, `143` for `SIGTERM`, and `1` for runtime or teardown failure.

## Completion rule

Do not mark a host complete if an exit code differs, an exact input-mode value
changes, the cursor remains hidden, the alternate screen remains active, prior
screen contents are lost, or the prompt/line editor behaves abnormally. Retain
the failed observation and diagnose it before repeating the scenario.
