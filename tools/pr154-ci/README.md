# Fork-only validation for the proposed durable refusal fix

The PR remains 157f14a. The persistence/ordering choice was sent to Oluwaseyi:
https://github.com/StaysUp/agentbus/pull/154#issuecomment-7431044544

This CI-only carrier reconstructs current main d9fe2e4 plus candidate.patch,
requires exact staged tree 92764208fcd96f454bb037115896693e273550fa, and checks
patch SHA-256 a0eb1ee15f8d70bfc3089eef550b42b1f34f6c7af5cfc5dca70ea46274a3c851.
It runs focused refusal/Done race tests three times, then the full unchanged
make gate. The built binary runs only after the gate passes. Logs and the
exact tree identity are retained even on failure. A failed full gate triggers
a baseline gate on the same runner; it does not turn the candidate green.

The earlier semantics investigation is preserved in carrier 1e7406c and
run 47471875510. The prior b777e33 full gate passed in run 47464189685.
The old diagnostic .go.txt file remains historical and is NOT applied by this
workflow; the current tests are inside the verified candidate patch.

Push only to ayush585/agentbus, branch codex/154-linux-gate. Do not merge
this carrier into the PR or upstream. The production revision stays local
pending design review; this branch only supplies the Linux runtime.
