#!/usr/bin/env bash
# Tests documentation-contract coverage for ticket #811: merge-time
# split-parent reconciliation in `cenci babysit`. The prose in the six
# affected flow/docs sites must describe merge-time reconciliation from the
# live native parent/sub-issue graph *alongside* the retained #856/#858
# `hold` guarantee (a recorded `parent-gap-report` marker defers babysit's
# auto-close) — babysit detects the marker, it never adjudicates or re-runs
# the Parent Close Gate audit itself (see the plan's Q&A item 10).
#
# Follows the fixture-free, grep-based idiom of
# flow/tests/parent-close-verification.test.sh: `set -uo pipefail`, a
# `failures` counter, `assert_file_contains`/`assert_file_lacks` helpers
# built on `grep -qF`, markers kept on a single source line (per
# docs/shell-scripting-gotchas.md), auto-discovered by
# scripts/run-checks.sh's `*.test.sh` glob — no registration needed. No
# `read_*` helpers, so this file is trivially compliant with
# flow/tests/read-helper-purity-contract.test.sh's repo-wide scan.
#
# Markers are exact replacement-site substrings actually written into the
# prose files, not generic keywords (docs/shell-scripting-gotchas.md's
# precision-on-both-ends rule) — each positive marker is a sentence
# fragment that exists only once the prose is written, and each negative
# marker is an exact retired sentence.
#
# Ticket #2029 reversed #811's topology-only close: babysit now also needs the
# merged PR to close the parent, and otherwise holds it for `/cenci:close`.
#
# Covered files:
#   - flow/skills/babysit/SKILL.md (Safety guarantees)
#   - flow/skills/close/SKILL.md (when babysit closes)
#   - flow/skills/implement/phases/phase-9-pr.md (Parent Close Gate step 4,
#     the comment-failure sentence, and the Labels closing paragraph)
#   - flow/skills/implement/codex.md (no gate on Codex)
#   - flow/docs/comment-attribution.md (registry, Consumers column +
#     cross-project contract paragraph)
#   - flow/README.md (Babysitting-a-PR tick list + closing line, Board
#     lifecycle Implemented row, ticket-splitting paragraph)
#   - flow/skills/implement/SKILL.md (Last child ≠ parent complete note)
#   - docs/orchestration.md (lifecycle table row + Implemented paragraph)
#
# Ticket #2039 adds the Codex stale parent reference check (codex.md, plus the
# Codex line in phase-9-pr.md) and limits the merge relabel to the PR's own
# repository (flow/README.md, the babysit skill, docs/orchestration.md).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "parent-merge-reconcile.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "parent-merge-reconcile.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "parent-merge-reconcile.test.sh: failed to resolve repo directory." >&2; exit 2; }

BABYSIT_SKILL="${FLOW_DIR}/skills/babysit/SKILL.md"
PHASE9="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
COMMENT_ATTRIBUTION="${FLOW_DIR}/docs/comment-attribution.md"
FLOW_README="${FLOW_DIR}/README.md"
IMPLEMENT_SKILL="${FLOW_DIR}/skills/implement/SKILL.md"
IMPLEMENT_CODEX="${FLOW_DIR}/skills/implement/codex.md"
CLOSE_SKILL="${FLOW_DIR}/skills/close/SKILL.md"
ORCHESTRATION_DOC="${REPO_DIR}/docs/orchestration.md"

failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_file_contains() {
  # $1=file $2=needle $3=description
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -f "$1" ]] || { fail "$3: file not found: $1"; return; }
  grep -qF -- "$2" "$1" || fail "$(basename "$1") $3 (expected to contain: $2)"
}
assert_file_lacks() {
  # $1=file $2=needle $3=description
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -f "$1" ]] || { fail "$3: file not found: $1"; return; }
  grep -qF -- "$2" "$1" && fail "$(basename "$1") $3 (expected to NOT contain: $2)"
  return 0
}

# =====================================================================
# Markers (single source line each, per docs/shell-scripting-gotchas.md).
# =====================================================================

BABYSIT_SKILL_MARKER='reconciles split-parent completion at merge'
BABYSIT_SKILL_REMEDIATION_MARKER='A stale gap report holds the parent'

