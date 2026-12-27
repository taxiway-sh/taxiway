#!/usr/bin/env bash
# Print, as a JSON list, the orchestrators whose E2E scenarios a change needs:
# those that receive one of the changed files in a lab, or use it to manage one.
# Reads the changed paths from standard input, one per line.
# Usage: git diff --name-only <base> <head> | scripts/select-e2e.sh
#        scripts/select-e2e.sh --all
set -euo pipefail
cd "${TAXIWAY_SELECT_ROOT:-$(dirname "${BASH_SOURCE[0]}")/..}"

every_orchestrator() {
  local manifest
  for manifest in orchestrators/*/manifest.yaml; do
    basename "$(dirname "$manifest")"
  done
}

# The orchestrators whose manifest lists this agent.
users_of_agent() {
  local name
  for name in $(every_orchestrator); do
    if awk -v agent="$1" '
      /^agents:/ { listed = 1; next }
      /^[^ #-]/ { listed = 0 }
      listed && $1 == "-" && $2 == agent { found = 1 }
      END { exit !found }
    ' "orchestrators/$name/manifest.yaml"; then
      echo "$name"
    fi
  done
}

for_path() {
  local name
  case "$1" in
    orchestrators/*/*)
      name="${1#orchestrators/}"
      name="${name%%/*}"
      # The files of a removed adapter can be used by another one.
      if [ -f "orchestrators/$name/manifest.yaml" ]; then echo "$name"; else every_orchestrator; fi
      ;;
    agents/*/*)
      name="${1#agents/}"
      name="${name%%/*}"
      if [ -f "agents/$name/manifest.yaml" ]; then users_of_agent "$name"; else every_orchestrator; fi
      ;;
    # The scenarios themselves, and how they run.
    internal/cli/*e2e*_test.go | Makefile | .github/workflows/e2e.yml | scripts/select-e2e.sh)
      every_orchestrator
      ;;
    # Other Go tests, and the tool that prepares model catalog updates.
    internal/*_test.go | cmd/*_test.go | internal/modelupdate/* | cmd/model-catalog-update/*) ;;
    # The CLI has no reliable border between what reaches a lab and the rest.
    orchestrators/* | agents/* | infra/* | internal/* | cmd/* | go.mod | go.sum)
      every_orchestrator
      ;;
  esac
}

if [ "${1:-}" = --all ]; then
  selected="$(every_orchestrator)"
else
  selected="$(while IFS= read -r path || [ -n "$path" ]; do for_path "$path"; done)"
fi
printf '%s\n' "$selected" | sort -u |
  awk 'NF { list = list (list == "" ? "" : ",") "\"" $1 "\"" } END { print "[" list "]" }'
