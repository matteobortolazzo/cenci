#!/bin/sh
# Removes the legacy [agents.<role>] tables early /cenci:configure runs wrote to a project's
# .codex/config.toml (#1768). Those tables declared each role as
#   [agents.planner]
#   instructions_file = ".codex/agents/planner.toml"
# but `instructions_file` is no Codex key and the table has no `description`, so Codex logs
# "must define a description" for every role on every turn. The real roles live in
# .codex/agents/*.toml and need no config.toml entry.
#
# Usage (<root> defaults to "."; it must come before the mode):
#   clean-legacy-config.sh [<root>] --preview
#   clean-legacy-config.sh [<root>] --apply <role>...
#
# --preview is read-only. It prints, in this order:
#   remove: [agents.<role>]            one line per removable table
#   a unified diff (labels a/.codex/config.toml and b/.codex/config.toml) of the rewrite, or,
#   when only blank and full-line comment lines would remain,
#   delete: .codex/config.toml         followed by the file's full current content
#   review: <subject> <reason>         one line per known-role entry that is not provably legacy
# Nothing is printed for a missing file or a config with no [agents.<known role>] entry at all.
#
# --apply re-checks every named role first; if any is not removable now, nothing is written
# (exit 2). Then it removes exactly those tables, keeps comment lines in place, and writes
# all-or-nothing through a temp file in <root>/.codex/ followed by mv; when only blank and
# full-line comment lines remain it deletes the file instead. <root> itself must be a searchable
# directory, or both modes refuse (exit 2) instead of reading it as "no config".
#
# A table is removable only when <role> is one of the seven roles install-agents.sh knows, the
# header line is byte-exactly [agents.<role>], and its body has exactly one key line, byte-exactly
#   instructions_file = ".codex/agents/<role>.toml"
# with every other body line blank or a full-line comment. The body is the run of lines up to the
# next line whose first non-blank character is "[". That boundary is only a heuristic: such a
# line can also be the continuation of a multi-line array. Removal does not depend on it, because
# a table whose body holds anything else (an array opener included) is never removable. Every
# other known-role form (quoted, spaced or commented header, sub-table, [[array]], duplicate
# header, dotted-key or inline definition, a different instructions_file, extra keys) is a
# `review:` line and stays byte-identical. A CR byte or a multi-line string delimiter makes the
# whole file a single `review:` line, checked only when the file contains the text "agents".
# Tables of unknown names are never touched.
#
# Scope: only <root>/.codex/config.toml. A config.toml elsewhere, untracked or not, is not
# cleaned. A missing file prints nothing under --preview (exit 0) but is refused under --apply
# (exit 2): a named role is no longer removable. A symlinked .codex directory, a symlinked
# config.toml, a non-regular config.toml, or a .codex that exists but is not a searchable
# directory (a regular file, no search permission) is refused in both modes (exit 2) before
# anything is read or written, so nothing outside the repository can be rewritten or deleted.
#
# Line endings: a rewrite is rendered by awk, so a final line without a trailing newline gains one.
# A file that needs no change is never rewritten, so it keeps its exact bytes.
#
# --apply first sweeps stale <root>/.codex/.clean-legacy-config.* regular files (never symlinks
# or directories, nothing else): a hard kill can leave a copy of the config there that a later
# `git add -A` would pick up. --preview is read-only and does not sweep.
#
# --apply works from one snapshot of the config (a second temp file in .codex/, covered by the
# sweep and the traps): it classifies the snapshot again, refusing (exit 2) when the result differs
# from the one the roles were checked against, and renders the rewrite from the snapshot. Right
# before it replaces or deletes the file it compares the live config with the snapshot byte for
# byte (cmp) and refuses (exit 2) on any difference, so a change made anywhere in the file after the
# snapshot is never overwritten or deleted. The compare-to-mv/rm instant itself is not locked: a
# write landing in that last instant is not detected. It deletes only a file whose every non-blank
# line is a comment or one of the named legacy tables.
#
# A HUP, INT or TERM exits (129, 130, 143) through the EXIT trap, so no temp file is left behind;
# a failure to remove one is noted on stderr and never changes the exit status.
#
# Exit codes: 0 done, 1 operational failure (mktemp, awk, mv), 2 refused or usage, nothing written.
set -eu
LC_ALL=C
export LC_ALL

