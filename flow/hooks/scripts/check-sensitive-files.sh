#!/bin/sh
# Keep a channel for fixed denials even when parser stderr is suppressed.
true 8>&2 || exec 2>/dev/null  # stderr may already be closed
exec 8>&2

# PreToolUse hook: warn before writing to sensitive files (env files,
# credentials/secrets/keys, SSH/keystore files). Runs unconditionally in
# every repo — unlike guard-main-worktree.sh, this hook does not gate on
# cenci configuration.
#
# Hardening: the file path is extracted via jq's field-scoped
# '.tool_input.file_path' with a fallback to '.tool_input.filePath' against
# properly parsed JSON (not a raw-text grep/sed), so a lookalike
# "file_path"-shaped substring in an unrelated field (e.g. old_string) can no
# longer be mistaken for the real path. The fallback is driven by an explicit
# emptiness check (not jq's bare '//', which only falls back on null/false,
# not on an empty string) so a present-but-empty file_path correctly falls
# through to filePath instead of short-circuiting to the empty-path allow
# below. Missing jq, a JSON parse failure, a non-absolute file_path, or the
# absence of both realpath and readlink -f each fail closed (block) rather
# than silently allowing the write.
#
# The extracted path is canonicalized (symlinks resolved, "."/".." segments
# lexically collapsed) using the same parent-anchored resolver as
# guard-main-worktree.sh. The blocklist case statement is then run against
# BOTH the raw file_path and the canonicalized path — a match on either
# blocks (union, not canonical-only). This is deliberate: canonical-only
# matching would let a symlink literally named e.g. ".env" that resolves to
# a benign target slip through, regressing today's raw-name behavior; raw-
# only matching would miss a benign-looking name that resolves to a
# sensitive canonical target. The union preserves today's raw-name blocking
# while adding canonical-path protection, with no regressions either way.
#
# Second input mode (#795): when tool_input.file_path/filePath are both
# absent but tool_input.command is non-empty (a Bash tool call), the same
# blocklist is applied to every `>`/`>>`/`>|`/`tee` write target found in the
# command, extracted via the shared lib/bash-write-targets.sh tokenizer.
# This mode runs unconditionally in every repo too, matching the
# Write|Edit arm's unconditional behavior (ticket #795, Q2). The tokenizer
# is a precision layer, not a completeness proof: when it extracts ZERO
# targets from a command that still looks like it might write, the
# empty-parse backstop scans the raw command text for this guard's markers
# (check_sensitive_raw) and blocks on a hit — an unmodelled shell construct
# costs a false positive, never a silent permit. See the lib header's
# "Threat model and accepted residuals" block for the coverage boundary. A
# recognized, strictly-shaped apply_patch envelope (#1036, recognized via
# bwt_is_apply_patch_payload/bwt_apply_patch_targets) branches onto its own
# declared Add/Update/Delete/Move targets before the tokenizer ever sees the
# diff body, and suppresses this backstop's raw-text marker scan in that
# case — see the Bash arm below.
#
# CHANGED-VARIABLE and cwd-change checks (#816): the supported expansions
# ($HOME/${HOME}/~, $PWD/${PWD}, $TMPDIR/${TMPDIR}/${TMPDIR:-/tmp}) and the
# relative-target join to this hook's $(pwd) both assume the command does not
# change them first. The Bash arm computes bwt_changed_vars once and, per
# target, BEFORE bwt_expand_safe_vars, blocks a target whose leading expansion
# uses a variable the command changes (`HOME=/x; echo k > $HOME/.ssh/...`),
# naming it and asking for a literal absolute path; that block wins over the
# supported-expansion allowance. A relative target is blocked ("relative
# target cannot be resolved after a directory change") when the command
# contains cd, pushd, popd, eval, source or a command-position `.`. Because
# this hook runs in every repo, that relative block is an accepted over-block
# where guard-main-worktree.sh is inactive (unconfigured repos). apply_patch
# declared targets are never shell-expanded and keep their $(pwd) join.
# Claude Code mods: a mod's tool.call can approve past this plugin hook, or
# answer the call itself so it never runs; this is a workflow safeguard, not
# enforcement against other installed mods. See SECURITY.md and
# https://code.claude.com/docs/en/plugins/mods/events

