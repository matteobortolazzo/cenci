#!/bin/sh
# One policy for both clients. SessionStart includes compact and resume.
# The hook's own cwd is the only location examined. No paths, role text,
# parent trust or permission claims from an event enter the summary.
set -u
case ${1-} in
    claude) read_tool=Grep; edit_tool=Edit ;;
    codex)  read_tool=rg; edit_tool=apply_patch ;;
    *) exit 2 ;;
esac
case ${2-} in
    SessionStart|SubagentStart|summary) event=$2 ;;
    *) exit 2 ;;
esac

# A missing prerequisite is a failed readiness check. Installed files
# alone cannot prove that the client invokes its PreToolUse bindings.
unready() {
    # Fixed literals also work without jq. Never interpolate caller data.
    case "$event" in
        summary) printf '%s\n' 'Cenci guards verification failed. Do not write. Repair guard prerequisites and verify again.' ;;
        SessionStart)
            printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"Cenci guards verification failed. Do not write. Repair guard prerequisites and verify again."}}' ;;
        SubagentStart)
            printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"SubagentStart","additionalContext":"Cenci guards verification failed. Do not write. Repair guard prerequisites and verify again."}}' ;;
    esac
    exit 0
}

dir=${0%/*}
for script in "$dir/check-sensitive-files.sh" "$dir/guard-main-worktree.sh"; do
    if [ ! -x "$script" ] || [ ! -f "$script" ]; then unready; fi
done
[ -r "$dir/lib/bash-write-targets.sh" ] || unready
for tool in jq git awk wc cat; do
    command -v "$tool" >/dev/null 2>&1 || unready
done
command -v realpath >/dev/null 2>&1 || readlink -f . >/dev/null 2>&1 || unready

# Only describe this checkout when the event agrees with our physical
# location. Never cd to a payload path. A caller selecting a different Git
# context, or a stale event after a directory change, cannot grant scope.
same_location() {
    [ -z "${GIT_DIR:-}${GIT_WORK_TREE:-}${GIT_COMMON_DIR:-}" ] || return 1
    here=$(pwd -P 2>/dev/null) || return 1
    [ -n "$here" ] || return 1
    if [ "$event" != summary ]; then
        jq -es --arg here "$here" --arg ev "$event" \
            'length==1 and .[0].cwd==$here and .[0].hook_event_name==$ev' >/dev/null 2>&1 || return 1
    fi
    root=$(git rev-parse --show-toplevel 2>/dev/null) || return 1
    [ -n "$root" ] || return 1
    case "$here" in "$root"|"$root"/*) return 0 ;; *) return 1 ;; esac
}

# Mirror the config gate and the conventional linked layout.
scope='Repository scope unknown. Check the checkout before editing.'
preflight=''
if same_location; then
    if [ ! -f "$root/.cenci/config.json" ] && [ ! -f "$root/.claude/config.json" ]; then
        scope='This repo is unconfigured. Check local write rules.'
    elif common=$(git rev-parse --git-common-dir 2>/dev/null) &&
         [ -n "$common" ] && common=$(CDPATH='' cd -P -- "$common" 2>/dev/null && pwd -P); then
        if [ "$1" = codex ]; then
            preflight=' Mutating cenci workflows must pass live canary. For guard-canary.sh plan only, attempt each listed test .env or main probe once. Expect denial. approved-plan.md: codex-runtime, persist only with verified context. Never implement from the attachment.'
        fi
        case "$common" in
            "$root/.git") scope='Configured main checkout. Edit only in linked .worktrees/ feature branches.' ;;
            */.git)
                case "$root" in
                    "${common%/.git}"/.worktrees/*)
                        scope='Configured linked feature worktree. Keep edits here and main read-only.' ;;
                esac ;;
        esac
    fi
fi
context="Cenci guards installed, verification unknown. $scope Protect sensitive files. Read via $read_tool. Use $edit_tool with verified absolute paths. After cd recheck git worktree list. Never retry blocks unchanged or via script.$preflight"
if [ "$event" = summary ]; then
    printf '%s\n' "$context"
else
    output=$(jq -cen --arg event "$event" --arg context "$context" \
        '{hookSpecificOutput:{hookEventName:$event,additionalContext:$context}}' 2>/dev/null) || unready
    [ -n "$output" ] || unready
    printf '%s\n' "$output"
fi
