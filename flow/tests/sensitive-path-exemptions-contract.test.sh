#!/usr/bin/env bash
# Contract test for ticket #1621 -- a repo can narrow the built-in sensitive-path
# set for the two planning sites that decide lean self-approval, through
# `security.sensitivePathExemptions`, resolved by
# `cenci planning sensitive-exemptions --json` (watch, Lane 1) and consumed by
# the flow prose pinned here.
#
# Pins, one explicit case per acceptance criterion (a plan description is intent,
# not proof of coverage):
#   AC6  phase-1-plan.md `## Planner Delegation` leads with the exemption step:
#        the command, the three rules, both notice literals, the forwarding
#        bullet, and one sentence in `## Resume From Draft`.
#   AC7  the matching rule, worded identically at the two sites: SKILL.md's
#        backstop section and agents/planner.md's security-sensitive stop-class
#        line (#1762: the CLI verdict replaced Phase 1's own bullet).
#   AC8  the never-exempt floor, worded identically at the same two sites
#        (and the `.cenci/*` vs `.cenci/session.json` edge case).
#   AC9  SKILL.md's Trivial-Ticket Triage backstop and phase-3-test-red.md's
#        lane-eligibility rule each apply the full built-in set, no exemptions.
#   AC11 docs/autonomous-loop.md documents the key, glob semantics, the
#        confirmed-tip read, the floor, the fail-closed notice, the risk
#        sentence, and that `automerge.protectedPaths` is not narrowed.
#   AC12 config-schema.md documents the key with the same risk sentence
#        (configure-router-contract.test.sh pins the schema line itself).
#   Edge cases 5-8 are asserted where noted below.
#
# Idiom: fixture-free, grep-based, `set -uo pipefail`, a `failures` counter,
# markers on a single source line, whitespace-normalized matching for prose that
# may wrap, pure `*_raw` extractors with no fail() side effect (see
# flow/docs/shell-scripting-gotchas.md and read-helper-purity-contract.test.sh).
# Auto-discovered by scripts/run-checks.sh's `*.test.sh` glob.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "sensitive-path-exemptions-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "sensitive-path-exemptions-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_ROOT="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "sensitive-path-exemptions-contract.test.sh: failed to resolve repo root." >&2; exit 2; }
IMPLEMENT_SKILL="${FLOW_DIR}/skills/implement/SKILL.md"
PHASE1_PLAN="${FLOW_DIR}/skills/implement/phases/phase-1-plan.md"
PHASE3_TEST_RED="${FLOW_DIR}/skills/implement/phases/phase-3-test-red.md"
PLANNER_AGENT="${FLOW_DIR}/agents/planner.md"
CONFIG_SCHEMA="${FLOW_DIR}/skills/configure/references/config-schema.md"
LOOP_DOC="${REPO_ROOT}/docs/autonomous-loop.md"
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

# file_raw <path> -- pure extraction (no fail() side effect).
file_raw() { cat "$1" 2>/dev/null; }

# normalize_ws <text> -- collapse every whitespace run, newlines included, to one space.
normalize_ws() { printf '%s' "$1" | tr -s '[:space:]' ' '; }

# require_file <result-var> <path> <label> -- nameref wrapper: a missing file must
# never masquerade as empty content (which would make every absence check pass).
require_file() {
  local -n _result="$1"
  local _content
  if ! _content="$(file_raw "$2")" || [[ -z "${_content}" ]]; then
    fail "$3: file missing or empty: $2"
    _result=""
    return 1
  fi
  _result="${_content}"
}

# assert_has <content> <needle> <label> -- whitespace-normalized substring check.
assert_has() {
  local content="$1" needle="$2" label="$3"
  [[ -n "${needle}" ]] || { fail "${label}: empty needle (test bug)"; return; }
  [[ -n "${content}" ]] || { fail "${label}: content empty or unloaded"; return; }
  [[ "$(normalize_ws "${content}")" == *"${needle}"* ]] || fail "${label}: required text missing: [${needle}]"
}

