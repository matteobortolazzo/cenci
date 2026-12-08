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
#   7 pending-pr (pre-PR pass): --allow-pending-pr accepts a `pending-pr` status
#     whose Proof cell is `pr-time: "<phrase>"` (phrase a literal substring of the
#     Item cell); pending rows never block, never mask UI evidence, and a table
#     without them is byte-identical with and without the flag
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

# --- 7. pending-pr (pre-PR pass only, behind --allow-pending-pr) ---------------------
# A pending-pr row's Proof cell starts `pr-time: "<phrase>"`, the phrase a verbatim
# substring of the Item cell. The status exists only behind the flag.
PEND1='| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: "on the PR head" |'
PEND2='| 3 | edge case | screenshots embedded in the PR body | pending-pr | pr-time: "the PR body" |'
COV1='| 1 | acceptance criterion | GET returns 200 | covered | tests/api.test.sh::returns 200 |'

# 7a. covered + pending -> pass, pending-pr count on the first line, one pending-pr: line per row
printf '%s\n%s\n%s\n' "${header}" "${COV1}" "${PEND1}" > "${T}/pend-pass.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-pass.md" --allow-pending-pr 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case7a exit"
assert_eq "${OUT}" "covered=1 partial=0 missing=0 unrequested=0 pending-pr=1 verdict=pass
pending-pr: 2 [acceptance criterion] the gates exit 0 on the PR head" "case7a stdout"

# 7b. every non-unrequested row pending (no covered row) -> pass, all rows listed
printf '%s\n%s\n%s\n' "${header}" "${PEND1}" "${PEND2}" > "${T}/pend-all.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-all.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case7b exit"
assert_eq "${OUT}" "covered=0 partial=0 missing=0 unrequested=0 pending-pr=2 verdict=pass
pending-pr: 2 [acceptance criterion] the gates exit 0 on the PR head
pending-pr: 3 [edge case] screenshots embedded in the PR body" "case7b stdout"

# 7c. pending + partial -> fail, blocking names the partial row only, pending line follows it
PART1='| 1 | documentation item | README documents --format | partial | flag added, README not updated |'
printf '%s\n%s\n%s\n' "${header}" "${PART1}" "${PEND1}" > "${T}/pend-partial.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-partial.md" --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case7c exit"
assert_eq "${OUT}" "covered=0 partial=1 missing=0 unrequested=0 pending-pr=1 verdict=fail
blocking: 1 [documentation item] README documents --format -- partial
pending-pr: 2 [acceptance criterion] the gates exit 0 on the PR head" "case7c stdout"
assert_not_contains "${OUT}" "blocking: 2" "case7c pending row is not blocking"

# 7d. pending-pr without the flag -> exit 2 with the existing status message
bash "${SCRIPT}" "${T}/pend-pass.md" >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7d no flag"
assert_contains "$(cat "${T}/err")" "status must be covered|partial|missing|unrequested" "case7d message"

# 7e. malformed pending rows -> exit 2 with the flag
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | on the PR head |\n' "${header}" "${COV1}" > "${T}/pend-noprefix.md"
bash "${SCRIPT}" "${T}/pend-noprefix.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e missing pr-time prefix"
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | — |\n' "${header}" "${COV1}" > "${T}/pend-dash.md"
bash "${SCRIPT}" "${T}/pend-dash.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e placeholder proof"
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: "CI is green" |\n' "${header}" "${COV1}" > "${T}/pend-nosub.md"
bash "${SCRIPT}" "${T}/pend-nosub.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e phrase not a substring of the Item cell"
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: "" |\n' "${header}" "${COV1}" > "${T}/pend-empty.md"
bash "${SCRIPT}" "${T}/pend-empty.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e empty phrase"
# a whitespace-only phrase is a substring of any Item cell with a space, so only the blank check rejects it
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: " " |\n' "${header}" "${COV1}" > "${T}/pend-blank.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-blank.md" --allow-pending-pr 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "2" "case7e whitespace-only phrase exits 2"
assert_eq "${OUT}" "" "case7e whitespace-only phrase prints nothing on stdout"
assert_contains "$(cat "${T}/err")" "pending-pr phrase must not be blank" "case7e whitespace-only phrase die message on stderr"
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: on the PR head |\n' "${header}" "${COV1}" > "${T}/pend-unquoted.md"
bash "${SCRIPT}" "${T}/pend-unquoted.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e unquoted phrase"
# the phrase is a literal substring, never a glob or regex pattern
printf '%s\n%s\n| 2 | acceptance criterion | the gates exit 0 on the PR head | pending-pr | pr-time: "the*head" |\n' "${header}" "${COV1}" > "${T}/pend-glob.md"
bash "${SCRIPT}" "${T}/pend-glob.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7e glob phrase is not a wildcard"

# 7f. an unrequested row cannot be pending -> exit 2
printf '%s\n%s\n| 2 | unrequested | extra CI job on the PR head | pending-pr | pr-time: "the PR head" |\n' "${header}" "${COV1}" > "${T}/pend-unreq.md"
bash "${SCRIPT}" "${T}/pend-unreq.md" --allow-pending-pr >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7f unrequested kind with pending-pr"

