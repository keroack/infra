"""agent-shot command line. Machine-readable by design: --json everywhere, meaningful
exit codes, and every capture validated before it is reported as a success."""

import argparse
import json
import os
import platform as _platform
import sys
import time

from . import imageio, state

EXIT_OK = 0
EXIT_USAGE = 1
EXIT_NO_METHOD = 2
EXIT_CAPTURE_FAILED = 3
EXIT_INVALID_IMAGE = 4
EXIT_TIMEOUT = 5
EXIT_UNSUPPORTED_PLATFORM = 6

DEFAULT_MAX_DIM = 1280


def get_platform():
    sysname = _platform.system().lower()
    if sysname == "linux":
        from . import platform_linux

        return platform_linux
    if sysname == "windows":
        from . import platform_windows

        return platform_windows
    if sysname == "darwin":
        from . import platform_darwin

        return platform_darwin
    return None


def emit(obj, as_json, human=None):
    if as_json:
        print(json.dumps(obj, indent=2, sort_keys=False))
    elif human:
        human(obj)
    return obj


def die(reason, code, as_json, **extra):
    obj = {"ok": False, "reason": reason, "exit_code": code}
    obj.update(extra)
    if as_json:
        print(json.dumps(obj, indent=2))
    else:
        print(f"agent-shot: {reason}", file=sys.stderr)
    sys.exit(code)


# ------------------------------------------------------------------- probe


def do_probe(args):
    plat = get_platform()
    if plat is None:
        die(f"unsupported platform: {_platform.system()}", EXIT_UNSUPPORTED_PLATFORM, args.json)
    cached = None if args.force else state.load_probe(ttl=args.ttl)
    if cached:
        cached["cached"] = True
        report = cached
    else:
        t0 = time.time()
        report = plat.probe()
        report["probe_duration_s"] = round(time.time() - t0, 3)
        report = state.save_probe(report)
        report["cached"] = False

    def human(r):
        status = "implemented" if r.get("implemented") else "STUB"
        print(f"platform : {r['platform']} ({status})")
        if r.get("note"):
            print("note     : {}".format(r["note"]))
        sess = r.get("session") or {}
        if sess:
            if r.get("platform") == "windows":
                print(
                    "session  : id={} remote={} dpi={}".format(
                        sess.get("session_id"), sess.get("is_remote"), sess.get("dpi_mode")
                    )
                )
            else:
                print(
                    "session  : type={} desktop={} wayland={} display={}".format(
                        sess.get("session_type"),
                        sess.get("desktop"),
                        sess.get("wayland_display") or "-",
                        sess.get("display") or "-",
                    )
                )
        if r.get("gi_python"):
            print("gi python: {}".format(r["gi_python"]))
        print("cached   : {}".format(r.get("cached", False)))
        print()
        for m in r.get("methods", []):
            flag = "OK   " if m["available"] else "  -  "
            print(f"[{flag}] {m['name']:<20} {m['family']:<14} {m['captures']}")
            print("       {}".format(m["detail"]))
        print()
        print("default for screen : %s" % (r.get("default_screen_method") or "NONE"))
        print("default for --url  : %s" % (r.get("default_url_method") or "NONE"))

    emit(report, args.json, human)
    return EXIT_OK if report.get("available") else EXIT_NO_METHOD


def do_methods(args):
    plat = get_platform()
    if plat is None:
        die("unsupported platform", EXIT_UNSUPPORTED_PLATFORM, args.json)
    methods = getattr(plat, "METHODS", [])
    emit(
        {"ok": True, "platform": plat.NAME, "methods": methods},
        args.json,
        lambda o: [
            print(
                f"{m['name']:<20} rank={m['rank']:<4} {m['family']:<14} {m['captures']}\n"
                f"       needs: {m['needs']}\n       {m['summary']}"
            )
            for m in o["methods"]
        ],
    )
    return EXIT_OK


def do_monitors(args):
    plat = get_platform()
    if plat is None or not hasattr(plat, "list_monitors"):
        die(
            "monitor enumeration not supported on this platform",
            EXIT_UNSUPPORTED_PLATFORM,
            args.json,
        )
    mons = plat.list_monitors()
    emit(
        {"ok": True, "monitors": mons},
        args.json,
        lambda o: (
            [
                print(
                    f"{m['connector']:<10} {m['width']}x{m['height']} scale={m.get('scale')}"
                    + ("  [primary]" if m.get("primary") else "")
                )
                for m in o["monitors"]
            ]
            or (print("no monitors") if not o["monitors"] else None)
        ),
    )
    return EXIT_OK


