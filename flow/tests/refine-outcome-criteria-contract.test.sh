#!/usr/bin/env bash
# Contract test for ticket #1699 Part 1: refine writes outcome criteria whose
# named evidence it has confirmed, keeps PR-time proof out of acceptance
# criteria, and backstops both with the skill's Acceptance-criteria evidence
# check.
#
# Follows the fixture-free, grep-based idiom of
# flow/tests/ticket-size-contract.test.sh: `set -uo pipefail`, a `failures`
# counter, `grep -qF` helpers, markers kept on a single source line
# (docs/shell-scripting-gotchas.md). Section extraction anchors on the exact
# heading line and the exact next-paragraph prefix, never a phrase heuristic,
# and is proven non-vacuous by the self-test at the end (the extractor must
# return nothing when its end anchor is missing, and a needle must fail
# against a section that lacks it).
#
# Coverage (the ticket's Acceptance Criteria and Edge Cases):
#   AC31, AC34  refiner: outcome-plus-evidence rule, rewritten examples
#   AC32        refiner: ### PR Checks definition
#   AC33        refiner: pending-pr and its four proof sources
#   AC35        refine SKILL.md: evidence check, four shapes, placement
#   AC36        refine SKILL.md: one correction pass, then a zero-write stop
#   AC37        refine SKILL.md: step 9 list and body order carry ### PR Checks
#   AC38        refine codex.md: parity in the Concrete criteria paragraph
#   AC41        docs/autonomous-loop.md: pointer sentence
#   edges 53-59 not-flagged statements, optional section, split guidance
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "refine-outcome-criteria-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "refine-outcome-criteria-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "refine-outcome-criteria-contract.test.sh: failed to resolve repo directory." >&2; exit 2; }

REFINER="${FLOW_DIR}/agents/refiner.md"
REFINE="${FLOW_DIR}/skills/refine/SKILL.md"
REFINE_CODEX="${FLOW_DIR}/skills/refine/codex.md"
LOOP_DOC="${REPO_DIR}/docs/autonomous-loop.md"
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

# has_text TEXT NEEDLE — status only, no side effects. An empty needle never matches.
has_text() {
  [[ -n "$2" ]] || return 1
  grep -qF -- "$2" <<<"$1"
}
# assert_has TEXT NEEDLE DESCRIPTION / assert_lacks TEXT NEEDLE DESCRIPTION
assert_has() {
  [[ -n "$1" ]] || { fail "$3: scanned text is empty"; return; }
  has_text "$1" "$2" || fail "$3 (expected to contain: $2)"
}
assert_lacks() {
  [[ -n "$1" ]] || { fail "$3: scanned text is empty"; return; }
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  if has_text "$1" "$2"; then fail "$3 (expected to NOT contain: $2)"; fi
  return 0
}
# file_text FILE — whole file, or empty when unreadable (callers assert non-empty).
file_text() {
  [[ -f "$1" ]] || return 0
  cat -- "$1"
}
# line_starting FILE PREFIX — the first line beginning with PREFIX, or empty.
line_starting() {
  [[ -f "$1" ]] || return 0
  awk -v p="$2" 'index($0, p) == 1 { print; exit }' "$1"
}
# line_no FILE PREFIX — 1-based number of the first line beginning with PREFIX, or empty.
line_no() {
  [[ -f "$1" ]] || return 0
  awk -v p="$2" 'index($0, p) == 1 { print NR; exit }' "$1"
}
# section_between FILE START_PREFIX END_PREFIX — lines from the first START line up to
# (not including) the next END line. Prints nothing when either anchor is missing.
section_between() {
  [[ -f "$1" ]] || return 0
  awk -v s="$2" -v e="$3" '
    on == 0 && index($0, s) == 1 { on = 1 }
    on == 1 && started == 1 && index($0, e) == 1 { closed = 1; exit }
    on == 1 { buf = buf $0 "\n"; started = 1 }
    END { if (closed == 1) printf "%s", buf }
  ' "$1"
}

EVIDENCE_HEADING='#### Acceptance-criteria evidence check (every proposal)'
CONCRETENESS_HEADING='#### Acceptance-criteria concreteness check (every proposal)'
OVER_L_PREFIX='**Over-L child recovery (before Size Estimate format checks).**'
SIZE_CHECK_HEADING='#### Size Estimate check (every proposal)'
CODEX_CONCRETE_PREFIX='**Concrete criteria, sized ticket.**'
LOOP_GATE_PREFIX='**A review-stage gate stops the run on the ticket.**'

