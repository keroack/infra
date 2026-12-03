# agent-shot — screenshots for an unattended agent

A self-contained CLI that takes a screenshot without a human present. No MCP server, no
harness-specific API, no interactive prompt: it is a plain shell command with `--json`
output and meaningful exit codes, so any agent runtime can drive it.

Copy this directory anywhere. The launcher resolves its own location.

```sh
<skill-dir>/binx/agent-shot capture --json          # Linux / macOS / Git Bash
<skill-dir>\binx\agent-shot.cmd capture --json      # Windows cmd / PowerShell
```

Requires only `python3` >= 3.8 on `PATH`. Everything else is optional and degrades.

(The launcher lives in `binx/`, not `bin/`, because MEGAsync refuses to sync a directory
named `bin`. Both launchers resolve their own location, so this directory can be copied
anywhere.)

---

## Quick start

```sh
S=<skill-dir>/binx/agent-shot

$S probe                                # what works on this machine, and why
$S capture --json                       # the real screen, long edge capped at 1280
$S capture --url http://localhost:5173 --json
$S capture --url http://localhost:5173 --full-page --json
$S capture --url http://localhost:5173 --selector "#root" --json
$S selftest                             # end-to-end proof, one command
```

The output path is the point — **open the returned image with whatever image-reading tool
your harness gives you.** A screenshot nobody looks at is wasted work.

---

## Commands

| Command | Purpose |
|---|---|
| `probe` | Run the full capability matrix, print JSON, cache the winner. |
| `probe --force` / `doctor` | Ignore the cache and re-measure. |
| `capture` | Take a shot. Falls back down the ranked chain automatically. |
| `xvfb -- <cmd>` | Run a GUI command on a private virtual display and capture it (Linux). |
| `monitors` | List connected monitors. |
| `windows` | List capturable windows, with the ids `--window` takes (Windows). |
| `methods` | Describe every known method and its ranking. |
| `clean` | Apply the retention policy now. |
| `selftest` | Prove the whole skill works end to end. |

Add `--json` to any of them.

## `capture` options

**Target** (default is the whole real screen)

| Flag | Meaning |
|---|---|
| `--url URL` | Render in a headless browser instead of capturing the screen. |
| `--full-page` | Whole page, beyond the viewport (`--url` only). |
| `--selector CSS` | Scope to one element (`--url` only). |
| `--viewport WxH` | Browser viewport, default `1280x800`. |
| `--dpr F` | Device pixel ratio, e.g. `2` for retina-density output. |
| `--region X,Y,W,H` | A rectangle of the screen, in virtual-desktop coordinates. |
| `--monitor NAME\|N` | A specific monitor (connector name or index). |
| `--window SPEC` | **Windows:** one window — a title substring, an id from `windows`, or `active`. |
| `--client-only` | With `--window`, drop the title bar and frame. |
| `--x11-display :99` | Capture an X display the agent owns (Linux). |

**Output**

| Flag | Meaning |
|---|---|
| `-o, --out PATH` | Where to write. Default: a managed, auto-pruned capture directory. |
| `--max-dim N` | Cap the long edge, default **1280**. Agents pay per pixel. |
| `--no-downscale` | Keep native resolution. |
| `--format png\|jpeg` | Default `png` — for UI content PNG is usually *smaller* and sharper. |
| `--quality N` | JPEG quality, default 85. |

**Behaviour**

| Flag | Meaning |
|---|---|
| `--delay S` | Settle before capturing (animations, late paints). |
| `--cursor` | Include the mouse pointer. |
| `--timeout S` | Per-method timeout, default 20 s. Nothing is allowed to hang. |
| `--method NAME` | Force one method instead of the ranked chain. |
| `--force-probe` | Re-measure before capturing. |

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. |
| 1 | Usage error. |
| 2 | No capture method available for that target on this machine. |
| 3 | Every method in the chain failed. |
| 4 | A capture was produced but failed validation (black / blank / wrong size). |
| 5 | Timed out. |
| 6 | Unsupported platform. |
| 7 | No usable `python3`. |

On failure with `--json` you get `{"ok": false, "reason": ..., "attempts": [...]}` where each
attempt names the method, its duration, and whether it failed at `capture` or `validation`.

