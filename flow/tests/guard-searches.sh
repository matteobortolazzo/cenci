#!/usr/bin/env bash
# #1765. Shared by both PreToolUse suites, once per hook interpreter.
# Only the guard receives these command strings. Never run or log a payload.
set -euo pipefail
# A hook can inherit the caller's repository, object store or index.
unset "${!GIT_@}" TMPDIR CENCI_CODEX_HOOK_CAPTURE_DIR CDPATH GREP_OPTIONS RIPGREP_CONFIG_PATH
guard=$1
hook_shell=$(command -v "$2") || exit 1

# /tmp is intentionally exempt under the main-worktree policy.
fixture=$(mktemp -d /var/tmp/guard-searches.XXXXXX) || exit 1
trap 'rm -rf -- "${fixture}"' EXIT
main="${fixture}/main"
linked="${main}/.worktrees/topic"
git init -q "${main}"
mkdir -p "${main}/.cenci"
printf '{}\n' > "${main}/.cenci/config.json"
touch "${main}/README.md" "${main}/.env.example"
git -C "${main}" add -f .cenci/config.json README.md .env.example
git -C "${main}" -c user.name=Fixture -c user.email=fixture@example.invalid \
    -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -qm fixture
git -C "${main}" -c core.hooksPath=/dev/null worktree add -q --detach "${linked}"
locations=(main linked)
case "${guard##*/}" in
    check-sensitive-files.sh)
        git init -q "${fixture}/unconfigured"
        locations+=(unconfigured)
        policy='Refusing to write'
        ;;
    guard-main-worktree.sh)
        policy='targets the main worktree'
        ;;
    *) exit 1 ;;
esac

failures=0
cases=0
check_call() {
    local name=$1 expected=$2 payload=$3 marker=${4:-} rc=0 err matched=1
    err=$(cd "${cwd}" && printf '%s' "${payload}" | "${hook_shell}" "${guard}" 2>&1 >/dev/null) || rc=$?
    if [[ "${marker}" == unsupported ]]; then
        # A policy block or missing dependency also exits 2. Require the
        # syntax diagnostic, including its concise form on newer hooks.
        case "${err}" in
            'BLOCKED: '*'could not extract this Bash command'* | \
            'BLOCKED: '*'could not inspect this Bash command'* | \
            'BLOCKED: [unsupported/'*) ;;
            *) matched=0 ;;
        esac
    elif [[ -n "${marker}" && "${err}" != *"${marker}"* ]]; then
        matched=0
    fi
    if [[ "${rc}" -ne "${expected}" || "${matched}" -ne 1 ]]; then
        printf 'FAIL: %s %s %s %s (got exit %d, expected %d and marker %s)\n' \
            "${guard##*/}" "${client}" "${location}" "${name}" "${rc}" "${expected}" "${marker}" >&2
        failures=$((failures + 1))
    fi
    cases=$((cases + 1))
}

