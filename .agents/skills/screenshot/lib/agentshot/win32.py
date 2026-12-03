"""Win32 capture primitives via ctypes. No pywin32, no .NET, no third-party stack.

Everything here is the OS's own facility reached through the standard library:
GDI (BitBlt/StretchBlt/PrintWindow), DWM for true window bounds, and the
per-monitor DPI APIs.

Two traps this module exists to close, both measured on real hardware
(see HYPOTHESES.md W1 and W2):

1. DPI. A process that is not per-monitor-DPI-aware is told the primary monitor
   is 2560x1440 when it is physically 3840x2160. A capture taken on that lie is
   not a downscale -- it is a TOP-LEFT CROP, pixel-identical to the real screen's
   upper-left 2560x1440 and silently missing a third of the width and height. It
   looks like a perfectly good screenshot. `ensure_dpi_aware()` must therefore run
   before any DC, monitor query or capture, which is why it runs at import.

2. 64-bit handles. GDI/USER handles routinely come back above 2**31
   (an observed HDC: 18446744073541850187). ctypes defaults an undeclared argument
   to C int, so ONE missing argtypes turns into a nondeterministic
   "OverflowError: int too long to convert" on roughly half of runs. Every
   prototype below is therefore declared explicitly. Do not add a call without one.
"""

import ctypes
import sys
from ctypes import wintypes

from . import imageio

if sys.platform != "win32":  # pragma: no cover - imported only on Windows
    raise ImportError("agentshot.win32 is Windows-only")

user32 = ctypes.WinDLL("user32", use_last_error=True)
gdi32 = ctypes.WinDLL("gdi32", use_last_error=True)
try:
    shcore = ctypes.WinDLL("shcore", use_last_error=True)
except OSError:
    shcore = None
try:
    dwmapi = ctypes.WinDLL("dwmapi", use_last_error=True)
except OSError:
    dwmapi = None

HDC = wintypes.HDC
HWND = wintypes.HWND
HBITMAP = wintypes.HBITMAP
HGDIOBJ = wintypes.HGDIOBJ

SRCCOPY = 0x00CC0020
CAPTUREBLT = 0x40000000
HALFTONE = 4
DIB_RGB_COLORS = 0
BI_RGB = 0
PW_CLIENTONLY = 0x00000001
PW_RENDERFULLCONTENT = 0x00000002
DI_NORMAL = 0x0003
CURSOR_SHOWING = 0x00000001
DWMWA_EXTENDED_FRAME_BOUNDS = 9
DWMWA_CLOAKED = 14
MONITORINFOF_PRIMARY = 1

SM_XVIRTUALSCREEN, SM_YVIRTUALSCREEN = 76, 77
SM_CXVIRTUALSCREEN, SM_CYVIRTUALSCREEN = 78, 79

# ------------------------------------------------------------------ prototypes

user32.GetDC.restype = HDC
user32.GetDC.argtypes = [HWND]
user32.ReleaseDC.restype = ctypes.c_int
user32.ReleaseDC.argtypes = [HWND, HDC]
user32.GetSystemMetrics.restype = ctypes.c_int
user32.GetSystemMetrics.argtypes = [ctypes.c_int]
user32.PrintWindow.restype = wintypes.BOOL
user32.PrintWindow.argtypes = [HWND, HDC, wintypes.UINT]
user32.IsWindowVisible.restype = wintypes.BOOL
user32.IsWindowVisible.argtypes = [HWND]
user32.IsIconic.restype = wintypes.BOOL
user32.IsIconic.argtypes = [HWND]
user32.IsWindow.restype = wintypes.BOOL
user32.IsWindow.argtypes = [HWND]
user32.GetWindowTextW.restype = ctypes.c_int
user32.GetWindowTextW.argtypes = [HWND, wintypes.LPWSTR, ctypes.c_int]
user32.GetClassNameW.restype = ctypes.c_int
user32.GetClassNameW.argtypes = [HWND, wintypes.LPWSTR, ctypes.c_int]
user32.GetWindowRect.restype = wintypes.BOOL
user32.GetWindowRect.argtypes = [HWND, ctypes.POINTER(wintypes.RECT)]
user32.GetWindowThreadProcessId.restype = wintypes.DWORD
user32.GetWindowThreadProcessId.argtypes = [HWND, ctypes.POINTER(wintypes.DWORD)]
user32.GetForegroundWindow.restype = HWND
user32.GetForegroundWindow.argtypes = []
user32.GetMonitorInfoW.restype = wintypes.BOOL
user32.GetMonitorInfoW.argtypes = [wintypes.HMONITOR, ctypes.c_void_p]
user32.GetCursorInfo.restype = wintypes.BOOL
user32.GetCursorInfo.argtypes = [ctypes.c_void_p]
user32.GetIconInfo.restype = wintypes.BOOL
user32.GetIconInfo.argtypes = [wintypes.HANDLE, ctypes.c_void_p]
user32.DrawIconEx.restype = wintypes.BOOL
user32.DrawIconEx.argtypes = [
    HDC,
    ctypes.c_int,
    ctypes.c_int,
    wintypes.HANDLE,
    ctypes.c_int,
    ctypes.c_int,
    wintypes.UINT,
    wintypes.HBRUSH,
    wintypes.UINT,
]