**Fallback applies to broken methods, not to broken targets.** If the URL is unreachable or a
`--selector` matches nothing, the chain stops immediately with `"fatal": true` rather than
letting a weaker method hand you a screenshot of the browser's own "site can't be reached"
page as a success.

---

## Choosing a target

**Prefer a scoped target over a full-screen grab.** A full-screen capture includes everything
the user has open: other applications, notifications, message windows, personal content. It
is the right tool when you genuinely need to know what is on the user's screen, and the wrong
default for checking your own work.

| Goal | Do this | Captures |
|---|---|---|
| How does my web UI look? | `--url` | a browser page the agent owns |
| Did my CSS change land? | `--url --selector ".card"` | one element |
| Whole scrolling page | `--url --full-page` | beyond the viewport |
| A native app I am working on | `--window "My App"` *(Windows)* | just that window |
| What is the user seeing? | no target flag | the real screen |
| One part of the screen | `--region X,Y,W,H` | the real screen, cropped |
| A GUI app in isolation | `xvfb -- <cmd>` *(Linux)* | a private display |

On Windows `--window` is the best of both: it is the real app, it never drags the rest of the
desktop into the frame, and it reads the window even while something covers it — so nothing
has to be raised or focused.

## Capture one window (Windows)

```sh
$S windows                                   # ids, sizes, titles
$S capture --window "Visual Studio Code" --json
$S capture --window active --json
$S capture --window 3277718 --client-only --json
```

Uses `PrintWindow(PW_RENDERFULLCONTENT)`, which reads a window's own pixels rather than the
screen in front of it. Measured consequences: it works on GPU-composited windows (Chromium/
Electron, Windows Terminal, UWP) where the naive `PrintWindow` call returns solid black, and
it captures **occluded** windows correctly.

A `--window` that matches nothing is `"fatal": true` — the chain stops rather than quietly
falling back to photographing the whole desktop. Minimized windows are refused with a message
(`PrintWindow` returns a blank frame for them); `windows` flags those `[m]`, and windows on
another virtual desktop `[c]`.

## Own a display

```sh
$S xvfb --url http://localhost:3000 --settle 6 --json
$S xvfb --geometry 1440x900 --settle 8 -o app.png -- ./my-gui-app --flag
```

**Linux only.** Windows has no nested X server to own; there the equivalent roles are filled
by `--url` (a private, deterministic surface) and `--window` (a real app without the rest of
the desktop). The `xvfb` subcommand exits with that pointer on other platforms.

Starts a private `Xvfb`, runs the command against it, captures, and tears everything down.
Deterministic, invisible to the user, and it works over SSH, in containers and in CI.

It strips `WAYLAND_DISPLAY` and sets `GDK_BACKEND=x11` / `QT_QPA_PLATFORM=xcb` /
`MOZ_ENABLE_WAYLAND=0` for the child — without that a Wayland-capable app silently attaches
to the *real* compositor and the capture comes back black.

If the result is blank, raise `--settle`: the app had not painted yet.

## Validation

Every capture is decoded and checked before it is reported as a success: the file must exist,
decode, be at least the minimum size, match the expected dimensions where those are known, and
not be a single flat colour, >=99.9% one colour, or a black frame. **A capture that fails
validation counts as a failed method** and the chain moves on.

This is not theoretical, and each platform has its own version of it:

- **Linux.** On a GNOME Wayland session an X11 root-window grab returns exit code 0 and a
  well-formed, entirely black 1920x1080 PNG. See `HYPOTHESES.md` H5.
- **Windows.** A process that has not declared per-monitor DPI awareness is told a 3840x2160
  monitor is 2560x1440, and a capture taken on that lie is not a downscale but a **top-left
  crop** — measured pixel-identical to the real screen's top-left corner, silently missing a
  third of the width and height, while looking like a perfectly good screenshot. `agent-shot`
  sets `PER_MONITOR_AWARE_V2` before touching any device context, reports the mode it reached
  in `probe`, and marks the screen method **unavailable** if it could not get there.
  See `HYPOTHESES.md` W1.
- **Windows.** Plain `PrintWindow` returns solid black for every GPU-composited window, so
  `agent-shot` always uses `PW_RENDERFULLCONTENT`. See `HYPOTHESES.md` W5.

