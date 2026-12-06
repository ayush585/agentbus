"""Run one old-driver case without allowing its failure to skip later cases."""
import json
import os
import pathlib
import signal
import subprocess
import sys
import tempfile
import time

driver, evidence, history, case, source, target = sys.argv[1:]
folder = pathlib.Path(evidence) / history / case
folder.mkdir(parents=True, exist_ok=True)
scratch = tempfile.mkdtemp(prefix=f"upgrade-{history}-{case}-")
env = dict(os.environ, TMPDIR=scratch, CGO_ENABLED="1",
           AGENTBUS_PACKAGE_FROM=source, AGENTBUS_PACKAGE_TO=target,
           AGENTBUS_UPGRADE_CASE_ID=scratch)
command = ["go", "test", "-race", "-tags", "integration", "-timeout", "6m",
           "-count=1", "-json",
           "-run", f"^TestPackagedCopyUpgrade$/^{case}$", "./cmd/agentbus"]
timed_out = False
with (folder / "tests.jsonl").open("wb") as out, (folder / "tests.stderr").open("wb") as err:
    process = subprocess.Popen(command, cwd=driver, env=env, stdout=out, stderr=err,
                               start_new_session=True)
    try:
        status = process.wait(timeout=8 * 60)
    except subprocess.TimeoutExpired:
        timed_out = True
        os.killpg(process.pid, signal.SIGKILL)
        status = process.wait()

# A timed-out Go test may not run cleanup. Identify only this invocation's
# processes by an exact inherited scratch marker, never by a broad binary name.
def leftovers():
    found = []
    marker = f"AGENTBUS_UPGRADE_CASE_ID={scratch}".encode()
    for entry in pathlib.Path("/proc").iterdir():
        if not entry.name.isdecimal():
            continue
        try:
            if entry.stat().st_uid == os.getuid() and marker in (entry / "environ").read_bytes().split(b"\0"):
                found.append(int(entry.name))
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            pass
    return found

remaining = leftovers()
for pid in remaining:
    try:
        os.kill(pid, signal.SIGTERM)
    except ProcessLookupError:
        pass
if remaining:
    until = time.monotonic() + 5
    while leftovers() and time.monotonic() < until:
        time.sleep(0.1)
    for pid in leftovers():
        try:
            os.kill(pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
metadata = {"command": command, "history": history, "case": case,
            "from": source, "to": target, "go_exit": status,
            "outer_timeout": timed_out, "leftover_pids": remaining}
(folder / "execution.json").write_text(json.dumps(metadata, indent=2) + "\n")
print(f"CASE FINISHED {history}/{case}: Go exit {status}; evidence preserved", flush=True)
