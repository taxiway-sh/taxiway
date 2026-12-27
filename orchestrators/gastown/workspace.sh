#!/usr/bin/env bash
# workspace.sh — workspace phase for gastown.
# Registers a rig and creates a crew member via Gas Town CLI.
# No-op when TAXIWAY_REPO_URL is not set.
#
# Environment variables consumed:
#   TAXIWAY_REPO_URL     (required to activate)
#   TAXIWAY_REPO_REF     (optional) — ref to checkout in the refinery after rig add
#   TAXIWAY_REPO_PATH    (optional) — ignored for gastown; emits a warning
#   TAXIWAY_RIG_NAME     (required) — rig name (= repoBasename)
#   TAXIWAY_CREW_NAME    (required) — crew member name (= lab name)
#   TAXIWAY_HQ_DIR       — Gas Town HQ directory (default /lab/work/gt)
#
# Environment variables exported (set for downstream phases):
#   TAXIWAY_WORKSPACE_DIR — crew working directory ($TAXIWAY_HQ_DIR/<rig>/crew/<crew>/)

set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"

# shellcheck source=../../infra/trace/events.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/trace/events.sh" 2>/dev/null || true
# shellcheck source=../../infra/commands/steps.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/commands/steps.sh"
# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

log() { printf '\n\033[1;34m[gastown-workspace]\033[0m %s\n' "$*"; }

if [[ -z "${TAXIWAY_REPO_URL:-}" ]]; then
    echo "No repo configured for this lab — skipping workspace phase"
    exit 0
fi

# If Taxiway prepared an isolated workspace repo, use it as the fallback Git
# remote. Prefer TAXIWAY_RIG_SOURCE_URL below when available so Gas Town can
# create the rig from the lab-local bare repository.
if [[ -n "${TAXIWAY_REPO_FORK_URL:-}" ]]; then
    TAXIWAY_REPO_URL="$TAXIWAY_REPO_FORK_URL"
    export TAXIWAY_REPO_URL
fi

: "${TAXIWAY_RIG_NAME:?TAXIWAY_RIG_NAME is required for gastown workspace}"
: "${TAXIWAY_CREW_NAME:?TAXIWAY_CREW_NAME is required for gastown workspace}"

# Defensive guard: names must be sanitised by buildBaseEnv before reaching here.
LC_ALL=C  # force byte-wise character class comparison in case statements
for _var in TAXIWAY_RIG_NAME TAXIWAY_CREW_NAME; do
    _val="${!_var:-}"
    case "$_val" in
        ""|*[!A-Za-z0-9_]*)
            printf 'ERROR: %s=%q contains characters forbidden by Gas Town (expected sanitised by buildBaseEnv)\n' "$_var" "$_val" >&2
            exit 1 ;;
    esac
done
unset _var _val

# Warn about unsupported --repo-path for gastown.
if [[ -n "${TAXIWAY_REPO_PATH:-}" ]]; then
    echo "WARN: --repo-path is ignored for gastown (sessions are rooted at crew/<name>/)" >&2
fi

HQ_DIR="${TAXIWAY_HQ_DIR:-/lab/work/gt}"
MARKER="$HQ_DIR/.taxiway-hq-initialized"

if taxiway_is_plan; then
    if taxiway_can_inspect && [[ -f "$MARKER" ]]; then
        log "Gas Town HQ already initialized at $HQ_DIR"
    else
        log "Initializing Gas Town HQ at $HQ_DIR"
    fi
    log "Applying Gas Town profile settings"
    log "Adding rig '$TAXIWAY_RIG_NAME' from ${TAXIWAY_RIG_SOURCE_URL:-$TAXIWAY_REPO_URL} when missing"
    if [[ -n "${TAXIWAY_REPO_REF:-}" ]]; then
        log "Checking out rig ref ${TAXIWAY_REPO_REF}"
    fi
    crew_dir="$HQ_DIR/$TAXIWAY_RIG_NAME/crew/$TAXIWAY_CREW_NAME"
    if taxiway_can_inspect && [[ -d "$crew_dir" ]]; then
        log "Crew workspace '$TAXIWAY_CREW_NAME' already exists"
    else
        log "Adding crew workspace '$TAXIWAY_CREW_NAME' for rig '$TAXIWAY_RIG_NAME'"
    fi
    taxiway_plan_detail "TAXIWAY_WORKSPACE_DIR=$crew_dir"
    exit 0
