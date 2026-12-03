"""macOS dispatch seam — UNIMPLEMENTED AND UNTESTED. Out of scope by design.

Nothing here has been run on a Mac. Treat every line as a hypothesis, not a finding.

The blocking issue for unattended use is TCC: since macOS 10.15, screen capture requires
Screen Recording permission, granted per-binary through a System Settings dialog that a
human must click. That dialog is the macOS analogue of the xdg-desktop-portal consent
dialog and would DISQUALIFY the path under this skill's constraints unless the permission
was granted beforehand out of band (e.g. by an MDM profile), which is not something the
agent can arrange for itself.

Candidates to evaluate if this is ever picked up:
  * ScreenCaptureKit (`SCShareableContent` / `SCScreenshotManager`) — the supported modern
    API; still TCC-gated.
  * `/usr/sbin/screencapture -x` — ships with the OS, no click at capture time, but the
    calling binary still needs Screen Recording permission or it silently produces
    desktop-wallpaper-only or empty output. A textbook silent failure: VALIDATE.
  * CGWindowListCreateImage — deprecated, and returns blank images without TCC consent.

The browser-target methods in cdp.py are platform-neutral and should work on macOS with
no new code, which makes "own a display" the only path here that is plausibly unattended.

If this is ever picked up, `platform_windows.py` is the worked example of filling in a
seam: implement `NAME`, `METHODS`, `probe()`, `run_method(name, opts)` and optionally
`list_monitors()` / `list_windows()`, and run the hypothesis -> experiment -> evidence loop
from inside a Mac before writing a line of the skill. Note especially how the Windows probe
proves the screen is readable with a real 64x64 capture rather than by asking the OS: on
macOS the same discipline is what would catch a TCC-blocked `screencapture` that exits 0.
"""

NAME = "darwin"


def probe(_opts=None):
    return {
        "platform": "darwin",
        "implemented": False,
        "methods": [],
        "note": "macOS is out of scope: untested and unimplemented. Real-screen capture "
        "is TCC-gated (Screen Recording permission) and therefore not reliably "
        "unattended. Browser-target methods from cdp.py should work unchanged.",
    }


def capture(_opts):
    raise NotImplementedError(
        "agent-shot has no macOS backend. This branch is unimplemented and untested."
    )
