#!/usr/bin/env bash
# resolve-notes.sh -- resolves a human's line-anchored review notes against a
# target worktree's current diff, before /cenci:address-review local notes mode
# edits anything. Read-only: it never writes to the repository, never stages,
# commits or posts, and never reads a file named by an unsafe-path entry.
#
# Usage:
#   resolve-notes.sh --notes <abs-path> --repo <abs-worktree>
#
# Each flag is given exactly once and both values are absolute paths.
#
# Notes file, one entry per note (text before the first header is ignored):
#   ## <repo-relative-path>:<line>        (or <repo-relative-path>:<start>-<end>)
#   > <exact current text of <line> / <start>>
#   <note text, one or more lines, up to the next "## " header or end of file>
#
# Changed-line set (the new side of the working tree against <base>):
#   - <base> is the merge-base of HEAD with origin/<default-branch>; the default
#     branch comes from `symbolic-ref --short refs/remotes/origin/HEAD` with the
#     `origin/` prefix stripped, else `main`. When no base resolves, <base> is
#     HEAD and the first output line is `base: HEAD (default branch unresolved)`.
#   - `git diff -U0 <base> -- <path>` supplies the new-side ranges of a tracked
#     file; every line of an untracked, non-ignored file counts as changed.
#
# An entry is anchored only when its path is safe, every line of its range is in
# the changed set, and the `>` quote matches the range's first line exactly
# (trailing whitespace ignored on both sides). Every other entry is unanchored
# with the first reason that applies, checked in this order:
#   malformed      no line number, line 0, end < start, no `>` quote line, or
#                  empty note text
#   unsafe-path    empty or absolute path, a control character, a `..` or `.git`
#                  segment, a symlink leaf or symlink in the directory chain, or
#                  a canonical parent outside the top-level
#   file-missing   no regular file at that path in the worktree
#   not-in-diff    some line of the range is not in the changed set
#   text-mismatch  the quote differs from the range's first line
#
# Output (stdout, buffered and printed only after the run succeeds):
#   [base: HEAD (default branch unresolved)]
#   [warning: notes file is not git-ignored]
#   note <n> anchored <path>:<start>-<end>        one line per entry, in order
#   note <n> unanchored <reason>
# or `No notes found in <notes-path>.` when the file holds no `## ` entry.
# A notes file inside the target worktree (or the main checkout, when the target
# is a linked worktree) that `git check-ignore` does not match adds the warning
# line; the run still never commits.
#
# Exit codes: 0 complete; 2 usage or notes-file error (relative or missing
# notes path, bad flags); 1 the target is not a usable git repository, or any
# git call failed -- nothing is printed on stdout, never a partial result.
set -uo pipefail
unset CDPATH
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_PREFIX
unset GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export LC_ALL=C
export GIT_OPTIONAL_LOCKS=0

USAGE="usage: resolve-notes.sh --notes <abs-path> --repo <abs-worktree>"
die() { echo "resolve-notes.sh: $*" >&2; exit 2; }
fatal() { echo "resolve-notes.sh: $*" >&2; exit 1; }

