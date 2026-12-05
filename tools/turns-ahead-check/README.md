# Reproduce the finishing-job count

Linux, Go 1.27.1+, gcc, Git, Bash and Python 3 are required. No vendor account is needed.

Run `bash tools/turns-ahead-check/run.sh` for the paired, separate-process reproduction,
or `bash tools/turns-ahead-check/full-gate.sh` for unchanged `make gate`.

Both reconstruct base `f443e93c8f989b1d37082d973667706f7cccc8c2` plus the patch and require exact source tree
`b17e471fb7d4aa34351a1c4f99ff3e0c1e69409b` before testing. The paired baseline restores only the three
production API files, leaving identical fixtures on both sides (tree `fb1f4cd6fbefad36f446bce17c0dc015615e9084`).
Main should show 0/1/3 ahead and the candidate 1/2/4, three repetitions, with the
independent-workspace and eventual-completion controls passing on both sides.
The main assertions intentionally fail; the classifier checks these exact failures.
The full gate is run without skips, exclusions or Makefile changes.

This branch carries CI and the reproducible patch separately from the production source.
