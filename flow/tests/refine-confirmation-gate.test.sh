#!/usr/bin/env bash
# Tests documentation-contract coverage for ticket #848: refine's human
# authorization boundary moves from "after the writes" (the Q&A loop) to a
# new pre-write Confirm/Decline gate that presents the complete proposal plus
# a per-ticket manifest (labels + automerge:ok grant/withhold for the parent
# and every proposed child) before any proposal-related GitHub mutation.
# Each child gets an independently computed verdict and can earn
# Browser/ui:visual-check on its own merit; automerge:ok, Browser, and
# ui:visual-check are removed from the inheritable label set at every
# ticket-creation site in the repo (the followup site, now the
# `cenci pipeline followup` operation, since #1340).
#
# Follows the fixture-free, grep-based idiom of
# flow/tests/refine-automerge-grant.test.sh and
# flow/tests/refine-child-ticket-inheritance.test.sh: `set -uo pipefail`, a
# `failures` counter, `assert_file_contains`/`assert_file_lacks` helpers built
# on `grep -qF`, markers kept on a single source line (per
# docs/shell-scripting-gotchas.md), auto-discovered by scripts/run-checks.sh's
# `*.test.sh` glob — no registration needed. No `read_*` helpers, so this file
# is trivially compliant with flow/tests/read-helper-purity-contract.test.sh's
# repo-wide scan.
#
# Marker-precision note (docs/shell-scripting-gotchas.md's precision-on-
# both-ends rule): several plausible bare identifiers already appear in the
# unmodified files for unrelated reasons — "Confirm"/"Decline" as English
# words, "withhold"/"grant" from the existing step-11 formula, "Working" and
# "automerge:ok" from the existing label machinery. Every marker below is
# instead an exact multi-word substring (a quoted question, an exact option
# label, a formula fragment naming a per-ticket/per-child variable that does
# not exist today) that can only exist once this ticket's gate section is
# written — verified against a full read of every covered file before this
# suite was authored.
#
# AC 6 ("a last-child PR closing both parent and child can only automerge
# when both have explicit grants") is already satisfied in watch by
# evaluateAutomerge's require-every-closing-issue-labeled rule, pinned by
# watch/internal/babysit/automerge_test.go:190
# (TestEvaluateAutomergeRequiresEveryClosingIssueLabeled) — no watch test
# change here; this suite covers only the flow half (independent explicit
# grants per ticket). The followup-inheritance block below extends the same
# never-inherited invariant to the untriaged capture-queue described in
# flow/docs/followup-triage.md.
#
# Covered files:
#   - flow/agents/refiner.md (per-ticket ### Automation registry, per-child
#     decision-complete split blocks, parent/last-child grant implication)
#   - flow/skills/refine/SKILL.md (the ## Confirmation Gate section, the
#     10-entry lifecycle exclusion set including the legacy-compat
#     "Design","Designed" markers, step 13's declined branch)
#   - flow/skills/refine/codex.md (portability parity)
#
# The followup creation path (flow/skills/implement/phases/phase-9-pr.md and
# flow/skills/address-review/SKILL.md) is no longer covered here: since #1340
# both skills call `cenci pipeline followup`, and the lifecycle/grant label
# exclusion lives in watch/internal/pipeline/followup.go (covered by
# watch/internal/pipeline/followup_test.go).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "refine-confirmation-gate.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "refine-confirmation-gate.test.sh: failed to resolve flow directory." >&2; exit 2; }
REFINER_AGENT="${FLOW_DIR}/agents/refiner.md"
REFINE_SKILL="${FLOW_DIR}/skills/refine/SKILL.md"
REFINE_CODEX="${FLOW_DIR}/skills/refine/codex.md"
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
# Anchors (single source line each, per docs/shell-scripting-gotchas.md:
# keep contract-test markers on one source line so re-wrapping can't
# split the grep).
# =====================================================================

