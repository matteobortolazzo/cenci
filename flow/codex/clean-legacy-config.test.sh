#!/usr/bin/env bash
# clean-legacy-config.test.sh -- the legacy .codex/config.toml [agents.<role>] cleanup (#1768).
#
# Drives the real flow/codex/clean-legacy-config.sh (invoked as a shell script, like configure
# does) against temp roots and compares bytes with `cmp`, so a refusal, a review case or a
# preview is proven to leave the original bytes unchanged. Covers:
#   - every case in flow/tests/codex-legacy-config/fixtures/README.md (manifest-driven), and a
#     failure when the manifest has no rows or lists a file that does not exist
#   - the inline edge cases that are fragile as committed files (symlinks, CR, FIFO, a missing
#     trailing newline, a read-only .codex/)
#   - the TOCTOU re-check, the all-or-nothing apply, the final byte comparison of the live config
#     with the snapshot the rewrite was made from, the stale temp-file sweep and the
#     multi-line-array boundary invariant
#   - a <root> or .codex that is not a searchable directory (both modes refuse, exit 2)
#   - the procedure contract (one delimited block near the end of this file)
# The whole case list runs under sh, bash and dash (each when installed), and once more for
# every other awk flavor on PATH (mawk, gawk, original-awk, nawk, busybox), because the script is
# `#!/bin/sh` + POSIX awk (flow/docs/shell-scripting-gotchas.md rule 35).
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "clean-legacy-config.test.sh: failed to resolve its directory." >&2; exit 2; }
FLOW="$(cd "$HERE/.." && pwd)" || { echo "clean-legacy-config.test.sh: failed to resolve the flow directory." >&2; exit 2; }
SCRIPT="$FLOW/codex/clean-legacy-config.sh"
FIXTURES="$FLOW/tests/codex-legacy-config/fixtures"
README="$FIXTURES/README.md"
SELF="$HERE/$(basename "${BASH_SOURCE[0]}")"

# -- Parent: re-exec the whole suite once per shell, then once per extra awk flavor ------------
if [[ -z "${CLC_SHELL:-}" ]]; then
  parent_rc=0
  ran=""
  for s in sh bash dash; do
    if ! command -v "$s" >/dev/null 2>&1; then echo "not run: shell $s is not installed"; continue; fi
    CLC_SHELL="$s" CLC_AWK="" bash "$SELF" || parent_rc=1
    ran="$ran $s"
  done
  # The default awk ran under every shell above; it counts once, under its own real binary name. A
  # flavor name that resolves to the same binary (an alias such as nawk -> mawk) is never "ran".
  default_awk="$(command -v awk)" || default_awk=""
  default_real="$(readlink -f "$default_awk" 2>/dev/null)" || default_real=""
  default_name="${default_real##*/}"
  if [[ -n "$default_name" ]]; then ran="$ran $default_name"; fi
  seen=" $default_real "
  for a in mawk gawk original-awk nawk busybox; do
    if ! p="$(command -v "$a")"; then echo "not run: awk flavor $a is not installed"; continue; fi
    if ! real="$(readlink -f "$p")"; then echo "not run: awk flavor $a (cannot resolve $p)"; continue; fi
    case "$seen" in
      *" $real "*)
        if [[ "$real" == "$default_real" ]]; then
          echo "not run: $a (same binary as $default_name)"
        else
          echo "not run: $a (same binary as another awk flavor already covered)"
        fi
        continue
        ;;
    esac
    seen="$seen$real "
    CLC_SHELL=sh CLC_AWK="$a" bash "$SELF" || parent_rc=1
    ran="$ran $a"
  done
  # CLC_REQUIRE_FLAVORS="dash mawk" makes a missing shell or awk flavor a failure (default: unset).
  for want in ${CLC_REQUIRE_FLAVORS:-}; do
    case " $ran " in
      *" $want "*) ;;
      *) echo "FAIL: required flavor $want did not run (CLC_REQUIRE_FLAVORS)" >&2; parent_rc=1 ;;
    esac
  done
  echo "flavors that ran:${ran:- none}"
  exit "$parent_rc"
fi

SHELL_UNDER_TEST="$CLC_SHELL"
T="$(mktemp -d)" || { echo "clean-legacy-config.test.sh: mktemp failed." >&2; exit 2; }
cleanup() { chmod -R u+rwX "$T" 2>/dev/null; rm -rf "$T"; }
trap cleanup EXIT
failures=0
skips=0
n=0
skip() { echo "$1"; skips=$((skips+1)); }

if [[ -n "${CLC_AWK:-}" ]]; then
  real_awk="$(readlink -f "$(command -v "$CLC_AWK")")" || { echo "clean-legacy-config.test.sh: cannot resolve $CLC_AWK." >&2; exit 2; }
  mkdir -p "$T/awkshim" || exit 2
  if [[ "$CLC_AWK" == busybox ]]; then
    printf '#!/bin/sh\nexec "%s" awk "$@"\n' "$real_awk" >"$T/awkshim/awk" || exit 2
  else
    printf '#!/bin/sh\nexec "%s" "$@"\n' "$real_awk" >"$T/awkshim/awk" || exit 2
  fi
  chmod 755 "$T/awkshim/awk" || exit 2
  PATH="$T/awkshim:$PATH"
fi
REAL_AWK="$(command -v awk)" || { echo "clean-legacy-config.test.sh: no awk on PATH." >&2; exit 2; }
echo "== shell=$SHELL_UNDER_TEST awk=${CLC_AWK:-default} =="

if [[ ! -f "$SCRIPT" ]]; then
  # Without this, every exit-2 refusal case would pass vacuously against the shell's own "cannot open" status.
  echo "FAIL: $SCRIPT is missing" >&2
  exit 1
fi

HAVE_TIMEOUT=""
if command -v timeout >/dev/null 2>&1; then HAVE_TIMEOUT=1; fi

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

# -- Harness -----------------------------------------------------------------------------------
# run_in <dir> [args...] -- the script with <dir> as cwd (the <root> default of "."); sets RC,
# $T/out, $T/err.
run_in() {
  local dir="$1"; shift
  if [[ -n "$HAVE_TIMEOUT" ]]; then
    (cd "$dir" && timeout 30 "$SHELL_UNDER_TEST" "$SCRIPT" "$@") >"$T/out" 2>"$T/err" </dev/null
  else
    (cd "$dir" && "$SHELL_UNDER_TEST" "$SCRIPT" "$@") >"$T/out" 2>"$T/err" </dev/null
  fi
  RC=$?
}
# run [args...] -- the script from the test's cwd; every case passes <root> explicitly.
run() { run_in . "$@"; }

# make_shim <name> <classify-snippet> <rewrite-snippet> -- $T/shim-<name>/awk: the classify awk
# (the one given -v roles=) and the rewrite awk (the one given -v drop=) first run their snippet
# (default ":"); every awk call then continues to the real awk. Root-safe: no permission bits.
make_shim() {
  mkdir -p "$T/shim-$1" || exit 2
  {
    printf '#!/bin/sh\n'
    printf 'case "$*" in\n'
    printf '  *roles=*) %s ;;\n' "${2:-:}"
    printf '  *drop=*) %s ;;\n' "${3:-:}"
    printf 'esac\n'
    printf 'exec "%s" "$@"\n' "$REAL_AWK"
  } >"$T/shim-$1/awk" || exit 2
  chmod 755 "$T/shim-$1/awk" || exit 2
}
# run_shim <name> [args...] -- run() with the named shim first on PATH
run_shim() {
  local dir="$T/shim-$1" oldpath="$PATH"; shift
  PATH="$dir:$PATH"; run "$@"; PATH="$oldpath"
}
# expect_no_temp -- no .clean-legacy-config.* sibling left in the root's .codex/
expect_no_temp() {
  local left
  left="$(find "$ROOT/.codex" -name '.clean-legacy-config.*' 2>/dev/null | wc -l | tr -d '[:space:]')"
  [[ "$left" -eq 0 ]] || fail "$1: a .clean-legacy-config.* temp file was left behind"
}
# mode_of <file> -- the rw-permission string (ls -l's first field), empty when unavailable
mode_of() { ls -l "$1" 2>/dev/null | awk 'NR == 1 { print $1 }'; }

