#!/usr/bin/env bash
# babysit-host-supervisor-contract.test.sh — contract test for tickets #977
# ("Make Phase 9 and the babysit skill tell the truth about where the
# supervisor runs") and #1787 ("classify the babysit arm by its structured
# result in Phase 9 and Codex", 3/3 of #1739).
#
# #977 made the clients stop claiming the PR is always "open and being
# watched". #1787 replaces the text-prefix guesses (`not armed: `,
# `arm status unknown: `) and the "re-arm is safe" advice with the structured
# result of `cenci babysit <pr> --json`: the client classifies by the
# `outcome` key (`confirmed`, `duplicate`, `pending`, `unknown`, `refused`),
# reports "watched" only for `confirmed` and `duplicate`, and on a resume
# verifies the existing PR and reads `cenci babysit status <pr> --json`
# before arming. The CLI contract itself (`watch/babysit_cmd.go`,
# `watch/internal/babysit/babysit.go`, `watch/internal/ipc/event.go`) shipped
# with #1785 and #1786.
#
# This test asserts, by grepping the real committed doc/skill content (never
# by re-implementing the procedure or the CLI), that:
#   1. (P13) phase-9-pr.md's `## Babysit` launches `--json`, classifies by the
#      `outcome` key, scopes the watched form to `confirmed`/`duplicate`
#      only, names `pending`/`unknown`/`refused` in the not-watched form with
#      `cenci babysit status <pr-number>` as the follow-up, relays the reason
#      verbatim, keeps the host tmux-pane arm command and the green phase.
#   2. (P14) the same section, before the launch, verifies the existing PR
#      with `gh pr view`, reads `cenci babysit status <pr-number> --json`,
#      skips arming on a live `confirmed` supervision, never arms from a
#      recorded URL alone and points at the single-PR rule; and the
#      `## Labels` sentence no longer calls a not-armed PR stateless.
#   3. (P35) implement/SKILL.md's single-deliverable paragraph reports
#      "watched" by `outcome` (`confirmed` or `duplicate`).
#   4. (P35) babysit/SKILL.md's `## Where the supervisor runs` names the five
#      `--json` outcomes, follows `pending` up with `cenci babysit status`,
#      no longer says a re-arm "safely no-ops", and keeps the host state-dir
#      facts and the unchanged `allowed-tools` grant.
#   5. docs/autonomous-loop.md's `## What still stops the machine` section
#      names the forwarded/sandboxed arming path and the not-armed outcome.
#   6. Anti-drift cross-check: the `outcome` literals the clients classify by
#      exist in the CLI's own source of truth (ipc.ArmOutcome*, the
#      `json:"outcome"` field, the status `[--json]` usage); the `not armed`
#      human literal docs/autonomous-loop.md still quotes stays in arm.go.
#   7. (P15) codex.md carries the same `outcome` classification and resume
#      check as Phase 9 (whitespace-normalized: codex.md is hard-wrapped),
#      and neither file keeps the text-prefix classification or the
#      "re-arm is safe" advice.
#
# Every assertion is bound to its section or line (extract_section,
# extract_line, extract_paragraph, text before a marker) per
# docs/shell-scripting-gotchas.md rule 3, so the many unrelated mentions of
# `pending`, `confirmed` or `cenci babysit` elsewhere in these files can
# never satisfy it.
#
# Follows the fixture-free idiom of
# autonomous-loop-protectedpaths-trailing-slash.test.sh (REPO_ROOT resolved
# from FLOW_DIR/.. to reach repo-root docs/ and watch/, a `failures=` counter,
# require_file failing closed) and doc-ownership-contract.test.sh
# (extract_section binding an assertion to its heading so a match landing
# elsewhere in a long file can never pass vacuously).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "babysit-host-supervisor-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "babysit-host-supervisor-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_ROOT="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "babysit-host-supervisor-contract.test.sh: failed to resolve repository root." >&2; exit 2; }
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

# read_file_raw <absolute-path> — pure extraction, no fail() side effect
# here: it is deliberately safe to call inside a $(...) command substitution
# (flow/docs/shell-scripting-gotchas.md rule on fail()-in-command-substitution).
read_file_raw() {
  cat "$1" 2>/dev/null
}

# require_file <result-var> <absolute-path> — nameref wrapper that assigns
# the real committed file's content into <result-var>, or fails closed with a
# distinct "not found" message and assigns "" if not found. Must NOT be
# invoked via $(...).
require_file() {
  local -n _result="$1"
  local _path="$2"
  local _content
  if ! _content="$(read_file_raw "${_path}")"; then
    fail "${_path}: file not found/unreadable"
    _result=""
    return 1
  fi
  _result="${_content}"
}

assert_contains() {
  local content="$1" pattern="$2" label="$3"
  [[ -n "${pattern}" ]] || { fail "${label}: empty required pattern (test bug)"; return; }
  [[ "${content}" == *"${pattern}"* ]] || fail "${label}: required text missing: [${pattern}]"
}

assert_not_contains() {
  local content="$1" pattern="$2" label="$3"
  [[ -n "${pattern}" ]] || { fail "${label}: empty forbidden pattern (test bug)"; return; }
  [[ "${content}" != *"${pattern}"* ]] || fail "${label}: forbidden text present: [${pattern}]"
}

# assert_contains_any <content> <label> <pattern...> — pass if any <pattern>
# is a substring of <content>.
assert_contains_any() {
  local content="$1" label="$2"
  shift 2
  local pattern
  for pattern in "$@"; do
    [[ "${content}" == *"${pattern}"* ]] && return 0
  done
  fail "${label}: expected one of [$*] not found"
  return 1
}

# assert_line_matches <content> <ERE> <label> — pass if some line of <content>
# matches the extended regex. Used for the Go source literals, whose
# alignment whitespace gofmt controls.
assert_line_matches() {
  local content="$1" pattern="$2" label="$3"
  [[ -n "${pattern}" ]] || { fail "${label}: empty required pattern (test bug)"; return; }
  grep -Eq -e "${pattern}" <<<"${content}" || fail "${label}: no line matches [${pattern}]"
}

# assert_before <content> <first> <second> <label> — ordering contract (same
# shape as implement-babysit-launch.test.sh's helper): both markers must be
# present and <first> must start earlier than <second>.
assert_before() {
  local content="$1" first="$2" second="$3" label="$4"
  local before_first before_second
  [[ -n "${first}" && -n "${second}" ]] || { fail "${label}: empty ordering marker (test bug)"; return; }
  [[ "${content}" == *"${first}"* ]] || { fail "${label}: first marker missing: [${first}]"; return; }
  [[ "${content}" == *"${second}"* ]] || { fail "${label}: second marker missing: [${second}]"; return; }
  before_first="${content%%"${first}"*}"
  before_second="${content%%"${second}"*}"
  [[ "${#before_first}" -lt "${#before_second}" ]] || fail "${label}: markers are out of order"
}

# extract_section <content> <exact-heading-line> — prints the body under that
# heading, up to the next `## ` heading. Pure, safe inside $(...). Assertions
# scoped through this cannot pass on a match that landed somewhere else in
# the file.
extract_section() {
  local content="$1" heading="$2"
  awk -v h="${heading}" '
    $0 == h { inside = 1; next }
    inside && /^## / { exit }
    inside { print }
  ' <<<"${content}"
}

# extract_line <content> <literal-substring> — prints the first line
# containing the substring, for assertions that must bind to one specific
# line/paragraph rather than the whole file.
extract_line() {
  local content="$1" needle="$2"
  grep -F -m1 -e "${needle}" <<<"${content}"
}

# extract_paragraph <content> <literal-substring> — prints the paragraph
# (consecutive non-blank lines) that starts at the first line containing the
# substring. Survives hard-wrapping of that paragraph; stops at the blank
# line, so it never leaks into the quoted report block that follows it.
extract_paragraph() {
  local content="$1" needle="$2"
  awk -v n="${needle}" '
    !on && index($0, n) { on = 1 }
    on { if ($0 == "") exit; print }
  ' <<<"${content}"
}

# extract_from <content> <literal-substring> — prints from the first line
# containing the substring through the end of <content>.
extract_from() {
  local content="$1" needle="$2"
  awk -v n="${needle}" '
    !on && index($0, n) { on = 1 }
    on { print }
  ' <<<"${content}"
}

# normalize_ws <text> — collapses every run of whitespace (newlines included)
# to one space, so a phrase hard-wrapped across source lines still matches
# (flow/docs/shell-scripting-gotchas.md rule 6; mirrors parity's
# `_contains_ws_insensitive`).
normalize_ws() {
  printf '%s' "$1" | tr -s '[:space:]' ' '
}

