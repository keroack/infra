"""Image decode / validate / resize. Pure stdlib; uses Pillow only if it happens to be importable.

Validation exists because several capture methods return exit code 0 and a perfectly
well-formed image that is entirely black (Xwayland grabs of Wayland surfaces are the
classic case). See HYPOTHESES.md H5.
"""

import collections
import math
import os
import struct
import zlib

try:
    from PIL import Image as _PILImage

    HAVE_PIL = True
except Exception:
    _PILImage = None
    HAVE_PIL = False


# ---------------------------------------------------------------- PNG codec


def png_chunks(data):
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        return None
    pos, meta, idat = 8, {}, bytearray()
    while pos + 8 <= len(data):
        ln, typ = struct.unpack(">I4s", data[pos : pos + 8])
        pos += 8
        body = data[pos : pos + ln]
        pos += ln + 4
        if typ == b"IHDR":
            w, h, bd, ct = struct.unpack(">IIBB", body[:10])
            meta.update(width=w, height=h, bitdepth=bd, colortype=ct)
        elif typ == b"IDAT":
            idat += body
        elif typ == b"IEND":
            break
    meta["idat"] = bytes(idat)
    meta["fmt"] = "png"
    return meta


def png_rows(meta):
    """Un-filter PNG scanlines. Returns (rows, channels) for 8-bit images, else None."""
    ct, bd, w, h = meta["colortype"], meta["bitdepth"], meta["width"], meta["height"]
    ch = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}.get(ct)
    if ch is None or bd != 8:
        return None
    raw = zlib.decompress(meta["idat"])
    stride = w * ch
    rows, prev, p = [], bytearray(stride), 0
    for _ in range(h):
        if p >= len(raw):
            break
        f = raw[p]
        p += 1
        line = bytearray(raw[p : p + stride])
        p += stride
        if len(line) < stride:
            break
        if f == 1:
            for i in range(ch, stride):
                line[i] = (line[i] + line[i - ch]) & 255
        elif f == 2:
            for i in range(stride):
                line[i] = (line[i] + prev[i]) & 255
        elif f == 3:
            for i in range(stride):
                a = line[i - ch] if i >= ch else 0
                line[i] = (line[i] + ((a + prev[i]) >> 1)) & 255
        elif f == 4:
            for i in range(stride):
                a = line[i - ch] if i >= ch else 0
                b = prev[i]
                c = prev[i - ch] if i >= ch else 0
                pa, pb, pc = abs(b - c), abs(a - c), abs(a + b - 2 * c)
                pr = a if (pa <= pb and pa <= pc) else (b if pb <= pc else c)
                line[i] = (line[i] + pr) & 255
        rows.append(bytes(line))
        prev = line
    return rows, ch


def write_png(path, width, height, rgb_rows, level=6):
    def chunk(t, d):
        return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)

    raw = b"".join(b"\x00" + r for r in rgb_rows)
    blob = (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(raw, level))
        + chunk(b"IEND", b"")
    )
    with open(path, "wb") as fh:
        fh.write(blob)
    return path


def jpeg_dims(data):
    if data[:2] != b"\xff\xd8":
        return None
    pos = 2
    while pos + 4 < len(data):
        if data[pos] != 0xFF:
            pos += 1
            continue
        m = data[pos + 1]
        if m in (0xD8, 0x01) or 0xD0 <= m <= 0xD7:
            pos += 2
            continue
        ln = struct.unpack(">H", data[pos + 2 : pos + 4])[0]
        if 0xC0 <= m <= 0xCF and m not in (0xC4, 0xC8, 0xCC):
            h, w = struct.unpack(">HH", data[pos + 5 : pos + 9])
            return {"fmt": "jpeg", "width": w, "height": h}
        pos += 2 + ln
    return {"fmt": "jpeg", "width": None, "height": None}


# ---------------------------------------------------------------- validation


