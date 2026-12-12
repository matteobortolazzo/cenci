#!/usr/bin/env bash
# Contract test for ticket #1631 — a dispatched lean Claude planning session asks
# its stop question in the pane when `CENCI_STOP_QUESTIONS=pane` (#1630 plumbs
# the variable; this ticket is the skill-side consumer).
#
# Covers the skill procedure only (P3, P4, P5, P6, P11, P13, P14, P15, P20, P25,
# P26 as the ticket numbers them); the user guide and the comment registry pins
# live in attended-autonomy-contract.test.sh and lean-planning-contract.test.sh.
# Covered files:
#   - flow/skills/implement/phases/phase-1-plan.md (Step D, `## Pane Stop
#     Question`, the routing sentences, the Entry carve-out, the `## New Plan`
#     exception, the Plan-only handoff note, the Hard-Stop Inventory rows and
#     the restatement sites that count the escalating sections)
#   - flow/skills/implement/SKILL.md and flow/skills/implement/codex.md
#   - flow/skills/implement/phases/phase-9-pr.md (the `## Notes` line)
#
# Idiom: flow/tests/attended-autonomy-contract.test.sh and
# flow/tests/dispatch-resume-contract.test.sh — pinned exact authored substrings
# (never derived from the doc under test), fence-aware section extractors,
# whitespace-normalized matching for prose that may be line-wrapped, paired
# non-vacuous absence checks, and pure `check_*` functions that print one
# problem per line so the same check can be re-run on a deliberately broken
# in-memory copy (flow/docs/shell-scripting-gotchas.md: no fail() inside $(...),
# every extractor pure, occurrence counts via `grep -oF | wc -l`). Every pinned
# literal is table-driven, and the table is replayed once per entry with that
# literal removed from the doc: a pin that still passes on its own removal is a
# vacuous pin and fails the run.
#
# Every checker ends with a completion sentinel (SENTINEL) that report_problems
# and require_problems both demand, so a checker that crashed or returned early
# can never read as clean. Every mutation control names the message it expects:
# a control that reports some other problem proves nothing about its own pin.
#
# Auto-discovered by scripts/run-checks.sh's `*.test.sh` glob (P20).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "pane-question-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "pane-question-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

read_doc_raw() {
  local _relpath="$1"
  cat "${FLOW_DIR}/${_relpath}" 2>/dev/null
}

# require_doc <result-var> <flow-relative-path>; must NOT be invoked via $(...).
require_doc() {
  local -n _result="$1"
  local _relpath="$2" _content
  if ! _content="$(read_doc_raw "${_relpath}")"; then
    fail "${_relpath}: doc not found/unreadable: ${FLOW_DIR}/${_relpath}"
    _result=""
    return 1
  fi
  _result="${_content}"
}

normalize_ws() {
  printf '%s' "$1" | tr -s '[:space:]' ' '
}

# normalize_into <result-var> <content> — whitespace-normalized copy in a
# variable. Must NOT be invoked via $(...); the one `tr` fork is flat in the
# content size, where a pure-bash squeeze loop is quadratic on a whole doc.
normalize_into() {
  local -n _norm_out="$1"
  _norm_out="$(normalize_ws "$2")"
}

# has_ws <content> <needle> — pure: 0 when the whitespace-normalized content
# contains the needle. An empty needle never matches (no vacuous pass).
has_ws() {
  local needle="$2" norm
  [[ -n "${needle}" ]] || return 1
  norm="$(normalize_ws "$1")"
  [[ "${norm}" == *"${needle}"* ]]
}

# assert_contains_ws <content> <needle> <label>
assert_contains_ws() {
  [[ -n "$2" ]] || { fail "$3: empty required pattern (test bug)"; return; }
  has_ws "$1" "$2" || fail "$3: required text missing (whitespace-normalized): [$2]"
}

# extract_h2_section <content> <exact-heading-line> — fence-aware, bounded by the
# next real `## ` heading. Pure.
extract_h2_section() {
  awk -v heading="$2" '
    $0 == heading && !on { on=1; print; next }
    /^```/ { infence = !infence; if (on) print; next }
    on && !infence && /^## / { exit }
    on { print }
  ' <<<"$1"
}

# extract_h3_block <content> <exact-heading-line> <exact-next-heading-line> — the
# lines from the first heading through the line before the second one. Pure.
extract_h3_block() {
  awk -v from="$2" -v to="$3" '
    $0 == from && !on { on=1; print; next }
    on && $0 == to { exit }
    on { print }
  ' <<<"$1"
}

# extract_bullet <content> <bullet-prefix> — the one top-level `- ` bullet whose
# text starts with the prefix, up to the next top-level bullet or heading. Pure.
extract_bullet() {
  awk -v prefix="$2" '
    index($0, prefix) == 1 { on=1; print; next }
    on && /^- / { exit }
    on && /^#/ { exit }
    on { print }
  ' <<<"$1"
}

# extract_steps <section> — from the `0. ` item to the end of the section. Pure.
extract_steps() {
  awk '
    /^[ \t]*```/ { infence = !infence }
    !infence && /^0\. / { on=1 }
    on { print }
  ' <<<"$1"
}

# offset_of <content> <needle> — prints the byte offset of the first occurrence,
# or -1. Pure.
offset_of() {
  local content="$1" needle="$2" head
  [[ -n "${needle}" ]] || { printf '%s' -1; return 0; }
  if [[ "${content}" != *"${needle}"* ]]; then
    printf '%s' -1
    return 0
  fi
  head="${content%%"${needle}"*}"
  printf '%s' "${#head}"
}

# count_occurrences <content> <needle> — occurrences, never lines (gotchas #4).
count_occurrences() {
  printf '%s' "$1" | grep -oF -- "$2" | wc -l | tr -d '[:space:]'
}

# split_steps <steps-text> <array-name> — fills the named array with one entry
# per column-0 numbered step (fence-aware), each ending at the next numbered
# item or at the section's closing `**Recovery and idempotency.**` paragraph.
# Pure and fork-free: a numbered line inside a (possibly indented) code fence
# never ends or starts a step. Must NOT be invoked via $(...).
split_steps() {
  local -n _chunks="$2"
  local line infence=0 on=0 n=-1 fence_re num_re
  fence_re='^[[:space:]]*```'
  num_re='^[0-9]+\. '
  _chunks=()
  while IFS= read -r line; do
    if [[ "${line}" =~ ${fence_re} ]]; then
      infence=$((1 - infence))
      if (( on )); then _chunks[n]+="${line}"$'\n'; fi
      continue
    fi
    if (( ! infence )); then
      if [[ "${line}" =~ ${num_re} ]]; then
        n=$((n + 1))
        on=1
        _chunks[n]="${line}"$'\n'
        continue
      fi
      if [[ "${line}" == '**Recovery and idempotency.'* ]]; then
        on=0
      fi
    fi
    if (( on )); then _chunks[n]+="${line}"$'\n'; fi
  done <<<"$1"
}

# --- completion sentinel and the two result consumers -------------------------
SENTINEL='::check-complete::'

# report_problems <label> <checker-output> — fails once per problem line, and
# fails when the checker's completion sentinel is missing.
report_problems() {
  local label="$1" problems="$2" line complete=0
  while IFS= read -r line; do
    [[ -n "${line}" ]] || continue
    if [[ "${line}" == "${SENTINEL}" ]]; then
      complete=1
      continue
    fi
    fail "${label}: ${line}"
  done <<<"${problems}"
  (( complete )) || fail "${label}: the checker did not complete (no completion sentinel; a crashed checker must not read as clean)"
}

# require_problems <control-label> <expected-message-substring> <checker-output on
# a mutated copy> — the control passes only when the checker completed AND
# reported the message that mutation exists to provoke.
require_problems() {
  local label="$1" expected="$2" problems="$3" line complete=0 body=""
  if [[ -z "${expected}" ]]; then
    fail "non-vacuity control '${label}': empty expected message (test bug)"
    return
  fi
  while IFS= read -r line; do
    [[ -n "${line}" ]] || continue
    if [[ "${line}" == "${SENTINEL}" ]]; then
      complete=1
      continue
    fi
    body+="${line}"$'\n'
  done <<<"${problems}"
  if (( ! complete )); then
    fail "non-vacuity control '${label}': the checker did not complete on the broken copy (no completion sentinel)"
    return
  fi
  if [[ -z "${body}" ]]; then
    fail "non-vacuity control '${label}': the check passed on a deliberately broken copy (the check is vacuous)"
    return
  fi
  if [[ "${body}" != *"${expected}"* ]]; then
    fail "non-vacuity control '${label}': expected the message [${expected}] but the check reported: ${body:0:300}"
  fi
}

# --- pinned authored text ---------------------------------------------------
PHASE1_REL="skills/implement/phases/phase-1-plan.md"
US=$'\x1f'

BANNER_1='> 🤖 **cenci** — automated question from `/cenci:implement` (lean planning escalation).'
BANNER_2_PANE='> This question is also open in the run'"'"'s terminal session. A reply here is used only if that session ends without an answer.'
RESTORE_NAME='## Restore Awaiting-Input State'
AWAIT_CMD='cenci pipeline await-input <id>'
LABEL_NEEDED_CMD='cenci pipeline label <id> --transition input-needed'
RESTATE_PAIR="\`${AWAIT_CMD}\` then \`${LABEL_NEEDED_CMD}\`"
STEP4_PROHIBITION="do not run the label call (\`${LABEL_NEEDED_CMD}\`) against an unrecorded stage"
STEP1_PROHIBITION="do not run \`${AWAIT_CMD}\` or \`${LABEL_NEEDED_CMD}\` against a malformed draft"

STEPD_HEADING='### Step D — the stop-question channel'
STEPD_NEXT_HEADING='### Consumers'

P11_SENTENCE='Replies posted on this ticket while the session waited were not applied.'
NOT_APPLIED_SENTENCE='This pane answer was not applied: the question is still open on this ticket, and a verified reply posted here, including one posted while the session waited, may be used by the next resume.'
Q_AND_A_LINE='pane-answer audit comment: not posted'
DECISIONS_SUFFIX='(answered in the run'"'"'s terminal session)'

ROUTE_PANE='**Pane exception**: when `stopQuestions` is `pane` (`## Resolve Planning Autonomy` Step D), the same lean ticket-mode questions go to `## Pane Stop Question` instead of `## Unattended Escalation Path`'
SPLIT_PANE='**Pane exception**: when `stopQuestions` is `pane`, the synthesized split question goes to `## Pane Stop Question` instead of `## Unattended Escalation Path`, after the parent-feedback write above has run'
ENTRY_CARVEOUT='**Pane carve-out**: when `stopQuestions` is `pane` (`## Resolve Planning Autonomy` Step D), these two routes go to `## Pane Stop Question` instead'
NEWPLAN_EXCEPTION='The pane-answered lean plan is the third exception (see `## Pane Stop Question`)'
PLANONLY_NOTE='A pane-answered plan under `planOnly` ends through this handoff'

# The restated sentences several sites share (#979: every site carries the
# identical text, and each is pinned where it is restated).
LATER_ROUND_REPORT='In a later round, this stop'"'"'s report also says an earlier round'"'"'s filtered answers may already be recorded under `### Decisions` in the ticket body.'
RAW_SESSION_RULE='for the rest of this session, Phases 2–9 included, the raw answer is never quoted, summarized or passed to any subagent, commit message, pull request title or body, comment or issue, and only the plan'"'"'s filtered form may be used there'
PANE_NOT_ACCEPTANCE='An answer collected by `## Pane Stop Question` is never acceptance supplied in this conversation, never the current user turn and never a verified answer-comment identity'

