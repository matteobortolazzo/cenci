#!/usr/bin/env bash
# Tests documentation-contract coverage for #1644: an unattended session never
# stalls on a Phase 9 publish-stage question in the pane. The Push gate and the
# non-"already exists" `gh pr create` gate take `## Unattended Publish Stop`
# when the predicate defined once in phase-6-7-review.md is true, and keep their
# `AskUserQuestion` wording byte-for-byte when it is false.
#
# Background (the bug this pins): a session launched by `cenci dispatch` runs
# unattended, yet Phase 9's push and PR-create error gates stopped to ask via
# AskUserQuestion with no unattended branch -- nothing was posted on the ticket
# and no `Input Needed` label was set (the same class #1629 closed for Phase 6 + 7).
#
# Fixture-free, grep-based idiom of
# flow/tests/implement-review-unattended-stop.test.sh: every asserted marker sits
# on ONE source line (docs/shell-scripting-gotchas.md rule 10), section extraction
# scopes the assertions, counts use `grep -oF | wc -l`, and the section extractor,
# the gate-line check, the AskUserQuestion scan and the ordering check each carry
# a fault-injection self-test (rule 26) so a drifted heading or format can never
# make this pass vacuously. A missing section yields failing assertions, never a
# script abort. Auto-discovered by scripts/run-checks.sh.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "implement-publish-unattended-stop.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "implement-publish-unattended-stop.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "implement-publish-unattended-stop.test.sh: failed to resolve repository directory." >&2; exit 2; }

PHASE67="${FLOW_DIR}/skills/implement/phases/phase-6-7-review.md"
PHASE9_PR="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
SKILL_MD="${FLOW_DIR}/skills/implement/SKILL.md"
CODEX_MD="${FLOW_DIR}/skills/implement/codex.md"
SKILLS_DIR="${FLOW_DIR}/skills"
ATTRIBUTION_DOC="${FLOW_DIR}/docs/comment-attribution.md"
BOARD_LABELS_DOC="${FLOW_DIR}/docs/board-labels.md"
LOOP_DOC="${REPO_DIR}/docs/autonomous-loop.md"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/cenci-publish-stop-test.XXXXXX")" || { echo "implement-publish-unattended-stop.test.sh: failed to create a temp directory." >&2; exit 2; }
trap 'rm -rf "${TMP_DIR}"' EXIT

