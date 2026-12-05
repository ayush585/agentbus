import collections
import json
import pathlib
import sys
raw = pathlib.Path(sys.argv[1]).read_text()
assert "WARNING: DATA RACE" not in raw
records = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
failures = collections.Counter(r["Test"] for r in records if r.get("Action") == "fail" and "Test" in r)
expected = {"TestSchedulingNeverPublishesRefusalNotices": 3}
for mode in ("once", "every", "done"):
    expected["TestSchedulingNeverPublishesRefusalNotices/" + mode] = 3
assert failures == expected, (failures, expected)
assert raw.count("scheduling called the notice publisher") == 9
print("Confirmed all three schedulers invoke publication on the published revision, three times each.")
