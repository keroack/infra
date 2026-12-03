"""Own-a-display: run a GUI command under a private Xvfb and screenshot that.

This is the most robust strategy for agentic frontend work: fully deterministic, no
compositor consent, no physical screen, and it works over SSH, in containers and in CI.
It captures ONLY what the agent put on that display — never the user's real desktop.
"""

import os
import shutil
import signal
import subprocess
import time

from . import x11


def _free_display(start=90, end=160):
    for n in range(start, end):
        if not os.path.exists(f"/tmp/.X11-unix/X{n}"):
            return n
    raise RuntimeError(f"no free X display number in :{start}-:{end}")


def available():
    if not shutil.which("Xvfb"):
        return False, "Xvfb not installed (apt install xvfb)"
    return True, shutil.which("Xvfb")


class Session:
    """Context manager owning an Xvfb server and one child process."""

    def __init__(self, geometry="1280x800", depth=24, dpi=96):
        self.geometry, self.depth, self.dpi = geometry, depth, dpi
        self.num = None
        self.display = None
        self.xvfb = None
        self.child = None

    def __enter__(self):
        ok, why = available()
        if not ok:
            raise RuntimeError(why)
        self.num = _free_display()
        self.display = f":{self.num}"
        self.xvfb = subprocess.Popen(
            [
                "Xvfb",
                self.display,
                "-screen",
                "0",
                f"{self.geometry}x{self.depth}",
                "-dpi",
                str(self.dpi),
                "-nolisten",
                "tcp",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            preexec_fn=os.setsid if hasattr(os, "setsid") else None,
        )
        deadline = time.time() + 15
        while time.time() < deadline:
            if self.xvfb.poll() is not None:
                raise RuntimeError(f"Xvfb exited immediately (rc={self.xvfb.returncode})")
            try:
                ok2, _info = x11.probe(self.display)
                if ok2:
                    return self
            except Exception:
                pass
            time.sleep(0.15)
        raise RuntimeError("Xvfb did not become ready within 15s")

    def env(self):
        e = dict(os.environ)
        e["DISPLAY"] = self.display
        # Without this a Wayland-capable app silently attaches to the REAL compositor
        # instead of our private display, and the capture comes back black.
        e.pop("WAYLAND_DISPLAY", None)
        e.pop("XAUTHORITY", None)
        e["GDK_BACKEND"] = "x11"
        e["QT_QPA_PLATFORM"] = "xcb"
        e["MOZ_ENABLE_WAYLAND"] = "0"
        return e

    def spawn(self, argv):
        self.child = subprocess.Popen(
            argv,
            env=self.env(),
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            preexec_fn=os.setsid if hasattr(os, "setsid") else None,
        )
        return self.child

    def capture(self, out, region=None):
        if region:
            return x11.capture_to_png(out, self.display, *region)
        return x11.capture_to_png(out, self.display)

    def __exit__(self, *exc):
        for proc in (self.child, self.xvfb):
            if proc is None:
                continue
            try:
                if hasattr(os, "killpg"):
                    os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
                else:
                    proc.terminate()
            except Exception:
                try:
                    proc.terminate()
                except Exception:
                    pass
            try:
                proc.wait(timeout=5)
            except Exception:
                try:
                    if hasattr(os, "killpg"):
                        os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
                    else:
                        proc.kill()
                except Exception:
                    pass
        return False


def chrome_argv(url, geometry="1280x800"):
    """A sensible Chrome invocation for an owned X display (real browser, not headless)."""
    from .cdp import find_chrome

    b = find_chrome()
    if not b:
        raise RuntimeError("no chrome/chromium binary found")
    w, h = geometry.lower().split("x")[:2]
    return [
        b,
        "--ozone-platform=x11",
        "--no-sandbox",
        "--no-first-run",
        "--no-default-browser-check",
        "--disable-gpu",
        "--disable-features=Translate",
        "--window-position=0,0",
        f"--window-size={w},{h}",
        f"--app={url}",
    ]
