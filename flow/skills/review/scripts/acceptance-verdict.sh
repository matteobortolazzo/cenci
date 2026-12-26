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
# UI evidence (a diff-only acceptance review of a UI ticket is a failure). The
# table file carries evidence lines of the form
# `Evidence: <source> <locale>: <path-or-url>` (` <locale>` may be left out when
# no locales are configured).
#
# Only the value's first whitespace-delimited token is judged:
#   gist               an https URL with a host and a path
#   gallery, capture   such a URL, or a path ending in png, jpg, jpeg, webp or gif
# Any other value leaves the line uncounted; one accepted line per source and
# locale is enough.
#
# What is required comes from the optional `uiEvidence` object in the MAIN
# checkout's .cenci/config.json, found through `git rev-parse --git-common-dir`,
# so a feature worktree cannot relax its own rule:
#   uiEvidence.sources  array of "gist" / "gallery"; must include "gist".
#                       Default ["gist"].
#   uiEvidence.locales  array of locales (letters, digits, hyphens). Default none.
# No config file, or no `uiEvidence` key, means the defaults. Any key in
# `uiEvidence` other than `sources` and `locales` exits 2, so a misspelled key
# cannot silently drop the gallery requirement.
#
#   --ui        requires every configured source, once per configured locale
#               (once, with or without a locale, when none is configured)
#   --ui-local  the same with `capture` in place of `gist` (the pre-gist form
#               the pipeline uses at Phase 6 + 7, before Phase 9 has uploaded
#               the gist; Phase 9 re-runs with --ui after the upload)
#
# With `gallery` configured, one `Evidence: no gallery page: <reason>` line with
# a non-blank reason replaces the gallery lines. It is ignored when any
# `Evidence: gallery` line is present, and never replaces gist or capture lines.
# A reason of fewer than three words, or one still holding the `<reason>`
# placeholder, is malformed (exit 2).
# Pending rows never mask missing UI evidence. Without --ui / --ui-local the
# config is never read.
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
# a pass). Under --ui/--ui-local also: missing jq, no main checkout at <main>/.git
# (outside a git repository, a submodule, a separate git dir, a bare layout,
# including a core.bare repository at <dir>/.git and its linked worktrees), or an
# unusable config or `uiEvidence` value.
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

