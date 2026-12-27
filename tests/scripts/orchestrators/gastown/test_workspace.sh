#!/usr/bin/env bash
# tests/scripts/orchestrators/gastown/test_workspace.sh - contract tests for Gastown workspace phase.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORKSPACE_SH="$SCRIPT_DIR/../../../../orchestrators/gastown/workspace.sh"

pass=0
fail=0

_pass() {
  echo "  PASS: $1"
  ((pass++)) || true
}

_fail() {
  echo "  FAIL: $1"
  shift
  for line in "$@"; do
    echo "        $line"
  done
  ((fail++)) || true
}

_assert_contains() {
  local test_name="$1" output="$2" expected="$3"
  if grep -qF -- "$expected" <<<"$output"; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected to find: $expected" "in output: $output"
  fi
}

_assert_file() {
  local test_name="$1" path="$2"
  if [[ -e "$path" ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected path to exist: $path"
  fi
}

_assert_not_contains() {
  local test_name="$1" output="$2" unexpected="$3"
  if grep -qF -- "$unexpected" <<<"$output"; then
    _fail "$test_name" "expected not to find: $unexpected" "in output: $output"
  else
    _pass "$test_name"
  fi
}

_assert_fails() {
  local test_name="$1"
  shift
  if ! "$@" >/dev/null 2>&1; then
    _pass "$test_name"
  else
    _fail "$test_name" "expected command to fail"
  fi
}

_write_fakes() {
  local fake_bin="$1"
  mkdir -p "$fake_bin"

  cat > "$fake_bin/gt" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
cmd="$1"
printf 'gt %q' "$cmd" >> "$GT_LOG"
shift || true
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GT_LOG"
done
printf '\n' >> "$GT_LOG"

case "$cmd" in
  install)
    mkdir -p "$1"
    ;;
  rig)
    case "${1:-}" in
      list)
        # What Gas Town 1.0.0 to 1.2.1 prints, with and without --json.
        if [[ -n "${GT_RIG_LIST_ERROR:-}" ]]; then
          echo "$GT_RIG_LIST_ERROR" >&2
          exit 1
        elif [[ -n "${GT_RIG_LIST:-}" ]]; then
          printf '%b' "$GT_RIG_LIST"
        elif [[ ! -d "$PWD/demo_rig" ]]; then
          printf 'No rigs configured.\n\nAdd one with: gt rig add <name> <git-url>\n'
        elif [[ "$*" == *--json* ]]; then
          printf '[\n  {\n    "name": "other_rig",\n    "status": "parked"\n  },\n  {\n    "name": "demo_rig",\n    "status": "operational"\n  }\n]\n'
        else
          printf 'Rigs in %s:\n\n🅿️ other_rig\n🟢 demo_rig\n   Witness: ● running  Refinery: ● running\n' "$PWD"
        fi
        ;;
      add)
        rig_name="$2"
        if [[ -d "$PWD/$rig_name" ]]; then
          echo "Error: adding rig: rig already exists" >&2
          exit 1
        fi
        mkdir -p "$PWD/$rig_name/refinery/rig/.git"
        ;;
    esac
    ;;
  crew)
    case "${1:-}" in
      list)
        if [[ -n "${GT_CREW_LIST_ERROR:-}" ]]; then
          echo "$GT_CREW_LIST_ERROR" >&2
          exit 1
        fi
        if [[ -n "${GT_CREW_LIST_WARNING:-}" ]]; then
          echo "$GT_CREW_LIST_WARNING" >&2
          echo "No crew workspaces found."
        elif [[ ! -d "$PWD/demo_rig/crew/demo_crew" ]]; then
          echo "No crew workspaces found."
        elif [[ "$*" == *--json* ]]; then
          printf '[\n  {\n    "name": "demo_crew",\n    "rig": "demo_rig"\n  }\n]\n'
        else
          printf 'Crew Workspaces\n\n  ○ demo_rig/demo_crew\n    Branch: main  Git: clean\n'
        fi
        ;;
      add)
        crew_name="$2"
        rig_name="$4"
        if [[ -d "$PWD/$rig_name/crew/$crew_name" ]]; then
          echo "Error: failed to create any crew workspaces" >&2
          exit 1
        fi
        mkdir -p "$PWD/$rig_name/crew/$crew_name"
        echo '{}' > "$PWD/$rig_name/crew/$crew_name/state.json" # written last
        ;;
    esac
    ;;
esac
EOF
  chmod +x "$fake_bin/gt"

  cat > "$fake_bin/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'git' >> "$GIT_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GIT_LOG"
