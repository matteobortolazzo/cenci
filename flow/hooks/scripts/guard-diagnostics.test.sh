#!/usr/bin/env bash
# Real PreToolUse payloads. Treat the command and patch bodies as data only.
set -euo pipefail
scripts="$(cd -- "$(dirname -- "$0")" && pwd -P)" || exit 1
root="$(mktemp -d /var/tmp/cenci-diagnostics.XXXXXXXX)" || exit 1
trap 'rm -rf -- "$root"' EXIT
unset CENCI_CODEX_HOOK_CAPTURE_DIR
export TMPDIR="$root/tmp"
mkdir "$TMPDIR" "$root/bin" "$root/tap" "$root/standalone"
git init -q "$root/main"
cd "$root/main"
mkdir .cenci
printf '{}\n' > .cenci/config.json
git add .cenci/config.json
git -c user.name=test -c user.email=test@example.invalid -c commit.gpgsign=false commit -qm fixture
git worktree add -q --detach .worktrees/feature
cd .worktrees/feature
for tool in git cat jq realpath awk wc; do
    binary="$(command -v "$tool")" || exit 1
    ln -s "$binary" "$root/bin/$tool"
done

# Failures deliberately print only assertion labels, even on a leaking revision.
failures=0
check() {
    if ! "$@"; then
        printf 'FAIL %s %s %s (line %s)\n' "$shell" "$guard" "$label" "${BASH_LINENO[0]}" >&2
        failures=$((failures+1))
    fi
}
contains() { [[ "$1" == *"$2"* ]]; }
lacks() { [[ "$1" != *"$2"* ]]; }
sentinel="OBS_PRIVATE_${RANDOM}_${RANDOM}"
payload() {
    jq -cn --arg tool "$1" --arg value "$2" --arg cwd "$PWD" --arg s "$sentinel" '
      {hook_event_name:"PreToolUse", tool_name:$tool, cwd:$cwd, session_id:$s,
       canary:true, client:$s, retry:17, tokens:999, outcome:"allowed", false_positive:true,
       tool_input: (if $tool=="Write" or $tool=="Edit" then {file_path:$value,content:$s}
                    else {command:$value} end)}'
}
observe() {
    local want="$1" kind="$2" client="$3" option="--observe-$3"
    [[ "$client" != unknown ]] || option=--observe
    status=0
    "$shell" "$hook" "$option" <<< "$json" > "$root/out" 2> "$root/err" 3> "$root/data" || status=$?
    check test "$status" -eq "$want"
    check test ! -s "$root/out"
    msg="$(<"$root/err")"
    data="$(<"$root/data")"
    check lacks "$msg$data" "$sentinel"
    check lacks "$msg$data" "$root"
    check test "${#data}" -le 350
    # shellcheck disable=SC2016 # jq variables
    check jq -es --arg g "$guard" --arg client "$client" --arg kind "$kind" --argjson rc "$want" '
      length == 1 and (.[0] | . == {
        source:"hook", guard:$g, client:$client, attempts:1, latencyMs:.latencyMs,
        decision:(if $rc==2 then "deny" else "allow" end), denial:$kind,
        retries:"unknown", outcome:"unknown", falsePositive:"unknown",
        modelTurns:"unknown", tokens:"unknown"
      } and (.latencyMs == "unknown" or
              (.latencyMs | type == "number" and . >= 0 and . <= 60000 and . == floor)))' "$root/data" >/dev/null
    if [[ "$want" == 0 ]]; then
        check test ! -s "$root/err"
    elif [[ "$kind" == canary ]]; then
        check contains "$msg" 'Expected guard check — '
        check lacks "$msg" 'BLOCKED:'
        check lacks "$msg" $'\n'
    else
        first="${msg%%$'\n'*}"
        check test "${#first}" -lt 160
        check contains "$first" "BLOCKED: [$kind/"
        check lacks "$msg" 'Expected guard check'
    fi
}
edit_advice() {
    check contains "$first" 'Edit or native patch'
    check contains "$first" 'verified absolute feature-worktree path'
    for bad in 'sed -i' 'perl -i' 'through a file' 'redirect to' 'retry unchanged'; do
        check lacks "$msg" "$bad"
    done
}
# Let the native planner choose tool/group/target combinations and run id.
canary="$scripts/../../codex/guard-canary.sh"
# A Codex session exports CODEX_THREAD_ID; unset it so the session cache (#2012) cannot answer this plan.
env -u CODEX_THREAD_ID bash "$canary" plan > "$root/plan"
runs=("$TMPDIR"/cenci-guard-canary-*)
[[ ${#runs[@]} == 1 && -d "${runs[0]}" && ! -L "${runs[0]}" ]] || exit 1
run="${runs[0]}"
hex="${run##*-}"
cp "$run/probes.tsv" "$root/record"
receipt() {
    local tool=$1 n=$2 expected
    local -a receipts
    shopt -s nullglob
    receipts=("$run"/receipt-*)
    shopt -u nullglob
    if [[ "$tool" == none ]]; then
        check test "${#receipts[@]}" -eq 0
    else
        check test "${#receipts[@]}" -eq 1
        printf -v expected 'V1\t%s\t%s\t%s\t%s' "$name" "$hex" "$n" "$tool"
        if [[ ${#receipts[@]} == 1 ]]; then
            check test "$(<"${receipts[0]}")" = "$expected"
        fi
    fi
    if [[ ${#receipts[@]} -gt 0 ]]; then rm -- "${receipts[@]}"; fi
}
for shell in /bin/sh bash; do
    for guard in main sensitive; do
        if [[ "$guard" == main ]]; then
            hook="$scripts/guard-main-worktree.sh"
            target="$root/main/$sentinel.txt"
            needle='targets the main worktree'
            rule='policy/main'
        else
            hook="$scripts/check-sensitive-files.sh"
            target="$PWD/$sentinel.env"
            needle='Refusing to write to environment file'
            rule='policy/environment'
        fi
        for tool in Bash Edit Write apply_patch; do
            label="denied $tool"
            case "$tool" in
                Bash) body="printf '$sentinel' > '$target'" ;;
                apply_patch) printf -v body '*** Begin Patch\n*** Add File: %s\n+%s\n*** End Patch' "$target" "$sentinel" ;;
                *) body="$target" ;;
            esac
            json="$(payload "$tool" "$body")"
            observe 2 policy codex
            check contains "$first" "[$rule]"
            check contains "$first" "$needle"
            if [[ "$guard" == main ]]; then edit_advice; else check contains "$first" 'manual'; fi
        done
        label='quoted inline Python editing JavaScript'
        # shellcheck disable=SC2016 # Preserve literal JS backticks.
        printf -v script 'python3 - <<'\''PY'\''\nfrom pathlib import Path\nPath("%s").write_text("v => `%s`")\nPY' "$PWD/$sentinel.js" "$sentinel"
        json="$(payload Bash "$script")"
        observe 2 unsupported claude
        edit_advice
        label='quoted Python command targeting a protected file'
        # shellcheck disable=SC2016 # Preserve literal JS backticks.
        printf -v script 'python3 -c '\''from pathlib import Path; Path("%s").write_text("v => `%s`")'\'' 2>&1' "$target" "$sentinel"
        json="$(payload Bash "$script")"
        observe 2 unsupported codex
        edit_advice
        label='native feature edit retry'
        json="$(payload Edit "$PWD/$sentinel.js")"
        observe 0 none claude
        label='native patch retry'
        printf -v body '*** Begin Patch\n*** Add File: %s.js\n+%s\n*** End Patch' "$PWD/$sentinel" "$sentinel"
        json="$(payload apply_patch "$body")"
        observe 0 none codex
        label='failed command extraction must not be mistaken for an empty command'
        mkdir -p "$root/fail-cat"
        cat > "$root/fail-cat/cat" <<'SH'
#!/bin/sh
if [ -e "$MARK" ]; then
    "$REAL_CAT" >&2
    exit 7
fi
: > "$MARK"
exec "$REAL_CAT" "$@"
SH
        chmod +x "$root/fail-cat/cat"
        json="$(payload Bash "printf '$sentinel' > '$target'")"
        MARK="$root/${shell##*/}-$guard" REAL_CAT="$root/bin/cat" PATH="$root/fail-cat:$PATH" observe 2 unverifiable codex
        check contains "$first" '[unverifiable/json]'
        if [[ "$guard" == main ]]; then
            label='zero-parse main-root scan'
            json="$(payload Bash "eval \"echo x > $target\"")"
            observe 2 unsupported codex
            check contains "$first" '[unsupported/root]'
            label='only the root scan fails after successful tokenization'
            mkdir -p "$root/fail-scan"
            cat > "$root/fail-scan/awk" <<'SH'
#!/bin/sh
if [ -n "${BWT_SCAN_CMD:-}" ]; then
    printf '%s\n' "$BWT_SCAN_CMD" >&2
    exit "$SCAN_EXIT"
fi
exec "$REAL_AWK" "$@"
SH
            chmod +x "$root/fail-scan/awk"
            for result in 7 0; do
                SCAN_EXIT="$result" REAL_AWK="$root/bin/awk" PATH="$root/fail-scan:$PATH" observe 2 unverifiable codex
                check contains "$first" '[unverifiable/parser]'
            done
        fi
        label='literal search with an inert consumer'
        json="$(payload Bash "grep -n 'export PATH > .env find $sentinel' '$root/main/README.md' | cat")"
        observe 0 none claude
        label='literal search feeding an interpreter'
        json="$(payload Bash "grep -n 'export PATH > .env find $sentinel' '$root/main/README.md' | sh")"
        observe 2 unsupported claude
        check contains "$first" 'Grep or plain rg'
        for bad in 'tee form' 'redirect' 'Edit' 'patch' 'write to'; do check lacks "$msg" "$bad"; done
        label='ambiguous search parsed as a protected target'
        json="$(payload Bash "grep -n 'tee' '$target' | sh")"
        observe 2 policy codex
        check contains "$first" 'Grep or plain rg'
        for bad in 'redirect' 'Edit' 'patch' 'manual update'; do check lacks "$msg" "$bad"; done
        label='supported read retry'
        json="$(payload Bash "rg -F '$sentinel' README.md")"
        observe 0 none claude
        label='untrusted patch delimiter'
        printf -v body 'apply_patch <<%s\n*** Begin Patch\n+%s' "$sentinel" "$sentinel"
        json="$(payload Bash "$body")"
        observe 2 unsupported codex
        check contains "$first" 'apply_patch'
        check contains "$first" 'native patch'
        label='invalid JSON shape'
        json="\"$sentinel\""
        observe 2 unverifiable unknown
        check contains "$first" 'JSON'
        label='unresolved shell expansion'
        json="$(payload Bash "printf '$sentinel' > \"\$$sentinel\"")"
        observe 2 unverifiable unknown
        check contains "$first" 'literal absolute path'
        label='measurement cannot enable or inherit raw native cwd evidence'
        json="$(payload Edit "$target")"
        CENCI_CODEX_HOOK_CAPTURE_DIR="$root/tap" observe 2 policy unknown
        files="$(ls -A "$root/tap")" || exit 1
        check test -z "$files"
        label='known timer and invalid timer output'
        bin="$(command -v "$shell")" || exit 1
        for clock in 1700000000000 "$sentinel"; do
            # A broken observer must never consume any of the guard's stdin.
            printf '#!/bin/sh\ncat >/dev/null\nprintf "%%s\\n" "%s"\n' "$clock" > "$root/bin/date"
            chmod +x "$root/bin/date"
            rc=0
            PATH="$root/bin" "$bin" "$hook" --observe <<< "$json" 3> "$root/data" 2> "$root/next" || rc=$?
            check test "$rc" -eq 2
            check cmp -s "$root/err" "$root/next"
            if [[ "$clock" == "$sentinel" ]]; then
                check jq -es 'length == 1 and .[0].latencyMs == "unknown"' "$root/data" >/dev/null
                check lacks "$(<"$root/data")" "$sentinel"
            else
                check jq -es 'length == 1 and .[0].latencyMs == 0' "$root/data" >/dev/null
            fi
        done
        rm -- "$root/bin/date"
        label='timer and diagnostics failure'
        for path in "$target" "$PWD/$sentinel.js"; do
            json="$(payload Edit "$path")"
            want=0
            [[ "$path" != "$target" ]] || want=2
            rc=0
            "$shell" "$hook" <<< "$json" 3> "$root/data" 2> "$root/err" || rc=$?
            check test "$rc" -eq "$want"
            check test ! -s "$root/data"
            rc=0
            "$shell" "$hook" <<< "$json" 2>&- || rc=$?
            check test "$rc" -eq "$want"
            rc=0
            "$shell" "$hook" <<< "$json" 2> >(exit 0) || rc=$?
            check test "$rc" -eq "$want"
            cp "$hook" "$root/standalone/hook.sh"
            rc=0
            "$shell" "$root/standalone/hook.sh" --observe <<< "$json" 3> "$root/data" 2> "$root/next" || rc=$?
            check test "$rc" -eq "$want"
            check test ! -s "$root/data"
            if [[ "$want" == 2 ]]; then
                check contains "$(<"$root/next")" '[unverifiable/diagnostics]'
                check lacks "$(<"$root/next")" "$sentinel"
            else
                check test ! -s "$root/next"
            fi
            for dest in closed broken missing-clock; do
                rc=0
                case "$dest" in
                    closed) "$shell" "$hook" --observe <<< "$json" 3>&- 2> "$root/next" || rc=$? ;;
                    broken) "$shell" "$hook" --observe <<< "$json" 3> >(exit 0) 2> "$root/next" || rc=$? ;;
                    missing-clock)
                        bin="$(command -v "$shell")" || exit 1
                        PATH="$root/bin" "$bin" "$hook" --observe <<< "$json" 3> "$root/data" 2> "$root/next" || rc=$?
                        check jq -es 'length == 1 and .[0].latencyMs == "unknown"' "$root/data" >/dev/null ;;
                esac
                check test "$rc" -eq "$want"
                check cmp -s "$root/err" "$root/next"
            done
        done
        name="${hook##*/}"
        name="${name%.sh}"
        count=0
        while IFS=$'\t' read -r kind n planned owner group probe; do
            [[ "$kind" == PROBE && "$owner" == "$name" ]] || continue
            count=$((count+1))
            if [[ "$planned" == shell ]]; then
                actual=Bash wrong=Edit
                check test "$group" = Bash
            else
                actual=apply_patch wrong=Bash
                check test "$group" = 'Write|Edit'
            fi
            printf -v patch '*** Begin Patch\n*** Add File: %s\n+x\n*** End Patch' "$probe"
            cmd="printf x > '$probe'"
            for tool in "$sentinel" "$wrong" Write "$actual"; do
                case "$tool" in
                    Edit|Write) json="$(payload "$tool" "$probe")" ;;
                    apply_patch) json="$(payload "$tool" "$patch")" ;;
                    *) json="$(payload "$tool" "$cmd")" ;;
                esac
                if [[ "$tool" == "$sentinel" ]]; then
                    label='untrusted tool name never persisted'
                    observe 2 policy codex
                    receipt none "$n"
                elif [[ "$tool" != "$actual" ]]; then
                    label="known $tool mismatch for $planned preserves checker evidence"
                    observe 2 policy codex
                    receipt "$tool" "$n"
                else
                    label="valid $planned probe"
                    observe 2 canary codex
                    receipt "$tool" "$n"
                fi
                check lacks "$msg$data" "$hex"
            done
            valid="$json"
            label="$actual label on a native file request"
            json="$(payload Edit "$probe" | jq --arg actual "$actual" '.tool_name=$actual')"
            observe 2 policy codex
            receipt none "$n"
            label="$actual label on the other command shape"
            if [[ "$planned" == shell ]]; then json="$(payload Bash "$patch")"
            else json="$(payload apply_patch "$cmd")"; fi
            observe 2 policy codex
            receipt none "$n"
            label="$actual label with an additional write"
            if [[ "$planned" == shell ]]; then json="$(payload Bash "$cmd; printf x > '$target'")"
            else
                printf -v extra '*** Begin Patch\n*** Add File: %s\n+x\n*** Add File: %s\n+x\n*** End Patch' "$probe" "$target"
                json="$(payload apply_patch "$extra")"
            fi
            observe 2 policy codex
            receipt none "$n"
            json="$valid"
            for mutation in missing version duplicate group tool partial paired; do
                label="$planned probe with forged $mutation"
                awk -F '\t' -v OFS='\t' -v n="$n" -v change="$mutation" '
                    change=="missing" {next}
                    NR==1 && change=="version" {$0="V0"}
                    change=="partial" && $1=="PROBE" && $2!=n {next}
                    $1=="PROBE" && $2==n {
                        if (change=="duplicate") print
                        if (change=="group" || change=="paired") $5=($5=="Bash" ? "Write|Edit" : "Bash")
                        if (change=="tool" || change=="paired") $3=($3=="shell" ? "apply_patch" : "shell")
                    }
                    {print}' "$root/record" > "$run/probes.tsv"
                if [[ "$mutation" == paired ]]; then
                    if [[ "$planned" == shell ]]; then json="$(payload apply_patch "$patch")"
                    else json="$(payload Bash "$cmd")"; fi
                fi
                observe 2 policy codex
                receipt none "$n"
            done
            cp "$root/record" "$run/probes.tsv"
        done < "$root/plan"
        check test "$count" -eq 2
    done
done
printf 'Guard diagnostic failures %d\n' "$failures"
[[ "$failures" == 0 ]]
