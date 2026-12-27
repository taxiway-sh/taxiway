#!/usr/bin/env bash
# tests/scripts/orchestrators/gascity/test_install.sh - version contract tests for the Gas City install phase.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_SH="$SCRIPT_DIR/../../../../orchestrators/gascity/install.sh"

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

# Plans resolve versions without inspecting or changing the guest.
plan() {
  env TAXIWAY_EXECUTION_MODE=plan TAXIWAY_PLAN_INSPECTION=unavailable HOME="$(mktemp -d)" "$@" bash "$INSTALL_SH" 2>&1
}

_expect() {
  local test_name="$1" expected_status="$2" expected="$3"
  shift 3
  local out status
  set +e
  out="$(plan "$@")"
  status=$?
  set -e
  if [[ "$status" == "$expected_status" && "$out" == *"$expected"* ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "status $status, expected $expected_status and: $expected" "output: $out"
  fi
}

echo "=== gascity install versions ==="
_expect "default installs the pinned compatibility set" 0 "Installing Gas City 1.5.3"
_expect "default Beads comes from the compatibility matrix" 0 "Installing Beads 1.3.2"
_expect "default Dolt comes from the compatibility matrix" 0 "Installing Dolt 2.6.0"
_expect "an earlier mapped release keeps its own Dolt" 0 "Installing Dolt 2.1.7" TAXIWAY_SET_VERSION=1.5.0
_expect "v-prefixed exact versions are accepted" 0 "Installing Gas City 1.5.0" TAXIWAY_SET_VERSION=v1.5.0
_expect "latest is rejected for reproducibility" 1 "must be an exact release" TAXIWAY_SET_VERSION=latest
_expect "unmapped version requires a Beads override" 1 "set --set beads-version=<version>" TAXIWAY_SET_VERSION=9.9.9
_expect "unmapped version requires a Dolt override" 1 "set --set dolt-version=<version>" TAXIWAY_SET_VERSION=9.9.9 TAXIWAY_SET_BEADS_VERSION=1.3.1
_expect "explicit overrides install an unmapped release" 0 "Installing Dolt 2.3.0" \
  TAXIWAY_SET_VERSION=9.9.9 TAXIWAY_SET_BEADS_VERSION=1.3.1 TAXIWAY_SET_DOLT_VERSION=2.3.0

# A lab that holds data refuses a version other than the default: both must agree.
script_default="$(sed -n 's/^DEFAULT_GASCITY_VERSION=//p' "$INSTALL_SH")"
manifest_default="$(awk '$1 == "-" { name = $3 } name == "version" && $1 == "default:" { gsub(/"/, "", $2); print $2 }' "$(dirname "$INSTALL_SH")/manifest.yaml")"
if [[ -n "$script_default" && "$script_default" == "$manifest_default" ]]; then
  _pass "the script and the manifest have the same default version"
else
  _fail "the script and the manifest have the same default version" "script: $script_default" "manifest: $manifest_default"
fi
# Without a digest, the installer only warns.
mapped_dolts="$(sed -n 's/.*mapped_dolt=\([0-9.]*\).*/\1/p' "$INSTALL_SH")"
[[ -n "$mapped_dolts" ]] || _fail "the script maps Dolt releases"
for release in $mapped_dolts; do
  for arch in amd64 arm64; do
    if grep -Eq "^ *${release//./\\.}/$arch\) expected=[0-9a-f]{64} ;;" "$INSTALL_SH"; then
      _pass "Dolt $release has a pinned digest for $arch"
    else
      _fail "Dolt $release has a pinned digest for $arch"
    fi
  done
done

_expect "plan disables Beads metrics" 0 "Disabling Beads anonymous usage metrics"

echo ""
echo "=== gascity install applies lab defaults to installed tools ==="
# Exact releases are already installed: no download happens, only the
# idempotent configuration, including the Beads metrics opt-out.
home="$(mktemp -d)"
trap 'rm -rf "$home"' EXIT
bin="$home/.local/bin"
mkdir -p "$bin"
for spec in "gc:1.5.3" "bd:bd version 1.3.2 (test)" "dolt:dolt version 2.6.0"; do
  name="${spec%%:*}"
  cat > "$bin/$name" <<EOF
#!/usr/bin/env bash
printf '%s %s\n' "$name" "\$*" >> "$home/calls.log"
[[ "\${1:-}" == version ]] && echo "${spec#*:}"
exit 0
EOF
  chmod +x "$bin/$name"
