"""Accept only the reported baseline failures and a fully passing candidate.

Original Go output and stderr are printed before any assertions, including
on fixture failure. The actual API/file observations stay in paired-results.
"""
import collections
import json
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
names = {
    "TestUnrecordedCopySurvivesPutAwayAndRestart": {
        "UNRECORDED_PUT_AWAY_LOSS": 2, "UNRECORDED_RECOVERY_LOSS": 2},
    "TestUnrecordedCopyCleanPutAway": {},
    "TestUnrecordedCopyDiscardSurvivesRestart": {
        "UNRECORDED_DISCARD_NOOP": 2, "UNRECORDED_DISCARD_RESURRECTION": 2},
    "TestUnrecordedCopyFailedDiscardRetainsWork": {
        "UNRECORDED_FAILED_DISCARD_NOOP": 2, "UNRECORDED_DISCARD_NOOP": 2,
        "UNRECORDED_DISCARD_RESURRECTION": 2},
}
raw = {}
for variant in ("published", "candidate"):
    events = [json.loads(line) for line in (root / f"{variant}.jsonl").read_text().splitlines() if line]
    stderr = (root / f"{variant}.stderr").read_text()
    raw[variant] = events, stderr
    print(f"::group::{variant} original Go output and stderr", flush=True)
    for event in events:
        if "Output" in event:
            print(event["Output"], end="", flush=True)
    print(stderr, end="", flush=True)
    print("\n::endgroup::", flush=True)

results = {}
for variant, (events, stderr) in raw.items():
    text = "".join(e.get("Output", "") for e in events) + stderr
    assert not re.search(
        r"WARNING: DATA RACE|panic:|fatal error:|test timed out|"
        r"\[build failed\]|FAIL.*\[setup failed\]|error obtaining buildID|"
        r"TempDir RemoveAll cleanup|race detected during execution", text
    ), f"{variant}: unrelated runtime/build/cleanup failure"
    assert not any(e.get("Action") == "skip" for e in events), f"{variant}: test skipped"
    status = int((root / f"{variant}-exit.txt").read_text())
    assert status == (1 if variant == "published" else 0), (variant, status)
    result = {"exit": status, "tests": {}}
    for name, baseline_markers in names.items():
        records = [e for e in events if e.get("Test") == name]
        outcomes = collections.Counter(e["Action"] for e in records if e.get("Action") in ("pass", "fail"))
        expected = "fail" if variant == "published" and baseline_markers else "pass"
        assert outcomes == {expected: 2}, (variant, name, outcomes)
        body = "".join(e.get("Output", "") for e in records)
        markers = collections.Counter(re.findall(r"(UNRECORDED_[A-Z_]+):", body))
        assert markers == (baseline_markers if variant == "published" else {}), (variant, name, markers)
        observations = []
        # test2json can split one long log line across multiple Output chunks.
        # Reassemble the test's stream before decoding structured observations.
        for line in body.splitlines():
            if "UNRECORDED_EVIDENCE " in line:
                observations.append(json.loads(line.split("UNRECORDED_EVIDENCE ", 1)[1]))
            # A fixture assertion must not be hidden among the expected
            # baseline failures. Ordinary logs have only these prefixes.
            location = re.match(r"\s+[\w./-]+\.go:\d+:\s+(.*)", line)
            if location:
                message = location[1]
                assert (
                    message.startswith("UNRECORDED_")
                    or message.startswith("[unrecorded-control]")
                    or message.startswith("[unrecorded-runner]")
                ), (variant, name, "unexpected test output", message)
        counts = collections.Counter(o["phase"] for o in observations)
        assert counts["build"] == 2 and counts["t1"] == 2, (variant, name, counts)
        assert counts["restarted"] >= 2, (variant, name, "missing process restart")
        starts = 6 if "Discard" in name else 4
        assert counts["runner_bundle"] == starts, (variant, name, "missing fresh bundle selection", counts)
        assert counts["settings"] == 2, (variant, name, "missing explicit Copy settings")
        if name == "TestUnrecordedCopyCleanPutAway":
            assert counts["clean_control"] == 2 and counts["put_away"] == 2, (variant, name, counts)
        else:
            assert counts["t2"] == 2 and counts["t3"] == 2, (variant, name, counts)
            assert counts["person_recovery"] == 2, (variant, name, "missing permission-only recovery")
            if name == "TestUnrecordedCopySurvivesPutAwayAndRestart":
                assert counts["folder_after_recovery"] == 2 and counts["put_away"] == 2, (variant, name, counts)
            else:
                assert counts["folder_after_discard_restart_apply"] == 2 and counts["discard_response"] == 2, (variant, name, counts)
                assert counts["discard_outcome"] == (2 if variant == "candidate" else 0), (variant, name, counts)
                if name == "TestUnrecordedCopyFailedDiscardRetainsWork":
                    assert counts["failed_discard_response"] == 2 and counts["failed_discard_kept"] == 2, (variant, name, counts)
                    assert counts["failed_discard_outcome"] == (2 if variant == "candidate" else 0), (variant, name, counts)
        for observation in observations:
            if observation["phase"] == "runner_bundle":
                assert observation["value"]["git"] == "bundle", (variant, name, observation)
                assert observation["value"]["pid"] > 0, (variant, name, observation)
            if observation["phase"] == "settings":
                value = observation["value"]
                assert value["isolation"] == "copy", (variant, name, value)
                minutes = 0 if "Discard" in name else 1
                assert value["workspaces"]["put_away_after_minutes"] == minutes, (variant, name, value)
            if observation["phase"] == "build":
                value = observation["value"]
                assert value["release_bundle"] is True, (variant, name, "not an installed binary")
                expected_version = "agentbus 0.6.11 " if variant == "published" else "agentbus 0.6.11-262-tree."
                assert expected_version in value["version"], (variant, name, value)
        result["tests"][name] = {
            "outcomes": dict(outcomes),
            "expected_assertions": dict(markers),
            "observations": observations,
        }
    unexpected = [
        e for e in events
        if e.get("Action") == "fail" and e.get("Test") and e["Test"] not in names
    ]
    assert not unexpected, (variant, "unexpected failing tests", unexpected)
    results[variant] = result

out = json.dumps(results, indent=2)
(root / "paired-results.json").write_text(out + "\n")
print(out, flush=True)
print("PASS: both published-package regressions reproduced; candidate and clean controls passed twice.")
