#!/usr/bin/env bash
# Tests documentation-contract coverage for #1629: Phase 6 + 7's review-stage
# error gates stop on the ticket in an unattended session instead of asking
# through AskUserQuestion, and a PR-time acceptance row (graded `pending-pr`
# behind --allow-pending-pr) is carried into the PR body and holds automerge.
#
# Background (the bug this pins): dispatched runs stalled at an in-pane
# question nobody could answer (holding a concurrency slot with nothing on the
# ticket), and any ticket with a criterion provable only on the PR failed the
# pre-PR acceptance verdict by construction.
#
# Fixture-free, grep-based idiom of
# flow/tests/implement-rebase-conflict-routing.test.sh: markers kept on a
# single source line (docs/shell-scripting-gotchas.md rule 10), fence-aware
# section extraction for scoped assertions, byte-offset step ordering,
# auto-discovered by scripts/run-checks.sh. Behavioural coverage of the
# verdict script itself lives in flow/tests/acceptance-verdict.test.sh.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "implement-review-unattended-stop.test.sh: failed to resolve repository directory." >&2; exit 2; }

PHASE67="${FLOW_DIR}/skills/implement/phases/phase-6-7-review.md"
PHASE9="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
SKILL_MD="${FLOW_DIR}/skills/implement/SKILL.md"
CODEX_MD="${FLOW_DIR}/skills/implement/codex.md"
HOLD_SCRIPT="${FLOW_DIR}/skills/implement/scripts/accepted-size-hold.sh"
ATTRIBUTION_DOC="${FLOW_DIR}/docs/comment-attribution.md"
BOARD_LABELS_DOC="${FLOW_DIR}/docs/board-labels.md"
LOOP_DOC="${REPO_DIR}/docs/autonomous-loop.md"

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

count_occurrences() {
  # $1=haystack $2=needle -- occurrences (not lines), per shell-scripting-gotchas rule 10(4).
  grep -oF -- "$2" <<<"$1" | wc -l | tr -d '[:space:]'
}

assert_count() {
  # $1=haystack $2=needle $3=expected $4=description
  [[ -n "$2" ]] || { fail "$4: empty needle"; return; }
  [[ -n "$1" ]] || { fail "$4: empty haystack"; return; }
  local actual
  actual="$(count_occurrences "$1" "$2")"
  [[ "${actual}" -eq "$3" ]] || fail "$4 (expected $3 occurrence(s) of: $2; found ${actual})"
}

offset_of() {
  # $1=haystack $2=needle -- prints the offset of the first occurrence, -1 when absent.
  local prefix
  [[ "$1" == *"$2"* ]] || { echo -1; return; }
  prefix="${1%%"$2"*}"
  echo "${#prefix}"
}

assert_order() {
  # $1=haystack $2=description, rest=needles that must first occur in this order.
  local hay="$1" desc="$2" prev=-1 cur needle
  shift 2
  [[ -n "${hay}" ]] || { fail "${desc}: empty haystack"; return; }
  for needle in "$@"; do
    cur="$(offset_of "${hay}" "${needle}")"
    if [[ "${cur}" -lt 0 ]]; then
      fail "${desc}: missing step marker: ${needle}"
      return
    fi
    if [[ "${cur}" -le "${prev}" ]]; then
      fail "${desc}: out of order, not after the previous step: ${needle}"
      return
    fi
    prev="${cur}"
  done
}

extract_section() {
  # $1=file $2=exact `## ` heading -- prints the heading's body up to the next
  # real `## ` heading. Fence-aware: a `## ` line inside a fenced block (the PR
  # body template) is body text, never a boundary. Prints nothing when the file
  # or heading is missing.
  [[ -f "$1" ]] || return 0
  awk -v h="$2" '/^```/ {f=!f} !f && $0 == h {on=1; next} on && !f && /^## / {exit} on {print}' "$1"
}

extract_preamble() {
  # $1=file -- prints everything before the first real `## ` heading.
  [[ -f "$1" ]] || return 0
  awk '/^```/ {f=!f} !f && /^## / {exit} {print}' "$1"
}

