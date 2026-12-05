"""Verify all four cases ran once in each history; acceptance failures stay red."""
import json
import pathlib
import re
import sys


def classify(folder):
    package = "github.com/staysup/agentbus/cmd/agentbus"
    parent = "TestPackagedCopyUpgrade"
    cases = [
        parent + "/" + name
        for name in (
            "no_update_control",
            "211_update_before_apply",
            "211_apply_before_update",
            "248_aged_update_blobs",
        )
    ]
    summary = {}
    for history in ("upgrade", "fresh"):
        records = [
            json.loads(line)
            for line in (folder / f"{history}-tests.json").read_text().splitlines()
        ]
        code = int((folder / f"{history}-exit-code.txt").read_text().strip())
        if code not in (0, 1):
            raise ValueError(f"{history}: unexpected Go exit {code}")
        if not records or any(r.get("Package") != package for r in records):
            raise ValueError(f"{history}: missing or unexpected package")
        if any(r.get("Action") == "skip" for r in records):
            raise ValueError(f"{history}: skipped test")
        output = "".join(r.get("Output", "") for r in records)
        if re.search(r"WARNING: DATA RACE|panic:|test timed out|fatal error:", output):
            raise ValueError(f"{history}: runtime failure")
        stderr = (folder / f"{history}-tests.stderr").read_text()
        if any(not line.startswith("go: downloading ") for line in stderr.splitlines()):
            raise ValueError(f"{history}: unexpected stderr")
        if {r["Test"] for r in records if "Test" in r} != {parent, *cases}:
            raise ValueError(f"{history}: incomplete or unexpected test set")
        outcomes = {}
        for test in [parent, *cases]:
            if sum(r.get("Action") == "run" and r.get("Test") == test for r in records) != 1:
                raise ValueError(f"{history}: {test} did not run exactly once")
            terminal = [
                r["Action"]
                for r in records
                if r.get("Test") == test and r.get("Action") in ("pass", "fail")
            ]
            if len(terminal) != 1:
                raise ValueError(f"{history}: {test} has no unique result")
            outcomes[test] = terminal[0]
        package_ends = [
            r["Action"]
            for r in records
            if "Test" not in r and r.get("Action") in ("pass", "fail")
        ]
        expected = "fail" if "fail" in (outcomes[t] for t in cases) else "pass"
        if outcomes[parent] != expected or package_ends != [expected]:
            raise ValueError(f"{history}: parent/package result disagrees with cases")
        if code != (1 if expected == "fail" else 0):
            raise ValueError(f"{history}: exit disagrees with recorded result")
        errors = [r for r in records if r.get("OutputType") == "error"]
        # Go1.27 marks t.Error/Fatal output as error too. Preserve those actual
        # red case results, but reject build errors or errors in passing cases.
        if any(r.get("Test") not in cases or outcomes[r["Test"]] != "fail" for r in errors):
            raise ValueError(f"{history}: error outside a recorded failing case")
        summary[history] = {
            "go_exit": code,
            "cases": {t.split("/", 1)[1]: outcomes[t] for t in cases},
            "typed_error_count": len(errors),
        }
    return summary


if __name__ == "__main__":
    folder = pathlib.Path(sys.argv[1])
    try:
        summary = classify(folder)
    except (ValueError, OSError, KeyError) as error:
        print(f"Matrix evidence invalid: {error}", file=sys.stderr)
        sys.exit(2)
    (folder / "checked-summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    print(json.dumps(summary, indent=2))
    sys.exit(1 if any(item["go_exit"] for item in summary.values()) else 0)
