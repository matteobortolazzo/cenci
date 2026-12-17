# shellcheck shell=bash
# cenci installer library module: the uninstall mode: collect_uninstall_targets through run_uninstall (#1979).
#
# Never run directly. install.sh loads this file once, after argument parsing
# and the immutable-release pin, from the same ref the installer itself runs
# from (load_install_libs in install.sh): a trusted sibling checkout, a
# cosign-verified release asset (install-lib-uninstall.sh), or, for an explicit
# non-release ref, the raw file. docs/release-hygiene.md section 8 records the
# delivery model and its trust limits.
#
# The functions below are a byte-identical move out of install.sh. They define
# functions only: no top-level assignment and no `declare`, because the module
# is sourced inside load_install_libs, where a top-level `declare` would be
# function-local. The globals they read (HAS_CLAUDE, HAS_CODEX, ALL_PLUGINS,
# MARKETPLACE_NAME, TMUX_DEFAULTS, LAZYBOARDS, BOARD_SOURCE, BOARD_BIN,
# INTERACTIVE, ASSUME_YES, OS, OPENCODE_PLUGIN_SPEC_PATTERN) are initialised in
# install.sh above the loader call, and nothing here runs before that call.
# run_uninstall is called from the main sequence after the loader, and it calls
# tmux_defaults_state, tmux_defaults_path, external_lazyboards_path and
# detect_lazyboards, so this module loads after tmux-defaults and lazyboards.
#
# A script and its modules share one verified ref (a pinned child fetches its
# own tag's copy, a sibling checkout holds both). Version skew exists only
# across an `update` re-exec between two releases, so keep changes to this file
# additive for one release.

# collect_uninstall_targets prints what run_uninstall is about to remove,
# with no side effects — it only inspects state so the removal list can be
# shown before the single confirmation gate.
collect_uninstall_targets() {
	say "This will remove:"
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		say "  • Claude Code plugins ($ALL_PLUGINS) and the cenci marketplace registration"
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		say "  • Codex plugins ($ALL_PLUGINS) and the cenci marketplace registration"
	fi
	say "  • ~/.local/bin/{cenci,cn,cenci-installer} (only if they're cenci-managed symlinks)"
	say "  • the cenci daemon login service (if installed)"
	say "  • the cenci daemon (stopped) and its managed state"
	collect_sandbox_cleanup_targets
	say "  • ${XDG_CONFIG_HOME:-$HOME/.config}/cenci/config.json"
	if [ "$TMUX_DEFAULTS" != no ] && [ "$(tmux_defaults_state "$(tmux_defaults_path)")" = managed ]; then
		say "  • $(tmux_defaults_path) (cenci-managed tmux defaults)"
	fi
	say "  • desktop bar widgets for any detected bar (GNOME/Plasma/DMS/noctalia/SwiftBar)"
	if [ "$LAZYBOARDS" = yes ] && [ "$BOARD_SOURCE" != external ]; then
		if external_lazyboards_path >/dev/null; then
			say "  • cenci-managed lazyboards binary only (--lazyboards)"
		else
			say "  • cenci-managed lazyboards and ${XDG_CONFIG_HOME:-$HOME/.config}/lazyboards/config.yml (--lazyboards)"
		fi
	fi
}

# sandbox_cleanup_summary_line prints one "This will remove:" bullet for a
# single sandbox object kind (containers/images/volumes) — count plus a
# comma-separated name list, styled like the sibling say "  • …" lines
# above — or nothing at all when there's nothing of that kind to remove.
sandbox_cleanup_summary_line() {
	local kind="$1" names="$2" count name_arr
	[ -n "$names" ] || return 0
	read -ra name_arr <<<"$names"
	count="${#name_arr[@]}"
	local note="" n
	if [ "$kind" = "volume(s)" ]; then
		for n in "${name_arr[@]}"; do
			case "$n" in
			claude-cenci-dind-* | codex-cenci-dind-* | opencode-cenci-dind-*)
				note=" (dind volumes may hold sensitive nested-Docker build/application state)"
				break
				;;
			esac
		done
	fi
	say "  • $count cenci sandbox $kind across every repo on this machine: ${names// /, }${note}"
}

