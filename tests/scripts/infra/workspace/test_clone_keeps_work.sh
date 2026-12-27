#!/usr/bin/env bash
# tests/scripts/infra/workspace/test_clone_keeps_work.sh - the workspace phase on a
# clone that exists already, with real Git and a local origin.
#
# Run: bash tests/scripts/infra/workspace/test_clone_keeps_work.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LIB="${CLONE_SH:-$SCRIPT_DIR/../../../../infra/workspace/clone.sh}"

pass=0
fail=0

_check() { # _check <name> <got> <expected>
    if [[ "$2" == "$3" ]]; then
        echo "  PASS: $1"
        ((pass++)) || true
    else
        echo "  FAIL: $1"
        printf '        expected: %s\n        got:      %s\n' "$3" "$2"
        ((fail++)) || true
    fi
}

_check_says() { # _check_says <name> <text>: in the output of the last run
    if [[ "$OUT" == *"$2"* ]]; then
        _check "$1" yes yes
    else
        _check "$1" "$OUT" "a text with: $2"
    fi
}

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT
export HOME="$tmp_dir/home" GIT_CONFIG_NOSYSTEM=1
unset GIT_DIR GIT_WORK_TREE XDG_CONFIG_HOME
mkdir "$HOME"
git config --global user.name Test
git config --global user.email test@example.invalid
git config --global init.defaultBranch main
git config --global advice.detachedHead false
export GIT_EDITOR=true

ORIGIN="$tmp_dir/origin"
git init -q "$ORIGIN"
(
    cd "$ORIGIN"
    echo one >file && echo '*.env' >.gitignore && git add . && git commit -qm first && git tag v1
    git checkout -q -b topic && echo topic >file && git commit -qam topic
    git checkout -q main && echo two >file && git commit -qam second
    git checkout -q -b release && echo release >new.txt && echo release >local.env
    git add -f . && git commit -qm release && git checkout -q main
)
REPO="$tmp_dir/repo"

cat >"$tmp_dir/phase.sh" <<'EOF'
set -euo pipefail
source "$1"
workspace_clone
EOF

# A Git that cannot tell the state of the clone, for one case.
mkdir "$tmp_dir/bin"
cat >"$tmp_dir/bin/git" <<EOF
#!/usr/bin/env bash
[[ " \$* " != *" status "* ]] || exit 128
exec "$(command -v git)" "\$@"
EOF
chmod +x "$tmp_dir/bin/git"

_clone() { # _clone: a new clone, on main, which becomes the current directory
    cd "$tmp_dir"
    rm -rf "$REPO"
    git clone -q "$ORIGIN" "$REPO"
    cd "$REPO"
    PHASE_PATH="$PATH"
}

_run() { # _run <ref> [given]: the phase; OUT and STATUS are its result
    STATUS=0
    # The address only allows Git's file protocol: the clone's origin is used.
    # A script of its own, as the adapters have: `set -e` must be in force. The
    # address only allows Git's file protocol: the clone's origin is used.
    OUT="$(PATH="$PHASE_PATH" TAXIWAY_LAB=demo TAXIWAY_WORKSPACE_DIR="$REPO" \
        TAXIWAY_REPO_URL=file:///lab/git/repo.git TAXIWAY_REPO_REF="$1" TAXIWAY_REPO_REF_GIVEN="${2:+true}" \
        bash "$tmp_dir/phase.sh" "$LIB" 2>&1)" || STATUS=$?
}