# 7g. the flag combines with --ui / --ui-local in either order; both are required exactly once
{ cat "${T}/pend-pass.md"; printf 'Evidence: gallery en-US: /tmp/s/gallery-en-US.png\nEvidence: gallery it-IT: /tmp/s/gallery-it-IT.png\nEvidence: capture en-US: /tmp/s/list-en-US.png\nEvidence: capture it-IT: /tmp/s/list-it-IT.png\n'; } > "${T}/pend-ui-local.md"
{ cat "${T}/pend-pass.md"; printf 'Evidence: gallery en-US: /tmp/s/gallery-en-US.png\nEvidence: gallery it-IT: /tmp/s/gallery-it-IT.png\nEvidence: gist en-US: https://gist.githubusercontent.com/u/abc/raw/list-en-US.png\nEvidence: gist it-IT: https://gist.githubusercontent.com/u/abc/raw/list-it-IT.png\n'; } > "${T}/pend-ui.md"
for order in "--ui-local --allow-pending-pr" "--allow-pending-pr --ui-local"; do
  # shellcheck disable=SC2086 # intentional word splitting of the flag pair
  OUT="$(bash "${SCRIPT}" "${T}/pend-ui-local.md" ${order} 2>/dev/null)"; rc=$?
  assert_eq "${rc}" "0" "case7g [${order}] exit"
  assert_contains "${OUT}" "pending-pr=1 verdict=pass" "case7g [${order}] summary"
done
for order in "--ui --allow-pending-pr" "--allow-pending-pr --ui"; do
  # shellcheck disable=SC2086
  OUT="$(bash "${SCRIPT}" "${T}/pend-ui.md" ${order} 2>/dev/null)"; rc=$?
  assert_eq "${rc}" "0" "case7g [${order}] exit"
  assert_contains "${OUT}" "pending-pr=1 verdict=pass" "case7g [${order}] summary"
done

# 7h. unknown flag, duplicate flag and extra argument -> exit 2
for args in "--bogus" "--allow-pending-pr --bogus" "--bogus --allow-pending-pr" "--allow-pending-pr --allow-pending-pr" "--ui --ui" "--ui --ui-local" "--ui-local --ui" "--ui --allow-pending-pr --ui-local" "--ui --allow-pending-pr --allow-pending-pr" "--allow-pending-pr --ui --extra"; do
  # shellcheck disable=SC2086
  bash "${SCRIPT}" "${T}/pend-pass.md" ${args} >/dev/null 2>"${T}/err"; rc=$?
  assert_eq "${rc}" "2" "case7h [${args}] exits 2"
done

# 7i. a UI ticket's pending rows never mask missing UI evidence
OUT="$(bash "${SCRIPT}" "${T}/pend-pass.md" --ui --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case7i pending row without UI evidence fails"
assert_contains "${OUT}" "pending-pr=1 verdict=fail" "case7i summary"
assert_contains "${OUT}" "ui-evidence-missing: gist en-US" "case7i gist en-US missing"
assert_contains "${OUT}" "ui-evidence-missing: gist it-IT" "case7i gist it-IT missing"
{ cat "${T}/pend-pass.md"; printf 'Evidence: gallery en-US: /tmp/s/gallery-en-US.png\nEvidence: gallery it-IT: /tmp/s/gallery-it-IT.png\n'; } > "${T}/pend-ui-nogist.md"
OUT="$(bash "${SCRIPT}" "${T}/pend-ui-nogist.md" --ui --allow-pending-pr 2>/dev/null)"; rc=$?
assert_eq "${rc}" "1" "case7i gist upload failed: still fails"
assert_contains "${OUT}" "ui-evidence-missing: gist en-US" "case7i upload-failed gist en-US"
assert_not_contains "${OUT}" "ui-evidence-missing: gallery" "case7i present gallery evidence not reported"
# line order: blocking/ui-evidence-missing lines first, pending-pr: lines last
LAST="$(printf '%s\n' "${OUT}" | tail -n 1)"
assert_eq "${LAST}" "pending-pr: 2 [acceptance criterion] the gates exit 0 on the PR head" "case7i pending-pr lines come last"

# 7j. a table with no pending rows is byte-identical (stdout and exit code) with and
# without --allow-pending-pr, over every fixture above (valid and malformed).
for spec in "pass.md:" "missing.md:" "partial.md:" "unreq.md:" "ui-none.md:--ui" "ui-three.md:--ui" "ui-four.md:--ui" "ui-local.md:--ui-local" "ui-local.md:--ui" "ui-none.md:--ui-local" "bad-status.md:" "zero.md:" "nope.md:"; do
  fixture="${spec%%:*}"; mode="${spec#*:}"
  if [[ -n "${mode}" ]]; then
    BASE="$(bash "${SCRIPT}" "${T}/${fixture}" "${mode}" 2>/dev/null)"; base_rc=$?
    FLAGGED="$(bash "${SCRIPT}" "${T}/${fixture}" "${mode}" --allow-pending-pr 2>/dev/null)"; flagged_rc=$?
    REVERSED="$(bash "${SCRIPT}" "${T}/${fixture}" --allow-pending-pr "${mode}" 2>/dev/null)"; reversed_rc=$?
  else
    BASE="$(bash "${SCRIPT}" "${T}/${fixture}" 2>/dev/null)"; base_rc=$?
    FLAGGED="$(bash "${SCRIPT}" "${T}/${fixture}" --allow-pending-pr 2>/dev/null)"; flagged_rc=$?
    REVERSED="${FLAGGED}"; reversed_rc="${flagged_rc}"
  fi
  assert_eq "${FLAGGED}" "${BASE}" "case7j ${spec} stdout identical with the flag"
  assert_eq "${flagged_rc}" "${base_rc}" "case7j ${spec} exit identical with the flag"
  assert_eq "${REVERSED}" "${BASE}" "case7j ${spec} stdout identical with the flag first"
  assert_eq "${reversed_rc}" "${base_rc}" "case7j ${spec} exit identical with the flag first"
  assert_not_contains "${FLAGGED}" "pending-pr" "case7j ${spec} no pending-pr output without pending rows"
done

echo "acceptance-verdict.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
