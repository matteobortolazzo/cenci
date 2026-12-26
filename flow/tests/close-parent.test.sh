#!/usr/bin/env bash
# Behavioral suite for skills/close/scripts/close-parent.sh -- the "close
# parent" step (Velka's "Closing a split parent requires a coverage review").
# Replays the real script against a recording `gh` stub (fixtures under
# close-parent/) so every refuse/post/create/close branch is exercised end to
# end with zero network. Auto-discovered by scripts/run-checks.sh.
#
# Scenarios:
#   1 an open child -> exit 3, refused, ZERO writes
#   2 not a split parent -> exit 5, zero writes
#   3 a missing + a partial item -> exit 4: review comment posted (banner,
#     table verbatim, marker, read back by id), one new child per gap under
#     the same parent with the parent's milestone, non-lifecycle labels and
#     the item verbatim, linked and verified; parent NOT closed
#   4 full coverage -> exit 0: review posted, parent closed as completed,
#     Implemented created with the board-labels.md color/description and
#     swapped in, state re-read; no child created
#   5 --dry-run -> zero writes
#   6 malformed table -> exit 2, zero writes; a failed link -> exit 2 with
#     the partial state reported, parent left open
#   7 a failing `gh label create` is suppressed -> relabel + close continue
#   8 UI parent, full coverage, no screenshots -> exit 6: review posted and read
#     back (lists the missing evidence), no close, label edit or child
#   9 the same parent with an `Evidence: gist:` line -> closed
#  10 each UI signal alone (`ui:visual-check`, `Browser`, a `### Design Direction`
#     heading, with the template suffix, with CRLF) -> exit 6; a mention that is
#     not that heading closes
#  11 gaps and missing screenshots -> exit 4, gap children, evidence also listed
#  12 --dry-run with missing screenshots -> planned outcome and evidence, zero writes
#  13 two configured locales, one present -> only the missing one is named
#  14 invalid uiEvidence -> exit 2 with the verdict script's message, zero writes
#  15 unusable `labels` or `body` in the parent read -> exit 2, zero writes
#  16 a non-UI parent closes outside a git repository
#  17 a verdict failure with nothing to act on, or an unknown verdict exit code
#     -> exit 2, zero writes
#  18 an already-closed UI parent with missing screenshots -> exit 6, stderr
#     says it stays closed, not "left open"
#  19 a gap row on an unterminated last line still creates its child
#  20 a Design Direction heading at any level and in any case, with an optional
#     trailing colon -> exit 6; `Design Directions` and a mid-sentence mention
#     close
#  21 --ui adds the screenshot requirement to a parent with no signal, and still
#     fails closed on an unusable read
#  22 `gallery` configured: a reasoned no-page line closes; without it exit 6
#     names gallery
#  23 an already-closed parent with gaps -> exit 4, stderr and comment say it is
#     already closed and was not reopened
#  24 a failed gap child creation: exit 2, "left open" only for an open parent
#
# A UI parent is scored against uiEvidence from the main checkout of the working
# directory, so those cases run inside a throwaway repository under ${T}.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "close-parent.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "close-parent.test.sh: failed to resolve flow directory." >&2; exit 2; }
SCRIPT="${FLOW_DIR}/skills/close/scripts/close-parent.sh"
FIX="${SCRIPT_DIR}/close-parent/fixtures"
failures=0
fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_eq() { [[ "$1" == "$2" ]] || fail "$3: expected [$2], got [$1]"; }
assert_contains() { [[ "$1" == *"$2"* ]] || fail "$3: expected to contain [$2], got [$1]"; }
assert_not_contains() { [[ "$1" != *"$2"* ]] || fail "$3: expected NOT to contain [$2]"; }

[[ -r "${SCRIPT}" ]] || { fail "script missing: ${SCRIPT}"; echo "close-parent.test.sh: failures=${failures}"; exit 1; }
command -v jq >/dev/null 2>&1 || { echo "close-parent.test.sh: jq required" >&2; exit 2; }
T="$(mktemp -d)" || { echo "mktemp failed" >&2; exit 2; }
trap 'rm -rf "${T}"' EXIT
mkdir -p "${T}/bin" && cp "${FIX}/gh.stub.sh" "${T}/bin/gh" && chmod +x "${T}/bin/gh"