gdi32.CreateCompatibleDC.restype = HDC
gdi32.CreateCompatibleDC.argtypes = [HDC]
gdi32.CreateDIBSection.restype = HBITMAP
gdi32.CreateDIBSection.argtypes = [
    HDC,
    ctypes.c_void_p,
    wintypes.UINT,
    ctypes.POINTER(ctypes.c_void_p),
    wintypes.HANDLE,
    wintypes.DWORD,
]
gdi32.SelectObject.restype = HGDIOBJ
gdi32.SelectObject.argtypes = [HDC, HGDIOBJ]
gdi32.DeleteObject.restype = wintypes.BOOL
gdi32.DeleteObject.argtypes = [HGDIOBJ]
gdi32.DeleteDC.restype = wintypes.BOOL
gdi32.DeleteDC.argtypes = [HDC]
gdi32.BitBlt.restype = wintypes.BOOL
gdi32.BitBlt.argtypes = [
    HDC,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    HDC,
    ctypes.c_int,
    ctypes.c_int,
    wintypes.DWORD,
]
gdi32.StretchBlt.restype = wintypes.BOOL
gdi32.StretchBlt.argtypes = [
    HDC,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    HDC,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    ctypes.c_int,
    wintypes.DWORD,
]
gdi32.SetStretchBltMode.restype = ctypes.c_int
gdi32.SetStretchBltMode.argtypes = [HDC, ctypes.c_int]
gdi32.SetBrushOrgEx.restype = wintypes.BOOL
gdi32.SetBrushOrgEx.argtypes = [HDC, ctypes.c_int, ctypes.c_int, ctypes.c_void_p]

if dwmapi is not None:
    dwmapi.DwmGetWindowAttribute.restype = ctypes.c_long
    dwmapi.DwmGetWindowAttribute.argtypes = [HWND, wintypes.DWORD, ctypes.c_void_p, wintypes.DWORD]


class BITMAPINFOHEADER(ctypes.Structure):
    _fields_ = [
        ("biSize", wintypes.DWORD),
        ("biWidth", ctypes.c_long),
        ("biHeight", ctypes.c_long),
        ("biPlanes", wintypes.WORD),
        ("biBitCount", wintypes.WORD),
        ("biCompression", wintypes.DWORD),
        ("biSizeImage", wintypes.DWORD),
        ("biXPelsPerMeter", ctypes.c_long),
        ("biYPelsPerMeter", ctypes.c_long),
        ("biClrUsed", wintypes.DWORD),
        ("biClrImportant", wintypes.DWORD),
    ]


class BITMAPINFO(ctypes.Structure):
    _fields_ = [("bmiHeader", BITMAPINFOHEADER), ("bmiColors", wintypes.DWORD * 3)]


class MONITORINFOEXW(ctypes.Structure):
    _fields_ = [
        ("cbSize", wintypes.DWORD),
        ("rcMonitor", wintypes.RECT),
        ("rcWork", wintypes.RECT),
        ("dwFlags", wintypes.DWORD),
        ("szDevice", wintypes.WCHAR * 32),
    ]


