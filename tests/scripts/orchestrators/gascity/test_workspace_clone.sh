#!/usr/bin/env bash
# tests/scripts/orchestrators/gascity/test_workspace_clone.sh - the Gas City workspace
# phase on a clone that exists already, with real Git and a fake gc.
#
# Run: bash tests/scripts/orchestrators/gascity/test_workspace_clone.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORKSPACE_SH="${WORKSPACE_SH:-$SCRIPT_DIR/../../../../orchestrators/gascity/workspace.sh}"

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

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home" GIT_CONFIG_NOSYSTEM=1
unset GIT_DIR GIT_WORK_TREE XDG_CONFIG_HOME
mkdir -p "$HOME" "$tmp/bin" "$tmp/city"
touch "$tmp/city/city.toml"
git config --global user.name Test
git config --global user.email test@example.invalid
git config --global init.defaultBranch main

# The rig is registered already.
REPO="$tmp/repo"
printf '#!/bin/sh\necho %q\n' "{\"rigs\":[{\"name\":\"repo\",\"path\":\"$REPO\"}]}" >"$tmp/bin/gc"
printf '#!/bin/sh\nshift\nexec "$@"\n' >"$tmp/bin/timeout"
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH"

_origin() { # _origin <printf format of .gitignore>: a new origin and its clone
    cd "$tmp"
    rm -rf "$REPO" "$tmp/origin"
    git init -q origin
    (
        cd origin
        # shellcheck disable=SC2059
        printf "$1" >.gitignore
        echo one >file && git add . && git commit -qm first
        git checkout -q -b release && echo release >file && git commit -qam release
        git checkout -q main
    )
    git clone -q origin "$REPO"
    cd "$REPO"
}

_run() { # _run <ref> [given]
    STATUS=0
    OUT="$(TAXIWAY_LAB=demo TAXIWAY_CITY_DIR="$tmp/city" TAXIWAY_WORKSPACE_DIR="$REPO" \
        TAXIWAY_REPO_URL=file:///lab/git/repo.git TAXIWAY_REPO_REF="$1" TAXIWAY_REPO_REF_GIVEN="${2:+true}" \
        bash "$WORKSPACE_SH" 2>&1)" || STATUS=$?
}

SECTION='# Gas City\n.beads/*\n!.beads/identity.toml\n'

echo "=== the lines of gc rig add are not work ==="
while IFS='|' read -r name committed appended; do
    _origin "$committed"
    # shellcheck disable=SC2059
    printf "$appended" >>.gitignore
    edited="$(cat .gitignore)"
    _run release given
    _check "$name: the clone moves" "$STATUS $(git symbolic-ref --short HEAD) $(cat file)" "0 release release"
    _check "$name: the lines stay" "$(cat .gitignore)" "$edited"
    echo two >"$tmp/origin/file" && git -C "$tmp/origin" commit -qam second
    _run main
    _check "$name: the clone follows a saved ref" "$STATUS $(cat file)" "0 two"
done <<CASES
newline at the end|*.log\n|\n$SECTION
no newline at the end|*.log|\n\n$SECTION
blank line at the end|*.log\n\n|$SECTION
empty file||$SECTION
one line there already|.beads/*\n|\n# Gas City\n!.beads/identity.toml\n
CASES

echo ""
echo "=== any other change is work ==="
_user_line_after() { printf '\n%bmine\n' "$SECTION" >>.gitignore; }
_user_line_before() { printf 'mine\n\n%b' "$SECTION" >>.gitignore; }
_user_removal() { printf '\n%b' "$SECTION" >.gitignore; }
_user_line_alone() { echo mine >>.gitignore; }
_one_line_missing() { printf '\n# Gas City\n.beads/*\n' >>.gitignore; }
_other_file() { printf '\n%b' "$SECTION" >>.gitignore && echo mine >>file; }
_staged() { printf '\n%b' "$SECTION" >>.gitignore && git add .gitignore; }
_mode() { printf '\n%b' "$SECTION" >>.gitignore && chmod +x .gitignore; }
_own_commit() { printf '\n%b' "$SECTION" >>.gitignore && echo mine >mine.txt && git add mine.txt && git commit -qm mine; }
for change in user_line_after user_line_before user_removal user_line_alone one_line_missing other_file staged mode own_commit; do
    _origin '*.log\n'
    "_$change"
    before="$(git rev-parse HEAD; git status --porcelain; git diff HEAD)"
    _run release given
    _check "${change//_/ }: refused" "$STATUS $(grep -c 'was left as it is, not moved to release' <<<"$OUT")" "1 1"
    _check "${change//_/ }: kept" "$(git rev-parse HEAD; git status --porcelain; git diff HEAD)" "$before"
done

echo ""
echo "=== the ref has another .gitignore ==="
_origin '*.log\n'
(cd "$tmp/origin" && git checkout -q release && echo other >.gitignore && git commit -qam ignore && git checkout -q main)
printf '\n%b' "$SECTION" >>.gitignore
before="$(git rev-parse HEAD; git diff HEAD)"
_run release given
_check "Git refuses, and nothing changes" "$STATUS $(git rev-parse HEAD; git diff HEAD)" "1 $before"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