HS_P_IDS=(HS-P0 HS-P1 HS-P2 HS-P3 HS-P4 HS-P5 HS-P6 HS-P7)

# The steps whose restoring stop must restate the two commands as one adjacent
# pair (step 4's only label text is its prohibition; step 8 never restores).
PAIR_STEPS=(0 1 2 3 5 6 7 9)

# Step headings, in order; every one must appear in the steps text with strictly
# increasing offsets. The read-only plan-check re-verification runs before the
# audit comment, so a restoring stop never follows a posted audit comment it
# contradicts.
STEP_HEADINGS=(
  '**Mint and validate the nonce (HS-P0).**'
  '**Persist the pane draft (HS-P1).**'
  '**Post the question comment (HS-P2).**'
  '**Persist the comment ID (HS-P3).**'
  '**Record the stage (HS-P4).**'
  '**Ask in the pane (HS-P5).**'
  '**A sizing answer that cannot be applied (HS-P6).**'
  '**Re-verify the draft (HS-P7).**'
  '**Post the audit comment.**'
  '**Finalize the plan.**'
  '**Keep Working and continue.**'
)

# Literals unique to their step, in the order the procedure must perform them
# (the plan's Implementation Order chain, with the re-verification first).
ORDER_LITERALS=(
  'openssl rand -hex 16'
  'status: awaiting-input'
  'This question is also open in the run'"'"'s terminal session'
  "gh api repos/<owner>/<repo>/issues/comments/<id> --jq '{id, body}'"
  'Write the numeric ID returned by this section'"'"'s step 2 into the draft'"'"'s `escalationCommentId` front-matter key'
  'Run `cenci pipeline await-input <id>` and render the returned'
  'Ask every open question with `AskUserQuestion`'
  'cenci pipeline plan-check <id>'
  '<!-- cenci-pane-answer -->'
  'lean-resumed'
  '--transition planned --trivial'
  'Set `hasPlanFile = true` and continue into Phase 2'
)

# Retired wording that must not reappear anywhere in the section: the raw-answer
# hand-off to the planner (finding: planComment posts the planner's plan whole)
# and the claim that the reconciler resolves a failed `plan` call.
SECTION_RETIRED=(
  'goes only to the planner re-delegated'
  'The raw answers go only to the planner'
  'retry covers it'
  'because the suffix is part of the entry'
  'may leave the pane-sourced entry as the one recorded'
  # #1638/#1649: a dispatched run offers no refinement option and the soft
  # gate's continuing label is `Proceed as a single PR`, never "... anyway".
  'Refine now'
  'Proceed as a single PR anyway'
)

# PANE_PINS: "<step>${US}<literal>${US}<message>" — the literal must appear in
# that step (whitespace-normalized). Table-driven so the non-vacuity controls
# below can replay every entry with its literal removed.
PANE_PINS=()
pane_pin() { PANE_PINS+=("$1${US}$2${US}$3"); }

pane_pin 0 '`^[0-9a-f]{32}$`' 'must validate the nonce against ^[0-9a-f]{32}$'
pane_pin 0 'Sizing escalation failure cleanup' 'must route a round-1 sizing mint failure through Sizing escalation failure cleanup'
pane_pin 0 "${RESTORE_NAME}" "must restore in later rounds via ${RESTORE_NAME}"

pane_pin 1 '`## Open Questions`' 'must check/hold ## Open Questions'
pane_pin 1 'no `approval` key' 'must write no approval key'
pane_pin 1 'clears `escalationCommentId` in one write' 'must clear escalationCommentId in the later-round write'
pane_pin 1 'Sizing escalation failure cleanup' 'must route a sizing assembly failure through cleanup'
pane_pin 1 "${STEP1_PROHIBITION}" 'must forbid the restore commands against a malformed round-1 draft'
pane_pin 1 'the same write also replaces the draft'"'"'s `## Open Questions` with exactly the questions this round posts in this section'"'"'s step 2' 'a later round'"'"'s nonce write must also replace ## Open Questions with exactly the questions the round posts'
pane_pin 1 'the same re-read verifies that `## Open Questions` holds exactly that set' 'a later round'"'"'s re-read must verify ## Open Questions holds the refreshed set'

pane_pin 2 "${BANNER_1}" 'must open with banner line 1 verbatim'
pane_pin 2 "${BANNER_2_PANE}" 'must carry the pane banner line 2 verbatim'
pane_pin 2 '<!-- cenci-planner-escalation:<nonce> -->' 'must carry the planner-escalation anchor'
pane_pin 2 'cenci-escalation-<id>-<session-uuid>.md' 'must scope the questions file by <id>-<session-uuid>'
pane_pin 2 'included verbatim, never summarized or reworded' 'must post options and recommendation verbatim'
pane_pin 2 'This secrecy rule takes precedence over the verbatim-posting requirement above' 'must state secrecy precedence over verbatim posting'
pane_pin 2 '-F body=@<questions-file> --jq .id' 'must post through the REST comments API'
pane_pin 2 'Verify the returned value is numeric' 'must verify the returned comment ID is numeric'
pane_pin 2 'confirm its `body` contains the exact marker `<!-- cenci-planner-escalation:<nonce> -->`' 'must read the comment back for the exact marker'

pane_pin 3 'retry the write once' 'must retry the failed ID persist once'
pane_pin 3 'it must not be re-posted' 'must never re-post an already-posted question comment'

pane_pin 4 'Verify this call succeeded before continuing.' 'must verify the stage call succeeded before continuing'
pane_pin 4 'If it exits non-zero, returns output that does not parse, or returns non-empty `errors[]`, surface them and stop' 'must stop on a non-zero, unparseable or errors[] result from the stage call'
pane_pin 4 "${STEP4_PROHIBITION}" 'must forbid the label call against an unrecorded stage'
pane_pin 4 '**On success there is no label call:** `Working` stays, `Input Needed` is not applied' 'must keep Working and apply no label on success'

pane_pin 5 '`(Recommended)`' 'must append (Recommended) to the recommended option'
pane_pin 5 'an ordinary within-bound soft gate'"'"'s `Proceed as a single PR` and `Stop` (recommending `Stop`), or the eligible original-M correction'"'"'s `Accept corrected L — keep the original scope` and `Stop`' 'must offer exactly the lean Split Gate option set of each stop kind'
pane_pin 5 'No refinement option is ever offered, and a genuine hard stop never reaches this step' 'must offer no refinement option and never ask a hard stop in the pane'
pane_pin 5 'There is **no timeout**' 'must state there is no timeout'
pane_pin 5 'asked again in the pane' 'must re-ask an ambiguous answer in the pane'
pane_pin 5 '**What counts as an error.**' 'must define which AskUserQuestion results are errors'
pane_pin 5 'is missing or empty, reports the question as declined, dismissed or cancelled, or is a non-interactive denial' 'must name the empty, declined and non-interactive results as errors'
pane_pin 5 'Only an answer that is present but ambiguous is asked again in the pane' 'must re-ask only a present-but-ambiguous answer'
pane_pin 5 'up to twice per question' 'must bound the re-ask'
pane_pin 5 'a third ambiguous answer is an error too' 'must turn an unbounded re-ask into the restoring stop'
pane_pin 5 'derive its **filtered form**' 'must derive one identifier-level filtered form of each answer'
pane_pin 5 'dropping file contents, configuration or environment values, credentials, tokens, secrets and raw command output' 'must list what the filtered form drops'
pane_pin 5 'which takes precedence over recording an answer verbatim' 'must state secrecy precedence over recording an answer verbatim'
pane_pin 5 '**Drop rather than paraphrase:** a value-shaped token — a `key=value` pair, a hex- or base64-looking string, a URL carrying credentials — is removed whole, never abbreviated, masked or described' 'must drop value-shaped tokens whole instead of paraphrasing them'
pane_pin 5 'answer withheld by the secrecy rule' 'must define the filtered form of an answer with nothing identifier-level left'
pane_pin 5 '**Only the filtered form leaves this step:**' 'must confine every consumer to the filtered form'
pane_pin 5 'is held in the session only until its filtered form is derived and is handed to no writer and no planner' 'must hand the raw answer to no writer and no planner'
pane_pin 5 '**If `AskUserQuestion` is unavailable or errors, or returns an error result as defined above**: run `## Restore Awaiting-Input State`' 'must stop restoring when AskUserQuestion is unavailable or errors'
pane_pin 5 "${RAW_SESSION_RULE}" 'must keep the raw answer out of Phases 2-9 (subagents, commits, PR, comments, issues) for the rest of the session'
pane_pin 5 'The answers an earlier consecutive `AskUserQuestion` call of this round already returned are discarded with it' 'must name the earlier consecutive answers discarded by an error stop'
pane_pin 5 'the stop report says they were not consumed and must be repeated as a reply on the ticket' 'must tell the user to repeat the discarded answers on the ticket'

pane_pin 6 'A pane answer never supplies `### Size Acceptance`' 'must state a pane answer never supplies ### Size Acceptance'
pane_pin 6 '**only** the `Proceed as a single PR` answer of an ordinary within-bound soft gate continues' 'must make the sizing answer an allowlist'
pane_pin 6 'keep `Q: Split the oversized plan? / A: Proceed as a single PR.` as one of the pane answers' 'must record the soft gate'"'"'s Proceed answer with the lean option label'
pane_pin 6 'a request to refine' 'must send a refine request to the not-applied stop'
pane_pin 6 'this step never enters **Same-session sizing recovery** or any refine procedure, whatever the answer asked for' 'must never enter sizing recovery or refinement from a pane answer'
pane_pin 6 'which `## Resume From Draft`'"'"'s **Sizing-draft reply routing** classifies on the next resume' 'must hand the next ticket reply to the sizing-draft reply routing'
pane_pin 6 '**every other answer to the sizing question' 'must send every other sizing answer to the not-applied stop'
pane_pin 6 'a free-text "Other" answer' 'must send a free-text sizing answer to the not-applied stop'
pane_pin 6 'Record no `### Size Acceptance`' 'must record no ### Size Acceptance'
pane_pin 6 'keep the draft at `status: awaiting-input` untouched' 'must keep the draft awaiting-input'
pane_pin 6 'Accept corrected L — keep the original scope' 'must name the Accept corrected L answer'
pane_pin 6 '`/cenci:refine <target>`' 'must return the recovery packet with /cenci:refine <target>'
pane_pin 6 "${NOT_APPLIED_SENTENCE}" 'audit comment must say the answer was not applied'
pane_pin 6 'name `pane-answer audit comment: not posted` in the stop report' 'must name a failed audit comment in the stop report'
pane_pin 6 'as one of the pane answers for this section'"'"'s step 9' 'must hand the Proceed answer to the finalize step as one of the pane answers'
pane_pin 6 'never into the draft, which stays untouched' 'must record the Proceed answer in the finalized plan, never the draft'

pane_pin 7 'If the call exits non-zero, returns output that does not parse, or returns non-empty `errors[]`' 'must stop on a non-zero, unparseable or errors[] plan-check result'
pane_pin 7 '(an unparseable or errored result is never read as "no discrepancy")' 'must never read an unparseable plan-check result as no discrepancy'
pane_pin 7 'decision `awaiting-input`' 'must require the awaiting-input decision'
pane_pin 7 '`artifacts[0]`' 'must compare artifacts[0]'
pane_pin 7 '`plan.escalationNonce` and `plan.escalationCommentId`' 'must compare the persisted nonce and comment ID'
pane_pin 7 '`draft_freshness`' 'must record draft_freshness'
pane_pin 7 'This read-only check runs before anything is posted for the answer' 'must run read-only, before the audit comment'
pane_pin 7 'no audit comment was posted and nothing was written to the ticket for it' 'must say nothing was posted or written when it stops'
pane_pin 7 'the answer must be repeated as a reply on the ticket' 'must tell the user to repeat the unconsumed answer on the ticket'