fi

# shellcheck source=../../infra/workspace/clone.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../infra/workspace/clone.sh"
lab_emit_event phase start

prepare_beads_dir() {
    mkdir -p "$HQ_DIR/.beads"
    chmod 700 "$HQ_DIR/.beads"
}

install_town_settings() {
    if [[ "${TAXIWAY_ORCH_PROFILE_CLEAR:-false}" == "true" ]]; then
        rm -f "$HQ_DIR/settings/config.json"
        return
    fi
    if [[ -f "${TAXIWAY_ORCH_PROFILE_DIR:-}/settings/config.json" ]]; then
        mkdir -p "$HQ_DIR/settings"
        cp "$TAXIWAY_ORCH_PROFILE_DIR/settings/config.json" "$HQ_DIR/settings/config.json"
    fi
}

# Initialisation paresseuse du HQ (workspace tourne AVANT start dans le pipeline)
if [[ ! -f "$MARKER" ]]; then
    echo "Initializing gastown HQ at $HQ_DIR (lazy init from workspace phase)"
    mkdir -p "$HQ_DIR"
    prepare_beads_dir
    gt install "$HQ_DIR" --git
    touch "$MARKER"
fi
install_town_settings

cd "$HQ_DIR"  # toutes les commandes gt ci-dessous héritent du cwd

# 1) Add the rig (idempotent: skip if already present).
rig_dir="$HQ_DIR/$TAXIWAY_RIG_NAME"
rig_source="${TAXIWAY_RIG_SOURCE_URL:-$TAXIWAY_REPO_URL}"
rigs="$(gastown_list_names gt rig list)" || {
    echo "ERROR: cannot list the rigs of $HQ_DIR. Check $HQ_DIR/mayor/rigs.json." >&2
    exit 1
}
if grep -Fxq "$TAXIWAY_RIG_NAME" <<<"$rigs"; then
    if [[ ! -e "$rig_dir" ]]; then
        echo "ERROR: Gas Town lists rig '$TAXIWAY_RIG_NAME', but $rig_dir is missing. To add it again, run 'cd $HQ_DIR && gt rig remove $TAXIWAY_RIG_NAME --force' in the lab, then the workspace phase." >&2
        exit 1
    fi
    # Collision check: the existing rig must come from the URL it would be added from
    existing_url=$(git -C "$rig_dir/refinery/rig" remote get-url origin 2>/dev/null || true)
    if [[ -z "$existing_url" ]]; then
        echo "WARN: cannot read which repository rig '$TAXIWAY_RIG_NAME' comes from: check the clone $rig_dir/refinery/rig. The rig is kept." >&2
    elif [[ "$existing_url" != "$rig_source" ]]; then
        echo "ERROR: the origin of rig '$TAXIWAY_RIG_NAME' is not the repository of lab '${TAXIWAY_LAB:-<lab>}'. The rig was kept." >&2
        echo "To see it, run in the lab: git -C $rig_dir/refinery/rig remote -v" >&2
        echo "If origin was changed, set it back to the lab's repository, in /lab/git. If the rig was added from another repository, save its work, run 'cd $HQ_DIR && gt rig shutdown $TAXIWAY_RIG_NAME && gt rig remove $TAXIWAY_RIG_NAME', and move $rig_dir away. Then run the workspace phase again." >&2
        exit 1
    fi
    echo "Rig '$TAXIWAY_RIG_NAME' already registered — skipping 'gt rig add'"
