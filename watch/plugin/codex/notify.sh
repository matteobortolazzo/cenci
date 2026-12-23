#!/bin/sh
# cenci notify wrapper (Codex) — resolves a working cenci binary and
# forwards this hook event to it.
#
# Covers the SessionStart race: bootstrap.sh runs detached from the
# SessionStart hook, so the first hook events of a session can fire before
# it has finished (or even started) installing the runtime binary —
# on a genuinely fresh container, the runtime binary does not exist
# yet no matter what bootstrap.sh eventually does. Resolution order: the
# runtime binary first (the common case once bootstrap has run), then
# an existing plugin-local binary for upgrades from older releases, then
# the shared resolver (../lib/resolve-bin.sh) for every other known
# location. Hooks stay silent by design; when nothing resolves, this records
# a `missing-binary` hook-health record (../lib/hook-health.sh, #1239), then
# exits 0 with no output.

set -u

# Keep helper lookup relative to the script, independent of PLUGIN_ROOT.
# This runs on every tool call, so avoid spawning dirname. A manual
# "sh notify.sh" from codex/ supplies a name without a slash.
case "$0" in
*/*) _codex_dir=${0%/*}; _codex_dir=${_codex_dir:-/} ;;
*) _codex_dir=. ;;
esac
ROOT="${PLUGIN_ROOT:-${CLAUDE_PLUGIN_ROOT:-$_codex_dir/..}}"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=../lib/codex-bin-dir.sh
. "$_codex_dir/../lib/codex-bin-dir.sh"
BIN=""
if BIN_DIR=$(cenci_codex_bin_dir "$ROOT" 2>/dev/null); then
	BIN="$BIN_DIR/cenci"
fi
if [ ! -x "$BIN" ] && [ -x "$ROOT/bin/cenci" ]; then
	# Read only: bootstrap never rewrites or removes this legacy location.
	BIN="$ROOT/bin/cenci"
fi

if [ ! -x "$BIN" ]; then
	# shellcheck source-path=SCRIPTDIR
	# shellcheck source=../lib/resolve-bin.sh
	. "$_codex_dir/../lib/resolve-bin.sh"
	BIN="$(resolve_cenci_bin 2>/dev/null)" || BIN=""
	if [ -z "$BIN" ]; then
		# Fail open: a missing hook-health.sh (partial plugin update) must not
		# make the wrapper exit non-zero or print (dash exits on a failed `.`).
		_hh_lib="$_codex_dir/../lib/hook-health.sh"
		if [ -r "$_hh_lib" ]; then
			# shellcheck source-path=SCRIPTDIR
			# shellcheck source=../lib/hook-health.sh
			. "$_hh_lib"
			cenci_hook_health_record missing-binary codex
		fi
		exit 0
	fi
fi

exec "$BIN" notify -agent codex
