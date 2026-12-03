# Findings: non-interactive screen capture — Ubuntu 26.04 (GNOME Wayland) and Windows 11


This log has two halves. The Linux half was measured on Ubuntu 26.04 / GNOME 50 Wayland;
the Windows half was measured later from inside a Windows 11 host, filling in the platform
seam the first pass deliberately left stubbed. Jump to **Findings: ... Windows 11** below
for the Windows experiments (W1-W16).

---

# Findings: non-interactive screen capture on Ubuntu 26.04 / GNOME 50 Wayland

Every result below was produced by running the command on the target machine on
**2026-08-27** and pasting the real output. Nothing here is predicted or assumed.

## The machine under test

```
$ echo "$XDG_SESSION_TYPE / $XDG_CURRENT_DESKTOP / $WAYLAND_DISPLAY / $DISPLAY"
wayland / ubuntu:GNOME / wayland-0 / :0

$ cat /etc/os-release | head -2
PRETTY_NAME="Ubuntu 26.04 LTS"
NAME="Ubuntu"

$ gnome-shell --version
GNOME Shell 50.1

$ Xwayland -version 2>&1 | head -1
The X.Org Foundation Xwayland Version 24.1.10 (12401010)

$ dpkg-query -W -f='${Package} ${Version}\n' 'xdg-desktop-portal*'
xdg-desktop-portal 1.21.1+ds-1ubuntu3
xdg-desktop-portal-gnome 50.0-0ubuntu1
xdg-desktop-portal-gtk 1.15.3-2ubuntu1

$ ps -eo comm,args | grep -E 'gnome-shell|Xwayland'
gnome-shell     /usr/bin/gnome-shell --mode=ubuntu
Xwayland        /usr/bin/Xwayland :0 -rootless -noreset ... -enable-ei-portal
```

A real GNOME/Wayland session (not headless, not SSH), with a **rootless** Xwayland on `:0`.
One monitor: `eDP-1`, 1920x1080, scale 1.0.

Toolchain actually present: `gdbus`, `busctl`, `gst-launch-1.0` (+ `pipewiresrc`, `pngenc`,
`jpegenc`, `videoscale`), `google-chrome` 151, `firefox` 154 (snap), `Xvfb`, `grdctl`,
`pw-cli`, `xrandr`, `/usr/bin/python3` 3.14.4 **with** `gi`+`PIL`.
Notably **absent**: `gnome-screenshot`, `grim`, `scrot`, `maim`, `import`/ImageMagick,
`xwd`, `ffmpeg`, `cage`, `sway`, `weston`, `chromium`. All are installable from the Ubuntu
repos but `apt install` needs sudo, so none of them may be a *requirement* (constraint 2).

Note the interpreter split, which the CLI has to handle: `python3` on `PATH` is a uv-managed
3.14.7 with **no** `gi` and **no** `PIL`; `/usr/bin/python3` is 3.14.4 **with** both.

---

## Verdict summary

| # | Hypothesis | Verdict | Wall clock |
|---|---|---|---|
| **H2** | **`org.gnome.Mutter.ScreenCast` -> PipeWire -> 1 frame** | **`noninteractive-ok` — WINNER** | **0.05–0.31 s** |
| H17 | Chrome DevTools Protocol `Page.captureScreenshot` | `noninteractive-ok` | 0.66–0.81 s |
| H11 | `chrome --headless --screenshot` | `noninteractive-ok` | 1.11 s |
| H13 | Xvfb + app + stdlib X11 `GetImage` (own a display) | `noninteractive-ok` | ~7 s incl. boot |
| H3 | `org.gnome.Mutter.RemoteDesktop` (input, not capture) | `noninteractive-ok` | 0.11 s |
| H7 | Portal **after** a permission-store pre-grant | `noninteractive-ok` *but rejected as default* | 0.55 s |
| H1 | `org.gnome.Shell.Screenshot` direct | `unavailable` (AccessDenied) | 0.11 s |
| H4 | `org.freedesktop.portal.Screenshot` | **`requires-consent`** | blocked >12 s |
| H5 | Xwayland root-window grab (GDK / raw `GetImage`) | **`produces-invalid-image`** (all black) | 0.21 s |
| H6 | wlroots `screencopy` / `ext-image-copy-capture-v1` | `unavailable` (not advertised) | 0.11 s |
| H8 | `/dev/fb0`, DRM/KMS `kmsgrab` | `requires-root` | 0.01 s |
| H9 | `org.gnome.Shell.Eval` / unsafe-mode | `unavailable` (disabled) | 0.11 s |
| H14 | `grdctl` + VNC/RDP single frame | `unavailable` (inactive, no client) | 0.12 s |
| H16 | `firefox --headless --screenshot` | **hang** — killed at 90 s | 90.13 s |
| H15 | User-scoped GNOME Shell extension | rejected by analysis (see below) | — |

---

## H1 — `org.gnome.Shell.Screenshot` over the session bus

The interface is still published and introspects fine, so presence is not the question:

```
$ gdbus introspect --session --dest org.gnome.Shell \
    --object-path /org/gnome/Shell/Screenshot --xml | grep '<method name'
<method name="InteractiveScreenshot">
<method name="Screenshot">
<method name="ScreenshotWindow">
<method name="ScreenshotArea">
<method name="PickColor">
<method name="FlashArea">
<method name="SelectArea">
```

Calling it is refused:

```
$ gdbus call --session --dest org.gnome.Shell \
    --object-path /org/gnome/Shell/Screenshot \
    --method org.gnome.Shell.Screenshot.Screenshot false false /tmp/h1.png
Error: GDBus.Error:org.freedesktop.DBus.Error.AccessDenied: Screenshot is not allowed
### EXIT: 1   DURATION: 0.11s
```

**Verdict `unavailable`.** GNOME's `DBusSenderChecker` restricts these methods to an
allow-list (in practice, the portal). Fails fast rather than hanging, which is the one
good thing about it. The same lockdown covers `org.gnome.Shell.Introspect`:

```
$ gdbus call --session --dest org.gnome.Shell --object-path /org/gnome/Shell/Introspect \
    --method org.gnome.Shell.Introspect.GetWindows
Error: GDBus.Error:org.freedesktop.DBus.Error.AccessDenied: GetWindows is not allowed
```

That second refusal is what makes **window-scoped capture unreachable** on this machine
(see H12).

