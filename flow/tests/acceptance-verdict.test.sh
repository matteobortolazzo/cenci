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
#   5 UI evidence under the configured value uiEvidence = gallery+gist in
#     en-US and it-IT: --ui requires gallery+gist; --ui-local requires
#     gallery+capture; a diff-only UI review fails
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
#     (both role files also state the configured UI evidence rule)
#  14 `Evidence: no gallery page: <reason>` replaces the gallery lines
#  15 gist lines alone never satisfy a configured gallery
#  16 a blank no-page reason does not count
#  17 the no-page line is ignored when any gallery line is present
#  18 the no-page line never replaces gist or capture evidence
#  19 with locales configured, a locale-less line satisfies none of them
#  20 no key, no config file, or nothing configured: one gist or capture line
#  21 an omitted field takes its default
#  22 a linked worktree cannot relax the main checkout's rule
#  23 a malformed config or uiEvidence shape (unknown keys included) -> exit 2
#  24 an unusable config path, a git common dir that is not <main>/.git or a bare
#     repository -> exit 2
#  25 outside a git repository -> exit 2 under a UI flag
#  26 without a UI flag the config is never read
#  27 a gist value must be an https URL with a host and a path
#  28 a gallery or capture value must be such a URL or an image path
#  29 only the first token is judged; one valid line per source is enough
#  30 a rejected gallery value still voids the no-page line
#  31 the reviewer role files and config-schema.md state the accepted value form
#
# The script reads uiEvidence from the main checkout of the repository it runs
# in, so every case runs inside a throwaway fixture repository under ${T}.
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