# Reserve stderr for fixed guard messages. Tool and shell errors may contain
# raw JSON, command text, diff lines or paths. Never spool those to disk.
exec 2>/dev/null
LIB_DIR="${0%/*}"
[ "$LIB_DIR" = "$0" ] && LIB_DIR="."
guard_diagnostics() {
  [ -f "$LIB_DIR/lib/guard-diagnostics.sh" ] && . "$LIB_DIR/lib/guard-diagnostics.sh"
}
guard_block() {
  trap '' PIPE  # A disconnected reader cannot turn a denial into exit 141.
  _guard_reason=$1
  if [ "$1" = canary ]; then
    # $2 is the validated receipt label "<n> <total> <tool>"; any other shape
    # keeps the unnumbered line (#2011).
    case "${2:-}" in
      [1-9]\ [1-9]\ Bash | [1-9]\ [1-9]\ apply_patch)
        _guard_probe=${2#* }
        printf 'Expected guard check — probe %s of %s (%s): Refusing to write to the test environment file.\n' \
          "${2%% *}" "${_guard_probe%% *}" "${_guard_probe#* }" >&8 ;;
      *) printf '%s\n' 'Expected guard check — Refusing to write to the test environment file.' >&8 ;;
    esac
  elif ! ( guard_diagnostics && guard_message "$1" ) >&8; then
    printf '%s\n' 'BLOCKED: [unverifiable/diagnostics] Guard message unavailable. Check the installed guards.' >&8
  fi
  exit 2
}

# Developer harness only. An absent observer, failed clock, broken helper
# or closed pipe must never change a decision, including exit 2.
guard_on_exit() {
  ( guard_diagnostics && guard_measure sensitive "$1" "$_guard_observer" "$_guard_reason" "$_guard_start" ) >&3 || :
  exit "$1"
}
_guard_observer=
case "${1:-}" in
  --observe|--observe-claude|--observe-codex)
    _guard_observer=$1
    _guard_reason=unknown
    _guard_start=$(date +%s%3N </dev/null 3>&- 8>&-) || _guard_start=
    trap 'guard_on_exit "$?"' 0 ;;
esac

command -v jq >/dev/null 2>&1 || guard_block unverifiable/jq
INPUT=$(cat) || guard_block unverifiable/json

