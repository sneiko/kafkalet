#!/usr/bin/env python3
"""Cold start + idle memory of the BUILT app (build/bin/kafkalet.app).

    python3 -I e2e/perf/coldstart.py [runs]

Each run: fresh sandbox HOME (so the real config dir is never touched), launch the
binary directly, time until it owns an on-screen window (winprobe, CGWindowList),
wait IDLE_S seconds, then sample memory of the app process and of the WebKit
processes it spawned (WKWebView renders out of process). Two scenarios: no
profiles, and one profile with the local plain cluster as the active broker.
Writes e2e/results/perf-coldstart.json.
"""
import json
import os
import pathlib
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import time

E2E = pathlib.Path(__file__).resolve().parents[1]
REPO = E2E.parent
APP = REPO / "build/bin/kafkalet.app/Contents/MacOS/kafkalet"
RUNS = int(sys.argv[1]) if len(sys.argv) > 1 else 5
IDLE_S = 15
TMP = E2E / "results/tmp"
PROBE = TMP / "winprobe"

PROFILE = {
    "activeProfileID": "perf-profile",
    "profiles": [{
        "id": "perf-profile", "name": "perf",
        "brokers": [{
            "id": "perf-broker", "name": "local-plain",
            "addresses": ["127.0.0.1:19092", "127.0.0.1:19093", "127.0.0.1:19094"],
            "sasl": {"mechanism": "", "username": ""},
            "tls": {"enabled": False},
            "schemaRegistry": {"url": ""},
        }],
    }],
}


def webkit_pids():
    out = subprocess.run(["pgrep", "-f", "com.apple.WebKit"], capture_output=True, text=True).stdout
    return {int(p) for p in out.split()}


def rss_kb(pid):
    out = subprocess.run(["ps", "-o", "rss=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return int(out) if out else 0


def phys_footprint_kb(pid):
    # `footprint` reports the same "Memory" number Activity Monitor shows.
    out = subprocess.run(["footprint", "-p", str(pid)], capture_output=True, text=True).stdout
    for line in out.splitlines():
        if "phys_footprint:" in line:
            v, unit = line.split("phys_footprint:")[1].split()[:2]
            return float(v) * {"KB": 1, "MB": 1024, "GB": 1024 * 1024}[unit]
    return None


def run_once(with_profile):
    home = pathlib.Path(tempfile.mkdtemp(prefix="perf-home.", dir=TMP))
    cfg = home / "Library/Application Support/kafkalet"
    cfg.mkdir(parents=True)
    # Keychain not linked: this profile has no secrets, and the app must not touch the real keychain here.
    if with_profile:
        (cfg / "profiles.json").write_text(json.dumps(PROFILE))
    before = webkit_pids()
    env = dict(os.environ, HOME=str(home))
    t0 = time.monotonic()
    app = subprocess.Popen([str(APP)], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    probe = subprocess.run([str(PROBE), str(app.pid)], capture_output=True, text=True)
    window_ms = round((time.monotonic() - t0) * 1000) if probe.returncode == 0 else None
    time.sleep(IDLE_S)
    helpers = sorted(webkit_pids() - before)
    res = {
        "window_ms": window_ms,
        "app_rss_mb": round(rss_kb(app.pid) / 1024, 1),
        "app_footprint_mb": round((phys_footprint_kb(app.pid) or 0) / 1024, 1),
        "webkit_rss_mb": round(sum(rss_kb(p) for p in helpers) / 1024, 1),
        "webkit_footprint_mb": round(sum(phys_footprint_kb(p) or 0 for p in helpers) / 1024, 1),
        "webkit_procs": len(helpers),
    }
    app.send_signal(signal.SIGTERM)
    try:
        app.wait(10)
    except subprocess.TimeoutExpired:
        app.kill()
    shutil.rmtree(home, ignore_errors=True)
    time.sleep(2)
    return res


def main():
    TMP.mkdir(parents=True, exist_ok=True)
    subprocess.run(["swiftc", "-O", "-o", str(PROBE), str(E2E / "perf/winprobe.swift")], check=True)
    out = {}
    for name, wp in (("no-profile", False), ("one-broker", True)):
        runs = [run_once(wp) for _ in range(RUNS)]
        for r in runs:
            print(name, r, flush=True)
        keys = runs[0].keys()
        out[name] = {
            "runs": runs,
            "median": {k: statistics.median([r[k] for r in runs if r[k] is not None]) for k in keys},
        }
        print(name, "median", out[name]["median"], flush=True)
    (E2E / "results/perf-coldstart.json").write_text(json.dumps(out, indent=2))


main()
