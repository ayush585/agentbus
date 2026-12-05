# Fork-only package upgrade baseline

CI carrier only; do not merge this branch into upstream or PR #154.

The workflow reconstructs the launch-check and integration-test proposal on pinned current
main, verifies the official **unpublished** v0.6.11 release-job artifact, and
packages a current-main binary using the release build flags, pinned cockpit,
and the identical checksum-verified official tools bundle.

It installs both archives through install.sh. Real control and runner processes
run the fake agent. The check leaves Copy work unapplied, stops both processes,
makes hand edits, replaces the package, restarts, then verifies Preview and Apply.

The current-main package is deliberately named `0.6.12-baseline-d9fe2e4`.
It is not an official next release. Issues #211 and #248 are still pending.
After the simple upgrade, `TestPackagedCopyUpgrade` exercises no-update,
update-before-Apply, Apply-before-update and aged in-turn-update blob cases.
It replaces both separate processes and empties only its own stopped runner's
cache before the aged case. A canary confirms startup collection actually ran.
The unfixed baseline should expose the bugs; its failing test status is preserved.
Rerun against the packaged final fixes, both from old data and from new data,
before claiming either fixed. No production fix is included in the patch.

The workflow has read permissions, runs only on this fork and branch, publishes
no release, and preserves checksums, binary/service versions and observations.
It does not upload the fixture's token, auth file or databases.