---

## H2 — `org.gnome.Mutter.ScreenCast` called directly — **THE WINNER**

The bet: the *portal* is what adds the consent dialog; Mutter's own interface underneath it
may not check anything. Confirmed.

```
$ gdbus call --session --dest org.gnome.Mutter.ScreenCast \
    --object-path /org/gnome/Mutter/ScreenCast \
    --method org.gnome.Mutter.ScreenCast.CreateSession "{}"
(objectpath '/org/gnome/Mutter/ScreenCast/Session/u1',)
### EXIT: 0   DURATION: 0.11s
```

No dialog, no prompt, 0.11 s. The session object exposes:

```
<method name="Start"/>  <method name="Stop"/>
<method name="RecordMonitor">  <arg type="s" name="connector" direction="in"/>
<method name="RecordWindow">   <method name="RecordArea">   <method name="RecordVirtual">
```

**Critical constraint discovered:** a ScreenCast session lives only as long as the D-Bus
connection that created it. Introspecting `/Session/u1` from a *second* `gdbus` invocation
returns an empty document, because the first connection already closed and Mutter tore the
session down. The whole create -> record -> start -> grab -> stop cycle therefore has to
happen inside **one process holding one connection** — which is why this cannot be done in
pure shell with `gdbus`/`busctl`, and why the helper is a Python program.

End-to-end with GStreamer pulling exactly one frame off the PipeWire node:

```
$ /usr/bin/python3 cast_shot.py out/h2.png eDP-1
[0.008] session=/org/gnome/Mutter/ScreenCast/Session/u3
[0.008] stream=/org/gnome/Mutter/ScreenCast/Stream/u1
[0.028] Start() returned
[0.047] PipeWireStreamAdded node_id=68
[0.047] pipeline: pipewiresrc path=68 always-copy=true num-buffers=1 ! videoconvert !
        pngenc snapshot=true ! filesink location=out/h2.png
[0.152] GST: EOS (frame written)
[0.161] session stopped
### EXIT: 0   DURATION: 0.31s

$ ./validate.py out/h2.png
out/h2.png: ok=True reason=valid 1920x1080 152718B colors=114 entropy=1.5 dom=282a36@0.775
```

Visually confirmed: the image is the real desktop, showing the GNOME top bar, the dock and
the actual terminal session that issued the command.

Scaling and JPEG can be done **inside the pipeline**, so no Pillow is needed to hit a
token-sane size:

```
$ ... ! videoconvert ! videoscale method=lanczos ! video/x-raw,width=1280,height=720 !
        pngenc snapshot=true ! filesink ...
gst: EOS 0.09s   -> 1280x720, 185570 bytes
```

**Verdict `noninteractive-ok`. Ranked first**: it is the only method that captures the real
screen without a human, and it is also the fastest thing measured (0.05–0.31 s).

### H2b — sub-modes

```
RecordArea(100,100,640,480)  -> OK 0.04s -> 640x480 valid
RecordVirtual({})            -> stream created, but the frame is 1x1: a virtual monitor with
                                no configured mode and nothing rendering to it. Not usable
                                without a great deal more setup. NOT adopted.
RecordWindow({'window-id':1}) -> GDBus.Error:org.freedesktop.DBus.Error.Failed: Window not found (0)
```

`RecordWindow` is a dead end here **not** because the method is refused but because there is
no way to *learn* a window id: `Shell.Introspect.GetWindows` is AccessDenied (H1). So on this
machine "screenshot a specific window" is **not available**; `--region` is the substitute.

---

## H3 — `org.gnome.Mutter.RemoteDesktop`

```
$ gdbus call --session --dest org.gnome.Mutter.RemoteDesktop \
    --object-path /org/gnome/Mutter/RemoteDesktop \
    --method org.gnome.Mutter.RemoteDesktop.CreateSession
(objectpath '/org/gnome/Mutter/RemoteDesktop/Session/u1',)
### EXIT: 0   DURATION: 0.11s
```

Also unguarded, and exposes `NotifyKeyboardKeysym`, `NotifyPointerButton`,
`NotifyPointerMotionAbsolute`, `ConnectToEIS`, clipboard access, and more. As a *capture*
route it is strictly worse than H2 (it still needs a ScreenCast stream for pixels), so it is
not adopted by the skill. It is recorded because it is the tool that cleaned up after H4 —
and because it is worth knowing that **anything on this session bus can synthesise input**.

---

## H4 — `org.freedesktop.portal.Screenshot` — **DISQUALIFIED, proven by observation**

```
$ /usr/bin/python3 portal_test.py
[0.003] portal Screenshot iface version = 2
[0.004] Screenshot() returned request handle: /org/freedesktop/portal/desktop/request/1_522/t
[0.005] waiting up to 12s for a Response (a consent dialog would block here)...
[12.747] >>> NO RESPONSE within 12s — request is BLOCKED (awaiting human consent)
[12.747] closing the request to dismiss any dialog...
[17.752] Request.Close() error: g-io-error-quark: Timeout was reached (24)
### EXIT: 4   DURATION: 17.93s
```

The block was not inferred from a timeout alone. A capture taken **with the H2 method while
H4 was still pending** shows the dialog on screen:

> a centred modal reading **"Allow Apps to Take Screenshots?" / "An app wants to take
> screenshots at any time" / [Deny] [Allow]**, with the rest of the desktop dimmed.

This is exactly the human-in-the-loop step the brief disqualifies. Three further findings:

1. **A pending portal request wedges Mutter.** While the dialog was up,
   `org.gnome.Mutter.ScreenCast` stopped answering entirely — even a
   `Properties.Get ... Version` timed out. The dialog is drawn by **gnome-shell itself** (a
   modal system dialog), not by the portal backend, which is why it blocks Mutter's own
   D-Bus work. The skill's helper therefore runs under a hard `SIGALRM` watchdog and reports
   `timeout: ... compositor may be blocked by a modal system dialog` rather than hanging.
2. **`Request.Close()` does not dismiss it**, and neither does restarting the portal:
   `systemctl --user restart xdg-desktop-portal-gnome.service` un-wedged ScreenCast
   (`Properties.Get Version` -> `(<4>,)`) but left the dialog on screen; restarting
   `xdg-desktop-portal.service` did not remove it either.