def do_windows(args):
    plat = get_platform()
    if plat is None or not hasattr(plat, "list_windows"):
        die(
            "window enumeration is not supported on this platform (it needs "
            "per-window capture, which only the Windows backend provides)",
            EXIT_UNSUPPORTED_PLATFORM,
            args.json,
            platform=getattr(plat, "NAME", None),
        )
    wins = plat.list_windows(all_windows=getattr(args, "all", False))

    def human(o):
        if not o["windows"]:
            print("no windows")
            return
        print(f"{'ID':<12} {'SIZE':<9} {'AT':<11} {'CLASS':<26} TITLE")
        for w in o["windows"]:
            flags = "".join(("m" if w.get("minimized") else "", "c" if w.get("cloaked") else ""))
            flags_suffix = f"  [{flags}]" if flags else ""
            size = f"{w['width']}x{w['height']}"
            at = f"{w['x']},{w['y']}"
            print(
                f"{w['id']:<12} {size:<9} {at:<11} {w.get('class', ''):<26.26} "
                f"{w['title']:.60}{flags_suffix}"
            )
        print("\nm=minimized (not capturable)  c=cloaked (other virtual desktop)")
        print('capture one with:  agent-shot capture --window "<title substring>" --json')

    emit({"ok": True, "count": len(wins), "windows": wins}, args.json, human)
    return EXIT_OK


def do_clean(args):
    res = state.prune(max_files=args.max_files, max_age_days=args.max_age_days, max_mb=args.max_mb)
    if args.reset_probe:
        res["probe_cleared"] = state.clear_probe()
    res["ok"] = True
    emit(
        res,
        args.json,
        lambda o: print(
            f"pruned {o['removed']} file(s), freed {o['bytes_freed'] / 1e6:.1f} MB, "
            f"kept {o['kept']} in {o['dir']}"
        ),
    )
    return EXIT_OK


# ------------------------------------------------------------------- capture


def parse_region(s):
    parts = [p for p in s.replace("x", ",").split(",") if p != ""]
    if len(parts) != 4:
        raise ValueError("region must be X,Y,W,H")
    return tuple(int(p) for p in parts)


def parse_viewport(s):
    parts = [p for p in s.lower().replace(",", "x").split("x") if p != ""]
    if len(parts) != 2:
        raise ValueError("viewport must be WxH")
    return int(parts[0]), int(parts[1])


def default_out(fmt):
    # millisecond precision + a counter: several captures inside one second must not
    # overwrite each other.
    now = time.time()
    ts = time.strftime("%Y%m%d-%H%M%S", time.localtime(now))
    ts += f"-{int((now % 1) * 1000):03d}"
    ext = "jpg" if fmt == "jpeg" else "png"
    base = os.path.join(state.capture_dir(), f"shot-{ts}")
    path = f"{base}.{ext}"
    n = 1
    while os.path.exists(path):
        path = f"{base}-{n}.{ext}"
        n += 1
    return path