# text_before <content> <literal-marker> — prints everything before the first
# occurrence of the marker (the whole content when it is absent).
text_before() {
  local content="$1" marker="$2"
  printf '%s' "${content%%"${marker}"*}"
}

# text_after <content> <literal-marker> — prints everything from the first
# occurrence of the marker on (empty when it is absent).
text_after() {
  local content="$1" marker="$2"
  [[ "${content}" == *"${marker}"* ]] || return 0
  printf '%s' "${marker}${content#*"${marker}"}"
}

LAUNCH_MARKER='cenci babysit <pr-number> --agent claude --interval <interval>'

# =====================================================================
# 1. (P13) phase-9-pr.md `## Babysit` — launches with --json, classifies by
#    the `outcome` key, scopes the watched form to confirmed/duplicate, names
#    pending/unknown/refused in the not-watched form together with
#    `cenci babysit status <pr-number>`, relays the reason verbatim, keeps the
#    host tmux-pane arm command and the green phase.
# =====================================================================
FILE="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
P9_CONTENT=""
BABYSIT_SECTION=""
if require_file CONTENT "${FILE}"; then
  P9_CONTENT="${CONTENT}"
  BABYSIT_SECTION="$(extract_section "${CONTENT}" '## Babysit')"
  if [[ -z "${BABYSIT_SECTION}" ]]; then
    fail "phase-9-pr.md: ## Babysit section not found"
  else
    # The launch line (step 2's fenced command) carries --json; bound to the
    # exact launch command so a --json elsewhere cannot satisfy it.
    LAUNCH_LINE="$(extract_line "${BABYSIT_SECTION}" "${LAUNCH_MARKER}")"
    if [[ -z "${LAUNCH_LINE}" ]]; then
      fail "phase-9-pr.md (## Babysit has no launch line starting [${LAUNCH_MARKER}])"
    else
      assert_contains "${LAUNCH_LINE}" "--json" \
        "phase-9-pr.md (## Babysit launch line carries --json)"
    fi
    assert_contains "${BABYSIT_SECTION}" "cenci babysit <pr-number> --agent claude --json" \
      "phase-9-pr.md (## Babysit spells out the drop-interval launch with --json)"
    assert_contains "${BABYSIT_SECTION}" '`outcome` key' \
      "phase-9-pr.md (## Babysit classifies by the outcome key)"

    # Step 3 (classification) bound to its own text: from the step's heading to
    # the "Then, report the terminal state" lead-in of the two forms. The Resume
    # check paragraph before it also says "undecodable output", so a section-wide
    # match could not tell whether step 3 itself classifies that output.
    STEP3_BODY="$(text_before "$(text_after "${BABYSIT_SECTION}" '3. **Classify by the `outcome` key')" 'Then, report the terminal state')"
    if [[ -z "${STEP3_BODY}" ]]; then
      fail "phase-9-pr.md (## Babysit has no step 3 classification text)"
    else
      assert_contains "${STEP3_BODY}" 'stdout that does not decode as one JSON object, an object without an `outcome` key, an unrecognised value, or no output at all' \
        "phase-9-pr.md (Q&A 4: step 3 names every unclassifiable-output case)"
      assert_contains "${STEP3_BODY}" 'is classified as `unknown`' \
        "phase-9-pr.md (Q&A 4: step 3 classifies unclassifiable output as unknown)"
      assert_contains "${STEP3_BODY}" 'an older `cenci` that rejects `--json` with exit 2' \
        "phase-9-pr.md (Q&A 4: step 3 names an older binary rejecting --json as the example)"
      assert_contains "${STEP3_BODY}" 'No PR comment is posted for any outcome' \
        "phase-9-pr.md (Q&A boundary: arm reporting stays terminal-only, no PR comment)"
      assert_contains "${STEP3_BODY}" 'terminal-output-only reporting' \
        "phase-9-pr.md (Q&A boundary: the no-comment rule names terminal-output-only reporting)"
      assert_contains "${STEP3_BODY}" 'the human text, the exit code alone and `CENCI_SANDBOX` never decide the classification' \
        "phase-9-pr.md (step 3 classifies by outcome alone, never by the exit code or the human text)"
      # Each remaining outcome bullet carries its own meaning: `duplicate` is
      # expected success, `pending` is never claimed as watching and is
      # followed up with the status read.
      DUPLICATE_BULLET="$(extract_line "${STEP3_BODY}" '- **`duplicate`**')"
      if [[ -z "${DUPLICATE_BULLET}" ]]; then
        fail "phase-9-pr.md (step 3 has no **duplicate** bullet)"
      else
        assert_contains "${DUPLICATE_BULLET}" 'a live supervisor already watches this PR' \
          "phase-9-pr.md (step 3: duplicate means a live supervisor already watches the PR)"
        assert_contains "${DUPLICATE_BULLET}" 'Expected success' \
          "phase-9-pr.md (step 3: duplicate is expected success)"
      fi
      PENDING_BULLET="$(extract_line "${STEP3_BODY}" '- **`pending`**')"
      if [[ -z "${PENDING_BULLET}" ]]; then
        fail "phase-9-pr.md (step 3 has no **pending** bullet)"
      else
        assert_contains "${PENDING_BULLET}" 'do not claim it is watching; the follow-up is `cenci babysit status <pr-number>`' \
          "phase-9-pr.md (step 3: pending is never claimed as watching and is followed up with status)"
      fi
      UNKNOWN_BULLET="$(extract_line "${STEP3_BODY}" '- **`unknown`**')"
      if [[ -z "${UNKNOWN_BULLET}" ]]; then
        fail "phase-9-pr.md (step 3 has no **unknown** bullet)"
      else
        assert_contains "${UNKNOWN_BULLET}" 'no usable receipt arrived' \
          "phase-9-pr.md (step 3: unknown means no usable receipt arrived)"
      fi
      REFUSED_BULLET="$(extract_line "${STEP3_BODY}" '- **`refused`**')"
      if [[ -z "${REFUSED_BULLET}" ]]; then
        fail "phase-9-pr.md (step 3 has no **refused** bullet)"
      else
        assert_contains "${REFUSED_BULLET}" 'the arm was rejected, or the supervisor died before it confirmed' \
          "phase-9-pr.md (step 3: refused means the arm was rejected or the supervisor died)"
      fi
      # The `confirmed` bullet adds the host line when `where` is `forwarded`.
      CONFIRMED_BULLET="$(extract_line "${STEP3_BODY}" '- **`confirmed`**')"
      if [[ -z "${CONFIRMED_BULLET}" ]]; then
        fail "phase-9-pr.md (step 3 has no **confirmed** bullet)"
      else
        assert_contains "${CONFIRMED_BULLET}" 'When `where` is `forwarded`' \
          "phase-9-pr.md (step 3: confirmed with where=forwarded is called out)"
        assert_contains "${CONFIRMED_BULLET}" 'the supervisor runs on the host, never inside this sandbox' \
          "phase-9-pr.md (step 3: a forwarded confirmed arm runs on the host, not in the sandbox)"
      fi
    fi

    # Watched form: confirmed and duplicate only — never pending. Bound to the
    # **Watched form** paragraph (up to its blank line), not the whole section,
    # where `pending` is legitimately named by the not-watched form.
    WATCHED_PARA="$(extract_paragraph "${BABYSIT_SECTION}" '**Watched form**')"
    if [[ -z "${WATCHED_PARA}" ]]; then
      fail "phase-9-pr.md (## Babysit has no **Watched form** paragraph)"
    else
      assert_contains "${WATCHED_PARA}" '`confirmed`' \
        "phase-9-pr.md (**Watched form** names confirmed)"
      assert_contains "${WATCHED_PARA}" '`duplicate`' \
        "phase-9-pr.md (**Watched form** names duplicate)"
      assert_not_contains "${WATCHED_PARA}" '`pending`' \
        "phase-9-pr.md (**Watched form** never names pending)"
      assert_not_contains "${WATCHED_PARA}" '`unknown`' \
        "phase-9-pr.md (**Watched form** never names unknown)"
      assert_not_contains "${WATCHED_PARA}" '`refused`' \
        "phase-9-pr.md (**Watched form** never names refused)"
    fi
    # The host line for a forwarded `confirmed` arm sits on the line after the
    # Watched form's quoted report, before the Not-watched form begins.
    WATCHED_TAIL="$(text_before "$(extract_from "${BABYSIT_SECTION}" '**Watched form**')" '**Not-watched form**')"
    assert_contains "${WATCHED_TAIL}" 'When `where` is `forwarded`, add one line stating the supervisor runs on the host, not inside this sandbox' \
      "phase-9-pr.md (Watched form adds a host line when where is forwarded)"

    # Not-watched form: pending, unknown and refused, the status follow-up,
    # the verbatim reason, and the host tmux-pane arm command.
    NOT_WATCHED_PARA="$(extract_paragraph "${BABYSIT_SECTION}" '**Not-watched form**')"
    NOT_WATCHED_TAIL="$(extract_from "${BABYSIT_SECTION}" '**Not-watched form**')"
    if [[ -z "${NOT_WATCHED_PARA}" ]]; then
      fail "phase-9-pr.md (## Babysit has no **Not-watched form** paragraph)"
    else
      assert_contains "${NOT_WATCHED_PARA}" '`pending`' \
        "phase-9-pr.md (**Not-watched form** names pending)"
      assert_contains "${NOT_WATCHED_PARA}" '`unknown`' \
        "phase-9-pr.md (**Not-watched form** names unknown)"
      assert_contains "${NOT_WATCHED_PARA}" '`refused`' \
        "phase-9-pr.md (**Not-watched form** names refused)"
      assert_contains "${NOT_WATCHED_TAIL}" "cenci babysit status <pr-number>" \
        "phase-9-pr.md (not-watched report names the status follow-up check)"
      assert_contains "${NOT_WATCHED_TAIL}" "verbatim" \
        "phase-9-pr.md (not-watched report relays the CLI's reason verbatim)"
      # The report carries the outcome (plan Files to Modify), on its own line
      # ahead of the Reason line, with the unclassifiable and unverified cases.
      OUTCOME_LINE="$(extract_line "${NOT_WATCHED_TAIL}" '> Outcome:')"
      if [[ -z "${OUTCOME_LINE}" ]]; then
        fail "phase-9-pr.md (not-watched report has no '> Outcome:' line)"
      else
        assert_contains "${OUTCOME_LINE}" 'the `outcome` value' \
          "phase-9-pr.md (not-watched report's Outcome line carries the outcome value)"
        assert_contains "${OUTCOME_LINE}" '`unknown` for unclassifiable output' \
          "phase-9-pr.md (not-watched report's Outcome line is unknown for unclassifiable output)"
        assert_contains "${OUTCOME_LINE}" 'none for an unverified PR' \
          "phase-9-pr.md (not-watched report's Outcome line is none for an unverified PR)"
      fi
      assert_before "${NOT_WATCHED_TAIL}" '> Outcome:' '> Reason:' \
        "phase-9-pr.md (not-watched report states the outcome before the reason)"
      assert_contains "${NOT_WATCHED_TAIL}" 'for unclassifiable output the exit code and first stderr line' \
        "phase-9-pr.md (not-watched Reason line covers unclassifiable output)"
      assert_contains "${NOT_WATCHED_PARA}" 'output that could not be classified' \
        "phase-9-pr.md (**Not-watched form** names unclassifiable output as a trigger)"
      # Bind the arm command to its "host tmux pane" context (grep -A, like
      # autonomous-loop-protectedpaths-trailing-slash.test.sh's BULLET_BLOCK):
      # `cenci babysit <pr-number> --agent claude` is also a prefix of the
      # launch command, so a bare substring check would pass vacuously.
      REARM_BLOCK="$(printf '%s\n' "${NOT_WATCHED_TAIL}" | grep -A 3 -F 'host tmux pane')"
      if [[ -z "${REARM_BLOCK}" ]]; then
        fail "phase-9-pr.md (not-watched report does not name a host tmux pane for the arm)"
      else
        assert_contains "${REARM_BLOCK}" "cenci babysit <pr-number> --agent claude" \
          "phase-9-pr.md (not-watched report prints the host arm command near the host tmux pane mention)"
      fi
    fi
    assert_contains_any "${BABYSIT_SECTION}" \
      "phase-9-pr.md (## Babysit forbids re-deriving/re-wording the reason)" \
      "re-derive" "re-word" "reword" "rederive"
    assert_contains_any "${BABYSIT_SECTION}" \
      "phase-9-pr.md (## Babysit states the phase stays green on this outcome)" \
      "stays green" "stay green" "keeps the phase green" "keeping the phase green" \
      "remains green" "phase remains green"

    # The old unconditional framing sentence ("Finally, report the terminal
    # state as the PR being open and watched, not as done/merged") must stay
    # gone — the terminal report is an outcome-classified two-form report,
    # never a single unconditional claim. Assert the specific replaced text at
    # the edit site (docs/shell-scripting-gotchas.md rule 3).
    assert_not_contains "${BABYSIT_SECTION}" \
      "Finally, report the terminal state as the PR being open and watched, not as done/merged:" \
      "phase-9-pr.md (## Babysit no longer frames the watched report as the phase's one unconditional terminal state)"

    # =================================================================
    # 2. (P14) The resume check, before the launch: everything in the section
    # ahead of the launch command. Bound that way so the not-watched form's
    # own "if it does not show a live `confirmed`" sentence, which follows the
    # launch, can never satisfy a resume assertion.
    # =================================================================
    PRE_LAUNCH="$(text_before "${BABYSIT_SECTION}" "${LAUNCH_MARKER}")"
    assert_contains "${PRE_LAUNCH}" "gh pr view" \
      "phase-9-pr.md (P14: resume verifies the existing PR with gh pr view before the launch)"
    assert_contains "${PRE_LAUNCH}" "OPEN" \
      "phase-9-pr.md (P14: resume requires the verified PR to be OPEN before the launch)"
    assert_contains "${PRE_LAUNCH}" "cenci babysit status <pr-number> --json" \
      "phase-9-pr.md (P14: resume reads the supervision status as JSON before the launch)"
    assert_before "${BABYSIT_SECTION}" "cenci babysit status <pr-number> --json" "${LAUNCH_MARKER}" \
      "phase-9-pr.md (P14: status is read before the launch line)"
    assert_contains "${PRE_LAUNCH}" 'live `confirmed`' \
      "phase-9-pr.md (P14: a live confirmed supervision skips arming)"
    assert_contains "${PRE_LAUNCH}" "supervisorLive" \
      "phase-9-pr.md (P14: the skip condition reads supervisorLive)"
    assert_contains_any "${PRE_LAUNCH}" \
      "phase-9-pr.md (P14: never arms from a recorded URL alone)" \
      "recorded URL" "recorded PR URL" "recorded artifact"
    assert_contains_any "${PRE_LAUNCH}" \
      "phase-9-pr.md (P14: points to the single-PR rule in ## PR, creating no second PR)" \
      "Single-deliverable" "single-deliverable" "single-PR rule"

    # Resume trigger scope (Q&A 1) and the unverified-PR path (Q&A 3), bound to
    # the **Resume check** paragraph itself: the check runs only on the two
    # recovery paths ("already exists" and "Created, continue"), a fresh
    # `gh pr create` from this entry skips it, and a PR that `gh pr view`
    # cannot confirm is never armed.
    RESUME_PARA="$(extract_paragraph "${BABYSIT_SECTION}" '**Resume check')"
    if [[ -z "${RESUME_PARA}" ]]; then
      fail "phase-9-pr.md (## Babysit has no **Resume check** paragraph)"
    else
      assert_contains "${RESUME_PARA}" 'did not create the PR when it reached this step through' \
        "phase-9-pr.md (Q&A 1: the resume check applies only when this entry did not create the PR)"
      assert_contains "${RESUME_PARA}" '"already exists" recovery' \
        "phase-9-pr.md (Q&A 1: the \"already exists\" recovery triggers the resume check)"
      assert_contains "${RESUME_PARA}" '"Created, continue" recovery' \
        "phase-9-pr.md (Q&A 1: the \"Created, continue\" recovery triggers the resume check)"
      assert_contains "${RESUME_PARA}" 'A fresh `gh pr create` from this entry cannot have a supervisor yet, so it skips this check and goes to step 1' \
        "phase-9-pr.md (Q&A 1: a freshly created PR skips the resume check)"
      assert_contains "${RESUME_PARA}" 'a live `confirmed` supervision already watches this PR: skip steps 1 to 3 and report the watched form below' \
        "phase-9-pr.md (a live confirmed supervision skips the launch and its classification, steps 1 to 3)"
      assert_contains "${RESUME_PARA}" 'A PR that cannot be verified is never armed' \
        "phase-9-pr.md (Q&A 3: an unverified PR is never armed)"
      assert_contains "${RESUME_PARA}" 'report the not-watched form below with the reason "PR could not be verified"' \
        "phase-9-pr.md (Q&A 3: an unverified PR is reported in the not-watched form with its reason)"
    fi
    assert_contains "${BABYSIT_SECTION}" 'for an unverified PR "PR could not be verified"' \
      "phase-9-pr.md (Q&A 3: the not-watched form's Reason line carries the unverified-PR reason)"
    # The not-watched form never claims a watch and keeps the phase green,
    # which is what makes the unverified-PR report a green-phase outcome.
    assert_contains "${NOT_WATCHED_PARA}" 'a PR that could not be verified' \
      "phase-9-pr.md (Q&A 3: **Not-watched form** names the unverified PR as a trigger)"
    assert_contains "${NOT_WATCHED_PARA}" 'the phase still stays green' \
      "phase-9-pr.md (Q&A 3: **Not-watched form** keeps the phase green)"
  fi

  # `## Labels` keeps its position (#924, asserted by implement-babysit-launch)
  # but may no longer call a not-armed PR stateless: a `pending` arm can
  # already have an `arming` state file that the close guard counts.
  LABELS_SECTION="$(extract_section "${CONTENT}" '## Labels')"
  if [[ -z "${LABELS_SECTION}" ]]; then
    fail "phase-9-pr.md: ## Labels section not found"
  else
    assert_not_contains "${LABELS_SECTION}" "a not-armed or arm-status-unknown PR simply has no supervisor state file yet" \
      "phase-9-pr.md (## Labels no longer states the outcome in text-prefix terms)"
    assert_contains "${LABELS_SECTION}" 'a `pending` arm may already have written an `arming` state file that the close guard counts' \
      "phase-9-pr.md (Q&A 8: ## Labels states a pending arm can already have an arming state file the close guard counts)"
    assert_contains "${LABELS_SECTION}" 'a `refused` or `unknown` arm may have written none' \
      "phase-9-pr.md (Q&A 8: ## Labels states a refused or unknown arm may have written no state file)"
  fi