Entropy is reported but never a failure condition — a legitimate element capture (a white
card with one line of text) is genuinely low-entropy.

## Retention

Captures written to the default directory are pruned after each shot: newest 40 files, 7 days,
200 MB, whichever binds first. Tune with `--max-files` / `--max-age-days` / `--max-mb`, or run
`agent-shot clean`. Files written to an explicit `-o` path are never touched.

State lives in `$XDG_STATE_HOME/agent-shot` (default `~/.local/state/agent-shot`); override
with `AGENT_SHOT_STATE`. The probe cache is keyed to the display environment and expires after
24 h, so it re-measures itself after a re-login or a display change. On Windows the key also
carries the monitor topology, since there are no `XDG_*` variables to signal one (HYPOTHESES W16).

## Environment overrides

| Variable | Effect |
|---|---|
| `AGENT_SHOT_PYTHON` | Interpreter to run the CLI. |
| `AGENT_SHOT_GI_PYTHON` | Linux: interpreter with PyGObject + GStreamer (the real-screen path). |
| `AGENT_SHOT_STATE` | State directory. |
| `AGENT_SHOT_CAPTURES` | Capture output directory. |

`AGENT_SHOT_GI_PYTHON` matters on Linux because `python3` on `PATH` is often a uv/pyenv build
without `gi`, while `/usr/bin/python3` has it. The CLI discovers this automatically; the
override is an escape hatch. Windows needs no such split — its backend is pure `ctypes`.

State paths follow `XDG_STATE_HOME` on every platform, so on Windows captures land in
`%USERPROFILE%\.local\state\agent-shot\captures` unless `AGENT_SHOT_CAPTURES` says otherwise.

## Platforms

- **Linux** — implemented and measured. On GNOME Wayland the real screen is captured through
  `org.gnome.Mutter.ScreenCast`, deliberately *not* through `org.freedesktop.portal.Screenshot`,
  which is the thing that pops a consent dialog.
- **Windows 11** — implemented and measured. The real screen comes from a GDI `BitBlt` of the
  screen DC under `PER_MONITOR_AWARE_V2`; individual windows come from
  `PrintWindow(PW_RENDERFULLCONTENT)`, which also reads occluded windows. Pure `ctypes` against
  `user32`/`gdi32`/`dwmapi`/`shcore` — no pywin32, no .NET, no `winsdk`, nothing to install.
  Windows.Graphics.Capture and DXGI Desktop Duplication were evaluated and not adopted; see
  `HYPOTHESES.md` W8/W9 for why, and for what would justify revisiting them.
- **macOS** — unimplemented and untested, marked as such. Real-screen capture is TCC-gated and
  therefore not reliably unattended.

## Known limits

**Linux**

- **No window-scoped capture on GNOME Wayland.** The compositor offers `RecordWindow`, but
  window ids cannot be enumerated (`Shell.Introspect.GetWindows` is denied). Use `--region`.
  That is why `--window` is Windows-only.
- The real-screen method needs a live graphical session with a session bus.
- If another application is showing a screenshot consent dialog, GNOME's ScreenCast interface
  is blocked until it is dismissed; `agent-shot` reports a timeout rather than hanging.

**Windows**

- Needs an **interactive desktop session**. A service (Session 0) or a *disconnected* RDP
  session has no composited desktop; `probe` reports the session id and whether it is remote,
  and the `gdi-*` methods go unavailable. `--url` still works, and is what to use in CI.
- **Region coordinates are virtual-desktop coordinates and may be negative.** With a monitor
  left of the primary, the origin on the test machine is `(-1920, 0)`. A staggered layout also
  leaves dead zones inside the bounding box with no display behind them, which capture as
  black. Use `agent-shot monitors` to read each monitor's real `x,y`.
- Minimized windows cannot be captured; UWP windows may capture only partially (prefer
  `--region` for those).
- Protected/DRM and hardware-overlay content may return black. Not reproduced here, and
  recorded as a known risk rather than a measurement; the validator turns it into a reported
  failure rather than a false success.
- `--format jpeg` needs Pillow, since there is no stdlib JPEG encoder and the skill ships no
  third-party dependency. Without it the capture stays PNG — which for UI content is smaller
  anyway.