require_file() {
  # $1=var name $2=file
  [[ -f "$2" ]] || { fail "file not found: $2"; printf -v "$1" '%s' ""; return 1; }
  printf -v "$1" '%s' "$(cat "$2")"
}

# 0. Non-vacuity of the extractor: a `## ` line inside a fence must not end the
# section, and the real next heading must.
SELFTEST_DIR="$(mktemp -d)" || { echo "implement-review-unattended-stop.test.sh: mktemp failed." >&2; exit 2; }
trap 'rm -rf "${SELFTEST_DIR}"' EXIT
printf '%s\n' '# Doc' 'preamble line' '## PR' 'before fence' '```markdown' '## Summary' 'inside fence' '```' 'after fence' '## Next' 'other section' > "${SELFTEST_DIR}/doc.md"
SELFTEST_SECTION="$(extract_section "${SELFTEST_DIR}/doc.md" '## PR')"
assert_contains "${SELFTEST_SECTION}" 'inside fence' "extractor self-test: a fenced '## ' line must not end the section"
assert_contains "${SELFTEST_SECTION}" 'after fence' "extractor self-test: text after a closed fence must stay in the section"
assert_lacks "${SELFTEST_SECTION}" 'other section' "extractor self-test: the next real heading must end the section"
SELFTEST_PREAMBLE="$(extract_preamble "${SELFTEST_DIR}/doc.md")"
assert_contains "${SELFTEST_PREAMBLE}" 'preamble line' "extractor self-test: the preamble holds the text before the first heading"
assert_lacks "${SELFTEST_PREAMBLE}" 'before fence' "extractor self-test: the preamble must end at the first heading"

require_file P67_CONTENT "${PHASE67}"
P67_PREAMBLE="$(extract_preamble "${PHASE67}")"
P67_ACCEPTANCE="$(extract_section "${PHASE67}" '## Acceptance Review')"
P67_VERIFY_BEFORE_FIXING="$(extract_section "${PHASE67}" '## Verify Before Fixing')"
P67_SECURITY="$(extract_section "${PHASE67}" '## Security Review Actions')"
P67_CODE="$(extract_section "${PHASE67}" '## Code Review Actions')"
P67_RERUN="$(extract_section "${PHASE67}" '## Completed-Change Verification Re-run')"
P67_ROUTINE="$(extract_section "${PHASE67}" '## Unattended Review Stop')"

# 1. The unattended predicate is defined once, in the preamble, as two separate
# printenv calls, and mirrors watch's Unattended().
assert_count "${P67_CONTENT}" '`printenv CENCI_ATTENDED`' 1 "phase-6-7-review.md must define the CENCI_ATTENDED read exactly once"
assert_count "${P67_CONTENT}" '`printenv CENCI_ATTENDED_ORIGIN`' 1 "phase-6-7-review.md must define the CENCI_ATTENDED_ORIGIN read exactly once"
assert_contains "${P67_PREAMBLE}" '`printenv CENCI_ATTENDED`' "the predicate must live in the preamble (CENCI_ATTENDED read)"
assert_contains "${P67_PREAMBLE}" '`printenv CENCI_ATTENDED_ORIGIN`' "the predicate must live in the preamble (CENCI_ATTENDED_ORIGIN read)"
assert_contains "${P67_PREAMBLE}" 'as its own Bash call' "each printenv must be its own Bash call, never one combined command"
assert_contains "${P67_PREAMBLE}" '`CENCI_ATTENDED` is exactly `0` **and** `CENCI_ATTENDED_ORIGIN` is not `host-config`' "the predicate must require CENCI_ATTENDED exactly 0 and an origin other than host-config"
assert_contains "${P67_PREAMBLE}" '`config-unreadable`' "the predicate must name config-unreadable as not host-config"
assert_contains "${P67_PREAMBLE}" 'an unset value (non-zero exit)' "the predicate must treat an unset origin as not host-config"
assert_contains "${P67_PREAMBLE}" '`Unattended()` in `watch/internal/pipeline/authorization.go`' "the predicate must name its Go mirror"
assert_contains "${P67_PREAMBLE}" '`CENCI_ATTENDED=0` with `CENCI_ATTENDED_ORIGIN=host-config`' "the predicate must say a host-config 0 is attended"
assert_lacks "${P67_PREAMBLE}" 'is an error gate: stop and ask.' "the old bare 'stop and ask' preamble must be replaced"

