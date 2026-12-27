#!/usr/bin/env bash

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEST_ROOT="$(mktemp -d)"
trap 'rm -rf "$TEST_ROOT"' EXIT

SAFE_BIN="$TEST_ROOT/bin"
TEST_HOME="$TEST_ROOT/home"
FORBIDDEN_LOG="$TEST_ROOT/forbidden.log"
mkdir -p "$SAFE_BIN" "$TEST_HOME"
export FORBIDDEN_LOG
export TAXIWAY_SET_CODEX_VERSION=9.8.7 TAXIWAY_SET_CLAUDE_CODE_VERSION=9.8.7

for command_name in sudo apt-get curl npm gt gc bd dolt sqlite3 jq codex claude git tmux docker node corepack python3 java asciinema; do
  printf '%s\n' \
    '#!/usr/bin/env bash' \
    'printf "%s\\n" "$(basename "$0") $*" >> "$FORBIDDEN_LOG"' \
    'exit 97' >"$SAFE_BIN/$command_name"
  chmod +x "$SAFE_BIN/$command_name"
done

run_plan() {
  local script="$1"
  shift
  : > "$FORBIDDEN_LOG"
  TAXIWAY_EXECUTION_MODE=plan \
  TAXIWAY_PLAN_INSPECTION=unavailable \
  HOME="$TEST_HOME" \
  PATH="$SAFE_BIN:$PATH" \
  "$@" bash "$script"
  if [[ -s "$FORBIDDEN_LOG" ]]; then
    printf 'offline dry-run executed host commands in %s:\n' "$script" >&2
    cat "$FORBIDDEN_LOG" >&2
    return 1
  fi
  if [[ -n "$(find "$TEST_HOME" -mindepth 1 -print -quit)" ]]; then
    printf 'dry-run changed temporary HOME in %s\n' "$script" >&2
    return 1
  fi
}

assert_contains() {
  local output="$1"
  local expected="$2"
  if [[ "$output" != *"$expected"* ]]; then
    printf 'missing expected dry-run label: %s\noutput:\n%s\n' "$expected" "$output" >&2
    return 1
  fi
}

output="$(run_plan "$ROOT_DIR/infra/commands/bootstrap.sh" env TAXIWAY_GUEST_KIND=container)"
assert_contains "$output" "Guest environment: container"
assert_contains "$output" "Installing Docker"
assert_contains "$output" "Installing Node.js 22"
assert_contains "$output" "Enabling Corepack"
assert_contains "$output" "unknown (guest inspection unavailable)"

output="$(run_plan "$ROOT_DIR/agents/codex/install.sh")"
assert_contains "$output" "[codex-agent-install]"
assert_contains "$output" "Installing bubblewrap (codex sandbox prerequisite)"
assert_contains "$output" "Installing @openai/codex@9.8.7"

output="$(run_plan "$ROOT_DIR/agents/claude-code/install.sh")"
assert_contains "$output" "[claude-code-agent-install]"
assert_contains "$output" "Installing @anthropic-ai/claude-code@9.8.7"

output="$(run_plan "$ROOT_DIR/orchestrators/gastown/install.sh")"
assert_contains "$output" "[gastown-install]"
assert_contains "$output" "Installing apt dependencies"
assert_contains "$output" "Installing Dolt"
assert_contains "$output" "Installing Gas Town"
assert_contains "$output" "Installing Beads"

output="$(run_plan "$ROOT_DIR/orchestrators/gascity/install.sh")"
assert_contains "$output" "[gascity-install]"
assert_contains "$output" "Installing apt dependencies"
assert_contains "$output" "Installing Dolt 2.2.0"
assert_contains "$output" "Installing Beads 1.3.1"
assert_contains "$output" "Installing Gas City 1.5.0"
assert_contains "$output" "Disabling Beads anonymous usage metrics"

output="$(run_plan "$ROOT_DIR/agents/codex/verify.sh")"
assert_contains "$output" "[codex-agent-verify]"
assert_contains "$output" "Verifying codex binary"
assert_contains "$output" "Verifying codex version and help"

output="$(run_plan "$ROOT_DIR/agents/claude-code/verify.sh")"
assert_contains "$output" "[claude-code-agent-verify]"
assert_contains "$output" "Verifying claude binary"
assert_contains "$output" "Verifying claude version, help, and auth status"

output="$(run_plan "$ROOT_DIR/orchestrators/gastown/verify.sh")"
assert_contains "$output" "[gastown-verify]"
assert_contains "$output" "Verifying required binaries"
assert_contains "$output" "Verifying tool versions"

output="$(run_plan "$ROOT_DIR/orchestrators/gascity/verify.sh")"
assert_contains "$output" "[gascity-verify]"
assert_contains "$output" "Verifying required binaries"
assert_contains "$output" "Verifying tool versions"

