#!/usr/bin/env bash
# pr-size.sh -- measure a branch's final diff against the S/M/L table in
# docs/ticket-sizing.md (Velka's "Ticket sizes") and render the PR-body line
# `Size: <letter> (<files> files, <lines> lines) vs ticket <letter>`.
#
# Usage:
#   pr-size.sh <worktree-path> <base-ref> [--ticket <S|M|L>] [--plan <plan-file>]
#              [--generated-glob <glob>]...
#
# Lines are insertions plus deletions over the whole diff, generated files and
# lockfiles included (a binary file counts as one changed file and zero lines).
# With one or more --generated-glob arguments (the repo's sizing.generatedPaths,
# resolved by the caller through `cenci planning generated-paths --json`), a path
# that matches a glob is a generated file: it is counted separately, and S/M/L is
# classified on the hand-written totals only. Generated work has its own fixed
# ceiling (a cenci extension to the table, not configurable): more than 60
# generated files or 10,000 generated changed lines is `exceeds`. An empty glob or
# one made only of `*` characters is ignored; when none remain the output is
# byte-identical to a run with no --generated-glob. A glob matches like
# automerge.protectedPaths: anchored at the repo root, case-insensitive (ASCII),
# only `*` is special and it spans `/`; a trailing `/` or a pattern with no `*`
# also covers everything beneath it (a pattern containing `*` gets no directory
# extension). A renamed path is classified by its destination.
# The ticket's letter comes from --ticket, else from the first
# `### Size Estimate: <letter>` in Implementation Plan, else `unknown`.
# Legacy plans without that section retain first-heading compatibility. The
# approval: trivial legacy one-line prose plan also inherits its original ticket
# estimate; other plans with no confirmed estimate remain unknown.
# Size Acceptance is a root-validated approval record, not authorization this
# measurement script can grant. Its structural fields are checked fail-closed.
#
# Classification (the table, executable):
#   S  files <= 10 and lines <= 400
#   M  files <= 30 and lines <= 2000
#   L  files <= 60 and lines <= 5000
#   XL beyond L -- must have been split
#
# stdout:
#   files=<n> lines=<n> size=<letter> ticket=<letter> mismatch=none|above|below|beyond|unknown original=<letter> accepted=true|false
#   Size: <letter> (<files> files, <lines> lines) vs ticket <letter>
#   [flag line -- only when mismatch is above or beyond]
# With globs, files= and lines= are the hand-written totals and the output gains:
#   key line:  ... generated_files=<n> generated_lines=<n> generated=within|exceeds
#   Size line: ...; generated: <n> files, <n> lines
#   [**Generated ceiling exceeded** line -- only when generated=exceeds, directly under Size:]
#   Generated globs matched: <comma-separated matching globs in argument order, or none>
# then the accepted-correction and mismatch lines, unchanged.
# Exit 0 whenever the measurement succeeded (a mismatch is a flag, not an
# error); exit 2 on usage errors, when git cannot produce the diff, or (with globs)
# when the `-z` numstat stream is malformed -- never a smaller size.
set -uo pipefail

die() { echo "pr-size.sh: $*" >&2; exit 2; }

