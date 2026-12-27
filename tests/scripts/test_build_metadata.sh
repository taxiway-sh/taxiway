#!/usr/bin/env bash
# The version, commit and date that make build embeds, for each state of a checkout.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# Neither the user's Git configuration nor a Git hook's environment applies here.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.test
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.test
export GIT_CEILING_DIRECTORIES="$tmp"

fail() {
  echo "  FAIL: $1"
  shift
  printf '        %s\n' "$@"
  exit 1
}

# expect_flags <case> <version>, in the current directory.
expect_flags() {
  local flags commit
  flags="$(bash scripts/build-ldflags.sh)"
  commit="$(git rev-parse --verify --quiet HEAD 2>/dev/null)" || commit=unknown
  [[ " $flags " == *".Version=$2 "* ]] || fail "$1" "expected version: $2" "flags: $flags"
  [[ " $flags " == *".Commit=$commit "* ]] || fail "$1" "expected commit: $commit" "flags: $flags"
  [[ "$flags" =~ \.BuildDate=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] || fail "$1" "no UTC build date" "flags: $flags"
  echo "  PASS: $1"
}

# A module of the same name, so that the real Makefile and script build it.
mkdir -p "$tmp/repo/scripts" "$tmp/repo/internal/cli" "$tmp/repo/cmd/taxiway"
cd "$tmp/repo"
cp "$ROOT/Makefile" .
cp "$ROOT/scripts/build-ldflags.sh" scripts/
printf '/taxiway\n' > .gitignore
printf 'module github.com/taxiway-sh/taxiway\n\ngo 1.21\n' > go.mod
printf 'package cli\n\nvar Version, Commit, BuildDate string\n' > internal/cli/cli.go
cat > cmd/taxiway/main.go <<'GO'
package main

import (
	"fmt"

	"github.com/taxiway-sh/taxiway/internal/cli"
)

func main() { fmt.Println(cli.Version, cli.Commit, cli.BuildDate) }
GO

echo "=== flags ==="
expect_flags "outside Git" dev
git init -q
# A user's setting that hides new files must not hide them from the version.
git config status.showUntrackedFiles no
git add .
git commit -qm one
expect_flags "no release tag" dev
echo change > file
expect_flags "no release tag, with changes" dev+dirty
git add file
git commit -qm two

git tag v0.2.0
expect_flags "on the tag" 0.2.0
echo change > new-file
expect_flags "on the tag, with a new file" 0.2.0+0.dirty
git add new-file
git commit -qm three
git commit -q --allow-empty -m four
git commit -q --allow-empty -m five
expect_flags "three commits after the tag" 0.2.0+3
echo other > file
expect_flags "three commits after the tag, with an edit" 0.2.0+3.dirty
git checkout -q file

git tag unrelated
expect_flags "a tag that is not a release does not count" 0.2.0+3

mkdir archive
flags="$(cd archive && bash ../scripts/build-ldflags.sh)"
[[ " $flags " == *".Version=dev "* && " $flags " == *".Commit=unknown "* ]] || fail "a source archive inside another repository" "flags: $flags"
echo "  PASS: a source archive inside another repository"

echo "=== variables ==="
# The linker ignores a flag that names no variable.
for name in Version Commit BuildDate; do
  grep -Eq "^[[:space:]]+$name[[:space:]]+= \"" "$ROOT/internal/cli/root.go" || fail "root.go declares $name"
done
echo "  PASS: root.go declares the variables that the flags name"

echo "=== make build ==="
make build >/dev/null
built="$(./taxiway)"
[[ "$built" == "0.2.0+3 $(git rev-parse HEAD) "* ]] || fail "make build embeds the metadata" "output: $built"
echo "  PASS: make build embeds the metadata"

echo other > file
git commit -qam six
[[ "$(./taxiway)" == "$built" ]] || fail "a commit leaves an existing binary unchanged" "output: $(./taxiway)"
echo "  PASS: a commit leaves an existing binary unchanged"

make build >/dev/null
[[ "$(./taxiway)" == "0.2.0+4 $(git rev-parse HEAD) "* ]] || fail "a new build takes the new state" "output: $(./taxiway)"
echo "  PASS: a new build takes the new state"

git tag v0.3.0-rc.1
expect_flags "a prerelease tag" 0.3.0-rc.1
