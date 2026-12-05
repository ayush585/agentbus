# Apply after ask, before read: packaged diagnostic

The candidate archive is reused from exact PR257 package run 47516181536,
not rebuilt with the new test. The pairing packages main 2af2b56 with the
same release flags, pinned cockpit and checksum-verified tools bundle.
Both are installed by install.sh and report their running version and
selected bundle. Production binaries use CGO=0; the driver uses -race.
Main advanced from the PR's base 852dc634 only in CI/release documentation;
the complete source diff was checked before pinning the newer main.

Two orderings run three times on each installed build:

- Control: Apply t1, then accept the agent's update_files request.
- Gap: accept update_files, then Apply t1 before the next model call reads
  the folder.

In both, t1 changed the first line of a.txt. After that Apply, the person
edits a separate line of the same file. The runner imports it when the fake
agent's next model call is released. A captured copy snapshot and a successful
update note must prove that import. The person then reverts that imported
line. The second turn edits only d.txt. Its Preview and Apply must leave
a.txt alone.

The test records the actual ask, Apply, folder and copy observations. Expected
acceptance failures stay red. Missing phases, skipped tests or setup failures
are invalid evidence, not bug confirmation. No production hook, source fix,
real vendor, browser UI or second physical runner machine is involved.