fi

# =====================================================================
# 3. (P35) implement/SKILL.md — the single-deliverable paragraph reports
# "PR open and being watched" by `outcome` (confirmed or duplicate) and no
# longer enumerates the old host-armed/forwarded-armed/already-running forms
# (the multi-site restatement rule, flow/AGENTS.md #979). Bound to the
# **Single-deliverable invariant** line, not the whole file.
# =====================================================================
FILE="${FLOW_DIR}/skills/implement/SKILL.md"
if require_file CONTENT "${FILE}"; then
  SINGLE_LINE="$(extract_line "${CONTENT}" '**Single-deliverable invariant**')"
  if [[ -z "${SINGLE_LINE}" ]]; then
    fail "implement/SKILL.md: **Single-deliverable invariant** paragraph not found"
  else
    assert_contains "${SINGLE_LINE}" '`outcome`' \
      "implement/SKILL.md (P35: single-deliverable paragraph classifies by outcome)"
    assert_contains "${SINGLE_LINE}" '`confirmed`' \
      "implement/SKILL.md (P35: single-deliverable paragraph names confirmed)"
    assert_contains "${SINGLE_LINE}" '`duplicate`' \
      "implement/SKILL.md (P35: single-deliverable paragraph names duplicate)"
    assert_contains "${SINGLE_LINE}" 'only reports "PR open and being watched" when the `outcome` is `confirmed` or `duplicate`' \
      "implement/SKILL.md (P35: only confirmed or duplicate report the PR as watched)"
    assert_contains "${SINGLE_LINE}" '`pending`, `unknown` and `refused` (and output that cannot be classified) report "PR open, not being watched"' \
      "implement/SKILL.md (P35: pending, unknown and refused never report the PR as watched)"
    assert_not_contains "${SINGLE_LINE}" "host-armed, forwarded-armed, or already-running" \
      "implement/SKILL.md (P35: single-deliverable paragraph drops the old armed-form enumeration)"
    assert_contains "${SINGLE_LINE}" "not being watched" \
      "implement/SKILL.md (P35: single-deliverable paragraph keeps the not-watched report)"
  fi
