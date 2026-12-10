#!/bin/sh
# bootstrap-worktree.sh — bootstrap a freshly created (or resumed) linked
# worktree from the main checkout (#1654): copy the gitignored paths listed in
# the top-level `worktreeBootstrap.copy` of the worktree's own committed
# .cenci/config.json, then run the optional `worktreeBootstrap.setupCommand`
# under a timeout that kills its whole process tree.
#
# Usage (from the worktree root): sh bootstrap-worktree.sh [--skip-setup]
#   --skip-setup  copy missing entries but never run setupCommand (the
#                 caller passes it on a dirty resumed worktree).
#
# Stdout envelope: notice lines, then on a setup failure the output tail and
# `BOOTSTRAP_LOG=<absolute path>`, and ALWAYS `BOOTSTRAP_STATUS=<unset|done|
# refused|setup-failed>` as the very last line. Refusals are explained on
# stderr as `bootstrap-worktree.sh: refusing <reason>: <entry>`. A non-zero
# exit with no BOOTSTRAP_STATUS line means the script could not run
# (malformed config, missing jq/ps, not a linked worktree, copy failure):
# exit 2 for those, exit 1 for refused and setup-failed.
#
# Trust boundary: config.json is committed, trusted content (same as
# run-gate.sh's gateCommand), so setupCommand runs via `sh -c` unsanitized.
# Copy entries are still validated all-or-nothing before any write, because
# they select secret files to copy: no absolute path, no `.`/`..`/empty
# segment, no `.git` segment or leading `.worktrees` segment (case-
# insensitive), no control character, no symlink (the entry itself, an
# ancestor, or anything inside a listed directory) resolving outside the main
# checkout or not resolving at all, no destination outside the worktree, and
# the path must be gitignored in the worktree (index honoured). File contents
# are never printed: output carries entry paths, counts and status lines only.

ME="bootstrap-worktree.sh"
unset CDPATH GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR
NL='
'

# say — print one line verbatim. Never `echo`: dash's echo expands
# backslash escapes, which would turn a JSON-escaped `\n` in a refused entry
# back into a raw control character.
say() {
  printf '%s\n' "$*"
}

SKIP_SETUP=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --skip-setup) SKIP_SETUP=1 ;;
    *)
      say "${ME}: unknown argument: $1" >&2
      exit 2
      ;;
  esac
  shift
done