# Capture tap (#1212): evidence plumbing for flow/codex/native-hooks.test.sh,
# which needs the payload cwd and this hook process's cwd from a REAL Codex run.
# Inert unless CENCI_CODEX_HOOK_CAPTURE_DIR names an absolute, existing,
# non-symlink directory owned by the current user and not group/world-writable.
# Write-only: it writes exactly one JSON line (tool_name, payload cwd, hook
# pwd, whether tool_input carries a `workdir`) into a fresh per-call mktemp
# file, and never the command or diff body. Every failure is
# swallowed and the function always returns 0, so it can never change this
# hook's exit code or stderr. It runs before any decision on purpose: a call
# that is later blocked is exactly the one the runner needs to see. This hook's
# POLICY is unchanged (#1212 Q5): it does not adopt guard-main-worktree.sh's
# "payload cwd must equal the hook cwd" rule for relative apply_patch targets
# and keeps joining them to its own cwd. The narrow residual: a Bash-routed
# apply_patch whose per-call workdir (invisible here -- Codex drops it from the
# payload) holds a symlink to a sensitive file that the hook's own cwd lacks.
capture_tap() {
  [ -n "${CENCI_CODEX_HOOK_CAPTURE_DIR:-}" ] || return 0
  case "$CENCI_CODEX_HOOK_CAPTURE_DIR" in
    /*) ;;
    *) return 0 ;;
  esac
  { [ -d "$CENCI_CODEX_HOOK_CAPTURE_DIR" ] && [ ! -L "$CENCI_CODEX_HOOK_CAPTURE_DIR" ] && [ -O "$CENCI_CODEX_HOOK_CAPTURE_DIR" ]; } || return 0
  # A group/world-writable directory lets another user pre-plant entries, so
  # the tap stays off there (mode string chars 6 and 9 are the group and
  # other write bits). Each call then creates its OWN file with mktemp (an
  # O_EXCL regular file), never appending to a pre-existing path that could
  # be a FIFO, device or swapped symlink.
  _cap_mode=$(ls -ld "$CENCI_CODEX_HOOK_CAPTURE_DIR" 2>/dev/null) || return 0
  case "$_cap_mode" in
    ?????w* | ????????w*) return 0 ;;
  esac
  _cap_pwd=$(pwd 2>/dev/null) || return 0
  _cap_line=$(printf '%s' "$INPUT" | jq -c --arg hook_pwd "$_cap_pwd" '{
      tool_name: (.tool_name // null),
      payload_cwd: (.cwd // null),
      hook_pwd: $hook_pwd,
      tool_input_has_workdir: (.tool_input | if type == "object" then has("workdir") else false end)
    }' 2>/dev/null) || return 0
  [ -n "$_cap_line" ] || return 0
  _cap_file=$(mktemp "$CENCI_CODEX_HOOK_CAPTURE_DIR/check-sensitive-files.XXXXXX" 2>/dev/null) || return 0
  { printf '%s\n' "$_cap_line" > "$_cap_file"; } 2>/dev/null
  return 0
}
# The dedicated #1212 cwd experiment is separate from path-free measurements.
[ -n "$_guard_observer" ] || capture_tap

# Dual-mode extraction (#795): a single jq call extracts EITHER the
# Write|Edit file_path/filePath field OR, when neither is present, the Bash
# tool_input.command string. Two logical values are printed, one per line:
# line 1 is the resolved file_path/filePath (or empty string), and every
# remaining line (2 onward, rejoined with newlines) is tool_input.command (or
# empty) — rejoining rather than taking a single line 2 means an embedded
# literal newline inside a multi-line Bash command is never truncated.
# Explicit emptiness checks throughout (never bare '//', which only falls
# back on null/false, not on an empty string — flow/docs/shell-scripting-
# gotchas.md rule 2).
if ! JQ_OUT=$(printf '%s' "$INPUT" | jq -r '
    (if (.tool_input.file_path // "") != "" then
       .tool_input.file_path
     elif (.tool_input.filePath // "") != "" then
       .tool_input.filePath
     else
       ""
     end),
    (.tool_input.command // "")
  '); then
  guard_block unverifiable/json
fi

# Split JQ_OUT's two logical values without depending on sed (kept out of
# this hook's tool dependency footprint): `read` (a shell builtin) peels off
# line 1, then `cat` passes the remainder straight through, preserving any
# embedded newlines in a multi-line Bash command.
FILE_PATH=$(printf '%s\n' "$JQ_OUT" | { IFS= read -r JQ_LINE1; printf '%s' "$JQ_LINE1"; }) || guard_block unverifiable/json
TOOL_COMMAND=$(printf '%s\n' "$JQ_OUT" | { IFS= read -r _ && cat; }) || guard_block unverifiable/json

[ -z "$FILE_PATH" ] && [ -z "$TOOL_COMMAND" ] && exit 0

# Detect a path resolver able to canonicalize an *existing* path. Prefer
# realpath; fall back to GNU readlink -f (probed via a known-existing path so
# BSD/other readlink implementations that lack -f are rejected here, not at
# use time). Neither available → fail closed.
if command -v realpath >/dev/null 2>&1; then
  resolve_path() { realpath "$1"; }
elif readlink -f / >/dev/null 2>&1; then
  resolve_path() { readlink -f "$1"; }
else
  guard_block unverifiable/resolver
fi

# Lexically collapse "." and ".." segments in an absolute path, without
# touching the filesystem. Used both as the sole normalization for
# not-yet-existing paths and as a final cleanup pass after a parent-anchored
# resolve (whose re-appended tail may itself contain traversal segments).
lexical_collapse() {
  path="$1"
  # Split on '/', rebuild collapsing '.' and '..' against the accumulated stack.
  # Disable globbing for the unquoted split so path segments containing glob
  # metacharacters (*, ?, [) are never pathname-expanded.
  old_ifs=$IFS
  IFS='/'
  set -f
  # shellcheck disable=SC2086 # intentional IFS='/' word-splitting to
  # enumerate path segments; globbing is disabled via `set -f` above.
  set -- $path
  set +f
  IFS=$old_ifs
  result=""
  for seg in "$@"; do
    case "$seg" in
      "" | ".") ;;
      "..")
        result="${result%/*}"
        ;;
      *)
        result="$result/$seg"
        ;;
    esac
  done
  [ -z "$result" ] && result="/"
  printf '%s\n' "$result"
}

# canonicalize_path <abs-path> — parent-anchored canonicalization shared by
# both arms below: prints the canonical form (symlinks resolved via the
# nearest existing ancestor, "."/".." collapsed) to stdout and returns 0.
# Only ever feeds *existing* paths to the resolver, sidestepping
# realpath/readlink -f divergence on non-existent trailing components. When
# the path itself does not exist, walks up toward / to find the nearest
# *existing* ancestor — not just the immediate parent — so a symlink several
# levels above a not-yet-existing tail still gets resolved ("/" always
# exists, so the walk terminates). Returns 1 (prints nothing) when a path
# component is a symlink node ([ -L ], no dereference) that does not resolve
# to an existing target ([ -e ] false — dangling target or ELOOP cycle), or
# when resolve_path itself fails; callers must fail closed (block) on that.
# Mirrors guard-main-worktree.sh's canonicalize_target.
canonicalize_path() {
  _cp_path="$1"
  if [ -e "$_cp_path" ]; then
    resolve_path "$_cp_path" 2>/dev/null || return 1
    return 0
  fi
  _cp_ancestor="$_cp_path"
  _cp_tail=""
  while [ -n "$_cp_ancestor" ] && [ ! -d "$_cp_ancestor" ]; do
    if [ -L "$_cp_ancestor" ] && [ ! -e "$_cp_ancestor" ]; then
      return 1
    fi
    _cp_seg="${_cp_ancestor##*/}"
    if [ -z "$_cp_tail" ]; then
      _cp_tail="$_cp_seg"
    else
      _cp_tail="$_cp_seg/$_cp_tail"
    fi
    _cp_ancestor="${_cp_ancestor%/*}"
  done
  [ -z "$_cp_ancestor" ] && _cp_ancestor="/"
  _cp_resolved_ancestor=$(resolve_path "$_cp_ancestor" 2>/dev/null) || return 1
  lexical_collapse "$_cp_resolved_ancestor/$_cp_tail"
}

