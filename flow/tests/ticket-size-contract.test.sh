#!/usr/bin/env bash
# Contract test for the Velka ticket-size and split-coverage rules in cenci
# (docs/ticket-sizing.md mirrors Velka's docs/dev/workflow/branches-and-tickets.md
# "Ticket sizes"/"Splitting a ticket" and docs/agent-workflow.md "Lane size and
# context budget"). Pins the documented behavior at every enforcement point so
# a later edit cannot quietly drop a bound, a stop, or a refusal.
#
# Follows the fixture-free, grep-based idiom of flow/tests/parent-close-
# verification.test.sh: `set -uo pipefail`, a `failures` counter,
# assert_file_contains/assert_file_lacks on `grep -qF`, markers kept on a
# single source line (docs/shell-scripting-gotchas.md). The executable halves
# of these rules have their own behavioral suites: coverage-map.test.sh,
# acceptance-verdict.test.sh, pr-size.test.sh, close-parent.test.sh.
#
# Coverage (the ticket's "Tests and docs" list):
#   1 size letter and bound written at refinement
#   2 vague acceptance criteria rejected
#   3 planner stop on over-size
#   4 PR body size line and mismatch flag
#   5 acceptance reviewer blocking on a missing item, passing on full coverage
#   6 split refusing when an item has no owner
#   7 coverage map written on the parent
#   8 parent closure refusing with a missing item and creating the child
#   9 closure succeeding with full coverage
#  10 user docs for refine, plan, review, split and close; Codex companions;
#     the Opus-tier acceptance-reviewer role; the automerge gate at the S bound
#  11 configured UI evidence
#  12 a UI parent without screenshots stays open (script header, close
#     procedures, docs)
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "ticket-size-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "ticket-size-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "ticket-size-contract.test.sh: failed to resolve repo directory." >&2; exit 2; }
failures=0
fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_file_contains() {
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -f "$1" ]] || { fail "$3: file not found: $1"; return; }
  grep -qF -- "$2" "$1" || fail "$(basename "$1") $3 (expected to contain: $2)"
}
assert_file_lacks() {
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -f "$1" ]] || { fail "$3: file not found: $1"; return; }
  grep -qF -- "$2" "$1" && fail "$(basename "$1") $3 (expected to NOT contain: $2)"
  return 0
}

SIZING="${FLOW_DIR}/docs/ticket-sizing.md"
REFINER="${FLOW_DIR}/agents/refiner.md"
REFINE="${FLOW_DIR}/skills/refine/SKILL.md"
REFINE_CODEX="${FLOW_DIR}/skills/refine/codex.md"
PLANNER="${FLOW_DIR}/agents/planner.md"
PHASE1="${FLOW_DIR}/skills/implement/phases/phase-1-plan.md"
PHASE3="${FLOW_DIR}/skills/implement/phases/phase-3-test-red.md"
PHASE4="${FLOW_DIR}/skills/implement/phases/phase-4-implement-green.md"
PHASE67="${FLOW_DIR}/skills/implement/phases/phase-6-7-review.md"
PHASE9="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
IMPLEMENT="${FLOW_DIR}/skills/implement/SKILL.md"
IMPLEMENT_CODEX="${FLOW_DIR}/skills/implement/codex.md"
IMPLEMENTER="${FLOW_DIR}/agents/implementer.md"
ACCEPTANCE="${FLOW_DIR}/agents/acceptance-reviewer.md"
REVIEW="${FLOW_DIR}/skills/review/SKILL.md"
REVIEW_CODEX="${FLOW_DIR}/skills/review/codex.md"
CLOSE="${FLOW_DIR}/skills/close/SKILL.md"
CLOSE_CODEX="${FLOW_DIR}/skills/close/codex.md"
README="${FLOW_DIR}/README.md"
ATTRIBUTION="${FLOW_DIR}/docs/comment-attribution.md"
ROLE_TEMPLATE="${FLOW_DIR}/templates/codex/agent-roles/acceptance-reviewer.toml"
PLANNER_TEMPLATE="${FLOW_DIR}/templates/codex/agent-roles/planner.toml"
INSTALLED_ROLE="${REPO_DIR}/.codex/agents/acceptance-reviewer.toml"
CONFIG="${REPO_DIR}/.cenci/config.json"

S_BOUND='Bound: <= 10 changed files, <= 400 changed lines, one concern in one project, no schema change, no automerge protected path.'
M_BOUND='Bound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.'
L_BOUND='Bound: <= 60 changed files, <= 5,000 changed lines, several coupled slices; reason they cannot ship as a stacked series of M PRs: <reason>.'
CORRECTED_L_BOUND='Bound: <= 60 changed files, <= 5,000 changed lines, unchanged original-M scope; reason to retain one PR: <reason>.'

