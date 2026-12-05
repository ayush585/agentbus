import collections
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
process_test = "TestXProcTurnReviewUsesFinalJobState"
state_test = "TestTurnReviewStateMatchesDetail"
legacy_test = "TestTurnReviewKeepsResultSessionFiles"
cases = [
    "queued",
    "agent exited but job is still finishing",
    "successful agent but failed checkpoint",
    "agent failed",
    "stopped before job finish",
    "stopped job",
    "finished",
]
summary = {}

# Print the original Go output before classifying anything, including on a
# failed fixture, so reviewers can inspect every assertion and helper log.
for stem in ("main-api", "candidate-api", "main", "candidate"):
    rows = [json.loads(line) for line in (root / f"{stem}.jsonl").read_text().splitlines()]
    text = "".join(row.get("Output", "") for row in rows)
    stderr = (root / f"{stem}.stderr").read_text()
    print(f"RAW GO OUTPUT BEGIN {stem}", flush=True)
    print(text, end="", flush=True)
    print(stderr, end="", flush=True)
    print(f"RAW GO OUTPUT END {stem}", flush=True)

for variant in ("main", "candidate"):
    summary[variant] = {}
    for kind in ("api", "process"):
        stem = f"{variant}-api" if kind == "api" else variant
        events = [json.loads(line) for line in (root / f"{stem}.jsonl").read_text().splitlines()]
        outcomes = collections.defaultdict(collections.Counter)
        observations = []
        unexpected_errors = []
        for event in events:
            if event.get("Action") in ("pass", "fail", "skip") and event.get("Test"):
                outcomes[event["Test"]][event["Action"]] += 1
            output = event.get("Output", "")
            marker = "review-state-evidence: "
            if marker in output:
                observations.append(json.loads(output.split(marker, 1)[1]))
            source = "turn_review_state_test.go:" if kind == "api" else "review_state_xprocess_integration_test.go:"
            if source in output:
                allowed = ("diff state ", "record state ") if kind == "api" else (marker, "review state disagrees with detail")
                if not any(message in output for message in allowed):
                    unexpected_errors.append(output)
        full_output = "".join(e.get("Output", "") for e in events) + (root / f"{stem}.stderr").read_text()
        for diagnostic in ("WARNING: DATA RACE", "race detected during execution", "panic:", "fatal error:", "[build failed]", "test timed out"):
            assert diagnostic not in full_output, (variant, kind, diagnostic)
        expected_assertions = 0 if variant == "candidate" else 12 if kind == "api" else 6
        if kind == "api":
            assertions = sum("turn_review_state_test.go:" in e.get("Output", "") and any(s in e.get("Output", "") for s in ("diff state ", "record state ")) for e in events)
        else:
            assertions = sum("review_state_xprocess_integration_test.go:" in e.get("Output", "") and "review state disagrees with detail" in e.get("Output", "") for e in events)
        assert assertions == expected_assertions, (variant, kind, assertions, expected_assertions)
        assert not unexpected_errors, (variant, kind, unexpected_errors)
        assert sum(v["skip"] for v in outcomes.values()) == 0, (variant, kind, outcomes)
        expected = "fail" if variant == "main" else "pass"
        if kind == "api":
            assert outcomes[state_test] == {expected: 3}, (variant, outcomes)
            assert outcomes[legacy_test] == {"pass": 3}, (variant, outcomes)
            for case in cases:
                key = state_test + "/" + case.replace(" ", "_")
                action = expected if case == "successful agent but failed checkpoint" else "pass"
                assert outcomes[key] == {action: 3}, (variant, key, outcomes[key])
        else:
            assert outcomes[process_test] == {expected: 3}, (variant, outcomes)
            assert len(observations) == 3, (variant, observations)
            for row in observations:
                assert row["changes_error"] == "the workspace could not be read at the end", row
                assert row["exit_code"] == 0 and row["detail_state"] == "failed", row
                want = "finished" if variant == "main" else "failed"
                assert row["diff_state"] == row["record_state"] == want, row
        result = int((root / f"{stem}-exit.txt").read_text())
        assert result == (1 if variant == "main" else 0), (variant, kind, result)
        summary[variant][kind] = {"exit": result, "tests": dict(outcomes), "observations": observations}

(root / "paired-results.json").write_text(json.dumps(summary, indent=2) + "\n")
print(json.dumps(summary, indent=2))
print("PASS: main misreports final review state 3/3; candidate agrees with detail 3/3; all lifecycle and legacy file controls pass on both.")