NOTES=""; REPO=""; have_notes=0; have_repo=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --notes)
      [[ "${have_notes}" -eq 0 ]] || die "--notes given twice (${USAGE})"
      [[ $# -ge 2 && -n "$2" ]] || die "--notes needs a value (${USAGE})"
      NOTES="$2"; have_notes=1; shift 2 ;;
    --repo)
      [[ "${have_repo}" -eq 0 ]] || die "--repo given twice (${USAGE})"
      [[ $# -ge 2 && -n "$2" ]] || die "--repo needs a value (${USAGE})"
      REPO="$2"; have_repo=1; shift 2 ;;
    *) die "unknown argument: $1 (${USAGE})" ;;
  esac
done
[[ "${have_notes}" -eq 1 ]] || die "${USAGE}"
[[ "${have_repo}" -eq 1 ]] || die "${USAGE}"
[[ "${NOTES}" == /* ]] || die "notes path must be absolute: ${NOTES}"
[[ -f "${NOTES}" && -r "${NOTES}" ]] || die "notes file not found: ${NOTES}"
[[ "${REPO}" == /* ]] || die "repo path must be absolute: ${REPO}"
NOTES_TEXT="$(cat "${NOTES}")" || die "notes file not found: ${NOTES}"

# Repository configuration is untrusted input: a checkout can name a command in
# core.fsmonitor or core.hooksPath, so every git call below turns both off.
GIT_HARDEN=(-c core.fsmonitor=false -c core.hooksPath=/dev/null)

# --- the target repository: normalize to its own top-level, require a HEAD
TOP="$(git "${GIT_HARDEN[@]}" -C "${REPO}" rev-parse --show-toplevel 2>/dev/null)" || fatal "not a git repository: ${REPO}"
[[ -n "${TOP}" ]] || fatal "not a git repository: ${REPO}"
TOP="$(cd "${TOP}" && pwd -P)" || fatal "cannot resolve the top-level of ${REPO}"
git "${GIT_HARDEN[@]}" -C "${TOP}" rev-parse --verify --quiet HEAD >/dev/null || fatal "HEAD does not resolve in ${TOP} (no commits yet?)"

# G <git args...> -- every call is checked by its caller; pathspecs are literal
# so a path from the notes file can never act as pathspec magic.
G() { git "${GIT_HARDEN[@]}" --literal-pathspecs -C "${TOP}" "$@"; }

OUT=""
add() { OUT="${OUT}$1"$'\n'; }

# --- base: merge-base of HEAD with origin/<default-branch>, else HEAD
BASE="HEAD"
if default_ref="$(G symbolic-ref --short refs/remotes/origin/HEAD 2>/dev/null)"; then
  default_name="${default_ref#origin/}"
else
  default_name="main"
fi
[[ -n "${default_name}" ]] || default_name="main"
if merge_base="$(G merge-base HEAD "origin/${default_name}" 2>/dev/null)" && [[ -n "${merge_base}" ]]; then
  BASE="${merge_base}"
else
  add "base: HEAD (default branch unresolved)"
fi

# --- warning: a notes file inside the target (or, for a linked worktree, the
# main checkout) that git does not ignore
NOTES_DIR_REAL="$(cd "$(dirname "${NOTES}")" && pwd -P)" || fatal "cannot resolve the directory of ${NOTES}"
NOTES_REAL="${NOTES_DIR_REAL%/}/$(basename "${NOTES}")"
CHECK_ROOT=""
if [[ "${NOTES_REAL}" == "${TOP}/"* ]]; then
  CHECK_ROOT="${TOP}"
else
  COMMON_DIR="$(G rev-parse --git-common-dir 2>/dev/null)" || fatal "cannot resolve the git common directory of ${TOP}"
  case "${COMMON_DIR}" in
    /*) ;;
    *) COMMON_DIR="${TOP}/${COMMON_DIR}" ;;
  esac
  if [[ "$(basename "${COMMON_DIR}")" == ".git" ]]; then
    MAIN_ROOT="$(cd "${COMMON_DIR}/.." && pwd -P)" || fatal "cannot resolve the main checkout of ${TOP}"
    if [[ "${NOTES_REAL}" == "${MAIN_ROOT}/"* ]]; then
      CHECK_ROOT="${MAIN_ROOT}"
    fi
  fi
fi
if [[ -n "${CHECK_ROOT}" ]]; then
  git "${GIT_HARDEN[@]}" -C "${CHECK_ROOT}" check-ignore -q -- "${NOTES_REAL}" 2>/dev/null
  case $? in
    0) ;;
    1) add "warning: notes file is not git-ignored" ;;
    *) add "warning: could not check whether the notes file is git-ignored" ;;
  esac
fi

# --- helpers
trim_trailing() {
  local s="$1"
  printf '%s' "${s%"${s##*[![:space:]]}"}"
}

# is_unsafe_path <path> -- status 0 when the path must never be read.
is_unsafe_path() {
  local p="$1" lower parent_rel parent_real want
  [[ -n "${p}" ]] || return 0
  case "${p}" in *[[:cntrl:]]*) return 0 ;; esac
  [[ "${p}" != /* ]] || return 0
  case "/${p}/" in */../*) return 0 ;; esac
  lower="$(printf '%s' "${p}" | tr '[:upper:]' '[:lower:]')" || return 0
  case "/${lower}/" in */.git/*) return 0 ;; esac
  [[ ! -L "${TOP}/${p}" ]] || return 0
  # `--` keeps a header path that starts with "-" from being read as an option;
  # an empty result or a failed dirname is never a safe path (fail closed)
  parent_rel="$(dirname -- "${p}")" || return 0
  [[ -n "${parent_rel}" ]] || return 0
  if [[ -d "${TOP}/${parent_rel}" ]]; then
    parent_real="$(cd "${TOP}/${parent_rel}" && pwd -P)" || return 0
    want="${TOP}"
    [[ "${parent_rel}" == "." ]] || want="${TOP}/${parent_rel}"
    # a symlink anywhere in the directory chain (inside or outside the
    # checkout) makes the canonical parent differ from the lexical one
    [[ "${parent_real}" == "${want}" ]] || return 0
  fi
  return 1
}

HEADER_RE='^## (.+):([1-9][0-9]{0,8})(-([1-9][0-9]{0,8}))?$'
HUNK_RE='^@@ -[0-9]+(,[0-9]+)? \+([0-9]+)(,([0-9]+))? @@'

# resolve_entry <n> <header> <has-quote> <quote> <has-note> -- appends one line.
resolve_entry() {
  local n="$1" hdr="$2" has_quote="$3" quote="$4" has_note="$5"
  local path start end untracked total hunks diff_out hunk_line c d need advanced file_line

  hdr="$(trim_trailing "${hdr}")"
  if [[ "${has_quote}" -ne 1 || "${has_note}" -ne 1 ]] || ! [[ "${hdr}" =~ ${HEADER_RE} ]]; then
    add "note ${n} unanchored malformed"; return 0
  fi
  path="${BASH_REMATCH[1]}"; start="${BASH_REMATCH[2]}"; end="${BASH_REMATCH[4]}"
  [[ -n "${end}" ]] || end="${start}"
  if [[ "${end}" -lt "${start}" ]]; then
    add "note ${n} unanchored malformed"; return 0
  fi

  if is_unsafe_path "${path}"; then
    add "note ${n} unanchored unsafe-path"; return 0
  fi
  if [[ ! -f "${TOP}/${path}" ]]; then
    add "note ${n} unanchored file-missing"; return 0
  fi

  # the changed-line set for this one path, as "<start> <count>" ranges
  hunks=""
  untracked="$(G ls-files --others --exclude-standard -- "${path}")" || fatal "git ls-files failed for ${path}"
  if [[ -n "${untracked}" ]]; then
    total="$(awk 'END { print NR }' "${TOP}/${path}")" || fatal "cannot read ${path}"
    hunks="1 ${total}"$'\n'
  else
    diff_out="$(G diff -U0 --no-ext-diff --no-color --no-textconv "${BASE}" -- "${path}")" || fatal "git diff failed for ${path}"
    while IFS= read -r hunk_line; do
      if [[ "${hunk_line}" =~ ${HUNK_RE} ]]; then
        c="${BASH_REMATCH[2]}"; d="${BASH_REMATCH[4]}"
        [[ -n "${d}" ]] || d=1
        hunks="${hunks}${c} ${d}"$'\n'
      fi
    done <<<"${diff_out}"
  fi

  # every line of start..end must sit inside the union of the ranges; walk the
  # ranges (never the lines) so a huge range cannot loop for long
  need="${start}"
  while [[ "${need}" -le "${end}" ]]; do
    advanced=0
    while read -r c d; do
      [[ -n "${c}" ]] || continue
      if [[ "${d}" -gt 0 && "${c}" -le "${need}" && "${need}" -le $((c + d - 1)) ]]; then
        need=$((c + d)); advanced=1; break
      fi
    done <<<"${hunks}"
    [[ "${advanced}" -eq 1 ]] || break
  done
  if [[ "${need}" -le "${end}" ]]; then
    add "note ${n} unanchored not-in-diff"; return 0
  fi

  file_line="$(awk -v n="${start}" 'NR == n { print; found = 1; exit } END { if (!found) exit 3 }' "${TOP}/${path}")" || fatal "cannot read line ${start} of ${path}"
  file_line="$(trim_trailing "${file_line}")"
  if [[ "${quote}" != "${file_line}" ]]; then
    add "note ${n} unanchored text-mismatch"; return 0
  fi
  add "note ${n} anchored ${path}:${start}-${end}"
}

# --- parse the notes file: a "## " line starts an entry, which runs to the next one
n=0; in_entry=0; hdr=""; qstate=0; has_quote=0; quote=""; has_note=0

finish_entry() {
  [[ "${in_entry}" -eq 1 ]] || return 0
  n=$((n + 1))
  resolve_entry "${n}" "${hdr}" "${has_quote}" "${quote}" "${has_note}"
  in_entry=0
}

while IFS= read -r line; do
  if [[ "${line}" == "## "* ]]; then
    finish_entry
    in_entry=1; hdr="${line}"; qstate=0; has_quote=0; quote=""; has_note=0
    continue
  fi
  [[ "${in_entry}" -eq 1 ]] || continue
  blank=0
  [[ -n "${line//[[:space:]]/}" ]] || blank=1
  if [[ "${qstate}" -eq 0 ]]; then
    [[ "${blank}" -eq 1 ]] && continue
    if [[ "${line}" == ">"* ]]; then
      quote="${line#>}"; quote="${quote# }"; quote="$(trim_trailing "${quote}")"
      has_quote=1; qstate=1
      continue
    fi
    qstate=2
  fi
  [[ "${blank}" -eq 1 ]] || has_note=1
done <<<"${NOTES_TEXT}"
finish_entry

if [[ "${n}" -eq 0 ]]; then
  add "No notes found in ${NOTES}."
fi
printf '%s' "${OUT}"
exit 0
