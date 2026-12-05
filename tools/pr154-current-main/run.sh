#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
MODE=${1:?focused or gate required}
case "$MODE" in focused|gate) ;; *) exit 2;; esac
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
EXPECTED_TREE=cf92ca4f93160113297152e368dafb2cebb28fb4
EXPECTED_PATCH=923f8eed107b168f192303be8fe40f36616f46d66faf11702c9744c12025fe15
EVIDENCE="$ROOT/$MODE-evidence"
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
{
  date -u +%FT%TZ
  uname -a
  cat /etc/os-release
  printf 'ImageOS=%s\nImageVersion=%s\n' "${ImageOS:-}" "${ImageVersion:-}"
  sysctl kernel.apparmor_restrict_unprivileged_userns || true
  go version
  go env GOOS GOARCH GOVERSION CGO_ENABLED GOFLAGS GOTOOLCHAIN
  gcc --version
  git --version
  make --version
} > "$EVIDENCE/environment.txt" 2>&1
git rev-parse HEAD > "$EVIDENCE/carrier.txt"
printf '%s\n' "$BASE" > "$EVIDENCE/base.txt"
sha256sum tools/pr154-current-main/candidate.patch > "$EVIDENCE/patch.sha256"
test "$(cut -d' ' -f1 "$EVIDENCE/patch.sha256")" = "$EXPECTED_PATCH"
source=$(mktemp -d)
printf '%s\n' "$source" > "$EVIDENCE/source-path.txt"
git clone -q --no-hardlinks "$ROOT" "$source"
git -C "$source" checkout -q --detach "$BASE"
git -C "$source" apply --index "$ROOT/tools/pr154-current-main/candidate.patch"
git -C "$source" write-tree > "$EVIDENCE/tree-before.txt"
test "$(cat "$EVIDENCE/tree-before.txt")" = "$EXPECTED_TREE"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-before.diff"
git -C "$source" diff --cached --check
git -C "$source" diff --cached --stat > "$EVIDENCE/source-stat.txt"
git -C "$source" diff --exit-code "$BASE" -- Makefile > "$EVIDENCE/makefile.diff"
cp "$source/Makefile" "$EVIDENCE/Makefile"
(cd "$source"; go mod download) > "$EVIDENCE/modules.log" 2>&1
date -u +%FT%TZ > "$EVIDENCE/started.txt"
status=0
if [ "$MODE" = focused ]; then
  run_tests() {
    local label=$1 pattern=$2 package=$3 result
    printf 'go test -race -tags integration -timeout 20m -count=3 -json -run %s %s\n' "$pattern" "$package" > "$EVIDENCE/$label-command.txt"
    set +e
    (cd "$source"; go test -race -tags integration -timeout 20m -count=3 -json -run "$pattern" "$package") > "$EVIDENCE/$label.jsonl" 2> "$EVIDENCE/$label.stderr"
    result=$?
    set -e
    printf '%s\n' "$result" > "$EVIDENCE/$label-exit.txt"
    if [ "$result" != 0 ]; then status=1; fi
  }
  run_tests queue 'Refus|Done|WatchChainStopsAtTheLimits' ./queue
  run_tests api '^(TestCostCapRefusalReachesTheWatchingSession|TestRefusedNoticeSurvivesAFailedWrite|TestDeliveryPastACapIsRefusedOnTheRecord)$' ./api
  run_tests control '^TestXProcSavedRefusalPublisherStartsAndStops$' ./cmd/agentbus
  set +e
  python3 "$ROOT/tools/pr154-current-main/check-focused.py" "$EVIDENCE"
  classified=$?
  set -e
  printf '%s\n' "$classified" > "$EVIDENCE/classifier-exit.txt"
  if [ "$classified" != 0 ]; then status=1; fi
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
    test -f "$source/agentbus"
    "$source/agentbus" version > "$EVIDENCE/binary-version.txt"
    sha256sum "$source/agentbus" > "$EVIDENCE/binary.sha256"
    cp "$source/agentbus" "$EVIDENCE/agentbus"
  else
    printf 'The gate failed; no successful final build is claimed.\n' > "$EVIDENCE/build-not-verified.txt"
  fi
fi
date -u +%FT%TZ > "$EVIDENCE/ended.txt"
git -C "$source" write-tree > "$EVIDENCE/tree-after.txt"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-after.diff"
cmp "$EVIDENCE/tree-before.txt" "$EVIDENCE/tree-after.txt"
exit "$status"
