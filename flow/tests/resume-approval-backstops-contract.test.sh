#!/usr/bin/env bash
# Contract test for ticket #1695 (Part 2) -- a resumed plan gets the same two
# deterministic Lean Approval backstops as a fresh plan, and they run BEFORE any
# authorization call, so a matching plan is saved held instead of self-approving.
#
# Before #1695 `## Resume From Draft` steps 6-7 in
# flow/skills/implement/phases/phase-1-plan.md wrote `approval: lean-resumed` and
# called `cenci pipeline plan <id> --authorization lean-resumed` (or
# `lean-decided`) unconditionally, and `## Pane Stop Question` finalized through
# the same steps. A fresh lean plan is held when a listed path matches the
# sensitive-path set or a destructive-operation signal appears; a resumed plan
# with the same content self-approved (six field cases, one listing a migration).
#
# Pinned here, fence-aware, per section (`## Resume From Draft` and
# `## Pane Stop Question`):
#   - the markers `resume sensitive-path check` and `resume destructive-signal
#     check` both appear before the FIRST `--authorization lean-resumed` or
#     `--authorization lean-decided` in the section (ordering, not mere presence);
#   - the held branch: `approval: pending-human` / `approval: lean-decided`
#     front matter plus `holdReason`, the held call fence line placed after the
#     lean-resumed fence line and before the plain label fence line, the plain
#     `cenci pipeline label <id> --transition planned` (no keep-Working flag, so
#     the held branch never names `--trivial`), the exemption-unavailable line,
#     the `missing heading` location, and "an answer is not plan approval";
#   - the pane branch: no Phase 2, `hasPlanFile` unset, the status summary names
#     the hold and its matches.
# Also checks the Go allowlist (watch/internal/pipeline/authorization.go
# HoldSensitivePathLiterals / HoldDestructiveHeadings) against the SKILL.md
# built-in sensitive-path list and the Lean Approval heading literals (Q1): the
# CLI stores a sensitive-path pattern only from that table, so a drifted table
# fails safe to a plain hold, but the drift must still be caught here.
#
# Non-vacuity (docs/shell-scripting-gotchas.md): every checker is a pure function
# (no fail() inside $(...)); mutated copies of the real doc -- markers deleted,
# the authorization call moved ahead of the checks, the held fence removed or
# moved after the label, a built-in pattern dropped from one side of the drift
# comparison -- must each be reported, and a correctly ordered synthetic doc
# must report nothing.
#
# Auto-discovered by scripts/run-checks.sh's `*.test.sh` glob. No `read_*`
# helper calls fail().
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "resume-approval-backstops-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "resume-approval-backstops-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
REPO_DIR="$(cd "${FLOW_DIR}/.." && pwd)" || { echo "resume-approval-backstops-contract.test.sh: failed to resolve repo directory." >&2; exit 2; }
PHASE1_FILE="${FLOW_DIR}/skills/implement/phases/phase-1-plan.md"
SKILL_FILE="${FLOW_DIR}/skills/implement/SKILL.md"
GO_FILE="${REPO_DIR}/watch/internal/pipeline/authorization.go"
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

# --- Pure helpers (never call fail()) --------------------------------------------

# load_file <path> -- pure read.
load_file() { cat "$1" 2>/dev/null; }

# require_file <result-var> <path> <label> -- nameref wrapper; fails closed and
# must NOT be invoked via $(...).
require_file() {
  local -n _res="$1"
  local _c
  if ! _c="$(load_file "$2")" || [[ -z "${_c}" ]]; then
    fail "$3: could not read a non-empty file: $2"
    _res=""
    return 1
  fi
  _res="${_c}"
}

