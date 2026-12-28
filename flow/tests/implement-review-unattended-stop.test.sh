#!/usr/bin/env bash
# Tests documentation-contract coverage for #1629: an unattended session never
# stalls on a review-stage question in the pane, and a criterion only the opened
# PR can prove (`pending-pr`) is carried into the PR as a pending item that
# holds an `automerge:ok` merge.
#
# Background (the bug this pins): a session launched by `cenci dispatch` runs
# unattended, yet Phase 6 + 7's error gates stopped to ask via AskUserQuestion
# with no unattended branch -- nothing was posted on the ticket and no `Input
# Needed` label was set. Separately, a criterion only the PR could prove (CI on
# the PR head, PR-body content) was graded `partial` and failed the pre-PR check
# forever.
#
# Fixture-free, grep-based idiom of flow/tests/implement-rebase-conflict-routing.test.sh:
# every asserted marker sits on ONE source line (docs/shell-scripting-gotchas.md
# rule 10), section extraction scopes the assertions, and the reachability check
# asserts a minimum match count so it cannot pass vacuously. The verdict script's
# own behavior is covered by flow/tests/acceptance-verdict.test.sh. Auto-discovered
# by scripts/run-checks.sh.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve repository directory." >&2; exit 2; }

PHASE1_PLAN="${FLOW_DIR}/skills/implement/phases/phase-1-plan.md"
PHASE67="${FLOW_DIR}/skills/implement/phases/phase-6-7-review.md"
PHASE9_PR="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
SKILL_MD="${FLOW_DIR}/skills/implement/SKILL.md"
CODEX_MD="${FLOW_DIR}/skills/implement/codex.md"
HOLD_SCRIPT="${FLOW_DIR}/skills/implement/scripts/accepted-size-hold.sh"
ATTRIBUTION_DOC="${FLOW_DIR}/docs/comment-attribution.md"
BOARD_LABELS_DOC="${FLOW_DIR}/docs/board-labels.md"
LOOP_DOC="${REPO_DIR}/docs/autonomous-loop.md"

STOP_HEADING='## Unattended Review Stop'
STOP_POINTER='Unattended Review Stop'

failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

assert_contains() {
  # $1=haystack $2=needle $3=description
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -n "$1" ]] || { fail "$3: empty haystack"; return; }
  grep -qF -- "$2" <<<"$1" || fail "$3 (expected to contain: $2)"
}

assert_lacks() {
  # $1=haystack $2=needle $3=description -- an empty haystack never passes.
  [[ -n "$2" ]] || { fail "$3: empty needle"; return; }
  [[ -n "$1" ]] || { fail "$3: empty haystack"; return; }
  grep -qF -- "$2" <<<"$1" && fail "$3 (expected to NOT contain: $2)"
  return 0
}

