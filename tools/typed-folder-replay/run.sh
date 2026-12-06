#!/usr/bin/env bash
set -euo pipefail
umask 077
MODE=${1:?baseline, published or candidate required}
case "$MODE" in baseline|published|candidate) ;; *) exit 2 ;; esac
ROOT=$PWD
TOOLS="$ROOT/tools/typed-folder-replay"
OUT="$ROOT/typed-folder-replay-evidence"
CORE="$RUNNER_TEMP/typed-folder-core"
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
export GOTOOLCHAIN=local
mkdir -p "$OUT"
python3 - "$TOOLS" <<'PY'
import pathlib,hashlib,json,sys
p=pathlib.Path(sys.argv[1])
pins=json.loads((p/'PINS.json').read_text())
for name in ('candidate.patch','baseline-tests.patch'):
    assert hashlib.sha256((p/name).read_bytes()).hexdigest()==pins['patches'][name],name
PY
git -c core.autocrlf=false worktree add --detach "$CORE" "$BASE"
patch=baseline-tests.patch
tree=f123b57cacc3d48d88e3c2a23fb46d5a7ecaa090
if [ "$MODE" = candidate ]; then
  patch=candidate.patch
  tree=d08b61af490df33397f787ca6d6f1841896ebeeb
fi
git -C "$CORE" apply --index "$TOOLS/$patch"
test "$(git -C "$CORE" write-tree)" = "$tree"
git -C "$CORE" write-tree > "$OUT/core-before.tree"
git -C "$CORE" diff --exit-code
git -C "$CORE" diff --cached --check
printf 'mode=%s\nbase=%s\ncarrier=%s\n' "$MODE" "$BASE" "$(git rev-parse HEAD)" > "$OUT/provenance.txt"
go env GOVERSION GOOS GOARCH CGO_ENABLED > "$OUT/go-env.txt"
result=0
run_check() {
  local label=$1
  shift
  set +e
  (cd "$CORE"; timeout --signal=TERM --kill-after=20s 12m "$@") 2>&1 | tee "$OUT/$label.log"
  local status=("${PIPESTATUS[@]}")
  set -e
  printf '%s\n' "${status[0]}" > "$OUT/$label-exit.txt"
  test "${status[1]}" = 0
  if [ "${status[0]}" != 0 ]; then result=1; fi
}
if [ "$MODE" = published ]; then
  mkdir -p "$RUNNER_TEMP/typed-folder-release"
  archive=agentbus_0.6.11_linux_amd64.tar.gz
  curl -fsSL "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$RUNNER_TEMP/$archive"
  printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$RUNNER_TEMP/$archive" | sha256sum -c | tee "$OUT/package-check.txt"
  tar -xzf "$RUNNER_TEMP/$archive" -C "$RUNNER_TEMP/typed-folder-release"
  export AGENTBUS_FOLDER_REPLAY_BIN="$RUNNER_TEMP/typed-folder-release/agentbus"
  export AGENTBUS_FOLDER_REPLAY_EXPECT=published
  "$AGENTBUS_FOLDER_REPLAY_BIN" version | tee "$OUT/version.txt"
  grep -F "agentbus 0.6.11 (commit $BASE)" "$OUT/version.txt"
  sha256sum "$AGENTBUS_FOLDER_REPLAY_BIN" > "$OUT/binary.sha256"
else
  run_check api go test -race -run '^TestTyped(Folder|Workspace)Replay' -count=1 -timeout=8m -v ./api
fi
if [ "$MODE" = candidate ]; then
  run_check queue go test -race -run '^TestFolderByKeyBoundaries$' -count=1 -timeout=8m -v ./queue
fi
export AGENTBUS_FOLDER_REPLAY_OUT="$OUT/process"
run_check process go test -race -tags=integration -run '^TestTypedFolderReplayAcrossProcesses$' -count=1 -timeout=5m -v ./cmd/agentbus
if [ "$MODE" = published ]; then sha256sum -c "$OUT/binary.sha256"; fi
git -C "$CORE" diff --exit-code
git -C "$CORE" write-tree > "$OUT/core-after.tree"
cmp "$OUT/core-before.tree" "$OUT/core-after.tree"
printf '%s\n' "$result" > "$OUT/result-exit.txt"
exit "$result"
