#!/usr/bin/env bash
set -euo pipefail
umask 077
PACKET=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
TREE=770652b546924adb2e74fbf636fccf3436197941
COCKPIT=540502be81c88d9c0fd21723a214b8a1dc26b559
[[ $(uname -s) == Linux ]] || { echo 'This real-process check requires Linux.' >&2; exit 2; }
for tool in git go gcc python3 node npm npx sha256sum; do command -v "$tool" >/dev/null; done
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GOENV=off GOFLAGS= GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=1
unset GOOS GOARCH
(cd "$PACKET" && sha256sum --check --status SHA256SUMS)
OUT=${REVIEW_DEMO_OUTPUT:-$(mktemp -d "$PWD/agentbus-review-files-result.XXXXXX")}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd -P)
WORK=$(mktemp -d "${TMPDIR:-/tmp}/agentbus-review-files.XXXXXX")
printf 'Evidence: %s\nDisposable sources: %s\n' "$OUT" "$WORK"
git clone -q --no-checkout https://github.com/StaysUp/agentbus.git "$WORK/main"
git -C "$WORK/main" config core.autocrlf false
git -C "$WORK/main" checkout -q --detach "$BASE"
git -C "$WORK/main" rev-parse origin/main > "$OUT/current-main.txt"
git clone -q --no-local "$WORK/main" "$WORK/combined"
git -C "$WORK/combined" apply --index "$PACKET/combined.patch"
test "$(git -C "$WORK/combined" write-tree)" = "$TREE"
git clone -q --no-checkout https://github.com/StaysUp/agentbus-cockpit.git "$WORK/cockpit"
git -C "$WORK/cockpit" config core.autocrlf false
git -C "$WORK/cockpit" checkout -q --detach "$COCKPIT"
mkdir -p "$OUT/client"
(cd "$WORK/cockpit" && npm ci --no-audit --no-fund && npm run build) > "$OUT/client/build.log" 2>&1
git -C "$WORK/cockpit" diff --exit-code
git -C "$WORK/cockpit" rev-parse HEAD > "$OUT/client/commit.txt"
npx --yes --package @playwright/cli@0.1.25 playwright-cli --version > "$OUT/client/playwright-version.txt"
mkdir -p "$WORK/bin"
for build in main combined; do
  source="$WORK/$build"
  mkdir -p "$OUT/$build"
  git -C "$source" write-tree > "$OUT/$build/tree.txt"
  (cd "$source" && go build -o "$WORK/bin/$build" ./cmd/agentbus)
  "$WORK/bin/$build" version > "$OUT/$build/version.txt"
  sha256sum "$WORK/bin/$build" > "$OUT/$build/binary.sha256"
  git -C "$source" diff --exit-code
  # Capture companion is added only after the production binary was built.
  cp "$PACKET/review_files_demo_integration_test.go.txt" "$source/cmd/agentbus/review_files_demo_integration_test.go"
  (cd "$source" && go test -race -tags integration -c -o "$WORK/bin/$build.test" ./cmd/agentbus)
done
python3 "$PACKET/drive.py" "$WORK" "$OUT"
printf '\nOpen %s/index.html for stock Cockpit screenshots and separately labelled actual API responses.\n' "$OUT"
