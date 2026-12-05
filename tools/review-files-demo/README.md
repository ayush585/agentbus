# Distinguish an unchanged copy from an unreadable checkpoint

This CI-only demo runs unchanged Cockpit `540502be81c88d9c0fd21723a214b8a1dc26b559` against two real core builds:

- Main `f443e93c8f989b1d37082d973667706f7cccc8c2`.
- The same main with the warning patch (`c10b609`) and state patch (`2fa2ac58`) combined only for this experiment. Exact tree: `770652b546924adb2e74fbf636fccf3436197941`.

Each build runs a readable no-edit turn, then a turn whose fake agent writes an edit before a seeded folder becomes unreadable. Control and runner are separate real processes. Both builds select `isolation=copy` through the settings API and verify it reads back, preserving other policy values. A host chmod does not simulate the same failure for an overlay inside the runner's mount namespace. User namespaces remain enabled. Both agent exits are successful. The original folder must remain unchanged, and the unrecorded edit must still be in the live runner copy at capture.

The browser connects directly to the real API. It captures stock Cockpit's Changes tab without replacing API responses or changing client source. The client currently ignores recorded file warnings and still says “No files · this turn changed no files.” Separate labelled diagnostic output shows the API distinction and the final turn state. This is not a claim of a new Cockpit feature.

No restart, cleanup, Discard, Close, Preview or Apply guarantee is being tested here. That work is separate from this API proposal and from #262.

Run on Linux with Go from go.mod, gcc, Node 22, npm, Python 3 and Chrome available:

```sh
bash tools/review-files-demo/run.sh
```

The Actions workflow performs installations and builds remotely. Its artifact contains `index.html`, actual API responses, browser text, paired screenshots, test output, binary hashes and tree IDs. Leave that artifact on GitHub when local space is limited.

The production source patches remain separate. `combined.patch` resolves only their overlapping `turnRecord` block: the final state uses the existing API view; the recorded warning is copied for an ended job with changes metadata; file contents still require an isolated changeset. The source commits/worktrees are not modified by this carrier.
