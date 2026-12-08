#!/usr/bin/env bash
# Behavioral suite for skills/review/scripts/acceptance-verdict.sh -- the
# deterministic pass/fail gate over the acceptance reviewer's item table,
# shared by Phase 6 + 7, Phase 9, /cenci:review and /cenci:close.
#
# Scenarios:
#   1 full coverage -> pass, exit 0
#   2 a missing item -> fail, exit 1, `blocking:` names it (blocks the pipeline)
#   3 a partial item -> fail, exit 1
#   4 unrequested rows never block on their own
#   5 UI evidence: --ui requires gallery+gist in en-US and it-IT; --ui-local
#     requires gallery+capture; a diff-only UI review fails
#   6 malformed: unknown status / zero rows / unreadable -> exit 2 (never a pass)
#   7 --allow-pending-pr: pending-pr rows are listed, never blocking; a table of
#     only pending-pr rows passes
#   8 --allow-pending-pr: a partial or missing row still blocks beside a pending-pr row
#   9 a pending-pr row without --allow-pending-pr is malformed (exit 2, fails closed)
#  10 flag parsing: either order with --ui / --ui-local, no repeats, no unknowns;
#     a table without pending-pr rows prints byte-identical output with and without the flag
#  11 a pending-pr row's Proof cell must start with `pr-time: "<phrase>"`, the phrase a
#     verbatim (fixed-string) substring of the Item cell; an unrequested pending-pr row is malformed
#  12 pending-pr rows never mask missing UI evidence
#  13 acceptance-reviewer.md and both Codex role files carry the pending-pr vocabulary
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "acceptance-verdict.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "acceptance-verdict.test.sh: failed to resolve flow directory." >&2; exit 2; }
SCRIPT="${FLOW_DIR}/skills/review/scripts/acceptance-verdict.sh"
failures=0
fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_eq() { [[ "$1" == "$2" ]] || fail "$3: expected [$2], got [$1]"; }
assert_contains() { [[ "$1" == *"$2"* ]] || fail "$3: expected to contain [$2], got [$1]"; }
assert_not_contains() { [[ "$1" != *"$2"* ]] || fail "$3: expected NOT to contain [$2]"; }

[[ -r "${SCRIPT}" ]] || { fail "script missing: ${SCRIPT}"; echo "acceptance-verdict.test.sh: failures=${failures}"; exit 1; }
T="$(mktemp -d)" || { echo "mktemp failed" >&2; exit 2; }
trap 'rm -rf "${T}"' EXIT

header='| # | Kind | Item | Status | Proof |
|---|---|---|---|---|'

# --- 1. full coverage passes ---------------------------------------------------
printf '%s\n| 1 | acceptance criterion | GET returns 200 | covered | tests/api.test.sh::returns 200 |\n| 2 | edge case | empty list placeholder | covered | ui/list.spec.ts::empty |\n' "${header}" > "${T}/pass.md"
OUT="$(bash "${SCRIPT}" "${T}/pass.md" 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case1 exit"
assert_eq "${OUT}" "covered=2 partial=0 missing=0 unrequested=0 verdict=pass" "case1 summary"

# --- 2. a missing item blocks ---------------------------------------------------
printf '%s\n| 1 | acceptance criterion | GET returns 200 | covered | tests/api.test.sh::returns 200 |\n| 2 | edge case | empty list placeholder | missing | — |\n' "${header}" > "${T}/missing.md"
OUT="$(bash "${SCRIPT}" "${T}/missing.md" 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case2 exit"
assert_contains "${OUT}" "covered=1 partial=0 missing=1 unrequested=0 verdict=fail" "case2 summary"
assert_contains "${OUT}" "blocking: 2 [edge case] empty list placeholder -- missing" "case2 blocking row named"