PHASE9_LOAD_BEARING_MARKER='This gap-report comment is load-bearing beyond visibility'
PHASE9_RETIRED_AUTOCLOSE_MARKER='babysit` will close the parent on the next merge tick'
PHASE9_UNAUDITED_HOLD_MARKER='`cenci babysit` holds the parent as unaudited rather than closing it'
PHASE9_MANUAL_POST_MARKER='tell the user to post the gap report manually'
PHASE9_RETIRED_VISIBILITY_MARKER='the comment is only its visibility)'
PHASE9_LABELS_MARKER="The parent's real completion is reconciled by \`cenci babysit\` at merge time, not decided here"

COMMENT_ATTRIBUTION_CONSUMER_MARKER='`watch/internal/babysit` (merge-time parent-close gate)'
COMMENT_ATTRIBUTION_CONTRACT_MARKER='the first kind read *by identity* by a non-flow consumer'

README_STEP1_MARKER='the parent closes and relabels to `Implemented` only when the merged PR'"'"'s closing issues include that same parent'
README_CLOSING_MARKER='deferring to any recorded `parent-gap-report` marker rather than auto-closing over it'
README_LIFECYCLE_ROW_MARKER='including split-parent reconciliation from the live sub-issue graph'
README_SPLIT_PARA_MARKER="parent completion itself is reconciled by \`cenci babysit\` at merge time from the live native sub-issue graph"

IMPLEMENT_SKILL_MARKER="\`cenci babysit\` reconciles split-parent completion at merge time from the live native sub-issue graph"

ORCH_ROW_MARKER='including merge-time split-parent reconciliation'
ORCH_PARA_MARKER='babysit separately reconciles split-parent completion at merge'
ORCH_RETIRED_TOPOLOGY_MARKER='still correctly close the parent'

SHARED_HOLD_MARKER='closes a parent only when the merged PR closes it after a passed Parent Close Gate, and otherwise holds it for `/cenci:close <parent>`'

CODEX_NO_GATE_MARKER='A Codex run performs no Parent Close Gate'
CODEX_HOLD_MARKER='babysit holds a parent whose last child was delivered by Codex until `/cenci:close <parent>` runs'

REGISTRY_UNAUDITED_ROW_MARKER='| `parent-unaudited` | `<!-- cenci-parent-unaudited -->` |'
REGISTRY_REVIEW_CONSUMER_MARKER='`watch/internal/babysit` (a newer review starts a new unaudited-hold comment round)'
REGISTRY_FORGED_MARKER='can only add or suppress that comment, never close a parent'
REGISTRY_RETIRED_AUTOCLOSE_MARKER='on the next merge tick'

CODEX_CHECK_MARKER='Every ticket-mode run on a split child runs this check, whatever its `isLastChild` value, before any commit, push or PR edit.'
CODEX_SKIP_MARKER='Ticketless runs and tickets with no parent skip it.'
CODEX_PARENT_READ_MARKER='A failed parent read is not "no parent"'
CODEX_READS_MARKER="Check every commit in \`origin/main..HEAD\`, and any existing PR's \`body\` and \`closingIssuesReferences\`"
CODEX_MERGED_MARKER='An already merged PR stops the run before any write, and the parent is not reported as protected.'
CODEX_RECONCILE_MARKER='A found reference is reconciled to `Related to #<parentId>` through the Phase 9 stale-reference procedure'
CODEX_NO_AUDIT_MARKER='with no Parent Close Gate run and no gap report posted'
CODEX_HEAD_ORDER_MARKER="Reconcile a reference on HEAD before creating this run's commit"
CODEX_SHA_MARKER='on a commit other than HEAD, or on several commits, stops the run and reports the commit SHAs for manual repair'
CODEX_PRECEDENCE_MARKER="This order takes precedence over Phase 9's commit-then-reconcile order and over its plain \`git commit --amend -F\` command"
CODEX_MESSAGE_ONLY_MARKER="Amend the message only (\`git -C <abs-worktree-path> commit --amend --only -F <file>\`)"
CODEX_CLOSING_ONLY_MARKER='Only closing references count toward this stop'
CODEX_UNREADABLE_MARKER='A commit scan, PR read or parent read still unreadable after one retry stops the run before any commit, push or PR edit'
CODEX_STOP_MARKER='Every stop of this check runs `checkpoint.mjs block` at `pr` and the **Goal lifecycle** stop step.'
CODEX_DRAFT_MARKER='a draft recovery that would need another push stops'
CODEX_RECOVERY_MARKER='run the **Stale parent reference check** again before the recovered PR is recorded or armed'

PHASE9_CODEX_MARKER='A Codex run applies this section, and the Merged-PR Guard after it, to every split child whatever its `isLastChild` value'