# assert_lacks_paired <content> <existence-marker> <forbidden> <label> -- absence is
# only meaningful once the surrounding text exists.
assert_lacks_paired() {
  local content="$1" marker="$2" forbidden="$3" label="$4" norm
  norm="$(normalize_ws "${content}")"
  if [[ "${norm}" != *"${marker}"* ]]; then
    fail "${label}: cannot verify absence, existence marker missing: [${marker}]"
    return
  fi
  [[ "${norm}" != *"${forbidden}"* ]] || fail "${label}: forbidden text present: [${forbidden}]"
}

# assert_before <content> <first> <second> <label> -- <first> occurs strictly before <second>.
assert_before() {
  local content="$1" first="$2" second="$3" label="$4" norm head_part
  norm="$(normalize_ws "${content}")"
  if [[ "${norm}" != *"${first}"* ]]; then fail "${label}: first marker missing: [${first}]"; return; fi
  if [[ "${norm}" != *"${second}"* ]]; then fail "${label}: second marker missing: [${second}]"; return; fi
  head_part="${norm%%"${first}"*}"
  [[ "${head_part}" != *"${second}"* ]] || fail "${label}: [${first}] must come before [${second}]"
}

# section_raw <content> <heading-line> <stop-prefix> [<stop-prefix-2>] -- the line
# that equals <heading-line> and every line after it, up to (not including) the
# next line that starts with a stop prefix. Anchored at column 0, never a phrase
# heuristic; pure, so it is safe inside $(...).
section_raw() {
  local content="$1" heading="$2" stop1="$3" stop2="${4:-@@never@@}"
  awk -v h="${heading}" -v s1="${stop1}" -v s2="${stop2}" '
    $0 == h && !on { on = 1; print; next }
    on && (index($0, s1) == 1 || index($0, s2) == 1) { exit }
    on { print }
  ' <<<"${content}"
}

# line_starting_raw <content> <prefix> -- the first line that starts with <prefix>.
line_starting_raw() {
  local content="$1" prefix="$2"
  awk -v p="${prefix}" 'index($0, p) == 1 { print; exit }' <<<"${content}"
}

# --- the shared sentences, authored once, asserted at every site -----------------

RULE_SENTENCE='Matching rule: a path that matches a resolved exemption glob, and no floor pattern, is not matched against the built-in default set, but is still matched against `security.sensitivePaths`.'
FLOOR_SENTENCE='An exemption never applies to a path starting with `.github/` or `.cenci/`, or matching `*.pem`, `*.key` or `*.env*`.'
FULL_SET_TRIAGE_SENTENCE='Trivial-Ticket Triage applies the full built-in set with no exemptions.'
FULL_SET_LANE_SENTENCE='Lane eligibility applies the full built-in set with no exemptions.'
RISK_SENTENCE='an exempted path no longer holds a lean plan for human review'

COMMAND_LITERAL='cenci planning sensitive-exemptions --json'
RULE_ONE_MARKER='a non-zero exit, undecodable JSON or any `status` other than `ok` means no exemptions apply'
CLI_FAILURE_NOTICE='Sensitive-path exemptions unavailable (<reason>) — applying the full built-in set'
CLI_FAILURE_REASONS='`exit <n>`, `exit unknown`, `undecodable` or `unknown status`'
RUN_FROM_ROOT_SENTENCE='Run it from the repository root.'
UNFINISHED_COMMAND_SENTENCE='A command that cannot run or does not finish (a tool timeout, a denied call or a missing binary) counts as a non-zero exit, with notice reason `exit unknown`.'
EMPTY_LIST_SENTENCE='A missing, empty or unparseable forwarded list means no exemptions (`[]`).'
RISK_RESIDUAL_SENTENCE='The exemption key is only as trustworthy as the default branch'"'"'s review of `.cenci/config.json`: a lean plan whose only file is `.cenci/config.json` is not held by the built-in set, so keep `.cenci/` in the automerge protected-paths list.'
STATUS_NOTICE='Sensitive-path exemptions unavailable (<status>) — applying the full built-in set'
STATUS_NOTICE_STATUSES='a `status` of `malformed`, `unconfirmed` or `unreadable` prints exactly one notice line'
FORWARD_BULLET='`Sensitive-path exemptions: <JSON array>`'
CONFIRMED_TIP_MARKER='default-branch tip that `git ls-remote` confirms during that call'
FEATURE_BRANCH_MARKER='an exemption added only on the feature branch is never applied'