REFINER_TEXT="$(file_text "${REFINER}")"
EVIDENCE_SECTION="$(section_between "${REFINE}" "${EVIDENCE_HEADING}" "${OVER_L_PREFIX}")"
CODEX_CONCRETE="$(line_starting "${REFINE_CODEX}" "${CODEX_CONCRETE_PREFIX}")"
LOOP_GATE="$(line_starting "${LOOP_DOC}" "${LOOP_GATE_PREFIX}")"

# --- AC31, AC34: outcome plus evidence in the refiner ---------------------------
assert_has "${REFINER_TEXT}" 'you have confirmed in the repository that the evidence exists' "refiner must require confirming named evidence in the repository"
assert_has "${REFINER_TEXT}" 'lists it as `(new)`' "refiner must allow evidence the proposal's Sizing Evidence lists as new"
assert_has "${REFINER_TEXT}" 'the criterion names the repo-relative path where it lives' "refiner must require the criterion to name the repo-relative path"
assert_has "${REFINER_TEXT}" 'describes an observable outcome' "refiner must define a criterion as an observable outcome"
assert_lacks "${REFINER_TEXT}" 'a command and its exit code or output' "refiner must not list a command and its exit code or output as standalone evidence"
assert_lacks "${REFINER_TEXT}" 'what a screenshot shows' "refiner must not list what a screenshot shows as standalone evidence"
assert_has "${REFINER_TEXT}" 'Do not claim a path is "unchanged" or "passes unchanged" when it is in scope, and do not date a criterion.' "refiner must forbid in-scope unchanged claims and calendar dates"

# --- AC32, edges 57-59: ### PR Checks definition --------------------------------
assert_has "${REFINER_TEXT}" '    ### PR Checks' "refiner proposal template must carry the ### PR Checks section"
assert_has "${REFINER_TEXT}" 'Placed right after `### Edge Cases`' "refiner must place ### PR Checks right after ### Edge Cases"
assert_has "${REFINER_TEXT}" 'Plain `-` bullets, never `- [ ]`' "refiner must write ### PR Checks as plain bullets, never checkboxes"
assert_has "${REFINER_TEXT}" 'not graded as acceptance' "refiner must state ### PR Checks is not graded as acceptance"
assert_has "${REFINER_TEXT}" 'the health gate on the PR head, CI checks, UI screenshots' "refiner must limit ### PR Checks to proof the pipeline produces on every PR"
assert_has "${REFINER_TEXT}" 'omit this section entirely, heading included' "refiner must omit ### PR Checks when it has nothing to list (edge 57)"
assert_has "${REFINER_TEXT}" 'rewrite it as a locally provable criterion' "refiner must rewrite manual PR-time proof as a locally provable criterion (edge 58)"
assert_has "${REFINER_TEXT}" 'raise it under the question policy' "refiner must route un-rewritable manual PR-time proof to the question policy (edge 58)"
assert_has "${REFINER_TEXT}" 'is never placed in `### PR Checks`' "refiner must keep proof the pipeline does not produce on every PR out of ### PR Checks (edge 58)"
assert_has "${REFINER_TEXT}" 'items are never `#### Parent items` entries' "refiner split guidance must keep ### PR Checks items out of #### Parent items (edge 59)"
assert_has "${REFINER_TEXT}" 'stay in the parent body only' "refiner split guidance must keep ### PR Checks in the parent body only (edge 59)"

# --- AC33: pending-pr and its four proof sources ---------------------------------
assert_has "${REFINER_TEXT}" '`pending-pr`' "refiner must name the acceptance reviewer's pending-pr class"
assert_has "${REFINER_TEXT}" 'CI, the PR head, the PR body/description and the PR'"'"'s checks' "refiner must list the four pending-pr proof sources"
assert_has "${REFINER_TEXT}" 'are the same set the refiner keeps out of `### Acceptance Criteria` and `### Edge Cases`' "refiner must say the four sources are the set kept out of criteria"

# --- AC35: evidence check in the refine skill, placement, four shapes ------------
assert_has "$(file_text "${REFINE}")" "${EVIDENCE_HEADING}" "refine SKILL.md must carry the Acceptance-criteria evidence check"
CONCRETENESS_LINE="$(line_no "${REFINE}" "${CONCRETENESS_HEADING}")"
EVIDENCE_LINE="$(line_no "${REFINE}" "${EVIDENCE_HEADING}")"
OVER_L_LINE="$(line_no "${REFINE}" "${OVER_L_PREFIX}")"
SIZE_CHECK_LINE="$(line_no "${REFINE}" "${SIZE_CHECK_HEADING}")"
if [[ -z "${CONCRETENESS_LINE}" || -z "${EVIDENCE_LINE}" || -z "${OVER_L_LINE}" || -z "${SIZE_CHECK_LINE}" ]]; then
  fail "refine SKILL.md ordering anchors missing (concreteness=${CONCRETENESS_LINE:-none} evidence=${EVIDENCE_LINE:-none} over-L=${OVER_L_LINE:-none} size-check=${SIZE_CHECK_LINE:-none})"
