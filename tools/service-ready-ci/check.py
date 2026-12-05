"""Classify only the exact expected signal failure, retaining raw Go evidence."""

import collections
import json
from pathlib import Path
import re
import sys

PACKAGE = "github.com/staysup/agentbus/cmd/agentbus"
FORCED = "TestServiceReadyBeforeOutputHandlesSIGTERM"
CONTROL = "TestServiceRecordsItsAddress"
MARKER = (
    "SERVICE_READY_UNHANDLED_SIGTERM: listening service terminated by SIGTERM "
    "and retained its address"
)
BAD = ("WARNING: DATA RACE", "panic:", "fatal error:", "[build failed]", "no tests to run")


def read_runs(folder, stem, name, outcome, exit_code):
    assert (folder / f"{stem}.exit").read_text().strip() == str(exit_code), f"{stem}: exit"
    assert not (folder / f"{stem}.stderr").read_text().strip(), f"{stem}: unexpected stderr"
    rows = [json.loads(line) for line in (folder / f"{stem}.jsonl").read_text().splitlines()]
    assert rows and all(isinstance(row, dict) and row.get("Package") == PACKAGE for row in rows)
    counts = collections.Counter(
        (row["Action"], row.get("Test", ""))
        for row in rows if row.get("Action") in ("pass", "fail", "skip")
    )
    assert counts == {(outcome, name): 3, (outcome, ""): 1}, f"{stem}: outcomes {counts}"
    all_output = "".join(row.get("Output", "") for row in rows)
    assert not any(marker in all_output for marker in BAD), f"{stem}: runtime/build failure"
    runs, active = [], None
    for row in rows:
        test, action = row.get("Test"), row.get("Action")
        assert not test or test == name, f"{stem}: unexpected test {test}"
        if test == name and action == "run":
            assert active is None, f"{stem}: overlapping runs"
            active = {"output": "", "errors": ""}
        if action == "output" and test == name:
            assert active is not None, f"{stem}: output outside run"
            active["output"] += row.get("Output", "")
            if row.get("OutputType") == "error":
                active["errors"] += row.get("Output", "")
        elif row.get("OutputType") == "error":
            raise AssertionError(f"{stem}: error outside test output")
        if test == name and action in ("pass", "fail", "skip"):
            assert active is not None and action == outcome, f"{stem}: unmatched end"
            runs.append(active)
            active = None
    assert active is None and len(runs) == 3, f"{stem}: incomplete run"
    return runs


def check(folder, variant):
    assert variant in ("baseline", "candidate"), "unknown variant"
    baseline = variant == "baseline"
    runs = read_runs(folder, "forced", FORCED, "fail" if baseline else "pass", int(baseline))
    observation = re.compile(
        r"SERVICE_READY_OBSERVATION released=(true|false) sigterm_exit=(true|false) "
        r"address_retained=(true|false) address_absent=(true|false) wait=([^\r\n]+)"
    )
    for run in runs:
        observed = observation.findall(run["output"])
        assert len(observed) == 1, "missing or duplicate observation"
        released, signalled, retained, absent, wait = observed[0]
        if baseline:
            # Require the signal to arrive while output is still held. A late
            # delivery after release does not establish this forced schedule.
            assert (released, signalled, retained, absent) == ("false", "true", "true", "false")
            assert wait == "signal: terminated", f"unexpected signal exit: {wait}"
            assert run["output"].count(MARKER) == 1, "expected assertion absent/duplicated"
            lines = run["errors"].splitlines()
            assert len(lines) == 1 and lines[0].strip().endswith(MARKER), "unexpected typed assertion"
        else:
            assert (released, signalled, retained, absent, wait) == (
                "true", "false", "false", "true", "<nil>"
            ), observed
            assert not run["errors"] and MARKER not in run["output"], "candidate assertion"
    controls = read_runs(folder, "control", CONTROL, "pass", 0)
    assert all(not run["errors"] for run in controls), "control assertion"
    result = {
        "variant": variant,
        "forced_repetitions": 3,
        "ordinary_control_passes": 3,
        "forced_result": "default SIGTERM exit and retained address" if baseline else "clean exit and removed address",
        "limits": "Forced schedule; not natural CI causality, a full gate, release package or human verification.",
    }
    (folder / "classification.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    check(Path(sys.argv[1]), sys.argv[2])