# 2. The seven gates are listed in the preamble.
assert_contains "${P67_PREAMBLE}" '- (a) a second malformed acceptance table' "preamble must list gate (a)"
assert_contains "${P67_PREAMBLE}" '- (b) acceptance still `fail` after two fix rounds' "preamble must list gate (b)"
assert_contains "${P67_PREAMBLE}" '- (c) a security finding with an unclear fix' "preamble must list gate (c)"
assert_contains "${P67_PREAMBLE}" '- (d) a code-review human decision' "preamble must list gate (d)"
assert_contains "${P67_PREAMBLE}" '- (e) the same issue persisting after 2 fix attempts' "preamble must list gate (e)"
assert_contains "${P67_PREAMBLE}" "- (f) the Completed-Change Verification re-run's 3-attempt hard gate" "preamble must list gate (f)"
assert_contains "${P67_PREAMBLE}" '- (g) a fix round whose requirements are unclear' "preamble must list gate (g)"

# 3. Each gate routes to the routine in its owning section and keeps its
# attended branch there; each unattended route appears exactly once in the file.
assert_gate() {
  # $1=letter $2=owning section text $3=owning section name $4=attended-branch needle
  local needle='`## Unattended Review Stop` (gate ('"$1"'))'
  assert_contains "$2" "${needle}" "gate ($1) must route to the routine inside $3"
  assert_contains "$2" "$4" "gate ($1) must keep its attended branch inside $3"
  assert_count "${P67_CONTENT}" "${needle}" 1 "gate ($1) must be routed exactly once in phase-6-7-review.md"
}
assert_gate a "${P67_ACCEPTANCE}" '## Acceptance Review (step 3)' 'attended: stop and ask the user'
assert_gate b "${P67_ACCEPTANCE}" '## Acceptance Review (step 4)' 'attended: stop at an error gate via `AskUserQuestion` listing the blocking rows'
assert_gate c "${P67_SECURITY}" '## Security Review Actions' 'attended: ask the user via `AskUserQuestion`'
assert_gate d "${P67_CODE}" '## Code Review Actions (human decision)' 'attended: stop and ask the user via `AskUserQuestion`'
assert_gate e "${P67_CODE}" '## Code Review Actions (2 fix attempts)' 'attended: escalate to the user'
assert_gate f "${P67_RERUN}" '## Completed-Change Verification Re-run' 'attended: stop and report the exact errors, the attempts, and the best hypothesis'
assert_gate g "${P67_VERIFY_BEFORE_FIXING}" '## Verify Before Fixing' 'attended: ask the user via `AskUserQuestion` as Phase 3 does'
assert_contains "${P67_ACCEPTANCE}" "never the script's stderr" "gate (a)'s comment must name the gate only, never the script's stderr"
assert_contains "${P67_ACCEPTANCE}" 'names the gate only' "gate (a)'s comment must name the gate only"

# 4. Acceptance Review runs the pre-PR flag and persists the script's full stdout.
assert_contains "${P67_ACCEPTANCE}" 'pre-PR pass, `pending-pr` allowed' "step 1 must tell the reviewer this is the pre-PR pass"
assert_contains "${P67_ACCEPTANCE}" 'acceptance-verdict.sh" "$RUN_DIR/acceptance.md" --allow-pending-pr > "$RUN_DIR/acceptance-verdict.txt"' "step 3 must run the script with --allow-pending-pr and redirect its stdout"
assert_contains "${P67_ACCEPTANCE}" 'append `--ui-local` after `--allow-pending-pr` when `isUiTicket` is true' "step 3 must add --ui-local for a UI ticket"
assert_contains "${P67_ACCEPTANCE}" 'full stdout' "step 3 must persist the script's full stdout, not only its first line"
assert_lacks "${P67_ACCEPTANCE}" 'Record the first output line' "step 3 must no longer record only the first output line"
assert_order "${P67_ACCEPTANCE}" "Acceptance Review step order" 'pre-PR pass, `pending-pr` allowed' '--allow-pending-pr > "$RUN_DIR/acceptance-verdict.txt"'

