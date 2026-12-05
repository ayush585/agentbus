#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
MODE=${1:?paired or gate required}
case "$MODE" in paired|gate) ;; *) exit 2 ;; esac
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
PACKET="$ROOT/tools/close-retry-refresh"
EXPECTED_TREE=$(cat "$PACKET/tree.txt")
EVIDENCE="$ROOT/$MODE-evidence"
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
{
  date -u +%FT%TZ
  uname -a
  go version
  go env GOOS GOARCH GOVERSION CGO_ENABLED GOFLAGS GOTOOLCHAIN
  git --version
} > "$EVIDENCE/environment.txt" 2>&1
git rev-parse HEAD > "$EVIDENCE/carrier.txt"
printf '%s\n' "$BASE" > "$EVIDENCE/base.txt"
(cd "$PACKET"; sha256sum -c SHA256SUMS)
source=$(mktemp -d)
git clone -q --no-hardlinks "$ROOT" "$source"
git -C "$source" checkout -q --detach "$BASE"
git -C "$source" apply --index "$PACKET/candidate.patch"
git -C "$source" write-tree > "$EVIDENCE/tree-before.txt"
test "$(cat "$EVIDENCE/tree-before.txt")" = "$EXPECTED_TREE"
git -C "$source" diff --exit-code
git -C "$source" diff --cached --check
git -C "$source" diff --cached --stat > "$EVIDENCE/source-stat.txt"
git -C "$source" diff --exit-code "$BASE" -- Makefile > "$EVIDENCE/makefile.diff"
date -u +%FT%TZ > "$EVIDENCE/started.txt"
status=0
if [ "$MODE" = paired ]; then
  baseline=$(mktemp -d)
  git clone -q --no-hardlinks "$ROOT" "$baseline"
  git -C "$baseline" checkout -q --detach "$BASE"
  # Build the unchanged base before adding the identical test driver.
  (cd "$baseline"; CGO_ENABLED=0 go build -o "$EVIDENCE/main.bin" ./cmd/agentbus)
  "$EVIDENCE/main.bin" version | tee "$EVIDENCE/main-version.txt"
  cp "$source/cmd/agentbus/close_retry_xprocess_integration_test.go" "$baseline/cmd/agentbus/"
  git -C "$baseline" add cmd/agentbus/close_retry_xprocess_integration_test.go
  git -C "$baseline" write-tree > "$EVIDENCE/main-driver-tree.txt"
  (cd "$source"; CGO_ENABLED=0 go build -o "$EVIDENCE/candidate.bin" ./cmd/agentbus)
  "$EVIDENCE/candidate.bin" version | tee "$EVIDENCE/candidate-version.txt"
  sha256sum "$EVIDENCE/main.bin" "$EVIDENCE/candidate.bin" > "$EVIDENCE/binaries.sha256"
  for variant in main candidate; do
    dir="$source"
    baseline_mode=0
    if [ "$variant" = main ]; then dir="$baseline"; baseline_mode=1; fi
    set +e
    (
      cd "$dir"
      AGENTBUS_CLOSE_RETRY_BINARY="$EVIDENCE/$variant.bin" \
        AGENTBUS_CLOSE_RETRY_BASELINE="$baseline_mode" \
        go test -race -tags integration -timeout 12m -count=2 -json \
          -run '^TestXProcCloseStopsRetry$' ./cmd/agentbus
    ) > "$EVIDENCE/$variant.jsonl" 2> "$EVIDENCE/$variant.stderr"
    result=$?
    set -e
    printf '%s\n' "$result" > "$EVIDENCE/$variant-exit.txt"
  done
  python3 "$PACKET/check.py" "$EVIDENCE" || status=$?
  if [ "$status" = 0 ]; then
    (
      cd "$source"
      go test -race ./queue -run '^TestClose(Stops|Retry)' -count=20 &&
      go test -race ./jobs -run '^TestClosedRetryStopSurvivesRestartAndReconcilesOnce$' -count=3
    ) 2>&1 | tee "$EVIDENCE/focused.log" || status=$?
  fi
  # Binary hashes and running versions are evidence; leave large binaries
  # only in the disposable Actions job, outside the retained artifact.
  rm -- "$EVIDENCE/main.bin" "$EVIDENCE/candidate.bin"
else
  set +e
  (cd "$source"; make gate) 2>&1 | tee "$EVIDENCE/make-gate.log"
  pipeline_status=("${PIPESTATUS[@]}")
  status=${pipeline_status[0]}
  tee_status=${pipeline_status[1]}
  set -e
  printf '%s\n' "$status" > "$EVIDENCE/gate-exit.txt"
  printf '%s\n' "$tee_status" > "$EVIDENCE/log-exit.txt"
  if [ "$tee_status" != 0 ]; then status=1; fi
  if [ "$status" = 0 ]; then
    "$source/agentbus" version > "$EVIDENCE/binary-version.txt"
    sha256sum "$source/agentbus" > "$EVIDENCE/binary.sha256"
  fi
fi
date -u +%FT%TZ > "$EVIDENCE/ended.txt"
git -C "$source" write-tree > "$EVIDENCE/tree-after.txt"
git -C "$source" diff --exit-code
cmp "$EVIDENCE/tree-before.txt" "$EVIDENCE/tree-after.txt"
exit "$status"
