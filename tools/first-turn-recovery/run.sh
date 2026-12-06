#!/usr/bin/env bash
set -euo pipefail
ROOT=$PWD
MODE=${1:?variant}
WORK="$RUNNER_TEMP/first-turn-$MODE"
OUT="$ROOT/recovery-evidence"
TOOLS="$ROOT/tools/first-turn-recovery"
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
UI_BASE=540502be81c88d9c0fd21723a214b8a1dc26b559
mkdir -p "$WORK/release" "$WORK/published" "$OUT"
export GOTOOLCHAIN=local
command -v npx
git rev-parse HEAD > "$OUT/carrier.txt"
archive=agentbus_0.6.11_linux_amd64.tar.gz
curl -fsSL "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$WORK/release/$archive"
printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$WORK/release/$archive" | sha256sum -c
tar -xzf "$WORK/release/$archive" -C "$WORK/published"
mkdir -p "$WORK/published/bin"
mv "$WORK/published/agentbus" "$WORK/published/bin/agentbus"
bin="$WORK/published/bin/agentbus"
"$bin" version | tee "$OUT/published-version.txt"
grep -F "agentbus 0.6.11 (commit $BASE)" "$OUT/published-version.txt"
if [ "$MODE" = candidate ]; then
  git clone -q https://github.com/StaysUp/agentbus-cockpit.git "$WORK/ui"
  git -C "$WORK/ui" checkout -q --detach "$UI_BASE"
  git -C "$WORK/ui" apply --index "$TOOLS/cockpit.patch"
  git -C "$WORK/ui" write-tree | tee "$OUT/ui.tree"
  test "$(cat "$OUT/ui.tree")" = "$(cat "$TOOLS/cockpit-tree.txt")"
  (
    cd "$WORK/ui"
    npm ci --no-audit --no-fund
    npm test
    npm run build
  ) 2>&1 | tee "$OUT/ui-gate.log"
  git -C "$WORK/ui" diff --exit-code
  test "$(git -C "$WORK/ui" write-tree)" = "$(cat "$TOOLS/cockpit-tree.txt")"
  git worktree add --detach "$WORK/core" "$BASE"
  cp -a "$WORK/published" "$WORK/candidate"
  bin="$WORK/candidate/bin/agentbus"
  (
    cd "$WORK/core"
    sh tools/pack-cockpit.sh --from "$WORK/ui/dist"
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=0.6.11-recovery-demo -X main.commit=$BASE" \
      -o "$bin" ./cmd/agentbus
  )
  git -C "$WORK/core" diff --exit-code
  git -C "$WORK/core" rev-parse 'HEAD^{tree}' > "$OUT/core.tree"
fi
"$bin" version | tee "$OUT/running-version.txt"
sha256sum "$bin" > "$OUT/binary.sha256"
git worktree add --detach "$WORK/driver" aa27d460e4df5bae60083fd1601a6f18fd409f26
cp "$TOOLS/scenario.go.txt" "$WORK/driver/cmd/agentbus/recovery_demo_integration_test.go"
gofmt -w "$WORK/driver/cmd/agentbus/recovery_demo_integration_test.go"
(
  cd "$WORK/driver"
  go test -race -tags integration -c -o "$WORK/scenario.test" ./cmd/agentbus
)
npx --yes --package @playwright/cli@0.1.25 playwright-cli --version > "$OUT/browser-version.txt"
python3 "$TOOLS/browser.py" "$WORK" "$OUT" "$MODE" "$bin"
sha256sum -c "$OUT/binary.sha256"