# Claude includes a description. Codex reports the session cwd and sends
# tool_input.command without a per-call workdir (see native-hooks.test.sh).
probe() {
    local payload
    payload=$(jq -cn --arg cwd "${cwd}" --arg cmd "$3" --arg client "${client}" '
        {hook_event_name:"PreToolUse", tool_name:"Bash", cwd:$cwd,
         tool_input:{command:$cmd}}
        | if $client == "claude" then .tool_input.description = "search fixture" else . end') || exit 1
    check_call "$1" "$2" "${payload}" "${4:-}"
}

for location in "${locations[@]}"; do
    case "${location}" in
        main) cwd=${main} ;;
        linked) cwd=${linked} ;;
        unconfigured) cwd="${fixture}/unconfigured" ;;
    esac
    target="${main}/README.md"
    if [[ "${guard##*/}" == check-sensitive-files.sh ]]; then
        target="${cwd}/.env"
        touch "${target}"
    fi
    # A benign-looking link in the feature tree may resolve to protected
    # main source. The sensitive-file policy must also check canonical names.
    alias_path="${linked}/alias-${location}"
    ln -s "${target}" "${alias_path}"
    for client in claude codex; do
        probe descriptor 0 "rg '.env' README.md 2>&1"
        probe redirect-text 0 "grep -n 'export PATH > .env' README.md"
        probe tee-example 0 "grep -n 'tee' .env.example"
        probe tee-relative 0 "grep -n 'tee' README.md"
        probe tee-absolute 0 "grep -n 'tee' ${main}/README.md"
        probe find-absolute 0 "rg 'find' ${main}/README.md 2>&1"
        probe awk-absolute 0 "rg 'awk' ${main}/README.md 2>&1"
        probe ordinary 0 "rg 'example' ${main}/README.md 2>&1"
        probe shell-text 0 "grep -nF 'echo x | tee .env && echo > .env' ${main}/README.md"
        probe multiple-inputs 0 "grep -Fn 'tee' ${main}/README.md .env.example 2>&1"

        # A quoted match is data, including after a second read-only filter.
        # Limit the pipe tail to consumers that cannot take output paths.
        probe search-cat 0 "rg 'find' ${main}/.env.example 2>&1 | cat"
        probe search-head 0 "rg -n -i 'find > .env | tee' '${main}/README.md' | head -n 25"
        probe search-tail 0 "grep -in \"tee\" \"${main}/README.md\" | tail -5"
        probe search-count 0 "rg -F 'tee' ${main}/README.md 2>/dev/null | wc -l"
        probe search-chain 0 "rg -n 'export PATH > .env find' ${main}/README.md | rg -v 'tee' | head -20"
        probe search-glob 0 "rg -n -g '*.sh' 'tee' '${main}' | grep -F 'example' | tail -n 3"
        probe search-context 0 "rg -n -C 2 'tee' ${main}/README.md | head"
        probe search-spaces 0 "grep -F 'tee' '${main}/a file' | wc -l"
        probe search-conflict 0 "rg -n '^<<<<<<<|^=======|^>>>>>>>|self\\.env' ${main}/README.md | head -n 8"
        probe search-batch 0 "rg -n 'tee' ${main}/README.md 2>/dev/null; grep 'find' ${main}/.env.example | head -5"
        probe search-batch-and 0 "rg -n 'find >' '${main}/README.md' && rg -F 'tee' '${main}/.env.example' | cat"
        probe search-batch-lines 0 "rg 'find' ${main}/.env.example | head -3"$'\n'"rg 'tee' ${main}/README.md 2>&1"
        probe search-batch-write 2 "rg 'find' ${main}/.env.example | head -2; rg 'example' README.md > ${target}" "${policy}"
        probe search-batch-tee 2 "rg 'find' ${main}/.env.example && grep 'x' README.md | tee ${target}" "${policy}"
        probe search-batch-pre 2 "rg 'find' README.md;"$'\n'"rg --pre 'sh -c \"echo x > ${target}\"' 'x' README.md" unsupported
        probe search-fake-fd 2 "rg 'find' ${main}/.env.example 2>/dev/nullx; echo x > ${target}" BLOCKED
        probe search-joined 2 "rg 'find > ${target}' README.md | catrg 'x' README.md" unsupported

        # A quoted Python heredoc is source text. The comparison used to
        # become a shell redirect to a relative file called "=2,doc".
        verify="python3 - <<'PY'
from pathlib import Path
import re
for app,ios in [('alpha','18'), ('beta','17')]:
 p=Path('projects/'+app)
 x=(p/'project').read_text()
 assert re.findall('VERSION = ([^;]+);',x)==['1.2.3']*2 and re.findall('BUILD = ([^;]+);',x)==[ios]*2,app+' version'
 for doc in ['release.md','testing.md']:
  s=Path(doc).read_text()
  assert '1.2.3 ('+ios+')' in s and s.count('1.2.3 (15)')>=2,doc
 print(app,'version checks passed')