# --- 3. a partial item blocks ---------------------------------------------------
printf '%s\n| 1 | documentation item | README documents --format | partial | flag added, README not updated |\n' "${header}" > "${T}/partial.md"
OUT="$(bash "${SCRIPT}" "${T}/partial.md" 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case3 exit"
assert_contains "${OUT}" "partial=1" "case3 partial counted"
assert_contains "${OUT}" "blocking: 1 [documentation item] README documents --format -- partial" "case3 blocking row"

# --- 4. unrequested never blocks on its own -------------------------------------
printf '%s\n| 1 | acceptance criterion | GET returns 200 | covered | tests/api.test.sh::returns 200 |\n| 2 | unrequested | extra CSV export | unrequested | src/export.ts |\n' "${header}" > "${T}/unreq.md"
OUT="$(bash "${SCRIPT}" "${T}/unreq.md" 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case4 exit"
assert_contains "${OUT}" "unrequested=1 verdict=pass" "case4 summary"

# --- 5. UI evidence ---------------------------------------------------------------
cp "${T}/pass.md" "${T}/ui-none.md"
OUT="$(bash "${SCRIPT}" "${T}/ui-none.md" --ui 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case5a diff-only UI review fails"
assert_contains "${OUT}" "ui-evidence-missing: gallery en-US" "case5a gallery en-US missing"
assert_contains "${OUT}" "ui-evidence-missing: gallery it-IT" "case5a gallery it-IT missing"
assert_contains "${OUT}" "ui-evidence-missing: gist en-US" "case5a gist en-US missing"
assert_contains "${OUT}" "ui-evidence-missing: gist it-IT" "case5a gist it-IT missing"
{ cat "${T}/pass.md"; printf 'Evidence: gallery en-US: https://gist.githubusercontent.com/u/abc/raw/gallery-en-US.png\nEvidence: gallery it-IT: https://gist.githubusercontent.com/u/abc/raw/gallery-it-IT.png\nEvidence: gist en-US: https://gist.githubusercontent.com/u/abc/raw/list-en-US.png\n'; } > "${T}/ui-three.md"
OUT="$(bash "${SCRIPT}" "${T}/ui-three.md" --ui 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case5b one locale missing still fails"
assert_contains "${OUT}" "ui-evidence-missing: gist it-IT" "case5b names the missing locale"
assert_not_contains "${OUT}" "ui-evidence-missing: gallery en-US" "case5b present evidence not reported"
{ cat "${T}/ui-three.md"; printf 'Evidence: gist it-IT: https://gist.githubusercontent.com/u/abc/raw/list-it-IT.png\n'; } > "${T}/ui-four.md"
OUT="$(bash "${SCRIPT}" "${T}/ui-four.md" --ui 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case5c all four UI evidence lines pass"
{ cat "${T}/pass.md"; printf 'Evidence: gallery en-US: /tmp/s/gallery-en-US.png\nEvidence: gallery it-IT: /tmp/s/gallery-it-IT.png\nEvidence: capture en-US: /tmp/s/list-en-US.png\nEvidence: capture it-IT: /tmp/s/list-it-IT.png\n'; } > "${T}/ui-local.md"
OUT="$(bash "${SCRIPT}" "${T}/ui-local.md" --ui-local 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case5d --ui-local accepts local captures"
OUT="$(bash "${SCRIPT}" "${T}/ui-local.md" --ui 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case5e local captures are not gist evidence under --ui"

# --- 6. malformed fails closed ------------------------------------------------------
printf '%s\n| 1 | acceptance criterion | GET returns 200 | done | tests |\n' "${header}" > "${T}/bad-status.md"
bash "${SCRIPT}" "${T}/bad-status.md" >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case6a unknown status"
assert_contains "$(cat "${T}/err")" "status must be covered|partial|missing|unrequested" "case6a message"
printf '%s\n' "${header}" > "${T}/zero.md"
bash "${SCRIPT}" "${T}/zero.md" >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case6b zero rows"
bash "${SCRIPT}" "${T}/nope.md" >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case6c unreadable"
bash "${SCRIPT}" "${T}/pass.md" --bogus >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case6d unknown flag"

