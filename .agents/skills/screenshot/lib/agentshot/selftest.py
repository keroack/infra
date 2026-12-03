"""One-command end-to-end proof that the skill works on this machine, from a fresh shell."""

import json
import os
import platform as _platform
import shutil
import tempfile
import time

from . import imageio, state
from .temporary import temporary_root

PAGE = """<!doctype html><meta charset=utf-8><title>agent-shot selftest</title>
<style>body{margin:0;font:16px system-ui;background:linear-gradient(135deg,#0f172a,#1e3a8a);
color:#fff}
section{height:360px;display:grid;place-items:center;font-size:2rem}
section:nth-child(odd){background:#0b1220cc}
#probe{position:absolute;top:60px;left:60px;width:320px;height:150px;background:#fff;color:#0f172a;
border-radius:14px;display:grid;place-items:center;font-weight:700;box-shadow:0 18px 50px #0008}
</style><div id=probe>SELFTEST ELEMENT</div>
<section>One</section><section>Two</section><section>Three</section><section>Four</section>"""


def _check(name, path, expect=None, min_w=8):
    v = imageio.validate(path, expect=expect, min_w=min_w)
    return {
        "name": name,
        "ok": v["ok"],
        "reason": v["reason"],
        "path": path,
        "width": v.get("width"),
        "height": v.get("height"),
        "bytes": v.get("bytes"),
    }