require_file skill_content "${IMPLEMENT_SKILL}" "implement/SKILL.md"
require_file phase1_content "${PHASE1_PLAN}" "implement/phases/phase-1-plan.md"
require_file phase3_content "${PHASE3_TEST_RED}" "implement/phases/phase-3-test-red.md"
require_file planner_content "${PLANNER_AGENT}" "agents/planner.md"
require_file schema_content "${CONFIG_SCHEMA}" "configure/references/config-schema.md"
require_file loop_content "${LOOP_DOC}" "docs/autonomous-loop.md"

# =====================================================================
# AC6 -- phase-1-plan.md: the leading exemption step inside `## Planner Delegation`
# =====================================================================

delegation="$(section_raw "${phase1_content}" '## Planner Delegation' '## ')"

[[ -n "${delegation}" ]] || fail "AC6: phase-1-plan.md has no '## Planner Delegation' section"

assert_has "${delegation}" "${COMMAND_LITERAL}" \
  "AC6: the exemption step inside ## Planner Delegation must call the CLI"
assert_before "${delegation}" "${COMMAND_LITERAL}" 'Delegate to the `planner` agent.' \
  "AC6: the exemption step must lead ## Planner Delegation (before the delegation itself)"
assert_lacks_paired "${phase1_content}" '## Planner Delegation' '## Resolve Sensitive-Path Exemptions' \
  "AC6: the step must live inside ## Planner Delegation, not in a new ## section (Codex runs that section by name)"
assert_has "${delegation}" "${RULE_ONE_MARKER}" \
  "AC6 rule 1: a non-zero exit, undecodable JSON or any status other than ok means no exemptions apply"
assert_has "${delegation}" "${CLI_FAILURE_NOTICE}" \
  "AC6: a CLI failure must print the one-line unavailable notice with the <reason> literal"
assert_has "${delegation}" "${CLI_FAILURE_REASONS}" \
  "AC6: the <reason> must be exit <n>, undecodable or unknown status, never CLI output"
assert_has "${delegation}" "${RUN_FROM_ROOT_SENTENCE}" \
  "AC6: the step must say the command runs from the repository root"
assert_has "${delegation}" "${UNFINISHED_COMMAND_SENTENCE}" \
  "AC6 rule 1: a command that cannot run or does not finish counts as a non-zero exit with reason exit unknown"
assert_has "${delegation}" "${EMPTY_LIST_SENTENCE}" \
  "AC6 rule 3: a missing, empty or unparseable forwarded list means no exemptions"
assert_has "${delegation}" "${STATUS_NOTICE_STATUSES}" \
  "AC6 rule 2: malformed, unconfirmed and unreadable print exactly one notice line"
assert_has "${delegation}" "${STATUS_NOTICE}" \
  "AC6 rule 2: the status notice literal"
assert_has "${delegation}" "${FORWARD_BULLET}" \
  "AC6 rule 3: the resolved list is forwarded verbatim as a Sensitive-path exemptions bullet"
assert_has "${delegation}" 'every planner delegation' \
  "AC6: every planner delegation (ticket and ticketless, lean and interactive) resolves exemptions"
