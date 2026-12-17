# shellcheck shell=bash
# shellcheck disable=SC2034 # INSTALL_FAILED is read by install.sh, not here
# cenci installer library module: the managed tmux defaults copy: install, refresh and doctor checks (#1978).
#
# Never run directly. install.sh loads this file once, after argument parsing
# and the immutable-release pin, from the same ref the installer itself runs
# from (load_install_libs in install.sh): a trusted sibling checkout, a
# cosign-verified release asset (install-lib-tmux-defaults.sh), or, for an explicit
# non-release ref, the raw file. docs/release-hygiene.md section 8 records the
# delivery model and its trust limits.
#
# The functions below are a byte-identical move out of install.sh. They define
# functions only: no top-level assignment and no `declare`, because the module
# is sourced inside load_install_libs, where a top-level `declare` would be
# function-local. The globals they read (TMUX_DEFAULTS, TMUX_DEFAULTS_ASSET_REL, TMUX_DEFAULTS_HEADER_PREFIX, MODE) are initialised in
# install.sh above the loader call, and nothing here runs before that call.
#
# A script and its modules share one verified ref (a pinned child fetches its
# own tag's copy, a sibling checkout holds both). Version skew exists only
# across an `update` re-exec between two releases, so keep changes to this file
# additive for one release.

tmux_defaults_path() {
	printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf"
}

# tmux_defaults_sumtool succeeds when a SHA-256 tool is available (sha256sum,
# else shasum -a 256 — the same detection install_lazyboards_binary uses).
tmux_defaults_sumtool() {
	have sha256sum || have shasum
}

# tmux_defaults_sha256 prints the hex SHA-256 of stdin.
tmux_defaults_sha256() {
	local out
	if have sha256sum; then
		out="$(sha256sum)" || return 1
	elif have shasum; then
		out="$(shasum -a 256)" || return 1
	else
		return 1
	fi
	printf '%s\n' "${out%% *}"
}

# tmux_defaults_body_sha256 <path> prints the hex SHA-256 of every byte after
# the file's first line. It consumes the header line with read and hashes the
# rest of the same descriptor, so it needs no tail.
tmux_defaults_body_sha256() {
	{
		IFS= read -r _ || true
		tmux_defaults_sha256
	} <"$1" 2>/dev/null
}

# tmux_defaults_state <path> prints one of: absent, managed, modified,
# unmanaged, unverifiable.
#   - a symlink (even a dangling one) or any non-regular file is unmanaged: it
#     is never followed, replaced or deleted;
#   - managed: the first line is the managed header and its hash equals the
#     SHA-256 of everything after that line;
#   - modified: a valid header whose hash does not match the body;
#   - unmanaged: anything else;
#   - unverifiable: a valid header but no SHA-256 tool to check it with.
tmux_defaults_state() {
	local path="$1" first="" hex="" body_hex
	if [ -L "$path" ]; then
		printf 'unmanaged\n'
		return 0
	fi
	if [ ! -e "$path" ]; then
		printf 'absent\n'
		return 0
	fi
	if [ ! -f "$path" ]; then
		printf 'unmanaged\n'
		return 0
	fi
	IFS= read -r first <"$path" || true
	case "$first" in
	"$TMUX_DEFAULTS_HEADER_PREFIX"*) hex="${first#"$TMUX_DEFAULTS_HEADER_PREFIX"}" ;;
	esac
	if ! [[ "$hex" =~ ^[0-9a-f]{64}$ ]]; then
		printf 'unmanaged\n'
		return 0
	fi
	if ! tmux_defaults_sumtool; then
		printf 'unverifiable\n'
		return 0
	fi
	body_hex="$(tmux_defaults_body_sha256 "$path")" || body_hex=""
	if [ "$body_hex" = "$hex" ]; then
		printf 'managed\n'
	else
		printf 'modified\n'
	fi
}

# tmux_defaults_write <asset> <dest> installs the managed copy atomically: a
# checked mktemp in the destination directory, header + asset, then mv -f. The
# temp file is removed on any failure.
tmux_defaults_write() {
	local asset="$1" dest="$2" dir tmp hash
	dir="$(dirname "$dest")"
	if ! mkdir -p "$dir"; then
		fail "tmux defaults: could not create $dir"
		return 1
	fi
	tmp="$(mktemp "$dir/.tmux.conf.XXXXXX")" || tmp=""
	if [ -z "$tmp" ] || [ ! -f "$tmp" ]; then
		fail "tmux defaults: could not create a staged file in $dir"
		return 1
	fi
	hash="$(tmux_defaults_sha256 <"$asset")" || hash=""
	if ! [[ "$hash" =~ ^[0-9a-f]{64}$ ]]; then
		fail "tmux defaults: could not hash $asset"
		rm -f "$tmp"
		return 1
	fi
	if ! { printf '%s%s\n' "$TMUX_DEFAULTS_HEADER_PREFIX" "$hash"; cat "$asset"; } >"$tmp" ||
		! chmod 644 "$tmp"; then
		fail "tmux defaults: could not write $dest"
		rm -f "$tmp"
		return 1
	fi
	# The asset is read twice (hash, then body), so re-verify the staged file
	# before it can land: a header/body mismatch never reaches $dest.
	if [ "$(tmux_defaults_state "$tmp")" != managed ]; then
		fail "tmux defaults: staged copy failed its integrity check (was $asset modified while installing?) — nothing written to $dest"
		rm -f "$tmp"
		return 1
	fi
	if ! mv -f "$tmp" "$dest"; then
		fail "tmux defaults: could not write $dest"
		rm -f "$tmp"
		return 1
	fi
}