# --- Block 1: Confirmed grant ---------------------------------------------
GATE_SECTION_MARKER='## Confirmation Gate'
GATE_QUESTION_MARKER='Apply this refinement as shown?'
GATE_CONFIRM_OPTION_MARKER='Confirm — apply as shown'
# #878 supersedes #848: "No proposal-related GitHub write occurs before" was the
# weasel-word qualifier that let the pre-gate ownership claim and `Working` label
# slip through #848's own gate — #878 moves both of those writes to after the
# gate too, so the marker drops "proposal-related" entirely. The old marker is
# now asserted ABSENT (below) so the weakened qualifier cannot creep back in.
GATE_PRECEDES_WRITES_MARKER='No GitHub write of any kind occurs before'
GATE_PRECEDES_WRITES_OLD_MARKER='No proposal-related GitHub write occurs before'
GATE_AUTHORIZES_VERDICTS_MARKER='authorizes every verdict listed'
GATE_PARENT_AUTHORIZES_LAST_CHILD_MARKER='authorizes the last child'

# --- Block 2: Confirmed withhold -------------------------------------------
GATE_FAIL_CLOSED_MARKER='Fail-closed default preserved'
GATE_CONSUME_COMPUTED_MARKER='consume the gate-computed'
GATE_LABEL_SET_GRANT_MARKER='[+ `automerge:ok` when its effective grant holds]'

# --- Block 3: Rejected proposal ---------------------------------------------
GATE_DECLINE_OPTION_MARKER='Decline — make no changes'
GATE_DECLINED_CLEANUP_BRANCH_MARKER='declined-cleanup branch'
# #878 supersedes #848: a decline now performs ZERO GitHub writes (the ownership
# claim and `Working` no longer happen pre-gate at all, so there is nothing left
# to "remain"). GATE_WORKING_REMAINS_MARKER flips from a positive to a negative
# assertion on both SKILL.md and codex.md below, replaced by a positive
# assertion on the new zero-write decline text.
GATE_WORKING_REMAINS_MARKER='`Working` and the assignee claim remain'
GATE_DECLINE_ZERO_WRITES_MARKER='no cleanup mutation'
GATE_REREFINE_ADJUST_MARKER='is how to adjust'
STEP13_DECLINED_INTENTIONAL_MARKER='intentionally absent'

# --- Block 4: Mixed child verdicts ------------------------------------------
AUTOMATION_PARENT_VERDICT_MARKER='**automerge (parent)**'
AUTOMATION_CHILD_VERDICT_MARKER='**automerge (K/N)'
SEED_ARRAY_APPEND_ORDER_MARKER='in that fixed order for each label the child earned at the gate'
CHILD_PLANNABLE_STANDALONE_MARKER='plannable without undocumented parent context'

# --- Block 5: Safety overrides per child ------------------------------------
CHILD_OWN_BLOCK_TEXT_MARKER="that child's own block text"
# Browser requirement is derived from classification, never asked: UI work
# is verified in a browser, so a question would only restate the classifier.
CHILD_BROWSER_DERIVED_MARKER="derive \`childBrowserRequired(K)\` from that child's own block text exactly as step 8 derives the parent's value, never by asking"
PARENT_BROWSER_DERIVED_MARKER='**Derive `browserRequired` — never ask.**'
BROWSER_QUESTION_TEXT_MARKER='need interactive browser access during implementation?'
PARENT_ANSWER_NOT_PROPAGATED_MARKER='is never propagated to any child'

# --- Block 6: Stale parent labels -------------------------------------------
# EXCLUSION_10_MARKER: refine/SKILL.md's own ensure-issue.sh-based
# child-creation path intentionally still excludes "Design","Designed" as a
# defensive legacy-compat measure: a parent ticket refined before the
# design-stage removal may still carry one of those labels, and it must never
# be inherited onto a new child ticket. See the note at refine/SKILL.md's own
# call site. The followup creation path applies the same exclusion inside
# `cenci pipeline followup` (watch/internal/pipeline/followup.go), not in a
# skill.
EXCLUSION_10_MARKER='"Refined","Working","Planned","In Review","Implemented","Design","Designed","automerge:ok","Browser","ui:visual-check"'
REREFINE_DEFERRAL_TEXT_MARKER='deferred to a later ticket'
GATE_LABELS_APPLIED_EXPLICITLY_MARKER='applied explicitly from the gate'