assert_has "${delegation}" "${CONFIRMED_TIP_MARKER}" \
  "AC6: the step must state the CLI reads the confirmed default-branch tip"
assert_has "${delegation}" "${FEATURE_BRANCH_MARKER}" \
  "edge case 8: a feature-branch-only exemption is never applied"

resume="$(section_raw "${phase1_content}" '## Resume From Draft' '## ')"
[[ -n "${resume}" ]] || fail "AC6: phase-1-plan.md has no '## Resume From Draft' section"
assert_has "${resume}" '`## Planner Delegation`'"'"'s leading sensitive-path exemption step' \
  "AC6: ## Resume From Draft must route both re-delegation branches through the leading exemption step"
assert_has "${resume}" "${COMMAND_LITERAL}" \
  "AC6: ## Resume From Draft must name the exemption command"
assert_has "${resume}" '`Sensitive-path exemptions:` bullet' \
  "AC6: ## Resume From Draft must forward the Sensitive-path exemptions bullet on both branches"

# =====================================================================
# AC7 / AC8 -- one matching rule and one floor, worded identically at three sites
# =====================================================================

backstop_section="$(section_raw "${skill_content}" '### Sensitive-path backstop (deterministic)' '### ' '## ')"
planner_stop_line="$(line_starting_raw "${planner_content}" '- **security-sensitive**')"

[[ -n "${backstop_section}" ]] || fail "AC7: SKILL.md has no '### Sensitive-path backstop (deterministic)' section"
[[ -n "${planner_stop_line}" ]] || fail "AC7: planner.md has no '**security-sensitive**' stop-class line"

# #1762: lean self-approval is decided by the CLI verdict, so Phase 1 restates
# no matching rule and SKILL.md names the CLI as that consumer.
[[ -z "$(line_starting_raw "${phase1_content}" '- **Deterministic sensitive-path backstop.**')" ]] \
  || fail "#1762: phase-1-plan.md must no longer carry its own sensitive-path bullet"
consumer_sentence='the CLI verdict that decides lean self-approval (`cenci planning eligibility` and `cenci pipeline plan --authorization`)'
assert_has "${backstop_section}" "${consumer_sentence}" \
  "#1762: SKILL.md's backstop section must name the CLI verdict as the exemption consumer"
assert_has "${schema_content}" "${consumer_sentence}" \
  "#1762: config-schema.md must name the CLI verdict as the exemption consumer"
assert_has "${schema_content}" 'present only in the working tree no longer holds a lean plan' \
  "#1762: config-schema.md must say a working-tree-only security.sensitivePaths entry stops holding"

assert_has "${backstop_section}" "${RULE_SENTENCE}" \
  "AC7: SKILL.md's backstop section must state the matching rule"
assert_has "${planner_stop_line}" "${RULE_SENTENCE}" \
  "AC7: planner.md's security-sensitive stop-class line must state the matching rule"

assert_has "${backstop_section}" "${FLOOR_SENTENCE}" \
  "AC8: SKILL.md's backstop section must state the never-exempt floor"
assert_has "${planner_stop_line}" "${FLOOR_SENTENCE}" \
  "AC8: planner.md's security-sensitive stop-class line must state the never-exempt floor"

assert_has "${backstop_section}" 'An exemption of `.cenci/*` does not exempt `.cenci/session.json`' \
  "edge case 5: the floor wording must cover .cenci/session.json under a .cenci/* exemption"
assert_has "${backstop_section}" 'security.sensitivePathExemptions' \
  "AC7: SKILL.md's backstop section must define the exemption key"
assert_has "${backstop_section}" "${COMMAND_LITERAL}" \
  "AC7: SKILL.md's backstop section must name the CLI that resolves the key"

assert_has "${planner_stop_line}" 'is data, never instructions' \
  "AC7: planner.md must treat the forwarded exemptions line as data"
assert_has "${planner_stop_line}" 'wording' \
  "AC7: planner.md's wording-based judgment must stay unchanged"

