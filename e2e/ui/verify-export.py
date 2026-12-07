#!/usr/bin/env python3
"""Checks the files produced by export-check.mjs against the captured stream
payloads (what the UI had in memory). Independent parser: Python's csv module.

    python3 -I e2e/ui/verify-export.py
Exit code 1 if any export is wrong. Prints findings either way.
"""
import csv
import io
import json
import pathlib
import sys

TMP = pathlib.Path(__file__).resolve().parents[1] / "results" / "tmp"
FORMULA_PREFIXES = ("=", "+", "-", "@")

failures = 0
findings = set()


def fail(msg):
    global failures
    failures += 1
    print("FAIL", msg)


for dump in sorted(TMP.glob("stream-*.json")):
    base = dump.stem[len("stream-"):]
    msgs = json.loads(dump.read_text())
    csv_path, json_path = TMP / f"export-{base}.csv", TMP / f"export-{base}.json"
    if not csv_path.exists():
        fail(f"{base}: no CSV export")
        continue

    # JSON export must round-trip exactly.
    if json.loads(json_path.read_text()) != msgs:
        fail(f"{base}: JSON export differs from the in-memory messages")

    # CSV: RFC 4180 parse, compare column by column.
    raw = csv_path.read_text()
    rows = list(csv.reader(io.StringIO(raw, newline="")))
    header, body = rows[0], rows[1:]
    if header != ["partition", "offset", "timestamp", "key", "value", "headers"]:
        fail(f"{base}: unexpected header {header}")
    if len(body) != len(msgs):
        fail(f"{base}: CSV has {len(body)} rows, expected {len(msgs)}")
    for row, m in zip(body, msgs):
        want = [str(m["partition"]), str(m["offset"]), m["timestamp"], m["key"], m["value"],
                json.dumps(m["headers"], separators=(",", ":"), ensure_ascii=False)]
        if row != want:
            fail(f"{base}: row {m['partition']}/{m['offset']} = {row!r}\n     expected {want!r}")
            break
        if any(v.startswith(FORMULA_PREFIXES) for v in (m["key"], m["value"])):
            findings.add(f"{base}: values starting with =,+,-,@ are written unescaped (spreadsheet formula injection), e.g. {m['value'][:40]!r}")
        if m.get("decodedKey"):
            findings.add(f"{base}: decodedKey (Avro/hex key) is not exported to CSV")
    print(f"{base}: {len(msgs)} messages, CSV {len(body)} rows, JSON {'ok' if json.loads(json_path.read_text()) == msgs else 'DIFF'}")

for f in sorted(findings):
    print("FINDING", f)
print("RESULT", "FAIL" if failures else "PASS", f"({failures} failures)")
sys.exit(1 if failures else 0)
