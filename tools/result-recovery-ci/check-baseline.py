import collections, json, pathlib, sys
lines = pathlib.Path(sys.argv[1]).read_text().splitlines()
events = [json.loads(line) for line in lines if line.startswith("{")]
failed = collections.Counter(e["Test"] for e in events if e.get("Action") == "fail" and e.get("Test"))
expected = collections.Counter({"TestCommittedResultRecovery": 3})
for mode in ("once", "every", "done"):
    expected["TestCommittedResultRecovery/" + mode] = 3
    for change in ("removed_agent", "renamed_agent", "unreadable_reply"):
        expected["TestCommittedResultRecovery/" + mode + "/" + change] = 3
assert failed == expected, (failed, expected)
output = "".join(e.get("Output", "") for e in events)
assert output.count("COMMITTED_DELIVERY_RECOVERY:") == 27, output
assert "DATA RACE" not in output
print("Verified all nine acknowledgement/restart cases fail at the intended recovery assertion, three times each.")
