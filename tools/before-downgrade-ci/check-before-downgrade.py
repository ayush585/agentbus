"""Audit all cases without mistaking an expected product failure for acceptance."""
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
names = [
    "aged_backup_apply_on_newer_then_old",
]
summary = {}
invalid = []
failed = False
for repeat in range(1, 4):
    try:
        records = [json.loads(line) for line in (root / f"restore-{repeat}.json").read_text().splitlines()]
        stderr = (root / f"restore-{repeat}.stderr").read_text()
        go_exit = int((root / f"restore-{repeat}.exit").read_text())
        if any(not isinstance(r, dict) or "Action" not in r for r in records):
            raise ValueError("invalid Go JSON record")
    except (OSError, ValueError) as error:
        invalid.append(f"{repeat}: missing or malformed receipt ({type(error).__name__})")
        continue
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
        full = "TestPackagedApplyBeforeDowngrade/" + name
        action = terminal.get(full, [])
        text = output.get(full, "")
        if len(action) != 1 or action[0] == "skip":
            invalid.append(f"{repeat}/{name}: missing, duplicate or skipped result")
            continue
        for marker in ("documented backup command:", "offline control backup matches",
                       "restored every control file/content/mode/mtime", "after backup Preview follows",
                       "target Preview follows", "post-backup markers ready:",
                       "post-backup turn after restore:", "pre-backup turn after restore:",
                       "target Apply:", "final folder a.txt", "final folder b.txt",
                       "final folder c.txt", "final folder d.txt", "final folder handwritten.txt",
                       "post-backup e.txt in person's folder after Apply:",
                       "actual up child pid=", "runner/events.db.lock released",
                       "target built-in cache startup sweep completed",
                       "model calls before final replacement=",
                       "newer-build recovery completed:",
                       "downgraded old control and cache startup sweeps completed before Preview",
                       "downgraded old Preview follows", "downgraded old Apply: HTTP",
                       "downgraded old Apply left complete folder content/mode/mtime unchanged",
                       "downgraded old post-backup turn:", "downgraded old turns:",
                       "downgraded old folder c.txt", "downgraded old folder d.txt",
                       "downgraded old folder a.txt", "downgraded old folder b.txt",
                       "downgraded old folder handwritten.txt",
                       "downgraded old post-backup e.txt in person's folder:"):
            if marker not in text:
                invalid.append(f"{repeat}/{name}: missing {marker}")
        summary[f"{repeat}/{name}"] = {
            "result": action[0],
            "observations": [line for line in text.splitlines() if any(s in line for s in
                ("Preview", "Apply", "control blobs:", "installed and running:", "folder ",
                 "model calls", "startup sweep", "tools bundle", "backup", "restore", "INSTRUMENTATION", "DIAGNOSTIC"))],
        }
        failed |= action[0] == "fail"
        repetition_failed |= action[0] == "fail"
    want = "fail" if repetition_failed else "pass"
    for parent in ("TestPackagedApplyBeforeDowngrade", ""):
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