PUBLISH_HEADING='## Unattended Publish Stop'
POINTER_TEXT='Unattended Publish Stop'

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
    /^```/ { if (on) infence = !infence; else fenced = !fenced }
    $0 == h && !on && !fenced { on = 1; next }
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

offset_of() {
  # $1=haystack $2=needle -- prints the offset of the first occurrence, or -1.
  local rest
  if [[ -z "$1" || -z "$2" ]]; then echo -1; return; fi
  rest="${1%%"$2"*}"
  if [[ "${rest}" == "$1" ]]; then echo -1; else echo "${#rest}"; fi
}

order_ok() {
  # $1=haystack, then needles -- succeeds only when every needle is present and
  # their first occurrences are strictly increasing.
  local hay="$1" prev=-1 cur n
  shift
  for n in "$@"; do
    cur="$(offset_of "${hay}" "${n}")"
    [[ "${cur}" -gt "${prev}" ]] || return 1
    prev="${cur}"
  done
  return 0
}

assert_order() {
  # $1=description $2=haystack, then needles.
  local desc="$1" hay="$2"
  shift 2
  order_ok "${hay}" "$@" || fail "${desc} (expected this order: $*)"
}

gate_line_has() {
  # $1=file $2=marker identifying the gate line $3=needle -- succeeds when the
  # first line containing the marker also contains the needle. Pure: no fail().
  local line
  [[ -f "$1" && -n "$2" && -n "$3" ]] || return 1
  line="$(grep -m1 -F -- "$2" "$1" || true)"
  [[ -n "${line}" ]] || return 1
  grep -qF -- "$3" <<<"${line}"
}

ask_violations() {
  # $1=section text -- prints how many AskUserQuestion mentions are neither the
  # never-calls statement nor the attended statement. Counts mentions, not lines,
  # so a stray extra mention on a line that also carries an allowed phrase is flagged.
  local mentions allowed
  mentions="$(grep -oF -- 'AskUserQuestion' <<<"$1" | wc -l | tr -d '[:space:]')"
  allowed="$(grep -oE 'never calls `AskUserQuestion`|still ask via `AskUserQuestion`' <<<"$1" | wc -l | tr -d '[:space:]')"
  echo $((mentions - allowed))
}

quoted_marker_lines() {
  # $1=section text -- prints how many lines hold the marker inside a blockquote,
  # including a blockquote indented under a list item.
  grep -c -E '^[[:space:]]*>.*cenci-publish-stop' <<<"$1" || true
}

count_of() {
  # $1=file $2=needle -- occurrences (not lines) of the needle in the file.
  grep -oF -- "$2" "$1" | wc -l | tr -d '[:space:]'
}

# --- Pinned literals -----------------------------------------------------------

PUSH_GATE_MARKER='If push fails due to sandbox/network/auth'
PUSH_ATTENDED='If push fails due to sandbox/network/auth, show the exact command, and use `AskUserQuestion` ("Pushed, continue" / "Abort") to wait for the user to push manually before continuing.'
PR_GATE_MARKER='If `gh pr create` fails for any other reason (auth, network, validation)'
PR_ATTENDED_A='If `gh pr create` fails for any other reason (auth, network, validation), show the exact failing command and its error output, and use `AskUserQuestion` ("Created, continue" / "Abort") to let the user resolve the issue and confirm before continuing to Labels/Cleanup, or abort the run — mirroring the Push gate above.'
PR_ATTENDED_B='On "Created, continue," re-run `gh pr view <branch> --json url,number -q '"'"'.url + " " + (.number | tostring)'"'"'` to obtain the PR URL/number before proceeding — the same recovery call as the "already exists" case above — since Labels/Cleanup and the Followup Ticket step below need it.'

S_INTRO='runs only when `## Push` or `## PR` routes to it and is not a sequential step'
S_ROUTE='run this routine instead of asking'
S_GATE_PUSH='the Push gate (a sandbox, network or auth failure of the push)'
S_GATE_PR='the `gh pr create` gate (any failure other than "already exists")'
S_NEVER='This path never calls `AskUserQuestion`.'
S_ATTENDED_ASK='When the predicate is false, both gates still ask via `AskUserQuestion` exactly as before, and none of the steps below runs.'
S_POINTER='The predicate is the one defined once in `phases/phase-6-7-review.md`'"'"'s `## Unattended Review Stop`; this phase does not define it again.'
S_HOSTCFG='A session where `CENCI_ATTENDED` is `0` with origin `host-config` is attended'
S_ABSENT='A session where `CENCI_ATTENDED` is absent or `1` is attended'
S_PATH='`${TMPDIR:-/tmp}/cenci/cenci-publish-stop-<id>-<session-uuid>.md`'
S_SLUG='(the slug in ticketless mode)'
S_MKDIR='after `mkdir -p "${TMPDIR:-/tmp}/cenci"` has been confirmed to succeed'
S_WRITE='with the `Write` tool'
S_BANNER1='> 🤖 **cenci** — publish-stage stop posted by `/cenci:implement` (Phase 9).'
S_BANNER2='> Dispatch does not resume this stop automatically; re-run `/cenci:implement <id>` from an attended session.'
S_GATE_LINE='the gate name (`push` or `pr-create`), the failed step and its exit status'
S_MARKER='`<!-- cenci-publish-stop -->` on its own non-blockquoted line'
S_POST='gh issue comment <id> --repo <owner>/<repo> --body-file'
S_VERIFY='verify the post'
S_RETRY='retry the post once'
S_RETRY_FAIL='if it fails again, still run step 3 and name the failed post in the session output'
S_LABEL='`cenci pipeline label <id> --transition input-needed`'
S_LABEL_ERRS='surface any `errors[]`'
S_LABEL_END='report them, then run step 4 and end the session without asking'
S_MKDIR_FAIL='If the `mkdir` or the `Write` fails, name that failure in the session output, skip the post, still run the label step (unless ticketless), then run step 4 and end the session without asking'
S_VERIFIED='The post is verified only when the command exits 0 and returns the comment URL; that URL goes to the session output only and is never written into a ticket body'
S_LABEL_FAIL='A label-step failure is a non-zero exit, unparseable output or a non-empty `errors[]`, and the session output names it'
S_ANY_OTHER='Any value of `CENCI_ATTENDED` other than exactly `0` is attended'
S_NODRAFT='writes no `awaiting-input` draft, mints no nonce and runs no `cenci pipeline await-input`'
S_END='Report the comment link and end the session'
S_SHELLS='stop every background shell this run started'
S_KEEP='keep the worktree, branch and plan'
S_SKIP='do not run `## Cleanup`, `## Babysit` or `## Labels`'
S_FIXED='a fixed label (`plain push`, `force-with-lease retry` or `PR creation`) and the numeric exit status, never command text'
S_PREC_A='never carries the failing command, its error output, file contents, configuration values, credentials, tokens or URLs'
S_PREC_B='takes precedence over the attended gates'"'"' "show the exact command and its error output" wording (#979)'
S_OOS='never take this routine'
S_OOS_EXISTS='the "already exists" recovery'
S_OOS_LEASE='a `--force-with-lease` refusal'
S_OOS_TIP='a fail-closed remote-tip check'
S_OOS_HOLD='an unverified accepted-size or pending-row hold'
S_TICKETLESS='a ticketless run has no ticket to post on, so it skips steps 2 and 3, reports the body file'"'"'s path in the session output instead, then runs step 4 and ends without asking'
S_BOTH_FAIL='If both the post and the label step fail, name both failures in the session output, then run step 4 and end the session without asking'
S_REENTRY='posts one new `publish-stop` comment and stops again, without asking'
S_NOREAD='never reads a ticket reply as an answer'
S_PR_AFTER_PUSH_A='the branch artifact recorded after the push stays in place'
S_PR_AFTER_PUSH_B='the next run restarts at `## Rebase` under the atomicity rule'

# --- Files -----------------------------------------------------------------------

[[ -f "${PHASE67}" ]] || fail "file not found: ${PHASE67}"
require_file PHASE9_CONTENT "${PHASE9_PR}"
require_file SKILL_CONTENT "${SKILL_MD}"
require_file CODEX_CONTENT "${CODEX_MD}"
require_file ATTR_CONTENT "${ATTRIBUTION_DOC}"
require_file LABELS_CONTENT "${BOARD_LABELS_DOC}"
require_file LOOP_CONTENT "${LOOP_DOC}"

STOP="$(extract_section "${PHASE9_PR}" "${PUBLISH_HEADING}")"

