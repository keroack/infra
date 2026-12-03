"""Linux capture methods, probed and ranked.

Two families, which solve different problems:

  REAL SCREEN   — what a human sitting at the machine can see. May contain unrelated
                  windows, notifications, private content. Requires a live session.
  OWNED DISPLAY — a surface the agent created (headless browser, Xvfb). Deterministic,
                  private, survives SSH and containers, but only shows what the agent put
                  there. This is the right default for frontend work.

Ranking is: non-interactivity (hard gate) -> fidelity -> speed -> dependency footprint.
Every finding here was measured on this machine; see HYPOTHESES.md.
"""

import json
import os
import shutil
import subprocess
import time

from . import cdp, imageio, x11

NAME = "linux"

GI_CANDIDATES = (
    "/usr/bin/python3",
    "python3",
    "/usr/bin/python3.14",
    "/usr/bin/python3.13",
    "/usr/bin/python3.12",
    "/usr/bin/python3.11",
)


def helper_path(name):
    return os.path.join(os.path.dirname(os.path.abspath(__file__)), "helpers", name)


def find_gi_python():
    """The Mutter path needs PyGObject + GStreamer, which the interpreter running
    agent-shot may not have (a uv/pyenv python usually does not). Find one that does."""
    env = os.environ.get("AGENT_SHOT_GI_PYTHON")
    cands = ([env] if env else []) + list(GI_CANDIDATES)
    seen = set()
    for c in cands:
        p = shutil.which(c) if not os.path.isabs(c) else (c if os.path.exists(c) else None)
        if not p or p in seen:
            continue
        seen.add(p)
        try:
            r = subprocess.run(
                [
                    p,
                    "-c",
                    "import gi;gi.require_version('Gst','1.0');"
                    "gi.require_version('Gio','2.0');from gi.repository import Gst,Gio;print('ok')",
                ],
                capture_output=True,
                text=True,
                timeout=20,
            )
            if r.returncode == 0 and "ok" in r.stdout:
                return p
        except Exception:
            continue
    return None


def session_info():
    return {
        "session_type": os.environ.get("XDG_SESSION_TYPE", ""),
        "desktop": os.environ.get("XDG_CURRENT_DESKTOP", ""),
        "wayland_display": os.environ.get("WAYLAND_DISPLAY", ""),
        "display": os.environ.get("DISPLAY", ""),
        "has_dbus": bool(os.environ.get("DBUS_SESSION_BUS_ADDRESS")),
    }


def _run(cmd, timeout, env=None):
    t0 = time.time()
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env)
        return r.returncode, r.stdout, r.stderr, time.time() - t0, False
    except subprocess.TimeoutExpired as exc:
        return 124, exc.stdout or "", exc.stderr or "", time.time() - t0, True


# --------------------------------------------------------------------- methods


def _mutter_available(gi_py):
    if not gi_py:
        return False, "no interpreter with PyGObject + GStreamer"
    if os.environ.get("XDG_SESSION_TYPE") == "tty" and not os.environ.get("WAYLAND_DISPLAY"):
        return False, "no graphical session"
    _rc, out, err, _dt, to = _run(
        [gi_py, helper_path("mutter_capture.py"), "--mode", "list", "--timeout", "10"], timeout=20
    )
    if to:
        return False, "timed out enumerating monitors"
    try:
        data = json.loads(out.strip().splitlines()[-1])
    except Exception:
        return False, (err or out or "no JSON from helper").strip()[:200]
    if not data.get("ok"):
        return False, data.get("reason", "unknown")[:200]
    mons = data.get("monitors", [])
    summary = ", ".join(f"{m['connector']} {m['width']}x{m['height']}" for m in mons)
    return True, f"{len(mons)} monitor(s): {summary}"


def _x11_available():
    disp = os.environ.get("DISPLAY")
    if not disp:
        return False, "DISPLAY unset"
    ok, info = x11.probe(disp)
    if not ok:
        return False, info
    # A rootless Xwayland root window is not a usable capture source: GetImage either
    # errors (BadMatch) or returns an all-black frame. Detect that here, not at capture.
    if os.environ.get("XDG_SESSION_TYPE") == "wayland" or os.environ.get("WAYLAND_DISPLAY"):
        return False, (
            "Xwayland under a Wayland session: root-window grabs return black "
            f"or BadMatch ({info}) — use mutter-screencast for the real screen"
        )
    return True, info