# new_root [bare] -- a fresh temp root with an empty .codex/ (none when "bare"); sets ROOT, CFG.
new_root() {
  n=$((n+1))
  ROOT="$T/root$n"
  CFG="$ROOT/.codex/config.toml"
  mkdir -p "$ROOT" || { echo "clean-legacy-config.test.sh: mkdir failed." >&2; exit 2; }
  if [[ "${1:-}" != bare ]]; then mkdir -p "$ROOT/.codex" || exit 2; fi
}
lines() { printf '%s\n' "$@"; }
use_fixture() { cp "$FIXTURES/$1" "$CFG" || { echo "clean-legacy-config.test.sh: cannot copy fixture $1." >&2; exit 2; }; }
snap() { SNAP="$T/snap$n"; cp -p "$CFG" "$SNAP" || exit 2; }

expect_rc() { [[ "$RC" -eq "$2" ]] || fail "$1: expected exit $2, got $RC (stderr: $(cat "$T/err"))"; }
expect_same() { # <label> <file-a> <file-b> -- both present, byte-identical
  if [[ ! -f "$2" || ! -f "$3" ]]; then fail "$1: a compared file is missing ($2 / $3)"; return; fi
  cmp -s "$2" "$3" || fail "$1: bytes differ ($2 vs $3)"
}
expect_cfg_unchanged() { expect_same "$1: config.toml byte-identical" "$CFG" "$SNAP"; }
expect_bytes() { # <label> <expected bytes as printf %b text> -- the config equals exactly these bytes
  printf '%b' "$2" >"$T/expected.bytes" || exit 2
  expect_same "$1" "$CFG" "$T/expected.bytes"
}
expect_out_empty() { [[ ! -s "$T/out" ]] || fail "$1: stdout must be empty (got: $(cat "$T/out"))"; }
expect_err_empty() { [[ ! -s "$T/err" ]] || fail "$1: stderr must be empty (got: $(cat "$T/err"))"; }
expect_out_has_line() { grep -qxF -- "$2" "$T/out" || fail "$1: stdout lacks the exact line: $2 (got: $(cat "$T/out"))"; }
expect_out_lacks_line() { if grep -qxF -- "$2" "$T/out"; then fail "$1: stdout must not contain the line: $2"; fi; }
has_prefix() { awk -v p="$2" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$1"; }
expect_out_prefix() { has_prefix "$T/out" "$2" || fail "$1: no stdout line starts with: $2 (got: $(cat "$T/out"))"; }
expect_out_no_prefix() { if has_prefix "$T/out" "$2"; then fail "$1: no stdout line may start with: $2 (got: $(cat "$T/out"))"; fi; }
expect_err_has() { grep -qF -- "$2" "$T/err" || fail "$1: stderr lacks '$2' (got: $(cat "$T/err"))"; }
expect_review_count() { # <label> <n> -- exactly n review: lines
  local got
  got="$(awk 'index($0, "review: ") == 1 { c++ } END { print c + 0 }' "$T/out")" || { fail "$1: could not count review lines"; return; }
  [[ "$got" -eq "$2" ]] || fail "$1: expected $2 review: lines, got $got (stdout: $(cat "$T/out"))"
}
removed_roles() { awk 'index($0, "remove: [agents.") == 1 { sub(/^remove: \[agents\./, ""); sub(/\]$/, ""); printf "%s ", $0 }' "$T/out"; }

# preview_clean <label> -- preview exits 0 and prints nothing (a clean or untouched config).
preview_clean() { run "$ROOT" --preview; expect_rc "$1" 0; expect_out_empty "$1"; expect_err_empty "$1"; }
# review_only <label> <review-subject-prefix> <role> -- the config is left alone: one review line,
# no remove: line, --apply <role> exits 2 and the bytes never change.
review_only() {
  snap
  run "$ROOT" --preview
  expect_rc "$1 (preview)" 0
  expect_out_prefix "$1 (review line)" "$2"
  expect_out_no_prefix "$1 (no remove line)" "remove: "
  expect_cfg_unchanged "$1 (after preview)"
  run "$ROOT" --apply "$3"
  expect_rc "$1 (apply refused)" 2
  expect_err_has "$1 (apply refused)" "is not a removable legacy table"
  expect_cfg_unchanged "$1 (after refused apply)"
  run "$ROOT" --preview   # leave the preview output in $T/out for the caller's extra checks
}

# -- Manifest parser ---------------------------------------------------------------------------
STRIPPED=""
strip_cell() { # <cell> -- trims blanks and one pair of backticks into STRIPPED
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  s="${s#\`}"
  s="${s%\`}"
  STRIPPED="$s"
}
MANI_ROWS=""
MANI_ERR=""
# parse_manifest <readme> <fixtures-dir> -- fills MANI_ROWS (one tab-separated row per line) and
# MANI_ERR; returns 1 on zero rows, a malformed row, or any listed input/expected file that is
# missing. No helper here calls fail(): the caller reports (gotchas rule 27).
parse_manifest() {
  local readme="$1" dir="$2" line c0 c1 c2 c3 c4 extra rows=0 tab=$'\t'
  MANI_ROWS=""; MANI_ERR=""
  if [[ ! -f "$readme" ]]; then MANI_ERR="manifest $readme is missing"; return 1; fi
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" == '|'* ]] || continue
    IFS='|' read -r _ c0 c1 c2 c3 c4 extra <<<"$line"
    strip_cell "$c0"; c0="$STRIPPED"
    if [[ "$c0" == case || "$c0" == ---* ]]; then continue; fi
    strip_cell "$c1"; c1="$STRIPPED"
    strip_cell "$c2"; c2="$STRIPPED"
    strip_cell "$c3"; c3="$STRIPPED"
    strip_cell "$c4"; c4="$STRIPPED"
    rows=$((rows+1))
    if [[ -z "$c0" || -z "$c1" || -z "$c2" || -z "$c3" || -z "$c4" || -n "${extra//[[:space:]]/}" ]]; then
      MANI_ERR="malformed manifest row: $line"; return 1
    fi
    if [[ ! -f "$dir/$c1" ]]; then MANI_ERR="manifest case $c0 lists a missing input file: $c1"; return 1; fi
    if [[ "$c2" != deleted && "$c2" != unchanged && ! -f "$dir/$c2" ]]; then
      MANI_ERR="manifest case $c0 lists a missing expected file: $c2"; return 1
    fi
    MANI_ROWS="${MANI_ROWS}${c0}${tab}${c1}${tab}${c2}${tab}${c3}${tab}${c4}"$'\n'
  done <"$readme"
  if [[ "$rows" -eq 0 ]]; then MANI_ERR="manifest has no rows"; return 1; fi
  return 0
}

# -- 1. Manifest: the real one, then the two negative cases -------------------------------------
parse_manifest "$README" "$FIXTURES"; mani_rc=$?
[[ "$mani_rc" -eq 0 ]] || fail "manifest: $MANI_ERR"
for required in legacy-only user-settings valid-user-role ambiguous-same-name mixed; do
  case "$MANI_ROWS" in
    "$required"$'\t'* | *$'\n'"$required"$'\t'*) ;;
    *) fail "manifest: the README does not list the required case $required" ;;
  esac
