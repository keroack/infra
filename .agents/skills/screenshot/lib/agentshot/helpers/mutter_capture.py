# Native gap: GNOME capture must keep ScreenCast creation and GI/GStreamer capture in one process.
"""Capture the REAL screen on a GNOME/Wayland session via org.gnome.Mutter.ScreenCast.

This deliberately does NOT go through org.freedesktop.portal.Screenshot: the portal is
what injects the "Allow Apps to Take Screenshots?" consent dialog, which blocks forever
with no human present. Mutter's own ScreenCast interface has no such check.

Runs under an interpreter that has PyGObject (gi) + GStreamer, which is a separate
interpreter from the one running the rest of agent-shot. Speaks JSON on stdout.

A ScreenCast session lives only as long as the D-Bus connection that created it, so the
whole create -> record -> start -> grab -> stop cycle must happen inside this one process.
"""

import argparse
import json
import os
import signal
import sys
import time

SC = "org.gnome.Mutter.ScreenCast"
SC_PATH = "/org/gnome/Mutter/ScreenCast"
DC = "org.gnome.Mutter.DisplayConfig"
DC_PATH = "/org/gnome/Mutter/DisplayConfig"


def fail(reason, **extra):
    out = {"ok": False, "reason": reason}
    out.update(extra)
    print(json.dumps(out))
    sys.exit(1)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--mode", default="monitor", choices=("monitor", "area", "list"))
    ap.add_argument("--out")
    ap.add_argument("--connector")
    ap.add_argument("--region")
    ap.add_argument("--cursor", type=int, default=0)
    ap.add_argument("--width", type=int, default=0)
    ap.add_argument("--height", type=int, default=0)
    ap.add_argument("--format", default="png", choices=("png", "jpeg"))
    ap.add_argument("--quality", type=int, default=85)
    ap.add_argument("--timeout", type=float, default=15.0)
    ap.add_argument("--delay", type=float, default=0.0)
    a = ap.parse_args()

    # hard watchdog: never hang, whatever the compositor does
    def _bail(_sig, _frm):
        fail(
            f"timeout: no result within {a.timeout:.1f}s (compositor may be blocked by a modal "
            "system dialog holding the ScreenCast interface)"
        )

    signal.signal(signal.SIGALRM, _bail)
    signal.setitimer(signal.ITIMER_REAL, max(2.0, a.timeout))

    try:
        import gi

        gi.require_version("Gio", "2.0")
        gi.require_version("Gst", "1.0")
        from gi.repository import Gio, GLib, Gst
    except Exception as exc:
        fail(f"gi/GStreamer unavailable in this interpreter: {exc}")

    t0 = time.time()
    try:
        bus = Gio.bus_get_sync(Gio.BusType.SESSION, None)
    except Exception as exc:
        fail(f"no session bus: {exc}")

    ms = int(max(1.0, a.timeout) * 1000)

    def call(path, iface, method, params=None, dest=SC):
        return bus.call_sync(
            dest, path, iface, method, params, None, Gio.DBusCallFlags.NONE, ms, None
        )

    # ---- monitor enumeration -------------------------------------------------
    def monitors():
        # GetCurrentState -> (u serial,
        #                     a(((ssss) monitor_spec, a(siiddada{sv}) modes, a{sv} props)),
        #                     a((iiduba(ssss)a{sv})) logical monitors,
        #                     a{sv} props)
        # mode = (id, width, height, refresh, preferred_scale, supported_scales, props)
        res = call(DC_PATH, DC, "GetCurrentState", None, dest=DC).unpack()
        physical, logical = res[1], res[2]
        primary = set()
        placement = {}
        for lm in logical:
            lx, ly, lscale, _transform, is_primary, mons = lm[0], lm[1], lm[2], lm[3], lm[4], lm[5]
            for spec in mons:
                if is_primary:
                    primary.add(spec[0])
                placement[spec[0]] = {"x": lx, "y": ly, "logical_scale": lscale}
        out = []
        for mon in physical:
            connector, vendor, product, _serial = mon[0]
            cur = next((m for m in mon[1] if m[6].get("is-current")), None)
            entry = {
                "connector": connector,
                "vendor": vendor,
                "product": product,
                "width": cur[1] if cur else None,
                "height": cur[2] if cur else None,
                "scale": cur[4] if cur else None,
                "primary": connector in primary,
            }
            entry.update(placement.get(connector, {}))
            out.append(entry)
        return out

    if a.mode == "list":
        try:
            print(json.dumps({"ok": True, "monitors": monitors()}))
            return
        except Exception as exc:
            fail(f"monitor enumeration failed: {exc}")

    if not a.out:
        fail("--out required")
    if a.delay > 0:
        time.sleep(min(a.delay, max(0.0, a.timeout - 2)))

    Gst.init(None)
    try:
        session = call(
            SC_PATH,
            SC,
            "CreateSession",
            GLib.Variant("(a{sv})", ({"disable-animations": GLib.Variant("b", True)},)),
        ).unpack()[0]
    except Exception as exc:
        fail(f"CreateSession failed: {exc}")

    def stop():
        try:
            call(session, SC + ".Session", "Stop")
        except Exception:
            pass

    cursor_mode = GLib.Variant("u", 1 if a.cursor else 0)
    try:
        if a.mode == "area":
            try:
                x, y, w, h = (int(v) for v in a.region.split(","))
            except Exception:
                stop()
                fail("--region must be X,Y,W,H")
            stream = call(
                session,
                SC + ".Session",
                "RecordArea",
                GLib.Variant("(iiiia{sv})", (x, y, w, h, {"cursor-mode": cursor_mode})),
            ).unpack()[0]
        else:
            connector = a.connector
            if not connector:
                mons = monitors()
                if not mons:
                    stop()
                    fail("no monitors reported by DisplayConfig")
                connector = next(
                    (m["connector"] for m in mons if m["primary"]), mons[0]["connector"]
                )
            stream = call(
                session,
                SC + ".Session",
                "RecordMonitor",
                GLib.Variant("(sa{sv})", (connector, {"cursor-mode": cursor_mode})),
            ).unpack()[0]
    except Exception as exc:
        stop()
        fail("Record{} failed: {}".format("Area" if a.mode == "area" else "Monitor", exc))

    loop = GLib.MainLoop()
    state = {"node": None}

    def on_added(_c, _s, _p, _i, _sig, params):
        state["node"] = params.unpack()[0]
        loop.quit()

    sub = bus.signal_subscribe(
        None,
        SC + ".Stream",
        "PipeWireStreamAdded",
        stream,
        None,
        Gio.DBusSignalFlags.NONE,
        on_added,
    )
    wait = max(2.0, a.timeout * 0.5)
    GLib.timeout_add(int(wait * 1000), lambda: (loop.quit(), False)[1])
    try:
        call(session, SC + ".Session", "Start")
    except Exception as exc:
        bus.signal_unsubscribe(sub)
        stop()
        fail(f"Session.Start failed: {exc}")
    loop.run()
    bus.signal_unsubscribe(sub)

    if state["node"] is None:
        stop()
        fail(f"no PipeWireStreamAdded within {wait:.1f}s")

    scale = ""
    if a.width and a.height:
        scale = f"videoscale method=lanczos ! video/x-raw,width={a.width},height={a.height} ! "
    enc = "pngenc snapshot=true" if a.format == "png" else f"jpegenc quality={a.quality}"
    try:
        pipe = Gst.parse_launch(
            "pipewiresrc path={} always-copy=true num-buffers=1 ! videoconvert ! {}{} ! "
            "filesink name=ashotsink".format(state["node"], scale, enc)
        )
        # set the path as a property, never as pipeline syntax: paths may contain
        # spaces, quotes or '!' which parse_launch would mangle
        pipe.get_by_name("ashotsink").set_property("location", a.out)
    except Exception as exc:
        stop()
        fail(f"gstreamer pipeline build failed: {exc}")
    pipe.set_state(Gst.State.PLAYING)
    gbus = pipe.get_bus()
    remaining = max(2.0, a.timeout - (time.time() - t0))
    msg = gbus.timed_pop_filtered(
        int(remaining * Gst.SECOND), Gst.MessageType.EOS | Gst.MessageType.ERROR
    )
    err = None
    if msg is None:
        err = "no frame from PipeWire node {} within {:.1f}s".format(state["node"], remaining)
    elif msg.type == Gst.MessageType.ERROR:
        e, d = msg.parse_error()
        err = f"gstreamer error: {e} ({d})"
    pipe.set_state(Gst.State.NULL)
    stop()
    signal.setitimer(signal.ITIMER_REAL, 0)

    if err:
        fail(err)
    if not os.path.exists(a.out) or os.path.getsize(a.out) == 0:
        fail("pipeline reported success but wrote no bytes")
    print(
        json.dumps(
            {
                "ok": True,
                "path": os.path.abspath(a.out),
                "node_id": state["node"],
                "mode": a.mode,
                "duration_s": round(time.time() - t0, 3),
            }
        )
    )


if __name__ == "__main__":
    main()