elif ! [[ "${CONCRETENESS_LINE}" -lt "${EVIDENCE_LINE}" && "${EVIDENCE_LINE}" -lt "${OVER_L_LINE}" && "${OVER_L_LINE}" -lt "${SIZE_CHECK_LINE}" ]]; then
  fail "refine SKILL.md must order concreteness check < evidence check < Over-L recovery < Size Estimate check (got ${CONCRETENESS_LINE}, ${EVIDENCE_LINE}, ${OVER_L_LINE}, ${SIZE_CHECK_LINE})"
fi
assert_has "${EVIDENCE_SECTION}" 'every `- [ ]` item under the adopted proposal'"'"'s `### Acceptance Criteria` and `### Edge Cases`' "evidence check must read every Acceptance Criteria and Edge Cases item"
assert_has "${EVIDENCE_SECTION}" '`missing evidence`' "evidence check must name the missing evidence shape"
assert_has "${EVIDENCE_SECTION}" '`unchanged in scope`' "evidence check must name the unchanged in scope shape"
assert_has "${EVIDENCE_SECTION}" '`calendar date`' "evidence check must name the calendar date shape"
assert_has "${EVIDENCE_SECTION}" '`PR-time proof`' "evidence check must name the PR-time proof shape"
assert_has "${EVIDENCE_SECTION}" 'that `Glob` does not find and that the proposal'"'"'s `### Sizing Evidence` does not list as new' "missing evidence must be defined by Glob plus Sizing Evidence"
assert_has "${EVIDENCE_SECTION}" 'lists as changed' "unchanged in scope must be defined by a path Sizing Evidence lists as changed"
assert_has "${EVIDENCE_SECTION}" 'a specific day with month and year' "calendar date must be an absolute date"
assert_has "${EVIDENCE_SECTION}" 'CI, the PR head, the PR body/description or the PR'"'"'s checks' "PR-time proof must be defined by the four pending-pr proof sources"
assert_has "${EVIDENCE_SECTION}" '`### PR Checks` is not read or flagged by this check' "evidence check must not read or flag ### PR Checks"

# --- edges 53-56: statements of what is not flagged ------------------------------
assert_has "${EVIDENCE_SECTION}" 'A test file the ticket itself creates, and that its `### Sizing Evidence` lists as new, is not flagged as `missing evidence`.' "edge 53: a new test file is not missing evidence"
assert_has "${EVIDENCE_SECTION}" 'A criterion about a file that produces PR-body text (for example the template in `flow/skills/implement/phases/phase-9-pr.md`), proven by a contract test, is not flagged as `PR-time proof`.' "edge 54: a PR-body template criterion is not PR-time proof"
assert_has "${EVIDENCE_SECTION}" 'A criterion stating that a file outside the proposal'"'"'s `### Sizing Evidence` has no diff is not flagged as `unchanged in scope`.' "edge 55: a no-diff claim outside Sizing Evidence is not flagged"
assert_has "${EVIDENCE_SECTION}" 'A version string or a bare year (for example `v1.46.0` or `2026`) is not flagged as a `calendar date`.' "edge 56: a version string or bare year is not a calendar date"