done
for f in "$FIXTURES"/*.toml; do
  if ! grep -qF -- "\`$(basename "$f")\`" "$README"; then fail "manifest: fixture $(basename "$f") is not listed in the README"; fi
done

# negative: a row naming a missing fixture file must make the parser (and so the suite) fail
{ cat "$README"; printf '| bogus | `no-such-fixture.input.toml` | `unchanged` | `-` | `-` |\n'; } >"$T/readme-bogus.md" || exit 2
parse_manifest "$T/readme-bogus.md" "$FIXTURES"; bogus_rc=$?
[[ "$bogus_rc" -ne 0 ]] || fail "manifest negative: a row naming a missing fixture file must fail the parser"
case "$MANI_ERR" in *no-such-fixture.input.toml*) ;; *) fail "manifest negative: the error must name the missing file (got: $MANI_ERR)" ;; esac
# negative: a row whose expected file is missing
{ cat "$README"; printf '| bogus2 | `legacy-only.input.toml` | `no-such.expected.toml` | `-` | `-` |\n'; } >"$T/readme-bogus2.md" || exit 2
parse_manifest "$T/readme-bogus2.md" "$FIXTURES"; bogus2_rc=$?
[[ "$bogus2_rc" -ne 0 ]] || fail "manifest negative: a row naming a missing expected file must fail the parser"
# negative: zero rows (header and rule only, plus prose)
printf '# fixtures\n\n| case | input | expected outcome | removable roles | review subjects |\n|---|---|---|---|---|\n' >"$T/readme-empty.md" || exit 2
parse_manifest "$T/readme-empty.md" "$FIXTURES"; empty_rc=$?
[[ "$empty_rc" -ne 0 ]] || fail "manifest negative: a zero-row manifest must fail the parser"
# negative: a missing README
parse_manifest "$T/no-such-readme.md" "$FIXTURES"; missing_rc=$?
[[ "$missing_rc" -ne 0 ]] || fail "manifest negative: a missing README must fail the parser"

# -- 2. Manifest-driven cases -------------------------------------------------------------------
parse_manifest "$README" "$FIXTURES" || true   # reported above; the loop below is empty on failure
while IFS=$'\t' read -r case_name input outcome removable review; do
  [[ -n "$case_name" ]] || continue
  label="fixture $case_name"
  new_root; use_fixture "$input"; snap
  want_roles=""
  if [[ "$removable" != "-" ]]; then want_roles="$removable "; fi

  # preview: read-only, one remove: line per legacy table, in file order
  run "$ROOT" --preview
  expect_rc "$label: preview" 0
  [[ "$(removed_roles)" == "$want_roles" ]] || fail "$label: preview remove: roles '$(removed_roles)' != '$want_roles'"
  expect_cfg_unchanged "$label: after preview"
  if [[ "$review" != "-" ]]; then
    for subject in $review; do expect_out_prefix "$label: review line" "review: $subject "; done
  else
    expect_out_no_prefix "$label: no review line" "review: "
  fi
  case "$outcome" in
    deleted)
      expect_out_has_line "$label: delete notice" "delete: .codex/config.toml"
      { for r in $removable; do printf 'remove: [agents.%s]\n' "$r"; done; printf 'delete: .codex/config.toml\n'; cat "$FIXTURES/$input"; } >"$T/expected.out" || exit 2
      expect_same "$label: preview is the remove lines, the delete notice and the full file" "$T/out" "$T/expected.out"
      ;;
    unchanged)
      expect_out_no_prefix "$label: nothing to remove" "remove: "
      expect_out_no_prefix "$label: no delete notice" "delete: "
      expect_out_no_prefix "$label: no diff" "--- "
      # nothing removable and nothing to review: the preview prints nothing at all
      if [[ "$removable" == "-" && "$review" == "-" ]]; then
        expect_out_empty "$label: preview prints nothing"
        expect_err_empty "$label: preview prints nothing on stderr"
      fi
      ;;
    *)
      expect_out_has_line "$label: diff old label" "--- a/.codex/config.toml"
      expect_out_has_line "$label: diff new label" "+++ b/.codex/config.toml"
      expect_out_no_prefix "$label: no delete notice" "delete: "
      for r in $removable; do expect_out_has_line "$label: diff drops the $r header" "-[agents.$r]"; done
      ;;
  esac

  # a review table refuses --apply and leaves the bytes alone. Only a subject whose bracket text is
  # a bare role name is driven: [agents.planner.extra] would be refused as an unknown role (a
  # different reason), and its parent [agents.planner] is a review subject of its own.
  for subject in $review; do
    case "$subject" in
      "[agents."*"]")
        role="${subject#\[agents.}"; role="${role%\]}"
        case "$role" in *.*) continue ;; esac
        run "$ROOT" --apply "$role"
        expect_rc "$label: apply $role (review) refused" 2
        expect_err_has "$label: apply $role (review) refused for the review reason" "is not a removable legacy table"
        expect_cfg_unchanged "$label: after the refused apply of $role"
        ;;
    esac
  done

  # apply with the listed removable roles
  if [[ "$removable" != "-" ]]; then
    # shellcheck disable=SC2086
    run "$ROOT" --apply $removable
    expect_rc "$label: apply" 0
    for r in $removable; do expect_out_has_line "$label: apply reports $r" "removed [agents.$r]"; done
    if [[ "$outcome" == deleted ]]; then
      [[ ! -e "$CFG" && ! -L "$CFG" ]] || fail "$label: apply must delete .codex/config.toml"
      expect_out_has_line "$label: apply reports the deletion" "deleted .codex/config.toml"
    else
      expect_same "$label: apply matches $outcome" "$CFG" "$FIXTURES/$outcome"
    fi
  fi

  # clean second run: no remove: line, exit 0
  run "$ROOT" --preview
  expect_rc "$label: second preview" 0
  expect_out_no_prefix "$label: second preview has nothing to remove" "remove: "
  expect_out_no_prefix "$label: second preview has no delete notice" "delete: "
done <<<"$MANI_ROWS"

# AC3: the diff removes only the legacy tables, never the [agents] settings table or [plugins]
new_root; use_fixture user-settings.input.toml
run "$ROOT" --preview
expect_rc "user-settings diff" 0
expect_out_has_line "user-settings diff is really a diff of the config" "+++ b/.codex/config.toml"
expect_out_has_line "user-settings diff drops a legacy header" "-[agents.planner]"
expect_out_lacks_line "user-settings diff keeps the [agents] settings table" "-[agents]"
expect_out_lacks_line "user-settings diff keeps [plugins]" "-[plugins]"
expect_out_lacks_line "user-settings diff keeps the top-level keys" '-model = "gpt-5.6"'

# -- 3. Missing file, refusals of unsafe targets ------------------------------------------------
new_root bare
run "$ROOT" --preview
expect_rc "missing file: preview" 0; expect_out_empty "missing file: preview"; expect_err_empty "missing file: preview"
[[ ! -e "$ROOT/.codex" ]] || fail "missing file: preview must not create .codex"
run "$ROOT" --apply planner
expect_rc "missing file: apply exits 2 (a named role is no longer removable)" 2
expect_out_empty "missing file: apply stdout"
expect_err_has "missing file: apply names the file" ".codex/config.toml"
[[ ! -e "$ROOT/.codex" ]] || fail "missing file: apply must not create .codex"
new_root   # .codex exists, config.toml does not
run "$ROOT" --preview
expect_rc "missing config in an existing .codex: preview" 0; expect_out_empty "missing config in an existing .codex: preview"
run "$ROOT" --apply planner
expect_rc "missing config in an existing .codex: apply" 2
expect_err_has "missing config in an existing .codex: apply says it does not exist" "does not exist"
[[ -z "$(find "$ROOT/.codex" -mindepth 1 -print)" ]] || fail "missing config: .codex must stay empty"

# .codex that is a regular file (ENOTDIR for the config path): refused in both modes, never "missing"
new_root bare
printf 'not a directory\n' >"$ROOT/.codex" || exit 2
cp -p "$ROOT/.codex" "$T/codexfile$n.copy" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc ".codex is a regular file ($mode)" 2
  expect_out_empty ".codex is a regular file ($mode)"
  expect_err_has ".codex is a regular file ($mode) says it is not a searchable directory" "not a searchable directory"
  if grep -qF -- "$ROOT" "$T/err"; then fail ".codex is a regular file ($mode): the message must not print the resolved root"; fi
  expect_same ".codex is a regular file ($mode): byte-identical" "$ROOT/.codex" "$T/codexfile$n.copy"
done
# .codex that is not searchable (EACCES for the config path): same refusal. chmod cannot block root.
new_root; use_fixture user-settings.input.toml; snap
if [[ "$(id -u)" -eq 0 ]]; then
  skip "SKIP: non-searchable .codex case (running as root: chmod cannot block root)"
else
  for mode in --preview "--apply planner"; do
    # root-safe: the id -u branch above skips this case for root; DAC is the only lever for a non-searchable directory
    chmod 000 "$ROOT/.codex" || exit 2
    # shellcheck disable=SC2086
    run "$ROOT" $mode
    chmod 755 "$ROOT/.codex" || exit 2
    expect_rc "non-searchable .codex ($mode)" 2
    expect_out_empty "non-searchable .codex ($mode)"
    expect_err_has "non-searchable .codex ($mode) says it is not a searchable directory" "not a searchable directory"
    expect_cfg_unchanged "non-searchable .codex ($mode)"
  done
fi

# <root> that is not a searchable directory (nonexistent, a regular file, mode 000): refused in both
# modes, never read as "no config". The message says <root> literally, never the resolved path.
new_root bare
rm -rf "$ROOT" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc "nonexistent <root> ($mode)" 2
  expect_out_empty "nonexistent <root> ($mode)"
  expect_err_has "nonexistent <root> ($mode) says why" "<root> is not a searchable directory"
  if grep -qF -- "$ROOT" "$T/err"; then fail "nonexistent <root> ($mode): the message must not print the resolved root"; fi
  [[ ! -e "$ROOT" ]] || fail "nonexistent <root> ($mode): the root must not be created"
done
new_root bare
rm -rf "$ROOT" || exit 2
printf 'not a directory\n' >"$ROOT" || exit 2
cp -p "$ROOT" "$T/rootfile$n.copy" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc "<root> is a regular file ($mode)" 2
  expect_out_empty "<root> is a regular file ($mode)"
  expect_err_has "<root> is a regular file ($mode) says why" "<root> is not a searchable directory"
  if grep -qF -- "$ROOT" "$T/err"; then fail "<root> is a regular file ($mode): the message must not print the resolved root"; fi
  expect_same "<root> is a regular file ($mode): byte-identical" "$ROOT" "$T/rootfile$n.copy"
done
new_root; use_fixture user-settings.input.toml; snap
if [[ "$(id -u)" -eq 0 ]]; then
  skip "SKIP: non-searchable <root> case (running as root: chmod cannot block root)"
else
  for mode in --preview "--apply planner"; do
    # root-safe: the id -u branch above skips this case for root; DAC is the only lever for a non-searchable directory
    chmod 000 "$ROOT" || exit 2
    # shellcheck disable=SC2086
    run "$ROOT" $mode
    chmod 755 "$ROOT" || exit 2
    expect_rc "non-searchable <root> ($mode)" 2
    expect_out_empty "non-searchable <root> ($mode)"
    expect_err_has "non-searchable <root> ($mode) says why" "<root> is not a searchable directory"
    if grep -qF -- "$ROOT" "$T/err"; then fail "non-searchable <root> ($mode): the message must not print the resolved root"; fi
    expect_cfg_unchanged "non-searchable <root> ($mode)"
  done
fi

# symlinked config.toml: both modes exit 2; link and target untouched
new_root
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$T/target$n.toml"
cp -p "$T/target$n.toml" "$T/target$n.copy"
ln -s "$T/target$n.toml" "$CFG" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc "symlinked config.toml ($mode)" 2
  expect_err_has "symlinked config.toml ($mode) names the file, not the path" ".codex/config.toml"
  expect_err_has "symlinked config.toml ($mode) says why" "is a symlink"
  [[ -L "$CFG" ]] || fail "symlinked config.toml ($mode): the link must remain a symlink"
  [[ "$(readlink "$CFG")" == "$T/target$n.toml" ]] || fail "symlinked config.toml ($mode): the link target changed"
  expect_same "symlinked config.toml ($mode): target byte-identical" "$T/target$n.toml" "$T/target$n.copy"
done
# dangling symlink
new_root
ln -s "$T/nowhere$n.toml" "$CFG" || exit 2
run "$ROOT" --preview; expect_rc "dangling symlink config.toml: preview" 2; expect_err_has "dangling symlink config.toml: preview" "is a symlink"
run "$ROOT" --apply planner; expect_rc "dangling symlink config.toml: apply" 2; expect_err_has "dangling symlink config.toml: apply" "is a symlink"
[[ ! -e "$T/nowhere$n.toml" ]] || fail "dangling symlink: the target must not be created"

# symlinked .codex directory: both modes exit 2; the target is never rewritten, deleted or swept
new_root bare
mkdir -p "$T/outside$n" || exit 2
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$T/outside$n/config.toml"
printf 'stale' >"$T/outside$n/.clean-legacy-config.AbCdEf"
cp -p "$T/outside$n/config.toml" "$T/outside$n.config.copy"
ln -s "$T/outside$n" "$ROOT/.codex" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc "symlinked .codex ($mode)" 2
  expect_err_has "symlinked .codex ($mode) says why" "is a symlink"
  expect_out_empty "symlinked .codex ($mode)"
  expect_same "symlinked .codex ($mode): the target config is byte-identical" "$T/outside$n/config.toml" "$T/outside$n.config.copy"
  [[ -f "$T/outside$n/.clean-legacy-config.AbCdEf" ]] || fail "symlinked .codex ($mode): nothing behind the link may be swept"
  [[ "$(find "$T/outside$n" -mindepth 1 | wc -l | tr -d '[:space:]')" -eq 2 ]] || fail "symlinked .codex ($mode): no file may be added behind the link"
done

# non-regular config.toml: a directory, then a FIFO (must not hang)
new_root
mkdir "$CFG" || exit 2
for mode in --preview "--apply planner"; do
  # shellcheck disable=SC2086
  run "$ROOT" $mode
  expect_rc "directory as config.toml ($mode)" 2
  expect_err_has "directory as config.toml ($mode) says why" "not a regular file"
  [[ -d "$CFG" ]] || fail "directory as config.toml ($mode): the directory must remain"
done
if command -v mkfifo >/dev/null 2>&1; then
  new_root
  mkfifo "$CFG" || exit 2
  for mode in --preview "--apply planner"; do
    # shellcheck disable=SC2086
    run "$ROOT" $mode
    expect_rc "FIFO as config.toml ($mode)" 2
    expect_err_has "FIFO as config.toml ($mode) says why" "not a regular file"
    [[ -p "$CFG" ]] || fail "FIFO as config.toml ($mode): the FIFO must remain"
  done
else
  skip "SKIP: FIFO case (mkfifo is not installed)"
fi

# -- 4. Usage errors: nothing is written --------------------------------------------------------
new_root; use_fixture legacy-only.input.toml; snap
run "$ROOT"; expect_rc "no mode" 2; expect_err_has "no mode" "--preview"; expect_cfg_unchanged "no mode"
run "$ROOT" --apply; expect_rc "--apply without a role" 2; expect_cfg_unchanged "--apply without a role"
run "$ROOT" --apply nosuch-role; expect_rc "--apply with an unknown role" 2; expect_cfg_unchanged "--apply with an unknown role"
run "$ROOT" --apply planner planner; expect_rc "--apply with a duplicated role" 2; expect_cfg_unchanged "--apply with a duplicated role"
run "$ROOT" --apply planner nosuch-role; expect_rc "--apply with one good and one unknown role" 2; expect_cfg_unchanged "--apply good plus unknown role"
run "$ROOT" --preview --apply planner; expect_rc "--preview then --apply" 2; expect_cfg_unchanged "--preview then --apply"
run "$ROOT" --apply planner --preview; expect_rc "--apply then --preview" 2; expect_cfg_unchanged "--apply then --preview"
run "$ROOT" --preview --preview; expect_rc "--preview twice" 2; expect_cfg_unchanged "--preview twice"
run "$ROOT" --bogus; expect_rc "unknown option" 2; expect_cfg_unchanged "unknown option"
run "$ROOT" "$ROOT" --preview; expect_rc "two roots" 2; expect_cfg_unchanged "two roots"
for role in planner implementer critical-reviewer acceptance-reviewer context-gatherer structure-analyzer domain-specialist; do
  run "$ROOT" --apply "$role"; expect_rc "--apply $role (each known role is accepted)" 0
  if grep -qxF -- "[agents.$role]" "$CFG"; then fail "--apply $role: the $role table must be gone"; fi
  [[ "$(grep -c '^\[agents\.' "$CFG")" -eq 6 ]] || fail "--apply $role: exactly the other six legacy tables must remain"
  new_root; use_fixture legacy-only.input.toml; snap
done

# -- 5. The default root is "." and messages print the literal file name, never the root --------
new_root; use_fixture user-settings.input.toml; snap
run_in "$ROOT" --preview
expect_rc "default root: preview" 0
expect_out_prefix "default root: preview lists the legacy tables" "remove: [agents.planner]"
expect_out_has_line "default root: diff labels" "+++ b/.codex/config.toml"
if grep -qF -- "$ROOT" "$T/out"; then fail "default root: stdout must not print the resolved root"; fi
expect_cfg_unchanged "default root: preview"
run_in "$ROOT" --apply planner implementer context-gatherer
expect_rc "default root: apply" 0
expect_same "default root: apply result" "$CFG" "$FIXTURES/user-settings.expected.toml"
new_root
ln -s "$T/x$n" "$CFG" || exit 2
run "$ROOT" --preview
expect_rc "refusal message names the file" 2
expect_err_has "refusal message names the file, not the root" ".codex/config.toml"
if grep -qF -- "$ROOT" "$T/err"; then fail "refusal message must print .codex/config.toml, not the resolved root (got: $(cat "$T/err"))"; fi

# -- 6. Whole-file review: a CR byte or a multi-line string, only when the file mentions agents -
new_root
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[notes]' 'text = """' 'hello' '"""' >"$CFG"
review_only "multi-line string with agents" "review: .codex/config.toml " planner
expect_review_count "multi-line string with agents: exactly one whole-file review" 1
run "$ROOT" --preview
expect_out_no_prefix "multi-line string with agents: no remove line" "remove: "
new_root
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[notes]' "text = '''" 'hello' "'''" >"$CFG"
review_only "literal multi-line string with agents" "review: .codex/config.toml " planner
expect_review_count "literal multi-line string with agents: exactly one whole-file review" 1
new_root
lines '[notes]' 'text = """' 'hello' '"""' >"$CFG"; snap
preview_clean "multi-line string without agents: no review"
expect_cfg_unchanged "multi-line string without agents"
new_root
printf '[agents.planner]\r\ninstructions_file = ".codex/agents/planner.toml"\r\n' >"$CFG"
review_only "CR line endings with agents" "review: .codex/config.toml " planner
expect_review_count "CR line endings with agents: exactly one whole-file review" 1
new_root
printf '[agents.planner]\rinstructions_file = ".codex/agents/planner.toml"\r' >"$CFG"
review_only "CR-only line endings with agents" "review: .codex/config.toml " planner
new_root
printf '[plugins]\r\ncenci = true\r\n' >"$CFG"; snap
preview_clean "CR line endings without agents: no review, no remove"
expect_cfg_unchanged "CR line endings without agents"

# -- 7. Known-role forms that are not provably the legacy shape stay byte-identical -------------
new_root   # dotted key at top level
lines 'agents.planner.instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "top-level dotted key" "review: agents.planner " planner
new_root   # dotted key beside a legacy table: the table is no longer provably the only definition
lines 'agents.planner.instructions_file = ".codex/agents/planner.toml"' '' '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "dotted key beside a legacy table" "review: agents.planner " planner
new_root   # dotted key inside the [agents] table
lines '[agents]' 'planner.instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "dotted key inside [agents]" "review: agents.planner " planner
new_root   # inline table inside the [agents] table
lines '[agents]' 'planner = { instructions_file = ".codex/agents/planner.toml" }' >"$CFG"
review_only "inline role inside [agents]" "review: agents.planner " planner
new_root   # inline agents table
lines 'agents = { planner = { instructions_file = ".codex/agents/planner.toml" } }' >"$CFG"
review_only "inline agents table" "review: agents " planner
new_root   # inline agents table next to a legacy table: every role is blocked
lines 'agents = { max_threads = 4 }' '' '[agents.implementer]' 'instructions_file = ".codex/agents/implementer.toml"' >"$CFG"
review_only "inline agents table beside a legacy table" "review: agents " implementer
new_root   # sub-table next to a legacy table: both reported, neither removed
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[agents.planner.extra]' 'note = "x"' >"$CFG"
review_only "known-role sub-table" "review: [agents.planner.extra] " planner
expect_out_prefix "known-role sub-table: the parent is reported too" "review: [agents.planner] "
new_root   # array of tables
lines '[[agents.planner]]' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "array of tables" "review: [[agents.planner]] " planner
new_root   # duplicate header
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "duplicate header" "review: [agents.planner] " planner
expect_review_count "duplicate header: reported once" 1
for variant in '["agents"."planner"]' '[agents."planner"]' '[ agents.planner ]' '[agents.planner] # legacy' '[agents.planner] ' ' [agents.planner]' "[agents.'planner']"; do
  new_root
  lines "$variant" 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
  review_only "header variant '$variant'" "review: [agents.planner] " planner
done
for key_line in 'instructions_file = ".codex/agents/implementer.toml"' "instructions_file = '.codex/agents/planner.toml'" 'instructions_file = ".codex/agents/planner.toml" # why' 'instructions_file=".codex/agents/planner.toml"' 'instructions_file = "planner.toml"'; do
  new_root
  lines '[agents.planner]' "$key_line" >"$CFG"
  review_only "other instructions_file value '$key_line'" "review: [agents.planner] " planner
done
new_root   # the key twice
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
review_only "instructions_file twice" "review: [agents.planner] " planner
new_root   # a non-cenci role is never touched, even with the legacy key
lines '[agents.helper]' 'instructions_file = ".codex/agents/helper.toml"' '' '[agents.planner-2]' 'name = "x"' >"$CFG"; snap
preview_clean "non-cenci [agents.<name>] tables: no remove, no review"
expect_cfg_unchanged "non-cenci [agents.<name>] tables"
run "$ROOT" --apply helper; expect_rc "non-cenci role is not a known role" 2

# -- 8. Multi-line arrays: a [-led continuation looks like a header (boundary invariant) ---------
# Removal stays safe only because a table is removed solely when its header AND its single
# instructions_file line are byte-exact and every other body line is blank or a comment.
new_root
lines '[settings]' 'values = [' '  [1, 2],' '  [3, 4],' ']' '' '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[extra]' 'matrix = [' '  [5, 6],' ']' >"$CFG"; snap
run "$ROOT" --preview
expect_rc "arrays around a legacy table: preview" 0
[[ "$(removed_roles)" == "planner " ]] || fail "arrays around a legacy table: expected remove planner, got '$(removed_roles)'"
expect_out_no_prefix "arrays around a legacy table: no review" "review: "
run "$ROOT" --apply planner
expect_rc "arrays around a legacy table: apply" 0
lines '[settings]' 'values = [' '  [1, 2],' '  [3, 4],' ']' '' '[extra]' 'matrix = [' '  [5, 6],' ']' >"$T/expected.arrays" || exit 2
expect_same "arrays around a legacy table: only the legacy table is gone, the arrays are byte-identical" "$CFG" "$T/expected.arrays"
new_root   # a legacy-looking table whose body holds a [-led continuation is reviewed, not mangled
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' 'values = [' '  [1, 2],' ']' >"$CFG"
review_only "legacy-looking table with a [-led array continuation" "review: [agents.planner] " planner
new_root   # a [-led continuation that reads like an agents header is not a removal either
lines '[settings]' 'values = [' '  [agents.planner],' ']' '' '[agents.implementer]' 'instructions_file = ".codex/agents/implementer.toml"' >"$CFG"; snap
run "$ROOT" --preview
expect_rc "agents-looking continuation: preview" 0
[[ "$(removed_roles)" == "implementer " ]] || fail "agents-looking continuation: expected remove implementer only, got '$(removed_roles)'"
run "$ROOT" --apply implementer
expect_rc "agents-looking continuation: apply" 0
lines '[settings]' 'values = [' '  [agents.planner],' ']' '' >"$T/expected.arrays2" || exit 2
expect_same "agents-looking continuation: the settings table is untouched" "$CFG" "$T/expected.arrays2"

# -- 9. All-or-nothing, subset apply, TOCTOU ----------------------------------------------------
new_root; use_fixture user-settings.input.toml; snap
run "$ROOT" --apply planner
expect_rc "subset apply" 0
lines 'model = "gpt-5.6"' 'approval_policy = "on-request"' '' '[agents]' 'max_threads = 4' 'max_depth = 1' '' \
  '[agents.implementer]' 'instructions_file = ".codex/agents/implementer.toml"' '' '[plugins]' 'cenci = true' '' \
  '[agents.context-gatherer]' 'instructions_file = ".codex/agents/context-gatherer.toml"' '' '[features]' 'multi_agent = true' >"$T/expected.subset" || exit 2
expect_same "subset apply: only the named table is gone, the others stay byte-intact" "$CFG" "$T/expected.subset"
run "$ROOT" --preview
[[ "$(removed_roles)" == "implementer context-gatherer " ]] || fail "subset apply: the rest must still be removable, got '$(removed_roles)'"
run "$ROOT" --apply implementer context-gatherer
expect_rc "subset apply: the rest" 0
expect_same "subset apply: the remainder matches the expected file" "$CFG" "$FIXTURES/user-settings.expected.toml"

new_root; use_fixture mixed.input.toml; snap   # one non-removable role in the list refuses everything
run "$ROOT" --apply planner implementer
expect_rc "apply with a review role in the list" 2
expect_err_has "apply with a review role in the list" "is not a removable legacy table"
expect_cfg_unchanged "apply with a review role in the list (the removable role stays too)"

new_root   # TOCTOU: the file changes after the preview
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' '' '[agents.implementer]' 'instructions_file = ".codex/agents/implementer.toml"' >"$CFG"
run "$ROOT" --preview
expect_rc "TOCTOU: preview" 0
[[ "$(removed_roles)" == "planner implementer " ]] || fail "TOCTOU: preview roles '$(removed_roles)'"
printf 'model = "added-after-the-preview"\n' >>"$CFG" || exit 2
snap
run "$ROOT" --apply planner implementer
expect_rc "TOCTOU: apply after an extra key appeared in a listed table" 2
expect_err_has "TOCTOU: apply after an extra key appeared in a listed table" "is not a removable legacy table"
expect_cfg_unchanged "TOCTOU: nothing is written, not even the still-removable planner table"
new_root   # TOCTOU: the table vanished after the preview
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
run "$ROOT" --preview
: >"$CFG"; snap
run "$ROOT" --apply planner
expect_rc "TOCTOU: apply after the table was removed by hand" 2
expect_err_has "TOCTOU: apply after the table was removed by hand" "is not a removable legacy table"
expect_cfg_unchanged "TOCTOU: removed-by-hand file"

# -- 10. Missing trailing newline: awk appends one, an untouched file is never rewritten -------
new_root   # a change rewrites the file; the final line gains a newline and nothing else is corrupted
printf '[agents.planner]\ninstructions_file = ".codex/agents/planner.toml"\n[plugins]\ncenci = true' >"$CFG"
run "$ROOT" --apply planner
expect_rc "no trailing newline: apply" 0
expect_bytes "no trailing newline: the rewrite ends with exactly one newline" '[plugins]\ncenci = true\n'
new_root   # the legacy table is last and has no newline
printf '[plugins]\ncenci = true\n\n[agents.planner]\ninstructions_file = ".codex/agents/planner.toml"' >"$CFG"
run "$ROOT" --apply planner
expect_rc "no trailing newline on the last table: apply" 0
expect_bytes "no trailing newline on the last table" '[plugins]\ncenci = true\n\n'
new_root   # nothing to change: the bytes (including the missing newline) are never rewritten
printf '[plugins]\ncenci = true' >"$CFG"; snap
preview_clean "no trailing newline, nothing to change"
expect_cfg_unchanged "no trailing newline, nothing to change"
run "$ROOT" --apply planner; expect_rc "no trailing newline, nothing to change: apply refuses" 2
expect_err_has "no trailing newline, nothing to change: apply refuses" "is not a removable legacy table"
expect_cfg_unchanged "no trailing newline, nothing to change: after refused apply"
new_root   # a legacy-only file without a trailing newline is still deleted
printf '# old\n[agents.planner]\ninstructions_file = ".codex/agents/planner.toml"' >"$CFG"
run "$ROOT" --apply planner
expect_rc "no trailing newline, legacy only: apply" 0
[[ ! -e "$CFG" ]] || fail "no trailing newline, legacy only: the file must be deleted"

# -- 11. Comment lines survive; delete only when nothing but blanks and comments remain ----------
new_root
lines '# keep this' '[agents.planner]' '# and this' 'instructions_file = ".codex/agents/planner.toml"' '' '   # indented comment' >"$CFG"
run "$ROOT" --preview
expect_out_has_line "comment-only remainder: delete notice" "delete: .codex/config.toml"
run "$ROOT" --apply planner
expect_rc "comment-only remainder: apply" 0
[[ ! -e "$CFG" ]] || fail "comment-only remainder: the file must be deleted"
new_root   # a surviving key keeps the file
lines 'model = "x"' '' '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' >"$CFG"
run "$ROOT" --preview
expect_out_no_prefix "a surviving key keeps the file: no delete notice" "delete: "
expect_out_prefix "a surviving key keeps the file: a diff" "--- a/.codex/config.toml"

# -- 12. Stale temp sweep: only regular .clean-legacy-config.* siblings, only on --apply --------
new_root; use_fixture user-settings.input.toml
mkdir "$ROOT/.codex/agents" || exit 2
printf 'name = "planner"\n' >"$ROOT/.codex/agents/planner.toml"
cp -p "$ROOT/.codex/agents/planner.toml" "$T/planner.copy"
printf 'stale' >"$ROOT/.codex/.clean-legacy-config.AbCdEf"
printf 'keep' >"$ROOT/.codex/.unrelated-dotfile"
printf 'keep' >"$T/outside-target$n"
ln -s "$T/outside-target$n" "$ROOT/.codex/.clean-legacy-config.LnKxyz" || exit 2
mkdir "$ROOT/.codex/.clean-legacy-config.DirDir" || exit 2
snap
run "$ROOT" --preview
expect_rc "stale sweep: preview" 0
[[ -f "$ROOT/.codex/.clean-legacy-config.AbCdEf" ]] || fail "stale sweep: --preview is read-only and must leave a stale temp file"
expect_cfg_unchanged "stale sweep: preview"
run "$ROOT" --apply planner implementer context-gatherer
expect_rc "stale sweep: apply" 0
[[ ! -e "$ROOT/.codex/.clean-legacy-config.AbCdEf" ]] || fail "stale sweep: the stale regular temp file must be removed by --apply"
[[ -f "$ROOT/.codex/.unrelated-dotfile" ]] || fail "stale sweep: an unrelated dotfile must be untouched"
[[ -L "$ROOT/.codex/.clean-legacy-config.LnKxyz" ]] || fail "stale sweep: a symlink must never be followed or removed"
[[ "$(cat "$T/outside-target$n")" == keep ]] || fail "stale sweep: the symlink target changed"
[[ -d "$ROOT/.codex/.clean-legacy-config.DirDir" ]] || fail "stale sweep: a directory must be left alone"
expect_same "stale sweep: agents/ content is untouched" "$ROOT/.codex/agents/planner.toml" "$T/planner.copy"
expect_same "stale sweep: apply result" "$CFG" "$FIXTURES/user-settings.expected.toml"
[[ "$(find "$ROOT/.codex" -maxdepth 1 -name '.clean-legacy-config.*' -type f | wc -l | tr -d '[:space:]')" -eq 0 ]] || fail "stale sweep: no temp file may be left behind after apply"
new_root   # a refused apply does not sweep and leaves nothing
lines '[agents.planner]' 'instructions_file = ".codex/agents/planner.toml"' 'x = 1' >"$CFG"
printf 'stale' >"$ROOT/.codex/.clean-legacy-config.QwErTy"
run "$ROOT" --apply planner
expect_rc "refused apply" 2
expect_err_has "refused apply" "is not a removable legacy table"
[[ -f "$ROOT/.codex/.clean-legacy-config.QwErTy" ]] || fail "a refused apply writes nothing, so it must not sweep either"

# -- 13. mktemp failure in a read-only .codex/: exit 1, original byte-identical -------------------
new_root; use_fixture user-settings.input.toml; snap
if [[ "$(id -u)" -eq 0 ]]; then
  skip "SKIP: read-only .codex/ mktemp failure case (running as root: chmod cannot block root)"
else
  # root-safe: the id -u branch above skips this case for root; DAC is the only lever for mktemp here
  chmod 555 "$ROOT/.codex" || exit 2
  run "$ROOT" --apply planner implementer context-gatherer
  chmod 755 "$ROOT/.codex" || exit 2
  expect_rc "read-only .codex: mktemp failure" 1
  expect_cfg_unchanged "read-only .codex: the original stays byte-identical"
  [[ -s "$T/err" ]] || fail "read-only .codex: a mktemp failure must say so on stderr"
  [[ "$(find "$ROOT/.codex" -mindepth 1 | wc -l | tr -d '[:space:]')" -eq 1 ]] || fail "read-only .codex: no temp file may be left behind"
fi

# -- 14. Preview must not leave temp files behind and must not need a writable .codex/ ------------
new_root; use_fixture user-settings.input.toml
before="$(find "$ROOT" -mindepth 1 | sort)" || exit 2
run "$ROOT" --preview
after="$(find "$ROOT" -mindepth 1 | sort)" || exit 2
[[ "$before" == "$after" ]] || fail "preview must not create or remove anything under the root"

# -- 15. Write-path integrity: a rewrite that cannot be trusted never replaces or deletes ----------
# Driven by awk shims (no permission bits, so root-safe and independent of section 13).
new_root; use_fixture user-settings.input.toml; snap   # the rewrite exits 0 with EMPTY output while other settings exist
make_shim emptyrw ':' 'exit 0'
run_shim emptyrw "$ROOT" --apply planner implementer context-gatherer
expect_rc "empty rewrite output beside other settings: apply" 1
expect_err_has "empty rewrite output beside other settings: apply" ".codex/config.toml"
expect_cfg_unchanged "empty rewrite output beside other settings"
expect_no_temp "empty rewrite output beside other settings"

new_root; use_fixture legacy-only.input.toml; snap   # the config is emptied while the rewrite runs: it must not be deleted
make_shim racetrunc ':' ": >\"$CFG\""
run_shim racetrunc "$ROOT" --apply planner implementer critical-reviewer acceptance-reviewer context-gatherer structure-analyzer domain-specialist
expect_rc "config truncated during the rewrite: apply" 2
expect_err_has "config truncated during the rewrite: apply" "changed while it was being rewritten"
[[ -f "$CFG" && ! -s "$CFG" ]] || fail "config truncated during the rewrite: the file must still exist (not deleted, not replaced)"
expect_no_temp "config truncated during the rewrite"

# The file changes OUTSIDE the agents tables while the rewrite runs (the rewrite works from a
# snapshot taken before it): the final byte comparison of the live file with that snapshot must
# refuse, so the edit is never lost. Partial branch (mv), then the delete branch (rm).
new_root; use_fixture user-settings.input.toml
make_shim editappend ':' "printf 'model = \"x\"\\n' >>\"$CFG\""
cp -p "$CFG" "$T/edit-expected$n" || exit 2
printf 'model = "x"\n' >>"$T/edit-expected$n" || exit 2
run_shim editappend "$ROOT" --apply planner implementer context-gatherer
expect_rc "non-agents key appended during the rewrite: apply" 2
expect_err_has "non-agents key appended during the rewrite: apply" "changed while it was being rewritten"
expect_same "non-agents key appended during the rewrite: the new bytes are kept, nothing replaced" "$CFG" "$T/edit-expected$n"
expect_no_temp "non-agents key appended during the rewrite"

new_root; use_fixture user-settings.input.toml
make_shim editplugins ':' "sed 's/cenci = true/cenci = false/' \"$CFG\" >\"$T/edit-tmp$n\" && cat \"$T/edit-tmp$n\" >\"$CFG\""
sed 's/cenci = true/cenci = false/' "$CFG" >"$T/edit-expected$n" || exit 2
run_shim editplugins "$ROOT" --apply planner implementer context-gatherer
expect_rc "[plugins] edited during the rewrite: apply" 2
expect_err_has "[plugins] edited during the rewrite: apply" "changed while it was being rewritten"
expect_same "[plugins] edited during the rewrite: the edited bytes are kept, nothing replaced" "$CFG" "$T/edit-expected$n"
expect_no_temp "[plugins] edited during the rewrite"

new_root; use_fixture legacy-only.input.toml   # delete branch: a comment added to a legacy-only file (classification-neutral) is not deleted
make_shim editdelete ':' "printf '# added during the rewrite\\n' >>\"$CFG\""
cp -p "$CFG" "$T/edit-expected$n" || exit 2
printf '# added during the rewrite\n' >>"$T/edit-expected$n" || exit 2
run_shim editdelete "$ROOT" --apply planner implementer critical-reviewer acceptance-reviewer context-gatherer structure-analyzer domain-specialist
expect_rc "comment appended during a delete-branch rewrite: apply" 2
expect_err_has "comment appended during a delete-branch rewrite: apply" "changed while it was being rewritten"
expect_same "comment appended during a delete-branch rewrite: the file is kept with the new bytes" "$CFG" "$T/edit-expected$n"
expect_no_temp "comment appended during a delete-branch rewrite"

# The snapshot is the rewrite's only input: a change that lands after it is taken and is undone
# before the comparison is byte-identical, so it is not an error and the rewrite is applied.
new_root; use_fixture user-settings.input.toml
make_shim editrevert ':' "cp -p \"$CFG\" \"$T/revert-save$n\" && printf 'model = \"x\"\\n' >>\"$CFG\" && cat \"$T/revert-save$n\" >\"$CFG\""
run_shim editrevert "$ROOT" --apply planner implementer context-gatherer
expect_rc "change undone before the comparison: apply" 0
expect_same "change undone before the comparison: the rewrite is applied" "$CFG" "$FIXTURES/user-settings.expected.toml"
expect_no_temp "change undone before the comparison"

new_root; use_fixture user-settings.input.toml; snap   # the snapshot's classification differs from the one the roles were checked against
make_shim recheck "if [ -e \"$T/cnt$n\" ]; then exit 0; fi; : >\"$T/cnt$n\"" ':'
run_shim recheck "$ROOT" --apply planner implementer context-gatherer
expect_rc "re-check classification differs: apply" 2
expect_err_has "re-check classification differs: apply" "changed while it was being rewritten"
expect_cfg_unchanged "re-check classification differs"
expect_no_temp "re-check classification differs"

new_root; use_fixture user-settings.input.toml; snap   # classify fails
make_shim classifyfail 'exit 3' ':'
run_shim classifyfail "$ROOT" --apply planner implementer context-gatherer
expect_rc "classify fails: apply" 1
expect_err_has "classify fails: apply" ".codex/config.toml"
expect_cfg_unchanged "classify fails: apply"
expect_no_temp "classify fails: apply"
run_shim classifyfail "$ROOT" --preview
expect_rc "classify fails: preview" 1
expect_cfg_unchanged "classify fails: preview"

new_root; use_fixture user-settings.input.toml; snap   # the rewrite fails
make_shim rewritefail ':' 'exit 3'
run_shim rewritefail "$ROOT" --apply planner implementer context-gatherer
expect_rc "rewrite fails: apply" 1
expect_err_has "rewrite fails: apply" ".codex/config.toml"
expect_cfg_unchanged "rewrite fails: apply"
expect_no_temp "rewrite fails: apply"

# A SIGTERM delivered while the rewrite runs (the shim signals its parent, the script) must still
# clean up: exit 143, no .clean-legacy-config.* sibling, no preview temp file, config untouched.
# Deterministic: the shell runs its trap as soon as the shim (the foreground child) returns.
new_root; use_fixture user-settings.input.toml; snap
make_shim sigterm ':' 'kill -TERM "$PPID"'
run_shim sigterm "$ROOT" --apply planner implementer context-gatherer
expect_rc "SIGTERM during the apply rewrite" 143
expect_cfg_unchanged "SIGTERM during the apply rewrite"
expect_no_temp "SIGTERM during the apply rewrite"
mkdir "$T/ptmp$n" || exit 2
had_tmpdir="${TMPDIR+set}"; old_tmpdir="${TMPDIR-}"
TMPDIR="$T/ptmp$n"; export TMPDIR
run_shim sigterm "$ROOT" --preview
if [[ -n "$had_tmpdir" ]]; then TMPDIR="$old_tmpdir"; else unset TMPDIR; fi
expect_rc "SIGTERM during the preview rewrite" 143
expect_cfg_unchanged "SIGTERM during the preview rewrite"
[[ "$(find "$T/ptmp$n" -mindepth 1 | wc -l | tr -d '[:space:]')" -eq 0 ]] || fail "SIGTERM during the preview rewrite: the preview temp file was left behind"

# -- 16. A partial removal keeps the file's permission bits -------------------------------------
for perm in 640 664; do
  new_root; use_fixture user-settings.input.toml
  chmod "$perm" "$CFG" || exit 2
  want_mode="$(mode_of "$CFG")"
  if [[ -z "$want_mode" ]]; then skip "not run: mode-preservation case $perm (ls -l reported no mode)"; continue; fi
  run "$ROOT" --apply planner
  expect_rc "mode $perm: partial apply" 0
  [[ "$(mode_of "$CFG")" == "$want_mode" ]] || fail "mode $perm: the apply changed the permissions ($want_mode -> $(mode_of "$CFG"))"
done

# =================================================================================================
# BEGIN procedure contract (#1819, #1826)
# The configure skill files asserted on below are stubbed or deleted by #1819 and #1826 (the
# terminal-UI replacement for configure). This is the ONE place to adjust or delete when they
# land; every test above this block is independent of these files, so deleting the block leaves a
# valid suite.
# =================================================================================================
GS_MD="$FLOW/skills/configure/phases/guidance-settings.md"
CX_MD="$FLOW/skills/configure/codex.md"

# step0_of <file> -- step 0 of the guidance-settings procedure: from its heading to the next
# top-level step, ignoring headings inside code fences. Pure extractor, never calls fail().
step0_of() {
  awk '
    /^```/ { infence = !infence }
    !infence && /^0\. \*\*Generate Codex agent adapters\*\*/ { on = 1 }
    !infence && on && /^1\. \*\*/ { exit }
    on { print }
  ' "$1"
}
first_line() { # <file> <needle> [min-line] -- first line >= min containing the needle, else empty
  awk -v n="$2" -v m="${3:-1}" 'NR >= m && index($0, n) { print NR; exit }' "$1"
}
# contract_order_ok <file> -- 0 only when, inside step 0, the preview comes first, then one
# AskUserQuestion carrying both choices, then the apply; and the question is gated both ways.
contract_order_ok() {
  local f="$1" s="$T/step0.txt" lp lask lq lk lmax la
  step0_of "$f" >"$s" || return 1
  [[ -s "$s" ]] || return 1
  lp="$(first_line "$s" 'codex/clean-legacy-config.sh" . --preview')" || return 1
  [[ -n "$lp" ]] || return 1
  lask="$(first_line "$s" 'AskUserQuestion' "$lp")" || return 1
  [[ -n "$lask" ]] || return 1
  lq="$(first_line "$s" 'Remove the legacy tables (Recommended)' "$lask")" || return 1
  lk="$(first_line "$s" 'Keep unchanged' "$lask")" || return 1
  [[ -n "$lq" && -n "$lk" ]] || return 1
  lmax="$lq"; if [[ "$lk" -gt "$lmax" ]]; then lmax="$lk"; fi
  la="$(first_line "$s" 'codex/clean-legacy-config.sh" . --apply' "$((lmax + 1))")" || return 1
  [[ -n "$la" ]] || return 1
  grep -qF -- 'Only after "Remove"' "$s" || return 1
  grep -qF -- 'ask nothing' "$s" || return 1
  return 0
}
file_has() { # <label> <file> <needle>
  if [[ ! -f "$2" ]]; then fail "$1: $2 is missing"; return; fi
  grep -qF -- "$3" "$2" || fail "$1: $2 lacks '$3'"
}
file_lacks() { # <label> <file> <needle> -- a missing file fails (never a vacuous pass)
  if [[ ! -f "$2" ]]; then fail "$1: $2 is missing"; return; fi
  if grep -qF -- "$3" "$2"; then fail "$1: $2 must not contain '$3'"; fi
}

