#!/usr/bin/env bash
# bootstrap-worktree.test.sh — named cases for bootstrap-worktree.sh (#1654).
#
# Every case builds a real git fixture: a main checkout with a committed
# .gitignore and .cenci/config.json, plus a linked worktree under
# .worktrees/fx, then runs the script from the worktree root. The script is a
# #!/bin/sh engine, so the whole case list runs once under the host's `sh`
# and again under every other available shell (bash, dash) — see
# flow/docs/shell-scripting-gotchas.md (bash-reserved names, #1101).
set -uo pipefail
unset CDPATH

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)" || exit 2
BS="${SCRIPT_DIR}/bootstrap-worktree.sh"
HOOK_SHELL="${HOOK_SHELL:-sh}"

# Isolate git from the host's global/system config (hooks, signing, templates).
export GIT_CONFIG_NOSYSTEM=1
export GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

SENTINEL="SENTINEL-SECRET-7f3c9e1a-do-not-print"
STATUS_PREFIX="BOOTSTRAP_STATUS="

failures=0
passes=0
CASE=""
case_no=0

WORK="$(mktemp -d)" || { echo "FAIL: mktemp -d failed" >&2; exit 2; }
WORK="$(cd "${WORK}" && pwd -P)" || { echo "FAIL: cannot resolve work dir" >&2; exit 2; }
trap 'rm -rf "${WORK}"' EXIT

fail() { echo "FAIL [${CASE}]: $*" >&2; failures=$((failures + 1)); }
pass() { passes=$((passes + 1)); }

assert_eq() { if [[ "$1" == "$2" ]]; then pass; else fail "$3: expected [$2], got [$1]"; fi; }
assert_contains() {
  [[ -n "$2" ]] || { fail "assert_contains called with an empty needle"; return; }
  if [[ "$1" == *"$2"* ]]; then pass; else fail "$3: expected to contain [$2]; actual: [$1]"; fi
}
assert_not_contains() {
  [[ -n "$2" ]] || { fail "assert_not_contains called with an empty needle"; return; }
  if [[ "$1" != *"$2"* ]]; then pass; else fail "$3: expected NOT to contain [$2]"; fi
}
assert_absent() { if [[ ! -e "$1" && ! -L "$1" ]]; then pass; else fail "$2: expected no file at $1"; fi; }
assert_present() { if [[ -e "$1" || -L "$1" ]]; then pass; else fail "$2: expected a file at $1"; fi; }

# new_case <name> — fresh per-case directory with a private TMPDIR and an
# "outside" directory that lives beyond both checkouts.
new_case() {
  CASE="$1"
  case_no=$((case_no + 1))
  CASE_DIR="${WORK}/case-${case_no}"
  OUTSIDE="${CASE_DIR}/outside"
  CASE_TMP="${CASE_DIR}/tmp"
  BS_PATH=""
  mkdir -p "${OUTSIDE}" "${CASE_TMP}" || { fail "cannot create case dirs"; return 1; }
  printf '%s\n' "${SENTINEL}" > "${OUTSIDE}/secret" || { fail "cannot write outside secret"; return 1; }
}

# make_fixture <gitignore-body> <config-json-or-empty> — commit both, then add
# the linked worktree. Sets MAIN and WT.
make_fixture() {
  MAIN="${CASE_DIR}/main"
  WT="${MAIN}/.worktrees/fx"
  mkdir -p "${MAIN}" || { fail "mkdir main"; return 1; }
  git -C "${MAIN}" init -q || { fail "git init"; return 1; }
  printf '.worktrees/\n%s\n' "$1" > "${MAIN}/.gitignore" || { fail "write .gitignore"; return 1; }
  printf 'fixture\n' > "${MAIN}/README.txt" || { fail "write README"; return 1; }
  if [[ -n "$2" ]]; then
    mkdir -p "${MAIN}/.cenci" || { fail "mkdir .cenci"; return 1; }
    printf '%s\n' "$2" > "${MAIN}/.cenci/config.json" || { fail "write config"; return 1; }
  fi
  git -C "${MAIN}" add -A || { fail "git add"; return 1; }
  git -C "${MAIN}" commit -q -m fixture || { fail "git commit"; return 1; }
  git -C "${MAIN}" worktree add -q -b fixture "${WT}" >/dev/null 2>&1 || { fail "git worktree add"; return 1; }
}

# cfg <jq-filter> [jq args...] — build a config JSON safely with jq.
cfg() { local filter="$1"; shift; jq -cn "$@" "${filter}"; }