_state() { # _state: what the user would find in the clone
    local file
    git symbolic-ref --quiet --short HEAD || echo detached
    git rev-parse HEAD
    git ls-files --stage
    git status --porcelain
    git diff
    for file in MERGE_HEAD CHERRY_PICK_HEAD REVERT_HEAD BISECT_LOG rebase-merge/onto rebase-apply/onto; do
        [[ ! -e ".git/$file" ]] || { echo "$file" && cat ".git/$file"; }
    done
    cat ./*.txt ./*.env 2>/dev/null || true
}

_make_merge() { git merge -q origin/topic >/dev/null 2>&1 || true; echo merged >file; git add file; }
_make_rebase() { git checkout -q topic && { git rebase -q origin/main >/dev/null 2>&1 || true; }; echo rebased >file; git add file; }
_make_cherry_pick() { git cherry-pick origin/topic >/dev/null 2>&1 || true; echo picked >file; git add file; }
_make_revert() {
    git tag -d v1 >/dev/null
    git revert --no-commit HEAD >/dev/null
    git rev-parse HEAD >.git/REVERT_HEAD
}
_make_bisect() { git bisect start HEAD v1 >/dev/null 2>&1; }
_make_unstaged() { git checkout -q -b mine && echo mine >>file; }
_make_staged() { git checkout -q -b mine && echo mine >>file && git add file; }
_make_detached_commit() { git checkout -q v1 && echo mine >mine.txt && git add . && git commit -qm mine; }
_make_own_branch_commit() { git checkout -q -b mine && echo mine >mine.txt && git add . && git commit -qm mine; }
# What Gas City 1.5.0 and Beads 1.3.1 leave in the clone of a lab.
_make_tool_files() {
    git checkout -q v1
    mkdir .beads && echo a >.beads/config.yaml && echo .dolt/ >>.gitignore
    git add . && git commit -qm "bd init: initialize beads issue tracking"
    echo b >.beads/config.yaml && echo '.beads/*' >>.gitignore
}
_make_deleted_pushed_branch() {
    _make_detached_commit
    git push -q origin HEAD:refs/heads/pushed
    git -C "$ORIGIN" branch -q -D pushed
}
_make_untracked_in_the_way() { echo mine >new.txt; }
_make_ignored_in_the_way() { echo mine >local.env; }

# <case>|<saved ref>|<another ref, given by the command>|<reason>
while IFS='|' read -r case saved given reason; do
    name="${case//_/ }"
    echo ""
    echo "=== $name ==="
    _clone
    "_make_$case"
    before="$(_state 2>&1 || true)"
    _run "$saved"
    _check "the saved ref changes nothing" "$(_state 2>&1 || true)" "$before"
    _check "the phase succeeds" "$STATUS" 0
    _check_says "one line says why" "$REPO was left as it is, not updated to $saved: $reason"
    _run "$given" given
    _check "a given ref changes nothing" "$(_state 2>&1 || true)" "$before"
    _check "the phase fails" "$STATUS" 1
    _check_says "an error says why" "$REPO was left as it is, not moved to $given: $reason"
    _check_says "the advice is another lab" "To work on $given, use another lab: taxiway up <new-lab>"
done <<'CASES'
merge|main|release|a merge is not finished in it
rebase|main|release|a rebase is not finished in it
cherry_pick|main|release|a cherry-pick is not finished in it
revert|main|release|a revert is not finished in it
bisect|main|release|a bisect is not finished in it
unstaged|main|release|it has changes that are not committed
staged|main|release|it has changes that are not committed
detached_commit|v1|release|it has commits that are not on origin
tool_files|v1|release|it has changes that are not committed
own_branch_commit|main|release|it has commits that are not on origin
deleted_pushed_branch|v1|release|it has commits that are not on origin
untracked_in_the_way|release|release|Git refused, as said above
ignored_in_the_way|release|release|Git refused, as said above
CASES

echo ""
echo "=== a clone without work ==="
_clone
echo three >"$ORIGIN/file" && git -C "$ORIGIN" commit -qam third
_run main
_check "follows its branch" "$STATUS $(git rev-parse HEAD)" "0 $(git -C "$ORIGIN" rev-parse main)"
_run release given
_check "moves to another branch" "$STATUS $(git symbolic-ref --short HEAD)" "0 release"
_check_says "names the branch it was on" "The clone was on main; it is now on release"
_run v1
_check "moves to a tag" "$STATUS $(git rev-parse HEAD)" "0 $(git rev-parse v1)"
_run "$(git rev-parse origin/topic)"
_check "moves to a commit" "$STATUS $(git rev-parse HEAD)" "0 $(git rev-parse origin/topic)"
git checkout -q -b team/mine origin/topic && echo mine >file && git commit -qam mine && git push -q origin team/mine
echo kept >untracked
_run main
_check "leaves a pushed branch for the saved ref" "$STATUS $(git symbolic-ref --short HEAD)" "0 main"
_check_says "names that branch" "The clone was on team/mine; it is now on main"
_check "keeps a file that is not in the way" "$(cat untracked)" kept
_run nowhere
_check "a saved ref that is gone changes nothing" "$STATUS $(git symbolic-ref --short HEAD)" "0 main"
_run nowhere given
_check "a given ref that does not exist fails" "$STATUS $(git symbolic-ref --short HEAD)" "1 main"

echo ""
echo "=== the given ref is the current one ==="
_clone
_make_unstaged
_run mine given
_check "work on it does not make the phase fail" "$STATUS" 0

echo ""
echo "=== a clone that Git cannot read ==="
for damage in status empty_head empty_branch no_git_files; do
    for given in "" given; do
        _clone
        case "$damage" in
            status) PHASE_PATH="$tmp_dir/bin:$PATH" ;;
            empty_head) : >.git/HEAD ;;
            empty_branch) : >.git/refs/heads/main ;;
            no_git_files) rm -rf .git && mkdir .git ;;
        esac
        before="$(cat ./* .git/HEAD 2>&1 || true)"
        _run release "$given"
        _check "$damage: the phase fails${given:+, ref given}" "$([[ "$STATUS" != 0 ]] && echo yes)" yes
        _check "$damage: nothing changes${given:+, ref given}" "$(cat ./* .git/HEAD 2>&1 || true)" "$before"
    done
done

echo ""
echo "=== a clone without a commit ==="
for given in "" given; do
    _clone
    rm -rf ./* ./.git* && git init -q . && git remote add origin "$ORIGIN"
    _run main "$given"
    _check "gets the files${given:+, ref given}" "$STATUS $(cat file)" "0 $(cat "$ORIGIN/file")"
    rm -rf ./* ./.git* && git init -q . && git remote add origin "$ORIGIN"
    _run nowhere "$given"
    _check "fails when the ref does not exist${given:+, ref given}" "$([[ "$STATUS" != 0 ]] && echo yes)" yes
done

echo ""
echo "=== remotes ==="
_clone
git remote add missing "$tmp_dir/missing"
git init -q "$tmp_dir/other" && git -C "$tmp_dir/other" commit -q --allow-empty -m other
git remote add other "$tmp_dir/other"
_run release
_check "another remote that does not answer does not stop the phase" "$STATUS $(git symbolic-ref --short HEAD)" "0 release"
_check_says "a line says so" "WARN: a remote of $REPO other than origin could not be fetched"
_check "the remotes that answer are refreshed" "$(git rev-parse other/main)" "$(git -C "$tmp_dir/other" rev-parse main)"
git remote remove origin
_run main
_check "a clone without origin is not an error" "$STATUS" 0
_check_says "says that origin is missing" "has no remote named origin; it cannot be updated from its source"
_clone
mv "$ORIGIN" "$ORIGIN.away"
_run main
_check "an origin that does not answer fails" "$STATUS" 1

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