pane_pin 8 "${P11_SENTENCE}" "must carry P11's fixed not-applied sentence"
pane_pin 8 'If this session stops before it finalizes the plan, this answer was not used for any plan: its filtered form may already be recorded under `### Decisions` in the ticket body, so repeat the answer as a reply on this ticket for the next resume to use.' 'must not claim more than is true when a later stop follows'
pane_pin 8 'posted only after this section'"'"'s step 7'"'"'s re-verification passed' 'must be posted after the re-verification'
pane_pin 8 'the filtered form of each chosen answer' 'must post only the filtered form of each answer'
pane_pin 8 'on its own non-blockquoted line' 'must put the marker on its own non-blockquoted line'
pane_pin 8 'cenci-pane-answer-<id>-<session-uuid>.md' 'must scope the staging file by <id>-<session-uuid>'
pane_pin 8 'free-text answers' 'must bring free-text answers under the secrecy rule'
pane_pin 8 'takes precedence over verbatim posting' 'must state secrecy precedence over verbatim posting'
pane_pin 8 'confirm its `body` contains the exact marker `<!-- cenci-pane-answer -->`' 'must read the audit comment back for the exact marker'
pane_pin 8 '`rm -f` the staging file regardless of outcome' 'must remove the staging file'
pane_pin 8 '**This is the one non-blocking write in this section**' 'must be the non-blocking write'
pane_pin 8 'with no retry loop' 'must not retry a failed audit comment'
pane_pin 8 "\`${Q_AND_A_LINE}\`" 'must record the failure as the fixed Q&A line'
pane_pin 8 'The comment lands after this section'"'"'s step 7 and before every ticket edit in this section'"'"'s step 9' 'must land after the re-verification and before every ticket edit'

pane_pin 9 '`## Resume From Draft` step 4: append the filtered answers to the ticket body'"'"'s `### Decisions`' 'must run Resume From Draft step 4 (the Decisions append) in full'
pane_pin 9 '`## Resume From Draft` step 5: the freshness branch on `draftFreshness` as this section'"'"'s step 7 recorded it' 'must run Resume From Draft step 5 (the freshness branch) in full'
pane_pin 9 '`## Resume From Draft` step 6: the candidate-then-`mv` finalize to `status: planned`' 'must run Resume From Draft step 6 (the candidate-then-mv finalize) in full'
pane_pin 9 '`## Resume From Draft` step 7: its `planComment` and decision comments, then `cenci pipeline plan <id> --authorization lean-resumed`' 'must run Resume From Draft step 7 (comments, then the plan call) in full'
pane_pin 9 '--authorization lean-decided' 'must record lean-decided when decisions exist'
pane_pin 9 'never `human`' 'must never record human approval'
pane_pin 9 '`## Resume From Draft` steps 1–3 are skipped' 'must skip Resume From Draft steps 1-3'
pane_pin 9 '`## Resume From Draft` step 8'"'"'s clean stop' 'must not run Resume From Draft step 8 (the clean stop)'
pane_pin 9 '`## Resume From Draft` step 7'"'"'s own plain `cenci pipeline label <id> --transition planned` and `cenci pipeline artifact <id> --plan` calls' 'must name the Resume From Draft step 7 label and artifact calls it replaces'
pane_pin 9 'are **replaced** by this section'"'"'s step 10' 'must replace them with this section'"'"'s step 10'
pane_pin 9 'would drop `Working` before this section'"'"'s step 10' 'must say why running them as written is wrong'
pane_pin 9 'each `- Q: <question> / A: <filtered answer>` entry ending with the fixed suffix `'"${DECISIONS_SUFFIX}"'`' 'must mark each pane-sourced Decisions entry with the fixed provenance suffix'
pane_pin 9 'never mistaken for an answer that passed the ticket path'"'"'s association and write-permission checks' 'must say why the suffix exists'
pane_pin 9 'A pane entry carries no `(answer comment <id>)` suffix, because a pane answer is never bound to a verified answer comment' 'must say a pane entry carries no answer-comment ID suffix (#1691)'
pane_pin 9 'an entry ending in `'"${DECISIONS_SUFFIX}"'` is never adopted across tickets' 'must say a terminal-session entry is never adopted across tickets (#1691)'
pane_pin 9 'skip rule leaves an identical entry alone, so a retried in-session append of the same entry (suffix included) is never doubled; a repeated ticket reply to the same question with a different answer is a different entry and may be appended beside the pane-sourced one' 'must state the true Resume From Draft step 4 idempotency: an identical retry is skipped, a differing repeated reply may add a second entry'
pane_pin 9 'receive only the filtered forms from this section'"'"'s step 5, never the raw answers' 'must feed only the filtered forms into the ticket body, the plan, the planner and the planComment'
pane_pin 9 'the secrecy rule takes precedence there too' 'must state secrecy precedence on the Resume From Draft hand-off'
pane_pin 9 'The raw answers are handed to no other writer and no planner' 'must hand the raw answers to no writer and no planner'
pane_pin 9 "${RAW_SESSION_RULE}" 'hand-off secrecy must hold for the rest of the session, Phases 2-9 included'
pane_pin 9 "\`${Q_AND_A_LINE}\`" 'must carry the audit-failure line into ## Q&A from Planning'
pane_pin 9 'before its `mv` and before `## Resume From Draft` step 7'"'"'s `cenci pipeline plan <id> --authorization` call binds the plan hash' 'must add the audit-failure line before the plan hash is bound'
pane_pin 9 'The flag is sticky across rounds' 'must keep the audit-failure flag sticky across rounds'
pane_pin 9 'Its stop report also says the pane answer was not applied to a plan, that its filtered form may already be recorded under `### Decisions` in the ticket body' 'a restoring stop of step 9 must say the filtered answer may already be recorded'
pane_pin 9 'and that the answer must be repeated as a reply on the ticket for the next resume to use (the audit comment already posted stays as history and is never read as that reply)' 'must report that the pane answer is to be repeated on the ticket after a restoring stop'
pane_pin 9 'the stop report tells the human to check `### Decisions` and edit it if the recorded entries are not the answer they mean' 'must tell the human to check Decisions after a repeated reply'
pane_pin 9 '**Later rounds.** The same report requirement holds for any restoring stop after this section'"'"'s step 9 has run in a previous round' 'must extend the possibly-recorded-answer stop report to any restoring stop after an earlier round'"'"'s step 9'
pane_pin 9 'each such stop restates that sentence at its own site' 'must restate the later-round report sentence at each restoring stop (#979)'
pane_pin 9 'if it exits non-zero, returns output that does not parse, or returns non-empty `errors[]`, surface them and **STOP**, leaving `hasPlanFile` unset and never entering Phase 2' 'must stop when the plan call fails, is unparseable or returns errors[]'
pane_pin 9 '**The reconciler does not recover this one:**' 'must not claim the reconciler recovers a failed plan call'
pane_pin 9 'a `Planned` ticket with no recorded authorization is held by dispatch'"'"'s plan-authorization hold (`reasonAuthorizationUnrecorded`' 'must name the dispatch authorization hold a failed plan call leaves'
pane_pin 9 'a human re-runs `/cenci:implement <id>`' 'must name the human recovery for a failed plan call'
pane_pin 9 'run a **new round**' 'must start a new round on further planner questions'
pane_pin 9 'which also replaces the draft'"'"'s `## Open Questions` with the new round'"'"'s questions' 'a new round'"'"'s step 1 must be said to refresh ## Open Questions'
pane_pin 9 'Its **Sizing-draft reply routing**, which runs between those steps, is skipped with them' 'must skip the ticket-reply sizing routing with Resume From Draft steps 1-3'
pane_pin 9 'every answer to its sizing question except an ordinary soft gate'"'"'s `Proceed as a single PR` (Accept, Stop, a request to refine, free text) takes this section'"'"'s step 6' 'must restate the sizing allowlist for a later round'
pane_pin 9 'A re-plan that reaches a genuine sizing hard stop asks nothing in the pane: it re-escalates the parked notice through `## Resume From Draft` step 3'"'"'s ticket re-escalation' 'must send a later-round hard stop'"'"'s parked notice to the ticket re-escalation'
pane_pin 9 'with no label swap and no new dispatch pass' 'new round must swap no label and use no new dispatch pass'

pane_pin 10 'cenci pipeline label <id> --transition planned --trivial' 'must keep Working with --trivial'
pane_pin 10 'If it exits non-zero, returns output that does not parse, or returns non-empty `errors[]`, surface them and **STOP**: leave `hasPlanFile` unset and do not proceed into Phase 2 on an unconfirmed board state' 'must stop on a non-zero, unparseable or errors[] result from the label call'
pane_pin 10 'the authorization is already recorded' 'must say why the reconciler heal can finish the label'
pane_pin 10 'cenci pipeline artifact <id> --plan .plans/<filename>' 'must record the artifact'
pane_pin 10 'render its result, and treat a failure as non-blocking: it degrades observability, not safety' 'artifact record must be non-blocking'
pane_pin 10 'when the plan carries decisions the decision-comment outcome (posted, or the failure note)' 'status summary must name the decision-comment outcome'
pane_pin 10 'a failed non-blocking post must never be silent' 'must say why the decision-comment outcome is in the summary'
pane_pin 10 'Phase 2'"'"'s Gate Check admits this session through its case (d)' 'must name the Phase 2 Gate Check case that admits a pane-answered plan'
pane_pin 10 '(`## New Plan` alone never satisfies that gate)' 'must keep New Plan alone from satisfying the Phase 2 gate'
pane_pin 10 'Emit a 3–5 line status summary' 'must print a 3–5 line status summary'
pane_pin 10 '**Plan-only handoff**' 'must end through Plan-only handoff under planOnly'
pane_pin 10 '(no `--trivial`)' 'plan-only handoff must use the plain planned label'

# Every restoring stop of a later round says an earlier round's filtered answers
# may already sit under `### Decisions` (`## Resume From Draft` step 4 appended
# them in that round): the sentence is restated at each of steps 0-7 (#979).
for _s in 0 1 2 3 4 5 6 7; do
  pane_pin "${_s}" "${LATER_ROUND_REPORT}" "a later round's restoring stop must say an earlier round's filtered answers may already be recorded"
done

# PANE_SECTION_PINS: "<literal>${US}<message>" — whole-section claims.
PANE_SECTION_PINS=()
pane_section_pin() { PANE_SECTION_PINS+=("$1${US}$2"); }

pane_section_pin "${P11_SENTENCE}" "section must state P11's sentence (pane answer wins; replies not applied)"
pane_section_pin '**The pane answer wins while the session is alive.**' 'section must state the pane answer wins'
pane_section_pin '**No timeout:** an unanswered pane question waits until it is answered or its window is closed (`cenci close <ticket>`)' 'section must state P25 (no timeout, cenci close)'
pane_section_pin '**Pane mode covers Phase 1 planning stop questions only.**' 'section must state P26 scope'
pane_section_pin 'Phase 9'"'"'s `## Rebase Conflicts`' 'section must name Phase 9 Rebase Conflicts as unchanged'
pane_section_pin 'babysit-launched sessions keep today'"'"'s paths' 'section must name babysit-launched sessions as unchanged'
pane_section_pin '`Working` stays and `Input Needed` is not applied while the session is alive' 'section must state Working is kept and Input Needed not applied while alive'
pane_section_pin 'recorded `lean-resumed` or `lean-decided`' 'section must state the provenance is lean-resumed or lean-decided'
pane_section_pin '**Ticket mode only**' 'section must be ticket mode only'
pane_section_pin 'A genuine Split Gate hard stop never enters: it has no question and no continuing option, so its parked notice goes through `## Unattended Escalation Path` in pane mode too.' 'Entry must keep a hard stop'"'"'s parked notice on the ticket path'
pane_section_pin '**Step citations:**' 'section must state its step-citation convention'
pane_section_pin 'the two numberings overlap, so a step of either is never cited bare' 'section must say why a step is never cited bare'
pane_section_pin 'its filtered form may already sit in `### Decisions`' 'Recovery paragraph must say the pane answer may already be recorded after a stop'
pane_section_pin 'in a later round, the filtered answers of the earlier rounds may already sit there too, and each restoring stop'"'"'s report says so' 'Recovery paragraph must extend the possibly-recorded answers to the earlier rounds of a later-round stop'
pane_section_pin 'crash between `## Resume From Draft` step 6'"'"'s `mv` and the `plan` call leaves a `status: planned` plan with no authorization record' 'Recovery paragraph must name the no-authorization crash window'