# run_case <name> <parent-fixture> <review> [extra args...] -- fresh state per case.
# CASE_DIR, when set, is the working directory the script runs from; GH_BIN,
# when set, holds the `gh` to use instead of the recording stub.
run_case() {
  local name="$1" fixture="$2" review="$3"; shift 3
  export GH_STUB_LOG="${T}/${name}.log" GH_STUB_STATE_DIR="${T}/${name}.state" GH_STUB_PARENT_FIXTURE="${fixture}"
  : > "${GH_STUB_LOG}"; rm -rf "${GH_STUB_STATE_DIR}"
  (
    if [[ -n "${CASE_DIR:-}" ]]; then cd "${CASE_DIR}" || exit 97; fi
    PATH="${GH_BIN:-${T}/bin}:${PATH}" TMPDIR="${T}/tmp-${name}" bash "${SCRIPT}" --repo acme/widgets --parent 480 --review "${review}" "$@" > "${T}/${name}.out" 2> "${T}/${name}.err"
  )
  echo $?
}
writes_in() { grep -cE '^(issue comment|issue close|issue edit|api repos/[^ ]+ -X POST|api repos/[^ ]+/comments -F)' "$1" || true; }

# --- fixture repositories -------------------------------------------------------
# Git discovery must stop at ${T}, and nothing inherited may redirect it.
export GIT_CEILING_DIRECTORIES="${T}"
unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR
die_setup() { echo "close-parent.test.sh: fixture setup failed: $1" >&2; exit 2; }
write_config() { # <fixture> <config text>
  mkdir -p "${T}/$1/.cenci" || die_setup "mkdir $1/.cenci"
  printf '%s\n' "$2" > "${T}/$1/.cenci/config.json" || die_setup "write $1 config"
}
mkrepo() { # <fixture> [<config text>]
  git init -q "${T}/$1" || die_setup "git init $1"
  if [[ $# -ge 2 ]]; then write_config "$1" "$2"; fi
}
mkrepo uirepo
mkrepo localesrepo '{ "uiEvidence": { "locales": ["en-US", "it-IT"] } }'
mkrepo badcfgrepo '{ "uiEvidence": { "sources": ["gallery"] } }'
mkdir "${T}/nogit" || die_setup "mkdir nogit"
git -C "${T}/nogit" rev-parse --git-dir >/dev/null 2>&1 && die_setup "nogit is inside a git repository"

# derive_parent <name> <jq filter>: a variant of the all-closed parent at
# ${T}/parent-<name>.json.
derive_parent() {
  jq "$2" "${FIX}/parent-all-closed.json" > "${T}/parent-$1.json" || die_setup "derive parent $1"
}

# --- 1. an open child refuses with zero writes ---------------------------------
rc="$(run_case open "${FIX}/parent-open-child.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "3" "case1 exit"
assert_contains "$(cat "${T}/open.out")" "parent=480 children=2 open=1 outcome=refused-open-children" "case1 outcome line"
assert_contains "$(cat "${T}/open.err")" "open children #482" "case1 names the open child"
assert_eq "$(writes_in "${T}/open.log")" "0" "case1 zero writes"

# --- 2. not a split parent --------------------------------------------------------
rc="$(run_case plain "${FIX}/parent-no-children.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "5" "case2 exit"
assert_eq "$(writes_in "${T}/plain.log")" "0" "case2 zero writes"

# --- 3. gaps: review posted, new children created, parent left open -------------
rc="$(run_case gaps "${FIX}/parent-all-closed.json" "${FIX}/review-gap.md")"
assert_eq "${rc}" "4" "case3 exit"
OUT="$(cat "${T}/gaps.out")"
assert_contains "${OUT}" "covered=1 partial=1 missing=1 unrequested=0 outcome=gaps" "case3 outcome"
assert_contains "${OUT}" "review-comment: 777" "case3 review comment id"
assert_contains "${OUT}" "created: #900 (item 2, missing)" "case3 child for the missing item"
assert_contains "${OUT}" "created: #901 (item 3, partial)" "case3 child for the partial item"
LOG="$(cat "${T}/gaps.log")"
assert_contains "${LOG}" "api repos/acme/widgets/issues/480/comments -F body=@" "case3 comment posted via the comments API"
assert_contains "${LOG}" "api repos/acme/widgets/issues/comments/777 --jq .body" "case3 comment read back by its own id"
assert_contains "${LOG}" "issue edit 900 --repo acme/widgets --parent 480" "case3 first child linked under the same parent"
assert_contains "${LOG}" "issue edit 901 --repo acme/widgets --parent 480" "case3 second child linked under the same parent"
assert_not_contains "${LOG}" "issue close" "case3 parent NOT closed"
COMMENT="$(cat "${T}/gaps.state/comment-777.md")"
assert_contains "${COMMENT}" "> 🤖 **cenci** — split-parent coverage review posted by \`/cenci:close\` (parent closure)." "case3 banner"
assert_contains "${COMMENT}" "| 2 | edge case | An empty list renders the \`No items yet\` placeholder | missing |" "case3 table verbatim"
assert_contains "${COMMENT}" "<!-- cenci-parent-close-review -->" "case3 marker"
assert_contains "${COMMENT}" "1 partial and 1 missing item(s) remain" "case3 comment states the gaps"
P900="$(cat "${T}/gaps.state/payload-900.json")"
assert_eq "$(jq -r '.milestone' <<< "${P900}")" "7" "case3 child inherits the parent's milestone number"
assert_eq "$(jq -c '.labels' <<< "${P900}")" '["area:api"]' "case3 child inherits non-lifecycle labels only (no In Review/Refined)"
assert_contains "$(jq -r '.title' <<< "${P900}")" "Coverage gap: An empty list renders the \`No items yet\` placeholder (parent #480, item 2)" "case3 child title"
assert_contains "$(jq -r '.body' <<< "${P900}")" "Related to #480" "case3 child body backlink"
assert_contains "$(jq -r '.body' <<< "${P900}")" "- [ ] An empty list renders the \`No items yet\` placeholder" "case3 child carries the item verbatim as its criterion"
assert_contains "$(jq -r '.body' <<< "${P900}")" "- Verdict: missing" "case3 child records the verdict"
assert_contains "$(jq -r '.body' <<< "$(cat "${T}/gaps.state/payload-901.json")")" "- Verdict: partial" "case3 partial child records its verdict"
assert_contains "$(cat "${T}/gaps.err")" "#480 left open -- 2 new child(ren) created" "case3 stderr summary"

# --- 4. full coverage closes the parent ---------------------------------------------
rc="$(run_case full "${FIX}/parent-all-closed.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "0" "case4 exit"
OUT="$(cat "${T}/full.out")"
assert_contains "${OUT}" "covered=3 partial=0 missing=0 unrequested=0 outcome=close" "case4 outcome"
assert_contains "${OUT}" "closed: #480" "case4 closed line"
LOG="$(cat "${T}/full.log")"
assert_contains "${LOG}" "issue close 480 --repo acme/widgets --reason completed" "case4 closed as completed"
assert_contains "${LOG}" "issue edit 480 --repo acme/widgets --add-label Implemented --remove-label In Review" "case4 Implemented swapped in"
assert_contains "${LOG}" "label create Implemented --repo acme/widgets --color 6F42C1 --description PR merged — done" "case4 Implemented created with the board-labels.md table's color and description (em dash byte-for-byte)"
assert_contains "${LOG}" "issue view 480 --repo acme/widgets --json state --jq .state" "case4 state re-read after closing"
assert_not_contains "${LOG}" "issues -X POST" "case4 no child created"
assert_contains "$(cat "${T}/full.state/comment-777.md")" "Closing the parent." "case4 review comment says closing"
# ordering: the review comment precedes the close
cpos="$(grep -n 'comments -F body=@' "${T}/full.log" | head -1 | cut -d: -f1)"; kpos="$(grep -n '^issue close' "${T}/full.log" | head -1 | cut -d: -f1)"
[[ -n "${cpos}" && -n "${kpos}" && "${cpos}" -lt "${kpos}" ]] || fail "case4 the review comment must be posted before the close (comment@${cpos:-none}, close@${kpos:-none})"

# --- 5. dry run performs zero writes -----------------------------------------------------
rc="$(run_case dry "${FIX}/parent-all-closed.json" "${FIX}/review-gap.md" --dry-run)"
assert_eq "${rc}" "0" "case5 exit"
assert_contains "$(cat "${T}/dry.out")" "outcome=dry-run-gaps" "case5 outcome"
assert_eq "$(writes_in "${T}/dry.log")" "0" "case5 zero writes"

# --- 6. malformed table / failed link fail closed -------------------------------------------
printf '| # | Kind | Item | Status | Proof |\n|---|---|---|---|---|\n| 1 | edge case | x | done | y |\n' > "${T}/bad.md"
rc="$(run_case bad "${FIX}/parent-all-closed.json" "${T}/bad.md")"
assert_eq "${rc}" "2" "case6a malformed table exits 2"
assert_eq "$(writes_in "${T}/bad.log")" "0" "case6a zero writes"
assert_contains "$(cat "${T}/bad.err")" "the coverage review could not be scored:" "case6a neutral message"
assert_contains "$(cat "${T}/bad.err")" "acceptance-verdict.sh: row 1: status must be" "case6a passes on the verdict script's message"
export GH_STUB_FAIL_PATTERN="issue edit 900 --repo acme/widgets --parent 480"
rc="$(run_case linkfail "${FIX}/parent-all-closed.json" "${FIX}/review-gap.md")"
unset GH_STUB_FAIL_PATTERN
assert_eq "${rc}" "2" "case6b failed link exits 2"
assert_contains "$(cat "${T}/linkfail.err")" "linking #900 as a sub-issue of #480 failed" "case6b names the failed link"
assert_contains "$(cat "${T}/linkfail.err")" "gh issue edit 900 --repo acme/widgets --parent 480" "case6b hands the user the manual link command"
assert_not_contains "$(cat "${T}/linkfail.log")" "issue close" "case6b parent left open"

# --- 7. a failed Implemented label create is suppressed; relabel and close continue ---
export GH_STUB_FAIL_PATTERN="label create"
rc="$(run_case labelfail "${FIX}/parent-all-closed.json" "${FIX}/review-full.md")"
unset GH_STUB_FAIL_PATTERN
assert_eq "${rc}" "0" "case7 a failed label create does not fail the close"
assert_contains "$(cat "${T}/labelfail.out")" "closed: #480" "case7 closed line"
LOG="$(cat "${T}/labelfail.log")"
assert_contains "${LOG}" "label create Implemented --repo acme/widgets" "case7 the label create was attempted"
assert_contains "${LOG}" "issue edit 480 --repo acme/widgets --add-label Implemented --remove-label In Review" "case7 relabel still runs after the failed create"
assert_contains "${LOG}" "issue close 480 --repo acme/widgets --reason completed" "case7 parent still closed"

# --- 8. a UI parent with full coverage and no screenshots stays open -------------
derive_parent ui-label '.labels += [{"name":"ui:visual-check"}]'
rc="$(CASE_DIR="${T}/uirepo" run_case held "${T}/parent-ui-label.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "6" "case8 exit"
OUT="$(cat "${T}/held.out")"
assert_contains "${OUT}" "covered=3 partial=0 missing=0 unrequested=0 outcome=evidence-missing" "case8 outcome"
assert_contains "${OUT}" "ui-evidence-missing: gist" "case8 names the missing evidence"
assert_contains "${OUT}" "review-comment: 777" "case8 review comment id"
outcome_line="$(grep -n 'outcome=evidence-missing' "${T}/held.out" | head -1 | cut -d: -f1)"
evidence_line="$(grep -n '^ui-evidence-missing: gist' "${T}/held.out" | head -1 | cut -d: -f1)"
[[ -n "${outcome_line}" && -n "${evidence_line}" && "${outcome_line}" -lt "${evidence_line}" ]] \
  || fail "case8 the evidence line must follow the outcome line (outcome@${outcome_line:-none}, evidence@${evidence_line:-none})"
LOG="$(cat "${T}/held.log")"
assert_eq "$(writes_in "${T}/held.log")" "1" "case8 the review comment is the only write"
assert_contains "${LOG}" "api repos/acme/widgets/issues/480/comments -F body=@" "case8 comment posted"
assert_contains "${LOG}" "api repos/acme/widgets/issues/comments/777 --jq .body" "case8 comment read back by its own id"
assert_not_contains "${LOG}" "issue close" "case8 parent NOT closed"
assert_not_contains "${LOG}" "issue edit" "case8 no label edit or link"
assert_not_contains "${LOG}" "label create" "case8 no label created"
assert_not_contains "${LOG}" "issues -X POST" "case8 no child created"
COMMENT="$(cat "${T}/held.state/comment-777.md" 2>/dev/null)"
assert_contains "${COMMENT}" "> 🤖 **cenci** — split-parent coverage review posted by \`/cenci:close\` (parent closure)." "case8 banner"
assert_contains "${COMMENT}" "<!-- cenci-parent-close-review -->" "case8 marker"
assert_contains "${COMMENT}" "#480 is **not** closed by this review" "case8 comment says the parent is not closed"
assert_contains "${COMMENT}" "ui-evidence-missing: gist" "case8 comment lists the missing evidence"
assert_contains "${COMMENT}" "| 2 | edge case | An empty list renders the \`No items yet\` placeholder | covered |" "case8 table verbatim"
assert_not_contains "${COMMENT}" "0 partial and 0 missing" "case8 comment does not report empty gaps"
assert_not_contains "${COMMENT}" "Closing the parent." "case8 comment does not announce a close"
assert_contains "$(cat "${T}/held.err")" "#480" "case8 stderr names the parent"
assert_contains "$(cat "${T}/held.err")" "screenshots" "case8 stderr says how to recover"

# --- 9. the same UI parent with evidence is closed -------------------------------
{ cat "${FIX}/review-full.md" && printf '\nEvidence: gist: https://gist.github.com/acme/1\n'; } > "${T}/review-evidence.md" || die_setup "write review-evidence.md"
rc="$(CASE_DIR="${T}/uirepo" run_case shown "${T}/parent-ui-label.json" "${T}/review-evidence.md")"
assert_eq "${rc}" "0" "case9 exit"
assert_contains "$(cat "${T}/shown.out")" "outcome=close" "case9 outcome"
assert_contains "$(cat "${T}/shown.out")" "closed: #480" "case9 closed line"
assert_contains "$(cat "${T}/shown.log")" "issue close 480 --repo acme/widgets --reason completed" "case9 closed as completed"

# --- 10. each UI signal alone ----------------------------------------------------
derive_parent ui-browser '.labels += [{"name":"Browser"}]'
derive_parent ui-heading '.body = "### Goal\nx\n\n### Design Direction\nUse cards.\n"'
derive_parent ui-suffix '.body = "### Goal\nx\n\n### Design Direction (if isFrontend)\nUse cards.\n"'
derive_parent ui-crlf '.body = "### Goal\r\nx\r\n\r\n### Design Direction\r\nUse cards.\r\n"'
for signal in ui-browser ui-heading ui-suffix ui-crlf; do
  rc="$(CASE_DIR="${T}/uirepo" run_case "${signal}" "${T}/parent-${signal}.json" "${FIX}/review-full.md")"
  assert_eq "${rc}" "6" "case10 ${signal} exit"
  assert_contains "$(cat "${T}/${signal}.out")" "outcome=evidence-missing" "case10 ${signal} outcome"
  assert_not_contains "$(cat "${T}/${signal}.log")" "issue close" "case10 ${signal} parent NOT closed"
done
derive_parent ui-mention '.body = "The Design Direction is settled.\nSee the ### Design Direction notes.\n\n### Design Directions\nNone.\n"'
rc="$(CASE_DIR="${T}/uirepo" run_case mention "${T}/parent-ui-mention.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "0" "case10 a mention is not the heading"
assert_contains "$(cat "${T}/mention.out")" "closed: #480" "case10 mention parent closed"

# --- 11. gaps and missing screenshots together -----------------------------------
rc="$(CASE_DIR="${T}/uirepo" run_case mixed "${T}/parent-ui-label.json" "${FIX}/review-gap.md")"
assert_eq "${rc}" "4" "case11 exit"
OUT="$(cat "${T}/mixed.out")"
assert_contains "${OUT}" "covered=1 partial=1 missing=1 unrequested=0 outcome=gaps" "case11 outcome"
assert_contains "${OUT}" "ui-evidence-missing: gist" "case11 stdout names the missing evidence"
assert_contains "${OUT}" "created: #900 (item 2, missing)" "case11 first gap child"
assert_contains "${OUT}" "created: #901 (item 3, partial)" "case11 second gap child"
COMMENT="$(cat "${T}/mixed.state/comment-777.md")"
assert_contains "${COMMENT}" "1 partial and 1 missing item(s) remain" "case11 comment states the gaps"
assert_contains "${COMMENT}" "ui-evidence-missing: gist" "case11 comment names the missing evidence"
assert_contains "$(cat "${T}/mixed.err")" "screenshots" "case11 stderr mentions the screenshots"
assert_not_contains "$(cat "${T}/mixed.log")" "issue close" "case11 parent NOT closed"

# --- 12. dry run with missing screenshots ----------------------------------------
rc="$(CASE_DIR="${T}/uirepo" run_case dryheld "${T}/parent-ui-label.json" "${FIX}/review-full.md" --dry-run)"
assert_eq "${rc}" "0" "case12 exit"
assert_contains "$(cat "${T}/dryheld.out")" "outcome=dry-run-evidence-missing" "case12 outcome"
assert_contains "$(cat "${T}/dryheld.out")" "ui-evidence-missing: gist" "case12 names the missing evidence"
assert_eq "$(writes_in "${T}/dryheld.log")" "0" "case12 zero writes"
assert_not_contains "$(cat "${T}/dryheld.log")" "label create" "case12 no label created"
rc="$(CASE_DIR="${T}/uirepo" run_case drymixed "${T}/parent-ui-label.json" "${FIX}/review-gap.md" --dry-run)"
assert_eq "${rc}" "0" "case12 mixed exit"
assert_contains "$(cat "${T}/drymixed.out")" "outcome=dry-run-gaps" "case12 mixed outcome"
assert_contains "$(cat "${T}/drymixed.out")" "ui-evidence-missing: gist" "case12 mixed names the missing evidence"
assert_eq "$(writes_in "${T}/drymixed.log")" "0" "case12 mixed zero writes"

# --- 13. two locales, one present ------------------------------------------------
{ cat "${FIX}/review-full.md" && printf '\nEvidence: gist en-US: https://gist.github.com/acme/2\n'; } > "${T}/review-one-locale.md" || die_setup "write review-one-locale.md"
rc="$(CASE_DIR="${T}/localesrepo" run_case locales "${T}/parent-ui-label.json" "${T}/review-one-locale.md")"
assert_eq "${rc}" "6" "case13 exit"
assert_contains "$(cat "${T}/locales.out")" "ui-evidence-missing: gist it-IT" "case13 names the missing locale"
assert_not_contains "$(cat "${T}/locales.out")" "ui-evidence-missing: gist en-US" "case13 stdout omits the present locale"
COMMENT="$(cat "${T}/locales.state/comment-777.md" 2>/dev/null)"
assert_contains "${COMMENT}" "ui-evidence-missing: gist it-IT" "case13 comment names the missing locale"
assert_not_contains "${COMMENT}" "ui-evidence-missing: gist en-US" "case13 comment omits the present locale"

# --- 14. an invalid uiEvidence value is not a malformed table --------------------
rc="$(CASE_DIR="${T}/badcfgrepo" run_case badcfg "${T}/parent-ui-label.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "2" "case14 exit"
assert_eq "$(writes_in "${T}/badcfg.log")" "0" "case14 zero writes"
assert_contains "$(cat "${T}/badcfg.err")" "uiEvidence.sources must include gist" "case14 carries the verdict script's message"
assert_not_contains "$(cat "${T}/badcfg.err")" "malformed" "case14 does not blame the review table"

# --- 15. an unusable parent read never scores as non-UI --------------------------
derive_parent labels-string '.labels = "ui:visual-check"'
derive_parent labels-noname '.labels = [{"name":null}]'
derive_parent body-null '.body = null'
derive_parent body-absent 'del(.body)'
for badread in labels-string labels-noname body-null body-absent; do
  rc="$(run_case "${badread}" "${T}/parent-${badread}.json" "${FIX}/review-full.md")"
  assert_eq "${rc}" "2" "case15 ${badread} exit"
  assert_eq "$(writes_in "${T}/${badread}.log")" "0" "case15 ${badread} zero writes"
done

# --- 16. a non-UI parent needs no repository -------------------------------------
rc="$(CASE_DIR="${T}/nogit" run_case nogitcase "${FIX}/parent-all-closed.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "0" "case16 exit"
assert_contains "$(cat "${T}/nogitcase.out")" "closed: #480" "case16 closed line"

# --- 17. an unexplained or unknown verdict result fails closed -------------------
# A copy of the script beside a stand-in verdict script, which it resolves
# relative to its own directory.
mkdir -p "${T}/tree/skills/close/scripts" "${T}/tree/skills/review/scripts" || die_setup "mkdir tree"
cp "${SCRIPT}" "${T}/tree/skills/close/scripts/close-parent.sh" || die_setup "copy close-parent.sh"
for fake_rc in 1 3; do
  printf 'echo "covered=3 partial=0 missing=0 unrequested=0 verdict=fail"\nexit %s\n' "${fake_rc}" > "${T}/tree/skills/review/scripts/acceptance-verdict.sh" || die_setup "write stand-in verdict"
  rc="$(SCRIPT="${T}/tree/skills/close/scripts/close-parent.sh" run_case "verdict${fake_rc}" "${FIX}/parent-all-closed.json" "${FIX}/review-full.md")"
  assert_eq "${rc}" "2" "case17 verdict exit ${fake_rc}"
  assert_eq "$(writes_in "${T}/verdict${fake_rc}.log")" "0" "case17 verdict exit ${fake_rc} zero writes"
done

# --- 18. an already-closed UI parent missing screenshots is not called open -----
derive_parent ui-closed '.labels += [{"name":"ui:visual-check"}] | .state = "CLOSED"'
rc="$(CASE_DIR="${T}/uirepo" run_case uiclosed "${T}/parent-ui-closed.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "6" "case18 exit"
ERR="$(cat "${T}/uiclosed.err")"
assert_contains "${ERR}" "#480 is already closed and was not reopened" "case18 stderr says the parent stays closed"
assert_contains "${ERR}" "still lacks the required screenshots" "case18 stderr says what is missing"
assert_not_contains "${ERR}" "left open" "case18 stderr does not claim the parent is open"
assert_eq "$(writes_in "${T}/uiclosed.log")" "1" "case18 the review comment is the only write"
assert_not_contains "$(cat "${T}/uiclosed.log")" "issue reopen" "case18 parent not reopened"

# --- 19. a gap row without a final newline still gets its child -----------------
printf '| # | Kind | Item | Status | Proof |\n|---|---|---|---|---|\n| 1 | edge case | first | covered | y |\n| 2 | edge case | the unterminated item | missing | none |' > "${T}/review-unterminated.md" || die_setup "write review-unterminated.md"
rc="$(run_case unterminated "${FIX}/parent-all-closed.json" "${T}/review-unterminated.md")"
assert_eq "${rc}" "4" "case19 exit"
assert_contains "$(cat "${T}/unterminated.out")" "created: #900 (item 2, missing)" "case19 child for the unterminated last row"

# --- 20. the Design Direction heading at any level and case (#2085) --------------
derive_parent dd-colon '.body = "### Goal\nx\n\n### Design Direction:\nUse cards.\n"'
derive_parent dd-h2 '.body = "### Goal\nx\n\n## Design Direction\nUse cards.\n"'
derive_parent dd-lower '.body = "### Goal\nx\n\n### design direction\nUse cards.\n"'
derive_parent dd-h6-crlf '.body = "### Goal\r\nx\r\n\r\n###### DESIGN DIRECTION:\r\nUse cards.\r\n"'
for signal in dd-colon dd-h2 dd-lower dd-h6-crlf; do
  rc="$(CASE_DIR="${T}/uirepo" run_case "${signal}" "${T}/parent-${signal}.json" "${FIX}/review-full.md")"
  assert_eq "${rc}" "6" "case20 ${signal} exit"
  assert_contains "$(cat "${T}/${signal}.out")" "ui-evidence-missing: gist" "case20 ${signal} names the missing evidence"
  assert_not_contains "$(cat "${T}/${signal}.log")" "issue close" "case20 ${signal} parent NOT closed"
done
derive_parent dd-plural '.body = "### Goal\nx\n\n### design directions\nNone.\n\n## Design Directions:\nNone.\n"'
derive_parent dd-midsentence '.body = "### Goal\nWe keep the design direction as it is.\nThe ## Design Direction: notes are settled.\n"'
for signal in dd-plural dd-midsentence; do
  rc="$(CASE_DIR="${T}/uirepo" run_case "${signal}" "${T}/parent-${signal}.json" "${FIX}/review-full.md")"
  assert_eq "${rc}" "0" "case20 ${signal} is not a UI parent"
  assert_contains "$(cat "${T}/${signal}.out")" "closed: #480" "case20 ${signal} parent closed"
done

# --- 21. --ui adds the requirement to a parent with no signal --------------------
rc="$(CASE_DIR="${T}/uirepo" run_case flagui "${FIX}/parent-all-closed.json" "${FIX}/review-full.md" --ui)"
assert_eq "${rc}" "6" "case21 --ui exit"
assert_contains "$(cat "${T}/flagui.out")" "outcome=evidence-missing" "case21 --ui outcome"
assert_contains "$(cat "${T}/flagui.out")" "ui-evidence-missing: gist" "case21 --ui names the missing evidence"
assert_not_contains "$(cat "${T}/flagui.log")" "issue close" "case21 --ui parent NOT closed"
rc="$(CASE_DIR="${T}/uirepo" run_case noflag "${FIX}/parent-all-closed.json" "${FIX}/review-full.md")"
assert_eq "${rc}" "0" "case21 the same parent without --ui exit"
assert_contains "$(cat "${T}/noflag.out")" "closed: #480" "case21 the same parent without --ui closes"
rc="$(CASE_DIR="${T}/uirepo" run_case flagshown "${FIX}/parent-all-closed.json" "${T}/review-evidence.md" --ui)"
assert_eq "${rc}" "0" "case21 --ui with evidence exit"
assert_contains "$(cat "${T}/flagshown.out")" "closed: #480" "case21 --ui with evidence closes"
rc="$(CASE_DIR="${T}/uirepo" run_case flagbadread "${T}/parent-labels-string.json" "${FIX}/review-full.md" --ui)"
assert_eq "${rc}" "2" "case21 --ui unusable read exit"
assert_contains "$(cat "${T}/flagbadread.err")" "no usable labels or body" "case21 --ui still fails closed on an unusable read"
assert_eq "$(writes_in "${T}/flagbadread.log")" "0" "case21 --ui unusable read zero writes"

# --- 22. gallery configured: the no-page waiver ----------------------------------
mkrepo galleryrepo '{ "uiEvidence": { "sources": ["gallery", "gist"] } }'
{ cat "${T}/review-evidence.md" && printf 'Evidence: no gallery page: the items list has no gallery page\n'; } > "${T}/review-waiver.md" || die_setup "write review-waiver.md"
rc="$(CASE_DIR="${T}/galleryrepo" run_case waiver "${T}/parent-ui-label.json" "${T}/review-waiver.md")"
assert_eq "${rc}" "0" "case22 reasoned waiver exit"
assert_contains "$(cat "${T}/waiver.out")" "closed: #480" "case22 reasoned waiver closes"
rc="$(CASE_DIR="${T}/galleryrepo" run_case nowaiver "${T}/parent-ui-label.json" "${T}/review-evidence.md")"
assert_eq "${rc}" "6" "case22 no gallery evidence exit"
assert_contains "$(cat "${T}/nowaiver.out")" "ui-evidence-missing: gallery" "case22 names gallery"
assert_not_contains "$(cat "${T}/nowaiver.out")" "ui-evidence-missing: gist" "case22 the gist line is accepted"
assert_not_contains "$(cat "${T}/nowaiver.log")" "issue close" "case22 parent NOT closed"

# --- 23. an already-closed parent with gaps is not called open -------------------
ALREADY_CLOSED="#480 is already closed and was not reopened"
derive_parent closed-gaps '.state = "CLOSED"'
rc="$(run_case closedgaps "${T}/parent-closed-gaps.json" "${FIX}/review-gap.md")"
assert_eq "${rc}" "4" "case23 exit"
ERR="$(cat "${T}/closedgaps.err")"
COMMENT="$(cat "${T}/closedgaps.state/comment-777.md" 2>/dev/null)"
assert_contains "${ERR}" "${ALREADY_CLOSED}" "case23 stderr says the parent stays closed"
assert_contains "${COMMENT}" "${ALREADY_CLOSED}" "case23 comment says the parent stays closed"
assert_contains "${COMMENT}" "1 partial and 1 missing item(s) remain" "case23 comment still states the gaps"
for forbidden in "left open" "is **not** closed"; do
  assert_not_contains "${ERR}" "${forbidden}" "case23 stderr"
  assert_not_contains "${COMMENT}" "${forbidden}" "case23 comment"
done
assert_contains "$(cat "${T}/closedgaps.out")" "created: #900 (item 2, missing)" "case23 gap child still created"
assert_not_contains "$(cat "${T}/closedgaps.log")" "issue close" "case23 no close"
assert_not_contains "$(cat "${T}/closedgaps.log")" "issue reopen" "case23 parent not reopened"
assert_contains "$(cat "${T}/gaps.state/comment-777.md")" "#480 is **not** closed" "case23 an open parent's comment still says it is not closed"

# --- 24. a failed gap child creation ---------------------------------------------
# A second stand-in `gh` whose issue create answers with no number.
mkdir -p "${T}/bin-nonum" || die_setup "mkdir bin-nonum"
printf '#!/usr/bin/env bash\ncase "$*" in *"issues -X POST"*) echo not-a-number; exit 0 ;; esac\nexec "%s" "$@"\n' "${T}/bin/gh" > "${T}/bin-nonum/gh" || die_setup "write bin-nonum/gh"
chmod +x "${T}/bin-nonum/gh" || die_setup "chmod bin-nonum/gh"
# <label>~<parent fixture>
while IFS='~' read -r label fixture; do
  export GH_STUB_FAIL_PATTERN="issues -X POST"
  rc="$(run_case "createfail-${label}" "${fixture}" "${FIX}/review-gap.md")"
  unset GH_STUB_FAIL_PATTERN
  assert_eq "${rc}" "2" "case24 ${label} failed create exit"
  assert_contains "$(cat "${T}/createfail-${label}.err")" "creating the gap child for item 2 failed" "case24 ${label} failed create message"
  rc="$(GH_BIN="${T}/bin-nonum" run_case "nonum-${label}" "${fixture}" "${FIX}/review-gap.md")"
  assert_eq "${rc}" "2" "case24 ${label} unnumbered create exit"
  assert_contains "$(cat "${T}/nonum-${label}.err")" "returned no numeric number" "case24 ${label} unnumbered create message"
done <<ROWS
open~${FIX}/parent-all-closed.json
closed~${T}/parent-closed-gaps.json
ROWS
for case_name in createfail-open nonum-open; do
  assert_contains "$(cat "${T}/${case_name}.err")" "parent #480 left open" "case24 ${case_name} says the parent is left open"
done
for case_name in createfail-closed nonum-closed; do
  assert_contains "$(cat "${T}/${case_name}.err")" "${ALREADY_CLOSED}" "case24 ${case_name} says the parent stays closed"
  assert_not_contains "$(cat "${T}/${case_name}.err")" "left open" "case24 ${case_name} does not claim the parent is open"
done

echo "close-parent.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
