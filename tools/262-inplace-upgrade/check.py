"""Preserve every actual outcome, then require all upgrade fixtures to pass."""
import collections
import json
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
events = [json.loads(line) for line in (root / "tests.jsonl").read_text().splitlines() if line]
stderr = (root / "tests.stderr").read_text()
text = "".join(e.get("Output", "") for e in events) + stderr
print(text, end="", flush=True)
names = [
    "TestInPlace262RecoveryAfterEarlierApply",
    "TestInPlace262RecoveryApplyAfterFailedSave",
    "TestInPlace262Discard",
    "TestInPlace262CleanCopy",
]
results = {}
for name in names:
    records = [e for e in events if e.get("Test") == name]
    body = "".join(e.get("Output", "") for e in records)
    observations = [
        json.loads(line.split("UPGRADE_EVIDENCE ", 1)[1])
        for line in body.splitlines() if "UPGRADE_EVIDENCE " in line
    ]
    results[name] = {
        "outcomes": dict(collections.Counter(
            e["Action"] for e in records if e["Action"] in ("pass", "fail", "skip"))),
        "observations": observations,
    }
# Write product failures before asserting, never replace them with a green
# classification. Long test2json chunks were reassembled before line parsing.
(root / "results.json").write_text(json.dumps(results, indent=2) + "\n")
assert not re.search(r"WARNING: DATA RACE|panic:|fatal error:|test timed out|\[build failed\]|\[setup failed\]", text)
assert int((root / "test-exit.txt").read_text()) == 0
assert not any(e.get("Action") == "skip" for e in events)
for name, result in results.items():
    assert result["outcomes"] == {"pass": 2}, (name, result["outcomes"])
    obs = result["observations"]
    before = [o["value"] for o in obs if o["phase"] == "before_upgrade"]
    after = [o["value"] for o in obs if o["phase"] == "after_upgrade"]
    assert len(before) == len(after) == 2
    for old, new in zip(before, after):
        assert old["version"] == "agentbus 0.6.11 (commit f443e93c8f989b1d37082d973667706f7cccc8c2)"
        assert new["version"] == "agentbus 0.6.11-262-upgrade.aa27d46 (commit aa27d460e4df5bae60083fd1601a6f18fd409f26)"
        assert new["old_processes_stopped"] is True
        for key in ("control_home", "runner_home", "copy_path", "workspace", "session"):
            assert old[key] == new[key], (name, key)
        for key in ("control_pid", "runner_pid"):
            assert old[key] != new[key] and old[key] > 0 and new[key] > 0
        assert old["folder"]["b.txt"] == "<absent>"
        if name != "TestInPlace262CleanCopy":
            assert old["copy"]["b.txt"] == new["copy"]["b.txt"] == "t2 work\n"
    final_phase = ("folder_after_discard_restart_apply" if name.endswith("Discard")
                   else "clean_folder" if name.endswith("CleanCopy") else "folder_after_recovery")
    finals = [o["value"] for o in obs if o["phase"] == final_phase]
    assert len(finals) == 2
    for final in finals:
        assert final["a.txt"] == "ours\n" and final["inner"] == "base inner\n"
        assert final["b.txt"] == ("t2 work\n" if "Recovery" in name else "<absent>")
        assert final["c.txt"] == ("<absent>" if name.endswith("CleanCopy") else "t3\n")
print("PASS: four in-place upgrade cases passed twice, using the published source package and exact candidate.")