# 1. The section exists exactly once, sits after ## Labels, and never calls AskUserQuestion.
assert_contains "${PHASE9_CONTENT}" "${PUBLISH_HEADING}" \
  "phase-9-pr.md must define ${PUBLISH_HEADING}"
HEADING_COUNT="$(grep -cxF -- "${PUBLISH_HEADING}" "${PHASE9_PR}" || true)"
[[ "${HEADING_COUNT}" -eq 1 ]] || fail "phase-9-pr.md must carry exactly one '${PUBLISH_HEADING}' heading (found ${HEADING_COUNT})"
LABELS_AT="$(grep -n -x -m1 -F -- '## Labels' "${PHASE9_PR}" | cut -d: -f1)"
HEADING_AT="$(grep -n -x -m1 -F -- "${PUBLISH_HEADING}" "${PHASE9_PR}" | cut -d: -f1)"
if [[ -z "${LABELS_AT}" || -z "${HEADING_AT}" ]]; then
  fail "phase-9-pr.md must carry both '## Labels' and '${PUBLISH_HEADING}' to order them"
elif [[ "${HEADING_AT}" -le "${LABELS_AT}" ]]; then
  fail "${PUBLISH_HEADING} (line ${HEADING_AT}) must come after '## Labels' (line ${LABELS_AT})"
fi
assert_contains "${STOP}" "${S_INTRO}" \
  "the section must say it runs only when Push or PR routes to it and is not a sequential step"
assert_contains "${STOP}" "${S_GATE_PUSH}" \
  "the section must name the Push gate as one of its two gates"
assert_contains "${STOP}" "${S_GATE_PR}" \
  "the section must name the gh pr create gate (not the already-exists case) as its other gate"
assert_contains "${STOP}" "${S_ROUTE}" \
  "the section must say the gates run this routine instead of asking"
assert_contains "${STOP}" "${S_NEVER}" \
  "the section must state it never calls AskUserQuestion"
assert_contains "${STOP}" "${S_ATTENDED_ASK}" \
  "the section must state an attended session keeps both AskUserQuestion gates"
ASK_TOTAL="$(grep -c -F -- 'AskUserQuestion' <<<"${STOP}" || true)"
if [[ "${ASK_TOTAL}" -lt 1 ]]; then
  fail "the section must mention AskUserQuestion (to say it never calls it); extraction may have failed"
else
  ASK_BAD="$(ask_violations "${STOP}")"
  [[ "${ASK_BAD}" -eq 0 ]] || fail "every AskUserQuestion mention inside ${PUBLISH_HEADING} must be the never-calls or the attended statement (${ASK_BAD} of ${ASK_TOTAL} are neither)"
fi

# 2. The predicate is referenced, never redefined; host-config and absent/1 are attended.
assert_contains "${STOP}" "${S_POINTER}" \
  "the section must point to the predicate defined in phase-6-7-review.md"
assert_lacks "${PHASE9_CONTENT}" 'A session is unattended when' \
  "phase-9-pr.md must not define the unattended predicate a second time"
assert_lacks "${PHASE9_CONTENT}" 'CENCI_ATTENDED_ORIGIN' \
  "phase-9-pr.md must not name CENCI_ATTENDED_ORIGIN (no second predicate definition)"
assert_contains "${STOP}" "${S_HOSTCFG}" \
  "the section must say CENCI_ATTENDED=0 with origin host-config is attended"
assert_contains "${STOP}" "${S_ABSENT}" \
  "the section must say CENCI_ATTENDED absent or 1 is attended"
assert_contains "${STOP}" "${S_ANY_OTHER}" \
  "the section must say any CENCI_ATTENDED value other than exactly 0 is attended"
PREDICATE_COUNT="$(count_of "${PHASE67}" 'A session is unattended when')"
[[ "${PREDICATE_COUNT}" -eq 1 ]] || fail "the predicate this section points to must be defined exactly once in phase-6-7-review.md (found ${PREDICATE_COUNT})"

# 3. Both gate lines carry the pointer and keep their attended sentence word for word.
PUSH_LINE="$(line_in "${PHASE9_CONTENT}" "${PUSH_GATE_MARKER}")"
if [[ -z "${PUSH_LINE}" ]]; then
  fail "the Push gate line was not found in phase-9-pr.md (${PUSH_GATE_MARKER})"
else
  gate_line_has "${PHASE9_PR}" "${PUSH_GATE_MARKER}" "${POINTER_TEXT}" \
    || fail "the Push gate line must name ${PUBLISH_HEADING} as the unattended branch"
  assert_contains "${PUSH_LINE}" 'unattended' \
    "the Push gate line must say the pointer is the unattended branch"
  assert_contains "${PUSH_LINE}" "${PUSH_ATTENDED}" \
    "the Push gate's attended wording must stay word for word"
fi
PR_LINE="$(line_in "${PHASE9_CONTENT}" "${PR_GATE_MARKER}")"
if [[ -z "${PR_LINE}" ]]; then
  fail "the PR create gate line was not found in phase-9-pr.md (${PR_GATE_MARKER})"