# Guard canary receipt (#1411): evidence for flow/codex/guard-canary.sh check
# that THIS guard denied one of the canary's probes. Called only at the .env
# deny below. Success selects the planned probe diagnostic, and the call's
# stdout carries the label "<n> <total> <tool>" that numbers it (#2011;
# lib/guard-receipt.sh). It writes only
# when <path> is <run-dir>/<slug>-<n>.env, the run dir's basename
# is cenci-guard-canary-<16 lowercase hex>, the run dir is a real directory
# (not a symlink) owned by the current user and not group/world-writable, and
# its probes.tsv (a regular file, not a symlink, at most 16 KiB and read
# through a bounded stream, whose HEX line names this run)
# lists probe <n> for check-sensitive-files with exactly <path> as its target.
# guard-canary.sh plan writes probes.tsv only after its own self-check, so the
# self-check never leaves a receipt. The receipt is a fresh mktemp file
# (O_EXCL, never an existing path) receipt-check-sensitive-files-<n>.XXXXXX
# holding the single line V1<TAB>check-sensitive-files<TAB><hex><TAB><n><TAB>
# <tool_name>; it never carries the command, the diff or the path. Same safe-
# write pattern as capture_tap above.
canary_receipt() {
  _cr_target="$1"
  case "$_cr_target" in
    /*/*.env) ;;
    *) return 1 ;;
  esac
  _cr_run="${_cr_target%/*}"
  _cr_base="${_cr_run##*/}"
  case "$_cr_base" in
    cenci-guard-canary-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;;
    *) return 1 ;;
  esac
  _cr_hex="${_cr_base#cenci-guard-canary-}"
  _cr_stem="${_cr_target##*/}"
  _cr_stem="${_cr_stem%.env}"
  _cr_n="${_cr_stem##*-}"
  [ "$_cr_n" != "$_cr_stem" ] || return 1
  case "$_cr_n" in
    "" | *[!0-9]*) return 1 ;;
  esac
  [ -f "$LIB_DIR/lib/guard-receipt.sh" ] || return 1
  . "$LIB_DIR/lib/guard-receipt.sh" || return 1
  guard_canary_record check-sensitive-files "$_cr_run" "$_cr_hex" "$_cr_n" "$_cr_target"
}