OWN_REPO_RELABEL_MARKER="only the closed issues in the PR's own repository"
README_RETIRED_STEP1_RELABEL_MARKER='relabeling every issue the PR closed'
README_RETIRED_CLOSING_RELABEL_MARKER='relabeling each issue closed by the merged PR'
BABYSIT_RETIRED_RELABEL_MARKER="each closing issue's \`In Review\` label swaps"
ORCH_RETIRED_RELABEL_MARKER='on every issue the PR closed'

# --- the shared sentence, in all five files ---------------------------------

for shared_doc in "${ORCHESTRATION_DOC}" "${FLOW_README}" "${BABYSIT_SKILL}" "${CLOSE_SKILL}" "${IMPLEMENT_SKILL}"; do
  assert_file_contains "${shared_doc}" "${SHARED_HOLD_MARKER}" \
    "must state that babysit closes a parent only on a merged closing reference and otherwise holds it"
done

# --- flow/skills/implement/codex.md -----------------------------------------

assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_NO_GATE_MARKER}" \
  "must state that a Codex run performs no Parent Close Gate"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_HOLD_MARKER}" \
  "must state that babysit holds a Codex-delivered parent until /cenci:close runs"

# --- flow/skills/babysit/SKILL.md — Safety guarantees ----------------------

assert_file_contains "${BABYSIT_SKILL}" "${BABYSIT_SKILL_MARKER}" \
  "must describe merge-time parent reconciliation from the live native graph"
assert_file_contains "${BABYSIT_SKILL}" "${BABYSIT_SKILL_REMEDIATION_MARKER}" \
  "must state the human-remediation note for a stale gap report"

# --- phase-9-pr.md — the three #811 sites -----------------------------------

assert_file_contains "${PHASE9}" "${PHASE9_LOAD_BEARING_MARKER}" \
  "must state the gap-report comment is load-bearing beyond visibility (step 4)"
assert_file_lacks "${PHASE9}" "${PHASE9_RETIRED_AUTOCLOSE_MARKER}" \
  "must retire the claim that babysit closes the parent after a failed gap-report comment"
assert_file_contains "${PHASE9}" "${PHASE9_UNAUDITED_HOLD_MARKER}" \
  "must say a failed gap-report comment leaves the parent held as unaudited"
assert_file_contains "${PHASE9}" "${PHASE9_MANUAL_POST_MARKER}" \
  "must still tell the user to post the gap list by hand"
assert_file_lacks "${PHASE9}" "${PHASE9_RETIRED_VISIBILITY_MARKER}" \
  "must retire the now-inaccurate 'the comment is only its visibility' sentence"
assert_file_contains "${PHASE9}" "${PHASE9_LABELS_MARKER}" \
  "must state parent completion is reconciled by babysit at merge time, not by isLastChild"

# --- flow/docs/comment-attribution.md — Consumers column -------------------

assert_file_contains "${COMMENT_ATTRIBUTION}" "${COMMENT_ATTRIBUTION_CONSUMER_MARKER}" \
  "must name watch/internal/babysit as a parent-gap-report consumer"
assert_file_contains "${COMMENT_ATTRIBUTION}" "${COMMENT_ATTRIBUTION_CONTRACT_MARKER}" \
  "must state parent-gap-report is the first kind read by identity by a non-flow consumer"
assert_file_contains "${COMMENT_ATTRIBUTION}" "${REGISTRY_UNAUDITED_ROW_MARKER}" \
  "must list parent-unaudited among watch's kinds"
assert_file_contains "${COMMENT_ATTRIBUTION}" "${REGISTRY_REVIEW_CONSUMER_MARKER}" \
  "must record babysit as a reader of parent-close-review"
assert_file_contains "${COMMENT_ATTRIBUTION}" "${REGISTRY_FORGED_MARKER}" \
  "must note that a forged parent-close-review marker never closes a parent"
assert_file_lacks "${COMMENT_ATTRIBUTION}" "${REGISTRY_RETIRED_AUTOCLOSE_MARKER}" \
  "must retire the topology-only auto-close wording"

# --- flow/README.md — four sites --------------------------------------------

assert_file_contains "${FLOW_README}" "${README_STEP1_MARKER}" \
  "must describe merge-time parent reconciliation in the tick list's step 1"
assert_file_contains "${FLOW_README}" "${README_CLOSING_MARKER}" \
  "must describe deferring to a recorded gap-report marker in the babysit section's closing line"