extract_section() {
  # $1=file $2=exact heading (any `#` depth) -- prints the heading's body up to
  # the next heading of the same or a shallower depth, ignoring `#` lines inside
  # fenced code blocks. Prints nothing when the file or heading is missing.
  [[ -f "$1" ]] || return 0
  awk -v h="$2" '
    BEGIN { n = match(h, /[^#]/) - 1 }
    /^```/ { if (on) infence = !infence }
    $0 == h && !on { on = 1; next }
    on && !infence && /^#+ / { m = match($0, /[^#]/) - 1; if (m <= n) exit }
    on { print }
  ' "$1"
}

line_in() {
  # $1=text $2=literal marker -- prints the first line of the text containing it.
  grep -m1 -F -- "$2" <<<"$1" || true
}

require_file() {
  # $1=var name $2=file
  [[ -f "$2" ]] || { fail "file not found: $2"; printf -v "$1" '%s' ""; return 1; }
  printf -v "$1" '%s' "$(cat "$2")"
}

require_file PHASE67_CONTENT "${PHASE67}"
require_file PHASE9_CONTENT "${PHASE9_PR}"
require_file PHASE1_CONTENT "${PHASE1_PLAN}"
require_file SKILL_CONTENT "${SKILL_MD}"
require_file CODEX_CONTENT "${CODEX_MD}"
require_file HOLD_CONTENT "${HOLD_SCRIPT}"
require_file ATTR_CONTENT "${ATTRIBUTION_DOC}"
require_file LABELS_CONTENT "${BOARD_LABELS_DOC}"
require_file LOOP_CONTENT "${LOOP_DOC}"

STOP="$(extract_section "${PHASE67}" "${STOP_HEADING}")"

# 1. The unattended predicate is defined once, in Phase 6 + 7, as Unattended() does.
assert_contains "${PHASE67_CONTENT}" "${STOP_HEADING}" \
  "phase-6-7-review.md must define ${STOP_HEADING}"
assert_contains "${STOP}" 'A session is unattended when `CENCI_ATTENDED` is exactly `0` **and** `CENCI_ATTENDED_ORIGIN` is not `host-config`' \
  "the predicate must be CENCI_ATTENDED exactly 0 and origin not host-config"
assert_contains "${STOP}" '`watch/internal/pipeline/authorization.go`'"'"'s `Unattended()`' \
  "the predicate must name the Go rule it mirrors"
assert_contains "${STOP}" 'The predicate is false when `CENCI_ATTENDED` is absent or `1`, and when it is `0` with origin `host-config`' \
  "the predicate's false cases must be absent, 1, and 0 with host-config origin"
assert_contains "${STOP}" '`CENCI_ATTENDED=0` with origin `config-unreadable` is unattended' \
  "the predicate must treat config-unreadable origin as unattended"
PREDICATE_COUNT="$(grep -oF -- 'A session is unattended when' "${PHASE67}" | wc -l | tr -d '[:space:]')"
[[ "${PREDICATE_COUNT}" -eq 1 ]] || fail "the predicate must be defined exactly once in phase-6-7-review.md (found ${PREDICATE_COUNT})"
assert_lacks "${PHASE1_CONTENT}" 'Unattended Review Stop' \
  "phase-1-plan.md is not an affected component and must not name the review stop"

# 2. Attended branch: with the predicate false every gate asks as before.
assert_contains "${STOP}" 'When the predicate is false, every gate (a)–(g) still asks via `AskUserQuestion` exactly as before' \
  "the stop must state an attended session keeps every AskUserQuestion"
assert_contains "${STOP}" 'never calls `AskUserQuestion`' \
  "the stop must state it never calls AskUserQuestion"
ASK_TOTAL="$(grep -c -F -- 'AskUserQuestion' <<<"${STOP}" || true)"
ASK_ALLOWED="$(grep -F -- 'AskUserQuestion' <<<"${STOP}" | grep -c -E 'never calls `AskUserQuestion`|When the predicate is false' || true)"
if [[ "${ASK_TOTAL}" -lt 1 ]]; then
  fail "the stop section must mention AskUserQuestion (to say it never calls it); extraction may have failed"
elif [[ "${ASK_TOTAL}" -ne "${ASK_ALLOWED}" ]]; then
  fail "every AskUserQuestion mention inside ${STOP_HEADING} must be the never-calls or the attended statement (${ASK_ALLOWED} of ${ASK_TOTAL})"
fi

# 3. Gates (a)-(g) each route to the stop, individually.
declare -a GATE_NAMES=(
  '(a) second malformed acceptance table'
  '(b) acceptance still fail after two fix rounds'
  '(c) security finding with an unclear fix'
  '(d) code-review human decision'
  '(e) same issue persisting after 2 fix attempts'
  '(f) Completed-Change Verification 3-attempt hard gate'
  '(g) fix round with unclear requirements'
)
declare -a GATE_MARKERS=(
  'a second malformed output is an error gate'
  'if the verdict is still `fail`, stop at an error gate via `AskUserQuestion`'
  '- Unclear fix: ask the user via `AskUserQuestion`'
  '- Human decision: stop and ask the user via `AskUserQuestion`'
  'If the same issue persists after 2 fix attempts, escalate to the user'
  'Do not enter Phase 8 until it passes; its 3-attempt hard gate'
  '**Fix-round requirements.**'
)
for i in "${!GATE_MARKERS[@]}"; do
  gate_line="$(line_in "${PHASE67_CONTENT}" "${GATE_MARKERS[$i]}")"
  if [[ -z "${gate_line}" ]]; then
    fail "gate ${GATE_NAMES[$i]}: line not found in phase-6-7-review.md (${GATE_MARKERS[$i]})"
  else
    assert_contains "${gate_line}" "${STOP_POINTER}" "gate ${GATE_NAMES[$i]} must route to ${STOP_POINTER} when the predicate is true"
  fi
done
FIX_LINE="$(line_in "${PHASE67_CONTENT}" '**Fix-round requirements.**')"
assert_contains "${FIX_LINE}" 'phase-3-test-red.md' \
  "gate (g) must name the Phase 3 question it replaces"
assert_contains "${PHASE67_CONTENT}" 'when the predicate is true, a gate below that stops for the user takes `## Unattended Review Stop` instead' \
  "the intro must route the gates to the stop by the predicate"

# 3b. Reachability: every interactive stop OUTSIDE the section names the stop, with
#     a minimum count so a drifted phrase can never make this pass vacuously.
OUTSIDE="$(awk -v h="${STOP_HEADING}" '
  /^```/ { infence = !infence }
  $0 == h { skip = 1; next }
  skip && !infence && /^## / { skip = 0 }
  !skip { print }
' "${PHASE67}")"
INTERACTIVE_LINES="$(grep -i -E 'AskUserQuestion|stop and ask|escalate to the user' <<<"${OUTSIDE}" || true)"
INTERACTIVE_COUNT=0
[[ -n "${INTERACTIVE_LINES}" ]] && INTERACTIVE_COUNT="$(grep -c '' <<<"${INTERACTIVE_LINES}")"
if [[ "${INTERACTIVE_COUNT}" -lt 7 ]]; then
  fail "expected at least 7 interactive-stop lines outside ${STOP_HEADING} (intro, gates a, b, c, d, e, g); found ${INTERACTIVE_COUNT}"
fi
while IFS= read -r line; do
  [[ -n "${line}" ]] || continue
  grep -qF -- "${STOP_POINTER}" <<<"${line}" || fail "interactive stop lacks an unattended branch pointer: ${line:0:100}"
done <<<"${INTERACTIVE_LINES}"

# 3c. Out of scope: the setup failures stay "stop and report" with no unattended routing.
for marker in \
  'is an **authoritative hard-stop**, exactly like every other stage transition in this pipeline' \
  'treat it the same as any other unrecoverable Phase 6 + 7 setup failure: stop and report' \
  'If either capture command exits non-zero (for example, `origin/main` cannot be resolved)'; do
  setup_line="$(line_in "${PHASE67_CONTENT}" "${marker}")"
  if [[ -z "${setup_line}" ]]; then
    fail "setup-failure line not found in phase-6-7-review.md: ${marker:0:60}"
  else
    assert_lacks "${setup_line}" "${STOP_POINTER}" "setup failure must stay stop-and-report: ${marker:0:60}"
  fi
done

# 4. The routine, in order: body file, post, label, report and end.
assert_contains "${STOP}" '`${TMPDIR:-/tmp}/cenci/cenci-review-stop-<id>-<session-uuid>.md` after `mkdir -p "${TMPDIR:-/tmp}/cenci"` has been confirmed to succeed' \
  "step 1 must write a uniquely scoped body file after a verified mkdir -p"
assert_contains "${STOP}" '> 🤖 **cenci** — review-stage stop posted by `/cenci:implement` (Phase 6 + 7).' \
  "the stop comment must open with the ticket's banner line 1"
assert_contains "${STOP}" '> Dispatch does not resume this stop automatically; re-run `/cenci:implement <id>` from an attended session.' \
  "the stop comment must carry the ticket's banner line 2"
assert_contains "${STOP}" '`<!-- cenci-review-stop -->` on its own non-blockquoted line' \
  "the stop comment must carry its non-blockquoted marker"
assert_contains "${STOP}" 'gh issue comment <id> --repo <owner>/<repo> --body-file' \
  "step 2 must post with gh issue comment --body-file"
assert_contains "${STOP}" '`cenci pipeline label <id> --transition input-needed`' \
  "step 3 must swap to Input Needed"
assert_contains "${STOP}" 'Report the comment link and end the session' \
  "step 4 must report the comment link and end the session"
COMMENT_LINE="$(grep -n -m1 -F -- 'gh issue comment <id> --repo <owner>/<repo> --body-file' <<<"${STOP}" | cut -d: -f1)"
LABEL_LINE="$(grep -n -m1 -F -- '`cenci pipeline label <id> --transition input-needed`' <<<"${STOP}" | cut -d: -f1)"
END_LINE="$(grep -n -m1 -F -- 'Report the comment link and end the session' <<<"${STOP}" | cut -d: -f1)"
if [[ -z "${COMMENT_LINE}" || -z "${LABEL_LINE}" || -z "${END_LINE}" ]]; then
  fail "the stop must contain the post, the label call and the end step to order them"
elif [[ "${COMMENT_LINE}" -ge "${LABEL_LINE}" || "${LABEL_LINE}" -ge "${END_LINE}" ]]; then
  fail "the routine must run post (${COMMENT_LINE}), then label (${LABEL_LINE}), then end (${END_LINE})"
fi

# 4b. Failure edges, no de-duplication, no draft.
assert_contains "${STOP}" 'retry the post once' \
  "a failed post must be retried once"
assert_contains "${STOP}" 'if it fails again, still run step 3 and name the failed post in the session output' \
  "a post that fails twice must still apply the label and name the failed post"
assert_contains "${STOP}" 'report them and end the session without asking' \
  "label errors[] must be reported and end the session without asking"
assert_lacks "${PHASE67_CONTENT}" 'Release the stopped implementation issue' \
  "phase-6-7-review.md must not release Working on its own (a planned ticket would relaunch in a loop)"
assert_lacks "${PHASE67_CONTENT}" 'post nothing new' \
  "phase-6-7-review.md must not de-duplicate stop comments"
assert_contains "${STOP}" 'posts one new `review-stop` comment and stops again, without asking' \
  "a re-entry that hits the same gate must post one new comment and stop again"
assert_contains "${STOP}" 'never reads a ticket reply as an answer' \
  "the stop must not read ticket replies as answers"
assert_contains "${STOP}" 'writes no `awaiting-input` draft, mints no nonce and runs no `cenci pipeline await-input`' \
  "the stop must state it writes no awaiting-input draft, nonce or await-input"

# 5. Comment content rules and secrecy precedence.
assert_contains "${STOP}" 'blocking acceptance rows as `<n> [<kind>] <item> — <status>`' \
  "the comment must carry blocking acceptance rows in the ticket's shape"
assert_contains "${STOP}" 'code-review and silent-failure findings as one line each with the file or area' \
  "the comment must carry code-review and silent-failure findings one line each"
assert_contains "${STOP}" 'security findings as one neutral line plus the file or area, never exploitable detail' \
  "the comment must keep security findings abstract"
assert_contains "${STOP}" 'never file contents, configuration values, credentials or raw command output' \
  "the comment must forbid contents, config values, credentials and raw output"
assert_contains "${STOP}" 'takes precedence over carrying any finding verbatim' \
  "the comment must state secrecy precedence over verbatim findings"

# 6. Phase 6 + 7's pre-PR pass.
assert_contains "${PHASE67_CONTENT}" 'acceptance-verdict.sh" "<run-dir>/acceptance.md" --allow-pending-pr' \
  "phase 6+7's mechanical check must run with --allow-pending-pr"
assert_contains "${PHASE67_CONTENT}" 'this is the **pre-PR** pass of the implement pipeline, so the `pending-pr` status is available to it' \
  "phase 6+7 must tell the reviewer this is the pre-PR pass"
assert_contains "${PHASE67_CONTENT}" 'Record the full output' \
  "phase 6+7 must record the full verdict output into acceptance-verdict.txt"
assert_contains "${PHASE67_CONTENT}" '`pending-pr` rows never block either and never go to the implementer' \
  "phase 6+7 must keep pending-pr rows out of the fix round"

# 7. Phase 9: pending list, checklist line, hold before creation and before arming.
assert_contains "${PHASE9_CONTENT}" 'acceptance-verdict.sh" "<run-dir>/acceptance.md" --ui --allow-pending-pr' \
  "phase 9's post-gist re-run must carry --ui --allow-pending-pr"
assert_contains "${PHASE9_CONTENT}" '### Pending PR-time items' \
  "phase 9's PR body must carry a Pending PR-time items subsection under ## Acceptance"
assert_contains "${PHASE9_CONTENT}" '- [ ] PR-time (pending): <n> <item> — verify on this PR before merge' \
  "phase 9 must render each pending row as the ticket's unchecked line"
assert_contains "${PHASE9_CONTENT}" '- [ ] Acceptance: <k> PR-time item(s) pending — not mergeable on green checks alone' \
  "phase 9's checklist must carry the ticket's pending line"
assert_contains "${PHASE9_CONTENT}" 'pending rows never mask missing `ui-evidence-missing:` lines' \
  "phase 9 must say pending rows never mask missing UI evidence"
assert_contains "${PHASE9_CONTENT}" 'Acceptance: unknown (RUN_DIR lost' \
  "phase 9 must keep today's RUN_DIR-lost acceptance line"
PENDING_CHECKLIST_LINE="$(line_in "${PHASE9_CONTENT}" '<Pending acceptance checklist line')"
assert_contains "${PENDING_CHECKLIST_LINE}" '- [ ] Acceptance: <k> PR-time item(s) pending — not mergeable on green checks alone' \
  "phase 9's pending checklist line must sit on its own template line"
assert_contains "${PENDING_CHECKLIST_LINE}" 'in addition to the line above, never instead of it' \
  "phase 9's pending checklist line must be additive, so a failing acceptance line is never dropped"
assert_contains "${PHASE9_CONTENT}" 'PR prose and checkboxes are not a merge hold.' \
  "phase 9 must keep saying prose alone is not a merge hold"
PHASE9_PR_SECTION="$(extract_section "${PHASE9_PR}" '## PR')"
PHASE9_BABYSIT_SECTION="$(extract_section "${PHASE9_PR}" '## Babysit')"
PR_HOLD_LINE="$(line_in "${PHASE9_PR_SECTION}" '**Pending-row hold — the same gate, a second trigger.**')"
assert_contains "${PR_HOLD_LINE}" '`accepted-size-hold.sh "<owner>/<repo>" "<ticketId>" --reason pending-rows`' \
  "phase 9's PR section must run the hold script before creation"
assert_contains "${PR_HOLD_LINE}" '`pending-pr=<k>` with `<k>` above zero, or the file is absent or unreadable' \
  "phase 9's PR hold trigger must be pending-pr above zero or an absent/unreadable verdict file"
assert_contains "${PR_HOLD_LINE}" 'When `$RUN_DIR` is lost the hold still runs' \
  "phase 9's PR hold must still run when RUN_DIR is lost"
assert_contains "${PR_HOLD_LINE}" 'before every PR creation attempt' \
  "phase 9's PR hold must run before every creation attempt"
assert_contains "${PR_HOLD_LINE}" '`automerge hold not verified`' \
  "phase 9's PR hold must report a failed hold as automerge hold not verified"
assert_contains "${PR_HOLD_LINE}" '`hold=verified` with `grant=absent`' \
  "phase 9's PR hold must let a ticket without automerge:ok continue"
assert_contains "${PR_HOLD_LINE}" 'Never restore `automerge:ok`' \
  "phase 9's PR hold must never restore the grant"
BABYSIT_HOLD_LINE="$(line_in "${PHASE9_BABYSIT_SECTION}" '**Pending-row hold before arming.**')"
assert_contains "${BABYSIT_HOLD_LINE}" '`accepted-size-hold.sh "<owner>/<repo>" "<ticketId>" --reason pending-rows --pr "<pr>"`' \
  "phase 9's babysit section must re-run the hold script with --pr before arming"
assert_contains "${BABYSIT_HOLD_LINE}" '`automerge hold not verified`' \
  "phase 9's babysit hold must report a failed hold as automerge hold not verified"

# 8. SKILL.md restatements.
assert_contains "$(line_in "${SKILL_CONTENT}" '> **Interaction rule**')" "${STOP_POINTER}" \
  "SKILL.md Interaction rule must give a phase's defined unattended path precedence"
assert_contains "$(line_in "${SKILL_CONTENT}" 'The only reasons to stop mid-pipeline')" "${STOP_POINTER}" \
  "SKILL.md's only-reasons-to-stop list must name the review-stage stop"
assert_contains "$(line_in "${SKILL_CONTENT}" 'the `acceptance-reviewer` agent grading every acceptance criterion')" 'covered/partial/missing/unrequested/`pending-pr`' \
  "SKILL.md's acceptance grade list must add pending-pr"
assert_contains "${SKILL_CONTENT}" 'and for pending PR-time acceptance rows (the second caller)' \
  "SKILL.md must widen the accepted-size-hold.sh paragraph to name the second caller"

# 9. Codex mirror, in portable wording.
assert_contains "${CODEX_CONTENT}" '"${PLUGIN_ROOT}/skills/review/scripts/acceptance-verdict.sh" <table> [--ui-local] --allow-pending-pr' \
  "codex.md must run the acceptance check with --allow-pending-pr"
assert_contains "${CODEX_CONTENT}" 'a session is unattended when `CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`' \
  "codex.md must carry the unattended predicate"
assert_contains "${CODEX_CONTENT}" '`<!-- cenci-review-stop -->`' \
  "codex.md must carry the review-stop marker"
assert_contains "${CODEX_CONTENT}" 'cenci pipeline label <id> --transition input-needed' \
  "codex.md must carry the label step of the stop routine"
assert_contains "${CODEX_CONTENT}" '- [ ] PR-time (pending): <n> <item> — verify on this PR before merge' \
  "codex.md must carry the PR-body pending list line"
assert_contains "${CODEX_CONTENT}" '- [ ] Acceptance: <k> PR-time item(s) pending — not mergeable on green checks alone' \
  "codex.md must carry the pending checklist line"
assert_contains "${CODEX_CONTENT}" 'the same hold when `$RUN_DIR/acceptance-verdict.txt` reports `pending-pr=<k>` above zero' \
  "codex.md must carry the grant revocation trigger"
assert_contains "${CODEX_CONTENT}" '`automerge hold not verified`' \
  "codex.md must report a failed hold as automerge hold not verified"
assert_contains "$(line_in "${CODEX_CONTENT}" '(at most two rounds')" 'unattended' \
  "codex.md's Phase 6+7 paragraph must not say stop and ask without an unattended branch"
assert_lacks "${CODEX_CONTENT}" 'AskUserQuestion' \
  "codex.md must not name the Claude-only AskUserQuestion tool"

# 10. The hold script's header names the PR-time caller (comment only).
HOLD_HEAD="$(head -n 8 "${HOLD_SCRIPT}")"
assert_contains "${HOLD_HEAD}" 'pending PR-time acceptance rows' \
  "accepted-size-hold.sh's header must name the PR-time caller"

# 11. Registries and docs.
assert_contains "${ATTR_CONTENT}" '| `review-stop` | `skills/implement/phases/phase-6-7-review.md`' \
  "comment-attribution.md registry must record the review-stop kind and its source"
assert_contains "${ATTR_CONTENT}" '`<!-- cenci-review-stop -->`' \
  "comment-attribution.md registry must record the review-stop marker"
assert_contains "${ATTR_CONTENT}" "flow's fourteen kinds:" \
  "comment-attribution.md must count fourteen flow kinds"
AUTOMERGE_REVOKED_ROW="$(line_in "${ATTR_CONTENT}" '| `automerge-revoked` |')"
assert_contains "${AUTOMERGE_REVOKED_ROW}" '`skills/implement/scripts/accepted-size-hold.sh`' \
  "comment-attribution.md registry must record the automerge-revoked kind and its posting script"
assert_contains "${AUTOMERGE_REVOKED_ROW}" '`<!-- cenci-automerge-revoked -->`' \
  "comment-attribution.md registry must record the automerge-revoked marker"
assert_contains "${AUTOMERGE_REVOKED_ROW}" '`isCenciAuthored` (`watch/internal/dispatch/resume.go`)' \
  "comment-attribution.md registry must name the isCenciAuthored consumer for automerge-revoked"
INPUT_NEEDED_ROW="$(line_in "${LABELS_CONTENT}" '| `Input Needed` |')"
assert_contains "${INPUT_NEEDED_ROW}" 'Phase 6 + 7 review-stage stop' \
  "board-labels.md must add the review-stage stop to the Input Needed applier column"
assert_contains "${LABELS_CONTENT}" 'A Phase 6 + 7 review-stop is the exception to the description'"'"'s' \
  "board-labels.md must say a review-stop is the exception to the Input Needed auto-resume description"

STILL_STOPS="$(extract_section "${LOOP_DOC}" '## What still stops the machine')"
assert_contains "${STILL_STOPS}" '**A review-stage gate stops the run on the ticket.**' \
  "autonomous-loop.md must list the review-stage stop under What still stops the machine"
assert_contains "${STILL_STOPS}" 'posts a `review-stop` comment, sets `Input Needed` and is not resumed by dispatch' \
  "autonomous-loop.md must describe the review-stop comment, label and no dispatch resume"
assert_contains "${STILL_STOPS}" 'a PR with pending PR-time acceptance items has its `automerge:ok` grant revoked until a human verifies them' \
  "autonomous-loop.md must describe the pending-item grant revocation"
OVERRIDE="$(extract_section "${LOOP_DOC}" '#### The attended override')"
assert_contains "${OVERRIDE}" 'a human sandbox session with origin `host-config` is still asked in the pane' \
  "autonomous-loop.md's attended override must state the host-config origin stays asked in the pane"

echo "implement-review-unattended-stop.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
