"""Capture real Cockpit responses; never inject or replace API data."""
import html
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time

work, out = (Path(p).resolve() for p in sys.argv[1:3])
variant, binary = sys.argv[3:]
cli = ["npx", "--yes", "--package", "@playwright/cli@0.1.25", "playwright-cli"]
connection = {}


def wait_file(path, process, timeout=150):
    until = time.monotonic() + timeout
    while not path.exists():
        if process.poll() is not None:
            raise RuntimeError(f"process exited {process.returncode} before {path.name}")
        if time.monotonic() >= until:
            raise TimeoutError(path.name)
        time.sleep(.1)
    return json.loads(path.read_text())


def stop(process):
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGTERM)
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()


with tempfile.TemporaryDirectory(prefix="queued-copy-private-") as temporary:
    private = Path(temporary)
    config = private / "browser.json"
    config.write_text(json.dumps({"browser": {
        "launchOptions": {"headless": True},
        "contextOptions": {"viewport": {"width": 1440, "height": 1000},
                           "timezoneId": "Asia/Kolkata"},
    }}))

    def pw(*args, save=None):
        response = subprocess.run(cli + [f"-s=queued-copy-{variant}"] + list(args),
            cwd=private, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            text=True, timeout=90)
        text = response.stdout
        if connection.get("token"):
            text = text.replace(connection["token"], "[redacted]")
        if save:
            (out / save).write_text(text)
        if response.returncode or "### Error" in text:
            (out / f"browser-{args[0]}-error.txt").write_text(text)
            raise RuntimeError(f"browser {args[0]} failed; inspect saved diagnostic")
        return text

    def capture(stage):
        # Native product pixels first; captions are outside the product in
        # the evidence viewer, so the screenshot itself is unchanged.
        pw("snapshot", save=f"{stage}.snapshot.txt")
        pw("screenshot", "--filename=" + str(out / f"{stage}.png"))
        pw("run-code", """async page => ({
            text: await page.locator('#convo').innerText(),
            url: page.url()
        })""", save=f"{stage}-visible.txt")

    env = dict(os.environ, AGENTBUS_QUEUED_DEMO_NATURAL_CLOCK="1",
        AGENTBUS_QUEUED_DEMO_BIN=binary,
        AGENTBUS_QUEUED_DEMO_EXPECT=variant,
        AGENTBUS_QUEUED_DEMO_PRIVATE=str(private),
        AGENTBUS_QUEUED_DEMO_OUT=str(out))
    with (out / "process.log").open("w") as log:
        process = subprocess.Popen([str(work / "scenario.test"),
            "-test.v", "-test.run=^TestQueuedCopyMachineDiagnostic$", "-test.timeout=8m"],
            cwd=work / "core", env=env, stdout=log,
            stderr=subprocess.STDOUT, start_new_session=True)
        try:
            connection = wait_file(private / "connection.json", process)
            wait_file(private / "waiting.json", process)
            pw("open", connection["address"], "--browser=chrome", "--config=" + str(config))
            pw("sessionstorage-set", "agentbus.address", connection["address"])
            pw("sessionstorage-set", "agentbus.token", connection["token"])
            pw("reload")
            pw("snapshot", save="initial.snapshot.txt")
            # The fixture's target session may not be the most recent: B
            # completed its control turn while A was offline.
            pw("run-code", """async page => {
                const session = """ + json.dumps(connection["session"]) + """;
                const current = page.locator('#sessions .sess[data-session="' + session + '"]');
                await current.waitFor({timeout:30000});
                await current.click();
                await page.locator('#convo[data-session="' + session + '"]').waitFor({timeout:30000});
            }""")
            expected = ("queued · waiting for a runner" if variant == "published" else
                        "Waiting for Machine A — it holds the workspace copy. Bring it online.")
            pw("run-code", """async page => {
                const expected = """ + json.dumps(expected) + """;
                const selector = """ + json.dumps('#convo .tb.pending.queued[data-key="turn:' + connection["turn"] + '"] .tb-state') + """;
                await page.waitForFunction(({selector, expected}) =>
                    document.querySelector(selector)?.textContent?.trim() === expected,
                    {selector, expected}, {timeout:30000});
                const geometry = await page.locator(selector).evaluate(el => ({
                    visibleWidth: el.clientWidth, textWidth: el.scrollWidth
                }));
                if (geometry.textWidth > geometry.visibleWidth)
                    throw new Error('waiting instruction is clipped');
                return {text: await page.locator(selector).innerText(), geometry};
            }""", save="waiting-check.txt")
            capture("waiting")
            (private / "waiting-captured").write_text("captured")
            wait_file(private / "running.json", process)
            pw("run-code", """async page => {
                // Normal model turns have no data-turn attribute. The API
                // fixture checks the exact ID; this unique prompt checks the UI.
                const row = page.locator('#convo .tb.pick').filter({hasText:'continue A'});
                await row.waitFor({timeout:30000});
                await page.getByRole('button', {name:'Stop', exact:true}).waitFor({timeout:30000});
                await page.waitForFunction(() => {
                    const c = document.querySelector('#convo');
                    return c && !c.textContent?.includes('holds the workspace copy')
                        && !c.textContent?.includes('waiting for a runner')
                        && !c.querySelector('.tb.pending.queued');
                }, null, {timeout:30000});
                return {text: await page.locator('#convo').innerText()};
            }""", save="running-check.txt")
            capture("running")
            (private / "running-captured").write_text("captured")
            wait_file(private / "finished.json", process)
            pw("snapshot", save="finished-initial.snapshot.txt")
            pw("run-code", """async page => {
                await page.waitForFunction(() =>
                    document.querySelector('#convo')?.textContent?.includes('QUEUED COPY RESUMED ON A'),
                    null, {timeout:30000});
                const text = await page.locator('#convo').innerText();
                if (text.includes('holds the workspace copy') || text.includes('waiting for a runner'))
                    throw new Error('waiting message persisted after completion');
                return {text};
            }""", save="finished-check.txt")
            capture("finished")
            console = pw("console", "error", save="console-errors.txt")
            # Preview cannot read the copy while its machine is offline.
            # Retain and classify only that exact endpoint's expected 503;
            # every other console error remains a failing capture.
            expected_error = ("[ERROR] Failed to load resource: the server responded with a status of 503 "
                "(Service Unavailable) @ " + connection["address"].rstrip("/") +
                "/api/v0/workspaces/" + connection["workspace"] + "/changes?limit=1000:1")
            errors = [line for line in console.splitlines() if line.startswith("[ERROR]")]
            count = re.search(r"Errors: (\d+)\b", console)
            if not count or int(count[1]) != len(errors) or any(line != expected_error for line in errors):
                raise RuntimeError("browser console contains unexpected errors")
            (out / "console-classification.json").write_text(json.dumps({
                "expected_offline_preview_503": len(errors), "unexpected_errors": 0,
                "expected_endpoint": expected_error,
            }, indent=2) + "\n")
            (private / "done").write_text("captured")
            if process.wait(timeout=45) != 0:
                raise RuntimeError("real-process assertions failed")
            text = (out / "process.log").read_text()
            if not re.search(r"^PASS$", text, re.M) or re.search(
                r"DATA RACE|panic:|fatal error:|test timed out|--- SKIP|--- FAIL", text):
                raise RuntimeError("process output failed validation")
            assertions = json.loads((out / "assertions.json").read_text())
            if assertions.get("passed") is not True or assertions.get("same_turn") != connection["turn"]:
                raise RuntimeError("durable routing assertions are missing or disagree")
            (out / "capture-result.json").write_text(json.dumps({
                "variant": variant, "result": "pass", "session": connection["session"],
                "turn": connection["turn"], "api_interception": False,
                "stages": ["waiting", "running", "finished"],
            }, indent=2) + "\n")
        except BaseException:
            for args, name in [(("snapshot",), "failure.snapshot.txt"),
                               (("console", "error"), "failure-console.txt")]:
                try:
                    pw(*args, save=name)
                except Exception:
                    pass
            for file in sorted(out.glob("*check.txt")):
                print(f"=== {file.name} ===\n{file.read_text()}", flush=True)
            for file in sorted(out.glob("*error.txt")):
                print(f"=== {file.name} ===\n{file.read_text()}", flush=True)
            raise
        finally:
            stop(process)
            print("=== ORIGINAL PROCESS OUTPUT ===\n" + (out / "process.log").read_text(), flush=True)
            try:
                pw("close")
            except Exception:
                pass

