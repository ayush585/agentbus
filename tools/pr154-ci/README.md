# Fork-only validation for PR #154

This branch carries CI infrastructure, not the PR update. Push only to
`ayush585/agentbus`, branch `codex/154-linux-gate`, after authorization.
It must not be merged into upstream or used as the PR's head.

The workflow reconstructs the candidate from:

- base `d9fe2e49fe3e1f1a5a0149b9af7dfc0966037e2a`;
- `candidate.patch`, SHA-256
  `b841b2d1bb4530c3c21d9cf0216a7cd22b13e047a9296cf4ac259a2107ba7cb5`;
- required result tree `b777e33d5b4690f9e100b8d249d36dfc03b2b0e0`.

It checks those identities before running the repository's unchanged
`make gate` in a separate worktree. The candidate contains none of this
carrier's workflow, documentation or patch files, and no Windows overlay.
It executes the resulting binary's `version` command only after a passing gate.
The directory's attributes preserve the patch bytes and keep its diff context
from being mistaken for new source indentation by the carrier's whitespace check.

A failing candidate triggers the base gate on the same runner. Both exit codes
and complete logs are saved. The workflow remains red if the candidate failed,
even if the base fails too. A matching base failure is evidence for investigation,
not permission to call the candidate gate green. A cancellation or timeout is
incomplete validation.

No new PR, upstream comment or PR-head push is part of this workflow.
