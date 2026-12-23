#!/usr/bin/env bash
# Tests for check-pr-concurrency.sh. Follows the precedent of
# check-version-bump-concurrency.test.sh: plain bash, no framework, PASS/FAIL
# counters, non-zero exit on any failure. Each case builds a fresh throwaway
# .github/workflows/ fixture tree under one mktemp root and runs the script
# with cwd set to that tree (the script reads the relative `.github/workflows`
# path, so no script interface change is needed to test it from a fixture).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK_SH="${SCRIPT_DIR}/check-pr-concurrency.sh"

FAILURES=0
PASSES=0

fail() {
    echo "  FAIL: $1" >&2
    FAILURES=$((FAILURES + 1))
}

pass() {
    PASSES=$((PASSES + 1))
}

TEST_ROOT="$(mktemp -d /var/tmp/check-pr-concurrency-test.XXXXXX)" || {
    echo "FAIL: could not create the test fixture root" >&2
    exit 1
}
trap 'rm -rf "${TEST_ROOT}"' EXIT

# The shape every rule accepts: one group per workflow per PR, a unique group
# per push, and cancellation only for pull_request events.
GOOD_CONCURRENCY='concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}
  cancel-in-progress: ${{ github.event_name == '"'"'pull_request'"'"' }}'

PUSH_AND_PR_ON='on:
  push:
    branches: [main]
  pull_request:
    branches: [main]'

# new_case <name> — creates a fixture tree and prints its root.
new_case() {
    local root="${TEST_ROOT}/$1"
    mkdir -p "${root}/.github/workflows"
    printf '%s' "${root}"
}

# write_workflow <case_root> <filename> <on_block> <concurrency_block> —
# writes a minimal workflow whose top-level keys mirror the real CI workflows.
# Either block may be "" to omit it entirely.
write_workflow() {
    local root="$1" filename="$2" on_block="$3" concurrency_block="$4"
    {
        echo "name: fixture ${filename}"
        echo
        [ -n "${on_block}" ] && printf '%s\n\n' "${on_block}"
        printf 'permissions:\n  contents: read\n\n'
        [ -n "${concurrency_block}" ] && printf '%s\n\n' "${concurrency_block}"
        printf 'jobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo noop\n'
    } > "${root}/.github/workflows/${filename}"
}