output="$(run_plan "$ROOT_DIR/orchestrators/codex/workspace.sh" env \
  TAXIWAY_REPO_URL=https://github.com/acme/project.git \
  TAXIWAY_WORKSPACE_DIR=/lab/work/project \
  TAXIWAY_REPO_REF=main)"
assert_contains "$output" "Preparing local repository mirror"
assert_contains "$output" "Cloning workspace repository"
assert_contains "$output" "Checking out workspace ref main"

output="$(run_plan "$ROOT_DIR/orchestrators/gastown/workspace.sh" env \
  TAXIWAY_REPO_URL=https://github.com/acme/project.git \
  TAXIWAY_RIG_NAME=project \
  TAXIWAY_CREW_NAME=developer \
  TAXIWAY_REPO_REF=main)"
assert_contains "$output" "Initializing Gas Town HQ"
assert_contains "$output" "Adding rig 'project'"
assert_contains "$output" "Checking out rig ref main"
assert_contains "$output" "Adding crew workspace 'developer'"

output="$(run_plan "$ROOT_DIR/orchestrators/gascity/workspace.sh" env \
  TAXIWAY_REPO_URL=https://github.com/acme/project.git \
  TAXIWAY_WORKSPACE_DIR=/lab/work/project \
  TAXIWAY_REPO_REF=main)"
assert_contains "$output" "Cloning workspace repository"
assert_contains "$output" "Checking out workspace ref main"
assert_contains "$output" "Initializing Gas City city at /lab/work/gc"
assert_contains "$output" "Adding rig 'project'"

output="$(run_plan "$ROOT_DIR/agents/codex/auth.sh")"
assert_contains "$output" "Authentication is managed by the Taxiway LiteLLM gateway"

output="$(run_plan "$ROOT_DIR/agents/claude-code/auth.sh")"
assert_contains "$output" "Checking Claude Code authentication"
assert_contains "$output" "Starting Claude Code interactive authentication if credentials are missing"

output="$(run_plan "$ROOT_DIR/orchestrators/codex/start.sh" env TAXIWAY_LAB=demo TAXIWAY_LITELLM_API_KEY=test TAXIWAY_SET_MODEL=test-model)"
assert_contains "$output" "Configuring Codex for the Taxiway LiteLLM gateway"
assert_contains "$output" "Starting tmux session 'codex'"
assert_contains "$output" "codex resume --last --dangerously-bypass-approvals-and-sandbox || codex --dangerously-bypass-approvals-and-sandbox"

output="$(run_plan "$ROOT_DIR/orchestrators/claude-code/start.sh" env TAXIWAY_LAB=demo TAXIWAY_LITELLM_API_KEY=test TAXIWAY_SET_MODEL=test-model)"
assert_contains "$output" "Configuring Claude Code for the Taxiway LiteLLM gateway"
assert_contains "$output" "Starting tmux session 'claude-code'"

output="$(run_plan "$ROOT_DIR/orchestrators/gastown/start.sh" env \
  TAXIWAY_LAB=demo \
  TAXIWAY_LITELLM_API_KEY=test TAXIWAY_SET_MODEL=test-model \
  TAXIWAY_RIG_NAME=project \
  TAXIWAY_CREW_NAME=developer)"
assert_contains "$output" "Checking Gas Town runtime health"
assert_contains "$output" "Starting Gas Town daemon if required"
assert_contains "$output" "Starting crew workspace"
assert_contains "$output" "Starting tmux session 'gastown'"

for kind in container vm; do
  output="$(run_plan "$ROOT_DIR/orchestrators/gascity/start.sh" env \
    TAXIWAY_LAB=demo TAXIWAY_GUEST_KIND="$kind" \
    TAXIWAY_LITELLM_API_KEY=test TAXIWAY_SET_MODEL=test-model \
    TAXIWAY_REPO_URL=https://github.com/acme/project.git \
    TAXIWAY_WORKSPACE_DIR=/lab/work/project)"
  assert_contains "$output" "Initializing Gas City city at /lab/work/gc when required"
  assert_contains "$output" "Registering rig from /lab/work/project when missing"
  assert_contains "$output" "Configuring Gas City for the Taxiway LiteLLM gateway"
  assert_contains "$output" "model: test-model"
  assert_contains "$output" "effort: max"
  assert_contains "$output" "Restarting the Gas City supervisor"
  assert_contains "$output" "Waiting for Gas City agent sessions"
  assert_contains "$output" "Starting tmux session 'gascity'"
  case "$kind" in
    container) gascity_container_plan="$output" ;;
    vm) gascity_vm_plan="$output" ;;
  esac