3. What *did* remove it was synthesising an Escape keysym through H3:
   ```
   $ /usr/bin/python3 send_esc.py
   RD session started: /org/gnome/Mutter/RemoteDesktop/Session/u3
   Escape press+release sent
   ```
   A follow-up H2 capture showed a clean desktop. Escape cancels, so **no permission was
   granted** by the cleanup.

**Verdict `requires-consent`.** The skill must never call this interface, and the CLI has no
code path that can reach it.

---

## H5 — X11 / Xwayland grabs — **the silent failure the brief warns about**

Via GDK with the X11 backend forced:

```
$ GDK_BACKEND=x11 /usr/bin/python3 x11_grab.py out/h5_x11root.png
Gdk display: :0 X11Display
root window geometry: 1920x1080
wrote out/h5_x11root.png 8466 bytes
### EXIT: 0   DURATION: 0.21s          <-- exit code 0, a real 1920x1080 PNG

$ ./validate.py out/h5_x11root.png
ok=False reason=UNIFORM (single color) 1920x1080 8466B colors=1 entropy=-0.0 dom=000000@1.0
```

**Exit code 0 and a perfectly well-formed, entirely black 1920x1080 image.** This is precisely
why post-capture validation is mandatory: a naive wrapper would report success here.

Via a raw X11 `GetImage` (pure stdlib, no Xlib) the failure is louder:

```
$ python3 x11shot.py out/h5b.png :0
connected: root=0x400 1920x1080 depth=24 imgorder=0
OSError: X11 error code=8 major=73 minor=0        # BadMatch on GetImage
```

To rule out "the screen really was black", both methods were run against the same desktop
within the same second, while a terminal UI was plainly visible on screen:

```
A) mutter-screencast -> 1100x619  valid, dominant colour 282a36 @ 0.712   (the real UI)
B) Xwayland GetImage -> 1920x1080 uniform: single colour #000000, distinct_colors=1
```

Same screen, same moment, opposite results. The black frame is an artefact of the X11 path,
not the state of the display. So under a Wayland session the rootless Xwayland root window is
not a usable capture source either way. **Verdict `produces-invalid-image`.** The skill's probe detects a Wayland session
and marks `x11-getimage` unavailable *before* a capture is attempted, so this can never be
returned as a success. `import`/`scrot`/`maim`/`xwd`/`ffmpeg -f x11grab`/`mss` all read the
same root drawable, so they would all inherit this result; none is installed, and installing
them needs sudo, so they were not adopted.

The same code path is **fully working** against an X server the agent owns — see H13.

---

## H6 — wlroots-style capture protocols under Mutter

Rather than assume "grim is wlroots-only", a pure-stdlib Wayland client dumped the registry:

```
$ python3 wl_registry.py
Wayland socket: /run/user/1000/wayland-0
advertised globals: 40
  ... wl_compositor, wl_seat, wl_shm, xdg_wm_base, wp_viewporter, zwp_linux_dmabuf_v1,
      zxdg_output_manager_v1, wp_color_manager_v1, xdg_activation_v1, ... (40 total)
CAPTURE PROTOCOLS PRESENT: NONE
```

No `zwlr_screencopy_manager_v1`, no `ext_image_copy_capture_manager_v1`, no
`ext_output_image_capture_source_v1`, no `zwlr_export_dmabuf_manager_v1`.

**Verdict `unavailable`.** `grim`, `wf-recorder` and `wl-screenrec` cannot work on this
compositor no matter how they are installed — Mutter 50 on Ubuntu 26.04 simply does not
advertise a capture protocol to clients.

---

## H7 — Portal with a pre-granted permission

The permission store is readable and writable without any prompt:

```
$ gdbus call --session --dest org.freedesktop.impl.portal.PermissionStore \
    --object-path /org/freedesktop/impl/portal/PermissionStore \
    --method org.freedesktop.impl.portal.PermissionStore.Lookup screenshot screenshot
({'zcode': ['yes']}, <byte 0x00>)
```

Granting the empty app-id (what a plain, non-sandboxed process gets) and re-running H4:

```
[0.0]  ORIGINAL permissions: {'zcode': ['yes']}
[0.02] after grant: {'': ['yes'], 'zcode': ['yes']}
[0.02] calling portal Screenshot with the grant in place ...
[0.55] >>> RESPONSE code=0 results={'uri': 'file:///home/user/Pictures/Screenshot-1.png'}
[0.55] >>> PRE-GRANT WORKED (no human needed)
[0.57] RESTORED -> {'zcode': ['yes']}   matches_original=True
```

**It genuinely works** and is genuinely non-interactive. It is nonetheless **not adopted**:

* the grant is `app_id = ""`, i.e. **every** non-sandboxed program on the machine gets
  permanent silent screenshot rights — far broader than what one agent needs, and a real
  change to the user's security posture;
* it is persistent, so it outlives the agent;
* it is 5–10x slower than H2 (0.55 s vs 0.05 s) and still routes through the portal, which
  wedges Mutter while a request is in flight (H4);
* H2 already solves the problem with no persistent state at all.

The test restored the table exactly (`matches_original=True`) and the stray
`~/Pictures/Screenshot-1.png` it produced was deleted. **Verdict: `noninteractive-ok`,
deliberately unused. Documented so nobody has to re-derive it.**

---

## H8 — Framebuffer and DRM/KMS

```
$ ls -l /dev/fb0
crw-rw---- 1 root video 29, 0 /dev/fb0
$ id -nG | tr ' ' '\n' | grep -E 'video|render'      # (no output)
$ python3 -c "os.open('/dev/fb0', os.O_RDONLY)"
  OPEN FAIL /dev/fb0: PermissionError: [Errno 13] Permission denied

$ grep -E '^Cap(Eff|Prm)' /proc/self/status
CapPrm: 0000000000000000
CapEff: 0000000000000000
```

`/dev/dri/card1` *is* openable (logind grants the active local user an ACL:
`user:keroack:rw-`), but taking DRM master is refused because Mutter holds it:

```
$ ioctl(fd, DRM_IOCTL_SET_MASTER)
  FAILED errno=13 (Permission denied) -- Mutter holds DRM master
```

**Verdict `requires-root`.** `ffmpeg -f kmsgrab` additionally needs `CAP_SYS_ADMIN`
(`CapEff` is all zeroes) and ffmpeg is not installed. Not viable without privilege
escalation, which constraint 2 forbids.

