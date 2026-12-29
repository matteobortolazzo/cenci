#!/bin/sh
# Keep a channel for fixed denials even when parser stderr is suppressed.
true 8>&2 || exec 2>/dev/null  # stderr may already be closed
exec 8>&2

# PreToolUse hook: keep the main worktree read-only for Write/Edit and for
# Bash redirection/tee write targets (#795) — only in repos configured for
# cenci (gated on neutral config with legacy fallback).
# File changes must land inside a feature worktree (.worktrees/) so they ship
# in PRs. This catches subagents that accidentally use relative paths, and
# planning sessions that touch source files before a plan is saved —
# permission rules cannot enforce this under --dangerously-skip-permissions,
# but hooks still run.
# Writes that legitimately live in the main worktree are allowlisted below:
# saved plans (.plans/), Claude Code's own native Plan Mode storage
# (.claude/plans/, e.g. ~/.claude/plans/), and temp paths.
# /cenci:configure writes (.cenci/, .claude/,
# AGENTS.md, CLAUDE.md, .gitignore, .mcp.json, and everything else it
# generates) are NOT allowlisted here — configure creates its own feature
# worktree and ships its changes as a PR like every other skill; see
# flow/skills/configure/SKILL.md's "Create Worktree" section.
#
# Git location check (#2073): a Bash command that assigns GIT_DIR or
# GIT_WORK_TREE, or writes core.worktree with `git config`, is refused
# (policy/git-location). Such commands can leave core.worktree in the shared
# config and break the host checkout. See bwt_has_git_location_override in
# lib/bash-write-targets.sh for what it matches and what it does not.
#
# Root reported elsewhere (#2089): a leftover core.worktree can make git report
# a root that does not contain the current directory. Every check then runs on
# the nearest directory holding a .git entry, if it has a cenci config. So when
# the key names ANOTHER cenci-configured checkout, writes from this session's
# checkout into that other checkout's main tree are ALLOWED. Not covered: a key
# naming a parent of the checkout. The guard is also off from inside a
# subdirectory the key names (one with no cenci config), and below a stray
# invalid `.git` directory inside the checkout.
#
# TMPDIR widening (#749): several skills follow shell-rules' repo-wide
# `${TMPDIR:-/tmp}/cenci/<name>-<scope>.md` body-file convention (e.g.
# refine's `${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-body.md` ticket-body
# temp file). Under a custom TMPDIR that write is outside the pre-existing
# /tmp/*, /private/tmp/*, /var/folders/* arms and would be blocked. Below,
# the allowlist additionally admits paths under a canonicalized $TMPDIR,
# gated on TMPDIR being set, absolute, resolvable to an existing directory,
# and neither equal to, an ancestor of, nor a descendant of (i.e. nested
# inside) the resolved repo root. The descendant rejection matters just as
# much as the ancestor one: a TMPDIR set to e.g. $ROOT/tmp would otherwise set
# TMPDIR_ALLOW to that path and allowlist writes under a main-worktree
# subtree, defeating the guard's purpose. A `*/cenci/*.md` glob-only arm was
# considered and rejected: it matches any
# fully-resolved absolute path containing a `cenci` path segment, so
# `~/src/cenci/AGENTS.md` in *this* repo's own main worktree would be
# silently allowed too — gutting the guard for the very repo it protects.
# Canonicalizing $TMPDIR itself has no such repo-name hole and automatically
# covers every skill's convention, not just one.
#
# Symmetric out-of-repo-root policy (#1072): BOTH arms below allow an
# absolute target that canonicalizes to somewhere OUTSIDE the repository's
# scope root outright, never even reaching the allowlist/block logic -- this
# guard's purpose is keeping THIS repo's main worktree read-only, not
# blocking every possible Write/Edit/Bash write anywhere on the filesystem.
# This is what lets a Claude Code session maintain its own persistent memory
# (~/.claude/projects/<slug>/memory/...) via Write/Edit, and lets
# /cenci:configure's documented `jq '...' ~/.claude/settings.json >
# ~/.claude/settings.json.tmp` Bash pattern through. Canonicalize-before-decide
# ordering is load-bearing on both arms: the repo-scope decision is always
# made on the CANONICAL form of the target (resolve_path/canonicalize_target,
# parent-anchored for not-yet-existing paths), never the lexical (pre-symlink,
# pre-"..") form -- so a symlink or ".." sequence that lexically starts
# outside the repo but resolves back into it is still caught, and an in-root
# absolute target still falls through to the exact same
# allowlist/TMPDIR-widening/block logic on both arms.
#
# "The repository" is scoped to a shared SCOPE_ROOT (computed once below,
# after the config gate and ROOT resolution), not the literal $ROOT this
# hook's own `git rev-parse --show-toplevel` call returns. In a real linked
# feature worktree (`git worktree add .worktrees/<id>-<desc>`), $ROOT is the
# FEATURE worktree, not the main one -- a literal "outside $ROOT" check would
# therefore allow main-worktree writes outright whenever the session cwd is
# inside a feature worktree, gutting the guard's core purpose. SCOPE_ROOT is
# instead derived from `git rev-parse --git-common-dir`'s parent, adopted only
# when that common dir is a genuine `.git` directory AND its parent is a
# strict ancestor of the resolved $ROOT (the linked-worktree case);
# otherwise SCOPE_ROOT falls back to the resolved $ROOT (the ordinary
# main-worktree-session case, where the two coincide). If the `--git-common-
# dir` derivation itself errors (the git command fails, or its result cannot
# be resolved to an existing directory), SCOPE_ROOT_OK is set to 0 and both
# arms fail closed at their decision site with a "could not be classified"
# message -- never "targets the main worktree", which is reserved for genuine
# main-worktree-targeting blocks and is asserted verbatim by
# flow/tests/parity/contract-lib.sh's drive_worktree_guard. Computing
# SCOPE_ROOT does NOT itself exit, so the guard stays a no-op for calls that
# never reach a decision site (unconfigured repos, non-git dirs, Bash calls
# with no extracted write target).
#
# Accepted residual: whenever the common dir is not a `.git` directory, or
# its parent is NOT a strict ancestor of the resolved $ROOT, SCOPE_ROOT falls
# back to $ROOT and main-worktree writes from that session are allowed. A
# worktree created OUTSIDE the main worktree (e.g. `git worktree add ../wt`
# instead of the cenci convention `.worktrees/<id>-<desc>` inside the repo)
# is the illustrative example, but the same fallback also covers
# `--separate-git-dir` layouts, bare repos (whose common dir is the bare
# `<name>.git` directory itself, not a `.git` directory), and submodules --
# any layout where the common-dir derivation does not resolve to a genuine
# `.git` directory whose parent is an ancestor of $ROOT falls into this same
# residual, not just the one worktree-outside-the-repo example. This follows
# directly from the derivation rule above and is deliberate, not a bug --
# see #1072's Risks.
#
# Deliberate remaining differences between the two arms (unaffected by
# #1072): a non-absolute Write|Edit file_path is always rejected outright,
# never reaching the scope-root decision; an extracted RELATIVE Bash write
# target is rejected per #810 Fix 2, with the apply_patch envelope exception
# per #1036 -- see the "PARSED RELATIVE Bash targets" and "EXCEPTION (#1036)"
# paragraphs immediately below for the full rationale.
#
# PARSED RELATIVE Bash targets get their own, separate policy (#810 Fix 2):
# this hook process's cwd is not trustworthy evidence of where a relative
# target actually resolves, since the command text itself can `cd` first.
# Even a lexically allowlisted shape can resolve under the wrong directory
# or traverse a symlink in the command's effective cwd. Extracted relative
# targets are therefore rejected; callers must use an absolute target so it
# can be canonicalized before the allowlist/repo-scope decision. Constructs
# that produce zero extracted targets retain the bounded backstop/residual
# documented in the Bash-arm comment below and adapter-contract.md.
#
# EXCEPTION (#1036, narrowed by #1212): a relative target declared inside a
# recognized, strictly-shaped apply_patch envelope (bwt_is_apply_patch_payload
# / bwt_apply_patch_targets in lib/bash-write-targets.sh) is resolved against
# this hook's own cwd instead of being rejected -- but only when the call's
# effective working directory can be shown to BE that cwd. The #810
# cwd-distrust rationale above does not apply to the command TEXT of that
# shape: the strict envelope precondition means no `cd`/`&&`/`;`/pipe/
# assignment/subshell can appear anywhere in the command. It says nothing
# about the tool's per-call `workdir`, which Codex omits from the PreToolUse
# payload: a Bash-routed `apply_patch <<'EOF'` can run in a directory this hook
# never sees. The join therefore requires tool_name == "apply_patch" (a direct
# patch call, whose directory is the session cwd) AND a payload `cwd` that is
# an absolute, control-character-free path whose canonical form equals the
# canonical form of this hook's cwd. Anything else -- a missing or Bash
# tool_name, a missing/relative/odd cwd, a cwd naming a different directory --
# exits 2 with "effective working directory cannot be determined; use an
# absolute feature-worktree path" (over-block, never allow). Resolution is
# still cwd-join-then-canonicalize (never lexical trust) -- the joined path is
# fed through the same canonicalize_target the rest of this arm uses, so a
# `..`-escape out of an allowlisted-looking relative shape is still caught
# before the allowlist/repo-scope decision. Absolute declared targets never
# needed a cwd and are decided exactly as before.
#
# CHANGED-VARIABLE check (#816): the supported expansions ($HOME/${HOME}/~,
# $PWD/${PWD}, $TMPDIR/${TMPDIR}/${TMPDIR:-/tmp}) are resolved against THIS
# hook's environment, which is wrong when the command itself reassigns the
# variable (`HOME=<root>; echo x > ~/AGENTS.md`) or changes directory before a
# $PWD write. The Bash arm therefore computes bwt_changed_vars once (raw-text
# scan, lib/bash-write-targets.sh) and, per target, after the exempt-device
# skip and BEFORE bwt_expand_safe_vars, blocks a target whose leading
# expansion uses a changed variable -- naming the variable, or "changes the
# working directory or PWD", and asking for a literal absolute path. The block
# wins over the supported-expansion allowance. eval, source and a
# command-position `.` mark every variable changed; other re-parse verbs
# (timeout, env, xargs) run a child process and mark nothing. Literal absolute
# targets and apply_patch declared targets (never shell-expanded) are
# unaffected; relative targets already block under #810.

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
        printf 'Expected guard check — probe %s of %s (%s): test write targets the main worktree.\n' \
          "${2%% *}" "${_guard_probe%% *}" "${_guard_probe#* }" >&8 ;;
      *) printf '%s\n' 'Expected guard check — test write targets the main worktree.' >&8 ;;
    esac
  elif ! ( guard_diagnostics && guard_message "$1" ) >&8; then
    printf '%s\n' 'BLOCKED: [unverifiable/diagnostics] Guard message unavailable. Check the installed guards.' >&8
  fi
  exit 2
}

