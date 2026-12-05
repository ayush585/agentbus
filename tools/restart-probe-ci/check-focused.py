"""Require the intended restart failure or a complete candidate pass."""
import collections
import json
import pathlib
import re
import sys

mode, filename, stderr_filename = sys.argv[1:]
assert mode in ("baseline", "candidate")
stderr_lines = pathlib.Path(stderr_filename).read_text().splitlines()
assert all(re.fullmatch(r"go: downloading \S+ \S+", line) for line in stderr_lines), stderr_lines
rows = [json.loads(line) for line in pathlib.Path(filename).read_text().splitlines()]
prefix = "github.com/staysup/agentbus/"
regressions = {
    (prefix + "queue", "TestReportRestartUnstamps"),
    (prefix + "api", "TestHarnessesWaitAfterRestart"),
    (prefix + "cmd/agentbus", "TestXProcHarnessProbeAfterRestart"),
}
controls = {
    (prefix + "queue", "TestReportRestartKeepsOtherReportStates"),
    (prefix + "api", "TestHarnessesWaitForFirstProbe"),
    (prefix + "api", "TestHarnessesAnswerFromAnotherRunner"),
}
failures = collections.Counter(
    (r.get("Package"), r["Test"])
    for r in rows if r.get("Action") == "fail" and r.get("Test")
)
passes = collections.Counter(
    (r.get("Package"), r["Test"])
    for r in rows if r.get("Action") == "pass" and r.get("Test")
)
expected = collections.Counter({key: 3 for key in regressions}) if mode == "baseline" else {}
assert failures == expected, (failures, expected)
for key in controls | (regressions if mode == "candidate" else set()):
    assert passes[key] == 3, (key, passes[key])
text = "".join(r.get("Output", "") for r in rows)
assert "WARNING: DATA RACE" not in text and "panic:" not in text
marker = "RESTART_EARLY_MISSING:"
assert text.count(marker) == (3 if mode == "baseline" else 0), text.count(marker)
for phase in ("first_start", "restart", "healthy_peer"):
    early = phase == "healthy_peer" or (mode == "baseline" and phase == "restart")
    signal = f"{phase}: same_runner=true early_answer={str(early).lower()} recovered=true"
    assert text.count(signal) == 3, (signal, text.count(signal))
packages = {
    r["Package"]: r["Action"] for r in rows
    if not r.get("Test") and r.get("Action") in ("pass", "fail")
}
assert packages == {
    prefix + name: ("fail" if mode == "baseline" else "pass")
    for name in ("queue", "api", "cmd/agentbus")
}, packages
print(f"{mode}: exact results, all three phases recovered 3/3, no race warning")
