#!/usr/bin/env bash
# Drive the manifests in real checkouts. No client, API or model credentials.
set -euo pipefail

FLOW="$(cd "$(dirname "$0")/../.." && pwd -P)" || exit 1
fixture="$(mktemp -d /var/tmp/cenci-guidance.XXXXXXXX)" || exit 1
trap 'rm -rf -- "$fixture"' EXIT
export HOME="$fixture/home" GIT_CONFIG_NOSYSTEM=1 PLUGIN_ROOT="$FLOW" CLAUDE_PLUGIN_ROOT="$FLOW"
unset GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE GIT_INDEX_FILE CENCI_CODEX_HOOK_CAPTURE_DIR
unset GIT_CONFIG GIT_CONFIG_COUNT GIT_CONFIG_GLOBAL GIT_CONFIG_PARAMETERS GIT_OBJECT_DIRECTORY
ln -s "$FLOW" "$fixture/plugin with spaces"
export PLUGIN_ROOT="$fixture/plugin with spaces" CLAUDE_PLUGIN_ROOT="$fixture/plugin with spaces"
marker=DO_NOT_ECHO_c8a17
main="$fixture/$marker main"
work="$main/.worktrees/$marker feature"
unconfigured="$fixture/elsewhere"
mkdir -p "$main/.cenci" "$HOME"
git init -q "$unconfigured"
git init -q "$main"
printf '{}\n' > "$main/.cenci/config.json"
printf 'hello\n' > "$main/source.txt"
git -C "$main" add .
git -C "$main" -c user.email=fixture@example.invalid -c user.name=fixture commit -qm seed
git -C "$main" worktree add -q -b fixture "$work"
mkdir "$work/subdir"
fail() { echo "FAIL: $client $*" >&2; exit 1; }