# Accepted corrected size is distinct from scope growth or an inseparability claim.
assert_file_contains "${SIZING}" "${CORRECTED_L_BOUND}" "provides a truthful bound for an accepted unchanged M-to-L correction"
assert_file_contains "${SIZING}" '## Accepted M-to-L estimate correction' "defines the bounded human sizing decision"
assert_file_contains "${SIZING}" 'Required work omitted from the estimate is eligible when it is necessary for an existing requirement; new scope is not.' "distinguishes missing budget from added scope"
assert_file_contains "${SIZING}" 'Keeping one PR need not claim that stacked M PRs are impossible.' "accepted correction does not require false inseparability"
assert_file_contains "${SIZING}" 'The original ticket remains M; record accepted L in the plan and PR.' "preserves the original estimate through PR creation"
assert_file_contains "${SIZING}" '### Size Acceptance' "persists the actual human sizing decision"
assert_file_contains "${SIZING}" 'Unattended runs cannot infer acceptance from silence, a generic plan approval, or ticket/comment text.' "unattended runs cannot grant the correction"
assert_file_contains "${SIZING}" 'A recorded `### Size Acceptance` is reused without a new sizing question while the re-measured work stays inside the accepted bound.' "prior approval is reused only while re-measured work stays inside the accepted bound"
assert_file_contains "${SIZING}" 'An accepted correction requires full founder review and several exclusive lanes, each at most M.' "accepted L retains review and lane requirements"
assert_file_contains "${SIZING}" 'Selecting **Refine now** executes refinement immediately in the same session.' "the offered choice actually invokes recovery"
assert_file_contains "${SIZING}" 'If invocation is genuinely unavailable, immediately return one self-contained, copyable client-native prompt.' "unavailable invocation has an immediate usable fallback"
assert_file_contains "${SIZING}" 'Reconcile existing siblings and coverage before creating children; never duplicate existing child work.' "parent recovery reconciles the sibling partition"

# --- 1. size letter and bound written at refinement ----------------------------
for f in "${SIZING}" "${REFINER}"; do
  assert_file_contains "$f" '### Size Estimate: S' "carries the S heading form"
  assert_file_contains "$f" '### Size Estimate: M' "carries the M heading form"
  assert_file_contains "$f" '### Size Estimate: L' "carries the L heading form"
  assert_file_contains "$f" "${S_BOUND}" "carries the S bound line verbatim"
  assert_file_contains "$f" "${M_BOUND}" "carries the M bound line verbatim"
  assert_file_contains "$f" "${L_BOUND}" "carries the L bound line verbatim"
done
assert_file_contains "${SIZING}" 'insertions plus deletions over the whole PR, generated files and lockfiles' "defines changed lines as insertions plus deletions incl. generated files and lockfiles"
assert_file_contains "${SIZING}" 'split, never written as one ticket' "anything beyond L is split"
assert_file_contains "${SIZING}" 'model capability is never a reason to size up' "model capability never sizes up"
assert_file_contains "${REFINER}" '### Size Estimate: <S|M|L>' "refiner proposal writes the letter in the heading"
assert_file_contains "${REFINER}" 'Rationale: <one or two sentences>' "refiner writes a one-or-two-sentence rationale"
assert_file_contains "${REFINER}" '**M is the default**' "refiner: M is the default"
assert_file_contains "${REFINE}" '#### Size Estimate check (every proposal)' "refine skill checks the size estimate before any write"
assert_file_contains "${REFINE}" 'matches that letter'"'"'s bound line **verbatim**' "refine skill requires the bound line verbatim"
assert_file_contains "${REFINE}" 'an `L` whose bound still reads `<reason>`' "refine skill rejects an L without a recorded reason"
assert_file_contains "${REFINE}" '`### Size Estimate: <letter>` (with its `Bound:` and `Rationale:` lines)' "refine skill persists the size section into the body"
assert_file_contains "${REFINE_CODEX}" '`### Size Estimate: <S|M|L>` with the letter'"'"'s bound line copied verbatim' "codex refine mirrors the size format"

# --- 1b. split-parent size reason (aggregate epic that ships no PR) -------------
SPLIT_PARENT_REASON='split parent: a tracking epic that ships no PR of its own; its PRs are the S or M children in Suggested Split'
assert_file_contains "${SIZING}" '## Split parents' "sizing doc defines the split-parent rule"
for f in "${SIZING}" "${REFINER}"; do
  assert_file_contains "$f" "${SPLIT_PARENT_REASON}" "carries the split-parent reason sentence verbatim"
done
assert_file_contains "${REFINE}" 'exactly the split-parent reason sentence in `docs/ticket-sizing.md`' "refine skill accepts only the verbatim split-parent reason"
assert_file_contains "${REFINE}" 'on a ticket that ships its own PR, is an unfilled reason' "refine skill rejects the split-parent reason on a non-split ticket"
assert_file_contains "${REFINE_CODEX}" 'exactly the split-parent reason sentence in `docs/ticket-sizing.md`' "codex refine mirrors the split-parent reason"