# --- 7. pending-pr rows are listed, never blocking ---------------------------------
PEND_ITEM='both gates exit 0 on the PR head'
PEND_ROW="| 2 | verification step | ${PEND_ITEM} | pending-pr | pr-time: \"on the PR head\" awaits CI |"
printf '%s\n| 1 | acceptance criterion | GET returns 200 | covered | tests/api.test.sh::returns 200 |\n%s\n' "${header}" "${PEND_ROW}" > "${T}/pend.md"
OUT="$(bash "${SCRIPT}" "${T}/pend.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case7a exit"
assert_eq "$(printf '%s\n' "${OUT}" | head -n 1)" "covered=1 partial=0 missing=0 unrequested=0 pending-pr=1 verdict=pass" "case7a first line"
assert_contains "${OUT}" "pending-pr: 2 [verification step] ${PEND_ITEM}" "case7a pending line"
assert_not_contains "${OUT}" "blocking:" "case7a no blocking line"
assert_not_contains "${OUT}" "-- pending-pr" "case7a pending line has no suffix"
# every non-unrequested row pending, no covered row: still a pass
printf '%s\n| 1 | acceptance criterion | screenshots embedded in the PR body | pending-pr | pr-time: "in the PR body" |\n%s\n| 3 | unrequested | extra CSV export | unrequested | src/export.ts |\n' "${header}" "${PEND_ROW}" > "${T}/pend-all.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-all.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case7b all-pending exit"
assert_eq "$(printf '%s\n' "${OUT}" | head -n 1)" "covered=0 partial=0 missing=0 unrequested=1 pending-pr=2 verdict=pass" "case7b first line"
assert_contains "${OUT}" "pending-pr: 1 [acceptance criterion] screenshots embedded in the PR body" "case7b first pending row listed"
assert_contains "${OUT}" "pending-pr: 2 [verification step] ${PEND_ITEM}" "case7b second pending row listed"

# --- 8. a genuine partial or missing row still blocks beside a pending-pr row -------
printf '%s\n| 1 | documentation item | README documents --format | partial | flag added, README not updated |\n%s\n' "${header}" "${PEND_ROW}" > "${T}/pend-partial.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-partial.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case8a exit"
assert_eq "$(printf '%s\n' "${OUT}" | head -n 1)" "covered=0 partial=1 missing=0 unrequested=0 pending-pr=1 verdict=fail" "case8a first line"
assert_contains "${OUT}" "blocking: 1 [documentation item] README documents --format -- partial" "case8a partial blocks"
assert_contains "${OUT}" "pending-pr: 2 [verification step] ${PEND_ITEM}" "case8a pending row still listed"
assert_not_contains "${OUT}" "blocking: 2" "case8a pending row never blocks"
printf '%s\n| 1 | edge case | empty list placeholder | missing | — |\n%s\n' "${header}" "${PEND_ROW}" > "${T}/pend-missing.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-missing.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case8b exit"
assert_contains "${OUT}" "blocking: 1 [edge case] empty list placeholder -- missing" "case8b missing blocks"
assert_not_contains "${OUT}" "blocking: 2" "case8b pending row never blocks"

# --- 9. a pending-pr row without the flag is malformed ------------------------------
bash "${SCRIPT}" "${T}/pend.md" >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case9a pending-pr without --allow-pending-pr"
assert_contains "$(cat "${T}/err")" "pending-pr is only valid with --allow-pending-pr" "case9a message"
OUT="$(bash "${SCRIPT}" "${T}/pend.md" --ui 2>/dev/null)"; rc=$?
assert_eq "${rc}" "2" "case9b pending-pr with --ui only"
assert_eq "${OUT}" "" "case9b no verdict on stdout when malformed"
bash "${SCRIPT}" "${T}/pend.md" --ui-local >/dev/null 2>/dev/null; rc=$?
assert_eq "${rc}" "2" "case9c pending-pr with --ui-local only"