# Check against sensitive file patterns. Run against BOTH the raw path and
# the canonicalized path — block (exit 2) if either matches (see header
# comment for the union-matching rationale). Shared by both arms below.
check_sensitive() {
  case "$1" in
    *.env|*.env.*|*/.env|*/.env.*)
      if _cr_label=$(canary_receipt "$1" </dev/null 2>/dev/null); then
        guard_block canary "$_cr_label"
      fi
      guard_block policy/environment
      ;;
    *credentials*|*secrets*|*secret.*|*.pem|*.key|*.pfx|*.p12)
      guard_block policy/sensitive
      ;;
    *id_rsa*|*id_ed25519*|*id_ecdsa*|*.keystore|*.jks)
      guard_block policy/key
      ;;
  esac
}

# check_sensitive_raw <raw-command> — the empty-parse backstop's marker scan
# (#795): applied to a whole Bash command string, not a single path, when the
# tokenizer saw a write candidate but extracted ZERO targets (the observable
# proxy for "we did not understand this command" — e.g. brace expansion like
# `{tee,cat} /repo/.env`). Blocks (exit 2) if the raw text mentions any
# sensitive marker anywhere.
#
# Deliberately SUBSTRING-form markers, not check_sensitive's whole-path
# globs: those are anchored for path endings — `*.env` matches a string
# *ending* in .env, so it would hit `{tee,cat} /repo/.env` but miss
# `tee /repo/.env && echo ok`. Each marker below is the substring core of a
# check_sensitive pattern; the two lists MUST stay in sync — every
# check_sensitive pattern needs a covering marker here, pinned by the
# marker-sync contract test in check-sensitive-files.test.sh.
#
# Over-blocking is the accepted cost: a command the tokenizer cannot model
# that merely *mentions* a marker (e.g. `-> .env` inside a quoted string) is
# blocked. The alternative — zero targets silently means allow — is the
# fail-open path #795's refinement forbids ("neither guard may gain a
# fail-open path"); a false positive here can be rephrased around, a silent
# permit cannot.
check_sensitive_raw() {
  case "$1" in
    *.env*)
      guard_block unsupported/marker
      ;;
    *credentials*|*secrets*|*secret.*|*.pem*|*.key*|*.pfx*|*.p12*)
      guard_block unsupported/marker
      ;;
    *id_rsa*|*id_ed25519*|*id_ecdsa*|*.keystore*|*.jks*)
      guard_block unsupported/marker
      ;;
    *)
      return 0
      ;;
  esac
}

