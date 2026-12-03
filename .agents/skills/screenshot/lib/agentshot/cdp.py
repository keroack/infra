"""Minimal stdlib Chrome DevTools Protocol client over a hand-rolled WebSocket.

Gives the agent what `--headless --screenshot` cannot: true full-page capture
(beyond the viewport), CSS-selector element scoping, and deviceScaleFactor control.
Requires only a Chrome/Chromium binary and the Python standard library.
"""

import base64
import json
import os
import secrets
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request

from .temporary import temporary_root


class TargetError(Exception):
    """The TARGET is wrong (unreachable URL, missing selector) rather than the METHOD.

    Falling back to another capture method cannot fix this, so it must abort the chain
    instead of letting a slower method return Chrome's own error page as a 'success'."""


class WS:
    def __init__(self, url, timeout=20):
        assert url.startswith("ws://")
        rest = url[5:]
        hostport, _, path = rest.partition("/")
        host, _, port = hostport.partition(":")
        self.s = socket.create_connection((host, int(port or 80)), timeout=timeout)
        self.s.settimeout(timeout)
        key = base64.b64encode(secrets.token_bytes(16)).decode()
        req = (
            f"GET /{path} HTTP/1.1\r\nHost: {hostport}\r\nUpgrade: websocket\r\n"
            f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        )
        self.s.sendall(req.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            c = self.s.recv(4096)
            if not c:
                raise OSError("ws handshake eof")
            buf += c
        if b"101" not in buf.split(b"\r\n")[0]:
            raise OSError(f"ws upgrade failed: {buf[:120]!r}")
        self.buf = buf.split(b"\r\n\r\n", 1)[1]
        self._id = 0

    def _recv(self, n):
        while len(self.buf) < n:
            c = self.s.recv(max(4096, n - len(self.buf)))
            if not c:
                raise OSError("ws eof")
            self.buf += c
        out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def send(self, obj):
        data = json.dumps(obj).encode()
        hdr = bytearray([0x81])
        n = len(data)
        mask = secrets.token_bytes(4)
        if n < 126:
            hdr.append(0x80 | n)
        elif n < 65536:
            hdr.append(0x80 | 126)
            hdr += struct.pack(">H", n)
        else:
            hdr.append(0x80 | 127)
            hdr += struct.pack(">Q", n)
        hdr += mask
        self.s.sendall(bytes(hdr) + bytes(b ^ mask[i % 4] for i, b in enumerate(data)))

    def recv(self):
        while True:
            h = self._recv(2)
            op = h[0] & 0x0F
            masked = h[1] & 0x80
            ln = h[1] & 0x7F
            if ln == 126:
                ln = struct.unpack(">H", self._recv(2))[0]
            elif ln == 127:
                ln = struct.unpack(">Q", self._recv(8))[0]
            mk = self._recv(4) if masked else None
            payload = self._recv(ln)
            if mk:
                payload = bytes(b ^ mk[i % 4] for i, b in enumerate(payload))
            if op == 0x8:
                raise OSError("ws closed by peer")
            if op in (0x9, 0xA):
                continue
            return payload

    def call(self, method, params=None, timeout=30):
        self._id += 1
        mid = self._id
        self.send({"id": mid, "method": method, "params": params or {}})
        t0 = time.time()
        while time.time() - t0 < timeout:
            msg = json.loads(self.recv())
            if msg.get("id") == mid:
                if "error" in msg:
                    raise RuntimeError(f"CDP {method}: {msg['error']}")
                return msg.get("result", {})
        raise TimeoutError(f"CDP {method} timed out")

    def close(self):
        try:
            self.s.close()
        except OSError:
            pass


def find_chrome():
    """Locate a Chromium-family browser. Platform-neutral by design: this is the
    one method family that works identically everywhere."""
    if sys.platform == "win32":
        # chrome.exe is normally NOT on PATH on Windows, so PATH is the last resort
        # rather than the first. The App Paths registry key is what the shell itself
        # uses, and Edge is present on every Windows 11 install as a guaranteed
        # fallback.
        try:
            import winreg

            for hive in (winreg.HKEY_CURRENT_USER, winreg.HKEY_LOCAL_MACHINE):
                for exe in ("chrome.exe", "msedge.exe"):
                    try:
                        key = rf"SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\{exe}"
                        with winreg.OpenKey(hive, key) as k:
                            p = winreg.QueryValue(k, None)
                        if p and os.path.exists(p):
                            return p
                    except OSError:
                        continue
        except ImportError:
            pass
        for base in (
            os.environ.get("ProgramFiles"),
            os.environ.get("ProgramFiles(x86)"),
            os.environ.get("LOCALAPPDATA"),
        ):
            if not base:
                continue
            for rel in (
                r"Google\Chrome\Application\chrome.exe",
                r"Google\Chrome Beta\Application\chrome.exe",
                r"Chromium\Application\chrome.exe",
                r"Microsoft\Edge\Application\msedge.exe",
            ):
                p = os.path.join(base, rel)
                if os.path.exists(p):
                    return p
        for c in ("chrome.exe", "msedge.exe", "chromium.exe", "chrome", "msedge"):
            p = shutil.which(c)
            if p:
                return p
        return None
    for c in ("google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"):
        p = shutil.which(c)
        if p:
            return p
    return None


def capture(
    url,
    out,
    width=1280,
    height=800,
    full_page=False,
    selector=None,
    dpr=1.0,
    settle=0.3,
    fmt="png",
    quality=85,
    timeout=45,
):
    chrome = find_chrome()
    if not chrome:
        raise RuntimeError("no chrome/chromium binary found")
    prof = tempfile.mkdtemp(prefix="screenshot-cdp.", dir=temporary_root())
    env = dict(os.environ)
    env.pop("WAYLAND_DISPLAY", None)
    args = [
        chrome,
        "--headless",
        "--disable-gpu",
        "--no-sandbox",
        "--no-first-run",
        "--no-default-browser-check",
        "--disable-extensions",
        "--hide-scrollbars",
        "--disable-features=Translate,MediaRouter",
        "--remote-debugging-port=0",
        f"--user-data-dir={prof}",
        f"--window-size={width},{height}",
        "about:blank",
    ]
    proc = subprocess.Popen(args, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        pf = os.path.join(prof, "DevToolsActivePort")
        port = None
        t0 = time.time()
        while time.time() - t0 < 20:
            if os.path.exists(pf):
                try:
                    txt = open(pf).read().split("\n")
                    if len(txt) >= 2 and txt[0].strip():
                        port = int(txt[0].strip())
                        break
                except OSError, ValueError:
                    pass
            time.sleep(0.1)
        if not port:
            raise RuntimeError("chrome never reported a devtools port")
        vurl = f"http://127.0.0.1:{port}/json/version"
        with urllib.request.urlopen(vurl, timeout=10) as r:
            ver = json.load(r)
        ws = WS(ver["webSocketDebuggerUrl"])
        try:
            ws.call("Target.setDiscoverTargets", {"discover": True})
            tgt = ws.call("Target.createTarget", {"url": "about:blank"})["targetId"]
            sess = ws.call("Target.attachToTarget", {"targetId": tgt, "flatten": True})["sessionId"]

            def sc(method, params=None):
                ws._id += 1
                mid = ws._id
                ws.send({"id": mid, "method": method, "params": params or {}, "sessionId": sess})
                t = time.time()
                while time.time() - t < 40:
                    m = json.loads(ws.recv())
                    if m.get("id") == mid:
                        if "error" in m:
                            raise RuntimeError(f"{method}: {m['error']}")
                        return m.get("result", {})
                raise TimeoutError(method)

            sc("Page.enable")
            sc("Runtime.enable")
            sc(
                "Emulation.setDeviceMetricsOverride",
                {"width": width, "height": height, "deviceScaleFactor": dpr, "mobile": False},
            )
            nav = sc("Page.navigate", {"url": url})
            # Chrome renders its own "site can't be reached" page on failure, which is a
            # perfectly valid-looking screenshot. Treat a navigation error as a failure.
            if nav.get("errorText"):
                raise TargetError("navigation failed: {} ({})".format(nav["errorText"], url))
            t = time.time()
            while time.time() - t < 25:
                r = sc(
                    "Runtime.evaluate", {"expression": "document.readyState", "returnByValue": True}
                )
                if r.get("result", {}).get("value") in ("interactive", "complete"):
                    break
                time.sleep(0.15)
            time.sleep(settle)
            params = {"format": fmt, "captureBeyondViewport": bool(full_page or selector)}
            if fmt == "jpeg":
                params["quality"] = quality
            if selector:
                r = sc(
                    "Runtime.evaluate",
                    {
                        "expression": (
                            "(()=>{const e=document.querySelector("
                            f"{json.dumps(selector)});if(!e)return null;"
                            "const r=e.getBoundingClientRect();return JSON.stringify("
                            "{x:r.x+scrollX,y:r.y+scrollY,width:r.width,height:r.height});})()"
                        ),
                        "returnByValue": True,
                    },
                )
                v = r.get("result", {}).get("value")
                if not v:
                    raise TargetError(f"selector matched no element: {selector}")
                b = json.loads(v)
                # clip.scale multiplies on top of deviceScaleFactor, which is already
                # set to dpr above; using dpr here too would square the scaling.
                params["clip"] = {
                    "x": b["x"],
                    "y": b["y"],
                    "width": b["width"],
                    "height": b["height"],
                    "scale": 1,
                }
            elif full_page:
                m = sc("Page.getLayoutMetrics")
                cs = m.get("cssContentSize") or m.get("contentSize")
                params["clip"] = {
                    "x": 0,
                    "y": 0,
                    "width": cs["width"],
                    "height": cs["height"],
                    "scale": 1,
                }
            data = sc("Page.captureScreenshot", params)["data"]
            with open(out, "wb") as f:
                f.write(base64.b64decode(data))
            return out
        finally:
            ws.close()
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=8)
        except subprocess.TimeoutExpired:
            proc.kill()
        shutil.rmtree(prof, ignore_errors=True)


def _win_file_version(path):
    """Read a PE file's version resource. On Windows `chrome.exe --version` is NOT
    a safe probe: Chrome's single-instance logic relays the command line to an
    already-running browser, which prints 'Opening in existing browser session.'
    and pops a New Tab window in the user's face. Read the version off disk instead."""
    try:
        import ctypes
        from ctypes import wintypes

        ver = ctypes.WinDLL("version", use_last_error=True)
        ver.GetFileVersionInfoSizeW.restype = wintypes.DWORD
        ver.GetFileVersionInfoSizeW.argtypes = [wintypes.LPCWSTR, ctypes.POINTER(wintypes.DWORD)]
        ver.GetFileVersionInfoW.restype = wintypes.BOOL
        ver.GetFileVersionInfoW.argtypes = [
            wintypes.LPCWSTR,
            wintypes.DWORD,
            wintypes.DWORD,
            ctypes.c_void_p,
        ]
        ver.VerQueryValueW.restype = wintypes.BOOL
        ver.VerQueryValueW.argtypes = [
            ctypes.c_void_p,
            wintypes.LPCWSTR,
            ctypes.POINTER(ctypes.c_void_p),
            ctypes.POINTER(wintypes.UINT),
        ]
        dummy = wintypes.DWORD()
        size = ver.GetFileVersionInfoSizeW(path, ctypes.byref(dummy))
        if not size:
            return None
        buf = ctypes.create_string_buffer(size)
        if not ver.GetFileVersionInfoW(path, 0, size, buf):
            return None
        block = ctypes.c_void_p()
        ln = wintypes.UINT()
        if not ver.VerQueryValueW(buf, "\\", ctypes.byref(block), ctypes.byref(ln)):
            return None

        class FIXEDFILEINFO(ctypes.Structure):
            _fields_ = [
                ("dwSignature", wintypes.DWORD),
                ("dwStrucVersion", wintypes.DWORD),
                ("dwFileVersionMS", wintypes.DWORD),
                ("dwFileVersionLS", wintypes.DWORD),
                ("dwProductVersionMS", wintypes.DWORD),
                ("dwProductVersionLS", wintypes.DWORD),
                ("dwFileFlagsMask", wintypes.DWORD),
                ("dwFileFlags", wintypes.DWORD),
                ("dwFileOS", wintypes.DWORD),
                ("dwFileType", wintypes.DWORD),
                ("dwFileSubtype", wintypes.DWORD),
                ("dwFileDateMS", wintypes.DWORD),
                ("dwFileDateLS", wintypes.DWORD),
            ]

        ffi = ctypes.cast(block, ctypes.POINTER(FIXEDFILEINFO)).contents
        return (
            f"{ffi.dwFileVersionMS >> 16}.{ffi.dwFileVersionMS & 0xFFFF}."
            f"{ffi.dwFileVersionLS >> 16}.{ffi.dwFileVersionLS & 0xFFFF}"
        )
    except Exception:
        return None


def probe():
    """Return (ok, info) for the headless-browser methods.

    Must have NO side effects on the user's session -- see _win_file_version.
    """
    b = find_chrome()
    if not b:
        return False, (
            "no chrome/chromium/edge binary found"
            if sys.platform == "win32"
            else "no chrome/chromium binary on PATH"
        )
    if sys.platform == "win32":
        v = _win_file_version(b)
        return True, (f"{os.path.basename(b)} {v}" if v else b)
    try:
        out = subprocess.run([b, "--version"], capture_output=True, text=True, timeout=20)
        return True, (out.stdout or out.stderr).strip() or b
    except Exception as exc:
        return False, f"{b}: {exc}"


def screenshot_simple(url, out, width=1280, height=800, timeout=60, settle_ms=1500):
    """`chrome --headless --screenshot`: fewer moving parts than CDP, viewport only."""
    b = find_chrome()
    if not b:
        raise RuntimeError("no chrome/chromium binary found")
    prof = tempfile.mkdtemp(prefix="screenshot-chrome.", dir=temporary_root())
    env = dict(os.environ)
    env.pop("WAYLAND_DISPLAY", None)
    try:
        cmd = [
            b,
            "--headless",
            "--disable-gpu",
            "--no-sandbox",
            "--no-first-run",
            "--no-default-browser-check",
            "--hide-scrollbars",
            "--disable-features=Translate,MediaRouter",
            f"--virtual-time-budget={settle_ms}",
            f"--user-data-dir={prof}",
            f"--window-size={width},{height}",
            f"--screenshot={out}",
            url,
        ]
        r = subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=timeout)
        if not os.path.exists(out):
            raise RuntimeError((r.stderr or r.stdout or "chrome produced no file").strip()[:400])
        return out
    finally:
        shutil.rmtree(prof, ignore_errors=True)