# extract_h2 <content> <exact-heading-line> -- the section from the heading to
# the next real (unfenced) "## " heading, or EOF. A fence opens and closes on a
# line starting (after indentation) with three backticks or tildes, so the
# indented fences inside numbered steps toggle the state too. Pure.
extract_h2() {
  awk -v want="$2" '
    { t = $0; sub(/^[ \t]+/, "", t) }
    t ~ /^(```|~~~)/ { infence = !infence; if (on) print; next }
    $0 == want && !on && !infence { on = 1; print; next }
    on && !infence && /^## / { exit }
    on { print }
  ' <<<"$1"
}

# fence_state <content> -- "balanced" when every opened fence is closed. Pure.
fence_state() {
  awk '
    { t = $0; sub(/^[ \t]+/, "", t) }
    t ~ /^(```|~~~)/ { infence = !infence }
    END { print infence ? "open" : "balanced" }
  ' <<<"$1"
}

# normalize_ws <content> -- collapse newlines and runs of whitespace. Pure.
normalize_ws() {
  printf '%s' "$1" | tr '\n\t' '  ' | tr -s ' '
}

# has_ws <content> <needle> -- whitespace-normalized substring test. An empty
# needle never matches (docs/shell-scripting-gotchas.md, degenerate input).
has_ws() {
  local norm
  [[ -n "$2" ]] || return 1
  norm="$(normalize_ws "$1")"
  [[ "${norm}" == *"$2"* ]]
}

# first_offset <text> <literal> -- byte offset of the first occurrence, -1 when
# absent. Pure.
first_offset() {
  local text="$1" lit="$2" pre
  if [[ -z "${lit}" || "${text}" != *"${lit}"* ]]; then
    echo -1
    return 0
  fi
  pre="${text%%"${lit}"*}"
  echo "${#pre}"
}

# first_auth_offset <text> -- offset of the earliest `--authorization
# lean-resumed` or `--authorization lean-decided`, -1 when neither occurs. Pure.
first_auth_offset() {
  local a b
  a="$(first_offset "$1" '--authorization lean-resumed')"
  b="$(first_offset "$1" '--authorization lean-decided')"
  if [[ "${a}" -lt 0 ]]; then
    echo "${b}"
  elif [[ "${b}" -lt 0 || "${a}" -le "${b}" ]]; then
    echo "${a}"
  else
    echo "${b}"
  fi
}

# exact_line_no <content> <exact-trimmed-line> -- 1-based line number of the first
# line equal to the literal after trimming, empty when none. Pure.
exact_line_no() {
  awk -v c="$2" '
    { t = $0; sub(/^[ \t]+/, "", t); sub(/[ \t]+$/, "", t) }
    t == c { print NR; exit }
  ' <<<"$1"
}

# paragraph_with <content> <literal> -- from the first line containing the
# literal through the line before the next blank line. Pure.
paragraph_with() {
  awk -v want="$2" '
    !on && index($0, want) { on = 1 }
    on && $0 ~ /^[ \t]*$/ { exit }
    on { print }
  ' <<<"$1"
}

# --- Markers ----------------------------------------------------------------------

MARK_SENSITIVE='resume sensitive-path check'
MARK_DESTRUCTIVE='resume destructive-signal check'
HELD_LINE='cenci pipeline plan <id> --authorization held --hold-reason <code> [...] [--hold-match '"'"'<code>:<pattern>=<location>'"'"' ...]'
# The unquoted spelling of the same flag value: the prose requires each
# --hold-match value to be single-quoted (it carries a heading or path literal),
# so a fence that shows the bare form teaches an unsafe copy.
UNQUOTED_HOLD_MATCH='--hold-match <code>:<pattern>=<location>'
RESUMED_LINE='cenci pipeline plan <id> --authorization lean-resumed'
LABEL_LINE='cenci pipeline label <id> --transition planned'
# The Pane Stop Question block that finalizes the plan: from step 9's lead line to
# step 10's (the section's intro paragraph also names both checks, so the ordering
# is judged inside this block only).
PANE_STEP9_LEAD='9. **Finalize the plan.**'
PANE_STEP10_LEAD='10. **Keep Working and continue.**'

# --- Pure checkers: one problem per line, empty output means the contract holds ----