fi

# =====================================================================
# 4. (P35) babysit/SKILL.md `## Where the supervisor runs` — the five --json
# outcomes, `pending` followed up with `cenci babysit status <pr>`, no
# "safely no-ops" advice; plus "the supervisor always runs on the host", the
# host state-dir path (with its fallback), and the <pr>.json/.log
# verification file pattern. `allowed-tools` must stay byte-identical
# (captured from the current committed file, not hardcoded, per this suite's
# own instructions — allowed-tools-sweep.test.sh independently pins the grant
# set, this is a second, narrower guard scoped to the no-new-grant constraint).
# The section is hard-wrapped, so its outcome prose is matched
# whitespace-normalized.
# =====================================================================
FILE="${FLOW_DIR}/skills/babysit/SKILL.md"
if require_file CONTENT "${FILE}"; then
  CURRENT_ALLOWED_TOOLS_LINE="$(extract_line "${CONTENT}" 'allowed-tools:')"
  EXPECTED_ALLOWED_TOOLS_LINE='allowed-tools: Read, Bash(cenci babysit:*), Bash(sh "${CLAUDE_PLUGIN_ROOT}/hooks/scripts/resolve-babysit-interval.sh":*)'
  if [[ -z "${CURRENT_ALLOWED_TOOLS_LINE}" ]]; then
    fail "babysit/SKILL.md: allowed-tools frontmatter line not found"
  elif [[ "${CURRENT_ALLOWED_TOOLS_LINE}" != "${EXPECTED_ALLOWED_TOOLS_LINE}" ]]; then
    fail "babysit/SKILL.md: allowed-tools frontmatter must stay unchanged for this ticket — got [${CURRENT_ALLOWED_TOOLS_LINE}], expected [${EXPECTED_ALLOWED_TOOLS_LINE}]"
  fi

  WHERE_SECTION="$(extract_section "${CONTENT}" '## Where the supervisor runs')"
  if [[ -z "${WHERE_SECTION}" ]]; then
    fail "babysit/SKILL.md: ## Where the supervisor runs section not found"
  else
    WHERE_FLAT="$(normalize_ws "${WHERE_SECTION}")"
    assert_contains_any "${WHERE_FLAT}" \
      "babysit/SKILL.md (states the supervisor always runs on the host)" \
      "always runs on the host" "runs on the host" "supervisor always runs on the host"
    assert_contains "${WHERE_FLAT}" "--json" \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names the --json result)"
    assert_contains "${WHERE_FLAT}" '`outcome`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs classifies by outcome)"
    assert_contains "${WHERE_FLAT}" '`confirmed`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names confirmed)"
    assert_contains "${WHERE_FLAT}" '`duplicate`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names duplicate)"
    assert_contains "${WHERE_FLAT}" '`pending`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names pending)"
    assert_contains "${WHERE_FLAT}" '`unknown`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names unknown)"
    assert_contains "${WHERE_FLAT}" '`refused`' \
      "babysit/SKILL.md (P35: ## Where the supervisor runs names refused)"
    assert_contains "${WHERE_FLAT}" 'Only `confirmed` and `duplicate` mean the PR is watched' \
      "babysit/SKILL.md (P35: only confirmed and duplicate mean watched)"
    assert_contains "${WHERE_FLAT}" 'mean the PR is not being watched' \
      "babysit/SKILL.md (P35: pending, unknown and refused mean the PR is not being watched)"
    # `pending` is followed up with the status read: the follow-up must sit
    # within a sentence's reach of the `pending` mention, so the separate
    # "Verify with `status`" paragraph further down cannot satisfy it.
    PENDING_FOLLOWUP_RE='`pending`.{0,250}cenci babysit status <pr>'
    [[ "${WHERE_FLAT}" =~ ${PENDING_FOLLOWUP_RE} ]] \
      || fail "babysit/SKILL.md (P35: pending is followed up with cenci babysit status <pr>): no match for [${PENDING_FOLLOWUP_RE}]"
    assert_not_contains "${WHERE_FLAT}" "safely no-ops" \
      "babysit/SKILL.md (P35: no longer advises that a re-arm safely no-ops)"
  fi

  assert_contains_any "${CONTENT}" \
    "babysit/SKILL.md (host state-dir path)" \
    "\$XDG_STATE_HOME/cenci/babysit" "XDG_STATE_HOME/cenci/babysit"
  assert_contains "${CONTENT}" "~/.local/state/cenci/babysit" \
    "babysit/SKILL.md (host state-dir fallback path)"
  assert_contains "${CONTENT}" "pr>.json" \
    "babysit/SKILL.md (state-file verification pattern, .json)"
  assert_contains "${CONTENT}" "pr>.log" \
    "babysit/SKILL.md (state-file verification pattern, .log)"
