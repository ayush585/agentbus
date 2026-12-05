"""Audit complete ordering receipts; product assertion failures keep CI red."""
import datetime
import json
import pathlib
import re
import sys

PACKAGE = "github.com/staysup/agentbus/cmd/agentbus"
PARENT = "TestPackagedUpdateAskReadOrdering"
CASES = ("apply_before_ask_control", "apply_after_ask_before_read")
BASE = "base first\nanchor one\nanchor two\nanchor three\nbase second\n"
APPLIED = BASE.replace("base first", "ours first")
IMPORTED = APPLIED.replace("base second", "hand second")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def preview_ok(value, paths):
    return (
        value.get("isolated") is True
        and value.get("unapplied") is bool(paths)
        and not value.get("why")
        and not value.get("stale")
        and not value.get("truncated")
        and value.get("next_before") is None
        and not value.get("conflicts")
        and value.get("count") == len(paths)
        and sorted(f["path"] for f in value.get("files", [])) == paths
    )


def apply_ok(value, paths):
    return (
        isinstance(value, dict)
        and value.get("result") == "applied"
        and value.get("files") == paths
    )


def inspect_case(records, name):
    case = name.split("/", 1)[1]
    observations = []
    for record in records:
        if record.get("Test") == name and "ORDERING " in record.get("Output", ""):
            observations.append(json.loads(record["Output"].split("ORDERING ", 1)[1]))
    first = ["first_applied", "ask_accepted"]
    if case == "apply_after_ask_before_read":
        first.reverse()
    phases = first + [
        "folder_before_read", "update_read", "person_reverted",
        "before_second_apply", "after_second_apply", "final_preview",
    ]
    require([o["phase"] for o in observations] == phases, f"{case}: missing/repeated/out-of-order receipt")
    require(all(o["test"] == name for o in observations), f"{case}: wrong test identity")
    for key in ("workspace", "first_turn", "second_turn"):
        require(len({o[key] for o in observations}) == 1 and observations[0][key],
                f"{case}: unstable {key}")
    require(observations[0]["first_turn"] != observations[0]["second_turn"], f"{case}: same turn")
    times = []
    for o in observations:
        stamp = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z", o["captured_at"])
        require(stamp is not None, f"{case}: invalid UTC capture time")
        # Go emits nanoseconds; Python 3.10's parser accepts only 3 or 6
        # fractional digits. Keep all nine for the ordering comparison.
        times.append((datetime.datetime.fromisoformat(stamp[1] + "+00:00"),
                      int((stamp[2] or "").ljust(9, "0"))))
    require(times == sorted(times), f"{case}: capture times reversed")
    counts = [o["model_calls"] for o in observations]
    require(counts == sorted(counts) and counts[:3] == [2, 2, 2] and counts[3] >= 3,
            f"{case}: model call barrier not established")
    o = {value["phase"]: value for value in observations}
    require(apply_ok(o["first_applied"]["applied"], ["a.txt"])
            and o["first_applied"]["folder_a"] == APPLIED,
            f"{case}: first Apply not established")
    ask = o["ask_accepted"]
    require(ask["http"] == 202 and ask["asked"] is True and ask["copy_a"] == APPLIED,
            f"{case}: request not accepted before read")
    require(ask["folder_a"] == (APPLIED if case == CASES[0] else BASE),
            f"{case}: Apply was on wrong side of request")
    require(o["folder_before_read"]["folder_a"] == IMPORTED
            and o["folder_before_read"]["copy_a"] == APPLIED,
            f"{case}: pre-read hand edit not established")
    require(o["update_read"]["folder_a"] == IMPORTED
            and o["update_read"]["copy_a"] == IMPORTED
            and o["update_read"]["success_note"] is True,
            f"{case}: completed Apply and hand edit not read")
    require(o["person_reverted"]["folder_a"] == APPLIED
            and o["person_reverted"]["copy_a"] == IMPORTED,
            f"{case}: person's reversion not established")
    require(o["before_second_apply"]["folder_a"] == APPLIED
            and o["before_second_apply"]["own_paths"] == ["d.txt"],
            f"{case}: unexpected turn edits")
    require(counts[3:] == [counts[3]] * 5, f"{case}: extra model call after read")
    accepted = (
        preview_ok(o["before_second_apply"]["preview"], ["d.txt"])
        and apply_ok(o["after_second_apply"]["applied"], ["d.txt"])
        and o["after_second_apply"]["folder_a"] == APPLIED
        and o["final_preview"]["http"] == 200
        and preview_ok(o["final_preview"]["preview"], [])
    )
    return observations, accepted