# collect_sandbox_cleanup_targets is a read-only enumeration (#458) of every
# cenci-owned container/image/volume across every repo on this machine,
# across EVERY installed container runtime (#630: docker AND podman
# independently whenever each is installed — not just container_runtime()'s
# single podman-first preference for ordinary launches, since a dual-runtime
# host can have cenci-owned resources left behind on either one). Populates
# SANDBOX_RUNTIMES (space-separated list of installed runtimes actually
# enumerated) plus SANDBOX_CONTAINERS/SANDBOX_IMAGES/SANDBOX_VOLUMES
# (space-separated display names, combined across every runtime, for the
# confirmation-list summary) and their runtime-tagged sibling
# SANDBOX_CONTAINER_RECORDS/SANDBOX_IMAGE_RECORDS/SANDBOX_VOLUME_RECORDS
# (newline-separated "runtime<TAB>name" records — bash 3.2 has no
# associative arrays, so a delimited record is the portable substitute) for
# uninstall_sandbox_cleanup to reuse verbatim, so what's shown in the
# confirmation list is exactly what gets removed on exactly the runtime it
# was enumerated from — enumerate once, never re-enumerate, to avoid
# shown-vs-removed drift (TOCTOU) and cross-runtime contamination. Containers
# use the same claude-cenci-/codex-cenci-/opencode-cenci- prefix as
# IsSandboxContainerName (watch/internal/sandbox/sandbox.go) but, unlike
# `cenci sandbox prune` (which only targets exited/created containers),
# matches running containers too — every cenci-owned container must go.
# Volumes mirror prune.go's IsHomeVolumeName/IsAgentCLIVolumeName/
# IsDindVolumeName verbatim (the *-cenci-dind-* pattern added for #630).
# Images match the cenci-sandbox:latest monolith, every cenci-sandbox-base
# tag (including its :latest alias), and each per-repo
# cenci-sandbox-<slug>:latest image, with an optional podman localhost/
# prefix. A clean no-op (no output, empty globals) when no container runtime
# is installed — never errors.
#
# This bash logic is standalone (curl | bash, no repo checkout — it cannot
# import the Go registry) and must be kept in parity by hand with
# watch/internal/sandbox/sandbox.go's SupportedAgents, the Go source of
# truth for which agents cenci's sandbox owns resources for (#528).
collect_sandbox_cleanup_targets() {
	SANDBOX_RUNTIMES=""
	SANDBOX_CONTAINERS=""
	SANDBOX_IMAGES=""
	SANDBOX_VOLUMES=""
	SANDBOX_CONTAINER_RECORDS=""
	SANDBOX_IMAGE_RECORDS=""
	SANDBOX_VOLUME_RECORDS=""

	local runtime
	for runtime in docker podman; do
		have "$runtime" || continue
		SANDBOX_RUNTIMES="${SANDBOX_RUNTIMES:+$SANDBOX_RUNTIMES }$runtime"

		local out line repo tag bare_repo
		if ! out="$("$runtime" ps -a --format '{{.Names}}' 2>/dev/null)"; then
			warn "could not list $runtime containers — skipping sandbox container cleanup"
			out=""
		fi
		while IFS= read -r line; do
			[ -n "$line" ] || continue
			case "$line" in
			claude-cenci-* | codex-cenci-* | opencode-cenci-*)
				SANDBOX_CONTAINERS="${SANDBOX_CONTAINERS:+$SANDBOX_CONTAINERS }$line"
				SANDBOX_CONTAINER_RECORDS="${SANDBOX_CONTAINER_RECORDS}${runtime}	${line}
"
				;;
			esac
		done <<<"$out"

		if ! out="$("$runtime" images --format '{{.Repository}}:{{.Tag}}' 2>/dev/null)"; then
			warn "could not list $runtime images — skipping sandbox image cleanup"
			out=""
		fi
		while IFS= read -r line; do
			[ -n "$line" ] || continue
			repo="${line%%:*}"
			tag="${line#*:}"
			bare_repo="${repo#localhost/}"
			case "$bare_repo" in
			cenci-sandbox-base)
				SANDBOX_IMAGES="${SANDBOX_IMAGES:+$SANDBOX_IMAGES }$line"
				SANDBOX_IMAGE_RECORDS="${SANDBOX_IMAGE_RECORDS}${runtime}	${line}
"
				;;
			cenci-sandbox | cenci-sandbox-*)
				if [ "$tag" = latest ]; then
					SANDBOX_IMAGES="${SANDBOX_IMAGES:+$SANDBOX_IMAGES }$line"
					SANDBOX_IMAGE_RECORDS="${SANDBOX_IMAGE_RECORDS}${runtime}	${line}
"
				fi
				;;
			esac
		done <<<"$out"

		if ! out="$("$runtime" volume ls --format '{{.Name}}' 2>/dev/null)"; then
			warn "could not list $runtime volumes — skipping sandbox volume cleanup"
			out=""
		fi
		while IFS= read -r line; do
			[ -n "$line" ] || continue
			case "$line" in
			claude-cenci-home-* | codex-cenci-home-* | opencode-cenci-home-* | \
				cenci-agent-cli-claude | cenci-agent-cli-codex | cenci-agent-cli-opencode | \
				claude-cenci-dind-* | codex-cenci-dind-* | opencode-cenci-dind-*)
				SANDBOX_VOLUMES="${SANDBOX_VOLUMES:+$SANDBOX_VOLUMES }$line"
				SANDBOX_VOLUME_RECORDS="${SANDBOX_VOLUME_RECORDS}${runtime}	${line}