# tool_bin_without <omit> — build ${CASE_DIR}/bin with a symlink to every tool
# the script needs except <omit> (empty omits nothing), and set BS_PATH to it so
# the next run_bs calls see a PATH that lacks exactly that tool. The shell is
# resolved to an absolute path because PATH no longer finds it.
BS_NEEDED_TOOLS="git jq ps mktemp cat rm awk find cp mv mkdir readlink dirname basename wc tr id sleep tail sh"
tool_bin_without() {
  local omit="$1" t src
  local bin="${CASE_DIR}/bin"
  rm -rf "${bin}"
  mkdir -p "${bin}" || { fail "cannot create tool bin"; return 1; }
  for t in ${BS_NEEDED_TOOLS}; do
    [[ "${t}" == "${omit}" ]] && continue
    src="$(command -v "${t}")" || { fail "host lacks ${t}"; return 1; }
    [[ "${src}" == /* ]] || { fail "${t} is not an executable path: ${src}"; return 1; }
    ln -s "${src}" "${bin}/${t}" || { fail "cannot link ${t}"; return 1; }
  done
  BS_SH="$(command -v "${HOOK_SHELL}")" || { fail "cannot resolve ${HOOK_SHELL}"; return 1; }
  BS_PATH="${bin}"
}

# run_bs <dir> [args...] — run the script from <dir>; capture stdout, stderr,
# exit code and the last non-empty stdout line. A non-empty BS_PATH replaces
# PATH for the script (see tool_bin_without).
run_bs() {
  local dir="$1"; shift
  local sh_cmd="${HOOK_SHELL}" path_val="${PATH}"
  if [[ -n "${BS_PATH}" ]]; then sh_cmd="${BS_SH}"; path_val="${BS_PATH}"; fi
  (cd "${dir}" && PATH="${path_val}" TMPDIR="${CASE_TMP}" "${sh_cmd}" "${BS}" "$@") \
    >"${CASE_DIR}/stdout" 2>"${CASE_DIR}/stderr" </dev/null
  CODE=$?
  OUT="$(cat "${CASE_DIR}/stdout")"
  ERR="$(cat "${CASE_DIR}/stderr")"
  LAST="$(awk 'NF { l = $0 } END { print l }' "${CASE_DIR}/stdout")"
  PREV="$(awk 'NF { p = l; l = $0 } END { print p }' "${CASE_DIR}/stdout")"
}

expect_status() {
  assert_eq "${LAST}" "${STATUS_PREFIX}$1" "last stdout line"
  if [[ "$1" == "unset" || "$1" == "done" ]]; then
    assert_eq "${CODE}" "0" "exit code"
  else
    # refused and setup-failed exit exactly 1; 2 means "could not run" (no
    # status line) and is distinct for Phase 2.
    assert_eq "${CODE}" "1" "exit code for $1"
  fi
}

# expect_could_not_run — exit exactly 2 with no status line at all.
expect_could_not_run() {
  assert_eq "${CODE}" "2" "could-not-run exit code"
  assert_not_contains "${OUT}" "${STATUS_PREFIX}" "stdout"
}

expect_refused() {
  expect_status refused
  assert_contains "${ERR}" "bootstrap-worktree.sh: refusing $1: $2" "stderr refusal line"
}

listing() { (cd "$1" && find . -name .git -prune -o -print | LC_ALL=C sort); }

# snapshot <dir> — the file listing plus a content checksum of every file, so a
# created, removed or modified file all change it.
snapshot() {
  (cd "$1" && {
    find . -name .git -prune -o -print | LC_ALL=C sort
    find . -name .git -prune -o -type f -exec cksum {} + | LC_ALL=C sort
  })
}

no_temp_leftovers() {
  local left
  left="$(cd "${CASE_TMP}" && find . -type f -print)"
  assert_eq "${left}" "" "files left behind in TMPDIR"
}

pid_alive() {
  [[ "$1" =~ ^[1-9][0-9]*$ ]] || return 1
  kill -0 "$1" 2>/dev/null || return 1
  local st
  st="$(ps -o stat= -p "$1" 2>/dev/null)" || return 1
  [[ -n "${st}" && "${st}" != *Z* ]]
}

# Common fixture: a gitignored .env that exists in the main checkout and must
# NOT be copied when a later entry is refused.
seed_env() { printf 'API_KEY=%s\n' "${SENTINEL}" > "${MAIN}/.env"; }

# --- copy_file_and_directory_byte_identical (AC1) --------------------------
new_case copy_file_and_directory_byte_identical
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache/sub"
printf 'alpha\n' > "${MAIN}/cache/a.txt"
printf 'beta\000binary\n' > "${MAIN}/cache/sub/b.bin"
run_bs "${WT}"
expect_status done
cmp -s "${MAIN}/.env" "${WT}/.env" && pass || fail ".env not byte-identical"
cmp -s "${MAIN}/cache/a.txt" "${WT}/cache/a.txt" && pass || fail "cache/a.txt not byte-identical"
cmp -s "${MAIN}/cache/sub/b.bin" "${WT}/cache/sub/b.bin" && pass || fail "cache/sub/b.bin not byte-identical"
assert_absent "${WT}/cache/cache" "directory copy must not nest"
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "output must never carry file contents"
no_temp_leftovers

# --- unset_without_config (AC3) ---------------------------------------------
new_case unset_without_config
make_fixture '.env' ''
seed_env
before="$(listing "${WT}")"
run_bs "${WT}"
expect_status unset
assert_eq "$(listing "${WT}")" "${before}" "worktree listing"
no_temp_leftovers

# --- unset_without_key (AC3) ------------------------------------------------
new_case unset_without_key
make_fixture '.env' '{"gateCommand":"true"}'
seed_env
before="$(listing "${WT}")"
run_bs "${WT}"
expect_status unset
assert_eq "$(listing "${WT}")" "${before}" "worktree listing"
no_temp_leftovers

# --- unset_with_null_key ------------------------------------------------------
new_case unset_with_null_key
make_fixture '.env' '{"worktreeBootstrap":null}'
seed_env
before="$(listing "${WT}")"
run_bs "${WT}"
expect_status unset
assert_absent "${WT}/.env" "null key copies nothing"
assert_eq "$(listing "${WT}")" "${before}" "worktree listing"
no_temp_leftovers

# --- refusal cases: each lists a valid .env first ---------------------------
# refuse_lexical <case> <entry> <reason>
refuse_lexical() {
  new_case "$1"
  make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env",$e]}}' --arg e "$2")"
  seed_env
  run_bs "${WT}"
  expect_refused "$3" "$2"
  assert_absent "${WT}/.env" "earlier valid entry must not be copied"
}
refuse_lexical refuse_absolute_entry '/etc/passwd' 'absolute path'
refuse_lexical refuse_dotdot_segment 'sub/../.env' 'path with a dot segment'
refuse_lexical refuse_dot_segment './.env' 'path with a dot segment'
refuse_lexical refuse_empty_segment 'sub//.env' 'path with an empty segment'
refuse_lexical refuse_git_segment '.git/config' 'path under .git'
refuse_lexical refuse_git_segment_case_insensitive 'sub/.GIT/config' 'path under .git'
refuse_lexical refuse_worktrees_segment '.worktrees/fx/.env' 'path under .worktrees'
refuse_lexical refuse_colon_pathspec ':.env' 'path starting with a colon'

# --- git_prefixed_names_not_refused (segment match, not string prefix) -----
new_case git_prefixed_names_not_refused
make_fixture 'secrets.env' "$(cfg '{worktreeBootstrap:{copy:[".github/secrets.env"]}}')"
mkdir -p "${MAIN}/.github"
printf 'x\n' > "${MAIN}/.github/secrets.env"
run_bs "${WT}"
expect_status done
assert_present "${WT}/.github/secrets.env" ".github/ entry copied"

# --- refuse_escaping_symlink_entry (AC4) ------------------------------------
new_case refuse_escaping_symlink_entry
make_fixture $'.env\n.env.link' "$(cfg '{worktreeBootstrap:{copy:[".env",".env.link"]}}')"
seed_env
ln -s "${OUTSIDE}/secret" "${MAIN}/.env.link"
run_bs "${WT}"
expect_refused 'symlink resolving outside the main checkout' '.env.link'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"
assert_absent "${WT}/.env.link" "escaping link must not be copied"
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "refusal must not print link target contents"

# --- refuse_source_ancestor_symlink -----------------------------------------
new_case refuse_source_ancestor_symlink
make_fixture $'.env\nlinkdir' "$(cfg '{worktreeBootstrap:{copy:[".env","linkdir/secret"]}}')"
seed_env
ln -s "${OUTSIDE}" "${MAIN}/linkdir"
run_bs "${WT}"
expect_refused 'symlink resolving outside the main checkout' 'linkdir/secret'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"
assert_absent "${WT}/linkdir" "nothing created for the escaping ancestor"

# --- refuse_nested_escaping_symlink (AC5) -----------------------------------
new_case refuse_nested_escaping_symlink
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache/deep"
printf 'ok\n' > "${MAIN}/cache/ok.txt"
ln -s "${OUTSIDE}/secret" "${MAIN}/cache/deep/evil"
run_bs "${WT}"
expect_refused 'symlink resolving outside the main checkout' 'cache'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"
assert_absent "${WT}/cache" "nothing of the refused directory copied"

# --- refuse_dotdot_after_symlinked_component -------------------------------
# cache/B -> A/../escape with cache/A -> ..: a lexical resolver lands on the
# in-checkout decoy cache/escape; the physical path is outside the checkout.
new_case refuse_dotdot_after_symlinked_component
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache"
printf 'decoy\n' > "${MAIN}/cache/escape"
printf 'outside\n' > "${CASE_DIR}/escape"
ln -s .. "${MAIN}/cache/A"
ln -s A/../escape "${MAIN}/cache/B"
run_bs "${WT}"
expect_refused 'symlink resolving outside the main checkout' 'cache'
assert_absent "${WT}/cache" "nothing of the refused directory copied"

# --- refuse_dangling_nested_symlink -----------------------------------------
new_case refuse_dangling_nested_symlink
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache"
ln -s "${OUTSIDE}/does-not-exist" "${MAIN}/cache/dangling"
run_bs "${WT}"
expect_refused 'symlink that does not resolve' 'cache'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"

# --- refuse_not_gitignored (AC6) ---------------------------------------------
new_case refuse_not_gitignored
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env","notes.txt"]}}')"
seed_env
printf '%s\n' "${SENTINEL}" > "${MAIN}/notes.txt"
run_bs "${WT}"
expect_refused 'path that is not gitignored' 'notes.txt'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"
assert_absent "${WT}/notes.txt" "non-ignored path must not be copied"
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "refusal must not print file contents"

# --- refuse_tracked_file_matching_ignore_rule -------------------------------
new_case refuse_tracked_file_matching_ignore_rule
make_fixture $'.env\n*.local' "$(cfg '{worktreeBootstrap:{copy:[".env","tracked.local"]}}')"
# Tracked in the worktree's own index (the index decides, not the main
# checkout's), while the main checkout holds an ignored copy.
printf 'tracked\n' > "${WT}/tracked.local"
git -C "${WT}" add -f tracked.local && git -C "${WT}" commit -q -m tracked || fail "commit tracked.local"
printf 'main copy\n' > "${MAIN}/tracked.local"
seed_env
run_bs "${WT}"
expect_refused 'path that is not gitignored' 'tracked.local'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"

# --- refuse_max_files (AC7) ---------------------------------------------------
new_case refuse_max_files
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"],maxFiles:3}}')"
seed_env
mkdir -p "${MAIN}/cache"
for i in 1 2 3; do printf '%s\n' "${i}" > "${MAIN}/cache/f${i}"; done
run_bs "${WT}"
expect_status refused
assert_contains "${ERR}" "maxFiles" "names the exceeded cap"
assert_contains "${ERR}" "4 files" "names the measured file count"
assert_absent "${WT}/.env" "nothing copied over the file cap"
assert_absent "${WT}/cache" "nothing copied over the file cap"

# --- refuse_max_bytes (AC7) ---------------------------------------------------
new_case refuse_max_bytes
make_fixture $'.env\nbig.bin' "$(cfg '{worktreeBootstrap:{copy:[".env","big.bin"],maxBytes:100}}')"
printf '0123456789' > "${MAIN}/.env"
awk 'BEGIN { for (i = 0; i < 200; i++) printf "x" }' > "${MAIN}/big.bin"
run_bs "${WT}"
expect_status refused
assert_contains "${ERR}" "maxBytes" "names the exceeded cap"
assert_contains "${ERR}" "210 bytes" "names the measured byte total"
assert_absent "${WT}/.env" "nothing copied over the byte cap"
assert_absent "${WT}/big.bin" "nothing copied over the byte cap"

# --- refuse_max_files_default (AC7: maxFiles absent -> 1000) ----------------
new_case refuse_max_files_default
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache"
i=1
while [[ "${i}" -le 1000 ]]; do printf '%s\n' "${i}" > "${MAIN}/cache/f${i}"; i=$((i + 1)); done
run_bs "${WT}"
expect_status refused
assert_contains "${ERR}" "maxFiles" "names the exceeded cap"
assert_contains "${ERR}" "1001 files exceed the limit of 1000" "measured count (.env + 1000 cache files) one over the default"
assert_absent "${WT}/.env" "nothing copied over the default file cap"
assert_absent "${WT}/cache" "nothing copied over the default file cap"

# --- refuse_max_bytes_default (AC7: maxBytes absent -> 104857600) -----------
# One sparse 104857601-byte file (negligible disk use) plus a 10-byte .env.
new_case refuse_max_bytes_default
make_fixture $'.env\nbig.bin' "$(cfg '{worktreeBootstrap:{copy:[".env","big.bin"]}}')"
printf '0123456789' > "${MAIN}/.env"
dd if=/dev/null of="${MAIN}/big.bin" bs=1 seek=104857601 2>/dev/null || fail "cannot create the sparse fixture"
assert_eq "$(wc -c < "${MAIN}/big.bin" | tr -d ' ')" "104857601" "fixture size just over the default byte cap"
run_bs "${WT}"
expect_status refused
assert_contains "${ERR}" "maxBytes" "names the exceeded cap"
assert_contains "${ERR}" "104857611 bytes exceed the limit of 104857600" "measured total against the default"
assert_absent "${WT}/.env" "nothing copied over the default byte cap"
assert_absent "${WT}/big.bin" "nothing copied over the default byte cap"
rm -f "${MAIN}/big.bin"

# --- caps_ignore_missing_and_existing_entries --------------------------------
new_case caps_ignore_missing_and_existing_entries
make_fixture $'.env\nbig.bin\ngone.env' "$(cfg '{worktreeBootstrap:{copy:[".env","big.bin","gone.env"],maxFiles:1,maxBytes:50}}')"
seed_env
awk 'BEGIN { for (i = 0; i < 200; i++) printf "x" }' > "${MAIN}/big.bin"
printf 'already\n' > "${WT}/big.bin"
run_bs "${WT}"
expect_status done
assert_present "${WT}/.env" ".env copied within caps"
assert_eq "$(cat "${WT}/big.bin")" "already" "existing destination kept"

# --- skip_missing_source_one_line (AC8) -------------------------------------
new_case skip_missing_source_one_line
make_fixture $'.env\nmissing.env' "$(cfg '{worktreeBootstrap:{copy:["missing.env",".env"]}}')"
seed_env
run_bs "${WT}"
expect_status done
count="$(printf '%s\n%s\n' "${OUT}" "${ERR}" | grep -c 'missing.env')"
assert_eq "${count}" "1" "lines mentioning the missing entry"
assert_contains "${OUT}${ERR}" "bootstrap-worktree.sh: skipping missing source: missing.env" "skip notice"
assert_present "${WT}/.env" "remaining entries still copied"

# --- setup_runs_at_worktree_root (AC9) --------------------------------------
new_case setup_runs_at_worktree_root
pwd_out="${CASE_DIR}/pwd.out"
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:$c,setupTimeoutSeconds:7391}}' \
  --arg c "pwd -P > '${pwd_out}'; cat .env >/dev/null")"
seed_env
run_bs "${WT}"
expect_status done
wt_real="$(cd "${WT}" && pwd -P)"
assert_eq "$(cat "${pwd_out}" 2>/dev/null)" "${wt_real}" "setup working directory"
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "success path must not print file contents"
assert_not_contains "${OUT}" "BOOTSTRAP_LOG=" "no log line on success"
no_temp_leftovers
procs="$(ps -A -o stat= -o args=)" || fail "ps snapshot failed"
leaked="$(printf '%s\n' "${procs}" | grep -v '^ *Z' | grep -c 'sleep 7391$')"
assert_eq "${leaked}" "0" "watchdog sleep processes left after a successful setup"

# --- setup_failure_prints_tail_log_and_status (AC10, default 120 lines) -----
new_case setup_failure_prints_tail_log_and_status
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:"i=1; while [ $i -le 130 ]; do echo out-line-$i; i=$((i+1)); done; exit 3"}}')"
seed_env
run_bs "${WT}"
expect_status setup-failed
assert_contains "${OUT}" "out-line-130" "tail includes the last line"
assert_contains "${OUT}" "out-line-11"$'\n' "tail includes the 120th-from-last line"
assert_not_contains "${OUT}" "out-line-10"$'\n' "tail stops at 120 lines"
assert_contains "${OUT}" "output truncated: showing the last 120 of 130 lines" "truncation notice"
log_path="${PREV#BOOTSTRAP_LOG=}"
assert_eq "${PREV%%=*}=" "BOOTSTRAP_LOG=" "line before the status names the log"
case "${log_path}" in /*) pass ;; *) fail "BOOTSTRAP_LOG is not absolute: ${log_path}" ;; esac
if grep -qx 'out-line-1' "${log_path}" 2>/dev/null; then pass; else fail "log lacks the full output"; fi
assert_present "${WT}/.env" "copy happened before setup"
# The log is minted run-scoped under the hardened ${TMPDIR}/cenci base, never
# at a fixed path: it sits in a bootstrap-<random> directory of this case's
# private TMPDIR, and a second failing run gets a different one.
log_dir="$(dirname "${log_path}")"
assert_eq "$(dirname "${log_dir}")" "${CASE_TMP}/cenci" "BOOTSTRAP_LOG directory sits in the hardened base"
case "$(basename "${log_dir}")" in
  bootstrap-?*) pass ;;
  *) fail "BOOTSTRAP_LOG directory is not bootstrap-<random>: ${log_dir}" ;;
esac
first_log_path="${log_path}"
run_bs "${WT}"
expect_status setup-failed
second_log_path="${PREV#BOOTSTRAP_LOG=}"
assert_eq "$(dirname "$(dirname "${second_log_path}")")" "${CASE_TMP}/cenci" "second BOOTSTRAP_LOG directory sits in the hardened base"
if [[ "${second_log_path}" != "${first_log_path}" ]]; then pass; else fail "BOOTSTRAP_LOG is a fixed path: ${first_log_path} reused by a second run"; fi

# --- setup_failure_honours_gate_output_lines --------------------------------
new_case setup_failure_honours_gate_output_lines
make_fixture '.env' "$(cfg '{cenci:{gateOutputLines:2},worktreeBootstrap:{copy:[],setupCommand:"for n in one two three four five; do echo word-$n; done; exit 1"}}')"
run_bs "${WT}"
expect_status setup-failed
assert_contains "${OUT}" "word-four" "tail line 1"
assert_contains "${OUT}" "word-five" "tail line 2"
assert_not_contains "${OUT}" "word-three" "beyond gateOutputLines"
assert_contains "${OUT}" "output truncated: showing the last 2 of 5 lines" "truncation notice"
assert_eq "${PREV%%=*}=" "BOOTSTRAP_LOG=" "line before the status names the log"

# --- setup_timeout_kills_process_tree (AC11) ---------------------------------
new_case setup_timeout_kills_process_tree
pid_file="${CASE_DIR}/child.pid"
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[],setupCommand:$c,setupTimeoutSeconds:1}}' \
  --arg c "sleep 300 & echo \$! > '${pid_file}'; wait")"
started=$(date +%s)
run_bs "${WT}"
elapsed=$(( $(date +%s) - started ))
expect_status setup-failed
assert_contains "${OUT}${ERR}" "bootstrap-worktree.sh: setup command timed out after 1s" "timeout notice"
assert_eq "${PREV%%=*}=" "BOOTSTRAP_LOG=" "line before the status names the log"
if [[ "${elapsed}" -lt 30 ]]; then pass; else fail "timeout took ${elapsed}s"; fi
child_pid="$(cat "${pid_file}" 2>/dev/null)"
if [[ "${child_pid}" =~ ^[1-9][0-9]*$ ]]; then
  pass
  if pid_alive "${child_pid}"; then
    fail "child sleep ${child_pid} survived the timeout"
    kill -KILL "${child_pid}" 2>/dev/null
  else
    pass
  fi
else
  fail "setup command never recorded its child pid"
fi

# --- setup_timeout_default_is_600 (AC11: setupTimeoutSeconds absent -> 600) --
# The watchdog is a child subshell of the script running `sleep <timeout>`.
# The setup command (a helper script, given the script's pid as $PPID) looks
# for that sleep among the script's grandchildren, so an unrelated `sleep 600`
# elsewhere on the host cannot satisfy the check.
new_case setup_timeout_default_is_600
seen_out="${CASE_DIR}/watchdog.seen"
probe="${CASE_DIR}/probe.sh"
cat > "${probe}" <<'PROBE'
#!/bin/sh
# probe.sh <script-pid> <out-file>: record when a `sleep 600` whose parent is a
# direct child of <script-pid> exists; poll briefly so the watchdog can start.
i=0
while [ "${i}" -lt 20 ]; do
  if ps -A -o pid= -o ppid= -o args= | awk -v me="$1" '
      { pid = $1; par[pid] = $2; $1 = ""; $2 = ""; sub(/^ +/, ""); args[pid] = $0 }
      END {
        for (p in par) if (par[p] == me) kid[p] = 1
        for (p in par) if ((par[p] in kid) && args[p] == "sleep 600") found = 1
        exit !found
      }'; then
    echo found > "$2"
    exit 0
  fi
  i=$((i + 1))
  sleep 1
done
exit 0
PROBE
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[],setupCommand:$c}}' \
  --arg c "sh '${probe}' \"\$PPID\" '${seen_out}'")"
run_bs "${WT}"
expect_status done
assert_eq "$(cat "${seen_out}" 2>/dev/null)" "found" "watchdog sleeps for the 600s default"
no_temp_leftovers

# --- existing_destination_preserved (AC12 script side) ----------------------
new_case existing_destination_preserved
make_fixture $'.env\nconf/' "$(cfg '{worktreeBootstrap:{copy:[".env","conf"]}}')"
seed_env
mkdir -p "${MAIN}/conf" "${WT}/conf"
printf 'main\n' > "${MAIN}/conf/a.json"
printf 'main-b\n' > "${MAIN}/conf/b.json"
printf 'edited-by-crashed-run\n' > "${WT}/.env"
printf 'kept\n' > "${WT}/conf/a.json"
touch -t 202001010000 "${WT}/.env" "${CASE_DIR}/ref"
run_bs "${WT}"
expect_status done
assert_eq "$(cat "${WT}/.env")" "edited-by-crashed-run" "existing file content"
assert_eq "$(find "${WT}/.env" -newer "${CASE_DIR}/ref")" "" "existing file not newer than its old mtime"
assert_eq "$(find "${CASE_DIR}/ref" -newer "${WT}/.env")" "" "existing file not older than its old mtime"
assert_absent "${WT}/conf/b.json" "an existing destination entry is skipped as a whole"
assert_absent "${WT}/conf/conf" "existing directory not nested into"

# --- copy_failure_leaves_no_partial_destination -----------------------------
# A stub cp writes part of the destination then fails. The half-copy must not
# survive under the destination name, or a re-run would report it "present".
new_case copy_failure_leaves_no_partial_destination
make_fixture 'cache/' "$(cfg '{worktreeBootstrap:{copy:["cache"]}}')"
mkdir -p "${MAIN}/cache"
printf 'one\n' > "${MAIN}/cache/a.txt"
printf 'two\n' > "${MAIN}/cache/b.txt"
tool_bin_without ""
rm -f "${BS_PATH}/cp"
printf '#!/bin/sh\necho "$3" > "%s/cp-dest"\nmkdir -p "$3" && echo partial > "$3/a.txt"\nexit 1\n' "${CASE_DIR}" > "${BS_PATH}/cp"
chmod +x "${BS_PATH}/cp"
run_bs "${WT}"
expect_could_not_run
assert_contains "${ERR}" "failed to copy: cache" "stderr names the entry"
cp_dest="$(cat "${CASE_DIR}/cp-dest" 2>/dev/null)"
if [[ "${cp_dest}" =~ \.bootstrap-tmp\.[0-9]+$ && "${cp_dest}" != "${WT}/cache" ]]; then pass; else fail "stub cp did not receive a temp destination: [${cp_dest}]"; fi
assert_absent "${WT}/cache" "no half-copied destination"
assert_eq "$(find "${WT}" -maxdepth 1 -name '*.bootstrap-tmp.*')" "" "temp copy removed"
tool_bin_without ""
run_bs "${WT}"
expect_status done
cmp -s "${MAIN}/cache/a.txt" "${WT}/cache/a.txt" && pass || fail "re-run: cache/a.txt not byte-identical"
cmp -s "${MAIN}/cache/b.txt" "${WT}/cache/b.txt" && pass || fail "re-run: cache/b.txt not byte-identical"
assert_eq "$(find "${WT}" -maxdepth 1 -name '*.bootstrap-tmp.*')" "" "no temp copy after success"
rm -rf "${CASE_DIR}/bin"

# --- stale_temp_siblings_removed ----------------------------------------------
# A hard-killed run skips its trap and leaves an unignored copy beside the
# destination; the next run must delete it rather than let `git add -A` sweep it in.
new_case stale_temp_siblings_removed
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache"]}}')"
seed_env
mkdir -p "${MAIN}/cache" "${WT}/cache.bootstrap-tmp.99999"
printf 'one\n' > "${MAIN}/cache/a.txt"
printf '%s\n' "${SENTINEL}" > "${WT}/.env.bootstrap-tmp.99999"
printf '%s\n' "${SENTINEL}" > "${WT}/cache.bootstrap-tmp.99999/a.txt"
run_bs "${WT}"
expect_status done
assert_eq "$(find "${WT}" -maxdepth 1 -name '*.bootstrap-tmp.*')" "" "stale temp siblings removed"
cmp -s "${MAIN}/.env" "${WT}/.env" && pass || fail ".env not byte-identical"
cmp -s "${MAIN}/cache/a.txt" "${WT}/cache/a.txt" && pass || fail "cache/a.txt not byte-identical"
assert_absent "${WT}/cache/cache" "directory copy must not nest"

# --- setup_timeout_wins_when_command_exits_zero_on_term -----------------------
new_case setup_timeout_wins_when_command_exits_zero_on_term
term_marker="${CASE_DIR}/term-trap-ran"
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[],setupCommand:$c,setupTimeoutSeconds:1}}' \
  --arg c "trap 'touch \"${term_marker}\"; exit 0' TERM; sleep 1000; exit 0")"
run_bs "${WT}"
expect_status setup-failed
assert_contains "${OUT}" "bootstrap-worktree.sh: setup command timed out after 1s" "timeout line despite exit 0"
assert_present "${term_marker}" "the TERM trap ran and exited 0"

# --- skip_setup_copies_without_setup (AC13 script side) ---------------------
new_case skip_setup_copies_without_setup
marker="${CASE_DIR}/setup-ran"
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:$c}}' --arg c "touch '${marker}'")"
seed_env
run_bs "${WT}" --skip-setup
expect_status done
assert_present "${WT}/.env" "copy still happens with --skip-setup"
assert_absent "${marker}" "setup must not run with --skip-setup"

# --- malformed_copy (edge) ----------------------------------------------------
for bad in '"x"' '5' '""' 'null' '[""]' '[null]' '[".env",3]' '{}'; do
  new_case "malformed_copy ${bad}"
  make_fixture '.env' "{\"worktreeBootstrap\":{\"copy\":${bad}}}"
  seed_env
  run_bs "${WT}"
  expect_could_not_run
  assert_contains "${ERR}" "worktreeBootstrap.copy" "names the field"
  assert_absent "${WT}/.env" "nothing copied"
done

# --- malformed_numeric_fields (edge) ----------------------------------------
for field in setupTimeoutSeconds maxFiles maxBytes; do
  for bad in '0' '-1' '1.5' '"10"' 'null' 'true'; do
    new_case "malformed_numeric ${field}=${bad}"
    make_fixture '.env' "{\"worktreeBootstrap\":{\"copy\":[\".env\"],\"${field}\":${bad}}}"
    seed_env
    run_bs "${WT}"
    expect_could_not_run
    assert_contains "${ERR}" "worktreeBootstrap.${field}" "names the field"
    assert_absent "${WT}/.env" "nothing copied"
  done
done

# --- malformed_setup_command_and_key ------------------------------------------
new_case malformed_setup_command
make_fixture '.env' '{"worktreeBootstrap":{"copy":[],"setupCommand":5}}'
run_bs "${WT}"
expect_could_not_run
assert_contains "${ERR}" "worktreeBootstrap.setupCommand" "names the field"

new_case malformed_key_not_object
make_fixture '.env' '{"worktreeBootstrap":[".env"]}'
seed_env
run_bs "${WT}"
expect_could_not_run
assert_contains "${ERR}" "worktreeBootstrap" "names the key"
assert_absent "${WT}/.env" "nothing copied"

new_case malformed_config_json
make_fixture '.env' '{ not json'
run_bs "${WT}"
expect_could_not_run

# --- control_character_refused (edge) ---------------------------------------
new_case control_character_refused
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env","bad\nname"]}}')"
seed_env
run_bs "${WT}"
expect_refused 'path with a control character' '"bad\nname"'
assert_absent "${WT}/.env" "nothing copied"

# refuse_control <case> <entry with a raw control character> <expected JSON-escaped form>
# The refusal prints the entry JSON-escaped, never with the raw character.
refuse_control() {
  new_case "$1"
  make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env",$e]}}' --arg e "$2")"
  seed_env
  run_bs "${WT}"
  expect_refused 'path with a control character' "$3"
  assert_absent "${WT}/.env" "earlier valid entry must not be copied"
  local ctl="${2#bad}"
  ctl="${ctl%name}"
  assert_eq "${#ctl}" "1" "fixture holds exactly one control character"
  assert_not_contains "${OUT}${ERR}" "${ctl}" "raw control character must not be printed"
}
refuse_control control_character_tab_refused $'bad\tname' '"bad\tname"'
refuse_control control_character_escape_refused $'bad\033name' '"bad\u001bname"'
refuse_control control_character_delete_refused $'bad\177name' '"bad\u007fname"'

# --- trailing_slash_normalized (edge) ---------------------------------------
new_case trailing_slash_normalized
make_fixture 'config/' "$(cfg '{worktreeBootstrap:{copy:["config/","config"]}}')"
mkdir -p "${MAIN}/config"
printf '{}\n' > "${MAIN}/config/local.json"
run_bs "${WT}"
expect_status done
assert_present "${WT}/config/local.json" "config/ copied"
assert_absent "${WT}/config/config" "duplicate entry did not nest"
# Deduplicated: one copy, and the second spelling is not even counted as
# "already present" (a missed dedup would copy once and then skip once).
assert_contains "${OUT}" "copied 1 entries (1 files, 3 bytes); 0 already present, 0 missing in the main checkout" "slash and slashless spellings deduplicated"

# --- trailing_slash_normalized_reversed (edge: dedup is order independent) ---
new_case trailing_slash_normalized_reversed
make_fixture 'config/' "$(cfg '{worktreeBootstrap:{copy:["config","config/"]}}')"
mkdir -p "${MAIN}/config"
printf '{}\n' > "${MAIN}/config/local.json"
run_bs "${WT}"
expect_status done
assert_present "${WT}/config/local.json" "config copied"
assert_absent "${WT}/config/config" "duplicate entry did not nest"
assert_contains "${OUT}" "copied 1 entries (1 files, 3 bytes); 0 already present, 0 missing in the main checkout" "slashless and slash spellings deduplicated"

# --- trailing_slash_alone_is_the_same_path (edge) ---------------------------
# `config/` listed ALONE must resolve to the real directory: copied, not
# skipped as a missing source.
new_case trailing_slash_alone_is_the_same_path
make_fixture 'config/' "$(cfg '{worktreeBootstrap:{copy:["config/"]}}')"
mkdir -p "${MAIN}/config/sub"
printf '{}\n' > "${MAIN}/config/local.json"
printf 'nested\000bytes\n' > "${MAIN}/config/sub/n.bin"
run_bs "${WT}"
expect_status done
assert_not_contains "${OUT}${ERR}" "skipping missing source" "trailing slash must not read as a missing source"
cmp -s "${MAIN}/config/local.json" "${WT}/config/local.json" && pass || fail "config/local.json not byte-identical"
cmp -s "${MAIN}/config/sub/n.bin" "${WT}/config/sub/n.bin" && pass || fail "config/sub/n.bin not byte-identical"
assert_absent "${WT}/config/config" "directory copy must not nest"
assert_contains "${OUT}" "copied 1 entries (2 files, 16 bytes); 0 already present, 0 missing in the main checkout" "summary counts one copied entry"
no_temp_leftovers

# --- parents_created_no_extra_file (edge) -----------------------------------
new_case parents_created_no_extra_file
make_fixture '.env.local' "$(cfg '{worktreeBootstrap:{copy:["deep/nested/dir/.env.local"]}}')"
mkdir -p "${MAIN}/deep/nested/dir"
printf 'v\n' > "${MAIN}/deep/nested/dir/.env.local"
before="$(listing "${WT}")"
run_bs "${WT}"
expect_status done
expected="$(printf '%s\n%s\n%s\n%s\n%s\n' "${before}" ./deep ./deep/nested ./deep/nested/dir ./deep/nested/dir/.env.local | LC_ALL=C sort)"
assert_eq "$(listing "${WT}")" "${expected}" "only the entry and its parents are created"

# --- empty_copy_done_no_file (edge) -----------------------------------------
new_case empty_copy_done_no_file
make_fixture '.env' '{"worktreeBootstrap":{"copy":[]}}'
seed_env
before="$(listing "${WT}")"
run_bs "${WT}"
expect_status done
assert_eq "$(listing "${WT}")" "${before}" "worktree listing"
no_temp_leftovers

# --- inside_symlink_copied_as_symlink (edge) --------------------------------
new_case inside_symlink_copied_as_symlink
make_fixture 'cfgdir/' "$(cfg '{worktreeBootstrap:{copy:["cfgdir"]}}')"
mkdir -p "${MAIN}/cfgdir"
printf 'real\n' > "${MAIN}/cfgdir/real.json"
ln -s real.json "${MAIN}/cfgdir/link.json"
ln -s ../README.txt "${MAIN}/cfgdir/up.txt"
run_bs "${WT}"
expect_status done
if [[ -L "${WT}/cfgdir/link.json" ]]; then pass; else fail "inside link not copied as a symlink"; fi
assert_eq "$(readlink "${WT}/cfgdir/link.json")" "real.json" "link target kept verbatim"
if [[ -L "${WT}/cfgdir/up.txt" ]]; then pass; else fail "inside parent-relative link not copied as a symlink"; fi

# --- mode_0600_preserved (edge) ---------------------------------------------
new_case mode_0600_preserved
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
chmod 600 "${MAIN}/.env"
run_bs "${WT}"
expect_status done
mode="$(ls -l "${WT}/.env" | awk '{ print substr($1, 1, 10) }')"
assert_eq "${mode}" "-rw-------" "copied file mode"

# --- projects_key_ignored (edge) ---------------------------------------------
new_case projects_key_ignored
make_fixture '.env' "$(cfg '{projects:[{slug:"a",path:".",worktreeBootstrap:{copy:[".env"]}}]}')"
seed_env
run_bs "${WT}"
expect_status unset
assert_absent "${WT}/.env" "projects[] key must not be read"

# --- main_checkout_not_linked (edge) ----------------------------------------
new_case main_checkout_not_linked
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
# The main checkout's listing covers the linked worktree under .worktrees/ too.
before="$(snapshot "${MAIN}")"
run_bs "${MAIN}"
expect_could_not_run
assert_contains "${ERR}" "bootstrap-worktree.sh: not a linked worktree" "stderr"
assert_eq "$(snapshot "${MAIN}")" "${before}" "main checkout and worktree untouched"
assert_absent "${WT}/.env" "nothing copied into the worktree"
no_temp_leftovers

# --- not_at_worktree_root -----------------------------------------------------
new_case not_at_worktree_root
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
mkdir -p "${WT}/subdir"
mkdir -p "${WT}/subdir/.cenci"
cp "${WT}/.cenci/config.json" "${WT}/subdir/.cenci/config.json"
run_bs "${WT}/subdir"
expect_could_not_run
assert_absent "${WT}/.env" "nothing copied"

# --- sentinel_never_printed (edge) ------------------------------------------
new_case sentinel_never_printed
make_fixture $'.env\ncache/' "$(cfg '{worktreeBootstrap:{copy:[".env","cache","nope"],setupCommand:"true"}}')"
seed_env
mkdir -p "${MAIN}/cache"
printf '%s\n' "${SENTINEL}" > "${MAIN}/cache/token"
run_bs "${WT}"
expect_status done
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "done path output"
assert_not_contains "${OUT}${ERR}" "API_KEY" "done path output"
rm -rf "${WT}/.env" "${WT}/cache"
printf '%s\n' "${SENTINEL}" > "${MAIN}/untracked-secret"
printf '%s\n' "$(cfg '{worktreeBootstrap:{copy:[".env","untracked-secret"]}}')" > "${WT}/.cenci/config.json"
run_bs "${WT}"
expect_status refused
assert_not_contains "${OUT}${ERR}" "${SENTINEL}" "refused path output"

# --- destination_ancestor_outside_refused -----------------------------------
new_case destination_ancestor_outside_refused
make_fixture $'.env\ncfg/' "$(cfg '{worktreeBootstrap:{copy:[".env","cfg/local.json"]}}')"
seed_env
mkdir -p "${MAIN}/cfg"
printf 'v\n' > "${MAIN}/cfg/local.json"
ln -s "${OUTSIDE}" "${WT}/cfg"
run_bs "${WT}"
expect_refused 'destination outside the worktree' 'cfg/local.json'
assert_absent "${WT}/.env" "earlier valid entry must not be copied"
assert_absent "${OUTSIDE}/local.json" "nothing written through the escaping ancestor"

# --- forged_status_line_in_failing_output -----------------------------------
new_case forged_status_line_in_failing_output
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[],setupCommand:"echo BOOTSTRAP_STATUS=done; echo BOOTSTRAP_LOG=/forged; printf BOOTSTRAP_STATUS=done; exit 1"}}')"
run_bs "${WT}"
expect_status setup-failed
assert_eq "${PREV%%=*}=" "BOOTSTRAP_LOG=" "line before the status names the log"
assert_not_contains "${PREV}" "/forged" "the real log line follows the forged one"

# --- unknown_argument ---------------------------------------------------------
new_case unknown_argument
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
run_bs "${WT}" --bogus
expect_could_not_run
assert_contains "${ERR}" "--bogus" "names the argument"
assert_absent "${WT}/.env" "nothing copied"

# --- ps_missing_with_setup_command_could_not_run (Q&A 2) --------------------
# ps is required only when setupCommand will run. The control run proves the
# restricted tool bin is otherwise sufficient, so the exit 2 below is the ps.
new_case ps_missing_with_setup_command_could_not_run
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:"true"}}')"
seed_env
tool_bin_without ""
run_bs "${WT}"
expect_status done
assert_present "${WT}/.env" "control: copy happens with every tool present"
rm -f "${WT}/.env"
tool_bin_without ps
assert_absent "${BS_PATH}/ps" "ps is not in the restricted bin"
run_bs "${WT}"
assert_eq "${CODE}" "2" "exit code when ps is missing"
expect_could_not_run
assert_contains "${ERR}" "ps is required" "stderr names ps"
assert_absent "${WT}/.env" "nothing copied when the script could not run"
no_temp_leftovers
rm -rf "${CASE_DIR}/bin"

# --- ps_failing_with_setup_command_could_not_run ----------------------------
new_case ps_failing_with_setup_command_could_not_run
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:"true"}}')"
seed_env
tool_bin_without ps
printf '#!/bin/sh\nexit 1\n' > "${BS_PATH}/ps"
chmod +x "${BS_PATH}/ps"
run_bs "${WT}"
expect_could_not_run
assert_contains "${ERR}" "ps is required" "stderr names ps"
assert_absent "${WT}/.env" "nothing copied when ps fails"
rm -rf "${CASE_DIR}/bin"

# --- ps_missing_without_setup_command_done (Q&A 2) --------------------------
new_case ps_missing_without_setup_command_done
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
tool_bin_without ps
assert_absent "${BS_PATH}/ps" "ps is not in the restricted bin"
run_bs "${WT}"
expect_status done
assert_not_contains "${ERR}" "ps is required" "ps is not needed without setupCommand"
cmp -s "${MAIN}/.env" "${WT}/.env" && pass || fail ".env not byte-identical"
no_temp_leftovers
rm -rf "${CASE_DIR}/bin"

# --- jq_missing_without_config_unset (Q&A 6: unset precedes the jq check) ---
new_case jq_missing_without_config_unset
make_fixture '.env' ''
seed_env
before="$(listing "${WT}")"
tool_bin_without jq
assert_absent "${BS_PATH}/jq" "jq is not in the restricted bin"
run_bs "${WT}"
expect_status unset
assert_eq "$(listing "${WT}")" "${before}" "no file created"
no_temp_leftovers
rm -rf "${CASE_DIR}/bin"

# --- jq_missing_with_bootstrap_key_could_not_run (Q&A 6) --------------------
new_case jq_missing_with_bootstrap_key_could_not_run
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"]}}')"
seed_env
tool_bin_without ""
run_bs "${WT}"
expect_status done
assert_present "${WT}/.env" "control: copy happens with every tool present"
rm -f "${WT}/.env"
tool_bin_without jq
assert_absent "${BS_PATH}/jq" "jq is not in the restricted bin"
run_bs "${WT}"
assert_eq "${CODE}" "2" "exit code when jq is missing"
expect_could_not_run
assert_contains "${ERR}" "jq is required" "stderr names jq"
assert_absent "${WT}/.env" "nothing copied when the script could not run"
no_temp_leftovers
rm -rf "${CASE_DIR}/bin"

# --- jq_missing_with_config_without_key_could_not_run (Q&A 6 order) ---------
# A config file exists, so the key must be read: jq missing wins over `unset`.
new_case jq_missing_with_config_without_key_could_not_run
make_fixture '.env' '{"gateCommand":"true"}'
seed_env
tool_bin_without jq
run_bs "${WT}"
assert_eq "${CODE}" "2" "exit code when jq is missing"
expect_could_not_run
assert_contains "${ERR}" "jq is required" "stderr names jq"
rm -rf "${CASE_DIR}/bin"

# --- setup_success_output_not_printed (Q&A 10) ------------------------------
new_case setup_success_output_not_printed
make_fixture '.env' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:"echo SETUP_NOISE_MARKER; echo SETUP_NOISE_MARKER >&2"}}')"
seed_env
run_bs "${WT}"
expect_status done
assert_not_contains "${OUT}" "SETUP_NOISE_MARKER" "setup stdout must not be printed on success"
assert_not_contains "${ERR}" "SETUP_NOISE_MARKER" "setup stderr must not be printed on success"
assert_not_contains "${OUT}" "BOOTSTRAP_LOG=" "no log line on success"
assert_contains "${OUT}" "bootstrap-worktree.sh: setup command succeeded" "success line"
assert_contains "${OUT}" "copied 1 entries (1 files," "copy summary"
no_temp_leftovers
# Control: the same noise IS printed when the command fails, so the absence
# above is the success-path rule and not an unreachable marker.
printf '%s\n' "$(cfg '{worktreeBootstrap:{copy:[".env"],setupCommand:"echo SETUP_NOISE_MARKER; echo SETUP_NOISE_MARKER >&2; exit 4"}}')" > "${WT}/.cenci/config.json"
run_bs "${WT}"
expect_status setup-failed
assert_contains "${OUT}" "SETUP_NOISE_MARKER" "control: failing setup output is printed"

# ── Summary ──────────────────────────────────────────────────────────────
echo "bootstrap-worktree.test.sh: passed: ${passes}, failed: ${failures} (shell: ${HOOK_SHELL})"

# The engine's #!/bin/sh resolves to dash on Debian/Ubuntu and to bash on
# macOS/Arch/Fedora; re-run the whole case list under every other available
# shell so neither is left unexercised.
if [[ -z "${HOOK_SHELL_PINNED:-}" ]]; then
  for candidate in bash dash; do
    alt="$(command -v "${candidate}")" || { echo "── skipping ${candidate}: not installed ──"; continue; }
    [[ "${alt}" == "$(command -v sh)" ]] && continue
    echo "── re-running under ${alt} ──"
    HOOK_SHELL_PINNED=1 HOOK_SHELL="${alt}" bash "$0" || exit 1
  done
fi

[[ "${failures}" -eq 0 ]]
