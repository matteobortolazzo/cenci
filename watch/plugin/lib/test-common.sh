# shellcheck shell=bash
# Shared body for the Codex and Claude Code bootstrap gate tests
# (watch/plugin/codex/test.sh, watch/plugin/hooks/test.sh).
#
# Inside a cenci sandbox container (CENCI_SANDBOX=1), cenci controls nothing
# on the host, so spawning a container-local daemon just masks real wiring
# failures (#195, #202). This asserts bootstrap.sh's start_daemon() never
# invokes the `daemon` subcommand when CENCI_SANDBOX=1, and that behavior is
# unchanged (daemon IS invoked) when CENCI_SANDBOX is unset.
#
# Callers must set, before sourcing this file:
#   BOOTSTRAP      - path to the bootstrap.sh under test
#   PLUGIN_JSON    - path to that plugin's real plugin.json (for VERSION)
#   MANIFEST_DIR   - plugin manifest dir name (".codex-plugin"/".claude-plugin")
#   ROOT_VAR_NAME  - env var name bootstrap.sh resolves its root from
#                    ("PLUGIN_ROOT"/"CLAUDE_PLUGIN_ROOT")

if ! command -v jq >/dev/null 2>&1; then
  echo "SKIP - jq not found"
  exit 0
fi
if ! command -v bash >/dev/null 2>&1; then
  echo "SKIP - bash not found"
  exit 0
fi

VERSION="$(jq -r '.version' "$PLUGIN_JSON" 2>/dev/null)"
if [ -z "$VERSION" ] || [ "$VERSION" = "null" ]; then
  echo "SKIP - could not read version from $PLUGIN_JSON"
  exit 0
fi

TMP="$(mktemp -d)" || exit 1
trap 'rm -rf "$TMP"' EXIT

# Never inherit a live plugin's writable data/cache directory into a fixture.
unset PLUGIN_DATA CLAUDE_PLUGIN_DATA
export XDG_CACHE_HOME="$TMP/cache"

# test_bin_dir <root> [version] -- the runtime binary directory bootstrap.sh
# resolves for <root>. Codex keys it by the plugin.json version, so a fixture
# whose plugin.json says another version passes that version (default $VERSION).
test_bin_dir() {
  local version="${2:-$VERSION}"
  if [ "$CLIENT" = codex ]; then
    printf '%s-data/%s/bin\n' "$1" "$version"
  else
    printf '%s/bin\n' "$1"
  fi
}

pass=0
fail=0

# CENCI_TEST_LINK_LOCK_REPEAT=<N> (a positive integer) runs only the AC9 link
# lock case, N times per shell, and CENCI_TEST_LINK_LOCK_LOAD=<K> (default 0)
# runs K busy loops meanwhile. A bad value fails the run before any case.
LK_REPEAT=""
LK_LOAD=0
if [ -n "${CENCI_TEST_LINK_LOCK_REPEAT+set}" ]; then
  LK_REPEAT="$CENCI_TEST_LINK_LOCK_REPEAT"
  LK_LOAD="${CENCI_TEST_LINK_LOCK_LOAD:-0}"
  case "$LK_REPEAT" in
  '' | *[!0-9]* | 0*)
    echo "FAIL - CENCI_TEST_LINK_LOCK_REPEAT must be a positive integer without a leading zero (got '$LK_REPEAT')"
    exit 1
    ;;
  esac
  case "$LK_LOAD" in
  *[!0-9]* | 0?*)
    echo "FAIL - CENCI_TEST_LINK_LOCK_LOAD must be a non-negative integer without a leading zero (got '$LK_LOAD')"
    exit 1
    ;;
  esac
fi

# wait_for_file polls for $1 to become non-empty, up to ~$2 seconds.
wait_for_file() {
  local file="$1" timeout_ds="${2:-20}" waited=0
  while [ ! -s "$file" ] && [ "$waited" -lt "$timeout_ds" ]; do
    sleep 0.1
    waited=$((waited + 1))
  done
}

# run_bootstrap <root> <calls-file> <log-dir> <cenci_sandbox-value-or-empty>
#
# Builds a self-contained plugin ROOT with a stub bin/cenci that records
# every invocation to <calls-file> and exits 0. The stub version marker is
# pre-stamped so install_binary short-circuits without touching the network.
# TMPDIR and HOME are redirected into temp dirs so the run neither writes the
# real bootstrap log nor touches the developer's ~/.local/bin, and
# XDG_STATE_HOME is pinned under the temp HOME so a bootstrap failure record
# (#1239) never reaches the ambient hook-health store. $ROOT_VAR_NAME
# is the root-resolution env var bootstrap.sh itself reads (PLUGIN_ROOT for
# Codex, CLAUDE_PLUGIN_ROOT for Claude Code).
run_bootstrap() {
  local root="$1" calls="$2" logdir="$3" cenci_sandbox="$4"
  local bindir
  bindir="$(test_bin_dir "$root")"

  mkdir -p "$bindir" "$root/$MANIFEST_DIR"
  cp "$PLUGIN_JSON" "$root/$MANIFEST_DIR/plugin.json"

  cat >"$bindir/cenci" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$calls"
exit 0
STUB
  chmod +x "$bindir/cenci"
  printf '%s\n' "$VERSION" >"$bindir/.cenci-version"

  local home
  home="$(mktemp -d)"

  if [ -n "$cenci_sandbox" ]; then
    env "${ROOT_VAR_NAME}=${root}" BIN_DIR= PLUGIN_DATA="$root-data" TMPDIR="$logdir" HOME="$home" XDG_STATE_HOME="$home/state" \
      CENCI_SANDBOX="$cenci_sandbox" bash "$BOOTSTRAP"
  else
    (
      unset CENCI_SANDBOX
      # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
      export TMPDIR="$logdir" HOME="$home" XDG_STATE_HOME="$home/state"
      export "${ROOT_VAR_NAME}=${root}"
      # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
      export PLUGIN_DATA="$root-data"
      # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
      export BIN_DIR="$home/ambient-bin-dir"
      bash "$BOOTSTRAP"
    )
  fi
}

# --- Case 1: CENCI_SANDBOX=1 -> no daemon spawn, log line present ---------
if [ -z "$LK_REPEAT" ]; then
  root_sand="$TMP/root-sand"
  calls_sand="$TMP/calls-sand"
  log_sand="$TMP/log-sand"
  mkdir -p "$log_sand"
  : >"$calls_sand"

  run_bootstrap "$root_sand" "$calls_sand" "$log_sand" "1"

  # Bounded settle: start_daemon backgrounds via nohup, so give a spurious
  # spawn a moment to land before asserting its absence.
  sleep 0.3

  if [ -s "$calls_sand" ]; then
    echo "FAIL - daemon subcommand invoked when CENCI_SANDBOX=1"
    echo "         calls:"
    sed 's/^/           /' "$calls_sand"
    fail=$((fail + 1))
  else
    echo "ok   - daemon subcommand NOT invoked when CENCI_SANDBOX=1"
    pass=$((pass + 1))
  fi

  LOGFILE_SAND="$log_sand/cenci-bootstrap.log"
  if grep -q "not starting a local daemon" "$LOGFILE_SAND" 2>/dev/null; then
    echo "ok   - bootstrap logs the CENCI_SANDBOX skip reason"
    pass=$((pass + 1))
  else
    echo "FAIL - bootstrap did not log a CENCI_SANDBOX skip reason"
    echo "         log contents:"
    sed 's/^/           /' "$LOGFILE_SAND" 2>/dev/null || echo "           (no log file)"
    fail=$((fail + 1))
  fi

  # --- Case 2: CENCI_SANDBOX unset -> daemon IS invoked (unchanged) ---------
  root_normal="$TMP/root-normal"
  calls_normal="$TMP/calls-normal"
  log_normal="$TMP/log-normal"
  mkdir -p "$log_normal"
  : >"$calls_normal"

  run_bootstrap "$root_normal" "$calls_normal" "$log_normal" ""

  wait_for_file "$calls_normal" 20

  if [ -s "$calls_normal" ] && grep -q "daemon" "$calls_normal"; then
    echo "ok   - daemon subcommand invoked when CENCI_SANDBOX is unset (unchanged)"
    pass=$((pass + 1))
  else
    echo "FAIL - daemon subcommand not invoked when CENCI_SANDBOX is unset"
    fail=$((fail + 1))
  fi
fi

# --- Binary fallback resolution (#1152) -------------------------------------
#
# run_bootstrap_nobin builds a plugin ROOT WITHOUT pre-creating bin/cenci and
# WITHOUT stamping .cenci-version (unless the caller pre-seeds bin/ before
# calling), so install_binary() genuinely reaches its download path. A stub
# curl/wget (both exit 1, and each records its own invocation into
# <log-dir>/download-attempts) is prepended ahead of a minimal PATH so the
# download fails offline and reproducibly -- the real "download failed"
# branch, with no network and no new production seam. The plugin-cache
# glob candidates are pointed at a fresh, empty $HOME by construction, and
# the fixed-prefix candidates (/usr/local/bin, /opt/homebrew/bin) are
# pointed at nonexistent test paths via resolve-bin.sh's test-only
# overrides, so a real /usr/local/bin/cenci or ambient plugin cache in the
# dev/CI container can never make a "no candidate" case vacuously pass
# (watch/docs/test-isolation.md). CENCI_SANDBOX=1 is pinned explicitly per
# the same doc's ambient-daemon-socket guidance: none of these cases assert
# daemon-start behavior, so pinning it keeps start_daemon from nohup-ing a
# stub and keeps the ambient value irrelevant either way -- and the
# subshell's own `unset CENCI_SANDBOX` before re-exporting it keeps that
# hygiene consistent with run_bootstrap above. Runs bootstrap.sh under
# <shell> (bash or dash) so this new POSIX code is covered under both
# (flow/docs/shell-scripting-gotchas.md: these #!/bin/sh scripts are only
# ever executed under bash in tests otherwise, while ubuntu-latest's
# /bin/sh is dash).
run_bootstrap_nobin() {
  local shell="$1" root="$2" calls="$3" logdir="$4" candidate_bin="$5"

  mkdir -p "$root/$MANIFEST_DIR"
  cp "$PLUGIN_JSON" "$root/$MANIFEST_DIR/plugin.json"

  local stubdir
  stubdir="$(mktemp -d)"
  cat >"$stubdir/curl" <<STUB
#!/usr/bin/env bash
printf 'curl\n' >> "$logdir/download-attempts"
exit 1
STUB
  cat >"$stubdir/wget" <<STUB
#!/usr/bin/env bash
printf 'wget\n' >> "$logdir/download-attempts"
exit 1
STUB
  chmod +x "$stubdir/curl" "$stubdir/wget"

  local home
  home="$(mktemp -d)"

  (
    unset CENCI_SANDBOX
    # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
    export TMPDIR="$logdir" HOME="$home" XDG_STATE_HOME="$home/state" PATH="$stubdir:/usr/bin:/bin"
    export "${ROOT_VAR_NAME}=${root}"
    # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
    export PLUGIN_DATA="$root-data"
    # shellcheck disable=SC2030,SC2031 # intentionally subshell-scoped
    export BIN_DIR="$home/ambient-bin-dir"
    export CENCI_SANDBOX=1
    export CENCI_RESOLVE_USR_LOCAL_BIN="$TMP/no-such-usr-local-cenci"
    export CENCI_RESOLVE_HOMEBREW_BIN="$TMP/no-such-homebrew-cenci"
    if [ -n "$candidate_bin" ]; then
      export CENCI_BIN="$candidate_bin"
    fi
    "$shell" "$BOOTSTRAP"
  )
}

RESOLVE_BIN_SH="$DIR/../lib/resolve-bin.sh"

# run_resolve <shell> [env assignments...] -- runs resolve_cenci_bin() under
# <shell> (bash/dash) with resolve-bin.sh sourced, printing its stdout
# (empty on failure/non-zero exit). Env assignments are applied via `env` so
# BIN/ROOT/CENCI_BIN/CENCI_RESOLVE_*/HOME/PATH are scoped to this one
# invocation without leaking into the rest of the test process.
run_resolve() {
  local shell="$1"
  shift
  # shellcheck disable=SC2016 # single-quoted: $0 expands in the invoked shell, not here
  env "$@" "$shell" -c '. "$0"; resolve_cenci_bin' "$RESOLVE_BIN_SH" 2>/dev/null
}