"
				;;
			esac
		done <<<"$out"
	done

	sandbox_cleanup_summary_line "container(s)" "$SANDBOX_CONTAINERS"
	sandbox_cleanup_summary_line "image(s)" "$SANDBOX_IMAGES"
	sandbox_cleanup_summary_line "volume(s)" "$SANDBOX_VOLUMES"
}

# resolve_uninstall_cenci_binary finds the cenci binary to use for
# `socket-dir` / `daemon stop`. Unlike cenci_binary_for_doctor (which checks
# PATH first), uninstall must work even when ~/.local/bin isn't on PATH yet —
# so it checks the bootstrap-maintained link directly before falling back to
# the version-pinned plugin cache.
resolve_uninstall_cenci_binary() {
	if [ -x "$HOME/.local/bin/cenci" ]; then
		printf '%s\n' "$HOME/.local/bin/cenci"
		return 0
	fi
	cached_cenci_binary
}

# uninstall_stop_daemon_fallback mirrors restart_cenci_daemon_fallback's
# pkill/pgrep pattern for when the primary `daemon stop` path isn't
# available or didn't succeed. Unlike the ad-hoc restart fallback it never
# spawns anything — it only needs to confirm the daemon is no longer
# running — so it returns 0 exactly when a re-check of `pgrep` after the
# wait loop finds nothing, and 1 (with a warn) otherwise, matching
# restart_cenci_daemon_fallback's own success/failure convention.
uninstall_stop_daemon_fallback() {
	if ! have pkill || ! have pgrep; then
		warn "pkill/pgrep unavailable — could not confirm the cenci daemon stopped"
		return 1
	fi
	pkill -TERM -f '[/]cenci daemon( start)?$' >/dev/null 2>&1 || true
	local i=0
	while pgrep -f '[/]cenci daemon( start)?$' >/dev/null 2>&1 && [ "$i" -lt 30 ]; do
		sleep 0.1
		i=$((i + 1))
	done
	if pgrep -f '[/]cenci daemon( start)?$' >/dev/null 2>&1; then
		warn "the cenci daemon did not stop — stop it manually"
		return 1
	fi
	return 0
}