# --- Block 7: Followup inheritance ------------------------------------------
# The followup path's own exclusion set lives in
# watch/internal/pipeline/followup.go since #1340 (skills no longer build the
# create payload), so only refine's creation site is asserted here.

# --- Codex parity (Test Strategy: "Same suite's parity block") -------------
CODEX_GATE_MARKER='Confirmation Gate'
CODEX_DECLINE_MARKER='no ticket, label, or sub-issue mutation'
CODEX_EXCLUSION_TRIO_MARKER='`automerge:ok`, `Browser`, `ui:visual-check`'

# =====================================================================
# Block 1: Confirmed grant — the gate's single confirmation exists,
# precedes every write, and its confirm branch is what unlocks
# ## Update Ticket.
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${GATE_SECTION_MARKER}" \
  "must add the unnumbered ## Confirmation Gate section between Process step 9 and ## Update Ticket"
assert_file_contains "${REFINE_SKILL}" "${GATE_QUESTION_MARKER}" \
  "must ask the single confirmation question verbatim"
assert_file_contains "${REFINE_SKILL}" "${GATE_CONFIRM_OPTION_MARKER}" \
  "must offer the exact Confirm option label"
assert_file_contains "${REFINE_SKILL}" "${GATE_PRECEDES_WRITES_MARKER}" \
  "must state that no GitHub write of any kind occurs before the gate's confirmation, replacing the old post-write CRITICAL note (#878 supersedes #848)"
assert_file_lacks "${REFINE_SKILL}" "${GATE_PRECEDES_WRITES_OLD_MARKER}" \
  "must not retain the weakened 'proposal-related' qualifier #878 dropped, since it previously let the pre-gate ownership claim and Working label slip through"
assert_file_contains "${REFINER_AGENT}" "${GATE_AUTHORIZES_VERDICTS_MARKER}" \
  "must note that the human's single confirmation authorizes every verdict listed"
assert_file_contains "${REFINER_AGENT}" "${GATE_PARENT_AUTHORIZES_LAST_CHILD_MARKER}" \
  "must note that granting the parent on a split authorizes the last child's PR to merge the epic"

# =====================================================================
# Block 2: Confirmed withhold — the fail-closed default and the withhold
# path's grant/withhold label wiring, consumed (not recomputed) downstream.
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${GATE_FAIL_CLOSED_MARKER}" \
  "must restate the fail-closed withhold default inside the gate's verdict computation"
assert_file_contains "${REFINE_SKILL}" "${GATE_CONSUME_COMPUTED_MARKER}" \
  "steps 11-12 must consume the gate-computed verdict rather than recomputing it"
assert_file_contains "${REFINE_SKILL}" "${GATE_LABEL_SET_GRANT_MARKER}" \
  "must compute each child's label set with automerge:ok included only when its effective grant holds"

# =====================================================================
# Block 3: Rejected proposal — decline makes no ticket, label, or
# sub-issue mutation, plus step 13's declined-cleanup branch.
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${GATE_DECLINE_OPTION_MARKER}" \
  "must offer the exact Decline option label"
assert_file_contains "${REFINE_SKILL}" "${GATE_DECLINED_CLEANUP_BRANCH_MARKER}" \
  "must jump straight to a declined-cleanup branch of step 13 on decline"
assert_file_lacks "${REFINE_SKILL}" "${GATE_WORKING_REMAINS_MARKER}" \
  "must NOT report that Working and the assignee claim remain after a decline (#878 supersedes #848: both are now post-confirm writes, so a decline never applies them in the first place)"
assert_file_lacks "${REFINE_CODEX}" "${GATE_WORKING_REMAINS_MARKER}" \
  "codex.md must NOT report that Working and the assignee claim remain after a decline (#878 supersedes #848)"