def do_capture(args):
    plat = get_platform()
    if plat is None:
        die(f"unsupported platform: {_platform.system()}", EXIT_UNSUPPORTED_PLATFORM, args.json)
    # One probe per capture at most: re-running the matrix here would add ~1s of
    # `chrome --version` and D-Bus round-trips to every single shot.
    report = None if args.force_probe else state.load_probe(ttl=args.ttl)
    if report is None:
        report = state.save_probe(plat.probe())
    if not report.get("implemented", False):
        die(
            report.get("note", "platform not implemented"),
            EXIT_UNSUPPORTED_PLATFORM,
            args.json,
            platform=plat.NAME,
        )

    try:
        region = parse_region(args.region) if args.region else None
        viewport = parse_viewport(args.viewport) if args.viewport else (1280, 800)
    except ValueError as exc:
        die(str(exc), EXIT_USAGE, args.json)

    fmt = args.format
    out = os.path.abspath(args.out) if args.out else default_out(fmt)
    os.makedirs(os.path.dirname(out) or ".", exist_ok=True)

    wants_url = bool(args.url)
    wants_window = bool(getattr(args, "window", None))
    if (args.full_page or args.selector) and not wants_url:
        die("--full-page and --selector only apply to a --url target", EXIT_USAGE, args.json)
    if wants_window and wants_url:
        die("--window and --url are different targets; pick one", EXIT_USAGE, args.json)
    if wants_window and (region or args.monitor):
        die("--window is already scoped; drop --region/--monitor", EXIT_USAGE, args.json)

    # Build the ranked chain.
    available = [m for m in report.get("methods", []) if m.get("available")]
    # An explicit --x11-display is a display the agent owns (e.g. its own Xvfb). The
    # probe's Xwayland disqualification applies to the SESSION's display, not to that one.
    if args.x11_display and args.x11_display != os.environ.get("DISPLAY"):
        from . import x11 as _x11

        ok_d, info_d = _x11.probe(args.x11_display)
        for m in report.get("methods", []):
            if m["name"] == "x11-getimage":
                m["available"] = bool(ok_d)
                m["detail"] = f"agent-owned display {args.x11_display}: {info_d}"
                m["verdict"] = "noninteractive-ok" if ok_d else "unavailable"
        report["available"] = [m["name"] for m in report.get("methods", []) if m["available"]]
        if ok_d and not args.method:
            args.method = "x11-getimage"

    if args.method:
        chosen = [m for m in report.get("methods", []) if m["name"] == args.method]
        if not chosen:
            die(
                f"unknown method: {args.method}",
                EXIT_USAGE,
                args.json,
                known=[m["name"] for m in report.get("methods", [])],
            )
        if not chosen[0].get("available"):
            die(
                f"method {args.method} is not available here: {chosen[0].get('detail', '')}",
                EXIT_NO_METHOD,
                args.json,
            )
        chain = [chosen[0]]
    else:
        if wants_url:
            want = "url"
        elif wants_window:
            want = "window"
        elif region:
            want = "region"
        else:
            want = "screen"
        chain = [m for m in available if want in m.get("targets", [])]
        if want == "region":
            chain = chain or [m for m in available if "screen" in m.get("targets", [])]
    if not chain:
        why = (
            "no capture method available for this target on this machine "
            "(run `agent-shot probe` for the matrix)"
        )
        if wants_window:
            why = (
                "per-window capture is not available on this platform: it needs window "
                "ids, which GNOME/Wayland does not expose. Use --region, or capture the "
                "app as a --url instead."
            )
        die(
            why,
            EXIT_NO_METHOD,
            args.json,
            probe_summary=[
                {"name": m["name"], "available": m["available"], "detail": m.get("detail")}
                for m in report.get("methods", [])
            ],
        )

    native = None
    if not wants_url and not wants_window and not region and hasattr(plat, "list_monitors"):
        mons = plat.list_monitors()
        target = None
        if args.monitor:
            target = next((m for m in mons if m["connector"] == args.monitor), None)
            if target is None and args.monitor.isdigit() and int(args.monitor) < len(mons):
                target = mons[int(args.monitor)]
            if target is None:
                die(
                    f"no such monitor: {args.monitor}",
                    EXIT_USAGE,
                    args.json,
                    known=[m["connector"] for m in mons],
                )
            args.monitor = target["connector"]
        else:
            target = next((m for m in mons if m.get("primary")), mons[0] if mons else None)
        if target:
            native = (target["width"], target["height"])

    max_dim = None if args.no_downscale else args.max_dim
    opts = {
        "out": out,
        "timeout": args.timeout,
        "format": fmt,
        "quality": args.quality,
        "cursor": args.cursor,
        "delay": args.delay,
        "region": region,
        "monitor": args.monitor,
        "url": args.url,
        "viewport": viewport,
        "full_page": args.full_page,
        "selector": args.selector,
        "dpr": args.dpr,
        "max_dim": max_dim,
        "_native": native,
        "gi_python": report.get("gi_python"),
        "x11_display": args.x11_display,
        "window": getattr(args, "window", None),
        "client_only": getattr(args, "client_only", False),
    }

    attempts = []
    t_all = time.time()
    for m in chain:
        if os.path.exists(out):
            try:
                os.remove(out)
            except OSError:
                pass
        t0 = time.time()
        ok, detail = plat.run_method(m["name"], opts)
        dt = round(time.time() - t0, 3)
        rec = {"method": m["name"], "duration_s": dt, "ok": False}
        rec.update(detail)
        if not ok:
            rec["stage"] = "capture"
            attempts.append(rec)
            if detail.get("fatal"):
                # a bad target, not a bad method: stop rather than let a weaker method
                # return the browser's own error page as a successful screenshot
                die(
                    detail.get("error", "target unusable"),
                    EXIT_CAPTURE_FAILED,
                    args.json,
                    attempts=attempts,
                    fatal=True,
                )
            continue
        # `expect` is the size the method itself allocated. Checking it turns a
        # wrong-size frame (the classic Windows DPI crop) into a failed method.
        v = imageio.validate(out, expect=rec.get("expect"))
        rec["validation"] = v
        if not v["ok"]:
            rec["stage"] = "validation"
            rec["error"] = "capture produced an invalid image: {}".format(v["reason"])
            attempts.append(rec)
            continue
        rec["ok"] = True
        attempts.append(rec)

        # Post-process only if the source could not scale itself.
        resized = None
        if max_dim and imageio.needs_resize(v["width"], v["height"], max_dim):
            try:
                resized = imageio.resize_file(out, max_dim, fmt=fmt, quality=args.quality)
            except Exception as exc:
                resized = ("error", str(exc)[:200])
        final = imageio.validate(out)
        pruned = (
            state.prune(
                max_files=args.max_files, max_age_days=args.max_age_days, max_mb=args.max_mb
            )
            if out.startswith(state.capture_dir())
            else None
        )

        result = {
            "ok": True,
            "method": m["name"],
            "family": m["family"],
            "captures": m["captures"],
            "path": out,
            "format": final.get("format"),
            "width": final.get("width"),
            "height": final.get("height"),
            "bytes": final.get("bytes"),
            "duration_s": round(time.time() - t_all, 3),
            "validation": final,
            "resize": _resize_report(max_dim, resized, native, final, rec),
            "attempts": attempts,
            "warning": _privacy_warning(m, region),
        }
        if pruned:
            result["retention"] = pruned
        emit(
            result,
            args.json,
            lambda o: print(
                "{}  {}x{}  {}  {:.2f}s  -> {}".format(
                    o["method"],
                    o["width"],
                    o["height"],
                    _human_bytes(o["bytes"]),
                    o["duration_s"],
                    o["path"],
                )
            ),
        )
        return EXIT_OK

    timed_out = any(a.get("timeout") for a in attempts)
    invalid = any(a.get("stage") == "validation" for a in attempts)
    code = EXIT_TIMEOUT if timed_out else (EXIT_INVALID_IMAGE if invalid else EXIT_CAPTURE_FAILED)
    die(
        "all methods failed",
        code,
        args.json,
        attempts=attempts,
        hint="run `agent-shot probe --force` to re-measure this machine",
    )