# STEPD_PINS: "<literal>${US}<message>" — Step D inside `## Resolve Planning Autonomy`.
STEPD_PINS=(
  "${STEPD_HEADING}${US}must add Step D"
  'Resolve it **once per session**, here, from `CENCI_STOP_QUESTIONS` in the process environment.'"${US}Step D must resolve once per session from CENCI_STOP_QUESTIONS"
  'It is a separate value from `resolvedAutonomy`: it never changes `resolvedAutonomy`, never counts as attended, and never grants autonomy'"${US}Step D must keep stopQuestions separate from resolvedAutonomy and attended"
  '**`CENCI_STOP_QUESTIONS` is missing** → `stopQuestions` is `ticket`, with no output.'"${US}Step D: a missing variable is ticket with no output"
  '**`CENCI_STOP_QUESTIONS` is exactly `pane`** → `stopQuestions` is `pane` **only when the session'"'"'s unattended pin holds**'"${US}Step D: pane is honored only when the unattended pin holds"
  '`CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`'"${US}Step D must check the CENCI_ATTENDED=0 pairing and the host-config origin"
  'A `pane` without it'"${US}Step D must name the pane-without-pin case"
  '`` Stop questions: `CENCI_STOP_QUESTIONS` ignored without the dispatch pin — asking on the ticket as usual. ``'"${US}Step D: a pane without the pin is ticket plus exactly one line that does not echo the value"
  '**Any other value** — an empty string included → `stopQuestions` is `ticket`, and print exactly one line that does not echo the value: `` Stop questions: unrecognized `CENCI_STOP_QUESTIONS` value — asking on the ticket as usual. ``'"${US}Step D (P13): any other value, empty included, is ticket plus exactly one line that does not echo the value"
  'it is honored only when `resolvedAutonomy` is `lean` and this is ticket mode'"${US}Step D must be honored only for lean ticket mode"
  'Phase 9'"'"'s `## Rebase Conflicts` and Phase 6 + 7'"'"'s review-stage stop never read Step D'"${US}Step D must name Phase 9 Rebase Conflicts and Phase 6 + 7 as non-readers"
  '`stopQuestions` (Step D) is read by exactly two routes and nothing else'"${US}Step D must name its two reading routes"
)

# SITE_PINS: "<literal>${US}<message>" — the restatement sites that enumerate
# the escalating sections or the escalation-comment call sites (#979: update
# every site when the rule changes).
INVENTORY_SITE_PINS=(
  'across the four escalating sections below'"${US}Hard-Stop Inventory preface must count four escalating sections"
  'Round 1 of `HS-P0` and `HS-P1` is a further non-restoring case'"${US}Hard-Stop Inventory preface must name the round-1 non-restoring HS-P0/HS-P1 failures"
  'Every other row funnels through the routine.'"${US}Hard-Stop Inventory preface must keep the funnel sentence"
  'The `HS-P` rows belong to `## Pane Stop Question`'"${US}Hard-Stop Inventory must carry the HS-P scope note"
  'stop in `## Pane Stop Question` step 10 (the `Planned` label call) is out of scope for this table'"${US}Hard-Stop Inventory scope note must keep the step-10 post-finalize window out of the table"
  'stop `## Pane Stop Question` step 9 takes when its `plan` call returns `errors[]` is out of scope for the same reason but is **not** covered by the reconciler'"${US}Hard-Stop Inventory scope note must say the failed plan call is not reconciler-recovered"
  'its stop report also says no plan used the pane answer and its filtered form may already be recorded under `### Decisions`; every restoring stop of a later round says the same of the earlier rounds'"'"' filtered answers'"${US}Hard-Stop Inventory scope note must say a restoring stop of step 9 and of a later round reports the possibly recorded answers"
  'The recovery differs by call: a failed `label` or `artifact` call is covered by the ordinary reconciler `+Planned −Working` retry, but a failed `cenci pipeline plan` call records no authorization'"${US}Hard-Stop Inventory step-7 note must split the recovery by call: only label/artifact are reconciler-covered"
  'dispatch'"'"'s plan-authorization hold (`authorizationSkip`, `reasonAuthorizationUnrecorded`) keeps the `Planned` ticket until a human runs `cenci dispatch approve <id>` or re-runs `/cenci:implement <id>` attended'"${US}Hard-Stop Inventory step-7 note must name the authorization hold and its human recovery for a failed plan call"
  'the reconciler'"'"'s retry only fixes labels and never recovers that stop'"${US}Hard-Stop Inventory step-7 note must say the reconciler retry never recovers a failed plan call"
)
# Retired: the pre-fix sentence said the reconciler retry covers every
# post-finalize failure of Resume From Draft step 7, the plan call included.
INVENTORY_STEP7_RETIRED='the ordinary reconciler `+Planned −Working` retry already covers a stop in that window'
RESTORE_SITE_PINS=(
  'across `## Resume From Draft`, `## Unattended Escalation Path`, `## Repair Escalation Anchor`, and `## Pane Stop Question`'"${US}Restore Awaiting-Input State intro must list the pane section"
  'a round-1 mint or draft-assembly stop'"${US}Restore Awaiting-Input State intro must name the round-1 stops that restore nothing"
)
ANCHOR_SITE_PINS=(
  'and `## Pane Stop Question` shares one durable, two-part identity'"${US}Escalation Anchor intro must list the pane section"
  'and `## Pane Stop Question` step 2 opens with the cenci attribution banner below'"${US}Escalation Anchor banner paragraph must list the pane call site"
  'at each of those five call sites'"${US}Escalation Anchor banner paragraph must count five call sites"
  'the pane call site replaces line 2 with the pane line'"${US}Escalation Anchor banner paragraph must note the different line 2 of the pane call site"
)
# Retired wording that must be gone once the pins above hold (paired absence).
INVENTORY_RETIRED='across the three escalating sections below'
ANCHOR_RETIRED='at each of those four call sites'

# Step-citation prefixes the section may use; every other `step N` is a bare
# citation, ambiguous between this section's numbering and `## Resume From
# Draft`'s (finding: a bare "step 7" read as the pane re-verification).
CITED_STEP_PREFIXES=(
  "this section's step"
  "this section's steps"
  '`## Resume From Draft` step'
  '`## Resume From Draft` steps'
  '`## Persist the Plan`'"'"'s assembly step'
  '`## Unattended Escalation Path` step'
  '`## Restore Awaiting-Input State`'"'"'s own step'
)

# --- checkers: each prints one problem per line and ends with SENTINEL ------------

# check_pins_on <content> <entry>... — entries are "<literal>${US}<message>";
# prints one problem per missing literal. Pure.
_check_pins_on() {
  local content="$1" entry lit msg norm
  shift
  normalize_into norm "${content}"
  for entry in "$@"; do
    lit="${entry%%"${US}"*}"
    msg="${entry#*"${US}"}"
    if [[ -z "${lit}" ]]; then
      echo "empty required pattern (test bug): ${msg}"
    elif [[ "${norm}" != *"${lit}"* ]]; then
      echo "${msg}: required text missing: [${lit}]"
    fi
  done
  return 0
}
check_pins_on() { _check_pins_on "$@" && echo "${SENTINEL}"; return 0; }

# check_absent_paired <content> <existence-marker> <forbidden> — a bare absence
# check passes vacuously while the section is still unauthored. Pure.
_check_absent_paired() {
  if ! has_ws "$1" "$2"; then
    echo "cannot verify absence -- existence marker missing: [$2]"
    return 0
  fi
  if has_ws "$1" "$3"; then
    echo "forbidden text present: [$3]"
  fi
  return 0
}
check_absent_paired() { _check_absent_paired "$@" && echo "${SENTINEL}"; return 0; }

# assert_absent_paired_ws <content> <existence-marker> <forbidden> <label>
assert_absent_paired_ws() {
  report_problems "$4" "$(check_absent_paired "$1" "$2" "$3")"
}