# 5. The routine: steps 1-4 in order, banner, marker, post, label, stop.
assert_order "${P67_ROUTINE}" "## Unattended Review Stop step order" \
  '1. **Write the body.**' \
  'mkdir -p "${TMPDIR:-/tmp}/cenci"' \
  'cenci-review-stop-<id>-<session-uuid>.md' \
  '> 🤖 **cenci** — review-stage stop posted by `/cenci:implement` (Phase 6 + 7).' \
  'the gate name' \
  'the blocking rows or findings' \
  '`<!-- cenci-review-stop -->` on its own non-blockquoted line' \
  '2. **Post it.**' \
  '`gh issue comment <id> --repo <owner>/<repo> --body-file <file>`' \
  'retry once' \
  '3. **Swap the label.**' \
  '`cenci pipeline label <id> --transition input-needed`' \
  'even after two failed posts' \
  '`errors[]`' \
  '4. **Stop.**' \
  'stop every background shell' \
  'without asking'
assert_contains "${P67_ROUTINE}" '${TMPDIR:-/tmp}/cenci/cenci-review-stop-<id>-<session-uuid>.md' "routine step 1 must scope the body file by ticket id and session uuid"
assert_contains "${P67_ROUTINE}" 'confirm it succeeded' "routine step 1 must verify mkdir -p"
assert_contains "${P67_ROUTINE}" '> Dispatch does not resume this stop automatically; re-run `/cenci:implement <id>` from an attended session.' "routine banner must say dispatch does not resume the stop"
assert_contains "${P67_ROUTINE}" 'verify the post succeeded' "routine step 2 must verify the post"
assert_contains "${P67_ROUTINE}" 'so the ticket is never left `Working` on a dead window' "routine step 3 must still apply the label after two failed posts"
assert_contains "${P67_ROUTINE}" 'name the failed post' "routine step 4 must name a failed post"
assert_contains "${P67_ROUTINE}" 'report the comment link' "routine step 4 must report the comment link"
assert_contains "${P67_ROUTINE}" 'Ticketless mode: skip steps 1-3' "the routine must skip the comment and label in ticketless mode"
assert_contains "${P67_ROUTINE}" 'posts one new `review-stop` comment' "a repeated gate hit must post one new comment"
assert_lacks "${P67_ROUTINE}" 'AskUserQuestion' "the routine itself must never reach AskUserQuestion"

# 6. Row/finding formats and the secrecy precedence sentence (#979).
assert_contains "${P67_ROUTINE}" '`<n> [<kind>] <item> — <status>`' "blocking acceptance rows must use the <n> [<kind>] <item> — <status> form"
assert_contains "${P67_ROUTINE}" 'one line each with the file or area' "code-review and silent-failure findings must be one line each"
assert_contains "${P67_ROUTINE}" 'one neutral line plus the file or area' "security findings must be one neutral line plus the file or area"
assert_contains "${P67_ROUTINE}" 'never exploitable detail' "security findings must never carry exploitable detail"
assert_contains "${P67_ROUTINE}" 'file contents, configuration values, credentials or raw command output' "the comment must exclude file contents, configuration values, credentials and raw command output"
assert_contains "${P67_ROUTINE}" 'takes precedence over carrying any finding or row verbatim' "the routine must state secrecy precedence over verbatim carrying"