else
  gate_line_has "${PHASE9_PR}" "${PR_GATE_MARKER}" "${POINTER_TEXT}" \
    || fail "the PR create gate line must name ${PUBLISH_HEADING} as the unattended branch"
  assert_contains "${PR_LINE}" 'unattended' \
    "the PR create gate line must say the pointer is the unattended branch"
  assert_contains "${PR_LINE}" "${PR_ATTENDED_A}" \
    "the PR create gate's attended wording (Created, continue / Abort) must stay word for word"
  assert_contains "${PR_LINE}" "${PR_ATTENDED_B}" \
    "the PR create gate's recovery wording must stay word for word"
fi

# 4. The body file is uniquely scoped and written only after a verified mkdir -p.
PATH_LINE="$(line_in "${STOP}" "${S_PATH}")"
assert_contains "${PATH_LINE}" "${S_PATH}" \
  "step 1 must name the session-scoped body file path"
assert_contains "${PATH_LINE}" "${S_SLUG}" \
  "step 1 must name the slug for a ticketless run"
assert_contains "${PATH_LINE}" "${S_MKDIR}" \
  "step 1 must write the body only after a verified mkdir -p"
assert_contains "${PATH_LINE}" "${S_WRITE}" \
  "step 1 must write the body with the Write tool"
assert_contains "${STOP}" "${S_MKDIR_FAIL}" \
  "step 1 must say a failed mkdir or Write is named, skips the post, still labels and ends without asking"

# 5. The body: blockquoted banner, then gate line, then the bare marker, in that order.
assert_contains "${STOP}" "${S_BANNER1}" \
  "the stop comment must open with the ticket's banner line 1"
assert_contains "${STOP}" "${S_BANNER2}" \
  "the stop comment must carry the ticket's banner line 2"
assert_contains "${STOP}" "${S_GATE_LINE}" \
  "the stop comment must name the gate (push or pr-create), the failed step and its exit status"
assert_contains "${STOP}" "${S_MARKER}" \
  "the stop comment must carry its non-blockquoted marker"
assert_order "the body must read banner line 1, banner line 2, gate line, marker" "${STOP}" \
  "${S_BANNER1}" "${S_BANNER2}" "${S_GATE_LINE}" "${S_MARKER}"
QUOTED_MARKERS="$(quoted_marker_lines "${STOP}")"
[[ "${QUOTED_MARKERS}" -eq 0 ]] || fail "the marker must never sit inside the blockquote (${QUOTED_MARKERS} blockquoted marker line(s))"
assert_contains "${STOP}" 'never inside the blockquote' \
  "the section must say the marker is never inside the blockquote"

# 6. Post, verify, retry once, and still label after a second failure.
assert_contains "${STOP}" "${S_POST}" \
  "step 2 must post with gh issue comment --body-file"
assert_contains "${STOP}" "${S_VERIFY}" \
  "step 2 must verify the post"
assert_contains "${STOP}" "${S_RETRY}" \
  "a failed post must be retried once"
assert_contains "${STOP}" "${S_RETRY_FAIL}" \
  "a post that fails twice must still apply the label and name the failed post"
assert_contains "${STOP}" "${S_VERIFIED}" \
  "step 2 must define a verified post as exit 0 plus a returned comment URL kept out of the ticket body"

# 7. Label step, errors[], and no draft, nonce or await-input.
assert_contains "${STOP}" "${S_LABEL}" \
  "step 3 must swap to Input Needed"
assert_contains "${STOP}" "${S_LABEL_ERRS}" \
  "step 3 must surface any errors[]"
assert_contains "${STOP}" "${S_LABEL_END}" \
  "label errors[] must be reported and end the session without asking"
assert_contains "${STOP}" "${S_LABEL_FAIL}" \
  "step 3 must define a label-step failure as a non-zero exit, unparseable output or non-empty errors[]"
assert_contains "${STOP}" "${S_NODRAFT}" \
  "the stop must state it writes no awaiting-input draft, nonce or await-input"
AWAIT_LINES="$(grep -F -- 'await-input' <<<"${STOP}" || true)"
if [[ -n "${AWAIT_LINES}" ]]; then
  while IFS= read -r line; do
    [[ -n "${line}" ]] || continue
    grep -qF -- 'runs no `cenci pipeline await-input`' <<<"${line}" || fail "an await-input mention in the section must be the runs-no statement: ${line:0:100}"
  done <<<"${AWAIT_LINES}"
fi

# 8. Report and end; shells stopped; worktree, branch and plan kept; no Cleanup/Babysit/Labels.
assert_contains "${STOP}" "${S_END}" \
  "step 4 must report the comment link and end the session"
assert_contains "${STOP}" "${S_SHELLS}" \
  "step 4 must stop every background shell this run started"
assert_contains "${STOP}" "${S_KEEP}" \
  "step 4 must keep the worktree, branch and plan"
assert_contains "${STOP}" "${S_SKIP}" \
  "step 4 must not run Cleanup, Babysit or Labels"
assert_lacks "${STOP}" "Reap this run's background shells." \
  "the section must not reuse the Cleanup reap phrase the background-shell-reap test pins"
assert_order "the routine must run post, then label, then end" "${STOP}" \
  "${S_POST}" "${S_LABEL}" "${S_END}"

# 9. Secrecy precedence (#979): fixed failed-step labels, no command or output.
assert_contains "${STOP}" "${S_FIXED}" \
  "the failed step must be a fixed label plus the numeric exit status, never command text"
assert_contains "${STOP}" "${S_PREC_A}" \
  "the stop body must never carry the failing command, output, contents, config values, credentials, tokens or URLs"
assert_contains "${STOP}" "${S_PREC_B}" \
  "the secrecy rule must take precedence over the attended gates' show-the-exact-command wording"

