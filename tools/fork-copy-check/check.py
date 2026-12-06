"""Audit each execution and print all original output, including on failure.

A successful workflow means the comparison matched the recorded expectations.
It does not mean #288 passed the preservation regression: its Go exit is 1.
"""
import collections
import json
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
names = ("TestForkCopyFailedSaveKeepsEdit", "TestForkCopyCleanCleanup",
         "TestForkCopyRecordedEditCleanup")
raw = {}
for variant in ("ours", "pr288"):
    events = [json.loads(line) for line in (root / f"{variant}.jsonl").read_text().splitlines() if line]
    stderr = (root / f"{variant}.stderr").read_text()
    raw[variant] = events, stderr
    print(f"::group::{variant} original test output", flush=True)
    for e in events:
        print(e.get("Output", ""), end="", flush=True)
    print(stderr, flush=True)
    print("::endgroup::", flush=True)

results = {}
for variant, (events, stderr) in raw.items():
    text = "".join(e.get("Output", "") for e in events) + stderr
    assert not re.search(r"WARNING: DATA RACE|panic:|fatal error:|test timed out|"
                         r"\[build failed\]|FAIL.*\[setup failed\]|error obtaining buildID|"
                         r"TempDir RemoveAll cleanup|race detected during execution", text), variant
    assert not any(e.get("Action") == "skip" for e in events), (variant, "skipped")
    assert {e["Test"] for e in events if e.get("Action") in ("pass", "fail") and "Test" in e} == set(names)
    status = int((root / f"{variant}-exit.txt").read_text())
    assert status == (0 if variant == "ours" else 1), (variant, status)
    results[variant] = {"go_exit": status, "tests": {}}
    for name in names:
        records = [e for e in events if e.get("Test") == name]
        executions, current = [], []
        for e in records:
            if e.get("Action") == "run":
                assert not current
                current = [e]
            elif current:
                current.append(e)
                if e.get("Action") in ("pass", "fail"):
                    executions.append(current)
                    current = []
        assert not current and len(executions) == 2, (variant, name, "execution count")
        checks = []
        for records in executions:
            failure_case = name == names[0]
            edit = name != names[1]
            loss = variant == "pr288" and failure_case
            assert records[-1]["Action"] == ("fail" if loss else "pass")
            body = "".join(e.get("Output", "") for e in records)
            markers = collections.Counter(re.findall(r"(FORK_COPY_[A-Z_]+):", body))
            assert markers == ({"FORK_COPY_EDIT_LOSS": 1} if loss else {}), markers
            observations = []
            for line in body.splitlines():
                if "UNRECORDED_EVIDENCE " in line:
                    observations.append(json.loads(line.split("UNRECORDED_EVIDENCE ", 1)[1]))
                location = re.match(r"\s+[\w./-]+\.go:\d+:\s+(.*)", line)
                if location:
                    assert location[1].startswith(("UNRECORDED_EVIDENCE ", "FORK_COPY_EDIT_LOSS:",
                                                   "[unrecorded-control]", "[unrecorded-runner]")), line
            phases = collections.Counter(o["phase"] for o in observations)
            expected = {"settings": 1, "runner_bundle": 2, "restarted": 1, "build": 1, "t1": 1,
                        "fork_created": 1, "fork_before_checkpoint": 1, "fork_turn": 1,
                        "fork_ended": 1, "fork_cleanup": 1, "fork_after_cleanup": 1}
            if not failure_case:
                expected["fork_recorded_changes"] = 1
            assert phases == expected, (variant, name, phases)
            one = {o["phase"]: o["value"] for o in observations}
            before, after = one["fork_before_checkpoint"], one["fork_after_cleanup"]
            assert one["settings"] == {"isolation": "copy", "workspaces": {"put_away_after_minutes": 1}}
            sha = ("aa27d460e4df5bae60083fd1601a6f18fd409f26" if variant == "ours"
                   else "aa1c249136352bab6e27a37b2daf703a7dfb7919")
            assert sha in one["build"]["version"] and one["build"]["release_bundle"]
            bundles = [o["value"] for o in observations if o["phase"] == "runner_bundle"]
            assert all(b["git"] == "bundle" for b in bundles)
            assert bundles[-1]["pid"] == before["runner_pid"]
            assert one["restarted"]["clock_skew_ms"] == 0
            assert one["restarted"]["runner_pid"] == before["runner_pid"]
            assert one["restarted"]["control_pid"] == before["control_pid"]
            created = one["fork_created"]["body"]
            ended, cleanup = one["fork_ended"], one["fork_cleanup"]
            assert one["fork_created"]["status"] == 201
            assert before["child_workspace"] == created["workspace"] == cleanup["workspace"]
            assert before["parent_workspace"] == created["from"]["workspace"]
            assert before["parent_copy"] != before["child_copy"]
            assert before["edit"] == edit and before["fail_checkpoint"] == failure_case
            assert before["child_a"] == "ours\n" and before["child_seed"] == "insert\n"
            assert before["child_b"] == ("t2 work\n" if edit else "<absent>")
            assert before["turn"] == ended["turn"]
            assert ended["id"] == cleanup["put_away"]["event"]
            assert ended["state"] == ("failed" if failure_case else "finished")
            if failure_case:
                assert ended["error"] == "changes_not_kept"
            for key, want in {"parent_a": "ours\n", "parent_b": "<absent>",
                              "original_a": "base\n", "original_b": "<absent>"}.items():
                assert before[key] == after[key] == want, key
            assert after["parent_open"] and after["parent_seed"] == "insert\n"
            assert before["control_pid"] == after["control_pid"]
            assert before["runner_pid"] == after["runner_pid"]
            keep = failure_case and not loss
            assert cleanup["kind"] == ("workspace.kept" if keep else "workspace.closed")
            assert after["closed"] == (not keep) and after["copy_exists"] == keep
            assert after["child_b"] == ("t2 work\n" if keep else "<absent>")
            if keep:
                assert cleanup["put_away"]["kept"] == "the workspace holds work that is not applied or discarded"
            if not failure_case:
                changes = one["fork_recorded_changes"]
                assert changes["status"] == 200
                assert changes["body"]["count"] == (1 if edit else 0), changes
            checks.append({"outcome": records[-1]["Action"], "before": before,
                           "ended": ended, "cleanup": cleanup, "after": after})
        results[variant]["tests"][name] = checks

(root / "comparison.json").write_text(json.dumps(results, indent=2) + "\n")
print(json.dumps(results, indent=2), flush=True)
print("COMPARISON VERIFIED: ours retains failed-save edits; PR #288 loses them. "
      "Both builds remove clean and successfully recorded copies. Each case ran twice.")
