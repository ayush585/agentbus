#!/usr/bin/env bash
set -euo pipefail
ROOT=$PWD
EVIDENCE="$ROOT/upgrade-evidence"
SHA=aa27d460e4df5bae60083fd1601a6f18fd409f26
TREE=ac2edb4955a2fa84f284bb4fdf2970fe5766bc43
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
git rev-parse HEAD > "$EVIDENCE/carrier.txt"
(cd tools/262-inplace-upgrade; sha256sum -c SHA256SUMS)
{ uname -a; go version; go env GOOS GOARCH CGO_ENABLED GOTOOLCHAIN; } > "$EVIDENCE/environment.txt"
source="$RUNNER_TEMP/262-exact-source"
driver="$RUNNER_TEMP/262-upgrade-driver"
git worktree add --detach "$source" "$SHA"
git -C "$source" show -s --format='%H %T' > "$EVIDENCE/source-before.txt"
test "$(git -C "$source" rev-parse 'HEAD^{tree}')" = "$TREE"
test -z "$(git -C "$source" status --porcelain)"
release="$RUNNER_TEMP/262-release"
baseline="$RUNNER_TEMP/262-published"
candidate="$RUNNER_TEMP/262-candidate"
mkdir -p "$release"
archive=agentbus_0.6.11_linux_amd64.tar.gz
curl --fail --silent --show-error --location \
  "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$release/$archive"
curl --fail --silent --show-error --location \
  https://github.com/StaysUp/agentbus/releases/download/v0.6.11/checksums.txt -o "$release/checksums.txt"
printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$release/$archive" | sha256sum -c
printf '5af8dc2f2b62d7859e318253b5358247a64ec5a066910bf5a55d699fb0ce5a96  %s\n' "$release/checksums.txt" | sha256sum -c
(cd "$release"; grep " $archive\$" checksums.txt | sha256sum -c)
cp "$release/checksums.txt" "$EVIDENCE/release-checksums.txt"
(
  cd "$source"
  AGENTBUS_INSTALL_DIR="$baseline/bin" AGENTBUS_VERSION=0.6.11 \
    AGENTBUS_RELEASE_URL="file://$release" sh install.sh
) > "$EVIDENCE/published-install.log" 2>&1
cat "$EVIDENCE/published-install.log"
"$baseline/bin/agentbus" version | tee "$EVIDENCE/published-version.txt"
grep -F "agentbus 0.6.11 (commit $BASE)" "$EVIDENCE/published-version.txt"
test "$(sha256sum "$baseline/bin/agentbus" | cut -d' ' -f1)" = \
  "$(tar -xOf "$release/$archive" agentbus | sha256sum | cut -d' ' -f1)"
git -C "$source" show "$BASE:wall/tools.lock" > "$EVIDENCE/published-tools.lock"
cmp "$EVIDENCE/published-tools.lock" "$source/wall/tools.lock"
bundle=$(awk '$1 == "bundle" { print $2 }' "$source/wall/tools.lock")
want=$(awk '$1 == "linux_amd64" { print $2 }' "$source/wall/tools.lock")
test -n "$bundle" && test -n "$want"
cp -a "$baseline" "$candidate"
for installed in "$baseline" "$candidate"; do
  sum=$(cd "$source"; go run ./tools/toolsum "$installed/libexec/agentbus-tools/$bundle")
  test "$sum" = "$want"
  printf '%s %s\n' "$installed" "$sum" >> "$EVIDENCE/bundles.txt"
done
(
  cd "$source"
  CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=0.6.11-262-upgrade.aa27d46 -X main.commit=$SHA" \
    -o "$candidate/bin/agentbus" ./cmd/agentbus
)
"$candidate/bin/agentbus" version | tee "$EVIDENCE/candidate-version.txt"
sha256sum "$baseline/bin/agentbus" "$candidate/bin/agentbus" > "$EVIDENCE/binaries.sha256"
test -z "$(git -C "$source" status --porcelain)"
git -C "$source" show -s --format='%H %T' > "$EVIDENCE/source-after-build.txt"
cmp "$EVIDENCE/source-before.txt" "$EVIDENCE/source-after-build.txt"
# The exact candidate binary is already built. Add the driver only to a
# separate checkout; the production tree and both binaries stay untouched.
git worktree add --detach "$driver" "$SHA"
cp tools/262-inplace-upgrade/upgrade_integration_test.go.txt "$driver/cmd/agentbus/upgrade_integration_test.go"
test -z "$(gofmt -l "$driver/cmd/agentbus/upgrade_integration_test.go")"
sha256sum "$driver/cmd/agentbus/upgrade_integration_test.go" \
  "$driver/cmd/agentbus/unrecorded_copy_xprocess_integration_test.go" > "$EVIDENCE/driver.sha256"
set +e
(
  cd "$driver"
  AGENTBUS_UNRECORDED_BINARY="$baseline/bin/agentbus" \
    AGENTBUS_UPGRADE_BINARY="$candidate/bin/agentbus" \
    go test -race -tags integration -count=2 -timeout 20m -json \
    -run '^TestInPlace262' ./cmd/agentbus
) > "$EVIDENCE/tests.jsonl" 2> "$EVIDENCE/tests.stderr"
status=$?
set -e
printf '%s\n' "$status" > "$EVIDENCE/test-exit.txt"
sha256sum -c "$EVIDENCE/binaries.sha256"
test -z "$(git -C "$source" status --porcelain)"
git -C "$source" show -s --format='%H %T' > "$EVIDENCE/source-after-test.txt"
cmp "$EVIDENCE/source-before.txt" "$EVIDENCE/source-after-test.txt"
set +e
python3 tools/262-inplace-upgrade/check.py "$EVIDENCE"
check=$?
set -e
printf '%s\n' "$check" > "$EVIDENCE/check-exit.txt"
if [ "$status" != 0 ]; then exit "$status"; fi
exit "$check"