KNOWN_ROLES="planner implementer critical-reviewer acceptance-reviewer context-gatherer structure-analyzer domain-specialist"
MODE=""
ROOT=""
APPLY_ROLES="" # space-separated role names for --apply
TMP_CURRENT=""  # the rewrite's temp file (a preview file in $TMPDIR, an apply file in .codex/)
SNAP_CURRENT="" # the apply snapshot of the config, in .codex/
CFG=""
SRC=""          # the file classify, rewrite and legacy_only read: the live config, then the snapshot

# Removes the temp files this run created, never the config. A failed rm is noted on stderr and must
# not change the exit status the trap was entered with.
cleanup() {
  for f in "$TMP_CURRENT" "$SNAP_CURRENT"; do
    if [ -n "$f" ] && [ "$f" != "$CFG" ]; then
      rm -f "$f" 2>/dev/null || printf 'clean-legacy-config.sh: could not remove the temp file %s\n' "${f##*/}" >&2 || :
    fi
  done
  return 0
}
trap cleanup EXIT
# A signal must run the EXIT trap too (dash skips it on an untrapped fatal signal), or a copy of
# the config could be left in .codex/ for `git add -A` to stage.
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

die() { # die <message> -- usage or refusal, exit 2
  printf 'clean-legacy-config.sh: %s\n' "$1" >&2
  exit 2
}

failed() { # failed <message> -- operational failure, exit 1
  printf 'clean-legacy-config.sh: %s\n' "$1" >&2
  exit 1
}

is_known_role() {
  case "$1" in
    planner | implementer | critical-reviewer | acceptance-reviewer | context-gatherer | structure-analyzer | domain-specialist) return 0 ;;
  esac
  return 1
}

# ── Argument parsing and validation (nothing is written in this section) ─────
set_mode() {
  [ -z "$MODE" ] || die "--preview and --apply cannot be combined or repeated"
  MODE=$1
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --preview)
      set_mode preview
      shift
      ;;
    --apply)
      set_mode apply
      shift
      while [ "$#" -gt 0 ]; do
        case "$1" in
          -*) die "--apply takes role names only; put options before it" ;;
        esac
        is_known_role "$1" || die "--apply: unknown role (known roles: $KNOWN_ROLES)"
        case " $APPLY_ROLES " in
          *" $1 "*) die "--apply: role given more than once: $1" ;;
        esac
        APPLY_ROLES="${APPLY_ROLES}${APPLY_ROLES:+ }$1"
        shift
      done
      [ -n "$APPLY_ROLES" ] || die "--apply requires at least one role"
      ;;
    -*)
      die "unknown option (see the usage header of clean-legacy-config.sh)"
      ;;
    *)
      [ -z "$ROOT" ] || die "unexpected extra argument"
      ROOT=$1
      shift
      ;;
  esac
done
[ -n "$MODE" ] || die "usage: clean-legacy-config.sh [<root>] --preview | --apply <role>..."
ROOT=${ROOT:-.}
CDIR="$ROOT/.codex"
CFG="$CDIR/config.toml"
SRC="$CFG"

# ── Target gates: nothing behind a link, nothing that is not a regular file ──
# A <root> that cannot be searched would otherwise read as "no config" (exit 0, silent).
if [ ! -d "$ROOT" ] || [ ! -x "$ROOT" ]; then
  die "<root> is not a searchable directory (nothing was written)"
fi
if [ -L "$CDIR" ]; then
  die ".codex is a symlink; refusing to read or write anything behind it (nothing was written)"
fi
if [ -L "$CFG" ]; then
  die ".codex/config.toml is a symlink; refusing to read or write it (nothing was written)"
fi
if [ ! -e "$CFG" ]; then
  # -e is false for a genuinely absent file but also when .codex is a regular file (ENOTDIR) or
  # not searchable (EACCES): those are not "missing", they are unreadable.
  if [ -e "$CDIR" ] && { [ ! -d "$CDIR" ] || [ ! -x "$CDIR" ]; }; then
    die ".codex is not a searchable directory; cannot look for .codex/config.toml (nothing was written)"
  fi
  if [ "$MODE" = preview ]; then
    exit 0
  fi
  die ".codex/config.toml does not exist, so no named role is removable (nothing was written)"
