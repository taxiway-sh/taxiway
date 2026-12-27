#!/usr/bin/env bash
# workspace-clone.sh — shared helper for workspace phase scripts.
#
# Provides: workspace_clone()
#
# Clones TAXIWAY_REPO_URL into TAXIWAY_WORKSPACE_DIR (idempotent):
#   - If .git already present → fetch origin, then move the clone to TAXIWAY_REPO_REF
#     when it is set and the clone holds no work.
#   - If not present → git clone [--branch TAXIWAY_REPO_REF] TAXIWAY_REPO_URL TAXIWAY_WORKSPACE_DIR.
#
# Security: git is invoked with -c protocol.file.allow=never except for
# the Taxiway-managed file:///lab/git/*.git remotes of the lab.
#
# Environment variables consumed:
#   TAXIWAY_REPO_URL        (required) — git URL of the repository to clone.
#   TAXIWAY_REPO_REF        (optional) — branch, tag, or SHA to check out.
#   TAXIWAY_REPO_REF_GIVEN  (optional) — "true" when the current command names the ref.
#   TAXIWAY_WORKSPACE_DIR   (required) — destination path inside the lab.

_git_protocol_opts_for_url() {
    local url="$1"
    if [[ "$url" =~ ^file:///lab/git/[^/]+\.git$ ]]; then
        GIT_PROTOCOL_OPTS=(-c protocol.file.allow=always)
    else
        GIT_PROTOCOL_OPTS=(-c protocol.file.allow=never)
    fi
}

# _workspace_work <dir> prints what a move of the clone could hide or lose, as the
# end of a sentence, and nothing when there is no such work. In doubt, there is.
_workspace_work() {
    local dir="$1" git_dir state changes commits
    if ! git_dir="$(git -C "$dir" rev-parse --absolute-git-dir 2>/dev/null)"; then
        echo "Git cannot read it"
        return
    fi
    for state in MERGE_HEAD:merge rebase-merge:rebase rebase-apply:rebase \
        CHERRY_PICK_HEAD:cherry-pick REVERT_HEAD:revert sequencer:cherry-pick BISECT_LOG:bisect; do
        if [[ -e "$git_dir/${state%%:*}" ]]; then
            echo "a ${state#*:} is not finished in it"
            return
        fi
    done
    if ! changes="$(git -C "$dir" status --porcelain --untracked-files=no 2>/dev/null)" ||
        ! commits="$(git -C "$dir" rev-list --max-count=1 HEAD --not --remotes=origin --tags 2>/dev/null)"; then
        echo "Git cannot tell whether it holds work"
    elif [[ -n "$changes" ]]; then
        echo "it has changes that are not committed"
    elif [[ -n "$commits" ]]; then
        echo "it has commits that are not on origin"
    fi
}

# _workspace_is_at <dir> <ref> succeeds when the clone is already on that branch, or
# on that commit without a branch.
_workspace_is_at() {
    local branch
    if branch="$(git -C "$1" symbolic-ref --quiet --short HEAD 2>/dev/null)"; then
        [[ "$branch" == "${2#refs/heads/}" ]]
    else
        [[ "$(git -C "$1" rev-parse --verify --quiet "$2^{commit}" 2>/dev/null)" == "$(git -C "$1" rev-parse HEAD 2>/dev/null)" ]]
    fi
}

_workspace_where() {
    git -C "$1" symbolic-ref --quiet --short HEAD || git -C "$1" rev-parse --short HEAD
}

# _workspace_keep <dir> <ref> <reason> says that the clone was not touched. It fails
# when the current command asked for a ref that the clone is not on.
_workspace_keep() {
    if [[ "${TAXIWAY_REPO_REF_GIVEN:-}" == true ]] && ! _workspace_is_at "$1" "$2"; then
        echo "ERROR: $1 was left as it is, not moved to $2: $3." >&2
        echo "       To move it, save that work in the lab, then run: taxiway workspace ${TAXIWAY_LAB:-<lab>}" >&2
        echo "       To use the lab with the clone as it is: taxiway up ${TAXIWAY_LAB:-<lab>}" >&2
        return 1
    fi
    echo "WARN: $1 was left as it is, not updated to $2: $3." >&2
}

# _workspace_move <dir> <ref> moves a clone without work to the ref, then forward to
# what origin has. Git overwrites no file that it does not track, ignored ones too.
_workspace_move() {
    local dir="$1" ref="$2" work before after
    work="$(_workspace_work "$dir")"
    if [[ -n "$work" ]]; then
        _workspace_keep "$dir" "$ref" "$work"
        return
    fi
    before="$(_workspace_where "$dir")"
    # A hook can fail after the move.
    if ! git -C "$dir" checkout --quiet --no-overwrite-ignore "$ref" -- && ! _workspace_is_at "$dir" "$ref"; then
        _workspace_keep "$dir" "$ref" "Git refused, as said above"
        return
    fi
    after="$(_workspace_where "$dir")"
    [[ "$after" == "$before" ]] || echo "The clone was on $before; it is now on $ref"
    if git -C "$dir" symbolic-ref --quiet HEAD >/dev/null; then
        git -C "$dir" merge --quiet --ff-only --no-overwrite-ignore '@{upstream}' \
          || echo "WARN: could not fast-forward $dir — working tree may be behind" >&2
    fi
}

workspace_clone() {
    : "${TAXIWAY_REPO_URL:?workspace_clone: TAXIWAY_REPO_URL is required}"
    : "${TAXIWAY_WORKSPACE_DIR:?workspace_clone: TAXIWAY_WORKSPACE_DIR is required}"

    local git_opts
    _git_protocol_opts_for_url "$TAXIWAY_REPO_URL"
    git_opts=("${GIT_PROTOCOL_OPTS[@]}")

    mkdir -p "$(dirname "$TAXIWAY_WORKSPACE_DIR")"

    if [[ -d "$TAXIWAY_WORKSPACE_DIR/.git" ]]; then
        echo "Workspace already cloned at $TAXIWAY_WORKSPACE_DIR — fetching updates"
        if ! git -C "$TAXIWAY_WORKSPACE_DIR" remote get-url origin >/dev/null 2>&1; then
            _workspace_keep "$TAXIWAY_WORKSPACE_DIR" "${TAXIWAY_REPO_REF:-its source}" "it has no remote named origin"
            return
        fi
        # Another remote is the user's, and may not answer.
        git "${git_opts[@]}" -C "$TAXIWAY_WORKSPACE_DIR" fetch --prune origin || return 1
        if [[ -n "${TAXIWAY_REPO_REF:-}" ]]; then
            _workspace_move "$TAXIWAY_WORKSPACE_DIR" "$TAXIWAY_REPO_REF" || return 1
        fi
        return 0
    fi

    echo "Cloning $TAXIWAY_REPO_URL into $TAXIWAY_WORKSPACE_DIR"
    if [[ -n "${TAXIWAY_REPO_REF:-}" ]]; then
        git "${git_opts[@]}" clone --branch "$TAXIWAY_REPO_REF" "$TAXIWAY_REPO_URL" "$TAXIWAY_WORKSPACE_DIR"
    else
        git "${git_opts[@]}" clone "$TAXIWAY_REPO_URL" "$TAXIWAY_WORKSPACE_DIR"
    fi
}
