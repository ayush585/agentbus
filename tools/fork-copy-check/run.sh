#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
EVIDENCE="$ROOT/fork-copy-evidence"
OURS=aa27d460e4df5bae60083fd1601a6f18fd409f26
THEIRS=aa1c249136352bab6e27a37b2daf703a7dfb7919
OUR_TREE=ac2edb4955a2fa84f284bb4fdf2970fe5766bc43
THEIR_TREE=ff6a41d50e41f661980f33240a4e4dfc4ed87e01
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
(cd tools/fork-copy-check; sha256sum -c SHA256SUMS)
{
  date -u +%FT%TZ
  uname -a
  cat /etc/os-release
  go version
  go env GOOS GOARCH GOVERSION CGO_ENABLED GOTOOLCHAIN
  git --version
} | tee "$EVIDENCE/environment.txt"
git rev-parse HEAD | tee "$EVIDENCE/carrier.txt"

sources=$(mktemp -d)
for variant in ours pr288; do
  sha=$OURS
  tree=$OUR_TREE
  repo=https://github.com/ayush585/agentbus.git
  if [ "$variant" = pr288 ]; then
    sha=$THEIRS
    tree=$THEIR_TREE
    repo=https://github.com/StaysUp/agentbus.git
  fi
  git clone -q --no-hardlinks "$ROOT" "$sources/$variant"
  git -C "$sources/$variant" fetch --no-tags "$repo" "$sha"
  git -C "$sources/$variant" checkout -q --detach "$sha"
  test "$(git -C "$sources/$variant" rev-parse HEAD)" = "$sha"
  test "$(git -C "$sources/$variant" rev-parse 'HEAD^{tree}')" = "$tree"
  test -z "$(git -C "$sources/$variant" status --porcelain)"
  git -C "$sources/$variant" show -s --format='%H %T' | tee "$EVIDENCE/$variant-source-before.txt"
done

# Both are exact source builds, with the same verified v0.6.11 tools bundle.
# Build before adding the common driver; neither binary includes driver edits.
release=$(mktemp -d)
archive=agentbus_0.6.11_linux_amd64.tar.gz
curl --fail --silent --show-error --location \
  "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$release/$archive"
curl --fail --silent --show-error --location \
  https://github.com/StaysUp/agentbus/releases/download/v0.6.11/checksums.txt -o "$release/checksums.txt"
printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$release/$archive" | sha256sum -c
printf '5af8dc2f2b62d7859e318253b5358247a64ec5a066910bf5a55d699fb0ce5a96  %s\n' "$release/checksums.txt" | sha256sum -c
(cd "$release"; grep " $archive\$" checksums.txt | sha256sum -c)
cp "$release/checksums.txt" "$EVIDENCE/release-checksums.txt"
install=$(mktemp -d)
(
  cd "$sources/ours"
  AGENTBUS_INSTALL_DIR="$install/bin" AGENTBUS_VERSION=0.6.11 \
    AGENTBUS_RELEASE_URL="file://$release" sh install.sh
) > "$EVIDENCE/tools-install.log" 2>&1
cat "$EVIDENCE/tools-install.log"
cmp "$sources/ours/wall/tools.lock" "$sources/pr288/wall/tools.lock"
cp "$sources/ours/wall/tools.lock" "$EVIDENCE/tools.lock"
bundle=$(awk '$1 == "bundle" { print $2 }' "$sources/ours/wall/tools.lock")
want=$(awk '$1 == "linux_amd64" { print $2 }' "$sources/ours/wall/tools.lock")
test -n "$bundle" && test -n "$want"
for variant in ours pr288; do
  sha=$OURS
  if [ "$variant" = pr288 ]; then sha=$THEIRS; fi
  cp -a "$install" "$sources/$variant-installed"
  (
    cd "$sources/$variant"
    sum=$(go run ./tools/toolsum "$sources/$variant-installed/libexec/agentbus-tools/$bundle")
    test "$sum" = "$want"
    printf '%s\n' "$sum" > "$EVIDENCE/$variant-bundle.sha256"
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=0.6.11-fork-check.$variant -X main.commit=$sha" \
      -o "$sources/$variant-installed/bin/agentbus" ./cmd/agentbus
    test -z "$(git status --porcelain)"
    git show -s --format='%H %T' > "$EVIDENCE/$variant-source-after-build.txt"
  )
  cmp "$EVIDENCE/$variant-source-before.txt" "$EVIDENCE/$variant-source-after-build.txt"
  "$sources/$variant-installed/bin/agentbus" version | tee "$EVIDENCE/$variant-version.txt"
  grep -F "$sha" "$EVIDENCE/$variant-version.txt"
  sha256sum "$sources/$variant-installed/bin/agentbus" > "$EVIDENCE/$variant-binary.sha256"
done

driver=$(mktemp -d)
git clone -q --no-hardlinks "$sources/ours" "$driver"
git -C "$driver" checkout -q --detach "$OURS"
cp "$ROOT/tools/fork-copy-check/fork_copy_failure_integration_test.go" "$driver/cmd/agentbus/"
sha256sum "$driver/cmd/agentbus/fork_copy_failure_integration_test.go" \
  "$driver/cmd/agentbus/unrecorded_copy_xprocess_integration_test.go" \
  "$driver/cmd/agentbus/fake_integration_test.go" > "$EVIDENCE/driver-files.sha256"
for variant in ours pr288; do
  set +e
  (
    cd "$driver"
    AGENTBUS_UNRECORDED_BINARY="$sources/$variant-installed/bin/agentbus" \
      go test -race -tags integration -timeout 12m -count=2 -json \
      -run '^TestForkCopy(FailedSaveKeepsEdit|CleanCleanup|RecordedEditCleanup)$' ./cmd/agentbus
  ) > "$EVIDENCE/$variant.jsonl" 2> "$EVIDENCE/$variant.stderr"
  result=$?
  set -e
  printf '%s\n' "$result" > "$EVIDENCE/$variant-exit.txt"
  sha256sum -c "$EVIDENCE/$variant-binary.sha256"
  test -z "$(git -C "$sources/$variant" status --porcelain)"
  git -C "$sources/$variant" show -s --format='%H %T' > "$EVIDENCE/$variant-source-after-test.txt"
  cmp "$EVIDENCE/$variant-source-before.txt" "$EVIDENCE/$variant-source-after-test.txt"
done
python3 tools/fork-copy-check/check.py "$EVIDENCE"
