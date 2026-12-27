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
    # Like the real command, list the city itself first, by its name.
    python3 - "$GC_RIGS" <<'PY'
import json, os, re, sys
name = re.search(r'^name = "(.*)"$', open("city.toml").read(), re.M)
rigs = [{"name": name.group(1) if name else os.path.basename(os.getcwd()), "path": os.getcwd(), "hq": True}]
rigs += [dict(zip(("name", "path"), line.strip().split("|"))) for line in open(sys.argv[1]) if line.strip()]
print(json.dumps({"ok": True, "rigs": rigs}))
PY
    ;;
  "rig add")
    # Two refusals of the real command: $GC_HQ_NAMES holds the names whose prefix is
    # the city's, $GC_USED_PREFIX a prefix that another rig has.
    if [[ "$#" -eq 5 && " ${GC_HQ_NAMES:-} " == *" $5 "* ]]; then
      echo "gc rig add: rig \"$5\": prefix \"gc\" collides with HQ. Use --prefix to specify a different prefix." >&2
      exit 1
    fi
    if [[ -n "${GC_USED_PREFIX:-}" && ( "$#" -eq 5 || "${7:-}" == "$GC_USED_PREFIX" ) ]]; then
      echo "gc rig add: rig \"$5\": prefix \"$GC_USED_PREFIX\" collides with other. Use --prefix to specify a different prefix." >&2
      exit 1
    fi
    echo "fake: rig added"
    echo "fake: warning" >&2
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
echo "=== gascity workspace rig prefix ==="
add_rig() { # add_rig <repository> <variables...>
  local name="$1"
  shift
  : > "$tmp/gc.log"
  status=0
  out="$(run_workspace env TAXIWAY_REPO_URL="https://github.com/example/$name.git" \
    TAXIWAY_WORKSPACE_DIR="$tmp/work/$name" "$@")" || status=$?
  adds="$(grep -c 'rig add' "$tmp/gc.log" || true)"
}
add_rig plain-app
_assert_contains "a name without collision is added once, without a prefix" \
  "$status $adds $(tail -n 1 "$tmp/gc.log")" "0 1 cwd=$tmp/work/gc gc rig add $tmp/work/plain-app --name plain-app"
_assert_not_contains "and gets no prefix from Taxiway" "$(cat "$tmp/gc.log")" "--prefix"
_assert_contains "shows Gas City's output" "$out" "fake: rig added"
_assert_contains "shows Gas City's warnings" "$out" "fake: warning"

add_rig go-cli GC_HQ_NAMES=go-cli
_assert_contains "a name that gives the city's prefix gets another one" \
  "$status $adds $(tail -n 1 "$tmp/gc.log")" "0 2 cwd=$tmp/work/gc gc rig add $tmp/work/go-cli --name go-cli --prefix gocli"
_assert_contains "says which prefix it uses" "$out" "using 'gocli' for its tasks"
_assert_not_contains "does not show the refusal that it handled" "$out" "collides with HQ"
add_rig go-cli GC_HQ_NAMES=go-cli
_assert_contains "a second run keeps the rig" "$status $adds $out" "0 0 "
_assert_contains "a second run says so" "$out" "Rig 'go-cli' already registered"

add_rig git-client GC_HQ_NAMES=git-client GC_USED_PREFIX=gitclien
_assert_contains "stops when the second prefix is taken" "$status $adds" "1 2"
_assert_contains "shows Gas City's reason" "$out" 'prefix "gitclien" collides with other'
_assert_contains "says how to choose a prefix" "$out" "gc rig add $tmp/work/git-client --name git-client --prefix <prefix>"

mkdir -p "$tmp/itself/gc/.git"
printf '[workspace]\nname = "gas-city"\n' > "$tmp/itself/gc/city.toml"
add_rig gc GC_HQ_NAMES=gc TAXIWAY_CITY_DIR="$tmp/itself/gc" TAXIWAY_WORKSPACE_DIR="$tmp/itself/gc"
_assert_contains "never adds the city as its own rig" "$status $adds" "1 1"
_assert_contains "shows Gas City's refusal of the city" "$out" "collides with HQ"
printf '[workspace]\n' > "$tmp/itself/gc/city.toml"
add_rig gc GC_HQ_NAMES=gc TAXIWAY_CITY_DIR="$tmp/itself/gc" TAXIWAY_WORKSPACE_DIR="$tmp/itself/gc"
_assert_contains "a city without a name of its own is already registered" "$status $adds $out" "0 0 "
_assert_contains "and the phase says so" "$out" "Rig 'gc' already registered"

PATH="$fake_bin:$PATH" HOME="$tmp/home" GC_LOG="$tmp/gc.log" GC_RIGS="$tmp/rigs" GIT_LOG="$tmp/git.log" \
  TAXIWAY_CITY_DIR="$tmp/work/gc" TAXIWAY_REPO_URL=https://github.com/example/streams.git \
  TAXIWAY_WORKSPACE_DIR="$tmp/work/streams" bash "$WORKSPACE_SH" > "$tmp/stdout" 2> "$tmp/stderr"
_assert_contains "Gas City's output stays on stdout" "$(cat "$tmp/stdout")" "fake: rig added"
_assert_contains "Gas City's warnings stay on stderr" "$(cat "$tmp/stderr")" "fake: warning"
_assert_not_contains "and only there" "$(cat "$tmp/stdout")" "fake: warning"

add_rig demo-api GC_USED_PREFIX=da
_assert_contains "stops at once on a collision with another rig" "$status $adds" "1 1"
_assert_contains "shows Gas City's message" "$out" 'prefix "da" collides with other'

for case in go-cli:gocli git-client:gitclien GoCache:gocache gcloud:gcloud gc.tools:gctools \
  g-c:gcrig GC:gcrig g-cs:gcsrig gc-nq:gcnqrig; do
  prefix="$(bash -c 'set -euo pipefail; . "$1"; gascity_second_prefix "$2"' - "$(dirname "$WORKSPACE_SH")/lib.sh" "${case%%:*}")"
  if [[ "$prefix" == "${case#*:}" ]]; then
    _pass "second prefix of ${case%%:*}"
  else
    _fail "second prefix of ${case%%:*}" "$prefix"
  fi
done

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