assert_file_contains "${REFINE_SKILL}" "${GATE_DECLINE_ZERO_WRITES_MARKER}" \
  "must report the new zero-write, no-cleanup-mutation decline contract (#878)"
assert_file_contains "${REFINE_CODEX}" "${GATE_DECLINE_ZERO_WRITES_MARKER}" \
  "codex.md must mirror the new zero-write, no-cleanup-mutation decline contract (#878)"
assert_file_contains "${REFINE_SKILL}" "${GATE_REREFINE_ADJUST_MARKER}" \
  "must tell the user re-running /cenci:refine <id> is how to adjust after a decline"
assert_file_contains "${REFINE_SKILL}" "${STEP13_DECLINED_INTENTIONAL_MARKER}" \
  "step 13 must distinguish a declined run (marker intentionally absent) from an earlier-step failure"

# =====================================================================
# Block 4: Mixed child verdicts — the per-ticket ### Automation registry
# in refiner.md and the per-child seed-array append rule in SKILL.md.
# =====================================================================

assert_file_contains "${REFINER_AGENT}" "${AUTOMATION_PARENT_VERDICT_MARKER}" \
  "### Automation must register a distinct parent verdict line"
assert_file_contains "${REFINER_AGENT}" "${AUTOMATION_CHILD_VERDICT_MARKER}" \
  "### Automation must register one per-child verdict line per proposed child"
assert_file_contains "${REFINE_SKILL}" "${SEED_ARRAY_APPEND_ORDER_MARKER}" \
  "Pass 1's child seed array must append each earned label in a fixed, documented order"
assert_file_contains "${REFINER_AGENT}" "${CHILD_PLANNABLE_STANDALONE_MARKER}" \
  "each child block must be plannable without undocumented parent context (AC 5)"

# =====================================================================
# Block 5: Safety overrides per child — per-child frontend-classification,
# per-child browser derivation (never a question), the parent's own
# derivation, and the explicit non-propagation of the parent's step-8 value.
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${CHILD_OWN_BLOCK_TEXT_MARKER}" \
  "must apply frontend-classification to each child's own block text, never an inlined keyword list"
assert_file_contains "${REFINE_SKILL}" "${CHILD_BROWSER_DERIVED_MARKER}" \
  "must derive each child's browser requirement from its own classification, never by asking"
assert_file_contains "${REFINE_SKILL}" "${PARENT_BROWSER_DERIVED_MARKER}" \
  "must derive the parent's browserRequired from classification, never by asking"
assert_file_lacks "${REFINE_SKILL}" "${BROWSER_QUESTION_TEXT_MARKER}" \
  "must not ask a browser-access question for the parent or any child"
assert_file_lacks "${REFINE_CODEX}" "browser question" \
  "codex.md must mirror the derived (never asked) browser requirement"
assert_file_contains "${REFINE_SKILL}" "${PARENT_ANSWER_NOT_PROPAGATED_MARKER}" \
  "must state the parent's step-8 browser value is never propagated to any child"

# =====================================================================
# Block 6: Stale parent labels — the 10-entry exclusion set at refine's own
# creation site, plus the removed "deferred to a later ticket" text.
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${EXCLUSION_10_MARKER}" \
  "must extend the lifecycle exclusion array to 10 entries (adding automerge:ok, Browser, ui:visual-check) at the refine creation site"
assert_file_lacks "${REFINE_SKILL}" "${REREFINE_DEFERRAL_TEXT_MARKER}" \
  "must remove the stale 're-refine exception ... deferred to a later ticket' text now that the gap is closed"
assert_file_contains "${REFINE_SKILL}" "${GATE_LABELS_APPLIED_EXPLICITLY_MARKER}" \
  "the rewritten limitation paragraph must state each child's verdict and labels are applied explicitly from the gate"