class CURSORINFO(ctypes.Structure):
    _fields_ = [
        ("cbSize", wintypes.DWORD),
        ("flags", wintypes.DWORD),
        ("hCursor", wintypes.HANDLE),
        ("ptScreenPos", wintypes.POINT),
    ]


class ICONINFO(ctypes.Structure):
    _fields_ = [
        ("fIcon", wintypes.BOOL),
        ("xHotspot", wintypes.DWORD),
        ("yHotspot", wintypes.DWORD),
        ("hbmMask", HBITMAP),
        ("hbmColor", HBITMAP),
    ]


MONITORENUMPROC = ctypes.WINFUNCTYPE(
    wintypes.BOOL, wintypes.HMONITOR, HDC, ctypes.POINTER(wintypes.RECT), wintypes.LPARAM
)
WNDENUMPROC = ctypes.WINFUNCTYPE(wintypes.BOOL, HWND, wintypes.LPARAM)
user32.EnumDisplayMonitors.restype = wintypes.BOOL
user32.EnumDisplayMonitors.argtypes = [HDC, ctypes.c_void_p, MONITORENUMPROC, wintypes.LPARAM]
user32.EnumWindows.restype = wintypes.BOOL
user32.EnumWindows.argtypes = [WNDENUMPROC, wintypes.LPARAM]

# ------------------------------------------------------------------- DPI

_DPI_MODE = None


def ensure_dpi_aware():
    """Make this process per-monitor-DPI-aware. Must happen before any DC or
    monitor query; see the module docstring. Returns the mode actually achieved."""
    global _DPI_MODE
    if _DPI_MODE is not None:
        return _DPI_MODE
    fn = getattr(user32, "SetProcessDpiAwarenessContext", None)
    if fn is not None:
        fn.restype = wintypes.BOOL
        fn.argtypes = [ctypes.c_void_p]
        # -4 == DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (Windows 10 1703+)
        if fn(ctypes.c_void_p(-4)):
            _DPI_MODE = "per-monitor-v2"
            return _DPI_MODE
        if fn(ctypes.c_void_p(-3)):  # PER_MONITOR_AWARE
            _DPI_MODE = "per-monitor"
            return _DPI_MODE
    if shcore is not None and hasattr(shcore, "SetProcessDpiAwareness"):
        shcore.SetProcessDpiAwareness.restype = ctypes.c_long
        shcore.SetProcessDpiAwareness.argtypes = [ctypes.c_int]
        if shcore.SetProcessDpiAwareness(2) == 0:  # PROCESS_PER_MONITOR_DPI_AWARE
            _DPI_MODE = "per-monitor-shcore"
            return _DPI_MODE
    if hasattr(user32, "SetProcessDPIAware"):
        user32.SetProcessDPIAware.restype = wintypes.BOOL
        user32.SetProcessDPIAware.argtypes = []
        if user32.SetProcessDPIAware():
            _DPI_MODE = "system-aware"  # correct on single-DPI setups only
            return _DPI_MODE
    _DPI_MODE = "unaware"
    return _DPI_MODE


ensure_dpi_aware()


def dpi_mode():
    return _DPI_MODE


# ------------------------------------------------------------------ geometry


def virtual_rect():
    """The whole desktop across every monitor. The origin is often NEGATIVE when a
    secondary monitor sits left of or above the primary."""
    return (
        user32.GetSystemMetrics(SM_XVIRTUALSCREEN),
        user32.GetSystemMetrics(SM_YVIRTUALSCREEN),
        user32.GetSystemMetrics(SM_CXVIRTUALSCREEN),
        user32.GetSystemMetrics(SM_CYVIRTUALSCREEN),
    )


