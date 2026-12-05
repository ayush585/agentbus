#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
MODE=${1:?paired or gate required}
case "$MODE" in paired|gate) ;; *) exit 2 ;; esac
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
EXPECTED_TREE=$(cat tools/unrecorded-copy/tree.txt)
EVIDENCE="$ROOT/$MODE-evidence"
export GOTOOLCHAIN=local
mkdir -p "$EVIDENCE"
{
  date -u +%FT%TZ
  uname -a
  cat /etc/os-release
  go version
  go env GOOS GOARCH GOVERSION CGO_ENABLED GOFLAGS GOTOOLCHAIN
  git --version
} > "$EVIDENCE/environment.txt" 2>&1
git rev-parse HEAD > "$EVIDENCE/carrier.txt"
printf '%s\n' "$BASE" > "$EVIDENCE/base.txt"
(cd tools/unrecorded-copy; sha256sum -c SHA256SUMS)
source=$(mktemp -d)
git clone -q --no-hardlinks "$ROOT" "$source"
git -C "$source" checkout -q --detach "$BASE"
git -C "$source" apply --index "$ROOT/tools/unrecorded-copy/candidate.patch"
git -C "$source" write-tree > "$EVIDENCE/tree-before.txt"
test "$(cat "$EVIDENCE/tree-before.txt")" = "$EXPECTED_TREE"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-before.diff"
git -C "$source" diff --cached --check
git -C "$source" diff --cached --stat > "$EVIDENCE/source-stat.txt"
git -C "$source" diff --exit-code "$BASE" -- Makefile > "$EVIDENCE/makefile.diff"
date -u +%FT%TZ > "$EVIDENCE/started.txt"
status=0

if [ "$MODE" = paired ]; then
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
  baseline=$(mktemp -d)
  candidate=$(mktemp -d)
  (
    cd "$source"
    AGENTBUS_INSTALL_DIR="$baseline/bin" AGENTBUS_VERSION=0.6.11 \
      AGENTBUS_RELEASE_URL="file://$release" sh install.sh
  ) > "$EVIDENCE/published-install.log" 2>&1
  cat "$EVIDENCE/published-install.log"
  "$baseline/bin/agentbus" version | tee "$EVIDENCE/published-version.txt"
  grep -F 'agentbus 0.6.11 ' "$EVIDENCE/published-version.txt"
  grep -F "$BASE" "$EVIDENCE/published-version.txt"
  tar -xOf "$release/$archive" agentbus | sha256sum | cut -d' ' -f1 > "$EVIDENCE/archive-binary.sha256"
  test "$(sha256sum "$baseline/bin/agentbus" | cut -d' ' -f1)" = "$(cat "$EVIDENCE/archive-binary.sha256")"
  sha256sum "$baseline/bin/agentbus" > "$EVIDENCE/published-binary-before.sha256"
  # Keep the exact shipped tools bundle on both sides. Only the candidate
  # core binary changes; the test driver and fake agent are the same.
  git -C "$source" show "$BASE:wall/tools.lock" > "$EVIDENCE/published-tools.lock"
  cmp "$EVIDENCE/published-tools.lock" "$source/wall/tools.lock"
  bundle=$(awk '$1 == "bundle" { print $2 }' "$source/wall/tools.lock")
  want=$(awk '$1 == "linux_amd64" { print $2 }' "$source/wall/tools.lock")
  test -n "$bundle" && test -n "$want"
  test -d "$baseline/libexec/agentbus-tools/$bundle"
  installed_sum=$(cd "$source"; go run ./tools/toolsum "$baseline/libexec/agentbus-tools/$bundle")
  test "$installed_sum" = "$want"
  printf '%s\n' "$installed_sum" > "$EVIDENCE/published-bundle.sha256"
  cp -a "$baseline/." "$candidate/"
  candidate_sum=$(cd "$source"; go run ./tools/toolsum "$candidate/libexec/agentbus-tools/$bundle")
  test "$candidate_sum" = "$want"
  printf '%s\n' "$candidate_sum" > "$EVIDENCE/candidate-bundle.sha256"
  (
    cd "$source"
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=0.6.11-262-tree.${EXPECTED_TREE:0:12} -X main.commit=$BASE" \
      -o "$candidate/bin/agentbus" ./cmd/agentbus
  )
  "$candidate/bin/agentbus" version | tee "$EVIDENCE/candidate-version.txt"
  sha256sum "$baseline/bin/agentbus" "$candidate/bin/agentbus" > "$EVIDENCE/binaries.sha256"
  for variant in published candidate; do
    bin="$baseline/bin/agentbus"
    if [ "$variant" = candidate ]; then bin="$candidate/bin/agentbus"; fi
    set +e
    (
      cd "$source"
      AGENTBUS_UNRECORDED_BINARY="$bin" go test -race -tags integration -timeout 20m \
        -count=2 -json -run '^TestUnrecordedCopy' ./cmd/agentbus
    ) > "$EVIDENCE/$variant.jsonl" 2> "$EVIDENCE/$variant.stderr"
    result=$?
    set -e
    printf '%s\n' "$result" > "$EVIDENCE/$variant-exit.txt"
  done
  sha256sum -c "$EVIDENCE/published-binary-before.sha256"
  # Print complete original outputs even if classification finds a fixture
  # or product failure, so an auditor need not download an artifact.
  python3 "$ROOT/tools/unrecorded-copy/check.py" "$EVIDENCE" || status=$?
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