# =====================================================================
# Block 7: Followup inheritance — the extended exclusion set asserted at
# refine's child-creation site, pinning the repo-wide invariant that a grant
# is never inherited anywhere one ticket creates another (see
# watch/internal/babysit/automerge_test.go:190 for AC 6's already-covered
# half, and flow/docs/followup-triage.md for the untriaged-capture-queue
# rationale). The followup site's exclusion lives in
# watch/internal/pipeline/followup.go (#1340).
# =====================================================================

assert_file_contains "${REFINE_SKILL}" "${EXCLUSION_10_MARKER}" \
  "must exclude automerge:ok, Browser, and ui:visual-check from inheritance so no ticket-creation site ever leaks a refinement-granted marker"

# =====================================================================
# Codex parity — codex.md mirrors the gate, the decline contract, and the
# extended exclusion set via the client's available user-input mechanism
# (never AskUserQuestion, per flow/AGENTS.md Critical Rules).
# =====================================================================

assert_file_contains "${REFINE_CODEX}" "${CODEX_GATE_MARKER}" \
  "codex.md must name the Confirmation Gate so the native procedure matches"
assert_file_contains "${REFINE_CODEX}" "${CODEX_DECLINE_MARKER}" \
  "codex.md must mirror the decline ⇒ no mutation contract"
assert_file_contains "${REFINE_CODEX}" "${CODEX_EXCLUSION_TRIO_MARKER}" \
  "codex.md must mirror the extended exclusion set naming automerge:ok, Browser, and ui:visual-check"

# =====================================================================
# Block 8 (#1273): the lean Confirmation Gate. In lean mode the gate shows
# every `### Assumptions (auto-adopted)` item and every `decided:` entry as a
# numbered A1...An list, lists the entries decided over the question cap first
# under their own heading (security and destructive first), and accepts one
# freeform overrule that re-runs the analysis exactly once before a re-rendered
# Confirm/Decline-only gate. No GitHub write happens before Confirm; the
# interactive gate is unchanged. Asserted for SKILL.md and codex.md alike.
#
# The "retention" assertions (the Confirm/Decline question, the
# `No adjust loop` / `no adjust loop` sentence, the fail-closed default) already
# hold today and pass before the edit by design: they guard AC10 (interactive
# gate unchanged) and AC11 against the lean edit rewriting the interactive path.
# =====================================================================

LEAN_LIST_MARKER='numbers every `### Assumptions (auto-adopted)` item and every `decided:` entry continuously as `A1…An`'
LEAN_LIST_DISPLAY_ONLY_MARKER='The numbering is display-only; the persisted `### Assumptions (auto-adopted)` keeps plain `-` bullets'
LEAN_OVER_CAP_HEADING_MARKER='Decided over the cap — review before confirming'
LEAN_OVER_CAP_FIRST_MARKER='lists the entries decided over the cap first, under that heading, with security and destructive entries first'
LEAN_OVER_CAP_SUFFIX_MARKER='(over the cap: <class>)'
LEAN_WITHHELD_FALLBACK_MARKER='marked "no recorded decision"'
LEAN_OVERRULE_RECORD_MARKER='Q: Confirmation Gate overrule'
LEAN_OVERRULE_ONCE_PER_RUN_MARKER='The overrule is available once per run'
LEAN_OVERRULE_RERENDER_MARKER='The re-rendered gate offers only Confirm and Decline'
LEAN_OTHER_IS_DECLINE_MARKER='Any answer other than Confirm counts as Decline'
LEAN_OVERRULE_NO_WRITE_MARKER='the overrule itself performs no GitHub write'
LEAN_INTERACTIVE_UNCHANGED_MARKER='With confirmation enabled, interactive mode uses this gate'
LEAN_NO_AUTOMERGE_MARKER='Lean mode never grants automerge by itself'
LEAN_SKILL_REINVOKE_MARKER='re-invokes the refiner exactly once'
LEAN_SKILL_REROUTE_MARKER='the new proposal re-routes through Process step 9 and this Confirmation Gate from the top'
LEAN_CODEX_REANALYZE_MARKER='re-runs the analysis inline exactly once, read-only'

