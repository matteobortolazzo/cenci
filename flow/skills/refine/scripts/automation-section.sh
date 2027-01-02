#!/usr/bin/env bash
# automation-section.sh -- renders and places the informational `### Automation`
# section that /cenci:refine persists into every ticket body it writes (#1705).
#
# Usage:
#   automation-section.sh render --policy off|eligible --browser-required true|false \
#       --visual-check true|false --revoked true|false --size S|M|L \
#       --max-size S|M [--child-size S|M|L ...] --registry <file> \
#       --key parent|K/N [--title-file <file>] --out <file>
#   automation-section.sh insert --body <file> --section <file>
#   automation-section.sh count --body <file>
#   automation-section.sh revoked --comments <file|->  (- reads stdin)
#
# render -- carries out the refine skill's effective-grant formula for ONE
# ticket. <registry> holds the refiner's `### Automation` registry block
# verbatim (Claude bold form `- **automerge (parent)**: grant — <why>` or the
# Codex plain form `automerge (1/3) <title>: withhold — <why>`). --key picks the
# one ticket's line: `parent` or `K/N`.
#
# A child title is untrusted text (it may hold `**`, colons, dashes, even a
# verdict-looking `: grant - x`), so the script never searches it for the verdict.
# For a child key (K/N) the skill passes the child's title in --title-file (the
# file's content, minus one trailing newline, is the title; it is required for a
# child key and rejected for `parent`). The child line is then recognised by an
# exact rule: after an optional list bullet and an optional leading `**`, the line
# must start byte for byte with `automerge (K/N) ` + <title> (a literal string
# comparison, no pattern is built from the title), followed immediately by `**: `
# when the line opened with `**` or by `: ` when it did not. Only the remainder
# is parsed, and only by parse_tail: exactly `grant` or `withhold`, optionally
# followed by an em dash (or `-`) and a rationale. Exactly one line may carry the
# key and that line must be the exact match; zero or several lines, a title that
# differs from the passed one (a registry line whose title is not the Suggested
# Split title), or a remainder that is not exactly well formed is
# `verdict missing or malformed` (fail-closed, never a guess). The parent key has
# no title and uses the same one-line, exact-remainder rule.
#
# A child line must also be unambiguous: counting every position of the line's
# remainder (starting at the matched closer) where the closer string is
# immediately followed by text parse_tail accepts, exactly one (the matched one)
# is allowed. A title file holding a SHORTENED title (the bold-span reading
# `Roles` of `Roles**: grant - revoke API`) leaves a second such position inside
# the registry line, so it withholds instead of reading the title's own
# `**: grant - ...` as the verdict. The same count means an honest rationale that
# itself contains a later `**: grant|withhold...` (bold line) or
# `: grant|withhold...` (plain line) withholds too: the safe direction.
# --out is removed as soon as it is parsed, so a failed render never leaves a
# stale usable section behind.
#
# --size is the ticket's size letter and --max-size the repo's effective
# automerge.maxSize (S or M; L is never automergeable); both are required. A
# split parent passes one --child-size per child (--key parent only): the largest
# child letter is then the judged letter and the parent's own --size is ignored.
#
# The effective verdict is `grant` only when the policy is `eligible`, the
# refiner said `grant`, and no safety override holds. --revoked is the result of
# the `revoked` subcommand for the ticket (always false for a ticket created in
# this run). Deciding factor lists EVERY override whose condition holds, whatever
# the refiner said, in this fixed order, joined by `, `: verdict missing or
# malformed, refinement.automerge not eligible, browserRequired, visual-check
# signal, `size <letter> exceeds automerge maxSize <size>` (the judged letter
# outranks --max-size; S < M < L), automerge-revoked comment; `none` when no
# override holds.
# The rationale is stored as one sanitized line: whitespace and newlines collapse
# to single spaces, control characters go, `<!--` is defused, it is capped at 300
# bytes and an empty one becomes `none given`.
#
# On success render writes the five-line section to --out (atomically, through a
# temporary file beside it) and prints `effective=grant|withhold` and
# `deciding=<factors>|none`. Output is printed only after the file is in place.
#
# insert -- puts a rendered section into a ticket body file: every existing
# level-3 `### Automation` section (case-insensitive, up to three leading spaces,
# optional closing hashes, outside a fenced block; `#`/`##` headings are left
# alone) is removed -- never read -- up to the next `#`/`##`/`###` heading or
# `<!--` line, and the new one is placed after the `### Sizing Evidence` block.
# The section file must have the exact shape render produces. The result must be
# non-empty and carry exactly one unfenced Automation heading before it replaces
# the body, which is byte-identical to before on any failure.
#
# count -- prints the number of unfenced Automation headings (the same loose
# heading match as insert) in a body file: the fence-aware check the refine skill
# runs on the live body after a write.
#
# revoked -- reads the `gh issue view --json comments` document in --comments and
# prints `revoked=true` when any comment body has a line that equals
# `<!-- cenci-automerge-revoked -->` (the marker /cenci:implement's Phase 9 hold
# posts when it removes automerge:ok) once one trailing CR and surrounding spaces
# and tabs are dropped, else `revoked=false`. A blockquoted line can never equal
# the marker, so a quote reply does not count. The comment author is not checked:
# a forged marker can only cause a withhold. A missing or unreadable file, a
# missing jq, or a document that is not exactly one object whose `comments` is an
# array of objects with string bodies exits 2 and prints no `revoked=` line.
#
# Exit codes: 0 success; 2 invalid input, unreadable file, no `### Sizing
# Evidence` in the body, or an output could not be written. Nothing in this script
# reaches the network or any remote service: it only reads and writes local files.
set -uo pipefail
export LC_ALL=C
unset CDPATH