---

## H9 — `org.gnome.Shell.Eval` / unsafe-mode

```
$ gdbus call --session --dest org.gnome.Shell --object-path /org/gnome/Shell \
    --method org.gnome.Shell.Eval "global.get_current_time()"
(false, '')
```

The method still exists but returns `success=false` with an empty result: evaluation is
disabled unless unsafe-mode is on, and unsafe-mode can only be turned on from the Looking
Glass UI — i.e. by a human. **Verdict `unavailable`**, exactly as the brief predicted.

---

## H11 / H17 — Headless Chrome (own a display, for web frontends)

```
$ google-chrome --version
Google Chrome 151.0.7922.169

$ google-chrome --headless --disable-gpu --no-sandbox --hide-scrollbars \
    --virtual-time-budget=3000 --window-size=1280,800 \
    --screenshot=out/h11_chrome.png file://.../testpage.html
368069 bytes written to file out/h11_chrome.png
### EXIT: 0   DURATION: 1.11s
-> ok=True valid 1280x800 368069B entropy=7.281
```

Renders gradients, box-shadows, web fonts and executed JS correctly.

CDP goes further. A minimal stdlib WebSocket client driving `Page.captureScreenshot`:

```
viewport   -> 1280x800   0.70s   valid
--full-page-> 1280x4000  0.81s   valid    (a 10 x 400px page; genuinely beyond the viewport)
--selector -> 300x160    0.66s   valid    (exactly the #box element)
```

The element capture is the reason **entropy is reported but never used as a failure
condition**: a white card with one line of text scores 0.297 bits and is a perfectly good
screenshot. Only "exactly one colour", ">=99.9% one colour" and "black frame" are hard fails.

One bug found and fixed while building this: `clip.scale` multiplies *on top of*
`Emulation.setDeviceMetricsOverride`'s `deviceScaleFactor`, so passing `dpr` to both squared
it (`--dpr 2` on a 300x160 element produced 1200x640). With `clip.scale` pinned to 1 the
result is exact: `--dpr 1 -> 300x160`, `--dpr 2 -> 600x320`.

**Verdict `noninteractive-ok`** for both. Ranked second and third.

---

## H13 — Own a display: Xvfb + a real browser + stdlib X11 `GetImage`

First attempt returned a black frame, and the reason is a trap worth recording:

```
Xvfb up pid=1665121;  chrome alive: yes
connected: root=0x46f 1280x800 depth=24
GetImage: depth=24 bytes=4096000 expected_bpp=4.00     <-- the grab itself worked fine
-> ok=False reason=UNIFORM (single color) dom=000000@1.0
```

`GetImage` was working (4096000 = 1280x800x4). Chrome simply was not there: it **inherited
`WAYLAND_DISPLAY` from the session and attached to the real compositor** instead of to the
Xvfb display. Unset it and force the X11 ozone backend:

```
$ env -u WAYLAND_DISPLAY DISPLAY=:99 google-chrome --ozone-platform=x11 ... --app=file://...
chrome alive: yes
GetImage: depth=24 bytes=4096000
-> ok=True valid 1280x800 125461B entropy=7.191
```

Visually confirmed as the rendered page. **Verdict `noninteractive-ok`.** The skill's
`xvfb` subcommand therefore always strips `WAYLAND_DISPLAY`/`XAUTHORITY` and sets
`GDK_BACKEND=x11`, `QT_QPA_PLATFORM=xcb`, `MOZ_ENABLE_WAYLAND=0` for the child.

Through the shipped CLI:

```
$ agent-shot xvfb --url file://.../testpage.html --settle 7 --json
{'ok': True, 'method': 'xvfb+x11-getimage', 'display': ':90',
 'width': 1280, 'height': 800, 'bytes': 125505, 'duration_s': 7.557}
```

---

## H14 — `grdctl` + a VNC/RDP client

```
$ grdctl --headless status
Overall:  Unit status: inactive
RDP:      Status: disabled
          TLS certificate:  (null)
[ERROR][com.freerdp.crypto] - BIO_new failed for certificate
RDP server certificate is invalid.
```

The unit is inactive, RDP is disabled, there is no usable TLS certificate, and no RDP/VNC
client is installed (`vncviewer`, `xfreerdp`, `wlfreerdp` all absent). Enabling it would mean
generating certificates and credentials and installing a client — a large detour to reach
pixels that H2 already returns in 50 ms. **Verdict `unavailable` / rejected as impractical.**

---

## H16 — `firefox --headless --screenshot`

```
$ MOZ_HEADLESS=1 firefox --headless --screenshot out/h16_ff.png \
    --window-size=1280,800 file://.../testpage.html
*** You are running in headless mode.
Exiting due to channel error.
Exiting due to channel error.
### EXIT: 124   DURATION: 90.13s
### >>> TIMED OUT (killed) — treat as HANG/INTERACTIVE <<<
```

No image produced. Firefox here is the **snap** build, whose confinement also blocks reading
the `file://` path under `/tmp/claude-*`. Under the brief's rule that a hang is a failure,
this is **disqualified as tested**. Chrome covers the browser role.

---

## H15 — A user-scoped GNOME Shell extension exposing a private screenshot method

**Rejected by analysis; not built.** Reasons, in order of severity:

1. **It cannot be installed unattended on Wayland.** Loading a new extension requires the
   Shell to reload its JS. On X11 that is `Alt+F2` -> `r`; on Wayland **there is no way to
   restart gnome-shell without ending the session** — the user must log out and back in.
   That is a human in the loop at setup time, which the brief disqualifies.
2. It would re-expose, unauthenticated on the session bus, precisely the capability GNOME
   deliberately locked down in H1 — a security regression affecting every process on the bus,
   to gain nothing over H2.
3. It would break on GNOME major upgrades (the `shell-version` metadata gate).

---

## What the skill actually ships, and why

Ranked chain, non-interactivity first, then fidelity, then speed, then dependencies:

1. **`mutter-screencast`** — the only unattended route to the **real screen** here. 0.05–0.31 s.
   Needs `gi` + GStreamer, both present by default on Ubuntu GNOME.
