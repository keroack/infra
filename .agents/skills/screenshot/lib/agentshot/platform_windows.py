"""Windows 11 capture methods, probed and ranked.

Two families, which solve different problems:

  REAL SCREEN   -- what a human sitting at the machine can see. May contain
                   unrelated windows, notifications, private content. Needs a live
                   interactive session (Session 0 / a headless service cannot).
  OWNED DISPLAY -- a surface the agent created (headless browser). Deterministic,
                   private, survives RDP-disconnect and CI, but only shows what the
                   agent put there. This is the right default for frontend work.

Windows offers one thing GNOME/Wayland could not: reliable per-WINDOW capture.
`gdi-window` reads a specific window's pixels even while it is fully occluded by
another window, so an agent can inspect the app it is developing without dragging
the user's private desktop into the frame. Prefer it over `gdi-screen`.

Every finding here was measured on this machine; see HYPOTHESES.md (W1-W16).
"""

import os
import time

from . import cdp
from .temporary import temporary_root

NAME = "windows"


def _win32():
    from . import win32

    return win32


def session_info():
    """What kind of session this is. A capture needs an interactive desktop; an
    agent running as a service (Session 0) or over a disconnected RDP session has
    no composited screen to read."""
    info = {
        "platform_release": None,
        "session_name": os.environ.get("SESSIONNAME", ""),
        "is_remote": False,
        "session_id": None,
        "dpi_mode": None,
    }
    try:
        import platform as _p

        info["platform_release"] = f"{_p.system()} {_p.version()}"
    except Exception:
        pass
    try:
        import ctypes
        from ctypes import wintypes

        k32 = ctypes.WinDLL("kernel32", use_last_error=True)
        u32 = ctypes.WinDLL("user32", use_last_error=True)
        pid = k32.GetCurrentProcessId()
        sid = wintypes.DWORD()
        k32.ProcessIdToSessionId.argtypes = [wintypes.DWORD, ctypes.POINTER(wintypes.DWORD)]
        if k32.ProcessIdToSessionId(pid, ctypes.byref(sid)):
            info["session_id"] = int(sid.value)
        u32.GetSystemMetrics.restype = ctypes.c_int
        u32.GetSystemMetrics.argtypes = [ctypes.c_int]
        info["is_remote"] = bool(u32.GetSystemMetrics(0x1000))  # SM_REMOTESESSION
    except Exception:
        pass
    try:
        info["dpi_mode"] = _win32().dpi_mode()
    except Exception:
        pass
    return info


# --------------------------------------------------------------------- probes


def _screen_available():
    """Can we actually read the screen? Proven by a tiny real capture, not by
    asking the OS -- Session 0 and disconnected RDP both fail only at blit time."""
    try:
        w32 = _win32()
    except Exception as exc:
        return False, f"win32 layer unavailable: {exc}"
    try:
        vx, vy, vw, vh = w32.virtual_rect()
        if vw <= 0 or vh <= 0:
            return False, f"virtual screen is {vw}x{vh}: no usable desktop"
        mons = w32.list_monitors()
        if not mons:
            return False, "no monitors enumerated (headless or Session 0 session)"
        import tempfile

        fd, tmp = tempfile.mkstemp(suffix=".png", prefix="screenshot-probe.", dir=temporary_root())
        os.close(fd)
        try:
            w32.capture_screen(tmp, region=(vx, vy, min(64, vw), min(64, vh)))
            from . import imageio

            v = imageio.validate(tmp, min_w=8, min_h=8)
        finally:
            try:
                os.remove(tmp)
            except OSError:
                pass
        dpi = w32.dpi_mode()
        summary = ", ".join(
            f"{m['connector']} {m['width']}x{m['height']}@{m['scale'] or '?'}x" for m in mons
        )
        note = f"{len(mons)} monitor(s): {summary}; virtual {vw}x{vh} at ({vx},{vy}); dpi={dpi}"
        if dpi in (None, "unaware"):
            return False, (
                "process is DPI-unaware; captures would be a silent top-left "
                "CROP of the real screen. " + note
            )
        # A 64x64 corner may legitimately be one flat colour, so only hard errors count.
        if (
            not v["ok"]
            and v["reason"] not in (None,)
            and "uniform" not in (v["reason"] or "")
            and "near-blank" not in (v["reason"] or "")
            and "black" not in (v["reason"] or "")
        ):
            return False, "probe capture failed validation: {}".format(v["reason"])
        return True, note
    except Exception as exc:
        return False, f"{type(exc).__name__}: {str(exc)[:200]}"


def _window_available():
    try:
        w32 = _win32()
        wins = w32.list_windows()
    except Exception as exc:
        return False, f"{type(exc).__name__}: {str(exc)[:200]}"
    if not wins:
        return False, "no top-level windows found"
    return True, (
        f"{len(wins)} capturable window(s); PrintWindow(PW_RENDERFULLCONTENT) reads "
        "occluded windows"
    )


