#!/usr/bin/env bash
# Codex verification refuses a release that cannot list its bundled models, which the
# start phase needs.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/home"

# Answers like the real releases: 0.121.0 does not know the command, 0.122.0 does.
cat > "$tmp/bin/codex" <<'FAKE'
#!/usr/bin/env bash
case "$*" in
  --version) echo "codex-cli $FAKE_CODEX_VERSION" ;;
  --help) ;;
  "debug models --bundled")
    if [[ "$FAKE_CODEX_VERSION" == 0.121.0 ]]; then
      echo "error: unrecognized subcommand 'models'" >&2
      exit 2
    fi
    echo '{"models":[{"slug":"test-model"}]}'
    ;;
  *) echo "unexpected: codex $*" >&2; exit 97 ;;
esac
FAKE
chmod +x "$tmp/bin/codex"

failures=0
# check <name> <expected status: 0 or 1> <text...>: every text must be in the output.
check() {
  local name="$1" expected="$2" text ok=1
  shift 2
  [[ "$status" -eq "$expected" ]] || ok=0
  for text in "$@"; do
    [[ "$out" == *"$text"* ]] || ok=0
  done
  if [[ "$ok" -eq 1 ]]; then
    echo "  PASS: $name"
  else
    printf '  FAIL: %s\n        status: %s\n        output: %s\n' "$name" "$status" "$out"
    failures=$((failures + 1))
  fi
}

# verify <installed release> [VAR=value...]: sets out and status.
verify() {
  local version="$1"
  shift
  status=0
  out="$(env -u TAXIWAY_EXECUTION_MODE -u TAXIWAY_SET_CODEX_VERSION PATH="$tmp/bin:$PATH" HOME="$tmp/home" \
    TAXIWAY_LAB=pin-lab FAKE_CODEX_VERSION="$version" "$@" bash "$ROOT/agents/codex/verify.sh" 2>&1)" || status=$?
}

echo "=== Codex bundled models ==="

verify 0.121.0 TAXIWAY_SET_CODEX_VERSION=0.121.0
check "a pin without the command fails and says what to install" 1 \
  "unrecognized subcommand 'models'" \
  "Taxiway needs Codex 0.122.0 or later" \
  "taxiway install pin-lab --set codex-version=<0.122.0 or later>"

verify 0.121.0
check "an unpinned installation without the command fails too" 1 "Taxiway needs Codex 0.122.0 or later"

verify 0.122.0 TAXIWAY_SET_CODEX_VERSION=0.122.0
check "the first release with the command passes" 0 "Verify passed."

verify 0.160.0 TAXIWAY_SET_CODEX_VERSION=0.160.0
check "a later pin passes" 0 "Verify passed."

[[ "$failures" -eq 0 ]]