done
assert_contains "$gascity_container_plan" "container guest: detached gc supervisor start, then gc start"
assert_contains "$gascity_vm_plan" "vm guest: gc start with its systemd user unit"
if [[ "$gascity_container_plan" == *"vm guest:"* || "$gascity_vm_plan" == *"container guest:"* ]]; then
  printf 'Gas City start plan mixes guest kinds\n' >&2
  exit 1
fi

output="$(run_plan "$ROOT_DIR/infra/commands/reset.sh")"
assert_contains "$output" "Clearing /lab/work contents"
for orch in claude-code codex gastown gascity; do
  if grep -q -- "$orch" "$ROOT_DIR/infra/commands/reset.sh"; then
    printf 'reset.sh must not know orchestrator %s\n' "$orch" >&2
    exit 1
  fi
done

output="$(run_plan "$ROOT_DIR/orchestrators/gastown/stop.sh")"
assert_contains "$output" "Stopping Gas Town services when present"
output="$(run_plan "$ROOT_DIR/orchestrators/gascity/stop.sh")"
assert_contains "$output" "Stopping the Gas City city, supervisor and nudge pollers when present"
output="$(run_plan "$ROOT_DIR/orchestrators/claude-code/stop.sh")"
assert_contains "$output" "Stopping the Claude Code session and background sessions when present"
output="$(run_plan "$ROOT_DIR/orchestrators/codex/stop.sh")"
assert_contains "$output" "Stopping the Codex session and background server when present"

# A line left in the lab's env file must not turn a dry run into a real run, a
# dry run of `start --force --yes` included. The rest of the file still counts. The
# URL is a `declare -x` line because loading the file in a function would lose it.
LAB_HOME="$TEST_ROOT/lab-home"
LAB_WORK="$TEST_ROOT/lab-work"
mkdir -p "$LAB_HOME/.config/taxiway" "$LAB_WORK/gt" "$LAB_WORK/gc"
printf '%s\n' \
  'TAXIWAY_EXECUTION_MODE=apply' \
  'TAXIWAY_PLAN_INSPECTION=available' \
  'declare -x TAXIWAY_LITELLM_BASE_URL=http://from-lab-file.test:4000' \
  'TAXIWAY_LITELLM_API_KEY=test' >"$LAB_HOME/.config/taxiway/env"
echo work >"$LAB_WORK/gt/unsaved.txt"
echo work >"$LAB_WORK/gc/unsaved.txt"
touch "$LAB_WORK/gt/.taxiway-hq-initialized"
lab_files() { find "$LAB_HOME" "$LAB_WORK" -type f -exec cksum {} + | sort; }

run_plan_against_lab_file() { # run_plan_against_lab_file <script> <expected label>
  local script="$1" expected="$2" before output
  before="$(lab_files)"
  : > "$FORBIDDEN_LOG"
  if ! output="$(env -u TAXIWAY_REPO_URL \
    TAXIWAY_EXECUTION_MODE=plan TAXIWAY_PLAN_INSPECTION=unavailable \
    TAXIWAY_FORCE=true TAXIWAY_FORCE_CONFIRMED=true \
    TAXIWAY_HQ_DIR="$LAB_WORK/gt" TAXIWAY_CITY_DIR="$LAB_WORK/gc" \
    TAXIWAY_WORKSPACE_DIR="$LAB_WORK" TAXIWAY_LAB=demo TAXIWAY_SET_MODEL=test-model \
    HOME="$LAB_HOME" PATH="$SAFE_BIN:$PATH" bash "$script" 2>&1)"; then
    printf 'dry-run with a lab env file failed in %s:\n%s\n' "$script" "$output" >&2
    return 1
  fi
  if [[ -s "$FORBIDDEN_LOG" || "$(lab_files)" != "$before" ]]; then
    printf 'the lab env file made the dry-run real in %s:\n%s\n' "$script" "$output" >&2
    cat "$FORBIDDEN_LOG" >&2
    return 1
  fi
  assert_contains "$output" "$expected"
}

run_plan_against_lab_file "$ROOT_DIR/orchestrators/claude-code/start.sh" "base URL: http://from-lab-file.test:4000"
run_plan_against_lab_file "$ROOT_DIR/orchestrators/codex/start.sh" "base URL: http://from-lab-file.test:4000/v1"
run_plan_against_lab_file "$ROOT_DIR/orchestrators/gastown/start.sh" "Removing the Gas Town HQ at $LAB_WORK/gt when there is one"
run_plan_against_lab_file "$ROOT_DIR/orchestrators/gascity/start.sh" "Removing the Gas City city at $LAB_WORK/gc when there is one"
run_plan_against_lab_file "$ROOT_DIR/agents/claude-code/auth.sh" "Checking Claude Code authentication"
run_plan_against_lab_file "$ROOT_DIR/agents/codex/auth.sh" "LiteLLM gateway key is available"

printf 'dry-run plan scripts: OK\n'
