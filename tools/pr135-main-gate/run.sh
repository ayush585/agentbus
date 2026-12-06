#!/usr/bin/env bash
set -euo pipefail
variant=$1
commit=$2
tree=$3
evidence="$GITHUB_WORKSPACE/gate-evidence/$variant"
source="$RUNNER_TEMP/pr135-$variant"
mkdir -p "$evidence"
printf 'carrier=%s\nsource=%s\ntree=%s\nmain=f443e93c8f989b1d37082d973667706f7cccc8c2\npr135=7f2a4b0829933446aa4e17b34adc05bdb6210438\n' \
  "$(git rev-parse HEAD)" "$commit" "$tree" > "$evidence/provenance.txt"
git worktree add --detach "$source" "$commit"
test "$(git -C "$source" rev-parse HEAD)" = "$commit"
git -C "$source" show -s --format='%H %T %P' HEAD > "$evidence/commit.txt"
git -C "$source" write-tree > "$evidence/before.tree"
test "$(cat "$evidence/before.tree")" = "$tree"
git -C "$source" diff --exit-code
git -C "$source" diff --exit-code f443e93c8f989b1d37082d973667706f7cccc8c2 -- Makefile go.mod go.sum
if [ "$variant" = merged ]; then
  test "$(git -C "$source" show -s --format=%P HEAD)" = \
    "f443e93c8f989b1d37082d973667706f7cccc8c2 7f2a4b0829933446aa4e17b34adc05bdb6210438"
fi
uname -a > "$evidence/platform.txt"
go env GOVERSION GOOS GOARCH CGO_ENABLED | tee "$evidence/go-env.txt"
set +e
(cd "$source" && make gate) 2>&1 | tee "$evidence/make-gate.log"
statuses=("${PIPESTATUS[@]}")
set -e
printf '%s\n' "${statuses[0]}" > "$evidence/gate-exit.txt"
printf '%s\n' "${statuses[1]}" > "$evidence/tee-exit.txt"
git -C "$source" diff --exit-code
git -C "$source" write-tree > "$evidence/after.tree"
cmp "$evidence/before.tree" "$evidence/after.tree"
sha256sum "$evidence/make-gate.log" > "$evidence/make-gate.sha256"
if [ "${statuses[0]}" = 0 ]; then
  "$source/agentbus" version | tee "$evidence/built-version.txt"
fi
{
  printf '### PR 135 Linux gate: %s\n\n' "$variant"
  printf -- '- Commit: `%s`\n- Tree: `%s`\n- make gate exit: `%s`\n- tee exit: `%s`\n' \
    "$commit" "$tree" "${statuses[0]}" "${statuses[1]}"
} >> "$GITHUB_STEP_SUMMARY"
test "${statuses[1]}" = 0
exit "${statuses[0]}"