for FILE in "${REFINE_SKILL}" "${REFINE_CODEX}"; do
  assert_file_contains "${FILE}" "${LEAN_LIST_MARKER}" \
    "lean gate must number every auto-adopted item and every decided: entry A1…An (AC8)"
  assert_file_contains "${FILE}" "${LEAN_LIST_DISPLAY_ONLY_MARKER}" \
    "lean gate numbering must be display-only, the persisted assumptions keep plain bullets (AC8)"
  assert_file_contains "${FILE}" "${LEAN_OVER_CAP_HEADING_MARKER}" \
    "lean gate must name the over-the-cap group heading verbatim (AC6)"
  assert_file_contains "${FILE}" "${LEAN_OVER_CAP_FIRST_MARKER}" \
    "lean gate must list over-cap decided entries first, security and destructive first (AC6)"
  assert_file_contains "${FILE}" "${LEAN_OVER_CAP_SUFFIX_MARKER}" \
    "lean gate must identify over-cap entries by the (over the cap: <class>) suffix (AC6)"
  assert_file_contains "${FILE}" "${LEAN_WITHHELD_FALLBACK_MARKER}" \
    "lean gate must list a withheld question with no matching decided entry as no recorded decision, so nothing withheld is invisible at Confirm (AC6)"
  assert_file_contains "${FILE}" "${LEAN_OVERRULE_RECORD_MARKER}" \
    "lean gate must record the overrule as Q: Confirmation Gate overrule (AC9)"
  assert_file_contains "${FILE}" "${LEAN_OVERRULE_ONCE_PER_RUN_MARKER}" \
    "lean gate overrule must be available once per run (AC9)"
  assert_file_contains "${FILE}" "${LEAN_OVERRULE_RERENDER_MARKER}" \
    "lean gate must re-render offering only Confirm and Decline after the overrule (AC9)"
  assert_file_contains "${FILE}" "${LEAN_OTHER_IS_DECLINE_MARKER}" \
    "at the re-rendered lean gate any answer other than Confirm must count as Decline (AC9)"
  assert_file_contains "${FILE}" "${LEAN_OVERRULE_NO_WRITE_MARKER}" \
    "the overrule must perform no GitHub write before Confirm (AC9)"
  assert_file_contains "${FILE}" "${LEAN_INTERACTIVE_UNCHANGED_MARKER}" \
    "must state the interactive gate is unchanged: Confirm/Decline, no adjust loop (AC10)"
  assert_file_contains "${FILE}" "${LEAN_NO_AUTOMERGE_MARKER}" \
    "must state lean mode never grants automerge by itself (AC11)"
  assert_file_contains "${FILE}" "${GATE_QUESTION_MARKER}" \
    "retention (AC10): the interactive confirmation question must stay verbatim in both modes"
done

assert_file_contains "${REFINE_SKILL}" "${GATE_FAIL_CLOSED_MARKER}" \
  "retention (AC11): SKILL.md's fail-closed withhold default must stay in both modes"
assert_file_contains "${REFINE_CODEX}" 'fail-closed to `withhold`' \
  "retention (AC11): codex.md's fail-closed withhold default must stay in both modes"

assert_file_contains "${REFINE_SKILL}" "${LEAN_SKILL_REINVOKE_MARKER}" \
  "SKILL.md lean gate overrule must re-invoke the refiner exactly once (AC9)"
assert_file_contains "${REFINE_SKILL}" "${LEAN_SKILL_REROUTE_MARKER}" \
  "SKILL.md lean gate overrule must re-route the new proposal through step 9 and the gate from the top (AC9)"
assert_file_contains "${REFINE_SKILL}" "No adjust loop" \
  "retention (AC10): SKILL.md interactive gate must keep its no-adjust-loop sentence"
assert_file_contains "${REFINE_CODEX}" "${LEAN_CODEX_REANALYZE_MARKER}" \
  "codex.md lean gate overrule must re-run the analysis inline exactly once, read-only (AC9)"