# 7. The Codex mirror: portable wording, both branches, no Claude-only tool.
require_file CODEX_CONTENT "${CODEX_MD}"
assert_contains "${CODEX_CONTENT}" 'acceptance-verdict.sh" <table> --allow-pending-pr' "codex.md must run the verdict with the pre-PR flag"
assert_contains "${CODEX_CONTENT}" 'pre-PR pass, `pending-pr` allowed' "codex.md must brief the reviewer on the pre-PR pass"
assert_contains "${CODEX_CONTENT}" '`CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`' "codex.md must carry the unattended predicate"
assert_contains "${CODEX_CONTENT}" '`config-unreadable`' "codex.md must name config-unreadable as not host-config"
assert_contains "${CODEX_CONTENT}" "attended: ask through the client's available user-input mechanism" "codex.md must carry the portable attended branch"
assert_contains "${CODEX_CONTENT}" 'unattended: post the `<!-- cenci-review-stop -->` comment' "codex.md must carry the unattended comment"
assert_contains "${CODEX_CONTENT}" 'run `cenci pipeline label <id> --transition input-needed`' "codex.md must carry the Input Needed transition"
assert_contains "${CODEX_CONTENT}" 'run `checkpoint.mjs block` at `review` and the **Goal lifecycle** stop step' "codex.md must block the review checkpoint and run the Goal lifecycle stop step"
assert_lacks "${CODEX_CONTENT}" 'then stop and ask' "codex.md must not keep the bare 'then stop and ask'"
assert_lacks "${CODEX_CONTENT}" 'AskUserQuestion' "codex.md must not name the Claude-only AskUserQuestion tool"
assert_contains "${CODEX_CONTENT}" '`--ui --allow-pending-pr`' "codex.md must re-run the UI verdict with the pre-PR flag"
assert_contains "${CODEX_CONTENT}" 'validated Size Acceptance or (ticket mode and a pending PR-time trigger)' "codex.md must widen the hold trigger"
assert_contains "${CODEX_CONTENT}" '`pendingPrHold`' "codex.md must carry pendingPrHold to the arm recheck"
assert_contains "${CODEX_CONTENT}" '`automerge hold not verified`' "codex.md must report an unverified pending-PR hold"
assert_contains "${CODEX_CONTENT}" '`### Pending PR-time items`' "codex.md must carry the pending list"
assert_contains "${CODEX_CONTENT}" '`- [ ] PR-time (pending): <n> <item> — verify on this PR before merge`' "codex.md must carry the pending item line"
assert_contains "${CODEX_CONTENT}" '`- [ ] Acceptance: <k> PR-time item(s) pending — not mergeable on green checks alone`' "codex.md must carry the pending checklist line"
assert_lacks "${CODEX_CONTENT}" 'Runs without acceptance skip this recheck' "codex.md must reword the arm-recheck skip rule for both triggers"
assert_count "${CODEX_CONTENT}" 'accepted-size-hold.sh" "<owner>/<repo>" "<ticketId>"' 2 "codex.md must keep exactly the creation and arm hold commands"

# 8. The registry row and the Input Needed applier.
require_file ATTR_CONTENT "${ATTRIBUTION_DOC}"
assert_contains "${ATTR_CONTENT}" '| `review-stop` | `skills/implement/phases/phase-6-7-review.md` — `## Unattended Review Stop` | `<!-- cenci-review-stop -->` |' "comment-attribution.md registry must record the review-stop kind"
assert_contains "${ATTR_CONTENT}" "flow's ten kinds" "comment-attribution.md must count ten flow kinds"
assert_lacks "${ATTR_CONTENT}" "flow's nine kinds" "comment-attribution.md must drop the stale nine-kinds count"
require_file BOARD_CONTENT "${BOARD_LABELS_DOC}"
INPUT_NEEDED_ROW="$(grep -F '| `Input Needed` |' "${BOARD_LABELS_DOC}")"
assert_contains "${INPUT_NEEDED_ROW}" 'unattended review-stage stop' "board-labels.md Input Needed applier must name the unattended review-stage stop"