for HOOK_SHELL in bash dash; do
  [ -z "$LK_REPEAT" ] || break
  if ! command -v "$HOOK_SHELL" >/dev/null 2>&1; then
    echo "SKIP - $HOOK_SHELL not found; skipping its fallback-resolution cases"
    continue
  fi

  shell_tmp="$TMP/$HOOK_SHELL"
  mkdir -p "$shell_tmp"

  # --- New case: adopts a fallback when the download fails ------------------
  fixture_dir="$shell_tmp/fixture"
  mkdir -p "$fixture_dir"
  fixture_bin="$fixture_dir/cenci"
  cat >"$fixture_bin" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
  chmod +x "$fixture_bin"

  root_adopt="$shell_tmp/root-adopt"
  log_adopt="$shell_tmp/log-adopt"
  mkdir -p "$log_adopt"
  calls_adopt="$shell_tmp/calls-adopt"
  : >"$calls_adopt"

  run_bootstrap_nobin "$HOOK_SHELL" "$root_adopt" "$calls_adopt" "$log_adopt" "$fixture_bin"

  adopted_bin="$(test_bin_dir "$root_adopt")/cenci"
  if [ -x "$adopted_bin" ] && [ ! -L "$adopted_bin" ] && cmp -s "$adopted_bin" "$fixture_bin"; then
    echo "ok   - [$HOOK_SHELL] adopts a fallback binary (real copy, not a symlink) when the download fails"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] did not adopt the fallback binary as a real copy at \$ROOT/bin/cenci"
    fail=$((fail + 1))
  fi

  logfile_adopt="$log_adopt/cenci-bootstrap.log"
  if grep -q "adopted fallback cenci from $fixture_bin" "$logfile_adopt" 2>/dev/null; then
    echo "ok   - [$HOOK_SHELL] log names the adopted fallback's source path"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] log did not name the adopted fallback's source path"
    sed 's/^/           /' "$logfile_adopt" 2>/dev/null || echo "           (no log file)"
    fail=$((fail + 1))
  fi

  # --- New case: a fallback marker never suppresses a later real download --
  root_marker="$shell_tmp/root-marker"
  marker_bin_dir="$(test_bin_dir "$root_marker")"
  mkdir -p "$marker_bin_dir"
  cat >"$marker_bin_dir/cenci" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
  chmod +x "$marker_bin_dir/cenci"
  printf 'fallback:/prior/fixture/cenci\n' >"$marker_bin_dir/.cenci-version"

  log_marker="$shell_tmp/log-marker"
  mkdir -p "$log_marker"
  calls_marker="$shell_tmp/calls-marker"
  : >"$calls_marker"

  run_bootstrap_nobin "$HOOK_SHELL" "$root_marker" "$calls_marker" "$log_marker" ""

  recorder_marker="$log_marker/download-attempts"
  if [ -s "$recorder_marker" ]; then
    echo "ok   - [$HOOK_SHELL] a fallback: marker does not suppress a later real download attempt"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] install_binary's already-installed short-circuit latched onto a fallback: marker"
    fail=$((fail + 1))
  fi

  logfile_marker="$log_marker/cenci-bootstrap.log"
  if grep -q "download failed" "$logfile_marker" 2>/dev/null; then
    echo "ok   - [$HOOK_SHELL] log still records the real download failure after a fallback: marker"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] log did not record a download failure after a fallback: marker"
    fail=$((fail + 1))
  fi

  # --- New case: no candidate anywhere -> still exits 0, and says why -------
  root_none="$shell_tmp/root-none"
  log_none="$shell_tmp/log-none"
  mkdir -p "$log_none"
  calls_none="$shell_tmp/calls-none"
  : >"$calls_none"

  run_bootstrap_nobin "$HOOK_SHELL" "$root_none" "$calls_none" "$log_none" ""
  rc_none=$?

  if [ "$rc_none" -eq 0 ]; then
    echo "ok   - [$HOOK_SHELL] bootstrap exits 0 when no cenci binary can be resolved anywhere"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] bootstrap exited $rc_none when no cenci binary could be resolved"
    fail=$((fail + 1))
  fi

  if [ ! -e "$(test_bin_dir "$root_none")/cenci" ]; then
    echo "ok   - [$HOOK_SHELL] no \$ROOT/bin/cenci is created when nothing resolves"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] \$ROOT/bin/cenci unexpectedly exists when nothing should have resolved"
    fail=$((fail + 1))
  fi

  logfile_none="$log_none/cenci-bootstrap.log"
  if grep -q "no cenci binary available" "$logfile_none" 2>/dev/null; then
    echo "ok   - [$HOOK_SHELL] log names the no-candidate-found reason (silent otherwise, per #1152)"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] log did not name the no-candidate-found reason"
    fail=$((fail + 1))
  fi

  # --- Isolation: a terminal bootstrap failure never reaches the ambient store -
  #
  # run_bootstrap_nobin must pin XDG_STATE_HOME itself (#1239): with no binary
  # anywhere the run writes a bootstrap-failure hook-health record, which would
  # otherwise land in whatever store the developer's environment points at
  # (watch/docs/test-isolation.md).
  ambient_state="$shell_tmp/ambient-state"
  mkdir -p "$ambient_state"
  root_iso="$shell_tmp/root-iso"
  log_iso="$shell_tmp/log-iso"
  mkdir -p "$log_iso"
  (
    # shellcheck disable=SC2031 # intentionally subshell-scoped
    export XDG_STATE_HOME="$ambient_state"
    run_bootstrap_nobin "$HOOK_SHELL" "$root_iso" "$shell_tmp/calls-iso" "$log_iso" ""
  )
  if grep -q "no cenci binary available" "$log_iso/cenci-bootstrap.log" 2>/dev/null &&
    [ -z "$(ls -A "$ambient_state")" ]; then
    echo "ok   - [$HOOK_SHELL] a terminal bootstrap failure leaves an ambient XDG_STATE_HOME untouched"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] a terminal bootstrap failure wrote into the ambient XDG_STATE_HOME (or never ran)"
    find "$ambient_state" -mindepth 1 2>/dev/null | sed 's/^/           /'
    fail=$((fail + 1))
  fi

  # --- New case: self-adoption guard ----------------------------------------
  #
  # Exercises resolve_cenci_bin() directly (not the full bootstrap flow):
  # the guard must reject a candidate that resolves -- directly, or through
  # a live symlink chain -- back to $BIN or anywhere under $ROOT/, and fall
  # through to the next usable, non-self candidate instead.
  guard_root="$shell_tmp/guard-root"
  mkdir -p "$guard_root/bin"
  guard_bin="$guard_root/bin/cenci"
  cat >"$guard_bin" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
  chmod +x "$guard_bin"

  outside_dir="$shell_tmp/guard-outside"
  mkdir -p "$outside_dir"
  outside_bin="$outside_dir/cenci"
  cp "$guard_bin" "$outside_bin"
  chmod +x "$outside_bin"

  under_root_bin="$guard_root/vendor/cenci"
  mkdir -p "$(dirname "$under_root_bin")"
  cp "$guard_bin" "$under_root_bin"
  chmod +x "$under_root_bin"

  symlink_dir="$shell_tmp/guard-symlink"
  mkdir -p "$symlink_dir"
  symlink_to_bin="$symlink_dir/cenci"
  ln -s "$guard_bin" "$symlink_to_bin"

  isolated_home="$(mktemp -d)"
  no_candidate_usr_local="$shell_tmp/no-usr-local-cenci"
  no_candidate_homebrew="$shell_tmp/no-homebrew-cenci"

  result_exact="$(run_resolve "$HOOK_SHELL" \
    BIN="$guard_bin" ROOT="$guard_root" CENCI_BIN="$guard_bin" \
    HOME="$isolated_home" PATH="/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$no_candidate_usr_local" \
    CENCI_RESOLVE_HOMEBREW_BIN="$no_candidate_homebrew")"
  if [ -z "$result_exact" ]; then
    echo "ok   - [$HOOK_SHELL] self-adoption guard rejects a candidate exactly equal to \$BIN"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] self-adoption guard did not reject a candidate exactly equal to \$BIN (got: $result_exact)"
    fail=$((fail + 1))
  fi

  result_symlink="$(run_resolve "$HOOK_SHELL" \
    BIN="$guard_bin" ROOT="$guard_root" CENCI_BIN="$symlink_to_bin" \
    HOME="$isolated_home" PATH="/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$no_candidate_usr_local" \
    CENCI_RESOLVE_HOMEBREW_BIN="$no_candidate_homebrew")"
  if [ -z "$result_symlink" ]; then
    echo "ok   - [$HOOK_SHELL] self-adoption guard rejects a live symlink chain back to \$BIN"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] self-adoption guard did not reject a symlink chain back to \$BIN (got: $result_symlink)"
    fail=$((fail + 1))
  fi

  result_under_root="$(run_resolve "$HOOK_SHELL" \
    BIN="$guard_bin" ROOT="$guard_root" CENCI_BIN="$under_root_bin" \
    HOME="$isolated_home" PATH="/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$outside_bin" \
    CENCI_RESOLVE_HOMEBREW_BIN="$no_candidate_homebrew")"
  if [ "$result_under_root" = "$outside_bin" ]; then
    echo "ok   - [$HOOK_SHELL] self-adoption guard rejects a candidate under \$ROOT/ and falls through to the next candidate"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] self-adoption guard did not reject/fall through for a candidate under \$ROOT/ (got: $result_under_root)"
    fail=$((fail + 1))
  fi

  # --- Regression: a non-self live-symlink candidate reached via the `for`
  # loop (not $CENCI_BIN) must be printed by its literal configured path,
  # not the canonicalized realpath _resolve_is_self resolves internally.
  # POSIX sh has no `local`; a helper reusing the bare name `c` would
  # silently clobber this loop's own `c` once an ACCEPTED (non-self)
  # candidate happened to be a live symlink -- printing the symlink's
  # target instead of the configured candidate path, which would corrupt
  # the "fallback:<path>"/"adopted fallback cenci from <path>" diagnostics
  # this ticket exists to add. This is deliberately unrelated to $BIN/$ROOT
  # (neither is set here) so the guard has nothing to reject; the only
  # thing under test is which path string comes out the other end.
  symlink_regression_target_dir="$shell_tmp/symlink-regression-target"
  mkdir -p "$symlink_regression_target_dir"
  symlink_regression_target_bin="$symlink_regression_target_dir/cenci"
  cat >"$symlink_regression_target_bin" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
  chmod +x "$symlink_regression_target_bin"

  symlink_regression_dir="$shell_tmp/symlink-regression-literal"
  mkdir -p "$symlink_regression_dir"
  symlink_regression_literal="$symlink_regression_dir/cenci"
  ln -s "$symlink_regression_target_bin" "$symlink_regression_literal"

  result_symlink_literal="$(run_resolve "$HOOK_SHELL" \
    HOME="$isolated_home" PATH="/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$symlink_regression_literal" \
    CENCI_RESOLVE_HOMEBREW_BIN="$no_candidate_homebrew")"
  if [ "$result_symlink_literal" = "$symlink_regression_literal" ]; then
    echo "ok   - [$HOOK_SHELL] a non-self live-symlink candidate is printed by its literal configured path, not its canonicalized target"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] a non-self live-symlink candidate was not printed by its literal path (got: $result_symlink_literal, want: $symlink_regression_literal)"
    fail=$((fail + 1))
  fi

  # --- New case: liveness probe ----------------------------------------------
  dead_dir="$shell_tmp/dead"
  mkdir -p "$dead_dir"
  dead_bin="$dead_dir/cenci"
  cat >"$dead_bin" <<'STUB'
#!/usr/bin/env bash
exit 1
STUB
  chmod +x "$dead_bin"

  alive_dir="$shell_tmp/alive"
  mkdir -p "$alive_dir"
  alive_bin="$alive_dir/cenci"
  cat >"$alive_bin" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
  chmod +x "$alive_bin"

  result_liveness="$(run_resolve "$HOOK_SHELL" \
    CENCI_BIN="$dead_bin" \
    HOME="$(mktemp -d)" PATH="/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$alive_bin" \
    CENCI_RESOLVE_HOMEBREW_BIN="$shell_tmp/no-homebrew-cenci-2")"
  if [ "$result_liveness" = "$alive_bin" ]; then
    echo "ok   - [$HOOK_SHELL] liveness probe rejects a -x candidate that exits non-zero on --version, falls through"
    pass=$((pass + 1))
  else
    echo "FAIL - [$HOOK_SHELL] liveness probe did not reject the dead candidate (got: $result_liveness)"
    fail=$((fail + 1))
  fi
done

# --- Hook-health records (#1239) -----------------------------------------------
#
# The shell-side writers (missing binary in notify.sh, bootstrap failure in
# bootstrap-common.sh) must leave a bounded, closed-set record in
# $XDG_STATE_HOME/cenci/hook-health/ that survives the hook's outer
# `2>/dev/null || true`, without ever changing the hook's exit code or output.
#
# Callers supply HOOKS_JSON (this client's real hooks.json), NOTIFY_REL
# (notify.sh relative to the plugin root) and CLIENT (claude|codex). Each case
# runs the REAL hooks.json command through `<shell> -c` against a temp plugin
# ROOT holding copies of hooks/ codex/ lib/ whose shebangs point at <shell>
# (so the #!/bin/sh scripts are really run under bash and dash), with offline
# curl/wget stubs, CENCI_RESOLVE_* pointed at nonexistent paths, and an
# isolated HOME/XDG_STATE_HOME/TMPDIR (watch/docs/test-isolation.md).

HH_NAMES="missing-binary bootstrap-failure malformed-input socket-unavailable delivery-failure last-ok"
HH_SENT_PROMPT="SENTINEL_PROMPT_7c1e"
HH_SENT_TOOL="SENTINEL_TOOL_INPUT_7c1e"
HH_SENT_TRANSCRIPT="SENTINEL_TRANSCRIPT_PATH_7c1e"
HH_SENT_API="SENTINEL_ANTHROPIC_API_KEY_7c1e"
HH_SENT_GH="SENTINEL_GH_TOKEN_7c1e"
HH_CASE=0

# hh_assert <description> <command...> -- passes when the command succeeds.
hh_assert() {
  local desc="$1"
  shift
  if "$@"; then
    echo "ok   - $desc"
    pass=$((pass + 1))
  else
    echo "FAIL - $desc"
    fail=$((fail + 1))
  fi
}

# hh_record_valid <file> <client> -- a regular, non-symlink file of at most 32
# bytes holding exactly one "<epoch> <client>" line with its newline.
hh_record_valid() {
  [ -f "$1" ] && [ ! -L "$1" ] || return 1
  [ "$(wc -c <"$1" | tr -d ' ')" -le 32 ] || return 1
  [ "$(wc -l <"$1" | tr -d ' ')" -eq 1 ] || return 1
  grep -Eq "^[0-9]+ $2\$" "$1"
}

# hh_record_ts <file> -- prints the record's epoch field.
hh_record_ts() {
  cut -d' ' -f1 "$1"
}

# hh_setup <shell> <label> -- builds an isolated plugin ROOT/HOME/state/TMPDIR
# for one case and exports its locations through HH_* globals.
hh_setup() {
  HH_SHELL_PATH="$(command -v "$1")"
  HH_CASE=$((HH_CASE + 1))
  local base="$TMP/hh/$1-$HH_CASE-$2"
  HH_ROOT="$base/root"
  HH_BIN_DIR="$(test_bin_dir "$HH_ROOT")"
  HH_HOME="$base/home"
  HH_STATE="$base/state"
  HH_TMPD="$base/tmp"
  HH_STUBS="$base/stubs"
  HH_STORE="$HH_STATE/cenci/hook-health"
  HH_OUT="$base/out"
  HH_ERR="$base/err"
  mkdir -p "$HH_ROOT/hooks" "$HH_ROOT/codex" "$HH_ROOT/lib" "$HH_ROOT/$MANIFEST_DIR" \
    "$HH_HOME" "$HH_STATE" "$HH_TMPD" "$HH_STUBS"
  cp "$PLUGIN_JSON" "$HH_ROOT/$MANIFEST_DIR/plugin.json"

  local d f
  for d in hooks codex lib; do
    for f in "$DIR/../$d/"*.sh; do
      sed "1s|^#!.*|#!$HH_SHELL_PATH|" "$f" >"$HH_ROOT/$d/$(basename "$f")"
      chmod +x "$HH_ROOT/$d/$(basename "$f")"
    done
  done

  local tool
  for tool in curl wget; do
    printf '#!/bin/sh\nexit 1\n' >"$HH_STUBS/$tool"
    chmod +x "$HH_STUBS/$tool"
  done
}

# hh_env [NAME=VALUE...] <command...> -- runs the command with the isolated
# environment. CENCI_BIN/CENCI_SANDBOX are scrubbed unless the caller sets them.
hh_env() {
  env -u CENCI_BIN -u CENCI_SANDBOX \
    HOME="$HH_HOME" XDG_STATE_HOME="$HH_STATE" XDG_CACHE_HOME="$HH_HOME/cache" \
    BIN_DIR="$HH_HOME/ambient-bin-dir" PLUGIN_DATA="$HH_ROOT-data" CLAUDE_PLUGIN_DATA= TMPDIR="$HH_TMPD" \
    PATH="$HH_STUBS:/usr/bin:/bin" \
    CENCI_RESOLVE_USR_LOCAL_BIN="$TMP/hh-no-such-usr-local-cenci" \
    CENCI_RESOLVE_HOMEBREW_BIN="$TMP/hh-no-such-homebrew-cenci" \
    "${ROOT_VAR_NAME}=$HH_ROOT" "$@"
}

# hh_run <event> <stdin-file> [NAME=VALUE...] -- runs the real hooks.json
# command for <event>; sets HH_RC, HH_ELAPSED (whole seconds), HH_OUT, HH_ERR.
hh_run() {
  local ev="$1" stdin_file="$2" cmd t0 t1
  shift 2
  cmd="$(jq -r --arg ev "$ev" '.hooks[$ev][0].hooks[0].command' "$HOOKS_JSON")"
  t0="$(date +%s)"
  hh_env "$@" "$HH_SHELL_PATH" -c "$cmd" <"$stdin_file" >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  t1="$(date +%s)"
  HH_ELAPSED=$((t1 - t0))
}

# hh_hook_timeout <event> -- the manifest timeout (seconds) of the event's hook.
hh_hook_timeout() {
  jq -r --arg ev "$1" '.hooks[$ev][0].hooks[0].timeout' "$HOOKS_JSON"
}

# hh_silent -- stdout and stderr of the last run were both empty.
hh_silent() {
  [ ! -s "$HH_OUT" ] && [ ! -s "$HH_ERR" ]
}

# hh_store_names_allowed -- every entry of the store (dotfiles included) is one
# of the closed-set file names, and nothing else (no leftover temp files).
hh_store_names_allowed() {
  local path entry name allowed
  for path in "$HH_STORE"/* "$HH_STORE"/.[!.]*; do
    [ -e "$path" ] || [ -L "$path" ] || continue
    entry="${path##*/}"
    allowed=0
    for name in $HH_NAMES; do
      [ "$entry" = "$name" ] && allowed=1
    done
    [ "$allowed" -eq 1 ] || return 1
  done
  return 0
}

# hh_modes_ok -- state root and store are exactly 0700, the missing-binary
# record exactly 0600.
hh_modes_ok() {
  [ -n "$(find "$HH_STATE/cenci" -prune -type d -perm 700 -print)" ] &&
    [ -n "$(find "$HH_STORE" -prune -type d -perm 700 -print)" ] &&
    [ -n "$(find "$HH_STORE/missing-binary" -prune -type f -perm 600 -print)" ]
}