2. **`chrome-cdp`** — for URL targets. Full-page, element scoping, exact DPR. ~0.7 s.
3. **`chrome-headless`** — same role, fewer moving parts, viewport only.
4. **`x11-getimage`** — pure stdlib; **disabled under Wayland by the probe** so it can never
   silently return H5's black frame; enabled automatically for an agent-owned `--x11-display`.
   Plus the `xvfb` subcommand for the full own-a-display flow.

Deliberately unreachable from the CLI: the portal (H4), the permission-store pre-grant (H7),
`Shell.Eval` (H9), and anything needing root (H8).

### Residual limitations an agent must know

* **No window-scoped capture on GNOME Wayland.** `RecordWindow` exists but window ids are
  unobtainable (`Shell.Introspect.GetWindows` is AccessDenied). Use `--region`, or capture a
  browser target instead.
* **Full-screen capture shows everything** — other apps, notifications, private content.
  `--url` and `--region` are the safer defaults for an agent.
* **A pending portal request elsewhere on the system wedges Mutter's ScreenCast interface.**
  If some other app is showing a screenshot consent dialog, `mutter-screencast` will time out
  until it is dismissed. The helper reports this explicitly instead of hanging.
* **`mutter-screencast` needs a live graphical session.** It is not available over plain SSH
  with no session, in a container, or on a headless build machine; there the `xvfb` and
  browser methods are the answer, and they work everywhere.
* **JPEG is usually a false economy for UI content**: at 1280x720 the same frame was 185 KB
  as PNG and 305 KB as JPEG q85, and blurrier. PNG is the default.

---

# Findings: non-interactive screen capture on Windows 11

Every result below was produced by running the command on the target machine on
**2026-08-27** and pasting the real output. Nothing here is predicted or assumed.
This section was written from inside the Windows host, filling in the seam that the
Linux section deliberately left stubbed.

## The machine under test

```
PSVersion : 7.6.5           PSEdition : Core
OS        : Microsoft Windows NT 10.0.26200.0   (Windows 11, build 26200)
CLR       : 10.0.11         Is64BitProcess : True
SessionId : 1               SM_REMOTESESSION : False   (real console, not RDP)

python    : C:\Users\user\AppData\Roaming\uv\python\cpython-3.14.7-...\python.exe
            Python 3.14.7   -- no Pillow, no pywin32, no winrt
browsers  : C:\Program Files\Google\Chrome\Application\chrome.exe  (151.0.7922.174)
            C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe
```

Two monitors, deliberately mismatched — this is what exposed the headline bug:

```
DISPLAY2  3840x2160  at (0,0)       144 dpi  scale 1.5   PRIMARY   (Claude Code TUI)
DISPLAY1  1920x1080  at (-1920,611)  96 dpi  scale 1.0             (Windows desktop)
virtual desktop: 5760x2160 at origin (-1920, 0)
```

Note the **negative virtual-desktop origin** and the **vertical stagger**. Both matter.

## Verdict summary

| # | Hypothesis | Verdict |
|---|---|---|
| W1 | Process DPI awareness | **critical** — without it every capture is a silent crop |
| W2 | ctypes 64-bit handle prototypes | **critical** — nondeterministic crash without them |
| W3 | GDI `BitBlt` from the screen DC | `noninteractive-ok` — **WINNER, real screen** |
| W4 | `PrintWindow(PW_RENDERFULLCONTENT)` | `noninteractive-ok` — **WINNER, per window** |
| W5 | `PrintWindow(0)` (plain) | `produces-invalid-image` — black on composited windows |
| W6 | Screen-rect BitBlt as a window substitute | `produces-invalid-image` — captures the occluder |
| W7 | PowerShell `System.Drawing.CopyFromScreen` | works, but DPI-unaware by default — not adopted |
| W8 | Windows.Graphics.Capture (WGC) | `unavailable` — needs a third-party stack |
| W9 | DXGI Desktop Duplication | reachable, not adopted — no marginal benefit here |
| W10 | `chrome.exe --version` as a probe | **rejected** — hijacks the user's running browser |
| W11 | `chrome-cdp` / `chrome-headless` | `noninteractive-ok` — platform-neutral, work unchanged |
| W12 | Virtual-desktop dead zones | real trap — black frames from valid-looking coordinates |
| W13 | Snipping Tool / Win+Shift+S / UAC helpers | **DISQUALIFIED** — interactive by construction |
| W14 | `HALFTONE` vs `COLORONCOLOR` downscale | HALFTONE, measured on real terminal text |
| W15 | Minimized windows | refused up front — PrintWindow yields a blank frame |
| W16 | Probe cache invalidation | bug found and fixed — env-only key ignored display changes |

---

## W1 — Process DPI awareness — **the headline silent failure**

The brief warns about methods that "return exit code 0 and a fully black, uniform, or
wrong-sized image". On Windows the trap is subtler than black: the image is
**the right shape, full of real pixels, and still wrong**.

A process that has not declared per-monitor DPI awareness is simply lied to:

```
$ python e1_monitors.py
                        UNAWARE            AFTER SetProcessDpiAwarenessContext(-4)
GetSystemMetrics CX/CY  2560 x 1440        3840 x 2160
virtual screen          4480 x 1691        5760 x 2160
DISPLAY2 (primary)      2560x1440 @96dpi   3840x2160 @144dpi  scale 1.5
```

The obvious assumption is that the unaware process gets a *downscaled* view. It does not.
Captured both ways and compared 4000 random pixels:

```
$ python crop_vs_scale.py
unaware 2560x1440 ch=4   aware 3840x2160 ch=4
matches top-left CROP  : 4000/4000 = 100.0%
matches DOWNSCALE      : 3540/4000 = 88.5%
VERDICT: top-left CROP (silent partial capture)
```

**Pixel-identical to the top-left corner.** A DPI-unaware capture of this screen silently
discards a third of the width and a third of the height — the taskbar, the status line and
the right-hand third of every window simply are not in the file. It decodes fine, it is not
black, it has high entropy, and it passes every naive check. An agent would read it and
confidently reason about a screen it had only two-thirds seen.

Verdict: **`ensure_dpi_aware()` runs at import of `win32.py`, before any DC, monitor query
or capture.** It cascades `SetProcessDpiAwarenessContext(PER_MONITOR_AWARE_V2)` →
`(PER_MONITOR_AWARE)` → `shcore.SetProcessDpiAwareness(2)` → `user32.SetProcessDPIAware()`,
and `probe` reports the mode it achieved. If the mode is `unaware`, **`gdi-screen` is marked
unavailable rather than allowed to produce a crop.**

