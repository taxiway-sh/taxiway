#!/usr/bin/env bash
# tests/scripts/infra/workspace/test_reinitialize.sh - what taxiway start --force reports as lost.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../../../../infra/workspace/reinitialize.sh
source "$SCRIPT_DIR/../../../../infra/workspace/reinitialize.sh"

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com

pass=0
fail=0

# check <name> <repository> <expected text after the path, or empty for no line>
check() {
  local actual
  actual="$(grep -F -- "- $2: " <<<"$output" | sed 's/^.*: uncommitted/uncommitted/; s/^.*: could/could/' || true)"
  if [[ "$actual" == "$3" ]]; then
    echo "  PASS: $1"
    ((pass++)) || true
  else
    echo "  FAIL: $1: expected '$3', got '$actual'"
    ((fail++)) || true
  fi
}

commit() {
  git -C "$1" commit -q --allow-empty -m "$2"
}

tmp="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
dir="$tmp/hq"
source_repo="$tmp/source"
kept="$tmp/kept"
mkdir -p "$dir"

git init -q -b main "$source_repo"
commit "$source_repo" first

git clone -q "$source_repo" "$dir/clean"

git clone -q "$source_repo" "$dir/with space"
echo one > "$dir/with space/one"
mkdir "$dir/with space/new"
echo two > "$dir/with space/new/two"
echo three > "$dir/with space/new/three"
commit "$dir/with space" second

git clone -q "$source_repo" "$dir/stashed"
echo one > "$dir/stashed/one"
git -C "$dir/stashed" add one
git -C "$dir/stashed" stash -q

git clone -q "$source_repo" "$dir/detached"
git -C "$dir/detached" checkout -q --detach
commit "$dir/detached" second

git init -q "$dir/unborn"
echo one > "$dir/unborn/one"

mkdir -p "$dir/broken/.git"

# A clone kept outside the directory, with work of its own.
git clone -q "$source_repo" "$kept"
commit "$kept" second
echo one > "$kept/one"
git -C "$kept" add one
git -C "$kept" stash -q
git -C "$kept" worktree add -q -b clean-tree "$dir/kept-clean"
git -C "$kept" worktree add -q --detach "$dir/kept-detached"
commit "$dir/kept-detached" third
echo one > "$dir/kept-detached/one"

output="$(taxiway_unpushed_git_work "$dir")"

echo "=== work lost with an orchestrator directory ==="
check "clean and pushed repository" "$dir/clean" ""
check "every untracked file, in a path with spaces" "$dir/with space" "uncommitted files: 3, commits not pushed: 1, stashes: 0"
check "stash" "$dir/stashed" "uncommitted files: 0, commits not pushed: 0, stashes: 1"
check "detached HEAD" "$dir/detached" "uncommitted files: 0, commits not pushed: 1, stashes: 0"
check "repository without a commit" "$dir/unborn" "uncommitted files: 1, commits not pushed: 0, stashes: 0"
check "unreadable repository" "$dir/broken" "could not be checked"
check "clean worktree of a kept clone" "$dir/kept-clean" ""
check "worktree of a kept clone with work" "$dir/kept-detached" "uncommitted files: 1, commits not pushed: 1, stashes: 0"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