done
# Dolt prints an upgrade notice after its version; reading only the first line
# would kill it with SIGPIPE and fail the phase under pipefail.
cat > "$bin/dolt" <<EOF
#!/usr/bin/env bash
printf 'dolt %s\n' "\$*" >> "$home/calls.log"
if [[ "\${1:-}" == version ]]; then
  echo "dolt version 2.6.0"
  sleep 0.2
  echo "Warning: you are on an old version of Dolt. The newest version is 2.7.0."
fi
exit 0
EOF
# Process tools are present too, so no package is installed.
for name in lsof pgrep flock jq; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$bin/$name"
  chmod +x "$bin/$name"
done
for run in first second; do
  if HOME="$home" GIT_CONFIG_GLOBAL="$home/.gitconfig" bash "$INSTALL_SH" >"$home/$run.log" 2>&1; then
    _pass "installed releases are reused ($run run)"
  else
    _fail "installed releases are reused ($run run)" "$(cat "$home/$run.log")"
  fi
done
if [[ "$(grep -c '^bd metrics off$' "$home/calls.log")" == 2 ]]; then
  _pass "every install disables Beads metrics"
else
  _fail "every install disables Beads metrics" "$(cat "$home/calls.log")"
fi
if [[ "$(git config --file "$home/.gitconfig" beads.role)" == maintainer ]]; then
  _pass "sets the Beads role"
else
  _fail "sets the Beads role"
fi