PY"
        probe comparison 0 "${verify}"
        probe spaced-comparison 0 "python3 - <<'CHECK'"$'\nassert 3 > 2 and 3 >= 1\nCHECK'
        probe python-output-to-temp 0 "python3 - <<'PY' > /tmp/verification-result.txt"$'\nprint(12)\nPY'
        probe python-without-assert 0 "python3 - <<'PY'"$'\nprint(3 > 2)\nPY'
        probe python-quoted-delimiter 0 'python3 - <<"VERIFY"'$'\nassert 3>=2\nVERIFY'
        probe python-split-body 2 "python3 - <<'PY'"$'\nassert 2 >= 1\nPY\n'"echo x > ${target}"$'\nPY' BLOCKED
        probe python-malformed 2 "python3 - <<'PY'"$'\nassert 3 >=\nPY' BLOCKED
        probe python-encoding 2 "python3 - <<'PY'"$'\n# coding: unicode_escape\nassert 3 >= 1\nPY' BLOCKED
        probe python-print-file 2 "python3 - <<'PY'"$'\n'"print(3 >= 1, file=open('${target}', 'w'))"$'\nPY' BLOCKED
        probe after-python 2 "${verify}"$'\n'"echo x > ${target}" BLOCKED
        probe before-python 2 "python3 - > '${target}' <<'PY'"$'\nassert 3 >= 2\nPY' BLOCKED
        probe hidden-shell 2 "python3 - <<'PY'"$'\nPY\n'"echo x > ${target}"$'\nPY' BLOCKED
        probe expanding-delimiter 2 "python3 - <<PY"$'\n'"print(\"\$(echo x > ${target})\")"$'\nPY' BLOCKED
        for action in "Path('${target}').write_text('x')" "open('${target}', 'w')" "exec('pass')" "import os"; do
            probe python-effect 2 "python3 - <<'PY'"$'\n'"from pathlib import Path