# hh_store_count -- number of entries (dotfiles included) in the store.
hh_store_count() {
  find "$HH_STORE" -mindepth 1 -maxdepth 1 | wc -l | tr -d ' '
}

# hh_writer <category> <client> -- calls the sh writer directly under the
# case's shell, capturing its stdout/stderr in HH_OUT/HH_ERR.
hh_writer() {
  # shellcheck disable=SC2016 # single-quoted: $0/$1/$2 expand in the invoked shell, not here
  hh_env "$HH_SHELL_PATH" -c '. "$0"; cenci_hook_health_record "$1" "$2"' \
    "$HH_ROOT/lib/hook-health.sh" "$1" "$2" >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
}

# hh_seed_store -- creates a 0700 store the way the writer would.
hh_seed_store() {
  mkdir -p "$HH_STORE"
  chmod 700 "$HH_STATE/cenci" "$HH_STORE"
}

HH_EMPTY="$TMP/hh-empty-stdin"
: >"$HH_EMPTY"
HH_PAYLOAD="$TMP/hh-payload.json"
printf '{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt":"%s","tool_input":{"command":"%s"},"transcript_path":"/%s/t.jsonl"}\n' \
  "$HH_SENT_PROMPT" "$HH_SENT_TOOL" "$HH_SENT_TRANSCRIPT" >"$HH_PAYLOAD"

for HOOK_SHELL in bash dash; do
  [ -z "$LK_REPEAT" ] || break
  if ! command -v "$HOOK_SHELL" >/dev/null 2>&1; then
    echo "SKIP - $HOOK_SHELL not found; skipping its hook-health cases"
    continue
  fi
  tag="[$HOOK_SHELL][$CLIENT]"

  # --- SessionStart, no binary anywhere: missing-binary + bootstrap-failure --
  hh_setup "$HOOK_SHELL" session-start
  st_timeout="$(hh_hook_timeout SessionStart)"
  hh_run SessionStart "$HH_EMPTY"
  hh_assert "$tag SessionStart hook exits 0 with no binary" test "$HH_RC" -eq 0
  hh_assert "$tag SessionStart hook prints nothing on stdout or stderr" hh_silent
  hh_assert "$tag SessionStart hook returns within the manifest timeout (${st_timeout}s)" \
    test "$HH_ELAPSED" -lt "$st_timeout"
  hh_assert "$tag missing-binary record written with client $CLIENT" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"
  wait_for_file "$HH_STORE/bootstrap-failure" 100
  hh_assert "$tag bootstrap-failure record written (terminal install failure) with client $CLIENT" \
    hh_record_valid "$HH_STORE/bootstrap-failure" "$CLIENT"
  hh_assert "$tag store holds the 0700 dirs and 0600 records" hh_modes_ok

  # --- UserPromptSubmit, no binary: missing-binary --------------------------
  hh_setup "$HOOK_SHELL" prompt
  hh_run UserPromptSubmit "$HH_PAYLOAD"
  hh_assert "$tag UserPromptSubmit exits 0 with no binary, silent" \
    test "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"
  hh_assert "$tag UserPromptSubmit with no binary records missing-binary ($CLIENT)" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"

  # --- The wrapper itself is silent (the outer 2>/dev/null hides nothing) ----
  hh_setup "$HOOK_SHELL" direct
  hh_env "$HH_ROOT/$NOTIFY_REL" <"$HH_PAYLOAD" >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag notify.sh exits 0 and is silent on stdout and stderr with no binary" \
    test "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"
  hh_assert "$tag notify.sh itself records missing-binary" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"

  # --- Fail open: a missing hook-health.sh must not break the wrapper --------
  # (a partial plugin update). dash exits on a failed `.`, so the wrapper has
  # to test readability before sourcing; the outcome is simply "no record".
  hh_setup "$HOOK_SHELL" no-lib
  rm -f "$HH_ROOT/lib/hook-health.sh"
  hh_env "$HH_ROOT/$NOTIFY_REL" <"$HH_PAYLOAD" >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag notify.sh exits 0 and is silent when hook-health.sh is missing" \
    test "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"
  hh_assert "$tag notify.sh without hook-health.sh writes no record" \
    test ! -e "$HH_STATE/cenci"

  # --- Records are also written inside a sandbox (no env gate) --------------
  hh_setup "$HOOK_SHELL" sandbox
  hh_run UserPromptSubmit "$HH_PAYLOAD" CENCI_SANDBOX=1
  hh_assert "$tag missing-binary is recorded with CENCI_SANDBOX=1 as well" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"

  # --- Happy path unchanged: a working binary leaves no record --------------
  hh_setup "$HOOK_SHELL" happy
  mkdir -p "$HH_BIN_DIR"
  printf '#!/bin/sh\nexit 0\n' >"$HH_BIN_DIR/cenci"
  chmod +x "$HH_BIN_DIR/cenci"
  hh_run UserPromptSubmit "$HH_PAYLOAD"
  hh_assert "$tag a resolvable binary writes no hook-health record" \
    test "$HH_RC" -eq 0 -a ! -e "$HH_STATE/cenci"

  # --- Bootstrap: only a terminal install failure records -------------------
  hh_setup "$HOOK_SHELL" bootstrap-adopt
  hh_fixture="$HH_STUBS/fixture-cenci"
  printf '#!/bin/sh\nexit 0\n' >"$hh_fixture"
  chmod +x "$hh_fixture"
  hh_env CENCI_BIN="$hh_fixture" CENCI_SANDBOX=1 "$HH_ROOT/${NOTIFY_REL%/*}/bootstrap.sh" \
    </dev/null >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag a fallback adoption after a failed download records nothing" \
    test "$HH_RC" -eq 0 -a -x "$HH_BIN_DIR/cenci" -a ! -e "$HH_STORE/bootstrap-failure"

  hh_setup "$HOOK_SHELL" bootstrap-link
  mkdir -p "$HH_BIN_DIR" "$HH_HOME/.local/bin"
  printf '#!/bin/sh\nexit 0\n' >"$HH_BIN_DIR/cenci"
  chmod +x "$HH_BIN_DIR/cenci"
  printf '%s\n' "$VERSION" >"$HH_BIN_DIR/.cenci-version"
  printf 'not a symlink\n' >"$HH_HOME/.local/bin/cenci"
  printf 'not a symlink\n' >"$HH_STUBS/regular-file-original"
  hh_env CENCI_SANDBOX=1 "$HH_ROOT/${NOTIFY_REL%/*}/bootstrap.sh" \
    </dev/null >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag a PATH-link failure after a good install records nothing" \
    test "$HH_RC" -eq 0 -a ! -e "$HH_STORE/bootstrap-failure"
  # #1600 AC5: a regular file at the link path is never touched.
  hh_assert "$tag [AC5] a regular file at ~/.local/bin/cenci is left byte-for-byte unchanged" \
    test -f "$HH_HOME/.local/bin/cenci" -a ! -L "$HH_HOME/.local/bin/cenci" \
    -a "$(cmp -s "$HH_STUBS/regular-file-original" "$HH_HOME/.local/bin/cenci" && echo same)" = same
  hh_assert "$tag [AC5] the regular-file case logs '<dest> exists and is not a symlink; left untouched'" \
    grep -qF "$HH_HOME/.local/bin/cenci exists and is not a symlink; left untouched" "$HH_TMPD/cenci-bootstrap.log"

  hh_setup "$HOOK_SHELL" bootstrap-fail
  hh_env CENCI_SANDBOX=1 "$HH_ROOT/${NOTIFY_REL%/*}/bootstrap.sh" \
    </dev/null >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag bootstrap exits 0 and records bootstrap-failure ($CLIENT) when install_binary fails" \
    test "$HH_RC" -eq 0 -a -s "$HH_STORE/bootstrap-failure"
  hh_assert "$tag bootstrap-failure record is a valid $CLIENT record" \
    hh_record_valid "$HH_STORE/bootstrap-failure" "$CLIENT"

  # A missing hook-health.sh (partial plugin update) must not abort bootstrap:
  # diagnostics are best-effort and the hook contract is exit 0 (dash exits on
  # a failed `.`, so the source has to be guarded).
  hh_setup "$HOOK_SHELL" bootstrap-no-lib
  rm -f "$HH_ROOT/lib/hook-health.sh"
  hh_fixture="$HH_STUBS/fixture-cenci"
  printf '#!/bin/sh\nexit 0\n' >"$hh_fixture"
  chmod +x "$hh_fixture"
  hh_env CENCI_BIN="$hh_fixture" CENCI_SANDBOX=1 "$HH_ROOT/${NOTIFY_REL%/*}/bootstrap.sh" \
    </dev/null >"$HH_OUT" 2>"$HH_ERR"
  HH_RC=$?
  hh_assert "$tag bootstrap still exits 0 and installs when hook-health.sh is missing" \
    test "$HH_RC" -eq 0 -a -x "$HH_BIN_DIR/cenci"
  hh_assert "$tag bootstrap logs that hook-health.sh is missing and diagnostics are disabled" \
    grep -q "hook-health.sh missing; diagnostics disabled" "$HH_TMPD/cenci-bootstrap.log"

  # --- AC3: nothing but category/client/timestamp reaches the store ---------
  hh_setup "$HOOK_SHELL" sentinels
  hh_run SessionStart "$HH_PAYLOAD" \
    ANTHROPIC_API_KEY="$HH_SENT_API" GH_TOKEN="$HH_SENT_GH"
  wait_for_file "$HH_STORE/bootstrap-failure" 100
  hh_assert "$tag sentinel run produced both shell-side records" \
    test -s "$HH_STORE/missing-binary" -a -s "$HH_STORE/bootstrap-failure"
  hh_assert "$tag no prompt/tool/transcript/secret sentinel appears anywhere in the store" \
    test -z "$(grep -rlF -e "$HH_SENT_PROMPT" -e "$HH_SENT_TOOL" -e "$HH_SENT_TRANSCRIPT" \
      -e "$HH_SENT_API" -e "$HH_SENT_GH" "$HH_STATE" 2>/dev/null)"
  hh_assert "$tag every record matches ^[0-9]+ $CLIENT\\n and names are closed-set" \
    test "$(hh_record_valid "$HH_STORE/missing-binary" "$CLIENT" && hh_record_valid "$HH_STORE/bootstrap-failure" "$CLIENT" && hh_store_names_allowed && echo yes)" = yes

  # --- AC4: bounded store, rate limit rules, parallel writers ----------------
  hh_setup "$HOOK_SHELL" loop
  hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  first_size="$(wc -c <"$HH_STORE/missing-binary" | tr -d ' ')"
  first_ts="$(hh_record_ts "$HH_STORE/missing-binary")"
  i=0
  while [ "$i" -lt 50 ]; do
    hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
    i=$((i + 1))
  done
  hh_assert "$tag 50 repeated failures leave only closed-set file names (no temp leftovers)" \
    hh_store_names_allowed
  hh_assert "$tag 50 repeated failures keep exactly one missing-binary record of constant size" \
    test "$(hh_store_count)" -eq 1 -a \
    "$(wc -c <"$HH_STORE/missing-binary" | tr -d ' ')" -eq "$first_size"
  hh_assert "$tag a failure record younger than 60s is not rewritten" \
    test "$(hh_record_ts "$HH_STORE/missing-binary")" = "$first_ts"

  hh_setup "$HOOK_SHELL" ratelimit
  hh_seed_store
  now="$(date +%s)"
  recent=$((now - 30))
  printf '%s %s\n' "$recent" "$CLIENT" >"$HH_STORE/missing-binary"
  hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  hh_assert "$tag a 30s-old record is left untouched" \
    test "$(hh_record_ts "$HH_STORE/missing-binary")" = "$recent"
  stale=$((now - 120))
  printf '%s %s\n' "$stale" "$CLIENT" >"$HH_STORE/missing-binary"
  hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  hh_assert "$tag a 120s-old record is rewritten" \
    test "$(hh_record_ts "$HH_STORE/missing-binary")" -ge "$now"
  printf 'garbage that is not a record\n' >"$HH_STORE/missing-binary"
  hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  hh_assert "$tag a malformed record is replaced by a valid one" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"
  printf '%s %s\n' "$((now + 3600))" "$CLIENT" >"$HH_STORE/missing-binary"
  hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  hh_assert "$tag a future-dated record is replaced by a current one" \
    test "$(hh_record_ts "$HH_STORE/missing-binary")" -le "$((now + 5))" -a \
    "$(hh_record_ts "$HH_STORE/missing-binary")" -ge "$now"

  hh_setup "$HOOK_SHELL" concurrent
  hh_seed_store
  printf '%s %s\n' "$(($(date +%s) - 300))" "$CLIENT" >"$HH_STORE/missing-binary"
  pids=""
  i=0
  while [ "$i" -lt 20 ]; do
    hh_env "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1 &
    pids="$pids $!"
    i=$((i + 1))
  done
  for pid in $pids; do
    wait "$pid"
  done
  hh_assert "$tag 20 concurrent wrappers leave a parseable record and no temp files" \
    test "$(hh_record_valid "$HH_STORE/missing-binary" "$CLIENT" && hh_store_names_allowed && echo yes)" = yes

  # --- Path resolution and closed sets ---------------------------------------
  hh_setup "$HOOK_SHELL" relative-xdg
  hh_env XDG_STATE_HOME="relative/state" "$HH_ROOT/$NOTIFY_REL" </dev/null >/dev/null 2>&1
  hh_assert "$tag a relative XDG_STATE_HOME falls back to \$HOME/.local/state" \
    hh_record_valid "$HH_HOME/.local/state/cenci/hook-health/missing-binary" "$CLIENT"
  hh_assert "$tag a relative XDG_STATE_HOME is never written relative to the cwd" \
    test ! -e "relative/state" -a ! -e "$HH_STATE/cenci"

  hh_setup "$HOOK_SHELL" closed-set
  hh_writer last-ok "$CLIENT"
  hh_writer ../escape "$CLIENT"
  hh_writer missing-binary opencode
  hh_writer missing-binary ""
  hh_assert "$tag the sh writer refuses categories and clients outside the closed set" \
    test ! -e "$HH_STATE/cenci" -a ! -e "$HH_STATE/escape" -a "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"

  # --- Hardening: the sh writer refuses unsafe store directories -------------
  hh_setup "$HOOK_SHELL" fresh-modes
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a fresh store is created 0700/0700 with a 0600 record, silently" \
    test "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR" -a "$(hh_modes_ok && echo yes)" = yes

  hh_setup "$HOOK_SHELL" harden-control
  hh_seed_store
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag control: a pre-existing 0700 store accepts a record" \
    hh_record_valid "$HH_STORE/missing-binary" "$CLIENT"

  hh_setup "$HOOK_SHELL" harden-leaf-symlink
  mkdir -p "$HH_STATE/cenci" "$HH_STATE/elsewhere"
  chmod 700 "$HH_STATE/cenci" "$HH_STATE/elsewhere"
  ln -s "$HH_STATE/elsewhere" "$HH_STORE"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a symlinked store directory is refused (nothing written through it)" \
    test -z "$(ls -A "$HH_STATE/elsewhere")" -a "$HH_RC" -eq 0 -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"

  hh_setup "$HOOK_SHELL" harden-root-symlink
  mkdir -p "$HH_STATE/elsewhere"
  chmod 700 "$HH_STATE/elsewhere"
  ln -s "$HH_STATE/elsewhere" "$HH_STATE/cenci"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a symlinked state root is refused (nothing created through it)" \
    test -z "$(ls -A "$HH_STATE/elsewhere")"

  hh_setup "$HOOK_SHELL" harden-leaf-0777
  hh_seed_store
  chmod 777 "$HH_STORE"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a 0777 store directory is refused" \
    test -z "$(ls -A "$HH_STORE")" -a ! -s "$HH_OUT" -a ! -s "$HH_ERR"

  hh_setup "$HOOK_SHELL" harden-leaf-0770
  hh_seed_store
  chmod 770 "$HH_STORE"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a group-writable store directory is refused" \
    test -z "$(ls -A "$HH_STORE")"

  hh_setup "$HOOK_SHELL" harden-root-0777
  hh_seed_store
  chmod 777 "$HH_STATE/cenci"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a 0777 state root is refused" \
    test -z "$(ls -A "$HH_STORE")"

  hh_setup "$HOOK_SHELL" harden-leaf-file
  mkdir -p "$HH_STATE/cenci"
  chmod 700 "$HH_STATE/cenci"
  printf 'plain file\n' >"$HH_STORE"
  hh_writer missing-binary "$CLIENT"
  hh_assert "$tag a non-directory at the store path is refused and left untouched" \
    test -f "$HH_STORE" -a "$(cat "$HH_STORE")" = "plain file"
