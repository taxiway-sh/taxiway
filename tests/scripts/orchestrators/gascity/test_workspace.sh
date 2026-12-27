#!/usr/bin/env bash
# tests/scripts/orchestrators/gascity/test_workspace.sh - contract tests for the Gas City workspace phase.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORKSPACE_SH="$SCRIPT_DIR/../../../../orchestrators/gascity/workspace.sh"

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

_assert_not_contains() {
  local test_name="$1" output="$2" unexpected="$3"
  if grep -qF -- "$unexpected" <<<"$output"; then
    _fail "$test_name" "did not expect to find: $unexpected" "in output: $output"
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

  # Fake gc records calls and keeps registered rigs in $GC_RIGS (name|path).
  cat > "$fake_bin/gc" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'cwd=%s gc' "$PWD" >> "$GC_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GC_LOG"
done
printf '\n' >> "$GC_LOG"
case "$1 ${2:-}" in
  "init "*)
    mkdir -p "$2"
    printf '[workspace]\nprovider = "claude"\n' > "$2/city.toml"
    ;;
  "rig list")
    touch "$GC_RIGS"
    python3 - "$GC_RIGS" <<'PY'
import json, sys
rigs = [dict(zip(("name", "path"), line.strip().split("|"))) for line in open(sys.argv[1]) if line.strip()]
print(json.dumps({"ok": True, "rigs": rigs}))
PY
    ;;
  "rig add")
    printf '%s|%s\n' "$5" "$3" >> "$GC_RIGS"
    ;;
esac
EOF
  chmod +x "$fake_bin/gc"

  cat > "$fake_bin/git" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'git' >> "$GIT_LOG"
for arg in "$@"; do
  printf ' %q' "$arg" >> "$GIT_LOG"
done
printf '\n' >> "$GIT_LOG"
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  if [[ "${args[$i]}" == clone ]]; then
    mkdir -p "${args[${#args[@]}-1]}/.git"
  fi
done
if [[ "$1" == config && "${2:-}" == --global && "$#" -eq 3 ]]; then
  exit 1
fi
EOF
  chmod +x "$fake_bin/git"

  # The guest has coreutils' timeout; hosts such as macOS do not. The fakes
  # return at once, so the stand-in runs the command without a bound.
  cat > "$fake_bin/timeout" <<'EOF'
#!/usr/bin/env bash
shift
exec "$@"
EOF
  chmod +x "$fake_bin/timeout"
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fake_bin="$tmp/bin"
_write_fakes "$fake_bin"

run_workspace() {
  PATH="$fake_bin:$PATH" HOME="$tmp/home" \
  GC_LOG="$tmp/gc.log" GC_RIGS="$tmp/rigs" GIT_LOG="$tmp/git.log" \
  TAXIWAY_CITY_DIR="$tmp/work/gc" \
  "$@" bash "$WORKSPACE_SH" 2>&1
}

echo "=== gascity workspace skip ==="
out="$(run_workspace env)"
_assert_contains "missing repo skips workspace phase" "$out" "No repo configured for this lab"

echo ""
echo "=== gascity workspace provisioning ==="
mkdir -p "$tmp/home"
out="$(run_workspace env \
  TAXIWAY_REPO_URL=https://github.com/example/demo-repo.git \
  TAXIWAY_REPO_FORK_URL=file:///lab/git/demo-repo.git \
  TAXIWAY_REPO_PATH=sub/dir \
  TAXIWAY_WORKSPACE_DIR="$tmp/work/demo-repo/sub/dir" \
  TAXIWAY_SET_TEMPLATE=minimal)"
gc_calls="$(cat "$tmp/gc.log")"
_assert_contains "warns that repo path does not move the rig" "$out" "--repo-path is ignored for gascity"
_assert_contains "clones the lab mirror at the repository root" "$(cat "$tmp/git.log")" "clone file:///lab/git/demo-repo.git $tmp/work/demo-repo"
_assert_contains "initializes the city non-interactively with the template" "$gc_calls" \
  "gc init $tmp/work/gc --template minimal --default-provider claude --providers claude --yes --no-start --skip-provider-readiness"