fi
if [ ! -f "$CFG" ]; then
  die ".codex/config.toml is not a regular file; refusing to read or write it (nothing was written)"
fi

# ── Classifier ───────────────────────────────────────────────────────────────
# classify -- prints "remove: [agents.<role>]", "review: <subject> <reason>" lines (removals first).
# POSIX awk only: no interval expressions and no gawk extensions.
# Invariant (do not weaken): a table is reported as removable ONLY when its header line is
# byte-exactly [agents.<role>] for a known role AND its body has exactly one key line, byte-exactly
# the instructions_file line for that role, AND every other body line is blank or a full-line
# comment. The "next line starting with [" body boundary is a heuristic and is false inside a
# multi-line array (a line such as "[1, 2]," looks like a header), so nothing outside a table
# that passed this full proof is ever removed: any other body line, an array opener included,
# makes the table review-only.
classify() {
  awk -v "roles=$KNOWN_ROLES" '
    function isrole(r) { return index(" " roles " ", " " r " ") > 0 }
    function norm(s) { gsub("[ \t\"\047]", "", s); return s }
    function event(subj, why) { nev++; ev[nev] = "review: " subj " " why }
    function block(role, why) { if (ext[role] == "") ext[role] = why }
    function firstpart(path,   i) { i = index(path, "."); return (i > 0) ? substr(path, 1, i - 1) : path }

    # A line whose first non-blank character is "[": a table header, or an array continuation.
    function header(t,   dbl, n, i, rest, role, subj, why) {
      dbl = (substr(t, 1, 2) == "[[")
      n = norm(t)
      sub(/^\[+/, "", n)
      i = index(n, "]")
      if (i > 0) n = substr(n, 1, i - 1)
      sec = "other"
      if (n == "agents") { sec = "agents"; return }
      if (substr(n, 1, 7) != "agents.") return
      rest = substr(n, 8)
      role = firstpart(rest)
      if (!isrole(role)) return
      if (!dbl && index(rest, ".") == 0 && $0 == ("[agents." role "]")) {
        sec = "role"; cur = role
        cnt[role]++
        if (cnt[role] == 1) { nord++; ord[nord] = role }
        return
      }
      subj = dbl ? "[[" n "]]" : "[" n "]"
      if (dbl) why = "array of tables for a known role; not edited"
      else if (index(rest, ".") > 0) why = "sub-table of a known role; not edited"
      else why = "header is not exactly [agents." role "]; not edited"
      event(subj, why)
      block(role, "is also defined by " subj "; not edited")
    }

    # A line inside an exact [agents.<cur>] table.
    function body() {
      if ($0 ~ /^[ \t]*$/ || $0 ~ /^[ \t]*#/) return
      if ($0 == ("instructions_file = \".codex/agents/" cur ".toml\"")) {
        hasi[cur] = 1; nkey[cur]++
        if (nkey[cur] > 1 && bad[cur] == "") bad[cur] = "has more than one instructions_file line; not edited"
        return
      }
      if ($0 ~ /^[ \t]*instructions_file[ \t]*=/) {
        hasi[cur] = 1
        if (bad[cur] == "") bad[cur] = "instructions_file is not exactly \".codex/agents/" cur ".toml\"; not edited"
        return
      }
      if (bad[cur] == "") bad[cur] = "has a line besides the single instructions_file entry; not edited"
    }

    # A key line before any header: agents.<role>... = ... or agents = {...}.
    function key_top(t,   i, k, v, role) {
      i = index(t, "=")
      if (i == 0) return
      k = norm(substr(t, 1, i - 1))
      v = substr(t, i + 1); sub(/^[ \t]+/, "", v)
      if (k == "agents" && substr(v, 1, 1) == "{") {
        event("agents", "inline table definition; not edited")
        allblock = "an inline agents table is also defined; not edited"
        return
      }
      if (substr(k, 1, 7) != "agents.") return
      role = firstpart(substr(k, 8))
      if (!isrole(role)) return
      event("agents." role, "dotted-key definition; not edited")
      block(role, "is also defined by a dotted key; not edited")
    }

    # A key line inside the [agents] table: <role>... = ...
    function key_in_agents(t,   i, role) {
      i = index(t, "=")
      if (i == 0) return
      role = firstpart(norm(substr(t, 1, i - 1)))
      if (!isrole(role)) return
      event("agents." role, "defined as a key inside the [agents] table; not edited")
      block(role, "is also defined inside the [agents] table; not edited")
    }

    {
      if (index($0, "\r") > 0) cr = 1
      if (index($0, "\"\"\"") > 0 || index($0, "\047\047\047") > 0) ml = 1
      if (index($0, "agents") > 0) ag = 1
      t = $0; sub(/^[ \t]+/, "", t)
      if (substr(t, 1, 1) == "[") header(t)
      else if (sec == "role") body()
      else if (sec == "agents") key_in_agents(t)
      else if (sec == "") key_top(t)
    }

    END {
      if (ag && (cr || ml)) {
        printf "review: .codex/config.toml %s; the file is not checked line by line and is not edited\n", (cr ? "contains a CR byte" : "contains a multi-line string")
        exit 0
      }
      for (i = 1; i <= nord; i++) {
        r = ord[i]
        why = ""
        if (cnt[r] > 1) why = "header appears more than once; not edited"
        else if (allblock != "") why = allblock
        else if (ext[r] != "") why = ext[r]
        else if (bad[r] != "") why = bad[r]
        if (why == "" && hasi[r]) printf "remove: [agents.%s]\n", r
        else if (why != "" && (hasi[r] || cnt[r] > 1)) pending[++np] = "review: [agents." r "] " why
      }
      for (i = 1; i <= nev; i++) print ev[i]
      for (i = 1; i <= np; i++) print pending[i]
    }
  ' <"$SRC"
}

# rewrite <roles> -- $SRC without the named exact tables: their header, their instructions_file
# line and their blank body lines are dropped; full-line comments inside them stay.
rewrite() {
  awk -v "drop=$1" '
    BEGIN { nd = split(drop, dl, " ") }
    {
      t = $0; sub(/^[ \t]+/, "", t)
      if (substr(t, 1, 1) == "[") {
        skipping = 0
        for (i = 1; i <= nd; i++) if ($0 == ("[agents." dl[i] "]")) { skipping = 1; role = dl[i] }
        if (skipping) next
        print
        next
      }
      if (skipping) {
        if ($0 ~ /^[ \t]*$/) next
        if ($0 == ("instructions_file = \".codex/agents/" role ".toml\"")) next
      }
      print
    }
  ' <"$SRC"
}

# only_comments <file> -- exit 0 when every line is blank or a full-line comment, 1 when not.
only_comments() {
  awk '
    !/^[ \t]*$/ && !/^[ \t]*#/ { found = 1; exit }
    END { exit (found ? 1 : 0) }
  ' <"$1"
}

# legacy_only <roles> -- exit 0 when the config has at least one non-blank line and every
# non-blank line is a full-line comment, an exact [agents.<role>] header or an exact
# instructions_file line of one of <roles>; 1 otherwise. It reads $SRC independently of rewrite,
# so an empty rewrite of a config that holds other settings can never pass for a legacy-only file.
legacy_only() {
  awk -v "legacy=$1" '
    BEGIN {
      nl = split(legacy, ll, " ")
      for (i = 1; i <= nl; i++) {
        ok["[agents." ll[i] "]"] = 1
        ok["instructions_file = \".codex/agents/" ll[i] ".toml\""] = 1
      }
    }
    /^[ \t]*$/ { next }
    { seen = 1 }
    /^[ \t]*#/ { next }
    ($0 in ok) { next }
    { other = 1; exit }
    END { exit ((other || !seen) ? 1 : 0) }
  ' <"$SRC"
}

CLASS=$(classify) || failed "could not read .codex/config.toml; nothing was changed"

is_removable() { # is_removable <role>
  case "
$CLASS
" in
    *"
remove: [agents.$1]
"*) return 0 ;;
  esac
  return 1
}

emit() { # emit <prefix> -- the classification lines that start with the prefix
  printf '%s\n' "$CLASS" | while IFS= read -r line; do
    case "$line" in
      "$1"*) printf '%s\n' "$line" ;;
    esac
  done
}

# ── Preview ──────────────────────────────────────────────────────────────────
if [ "$MODE" = preview ]; then
  DROP=""
  for role in $KNOWN_ROLES; do
    if is_removable "$role"; then
      DROP="${DROP}${DROP:+ }$role"
    fi
  done
  if [ -n "$DROP" ]; then
    emit "remove: "
    TMP_CURRENT=$(mktemp "${TMPDIR:-/tmp}/cenci-clean-legacy-config.XXXXXX") || failed "mktemp failed; nothing was changed"
    rewrite "$DROP" >"$TMP_CURRENT" || failed "could not render the preview of .codex/config.toml"
    rc=0
    only_comments "$TMP_CURRENT" || rc=$?
    case "$rc" in
      0)
        printf 'delete: .codex/config.toml\n'
        cat "$CFG" || failed "could not read .codex/config.toml"
        ;;
      1)
        rc=0
        diff -u -L a/.codex/config.toml -L b/.codex/config.toml "$CFG" "$TMP_CURRENT" || rc=$?
        [ "$rc" -le 1 ] || failed "diff failed for .codex/config.toml"
        ;;
      *) failed "could not inspect the rewritten .codex/config.toml" ;;
    esac
    rm -f "$TMP_CURRENT"
    TMP_CURRENT=""
  fi
  emit "review: "
  exit 0