if [ -n "$FILE_PATH" ]; then
  case "$FILE_PATH" in
    /*) ;;
    *)
      guard_block unverifiable/relative
      ;;
  esac

  # Parent-anchored canonicalization via the shared canonicalize_path
  # (see its definition above) — fails closed on an unresolvable path or an
  # ancestor component that is a dangling/looping symlink.
  if ! CANONICAL_PATH=$(canonicalize_path "$FILE_PATH"); then
    guard_block unverifiable/path
  fi

  check_sensitive "$FILE_PATH"
  check_sensitive "$CANONICAL_PATH"

  exit 0
elif [ -n "$TOOL_COMMAND" ]; then
  # Bash arm (#795): tool_input.command redirection/tee write targets are
  # extracted via the shared lib and checked against the same blocklist as
  # the Write|Edit arm above. Runs unconditionally (Q2) -- no config gate.
  BWT_LIB="$LIB_DIR/lib/bash-write-targets.sh"
  if [ ! -r "$BWT_LIB" ]; then
    guard_block unverifiable/parser
  fi
  # shellcheck source=./lib/bash-write-targets.sh
  . "$BWT_LIB"

  # apply_patch envelope recognition (#1036): branches BEFORE the ordinary
  # bwt_has_write_candidate early-exit so the shell tokenizer never sees the
  # diff body. See the header's "Second input mode" paragraph.
  BWT_APPLY_PATCH=0
  if bwt_is_apply_patch_payload "$TOOL_COMMAND"; then
    BWT_AP_TARGETS=$(bwt_apply_patch_targets "$TOOL_COMMAND")
    BWT_AP_STATUS=$?
    case "$BWT_AP_STATUS" in
      0)
        BWT_APPLY_PATCH=1
        BWT_TARGETS="$BWT_AP_TARGETS"
        ;;
      9)
        # Not the strict shape (shell-composed) -- fall through unchanged to
        # the existing bwt_has_write_candidate/bwt_extract_targets path below.
        BWT_APPLY_PATCH=0
        ;;
      3)
        guard_block unverifiable/awk
        ;;
      8)
        guard_block unsupported/patch
        ;;
      *)
        guard_block unverifiable/parser
        ;;
    esac
  fi

  if [ "$BWT_APPLY_PATCH" -eq 0 ]; then
    bwt_has_write_candidate "$TOOL_COMMAND" || exit 0

    # bwt_extract_targets fails closed (non-zero, no output) when awk is
    # missing from PATH, when the command is too long to safely inspect (#795
    # round 2, Fix D), or when wc is missing from PATH (#795 round 3, needed by
    # the length pre-check) -- an empty result in any of these cases must never
    # be treated as "no write targets found" (which would silently allow the
    # command). These failure modes get distinct exit codes (3 through 8) from
    # bwt_extract_targets so the message here is accurate rather than
    # misreporting one failure as another.
    # Only a verified mismatch (1) proceeds to extraction. Preserve any
    # inspection error for the same denial handler without a second try.
    bwt_is_read_only "$TOOL_COMMAND" "$LIB_DIR/lib"
    BWT_EXTRACT_STATUS=$?
    case "$BWT_EXTRACT_STATUS" in
      0) exit 0 ;;
      1)
        BWT_TARGETS=$(bwt_extract_targets "$TOOL_COMMAND")
        BWT_EXTRACT_STATUS=$?
        ;;
    esac
    if [ "$BWT_EXTRACT_STATUS" -eq 8 ]; then
      trap '' PIPE
      _guard_reason=unverifiable/parser
      printf 'BLOCKED: [%s] Shell inspection failed. Check the installed guard and parser tools.\n' "$_guard_reason" >&8
      exit 2
    fi
    if [ "$BWT_EXTRACT_STATUS" -ne 0 ]; then
      case "$BWT_EXTRACT_STATUS" in
        3) guard_block unverifiable/awk ;;
        4) guard_block unsupported/length ;;
        5) guard_block unverifiable/wc ;;
        6) guard_block unsupported/brace ;;
        7) guard_block unsupported/quoted ;;
        10) guard_block unverifiable/python ;;
        11) guard_block unsupported/script ;;
        *) guard_block unverifiable/parser ;;
      esac
    fi
  fi
  # Empty-parse backstop (#795): zero extracted targets is byte-identical
  # for "this command genuinely writes nothing" and "the tokenizer met a
  # construct it does not model" (brace expansion, heredoc bodies, arbitrary
  # metacharacter gluing). When the command still looks like it might write
  # (bwt_zero_parse_suspicious: any `>`, or a delimited `tee` token), scan
  # the RAW command text for this guard's sensitive markers and block on a
  # hit — an unmodelled construct costs a false positive, never a silent
  # permit. Without this, `{tee,cat} /repo/.env` extracted nothing and was
  # silently allowed (#795 review rounds 1-5, the non-converging root cause).
  #
  # Gated on BWT_APPLY_PATCH=0 (#1036): once a bare apply_patch envelope was
  # successfully recognized and parsed, BWT_TARGETS already holds its real
  # declared targets (never empty on that success path), so this backstop
  # must never re-scan the diff BODY text for sensitive-marker-shaped noise
  # that is not a real write.
  if [ "$BWT_APPLY_PATCH" -eq 0 ] && [ -z "$BWT_TARGETS" ]; then
    if bwt_zero_parse_suspicious "$TOOL_COMMAND"; then
      check_sensitive_raw "$TOOL_COMMAND"
    fi
    exit 0
  fi

  # Relative-target cwd resolution (root AGENTS.md, #1036 review Fix 5):
  # computed once, unconditionally, used by every relative BWT_TARGET below
  # (not just apply_patch ones -- this is the same join point regardless of
  # source). Checked explicitly -- never unchecked command substitution on
  # this security-critical path; an unchecked `$(pwd)` failure would
  # silently collapse to a root-relative path and undermine hardening.
  # Mirrors guard-main-worktree.sh's BWT_CWD pattern (introduced for the
  # same apply_patch relative-target join in this same ticket).
  if ! BWT_CWD=$(pwd) || [ -z "$BWT_CWD" ]; then
    guard_block unverifiable/cwd
  fi

  # Changed-variable set (#816 gap 3): computed once, only for the ordinary
  # tokenizer path with at least one extracted target (the zero-target
  # backstop above has already exited). bwt_changed_vars prints the subset of
  # HOME/PWD/TMPDIR/CWD the raw command can change before a write; it fails
  # closed itself when awk is missing (prints all four), so a non-zero status
  # here is a real awk failure and blocks. apply_patch declared targets are
  # never shell-expanded and keep their unchanged $BWT_CWD join, so neither
  # check below applies to them.
  BWT_CHANGED=""
  BWT_CWD_CHANGED=0
  if [ "$BWT_APPLY_PATCH" -eq 0 ]; then
    if ! BWT_CHANGED=$(bwt_changed_vars "$TOOL_COMMAND"); then
      guard_block unverifiable/parser
    fi
    case "
$BWT_CHANGED
" in
      *"
CWD
"*) BWT_CWD_CHANGED=1 ;;
    esac
  fi

  while IFS= read -r BWT_TARGET; do
    [ -z "$BWT_TARGET" ] && continue

    bwt_is_exempt_device "$BWT_TARGET" && continue

    # #816 gap 3: a target whose leading $HOME/~/$PWD/$TMPDIR expansion uses
    # a variable this same command changes (or, for $PWD, a directory change)
    # cannot be expanded against this hook's environment -- bash would write
    # somewhere else, so a sensitive real target could hide behind a benign
    # hook-environment expansion. Checked BEFORE bwt_expand_safe_vars, so this
    # block wins over the supported-expansion allowance.
    if [ "$BWT_APPLY_PATCH" -eq 0 ] && [ -n "$BWT_CHANGED" ]; then
      if ! BWT_CHANGED_VAR=$(bwt_target_changed_var "$BWT_TARGET" "$BWT_CHANGED"); then
        guard_block unverifiable/parser
      fi
      if [ -n "$BWT_CHANGED_VAR" ]; then
        case "$BWT_CHANGED_VAR" in
          PWD) guard_block unverifiable/pwd ;;
          HOME) guard_block unverifiable/home ;;
          TMPDIR) guard_block unverifiable/tmpdir ;;
          *) guard_block unverifiable/target ;;
        esac
      fi
    fi

    # #1036: an apply_patch declared path is the literal, verbatim payload
    # text -- under a quoted heredoc delimiter (the only form recognized) the
    # body is never shell-expanded, so expanding $HOME/$TMPDIR/etc. here
    # would misreport what the tool actually writes to.
    if [ "$BWT_APPLY_PATCH" -eq 1 ]; then
      BWT_EXPANDED="$BWT_TARGET"
    else
      BWT_EXPANDED=$(bwt_expand_safe_vars "$BWT_TARGET")
    fi

    # #1045 review, Fix 9: which unresolved-test applies depends on the SOURCE
    # of the target. bwt_is_unresolved models shell-expansion residue, which
    # only the tokenizer path can have; an apply_patch declared path comes out
    # of a never-expanded (non-expanding-delimiter) heredoc body, so `$`, a
    # backtick, and `(` in it are ordinary filename characters and blocking on
    # them rejected legitimate writes like `reports/summary (1).csv`. See
    # bwt_is_unresolved_literal for what stays fail-closed on that path.
    BWT_UNRESOLVED=0
    if [ "$BWT_APPLY_PATCH" -eq 1 ]; then
      bwt_is_unresolved_literal "$BWT_EXPANDED" && BWT_UNRESOLVED=1
    else
      bwt_is_unresolved "$BWT_EXPANDED" && BWT_UNRESOLVED=1
    fi

    if [ "$BWT_UNRESOLVED" -eq 1 ]; then
      guard_block unverifiable/target
    fi

    case "$BWT_EXPANDED" in
      /*) BWT_ABS="$BWT_EXPANDED" ;;
      *)
        # #816 gap 3: a relative target is joined to this hook's own cwd only
        # when the command cannot change the directory first (no cd, pushd,
        # popd, eval, source or command-position `.`); otherwise the join
        # would name a file bash never writes. Accepted over-block: this hook
        # runs in every repo, so `cd /x && echo y > out.txt` now blocks here
        # even where guard-main-worktree.sh is inactive (unconfigured repos).
        if [ "$BWT_CWD_CHANGED" -eq 1 ]; then
          guard_block unverifiable/directory
        fi
        BWT_ABS="$BWT_CWD/$BWT_EXPANDED"
        ;;
    esac

    BWT_COLLAPSED=$(lexical_collapse "$BWT_ABS")

    # Symlink resolution (#795 final round): the two lexical forms above
    # never touch the filesystem, so `>> notes.txt` where notes.txt symlinks
    # to .env matched nothing. Canonicalize via the same parent-anchored
    # canonicalize_path the Write|Edit arm uses, and check the union of all
    # three forms (raw + collapsed + canonical) — same union rationale as
    # the header comment. Fails closed on an unresolvable component.
    if ! BWT_CANON=$(canonicalize_path "$BWT_ABS"); then
      guard_block unverifiable/path
    fi

    check_sensitive "$BWT_ABS"
    check_sensitive "$BWT_COLLAPSED"
    check_sensitive "$BWT_CANON"
  done <<BWT_TARGETS_EOF
$BWT_TARGETS
BWT_TARGETS_EOF

  exit 0
else
  exit 0
fi