def classify(folder):
    summary, receipts = {}, {}
    for variant in ("main", "candidate"):
        summary[variant], receipts[variant] = [], []
        for repeat in range(1, 4):
            label = f"{variant}-{repeat}"
            records = [json.loads(line) for line in (folder / f"{label}-tests.json").read_text().splitlines()]
            code = int((folder / f"{label}-exit.txt").read_text())
            require(code in (0, 1), f"{label}: unexpected exit {code}")
            require(records and all(r.get("Package") == PACKAGE for r in records), f"{label}: wrong package")
            require(not any(r.get("Action") == "skip" for r in records), f"{label}: skipped test")
            output = "".join(r.get("Output", "") for r in records)
            require(not re.search(r"WARNING: DATA RACE|panic:|test timed out|fatal error:", output),
                    f"{label}: runtime failure")
            stderr = (folder / f"{label}-tests.stderr").read_text()
            require(all(line.startswith("go: downloading ") for line in stderr.splitlines()),
                    f"{label}: unexpected stderr")
            cases = [PARENT + "/" + name for name in CASES]
            require({r["Test"] for r in records if "Test" in r} == {PARENT, *cases},
                    f"{label}: unexpected or incomplete test set")
            outcomes, observations = {}, {}
            for name in [PARENT, *cases]:
                require(sum(r.get("Action") == "run" and r.get("Test") == name for r in records) == 1,
                        f"{label}: {name} did not run once")
                ends = [r["Action"] for r in records
                        if r.get("Test") == name and r.get("Action") in ("pass", "fail")]
                require(len(ends) == 1, f"{label}: no unique result for {name}")
                outcomes[name] = ends[0]
                if name in cases:
                    rows, accepted = inspect_case(records, name)
                    require((ends[0] == "pass") == accepted,
                            f"{label}: assertion result disagrees with receipts for {name}")
                    observations[name.split("/", 1)[1]] = rows
            expected = "fail" if any(outcomes[c] == "fail" for c in cases) else "pass"
            package_ends = [r["Action"] for r in records
                            if "Test" not in r and r.get("Action") in ("pass", "fail")]
            require(outcomes[PARENT] == expected and package_ends == [expected]
                    and code == int(expected == "fail"), f"{label}: inconsistent terminal result")
            errors = [r for r in records if r.get("OutputType") == "error"]
            require(all(r.get("Test") in cases and outcomes[r["Test"]] == "fail" for r in errors),
                    f"{label}: error outside failed case")
            summary[variant].append({
                "repeat": repeat, "go_exit": code, "typed_error_count": len(errors),
                "cases": {c.split("/", 1)[1]: outcomes[c] for c in cases},
            })
            receipts[variant].append({"repeat": repeat, "cases": observations})
    return summary, receipts


if __name__ == "__main__":
    root = pathlib.Path(sys.argv[1])
    try:
        summary, receipts = classify(root)
    except (ValueError, OSError, KeyError, TypeError) as error:
        print(f"Ordering evidence invalid: {error}", file=sys.stderr)
        sys.exit(2)
    (root / "ordering-summary.json").write_text(json.dumps(summary, indent=2) + "\n")
    (root / "ordering-observations.json").write_text(json.dumps(receipts, indent=2) + "\n")
    print(json.dumps(summary, indent=2))
    sys.exit(1 if any(item["go_exit"] for runs in summary.values() for item in runs) else 0)
