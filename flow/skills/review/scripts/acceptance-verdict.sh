#!/usr/bin/env bash
# acceptance-verdict.sh -- turns an acceptance reviewer's item table into a
# deterministic pass/fail verdict. Shared by the implement pipeline (Phase 6 + 7
# acceptance review, Phase 9 PR body), the review skill (PR mode) and the close
# skill (parent closure).
#
# Usage:
#   acceptance-verdict.sh <table.md> [--ui | --ui-local] [--allow-pending-pr]
#
# Flags may come in either order; at most one of --ui/--ui-local and at most one
# --allow-pending-pr. An unknown flag, a duplicate or an extra argument exits 2.
#
# <table.md> holds the reviewer's `## Acceptance Review` table. Rows have the
# shape (header and separator rows are ignored):
#   | <n> | <kind> | <item> | <status> | <proof> |
# <status> is exactly one of: covered, partial, missing, unrequested.
#
# --allow-pending-pr (the pipeline's pre-PR pass only) also accepts the status
# `pending-pr`: a criterion whose proof source exists only once the PR is open
# (CI, the PR head, the PR body, the PR's checks). Such a row's <proof> must
# start `pr-time: "<phrase>"`, <phrase> a non-blank verbatim substring of the
# <item> cell, and its <kind> must not be `unrequested`; otherwise exit 2. A
# pending row never blocks. Without the flag `pending-pr` is an unknown status
# (exit 2), so /cenci:review and /cenci:close behave exactly as before.
#
# UI evidence (Velka: a UI ticket's acceptance evidence is the gallery and the
# secret-gist screenshots, each in en-US and it-IT; a diff-only acceptance
# review of a UI ticket is a failure). The table file carries evidence lines
# of the form `Evidence: <source> <locale>: <path-or-url>`:
#   --ui        requires all four of: gallery en-US, gallery it-IT, gist en-US, gist it-IT
#   --ui-local  requires all four of: gallery en-US, gallery it-IT, capture en-US, capture it-IT
#               (the pre-gist form the pipeline uses at Phase 6 + 7, before Phase 9
#               has uploaded the gist; Phase 9 re-runs with --ui after the upload)
#
# Output (stdout, always one line first):
#   covered=<n> partial=<n> missing=<n> unrequested=<n> verdict=pass|fail
# followed, on a fail, by one `blocking: <n> [<kind>] <item> -- <status>` line
# per partial/missing row and one `ui-evidence-missing: <source> <locale>`
# line per absent evidence line. Only when --allow-pending-pr is given and at
# least one row is pending-pr, the first line gains ` pending-pr=<n>` just
# before ` verdict=` and one `pending-pr: <n> [<kind>] <item>` line per pending
# row follows the blocking and ui-evidence-missing lines (pass or fail alike).
# A table with no pending rows prints byte-identical output with or without
# the flag.
#
# Exit codes: 0 pass; 1 fail (any partial or missing row, or missing UI
# evidence under --ui/--ui-local); 2 malformed (unreadable file, zero rows,
# a status outside the allowed values, a malformed pending-pr row, or an
# unknown/duplicate flag -- fail closed, never a pass).
set -uo pipefail

die() { echo "acceptance-verdict.sh: $*" >&2; exit 2; }

TABLE="${1:-}"
[[ -n "${TABLE}" ]] || die "usage: acceptance-verdict.sh <table.md> [--ui | --ui-local] [--allow-pending-pr]"
[[ -r "${TABLE}" ]] || die "table file is not readable: ${TABLE}"
shift
# At most one of --ui/--ui-local and at most one --allow-pending-pr, in either
# order; anything else (unknown flag, duplicate, third argument) is malformed.
MODE=""
ALLOW_PENDING=0
for arg in "$@"; do
  case "${arg}" in
    --ui|--ui-local)
      [[ -z "${MODE}" ]] || die "at most one of --ui or --ui-local may be given"
      MODE="${arg}" ;;
    --allow-pending-pr)
      [[ "${ALLOW_PENDING}" -eq 0 ]] || die "--allow-pending-pr may be given at most once"
      ALLOW_PENDING=1 ;;
    *) die "unknown flag: ${arg} (expected --ui, --ui-local or --allow-pending-pr)" ;;
  esac