def run(args):
    as_json = getattr(args, "json", False)
    keep = getattr(args, "keep", False)
    from .cli import EXIT_CAPTURE_FAILED, EXIT_NO_METHOD, EXIT_OK, get_platform

    plat = get_platform()
    results = {
        "ok": False,
        "platform": _platform.system().lower(),
        "checks": [],
        "started": time.time(),
    }
    if plat is None:
        results["reason"] = "unsupported platform"
        print(json.dumps(results, indent=2) if as_json else "unsupported platform")
        return EXIT_NO_METHOD

    tmp = tempfile.mkdtemp(prefix="screenshot-selftest.", dir=temporary_root())
    page = os.path.join(tmp, "page.html")
    with open(page, "w") as fh:
        fh.write(PAGE)
    url = "file://" + page

    report = plat.probe()
    state.save_probe(report)
    results["available_methods"] = report.get("available", [])
    results["checks"].append(
        {
            "name": "probe",
            "ok": bool(report.get("available")),
            "reason": f"{len(report.get('available', []))} method(s) available",
            "methods": report.get("available", []),
        }
    )

    def cap(name, opts, expect=None, min_w=8):
        t0 = time.time()
        ok, detail = plat.run_method(opts["_method"], opts)
        rec = {"name": name, "method": opts["_method"], "duration_s": round(time.time() - t0, 3)}
        if not ok:
            rec.update(ok=False, reason=detail.get("error", "failed"))
            results["checks"].append(rec)
            return
        v = _check(name, opts["out"], expect=expect, min_w=min_w)
        rec.update(
            ok=v["ok"],
            reason=v["reason"],
            width=v["width"],
            height=v["height"],
            bytes=v["bytes"],
            path=opts["out"],
        )
        results["checks"].append(rec)

    base = {
        "timeout": 25.0,
        "format": "png",
        "quality": 85,
        "cursor": False,
        "delay": 0.2,
        "region": None,
        "monitor": None,
        "url": None,
        "viewport": (1024, 640),
        "full_page": False,
        "selector": None,
        "dpr": 1.0,
        "max_dim": None,
        "_native": None,
        "gi_python": report.get("gi_python"),
        "x11_display": None,
    }

    avail = set(report.get("available", []))

    if "mutter-screencast" in avail:
        o = dict(base, out=os.path.join(tmp, "screen.png"), _method="mutter-screencast")
        cap("real screen (full)", o)
        o = dict(
            base,
            out=os.path.join(tmp, "region.png"),
            _method="mutter-screencast",
            region=(0, 0, 640, 400),
        )
        cap("real screen (region 640x400)", o, expect=(640, 400))

    if "gdi-screen" in avail:
        o = dict(base, out=os.path.join(tmp, "screen.png"), _method="gdi-screen")
        cap("real screen (all monitors)", o)
        # A region is taken in virtual-desktop coordinates. Anchor it to a real
        # monitor's origin, NOT to the virtual-desktop origin: the bounding box
        # around a staggered multi-monitor layout contains dead zones with no
        # display behind them, and capturing one of those yields a black frame.
        mons = plat.list_monitors() if hasattr(plat, "list_monitors") else []
        ox, oy = (mons[0]["x"], mons[0]["y"]) if mons else (0, 0)
        o = dict(
            base,
            out=os.path.join(tmp, "region.png"),
            _method="gdi-screen",
            region=(ox, oy, 640, 400),
        )
        cap("real screen (region 640x400)", o, expect=(640, 400))
        if mons:
            m = mons[0]
            o = dict(
                base, out=os.path.join(tmp, "mon.png"), _method="gdi-screen", monitor=m["connector"]
            )
            cap(
                f"monitor {m['connector']} at native {m['width']}x{m['height']}",
                o,
                expect=(m["width"], m["height"]),
            )

    if "gdi-window" in avail:
        wins = [
            w
            for w in plat.list_windows()
            if not w["minimized"] and not w["cloaked"] and w["width"] >= 200
        ]
        if wins:
            w = wins[0]
            o = dict(
                base, out=os.path.join(tmp, "win.png"), _method="gdi-window", window=str(w["id"])
            )
            cap(
                "window {!r} (occlusion-proof)".format(w["title"][:26]),
                o,
                expect=(w["width"], w["height"]),
            )
        o = dict(
            base,
            out=os.path.join(tmp, "nowin.png"),
            _method="gdi-window",
            window="zzz-no-such-window-zzz",
        )
        ok, detail = plat.run_method("gdi-window", o)
        results["checks"].append(
            {
                "name": "bad --window is fatal, not a desktop grab",
                "ok": (not ok) and bool(detail.get("fatal")),
                "reason": "refused: {}".format(str(detail.get("error"))[:60])
                if not ok
                else "FAILED: captured something anyway",
            }
        )

    if "chrome-cdp" in avail:
        o = dict(base, out=os.path.join(tmp, "page.png"), _method="chrome-cdp", url=url)
        cap("browser viewport 1024x640", o, expect=(1024, 640))
        o = dict(
            base, out=os.path.join(tmp, "full.png"), _method="chrome-cdp", url=url, full_page=True
        )
        cap("browser full page (beyond viewport)", o)
        o = dict(
            base,
            out=os.path.join(tmp, "elem.png"),
            _method="chrome-cdp",
            url=url,
            selector="#probe",
        )
        cap("browser element #probe", o, expect=(320, 150))
    elif "chrome-headless" in avail:
        o = dict(base, out=os.path.join(tmp, "page.png"), _method="chrome-headless", url=url)
        cap("browser viewport 1024x640", o, expect=(1024, 640))

    # own-a-display: a real browser on a private Xvfb, captured with the stdlib X11 client
    if not getattr(args, "quick", False) and _platform.system().lower() != "linux":
        results["checks"].append(
            {
                "name": "xvfb own-a-display",
                "ok": True,
                "skipped": True,
                "reason": "skipped: Linux-only; on this platform the owned-display role is "
                "filled by --url (headless browser)",
            }
        )
    elif not getattr(args, "quick", False):
        from . import xvfb as _xvfb

        xok, xwhy = _xvfb.available()
        if not xok:
            results["checks"].append(
                {
                    "name": "xvfb own-a-display",
                    "ok": True,
                    "reason": f"skipped: {xwhy}",
                    "skipped": True,
                }
            )
        else:
            t0 = time.time()
            shot = os.path.join(tmp, "xvfb.png")
            try:
                with _xvfb.Session(geometry="900x600") as sess:
                    sess.spawn(_xvfb.chrome_argv(url, "900x600"))
                    time.sleep(6)
                    sess.capture(shot)
                v = imageio.validate(shot, expect=(900, 600))
                results["checks"].append(
                    {
                        "name": "xvfb own-a-display",
                        "ok": v["ok"],
                        "reason": v["reason"],
                        "width": v.get("width"),
                        "height": v.get("height"),
                        "bytes": v.get("bytes"),
                        "duration_s": round(time.time() - t0, 3),
                    }
                )
            except Exception as exc:
                results["checks"].append(
                    {
                        "name": "xvfb own-a-display",
                        "ok": False,
                        "reason": f"{type(exc).__name__}: {str(exc)[:160]}",
                        "duration_s": round(time.time() - t0, 3),
                    }
                )

    # negative control: the validator must REJECT a synthetic all-black frame,
    # otherwise silent failures would be reported as successes.
    black = os.path.join(tmp, "black.png")
    imageio.write_png(black, 320, 200, [bytes(320 * 3)] * 200)
    v = imageio.validate(black)
    results["checks"].append(
        {
            "name": "validator rejects a black frame",
            "ok": (not v["ok"]),
            "reason": v["reason"] if not v["ok"] else "FAILED TO REJECT",
        }
    )

    # full-page must actually be taller than the viewport
    fp = next((c for c in results["checks"] if c["name"].startswith("browser full page")), None)
    vp = next((c for c in results["checks"] if c["name"].startswith("browser viewport")), None)
    if fp and vp and fp.get("ok") and vp.get("ok"):
        taller = (fp.get("height") or 0) > (vp.get("height") or 0)
        results["checks"].append(
            {
                "name": "full page is taller than viewport",
                "ok": taller,
                "reason": "{} > {}".format(fp.get("height"), vp.get("height"))
                if taller
                else "full-page capture was not taller",
            }
        )

    passed = [c for c in results["checks"] if c["ok"]]
    failed = [c for c in results["checks"] if not c["ok"]]
    results["passed"] = len(passed)
    results["failed"] = len(failed)
    results["ok"] = not failed
    results["duration_s"] = round(time.time() - results["started"], 3)
    results["artifacts_dir"] = tmp if keep else None

    if as_json:
        print(json.dumps(results, indent=2))
    else:
        print(f"agent-shot selftest — {_platform.platform()}")
        print("available methods: {}".format(", ".join(results["available_methods"])) or "none")
        print()
        for c in results["checks"]:
            mark = "PASS" if c["ok"] else "FAIL"
            extra = ""
            if c.get("width"):
                extra = "  {}x{} {}".format(c["width"], c["height"], _b(c.get("bytes")))
            if c.get("duration_s") is not None:
                extra += "  {:.2f}s".format(c["duration_s"])
            print(f"  [{mark}] {c['name']:<38} {c.get('reason', '')}{extra}")
        print()
        print(
            f"{results['passed']} passed, {results['failed']} failed, {results['duration_s']:.2f}s"
        )
        if keep:
            print(f"artifacts kept in {tmp}")
    if not keep:
        shutil.rmtree(tmp, ignore_errors=True)
    return EXIT_OK if results["ok"] else EXIT_CAPTURE_FAILED


def _b(n):
    if not n:
        return ""
    for u in ("B", "KB", "MB"):
        if n < 1024:
            return f"{n:.0f}{u}"
        n /= 1024.0
    return f"{n:.1f}GB"
