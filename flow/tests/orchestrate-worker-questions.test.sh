#!/usr/bin/env bash
# Tests documentation-contract coverage for #2031: a Claude worker with a
# verified coordinator binding writes its questions as plain text under
# `## Ask the coordinator` so the coordinator can reply with `route.mjs answer`,
# human-only choices stay menus in the worker's tab, and every Interaction rule
# that requires `AskUserQuestion` records that one exception.
#
# Fixture-free, grep-based idiom of
# flow/tests/implement-gate-unattended-stop.test.sh: every asserted marker sits
# on ONE source line (docs/shell-scripting-gotchas.md rule 10), section
# extraction scopes the assertions, and the section extractor, the Interaction
# rule check, the ordering check and the bullet-size check each carry a
# fault-injection self-test (rule 26). A missing section yields failing
# assertions, never a script abort. Auto-discovered by scripts/run-checks.sh.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "orchestrate-worker-questions.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "orchestrate-worker-questions.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "orchestrate-worker-questions.test.sh: failed to resolve repository directory." >&2; exit 2; }

SKILLS_DIR="${FLOW_DIR}/skills"
GUIDE="${SKILLS_DIR}/orchestrate/references/coordinate.md"
ORCHESTRATE_MD="${SKILLS_DIR}/orchestrate/SKILL.md"
IMPLEMENT_MD="${SKILLS_DIR}/implement/SKILL.md"
REFINE_MD="${SKILLS_DIR}/refine/SKILL.md"
ADDRESS_MD="${SKILLS_DIR}/address-review/SKILL.md"
REVIEW_MD="${SKILLS_DIR}/review/SKILL.md"
AGENTS_DOC="${FLOW_DIR}/AGENTS.md"
SIZING_DOC="${FLOW_DIR}/docs/ticket-sizing.md"
README_DOC="${FLOW_DIR}/README.md"
LOOP_DOC="${REPO_DIR}/docs/autonomous-loop.md"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/cenci-worker-questions-test.XXXXXX")" || { echo "orchestrate-worker-questions.test.sh: failed to create a temp directory." >&2; exit 2; }
trap 'rm -rf "${TMP_DIR}"' EXIT

ASK_HEADING='## Ask the coordinator'
EXCEPTION_TARGET='`## Ask the coordinator` in `orchestrate/references/coordinate.md`'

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

