#!/usr/bin/env bash
# The verify and doctor scripts of Gas Town and Gas City print their phase events,
# and run without the event helper. The native tools are stand-ins.

set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/home" "$tmp/work"
touch "$tmp/work/city.toml"
export DOCTOR_LOG="$tmp/doctor.log"

for tool in gt gc bd dolt sqlite3 tmux lsof flock jq; do
  cat > "$tmp/bin/$tool" <<'FAKE'
#!/usr/bin/env bash
if [[ "${1:-}" == doctor ]]; then
  echo "$(basename "$0") $*" >> "$DOCTOR_LOG"
  exit "${DOCTOR_STATUS:-0}"
fi
echo "$(basename "$0") 1.0.0"
FAKE
  chmod +x "$tmp/bin/$tool"
done

# The same scripts, in a tree where infra/trace/events.sh is missing.
mkdir -p "$tmp/bare/infra/commands" "$tmp/bare/orchestrators"
cp "$REPO/infra/commands/steps.sh" "$tmp/bare/infra/commands/"
cp -R "$REPO/orchestrators/gastown" "$REPO/orchestrators/gascity" "$tmp/bare/orchestrators/"

failures=0
check() {
  if [[ "$2" == "$3" ]]; then
    echo "  PASS: $1"
  else
    printf '  FAIL: %s\n        expected: %s\n        got: %s\n        output: %s\n' "$1" "$3" "$2" "$out"
    failures=$((failures + 1))
  fi
}

# run <root> <script> [VAR=value...]: sets out, status, events and doctor.
run() {
  local root="$1" script="$2"
  shift 2
  : > "$DOCTOR_LOG"
  status=0
  out="$(env -u TAXIWAY_EXECUTION_MODE -u TAXIWAY_DOCTOR_FIX PATH="$tmp/bin:$PATH" HOME="$tmp/home" \
    TAXIWAY_HQ_DIR="$tmp/work" TAXIWAY_CITY_DIR="$tmp/work" "$@" \
    bash "$root/orchestrators/$script.sh" 2>&1)" || status=$?
  events="$(sed -nE 's/^LAB_AGENT_EVENT .*"phase":"([a-z]+)".*/\1/p' <<<"$out" | xargs)"
  doctor="$(cat "$DOCTOR_LOG")"
}

for orch in gastown gascity; do
  case "$orch" in
    gastown) tool=gt ;;
    gascity) tool=gc ;;
  esac
  echo "=== $orch ==="

  run "$REPO" "$orch/verify"
  check "verify succeeds" "$status" 0
  check "verify prints its events" "$events" "start done"

  run "$REPO" "$orch/doctor"
  check "doctor succeeds" "$status" 0
  check "doctor prints its events around those of verify" "$events" "start start done done"
  check "doctor runs the native diagnosis" "$doctor" "$tool doctor"

  run "$REPO" "$orch/doctor" TAXIWAY_DOCTOR_FIX=true
  check "doctor --fix runs the native repair only" "$doctor" "$tool doctor --fix"

  for fix in false true; do
    run "$REPO" "$orch/doctor" DOCTOR_STATUS=3 TAXIWAY_DOCTOR_FIX="$fix"
    check "a failed diagnosis keeps its exit status (fix: $fix)" "$status" 3
    check "a failed diagnosis is not done (fix: $fix)" "$events" "start start done"
  done

  run "$REPO" "$orch/verify" TAXIWAY_EXECUTION_MODE=plan
  check "a dry run of verify prints no event" "$events" ""

  for script in verify doctor; do
    run "$tmp/bare" "$orch/$script"
    check "$script succeeds without events.sh" "$status" 0
    check "$script prints no event without events.sh" "$events" ""
  done
done

[[ "$failures" -eq 0 ]]
