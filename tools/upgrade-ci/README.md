# Fork-only PR257 package checks

CI carrier only; do not merge this branch into upstream or PR #154.

The workflow reconstructs the reviewed launch-check and integration-test proposal on
PR257 commit `bd5b0b427a16c96eb86d60a823ac0054a075d1ca`, verifies the official
**unpublished** v0.6.11 release-job artifact, and packages that candidate using
the release build flags, pinned cockpit,
and the identical checksum-verified official tools bundle.

It installs both archives through install.sh. Real control and runner processes
run the fake agent. The check leaves Copy work unapplied, stops both processes,
makes hand edits, replaces the package, restarts, then verifies Preview and Apply.

The package is named `0.6.12-pr257-bd5b0b4`.
It is not an official release. PR257 proposes fixes for #211 and #248;
the checks establish their observed outcome, not the PR's description.
After the simple upgrade, `TestPackagedCopyUpgrade` exercises no-update,
update-before-Apply, Apply-before-update and aged in-turn-update blob cases.
It replaces both separate processes and empties only its own stopped runner's
cache before the aged case. A canary confirms startup collection actually ran.
Each of the four cases runs with both histories: old data upgraded to the
candidate, and data created fresh on the candidate. Any acceptance failure
remains red. The checker patch adds no production fix.

The workflow has read permissions, runs only on this fork and branch, publishes
no release, and preserves checksums, binary/service versions and observations.
It does not upload the fixture's token, auth file or databases.