done
printf '\n' >> "$GIT_LOG"

if [[ "$1" == "config" && "${2:-}" == "--global" && "${3:-}" == "user.email" && "$#" -eq 3 ]]; then
  exit 1
fi

if [[ "$1" == "-C" ]]; then
  shift 2
fi
if [[ "$1" == "remote" && "${2:-}" == "get-url" ]]; then
  [[ -z "${GIT_ORIGIN_UNREADABLE:-}" ]] || exit 1
  printf '%s\n' "${GIT_ORIGIN:-https://github.com/example/repo.git}"
fi
EOF
  chmod +x "$fake_bin/git"
}

echo "=== gastown workspace skip ==="

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fake_bin="$tmp/bin"
_write_fakes "$fake_bin"
out="$(
  PATH="$fake_bin:$PATH" \
  GT_LOG="$tmp/gt-skip.log" \
  GIT_LOG="$tmp/git-skip.log" \
  TAXIWAY_HQ_DIR="$tmp/hq-skip" \
  bash "$WORKSPACE_SH" 2>&1
)"
_assert_contains "missing repo skips workspace phase" "$out" "No repo configured for this lab"

echo ""
echo "=== gastown workspace validation ==="

_assert_fails "invalid rig name fails before gt calls" \
  env PATH="$fake_bin:$PATH" GT_LOG="$tmp/gt-invalid.log" GIT_LOG="$tmp/git-invalid.log" \
    TAXIWAY_REPO_URL=https://github.com/example/repo.git \
    TAXIWAY_RIG_NAME='bad-rig' \
    TAXIWAY_CREW_NAME=crew1 \
    TAXIWAY_HQ_DIR="$tmp/hq-invalid" \
    bash "$WORKSPACE_SH"

echo ""
echo "=== gastown workspace provisioning ==="

gt_log="$tmp/gt.log"
git_log="$tmp/git.log"
hq="$tmp/hq"
out="$(
  PATH="$fake_bin:$PATH" \
  GT_LOG="$gt_log" \
  GIT_LOG="$git_log" \
  TAXIWAY_REPO_URL=https://github.com/example/repo.git \
  TAXIWAY_REPO_REF=main \
  TAXIWAY_REPO_PATH=ignored/subdir \
  TAXIWAY_RIG_NAME=demo_rig \
  TAXIWAY_CREW_NAME=demo_crew \
  TAXIWAY_HQ_DIR="$hq" \
  bash "$WORKSPACE_SH" 2>&1
)"

_assert_contains "warns that repo path is ignored" "$out" "--repo-path is ignored for gastown"
_assert_contains "exports crew workspace dir" "$out" "TAXIWAY_WORKSPACE_DIR=$hq/demo_rig/crew/demo_crew"
_assert_file "creates HQ marker" "$hq/.taxiway-hq-initialized"
_assert_file "creates crew workspace" "$hq/demo_rig/crew/demo_crew"
_assert_contains "runs gt install" "$(cat "$gt_log")" "gt install $hq --git"
_assert_contains "adds rig" "$(cat "$gt_log")" "gt rig add demo_rig https://github.com/example/repo.git"
_assert_contains "adds crew" "$(cat "$gt_log")" "gt crew add demo_crew --rig demo_rig"
_assert_contains "fetches requested ref" "$(cat "$git_log")" "git -c protocol.file.allow=never -C $hq/demo_rig/refinery/rig fetch --all --prune"
_assert_contains "checks out requested ref" "$(cat "$git_log")" "git -c protocol.file.allow=never -C $hq/demo_rig/refinery/rig checkout main"

echo ""
echo "=== gastown workspace on an existing rig ==="

run_again() { # run_again [NAME=value...]: the phase again, on the HQ made above
  : > "$gt_log"
  status=0
  out="$(
    env PATH="$fake_bin:$PATH" GT_LOG="$gt_log" GIT_LOG="$git_log" \
      TAXIWAY_REPO_URL=https://github.com/example/repo.git \
      TAXIWAY_RIG_NAME=demo_rig TAXIWAY_CREW_NAME=demo_crew TAXIWAY_HQ_DIR="$hq" \
      "$@" bash "$WORKSPACE_SH" 2>&1
  )" || status=$?
}

