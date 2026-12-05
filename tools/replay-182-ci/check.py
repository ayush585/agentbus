"""Classify only the specific synthetic signed-prefix regression, not any failure."""

import collections
import json
from pathlib import Path
import re
import sys


def check(folder):
    package = "github.com/staysup/agentbus/replay"
    parent = "TestSameTurnToolRestorationKeepsCurrentThinkingPrefix"
    control = parent + "/tool_stays_absent"
    affected = parent + "/tool_returns"
    expected = collections.Counter({
        ("pass", control): 3,
        ("fail", affected): 3,
        ("fail", parent): 3,
        ("pass", "TestThinkingAfterAnUnreferencedTool"): 3,
        ("pass", "TestReasoningThroughStepsInEachAgent"): 3,
        ("pass", "TestReasoningThroughStepsInEachAgent/claude"): 3,
        ("pass", "TestReasoningThroughStepsInEachAgent/codex"): 3,
        ("pass", "TestReasoningThroughStepsInEachAgent/opencode"): 3,
        ("fail", ""): 1,
    })
    assert (folder / "focused.exit").read_text().strip() == "1", "not the expected Go test failure"
    rows = [json.loads(line) for line in (folder / "focused.jsonl").read_text().splitlines()]
    assert rows and all(row.get("Package") == package for row in rows), "unexpected or absent package"
    outcomes = collections.Counter(
        (row["Action"], row.get("Test", ""))
        for row in rows if row["Action"] in ("pass", "fail", "skip")
    )
    assert outcomes == expected, f"unexpected outcomes: {outcomes}"
    output = collections.defaultdict(str)
    errors = []
    for row in rows:
        if row["Action"] == "output":
            output[row.get("Test", "")] += row.get("Output", "")
        if row.get("OutputType") == "error":
            errors.append(row)
    assert len(errors) == 3, f"expected only three assertion errors, got {len(errors)}"
    pattern = re.compile(
        r"\s+same_turn_tool_restore_test\.go:\d+: CURRENT_THINKING_PREFIX_CHANGED "
        r"restored=true made_after=([0-9a-f]{64}\|assistant\|[0-9a-f]{64}) "
        r"now_after=([0-9a-f]{64}\|assistant\|[0-9a-f]{64}) made_prev=\"\" now_prev=\"OLD\"\n"
    )
    for error in errors:
        assert error.get("Test") == affected, "an unrelated assertion failed"
        match = pattern.fullmatch(error.get("Output", ""))
        assert match and match[1] != match[2], "not the expected changed CURRENT prefix"
    observation = re.compile(
        r"TOOL_RESTORE_OBSERVATION restored=(true|false) "
        r"historical_reference=(true|false) old_thinking=(true|false) current_thinking=(true|false)"
    )
    assert observation.findall(output[control]) == [("false", "false", "false", "true")] * 3
    assert observation.findall(output[affected]) == [("true", "true", "true", "true")] * 3
    combined = "".join(output.values()) + (folder / "focused.stderr").read_text()
    for marker in ("WARNING: DATA RACE", "panic:", "fatal error:", "[build failed]", "no tests to run"):
        assert marker not in combined, f"unexpected runtime/build failure: {marker}"
    summary = (
        "The unchanged owner revision reintroduced historical tool/thinking content on restoration,\n"
        "while retaining CURRENT thinking made after the earlier rewritten prefix, three times.\n"
        "The unchanged-tools control and existing missing-tool/three-format controls passed 3/3.\n"
        "Only the specific synthetic prefix assertion failed. No production fix, full gate,\n"
        "real vendor signature validation or live HTTP rejection is claimed.\n"
    )
    (folder / "classification.txt").write_text(summary)
    print(summary, end="")


if __name__ == "__main__":
    check(Path(sys.argv[1]))
