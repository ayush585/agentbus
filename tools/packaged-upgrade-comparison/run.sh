#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
EVIDENCE="$ROOT/upgrade-evidence"
TOOLS="$ROOT/tools/packaged-upgrade-comparison"
SOURCE_SHA=f443e93c8f989b1d37082d973667706f7cccc8c2
DRIVER_BASE=d9fe2e49fe3e1f1a5a0149b9af7dfc0966037e2a
DRIVER_TREE=bd901b86d2842b5ac2355509ea419ac9ca722594
COCKPIT_SHA=540502be81c88d9c0fd21723a214b8a1dc26b559
DRIVER="$RUNNER_TEMP/upgrade-driver"
SOURCE="$RUNNER_TEMP/upgrade-source-release"
TARGET="$RUNNER_TEMP/upgrade-target-source"
RELEASE="$RUNNER_TEMP/upgrade-target-release"
mkdir -p "$EVIDENCE" "$SOURCE" "$RELEASE"
(cd "$TOOLS"; sha256sum -c SHA256SUMS)
{
  printf 'carrier=%s\nsource=published v0.6.11\nsource_commit=%s\n' "$GITHUB_SHA" "$SOURCE_SHA"
  printf 'target=%s\ntarget_commit=%s\ntarget_tree=%s\ntarget_version=%s\n' "$TARGET_NAME" "$TARGET_SHA" "$TARGET_TREE" "$TARGET_VERSION"
  printf 'driver_carrier=b0e7b9e26012c94d25033b5f41362e206958d1f5\ndriver_base=%s\ndriver_tree=%s\n' "$DRIVER_BASE" "$DRIVER_TREE"
  printf 'cockpit=%s\nproduction_cgo=0\ntest_driver_cgo=1\n' "$COCKPIT_SHA"
  uname -a
  go version
  node --version
} | tee "$EVIDENCE/provenance.txt"

# Reconstruct the original driver; do not transplant its older helpers onto
# main, and never compile a candidate binary from this instrumented checkout.
git -c core.autocrlf=false worktree add --detach "$DRIVER" "$DRIVER_BASE"
git -C "$DRIVER" apply --index "$TOOLS/driver.patch"
test "$(git -C "$DRIVER" write-tree)" = "$DRIVER_TREE"
git -C "$DRIVER" diff --exit-code
printf '%s\n' "$DRIVER_TREE" > "$EVIDENCE/driver-before.tree"
git fetch --no-tags https://github.com/StaysUp/agentbus.git "$TARGET_SHA"
git -c core.autocrlf=false worktree add --detach "$TARGET" "$TARGET_SHA"
test "$(git -C "$TARGET" rev-parse 'HEAD^{tree}')" = "$TARGET_TREE"
test -z "$(git -C "$TARGET" status --porcelain)"
git -C "$TARGET" show -s --format='%H %T' | tee "$EVIDENCE/target-before.txt"

archive=agentbus_0.6.11_linux_amd64.tar.gz
curl --fail --silent --show-error --location \
  "https://github.com/StaysUp/agentbus/releases/download/v0.6.11/$archive" -o "$SOURCE/$archive"
curl --fail --silent --show-error --location \
  https://github.com/StaysUp/agentbus/releases/download/v0.6.11/checksums.txt -o "$SOURCE/checksums.txt"
printf 'eea8d64a549dff03550684858f5b027f17347afab28fafc709e3dd200d2d30b1  %s\n' "$SOURCE/$archive" | sha256sum -c
printf '5af8dc2f2b62d7859e318253b5358247a64ec5a066910bf5a55d699fb0ce5a96  %s\n' "$SOURCE/checksums.txt" | sha256sum -c
(cd "$SOURCE"; grep " $archive\$" checksums.txt | sha256sum -c)
cp "$SOURCE/checksums.txt" "$EVIDENCE/source-checksums.txt"
stage="$RUNNER_TEMP/upgrade-target-stage"
mkdir -p "$stage"
tar -xzf "$SOURCE/$archive" -C "$stage"
"$stage/agentbus" version | tee "$EVIDENCE/source-archive-version.txt"
grep -F "agentbus 0.6.11 (commit $SOURCE_SHA)" "$EVIDENCE/source-archive-version.txt"
sha256sum "$stage/agentbus" > "$EVIDENCE/source-binary.sha256"
git show "$SOURCE_SHA:wall/tools.lock" > "$EVIDENCE/source-tools.lock"
cmp "$EVIDENCE/source-tools.lock" "$TARGET/wall/tools.lock"
bundle=$(awk '$1 == "bundle" { print $2 }' "$TARGET/wall/tools.lock")
want=$(awk '$1 == "linux_amd64" { print $2 }' "$TARGET/wall/tools.lock")
test -n "$bundle" && test -n "$want"
sum=$(cd "$TARGET"; go run ./tools/toolsum "$stage/libexec/agentbus-tools/$bundle")
test "$sum" = "$want"
printf '%s\n' "$sum" > "$EVIDENCE/tools-bundle.sha256"