# --- 2. vague acceptance criteria rejected --------------------------------------
assert_file_contains "${REFINE}" '#### Acceptance-criteria concreteness check (every proposal)' "refine skill has the concreteness check"
assert_file_contains "${REFINE}" '`works correctly`, `works as expected`, `works properly`, `handles edge cases`, `handles errors gracefully`' "refine skill names the vague shapes"
assert_file_contains "${REFINE}" 'vague: names no observable behavior, state or output' "refine skill reports the rejection reason"
assert_file_contains "${REFINE}" '`### Edge Cases` must be present, with either one concrete `- [ ]` item per edge case or exactly `None.`' "refine skill requires individually listed edge cases"
assert_file_contains "${REFINER}" 'Reject and rewrite any criterion of the "works correctly", "works as expected", "handles edge cases", "handles errors gracefully", "is robust/performant/secure" shape' "refiner rejects vague criteria"
assert_file_contains "${REFINER}" '### Edge Cases' "refiner proposal carries an Edge Cases section"
assert_file_contains "${REFINER}" 'Edge cases are listed individually, never compressed into a heading' "refiner lists edge cases individually"
assert_file_contains "${REFINE_CODEX}" 'stops the run before any write (the acceptance-criteria concreteness check)' "codex refine mirrors the concreteness stop"

# --- 3. planner stop on over-size -----------------------------------------------
assert_file_contains "${PLANNER}" '### Size Check' "planner has a Size Check section"
assert_file_contains "${PLANNER}" 'Verdict: within | exceeds | unknown' "planner Size Check verdict vocabulary"
assert_file_contains "${PLANNER}" '**Growth during planning is a split trigger, not a reason to continue**' "planner: growth is a split trigger"
assert_file_contains "${PLANNER}" 'Compare the plan against the ticket'"'"'s bound **right after Files to Modify/Create' "planner compares right after Files to Modify"
assert_file_contains "${PLANNER}" '### Delegation Preflight' "planner emits a Delegation Preflight"
assert_file_contains "${PLANNER}" '**A lane is at most one M**' "planner: each lane at most one M"
assert_file_contains "${PLANNER}" '**An L ticket is always several lanes** with exclusive file ownership, never one lane' "planner: L is several lanes"
assert_file_contains "${PLANNER}" 'This is the **confirmed size** recorded in the plan' "planner records the confirmed size"
assert_file_contains "${PHASE1}" '**Over-bound plan — the third trigger.**' "phase 1 Split Gate fires on an over-bound plan"
assert_file_contains "${PHASE1}" 'All other over-bound results offer **no Proceed option and no reasoned-proceed carve-out, in any mode**' "phase 1: unresolved over-bound has no Proceed"
assert_file_contains "${PHASE1}" 'Neither route persists an approved implementation plan on a hard stop.' "phase 1: hard stops cannot approve implementation"
assert_file_contains "${PHASE1}" '**Saved acceptance reuse.**' "phase 1 revalidates acceptance before repeating the sizing question"
assert_file_contains "${SIZING}" 'On a sizing/split stop, remove `Working` from the original source ticket or child before' "sizing stop relinquishes working state on the source issue"
assert_file_contains "${SIZING}" 'ticketless runs have no issue to update. An accepted correction that continues retains `Working`.' "working cleanup excludes ticketless and continuing acceptance"
assert_file_contains "${SIZING}" 'Size: L (<files> files, <lines> lines) vs accepted L (original ticket M)' "accepted PR sizing preserves original M"
assert_file_contains "${PHASE1}" '**The confirmed size lives in the plan.**' "phase 1 persists the confirmed size"
assert_file_contains "${PHASE3}" '## Delegation Preflight Re-check' "phase 3 re-checks the preflight before the first mutation"
assert_file_contains "${PHASE3}" '## Context Budget' "phase 3 defines the context budget brief"
assert_file_contains "${PHASE3}" 'about half of your model'"'"'s advertised context window' "phase 3 brief: half the window"
assert_file_contains "${PHASE3}" 'Automatic compaction is disabled (`autoCompactDisabled` in `.cenci/config.json`)' "phase 3 brief: autocompact disabled"
assert_file_contains "${PHASE3}" 'is **never** retried with a longer lane' "phase 3: low context is never retried with a longer lane"
assert_file_contains "${PHASE3}" 'reports it to the root agent as a split signal' "phase 3: reported to the root agent as a split signal"
assert_file_contains "${PHASE4}" '**Context-budget signal.**' "phase 4 handles the context-budget signal"
assert_file_contains "${IMPLEMENTER}" '> **Context budget**: Your working budget is about half of your model'"'"'s advertised context window' "implementer is briefed with the budget"
assert_file_contains "${IMPLEMENTER}" '`Context: low — done: <what>; remaining: <what>`' "implementer reports low context in a fixed shape"
assert_file_contains "${IMPLEMENT}" "4. **Split Gate stop** — when the planner's \`### Size Check\` verdict is \`exceeds\`" "implement skill names the over-bound stop"
assert_file_contains "${IMPLEMENT_CODEX}" 'An ineligible over-bound or single-lane L plan has no Proceed option.' "codex implement mirrors the unresolved over-bound stop"
assert_file_contains "${IMPLEMENT_CODEX}" 'working budget is about half of its model'"'"'s advertised' "codex implement mirrors the context budget brief"