# 10. The preamble exception list names the unattended path.
PREAMBLE_LINE="$(line_in "${PHASE9_CONTENT}" 'This phase is pre-approved')"
assert_contains "${PREAMBLE_LINE}" 'in an unattended session, a push or PR-create failure takes `## Unattended Publish Stop`' \
  "the preamble must say an unattended push or PR-create failure takes the publish stop"
assert_contains "${PREAMBLE_LINE}" 'push auth/network failures' \
  "the preamble must keep the attended push auth/network exception"

# 11. Out of scope: the already-exists recovery, lease refusal, remote-tip check and holds
#     stay as written, with no pointer to the publish stop.
assert_contains "${STOP}" "${S_OOS}" \
  "the section must say what never takes the routine"
assert_contains "${STOP}" "${S_OOS_EXISTS}" \
  "the section must keep the already-exists recovery out of the routine"
assert_contains "${STOP}" "${S_OOS_LEASE}" \
  "the section must keep a force-with-lease refusal out of the routine"
assert_contains "${STOP}" "${S_OOS_TIP}" \
  "the section must keep the fail-closed remote-tip check out of the routine"
assert_contains "${STOP}" "${S_OOS_HOLD}" \
  "the section must keep the accepted-size and pending-row holds out of the routine"
declare -a OOS_NAMES=(
  'already exists recovery'
  'force-with-lease retry refusal'
  'force-with-lease reconciliation refusal'
  'remote-tip check'
  'accepted-size hold'
  'pending-row hold'
  'pending-row hold before arming'
)
declare -a OOS_MARKERS=(
  'If an earlier attempt already created the PR'
  'A lease refusal stops and reports the concurrent change.'
  'a `--force-with-lease` refusal remains the existing genuine-conflict path to report, unchanged'
  'If the fetched remote tip'"'"'s message disagrees with the verdict'
  '**Accepted-size hold — before every creation attempt.**'
  '**Pending-row hold — the same gate, a second trigger.**'
  '**Pending-row hold before arming.**'
)
for i in "${!OOS_MARKERS[@]}"; do
  oos_line="$(line_in "${PHASE9_CONTENT}" "${OOS_MARKERS[$i]}")"
  if [[ -z "${oos_line}" ]]; then
    fail "${OOS_NAMES[$i]}: line not found in phase-9-pr.md (${OOS_MARKERS[$i]})"
  else
    assert_lacks "${oos_line}" "${POINTER_TEXT}" "${OOS_NAMES[$i]} must stay stop-and-report with no pointer to the publish stop"
  fi
done

# 12. Ticketless, double failure, re-entry, and PR-create failing after a successful push.
assert_contains "${STOP}" "${S_TICKETLESS}" \
  "a ticketless run must skip the post and label, report the body file's path and end without asking"
assert_contains "${STOP}" "${S_BOTH_FAIL}" \
  "a run whose post and label both fail must name both failures and still end without asking"
assert_contains "${STOP}" "${S_REENTRY}" \
  "a re-entry that hits the same gate must post one new comment and stop again"
assert_contains "${STOP}" "${S_NOREAD}" \
  "the stop must not read ticket replies as answers"
assert_lacks "${STOP}" 'post nothing new' \
  "the section must not de-duplicate stop comments"
assert_contains "${STOP}" "${S_PR_AFTER_PUSH_A}" \
  "a PR-create failure after a successful push must keep the branch artifact"
assert_contains "${STOP}" "${S_PR_AFTER_PUSH_B}" \
  "a PR-create failure after a successful push must restart the next run at Rebase"

# 13. Codex mirror, one physical line, portable wording.
CODEX_LINE="$(line_in "${CODEX_CONTENT}" '**Unattended publish stop.**')"
if [[ -z "${CODEX_LINE}" ]]; then
  fail "codex.md must carry a '**Unattended publish stop.**' line"
