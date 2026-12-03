"""Pure-stdlib X11 client: connection setup (incl. MIT-MAGIC-COOKIE) + GetImage.

No python-xlib, no ImageMagick, no scrot. Used for agent-owned displays (Xvfb) and
for genuine X11 sessions. On a Wayland session the Xwayland root window is NOT a
valid capture source (see HYPOTHESES.md H5/H5b) — the caller must not use this there.
"""

import os
import socket
import struct

from . import imageio


def _read_xauth(display):
    path = os.environ.get("XAUTHORITY") or os.path.expanduser("~/.Xauthority")
    if not os.path.exists(path):
        return b"", b""
    num = display.split(":")[-1].split(".")[0]
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError:
        return b"", b""
    p, exact, wild = 0, None, None
    while p + 2 <= len(raw):
        p += 2  # family
        out = []
        for _ in range(4):
            if p + 2 > len(raw):
                break
            n = struct.unpack(">H", raw[p : p + 2])[0]
            p += 2
            out.append(raw[p : p + n])
            p += n
        if len(out) != 4:
            break
        _addr, dnum, name, data = out
        if name != b"MIT-MAGIC-COOKIE-1":
            continue
        d = dnum.decode("ascii", "ignore")
        if d == num and exact is None:
            exact = (name, data)
        elif d == "" and wild is None:
            wild = (name, data)
    return exact or wild or (b"", b"")


class X11Error(Exception):
    pass


class X11:
    def __init__(self, display=None, timeout=8.0):
        self.display = display or os.environ.get("DISPLAY") or ":0"
        host, _, rest = self.display.partition(":")
        self.host, self.dnum = host, rest.split(".")[0] or "0"
        self.timeout = timeout
        self.sock = None
        self._connect()

    def _open(self):
        if self.host:
            s = socket.socket()
            s.connect((self.host, 6000 + int(self.dnum)))
        else:
            s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            s.connect(f"/tmp/.X11-unix/X{self.dnum}")
        s.settimeout(self.timeout)
        return s

    def _recvn(self, sock, n):
        buf = b""
        while len(buf) < n:
            c = sock.recv(min(n - len(buf), 1 << 20))
            if not c:
                raise X11Error("connection closed")
            buf += c
        return buf

    def _handshake(self, sock, name, data):
        pad = lambda n: (4 - n % 4) % 4  # noqa: E731
        req = struct.pack("<BBHHHH", 0x6C, 0, 11, 0, len(name), len(data)) + b"\0\0"
        req += name + b"\0" * pad(len(name)) + data + b"\0" * pad(len(data))
        sock.sendall(req)
        hdr = self._recvn(sock, 8)
        body = self._recvn(sock, struct.unpack("<H", hdr[6:8])[0] * 4)
        return hdr[0], hdr[1], body

    def _connect(self):
        s = self._open()
        name, data = _read_xauth(self.display)
        status, rlen, body = self._handshake(s, name, data)
        if status != 1 and (name or data):
            # server may want no auth at all (Xvfb started without -auth)
            try:
                s.close()
            except OSError:
                pass
            s = self._open()
            status, rlen, body = self._handshake(s, b"", b"")
        if status != 1:
            raise X11Error("X11 setup rejected: {}".format(body[:rlen].decode("latin1")))
        (
            _rel,
            _base,
            _mask,
            _mbuf,
            vlen,
            _mreq,
            _nscr,
            nfmt,
            self.byte_order,
            _bo,
            _bu,
            _bp,
            _mink,
            _maxk,
        ) = struct.unpack("<IIIIHHBBBBBBBB", body[0:28])
        p = 32 + vlen + ((4 - vlen % 4) % 4) + 8 * nfmt
        (
            self.root,
            _cmap,
            _wp,
            _bp2,
            _in,
            self.width,
            self.height,
            _wmm,
            _hmm,
            _mini,
            _maxi,
            _vis,
            _bs,
            _su,
            self.depth,
            _nd,
        ) = struct.unpack("<IIIIIHHHHHHIBBBB", body[p : p + 40])
        self.sock = s

    def get_image(self, x=0, y=0, width=None, height=None, drawable=None):
        width = self.width if width is None else width
        height = self.height if height is None else height
        drawable = self.root if drawable is None else drawable
        req = struct.pack("<BBHIhhHHI", 73, 2, 5, drawable, x, y, width, height, 0xFFFFFFFF)
        self.sock.sendall(req)
        hdr = self._recvn(self.sock, 32)
        if hdr[0] == 0:
            codes = {
                1: "BadRequest",
                2: "BadValue",
                3: "BadWindow",
                4: "BadPixmap",
                8: "BadMatch",
                9: "BadDrawable",
                10: "BadAccess",
                11: "BadAlloc",
            }
            raise X11Error(
                f"GetImage failed: {codes.get(hdr[1], 'error')} (code {hdr[1]}) — the root "
                "window of a rootless Xwayland server is not a capturable drawable"
            )
        n = struct.unpack("<I", hdr[4:8])[0] * 4
        return hdr[1], self._recvn(self.sock, n), width, height

    def close(self):
        try:
            if self.sock:
                self.sock.close()
        except OSError:
            pass


def capture_to_png(out_path, display=None, x=0, y=0, width=None, height=None):
    """Grab the root window (or a region of it) and write a PNG. Returns (w, h)."""
    c = X11(display)
    try:
        _depth, data, w, h = c.get_image(x, y, width, height)
    finally:
        c.close()
    if w * h == 0:
        raise X11Error("zero-sized grab")
    bpp = len(data) // (w * h)
    rows = []
    if bpp == 4:
        for yy in range(h):
            line = data[yy * w * 4 : (yy + 1) * w * 4]
            rows.append(
                bytes(
                    b for i in range(0, len(line), 4) for b in (line[i + 2], line[i + 1], line[i])
                )
            )
    elif bpp == 3:
        for yy in range(h):
            line = data[yy * w * 3 : (yy + 1) * w * 3]
            rows.append(
                bytes(
                    b for i in range(0, len(line), 3) for b in (line[i + 2], line[i + 1], line[i])
                )
            )
    else:
        raise X11Error(f"unsupported bytes-per-pixel: {bpp}")
    imageio.write_png(out_path, w, h, rows)
    return w, h


def probe(display=None):
    """Cheap reachability check. Returns (ok, info_or_error)."""
    try:
        c = X11(display)
    except Exception as exc:
        return False, str(exc)
    info = f"{c.width}x{c.height} depth={c.depth}"
    c.close()
    return True, info
