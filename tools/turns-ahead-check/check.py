import json
import pathlib
import re
import sys

directory = pathlib.Path(sys.argv[1])
variant = sys.argv[2]
events = []
for line in (directory / "test.jsonl").read_text().splitlines():
    try:
        events.append(json.loads(line))
    except json.JSONDecodeError:
        if not line.startswith("go version "):
            raise
name = "TestXProcAheadUntilRunnerFinishAccepted"
tests = [e for e in events if e.get("Test") == name]
output = "".join(e.get("Output", "") for e in tests)
all_output = "".join(e.get("Output", "") for e in events)
terminal = [e["Action"] for e in tests if e["Action"] in ("pass", "fail", "skip")]
expected = "fail" if variant == "main" else "pass"
assert terminal == [expected] * 3, terminal
packages = [e["Action"] for e in events
            if not e.get("Test") and e["Action"] in ("pass", "fail", "skip")]
assert packages == [expected], packages
assert not [e for e in events if e.get("Test") not in (None, name)]
assert output.count("AHEAD independent workspace finished") == 3
assert output.count("AHEAD accepted finish: all waiting turns finished") == 3
for forbidden in ("DATA RACE", "panic:", "test timed out", "did not exit", "SIGQUIT",
                  "TempDir RemoveAll cleanup", "cleanup timed out"):
    assert forbidden not in all_output, forbidden
failures = [line for line in output.splitlines()
            if re.search(r"turnahead_xprocess_integration_test\.go:\d+:", line)
            and "AHEAD_FINISH_MISSING" in line]
assert len(failures) == (27 if variant == "main" else 0), failures
for line in output.splitlines():
    if re.search(r"turnahead_xprocess_integration_test\.go:\d+:", line):
        assert "AHEAD_FINISH_MISSING" in line or "AHEAD " in line, line
expected_counts = [0, 1, 3] if variant == "main" else [1, 2, 4]
for got, want in zip(expected_counts, [1, 2, 4]):
    assert output.count(f"state=queued ahead={got} want={want}") == 3, output
exit_code = int((directory / "exit.txt").read_text())
assert exit_code == (1 if variant == "main" else 0)
receipt = {"variant": variant, "terminal": terminal, "observed_ahead": expected_counts,
           "expected_ahead": [1, 2, 4], "independent_workspace_finished": 3,
           "released_lane_finished": 3, "exit": exit_code}
(directory / "verified.json").write_text(json.dumps(receipt, indent=2) + "\n")
print(json.dumps(receipt))