else
  [[ "${CODEX_LINE}" == '**Unattended publish stop.**'* ]] || fail "codex.md's publish-stop line must open with its bold anchor"
  assert_contains "${CODEX_LINE}" 'the unattended predicate above' \
    "codex.md's publish stop must reference the existing predicate rather than redefine it"
  assert_lacks "${CODEX_LINE}" 'is unattended when' \
    "codex.md's publish-stop line must not define the predicate a second time"
  assert_contains "${CODEX_LINE}" 'a push failure for sandbox, network or auth reasons (not the expected non-fast-forward rejection that the lease retry handles)' \
    "codex.md must narrow the push trigger to sandbox, network or auth failures"
  assert_contains "${CODEX_LINE}" 'a non-"already exists" `gh pr create` failure' \
    "codex.md must name the gh pr create gate failure"
  assert_contains "${CODEX_LINE}" '`${TMPDIR:-/tmp}/cenci/cenci-publish-stop-<id>-<session-uuid>.md` (the slug when ticketless)' \
    "codex.md must write the body to the session-scoped path (the slug when ticketless)"
  assert_contains "${CODEX_LINE}" 'only after `mkdir -p "${TMPDIR:-/tmp}/cenci"` has succeeded' \
    "codex.md must write the body only after mkdir -p succeeds"
  assert_contains "${CODEX_LINE}" 'posts it with `--body-file` and one retry' \
    "codex.md must post with --body-file and one retry"
  assert_contains "${CODEX_LINE}" 'a ticketless run skips the post and label and reports the body file'"'"'s path' \
    "codex.md must skip the post and label for a ticketless run and report the path"
  assert_contains "${CODEX_LINE}" '`cenci-publish-stop` body' \
    "codex.md must write the cenci-publish-stop body"
  assert_contains "${CODEX_LINE}" '`<!-- cenci-publish-stop -->`' \
    "codex.md must carry the publish-stop marker"
  assert_contains "${CODEX_LINE}" 'one retry' \
    "codex.md must post with one retry"
  assert_contains "${CODEX_LINE}" 'cenci pipeline label <id> --transition input-needed' \
    "codex.md must carry the label step"
  assert_contains "${CODEX_LINE}" 'runs `checkpoint.mjs block` at `pr` and the **Goal lifecycle** stop step' \
    "codex.md must block the checkpoint at pr and run the Goal lifecycle stop step"
  assert_contains "${CODEX_LINE}" 'ends the session without asking' \
    "codex.md must end the session without asking"
  assert_contains "${CODEX_LINE}" 'Any mkdir or Write, post or label failure is named in the session output' \
    "codex.md must name any mkdir/Write, post or label failure in the session output"
  assert_contains "${CODEX_LINE}" 'if the mkdir or the write fails, it skips the post and still runs the label step (unless ticketless)' \
    "codex.md must skip the post but still label after a mkdir or write failure"
  assert_contains "${CODEX_LINE}" 'if the post fails after the one retry, it still runs the label step and names the failed post' \
    "codex.md must still label after a post that fails after its one retry"
  assert_contains "${CODEX_LINE}" 'a label failure is a non-zero exit, unparseable output or a non-empty `errors[]`, named in the session output' \
    "codex.md must define a label failure as a non-zero exit, unparseable output or non-empty errors[]"
  assert_contains "${CODEX_LINE}" 'if both the post and the label step fail, it names both and ends without asking' \
    "codex.md must name both failures and end without asking when the post and label both fail"
  assert_contains "${CODEX_LINE}" 'The body never carries command text, error output, file contents, configuration values, credentials, tokens or URLs' \
    "codex.md must keep command text, output, contents, config values, credentials, tokens and URLs out of the body"
  assert_contains "${CODEX_LINE}" 'this rule takes precedence over any instruction to show the exact command and its error output (#979)' \
    "codex.md must say the secrecy rule takes precedence over showing the exact command and error output"
fi
LEASE_AT="$(grep -n -m1 -F -- 'remote head observed before rebasing, and stop if the lease refuses.' "${CODEX_MD}" | cut -d: -f1)"
PUBLISH_AT="$(grep -n -m1 -F -- '**Unattended publish stop.**' "${CODEX_MD}" | cut -d: -f1)"
if [[ -z "${LEASE_AT}" || -z "${PUBLISH_AT}" ]]; then
  fail "codex.md must carry both the force-with-lease sentence and the publish-stop line to order them"
elif [[ "${PUBLISH_AT}" -le "${LEASE_AT}" || "${PUBLISH_AT}" -gt $((LEASE_AT + 3)) ]]; then
  fail "codex.md's publish-stop line (${PUBLISH_AT}) must follow the force-with-lease sentence (${LEASE_AT}) within 3 lines"
fi
assert_lacks "${CODEX_CONTENT}" 'AskUserQuestion' \
  "codex.md must not name the Claude-only AskUserQuestion tool"

# 14. SKILL.md restatements (lines 26 and 400) keep the pinned review-stop wording.
INTERACTION_LINE="$(line_in "${SKILL_CONTENT}" '> **Interaction rule**')"
assert_contains "${INTERACTION_LINE}" 'Phase 9'"'"'s `## Unattended Publish Stop`' \
  "SKILL.md Interaction rule must list Phase 9's publish stop among the unattended paths"
assert_contains "${INTERACTION_LINE}" 'Unattended Review Stop' \
  "SKILL.md Interaction rule must keep the review stop"
STOP_REASONS_LINE="$(line_in "${SKILL_CONTENT}" 'The only reasons to stop mid-pipeline')"
assert_contains "${STOP_REASONS_LINE}" 'a push or PR-create failure takes `phases/phase-9-pr.md`'"'"'s `## Unattended Publish Stop`' \
  "SKILL.md's only-reasons-to-stop list must say an unattended push or PR-create failure takes the publish stop"
assert_contains "${STOP_REASONS_LINE}" 'Unattended Review Stop' \
  "SKILL.md's only-reasons-to-stop list must keep the review stop"
assert_order "SKILL.md's stop-reasons list must carry the review-stop clause before the publish-stop clause" "${STOP_REASONS_LINE}" \
  'Unattended Review Stop' 'Unattended Publish Stop'

# 15. Registry: one new kind, the count line moves to thirteen once automerge-revoked is registered.
PUBLISH_ROW="$(line_in "${ATTR_CONTENT}" '| `publish-stop` |')"
assert_contains "${PUBLISH_ROW}" '| `publish-stop` | `skills/implement/phases/phase-9-pr.md` — `## Unattended Publish Stop`' \
  "comment-attribution.md registry must record the publish-stop kind and its source"
assert_contains "${PUBLISH_ROW}" '`<!-- cenci-publish-stop -->`' \
  "comment-attribution.md registry must record the publish-stop marker"
assert_contains "${PUBLISH_ROW}" '`isCenciAuthored` (`watch/internal/dispatch/resume.go`)' \
  "comment-attribution.md registry must name the isCenciAuthored consumer"