git clone --quiet --depth 1 --branch v0.6.11 https://github.com/StaysUp/agentbus-cockpit.git "$RUNNER_TEMP/upgrade-cockpit"
test "$(git -C "$RUNNER_TEMP/upgrade-cockpit" rev-parse HEAD)" = "$COCKPIT_SHA"
(cd "$RUNNER_TEMP/upgrade-cockpit"; npm ci --no-audit --no-fund; npm run build) > "$EVIDENCE/cockpit-build.log" 2>&1
(
  cd "$TARGET"
  sh tools/pack-cockpit.sh --from "$RUNNER_TEMP/upgrade-cockpit/dist"
  CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=$TARGET_VERSION -X main.commit=$TARGET_SHA" \
    -o "$stage/agentbus" ./cmd/agentbus
  cp LICENSE README.md THIRD_PARTY.md "$stage/"
  cp packaging/apparmor/agentbus "$stage/packaging/apparmor/agentbus"
  test -z "$(git status --porcelain)"
  git show -s --format='%H %T' > "$EVIDENCE/target-after-build.txt"
)
cmp "$EVIDENCE/target-before.txt" "$EVIDENCE/target-after-build.txt"
"$stage/agentbus" version | tee "$EVIDENCE/target-archive-version.txt"
grep -F "agentbus $TARGET_VERSION (commit $TARGET_SHA)" "$EVIDENCE/target-archive-version.txt"
sha256sum "$stage/agentbus" > "$EVIDENCE/target-binary.sha256"
target_archive="agentbus_${TARGET_VERSION}_linux_amd64.tar.gz"
tar -czf "$RELEASE/$target_archive" -C "$stage" \
  agentbus LICENSE README.md THIRD_PARTY.md packaging/apparmor/agentbus libexec/agentbus-tools
(cd "$RELEASE"; sha256sum "$target_archive" > checksums.txt)
cp "$RELEASE/checksums.txt" "$EVIDENCE/target-checksums.txt"
cp "$EVIDENCE/provenance.txt" "$RELEASE/package-provenance.txt"

# Separate installs retain both real bundles. No unpublished baseline artifact.
git show "$SOURCE_SHA:install.sh" > "$RUNNER_TEMP/upgrade-source-install.sh"
AGENTBUS_INSTALL_DIR="$RUNNER_TEMP/upgrade-from/bin" AGENTBUS_VERSION=0.6.11 \
  AGENTBUS_RELEASE_URL="file://$SOURCE" sh "$RUNNER_TEMP/upgrade-source-install.sh" > "$EVIDENCE/source-install.log" 2>&1
AGENTBUS_INSTALL_DIR="$RUNNER_TEMP/upgrade-to/bin" AGENTBUS_VERSION="$TARGET_VERSION" \
  AGENTBUS_RELEASE_URL="file://$RELEASE" sh "$TARGET/install.sh" > "$EVIDENCE/target-install.log" 2>&1
from="$RUNNER_TEMP/upgrade-from/bin/agentbus"
to="$RUNNER_TEMP/upgrade-to/bin/agentbus"
test "$(sha256sum "$from" | cut -d' ' -f1)" = "$(cut -d' ' -f1 "$EVIDENCE/source-binary.sha256")"
test "$(sha256sum "$to" | cut -d' ' -f1)" = "$(cut -d' ' -f1 "$EVIDENCE/target-binary.sha256")"
sha256sum "$from" "$to" > "$EVIDENCE/installed-binaries.sha256"
"$from" version | tee "$EVIDENCE/source-installed-version.txt"
"$to" version | tee "$EVIDENCE/target-installed-version.txt"

# Every case has its own Go process and scratch state. Capture failures and
# continue; the final classifier returns nonzero if any product case failed.
for history in upgrade fresh; do
  source_bin="$from"
  if [ "$history" = fresh ]; then source_bin="$to"; fi
  for case_name in no_update_control 211_update_before_apply 211_apply_before_update 248_aged_update_blobs; do
    python3 "$TOOLS/run_case.py" "$DRIVER" "$EVIDENCE" "$history" "$case_name" "$source_bin" "$to"
  done
done
sha256sum -c "$EVIDENCE/installed-binaries.sha256"
git -C "$DRIVER" diff --exit-code
test "$(git -C "$DRIVER" write-tree)" = "$DRIVER_TREE"
git -C "$DRIVER" write-tree > "$EVIDENCE/driver-after.tree"
test -z "$(git -C "$TARGET" status --porcelain)"
git -C "$TARGET" show -s --format='%H %T' > "$EVIDENCE/target-after-tests.txt"
cmp "$EVIDENCE/target-before.txt" "$EVIDENCE/target-after-tests.txt"
python3 "$TOOLS/results.py" "$EVIDENCE"
