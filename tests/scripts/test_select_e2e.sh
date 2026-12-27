#!/usr/bin/env bash
# tests/scripts/test_select_e2e.sh - which pull requests run the E2E scenarios.

set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SELECT="$REPO_DIR/scripts/select-e2e.sh"
WORKFLOW="$REPO_DIR/.github/workflows/e2e.yml"
TMPDIR="$(mktemp -d -t taxiway-select-e2e.XXXXXX)"
trap 'rm -rf "$TMPDIR"' EXIT

pass=0
fail=0

_expect() { # _expect <what> <expected> <actual>
  if [ "$2" = "$3" ]; then
    echo "  PASS  $1"
    pass=$((pass + 1))
  else
    echo "  FAIL  $1: expected '$2', got '$3'"
    fail=$((fail + 1))
  fi
}

echo "=== selection, on a fixture ==="
for name in one two solo; do mkdir -p "$TMPDIR/orchestrators/$name"; done
printf 'name: one\nagents:\n  - shared\nsettings:\n  - solo-agent\n' > "$TMPDIR/orchestrators/one/manifest.yaml"
printf 'name: two\nagents:\n  - shared\n' > "$TMPDIR/orchestrators/two/manifest.yaml"
printf 'name: solo\nagents:\n  - solo-agent\n' > "$TMPDIR/orchestrators/solo/manifest.yaml"
for name in shared solo-agent unlisted; do
  mkdir -p "$TMPDIR/agents/$name"
  echo "name: $name" > "$TMPDIR/agents/$name/manifest.yaml"
done
_select() { printf '%s\0' "$@" | TAXIWAY_SELECT_ROOT="$TMPDIR" bash "$SELECT"; }
all='["one","solo","two"]'

_expect "every orchestrator" "$all" "$(TAXIWAY_SELECT_ROOT="$TMPDIR" bash "$SELECT" --all </dev/null)"
_expect "an adapter script" '["one"]' "$(_select orchestrators/one/start.sh)"
_expect "a nested adapter file" '["two"]' "$(_select orchestrators/two/profiles/budget/settings/config.json)"
_expect "an agent, for the adapters that list it" '["one","two"]' "$(_select agents/shared/install.sh)"
_expect "an agent, not for a setting of the same name" '["solo"]' "$(_select agents/solo-agent/env.sh)"
_expect "an agent that no manifest seems to list" "$all" "$(_select agents/unlisted/env.sh)"
_expect "names with a quote, a backslash, a tab, a line break and an accent" '["one","two"]' \
  "$(_select 'orchestrators/one/a"b\c.sh' $'orchestrators/two/a\tb\nc.sh' 'orchestrators/one/é.sh')"
_expect "a removed adapter" "$all" "$(_select orchestrators/gone/start.sh)"
_expect "a removed agent" "$all" "$(_select agents/gone/env.sh)"
for path in infra/commands/reset.sh internal/driver/docker.go internal/cli/up.go cmd/taxiway/main.go go.mod \
  internal/cli/orchestrator_e2e_test.go internal/cli/e2e_support_test.go Makefile \
  tests/live/taxiway_live.py tests/fixtures/claude-onboarding.json \
  .github/workflows/e2e.yml scripts/select-e2e.sh; do
  _expect "$path" "$all" "$(_select "$path")"
done
for path in docs/README.md README.md site/package.json internal/driver/docker_test.go tests/scripts/test_workflow.sh tests/live/AGENTS.md \
  internal/modelupdate/update.go cmd/model-catalog-update/main.go .github/workflows/ci.yml; do
  _expect "$path" '[]' "$(_select "$path")"
done
_expect "several files" '["one","solo"]' "$(_select docs/README.md agents/solo-agent/env.sh orchestrators/one/start.sh)"
_expect "no file" '[]' "$(TAXIWAY_SELECT_ROOT="$TMPDIR" bash "$SELECT" </dev/null)"

echo "=== this repository ==="
_expect "a Docker driver change runs a real up of every orchestrator" \
  '["claude-code","codex","gascity","gastown"]' "$(printf 'internal/driver/docker.go\0' | bash "$SELECT")"