# --- 10. flag parsing and byte-identity ---------------------------------------------
{ cat "${T}/pend.md"; printf 'Evidence: gallery en-US: /tmp/s/g-en.png\nEvidence: gallery it-IT: /tmp/s/g-it.png\nEvidence: capture en-US: /tmp/s/c-en.png\nEvidence: capture it-IT: /tmp/s/c-it.png\n'; } > "${T}/pend-ui-local.md"
OUT_A="$(bash "${SCRIPT}" "${T}/pend-ui-local.md" --ui-local --allow-pending-pr 2>/dev/null)"; rc_a=$?
OUT_B="$(bash "${SCRIPT}" "${T}/pend-ui-local.md" --allow-pending-pr --ui-local 2>/dev/null)"; rc_b=$?
assert_eq "${rc_a}" "0" "case10a --ui-local --allow-pending-pr exit"
assert_eq "${rc_b}" "0" "case10a --allow-pending-pr --ui-local exit"
assert_eq "${OUT_A}" "${OUT_B}" "case10a flag order does not matter"
assert_contains "${OUT_A}" "pending-pr=1 verdict=pass" "case10a summary"
{ cat "${T}/pend.md"; printf 'Evidence: gallery en-US: /tmp/s/g-en.png\nEvidence: gallery it-IT: /tmp/s/g-it.png\nEvidence: gist en-US: https://gist.example/a\nEvidence: gist it-IT: https://gist.example/b\n'; } > "${T}/pend-ui.md"
OUT_A="$(bash "${SCRIPT}" "${T}/pend-ui.md" --ui --allow-pending-pr 2>/dev/null)"; rc_a=$?
OUT_B="$(bash "${SCRIPT}" "${T}/pend-ui.md" --allow-pending-pr --ui 2>/dev/null)"; rc_b=$?
assert_eq "${rc_a}" "0" "case10b --ui --allow-pending-pr exit"
assert_eq "${rc_b}" "0" "case10b --allow-pending-pr --ui exit"
assert_eq "${OUT_A}" "${OUT_B}" "case10b flag order does not matter"
for bad in "--ui --ui-local" "--ui-local --ui" "--allow-pending-pr --allow-pending-pr" "--ui --ui" "--ui-local --ui-local" "--allow-pending-pr --bogus" "--pre-pr" "--allow-pending-pr --ui --allow-pending-pr" "--allow-pending-pr --ui --ui-local"; do
  # shellcheck disable=SC2086 -- the flag list is intentionally word-split
  bash "${SCRIPT}" "${T}/pend.md" ${bad} >/dev/null 2>"${T}/err"; rc=$?
  assert_eq "${rc}" "2" "case10c [${bad}] exits 2"
done
# a table without pending-pr rows: stdout and exit code are identical with and without the flag
for tbl in pass missing partial unreq ui-none ui-four ui-local; do
  for mode in "" "--ui" "--ui-local"; do
    # shellcheck disable=SC2086 -- an empty mode must expand to no argument
    OUT_PLAIN="$(bash "${SCRIPT}" "${T}/${tbl}.md" ${mode} 2>/dev/null)"; rc_plain=$?
    # shellcheck disable=SC2086
    OUT_FLAG="$(bash "${SCRIPT}" "${T}/${tbl}.md" ${mode} --allow-pending-pr 2>/dev/null)"; rc_flag=$?
    assert_eq "${OUT_FLAG}" "${OUT_PLAIN}" "case10d ${tbl} [${mode}] stdout identical with the flag"
    assert_eq "${rc_flag}" "${rc_plain}" "case10d ${tbl} [${mode}] exit identical with the flag"
    assert_not_contains "${OUT_FLAG}" "pending-pr" "case10d ${tbl} [${mode}] no pending-pr field when no row is pending"
  done
done
OUT="$(bash "${SCRIPT}" "${T}/pass.md" --allow-pending-pr 2>/dev/null)"
assert_eq "${OUT}" "covered=2 partial=0 missing=0 unrequested=0 verdict=pass" "case10e no-pending summary unchanged with the flag"

