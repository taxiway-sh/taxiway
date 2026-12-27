#!/usr/bin/env bash
# workspace-clone.sh — shared helper for workspace phase scripts.
#
# Provides: workspace_clone()
#
# Clones TAXIWAY_REPO_URL into TAXIWAY_WORKSPACE_DIR (idempotent):
#   - If .git already present → fetch its remotes, then move the clone to TAXIWAY_REPO_REF
#     when it is set and the clone holds no work.
#   - If not present → git clone [--branch TAXIWAY_REPO_REF] TAXIWAY_REPO_URL TAXIWAY_WORKSPACE_DIR.
#
# Security: a clone or fetch runs with -c protocol.file.allow=never except for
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

# _workspace_has_commit <dir> succeeds when HEAD is a commit.
_workspace_has_commit() {
    git -C "$1" rev-parse --verify --quiet 'HEAD^{commit}' >/dev/null
}

# _workspace_work <dir> prints what a move of the clone could hide or lose, as the
# end of a sentence, and nothing when there is no such work. It fails when Git
# cannot tell. What the lab's tools changed or committed counts too.
_workspace_work() {
    local dir="$1" git_dir branch state changes commits
    git_dir="$(git -C "$dir" rev-parse --absolute-git-dir)" || return 1
    for state in "MERGE_HEAD:merge" "rebase-merge:rebase" "rebase-apply:rebase or git am" \
        "CHERRY_PICK_HEAD:cherry-pick" "REVERT_HEAD:revert" "sequencer:cherry-pick or revert" "BISECT_LOG:bisect"; do
        if [[ -e "$git_dir/${state%%:*}" ]]; then
            echo "a ${state#*:} is not finished in it"
            return 0
        fi
    done
    if ! _workspace_has_commit "$dir"; then
        # A new branch has no file yet; one that Git cannot resolve is damaged.
        branch="$(git -C "$dir" symbolic-ref HEAD)" || return 1
        if [[ -e "$git_dir/$branch" ]]; then
            echo "Git cannot resolve $branch" >&2
            return 1
        fi
    fi
    changes="$(git -C "$dir" status --porcelain --untracked-files=no)" || return 1
    if [[ -n "$changes" ]]; then
        echo "it has changes that are not committed"
        return 0
    fi
    _workspace_has_commit "$dir" || return 0
    commits="$(git -C "$dir" rev-list --max-count=1 HEAD --not --remotes=origin --tags)" || return 1
    [[ -z "$commits" ]] || echo "it has commits that are not on origin"
}

# _workspace_is_at <dir> <ref> succeeds when the clone is already on that branch, or
# on that commit without a branch.
_workspace_is_at() {
    local branch
    _workspace_has_commit "$1" || return 1
    if branch="$(git -C "$1" symbolic-ref --quiet --short HEAD)"; then
        [[ "$branch" == "${2#refs/heads/}" ]]
    else
        [[ "$(git -C "$1" rev-parse --verify --quiet "$2^{commit}")" == "$(git -C "$1" rev-parse HEAD)" ]]
    fi
}

_workspace_where() {
    git -C "$1" symbolic-ref --quiet --short HEAD || git -C "$1" rev-parse --short HEAD
}

# _workspace_keep <dir> <ref> <reason> says that the clone was not touched. It fails
# when the current command asked for a ref that the clone is not on. It advises no
# commit, stash or checkout: a move could then remove files that the tools need.
_workspace_keep() {
    if [[ "${TAXIWAY_REPO_REF_GIVEN:-}" == true ]] && ! _workspace_is_at "$1" "$2"; then
        echo "ERROR: $1 was left as it is, not moved to $2: $3." >&2
        echo "       To work on $2, use another lab: taxiway up <new-lab> --type <type> --repo <url> --repo-ref $2" >&2
        echo "       To use this lab with the clone as it is: taxiway up ${TAXIWAY_LAB:-<lab>}" >&2
        return 1
    fi
    echo "WARN: $1 was left as it is, not updated to $2: $3." >&2
}

# _workspace_move <dir> <ref> moves a clone without work to the ref, then forward to
# what origin has. Git overwrites no file that it does not track, ignored ones too.
_workspace_move() {
    local dir="$1" ref="$2" work before after
    if ! work="$(_workspace_work "$dir")"; then
        echo "ERROR: Git cannot read the clone in $dir; it was left as it is." >&2
        return 1
    fi
    if [[ -n "$work" ]]; then
        _workspace_keep "$dir" "$ref" "$work"
        return
    fi
    before="$(_workspace_where "$dir")"
    # A hook can fail after the move.
    if ! git -C "$dir" checkout --quiet --no-overwrite-ignore "$ref" -- && ! _workspace_is_at "$dir" "$ref"; then
        # Without a commit there are no files to start the lab with.
        _workspace_has_commit "$dir" || return 1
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

    local git_opts remotes
    _git_protocol_opts_for_url "$TAXIWAY_REPO_URL"
    git_opts=("${GIT_PROTOCOL_OPTS[@]}")

    mkdir -p "$(dirname "$TAXIWAY_WORKSPACE_DIR")"

    if [[ -d "$TAXIWAY_WORKSPACE_DIR/.git" ]]; then
        echo "Workspace already cloned at $TAXIWAY_WORKSPACE_DIR — fetching updates"
        remotes="$(git -C "$TAXIWAY_WORKSPACE_DIR" remote)" || return 1
        if grep -qx origin <<<"$remotes"; then
            git "${git_opts[@]}" -C "$TAXIWAY_WORKSPACE_DIR" fetch --prune origin || return 1
        else
            echo "WARN: $TAXIWAY_WORKSPACE_DIR has no remote named origin; it cannot be updated from its source" >&2
        fi
        # The other remotes are the user's, and may not answer.
        git "${git_opts[@]}" -C "$TAXIWAY_WORKSPACE_DIR" fetch --all --prune ||
            echo "WARN: a remote of $TAXIWAY_WORKSPACE_DIR other than origin could not be fetched" >&2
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
