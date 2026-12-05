#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
BASE=2af2b56eecb68052a6544989c189bd77c61a2293
EXPECTED_TREE=e906bdbbac6972bd3d9270d3230dcbe4575f8c8b
export GOTOOLCHAIN=local CGO_ENABLED=1
mkdir -p "$ROOT/evidence"
go mod download > "$ROOT/evidence/modules.log" 2>&1
for variant in main patched; do
  source=$(mktemp -d)
  git clone -q --no-hardlinks "$ROOT" "$source"
  git -C "$source" checkout -q --detach "$BASE"
  git -C "$source" apply --index "$ROOT/tools/turns-ahead-check/candidate.patch"
  test "$(git -C "$source" write-tree)" = "$EXPECTED_TREE"
  if [ "$variant" = main ]; then
    git -C "$source" restore --source="$BASE" --staged --worktree api/routes.go api/runs.go api/turnview.go
  fi
  mkdir -p "$ROOT/evidence/$variant"
  git -C "$source" write-tree > "$ROOT/evidence/$variant/tree.txt"
  git -C "$source" diff --check --cached
  (
    cd "$source"
    go version
    go test -race -tags integration -count=3 -timeout=10m -json -run '^TestXProcAheadUntilRunnerFinishAccepted$' ./cmd/agentbus
  ) > "$ROOT/evidence/$variant/test.jsonl" 2>&1 && code=0 || code=$?
  echo "$code" > "$ROOT/evidence/$variant/exit.txt"
  git -C "$source" diff --exit-code > "$ROOT/evidence/$variant/unstaged-after.diff"
  git -C "$source" write-tree > "$ROOT/evidence/$variant/tree-after.txt"
  cmp "$ROOT/evidence/$variant/tree.txt" "$ROOT/evidence/$variant/tree-after.txt"
  python3 "$ROOT/tools/turns-ahead-check/check.py" "$ROOT/evidence/$variant" "$variant"
  if [ "$variant" = patched ]; then
    (
      cd "$source"
      go vet ./api ./queue
      go vet -tags integration ./cmd/agentbus
      go test -race -count=1 ./api ./queue
      go build -o "$ROOT/evidence/agentbus" ./cmd/agentbus
      "$ROOT/evidence/agentbus" version
    ) > "$ROOT/evidence/patched/related.log" 2>&1
    git -C "$source" write-tree > "$ROOT/evidence/patched/tree-after.txt"
    git -C "$source" diff --exit-code > "$ROOT/evidence/patched/unstaged-after.diff"
    cmp "$ROOT/evidence/patched/tree.txt" "$ROOT/evidence/patched/tree-after.txt"
  fi
done