if contract_order_ok "$GS_MD"; then :; else fail "contract: step 0 of guidance-settings.md must run --preview, then one AskUserQuestion (Remove the legacy tables (Recommended) / Keep unchanged), then --apply"; fi
for md in "$GS_MD" "$CX_MD"; do
  file_has "contract: shared script" "$md" 'codex/clean-legacy-config.sh'
  file_has "contract: --preview" "$md" '--preview'
  file_has "contract: --apply" "$md" '--apply'
  file_lacks "contract: no table-removal instructions of its own" "$md" 'instructions_file'
  file_has "contract: exit 2 reports the message" "$md" 'stop and report'
  file_has "contract: any other non-zero exit stops without a commit" "$md" 'any non-zero exit other than 2: stop with no commit'
  file_lacks "contract: the old exit-1-only wording is gone" "$md" 'On exit 1, stop with no commit'
done

# non-vacuity: the scoped extractor and the order check must fail on a broken copy
nv="$T/nv.md"
sed 's/^0\. \*\*Generate Codex agent adapters\*\*/0. **Renamed step**/' "$GS_MD" >"$nv" || exit 2
if contract_order_ok "$nv"; then fail "contract non-vacuity: a doc without the step-0 heading must fail the order check"; fi
step0_of "$nv" >"$T/step0.nv" || exit 2
[[ ! -s "$T/step0.nv" ]] || fail "contract non-vacuity: the step-0 extractor must be empty when the heading is absent"
sed 's/clean-legacy-config\.sh" \. --preview/clean-legacy-config.sh" . --check/' "$GS_MD" >"$nv" || exit 2
if contract_order_ok "$nv"; then fail "contract non-vacuity: a step 0 without the --preview anchor must fail the order check"; fi
sed 's/Remove the legacy tables (Recommended)/Remove them/' "$GS_MD" >"$nv" || exit 2
if contract_order_ok "$nv"; then fail "contract non-vacuity: a step 0 without the Remove choice must fail the order check"; fi
{ # anchors present but in the wrong order: apply first
  printf '0. **Generate Codex agent adapters**\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --apply <role>...`\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --preview`, ask one `AskUserQuestion` with\n'
  printf '     "Remove the legacy tables (Recommended)" or "Keep unchanged". Only after "Remove" ... ask nothing\n'
  printf '1. **Next**\n'
} >"$nv" || exit 2
if contract_order_ok "$nv"; then fail "contract non-vacuity: apply before preview must fail the order check"; fi
{ # all anchors present but outside step 0 (after the next top-level step)
  printf '0. **Generate Codex agent adapters**\n   - nothing here\n1. **Next**\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --preview`, ask one `AskUserQuestion` with\n'
  printf '     "Remove the legacy tables (Recommended)" or "Keep unchanged". Only after "Remove" ... ask nothing\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --apply <role>...`\n'
} >"$nv" || exit 2
if contract_order_ok "$nv"; then fail "contract non-vacuity: anchors outside step 0 must not satisfy the scoped check"; fi
{ # a heading shown inside a code fence is not a boundary or a start
  printf '```\n0. **Generate Codex agent adapters**\n```\n'
} >"$nv" || exit 2
step0_of "$nv" >"$T/step0.nv" || exit 2
[[ ! -s "$T/step0.nv" ]] || fail "contract non-vacuity: a step-0 heading inside a code fence must not start the scope"
{ # the well-formed shape passes, so the failures above are not a constant
  printf '0. **Generate Codex agent adapters**\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --preview`, ask one `AskUserQuestion` with\n'
  printf '     "Remove the legacy tables (Recommended)" or "Keep unchanged". Only after "Remove" ... ask nothing\n'
  printf '   - run `sh "${CLAUDE_PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --apply <role>...`\n'
  printf '1. **Next**\n'
} >"$nv" || exit 2
contract_order_ok "$nv" || fail "contract non-vacuity: the well-formed synthetic step 0 must pass the order check"
# =================================================================================================
# END procedure contract (#1819, #1826)
# =================================================================================================

if [[ "$failures" -ne 0 ]]; then
  echo "clean-legacy-config.test.sh ($SHELL_UNDER_TEST, awk=${CLC_AWK:-default}): $failures failure(s)" >&2
  exit 1
fi
echo "clean-legacy-config.test.sh ($SHELL_UNDER_TEST, awk=${CLC_AWK:-default}): all checks passed (skipped: $skips)"