fi

# =====================================================================
# 5. docs/autonomous-loop.md `## What still stops the machine` — names the
# forwarded/sandboxed arming path and the not-armed outcome. Scoped to this
# heading: the bare substring "forward" already appears elsewhere in this
# same section today (an unrelated "delegation's forwarded provenance"
# sentence), so the assertion below must not use a bare "forward" keyword.
# The CLI's human text is unchanged by #1787, so this doc is not edited.
# =====================================================================
FILE="${REPO_ROOT}/docs/autonomous-loop.md"
if require_file CONTENT "${FILE}"; then
  STOPS_SECTION="$(extract_section "${CONTENT}" '## What still stops the machine')"
  if [[ -z "${STOPS_SECTION}" ]]; then
    fail "docs/autonomous-loop.md: ## What still stops the machine section not found"
  else
    assert_contains_any "${STOPS_SECTION}" \
      "docs/autonomous-loop.md (## What still stops the machine names forwarded/sandboxed arming)" \
      "forwarded to the host daemon" "arming is forwarded" "forward the arm request" \
      "sandboxed arming is forwarded"
    assert_contains "${STOPS_SECTION}" "not armed" \
      "docs/autonomous-loop.md (## What still stops the machine names the not-armed outcome)"
  fi
fi

# =====================================================================
# 6. Anti-drift cross-check — the structured `outcome` literals the clients
# classify by must exist in the CLI's own source of truth, so the prose in
# section 1-4 and 7 cannot drift from the shipped contract (#1785/#1786). An
# unreadable source fails closed (require_file already does this).
# =====================================================================
FILE="${REPO_ROOT}/watch/internal/ipc/event.go"
if require_file EVENT_CONTENT "${FILE}"; then
  assert_line_matches "${EVENT_CONTENT}" '^[[:space:]]*ArmOutcomeConfirmed[[:space:]]*=[[:space:]]*"confirmed"' \
    "watch/internal/ipc/event.go (ArmOutcomeConfirmed is \"confirmed\")"
  assert_line_matches "${EVENT_CONTENT}" '^[[:space:]]*ArmOutcomeDuplicate[[:space:]]*=[[:space:]]*"duplicate"' \
    "watch/internal/ipc/event.go (ArmOutcomeDuplicate is \"duplicate\")"
  assert_line_matches "${EVENT_CONTENT}" '^[[:space:]]*ArmOutcomePending[[:space:]]*=[[:space:]]*"pending"' \
    "watch/internal/ipc/event.go (ArmOutcomePending is \"pending\")"
  assert_line_matches "${EVENT_CONTENT}" '^[[:space:]]*ArmOutcomeRefused[[:space:]]*=[[:space:]]*"refused"' \
    "watch/internal/ipc/event.go (ArmOutcomeRefused is \"refused\")"
fi

FILE="${REPO_ROOT}/watch/internal/babysit/babysit.go"
if require_file BABYSIT_GO_CONTENT "${FILE}"; then
  assert_contains "${BABYSIT_GO_CONTENT}" 'json:"outcome"' \
    "watch/internal/babysit/babysit.go (the arm result carries a json outcome key)"
  assert_line_matches "${BABYSIT_GO_CONTENT}" '^[[:space:]]*OutcomeUnknown[[:space:]]*=[[:space:]]*"unknown"' \
    "watch/internal/babysit/babysit.go (OutcomeUnknown is \"unknown\")"
fi

FILE="${REPO_ROOT}/watch/babysit_cmd.go"
if require_file BABYSIT_CMD_CONTENT "${FILE}"; then
  assert_contains "${BABYSIT_CMD_CONTENT}" "cenci babysit status <pr> [--state-dir <dir>] [--json]" \
    "watch/babysit_cmd.go (status usage line offers --json)"
fi

# `not armed` is still the human literal docs/autonomous-loop.md quotes (the
# CLI's human text is unchanged), so it must stay in arm.go.
FILE="${REPO_ROOT}/watch/internal/babysit/arm.go"
if require_file ARM_CONTENT "${FILE}"; then
  assert_contains "${ARM_CONTENT}" "not armed" \
    "watch/internal/babysit/arm.go (source of truth for the 'not armed' text docs/autonomous-loop.md quotes)"
fi

