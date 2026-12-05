import collections
import json
import pathlib
import sys

raw = pathlib.Path(sys.argv[1]).read_text()
assert "WARNING: DATA RACE" not in raw, "unexpected race"
events = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
failures = collections.Counter(e["Test"] for e in events if e.get("Action") == "fail" and "Test" in e)
expected = {"TestWritableCustomKindCanBeSelected": 3, "TestKindSelectionSixteenMixedNames": 3}
for kind in ("x.review-bot.ready", "x.review_bot.check-done", "x.review.note.item.deep", "x.review.note..done", "x.review.note."):
    expected["TestWritableCustomKindCanBeSelected/" + kind] = 3
assert failures == expected, ("unexpected failure set", failures, expected)
for name in ("TestKindSelectionCompatibility", "TestCustomEventRefusals"):
    count = sum(e.get("Action") == "pass" and e.get("Test") == name for e in events)
    assert count == 3, (name, count)
assert raw.count("POST=201 GET-kind=400") == 15, "expected five written-but-unselectable kinds three times"
print("Confirmed only the expected contract failures, three times; compatibility and writer refusals pass.")