def list_monitors():
    mons = []

    def cb(hmon, _hdc, _lprc, _lparam):
        mi = MONITORINFOEXW()
        mi.cbSize = ctypes.sizeof(MONITORINFOEXW)
        if not user32.GetMonitorInfoW(hmon, ctypes.byref(mi)):
            return True
        dpi = 0
        if shcore is not None and hasattr(shcore, "GetDpiForMonitor"):
            dx, dy = wintypes.UINT(), wintypes.UINT()
            try:
                shcore.GetDpiForMonitor(
                    wintypes.HMONITOR(hmon), 0, ctypes.byref(dx), ctypes.byref(dy)
                )
                dpi = dx.value
            except Exception:
                dpi = 0
        r = mi.rcMonitor
        # "\\.\DISPLAY1" -> "DISPLAY1": short enough to pass as --monitor
        name = mi.szDevice.rsplit("\\", 1)[-1] if mi.szDevice else f"DISPLAY{len(mons) + 1}"
        mons.append(
            {
                "connector": name,
                "device": mi.szDevice,
                "x": r.left,
                "y": r.top,
                "width": r.right - r.left,
                "height": r.bottom - r.top,
                "primary": bool(mi.dwFlags & MONITORINFOF_PRIMARY),
                "dpi": dpi or None,
                "scale": round(dpi / 96.0, 3) if dpi else None,
            }
        )
        return True

    user32.EnumDisplayMonitors(None, None, MONITORENUMPROC(cb), 0)
    mons.sort(key=lambda m: (not m["primary"], m["x"], m["y"]))
    return mons


def window_rect(hwnd):
    """True visible bounds. GetWindowRect includes an invisible resize border on
    DWM-composited windows; DWMWA_EXTENDED_FRAME_BOUNDS is the tight one."""
    r = wintypes.RECT()
    if dwmapi is not None:
        if (
            dwmapi.DwmGetWindowAttribute(
                hwnd, DWMWA_EXTENDED_FRAME_BOUNDS, ctypes.byref(r), ctypes.sizeof(r)
            )
            == 0
        ):
            if (r.right - r.left) > 0 and (r.bottom - r.top) > 0:
                return r, "dwm-extended-frame"
    user32.GetWindowRect(hwnd, ctypes.byref(r))
    return r, "getwindowrect"


def _cloaked(hwnd):
    """A cloaked window is composited but not shown (another virtual desktop, or a
    suspended UWP app). IsWindowVisible still reports true for these."""
    if dwmapi is None:
        return False
    v = wintypes.DWORD(0)
    if dwmapi.DwmGetWindowAttribute(hwnd, DWMWA_CLOAKED, ctypes.byref(v), ctypes.sizeof(v)) == 0:
        return bool(v.value)
    return False


def list_windows(min_w=120, min_h=80, all_windows=False):
    out = []

    def cb(hwnd, _lparam):
        if not all_windows and not user32.IsWindowVisible(hwnd):
            return True
        buf = ctypes.create_unicode_buffer(512)
        user32.GetWindowTextW(hwnd, buf, 512)
        title = buf.value
        if not all_windows and not title:
            return True
        cls = ctypes.create_unicode_buffer(256)
        user32.GetClassNameW(hwnd, cls, 256)
        r, src = window_rect(hwnd)
        w, h = r.right - r.left, r.bottom - r.top
        if not all_windows and (w < min_w or h < min_h):
            return True
        pid = wintypes.DWORD()
        user32.GetWindowThreadProcessId(hwnd, ctypes.byref(pid))
        out.append(
            {
                "id": int(hwnd),
                "title": title,
                "class": cls.value,
                "pid": int(pid.value),
                "x": r.left,
                "y": r.top,
                "width": w,
                "height": h,
                "rect_source": src,
                "minimized": bool(user32.IsIconic(hwnd)),
                "cloaked": _cloaked(hwnd),
            }
        )
        return True

    user32.EnumWindows(WNDENUMPROC(cb), 0)
    return out


def find_window(spec):
    """Resolve --window: 'active', a numeric HWND, or a case-insensitive title
    substring. Returns (hwnd, matched_dict, error_or_None)."""
    if spec is None:
        return None, None, "no window given"
    s = str(spec).strip()
    if s.lower() in ("active", "foreground"):
        hwnd = user32.GetForegroundWindow()
        if not hwnd:
            return None, None, "no foreground window"
        hit = next((w for w in list_windows() if w["id"] == int(hwnd)), None)
        return int(hwnd), hit, None
    wins = list_windows()
    if s.isdigit():
        hwnd = int(s)
        if not user32.IsWindow(HWND(hwnd)):
            return None, None, f"no such window id: {s}"
        return hwnd, next((w for w in wins if w["id"] == hwnd), None), None
    low = s.lower()
    hits = [w for w in wins if low in w["title"].lower()]
    if not hits:
        return (
            None,
            None,
            (
                f"no visible window whose title contains {s!r}; "
                "run `agent-shot windows` to list them"
            ),
        )
    # Prefer a usable match: not minimized, not cloaked, then largest.
    hits.sort(key=lambda w: (w["minimized"], w["cloaked"], -(w["width"] * w["height"])))
    return hits[0]["id"], hits[0], None


