#!/usr/bin/env bash
set -euo pipefail
umask 077
MODE=${1:?published, candidate, compatibility or gate required}
case "$MODE" in published|candidate|compatibility|gate) ;; *) exit 2 ;; esac
ROOT=$(pwd)
TOOLS="$ROOT/tools/queued-copy-machine"
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
COCKPIT=540502be81c88d9c0fd21723a214b8a1dc26b559
TREE=$(cat "$TOOLS/core-tree.txt")
CLIENT_TREE=$(cat "$TOOLS/cockpit-tree.txt")
OUT="$ROOT/queued-copy-evidence"
WORK=$(mktemp -d "${RUNNER_TEMP:-/tmp}/queued-copy.XXXXXX")
mkdir -p "$OUT"
export GOTOOLCHAIN=local GIT_TERMINAL_PROMPT=0
(cd "$TOOLS"; sha256sum -c SHA256SUMS)
{
  printf 'carrier=%s\nbase=%s\ncore_tree=%s\ncockpit_base=%s\ncockpit_tree=%s\nmode=%s\n' \
    "$(git rev-parse HEAD)" "$BASE" "$TREE" "$COCKPIT" "$CLIENT_TREE" "$MODE"
  go version
  uname -a
} | tee "$OUT/provenance.txt"
git -c core.autocrlf=false worktree add --detach "$WORK/core" "$BASE"
git -C "$WORK/core" apply --index "$TOOLS/core.patch"
test "$(git -C "$WORK/core" write-tree)" = "$TREE"
git -C "$WORK/core" diff --exit-code
git -C "$WORK/core" diff --cached --check
git -C "$WORK/core" diff --exit-code "$BASE" -- Makefile
git -C "$WORK/core" write-tree > "$OUT/core-before.tree"
if [ "$MODE" = gate ]; then
  set +e
  (cd "$WORK/core"; make gate) 2>&1 | tee "$OUT/make-gate.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  printf '%s\n' "${statuses[0]}" > "$OUT/gate-exit.txt"
  test "${statuses[1]}" = 0
  git -C "$WORK/core" diff --exit-code
  git -C "$WORK/core" write-tree > "$OUT/core-after.tree"
  cmp "$OUT/core-before.tree" "$OUT/core-after.tree"
  exit "${statuses[0]}"
fi
for tool in node npm npx python3; do command -v "$tool" >/dev/null; done
mkdir -p "$WORK/release" "$WORK/published"
archive=agentbus_0.6.11_linux_amd64.tar.gz
curl -fsSL "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$WORK/release/$archive"
printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$WORK/release/$archive" | sha256sum -c
tar -xzf "$WORK/release/$archive" -C "$WORK/published"
"$WORK/published/agentbus" version | tee "$OUT/published-version.txt"
grep -F "agentbus 0.6.11 (commit $BASE)" "$OUT/published-version.txt"
bundle=$(awk '$1 == "bundle" {print $2}' "$WORK/core/wall/tools.lock")
want=$(awk '$1 == "linux_amd64" {print $2}' "$WORK/core/wall/tools.lock")
sum=$(cd "$WORK/core"; go run ./tools/toolsum "$WORK/published/libexec/agentbus-tools/$bundle")
test "$sum" = "$want"
printf '%s\n' "$sum" > "$OUT/bundle.sha256"
bin="$WORK/published/agentbus"
if [ "$MODE" = candidate ] || [ "$MODE" = compatibility ]; then
  git clone --quiet --no-checkout https://github.com/StaysUp/agentbus-cockpit.git "$WORK/cockpit"
  git -C "$WORK/cockpit" -c core.autocrlf=false checkout --detach "$COCKPIT"
  git -C "$WORK/cockpit" apply --index "$TOOLS/cockpit.patch"
  test "$(git -C "$WORK/cockpit" write-tree)" = "$CLIENT_TREE"
  git -C "$WORK/cockpit" write-tree > "$OUT/cockpit-before.tree"
  (
    cd "$WORK/cockpit"
    npm ci --no-audit --no-fund
    if [ "$MODE" = candidate ]; then npm test; fi
    npm run build
  ) 2>&1 | tee "$OUT/cockpit-checks.log"
  git -C "$WORK/cockpit" diff --exit-code
  test "$(git -C "$WORK/cockpit" write-tree)" = "$CLIENT_TREE"
  git -C "$WORK/cockpit" write-tree > "$OUT/cockpit-after.tree"
  cmp "$OUT/cockpit-before.tree" "$OUT/cockpit-after.tree"
fi
if [ "$MODE" = candidate ]; then
  cp -a "$WORK/published" "$WORK/candidate"
  bin="$WORK/candidate/agentbus"
  (
    cd "$WORK/core"
    sh tools/pack-cockpit.sh --from "$WORK/cockpit/dist"
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=0.6.11-queued-tree.${TREE:0:12} -X main.commit=$BASE" \
      -o "$bin" ./cmd/agentbus
  )
fi
"$bin" version | tee "$OUT/running-build-version.txt"
sha256sum "$bin" > "$OUT/binary.sha256"
# Both sides run the same process fixture; production builds are made first.
(cd "$WORK/core"; go test -race -tags integration -c -o "$WORK/scenario.test" ./cmd/agentbus)
npx --yes --package @playwright/cli@0.1.25 playwright-cli --version > "$OUT/playwright-version.txt"
python3 "$TOOLS/drive.py" "$WORK" "$OUT" "$MODE" "$bin"
sha256sum -c "$OUT/binary.sha256"
git -C "$WORK/core" diff --exit-code
git -C "$WORK/core" write-tree > "$OUT/core-after.tree"
cmp "$OUT/core-before.tree" "$OUT/core-after.tree"