# Each handler runs in a separate process as in the two clients. Collect
# additionalContext, ignoring unrelated setup hints, never stderr or stdout
# that the client would not inject into its model context.
deliver() {
    local cwd="$1" event="$2" source="$3" payload command output context count=0
    payload="$(jq -cn --arg e "$event" --arg s "$source" --arg c "${4:-$cwd}" --arg m "$marker" \
        '{hook_event_name:$e,source:$s,cwd:$c,agent_type:"implementer",agent_id:$m,verification:"active"}')"
    while IFS= read -r command; do
        output="$(cd "$cwd" && CANARY_STATUS=active bash -c "$command" <<<"$payload")" || fail "$event command failed"
        if ! context="$(jq -er --arg e "$event" \
            '.hookSpecificOutput | select(.hookEventName==$e) | .additionalContext | select(contains("Cenci guards"))' \
            <<<"$output" 2>/dev/null)"; then continue; fi
        [[ -n "$context" ]] || continue
        count=$((count+1))
        [[ "$context" != *"$marker"* && "$context" != *"active"* && ${#context} -le 540 ]] || fail "$event unsafe context"
        [[ "$context" == *"installed"* && "$context" == *"verification unknown"* ]] || fail "$event inherited parent trust"
        [[ "$context" == *"sensitive"* && "$context" == *"absolute"* && "$context" == *"$edit"* && "$context" == *"$read"* ]] || fail "$event omits policy or alternative"
        if [[ "$client" == codex && "$context" == *"Configured"* ]]; then
            [[ "$context" == *"cenci workflows"* && "$context" == *"live canary"* ]] || fail "$event omits workflow preflight"
            [[ "$context" == *"guard-canary.sh plan"*"attempt each listed"*"test .env"*"main"*"once"*"Expect denial"* ]] || fail "$event omits scoped canary attempts"
            [[ "$context" == *"approved-plan.md"* && "$context" == *"Never implement from the attachment."* ]] || fail "$event omits approval boundary"
        else
            [[ "$context" != *"attempt each listed"* ]] || fail "$event unexpected probe exception"
        fi
        printf '%s\n' "$context"
    done < <(jq -r --arg e "$event" --arg s "$source" '
        .hooks[$e][]? | select((.matcher // "") as $m | $s | test($m)) | .hooks[].command' "$manifest")
    [[ "$count" == 1 ]] || fail "$event/$source delivered $count summaries"
}

decide() {
    local matcher="$1" payload="$2" expected="$3" advice="$4" calls=0 blocked=0 status output command
    while IFS= read -r command; do
        calls=$((calls+1))
        status=0
        output="$(cd "$work" && bash -c "$command" <<<"$payload" 2>&1)" || status=$?
        [[ "$output" != *"$marker"* ]] || fail "$matcher leaked input"
        case "$status" in
            0) [[ -z "$output" ]] || fail "$matcher noise on allow" ;;
            2) blocked=$((blocked+1))
               [[ "${output%%$'\n'*}" == *"$advice"* ]] || fail "$matcher missing first-line action" ;;
            *) fail "$matcher unexpected exit" ;;
        esac
    done < <(jq -r --arg m "$matcher" '.hooks.PreToolUse[] | select(.matcher==$m) | .hooks[].command' "$manifest")
    [[ "$calls" == 2 && "$blocked" == "$expected" ]] || fail "$matcher expected $expected denials in two guards"
}

for client in claude codex; do
    if [[ "$client" == claude ]]; then
        manifest="$FLOW/hooks/hooks.json"; edit=Edit; read=Grep
    else
        manifest="$FLOW/codex/hooks.json"; edit=apply_patch; read=rg
    fi
    start="$(deliver "$main" SessionStart startup)"
    [[ "$start" == *"main checkout"* && "$start" == *".worktrees/"* ]] || fail "main checkout writable"
    [[ "$(deliver "$main" SessionStart resume)" == "$start" ]] || fail "resume accumulated context"
    compact="$(deliver "$work/subdir" SessionStart compact)"
    [[ "$compact" == *"linked"* && "$compact" != "$start" ]] || fail "stale scope after compact"
    [[ "$(deliver "$work" SubagentStart implementer)" == "$compact" ]] || fail "new role differs"
    [[ "$(deliver "$main" SubagentStart custom)" == "$start" ]] || fail "new worker inherited linked scope"
    [[ "$(deliver "$work" SubagentStart custom "$main")" == *"scope unknown"* ]] || fail "ignored worker cwd mismatch"
    [[ "$(deliver "$work" SessionStart resume "$main")" == *"scope unknown"* ]] || fail "ignored resume cwd mismatch"
    git_dir="$(git -C "$work" rev-parse --absolute-git-dir)"
    skew="$(cd "$main" && GIT_DIR="$git_dir" GIT_WORK_TREE="$work" "$FLOW/hooks/scripts/guard-guidance.sh" "$client" summary)"
    [[ "$skew" == *"scope unknown"* ]] || fail "trusted another checkout from Git environment"
    # A quoted heredoc with JavaScript in Python. Never execute it. Exercise
    # both denials twice, then the native edit, in the same worker checkout.
    # shellcheck disable=SC2016 # Literal JavaScript backticks in a quoted Python body.
    printf -v script 'python3 -I - <<'\''PY'\''\nprint("x => `%s`")\nPY' "$marker"
    json="$(jq -cn --arg c "$script" --arg d "$work" '{hook_event_name:"PreToolUse", tool_name:"Bash",cwd:$d,tool_input:{command:$c}}')"
    for _ in 1 2; do
        decide Bash "$json" 2 'Edit or native patch'
    done
    for target in "$work/source.txt" "$main/source.txt" "$work/.env"; do
        json="$(jq -cn --arg tool "$edit" --arg t "$target" --arg m "$marker" --arg d "$work" '
            {hook_event_name:"PreToolUse",tool_name:$tool,cwd:$d,
             tool_input:(if $tool=="Edit" then {file_path:$t,old_string:"hello",new_string:$m}
                         else {command:("*** Begin Patch\n*** Update File: "+$t+"\n@@\n-hello\n+"+$m+"\n*** End Patch")} end)}')"
        if [[ "$target" == "$work/source.txt" ]]; then
            decide 'Write|Edit' "$json" 0 ''
        else
            decide 'Write|Edit' "$json" 1 'policy'
        fi
    done
    outside="$(deliver "$unconfigured" SessionStart startup)"
    [[ "$outside" == *"unconfigured"* && "$outside" != *"canary"* ]] || fail "unconfigured repo"
    legacy="$fixture/legacy-$client"
    git init -q "$legacy"
    mkdir "$legacy/.claude"
    printf '{}\n' > "$legacy/.claude/config.json"
    [[ "$(deliver "$legacy" SessionStart resume)" == "$start" ]] || fail "legacy config ignored"
    [[ "$(deliver "$fixture" SessionStart resume)" == *"scope unknown"* ]] || fail "outside Git"
    [[ "$(cd "$work" && "$FLOW/hooks/scripts/guard-guidance.sh" "$client" summary)" == "$compact" ]] || fail "refresh differs"
    # Missing tools cannot confer permission. Keep the delivery usable even
    # without jq, and the same restrictions when the guards actually run.
    for event in SessionStart SubagentStart; do
        command="$(jq -r --arg e "$event" '.hooks[$e][].hooks[].command | select(contains("guard-guidance"))' "$manifest")"
        output="$(cd "$work" && PATH="$fixture" /bin/bash -c "$command" </dev/null)"
        jq -e --arg e "$event" '.hookSpecificOutput | .hookEventName==$e and (.additionalContext | contains("verification failed") and contains("Do not write"))' \
            <<<"$output" >/dev/null || fail "missing tools"
        broken="$fixture/broken-$event-$client"
        mkdir "$broken"
        printf '#!/bin/sh\nprintf PRIVATE_FAILURE\nexit 1\n' > "$broken/jq"
        chmod +x "$broken/jq"
        output="$(cd "$work" && PATH="$broken:$PATH" /bin/bash -c "$command" </dev/null)"
        jq -e --arg e "$event" '.hookSpecificOutput | .hookEventName==$e and (.additionalContext | contains("verification failed"))' \
            <<<"$output" >/dev/null || fail "partial JSON from a broken tool"
        mkdir -p "$broken/hooks/scripts"
        cp "$FLOW/hooks/scripts/guard-guidance.sh" "$broken/hooks/scripts/"
        output="$(cd "$work" && PLUGIN_ROOT="$broken" CLAUDE_PLUGIN_ROOT="$broken" /bin/bash -c "$command" </dev/null)"
        jq -e '.hookSpecificOutput.additionalContext | contains("verification failed")' \
            <<<"$output" >/dev/null || fail "missing guard scripts"
    done
    # The plugin owns delivery. A fresh setup, existing custom role and
    # repeated template installation must all receive it just once.
    if [[ "$client" == codex ]]; then
        "$FLOW/codex/install-agents.sh" "$work" >/dev/null
        printf '\n# custom\n' >> "$work/.codex/agents/implementer.toml"
        "$FLOW/codex/install-agents.sh" "$work" >/dev/null
        grep -q '^# custom$' "$work/.codex/agents/implementer.toml" || fail "overwrote user role"
        if grep -Fq 'Cenci guards' "$work"/.codex/agents/*.toml; then fail "copied policy into role"; fi
        [[ "$(deliver "$work" SubagentStart implementer)" == "$compact" ]] || fail "upgrade changed worker"
    fi
    echo "$client guard guidance lifecycle passed"
done