# --- missing evidence path-token definition and fail-closed Glob (all three restatement sites) ---
PATH_DOTDOT='a token containing a `..` segment is not a repository path token (a path resolving outside the repository root is never searched; confirm evidence only for paths that resolve under the repository root)'
PATH_ARGS_LINE='a command with arguments (the token contains whitespace, for example `bash scripts/run-checks.sh`) and a token with a `:<line>` suffix (for example `flow/x.md:46`) are not repository path tokens'
GLOB_FAIL_CLOSED='A `Glob` error or timeout counts as `missing evidence` (fail closed), never as nothing to flag.'
SEARCH_FAIL_CLOSED='a search error or timeout counts as `missing evidence` (fail closed), never as nothing to flag'
assert_has "${EVIDENCE_SECTION}" "${PATH_DOTDOT}" "evidence check: a token with a .. segment is not a path token and out-of-root paths are never searched"
assert_has "${EVIDENCE_SECTION}" "${PATH_ARGS_LINE}" "evidence check: a command with arguments and a :<line> token are not path tokens"
assert_has "${EVIDENCE_SECTION}" "${GLOB_FAIL_CLOSED}" "evidence check: a Glob error or timeout is missing evidence (fail closed)"
assert_has "${EVIDENCE_SECTION}" 'A command with arguments (for example `bash scripts/run-checks.sh`) and a path token with a `:<line>` suffix (for example `flow/x.md:46`) are not repository path tokens and are not flagged as `missing evidence`.' "evidence check: not-flagged statement for a command with arguments and a :<line> token"
assert_has "${REFINER_TEXT}" "${PATH_DOTDOT}" "refiner: a token with a .. segment is not a path token and out-of-root paths are never searched"
assert_has "${REFINER_TEXT}" "${PATH_ARGS_LINE}" "refiner: a command with arguments and a :<line> token are not path tokens"
assert_has "${REFINER_TEXT}" "${GLOB_FAIL_CLOSED}" "refiner: a Glob error or timeout is missing evidence (fail closed)"
assert_has "${CODEX_CONCRETE}" "${PATH_DOTDOT}" "codex: a token with a .. segment is not a path token and out-of-root paths are never searched"
assert_has "${CODEX_CONCRETE}" "${PATH_ARGS_LINE}" "codex: a command with arguments and a :<line> token are not path tokens"
assert_has "${CODEX_CONCRETE}" "${SEARCH_FAIL_CLOSED}" "codex: a search error or timeout is missing evidence (fail closed)"

# --- clean example documented as not flagged -------------------------------------
assert_has "${EVIDENCE_SECTION}" 'An empty list renders the `No items yet` placeholder, asserted in `tests/list.test.ts` (an existing file)' "evidence check must carry the clean outcome-criterion example"
assert_has "${EVIDENCE_SECTION}" 'is not flagged: it states an outcome and names evidence at an existing repo-relative path' "evidence check must document the clean example as not flagged"

# --- AC36: one correction pass, then a zero-write stop ---------------------------
assert_has "${EVIDENCE_SECTION}" 'at most one correction pass' "evidence check must allow at most one correction pass"
assert_has "${EVIDENCE_SECTION}" 'with the same bundle and all settled answers' "evidence check correction pass must reuse the bundle and all settled answers"
assert_has "${EVIDENCE_SECTION}" 'its own single correction pass, independent of the sizing evidence check'"'"'s' "evidence check must not share a pass with the sizing evidence check"
assert_has "${EVIDENCE_SECTION}" 'An item still flagged after that pass is a STOP' "evidence check must stop on an item still flagged after the pass"
assert_has "${EVIDENCE_SECTION}" 'perform zero GitHub writes' "evidence check stop must make zero GitHub writes"
assert_has "${EVIDENCE_SECTION}" 'quoted verbatim with its reason' "evidence check stop must quote each item verbatim with its reason"

# --- AC37, edge 57: step 9 list and body order ----------------------------------
assert_has "$(file_text "${REFINE}")" '`### Edge Cases`, `### PR Checks` (optional), `### Assumptions (auto-adopted)`' "refine step 9 must list ### PR Checks (optional) after ### Edge Cases"
assert_has "$(file_text "${REFINE}")" '`### Edge Cases`, `### PR Checks` (when present), `### Assumptions (auto-adopted)`' "refine body-file section order must carry ### PR Checks (when present) after ### Edge Cases"
assert_has "$(file_text "${REFINE}")" 'the persisted body never carries an empty `### PR Checks` heading' "refine must never persist an empty ### PR Checks heading"

# --- edge 59: ### PR Checks bullets are not partitioned ---------------------------
assert_has "$(file_text "${REFINE}")" '`### PR Checks` bullets are not `#### Parent items`' "refine partition check must exclude ### PR Checks bullets"
assert_has "$(file_text "${REFINE_CODEX}")" '`### PR Checks` bullets are not `#### Parent items`' "codex refine partition check must exclude ### PR Checks bullets"