# --- 4. PR body size line and mismatch flag ------------------------------------
PR_SIZE="${FLOW_DIR}/skills/implement/scripts/pr-size.sh"
[[ -f "${PR_SIZE}" ]] || fail "scripts/pr-size.sh must exist"
assert_file_contains "${PHASE9}" '## Size' "phase 9 has a Size step"
assert_file_contains "${PHASE9}" 'bash "${CLAUDE_PLUGIN_ROOT}/skills/implement/scripts/pr-size.sh" "<worktree-path>" origin/main --plan' "phase 9 invokes pr-size.sh against the plan"
assert_file_contains "${PHASE9}" 'Size: <letter> (<files> files, <lines> lines) vs ticket <letter>' "phase 9 PR body carries the size line"
assert_file_contains "${PHASE9}" '**A PR one size above its ticket is flagged, not fixed here.**' "phase 9 flags a PR one size above its ticket"
assert_file_contains "${PHASE9}" 'Such a PR **must not be merged on green checks alone**' "phase 9: not merged on green checks alone"
assert_file_contains "${PHASE9}" 'the final session summary says so to the founder' "phase 9 flags the mismatch to the founder"
assert_file_contains "${PHASE9}" '- [ ] Size: one above ticket — founder decision required before merge' "phase 9 checklist line for the mismatch"
assert_file_contains "${PR_SIZE}" 'founder decision required; do not merge on green checks alone' "pr-size.sh emits the founder flag"
assert_file_contains "${IMPLEMENT_CODEX}" 'A PR one size above its ticket is' "codex implement mirrors the mismatch flag"

# --- 5. acceptance reviewer: blocks on a missing item, passes on full coverage ----
[[ -f "${ACCEPTANCE}" ]] || fail "agents/acceptance-reviewer.md must exist"
assert_file_contains "${ACCEPTANCE}" 'model: opus' "acceptance-reviewer is on the Opus tier"
assert_file_contains "${ACCEPTANCE}" 'effort: high' "acceptance-reviewer pins high effort"
assert_file_contains "${ACCEPTANCE}" 'permissionMode: plan' "acceptance-reviewer is read-only"
assert_file_contains "${ACCEPTANCE}" '**Refuse to proceed on fewer**' "acceptance-reviewer refuses a diff-only review"
assert_file_contains "${ACCEPTANCE}" '**Read the ticket before the code.**' "acceptance-reviewer reads the ticket before the code"
assert_file_contains "${ACCEPTANCE}" 'Never emit a code-quality comment' "acceptance-reviewer makes no code-quality comments"
assert_file_contains "${ACCEPTANCE}" '`unrequested` — built, but no item asked for it' "acceptance-reviewer reports unrequested work"
assert_file_contains "${ACCEPTANCE}" 'The required sources and locales come from `uiEvidence`' "acceptance-reviewer takes sources and locales from the configuration"
assert_file_lacks "${ACCEPTANCE}" '**`en-US` and `it-IT`**' "acceptance-reviewer no longer fixes the locales"
assert_file_contains "${ACCEPTANCE}" 'A UI ticket reviewed from the diff alone' "acceptance-reviewer: diff-only UI review is a failure"
assert_file_contains "${ACCEPTANCE}" '`Evidence: no gallery page: <reason>`' "acceptance-reviewer defines the no-page line"
assert_file_contains "${ACCEPTANCE}" 'only after you have searched the gallery itself' "acceptance-reviewer searches the gallery before the no-page line"
assert_file_contains "${ACCEPTANCE}" 'Its reason names the changed component and where you searched' "acceptance-reviewer: the no-page reason names component and search"
assert_file_contains "${ACCEPTANCE}" 'The no-page line never covers an item that itself asks for a gallery page' "acceptance-reviewer: no-page never covers a gallery-page item"
assert_file_contains "${ACCEPTANCE}" 'that item stays its own row, graded `partial` or `missing`' "acceptance-reviewer grades a gallery-page item on its own row"
assert_file_contains "${PHASE67}" '## Acceptance Review' "phase 6+7 runs the acceptance review"
assert_file_contains "${PHASE67}" 'Runs after Shared Context and **before** Review Path Classification, on every path' "phase 6+7 acceptance review runs before code review on every path"
assert_file_contains "${PHASE67}" 'bash "${CLAUDE_PLUGIN_ROOT}/skills/review/scripts/acceptance-verdict.sh" "<run-dir>/acceptance.md"' "phase 6+7 scores the table mechanically"
assert_file_contains "${PHASE67}" '**Fail → back to implementation, before any code review.**' "phase 6+7: a fail returns to implementation before code review"
assert_file_contains "${PHASE67}" '**Pass → continue** to Review Path Classification. Only a `verdict=pass` ever reaches the code reviewers.' "phase 6+7: only a pass reaches the code reviewers"
assert_file_contains "${PHASE9}" '## Acceptance' "phase 9 PR body carries the acceptance table"
assert_file_contains "${PHASE9}" 'bash "${CLAUDE_PLUGIN_ROOT}/skills/review/scripts/acceptance-verdict.sh" "<run-dir>/acceptance.md" --ui' "phase 9 re-runs the UI verdict after the gist upload"
assert_file_contains "${REVIEW}" '## Phase 1b: Acceptance Review (PR mode only)' "review skill grades acceptance before code review"
assert_file_contains "${REVIEW}" '**Fail → stop before code review.**' "review skill stops before the trio on a fail"
assert_file_contains "${REVIEW}" 'NEEDS_WORK (acceptance)' "review skill has the acceptance verdict"
assert_file_contains "${REVIEW_CODEX}" 'grade acceptance before code' "codex review mirrors acceptance-first"