fi

# ── Apply: re-check every named role, then write all or nothing ─────────────
for role in $APPLY_ROLES; do
  is_removable "$role" || die "[agents.$role] is not a removable legacy table in .codex/config.toml (it changed, is gone, or needs review); nothing was written"
done

for stale in "$CDIR"/.clean-legacy-config.*; do
  if [ -f "$stale" ] && [ ! -L "$stale" ]; then
    rm -f "$stale" || failed "could not remove the stale temp file .codex/${stale##*/}"
  fi
done

TMP_CURRENT=$(mktemp "$CDIR/.clean-legacy-config.XXXXXX") || failed "mktemp failed in .codex; .codex/config.toml was not changed"
SNAP_CURRENT=$(mktemp "$CDIR/.clean-legacy-config.XXXXXX") || failed "mktemp failed in .codex; .codex/config.toml was not changed"
cp -p "$CFG" "$TMP_CURRENT" || failed "could not prepare the rewrite; .codex/config.toml was not changed"
cp -p "$CFG" "$SNAP_CURRENT" || failed "could not snapshot .codex/config.toml; it was not changed"
# From here on the snapshot is the only input: the roles are re-checked against it and the rewrite
# is rendered from it, so what is written is exactly a rewrite of the bytes that were checked.
SRC="$SNAP_CURRENT"
SNAPCLASS=$(classify) || failed "could not read the snapshot of .codex/config.toml; it was not changed"
[ "$SNAPCLASS" = "$CLASS" ] || die ".codex/config.toml changed while it was being rewritten; nothing was written"
rewrite "$APPLY_ROLES" >"$TMP_CURRENT" || failed "could not rewrite .codex/config.toml; it was not changed"