assert_contains "${PUBLISH_ROW}" 'human triage' \
  "comment-attribution.md registry must name human triage as a consumer"
assert_order "the publish-stop row must follow the review-stop row" "${ATTR_CONTENT}" \
  '| `review-stop` |' '| `publish-stop` |'
assert_contains "${ATTR_CONTENT}" "flow's thirteen kinds:" \
  "comment-attribution.md must count thirteen flow kinds"
assert_lacks "${ATTR_CONTENT}" "flow's twelve kinds:" \
  "comment-attribution.md must no longer count twelve flow kinds"

# 16. Board labels: applier cell and the not-resumed note.
INPUT_NEEDED_ROW="$(line_in "${LABELS_CONTENT}" '| `Input Needed` |')"
assert_contains "${INPUT_NEEDED_ROW}" 'Phase 9 publish-stop' \
  "board-labels.md must add the Phase 9 publish-stop to the Input Needed applier column"
assert_contains "${INPUT_NEEDED_ROW}" 'Phase 6 + 7 review-stage stop' \
  "board-labels.md must keep the review-stage stop in the Input Needed applier column"
assert_contains "${LABELS_CONTENT}" 'A Phase 9 publish-stop, like a review-stop, is not resumed by dispatch' \
  "board-labels.md must say a publish-stop, like a review-stop, is not resumed by dispatch"
assert_contains "${LABELS_CONTENT}" 'A Phase 6 + 7 review-stop is the exception to the description'"'"'s' \
  "board-labels.md must keep the review-stop exception note"

# 17. User guide: the new paragraph, and the two restatement sites.
STILL_STOPS="$(extract_section "${LOOP_DOC}" '## What still stops the machine')"
PUBLISH_PARA="$(line_in "${STILL_STOPS}" '**A publish-stage failure stops the run on the ticket.**')"
assert_contains "${PUBLISH_PARA}" '**A publish-stage failure stops the run on the ticket.**' \
  "autonomous-loop.md must list the publish-stage stop under What still stops the machine"
assert_contains "${PUBLISH_PARA}" 'whose push or PR creation fails posts a `publish-stop` comment, sets `Input Needed` and is not resumed by dispatch' \
  "autonomous-loop.md must describe the publish-stop comment, label and no dispatch resume"
assert_contains "${STILL_STOPS}" '**A review-stage gate stops the run on the ticket.**' \
  "autonomous-loop.md must keep the review-stage stop paragraph"
assert_contains "${LOOP_CONTENT}" '(A review-stage or publish-stage stop is the exception: see' \
  "autonomous-loop.md's auto-resume exception must name the publish-stage stop"
OVERRIDE="$(extract_section "${LOOP_DOC}" '#### The attended override')"
assert_contains "${OVERRIDE}" 'publish-stage' \
  "autonomous-loop.md's attended override must reach the publish stage"
assert_contains "${OVERRIDE}" 'a human sandbox session with origin `host-config` is still asked in the pane' \
  "autonomous-loop.md's attended override must keep the host-config origin statement"

# 18. The marker appears in exactly two files under flow/skills/: phase-9-pr.md and codex.md.
MARKER_FILES_RAW="$(grep -rlF -- '<!-- cenci-publish-stop -->' "${SKILLS_DIR}")"
marker_rc=$?
if [[ "${marker_rc}" -gt 1 ]]; then
  fail "the marker scan under flow/skills/ errored (grep exit ${marker_rc})"
else
  MARKER_FILE_COUNT=0
  [[ -n "${MARKER_FILES_RAW}" ]] && MARKER_FILE_COUNT="$(grep -c '' <<<"${MARKER_FILES_RAW}")"
  [[ "${MARKER_FILE_COUNT}" -eq 2 ]] || fail "<!-- cenci-publish-stop --> must appear in exactly 2 files under flow/skills/ (found ${MARKER_FILE_COUNT})"
  assert_contains "${MARKER_FILES_RAW}" "${PHASE9_PR}" \
    "the publish-stop marker must appear in phase-9-pr.md"
  assert_contains "${MARKER_FILES_RAW}" "${CODEX_MD}" \
    "the publish-stop marker must appear in codex.md"
fi

# 19. Fault-injection self-tests: each extractor and check above must catch a synthetic regression.
#     (a) Gate-line check: inject the pointer into a copy of the real file's Push line and
#         remove it again; the check must flip both ways.
INJECTED="${TMP_DIR}/phase-9-with-pointer.md"
STRIPPED="${TMP_DIR}/phase-9-without-pointer.md"
SELFTEST_OK=1
awk -v m="${PUSH_GATE_MARKER}" -v add="In an unattended session, take \`## ${POINTER_TEXT}\` instead." \
  'index($0, m) && !done { $0 = $0 " " add; done = 1 } { print }' "${PHASE9_PR}" > "${INJECTED}" \
  || { fail "self-test: could not build the injected copy of phase-9-pr.md"; SELFTEST_OK=0; }
if [[ "${SELFTEST_OK}" -eq 1 ]]; then
  gate_line_has "${INJECTED}" "${PUSH_GATE_MARKER}" "${POINTER_TEXT}" \
    || fail "self-test: the gate-line check missed a pointer injected into the Push gate line (check is broken or the marker drifted)"
  awk -v m="${PUSH_GATE_MARKER}" -v p="${POINTER_TEXT}" \
    'index($0, m) && !done { while ((i = index($0, p)) > 0) $0 = substr($0, 1, i - 1) substr($0, i + length(p)); done = 1 } { print }' "${INJECTED}" > "${STRIPPED}" \
    || { fail "self-test: could not build the stripped copy of phase-9-pr.md"; SELFTEST_OK=0; }