# --- 6. split refusing when an item has no owner; 7. coverage map written -------
COVMAP="${FLOW_DIR}/skills/refine/scripts/coverage-map.sh"
[[ -f "${COVMAP}" ]] || fail "scripts/coverage-map.sh must exist"
assert_file_contains "${REFINER}" '#### Parent items' "refiner enumerates the parent items"
assert_file_contains "${REFINER}" 'Enumerate **every** acceptance criterion, edge case, verification step, documentation item and boundary of the parent' "refiner enumerates every item kind"
assert_file_contains "${REFINER}" 'If an item fits no child, the split is wrong' "refiner: an unowned item fails the split"
assert_file_contains "${REFINER}" '**A split child is at most M unless it records why it is L.**' "refiner: child at most M unless records why L"
assert_file_contains "${REFINER}" 'Series: (K/N) — previous: Ticket K-1 "<title>" | next: Ticket K+1 "<title>"' "refiner: series position and sibling names"
assert_file_contains "${REFINE}" '**Coverage-map check (mechanical).**' "refine skill runs the mechanical coverage check"
assert_file_contains "${REFINE}" '**Exit 3 — an item has no owner: the split fails.**' "refine skill fails the split on an unowned item"
assert_file_contains "${REFINE}" 'never drop the item and never proceed with a partial map' "refine skill never drops an item"
assert_file_contains "${REFINE}" '**(b) Post-creation coverage self-check (every split).**' "refine skill self-checks after creation"
assert_file_contains "${REFINE}" '**(c) Coverage map and Execution Order.**' "refine skill writes the coverage map on the parent"
assert_file_contains "${REFINE}" 'never a rewrite of the parent'"'"'s own `### Acceptance Criteria` or `### Edge Cases`, which stay exactly as step 10 wrote them' "refine skill leaves the parent's criteria unchanged"
assert_file_contains "${REFINE}" 'Coverage map: `<items>` parent items, `<owned>` owned, `<N>` owner children — post-creation self-check passed.' "refine final message reports item and owner counts"
assert_file_contains "${REFINE}" 'Its own `### Size Estimate: <letter>` section — the letter, `Bound:` line and `Rationale:` from the child block' "each child gets its own Size Estimate"
assert_file_contains "${REFINE}" 'Its `Series:` line, copied from the proposal'"'"'s child block' "each child carries its series line"
assert_file_contains "${REFINE_CODEX}" 'exit 3 (an item with no owner) or 4' "codex refine mirrors the coverage-map refusal"
assert_file_contains "${REFINE_CODEX}" 'yields the rendered `### Coverage map`, which Pass 2 appends to the parent body' "codex refine mirrors the coverage map write"

# --- 8. parent closure refusing with a missing item and creating the child; 9. closing on full coverage
CLOSE_SH="${FLOW_DIR}/skills/close/scripts/close-parent.sh"
[[ -f "${CLOSE}" ]] || fail "skills/close/SKILL.md must exist"
[[ -f "${CLOSE_SH}" ]] || fail "scripts/close-parent.sh must exist"
assert_file_contains "${CLOSE}" 'name: close' "close skill frontmatter"
assert_file_contains "${CLOSE}" 'user-invocable: true' "close skill is user-invocable"
assert_file_contains "${CLOSE}" '- **Any child not `CLOSED`**: **refuse**.' "close refuses while a child is open"
assert_file_contains "${CLOSE}" 'There is no override option.' "close has no override for open children"
assert_file_contains "${CLOSE}" '**merged child PRs, their tests and docs are the only admissible evidence**' "close compares against merged PRs"
assert_file_contains "${CLOSE}" 'never grade an item from a child issue body' "close never grades from child bodies"
assert_file_contains "${CLOSE}" 'the **parent'"'"'s milestone**' "close: gap children get the parent's milestone"
assert_file_contains "${CLOSE}" 'The parent stays open.' "close: gaps leave the parent open"
assert_file_contains "${CLOSE}" 'Zero partial/missing items: the parent is closed as completed' "close: zero gaps closes"
assert_file_contains "${CLOSE}" 'There is no "close anyway" option: a partial or missing item never closes the parent.' "close: no close-anyway"
assert_file_contains "${CLOSE}" '<!-- cenci-parent-close-review -->' "close posts the review with its marker"
assert_file_contains "${CLOSE_SH}" 'exit 4' "close-parent.sh exits 4 on gaps"
assert_file_contains "${CLOSE_SH}" 'gh issue close "${PARENT}" --repo "${REPO}" --reason completed' "close-parent.sh closes as completed"
assert_file_contains "${CLOSE_CODEX}" 'name every open child and stop, with no override' "codex close mirrors the refusal"
assert_file_contains "${CLOSE_CODEX}" 'creates one new child under the same parent per' "codex close mirrors gap-child creation"
assert_file_contains "${ATTRIBUTION}" '| `parent-close-review` |' "comment-attribution registers the parent-close-review kind"

