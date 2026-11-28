"""Where a go test -json run spent its time (fork-only diagnostic).

usage: timing.py <go test -json file> <package to break down>

Prints each package's elapsed time, then for the named package: its phases
(sequential tests, then the parallel ones Go resumes once those are done),
the slowest top-level tests, the tests by time bucket and by name prefix,
failures, and any test still running when the output ended.
"""
import json
import re
import sys
from datetime import datetime


def ts(s):
    # Go writes RFC 3339 with up to nine fraction digits, trailing zeros
    # dropped; Python's fromisoformat wants six (before 3.11).
    s = re.sub(r"\.(\d+)", lambda m: "." + (m.group(1) + "000000")[:6], s).replace("Z", "+00:00")
    if "." not in s.split("T")[1]:
        s = s.replace("+00:00", ".000000+00:00")
    return datetime.fromisoformat(s).timestamp()


path, pkg = sys.argv[1], sys.argv[2]
events = []
with open(path, encoding="utf-8", errors="replace") as f:
    for line in f:
        line = line.strip()
        if line.startswith("{"):
            try:
                events.append(json.loads(line))
            except ValueError:
                pass

print("#### Packages, slowest first\n```")
pkgs = [(e.get("Elapsed", 0), e["Action"], e["Package"]) for e in events
        if "Test" not in e and e.get("Action") in ("pass", "fail")]
for el, act, p in sorted(pkgs, reverse=True)[:15]:
    print(f"{el:9.1f}s {act:4} {p}")
print("```")

ev = [e for e in events if e.get("Package") == pkg and "Time" in e]
if not ev:
    print(f"no events for {pkg}")
    sys.exit(0)
t0 = ts(ev[0]["Time"])
end = max(ts(e["Time"]) for e in ev)
tests = {}
for e in ev:
    name = e.get("Test")
    if not name or "/" in name:
        continue
    t = tests.setdefault(name, {"name": name})
    a, at = e["Action"], ts(e["Time"]) - t0
    if a == "run":
        t["run"] = at
    elif a == "pause":
        t["pause"] = at
    elif a == "cont":
        t["cont"] = at
    elif a in ("pass", "fail", "skip"):
        t["end"], t["result"], t["elapsed"] = at, a, e.get("Elapsed", 0.0)
    elif a == "output" and "panic: test timed out" in e.get("Output", ""):
        t["timeout"] = True
pend = [e for e in ev if "Test" not in e and e["Action"] in ("pass", "fail")]
done = pend[-1] if pend else None

print(f"#### {pkg}\n```")
print(f"package: {done['Action'] if done else 'no end'}, elapsed {done.get('Elapsed', 0) if done else end - t0:.1f}s, output span {end - t0:.1f}s")
par = [t for t in tests.values() if "pause" in t]
seq = [t for t in tests.values() if "pause" not in t]
conts = [t["cont"] for t in par if "cont" in t]
print(f"top-level tests: {len(tests)} ({len(seq)} sequential, {len(par)} parallel)")
if conts:
    print(f"sequential phase: 0 -> {min(conts):.1f}s; parallel phase: {min(conts):.1f}s -> {end - t0:.1f}s ({end - t0 - min(conts):.1f}s)")
res = {}
for t in tests.values():
    res[t.get("result", "running")] = res.get(t.get("result", "running"), 0) + 1
print("results:", ", ".join(f"{k} {v}" for k, v in sorted(res.items())))
print("sum of sequential tests' elapsed: %.1fs" % sum(t.get("elapsed", 0) for t in seq))
print("```\n#### Slowest top-level tests\n```")
print(f"{'elapsed':>9} {'start':>8}  kind result name")
for t in sorted(tests.values(), key=lambda t: -t.get("elapsed", 0))[:30]:
    start = t.get("cont", t.get("run", 0))
    print(f"{t.get('elapsed', 0):8.1f}s {start:7.1f}s  {'par' if 'pause' in t else 'seq'}  {t.get('result', 'running'):6} {t['name']}")
print("```\n#### Sequential tests by elapsed bucket\n```")
for lo, hi in ((60, 1e9), (30, 60), (10, 30), (5, 10), (1, 5), (0, 1)):
    b = [t.get("elapsed", 0) for t in seq if lo <= t.get("elapsed", 0) < hi]
    print(f"[{lo:>2}s, {'inf' if hi > 1e8 else str(hi) + 's'}): {len(b):3} tests, {sum(b):7.1f}s")
print("```\n#### Sequential tests by name prefix (first two words), top 15\n```")
groups = {}
for t in seq:
    words = re.findall(r"[A-Z][a-z0-9]*", t["name"][4:])
    key = "Test" + "".join(words[:2])
    g = groups.setdefault(key, [0, 0.0])
    g[0] += 1
    g[1] += t.get("elapsed", 0)
for k, (n, s) in sorted(groups.items(), key=lambda kv: -kv[1][1])[:15]:
    print(f"{s:7.1f}s {n:3} tests  {k}")
print("```")
fails = [t["name"] for t in tests.values() if t.get("result") == "fail"]
running = [t for t in tests.values() if "result" not in t and "run" in t]
if fails:
    print("failed:", ", ".join(sorted(fails)))
if running:
    print("still running at the end:", ", ".join(
        f"{t['name']} (since {t.get('cont', t['run']):.1f}s)" for t in running))