flatten() {
  # $1=text -- joins wrapped prose so a phrase can span source lines.
  tr '\n' ' ' <<<"$1" | tr -s ' '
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

rule_excepted() {
  # $1=file -- succeeds when its Interaction rule line keeps the AskUserQuestion
  # requirement and names the coordinator exception. Pure: no fail().
  local line
  [[ -f "$1" ]] || return 1
  line="$(grep -m1 -F -- '> **Interaction rule**:' "$1" || true)"
  [[ -n "${line}" ]] || return 1
  grep -qF -- 'MUST be asked with the `AskUserQuestion` tool. Never ask in plain text.' <<<"${line}" || return 1
  grep -qF -- 'verified coordinator binding' <<<"${line}" || return 1
  grep -qF -- "${EXCEPTION_TARGET}" <<<"${line}" || return 1
  grep -qF -- 'takes precedence over "Never ask in plain text"' <<<"${line}"
}

oversized_bullets() {
  # $1=file -- prints each `## Critical Rules` bullet longer than 300 bytes.
  extract_section "$1" '## Critical Rules' | LC_ALL=C awk '/^- / && length($0) > 300'
}

# =====================================================================
# Self-tests
# =====================================================================

printf '%s\n' '## A' 'before' "${ASK_HEADING}" 'inside' '```text' '## fenced' '```' 'after fence' '## Next' 'outside' > "${TMP_DIR}/section.md"
synth="$(extract_section "${TMP_DIR}/section.md" "${ASK_HEADING}")"
assert_contains "${synth}" 'after fence' "extractor self-test: a fenced heading must not end the section"
assert_lacks "${synth}" 'outside' "extractor self-test: the section must stop at the next heading"
[[ -z "$(extract_section "${TMP_DIR}/section.md" '## Missing')" ]] || fail "extractor self-test: a missing section must be empty"

good_rule="> **Interaction rule**: MUST be asked with the \`AskUserQuestion\` tool. Never ask in plain text. A verified coordinator binding uses ${EXCEPTION_TARGET}; that takes precedence over \"Never ask in plain text\"."
printf '%s\n' "${good_rule}" > "${TMP_DIR}/rule.md"
rule_excepted "${TMP_DIR}/rule.md" || fail "rule self-test: a complete rule must pass"
printf '%s\n' "${good_rule/"${EXCEPTION_TARGET}"/nothing}" > "${TMP_DIR}/rule.md"
rule_excepted "${TMP_DIR}/rule.md" && fail "rule self-test: a removed pointer must fail"

order_ok 'one two' 'one' 'two' || fail "order self-test: the right order must pass"
order_ok 'two one' 'one' 'two' && fail "order self-test: a reversed order must fail"
order_ok 'one' 'one' 'two' && fail "order self-test: a missing needle must fail"

long_bullet="- $(printf 'x%.0s' {1..299})"
printf '%s\n' '## Critical Rules' "${long_bullet}" > "${TMP_DIR}/rules.md"
[[ -n "$(oversized_bullets "${TMP_DIR}/rules.md")" ]] || fail "bullet self-test: a 301-byte bullet must be reported"
printf '%s\n' '## Critical Rules' "${long_bullet%x}" > "${TMP_DIR}/rules.md"
[[ -z "$(oversized_bullets "${TMP_DIR}/rules.md")" ]] || fail "bullet self-test: a 300-byte bullet must pass"

# =====================================================================
# coordinate.md: `## Ask the coordinator`
# =====================================================================

guide_count="$(grep -cxF -- "${ASK_HEADING}" "${GUIDE}" 2>/dev/null || true)"
[[ "${guide_count}" == "1" ]] || fail "coordinate.md: expected exactly one '${ASK_HEADING}' heading, found ${guide_count:-0}"
assert_order "coordinate.md: the section must follow Answer the live question" "$(grep -E '^## ' "${GUIDE}" 2>/dev/null)" \
  '## Answer the live question' "${ASK_HEADING}" '## Context budgets'

ask="$(extract_section "${GUIDE}" "${ASK_HEADING}")"
ask_flat="$(flatten "${ask}")"

assert_contains "${ask_flat}" 'covers only a Claude worker with a verified coordinator binding' "guide: scope is a bound Claude worker"
assert_contains "${ask_flat}" 'numbered plain text' "guide: questions are numbered plain text"
assert_contains "${ask_flat}" 'with its options and the recommended option first' "guide: options, recommended first"
assert_contains "${ask_flat}" 'End the turn without calling `AskUserQuestion`' "guide: the worker ends its turn without a menu"
assert_contains "${ask_flat}" 'Continue from the same gate after the reply' "guide: the worker resumes at the same gate"
assert_order "guide: the worker steps run in order" "${ask_flat}" 'numbered plain text' 'End the turn without calling' 'Continue from the same gate'

assert_contains "${ask_flat}" 'also pinned unattended takes the ticket path' "guide: a pinned unattended worker takes the ticket path"
assert_contains "${ask_flat}" 'does not clearly match an offered option, or that skips one of several numbered questions' "guide: unclear or partial replies are recognised"
assert_contains "${ask_flat}" 'ask again for only the unclear or skipped items' "guide: only the unclear items are asked again"
assert_contains "${ask_flat}" 'Never guess' "guide: never guess"

for choice in 'accepting a corrected L' '`Split this child anyway`' 'the configured refinement confirmation' '`Push anyway`' \
  'closed, `In Review` and `Implemented` confirmations on a sizing recovery' \
  'any sizing or split choice when the launch did not delegate sizing (**Delegated sizing choices**, check 1)' \
  "address-review's **User Approval** step" \
  'the documentation stop where a security or workflow policy would be weakened' \
  "the review stop for a code-review human decision"; do
  assert_contains "${ask_flat}" "${choice}" "guide: human-only choice is listed"
done
assert_contains "${ask_flat}" 'Put this block last in the turn and keep it within about 12 lines, one line per question with its options inline' \
  "guide: the question block stays readable in the terminal"
assert_contains "${ask_flat}" 'ask any remaining questions after the reply' "guide: overflow questions follow the reply"
assert_contains "${ask_flat}" 'Never answer a partial or conflicting question' \
  "guide: a truncated question block is never answered"
assert_contains "${ask_flat}" '`refine`, `address-review` and `review` have no ticket path, so a pinned worker there keeps its menus' \
  "guide: workflows without a ticket path keep their menus"
assert_contains "${ask_flat}" 'A text reply never selects one of them' "guide: a text reply never selects a human-only choice"
assert_contains "${ask_flat}" 'confirms it with an `AskUserQuestion` menu in its own tab' "guide: human-only choices stay a menu in the worker tab"

assert_contains "${ask_flat}" 'Replies must not start with `/`, `!` or `$`, or contain `cenci:`' "guide: forbidden reply prefixes"
assert_contains "${ask_flat}" '`route.mjs send` treats such text as a workflow command' "guide: why those replies are forbidden"
assert_contains "${ask_flat}" 'If the coordinator session ends, the question stays in the worker'"'"'s tab and nothing is posted on the ticket' \
  "guide: a lost coordinator leaves the question in the tab"

# =====================================================================
# coordinate.md: **Answer the live question**
# =====================================================================

answer_flat="$(flatten "$(extract_section "${GUIDE}" '## Answer the live question')")"
assert_contains "${answer_flat}" 'answer its numbered text questions with `route.mjs answer <id> <handle> <token>`' "answer: use the turn-bound reply"
assert_contains "${ask_flat}" 'literal line `CENCI-QUESTION`' "worker: opt into the Stop hook"
assert_contains "${answer_flat}" 'Never select a menu option yourself' "answer: the coordinator selects no menu option"
assert_contains "${answer_flat}" 'When a worker shows a human-only menu, alert the user with the worker tab and the exact choice' \
  "answer: a human-only menu alerts the user"
assert_contains "${answer_flat}" 'The stop rule in the next bullet takes precedence: when a text question falls under it, give the user the worker tab and let them answer there' \
  "answer: the stop rule overrides answering a text question (#979)"
assert_order "answer: the precedence sits before the stop rule it names" "${answer_flat}" \
  'answer its numbered text questions' 'The stop rule in the next bullet takes precedence' 'Stop the affected step'
assert_lacks "${answer_flat}" 'supported interactive menu' "answer: the menu-selection instruction is gone"
assert_lacks "${answer_flat}" 'before selection' "answer: the menu-selection instruction is gone"

# =====================================================================
# Interaction rules, one assertion per skill
# =====================================================================

rule_excepted "${IMPLEMENT_MD}" || fail "implement/SKILL.md: the Interaction rule must name ${ASK_HEADING} as the bound-worker exception"
rule_excepted "${REFINE_MD}" || fail "refine/SKILL.md: the Interaction rule must name ${ASK_HEADING} as the bound-worker exception"
rule_excepted "${ADDRESS_MD}" || fail "address-review/SKILL.md: the Interaction rule must name ${ASK_HEADING} as the bound-worker exception"
rule_excepted "${REVIEW_MD}" || fail "review/SKILL.md: the Interaction rule must name ${ASK_HEADING} as the bound-worker exception"

# refine restates the menu requirement at its two question sites.
refine_flat="$(flatten "$(cat "${REFINE_MD}" 2>/dev/null)")"
refine_qa="$(grep -m1 -F -- 'Present the round'"'"'s questions in a single `AskUserQuestion` call' "${REFINE_MD}" || true)"
assert_contains "${refine_flat}" 'for the verified repository, source child and parent (a bound Claude worker asks this under `## Ask the coordinator`' \
  "refine/SKILL.md: the Refine parent now offer names the bound-worker route"
assert_contains "${refine_qa}" 'a bound Claude worker asks them under `## Ask the coordinator`' "refine/SKILL.md: the Q&A step names the bound-worker route"

# =====================================================================
# flow/AGENTS.md Critical Rules
# =====================================================================

rules="$(extract_section "${AGENTS_DOC}" '## Critical Rules')"
ask_rule="$(grep -m1 -F -- 'must route every user question/confirmation through `AskUserQuestion`' <<<"${rules}" || true)"
assert_contains "${ask_rule}" 'Interactive (Claude-only) skills' "AGENTS.md: interactive Claude-only skills still require AskUserQuestion"
exception="$(grep -m1 -F -- 'One exception to the `AskUserQuestion` rule above' <<<"${rules}" || true)"
assert_contains "${exception}" 'a Claude worker with a verified coordinator binding asks in plain text' "AGENTS.md: the exception names the bound Claude worker"
assert_contains "${exception}" '`## Ask the coordinator` in `flow/skills/orchestrate/references/coordinate.md`' "AGENTS.md: the exception points at the guide section"
assert_contains "${exception}" 'takes precedence' "AGENTS.md: the exception states precedence"
next_after_rule="$(awk 'found { print; exit } /must route every user question\/confirmation through/ { found = 1 }' <<<"${rules}")"
[[ -n "${exception}" && "${next_after_rule}" == "${exception}" ]] || fail "AGENTS.md: the exception must follow the AskUserQuestion bullet it narrows"
[[ -n "${rules}" ]] || fail "AGENTS.md: the Critical Rules section is missing"
oversized="$(oversized_bullets "${AGENTS_DOC}")"
[[ -z "${oversized}" ]] || fail "AGENTS.md: Critical Rules bullet(s) over 300 bytes: ${oversized}"

# =====================================================================
# The human-only gates restate the menu rule where the worker reads them
# =====================================================================

assert_contains "$(flatten "$(extract_section "${ADDRESS_MD}" '## Step 3F: User Approval')")" \
  'This approval is human-only: a bound Claude worker asks it with an `AskUserQuestion` menu in its own tab, never as text under `## Ask the coordinator`' \
  "address-review/SKILL.md: User Approval stays a menu for a bound worker"
assert_contains "$(grep -m1 -F -- '**Must stop and ask (do not auto-repair)**' "${SKILLS_DIR}/implement/phases/phase-8-docs.md" || true)" \
  'The weakened security/workflow policy question is human-only: a bound Claude worker asks it with an `AskUserQuestion` menu in its own tab, never as text under `## Ask the coordinator`' \
  "phase-8-docs.md: the weakened-policy stop stays a menu for a bound worker"
assert_contains "$(grep -m1 -F -- '- Human decision: stop and ask the user' "${SKILLS_DIR}/implement/phases/phase-6-7-review.md" || true)" \
  'This choice is human-only: a bound Claude worker asks it with an `AskUserQuestion` menu in its own tab, never as text under `## Ask the coordinator`' \
  "phase-6-7-review.md: the human-decision stop stays a menu for a bound worker"

# =====================================================================
# PR skills: the binding check
# =====================================================================

check_pr_binding() {
  # $1=label $2=file $3=stage $4=skip sentence
  local label="$1" file="$2" stage="$3" skip="$4" content flat grants call
  content="$(cat "${file}" 2>/dev/null)"
  flat="$(flatten "${content}")"
  call="node \"\${CLAUDE_PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs\" worker <number> ${stage} claude"

  assert_contains "${content}" "${call}" "${label}: read-only worker check"
  assert_contains "${flat}" 'first `worktree <path>` entry' "${label}: the main checkout comes from the first worktree entry"
  assert_contains "${content}" '.plans/.orchestrate-pr-<n>.json' "${label}: the PR binding record"
  assert_contains "${flat}" 'Only when that record exists, run the read-only worker check' "${label}: the check runs only with a record"
  assert_order "${label}: listing, then record, then worker check" "${content}" \
    'git worktree list --porcelain' '.plans/.orchestrate-pr-<n>.json' "${call}"
  assert_contains "${flat}" 'matches `^[0-9]+$`' "${label}: the PR number is validated before use"
  assert_contains "${flat}" 'A missing record, `standalone`, a non-zero exit or a mismatch keeps the `AskUserQuestion` menus' \
    "${label}: an unverified binding keeps the menus"
  assert_contains "${flat}" 'When a record exists and the check fails (a non-zero exit or a mismatch), print one line with the exit status before keeping the menus' \
    "${label}: a failed check is visible"
  assert_contains "${flat}" "${skip}" "${label}: the modes that skip the check"

  grants="$(grep -m1 '^allowed-tools:' "${file}" 2>/dev/null)"
  assert_contains "${grants}" 'Bash(node "${CLAUDE_PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" worker:*)' "${label}: grant scoped to the worker verb"
  assert_contains "${grants}" 'Bash(git worktree list:*)' "${label}: worktree listing grant"
}

check_pr_binding "address-review/SKILL.md" "${ADDRESS_MD}" address-review \
  'Skip it in local notes mode and in the finite receipt branch'
check_pr_binding "review/SKILL.md" "${REVIEW_MD}" review \
  'Skip it in diff mode and file mode'
assert_lacks "$(extract_section "${ADDRESS_MD}" '## Local Notes Mode')" 'route.mjs' "address-review/SKILL.md: local notes mode runs no binding check"

# =====================================================================
# Restatement sites
# =====================================================================

assert_contains "$(flatten "$(cat "${ORCHESTRATE_MD}" 2>/dev/null)")" \
  'A bound Claude worker asks in text under **Ask the coordinator**' "orchestrate/SKILL.md: pointer beside the Claude worker instructions"

sizing_flat="$(flatten "$(extract_section "${SIZING_DOC}" '### Delegated sizing choices')")"
assert_contains "${sizing_flat}" 'answer arrives as a text reply' "ticket-sizing.md: a delegated answer arrives as text"
assert_contains "${sizing_flat}" 'coordinate.md#ask-the-coordinator' "ticket-sizing.md: links the guide section"
assert_contains "${sizing_flat}" 'A text reply never selects a human-only option; that needs the `AskUserQuestion` menu in the worker'"'"'s tab' \
  "ticket-sizing.md: human-only options need the menu"
assert_contains "${sizing_flat}" 'Any sizing or split choice is human-only when the launch did not delegate sizing (check 1)' \
  "ticket-sizing.md: undelegated sizing choices are human-only"
assert_contains "$(grep -m1 -F -- 'A bound coordinator'"'"'s selection instead arrives as a text reply' "${SKILLS_DIR}/implement/phases/phase-1-plan.md" || true)" \
  'Any sizing or split choice is human-only when the launch did not delegate sizing' \
  "phase-1-plan.md: same-session sizing recovery restates the undelegated rule"

readme_flat="$(flatten "$(extract_section "${README_DOC}" '## Temporary workflow coordinator')")"
assert_contains "${readme_flat}" 'asks its questions as text' "README: the coordinator section says bound workers ask in text"
assert_contains "${readme_flat}" 'menu in that tab' "README: the coordinator section says human-only choices stay a menu"

loop_flat="$(flatten "$(extract_section "${LOOP_DOC}" '## What still stops the machine')")"
assert_contains "${loop_flat}" 'A coordinated worker asks its coordinator in text' "autonomous-loop.md: coordinated workers ask in text"
assert_contains "${loop_flat}" '`## Ask the coordinator`' "autonomous-loop.md: names the guide section"

if [[ "${failures}" -gt 0 ]]; then
  echo "orchestrate-worker-questions.test.sh: ${failures} failure(s)." >&2
  exit 1
fi
echo "orchestrate-worker-questions.test.sh: all checks passed."
