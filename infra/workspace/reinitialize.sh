#!/usr/bin/env bash
# Guard for `taxiway start --force`, which deletes an orchestrator's directory
# and creates it again. Sourced by the start scripts that support it.

_taxiway_count_lines() {
    printf '%s' "$1" | grep -c '' || true
}

# taxiway_unpushed_git_work <dir> prints one line for each Git repository or
# worktree below <dir> that would lose work with it, or that Git cannot read.
# Files that Git ignores are not listed.
taxiway_unpushed_git_work() {
    local dir="$1" root entry repo git common changes commits stashes
    root="$(cd "$dir" && pwd -P)"
    while IFS= read -r entry; do
        repo="${entry%/.git}"
        # An explicit --git-dir keeps Git from answering for a parent repository.
        git=(git --no-optional-locks -c core.fsmonitor=false --git-dir="$entry" --work-tree="$repo")
        if ! changes="$("${git[@]}" status --porcelain --untracked-files=all 2>/dev/null)" ||
            ! common="$("${git[@]}" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" ||
            ! common="$(cd "$common" 2>/dev/null && pwd -P)"; then
            printf '  - %s: could not be checked\n' "$repo"
            continue
        fi
        local revisions=()
        if "${git[@]}" rev-parse --quiet --verify HEAD >/dev/null 2>&1; then
            revisions=(HEAD)
        fi
        stashes=""
        case "$common/" in
            "$root"/*)
                revisions+=(--branches --not --remotes)
                stashes="$("${git[@]}" stash list 2>/dev/null)" || stashes="unreadable"
                ;;
            *)
                # A worktree of a clone kept elsewhere, which keeps its branches
                # and stashes.
                revisions+=(--not --branches --remotes)
                ;;
        esac
        if ! commits="$("${git[@]}" log --format=%h "${revisions[@]}" 2>/dev/null)"; then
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