# --------------------------------------------------------------------- DIBs


class _DIB:
    """A 32-bit top-down device-independent bitmap selected into a memory DC."""

    def __init__(self, width, height, ref_dc):
        self.width, self.height = width, height
        self.old = None
        self.dc = gdi32.CreateCompatibleDC(ref_dc)
        if not self.dc:
            raise ctypes.WinError(ctypes.get_last_error())
        bmi = BITMAPINFO()
        bmi.bmiHeader.biSize = ctypes.sizeof(BITMAPINFOHEADER)
        bmi.bmiHeader.biWidth = width
        bmi.bmiHeader.biHeight = -height  # negative => rows stored top-down
        bmi.bmiHeader.biPlanes = 1
        bmi.bmiHeader.biBitCount = 32
        bmi.bmiHeader.biCompression = BI_RGB
        self.bits = ctypes.c_void_p()
        self.bmp = gdi32.CreateDIBSection(
            ref_dc, ctypes.byref(bmi), DIB_RGB_COLORS, ctypes.byref(self.bits), None, 0
        )
        if not self.bmp:
            gdi32.DeleteDC(self.dc)
            raise ctypes.WinError(ctypes.get_last_error())
        self.old = gdi32.SelectObject(self.dc, self.bmp)

    def raw(self):
        return ctypes.string_at(self.bits, self.width * self.height * 4)

    def close(self):
        try:
            if self.old:
                gdi32.SelectObject(self.dc, self.old)
            gdi32.DeleteObject(self.bmp)
            gdi32.DeleteDC(self.dc)
        except Exception:
            pass

    def __enter__(self):
        return self

    def __exit__(self, *_a):
        self.close()


def _bgra_to_png(buf, w, h, path):
    """BGRA -> RGB -> PNG. The three strided slice assignments are the whole trick:
    they run at C speed, so a 5760x2160 frame converts in ~60ms rather than minutes."""
    rgb = bytearray(w * h * 3)
    rgb[0::3] = buf[2::4]
    rgb[1::3] = buf[1::4]
    rgb[2::3] = buf[0::4]
    stride = w * 3
    rows = [bytes(rgb[y * stride : (y + 1) * stride]) for y in range(h)]
    imageio.write_png(path, w, h, rows)
    return path


def _draw_cursor(dib, origin_x, origin_y):
    """Composite the mouse pointer in. The screen DC never contains it."""
    ci = CURSORINFO()
    ci.cbSize = ctypes.sizeof(CURSORINFO)
    if not user32.GetCursorInfo(ctypes.byref(ci)) or not (ci.flags & CURSOR_SHOWING):
        return False
    ii = ICONINFO()
    if not user32.GetIconInfo(ci.hCursor, ctypes.byref(ii)):
        return False
    try:
        x = ci.ptScreenPos.x - origin_x - ii.xHotspot
        y = ci.ptScreenPos.y - origin_y - ii.yHotspot
        return bool(user32.DrawIconEx(dib.dc, x, y, ci.hCursor, 0, 0, 0, None, DI_NORMAL))
    finally:
        if ii.hbmMask:
            gdi32.DeleteObject(ii.hbmMask)
        if ii.hbmColor:
            gdi32.DeleteObject(ii.hbmColor)


def _scaled(src, max_dim, ref_dc):
    """StretchBlt src -> a smaller DIB using HALFTONE. Measured: HALFTONE keeps
    terminal text legible at a 3x reduction where COLORONCOLOR shreds thin glyphs."""
    tw, th = imageio.target_size(src.width, src.height, max_dim)
    if (tw, th) == (src.width, src.height):
        return None
    dst = _DIB(tw, th, ref_dc)
    gdi32.SetStretchBltMode(dst.dc, HALFTONE)
    gdi32.SetBrushOrgEx(dst.dc, 0, 0, None)
    if not gdi32.StretchBlt(dst.dc, 0, 0, tw, th, src.dc, 0, 0, src.width, src.height, SRCCOPY):
        dst.close()
        return None
    return dst