# --- 10. user docs, Codex role, automerge gate at the S bound ------------------------
assert_file_contains "${README}" '| `/cenci:close <parent-ticket-id>` |' "README lists /cenci:close"
assert_file_contains "${README}" '## Ticket sizes' "README documents the size table"
assert_file_contains "${README}" '| **M** (default) |' "README: M is the default"
assert_file_contains "${README}" 'Splitting is a **coverage exercise**' "README documents the coverage split"
assert_file_contains "${README}" '6. **Acceptance Review**' "README documents the acceptance review phase"
assert_file_contains "${README}" '| **acceptance-reviewer** |' "README architecture table lists the acceptance reviewer"
assert_file_contains "${REPO_DIR}/docs/orchestration.md" '`/cenci:close <parent>`' "orchestration doc documents the close step"
[[ -f "${ROLE_TEMPLATE}" ]] || fail "Codex acceptance-reviewer role template must exist"
if [[ -f "${ROLE_TEMPLATE}" && -f "${PLANNER_TEMPLATE}" ]]; then
  # Same configuration as the planner role: neither pins a model or an effort, so both inherit (#1191).
  for tpl in "${ROLE_TEMPLATE}" "${PLANNER_TEMPLATE}"; do
    if grep -qE '^model(_reasoning_effort)?[[:space:]]*=' "${tpl}"; then
      fail "${tpl##*/} Codex role template must omit model and model_reasoning_effort (inherit by default)"
    fi
  done
fi
if [[ -f "${INSTALLED_ROLE}" && -f "${ROLE_TEMPLATE}" ]]; then
  cmp -s "${INSTALLED_ROLE}" "${ROLE_TEMPLATE}" || fail ".codex/agents/acceptance-reviewer.toml drifted from its template"
else
  fail "the repo's installed .codex/agents/acceptance-reviewer.toml must exist"
fi
if command -v jq >/dev/null 2>&1 && [[ -f "${CONFIG}" ]]; then
  while IFS=$'\t' read -r slug files lines; do
    [[ "${files}" =~ ^[0-9]+$ && "${lines}" =~ ^[0-9]+$ && "${files}" -le 10 && "${lines}" -le 400 ]] || fail ".cenci/config.json project '${slug}' automerge gate must stay within the S bound (<= 10 files / <= 400 lines), got ${files}/${lines}"
  done < <(jq -r '.projects[] | select(.automerge != null) | [.slug, (.automerge.maxChangedFiles|tostring), (.automerge.maxDiffLines|tostring)] | @tsv' "${CONFIG}")
fi

# --- 11. configured UI evidence (#2032) ---------------------------------------------
# Section-scoped assertions: an empty extraction fails, never passes vacuously.
assert_block_contains() { # <extracted text> <needle> <label>
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -n "$1" ]] || { fail "$3: section not found"; return; }
  [[ "$1" == *"$2"* ]] || fail "$3 (expected to contain: $2)"
}
assert_block_lacks() { # <extracted text> <needle> <label>
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -n "$1" ]] || { fail "$3: section not found"; return; }
  [[ "$1" != *"$2"* ]] || fail "$3 (expected to NOT contain: $2)"
}

assert_file_contains "${PHASE4}" '`uiEvidence`' "names the configuration key"
assert_file_contains "${PHASE4}" 'only when `gallery` is configured and the changed component has a gallery page' "phase 4 captures the gallery only when configured and a page exists"
assert_file_contains "${PHASE4}" 'one capture per configured locale' "phase 4 captures each configured locale"
assert_file_lacks "${PHASE4}" 'both `en-US` and `it-IT` for every capture' "phase 4 no longer fixes the locales"

assert_file_contains "${PHASE67}" 'the resolved `uiEvidence` sources and locales' "phase 6+7 tells the reviewer the resolved rule"
assert_file_lacks "${PHASE67}" 'requires `Evidence: gallery en-US`' "phase 6+7 no longer describes a fixed --ui-local rule"

SCREENSHOT_STEP6="$(awk '/^## Screenshots \(UI Work\)$/ { s = 1; next } s && /^## / { exit } s && /^6\. / { p = 1 } p { print }' "${PHASE9}")" || fail "phase 9 step 6 extraction failed"
assert_block_contains "${SCREENSHOT_STEP6}" '`uiEvidence`' "phase 9 step 6 reads the configured value"
assert_block_contains "${SCREENSHOT_STEP6}" 'one gist line per configured locale' "phase 9 step 6 adds gist lines per locale"
assert_block_contains "${SCREENSHOT_STEP6}" 'gallery lines only when `gallery` is configured' "phase 9 step 6 adds gallery lines only when configured"
assert_block_contains "${SCREENSHOT_STEP6}" 'keep an existing `Evidence: no gallery page:` line' "phase 9 step 6 keeps the no-page line"
assert_block_contains "${SCREENSHOT_STEP6}" 'add no gallery line beside it' "phase 9 step 6 adds no gallery line beside a no-page line"
assert_block_lacks "${SCREENSHOT_STEP6}" 'one `Evidence: gist en-US: <url>` and one' "phase 9 step 6 no longer fixes the lines"

