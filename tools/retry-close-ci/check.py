"""Classify a passing observation of existing behavior, not a production fix."""

import collections
import datetime
import json
import pathlib
import sys

logs = pathlib.Path(sys.argv[1])
assert (logs / "focused.exit").read_text().strip() == "0", "measurement must exit zero"
stderr = (logs / "focused.stderr").read_text()
assert all(
    line.startswith("go: downloading ") or not line.strip()
    for line in stderr.splitlines()
), f"unexpected stderr: {stderr}"
events = [json.loads(line) for line in (logs / "focused.jsonl").read_text().splitlines()]
counts = collections.Counter((e.get("Test"), e["Action"]) for e in events)
test = "TestXProcDelayedRetryAfterClose"
assert counts[test + "/left_open", "pass"] == 3, counts
assert counts[test + "/explicit_close", "pass"] == 3, counts
assert counts[test, "pass"] == 3, counts
assert counts[None, "pass"] == 1, counts
assert not any(e["Action"] == "fail" for e in events), "unexpected test or cleanup failure"
assert not any(e["Action"] == "skip" for e in events), "unexpected skip"
outputs = [e for e in events if e["Action"] == "output"]
text = "".join(e.get("Output", "") for e in outputs)
for forbidden in ("inconclusive:", "WARNING: DATA RACE", "panic:", "test timed out"):
    assert forbidden not in text, forbidden
for name, marker in (
    ("left_open", "LEFT_OPEN_RECOVERED_EXISTING_COPY:"),
    ("explicit_close", "RETRY_AFTER_CLOSE_RECREATED_COPY:"),
):
    matching = [e for e in outputs if marker in e.get("Output", "")]
    assert len(matching) == 3, (marker, len(matching))
    assert all(e.get("Test") == test + "/" + name for e in matching)

observations = []
for e in outputs:
    marker = "RETRY_CLOSE_OBSERVATION "
    if marker in e.get("Output", ""):
        row = json.loads(e["Output"].split(marker, 1)[1])
        assert e["Test"] == test + "/" + row["mode"]
        observations.append(row)
assert collections.Counter(o["mode"] for o in observations) == {
    "left_open": 3, "explicit_close": 3
}
assert len({o["retry"] for o in observations}) == 6


def time(value):
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))


for o in observations:
    assert o["retry_state"] == "finished", o
    assert o["turn_count"] == 3 and o["retry_count"] == 1, o
    assert o["vendor_calls"] == 2 and len(o["reports"]) == 2, o
    assert o["closed_after"] is None and o["copy_exists"] is True, o
    assert time(o["retry_asked"]) < time(o["recovered_at"]) < time(o["retry_due"]), o
    assert time(o["retry_started"]) >= time(o["retry_due"]), o
    assert o["reports"][0]["cwd"] == o["reports"][1]["cwd"], o
    assert o["session_event_counts"]["run.started"] == 3, o
    assert o["session_event_counts"]["run.ended"] == 3, o
    files = o["reports"][1]["files"]
    if o["mode"] == "explicit_close":
        assert o["close_event"], o
        assert time(o["closed_at"]) < time(o["recovered_at"]), o
        assert time(o["closed_at"]) < time(o["retry_started"]), o
        assert files["base.txt"] == "edited during outage\n" and "draft.txt" not in files, o
    else:
        assert not o["close_event"], o
        assert files["base.txt"] == "before outage\n", o
        assert files["draft.txt"] == "unapplied work\n", o

(logs / "observations.json").write_text(json.dumps(observations, indent=2) + "\n")
(logs / "classification.txt").write_text(
    "Three paired repetitions reproduced automatic retry and fresh copy recreation after Close.\n"
    "The left-open control recovered the original copy and unapplied draft three times.\n"
    "This passing diagnostic measures existing behavior; it is not a production fix or gate.\n"
    "Agent, vendor and wall are stand-ins; control and separate runner are real processes.\n"
    "Intended retry/Close semantics remain unresolved. No person-folder write or data-loss claim.\n"
)
print((logs / "classification.txt").read_text(), end="")
