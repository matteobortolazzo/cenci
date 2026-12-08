#!/usr/bin/env bash
# acceptance-verdict.sh -- turns an acceptance reviewer's item table into a
# deterministic pass/fail verdict. Shared by the implement pipeline (Phase 6 + 7
# acceptance review, Phase 9 PR body), the review skill (PR mode) and the close
# skill (parent closure).
#
# Usage:
#   acceptance-verdict.sh <table.md> [--ui | --ui-local] [--allow-pending-pr]
#
# Flags follow the table path in any order; at most one of --ui / --ui-local
# and at most one --allow-pending-pr. Anything else (a repeat, both mode flags,
# an unknown flag) is malformed.
#
# <table.md> holds the reviewer's `## Acceptance Review` table. Rows have the
# shape (header and separator rows are ignored):
#   | <n> | <kind> | <item> | <status> | <proof> |
# <status> is exactly one of: covered, partial, missing, unrequested, pending-pr.
#
# pending-pr (only valid with --allow-pending-pr, the implement pipeline's
# pre-PR pass): the row's own text names a proof source that exists only after
# the PR is opened (CI, the PR head, the PR body, the PR's checks). It never
# fails the verdict on its own and is listed on a `pending-pr:` line. The row
# must carry, as the start of its Proof cell, `pr-time: "<phrase>"`, where
# <phrase> is a non-blank, verbatim (fixed-string) substring of its Item cell;
# a row of Kind `unrequested` cannot be pending-pr. Without --allow-pending-pr
# a pending-pr row is malformed: /cenci:review PR mode and parent closure never
# pass the flag, so they grade every row for real.
#
# UI evidence (Velka: a UI ticket's acceptance evidence is the gallery and the
# secret-gist screenshots, each in en-US and it-IT; a diff-only acceptance
# review of a UI ticket is a failure). The table file carries evidence lines
# of the form `Evidence: <source> <locale>: <path-or-url>`:
#   --ui        requires all four of: gallery en-US, gallery it-IT, gist en-US, gist it-IT
#   --ui-local  requires all four of: gallery en-US, gallery it-IT, capture en-US, capture it-IT
#               (the pre-gist form the pipeline uses at Phase 6 + 7, before Phase 9
#               has uploaded the gist; Phase 9 re-runs with --ui after the upload)
# Pending rows never mask missing UI evidence.
#
# Output (stdout, always one line first):
#   covered=<n> partial=<n> missing=<n> unrequested=<n> verdict=pass|fail
# When at least one pending-pr row exists the line gains `pending-pr=<n>`
# immediately before `verdict=`; a table without pending-pr rows prints the
# same bytes with or without --allow-pending-pr. The first line is followed,
# on a fail, by one `blocking: <n> [<kind>] <item> -- <status>` line per
# partial/missing row and one `ui-evidence-missing: <source> <locale>` line per
# absent evidence line, then (pass or fail) by one `pending-pr: <n> [<kind>]
# <item>` line per pending-pr row.
#
# Exit codes: 0 pass; 1 fail (any partial or missing row, or missing UI
# evidence under --ui/--ui-local); 2 malformed (unreadable file, zero rows,
# a status outside the allowed values, a pending-pr row without the flag, with
# a bad Proof cell, or of Kind unrequested, or a bad flag -- fail closed, never
# a pass).
set -uo pipefail

die() { echo "acceptance-verdict.sh: $*" >&2; exit 2; }

USAGE="usage: acceptance-verdict.sh <table.md> [--ui | --ui-local] [--allow-pending-pr]"
TABLE="${1:-}"
[[ -n "${TABLE}" ]] || die "${USAGE}"
[[ -r "${TABLE}" ]] || die "table file is not readable: ${TABLE}"
shift
MODE=""; ALLOW_PENDING=0
for flag in "$@"; do
  case "${flag}" in
    --ui|--ui-local)
      [[ -z "${MODE}" ]] || die "at most one of --ui / --ui-local, got a second: ${flag} (${USAGE})"
      MODE="${flag}" ;;
    --allow-pending-pr)
      [[ "${ALLOW_PENDING}" -eq 0 ]] || die "--allow-pending-pr given twice (${USAGE})"
      ALLOW_PENDING=1 ;;
    *) die "unknown flag: ${flag} (${USAGE})" ;;
  esac
done

covered=0; partial=0; missing=0; unrequested=0; pendingpr=0; rows=0
BLOCKING=(); PENDING=()
trim() { local s="$1"; s="${s#"${s%%[![:space:]]*}"}"; s="${s%"${s##*[![:space:]]}"}"; printf '%s' "${s}"; }

# check_pending_row <n> <kind> <item> <proof>: dies unless the row may be pending-pr.
check_pending_row() {
  local n="$1" kind="$2" item="$3" proof="$4" prefix='pr-time: "' rest phrase
  [[ "${ALLOW_PENDING}" -eq 1 ]] || die "row ${n}: pending-pr is only valid with --allow-pending-pr (the pipeline's pre-PR pass); grade the row covered|partial|missing"
  [[ "${kind}" != "unrequested" ]] || die "row ${n}: an unrequested row cannot be pending-pr"
  [[ "${proof}" == "${prefix}"* ]] || die "row ${n}: a pending-pr Proof cell must start with pr-time: \"<phrase>\""
  rest="${proof#"${prefix}"}"
  [[ "${rest}" == *'"'* ]] || die "row ${n}: pending-pr Proof cell has an unterminated pr-time phrase"
  phrase="${rest%%\"*}"
  [[ -n "$(trim "${phrase}")" ]] || die "row ${n}: pending-pr Proof cell has a blank pr-time phrase"
  # Quoted pattern inside [[ ]] is a literal substring match, never a glob or regex.
  [[ "${item}" == *"${phrase}"* ]] || die "row ${n}: pr-time phrase is not a verbatim substring of the Item cell"
}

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
  proof="$(trim "${cells[4]}")"
  rows=$((rows + 1))
  case "${status}" in
    covered) covered=$((covered + 1)) ;;
    partial) partial=$((partial + 1)); BLOCKING+=("blocking: ${n} [${kind}] ${item} -- partial") ;;
    missing) missing=$((missing + 1)); BLOCKING+=("blocking: ${n} [${kind}] ${item} -- missing") ;;
    unrequested) unrequested=$((unrequested + 1)) ;;
    pending-pr)
      check_pending_row "${n}" "${kind}" "${item}" "${proof}"
      pendingpr=$((pendingpr + 1)); PENDING+=("pending-pr: ${n} [${kind}] ${item}") ;;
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
if [[ "${pendingpr}" -gt 0 ]]; then
  PENDING_FIELD=" pending-pr=${pendingpr}"
fi
echo "covered=${covered} partial=${partial} missing=${missing} unrequested=${unrequested}${PENDING_FIELD} verdict=${verdict}"
for b in "${BLOCKING[@]:-}"; do [[ -n "${b}" ]] && echo "${b}"; done
for u in "${UI_MISSING[@]:-}"; do [[ -n "${u}" ]] && echo "${u}"; done
for p in "${PENDING[@]:-}"; do [[ -n "${p}" ]] && echo "${p}"; done
[[ "${verdict}" == "pass" ]] && exit 0
exit 1