_assert_rig_kept() { # _assert_rig_kept <what> <expected status>
  if [[ "$status" == "$2" && "$(cat "$hq/demo_rig/crew/demo_crew/unsaved.txt")" == work ]] &&
    ! grep -qE '^gt (install|rig (add|remove)|crew (add|remove))' "$gt_log"; then
    _pass "$1"
  else
    _fail "$1" "exit $status, expected $2" "gt calls: $(cat "$gt_log")" "output: $out"
  fi
}

echo work > "$hq/demo_rig/crew/demo_crew/unsaved.txt"
run_again
_assert_rig_kept "a second run keeps the rig and the crew" 0
_assert_contains "says that the rig exists" "$out" "Rig 'demo_rig' already registered"
_assert_contains "says that the crew exists" "$out" "Crew 'demo_crew' already exists"

run_again TAXIWAY_RIG_SOURCE_URL=file:///lab/git/repo.git GIT_ORIGIN=file:///lab/git/repo.git
_assert_rig_kept "accepts a rig that comes from the lab's repository" 0

run_again TAXIWAY_LAB=demo GIT_ORIGIN=https://github.com/example/demo-rig.git
_assert_rig_kept "refuses a rig that comes from another repository" 1
_assert_contains "names the rig and the lab" "$out" "the origin of rig 'demo_rig' is not the repository of lab 'demo'"
_assert_contains "says how to see the other repository" "$out" "git -C $hq/demo_rig/refinery/rig remote -v"

run_again GIT_ORIGIN_UNREADABLE=1
_assert_rig_kept "keeps a rig whose repository cannot be read" 0
_assert_contains "says that the repository cannot be read" "$out" "cannot read which repository rig 'demo_rig' comes from"

run_again GT_RIG_LIST_ERROR="Error: demo failure"
_assert_rig_kept "a failed list is not taken for a missing rig" 1
_assert_contains "shows why the list failed" "$out" "Error: demo failure"
_assert_contains "says that the rigs cannot be listed" "$out" "cannot list the rigs of $hq"

for answer in 'No rigs configured.\n' null 'demo failure\n' '{"name": "demo_rig"}'; do
  run_again GT_RIG_LIST="$answer"
  _assert_rig_kept "does not take this answer for an empty list: $answer" 1
  _assert_contains "says which file to check" "$out" "cannot list the rigs of $hq. Check $hq/mayor/rigs.json"
done

run_again GT_RIG_LIST='No rigs configured.\n\nAdd one with: gt rig add <name> <git-url>\n'
_assert_rig_kept "keeps a directory that Gas Town does not list as a rig" 1
_assert_contains "names the directory of the rig" "$out" "$hq/demo_rig exists, but Gas Town does not list it as a rig"

mkdir "$hq/settings"
run_again TAXIWAY_RIG_NAME=settings GT_RIG_LIST='No rigs configured.\n\nAdd one with: gt rig add <name> <git-url>\n'
_assert_rig_kept "refuses a rig with the name of a directory of the HQ" 1
_assert_contains "says that Gas Town uses the directory" "$out" "Gas Town keeps its own files in $hq/settings"
_assert_not_contains "does not advise to move a directory of the HQ" "$out" "move the directory away"

run_again GT_CREW_LIST_ERROR="Error: demo failure"
_assert_rig_kept "a failed list of the crew is not taken for a missing crew" 1
_assert_contains "says that the crew cannot be listed" "$out" "cannot list the crew of rig 'demo_rig'"

rm "$hq/demo_rig/crew/demo_crew/state.json"
run_again
_assert_rig_kept "keeps a crew whose creation may not have finished" 1
_assert_contains "says that the crew may be incomplete" "$out" "The creation of crew 'demo_crew' may not have finished"
_assert_not_contains "does not call the crew complete" "$out" "already exists"
echo '{}' > "$hq/demo_rig/crew/demo_crew/state.json"
run_again
_assert_rig_kept "accepts the crew once its record is back" 0

run_again GT_CREW_LIST_WARNING="warning: failed to list crew workers in demo_rig"
_assert_rig_kept "keeps a crew that Gas Town does not list" 1
_assert_contains "names the directory of the crew" "$out" "$hq/demo_rig/crew/demo_crew exists, but Gas Town does not list it as a crew"
_assert_contains "shows Gas Town's warning" "$out" "failed to list crew workers"

run_again GT_RIG_LIST='[{"name": "gone"}]' TAXIWAY_RIG_NAME=gone
_assert_rig_kept "does not add a listed rig whose directory is missing" 1
_assert_contains "says how to forget the missing rig" "$out" "gt rig remove gone --force"
_assert_not_contains "does not say that the missing rig is there" "$out" "already registered"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