label = "BEFORE: published v0.6.11" if variant == "published" else "AFTER: core and Cockpit diagnostic patches"
cards = []
for stage in ("waiting", "running", "finished"):
    api = json.loads((out / f"{stage}-api.json").read_text())
    print(f"=== {stage.upper()} API ===\n{json.dumps(api, indent=2)}", flush=True)
    print(f"=== {stage.upper()} UI ===\n{(out / f'{stage}-visible.txt').read_text()}", flush=True)
    cards.append(f'<section><h2>{html.escape(stage)}</h2><img src="{stage}.png">'
                 f'<details><summary>Actual API snapshot</summary><pre>{html.escape(json.dumps(api, indent=2))}</pre></details></section>')
(out / "index.html").write_text(f"""<!doctype html><meta charset="utf-8">
<title>Queued Copy machine diagnostic</title>
<style>body{{font:16px system-ui;max-width:1100px;margin:32px auto;padding:20px}}img{{width:100%;border:1px solid #aaa}}pre{{white-space:pre-wrap}}section{{margin:40px 0}}</style>
<h1>{label}</h1><p>Real control and two separate runner processes. A holds the Copy; A is deliberately stopped
while B remains online and completes its own control turn. Fake agent and loopback vendor, no real model calls.
The same queued turn starts on A when A returns. Unmodified screenshots of each running client, no API interception.</p>
<p>Build identities: <a href="provenance.txt">provenance</a>. Assertions: <a href="process.log">original output</a>.</p>
{''.join(cards)}""")