def _privacy_warning(method, region):
    """Say what the agent actually just put in a file. A full-screen grab is the
    only one that can sweep up unrelated windows and personal content."""
    fam = method.get("family")
    if fam == "real-screen":
        if region:
            return (
                "this region of the real screen may include content the user did not mean to share"
            )
        return (
            "full-screen capture may include unrelated windows and personal content; "
            "scope with --region, --window, or use --url for a browser target"
        )
    if fam == "real-window":
        return (
            "this is one window from the user's real desktop; it may still contain personal content"
        )
    return None


def _resize_report(max_dim, resized, native, final, rec=None):
    """Distinguish 'scaled by the capture source' from 'scaled afterwards' from
    'untouched'. The method is the authority on what it did: it reports
    `scale_engine`, and only when it does not do we fall back to inference."""
    if not max_dim:
        return {"applied": False, "engine": None, "where": None}
    cap = (rec or {}).get("capture") or {}
    if cap.get("scaled"):
        return {
            "applied": True,
            "engine": cap.get("scale_engine") or "capture-source",
            "where": "capture-source",
            "from": cap.get("native"),
        }
    if isinstance(resized, tuple) and len(resized) == 3:
        return {"applied": resized[2] != "none", "engine": resized[2], "where": "post-capture"}
    if native and (final.get("width"), final.get("height")) != tuple(native):
        return {
            "applied": True,
            "engine": "gstreamer-videoscale",
            "where": "capture-source",
            "from": list(native),
        }
    return {"applied": False, "engine": None, "where": None}


def _human_bytes(n):
    if not n:
        return "0B"
    for unit in ("B", "KB", "MB"):
        if n < 1024:
            return f"{n:.0f}{unit}"
        n /= 1024.0
    return f"{n:.1f}GB"


# ------------------------------------------------------------------- selftest