# Developer harness only. An absent observer, failed clock, broken helper
# or closed pipe must never change a decision, including exit 2.
guard_on_exit() {
  ( guard_diagnostics && guard_measure main "$1" "$_guard_observer" "$_guard_reason" "$_guard_start" ) >&3 || :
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

# Only enforce in repos configured for cenci. .cenci/config.json is canonical;
# .claude/config.json remains a read-only migration signal. In unconfigured repos this
# guard must be a no-op: the plugin is installed globally, but the worktree
# workflow only applies where the user opted in.
#
# Where git cannot resolve this directory (it fails, or reports a root that
# does not exist), the config is looked up in the ancestors and only the git
# location check below runs: that state is what invites the overrides (#2073).
# The legacy file counts only beside a `.git` entry, so a home-level
# .claude/config.json is not mistaken for cenci setup.
LOCATION_ONLY=0
if ROOT=$(git -C "$(pwd)" rev-parse --show-toplevel 2>/dev/null) && [ -d "$ROOT" ]; then
  # A reported root that does not contain this directory is replaced by the
  # checkout around it, when that one is configured (#2089). If the physical
  # root cannot be read, compare the text: an empty value would match every
  # directory. The trailing "/" strip makes a root of "/" contain everything.
  if _cwd=$(pwd -P) && [ -n "$_cwd" ]; then
    _root=$(cd "$ROOT" 2>/dev/null && pwd -P) || _root=$ROOT
    [ -n "$_root" ] || _root=$ROOT
    case "$_cwd/" in
      "${_root%/}"/*) ;;
      *)
        _dir=$_cwd
        while [ -n "$_dir" ] && [ ! -e "$_dir/.git" ]; do
          _dir=${_dir%/*}
        done
        if [ -n "$_dir" ] && { [ -f "$_dir/.cenci/config.json" ] || [ -f "$_dir/.claude/config.json" ]; }; then
          ROOT=$_dir
        fi
        ;;
    esac
  fi
  [ -f "$ROOT/.cenci/config.json" ] || [ -f "$ROOT/.claude/config.json" ] || exit 0
else
  _dir=$(pwd -P) || exit 0
  while [ -n "$_dir" ]; do
    if [ -f "$_dir/.cenci/config.json" ] || { [ -f "$_dir/.claude/config.json" ] && [ -e "$_dir/.git" ]; }; then
      LOCATION_ONLY=1
      break
    fi
    _dir=${_dir%/*}
  done
  [ "$LOCATION_ONLY" = 1 ] || exit 0
fi

command -v jq >/dev/null 2>&1 || guard_block unverifiable/jq
INPUT=$(cat) || guard_block unverifiable/json

# Capture tap (#1212): evidence plumbing for flow/codex/native-hooks.test.sh,
# which needs the payload cwd and this hook process's cwd from a REAL Codex run
# (they are the inputs to the relative apply_patch predicate below). Inert
# unless CENCI_CODEX_HOOK_CAPTURE_DIR names an absolute, existing, non-symlink
# directory owned by the current user and not group/world-writable. Write-only:
# it writes exactly one JSON line (tool_name, payload cwd, hook pwd, whether
# tool_input carries a `workdir`) into a fresh per-call mktemp file, and never
# the command or diff body. Every failure is swallowed and
# the function always returns 0, so it can never change this hook's exit code
# or stderr. It runs before any decision on purpose: a call that is later
# blocked is exactly the one the runner needs to see.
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
  _cap_file=$(mktemp "$CENCI_CODEX_HOOK_CAPTURE_DIR/guard-main-worktree.XXXXXX" 2>/dev/null) || return 0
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
# Explicit emptiness check, not a bare `//` chain: jq's `//` only falls back on
# null/false and would treat a present-but-empty file_path ("") as truthy,
# short-circuiting past filePath to the empty-path allow below.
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

# Direct-apply_patch shape and payload cwd (#1212), read separately so the
# command-bearing extraction above keeps its exact contract. Line 1 is "1" only
# when tool_name is exactly "apply_patch" (the tool Codex names for a direct
# patch call; a Bash-routed heredoc arrives as "Bash"), else "0". Line 2 is the
# payload `cwd` only when it is a string that starts with "/" and carries no
# control character (a newline would split this two-line protocol, and the
# `$(...)` below would strip a trailing one), else empty. Validation lives in
# jq so a hostile value never reaches the shell as a newline.
if ! JQ_SHAPE=$(printf '%s' "$INPUT" | jq -r '
    (if .tool_name == "apply_patch" then "1" else "0" end),
    (.cwd | if type == "string" and startswith("/")
               and (explode | all(. >= 32 and . != 127))
            then . else "" end)
  '); then
  guard_block unverifiable/json
fi

# Split JQ_OUT's two logical values without depending on sed (kept out of
# this guard's tool dependency footprint): `read` (a shell builtin) peels off
# line 1, then `cat` passes the remainder straight through, preserving any
# embedded newlines in a multi-line Bash command.
FILE_PATH=$(printf '%s\n' "$JQ_OUT" | { IFS= read -r JQ_LINE1; printf '%s' "$JQ_LINE1"; }) || guard_block unverifiable/json
TOOL_COMMAND=$(printf '%s\n' "$JQ_OUT" | { IFS= read -r _ && cat; }) || guard_block unverifiable/json
PAYLOAD_DIRECT_PATCH=$(printf '%s\n' "$JQ_SHAPE" | { IFS= read -r JQ_LINE1; printf '%s' "$JQ_LINE1"; }) || guard_block unverifiable/json
PAYLOAD_CWD=$(printf '%s\n' "$JQ_SHAPE" | { IFS= read -r _ && cat; }) || guard_block unverifiable/json

[ -z "$FILE_PATH" ] && [ -z "$TOOL_COMMAND" ] && exit 0

# Git location check (#2073), ahead of the Bash arm: these commands carry no
# `>` or `tee`, so that arm would allow them unread.
if [ -z "$FILE_PATH" ]; then
  BWT_LIB="$LIB_DIR/lib/bash-write-targets.sh"
  if [ ! -r "$BWT_LIB" ]; then
    guard_block unverifiable/parser
  fi
  # shellcheck source=./lib/bash-write-targets.sh
  . "$BWT_LIB"
  bwt_mentions_git_location "$TOOL_COMMAND"
  case "$?" in
    0)
      # A recognized apply_patch body is file content. Only a successful parse
      # skips the scan; a mere mention of apply_patch does not.
      if ! bwt_is_apply_patch_payload "$TOOL_COMMAND" \
        || ! bwt_apply_patch_targets "$TOOL_COMMAND" >/dev/null; then
        bwt_has_git_location_override "$TOOL_COMMAND"
        case "$?" in
          0) guard_block policy/git-location ;;
          1) ;;
          3) guard_block unverifiable/awk ;;
          4) guard_block unsupported/length ;;
          5) guard_block unverifiable/wc ;;
          *) guard_block unverifiable/parser ;;
        esac
      fi
      ;;
    1) ;;
    *) guard_block unverifiable/parser ;;
  esac
fi
[ "$LOCATION_ONLY" = 1 ] && exit 0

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

# canonicalize_target <path> -- parent-anchored canonicalization shared by
# the Bash arm below (#795): prints the canonical form of an absolute path
# to stdout and returns 0, reusing resolve_path/lexical_collapse exactly like
# the Write|Edit arm's own inline ancestor walk below (never reimplemented).
# Returns 1 (prints nothing) when a path component is an unresolvable
# symlink (dangling target or ELOOP cycle) or resolve_path itself fails.
canonicalize_target() {
  _ct_path="$1"
  if [ -e "$_ct_path" ]; then
    resolve_path "$_ct_path" 2>/dev/null || return 1
    return 0
  fi
  _ct_ancestor="$_ct_path"
  _ct_tail=""
  while [ -n "$_ct_ancestor" ] && [ ! -d "$_ct_ancestor" ]; do
    if [ -L "$_ct_ancestor" ] && [ ! -e "$_ct_ancestor" ]; then
      return 1
    fi
    _ct_seg="${_ct_ancestor##*/}"
    if [ -z "$_ct_tail" ]; then
      _ct_tail="$_ct_seg"
    else
      _ct_tail="$_ct_seg/$_ct_tail"
    fi
    _ct_ancestor="${_ct_ancestor%/*}"
  done
  [ -z "$_ct_ancestor" ] && _ct_ancestor="/"
  _ct_resolved_ancestor=$(resolve_path "$_ct_ancestor" 2>/dev/null) || return 1
  lexical_collapse "$_ct_resolved_ancestor/$_ct_tail"
}

