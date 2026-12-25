#!/usr/bin/env bash
# tests/scripts/orchestrators/gastown/test_install.sh - release choice of the Gas Town
# installation. Only the functions that choose are loaded: the script itself installs.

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
  /^(beads_ref_for_gastown|resolve_latest_gastown_ref|resolve_beads_install_ref)\(\) \{/ { on = 1 }
  on { print }
  /^}/ { on = 0 }
' "$INSTALL_SH")"

# _latest <latest upstream release> [beads-version]: "<Gas Town ref> <Beads ref>"
_latest() (
  log() { printf '%s\n' "$*"; }
  resolve_latest_release_ref() { echo "$upstream"; }
  upstream="$1"
  export TAXIWAY_SET_BEADS_VERSION="${2:-}"
  eval "$functions"
  GASTOWN_INSTALL_REF="$(resolve_latest_gastown_ref)"
  resolve_beads_install_ref
  echo "$GASTOWN_INSTALL_REF $BEADS_INSTALL_REF"
)

echo "=== gastown release choice ==="
_check "latest, when Taxiway knows it" "$(_latest v1.2.1 2>&1)" "v1.2.1 v1.0.4"
_check "latest falls back to the newest known release" "$(_latest v9.0.0 2>/dev/null)" "v1.2.1 v1.0.4"
[[ "$(_latest v9.0.0 2>&1)" == *"v9.0.0 is newer"*"installing v1.2.1"* ]] && said=yes || said=no
_check "and says so" "$said" "yes"
_check "latest with its Beads release given" "$(_latest v9.0.0 1.9.0 2>&1)" "v9.0.0 v1.9.0"

status=0
out="$(eval "$functions"; GASTOWN_INSTALL_REF=v9.0.0; resolve_beads_install_ref 2>&1)" || status=$?
_check "an unknown release asked for by name still fails" "$status ${out%%;*}" "1 no Beads compatibility mapping for Gas Town v9.0.0"

known="$(eval "$functions"; beads_ref_for_gastown "$GASTOWN_NEWEST_KNOWN_REF" || echo missing)"
_check "the newest known release is in the table" "$known" "v1.0.4"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
