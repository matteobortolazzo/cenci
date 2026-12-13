#!/bin/sh
# cenci bootstrap (Codex) — provisions the runtime binary, puts it on
# $PATH, and starts the daemon.
#
# Runs detached from the SessionStart hook, so it MUST never block the agent and
# MUST never exit non-zero: every failure path logs one line and exits 0. When
# the release artifact matching the plugin version is missing from bin/, it is
# downloaded (with sha256 verification) from the GitHub release. Codex hooks do
# not need the PATH link: they call codex/notify.sh, which resolves the binary
# itself (versioned runtime storage first, then the shared resolver). The binary
# is still symlinked onto $PATH at ~/.local/bin/cenci for interactive and
# skill invocations of `cenci`. The daemon is finally started if it isn't
# already (the daemon's own already-running guard makes a redundant start a
# harmless no-op — the common case when the Claude plugin already
# bootstrapped it). A terminal install failure leaves a `bootstrap-failure`
# hook-health record (../lib/hook-health.sh, #1239).
#
# Shared install/download/daemon-start logic lives in ../lib/bootstrap-common.sh
# (sourced below); this file only resolves the Codex-specific ROOT, plugin.json
# path, and PATH hint.

set -u

# Bootstrap provisions the binary independently of the routine publisher.
# Resolve helpers exactly as notify.sh does, including manual invocations.
case "$0" in
*/*) _codex_dir=${0%/*}; _codex_dir=${_codex_dir:-/} ;;
*) _codex_dir=. ;;
esac
ROOT="${PLUGIN_ROOT:-${CLAUDE_PLUGIN_ROOT:-$_codex_dir/..}}"
PLUGIN_MANIFEST_REL=".codex-plugin/plugin.json"
PATH_AUDIENCE="Codex hooks can find it"

# A failed path resolution is kept empty for bootstrap-common.sh to report;
# it must never fall back to writing into the trusted plugin directory.
# shellcheck source-path=SCRIPTDIR
# shellcheck source=../lib/codex-bin-dir.sh
. "$_codex_dir/../lib/codex-bin-dir.sh"
BIN_DIR=$(cenci_codex_bin_dir "$ROOT") || BIN_DIR=""

# shellcheck source-path=SCRIPTDIR
# shellcheck source=../lib/bootstrap-common.sh
. "$_codex_dir/../lib/bootstrap-common.sh"