def validate(path, min_w=8, min_h=8, expect=None):
    """Return a dict describing the image and whether it is a real capture.

    Hard failures (a capture that trips one of these is treated as a FAILED method):
      missing / empty / undecodable / no-dimensions / smaller than min / wrong size
      uniform (exactly one colour) / near-blank (>=99.9% one colour) / black frame

    Entropy is REPORTED but is deliberately NOT a hard gate: a legitimate element-scoped
    capture (a white card with a line of text) is genuinely low-entropy. See HYPOTHESES.md H17c.
    """
    r = {"path": os.path.abspath(path), "ok": False, "reason": None}
    if not os.path.exists(path):
        r["reason"] = "missing"
        return r
    size = os.path.getsize(path)
    r["bytes"] = size
    if size == 0:
        r["reason"] = "empty"
        return r
    with open(path, "rb") as fh:
        data = fh.read()
    meta = png_chunks(data) or jpeg_dims(data)
    if not meta:
        r["reason"] = "undecodable (not PNG or JPEG)"
        return r
    r["format"] = meta["fmt"]
    r["width"], r["height"] = meta.get("width"), meta.get("height")
    if not r["width"] or not r["height"]:
        r["reason"] = "no dimensions in header"
        return r
    if r["width"] < min_w or r["height"] < min_h:
        r["reason"] = "too small: {}x{}".format(r["width"], r["height"])
        return r
    if expect and (r["width"], r["height"]) != tuple(expect):
        r["reason"] = "wrong size: got {}x{} want {}x{}".format(
            r["width"], r["height"], expect[0], expect[1]
        )
        return r

    if meta["fmt"] == "png":
        try:
            got = png_rows(meta)
        except Exception as exc:  # corrupt stream
            r["reason"] = f"png decode failed: {exc}"
            return r
        if got:
            rows, ch = got
            hist, total = collections.Counter(), 0
            ystep = max(1, len(rows) // 48)
            for row in rows[::ystep]:
                npx = len(row) // ch
                xstep = max(1, npx // 48)
                for i in range(0, npx, xstep):
                    hist[row[i * ch : i * ch + min(3, ch)]] += 1
                    total += 1
            if total:
                top, cnt = hist.most_common(1)[0]
                frac = cnt / total
                ent = -sum((c / total) * math.log2(c / total) for c in hist.values())
                r.update(
                    distinct_colors=len(hist),
                    sampled=total,
                    dominant_color=top.hex(),
                    dominant_frac=round(frac, 5),
                    entropy_bits=round(ent, 3),
                )
                if len(hist) <= 1:
                    r["reason"] = f"uniform: single colour #{top.hex()} — silent failure"
                    return r
                if frac >= 0.999:
                    r["reason"] = f"near-blank: {frac * 100:.3f}% is #{top.hex()}"
                    return r
                if top[:3] == b"\x00\x00\x00" and frac > 0.98:
                    r["reason"] = "black frame: %.1f%% pure black" % (frac * 100)
                    return r
    r["ok"] = True
    r["reason"] = "valid"
    return r


# ---------------------------------------------------------------- resizing


def needs_resize(w, h, max_dim):
    return bool(max_dim) and max(w, h) > max_dim


def target_size(w, h, max_dim):
    if not needs_resize(w, h, max_dim):
        return w, h
    if w >= h:
        return max_dim, max(1, round(h * max_dim / w))
    return max(1, round(w * max_dim / h)), max_dim


def resize_file(path, max_dim, fmt="png", quality=85):
    """Downscale in place. Returns (width, height, engine) or None if untouched."""
    with open(path, "rb") as fh:
        head = fh.read(32)
    meta = png_chunks(head + b"") if head[:8] == b"\x89PNG\r\n\x1a\n" else None
    if meta is None:
        with open(path, "rb") as fh:
            meta = png_chunks(fh.read()) or jpeg_dims(fh.read())
    if not meta or not meta.get("width"):
        return None
    w, h = meta["width"], meta["height"]
    tw, th = target_size(w, h, max_dim)
    if (tw, th) == (w, h) and fmt == meta.get("fmt", "png"):
        return w, h, "none"
    if HAVE_PIL:
        im = _PILImage.open(path)
        if (tw, th) != (w, h):
            im = im.resize((tw, th), _PILImage.LANCZOS)
        if fmt == "jpeg":
            im.convert("RGB").save(path, "JPEG", quality=quality, optimize=True)
        else:
            im.convert("RGB").save(path, "PNG", optimize=True)
        return tw, th, "pillow"
    # stdlib fallback: nearest-neighbour on decoded PNG rows (PNG output only)
    if meta.get("fmt") != "png":
        return w, h, "unchanged-no-pil"
    with open(path, "rb") as fh:
        full = png_chunks(fh.read())
    got = png_rows(full)
    if not got:
        return w, h, "unchanged-undecodable"
    rows, ch = got
    out = []
    for y in range(th):
        sy = min(len(rows) - 1, y * h // th)
        srow = rows[sy]
        line = bytearray()
        for x in range(tw):
            sx = (x * w // tw) * ch
            px = srow[sx : sx + 3]
            if len(px) < 3:
                px = (px + b"\x00\x00\x00")[:3]
            line += px
        out.append(bytes(line))
    write_png(path, tw, th, out)
    return tw, th, "stdlib-nearest"
