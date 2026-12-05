"""Check both original process outputs and the expected before/after states."""
import collections
import datetime
import json
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
test = "TestXProcCloseStopsRetry"
modes = ("left_open", "close_restart", "failed_close", "retry_active")


def timestamp(value):
    # Go emits RFC3339Nano; Ubuntu 22.04's Python 3.10 accepts only
    # millisecond/microsecond fractions. This comparison spans 24 hours.
    value = re.sub(r"\.(\d+)", lambda m: "." + m[1][:6].ljust(6, "0"), value)
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))


raw = {}
for variant in ("main", "candidate"):
    events = [
        json.loads(line)
        for line in (root / f"{variant}.jsonl").read_text().splitlines()
        if line
    ]
    stderr = (root / f"{variant}.stderr").read_text()
    raw[variant] = events, stderr
    print(f"::group::{variant} original Go output and stderr", flush=True)
    for event in events:
        if "Output" in event:
            print(event["Output"], end="", flush=True)
    print(stderr, end="", flush=True)
    print("\n::endgroup::", flush=True)

results = {}
for variant, (events, stderr) in raw.items():
    assert int((root / f"{variant}-exit.txt").read_text()) == 0, variant
    text = "".join(e.get("Output", "") for e in events) + stderr
    assert not any(e.get("Action") in ("skip", "fail") for e in events), variant
    assert not re.search(
        r"WARNING: DATA RACE|panic:|fatal error:|test timed out|"
        r"\[build failed\]|TempDir RemoveAll cleanup", text
    ), variant
    result = {}
    version = (root / f"{variant}-version.txt").read_text().strip()
    for mode in modes:
        name = f"{test}/{mode}"
        records = [e for e in events if e.get("Test") == name]
        assert sum(e.get("Action") == "pass" for e in records) == 2, (variant, mode)
        observations = []
        ends = []
        for e in records:
            for line in e.get("Output", "").splitlines():
                if "CLOSE_RETRY " in line:
                    observations.append(json.loads(line.split("CLOSE_RETRY ", 1)[1]))
                if "CLOSE_RETRY_EVENT " in line:
                    ends.append(json.loads(line.split("CLOSE_RETRY_EVENT ", 1)[1]))
        counts = collections.Counter(o["phase"] for o in observations)
        for phase in ("waiting", "after_restart", "outcome"):
            assert counts[phase] == 2, (variant, mode, phase, counts)
        for o in observations:
            assert o["mode"] == mode and o["baseline"] == (variant == "main"), o
            assert o["binary_version"] == version, (variant, o)
            if o["phase"] == "after_restart":
                assert o["fixture_clock_skew_ms"] == 172800000, o
                now = timestamp(o["fixture_queue_now"])
                due = timestamp(o["fixture_due"])
                assert now > due, o
            t = o["turn"]
            if o["phase"] == "waiting":
                assert t["state"] == "queued" and not o["workspace_closed"], o
                assert o["vendor_calls"] == 1 and o["file_reports"] == 1, o
            if o["phase"] == "after_close":
                assert o["workspace_closed"], o
                assert t["state"] == ("queued" if variant == "main" else "stopped"), o
            if o["phase"] == "after_failed_close":
                assert t["state"] == "queued" and not o["workspace_closed"], o
            if o["phase"] == "close_waiting_for_active_retry":
                assert t["state"] == "running" and not o["workspace_closed"], o
            if mode == "close_restart" and variant == "candidate" and o["phase"] in (
                "after_restart", "manual_reopened", "outcome"
            ):
                assert t["state"] == "stopped" and t["error"] == "workspace_closed", o
                assert t["stopped"] and t["started"].startswith("0001-"), o
                assert o["workspace_closed"] == (o["phase"] == "after_restart"), o
            elif o["phase"] == "outcome":
                assert t["state"] == "finished", o
                assert o["workspace_closed"] == (mode == "retry_active"), o
            if o["phase"] == "outcome":
                assert o["vendor_calls"] == 2 and o["file_reports"] == 2, o
        if mode == "close_restart":
            assert counts["after_close"] == 2, (variant, counts)
            if variant == "candidate":
                assert counts["manual_reopened"] == 2 and len(ends) == 2, (counts, ends)
                for e in ends:
                    assert e["state"] == "stopped" and e["error"] == "workspace_closed", e
                    assert not e.get("session"), e
        if mode == "failed_close":
            assert counts["after_failed_close"] == 2, (variant, counts)
        if mode == "retry_active":
            assert counts["close_waiting_for_active_retry"] == 2, (variant, counts)
        result[mode] = {"observations": observations, "recorded_stops": ends}
    assert sum(e.get("Action") == "pass" and e.get("Test") == test for e in events) == 2
    results[variant] = result

out = json.dumps(results, indent=2)
(root / "paired-results.json").write_text(out + "\n")
print(out, flush=True)
print("PASS: four process scenarios passed twice on each build; deliberate reopening passed twice.")