INFO_LINE='Informational only: babysit grants automerge from the automerge:ok label alone; editing this section grants nothing.'
F_MALFORMED='verdict missing or malformed'
F_POLICY='refinement.automerge not eligible'
F_BROWSER='browserRequired'
F_VISUAL='visual-check signal'
F_REVOKED='automerge-revoked comment'
REVOKED_MARKER='<!-- cenci-automerge-revoked -->'
REASON_CAP=300

# size_rank <letter> -- sets RANK to 1, 2 or 3 for S, M or L and 0 for anything else.
size_rank() {
  case "$1" in
    S) RANK=1 ;;
    M) RANK=2 ;;
    L) RANK=3 ;;
    *) RANK=0 ;;
  esac
}

die() { echo "automation-section.sh: $*" >&2; exit 2; }
usage() {
  echo "usage: automation-section.sh render --policy off|eligible --browser-required true|false --visual-check true|false --revoked true|false --size S|M|L --max-size S|M [--child-size S|M|L ...] --registry <file> --key parent|K/N [--title-file <file>] --out <file>" >&2
  echo "       (--title-file is required for a K/N key and rejected for parent; --child-size is allowed only with --key parent)" >&2
  echo "       automation-section.sh insert --body <file> --section <file>" >&2
  echo "       automation-section.sh count --body <file>" >&2
  echo "       automation-section.sh revoked --comments <file|->" >&2
  exit 2
}

# --- render ------------------------------------------------------------------

RE_VERDICT_ONLY='^(grant|withhold)[[:space:]]*$'
RE_VERDICT_REASON='^(grant|withhold)[[:space:]]+(—|–|--|-)([[:space:]]+(.*))?$'

# parse_tail <text after the colon> -- sets VERDICT and RATIONALE; fails unless
# the text is exactly a verdict token with an optional dash-introduced rationale.
parse_tail() {
  VERDICT=""
  RATIONALE=""
  if [[ "$1" =~ $RE_VERDICT_ONLY ]]; then
    VERDICT="${BASH_REMATCH[1]}"
    return 0
  fi
  if [[ "$1" =~ $RE_VERDICT_REASON ]]; then
    VERDICT="${BASH_REMATCH[1]}"
    RATIONALE="${BASH_REMATCH[4]:-}"
    return 0
  fi
  return 1
}