done

covered=0; partial=0; missing=0; unrequested=0; pending=0; rows=0
BLOCKING=()
PENDING_LINES=()
PR_TIME_RE='^pr-time: "([^"]+)"'
trim() { local s="$1"; s="${s#"${s%%[![:space:]]*}"}"; s="${s%"${s##*[![:space:]]}"}"; printf '%s' "${s}"; }

while IFS= read -r line || [[ -n "${line}" ]]; do
  [[ "${line}" == \|* ]] || continue
  # Split on unescaped pipes: strip the leading/trailing pipe, then split.
  body="${line#|}"; body="${body%|}"
  IFS='|' read -r -a cells <<< "${body}"
  [[ "${#cells[@]}" -ge 5 ]] || continue
  n="$(trim "${cells[0]}")"
  [[ "${n}" =~ ^[0-9]+$ ]] || continue   # header / separator rows
  kind="$(trim "${cells[1]}")"
  item="$(trim "${cells[2]}")"
  status="$(trim "${cells[3]}")"
  rows=$((rows + 1))
  case "${status}" in
    covered) covered=$((covered + 1)) ;;
    partial) partial=$((partial + 1)); BLOCKING+=("blocking: ${n} [${kind}] ${item} -- partial") ;;
    missing) missing=$((missing + 1)); BLOCKING+=("blocking: ${n} [${kind}] ${item} -- missing") ;;
    unrequested) unrequested=$((unrequested + 1)) ;;
    pending-pr)
      # Pre-PR pass only: without the flag this status is as unknown as any other.
      [[ "${ALLOW_PENDING}" -eq 1 ]] || die "row ${n}: status must be covered|partial|missing|unrequested, got: ${status}"
      [[ "${kind}" != "unrequested" ]] || die "row ${n}: an unrequested row cannot be pending-pr"
      proof="$(trim "${cells[4]}")"
      [[ "${proof}" =~ ${PR_TIME_RE} ]] || die "row ${n}: pending-pr proof must start with: pr-time: \"<phrase>\""
      phrase="${BASH_REMATCH[1]}"
      [[ -n "$(trim "${phrase}")" ]] || die "row ${n}: pending-pr phrase must not be blank"
      [[ "${item}" == *"${phrase}"* ]] || die "row ${n}: pending-pr phrase must be a verbatim substring of the Item cell"
      pending=$((pending + 1))
      PENDING_LINES+=("pending-pr: ${n} [${kind}] ${item}") ;;
    *) die "row ${n}: status must be covered|partial|missing|unrequested, got: ${status}" ;;
  esac
done < "${TABLE}"

[[ "${rows}" -gt 0 ]] || die "zero item rows parsed from ${TABLE} -- an empty review is not a pass"

UI_MISSING=()
if [[ -n "${MODE}" ]]; then
  if [[ "${MODE}" == "--ui" ]]; then
    required=("gallery en-US" "gallery it-IT" "gist en-US" "gist it-IT")
  else
    required=("gallery en-US" "gallery it-IT" "capture en-US" "capture it-IT")
  fi
  for req in "${required[@]}"; do
    if ! grep -qE "^Evidence: ${req}: [^[:space:]]+" "${TABLE}"; then
      UI_MISSING+=("ui-evidence-missing: ${req}")
    fi
  done
fi

verdict=pass
if [[ "${partial}" -gt 0 || "${missing}" -gt 0 || "${#UI_MISSING[@]}" -gt 0 ]]; then
  verdict=fail
fi
PENDING_FIELD=""
[[ "${pending}" -gt 0 ]] && PENDING_FIELD=" pending-pr=${pending}"
echo "covered=${covered} partial=${partial} missing=${missing} unrequested=${unrequested}${PENDING_FIELD} verdict=${verdict}"
for b in "${BLOCKING[@]:-}"; do [[ -n "${b}" ]] && echo "${b}"; done
for u in "${UI_MISSING[@]:-}"; do [[ -n "${u}" ]] && echo "${u}"; done
for p in "${PENDING_LINES[@]:-}"; do [[ -n "${p}" ]] && echo "${p}"; done
[[ "${verdict}" == "pass" ]] && exit 0
exit 1