# resolve_ui_evidence: sets UI_GALLERY (0|1) and UI_LOCALES (space-separated,
# possibly empty) from the main checkout's config. Call it in this shell, never
# in a command substitution, so that die exits the script.
resolve_ui_evidence() {
  local common bare config_dir config out rest
  UI_GALLERY=0; UI_LOCALES=""
  command -v jq >/dev/null 2>&1 || die "jq is required to read .cenci/config.json but was not found on PATH"
  common="$(git rev-parse --path-format=absolute --git-common-dir)" \
    || die "cannot locate the main checkout for .cenci/config.json: git rev-parse failed"
  [[ "${common}" == /*/.git && -d "${common}" && ! -L "${common}" ]] \
    || die "cannot locate the main checkout for .cenci/config.json: the git common directory is not <main>/.git"
  # A bare repository at <dir>/.git passes the shape check but has no main
  # checkout. Exit 1 means core.bare is unset, which is not an error.
  bare="$(git --git-dir="${common}" config --bool core.bare)"
  case $? in
    0) [[ "${bare}" == "false" ]] || die "cannot locate the main checkout for .cenci/config.json: this is a bare repository" ;;
    1) ;;
    *) die "cannot locate the main checkout for .cenci/config.json: git config failed to read core.bare" ;;
  esac
  config_dir="${common%/.git}/.cenci"
  config="${config_dir}/config.json"
  # Only a truly absent file means the defaults.
  if [[ -e "${config_dir}" || -L "${config_dir}" ]]; then
    [[ -d "${config_dir}" && -x "${config_dir}" ]] || die "${config_dir} is not a searchable directory"
  fi
  [[ -e "${config}" || -L "${config}" ]] || return 0
  [[ -f "${config}" && -r "${config}" ]] || die "cannot read ${config}"
  # One line out of jq: `ok <gallery 0|1> <locales>` or `error: <message>`.
  # Messages never carry a configured key or value.
  out="$(jq -rs '
    def check:
      if length != 1 or (.[0] | type) != "object" then "error: config.json must contain exactly one JSON object"
      else .[0]
        | (if has("uiEvidence") then .uiEvidence else {} end)
        | if type != "object" then "error: uiEvidence must be an object"
          elif (keys - ["locales", "sources"]) != [] then "error: uiEvidence has an unknown key (allowed: sources, locales)"
          else
            (if has("sources") then .sources else ["gist"] end) as $sources
            | (if has("locales") then .locales else [] end) as $locales
            | if ($sources | type) != "array" then "error: uiEvidence.sources must be an array"
              elif ($sources | all(.[]; . == "gist" or . == "gallery") | not) then "error: uiEvidence.sources accepts only gist and gallery"
              elif ($sources | any(.[]; . == "gist") | not) then "error: uiEvidence.sources must include gist"
              elif ($locales | type) != "array" then "error: uiEvidence.locales must be an array"
              elif ($locales | all(.[]; type == "string" and . != "" and (test("[^A-Za-z0-9-]") | not)) | not) then "error: uiEvidence.locales entries must be letters, digits and hyphens"
              else "ok \(if ($sources | any(.[]; . == "gallery")) then 1 else 0 end) \($locales | join(" "))"
              end
          end
      end;
    check
  ' "${config}" 2>/dev/null)" || die "failed to parse ${config} as JSON"
  case "${out}" in
    "ok "*) ;;
    "error: "*) die "${out#error: } (${config})" ;;
    *) die "failed to read ${config}" ;;
  esac
  rest="${out#ok }"
  UI_GALLERY="${rest%% *}"
  UI_LOCALES="${rest#* }"
}

# has_line <ERE>: 0 when the table has a matching line, 1 when it has none. A
# grep failure dies: read as "no gallery line", it would waive gallery evidence.
has_line() {
  grep -qE -- "$1" "${TABLE}"
  case $? in
    0) return 0 ;;
    1) return 1 ;;
    *) die "could not search ${TABLE} for UI evidence" ;;
  esac
}

# accepted_value <source> <value>: 0 when <value> is evidence for <source>.
accepted_value() {
  local source="$1" value="$2"
  local url='^https://[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?/[^<>?#][^<>]*$'
  local image='^[^<>]*[^<>/]\.(png|jpg|jpeg|webp|gif)$'
  [[ "${value}" =~ ${url} ]] && return 0
  [[ "${source}" != "gist" && "${value}" != *'://'* && "${value}" =~ ${image} ]]
}

# has_evidence <source> <ERE prefix>: 0 when a line starting with <ERE prefix>
# holds an accepted value, 1 when none does. A grep failure dies.
has_evidence() {
  local source="$1" prefix="$2" lines line value
  lines="$(grep -E -- "^${prefix}[^[:space:]]+" "${TABLE}")"
  case $? in
    0) ;;
    1) return 1 ;;
    *) die "could not search ${TABLE} for UI evidence" ;;
  esac
  while IFS= read -r line; do
    value="${line#Evidence: }"
    value="${value#*: }"
    # The first token only; this also drops a trailing carriage return.
    accepted_value "${source}" "${value%%[[:space:]]*}" && return 0
  done <<< "${lines}"
  return 1
}

# require_evidence <source>: records each configured locale of <source> that
# has no accepted evidence line.
require_evidence() {
  local source="$1" locale
  if [[ -z "${UI_LOCALES}" ]]; then
    has_evidence "${source}" "Evidence: ${source}( [A-Za-z0-9-]+)?: " \
      || UI_MISSING+=("ui-evidence-missing: ${source}")
    return
  fi
  # Unquoted on purpose: validated locales hold no whitespace or glob characters.
  for locale in ${UI_LOCALES}; do
    has_evidence "${source}" "Evidence: ${source} ${locale}: " \
      || UI_MISSING+=("ui-evidence-missing: ${source} ${locale}")
  done
}

# check_no_page: sets NO_PAGE=1 when the table has a no-page line with a reason.
# A blank reason does not count. The unfilled `<reason>` placeholder, or fewer
# than three words, makes the table malformed.
check_no_page() {
  local prefix='Evidence: no gallery page: ' lines line reason words
  NO_PAGE=0
  lines="$(grep -E -- "^${prefix}" "${TABLE}")"
  case $? in
    0|1) ;;
    *) die "could not search ${TABLE} for UI evidence" ;;
  esac
  while IFS= read -r line; do
    reason="$(trim "${line#"${prefix}"}")"
    [[ -n "${reason}" ]] || continue
    [[ "${reason}" != *'<reason>'* ]] || die "no gallery page line still has the unfilled <reason> placeholder"
    read -r -a words <<< "${reason}"
    [[ "${#words[@]}" -ge 3 ]] || die "no gallery page line needs a reason of at least three words"
    NO_PAGE=1
  done <<< "${lines}"
}

UI_MISSING=()
if [[ -n "${MODE}" ]]; then
  resolve_ui_evidence
  if [[ "${UI_GALLERY}" -eq 1 ]]; then
    # A reasoned no-page line stands in for the gallery lines only while no
    # gallery line is present; beside one it is ignored, not graded.
    if has_line '^Evidence: gallery[ :]'; then
      require_evidence gallery
    else
      check_no_page
      [[ "${NO_PAGE}" -eq 1 ]] || require_evidence gallery
    fi
  fi
  if [[ "${MODE}" == "--ui" ]]; then
    require_evidence gist
  else
    require_evidence capture
  fi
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