# trim_high_bytes <text> -- drops trailing bytes >= 0x80 (LC_ALL=C: one byte per
# character), which removes a UTF-8 sequence a byte cut may have split.
trim_high_bytes() {
  local x="$1"
  while [[ -n "${x}" && "${x: -1}" == [$'\x80'-$'\xff'] ]]; do
    x="${x%?}"
  done
  printf '%s' "${x}"
}

# sanitize_reason <rationale> -- prints the stored single-line reason.
sanitize_reason() {
  local s t
  s="$(printf '%s' "$1" | tr '\r\n\t' '   ' | tr -d '[:cntrl:]' | sed -E 's/[[:space:]]+/ /g; s/^ //; s/ $//; s/<!--/<!- -/g')" || return 1
  if [[ ${#s} -gt ${REASON_CAP} ]]; then
    s="${s:0:$((REASON_CAP - 3))}"
    # Drop a UTF-8 sequence the byte cut may have split: through iconv when it
    # works and its result is valid UTF-8, otherwise by trimming trailing high
    # bytes, so a split sequence is never kept.
    t=""
    if command -v iconv > /dev/null 2>&1; then
      t="$(printf '%s' "${s}" | iconv -f UTF-8 -t UTF-8 -c 2> /dev/null)" || true
      if [[ -n "${t}" ]] && printf '%s' "${t}" | iconv -f UTF-8 -t UTF-8 > /dev/null 2>&1; then
        s="${t}"
      else
        s="$(trim_high_bytes "${s}")"
      fi
    else
      s="$(trim_high_bytes "${s}")"
    fi
    s="${s%"${s##*[![:space:]]}"}"
    s="${s}..."
  fi
  [[ -n "${s}" ]] || s="none given"
  printf '%s' "${s}"
}

# count_verdict_positions <text> <closer> -- sets VERDICT_POSITIONS to the number
# of offsets in <text> where <closer> is immediately followed by text parse_tail
# accepts (offset 0 included). Clobbers VERDICT and RATIONALE.
count_verdict_positions() {
  local text="$1" closer="$2" i len cl
  len=${#text}
  cl=${#closer}
  VERDICT_POSITIONS=0
  for ((i = 0; i + cl <= len; i++)); do
    if [[ "${text:i:cl}" == "${closer}" ]] && parse_tail "${text:i+cl}"; then
      VERDICT_POSITIONS=$((VERDICT_POSITIONS + 1))
    fi
  done
}

cmd_render() {
  local policy="" browser="" visual="" revoked="" registry="" key="" out="" title_file="" title="" have_title_file=0
  local size="" max_size="" child_size judged largest_child="" rank_child rank_largest judged_rank
  local -a child_sizes=()
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --policy) [[ $# -ge 2 ]] || usage; policy="$2"; shift 2 ;;
      --browser-required) [[ $# -ge 2 ]] || usage; browser="$2"; shift 2 ;;
      --visual-check) [[ $# -ge 2 ]] || usage; visual="$2"; shift 2 ;;
      --revoked) [[ $# -ge 2 ]] || usage; revoked="$2"; shift 2 ;;
      --size) [[ $# -ge 2 ]] || usage; size="$2"; shift 2 ;;
      --max-size) [[ $# -ge 2 ]] || usage; max_size="$2"; shift 2 ;;
      --child-size) [[ $# -ge 2 ]] || usage; child_sizes+=("$2"); shift 2 ;;
      --registry) [[ $# -ge 2 ]] || usage; registry="$2"; shift 2 ;;
      --key) [[ $# -ge 2 ]] || usage; key="$2"; shift 2 ;;
      --title-file) [[ $# -ge 2 ]] || usage; title_file="$2"; have_title_file=1; shift 2 ;;
      --out) [[ $# -ge 2 ]] || usage; out="$2"; shift 2 ;;
      *) usage ;;
    esac
  done

  # A failed render must never leave a stale, usable section at --out.
  if [[ -n "${out}" ]]; then
    rm -f -- "${out}" || die "cannot clear ${out}"
  fi

  case "${policy}" in
    off | eligible) ;;
    *) die "--policy must be exactly off or eligible, got: ${policy:-<missing>}" ;;
  esac
  case "${browser}" in
    true | false) ;;
    *) die "--browser-required must be exactly true or false, got: ${browser:-<missing>}" ;;
  esac
  case "${visual}" in
    true | false) ;;
    *) die "--visual-check must be exactly true or false, got: ${visual:-<missing>}" ;;
  esac
  case "${revoked}" in
    true | false) ;;
    *) die "--revoked must be exactly true or false, got: ${revoked:-<missing>}" ;;
  esac
  case "${size}" in
    S | M | L) ;;
    *) die "--size must be exactly S, M or L, got: ${size:-<missing>}" ;;
  esac
  case "${max_size}" in
    S | M) ;;
    *) die "--max-size must be exactly S or M, got: ${max_size:-<missing>}" ;;
  esac
  # The judged letter is the ticket's own, unless a split parent passes its
  # children: then the largest child letter is judged and --size is ignored.
  judged="${size}"
  for child_size in ${child_sizes[@]+"${child_sizes[@]}"}; do
    case "${child_size}" in
      S | M | L) ;;
      *) die "--child-size must be exactly S, M or L, got: ${child_size:-<missing>}" ;;
    esac
    size_rank "${child_size}"; rank_child=${RANK}
    size_rank "${largest_child}"; rank_largest=${RANK}
    if [[ ${rank_child} -gt ${rank_largest} ]]; then largest_child="${child_size}"; fi
  done
  if [[ -n "${largest_child}" ]]; then judged="${largest_child}"; fi
  if [[ "${key}" != "parent" ]] && ! [[ "${key}" =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]]; then
    die "--key must be parent or K/N (positive integers), got: ${key:-<missing>}"
  fi
  [[ -n "${registry}" && -f "${registry}" && -r "${registry}" ]] || die "registry file is not readable: ${registry:-<missing>}"
  [[ -n "${out}" ]] || die "--out is required"

  # The child title: required for a K/N key, rejected for parent. The file holds
  # the title exactly as written (the file tool adds one trailing newline, which
  # is the only thing removed); nothing inside it is trimmed or interpreted.
  if [[ "${key}" == "parent" ]]; then
    [[ ${have_title_file} -eq 0 ]] || die "--title-file is not allowed with --key parent"
  else
    [[ ${#child_sizes[@]} -eq 0 ]] || die "--child-size is only allowed with --key parent, got key: ${key}"
    [[ ${have_title_file} -eq 1 ]] || die "--title-file is required for a child key (${key})"
    [[ -n "${title_file}" && -f "${title_file}" && -r "${title_file}" ]] || die "title file is not readable: ${title_file:-<missing>}"
    title="$(cat -- "${title_file}" && printf x)" || die "cannot read the title file ${title_file}"
    title="${title%x}"
    title="${title%$'\n'}"
    [[ -n "${title}" ]] || die "the title file is empty: ${title_file}"
    [[ "${title}" != *$'\n'* ]] || die "the title file holds more than one line: ${title_file}"
  fi

  # Find the one line for this key. `key_lines` counts every line that carries
  # the key (so a duplicate under another title is caught); `exact_lines` counts
  # the lines that match the key's exact shape, and `exact_tail` keeps the text
  # after the closing colon of the first of them.
  #   parent: `automerge (parent)` then `**: ` (bold) or `: ` (plain)
  #   child:  `automerge (K/N) ` + <title>, byte for byte, then the same closers
  # The title is compared as a literal string and is never searched for a verdict.
  local prefix="automerge (${key})" head line rest after bold key_lines=0 exact_lines=0 exact_tail="" exact_after="" exact_closer="" closer
  if [[ "${key}" == "parent" ]]; then head="${prefix}"; else head="${prefix} ${title}"; fi
  while IFS= read -r line || [[ -n "${line}" ]]; do
    line="${line%$'\r'}"
    line="${line%"${line##*[![:space:]]}"}"
    rest="${line#"${line%%[![:space:]]*}"}"
    if [[ "${rest}" == "- "* || "${rest}" == "* "* ]]; then
      rest="${rest:2}"
      rest="${rest#"${rest%%[![:space:]]*}"}"
    fi
    bold=0
    if [[ "${rest}" == '**'* ]]; then
      rest="${rest:2}"
      bold=1
    fi
    [[ "${rest}" == "${prefix}"* ]] || continue
    after="${rest:${#prefix}}"
    case "${after}" in
      "" | " "* | "*"* | ":"*) ;;
      *) continue ;;
    esac
    key_lines=$((key_lines + 1))
    [[ "${rest}" == "${head}"* ]] || continue
    after="${rest:${#head}}"
    if [[ ${bold} -eq 1 ]]; then closer='**: '; else closer=': '; fi
    [[ "${after}" == "${closer}"* ]] || continue
    exact_lines=$((exact_lines + 1))
    if [[ ${exact_lines} -eq 1 ]]; then
      exact_tail="${after:${#closer}}"
      exact_after="${after}"
      exact_closer="${closer}"
    fi
  done < "${registry}"

  # Parse the verdict token; any shortfall is "missing or malformed".
  # parse_tail leaves VERDICT and RATIONALE empty unless it succeeds.
  local malformed=1
  VERDICT=""
  RATIONALE=""
  if [[ ${key_lines} -eq 1 && ${exact_lines} -eq 1 ]]; then
    if parse_tail "${exact_tail}"; then
      malformed=0
      # A child line is ambiguous when its remainder holds another closer that
      # is immediately followed by a well-formed verdict: the matched title may
      # be a shortened one, or the rationale may quote a verdict. Exactly one
      # such position (the matched one) is accepted; the parent key has no title
      # and is not subject to the count.
      if [[ "${key}" != "parent" ]]; then
        count_verdict_positions "${exact_after}" "${exact_closer}"
        if [[ ${VERDICT_POSITIONS} -ne 1 ]]; then malformed=1; fi
        parse_tail "${exact_tail}" || malformed=1
      fi
    fi
  fi
  if [[ ${malformed} -eq 1 ]]; then
    VERDICT=""
    RATIONALE=""
  fi

  # Deciding factor: every override that holds, in the fixed order.
  local deciding="" effective="withhold" reason
  if [[ ${malformed} -eq 1 ]]; then deciding="${F_MALFORMED}"; fi
  if [[ "${policy}" != "eligible" ]]; then deciding="${deciding:+${deciding}, }${F_POLICY}"; fi
  if [[ "${browser}" == "true" ]]; then deciding="${deciding:+${deciding}, }${F_BROWSER}"; fi
  if [[ "${visual}" == "true" ]]; then deciding="${deciding:+${deciding}, }${F_VISUAL}"; fi
  size_rank "${judged}"; judged_rank=${RANK}
  size_rank "${max_size}"
  if [[ ${judged_rank} -gt ${RANK} ]]; then deciding="${deciding:+${deciding}, }size ${judged} exceeds automerge maxSize ${max_size}"; fi
  if [[ "${revoked}" == "true" ]]; then deciding="${deciding:+${deciding}, }${F_REVOKED}"; fi
  if [[ ${malformed} -eq 0 && "${VERDICT}" == "grant" && -z "${deciding}" ]]; then effective="grant"; fi
  [[ -n "${deciding}" ]] || deciding="none"

  reason="$(sanitize_reason "${RATIONALE}")" || die "could not sanitize the rationale"

  local tmpfile
  tmpfile="$(mktemp "${out}.XXXXXX")" || die "cannot create a temporary file beside ${out}"
  if ! printf '### Automation\nautomerge: %s\nReason: %s\nDeciding factor: %s\n%s\n' "${effective}" "${reason}" "${deciding}" "${INFO_LINE}" > "${tmpfile}"; then
    rm -f "${tmpfile}"
    die "cannot write ${out}"
  fi
  if ! mv -f "${tmpfile}" "${out}"; then
    rm -f "${tmpfile}"
    die "cannot place ${out}"
  fi
  printf 'effective=%s\ndeciding=%s\n' "${effective}" "${deciding}"
}

# --- insert ------------------------------------------------------------------

# valid_deciding <text after "Deciding factor: "> -- `none`, or the known
# factors in the fixed order, each at most once, joined by `, `.
valid_deciding() {
  local rest="$1" f idx last=0 split judged_rank
  [[ "${rest}" != "none" ]] || return 0
  while :; do
    split=0
    case "${rest}" in
      *", "*) f="${rest%%, *}"; rest="${rest#*, }"; split=1 ;;
      *) f="${rest}"; rest="" ;;
    esac
    case "${f}" in
      "${F_MALFORMED}") idx=1 ;;
      "${F_POLICY}") idx=2 ;;
      "${F_BROWSER}") idx=3 ;;
      "${F_VISUAL}") idx=4 ;;
      # `size <letter> exceeds automerge maxSize <size>`: only for a pair that
      # really exceeds (M>S, L>S, L>M), so a rank-0 letter never passes.
      "size "?" exceeds automerge maxSize "?)
        size_rank "${f:5:1}"; judged_rank=${RANK}
        size_rank "${f: -1}"
        [[ ${RANK} -ge 1 && ${RANK} -le 2 && ${judged_rank} -gt ${RANK} ]] || return 1
        idx=5 ;;
      "${F_REVOKED}") idx=6 ;;
      *) return 1 ;;
    esac
    [[ ${idx} -gt ${last} ]] || return 1
    last=${idx}
    if [[ ${split} -eq 1 && -z "${rest}" ]]; then return 1; fi
    [[ -n "${rest}" ]] || return 0
  done
}

