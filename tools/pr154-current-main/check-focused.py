"""Require three actual passes for each selected test; preserve raw test output."""
import collections
import json
import pathlib
import sys

folder = pathlib.Path(sys.argv[1])
expected = json.loads((pathlib.Path(__file__).with_name("expected-tests.json")).read_text())
errors = []
counts = {}
for label, names in expected.items():
    rows = []
    try:
        if (folder / f"{label}-exit.txt").read_text().strip() != "0":
            errors.append(f"{label}: command failed")
        if (folder / f"{label}.stderr").read_text().strip():
            errors.append(f"{label}: stderr was not empty")
        for line in (folder / f"{label}.jsonl").read_text().splitlines():
            row = json.loads(line)
            if not isinstance(row, dict):
                raise ValueError("non-object Go event")
            rows.append(row)
    except (OSError, ValueError) as exc:
        errors.append(f"{label}: incomplete or malformed evidence ({type(exc).__name__})")
        continue
    terminals = collections.Counter(
        (row.get("Test"), row["Action"]) for row in rows
        if row.get("Action") in ("pass", "fail", "skip")
    )
    counts[label] = {name: terminals[(name, "pass")] for name in names}
    for name in names:
        if terminals[(name, "pass")] != 3:
            errors.append(f"{label}: {name} did not pass three times")
    if terminals[(None, "pass")] != 1:
        errors.append(f"{label}: missing successful package completion")
    if any(action in ("fail", "skip") for _, action in terminals):
        errors.append(f"{label}: a test failed or was skipped")
    output = "".join(row.get("Output", "") for row in rows)
    for fault in ("WARNING: DATA RACE", "panic:", "fatal error:", "no tests to run"):
        if fault in output:
            errors.append(f"{label}: {fault}")
report = {"expected_repetitions": 3, "passes": counts, "errors": errors}
(folder / "verified.json").write_text(json.dumps(report, indent=2) + "\n")
print(json.dumps(report, indent=2))
sys.exit(1 if errors else 0)
