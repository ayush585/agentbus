"""Preserve every result, distinguish setup failures, and keep acceptance red."""
import collections
import json
import os
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
parent = "TestPackagedCopyUpgrade"
cases = ("no_update_control", "211_update_before_apply",
         "211_apply_before_update", "248_aged_update_blobs")
product_prefixes = (
    "Preview after upgrade failed:", "Preview after upgrade is not an open Copy",
    "Apply after upgrade failed:", "Apply after upgrade wrote ",
)
log_prefixes = (
    "[source control]", "[source runner]", "[target control]", "[target runner]",
    "installed and running:", "source runner selected its own checked tools bundle",
    "target runner selected its own checked tools bundle", "source Preview,",
    "target Preview:", "target Apply:", "model calls at source stop=",
    "source control exited (pid ", "source runner exited (pid ",
    "target control exited (pid ", "target runner exited (pid ",
    "aged control blobs and removed ", "startup sweep reclaimed the unreferenced canary;",
    "fixture diagnostics:", "service log ",
)

def product_assertion(message):
    return message.startswith(product_prefixes) or re.match(r"folder [abcd]\.txt after Apply =", message) is not None

summary = []
for history in ("upgrade", "fresh"):
    for case in cases:
        folder = root / history / case
        result = {"target": os.environ["TARGET_NAME"], "history": history, "case": case,
                  "outcome": "error", "problems": []}
        try:
            execution = json.loads((folder / "execution.json").read_text())
            events = [json.loads(line) for line in (folder / "tests.jsonl").read_text().splitlines() if line]
            stderr = (folder / "tests.stderr").read_text()
            text = "".join(e.get("Output", "") for e in events)
            print(f"::group::{history}/{case} ORIGINAL OUTPUT", flush=True)
            print(text, end="", flush=True)
            print(stderr, flush=True)
            print("::endgroup::", flush=True)
            name = parent + "/" + case
            assert not execution["outer_timeout"], "outer test timeout"
            assert not execution["leftover_pids"], "test left processes behind"
            assert execution["go_exit"] in (0, 1), "unexpected Go exit"
            assert not re.search(r"WARNING: DATA RACE|panic:|fatal error:|test timed out|"
                                 r"TempDir RemoveAll cleanup|\[build failed\]", text + stderr), "runtime/build/cleanup failure"
            assert not any(e.get("Action") == "skip" for e in events), "test skipped"
            assert all(line.startswith("go: downloading ") for line in stderr.splitlines()), "unexpected stderr"
            assert {e["Test"] for e in events if "Test" in e} == {parent, name}, "wrong test set"
            ends = {}
            for test in (parent, name):
                assert sum(e.get("Test") == test and e["Action"] == "run" for e in events) == 1, "wrong run count"
                terminal = [e["Action"] for e in events if e.get("Test") == test and e["Action"] in ("pass", "fail")]
                assert len(terminal) == 1, "missing terminal outcome"
                ends[test] = terminal[0]
            package_ends = [e["Action"] for e in events if "Test" not in e and e["Action"] in ("pass", "fail")]
            assert ends[parent] == ends[name] and package_ends == [ends[name]], "inconsistent outcomes"
            assert execution["go_exit"] == (1 if ends[name] == "fail" else 0), "inconsistent exit"
            body = "".join(e.get("Output", "") for e in events if e.get("Test") == name)
            errors = []
            for line in body.splitlines():
                match = re.match(r"\s+[\w./-]+\.go:\d+: (.*)", line)
                if match:
                    message = match[1]
                    assert product_assertion(message) or message.startswith(log_prefixes), "fixture assertion: " + message
                    if product_assertion(message):
                        errors.append(message)
            assert "did not stop within" not in body, "process cleanup timed out"
            # Require reaching the full upgraded lifecycle before calling a
            # failed assertion a product result rather than a broken fixture.
            assert "source Preview," in body and "target Preview:" in body, "Preview stage not reached"
            assert "target Apply:" in body, "Apply stage not reached"
            assert "source runner selected its own checked tools bundle" in body, "source bundle not selected"
            assert "target runner selected its own checked tools bundle" in body, "target bundle not selected"
            versions = re.findall(r"installed and running: agentbus (\S+) \(commit ([0-9a-f]{40})\)", body)
            source_sha = ("f443e93c8f989b1d37082d973667706f7cccc8c2" if history == "upgrade"
                          else os.environ["TARGET_SHA"])
            assert versions == [
                ("0.6.11" if history == "upgrade" else os.environ["TARGET_VERSION"], source_sha),
                (os.environ["TARGET_VERSION"], os.environ["TARGET_SHA"]),
            ], "running version mismatch"
            calls = re.findall(r"model calls at source stop=(\d+), after target Preview/Apply=(\d+)", body)
            assert len(calls) == 1 and calls[0][0] == calls[0][1], "model turn repaired state after restart"
            if case == "248_aged_update_blobs":
                assert "startup sweep reclaimed the unreferenced canary; runner cache is empty" in body, "cleanup not proved"
                assert re.search(r"aged control blobs and removed [1-9]\d* runner cache blobs", body), "cache not emptied"
            typed_errors = [e for e in events if e.get("OutputType") == "error"]
            assert all(e.get("Test") == name for e in typed_errors), "error outside this case"
            if ends[name] == "fail":
                assert errors, "unclassified test failure"
                # Error-typed chunks can split across lines; every error line
                # must belong to a known target assertion, not setup/timeout.
                typed_body = "".join(e.get("Output", "") for e in typed_errors)
                for line in typed_body.splitlines():
                    m = re.match(r"\s+[\w./-]+\.go:\d+: (.*)", line)
                    if m:
                        assert product_assertion(m[1]), "fixture assertion: " + m[1]
            else:
                assert not errors and not typed_errors, "passing test contains errors"
            result.update({
                "outcome": "pass" if ends[name] == "pass" else "product_failure",
                "go_exit": execution["go_exit"], "problems": errors,
                "hand_edits_preserved": not any(e.startswith(("folder a.txt ", "folder b.txt ")) for e in errors),
                "preview_correct": not any(e.startswith("Preview after upgrade") for e in errors),
                "apply_correct": not any(e.startswith(("Apply after upgrade", "folder ")) for e in errors),
                "source_preview": [line.strip() for line in body.splitlines() if "source Preview," in line],
                "target_preview": [line.strip() for line in body.splitlines() if "target Preview:" in line],
                "target_apply": [line.strip() for line in body.splitlines() if "target Apply:" in line],
                "running_versions": versions, "model_calls": calls[0],
            })
        except (AssertionError, OSError, ValueError, KeyError) as error:
            result["problems"].append(str(error))
        summary.append(result)

assert len(summary) == 8
(root / "results.json").write_text(json.dumps(summary, indent=2) + "\n")
print(json.dumps(summary, indent=2), flush=True)
counts = collections.Counter(r["outcome"] for r in summary)
text = f"## {os.environ['TARGET_NAME']} — {os.environ['TARGET_SHA']}\n\n"
text += "| History | Case | Result | Hand edits | Preview | Apply |\n|---|---|---|---|---|---|\n"
for result in summary:
    def show(key):
        return {True: "preserved/pass", False: "FAIL", None: "not established"}[result.get(key)]
    text += (f"| {result['history']} | {result['case']} | {result['outcome']} | "
             f"{show('hand_edits_preserved')} | {show('preview_correct')} | {show('apply_correct')} |\n")
text += "\nProduct failures remain failed acceptance checks; errors are not product verdicts.\n"
(root / "SUMMARY.md").write_text(text)
if os.environ.get("GITHUB_STEP_SUMMARY"):
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as out:
        out.write(text)
print("MATRIX COUNTS " + json.dumps(dict(counts)), flush=True)
sys.exit(2 if counts["error"] else 1 if counts["product_failure"] else 0)