_assert_contains "adds the repository as a rig from the city" "$gc_calls" "cwd=$tmp/work/gc gc rig add $tmp/work/demo-repo --name demo-repo"

echo ""
echo "=== gascity workspace repository path ==="
# <path as typed>|<the same path in the workspace directory, cleaned by Taxiway>
for typed in 'sub|/sub' 'sub/|/sub' './sub|/sub' '/sub|/sub' 'sub//deeper/|/sub/deeper' \
  'other/../sub|/sub' './|' '|'; do
  root="$(TAXIWAY_REPO_PATH="${typed%|*}" TAXIWAY_WORKSPACE_DIR="/lab/work/app${typed#*|}" \
    bash -c 'set -euo pipefail; . "$1"; gascity_rig_root' - "$(dirname "$WORKSPACE_SH")/lib.sh")"
  if [[ "$root" == /lab/work/app ]]; then
    _pass "'${typed%|*}' does not move the rig"
  else
    _fail "'${typed%|*}' does not move the rig" "$root"
  fi
done
# A path that leaves the repository has nothing to remove.
for typed in '..|/lab/work' '../x|/lab/work/x' 'a/../../x|/lab/work/x'; do
  root="$(TAXIWAY_REPO_PATH="${typed%|*}" TAXIWAY_WORKSPACE_DIR="${typed#*|}" \
    bash -c 'set -euo pipefail; . "$1"; gascity_rig_root' - "$(dirname "$WORKSPACE_SH")/lib.sh")"
  if [[ "$root" == "${typed#*|}" ]]; then
    _pass "'${typed%|*}' leaves the directory unchanged"
  else
    _fail "'${typed%|*}' leaves the directory unchanged" "$root"
  fi
done

echo ""
echo "=== gascity workspace idempotency ==="
: > "$tmp/gc.log"
out="$(run_workspace env \
  TAXIWAY_REPO_URL=https://github.com/example/demo-repo.git \
  TAXIWAY_WORKSPACE_DIR="$tmp/work/demo-repo")"
gc_calls="$(cat "$tmp/gc.log")"
_assert_contains "reuses the existing city" "$out" "Gas City city already initialized"
_assert_contains "reuses the registered rig" "$out" "Rig 'demo-repo' already registered"
_assert_not_contains "does not re-run gc init" "$gc_calls" "gc init"
_assert_not_contains "does not re-add the rig" "$gc_calls" "rig add"

echo ""
echo "=== gascity workspace validation ==="
printf 'other|/elsewhere\n' >> "$tmp/rigs"
mkdir -p "$tmp/work/other/.git"
_assert_fails "rig name collision with another path fails" \
  env PATH="$fake_bin:$PATH" HOME="$tmp/home" GC_LOG="$tmp/gc.log" GC_RIGS="$tmp/rigs" GIT_LOG="$tmp/git.log" \
    TAXIWAY_CITY_DIR="$tmp/work/gc" TAXIWAY_REPO_URL=https://github.com/example/other.git \
    TAXIWAY_WORKSPACE_DIR="$tmp/work/other" bash "$WORKSPACE_SH"
_assert_fails "invalid rig name fails" \
  env PATH="$fake_bin:$PATH" HOME="$tmp/home" GC_LOG="$tmp/gc.log" GC_RIGS="$tmp/rigs" GIT_LOG="$tmp/git.log" \
    TAXIWAY_CITY_DIR="$tmp/work/gc" TAXIWAY_REPO_URL=https://github.com/example/123.git \
    TAXIWAY_WORKSPACE_DIR="$tmp/work/123" bash "$WORKSPACE_SH"

