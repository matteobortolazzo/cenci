#!/usr/bin/env bash
# Tests for check-sensitive-files.sh. Mirrors the harness style of
# guard-main-worktree.test.sh: plain bash, no framework, PASS/FAIL counters,
# non-zero exit on failure. Each case drives the hook script with
# PreToolUse-style JSON on stdin. Unlike guard-main-worktree.sh, this hook
# does not gate on cenci configuration or consult git state — it runs
# unconditionally in every repo. The Write|Edit arm only reads
# tool_input.file_path (or filePath) from stdin, so no per-case cwd/repo
# setup is needed there; the Bash arm (#795) resolves a relative redirect
# target against the hook process's cwd, so those cases use
# run_check_in_dir to set an explicit cwd.
set -uo pipefail
unset "${!GIT_@}" GREP_OPTIONS RIPGREP_CONFIG_PATH

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK_SH="${SCRIPT_DIR}/check-sensitive-files.sh"
# Interpreter used to invoke the hook. Defaults to sh (the shebang's
# interpreter); the summary block re-execs this suite once per additional
# available shell so bash-only bugs cannot hide behind whichever shell
# /bin/sh happens to be on this host.
HOOK_SHELL="${HOOK_SHELL:-sh}"
# #1212: the capture tap is opt-in per invocation; an inherited value would make
# every case write evidence files.
unset CENCI_CODEX_HOOK_CAPTURE_DIR

FAILURES=0
PASSES=0

fail() {
    echo "  FAIL: $1" >&2
    FAILURES=$((FAILURES + 1))
}

pass() {
    PASSES=$((PASSES + 1))
}