ROOT="$(pwd -P)" || { say "${ME}: failed to resolve current working directory." >&2; exit 2; }
case "${ROOT}" in
  /*) ;;
  *) say "${ME}: failed to resolve current working directory." >&2; exit 2 ;;
esac
CONFIG="${ROOT}/.cenci/config.json"

if [ ! -f "${CONFIG}" ]; then
  say "BOOTSTRAP_STATUS=unset"
  exit 0
fi

command -v jq >/dev/null 2>&1 || {
  say "${ME}: jq is required but was not found on PATH." >&2
  exit 2
}

# jq stderr capture through fd 9 (#550) — see run-gate.sh for the rationale:
# never assign /dev/null to JQ_ERR, and close fd 9 before any child command.
if JQ_ERR="$(mktemp 2>/dev/null)"; then
  exec 9>"${JQ_ERR}"
else
  JQ_ERR=""
  exec 9>&2
  say "${ME}: warning: mktemp failed; jq errors are written directly to stderr below" >&2
fi

jq_err_detail() {
  if [ -n "${JQ_ERR}" ]; then
    cat "${JQ_ERR}" 2>/dev/null
  else
    say "(see the jq error printed on stderr above)"
  fi
}

jq_err_cleanup() {
  exec 9>&-
  if [ -n "${JQ_ERR}" ]; then
    rm -f "${JQ_ERR}"
  fi
}

# could_not_run <message> — exit 2 with no status line ("could not run").
could_not_run() {
  say "${ME}: $1" >&2
  jq_err_cleanup
  exit 2
}

# Only the top-level key is read; a copy inside projects[] is ignored.
if ! KEY_TYPE=$(jq -r 'if type == "object" then (.worktreeBootstrap | type) else "config-not-object" end' \
    "${CONFIG}" 2>&9); then
  could_not_run "failed to parse ${CONFIG}: $(jq_err_detail)"
fi
case "${KEY_TYPE}" in
  null)
    jq_err_cleanup
    say "BOOTSTRAP_STATUS=unset"
    exit 0
    ;;
  object) ;;
  config-not-object) could_not_run "invalid ${CONFIG}: expected a JSON object" ;;
  *) could_not_run "invalid worktreeBootstrap: expected an object, got ${KEY_TYPE}" ;;
esac

# Field types. An absent field takes its default; a present field (null
# included) must have the documented type.
if ! COPY_CHECK=$(jq -r '.worktreeBootstrap |
    if has("copy") | not then "absent"
    elif (.copy | type) == "array" and all(.copy[]; type == "string" and length > 0) then "ok"
    else "bad" end' "${CONFIG}" 2>&9); then
  could_not_run "failed to read worktreeBootstrap.copy: $(jq_err_detail)"
fi
case "${COPY_CHECK}" in
  ok|absent) ;;
  *) could_not_run "invalid worktreeBootstrap.copy: expected an array of non-empty strings" ;;
esac

# positive_int_field <field> <default> — validates the field and leaves the
# value in INT_VALUE. Never call it inside $(...): could_not_run must exit
# the script itself, not a subshell.
positive_int_field() {
  if ! INT_RAW=$(jq -r --arg f "$1" '.worktreeBootstrap |
      if has($f) | not then ""
      else (.[$f] | if type == "number" and . == floor and . >= 1 and . <= 9007199254740991
                    then tostring else "bad" end) end' "${CONFIG}" 2>&9); then
    could_not_run "failed to read worktreeBootstrap.$1: $(jq_err_detail)"
  fi
  case "${INT_RAW}" in
    '') INT_VALUE="$2" ;;
    0*|*[!0-9]*) could_not_run "invalid worktreeBootstrap.$1: expected a positive integer" ;;
    *) INT_VALUE="${INT_RAW}" ;;
  esac
}
positive_int_field setupTimeoutSeconds 600
SETUP_TIMEOUT="${INT_VALUE}"
positive_int_field maxFiles 1000
MAX_FILES="${INT_VALUE}"
positive_int_field maxBytes 104857600
MAX_BYTES="${INT_VALUE}"

if ! SETUP_CHECK=$(jq -r '.worktreeBootstrap |
    if has("setupCommand") | not then "absent"
    elif (.setupCommand | type) == "string" then "ok"
    else "bad" end' "${CONFIG}" 2>&9); then
  could_not_run "failed to read worktreeBootstrap.setupCommand: $(jq_err_detail)"
fi
case "${SETUP_CHECK}" in
  ok|absent) ;;
  *) could_not_run "invalid worktreeBootstrap.setupCommand: expected a string" ;;
esac
# Read separately so a trailing newline in the command survives as content
# (an empty string means no setup).
if ! SETUP_COMMAND=$(jq -r '.worktreeBootstrap.setupCommand // ""' "${CONFIG}" 2>&9); then
  could_not_run "failed to read worktreeBootstrap.setupCommand: $(jq_err_detail)"
fi

# One line per entry: `E<entry>` for a plain entry, `C<json>` for an entry
# carrying a control character (printed JSON-escaped, never raw). An `E` line
# therefore never contains a newline.
if ! ENTRIES=$(jq -r '(.worktreeBootstrap.copy // [])[] |
    if (explode | any(.[]; . < 32 or (. >= 127 and . < 160))) then "C" + tojson else "E" + . end' \
    "${CONFIG}" 2>&9); then
  could_not_run "failed to read worktreeBootstrap.copy entries: $(jq_err_detail)"
fi

# cenci.gateOutputLines (#1101) also bounds the setup output tail. A bad
# value warns and keeps the default, exactly as in run-gate.sh.
OUTPUT_LINES=120
if ! OUTPUT_LINES_RAW=$(jq -r '
    if (.cenci? | type) == "object" then
      (if (.cenci.gateOutputLines // null) == null then "" else (.cenci.gateOutputLines | tostring) end)
    else "" end' "${CONFIG}" 2>&9); then
  say "${ME}: warning: failed to read cenci.gateOutputLines: $(jq_err_detail); using default ${OUTPUT_LINES}" >&2
else
  case "${OUTPUT_LINES_RAW}" in
    '') ;;
    0*|*[!0-9]*)
      say "${ME}: warning: invalid cenci.gateOutputLines value '${OUTPUT_LINES_RAW}'; using default ${OUTPUT_LINES}" >&2
      ;;
    *) OUTPUT_LINES="${OUTPUT_LINES_RAW}" ;;
  esac
fi

jq_err_cleanup

# --- Linked-worktree preflight ------------------------------------------------
# The main checkout is the parent of the common git dir; the worktree's own
# git dir must differ from it, and the script must run at the worktree root.
if ! GIT_DIR_RAW=$(git rev-parse --git-dir 2>/dev/null) || [ -z "${GIT_DIR_RAW}" ]; then
  say "${ME}: not inside a git repository" >&2
  exit 2
fi
if ! COMMON_RAW=$(git rev-parse --git-common-dir 2>/dev/null) || [ -z "${COMMON_RAW}" ]; then
  say "${ME}: failed to resolve the common git directory" >&2
  exit 2
fi
if ! GIT_DIR_ABS=$(cd "${ROOT}" && cd "${GIT_DIR_RAW}" && pwd -P) || [ -z "${GIT_DIR_ABS}" ]; then
  say "${ME}: failed to resolve the git directory" >&2
  exit 2
fi
if ! COMMON_ABS=$(cd "${ROOT}" && cd "${COMMON_RAW}" && pwd -P) || [ -z "${COMMON_ABS}" ]; then
  say "${ME}: failed to resolve the common git directory" >&2
  exit 2
fi
if [ "${GIT_DIR_ABS}" = "${COMMON_ABS}" ]; then
  say "${ME}: not a linked worktree" >&2
  exit 2
fi
MAIN_ROOT="${COMMON_ABS%/*}"
case "${MAIN_ROOT}" in
  /?*) ;;
  *) say "${ME}: failed to resolve the main checkout" >&2; exit 2 ;;
esac
if ! MAIN_TOP=$(git -C "${MAIN_ROOT}" rev-parse --show-toplevel 2>/dev/null) || [ -z "${MAIN_TOP}" ] || \
   ! MAIN_TOP=$(cd "${MAIN_TOP}" && pwd -P) || [ "${MAIN_TOP}" != "${MAIN_ROOT}" ]; then
  say "${ME}: failed to verify the main checkout root" >&2
  exit 2
fi
if ! WT_TOP=$(git rev-parse --show-toplevel 2>/dev/null) || [ -z "${WT_TOP}" ] || \
   ! WT_TOP=$(cd "${WT_TOP}" && pwd -P) || [ "${WT_TOP}" != "${ROOT}" ]; then
  say "${ME}: must run from the worktree root" >&2
  exit 2
fi

RUN_SETUP=0
if [ -n "${SETUP_COMMAND}" ] && [ "${SKIP_SETUP}" -eq 0 ]; then
  RUN_SETUP=1
  command -v ps >/dev/null 2>&1 || {
    say "${ME}: ps is required to run setupCommand but was not found on PATH." >&2
    exit 2
  }
  ps -A -o pid= -o ppid= -o stat= >/dev/null 2>&1 || {
    say "${ME}: ps is required to run setupCommand but does not support -A -o pid= -o ppid= -o stat=." >&2
    exit 2
  }
fi

# --- Helpers ------------------------------------------------------------------

# refuse <reason> <entry> — all-or-nothing refusal; nothing has been written.
refuse() {
  say "${ME}: refusing $1: $2" >&2
  say "BOOTSTRAP_STATUS=refused"
  exit 1
}

# Resolve the nearest existing directory ancestor with `pwd -P`, then append
# the missing tail (run-gate.sh). Callers pass only lexically validated paths
# (no `.`/`..`/empty segment), so the appended tail cannot climb out.
canonicalize_dir_allow_missing() {
  cd_candidate="$1"
  cd_tail=""
  while [ ! -d "${cd_candidate}" ]; do
    if [ -L "${cd_candidate}" ]; then
      return 1
    fi
    cd_segment="${cd_candidate##*/}"
    [ -n "${cd_segment}" ] || return 1
    if [ -z "${cd_tail}" ]; then
      cd_tail="${cd_segment}"
    else
      cd_tail="${cd_segment}/${cd_tail}"
    fi
    cd_candidate="${cd_candidate%/*}"
    [ -n "${cd_candidate}" ] || cd_candidate="/"
  done
  cd_resolved=$(cd "${cd_candidate}" 2>/dev/null && pwd -P) || return 1
  [ -n "${cd_resolved}" ] || return 1
  if [ -n "${cd_tail}" ]; then
    printf '%s/%s\n' "${cd_resolved}" "${cd_tail}"
  else
    printf '%s\n' "${cd_resolved}"
  fi
}