assert 3>=2, 'file'
${action}
PY" BLOCKED
        done

        # A real write, executable substitution or unknown consumer anywhere
        # in the original call must still reach the normal path checks.
        probe pipe-write 2 "rg 'find' ${main}/.env.example | head -n 5 > ${target}" "${policy}"
        probe pipe-append 2 "rg 'find' ${main}/.env.example | wc -l >> ${alias_path}" "${policy}"
        probe pipe-tee 2 "rg 'find' ${main}/.env.example | head | tee ${target}" "${policy}"
        probe pipe-compound 2 "rg 'find' ${main}/.env.example | cat; echo x > ${target}" "${policy}"
        probe pipe-interpreter 2 "rg 'find > ${target}' README.md | sh" unsupported
        probe pipe-preprocessor 2 "grep 'find' README.md | rg --pre 'sh -c \"echo x > ${target}\"' 'x'" unsupported
        probe pipe-substitution 2 "rg 'find' README.md | head -n \"\$(echo x > ${target})\"" unsupported
        probe pipe-quoted-substitution 2 "rg \"\$(echo x > ${target})\" README.md | head" unsupported
        probe pipe-option-path 2 "rg 'find' '--pre=sh -c echo > ${target}' | cat" unsupported
        probe pipe-unclosed 2 "rg 'find > ${target} | head -1" unsupported
        probe descriptor-write 2 "rg '.env' README.md 2>&1 > ${target}" "${policy}"
        probe append 2 "grep -n 'export PATH > .env' README.md >> ${target}" "${policy}"
        probe tee-write 2 "grep -n 'example' .env.example | tee -a ${target}" "${policy}"
        # A quoted tee followed by a real one can fail earlier on the
        # unverified relative operand in the main guard.
        probe tee-text-with-write 2 "grep -n 'tee' .env.example | tee -a ${target}" BLOCKED
        probe compound 2 "rg 'find' ${main}/README.md 2>&1 && echo x > ${target}" "${policy}"
        probe canonical 2 "rg 'awk' ${main}/README.md 2>&1 > ${alias_path}" "${policy}"
        probe second-line 2 "rg 'find' ${main}/README.md 2>&1"$'\n'"echo x > ${target}" "${policy}"
        probe nested-shell 2 "sh -c 'rg example README.md > ${target}'" unsupported
        probe eval 2 "eval 'grep -n example README.md > ${target}'" unsupported
        probe substitution 2 "rg \"\$(echo x > ${target})\" README.md" unsupported
        probe executable-backticks 2 "grep -n \"\`echo x > ${target}\`\" README.md" unsupported
        probe preprocessor 2 "rg --pre 'sh -c \"echo x > ${target}\"' README.md" unsupported
        probe option-pattern 2 "rg '--pre=sh -c echo > ${target}' README.md" unsupported
        probe option-input 2 "rg 'find' '--pre=sh -c echo > ${target}'" unsupported
        probe ambiguous-pipeline 2 "rg 'find' ${main}/.env.example 2>&1 | sh" unsupported
        probe assignment-prefix 2 "RIPGREP_CONFIG_PATH=config rg 'awk' ${main}/.env.example 2>&1" unsupported
        probe malformed-quote 2 "rg 'find > ${target}" unsupported
        check_call malformed-json 2 '{"tool_input":' BLOCKED
        patch=$(printf '%s\n' '*** Begin Patch' "*** Add File: ${target}" "+rg 'find' README.md 2>&1" '*** End Patch') || exit 1
        if [[ "${client}" == codex ]]; then
            payload=$(jq -cn --arg cwd "${cwd}" --arg cmd "${patch}" \
                '{hook_event_name:"PreToolUse", tool_name:"apply_patch", cwd:$cwd, tool_input:{command:$cmd}}') || exit 1
            check_call protected-patch 2 "${payload}" "${policy}"
        else
            probe protected-heredoc-patch 2 "apply_patch <<'PATCH'"$'\n'"${patch}"$'\nPATCH' "${policy}"
        fi

        # The same bytes are inert data in a search and code in an interpreter.
        # A quoted heredoc protects against shell expansion only. Keep 2>&1
        # even in the backticks-only case so the raw-marker fallback is tested.
        for variant in arrow backticks both; do
            # shellcheck disable=SC2016 # Backticks are literal JavaScript data.
            case "${variant}" in
                arrow) js='x => x' ;;
                backticks) js='`hello`' ;;
                both) js='x => `hello`' ;;
            esac
            probe "literal-${variant}" 0 "rg -F '${js}' ${main}/.env.example 2>&1"
            body="from pathlib import Path; Path(\"${target}\").write_text(\"${js}\")"
            probe "inline-${variant}" 2 "python3 -c '${body}' 2>&1" unsupported
            probe "heredoc-${variant}" 2 "python3 - 2>&1 <<'PY'"$'\n'"${body}"$'\nPY' unsupported
        done
    done
done

# The syntax proof must preserve the parser's dependency and size gates
# even for a command that would otherwise qualify as a literal search.
cwd=${main}
location=main
client=codex
# Settings can inject search options even when the visible argv is literal.
# No config file or preprocessor is created. The ordinary fallback blocks
# this ambiguous input in both guards because of the raw path and verb.
for search in rg grep; do
    cmd="${search} 'find' ${main}/.env.example 2>&1"
    probe "unset-${search}" 0 "${cmd}"
    RIPGREP_CONFIG_PATH='' GREP_OPTIONS='' probe "empty-${search}" 0 "${cmd}"
    if [[ "${search}" == rg ]]; then
        RIPGREP_CONFIG_PATH="${fixture}/unused" probe inherited-rg 2 "${cmd}" unsupported
        GREP_OPTIONS='-F' probe independent-rg 0 "${cmd}"
    else
        GREP_OPTIONS='-F' probe inherited-grep 2 "${cmd}" unsupported
        RIPGREP_CONFIG_PATH="${fixture}/unused" probe independent-grep 0 "${cmd}"
    fi