# SCOPE_ROOT derivation (#1072) -- see the header comment's "Symmetric
# out-of-repo-root policy" paragraph for the full rationale. Computed once
# here, shared by both arms' repo-scope pre-checks below. Every step is
# checked explicitly; no unchecked command substitution on this
# security-critical path (root AGENTS.md). On any derivation error,
# SCOPE_ROOT_OK is set to 0 and this code does NOT exit -- the flag is
# consumed only at the two decision sites (the Write|Edit arm's pre-check and
# the Bash arm's repo-scope pre-check), keeping the guard a no-op for calls
# that never reach a decision site.
SCOPE_ROOT_OK=1
if ! RESOLVED_ROOT=$(resolve_path "$ROOT" 2>/dev/null); then
  SCOPE_ROOT_OK=0
  SCOPE_ROOT="$ROOT"
elif ! SCOPE_CWD=$(pwd) || [ -z "$SCOPE_CWD" ]; then
  SCOPE_ROOT_OK=0
  SCOPE_ROOT="$RESOLVED_ROOT"
else
  SCOPE_ROOT="$RESOLVED_ROOT"
  # Not `-C "$ROOT"`: this process's cwd is already guaranteed to be inside
  # the same repo as $ROOT (the earlier `git -C "$(pwd)" rev-parse
  # --show-toplevel` config-gate call already succeeded from this same cwd, a
  # root replaced there is the checkout around this cwd (#2089), and nothing in
  # this script changes this process's directory), and
  # --git-common-dir's answer does not depend on which subdirectory of the
  # working tree it is run from -- but when its result IS relative, git
  # prints it relative to the CURRENT DIRECTORY, not to $ROOT, so it must be
  # joined against $SCOPE_CWD (never $ROOT) below.
  if GIT_COMMON_DIR=$(git rev-parse --git-common-dir 2>/dev/null); then
    case "$GIT_COMMON_DIR" in
      /*) ;;
      *) GIT_COMMON_DIR="$SCOPE_CWD/$GIT_COMMON_DIR" ;;
    esac
    if RESOLVED_COMMON_DIR=$(resolve_path "$GIT_COMMON_DIR" 2>/dev/null); then
      COMMON_DIR_PARENT="${RESOLVED_COMMON_DIR%/*}"
      [ -z "$COMMON_DIR_PARENT" ] && COMMON_DIR_PARENT="/"
      if RESOLVED_COMMON_PARENT=$(resolve_path "$COMMON_DIR_PARENT" 2>/dev/null); then
        # Two conditions must BOTH hold to adopt the common dir's parent as
        # SCOPE_ROOT: the common dir must be a genuine `.git` directory, and
        # its parent must be a strict ancestor of $RESOLVED_ROOT. The `.git`
        # basename test is not cosmetic -- in a BARE repository holding its
        # worktrees inside itself (`git init --bare ~/proj.git` +
        # `git worktree add ~/proj.git/wt`), the common dir is `~/proj.git`
        # and its parent `~` IS a strict ancestor of `~/proj.git/wt`, so the
        # ancestor test alone would adopt the user's entire home directory as
        # "the repository" -- putting every out-of-repo path under the
        # main-worktree allowlist and blocking exactly the
        # ~/.claude/projects/<slug>/memory/... writes #1072 exists to allow.
        # A linked worktree of an ordinary (non-bare) repository always has a
        # `.git`-named common dir, so this test costs that case nothing.
        if [ "${RESOLVED_COMMON_DIR##*/}" = ".git" ]; then
          case "$RESOLVED_ROOT" in
            "$RESOLVED_COMMON_PARENT"/*)
              # $RESOLVED_COMMON_PARENT is a strict ancestor of
              # $RESOLVED_ROOT -- a real linked feature worktree; adopt the
              # main worktree as scope.
              SCOPE_ROOT="$RESOLVED_COMMON_PARENT"
              ;;
            *)
              # Not a strict ancestor: the ordinary main-worktree-session
              # case (the two coincide) or the accepted out-of-tree-worktree
              # residual documented above -- keep SCOPE_ROOT = RESOLVED_ROOT.
              ;;
          esac
        fi
      else
        SCOPE_ROOT_OK=0
      fi
    else
      SCOPE_ROOT_OK=0
    fi
  else
    SCOPE_ROOT_OK=0
  fi
fi

# scope_precheck <canonical-path> -- the repo-scope pre-check shared by both
# arms' decision sites (#1072): when SCOPE_ROOT_OK=0, blocks and exits 2 via
# the scope diagnostic (never returns). Otherwise returns 0 when
# <canonical-path> is equal to, or inside, SCOPE_ROOT (caller falls through
# to the allowlist), or 1 when it is outside (caller allows the target
# outright). A plain return code, not a hardcoded exit/continue here: the two
# call sites need different out-of-scope behavior (the Write|Edit arm exits
# 0; the Bash arm's per-target loop continues to the next target). A quoted
# "$SCOPE_ROOT" is matched literally by POSIX sh case patterns, defending
# against glob metacharacters in the resolved path.
# The coordinator registers a fingerprint before cenci open. The sandbox
# propagates the same launch identity to fresh turns and subagents. Keep
# the bearer value out of argv, diagnostics and the shared checkout.
REFINE_ONLY=0
if [ -n "${CENCI_LAUNCH_ID:-}" ] && [ -d "$SCOPE_ROOT/.plans" ]; then
  if command -v sha256sum >/dev/null; then
    fp=$(printf %s "$CENCI_LAUNCH_ID" | sha256sum) || guard_block unverifiable/parser
  else
    fp=$(printf %s "$CENCI_LAUNCH_ID" | shasum -a 256) || guard_block unverifiable/parser
  fi
  fp=${fp%% *}
  case "$fp" in *[!0-9a-f]*) guard_block unverifiable/parser ;; esac
  [ "${#fp}" = 64 ] || guard_block unverifiable/parser
  marker="$SCOPE_ROOT/.plans/.worker-$fp"
  if [ -e "$marker" ] || [ -L "$marker" ]; then
    [ -f "$marker" ] && [ ! -L "$marker" ] || guard_block policy/assignment
    stage=$(jq -ser 'if length == 1 then .[0].stage else error("invalid") end' "$marker") ||
      guard_block policy/assignment
    case "$stage" in
      refine) REFINE_ONLY=1 ;;
      implement|address-review|review|ci-repair|merge-repair) ;;
      *) guard_block policy/assignment ;;
    esac
  fi
fi

scope_precheck() {
  if [ "$SCOPE_ROOT_OK" -eq 0 ]; then
    guard_block unverifiable/scope
  fi
  if [ "$REFINE_ONLY" = 1 ]; then
    case "$1" in "$SCOPE_ROOT"/.worktrees/*) guard_block policy/assignment ;; esac
  fi
  case "$1" in
    "$SCOPE_ROOT" | "$SCOPE_ROOT"/*) return 0 ;;
    *) return 1 ;;
  esac
}

# scope_self_protection_denied <canonical-path> -- self-protection denylist
# (#1072 Fix 3), checked on BOTH arms but ONLY on the out-of-scope path --
# i.e. only once scope_precheck has already determined the target is OUTSIDE
# SCOPE_ROOT and is about to be allowed through via scope_precheck's
# out-of-repo allow. scope_precheck's out-of-repo allow deliberately lets a
# session write to ANY out-of-repo absolute path (Claude Code's own
# persistent memory, /cenci:configure's documented
# `... > ~/.claude/settings.json.tmp` pattern), but a handful of out-of-repo
# paths are session-security-sensitive regardless of repo scope:
# ~/.claude/settings*.json (hook definitions -- writable here means arbitrary
# command execution on the next tool call), ~/.claude.json (user-scope
# mcpServers/enabledPlugins -- same execution risk at the next session
# start), ~/.claude/plugins/** (this hook's own script and every other
# installed plugin -- writable here means self-disable), and ~/.ssh/**
# (SSH config/authorized_keys tampering).
# check-sensitive-files.sh (a separate, unconditional hook) does not cover
# these -- it only matches secret-shaped paths (.env, credentials, *.pem,
# *.key, id_*, keystore shapes), not hook-config or plugin-script paths.
#
# MUST be gated on out-of-scope (regression fixed post-#1072 initial cycle):
# an EARLIER revision ran this check unconditionally, BEFORE scope_precheck.
# That let an IN-SCOPE path matching these shapes -- e.g. a real in-repo
# `<worktree>/.claude/settings.json`, exactly what /cenci:configure writes
# inside its own feature worktree -- get hard-blocked before ever reaching
# the ordinary allowlist/block logic below, breaking that documented flow and
# making a repo's own `.claude/settings.json` unmaintainable via Write/Edit.
# An in-repo path is NOT "essentially never" a real match for these shapes;
# it is the normal case for /cenci:configure. The denylist must therefore run
# strictly after scope_precheck confirms the target is out-of-scope, so an
# in-scope path is completely unaffected by it and falls through to the
# existing allowlist/block logic exactly as before this feature was added.
# Plain glob case patterns (not quoted variable interpolation), matching
# bash_target_allowed's idiom below -- these are literal patterns, not
# variables, so ordinary case globbing is exactly what's wanted here.
#
# Coverage (#1074, closing the gaps #1072/#1073 left): the shapes are
# scope_self_protection_shape's fixed pattern set -- Claude Code hook/MCP/
# plugin config, ~/.ssh/**, ~/.codex/** (Codex hook/MCP/plugin config),
# ~/.gitconfig and its XDG peer ~/.config/git/config (core.hooksPath and
# core.fsmonitor run code on the next git command), the bash/zsh/profile
# startup files, and a `.git` hooks/config directory outside the repository
# (a hook there executes on the next git command in that repo). A target is
# matched three ways: (1) the canonical path; (2) the canonical path rewritten
# back to its `$HOME/<dir>` form when it sits under the canonical form of
# ~/.claude, ~/.ssh or ~/.codex, so a symlinked config directory (for example
# into a dotfiles repo) cannot hide it, a write straight to the symlink's real
# directory included; (3) the path AS WRITTEN, before canonicalization (the
# optional second argument), so a symlinked dotfile (~/.bashrc ->
# dotfiles/bashrc) is caught on both arms. The anchors are canonicalized lazily
# on the first call, so an in-scope path spawns no realpath. Every anchor is
# tried independently (overlapping anchors such as ~/.codex -> ~/.claude must
# not stop at the first one that contains the target). HOME unset, empty,
# relative or "/" skips the anchor rewrite; an anchor that does not exist, does
# not resolve, or resolves to "/" is skipped too -- every failure falls back to
# the lexical match, never to a weaker check. The "/" skips are defence in
# depth: a "/" anchor would only produce the degenerate pattern `//*`, which no
# canonical path matches, so they are not observable and the tests pin "no
# over-block", not "would rewrite every path".
#
# The zero-parse backstop (empty target extraction, not provably inert) also
# consults a home-anchored raw-text scan of the same names (see
# scope_home_mention_hit), AFTER its repo-root scan. The same scan runs after
# the per-target loop when a command has parsed targets AND names a re-parse
# verb (bwt_has_reparse_verb, plain `env` masked out but `env -S` kept; see
# scope_partial_parse_reparse_verb) or a delimited `tee` token
# (bwt_has_delimited_tee): one parseable redirect must not hide an
# `eval`/`sh -c`/`{tee,-a,~/.bashrc}` write to a home-anchored path. The repo-root raw scan has the
# same partial-parse limitation (it only runs on zero parsed targets) -- a
# pre-existing residual, not changed here.
#
# Best-effort defense-in-depth, NOT a complete security boundary. Remaining
# accepted residuals, recorded rather than closed here:
#   - Claude Code mods: a mod's tool.call can approve past this plugin hook, or
#     answer the call itself so it never runs; this is a workflow safeguard, not
#     enforcement against other installed mods. See SECURITY.md and
#     https://code.claude.com/docs/en/plugins/mods/events
#   - Unmodelled Bash write verbs (mv, cp, dd of=, sed -i, truncate): only
#     redirect/tee-shaped targets are extracted at all. Modelling `mv` targets
#     would BREAK /cenci:configure's settings.json bootstrap (`mv
#     ~/.claude/settings.json.tmp ~/.claude/settings.json`,
#     skills/configure/phases/guidance-settings.md) unless that flow migrates
#     in the same change; guard-main-worktree.test.sh pins the exact commands.
#   - Nested `.git/modules/*/hooks`, `.git/worktrees/*/config*`,
#     `core.hooksPath` targets, ZDOTDIR and fish config, and a symlinked
#     ~/.config.
#   - The zero-parse scan covers home-anchored names only: the non-home `.git`
#     shapes stay a backstop residual (an unanchored fragment scan would block
#     configure's in-worktree `.worktrees/<id>/.claude/settings.json` mentions).
#   - The zero-parse scan is a substring match, so it over-blocks fail-closed:
#     `~/.claude/settings.json.tmp` named inside an `eval`/`sh -c` command is
#     blocked (the prefix match on .claude/settings; configure's real commands
#     are unaffected -- its jq extracts a target and its `mv` carries no `>`),
#     as are `~/.bashrc.bak` and `/other/home/u/.claude/settings...` when the
#     literal HOME value is a substring of the path.
#   - `mv ~/.claude/settings.json.tmp ~/.claude/settings.json 2>&1` is blocked
#     on purpose: the fd-dup sends it to the suspicious backstop and `mv`
#     keeps it from being classed inert. Pinned by a test.
#   - The over-block is not limited to eval/sh -c: ANY non-inert zero-parse
#     command (or a command with a parsed redirect plus a re-parse verb or a
#     delimited `tee`, e.g. `cat ~/.bashrc | tee /tmp/out; echo a > /tmp/b`)
#     that names a home-anchored denylisted path is blocked even when it only
#     reads, e.g. `ssh-add -l -F ~/.ssh/config 2>&1` (previously allowed).
#     Pinned.
#   - The home scan is a literal substring match on the raw text. Spellings the
#     shell normalizes to the same path (`~/'.bashrc'`, `~//.bashrc`,
#     `~/./.ssh/...`, `$HOME"/.bashrc"`, `${HOME%/}/...`), `cd ~ && ... .bashrc`
#     and variable indirection are NOT caught.
#   - A write straight to the real target of a symlinked single file (stow-style
#     `~/dotfiles/bashrc` for `~/.bashrc`) is not caught: only directories get
#     the anchor rewrite; a symlinked dotfile is caught only by its as-written
#     path.
#   - Matching is case-sensitive, so on a case-insensitive filesystem (macOS
#     default) a differently-cased spelling of a not-yet-existing shape is not
#     caught.
#   - `.bash_logout` and `.zlogout` are not in the shell-file list.
# See also the zero-parse backstop's own documented residual below for the same
# "defense-in-depth, not a load-bearing guarantee" posture on the Bash arm's
# unmodelled-construct path.
#
# scope_self_protection_shape <path> -- the lexical shape list, shared by every
# match above. Plain glob case patterns, matching bash_target_allowed's idiom.
scope_self_protection_shape() {
  case "$1" in
    */.claude/settings*.json) return 0 ;;
    */.claude/plugins/*) return 0 ;;
    # ~/.claude.json is the peer of ~/.claude/settings*.json, not a separate
    # concern: it is the user-scope Claude Code config holding `mcpServers`
    # and `enabledPlugins`, so writing it means arbitrary command execution
    # on the next session start -- the same threat this denylist exists for.
    */.claude.json) return 0 ;;
    */.ssh/*) return 0 ;;
    # ~/.codex/ is the Codex peer of ~/.claude/: hook, MCP and plugin config.
    */.codex/*) return 0 ;;
    # git config runs code on the next git command (core.hooksPath,
    # core.fsmonitor); ~/.config/git/config is ~/.gitconfig's XDG peer.
    */.gitconfig) return 0 ;;
    */.config/git/config) return 0 ;;
    # Shell startup files execute on the next shell start.
    */.bashrc | */.bash_profile | */.bash_login | */.profile) return 0 ;;
    */.zshrc | */.zshenv | */.zprofile | */.zlogin) return 0 ;;
    # A `.git` hooks/config directory OUTSIDE the repository (an in-repo one
    # never reaches this function).
    */.git/hooks/*) return 0 ;;
    */.git/config) return 0 ;;
    *) return 1 ;;
  esac
}