# resolve_link_target <absolute path of a symlink> — print the physical path
# the link chain ends at; fail when the chain dangles, loops or cannot be
# resolved. Uses only flag-less readlink, dirname/basename and `pwd -P`.
resolve_link_target() {
  rl_path="$1"
  [ -e "${rl_path}" ] || return 1
  if [ -d "${rl_path}" ]; then
    rl_out=$(cd "${rl_path}" 2>/dev/null && pwd -P) || return 1
    [ -n "${rl_out}" ] || return 1
    printf '%s\n' "${rl_out}"
    return 0
  fi
  rl_hops=0
  while [ -L "${rl_path}" ]; do
    rl_hops=$((rl_hops + 1))
    [ "${rl_hops}" -le 40 ] || return 1
    rl_target=$(readlink "${rl_path}") || return 1
    [ -n "${rl_target}" ] || return 1
    case "${rl_target}" in
      /*) rl_path="${rl_target}" ;;
      *) rl_path="${rl_path%/*}/${rl_target}" ;;
    esac
    rl_dir=$(dirname "${rl_path}") || return 1
    rl_base=$(basename "${rl_path}") || return 1
    case "${rl_base}" in
      ''|.|..|/) return 1 ;;
    esac
    rl_dir_real=$(cd -P "${rl_dir}" 2>/dev/null && pwd -P) || return 1
    [ -n "${rl_dir_real}" ] || return 1
    if [ "${rl_dir_real}" = "/" ]; then
      rl_path="/${rl_base}"
    else
      rl_path="${rl_dir_real}/${rl_base}"
    fi
  done
  [ -e "${rl_path}" ] || return 1
  printf '%s\n' "${rl_path}"
}

inside_main() {
  case "$1" in
    "${MAIN_ROOT}"|"${MAIN_ROOT}"/*) return 0 ;;
  esac
  return 1
}

inside_worktree() {
  case "$1" in
    "${ROOT}"|"${ROOT}"/*) return 0 ;;
  esac
  return 1
}

# check_symlink <link path> <entry> — refuse a dangling or escaping link.
check_symlink() {
  if ! cs_real=$(resolve_link_target "$1"); then
    refuse "symlink that does not resolve" "$2"
  fi
  inside_main "${cs_real}" || refuse "symlink resolving outside the main checkout" "$2"
}

# sum_numbers <newline-separated numbers> — print the total; fail on any
# line that is not a plain (optionally space-padded) digit run.
sum_numbers() {
  awk '
    NF == 0 { next }
    $0 !~ /^[ \t]*[0-9]+[ \t]*$/ { bad = 1 }
    { s += $1 }
    END { if (bad) exit 1; printf "%.0f\n", s }
  ' <<EOF
$1
EOF
}

# entry_paths <entry> — set E_PARENT/E_LEAF and the canonical source and
# destination parents for a lexically validated entry. Returns 2 when a
# parent cannot be resolved inside its checkout (source) and 3 for the
# destination side.
entry_paths() {
  E_LEAF="${1##*/}"
  case "$1" in
    */*) E_PARENT="${1%/*}" ;;
    *) E_PARENT="" ;;
  esac
  if [ -n "${E_PARENT}" ]; then
    E_SRC_PARENT=$(canonicalize_dir_allow_missing "${MAIN_ROOT}/${E_PARENT}") || return 2
    E_DST_PARENT=$(canonicalize_dir_allow_missing "${ROOT}/${E_PARENT}") || return 3
  else
    E_SRC_PARENT="${MAIN_ROOT}"
    E_DST_PARENT="${ROOT}"
  fi
  inside_main "${E_SRC_PARENT}" || return 2
  inside_worktree "${E_DST_PARENT}" || return 3
  E_SRC="${E_SRC_PARENT}/${E_LEAF}"
  E_DST="${E_DST_PARENT}/${E_LEAF}"
  return 0
}

# --- Validation pass (no mutation) ------------------------------------------
SEEN=""
TO_COPY=""
NOTICES=""
PRESENT_COUNT=0
MISSING_COUNT=0
TOTAL_FILES=0

while IFS= read -r line; do
  [ -n "${line}" ] || continue
  case "${line}" in
    C*) refuse "path with a control character" "${line#C}" ;;
    E*) raw="${line#E}" ;;
    *) say "${ME}: internal error reading copy entries" >&2; exit 2 ;;
  esac

  case "${raw}" in
    /*) refuse "absolute path" "${raw}" ;;
    :*) refuse "path starting with a colon" "${raw}" ;;
  esac
  entry="${raw%/}"
  case "/${entry}/" in
    *//*) refuse "path with an empty segment" "${raw}" ;;
  esac
  case "/${entry}/" in
    */./*|*/../*) refuse "path with a dot segment" "${raw}" ;;
  esac
  case "/${entry}/" in
    */.[gG][iI][tT]/*) refuse "path under .git" "${raw}" ;;
  esac
  case "${entry}/" in
    .[wW][oO][rR][kK][tT][rR][eE][eE][sS]/*) refuse "path under .worktrees" "${raw}" ;;
  esac

  case "${NL}${SEEN}" in
    *"${NL}${entry}${NL}"*) continue ;;
  esac
  SEEN="${SEEN}${entry}${NL}"

  entry_paths "${entry}"
  case $? in
    0) ;;
    2) refuse "symlink resolving outside the main checkout" "${raw}" ;;
    *) refuse "destination outside the worktree" "${raw}" ;;
  esac

  if [ ! -e "${E_SRC}" ] && [ ! -L "${E_SRC}" ]; then
    NOTICES="${NOTICES}${ME}: skipping missing source: ${entry}${NL}"
    MISSING_COUNT=$((MISSING_COUNT + 1))
    continue
  fi

  query="${entry}"
  if [ -L "${E_SRC}" ]; then
    check_symlink "${E_SRC}" "${raw}"
    kind=link
  elif [ -d "${E_SRC}" ]; then
    kind=dir
    query="${entry}/"
    if ! links=$(find "${E_SRC}" -type l -print); then
      refuse "directory that cannot be scanned" "${raw}"
    fi
    while IFS= read -r link; do
      [ -n "${link}" ] || continue
      # A name with an embedded newline splits into pieces that are not
      # symlinks under the entry: fail closed rather than skip them.
      case "${link}" in
        "${E_SRC}"/*) ;;
        *) refuse "unsupported file name inside directory" "${raw}" ;;
      esac
      [ -L "${link}" ] || refuse "unsupported file name inside directory" "${raw}"
      check_symlink "${link}" "${raw}"
    done <<EOF
${links}
EOF
  elif [ -f "${E_SRC}" ]; then
    kind=file
  else
    refuse "unsupported file type" "${raw}"
  fi

  # Gitignored in the worktree, index honoured (a tracked file is not
  # ignored). check-ignore matches the literal path and rejects pathspec
  # magic (exit 128), which lands in the fail-closed branch below.
  git -C "${ROOT}" check-ignore -q -- "${query}" >/dev/null 2>&1
  ci_rc=$?
  case "${ci_rc}" in
    0) ;;
    1) refuse "path that is not gitignored" "${raw}" ;;
    *) refuse "path that git check-ignore cannot evaluate" "${raw}" ;;
  esac

  if [ -e "${E_DST}" ] || [ -L "${E_DST}" ]; then
    PRESENT_COUNT=$((PRESENT_COUNT + 1))
    continue
  fi

  case "${kind}" in
    dir)
      if ! items=$(find "${E_SRC}" ! -type d -print); then
        refuse "directory that cannot be scanned" "${raw}"
      fi
      if [ -n "${items}" ]; then
        n=$(printf '%s\n' "${items}" | awk 'END { print NR }') || n=""
        case "${n}" in
          ''|*[!0-9]*) refuse "directory that cannot be counted" "${raw}" ;;
        esac
        TOTAL_FILES=$((TOTAL_FILES + n))
      fi
      ;;
    *) TOTAL_FILES=$((TOTAL_FILES + 1)) ;;
  esac
  TO_COPY="${TO_COPY}${kind} ${entry}${NL}"
done <<EOF
${ENTRIES}
EOF

if [ "${TOTAL_FILES}" -gt "${MAX_FILES}" ]; then
  say "${ME}: refusing copy over maxFiles: ${TOTAL_FILES} files exceed the limit of ${MAX_FILES}" >&2
  say "BOOTSTRAP_STATUS=refused"
  exit 1
fi

# Bytes are summed over regular files only, after the file cap held, so a
# huge tree is refused before any per-file work.
TOTAL_BYTES=0
while IFS= read -r item; do
  [ -n "${item}" ] || continue
  kind="${item%% *}"
  entry="${item#* }"
  entry_paths "${entry}" || refuse "path whose location changed during validation" "${entry}"
  case "${kind}" in
    file)
      if ! b=$(wc -c < "${E_SRC}"); then
        refuse "file that cannot be measured" "${entry}"
      fi
      ;;
    dir)
      if ! sizes=$(find "${E_SRC}" -type f -exec sh -c 'for f do wc -c < "$f" || exit 1; done' sh {} +); then
        refuse "directory that cannot be measured" "${entry}"
      fi
      if ! b=$(sum_numbers "${sizes}"); then
        refuse "directory that cannot be measured" "${entry}"
      fi
      ;;
    *) b=0 ;;
  esac
  b=$(printf '%s' "${b}" | tr -d ' \t')
  case "${b}" in
    ''|*[!0-9]*) refuse "file that cannot be measured" "${entry}" ;;
  esac
  TOTAL_BYTES=$((TOTAL_BYTES + b))
done <<EOF
${TO_COPY}
EOF

if [ "${TOTAL_BYTES}" -gt "${MAX_BYTES}" ]; then
  say "${ME}: refusing copy over maxBytes: ${TOTAL_BYTES} bytes exceed the limit of ${MAX_BYTES}" >&2
  say "BOOTSTRAP_STATUS=refused"
  exit 1
fi

# Mint the run-scoped setup directory (log + watchdog marker) before any
# write. Same hardened base as run-gate.sh: an absolute TMPDIR or /tmp, a
# base dir that is not a symlink and is owned by the current user.
RUN_DIR=""
KEEP_LOG=0
TMP_COPY=""
CMD_PID=""
WD_PID=""

cleanup_run_dir() {
  if [ -n "${RUN_DIR}" ]; then
    if [ "${KEEP_LOG}" -eq 1 ]; then
      rm -f "${RUN_DIR}/timed-out"
    else
      rm -rf "${RUN_DIR}"
    fi
  fi
}

# Installed before the run dir is minted and the first byte is copied, so a
# signal at any later point removes the in-flight temp copy and the run dir.
on_signal() {
  [ -n "${CMD_PID}" ] && kill_tree "${CMD_PID}"
  [ -n "${WD_PID}" ] && kill_tree "${WD_PID}"
  [ -n "${TMP_COPY}" ] && rm -rf "${TMP_COPY}"
  cleanup_run_dir
  exit 2
}
trap on_signal INT TERM HUP

if [ "${RUN_SETUP}" -eq 1 ]; then
  case "${TMPDIR:-/tmp}" in
    /*) LOG_BASE_DIR="${TMPDIR:-/tmp}/cenci" ;;
    *) LOG_BASE_DIR="/tmp/cenci" ;;
  esac
  if mkdir -p -m 700 "${LOG_BASE_DIR}" 2>/dev/null && \
     [ ! -L "${LOG_BASE_DIR}" ] && \
     OWNER_UID="$(id -u)" && [ -n "${OWNER_UID}" ] && \
     [ -n "$(find "${LOG_BASE_DIR}" -maxdepth 0 -user "${OWNER_UID}" 2>/dev/null)" ] && \
     RUN_DIR="$(mktemp -d "${LOG_BASE_DIR}/bootstrap-XXXXXX" 2>/dev/null)" && \
     [ -n "${RUN_DIR}" ] && [ -d "${RUN_DIR}" ] && [ ! -L "${RUN_DIR}" ]; then
    :
  else
    say "${ME}: failed to create a run-scoped setup log directory under ${LOG_BASE_DIR}" >&2
    exit 2
  fi
fi

# --- Mutation pass --------------------------------------------------------------
if [ -n "${NOTICES}" ]; then
  printf '%s' "${NOTICES}"
fi

COPIED=0
while IFS= read -r item; do
  [ -n "${item}" ] || continue
  entry="${item#* }"
  # Re-resolve right before writing: an earlier entry of this run (e.g. a
  # copied symlink) may have changed what a later entry's parent points at.
  entry_paths "${entry}"
  case $? in
    0) ;;
    2)
      cleanup_run_dir
      refuse "symlink resolving outside the main checkout" "${entry}"
      ;;
    *)
      cleanup_run_dir
      refuse "destination outside the worktree" "${entry}"
      ;;
  esac
  # Never overwrite: an overlapping earlier entry may already have created it.
  if [ -e "${E_DST}" ] || [ -L "${E_DST}" ]; then
    PRESENT_COUNT=$((PRESENT_COUNT + 1))
    continue
  fi
  # Copy to a run-scoped sibling and rename into place, so an interrupted or
  # failed copy never leaves a half-populated destination that a re-run would
  # mistake for "already present".
  # A hard kill skips the trap and leaves a non-ignored temp copy; drop those.
  for stale in "${E_DST}".bootstrap-tmp.*; do
    if [ -e "${stale}" ] || [ -L "${stale}" ]; then rm -rf "${stale}"; fi
  done
  TMP_COPY="${E_DST}.bootstrap-tmp.$$"
  copied_ok=0
  if mkdir -p "${E_DST_PARENT}" && cp -RPp "${E_SRC}" "${TMP_COPY}"; then
    # Re-check: never let mv nest into or overwrite a destination that appeared.
    if [ -e "${E_DST}" ] || [ -L "${E_DST}" ]; then
      rm -rf "${TMP_COPY}"
      TMP_COPY=""
      PRESENT_COUNT=$((PRESENT_COUNT + 1))
      continue
    fi
    mv "${TMP_COPY}" "${E_DST}" && copied_ok=1
  fi
  if [ "${copied_ok}" -ne 1 ]; then
    rm -rf "${TMP_COPY}"
    TMP_COPY=""
    cleanup_run_dir
    say "${ME}: failed to copy: ${entry}" >&2
    exit 2
  fi
  TMP_COPY=""
  COPIED=$((COPIED + 1))
done <<EOF
${TO_COPY}
EOF

say "${ME}: copied ${COPIED} entries (${TOTAL_FILES} files, ${TOTAL_BYTES} bytes); ${PRESENT_COUNT} already present, ${MISSING_COUNT} missing in the main checkout"

if [ "${RUN_SETUP}" -eq 0 ]; then
  say "BOOTSTRAP_STATUS=done"
  exit 0
fi

# --- Setup with a process-tree timeout -----------------------------------------
# `timeout` is not portable and dash creates no process group without a TTY,
# so the tree is found by walking descendants in a `ps` snapshot.

# live_tree <pid> — print <pid> and its live (non-zombie) descendants.
live_tree() {
  lt_snap=$(ps -A -o pid= -o ppid= -o stat=) || return 1
  awk -v root="$1" '
    $1 ~ /^[0-9]+$/ { n++; id[n] = $1; par[$1] = $2; st[$1] = $3 }
    END {
      want[root] = 1
      changed = 1
      while (changed) {
        changed = 0
        for (i = 1; i <= n; i++) {
          p = id[i]
          if (!(p in want) && (par[p] in want)) { want[p] = 1; changed = 1 }
        }
      }
      for (i = 1; i <= n; i++) {
        p = id[i]
        if ((p in want) && st[p] !~ /^Z/) print p
      }
    }
  ' <<EOF
${lt_snap}
EOF
}

# kill_tree <pid> — freeze the tree (STOP, re-walking until no new member
# appears), TERM and resume it, then KILL anything still alive after a grace.
kill_tree() {
  case "$1" in
    ''|0*|*[!0-9]*) return 1 ;;
  esac
  kt_all=" "
  kt_round=0
  while [ "${kt_round}" -lt 5 ]; do
    kt_round=$((kt_round + 1))
    kt_found=$(live_tree "$1") || break
    kt_new=0
    for kt_pid in ${kt_found}; do
      case "${kt_pid}" in
        ''|0*|*[!0-9]*) continue ;;
      esac
      case "${kt_all}" in
        *" ${kt_pid} "*) continue ;;
      esac
      kill -STOP "${kt_pid}" 2>/dev/null
      kt_all="${kt_all}${kt_pid} "
      kt_new=1
    done
    [ "${kt_new}" -eq 1 ] || break
  done
  for kt_pid in ${kt_all}; do
    kill -TERM "${kt_pid}" 2>/dev/null
    kill -CONT "${kt_pid}" 2>/dev/null
  done
  kt_snap=$(ps -A -o pid= -o stat=) || kt_snap=""
  kt_left=""
  for kt_pid in ${kt_all}; do
    if printf '%s\n' "${kt_snap}" | awk -v p="${kt_pid}" '$1 == p && $2 !~ /^Z/ { f = 1 } END { exit !f }'; then
      kt_left="${kt_left} ${kt_pid}"
    fi
  done
  if [ -n "${kt_left}" ]; then
    sleep 1
    for kt_pid in ${kt_left}; do
      kill -KILL "${kt_pid}" 2>/dev/null
    done
  fi
  return 0
}

LOG="${RUN_DIR}/setup.log"
MARKER="${RUN_DIR}/timed-out"

( cd "${ROOT}" && exec sh -c "${SETUP_COMMAND}" ) </dev/null >"${LOG}" 2>&1 &
CMD_PID=$!
( sleep "${SETUP_TIMEOUT}"; : > "${MARKER}"; kill_tree "${CMD_PID}" ) </dev/null >/dev/null 2>&1 &
WD_PID=$!

wait "${CMD_PID}"
rc=$?
if [ -f "${MARKER}" ]; then
  # The watchdog fired: let it finish its grace-period KILL step.
  wait "${WD_PID}"
else
  kill_tree "${WD_PID}"
  wait "${WD_PID}" 2>/dev/null
fi
TIMED_OUT=0
if [ -f "${MARKER}" ]; then
  TIMED_OUT=1
fi
CMD_PID=""
WD_PID=""
trap - INT TERM HUP

if [ "${rc}" -eq 0 ] && [ "${TIMED_OUT}" -eq 0 ]; then
  cleanup_run_dir
  if [ -e "${RUN_DIR}" ]; then
    say "${ME}: warning: failed to remove setup log directory ${RUN_DIR}" >&2
  fi
  say "${ME}: setup command succeeded"
  say "BOOTSTRAP_STATUS=done"
  exit 0
fi

KEEP_LOG=1
cleanup_run_dir

if ! TOTAL_LINES="$(awk 'END { print NR }' "${LOG}" 2>&1)"; then
  say "${ME}: warning: failed to count setup output lines; truncation notice may be inaccurate" >&2
  TOTAL_LINES=0
fi
case "${TOTAL_LINES}" in
  ''|*[!0-9]*) TOTAL_LINES=0 ;;
esac
if [ "${TOTAL_LINES}" -gt "${OUTPUT_LINES}" ]; then
  say "${ME}: output truncated: showing the last ${OUTPUT_LINES} of ${TOTAL_LINES} lines."
fi
if ! tail -n "${OUTPUT_LINES}" "${LOG}"; then
  say "${ME}: warning: failed to read setup output log for display" >&2
fi
# Keep the envelope ^-anchored even when the output lacks a final newline.
if [ -s "${LOG}" ] && [ "$(tail -c 1 "${LOG}" | wc -l | tr -d '[:space:]')" -eq 0 ]; then
  printf '\n'
fi

if [ "${TIMED_OUT}" -eq 1 ]; then
  say "${ME}: setup command timed out after ${SETUP_TIMEOUT}s"
else
  say "${ME}: setup command failed with exit status ${rc}"
fi
say "BOOTSTRAP_LOG=${LOG}"
say "BOOTSTRAP_STATUS=setup-failed"
exit 1