elif [[ -e "$rig_dir" ]]; then
    case "$TAXIWAY_RIG_NAME" in
        mayor|deacon|plugins|settings|daemon|logs)
            echo "ERROR: Gas Town keeps its own files in $rig_dir: a repository of this name cannot be a rig. Use one with another name." >&2 ;;
        *)
            echo "ERROR: $rig_dir exists, but Gas Town does not list it as a rig. The directory was kept. Check $HQ_DIR/mayor/rigs.json, and move the directory away if it holds nothing you need." >&2 ;;
    esac
    exit 1
else
    echo "Adding rig '$TAXIWAY_RIG_NAME' from $rig_source"
    # Configure git identity if not set (required by gt rig add internal commits)
    if [[ -z "$(git config --global user.email 2>/dev/null)" ]]; then
        git config --global user.email "${TAXIWAY_CREW_NAME}@taxiway.local"
        git config --global user.name "${TAXIWAY_CREW_NAME}"
    fi
    # gt rig add clones the repo into ~/gt/<name>/refinery/rig/
    gt rig add "$TAXIWAY_RIG_NAME" "$rig_source"
fi

# 2) Checkout the requested ref if provided.
if [[ -n "${TAXIWAY_REPO_REF:-}" ]]; then
    refinery_dir="$HQ_DIR/$TAXIWAY_RIG_NAME/refinery/rig"
    if [[ -d "$refinery_dir/.git" ]]; then
        git -c protocol.file.allow=never -C "$refinery_dir" fetch --all --prune
        # Note: for a SHA or tag this produces a detached HEAD — intentional
        # for reproducible benchmark runs.
        git -c protocol.file.allow=never -C "$refinery_dir" checkout "$TAXIWAY_REPO_REF"
    else
        echo "WARN: refinery dir not found at $refinery_dir — skipping ref checkout" >&2
    fi
fi

# 3) Provision the crew workspace (idempotent).
# `gt crew add` creates the crew directory under ~/gt/<rig>/crew/<name>/.
# `gt crew start` launches an interactive Claude agent and must NOT be called
# here — that is the responsibility of start.sh (tmux session launch).
crew_dir="$rig_dir/crew/$TAXIWAY_CREW_NAME"
crews="$(gastown_list_names gt crew list --rig "$TAXIWAY_RIG_NAME")" || {
    echo "ERROR: cannot list the crew of rig '$TAXIWAY_RIG_NAME'" >&2
    exit 1
}
if grep -Fxq "$TAXIWAY_CREW_NAME" <<<"$crews"; then
    # Gas Town lists any directory of crew/; gt crew add writes this file last.
    if [[ ! -e "$crew_dir/state.json" ]]; then
        echo "ERROR: The creation of crew '$TAXIWAY_CREW_NAME' may not have finished: $crew_dir/state.json is missing. The directory was kept." >&2
        echo "If the clone is complete, for example after a git clean, run in the lab: echo '{}' > $crew_dir/state.json" >&2
        echo "Otherwise save its work and move $crew_dir away. Then run the workspace phase again." >&2
        exit 1
    fi
    echo "Crew '$TAXIWAY_CREW_NAME' already exists — skipping 'gt crew add'"
elif [[ -e "$crew_dir" ]]; then
    echo "ERROR: $crew_dir exists, but Gas Town does not list it as a crew. The directory was kept. Move the directory away if it holds nothing you need." >&2
    exit 1
else
    echo "Adding crew workspace '$TAXIWAY_CREW_NAME' for rig '$TAXIWAY_RIG_NAME'"
    gt crew add "$TAXIWAY_CREW_NAME" --rig "$TAXIWAY_RIG_NAME"
fi

# 4) Export TAXIWAY_WORKSPACE_DIR using HQ_DIR (resolved above from TAXIWAY_HQ_DIR or auto-detected default).
export TAXIWAY_WORKSPACE_DIR="$crew_dir"
echo "TAXIWAY_WORKSPACE_DIR=$TAXIWAY_WORKSPACE_DIR"

lab_emit_event phase done
