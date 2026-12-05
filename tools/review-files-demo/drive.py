"""Capture unchanged Cockpit against real control and separate runner.

API responses are not intercepted, replaced, or injected into the client.
The diagnostic HTML is a separate evidence page, not a Cockpit feature.
"""
import functools
import html
import http.server
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

work, out = map(lambda p: Path(p).resolve(), sys.argv[1:])


class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0),
    functools.partial(Quiet, directory=str(work / "cockpit" / "dist")))
threading.Thread(target=server.serve_forever, daemon=True).start()
url = f"http://127.0.0.1:{server.server_port}"
cli = ["npx", "--yes", "--package", "@playwright/cli@0.1.25", "playwright-cli"]
summary = []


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
            raise RuntimeError(f"scenario exited {proc.returncode} before {path.name}")
        if time.monotonic() >= deadline:
            raise TimeoutError(path.name)
        time.sleep(.1)
    return json.loads(path.read_text())


for build in ("main", "combined"):
    for scenario in ("empty", "unreadable"):
        evidence = out / build / scenario
        evidence.mkdir(parents=True)
        session = f"review-{build}-{scenario}"
        with tempfile.TemporaryDirectory(prefix="review-files-private-") as temp:
            private = Path(temp)
            connection = {}
            cfg = private / "browser.json"
            cfg.write_text(json.dumps({"browser": {"launchOptions": {"headless": True},
                "contextOptions": {"viewport": {"width": 1440, "height": 900}, "timezoneId": "Asia/Kolkata"}}}))

            def pw(*args, save=None, timeout=60):
                result = subprocess.run(cli + ["-s=" + session] + list(args),
                    cwd=private, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                    text=True, timeout=timeout)
                text = result.stdout
                if connection.get("token"):
                    text = text.replace(connection["token"], "[redacted]")
                if save:
                    (evidence / save).write_text(text)
                if result.returncode or "### Error" in text:
                    (evidence / ("browser-" + args[0] + "-error.txt")).write_text(text)
                    raise RuntimeError(f"browser {args[0]} failed; see saved diagnostic")
                return text

            env = dict(os.environ, REVIEW_DEMO_PRIVATE=temp, REVIEW_DEMO_OUT=str(evidence),
                REVIEW_DEMO_BINARY=str(work / "bin" / build), REVIEW_DEMO_BUILD=build,
                REVIEW_DEMO_CASE=scenario)
            with (evidence / "process.log").open("w") as log:
                proc = subprocess.Popen([str(work / "bin" / (build + ".test")),
                    "-test.v", "-test.run=^TestXProcReviewFilesClientDemo$", "-test.timeout=5m"],
                    cwd=work / build, env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
                try:
                    connection = wait_file(private / "connection.json", proc)
                    observed = json.loads((evidence / "api.json").read_text())
                    pw("open", url, "--browser=chrome", "--config=" + str(cfg))
                    pw("sessionstorage-set", "agentbus.address", connection["address"])
                    pw("sessionstorage-set", "agentbus.token", connection["token"])
                    pw("reload")
                    pw("run-code", """async page => {
                        const turn = page.locator('#convo .tb').first();
                        await turn.waitFor({timeout:30000});
                        await turn.click();
                        await page.locator('#d-tabs .tab').filter({hasText:/^Changes$/}).click();
                        await page.locator('.turn-changes .tab-sum').waitFor({timeout:30000});
                        const text = await page.locator('.turn-changes').innerText();
                        if (!text.includes('No files') || !text.includes('this turn changed no files'))
                          throw new Error('Stock Cockpit text differed; do not claim the expected result');
                        if (text.includes('the workspace could not be read at the end'))
                          throw new Error('Stock Cockpit now shows the warning; update the limitation');
                        return {changesText:text, turnText:await turn.innerText()};
                    }""", save="visible-text.txt")
                    # Save an unmodified screenshot first. The caption is evidence
                    # framing only; it never changes client data or product text.
                    pw("screenshot", "--filename=" + str(evidence / "stock-cockpit.png"))
                    label = ("BEFORE: core main f443e93" if build == "main" else
                        "AFTER: main + two core patches (combined experiment 770652b)")
                    detail = ("READABLE FULL COPY: no edits made" if scenario == "empty" else
                        "SIMULATED CHECKPOINT FAILURE: fake agent made an edit; seeded folder became unreadable")
                    pw("run-code", """async page => {
                        await page.evaluate(text => {
                            const b=document.createElement('div'); b.id='demo-caption';
                            b.textContent=text;
                            Object.assign(b.style,{position:'fixed',top:'0',left:'0',right:'0',zIndex:'99999',
                                background:'#14233b',color:'white',padding:'12px',font:'bold 15px system-ui'});
                            document.body.append(b); document.body.style.paddingTop='60px';
                    }, """ + json.dumps(label + " | UNMODIFIED Cockpit 540502be | COPY BACKEND SELECTED IN SETTINGS | " + detail) + """);
                    }""")
                    pw("snapshot", save="stock-cockpit.snapshot.txt")
                    pw("screenshot", "--filename=" + str(evidence / "labelled-cockpit.png"))
                    console = pw("console", "error", save="console-errors.txt")
                    if not re.search(r"Errors: 0\b", console):
                        raise RuntimeError("browser console contains errors")
                    (private / "done").write_text("done")
                    if proc.wait(timeout=30) != 0:
                        raise RuntimeError(f"{build}/{scenario} process assertions failed")
                    text = (evidence / "process.log").read_text()
                    if not re.search(r"^PASS$", text, re.M) or re.search(
                        r"DATA RACE|WARNING:.*RACE|panic:|fatal error:|test timed out|--- SKIP|--- FAIL", text):
                        raise RuntimeError("process output contains an unrelated failure or skip")
                    row = {"build": build, "case": scenario,
                        "detail_state": observed["detail"]["turn"]["state"],
                        "diff_state": observed["diff"]["state"], "record_state": observed["record"]["state"],
                        "count": observed["diff"]["files"]["count"],
                        "changes_error": observed["changes"].get("error"),
                        "diff_error": observed["diff"]["files"].get("error"),
                        "record_error": observed["record"].get("files_error"),
                        "stock_cockpit": "No files · this turn changed no files",
                        "original_folder_unchanged": observed["original_folder_unchanged"],
                        "edit_in_runner_copy": observed["edit_in_runner_copy"]}
                    summary.append(row)
                    print(json.dumps(row), flush=True)
                    print(f"=== {build}/{scenario}: original process output ===\n{text}", flush=True)
                    print(f"=== {build}/{scenario}: browser observation ===\n" +
                        (evidence / "visible-text.txt").read_text(), flush=True)
                except BaseException:
                    if connection:
                        for args, name in [(("snapshot",), "failure.snapshot.txt"),
                            (("console", "error"), "failure-console.txt")]:
                            try:
                                pw(*args, save=name)
                            except Exception:
                                pass
                    for diagnostic in evidence.glob("*.txt"):
                        print(f"=== {build}/{scenario}: {diagnostic.name} ===\n" +
                            diagnostic.read_text()[-20000:], flush=True)
                    print(f"=== {build}/{scenario}: process.log ===\n" +
                        (evidence / "process.log").read_text()[-20000:], flush=True)
                    raise
                finally:
                    stop(proc)
                    try:
                        pw("close")
                    except Exception:
                        pass

(out / "results.json").write_text(json.dumps(summary, indent=2) + "\n")
cards = []
for row in summary:
    rel = row["build"] + "/" + row["case"]
    cards.append(f"""<section><h2>{html.escape(rel)}</h2>
    <p>Actual unchanged Cockpit:</p><img src="{rel}/labelled-cockpit.png" alt="Actual stock Cockpit Changes tab">
    <h3>Diagnostic API observation — not a Cockpit feature</h3>
    <pre>{html.escape(json.dumps(row, indent=2))}</pre>
    <a href="{rel}/api.json">Full actual API responses</a> ·
    <a href="{rel}/visible-text.txt">Browser text</a> ·
    <a href="{rel}/process.log">Real-process assertions</a></section>""")
(out / "index.html").write_text("""<!doctype html><meta charset="utf-8">
<title>Reviewing an unreadable checkpoint</title>
<style>body{font:16px system-ui;max-width:1100px;margin:30px auto;padding:20px}img{width:100%;border:1px solid #ccc}
pre{white-space:pre-wrap;background:#f5f5f5;padding:16px}section{margin:40px 0}h1{font-size:28px}</style>
<h1>No edits versus changes AgentBus could not read</h1>
<p>Real control and separate runner; throwaway Copy workspace using the copy backend selected through
the settings API; fake agent. Main f443e93 and the same main with
the warning and state patches combined for this experiment. Cockpit 540502be is unchanged.</p>
<p>The patched API distinguishes zero measured edits from an unreadable checkpoint and reports the final failed state.
Stock Cockpit still says “this turn changed no files” in both cases: it does not yet consume those warnings.
The API display below is diagnostic evidence, not a new Cockpit feature.</p>
<p>The edit remains in the live runner copy at capture. This does not verify retention after cleanup, restart,
Discard, or Close, and does not claim Preview/Apply can recover an unrecorded edit. This permission-failure
simulation does not cover an overlay inside the runner's mount namespace.</p>""" + "\n".join(cards))
server.shutdown()