echo ""
echo "=== gascity workspace keeps a clone that is where the city goes ==="
taken="$tmp/taken/gc"
run_taken() { # run_taken <workspace directory> <variables...>
  local dir="$1"
  shift
  : > "$tmp/gc.log"
  status=0
  out="$(run_workspace env TAXIWAY_CITY_DIR="$taken" TAXIWAY_WORKSPACE_DIR="$dir" \
    TAXIWAY_REPO_URL=https://github.com/example/gc.git "$@")" || status=$?
}
refuses_taken() { # refuses_taken <name> <workspace directory> <variables...>
  local name="$1"
  shift
  run_taken "$@"
  if [[ "$status" != 0 && -d "$taken/.git" && ! -e "$taken/sub/.git" && ! -s "$tmp/gc.log" ]]; then
    _pass "$name: keeps the clone and creates no city"
  else
    _fail "$name: keeps the clone and creates no city" "status $status" "$(cat "$tmp/gc.log")" "$out"
  fi
  _assert_contains "$name: names the clone" "$out" "the Git repository at $taken is where the Gas City city goes. It was not deleted."
  _assert_contains "$name: says how to save the work" "$out" "concepts.md#read-what-a-lab-pushed"
}
rm -rf "$tmp/taken"
refuses_taken "plain" "$taken"
mkdir -p "$taken/sub"
echo work > "$taken/sub/unsaved.txt"
refuses_taken "a second time" "$taken"
refuses_taken "then with a repository path" "$taken/sub" TAXIWAY_REPO_PATH=sub
refuses_taken "then with a trailing slash" "$taken/sub" TAXIWAY_REPO_PATH=sub/
if [[ -f "$taken/sub/unsaved.txt" ]]; then
  _pass "keeps the work after every refusal"
else
  _fail "keeps the work after every refusal"
fi
rm -rf "$tmp/taken"
refuses_taken "a first run with a repository path" "$taken/sub" TAXIWAY_REPO_PATH=./sub

rm -rf "$tmp/taken"
: > "$tmp/git.log"
run_taken "$taken" TAXIWAY_EXECUTION_MODE=plan
if [[ "$status" == 0 && ! -e "$tmp/taken" && ! -s "$tmp/git.log" ]]; then
  _pass "the plan changes nothing"
else
  _fail "the plan changes nothing" "status $status" "$out"
fi
_assert_contains "the plan says what the command may do" "$out" "Stopping there unless the repository has its own city.toml"
_assert_not_contains "the plan announces no city" "$out" "Initializing Gas City city"

mkdir -p "$taken/.git"
run_taken "$tmp/work/demo-repo" TAXIWAY_EXECUTION_MODE=plan
_assert_contains "the plan says that another repository is in the way" "$out" "Stopping there: a Git repository is where the Gas City city goes"
_assert_not_contains "the plan announces no city there either" "$out" "Initializing Gas City city"

printf '[workspace]\nprovider = "claude"\n' > "$taken/city.toml"
echo keep > "$taken/kept.txt"
run_taken "$taken"
if [[ "$status" == 0 && -f "$taken/kept.txt" ]]; then
  _pass "a repository that is a city is used as before"
else
  _fail "a repository that is a city is used as before" "status $status" "$out"
fi
_assert_not_contains "creates no city over it" "$(cat "$tmp/gc.log")" "gc init"

echo ""
echo "=== gascity workspace template ==="
_assert_fails "unsupported template fails before gc calls" \
  env PATH="$fake_bin:$PATH" HOME="$tmp/home" GC_LOG="$tmp/gc.log" GC_RIGS="$tmp/rigs" GIT_LOG="$tmp/git.log" \
    TAXIWAY_CITY_DIR="$tmp/work/gc-custom" TAXIWAY_REPO_URL=https://github.com/example/demo-repo.git \
    TAXIWAY_WORKSPACE_DIR="$tmp/work/demo-repo" TAXIWAY_SET_TEMPLATE=custom bash "$WORKSPACE_SH"
if [[ -e "$tmp/work/gc-custom" ]]; then
  _fail "unsupported template creates no city"
else
  _pass "unsupported template creates no city"
fi

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