METHODS = [
    {
        "name": "mutter-screencast",
        "rank": 10,
        "family": "real-screen",
        "captures": "the real physical screen",
        "summary": "org.gnome.Mutter.ScreenCast -> PipeWire -> one frame. Bypasses "
        "org.freedesktop.portal.Screenshot, which is what adds the consent dialog.",
        "needs": "GNOME/Mutter session + PyGObject + GStreamer (pipewiresrc)",
        "targets": ["screen", "monitor", "region"],
    },
    {
        "name": "chrome-cdp",
        "rank": 20,
        "family": "owned-display",
        "captures": "a headless browser page the agent controls",
        "summary": "Chrome DevTools Protocol Page.captureScreenshot. Full-page beyond the "
        "viewport, CSS-selector element scoping, deviceScaleFactor control.",
        "needs": "chrome/chromium binary",
        "targets": ["url"],
    },
    {
        "name": "chrome-headless",
        "rank": 30,
        "family": "owned-display",
        "captures": "a headless browser page the agent controls",
        "summary": "chrome --headless --screenshot. Viewport only, but fewer moving parts.",
        "needs": "chrome/chromium binary",
        "targets": ["url"],
    },
    {
        "name": "x11-getimage",
        "rank": 40,
        "family": "both",
        "captures": "a genuine X11 session, or an agent-owned Xvfb display",
        "summary": "Pure-stdlib X11 GetImage on the root window. No Xlib, no ImageMagick. "
        "Unusable against rootless Xwayland (returns black).",
        "needs": "an X server the agent may read (DISPLAY)",
        "targets": ["screen", "region"],
    },
]

METHOD_INDEX = {m["name"]: m for m in METHODS}


def probe(opts=None):
    opts = opts or {}
    gi_py = find_gi_python()
    report = {
        "platform": "linux",
        "implemented": True,
        "session": session_info(),
        "gi_python": gi_py,
        "methods": [],
    }

    mut_ok, mut_info = _mutter_available(gi_py)
    x_ok, x_info = _x11_available()
    br_ok, br_info = cdp.probe()

    avail = {
        "mutter-screencast": (mut_ok, mut_info),
        "chrome-cdp": (br_ok, br_info),
        "chrome-headless": (br_ok, br_info),
        "x11-getimage": (x_ok, x_info),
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
    return report


def list_monitors(gi_py=None, timeout=20):
    gi_py = gi_py or find_gi_python()
    if not gi_py:
        return []
    rc, out, _err, _dt, to = _run(
        [gi_py, helper_path("mutter_capture.py"), "--mode", "list", "--timeout", "10"],
        timeout=timeout,
    )
    if to or rc != 0:
        return []
    try:
        return json.loads(out.strip().splitlines()[-1]).get("monitors", [])
    except Exception:
        return []


# --------------------------------------------------------------------- capture


def run_method(name, o):
    """Execute one method. Returns (ok, detail_dict). Never raises on expected failure."""
    out = o["out"]
    timeout = o["timeout"]

    if name == "mutter-screencast":
        gi_py = o.get("gi_python") or find_gi_python()
        if not gi_py:
            return False, {"error": "no PyGObject+GStreamer interpreter"}
        cmd = [
            gi_py,
            helper_path("mutter_capture.py"),
            "--out",
            out,
            "--timeout",
            str(timeout),
            "--cursor",
            "1" if o.get("cursor") else "0",
            "--format",
            o.get("format", "png"),
            "--quality",
            str(o.get("quality", 85)),
        ]
        if o.get("delay"):
            cmd += ["--delay", str(o["delay"])]
        if o.get("region"):
            cmd += ["--mode", "area", "--region", ",".join(str(v) for v in o["region"])]
        else:
            cmd += ["--mode", "monitor"]
            if o.get("monitor"):
                cmd += ["--connector", o["monitor"]]
            # scale at the source: GStreamer videoscale is free and needs no Pillow
            if o.get("max_dim") and o.get("_native"):
                nw, nh = o["_native"]
                tw, th = imageio.target_size(nw, nh, o["max_dim"])
                if (tw, th) != (nw, nh):
                    cmd += ["--width", str(tw), "--height", str(th)]
        _rc, so, se, dt, to = _run(cmd, timeout=timeout + 5)
        if to:
            return False, {"error": f"timed out after {dt:.1f}s", "timeout": True}
        try:
            data = json.loads((so or "").strip().splitlines()[-1])
        except Exception:
            return False, {"error": (se or so or "no JSON from helper").strip()[:300]}
        if not data.get("ok"):
            return False, {"error": data.get("reason", "unknown")[:300]}
        return True, {"node_id": data.get("node_id")}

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
            # the target itself is wrong; no other method can rescue it
            return False, {"error": str(exc)[:300], "fatal": True}
        except Exception as exc:
            return False, {"error": f"{type(exc).__name__}: {str(exc)[:300]}"}
        return True, {}

    if name == "x11-getimage":
        if o.get("url"):
            return False, {"error": "x11-getimage cannot take a URL target"}
        try:
            if o.get("delay"):
                time.sleep(min(o["delay"], timeout))
            reg = o.get("region")
            if reg:
                x11.capture_to_png(out, o.get("x11_display"), reg[0], reg[1], reg[2], reg[3])
            else:
                x11.capture_to_png(out, o.get("x11_display"))
        except Exception as exc:
            return False, {"error": f"{type(exc).__name__}: {str(exc)[:300]}"}
        return True, {}

    return False, {"error": f"unknown method: {name}"}
