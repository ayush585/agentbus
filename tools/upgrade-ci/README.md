# Fork-only package upgrade baseline

CI carrier only; do not merge this branch into upstream or PR #154.

The workflow reconstructs the two-file launch-check proposal on pinned current
main, verifies the official **unpublished** v0.6.11 release-job artifact, and
packages a current-main binary using the release build flags, pinned cockpit,
and the identical checksum-verified official tools bundle.

It installs both archives through install.sh. Real control and runner processes
run the fake agent. The check leaves Copy work unapplied, stops both processes,
makes hand edits, replaces the package, restarts, then verifies Preview and Apply.

The current-main package is deliberately named `0.6.12-baseline-d9fe2e4`.
It is not an official next release. Issues #211 and #248 are still pending:
this simple persisted-work case does not run `update_files` or force blob
collection and cannot certify those fixes. Rerun against their packaged final
code and the corresponding lifecycle diagnostics before claiming either fixed.

The workflow has read permissions, runs only on this fork and branch, publishes
no release, and preserves checksums, binary/service versions and observations.
It does not upload the fixture's token, auth file or databases.