# check_stale_tmux_vars greps the user's own tmux config(s) — never touched by
# this installer — for the pre-rename @agentwatch-* tmux user variables. tmux
# format lookups against a variable that no longer exists silently fall back
# to the format's default (no error), so a stale window-status-format override
# left over from a pre-rename Custom status-format setup just looks like
# nothing happened rather than a visible break. This is read-only: doctor's
# contract is to change nothing, so it warns instead of rewriting the dotfile.
check_stale_tmux_vars() {
	local conf found=0 cenci_found=0
	for conf in "$HOME/.tmux.conf" "${XDG_CONFIG_HOME:-$HOME/.config}/tmux/tmux.conf"; do
		[ -f "$conf" ] || continue
		if grep -qE '@agentwatch-(symbol|style|headroom-)' "$conf" 2>/dev/null; then
			found=1
		fi
		if grep -qE '@cenci-(symbol|style|headroom-)' "$conf" 2>/dev/null; then
			cenci_found=1
		fi
	done
	if [ "$found" -eq 1 ]; then
		warn "tmux config references old @agentwatch-* variables — see docs/migrating-to-cenci.md#tmux-user-variables"
	fi
	# Informational only (say, not warn): the dedicated cenci tmux server ships
	# these formats itself, so the lines are harmless dead lookups there and
	# only still matter on a server the daemon targets today.
	if [ "$cenci_found" -eq 1 ]; then
		say "    ${DIM}your tmux config references @cenci-* variables — the dedicated cenci server (tmux -L cenci) ships those formats itself; the lines become removable once agent windows run on it (#646)${RESET}"
	fi
}

# check_tmux_defaults <not-installed-hint> prints exactly one status line for
# the managed tmux defaults copy. Read-only, and never sets DOCTOR_FAILED.
check_tmux_defaults() {
	local hint="$1"
	case "$(tmux_defaults_state "$(tmux_defaults_path)")" in
	managed) ok "tmux defaults installed" ;;
	modified) warn "tmux defaults modified locally — not refreshed by updates" ;;
	unmanaged) warn "tmux defaults present but not cenci-managed" ;;
	unverifiable) warn "tmux defaults present — integrity not verifiable (neither sha256sum nor shasum found)" ;;
	*) warn "tmux defaults not installed — $hint" ;;
	esac
}

# step_tmux_defaults_setup installs or refreshes the managed tmux defaults
# copy. It writes only an absent file or its own unmodified managed copy — a
# modified, unmanaged or symlinked file is always kept, even with an explicit
# --tmux-defaults. Without a review or flag, install creates a missing copy.
step_tmux_defaults_setup() {
	selected cenci-watch || return 0
	local dest state asset current
	[ "$TMUX_DEFAULTS" = no ] && return 0
	dest="$(tmux_defaults_path)"
	state="$(tmux_defaults_state "$dest")"
	case "$state" in
	unverifiable)
		step "Setting up tmux defaults"
		fail "tmux defaults: cannot verify $dest — neither sha256sum nor shasum found; install one and re-run"
		INSTALL_FAILED=1
		return 0
		;;
	absent)
		# Update mode refreshes what exists; it creates a copy only on request.
		if [ "$MODE" = update ] && [ "$TMUX_DEFAULTS" != yes ]; then
			return 0
		fi
		;;
	modified | unmanaged)
		if [ "$state" = modified ]; then
			warn "tmux defaults: $dest was modified locally — not refreshed"
		else
			warn "tmux defaults: $dest is not cenci-managed — left untouched"
		fi
		if [ "$TMUX_DEFAULTS" = yes ]; then
			say "    ${DIM}to get the shipped defaults, remove $dest and re-run: cenci-installer tmux-defaults${RESET}"
		fi
		return 0
		;;
	esac

	step "Setting up tmux defaults"
	# A resolved path that is not a regular, non-empty file (a directory, a
	# truncated or zero-byte asset) is as unusable as an unresolved one.
	if ! asset="$(find_plugin_path "$TMUX_DEFAULTS_ASSET_REL")" || [ ! -f "$asset" ] || [ ! -s "$asset" ]; then
		fail "tmux defaults: could not find the shipped $TMUX_DEFAULTS_ASSET_REL in the cenci marketplace checkout or the cenci-watch plugin cache"
		INSTALL_FAILED=1
		return 0
	fi
	if ! tmux_defaults_sumtool; then
		fail "tmux defaults: neither sha256sum nor shasum found — install one and re-run"
		INSTALL_FAILED=1
		return 0
	fi
	if [ "$state" = managed ]; then
		current="$(tmux_defaults_sha256 <"$asset")" || current=""
		if [ -n "$current" ] && [ "$current" = "$(tmux_defaults_body_sha256 "$dest")" ]; then
			detail_ok "tmux defaults already up to date → $dest"
			return 0
		fi
	fi
	if ! tmux_defaults_write "$asset" "$dest"; then
		INSTALL_FAILED=1
		return 0
	fi
	if [ "$TUI" -eq 1 ]; then
		ok "tmux defaults ready for the next cenci server start"
	elif [ "$state" = managed ]; then
		ok "tmux defaults refreshed → $dest (applies the next time the cenci tmux server starts)"
	else
		ok "tmux defaults installed → $dest"
	fi
}