done

# --- #1600: ~/.local/bin/cenci is never re-linked to an older cenci ---------
#
# Every case runs the real bootstrap.sh of a candidate plugin root against a
# fresh HOME whose ~/.local/bin/cenci is set up by the case. A candidate root
# differs from the others only by its plugin.json version, its version marker
# and what its stub binary prints for --version. CENCI_SANDBOX=1 keeps the
# daemon from starting, and HOME, XDG_STATE_HOME and TMPDIR are the per-case
# directories hh_setup pins (watch/docs/test-isolation.md).

# lk_stub <path> <output> -- an executable cenci stub that prints <output> for
# --version and does nothing else. When LK_CALLS is set it also appends every
# invocation's arguments to that file, so a case can prove a binary never ran.
lk_stub() {
  # shellcheck disable=SC2016 # single-quoted on purpose: the text is written into the stub
  printf '#!/bin/sh\necho "$*" >>"%s"\nif [ "${1:-}" = "--version" ]; then\n  echo "%s"\nfi\nexit 0\n' \
    "${LK_CALLS:-/dev/null}" "$2" >"$1"
  chmod +x "$1"
}

# lk_root <name> <version> [marker] [--version output] -- copies $HH_ROOT to a
# candidate plugin root whose plugin.json says <version>, with a stub binary in
# its runtime bin dir. The marker defaults to <version> and the --version
# output to "cenci <version>"; an explicitly empty marker writes no marker file.
# Prints the new root.
lk_root() {
  local root="${HH_ROOT%/root}/root-$1" bindir
  local marker="${3-$2}" out="${4-cenci $2}"
  mkdir -p "$root"
  cp -R "$HH_ROOT/." "$root/"
  printf '{"version":"%s"}\n' "$2" >"$root/$MANIFEST_DIR/plugin.json"
  bindir="$(test_bin_dir "$root" "$2")"
  mkdir -p "$bindir"
  lk_stub "$bindir/cenci" "$out"
  if [ -n "$marker" ]; then
    printf '%s\n' "$marker" >"$bindir/.cenci-version"
  fi
  printf '%s\n' "$root"
}

# lk_target <name> <marker> <--version output> -- creates a binary under
# ~/.local/<name>/ for a link to point at; an empty marker writes none.
# Prints the binary path.
lk_target() {
  local dir="$HH_HOME/.local/$1"
  mkdir -p "$dir"
  lk_stub "$dir/cenci" "$3"
  if [ -n "$2" ]; then
    printf '%s\n' "$2" >"$dir/.cenci-version"
  fi
  printf '%s\n' "$dir/cenci"
}

# lk_boot <root> [outfile] -- runs <root>'s real bootstrap.sh in the isolated
# environment plus any NAME=VALUE entries in the LK_ENV array (they override
# the pinned HOME and XDG_STATE_HOME) and runs it behind the LK_WRAP command
# array (for example `env -u XDG_STATE_HOME` to unset a variable hh_env pins);
# sets HH_RC (and returns it). Output goes to HH_OUT/HH_ERR, or both to
# <outfile> for a bootstrap started in the background.
lk_boot() {
  if [ -n "${2:-}" ]; then
    hh_env "${ROOT_VAR_NAME}=$1" PLUGIN_DATA="$1-data" CENCI_SANDBOX=1 ${LK_ENV[@]+"${LK_ENV[@]}"} \
      ${LK_WRAP[@]+"${LK_WRAP[@]}"} "$1/${NOTIFY_REL%/*}/bootstrap.sh" </dev/null >"$2" 2>&1
  else
    hh_env "${ROOT_VAR_NAME}=$1" PLUGIN_DATA="$1-data" CENCI_SANDBOX=1 ${LK_ENV[@]+"${LK_ENV[@]}"} \
      ${LK_WRAP[@]+"${LK_WRAP[@]}"} "$1/${NOTIFY_REL%/*}/bootstrap.sh" </dev/null >"$HH_OUT" 2>"$HH_ERR"
  fi
  HH_RC=$?
  return "$HH_RC"
}

# lk_clock [unit] -- prints "<unit> <reading>" from the best clock there is: us
# from EPOCHREALTIME (non-digits stripped, so a locale's decimal separator is
# fine), else ns from `date +%s%N` when it prints only digits (BSD date prints a
# literal N), else s from `date +%s`. With a <unit> argument (the unit of an
# earlier reading) it reads that clock only and fails when it has gone, so two
# readings of one span can never come from different clocks. `date` is called
# unqualified on purpose so a test can shadow it.
lk_clock() {
  local t
  if [ "${1:-us}" = us ]; then
    t="${EPOCHREALTIME:-}"
    t="${t//[!0-9]/}"
    if [ -n "$t" ]; then
      printf 'us %s\n' "$t"
      return 0
    fi
    [ -z "${1:-}" ] || return 1
  fi
  if [ "${1:-ns}" = ns ]; then
    t="$(date +%s%N 2>/dev/null)"
    case "$t" in
    '' | *[!0-9]*) [ -z "${1:-}" ] || return 1 ;;
    *)
      printf 'ns %s\n' "$t"
      return 0
      ;;
    esac
  fi
  [ "${1:-s}" = s ] || return 1
  printf 's %s\n' "$(date +%s)"
}

# lk_timed_boot <root> -- lk_boot that first installs a fresh sleep spy (an
# emptied call log, see lk_sleep_spy) and records <root> in LK_BOOTED, so
# lk_no_wait / lk_waited can tell whether this boot polled the lock. It sets
# LK_SECS to the whole seconds the bootstrap took (the floor of the measured
# time, an integer whatever the clock) and LK_TIMING to the label text: the
# duration in ms (or in whole seconds, marked as such, when no sub-second clock
# exists) and the spied lock-poll sleep count. The clock only feeds the labels
# and the held case's wait bound; the no-wait checks read the spy, not the clock.
lk_timed_boot() {
  local unit t0 t1 d timing spied
  LK_BOOTED="$1"
  # No spy, no evidence: an empty LK_BOOTED makes lk_no_wait and lk_waited fail
  # instead of passing on a log nothing could have written.
  lk_sleep_spy || LK_BOOTED=""
  read -r unit t0 <<<"$(lk_clock)"
  lk_boot "$@"
  # The end reading comes from the start reading's own clock; when that clock
  # has gone, LK_SECS is 0 and the label says so, so the held case's lower
  # bound fails instead of passing on a bogus duration.
  if t1="$(lk_clock "$unit")"; then
    t1="${t1#* }"
    d=$((t1 - t0))
  else
    unit=none
    d=0
  fi
  case "$unit" in
  us)
    LK_SECS=$((d / 1000000))
    timing="took $((d / 1000))ms"
    ;;
  ns)
    LK_SECS=$((d / 1000000000))
    timing="took $((d / 1000000))ms"
    ;;
  s)
    LK_SECS=$d
    timing="took ${d}s (whole-second clock)"
    ;;
  *)
    LK_SECS=0
    timing="took unknown (clock unavailable)"
    ;;
  esac
  spied="$(lk_sleep_count)" || spied="no spy log"
  LK_TIMING="$timing; spied lock-poll sleeps: $spied"
  return "$HH_RC"
}

# lk_sleep_count -- prints how many lines of the sleep spy log (LK_SLEEPS) are
# exactly the root of the last lk_timed_boot (LK_BOOTED): each is one lock poll
# by that bootstrap; blank lines and other roots' lines do not count. Fails when
# there is nothing trustworthy to count: no booted root, no spy log file, or a
# grep error.
lk_sleep_count() {
  local n
  [ -n "${LK_BOOTED:-}" ] && [ -f "${LK_SLEEPS:-}" ] || return 1
  n="$(grep -cxF -e "$LK_BOOTED" "$LK_SLEEPS" 2>/dev/null)"
  case $? in
  0 | 1) printf '%s\n' "$n" ;;
  *) return 1 ;;
  esac
}

# lk_no_wait / lk_waited -- the last lk_timed_boot polled the lock zero times /
# at least once. Both fail closed: when the count cannot be read neither passes.
lk_no_wait() {
  local n
  n="$(lk_sleep_count)" || return 1
  [ "$n" -eq 0 ]
}
lk_waited() {
  local n
  n="$(lk_sleep_count)" || return 1
  [ "$n" -gt 0 ]
}

# lk_init -- per-case paths: the link, the bootstrap log and the link lock;
# clears the stub call log and the extra bootstrap environment and wrapper.
lk_init() {
  LK_DEST="$HH_HOME/.local/bin/cenci"
  LK_LOG="$HH_TMPD/cenci-bootstrap.log"
  LK_LOCK="$HH_STATE/cenci/link.lock"
  LK_CALLS=""
  LK_ENV=()
  LK_WRAP=()
  mkdir -p "$HH_HOME/.local/bin"
}

# lk_record_calls -- from now on every stub created records its invocations in
# $HH_TMPD/stub-calls (call it right after lk_init, before any stub exists). The
# file is created empty here, so "nothing was recorded" is an observed fact.
lk_record_calls() {
  LK_CALLS="$HH_TMPD/stub-calls"
  : >"$LK_CALLS"
}

# lk_no_calls / lk_ran_version -- no stub ran at all / a stub ran --version.
# lk_no_calls needs recording to have been switched on (LK_CALLS set and its
# file present), so it cannot pass just because nothing was ever recorded.
lk_no_calls() {
  [ -n "${LK_CALLS:-}" ] && [ -e "$LK_CALLS" ] && [ ! -s "$LK_CALLS" ]
}
lk_ran_version() {
  grep -qxF -e '--version' "$LK_CALLS" 2>/dev/null
}

# lk_bin <root> <version> -- the binary a candidate root's bootstrap links.
lk_bin() {
  printf '%s/cenci\n' "$(test_bin_dir "$1" "$2")"
}

# lk_cand <version> [marker] [--version output] -- the candidate plugin root
# (see lk_root); sets LK_CAND and LK_CAND_BIN, the binary its bootstrap links.
lk_cand() {
  LK_CAND="$(lk_root cand "$@")"
  LK_CAND_BIN="$(lk_bin "$LK_CAND" "$1")"
}

# lk_link <name> <marker> <--version output> -- creates the current target (see
# lk_target) and links ~/.local/bin/cenci to it; sets LK_CUR.
lk_link() {
  LK_CUR="$(lk_target "$@")"
  ln -s "$LK_CUR" "$LK_DEST"
}

# lk_vs <label> <current-version> <candidate-version> -- one case: a working
# link to a binary at <current-version>, then the bootstrap of a plugin at
# <candidate-version>. Sets LK_CUR (the link's target) and LK_CAND_BIN.
lk_vs() {
  hh_setup "$LK_SHELL" "$1"
  lk_init
  lk_link cur "$2" "cenci $2"
  lk_cand "$3"
  lk_boot "$LK_CAND"
}

# lk_kept / lk_linked -- the link still points at the current target / now
# points at the candidate's own binary.
lk_kept() {
  [ "$(readlink "$LK_DEST")" = "$LK_CUR" ]
}
lk_linked() {
  [ "$(readlink "$LK_DEST")" = "$LK_CAND_BIN" ]
}

# lk_count <fixed text> -- how many bootstrap log lines contain the text.
lk_count() {
  local n
  n="$(grep -cF -e "$1" "$LK_LOG" 2>/dev/null)"
  printf '%s\n' "${n:-0}"
}