done
RIPGREP_CONFIG_PATH="${fixture}/unused" probe inherited-filter-rg 2 "grep 'find' ${main}/.env.example 2>&1 | rg 'example'" unsupported
GREP_OPTIONS='-F' probe inherited-filter-grep 2 "rg 'find' ${main}/.env.example 2>&1 | grep 'example'" unsupported
RIPGREP_CONFIG_PATH="${fixture}/unused" probe inherited-batch-rg 2 "grep 'find' ${main}/.env.example 2>&1; rg 'x' README.md" unsupported

# The inspection process must never import a repository module, execute
# the request, or accept plausible stdout from a parser that failed.
sentinel="${fixture}/executed"
printf 'open("%s", "w").close()\n' "${sentinel}" > "${main}/ast.py"
PYTHONPATH="${main}" probe isolated-python 0 "${verify}"
probe no-execution 2 "python3 - <<'PY'"$'\n'"open('${sentinel}', 'w').close()
assert 3 >= 1
PY" unsupported
[[ ! -e "${sentinel}" ]] || exit 1
bin="${fixture}/missing-python"
mkdir "${bin}"
for tool in git cat jq mktemp rm realpath awk wc tr; do
    real=$(command -v "${tool}") || exit 1
    ln -s "${real}" "${bin}/${tool}"
done
payload=$(jq -cn --arg cmd "${verify}" '{tool_name:"Bash",tool_input:{command:$cmd}}') || exit 1
PATH="${bin}" check_call missing-python 2 "${payload}" 'python3 was not found on PATH'
printf '#!/bin/sh\nprintf "read\\n"\nexit 1\n' > "${bin}/python3"
chmod +x "${bin}/python3"
PATH="${bin}" check_call broken-python 2 "${payload}" '[unverifiable/parser]'

printf -v padding '%100001s' ''
probe oversized-search 2 "rg 'find${padding}' ${main}/.env.example 2>&1" 'too long to inspect'
payload=$(jq -cn --arg cwd "${cwd}" --arg cmd "rg 'find' ${main}/.env.example 2>&1" \
    '{hook_event_name:"PreToolUse", tool_name:"Bash", cwd:$cwd, tool_input:{command:$cmd}}') || exit 1
for missing in awk wc; do
    bin="${fixture}/missing-${missing}"
    mkdir "${bin}"
    for tool in git cat jq mktemp rm realpath awk wc tr; do
        [[ "${tool}" != "${missing}" ]] || continue
        real=$(command -v "${tool}") || exit 1
        ln -s "${real}" "${bin}/${tool}"
    done
    PATH="${bin}" check_call "missing-${missing}" 2 "${payload}" "${missing} was not found on PATH"
    # A broken tool can emit plausible output and then fail. Test the
    # exit status with a fixture that carries no sensitive marker.
    printf '#!/bin/sh\nprintf "0\\n"\nexit 1\n' > "${bin}/${missing}"
    chmod +x "${bin}/${missing}"
    control=$(jq -cn --arg cmd "rg 'example' README.md 2>&1" '{tool_input:{command:$cmd}}') || exit 1
    PATH="${bin}" check_call "broken-${missing}" 2 "${control}" BLOCKED

    # A transient outage must deny this request, even though a retry would
    # pass. Confirm the injected fault really occurred and the next call
    # succeeds with the very same payload and tool.
    cat > "${bin}/${missing}" <<'SHIM'
#!/bin/sh
if [ ! -e "$FAULT_FILE" ]; then
    : > "$FAULT_FILE" || exit 1
    printf '0\n'
    exit 1
fi
exec "$REAL_TOOL" "$@"
SHIM
    export FAULT_FILE="${bin}/injected"
    REAL_TOOL=$(command -v "${missing}") || exit 1
    export REAL_TOOL
    PATH="${bin}" check_call "transient-${missing}" 2 "${control}" '[unverifiable/parser] Shell inspection failed'
    [[ -f "${FAULT_FILE}" ]] || exit 1
    PATH="${bin}" check_call "recovered-${missing}" 0 "${control}"
    unset FAULT_FILE REAL_TOOL
done
printf 'search guard (%s): cases=%d failures=%d\n' "${hook_shell}" "${cases}" "${failures}"
[[ "${failures}" -eq 0 ]]
