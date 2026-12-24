#!/usr/bin/env bash
# Guard for `taxiway start --force`, which deletes an orchestrator's directory
# and creates it again. Sourced by the start scripts that support it.

_taxiway_count_lines() {
    printf '%s' "$1" | grep -c '' || true
}

# taxiway_unpushed_git_work <dir> prints one line for each Git repository or
# worktree below <dir> that holds work no remote has, or that Git cannot read.
taxiway_unpushed_git_work() {
    local dir="$1" entry repo changes commits stashes
    while IFS= read -r entry; do
        repo="${entry%/.git}"
        # An explicit --git-dir keeps Git from answering for a parent repository.
        if ! changes="$(git --git-dir="$entry" --work-tree="$repo" status --porcelain 2>/dev/null)" ||
            ! commits="$(git --git-dir="$entry" log --format=%h HEAD --branches --not --remotes 2>/dev/null)" ||
            ! stashes="$(git --git-dir="$entry" stash list 2>/dev/null)"; then
            printf '  - %s: could not be checked\n' "$repo"
            continue
        fi
        if [[ -n "$changes$commits$stashes" ]]; then
            printf '  - %s: uncommitted files: %s, commits not pushed: %s, stashes: %s\n' "$repo" \
                "$(_taxiway_count_lines "$changes")" "$(_taxiway_count_lines "$commits")" "$(_taxiway_count_lines "$stashes")"
        fi
    done < <(find "$dir" -name node_modules -prune -o -name .git -print -prune 2>/dev/null | sort)
}

# taxiway_confirm_reinitialize <name> <dir> <contents> says what the deletion of
# <dir> loses. It fails, before anything is deleted, unless the user confirmed.
# Task data is always at stake and Git does not see it, so a directory without
# unpushed Git work needs the confirmation too.
taxiway_confirm_reinitialize() {
    local name="$1" dir="$2" contents="$3" unpushed
    if [[ ! -d "$dir" || -z "$(ls -A "$dir")" ]]; then
        return 0
    fi
    printf '\n--force deletes the %s at %s: %s.\n' "$name" "$dir" "$contents"
    unpushed="$(taxiway_unpushed_git_work "$dir")"
    if [[ -n "$unpushed" ]]; then
        printf 'Git work in it that is not on a remote:\n%s\n' "$unpushed"
    fi
    if [[ "${TAXIWAY_FORCE_CONFIRMED:-false}" == "true" ]]; then
        return 0
    fi
    if taxiway_is_plan; then
        printf 'Without --yes, nothing is deleted and the command stops.\n'
        return 0
    fi
    {
        printf 'ERROR: nothing was deleted. To delete it and start again: taxiway start %s --force --yes\n' "${TAXIWAY_LAB:-<lab>}"
        printf '       To restart without deleting it: taxiway up %s --from start --force\n' "${TAXIWAY_LAB:-<lab>}"
    } >&2
    return 1
}
