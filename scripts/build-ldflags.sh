#!/usr/bin/env bash
# Print the linker flags that embed the state of this checkout in a local build:
# version (tag, distance and dirty marker), commit and build date.
# Releases get theirs from .goreleaser.yaml.

set -euo pipefail

pkg=github.com/taxiway-sh/taxiway/internal/cli
version=dev

if commit="$(git rev-parse --verify --quiet HEAD 2>/dev/null)"; then
  # Unlike git describe --dirty, git status also reports new files.
  changes="$(git status --porcelain)"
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
else
  commit=unknown
fi

printf -- '-X %s.Version=%s -X %s.Commit=%s -X %s.BuildDate=%s\n' \
  "$pkg" "$version" "$pkg" "$commit" "$pkg" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