METHODS = [
    {
        "name": "gdi-window",
        "rank": 10,
        "family": "real-window",
        "captures": "one window, even when occluded",
        "summary": "PrintWindow(PW_RENDERFULLCONTENT). Reads a specific window's "
        "pixels without raising or focusing it, and works on GPU-composited "
        "windows (Chromium/Electron, Windows Terminal, UWP) where plain "
        "PrintWindow returns pure black. Keeps the rest of the desktop out "
        "of the frame.",
        "needs": "an interactive desktop session",
        "targets": ["window"],
    },
    {
        "name": "gdi-screen",
        "rank": 20,
        "family": "real-screen",
        "captures": "the real physical screen",
        "summary": "BitBlt from the screen DC with CAPTUREBLT, under "
        "PER_MONITOR_AWARE_V2 so the frame is true physical pixels. "
        "Whole virtual desktop, one monitor, or a region; HALFTONE "
        "StretchBlt downscales at the source.",
        "needs": "an interactive desktop session",
        "targets": ["screen", "monitor", "region"],
    },
    {
        "name": "chrome-cdp",
        "rank": 30,
        "family": "owned-display",
        "captures": "a headless browser page the agent controls",
        "summary": "Chrome DevTools Protocol Page.captureScreenshot. Full-page beyond "
        "the viewport, CSS-selector element scoping, deviceScaleFactor control.",
        "needs": "a Chrome, Chromium or Edge binary",
        "targets": ["url"],
    },
    {
        "name": "chrome-headless",
        "rank": 40,
        "family": "owned-display",
        "captures": "a headless browser page the agent controls",
        "summary": "chrome --headless --screenshot. Viewport only, but fewer moving parts.",
        "needs": "a Chrome, Chromium or Edge binary",
        "targets": ["url"],
    },
]

METHOD_INDEX = {m["name"]: m for m in METHODS}


def probe(opts=None):
    report = {"platform": "windows", "implemented": True, "session": session_info(), "methods": []}
    scr_ok, scr_info = _screen_available()
    win_ok, win_info = _window_available()
    br_ok, br_info = cdp.probe()

    avail = {
        "gdi-window": (scr_ok and win_ok, win_info if scr_ok else scr_info),
        "gdi-screen": (scr_ok, scr_info),
        "chrome-cdp": (br_ok, br_info),
        "chrome-headless": (br_ok, br_info),
    }
    for m in METHODS:
        ok, info = avail[m["name"]]
        entry = dict(m)
        entry["available"] = bool(ok)
        entry["verdict"] = "noninteractive-ok" if ok else "unavailable"
        entry["detail"] = info
        report["methods"].append(entry)

    report["methods"].sort(key=lambda e: (not e["available"], e["rank"]))
    report["available"] = [m["name"] for m in report["methods"] if m["available"]]
    report["default_screen_method"] = next(
        (m["name"] for m in report["methods"] if m["available"] and "screen" in m["targets"]), None
    )
    report["default_url_method"] = next(
        (m["name"] for m in report["methods"] if m["available"] and "url" in m["targets"]), None
    )
    report["default_window_method"] = next(
        (m["name"] for m in report["methods"] if m["available"] and "window" in m["targets"]), None
    )
    return report


def list_monitors():
    try:
        return _win32().list_monitors()
    except Exception:
        return []


def list_windows(all_windows=False):
    try:
        return _win32().list_windows(all_windows=all_windows)
    except Exception:
        return []


# --------------------------------------------------------------------- capture


def run_method(name, o):
    """Execute one method. Returns (ok, detail_dict). Never raises on expected failure."""
    out = o["out"]
    timeout = o["timeout"]

    if name in ("gdi-screen", "gdi-window"):
        try:
            w32 = _win32()
        except Exception as exc:
            return False, {"error": f"win32 layer unavailable: {exc}"}
        if o.get("url"):
            return False, {"error": f"{name} cannot take a URL target"}
        if o.get("delay"):
            time.sleep(min(o["delay"], timeout))
        try:
            if name == "gdi-window":
                hwnd, hit, err = w32.find_window(o.get("window"))
                if err:
                    # a bad window spec is a bad TARGET, not a bad method: no other
                    # method can rescue it, so stop the chain instead of silently
                    # falling back to a full-screen grab of the user's desktop
                    return False, {"error": err, "fatal": True}
                info = w32.capture_window(
                    out, hwnd, max_dim=o.get("max_dim"), client_only=o.get("client_only", False)
                )
                info["window"] = {
                    "id": hwnd,
                    "title": (hit or {}).get("title"),
                    "class": (hit or {}).get("class"),
                    "pid": (hit or {}).get("pid"),
                }
            else:
                info = w32.capture_screen(
                    out,
                    region=o.get("region"),
                    monitor=o.get("monitor"),
                    max_dim=o.get("max_dim"),
                    cursor=o.get("cursor", False),
                )
        except ValueError as exc:
            return False, {"error": str(exc)[:300], "fatal": True}
        except Exception as exc:
            return False, {"error": f"{type(exc).__name__}: {str(exc)[:300]}"}
        # The capture allocated the bitmap itself, so these dimensions are what the
        # file must contain. Handing them back lets the CLI reject a wrong-size frame.
        return True, {"expect": [info["width"], info["height"]], "capture": info}

    if name in ("chrome-cdp", "chrome-headless"):
        url = o.get("url")
        if not url:
            return False, {"error": "this method needs --url"}
        vw, vh = o.get("viewport", (1280, 800))
        try:
            if name == "chrome-cdp":
                cdp.capture(
                    url,
                    out,
                    width=vw,
                    height=vh,
                    full_page=o.get("full_page", False),
                    selector=o.get("selector"),
                    dpr=o.get("dpr", 1.0),
                    settle=o.get("delay", 0.3) or 0.3,
                    fmt=o.get("format", "png"),
                    quality=o.get("quality", 85),
                    timeout=timeout,
                )
            else:
                if o.get("full_page") or o.get("selector"):
                    return False, {
                        "error": "chrome-headless supports neither --full-page "
                        "nor --selector; use chrome-cdp"
                    }
                cdp.screenshot_simple(
                    url,
                    out,
                    width=vw,
                    height=vh,
                    timeout=timeout,
                    settle_ms=int((o.get("delay") or 1.5) * 1000),
                )
        except cdp.TargetError as exc:
            return False, {"error": str(exc)[:300], "fatal": True}
        except Exception as exc:
            return False, {"error": f"{type(exc).__name__}: {str(exc)[:300]}"}
        return True, {}

    return False, {"error": f"unknown method: {name}"}