assert_file_contains "${REFINE_CODEX}" "no adjust loop" \
  "retention (AC10): codex.md interactive gate must keep its no-adjust-loop wording"

# Review-fix literals: the gate orders and reconciles the over-cap group from
# its own record of withheld questions, a freeform answer is always an overrule
# (empty text is a decline), and the overrule is one pass whose failure modes
# STOP with zero writes.
LEAN_OWN_RECORD_MARKER='from its own record of the questions it withheld and the class tags it saw'
LEAN_FREEFORM_IS_OVERRULE_MARKER='A freeform answer is always an overrule, even when its text reads like "no" or "decline"'
LEAN_EMPTY_OTHER_IS_DECLINE_MARKER='Empty or whitespace-only "Other" text is treated as Decline'
LEAN_ONE_PASS_MARKER='This is one overrule pass, never a second overrule'

for FILE in "${REFINE_SKILL}" "${REFINE_CODEX}"; do
  assert_file_contains "${FILE}" "${LEAN_OWN_RECORD_MARKER}" \
    "lean gate must order the over-cap group and run the no-recorded-decision fallback from its own record of withheld questions and class tags"
  assert_file_contains "${FILE}" "${LEAN_FREEFORM_IS_OVERRULE_MARKER}" \
    "a freeform answer must always be an overrule even when it reads like no or decline (AC9)"
  assert_file_contains "${FILE}" "${LEAN_EMPTY_OTHER_IS_DECLINE_MARKER}" \
    "empty or whitespace-only Other text must be treated as Decline (AC9)"
  assert_file_contains "${FILE}" "${LEAN_ONE_PASS_MARKER}" \
    "the overrule must be one pass that includes its cap-exempt re-invocations, never a second overrule (AC9)"
done

assert_file_contains "${REFINE_SKILL}" 'reconciles after every refiner output, including the overrule output' \
  "SKILL.md lean gate must reconcile withheld questions after every refiner output, the overrule output included"
assert_file_contains "${REFINE_CODEX}" 'reconciles after every analysis pass, including the overrule re-analysis' \
  "codex.md lean gate must reconcile withheld questions after every analysis pass, the overrule re-analysis included"
assert_file_contains "${REFINE_SKILL}" 'During the overrule pass, a failed `Task`, an output with neither a proposal nor questions, a malformed proposal, or any non-exempt question is a lean-contract violation' \
  "SKILL.md overrule pass must treat a failed Task, an empty output, a malformed proposal or a non-exempt question as a lean-contract violation"
assert_file_contains "${REFINE_CODEX}" 'During the overrule pass, a re-analysis with neither a proposal nor questions, a malformed proposal, or any non-exempt question is a lean-contract violation' \
  "codex.md overrule pass must treat an empty re-analysis, a malformed proposal or a non-exempt question as a lean-contract violation"
assert_file_contains "${REFINE_SKILL}" 'cap-exempt questions the refiner raises during it are relayed through step 6' \
  "SKILL.md overrule pass must relay cap-exempt questions through the lean relay sub-procedure before the single final proposal"

# =====================================================================
# Block 9 (#2033): a child inherits a UI classification label only when the
# gate classifies it as frontend. The gate steps, the manifest display and
# the manifest's isFrontend field are asserted for SKILL.md and codex.md.
# =====================================================================

UI_GATE_RULE_MARKER='a child inherits a UI classification label only when `childIsFrontend(K)` is true'
UI_PRECEDENCE_MARKER='`area:ui` follows the UI rule'
UI_SEPARATE_MARKER='lists its inherited labels separately from the labels it earned at the gate'
UI_LEFT_OUT_MARKER='names every UI classification label left out'
UI_NONE_MARKER='`none` when there is none'
UI_FIELD_RULE_MARKER='Always write `isFrontend` for every entry, as a JSON boolean copied from `childIsFrontend(K)`'
UI_EXIT_MARKER='exits 2 before the checkpoint'