# lk_lock [<pid> <epoch>] -- creates the link lock (LK_LOCK) the way a bootstrap
# would: its parent <state>/cenci (0700) holding link.lock/owner with
# "<pid> <epoch>". Without arguments the lock directory has no owner record.
lk_lock() {
  mkdir -p "${LK_LOCK%/*}"
  chmod 700 "${LK_LOCK%/*}"
  mkdir "$LK_LOCK"
  if [ $# -gt 0 ]; then
    printf '%s %s\n' "$1" "$2" >"$LK_LOCK/owner"
  fi
}

# lk_sleeper -- starts a live process the test owns, to act as a lock holder;
# sets LK_HOLDER to its pid.
lk_sleeper() {
  sleep 60 >/dev/null 2>&1 &
  LK_HOLDER=$!
}

# lk_reap <pid> -- kills and reaps a sleeper so nothing outlives the case.
lk_reap() {
  kill "$1" 2>/dev/null
  wait "$1" 2>/dev/null
  return 0
}

# lk_pre_lock <ac> <what> [<owner record text>] -- precondition assertions after
# a lock was created: the lock directory exists and, when given, its owner
# record is exactly the text. They make a case that depends on a real lock fail
# loudly when setup did not create one, instead of passing vacuously.
lk_pre_lock() {
  hh_assert "$tag [$1] precondition ($2): the link lock directory was really created" \
    test -d "$LK_LOCK"
  if [ $# -ge 3 ]; then
    hh_assert "$tag [$1] precondition ($2): the owner record is exactly '$3'" \
      test "$(cat "$LK_LOCK/owner" 2>/dev/null)" = "$3"
  fi
}

# lk_hold <ac> <what> [<epoch offset>] -- a live sleeper holds the link lock
# with a "<pid> <epoch>" owner record dated now plus the offset (default 0)
# seconds. Sets LK_HOLDER and LK_EPOCH and asserts the preconditions: the lock
# exists, its record is exactly that and the holder is alive. Not for use inside
# a command substitution (the sleeper must stay a child of the case).
lk_hold() {
  lk_sleeper
  LK_EPOCH=$(($(date +%s) + ${3:-0}))
  lk_lock "$LK_HOLDER" "$LK_EPOCH"
  lk_pre_lock "$1" "$2" "$LK_HOLDER $LK_EPOCH"
  hh_assert "$tag [$1] precondition ($2): the lock holder $LK_HOLDER is a live process" \
    kill -0 "$LK_HOLDER"
}

# lk_pushd <dir> <ac> <what> -- pushd, or a failed assertion naming the setup
# failure (a case must never vanish without a FAIL).
lk_pushd() {
  if pushd "$1" >/dev/null 2>&1; then
    return 0
  fi
  hh_assert "$tag [$2] $3: setup could not enter the case directory $1" false
  return 1
}

# lk_popd <ac> <what> -- popd, or a failed assertion.
lk_popd() {
  if popd >/dev/null 2>&1; then
    return 0
  fi
  hh_assert "$tag [$1] $2: setup could not return from the case directory" false
  return 1
}

# lk_bg <case function> [args...] -- runs a whole case in a background subshell
# so cases that wait out the 5 s lock bound overlap instead of adding up. The
# subshell's output (each case has its own hh_setup directory) goes to its own
# file together with a final "LK-COUNTS <pass> <fail>" line; lk_bg_wait replays
# the files in launch order and adds the counts, so nothing is lost or reordered.
LK_BG_LIST=""
lk_bg() {
  local out="$TMP/lk-bg-$LK_SHELL-$HH_CASE.out"
  (
    # shellcheck disable=SC2030 # the subshell counts its own assertions; lk_bg_wait adds them back
    pass=0
    # shellcheck disable=SC2030
    fail=0
    "$@"
    echo "LK-COUNTS $pass $fail"
  ) >"$out" 2>&1 &
  LK_BG_LIST="$LK_BG_LIST $!:$out:$1"
  # The subshell's hh_setup takes the next case number; skip it here so the next
  # background case gets another one.
  HH_CASE=$((HH_CASE + 1))
}

# lk_bg_wait -- waits for every lk_bg case in launch order, replays its output
# and adds its assertion counts to the suite's. A case that ended without a
# counts line (crashed or killed) is a failure of its own.
lk_bg_wait() {
  local item pid rest out name counts p f
  for item in $LK_BG_LIST; do
    pid="${item%%:*}"
    rest="${item#*:}"
    out="${rest%%:*}"
    name="${rest#*:}"
    wait "$pid" 2>/dev/null
    grep -v '^LK-COUNTS ' "$out"
    counts="$(grep '^LK-COUNTS ' "$out")"
    if [ -n "$counts" ]; then
      p="$(printf '%s\n' "$counts" | cut -d' ' -f2)"
      f="$(printf '%s\n' "$counts" | cut -d' ' -f3)"
      # shellcheck disable=SC2031 # the suite's counters, not the subshells'
      pass=$((pass + p))
      # shellcheck disable=SC2031
      fail=$((fail + f))
    else
      echo "FAIL - $tag background case $name ended without reporting a result"
      fail=$((fail + 1))
    fi
  done
  LK_BG_LIST=""
}

# lk_unparse <label> <raw> <ac> -- one case: a working link to a 2.30.4 binary
# and a candidate (2.65.0 in plugin.json, no marker) whose binary prints
# "cenci <raw>". <raw> is not an accepted version, so the link is kept and the
# log names the raw value. Every <raw> used here would outrank 2.30.4 if it
# were read leniently, so a kept link proves it was rejected.
lk_unparse() {
  hh_setup "$LK_SHELL" "lk-unparse-$1"
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0 "" "cenci $2"
  lk_boot "$LK_CAND"
  hh_assert "$tag [$3] '$2' is not an accepted version: a working link to 2.30.4 is kept, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [$3] '$2' logs exactly one 'kept cenci at <dest>: unparseable version' line naming it" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '2.30.4', this plugin '$2')")" -eq 1
  hh_assert "$tag [$3] '$2' is log-only: no hook-health record is written" \
    test ! -e "$HH_STORE"
}

# lk_unusable_asserts <what> [dest as logged] -- after an lk_timed_boot with a
# state root the lock cannot use: the link is untouched, the one lock line is
# logged, and the bootstrap gave up at once instead of waiting out the 5 s: the
# spied sleep log shows no lock-poll sleep from the booted root (lk_no_wait).
lk_unusable_asserts() {
  hh_assert "$tag [AC11] $1: the link is left unchanged, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC11] $1: exactly one 'could not acquire link lock; left <dest> unchanged' line is logged" \
    test "$(lk_count "could not acquire link lock; left ${2:-$LK_DEST} unchanged")" -eq 1
  hh_assert "$tag [AC11] $1: the lock is given up on at once (no lock-poll sleep from this root; ${LK_TIMING:-})" \
    lk_no_wait
}

# lk_relhome_setup <label> <XDG_STATE_HOME value> -- the case a bootstrap with a
# relative HOME ("rh", under its own cwd) and the given XDG_STATE_HOME runs in:
# no absolute state root exists, so the lock is unavailable.
lk_relhome_setup() {
  hh_setup "$LK_SHELL" "$1"
  lk_init
  LK_CWD="$HH_TMPD/cwd"
  LK_DEST="$LK_CWD/rh/.local/bin/cenci"
  mkdir -p "$LK_CWD/rh/.local/bin"
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  LK_ENV=(HOME=rh "XDG_STATE_HOME=$2")
}

# lk_relhome_case <label> <XDG_STATE_HOME value> -- boots lk_relhome_setup's case
# and asserts the lock is given up on at once.
lk_relhome_case() {
  lk_relhome_setup "$1" "$2"
  lk_pushd "$LK_CWD" AC11 "no absolute state root (XDG_STATE_HOME='$2', relative HOME)" || return 0
  lk_timed_boot "$LK_CAND"
  lk_popd AC11 "no absolute state root (XDG_STATE_HOME='$2', relative HOME)" || return 0
  lk_unusable_asserts "no absolute state root (XDG_STATE_HOME='$2', relative HOME)" "rh/.local/bin/cenci"
  hh_assert "$tag [AC11] no absolute state root (XDG_STATE_HOME='$2', relative HOME): nothing is created relative to the cwd" \
    test ! -e "$LK_CWD/rh/.local/state" -a ! -e "$LK_CWD/relative" -a ! -e "$LK_CWD/cenci"
}

# lk_noclock_timing <root> -- prints LK_TIMING of a timed boot of <root> in a shell
# with no sub-second clock: EPOCHREALTIME unset and `date +%s%N` printing a
# non-digit (a literal N, as BSD date does). Run it in a command substitution
# so the unset and the date function never leak into the suite.
lk_noclock_timing() {
  cd "$LK_CWD" || return 1
  unset EPOCHREALTIME
  date() {
    case "${1:-}" in
    +%s%N) echo 123N ;;
    *) command date "$@" ;;
    esac
  }
  lk_timed_boot "$1"
  printf '%s' "${LK_TIMING:-}"
}

# lk_clock_reading [<EPOCHREALTIME value>] -- prints lk_clock's "<unit> <reading>"
# for a shell whose clocks are fixed: `date +%s%N` prints 1700000000123456789,
# `date +%s` prints 1700000000, and EPOCHREALTIME is the given value or unset.
# Unsetting EPOCHREALTIME first makes it an ordinary variable, so a value can be
# given even in a bash that keeps it read-only. Run it in a command substitution
# so the variable and the date function never leak into the suite.
lk_clock_reading() {
  unset EPOCHREALTIME
  if [ -n "${1:-}" ]; then
    EPOCHREALTIME="$1"
  fi
  date() {
    case "${1:-}" in
    +%s%N) echo 1700000000123456789 ;;
    +%s) echo 1700000000 ;;
    esac
  }
  lk_clock
}

# lk_relhome_wait_control -- the negative control of lk_unusable_asserts's
# no-wait check: a bootstrap whose no-absolute-state-root branch in
# _cenci_link_lock sleeps (the copied lib/bootstrap-common.sh is edited, the
# repository's file never is) must be reported as waiting by lk_waited and must
# fail lk_no_wait itself, the check the real cases use. The edit
# is asserted to have applied once, so a refactor of that branch fails the case
# instead of silently disabling the control. Six self-checks pin the edge cases
# of lk_no_wait and of the clock: a missing spy log fails closed, a spy that
# cannot be installed fails closed (lk_sleep_spy reports it), a blank or
# foreign line is not a wait, no sub-second clock is labelled as such, and the
# clock order is EPOCHREALTIME, then an all-digit date +%s%N (then date +%s,
# which the no-clock check above reaches).
lk_relhome_wait_control() {
  local common
  lk_relhome_setup lk-relhome-wait-control ""
  common="$LK_CAND/lib/bootstrap-common.sh"
  cp "$common" "$common.orig"
  # Portable sed (no \t, no -i): the line after the HOME fallback inside
  # _cenci_link_lock is the no-absolute-state-root `*) return 1 ;;`.
  # shellcheck disable=SC2016 # the sed pattern is a literal, $HOME must not expand
  sed -e '/_lk_s="\$HOME\/\.local\/state"/{' \
    -e 'n' \
    -e 's/\*) return 1 ;;/*) sleep 0.1; return 1 ;;/' \
    -e '}' "$common.orig" >"$common"
  hh_assert "$tag [AC11] negative control: the sleep edit applied exactly once, on the no-absolute-state-root branch" \
    test "$(grep -c -e '\*) sleep 0\.1; return 1 ;;' "$common")" -eq 1
  lk_pushd "$LK_CWD" AC11 "negative control" || return 0
  lk_timed_boot "$LK_CAND"
  lk_popd AC11 "negative control" || return 0
  hh_assert "$tag [AC11] negative control: a bootstrap that sleeps on the no-absolute-state-root branch fails the no-wait check (reported as waiting; ${LK_TIMING:-})" \
    lk_waited
  hh_assert "$tag [AC11] negative control: the same boot fails the no-wait check itself (lk_no_wait returns 1; ${LK_TIMING:-})" \
    test "$( (lk_no_wait) >/dev/null 2>&1; echo $?)" -eq 1

  hh_assert "$tag [AC11] negative control self-check: a missing spy log fails the no-wait check (fails closed)" \
    test "$( (LK_BOOTED="$LK_CAND"; LK_SLEEPS="$HH_TMPD/no-such-log"; lk_no_wait) >/dev/null 2>&1; echo $?)" -eq 1
  printf '\n/some/other/plugin/root\n' >"$HH_TMPD/foreign-sleep-calls"
  hh_assert "$tag [AC11] negative control self-check: a blank line and another root's line are not a lock-poll sleep of this root" \
    test "$( (LK_BOOTED="$LK_CAND"; LK_SLEEPS="$HH_TMPD/foreign-sleep-calls"; lk_no_wait) >/dev/null 2>&1; echo $?)" -eq 0
  hh_assert "$tag [AC11] negative control self-check: a spy that cannot be installed (no stubs directory, or a directory where the stub goes) fails closed" \
    test "$( (HH_STUBS="$HH_TMPD/no-such-stubs" lk_sleep_spy) >/dev/null 2>&1; echo $?)" -eq 1 \
    -a "$( (mkdir -p "$HH_TMPD/dir-stubs/sleep"; HH_STUBS="$HH_TMPD/dir-stubs" lk_sleep_spy) >/dev/null 2>&1; echo $?)" -eq 1
  hh_assert "$tag [AC11] negative control self-check: with no sub-second clock the label is marked as a whole-second clock" \
    test "$(lk_noclock_timing "$LK_CAND" 2>/dev/null | grep -c 'whole-second clock')" -eq 1
  hh_assert "$tag [AC11] negative control self-check: EPOCHREALTIME is the first clock (microseconds, date is not read)" \
    test "$(lk_clock_reading 1700000000.123456 2>/dev/null)" = "us 1700000000123456"
  hh_assert "$tag [AC11] negative control self-check: an all-digit date +%s%N is the second clock, read before date +%s (nanoseconds)" \
    test "$(lk_clock_reading 2>/dev/null)" = "ns 1700000000123456789"
}

# lk_homestate_case <label> <unset|empty|relative> <held|mode770> -- a bootstrap
# whose XDG_STATE_HOME is unset, empty or relative (so not absolute) while HOME
# is absolute: the state root falls back to $HOME/.local/state (hook-health.sh's
# rule), not to the pinned HH_STATE. Phase 1 links normally and creates
# $HOME/.local/state/cenci owner-only. Phase 2 puts the link back and makes that
# same directory unusable for the lock: "held" keeps a live-owned lock in it
# (the bootstrap waits out the lock and leaves the link alone), "mode770" makes
# the directory mode 770 (the bootstrap gives up at once). Either way the link
# is unchanged, so the lock really is looked for at $HOME/.local/state.
lk_homestate_case() {
  local sdir
  hh_setup "$LK_SHELL" "$1"
  lk_init
  sdir="$HH_HOME/.local/state"
  LK_LOCK="$sdir/cenci/link.lock"
  LK_CWD="$HH_TMPD/cwd"
  mkdir -p "$LK_CWD"
  case "$2" in
  unset) LK_WRAP=(env -u XDG_STATE_HOME) ;;
  empty) LK_ENV=(XDG_STATE_HOME=) ;;
  relative) LK_ENV=(XDG_STATE_HOME=relative/state) ;;
  esac
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_pushd "$LK_CWD" AC11 "XDG_STATE_HOME $2, absolute HOME" || return 0
  lk_boot "$LK_CAND"
  lk_popd AC11 "XDG_STATE_HOME $2, absolute HOME" || return 0
  hh_assert "$tag [AC11] XDG_STATE_HOME $2, absolute HOME: a newer bootstrap links normally, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC11] XDG_STATE_HOME $2: the state root is \$HOME/.local/state/cenci, created as a directory with mode 700" \
    test -n "$(find "$sdir/cenci" -prune -type d -perm 700 -print)"
  hh_assert "$tag [AC11] XDG_STATE_HOME $2: no link lock is left behind, and neither the pinned state dir nor the cwd got a cenci dir" \
    test ! -e "$LK_LOCK" -a ! -e "$HH_STATE/cenci" -a -z "$(ls -A "$LK_CWD")"
  ln -sfn "$LK_CUR" "$LK_DEST"
  if [ "$3" = held ]; then
    lk_hold AC11 "XDG_STATE_HOME $2: a live lock at \$HOME/.local/state/cenci/link.lock"
  else
    chmod 770 "$sdir/cenci"
  fi
  if ! lk_pushd "$LK_CWD" AC11 "XDG_STATE_HOME $2, phase 2"; then
    [ "$3" != held ] || lk_reap "$LK_HOLDER"
    return 0
  fi
  lk_timed_boot "$LK_CAND"
  if ! lk_popd AC11 "XDG_STATE_HOME $2, phase 2"; then
    [ "$3" != held ] || lk_reap "$LK_HOLDER"
    return 0
  fi
  local owner
  owner="$(cat "$LK_LOCK/owner" 2>/dev/null)"
  if [ "$3" = held ]; then
    lk_reap "$LK_HOLDER"
    hh_assert "$tag [AC11] XDG_STATE_HOME $2: a live lock held at \$HOME/.local/state/cenci/link.lock is respected (owner record still names the holder)" \
      test "${owner%% *}" = "$LK_HOLDER"
    hh_assert "$tag [AC11] XDG_STATE_HOME $2: the bootstrap waits on that lock, then gives up within 10s (${LK_TIMING:-})" \
      test "$LK_SECS" -ge 3 -a "$LK_SECS" -lt 10
    hh_assert "$tag [AC11] XDG_STATE_HOME $2: the link is left unchanged, exit 0" \
      test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
    hh_assert "$tag [AC11] XDG_STATE_HOME $2: exactly one 'could not acquire link lock; left <dest> unchanged' line is logged" \
      test "$(lk_count "could not acquire link lock; left $LK_DEST unchanged")" -eq 1
  else
    lk_unusable_asserts "XDG_STATE_HOME $2 with a mode 770 \$HOME/.local/state/cenci"
    hh_assert "$tag [AC11] XDG_STATE_HOME $2: no lock directory is created in the mode 770 \$HOME/.local/state/cenci" \
      test ! -e "$LK_LOCK"
  fi
}

# The cases below wait out (most of) the 5 s lock bound. They are functions so
# the loop can start them together with lk_bg; each makes its own hh_setup
# directory and reports only through hh_assert.

# A lock directory with no owner record (a bootstrap that died between mkdir
# and the write) is reclaimed once the bounded wait runs out.
lk_case_no_owner() {
  local t0 t1
  hh_setup "$LK_SHELL" lk-no-owner
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_lock
  lk_pre_lock AC10 "owner-less lock"
  hh_assert "$tag [AC10] precondition (owner-less lock): the lock directory has no owner record" \
    test ! -e "$LK_LOCK/owner"
  t0="$(date +%s)"
  lk_boot "$LK_CAND"
  t1="$(date +%s)"
  hh_assert "$tag [AC10] a lock directory without an owner record is reclaimed within the bound, then the bootstrap links" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes -a "$((t1 - t0))" -lt 10
  hh_assert "$tag [AC10] the owner-less lock directory is gone afterwards" \
    test ! -e "$LK_LOCK"
  # The reclaim is for the final wait attempt only: the wait is about 5 s, so a
  # 3 s lower bound (whole-second clock, so at least 2 s of real margin under
  # the wait) fails for a first-attempt reclaim without being flaky.
  hh_assert "$tag [AC10] an owner-less lock directory is not reclaimed at once: the bootstrap waited at least 3s" \
    test "$((t1 - t0))" -ge 3
  hh_assert "$tag [AC10] the owner-less reclaim logs exactly one 'reclaimed a stale link lock' line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 1
}

