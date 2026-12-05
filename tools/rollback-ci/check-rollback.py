"""Audit all cases without mistaking an expected product failure for acceptance."""
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
names = [
    "stay_fixed_aged_control",
    "rollback_inside_grace",
    "rollback_after_grace",
]
summary = {}
invalid = []
failed = False
for repeat in range(1, 4):
    records = [json.loads(line) for line in (root / f"rollback-{repeat}.json").read_text().splitlines()]
    stderr = (root / f"rollback-{repeat}.stderr").read_text()
    go_exit = int((root / f"rollback-{repeat}.exit").read_text())
    if stderr.strip():
        invalid.append(f"{repeat}: unexpected test-driver stderr")
    terminal = {}
    output = {}
    for r in records:
        test = r.get("Test", "")
        if r["Action"] in ("pass", "fail", "skip"):
            terminal.setdefault(test, []).append(r["Action"])
        if "Output" in r:
            output[test] = output.get(test, "") + r["Output"]
    all_output = "\n".join(output.values()) + stderr
    for marker in ("DATA RACE", "panic:", "test timed out", "did not stop within 30s"):
        if marker in all_output:
            invalid.append(f"{repeat}: infrastructure failure {marker}")
    repetition_failed = False
    for name in names:
        full = "TestPackagedCopyRollback/" + name
        action = terminal.get(full, [])
        text = output.get(full, "")
        if len(action) != 1 or action[0] == "skip":
            invalid.append(f"{repeat}/{name}: missing, duplicate or skipped result")
            continue
        for marker in ("first upgrade Preview follows", "middle restart Preview follows",
                       "target Preview follows", "target Apply:", "final folder a.txt",
                       "final folder b.txt", "final folder c.txt", "final folder d.txt",
                       "model calls at source stop="):
            if marker not in text:
                invalid.append(f"{repeat}/{name}: missing {marker}")
        summary[f"{repeat}/{name}"] = {
            "result": action[0],
            "observations": [line for line in text.splitlines() if any(s in line for s in
                ("Preview", "Apply", "control blobs:", "installed and running:", "folder ",
                 "model calls", "startup sweep", "tools bundle"))],
        }
        failed |= action[0] == "fail"
        repetition_failed |= action[0] == "fail"
    want = "fail" if repetition_failed else "pass"
    for parent in ("TestPackagedCopyRollback", ""):
        if terminal.get(parent) != [want]:
            invalid.append(f"{repeat}: incomplete or inconsistent parent/package result {parent!r}")
    if go_exit != int(repetition_failed):
        invalid.append(f"{repeat}: Go exit {go_exit} does not match the acceptance cases")
(root / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
(root / "evidence-errors.json").write_text(json.dumps(invalid, indent=2) + "\n")
print(json.dumps({k: v["result"] for k, v in summary.items()}, indent=2))
if invalid:
    print("\n".join(invalid), file=sys.stderr)
    sys.exit(2)
sys.exit(1 if failed else 0)
