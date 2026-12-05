"""Linux controls for the disposable demo's process supervisor."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time

supervisor = Path(sys.argv[1]).resolve()
checks = []
with tempfile.TemporaryDirectory() as directory:
    out = Path(directory)
    cases = {
        "normal": ("pass", 0, False),
        "nonzero": ("raise SystemExit(7)", 1, False),
        "leftover_group": ("import subprocess,sys; subprocess.Popen([sys.executable,'-c','import time; time.sleep(60)'])", 1, True),
    }
    for name, (code, expected, cleanup) in cases.items():
        process = subprocess.run([sys.executable, "-I", str(supervisor), str(out), "main",
                                  sys.executable, "-c", code], timeout=25)
        receipt = json.loads((out / "main-process.json").read_text())
        assert process.returncode == expected and receipt["supervisor_exit"] == expected
        assert receipt["cleanup_signal_needed"] is cleanup
        checks.append({"case": name, "receipt": receipt})
    started = out / "started"
    child_code = "import pathlib,sys,time; pathlib.Path(sys.argv[1]).write_text('ready'); time.sleep(60)"
    process = subprocess.Popen([sys.executable, "-I", str(supervisor), str(out), "main",
                                sys.executable, "-c", child_code, str(started)])
    for _ in range(100):
        if started.exists():
            break
        time.sleep(0.05)
    assert started.exists()
    os.kill(process.pid, signal.SIGTERM)
    assert process.wait(timeout=25) == 1
    receipt = json.loads((out / "main-process.json").read_text())
    assert receipt["interrupted"] and receipt["cleanup_signal_needed"]
    checks.append({"case": "interrupted", "receipt": receipt})
print(json.dumps({"passed": len(checks), "checks": checks}, indent=2))