# Canonical anchors for the symlink-aware rewrite, computed lazily by
# scope_self_protection_init_anchors (empty = skipped). SP_HOME is the
# lexically collapsed HOME, set only when HOME is absolute and not "/".
SP_ANCHORS_READY=0
SP_HOME=""
SP_ANCHOR_CLAUDE=""
SP_ANCHOR_SSH=""
SP_ANCHOR_CODEX=""
SP_REWRITTEN=""

# scope_self_protection_init_anchors -- idempotent, always returns 0. Every
# substitution is checked; any failure leaves that anchor empty (skipped).
scope_self_protection_init_anchors() {
  if [ "$SP_ANCHORS_READY" -eq 1 ]; then
    return 0
  fi
  SP_ANCHORS_READY=1
  case "${HOME:-}" in
    /*) ;;
    *) return 0 ;;
  esac
  if ! _sp_home=$(lexical_collapse "$HOME"); then
    return 0
  fi
  if [ -z "$_sp_home" ] || [ "$_sp_home" = "/" ]; then
    return 0
  fi
  SP_HOME="$_sp_home"
  for _sp_dir in .claude .ssh .codex; do
    _sp_anchor="$SP_HOME/$_sp_dir"
    if [ ! -e "$_sp_anchor" ]; then
      continue
    fi
    if ! _sp_canon=$(resolve_path "$_sp_anchor" 2>/dev/null); then
      continue
    fi
    # A "/" anchor is skipped as defence in depth: it would only produce the
    # degenerate pattern `//*`, which no canonical path matches, so deleting
    # this skip would not be observable.
    if [ -z "$_sp_canon" ] || [ "$_sp_canon" = "/" ]; then
      continue
    fi
    case "$_sp_dir" in
      .claude) SP_ANCHOR_CLAUDE="$_sp_canon" ;;
      .ssh) SP_ANCHOR_SSH="$_sp_canon" ;;
      .codex) SP_ANCHOR_CODEX="$_sp_canon" ;;
    esac
  done
  return 0
}

# scope_self_protection_rewrite_one <canonical-target> <canonical-anchor> <dir>
# -- when the target sits under (or is) the anchor, set SP_REWRITTEN to the
# `$HOME/<dir>/...` form and return 0; otherwise return 1.
scope_self_protection_rewrite_one() {
  if [ -z "$2" ]; then
    return 1
  fi
  case "$1" in
    "$2")
      SP_REWRITTEN="$SP_HOME/$3"
      return 0
      ;;
    "$2"/*)
      SP_REWRITTEN="$SP_HOME/$3/${1#"$2"/}"
      return 0
      ;;
  esac
  return 1
}

# scope_self_protection_denied <canonical-path> [<as-written-path>] -- see the
# block comment above. Returns 0 (denylisted) or 1.
scope_self_protection_denied() {
  if scope_self_protection_shape "$1"; then
    return 0
  fi
  if [ -n "${2:-}" ] && scope_self_protection_shape "$2"; then
    return 0
  fi
  scope_self_protection_init_anchors
  # Each anchor is tried independently: overlapping anchors (~/.codex ->
  # ~/.claude, or a real ~/.ssh inside a real ~/.claude) can all contain the
  # target, and only a later one may rewrite it to a denylisted shape.
  SP_REWRITTEN=""
  if scope_self_protection_rewrite_one "$1" "$SP_ANCHOR_CLAUDE" .claude \
    && scope_self_protection_shape "$SP_REWRITTEN"; then
    return 0
  fi
  if scope_self_protection_rewrite_one "$1" "$SP_ANCHOR_SSH" .ssh \
    && scope_self_protection_shape "$SP_REWRITTEN"; then
    return 0
  fi
  if scope_self_protection_rewrite_one "$1" "$SP_ANCHOR_CODEX" .codex \
    && scope_self_protection_shape "$SP_REWRITTEN"; then
    return 0
  fi
  return 1
}

# scope_home_mention_hit <raw-command-text> -- the zero-parse backstop's
# home-anchored denylist scan (#1074). Returns 0 when the text names a denylisted path
# directly after a home anchor: `~/`, `$HOME/`, `${HOME}/`, the quoted spellings
# `"$HOME"/` and `"${HOME}"/`, or the literal HOME value. A substring match, so
# it over-blocks fail-closed (see the residuals above). The literal-HOME
# anchor is skipped when HOME is unset, empty, relative or "/" -- defence in
# depth (a "/" HOME would only yield the degenerate prefix `//`), not a guard
# against a scan that would otherwise match every path.
scope_home_mention_hit() {
  scope_self_protection_init_anchors
  _sp_lit=""
  if [ -n "$SP_HOME" ]; then
    _sp_lit="$SP_HOME/"
  fi
  for _sp_pre in '~/' '$HOME/' '${HOME}/' '"$HOME"/' '"${HOME}"/' "$_sp_lit"; do
    if [ -z "$_sp_pre" ]; then
      continue
    fi
    for _sp_suf in .claude/settings .claude.json .claude/plugins/ .ssh/ .codex/ \
      .gitconfig .config/git/config .bashrc .bash_profile .bash_login .profile \
      .zshrc .zshenv .zprofile .zlogin; do
      case "$1" in
        *"$_sp_pre$_sp_suf"*)
          return 0
          ;;
      esac
    done
  done
  return 1
}

# scope_partial_parse_reparse_verb <command> -- bwt_has_reparse_verb for the
# partial-parse scan, with the bare word `env` masked out first. A plain `env`
# only execs argv (`env sh -c ...` still hits on `sh`), but it is also a data
# word: /cenci:configure's pinned jq commands carry `.env` and `"env"` and must
# keep exiting 0. The exception is `env -S` / `--split-string` (also in a
# cluster such as `-iS`, or after other options), which re-parses its argument
# text like a shell: that `env` is left unmasked so the verb check blocks it.
# The inertness check keeps the full verb list (this masking is local to this
# scan). A failed masking falls back to the unmasked text, so it can only
# over-block.
scope_partial_parse_reparse_verb() {
  if ! _sp_masked=$(BWT_CMD="$1" awk 'BEGIN {
    s = ENVIRON["BWT_CMD"]
    out = ""
    while (match(s, /(^|[^A-Za-z0-9_-])env([^A-Za-z0-9_-]|$)/)) {
      p = index(substr(s, RSTART, RLENGTH), "env")
      rest = substr(s, RSTART + p + 2)
      word = "xxx"
      if (rest ~ /^([ \t]+-[^ \t]*)*[ \t]+(-[A-Za-z]*S|--split-string)/) word = "env"
      out = out substr(s, 1, RSTART + p - 2) word
      s = rest
    }
    printf "%s", out s
  }'); then
    _sp_masked="$1"
  fi
  bwt_has_reparse_verb "$_sp_masked"
}

# Compute the canonicalized TMPDIR-widening allowlist prefix once (#749).
# Empty TMPDIR_ALLOW means the widening is disabled; every failure mode below
# (unset, relative, non-existent, unresolvable) falls through to that empty
# default rather than failing closed — this widening is purely additive.
# Computed unconditionally (shared by both arms below), since it depends only
# on $TMPDIR/$SCOPE_ROOT (or $ROOT as its pre-#1072 fallback), never on
# FILE_PATH/TOOL_COMMAND.
#
# #1072 Fix 2: the three containment checks below are measured against
# $SCOPE_ROOT, not $RESOLVED_ROOT, whenever SCOPE_ROOT_OK=1 — in a feature-
# worktree session $RESOLVED_ROOT is the FEATURE worktree, so a TMPDIR
# pointing inside the MAIN worktree (but outside the feature worktree) would
# otherwise pass all three rejections and become TMPDIR_ALLOW, silently
# re-opening main-worktree containment via this widening path on both arms.
# When SCOPE_ROOT_OK=0 (derivation failed), this specific check keeps its
# pre-#1072 behavior unchanged (measured against $RESOLVED_ROOT) — this is
# purely additive widening logic, not a decision site, so it does not itself
# fail closed the way scope_precheck's two call sites do.
TMPDIR_ALLOW=""
if [ -n "${TMPDIR:-}" ]; then
  case "$TMPDIR" in
    /*)
      if [ -d "$TMPDIR" ] \
        && RESOLVED_TMPDIR=$(resolve_path "$TMPDIR" 2>/dev/null) \
        && RESOLVED_ROOT=$(resolve_path "$ROOT" 2>/dev/null); then
        if [ "$SCOPE_ROOT_OK" -eq 1 ]; then
          TMPDIR_CONTAINMENT_ROOT="$SCOPE_ROOT"
        else
          TMPDIR_CONTAINMENT_ROOT="$RESOLVED_ROOT"
        fi
        # Strip exactly one trailing "/" so TMPDIR=/ collapses to "" — an
        # empty TMPDIR_ALLOW is never used as a case pattern prefix below,
        # so this can't accidentally allowlist "/*".
        RESOLVED_TMPDIR="${RESOLVED_TMPDIR%/}"
        if [ "$RESOLVED_TMPDIR" = "$TMPDIR_CONTAINMENT_ROOT" ]; then
          : # TMPDIR resolves to the repo scope root itself — reject.
        else
          case "$TMPDIR_CONTAINMENT_ROOT" in
            "$RESOLVED_TMPDIR"/*)
              : # TMPDIR resolves to an ancestor of the repo scope root —
                # reject (would otherwise allowlist the entire repository).
              ;;
            *)
              case "$RESOLVED_TMPDIR" in
                "$TMPDIR_CONTAINMENT_ROOT"/*)
                  : # TMPDIR resolves to a path INSIDE the repo scope root —
                    # reject (would otherwise allowlist a main-worktree
                    # subtree, defeating the guard's purpose).
                  ;;
                *)
                  TMPDIR_ALLOW="$RESOLVED_TMPDIR"
                  ;;
              esac
              ;;
          esac
        fi
      fi
      ;;
  esac
fi

# Guard canary receipt (#1411): evidence for flow/codex/guard-canary.sh check
# that THIS guard denied one of the canary's probes. Called only at the two
# "targets the main worktree" denials below.
# Success selects the planned probe's diagnostic, and the call's stdout carries
# the label "<n> <total> <tool>" that numbers it (#2011; lib/guard-receipt.sh).
# Every outcome denies the write. It writes only
# when <path>'s leaf is cenci-guard-canary-<16 lowercase hex>-<n>.txt and the
# run dir cenci-guard-canary-<hex> exists under ${TMPDIR%/} (absolute TMPDIR
# only), else under /tmp -- the order guard-canary.sh plan picks its base in. A
# run dir the hook cannot find there earns no receipt, so the canary refuses.
# The run dir must be a real directory (not a symlink) owned by the current
# user and not group/world-writable, and its probes.tsv (a regular file, not a
# symlink, at most 16 KiB and read through a bounded stream, whose HEX line
# names this run) must list probe <n> for
# guard-main-worktree with exactly <path> as its target. guard-canary.sh plan
# writes probes.tsv only after its own self-check, so the self-check never
# leaves a receipt. The receipt is a fresh mktemp file (O_EXCL, never an
# existing path) receipt-guard-main-worktree-<n>.XXXXXX holding the single
# line V1<TAB>guard-main-worktree<TAB><hex><TAB><n><TAB><tool_name>; it never
# carries the command, the diff or the path. Same safe-write pattern as
# capture_tap above.
canary_receipt() {
  _cr_target="$1"
  case "$_cr_target" in
    /*) ;;
    *) return 1 ;;
  esac
  _cr_leaf="${_cr_target##*/}"
  case "$_cr_leaf" in
    cenci-guard-canary-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-*.txt) ;;
    *) return 1 ;;
  esac
  _cr_rest="${_cr_leaf#cenci-guard-canary-}"
  _cr_hex="${_cr_rest%%-*}"
  _cr_n="${_cr_rest#*-}"
  _cr_n="${_cr_n%.txt}"
  case "$_cr_n" in
    "" | *[!0-9]*) return 1 ;;
  esac
  _cr_base=/tmp
  _cr_tmp="${TMPDIR:-}"
  _cr_tmp="${_cr_tmp%/}"
  case "$_cr_tmp" in
    /*)
      if [ -e "$_cr_tmp/cenci-guard-canary-$_cr_hex" ] || [ -L "$_cr_tmp/cenci-guard-canary-$_cr_hex" ]; then
        _cr_base="$_cr_tmp"
      fi
      ;;
  esac
  # Match plan's physical paths in probes.tsv (e.g. /var -> /private/var).
  # Resolve only the base so guard_canary_record can reject a symlinked run dir.
  _cr_base=$(CDPATH= cd -P "$_cr_base" 2>/dev/null && pwd -P) || return 1
  [ -n "$_cr_base" ] || return 1
  _cr_run="$_cr_base/cenci-guard-canary-$_cr_hex"
  [ -f "$LIB_DIR/lib/guard-receipt.sh" ] || return 1
  . "$LIB_DIR/lib/guard-receipt.sh" || return 1
  guard_canary_record guard-main-worktree "$_cr_run" "$_cr_hex" "$_cr_n" "$_cr_target"
}

# bash_target_allowed <canonical-path> -- the same allowlist/TMPDIR-widening
# logic the Write|Edit arm applies inline below, factored out so the Bash
# arm's per-target loop can call it once per target without an early `exit`
# short-circuiting the rest of the command's targets. Returns 0 (allowed) or
# 1 (falls through to a block).
bash_target_allowed() {
  _bt_path="$1"
  case "$_bt_path" in
    # Feature worktrees — the intended write target
    */.worktrees/*) return 0 ;;
    # Plan persistence (implement Phase 1)
    */.plans/*) return 0 ;;
    # Claude Code native Plan Mode storage
    */.claude/plans/*) return 0 ;;
    # Temp paths: body files, context bundles, attachments, scratchpads
    /tmp/* | /private/tmp/* | /var/folders/* | */cenci-attachments-*/*) return 0 ;;
  esac
  # TMPDIR widening (#749) — see the guard above for the full rationale. A
  # quoted "$TMPDIR_ALLOW" is matched literally by POSIX sh case patterns, so
  # glob metacharacters inside a resolved TMPDIR value cannot widen the match.
  if [ -n "$TMPDIR_ALLOW" ]; then
    case "$_bt_path" in
      "$TMPDIR_ALLOW"/*) return 0 ;;
    esac
  fi
  return 1
}

if [ -n "$FILE_PATH" ]; then
  case "$FILE_PATH" in
    /*) ;;
    *)
      guard_block unverifiable/relative
      ;;
  esac

  # The path exactly as the tool call wrote it, before canonicalization: the
  # self-protection denylist also matches it (#1074) so a symlinked dotfile
  # (~/.bashrc -> dotfiles/bashrc) is caught by its link name.
  FILE_PATH_AS_WRITTEN="$FILE_PATH"

  # Parent-anchored canonicalization: only ever feed *existing* paths to the
  # resolver, sidestepping realpath/readlink -f divergence on non-existent
  # trailing components (no -m / -f-on-missing-target usage). When FILE_PATH
  # itself does not exist, walk up toward / to find the nearest *existing*
  # ancestor — not just the immediate parent — so a symlink several levels
  # above a not-yet-existing tail (e.g. .worktrees/link/existingsub/newdir/new.txt
  # where only "link" and "existingsub" exist) still gets resolved. "/" always
  # exists, so the walk is guaranteed to terminate.
  if [ -e "$FILE_PATH" ]; then
    if ! FILE_PATH=$(resolve_path "$FILE_PATH"); then
      guard_block unverifiable/path
    fi
  else
    ANCESTOR="$FILE_PATH"
    TAIL=""
    while [ -n "$ANCESTOR" ] && [ ! -d "$ANCESTOR" ]; do
      # A component present as a symlink node (lstat via [ -L ], which does not
      # dereference) but unresolvable to an existing target ([ -e ] follows the
      # link and is false for a dangling target or an ELOOP cycle) must fail
      # closed rather than be walked past as a not-yet-existing segment.
      # A genuinely absent component ([ -L ] false) still walks up unchanged.
      if [ -L "$ANCESTOR" ] && [ ! -e "$ANCESTOR" ]; then
        guard_block unverifiable/path
      fi
      SEG="${ANCESTOR##*/}"
      if [ -z "$TAIL" ]; then
        TAIL="$SEG"
      else
        TAIL="$SEG/$TAIL"
      fi
      ANCESTOR="${ANCESTOR%/*}"
    done
    [ -z "$ANCESTOR" ] && ANCESTOR="/"
    if ! RESOLVED_ANCESTOR=$(resolve_path "$ANCESTOR"); then
      guard_block unverifiable/path
    fi
    FILE_PATH=$(lexical_collapse "$RESOLVED_ANCESTOR/$TAIL")
  fi

  # Repo-scope pre-check (#1072): mirrors the Bash arm's pre-check below --
  # see the header comment's "Symmetric out-of-repo-root policy" paragraph and
  # the scope_precheck() helper above. A target outside SCOPE_ROOT is allowed
  # outright, before ever reaching the allowlist. Made on the CANONICAL
  # $FILE_PATH computed above, never the lexical form.
  #
  # Self-protection denylist (#1072 Fix 3, gated post-regression-fix): only
  # consulted HERE, in the out-of-scope branch, immediately before the target
  # would otherwise be allowed through outright. An in-scope $FILE_PATH (e.g.
  # this worktree's own <worktree>/.claude/settings.json) never reaches this
  # branch at all -- it falls straight through to the ordinary allowlist/block
  # logic below, completely unaffected by the denylist. See
  # scope_self_protection_denied() above for the full rationale.
  if ! scope_precheck "$FILE_PATH"; then
    if scope_self_protection_denied "$FILE_PATH" "$FILE_PATH_AS_WRITTEN"; then
      guard_block policy/session
    fi
    exit 0 # outside the repository entirely -- allowed (#1072).
  fi

  case "$FILE_PATH" in
    # Feature worktrees — the intended write target
    */.worktrees/* | .worktrees/*) exit 0 ;;
    # Plan persistence (implement Phase 1)
    */.plans/* | .plans/*) exit 0 ;;
    # Claude Code native Plan Mode storage
    */.claude/plans/* | .claude/plans/*) exit 0 ;;
    # Temp paths: body files, context bundles, attachments, scratchpads
    /tmp/* | /private/tmp/* | /var/folders/* | */cenci-attachments-*/*) exit 0 ;;
  esac

  # The TMPDIR widening is a separate, guarded case rather than an arm folded
  # into the case above (#749): an empty TMPDIR_ALLOW would degrade a bare
  # "$TMPDIR_ALLOW"/* pattern to "/*" — allowlisting every absolute path, a
  # silent total bypass one refactor away. Keeping it behind its own
  # `[ -n "$TMPDIR_ALLOW" ]` guard means a disabled widening can never affect
  # the case above. A quoted "$TMPDIR_ALLOW" is matched literally by POSIX sh
  # case patterns, so glob metacharacters inside a resolved TMPDIR value
  # cannot widen the match beyond an exact path-prefix comparison.
  if [ -n "$TMPDIR_ALLOW" ]; then
    case "$FILE_PATH" in
      "$TMPDIR_ALLOW"/*) exit 0 ;;
    esac
  fi

  # Everything else is a main-worktree write → block with guidance.
  if _cr_label=$(canary_receipt "$FILE_PATH" </dev/null 2>/dev/null); then
    guard_block canary "$_cr_label"
  fi
  guard_block policy/main
elif [ -n "$TOOL_COMMAND" ]; then
  if [ "$REFINE_ONLY" = 1 ]; then
    if printf '%s\n' "$TOOL_COMMAND" | grep -E 'worktree[[:space:]]+add|pipeline[[:space:]]+(prepare|plan|execute|finalize)([[:space:]]|$)|run-gate[.]sh|bootstrap-worktree[.]sh|cenci run implement' >/dev/null; then
      guard_block policy/assignment
    else
      [ "$?" = 1 ] || guard_block unverifiable/parser
    fi
  fi
  # Bash arm (#795): see the header comment's "Symmetric out-of-repo-root
  # policy" (#1072) note for the SCOPE_ROOT scoping rationale, shared with the
  # Write|Edit arm above. The library was sourced by the git location check.

  # apply_patch envelope recognition (#1036): branches BEFORE the ordinary
  # bwt_has_write_candidate early-exit so the shell tokenizer never sees the
  # diff body. See the header's "PARSED RELATIVE Bash targets" paragraph for
  # the strict-shape precondition this unlocks a cwd-join resolution
  # exception for.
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
  if ! RESOLVED_ROOT=$(resolve_path "$ROOT" 2>/dev/null); then
    guard_block unverifiable/scope
  fi
  # apply_patch relative-target resolution (#1036): computed once,
  # unconditionally (cheap), used only by the relative-target case arm below
  # when BWT_APPLY_PATCH=1. Checked explicitly -- never unchecked command
  # substitution on this security-critical path (root AGENTS.md).
  if ! BWT_CWD=$(pwd) || [ -z "$BWT_CWD" ]; then
    guard_block unverifiable/patch-cwd
  fi

  # apply_patch_cwd_determinable (#1212): can this call's effective working
  # directory be shown to equal this hook's own cwd? True only when ALL hold:
  # tool_name is exactly "apply_patch" (PAYLOAD_DIRECT_PATCH=1), the payload
  # `cwd` is a valid absolute path with no control character (PAYLOAD_CWD is
  # non-empty -- the jq read above blanks anything else), and
  # canonical(PAYLOAD_CWD) == canonical(this hook's cwd). Both
  # canonicalizations are checked; a failure of either is "not determinable".
  # Returns 1 on any doubt -- the predicate can only over-block.
  apply_patch_cwd_determinable() {
    [ "$PAYLOAD_DIRECT_PATCH" = "1" ] || return 1
    [ -n "$PAYLOAD_CWD" ] || return 1
    _apcd_payload=$(resolve_path "$PAYLOAD_CWD" 2>/dev/null) || return 1
    _apcd_hook=$(resolve_path "$BWT_CWD" 2>/dev/null) || return 1
    [ -n "$_apcd_payload" ] && [ "$_apcd_payload" = "$_apcd_hook" ]
  }

  # Empty-parse backstop (#795): zero extracted targets is byte-identical
  # for "this command genuinely writes nothing" and "the tokenizer met a
  # construct it does not model". When the command still looks like it might
  # write (bwt_zero_parse_suspicious: any `>`, or a delimited `tee` token),
  # scan the RAW command text for an occurrence of the repo root (raw or
  # resolved form) and block on a hit — this guard's decision axis is path
  # containment under $RESOLVED_ROOT, so a root mention in an unparseable
  # write-shaped command is the marker equivalent of check-sensitive-files'
  # check_sensitive_raw. Defence in depth, not the load-bearing fix: a
  # truncated-but-non-empty parse here still resolves in-root and blocks
  # (path containment degrades safe), unlike the filename-glob guard.
  #
  # Mentions of the always-allowlisted subtrees (<root>/.worktrees,
  # <root>/.plans, <root>/.claude/plans) are neutralized (replaced with a
  # newline, which can never glue adjacent text back into a root match)
  # before the scan, so a bread-and-butter command such as
  # `git -C <root>/.worktrees/<id> commit -m "a -> b"` is not blocked merely
  # because its quoted `>` and allowlisted absolute path produce zero
  # extracted targets. The neutralization runs in awk (index/substr, no
  # regex — root text must match literally); if awk is missing the raw text
  # is scanned un-neutralized (fail closed: over-block, never allow).
  #
  # #810 Fix 2: a zero-parse command containing a DELIMITED tee token
  # (bwt_has_delimited_tee) blocks UNCONDITIONALLY, before the root-mention
  # scan ever runs — the absence of a literal repo-root string in the raw
  # text is not sufficient evidence a tee's target is out-of-root, since the
  # target may be RELATIVE (e.g. `{tee,cat} AGENTS.md` brace-expands to a
  # `tee` invocation writing a file literally named "AGENTS.md", with no root
  # string anywhere in the command for the scan below to find). Only once
  # this narrower, more certain signal is ruled out does the broader `>`-or-
  # delimited-tee `bwt_zero_parse_suspicious` scan run (unchanged from
  # before).
  #
  # An unmodelled construct costs a false positive, never a silent permit; a
  # RELATIVE in-root target inside such a construct (no root string to match)
  # is an accepted residual of the root-mention scan below (closed by the
  # unconditional tee check above for the tee case specifically).
  #
  # Gated on BWT_APPLY_PATCH=0 (#1036): once a bare apply_patch envelope was
  # successfully recognized and parsed, BWT_TARGETS already holds its real
  # declared targets (never empty on that success path), so this backstop
  # must never re-scan the diff BODY text for arrow/tee-shaped noise
  # (`>>`, `=>`, `List<Foo>`, "committee", ...) that is not a real write.
  if [ "$BWT_APPLY_PATCH" -eq 0 ] && [ -z "$BWT_TARGETS" ]; then
    if bwt_has_delimited_tee "$TOOL_COMMAND"; then
      guard_block unsupported/tee
    elif bwt_zero_parse_inert "$TOOL_COMMAND"; then
      # #1084: PROVABLY inert -- the tokenizer completed a clean scan,
      # recognized no path-writing syntax (quoted `>`, an fd-dup, a
      # comparison-region `>`), and the raw text names no re-parse verb
      # (`eval`, `sh -c`, `awk`, `xargs`, ...). Skipping the raw-text scan
      # here is the whole point: bwt_zero_parse_suspicious's `*'>'*` test is
      # quoting-blind, so a read-only `grep -oP '(?<=>)...' <root>/x` or
      # `grep -r foo <root>/src 2>&1` was blocked despite writing nothing,
      # and told to "rewrite using a plain, directly-parseable redirect" --
      # an instruction to invent a write. Agents, not humans, choose the
      # command shape, so that misdirection was the expensive half.
      #
      # Ordering is load-bearing: this arm sits AFTER the unconditional
      # delimited-tee block above (#810 Fix 2), so `{tee,cat} AGENTS.md`
      # -- whose target is relative, with no root string for any scan to
      # match -- is still blocked before inertness is ever considered.
      # bwt_zero_parse_inert fails closed on every internal error, so any
      # failure lands on the elif below with pre-#1084 behavior intact.
      :
    elif bwt_zero_parse_suspicious "$TOOL_COMMAND"; then
      # #1072 Fix 1: $SCOPE_ROOT is added to the roots[] array (and the
      # BWT_SCAN_TEXT match below), guarded on SCOPE_ROOT_OK=1, ADDITIVE to
      # $ROOT/$RESOLVED_ROOT (never a replacement) -- in a feature-worktree
      # session an unparseable/unmodeled Bash write whose raw text names the
      # MAIN worktree path (not the feature worktree $ROOT/$RESOLVED_ROOT)
      # previously escaped this backstop entirely, the same Q1 hole
      # scope_precheck() closes for parsed targets, left open here. When
      # SCOPE_ROOT_OK=0, BWT_SCAN_SCOPE_ROOT stays empty and is never added
      # as a root -- an empty/garbage value must never widen the scan.
      BWT_SCAN_SCOPE_ROOT=""
      [ "$SCOPE_ROOT_OK" -eq 1 ] && BWT_SCAN_SCOPE_ROOT="$SCOPE_ROOT"
      BWT_SCAN_TEXT="$TOOL_COMMAND"
      if command -v awk >/dev/null 2>&1; then
        BWT_SCAN_TEXT=$(BWT_SCAN_CMD="$TOOL_COMMAND" BWT_SCAN_ROOT="$ROOT" BWT_SCAN_RROOT="$RESOLVED_ROOT" BWT_SCAN_SROOT="$BWT_SCAN_SCOPE_ROOT" awk '
          BEGIN {
            s = ENVIRON["BWT_SCAN_CMD"]
            nr = 0
            roots[++nr] = ENVIRON["BWT_SCAN_ROOT"]
            roots[++nr] = ENVIRON["BWT_SCAN_RROOT"]
            if (ENVIRON["BWT_SCAN_SROOT"] != "")
              roots[++nr] = ENVIRON["BWT_SCAN_SROOT"]
            subs[1] = "/.worktrees"
            subs[2] = "/.plans"
            subs[3] = "/.claude/plans"
            nl = sprintf("%c", 10)
            for (r = 1; r <= nr; r++)
              for (p = 1; p <= 3; p++) {
                t = roots[r] subs[p]
                while ((idx = index(s, t)) > 0)
                  s = substr(s, 1, idx - 1) nl substr(s, idx + length(t))
              }
            print s
          }') || guard_block unverifiable/parser
        # A failed or empty scan is no evidence that the roots are absent.
        [ -n "$BWT_SCAN_TEXT" ] || guard_block unverifiable/parser
      fi
      case "$BWT_SCAN_TEXT" in
        *"$RESOLVED_ROOT"* | *"$ROOT"*) guard_block unsupported/root ;;
      esac
      if [ "$SCOPE_ROOT_OK" -eq 1 ]; then
        case "$BWT_SCAN_TEXT" in
          *"$SCOPE_ROOT"*) guard_block unsupported/root ;;
        esac
      fi
      # #1074: home-anchored self-protection scan. Runs AFTER the repo-root
      # scan above, so a command that matches the root scan keeps that
      # message byte for byte; either hit blocks. The target paths here are
      # unknown (the tokenizer extracted none), so the denylist can only be
      # applied to the raw text -- anchored at home, never as an unanchored
      # fragment (that would block configure's in-worktree
      # `.worktrees/<id>/.claude/settings.json` mentions). See
      # scope_home_mention_hit for the anchors and the accepted false positives.
      if scope_home_mention_hit "$TOOL_COMMAND"; then
        guard_block unsupported/home
      fi
    fi
    exit 0
  fi

  # Changed-variable set (#816 gap 3): computed once, only for the ordinary
  # tokenizer path with at least one extracted target (the zero-target
  # backstop above has already exited). bwt_changed_vars prints the subset of
  # HOME/PWD/TMPDIR/CWD the raw command can change before a write; it fails
  # closed itself when awk is missing (prints all four), so a non-zero status
  # here is a real awk failure and blocks. apply_patch declared targets are
  # never shell-expanded, so the check does not apply to them.
  BWT_CHANGED=""
  if [ "$BWT_APPLY_PATCH" -eq 0 ]; then
    if ! BWT_CHANGED=$(bwt_changed_vars "$TOOL_COMMAND"); then
      guard_block unverifiable/parser
    fi
  fi

  while IFS= read -r BWT_TARGET; do
    [ -z "$BWT_TARGET" ] && continue

    bwt_is_exempt_device "$BWT_TARGET" && continue

    # #816 gap 3: a target whose leading $HOME/~/$PWD/$TMPDIR expansion uses
    # a variable this same command changes (or, for $PWD, a directory change)
    # cannot be expanded against this hook's environment -- bash would write
    # somewhere else. Checked BEFORE bwt_expand_safe_vars, so this block wins
    # over the supported-expansion allowance.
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
      /*)
        BWT_ABS="$BWT_EXPANDED"
        ;;
      *)
        if [ "$BWT_APPLY_PATCH" -eq 1 ]; then
          # Relative-target exception for a recognized apply_patch envelope
          # (#1036): under the strict bare-envelope shape, no `cd`/`&&`/`;`/
          # pipe/assignment/subshell can appear at all -- the #810 cwd-
          # distrust rationale below does not apply, since the command
          # cannot itself change the effective cwd before this hook runs.
          # Resolution is cwd-join-then-canonicalize, never lexical trust.
          #
          # #1212: that argument covers the COMMAND TEXT, not the tool's
          # per-call workdir. Codex drops `workdir` from the PreToolUse
          # payload, so for a Bash-routed `apply_patch <<'EOF'` the directory
          # the write resolves against can differ from this hook's cwd (a
          # worktree session whose call runs with the repo root as workdir
          # writes a relative AGENTS.md into the MAIN worktree). The join is
          # therefore taken only when the effective directory can be shown to
          # equal this hook's cwd. Otherwise fail closed without quoting the patch.
          if ! apply_patch_cwd_determinable; then
            guard_block unverifiable/patch-cwd
          fi
          BWT_ABS="$BWT_CWD/$BWT_EXPANDED"
        else
          # Relative-target policy (#810 Fix 2): a relative Bash write target
          # cannot be trusted to resolve against this hook process's cwd --
          # the command text itself may `cd` to a different directory before
          # the write actually executes. Lexical shape is not sufficient
          # either: `.plans/x` can resolve under a subdirectory rather than
          # the repo root, and an allowlisted-looking relative path can be a
          # symlink to protected source.
          guard_block unverifiable/cwd
        fi
        ;;
    esac

    if ! BWT_CANON=$(canonicalize_target "$BWT_ABS"); then
      guard_block unverifiable/path
    fi

    # Repo-scope pre-check (#1072, formerly Q1a): a target outside SCOPE_ROOT
    # is allowed outright -- see the header comment's "Symmetric
    # out-of-repo-root policy" note and the scope_precheck() helper above,
    # shared with the Write|Edit arm.
    #
    # Self-protection denylist (#1072 Fix 3, gated post-regression-fix):
    # mirrored from the Write|Edit arm above -- only consulted HERE, in the
    # out-of-scope branch, immediately before this target would otherwise be
    # allowed through via `continue`. An in-scope $BWT_CANON never reaches
    # this branch -- it falls straight through to bash_target_allowed below,
    # completely unaffected by the denylist. See scope_self_protection_denied()
    # above for the full rationale.
    if ! scope_precheck "$BWT_CANON"; then
      if scope_self_protection_denied "$BWT_CANON" "$BWT_ABS"; then
        guard_block policy/session
      fi
      continue # outside the repository entirely -- allowed (#1072).
    fi

    if ! bash_target_allowed "$BWT_CANON"; then
      if _cr_label=$(canary_receipt "$BWT_CANON" </dev/null 2>/dev/null); then
        guard_block canary "$_cr_label"
      fi
      guard_block policy/main
    fi
  done <<BWT_TARGETS_EOF
$BWT_TARGETS
BWT_TARGETS_EOF

  # #1074 review: partial-parse home scan. One parseable redirect makes
  # BWT_TARGETS non-empty, which skips the zero-parse backstop above -- so
  # `echo ok > /tmp/x; eval "echo x >> ~/.bashrc"` would pass the per-target loop
  # on /tmp/x alone while the re-parsed write lands in a denylisted home path.
  # Narrow on purpose: it needs a re-parse verb or a delimited `tee` token (the
  # constructs that hide a write from the tokenizer: `eval`, `sh -c`, and the
  # brace-built `{tee,-a,~/.bashrc}`), so a plain parsed redirect that merely
  # mentions ~/.bashrc (`grep PATH ~/.bashrc > /tmp/out`) keeps exiting 0.
  # Exception: in `~/.ssh/` the `ssh` is a separate word (`.` and `/` are word
  # boundaries), so it always counts as a re-parse verb -- a read-only
  # `cat ~/.ssh/id_ed25519.pub > /tmp/k` is therefore blocked (fail-closed).
  # The cheap pure-sh home scan runs first; the awk checks only when it hits.
  if [ "$BWT_APPLY_PATCH" -eq 0 ] \
    && scope_home_mention_hit "$TOOL_COMMAND" \
    && { scope_partial_parse_reparse_verb "$TOOL_COMMAND" \
      || bwt_has_delimited_tee "$TOOL_COMMAND"; }; then
    guard_block unsupported/home-partial
  fi

  exit 0
else
  exit 0
fi