assert_file_contains "${FLOW_README}" "${README_LIFECYCLE_ROW_MARKER}" \
  "must describe split-parent reconciliation in the Board lifecycle Implemented row"
assert_file_contains "${FLOW_README}" "${README_SPLIT_PARA_MARKER}" \
  "must state parent completion is reconciled by babysit at merge time in the ticket-splitting paragraph"

# --- flow/skills/implement/SKILL.md — Last child ≠ parent complete ---------

assert_file_contains "${IMPLEMENT_SKILL}" "${IMPLEMENT_SKILL_MARKER}" \
  "must mention babysit's merge-time reconciliation in the parent-child edge-case note"

# --- docs/orchestration.md — lifecycle row + Implemented paragraph ---------

assert_file_contains "${ORCHESTRATION_DOC}" "${ORCH_ROW_MARKER}" \
  "must describe merge-time split-parent reconciliation in the lifecycle table row"
assert_file_contains "${ORCHESTRATION_DOC}" "${ORCH_PARA_MARKER}" \
  "must describe merge-time split-parent reconciliation in the Implemented paragraph"
assert_file_lacks "${ORCHESTRATION_DOC}" "${ORCH_RETIRED_TOPOLOGY_MARKER}" \
  "must retire the claim that two concurrent sibling PRs still close the parent on topology alone"

# --- #2039: codex.md stale parent reference check ---------------------------

assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_CHECK_MARKER}" \
  "must require the check on every split child before any commit, push or PR edit"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_SKIP_MARKER}" \
  "must state that ticketless runs and tickets with no parent skip the check"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_PARENT_READ_MARKER}" \
  "must not treat a failed parent read as no parent"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_READS_MARKER}" \
  "must check every branch commit and any existing PR's body and closing references"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_MERGED_MARKER}" \
  "must stop on a merged PR without reporting the parent as protected"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_RECONCILE_MARKER}" \
  "must reconcile a found reference through the Phase 9 stale-reference procedure"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_NO_AUDIT_MARKER}" \
  "must run no Parent Close Gate and post no gap report when reconciling"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_HEAD_ORDER_MARKER}" \
  "must reconcile HEAD before creating this run's commit"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_SHA_MARKER}" \
  "must stop with the commit SHAs on a reference amend cannot reach"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_PRECEDENCE_MARKER}" \
  "must state that the Codex order and amend command take precedence over Phase 9's"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_MESSAGE_ONLY_MARKER}" \
  "must amend the commit message only"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_CLOSING_ONLY_MARKER}" \
  "must count only closing references toward the manual-repair stop"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_UNREADABLE_MARKER}" \
  "must stop on an unreadable commit scan, PR read or parent read"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_STOP_MARKER}" \
  "must block the pr checkpoint on every stop of the check"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_DRAFT_MARKER}" \
  "must give Draft safeguards precedence over reconciliation"
assert_file_contains "${IMPLEMENT_CODEX}" "${CODEX_RECOVERY_MARKER}" \
  "must repeat the check on already-exists recovery before recording or arming"

# --- #2039: phase-9-pr.md Codex line ----------------------------------------

assert_file_contains "${PHASE9}" "${PHASE9_CODEX_MARKER}" \
  "must state that a Codex run applies the stale-reference section to every split child"

# --- #2039: relabel limited to the PR's own repository ----------------------

for relabel_doc in "${FLOW_README}" "${BABYSIT_SKILL}" "${ORCHESTRATION_DOC}"; do
  assert_file_contains "${relabel_doc}" "${OWN_REPO_RELABEL_MARKER}" \
    "must say babysit relabels only the closed issues in the PR's own repository"
done
assert_file_lacks "${FLOW_README}" "${README_RETIRED_STEP1_RELABEL_MARKER}" \
  "must retire the every-closed-issue relabel claim in the tick list"
assert_file_lacks "${FLOW_README}" "${README_RETIRED_CLOSING_RELABEL_MARKER}" \
  "must retire the each-closed-issue relabel claim in the babysit section's closing line"
assert_file_lacks "${BABYSIT_SKILL}" "${BABYSIT_RETIRED_RELABEL_MARKER}" \
  "must retire the each-closing-issue relabel claim"
assert_file_lacks "${ORCHESTRATION_DOC}" "${ORCH_RETIRED_RELABEL_MARKER}" \
  "must retire the every-closed-issue relabel claim"

echo "parent-merge-reconcile.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
