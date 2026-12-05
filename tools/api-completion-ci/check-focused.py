"""Private carrier proposal: require three executions of the revised original test."""
import json
import pathlib
import re
import sys

logs = pathlib.Path(sys.argv[1])
code = int((logs / "focused.exit").read_text().strip())
if code != 0:
    raise SystemExit(f"focused Go exit was {code}")
rows = [
    json.loads(line)
    for line in (logs / "focused.jsonl").read_text(encoding="utf-8").splitlines()
    if line
]
package = "github.com/staysup/agentbus/api"
test = "TestTurnSinkNamesTurnsAfterChildExits"
if not rows or any(row.get("Package") != package for row in rows):
    raise SystemExit("missing or unexpected package evidence")
if any(row.get("Action") in ("fail", "skip") for row in rows):
    raise SystemExit("failed or skipped execution")
if any(row.get("OutputType") == "error" for row in rows):
    raise SystemExit("typed test error in focused evidence")
for action in ("run", "pass"):
    matching = [
        row for row in rows
        if row.get("Action") == action and row.get("Test") == test
    ]
    if len(matching) != 3:
        raise SystemExit(f"expected three {action} records, saw {len(matching)}")
if any(row.get("Test") not in (None, test) for row in rows):
    raise SystemExit("unexpected test in focused evidence")
package_passes = [
    row for row in rows
    if row.get("Action") == "pass" and not row.get("Test")
]
if len(package_passes) != 1:
    raise SystemExit("expected one package pass")
output = "".join(row.get("Output", "") for row in rows)
stderr = (logs / "focused.stderr").read_text(encoding="utf-8")
if re.search(
    r"WARNING: DATA RACE|panic:|test timed out|--- FAIL|Error Trace:|Error:|attempt \d+ failed",
    output + stderr,
):
    raise SystemExit("unexpected failure output in focused evidence")
if any(not line.startswith("go: downloading ") for line in stderr.splitlines()):
    raise SystemExit("unexpected focused stderr; inspect the saved evidence")
(logs / "focused-classification.txt").write_text(
    "The revised original TestTurnSinkNamesTurnsAfterChildExits passed "
    "three times with race detection, with no skipped execution or extra error output.\n"
    "This is focused test evidence; full make gate is a separate subsequent step.\n",
    encoding="utf-8",
)
