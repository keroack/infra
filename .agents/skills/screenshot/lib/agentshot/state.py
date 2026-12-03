"""User-scoped state: probe cache, capture directory, retention."""

import hashlib
import json
import os
import platform
import time

CACHE_VERSION = 4
DEFAULT_TTL = 24 * 3600


def _display_fingerprint():
    """Windows exposes no XDG_*/DISPLAY variables, so the env-based fingerprint below
    cannot notice a monitor being unplugged, resolution changed or a laptop docked --
    the probe cache would survive all of them for its full 24h TTL. Read the topology
    directly instead.

    Importing win32 first is deliberate: it makes the process DPI-aware at import, so
    these metrics read the same whether or not a capture has happened yet in this
    process. Without that, load_probe() and save_probe() would disagree and the cache
    would never hit.
    """
    if platform.system().lower() != "windows":
        return ""
    try:
        import ctypes

        from . import win32  # noqa: F401  -- imported for its DPI side effect

        u = ctypes.WinDLL("user32")
        u.GetSystemMetrics.restype = ctypes.c_int
        u.GetSystemMetrics.argtypes = [ctypes.c_int]
        # 76-79: virtual screen origin and size. 80: SM_CMONITORS.
        vs_x, vs_y, vs_w, vs_h, monitors = (u.GetSystemMetrics(i) for i in (76, 77, 78, 79, 80))
        return f"vs={vs_x},{vs_y},{vs_w},{vs_h};n={monitors}"
    except Exception:
        return ""


def state_dir():
    base = (
        os.environ.get("AGENT_SHOT_STATE")
        or os.environ.get("XDG_STATE_HOME")
        or os.path.join(os.path.expanduser("~"), ".local", "state")
    )
    d = os.path.join(base, "agent-shot")
    os.makedirs(d, exist_ok=True)
    return d


def capture_dir():
    d = os.environ.get("AGENT_SHOT_CAPTURES") or os.path.join(state_dir(), "captures")
    os.makedirs(d, exist_ok=True)
    return d


def probe_path():
    return os.path.join(state_dir(), "probe.json")


def fingerprint():
    """Identifies the display environment. A change here invalidates the probe cache."""
    keys = (
        "XDG_SESSION_TYPE",
        "XDG_CURRENT_DESKTOP",
        "WAYLAND_DISPLAY",
        "DISPLAY",
        "XDG_RUNTIME_DIR",
        "AGENT_SHOT_PYTHON",
    )
    parts = ["{}={}".format(k, os.environ.get(k, "")) for k in keys]
    parts.append(f"sys={platform.system()}")
    parts.append(f"node={platform.node()}")
    parts.append(f"disp={_display_fingerprint()}")
    parts.append(f"v={CACHE_VERSION}")
    return hashlib.sha256("|".join(parts).encode()).hexdigest()[:16]


def load_probe(ttl=DEFAULT_TTL):
    try:
        with open(probe_path()) as fh:
            data = json.load(fh)
    except Exception:
        return None
    if data.get("fingerprint") != fingerprint():
        return None
    if ttl and time.time() - data.get("timestamp", 0) > ttl:
        return None
    return data


def save_probe(report):
    report = dict(report)
    report["fingerprint"] = fingerprint()
    report["timestamp"] = time.time()
    tmp = probe_path() + ".tmp"
    with open(tmp, "w") as fh:
        json.dump(report, fh, indent=2)
    os.replace(tmp, probe_path())
    return report


def clear_probe():
    try:
        os.remove(probe_path())
        return True
    except OSError:
        return False


def prune(max_files=40, max_age_days=7.0, max_mb=200.0, directory=None):
    """Retention so captures never grow unbounded. Returns a summary dict."""
    d = directory or capture_dir()
    try:
        names = [os.path.join(d, n) for n in os.listdir(d)]
    except OSError:
        return {"removed": 0, "kept": 0, "bytes_freed": 0}
    files = []
    for p in names:
        try:
            if os.path.isfile(p):
                files.append((os.path.getmtime(p), os.path.getsize(p), p))
        except OSError:
            continue
    files.sort(reverse=True)  # newest first
    now = time.time()
    removed, freed = 0, 0
    kept, running = [], 0
    for mtime, size, path in files:
        # 0 means "keep none", not "unlimited"; pass None to disable a limit.
        too_old = max_age_days is not None and (now - mtime) > max_age_days * 86400
        too_many = max_files is not None and len(kept) >= max_files
        too_big = max_mb is not None and (running + size) > max_mb * 1024 * 1024
        if too_old or too_many or too_big:
            try:
                os.remove(path)
                removed += 1
                freed += size
            except OSError:
                pass
        else:
            kept.append(path)
            running += size
    return {"removed": removed, "kept": len(kept), "bytes_freed": freed, "dir": d}