# =====================================================================
# 7. (P15) codex.md carries the same outcome-based classification and resume
# check as Phase 9, and neither file keeps the text-prefix classification or
# the "re-arm is safe" advice. codex.md is hard-wrapped, so every prose
# assertion runs on the whitespace-normalized text (the launch command alone
# is also pinned on one raw line, because the reap and launch tests find it
# with a first-line search).
# =====================================================================
FILE="${FLOW_DIR}/skills/implement/codex.md"
CODEX_RAW=""
if require_file CODEX_RAW "${FILE}"; then
  CODEX_FLAT="$(normalize_ws "${CODEX_RAW}")"
  CODEX_LAUNCH='cenci babysit <pr> --agent codex --interval <interval> --json'

  CODEX_LAUNCH_LINE="$(extract_line "${CODEX_RAW}" 'cenci babysit <pr> --agent codex')"
  if [[ -z "${CODEX_LAUNCH_LINE}" ]]; then
    fail "codex.md (P15: no raw line carries the codex launch command)"
  else
    assert_contains "${CODEX_LAUNCH_LINE}" "${CODEX_LAUNCH}" \
      "codex.md (P15: the codex launch stays on one line and carries --json after --interval)"
  fi

  # The hand-off paragraph: classification by outcome. Bound to the text from
  # the supervisor hand-off sentence on, so the many other `--json` and
  # `pending` mentions earlier in codex.md cannot satisfy it.
  CODEX_HANDOFF="$(text_after "${CODEX_FLAT}" "hand the open PR to the persistent supervisor")"
  if [[ -z "${CODEX_HANDOFF}" ]]; then
    fail "codex.md (P15: babysit hand-off sentence 'hand the open PR to the persistent supervisor' not found)"
  else
    assert_contains "${CODEX_HANDOFF}" "--json" \
      "codex.md (P15: hand-off launches with --json)"
    assert_contains "${CODEX_HANDOFF}" '`outcome`' \
      "codex.md (P15: hand-off classifies by the outcome key)"
    assert_contains "${CODEX_HANDOFF}" '`confirmed`' \
      "codex.md (P15: hand-off names confirmed)"
    assert_contains "${CODEX_HANDOFF}" '`duplicate`' \
      "codex.md (P15: hand-off names duplicate)"
    assert_contains "${CODEX_HANDOFF}" '`pending`' \
      "codex.md (P15: hand-off names pending)"
    assert_contains "${CODEX_HANDOFF}" '`unknown`' \
      "codex.md (P15: hand-off names unknown)"
    assert_contains "${CODEX_HANDOFF}" '`refused`' \
      "codex.md (P15: hand-off names refused)"
    assert_contains "${CODEX_HANDOFF}" "cenci babysit status <pr>" \
      "codex.md (P15: hand-off names the status follow-up check)"
    assert_contains "${CODEX_HANDOFF}" "not being watched" \
      "codex.md (P15: hand-off keeps the not-watched report)"
    assert_contains "${CODEX_HANDOFF}" 'report "PR open, not being watched," the `outcome`, the CLI'"'"'s `reason` verbatim' \
      "codex.md (P15: the not-watched report carries the outcome and the verbatim reason)"
    assert_contains "${CODEX_HANDOFF}" 'when `where` is `forwarded` it was forwarded from inside `cenci sandbox` and runs on the host, never inside the sandbox' \
      "codex.md (P15: a forwarded confirmed arm runs on the host, not inside the sandbox)"
    assert_contains "${CODEX_HANDOFF}" 'report which of the two happened' \
      "codex.md (P15: the hand-off reports whether the supervisor runs on the host or locally)"
    assert_contains "${CODEX_HANDOFF}" 'classify by its `outcome` key alone, never by the exit code or the human text' \
      "codex.md (hand-off classifies by outcome alone, never by the exit code or the human text)"
    assert_contains "${CODEX_HANDOFF}" 'Only `confirmed` and `duplicate` report the PR as being watched' \
      "codex.md (hand-off: only confirmed and duplicate report the PR as watched)"
    assert_contains "${CODEX_HANDOFF}" '`refused` (the arm was rejected, or the supervisor died before it confirmed) never fail the run' \
      "codex.md (hand-off: pending, unknown and refused never fail the run)"
    assert_contains "${CODEX_HANDOFF}" 'but never report the PR as being watched either' \
      "codex.md (hand-off: pending, unknown and refused never report the PR as watched)"
  fi

  # The resume check: from the "already exists" `gh pr view` recovery on, the
  # status read must come before the launch, with the live-confirmed skip and
  # the never-from-a-recorded-URL rule stated before the launch too.
  CODEX_RESUME_ANCHOR="If \`gh pr create\` fails because a pull request for the branch already exists"
  CODEX_FROM_RESUME="$(text_after "${CODEX_FLAT}" "${CODEX_RESUME_ANCHOR}")"
  if [[ -z "${CODEX_FROM_RESUME}" ]]; then
    fail "codex.md (P15: the 'already exists' gh pr view recovery sentence not found)"
  else
    CODEX_PRE_LAUNCH="$(text_before "${CODEX_FROM_RESUME}" "${CODEX_LAUNCH}")"
    assert_contains "${CODEX_FROM_RESUME}" "cenci babysit status <pr> --json" \
      "codex.md (P15: resume reads the supervision status as JSON)"
    assert_before "${CODEX_FROM_RESUME}" "cenci babysit status <pr> --json" "${CODEX_LAUNCH}" \
      "codex.md (P15: status is read before the launch)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'live `confirmed`' \
      "codex.md (P15: a live confirmed supervision skips arming)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'When it exits 0, its output decodes as one JSON object, `supervision.state` is `confirmed` and `supervisorLive` is `true`, a live `confirmed` supervision already watches the PR: skip the launch below' \
      "codex.md (Q&A 2: the skip needs exit 0, a decoded object, state confirmed and supervisorLive true)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'skip the launch below, and only the launch. The archive step and the accepted-size / pending-rows hold below still run on this path, and a hold that is not verified overrides the watched report' \
      "codex.md (the resume skip covers only the launch: the archive step and the accepted-size / pending-rows hold still run, and an unverified hold overrides the watched report)"
    assert_not_contains "${CODEX_PRE_LAUNCH}" 'skip the launch below and report the PR as watched' \
      "codex.md (the resume skip no longer reports the PR as watched ahead of the hold)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'Any other result goes on to the launch' \
      "codex.md (Q&A 2: any other status result goes on to the launch)"
    assert_contains_any "${CODEX_PRE_LAUNCH}" \
      "codex.md (P15: never arms from a recorded URL alone)" \
      "recorded URL" "recorded PR URL" "recorded artifact"

    # Resume scope (Q&A 1) and the unverified-PR path (Q&A 3), as codex.md
    # states them: the check is for a recovered PR only (one this entry did
    # not create), a fresh `gh pr create` is armed as its own, and a PR that
    # `gh pr view` could not verify stops the run and is never armed (codex.md
    # stops rather than printing a not-watched report, and it has no
    # "Created, continue" recovery).
    assert_contains "${CODEX_PRE_LAUNCH}" 'A recovered PR was not created by this entry' \
      "codex.md (Q&A 1: a recovered PR is one this entry did not create)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'arms only the PR this entry itself verified, with its own `gh pr create` or with this `gh pr view`' \
      "codex.md (Q&A 1: a fresh gh pr create is armed as this entry's own PR, a recovered one only after gh pr view)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'Before arming a recovered PR, read the supervision as its own call' \
      "codex.md (Q&A 1: the status read applies before arming a recovered PR only)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'treat it as a successful create only when it succeeds with a non-empty url and number and state `OPEN`; otherwise stop and report the original `gh pr create` error' \
      "codex.md (Q&A 3: an existing PR gh pr view cannot confirm stops the run)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'A PR that this `gh pr view` could not verify takes the stop above and is never armed' \
      "codex.md (Q&A 3: an unverified PR is never armed)"
    assert_contains "${CODEX_PRE_LAUNCH}" 'no second PR is created' \
      "codex.md (Q&A 1: the resume path creates no second PR)"
  fi

  # Q&A 4: output that does not decode, or carries no/unknown outcome, is
  # `unknown` and reported the not-watched way. Bound to the sentence group
  # that starts at "Output that does not decode", inside the hand-off region.
  CODEX_UNCLASSIFIED="$(text_after "${CODEX_HANDOFF}" 'Output that does not decode')"
  if [[ -z "${CODEX_UNCLASSIFIED}" ]]; then
    fail "codex.md (Q&A 4: hand-off has no 'Output that does not decode' unclassifiable-output rule)"
  else
    assert_contains "${CODEX_UNCLASSIFIED}" 'does not decode as one object with a known `outcome`' \
      "codex.md (Q&A 4: undecodable, outcome-less or unknown-outcome output is the unclassifiable case)"
    assert_contains "${CODEX_UNCLASSIFIED}" 'an older `cenci` that rejects `--json`' \
      "codex.md (Q&A 4: an older binary rejecting --json is the named example)"
    assert_contains "${CODEX_UNCLASSIFIED}" 'is classified `unknown`' \
      "codex.md (Q&A 4: unclassifiable output is classified unknown)"
    assert_contains "${CODEX_UNCLASSIFIED}" 'reported the same not-watched way, without failing the run' \
      "codex.md (Q&A 4: unclassifiable output uses the not-watched report and keeps the run green)"
    assert_contains "${CODEX_UNCLASSIFIED}" 'its reason is the exit code and first stderr line' \
      "codex.md (unclassifiable output's reason is the exit code and first stderr line)"
    assert_contains "${CODEX_UNCLASSIFIED}" 'The not-watched report is session output only: no PR or issue comment is posted for any outcome' \
      "codex.md (the not-watched report is session output only, never a PR or issue comment)"
  fi

  assert_not_contains "${CODEX_FLAT}" "arm status unknown: " \
    "codex.md (P15: no text-prefix classification by 'arm status unknown: ')"
  assert_not_contains "${CODEX_FLAT}" "not armed: " \
    "codex.md (P15: no text-prefix classification by 'not armed: ')"
  assert_not_contains "${CODEX_FLAT}" "supervisor already running for PR #" \
    "codex.md (P15: no text-based already-running success rule)"
  assert_not_contains "${CODEX_FLAT}" "safely no-ops" \
    "codex.md (P15: no 'safely no-ops' re-arm advice)"
  assert_not_contains "${CODEX_FLAT}" "re-arm it by hand" \
    "codex.md (P15: no 're-arm it by hand' advice)"
fi

if [[ -n "${P9_CONTENT}" ]]; then
  assert_not_contains "${P9_CONTENT}" "arm status unknown: " \
    "phase-9-pr.md (P15: no text-prefix classification by 'arm status unknown: ')"
  assert_not_contains "${P9_CONTENT}" "not armed: " \
    "phase-9-pr.md (P15: no text-prefix classification by 'not armed: ')"
  assert_not_contains "${P9_CONTENT}" "supervisor already running for PR #" \
    "phase-9-pr.md (P15: no text-based already-running success rule)"
  assert_not_contains "${P9_CONTENT}" "safely no-ops" \
    "phase-9-pr.md (P15: no 'safely no-ops' re-arm advice)"
  assert_not_contains "${P9_CONTENT}" "re-arm it by hand" \
    "phase-9-pr.md (P15: no 're-arm it by hand' advice)"
fi

# =====================================================================
# 8. (P39, P40, P46 of #1851) Daemon recovery replaces the manual re-arm,
# promising no more than the code keeps (it acts only on an eligible record;
# watch/internal/daemon/armspawn.go `armWaitReply`). Every assertion is bound
# to the bullet, sentence, row or paragraph carrying the instruction, so text
# elsewhere cannot satisfy it; an empty extraction fails the positive asserts.
# All restatement sites move together (flow/docs/skill-authoring.md, #979).
# (#2023) Each `pending`/`unknown` passage also carries the later host-check
# route to the `refused` instructions, with its precedence sentence.
# =====================================================================

# assert_no_promise <text> <label> — no unconditional "the daemon recovers
# it" and no "arm by hand now" claim for an outcome that guarantees neither.
assert_no_promise() {
  local text="$1" label="$2" phrase
  for phrase in "recovery scan restarts" "will recover" "will restart" "recovers it" \
    "is recovered" "restarts a lost supervisor" "restarts a recorded supervisor" \
    "arm by hand now" "always re-arm" "always arm"; do
    assert_not_contains "${text}" "${phrase}" "${label} (makes no unconditional recovery promise)"
  done
}

# assert_status_views <text> <label> — both status views are named.
assert_status_views() {
  local text="$1" label="$2"
  assert_contains "${text}" "cenci babysit status <pr" "${label} (names cenci babysit status)"
  assert_contains "${text}" '`babysit recovery:` line of `cenci status`' "${label} (names the recovery line of cenci status)"
}

# assert_recovery_pointer <sentence> <label> — the sentence points to daemon
# recovery with no manual arm or arm command, states that recovery needs an
# eligible supervision record and makes no recovery promise.
assert_recovery_pointer() {
  local text="$1" label="$2"
  assert_contains "${text}" "daemon recovery" "${label} (points to daemon recovery)"
  # "with no manual arm", not the bare phrase: the later host-check route
  # (assert_host_check_route) quotes "no manual arm" and must not satisfy this.
  assert_contains "${text}" "with no manual arm" "${label} (gives no manual arm)"
  assert_contains "${text}" "eligible supervision record" "${label} (recovery needs an eligible supervision record)"
  assert_not_contains "${text}" "host tmux pane" "${label} (carries no host tmux pane arm)"
  assert_not_contains "${text}" "--agent" "${label} (carries no arm command)"
  assert_no_promise "${text}" "${label}"
}

# assert_host_check_route <passage> <label> — (#2023) a `pending` or `unknown`
# arm has a stated next step: a later host check can settle it as `refused`.
# The passage is whitespace-normalized here, so hard-wrapped sites match, and
# an empty extraction fails closed.
assert_host_check_route() {
  local label="$2" text
  text="$(normalize_ws "$1")"
  if [[ -z "${text// /}" ]]; then
    fail "${label}: empty pending/unknown passage (extraction failed)"
    return
  fi
  assert_contains "${text}" 'when a later `cenci babysit status` on the host reports `no supervisor found` or a `supervision.state` of `refused` and the PR is still open, the `refused` instructions apply' \
    "${label} (a later host check settles the arm as refused)"
  assert_contains "${text}" 'The run that armed the PR never applies this route itself' \
    "${label} (the arming run never applies the route)"
  assert_contains "${text}" '`status unavailable` never triggers it' \
    "${label} (status unavailable never triggers the route)"
  assert_contains "${text}" 'A supervisor stopped on purpose is never re-armed. Otherwise, when a later' \
    "${label} (precedence: a supervisor stopped on purpose comes first)"
  assert_contains "${text}" 'the `refused` instructions apply and replace "no manual arm". In every other state "no manual arm" stands.' \
    "${label} (precedence: a settling host check replaces no manual arm, which otherwise stands)"
  assert_contains "${text}" 'The only other exception: when `cenci status` on the host lists the PR as blocked under `babysit recovery:`, follow the printed `next:` action.' \
    "${label} (a blocked recovery follows the printed next: action)"
  assert_not_contains "${text}" "host tmux pane" "${label} (carries no host tmux pane arm)"
  assert_not_contains "${text}" "--agent" "${label} (carries no arm command)"
}

# assert_host_arm <text> <arm-command> <label> — `refused`, unclassifiable
# output and an unverified PR all keep the host tmux pane arm, after both
# status views and never for a supervisor stopped on purpose.
assert_host_arm() {
  local text="$1" command="$2" label="$3" phrase
  for phrase in '`refused`' "could not be classified" "unverified PR" "host tmux pane" \
    "${command}" "no live or recovering supervision" "stopped on purpose"; do
    assert_contains "${text}" "${phrase}" "${label} (keeps the host arm: ${phrase})"
  done
  assert_not_contains "${text}" "verified launch failure" "${label} (the arm is not narrowed to a verified launch failure)"
}

# 8a. phase-9-pr.md `## Babysit`: the three outcome bullets, the
# unclassifiable-output paragraph and the not-watched report's last lines.
FILE="${FLOW_DIR}/skills/implement/phases/phase-9-pr.md"
if require_file P9_RECOVERY_CONTENT "${FILE}"; then
  P9R_SECTION="$(extract_section "${P9_RECOVERY_CONTENT}" '## Babysit')"
  P9R_STEP3="$(text_before "$(text_after "${P9R_SECTION}" '3. **Classify by the `outcome` key')" 'Then, report the terminal state')"
  if [[ -z "${P9R_STEP3}" ]]; then
    fail "phase-9-pr.md (#1851: ## Babysit has no step 3 classification text)"
  else
    P9R_PENDING="$(extract_line "${P9R_STEP3}" '- **`pending`**')"
    assert_recovery_pointer "${P9R_PENDING}" "phase-9-pr.md (#1851 P40: the pending bullet)"
    assert_status_views "${P9R_PENDING}" "phase-9-pr.md (#1851 P40: the pending bullet)"
    assert_host_check_route "${P9R_PENDING}" "phase-9-pr.md (#2023: the pending bullet)"
    P9R_UNKNOWN="$(extract_line "${P9R_STEP3}" '- **`unknown`**')"
    assert_recovery_pointer "${P9R_UNKNOWN}" "phase-9-pr.md (#1851 P40: the unknown bullet)"
    assert_status_views "${P9R_UNKNOWN}" "phase-9-pr.md (#1851 P40: the unknown bullet)"
    assert_host_check_route "${P9R_UNKNOWN}" "phase-9-pr.md (#2023: the unknown bullet)"
    P9R_REFUSED="$(extract_line "${P9R_STEP3}" '- **`refused`**')"
    for phrase in "keeps the host arm" "no live or recovering supervision" "stopped on purpose"; do
      assert_contains "${P9R_REFUSED}" "${phrase}" "phase-9-pr.md (#1851 P40: the refused bullet: ${phrase})"
    done
    assert_contains "$(extract_line "${P9R_STEP3}" 'Output that cannot be classified')" \
      'on the Outcome line but keeps the host arm, as does an unverified PR' \
      "phase-9-pr.md (#1851 P40: unclassifiable output and an unverified PR keep the host arm)"
  fi
  P9R_TAIL="$(extract_from "${P9R_SECTION}" '**Not-watched form**')"
  P9R_CHECK="$(extract_line "${P9R_TAIL}" '> Check with')"
  assert_status_views "${P9R_CHECK}" "phase-9-pr.md (#1851 P40: the not-watched report's check line)"
  assert_contains "${P9R_CHECK}" 'on the host' "phase-9-pr.md (#1851: the recovery line is read on the host, a sandbox never prints it)"
  P9R_REPORT="$(extract_line "${P9R_TAIL}" '> For a JSON `outcome` of `pending` or `unknown`')"
  assert_recovery_pointer "${P9R_REPORT}" \
    "phase-9-pr.md (#1851 P40: the not-watched report's pending/unknown line)"
  assert_host_check_route "${P9R_REPORT}" \
    "phase-9-pr.md (#2023: the not-watched report's pending/unknown line)"
  assert_host_arm "$(extract_line "${P9R_TAIL}" '> For `refused`')" 'cenci babysit <pr-number> --agent claude' \
    "phase-9-pr.md (#1851 P40: the not-watched report's arm line)"
fi

# 8b. codex.md hand-off (hard-wrapped, so whitespace-normalized): the same
# split, with the draft-handoff text untouched.
FILE="${FLOW_DIR}/skills/implement/codex.md"
if require_file CODEX_RECOVERY_RAW "${FILE}"; then
  CODEX_RECOVERY_HANDOFF="$(text_after "$(normalize_ws "${CODEX_RECOVERY_RAW}")" "hand the open PR to the persistent supervisor")"
  CODEX_RECOVERY_CHECK="$(text_before "$(text_after "${CODEX_RECOVERY_HANDOFF}" 'report "PR open, not being watched,"')" 'For a JSON `outcome`')"
  assert_status_views "${CODEX_RECOVERY_CHECK}" "codex.md (#1851 P40: the follow-up checks)"
  CODEX_RECOVERY_POINTER="$(text_before "$(text_after "${CODEX_RECOVERY_HANDOFF}" 'For a JSON `outcome` of `pending` or `unknown`')" 'For `refused`')"
  assert_recovery_pointer "${CODEX_RECOVERY_POINTER}" \
    "codex.md (#1851 P40: the pending/unknown hand-off sentence)"
  assert_host_check_route "${CODEX_RECOVERY_POINTER}" \
    "codex.md (#2023: the pending/unknown hand-off sentence)"
  CODEX_RECOVERY_ARM="$(text_before "$(text_after "${CODEX_RECOVERY_HANDOFF}" 'For `refused`')" 'Output that does not decode')"
  assert_host_arm "\`refused\`${CODEX_RECOVERY_ARM}" 'cenci babysit <pr> --agent codex' \
    "codex.md (#1851 P40: the refused hand-off sentence)"
  assert_contains "$(text_after "${CODEX_RECOVERY_HANDOFF}" 'Output that does not decode')" 'is classified `unknown`' \
    "codex.md (#1851 P40: unclassifiable output still reads unknown)"
fi

# 8c. babysit/SKILL.md `## Where the supervisor runs`: the same split, the
# lost-supervisor sentence and the custom --state-dir hand re-arm (P46).
FILE="${FLOW_DIR}/skills/babysit/SKILL.md"
if require_file BABYSIT_RECOVERY_CONTENT "${FILE}"; then
  BR_FLAT="$(normalize_ws "$(extract_section "${BABYSIT_RECOVERY_CONTENT}" '## Where the supervisor runs')")"
  BR_POINTER="$(text_before "$(text_after "${BR_FLAT}" 'After `pending` or `unknown`')" 'After `refused`')"
  assert_recovery_pointer "${BR_POINTER}" "babysit/SKILL.md (#1851 P40: the pending/unknown sentence)"
  assert_status_views "${BR_POINTER}" "babysit/SKILL.md (#1851 P40: the pending/unknown sentence)"
  assert_host_check_route "${BR_POINTER}" "babysit/SKILL.md (#2023: the pending/unknown sentence)"
  BR_ARM="$(text_before "$(text_after "${BR_FLAT}" 'After `refused`')" 'A supervisor lost to a crash')"
  assert_host_arm "\`refused\`${BR_ARM}" 'cenci babysit <pr> --agent <agent>' \
    "babysit/SKILL.md (#1851 P40: the refused sentence)"
  BR_LOST="$(text_before "$(text_after "${BR_FLAT}" 'A supervisor lost to a crash, restart or reboot')" '`cenci babysit stop <pr>` is forwarded')"
  if [[ -z "${BR_LOST}" ]]; then
    fail "babysit/SKILL.md (#1851 P40: the lost-supervisor sentence not found)"
  else
    assert_contains "${BR_LOST}" 'is restarted by the host daemon' \
      "babysit/SKILL.md (#1851 P40: a lost supervisor is restarted by the host daemon)"
    assert_contains "${BR_LOST}" 'when an eligible supervision record exists' \
      "babysit/SKILL.md (#1851 P40: the restart needs an eligible supervision record)"
    assert_contains "${BR_LOST}" 'custom `--state-dir` supervisor is re-armed by hand' \
      "babysit/SKILL.md (#1851 P46: a custom --state-dir supervisor is still re-armed by hand)"
  fi
fi

# 8d. implement/SKILL.md's hand-off sentence (a restatement site, #979).
FILE="${FLOW_DIR}/skills/implement/SKILL.md"
if require_file IMPLEMENT_RECOVERY_CONTENT "${FILE}"; then
  IR_LINE="$(extract_line "${IMPLEMENT_RECOVERY_CONTENT}" '**Single-deliverable invariant**')"
  assert_status_views "${IR_LINE}" "implement/SKILL.md (#1851 P40: the hand-off sentence)"
  assert_contains "${IR_LINE}" 'A JSON `pending` or `unknown` goes to daemon recovery with no manual arm, which applies only when an eligible supervision record exists' \
    "implement/SKILL.md (#1851 P40: pending and unknown take no manual arm and promise no recovery)"
  assert_host_check_route "$(text_before "$(text_after "${IR_LINE}" 'A JSON `pending` or `unknown`')" '`refused`, output that could not be classified')" \
    "implement/SKILL.md (#2023: the pending/unknown sentences)"
  # Starts at the `refused` sentence, so the route's "stopped on purpose"
  # sentence before it cannot satisfy the host-arm assertions.
  assert_host_arm "$(text_after "${IR_LINE}" '`refused`, output that could not be classified')" 'the host arm command' \
    "implement/SKILL.md (#1851 P40: the hand-off sentence)"
  assert_not_contains "${IR_LINE}" 'as the check and the host arm command' \
    "implement/SKILL.md (#1851 P40: the unconditional host arm command is gone)"
  assert_no_promise "${IR_LINE}" "implement/SKILL.md (#1851 P40: the hand-off sentence)"
fi

# 8e. docs/autonomous-loop.md: the `not running` row (P39), the upgrade
# paragraph (P39, P46) and the forwarded-arm paragraph.
FILE="${REPO_ROOT}/docs/autonomous-loop.md"
if require_file LOOP_RECOVERY_CONTENT "${FILE}"; then
  LOOP_ROW="$(extract_line "${LOOP_RECOVERY_CONTENT}" '| `not running` |')"
  if [[ -z "${LOOP_ROW}" ]]; then
    fail "docs/autonomous-loop.md (#1851 P39: the \`not running\` status row not found)"
  else
    assert_contains "${LOOP_ROW}" "recovery scan restarts a lost supervisor only when an eligible supervision record exists" \
      "docs/autonomous-loop.md (#1851 P39: the not running row names daemon recovery, conditional on an eligible record)"
    assert_contains "${LOOP_ROW}" 'a stopped PR stays stopped' \
      "docs/autonomous-loop.md (#1851 P39: the not running row never re-arms an explicit stop)"
    assert_contains "${LOOP_ROW}" '`babysit recovery:` line of `cenci status`' \
      "docs/autonomous-loop.md (#1851 P39: the not running row names the recovery line of cenci status)"
    assert_not_contains "${LOOP_ROW}" 'cenci babysit <pr> --agent' \
      "docs/autonomous-loop.md (#1851 P39: the not running row no longer re-arms by hand)"
    assert_contains "${LOOP_ROW}" 'custom `--state-dir` supervisor is re-armed by hand' \
      "docs/autonomous-loop.md (#1851 P46: the not running row keeps the custom --state-dir hand re-arm)"
  fi
  LOOP_UPGRADE="$(extract_line "${LOOP_RECOVERY_CONTENT}" 'After upgrading an existing runner')"
  if [[ -z "${LOOP_UPGRADE}" ]]; then
    fail "docs/autonomous-loop.md (#1851 P39: the upgrade paragraph not found)"
  else
    assert_contains "${LOOP_UPGRADE}" 'Stop and re-arm any named older PR supervisor with the updated binary' \
      "docs/autonomous-loop.md (#1851 P46: the upgrade re-arm of an older-binary supervisor stays)"
    assert_contains "${LOOP_UPGRADE}" 'left behind by a reboot in that standard state directory is restarted by the host daemon'"'"'s recovery scan when an eligible supervision record exists' \
      "docs/autonomous-loop.md (#1851 P39: a reboot-orphaned supervisor in the standard directory is recovered by the daemon, given an eligible record)"
    assert_contains "${LOOP_UPGRADE}" 'custom `--state-dir`' \
      "docs/autonomous-loop.md (#1851 P46: the custom --state-dir guidance stays)"
    assert_contains "${LOOP_UPGRADE}" 're-arm that supervisor by hand' \
      "docs/autonomous-loop.md (#1851 P46: a custom --state-dir supervisor is still re-armed by hand)"
  fi
  LOOP_FORWARDED="$(extract_paragraph "${LOOP_RECOVERY_CONTENT}" '**Arming from a sandbox is forwarded, not local.**')"
  if [[ -z "${LOOP_FORWARDED}" ]]; then
    fail "docs/autonomous-loop.md (#1851 P40: the forwarded-arm paragraph not found)"
  else
    LOOP_FORWARDED_FLAT="$(normalize_ws "${LOOP_FORWARDED}")"
    LOOP_POINTER="$(text_before "$(text_after "${LOOP_FORWARDED_FLAT}" 'For `pending` or `unknown`')" 'A `refused` arm')"
    assert_recovery_pointer "${LOOP_POINTER}" "docs/autonomous-loop.md (#1851 P40: the pending/unknown sentence)"
    assert_status_views "${LOOP_POINTER}" "docs/autonomous-loop.md (#1851 P40: the pending/unknown sentence)"
    assert_host_check_route "${LOOP_POINTER}" "docs/autonomous-loop.md (#2023: the pending/unknown sentence)"
    assert_host_arm "$(text_after "${LOOP_FORWARDED_FLAT}" 'A `refused` arm')"$' `refused`' 'the host arm command' \
      "docs/autonomous-loop.md (#1851 P40: the forwarded-arm paragraph)"
  fi
fi

echo "babysit-host-supervisor-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