# uninstall_default_socket_dir computes the daemon's managed-state dir the
# same way the daemon itself resolves it when no binary is available to ask
# via `socket-dir` (see ResolveSocketDir's three-tier chain in
# watch/pkg/watch/socket.go): $CENCI_SOCKET_DIR verbatim when set, else
# $XDG_STATE_HOME/cenci/run (default $HOME/.local/state/cenci/run), else
# /tmp/cenci-<uid>/cenci. Tiers 1 and 2 ($CENCI_SOCKET_DIR and
# $XDG_STATE_HOME/cenci/run) are each rejected (return 1) unless their
# resolved value is an absolute path, mirroring resolveSocketDir's
# `filepath.IsAbs` hard-error — a relative value (a spec-violating but
# user-settable $CENCI_SOCKET_DIR or $XDG_STATE_HOME) must never flow through
# to a later `rm -rf` resolved against the installer's cwd. Neither tier
# falls through to the next on rejection — both return failure outright, so
# the caller's "warn + skip cleanup" handling stays consistent regardless of
# which tier's value was misconfigured. Tier 2 is gated on
# whether $XDG_STATE_HOME or $HOME is actually set and non-empty, not on the
# concatenated `${XDG_STATE_HOME:-$HOME/.local/state}` string's non-emptiness
# — that string is never empty even when $HOME is unset, which would
# otherwise make tier 3 permanently unreachable and silently resolve to a
# root-relative path. The uid lookup in tier 3 is checked explicitly per
# AGENTS.md's rule against unchecked command substitution for
# security-critical paths — an unchecked `id -u` failing silently would
# collapse this to /tmp/cenci-/cenci. Prints nothing but the resolved path
# (or nothing at all) on stdout and reports failure only via exit status —
# never `warn` here, since every call site captures this function's stdout
# via `$(...)`, and a `warn` call here would get swallowed into the captured
# string instead of reaching the terminal.
uninstall_default_socket_dir() {
	if [ -n "${CENCI_SOCKET_DIR:-}" ]; then
		case "$CENCI_SOCKET_DIR" in
		/*)
			printf '%s\n' "$CENCI_SOCKET_DIR"
			return 0
			;;
		*)
			return 1
			;;
		esac
	fi
	if [ -n "${XDG_STATE_HOME:-}" ] || [ -n "${HOME:-}" ]; then
		local state_home
		state_home="${XDG_STATE_HOME:-$HOME/.local/state}"
		# A relative $XDG_STATE_HOME is spec-violating but user-settable, and
		# must be rejected the same way tier 1 rejects a relative
		# $CENCI_SOCKET_DIR above — never let it flow through to a later
		# `rm -rf` resolved against the installer's cwd. Return failure (not
		# a fall-through to tier 3): this is a user misconfiguration, exactly
		# like tier 1's relative $CENCI_SOCKET_DIR, so the caller handles it
		# the same way (warn + skip cleanup, not silently try another tier).
		case "$state_home/cenci/run" in
		/*)
			printf '%s\n' "$state_home/cenci/run"
			return 0
			;;
		*)
			return 1
			;;
		esac
	fi
	local uid
	uid="$(id -u 2>/dev/null)" || return 1
	[ -n "$uid" ] || return 1
	printf '%s\n' "/tmp/cenci-$uid/cenci"
	return 0
}

# uninstall_normalize_path resolves <path> to its canonical, symlink-free
# absolute form via `cd -P && pwd -P`, so that unnormalized variants of the
# same real directory (a trailing slash, "/.", a doubled "//") all collapse
# to one comparable string. The `cd -P` is checked explicitly per AGENTS.md's
# rule against unchecked command substitution for security-critical paths:
# an unresolvable path (doesn't exist, not a directory, permission denied)
# fails loudly via a non-zero return instead of silently yielding an empty
# or partial string a caller might mistake for a real path.
uninstall_normalize_path() {
	local p="$1" out
	# CDPATH is cleared for this subshell only: if it's exported and $p is
	# relative, `cd` can print the resolved directory to stdout as an extra
	# line (per POSIX cd behavior), corrupting $out into a two-line value
	# that can never match the blocklist in uninstall_socket_dir_is_safe — a
	# normalization bypass.
	out="$(CDPATH='' cd -P -- "$p" 2>/dev/null && pwd -P)" || return 1
	printf '%s\n' "$out"
	return 0
}

# uninstall_socket_dir_is_safe rejects a small blocklist of paths a resolved
# socket_dir must never equal before it's handed to `rm -rf` — every other
# rm -rf target in this file is built from constants; this is the one path
# that can come from a subprocess (`cenci socket-dir`) or the user-supplied
# $CENCI_SOCKET_DIR, so it gets its own bound. The state-tier root
# ($state_root) and its bare "cenci" child ($state_root/cenci) are blocked
# the same way as $HOME/$cfg_home below — each is an exact-equality `case`
# arm, never a prefix glob, so the legitimate "$state_root/cenci/run" leaf a
# resolved socket_dir actually equals is never swallowed by an over-broad
# blocklist entry. Both the candidate and every blocklist constant are
# normalized via uninstall_normalize_path first — comparing raw,
# unnormalized strings would let a trailing slash, "/.", or "//" variant of
# a blocked directory (e.g. "$HOME/") bypass the exact-equality match
# entirely while still resolving to the same real directory on disk. A
# candidate that can't be normalized (doesn't exist, unreadable, ...) is
# treated as unsafe-to-determine and rejected — never rm -rf'd — matching
# this function's "return 1 means don't touch it" convention; a blocklist
# constant that fails to normalize (e.g. that directory was never created)
# simply can't match anything and is skipped rather than aborting the whole
# check.
uninstall_socket_dir_is_safe() {
	local dir="$1" cfg_home state_root
	local norm norm_home norm_cfg_home norm_cfg_home_cenci norm_state_root norm_state_root_cenci
	cfg_home="${XDG_CONFIG_HOME:-$HOME/.config}"
	state_root="${XDG_STATE_HOME:-$HOME/.local/state}"

	norm="$(uninstall_normalize_path "$dir")" || return 1
	norm_home="$(uninstall_normalize_path "$HOME")" || norm_home=""
	norm_cfg_home="$(uninstall_normalize_path "$cfg_home")" || norm_cfg_home=""
	norm_cfg_home_cenci="$(uninstall_normalize_path "$cfg_home/cenci")" || norm_cfg_home_cenci=""
	norm_state_root="$(uninstall_normalize_path "$state_root")" || norm_state_root=""
	norm_state_root_cenci="$(uninstall_normalize_path "$state_root/cenci")" || norm_state_root_cenci=""

	case "$norm" in
	"/" | "$norm_home" | "$norm_cfg_home" | "$norm_cfg_home_cenci" | "$norm_state_root" | "$norm_state_root_cenci")
		return 1
		;;
	esac
	return 0
}

# uninstall_login_service removes the cenci daemon login service (#1168) while
# the binary that manages it still exists, and before uninstall_stop_daemon so
# the service manager cannot restart the daemon it is about to stop. It reads
# `daemon service-status` first and calls `daemon uninstall-service` (never
# --force: an unmarked, user-written unit is left alone) only for `enabled` or
# `disabled`; no binary, no answer, `not-installed` and `unsupported` do
# nothing. A failure warns and names the manual command; uninstall carries on.
uninstall_login_service() {
	local bin token
	bin="$(resolve_uninstall_cenci_binary || true)"
	[ -n "$bin" ] && [ -x "$bin" ] || return 0
	token="$(service_status_token "$bin")" || return 0
	case "$token" in
		enabled | disabled)
			if "$bin" daemon uninstall-service </dev/null >/dev/null; then
				ok "cenci daemon login service removed"
			else
				warn "cenci daemon login service removal failed — run manually: cenci daemon uninstall-service"
			fi
			;;
	esac
}

# uninstall_stop_daemon resolves the binary while it still exists, captures
# its managed state dir via `socket-dir`, stops the daemon (`daemon stop` is
# idempotent — see runDaemonStop in watch/daemon_cmd.go), then removes the
# managed state dir — but only once the daemon is actually confirmed
# stopped (either `daemon stop` itself succeeded, or the pkill/pgrep
# fallback confirms no process remains); a daemon that couldn't be
# confirmed stopped keeps its managed state so a still-live process doesn't
# get its socket/pid files deleted out from under it.
uninstall_stop_daemon() {
	local bin socket_dir="" stopped=0
	bin="$(resolve_uninstall_cenci_binary || true)"
	if [ -n "$bin" ] && [ -x "$bin" ]; then
		socket_dir="$("$bin" socket-dir 2>/dev/null || true)"
		if [ -z "$socket_dir" ]; then
			if ! socket_dir="$(uninstall_default_socket_dir)"; then
				warn "could not resolve a usable socket dir — skipping the default managed-state cleanup"
				socket_dir=""
			fi
		fi
		if "$bin" daemon stop >/dev/null 2>&1; then
			ok "cenci daemon stopped"
			stopped=1
		else
			warn "'$bin daemon stop' did not succeed — falling back to a manual stop"
			if uninstall_stop_daemon_fallback; then
				stopped=1
			fi
		fi
	else
		if uninstall_stop_daemon_fallback; then
			stopped=1
		fi
		if ! socket_dir="$(uninstall_default_socket_dir)"; then
			warn "could not resolve a usable socket dir — skipping the default managed-state cleanup"
			socket_dir=""
		fi
	fi

	if [ "$stopped" -ne 1 ]; then
		warn "could not confirm the cenci daemon stopped — leaving its managed state in place"
		return 0
	fi

	if [ -n "$socket_dir" ] && [ -d "$socket_dir" ]; then
		if ! uninstall_socket_dir_is_safe "$socket_dir"; then
			warn "cenci's managed state dir ($socket_dir) looks unexpected — left untouched"
			return 0
		fi
		rm -rf "$socket_dir"
		ok "removed cenci's managed state ($socket_dir)"
	fi
}

# unlink_launcher <name> — reverse of link_launcher: removes
# ~/.local/bin/<name> only if it's a symlink, refusing to clobber a real file
# the user (or something else) put there.
unlink_launcher() {
	local name="$1" dest="$HOME/.local/bin/$1"
	if [ ! -e "$dest" ] && [ ! -L "$dest" ]; then
		return 0
	fi
	if [ ! -L "$dest" ]; then
		warn "$dest exists and is not a symlink — left untouched"
		return 0
	fi
	if rm -f "$dest"; then
		ok "removed ~/.local/bin/$name"
	else
		warn "could not remove ~/.local/bin/$name — remove it manually: rm ~/.local/bin/$name"
	fi
}

# uninstall_links removes the three link_launcher-managed symlinks, plus the
# optional /usr/local/bin/cenci link — mirroring setup_desktop_path's
# guard in reverse: only touched when it's a symlink resolving to the user
# link, sudo only for that case, never forced otherwise.
uninstall_links() {
	local name
	for name in cenci cn cenci-installer; do
		unlink_launcher "$name"
	done

	local user_link="$HOME/.local/bin/cenci"
	if [ -L /usr/local/bin/cenci ] && [ "$(readlink /usr/local/bin/cenci 2>/dev/null)" = "$user_link" ]; then
		if sudo rm -f /usr/local/bin/cenci 2>/dev/null; then
			ok "removed /usr/local/bin/cenci"
		else
			warn "could not remove /usr/local/bin/cenci — remove it manually: sudo rm /usr/local/bin/cenci"
		fi
	elif [ -e /usr/local/bin/cenci ]; then
		warn "/usr/local/bin/cenci exists and was not created by cenci — left untouched"
	fi
}

# uninstall_plugin_cmd mirrors plugin_cmd's qualified-then-bare fallback
# (install.sh:153) for the removal direction, parameterized by client and
# verb since codex's removal verb ("remove") differs from claude's
# ("uninstall").
uninstall_plugin_cmd() {
	local client="$1" verb="$2" name="$3"
	"$client" plugin "$verb" "${name}@${MARKETPLACE_NAME}" >/dev/null 2>&1 ||
		"$client" plugin "$verb" "$name" >/dev/null 2>&1
}

# uninstall_plugins removes cenci/cenci-watch/cenci-sandbox for every
# detected client via the qualified-then-bare fallback. Failures (or an
# absent client CLI) are tracked in CLAUDE_UNINSTALL_FAILED /
# CODEX_UNINSTALL_FAILED so uninstall_marketplace's fallback rm -rf can catch
# anything the CLI left behind.
uninstall_plugins() {
	local p
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		for p in $ALL_PLUGINS; do
			if uninstall_plugin_cmd claude uninstall "$p"; then
				ok "Claude: $p uninstalled"
			else
				warn "Claude: $p failed to uninstall via the CLI"
				CLAUDE_UNINSTALL_FAILED=1
			fi
		done
	else
		CLAUDE_UNINSTALL_FAILED=1
	fi

	if [ "$HAS_CODEX" -eq 1 ]; then
		for p in $ALL_PLUGINS; do
			if uninstall_plugin_cmd codex remove "$p"; then
				ok "Codex: $p removed"
			else
				warn "Codex: $p failed to remove via the CLI"
				CODEX_UNINSTALL_FAILED=1
			fi
		done
	else
		CODEX_UNINSTALL_FAILED=1
	fi
}

# uninstall_fallback_rm removes exactly <home>/plugins/marketplaces/cenci and
# <home>/plugins/cache/cenci for the given client — never a parent dir, never
# a sibling marketplace/cache — the safety net for when the CLI is absent or
# its removal verb failed.
uninstall_fallback_rm() {
	local client="$1" checkout cache_root
	checkout="$HOME/.$client/plugins/marketplaces/$MARKETPLACE_NAME"
	cache_root="$HOME/.$client/plugins/cache/$MARKETPLACE_NAME"
	if [ -d "$checkout" ]; then
		if rm -rf "$checkout"; then
			ok "removed $checkout"
		else
			warn "could not remove $checkout — remove it manually: rm -rf $checkout"
		fi
	fi
	if [ -d "$cache_root" ]; then
		if rm -rf "$cache_root"; then
			ok "removed $cache_root"
		else
			warn "could not remove $cache_root — remove it manually: rm -rf $cache_root"
		fi
	fi
}

# uninstall_marketplace removes the cenci marketplace registration for every
# detected client, then falls back to uninstall_fallback_rm for any client
# whose CLI was absent or whose removal (plugin or marketplace) failed —
# CLI-driven removal is primary, the rm -rf fallback only catches what the
# CLI left behind.
uninstall_marketplace() {
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		if claude plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1; then
			ok "Claude: marketplace '$MARKETPLACE_NAME' removed"
		else
			warn "Claude: could not remove marketplace '$MARKETPLACE_NAME'"
			CLAUDE_UNINSTALL_FAILED=1
		fi
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		if codex plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1; then
			ok "Codex: marketplace '$MARKETPLACE_NAME' removed"
		else
			warn "Codex: could not remove marketplace '$MARKETPLACE_NAME'"
			CODEX_UNINSTALL_FAILED=1
		fi
	fi

	if [ "$CLAUDE_UNINSTALL_FAILED" -eq 1 ]; then
		uninstall_fallback_rm claude
	fi
	if [ "$CODEX_UNINSTALL_FAILED" -eq 1 ]; then
		uninstall_fallback_rm codex
	fi
}

# uninstall_config removes ~/.config/cenci/config.json, then rmdir's the now
# (likely) empty cenci config dir — harmless no-op if anything else still
# lives there (e.g. files other children may own).
uninstall_config() {
	local cfg_dir cfg
	cfg_dir="${XDG_CONFIG_HOME:-$HOME/.config}/cenci"
	cfg="$cfg_dir/config.json"
	if [ -e "$cfg" ]; then
		if rm -f "$cfg"; then
			ok "removed $cfg"
		else
			warn "could not remove $cfg — remove it manually: rm $cfg"
		fi
	fi
	rmdir "$cfg_dir" >/dev/null 2>&1 || true
}

# uninstall_tmux_defaults removes the managed tmux defaults copy only when it
# is the installer's own unmodified file. A modified, unmanaged or symlinked
# file — and any copy under --no-tmux-defaults — is kept and reported by path.
# Runs before uninstall_config so that function's rmdir sees the final state.
uninstall_tmux_defaults() {
	local path state
	path="$(tmux_defaults_path)"
	state="$(tmux_defaults_state "$path")"
	case "$state" in
	absent) return 0 ;;
	managed)
		if [ "$TMUX_DEFAULTS" = no ]; then
			warn "kept $path (--no-tmux-defaults)"
		elif rm -f "$path"; then
			ok "removed $path"
		else
			warn "could not remove $path — remove it manually: rm $path"
		fi
		;;
	modified) warn "kept $path (modified locally — remove it manually if you no longer want it)" ;;
	unverifiable) warn "kept $path (integrity not verifiable — neither sha256sum nor shasum found)" ;;
	*) warn "kept $path (not cenci-managed)" ;;
	esac
}

# uninstall_lazyboards is strictly opt-in: --lazyboards (LAZYBOARDS=yes), or
# an interactive prompt defaulting to no. Declined/absent leaves the managed
# binary and its config untouched.
uninstall_lazyboards() {
	local do_remove=0 question="Also remove lazyboards and its config?"
	[ "$BOARD_SOURCE" != external ] || return 0
	if [ "$LAZYBOARDS" = yes ]; then
		do_remove=1
	elif [ "$LAZYBOARDS" = ask ] && [ "$INTERACTIVE" -eq 1 ]; then
		if external_lazyboards_path >/dev/null; then question="Also remove the cenci-managed lazyboards binary?"; fi
		if ask_yn "$question" n; then
			do_remove=1
		fi
	fi
	[ "$do_remove" -eq 1 ] || return 0

	local bin cfg
	detect_lazyboards
	[ "$BOARD_SOURCE" != external ] || return 0
	if [ "$BOARD_SOURCE" = cenci ]; then
		bin="$BOARD_BIN"
		if rm -f "$bin"; then
			ok "removed $bin"
		else
			warn "could not remove $bin — remove it manually: rm $bin"
			return 0
		fi
	fi
	# The managed binary is gone. Keep config for any remaining command.
	if external_lazyboards_path >/dev/null; then return 0; fi
	cfg="${XDG_CONFIG_HOME:-$HOME/.config}/lazyboards/config.yml"
	if [ -e "$cfg" ]; then
		if rm -f "$cfg"; then
			ok "removed $cfg"
		else
			warn "could not remove $cfg — remove it manually: rm $cfg"
		fi
	fi
}

# print_manual_path_note mirrors check_stale_tmux_vars/step_cli_setup's
# read-only philosophy: cenci never edits shell rc files, so if a PATH export
# was added during install, print the line to remove by hand instead.
print_manual_path_note() {
	say ""
	say "  cenci never edits shell rc files. If a PATH export for ~/.local/bin was"
	say "  added during install (e.g. in ~/.bashrc), remove it manually:"
	say "    export PATH=\"\$HOME/.local/bin:\$PATH\""
}

# uninstall_sandbox_cleanup (#458, multi-runtime per #630) removes every
# cenci-owned sandbox container/image/volume across every repo on this
# machine, on every runtime it was found on, consuming the
# SANDBOX_RUNTIMES/SANDBOX_CONTAINER_RECORDS/SANDBOX_IMAGE_RECORDS/
# SANDBOX_VOLUME_RECORDS globals collect_sandbox_cleanup_targets already
# populated during collect_uninstall_targets — never re-enumerates. Each
# *_RECORDS variable is a newline-separated set of "runtime<TAB>name"
# records (bash 3.2 has no associative arrays), so every removal call is
# issued against exactly the runtime that record was enumerated from,
# never cross-runtime. A no-op when no container runtime was found
# (SANDBOX_RUNTIMES empty). Order matters: containers before images before
# volumes, since an image `rmi` can fail while a not-yet-removed container
# still references it. Each removal is best-effort, reported per-object like
# unlink_launcher/uninstall_fallback_rm above.
uninstall_sandbox_cleanup() {
	[ -n "${SANDBOX_RUNTIMES:-}" ] || return 0

	local runtime name
	while IFS=$'\t' read -r runtime name; do
		[ -n "$name" ] || continue
		if "$runtime" rm -f "$name" >/dev/null 2>&1; then
			ok "removed sandbox container $name"
		else
			warn "could not remove sandbox container $name — remove it manually: $runtime rm -f $name"
		fi
	done <<<"${SANDBOX_CONTAINER_RECORDS:-}"

	while IFS=$'\t' read -r runtime name; do
		[ -n "$name" ] || continue
		if "$runtime" rmi "$name" >/dev/null 2>&1; then
			ok "removed sandbox image $name"
		else
			warn "could not remove sandbox image $name — remove it manually: $runtime rmi $name"
		fi
	done <<<"${SANDBOX_IMAGE_RECORDS:-}"

	while IFS=$'\t' read -r runtime name; do
		[ -n "$name" ] || continue
		if "$runtime" volume rm "$name" >/dev/null 2>&1; then
			ok "removed sandbox volume $name"
		else
			warn "could not remove sandbox volume $name — remove it manually: $runtime volume rm $name"
		fi
	done <<<"${SANDBOX_VOLUME_RECORDS:-}"
}

# uninstall_widget_cleanup removes each detected bar's widget as part of the
# full purge (#459). Mirrors step_cenci_watch_setup's platform branch in
# reverse: on Darwin, delegate to the SwiftBar uninstall.sh (gated on the app
# being present, like the install-side block); everywhere else, delegate to
# teardown_cenci_linux_widgets. Must run before uninstall_marketplace (see
# run_uninstall) so find_plugin_path can still resolve the widget scripts
# from the marketplace checkout.
uninstall_widget_cleanup() {
	if [ "$OS" = macos ]; then
		local script
		if ! script=$(find_plugin_path "watch/plugin/macos/uninstall.sh"); then
			warn "could not find watch/plugin/macos/uninstall.sh in the marketplace checkout — remove the SwiftBar menu bar widget manually"
			return 0
		fi
		if [ ! -d /Applications/SwiftBar.app ]; then
			return 0
		fi
		chmod +x "$script" 2>/dev/null || true
		if bash "$script"; then
			ok "menu bar widget removed and SwiftBar reloaded"
		elif [ "$?" -eq 2 ]; then
			warn "menu bar widget left untouched — a non-cenci file/dir is present at its plugin path"
		else
			warn "SwiftBar widget teardown failed — see watch/plugin/macos/README.md"
		fi
		return 0
	fi
	teardown_cenci_linux_widgets
}

# uninstall_opencode_cleanup removes only what a legacy installer registered
# during the integration period: the portable skill symlinks (via
# install-skills.sh remove, which only unlinks its own PORTABLE_SKILLS
# symlinks pointing at the plugin's own source — a user's own skills or a
# foreign symlink at the same name are left untouched) and the cenci-watch
# plugin entry from opencode.json's .plugin array — every other key
# (permission, autoupdate, other plugins) is left exactly as the user has it.
# When a global allow-all permission block remains afterwards, it only prints
# a hint with a manual jq command (older cenci versions may have added it and
# cenci cannot prove it did) and never edits it. Not gated on HAS_OPENCODE:
# leftover registration/symlinks should still be cleaned up even if the
# opencode binary itself is gone by the time uninstall runs. Must run before
# uninstall_marketplace (like uninstall_widget_cleanup above) so
# find_plugin_path can still resolve install-skills.sh from the checkout.
uninstall_opencode_cleanup() {
	local script plugin_root opencode_json

	if script=$(find_plugin_path "flow/opencode/install-skills.sh"); then
		plugin_root="$(dirname "$(dirname "$script")")"
		chmod +x "$script" 2>/dev/null || true
		if PLUGIN_ROOT="$plugin_root" bash "$script" remove >/dev/null 2>&1; then
			ok "removed cenci's OpenCode skill symlinks"
		else
			warn "could not remove OpenCode skill symlinks — run manually: PLUGIN_ROOT=$plugin_root bash $script remove"
		fi
	else
		warn "could not find flow/opencode/install-skills.sh in the marketplace checkout — remove OpenCode skill symlinks manually"
	fi

	opencode_json="$(opencode_config_dir)/opencode.json"
	if [ -f "$opencode_json" ] && have jq; then
		if jq --arg pat "$OPENCODE_PLUGIN_SPEC_PATTERN" \
			'if has("plugin") then .plugin |= map(select(test($pat) | not)) else . end' \
			"$opencode_json" >"$opencode_json.cenci-tmp" 2>/dev/null; then
			if mv "$opencode_json.cenci-tmp" "$opencode_json"; then
				ok "removed cenci's OpenCode plugin registration"
			else
				warn "failed to update $opencode_json — see $opencode_json.cenci-tmp"
			fi
		else
			rm -f "$opencode_json.cenci-tmp"
			warn "could not update $opencode_json — remove the cenci plugin entry manually"
		fi
		if opencode_host_allow_all "$opencode_json"; then
			warn "$(opencode_allow_all_message "$opencode_json")"
		fi
	elif [ -f "$opencode_json" ]; then
		warn "jq not found — remove the cenci plugin entry from $opencode_json manually"
	fi
}

# run_uninstall is the uninstall MODE dispatcher: collect + print targets,
# gate on a single confirmation (special-cased for ASSUME_YES — routing
# --yes through ask_yn's destructive default of n would make --yes abort,
# see ask_yn above), then remove everything in dependency order (stop the
# daemon before touching the plugin cache its binary lives in).
run_uninstall() {
	step "Uninstalling cenci"
	collect_uninstall_targets

	if [ "$ASSUME_YES" -eq 1 ]; then
		:
	elif [ "$INTERACTIVE" -eq 1 ] && have_controlling_tty; then
		if ! ask_yn "Remove all of the above?" n; then
			say "Aborted — nothing was removed."
			return 1
		fi
	else
		die "Refusing to uninstall without confirmation in a non-interactive session — re-run with --yes to skip the confirmation prompt."
	fi

	CLAUDE_UNINSTALL_FAILED=0
	CODEX_UNINSTALL_FAILED=0

	uninstall_login_service
	uninstall_stop_daemon
	uninstall_sandbox_cleanup
	uninstall_widget_cleanup
	uninstall_opencode_cleanup
	uninstall_plugins
	uninstall_marketplace
	uninstall_links
	uninstall_tmux_defaults
	uninstall_config
	uninstall_lazyboards
	print_manual_path_note

	step "Done"
	say "  cenci has been uninstalled."
	return 0
}