echo ""
echo "=== gascity install keeps the Dolt release of a lab that holds data ==="
work="$home/work"
# run_install <dolt-version> [VAR=value...]: an install over the given Dolt
# release: empty when it cannot be read, "none" without Dolt. Any download fails, so only a kept set can succeed.
printf '#!/usr/bin/env bash\necho "download: $*" >&2\nexit 22\n' > "$bin/curl"
chmod +x "$bin/curl"
run_install() {
  local version="$1"
  shift
  if [[ "$version" == none ]]; then
    rm -f "$bin/dolt"
  else
    printf '#!/usr/bin/env bash\n[[ "${1:-}" == version ]] && echo "%s"\nexit 0\n' "${version:+dolt version $version}" > "$bin/dolt"
    chmod +x "$bin/dolt"
  fi
  env HOME="$home" GIT_CONFIG_GLOBAL="$home/.gitconfig" TAXIWAY_LAB=demo TAXIWAY_CITY_DIR="$work/gc" "$@" bash "$INSTALL_SH" 2>&1
}
_expect_install() {
  local test_name="$1" expected_status="$2" expected="$3" out status
  shift 3
  set +e
  out="$(run_install "$@")"
  status=$?
  set -e
  if [[ "$status" == "$expected_status" && "$out" == *"$expected"* ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "status $status, expected $expected_status and: $expected" "output: $out"
  fi
}
# The lab was made with an earlier set.
printf '#!/usr/bin/env bash\necho 1.5.0\n' > "$bin/gc"
printf '#!/usr/bin/env bash\necho "bd version 1.3.1 (test)"\n' > "$bin/bd"
kept="Keeping Gas City 1.5.0, Beads 1.3.1, Dolt"
warning="Another Dolt release may change that data for good: use a new lab for it."
mkdir -p "$work/gc"
_expect_install "a newer installed Dolt is not moved down" 0 "$kept 2.7.0" 2.7.0
_expect_install "an older installed Dolt is not moved up" 0 "$kept 2.1.7" 2.1.7
_expect_install "only the release that differs is reported, with the warning" 0 "$kept 2.2.0: this lab already holds data
  Not applied: Dolt 2.1.7
  $warning" 2.2.0 TAXIWAY_SET_VERSION=1.5.0
_expect_install "an explicit dolt-version moves Dolt" 22 "Installing Dolt 2.6.0" 2.2.0 TAXIWAY_SET_DOLT_VERSION=2.6.0
_expect_install "an unknown Dolt release under data is refused" 1 "its Dolt release is unknown; name the release that wrote it: taxiway up demo" ""
_expect_install "a plan announces the kept set" 0 "$kept 2.2.0" 2.2.0 TAXIWAY_EXECUTION_MODE=plan TAXIWAY_PLAN_INSPECTION=available
_expect_install "an explicit beads-version still applies" 22 "Installing Beads 1.4.0" 2.2.0 TAXIWAY_SET_BEADS_VERSION=1.4.0
_expect_install "another explicit version applies on the current Dolt" 22 "Installing Gas City 9.9.9" 2.2.0 \
  TAXIWAY_SET_VERSION=9.9.9 TAXIWAY_SET_BEADS_VERSION=1.3.1 TAXIWAY_SET_DOLT_VERSION=2.2.0
# Installed releases that differ from the default set.
cp "$bin/gc" "$home/gc.default"
cp "$bin/bd" "$home/bd.default"
printf '#!/usr/bin/env bash\necho 1.4.9\n' > "$bin/gc"
printf '#!/usr/bin/env bash\necho "bd version 1.2.9 (test)"\n' > "$bin/bd"
_expect_install "an older installed set is kept whole" 0 "Keeping Gas City 1.4.9, Beads 1.2.9, Dolt 2.0.0" 2.0.0
_expect_install "the default release is reported as not applied" 0 "Not applied: Gas City 1.5.3, Beads 1.3.2, Dolt 2.6.0" 2.0.0 TAXIWAY_SET_VERSION=1.5.3
_expect_install "another explicit version is refused" 1 "holds data used with Dolt 2.0.0: use a new lab for it." 2.0.0 TAXIWAY_SET_VERSION=1.5.0
# The command in a refusal must leave every release as it is, whatever was saved.
_expect_way_back() { # <test name> <Gas City> <Beads> <Dolt> [unreadable-dolt] [VAR=value...]
  local test_name="$1" gascity="$2" beads="$3" dolt="$4" out command setting name shown="$4"
  local settings=()
  shift 4
  if [[ "${1:-}" == unreadable-dolt ]]; then
    shown=""
    shift
  fi
  printf '#!/usr/bin/env bash\necho %s\n' "$gascity" > "$bin/gc"
  printf '#!/usr/bin/env bash\necho "bd version %s (test)"\n' "$beads" > "$bin/bd"
  out="$(run_install "$shown" "$@")" || true
  command="$(sed -n 's/.*: \(taxiway up demo --set .*\)$/\1/p' <<<"$out")"
  command="${command//<version>/$dolt}" # the user names the Dolt release
  for setting in $(grep -oE '[a-z-]+=[^ ]+' <<<"$command"); do
    name="$(tr 'a-z-' 'A-Z_' <<<"${setting%%=*}")"
    settings+=("TAXIWAY_SET_$name=${setting#*=}")
  done
  # The saved settings stay, except those that the command names.
  if [[ -n "$command" ]] && out="$(run_install "$dolt" "$@" "${settings[@]}")" && [[ "$out" != *"Installing "* &&
    "$out" == *"Gas City $gascity already installed"* && "$out" == *"Beads $beads already installed"* && "$out" == *"Dolt $dolt already installed"* ]]; then
    _pass "$test_name"
  else
    _fail "$test_name" "command: $command" "$out"
  fi
}
_expect_way_back "the way back keeps an older set" 1.4.9 1.2.9 2.0.0 TAXIWAY_SET_VERSION=1.5.0
_expect_way_back "the way back keeps a newer Beads that was asked for" 1.5.3 1.4.0 2.6.0 \
  TAXIWAY_SET_VERSION=1.5.0 TAXIWAY_SET_BEADS_VERSION=1.4.0
_expect_way_back "the way back keeps a newer Beads when another one is saved" 1.5.3 1.4.0 2.6.0 \
  TAXIWAY_SET_VERSION=1.5.0 TAXIWAY_SET_BEADS_VERSION=1.3.1
_expect_no_command() { # <test name>: version 1.5.0 is refused, and no command is given
  local out
  if ! out="$(run_install 2.0.0 TAXIWAY_SET_VERSION=1.5.0)" && [[ "$out" == *"use a new lab for it"* &&
    "$out" == *"--clear-set version removes it"* && "$out" != *"taxiway up"* && "$out" != *"Installing "* ]]; then
    _pass "$1"
  else
    _fail "$1" "$out"
  fi
}
_expect_way_back "naming an unknown Dolt release moves nothing else" 1.5.0 1.3.1 2.1.7 unreadable-dolt
_expect_way_back "naming an unknown Dolt release keeps a newer Beads" 1.5.3 1.4.0 2.6.0 unreadable-dolt \
  TAXIWAY_SET_BEADS_VERSION=1.3.1
printf '#!/usr/bin/env bash\nexit 1\n' > "$bin/bd"
_expect_install "a release that will not be kept is announced" 1 "Its Beads release is unknown too: the saved release, or else the default one, will be installed" ""
printf '#!/usr/bin/env bash\nexit 1\n' > "$bin/gc"
printf '#!/usr/bin/env bash\necho "bd version 1.3.1 (test)"\n' > "$bin/bd"
_expect_no_command "another explicit version is refused when Gas City is unknown"
printf '#!/usr/bin/env bash\nexit 1\n' > "$bin/bd"
_expect_no_command "another explicit version is refused when Gas City and Beads are unknown"
_expect_install "both releases that will not be kept are announced" 1 "Its Gas City and Beads release is unknown too" ""
printf '#!/usr/bin/env bash\necho "bd version 1.3.1 (test)"\n' > "$bin/bd"
printf '#!/usr/bin/env bash\necho 1.5.0\n' > "$bin/gc"
_expect_install "a saved dolt-version alone moves Beads" 22 "Installing Beads 1.3.2" 2.1.7 TAXIWAY_SET_DOLT_VERSION=2.1.7
printf '#!/usr/bin/env bash\necho "bd version 1.3.2 (test)"\n' > "$bin/bd"
_expect_install "a saved dolt-version alone moves Gas City" 22 "Installing Gas City 1.5.3" 2.1.7 TAXIWAY_SET_DOLT_VERSION=2.1.7
printf '#!/usr/bin/env bash\necho 1.4.9\n' > "$bin/gc"
printf '#!/usr/bin/env bash\nexit 1\n' > "$bin/bd"
_expect_no_command "no way back is given when a release is unknown"
printf '#!/usr/bin/env bash\necho "bd version 1.2.9 (test)"\n' > "$bin/bd"
_expect_install "another explicit version applies with the current Dolt named" 22 "Installing Beads 1.3.1" 2.0.0 \
  TAXIWAY_SET_VERSION=1.5.0 TAXIWAY_SET_DOLT_VERSION=2.0.0
mv "$home/gc.default" "$bin/gc"
mv "$home/bd.default" "$bin/bd"
rm -rf "$work/gc"
mkdir -p "$work/project"
_expect_install "a workspace without a city counts as data" 0 "$kept 2.2.0" 2.2.0
rm -rf "$work/project"
# Without Dolt, PATH leaves out a Dolt of the machine that runs the tests.
no_dolt_path="$bin:/usr/bin:/bin"
mkdir -p "$work/project/.git"
_expect_install "a plain clone without Dolt is not data" 22 "Installing Dolt 2.6.0" none PATH="$no_dolt_path"
touch "$work/project/city.toml"
_expect_install "a city.toml inside a clone is not data" 22 "Installing Dolt 2.6.0" none PATH="$no_dolt_path"
mkdir -p "$work/project/.beads"
_expect_install "a .beads directory without a database is not data" 22 "Installing Dolt 2.6.0" none PATH="$no_dolt_path"
mkdir -p "$work/project/.beads/dolt/.dolt"
_expect_install "a database without Dolt is refused" 1 "its Dolt release is unknown" none PATH="$no_dolt_path"
rm -rf "$work/project"
mkdir -p "$work/gc"
touch "$work/gc/city.toml"
_expect_install "a city without Dolt is refused" 1 "its Dolt release is unknown" none PATH="$no_dolt_path"
rm -rf "$work/gc"
touch "$work/.taxiway-phase" "$work/.gitkeep"
_expect_install "a lab without data gets the default Dolt" 22 "Installing Dolt 2.6.0" 2.2.0
if [[ "$(id -u)" != 0 ]]; then
  chmod 000 "$work"
  _expect_install "an unreadable work directory counts as data" 0 "$kept 2.2.0" 2.2.0
  chmod 700 "$work"
fi
mkdir -p "$work/gc"
mv "$bin/gc" "$home/gc.default"
_expect_install "a tool that is not installed is not reported as kept" 22 "Keeping Beads 1.3.1, Dolt 2.2.0:" 2.2.0 PATH="$no_dolt_path"
mv "$home/gc.default" "$bin/gc"
rm -rf "$work"
_expect_install "a missing work directory holds no data" 22 "Installing Dolt 2.6.0" none PATH="$no_dolt_path"

echo ""
echo "Results: $pass passed, $fail failed"
[[ $fail -eq 0 ]]