def do_xvfb(args):
    """Run a command under a private Xvfb display and screenshot it."""
    if _platform.system().lower() != "linux":
        die(
            "`xvfb` is Linux-only: Windows and macOS have no nested X server to own. "
            "For a private, deterministic surface use `capture --url` (headless "
            "browser); to see a running GUI app without the rest of the desktop use "
            '`capture --window "<title>"` on Windows.',
            EXIT_UNSUPPORTED_PLATFORM,
            args.json,
            platform=_platform.system().lower(),
        )
    from . import xvfb as _xvfb

    ok, why = _xvfb.available()
    if not ok:
        die(why, EXIT_NO_METHOD, args.json)
    if not args.command and not args.url:
        die("give a command after `--`, or use --url", EXIT_USAGE, args.json)
    fmt = args.format
    out = os.path.abspath(args.out) if args.out else default_out(fmt)
    os.makedirs(os.path.dirname(out) or ".", exist_ok=True)
    try:
        region = parse_region(args.region) if args.region else None
    except ValueError as exc:
        die(str(exc), EXIT_USAGE, args.json)
    t0 = time.time()
    try:
        with _xvfb.Session(geometry=args.geometry, dpi=args.dpi) as sess:
            argv = (
                list(args.command) if args.command else _xvfb.chrome_argv(args.url, args.geometry)
            )
            sess.spawn(argv)
            time.sleep(args.settle)
            alive = sess.child.poll() is None
            sess.capture(out, region)
    except Exception as exc:
        die(f"{type(exc).__name__}: {str(exc)[:300]}", EXIT_CAPTURE_FAILED, args.json)

    v = imageio.validate(out)
    if not v["ok"]:
        die(
            "capture produced an invalid image: {}".format(v["reason"]),
            EXIT_INVALID_IMAGE,
            args.json,
            path=out,
            validation=v,
            hint="the app may not have painted yet (raise --settle), or it attached to a "
            "different display; agent-shot already unsets WAYLAND_DISPLAY for the child",
        )
    max_dim = None if args.no_downscale else args.max_dim
    resized = None
    if max_dim and imageio.needs_resize(v["width"], v["height"], max_dim):
        resized = imageio.resize_file(out, max_dim, fmt=fmt, quality=args.quality)
    final = imageio.validate(out)
    result = {
        "ok": True,
        "method": "xvfb+x11-getimage",
        "family": "owned-display",
        "captures": "an X display the agent created",
        "path": out,
        "display": sess.display,
        "command": argv,
        "child_alive_at_capture": alive,
        "width": final.get("width"),
        "height": final.get("height"),
        "bytes": final.get("bytes"),
        "format": final.get("format"),
        "duration_s": round(time.time() - t0, 3),
        "validation": final,
        "resize": {
            "applied": bool(resized),
            "engine": resized[2] if isinstance(resized, tuple) else None,
        },
    }
    emit(
        result,
        args.json,
        lambda o: print(
            "{}  {}x{}  {}  {:.2f}s  -> {}".format(
                o["method"],
                o["width"],
                o["height"],
                _human_bytes(o["bytes"]),
                o["duration_s"],
                o["path"],
            )
        ),
    )
    return EXIT_OK


def do_selftest(args):
    from .selftest import run

    return run(args)


# ------------------------------------------------------------------- parser