fi
if [[ "${SELFTEST_OK}" -eq 1 ]]; then
  if gate_line_has "${STRIPPED}" "${PUSH_GATE_MARKER}" "${POINTER_TEXT}"; then
    fail "self-test: the gate-line check still sees a pointer after it was removed from the Push gate line (vacuous)"
  fi
fi
gate_line_has "${TMP_DIR}/does-not-exist.md" "${PUSH_GATE_MARKER}" "${POINTER_TEXT}" \
  && fail "self-test: the gate-line check must fail closed on a missing file"

#     (b) Section extractor: a heading inside a fence is not a boundary or a start.
FENCE_FIXTURE="${TMP_DIR}/fence-fixture.md"
printf '%s\n' \
  '## Labels' \
  'labels body' \
  '```markdown' \
  "${PUBLISH_HEADING}" \
  'fenced example only' \
  '```' \
  "${PUBLISH_HEADING}" \
  'real body line' \
  '```bash' \
  '## not a boundary' \
  '```' \
  'still real body' \
  '## Next Section' \
  'other' > "${FENCE_FIXTURE}" || fail "self-test: could not write the fence fixture"
FENCE_BODY="$(extract_section "${FENCE_FIXTURE}" "${PUBLISH_HEADING}")"
grep -qF -- 'real body line' <<<"${FENCE_BODY}" || fail "self-test: the extractor lost the real section body"
grep -qF -- 'still real body' <<<"${FENCE_BODY}" || fail "self-test: the extractor stopped at a heading inside a code fence"
grep -qF -- 'fenced example only' <<<"${FENCE_BODY}" && fail "self-test: the extractor started at a heading inside a code fence"
grep -qF -- 'other' <<<"${FENCE_BODY}" && fail "self-test: the extractor ran past the next real heading"
[[ -z "$(extract_section "${FENCE_FIXTURE}" '## Missing Heading')" ]] || fail "self-test: the extractor must print nothing for a missing heading"
[[ -z "$(extract_section "${TMP_DIR}/does-not-exist.md" "${PUBLISH_HEADING}")" ]] || fail "self-test: the extractor must print nothing for a missing file"

#     (c) AskUserQuestion scan: a stray mention is a violation, the two allowed statements are not.
[[ "$(ask_violations 'then call `AskUserQuestion` here')" -eq 1 ]] || fail "self-test: a stray AskUserQuestion mention must count as a violation"
[[ "$(ask_violations 'This path never calls `AskUserQuestion`.')" -eq 0 ]] || fail "self-test: the never-calls statement must not count as a violation"
[[ "$(ask_violations 'When the predicate is false, both gates still ask via `AskUserQuestion` exactly as before')" -eq 0 ]] || fail "self-test: the attended statement must not count as a violation"
[[ "$(ask_violations 'This path never calls `AskUserQuestion`. When the predicate is false, both gates still ask via `AskUserQuestion` exactly as before.')" -eq 0 ]] || fail "self-test: both allowed statements on one line must not count as violations"
[[ "$(ask_violations 'This path never calls `AskUserQuestion`. When the predicate is false, both gates still ask via `AskUserQuestion` exactly as before, then call `AskUserQuestion` here.')" -eq 1 ]] || fail "self-test: a stray mention on a line that also carries the allowed phrases must be flagged"

#     (c2) Marker-blockquote scan: an indented blockquoted marker is counted, a bare marker is not.
[[ "$(quoted_marker_lines '   > <!-- cenci-publish-stop -->')" -eq 1 ]] || fail "self-test: an indented blockquoted marker must be counted"
[[ "$(quoted_marker_lines '> <!-- cenci-publish-stop -->')" -eq 1 ]] || fail "self-test: a top-level blockquoted marker must be counted"
[[ "$(quoted_marker_lines '<!-- cenci-publish-stop -->')" -eq 0 ]] || fail "self-test: a bare marker line must not be counted"

#     (d) Ordering check: reversed and absent needles must be rejected, the right order accepted.
order_ok 'alpha beta gamma' 'alpha' 'beta' 'gamma' || fail "self-test: the ordering check rejected a correct order"
order_ok 'beta alpha' 'alpha' 'beta' && fail "self-test: the ordering check accepted a reversed order"
order_ok 'alpha beta' 'alpha' 'missing' && fail "self-test: the ordering check accepted an absent needle"
order_ok '' 'alpha' && fail "self-test: the ordering check accepted an empty haystack"

#     (e) Required-phrase helpers fail on degenerate input rather than passing vacuously.
FAILURES_BEFORE="${failures}"
assert_contains '' 'needle' 'self-test empty haystack' 2>/dev/null
assert_contains 'haystack' '' 'self-test empty needle' 2>/dev/null
assert_lacks '' 'needle' 'self-test empty haystack' 2>/dev/null
DEGENERATE_FAILURES=$((failures - FAILURES_BEFORE))
failures="${FAILURES_BEFORE}"
[[ "${DEGENERATE_FAILURES}" -eq 3 ]] || fail "self-test: assert_contains / assert_lacks must fail on an empty haystack or needle (${DEGENERATE_FAILURES} of 3 failed)"

echo "implement-publish-unattended-stop.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
