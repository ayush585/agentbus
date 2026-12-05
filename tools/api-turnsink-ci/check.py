"""Require successful execution of the pinned, forced-schedule diagnostic."""

import collections
import json
from pathlib import Path
import re
import sys


def check(folder):
    name = "TestTurnSinkReadinessDiagnostic"
    package = "github.com/staysup/agentbus/api"
    assert (folder / "focused.exit").read_text().strip() == "0", "Go diagnostic failed"
    rows = [json.loads(line) for line in (folder / "focused.jsonl").read_text().splitlines()]
    assert rows and all(row.get("Package") == package for row in rows)
    counts = collections.Counter(
        (row["Action"], row.get("Test", ""))
        for row in rows if row["Action"] in ("pass", "fail", "skip")
    )
    assert counts == {("pass", name): 3, ("pass", ""): 1}, f"unexpected outcomes: {counts}"
    assert not any(row.get("OutputType") == "error" for row in rows), "assertion error present"
    output = "".join(row.get("Output", "") for row in rows if row.get("Test") == name)
    combined = output + (folder / "focused.stderr").read_text()
    for marker in ("WARNING: DATA RACE", "panic:", "fatal error:", "no tests to run", "[build failed]"):
        assert marker not in combined, marker
    assert len(re.findall(r"phase=created session=\S+ old_ready=true ran=false run_records=0", output)) == 3
    for number, ran in ((1, "false"), (2, "true")):
        pattern = (
            rf"phase=held submission={number} session=\S+ turn=\S+ "
            rf"old_ready=true ran={ran} exact_terminal=false run_closed=false "
            r"exit=absent start_end_terminal_seqs=\[\]"
        )
        assert len(re.findall(pattern, output)) == 3, f"missing held phase {number}"
    finished = re.findall(
        r"phase=finished submission=([12]) session=(\S+) turn=(\S+) "
        r"old_ready=true ran=true exact_terminal=true run_closed=true exit=0 "
        r"start_end_terminal_seqs=\[(\d+) (\d+) (\d+)\]",
        output,
    )
    assert collections.Counter(row[0] for row in finished) == {"1": 3, "2": 3}
    assert all(int(row[3]) < int(row[4]) < int(row[5]) for row in finished)
    assert len(re.findall(r'phase=unknown enrichment_session=byhand harness="" folder=""', output)) == 3
    summary = (
        "Three forced-schedule repetitions passed with two real exit-0 shell turns each.\n"
        "The session-wide old predicate was true before launch; the exact-turn terminal\n"
        "predicate rejected that state and did not accept the previous turn's completion.\n"
        "This proves the fixture synchronization gap on the pinned source. It is not a\n"
        "natural flaky-failure rate, PR254 regression attribution, full gate or production fix.\n"
        "Control/runner communicate over the in-process HTTP fixture; only the shell is a child process.\n"
    )
    (folder / "classification.txt").write_text(summary)
    print(summary, end="")


if __name__ == "__main__":
    check(Path(sys.argv[1]))
