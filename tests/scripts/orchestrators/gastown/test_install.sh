#!/usr/bin/env bash
# tests/scripts/orchestrators/gastown/test_install.sh - release choice of the Gas Town
# installation. Only the functions that choose and call the installers are loaded, with
# stubbed installers: the script itself installs.

set -euo pipefail

INSTALL_SH="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../../../../orchestrators/gastown/install.sh"

pass=0
fail=0

_check() {
  if [[ "$2" == "$3" ]]; then
    echo "  PASS: $1"
    pass=$((pass + 1))
  else
    echo "  FAIL: $1"
    echo "        expected: $3"
    echo "        got:      $2"
    fail=$((fail + 1))
  fi
}

functions="$(awk '
  /^GASTOWN_NEWEST_KNOWN_REF=/ { print }
  /^(resolve_gastown_install_ref|beads_ref_for_gastown|resolve_latest_gastown_ref|resolve_beads_install_ref|install_gastown|install_beads)\(\) \{/ { on = 1 }
  on { print }
  /^}/ { on = 0 }
' "$INSTALL_SH")"

# _run <version setting> <latest upstream release> [beads-version] runs the two
# installation steps and prints what they log and install.
_run() (
  log() { printf '%s\n' "$*"; }
  resolve_latest_release_ref() { echo "$upstream"; }
  install_patched_gastown_121() { echo "installed: gastown v1.2.1"; }
  install_github_release_binary() { echo "installed: $2 $4"; }
  upstream="$2"
  export TAXIWAY_SET_VERSION="$1" TAXIWAY_SET_BEADS_VERSION="${3:-}"
  eval "$functions"
  resolve_gastown_install_ref
  install_gastown
  install_beads
)

# _installed <_run arguments>: "<Gas Town> <its release> <Beads> <its release>"
_installed() {
  _run "$@" 2>/dev/null | sed -n 's/^installed: //p' | xargs
}

echo "=== gastown release choice ==="
_check "latest, when Taxiway knows it" "$(_installed latest v1.2.1)" "gastown v1.2.1 beads v1.0.4"
_check "latest falls back to the newest known release" "$(_installed latest v9.0.0)" "gastown v1.2.1 beads v1.0.4"
[[ "$(_run latest v9.0.0 2>&1)" == *"v9.0.0 is newer"*"installing v1.2.1"* ]] && said=yes || said=no
_check "and says so" "$said" "yes"
_check "latest with its Beads release given" "$(_installed latest v9.0.0 1.9.0)" "gastown v9.0.0 beads v1.9.0"
_check "a known release asked for by name" "$(_installed 1.1.0 v9.0.0)" "gastown v1.1.0 beads v1.0.4"

status=0
out="$(_run 9.0.0 v9.0.0 2>&1)" || status=$?
_check "an unknown release asked for by name still fails" "$status $(grep -o 'no Beads compatibility mapping for Gas Town v9.0.0' <<<"$out" || true)" "1 no Beads compatibility mapping for Gas Town v9.0.0"

newest="$(sed -nE 's/^ *"[0-9.]+"\|"(v[0-9.]+)".*/\1/p' <<<"$functions" | sort -V | tail -n 1)"
constant="$(sed -nE 's/^GASTOWN_NEWEST_KNOWN_REF="(.*)"$/\1/p' <<<"$functions")"
_check "the newest known release is the newest of the table" "$constant" "${newest:-no table}"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