# A malformed owner record (not "<pid> <epoch>") is treated like a missing one.
lk_case_garbage_owner() {
  local t0 t1 garbage="garbage text, not a pid and an epoch"
  hh_setup "$LK_SHELL" lk-garbage-owner
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_lock
  printf '%s\n' "$garbage" >"$LK_LOCK/owner"
  lk_pre_lock AC10 "malformed-owner lock" "$garbage"
  t0="$(date +%s)"
  lk_boot "$LK_CAND"
  t1="$(date +%s)"
  hh_assert "$tag [AC10] a lock with a malformed owner record is reclaimed within the bound, then the bootstrap links" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes -a "$((t1 - t0))" -lt 10
  hh_assert "$tag [AC10] a malformed owner record is not reclaimed at once either: the bootstrap waited at least 3s" \
    test "$((t1 - t0))" -ge 3
  hh_assert "$tag [AC10] the lock directory with the malformed owner record is gone afterwards" \
    test ! -e "$LK_LOCK"
  hh_assert "$tag [AC10] the malformed-record reclaim logs exactly one 'reclaimed a stale link lock' line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 1
}

# An owner-less lock that gets a live, fresh owner record while the bootstrap
# waits is a held lock: it must not be taken over, even though it looked
# stale-by-absence a moment earlier. An owner-less lock is only reclaimed on the
# final wait attempt (about 5 s), and only when no valid owner record was seen
# during the wait, so the live owner stays in place until the bootstrap has
# exited: a takeover on that last attempt would link, log nothing and fail the
# assertions below.
lk_case_no_owner_then_live() {
  local t0 t1 bgpid epoch alive=0 bad=0 target owner
  hh_setup "$LK_SHELL" lk-no-owner-then-live
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_lock
  lk_pre_lock AC10 "owner-less lock before the holder appears"
  hh_assert "$tag [AC10] precondition (owner-less lock): the lock directory has no owner record yet" \
    test ! -e "$LK_LOCK/owner"
  lk_sleeper
  t0="$(date +%s)"
  lk_boot "$LK_CAND" "$HH_TMPD/bg-no-owner.out" &
  bgpid=$!
  sleep 1
  kill -0 "$bgpid" 2>/dev/null && alive=1
  epoch="$(date +%s)"
  printf '%s %s\n' "$LK_HOLDER" "$epoch" >"$LK_LOCK/owner"
  lk_pre_lock AC10 "the holder's record, written while the bootstrap waits" "$LK_HOLDER $epoch"
  hh_assert "$tag [AC10] precondition (the holder): $LK_HOLDER is a live process" \
    kill -0 "$LK_HOLDER"
  wait "$bgpid" || bad=1
  t1="$(date +%s)"
  target="$(readlink "$LK_DEST")"
  owner="$(cat "$LK_LOCK/owner" 2>/dev/null)"
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC10] the bootstrap was still waiting on the owner-less lock when the owner record appeared" \
    test "$alive" -eq 1
  hh_assert "$tag [AC10] a lock that gains a live, fresh owner while waited on is not taken over, not even on the final attempt: the link is unchanged, exit 0" \
    test "$bad" -eq 0 -a "$target" = "$LK_CUR"
  hh_assert "$tag [AC10] the waiting bootstrap runs out the bound and logs exactly one 'could not acquire link lock; left <dest> unchanged' line" \
    test "$((t1 - t0))" -ge 3 -a "$(lk_count "could not acquire link lock; left $LK_DEST unchanged")" -eq 1
  hh_assert "$tag [AC10] the live owner's record is still in place after the bootstrap exited (names the holder)" \
    test "$owner" = "$LK_HOLDER $epoch"
  hh_assert "$tag [AC10] a lock that is never taken over logs no reclaim line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 0
}

# A live, fresh lock that stays held leaves the link alone.
lk_case_timeout() {
  local t0 t1 owner
  hh_setup "$LK_SHELL" lk-timeout
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_hold AC11 "live, fresh lock"
  t0="$(date +%s)"
  lk_boot "$LK_CAND"
  t1="$(date +%s)"
  owner="$(cat "$LK_LOCK/owner" 2>/dev/null)"
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC11] a lock that stays held leaves the link unchanged, exit 0, within 10s" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes -a "$((t1 - t0))" -lt 10
  hh_assert "$tag [AC11] exactly one 'could not acquire link lock; left <dest> unchanged' line is logged" \
    test "$(lk_count "could not acquire link lock; left $LK_DEST unchanged")" -eq 1
  hh_assert "$tag [AC11] a live, fresh lock is never taken over: its owner record still names the holder" \
    test "${owner%% *}" = "$LK_HOLDER"
  hh_assert "$tag [AC11] the log-only lock timeout writes no hook-health record" \
    test ! -e "$HH_STORE"
  hh_assert "$tag [AC11] a lock that is never taken over logs no reclaim line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 0
}

# lk_sleep_spy -- a `sleep` first in PATH that appends the calling bootstrap's
# plugin root ($ROOT_VAR_NAME) to LK_SLEEPS, then runs the real sleep. The
# bootstrap's 0.1 s lock poll is its only external sleep, so a root listed in
# LK_SLEEPS is a bootstrap that has seen the lock held and is waiting on it.
lk_sleep_spy() {
  local real
  LK_SLEEPS="$HH_TMPD/sleep-calls"
  : >"$LK_SLEEPS" || return 1
  real="$(PATH=/usr/bin:/bin command -v sleep)"
  [ -n "$real" ] || return 1
  # shellcheck disable=SC2016 # single-quoted on purpose: the text is written into the stub
  printf '#!/bin/sh\necho "$%s" >>"%s"\nexec "%s" "$@"\n' "$ROOT_VAR_NAME" "$LK_SLEEPS" "$real" >"$HH_STUBS/sleep" || return 1
  chmod +x "$HH_STUBS/sleep" || return 1
}

# lk_await_polling <root>... -- succeeds once every root is in LK_SLEEPS (see
# lk_sleep_spy); fails after 3 s (30 polls of 0.1 s with the harness's own sleep).
lk_await_polling() {
  local n r all
  for ((n = 0; n < 30; n++)); do
    all=1
    for r in "$@"; do
      grep -qxF -e "$r" "$LK_SLEEPS" 2>/dev/null || all=0
    done
    [ "$all" -eq 0 ] || return 0
    sleep 0.1
  done
  return 1
}

# lk_dump_logs -- prints the bootstrap log and every background bootstrap's
# output, each line prefixed so that no dumped line can begin with FAIL.
lk_dump_logs() {
  local f
  for f in "$LK_LOG" "$HH_TMPD"/bg-*.out; do
    [ -e "$f" ] || continue
    echo "    --- $tag: $f"
    sed 's/^/    | /' "$f"
  done
}

# A waiter that read a valid owner record during its wait never takes over an
# owner-less lock on its final attempt: the lock may be a peer's live lock
# between its mkdir and its owner write (#1873). Here the holder's record is
# removed once the bootstrap is seen polling; it must give up, leave the link
# and the lock alone, and log no reclaim.
lk_case_owner_lost() {
  local t0 t1 bgpid unpolled=0 alive=0 bad=0
  hh_setup "$LK_SHELL" lk-owner-lost
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_sleep_spy
  lk_hold AC10 "live lock whose owner record is removed while a bootstrap waits"
  t0="$(date +%s)"
  lk_boot "$LK_CAND" "$HH_TMPD/bg-owner-lost.out" &
  bgpid=$!
  lk_await_polling "$LK_CAND" || unpolled=1
  rm -f "$LK_LOCK/owner"
  kill -0 "$bgpid" 2>/dev/null && alive=1
  wait "$bgpid" || bad=1
  t1="$(date +%s)"
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC10] precondition (owner record lost): the bootstrap was polling and still alive when the record was removed" \
    test "$unpolled" -eq 0 -a "$alive" -eq 1
  hh_assert "$tag [AC10] a lock whose record was seen and then lost is not taken over: the link is unchanged, exit 0" \
    test "$bad" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC10] the owner-less lock directory is left in place" \
    test -d "$LK_LOCK"
  hh_assert "$tag [AC10] the bootstrap runs out the bound (at least 3s) and logs exactly one 'could not acquire link lock; left <dest> unchanged' line" \
    test "$((t1 - t0))" -ge 3 -a "$(lk_count "could not acquire link lock; left $LK_DEST unchanged")" -eq 1
  hh_assert "$tag [AC10] no reclaim is logged" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 0
}

# When the owner write after a successful mkdir fails, the bootstrap removes the
# lock directory with rmdir, never rm -rf: a directory that is not empty (here
# another process's record, simulated by a mkdir stub that fills "owner") must
# survive. The stub makes the owner path a non-empty directory, so the write fails.
lk_case_owner_write_fails() {
  local real_mkdir
  hh_setup "$LK_SHELL" lk-owner-write-fails
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  real_mkdir="$(PATH=/usr/bin:/bin command -v mkdir)"
  # shellcheck disable=SC2016 # single-quoted on purpose: "$@" and $l expand in the stub
  printf '#!/bin/sh\n"%s" "$@" || exit\nfor a; do l=$a; done\ncase "$l" in */link.lock) "%s" -p "$l/owner/peer" && echo filled >"%s" ;; esac\n' \
    "$real_mkdir" "$real_mkdir" "$HH_TMPD/owner-filled" >"$HH_STUBS/mkdir"
  chmod +x "$HH_STUBS/mkdir"
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC10] precondition (failed owner write): the stub made the owner path a non-empty directory" \
    test -s "$HH_TMPD/owner-filled"
  hh_assert "$tag [AC10] a failed owner write leaves the link unchanged, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC10] a lock directory that is not empty is not removed after a failed owner write" \
    test -d "$LK_LOCK"
  hh_assert "$tag [AC10] exactly one 'could not acquire link lock; left <dest> unchanged' line is logged" \
    test "$(lk_count "could not acquire link lock; left $LK_DEST unchanged")" -eq 1
}

# Opening the record can succeed but writing it can fail. Limit only the
# bootstrap child and let printf see the error instead of killing the child.
# The limit also prevents writing a sleep log, so mark a poll with a directory.
lk_case_owner_write_error() {
  hh_setup "$LK_SHELL" lk-owner-write-error
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  # shellcheck disable=SC2016 # the variables expand in the stub
  printf '%s\n' '#!/bin/sh' 'mkdir -p "$TMPDIR/polled"' 'PATH=/usr/bin:/bin exec sleep "$@"' >"$HH_STUBS/sleep"
  chmod +x "$HH_STUBS/sleep"
  # shellcheck disable=SC2016 # the wrapper runs in a child shell
  LK_WRAP=("$HH_SHELL_PATH" -c 'trap "" XFSZ && ulimit -f 0 || exit 1; exec "$@"' sh)
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC10] the record was created but the write left it empty" \
    test -f "$LK_LOCK/owner" -a ! -s "$LK_LOCK/owner"
  hh_assert "$tag [AC10] a failed write leaves the link alone and exits 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC10] a bootstrap never waits for its own failed write" test ! -d "$HH_TMPD/polled"
}

# uutils 0.10.0 can report success to two simultaneous mkdir callers (#1878).
# Have the first lock mkdir report success without creating anything. Record
# exactly what the caller encountered, then delegate every retry to real mkdir.
lk_duplicate_mkdir_setup() {
  hh_setup "$LK_SHELL" "$1"
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  # shellcheck disable=SC2016 # the variables expand in the stub
  printf '%s\n' '#!/bin/sh' \
    'if [ "$1" = "$XDG_STATE_HOME/cenci/link.lock" ] && [ ! -e "$TMPDIR/duplicate" ]; then' \
    '  if [ -f "$1/owner" ]; then cat "$1/owner"; elif [ ! -e "$1" ]; then echo released; fi >"$TMPDIR/duplicate"' \
    '  exit 0' \
    'fi' \
    'PATH=/usr/bin:/bin exec mkdir "$@"' >"$HH_STUBS/mkdir"
  chmod +x "$HH_STUBS/mkdir"
}

# The winner has written its record and is still in the critical section.
lk_case_duplicate_mkdir() {
  local bgpid bad=0 fail0="$fail"
  lk_duplicate_mkdir_setup lk-duplicate-mkdir
  lk_sleep_spy
  lk_hold AC9 "a live peer whose mkdir also succeeded"
  lk_boot "$LK_CAND" "$HH_TMPD/bg-duplicate.out" &
  bgpid=$!
  hh_assert "$tag [AC9] after duplicate mkdir success the contender waits for the holder" \
    lk_await_polling "$LK_CAND"
  hh_assert "$tag [AC9] precondition: mkdir reported success for an occupied lock" \
    test "$(cat "$HH_TMPD/duplicate" 2>/dev/null)" = "$LK_HOLDER $LK_EPOCH"
  hh_assert "$tag [AC9] duplicate mkdir success leaves the live owner's record intact" \
    test "$(cat "$LK_LOCK/owner" 2>/dev/null)" = "$LK_HOLDER $LK_EPOCH"
  hh_assert "$tag [AC9] the contender leaves the link alone while the peer holds the lock" lk_kept
  rm -rf "$LK_LOCK"
  wait "$bgpid" || bad=1
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC9] the newer contender links after release and exits 0" \
    test "$bad" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC9] the contender releases its own lock" test ! -e "$LK_LOCK"
  [ "$fail" -eq "$fail0" ] || lk_dump_logs
}

# The winning peer may even finish and remove the directory before the
# second successful mkdir returns. The late caller still needs to compete.
lk_case_mkdir_after_release() {
  lk_duplicate_mkdir_setup lk-mkdir-after-release
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC9] precondition: mkdir reported success for a lock already gone" \
    test "$(cat "$HH_TMPD/duplicate" 2>/dev/null)" = released
  hh_assert "$tag [AC9] the late contender retries, links and exits 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC9] losing the directory during acquisition is silent" hh_silent
  hh_assert "$tag [AC9] the late contender leaves no lock" test ! -e "$LK_LOCK"
}

# AC9: a live lock holder blocks three concurrent bootstraps (2.30.4, 2.65.0,
# 2.40.0), then the newest wins. The wait bound is set in whole seconds
# (date +%s plus 5), so a waiter really waits 4.0 to 5.0 s from its first poll.
# The case used to hold the lock for a fixed 1 s after starting the bootstraps
# and used up part of that budget before the release, leaving about 3 to 4 s for
# three critical sections in a row, which a stalled CI runner could not always
# meet. It now releases as soon as the sleep spy has seen all three polling, and
# dumps the logs when an assertion fails (a give-up and a take-over differ in
# the log).
lk_case_lock_held() {
  local ra rb rc pids="" p r unpolled=0 exited=0 bad=0 owner held_target fail0="$fail"
  hh_setup "$LK_SHELL" lk-lock-held
  lk_init
  lk_link cur 2.0.0 "cenci 2.0.0"
  lk_sleep_spy
  ra="$(lk_root a 2.30.4)"
  rb="$(lk_root b 2.65.0)"
  rc="$(lk_root c 2.40.0)"
  lk_hold AC9 "the lock the three bootstraps contend for"
  for r in "$ra" "$rb" "$rc"; do
    lk_boot "$r" "$HH_TMPD/bg-${r##*/}.out" &
    pids="$pids $!"
  done
  lk_await_polling "$ra" "$rb" "$rc" || unpolled=1
  hh_assert "$tag [AC9] precondition: all three bootstraps (2.30.4, 2.65.0, 2.40.0) were seen polling the lock within 3s" \
    test "$unpolled" -eq 0
  if [ "$unpolled" -eq 0 ]; then
    held_target="$(readlink "$LK_DEST")"
    # Still waiting on the lock, not finished or never started: every bootstrap
    # is alive and the holder's record is intact right before the release.
    for p in $pids; do
      kill -0 "$p" 2>/dev/null || exited=1
    done
    owner="$(cat "$LK_LOCK/owner" 2>/dev/null)"
    rm -rf "$LK_LOCK"
  fi
  # Without the release each bootstrap gives up on its own after about 5 s, so
  # a failed precondition still ends here instead of hanging.
  for p in $pids; do
    wait "$p" || bad=1
  done
  lk_reap "$LK_HOLDER"
  if [ "$unpolled" -eq 0 ]; then
    hh_assert "$tag [AC9] the three bootstraps are all still running (waiting on the lock) when it is released" \
      test "$exited" -eq 0
    hh_assert "$tag [AC9] the holder's owner record is intact right before the release" \
      test "$owner" = "$LK_HOLDER $LK_EPOCH"
    hh_assert "$tag [AC9] while a live process holds the link lock, no bootstrap changes the link" \
      test "$held_target" = "$LK_CUR"
    hh_assert "$tag [AC9] the three concurrent bootstraps (2.30.4, 2.65.0, 2.40.0) all exit 0 once the lock is released" \
      test "$bad" -eq 0
    hh_assert "$tag [AC9] after the release the link points at the highest version's binary (2.65.0)" \
      test "$(readlink "$LK_DEST")" = "$(lk_bin "$rb" 2.65.0)"
    hh_assert "$tag [AC9] no link lock is left behind after the bootstraps finish" \
      test ! -e "$LK_LOCK"
  fi
  [ "$fail" -eq "$fail0" ] || lk_dump_logs
}

