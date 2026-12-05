#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
MODE=${1:?paired or gate required}
case "$MODE" in paired|gate) ;; *) exit 2;; esac
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
EXPECTED_TREE=$(cat tools/turn-review-state/tree.txt)
EVIDENCE="$ROOT/$MODE-evidence"
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
{
  date -u +%FT%TZ
  uname -a
  cat /etc/os-release
  printf 'ImageOS=%s\nImageVersion=%s\n' "${ImageOS:-}" "${ImageVersion:-}"
  go version
  go env GOOS GOARCH GOVERSION CGO_ENABLED GOFLAGS GOTOOLCHAIN
  git --version
} > "$EVIDENCE/environment.txt" 2>&1
git rev-parse HEAD > "$EVIDENCE/carrier.txt"
printf '%s\n' "$BASE" > "$EVIDENCE/base.txt"
(cd tools/turn-review-state; sha256sum -c SHA256SUMS)
source=$(mktemp -d)
git clone -q --no-hardlinks "$ROOT" "$source"
git -C "$source" checkout -q --detach "$BASE"
git -C "$source" apply --index "$ROOT/tools/turn-review-state/candidate.patch"
git -C "$source" write-tree > "$EVIDENCE/tree-before.txt"
test "$(cat "$EVIDENCE/tree-before.txt")" = "$EXPECTED_TREE"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-before.diff"
git -C "$source" diff --cached --check
git -C "$source" diff --cached --stat > "$EVIDENCE/source-stat.txt"
git -C "$source" diff --exit-code "$BASE" -- Makefile > "$EVIDENCE/makefile.diff"
date -u +%FT%TZ > "$EVIDENCE/started.txt"
status=0
if [ "$MODE" = paired ]; then
  baseline=$(mktemp -d)
  git clone -q --no-hardlinks "$ROOT" "$baseline"
  git -C "$baseline" checkout -q --detach "$BASE"
  git -C "$baseline" apply --index "$ROOT/tools/turn-review-state/test-only.patch"
  for variant in main candidate; do
    checkout="$source"
    if [ "$variant" = main ]; then checkout="$baseline"; fi
    git -C "$checkout" write-tree > "$EVIDENCE/$variant-tree.txt"
    set +e
    (cd "$checkout"; go test -race -count=3 -json -run '^TestTurnReview(StateMatchesDetail|KeepsResultSessionFiles)$' ./api) \
      > "$EVIDENCE/$variant-api.jsonl" 2> "$EVIDENCE/$variant-api.stderr"
    result=$?
    set -e
    printf '%s\n' "$result" > "$EVIDENCE/$variant-api-exit.txt"
    set +e
    (cd "$checkout"; go test -race -tags integration -timeout 20m -count=3 -json \
      -run '^TestXProcTurnReviewUsesFinalJobState$' ./cmd/agentbus) \
      > "$EVIDENCE/$variant.jsonl" 2> "$EVIDENCE/$variant.stderr"
    result=$?
    set -e
    printf '%s\n' "$result" > "$EVIDENCE/$variant-exit.txt"
  done
  set +e
  python3 "$ROOT/tools/turn-review-state/check.py" "$EVIDENCE"
  status=$?
  set -e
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
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-after.diff"
cmp "$EVIDENCE/tree-before.txt" "$EVIDENCE/tree-after.txt"
exit "$status"