# An adapter left out here lists its agent in a way that the script does not read.
_expect "the adapters that use Claude Code" '["claude-code","gascity","gastown"]' "$(printf 'agents/claude-code/env.sh\0' | bash "$SELECT")"
_expect "the adapters that use Codex" '["codex"]' "$(printf 'agents/codex/env.sh\0' | bash "$SELECT")"
_expect "the agents checked above are all of them" "claude-code codex" "$(cd "$REPO_DIR/agents" && printf '%s\n' */ | tr -d / | xargs)"
for manifest in "$REPO_DIR"/orchestrators/*/manifest.yaml; do
  name="$(basename "$(dirname "$manifest")")"
  for scenario in up prepare-run phase-by-phase; do
    _expect "make target of $name, $scenario" 1 "$(grep -c "^test-e2e-$name-$scenario:" "$REPO_DIR/Makefile")"
  done
done

echo "=== workflow ==="
_count() { grep -vE '^[[:space:]]*#' "$WORKFLOW" | grep -cE -- "$1" || true; }
_expect "runs on pull requests" 1 "$(_count '^  pull_request:$')"
_expect "also when a draft becomes ready" 1 "$(_count '^    types: \[opened, synchronize, reopened, ready_for_review\]$')"
_expect "runs every night" 1 "$(_count '^    - cron: ')"
_expect "runs on demand" 1 "$(_count '^  workflow_dispatch:$')"
_expect "a pull request gives its changed files, renamed ones under both names" 1 \
  "$(_count 'diff --name-only -z --no-renames HEAD\^1 HEAD \| bash scripts/select-e2e\.sh\)"$')"
_expect "the other runs take every orchestrator" 1 "$(_count 'orchestrators="\$\(bash scripts/select-e2e\.sh --all\)"$')"
_expect "never with the rights of the base repository" 0 "$(_count 'pull_request_target')"
_expect "one permissions block" 1 "$(_count 'permissions:')"
_expect "which only reads" 1 "$(_count '^  contents: read$')"
_expect "no write or token right" 0 "$(_count ': write|id-token')"
_expect "no secret" 0 "$(_count 'secrets\.|github\.token')"
_expect "no checkout keeps its credentials" "$(_count 'uses: actions/checkout@')" "$(_count 'persist-credentials: false')"
_expect "every job has a time limit" "$(_count '^    runs-on:')" "$(_count '^    timeout-minutes:')"
_expect "the other events always select" 1 "$(_count "^      github\.event_name != 'pull_request' \|\|$")"
_expect "only a pull request is selected by its files" 1 "$(_count '^          if \[ "\$GITHUB_EVENT_NAME" = pull_request \]; then$')"
_expect "forks are left out" 1 "$(_count 'pull_request\.head\.repo\.full_name == github\.repository')"
_expect "drafts are left out" 1 "$(_count '!github\.event\.pull_request\.draft')"
_expect "the scenarios wait for the selection" 1 "$(_count '^    needs: select$')"
_expect "they run unless the selection is empty" 1 "$(_count "^    if: needs\.select\.outputs\.orchestrators != '\[\]'$")"
_expect "the selection has the base to compare with" 1 "$(_count '^          fetch-depth: 2$')"
_expect "one group per pull request, and one per other run" 1 \
  "$(_count '^  group: e2e-\$\{\{ github\.event\.pull_request\.number \|\| github\.run_id \}\}$')"
_expect "a new push cancels the former run" 1 "$(_count '^  cancel-in-progress: true$')"
_expect "the matrix is the selection" 1 "$(_count 'orchestrator: \$\{\{ fromJSON\(needs\.select\.outputs\.orchestrators\) \}\}')"
_expect "the last two scenarios run after a failure" 2 "$(_count "if: \\$\\{\\{ !cancelled\\(\\) && steps\\.docker\\.outcome == 'success' \\}\\}$")"
_expect "the step they depend on has its name" 1 "$(_count '^        id: docker$')"

echo ""
echo "Results: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