# run_check <dir> — runs check-pr-concurrency.sh with cwd set to <dir>. Sets
# CHECK_EXIT and CHECK_STDERR (stdout is discarded).
run_check() {
    local dir="$1"
    CHECK_STDERR="$(cd "${dir}" && bash "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

# run_check_with_path <dir> <extra_path_dir> — like run_check, but prepends
# <extra_path_dir> to PATH for this single invocation only. The assignment
# lives inside the `$(...)` subshell, so it never leaks into later cases.
run_check_with_path() {
    local dir="$1" extra_path_dir="$2"
    CHECK_STDERR="$(cd "${dir}" && PATH="${extra_path_dir}:${PATH}" bash "${CHECK_SH}" 2>&1 >/dev/null)"
    CHECK_EXIT=$?
}

assert_exit() {
    local label="$1" expected="$2"
    if [[ "${CHECK_EXIT}" -eq "${expected}" ]]; then
        pass
    else
        fail "${label}: exit ${CHECK_EXIT}, expected ${expected} (stderr: ${CHECK_STDERR})"
    fi
}

assert_stderr_contains() {
    local label="$1" needle="$2"
    if [[ "${CHECK_STDERR}" == *"${needle}"* ]]; then
        pass
    else
        fail "${label}: stderr did not contain '${needle}' (got: ${CHECK_STDERR})"
    fi
}

echo "check-pr-concurrency.test.sh"

# ── Case 1: happy path ────────────────────────────────────────────────
echo "case: push+pull_request workflow with the conditional-cancel block passes"
CASE="$(new_case case1-happy-path)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" "${GOOD_CONCURRENCY}"
run_check "${CASE}"
assert_exit "case1 happy path" 0

# ── Case 2: missing concurrency block ─────────────────────────────────
echo "case: pull_request workflow without a concurrency block must fail"
CASE="$(new_case case2-missing-concurrency)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" ""
run_check "${CASE}"
assert_exit "case2 missing concurrency" 1
assert_stderr_contains "case2 names the workflow" "ci.yml"
assert_stderr_contains "case2 identifies rule 2" "rule 2"

# ── Case 3: unconditional cancel-in-progress: true on a push workflow ──
# The dangerous regression: every main commit would cancel the previous
# main run, so a release or post-merge signal never completes.
echo "case: unconditional cancel-in-progress true on a push+pull_request workflow must fail"
CASE="$(new_case case3-unconditional-cancel)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}
  cancel-in-progress: true'
run_check "${CASE}"
assert_exit "case3 unconditional cancel" 1
assert_stderr_contains "case3 names the workflow" "ci.yml"
assert_stderr_contains "case3 identifies rule 6" "rule 6"
assert_stderr_contains "case3 names cancel-in-progress" "cancel-in-progress"

# ── Case 4: cancel-in-progress: false never cancels a superseded PR run ─
echo "case: cancel-in-progress false must fail"
CASE="$(new_case case4-cancel-false)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}
  cancel-in-progress: false'
run_check "${CASE}"
assert_exit "case4 cancel false" 1
assert_stderr_contains "case4 identifies rule 6" "rule 6"

# ── Case 5: cancel-in-progress absent defaults to false ───────────────
echo "case: absent cancel-in-progress must fail"
CASE="$(new_case case5-cancel-absent)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}'
run_check "${CASE}"
assert_exit "case5 cancel absent" 1
assert_stderr_contains "case5 identifies rule 6" "rule 6"

# ── Case 6: inverted event condition would cancel main, keep PRs ──────
echo "case: cancel-in-progress conditioned on != pull_request must fail"
CASE="$(new_case case6-inverted-condition)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}
  cancel-in-progress: ${{ github.event_name != '"'"'pull_request'"'"' }}'
run_check "${CASE}"
assert_exit "case6 inverted condition" 1
assert_stderr_contains "case6 identifies rule 6" "rule 6"

# ── Case 7: group without github.workflow collides across workflows ───
echo "case: group lacking github.workflow must fail"
CASE="$(new_case case7-group-no-workflow)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.event.pull_request.number || github.sha }}
  cancel-in-progress: ${{ github.event_name == '"'"'pull_request'"'"' }}'
run_check "${CASE}"
assert_exit "case7 group without workflow" 1
assert_stderr_contains "case7 identifies rule 3" "rule 3"

# ── Case 8: group not keyed by the pull request ───────────────────────
echo "case: group not keyed per pull request must fail"
CASE="$(new_case case8-group-not-pr-keyed)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.sha }}
  cancel-in-progress: ${{ github.event_name == '"'"'pull_request'"'"' }}'
run_check "${CASE}"
assert_exit "case8 group not PR keyed" 1
assert_stderr_contains "case8 identifies rule 4" "rule 4"

# ── Case 9: constant group on a push workflow queues/drops main runs ──
echo "case: group without a per-run fallback on a push workflow must fail"
CASE="$(new_case case9-group-no-run-fallback)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number }}
  cancel-in-progress: ${{ github.event_name == '"'"'pull_request'"'"' }}'
run_check "${CASE}"
assert_exit "case9 group without fallback" 1
assert_stderr_contains "case9 identifies rule 5" "rule 5"

# ── Case 10: a pull_request-only workflow may cancel unconditionally ──
echo "case: pull_request-only workflow with cancel-in-progress true passes"
CASE="$(new_case case10-pr-only-unconditional)"
write_workflow "${CASE}" "ci.yml" 'on:
  pull_request:
    branches: [main]' 'concurrency:
  group: ${{ github.workflow }}-${{ github.event.pull_request.number }}
  cancel-in-progress: true'
run_check "${CASE}"
assert_exit "case10 pr-only unconditional cancel" 0

# ── Case 11: workflows without a pull_request trigger are ignored ─────
echo "case: a push-only workflow without concurrency is ignored"
CASE="$(new_case case11-push-only-ignored)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" "${GOOD_CONCURRENCY}"
write_workflow "${CASE}" "release.yml" 'on:
  push:
    branches: [main]' ""
run_check "${CASE}"
assert_exit "case11 push-only workflow ignored" 0

# ── Case 12: sequence-form `on:` is still detected as pull_request ────
echo "case: on: [push, pull_request] without concurrency must fail"
CASE="$(new_case case12-on-sequence)"
write_workflow "${CASE}" "ci.yml" 'on: [push, pull_request]' ""
run_check "${CASE}"
assert_exit "case12 sequence-form on" 1
assert_stderr_contains "case12 identifies rule 2" "rule 2"

# ── Case 13: scalar-form `on:` is still detected as pull_request ──────
echo "case: on: pull_request without concurrency must fail"
CASE="$(new_case case13-on-scalar)"
write_workflow "${CASE}" "ci.yml" 'on: pull_request' ""
run_check "${CASE}"
assert_exit "case13 scalar-form on" 1
assert_stderr_contains "case13 identifies rule 2" "rule 2"

# ── Case 14: expression whitespace does not matter ────────────────────
echo "case: an equivalent expression written without spaces passes"
CASE="$(new_case case14-expression-spacing)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{github.workflow}}-${{github.event.pull_request.number||github.sha}}
  cancel-in-progress: ${{github.event_name=='"'"'pull_request'"'"'}}'
run_check "${CASE}"
assert_exit "case14 expression spacing" 0

# ── Case 15: head_ref + run_id is an accepted equivalent group ────────
echo "case: group keyed by head_ref with a run_id fallback passes"
CASE="$(new_case case15-head-ref-run-id)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency:
  group: ${{ github.workflow }}-${{ github.head_ref || github.run_id }}
  cancel-in-progress: ${{ github.event_name == '"'"'pull_request'"'"' }}'
run_check "${CASE}"
assert_exit "case15 head_ref and run_id" 0

# ── Case 16: string-shorthand concurrency is not the required mapping ─
echo "case: scalar concurrency shorthand must fail"
CASE="$(new_case case16-concurrency-scalar)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" 'concurrency: ci-group'
run_check "${CASE}"
assert_exit "case16 scalar concurrency" 1
assert_stderr_contains "case16 identifies rule 2" "rule 2"

# ── Case 17: every offender is reported, not just the first ───────────
echo "case: two offending workflows are both named in one run"
CASE="$(new_case case17-accumulates)"
write_workflow "${CASE}" "a-ci.yml" "${PUSH_AND_PR_ON}" ""
write_workflow "${CASE}" "b-ci.yml" "${PUSH_AND_PR_ON}" ""
run_check "${CASE}"
assert_exit "case17 accumulated failures" 1
assert_stderr_contains "case17 names the first offender" "a-ci.yml"
assert_stderr_contains "case17 names the second offender" "b-ci.yml"

# ── Case 18: no pull_request workflows discovered ─────────────────────
echo "case: zero pull_request workflows discovered must fail"
CASE="$(new_case case18-none-discovered)"
write_workflow "${CASE}" "release.yml" 'on:
  push:
    branches: [main]' ""
run_check "${CASE}"
assert_exit "case18 nothing discovered" 1
assert_stderr_contains "case18 identifies rule 1" "rule 1"

# ── Case 19: .yaml extension is scanned too ───────────────────────────
echo "case: a .yaml workflow without concurrency must fail"
CASE="$(new_case case19-yaml-extension)"
write_workflow "${CASE}" "ci.yaml" "${PUSH_AND_PR_ON}" ""
run_check "${CASE}"
assert_exit "case19 yaml extension" 1
assert_stderr_contains "case19 names the workflow" "ci.yaml"

# ── Case 20: non-mikefarah yq on PATH fails the flavor guard ──────────
echo "case: non-mikefarah yq on PATH must fail the flavor guard"
CASE="$(new_case case20-yq-flavor)"
write_workflow "${CASE}" "ci.yml" "${PUSH_AND_PR_ON}" "${GOOD_CONCURRENCY}"
SHIM_DIR="${TEST_ROOT}/case20-fake-yq-bin"
mkdir -p "${SHIM_DIR}"
cat > "${SHIM_DIR}/yq" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == "--version" ]]; then
    echo "yq version 3.4.1 (https://pypi.org/project/yq/)"
    exit 0
fi
echo "fake yq: unsupported invocation in test shim" >&2
exit 1
EOF
chmod +x "${SHIM_DIR}/yq"
run_check_with_path "${CASE}" "${SHIM_DIR}"
assert_exit "case20 non-mikefarah yq" 1
assert_stderr_contains "case20 names expected flavor" "mikefarah"
assert_stderr_contains "case20 names detected version" "3.4.1"

# ── Summary ──────────────────────────────────────────────────────────
echo
echo "passed: ${PASSES}, failed: ${FAILURES}"
[[ "${FAILURES}" -eq 0 ]]
