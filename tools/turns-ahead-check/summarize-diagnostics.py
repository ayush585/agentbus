"""Record diagnostic outcomes; a completed comparison is not a passing gate."""
import collections
import json
import pathlib
import sys

out = pathlib.Path(sys.argv[1])
events = [json.loads(line) for line in (out / "test.jsonl").read_text().splitlines()]
names = {
    "TestRunWithSessionRunsNextTurnInSameSession",
    "TestRunWithSessionOneTurnAtATime",
    "TestAgentbusIsTheWallsStarter",
}
counts = {name: collections.Counter() for name in names}
for event in events:
    name, action = event.get("Test"), event["Action"]
    if name in counts and action in ("run", "pass", "fail", "skip"):
        counts[name][action] += 1
for name, count in counts.items():
    assert count["run"] == 3, (name, count)
    assert count["pass"] + count["fail"] == 3 and count["skip"] == 0, (name, count)
outputs = "".join(event.get("Output", "") for event in events)
for forbidden in ("WARNING: DATA RACE", "panic:", "fatal error:", "test timed out", "TempDir RemoveAll cleanup"):
    assert forbidden not in outputs, forbidden
terminal = [event for event in events if not event.get("Test") and event["Action"] in ("pass", "fail")]
assert len(terminal) == 1, terminal
exit_code = int((out / "exit.txt").read_text())
assert exit_code == (0 if terminal[0]["Action"] == "pass" else 1), exit_code
summary = {"diagnostic_only": True, "package_outcome": terminal[0]["Action"],
           "exit": exit_code, "tests": counts}
(out / "outcomes.json").write_text(json.dumps(summary, indent=2) + "\n")
print(json.dumps(summary, indent=2))
