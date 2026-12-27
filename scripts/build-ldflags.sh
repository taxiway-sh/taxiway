#!/usr/bin/env bash
# Print the linker flags that embed the state of this checkout in a local build:
# version (tag, distance and dirty marker), commit and build date.
# Releases get theirs from .goreleaser.yaml.

set -euo pipefail

pkg=github.com/taxiway-sh/taxiway/internal/cli
version=dev
commit=unknown

# An empty prefix means the root of a checkout. A source archive unpacked inside
# another repository has a prefix, and must not take that repository's commit.
if prefix="$(git rev-parse --show-prefix 2>/dev/null)" && [[ -z "$prefix" ]] &&
  head="$(git rev-parse --verify --quiet HEAD)"; then
  commit="$head"
  # Unlike git describe --dirty, git status also reports new files, here
  # whatever the user's Git configuration says.
  changes="$(git status --porcelain --untracked-files=normal)"
  if described="$(git describe --tags --long --match 'v[0-9]*' 2>/dev/null)" &&
    [[ "$described" =~ ^v(.+)-([0-9]+)-g[0-9a-f]+$ ]]; then
    version="${BASH_REMATCH[1]}"
    distance="${BASH_REMATCH[2]}"
    if [[ "$distance" != 0 || -n "$changes" ]]; then
      version+="+$distance"
      [[ -z "$changes" ]] || version+=".dirty"
    fi
  elif [[ -n "$changes" ]]; then
    # No release tag, as in a shallow clone: name no release.
    version="dev+dirty"
  fi
fi

printf -- '-X %s.Version=%s -X %s.Commit=%s -X %s.BuildDate=%s\n' \
  "$pkg" "$version" "$pkg" "$commit" "$pkg" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