# validate_section <file> -- the exact five-line shape render produces.
validate_section() {
  local l n=0 l1="" l2="" l3="" l4="" l5=""
  while IFS= read -r l || [[ -n "${l}" ]]; do
    n=$((n + 1))
    [[ "${l}" != *$'\r'* ]] || return 1
    case ${n} in
      1) l1="${l}" ;;
      2) l2="${l}" ;;
      3) l3="${l}" ;;
      4) l4="${l}" ;;
      5) l5="${l}" ;;
      *) return 1 ;;
    esac
  done < "$1"
  [[ ${n} -eq 5 ]] || return 1
  [[ "${l1}" == "### Automation" ]] || return 1
  [[ "${l2}" == "automerge: grant" || "${l2}" == "automerge: withhold" ]] || return 1
  [[ "${l3}" == "Reason: "?* ]] || return 1
  [[ "${l3}" != *"<!--"* ]] || return 1
  [[ "${l3}" != *[[:cntrl:]]* ]] || return 1
  [[ ${#l3} -le $((8 + REASON_CAP)) ]] || return 1
  [[ "${l4}" == "Deciding factor: "?* ]] || return 1
  valid_deciding "${l4#Deciding factor: }" || return 1
  [[ "${l5}" == "${INFO_LINE}" ]] || return 1
  return 0
}

# Shared awk helpers: fenced-code detection, the section-boundary test and the
# loose Automation-heading match (level 3 only, case-insensitive, up to three
# leading spaces, optional closing hashes) that insert and count agree on.
AWK_FUNCS='
function fence_run(s,   ind, rest, c, k) {
  ind = 0
  while (substr(s, ind + 1, 1) == " ") ind++
  if (ind > 3) return 0
  rest = substr(s, ind + 1)
  c = substr(rest, 1, 1)
  if (c != "`" && c != "~") return 0
  k = 1
  while (substr(rest, k + 1, 1) == c) k++
  if (k < 3) return 0
  FCH = c
  FREST = substr(rest, k + 1)
  return k
}
function is_boundary(t) {
  return (t ~ /^(#|##|###)[ \t]/ || t ~ /^<!--/)
}
function is_auto_heading(t,   ind, rest) {
  ind = 0
  while (substr(t, ind + 1, 1) == " ") ind++
  if (ind > 3) return 0
  rest = tolower(substr(t, ind + 1))
  return (rest ~ /^###[ \t]+automation([ \t]+#+)?[ \t]*$/)
}
'

# The body rewrite. Pass 1 drops every stale section (outside fences), pass 2
# places the new one after the first `### Sizing Evidence` block. Exits 3 when
# the body has no `### Sizing Evidence`, 4 when the section file cannot be read
# or is not exactly five lines.
AWK_INSERT='
BEGIN {
  secfile = ENVIRON["AUTOMATION_SECTION_FILE"]
  sn = 0; bad = 0
  while ((rc = (getline sline < secfile)) > 0) sec[++sn] = sline
  if (rc < 0 || sn != 5) bad = 4
  close(secfile)
  n = 0; skipping = 0; infence = 0; need_blank = 0
}
{
  line = $0
  sub(/\r$/, "", line)
  if (skipping) {
    if (is_boundary(line)) skipping = 0
    else next
  }
  if (!infence && is_auto_heading(line)) {
    while (n > 0 && !F[n] && T[n] ~ /^[ \t]*$/) n--
    if (n > 0) need_blank = 1
    skipping = 1
    next
  }
  if (need_blank) {
    if (line !~ /^[ \t]*$/) { n++; L[n] = ""; T[n] = ""; F[n] = 0 }
    need_blank = 0
  }
  r = fence_run(line)
  fenced = 0
  if (infence) {
    fenced = 1
    if (r > 0 && FCH == fchar && r >= flen && FREST ~ /^[ \t]*$/) infence = 0
  } else if (r > 0) {
    fenced = 1
    infence = 1; fchar = FCH; flen = r
  }
  n++; L[n] = $0; T[n] = line; F[n] = fenced
}
END {
  if (bad) exit bad
  si = 0
  for (i = 1; i <= n; i++) {
    if (!F[i] && T[i] ~ /^###[ \t]+Sizing Evidence[ \t]*$/) { si = i; break }
  }
  if (si == 0) exit 3
  e = n + 1
  for (i = si + 1; i <= n; i++) {
    if (!F[i] && is_boundary(T[i])) { e = i; break }
  }
  t = e - 1
  while (t > si && T[t] ~ /^[ \t]*$/) t--
  for (i = 1; i <= t; i++) print L[i]
  print ""
  for (i = 1; i <= sn; i++) print sec[i]
  if (e <= n) {
    print ""
    for (i = e; i <= n; i++) print L[i]
  }
}
'

cmd_insert() {
  local body="" section=""
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --body) [[ $# -ge 2 ]] || usage; body="$2"; shift 2 ;;
      --section) [[ $# -ge 2 ]] || usage; section="$2"; shift 2 ;;
      *) usage ;;
    esac
  done
  [[ -n "${body}" && -f "${body}" && -r "${body}" ]] || die "body file is not readable: ${body:-<missing>}"
  [[ -n "${section}" && -f "${section}" && -r "${section}" ]] || die "section file is not readable: ${section:-<missing>}"
  validate_section "${section}" || die "section file is not a valid ### Automation section: ${section}"

  local dir tmpfile rc headings
  dir="$(dirname "${body}")" || die "cannot resolve the directory of ${body}"
  tmpfile="$(mktemp "${dir}/.automation-section.XXXXXX")" || die "cannot create a temporary file in ${dir}"
  AUTOMATION_SECTION_FILE="${section}" awk "${AWK_FUNCS}${AWK_INSERT}" "${body}" > "${tmpfile}"
  rc=$?
  if [[ ${rc} -eq 3 ]]; then
    rm -f "${tmpfile}"
    die "the body has no ### Sizing Evidence section to place ### Automation after: ${body}"
  fi
  if [[ ${rc} -ne 0 ]]; then
    rm -f "${tmpfile}"
    die "could not rewrite ${body}"
  fi
  # The result must be non-empty and carry exactly one unfenced Automation
  # heading before it may replace the body.
  if [[ ! -s "${tmpfile}" ]]; then
    rm -f "${tmpfile}"
    die "the rewrite of ${body} came out empty; the body is unchanged"
  fi
  if ! headings="$(count_headings "${tmpfile}")" || [[ "${headings}" != "1" ]]; then
    rm -f "${tmpfile}"
    die "the rewrite of ${body} does not carry exactly one ### Automation heading; the body is unchanged"
  fi
  if ! mv -f "${tmpfile}" "${body}"; then
    rm -f "${tmpfile}"
    die "cannot replace ${body}"
  fi
}

# --- count -------------------------------------------------------------------

# Prints the number of Automation headings outside fenced blocks.
AWK_COUNT='
BEGIN { c = 0; infence = 0 }
{
  line = $0
  sub(/\r$/, "", line)
  r = fence_run(line)
  fenced = 0
  if (infence) {
    fenced = 1
    if (r > 0 && FCH == fchar && r >= flen && FREST ~ /^[ \t]*$/) infence = 0
  } else if (r > 0) {
    fenced = 1
    infence = 1; fchar = FCH; flen = r
  }
  if (!fenced && is_auto_heading(line)) c++
}
END { print c }
'

# count_headings <file> -- prints the number; fails when awk fails.
count_headings() {
  awk "${AWK_FUNCS}${AWK_COUNT}" "$1" || return 1
}

cmd_count() {
  local body="" n
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --body) [[ $# -ge 2 ]] || usage; body="$2"; shift 2 ;;
      *) usage ;;
    esac
  done
  [[ -n "${body}" && -f "${body}" && -r "${body}" ]] || die "body file is not readable: ${body:-<missing>}"
  n="$(count_headings "${body}")" || die "could not count the headings in ${body}"
  printf '%s\n' "${n}"
}

# --- revoked -----------------------------------------------------------------

# Exactly one document, an object, whose `comments` is an array of objects with
# string bodies (a `gh issue view --json comments` result); anything else is an
# error. Prints true when any body has a line equal to the marker once one
# trailing CR and surrounding spaces and tabs are dropped.
JQ_REVOKED='
if length != 1 then error("expected exactly one JSON document")
elif (.[0] | type) != "object" then error("the top level is not an object")
elif (.[0].comments | type) != "array" then error("comments is not an array")
elif ([.[0].comments[] | (type == "object") and ((.body | type) == "string")] | all | not) then error("a comment is not an object with a string body")
else
  [.[0].comments[].body | split("\n")[] | sub("\r$"; "") | sub("^[ \t]+"; "") | sub("[ \t]+$"; "")] | any(. == $marker)
end
'

cmd_revoked() {
  local comments="" result
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --comments) [[ $# -ge 2 ]] || usage; comments="$2"; shift 2 ;;
      *) usage ;;
    esac
  done
  [[ "${comments}" == - || ( -f "${comments}" && -r "${comments}" ) ]] || die "comments file is not readable: ${comments:-<missing>}"
  command -v jq > /dev/null 2>&1 || die "jq is required to read ${comments}"
  result="$(jq -rs --arg marker "${REVOKED_MARKER}" "${JQ_REVOKED}" "${comments}" 2> /dev/null)" || die "not a valid issue comments document: ${comments}"
  case "${result}" in
    true | false) ;;
    *) die "unexpected result reading ${comments}" ;;
  esac
  printf 'revoked=%s\n' "${result}"
}

case "${1:-}" in
  render) shift; cmd_render "$@" ;;
  insert) shift; cmd_insert "$@" ;;
  count) shift; cmd_count "$@" ;;
  revoked) shift; cmd_revoked "$@" ;;
  *) usage ;;
esac