# backstop_order_problems <section> -- both markers present and BEFORE the first
# lean-resumed / lean-decided authorization call; the call itself must exist, so
# a section that lost it cannot pass vacuously.
backstop_order_problems() {
  local section="$1" off_s off_d off_p
  if [[ -z "${section}" ]]; then
    echo "section is empty or missing"
    return 0
  fi
  off_s="$(first_offset "${section}" "${MARK_SENSITIVE}")"
  off_d="$(first_offset "${section}" "${MARK_DESTRUCTIVE}")"
  off_p="$(first_auth_offset "${section}")"
  [[ "${off_s}" -ge 0 ]] || echo "marker missing: [${MARK_SENSITIVE}]"
  [[ "${off_d}" -ge 0 ]] || echo "marker missing: [${MARK_DESTRUCTIVE}]"
  if [[ "${off_p}" -lt 0 ]]; then
    echo "no --authorization lean-resumed|lean-decided occurrence found (the ordering check would be vacuous)"
    return 0
  fi
  if [[ "${off_s}" -ge 0 && "${off_s}" -ge "${off_p}" ]]; then
    echo "[${MARK_SENSITIVE}] does not precede the first lean authorization call"
  fi
  if [[ "${off_d}" -ge 0 && "${off_d}" -ge "${off_p}" ]]; then
    echo "[${MARK_DESTRUCTIVE}] does not precede the first lean authorization call"
  fi
  return 0
}

# pane_order_problems <pane-section> -- the ordering contract over the step 9
# block only (its lead line up to, not including, step 10's). The section's intro
# paragraph names both checks before any authorization text, so a whole-section
# scan passes even when step 9's backstop bullet is deleted or moved. A block that
# cannot be bounded is a problem, never a silent whole-section fallback.
pane_order_problems() {
  local section="$1" block
  if [[ "${section}" != *"${PANE_STEP9_LEAD}"* || "${section}" != *$'\n'"${PANE_STEP10_LEAD}"* ]]; then
    echo "step 9 block not found: need [${PANE_STEP9_LEAD}] followed by [${PANE_STEP10_LEAD}]"
    return 0
  fi
  block="${PANE_STEP9_LEAD}${section#*"${PANE_STEP9_LEAD}"}"
  block="${block%%$'\n'"${PANE_STEP10_LEAD}"*}"
  backstop_order_problems "${block}"
}

# held_fence_problems <resume-section> -- the held call fence line sits after the
# lean-resumed fence line and before the first plain label fence line.

held_fence_problems() {
  local section="$1" a h l
  a="$(exact_line_no "${section}" "${RESUMED_LINE}")"
  h="$(exact_line_no "${section}" "${HELD_LINE}")"
  l="$(exact_line_no "${section}" "${LABEL_LINE}")"
  [[ -n "${a}" ]] || echo "fence line missing: [${RESUMED_LINE}]"
  [[ -n "${h}" ]] || echo "fence line missing: [${HELD_LINE}]"
  [[ -n "${l}" ]] || echo "fence line missing: [${LABEL_LINE}]"
  if [[ -n "${a}" && -n "${h}" && "${h}" -le "${a}" ]]; then
    echo "the held fence (line ${h}) is not after the lean-resumed fence (line ${a})"
  fi
  if [[ -n "${h}" && -n "${l}" && "${h}" -ge "${l}" ]]; then
    echo "the held fence (line ${h}) is not before the label fence (line ${l})"
  fi
  return 0
}

# unquoted_hold_match_problems <content> -- the bare `--hold-match <code>:...`
# spelling must not appear anywhere: every shown value is single-quoted. Pure.
unquoted_hold_match_problems() {
  if [[ "$1" == *"${UNQUOTED_HOLD_MATCH}"* ]]; then
    echo "unquoted --hold-match value shown: [${UNQUOTED_HOLD_MATCH}]"
  fi
  return 0
}

# list_diff_problems <label><skill-list> <go-list> -- the two newline lists must
# be identical (order included) and non-empty. Pure.
list_diff_problems() {
  if [[ -z "$2" || -z "$3" ]]; then
    echo "$1: a list is empty (extractor drift): skill=[${#2} bytes] go=[${#3} bytes]"
    return 0
  fi
  if [[ "$2" != "$3" ]]; then
    echo "$1: the SKILL.md list and the Go table differ"
  fi
  return 0
}

