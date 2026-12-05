#!/usr/bin/env bash
set -euo pipefail
ROOT=$(pwd)
BASE=f443e93c8f989b1d37082d973667706f7cccc8c2
EXPECTED_TREE=b17e471fb7d4aa34351a1c4f99ff3e0c1e69409b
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
    test "$(git -C "$source" write-tree)" = fb1f4cd6fbefad36f446bce17c0dc015615e9084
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

done
