"""Drive the actual Cockpit against two real control/runner processes.

No intercepted/replaced API responses. All three phases are observed in the
browser and independently saved from the public API by the Go companion.
"""
import functools
import http.server
import json
import os
import re
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import threading
import time

work, out = map(lambda p: Path(p).resolve(), sys.argv[1:])


class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0),
    functools.partial(Quiet, directory=str(work / "cockpit" / "dist")))
threading.Thread(target=server.serve_forever, daemon=True).start()
url = f"http://127.0.0.1:{server.server_port}"
cli = ["npx", "--yes", "--package", "@playwright/cli@0.1.25", "playwright-cli"]


def stop(proc):
    if proc.poll() is None:
        os.killpg(proc.pid, signal.SIGTERM)
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()


def wait_file(path, proc, timeout=90):
    deadline = time.monotonic() + timeout
    while not path.exists():
        if proc.poll() is not None:
            raise RuntimeError(f"real-process scenario exited {proc.returncode} before {path.name}")
        if time.monotonic() >= deadline:
            raise TimeoutError(path.name)
        time.sleep(.1)
    return json.loads(path.read_text())


for build in ("main", "patched"):
    evidence = out / build
    session = "retry-" + build
    # CLI caches/traces and ephemeral login live outside uploaded evidence.
    with tempfile.TemporaryDirectory(prefix="retry-client-private-") as temp:
        private = Path(temp)
        cfg = private / "browser.json"
        cfg.write_text(json.dumps({"browser": {"launchOptions": {"headless": os.getenv("RETRY_DEMO_HEADED") != "1"},
            "contextOptions": {"viewport": {"width": 1440, "height": 900}, "timezoneId": "Asia/Kolkata"}}}))

        def pw(*args, save=None, timeout=60):
            result = subprocess.run(cli + ["-s=" + session] + list(args),
                cwd=private, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                text=True, timeout=timeout)
            if save:
                (evidence / save).write_text(result.stdout)
            if result.returncode or "### Error" in result.stdout:
                safe = result.stdout.replace(connection["token"], "[redacted]")
                (evidence / ("browser-" + args[0] + "-error.txt")).write_text(safe)
                # Do not echo command arguments: a sign-in command contains the
                # throwaway control credential.
                raise RuntimeError(f"browser command {args[0]} failed (see saved evidence if available)")
            return result.stdout

        env = dict(os.environ, RETRY_CLIENT_PRIVATE=temp, RETRY_CLIENT_OUT=str(evidence),
            AGENTBUS_RETRY_DEMO_BINARY=str(work / "bin" / build))
        with (evidence / "tests.json").open("w") as log:
            proc = subprocess.Popen(["go", "test", "-race", "-tags", "integration", "-count=1",
                "-timeout=6m", "-json", "-run", "^TestXProcRetryClientDemo$", "./cmd/agentbus"],
                cwd=work / build, env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
            try:
                connection = wait_file(private / "connection.json", proc, timeout=180)
                pw("open", url, "--browser=chrome", "--config=" + str(cfg))
                pw("sessionstorage-set", "agentbus.address", connection["address"])
                pw("sessionstorage-set", "agentbus.token", connection["token"])
                pw("reload")
                pw("snapshot", save="initial.snapshot.txt")
                pw("run-code", "async page => { await page.locator('.tb').first().waitFor({timeout:30000}); }",
                    save="connected.txt")
                label = ("BEFORE · core main 2af2b56" if build == "main" else
                    "AFTER · same main + retry API patch")
                caption = label + " | Cockpit prototype | SIMULATED vendor outage · fake harness/wall"
                pw("run-code", """async page => {
                    await page.evaluate(text => {
                        const b=document.createElement('div'); b.id='demo-caption';
                        b.textContent=text;
                        Object.assign(b.style,{position:'fixed',top:'0',left:'0',right:'0',zIndex:'99999',
                            background:'#14233b',color:'white',padding:'12px',font:'bold 16px system-ui'});
                        document.body.append(b); document.body.style.paddingTop='48px';
                    }, """ + json.dumps(caption) + """);
                }""")
                recording = False
                try:
                    pw("video-start", str(evidence / "demo.webm"), "--size=1440x900")
                    recording = True
                except RuntimeError:
                    # Screenshots and actual API evidence remain required.
                    (evidence / "VIDEO-UNAVAILABLE.txt").write_text("See browser-video-start-error.txt. Paired screenshots are the capture fallback.\n")
                (private / "ready").write_text("ready")
                waiting = wait_file(evidence / "waiting.json", proc)
                for phase in ("waiting", "running", "finished"):
                    observation = wait_file(evidence / (phase + ".json"), proc)
                    if build == "patched":
                        state = "queued" if phase == "waiting" else phase
                        selector = f'[data-retry-state="{state}"]'
                    elif phase == "waiting":
                        selector = ".tb.pending.queued"
                    else:
                        selector = f'[data-turn-id="{observation["turn"]["id"]}"][data-turn-state="{phase}"]'
                    pw("run-code", "async page => { await page.locator('#demo-caption').evaluate((el,text) => {el.textContent=text;}, "
                       + json.dumps(caption + " | API: " + observation["turn"]["state"]) + "); }")
                    # Observe what the actual client rendered. No refresh at
                    # transitions: this also checks its normal event updates.
                    code = """async page => {
                        const row=page.locator(SELECTOR).last();
                        await row.waitFor({timeout:20000});
                        await row.scrollIntoViewIfNeeded();
                        return await row.innerText();
                    }""".replace("SELECTOR", json.dumps(selector))
                    pw("run-code", code, save=phase + "-visible.txt")
                    if build == "patched":
                        expected = [observation["turn"]["retry"]["not_before"]]
                        if phase != "waiting":
                            expected.insert(0, observation["turn"]["started" if phase == "running" else "ended"])
                        pw("run-code", """async page => {
                            const row=page.locator(SELECTOR).last();
                            const got=await row.locator('time').evaluateAll(nodes => nodes.map(n=>n.getAttribute('datetime')));
                            if(JSON.stringify(got)!==JSON.stringify(EXPECTED)) throw new Error('Rendered times differ from actual API response');
                            const clipped=await row.evaluate(el => {
                                const parent=el.parentElement;
                                return getComputedStyle(parent).textOverflow==='ellipsis' ||
                                    parent.scrollWidth>parent.clientWidth+1;
                            });
                            if(clipped) throw new Error('Retry information is clipped');
                            return got;
                        }""".replace("SELECTOR", json.dumps(selector)).replace("EXPECTED", json.dumps(expected)),
                            save=phase + "-rendered-times.txt")
                    pw("snapshot", save=phase + ".snapshot.txt")
                    pw("screenshot", "--filename=" + str(evidence / (phase + ".png")))
                    time.sleep(3)
                    if phase == "running":
                        (private / "finish").write_text("finish")
                console = pw("console", "error", save="console-errors.txt")
                if not re.search(r"Errors: 0\b", console):
                    raise RuntimeError("browser console contains errors; inspect console-errors.txt")
                if recording:
                    pw("video-stop", save="video.txt")
                (private / "done").write_text("done")
                if proc.wait(timeout=30) != 0:
                    raise RuntimeError(f"{build} real-process assertions failed")
                assert waiting["turn"]["id"] == observation["turn"]["id"]
            except BaseException:
                try:
                    pw("snapshot", save="failure.snapshot.txt")
                    pw("screenshot", "--filename=" + str(evidence / "failure.png"))
                    pw("console", "error", save="failure-console.txt")
                    pw("video-stop")
                except Exception:
                    pass
                raise
            finally:
                stop(proc)
                try:
                    pw("close")
                except Exception:
                    pass

server.shutdown()
summary = {}
for build in ("main", "patched"):
    phases = {p: json.loads((out / build / (p + ".json")).read_text())
              for p in ("waiting", "running", "finished")}
    turns = [v["turn"] for v in phases.values()]
    assert [t["state"] for t in turns] == ["queued", "running", "finished"]
    assert len({t["id"] for t in turns}) == 1
    if build == "main":
        assert all("retry" not in t for t in turns)
    else:
        assert all(t["retry"] == turns[0]["retry"] for t in turns)
        assert turns[0]["retry"]["try"] == 1
        assert turns[0]["retry"]["first_turn"] == phases["waiting"]["failed_turn"]
        from datetime import datetime
        # Go writes RFC3339Nano; keep all nine digits on Python 3.10 too.
        def stamp(v):
            match = re.fullmatch(r"(.*T\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", v)
            assert match, v
            seconds, fraction, zone = match.groups()
            whole = datetime.fromisoformat(seconds + ("+00:00" if zone == "Z" else zone))
            return int(whole.timestamp()) * 1_000_000_000 + int((fraction or "").ljust(9, "0"))
        due = stamp(turns[0]["retry"]["not_before"])
        assert stamp(phases["waiting"]["captured_at"]) < due <= stamp(turns[1]["started"])
        assert stamp(turns[1]["started"]) <= stamp(turns[2]["ended"])
    summary[build] = phases
(out / "observations.json").write_text(json.dumps(summary, indent=2) + "\n")
parts = ['<!doctype html><meta charset="utf-8"><title>Retry visibility — actual runs</title>',
    '<style>body{font:16px system-ui;background:#121820;color:#edf1f7;margin:24px}section{display:grid;grid-template-columns:1fr 1fr;gap:20px}img,video{width:100%}pre{white-space:pre-wrap;font-size:13px}a{color:#8cc8ff}</style>',
    '<h1>Retry visibility: same outage, same client, one API change</h1>',
    '<p>Real Cockpit prototype, control and separate runner. Fake vendor, harness and wall. '
    'No real model calls. “Not before” is earliest eligibility, never an ETA.</p>']
for phase in ("waiting", "running", "finished"):
    parts += [f'<h2>{phase.title()}</h2><section>']
    for build in ("main", "patched"):
        parts += [f'<div><h3>{"Before: main 2af2b56" if build=="main" else "After: main + retry API"}</h3>',
            f'<img src="{build}/{phase}.png"><a href="{build}/{phase}.json">Actual API response</a></div>']
    parts += ['</section>']
parts += ['<h2>Uncut browser recordings</h2><section>']
for build in ("main", "patched"):
    parts += [f'<div><h3>{build}</h3>']
    parts += [f'<video controls src="{build}/demo.webm"></video>' if (out/build/"demo.webm").exists()
              else f'<p>Recording unavailable; use the actual screenshots above. See {build}/VIDEO-UNAVAILABLE.txt.</p>']
    parts += ['</div>']
parts += ['</section>']
(out / "index.html").write_text("\n".join(parts))
print("Verified: same retry queued → running → finished on both builds; actual screenshots and videos saved.")