# --- fixture repositories -------------------------------------------------------
# Git discovery must stop at ${T}, and nothing inherited may redirect it.
export GIT_CEILING_DIRECTORIES="${T}"
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR
die_setup() { echo "acceptance-verdict.test.sh: fixture setup failed: $1" >&2; exit 2; }
write_config() { # <fixture> <config text>
  mkdir -p "${T}/$1/.cenci" || die_setup "mkdir $1/.cenci"
  printf '%s\n' "$2" > "${T}/$1/.cenci/config.json" || die_setup "write $1 config"
}
mkrepo() { # <fixture> [<config text>]
  git init -q "${T}/$1" || die_setup "git init $1"
  if [[ $# -ge 2 ]]; then write_config "$1" "$2"; fi
}
VELKA_UI='{ "uiEvidence": { "sources": ["gallery", "gist"], "locales": ["en-US", "it-IT"] } }'
mkrepo velka "${VELKA_UI}"
# Cases 1-13 run under Velka's configured value.
cd "${T}/velka" || die_setup "cd velka"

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
  assert_file_has "${role}" 'uiEvidence' "case13s ${role} takes sources and locales from uiEvidence"
  assert_file_has "${role}" 'no gallery page' "case13t ${role} states the no-page line"
done
cmp -s "${ROLE_TEMPLATE}" "${INSTALLED_ROLE}" || fail "case13r the two Codex role files are byte-identical"

# --- configured UI evidence: helpers ---------------------------------------------
SUMMARY_PASS="covered=2 partial=0 missing=0 unrequested=0 verdict=pass"
SUMMARY_FAIL="covered=2 partial=0 missing=0 unrequested=0 verdict=fail"

run_in() { # <fixture dir under T> <script args...> -> OUT, ERR, rc
  local dir="${T}/$1"; shift
  [[ -d "${dir}" ]] || die_setup "no fixture directory ${dir}"
  OUT="$(cd "${dir}" && bash "${SCRIPT}" "$@" 2>"${T}/err")"; rc=$?
  ERR="$(cat "${T}/err")"
}

with_evidence() { # [<evidence line>...] -> ${T}/ev.md: the passing table plus the lines
  cat "${T}/pass.md" > "${T}/ev.md" || die_setup "write ev.md"
  if [[ $# -gt 0 ]]; then printf '%s\n' "$@" >> "${T}/ev.md"; fi
}

# expect_verdict <label> <fixture> <--ui|--ui-local> [<missing requirement>...]
# Grades ${T}/ev.md. The whole output is compared (missing lines in any order),
# so a requirement nobody configured is as much a failure as a dropped one.
expect_verdict() {
  local label="$1" fixture="$2" mode="$3" summary="${SUMMARY_PASS}" code=0 expected actual req
  shift 3
  if [[ $# -gt 0 ]]; then summary="${SUMMARY_FAIL}"; code=1; fi
  run_in "${fixture}" "${T}/ev.md" "${mode}"
  assert_eq "${rc}" "${code}" "${label} exit"
  assert_eq "$(printf '%s\n' "${OUT}" | head -n 1)" "${summary}" "${label} summary line"
  expected="$({ printf '%s\n' "${summary}"; for req in "$@"; do printf 'ui-evidence-missing: %s\n' "${req}"; done; } | LC_ALL=C sort)"
  actual="$(printf '%s\n' "${OUT}" | LC_ALL=C sort)"
  assert_eq "${actual}" "${expected}" "${label} output"
}

GIST_EN='Evidence: gist en-US: https://gist.example/list-en-US.png'
GIST_IT='Evidence: gist it-IT: https://gist.example/list-it-IT.png'
CAP_EN='Evidence: capture en-US: /tmp/s/list-en-US.png'
CAP_IT='Evidence: capture it-IT: /tmp/s/list-it-IT.png'
GAL_EN='Evidence: gallery en-US: /tmp/s/gallery-en-US.png'
GAL_IT='Evidence: gallery it-IT: /tmp/s/gallery-it-IT.png'
NOPAGE='Evidence: no gallery page: LoginForm has no page; searched src/gallery'

# --- 14. a reasoned no-page line replaces the gallery lines ------------------------
with_evidence "${NOPAGE}" "${GIST_EN}" "${GIST_IT}"
expect_verdict "case14a no-page under --ui" velka --ui
with_evidence "${NOPAGE}" "${CAP_EN}" "${CAP_IT}"
expect_verdict "case14b no-page under --ui-local" velka --ui-local

# --- 15. neither gallery lines nor a no-page line ----------------------------------
with_evidence "${GIST_EN}" "${GIST_IT}"
expect_verdict "case15 gist only" velka --ui "gallery en-US" "gallery it-IT"

# --- 16. a blank reason does not count ---------------------------------------------
for blank in "" " " "     " $'\t' $' \t '; do
  with_evidence "Evidence: no gallery page:${blank}" "${GIST_EN}" "${GIST_IT}"
  expect_verdict "case16a blank reason [${blank}]" velka --ui "gallery en-US" "gallery it-IT"
  with_evidence "Evidence: no gallery page:${blank}" "${CAP_EN}" "${CAP_IT}"
  expect_verdict "case16b blank reason [${blank}] --ui-local" velka --ui-local "gallery en-US" "gallery it-IT"
done

# A filled-in but empty-of-meaning reason is a malformed table, not a waiver.
# <label>~<reason>
while IFS='~' read -r label reason; do
  with_evidence "Evidence: no gallery page: ${reason}" "${GIST_EN}" "${GIST_IT}"
  run_in velka "${T}/ev.md" --ui
  assert_eq "${rc}" "2" "case16c ${label} exit"
  assert_eq "${OUT}" "" "case16c ${label} prints no verdict"
  assert_contains "${ERR}" "no gallery page" "case16c ${label} message"
done <<'ROWS'
single-character~x
two-words~no page
placeholder~<reason>
placeholder-with-words~LoginForm has <reason> here
ROWS
with_evidence 'Evidence: no gallery page: LoginForm has none' "${GIST_EN}" "${GIST_IT}"
expect_verdict "case16d three words are enough" velka --ui

# --- 17. any gallery line voids the no-page line -----------------------------------
with_evidence "${NOPAGE}" "${GAL_EN}" "${GIST_EN}" "${GIST_IT}"
expect_verdict "case17a one gallery locale" velka --ui "gallery it-IT"
with_evidence "${NOPAGE}" 'Evidence: gallery fr-FR: /tmp/s/g.png' "${GIST_EN}" "${GIST_IT}"
expect_verdict "case17b unconfigured gallery locale" velka --ui "gallery en-US" "gallery it-IT"
with_evidence "${NOPAGE}" 'Evidence: gallery en-US:' "${GIST_EN}" "${GIST_IT}"
expect_verdict "case17c gallery line with an empty path" velka --ui "gallery en-US" "gallery it-IT"

# --- 18. the no-page line is not screenshot evidence -------------------------------
with_evidence "${NOPAGE}"
expect_verdict "case18a no gist lines" velka --ui "gist en-US" "gist it-IT"
expect_verdict "case18b no capture lines" velka --ui-local "capture en-US" "capture it-IT"
with_evidence "${NOPAGE}" "${GIST_EN}"
expect_verdict "case18c one gist locale" velka --ui "gist it-IT"

# --- 19. with locales configured, a locale-less line satisfies none -----------------
with_evidence "${GAL_EN}" "${GAL_IT}" 'Evidence: gist: https://gist.example/a'
expect_verdict "case19a locale-less gist" velka --ui "gist en-US" "gist it-IT"
with_evidence "${GAL_EN}" "${GAL_IT}" 'Evidence: capture: /tmp/s/a.png'
expect_verdict "case19b locale-less capture" velka --ui-local "capture en-US" "capture it-IT"
with_evidence 'Evidence: gallery: /tmp/s/g.png' "${GIST_EN}" "${GIST_IT}"
expect_verdict "case19c locale-less gallery" velka --ui "gallery en-US" "gallery it-IT"

# --- 20. nothing configured: one gist or capture line, no gallery, no locale -------
mkrepo nokey '{ "configVersion": "1.0.0" }'
mkrepo noconfig
mkrepo emptyobject '{ "uiEvidence": {} }'
mkrepo emptylocales '{ "uiEvidence": { "sources": ["gist"], "locales": [] } }'
for fx in nokey noconfig emptyobject emptylocales; do
  with_evidence 'Evidence: gist: https://gist.example/a'
  expect_verdict "case20a ${fx} gist line" "${fx}" --ui
  with_evidence
  expect_verdict "case20b ${fx} no evidence" "${fx}" --ui "gist"
  expect_verdict "case20c ${fx} no evidence --ui-local" "${fx}" --ui-local "capture"
  with_evidence 'Evidence: capture: /tmp/s/a.png'
  expect_verdict "case20d ${fx} capture line" "${fx}" --ui-local
  expect_verdict "case20e ${fx} a capture is not gist evidence" "${fx}" --ui "gist"
  with_evidence 'Evidence: gist en-US: https://gist.example/a'
  expect_verdict "case20f ${fx} gist line with a locale" "${fx}" --ui
  with_evidence 'Evidence: capture en-US: /tmp/s/a.png'
  expect_verdict "case20g ${fx} capture line with a locale" "${fx}" --ui-local
  with_evidence 'Evidence: gist: '
  expect_verdict "case20h ${fx} gist line with no value" "${fx}" --ui "gist"
done

# --- 21. an omitted field takes its default ----------------------------------------
mkrepo nolocales '{ "uiEvidence": { "sources": ["gallery", "gist"] } }'
with_evidence 'Evidence: gallery: /tmp/s/g.png' 'Evidence: gist: https://gist.example/a'
expect_verdict "case21a one gallery line" nolocales --ui
with_evidence "${NOPAGE}" 'Evidence: gist: https://gist.example/a'
expect_verdict "case21b one no-page line" nolocales --ui
with_evidence 'Evidence: gist: https://gist.example/a'
expect_verdict "case21c neither" nolocales --ui "gallery"
with_evidence "${GAL_EN}" "${GIST_EN}"
expect_verdict "case21d lines that carry a locale" nolocales --ui
with_evidence "${NOPAGE}" 'Evidence: capture: /tmp/s/a.png'
expect_verdict "case21e no-page --ui-local" nolocales --ui-local
with_evidence 'Evidence: capture: /tmp/s/a.png'
expect_verdict "case21f neither --ui-local" nolocales --ui-local "gallery"
mkrepo nosources '{ "uiEvidence": { "locales": ["de-DE"] } }'
with_evidence 'Evidence: gist de-DE: https://gist.example/a'
expect_verdict "case21g configured locale, default sources" nosources --ui
with_evidence "${GIST_EN}"
expect_verdict "case21h another locale does not count" nosources --ui "gist de-DE"

# --- 22. a linked worktree cannot relax the rule ------------------------------------
mkrepo wtmain '{ "uiEvidence": { "sources": ["gallery", "gist"], "locales": ["de-DE"] } }'
git -C "${T}/wtmain" add .cenci/config.json || die_setup "git add wtmain"
git -C "${T}/wtmain" -c user.email=test@example.com -c user.name=Test -c commit.gpgsign=false commit -q -m seed || die_setup "commit wtmain"
git -C "${T}/wtmain" worktree add -q "${T}/wtmain/.worktrees/wt" -b wt || die_setup "worktree add"
write_config wtmain/.worktrees/wt '{ "uiEvidence": { "sources": ["gist"], "locales": ["de-DE"] } }'
with_evidence 'Evidence: gist de-DE: https://gist.example/a'
expect_verdict "case22 main checkout's rule applies" wtmain/.worktrees/wt --ui "gallery de-DE"

# --- 23. a malformed config fails closed --------------------------------------------
# expect_config_error <label> <fixture> <needle>: both UI modes exit 2 with no
# verdict and name <needle> without echoing a configured value (SENTINEL). The
# tables carry all of Velka's evidence, so a fail-open would show as exit 0.
expect_config_error() {
  local label="$1" fixture="$2" needle="$3" pair table mode
  [[ -n "${needle}" ]] || { fail "${label}: empty needle"; return; }
  for pair in "ui-four:--ui" "ui-local:--ui-local"; do
    table="${pair%%:*}"; mode="${pair#*:}"
    run_in "${fixture}" "${T}/${table}.md" "${mode}"
    assert_eq "${rc}" "2" "${label} ${mode} exit"
    assert_eq "${OUT}" "" "${label} ${mode} prints no verdict"
    assert_contains "${ERR}" "${needle}" "${label} ${mode} message"
    assert_not_contains "${ERR}" "SENTINEL" "${label} ${mode} message never echoes a value"
  done
}
mkrepo bad '{}'
# <label>~<needle>~<config file text>
while IFS='~' read -r label needle config; do
  write_config bad "${config}"
  expect_config_error "case23 ${label}" bad "${needle}"
done <<'ROWS'
invalid-json~config.json~{"uiEvidence": {"sources": ["SENTINEL"]
empty-file~config.json~
two-documents~config.json~{} {}
array-file~config.json~["SENTINEL"]
string-file~config.json~"SENTINEL"
null-file~config.json~null
uiEvidence-string~uiEvidence~{"uiEvidence": "SENTINEL"}
uiEvidence-array~uiEvidence~{"uiEvidence": ["SENTINEL"]}
uiEvidence-null~uiEvidence~{"uiEvidence": null}
sources-string~uiEvidence.sources~{"uiEvidence": {"sources": "SENTINEL"}}
sources-object~uiEvidence.sources~{"uiEvidence": {"sources": {"gist": "SENTINEL"}}}
sources-null~uiEvidence.sources~{"uiEvidence": {"sources": null}}
sources-unknown-name~uiEvidence.sources~{"uiEvidence": {"sources": ["gist", "SENTINEL"]}}
sources-non-string~uiEvidence.sources~{"uiEvidence": {"sources": ["gist", 1]}}
sources-without-gist~uiEvidence.sources~{"uiEvidence": {"sources": ["gallery"]}}
sources-empty~uiEvidence.sources~{"uiEvidence": {"sources": []}}
locales-string~uiEvidence.locales~{"uiEvidence": {"locales": "SENTINEL"}}
locales-null~uiEvidence.locales~{"uiEvidence": {"locales": null}}
locale-underscore~uiEvidence.locales~{"uiEvidence": {"locales": ["SENTINEL_US"]}}
locale-space~uiEvidence.locales~{"uiEvidence": {"locales": ["SENTINEL US"]}}
locale-empty~uiEvidence.locales~{"uiEvidence": {"locales": [""]}}
locale-trailing-newline~uiEvidence.locales~{"uiEvidence": {"locales": ["SENTINEL\n"]}}
locale-regex~uiEvidence.locales~{"uiEvidence": {"locales": [".*"]}}
locale-non-string~uiEvidence.locales~{"uiEvidence": {"locales": [1]}}
unknown-key-misspelled-sources~uiEvidence~{"uiEvidence": {"source": ["SENTINEL", "gist"]}}
unknown-key-beside-valid-ones~uiEvidence~{"uiEvidence": {"sources": ["gist"], "locale": ["SENTINEL"]}}
ROWS

# --- 24. an unusable config path, or no <main>/.git, fails closed -------------------
# Directory, dangling-symlink and ENOTDIR levers hold under root; chmod would not.
mkrepo cfgdir
mkdir -p "${T}/cfgdir/.cenci/config.json" || die_setup "cfgdir"
expect_config_error "case24a config.json is a directory" cfgdir "config.json"
mkrepo dangling
mkdir -p "${T}/dangling/.cenci" || die_setup "dangling"
ln -s "${T}/nowhere" "${T}/dangling/.cenci/config.json" || die_setup "dangling link"
expect_config_error "case24b config.json is a dangling symlink" dangling "config.json"
mkrepo cencifile
printf 'not a directory\n' > "${T}/cencifile/.cenci" || die_setup "cencifile"
expect_config_error "case24c .cenci is not a directory" cencifile ".cenci"
git init -q --separate-git-dir="${T}/separate-store.git" "${T}/separate" || die_setup "separate git dir"
write_config separate "${VELKA_UI}"
expect_config_error "case24d git common dir is not <main>/.git" separate "acceptance-verdict.sh:"
# A bare repository at <dir>/.git has the <main>/.git shape but no main checkout,
# so it would silently fall back to the defaults.
mkrepo barelayout
git -C "${T}/barelayout" -c user.email=test@example.com -c user.name=Test -c commit.gpgsign=false commit -q --allow-empty -m seed || die_setup "commit barelayout"
git -C "${T}/barelayout" worktree add -q "${T}/barelayout/wt" -b wt || die_setup "worktree add barelayout"
git -C "${T}/barelayout" config core.bare true || die_setup "set core.bare"
expect_config_error "case24e bare repository at <dir>/.git" barelayout "bare repository"
expect_config_error "case24f linked worktree of a bare repository" barelayout/wt "bare repository"
# `git config` exits 1 for an unset core.bare, which is not an error.
mkrepo unsetbare "${VELKA_UI}"
git -C "${T}/unsetbare" config --unset core.bare || die_setup "unset core.bare"
with_evidence "${GIST_EN}" "${GIST_IT}"
expect_verdict "case24g unset core.bare reads the config" unsetbare --ui "gallery en-US" "gallery it-IT"

# --- 25. outside a git repository ----------------------------------------------------
write_config outside "${VELKA_UI}"
if git -C "${T}/outside" rev-parse --git-dir >/dev/null 2>&1; then die_setup "outside is inside a repository"; fi
expect_config_error "case25 outside a git repository" outside "acceptance-verdict.sh:"

# --- 26. without a UI flag the config is never read ----------------------------------
write_config bad '{"uiEvidence": '
for fx in bad outside cencifile; do
  for extra in "" "--allow-pending-pr"; do
    # shellcheck disable=SC2086 -- an empty flag must expand to no argument
    run_in "${fx}" "${T}/pass.md" ${extra}
    assert_eq "${rc}" "0" "case26 ${fx} [${extra}] exit"
    assert_eq "${OUT}" "${SUMMARY_PASS}" "case26 ${fx} [${extra}] stdout"
    assert_eq "${ERR}" "" "case26 ${fx} [${extra}] no message"
  done
done

# --- 27. a gist value must be an https URL with a host and a path (#2085) -----------
GIST_OK='Evidence: gist: https://gist.example/a'
for value in 'none' 'TBD' 'n/a' '<url>' 'http://h/a' 'https://host' 'https://host/' \
  'https://h/<gist-id>/a.png' '/tmp/s/list.png' '`https://gist.example/a`' '[shot](https://gist.example/a)'; do
  with_evidence "Evidence: gist: ${value}"
  expect_verdict "case27a gist rejects [${value}]" nokey --ui "gist"
done
for value in 'https://gist.example/a' 'https://gist.github.com/acme/1' 'https://gist.example:8443/a' \
  'https://gist.githubusercontent.com/u/abc/raw/list.png'; do
  with_evidence "Evidence: gist: ${value}"
  expect_verdict "case27b gist accepts [${value}]" nokey --ui
done
with_evidence "${GAL_EN}" "${GAL_IT}" 'Evidence: gist en-US: none' "${GIST_IT}"
expect_verdict "case27c rejected gist value under a locale" velka --ui "gist en-US"

# --- 28. a gallery or capture value: such a URL or an image path --------------------
# Grades <value> once as the capture line and once as the gallery line.
grade_capture_and_gallery() { # <label> <value> <accept|reject>
  local label="$1" value="$2" verdict="$3"
  with_evidence "Evidence: capture: ${value}"
  if [[ "${verdict}" == "accept" ]]; then
    expect_verdict "${label} capture [${value}]" nokey --ui-local
  else
    expect_verdict "${label} capture [${value}]" nokey --ui-local "capture"
  fi
  with_evidence "Evidence: gallery: ${value}" "${GIST_OK}"
  if [[ "${verdict}" == "accept" ]]; then
    expect_verdict "${label} gallery [${value}]" nolocales --ui
  else
    expect_verdict "${label} gallery [${value}]" nolocales --ui "gallery"
  fi
}
for value in 'n/a' 'none' 'TBD' '<path>.png' 'http://h/a.png' '/tmp/a.txt' '/tmp/s/a.PNG' \
  'https://host' '`/tmp/s/a.png`' '[shot](https://h/a.png)' '[shot](/tmp/s/a.png)'; do
  grade_capture_and_gallery "case28a rejects" "${value}" reject
done
for value in 'https://h/a' 'https://host/a.png' '/tmp/s/a.png' '/tmp/s/a.jpg' '/tmp/s/a.jpeg' \
  '/tmp/s/a.webp' '/tmp/s/a.gif' 'shots/a.png'; do
  grade_capture_and_gallery "case28b accepts" "${value}" accept
done
# Intended: the URL form needs "a host and a path", and a query alone is not a
# path, so a Storybook-style gallery link is rejected.
grade_capture_and_gallery "case28c intended: a query is not a path" 'https://host/?path=/story/x' reject
with_evidence 'Evidence: gallery en-US: n/a' "${GAL_IT}" "${GIST_EN}" "${GIST_IT}"
expect_verdict "case28d rejected gallery value under a locale" velka --ui "gallery en-US"
with_evidence 'Evidence: capture en-US: n/a' "${CAP_IT}" "${GAL_EN}" "${GAL_IT}"
expect_verdict "case28e rejected capture value under a locale" velka --ui-local "capture en-US"

# --- 29. the first token is judged; one valid line per source is enough -------------
with_evidence 'Evidence: gist: https://gist.example/a (the list screen)'
expect_verdict "case29a text after a valid URL" nokey --ui
with_evidence 'Evidence: capture: /tmp/s/a.png after the fix'
expect_verdict "case29b text after a valid path" nokey --ui-local
with_evidence 'Evidence: gist: TBD https://gist.example/a'
expect_verdict "case29c a later URL does not rescue the value" nokey --ui "gist"
with_evidence $'Evidence: gist: https://gist.example/a\r'
expect_verdict "case29d CRLF gist line" nokey --ui
with_evidence $'Evidence: capture: /tmp/s/a.png\r'
expect_verdict "case29e CRLF capture path" nokey --ui-local
with_evidence $'Evidence: gist: none\r'
expect_verdict "case29f CRLF rejected value" nokey --ui "gist"
with_evidence 'Evidence: gist: none' "${GIST_OK}"
expect_verdict "case29g invalid line before a valid one" nokey --ui
with_evidence "${GIST_OK}" 'Evidence: gist: none'
expect_verdict "case29h invalid line after a valid one" nokey --ui

# --- 30. a rejected gallery value still voids the no-page line ----------------------
with_evidence 'Evidence: gallery: none' "${NOPAGE}" "${GIST_OK}"
expect_verdict "case30a gallery none beside a no-page line" nolocales --ui "gallery"
with_evidence 'Evidence: gallery en-US: none' "${NOPAGE}" "${GIST_EN}" "${GIST_IT}"
expect_verdict "case30b gallery none beside a no-page line, locales" velka --ui "gallery en-US" "gallery it-IT"

# --- 31. the accepted value form is stated where reviewers and users read it --------
VALUE_FORM='A `gist` value must be an https URL with a host and a path; a `gallery` or `capture` value must be such a URL or a path ending in png, jpg, jpeg, webp or gif.'
for f in "${AGENT}" "${ROLE_TEMPLATE}" "${INSTALLED_ROLE}" "${FLOW_DIR}/skills/configure/references/config-schema.md"; do
  assert_file_has "${f}" "${VALUE_FORM}" "case31a ${f} states the value form"
done
for f in "${AGENT}" "${ROLE_TEMPLATE}" "${INSTALLED_ROLE}"; do
  assert_file_has "${f}" 'without backticks or a Markdown link' "case31b ${f} says the value is written bare"
done

echo "acceptance-verdict.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
