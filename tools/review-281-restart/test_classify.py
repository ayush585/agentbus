"""Collector controls; run only in Actions for this review carrier."""

import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest

import classify


def observation(variant):
    result = {
        "preconditions_passed": True, "reopened_before_reconciliation": True,
        "continuation_job": "job_retry", "continuation_turn": "turn_retry",
        "replacement_finished": "job_replacement",
        "unrelated_finished": "job_unrelated", "late_control_finished": "job_late",
    }
    if variant == "main":
        result.update(
            admitted_state="queued", reopened_state="queued", final_state="taken",
            admitted_reason="", reopened_reason="", final_reason="",
            reconcile_stored=[0, 0, 0], first_events=None, final_events=None,
            late_probe_took=True, late_probe_job="job_retry", continuation_attempts=1,
            contract_failures=classify.BASELINE_FAILURES,
        )
    else:
        event = {
            "id": "evt_tn_job_retry", "kind": "turn.ended", "turn": "turn_retry",
            "state": "stopped", "error": "superseded",
            "time": "2026-12-06T12:00:10Z",
        }
        result.update(
            admitted_state="cancelled", reopened_state="cancelled",
            final_state="cancelled", admitted_reason="superseded",
            reopened_reason="superseded", final_reason="superseded",
            reconcile_stored=[1, 0, 0], first_events=[event], final_events=[event],
            late_probe_took=False, late_probe_job="", continuation_attempts=0,
            contract_failures=None,
        )
    return result


def events(variant, split=False, extra=""):
    rows = [{"Action": "start", "Package": classify.PACKAGE}]
    state = "fail" if variant == "main" else "pass"

    def output(text):
        # Seventeen-character chunks cut prefixes, markers and JSON strings.
        chunks = [text[n:n + 17] for n in range(0, len(text), 17)] if split else [text]
        for chunk in chunks:
            rows.append({"Action": "output", "Package": classify.PACKAGE,
                         "Test": classify.TEST, "Output": chunk})

    for _ in range(3):
        rows.append({"Action": "run", "Package": classify.PACKAGE, "Test": classify.TEST})
        output("=== RUN   " + classify.TEST + "\n")
        output("    retry_restart_review_test.go:228: " + classify.OBSERVATION +
               json.dumps(observation(variant)) + "\n")
        if extra:
            output(extra)
        output("    retry_restart_review_test.go:230: " +
               (classify.MISSING + " " + "; ".join(classify.BASELINE_FAILURES)
                if variant == "main" else classify.PASSED) + "\n")
        output("--- " + state.upper() + ": " + classify.TEST + " (0.01s)\n")
        rows.append({"Action": state, "Package": classify.PACKAGE, "Test": classify.TEST})
    rows.append({"Action": state, "Package": classify.PACKAGE})
    return rows


class ClassifierTest(unittest.TestCase):
    def check(self, variant, rows):
        with tempfile.TemporaryDirectory() as temporary:
            folder = Path(temporary)
            (folder / "go.exit").write_text("1\n" if variant == "main" else "0\n")
            (folder / "tee.exit").write_text("0\n")
            (folder / "source-guards.exit").write_text("0\n")
            (folder / "test.jsonl").write_text(
                "".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()):
                code = classify.classify(folder, variant)
            receipt = json.loads((folder / "classification.json").read_text(encoding="utf-8"))
            return code, receipt

    def test_split_output_matches_complete_lines(self):
        for variant in ("main", "pr281"):
            with self.subTest(variant=variant):
                whole = self.check(variant, events(variant))
                chunks = self.check(variant, events(variant, split=True))
                self.assertEqual(whole[0], 0)
                self.assertEqual(chunks, whole)
                self.assertEqual(chunks[1]["repetitions"], 3)

    def test_unexpected_diagnostic_is_rejected_after_reassembly(self):
        for variant in ("main", "pr281"):
            for diagnostic in (
                "    retry_restart_review_test.go:250: unexpected SQL failure\n",
                "    retry_test.go:102: take: false setup failure\n",
                "unexpected unprefixed output\n",
            ):
                with self.subTest(variant=variant, diagnostic=diagnostic):
                    code, receipt = self.check(
                        variant, events(variant, split=True, extra=diagnostic))
                    self.assertEqual(code, 1)
                    self.assertEqual(receipt["classification"], "invalid_or_unexpected_run")
                    self.assertIn(receipt["validation_error"], (
                        "unexpected fixture or helper failure", "unexpected test diagnostic"))

    def test_split_race_diagnostic_is_rejected(self):
        code, receipt = self.check(
            "pr281", events("pr281", split=True, extra="WARNING: DATA RACE\n"))
        self.assertEqual(code, 1)
        self.assertEqual(receipt["validation_error"], "runtime or build failure")

    def test_incomplete_observation_is_rejected(self):
        rows = events("pr281")
        for row in rows:
            if classify.OBSERVATION in row.get("Output", ""):
                row["Output"] = row["Output"].rstrip()[:-1] + "\n"
                break
        code, receipt = self.check("pr281", rows)
        self.assertEqual(code, 1)
        self.assertEqual(receipt["classification"], "invalid_or_unexpected_run")


if __name__ == "__main__":
    unittest.main()