# A --version first line with characters outside [A-Za-z0-9._+:/ -] that is
# longer than 64 characters once filtered, and what the log must show for it:
# the "cenci " prefix stripped, the odd characters dropped, 64 characters kept.
LK_NOISY='junk!@#*;()=<>[]{}~^&|?,.0123456789.abcdefghijklmnopqrstuvwxyz.ABCDEFGHIJKLMNOPQRSTUVWXYZ'
LK_NOISY_LOGGED='junk.0123456789.abcdefghijklmnopqrstuvwxyz.ABCDEFGHIJKLMNOPQRSTU'

# A multi-line --version output: only its first line may reach the log. Lines 2
# and 3 use only characters the log filter keeps, so they would show up if they
# were not cut off first.
LK_MULTI='cenci 2.x-dev-extra
second line LEAKTWO
third line LEAKTHREE'
LK_MULTI_LOGGED='2.x-dev-extra'

# lk_load_stop -- kills and reaps the busy loops repeat mode started.
LK_LOAD_PIDS=""
lk_load_stop() {
  local p
  for p in $LK_LOAD_PIDS; do
    kill "$p" 2>/dev/null
    wait "$p" 2>/dev/null
  done
  LK_LOAD_PIDS=""
}

# Repeat mode (CENCI_TEST_LINK_LOCK_REPEAT, see the top of this file): only the
# AC9 case runs, REPEAT times per shell, beside LOAD busy loops that are killed
# before the suite exits. A missing shell fails the run (a repeat run that
# skipped dash would pass for a proof it is not). A passing iteration removes its
# case directory at once (each copies the plugin root four times); a failing one
# is removed with the rest of $TMP when the suite exits, so its logs are in the output.
if [ -n "$LK_REPEAT" ]; then
  echo "repeat mode: only the AC9 case runs, $LK_REPEAT time(s) per shell, $LK_LOAD busy loop(s) (CENCI_TEST_LINK_LOCK_REPEAT/_LOAD set)"
  trap 'lk_load_stop; rm -rf "$TMP"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  for ((lk_i = 0; lk_i < LK_LOAD; lk_i++)); do
    (while :; do :; done) &
    LK_LOAD_PIDS="$LK_LOAD_PIDS $!"
  done
  for LK_SHELL in bash dash; do
    if ! command -v "$LK_SHELL" >/dev/null 2>&1; then
      echo "FAIL - $LK_SHELL not found; repeat mode runs the AC9 case under both bash and dash"
      fail=$((fail + 1))
      continue
    fi
    for ((lk_i = 1; lk_i <= LK_REPEAT; lk_i++)); do
      tag="[$LK_SHELL][$CLIENT][repeat $lk_i/$LK_REPEAT]"
      lk_fail0="$fail"
      lk_case_lock_held
      [ "$fail" -ne "$lk_fail0" ] || rm -rf "${HH_ROOT%/root}"
    done
  done
  lk_load_stop
  echo
  echo "passed: $pass  failed: $fail"
  [ "$fail" -eq 0 ]
  exit $?
fi