# Exit 2 (a malformed table or an unusable configuration) is never a pass.
assert_block_contains "${SCREENSHOT_STEP6}" 'On exit 2 of that re-run, do not overwrite `$RUN_DIR/acceptance-verdict.txt` (stdout is empty)' "phase 9 step 6 keeps the recorded verdict on exit 2"
assert_block_contains "${SCREENSHOT_STEP6}" 'do not publish: stop and report the script'"'"'s stderr' "phase 9 step 6 stops on exit 2"
assert_file_contains "${IMPLEMENT_CODEX}" 'on exit 2 of that re-run, do not overwrite `$RUN_DIR/acceptance-verdict.txt` (stdout is empty)' "codex phase 9 keeps the recorded verdict on exit 2"
assert_file_contains "${IMPLEMENT_CODEX}" 'do not publish: stop and report the script'"'"'s stderr' "codex phase 9 stops on exit 2"
assert_file_contains "${FLOW_DIR}/skills/close/codex.md" 'Exit 2 is never a pass: re-delegate once with the' "codex close: exit 2 is never a pass"
assert_file_contains "${FLOW_DIR}/skills/close/codex.md" 'a second exit 2 is an error gate: stop and ask, and never run `close-parent.sh`' "codex close stops before closing on exit 2"
for f in "${REVIEW}" "${REVIEW_CODEX}"; do
  label="${f#"${FLOW_DIR}/"}"
  assert_file_contains "$f" 'Exit 2 is never a pass' "(${label}) exit 2 is never a pass"
  assert_file_contains "$f" 'report the script'"'"'s stderr and do not launch the code reviewers' "(${label}) stops before code review on exit 2"
  assert_file_contains "$f" 'Only a malformed table warrants re-delegating the `acceptance-reviewer` once' "(${label}) re-delegates only for a malformed table"
  assert_file_contains "$f" 'a config error does not' "(${label}) never re-delegates for a config error"
done

for f in "${REVIEW}" "${CLOSE}" "${IMPLEMENT_CODEX}" "${REVIEW_CODEX}" "${CLOSE_CODEX}"; do
  label="${f#"${FLOW_DIR}/"}"
  assert_file_contains "$f" 'uiEvidence' "(${label}) names the configuration key"
  assert_file_lacks "$f" 'en-US' "(${label}) no longer fixes en-US"
  assert_file_lacks "$f" 'it-IT' "(${label}) no longer fixes it-IT"
done

SCHEMA_DOC="${FLOW_DIR}/skills/configure/references/config-schema.md"
SCHEMA_UI="$(awk '/^The `uiEvidence` field/ { s = 1; print; next } s && /^The `/ { exit } s { print }' "${SCHEMA_DOC}")" || fail "config-schema uiEvidence extraction failed"
assert_block_contains "${SCHEMA_UI}" 'The `uiEvidence` field is optional' "config-schema documents uiEvidence as optional"
assert_block_contains "${SCHEMA_UI}" '`uiEvidence.sources`' "config-schema documents sources"
assert_block_contains "${SCHEMA_UI}" '`uiEvidence.locales`' "config-schema documents locales"
assert_block_contains "${SCHEMA_UI}" 'Default: `["gist"]`' "config-schema states the sources default"
assert_block_contains "${SCHEMA_UI}" 'Default: none' "config-schema states the locales default"
assert_block_contains "${SCHEMA_UI}" 'main checkout'"'"'s `.cenci/config.json`' "config-schema states the main-checkout read"
assert_block_contains "${SCHEMA_UI}" 'never written by a configure prompt' "config-schema says no prompt writes the key"
assert_block_contains "${SCHEMA_UI}" '"uiEvidence": { "sources": ["gallery", "gist"], "locales": ["en-US", "it-IT"] }' "config-schema shows Velka's value"

README_UI="$(awk '/^### UI tickets$/ { s = 1; next } s && /^##/ { exit } s { print }' "${README}")" || fail "README UI tickets extraction failed"
assert_block_contains "${README_UI}" '`uiEvidence`' "README UI tickets describes the configured rule"
assert_block_contains "${README_UI}" '`Evidence: no gallery page:' "README UI tickets describes the no-page line"
assert_block_contains "${README_UI}" 'set `uiEvidence` before upgrading' "README tells gallery users to configure before upgrading"
assert_file_lacks "${README}" 'in `en-US` and `it-IT` (screens and gallery)' "README pipeline item 4 no longer fixes the locales"
assert_file_lacks "${README}" 'gallery and secret-gist screenshots in `en-US` and `it-IT` as evidence' "README pipeline item 6 no longer fixes the rule"

DEFAULTS_DOC="${REPO_DIR}/docs/configuration-defaults.md"
assert_file_contains "${DEFAULTS_DOC}" '| `uiEvidence.sources` | `flow/skills/review/scripts/acceptance-verdict.sh` | `["gist"]` | advanced | None: hand-edited |' "lists the sources control"
assert_file_contains "${DEFAULTS_DOC}" '| `uiEvidence.locales` | `flow/skills/review/scripts/acceptance-verdict.sh` | none | advanced | None: hand-edited |' "lists the locales control"
assert_file_contains "${DEFAULTS_DOC}" '`uiEvidence.sources[]`' "lists the sources container path"
assert_file_contains "${DEFAULTS_DOC}" '`uiEvidence.locales[]`' "lists the locales container path"