# 9. Phase 9: pre-PR flag at the UI re-run, the widened hold, the pending list.
P9_SCREENSHOTS="$(extract_section "${PHASE9}" '## Screenshots (UI Work)')"
P9_PR="$(extract_section "${PHASE9}" '## PR')"
P9_BABYSIT="$(extract_section "${PHASE9}" '## Babysit')"
assert_contains "${P9_SCREENSHOTS}" 'acceptance-verdict.sh" "$RUN_DIR/acceptance.md" --ui --allow-pending-pr > "$RUN_DIR/acceptance-verdict.txt"' "Screenshots step 6 must re-run the UI verdict with the pre-PR flag and persist its full stdout"
assert_contains "${P9_SCREENSHOTS}" 'full stdout' "Screenshots step 6 must overwrite the verdict file with the full stdout"
assert_contains "${P9_PR}" 'validated Size Acceptance or (ticket mode and a pending PR-time trigger)' "## PR hold must widen its trigger"
assert_contains "${P9_PR}" 'regardless of the measured size' "## PR hold must keep the accepted-size wording"
assert_contains "${P9_PR}" '`pending-pr=<k>` with k > 0' "## PR hold must trigger on pending-pr=<k> with k > 0"
assert_contains "${P9_PR}" 'absent or unreadable' "## PR hold must fail closed on an absent or unreadable verdict file"
assert_contains "${P9_PR}" '`pendingPrHold`' "## PR must record pendingPrHold for Babysit"
assert_contains "${P9_PR}" '`automerge hold not verified`' "## PR must name the failure literal"
assert_contains "${P9_PR}" 'grant=absent' "## PR must say a ticket without the grant continues"
assert_contains "${P9_PR}" 'Runs with neither trigger' "## PR must reword the skip rule for both triggers"
assert_lacks "${P9_PR}" 'Ordinary runs without a Size' "## PR must drop the Size-Acceptance-only skip wording"
assert_contains "${P9_PR}" '### Pending PR-time items' "the PR body template must list pending items under ## Acceptance"
assert_contains "${P9_PR}" '- [ ] PR-time (pending): <n> <item> — verify on this PR before merge' "the pending item line must match the AC literal"
assert_contains "${P9_PR}" '- [ ] Acceptance: <k> PR-time item(s) pending — not mergeable on green checks alone' "the pending checklist line must match the AC literal"
assert_contains "${P9_PR}" 'never re-parsed from `$RUN_DIR/acceptance.md`' "the pending list must come from the script's own pending-pr: lines"
assert_contains "${P9_PR}" '`pending-pr: <n> [<kind>] <item>`' "the sourcing rule must name the script's pending-pr: line shape"
assert_contains "${P9_PR}" '`Acceptance: unknown (RUN_DIR lost' "a lost RUN_DIR must keep today's unknown acceptance line"
assert_count "${P9_PR}" 'accepted-size-hold.sh" "<owner>/<repo>" "<ticketId>"' 1 "## PR must keep exactly one creation-time hold command"
assert_contains "${P9_BABYSIT}" 'validated Size Acceptance or (ticket mode and `pendingPrHold`)' "## Babysit recheck must widen its trigger to pendingPrHold"
assert_contains "${P9_BABYSIT}" 'unknown counts as true' "## Babysit must fail closed when pendingPrHold is unknown"
assert_contains "${P9_BABYSIT}" '`automerge hold not verified`' "## Babysit must name the failure literal"
assert_contains "${P9_BABYSIT}" 'Runs with neither trigger skip this recheck' "## Babysit must reword the skip rule for both triggers"
assert_lacks "${P9_BABYSIT}" 'Runs without acceptance skip this recheck' "## Babysit must drop the Size-Acceptance-only skip wording"
assert_count "${P9_BABYSIT}" 'accepted-size-hold.sh" "<owner>/<repo>" "<ticketId>" --pr "<pr>"' 1 "## Babysit must keep exactly one arm-time hold command"

# 10. SKILL.md and the hold script's header name the new stop and the second caller.
require_file SKILL_CONTENT "${SKILL_MD}"
SKILL_PIPELINE="$(extract_section "${SKILL_MD}" '## Pipeline')"
assert_contains "${SKILL_PIPELINE}" 'unattended review-stage stop' "SKILL.md must list the unattended review-stage stop among the mid-pipeline stop reasons"
assert_contains "${SKILL_PIPELINE}" '`## Unattended Review Stop`' "SKILL.md must point the stop reason at the routine"
assert_contains "${SKILL_PIPELINE}" 'pending PR-time' "SKILL.md must widen the accepted-size-hold paragraph to the pending PR-time caller"
[[ -f "${HOLD_SCRIPT}" ]] || fail "file not found: ${HOLD_SCRIPT}"
HOLD_HEADER="$(sed -n '1,12p' "${HOLD_SCRIPT}")"
assert_contains "${HOLD_HEADER}" 'pending PR-time' "accepted-size-hold.sh header must name the pending PR-time caller"