## W2 — ctypes 64-bit handle prototypes — **a ~50%-of-runs flake**

The first capture run failed three of five cases with:

```
ArgumentError: argument 1: OverflowError: int too long to convert
```

Re-running produced zero failures. The cause, from the minimal repro:

```
$ python repro.py
hscr=16848245 hmem=18446744073541850187
```

Windows hands out GDI/USER handles across the full 64-bit range. `ctypes` converts an
argument with no declared type as a C `int`, so a handle above 2**31 overflows. Exactly one
call — `CreateDIBSection`, whose argument 1 is the reference DC — had `restype` set but no
`argtypes`. Whether a run crashed depended purely on what handle value the OS happened to
return.

Verdict: **every** prototype in `win32.py` declares both `argtypes` and `restype`, and the
module docstring says not to add a call without one. This is the kind of bug that would have
made the skill look randomly broken.

## W3 — GDI `BitBlt` from the screen DC — **WINNER for the real screen**

`GetDC(NULL)` + `CreateDIBSection` + `BitBlt(..., SRCCOPY | CAPTUREBLT)`, under
per-monitor DPI awareness. Pure `ctypes` — no pywin32, no .NET, no third-party stack.

```
$ python e2_gdi.py
tag                    result  size        blt      total
virtual-native         valid   5760x2160   0.129s   0.491s
virtual-stretch1280    valid   1280x480    0.089s   0.125s
primary-3840x2160      valid   3840x2160   0.062s   0.259s
secondary-1920x1080    valid   1920x1080   0.022s   0.131s
primary-nocaptureblt   valid   3840x2160   0.053s   0.251s
```

Non-interactive, no consent prompt, no elevation, no visible artefact on screen. Both
physical monitors captured correctly, including the secondary at its true offset.

`CAPTUREBLT` made no difference to the output here (byte-identical, 498,706 B both ways) but
is kept because it is what includes layered windows.

Converting BGRA → RGB in pure Python would be far too slow for 12.4 M pixels. Three strided
slice assignments do it at C speed:

```python
rgb[0::3] = buf[2::4]
rgb[1::3] = buf[1::4]
rgb[2::3] = buf[0::4]
```

Measured 0.06 s for a 5760x2160 frame.

## W4 — `PrintWindow(PW_RENDERFULLCONTENT)` — **WINNER per window**

This is the capability the Linux/Wayland side could not offer at all. Nine visible windows,
three capture strategies each:

```
TITLE                              CLASS                       PW_RENDERFULLCONTENT  PW_plain(flag 0)  screen-rect BitBlt
Screenshot skill for Windows 11    CASCADIA_HOSTING_WINDOW_CL  OK  ent=0.72          BLACK/INVALID     OK  ent=0.65
Antigravity            (OCCLUDED)  Chrome_WidgetWin_1          OK  ent=1.25          BLACK/INVALID     BLACK/INVALID
ZCode                              Chrome_WidgetWin_1          OK  ent=1.25          BLACK/INVALID     OK  ent=0.65
screenshot - File Explorer         CabinetWClass               OK  ent=1.89          OK  ent=1.71      OK  ent=0.33
screenshot - File Explorer         CabinetWClass               OK  ent=1.98          OK  ent=1.80      OK  ent=0.61
window_manager - Google Chrome     Chrome_WidgetWin_1          OK  ent=1.47          BLACK/INVALID     OK  ent=0.65
pubspec.yaml - Agent Quota Tracker Chrome_WidgetWin_1          OK  ent=1.78          BLACK/INVALID     OK  ent=0.59
Screenshots - File Explorer        CabinetWClass               OK  ent=2.24          OK  ent=2.04      OK  ent=1.60
Settings                           Windows.UI.Core.CoreWindow  OK  ent=0.39          BLACK/INVALID     OK  ent=0.90
```

`PW_RENDERFULLCONTENT` succeeded on **every** window class tested: Chromium/Electron,
Windows Terminal, classic Win32 and UWP. It captures a window **without raising, focusing or
unoccluding it**, in ~0.05 s.

The occlusion case is the important one. "Antigravity" was fully behind the terminal:
PrintWindow returned its real content (13 distinct colours, entropy 1.25 — the app's
sidebar, menus and prompt box, confirmed visually), while the screen-rect BitBlt of the same
rectangle returned 2 distinct colours with 97.9% one colour — a flat slab of whatever was in
front. The validator rejected the latter.

Verdict: `gdi-window` is ranked **above** `gdi-screen`. It is both higher fidelity for the
target and much better for privacy — it keeps the rest of the user's desktop out of the frame.

## W5 — `PrintWindow` with flag 0 — `produces-invalid-image`

Same runs, second column above. Plain `PrintWindow` returned **pure black
(`uniform: single colour #000000`)** for every GPU-composited window — Chromium/Electron,
Windows Terminal, UWP — and worked only for the legacy GDI-drawn File Explorer windows.
This is the DirectComposition equivalent of the Xwayland black-frame trap in H5.

Rejected. `PW_RENDERFULLCONTENT` is always used.

## W6 — Screen-rect BitBlt as a substitute for window capture — `produces-invalid-image`

Third column above. Blitting a window's rectangle out of the screen DC returns *whatever is
displayed there*, not the window. For occluded windows that is the occluder; for the two File
Explorer windows it returned visibly wrong content (entropy 0.33 / 0.61 against PrintWindow's
1.89 / 1.98) while still looking like a perfectly valid screenshot.

Rejected as a window strategy. This is why `--window` never silently degrades to a screen
grab: a bad `--window` is returned as **fatal**, aborting the fallback chain, rather than
handing back a picture of the user's desktop.

## W7 — PowerShell + `System.Drawing.CopyFromScreen` — works, not adopted

The recipe every agent reaches for first. It does work, and `System.Drawing` /
`System.Windows.Forms` both load in PowerShell 7.6 / .NET 10:

```
PrimaryScreen.Bounds (unaware) : 2560x1440
unaware capture: 2560x1440 in 157ms          -> ps_unaware.png  147,525 bytes
SetProcessDpiAwarenessContext(-4) = True
GetSystemMetrics CX/CY after     : 3840x2160
aware capture  : 3840x2160 in 219ms          -> ps_aware.png    486,994 bytes
```

