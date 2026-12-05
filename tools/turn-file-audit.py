import json
import os
import pathlib
import re
import subprocess
import tempfile
import time

track = os.environ["TRACK"]
run, carrier, artifact = {
    "warnings": (
        47560045774,
        "929d2a38201c78c7e968f4b1c3d96420e364cced",
        "unreadable-files-paired",
    ),
    "state": (
        47561610504,
        "7f4e099f5d7be64631cabdfe6dd7148384cdff7d",
        "turn-review-state-paired",
    ),
}[track]
repo = "ayush585/agentbus"


def api(path):
    return json.loads(subprocess.check_output(["gh", "api", path]))


meta = api(f"repos/{repo}/actions/runs/{run}")
assert meta["head_sha"] == carrier, meta["head_sha"]
found = None
for _ in range(60):
    artifacts = api(f"repos/{repo}/actions/runs/{run}/artifacts")["artifacts"]
    found = next((a for a in artifacts if a["name"] == artifact and not a["expired"]), None)
    if found:
        break
    time.sleep(10)
assert found, f"paired artifact did not arrive: {run} {artifact}"
print("ARTIFACT", json.dumps({k: found.get(k) for k in ("id", "name", "size_in_bytes", "digest")}), flush=True)
root = pathlib.Path(tempfile.mkdtemp(prefix="turn-file-audit-"))
subprocess.run(
    ["gh", "run", "download", str(run), "-R", repo, "-n", artifact, "-D", str(root)],
    check=True,
)
assert (root / "carrier.txt").read_text().strip() == carrier
result_path = root / "paired-results.json"
result = json.loads(result_path.read_text()) if result_path.exists() else None
groups = ("main", "candidate") if track == "warnings" else ("main-api", "candidate-api", "main", "candidate")
raw = {}
for stem in groups:
    lines = (root / f"{stem}.jsonl").read_text().splitlines()
    events = [json.loads(line) for line in lines]
    output = "".join(e.get("Output", "") for e in events)
    stderr = (root / f"{stem}.stderr").read_text()
    print(f"RAW GO OUTPUT BEGIN {track} {stem}", flush=True)
    print(output, end="", flush=True)
    print(stderr, end="", flush=True)
    print(f"RAW GO OUTPUT END {track} {stem}", flush=True)
    raw[stem] = events, output, stderr
for stem, (events, output, stderr) in raw.items():
    for text in (output, stderr):
        for bad in ("WARNING: DATA RACE", "race detected during execution", "panic:", "fatal error:", "[build failed]", "test timed out"):
            assert bad not in text, (stem, bad)
    assert not any(e.get("Action") == "skip" for e in events), (stem, "unexpected skip")
    assertion = (
        "missing recorded files warning" if track == "warnings"
        else r"(?:diff|record) state " if stem.endswith("-api")
        else "review state disagrees with detail"
    )
    assertion_lines = [line for line in output.splitlines() if re.search(r"_test\.go:\d+: " + assertion, line)]
    expected = 0 if stem.startswith("candidate") else 18 if track == "warnings" else 12 if stem.endswith("-api") else 6
    assert len(assertion_lines) == expected, (stem, "assertion count", len(assertion_lines), expected)
    # No helper assertion may accompany the known baseline failure. Successful
    # test logs in these fixtures are only their structured observations.
    for line in output.splitlines():
        if re.search(r"_test\.go:\d+: ", line):
            if "-evidence: " not in line:
                # These exact startup messages were observed in the first
                # audit. Do not exempt arbitrary server/runner log lines.
                startup = (
                    r"xprocess_integration_test\.go:286: \[server\] agentbus: \d{4}/\d\d/\d\d \d\d:\d\d:\d\d listening on http://127\.0\.0\.1:\d+, data folder /tmp/",
                    r"copy_xprocess_integration_test\.go:59: \[runner:[^]]+\] agentbus: \d{4}/\d\d/\d\d \d\d:\d\d:\d\d Copy is on the slow path: each session gets a full copy of its folder, not an overlay; AppArmor \(Ubuntu 24\.04\)",
                    r"copy_xprocess_integration_test\.go:59: \[runner:[^]]+\] agentbus: \d{4}/\d\d/\d\d \d\d:\d\d:\d\d runner ready, taking jobs from http://127\.0\.0\.1:\d+$",
                )
                if any(re.search(pattern, line) for pattern in startup):
                    continue
                assert line in assertion_lines, (stem, "unexpected helper/test output", line)
    expected_exit = 0 if stem.startswith("candidate") else 1
    assert int((root / f"{stem}-exit.txt").read_text()) == expected_exit
    print(f"PASS RAW AUDIT {track} {stem}: exactly {expected} intended assertions; no unrelated diagnostic or skip", flush=True)
assert result is not None, "the paired classifier did not produce a successful result"
print("VERIFIED PAIRED RESULTS", json.dumps(result), flush=True)