# 11. The autonomous-loop guide.
require_file LOOP_CONTENT "${LOOP_DOC}"
LOOP_STOPS="$(extract_section "${LOOP_DOC}" '## What still stops the machine')"
assert_contains "${LOOP_STOPS}" '**An unattended review-stage gate stops on the ticket.**' "autonomous-loop.md must describe the review-stage stop"
assert_contains "${LOOP_STOPS}" '`review-stop` comment' "autonomous-loop.md must name the review-stop comment"
assert_contains "${LOOP_STOPS}" '`Input Needed`' "autonomous-loop.md must name the Input Needed label"
assert_contains "${LOOP_STOPS}" 'does not resume the run' "autonomous-loop.md must say dispatch does not resume the run"
assert_contains "${LOOP_STOPS}" '**A PR with pending PR-time items is not merged on green checks.**' "autonomous-loop.md must describe the pending PR-time hold"
assert_contains "${LOOP_STOPS}" 'revokes the live `automerge:ok` grant' "autonomous-loop.md must say pending items revoke automerge:ok"
assert_contains "${LOOP_STOPS}" 'until a human verifies' "autonomous-loop.md must say the revoke lasts until a human verifies the items"
assert_contains "${LOOP_STOPS}" 'fresh session' "autonomous-loop.md must mention the fresh-session Phase 9 resume revoking the grant"

# 12. Review-fix round: the pending-PR trigger is decided on the SHAPE of the
# verdict file's first line (fail closed), on both surfaces.
slice_between() {
  # $1=haystack $2=start marker $3=end marker -- prints the text after the first
  # start marker up to the first end marker after it; prints nothing when either is absent.
  [[ "$1" == *"$2"* ]] || return 0
  local rest="${1#*"$2"}"
  [[ "${rest}" == *"$3"* ]] || return 0
  printf '%s' "${rest%%"$3"*}"
}
SHAPE_FALSE='is false only when the first line of `$RUN_DIR/acceptance-verdict.txt` is a well-formed verdict line'
SHAPE_LINE='`covered=<n> partial=<n> missing=<n> unrequested=<n> verdict=<pass|fail>` with no `pending-pr=` field'
SHAPE_TRUE='An empty, truncated or malformed first line counts as true'
assert_contains "${P9_PR}" "${SHAPE_FALSE}" "## PR must define pendingPrHold as false only for a well-formed first line"
assert_contains "${P9_PR}" "${SHAPE_LINE}" "## PR must spell the well-formed verdict line shape with no pending-pr field"
assert_contains "${P9_PR}" "${SHAPE_TRUE}" "## PR must count an empty or malformed first line as true"
assert_contains "${P9_PR}" 'or an unknown `$RUN_DIR`' "## PR must keep an unknown RUN_DIR counting as true"
assert_lacks "${P9_PR}" 'The trigger is true when its first line carries' "## PR must drop the substring-presence trigger wording"
assert_contains "${CODEX_CONTENT}" "${SHAPE_FALSE}" "codex.md must define pendingPrHold as false only for a well-formed first line"
assert_contains "${CODEX_CONTENT}" "${SHAPE_LINE}" "codex.md must spell the well-formed verdict line shape with no pending-pr field"
assert_contains "${CODEX_CONTENT}" "${SHAPE_TRUE}" "codex.md must count an empty or malformed first line as true"
assert_contains "${CODEX_CONTENT}" 'or an unknown `$RUN_DIR`' "codex.md must keep an unknown RUN_DIR counting as true"
assert_lacks "${CODEX_CONTENT}" 'it is true when the first line carries' "codex.md must drop the substring-presence trigger wording"