# assert_absent_with_control <content> <existence-marker> <forbidden> <label> —
# the absence check plus its two controls on deliberately broken copies: the
# forbidden text appended must be reported, and the existence marker removed must
# be reported as an unverifiable absence.
assert_absent_with_control() {
  assert_absent_paired_ws "$1" "$2" "$3" "$4"
  require_problems "$4: forbidden text appended" "forbidden text present: [$3]" \
    "$(check_absent_paired "$1"$'\n'"$3" "$2" "$3")"
  require_problems "$4: existence marker removed" "existence marker missing: [$2]" \
    "$(check_absent_paired "${1//"$2"/}" "$2" "$3")"
}

# check_block_present <content> <from-heading> <to-heading> — the extractor finds
# a non-empty block. Pure.
_check_block_present() {
  local block
  block="$(extract_h3_block "$1" "$2" "$3")"
  [[ -n "${block}" ]] || echo "block missing: ${2}"
  return 0
}
check_block_present() { _check_block_present "$@" && echo "${SENTINEL}"; return 0; }

# uncited_step_problems <text> — prints one problem per `step N` that does not
# follow a CITED_STEP_PREFIXES prefix. Pure.
_uncited_step_problems() {
  local norm p rest before
  normalize_into norm "$1"
  for p in "${CITED_STEP_PREFIXES[@]}"; do
    norm="$(printf '%s' "${norm}" | sed -E "s/${p} [0-9]+//g")" || { echo "sed failed while stripping cited steps"; return 0; }
  done
  rest="${norm}"
  while [[ "${rest}" =~ [Ss]teps?\ [0-9]+ ]]; do
    before="${rest%%"${BASH_REMATCH[0]}"*}"
    echo "uncited step reference: [${BASH_REMATCH[0]}] after [...${before: -40}] (write \"this section's step N\" or \"\`## Resume From Draft\` step N\")"
    rest="${rest#*"${BASH_REMATCH[0]}"}"
  done
  return 0
}
uncited_step_problems() { _uncited_step_problems "$@" && echo "${SENTINEL}"; return 0; }

# check_occurrences <content> <needle> <expected> — the whitespace-normalized
# content holds exactly <expected> occurrences of the needle (occurrences, never
# lines). Pure.
_check_occurrences() {
  local norm n
  if [[ -z "$2" ]]; then
    echo "empty required pattern (test bug)"
    return 0
  fi
  normalize_into norm "$1"
  n="$(count_occurrences "${norm}" "$2")"
  [[ "${n}" -eq "$3" ]] || echo "expected $3 occurrence(s) of [$2], found ${n}"
  return 0
}
check_occurrences() { _check_occurrences "$@" && echo "${SENTINEL}"; return 0; }

# build_stepnorm <steps-text> <array-name> — fills the named array with the
# whitespace-normalized text of steps 0..10 (empty when a step is missing or its
# chunk does not start with its own number). Must NOT be invoked via $(...).
build_stepnorm() {
  local -n _stepnorm_out="$2"
  local -a _parts=()
  local _n _tmp
  split_steps "$1" _parts
  _stepnorm_out=()
  for _n in 0 1 2 3 4 5 6 7 8 9 10; do
    if [[ -z "${_parts[_n]:-}" || "${_parts[_n]}" != "${_n}. "* ]]; then
      _stepnorm_out[_n]=""
      continue
    fi
    normalize_into _tmp "${_parts[_n]}"
    _stepnorm_out[_n]="${_tmp}"
  done
}

# pane_step_pin_problems <stepnorm-array-name> — one problem per failing
# table-driven step pin (PANE_PINS literals). Pure.
_pane_step_pin_problems() {
  local -n _sn="$1"
  local entry pstep rest plit pmsg
  for entry in "${PANE_PINS[@]}"; do
    pstep="${entry%%"${US}"*}"
    rest="${entry#*"${US}"}"
    plit="${rest%%"${US}"*}"
    pmsg="${rest#*"${US}"}"
    [[ -n "${_sn[pstep]:-}" ]] || continue
    if [[ -z "${plit}" ]]; then
      echo "step ${pstep} pin has an empty literal (test bug): ${pmsg}"
    elif [[ "${_sn[pstep]}" != *"${plit}"* ]]; then
      echo "step ${pstep} ${pmsg}: [${plit}]"
    fi
  done
  return 0
}
pane_step_pin_problems() { _pane_step_pin_problems "$@" && echo "${SENTINEL}"; return 0; }

# pane_restate_problems <stepnorm-array-name> — every restoring stop restates both
# commands as one adjacent pair; a prohibition sentence never counts as a
# restatement. Pure.
_pane_restate_problems() {
  local -n _rn="$1"
  local n text
  for n in "${PAIR_STEPS[@]}"; do
    [[ -n "${_rn[n]:-}" ]] || continue
    text="${_rn[n]//"${STEP4_PROHIBITION}"/}"
    text="${text//"${STEP1_PROHIBITION}"/}"
    [[ "${text}" == *"${RESTATE_PAIR}"* ]] || echo "step ${n} must restate the adjacent two-command pair: ${RESTATE_PAIR}"
  done
  return 0
}
pane_restate_problems() { _pane_restate_problems "$@" && echo "${SENTINEL}"; return 0; }

# pane_section_pin_problems <section> — one problem per failing whole-section pin. Pure.
_pane_section_pin_problems() {
  local entry plit pmsg
  for entry in "${PANE_SECTION_PINS[@]}"; do
    plit="${entry%%"${US}"*}"
    pmsg="${entry#*"${US}"}"
    has_ws "$1" "${plit}" || echo "${pmsg}: [${plit}]"
  done
  return 0
}
pane_section_pin_problems() { _pane_section_pin_problems "$@" && echo "${SENTINEL}"; return 0; }

# check_pane_section <section> — prints one problem per line; empty output (bar
# the sentinel) means the `## Pane Stop Question` section satisfies the contract.
_check_pane_section() {
  local section="$1" steps n i prev off id pre prenorm first_ask await_off ask_off ask_literal
  local s4 total pairs prohibitions retired text
  local -a stepnorm=()
  if [[ -z "${section}" ]]; then
    echo "section is empty or missing"
    return 0
  fi
  steps="$(extract_steps "${section}")"
  if [[ -z "${steps}" ]]; then
    echo "no numbered steps found (expected a column-0 '0. ' item)"
    return 0
  fi

  # Step headings: present and strictly increasing.
  prev=-1
  for i in "${!STEP_HEADINGS[@]}"; do
    off="$(offset_of "${steps}" "${STEP_HEADINGS[$i]}")"
    if [[ "${off}" -lt 0 ]]; then
      echo "step heading missing: ${STEP_HEADINGS[$i]}"
    elif [[ "${off}" -le "${prev}" ]]; then
      echo "step heading out of order: ${STEP_HEADINGS[$i]}"
    else
      prev="${off}"
    fi
  done

  # The procedure's literal chain, strictly increasing.
  prev=-1
  for i in "${!ORDER_LITERALS[@]}"; do
    off="$(offset_of "${steps}" "${ORDER_LITERALS[$i]}")"
    if [[ "${off}" -lt 0 ]]; then
      echo "ordered literal missing: ${ORDER_LITERALS[$i]}"
    elif [[ "${off}" -le "${prev}" ]]; then
      echo "ordered literal out of order: ${ORDER_LITERALS[$i]}"
    else
      prev="${off}"
    fi
  done

  # AskUserQuestion is first mentioned in step 5, after the stage is recorded.
  ask_literal='Ask every open question with `AskUserQuestion`'
  first_ask="$(offset_of "${steps}" 'AskUserQuestion')"
  ask_off="$(offset_of "${steps}" "${ask_literal}")"
  await_off="$(offset_of "${steps}" 'Run `cenci pipeline await-input <id>` and render the returned')"
  if [[ "${first_ask}" -lt 0 ]]; then
    echo "AskUserQuestion is never used in the steps"
  elif [[ "${await_off}" -lt 0 || "${first_ask}" -lt "${await_off}" ]]; then
    echo "AskUserQuestion is mentioned before the stage is recorded"
  elif [[ "${ask_off}" -lt 0 || "${first_ask}" -lt "${ask_off}" || "${first_ask}" -ge $((ask_off + ${#ask_literal})) ]]; then
    echo "the first AskUserQuestion mention is not step 5's ask sentence"
  fi

  # No `Input Needed` label swap before the question is asked. Every occurrence
  # of the label command before the ask must be either one half of a restating
  # stop's two-command pair or step 4's prohibition sentence: a line that merely
  # shares a sentence with the restore routine's name is not enough.
  if [[ "${first_ask}" -ge 0 ]]; then
    pre="${steps:0:${first_ask}}"
    normalize_into prenorm "${pre}"
    total="$(count_occurrences "${prenorm}" "${LABEL_NEEDED_CMD}")"
    pairs="$(count_occurrences "${prenorm}" "${RESTATE_PAIR}")"
    prohibitions=$(( $(count_occurrences "${prenorm}" "${STEP4_PROHIBITION}") + $(count_occurrences "${prenorm}" "${STEP1_PROHIBITION}") ))
    if [[ "${pairs}" -lt 1 ]]; then
      echo "non-vacuity: no restoring stop restates the two-command pair before the ask"
    fi
    if [[ "${total}" -ne $((pairs + prohibitions)) ]]; then
      echo "input-needed label call before AskUserQuestion outside a restoring stop's two-command pair or a prohibition sentence of step 1 or step 4 (label calls=${total} pairs=${pairs} prohibitions=${prohibitions})"
    fi
  fi

  # HS-P0..HS-P7 each cited exactly once in the section; no HS-[UAR] token.
  for id in "${HS_P_IDS[@]}"; do
    n="$(count_occurrences "${section}" "${id})")"
    [[ "${n}" -eq 1 ]] || echo "${id} must be cited exactly once as a step ID (found ${n})"
  done
  if [[ "${section}" =~ HS-[UAR][0-9]+ ]]; then
    echo "section cites an HS-[UAR] token (${BASH_REMATCH[0]}); the exactly-once rule and the matrix's pinned 21 forbid it"
  fi

  # Split and normalize every step once; every later check reads the normalized
  # text.
  build_stepnorm "${steps}" stepnorm
  for n in 0 1 2 3 4 5 6 7 8 9 10; do
    [[ -n "${stepnorm[n]}" ]] || echo "step ${n} not found"
  done

  # Every restoring step names the routine and restates both commands. A
  # prohibition sentence names the label command without applying it, so it is
  # stripped before the label command is required, and step 4 (whose only label
  # text is its prohibition; its own call is the routine's stage call) is not
  # asked for one at all.
  for n in 0 1 2 3 4 5 6 7 9; do
    [[ -n "${stepnorm[n]}" ]] || continue
    text="${stepnorm[n]//"${STEP4_PROHIBITION}"/}"
    text="${text//"${STEP1_PROHIBITION}"/}"
    [[ "${stepnorm[n]}" == *"${RESTORE_NAME}"* ]] || echo "step ${n} must name ${RESTORE_NAME}"
    [[ "${stepnorm[n]}" == *"${AWAIT_CMD}"* ]] || echo "step ${n} must restate: ${AWAIT_CMD}"
    if [[ "${n}" -ne 4 ]]; then
      [[ "${text}" == *"${LABEL_NEEDED_CMD}"* ]] || echo "step ${n} must restate: ${LABEL_NEEDED_CMD}"
    fi
  done
  # Step 4's only label-call text is its prohibition: with it removed, none remains.
  s4="${stepnorm[4]//"${STEP4_PROHIBITION}"/}"
  if [[ "${s4}" == *"${LABEL_NEEDED_CMD}"* ]]; then
    echo "step 4 must apply no input-needed label call: only its prohibition sentence may name it"
  fi
  # Step 8 (the non-blocking audit comment) never restores or swaps labels.
  if [[ "${stepnorm[8]}" == *"${LABEL_NEEDED_CMD}"* ]]; then
    echo "step 8 (non-blocking) must not restore or swap labels"
  fi

  # Retired wording stays gone.
  for retired in "${SECTION_RETIRED[@]}"; do
    has_ws "${section}" "${retired}" && echo "retired wording present: [${retired}]"
  done

  # Table-driven pins, the adjacent restore pair per step, and the step-citation
  # convention (every step cited as this section's or a named section's).
  _pane_step_pin_problems stepnorm
  _pane_restate_problems stepnorm
  _pane_section_pin_problems "${section}"
  _uncited_step_problems "${section}"
  return 0
}
check_pane_section() { _check_pane_section "$@" && echo "${SENTINEL}"; return 0; }

# check_inventory <inventory-section> <pane-section> — each HS-P row must name the
# step that actually cites its ID, and carry the right Restoring column. Pure.
_check_inventory() {
  local inv="$1" section="$2" steps id n row rowstep restoring c cited re
  local -a stepnorm=()
  if [[ -z "${inv}" ]]; then
    echo "inventory section is empty or missing"
    return 0
  fi
  steps="$(extract_steps "${section}")"
  build_stepnorm "${steps}" stepnorm
  re='## Pane Stop Question` step ([0-9]+) \|'
  for id in "${HS_P_IDS[@]}"; do
    n="$(printf '%s\n' "${inv}" | grep -cE "^\\| ${id} \\| \`## Pane Stop Question\` step [0-9]+ \\|")"
    if [[ "${n}" -ne 1 ]]; then
      echo "${id} must have exactly one row naming ## Pane Stop Question and its step (found ${n})"
      continue
    fi
    row="$(printf '%s\n' "${inv}" | grep -E "^\\| ${id} \\| ")"
    if [[ ! "${row}" =~ ${re} ]]; then
      echo "${id} row: could not read its step number"
      continue
    fi
    rowstep="${BASH_REMATCH[1]}"
    cited=-1
    for c in 0 1 2 3 4 5 6 7 8 9 10; do
      if [[ "${stepnorm[c]}" == *"(${id})"* ]]; then
        cited="${c}"
      fi
    done
    if [[ "${cited}" -lt 0 ]]; then
      echo "${id} is not cited by any step of ## Pane Stop Question"
    elif [[ "${cited}" -ne "${rowstep}" ]]; then
      echo "${id} row names step ${rowstep}, but step ${cited} is the step that cites it"
    fi
    row="${row% |}"
    restoring="${row##* | }"
    case "${id}" in
      HS-P0|HS-P1)
        [[ "${restoring}" == *'A later round: Yes'* ]] || echo "${id} Restoring column must say a later round restores (A later round: Yes)"
        [[ "${restoring}" == *'Sizing escalation failure cleanup'* ]] || echo "${id} Restoring column must name Sizing escalation failure cleanup for the round-1 case"
        ;;
      *)
        [[ "${restoring}" == Yes* ]] || echo "${id} Restoring column must be Yes (found: ${restoring:0:40})"
        ;;
    esac
  done
  return 0
}
check_inventory() { _check_inventory "$@" && echo "${SENTINEL}"; return 0; }

# SKILL_PINS: "<literal>${US}<message>" — implement/SKILL.md's pane sentences.
SKILL_PINS=(
  'Phase 1'"'"'s `## Pane Stop Question` is the one lean-planning path that asks in the pane'"${US}Interaction rule must carve out the pane stop question"
  'it applies only in a lean ticket-mode session whose Step D resolved `stopQuestions` to `pane` (`CENCI_STOP_QUESTIONS` exactly `pane` beside the dispatch pin)'"${US}Interaction rule exception must be scoped to a resolved pane mode, not to dispatch"
  'only after the anchored draft and the ticket question are posted and the stage is recorded (`cenci pipeline await-input <id>`)'"${US}Interaction rule exception must say the stage is recorded first"
  'with `CENCI_STOP_QUESTIONS=pane` this shape does not end the session'"${US}shape (3) must note the pane continuation"
  'on a hard stop after the draft exists it restores `Input Needed` through `## Restore Awaiting-Input State` and ends like this shape'"${US}shape (3) must scope the restore to stops after the draft exists"
  'a round-1 mint or draft-assembly stop (no valid draft yet) restores nothing'"${US}shape (3) must name the round-1 non-restoring stops"
  'A third continuation: when `stopQuestions` is `pane`'"${US}shape (2) must note the pane continuation into Phase 2"
  'A genuine sizing hard stop has no question to ask in the pane, so its parked notice keeps this shape unchanged.'"${US}shape (3) must keep a sizing hard stop's parked notice on the ticket path"
  '`CENCI_STOP_QUESTIONS=pane` (`dispatch.repos[].stopQuestions`) separately moves a lean dispatched session'"'"'s stop questions into its pane'"${US}planning.autonomy bullet must mention the separate stop-question channel"
  'A draft written by `## Pane Stop Question` whose session died resumes like any other awaiting-input draft; a `<!-- cenci-pane-answer -->` comment is cenci-authored and is never an answer.'"${US}Plan Verification awaiting-input branch must note pane drafts and the audit comment"
  'A phase'"'"'s defined unattended path takes precedence for the session it covers'"${US}Interaction rule's existing sentence must survive"
)
SKILL_RETIRED='on any hard stop it restores `Input Needed`'
SKILL_RETIRED_SCOPE='only when `CENCI_STOP_QUESTIONS` is exactly `pane` in a dispatched lean ticket-mode session'

# replay_pin_table <label> <content> <entry>... — replays a
# check_pins_on table once per entry with that entry's literal removed from the
# content; each replay must report that literal as missing.
replay_pin_table() {
  local label="$1" content="$2" entry lit
  shift 2
  for entry in "$@"; do
    lit="${entry%%"${US}"*}"
    require_problems "${label} literal removed: ${lit:0:60}" "required text missing: [${lit}]" \
      "$(check_pins_on "${content//"${lit}"/}" "$@")"
  done
}

if require_doc PHASE1 "${PHASE1_REL}"; then
  L='phase-1-plan.md'

  # --- Step D (P13) ---------------------------------------------------------
  RESOLVE_SECTION="$(extract_h2_section "${PHASE1}" '## Resolve Planning Autonomy')"
  if [[ -z "${RESOLVE_SECTION}" ]]; then
    fail "${L}: could not locate '## Resolve Planning Autonomy'"
  else
    report_problems "${L} (## Resolve Planning Autonomy)" "$(check_pins_on "${RESOLVE_SECTION}" "${STEPD_PINS[@]}")"
    # Non-vacuity: every Step D pin fails when its literal is removed.
    replay_pin_table "Step D" "${RESOLVE_SECTION}" "${STEPD_PINS[@]}"
    # Step D reads only the environment: it must not re-read the repo's autonomy
    # key (paired with the heading marker so it cannot pass while Step D is gone);
    # each absence check runs its own controls on broken copies of the block.
    STEPD_BLOCK="$(extract_h3_block "${RESOLVE_SECTION}" "${STEPD_HEADING}" "${STEPD_NEXT_HEADING}")"
    report_problems "${L} Step D block" "$(check_block_present "${RESOLVE_SECTION}" "${STEPD_HEADING}" "${STEPD_NEXT_HEADING}")"
    assert_absent_with_control "${STEPD_BLOCK}" 'Resolve it **once per session**' 'planning.autonomy' "${L} Step D must not re-read the repo's planning.autonomy"
    assert_absent_with_control "${STEPD_BLOCK}" 'Resolve it **once per session**' 'cenci planning attended status' "${L} Step D must run no attended query"
    require_problems "Step D block absent (heading renamed)" "block missing: ${STEPD_HEADING}" \
      "$(check_block_present "${RESOLVE_SECTION//"${STEPD_HEADING}"/'### Renamed'}" "${STEPD_HEADING}" "${STEPD_NEXT_HEADING}")"
  fi

  # --- Routing sentences ----------------------------------------------------
  ROUTE_SECTION="$(extract_h2_section "${PHASE1}" '## Route Planner Output')"
  if [[ -z "${ROUTE_SECTION}" ]]; then
    fail "${L}: could not locate '## Route Planner Output'"
  else
    QUESTIONS_BULLET="$(extract_bullet "${ROUTE_SECTION}" '- If questions exist and are not "None":')"
    if [[ -z "${QUESTIONS_BULLET}" ]]; then
      fail "${L} (## Route Planner Output): could not locate the questions-exist bullet"
    else
      assert_contains_ws "${QUESTIONS_BULLET}" "${ROUTE_PANE}" "${L} questions-exist bullet must route pane mode to ## Pane Stop Question"
      assert_contains_ws "${QUESTIONS_BULLET}" 'a `stopQuestions` of `ticket` keeps this route unchanged' "${L} questions-exist bullet must keep the ticket route for every other value"
    fi
    # P3: the no-questions bullet still routes to the Lean Approval Path and
    # carries no stopQuestions token.
    LEAN_BULLET="$(extract_bullet "${ROUTE_SECTION}" '- **Lean mode (`resolvedAutonomy` is `lean`), `## Clarifying Questions` is `None`, and `escalated` was never set this session**')"
    if [[ -z "${LEAN_BULLET}" ]]; then
      fail "${L} (## Route Planner Output): could not locate the Lean Approval routing bullet"
    else
      assert_contains_ws "${LEAN_BULLET}" 'go to `## Lean Approval Path` above instead of `## New Plan`' "${L} P3: the no-questions lean bullet must still route to ## Lean Approval Path"
      assert_absent_with_control "${LEAN_BULLET}" 'go to `## Lean Approval Path` above' 'stopQuestions' "${L} P3: the Lean Approval routing bullet must carry no stopQuestions token"
    fi
    assert_contains_ws "${ROUTE_SECTION}" "${SPLIT_PANE}" "${L} Split Gate lean-ticket branch must route pane mode to ## Pane Stop Question after the parent-feedback write"
    assert_contains_ws "${ROUTE_SECTION}" 'with `ticket` this branch is unchanged' "${L} Split Gate lean-ticket branch must keep the ticket route for every other value"
    assert_contains_ws "${ROUTE_SECTION}" 'with exactly the offers of its stop kind above — an ordinary soft gate'"'"'s `Proceed as a single PR` and `Stop`, or an eligible original-M correction'"'"'s `Accept corrected L — keep the original scope` and `Stop`' "${L} Split Gate pane exception must ask exactly the lean option set of each stop kind"
    assert_contains_ws "${ROUTE_SECTION}" 'A genuine hard stop has no question to ask in the pane, so it never goes to `## Pane Stop Question` in either mode: it posts the parked notice below through `## Unattended Escalation Path`' "${L} Split Gate pane exception must keep a hard stop's parked notice on the ticket path"
    # The parent-feedback write still runs first: its sentence precedes the pane exception.
    FB_OFF="$(offset_of "${ROUTE_SECTION}" 'run the **Feedback to the parent** write above unconditionally, immediately before this branch routes')"
    PANE_OFF="$(offset_of "${ROUTE_SECTION}" "${SPLIT_PANE}")"
    if [[ "${FB_OFF}" -lt 0 || "${PANE_OFF}" -lt 0 || "${FB_OFF}" -ge "${PANE_OFF}" ]]; then
      fail "${L} Split Gate: the parent-feedback write sentence must precede the pane exception (feedback=${FB_OFF} pane=${PANE_OFF})"
    fi
  fi

  LEAN_SECTION="$(extract_h2_section "${PHASE1}" '## Lean Approval Path')"
  if [[ -z "${LEAN_SECTION}" ]]; then
    fail "${L}: could not locate '## Lean Approval Path'"
  else
    assert_absent_with_control "${LEAN_SECTION}" 'Entry conditions (all must hold' 'stopQuestions' "${L} P3: ## Lean Approval Path must stay unchanged (no stopQuestions token)"
    assert_absent_with_control "${LEAN_SECTION}" 'Entry conditions (all must hold' 'Pane Stop Question' "${L} P3: ## Lean Approval Path must not reference the pane section"
  fi

  UNATTENDED_SECTION="$(extract_h2_section "${PHASE1}" '## Unattended Escalation Path')"
  if [[ -z "${UNATTENDED_SECTION}" ]]; then
    fail "${L}: could not locate '## Unattended Escalation Path'"
  else
    assert_contains_ws "${UNATTENDED_SECTION}" "${ENTRY_CARVEOUT}" "${L} Unattended Escalation Path Entry must carve out pane mode"
    assert_contains_ws "${UNATTENDED_SECTION}" 'every other value keeps this path exactly as written' "${L} Entry carve-out must keep the ticket path for every other value"
  fi

  NEWPLAN_SECTION="$(extract_h2_section "${PHASE1}" '## New Plan')"
  if [[ -z "${NEWPLAN_SECTION}" ]]; then
    fail "${L}: could not locate '## New Plan'"
  else
    assert_contains_ws "${NEWPLAN_SECTION}" "${NEWPLAN_EXCEPTION}" "${L} ## New Plan's Never-begin-Phase-2 rule must name the pane exception"
  fi

  # A pane answer is never size acceptance: every site that builds `### Size
  # Acceptance` restates the identical sentence (#979), adjacent to the text that
  # names the human-acceptance sources, and the sentence's count per section is
  # pinned so a dropped or stray restatement fails.
  RESUME_SECTION="$(extract_h2_section "${PHASE1}" '## Resume From Draft')"
  ACCEPT_ROUTE_PINS=(
    'a saved plan with verifiable approval provenance. '"${PANE_NOT_ACCEPTANCE}${US}the sizing paragraph that looks for supplied human acceptance must say a pane answer is not acceptance"
    'Never fabricate approval provenance. '"${PANE_NOT_ACCEPTANCE}, so it never fills the \`Human approval:\` line${US}the Size Acceptance record's Human approval line must say a pane answer never fills it"
  )
  ACCEPT_RESUME_PINS=(
    'the answer'"'"'s identity/permission checks in steps 2–3 remain mandatory. '"${PANE_NOT_ACCEPTANCE}${US}Resume From Draft's sizing decision must say a pane answer is not acceptance"
  )
  if [[ -z "${ROUTE_SECTION}" ]]; then
    fail "${L}: could not locate '## Route Planner Output' for the Size Acceptance sites"
  else
    report_problems "${L} (## Route Planner Output Size Acceptance sites)" "$(check_pins_on "${ROUTE_SECTION}" "${ACCEPT_ROUTE_PINS[@]}")"
    report_problems "${L} (## Route Planner Output Size Acceptance count)" "$(check_occurrences "${ROUTE_SECTION}" "${PANE_NOT_ACCEPTANCE}" 2)"
    require_problems "a Size Acceptance restatement dropped from ## Route Planner Output" "expected 2 occurrence(s)" \
      "$(check_occurrences "${ROUTE_SECTION/"${PANE_NOT_ACCEPTANCE}"/}" "${PANE_NOT_ACCEPTANCE}" 2)"
    replay_pin_table "Route Planner Output Size Acceptance" "${ROUTE_SECTION}" "${ACCEPT_ROUTE_PINS[@]}"
  fi
  if [[ -z "${RESUME_SECTION}" ]]; then
    fail "${L}: could not locate '## Resume From Draft' for the Size Acceptance sites"
  else
    report_problems "${L} (## Resume From Draft Size Acceptance site)" "$(check_pins_on "${RESUME_SECTION}" "${ACCEPT_RESUME_PINS[@]}")"
    report_problems "${L} (## Resume From Draft Size Acceptance count)" "$(check_occurrences "${RESUME_SECTION}" "${PANE_NOT_ACCEPTANCE}" 1)"
    require_problems "the Size Acceptance restatement dropped from ## Resume From Draft" "expected 1 occurrence(s)" \
      "$(check_occurrences "${RESUME_SECTION//"${PANE_NOT_ACCEPTANCE}"/}" "${PANE_NOT_ACCEPTANCE}" 1)"
    replay_pin_table "Resume From Draft Size Acceptance" "${RESUME_SECTION}" "${ACCEPT_RESUME_PINS[@]}"
  fi

  HANDOFF_SECTION="$(extract_h2_section "${PHASE1}" '## Plan-only handoff')"
  if [[ -z "${HANDOFF_SECTION}" ]]; then
    fail "${L}: could not locate '## Plan-only handoff'"
  else
    assert_contains_ws "${HANDOFF_SECTION}" "${PLANONLY_NOTE}" "${L} Plan-only handoff must note the pane-answered plan"
    assert_contains_ws "${HANDOFF_SECTION}" 'the plain `cenci pipeline label <id> --transition planned` with no keep-Working flag, never Phase 2' "${L} Plan-only handoff pane note must use the plain planned label and never Phase 2"
    # flow/codex/workflows.test.sh forbids the keep-Working flag anywhere in this
    # section ("plan-only never retains Working"); pair with the note's presence.
    assert_absent_with_control "${HANDOFF_SECTION}" "${PLANONLY_NOTE}" '--trivial' "${L} Plan-only handoff must never name the keep-Working flag"
  fi

  # --- Restatement sites that count the escalating sections (#979) ----------
  INVENTORY_SECTION="$(extract_h2_section "${PHASE1}" '## Hard-Stop Inventory')"
  RESTORE_SECTION="$(extract_h2_section "${PHASE1}" "${RESTORE_NAME}")"
  ANCHOR_SECTION="$(extract_h2_section "${PHASE1}" '## Escalation Anchor')"
  PANE_SECTION="$(extract_h2_section "${PHASE1}" '## Pane Stop Question')"

  if [[ -z "${INVENTORY_SECTION}" ]]; then
    fail "${L}: could not locate '## Hard-Stop Inventory'"
  else
    report_problems "${L} (## Hard-Stop Inventory)" "$(check_pins_on "${INVENTORY_SECTION}" "${INVENTORY_SITE_PINS[@]}")"
    assert_absent_with_control "${INVENTORY_SECTION}" 'across the four escalating sections below' "${INVENTORY_RETIRED}" "${L} (## Hard-Stop Inventory) must not keep the stale three-section count"
    assert_absent_with_control "${INVENTORY_SECTION}" 'The recovery differs by call' "${INVENTORY_STEP7_RETIRED}" "${L} (## Hard-Stop Inventory) must not claim the reconciler retry covers a failed plan call"
    replay_pin_table "Hard-Stop Inventory" "${INVENTORY_SECTION}" "${INVENTORY_SITE_PINS[@]}"
    if [[ -n "${PANE_SECTION}" ]]; then
      report_problems "${L} (## Hard-Stop Inventory rows)" "$(check_inventory "${INVENTORY_SECTION}" "${PANE_SECTION}")"
    fi
  fi

  if [[ -z "${RESTORE_SECTION}" ]]; then
    fail "${L}: could not locate '${RESTORE_NAME}'"
  else
    report_problems "${L} (${RESTORE_NAME})" "$(check_pins_on "${RESTORE_SECTION}" "${RESTORE_SITE_PINS[@]}")"
    replay_pin_table "Restore Awaiting-Input State" "${RESTORE_SECTION}" "${RESTORE_SITE_PINS[@]}"
  fi

  if [[ -z "${ANCHOR_SECTION}" ]]; then
    fail "${L}: could not locate '## Escalation Anchor'"
  else
    report_problems "${L} (## Escalation Anchor)" "$(check_pins_on "${ANCHOR_SECTION}" "${ANCHOR_SITE_PINS[@]}")"
    assert_absent_with_control "${ANCHOR_SECTION}" 'at each of those five call sites' "${ANCHOR_RETIRED}" "${L} (## Escalation Anchor) must not keep the stale four-call-site count"
    replay_pin_table "Escalation Anchor" "${ANCHOR_SECTION}" "${ANCHOR_SITE_PINS[@]}"
  fi

  # Control: the inventory's step column must follow the step that cites the ID.
  if [[ -n "${INVENTORY_SECTION}" && -n "${PANE_SECTION}" ]]; then
    require_problems "HS-P7's row naming step 8 instead of step 7" "HS-P7 row names step 8, but step 7 is the step that cites it" \
      "$(check_inventory "${INVENTORY_SECTION/'| HS-P7 | `## Pane Stop Question` step 7 |'/'| HS-P7 | `## Pane Stop Question` step 8 |'}" "${PANE_SECTION}")"
    require_problems "HS-P4's Restoring column saying No" "HS-P4 Restoring column must be Yes" \
      "$(check_inventory "${INVENTORY_SECTION/'| Yes — the failing call is'/'| No — the failing call is'}" "${PANE_SECTION}")"
    require_problems "HS-P0's later-round restore dropped" "HS-P0 Restoring column must say a later round restores" \
      "$(check_inventory "${INVENTORY_SECTION//'A later round: Yes'/'A later round: No'}" "${PANE_SECTION}")"
    require_problems "an HS-P row missing" "HS-P3 must have exactly one row" \
      "$(check_inventory "${INVENTORY_SECTION//'| HS-P3 |'/'| HS-X3 |'}" "${PANE_SECTION}")"
    require_problems "an empty inventory" "inventory section is empty or missing" \
      "$(check_inventory "" "${PANE_SECTION}")"
  fi

  # --- ## Pane Stop Question ------------------------------------------------
  if [[ -z "${PANE_SECTION}" ]]; then
    fail "${L}: could not locate '## Pane Stop Question'"
  else
    report_problems "${L} (## Pane Stop Question)" "$(check_pane_section "${PANE_SECTION}")"

    # Non-vacuity controls: the same check on deliberately broken in-memory copies
    # must report the message each mutation exists to provoke.
    require_problems "AskUserQuestion removed" "AskUserQuestion is never used in the steps" \
      "$(check_pane_section "${PANE_SECTION//'`AskUserQuestion`'/'`ask`'}")"
    require_problems "an early AskUserQuestion before the stage is recorded" "AskUserQuestion is mentioned before the stage is recorded" \
      "$(check_pane_section "${PANE_SECTION/'0. **Mint'/'0. stray `AskUserQuestion` text. **Mint'}")"
    require_problems "an input-needed label call before the ask outside a restoring stop" "input-needed label call before AskUserQuestion outside a restoring stop" \
      "$(check_pane_section "${PANE_SECTION/'0. **Mint'/'0. Run `cenci pipeline label <id> --transition input-needed` now. **Mint'}")"
    require_problems "an input-needed label call sharing a sentence with the restore routine's name" "input-needed label call before AskUserQuestion outside a restoring stop" \
      "$(check_pane_section "${PANE_SECTION/'0. **Mint'/'0. After ## Restore Awaiting-Input State, apply `cenci pipeline label <id> --transition input-needed` now. **Mint'}")"
    require_problems "an unconditional input-needed label call added to step 4" "step 4 must apply no input-needed label call" \
      "$(check_pane_section "${PANE_SECTION/'**Record the stage (HS-P4).**'/'**Record the stage (HS-P4).** Then run `cenci pipeline label <id> --transition input-needed`.'}")"
    # A restoring step must restate the label command itself: a prohibition
    # sentence that merely names it (step 1's) must not satisfy the check.
    STEP1_RESTORE='**If a later round'"'"'s write or its verifying re-read fails**: run `## Restore Awaiting-Input State`'"'"'s two commands — `cenci pipeline await-input <id>` then `cenci pipeline label <id> --transition input-needed` —'
    STEP1_RESTORE_MUT='**If a later round'"'"'s write or its verifying re-read fails**: run `cenci pipeline await-input <id>` —'
    if [[ "${PANE_SECTION}" != *"${STEP1_RESTORE}"* ]]; then
      fail "non-vacuity control 'step 1 label command removed': step 1's later-round restore sentence is not in the section"
    else
      require_problems "step 1's label command removed (its prohibition still names it)" "step 1 must restate: ${LABEL_NEEDED_CMD}" \
        "$(check_pane_section "${PANE_SECTION/"${STEP1_RESTORE}"/"${STEP1_RESTORE_MUT}"}")"
    fi
    require_problems "step 0's label command removed" "step 0 must restate: ${LABEL_NEEDED_CMD}" \
      "$(check_pane_section "${PANE_SECTION/"${RESTATE_PAIR}"/"\`${AWAIT_CMD}\`"}")"
    require_problems "an HS-U token cited in the section" "section cites an HS-[UAR] token (HS-U2)" \
      "$(check_pane_section "${PANE_SECTION}"$'\n'"See HS-U2.")"
    require_problems "an HS-P id missing" "HS-P3 must be cited exactly once as a step ID (found 0)" \
      "$(check_pane_section "${PANE_SECTION//'(HS-P3)'/'(HS-X3)'}")"
    require_problems "an HS-P id cited twice" "HS-P3 must be cited exactly once as a step ID (found 2)" \
      "$(check_pane_section "${PANE_SECTION}"$'\n'"Again (HS-P3) here.")"
    require_problems "the restore routine unnamed in a restoring step" "must name ${RESTORE_NAME}" \
      "$(check_pane_section "${PANE_SECTION//"${RESTORE_NAME}"/'## Something Else'}")"
    SWAPPED="${PANE_SECTION/'**Re-verify the draft (HS-P7).**'/'**SWAP-TMP**'}"
    SWAPPED="${SWAPPED/'**Post the audit comment.**'/'**Re-verify the draft (HS-P7).**'}"
    SWAPPED="${SWAPPED/'**SWAP-TMP**'/'**Post the audit comment.**'}"
    require_problems "the audit comment posted before the re-verification (headings swapped)" "step heading out of order" \
      "$(check_pane_section "${SWAPPED}")"
    require_problems "an empty section" "section is empty or missing" "$(check_pane_section "")"
    require_problems "a section without numbered steps" "no numbered steps found" "$(check_pane_section "## Pane Stop Question"$'\n'"prose only")"

    # Step-citation convention: a bare `step N` is reported, whichever numbering
    # it was meant for; every cited form stays accepted.
    require_problems "a bare step 7 citation appended" "uncited step reference: [step 7]" \
      "$(check_pane_section "${PANE_SECTION}"$'\n'"Then step 7's planComment runs.")"
    require_problems "a bare step 5 citation replacing a Resume From Draft one" "uncited step reference: [step 5]" \
      "$(check_pane_section "${PANE_SECTION//'`## Resume From Draft` step 5: the freshness'/'step 5: the freshness'}")"
    require_problems "a bare capitalized Step 3 citation appended" "uncited step reference: [Step 3]" \
      "$(check_pane_section "${PANE_SECTION}"$'\n'"Step 3 is next.")"

    # Retired wording: each retired literal appended is reported.
    for lit in "${SECTION_RETIRED[@]}"; do
      require_problems "retired wording restored: ${lit:0:50}" "retired wording present: [${lit}]" \
        "$(check_pane_section "${PANE_SECTION}"$'\n'"${lit}")"
    done

    # Every pinned literal, removed in turn from the step that must carry it, must
    # be reported: a pin that passes on its own removal proves nothing. The
    # replay runs on the pre-split step texts, so it costs one pin pass per entry
    # and not a whole-section re-check.
    build_stepnorm "$(extract_steps "${PANE_SECTION}")" REAL_STEPNORM
    for entry in "${PANE_PINS[@]}"; do
      pstep="${entry%%"${US}"*}"
      rest="${entry#*"${US}"}"
      lit="${rest%%"${US}"*}"
      pmsg="${rest#*"${US}"}"
      MUTATED_STEPNORM=("${REAL_STEPNORM[@]}")
      MUTATED_STEPNORM[pstep]="${REAL_STEPNORM[pstep]//"${lit}"/}"
      if [[ "${MUTATED_STEPNORM[pstep]}" == "${REAL_STEPNORM[pstep]}" ]]; then
        fail "non-vacuity control 'step ${pstep} pin removed: ${lit:0:60}': the literal is not in the step it is pinned to"
        continue
      fi
      require_problems "step ${pstep} pin removed: ${lit:0:60}" "step ${pstep} ${pmsg}: [${lit}]" \
        "$(pane_step_pin_problems MUTATED_STEPNORM)"
    done

    # Every restoring stop restates the adjacent two-command pair: removing it
    # from any one step is reported for that step.
    for n in "${PAIR_STEPS[@]}"; do
      MUTATED_STEPNORM=("${REAL_STEPNORM[@]}")
      MUTATED_STEPNORM[n]="${REAL_STEPNORM[n]//"${RESTATE_PAIR}"/}"
      if [[ "${MUTATED_STEPNORM[n]}" == "${REAL_STEPNORM[n]}" ]]; then
        fail "non-vacuity control 'step ${n} restate pair removed': the adjacent pair is not in the step"
        continue
      fi
      require_problems "step ${n} restate pair removed" "step ${n} must restate the adjacent two-command pair" \
        "$(pane_restate_problems MUTATED_STEPNORM)"
    done
    # A prohibition sentence that merely names both commands is not a restatement.
    MUTATED_STEPNORM=("${REAL_STEPNORM[@]}")
    MUTATED_STEPNORM[1]="${REAL_STEPNORM[1]//"${RESTATE_PAIR}"/}"
    MUTATED_STEPNORM[1]+=" ${STEP1_PROHIBITION}"
    require_problems "step 1 pair replaced by a prohibition sentence" "step 1 must restate the adjacent two-command pair" \
      "$(pane_restate_problems MUTATED_STEPNORM)"

    for entry in "${PANE_SECTION_PINS[@]}"; do
      lit="${entry%%"${US}"*}"
      require_problems "section pin removed: ${lit:0:60}" "[${lit}]" \
        "$(pane_section_pin_problems "${PANE_SECTION//"${lit}"/}")"
    done
    # The procedure's ordered chain is checked in full on a few representative
    # removals (the re-verification, the audit marker and the opening mint).
    for lit in 'cenci pipeline plan-check <id>' '<!-- cenci-pane-answer -->' 'openssl rand -hex 16'; do
      require_problems "ordered literal removed: ${lit:0:60}" "ordered literal missing: ${lit}" \
        "$(check_pane_section "${PANE_SECTION//"${lit}"/}")"
    done
  fi
fi

# =====================================================================
# SKILL.md and codex.md
# =====================================================================
SKILL_REL="skills/implement/SKILL.md"
if require_doc IMPLEMENT_SKILL "${SKILL_REL}"; then
  report_problems "implement/SKILL.md" "$(check_pins_on "${IMPLEMENT_SKILL}" "${SKILL_PINS[@]}")"
  assert_absent_with_control "${IMPLEMENT_SKILL}" 'a round-1 mint or draft-assembly stop (no valid draft yet) restores nothing' "${SKILL_RETIRED}" "implement/SKILL.md shape (3) must not claim every hard stop restores Input Needed"
  assert_absent_with_control "${IMPLEMENT_SKILL}" 'only after the anchored draft and the ticket question are posted' "${SKILL_RETIRED_SCOPE}" "implement/SKILL.md Interaction rule must not scope the exception to a dispatched session"
  replay_pin_table "SKILL.md" "${IMPLEMENT_SKILL}" "${SKILL_PINS[@]}"
fi

CODEX_REL="skills/implement/codex.md"
if require_doc IMPLEMENT_CODEX "${CODEX_REL}"; then
  assert_contains_ws "${IMPLEMENT_CODEX}" 'Ignore Phase 1'"'"'s Step D: `stopQuestions` is always `ticket` here, so `## Pane Stop Question` never runs and the lane never calls a client-input tool.' \
    "implement/codex.md Dispatched plan-only branch must ignore Step D"
fi

# =====================================================================
# phase-2-worktree.md — the Gate Check's fourth entrance. A pane-answered plan
# finalized by `## Pane Stop Question` continues into Phase 2 in the same session
# (no new dispatch pass), so the gate must admit it by name while still refusing
# a plan written by `## New Plan` this session.
# =====================================================================
PHASE2_REL="skills/implement/phases/phase-2-worktree.md"
GATE_PINS=(
  '- (d) Phase 1'"'"'s `## Pane Stop Question` finalized a `lean-resumed` or `lean-decided` plan this session and set `hasPlanFile = true`'"${US}Gate Check must add case (d) for a pane-answered plan to the Phase 2 runs-when list"
  'never under `planOnly`, where that section ends through Plan-only handoff and `hasPlanFile` stays unset'"${US}Gate Check case (d) must exclude planOnly"
  'In all four cases a plan file exists on disk and `hasPlanFile` is true'"${US}Gate Check invariant sentence must count the four cases"
  'A plan file written by Phase 1'"'"'s `## New Plan` branch in the current session does NOT satisfy this gate'"${US}Gate Check must keep New Plan alone from satisfying the gate"
  'or `## Pane Stop Question` finalized a pane-answered plan this session.'"${US}Gate Check Verify item 1 must admit a pane-answered plan"
)
GATE_RETIRED='In all three cases'
if require_doc PHASE2 "${PHASE2_REL}"; then
  GATE_SECTION="$(extract_h2_section "${PHASE2}" '## Gate Check')"
  if [[ -z "${GATE_SECTION}" ]]; then
    fail "phase-2-worktree.md: could not locate '## Gate Check'"
  else
    report_problems "phase-2-worktree.md (## Gate Check)" "$(check_pins_on "${GATE_SECTION}" "${GATE_PINS[@]}")"
    assert_absent_with_control "${GATE_SECTION}" 'In all four cases' "${GATE_RETIRED}" "phase-2-worktree.md (## Gate Check) must not keep the stale three-case count"
    replay_pin_table "Phase 2 Gate Check" "${GATE_SECTION}" "${GATE_PINS[@]}"
  fi
fi

# =====================================================================
# docs/autonomous-loop.md — the user-visible claims the stop reports back. The
# retry/repeat wording must say the one true thing the procedure says.
# =====================================================================
LOOP_REL="../docs/autonomous-loop.md"
LOOP_PINS=(
  'before it finalized the plan, no plan uses that pane answer'"${US}autonomous-loop.md must scope \"no plan uses that pane answer\" to a stop before the plan was finalized"
  'When a later round of questions stops the session, the stop report also says an earlier round'"'"'s filtered answers may already be recorded in `### Decisions`.'"${US}autonomous-loop.md must say a later-round stop reports the earlier rounds' possibly recorded answers"
  'a retry inside the same session appends an identical entry, which is skipped, but a reply on the ticket with a different answer to the same question may add a second entry beside the pane-sourced one'"${US}autonomous-loop.md must state the true idempotency: an identical retry is skipped, a differing reply may add a second entry"
  'The marker is a provenance note that also keeps the entry out of reuse: a pane-marked entry carries no `(answer comment <id>)` suffix and is never adopted across tickets by a sibling'"'"'s or parent'"'"'s planning run'"${US}autonomous-loop.md must say the suffix is a provenance marker that keeps a pane-marked entry out of cross-ticket reuse (#1691)"
  'it stops with `Working` still applied and the plan finalized and authorized; the reconciler heals the label, so nothing needs repeating'"${US}autonomous-loop.md must describe the Planned-label failure stop"
  'for the rest of the session, implementation and the pull request included, it is never quoted, summarized or passed on to a subagent, commit message, pull request or comment; only the plan'"'"'s filtered form is used'"${US}autonomous-loop.md must carry the rest-of-session raw-answer limit"
)
LOOP_RETIRED='may stay as the recorded one'
if require_doc LOOP_DOC "${LOOP_REL}"; then
  report_problems "docs/autonomous-loop.md (pane claims)" "$(check_pins_on "${LOOP_DOC}" "${LOOP_PINS[@]}")"
  assert_absent_with_control "${LOOP_DOC}" 'a retry inside the same session appends an identical entry' "${LOOP_RETIRED}" "docs/autonomous-loop.md must not keep the question-keyed idempotency claim"
  replay_pin_table "autonomous-loop.md" "${LOOP_DOC}" "${LOOP_PINS[@]}"
fi

# =====================================================================
# phase-9-pr.md (P15)
# =====================================================================
PHASE9_REL="skills/implement/phases/phase-9-pr.md"
PHASE9_CITATION='Phase 1'"'"'s `## Pane Stop Question` step 8 (a non-blocking write like the decision comment'
PHASE9_STALE_CITATION='`## Pane Stop Question` step 7'
if require_doc PHASE9 "${PHASE9_REL}"; then
  assert_contains_ws "${PHASE9}" 'When the plan file'"'"'s `## Q&A from Planning` carries the line `pane-answer audit comment: not posted`, add to `## Notes`:' \
    "phase-9-pr.md must turn the plan's audit-failure Q&A line into a ## Notes line"
  assert_contains_ws "${PHASE9}" 'Pane-answer audit comment not posted — the pane answer was applied' \
    "phase-9-pr.md ## Notes line must say the pane answer was still applied"
  assert_contains_ws "${PHASE9}" 'read the plan file this run implements and check for that exact line' \
    "phase-9-pr.md must detect the Q&A line from the plan file deterministically"
  # The audit comment is the pane section's step 8 (the non-blocking write); step 7
  # is the read-only re-verification (finding: a renumbering must fail this pin).
  assert_contains_ws "${PHASE9}" "${PHASE9_CITATION}" \
    "phase-9-pr.md must cite the pane audit comment as Phase 1's ## Pane Stop Question step 8"
  assert_absent_with_control "${PHASE9}" "${PHASE9_CITATION}" "${PHASE9_STALE_CITATION}" \
    "phase-9-pr.md must not cite the pane audit comment as step 7 (the re-verification)"
fi

echo "pane-question-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
