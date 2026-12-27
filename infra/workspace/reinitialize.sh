#!/usr/bin/env bash
# Guard for `taxiway start --force`, which deletes an orchestrator's directory
# and creates it again. Sourced by the start scripts that support it.

_taxiway_count_lines() {
    printf '%s' "$1" | grep -c '' || true
}

# taxiway_unpushed_git_work <dir> prints one line for each Git repository, bare
# or not, or worktree below <dir> that would lose work with it. It says so when
# it cannot tell. Files that Git ignores are not listed.
taxiway_unpushed_git_work() {
    local dir="$1" root found entry repo bare git common changes commits stashes revisions
    local incomplete=false
    root="$(cd "$dir" && pwd -P)"
    found="$(find "$dir" -name .git -print -prune -o -name HEAD -print 2>/dev/null)" || incomplete=true
    while IFS= read -r entry; do
        [[ -n "$entry" ]] || continue
        if [[ "$entry" == */HEAD ]]; then
            # A bare repository is a folder that holds HEAD, objects and refs.
            repo="${entry%/HEAD}"
            [[ -d "$repo/objects" && -d "$repo/refs" ]] || continue
            bare=true
            entry="$repo"
            git=(git --no-optional-locks -c core.fsmonitor=false --git-dir="$entry")
        else
            repo="${entry%/.git}"
            bare=false
            # An explicit --git-dir keeps Git from answering for a parent repository.
            git=(git --no-optional-locks -c core.fsmonitor=false --git-dir="$entry" --work-tree="$repo")
        fi
        changes=""
        if ! common="$("${git[@]}" rev-parse --path-format=absolute --git-common-dir 2>/dev/null)" ||
            ! common="$(cd "$common" 2>/dev/null && pwd -P)" ||
            { [[ "$bare" == false ]] && ! changes="$("${git[@]}" status --porcelain --untracked-files=all 2>/dev/null)"; }; then
            printf '  - %s: could not be checked\n' "$repo"
            continue
        fi
        revisions=()
        if "${git[@]}" rev-parse --quiet --verify HEAD >/dev/null 2>&1; then
            revisions=(HEAD)
        fi
        stashes=""
        case "$common/" in
            "$root"/*)
                revisions+=(--branches --not --remotes)
                if [[ "$bare" == true ]]; then
                    stashes="$("${git[@]}" for-each-ref --format='%(refname)' refs/stash 2>/dev/null)" || stashes="unreadable"
                else
                    stashes="$("${git[@]}" stash list 2>/dev/null)" || stashes="unreadable"
                fi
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
        if [[ -z "$changes$commits$stashes" ]]; then
            continue
        fi
        # A clone that does not track its remote, as git clone --bare makes them.
        if [[ -n "$commits" && -n "$("${git[@]}" remote 2>/dev/null)" &&
            -z "$("${git[@]}" for-each-ref --count=1 refs/remotes 2>/dev/null)" ]]; then
            commits="unknown"
        else
            commits="$(_taxiway_count_lines "$commits")"
        fi
        printf '  - %s: uncommitted files: %s, commits not pushed: %s, stashes: %s\n' "$repo" \
            "$(_taxiway_count_lines "$changes")" "$commits" "$(_taxiway_count_lines "$stashes")"
    done < <(printf '%s\n' "$found" | sort)
    if [[ "$incomplete" == true ]]; then
        printf '  - some folders could not be searched; the list may be incomplete\n'
    fi
}

# taxiway_confirm_reinitialize <name> <dir> <contents> [<advice>] says what the
# deletion of <dir> loses. It fails, before anything is deleted, unless the user
# confirmed. <advice> replaces the command that restarts without a deletion.
# Task data is always at stake and Git does not see it, so a directory without
# unpushed Git work needs the confirmation too.
taxiway_confirm_reinitialize() {
    local name="$1" dir="$2" contents="$3" advice="${4:-}" unpushed
    if [[ ! -d "$dir" || -z "$(ls -A "$dir")" ]]; then
        return 0
    fi
    printf '\n--force deletes the %s at %s: %s.\n' "$name" "$dir" "$contents"
    unpushed="$(taxiway_unpushed_git_work "$dir")"
    if [[ -n "$unpushed" ]]; then
        printf 'Git work in it that may be lost:\n%s\n' "$unpushed"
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
        printf '       %s\n' "${advice:-To restart without deleting it: taxiway up ${TAXIWAY_LAB:-<lab>} --from start --force}"
    } >&2
    return 1
}

# taxiway_reinitialize_refused <dir>: true when the command would stop because it
# lacks --yes, so that a plan announces nothing after that.
taxiway_reinitialize_refused() {
    [[ "${TAXIWAY_FORCE_CONFIRMED:-false}" != "true" && -d "$1" && -n "$(ls -A "$1")" ]]
}
