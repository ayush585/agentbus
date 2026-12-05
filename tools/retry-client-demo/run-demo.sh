#!/usr/bin/env bash
set -euo pipefail
umask 077
PACKET=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
BASE=2af2b56eecb68052a6544989c189bd77c61a2293
TREE=752ccdd3eaf4ccbffa6b4e6cb1d30b396b09314e
COCKPIT=540502be81c88d9c0fd21723a214b8a1dc26b559
[[ $(uname -s) == Linux ]] || { echo 'This real-process demo requires Linux.' >&2; exit 2; }
for tool in git go gcc python3 node npm npx sha256sum; do command -v "$tool" >/dev/null; done
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GOENV=off GOFLAGS= GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1
unset GOOS GOARCH
(cd "$PACKET" && sha256sum --check --status SHA256SUMS)
OUT=${RETRY_DEMO_OUTPUT:-$(mktemp -d "$PWD/agentbus-retry-client-result.XXXXXX")}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd -P)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/agentbus-retry-client.XXXXXX")
printf 'Evidence: %s\nDisposable sources: %s\n' "$OUT" "$WORK"
git clone -q --no-checkout https://github.com/StaysUp/agentbus.git "$WORK/main"
live=$(git -C "$WORK/main" rev-parse origin/main)
printf 'Main at capture: %s\nMain now: %s\n' "$BASE" "$live" | tee "$OUT/main-pin.txt"
git -C "$WORK/main" config core.autocrlf false
git -C "$WORK/main" checkout -q --detach "$BASE"
git clone -q --no-local "$WORK/main" "$WORK/patched"
git -C "$WORK/patched" apply --index "$PACKET/core.patch"
test "$(git -C "$WORK/patched" write-tree)" = "$TREE"
git clone -q --no-checkout https://github.com/StaysUp/agentbus-cockpit.git "$WORK/cockpit"
git -C "$WORK/cockpit" config core.autocrlf false
git -C "$WORK/cockpit" checkout -q --detach "$COCKPIT"
git -C "$WORK/cockpit" apply --index "$PACKET/cockpit.patch"
mkdir -p "$OUT/client"
(cd "$WORK/cockpit" && npm ci --no-audit --no-fund && npm run build && npm test -- --reporter=dot --maxWorkers=1) > "$OUT/client/build-tests.log" 2>&1
git -C "$WORK/cockpit" write-tree > "$OUT/client/tree.txt"
# The CLI drives the real browser. The client never receives synthetic API data.
npx --yes --package @playwright/cli@0.1.25 playwright-cli --version > "$OUT/client/playwright-version.txt"
npx --yes --package playwright@1.66.0-alpha-2026-11-18 playwright install ffmpeg > "$OUT/client/video-setup.log" 2>&1
mkdir -p "$WORK/bin"
for build in main patched; do
  source="$WORK/$build"
  (cd "$source" && go build -o "$WORK/bin/$build" ./cmd/agentbus)
  mkdir -p "$OUT/$build"
  "$WORK/bin/$build" version > "$OUT/$build/version.txt"
  git -C "$source" write-tree > "$OUT/$build/tree.txt"
  sha256sum "$WORK/bin/$build" > "$OUT/$build/binary.sha256"
  cp "$PACKET/client_demo_integration_test.go.txt" "$source/cmd/agentbus/client_demo_integration_test.go"
done
python3 "$PACKET/drive.py" "$WORK" "$OUT"
printf '\nOpen %s/index.html for the paired screenshots, recordings and actual API responses.\n' "$OUT"