# line_starting -- pure extractor (no fail() inside, since it runs in $(...)).
line_starting() { awk -v p="$2" 'index($0, p) == 1 { print; exit }' "$1"; }

# assert_line_contains <file> <line-prefix> <needle> <description> -- scoped to
# one line so an occurrence elsewhere in the file cannot satisfy it.
assert_line_contains() {
  local line
  [[ -n "$2" && -n "$3" ]] || { fail "$4: empty needle"; return; }
  [[ -f "$1" ]] || { fail "$4: file not found: $1"; return; }
  line="$(line_starting "$1" "$2")"
  [[ -n "${line}" ]] || { fail "$(basename "$1") $4 (no line starting: $2)"; return; }
  [[ "${line}" == *"$3"* ]] || fail "$(basename "$1") $4 (expected the line starting [$2] to contain: $3)"
}

assert_line_contains "${REFINE_SKILL}" '1. **Per-child classification**' "${UI_GATE_RULE_MARKER}" \
  "gate step 1 must tie UI label inheritance to childIsFrontend(K)"
assert_line_contains "${REFINE_SKILL}" '5. **Compute the label set per ticket**' "${UI_GATE_RULE_MARKER}" \
  "gate step 5 must tie UI label inheritance to childIsFrontend(K)"
assert_line_contains "${REFINE_SKILL}" '5. **Compute the label set per ticket**' "${UI_PRECEDENCE_MARKER}" \
  "gate step 5 must state the UI rule wins over general area:* inheritance"
assert_line_contains "${REFINE_SKILL}" '6. **Render**' "${UI_SEPARATE_MARKER}" \
  "manifest render must list inherited labels apart from earned ones"
assert_line_contains "${REFINE_SKILL}" '6. **Render**' "${UI_LEFT_OUT_MARKER}" \
  "manifest render must name each UI classification label left out"
assert_line_contains "${REFINE_SKILL}" '6. **Render**' "${UI_NONE_MARKER}" \
  "manifest render must show none when nothing is left out"
assert_line_contains "${REFINE_SKILL}" '   [{"slot": "child-K-of-N"' '"isFrontend": false' \
  "the manifest example must include the isFrontend field"
assert_file_contains "${REFINE_SKILL}" "${UI_FIELD_RULE_MARKER}" \
  "must require a boolean isFrontend on every manifest entry"
assert_file_contains "${REFINE_SKILL}" "${UI_EXIT_MARKER}" \
  "must state a bad or missing isFrontend exits 2 before the checkpoint"

assert_file_contains "${REFINE_CODEX}" "${UI_GATE_RULE_MARKER}" \
  "codex.md must state the same UI label inheritance rule"
assert_file_contains "${REFINE_CODEX}" "${UI_PRECEDENCE_MARKER}" \
  "codex.md must state the UI rule wins over general area:* inheritance"
assert_file_contains "${REFINE_CODEX}" "${UI_SEPARATE_MARKER}" \
  "codex.md manifest must list inherited labels apart from earned ones"
assert_file_contains "${REFINE_CODEX}" "${UI_LEFT_OUT_MARKER}" \
  "codex.md manifest must name each UI classification label left out"
assert_file_contains "${REFINE_CODEX}" "${UI_NONE_MARKER}" \
  "codex.md manifest must show none when nothing is left out"
assert_file_contains "${REFINE_CODEX}" "${UI_FIELD_RULE_MARKER}" \
  "codex.md must require a boolean isFrontend on every manifest entry"
assert_file_contains "${REFINE_CODEX}" "${UI_EXIT_MARKER}" \
  "codex.md must state a bad or missing isFrontend exits 2 before the checkpoint"
assert_file_contains "${REFINE_CODEX}" 'UI classification label added to the parent between the gate and the write' \
  "codex.md drift text must cover a late UI classification label"
assert_file_contains "${REFINE_CODEX}" 'UI classification labels reach only frontend children' \
  "codex.md inheritance paragraph must limit UI classification labels to frontend children"

echo "refine-confirmation-gate.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
