#!/usr/bin/env bash
# tests/scripts/agents/test_claude_auth.sh - unit tests for the Claude Code auth script.
#
# Run: bash tests/scripts/agents/test_claude_auth.sh

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
AUTH_SH="$SCRIPT_DIR/../../../agents/claude-code/auth.sh"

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

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
cat > "$tmp/bin/claude" <<'EOS'
#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then
  echo "2.1.288 (Claude Code)"
  exit 0
fi
printf '%s\n' "${CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC:-unset}" > "$CLAUDE_LOG"
mkdir -p "$HOME/.claude"
printf '{}\n' > "$HOME/.claude/.credentials.json"
EOS
chmod +x "$tmp/bin/claude"

# _login <home> [VAR=value...] runs a first login and prints what Claude Code got.
_login() {
  local home="$tmp/$1"
  shift
  mkdir -p "$home"
  env -u CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC -u TAXIWAY_AUTH_MODE -u TAXIWAY_EXECUTION_MODE \
    HOME="$home" PATH="$tmp/bin:$PATH" CLAUDE_LOG="$home/claude.log" "$@" \
    bash "$AUTH_SH" >"$home/out.log" 2>&1 || { cat "$home/out.log" >&2; return 1; }
  cat "$home/claude.log"
}

echo "=== claude-code auth keeps Remote Control off, as start does ==="
_check "the login session has no nonessential traffic" "$(_login default)" "1"
_check "the login writes the credentials" "$(cat "$tmp/default/.claude/.credentials.json")" "{}"
_check "an explicit value is kept" "$(_login explicit CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=0)" "0"

echo "=== an existing credentials file is not presented as a valid login ==="
rm "$tmp/default/claude.log"
_check "an existing file opens no login" "$(_login default 2>/dev/null)" ""
_check "the output says that validity is not checked" \
  "$(grep -c "whether the login is still valid was not checked" "$tmp/default/out.log")" "1"
_check "the output says how to renew the login" \
  "$(grep -c "run /login in a Claude Code session of this lab" "$tmp/default/out.log")" "1"
_login default TAXIWAY_EXECUTION_MODE=plan TAXIWAY_PLAN_INSPECTION=available >/dev/null 2>&1 || true
_check "the dry run says that validity is not checked" \
  "$(grep -c "whether the login is still valid is not checked" "$tmp/default/out.log")" "1"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
