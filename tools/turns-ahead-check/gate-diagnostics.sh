#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
BASE=2af2b56eecb68052a6544989c189bd77c61a2293
EXPECTED_TREE=e906bdbbac6972bd3d9270d3230dcbe4575f8c8b
export GOTOOLCHAIN=local
mkdir -p "$ROOT/diagnostic-evidence"
git rev-parse HEAD > "$ROOT/diagnostic-evidence/carrier.txt"
sha256sum tools/turns-ahead-check/candidate.patch > "$ROOT/diagnostic-evidence/patch.sha256"
{
  uname -a
  cat /etc/os-release
  printf 'ImageOS=%s\nImageVersion=%s\n' "${ImageOS:-}" "${ImageVersion:-}"
  go version
  go env CGO_ENABLED
} > "$ROOT/diagnostic-evidence/environment.txt"
go mod download > "$ROOT/diagnostic-evidence/modules.log" 2>&1
for variant in main candidate; do
  source=$(mktemp -d)
  git clone -q --no-hardlinks "$ROOT" "$source"
  git -C "$source" checkout -q --detach "$BASE"
  git -C "$source" apply --index "$ROOT/tools/turns-ahead-check/candidate.patch"
  test "$(git -C "$source" write-tree)" = "$EXPECTED_TREE"
  if [ "$variant" = main ]; then
    git -C "$source" restore --source="$BASE" --staged --worktree api/routes.go api/runs.go api/turnview.go
    test "$(git -C "$source" write-tree)" = 13d51653c76c387ed62bef91415d1feda57cc2ac
  fi
  out="$ROOT/diagnostic-evidence/$variant"
  mkdir -p "$out"
  git -C "$source" write-tree > "$out/tree-before.txt"
  git -C "$source" diff --exit-code > "$out/unstaged-before.diff"
  (
    cd "$source"
    go test -race -tags integration -count=3 -timeout=12m -json \
      -run '^(TestRunWithSessionRunsNextTurnInSameSession|TestRunWithSessionOneTurnAtATime|TestAgentbusIsTheWallsStarter)$' ./cmd/agentbus
  ) > "$out/test.jsonl" 2>&1 && status=0 || status=$?
  printf '%s\n' "$status" > "$out/exit.txt"
  git -C "$source" write-tree > "$out/tree-after.txt"
  git -C "$source" diff --exit-code > "$out/unstaged-after.diff"
  cmp "$out/tree-before.txt" "$out/tree-after.txt"
  python3 "$ROOT/tools/turns-ahead-check/summarize-diagnostics.py" "$out"
done