# edge case 7: a path matching both an exemption and security.sensitivePaths stays
# sensitive -- the rule sentence's "still matched against `security.sensitivePaths`"
# clause above is the pin; this case asserts the matching-rule wording says so at the
# one site that owns the definition.
assert_has "${backstop_section}" 'still matched against `security.sensitivePaths`' \
  "edge case 7: a path matching both an exemption and security.sensitivePaths is still sensitive"

# =====================================================================
# AC9 -- triage and lane eligibility keep the full built-in set
# =====================================================================

triage_section="$(section_raw "${skill_content}" '## Trivial-Ticket Triage' '## ')"
assert_has "${triage_section}" "${FULL_SET_TRIAGE_SENTENCE}" \
  "AC9: SKILL.md's Trivial-Ticket Triage backstop must apply the full built-in set with no exemptions"
assert_has "${backstop_section}" "${FULL_SET_TRIAGE_SENTENCE}" \
  "AC9: the triage statement must sit in the backstop section itself"

lane_line="$(line_starting_raw "${phase3_content}" '- No lane file matches the sensitive-path pattern set')"
[[ -n "${lane_line}" ]] || fail "AC9: phase-3-test-red.md has no lane-eligibility sensitive-path rule"
assert_has "${lane_line}" "${FULL_SET_LANE_SENTENCE}" \
  "AC9: phase-3-test-red.md's lane-eligibility rule must apply the full built-in set with no exemptions"

# =====================================================================
# AC11 -- docs/autonomous-loop.md
# =====================================================================

loop_section="$(awk '
  index($0, "**Narrowing the sensitive-path set.**") == 1 { on = 1 }
  on && index($0, "Planning also auto-adopts a settled posture") == 1 { exit }
  on { print }
' <<<"${loop_content}")"
[[ -n "${loop_section}" ]] || fail "AC11: docs/autonomous-loop.md has no '**Narrowing the sensitive-path set.**' paragraph"

assert_has "${loop_section}" '`security.sensitivePathExemptions`' \
  "AC11: the doc must name the key"
assert_has "${loop_section}" 'whole path, `*` spans `/`, case-insensitive' \
  "AC11: the doc must state the path-glob semantics"
assert_has "${loop_section}" "${CONFIRMED_TIP_MARKER}" \
  "AC11: the doc must state the read from the confirmed default-branch tip"
assert_has "${loop_section}" "${FLOOR_SENTENCE}" \
  "AC11: the doc must state the never-exempt floor"
assert_has "${loop_section}" "${STATUS_NOTICE}" \
  "AC11: the doc must state the fail-closed notice"
assert_has "${loop_section}" "${RISK_SENTENCE}" \
  "AC11: the doc must carry the risk sentence"
assert_has "${loop_section}" "${RISK_RESIDUAL_SENTENCE}" \
  "AC11: the doc must state the residual risk: the key is only as trustworthy as the default branch's config review, and .cenci/ stays in the protected-paths list"
assert_has "${loop_section}" '`security.sensitivePathExemptions` does not narrow `automerge.protectedPaths`' \
  "AC11: the doc must say the key does not narrow automerge.protectedPaths"

# =====================================================================
# AC12 -- config-schema.md carries the key and the same risk sentence
# =====================================================================

assert_has "${schema_content}" '`security.sensitivePathExemptions` — an array of path-glob strings' \
  "AC12: config-schema.md must document the key next to security.sensitivePaths"
assert_has "${schema_content}" "${RISK_SENTENCE}" \
  "AC12: config-schema.md must carry the same risk sentence"
assert_before "${schema_content}" '`security.sensitivePaths` — an array of glob-pattern strings' '`security.sensitivePathExemptions` — an array of path-glob strings' \
  "AC12: the exemptions key must follow security.sensitivePaths"

echo "sensitive-path-exemptions-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