WORKTREE="${1:-}"; BASE="${2:-}"
[[ -n "${WORKTREE}" && -n "${BASE}" ]] || die "usage: pr-size.sh <worktree-path> <base-ref> [--ticket <S|M|L>] [--plan <plan-file>] [--generated-glob <glob>]..."
shift 2
TICKET=""; PLAN=""; ORIGINAL="unknown"; ACCEPTED="false"
GLOBS=()
# add_glob <glob> -- keep a usable, not-yet-seen glob; an empty entry or one made
# only of `*` characters would match every path and is ignored.
add_glob() {
  local g="$1" e
  [[ -n "${g//\*/}" ]] || return 0
  if [[ ${#GLOBS[@]} -gt 0 ]]; then
    for e in "${GLOBS[@]}"; do [[ "${e}" != "${g}" ]] || return 0; done
  fi
  GLOBS[${#GLOBS[@]}]="${g}"
}
while [[ $# -gt 0 ]]; do
  case "$1" in
    --ticket) TICKET="${2:-}"; shift 2 || die "--ticket needs a value" ;;
    --plan) PLAN="${2:-}"; shift 2 || die "--plan needs a value" ;;
    --generated-glob) add_glob "${2:-}"; shift 2 || die "--generated-glob needs a value" ;;
    *) die "unknown argument: $1" ;;
  esac
done
[[ -d "${WORKTREE}" ]] || die "worktree is not a directory: ${WORKTREE}"

if [[ -n "${PLAN}" ]]; then
  [[ -r "${PLAN}" ]] || die "plan file is not readable: ${PLAN}"
  PLAN_SIZES="$(awk '
    function size_letter(line) {
      sub(/^### Size Estimate: */, "", line); sub(/[ \t]*$/, "", line); return line
    }
    NR == 1 && $0 == "---" { frontmatter = 1; next }
    frontmatter {
      if ($0 == "---") frontmatter = 0
      else if (/^approval:/) { approvals++; if ($0 == "approval: trivial") trivial_approval++ }
      next
    }
    section == "## Implementation Plan" && !/^## / && /[^ \t]/ {
      plan_lines++
      if ($0 ~ /^[ \t]*(#|```|~~~)/) nonprose_plan = 1
    }
    /^[ \t]*(```|~~~)/ {
      delimiter = $0; sub(/^[ \t]*/, "", delimiter)
      char = substr(delimiter, 1, 1); run = 0
      while (substr(delimiter, run + 1, 1) == char) run++
      if (!fence) { fence = 1; fence_char = char; fence_length = run }
      else if (char == fence_char && run >= fence_length && substr(delimiter, run + 1) ~ /^[ \t]*$/) { fence = 0; inner_fence = 0 }
      else if (section == "## Ticket Details") {
        if (!inner_fence) { inner_fence = 1; inner_char = char; inner_length = run }
        else if (char == inner_char && run >= inner_length && substr(delimiter, run + 1) ~ /^[ \t]*$/) inner_fence = 0
      }
      next
    }
    fence && !inner_fence && section == "## Ticket Details" && /^### Size Estimate: *[SML][ \t]*$/ {
      if (!original) original = size_letter($0)
    }
    fence { next }
    /^## / { section = $0; if ($0 == "## Implementation Plan") has_plan++; acceptance = 0 }
    /^### / { acceptance = (section == "## Implementation Plan" && $0 == "### Size Acceptance"); if (acceptance) has_acceptance++ }
    /^### Size Estimate: *[SML][ \t]*$/ {
      letter = size_letter($0)
      if (!legacy) legacy = letter
      if (section == "## Implementation Plan" && !confirmed) confirmed = letter
      if (section == "## Ticket Details" && !original) original = letter
    }
    acceptance && /^(Target|Scope|Supported estimate|Lanes|Reason to retain one PR|Human approval):/ {
      field = $0; sub(/:.*/, "", field); fields[field]++
      if ($0 !~ /:[ \t]*[^ \t]/ || fields[field] > 1) bad = 1
    }
    acceptance && /^Original size:/ { old_m++; if ($0 != "Original size: M") bad = 1 }
    acceptance && /^Accepted size:/ { new_l++; if ($0 != "Accepted size: L") bad = 1 }
    acceptance && /^Review:/ { review++; if ($0 != "Review: full founder read; no automerge") bad = 1 }
    END {
      size = has_plan ? confirmed : legacy
      if (!size && has_plan == 1 && approvals == 1 && trivial_approval == 1 && plan_lines == 1 && !nonprose_plan && !has_acceptance) size = original
      valid = !bad && has_acceptance == 1 && old_m == 1 && new_l == 1 && review == 1 && fields["Target"] && fields["Scope"] && fields["Supported estimate"] && fields["Lanes"] && fields["Reason to retain one PR"] && fields["Human approval"] && size == "L" && original == "M"
      if (has_acceptance && !valid) exit 2
      if (original == "M" && size == "L" && !valid) exit 2
      print (size ? size : "unknown"), (original ? original : "unknown"), (has_acceptance ? "true" : "false")
    }
  ' "${PLAN}")" || die "plan Size Acceptance is missing, incomplete or inconsistent; return to planning"
  read -r PLAN_TICKET ORIGINAL ACCEPTED <<< "${PLAN_SIZES}"
  if [[ "${ORIGINAL}" == "M" && "${TICKET}" == "L" && "${ACCEPTED}" != "true" ]]; then
    die "--ticket L cannot replace the original M without a valid plan Size Acceptance; return to planning"
  fi
  if [[ "${ACCEPTED}" == "true" && -n "${TICKET}" && "${TICKET}" != "L" ]]; then
    die "--ticket conflicts with the plan Size Acceptance; return to planning"
  fi
  [[ -n "${TICKET}" ]] || TICKET="${PLAN_TICKET}"
fi
case "${TICKET}" in
  S|M|L) ;;
  ""|unknown) TICKET="unknown" ;;
  *) die "--ticket must be S, M or L, got: ${TICKET}" ;;
esac

files=0; lines=0
gen_files=0; gen_lines=0; gen_state="within"; matched_globs=""

# glob_match <lowercase-pattern> <lowercase-path> -- the automerge.protectedPaths
# matcher (watch/internal/babysit/automerge.go matchesProtected) without a regex
# engine, so `?` and `[` stay literal (the quoted expansions below). The pattern
# is split on `*`; the first segment must open the path, middle segments are found
# left to right, and the last must close it. A trailing `/` (no `*` after it) lets
# anything follow; a pattern with no `*` is an exact path or a directory prefix.
glob_match() {
  local pat="$1" path="$2" seg rest remaining
  if [[ "${pat}" != *"*"* ]]; then
    if [[ "${pat}" == */ ]]; then
      [[ "${path}" == "${pat}"* ]]
    else
      [[ "${path}" == "${pat}" || "${path}" == "${pat}"/* ]]
    fi
    return
  fi
  seg="${pat%%\**}"
  [[ "${path}" == "${seg}"* ]] || return 1
  rest="${path#"${seg}"}"
  remaining="${pat#*\*}"
  while [[ "${remaining}" == *"*"* ]]; do
    seg="${remaining%%\**}"
    if [[ -n "${seg}" ]]; then
      [[ "${rest}" == *"${seg}"* ]] || return 1
      rest="${rest#*"${seg}"}"
    fi
    remaining="${remaining#*\*}"
  done
  if [[ "${pat}" == */ ]]; then
    [[ "${rest}" == *"${remaining}"* ]]
  else
    [[ "${rest}" == *"${remaining}" ]]
  fi
}

if [[ ${#GLOBS[@]} -eq 0 ]]; then
  NUMSTAT="$(git -C "${WORKTREE}" diff --numstat "${BASE}...HEAD" 2>&1)" || die "git diff --numstat ${BASE}...HEAD failed in ${WORKTREE}: ${NUMSTAT}"
  while IFS=$'\t' read -r ins del _path; do
    [[ -n "${_path:-}" ]] || continue
    files=$((files + 1))
    [[ "${ins}" =~ ^[0-9]+$ ]] && lines=$((lines + ins))
    [[ "${del}" =~ ^[0-9]+$ ]] && lines=$((lines + del))
  done <<< "${NUMSTAT}"
else
  # -z keeps odd path bytes unquoted and a rename reads `<ins>\t<del>\t\0old\0new\0`
  # (classified by the destination). Lowercasing the whole stream once (ASCII, C
  # locale) makes the match case-insensitive without a process per path. Every
  # failure on this path (temp file, git, a malformed stream) is a die, never a
  # smaller size: a record the parser cannot read must not shrink a total.
  LOWER_NUMSTAT="$(mktemp "${TMPDIR:-/tmp}/pr-size.XXXXXX")" || die "mktemp failed"
  GIT_ERR="$(mktemp "${TMPDIR:-/tmp}/pr-size.XXXXXX")" || die "mktemp failed"
  trap 'rm -f "${LOWER_NUMSTAT}" "${GIT_ERR}"' EXIT
  git -C "${WORKTREE}" diff --numstat -z "${BASE}...HEAD" 2>"${GIT_ERR}" | LC_ALL=C tr '[:upper:]' '[:lower:]' > "${LOWER_NUMSTAT}" \
    || die "git diff --numstat -z ${BASE}...HEAD failed in ${WORKTREE}: $(<"${GIT_ERR}")"
  LOWER_GLOBS=(); GLOB_HIT=()
  for g in "${GLOBS[@]}"; do
    lower_glob="$(printf '%s' "${g}" | LC_ALL=C tr '[:upper:]' '[:lower:]')" || die "could not lowercase glob: ${g}"
    LOWER_GLOBS[${#LOWER_GLOBS[@]}]="${lower_glob}"
    GLOB_HIT[${#GLOB_HIT[@]}]=0
  done
  # A record is `<ins>\t<del>\t<path>\0`, counts numeric or `-` (binary); a rename
  # carries an empty path and is followed by `old\0new\0`.
  record_re=$'^([0-9]+|-)\t([0-9]+|-)\t'
  while :; do
    IFS= read -r -d '' rec; read_rc=$?
    if [[ "${read_rc}" -ne 0 ]]; then
      [[ -z "${rec}" ]] || die "malformed numstat stream: unterminated final record"
      break
    fi
    [[ "${rec}" =~ ${record_re} ]] || die "malformed numstat stream: unreadable record"
    ins="${rec%%$'\t'*}"; tail="${rec#*$'\t'}"
    del="${tail%%$'\t'*}"; _path="${tail#*$'\t'}"
    if [[ -z "${_path}" ]]; then
      IFS= read -r -d '' _ || die "malformed numstat stream: rename record without its old path"
      IFS= read -r -d '' _path || die "malformed numstat stream: rename record without its new path"
      [[ -n "${_path}" ]] || die "malformed numstat stream: rename record with an empty new path"
    fi
    is_generated=0
    for ((i=0; i<${#LOWER_GLOBS[@]}; i++)); do
      if glob_match "${LOWER_GLOBS[i]}" "${_path}"; then is_generated=1; GLOB_HIT[i]=1; fi
    done
    n=0
    [[ "${ins}" =~ ^[0-9]+$ ]] && n=$((n + ins))
    [[ "${del}" =~ ^[0-9]+$ ]] && n=$((n + del))
    if [[ "${is_generated}" -eq 1 ]]; then
      gen_files=$((gen_files + 1)); gen_lines=$((gen_lines + n))
    else
      files=$((files + 1)); lines=$((lines + n))
    fi
  done < "${LOWER_NUMSTAT}"
  if [[ "${gen_files}" -gt 60 || "${gen_lines}" -gt 10000 ]]; then gen_state="exceeds"; fi
  for ((i=0; i<${#GLOBS[@]}; i++)); do
    if [[ "${GLOB_HIT[i]}" -eq 1 ]]; then matched_globs="${matched_globs:+${matched_globs}, }${GLOBS[i]}"; fi
  done
fi

rank_of() { case "$1" in S) echo 1 ;; M) echo 2 ;; L) echo 3 ;; XL) echo 4 ;; *) echo 0 ;; esac; }

if [[ "${files}" -le 10 && "${lines}" -le 400 ]]; then size=S
elif [[ "${files}" -le 30 && "${lines}" -le 2000 ]]; then size=M
elif [[ "${files}" -le 60 && "${lines}" -le 5000 ]]; then size=L
else size=XL; fi

actual_rank="$(rank_of "${size}")"
ticket_rank="$(rank_of "${TICKET}")"
if [[ "${size}" == "XL" ]]; then mismatch=beyond
elif [[ "${ticket_rank}" -eq 0 ]]; then mismatch=unknown
elif [[ "${actual_rank}" -gt "${ticket_rank}" ]]; then mismatch=above
elif [[ "${actual_rank}" -lt "${ticket_rank}" ]]; then mismatch=below
else mismatch=none; fi

key_suffix=""; size_suffix=""
if [[ ${#GLOBS[@]} -gt 0 ]]; then
  key_suffix=" generated_files=${gen_files} generated_lines=${gen_lines} generated=${gen_state}"
  size_suffix="; generated: ${gen_files} files, ${gen_lines} lines"
fi
echo "files=${files} lines=${lines} size=${size} ticket=${TICKET} mismatch=${mismatch} original=${ORIGINAL} accepted=${ACCEPTED}${key_suffix}"
comparison="ticket ${TICKET}"
if [[ "${ACCEPTED}" == "true" ]]; then comparison="accepted L (original ticket M)"; fi
if [[ "${size}" == "XL" ]]; then
  echo "Size: beyond L (${files} files, ${lines} lines) vs ${comparison}${size_suffix}"
else
  echo "Size: ${size} (${files} files, ${lines} lines) vs ${comparison}${size_suffix}"
fi
if [[ ${#GLOBS[@]} -gt 0 ]]; then
  if [[ "${gen_state}" == "exceeds" ]]; then
    echo "**Generated ceiling exceeded**: generated files exceed the fixed cenci ceiling (<= 60 generated files, <= 10,000 generated changed lines) — it must be split; do not merge."
  fi
  echo "Generated globs matched: ${matched_globs:-none}"
fi
if [[ "${ACCEPTED}" == "true" ]]; then
  echo "**Accepted size correction**: original ticket M; accepted L — full founder read required before merge; no automerge. Preserve the complete Size Acceptance record in the PR."
fi
case "${mismatch}" in
  above)   echo "**Size mismatch**: the PR is one size above its ticket (${size} vs ${TICKET}) — founder decision required; do not merge on green checks alone." ;;
  beyond)  echo "**Size mismatch**: the PR exceeds the L bound (<= 60 changed files, <= 5,000 changed lines) — it must be split; do not merge." ;;
  unknown) echo "**Size unverified**: the ticket carries no \`### Size Estimate: <letter>\` to compare against — refine the ticket before merging." ;;
esac
exit 0
