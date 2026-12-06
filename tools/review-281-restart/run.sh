#!/usr/bin/env bash
set -euo pipefail

variant=${1:?source variant required}
case "$variant" in main|pr281) ;; *) exit 2 ;; esac
carrier=${GITHUB_WORKSPACE:?}
work=${RUNNER_TEMP:?}/review-281-source
out=$RUNNER_TEMP/review-281-evidence
tools=$carrier/tools/review-281-restart
test ! -e "$work"
test ! -e "$out"
mkdir "$out"

git -C "$carrier" rev-parse HEAD > "$out/carrier.commit"
git -C "$carrier" rev-parse 'HEAD^{tree}' > "$out/carrier.tree"
git -C "$carrier" status --porcelain --untracked-files=all > "$out/carrier-before.status"
test ! -s "$out/carrier-before.status"
(cd "$carrier" && sha256sum --check tools/review-281-restart/SHA256SUMS) > "$out/carrier-hashes.log"
cp "$tools/PINS.json" "$out/PINS.json"
read -r commit source_tree test_tree fixture_sha < <(
  python3 -I - "$tools/PINS.json" "$variant" <<'PY'
import json, sys
p = json.load(open(sys.argv[1], encoding="utf-8"))
v = p["variants"][sys.argv[2]]
print(v["commit"], v["source_tree"], v["test_tree"], p["fixture_sha256"])
PY
)
if ! git -C "$carrier" cat-file -e "$commit^{commit}" 2>/dev/null; then
  git -C "$carrier" fetch --no-tags https://github.com/StaysUp/agentbus.git "$commit" > "$out/source-fetch.log" 2>&1
fi
git -C "$carrier" worktree add --detach "$work" "$commit" > "$out/worktree.log" 2>&1
test "$(git -C "$work" rev-parse HEAD)" = "$commit"
test "$(git -C "$work" rev-parse 'HEAD^{tree}')" = "$source_tree"
test -z "$(git -C "$work" status --porcelain --untracked-files=all)"
git -C "$work" diff --exit-code f443e93c8f989b1d37082d973667706f7cccc8c2 "$commit" -- Makefile > "$out/unchanged-makefile.diff"
git -C "$work" rev-parse HEAD > "$out/source.commit"
git -C "$work" rev-parse 'HEAD^{tree}' > "$out/source.tree"
cp "$tools/retry_restart_review_test.go.txt" "$work/jobs/retry_restart_review_test.go"
sha256sum "$work/jobs/retry_restart_review_test.go" > "$out/fixture-before.sha256"
test "$(cut -d' ' -f1 "$out/fixture-before.sha256")" = "$fixture_sha"
git -C "$work" add jobs/retry_restart_review_test.go
test "$(git -C "$work" write-tree)" = "$test_tree"
git -C "$work" write-tree > "$out/test-before.tree"
git -C "$work" diff --cached --binary > "$out/fixture.patch"
git -C "$work" status --porcelain --untracked-files=all > "$out/source-before.status"
go version > "$out/go-version.txt"
go env GOOS GOARCH CGO_ENABLED > "$out/go-platform.txt"
printf '%s\n' "$variant" > "$out/variant.txt"
printf '%s\n' 'go test -json -race -count=3 -timeout=5m -run ^TestQueuedContinueSupersededSurvivesRestart$ ./jobs' > "$out/command.txt"

set +e
(cd "$work" && go test -json -race -count=3 -timeout=5m -run '^TestQueuedContinueSupersededSurvivesRestart$' ./jobs) 2>&1 | tee "$out/test.jsonl"
statuses=("${PIPESTATUS[@]}")
set -e
printf '%s\n' "${statuses[0]}" > "$out/go.exit"
printf '%s\n' "${statuses[1]}" > "$out/tee.exit"

# These checks run after both an expected red baseline and a passing PR.
# A killed/timed-out step has no successful guard receipt and is not evidence.
set +e
(
  set -e
  git -C "$work" rev-parse HEAD > "$out/source-after.commit"
  git -C "$work" rev-parse 'HEAD^{tree}' > "$out/source-after.tree"
  git -C "$work" write-tree > "$out/test-after.tree"
  git -C "$work" status --porcelain --untracked-files=all > "$out/source-after.status"
  test "$(cat "$out/source-after.commit")" = "$commit"
  test "$(cat "$out/source-after.tree")" = "$source_tree"
  test "$(cat "$out/test-after.tree")" = "$test_tree"
  sha256sum "$work/jobs/retry_restart_review_test.go" > "$out/fixture-after.sha256"
  test "$(cut -d' ' -f1 "$out/fixture-after.sha256")" = "$fixture_sha"
  git -C "$work" diff --exit-code
  test -z "$(git -C "$work" ls-files --others --exclude-standard)"
  cmp "$out/source-before.status" "$out/source-after.status"
  git -C "$carrier" status --porcelain --untracked-files=all > "$out/carrier-after.status"
  test ! -s "$out/carrier-after.status"
  (cd "$carrier" && sha256sum --check tools/review-281-restart/SHA256SUMS)
) > "$out/source-guards.log" 2>&1
guard_exit=$?
printf '%s\n' "$guard_exit" > "$out/source-guards.exit"
python3 -I "$tools/classify.py" "$out" "$variant"
classification_exit=$?
printf '%s\n' "$classification_exit" > "$out/classification.exit"
set -e
test "$guard_exit" = 0
test "$classification_exit" = 0
test "${statuses[1]}" = 0
# An expected baseline failure stays red. The receipt explains the failure;
# it does not replace the process result or claim that main passed.
exit "${statuses[0]}"
