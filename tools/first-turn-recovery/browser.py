"""Read real API/product pixels. Do not replace or intercept any response."""
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time

work, out = [Path(p).resolve() for p in sys.argv[1:3]]
variant, binary = sys.argv[3:]
cli = ["npx", "--yes", "--package", "@playwright/cli@0.1.25", "playwright-cli",
       "-s=first-turn-" + variant]
connection = {}
with tempfile.TemporaryDirectory(prefix="first-turn-private-") as temporary:
    private = Path(temporary)
    config = private / "browser.json"
    config.write_text(json.dumps({"browser": {
        "launchOptions": {"headless": True},
        "contextOptions": {"viewport": {"width": 1440, "height": 1000}},
    }}))

    def pw(*args, save=None):
        response = subprocess.run(cli + list(args), cwd=private,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=90)
        text = response.stdout.replace(connection.get("token", "\0"), "[redacted]")
        if save:
            (out / save).write_text(text)
        if response.returncode or "### Error" in text:
            (out / ("error-" + args[0] + ".txt")).write_text(text)
            raise RuntimeError("browser " + args[0] + " failed; see evidence")
        return text

    def wait_file(name):
        until = time.monotonic() + 180
        while not (private / name).exists():
            if process.poll() is not None:
                raise RuntimeError("fixture exited " + str(process.returncode))
            if time.monotonic() > until:
                raise TimeoutError(name)
            time.sleep(.1)
        return json.loads((private / name).read_text())

    def mark(name):
        (private / name).write_text("captured")

    def capture(stage):
        pw("snapshot", save=stage + ".snapshot.txt")
        pw("screenshot", "--filename=" + str(out / (stage + ".png")))

    def check_console():
        text = pw("console", "error", save="console-errors.txt")
        count = re.search(r"Errors: (\d+)", text)
        if not count or count[1] != "0":
            raise RuntimeError("browser console contains errors")

    env = dict(os.environ, AGENTBUS_UNRECORDED_BINARY=binary,
               RECOVERY_PRIVATE=str(private), RECOVERY_OUT=str(out), RECOVERY_VARIANT=variant)
    with (out / "process.log").open("w") as log:
        process = subprocess.Popen([str(work / "scenario.test"), "-test.v",
            "-test.run=^TestFirstTurnRecoveryDemo$", "-test.timeout=9m"],
            cwd=work / "driver", env=env, stdout=log, stderr=subprocess.STDOUT,
            start_new_session=True)
        try:
            connection = wait_file("connection.json")
            pw("open", connection["address"], "--browser=chrome", "--config=" + str(config))
            pw("sessionstorage-set", "agentbus.address", connection["address"])
            pw("sessionstorage-set", "agentbus.token", connection["token"])
            pw("reload")
            pw("snapshot", save="initial.snapshot.txt")
            pw("run-code", """async page => {
                await page.locator('#sessions button.new-session').click();
                const dialog = page.locator('.new-dialog');
                await dialog.waitFor();
                await dialog.locator('[name="agent"]').click();
                await page.getByRole('option', {name:'Recovery agent', exact:true}).click();
                await dialog.locator('input[name="folder"]').fill(""" + json.dumps(connection["folder"]) + """);
                await dialog.evaluate(form => form.requestSubmit());
                await page.locator('#input').waitFor();
                await page.locator('#input').fill(""" + json.dumps(connection["prompt"]) + """);
            }""")
            capture("00-original-draft")
            pw("run-code", """async page => {
                await Promise.all([
                    page.waitForResponse(response => response.request().method()==='POST' &&
                        new URL(response.url()).pathname==='/api/v0/turns' && response.status()===202),
                    page.getByRole('button',{name:'Send',exact:true}).click()
                ]);
            }""")
            mark("first-sent")
            connection.update(wait_file("failed.json"))
            pw("run-code", """async page => {
                const session = """ + json.dumps(connection["session"]) + """;
                const row = page.locator('#sessions .sess[data-session="' + session + '"]');
                await row.waitFor({timeout:30000});
                await row.click();
                await page.locator('#convo[data-session="' + session + '"]').waitFor({timeout:30000});
                await page.waitForFunction(() => document.querySelector('#convo')?.textContent?.includes('simulated sign-in expired'), null, {timeout:30000});
                return {text: await page.locator('#convo').innerText(),
                        composer: await page.locator('#input').inputValue(),
                        disabled: await page.locator('#input').isDisabled(),
                        recoveryActions: await page.getByRole('button', {name:'Use message in new session', exact:true}).count()};
            }""", save="failed-visible.txt")
            capture("01-failed")
            if variant == "published":
                check_console()
            mark("failed-captured")
            if variant == "candidate":
                # Observe real writes; opening Settings/recovery must make none.
                pw("run-code", """async page => {
                    await page.evaluate(() => { globalThis.recoveryPosts = []; });
                    page.on('request', async request => {
                        if (request.method() === 'POST' && /\\/api\\/v0\\/(turns|sessions|workspaces)$/.test(new URL(request.url()).pathname))
                            await page.evaluate(item => globalThis.recoveryPosts.push(item),
                                {path:new URL(request.url()).pathname, body:request.postDataJSON()});
                    });
                    await page.getByRole('button',{name:'Open Settings',exact:true}).click();
                    await page.waitForURL('**/settings');
                }""")
                capture("02-settings")
                mark("settings-captured")
                wait_file("signed-in.json")
                pw("run-code", """async page => {
                    await page.getByRole('link',{name:'Cockpit',exact:true}).click();
                    await page.getByRole('button',{name:'Use message in new session',exact:true}).click();
                    await page.waitForFunction(() => document.querySelector('#input')?.value === """ + json.dumps(connection["prompt"]) + """, null, {timeout:30000});
                    const posts = await page.evaluate(() => globalThis.recoveryPosts);
                    if (posts.length) throw new Error('recovery sent work before explicit Send');
                    return {prompt:await page.locator('#input').inputValue(), posts};
                }""", save="draft-visible.txt")
                capture("03-recovered-draft")
                pw("run-code", """async page => {
                    await page.getByRole('button',{name:'Send',exact:true}).click();
                    await page.waitForFunction(() => globalThis.recoveryPosts.filter(p=>p.path==='/api/v0/turns').length===1, null, {timeout:30000});
                    return await page.evaluate(() => globalThis.recoveryPosts);
                }""", save="send-observations.txt")
                mark("sent-captured")
                wait_file("finished.json")
                pw("run-code", """async page => {
                    await page.waitForFunction(() => document.querySelector('#convo')?.textContent?.includes('Noted: kiwi.') &&
                        !Array.from(document.querySelectorAll('#convo button')).some(b => b.textContent?.trim()==='Stop'),
                        null, {timeout:30000});
                    const posts=await page.evaluate(() => globalThis.recoveryPosts);
                    if (posts.filter(p=>p.path==='/api/v0/turns').length!==1 ||
                        posts.filter(p=>p.path==='/api/v0/sessions').length!==1 ||
                        posts.some(p=>p.path==='/api/v0/workspaces')) throw new Error('incorrect recovery write count');
                    return {posts,text:await page.locator('#convo').innerText()};
                }""", save="finished-visible.txt")
                capture("04-finished")
                check_console()
                mark("finished-captured")
                process.wait(timeout=30)
                if process.returncode:
                    raise RuntimeError("fixture failed " + str(process.returncode))
            else:
                process.wait(timeout=30)
                if process.returncode:
                    raise RuntimeError("published fixture failed")
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGTERM)
                try:
                    process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait()
            try:
                pw("close")
            except Exception:
                pass