# assert_unchanged -- run immediately before the live file is replaced or deleted: the live config
# must still equal the snapshot byte for byte, or a change made since would be silently lost.
assert_unchanged() {
  cmprc=0
  cmp -s "$CFG" "$SNAP_CURRENT" || cmprc=$?
  case "$cmprc" in
    0) ;;
    1) die ".codex/config.toml changed while it was being rewritten; nothing was written" ;;
    *) failed "could not compare .codex/config.toml with its snapshot; it was not changed" ;;
  esac
}

rc=0
only_comments "$TMP_CURRENT" || rc=$?
case "$rc" in
  0)
    legacy_only "$APPLY_ROLES" || failed "the rewrite of .codex/config.toml came out empty but the file holds other content; it was not changed"
    assert_unchanged
    rm -f "$CFG" || failed "could not delete .codex/config.toml"
    ;;
  1)
    assert_unchanged
    mv "$TMP_CURRENT" "$CFG" || failed "could not replace .codex/config.toml; it was not changed"
    TMP_CURRENT=""
    ;;
  *) failed "could not inspect the rewritten .codex/config.toml; it was not changed" ;;
esac

for role in $APPLY_ROLES; do
  printf 'removed [agents.%s]\n' "$role"
done
if [ ! -e "$CFG" ]; then
  printf 'deleted .codex/config.toml\n'
fi
exit 0