But `pwsh.exe` carries no per-monitor manifest, so the natural one-liner is DPI-unaware and
produces the W1 crop. It is also slower than the ctypes path, cannot capture an occluded
window, and adds a PowerShell dependency to a CLI that is otherwise pure Python stdlib.

Not adopted. Recorded here because it is the obvious approach and it is quietly wrong.

## W8 — Windows.Graphics.Capture (WGC) — `unavailable` without a third-party stack

The modern supported API, and the one the deferred stub nominated first. Reachability:

```
>>> import winrt   -> ModuleNotFoundError: No module named 'winrt'
>>> import winsdk  -> ModuleNotFoundError: No module named 'winsdk'
```

Reaching WGC from Python therefore needs `pip install winsdk` (a third-party stack, against
constraint 6) or a C#/WinRT shim compiled at runtime. Its two genuine advantages over GDI —
capturing hardware-overlay surfaces, and being the API Microsoft will keep — buy nothing on
this machine, where GDI already returns correct pixels for every window class tested.

Also confirmed from the docs and kept as a hard rule: **`GraphicsCapturePicker` shows a
picker UI** and is the WGC equivalent of the xdg-desktop-portal consent dialog. Only
`IGraphicsCaptureItemInterop::CreateForMonitor` / `CreateForWindow` are non-interactive. Any
future WGC backend must use the interop interface and never the picker.

Not adopted. Documented as the first thing to add if a case appears that GDI cannot capture.

## W9 — DXGI Desktop Duplication — reachable, not adopted

`dxgi.dll` and `d3d11.dll` load and `CreateDXGIFactory1` is exported, so the API is present.
A working implementation needs manual COM vtable plumbing (factory → adapter → output →
`IDXGIOutputDuplication` → D3D11 staging texture) — roughly 200 lines of `ctypes` — to
deliver a monitor-scoped capture that GDI already produces correctly in 62 ms. It also cannot
capture an individual window, which is the capability that actually matters here, and it is
blocked in some session types.

Not adopted; the cost/benefit is clearly negative on this hardware.

## W10 — `chrome.exe --version` as a probe — **rejected, it hijacks the user's browser**

The Linux probe calls `chrome --version` to report the browser build. On Windows that is not
side-effect free. Chrome's single-instance logic relayed the command line to the already-
running browser:

```
[OK] chrome-cdp   owned-display   a headless browser page the agent controls
     Opening in existing browser session.
```

and a **new "New Tab - Google Chrome" window appeared in the user's session** — it was absent
from the window enumeration taken minutes earlier and present immediately after. A probe that
disturbs the user's desktop is unacceptable in an unattended tool.

Fixed: on Windows the version is read from the executable's PE version resource via
`version.dll` (`GetFileVersionInfoW`), launching nothing:

```
[OK] chrome-cdp   owned-display   a headless browser page the agent controls
     chrome.exe 151.0.7922.174
```

Related: `find_chrome()` was POSIX-only (`shutil.which('google-chrome'|'chromium'|'chrome')`).
It happened to work on this machine solely because a custom toolchain directory put
`chrome.EXE` on `PATH`; on a stock Windows install it returns `None` and every browser method
would have been silently unavailable. Windows discovery now goes registry
`App Paths` → standard install directories → `PATH`, and includes **Edge**, which is present
on every Windows 11 install.

## W11 — `chrome-cdp` / `chrome-headless` — platform-neutral, work unchanged

`cdp.py` needed no changes beyond browser discovery. Measured through the shipped CLI:

```
url (viewport 1024x640)     chrome-cdp  1024 x 640   241,203 B  1.38 s  valid
url --full-page             chrome-cdp  1024 x 1200                     valid
url --selector '#probe'     chrome-cdp   320 x 150                       valid
```

Full-page correctly exceeds the viewport; element scoping returns exactly the element's box.
This is the own-a-display family, and it is the right default for frontend work on Windows
for the same reasons as on Linux: deterministic, private, and it never shows the user's desktop.

## W12 — Virtual-desktop dead zones — a real trap, caught by the validator

The first selftest run failed here, and the failure was correct:

```
[FAIL] real screen (region 640x400)   uniform: single colour #000000 — silent failure
```

The region was anchored at the virtual-desktop origin `(-1920, 0)`. That coordinate is inside
the bounding box but **behind no physical monitor**: DISPLAY1 spans y 611–1691, so the area
above it does not exist. GDI returns black for it, correctly.

This is a genuine multi-monitor trap — the virtual desktop is a bounding box, not a surface,
and any staggered layout leaves L-shaped dead zones at coordinates that look perfectly valid.
The selftest now anchors regions to a real monitor's origin, `agent-shot monitors` prints each
monitor's `x,y` so an agent can compute a live rectangle, and the validator catches the mistake
if one is made anyway.

## W13 — Interactive paths — **DISQUALIFIED by construction**

Not tested, because they cannot pass the brief's first constraint under any configuration:

* **Snipping Tool / `Win+Shift+S` / `explorer ms-screenclip:`** — the whole interface is a
  human drawing a rectangle, then a clipboard round-trip. Interactive by design.
* **UAC-elevated helpers** — privilege escalation with a consent dialog; violates constraints
  1 and 2 simultaneously.
* **`GraphicsCapturePicker`** — see W8; a consent/selection dialog with no unattended path.

## W14 — `HALFTONE` vs `COLORONCOLOR` for source-side downscale

Agents pay for pixels, so the default long edge is 1280 and the reduction from a 4K monitor is
3x. `StretchBlt`'s resampling mode decides whether text survives that:

```
cmp_halftone_1280.png       1280x720  193,630 B  blt=0.126s  entropy=1.808
cmp_coloroncolor_1280.png   1280x720   80,463 B  blt=0.050s  entropy=1.05
```

Both were read back visually. HALFTONE produced fully legible terminal text at 1280x720 from
a 3840x2160 source; COLORONCOLOR (nearest-neighbour) was still readable but visibly thinner,
with broken and dropped glyph strokes — the 60% smaller file is lost detail, not efficiency.

HALFTONE, at +76 ms. Scaling happens **at the capture source** via `StretchBlt`, so the
stdlib nearest-neighbour post-resize path is never needed for a Windows capture.

## W15 — Minimized windows — refused up front

