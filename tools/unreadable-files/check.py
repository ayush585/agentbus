import collections
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
test = "TestXProcUnreadableTurnFilesStayVisible"
bad_cases = [
    "agent succeeds but files cannot be read",
    "agent fails and files cannot be read",
    "agent stopped and files cannot be read",
]
control = "readable copy with no changes"
why = "the workspace could not be read at the end"
summary = {}

for variant in ("main", "candidate"):
    events = [json.loads(line) for line in (root / f"{variant}.jsonl").read_text().splitlines()]
    outcomes = collections.defaultdict(collections.Counter)
    observations = []
    unexpected_errors = []
    for event in events:
        if event.get("Action") in ("pass", "fail", "skip") and event.get("Test"):
            outcomes[event["Test"]][event["Action"]] += 1
        output = event.get("Output", "")
        marker = "unreadable-files-evidence: "
        if marker in output:
            observations.append(json.loads(output.split(marker, 1)[1]))
        # Assertion output has a Go source location. Exclude only the intended
        # missing-field assertion and our structured observation.
        if "unreadable_files_xprocess_integration_test.go:" in output:
            if marker not in output and "missing recorded files warning" not in output:
                unexpected_errors.append(output)
    assert not unexpected_errors, (variant, unexpected_errors)
    assert sum(v["skip"] for v in outcomes.values()) == 0, (variant, "a test skipped", outcomes)
    expected_top = "fail" if variant == "main" else "pass"
    assert outcomes[test] == {expected_top: 3}, (variant, outcomes)
    for case in bad_cases + [control]:
        key = test + "/" + case.replace(" ", "_")
        expected = "fail" if variant == "main" and case in bad_cases else "pass"
        assert outcomes[key] == {expected: 3}, (variant, key, outcomes[key])
        rows = [o for o in observations if o["case"] == case]
        assert len(rows) == 3, (variant, case, rows)
        for row in rows:
            assert row["changes"]["count"] == row["diff_files"]["count"] == row["record"]["files_count"] == 0
            if case in bad_cases:
                assert row["changes"]["error"] == why, row
                expected_warning = None if variant == "main" else why
                assert row["diff_files"].get("error") == expected_warning, row
                assert row["record"].get("files_error") == expected_warning, row
            else:
                assert row["changes"].get("error") is None, row
                assert row["diff_files"].get("error") is None, row
                assert row["record"].get("files_error") is None, row
    result = int((root / f"{variant}-exit.txt").read_text())
    assert result == (1 if variant == "main" else 0), (variant, result)
    summary[variant] = {"exit": result, "tests": dict(outcomes), "observations": observations}

(root / "paired-results.json").write_text(json.dumps(summary, indent=2) + "\n")
print(json.dumps(summary, indent=2))
print("PASS: main loses both warnings 3/3 in each unreadable outcome; candidate preserves both 3/3; unchanged-copy control passes on both.")
