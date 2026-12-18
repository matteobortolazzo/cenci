# shellcheck shell=bash
# shellcheck disable=SC2034 # HAS_OPENCODE is read by install.sh, not here
# cenci installer library module: client detection and the Codex hook-use preflight (#1978).
#
# Never run directly. install.sh loads this file once, after argument parsing
# and the immutable-release pin, from the same ref the installer itself runs
# from (load_install_libs in install.sh): a trusted sibling checkout, a
# cosign-verified release asset (install-lib-client-detect.sh), or, for an explicit
# non-release ref, the raw file. docs/release-hygiene.md section 8 records the
# delivery model and its trust limits.
#
# The functions below are a byte-identical move out of install.sh. They define
# functions only: no top-level assignment and no `declare`, because the module
# is sourced inside load_install_libs, where a top-level `declare` would be
# function-local. The globals they read (HAS_CLAUDE, HAS_CODEX, HAS_OPENCODE, MODE, SELECTED) are initialised in
# install.sh above the loader call, and nothing here runs before that call.
#
# A script and its modules share one verified ref (a pinned child fetches its
# own tag's copy, a sibling checkout holds both). Version skew exists only
# across an `update` re-exec between two releases, so keep changes to this file
# additive for one release.

detect_clients() {
	have claude && HAS_CLAUDE=1
	have codex && HAS_CODEX=1
	# Paused integration. Only an explicit diagnosis inspects the old setup.
	if [ "$MODE" = doctor ] && have opencode; then HAS_OPENCODE=1; fi
}

# Only Claude and Codex have a supported marketplace CLI.
have_supported_client() {
	[ "$HAS_CLAUDE" -eq 1 ] || [ "$HAS_CODEX" -eq 1 ]
}

# The client keeps each trusted hook's versioned PLUGIN_ROOT for the lifetime
# of a session. Even a same-version "plugin add" can replace that directory.
# A stale or unregistered cache can still be in use by an older session.
codex_may_replace_hooks() {
	local plugin="$1" list="$2" cache
	case "$plugin" in
	cenci | cenci-watch) ;;
	*) return 1 ;;
	esac
	if codex_lists_plugin "$plugin" "$list"; then return 0; fi
	cache="${CODEX_HOME:-$HOME/.codex}/plugins/cache/$MARKETPLACE_NAME/$plugin"
	[ -e "$cache" ] || [ -L "$cache" ]
}

# Look only at process names, never arguments or environments. A shared
# app-server can own hook paths even when no interactive CLI is visible.
# Require our own row to distinguish an empty or filtered listing from idle.
# The in-container twin of this check is codexRefreshGuard in
# watch/internal/sandbox/launcher/engine.go. Its process-name list must stay
# equal to the one below. The drift case "the Codex idle check names the same
# processes in install.sh and in the launcher's refresh guard", in
# sandbox/tests/installer-clients-codex.test.sh, compares the two lists.
#
# Scans the process table into the caller's locals `running` ("PID n name, ..."),
# `pids` ("n n ...", the same processes) and `seen_self`. Fails when ps cannot
# be trusted. Offering to stop what it finds (#2007) reuses the same scan to
# re-check each pid and again to see what is left.
codex_scan_processes() {
	local processes pid uid state comm name
	running="" pids="" seen_self=0
	processes="$(LC_ALL=C exec ps -A -ww -o pid= -o uid= -o state= -o comm= 2>/dev/null)" || return 1
	while read -r pid uid state comm; do
		if [[ ! "$pid" =~ ^[0-9]+$ || ! "$uid" =~ ^[0-9]+$ || -z "$state" || -z "$comm" ]]; then
			# A match found earlier still refuses, as when the first match died at once.
			[ -z "$running" ] || break
			return 1
		fi
		[ "$uid" = "$EUID" ] || continue
		if [ "$pid" = "$$" ]; then seen_self=1; fi
		case "$state" in Z*) continue ;; esac
		# macOS can include the path. Linux can truncate comm to 15 bytes.
		case "${comm##*/}" in
		codex | Codex | codex-x86_64-* | codex-aarch64-* | codex-arm64-* | codex-x64-*)
			# Name only the pid and the process name, never arguments or environment.
			name="${comm##*/}"
			running="${running:+$running, }PID $pid $name"
			pids="${pids:+$pids }$pid"
			;;
		esac
	done <<<"$processes"
	return 0
}

# SIGTERM only the pids in $1 that a fresh scan still shows with our uid and a
# Codex name, so a pid reused since the first scan is never signalled. Never
# SIGKILL: a process that ignores SIGTERM is for the user to deal with.
codex_term_listed() {
	local listed="$1" running pids seen_self pid
	codex_scan_processes || return 1
	for pid in $pids; do
		case " $listed " in
		*" $pid "*) kill -TERM "$pid" 2>/dev/null || true ;;
		esac
	done
}

require_idle_codex() {
	local running pids seen_self polls
	local retry="cenci update"
	if [ "$MODE" = install ]; then retry="the installer"; fi
	local remedy="Close Codex and any shared app-server, then rerun $retry from a separate terminal. Keep Codex closed until it finishes."
	local unknown="Codex: cannot verify whether hooks are in use. Check that ps works. $remedy"
	codex_scan_processes || die "$unknown"
	# The default answer is No, so --yes and a run without a terminal never stop anything.
	if [ -n "$running" ] && ask_yn "Codex is running ($running)."$'\n'"Stop these Codex processes now?" n; then
		codex_term_listed "$pids" || die "$unknown"
		# Wait up to about 5 seconds (25 polls) for them to exit.
		polls="${CENCI_CODEX_STOP_POLLS:-25}"
		[[ "$polls" =~ ^[0-9]+$ ]] || polls=25
		codex_scan_processes || die "$unknown"
		while [ -n "$running" ] && [ "$polls" -gt 0 ]; do
			sleep 0.2
			polls=$((polls - 1))
			codex_scan_processes || die "$unknown"
		done
	fi
	if [ -n "$running" ]; then
		die "Codex is running ($running). Replacing its plugin files could break trusted hooks. If no Codex window is open, a background app-server daemon may be running: run \`kill $pids\` to stop the listed processes. $remedy"
	fi
	[ "$seen_self" -eq 1 ] || die "$unknown"
}

preflight_codex_hooks() {
	[ "$HAS_CODEX" -eq 1 ] || return 0
	selected cenci || selected cenci-watch || return 0
	local list p
	list="$(codex plugin list 2>/dev/null)" || die "Codex: could not query installed plugins before checking hook use"
	for p in $SELECTED; do
		if codex_may_replace_hooks "$p" "$list"; then
			require_idle_codex
			return 0
		fi
	done
}
