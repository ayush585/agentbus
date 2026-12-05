"""Run intentional test-only hangs outside either verified source tree."""
import json
import os
import pathlib
import re
import subprocess
import sys
import time

TEST = "TestBlockedRefusalPublisherDoesNotBlockSchedulingAndStopsBetweenItems"
relative = pathlib.Path("queue/refusal_publisher_integration_test.go")
logs = pathlib.Path(sys.argv[3])
env = dict(os.environ)
env.pop("AGENTBUS_TEST_REFUSAL_PUBLISHER_CHILD", None)
results = []
for label, root_arg in zip(("baseline", "candidate"), sys.argv[1:3]):
    root = pathlib.Path(root_arg)
    original = (root / relative).read_text()
    for fault, old, replacement, assertion in (
        (
            "worker",
            "NewRefusalPublisher(x.q, DefaultTeam).Run(stop, nil)",
            "select {}",
            "the publisher did not reach the saved notice",
        ),
        (
            "scheduler",
            "defer close(schedulingDone)\n\t\tfor range 2 {",
            "defer close(schedulingDone)\n\t\tselect {}\n\t\tfor range 2 {",
            "a blocked reporter held up ordinary scheduling",
        ),
    ):
        assert original.count(old) == 1, (label, fault, "fault target changed")
        stem = f"{label}-{fault}"
        source = logs / f"{stem}.go"
        source.write_text(original.replace(old, replacement))
        overlay = logs / f"{stem}-overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(root / relative): str(source)}}))
        timeout = "8s" if label == "baseline" else "50s"
        command = [
            "go", "test", "-race", "-tags", "integration", "-count=1",
            f"-overlay={overlay}", f"-timeout={timeout}", "-v",
            "-run", f"^{TEST}$", "./queue",
        ]
        started = time.monotonic()
        result = subprocess.run(
            command, cwd=root, env=env, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, timeout=240, text=True,
        )
        elapsed = time.monotonic() - started
        (logs / f"{stem}.log").write_text(result.stdout)
        (logs / f"{stem}.exit").write_text(f"{result.returncode}\n")
        assert result.returncode == 1, (stem, result.returncode)
        assert assertion in result.stdout, (stem, "intended assertion absent")
        assert "WARNING: DATA RACE" not in result.stdout, (stem, "unexpected race")
        alarm = "8s" if label == "baseline" else "20s"
        assert f"panic: test timed out after {alarm}" in result.stdout, (stem, "wrong timeout")
        if label == "candidate":
            assert "the publisher test child failed:" in result.stdout, stem
            assert "the publisher test child did not stop:" not in result.stdout, stem
            assert "panic: test timed out after 50s" not in result.stdout, stem
            durations = [
                float(value) for value in re.findall(
                    rf"^--- FAIL: {TEST} \(([0-9.]+)s\)$",
                    result.stdout, re.MULTILINE,
                )
            ]
            assert len(durations) == 1 and 19 <= durations[0] < 26, (stem, durations)
        results.append({
            "source": label, "fault": fault, "exit": result.returncode,
            "command_seconds_including_compilation": elapsed,
            "assertion": assertion, "expected_alarm": alarm,
            "interpretation": (
                "original cleanup hangs until package alarm" if label == "baseline"
                else "child alarm ends hung owner; parent reports contained failure"
            ),
        })
        print(json.dumps(results[-1]), flush=True)
(logs / "fault-results.json").write_text(json.dumps(results, indent=2) + "\n")
