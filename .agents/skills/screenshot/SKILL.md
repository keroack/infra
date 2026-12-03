---
name: screenshot
description: >-
  Take a screenshot without a human present, and read it back. Use this whenever you need
  to SEE something rather than infer it: checking how a UI actually renders during frontend
  work, verifying a visual change you just made, capturing a page at a URL (whole page or one
  CSS-selected element), grabbing a single application window (even when it is covered by
  another window), inspecting the user's real screen to see what an app or dialog is doing,
  or running a GUI app under a private virtual display. Works unattended -- it never opens a
  consent dialog, never needs sudo, and never blocks waiting for a click. Also use it when a
  capture you took some other way came back black, blank or the wrong size. Not for a running
  Flutter widget tree (`flutter-visual-inspection`) and not for Chrome DevTools MCP.
---

# Screenshot

All the logic is in one self-contained CLI. Call it as a plain shell command:

```sh
.agents/skills/screenshot/binx/agent-shot capture --json            # Linux / macOS / Git Bash
.agents\skills\screenshot\binx\agent-shot.cmd capture --json        # Windows cmd / PowerShell
```

The launchers resolve their own path; nothing to install.

## The things you will actually do

```sh
S=.agents/skills/screenshot/binx/agent-shot

$S capture --json                       # the real screen, downscaled to a long edge of 1280
$S capture --url http://localhost:3000 --json                     # a page, headless browser
$S capture --url http://localhost:3000 --selector "#app" --json   # just one element
$S capture --window "My App" --json     # one window, Windows only
```

Then **read the returned `path` with your image-reading tool** — the capture is only useful
once you look at it.

## Which target to pick

| You want | Use |
|---|---|
| How my web UI renders | `--url` (add `--full-page` or `--selector`) |
| A native app I am working on | `--window "title"` *(Windows)* |
| What is on the user's actual screen | no target flag (real screen) |
| Part of the screen | `--region X,Y,W,H` |
| A GUI app, isolated from the desktop | `agent-shot xvfb -- <command>` *(Linux)* |

**Prefer `--url`, `--window` and `--region` over a full-screen grab.** A full-screen capture
shows everything the user has open — other applications, notifications, personal content.
Scope to the target unless you specifically need the whole desktop.

On Windows, `--window` reads the window's own pixels, so it works even when the window is
**covered by another window** — nothing has to be raised or focused, and the rest of the
desktop stays out of the frame. Run `$S windows` to list ids and titles.

## Reading the result

`--json` gives you `method`, absolute `path`, `width`, `height`, `bytes`, `duration_s` and a
`validation` block. Exit codes: `0` ok, `2` no method available, `3` capture failed,
`4` the image failed validation, `5` timed out, `6` unsupported platform.

Every capture is validated before it is called a success: a file that is all-black, blank or
the wrong size is treated as a **failed method**, not a result. If a capture succeeds, the
pixels are real.

A bad *target* (an unreachable URL, a `--selector` or `--window` that matches nothing) returns
`"fatal": true` and stops — it will never quietly fall back to handing you a picture of the
user's desktop or of the browser's own error page.

## Useful flags

`--max-dim N` long edge, default 1280 (you pay for pixels) · `--no-downscale` ·
`--format jpeg` (PNG is default and usually *smaller* for UI) · `--delay S` settle ·
`--monitor eDP-1|DISPLAY2|N` · `--full-page` · `--dpr 2` · `--client-only` (with `--window`) ·
`--method NAME` to force one · `--timeout S` per method.

## When something goes wrong

```sh
$S probe            # the capability matrix for this machine, cached
$S probe --force    # re-measure (after a login/display change)
$S windows          # what --window can target (Windows)
$S monitors         # each monitor, with the x,y that --region needs
$S selftest         # one command, proves the whole thing end to end
```

`probe` tells you which methods are available and why the others are not.

## Limits worth knowing

- **No window-scoped capture on GNOME Wayland** — window ids are not obtainable there, so
  `--window` is Windows-only. On Linux use `--region`, or capture the app as a `--url`.
- **`--region` uses virtual-desktop coordinates, which can be negative** on multi-monitor
  setups, and a staggered layout leaves dead zones that capture as black. `$S monitors` gives
  you each monitor's real origin.
- The real-screen methods need a live interactive session. Over SSH, in a container, in CI, or
  from a Windows service, use `--url` — it works everywhere.
- Windows: minimized windows cannot be captured; `--format jpeg` needs Pillow, otherwise the
  capture stays PNG.
- macOS is unimplemented and untested.

Full flag and method details are in `USAGE.md` next to this file. Open
`HYPOTHESES.md` only when changing capture backends.