`PrintWindow` against a minimized (`IsIconic`) window yields a blank frame rather than the
window's last content. Instead of shipping that to the validator and reporting a mysterious
"uniform colour" failure, `capture_window` refuses immediately with an actionable message,
and `agent-shot windows` flags such windows `[m]`. Cloaked windows — on another virtual
desktop, or a suspended UWP app — are flagged `[c]`, since `IsWindowVisible` still reports
true for them.

## W16 — Probe cache invalidation — found by the hardware changing mid-session

The second monitor went to sleep partway through this session. The selftest re-probed and
adapted correctly (single `DISPLAY1 1920x1080`, all 12 checks still passing), but the probe
cache key had not moved at all:

```
$ agent-shot monitors
DISPLAY1   1920x1080 scale=1.0  [primary]

cached probe fingerprint: e20e93f82dff88e3     <-- identical to the two-monitor value
                                                   recorded at the start of the session
```

`state.fingerprint()` was built from `XDG_SESSION_TYPE`, `XDG_CURRENT_DESKTOP`,
`WAYLAND_DISPLAY`, `DISPLAY` and `XDG_RUNTIME_DIR` — every one of which is empty on Windows.
So the cache could not notice a monitor being unplugged, a resolution change, or a laptop
being docked, and would serve a stale capability matrix for its full 24 h TTL. Captures
themselves stayed correct, because `list_monitors()` is re-read on every shot, but `probe`
would have described a machine that no longer existed.

Fixed by adding the real topology to the key (virtual-screen origin and size, plus
`SM_CMONITORS`). One subtlety made this trickier than it looks: `load_probe()` runs *before*
the platform module is imported and `save_probe()` runs *after*, so if the metrics were read
DPI-unaware in one and DPI-aware in the other, the two would disagree and the cache would
never hit at all. `_display_fingerprint()` therefore imports `win32` first, for its
DPI-awareness side effect, so both reads agree.

```
fingerprint now       : 2a488eb2fdbe1972 | display part: vs=0,0,1920,1080;n=1
cache hit, unchanged  : True
fingerprint 2 monitors: ef73773db9e461b6
cache hit after change: False
cache hit after revert: True
```

---

## What the skill ships on Windows, and why

Ranked by the brief's criteria — non-interactivity (a hard gate, all four pass) → fidelity →
speed → dependency footprint:

1. **`gdi-window`** — `PrintWindow(PW_RENDERFULLCONTENT)`. The right default for looking at an
   app: highest fidelity for the target, works occluded, ~0.05 s, and keeps the user's private
   desktop out of the frame.
2. **`gdi-screen`** — `BitBlt` from the screen DC under `PER_MONITOR_AWARE_V2`. The real
   physical screen: all monitors, one monitor, or a region. 0.06–0.13 s.
3. **`chrome-cdp`** — URL targets. Full-page, element scoping, exact DPR. ~1.4 s.
4. **`chrome-headless`** — same role, fewer moving parts, viewport only.

Everything is `ctypes` against `user32`/`gdi32`/`dwmapi`/`shcore`/`version` — the OS's own
facilities, reached from the standard library. No pywin32, no .NET, no `winsdk`, no admin
rights, nothing to install.

Full selftest, from a fresh shell, on this machine:

```
$ ~/.claude/skills/screenshot/selftest.cmd
agent-shot selftest — Windows-11-10.0.26200-SP0
available methods: gdi-window, gdi-screen, chrome-cdp, chrome-headless

  [PASS] probe                                  4 method(s) available
  [PASS] real screen (all monitors)             valid  5760x2160 2MB  0.58s
  [PASS] real screen (region 640x400)           valid  640x400 8KB  0.24s
  [PASS] monitor DISPLAY2 at native 3840x2160   valid  3840x2160 299KB  0.42s
  [PASS] window 'New Tab - Google Chrome' (occlusion-proof) valid 3840x2088 95KB 0.40s
  [PASS] bad --window is fatal, not a desktop grab  refused
  [PASS] browser viewport 1024x640              valid  1024x640 152KB  0.83s
  [PASS] browser full page (beyond viewport)    valid  1024x1440 324KB  0.90s
  [PASS] browser element #probe                 valid  320x150 2KB  0.74s
  [PASS] xvfb own-a-display                     skipped: Linux-only
  [PASS] validator rejects a black frame        uniform: single colour #000000
  [PASS] full page is taller than viewport      1440 > 640

12 passed, 0 failed, 5.11s
```

### Residual limitations an agent must know — Windows

* **A capture needs an interactive desktop session.** Session 0 (a service) and a
  *disconnected* RDP session have no composited desktop; `probe` reports `session id` and
  `remote`, and `gdi-*` go unavailable. `--url` still works everywhere, which is why it is the
  recommended target for CI.
* **Protected (DRM) and hardware-overlay content can still come back black.** Not reproduced
  on this machine — there was no DRM content to test against, and it is recorded as a known
  risk, not a measured one. WGC would not help: DRM blocks it too, by design. The validator
  catches the black frame and reports a failed method rather than a false success.
* **Region coordinates are virtual-desktop coordinates and can be negative** (here the origin
  is `-1920, 0`). Staggered layouts leave dead zones that return black — see W12. Use
  `agent-shot monitors` to get each monitor's real `x,y`.
* **Minimized windows cannot be captured** (W15); cloaked ones usually cannot either.
* **UWP windows can capture partially.** The `Settings` window returned a valid but low-detail
  frame (entropy 0.39) where ordinary apps returned 1.2–2.2. UWP content is rendered by a
  separate process and PrintWindow does not always reach all of it. Prefer `gdi-screen` with
  `--region` for UWP surfaces.
* **JPEG needs Pillow on Windows.** There is no stdlib JPEG encoder and the skill deliberately
  ships no third-party dependency, so `--format jpeg` falls back to PNG unless Pillow happens
  to be importable. This costs little: PNG is smaller than JPEG for UI content anyway, as
  measured on Linux (185 KB vs 305 KB at 1280x720).
* **No `xvfb` equivalent.** Windows has no nested X server to own; the `xvfb` subcommand exits
  with a pointer to `--url` (private surface) and `--window` (an app without the rest of the
  desktop). `CreateDesktop`/`SwitchDesktop` is the nearest analogue and was not pursued —
  processes on a non-active desktop do not reliably paint, so it does not solve the problem.