def _finish(native, out, max_dim, ref_dc):
    """Optionally downscale, then write the PNG. Returns (width, height, scaled)."""
    small = _scaled(native, max_dim, ref_dc) if max_dim else None
    use = small or native
    try:
        _bgra_to_png(use.raw(), use.width, use.height, out)
        return use.width, use.height, bool(small)
    finally:
        if small:
            small.close()


# ------------------------------------------------------------------ captures


def capture_screen(out, region=None, monitor=None, max_dim=None, cursor=False):
    """Real-screen capture through the screen DC.

    `region` is in VIRTUAL-DESKTOP coordinates, which may be negative. With neither
    region nor monitor, captures every monitor as a single image.
    """
    if region:
        x, y, w, h = region
    elif monitor:
        mons = list_monitors()
        m = next((mm for mm in mons if mm["connector"].lower() == str(monitor).lower()), None)
        if m is None and str(monitor).isdigit() and int(monitor) < len(mons):
            m = mons[int(monitor)]
        if m is None:
            raise ValueError(
                "no such monitor: {} (have {})".format(
                    monitor, ", ".join(mm["connector"] for mm in mons)
                )
            )
        x, y, w, h = m["x"], m["y"], m["width"], m["height"]
    else:
        x, y, w, h = virtual_rect()
    if w <= 0 or h <= 0:
        raise ValueError(f"empty capture rect {w}x{h}")

    hscr = user32.GetDC(None)
    if not hscr:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        with _DIB(w, h, hscr) as native:
            if not gdi32.BitBlt(native.dc, 0, 0, w, h, hscr, x, y, SRCCOPY | CAPTUREBLT):
                raise ctypes.WinError(ctypes.get_last_error())
            if cursor:
                _draw_cursor(native, x, y)
            fw, fh, scaled = _finish(native, out, max_dim, hscr)
    finally:
        user32.ReleaseDC(None, hscr)
    return {
        "width": fw,
        "height": fh,
        "source_rect": [x, y, w, h],
        "native": [w, h],
        "scaled": scaled,
        "dpi_mode": _DPI_MODE,
        "scale_engine": "gdi-halftone-stretchblt" if scaled else None,
    }


def capture_window(out, hwnd, max_dim=None, client_only=False):
    """Per-window capture with PrintWindow(PW_RENDERFULLCONTENT).

    Measured: PW_RENDERFULLCONTENT works on GPU-composited windows (Chromium/
    Electron, Windows Terminal, UWP) where plain PrintWindow returns pure black,
    and it reads OCCLUDED windows correctly, which a screen-rect BitBlt cannot.
    """
    hwnd_h = HWND(hwnd)
    if not user32.IsWindow(hwnd_h):
        raise ValueError(f"window {hwnd} no longer exists")
    if user32.IsIconic(hwnd_h):
        raise ValueError(
            f"window {hwnd} is minimized; PrintWindow yields a blank frame for "
            "minimized windows -- restore it, or capture the screen"
        )
    r, rect_src = window_rect(hwnd_h)
    w, h = r.right - r.left, r.bottom - r.top
    if w <= 0 or h <= 0:
        raise ValueError(f"window {hwnd} has an empty rect")

    hscr = user32.GetDC(None)
    if not hscr:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        with _DIB(w, h, hscr) as native:
            flag = PW_CLIENTONLY if client_only else PW_RENDERFULLCONTENT
            if not user32.PrintWindow(hwnd_h, native.dc, flag):
                raise ctypes.WinError(ctypes.get_last_error())
            fw, fh, scaled = _finish(native, out, max_dim, hscr)
    finally:
        user32.ReleaseDC(None, hscr)
    return {
        "width": fw,
        "height": fh,
        "native": [w, h],
        "scaled": scaled,
        "window_rect": [r.left, r.top, w, h],
        "rect_source": rect_src,
        "dpi_mode": _DPI_MODE,
        "scale_engine": "gdi-halftone-stretchblt" if scaled else None,
    }
