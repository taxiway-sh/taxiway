#!/usr/bin/env bash
# Hints that lab scripts print name commands that exist and apply.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/tools" "$tmp/home"
status=0

# contains|lacks <case> <output> <text>
contains() {
  if [[ "$2" == *"$3"* ]]; then
    echo "  PASS: $1"
  else
    printf '  FAIL: %s\n        expected: %s\n        output: %s\n' "$1" "$3" "$2"
    status=1
  fi
}
lacks() {
  if [[ "$2" != *"$3"* ]]; then
    echo "  PASS: $1"
  else
    printf '  FAIL: %s\n        unexpected: %s\n        output: %s\n' "$1" "$3" "$2"
    status=1
  fi
}

# run <path-prefix> <script>: sets out and code.
run() {
  code=0
  out="$(env -u TAXIWAY_EXECUTION_MODE \
    HOME="$tmp/home" PATH="$1:/usr/bin:/bin" TAXIWAY_LAB=hint-lab bash "$ROOT/$2" 2>&1)" || code=$?
}
succeeds() {
  if [[ "$code" -eq 0 ]]; then
    echo "  PASS: $1"
  else
    printf '  FAIL: %s\n        exit code: %s\n        output: %s\n' "$1" "$code" "$out"
    status=1
  fi
}

fake() {
  printf '#!/bin/sh\n%s\n' "$2" >"$1"
  chmod +x "$1"
}

run "$tmp/bin" orchestrators/gastown/verify.sh
contains "a missing Gas Town tool names the install command of the lab" "$out" "taxiway install hint-lab"
if [[ "$code" -ne 0 ]]; then
  echo "  PASS: a missing Gas Town tool fails verify"
else
  echo "  FAIL: a missing Gas Town tool fails verify"
  status=1
fi

for tool in docker node npm python3 java git jq rg; do
  fake "$tmp/tools/$tool" 'echo fixture'
done
run "$tmp/tools" infra/commands/doctor.sh
succeeds "doctor passes with a complete toolchain"
contains "doctor reports a complete toolchain" "$out" "Lab toolchain is ready."
lacks "doctor does not advise the command that runs it" "$out" "taxiway doctor"

exit "$status"