# --- AC38: codex parity in the Concrete criteria paragraph ------------------------
assert_has "${CODEX_CONCRETE}" 'confirmed in the repository that the evidence exists' "codex must carry the outcome-plus-evidence rule"
assert_has "${CODEX_CONCRETE}" 'names its repo-relative path' "codex must require the repo-relative path"
assert_has "${CODEX_CONCRETE}" '`missing evidence`' "codex must name the missing evidence shape"
assert_has "${CODEX_CONCRETE}" '`unchanged in scope`' "codex must name the unchanged in scope shape"
assert_has "${CODEX_CONCRETE}" '`calendar date`' "codex must name the calendar date shape"
assert_has "${CODEX_CONCRETE}" '`PR-time proof`' "codex must name the PR-time proof shape"
assert_has "${CODEX_CONCRETE}" 'at most one correction pass during preparation, before the proposal is rendered for approval' "codex must reword only during preparation"
assert_has "${CODEX_CONCRETE}" 'stops the run with zero GitHub writes' "codex must stop with zero GitHub writes on a still-flagged item"
assert_has "${CODEX_CONCRETE}" 'quoting each item verbatim with its reason' "codex stop must quote each item verbatim with its reason"
assert_has "${CODEX_CONCRETE}" '`apply` re-runs the check as a pre-write check and stops on any flag without rewording the approved proposal' "codex apply must only re-check, never reword"
assert_has "${CODEX_CONCRETE}" 'optional `### PR Checks` section right after `### Edge Cases`' "codex must define ### PR Checks"
assert_has "${CODEX_CONCRETE}" '`### Edge Cases`, `### PR Checks` (when present), `### Assumptions (auto-adopted)`' "codex persisted-body list must carry ### PR Checks (when present)"
assert_lacks "$(file_text "${REFINE_CODEX}")" 'AskUserQuestion' "codex refine must never name AskUserQuestion"
CODEX_CONCRETE_LINE="$(line_no "${REFINE_CODEX}" "${CODEX_CONCRETE_PREFIX}")"
CODEX_OVER_L_LINE="$(line_no "${REFINE_CODEX}" "${OVER_L_PREFIX}")"
if [[ -z "${CODEX_CONCRETE_LINE}" || -z "${CODEX_OVER_L_LINE}" ]]; then
  fail "codex refine ordering anchors missing (over-L=${CODEX_OVER_L_LINE:-none} concrete=${CODEX_CONCRETE_LINE:-none})"
elif ! [[ "${CODEX_OVER_L_LINE}" -lt "${CODEX_CONCRETE_LINE}" ]]; then
  fail "codex refine must keep the Over-L recovery paragraph before the Concrete criteria paragraph"
fi

# --- AC41: pointer sentence in docs/autonomous-loop.md ----------------------------
assert_has "${LOOP_GATE}" '`pending-pr`' "autonomous-loop must still define pending-pr in the review-stage paragraph"
assert_has "${LOOP_GATE}" '`flow/agents/refiner.md`' "autonomous-loop pointer must name flow/agents/refiner.md"
assert_has "${LOOP_GATE}" '`flow/skills/refine/SKILL.md`' "autonomous-loop pointer must name flow/skills/refine/SKILL.md"
assert_has "${LOOP_GATE}" '**Acceptance-criteria evidence check**' "autonomous-loop pointer must name the evidence check"
assert_has "${LOOP_GATE}" '`### PR Checks`' "autonomous-loop pointer must name ### PR Checks"
assert_has "${LOOP_GATE}" 'a PR with pending PR-time acceptance items has its `automerge:ok` grant revoked until a human verifies them' "autonomous-loop must keep the substring implement-review-unattended-stop.test.sh pins"

# --- self-test: the extractor and the assertions are not vacuous -------------------
SELFTEST_DIR="$(mktemp -d "${TMPDIR:-/tmp}/refine-outcome-criteria-selftest.XXXXXX")" || { echo "refine-outcome-criteria-contract.test.sh: mktemp failed." >&2; exit 2; }
trap 'rm -rf "${SELFTEST_DIR}"' EXIT
printf '%s\n' 'before' '#### Heading' 'body mentions `missing evidence` here' > "${SELFTEST_DIR}/no-end.md"
printf '%s\n' 'before' '#### Heading' 'body without the shape' '**End anchor**' 'after' > "${SELFTEST_DIR}/with-end.md"
if [[ -n "$(section_between "${SELFTEST_DIR}/no-end.md" '#### Heading' '**End anchor**')" ]]; then
  fail "self-test: section_between must return nothing when its end anchor is missing"
fi
SYNTHETIC="$(section_between "${SELFTEST_DIR}/with-end.md" '#### Heading' '**End anchor**')"
if [[ -z "${SYNTHETIC}" ]]; then
  fail "self-test: section_between must return the section when both anchors exist"
elif has_text "${SYNTHETIC}" '`missing evidence`'; then
  fail "self-test: has_text matched a needle the synthetic section lacks"
elif has_text "${SYNTHETIC}" '**End anchor**'; then
  fail "self-test: section_between must stop before the end anchor"
fi
if has_text "${SYNTHETIC}" ''; then
  fail "self-test: has_text must not match an empty needle"
fi

echo "refine-outcome-criteria-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
