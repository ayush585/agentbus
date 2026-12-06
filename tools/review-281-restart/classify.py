"""Classify the focused regression without changing its process exit."""

import json
from pathlib import Path
import re
import sys


TEST = "TestQueuedContinueSupersededSurvivesRestart"
PACKAGE = "github.com/staysup/agentbus/jobs"
OBSERVATION = "REVIEW_281_RESTART_OBSERVATION "
MISSING = "REVIEW_281_CONTRACT_MISSING:"
PASSED = "REVIEW_281_RESTART_ASSERTIONS_PASSED"
BASELINE_FAILURES = [
    "replacement did not terminally supersede the queued continuation",
    "superseded queue state did not survive reopening",
    "reconciliation did not publish exactly once across reopening",
    "continuation must have exactly one terminal event",
    "continuation must have exactly one terminal event",
    "continuation was admitted after its backoff",
    "continuation revived or acquired an attempt",
]


def require(ok, message):
    if not ok:
        raise ValueError(message)


def classify(folder, variant):
    result = {"variant": variant, "classification": "invalid_or_unexpected_run"}
    try:
        require(variant in ("main", "pr281"), "unknown source variant")
        go_exit = int((folder / "go.exit").read_text())
        tee_exit = int((folder / "tee.exit").read_text())
        result.update(go_exit=go_exit, tee_exit=tee_exit)
        require(tee_exit == 0, "test output collector failed")
        require((folder / "source-guards.exit").read_text().strip() == "0",
                "source guards failed")
        rows = []
        for line in (folder / "test.jsonl").read_text(encoding="utf-8").splitlines():
            if line.startswith("go: downloading "):
                continue
            rows.append(json.loads(line))
        require(rows, "no test events")
        require(all(r.get("Package") == PACKAGE for r in rows), "unexpected package")
        require(all(r.get("Test", TEST) == TEST for r in rows), "unexpected test")
        output = "".join(r.get("Output", "") for r in rows)
        for marker in ("panic:", "fatal error:", "WARNING: DATA RACE",
                       "race detected", "test timed out", "[build failed]"):
            require(marker not in output, "runtime or build failure")
        require(not any(r.get("Action") == "skip" for r in rows), "test skipped")
        test_rows = [r for r in rows if r.get("Test") == TEST]
        require(sum(r.get("Action") == "run" for r in test_rows) == 3,
                "did not start all three repetitions")
        # test2json may split one long log line across several Output events.
        # Reconstruct the test stream before checking complete diagnostic lines.
        test_output = "".join(r.get("Output", "") for r in test_rows)
        for line in test_output.splitlines():
            if line.startswith(("=== RUN   " + TEST, "--- FAIL: " + TEST,
                                "--- PASS: " + TEST)):
                continue
            match = re.fullmatch(
                r"\s+retry_restart_review_test\.go:\d+: (.*)", line)
            require(match is not None, "unexpected test diagnostic")
            require(match[1].startswith((OBSERVATION, MISSING, PASSED)),
                    "unexpected fixture or helper failure")
        observations = []
        for line in output.splitlines():
            if OBSERVATION in line:
                observations.append(json.loads(line.split(OBSERVATION, 1)[1]))
        require(len(observations) == 3, "missing complete observation")
        for obs in observations:
            require(obs["preconditions_passed"] is True and
                    obs["reopened_before_reconciliation"] is True,
                    "restart preconditions missing")
            ids = [obs[k] for k in ("continuation_job", "replacement_finished",
                                   "unrelated_finished", "late_control_finished")]
            require(all(ids) and len(set(ids)) == 4, "positive control identity missing")
            if variant == "main":
                require(obs["admitted_state"] == "queued" and
                        obs["reopened_state"] == "queued" and
                        obs["admitted_reason"] == "" and obs["reopened_reason"] == "",
                        "baseline differs before reconciliation")
                require(obs["reconcile_stored"] == [0, 0, 0] and
                        not obs["first_events"] and not obs["final_events"],
                        "baseline terminal record differs")
                require(obs["late_probe_took"] is True and
                        obs["late_probe_job"] == obs["continuation_job"] and
                        obs["final_state"] == "taken" and obs["final_reason"] == "" and
                        obs["continuation_attempts"] == 1 and
                        obs["contract_failures"] == BASELINE_FAILURES,
                        "baseline did not demonstrate the unsuperseded continuation")
            else:
                require(all(obs[k] == "cancelled" for k in
                            ("admitted_state", "reopened_state", "final_state")) and
                        all(obs[k] == "superseded" for k in
                            ("admitted_reason", "reopened_reason", "final_reason")),
                        "PR terminal queue state differs")
                require(obs["reconcile_stored"] == [1, 0, 0] and
                        obs["first_events"] == obs["final_events"] and
                        len(obs["final_events"]) == 1, "PR record is not durable exactly once")
                ev = obs["final_events"][0]
                require(ev["id"] == "evt_tn_" + obs["continuation_job"] and
                        ev["turn"] == obs["continuation_turn"] and
                        ev["kind"] == "turn.ended" and ev["state"] == "stopped" and
                        ev["error"] == "superseded" and not ev.get("session"),
                        "PR terminal event differs")
                require(obs["late_probe_took"] is False and
                        obs["late_probe_job"] == "" and
                        obs["continuation_attempts"] == 0 and not obs["contract_failures"],
                        "PR continuation revived or an assertion failed")
        expected = "fail" if variant == "main" else "pass"
        require(sum(r.get("Action") == expected for r in test_rows) == 3,
                "repetitions did not have the expected result")
        require(not any(r.get("Action") == ("pass" if expected == "fail" else "fail")
                        for r in test_rows), "mixed repetition results")
        package_ends = [r for r in rows if "Test" not in r and
                        r.get("Action") in ("pass", "fail")]
        require(len(package_ends) == 1 and package_ends[0]["Action"] == expected,
                "package result differs")
        require(go_exit == (1 if variant == "main" else 0), "unexpected Go exit")
        require(output.count(MISSING) == (3 if variant == "main" else 0) and
                output.count(PASSED) == (0 if variant == "main" else 3),
                "contract completion markers differ")
        result.update(
            classification=("expected_baseline_contract_failure" if variant == "main"
                            else "pr_restart_contract_passed"),
            repetitions=3,
            observations=observations,
            limit="Synchronous store reopen and queue reconciliation; no killed process, "
                  "HTTP runner, live vendor, full gate or broader PR behavior tested.",
        )
    except (OSError, ValueError, TypeError, KeyError) as exc:
        result["validation_error"] = str(exc)
    (folder / "classification.json").write_text(
        json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({k: v for k, v in result.items() if k != "observations"}))
    return 1 if result["classification"] == "invalid_or_unexpected_run" else 0


if __name__ == "__main__":
    sys.exit(classify(Path(sys.argv[1]), sys.argv[2]))