def build_parser():
    p = argparse.ArgumentParser(
        prog="agent-shot",
        description="Take a screenshot for an autonomous agent. Non-interactive by "
        "construction: any method needing a human is disqualified, not warned about.",
    )
    p.add_argument("--json", action="store_true", help="machine-readable output")
    sub = p.add_subparsers(dest="cmd")

    def common(sp):
        sp.add_argument("--json", action="store_true")
        sp.add_argument(
            "--ttl",
            type=float,
            default=state.DEFAULT_TTL,
            help="probe cache lifetime in seconds (default 86400)",
        )

    pr = sub.add_parser("probe", help="run the capability matrix and cache the winner")
    common(pr)
    pr.add_argument("--force", action="store_true", help="ignore the cache and re-measure")
    pr.set_defaults(func=do_probe)

    dr = sub.add_parser("doctor", help="alias for `probe --force`")
    common(dr)
    dr.add_argument("--force", action="store_true", default=True)
    dr.set_defaults(func=do_probe)

    me = sub.add_parser("methods", help="describe every known method")
    common(me)
    me.set_defaults(func=do_methods)

    mo = sub.add_parser("monitors", help="list monitors")
    common(mo)
    mo.set_defaults(func=do_monitors)

    wi = sub.add_parser("windows", help="list capturable windows (for --window)")
    common(wi)
    wi.add_argument("--all", action="store_true", help="include hidden, tiny and untitled windows")
    wi.set_defaults(func=do_windows)

    cl = sub.add_parser("clean", help="apply the retention policy now")
    common(cl)
    cl.add_argument("--max-files", type=int, default=40)
    cl.add_argument("--max-age-days", type=float, default=7.0)
    cl.add_argument("--max-mb", type=float, default=200.0)
    cl.add_argument("--reset-probe", action="store_true")
    cl.set_defaults(func=do_clean)

    st = sub.add_parser("selftest", help="prove the skill works end to end")
    common(st)
    st.add_argument("--keep", action="store_true", help="keep the artefacts it produces")
    st.add_argument("--quick", action="store_true", help="skip the slower Xvfb check")
    st.set_defaults(func=do_selftest)

    xv = sub.add_parser("xvfb", help="run a command under a private Xvfb and capture it")
    common(xv)
    xv.add_argument("-o", "--out")
    xv.add_argument("--url", help="shorthand: launch a browser on this URL")
    xv.add_argument("--geometry", default="1280x800")
    xv.add_argument("--dpi", type=int, default=96)
    xv.add_argument("--settle", type=float, default=5.0, help="seconds to wait before capturing")
    xv.add_argument("--region", help="X,Y,W,H within the virtual display")
    xv.add_argument("--format", choices=("png", "jpeg"), default="png")
    xv.add_argument("--quality", type=int, default=85)
    xv.add_argument("--max-dim", type=int, default=DEFAULT_MAX_DIM)
    xv.add_argument("--no-downscale", action="store_true")
    xv.add_argument("command", nargs=argparse.REMAINDER, help="command to run (put it after `--`)")
    xv.set_defaults(func=do_xvfb)

    c = sub.add_parser("capture", help="take a shot")
    common(c)
    c.add_argument("-o", "--out", help="output path (default: managed capture dir)")
    c.add_argument(
        "--format",
        choices=("png", "jpeg"),
        default="png",
        help="PNG is default and is usually SMALLER than JPEG for UI content",
    )
    c.add_argument("--quality", type=int, default=85, help="JPEG quality")
    c.add_argument(
        "--max-dim",
        type=int,
        default=DEFAULT_MAX_DIM,
        help="long-edge cap in px (default 1280; agents pay for pixels)",
    )
    c.add_argument("--no-downscale", action="store_true", help="keep native resolution")
    c.add_argument("--method", help="force one method instead of the ranked chain")
    c.add_argument("--monitor", help="connector name (eDP-1, DISPLAY2) or index")
    c.add_argument(
        "--region",
        help="X,Y,W,H region of the screen (virtual-desktop "
        "coords; may be negative on multi-monitor)",
    )
    c.add_argument(
        "--window",
        help="capture one window: a title substring, a numeric "
        "id from `agent-shot windows`, or 'active' "
        "(Windows only)",
    )
    c.add_argument(
        "--client-only", action="store_true", help="with --window, omit the title bar and frame"
    )
    c.add_argument("--url", help="capture this URL in a headless browser instead of the screen")
    c.add_argument(
        "--full-page", action="store_true", help="whole page, beyond the viewport (--url)"
    )
    c.add_argument("--selector", help="CSS selector to scope the shot to (--url)")
    c.add_argument("--viewport", help="WxH browser viewport (default 1280x800)")
    c.add_argument("--dpr", type=float, default=1.0, help="device pixel ratio (--url)")
    c.add_argument("--delay", type=float, default=0.0, help="settle delay in seconds")
    c.add_argument("--cursor", action="store_true", help="include the mouse cursor")
    c.add_argument("--timeout", type=float, default=20.0, help="per-method timeout in seconds")
    c.add_argument("--x11-display", help="X display for x11-getimage (e.g. :99)")
    c.add_argument("--force-probe", action="store_true")
    c.add_argument("--max-files", type=int, default=40)
    c.add_argument("--max-age-days", type=float, default=7.0)
    c.add_argument("--max-mb", type=float, default=200.0)
    c.set_defaults(func=do_capture)
    return p


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    parser = build_parser()
    if not argv:
        parser.print_help()
        return EXIT_USAGE
    args = parser.parse_args(argv)
    if not getattr(args, "cmd", None):
        parser.print_help()
        return EXIT_USAGE
    return args.func(args)