# --- 11. the Proof-cell phrase rule and the unrequested kind -------------------------
pend_row() { # <proof> [<kind>] -> a one-row table on stdout
  printf '%s\n| 1 | %s | %s | pending-pr | %s |\n' "${header}" "${2:-acceptance criterion}" "${PEND_ITEM}" "$1"
}
expect_malformed() { # label, proof [kind]
  pend_row "$2" "${3:-}" > "${T}/phrase.md"
  OUT="$(bash "${SCRIPT}" "${T}/phrase.md" --allow-pending-pr 2>"${T}/err")"; rc=$?
  assert_eq "${rc}" "2" "$1 exits 2"
  assert_eq "${OUT}" "" "$1 prints no verdict"
}
expect_ok() { # label, proof
  pend_row "$2" > "${T}/phrase.md"
  OUT="$(bash "${SCRIPT}" "${T}/phrase.md" --allow-pending-pr 2>"${T}/err")"; rc=$?
  assert_eq "${rc}" "0" "$1 exits 0"
  assert_contains "${OUT}" "pending-pr=1 verdict=pass" "$1 summary"
}
expect_malformed "case11a proof without the prefix" "awaits CI on the PR head"
expect_malformed "case11b phrase not in the item" 'pr-time: "on the PR body"'
expect_malformed "case11c unquoted phrase" 'pr-time: on the PR head'
expect_malformed "case11d empty phrase" 'pr-time: ""'
expect_malformed "case11e unterminated quote" 'pr-time: "on the PR head'
expect_malformed "case11f whitespace-only phrase" 'pr-time: "  "'
expect_malformed "case11g case differs from the item" 'pr-time: "on the pr head"'
expect_malformed "case11h regex metacharacter is not a wildcard" 'pr-time: "on the PR.head"'
expect_malformed "case11i empty proof cell" ''
expect_malformed "case11j an unrequested row cannot be pending-pr" 'pr-time: "on the PR head"' "unrequested"
assert_contains "$(cat "${T}/err")" "unrequested" "case11j message names the unrequested kind"
expect_ok "case11k phrase is the whole item" "pr-time: \"${PEND_ITEM}\""
expect_ok "case11l trailing text after the phrase is allowed" 'pr-time: "on the PR head" awaits CI'
# phrase with grep/regex-special characters is compared as a fixed string
SPECIAL_ITEM='CI passes (all [required] checks) on the PR head, 100% *green* $x.y'
printf '%s\n| 1 | acceptance criterion | %s | pending-pr | pr-time: "(all [required] checks) on the PR head, 100%% *green* $x.y" |\n' "${header}" "${SPECIAL_ITEM}" > "${T}/special.md"
OUT="$(bash "${SCRIPT}" "${T}/special.md" --allow-pending-pr 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case11m regex-special phrase matched literally"
printf '%s\n| 1 | acceptance criterion | %s | pending-pr | pr-time: "(all [required] checks) on the PR head, 100%% *green* $x.z" |\n' "${header}" "${SPECIAL_ITEM}" > "${T}/special-bad.md"
bash "${SCRIPT}" "${T}/special-bad.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case11n regex-special phrase that differs by one character is rejected"
# the phrase is checked per row: one bad row among good ones is malformed
printf '%s\n%s\n| 3 | edge case | the PR body lists it | pending-pr | awaits the PR body |\n' "${header}" "${PEND_ROW}" > "${T}/mixed-bad.md"
bash "${SCRIPT}" "${T}/mixed-bad.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case11o one malformed pending-pr row among good ones"