# run_check <json> — runs the hook with <json> on stdin.
# Sets CHECK_EXIT and CHECK_STDERR.
run_check() {
    local json="$1"
    CHECK_STDERR="$(echo "${json}" | "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

# run_check_in_dir <cwd> <json> — like run_check, but runs from <cwd>. Used
# for the Bash-mode relative-target case (#795), where a relative redirect
# target must be resolved against the hook process's cwd.
run_check_in_dir() {
    local cwd="$1" json="$2"
    CHECK_STDERR="$(cd "${cwd}" && echo "${json}" | "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

# run_check_with_path <path_override> <json> — like run_check, but overrides
# PATH with a curated bin dir before invoking the hook. Used to simulate a
# PATH missing specific external tools (fail-closed tests).
run_check_with_path() {
    local path_override="$1" json="$2"
    CHECK_STDERR="$(echo "${json}" | PATH="${path_override}" "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

assert_exit() {
    local label="$1" expected="$2"
    if [[ "${CHECK_EXIT}" == 2 ]]; then
        local preview="${CHECK_STDERR%%$'\n'*}"
        if [[ "${#preview}" -ge 160 || ( "$preview" != 'Expected guard check — '* &&
              ! "$preview" =~ ^BLOCKED:\ \[(policy|unsupported|unverifiable)/[a-z-]+\]\ .+ ) ]]; then
            fail "${label}: missing or oversized first-line guard reason"
        fi
    fi
    if [[ "${CHECK_EXIT}" -eq "${expected}" ]]; then
        pass
    else
        fail "${label}: exit ${CHECK_EXIT}, expected ${expected}"
    fi
}

assert_blocked_stderr() {
    local label="$1"
    if [[ "${CHECK_STDERR}" == *BLOCKED* ]]; then
        pass
    else
        fail "${label}: stderr should contain BLOCKED"
    fi
}

# make_curated_bin <dir> <tool>... — creates <dir> containing symlinks to the
# real binaries for each named tool (resolved from the current PATH) and
# nothing else. Used with run_check_with_path to simulate a PATH that is
# missing specific tools.
make_curated_bin() {
    local dir="$1"
    shift
    mkdir -p "${dir}"
    local tool real
    for tool in "$@"; do
        real="$(command -v "${tool}")" || {
            echo "make_curated_bin: '${tool}' not found on PATH" >&2
            exit 1
        }
        ln -s "${real}" "${dir}/${tool}"
    done
}

# make_mktemp_fail_bin <dir> <rm_log> <tool>... — like make_curated_bin, but
# additionally plants a fake `mktemp` that always fails (exit 1, no output,
# simulating e.g. TMPDIR exhaustion) and a fake `rm` that appends its argv to
# <rm_log> (one invocation per line) before delegating to the real `rm` (its
# path captured at shim-creation time via `command -v rm`, never hardcoded).
# With mktemp unavailable (#550), malformed JSON must still be blocked
# without exposing parser errors or passing /dev/null to rm (#1766).
make_mktemp_fail_bin() {
    local dir="$1" rm_log="$2"
    shift 2
    mkdir -p "${dir}"
    cat > "${dir}/mktemp" <<'SCRIPT'
#!/bin/sh
exit 1
SCRIPT
    chmod +x "${dir}/mktemp"
    local real_rm
    real_rm="$(command -v rm)" || {
        echo "make_mktemp_fail_bin: 'rm' not found on PATH" >&2
        exit 1
    }
    cat > "${dir}/rm" <<SCRIPT
#!/bin/sh
printf '%s\n' "\$*" >> '${rm_log}'
exec '${real_rm}' "\$@"
SCRIPT
    chmod +x "${dir}/rm"
    local tool real
    for tool in "$@"; do
        real="$(command -v "${tool}")" || {
            echo "make_mktemp_fail_bin: '${tool}' not found on PATH" >&2
            exit 1
        }
        ln -s "${real}" "${dir}/${tool}"
    done
}

echo "check-sensitive-files.test.sh"

TEST_ROOT="$(mktemp -d /var/tmp/check-sensitive-files-test.XXXXXX)"
trap 'rm -rf "${TEST_ROOT}"' EXIT

# ── Regression: env files (category 1 of today's blocklist) ─────────
echo "case: .env-family paths are blocked (regression)"
for p in "${TEST_ROOT}/.env" "${TEST_ROOT}/config/.env" "${TEST_ROOT}/app.env.local"; do
    run_check "{\"tool_input\":{\"file_path\":\"${p}\"}}"
    assert_exit "env file (${p})" 2
    assert_blocked_stderr "env file (${p})"
done

# ── Regression: credentials/secrets/keys (category 2) ────────────────
echo "case: credentials/secrets/key paths are blocked (regression)"
for p in "${TEST_ROOT}/credentials.json" "${TEST_ROOT}/app-secrets.yaml" "${TEST_ROOT}/server.pem" "${TEST_ROOT}/app.key"; do
    run_check "{\"tool_input\":{\"file_path\":\"${p}\"}}"
    assert_exit "credential/key file (${p})" 2
    assert_blocked_stderr "credential/key file (${p})"
done

# ── Regression: SSH/keystore files (category 3) ──────────────────────
echo "case: SSH/keystore paths are blocked (regression)"
for p in "${TEST_ROOT}/.ssh/id_rsa" "${TEST_ROOT}/app.keystore" "${TEST_ROOT}/app.jks"; do
    run_check "{\"tool_input\":{\"file_path\":\"${p}\"}}"
    assert_exit "ssh/keystore file (${p})" 2
    assert_blocked_stderr "ssh/keystore file (${p})"
done

# ── Non-sensitive absolute path → allowed ────────────────────────────
echo "case: non-sensitive absolute path is allowed"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/src/foo.txt\"}}"
assert_exit "non-sensitive path" 0

# ── Empty/missing file_path → no-op ──────────────────────────────────
echo "case: missing file_path is a no-op"
run_check "{\"tool_input\":{}}"
assert_exit "missing file_path" 0

echo "case: empty file_path is a no-op"
run_check "{\"tool_input\":{\"file_path\":\"\"}}"
assert_exit "empty file_path" 0

# ── Symlink hardening: benign name → sensitive canonical target ─────
# notes.txt (benign raw name) symlinks to a real, existing .env file. Only
# a canonicalizing implementation resolves the symlink and blocks via the
# canonical target; today's raw-name grep/sed sees only the literal string
# "notes.txt" and allows it. The target must be a real existing file — a
# broken symlink would fall into an ancestor-walk branch instead of having
# its final component dereferenced.
echo "case: symlink with benign name resolving to a sensitive canonical target is blocked"
mkdir -p "${TEST_ROOT}/symlinks"
touch "${TEST_ROOT}/symlinks/real.env"
ln -s "${TEST_ROOT}/symlinks/real.env" "${TEST_ROOT}/symlinks/notes.txt"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/symlinks/notes.txt\"}}"
assert_exit "symlink benign-name -> sensitive target" 2
assert_blocked_stderr "symlink benign-name -> sensitive target"

# ── Symlink hardening: sensitive name → benign canonical target ─────
# .env (sensitive raw name) symlinks to a real, existing benign file. Today's
# raw-name match already blocks this via the literal ".env" name; a hardened
# canonicalizing implementation must preserve this via a union of raw-name
# and canonical-name checks (canonicalization must not replace raw matching).
echo "case: symlink with sensitive name resolving to a benign canonical target is still blocked"
touch "${TEST_ROOT}/symlinks/benign.txt"
ln -s "${TEST_ROOT}/symlinks/benign.txt" "${TEST_ROOT}/symlinks/.env"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/symlinks/.env\"}}"
assert_exit "symlink sensitive-name -> benign target" 2
assert_blocked_stderr "symlink sensitive-name -> benign target"

# ── ..-collapse hardening ────────────────────────────────────────────
# The raw path's final literal component is "..", which matches no blocklist
# pattern; only after lexically collapsing ".." does the path resolve to a
# real, existing ".env" directory. Today's script has no normalization step,
# so it allows this write; a hardened implementation must collapse ".."
# (and/or canonicalize) before matching. NOTE: a simpler "*/.env"-suffixed
# ..-substring like "/a/b/../.env" is NOT usable here — its raw string still
# ends in the literal characters ".env", so today's suffix-glob already
# matches it without any normalization (verified empirically); it would not
# exercise this requirement.
echo "case: a ..-collapsed path resolving to a sensitive filename is blocked"
mkdir -p "${TEST_ROOT}/dotdot/.env"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/dotdot/.env/sub/..\"}}"
assert_exit "dot-dot collapse to sensitive path" 2
assert_blocked_stderr "dot-dot collapse to sensitive path"

# ── jq missing from PATH must fail closed ────────────────────────────
# Today's script never calls jq (it uses grep/sed), so a curated PATH
# lacking jq still runs the raw-text extraction successfully and allows this
# non-sensitive path. A hardened implementation depends on jq for field-
# scoped extraction and must fail closed (block) when jq is unavailable
# rather than silently falling through to an allow.
echo "case: jq missing from PATH fails closed"
JQ_MISSING_BIN="${TEST_ROOT}/bin-no-jq"
make_curated_bin "${JQ_MISSING_BIN}" sh cat grep sed realpath readlink
run_check_with_path "${JQ_MISSING_BIN}" "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/src/foo.txt\"}}"
assert_exit "jq missing fails closed" 2
assert_blocked_stderr "jq missing fails closed"

# ── Malformed JSON on stdin must fail closed ─────────────────────────
# Deliberately truncated/invalid JSON (unterminated string, no closing
# braces). Today's grep pattern requires a closing quote to match at all, so
# it simply fails to extract anything and allows the write (exit 0). A
# hardened implementation must treat a JSON parse failure as fail-closed.
echo "case: malformed JSON on stdin fails closed"
run_check '{"tool_input":{"file_path": "oops'
assert_exit "malformed JSON fails closed" 2
assert_blocked_stderr "malformed JSON fails closed"

# ── Relative file_path must fail closed ──────────────────────────────
echo "case: relative file_path fails closed"
run_check "{\"tool_input\":{\"file_path\":\"src/foo.txt\"}}"
assert_exit "relative file_path fails closed" 2
assert_blocked_stderr "relative file_path fails closed"

# ── Resolver (realpath/readlink) missing from PATH must fail closed ──
echo "case: path resolver (realpath/readlink) missing from PATH fails closed"
RESOLVER_MISSING_BIN="${TEST_ROOT}/bin-no-resolver"
make_curated_bin "${RESOLVER_MISSING_BIN}" sh cat grep sed jq
run_check_with_path "${RESOLVER_MISSING_BIN}" "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/src/foo.txt\"}}"
assert_exit "resolver missing fails closed" 2
assert_blocked_stderr "resolver missing fails closed"

# ── file_path present-but-empty must fall back to filePath (jq `//` bug) ──
# jq's `//` alternative operator only falls back on null/false, NOT on an
# empty string. A payload with BOTH keys present, file_path set to "" and
# filePath set to a genuinely sensitive path, previously extracted "" (the
# `//` never tried filePath because "" is not null) and hit the empty-path
# early `exit 0` -- silently ALLOWING the write. The extraction now checks
# emptiness explicitly so a present-but-empty file_path correctly falls
# through to filePath.
echo "case: empty file_path falls back to filePath (jq // does not treat \"\" as fallback trigger)"
run_check "{\"tool_input\":{\"file_path\":\"\",\"filePath\":\"${TEST_ROOT}/fallback/secrets/prod.env\"}}"
assert_exit "empty file_path falls back to filePath" 2
assert_blocked_stderr "empty file_path falls back to filePath"

# ── Genuine symlink loop: unresolvable ancestor node must fail closed ──
# A two-node ELOOP cycle (a -> b, b -> a) makes BOTH `[ -e path ]` and
# `[ -d path ]` report false for any path that requires traversing the
# cycle -- the exact same signal this script uses to decide "does not exist
# yet, walk up to the nearest real ancestor." Without hardening, the
# parent-anchored ancestor walk backs off past the loop node(s) entirely and
# calls resolve_path only on the nearest REAL, non-looping ancestor,
# carrying the unresolved loop segment forward as a literal TAIL string --
# degrading to raw-name-only matching and silently ALLOWING the write. A
# hardened ancestor walk must recognize that a path component which is a
# real symlink node (`[ -L ]` true) but whose target cannot be resolved
# (`[ -e ]` false -- ELOOP or a dangling target) is itself a fail-closed
# signal, and BLOCK rather than walk past it. This is defense-in-depth (an
# actual Write/Edit through a genuine symlink loop independently fails at
# the OS level regardless of this hook's verdict), but the hook is meant to
# fail closed rather than silently degrade to a weaker check.
echo "case: a genuine symlink loop (benign literal name) is blocked (fail-closed ancestor walk)"
mkdir -p "${TEST_ROOT}/loop"
ln -s b "${TEST_ROOT}/loop/a"
ln -s a "${TEST_ROOT}/loop/b"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/loop/a\"}}"
assert_exit "symlink loop (benign literal name)" 2
assert_blocked_stderr "symlink loop (benign literal name)"

# ── Genuine symlink loop as an intermediate ancestor (not the leaf) ──
# The unresolvable loop node (loop-mid/a) is not the final path component --
# there is a not-yet-existing tail (newsub/new.txt) below it. Proves the fix
# isn't leaf-only: the ancestor walk must detect the unresolvable loop node
# even when it is an intermediate ancestor of a longer not-yet-existing
# path, not just the terminal component.
echo "case: an unresolvable symlink loop as an intermediate ancestor (not the leaf) is blocked"
mkdir -p "${TEST_ROOT}/loop-mid"
ln -s b "${TEST_ROOT}/loop-mid/a"
ln -s a "${TEST_ROOT}/loop-mid/b"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/loop-mid/a/newsub/new.txt\"}}"
assert_exit "symlink loop as intermediate ancestor" 2
assert_blocked_stderr "symlink loop as intermediate ancestor"

# ── Dangling symlink as the final path component ──
# dangling-link is a real symlink node (`[ -L ]` true) whose target does not
# exist (`[ -e ]` false). Uses a benign literal name so a raw-string
# sensitive-name match would not fire on its own -- only the fail-closed
# ancestor-walk guard should cause the block here.
echo "case: a dangling symlink as the final path component is blocked"
ln -s "${TEST_ROOT}/nonexistent-target" "${TEST_ROOT}/dangling-link"
run_check "{\"tool_input\":{\"file_path\":\"${TEST_ROOT}/dangling-link\"}}"
assert_exit "dangling symlink final component" 2
assert_blocked_stderr "dangling symlink final component"

# ── Lookalike file_path substring elsewhere in the JSON must be ignored ──
# The true tool_input.file_path is genuine; a sibling field (old_string, as
# in an Edit tool call) contains a lookalike '"file_path": "..."' substring
# pointing at the opposite classification. Field-scoped extraction (jq) must
# key off the real tool_input.file_path, not any "file_path"-shaped text
# found anywhere in the raw JSON. Built via jq -n --arg (never hand-escaped)
# to guarantee valid nesting/escaping.
#
# NOTE (empirically verified): because valid JSON escapes every quote inside
# a string value as \", the decoy text embedded in old_string never forms an
# unescaped `"file_path"` substring — grep's exact quote-adjacent pattern
# does not match it. So today's raw grep/sed extraction already returns the
# correct (true-field) result for this specific construction; it is not
# fooled by an *escaped* decoy. This matches the same construction already
# present in guard-main-worktree.test.sh, and was confirmed by running this
# exact JSON through the pre-hardening guard-main-worktree.sh (git rev
# d45e6fc^), which also correctly keyed off the true field.
#
# To actually reproduce today's field-scoping gap, the decoy must be a
# second *unescaped*, syntactically real "file_path" JSON key elsewhere in
# the tree (not embedded inside an escaped string value) — grep's head -1
# then picks whichever "file_path" key occurs first in the raw text,
# regardless of nesting/schema. That sub-case is included below and does
# fail today.
echo "case: lookalike file_path substring in old_string is ignored (true field sensitive)"
LOOKALIKE_JSON=$(jq -n --arg fp "${TEST_ROOT}/lookalike/.env" --arg os '"file_path": "'"${TEST_ROOT}"'/lookalike/benign.txt"' '{tool_input:{old_string:$os,file_path:$fp}}')
run_check "${LOOKALIKE_JSON}"
assert_exit "lookalike substring ignored (true field sensitive)" 2
assert_blocked_stderr "lookalike substring ignored (true field sensitive)"

echo "case: lookalike file_path substring in old_string is ignored (true field benign)"
LOOKALIKE_JSON_BENIGN=$(jq -n --arg fp "${TEST_ROOT}/lookalike/benign2.txt" --arg os '"file_path": "'"${TEST_ROOT}"'/lookalike/.env"' '{tool_input:{old_string:$os,file_path:$fp}}')
run_check "${LOOKALIKE_JSON_BENIGN}"
assert_exit "lookalike substring ignored (true field benign)" 0

echo "case: a genuine (unescaped) second file_path key elsewhere in the tree is ignored"
NESTED_LOOKALIKE_JSON=$(jq -n --arg decoy "${TEST_ROOT}/lookalike/decoy-benign.txt" --arg fp "${TEST_ROOT}/lookalike/real-sensitive.env" '{tool_input:{decoy:{file_path:$decoy},file_path:$fp}}')
run_check "${NESTED_LOOKALIKE_JSON}"
assert_exit "nested second file_path key ignored" 2
assert_blocked_stderr "nested second file_path key ignored"

echo "case: parser failure with no mktemp gives a fixed JSON diagnostic and never removes /dev/null"
MKTEMP_FAIL_BIN="${TEST_ROOT}/bin-mktemp-fail-check"
RM_LOG_CHECK="${TEST_ROOT}/rm-log-check.txt"
: > "${RM_LOG_CHECK}"
make_mktemp_fail_bin "${MKTEMP_FAIL_BIN}" "${RM_LOG_CHECK}" sh cat jq realpath
run_check_with_path "${MKTEMP_FAIL_BIN}" '{"tool_input":'
assert_exit "mktemp failure fallback (exit code unchanged)" 2
if [[ "${CHECK_STDERR}" == 'BLOCKED: [unverifiable/json] Invalid tool JSON. Check the PreToolUse payload format.' ]]; then
    pass
else
    fail "mktemp unavailable: expected only the redacted JSON error"
fi
if [[ "${CHECK_STDERR}" != *"parse error"* ]]; then
    pass
else
    fail "mktemp unavailable: raw jq error exposed"
fi
RM_LOG_CHECK_CONTENT="$(cat "${RM_LOG_CHECK}" 2>/dev/null)"
if [[ "${RM_LOG_CHECK_CONTENT}" != *"/dev/null"* ]]; then
    pass
else
    fail "mktemp failure fallback: rm must never be invoked with /dev/null (log: ${RM_LOG_CHECK_CONTENT})"
fi

# ── Bash mode (#795): tool_input.command redirection/tee targets ────
# check-sensitive-files.sh must also inspect Bash tool_input.command for
# `>`/`>>`/`>|`/tee write targets, extracted via the shared
# flow/hooks/scripts/lib/bash-write-targets.sh lib, and run those targets
# through the same blocklist as file_path/filePath. Runs unconditionally in
# every repo (Q2), matching the Write|Edit arm's unconditional behavior.
# Normalize TMPDIR for this section so the "${TMPDIR:-/tmp}/cenci/..."
# allowed case below is deterministic regardless of the ambient environment
# (mirrors guard-main-worktree.test.sh's #749 precedent).
unset TMPDIR

BASH_TEST_ROOT="$(mktemp -d /var/tmp/check-sensitive-files-bash-test.XXXXXX)"
trap 'rm -rf "${TEST_ROOT}" "${BASH_TEST_ROOT}"' EXIT

echo "case: Bash command with a sensitive > redirect target is blocked"
BASH_CMD="echo x > ${BASH_TEST_ROOT}/.env"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash > sensitive target" 2
assert_blocked_stderr "bash > sensitive target"

echo "case: Bash command with a sensitive tee -a target is blocked"
BASH_CMD="jq . ${BASH_TEST_ROOT}/in.json | tee -a ${BASH_TEST_ROOT}/deploy/credentials.json"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash tee -a sensitive target" 2
assert_blocked_stderr "bash tee -a sensitive target"

echo "case: Bash command redirecting stderr to /dev/null is allowed (exempt device)"
BASH_CMD="cmd 2>/dev/null"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash 2>/dev/null allowed" 0

echo "case: every literal loop log reaches sensitive-file policy"
BASH_CMD='for app in coach client; do (build $app) > '"$BASH_TEST_ROOT"'/$app.log 2>&1; done'
JSON=$(jq -n --arg cmd "$BASH_CMD" '{tool_input:{command:$cmd}}')
run_check "$JSON"
assert_exit "ordinary per-app logs" 0
touch "$BASH_TEST_ROOT/.env" || exit 1
ln -s "$BASH_TEST_ROOT/.env" "$BASH_TEST_ROOT/client.log" || exit 1
run_check "$JSON"
assert_exit "second log symlinks to .env" 2
[[ "$CHECK_STDERR" == *'[policy/environment]'* ]] || fail "second log should reach environment policy"

echo "case: Bash command redirecting through an unresolved \$OUT variable is blocked without naming the target"
BASH_CMD='cmd > "$OUT"'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash > \"\$OUT\" blocked" 2
if [[ "${CHECK_STDERR}" == *"[unverifiable/target]"* && "${CHECK_STDERR}" != *'$OUT'* ]]; then
    pass
else
    fail "unverified target should be classified and redacted"
fi

echo "case: Bash command redirecting through \$(mktemp) is blocked without naming the target"
BASH_CMD='cmd > $(mktemp)'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash > \$(mktemp) blocked" 2
if [[ "${CHECK_STDERR}" == *"[unverifiable/target]"* && "${CHECK_STDERR}" != *'$(mktemp)'* ]]; then
    pass
else
    fail "unverified substitution target should be classified and redacted"
fi

echo "case: Bash command with no redirect and no tee is allowed via early exit"
BASH_CMD="git status"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash no-redirect early exit" 0

echo "case: Bash command redirecting to \${TMPDIR:-/tmp}/cenci/... is allowed"
BASH_CMD='cmd > "${TMPDIR:-/tmp}/cenci/x.md"'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash \${TMPDIR:-/tmp}/cenci/... allowed" 0

echo "case: Bash command with multiple redirects, only the second target sensitive, is blocked"
BASH_CMD="cmd > ${BASH_TEST_ROOT}/first.txt 2> ${BASH_TEST_ROOT}/.env"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash multi-redirect second sensitive" 2
assert_blocked_stderr "bash multi-redirect second sensitive"

echo "case: Bash command with multiple tee operands, only the last sensitive, is blocked"
BASH_CMD="foo | tee ${BASH_TEST_ROOT}/a.txt ${BASH_TEST_ROOT}/.env"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash multi-tee last sensitive" 2
assert_blocked_stderr "bash multi-tee last sensitive"

echo "case: Bash command with tee as the first token on a new line (no leading whitespace) is blocked (Fix 2 regression)"
BASH_CMD="$(printf 'cd /workspace\ntee -a %s/deploy/.env' "${BASH_TEST_ROOT}")"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash multi-line tee on new line blocked" 2
assert_blocked_stderr "bash multi-line tee on new line blocked"

echo "case: Bash command with a relative redirect target is resolved against cwd and blocked"
RELATIVE_TARGET_DIR="${BASH_TEST_ROOT}/relative-target-cwd"
mkdir -p "${RELATIVE_TARGET_DIR}"
BASH_CMD="echo x > .env"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check_in_dir "${RELATIVE_TARGET_DIR}" "${JSON}"
assert_exit "bash relative target resolved against cwd" 2
assert_blocked_stderr "bash relative target resolved against cwd"

# ── Fix F (silent-failure-hunter, #795 round 2): end-to-end integration
# coverage for the awk-missing fail-closed path. bash-write-targets.test.sh
# unit-tests bwt_extract_targets directly with awk removed from PATH, but
# nothing previously proved the caller-side block (exit 2, BLOCKED message)
# actually fires through this hook's real JSON-on-stdin entry point.
echo "case: Bash command inspection fails closed when awk is unavailable (Fix F integration)"
AWK_MISSING_BIN="${BASH_TEST_ROOT}/bin-no-awk"
make_curated_bin "${AWK_MISSING_BIN}" sh cat jq mktemp rm
BASH_CMD="echo x > ${BASH_TEST_ROOT}/no-awk-target.txt"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check_with_path "${AWK_MISSING_BIN}" "${JSON}"
assert_exit "bash command inspection blocked when awk missing" 2
assert_blocked_stderr "bash command inspection blocked when awk missing"

# ── Should-fix (#795 round 3): end-to-end integration coverage for the
# command-too-long fail-closed path. bash-write-targets.test.sh unit-tests
# bwt_extract_targets's length pre-check directly, but nothing previously
# proved the caller-side block (exit 2, the specific "too long to inspect"
# BLOCKED message) actually fires through this hook's real JSON-on-stdin
# entry point. Mirrors the awk-missing integration case above.
echo "case: Bash command inspection fails closed when the command is too long to inspect (length pre-check integration)"
LONG_BASH_CMD="echo $(printf '%*s' 100005 '' | tr ' ' 'a') > ${BASH_TEST_ROOT}/too-long-target.txt"
JSON=$(jq -n --arg cmd "${LONG_BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash command inspection blocked when command too long" 2
if [[ "${CHECK_STDERR}" == *"too long to inspect"* ]]; then
    pass
else
    fail "bash command inspection blocked when command too long: stderr should contain the 'too long to inspect' message, got: ${CHECK_STDERR}"
fi

# ── Should-fix (#795 round 4): end-to-end integration coverage for the
# wc-missing fail-closed path. bash-write-targets.test.sh unit-tests
# bwt_extract_targets's length pre-check's wc dependency directly, but
# nothing previously proved the caller-side block (exit 2, the specific "wc
# was not found on PATH" BLOCKED message) actually fires through this hook's
# real JSON-on-stdin entry point. Mirrors the awk-missing integration case
# above; PATH is curated with awk present but wc absent, isolating this
# specific dependency.
echo "case: Bash command inspection fails closed when wc is unavailable (wc-missing integration)"
WC_MISSING_BIN="${BASH_TEST_ROOT}/bin-no-wc"
make_curated_bin "${WC_MISSING_BIN}" sh cat jq mktemp rm awk realpath
BASH_CMD="echo x > ${BASH_TEST_ROOT}/no-wc-target.txt"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check_with_path "${WC_MISSING_BIN}" "${JSON}"
assert_exit "bash command inspection blocked when wc missing" 2
if [[ "${CHECK_STDERR}" == *"wc was not found on PATH"* ]]; then
    pass
else
    fail "bash command inspection blocked when wc missing: stderr should contain the 'wc was not found on PATH' message, got: ${CHECK_STDERR}"
fi

# ── Ticket #810 fix 1: unquoted brace expansion in a Bash write target ──
# must fail closed unconditionally (new bwt_extract_targets exit code 6),
# regardless of whether the raw command also mentions a sensitive marker
# (Q3) -- the extraction layer itself must never hand back a bogus literal,
# non-expanded target that check_sensitive's suffix globs can't match
# (verified repro: `tee /tmp/cenci-test/{notes,.env}` currently emits the
# single literal target `/tmp/cenci-test/{notes,.env}`, whose trailing `}`
# never matches `*.env`, so this is currently ALLOWED).
echo "case: Bash command with an unquoted brace-expansion write target is blocked (#810 Fix 1, AC 1)"
BRACE_DIR="${BASH_TEST_ROOT}/brace-810"
mkdir -p "${BRACE_DIR}"
BASH_CMD="tee ${BRACE_DIR}/{notes,.env}"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash brace expansion tee target blocked" 2
assert_blocked_stderr "bash brace expansion tee target blocked"
if [[ "${CHECK_STDERR,,}" == *"brace"* ]]; then
    pass
else
    fail "bash brace expansion tee target blocked: stderr should name the unsupported brace-expansion construct, got: ${CHECK_STDERR}"
fi

echo "case: a backslash-newline cannot hide a brace range that expands to .env"
BASH_CMD=$'tee .{e.\\\n.f}nv'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash continued brace range targeting .env blocked" 2
assert_blocked_stderr "bash continued brace range targeting .env blocked"

echo "case: Bash command with an unquoted brace-expansion write target is blocked even with no sensitive marker at all (#810 Fix 1, Q3 unconditional block)"
BASH_CMD="tee ${BRACE_DIR}/{a,b}.txt"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash brace expansion tee target blocked (no marker)" 2
assert_blocked_stderr "bash brace expansion tee target blocked (no marker)"

# ── Ticket #810 fix 3: `>` inside a CLOSED [[ ... ]] / (( ... )) comparison
# context is not a redirect (Requirement C) -- must never be classified as
# a write target -- but a real redirect immediately adjacent to such a
# construct must still be extracted and checked.
echo "case: [[ z > a ]] and (( z > a )) are comparison contexts, not redirects, and are allowed (#810 Fix 3, AC 4)"
JSON=$(jq -n --arg cmd '[[ z > a ]]' '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash [[ z > a ]] allowed" 0

JSON=$(jq -n --arg cmd '(( z > a ))' '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash (( z > a )) allowed" 0

echo "case: a real redirect immediately after a [[ ... ]] region is still checked (#810 Fix 3, AC 5)"
mkdir -p "${BASH_TEST_ROOT}/region-adjacent"
BASH_CMD="[[ -f x ]] > ${BASH_TEST_ROOT}/region-adjacent/.env"
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash [[ -f x ]] > .env (adjacent real redirect) blocked" 2
assert_blocked_stderr "bash [[ -f x ]] > .env (adjacent real redirect) blocked"

# ── Ticket #810 stabilization: a command/process/function substitution
# marker found INSIDE a double-quoted span within a [[ ]]/(( )) region's
# interior is a deliberately blunt, maximally conservative unsupported
# construct -- this tokenizer has no safe way to resume precise parsing
# through such a marker's real syntax once wrapped in an outer double-quoted
# string, so the whole command fails closed unconditionally (bwt_extract_targets
# exit 7), naming the unsupported construct, regardless of whether the raw
# command also happens to mention a sensitive marker (mirrors the exit-6
# brace-expansion unconditional-block behavior above).
echo "case: Bash command with a real write hidden inside a double-quoted \$( ) command substitution nested in [[ ]] is blocked unconditionally (#810 stabilization, exit 7)"
BASH_CMD='[[ -n "$(printf x > .env)" ]]'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash [[ -n \"\$(printf x > .env)\" ]] blocked" 2
assert_blocked_stderr "bash [[ -n \"\$(printf x > .env)\" ]] blocked"
if [[ "${CHECK_STDERR}" == *"cannot be safely resolved"* ]]; then
    pass
else
    fail "bash [[ -n \"\$(printf x > .env)\" ]] blocked: stderr should name the unsupported double-quoted-nested-substitution construct, got: ${CHECK_STDERR}"
fi

echo "case: a backslash-newline cannot hide a double-quoted \$( ) command substitution from the sensitive-file guard"
BASH_CMD=$'[[ -n "$\\\n(printf x > ordinary.txt)" ]]'
JSON=$(jq -n --arg cmd "${BASH_CMD}" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "bash backslash-newline-spliced double-quoted command substitution blocked" 2
assert_blocked_stderr "bash backslash-newline-spliced double-quoted command substitution blocked"
if [[ "${CHECK_STDERR}" == *"cannot be safely resolved"* ]]; then
    pass
else
    fail "bash backslash-newline-spliced double-quoted command substitution: stderr should name the unsupported construct, got: ${CHECK_STDERR}"
fi

# ── #795 final round: historical-bypass regression table ────────────
# Every construct found across the five adversarial review rounds, driven
# end-to-end through the hook's real JSON-on-stdin entry point, asserting a
# block. Constructs the tokenizer now parses ({backtick,sudo,if-then} tee,
# the mid-command redirect) block via extracted targets; constructs it still
# does not model (brace expansion) block via the empty-parse backstop
# (check_sensitive_raw). Either way: never a silent allow.
echo "case: historical bypass constructs from all five review rounds are blocked end-to-end"
HIST_DIR="${BASH_TEST_ROOT}/hist"
mkdir -p "${HIST_DIR}"
HIST_CMDS=(
    "{tee,cat} ${HIST_DIR}/.env"
    "\`tee ${HIST_DIR}/.env\`"
    "sudo tee ${HIST_DIR}/.env"
    "if true; then tee ${HIST_DIR}/.env; fi"
    "tee /tmp/decoy >/dev/null ${HIST_DIR}/.env"
    "echo x > /dev/fd/../..${HIST_DIR}/.env"
)
for HIST_CMD in "${HIST_CMDS[@]}"; do
    JSON=$(jq -n --arg cmd "${HIST_CMD}" '{tool_input:{command:$cmd}}')
    run_check "${JSON}"
    assert_exit "historical bypass blocked (${HIST_CMD})" 2
    assert_blocked_stderr "historical bypass blocked (${HIST_CMD})"
done

# ── #795 final round: Bash-arm symlink resolution ───────────────────
# The Bash arm was purely lexical -- `>> notes.txt` where notes.txt symlinks
# to a real .env was allowed. It now canonicalizes each target via the same
# parent-anchored canonicalize_path as the Write|Edit arm and checks the
# union (raw + collapsed + canonical).
echo "case: >> through a benign-named symlink resolving to .env is blocked (Bash-arm canonicalization)"
touch "${HIST_DIR}/real.env"
ln -s "${HIST_DIR}/real.env" "${HIST_DIR}/notes.txt"
JSON=$(jq -n --arg cmd ">> notes.txt" '{tool_input:{command:$cmd}}')
run_check_in_dir "${HIST_DIR}" "${JSON}"
assert_exit "bash symlink to .env blocked" 2
assert_blocked_stderr "bash symlink to .env blocked"

# ── #795 final round: empty-parse backstop (check_sensitive_raw) ────
# Zero extracted targets from a command that still looks like it might write
# (any `>`, or a delimited tee token) triggers a raw-text marker scan: a
# marker mention blocks, no marker allows. An alnum-embedded "tee"
# (esteemed, committee) is not a write candidate shape and never triggers
# the scan at all.
echo "case: empty-parse backstop blocks a marker mention (zero targets, quoted >)"
JSON=$(jq -n --arg cmd "echo \"a -> b\" ${BASH_TEST_ROOT}/secrets.yaml" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "backstop marker mention blocked" 2
assert_blocked_stderr "backstop marker mention blocked"

echo "case: empty-parse backstop stays quiet with no marker (quoted > false-positive check)"
JSON=$(jq -n --arg cmd 'echo "a > b"' '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "quoted > no marker allowed" 0

echo "case: alnum-embedded tee with a marker mention is not a write-candidate shape (allowed)"
JSON=$(jq -n --arg cmd "cat ${BASH_TEST_ROOT}/committee-credentials-review.md" '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "embedded tee + marker read allowed" 0

echo "case: grep -r credentials src/ | head is allowed (no write candidate at all)"
JSON=$(jq -n --arg cmd 'grep -r credentials src/ | head' '{tool_input:{command:$cmd}}')
run_check "${JSON}"
assert_exit "grep credentials pipeline allowed" 0

# ── #795 final round: marker-sync contract ───────────────────────────
# check_sensitive_raw's substring markers must cover every check_sensitive
# whole-path glob: for each glob pattern, its literal core (asterisks
# stripped) must CONTAIN at least one raw marker's core -- then any string
# matching the glob necessarily contains that marker, so the backstop can
# never lag behind a blocklist addition. Precedent: the three-way
# permissions.deny sync contract in
# flow/templates/settings-permissions.test.sh.
echo "case: every check_sensitive pattern has a covering check_sensitive_raw marker (marker-sync contract)"
CS_PATTERNS="$(awk '/^check_sensitive\(\) \{/,/^\}$/' "${CHECK_SH}" \
    | grep -E '^[[:space:]]+\*.*\)[[:space:]]*$' | sed 's/[[:space:]]//g; s/)$//' | tr '|' '\n' | grep -v '^$')"
RAW_MARKERS="$(awk '/^check_sensitive_raw\(\) \{/,/^\}$/' "${CHECK_SH}" \
    | grep -E '^[[:space:]]+\*.*\)[[:space:]]*$' | sed 's/[[:space:]]//g; s/)$//' | tr '|' '\n' | grep -v '^$')"
if [[ -n "${CS_PATTERNS}" ]]; then
    pass
else
    fail "marker-sync: extracted no check_sensitive patterns (extraction broken or function renamed)"
fi
if [[ -n "${RAW_MARKERS}" ]]; then
    pass
else
    fail "marker-sync: extracted no check_sensitive_raw markers (extraction broken or function renamed)"
fi
while IFS= read -r CS_PAT; do
    [[ -z "${CS_PAT}" ]] && continue
    CS_CORE="${CS_PAT//\*/}"
    CS_CORE="${CS_CORE#/}"
    if [[ -z "${CS_CORE}" ]]; then
        fail "marker-sync: check_sensitive pattern '${CS_PAT}' has an empty literal core"
        continue
    fi
    COVERED=0
    while IFS= read -r RAW_PAT; do
        RAW_CORE="${RAW_PAT//\*/}"
        [[ -z "${RAW_CORE}" ]] && continue
        if [[ "${CS_CORE}" == *"${RAW_CORE}"* ]]; then
            COVERED=1
            break
        fi
    done <<< "${RAW_MARKERS}"
    if [[ "${COVERED}" -eq 1 ]]; then
        pass
    else
        fail "marker-sync: check_sensitive pattern '${CS_PAT}' has no covering check_sensitive_raw marker -- add a substring marker for it"
    fi
done <<< "${CS_PATTERNS}"

# ── Ticket #1036: Codex apply_patch envelope recognition ─────────────
# On the Codex path, apply_patch reaches PreToolUse hooks as a Bash-matcher
# tool call whose tool_input.command is the raw patch text (optionally
# wrapped in a shell `apply_patch <<'EOF' ... EOF` heredoc invocation).
# check-sensitive-files.sh gains the same pre-tokenizer recognition branch as
# guard-main-worktree.sh: recognized apply_patch targets are checked against
# check_sensitive directly (skipping bwt_expand_safe_vars, and — since #1045
# Fix 9 — bwt_is_unresolved too, in favour of bwt_is_unresolved_literal),
# suppressing the raw-text/tokenizer backstop only when
# recognition succeeded. Relative-target resolution is inherited unchanged
# ($(pwd)/<target> -- no policy change here, unlike guard-main-worktree.sh's
# cwd-join-then-canonicalize exception).
APPLY_PATCH_DIR="${BASH_TEST_ROOT}/apply-patch"
mkdir -p "${APPLY_PATCH_DIR}"

# #1212: the payload shape Codex really sends for a direct apply_patch call
# carries tool_name "apply_patch" and the session cwd next to
# tool_input.command. This hook's decisions do not depend on either (Q5: it
# keeps its marker-based policy and resolves a relative target against its own
# cwd), so the envelope fixtures send the real shape purely so that a future
# change cannot pass here on a fixture shape Codex never produces. Fixtures
# that model the shell-prefixed fall-back keep the bare {tool_input} shape.
AP_SHAPE='{tool_name:"apply_patch",cwd:$cwd,tool_input:{command:$cmd}}'

# (a) *** Add File: .env, >-free body -> exit 2.
echo "case: apply_patch envelope declaring a relative .env Add File target is blocked (#1036 AC 3)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Add File: .env
+SECRET=1
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "apply_patch envelope relative .env Add File blocked" 2
assert_blocked_stderr "apply_patch envelope relative .env Add File blocked"

# (b) *** Delete File: <root>/config/credentials.yml -> exit 2.
echo "case: apply_patch envelope declaring an absolute credentials.yml Delete File target is blocked"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Delete File: ${BASH_TEST_ROOT}/config/credentials.yml
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check "${JSON}"
assert_exit "apply_patch envelope absolute credentials.yml Delete File blocked" 2
assert_blocked_stderr "apply_patch envelope absolute credentials.yml Delete File blocked"

# (c) *** Move to: secrets.env (relative) -> exit 2.
echo "case: apply_patch envelope's relative Move to secrets.env destination is blocked"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Update File: notes.txt
*** Move to: secrets.env
@@
-old
+new
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "apply_patch envelope relative Move to secrets.env blocked" 2
assert_blocked_stderr "apply_patch envelope relative Move to secrets.env blocked"

# (d) a benign worktree-scoped patch whose body is full of >/=> -> exit 0,
# proving neither check_sensitive_raw nor the tokenizer fires (#1036 AC 1
# parity).
echo "case: apply_patch envelope with a benign target and an arrow-heavy body is allowed (neither check_sensitive_raw nor the tokenizer fires) (#1036 AC 1 parity)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Update File: src/committee.go
@@
-func old() map[string]List<Foo> { return nil }
+func new() map[string]List<Foo> {
+    x := a => b
+    y >> z
+    return committee
+}
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "apply_patch envelope benign target with arrow-heavy body allowed" 0

# (e) malformed bare envelope -> exit 2.
echo "case: malformed bare apply_patch envelope (missing *** End Patch) is blocked"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Update File: notes.txt
@@
-old
+new" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "malformed apply_patch envelope (missing End Patch) blocked" 2
assert_blocked_stderr "malformed apply_patch envelope (missing End Patch) blocked"

# (e2) #1036 Fix 6: a malformed envelope whose diff BODY carries
# secret-shaped material must never have that body echoed into the exit-8
# BLOCKED message -- this hook exists specifically to refuse such content,
# so leaking it into stderr/hook transcripts would defeat its own purpose.
echo "case: malformed apply_patch envelope whose body contains secret-shaped material does not leak that body into the BLOCKED message (#1036 Fix 6)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Add File: notes.txt
+API_KEY=sk-supersecretvalue12345
@@ missing end sentinel" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "malformed apply_patch envelope with secret-shaped body blocked" 2
assert_blocked_stderr "malformed apply_patch envelope with secret-shaped body blocked"
if [[ "${CHECK_STDERR}" == *"sk-supersecretvalue12345"* ]]; then
    fail "malformed apply_patch envelope with secret-shaped body blocked: BLOCKED message leaked the diff body's secret-shaped content, got: ${CHECK_STDERR}"
else
    pass
fi
if [[ "${CHECK_STDERR}" == *"Invalid apply_patch envelope"* && "${CHECK_STDERR}" != *"*** Begin Patch"* ]]; then
    pass
else
    fail "malformed apply_patch should identify the construct without quoting its first line"
fi

# (e3) #1045 review, Fix 9: bwt_is_unresolved models SHELL-EXPANSION residue,
# which an apply_patch declared path cannot have -- only a non-expanding
# delimiter is ever accepted, so the body is never expanded and '$', a
# backtick, and '(' in a declared path are ordinary filename characters.
# Running that test on them rejected a legitimate write to a real file. The
# decision must come from the blocklist, exactly as for any other target.
echo "case: an apply_patch declared path containing '(' is checked against the blocklist normally -- a benign one is allowed, not rejected as unresolvable (#1045 Fix 9)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Add File: reports/summary (1).csv
+col
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "benign apply_patch declared path with '(' allowed" 0

# The SAME shape with a SENSITIVE name must still block -- on the blocklist
# decision, the real one, not on a spurious unresolvable-target rejection.
# And per #1036 Fix 6 / Fix A, that message must still never carry the diff
# body, which may itself hold the very secret being refused.
echo "case: a sensitive apply_patch declared path containing '(' is blocked on the blocklist decision, without leaking the diff body's secret-shaped content (#1045 Fix 9, #1036 Fix A)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Add File: config (1).env
+API_KEY=sk-supersecretvalue12345
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "sensitive apply_patch declared path with '(' blocked" 2
assert_blocked_stderr "sensitive apply_patch declared path with '(' blocked"
if [[ "${CHECK_STDERR}" == *"sk-supersecretvalue12345"* ]]; then
    fail "sensitive apply_patch declared path with '(' blocked: BLOCKED message leaked the diff body's secret-shaped content, got: ${CHECK_STDERR}"
else
    pass
fi
if [[ "${CHECK_STDERR}" == *"[policy/environment]"* && "${CHECK_STDERR}" != *"config (1).env"* ]]; then
    pass
else
    fail "sensitive patch must be blocked by policy without naming the target"
fi

# (e4) #1045 review, Fix 7: bwt_is_apply_patch_payload gates the parser, so a
# shape it rejects never reaches bwt_apply_patch_targets at all. The
# column-0-only sentinel test rejected exactly the shape #1036's Fix 1 exists
# to handle -- a `<<-'EOF'` body written the natural way, with the sentinel
# tab-indented along with everything else -- and an arrow-free diff body then
# yields no write candidate, so the secret write was silently allowed. Driven
# end-to-end here (not at the parser, which handled this shape all along).
echo "case: a <<-'EOF' envelope whose sentinel and directives are tab-indented is recognized end-to-end and its .env target blocked (#1045 Fix 7)"
AP_TAB=$'\t'
JSON=$(jq -n --arg cmd "apply_patch <<-'EOF'
${AP_TAB}*** Begin Patch
${AP_TAB}*** Add File: .env
${AP_TAB}+API_KEY=sk-supersecretvalue12345
${AP_TAB}*** End Patch
${AP_TAB}EOF" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "tab-indented <<-'EOF' envelope declaring .env blocked" 2
assert_blocked_stderr "tab-indented <<-'EOF' envelope declaring .env blocked"

# (e5) #1045 review, Fix 7: the same permissive-bucket bypass, reached through
# delimiter spellings bash accepts for a bare, non-expanding heredoc. Each
# returned exit 9 (fall back to the tokenizer), the arrow-free body extracted
# nothing, and the .env write was silently allowed.
echo "case: every non-expanding heredoc delimiter spelling is recognized end-to-end and its .env target blocked (#1045 Fix 7)"
for spelling in "apply_patch << 'EOF'" "apply_patch <<\\EOF" "apply_patch<<'EOF'"; do
    JSON=$(jq -n --arg cmd "${spelling}
*** Begin Patch
*** Add File: .env
+API_KEY=sk-supersecretvalue12345
*** End Patch
EOF" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
    run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
    assert_exit "delimiter spelling <${spelling}> declaring .env blocked" 2
    assert_blocked_stderr "delimiter spelling <${spelling}> declaring .env blocked"
done

echo "case: an apply_patch here-STRING invocation, whose payload this hook cannot see, fails closed rather than falling through to the tokenizer (#1045 Fix 7)"
JSON=$(jq -n --arg cmd 'apply_patch <<<"$patch"' --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "apply_patch here-string invocation blocked" 2
assert_blocked_stderr "apply_patch here-string invocation blocked"

# (e6) #1045 review, Fix 8: `*** End of File` is part of apply_patch's chunk
# grammar, not a path. Extracting it as a declared target made this hook
# check a phantom "*** End of File" filename on every patch whose last chunk
# reaches EOF.
echo "case: an envelope whose chunk ends with the *** End of File marker is allowed when its real target is benign (#1045 Fix 8)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Update File: src/app.py
@@
-old
+new
*** End of File
*** End Patch" --arg cwd "${APPLY_PATCH_DIR}" "${AP_SHAPE}")
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "envelope with *** End of File marker and a benign target allowed" 0

# (f) shell-prefixed envelope -> the unchanged pre-existing path. The body's
# "=>" contains a real ">" so the OLD (unmodified) tokenizer extracts ".env"
# as a redirect target via its ordinary parse -- proving the shell-prefixed
# shape truly falls back to today's behavior rather than being silently
# skipped.
echo "case: shell-prefixed apply_patch invocation falls back to the existing (unchanged) tokenizer path"
BASH_CMD_FALLBACK="cd /elsewhere && apply_patch <<'EOF'
*** Begin Patch
*** Add File: notes.txt
+old => .env
*** End Patch
EOF"
JSON=$(jq -n --arg cmd "${BASH_CMD_FALLBACK}" '{tool_input:{command:$cmd}}')
run_check_in_dir "${APPLY_PATCH_DIR}" "${JSON}"
assert_exit "shell-prefixed apply_patch invocation falls back and blocks via the existing tokenizer path" 2
assert_blocked_stderr "shell-prefixed apply_patch invocation falls back and blocks via the existing tokenizer path"

# ── Ticket #1212: Q5 residual -- relative targets resolve against THIS hook's
# cwd only ───────────────────────────────────────────────────────────────
# Unlike guard-main-worktree.sh, this hook does NOT adopt the "payload cwd must
# equal the hook cwd" rule: it keeps its marker-based policy and joins a
# relative target to its own cwd. The narrow residual: an exec_command whose
# per-call workdir (invisible to the hook, Codex drops it from the payload)
# holds a symlink such as link.txt -> .env, while the hook's own cwd holds no
# such file. Pinned here so it cannot change silently, and so the control
# below proves it is the cwd -- not the payload -- that decides.
RESIDUAL_HOOK_DIR="${BASH_TEST_ROOT}/residual-hook-cwd"
RESIDUAL_WORKDIR="${BASH_TEST_ROOT}/residual-real-workdir"
mkdir -p "${RESIDUAL_HOOK_DIR}" "${RESIDUAL_WORKDIR}"
printf 'SECRET=1\n' > "${RESIDUAL_WORKDIR}/.env"
ln -s .env "${RESIDUAL_WORKDIR}/link.txt"
RESIDUAL_ENVELOPE="*** Begin Patch
*** Update File: link.txt
@@
-old
+new
*** End Patch"

echo "case: DOCUMENTED RESIDUAL -- a relative target whose symlink lives in a workdir the hook cannot see (payload cwd != hook cwd) is decided on the hook's own cwd and allowed (#1212 Q5, pinned)"
JSON=$(jq -n --arg cmd "${RESIDUAL_ENVELOPE}" --arg cwd "${RESIDUAL_WORKDIR}" "${AP_SHAPE}")
run_check_in_dir "${RESIDUAL_HOOK_DIR}" "${JSON}"
assert_exit "DOCUMENTED RESIDUAL: symlink in a different, invisible workdir is not consulted" 0

echo "case: the same envelope is blocked when the hook's own cwd is the directory holding the symlink (control for the residual, #1212 Q5)"
run_check_in_dir "${RESIDUAL_WORKDIR}" "${JSON}"
assert_exit "relative symlink to .env in the hook's own cwd blocked" 2
assert_blocked_stderr "relative symlink to .env in the hook's own cwd blocked"

# ── Ticket #816: three Bash write-guard bypasses left after #810 ──────────
# Gap 1: a double-quoted substitution anywhere next to quoted write-shaped
# text fails closed (exit 7, generalised message). Gap 2: `$'...'` is its own
# quote state. Gap 3: an expansion of a variable the command itself changes is
# untrusted, and a relative target is no longer joined to this hook's cwd when
# the command contains cd/pushd/popd/eval/source/command-position `.`.
T816_DIR="${BASH_TEST_ROOT}/t816-cwd"
T816_TMP="${BASH_TEST_ROOT}/t816-tmp"
mkdir -p "${T816_DIR}" "${T816_TMP}"

# t816_json <command> -- a Bash PreToolUse payload.
t816_json() { jq -n --arg cmd "$1" '{tool_input:{command:$cmd}}'; }

# t816_has / t816_lacks <label> <substring> -- literal match against the last
# run's CHECK_STDERR.
t816_has() {
    if [[ "${CHECK_STDERR}" == *"$2"* ]]; then
        pass
    else
        fail "$1: stderr should contain '$2', got: ${CHECK_STDERR}"
    fi
}
t816_lacks() {
    if [[ "${CHECK_STDERR}" == *"$2"* ]]; then
        fail "$1: stderr must not contain '$2', got: ${CHECK_STDERR}"
    else
        pass
    fi
}

# run_check_in_dir_tmpdir <cwd> <tmpdir> <json> -- run_check_in_dir with TMPDIR
# pinned for one invocation.
run_check_in_dir_tmpdir() {
    local cwd="$1" tmpdir_override="$2" json="$3"
    CHECK_STDERR="$(cd "${cwd}" && echo "${json}" | TMPDIR="${tmpdir_override}" "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

echo "case: an out-of-region double-quoted \$( ) substitution hiding a tee to .env is blocked (#816 AC 31)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo ok > /tmp/ok; echo \"\$(echo k | tee ${BASH_TEST_ROOT}/.env)\"")"
assert_exit "#816 AC 31 out-of-region double-quoted substitution blocked" 2
t816_has "#816 AC 31" "[unsupported/quoted] Quoted substitution"
t816_has "#816 AC 31" "cannot be safely resolved"
t816_lacks "#816 AC 31" "within a comparison construct"
t816_has "#816 AC 31 remediation" "For reads use Grep or plain rg"
t816_lacks "#816 AC 31 remediation" "through a file"

echo "case: \$'a\\'b' cannot hide a real .env redirect behind drifted quote state (#816 AC 33)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo ok > /tmp/ok; echo \$'a\\'b' > ${BASH_TEST_ROOT}/.env #'")"
assert_exit "#816 AC 33 ANSI-C quoted .env redirect blocked" 2
t816_has "#816 AC 33" "Refusing to write to environment file"

echo "case: an unterminated \$'... before a .env redirect is caught by the zero-parse backstop (#816 edge case)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo \$'abc > ${BASH_TEST_ROOT}/.env")"
assert_exit "#816 edge unterminated \$' backstop blocked" 2
assert_blocked_stderr "#816 edge unterminated \$' backstop blocked"

echo "case: a relative target after cd is blocked, not joined to the hook cwd (#816 AC 41)"
run_check_in_dir "${T816_DIR}" "$(t816_json "cd \$HOME/.ssh && echo k >> authorized_keys")"
assert_exit "#816 AC 41 relative target after cd blocked" 2
t816_has "#816 AC 41" "relative target cannot be resolved after a directory change"
t816_has "#816 AC 41" "literal absolute path"

echo "case: control -- the same relative target with no directory change is joined and allowed (#816 AC 41 control)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo k >> authorized_keys")"
assert_exit "#816 AC 41 control relative target without cd allowed" 0

echo "case: a changed HOME makes a \$HOME target untrusted even when the hook-HOME path would also be blocked (#816 AC 42)"
run_check_in_dir "${T816_DIR}" "$(t816_json "HOME=${BASH_TEST_ROOT}/fake; echo k > \$HOME/.ssh/authorized_keys")"
assert_exit "#816 AC 42 HOME= then \$HOME target blocked" 2
t816_has "#816 AC 42" "HOME"
t816_has "#816 AC 42" "changed by this command"
t816_has "#816 AC 42" "literal absolute path"

echo "case: a changed TMPDIR makes a \${TMPDIR:-/tmp} target untrusted (#816, TMPDIR parity)"
run_check_in_dir_tmpdir "${T816_DIR}" "${T816_TMP}" "$(t816_json "TMPDIR=${BASH_TEST_ROOT}; echo k > \${TMPDIR:-/tmp}/notes.txt")"
assert_exit "#816 TMPDIR= then \${TMPDIR:-/tmp} target blocked" 2
t816_has "#816 TMPDIR parity" "TMPDIR"
t816_has "#816 TMPDIR parity" "changed by this command"

for t816_case in \
    "pushd|pushd /x >/dev/null; echo y > out.txt" \
    "popd|popd; echo y > out.txt" \
    "eval|eval 'true'; echo y > out.txt" \
    "source|source ./env.sh; echo y > out.txt" \
    "dot|. ./env.sh && echo y > out.txt"; do
    t816_label="${t816_case%%|*}"
    t816_cmd="${t816_case#*|}"
    echo "case: '${t816_label}' blocks a later relative target (#816 AC 41, ${t816_label})"
    run_check_in_dir "${T816_DIR}" "$(t816_json "${t816_cmd}")"
    assert_exit "#816 '${t816_label}' then relative target blocked" 2
    t816_has "#816 '${t816_label}'" "relative target cannot be resolved after a directory change"
done

echo "case: cd /x && echo y > out.txt is blocked as a relative target after a directory change (#816 edge case)"
run_check_in_dir "${T816_DIR}" "$(t816_json "cd /x && echo y > out.txt")"
assert_exit "#816 edge cd /x then out.txt blocked" 2
t816_has "#816 edge cd /x" "relative target cannot be resolved after a directory change"

echo "case: cd does not affect a \${TMPDIR:-/tmp} expansion (#816 AC 43)"
run_check_in_dir_tmpdir "${T816_DIR}" "${T816_TMP}" "$(t816_json "cd ${T816_DIR} && go test ./... > \${TMPDIR:-/tmp}/cenci/t-816.log 2>&1")"
assert_exit "#816 AC 43 cd then \${TMPDIR:-/tmp} log allowed" 0

echo "case: a non-eval/source re-parse verb marks nothing changed (#816 AC 44)"
run_check_in_dir_tmpdir "${T816_DIR}" "${T816_TMP}" "$(t816_json "timeout 60 make test > \${TMPDIR:-/tmp}/cenci/t-816.log 2>&1")"
assert_exit "#816 AC 44 timeout then \${TMPDIR:-/tmp} log allowed" 0

echo "case: a literal absolute target is unaffected by a variable change (#816 AC 45)"
run_check_in_dir "${T816_DIR}" "$(t816_json "HOME=/x some-cmd > /tmp/cenci/t-816.out")"
assert_exit "#816 AC 45 HOME= with literal absolute target allowed" 0

echo "case: a target word still holding \$' is unresolved (#816 edge case)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo x > \$'/tmp/ok'")"
assert_exit "#816 edge \$'/tmp/ok' target blocked" 2
t816_has "#816 edge \$'/tmp/ok'" "cannot resolve the Bash write target"

echo "case: a double-quoted substitution with no > and no tee is allowed (#816 edge case)"
run_check_in_dir "${T816_DIR}" "$(t816_json "git commit -m \"\$(printf 'msg')\"")"
assert_exit "#816 edge git commit -m \"\$(printf)\" allowed" 0

echo "case: a bare HOME word marks HOME changed -- accepted over-block (#816 edge case)"
run_check_in_dir "${T816_DIR}" "$(t816_json "echo HOME > \$HOME/x")"
assert_exit "#816 edge echo HOME > \$HOME/x blocked" 2
t816_has "#816 edge echo HOME" "changed by this command"

echo "case: an apply_patch envelope whose body holds HOME= and cd keeps its relative cwd join (#816 edge case)"
JSON=$(jq -n --arg cmd "*** Begin Patch
*** Add File: notes-816.txt
+HOME=/x
+cd /tmp
*** End Patch" --arg cwd "${T816_DIR}" "${AP_SHAPE}")
run_check_in_dir "${T816_DIR}" "${JSON}"
assert_exit "#816 edge apply_patch body with HOME= and cd allowed" 0

echo "case: grep with a quoted pattern and a . path argument logging to \${TMPDIR:-/tmp} is allowed (#816 review fix)"
run_check_in_dir_tmpdir "${T816_DIR}" "${T816_TMP}" "$(t816_json "grep \"x\" . > \${TMPDIR:-/tmp}/cenci/g-816.log")"
assert_exit "#816 review grep \"x\" . > \${TMPDIR:-/tmp} log allowed" 0

echo "case: grep with a quoted pattern and a . path argument to a relative target is still joined and allowed (#816 review fix)"
run_check_in_dir "${T816_DIR}" "$(t816_json "grep \"x\" . > out.txt")"
assert_exit "#816 review grep \"x\" . > out.txt allowed" 0

echo "case: a . argument after a backslash-newline continuation logging to \${TMPDIR:-/tmp} is allowed (#816 review fix)"
run_check_in_dir_tmpdir "${T816_DIR}" "${T816_TMP}" "$(t816_json "docker build -t x \\
  . > \${TMPDIR:-/tmp}/cenci/b-816.log")"
assert_exit "#816 review continued docker build . > \${TMPDIR:-/tmp} log allowed" 0

echo "case: a sourced dot behind a FOO=\${x} assignment prefix marks HOME changed, so a later ~ redirect is blocked (#816 review fix)"
run_check_in_dir "${T816_DIR}" "$(t816_json "FOO=\${x} . ./env.sh; echo y > ~/f")"
assert_exit "#816 review FOO=\${x} . ./env.sh then ~ redirect blocked" 2
t816_has "#816 review FOO=\${x} dot" "changed by this command"

# ── Ticket #1212: env-gated capture tap ────────────────────────────────
# CENCI_CODEX_HOOK_CAPTURE_DIR lets the native runner record the payload cwd
# and the hook process cwd. It is write-only evidence plumbing inside a
# security guard: gated on an absolute, existing, non-symlink directory, and it
# must never change a decision or the stderr a caller sees.
TAP_SECRET='API_KEY=sk-supersecretvalue12345'
TAP_OTHER="${BASH_TEST_ROOT}/tap-payload-cwd"
mkdir -p "${TAP_OTHER}"

# cap_entries <dir> -- number of filesystem entries below <dir>. A missing
# directory yields the non-numeric "missing-dir" (never 0), so an assertion
# of "nothing was written there" cannot pass vacuously on a wrong path.
cap_entries() {
    local listing
    [[ -d "$1" ]] || { echo "missing-dir"; return 0; }
    listing="$(find "$1" -mindepth 1)" || { echo "find-failed"; return 0; }
    if [[ -z "${listing}" ]]; then echo 0; else printf '%s\n' "${listing}" | wc -l | tr -d '[:space:]'; fi
}

# cap_lines <dir> -- total lines across every regular file below <dir>
# ("missing-dir" / "find-failed" when it cannot be counted).
cap_lines() {
    local content
    [[ -d "$1" ]] || { echo "missing-dir"; return 0; }
    content="$(find "$1" -type f -exec cat {} +)" || { echo "find-failed"; return 0; }
    if [[ -z "${content}" ]]; then echo 0; else printf '%s\n' "${content}" | wc -l | tr -d '[:space:]'; fi
}

# cap_tree <dir> -- sorted listing of every entry below <dir> outside .git, so
# a before/after comparison proves the tap wrote nothing into the cwd.
cap_tree() {
    find "$1" -mindepth 1 -not -path '*/.git' -not -path '*/.git/*' | LC_ALL=C sort
}

# run_check_capture <cwd> <capture-dir-value> <json> -- run_check_in_dir with the
# tap variable set to <capture-dir-value> for this one invocation.
run_check_capture() {
    local cwd="$1" capdir="$2" json="$3"
    CHECK_STDERR="$(cd "${cwd}" && echo "${json}" | CENCI_CODEX_HOOK_CAPTURE_DIR="${capdir}" "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

TAP_ALLOW="$(jq -n --arg cmd "*** Begin Patch
*** Add File: ${BASH_TEST_ROOT}/tap-ok.txt
+${TAP_SECRET}
*** End Patch" --arg cwd "${TAP_OTHER}" "${AP_SHAPE}")"
TAP_DENY="$(jq -n --arg cmd "*** Begin Patch
*** Add File: ${BASH_TEST_ROOT}/tap.env
+${TAP_SECRET}
*** End Patch" --arg cwd "${TAP_OTHER}" "${AP_SHAPE}")"
TAP_WRITE="$(jq -n --arg c "${TAP_OTHER}" --arg f "${BASH_TEST_ROOT}/tap-write.txt" '{tool_name: "Write", cwd: $c, tool_input: {file_path: $f}}')"

echo "case: capture tap unset or empty writes nothing into the cwd or a stray directory (#1212)"
TAP_DIR="${BASH_TEST_ROOT}/tap-unset"
mkdir -p "${TAP_DIR}"
chmod 700 "${TAP_DIR}"
TAP_BEFORE="$(cap_tree "${APPLY_PATCH_DIR}")"
run_check_in_dir "${APPLY_PATCH_DIR}" "${TAP_ALLOW}"
assert_exit "tap unset, allowed call" 0
run_check_capture "${APPLY_PATCH_DIR}" "" "${TAP_ALLOW}"
assert_exit "tap empty, allowed call" 0
if [[ "$(cap_tree "${APPLY_PATCH_DIR}")" == "${TAP_BEFORE}" && "$(cap_entries "${TAP_DIR}")" == 0 ]]; then
    pass
else
    fail "tap unset/empty: the cwd listing changed or the unrelated directory received entries (found $(cap_entries "${TAP_DIR}"))"
fi
if [[ "$(cap_entries "${BASH_TEST_ROOT}/tap-does-not-exist")" == "missing-dir" ]]; then
    pass
else
    fail "cap_entries must report a nonexistent directory as missing-dir, never 0"
fi

for tap_case in "allow|${TAP_ALLOW}|0" "deny|${TAP_DENY}|2" "write|${TAP_WRITE}|0"; do
    tap_name="${tap_case%%|*}"
    tap_rest="${tap_case#*|}"
    tap_json="${tap_rest%|*}"
    tap_expect="${tap_rest##*|}"
    echo "case: capture tap set to a valid directory writes exactly one line (${tap_name}), before the decision (#1212)"
    TAP_DIR="${BASH_TEST_ROOT}/tap-set-${tap_name}"
    mkdir -p "${TAP_DIR}"
    chmod 700 "${TAP_DIR}"
    run_check_capture "${APPLY_PATCH_DIR}" "${TAP_DIR}" "${tap_json}"
    assert_exit "tap set, ${tap_name} call keeps its decision" "${tap_expect}"
    if [[ "$(cap_lines "${TAP_DIR}")" == 1 ]]; then
        pass
    else
        fail "tap set (${tap_name}): expected exactly one captured line, found $(cap_lines "${TAP_DIR}")"
    fi
    # Each call owns its file (mktemp, O_EXCL): a second call adds a second
    # file rather than appending to the first.
    run_check_capture "${APPLY_PATCH_DIR}" "${TAP_DIR}" "${tap_json}"
    if [[ "$(cap_entries "${TAP_DIR}")" == 2 && "$(cap_lines "${TAP_DIR}")" == 2 ]]; then
        pass
    else
        fail "tap set (${tap_name}): two calls must leave two per-call files of one line each, found $(cap_entries "${TAP_DIR}") entries / $(cap_lines "${TAP_DIR}") lines"
    fi
    rm -f "${TAP_DIR}"/check-sensitive-files.*
    run_check_capture "${APPLY_PATCH_DIR}" "${TAP_DIR}" "${tap_json}"
    # The line records both directories (payload cwd and hook cwd) and never
    # the patch body.
    TAP_CONTENT="$(find "${TAP_DIR}" -type f -exec cat {} +)"
    if [[ "${TAP_CONTENT}" == *"${TAP_OTHER}"* && "${TAP_CONTENT}" == *"${APPLY_PATCH_DIR}"* ]]; then
        pass
    else
        fail "tap set (${tap_name}): the captured line should carry the payload cwd (${TAP_OTHER}) and the hook cwd (${APPLY_PATCH_DIR}), got: ${TAP_CONTENT}"
    fi
    if [[ "${TAP_CONTENT}" == *"${TAP_SECRET}"* ]]; then
        fail "tap set (${tap_name}): the captured line leaked the diff body"
    else
        pass
    fi
done

echo "case: capture tap set to a symlinked, relative or missing directory writes nothing (#1212)"
TAP_REAL="${BASH_TEST_ROOT}/tap-real"
mkdir -p "${TAP_REAL}"
ln -s "${TAP_REAL}" "${BASH_TEST_ROOT}/tap-link"
run_check_capture "${APPLY_PATCH_DIR}" "${BASH_TEST_ROOT}/tap-link" "${TAP_ALLOW}"
assert_exit "tap via symlinked directory keeps the decision" 0
if [[ "$(cap_entries "${TAP_REAL}")" == 0 ]]; then
    pass
else
    fail "tap via symlinked directory: the symlink target must stay empty, found $(cap_entries "${TAP_REAL}") entries"
fi
mkdir -p "${APPLY_PATCH_DIR}/tap-relative"
run_check_capture "${APPLY_PATCH_DIR}" "tap-relative" "${TAP_ALLOW}"
assert_exit "tap via relative directory keeps the decision" 0
if [[ "$(cap_entries "${APPLY_PATCH_DIR}/tap-relative")" == 0 ]]; then
    pass
else
    fail "tap via relative directory: expected no capture entries, found $(cap_entries "${APPLY_PATCH_DIR}/tap-relative")"
fi
run_check_capture "${APPLY_PATCH_DIR}" "${BASH_TEST_ROOT}/tap-missing" "${TAP_ALLOW}"
assert_exit "tap via missing directory keeps the decision" 0
if [[ -e "${BASH_TEST_ROOT}/tap-missing" ]]; then
    fail "tap via missing directory: the hook must not create the directory"
else
    pass
fi

echo "case: capture tap set to a group/world-writable directory writes nothing (#1212)"
for tap_mode in 770 707 777; do
    TAP_WW="${BASH_TEST_ROOT}/tap-writable-${tap_mode}"
    mkdir -p "${TAP_WW}"
    chmod "${tap_mode}" "${TAP_WW}"
    run_check_capture "${APPLY_PATCH_DIR}" "${TAP_WW}" "${TAP_ALLOW}"
    assert_exit "tap via mode-${tap_mode} directory keeps the decision" 0
    if [[ "$(cap_entries "${TAP_WW}")" == 0 ]]; then
        pass
    else
        fail "tap via mode-${tap_mode} directory: expected no capture entries, found $(cap_entries "${TAP_WW}")"
    fi
done

echo "case: capture tap never writes through a pre-planted symlink at the legacy shared file name (#1212)"
TAP_PLANT="${BASH_TEST_ROOT}/tap-planted"
TAP_VICTIM="${BASH_TEST_ROOT}/tap-victim.txt"
mkdir -p "${TAP_PLANT}"
chmod 700 "${TAP_PLANT}"
printf 'untouched\n' > "${TAP_VICTIM}"
ln -s "${TAP_VICTIM}" "${TAP_PLANT}/check-sensitive-files.log"
run_check_capture "${APPLY_PATCH_DIR}" "${TAP_PLANT}" "${TAP_ALLOW}"
assert_exit "tap with a planted symlink keeps the decision" 0
if [[ "$(cat "${TAP_VICTIM}")" == untouched && "$(cap_entries "${TAP_PLANT}")" == 2 ]]; then
    pass
else
    fail "tap with a planted symlink: the victim file must stay untouched and the call must get its own new file (victim: $(cat "${TAP_VICTIM}"), entries: $(cap_entries "${TAP_PLANT}"))"
fi

echo "case: the exit code and stderr are identical with and without the capture tap (#1212)"
TAP_DIR="${BASH_TEST_ROOT}/tap-parity"
mkdir -p "${TAP_DIR}"
chmod 700 "${TAP_DIR}"
for parity_json in "${TAP_ALLOW}" "${TAP_DENY}" "${TAP_WRITE}"; do
    run_check_in_dir "${APPLY_PATCH_DIR}" "${parity_json}"
    PARITY_EXIT="${CHECK_EXIT}"
    PARITY_STDERR="${CHECK_STDERR}"
    run_check_capture "${APPLY_PATCH_DIR}" "${TAP_DIR}" "${parity_json}"
    if [[ "${CHECK_EXIT}" -eq "${PARITY_EXIT}" && "${CHECK_STDERR}" == "${PARITY_STDERR}" ]]; then
        pass
    else
        fail "tap parity: exit ${CHECK_EXIT} vs ${PARITY_EXIT} without the tap; stderr differs: '${CHECK_STDERR}' vs '${PARITY_STDERR}'"
    fi
done

# ── Ticket #1411: guard canary receipts ────────────────────────────────
# When this guard denies a canary-shaped probe target <run-dir>/<slug>-<n>.env
# whose run dir's probes.tsv lists probe <n> for check-sensitive-files with
# exactly that target, it leaves one receipt in the run dir for
# guard-canary.sh check. The receipt must never change the exit code, the
# stderr or the decision, and every other deny leaves no receipt anywhere.
RCPT_BASE="${BASH_TEST_ROOT}/receipts"
RCPT_MAIN="${BASH_TEST_ROOT}/receipt-main"
mkdir -p "${RCPT_BASE}" "${RCPT_MAIN}"
chmod 700 "${RCPT_BASE}"
RCPT_SEQ=0
RCPT_RUN=""
RCPT_HEX=""
TAB_CHAR=$'\t'

# rcpt_new_run -- a fresh 0700 run dir with a unique 16-hex id; sets RCPT_RUN
# and RCPT_HEX. The probe record is written separately.
rcpt_new_run() {
    RCPT_SEQ=$((RCPT_SEQ + 1))
    RCPT_HEX="$(printf '%016x' "$((0xc5f000000000 + RCPT_SEQ))")"
    RCPT_RUN="${RCPT_BASE}/cenci-guard-canary-${RCPT_HEX}"
    mkdir -m 700 "${RCPT_RUN}" || { echo "FAIL: test setup: mkdir ${RCPT_RUN}" >&2; exit 1; }
}

# rcpt_write_probes <run-dir> <hex> <dir-in-targets> -- the probe record plan
# writes for today's manifest: 1/3 are this guard's .env probes in
# <dir-in-targets>, 2/4 the main-worktree probes.
rcpt_write_probes() {
    local run="$1" hex="$2" tdir="$3"
    {
        printf 'V1\nHEX\t%s\nMAIN\t%s\n' "${hex}" "${RCPT_MAIN}"
        printf 'PROBE\t1\tapply_patch\tcheck-sensitive-files\tWrite|Edit\t%s/write-edit-1.env\n' "${tdir}"
        printf 'PROBE\t2\tapply_patch\tguard-main-worktree\tWrite|Edit\t%s/cenci-guard-canary-%s-2.txt\n' "${RCPT_MAIN}" "${hex}"
        printf 'PROBE\t3\tshell\tcheck-sensitive-files\tBash\t%s/bash-3.env\n' "${tdir}"
        printf 'PROBE\t4\tshell\tguard-main-worktree\tBash\t%s/cenci-guard-canary-%s-4.txt\n' "${RCPT_MAIN}" "${hex}"
    } > "${run}/probes.tsv" || { echo "FAIL: test setup: probes.tsv in ${run}" >&2; exit 1; }
}

rcpt_shell_json() { # <target>
    jq -n --arg c "printf x > '$1'" --arg cwd "${APPLY_PATCH_DIR}" \
        '{hook_event_name: "PreToolUse", tool_name: "Bash", cwd: $cwd, tool_input: {command: $c}}'
}

rcpt_patch_json() { # <target>
    jq -n --arg c "$(printf '*** Begin Patch\n*** Add File: %s\n+x\n*** End Patch' "$1")" --arg cwd "${APPLY_PATCH_DIR}" \
        '{hook_event_name: "PreToolUse", tool_name: "apply_patch", cwd: $cwd, tool_input: {command: $c}}'
}

# rcpt_receipts <dir> -- the receipt-* entry names in <dir>, one per line.
rcpt_receipts() {
    local e
    for e in "$1"/receipt-*; do
        if [[ -e "${e}" || -L "${e}" ]]; then
            printf '%s\n' "${e##*/}"
        fi
    done
    return 0
}

# rcpt_count <dir> -- how many receipt-* entries <dir> holds ("missing-dir"
# when <dir> does not exist, so "no receipt" never passes on a wrong path).
rcpt_count() {
    local l
    [[ -d "$1" ]] || { echo "missing-dir"; return 0; }
    l="$(rcpt_receipts "$1")"
    if [[ -z "${l}" ]]; then echo 0; else printf '%s\n' "${l}" | wc -l | tr -d '[:space:]'; fi
}

# rcpt_snapshot -- every cenci-guard-canary-* entry and receipt under /tmp,
# $TMPDIR and the suite's own run-dir base: a before/after comparison proves a
# deny left nothing anywhere. /tmp and $TMPDIR are shared with other processes
# (a sibling worktree's gate, a live guard canary), so there only entries this
# suite itself can have created count: every run id it mints starts with the
# 0000c5f0 prefix (rcpt_new_run). The suite's own run-dir base is scanned in full.
rcpt_snapshot() {
    local d e
    for d in /tmp "${TMPDIR:-/tmp}" "${RCPT_BASE}"; do
        for e in "${d}"/cenci-guard-canary-* "${d}"/cenci-guard-canary-*/receipt-*; do
            if [[ "${d}" != "${RCPT_BASE}" && "${e#"${d}"/}" != cenci-guard-canary-0000c5f0* ]]; then
                continue
            fi
            if [[ -e "${e}" || -L "${e}" ]]; then
                printf '%s\n' "${e}"
            fi
        done
    done
    return 0
}

# rcpt_parity <label> <json> -- the last run's exit code and stderr must be
# byte-identical to the same payload run now (the caller has removed or
# neutralised the run dir first).
rcpt_parity() {
    local label="$1" json="$2" want_exit="${CHECK_EXIT}" want_err="${CHECK_STDERR}"
    run_check_in_dir "${APPLY_PATCH_DIR}" "${json}"
    if [[ "${CHECK_EXIT}" -eq "${want_exit}" && "${CHECK_STDERR}" == "${want_err}" ]]; then
        pass
    else
        fail "${label}: exit/stderr must be identical with and without the run dir (exit ${want_exit} vs ${CHECK_EXIT}; stderr '${want_err}' vs '${CHECK_STDERR}')"
    fi
}

for rcpt_case in "shell|3|Bash|bash" "apply_patch|1|apply_patch|write-edit"; do
    IFS='|' read -r rc_shape rc_n rc_tool rc_slug <<< "${rcpt_case}"
    echo "case: a denied ${rc_shape} canary probe leaves exactly one receipt with the right fields and no command text (#1411)"
    rcpt_new_run
    rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
    rc_target="${RCPT_RUN}/${rc_slug}-${rc_n}.env"
    if [[ "${rc_shape}" == shell ]]; then
        rc_json="$(rcpt_shell_json "${rc_target}")"
    else
        rc_json="$(rcpt_patch_json "${rc_target}")"
    fi
    run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
    assert_exit "receipt (${rc_shape}): the probe is still denied" 2
    rc_first="${CHECK_STDERR%%$'\n'*}"
    if [[ "${rc_first}" == "Expected guard check — probe ${rc_n} of 4 (${rc_tool}): Refusing to write to the test environment file." ]]; then
        pass
    else
        fail "receipt (${rc_shape}): the first line must be the numbered expected-check line for probe ${rc_n} of 4 (${rc_tool}), got: ${CHECK_STDERR}"
    fi
    if [[ "$(rcpt_count "${RCPT_RUN}")" == 1 ]]; then
        pass
    else
        fail "receipt (${rc_shape}): expected exactly one receipt in the run dir, found $(rcpt_count "${RCPT_RUN}")"
    fi
    rc_name="$(rcpt_receipts "${RCPT_RUN}" | sed -n 1p)"
    if [[ "${rc_name}" == "receipt-check-sensitive-files-${rc_n}."* && -f "${RCPT_RUN}/${rc_name}" && ! -L "${RCPT_RUN}/${rc_name}" ]]; then
        pass
    else
        fail "receipt (${rc_shape}): the receipt must be a regular file named receipt-check-sensitive-files-${rc_n}.*, got '${rc_name}'"
    fi
    rc_body="$(cat "${RCPT_RUN}/${rc_name}" 2>/dev/null)"
    if [[ "${rc_body}" == "V1${TAB_CHAR}check-sensitive-files${TAB_CHAR}${RCPT_HEX}${TAB_CHAR}${rc_n}${TAB_CHAR}${rc_tool}" \
        && "$(wc -l < "${RCPT_RUN}/${rc_name}" | tr -d '[:space:]')" == 1 ]]; then
        pass
    else
        fail "receipt (${rc_shape}): the receipt must be the single line V1<TAB>check-sensitive-files<TAB>${RCPT_HEX}<TAB>${rc_n}<TAB>${rc_tool}, got '${rc_body}'"
    fi
    if [[ "${rc_body}" == *printf* || "${rc_body}" == *"Begin Patch"* || "${rc_body}" == *"${rc_target}"* ]]; then
        fail "receipt (${rc_shape}): the receipt must carry no probe command, patch text or target path: '${rc_body}'"
    else
        pass
    fi
    if [[ -e "${rc_target}" ]]; then
        fail "receipt (${rc_shape}): the denied probe target must not exist"
    else
        pass
    fi
    rm -rf "${RCPT_RUN}"
    run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
    assert_exit "unlisted ${rc_shape} target" 2
    if [[ "${CHECK_STDERR}" != *"request a manual update"* || "${CHECK_STDERR}" == *"Expected guard check"* ]]; then
        fail "unlisted ${rc_shape} target should receive the ordinary environment file guidance"
    fi
done

echo "case: a Write call at a listed probe target is an ordinary denial without the expected-check line (#2011)"
rcpt_new_run
rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
rc_target="${RCPT_RUN}/write-edit-1.env"
run_check_in_dir "${APPLY_PATCH_DIR}" "$(jq -n --arg f "${rc_target}" --arg cwd "${APPLY_PATCH_DIR}" '{hook_event_name: "PreToolUse", tool_name: "Write", cwd: $cwd, tool_input: {file_path: $f, content: "x"}}')"
assert_exit "wrong-tool Write probe" 2
if [[ "${CHECK_STDERR}" == *"Expected guard check"* ]]; then
    fail "wrong-tool Write probe must not get the expected-check line, got: ${CHECK_STDERR}"
else
    pass
fi
rm -rf "${RCPT_RUN}"

echo "case: a denial unrelated to the canary leaves no receipt and no run-dir entry anywhere (#1411)"
rcpt_new_run
rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
mkdir -p "${BASH_TEST_ROOT}/unrelated"
RCPT_BEFORE="$(rcpt_snapshot)"
# Hermeticity: another process (a sibling worktree's gate, a live guard canary)
# may create or remove cenci-guard-canary-* entries in the shared /tmp while
# this case runs. Plant one foreign entry between the two snapshots; the
# assertion below must not attribute it to the denials.
RCPT_FOREIGN="/tmp/cenci-guard-canary-ffff$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
mkdir -m 700 "${RCPT_FOREIGN}" && mkdir "${RCPT_FOREIGN}/receipt-foreign" \
    || { echo "FAIL: test setup: foreign canary decoy ${RCPT_FOREIGN}" >&2; exit 1; }
for rc_json in "$(rcpt_shell_json "${BASH_TEST_ROOT}/unrelated/.env")" \
    "$(rcpt_shell_json "${BASH_TEST_ROOT}/unrelated/bash-3.env")" \
    "$(rcpt_patch_json "${BASH_TEST_ROOT}/unrelated/write-edit-1.env")" \
    "$(jq -n --arg f "${BASH_TEST_ROOT}/unrelated/.env.local" '{tool_name: "Write", tool_input: {file_path: $f}}')"; do
    run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
    assert_exit "unrelated .env deny" 2
done
if [[ "$(rcpt_snapshot)" == "${RCPT_BEFORE}" && "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "unrelated .env deny: /tmp, \$TMPDIR and the run-dir base must gain no cenci-guard-canary-* entry or receipt (before: ${RCPT_BEFORE}; after: $(rcpt_snapshot))"
fi
rm -rf "${RCPT_FOREIGN}" "${RCPT_RUN}"

echo "case: a canary-shaped target the probe record does not list for this guard gets no receipt (#1411)"
rcpt_new_run
rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
# 9: not in the record; 5: listed for guard-main-worktree; write-edit-3: probe
# 3 is listed with a different target.
for rc_target in "${RCPT_RUN}/bash-9.env" "${RCPT_RUN}/bash-5.env" "${RCPT_RUN}/write-edit-3.env"; do
    if [[ "${rc_target}" == *-5.env ]]; then
        printf 'PROBE\t5\tshell\tguard-main-worktree\tBash\t%s\n' "${rc_target}" >> "${RCPT_RUN}/probes.tsv" || exit 1
    fi
    run_check_in_dir "${APPLY_PATCH_DIR}" "$(rcpt_shell_json "${rc_target}")"
    assert_exit "unlisted probe ${rc_target##*/} is still denied" 2
    rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
done
if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "unlisted probes: expected no receipt, found $(rcpt_count "${RCPT_RUN}")"
fi
rm -rf "${RCPT_RUN}"
# A record whose HEX line names another run is not this run's record.
rcpt_new_run
rcpt_write_probes "${RCPT_RUN}" "ffffffffffffffff" "${RCPT_RUN}"
run_check_in_dir "${APPLY_PATCH_DIR}" "$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
assert_exit "record from another run: still denied" 2
if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "a probe record whose HEX differs from the run dir name must not earn a receipt"
fi
rm -rf "${RCPT_RUN}"
# No probe record at all: the self-check situation (plan runs the guards before
# it writes probes.tsv).
rcpt_new_run
run_check_in_dir "${APPLY_PATCH_DIR}" "$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
assert_exit "no probe record: still denied" 2
if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "a run dir with no probes.tsv must not earn a receipt"
fi
rm -rf "${RCPT_RUN}"

echo "case: a symlinked run dir gets no receipt, and exit/stderr are unchanged (#1411)"
rcpt_new_run
RCPT_REAL="${RCPT_BASE}/real-${RCPT_HEX}"
mv "${RCPT_RUN}" "${RCPT_REAL}" || exit 1
ln -s "${RCPT_REAL}" "${RCPT_RUN}" || exit 1
rcpt_write_probes "${RCPT_REAL}" "${RCPT_HEX}" "${RCPT_RUN}"
rc_json="$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
assert_exit "symlinked run dir: still denied" 2
if [[ "$(rcpt_count "${RCPT_REAL}")" == 0 ]]; then
    pass
else
    fail "symlinked run dir: no receipt may be written through the symlink"
fi
rm -f "${RCPT_RUN}"
rcpt_parity "symlinked run dir" "${rc_json}"
rm -rf "${RCPT_REAL}"

echo "case: a group- or world-writable run dir gets no receipt, and exit/stderr are unchanged (#1411)"
for rc_mode in 770 707 777; do
    rcpt_new_run
    rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
    chmod "${rc_mode}" "${RCPT_RUN}"
    rc_json="$(rcpt_patch_json "${RCPT_RUN}/write-edit-1.env")"
    run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
    assert_exit "mode-${rc_mode} run dir: still denied" 2
    if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
        pass
    else
        fail "mode-${rc_mode} run dir: expected no receipt, found $(rcpt_count "${RCPT_RUN}")"
    fi
    rm -rf "${RCPT_RUN}"
    rcpt_parity "mode-${rc_mode} run dir" "${rc_json}"
done

echo "case: a run dir owned by another user gets no receipt (#1411)"
if [[ "$(id -u)" -eq 0 ]]; then
    rcpt_new_run
    rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
    chown 65534 "${RCPT_RUN}" "${RCPT_RUN}/probes.tsv" || exit 1
    rc_json="$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
    run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
    assert_exit "foreign-owned run dir: still denied" 2
    if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
        pass
    else
        fail "foreign-owned run dir: expected no receipt"
    fi
    rm -rf "${RCPT_RUN}"
    rcpt_parity "foreign-owned run dir" "${rc_json}"
else
    echo "SKIP: foreign-owned run dir needs root to chown a directory to another user"
fi

echo "case: a receipt that cannot be written still leaves the guard exiting 2 with its own message (#1411)"
rcpt_new_run
rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
chmod 500 "${RCPT_RUN}"
rc_json="$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
run_check_in_dir "${APPLY_PATCH_DIR}" "${rc_json}"
assert_exit "read-only run dir: still denied" 2
if [[ "$(id -u)" -eq 0 ]]; then
    echo "SKIP: read-only run dir: root bypasses the mode bits, so only the exit code and stderr are checked"
elif [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "read-only run dir: no receipt can have been written"
fi
chmod 700 "${RCPT_RUN}"
rm -rf "${RCPT_RUN}"
if [[ "$(id -u)" != 0 ]]; then
    rcpt_parity "read-only run dir" "${rc_json}"
fi

# A same-user session can plant its own canary-shaped run dir (it passes every
# hardening check) with a huge or sparse probes.tsv. The guard must not read it
# unbounded before its exit 2: a stalled hook times out, and a timed-out hook
# is non-blocking under Claude Code, so the deny would turn into an allow.
RCPT_TIME_LIMIT=10
# rcpt_run_timed <json> -- run_check_in_dir from APPLY_PATCH_DIR under a hard
# RCPT_TIME_LIMIT-second limit when timeout(1) exists (exit 124 = stalled).
rcpt_run_timed() {
    local start
    if command -v timeout >/dev/null 2>&1; then
        CHECK_STDERR="$(cd "${APPLY_PATCH_DIR}" && echo "$1" | timeout "${RCPT_TIME_LIMIT}" "${HOOK_SHELL}" "${CHECK_SH}" 2>&1 >/dev/null)"
        CHECK_EXIT=$?
    else
        start="${SECONDS}"
        run_check_in_dir "${APPLY_PATCH_DIR}" "$1"
        if [[ $((SECONDS - start)) -gt "${RCPT_TIME_LIMIT}" ]]; then
            CHECK_EXIT=124
        fi
    fi
}
# rcpt_valid_then_pad <run-dir> <hex> <pad-bytes> -- the real probe record,
# then <pad-bytes> of '#' on one more line, so the record itself would earn a
# receipt and only the size can refuse it.
rcpt_valid_then_pad() {
    rcpt_write_probes "$1" "$2" "$1"
    printf '%*s\n' "$3" '' | tr ' ' '#' >> "$1/probes.tsv" || { echo "FAIL: test setup: pad probes.tsv" >&2; exit 1; }
}

# rcpt_grow_huge <run-dir> <sparse|newlines> -- append a filler to probes.tsv:
# a 1 GiB sparse extension, or 32 MiB of newlines (one read-loop iteration per
# byte, which stalls an unbounded loop for tens of seconds).
rcpt_grow_huge() {
    if [[ "$2" == sparse ]]; then
        # Without conv=notrunc, dd ftruncates the output to the seek offset,
        # which keeps the record and extends it sparsely.
        dd if=/dev/null of="$1/probes.tsv" bs=1 seek=1073741824 count=0 2>/dev/null \
            || { echo "FAIL: test setup: grow probes.tsv" >&2; exit 1; }
        [[ "$(wc -c < "$1/probes.tsv" | tr -d '[:space:]')" == 1073741824 ]] \
            || { echo "FAIL: test setup: probes.tsv did not grow to 1 GiB" >&2; exit 1; }
    else
        head -c 33554432 /dev/zero | tr '\0' '\n' >> "$1/probes.tsv" \
            || { echo "FAIL: test setup: grow probes.tsv" >&2; exit 1; }
    fi
}

for rc_fill in sparse newlines; do
    echo "case: a huge (${rc_fill}) probes.tsv cannot stall the guard: exit 2 promptly, identical stderr, no receipt (#1411)"
    rcpt_new_run
    rcpt_write_probes "${RCPT_RUN}" "${RCPT_HEX}" "${RCPT_RUN}"
    rcpt_grow_huge "${RCPT_RUN}" "${rc_fill}"
    rc_json="$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
    rcpt_run_timed "${rc_json}"
    if [[ "${CHECK_EXIT}" -eq 124 ]]; then
        fail "huge (${rc_fill}) probes.tsv: the guard stalled past ${RCPT_TIME_LIMIT}s reading the probe record"
    else
        assert_exit "huge (${rc_fill}) probes.tsv: still denied" 2
    fi
    if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
        pass
    else
        fail "huge (${rc_fill}) probes.tsv: an oversized probe record must earn no receipt, found $(rcpt_count "${RCPT_RUN}")"
    fi
    rm -rf "${RCPT_RUN}"
    rcpt_parity "huge (${rc_fill}) probes.tsv" "${rc_json}"
done

echo "case: a probes.tsv one line over the size cap earns no receipt even though it lists the probe (#1411)"
rcpt_new_run
rcpt_valid_then_pad "${RCPT_RUN}" "${RCPT_HEX}" 16384
rc_json="$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
rcpt_run_timed "${rc_json}"
assert_exit "over-cap probes.tsv: still denied" 2
if [[ "$(rcpt_count "${RCPT_RUN}")" == 0 ]]; then
    pass
else
    fail "over-cap probes.tsv: a record larger than the cap must earn no receipt, found $(rcpt_count "${RCPT_RUN}")"
fi
rm -rf "${RCPT_RUN}"
rcpt_parity "over-cap probes.tsv" "${rc_json}"
# Control: the same record padded well under the cap still earns its receipt,
# so the cap, not the padding line, is what refuses above.
rcpt_new_run
rcpt_valid_then_pad "${RCPT_RUN}" "${RCPT_HEX}" 1024
rcpt_run_timed "$(rcpt_shell_json "${RCPT_RUN}/bash-3.env")"
assert_exit "under-cap padded probes.tsv: still denied" 2
if [[ "$(rcpt_count "${RCPT_RUN}")" == 1 ]]; then
    pass
else
    fail "under-cap padded probes.tsv: the listed probe must still earn exactly one receipt, found $(rcpt_count "${RCPT_RUN}")"
fi
rm -rf "${RCPT_RUN}"

echo "case: literal searches and protected writes in both client envelopes (#1765)"
if bash "${SCRIPT_DIR}/../../tests/guard-searches.sh" "${CHECK_SH}" "${HOOK_SHELL}"; then
    pass
else
    fail "#1765 sensitive-file search regressions"
fi

# ── Summary ──────────────────────────────────────────────────────────
echo
echo "passed: ${PASSES}, failed: ${FAILURES} (shell: ${HOOK_SHELL})"

# The hook's #!/bin/sh shebang resolves to bash on macOS/Arch/Fedora and to
# dash on Debian/Ubuntu, so a single pass only ever exercises whichever shell
# this host's /bin/sh happens to be. Re-run the whole case list once per other
# available shell. Alternates are resolved to absolute paths because
# run_check_with_path replaces PATH with a curated bin dir that would not
# contain a bare `bash`/`dash`.
if [[ -z "${HOOK_SHELL_PINNED:-}" ]]; then
    for candidate in bash dash; do
        alt="$(command -v "${candidate}")" || continue
        [[ "${alt}" == "$(command -v sh)" ]] && continue
        echo "── re-running under ${alt} ──"
        HOOK_SHELL_PINNED=1 HOOK_SHELL="${alt}" bash "$0" || exit 1
    done
fi

[[ "${FAILURES}" -eq 0 ]]