for LK_SHELL in bash dash; do
  if ! command -v "$LK_SHELL" >/dev/null 2>&1; then
    echo "SKIP - $LK_SHELL not found; skipping its link-version cases"
    continue
  fi
  tag="[$LK_SHELL][$CLIENT]"

  # --- AC1: a newer plugin re-points the link -------------------------------
  lk_vs lk-newer 2.30.4 2.65.0
  hh_assert "$tag [AC1] a 2.65.0 bootstrap re-points a link to a 2.30.4 binary at its own binary, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC1] the re-point logs 'linked cenci at <dest>'" \
    test "$(lk_count "linked cenci at $LK_DEST")" -eq 1

  # --- AC2: an older plugin keeps the link and logs exactly one line --------
  lk_vs lk-older 2.65.0 2.30.4
  hh_assert "$tag [AC2] a 2.30.4 bootstrap leaves a link to a 2.65.0 binary unchanged, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC2] exactly one 'kept cenci 2.65.0 at <dest>; this plugin is 2.30.4' line is logged" \
    test "$(lk_count "kept cenci 2.65.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1
  hh_assert "$tag [AC2] a kept link logs no 'linked cenci' line" \
    test "$(lk_count "linked cenci at")" -eq 0

  # --- AC3: the same version from a different root counts as newer-or-equal --
  lk_vs lk-equal 2.65.0 2.65.0
  hh_assert "$tag [AC3] an equal-version bootstrap from another root re-points the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  # --- AC4: a dangling link is replaced -------------------------------------
  hh_setup "$LK_SHELL" lk-dangling
  lk_init
  lk_link gone 2.99.0 "cenci 2.99.0"
  rm -rf "$(dirname "$LK_CUR")"
  lk_cand 2.30.4
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC4] a dangling link is replaced by a link to the bootstrap's own binary, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  # --- AC6: no marker on the current target -> its --version decides --------
  hh_setup "$LK_SHELL" lk-version-fallback
  lk_init
  lk_link cur "" "cenci 2.65.0"
  lk_cand 2.30.4
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC6] a current target without a marker prints 'cenci 2.65.0' and an older bootstrap keeps the link" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC6] the kept line names the version read from --version" \
    test "$(lk_count "kept cenci 2.65.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1

  # --- AC6: a valid semver marker is read first; --version is not consulted ---
  # Every stub here prints a --version that DISAGREES with its marker, so a
  # reader that ran --version first would decide differently, and the shared
  # call log shows --version never ran for a binary with a valid marker.
  hh_setup "$LK_SHELL" lk-marker-first-current-high
  lk_init
  lk_record_calls
  lk_link cur 2.65.0 "cenci 2.10.0"
  lk_cand 2.30.4
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC6] a current marker 2.65.0 beats its 'cenci 2.10.0' --version: a 2.30.4 bootstrap keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC6] the kept line names the marker's 2.65.0, not the --version output" \
    test "$(lk_count "kept cenci 2.65.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1
  hh_assert "$tag [AC6] a valid marker means the current target's --version is never run" \
    test "$(lk_ran_version && echo ran)" != ran -a "$(lk_no_calls && echo none)" = none

  hh_setup "$LK_SHELL" lk-marker-first-current-low
  lk_init
  lk_record_calls
  lk_link cur 2.10.0 "cenci 2.99.0"
  lk_cand 2.30.4
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC6] a current marker 2.10.0 beats its 'cenci 2.99.0' --version: a 2.30.4 bootstrap re-points the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC6] a valid current marker means no --version is run" \
    test "$(lk_no_calls && echo none)" = none

  hh_setup "$LK_SHELL" lk-marker-first-candidate-high
  lk_init
  lk_record_calls
  lk_link cur 2.40.0 "cenci 2.40.0"
  lk_cand 2.65.0 2.65.0 "cenci 2.10.0"
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC6] a candidate marker 2.65.0 beats its 'cenci 2.10.0' --version: it replaces a 2.40.0 link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC6] a valid candidate marker means no --version is run" \
    test "$(lk_no_calls && echo none)" = none

  hh_setup "$LK_SHELL" lk-marker-first-candidate-low
  lk_init
  lk_record_calls
  lk_link cur 2.40.0 "cenci 2.40.0"
  lk_cand 2.30.4 2.30.4 "cenci 2.99.0"
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC6] a candidate marker 2.30.4 beats its 'cenci 2.99.0' --version: a 2.40.0 link is kept, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC6] the kept line names the candidate marker's 2.30.4" \
    test "$(lk_count "kept cenci 2.40.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1
  hh_assert "$tag [AC6] a valid candidate marker means no --version is run" \
    test "$(lk_no_calls && echo none)" = none

  # --- AC7: an unparseable current version keeps a working link -------------
  hh_setup "$LK_SHELL" lk-unparseable-current
  lk_init
  lk_link cur "" "cenci dev"
  lk_cand 2.65.0
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC7] a dev-build current target (no marker, 'cenci dev') is kept even by a newer bootstrap, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC7] one 'kept cenci at <dest>: unparseable version' line names both raw values" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current 'dev', this plugin '2.65.0')")" -eq 1
  hh_assert "$tag [AC7] the log-only unparseable-current path writes no hook-health record" \
    test ! -e "$HH_STORE"

  # --- Edge: an unparseable candidate never replaces a working link ---------
  # The candidate keeps a valid plugin.json but its binary carries a fallback
  # marker and prints 'cenci dev'; the curl stub fails the download, so
  # adopt_fallback_binary keeps the existing executable.
  hh_setup "$LK_SHELL" lk-unparseable-candidate
  lk_init
  lk_record_calls
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0 "fallback:$HH_STUBS/elsewhere" "cenci dev"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a candidate whose version cannot be parsed never replaces a working link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [edge] one 'kept cenci at <dest>: unparseable version' line names the current and candidate values" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '2.30.4', this plugin 'dev')")" -eq 1
  hh_assert "$tag [edge] the log-only unparseable-candidate path writes no hook-health record" \
    test ! -e "$HH_STORE"
  # Control for the no-binary-run assertions below: with a working link the
  # unparseable candidate's --version is read, and the stub's call log shows it.
  hh_assert "$tag [edge] control: reading a working link's candidate runs its --version (the stub call log records it)" \
    lk_ran_version

  # AC4/edge, no binary run: a missing, dangling, directory or non-executable
  # link is replaced without running any binary to read a version. The
  # candidate carries a fallback marker, so reading it would run --version.
  hh_setup "$LK_SHELL" lk-unparseable-candidate-dangling
  lk_init
  lk_record_calls
  lk_link gone 2.30.4 "cenci 2.30.4"
  rm -rf "$(dirname "$LK_CUR")"
  lk_cand 2.65.0 "fallback:$HH_STUBS/elsewhere" "cenci dev"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a candidate whose version cannot be parsed still replaces a dangling link" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [edge] replacing a dangling link runs no binary to read a version" \
    lk_no_calls

  hh_setup "$LK_SHELL" lk-unparseable-candidate-missing
  lk_init
  lk_record_calls
  lk_cand 2.65.0 "fallback:$HH_STUBS/elsewhere" "cenci dev"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a candidate whose version cannot be parsed still creates a missing link" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [edge] creating a missing link runs no binary to read a version" \
    lk_no_calls

  # --- Edge: a fallback binary is compared by its real --version ------------
  hh_setup "$LK_SHELL" lk-fallback-older
  lk_init
  lk_link cur 2.40.0 "cenci 2.40.0"
  lk_cand 2.65.0 "fallback:$HH_STUBS/elsewhere" "cenci 2.30.4"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a fallback binary printing 2.30.4 does not replace 2.40.0 although plugin.json says 2.65.0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [edge] the kept line carries the fallback binary's real version" \
    test "$(lk_count "kept cenci 2.40.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1

  hh_setup "$LK_SHELL" lk-fallback-newer
  lk_init
  lk_link cur 2.40.0 "cenci 2.40.0"
  lk_cand 2.30.4 "fallback:$HH_STUBS/elsewhere" "cenci 2.50.0"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a fallback binary printing 2.50.0 replaces 2.40.0 although plugin.json says 2.30.4" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  # --- Edge: a symlink to a directory is replaced, nothing lands inside -----
  hh_setup "$LK_SHELL" lk-dir-target
  lk_init
  lk_record_calls
  LK_CUR="$HH_HOME/.local/dirtarget"
  mkdir -p "$LK_CUR"
  ln -s "$LK_CUR" "$LK_DEST"
  lk_cand 2.65.0 ""
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a link to a directory is replaced by a link to the bootstrap's own binary, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [edge] no link is created inside the directory the old link pointed at" \
    test -z "$(ls -A "$LK_CUR")"
  hh_assert "$tag [edge] replacing a link to a directory runs no binary to read a version" \
    lk_no_calls

  # --- Edge: a link to an existing but non-executable file counts as broken -
  # Even with a newer marker beside it, the target is replaced, and neither it
  # nor the (marker-less, so --version-reading) candidate binary is run.
  hh_setup "$LK_SHELL" lk-nonexec-target
  lk_init
  lk_record_calls
  lk_link nonexec 2.99.0 "cenci 2.99.0"
  chmod -x "$LK_CUR"
  cp "$LK_CUR" "$HH_STUBS/nonexec-original"
  lk_cand 2.65.0 ""
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a link to a non-executable file is replaced by a link to the bootstrap's own binary, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [edge] the replaced link logs 'linked cenci at <dest>' and no 'kept cenci' line" \
    test "$(lk_count "linked cenci at $LK_DEST")" -eq 1 -a "$(lk_count "kept cenci")" -eq 0
  hh_assert "$tag [edge] the old non-executable target file is left as it was" \
    test -f "$LK_CUR" -a ! -x "$LK_CUR" -a "$(cmp -s "$HH_STUBS/nonexec-original" "$LK_CUR" && echo same)" = same
  hh_assert "$tag [edge] replacing a link to a non-executable file runs no binary to read a version" \
    lk_no_calls

  # --- Edge: a relative link target is resolved against ~/.local/bin --------
  hh_setup "$LK_SHELL" lk-relative
  lk_init
  lk_target t 2.65.0 "cenci 2.65.0" >/dev/null
  ln -s ../t/cenci "$LK_DEST"
  LK_CUR="../t/cenci"
  lk_cand 2.30.4
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] an older bootstrap keeps a relative link (../t/cenci) to a 2.65.0 binary" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [edge] the relative target's marker was read: one 'kept cenci 2.65.0' line, not 'unparseable'" \
    test "$(lk_count "kept cenci 2.65.0 at $LK_DEST; this plugin is 2.30.4")" -eq 1

  # --- AC8: pre-release ordering follows semver 2.0 -------------------------
  lk_vs lk-pre-rc1-vs-release 2.65.0 2.65.0-rc.1
  hh_assert "$tag [AC8] 2.65.0-rc.1 does not replace a link to 2.65.0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes

  lk_vs lk-pre-release-vs-rc1 2.65.0-rc.1 2.65.0
  hh_assert "$tag [AC8] 2.65.0 replaces a link to 2.65.0-rc.1" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  lk_vs lk-pre-rc10-vs-rc2 2.65.0-rc.2 2.65.0-rc.10
  hh_assert "$tag [AC8] 2.65.0-rc.10 replaces a link to 2.65.0-rc.2 (numeric identifiers compare as numbers)" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  lk_vs lk-pre-rc2-vs-rc10 2.65.0-rc.10 2.65.0-rc.2
  hh_assert "$tag [AC8] 2.65.0-rc.2 does not replace a link to 2.65.0-rc.10" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes

  lk_vs lk-pre-build-metadata 2.65.0 2.65.0+abc
  hh_assert "$tag [AC8] build metadata is ignored: 2.65.0+abc and 2.65.0 are equal, so the link is re-pointed" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  # --- AC9: a live lock holder blocks every bootstrap, then the newest wins -
  lk_case_lock_held
  lk_case_duplicate_mkdir
  lk_case_mkdir_after_release

  # --- AC10: a stale lock is reclaimed, then the bootstrap links normally ---
  hh_setup "$LK_SHELL" lk-stale-dead-pid
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  : &
  lk_dead=$!
  wait "$lk_dead"
  lk_epoch="$(date +%s)"
  lk_lock "$lk_dead" "$lk_epoch"
  lk_pre_lock AC10 "dead-pid lock" "$lk_dead $lk_epoch"
  hh_assert "$tag [AC10] precondition (dead-pid lock): the recorded owner pid $lk_dead is really dead" \
    test "$(kill -0 "$lk_dead" 2>/dev/null && echo alive || echo dead)" = dead
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC10] a lock owned by a dead pid is reclaimed and the bootstrap links, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC10] the reclaimed lock directory is gone afterwards" \
    test ! -e "$LK_LOCK"
  hh_assert "$tag [AC10] the dead-pid reclaim logs exactly one 'reclaimed a stale link lock' line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 1

  hh_setup "$LK_SHELL" lk-stale-old
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_hold AC10 "60s-old lock held by a live pid" -60
  lk_boot "$LK_CAND"
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC10] a lock whose owner record is 60s old is reclaimed even for a live pid, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC10] the reclaimed 60s-old lock directory is gone afterwards" \
    test ! -e "$LK_LOCK"
  hh_assert "$tag [AC10] the 60s-old reclaim logs exactly one 'reclaimed a stale link lock' line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 1

  # An owner record dated far in the future (a clock set back, or a corrupt
  # record) is stale even though its pid is alive: the bootstrap reclaims it at
  # once instead of waiting out the 5 s bound for a lock that would not age out.
  hh_setup "$LK_SHELL" lk-future-owner
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_hold AC10 "lock dated 600s in the future held by a live pid" 600
  lk_timed_boot "$LK_CAND"
  lk_reap "$LK_HOLDER"
  hh_assert "$tag [AC10] a lock whose owner record is 600s in the future is reclaimed even for a live pid: linked, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC10] the future-dated lock is reclaimed promptly (no lock-poll sleep from this root; ${LK_TIMING:-})" \
    lk_no_wait
  hh_assert "$tag [AC10] the reclaimed future-dated lock directory is gone afterwards" \
    test ! -e "$LK_LOCK"
  hh_assert "$tag [AC10] the future-dated reclaim logs exactly one 'reclaimed a stale link lock' line" \
    test "$(lk_count "reclaimed a stale link lock")" -eq 1

  # --- AC10/AC11: the cases that wait out the 5 s lock bound ----------------
  # Each has its own hh_setup directory and none depends on another, so they run
  # concurrently in background subshells (see lk_bg) and their results are
  # replayed in this order: one wait instead of five in a row.
  lk_bg lk_case_no_owner
  lk_bg lk_case_garbage_owner
  lk_bg lk_case_no_owner_then_live
  lk_bg lk_case_timeout
  lk_bg lk_case_owner_lost
  # (the unset case holds a live lock, so it waits out the 5 s bound; the other
  # two homestate cases prove the same location through an at-once refusal)
  lk_bg lk_homestate_case lk-homestate-unset unset held
  lk_bg_wait

  lk_case_owner_write_fails
  lk_case_owner_write_error

  # The state root directory is created owner-only when it does not exist yet.
  hh_setup "$LK_SHELL" lk-root-created
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  hh_assert "$tag [AC11] precondition: <state>/cenci does not exist before the bootstrap" \
    test ! -e "$HH_STATE/cenci"
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC11] a bootstrap with no <state>/cenci links, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC11] the bootstrap creates <state>/cenci as a directory with mode 700" \
    test -n "$(find "$HH_STATE/cenci" -prune -type d -perm 700 -print)"
  hh_assert "$tag [AC11] no link lock is left behind in the created <state>/cenci" \
    test ! -e "$LK_LOCK"

  # --- AC9/AC11: the owner record is "<pid> <epoch>", written while holding ---
  # A PATH-shadowed ln copies the owner file while the lock is held (ln runs
  # inside the critical section), then runs the real ln.
  hh_setup "$LK_SHELL" lk-owner-record
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  lk_real_ln="$(PATH=/usr/bin:/bin command -v ln)"
  # shellcheck disable=SC2016 # single-quoted on purpose: "$@" expands in the stub
  printf '#!/bin/sh\ncp "%s/owner" "%s" 2>/dev/null\nexec "%s" "$@"\n' \
    "$LK_LOCK" "$HH_TMPD/owner-captured" "$lk_real_ln" >"$HH_STUBS/ln"
  chmod +x "$HH_STUBS/ln"
  lk_t0="$(date +%s)"
  lk_boot "$LK_CAND"
  lk_t1="$(date +%s)"
  lk_captured="$(cat "$HH_TMPD/owner-captured" 2>/dev/null)"
  hh_assert "$tag [AC9] the stubbed ln delegates to the real ln: the bootstrap links normally, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes
  hh_assert "$tag [AC9] the owner record held during the critical section is exactly '<pid> <epoch>'" \
    test -n "$(printf '%s\n' "$lk_captured" | grep -E '^[0-9]+ [0-9]+$')"
  hh_assert "$tag [AC9] the owner record's pid is a positive integer" \
    test "${lk_captured%% *}" -gt 0
  hh_assert "$tag [AC9] the owner record's epoch is the bootstrap's own clock reading (within 2s of the run)" \
    test "${lk_captured##* }" -ge "$((lk_t0 - 2))" -a "${lk_captured##* }" -le "$((lk_t1 + 2))"
  hh_assert "$tag [AC9] the lock is released after the run" \
    test ! -e "$LK_LOCK"

  # --- AC11: an unusable state root makes the lock unavailable, at once -----
  # The lock lives under <state>/cenci, which must be a real directory owned by
  # the uid and not group/other-writable (hook-health.sh's rule). A root that
  # fails that is not waited on: the link is left alone and one line is logged.
  # (A directory owned by another uid needs root to build: its case below runs
  # only when the suite runs as uid 0 and is otherwise reported as skipped.)
  hh_setup "$LK_SHELL" lk-root-symlink
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  mkdir -p "$HH_STATE/elsewhere"
  chmod 700 "$HH_STATE/elsewhere"
  ln -s "$HH_STATE/elsewhere" "$HH_STATE/cenci"
  lk_timed_boot "$LK_CAND"
  lk_unusable_asserts "a symlinked <state>/cenci"
  hh_assert "$tag [AC11] a symlinked <state>/cenci: nothing is created through the symlink" \
    test -z "$(ls -A "$HH_STATE/elsewhere")"

  hh_setup "$LK_SHELL" lk-root-regular-file
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  printf 'plain file\n' >"$HH_STATE/cenci"
  lk_timed_boot "$LK_CAND"
  lk_unusable_asserts "a regular file at <state>/cenci"
  hh_assert "$tag [AC11] a regular file at <state>/cenci: it is left unchanged and nothing else is created in <state>" \
    test "$(cat "$HH_STATE/cenci")" = "plain file" -a "$(ls -A "$HH_STATE")" = "cenci"

  if [ "$(id -u)" -eq 0 ]; then
    hh_setup "$LK_SHELL" lk-root-foreign-owner
    lk_init
    lk_link cur 2.30.4 "cenci 2.30.4"
    lk_cand 2.65.0
    mkdir -p "$HH_STATE/cenci"
    chmod 700 "$HH_STATE/cenci"
    chown 65534 "$HH_STATE/cenci"
    lk_timed_boot "$LK_CAND"
    lk_unusable_asserts "a <state>/cenci owned by another uid"
    hh_assert "$tag [AC11] a <state>/cenci owned by another uid: no lock directory is created inside it" \
      test ! -e "$LK_LOCK"
  else
    echo "SKIP - not running as root; the chown variant of the '<state>/cenci owned by another uid' case is skipped in this run (the id-stub variant below runs as any uid)"
  fi

  # The same "not owned by the uid" refusal without root: the bootstrap takes the
  # uid from `id -u` and tests the directory with `find -user <uid>`, so an `id`
  # first in PATH that reports another uid makes the real, owner-only directory
  # look foreign. That `id` stub is the only thing shadowed.
  hh_setup "$LK_SHELL" lk-root-foreign-uid-stub
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  mkdir -p "$HH_STATE/cenci"
  chmod 700 "$HH_STATE/cenci"
  printf '#!/bin/sh\necho %s\n' "$(($(id -u) + 1))" >"$HH_STUBS/id"
  chmod +x "$HH_STUBS/id"
  lk_timed_boot "$LK_CAND"
  lk_unusable_asserts "a <state>/cenci whose owner differs from \`id -u\` (id stub)"
  hh_assert "$tag [AC11] a <state>/cenci whose owner differs from \`id -u\` (id stub): no lock directory is created inside it" \
    test ! -e "$LK_LOCK"

  for lk_mode in 777 770; do
    hh_setup "$LK_SHELL" "lk-root-mode-$lk_mode"
    lk_init
    lk_link cur 2.30.4 "cenci 2.30.4"
    lk_cand 2.65.0
    mkdir -p "$HH_STATE/cenci"
    chmod "$lk_mode" "$HH_STATE/cenci"
    lk_timed_boot "$LK_CAND"
    lk_unusable_asserts "a mode $lk_mode <state>/cenci"
    hh_assert "$tag [AC11] a mode $lk_mode <state>/cenci: no lock directory is created inside it" \
      test ! -e "$LK_LOCK"
  done

  lk_relhome_case lk-relhome-empty-xdg ""
  lk_relhome_case lk-relhome-relative-xdg "relative/state"
  lk_relhome_wait_control

  # --- AC11: with no absolute XDG_STATE_HOME the root is $HOME/.local/state ---
  # (lk-homestate-unset, which holds a live lock and waits out the 5 s bound,
  # runs with the other wait-out cases above)
  lk_homestate_case lk-homestate-empty empty mode770
  lk_homestate_case lk-homestate-relative relative mode770

  # --- Failed ln: the link stays, one line is logged, the lock is released ---
  # A failing ln first in PATH fails whatever uid the suite runs as.
  hh_setup "$LK_SHELL" lk-ln-fails
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0
  printf '#!/bin/sh\nexit 1\n' >"$HH_STUBS/ln"
  chmod +x "$HH_STUBS/ln"
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC1] a failed ln leaves the link unchanged and the bootstrap exits 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC1] a failed ln logs exactly one 'could not link cenci at <dest>' line and no 'linked cenci' line" \
    test "$(lk_count "could not link cenci at $LK_DEST")" -eq 1 -a "$(lk_count "linked cenci at")" -eq 0
  hh_assert "$tag [AC1] a failed ln still releases the link lock" \
    test ! -e "$LK_LOCK"
  hh_assert "$tag [AC1] the log-only failed-ln path writes no hook-health record" \
    test ! -e "$HH_STORE"

  # --- Accepted version grammar: MAJOR.MINOR.PATCH[-pre][+build], numeric ----
  lk_unparse leading-v v2.65.0 edge
  lk_unparse two-fields 2.65 edge
  lk_unparse four-fields 2.65.0.1 edge

  # --- Comparator edge rules --------------------------------------------------
  lk_unparse core-leading-zero 2.065.0 edge
  lk_unparse core-19-digits 2.65.1234567890123456789 edge
  lk_unparse pre-leading-zero 2.65.0-rc.01 edge

  lk_vs lk-core-18-digits 2.30.4 2.65.123456789012345678
  hh_assert "$tag [edge] an 18-digit core field is accepted: it outranks 2.30.4, so the link is re-pointed" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  lk_vs lk-pre-alpha-vs-beta 2.65.0-beta 2.65.0-alpha
  hh_assert "$tag [edge] 2.65.0-alpha does not replace a link to 2.65.0-beta (alphanumeric identifiers compare in ASCII order)" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes

  lk_vs lk-pre-beta-vs-alpha 2.65.0-alpha 2.65.0-beta
  hh_assert "$tag [edge] 2.65.0-beta replaces a link to 2.65.0-alpha (alphanumeric identifiers compare in ASCII order)" \
    test "$HH_RC" -eq 0 -a "$(lk_linked && echo yes)" = yes

  # --- Unparseable log value: first line, prefix stripped, filtered, cut -----
  hh_setup "$LK_SHELL" lk-log-sanitize-current
  lk_init
  lk_link cur "" "cenci $LK_NOISY"
  lk_cand 2.65.0
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC7] a current --version line with odd characters keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC7] the logged current value is the prefix-stripped line, odd characters dropped, cut to 64 characters" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '$LK_NOISY_LOGGED', this plugin '2.65.0')")" -eq 1

  hh_setup "$LK_SHELL" lk-log-sanitize-candidate
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0 "" "cenci $LK_NOISY"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a candidate --version line with odd characters keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [edge] the logged candidate value is the prefix-stripped line, odd characters dropped, cut to 64 characters" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '2.30.4', this plugin '$LK_NOISY_LOGGED')")" -eq 1

  hh_setup "$LK_SHELL" lk-log-unknown
  lk_init
  LK_CUR="$HH_HOME/.local/silent/cenci"
  mkdir -p "${LK_CUR%/*}"
  printf '#!/bin/sh\nexit 0\n' >"$LK_CUR"
  chmod +x "$LK_CUR"
  ln -s "$LK_CUR" "$LK_DEST"
  lk_cand 2.65.0
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC7] a current binary whose --version prints nothing keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC7] a --version that prints nothing is logged as 'unknown'" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current 'unknown', this plugin '2.65.0')")" -eq 1

  hh_setup "$LK_SHELL" lk-log-multiline-current
  lk_init
  lk_link cur "" "$LK_MULTI"
  lk_cand 2.65.0
  lk_boot "$LK_CAND"
  hh_assert "$tag [AC7] a multi-line current --version output keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [AC7] the logged current value is built from the first --version line only" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '$LK_MULTI_LOGGED', this plugin '2.65.0')")" -eq 1
  hh_assert "$tag [AC7] text from the second and third --version lines is absent from the log" \
    test "$(lk_count "LEAKTWO")" -eq 0 -a "$(lk_count "LEAKTHREE")" -eq 0

  hh_setup "$LK_SHELL" lk-log-multiline-candidate
  lk_init
  lk_link cur 2.30.4 "cenci 2.30.4"
  lk_cand 2.65.0 "" "$LK_MULTI"
  lk_boot "$LK_CAND"
  hh_assert "$tag [edge] a multi-line candidate --version output keeps the link, exit 0" \
    test "$HH_RC" -eq 0 -a "$(lk_kept && echo yes)" = yes
  hh_assert "$tag [edge] the logged candidate value is built from the first --version line only" \
    test "$(lk_count "kept cenci at $LK_DEST: unparseable version (current '2.30.4', this plugin '$LK_MULTI_LOGGED')")" -eq 1
  hh_assert "$tag [edge] text from the second and third --version lines is absent from the log" \
    test "$(lk_count "LEAKTWO")" -eq 0 -a "$(lk_count "LEAKTHREE")" -eq 0
done

# --- Client-specific cases ---------------------------------------------------
#
# A caller may define client_extra_cases before sourcing this file to add
# cases that exist for one client only (Claude: hooks.json/status.sh; Codex:
# external runtime storage). They run with every hh_* helper above, add to
# pass/fail, and land in the one summary below.
if declare -F client_extra_cases >/dev/null 2>&1; then
  client_extra_cases
fi

echo
echo "passed: $pass  failed: $fail"
[ "$fail" -eq 0 ]