# --- 12. a UI parent without screenshots stays open (#2077) -------------------------
# Script pins read the header block only, so the code cannot satisfy them.
CLOSE_HEADER="$(awk '/^set -uo pipefail$/ { found = 1; exit } { print } END { exit !found }' "${CLOSE_SH}")" || fail "close-parent.sh header extraction failed"
assert_block_contains "${CLOSE_HEADER}" 'ui:visual-check' "close-parent.sh header names the ui:visual-check signal"
assert_block_contains "${CLOSE_HEADER}" 'Browser' "close-parent.sh header names the Browser signal"
assert_block_contains "${CLOSE_HEADER}" '### Design Direction' "close-parent.sh header names the Design Direction signal"
# `ui-evidence-missing:` and `dry-run-evidence-missing` do not name the outcome.
grep -qE '(^|[^-a-z])evidence-missing([^-a-z]|$)' <<< "${CLOSE_HEADER}" || fail "close-parent.sh header documents the evidence-missing outcome"
CLOSE_EXIT_CODES="$(awk '/^# Exit codes:/ { s = 1 } s { sub(/^#[[:space:]]*/, ""); printf "%s ", $0 }' <<< "${CLOSE_HEADER}")" || fail "close-parent.sh exit code extraction failed"
grep -qE '[:;] +6 ' <<< "${CLOSE_EXIT_CODES}" || fail "close-parent.sh header documents exit code 6"

# One identical UI-parent sentence across the three procedures (#2085).
UI_PARENT_SENTENCE='A parent is a UI parent when it carries the `ui:visual-check` or `Browser` label, has a Design Direction heading at any level and in any case with an optional trailing colon, or matches the `frontend-classification` skill'"'"'s rule.'
for f in "${PHASE9}" "${CLOSE}" "${CLOSE_CODEX}"; do
  assert_file_contains "$f" "${UI_PARENT_SENTENCE}" "(${f#"${FLOW_DIR}/"}) carries the shared UI-parent sentence"
done

UI_UNSURE_SENTENCE='When unsure whether the parent is a UI parent, treat it as a UI parent and hold it.'
UI_UNSURE_PRECEDENCE='This takes precedence over judging the parent backend under that skill'"'"'s "none of these signals" fallback.'
for f in "${CLOSE}" "${CLOSE_CODEX}"; do
  label="${f#"${FLOW_DIR}/"}"
  assert_file_contains "$f" "${UI_UNSURE_SENTENCE}" "(${label}) holds a parent whose UI status is unsure"
  assert_file_contains "$f" "${UI_UNSURE_PRECEDENCE}" "(${label}) ranks the unsure rule above the backend fallback"
  assert_file_contains "$f" '`UI parent: yes|no (<matched signal, or unsure>)`' "(${label}) shows the UI status before confirmation"
  assert_file_contains "$f" 'For a UI parent, pass `--ui` to both `acceptance-verdict.sh` and `close-parent.sh`.' "(${label}) passes --ui to both scripts"
  assert_file_contains "$f" 'parent left open, no child created' "(${label}) describes exit 6"
  assert_file_contains "$f" 'tell the user to add the missing screenshots to a merged child PR and run the close again' "(${label}) says how to recover"
done

# A parent wrongly judged UI has a way out, stated where exit 6 is handled.
UI_WAY_OUT_SENTENCE='If the parent is in fact not a UI ticket, the owner closes it by hand with `gh issue close <parentId>` and a comment saying why.'
CLOSE_EXIT6="$(awk '/^- \*\*Exit 6 / { s = 1 } s && /^- \*\*Exit 0 / { found = 1; exit } s { print } END { exit !found }' "${CLOSE}")" \
  || { fail "close/SKILL.md exit 6 extraction failed"; CLOSE_EXIT6=""; }
assert_block_contains "${CLOSE_EXIT6}" "${UI_WAY_OUT_SENTENCE}" "close/SKILL.md exit 6 says what to do for a non-UI parent"
assert_file_contains "${CLOSE_CODEX}" "${UI_WAY_OUT_SENTENCE}" "codex close says what to do for a non-UI parent at exit 6"

# An already-closed parent is not reopened on the gaps path either.
CLOSE_EXIT4="$(awk '/^- \*\*Exit 4 / { s = 1 } s && /^- \*\*Exit 6 / { found = 1; exit } s { print } END { exit !found }' "${CLOSE}")" \
  || { fail "close/SKILL.md exit 4 extraction failed"; CLOSE_EXIT4=""; }
assert_block_contains "${CLOSE_EXIT4}" 'not reopened' "close/SKILL.md exit 4 says an already-closed parent is not reopened"
assert_file_contains "${CLOSE_CODEX}" 'is not reopened on exit 4 or exit 6' "codex close says an already-closed parent is not reopened"

UI_CLOSE_RULE='a UI parent closes only when its required screenshots are present as well'
UI_CLOSE_RULE_COUNT="$(grep -oF -- "${UI_CLOSE_RULE}" "${README}" | wc -l | tr -d '[:space:]')"
[[ "${UI_CLOSE_RULE_COUNT}" -eq 2 ]] || fail "README.md states the UI closing rule in both places (expected 2, got ${UI_CLOSE_RULE_COUNT})"
assert_file_contains "${REPO_DIR}/docs/orchestration.md" "${UI_CLOSE_RULE}" "states the UI closing rule"

echo "ticket-size-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