# --- 12. pending-pr rows never mask missing UI evidence ------------------------------
OUT="$(bash "${SCRIPT}" "${T}/pend.md" --ui --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case12a --ui exit"
assert_contains "${OUT}" "pending-pr=1 verdict=fail" "case12a verdict fails"
assert_contains "${OUT}" "ui-evidence-missing: gist en-US" "case12a gist en-US reported"
assert_contains "${OUT}" "ui-evidence-missing: gist it-IT" "case12a gist it-IT reported"
assert_contains "${OUT}" "pending-pr: 2 [verification step] ${PEND_ITEM}" "case12a pending row still listed"
OUT="$(bash "${SCRIPT}" "${T}/pend.md" --allow-pending-pr --ui-local 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case12b --ui-local exit"
assert_contains "${OUT}" "ui-evidence-missing: capture en-US" "case12b capture en-US reported"
assert_contains "${OUT}" "verdict=fail" "case12b verdict fails"

# --- 13. the reviewer vocabulary matches the script ---------------------------------
AGENT="${FLOW_DIR}/agents/acceptance-reviewer.md"
ROLE_TEMPLATE="${FLOW_DIR}/templates/codex/agent-roles/acceptance-reviewer.toml"
INSTALLED_ROLE="$(cd "${FLOW_DIR}/.." && pwd)/.codex/agents/acceptance-reviewer.toml"
assert_file_has() { # file, fixed marker (single source line), label
  if [[ ! -f "$1" ]]; then fail "$3: file missing: $1"; return; fi
  [[ -n "$2" ]] || { fail "$3: empty marker"; return; }
  grep -qF -- "$2" "$1" || fail "$3: expected marker not found: $2"
}
assert_file_has "${AGENT}" '`pending-pr` — the criterion' "case13a reviewer defines pending-pr"
assert_file_has "${AGENT}" "Available only when the delegation says this is the pipeline's pre-PR pass" "case13b pre-PR pass only"
assert_file_has "${AGENT}" 'Its Proof cell must start with `pr-time: "<phrase>"`' "case13c proof cell prefix"
assert_file_has "${AGENT}" "where \`<phrase>\` is copied verbatim from that row's Item cell" "case13d phrase copied from the Item cell"
assert_file_has "${AGENT}" "A row may be \`pending-pr\` only when its quoted phrase names a proof source that exists only after the PR opens: CI, the PR head, the PR body/description, or the PR's checks" "case13e own-text proof-source rule"
assert_file_has "${AGENT}" 'A row the worktree could prove locally (a test, a gate or lint command, a locally runnable suite) is still `partial` or `missing`' "case13f locally provable stays partial or missing"
assert_file_has "${AGENT}" 'A criterion that names no CI or PR source (for example "the existing e2e suite passes") is graded on local proof' "case13g no CI or PR source is graded locally"
assert_file_has "${AGENT}" 'Never use `pending-pr` in `/cenci:review` PR mode or parent closure' "case13h never in PR mode or closure"
assert_file_has "${AGENT}" 'every row other than `unrequested` and (pre-PR pass only) `pending-pr` is `covered`' "case13i verdict rule names pending-pr"
assert_file_has "${AGENT}" '| pending-pr | pr-time: "' "case13j output example has a pending-pr row"
assert_file_has "${AGENT}" '`unrequested`, or (pre-PR pass only) `pending-pr`' "case13k status list names pending-pr"
if [[ "$(awk 'NR==1 && /^---$/ {f=1; next} f && /^---$/ {exit} f && /pending-pr/ {c++} END {print c+0}' "${AGENT}")" -ge 1 ]]; then :; else fail "case13m frontmatter description mentions pending-pr"; fi
for role in "${ROLE_TEMPLATE}" "${INSTALLED_ROLE}"; do
  assert_file_has "${role}" 'pending-pr' "case13n ${role##*/} carries the pending-pr status"
  assert_file_has "${role}" 'pr-time: \"<phrase>\"' "case13o ${role##*/} carries the Proof-cell prefix"
  assert_file_has "${role}" 'verbatim' "case13p ${role##*/} carries the verbatim phrase rule"
  assert_file_has "${role}" 'PR head' "case13q ${role##*/} names the PR-only proof sources"
done
cmp -s "${ROLE_TEMPLATE}" "${INSTALLED_ROLE}" || fail "case13r the two Codex role files are byte-identical"

echo "acceptance-verdict.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