# 13. Exit-2 cleanup of the verdict file at every script call site.
P67_STEP3="$(slice_between "${P67_ACCEPTANCE}" '3. **Compute the verdict mechanically**' '4. **Fail')"
P67_STEP4="$(slice_between "${P67_ACCEPTANCE}" '4. **Fail' '5. **Pass')"
RM_VERDICT='run `rm -f "$RUN_DIR/acceptance-verdict.txt"`'
assert_contains "${P67_STEP3}" "Exit 2 (malformed table, zero rows) is treated as a fail: ${RM_VERDICT}" "Phase 6 + 7 step 3 must remove the verdict file on exit 2"
assert_contains "${P9_SCREENSHOTS}" "On exit 2, ${RM_VERDICT}" "Phase 9 Screenshots step 6 must remove the verdict file on exit 2"
CODEX_P67_CALL="$(slice_between "${CODEX_CONTENT}" 'persist its `## Acceptance Review` table' 'Then run the configured reviews.')"
CODEX_P9_CALL="$(slice_between "${CODEX_CONTENT}" 're-run the verdict with `--ui --allow-pending-pr`' 'A PR one size above its ticket')"
assert_contains "${CODEX_P67_CALL}" 'acceptance-verdict.txt' "codex.md Phase 6 + 7 call-site slice must be non-empty and hold the verdict file"
assert_contains "${CODEX_P9_CALL}" 'acceptance-verdict.txt' "codex.md Phase 9 call-site slice must be non-empty and hold the verdict file"
assert_contains "${CODEX_P67_CALL}" "On exit 2, ${RM_VERDICT}" "codex.md Phase 6 + 7 call site must remove the verdict file on exit 2"
assert_contains "${CODEX_P9_CALL}" "On exit 2, ${RM_VERDICT}" "codex.md Phase 9 --ui --allow-pending-pr call site must remove the verdict file on exit 2"
assert_count "${CODEX_CONTENT}" "${RM_VERDICT}" 2 "codex.md must carry the exit-2 cleanup at exactly its two call sites"

# 14. Codex #979 precedence and the gate (a) carve-out.
CODEX_STOP="$(slice_between "${CODEX_CONTENT}" 'Decide attended or unattended once' 'Then run the configured reviews.')"
assert_contains "${CODEX_STOP}" 'This rule takes precedence over carrying any finding or row verbatim (#979)' "codex.md must state secrecy precedence over verbatim carrying"
assert_contains "${CODEX_STOP}" "gate (a) names the gate only, never the script's message" "codex.md must carry the gate (a) carve-out"
assert_lacks "${CODEX_CONTENT}" 'AskUserQuestion' "codex.md must still not name AskUserQuestion after the review-fix edits"

# 15. Step-4 read-back and the RUN_DIR guard, on both surfaces.
READ_BACK='rows read from `$RUN_DIR/acceptance-verdict.txt`'
GUARD_SET='confirm `$RUN_DIR` is set, non-empty and an existing directory before this call'
GUARD_EXIT1='an exit 1 with no `blocking:` or `ui-evidence-missing:` line in the file is an infrastructure error: stop and report, never a fix round'
assert_contains "${P67_STEP4}" "${READ_BACK}" "Acceptance Review step 4 must read the blocking rows back from the verdict file"
assert_contains "${P67_STEP4}" '(the file step 3 wrote)' "Acceptance Review step 4 must name step 3 as the writer of the verdict file"
assert_contains "${P67_STEP3}" "${GUARD_SET}" "Acceptance Review step 3 must guard RUN_DIR before the redirected call"
assert_contains "${P67_STEP3}" "${GUARD_EXIT1}" "Acceptance Review step 3 must treat an exit 1 with no rows as an infrastructure error"
assert_order "${P67_STEP3}" "Acceptance Review step 3 guard order" "${GUARD_SET}" 'acceptance-verdict.sh" "$RUN_DIR/acceptance.md" --allow-pending-pr > "$RUN_DIR/acceptance-verdict.txt"'
assert_contains "${CODEX_P67_CALL}" "${READ_BACK}" "codex.md must read the blocking rows back from the verdict file"
assert_contains "${CODEX_P67_CALL}" "${GUARD_SET}" "codex.md must guard RUN_DIR before the redirected call"
assert_contains "${CODEX_P67_CALL}" "${GUARD_EXIT1}" "codex.md must treat an exit 1 with no rows as an infrastructure error"
assert_order "${CODEX_P67_CALL}" "codex.md guard order" "${GUARD_SET}" 'acceptance-verdict.sh" <table>'

echo "implement-review-unattended-stop.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
