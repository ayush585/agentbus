#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
BASE=2af2b56eecb68052a6544989c189bd77c61a2293
EXPECTED_TREE=9d8d6013f36f9a017e9be250a07a5f5059bf8b0c
EVIDENCE="$ROOT/gate-evidence"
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
sha256sum tools/turns-ahead-check/candidate.patch > "$EVIDENCE/patch.sha256"
source=$(mktemp -d)
printf '%s\n' "$source" > "$EVIDENCE/source-path.txt"
git clone -q --no-hardlinks "$ROOT" "$source"
git -C "$source" checkout -q --detach "$BASE"
git -C "$source" apply --index "$ROOT/tools/turns-ahead-check/candidate.patch"
git -C "$source" write-tree > "$EVIDENCE/tree-before.txt"
test "$(cat "$EVIDENCE/tree-before.txt")" = "$EXPECTED_TREE"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-before.diff"
git -C "$source" diff --cached --check
git -C "$source" diff --cached --stat > "$EVIDENCE/source-stat.txt"
git -C "$source" diff --exit-code "$BASE" -- Makefile > "$EVIDENCE/makefile.diff"
cp "$source/Makefile" "$EVIDENCE/Makefile"
(
  cd "$source"
  go mod download
) > "$EVIDENCE/modules.log" 2>&1
date -u +%FT%TZ > "$EVIDENCE/gate-started.txt"
set +e
(
  cd "$source"
  make gate
) 2>&1 | tee "$EVIDENCE/make-gate.log"
pipeline_status=("${PIPESTATUS[@]}")
gate_status=${pipeline_status[0]}
tee_status=${pipeline_status[1]}
set -e
date -u +%FT%TZ > "$EVIDENCE/gate-ended.txt"
printf '%s\n' "$gate_status" > "$EVIDENCE/gate-exit.txt"
printf '%s\n' "$tee_status" > "$EVIDENCE/log-exit.txt"
git -C "$source" write-tree > "$EVIDENCE/tree-after.txt"
git -C "$source" diff --exit-code > "$EVIDENCE/unstaged-after.diff"
cmp "$EVIDENCE/tree-before.txt" "$EVIDENCE/tree-after.txt"
if [ -f "$source/agentbus" ]; then
  "$source/agentbus" version > "$EVIDENCE/binary-version.txt"
  sha256sum "$source/agentbus" > "$EVIDENCE/binary.sha256"
  cp "$source/agentbus" "$EVIDENCE/agentbus"
else
  printf 'The gate did not produce the final agentbus binary.\n' > "$EVIDENCE/build-not-reached.txt"
fi
test "$tee_status" = 0
exit "$gate_status"