# skill_builtin_list <skill-content> -- the backticked `*...*` tokens of the
# built-in default list under `### Sensitive-path backstop (deterministic)`, in
# list order, one per line. Pure.
skill_builtin_list() {
  awk '
    /^### Sensitive-path backstop \(deterministic\)/ { insec = 1; next }
    insec && (/^## / || /^### /) { exit }
    insec && /^1\. The built-in default/ { inlist = 1; next }
    insec && /^2\. Any glob strings/ { inlist = 0 }
    insec && inlist && /^[ \t]*- / {
      line = $0
      while (match(line, /`[^`]+`/)) {
        tok = substr(line, RSTART + 1, RLENGTH - 2)
        if (substr(tok, 1, 1) == "*") print tok
        line = substr(line, RSTART + RLENGTH)
      }
    }
  ' <<<"$1"
}

# go_table <go-content> <var-name> -- the string literals of `var <name> =
# []string{ ... }`, one per line. Pure.
go_table() {
  awk -v v="$2" '
    index($0, "var " v " = []string{") == 1 { on = 1; next }
    on && /^}/ { exit }
    on {
      line = $0
      sub(/^[ \t]+/, "", line)
      sub(/,[ \t]*$/, "", line)
      gsub(/^"|"$/, "", line)
      if (line != "") print line
    }
  ' <<<"$1"
}

# lean_headings <phase1-content> -- the four heading literals the Lean Approval
# destructive backstop checks, in the order its sentence lists them. Pure.
lean_headings() {
  awk '
    {
      m = "The headings are checked in the order "
      p = index($0, m)
      if (p) {
        rest = substr($0, p + length(m))
        n = 0
        while (n < 4 && match(rest, /`[^`]+`/)) {
          print substr(rest, RSTART + 1, RLENGTH - 2)
          rest = substr(rest, RSTART + RLENGTH)
          n++
        }
        exit
      }
    }
  ' <<<"$1"
}

# --- require_problems: a mutated input MUST be reported ---------------------------

# expect_problem <label> <expected-substring> <problems-output> -- fails when the
# mutated input was not reported (the checker is vacuous for that mutation).
expect_problem() {
  [[ "$3" == *"$2"* ]] || fail "self-test: $1 was not reported (expected [$2], got [${3//$'\n'/; }])"
}

# --- Real docs -------------------------------------------------------------------

if require_file PHASE1 "${PHASE1_FILE}" "phase-1-plan.md"; then
  RESUME="$(extract_h2 "${PHASE1}" '## Resume From Draft')"
  PANE="$(extract_h2 "${PHASE1}" '## Pane Stop Question')"
  for pair in "RESUME:${RESUME}" "PANE:${PANE}"; do
    [[ -n "${pair#*:}" ]] || fail "phase-1-plan.md: could not locate the ${pair%%:*} section (extractor returned empty)"
  done
  [[ "$(fence_state "${RESUME}")" == "balanced" ]] || fail "phase-1-plan.md: ## Resume From Draft has an unbalanced code fence (extractor not trustworthy)"
  [[ "$(fence_state "${PANE}")" == "balanced" ]] || fail "phase-1-plan.md: ## Pane Stop Question has an unbalanced code fence (extractor not trustworthy)"

  # --- The ordering contract, in both sections --------------------------------------
  # The pane section is checked over its step 9 block only (see below): its
  # intro paragraph already names both checks before any authorization text.
  for name in RESUME; do
    section="${!name}"
    problems="$(backstop_order_problems "${section}")"
    [[ -z "${problems}" ]] || fail "phase-1-plan.md ${name}: ${problems//$'\n'/; }"

    # Self-test: markers deleted (each alone, then both), and the authorization
    # call moved ahead of the checks.
    expect_problem "${name}: sensitive marker deleted" "marker missing: [${MARK_SENSITIVE}]" \
      "$(backstop_order_problems "${section//"${MARK_SENSITIVE}"/}")"
    expect_problem "${name}: destructive marker deleted" "marker missing: [${MARK_DESTRUCTIVE}]" \
      "$(backstop_order_problems "${section//"${MARK_DESTRUCTIVE}"/}")"
    both_gone="${section//"${MARK_SENSITIVE}"/}"
    both_gone="${both_gone//"${MARK_DESTRUCTIVE}"/}"
    expect_problem "${name}: both markers deleted" "marker missing: [${MARK_DESTRUCTIVE}]" \
      "$(backstop_order_problems "${both_gone}")"
    moved="$(printf '%s\n%s\n%s' "${section%%$'\n'*}" "${RESUMED_LINE}" "${section#*$'\n'}")"
    moved_problems="$(backstop_order_problems "${moved}")"
    expect_problem "${name}: authorization call moved before the checks (sensitive)" "does not precede the first lean authorization call" "${moved_problems}"
    expect_problem "${name}: authorization call moved before the checks (destructive)" "[${MARK_DESTRUCTIVE}] does not precede" "${moved_problems}"
    expect_problem "${name}: authorization call removed" "no --authorization lean-resumed|lean-decided occurrence" \
      "$(backstop_order_problems "${section//--authorization lean-/--authorization held-}")"
  done

  # --- The ordering contract, Pane Stop Question: scoped to the step 9 block ---------
  problems="$(pane_order_problems "${PANE}")"
  [[ -z "${problems}" ]] || fail "phase-1-plan.md PANE step 9: ${problems//$'\n'/; }"

  # The step 9 bullet that carries the backstops (never the intro paragraph's
  # mention, which does not start with a list marker).
  PANE_BULLET_KEY='**Approval backstops on resume**, run between'
  pane_without_bullet="$(awk -v k="${PANE_BULLET_KEY}" '
    { t = $0; sub(/^[ \t]+/, "", t) }
    t ~ /^- / && index($0, k) { next }
    { print }
  ' <<<"${PANE}")"
  [[ "${pane_without_bullet}" != "${PANE}" ]] || fail "self-test: the pane step 9 backstop bullet was not found, so the mutations below are vacuous"
  expect_problem "PANE: the step 9 backstop bullet deleted" "marker missing: [${MARK_SENSITIVE}]" \
    "$(pane_order_problems "${pane_without_bullet}")"
  pane_swapped="$(awk -v k="${PANE_BULLET_KEY}" '
    { t = $0; sub(/^[ \t]+/, "", t) }
    t ~ /^- / && index($0, k) { held = $0; next }
    { print }
    held != "" && !done && index($0, "--authorization lean-resumed") { print held; done = 1 }
  ' <<<"${PANE}")"
  [[ "${pane_swapped}" != "${PANE}" && "${#pane_swapped}" -eq "${#PANE}" ]] || fail "self-test: the pane step 9 swap mutation did not move the bullet"
  expect_problem "PANE: the step 9 backstop bullet moved after the lean-resumed bullet" "does not precede the first lean authorization call" \
    "$(pane_order_problems "${pane_swapped}")"
  expect_problem "PANE: destructive marker also gone with the step 9 bullet" "marker missing: [${MARK_DESTRUCTIVE}]" \
    "$(pane_order_problems "${pane_without_bullet}")"
  pane_moved="$(awk -v lead="${PANE_STEP9_LEAD}" -v res="${RESUMED_LINE}" '
    { print }
    index($0, lead) == 1 { print "   - " res }
  ' <<<"${PANE}")"
  expect_problem "PANE: authorization call moved before the step 9 checks" "does not precede the first lean authorization call" \
    "$(pane_order_problems "${pane_moved}")"
  expect_problem "PANE: authorization call removed" "no --authorization lean-resumed|lean-decided occurrence" \
    "$(pane_order_problems "${PANE//--authorization lean-/--authorization held-}")"
  expect_problem "PANE: step 9 block missing" "step 9 block not found" \
    "$(pane_order_problems "${PANE//9. \*\*Finalize the plan.\*\*/9. Finalize}")"

  # The unquoted --hold-match spelling is reported, and both canonical held
  # fences (Resume From Draft step 7, Persist the Plan) show the quoted form.
  problems="$(unquoted_hold_match_problems "${PHASE1}")"
  [[ -z "${problems}" ]] || fail "phase-1-plan.md: ${problems//$'\n'/; }"
  expect_problem "an unquoted --hold-match fence" "unquoted --hold-match value shown" \
    "$(unquoted_hold_match_problems "${PHASE1//"--hold-match '<code>:<pattern>=<location>'"/${UNQUOTED_HOLD_MATCH}}")"
  PERSIST="$(extract_h2 "${PHASE1}" '## Persist the Plan')"
  [[ -n "$(exact_line_no "${PERSIST}" "${HELD_LINE}")" ]] || fail "phase-1-plan.md ## Persist the Plan: the quoted held fence line is missing: [${HELD_LINE}]"
  [[ -n "$(exact_line_no "${RESUME}" "${HELD_LINE}")" ]] || fail "phase-1-plan.md ## Resume From Draft: the quoted held fence line is missing: [${HELD_LINE}]"

  # A correctly ordered synthetic section reports nothing.
  SYN_OK="$(printf '%s\n' '## Synthetic' "the ${MARK_SENSITIVE} and the ${MARK_DESTRUCTIVE} run first." "then ${RESUMED_LINE}")"
  syn_problems="$(backstop_order_problems "${SYN_OK}")"
  [[ -z "${syn_problems}" ]] || fail "self-test: a correctly ordered synthetic section was flagged (${syn_problems//$'\n'/; })"
  # A fenced decoy heading must not end the real section early.
  SYN_FENCED="$(printf '%s\n' '## Synthetic' '```text' '## Decoy' '```' "${MARK_SENSITIVE} ${MARK_DESTRUCTIVE}" "${RESUMED_LINE}" '## Next')"
  syn_section="$(extract_h2 "${SYN_FENCED}" '## Synthetic')"
  syn_problems="$(backstop_order_problems "${syn_section}")"
  [[ -z "${syn_problems}" ]] || fail "self-test: the extractor is not fence-aware (${syn_problems//$'\n'/; })"

  # --- Resume From Draft: the backstop paragraph and the held branch ---------------
  if [[ -n "${RESUME}" ]]; then
    # The unnumbered backstop block: the bold lead paragraph, its two check
    # bullets and its outcome bullet, up to (not including) step 6's own line.
    BACKSTOP_LEAD='**Approval backstops on resume (#1695; runs after step 5 and before step 6).**'
    STEP6_LEAD='6. **Persist the finalized plan.**'
    RESUME_PARA=""
    if [[ "${RESUME}" == *"${BACKSTOP_LEAD}"* && "${RESUME}" == *"${STEP6_LEAD}"* ]]; then
      RESUME_PARA="${RESUME#*"${BACKSTOP_LEAD}"}"
      RESUME_PARA="${RESUME_PARA%%"${STEP6_LEAD}"*}"
    fi
    if [[ -z "${RESUME_PARA}" ]]; then
      fail "phase-1-plan.md ## Resume From Draft: the unnumbered backstop paragraph is missing"
    fi
    # The paragraph sits between step 5 and step 6 (never a renumbered step).
    off_para="$(first_offset "${RESUME}" '**Approval backstops on resume (#1695; runs after step 5 and before step 6).**')"
    off_step5="$(first_offset "${RESUME}" '5. **Check freshness, then re-delegate to the `planner` agent (HS-R10).**')"
    off_step6="$(first_offset "${RESUME}" '6. **Persist the finalized plan.**')"
    if [[ "${off_para}" -lt 0 || "${off_step5}" -lt 0 || "${off_step6}" -lt 0 ]] || \
       [[ "${off_para}" -le "${off_step5}" || "${off_para}" -ge "${off_step6}" ]]; then
      fail "phase-1-plan.md ## Resume From Draft: the backstop paragraph must sit between step 5 and step 6 (offsets para=${off_para} step5=${off_step5} step6=${off_step6})"
    fi

    declare -a RESUME_PINS=(
      "a human's answer to the stop question is not plan approval|the section must say a human's answer is not plan approval"
      "a path that matches a resolved exemption glob, and no floor pattern, is not matched against the built-in default set|the sensitive-path check must restate the exemption rule"
      "Sensitive-path exemptions unavailable (<status>) — applying the full built-in set|an unavailable exemption read must print the notice and apply the full built-in set"
      "a missing heading is recorded with the pattern \`missing heading\` and that heading literal as its location|the destructive-signal check must record a missing heading under its own heading literal"
      "A plan that matches neither check continues to step 6 and is recorded \`lean-resumed\` or \`lean-decided\` exactly as before|a clean plan must be recorded exactly as before"
      "front matter carries \`approval: pending-human\` (or \`approval: lean-decided\` when the plan carries a \`decided:\` entry) and \`holdReason: <code>[,<code>...]\`|step 6 must write the held front matter with holdReason"
      "**Held branch (#1695).**|step 7 must carry the held branch"
      "this call replaces the \`lean-resumed\`/\`lean-decided\` call above|the held call must replace, not follow, the lean authorization call"
      "retry it once with every \`--hold-reason\` and \`--hold-match\` flag removed|an exit-2 refusal of the reasoned call must retry once plain"
      "the plain \`cenci pipeline label <id> --transition planned\`|the held branch must use the plain label call"
      "When a backstop held the plan, the stop report lists the matches|step 8 must list the matches"
    )
    for entry in "${RESUME_PINS[@]}"; do
      pin="${entry%%|*}"
      msg="${entry#*|}"
      has_ws "${RESUME}" "${pin}" || fail "phase-1-plan.md ## Resume From Draft: ${msg}: [${pin}]"
    done

    # Both checks name their section rules (same sources as the Lean Approval Path).
    for pin in '`SKILL.md`'"'"'s `### Sensitive-path backstop (deterministic)`' 'security.sensitivePaths' '`sensitive-path`' '`destructive-signal`' '### Files to Modify' '### Risks' 'cenci planning sensitive-exemptions --json'; do
      has_ws "${RESUME_PARA}" "${pin}" || fail "phase-1-plan.md ## Resume From Draft backstop paragraph: missing reference [${pin}]"
    done

    # The held branch never names the keep-Working flag, and the whole section
    # never passes it: a resumed session ends at step 8.
    HELD_PARA="$(paragraph_with "${RESUME}" '**Held branch (#1695).**')"
    [[ -n "${HELD_PARA}" ]] || fail "phase-1-plan.md ## Resume From Draft: could not extract the held-branch paragraph"
    if [[ "${HELD_PARA}" == *"--trivial"* ]]; then
      fail "phase-1-plan.md ## Resume From Draft: the held branch must not name --trivial (the label call is the plain one)"
    fi
    if [[ "${RESUME}" == *"--trivial"* ]]; then
      fail "phase-1-plan.md ## Resume From Draft: the section must never name --trivial"
    fi

    # The held fence sits after the lean-resumed fence and before the label fence.
    problems="$(held_fence_problems "${RESUME}")"
    [[ -z "${problems}" ]] || fail "phase-1-plan.md ## Resume From Draft: ${problems//$'\n'/; }"
    expect_problem "held fence removed" "fence line missing: [${HELD_LINE}]" \
      "$(held_fence_problems "$(grep -v -F -- "${HELD_LINE}" <<<"${RESUME}")")"
    swapped="$(awk -v h="${HELD_LINE}" -v l="${LABEL_LINE}" '
      { t = $0; sub(/^[ \t]+/, "", t); sub(/[ \t]+$/, "", t) }
      t == h { held = $0; next }
      t == l && !done && held != "" { print; print held; done = 1; next }
      { print }
    ' <<<"${RESUME}")"
    expect_problem "held fence moved after the label fence" "is not before the label fence" "$(held_fence_problems "${swapped}")"
  fi

  # --- Pane Stop Question: the backstops run in step 9, the held branch in step 10 --
  if [[ -n "${PANE}" ]]; then
    declare -a PANE_PINS=(
      "the **resume sensitive-path check** and the **resume destructive-signal check**|step 9 must run both resume checks"
      "A plan that matches either check is recorded \`held\`, never \`lean-resumed\` or \`lean-decided\`|step 9 must hold a matching plan"
      "**Held branch (#1695).**|step 10 must carry the held branch"
    )
    for entry in "${PANE_PINS[@]}"; do
      pin="${entry%%|*}"
      msg="${entry#*|}"
      has_ws "${PANE}" "${pin}" || fail "phase-1-plan.md ## Pane Stop Question: ${msg}: [${pin}]"
    done
    PANE_HELD="$(paragraph_with "${PANE}" '**Held branch (#1695).**')"
    if [[ -z "${PANE_HELD}" ]]; then
      fail "phase-1-plan.md ## Pane Stop Question: could not extract the step 10 held-branch paragraph"
    else
      for pin in 'the plain `cenci pipeline label <id> --transition planned`' 'leave `hasPlanFile` unset' 'never enter Phase 2' 'names the hold and its matches' '`holdReason`'; do
        has_ws "${PANE_HELD}" "${pin}" || fail "phase-1-plan.md ## Pane Stop Question held branch: missing [${pin}]"
      done
      if [[ "${PANE_HELD}" == *"--trivial"* ]]; then
        fail "phase-1-plan.md ## Pane Stop Question: the held branch must not name --trivial"
      fi
    fi
  fi
fi

# --- Q1: the Go allowlist is the SKILL.md built-in list (drift check) ----------------

if require_file SKILL "${SKILL_FILE}" "SKILL.md" && require_file GO "${GO_FILE}" "authorization.go"; then
  SKILL_LIST="$(skill_builtin_list "${SKILL}")"
  GO_LIST="$(go_table "${GO}" HoldSensitivePathLiterals)"
  problems="$(list_diff_problems "sensitive-path literals" "${SKILL_LIST}" "${GO_LIST}")"
  [[ -z "${problems}" ]] || fail "${problems}"
  skill_count="$(grep -c . <<<"${SKILL_LIST}")"
  [[ "${skill_count}" -ge 30 ]] || fail "SKILL.md built-in list extracted only ${skill_count} patterns (expected the full list; extractor drift)"

  # Self-test: dropping one pattern from either side, or reordering, is reported.
  first_skill="$(head -n 1 <<<"${SKILL_LIST}")"
  expect_problem "a pattern dropped from the SKILL.md list" "differ" \
    "$(list_diff_problems "x" "$(grep -v -x -F -- "${first_skill}" <<<"${SKILL_LIST}")" "${GO_LIST}")"
  expect_problem "an extra pattern in the Go table" "differ" \
    "$(list_diff_problems "x" "${SKILL_LIST}" "${GO_LIST}"$'\n''*extra*')"
  expect_problem "an empty Go table (extractor drift)" "a list is empty" \
    "$(list_diff_problems "x" "${SKILL_LIST}" "")"
  expect_problem "a reordered Go table" "differ" \
    "$(list_diff_problems "x" "${SKILL_LIST}" "$(tac <<<"${GO_LIST}")")"

  if [[ -n "${PHASE1:-}" ]]; then
    HEADINGS_SKILL="$(lean_headings "${PHASE1}")"
    HEADINGS_GO="$(go_table "${GO}" HoldDestructiveHeadings)"
    problems="$(list_diff_problems "destructive-signal headings" "${HEADINGS_SKILL}" "${HEADINGS_GO}")"
    [[ -z "${problems}" ]] || fail "${problems}"
    heading_count="$(grep -c . <<<"${HEADINGS_SKILL}")"
    [[ "${heading_count}" -eq 4 ]] || fail "phase-1-plan.md Lean Approval destructive backstop lists ${heading_count} headings (expected exactly 4)"
    expect_problem "a heading dropped from the Go table" "differ" \
      "$(list_diff_problems "x" "${HEADINGS_SKILL}" "$(head -n 3 <<<"${HEADINGS_GO}")")"
  fi
fi

echo "resume-approval-backstops-contract.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
