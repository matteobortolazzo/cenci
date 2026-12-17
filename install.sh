#!/usr/bin/env bash
# cenci installer — one command for the whole package.
#
# Installs or updates the three cenci plugins (cenci, cenci-watch,
# cenci-sandbox) as a single system: registers the marketplace, installs the
# plugins, and runs the post-install setup that used to be manual (cn launcher
# link + sandbox image build, macOS menu bar and Linux desktop bar-widget
# wiring). Supports Claude Code and Codex. Review setup once before installing.
# Updates refresh existing integrations without replaying setup.
#
# Usage:
#   ./install.sh                review setup, then install
#   cenci-installer update      refresh plugins and existing integrations
#   cenci-installer doctor      check prerequisites, change nothing
#   cenci-installer tmux-defaults  install only the managed tmux defaults
#                                (no network call from a checkout or the
#                                installed cenci-installer; a lone downloaded
#                                install.sh first verifies the latest release's
#                                installer and its module; no other step runs)
#   cenci-installer uninstall   remove plugins, PATH links, daemon, config,
#                                and every cenci sandbox container/image/
#                                volume on this machine
#
#   Install with `curl -fsSL .../main/install.sh | bash`: piped runs with
#   CENCI_REF unset re-exec themselves through the
#   same verified download-verify-run path, from the newest `<layer>/vX.Y.Z`
#   release tag's install.sh — never live main. That same resolved ref then
#   pins the client marketplace registration and all three installed
#   plugins' content — not just which install.sh runs — on every path
#   (initial install, `cenci-installer update`, repair, dev-from-clone). Set
#   CENCI_REF=main (or pass --ref main) to explicitly opt into bleeding-edge,
#   unverified main instead (unsafe; development use only) — it is the only
#   path that intentionally tracks main.
#   cosign is required. For verification before executing the bootstrap,
#   see docs/getting-started.md's manual download-verify-run sequence.
#
# Flags:
#   --host-ccline / --no-host-ccline       opt in / skip host Claude status line
#   --host-permissions / --no-host-permissions  opt in / skip host gh command grants
#   --yes                                 scripted install, no review or prompts
#   --build / --no-build                  force / skip the sandbox image build
#   --lazyboards / --no-lazyboards        ensure lazyboards is present / skip it
#                                          (uninstall removes only a cenci-managed copy)
#   --tmux-defaults / --no-tmux-defaults  force / skip cenci's managed tmux defaults
#                                          (dedicated "cenci" tmux server config; update
#                                          mode: --tmux-defaults also creates a missing copy;
#                                          uninstall mode: --no-tmux-defaults keeps it;
#                                          tmux-defaults mode: --no-tmux-defaults is a usage error)
#   --no-login-service                    skip setting up the cenci
#                                          daemon at login (systemd user unit / launchd agent)
#   --ref <ref>                           marketplace + plugin content, and the installer
#                                          itself, all come from this ref instead of the
#                                          resolved latest release tag (e.g. --ref main);
#                                          same as CENCI_REF=<ref>
#   --only <list> / --only=<list>         comma-separated subset of cenci, cenci-watch,
#                                          cenci-sandbox; cenci-watch is mandatory (the cenci
#                                          binary ships in it). Update mode reconciles exactly
#                                          the listed plugins, leaving the rest untouched.
#                                          Install/update only (usage error in doctor/uninstall/
#                                          tmux-defaults)
#   --help                                this text

set -u

MARKETPLACE_REPO="matteobortolazzo/cenci"
MARKETPLACE_NAME="cenci"
ALL_PLUGINS="cenci cenci-watch cenci-sandbox"
# RESOLVED_REF is the single validated ref that governs marketplace
# registration (and, through it, all three plugins' content) for this run —
# resolved once in main and consumed by step_marketplace. Empty until main
# resolves it (see resolve_install_ref / validate_ref_format / ref_available
# near cenci_latest_ref).
RESOLVED_REF=""
LAZYBOARDS_REPO="matteobortolazzo/lazyboards"
CODEX_MARKETPLACE_READY=0
CLAUDE_MARKETPLACE_READY=0
HAS_CLAUDE=0
HAS_CODEX=0
HAS_OPENCODE=0
OPENCODE_MIN_VERSION="1.18.3"

# ---------------------------------------------------------------- output ----

ANSI=0
TUI=0
PROGRESS=""
TERM_COLUMNS=80
TERM_ROWS=24
if [ -t 1 ] && [ "${TERM:-dumb}" != dumb ]; then ANSI=1; fi
if [ "$ANSI" -eq 1 ] && [ -z "${NO_COLOR:-}" ]; then
	BOLD=$'\033[1m' DIM=$'\033[2m' RED=$'\033[31m' GREEN=$'\033[32m' YELLOW=$'\033[33m' BLUE=$'\033[36m' RESET=$'\033[0m'
else
	BOLD='' DIM='' RED='' GREEN='' YELLOW='' BLUE='' RESET=''
fi

terminal_size() {
	local rows cols
	have stty || return 0
	read -r rows cols < <(stty size </dev/tty 2>/dev/null) || return 0
	if [[ "$rows" =~ ^[1-9][0-9]{0,3}$ ]]; then TERM_ROWS="$rows"; fi
	if [[ "$cols" =~ ^[1-9][0-9]{0,3}$ ]]; then TERM_COLUMNS="$cols"; fi
}

# Only the current activity is transient. Results and diagnostics stay in
# scrollback. Finish the line before handing the terminal to a child process.
clear_progress() {
	[ -n "$PROGRESS" ] || return 0
	printf '\r\033[K'
	PROGRESS=""
}

# say, ok, detail_ok, warn and fail live in install/lib/output.sh, loaded by
# load_install_libs after the release pin below (#1947). Nothing before that
# call may use them: argument parsing, the pin block and exec_pinned_installer
# print only through step, die, usage_die and printf. What stays here is the
# small inline printer those early paths need.
step() {
	if [ "$TUI" -eq 1 ] && [ "$ANSI" -eq 1 ]; then
		clear_progress
		PROGRESS="$*"
		if [ "$TERM_COLUMNS" -gt 5 ]; then PROGRESS="${PROGRESS:0:TERM_COLUMNS-5}"; fi
		printf '  %s…%s %s' "$BLUE" "$RESET" "$PROGRESS"
	else
		printf '\n%s==>%s %s%s%s\n' "$BLUE" "$RESET" "$BOLD" "$*" "$RESET"
	fi
}
die()  { clear_progress; printf '%sError:%s %s\n' "$RED" "$RESET" "$*" >&2; exit 1; }
# usage_die — bad invocation (unknown/missing/conflicting arguments): same
# format as die, exit 2 per docs/cli-conventions.md. Never call it inside
# $(...): that would exit only the subshell and swallow the error.
usage_die() { printf '%sError:%s %s\n' "$RED" "$RESET" "$*" >&2; exit 2; }

# ---------------------------------------------------------- interactivity ----

# A readable /dev/tty node can exist with no controlling terminal. Test the
# open in a subshell so failure cannot redirect the installer's own stderr.
have_controlling_tty() { ( : <>/dev/tty ) 2>/dev/null; }
INTERACTIVE=0
ASSUME_YES=0

# ask_yn <question> <default y|n> — returns 0 for yes.
ask_yn() {
	local q="$1" def="$2" hint ans
	if [ "$INTERACTIVE" -eq 0 ] || [ "$ASSUME_YES" -eq 1 ]; then
		[ "$def" = y ]
		return
	fi
	if [ "$def" = y ]; then hint="[Y/n]"; else hint="[y/N]"; fi
	while :; do
		printf '%s %s ' "$q" "$hint" >/dev/tty
		read -r ans </dev/tty || ans=""
		case "${ans:-$def}" in
		[Yy]*) return 0 ;;
		[Nn]*) return 1 ;;
		esac
	done
}

# ---------------------------------------------------------------- platform ----

OS="" ARCH="" IS_WSL=0
DESKTOPS="gnome plasma dms noctalia"
detect_platform() {
	case "$(uname -s)" in
	Linux) OS=linux ;;
	Darwin) OS=macos; DESKTOPS=macos ;;
	*) die "unsupported OS '$(uname -s)' — cenci supports Linux, macOS, and WSL2" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) ARCH=amd64 ;;
	arm64 | aarch64) ARCH=arm64 ;;
	*) ARCH="$(uname -m)" ;;
	esac
	if [ "$OS" = linux ] && grep -qi microsoft /proc/version 2>/dev/null; then
		IS_WSL=1
	fi
}

platform_label() {
	if [ "$IS_WSL" -eq 1 ]; then
		printf 'WSL2 (%s)' "$ARCH"
	elif [ "$OS" = macos ]; then
		printf 'macOS (%s)' "$ARCH"
	else
		printf 'Linux (%s)' "$ARCH"
	fi
}

have() { command -v "$1" >/dev/null 2>&1; }

# run_bounded <seconds> <cmd...> — run cmd with stdin detached and a hard
# timeout. Probes of binaries this installer doesn't own (e.g. `lazyboards
# --version`) must never block the run: a build that doesn't recognize the
# flag can start its TUI and wait forever for terminal input — and under
# `curl | bash` it would inherit the script's own stdin pipe as that input.
run_bounded() {
	local secs="$1" pid watchdog rc
	shift
	if have timeout; then
		timeout "$secs" "$@" </dev/null
		return $?
	fi
	"$@" </dev/null &
	pid=$!
	# The watchdog's stdout is detached so an orphaned `sleep` never holds a
	# caller's $(...) capture pipe open after cmd has already exited.
	{ sleep "$secs" && kill "$pid"; } >/dev/null 2>&1 &
	watchdog=$!
	wait "$pid" 2>/dev/null
	rc=$?
	{ kill "$watchdog" && wait "$watchdog"; } 2>/dev/null
	return "$rc"
}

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

container_runtime() {
	if have podman; then
		echo podman
	elif have docker; then
		echo docker
	else
		return 1
	fi
}

# ------------------------------------------------------------- plugin CLI ----

# claude plugin names can be qualified with the marketplace; try the qualified
# form first, fall back to the bare name for older CLIs.
plugin_cmd() {
	local action="$1" name="$2"
	claude plugin "$action" "${name}@${MARKETPLACE_NAME}" >/dev/null 2>&1 ||
		claude plugin "$action" "$name" >/dev/null 2>&1
}

plugin_installed() {
	local list
	list="$(claude plugin list 2>/dev/null)" || return 2
	claude_lists_plugin "$1" "$list"
}

claude_lists_plugin() {
	grep -Eq "(^|[[:space:]])$1@${MARKETPLACE_NAME}([[:space:]]|$)" <<<"$2"
}

marketplace_registered() {
	local list
	list="$(claude plugin marketplace list 2>/dev/null)" || return 2
	printf '%s\n' "$list" |
		grep -Eq "(^|[[:space:]])${MARKETPLACE_NAME}([[:space:]]|$)"
}

# Claude refuses `plugin marketplace add` for a marketplace that user or
# managed settings declare under extraKnownMarketplaces unless the add uses
# exactly the declared source — the cenci sandbox seeds a ref-less entry, so a
# ref-pinned add fails there. claude_declared_marketplace returns 0 when such an
# entry exists for MARKETPLACE_NAME, setting CLAUDE_DECLARED_FILE and
# CLAUDE_DECLARED_REF (empty = the repo's default branch); managed settings are
# checked first because they take precedence. Returns 1 when none is declared
# (or jq is unavailable to read one).
CLAUDE_DECLARED_FILE=""
CLAUDE_DECLARED_REF=""
claude_managed_settings_file() {
	if [ -n "${CENCI_CLAUDE_MANAGED_SETTINGS:-}" ]; then
		printf '%s\n' "$CENCI_CLAUDE_MANAGED_SETTINGS"
	elif [ "$(uname -s 2>/dev/null)" = Darwin ]; then
		printf '%s\n' "/Library/Application Support/ClaudeCode/managed-settings.json"
	else
		printf '%s\n' "/etc/claude-code/managed-settings.json"
	fi
}

claude_declared_marketplace() {
	local f ref managed
	CLAUDE_DECLARED_FILE=""
	CLAUDE_DECLARED_REF=""
	have jq || return 1
	managed="$(claude_managed_settings_file)"
	for f in "$managed" "$HOME/.claude/settings.json"; do
		[ -f "$f" ] || continue
		ref="$(jq -er --arg n "$MARKETPLACE_NAME" \
			'.extraKnownMarketplaces[$n].source | select(type == "object") | (.ref // "")' \
			"$f" 2>/dev/null)" || continue
		CLAUDE_DECLARED_FILE="$f"
		CLAUDE_DECLARED_REF="$ref"
		return 0
	done
	return 1
}

# Only the plain, official declaration belongs to the installer's automatic
# repair. An explicit ref, different source, or extra options are user policy.
# Emit the repaired document; jq -e rejects a nonmatching declaration.
claude_without_default_marketplace() {
	local file="$1" ref="$2"
	jq -e --arg n "$MARKETPLACE_NAME" --arg repo "$MARKETPLACE_REPO" --arg ref "$ref" '
		.extraKnownMarketplaces[$n] as $entry
		| select(($entry.source.ref == $ref or ($ref == "" and $entry.source.ref == null))
			and (($entry | del(.source.ref)) == {source: {source: "github", repo: $repo}}))
		| del(.extraKnownMarketplaces[$n])' "$file"
}

# Remove a redundant declaration only after a private, unique backup and a
# same-directory staged rewrite. Never replace a symlink or a concurrent edit.
# Return 0 for an ineligible declaration as well; the caller checks whether
# CLAUDE_DECLARED_FILE was cleared to decide which registration path to use.
claude_repair_default_marketplace() {
	local file="$1" ref="$2" managed backup tmp
	[ -f "$file" ] && [ ! -L "$file" ] || return 0
	claude_without_default_marketplace "$file" "$ref" >/dev/null 2>&1 || return 0
	managed="$(claude_managed_settings_file)"
	if [ -e "$managed" ] && ! jq -e 'type == "object"' "$managed" >/dev/null 2>&1; then
		warn "Claude: automatic marketplace repair skipped because managed settings could not be read: $managed"
		return 0
	fi
	backup="$(mktemp "$file.cenci-backup.XXXXXX")" || return 1
	[ -n "$backup" ] && [ -f "$backup" ] || return 1
	if ! cp "$file" "$backup"; then
		rm -f "$backup"
		return 1
	fi
	say "  Claude settings backup: $backup"
	tmp="$(mktemp "$file.cenci-tmp.XXXXXX")" || return 1
	[ -n "$tmp" ] && [ -f "$tmp" ] || return 1
	# cp -p preserves the original settings' permissions on the replacement;
	# the backup retains mktemp's private permissions.
	if ! cp -p "$file" "$tmp" ||
		! claude_without_default_marketplace "$backup" "$ref" >"$tmp" ||
		[ -L "$file" ] || ! cmp -s "$file" "$backup" ||
		! mv -f "$tmp" "$file"; then
		rm -f "$tmp"
		return 1
	fi
	ok "Claude: removed redundant extraKnownMarketplaces.$MARKETPLACE_NAME from $file; the installer selects $RESOLVED_REF"
	CLAUDE_DECLARED_FILE=""
	CLAUDE_DECLARED_REF=""
}

codex_plugin_installed() {
	local list
	list="$(codex plugin list 2>/dev/null)" || return 2
	codex_lists_plugin "$1" "$list"
}

# Codex 0.177 prints the status column as "installed, enabled"; older releases
# printed a bare "installed". The status must start the column, so a
# "not installed" row never counts.
codex_lists_plugin() {
	grep -Eq "^$1@${MARKETPLACE_NAME}[[:space:]]+installed([[:space:],]|$)" <<<"$2"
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
require_idle_codex() {
	local processes pid uid state comm seen_self=0
	local retry="cenci update"
	if [ "$MODE" = install ]; then retry="the installer"; fi
	local remedy="Close Codex and any shared app-server, then rerun $retry from a separate terminal. Keep Codex closed until it finishes."
	local unknown="Codex: cannot verify whether hooks are in use. Check that ps works. $remedy"
	processes="$(LC_ALL=C exec ps -A -ww -o pid= -o uid= -o state= -o comm= 2>/dev/null)" || die "$unknown"
	while read -r pid uid state comm; do
		if [[ ! "$pid" =~ ^[0-9]+$ || ! "$uid" =~ ^[0-9]+$ || -z "$state" || -z "$comm" ]]; then
			die "$unknown"
		fi
		[ "$uid" = "$EUID" ] || continue
		if [ "$pid" = "$$" ]; then seen_self=1; fi
		case "$state" in Z*) continue ;; esac
		# macOS can include the path. Linux can truncate comm to 15 bytes.
		case "${comm##*/}" in
		codex | Codex | codex-x86_64-* | codex-aarch64-* | codex-arm64-* | codex-x64-*)
			die "Codex is running. Replacing its plugin files could break trusted hooks. $remedy"
			;;
		esac
	done <<<"$processes"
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

codex_marketplace_registered() {
	local list
	list="$(codex plugin marketplace list 2>/dev/null)" || return 2
	printf '%s\n' "$list" |
		grep -Eq "^${MARKETPLACE_NAME}([[:space:]]|$)"
}

# claude_plugin_version <plugin> — version of the exact <plugin>@cenci record
# in Claude's authoritative active-install state
# (~/.claude/plugins/installed_plugins.json), preferring the "user"-scope
# record when multiple coexist, else the first record. Prints nothing (and
# never fails) when the file, jq, or a valid semver version is unavailable —
# a missing/corrupt authoritative record falls back to ok_updated's non-fatal
# wording rather than breaking the update.
claude_plugin_version() {
	local plugin="$1" meta version
	meta="$HOME/.claude/plugins/installed_plugins.json"
	[ -f "$meta" ] || return 0
	have jq || return 0
	version="$(jq -r --arg key "${plugin}@${MARKETPLACE_NAME}" \
		'(.plugins[$key] // []) as $r | ([$r[] | select(.scope=="user") | .version][0] // $r[0].version // empty)' \
		"$meta" 2>/dev/null)" || return 0
	[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 0
	printf '%s\n' "$version"
}

# codex_plugin_version <plugin> — version of the exact <plugin>@cenci entry
# from Codex's authoritative active-install state (`codex plugin list
# --json`'s `.installed[]`, matched by `.pluginId`), mirroring
# update_codex_plugins' parsing in sandbox/lib/migrate-settings.sh. Prints
# nothing (and never fails) when jq is unavailable, the command fails, its
# output isn't valid JSON, or no valid semver version is found.
codex_plugin_version() {
	local plugin="$1" versions_json version
	have jq || return 0
	versions_json="$(codex plugin list --json 2>/dev/null)" || return 0
	jq -e . <<<"$versions_json" >/dev/null 2>&1 || return 0
	version="$(jq -r --arg id "${plugin}@${MARKETPLACE_NAME}" \
		'[.installed[]? | select(.pluginId == $id) | .version][0] // empty' \
		<<<"$versions_json" 2>/dev/null)" || return 0
	[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 0
	printf '%s\n' "$version"
}

# installed_plugin_version <claude|codex> <plugin> — active installed version
# of <plugin>, resolved from the client's own authoritative install state
# (never plugin-cache manifest mtimes, which are not authoritative — see the
# resolvers above). Prints nothing when that state is absent, unreadable, or
# yields no valid semver.
installed_plugin_version() {
	local client="$1" plugin="$2"
	case "$client" in
	claude) claude_plugin_version "$plugin" ;;
	codex) codex_plugin_version "$plugin" ;;
	esac
}

# Keep successful actions until the final client inventories confirm them.
# Failures still print immediately, including in the plain log.
plugin_result() {
	local label="$1" action="$2" old="${3:-}" new="${4:-}" result
	result="$action"
	if [ -n "$old" ] && [ -n "$new" ] && [ "$old" != "$new" ]; then
		result="$old → $new"
	elif [ -n "$new" ] && [ "$old" = "$new" ]; then
		if [ "$TUI" -eq 1 ]; then result="$new · current"; else result="$new (already up to date)"; fi
	elif [ -n "$new" ]; then
		result="updated to $new"
	fi
	if [ "$label" = Claude ]; then
		claude_results[row]="$result"
	else
		codex_results[row]="$result"
	fi
}

plugin_table() {
	local p name i=0 left right dual=0
	clear_progress
	if [ "$HAS_CLAUDE" -eq 1 ] && [ "$HAS_CODEX" -eq 1 ]; then dual=1; fi
	if [ "$dual" -eq 1 ] && [ "$TERM_COLUMNS" -lt 62 ]; then
		# Stack the two results to avoid wrapping a version transition.
		for p in $SELECTED; do
			printf '  %s%s%s\n' "$BOLD" "$(plugin_label "$p")" "$RESET"
			printf '   %-12s%s\n' "Claude Code" "${claude_results[i]:-—}" Codex "${codex_results[i]:-—}"
			i=$((i + 1))
		done
	else
		printf '  %s%-12s' "$DIM" Plugin
		if [ "$HAS_CLAUDE" -eq 1 ]; then printf '%-25s' "Claude Code"; fi
		if [ "$HAS_CODEX" -eq 1 ]; then printf 'Codex'; fi
		printf '%s\n' "$RESET"
		for p in $SELECTED; do
			name="$(plugin_label "$p")"
			left="${claude_results[i]:-—}" right="${codex_results[i]:-—}"
			printf '  %s%-12s%s' "$BOLD" "$name" "$RESET"
			if [ "$HAS_CLAUDE" -eq 1 ]; then
				printf '%s' "$left"
				if [ "$dual" -eq 1 ]; then printf '%*s' "$((25 - ${#left}))" ''; fi
			fi
			if [ "$HAS_CODEX" -eq 1 ]; then printf '%s' "$right"; fi
			printf '\n'
			i=$((i + 1))
		done
	fi
	printf '\n'
}

plugin_label() {
	case "$1" in
	cenci) printf 'Flow' ;;
	cenci-watch) printf 'Watch' ;;
	cenci-sandbox) printf 'Sandbox' ;;
	esac
}

# find_plugin_path <relative-path> — resolve a file inside the installed
# marketplace checkout (stable across plugin updates), falling back to the
# versioned plugin cache.
find_plugin_path() {
	local rel="$1" f
	for f in \
		"$HOME/.claude/plugins/marketplaces/$MARKETPLACE_NAME/$rel" \
		"$HOME/.codex/plugins/marketplaces/$MARKETPLACE_NAME/$rel"; do
		[ -e "$f" ] && { printf '%s\n' "$f"; return 0; }
	done
	case "$rel" in
	sandbox/*)
		rel=${rel#sandbox/}
		for f in \
			"$HOME"/.claude/plugins/cache/*/cenci-sandbox/*/"$rel" \
			"$HOME"/.codex/plugins/cache/*/cenci-sandbox/*/"$rel"; do
			[ -e "$f" ] && { printf '%s\n' "$f"; return 0; }
		done
		;;
	watch/plugin/*)
		rel=${rel#watch/plugin/}
		for f in \
			"$HOME"/.claude/plugins/cache/"$MARKETPLACE_NAME"/cenci-watch/*/"$rel" \
			"$HOME"/.codex/plugins/cache/"$MARKETPLACE_NAME"/cenci-watch/*/"$rel"; do
			[ -e "$f" ] && { printf '%s\n' "$f"; return 0; }
		done
		;;
	flow/*)
		rel=${rel#flow/}
		for f in \
			"$HOME"/.claude/plugins/cache/*/cenci/*/"$rel" \
			"$HOME"/.codex/plugins/cache/*/cenci/*/"$rel"; do
			[ -e "$f" ] && { printf '%s\n' "$f"; return 0; }
		done
		;;
	esac
	return 1
}

# ------------------------------------------------------------ tmux defaults ----

# The shipped tmux config (watch/plugin/tmux/tmux.conf) is installed as a
# managed copy at ${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf. Its first
# line is a header carrying the sha256 of every byte after that line, so the
# installer can tell its own unmodified copy (safe to refresh or remove) from a
# user-edited or foreign file (never touched). The file is loaded only by the
# dedicated `tmux -L cenci` server and is never written to a personal tmux
# config path.
TMUX_DEFAULTS_ASSET_REL="watch/plugin/tmux/tmux.conf"
TMUX_DEFAULTS_HEADER_PREFIX='# cenci-managed tmux defaults — sha256='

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

# ------------------------------------------------------------------ doctor ----

# check <label> <required|optional> <hint> <cmd...>
check() {
	local label="$1" kind="$2" hint="$3"
	shift 3
	if "$@" >/dev/null 2>&1; then
		detail_ok "$label"
		return 0
	fi
	if [ "$kind" = required ]; then
		fail "$label — $hint"
		DOCTOR_FAILED=1
	else
		warn "$label — $hint"
	fi
	return 1
}

# cenci_binary_for_doctor resolves the installed cenci binary the
# same way a running agent session would: a bare `cenci` on PATH first
# (the bootstrap-maintained ~/.local/bin link, or the Codex-only manual-install
# case), falling back to the version-pinned plugin cache directly so doctor can
# still report daemon state before that PATH link exists (e.g. right after a
# fresh install, before the first agent session bootstraps it). cached_cenci_binary
# is defined further down this file but, like every function here, is available
# by the time run_doctor actually runs (MODE dispatch happens after the whole
# script is parsed).
cenci_binary_for_doctor() {
	if have cenci; then
		command -v cenci
		return 0
	fi
	cached_cenci_binary
}

# cenci_binary_version <bin> prints the first line of `<bin> version`, reduced
# to printable characters (e.g. `cenci 2.43.1`), and returns 0. It returns 1,
# printing nothing, when the verb fails or yields no printable first line, so
# callers capture it with $(...) and fall back to "version unknown".
cenci_binary_version() {
	local out first
	out="$(run_bounded 5 "$1" version 2>/dev/null)" || return 1
	first="$(printf '%s' "${out%%$'\n'*}" | tr -cd '[:print:]')"
	[ -n "$first" ] || return 1
	printf '%s\n' "$first"
}

# check_path_shadow <active-bin> warns when the `cenci` that PATH resolves to is
# a different file than <active-bin> (the plugin-cache binary) and is older
# under sort -V or has an unreadable version — an older copy still shadows the
# fresh one. A dev build sorts after numeric versions, so it is never stale; a
# readable PATH version is never shown older than an unreadable <active-bin>
# version, so that combination never warns. The
# fix hint fits the shadow's location and never touches the file. Warn-only, so
# it never sets DOCTOR_FAILED or INSTALL_FAILED. CENCI_INSTALLER_SYSTEM_LINK is
# a test-only override of /usr/local/bin/cenci that changes hint text only.
check_path_shadow() {
	local active="$1" path_bin pv av hint
	local system_link="${CENCI_INSTALLER_SYSTEM_LINK:-/usr/local/bin/cenci}"
	local user_link="$HOME/.local/bin/cenci"
	have cenci || return 0
	path_bin="$(command -v cenci)"
	[ "$path_bin" -ef "$active" ] && return 0
	pv="$(cenci_binary_version "$path_bin" || true)"
	av="$(cenci_binary_version "$active" || true)"
	if [ -n "$pv" ]; then
		[ -n "$av" ] || return 0
		[ "${pv#cenci }" != "${av#cenci }" ] || return 0
		# sort -C: 0 = in order (PATH <= cache, stale), 1 = PATH is newer, >=2 =
		# sort could not compare — a stale-looking binary we cannot rank is
		# reported rather than hidden.
		printf '%s\n%s\n' "${pv#cenci }" "${av#cenci }" | sort -V -C 2>/dev/null
		[ "$?" -ne 1 ] || return 0
	fi
	if [ "${CENCI_SANDBOX:-}" = 1 ] && [ "$path_bin" = "$system_link" ]; then
		hint="this is the host binary mounted when this sandbox container was created; update cenci on the host, then run cenci sandbox stop <name> on the host and relaunch"
	elif [ -L "$path_bin" ] && [ "$path_bin" = "$user_link" ]; then
		hint="re-point it at the plugin binary: ln -sf \"$active\" \"$user_link\""
	elif [ -L "$path_bin" ] && [ "$path_bin" = "$system_link" ]; then
		hint="re-link it: sudo ln -sf \"$user_link\" $path_bin"
	elif [ -L "$path_bin" ]; then
		hint="re-link it: ln -sf \"$user_link\" $path_bin"
	else
		hint="left untouched; remove it or replace it with a link to ~/.local/bin/cenci"
	fi
	warn "cenci on PATH is $path_bin (${pv:-version unknown}) but the active plugin binary is $active (${av:-version unknown}) — $hint"
}

# post_setup_cenci_checks <cache-bin> runs the checks that need the binary
# step_cenci_watch_setup just provisioned: hook health against it, then the
# PATH-shadow check. Skipped when no binary was provisioned.
post_setup_cenci_checks() {
	[ -n "${1:-}" ] || return 0
	doctor_hook_health "$1"
	check_path_shadow "$1"
}

# doctor_daemon_status reports whether the cenci daemon is alive via
# `cenci daemon status` (exit 0 = running, exit 1 = not running — see
# runDaemonStatus in watch/main.go). A missing binary is reported like any
# other missing component (warn, not a hard doctor failure) since the daemon
# self-bootstraps on the first agent session; an idle daemon is equally
# expected and not treated as an error either.
doctor_daemon_status() {
	local bin
	if ! bin="$(cenci_binary_for_doctor)"; then
		warn "cenci daemon — binary not found yet (bootstraps on your first agent session)"
		return 0
	fi
	if "$bin" daemon status >/dev/null 2>&1; then
		ok "cenci daemon: running"
	else
		warn "cenci daemon: not running — run: cenci daemon start (it also starts on your next agent session, or at login with the login service)"
	fi
	doctor_service_status "$bin"
}

# service_status_token <bin> prints the token of `cenci daemon service-status`
# (`service: <enabled|disabled|not-installed|unsupported>`) and returns 0. It
# returns 1 and prints nothing on a non-zero exit (an older binary without the
# subverb exits 2 with "unknown subcommand"), a timeout, or a first line that is
# not one of the four tokens, so callers treat "no answer" as "say nothing".
service_status_token() {
	local out first
	out="$(run_bounded 10 "$1" daemon service-status 2>/dev/null)" || return 1
	first="${out%%$'\n'*}"
	case "$first" in
		"service: enabled" | "service: disabled" | "service: not-installed" | "service: unsupported")
			printf '%s\n' "${first#service: }"
			;;
		*) return 1 ;;
	esac
}

# doctor_service_status <bin> reports the login service state right after the
# running/not-running line. Warn/info only: it never sets DOCTOR_FAILED, and it
# prints nothing when service_status_token has no answer.
doctor_service_status() {
	local token
	token="$(service_status_token "$1")" || return 0
	case "$token" in
		enabled) ok "cenci daemon service: enabled (starts at login)" ;;
		not-installed) warn "cenci daemon service: not installed — to start at login run: cenci daemon install-service" ;;
		disabled) warn "cenci daemon service: installed but disabled — run: cenci daemon install-service" ;;
		unsupported) say "  cenci daemon service: unsupported on this host" ;;
	esac
}

# setup_cenci_login_service <cache-bin> starts the cenci daemon at
# login (systemd user unit / launchd agent, via `cenci daemon install-service`).
# Install mode only — update mode never prompts — and only when the provisioned
# binary reports `not-installed`: an installed service (enabled or disabled), an
# unsupported host, or a binary that predates service-status all skip the offer.
# --no-login-service (LOGIN_SERVICE=no) declines it. A failing install-service
# warns and leaves INSTALL_FAILED untouched, like the other optional steps.
setup_cenci_login_service() {
	local bin="${1:-}" token
	[ "$MODE" = install ] || return 0
	[ -n "$bin" ] || return 0
	[ "$LOGIN_SERVICE" != no ] || return 0
	token="$(service_status_token "$bin")" || return 0
	[ "$token" = not-installed ] || return 0
	clear_progress
	if "$bin" daemon install-service </dev/null; then
		ok "cenci daemon login service installed — the daemon now starts at login"
	else
		warn "could not install the cenci daemon login service — run: cenci daemon install-service"
	fi
}

# hook_health_dir_ok <dir> — the reader-side store check, kept in sync with the
# writers (internal/hookhealth, plugin/lib/hook-health.sh) and hardenDir in
# watch/pkg/watch/socket.go: a real directory (not a symlink), owned by the
# current user, with no group/other-writable bits. Creates nothing.
hook_health_dir_ok() {
	local dir="$1"
	[ -d "$dir" ] && [ ! -L "$dir" ] && [ -O "$dir" ] || return 1
	# Positive form: a missing or failing `find` prints nothing, so this fails
	# closed instead of treating the directory as safe.
	[ -n "$(find "$dir" -prune ! -perm -020 ! -perm -002 -print 2>/dev/null)" ]
}

# hook_health_store_dir prints the hook-health store leaf,
# `<state>/cenci/hook-health`, and returns 0; it returns 1 (printing nothing)
# when no store resolves. <state> is an absolute XDG_STATE_HOME, else
# $HOME/.local/state — like the writers, never resolved from a relative HOME.
hook_health_store_dir() {
	local state
	case "${XDG_STATE_HOME:-}" in
		/*) state="$XDG_STATE_HOME" ;;
		*)
			case "${HOME:-}" in
				/*) state="$HOME/.local/state" ;;
				*) return 1 ;;
			esac
			;;
	esac
	printf '%s\n' "$state/cenci/hook-health"
}

# hook_health_store_untrusted <dir> returns 0 when the store at <dir> (the leaf
# printed by hook_health_store_dir) exists but is untrusted, so the writers
# refuse to record: the state root is present and fails hook_health_dir_ok, or
# the root is trusted and the leaf is present and fails it. It returns 1 for an
# absent root, or a trusted root with an absent leaf. Presence is
# `[ -e ] || [ -L ]`, the writers' own absence test (_hh_dir), so a dangling
# symlink is present. Shell cannot tell a permission-denied lstat from
# not-exist, so a parent the user cannot search reads as absent here, whereas
# internal/hookhealth counts that as untrusted. The same holds for ENOTDIR (a
# path component is a regular file) and ELOOP (a symlink loop): the shell reads
# both as absent while the Go reader reports untrusted. This divergence is
# known, documented and warn-only. Creates and repairs nothing.
hook_health_store_untrusted() {
	local dir="$1" root="${1%/*}"
	[ -e "$root" ] || [ -L "$root" ] || return 1
	hook_health_dir_ok "$root" || return 0
	[ -e "$dir" ] || [ -L "$dir" ] || return 1
	! hook_health_dir_ok "$dir"
}

# hook_health_record <missing-binary|bootstrap-failure> prints
# "<age-seconds> <client>" for a valid, fresh (<= 24 h) record of that category
# and returns 0; any other state (unknown category, no state root, unsafe dir,
# absent/symlinked/oversized/malformed/future-dated/stale record) returns 1 —
# invalid records count as absent, never as a failure or as health. The record
# is the plain-text `<epoch> <claude|codex>` line the watch wrappers write when
# no cenci binary resolves (missing-binary) or installing it fails
# (bootstrap-failure).
hook_health_record() {
	local category="$1" dir rec line client ts now age
	case "$category" in
		missing-binary | bootstrap-failure) ;;
		*) return 1 ;;
	esac
	dir="$(hook_health_store_dir)" || return 1
	rec="$dir/$category"
	hook_health_dir_ok "${dir%/*}" && hook_health_dir_ok "$dir" || return 1
	[ -f "$rec" ] && [ ! -L "$rec" ] && [ -O "$rec" ] || return 1
	[ -n "$(find "$rec" -prune -size -33c -print 2>/dev/null)" ] || return 1
	IFS= read -r line <"$rec" || return 1
	{ IFS= read -r line && IFS= read -r _; } <"$rec" && return 1
	[[ "$line" =~ ^([0-9]{1,12})\ (claude|codex)$ ]] || return 1
	ts="${BASH_REMATCH[1]}"
	client="${BASH_REMATCH[2]}"
	now="$(date +%s 2>/dev/null)" || return 1
	[[ "$now" =~ ^[0-9]+$ ]] || return 1
	ts=$((10#$ts))
	# A timestamp more than 5 s ahead of the clock is not trustworthy.
	[ "$ts" -le $((now + 5)) ] || return 1
	age=$((now - ts))
	[ "$age" -ge 0 ] || age=0
	[ "$age" -le 86400 ] || return 1
	printf '%s %s\n' "$age" "$client"
}

# doctor_hook_health reports whether suppressed hook failures were recorded
# (watch hook-health store, #1239) as ok or warn — never a hard doctor failure
# and never DOCTOR_FAILED. With a binary it matches the stable first line of
# `cenci daemon hook-health` (`hook health: <healthy|recovered|no-evidence|
# current-failure>`); a non-zero exit (an older binary without the subverb
# exits 2 with "unknown subcommand") or an unrecognized first line warns
# "reporter unavailable", naming the binary's path and `cenci version`. The
# optional first argument is the binary to check (install/update runs pass the
# plugin-cache binary they just provisioned); without it the binary comes from
# cenci_binary_for_doctor (PATH first) and the warnings end in `run: cenci
# update`, which an install/update run never prints. In the no-evidence case a
# line 2 starting `  untrusted store:` (the reporter's fixed reason line) makes
# doctor print its own fixed untrusted warning instead; no other state looks at
# line 2 for that prefix. With no binary it first reports an untrusted store,
# else reads the missing-binary and bootstrap-failure records directly (one warn
# per fresh record), else warns that no record was found.
doctor_hook_health() {
	local bin dir out first line2 detail rec age client category printed ver
	# One fixed text for both branches, so they cannot drift apart.
	local untrusted_msg="hook health: no evidence — the hook-health store is untrusted (symlinked, foreign-owned or group/other-writable), so hooks cannot record; fix its owner and permissions"
	bin="${1:-}"
	[ -n "$bin" ] || bin="$(cenci_binary_for_doctor)" || bin=""
	if [ -n "$bin" ]; then
		if ! out="$("$bin" daemon hook-health 2>/dev/null)"; then
			ver="$(cenci_binary_version "$bin" || true)"
			if [ -n "${1:-}" ]; then
				warn "hook health: reporter unavailable — $bin (${ver:-version unknown}): the installed cenci-watch release has no hook-health reporter"
			else
				warn "hook health: reporter unavailable — $bin (${ver:-version unknown}) predates it; run: cenci update"
			fi
			return 0
		fi
		first="${out%%$'\n'*}"
		case "$first" in
			"hook health: healthy")
				if [ "$TUI" -eq 1 ]; then ok "Hooks healthy"; else ok "hook health: healthy (hook events are reaching the daemon)"; fi
				;;
			"hook health: recovered")
				ok "hook health: recovered (an earlier hook failure was superseded by a successful delivery)"
				;;
			"hook health: no-evidence")
				# Single-line output has no line 2 (`${out#*$'\n'}` would return
				# the whole string), so only look when a newline is present.
				line2=""
				case "$out" in
					*$'\n'*)
						line2="${out#*$'\n'}"
						line2="${line2%%$'\n'*}"
						;;
				esac
				case "$line2" in
					"  untrusted store:"*)
						warn "$untrusted_msg"
						;;
					*)
						warn "hook health: no evidence yet (absent or stale records are not proof hooks work) — details: cenci daemon hook-health"
						;;
				esac
				;;
			"hook health: current-failure")
				detail="$(printf '%s\n' "$out" | sed -n '2{s/^[[:space:]]*//;p;}' | tr -cd '[:print:]')"
				warn "hook health: current failure${detail:+ — $detail} — details: cenci daemon hook-health"
				;;
			*)
				ver="$(cenci_binary_version "$bin" || true)"
				if [ -n "${1:-}" ]; then
					warn "hook health: reporter unavailable — unrecognized output from $bin (${ver:-version unknown})"
				else
					warn "hook health: reporter unavailable — unrecognized output from $bin (${ver:-version unknown}); run: cenci update"
				fi
				;;
		esac
		return 0
	fi
	if dir="$(hook_health_store_dir)" && hook_health_store_untrusted "$dir"; then
		warn "$untrusted_msg"
		return 0
	fi
	printed=0
	for category in missing-binary bootstrap-failure; do
		rec="$(hook_health_record "$category")" || continue
		age="${rec%% *}"
		client="${rec#* }"
		case "$category" in
			missing-binary)
				warn "hook health: cenci binary was missing when a ${client} hook last ran ($((age / 60))m ago) — it bootstraps on your next agent session; if it persists, run: cenci update"
				;;
			bootstrap-failure)
				warn "hook health: installing the cenci binary failed when a ${client} hook last ran ($((age / 60))m ago) — check the bootstrap log and network access, then restart the session; if it persists, run: cenci update"
				;;
		esac
		printed=1
	done
	if [ "$printed" -eq 0 ]; then
		warn "hook health: no evidence yet — cenci binary not found and no recent missing-binary or bootstrap-failure record found (not proof hooks work)"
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

# check_stale_marketplace_pin <client> — the only signal a stranded pre-#678
# install can ever get (#700): compares <client>'s managed marketplace
# checkout's currently-pinned ref (`git -C <dir> describe --tags
# --exact-match HEAD`, the same primitive the update-mode bootstrap gate
# uses) against the newest published release (cenci_latest_ref), and on
# mismatch warns with the exact remove/re-add/update recovery commands.
# Read-only like check_stale_tmux_vars: never writes to the checkout, and
# never sets DOCTOR_FAILED — this is optional/informational, not a hard
# doctor failure. Must degrade gracefully offline: a failed cenci_latest_ref
# probe reports that the latest release could not be determined and is never
# conflated with "the pin is stale" (AC8). Silently returns (no signal
# either way) when the checkout isn't present, or its current ref can't be
# determined (not a git repo, or an unexpected non-exact-tag state) — there
# is nothing conclusive to warn about in either case.
check_stale_marketplace_pin() {
	local client="$1" dir latest current add_cmd
	dir="${HOME}/.${client}/plugins/marketplaces/cenci"
	[ -d "$dir" ] || return 0
	# A settings-declared marketplace tracks its declared source on purpose,
	# and the remove+re-add recovery below would be refused for it.
	if [ "$client" = claude ] && claude_declared_marketplace; then
		return 0
	fi
	# Resolve the checkout's own currently-pinned ref first, before ever
	# probing the network: a directory that merely looks like a checkout
	# (not actually git-tracked, or not checked out at an exact tag) has no
	# pin to compare — nothing conclusive to warn about — and must never
	# trigger a network round-trip in that case.
	current="$(git -C "$dir" describe --tags --exact-match HEAD 2>/dev/null)" || return 0
	if ! latest="$(cenci_latest_ref)"; then
		warn "${client}: could not determine the latest release — offline, or no release has been published yet; cannot check whether the marketplace pin is stale"
		return 0
	fi
	[ "$current" = "$latest" ] && return 0
	if [ "$client" = codex ]; then
		add_cmd="codex plugin marketplace add ${MARKETPLACE_REPO} --ref ${latest}"
	else
		add_cmd="claude plugin marketplace add ${MARKETPLACE_REPO}@${latest}"
	fi
	warn "${client}: marketplace pin is stale — registered at ${current}, latest release is ${latest}. This install predates #678's remove+re-add fix, so cenci update alone cannot repoint it; recover with:
    ${client} plugin marketplace remove cenci
    ${add_cmd}
    cenci update"
}

doctor_codex_support() {
	[ "$HAS_CODEX" -eq 1 ] || return 0
	local raw version config method notifications project_root
	raw="$(codex --version 2>/dev/null || true)"
	version="$(printf '%s' "$raw" | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)"
	if [ -n "$version" ] && printf '%s\n%s\n' "0.166.0" "$version" | sort -V -C 2>/dev/null; then
		ok "Codex ${version} meets cenci's minimum version 0.166.0"
	else
		warn "Codex ${version:-unknown} is unsupported — cenci requires 0.166.0 or newer"
	fi
	# Executable workflow runtime, reported apart from plugin installation (#1233):
	# the Codex workflows run flow/codex/*.mjs helpers, so they need Node on PATH.
	# Warn only (Codex is an optional client). The threshold repeats MIN_NODE_MAJOR in
	# flow/codex/require-runtime.sh; flow/codex/require-runtime.test.sh checks they match.
	local node_min_major=18
	local node_raw="" node_version="" node_found="none"
	if command -v node >/dev/null 2>&1; then
		node_raw="$(node --version 2>/dev/null || true)"
		# Same grammar as require-runtime.sh, matched against the whole output: v<1-6 digits>.<1-6>.<1-6>
		# then nothing, or a -pre-release / +build tail. Anything else is unparseable, so doctor
		# and the gate cannot disagree about a given `node --version`.
		local node_re='^v([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})([-+].*)?$'
		if [[ "$node_raw" =~ $node_re ]]; then
			node_version="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.${BASH_REMATCH[3]}"
		fi
		node_found="${node_version:-unparseable}"
	fi
	if [ -n "$node_version" ] && [ "${node_version%%.*}" -ge "$node_min_major" ] 2>/dev/null; then
		ok "Codex workflow runtime: Node ${node_version} on PATH"
	else
		warn "Codex workflow runtime not executable: Node.js ${node_min_major}+ not found on PATH (found: ${node_found}) — the cenci plugin can be installed while its workflows cannot run; install Node ${node_min_major}+"
	fi
	config="${CODEX_HOME:-$HOME/.codex}/config.toml"
	project_root="$(git rev-parse --show-toplevel 2>/dev/null || true)"
	method="$(grep -E '^[[:space:]]*notification_method[[:space:]]*=' "$config" 2>/dev/null | tail -1 | cut -d= -f2- | tr -d ' "')"
	notifications="$(grep -E '^[[:space:]]*notifications[[:space:]]*=' "$config" 2>/dev/null | tail -1 | cut -d= -f2- | sed 's/^[[:space:]]*//')"
	[ -n "$notifications" ] && say "    Codex tui.notifications: $notifications"
	if [ -n "$method" ]; then say "    Codex notification_method: $method"; else say "    Codex notification_method: default (terminal-dependent)"; fi
	if [ "$method" = "bel" ] || [ -z "$method" ]; then
		warn "Codex BEL notifications may trigger tmux's native red-background bell; set notification_method = \"osc9\" yourself if unwanted"
	fi
	if [ -n "$project_root" ] && [ -f "$project_root/.cenci/config.json" ]; then ok "Neutral project config: $project_root/.cenci/config.json"
	elif [ -n "$project_root" ] && [ -f "$project_root/.claude/config.json" ]; then warn "Legacy-only project config: run cenci:configure to migrate to .cenci/config.json"
	elif [ -n "$project_root" ]; then warn "No .cenci/config.json in this project"
	fi
	warn "Codex hook protection is not verified by doctor: pending or unapproved hooks are inactive protection, so review them with /hooks after plugin updates; implement, address-review, refactor, ci-repair, babysit-attention, refine, configure, maintain, sync and babysit's arm step run a guard canary and refuse until it passes; cn xt sessions are 'hook trust bypassed by launcher (explicit flag)'; cenci never changes trust"
}

# sysbox_runc_version <path> — resolves the sysbox-runc version string per
# #630's Q2 fallback chain: first exec <path> (the runtime path docker info's
# Runtimes JSON reported for the sysbox-runc entry) with --version, then fall
# back to a bare `sysbox-runc --version` on PATH if <path> is empty/
# unusable/yields no version, else report "unknown". The candidate version
# token (the last whitespace-separated field of the version output's first
# line) is validated with a whole-string `[[ =~ ]]` regex — not line-oriented
# grep — before being trusted for display (per the project's own
# whole-string-validation lesson), so a truncated/malformed version string
# can never masquerade as a real one.
sysbox_runc_version() {
	local path="$1" raw="" line token
	if [ -n "$path" ] && [ -x "$path" ]; then
		raw="$("$path" --version 2>/dev/null)" || raw=""
	fi
	if [ -z "$raw" ] && have sysbox-runc; then
		raw="$(sysbox-runc --version 2>/dev/null)" || raw=""
	fi
	line="$(printf '%s\n' "$raw" | head -1)"
	token="${line##* }"
	if [[ "$token" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)*$ ]]; then
		printf '%s' "$token"
	else
		printf 'unknown'
	fi
}

# doctor_sysbox reports whether Docker has the sysbox-runc container runtime
# registered for nested Docker (dind) sandbox sessions, and (#630) its
# registered version. On macOS it short-circuits to a platform statement
# before probing at all (#962) — see the OS check at the top of the body.
# This is an informational mirror of Go's
# sandbox.SysboxRegistered (watch/internal/sandbox/sandbox.go), which probes
# the exact same `docker info --format '{{json .Runtimes}}'` output for the
# same "sysbox-runc" key — keep both detections in sync if either changes
# (Q4: the Go helper itself stays a 3-state present/absent/error probe with
# no version; only this bash doctor check gets the 4-state + version
# treatment). Never sets DOCTOR_FAILED: sysbox is an opt-in capability,
# expected to be absent on hosts/CI that don't need it (#587). Distinguishes
# four states:
#   1. query failure — `docker info` itself failed (daemon down, permission
#      denied, misconfigured context) — reported distinctly from absence so
#      an operator doesn't mistake a broken Docker for a genuinely
#      unregistered sysbox-runc.
#   2. malformed — docker info answered, but its Runtimes JSON is
#      unparsable (validated via `jq -e .`, a real parser rather than a
#      grep-based guess, when jq is available; falls back to the old
#      presence-only grep check when jq is absent, since a curl|bash install
#      may not have jq — #630's Risks).
#   3. absent — well-formed JSON with no "sysbox-runc" key.
#   4. present — resolves and reports the sysbox-runc version via
#      sysbox_runc_version.
doctor_sysbox() {
	local runtimes
	# macOS can never register sysbox-runc: it is a Linux-only runtime
	# installed on the machine running dockerd, and there dockerd lives
	# inside Docker Desktop's unmodifiable LinuxKit VM. Reporting "not
	# registered" there would imply an install that does not exist, so say
	# what is actually true — and what the launcher does about it (#962).
	if [ "$OS" = macos ]; then
		say "    nested Docker (dind) is unavailable on macOS — sysbox-runc is Linux-only; dind repos launch without it (see sandbox/README.md#nested-docker-sysbox)"
		return 0
	fi
	if ! runtimes="$(docker info --format '{{json .Runtimes}}' 2>/dev/null)" || [ -z "$runtimes" ]; then
		say "    could not query docker info — sysbox-runc status unknown"
		return 0
	fi
	if ! have jq; then
		# No jq: fall back to the pre-#630 presence-only substring probe.
		# Cannot distinguish malformed JSON from genuine absence without a
		# real parser, but this never fails doctor either way.
		if printf '%s' "$runtimes" | grep -q '"sysbox-runc"'; then
			ok "sysbox-runc registered — nested Docker (dind) available"
		else
			say "    sysbox-runc not registered — nested Docker (dind) unavailable (see sandbox/README.md#nested-docker-sysbox)"
		fi
		return 0
	fi
	if ! printf '%s' "$runtimes" | jq -e . >/dev/null 2>&1; then
		say "    docker info returned malformed runtimes data — sysbox-runc status unknown"
		return 0
	fi
	if [ "$(printf '%s' "$runtimes" | jq -r 'has("sysbox-runc")' 2>/dev/null)" != "true" ]; then
		say "    sysbox-runc not registered — nested Docker (dind) unavailable (see sandbox/README.md#nested-docker-sysbox)"
		return 0
	fi
	local sysbox_path version
	sysbox_path="$(printf '%s' "$runtimes" | jq -r '."sysbox-runc".path // empty' 2>/dev/null)"
	version="$(sysbox_runc_version "$sysbox_path")"
	ok "sysbox-runc registered — nested Docker (dind) available (version ${version})"
}

# opencode_config_dir — OpenCode's config directory, matching the exact
# expression flow/opencode/install-skills.sh uses for its own TARGET_DIR, so
# doctor and uninstall inspect the same legacy paths. Host setup is paused, and
# the container-side permission seeding helper never touches this directory.
opencode_config_dir() {
	printf '%s' "${XDG_CONFIG_HOME:-$HOME/.config}/opencode"
}

# opencode_skills_linked — true when at least one entry exists under
# OpenCode's skills dir. Unlike Claude/Codex's plugin_installed (which queries
# the client's own CLI), OpenCode has no marketplace CLI to ask, so this is a
# direct filesystem check mirroring what flow/opencode/install-skills.sh
# itself symlinks into. Uses bash's own globbing rather than `ls`/`find` so
# it has no extra tool dependency.
opencode_skills_linked() {
	local dir entry
	dir="$(opencode_config_dir)/skills"
	[ -d "$dir" ] || return 1
	for entry in "$dir"/*; do
		if [ -e "$entry" ] || [ -L "$entry" ]; then
			return 0
		fi
	done
	return 1
}

# OPENCODE_PLUGIN_SPEC_PATTERN — an extended-regex fragment matching the
# cenci-watch OpenCode plugin's file:// spec regardless of which
# find_plugin_path branch resolved it when a legacy installer registered it:
# the marketplace-checkout branch's path ends in watch/plugin/opencode, while
# the plugin-cache fallback branch strips the watch/plugin/ prefix before
# searching, producing .../cenci-watch/<version>/opencode instead — with no
# watch/plugin/opencode substring in it at all. A single hardcoded literal
# would miss that second shape, so both are matched here. Shared by
# opencode_plugin_registered and uninstall_opencode_cleanup's jq filter so
# both registration shapes are recognized consistently.
OPENCODE_PLUGIN_SPEC_PATTERN='watch/plugin/opencode|cenci-watch/[^/"]+/opencode'

# opencode_plugin_registered — true when the cenci-watch OpenCode plugin's
# file:// spec from a legacy installation is present in
# opencode.json's .plugin array.
opencode_plugin_registered() {
	local config
	config="$(opencode_config_dir)/opencode.json"
	[ -f "$config" ] && grep -qE "$OPENCODE_PLUGIN_SPEC_PATTERN" "$config" 2>/dev/null
}

# opencode_host_allow_all <file> — true when <file> is a JSON object whose
# top-level .permission grants global allow-all, in either documented form:
# the shorthand "allow" or an object with "*": "allow". Quiet by design: a
# missing, invalid or non-object file, a non-string/object .permission, or a
# missing jq all return false with no output, because their shape cannot be
# judged. jq's short-circuiting `and` keeps non-object values away from the
# indexing that would raise a jq error; stderr is suppressed as well.
opencode_host_allow_all() {
	local config="$1"
	[ -f "$config" ] && have jq || return 1
	jq -e 'type == "object" and (.permission == "allow" or ((.permission | type) == "object" and .permission["*"] == "allow"))' \
		"$config" >/dev/null 2>&1
}

# opencode_allow_all_message <file> — the single-line finding shared by doctor
# and uninstall. cenci cannot prove it added these keys (a user may have set
# the same values), so the remediation is printed text only and never run.
opencode_allow_all_message() {
	local config="$1"
	printf '%s' "OpenCode config $config grants global allow-all permissions — older cenci versions may have added permission and autoupdate; if you did not set these yourself, remove them with: jq 'del(.permission, .autoupdate)' \"$config\" > \"$config.tmp\" && cat \"$config.tmp\" > \"$config\" && rm \"$config.tmp\""
}

# doctor_opencode_support reports whether the detected OpenCode is new enough
# to support cenci integration (>= $OPENCODE_MIN_VERSION, mirroring
# doctor_codex_support's semver-grep + sort -V -C comparison), and whether a
# provider is authenticated — checked via env vars or the presence of
# OpenCode's own auth.json, never a live API call. Cenci-integration health
# (skills linked / plugin registered) is reported separately under "Installed
# stack components" below, alongside the other per-client install state; the
# daemon-reachability piece of that same "is the integration healthy"
# question is already covered once, for every client, by doctor_daemon_status
# — not duplicated here.
doctor_opencode_support() {
	[ "$HAS_OPENCODE" -eq 1 ] || return 0
	warn "OpenCode is temporarily disabled; existing resources remain available for diagnosis and removal"
	local raw version
	raw="$(opencode --version 2>/dev/null || true)"
	version="$(printf '%s' "$raw" | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)"
	if [ -n "$version" ] && printf '%s\n%s\n' "$OPENCODE_MIN_VERSION" "$version" | sort -V -C 2>/dev/null; then
		ok "OpenCode ${version} meets the retained minimum version (integration paused)"
	else
		warn "OpenCode ${version:-unknown} is unsupported — cenci requires ${OPENCODE_MIN_VERSION} or newer"
	fi
	if [ -n "${ANTHROPIC_API_KEY:-}" ] || [ -n "${OPENAI_API_KEY:-}" ] || [ -f "${XDG_DATA_HOME:-$HOME/.local/share}/opencode/auth.json" ]; then
		ok "OpenCode provider authenticated"
	else
		warn "OpenCode provider not authenticated"
	fi
}

check_required_tools() {
	check "git" required "install git from your package manager" command -v git
	check "curl" required "install curl from your package manager" command -v curl
	check "jq" required "install jq from your package manager" command -v jq
	# Both verified bootstrap paths fail closed without cosign.
	check "cosign (installer verification)" required \
		"install cosign (https://docs.sigstore.dev/system_config/installation/) — required for cenci update's release-verification bootstrap and the default installer's fail-closed release verification" \
		command -v cosign
	if [ "$MODE" = doctor ] || selected cenci-sandbox; then
		if [ "$OS" = macos ]; then
			check "Docker or Podman" required "install Docker Desktop (https://docker.com/products/docker-desktop) or Podman" container_runtime
		else
			check "Docker or Podman" required "install docker or podman from your package manager" container_runtime
		fi
	fi
}

# Keep hard preflight failures visible before any marketplace writes. The
# full diagnostic inventory belongs in doctor and the plain-text log.
check_install() {
	DOCTOR_FAILED=0
	check_required_tools
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		check "Claude Code" required "could not query installed plugins" claude plugin list
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		check "Codex" required "could not query installed plugins" codex plugin list
	fi
	[ "$DOCTOR_FAILED" -eq 0 ] || die "Fix the required tools above and run the installer again."
}

run_doctor() {
	DOCTOR_FAILED=0
	# Hints must match how doctor was reached: standalone `cenci doctor` can
	# only point at the installer, but the install-mode preflight runs before
	# the very steps that create these items — telling a first-time installer
	# to "re-run the installer" mid-install reads as a failure loop.
	local launcher_hint="re-run the installer to create it"
	local image_hint="build it with: cenci sandbox build"
	local tmux_defaults_hint="install with: cenci-installer tmux-defaults"
	if [ "$MODE" = install ]; then
		launcher_hint="created later in this run"
		[ "$BUILD_IMAGE" = no ] || image_hint="built later in this run"
		[ "$TMUX_DEFAULTS" = no ] || tmux_defaults_hint="installed later in this run"
	fi
	step "Checking your system ($(platform_label))"

	say "  ${BOLD}Required platform dependencies${RESET}"
	check_required_tools

	say ""
	say "  ${BOLD}Supported clients (at least one required)${RESET}"
	if [ "$HAS_CLAUDE" -eq 1 ]; then ok "Claude Code detected"; else warn "Claude Code not detected"; fi
	if [ "$HAS_CODEX" -eq 1 ]; then ok "Codex detected"; else warn "Codex not detected"; fi
	doctor_codex_support
	# Only standalone doctor probes the paused OpenCode integration.
	if [ "$HAS_OPENCODE" -eq 1 ]; then
		ok "OpenCode detected"
	elif [ "$MODE" = doctor ]; then
		warn "OpenCode not detected"
	fi
	doctor_opencode_support
	if ! have_supported_client; then
		fail "no supported client — install Claude Code, Codex, or both"
		DOCTOR_FAILED=1
	fi
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		check_stale_marketplace_pin claude
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		check_stale_marketplace_pin codex
	fi

	say ""
	say "  ${BOLD}For cenci (workflow)${RESET}"
	check "gh (GitHub CLI)" optional \
		"needed for issues/PRs: https://cli.github.com" command -v gh
	if have gh; then
		check "gh authenticated" optional "run: gh auth login" gh auth status
	fi

	say ""
	say "  ${BOLD}For cenci-watch (attention)${RESET}"
	check "tmux" optional \
		"cenci's main frontend is the tmux status bar; other surfaces (waybar, macOS menu bar) still work without it" \
		command -v tmux
	check_tmux_defaults "$tmux_defaults_hint"
	check_stale_tmux_vars
	if [ "$OS" = macos ]; then
		check "SwiftBar (menu bar widget)" optional \
			"optional: brew install swiftbar — for live status in the macOS menu bar" \
			test -d /Applications/SwiftBar.app
	else
		for de in gnome plasma dms noctalia; do
			if de_detected "$de"; then
				ok "$(de_label "$de") detected — widget installable"
			fi
		done
		if have waybar; then
			ok "waybar detected — add the Cenci Watch module (see watch/README.md)"
		fi
	fi
	doctor_daemon_status
	if [ "$MODE" = install ]; then
		# The preflight runs before the plugin cache binary exists, so any
		# result here would describe the pre-install state; step_cenci_watch_setup
		# checks the binary it provisions instead.
		if selected cenci-watch; then
			say "    hook health: checked after setup later in this run"
		fi
	else
		doctor_hook_health
		local cache_bin
		if cache_bin="$(cached_cenci_binary)"; then
			check_path_shadow "$cache_bin"
		fi
	fi

	say ""
	say "  ${BOLD}Installed stack components${RESET}"
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		for p in $ALL_PLUGINS; do
			if plugin_installed "$p"; then
				ok "Claude: $p"
			elif [ "$?" -eq 2 ]; then
				fail "Claude: could not query installed plugins"
				DOCTOR_FAILED=1
				break
			else
				warn "Claude: $p not installed"
			fi
		done
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		for p in $ALL_PLUGINS; do
			if codex_plugin_installed "$p"; then
				ok "Codex: $p"
			elif [ "$?" -eq 2 ]; then
				fail "Codex: could not query installed plugins"
				DOCTOR_FAILED=1
				break
			else
				warn "Codex: $p not installed"
			fi
		done
	fi
	if [ "$HAS_OPENCODE" -eq 1 ]; then
		# No plugin-CLI query — OpenCode has none — so this is the direct
		# filesystem check the doctor_opencode_support comment above refers to.
		if opencode_skills_linked; then ok "OpenCode skills linked"; else warn "OpenCode skills not linked"; fi
		if opencode_plugin_registered; then ok "OpenCode plugin registered"; else warn "OpenCode plugin not registered"; fi
		# Warn only: a warn never sets DOCTOR_FAILED, and the host file is never edited.
		local opencode_json
		opencode_json="$(opencode_config_dir)/opencode.json"
		if opencode_host_allow_all "$opencode_json"; then
			warn "$(opencode_allow_all_message "$opencode_json")"
		fi
	fi

	say ""
	say "  ${BOLD}Launchers and container image${RESET}"
	check "cenci-installer utility" optional "$launcher_hint" test -x "$HOME/.local/bin/cenci-installer"
	if [ "$HAS_CLAUDE" -eq 1 ] || [ "$HAS_CODEX" -eq 1 ]; then
		check "cn launcher (cenci open)" optional "$launcher_hint" test -x "$HOME/.local/bin/cn"
	fi
	if runtime="$(container_runtime 2>/dev/null)"; then
		check "cenci-sandbox:latest image" optional "$image_hint" \
			"$runtime" image inspect cenci-sandbox:latest
	fi
	# Sysbox/dind requires Docker specifically (not Podman) as the outer
	# runtime, so this probe is gated on `have docker` independently of
	# container_runtime()'s podman-first preference for ordinary launches —
	# a dual-runtime host preferring Podman must still see Docker's sysbox
	# registration status (#630).
	if have docker; then
		doctor_sysbox
	fi

	if [ "$MODE" = doctor ] || [ "$BOARD_SOURCE" != absent ] || [ "$LAZYBOARDS" = yes ]; then
		say ""
		say "  ${BOLD}Board orchestration (optional)${RESET}"
	fi
	local lb_ver
	check_legacy_board_config
	if [ "$BOARD_SOURCE" = cenci ]; then
		if lb_ver="$(lazyboards_installed_version)" && [ -n "$lb_ver" ]; then
			ok "lazyboards installed (v${lb_ver})"
		else
			ok "lazyboards installed"
		fi
		if ! verify_lazyboards_resolution; then
			warn "lazyboards PATH resolution needs attention"
		fi
	elif [ "$BOARD_SOURCE" = external ]; then
		if type -P lazyboards >/dev/null; then
			ok "lazyboards installed at $BOARD_BIN (managed externally)"
		else
			warn "lazyboards is outside PATH. Add ${BOARD_BIN%/*} to PATH to use it."
		fi
	elif [ "$MODE" = doctor ]; then
		warn "lazyboards not installed — optional; install with: cenci-installer --lazyboards"
	elif [ "$LAZYBOARDS" = yes ]; then
		say "  lazyboards will be installed"
	fi

	say ""
	if [ "$DOCTOR_FAILED" -eq 1 ]; then
		say "${RED}Missing required tools — fix the ✗ items above, then re-run.${RESET}"
		return 1
	fi
	say "${GREEN}Required tools are present.${RESET} Optional warnings only affect the noted feature."
	return 0
}

# ------------------------------------------------------- plugin selection ----

SELECTED="$ALL_PLUGINS"

selected() { case " $SELECTED " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

# apply_only_selection <list> — set SELECTED from a --only value: a
# comma-separated subset of ALL_PLUGINS that must include cenci-watch (the
# cenci binary ships there). SELECTED is rebuilt in ALL_PLUGINS order, which
# also drops duplicates. Mutates the global directly and calls usage_die, so
# it must never run inside $(...).
apply_only_selection() {
	local valid_names="cenci, cenci-watch, cenci-sandbox"
	local rest="$1," name p chosen=" " new=""
	while [ -n "$rest" ]; do
		name="${rest%%,*}"
		rest="${rest#*,}"
		case "$name" in
		cenci | cenci-watch | cenci-sandbox) ;;
		"") usage_die "--only: empty plugin name — expected a comma-separated list of: $valid_names (see --help)" ;;
		*) usage_die "--only: unknown plugin '$name' — expected a comma-separated list of: $valid_names (see --help)" ;;
		esac
		chosen="$chosen$name "
	done
	for p in $ALL_PLUGINS; do
		case "$chosen" in
		*" $p "*) new="${new:+$new }$p" ;;
		esac
	done
	case " $new " in
	*" cenci-watch "*) ;;
	*) usage_die "--only must include cenci-watch: the cenci binary that flow and the sandbox launcher run ships in cenci-watch (see --help)" ;;
	esac
	SELECTED="$new"
}

# Keep the review and the update display in the signed, standalone script.
# Use indexed arrays for the Bash shipped with macOS. Keys are fixed here,
# never evaluated as shell or used as variable names.
add_choice() {
	choice_id[count]="$1"
	choice_state[count]="$2"
	choice_label[count]="$3"
	choice_hint[count]="$4"
	count=$((count + 1))
}

setup_choices() {
	local de state any_bar=0 settings bin status=""
	if selected cenci-sandbox; then
		case "$BUILD_IMAGE" in
		ask) add_choice build yes "Build sandbox if needed" "Can take a few minutes" ;;
		yes) fixed+=("Build sandbox image") ;;
		esac
	fi
	case "$TMUX_DEFAULTS" in
	ask)
		if [ "$(tmux_defaults_state "$(tmux_defaults_path)")" = absent ]; then
			add_choice tmux yes "tmux defaults" "Only on the cenci server"
		fi
		;;
	yes) fixed+=("tmux defaults") ;;
	esac
	if [ "$LOGIN_SERVICE" = ask ]; then
		# A fresh install has no binary to ask yet. Never bootstrap just
		# to populate the review. Recheck eligibility before enabling.
		if bin="$(cached_cenci_binary)"; then status="$(service_status_token "$bin")" || status=""; fi
		case "$status" in
		enabled | disabled | unsupported) LOGIN_SERVICE=no ;;
		*) add_choice login yes "Start daemon at login" "Where supported" ;;
		esac
	fi
	case "$LAZYBOARDS:$BOARD_SOURCE" in
	*:external) fixed+=("lazyboards · managed externally") ;;
	yes:*) fixed+=("Install or update lazyboards") ;;
	ask:absent) add_choice board no "Install lazyboards" "Optional kanban board" ;;
	ask:cenci) add_choice board yes "Update lazyboards" "Managed by cenci" ;;
	esac

	for de in $DESKTOPS; do
		de_detected "$de" || continue
		any_bar=1
		state=no
		if widget_installed "$de"; then state=yes; fi
		add_choice "$de" "$state" "$(de_label "$de") widget" "May restart the bar"
	done
	if [ "$OS" = linux ] && [ "$any_bar" -eq 1 ] && have sudo &&
		[ ! -e /usr/local/bin/cenci ] && [ ! -L /usr/local/bin/cenci ]; then
		add_choice link no "Desktop PATH link (sudo)" "Add cenci to /usr/local/bin"
	fi
	settings="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json"
	if [ "$HAS_CLAUDE" -eq 1 ]; then
		case "$HOST_CCLINE" in
		ask)
			if ! jq -e 'has("statusLine")' "$settings" >/dev/null 2>&1; then
				add_choice ccline no "Claude status line" "Set up ccline on the host"
			fi
			;;
		yes) fixed+=("Set up host ccline") ;;
		esac
	fi
	case "$HOST_PERMISSIONS" in
	ask) add_choice grants no "Allow all host gh commands" "Includes GitHub API writes" ;;
	yes) fixed+=("Allow all host gh commands · includes API writes") ;;
	esac
}

apply_choices() {
	local i state
	for ((i=0; i<count; i++)); do
		state="${choice_state[i]}"
		case "${choice_id[i]}" in
		build) if [ "$state" = no ]; then BUILD_IMAGE=no; fi ;;
		tmux) TMUX_DEFAULTS="$state" ;;
		login) LOGIN_SERVICE="$state" ;;
		board) LAZYBOARDS="$state" ;;
		link) GUI_LINK="$state" ;;
		ccline) HOST_CCLINE="$state" ;;
		grants) HOST_PERMISSIONS="$state" ;;
		*) if [ "$state" = yes ]; then WIDGETS="$WIDGETS ${choice_id[i]}"; fi ;;
		esac
	done
}

install_heading() {
	local clients="" plugins="" ref_gap="   " platform_gap="  ·  "
	if [ "$HAS_CLAUDE" -eq 1 ]; then clients="Claude Code"; fi
	if [ "$HAS_CODEX" -eq 1 ]; then clients="${clients:+$clients + }Codex"; fi
	clear_progress
	if [ "$TERM_COLUMNS" -lt 40 ]; then ref_gap=$'\n  ' platform_gap=$'\n  '; fi
	printf '  %s  %s  %s%s%s\n' "${BLUE}${BOLD}cenci${RESET}" "${DIM}/${RESET}" \
		"${BOLD}$1${RESET}" "$ref_gap" "${DIM}${RESOLVED_REF}${RESET}"
	printf '  %s%s%s%s%s\n' "$DIM" "$clients" "$platform_gap" "$(platform_label)" "$RESET"
	# Once setup starts, the results table shows the actual plugins.
	if [ "${2:-}" = review ]; then
		if selected cenci; then plugins="Flow  "; fi
		plugins="${plugins}Watch"
		if selected cenci-sandbox; then plugins="$plugins  Sandbox"; fi
		printf '  %sPlugins%s  %s\n' "$DIM" "$RESET" "$plugins"
	fi
}

draw_review() {
	local i marker color hint prefix note emphasis selected_count=0
	if [ "$ANSI" -eq 1 ]; then printf '\033[H\033[J'; fi
	if [ "$spacious" -eq 1 ]; then printf '\n'; fi
	install_heading Install review
	for note in ${fixed[@]+"${fixed[@]}"}; do
		if [ "$((${#note} + 4))" -gt "$TERM_COLUMNS" ]; then
			note="${note/ · /$'\n    '}"
		fi
		if [ "$TERM_COLUMNS" -lt 40 ]; then
			printf '  %s\n' "$note"
		else
			printf '  %s•%s %s\n' "$BLUE" "$RESET" "$note"
		fi
	done
	for ((i=0; i<count; i++)); do
		if [ "${choice_state[i]}" = yes ]; then selected_count=$((selected_count + 1)); fi
	done
	if [ "$count" -gt 0 ]; then
		if [ "$spacious" -eq 1 ]; then printf '\n'; fi
		printf '  %sOptions%s  %s%d selected%s\n' "$BOLD" "$RESET" "$DIM" "$selected_count" "$RESET"
		if [ "$spacious" -eq 1 ]; then printf '\n'; fi
	fi
	for ((i=0; i<count; i++)); do
		marker='[ ]' color="$DIM" prefix="  " emphasis=""
		if [ "${choice_state[i]}" = yes ]; then marker='[x]' color="$GREEN"; fi
		hint="${choice_hint[i]}"
		if [ "$ANSI" -eq 0 ]; then
			# The numbered view has no focus. Keep every hint visible,
			# including the scope of any host permission grant.
			if [ "$narrow" -eq 1 ]; then
				printf '%d %s %s\n      %s\n' "$((i+1))" "${color}${marker}${RESET}" "${choice_label[i]}" "${DIM}${hint}${RESET}"
				continue
			fi
			printf -v prefix '%2d' "$((i+1))"
		elif [ "$i" -eq "$focus" ]; then
			prefix="${BLUE}${BOLD} ›${RESET}"
			emphasis="$BOLD"
		fi
		printf ' %s %s%s%s ' "$prefix" "$color" "$marker" "$RESET"
		if [ "$narrow" -eq 0 ]; then
			printf '%s%-28s%s %s%s%s\n' "$emphasis" "${choice_label[i]}" "$RESET" "$DIM" "$hint" "$RESET"
		else
			printf '%s%s%s\n' "$emphasis" "${choice_label[i]}" "$RESET"
		fi
	done
	if [ "$spacious" -eq 1 ]; then printf '\n'; fi
	if [ "$count" -gt 0 ]; then
		if [ "$ANSI" -eq 0 ]; then
			printf '  Type a number to toggle.'
			if [ "$narrow" -eq 1 ]; then printf '\n  '; else printf ' '; fi
		else
			if [ "$narrow" -eq 1 ]; then printf '  %s%s%s\n' "$DIM" "${choice_hint[focus]}" "$RESET"; fi
			printf '  %s↑↓%s Move   %sSpace%s Toggle' "$BOLD" "$RESET" "$BOLD" "$RESET"
			if [ "$TERM_COLUMNS" -lt 56 ]; then printf '\n  '; else printf '   '; fi
		fi
	else
		printf '  '
	fi
	printf '%s%sEnter%s Install   %sq%s Cancel ' "$BLUE" "$BOLD" "$RESET" "$BOLD" "$RESET"
}

leave_review() {
	if [ "$ANSI" -eq 1 ]; then printf '\033[?25h\033[?1049l'; else printf '\n'; fi
}

cancel_review() {
	leave_review
	trap - EXIT HUP INT TERM TSTP WINCH
	say "  Cancelled. No changes made."
	exit 130
}

# Size the review immediately before drawing it. If the window becomes
# too small, leave the alternate screen and keep all current selections.
review_layout() {
	local rows=$((count + 5)) note
	terminal_size
	narrow=0 spacious=1
	for note in ${fixed[@]+"${fixed[@]}"}; do
		rows=$((rows + 1 + (${#note} + 3) / TERM_COLUMNS))
	done
	if [ "$TERM_COLUMNS" -lt 68 ]; then narrow=1; rows=$((rows + 1)); fi
	if [ "$TERM_COLUMNS" -lt 56 ]; then rows=$((rows + 1)); fi
	rows=$((rows + (${#RESOLVED_REF} + 23) / TERM_COLUMNS))
	if [ "$ANSI" -eq 0 ] || [ "$TERM_COLUMNS" -lt 40 ] || [ "$TERM_ROWS" -lt "$rows" ]; then
		if [ "$fullscreen" -eq 1 ]; then leave_review; fi
		trap - WINCH
		ANSI=0 spacious=0
		return
	fi
	if [ "$TERM_ROWS" -lt "$((rows + 4))" ]; then spacious=0; fi
	if [ "$fullscreen" -eq 0 ]; then
		printf '\033[?1049h\033[?25l'
		fullscreen=1
	fi
}

# Some Bash versions defer WINCH until read returns. Wake once a second
# without repainting while idle. Always handle a successful read first, so
# a simultaneous resize cannot turn "q" followed by Enter into consent.
read_review_key() {
	local started
	while [ "$resized" -eq 0 ]; do
		started=$SECONDS
		IFS= read -rsn1 -t 1 key </dev/tty && return 0
		# Bash 3.2 returns 1 for both EOF and timeouts.
		if [ "$resized" -eq 0 ] && [ "$SECONDS" -eq "$started" ]; then cancel_review; fi
	done
	return 1
}

# Read only the controlling terminal, including after a piped bootstrap.
# Bash read restores the tty between keys. No stty raw mode or background
# process to recover if the terminal disappears during the review.
review_install() {
	local -a choice_id choice_state choice_label choice_hint fixed
	local count=0 focus=0 key part number_prefix="" spacious=1 narrow=0 fullscreen=0 resized=1
	local ANSI="$ANSI"
	setup_choices
	clear_progress
	trap leave_review EXIT
	trap cancel_review HUP INT TERM TSTP
	if [ "$ANSI" -eq 1 ]; then trap 'resized=1' WINCH; fi
	while :; do
		if [ "$resized" -eq 1 ]; then resized=0; review_layout; fi
		draw_review
		if [ "$ANSI" -eq 1 ]; then
			number_prefix=""
			read_review_key || continue
			# WINCH may arrive during the single-key read. If the next
			# layout uses numbered lines, keep the digit with its newline
			# so that Enter finishes the toggle instead of approving setup.
			if [ "$resized" -eq 1 ] && [[ "$key" = [0-9] ]]; then
				number_prefix="$key"
				continue
			fi
			if [ "$key" = $'\033' ]; then
				IFS= read -rsn1 -t 1 part </dev/tty || cancel_review
				[[ "$part" = '[' || "$part" = O ]] || cancel_review
				IFS= read -rsn1 -t 1 part </dev/tty || cancel_review
				case "$part" in A) key=k ;; B) key=j ;; *) continue ;; esac
			fi
		else
			printf '%s' "$number_prefix"
			IFS= read -r key </dev/tty || cancel_review
			key="$number_prefix$key"
			number_prefix=""
		fi
		case "$key" in
		"" | $'\r') break ;;
		q | Q | $'\004' | $'\033') cancel_review ;;
		esac
		[ "$count" -gt 0 ] || continue
		if [ "$ANSI" -eq 0 ]; then
			[[ "$key" =~ ^[1-9][0-9]?$ ]] || continue
			[ "$key" -le "$count" ] || continue
			focus=$((key - 1))
			key=' '
		fi
		case "$key" in
		j | $'\t') focus=$(((focus + 1) % count)) ;;
		k) focus=$(((focus + count - 1) % count)) ;;
		' ')
			if [ "${choice_state[focus]}" = yes ]; then choice_state[focus]=no; else choice_state[focus]=yes; fi
			;;
		esac
	done
	leave_review
	trap - EXIT HUP INT TERM TSTP WINCH
	apply_choices
}

# ------------------------------------------------------------ install steps ----

# step_claude_declared_marketplace — reconcile a marketplace that Claude's
# settings declare under extraKnownMarketplaces. The remove+re-add at
# RESOLVED_REF would delete the registration and then be refused (the add's
# source can't differ from the declared one), so honor the declared source:
# refresh an existing registration in place, or add exactly the declared one.
step_claude_declared_marketplace() {
	local source="${MARKETPLACE_REPO}${CLAUDE_DECLARED_REF:+@${CLAUDE_DECLARED_REF}}"
	local label="${CLAUDE_DECLARED_REF:-the default branch}" state
	if marketplace_registered; then
		if claude plugin marketplace update "$MARKETPLACE_NAME" >/dev/null 2>&1; then
			detail_ok "Claude: marketplace '$MARKETPLACE_NAME' refreshed at its extraKnownMarketplaces source (${label})"
			CLAUDE_MARKETPLACE_READY=1
		else
			fail "Claude: could not refresh marketplace '$MARKETPLACE_NAME'. Run manually:
  claude plugin marketplace update $MARKETPLACE_NAME"
			INSTALL_FAILED=1
		fi
	else
		state=$?
		if [ "$state" -eq 2 ]; then
			fail "Claude: could not query registered marketplaces"
			INSTALL_FAILED=1
		elif claude plugin marketplace add "$source" >/dev/null 2>&1; then
			detail_ok "Claude: registered ${source} (from its extraKnownMarketplaces entry)"
			CLAUDE_MARKETPLACE_READY=1
		else
			fail "Claude: could not register the marketplace from its extraKnownMarketplaces entry in ${CLAUDE_DECLARED_FILE}. Run manually:
  claude plugin marketplace add ${source}"
			INSTALL_FAILED=1
		fi
	fi
	if [ "$CLAUDE_DECLARED_REF" != "$RESOLVED_REF" ]; then
		warn "Claude: ${CLAUDE_DECLARED_FILE} declares the '$MARKETPLACE_NAME' marketplace under extraKnownMarketplaces (${label}), so it tracks that source instead of ${RESOLVED_REF}.
  To let the installer select releases, remove only extraKnownMarketplaces.${MARKETPLACE_NAME} from ${CLAUDE_DECLARED_FILE}, then run: cenci update
  For managed settings, ask your administrator to make this change. Keep the entry if this source is intentional."
	fi
}

step_marketplace() {
	local state repair_failed=0
	step "Reconciling the cenci marketplace"
	if [ "$HAS_CLAUDE" -eq 1 ] && claude_declared_marketplace &&
		[ "$CLAUDE_DECLARED_FILE" = "$HOME/.claude/settings.json" ]; then
		if ! claude_repair_default_marketplace "$CLAUDE_DECLARED_FILE" ""; then
			fail "Claude: could not safely repair $CLAUDE_DECLARED_FILE; marketplace registration left unchanged. Fix settings file permissions or remove only extraKnownMarketplaces.$MARKETPLACE_NAME, then run: cenci update"
			repair_failed=1
			INSTALL_FAILED=1
		fi
	fi
	if [ "$HAS_CLAUDE" -eq 0 ] || [ "$repair_failed" -eq 1 ]; then
		:
	elif [ -n "$CLAUDE_DECLARED_FILE" ]; then
		step_claude_declared_marketplace
	elif marketplace_registered; then
		# Registered, possibly at a different (or unpinned) ref. Neither
		# client's in-place add/update semantics for repointing an existing
		# registration are verified, so remove then re-add at RESOLVED_REF —
		# the only mechanism that deterministically moves the registration
		# (#625, Q4). Destructive-prerequisite convention: verify the remove
		# succeeded before re-adding; don't proceed optimistically.
		if claude plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1; then
			if claude plugin marketplace add "${MARKETPLACE_REPO}@${RESOLVED_REF}" >/dev/null 2>&1; then
				detail_ok "Claude: marketplace '$MARKETPLACE_NAME' repointed to $RESOLVED_REF"
				CLAUDE_MARKETPLACE_READY=1
			else
				fail "Claude: removed marketplace '$MARKETPLACE_NAME' but could not re-register it at $RESOLVED_REF. Run manually:
  claude plugin marketplace add ${MARKETPLACE_REPO}@${RESOLVED_REF}"
				INSTALL_FAILED=1
			fi
		else
			fail "Claude: could not remove the existing marketplace registration before repointing it to $RESOLVED_REF. Run manually:
  claude plugin marketplace remove $MARKETPLACE_NAME
  claude plugin marketplace add ${MARKETPLACE_REPO}@${RESOLVED_REF}"
			INSTALL_FAILED=1
		fi
	else
		state=$?
		if [ "$state" -eq 2 ]; then
			fail "Claude: could not query registered marketplaces"
			INSTALL_FAILED=1
		elif claude plugin marketplace add "${MARKETPLACE_REPO}@${RESOLVED_REF}" >/dev/null 2>&1; then
			detail_ok "Claude: registered ${MARKETPLACE_REPO}@${RESOLVED_REF}"
			CLAUDE_MARKETPLACE_READY=1
		else
			fail "Claude: could not register the marketplace. Run manually:
  claude plugin marketplace add ${MARKETPLACE_REPO}@${RESOLVED_REF}"
			INSTALL_FAILED=1
		fi
	fi

	# Recent Claude versions write the source back to user settings on add.
	# Remove only the plain declaration at the ref we just registered, so the
	# next update can move forward. Pre-existing explicit pins use the declared
	# branch above and never enter this cleanup.
	if [ "$CLAUDE_MARKETPLACE_READY" -eq 1 ] && [ -z "$CLAUDE_DECLARED_FILE" ]; then
		if ! claude_repair_default_marketplace "$HOME/.claude/settings.json" "$RESOLVED_REF"; then
			fail "Claude: marketplace registered, but its generated settings declaration could not be cleaned up. Remove only extraKnownMarketplaces.$MARKETPLACE_NAME from $HOME/.claude/settings.json, then run: cenci update"
			CLAUDE_MARKETPLACE_READY=0
			INSTALL_FAILED=1
		fi
	fi
	[ "$HAS_CODEX" -eq 1 ] || return 0
	if codex_marketplace_registered; then
		# Same remove+re-add contract as Claude above (#625, Q4).
		if codex plugin marketplace remove "$MARKETPLACE_NAME" >/dev/null 2>&1; then
			if codex plugin marketplace add "$MARKETPLACE_REPO" --ref "$RESOLVED_REF" >/dev/null 2>&1; then
				detail_ok "Codex: marketplace '$MARKETPLACE_NAME' repointed to $RESOLVED_REF"
				CODEX_MARKETPLACE_READY=1
			else
				fail "Codex: removed marketplace '$MARKETPLACE_NAME' but could not re-register it at $RESOLVED_REF. Run manually:
  codex plugin marketplace add $MARKETPLACE_REPO --ref $RESOLVED_REF"
				INSTALL_FAILED=1
			fi
		else
			fail "Codex: could not remove the existing marketplace registration before repointing it to $RESOLVED_REF. Run manually:
  codex plugin marketplace remove $MARKETPLACE_NAME
  codex plugin marketplace add $MARKETPLACE_REPO --ref $RESOLVED_REF"
			INSTALL_FAILED=1
		fi
	else
		state=$?
		if [ "$state" -eq 2 ]; then
			fail "Codex: could not query registered marketplaces"
			INSTALL_FAILED=1
		elif codex plugin marketplace add "$MARKETPLACE_REPO" --ref "$RESOLVED_REF" >/dev/null 2>&1; then
			detail_ok "Codex: registered $MARKETPLACE_REPO --ref $RESOLVED_REF"
			CODEX_MARKETPLACE_READY=1
		else
			fail "Codex marketplace registration failed. Run manually: codex plugin marketplace add $MARKETPLACE_REPO --ref $RESOLVED_REF"
			INSTALL_FAILED=1
		fi
	fi
}

step_reconcile_plugins() {
	local p old state list action row=0
	local -a claude_results codex_results
	step "Reconciling plugins"
	# No ref argument needed here: step_marketplace already pinned the
	# marketplace registration to RESOLVED_REF, so `plugin install`/`plugin
	# update`/`plugin add` below pull from that pinned checkout for every
	# plugin. Do not reintroduce a ref-less registration path upstream of
	# this step (#625) — the pin flows through the marketplace, not per-plugin.
	if [ "$CLAUDE_MARKETPLACE_READY" -eq 1 ]; then
		for p in $SELECTED; do
			if [ "$TUI" -eq 1 ]; then step "Claude Code · $(plugin_label "$p")"; fi
			if plugin_installed "$p"; then
				old="$(installed_plugin_version claude "$p")"
				if plugin_cmd update "$p"; then
					plugin_result Claude updated "$old" "$(installed_plugin_version claude "$p")"
				else
					fail "Claude: $p failed to update. Run manually: claude plugin update $p@$MARKETPLACE_NAME"
					INSTALL_FAILED=1
				fi
			else
				state=$?
				if [ "$state" -eq 2 ]; then
					fail "Claude: could not query installed plugins"
					INSTALL_FAILED=1
					break
				elif plugin_cmd install "$p"; then
					plugin_result Claude installed
				else
					fail "Claude: $p failed to install. Run manually: claude plugin install $p@$MARKETPLACE_NAME"
					INSTALL_FAILED=1
				fi
			fi
			row=$((row + 1))
		done
	fi

	if [ "$CODEX_MARKETPLACE_READY" -eq 1 ]; then
		row=0
		for p in $SELECTED; do
			if [ "$TUI" -eq 1 ]; then step "Codex · $(plugin_label "$p")"; fi
			if ! list="$(codex plugin list 2>/dev/null)"; then
				fail "Codex: could not query installed plugins"
				INSTALL_FAILED=1
				break
			fi
			action=install
			if codex_lists_plugin "$p" "$list"; then
				action=update
				old="$(installed_plugin_version codex "$p")"
			fi
			# A client may have started while either marketplace was updating.
			if codex_may_replace_hooks "$p" "$list"; then require_idle_codex; fi
			if ! codex plugin add "$p@$MARKETPLACE_NAME" >/dev/null 2>&1; then
				fail "Codex: $p failed to $action. Run manually: codex plugin add $p@$MARKETPLACE_NAME"
				INSTALL_FAILED=1
			elif [ "$action" = update ]; then
				plugin_result Codex updated "$old" "$(installed_plugin_version codex "$p")"
			else
				plugin_result Codex installed
			fi
			row=$((row + 1))
		done
	fi
	prune_selected_to_installed
}

# Take one final inventory per client. Verify every cell before displaying
# the table, and gate setup on plugins at least one client actually lists.
prune_selected_to_installed() {
	local kept="" p i=0 active claude_list="" codex_list=""
	if [ "$HAS_CLAUDE" -eq 1 ]; then claude_list="$(claude plugin list 2>/dev/null)" || claude_list=""; fi
	if [ "$HAS_CODEX" -eq 1 ]; then codex_list="$(codex plugin list 2>/dev/null)" || codex_list=""; fi
	for p in $SELECTED; do
		active=0
		if claude_lists_plugin "$p" "$claude_list"; then
			active=1
			if [ -n "${claude_results[i]:-}" ]; then detail_ok "Claude: $p ${claude_results[i]}"; fi
		elif [ -n "${claude_results[i]:-}" ]; then
			claude_results[i]="unconfirmed"
			fail "Claude Code could not confirm $p. Check claude plugin list."
			INSTALL_FAILED=1
		fi
		if codex_lists_plugin "$p" "$codex_list"; then
			active=1
			if [ -n "${codex_results[i]:-}" ]; then detail_ok "Codex: $p ${codex_results[i]}"; fi
		elif [ -n "${codex_results[i]:-}" ]; then
			codex_results[i]="unconfirmed"
			fail "Codex could not confirm $p. Check codex plugin list."
			INSTALL_FAILED=1
		fi
		if [ "$active" -eq 1 ]; then kept="$kept $p"; fi
		i=$((i + 1))
	done
	if [ "$TUI" -eq 1 ]; then plugin_table; fi
	SELECTED="${kept# }"
}

# link_launcher <name> <target> — symlink into ~/.local/bin without clobbering
# a real file the user put there.
link_launcher() {
	local name="$1" target="$2" dest="$HOME/.local/bin/$1"
	if ! mkdir -p "$HOME/.local/bin"; then
		fail "could not create $HOME/.local/bin for $name"
		return 1
	fi
	if [ -e "$dest" ] && [ ! -L "$dest" ]; then
		warn "$dest exists and is not a symlink — left untouched"
		return 1
	fi
	if ! ln -sf "$target" "$dest"; then
		fail "could not link $name at $dest"
		return 1
	fi
	detail_ok "linked $name → ~/.local/bin/$name"
}

step_cli_setup() {
	step "Setting up the cenci installer command"

	local cli
	if ! cli=$(find_plugin_path "cenci"); then
		fail "could not find the cenci installer command in the marketplace checkout — re-run the installer after refreshing the marketplace"
		INSTALL_FAILED=1
		return 0
	fi
	if ! link_launcher cenci-installer "$cli"; then
		INSTALL_FAILED=1
	fi

	case ":$PATH:" in
	*":$HOME/.local/bin:"*) ;;
	*) warn "$HOME/.local/bin is not on your PATH — add it to your shell profile:
      export PATH=\"\$HOME/.local/bin:\$PATH\"" ;;
	esac
}

step_sandbox_setup() {
	selected cenci-sandbox || return 0
	step "Setting up the sandbox launcher"

	# The launcher is the cenci binary itself (cenci open / cenci sandbox).
	# `cn` is its one alias: a symlink chained through the bootstrap-maintained
	# ~/.local/bin/cenci link, so it keeps resolving across version bumps (and
	# becomes valid on the first agent session even if created dangling here).
	if ! link_launcher cn "$HOME/.local/bin/cenci"; then
		INSTALL_FAILED=1
	fi

	# The cenci-sand bash launcher is gone. Never create it — but a stale link
	# from a previous install is repointed at the cenci binary, whose argv[0]
	# tombstone fails loudly with a migration map instead of leaving old
	# scripts and docs with a dangling command.
	if [ -L "$HOME/.local/bin/cenci-sand" ]; then
		ln -sf "$HOME/.local/bin/cenci" "$HOME/.local/bin/cenci-sand"
		warn "cenci-sand is deprecated — repointed the stale ~/.local/bin/cenci-sand link at cenci (it now prints a migration map); use 'cn' / 'cenci open' instead"
	fi

	local runtime
	if ! runtime=$(container_runtime); then
		if [ "$OS" = macos ]; then
			fail "no container runtime found — install Docker Desktop (https://docker.com/products/docker-desktop) or Podman, then run: cenci sandbox build"
		else
			fail "no container runtime found — install docker or podman, then run: cenci sandbox build"
		fi
		INSTALL_FAILED=1
		return 0
	fi

	if [ "$BUILD_IMAGE" = no ]; then
		if [ "$TUI" -eq 0 ]; then say "  ${DIM}skipping image build — run 'cenci sandbox build' when ready${RESET}"; fi
		return 0
	fi

	# Check the newly installed assets, never the pre-update version. A
	# selected install builds only if needed. Updates leave expensive builds
	# to --build and otherwise give a single hint if freshness is uncertain.
	local cenci_bin
	cenci_bin="$(current_cenci_binary || true)"
	if [ "$BUILD_IMAGE" != yes ]; then
		if [ -n "$cenci_bin" ] && "$cenci_bin" sandbox build --check >/dev/null 2>&1; then
			if [ "$TUI" -eq 0 ]; then say "  sandbox image already up to date — skipping"; fi
			return 0
		fi
		if [ "$MODE" = update ]; then
			if [ "$TERM_COLUMNS" -lt 46 ]; then
				say "  ${DIM}Image may be stale.${RESET}"
				say "  Run cenci sandbox build."
			else
				say "  ${DIM}Image may be stale. Run cenci sandbox build.${RESET}"
			fi
			return 0
		fi
	fi

	if [ -z "$cenci_bin" ]; then
		warn "cenci binary not available yet — build the image later with: cenci sandbox build"
		return 0
	fi
	say "  building cenci-sandbox:latest with $runtime (this can take a few minutes)…"
	if "$cenci_bin" sandbox build; then
		ok "sandbox image built"
	else
		fail "image build failed — fix the error above and re-run: cenci sandbox build"
		INSTALL_FAILED=1
	fi
}

# Preserve child diagnostics as they arrive. Avoid announcing a successful
# refresh when the child actually found no running containers or volumes.
run_refresh() {
	local line chunk limit=$((TERM_COLUMNS - 2))
	step "$1"
	shift
	if [ "$TUI" -eq 0 ]; then
		"$@"
		return
	fi
	"$@" 2>&1 | while IFS= read -r line || [ -n "$line" ]; do
		# Break at spaces in narrow panes. Leave long, indivisible paths
		# and identifiers intact so they can still be copied.
		while [ "$limit" -gt 0 ] && [ "${#line}" -gt "$limit" ]; do
			chunk="${line:0:limit+1}"
			[[ "$chunk" = *' '* ]] || break
			chunk="${chunk% *}"
			[ -n "$chunk" ] || break
			say "  $chunk"
			line="${line:${#chunk}+1}"
		done
		say "  $line"
	done
	return "${PIPESTATUS[0]}"
}

# sandbox_step_prereqs "<skip message>" is the shared opening of the two
# post-update sandbox steps. It returns 1, telling the caller to `return 0`,
# when cenci-sandbox is not selected or no container runtime exists (both
# silent), and when no cenci binary is found (after warning with the caller's
# message). On success it returns 0 and leaves the binary in
# SANDBOX_STEP_CENCI_BIN; it never prints the binary, because a $(...) capture
# would swallow the warning. Best-effort: it never sets INSTALL_FAILED.
sandbox_step_prereqs() {
	SANDBOX_STEP_CENCI_BIN=""
	selected cenci-sandbox || return 1
	local runtime
	runtime="$(container_runtime || true)"
	[ -n "$runtime" ] || return 1

	SANDBOX_STEP_CENCI_BIN="$(current_cenci_binary || true)"
	if [ -z "$SANDBOX_STEP_CENCI_BIN" ]; then
		warn "$1"
		return 1
	fi
}

# step_sandbox_refresh_plugins refreshes plugins in every currently running
# sandbox container after an update (#461), so `cenci update` doesn't leave
# already-running sandboxes on a stale plugin cache until a manual
# `cenci sandbox update-plugins`. Kept as its own function rather than folded
# into step_sandbox_setup, because that function early-returns before this
# point whenever there's no container runtime or BUILD_IMAGE=no — both cases
# that must still let this refresh attempt to run. Best-effort: a failure
# only warns (never sets INSTALL_FAILED) — RefreshRunningPlugins is itself
# best-effort per-container. Older cached binaries without the Codex hook
# guard cannot safely perform the --all sweep.
step_sandbox_refresh_plugins() {
	sandbox_step_prereqs "cenci binary not available — skipping running-sandbox plugin refresh; run manually with: cenci sandbox update-plugins --all" || return 0
	local cenci_bin="$SANDBOX_STEP_CENCI_BIN"

	# A pinned older binary may support --all but replace live hooks. Check
	# support before invoking it, then require the guard on the invocation as
	# well. Never retry with just --all if the binary has changed.
	local help
	if ! help="$(run_bounded 5 "$cenci_bin" sandbox update-plugins --help 2>&1)" ||
		! grep -Eq '^[[:space:]]+--?require-idle-codex([[:space:]]|$)' <<<"$help"; then
		warn "Sandbox plugin refresh deferred. This cenci version cannot confirm that Codex hooks are idle."
		say "  Update cenci-watch and rerun cenci update."
		return 0
	fi
	if ! run_refresh "Refreshing plugins in running sandboxes" "$cenci_bin" sandbox update-plugins --all --require-idle-codex; then
		warn "'$cenci_bin sandbox update-plugins --all' did not succeed — refresh running sandboxes manually with: cenci sandbox update-plugins --all"
	fi
}

# step_sandbox_update_agents refreshes the shared agent-CLI volume(s) after an
# update (#709), so `cenci update` doesn't leave an already-provisioned agent
# CLI on a stale version until a manual `cenci sandbox update-agent --all`.
# Shares sandbox_step_prereqs with step_sandbox_refresh_plugins above (same
# gates, same best-effort warn-not-fail shape): a failure only warns (never
# sets INSTALL_FAILED) — update-agent --all is itself best-effort per (agent,
# runtime) and skips pinned volumes rather than refusing.
step_sandbox_update_agents() {
	sandbox_step_prereqs "cenci binary not available — skipping shared agent CLI volume refresh; run manually with: cenci sandbox update-agent --all" || return 0
	local cenci_bin="$SANDBOX_STEP_CENCI_BIN"

	# The agent updater uses a shared image on each owning runtime, which
	# can be stale even when the current repo's image passed build --check.
	set -- sandbox update-agent --all
	if [ "$BUILD_IMAGE" != yes ]; then
		# A pinned older client would print its entire usage and reject
		# --no-build. Never retry without the user's build restriction.
		local help
		if ! help="$(run_bounded 5 "$cenci_bin" sandbox update-agent --help 2>&1)" ||
			! grep -Eq '^[[:space:]]+--?no-build([[:space:]]|$)' <<<"$help"; then
			warn "Agent refresh deferred. This cenci version may build an image."
			say "  When ready to build, run cenci sandbox update-agent --all."
			return 0
		fi
		set -- "$@" --no-build
	fi
	if ! run_refresh "Refreshing shared agent CLI volumes" "$cenci_bin" "$@"; then
		warn "'$cenci_bin $*' did not succeed — refresh the shared agent CLI volumes manually with: cenci sandbox update-agent --all"
	fi
}

# newest_cenci_root — choose the newest active client version, never an old
# cache whose manifest happens to have a newer timestamp. On dual-client
# installs the shared host binary follows the newer active version. If that
# cache is missing, return failure so provisioning cannot silently use an old
# binary. Retain the timestamp fallback only for legacy clients without
# readable version records.
newest_cenci_root() {
	local newest_manifest="" manifest client version best="" claude_version="" codex_version=""
	[ "$HAS_CLAUDE" -eq 0 ] || claude_version="$(installed_plugin_version claude cenci-watch)"
	[ "$HAS_CODEX" -eq 0 ] || codex_version="$(installed_plugin_version codex cenci-watch)"
	for version in "$claude_version" "$codex_version"; do
		[ -n "$version" ] || continue
		best="$(printf '%s\n' "${best:-$version}" "$version" | sort -t . -k1,1n -k2,2n -k3,3n | tail -n 1)" || return 1
		[ -n "$best" ] || return 1
	done
	if [ -n "$best" ]; then
		for client in claude codex; do
			case "$client" in
			claude) version="$claude_version" ;;
			codex) version="$codex_version" ;;
			esac
			[ "$version" = "$best" ] || continue
			for manifest in "$HOME/.${client}/plugins/cache/cenci/cenci-watch/"*/".${client}-plugin/plugin.json"; do
				[ -f "$manifest" ] || continue
				version="$(jq -r '.version // empty' "$manifest" 2>/dev/null)" || continue
				[ "$version" = "$best" ] || continue
				dirname "$(dirname "$manifest")"
				return 0
			done
		done
		return 1
	fi
	for manifest in \
		"$HOME"/.claude/plugins/cache/cenci/cenci-watch/*/.claude-plugin/plugin.json \
		"$HOME"/.codex/plugins/cache/cenci/cenci-watch/*/.codex-plugin/plugin.json; do
		[ -f "$manifest" ] || continue
		if [ -z "$newest_manifest" ] || [ "$manifest" -nt "$newest_manifest" ]; then
			newest_manifest="$manifest"
		fi
	done
	[ -n "$newest_manifest" ] && dirname "$(dirname "$newest_manifest")"
}

# Packages contain both client manifests. The cache location determines which
# client installed this copy, including which bootstrap/storage policy to use.
cenci_root_uses_codex() {
	case "$1" in
	"$HOME"/.claude/plugins/cache/*) return 1 ;;
	"$HOME"/.codex/plugins/cache/*) return 0 ;;
	esac
	[ -f "$1/.codex-plugin/plugin.json" ]
}

# New Codex plugins keep binaries outside their fingerprinted bundle. Manual
# installer runs use the helper's deterministic cache fallback: PLUGIN_DATA may
# belong to the plugin that launched this command, not the selected cache root.
# Older plugins without the helper retain their original storage layout.
plugin_cenci_binary_path() (
	local root="$1" bin_dir
	if cenci_root_uses_codex "$root" && [ -f "$root/lib/codex-bin-dir.sh" ]; then
		unset PLUGIN_DATA CLAUDE_PLUGIN_DATA
		# shellcheck disable=SC1091 # helper ships with the selected plugin
		. "$root/lib/codex-bin-dir.sh" || return 1
		bin_dir="$(cenci_codex_bin_dir "$root")" || return 1
		[ -n "$bin_dir" ] || return 1
		printf '%s/cenci\n' "$bin_dir"
	else
		printf '%s/bin/cenci\n' "$root"
	fi
)

# newest_provisioned_cenci_binary — path to the executable cenci binary from the
# most recently installed version-pinned cache root that has ALREADY bootstrapped
# one. Unlike current_cenci_binary it never triggers a download; it only reports
# binaries already present on disk. Used as an update-mode fallback when the
# newest plugin version's release isn't published yet (the manifest bump reaches
# the plugin cache before the release assets exist, so its bootstrap download
# 404s). Keeps the previous binary usable while the update reports failure.
# Mirrors newest_cenci_root's marketplace-specific glob.
newest_provisioned_cenci_binary() {
	local newest_manifest="" newest_bin="" manifest root bin
	for manifest in \
		"$HOME"/.claude/plugins/cache/cenci/cenci-watch/*/.claude-plugin/plugin.json \
		"$HOME"/.codex/plugins/cache/cenci/cenci-watch/*/.codex-plugin/plugin.json; do
		[ -f "$manifest" ] || continue
		root="$(dirname "$(dirname "$manifest")")"
		bin="$(plugin_cenci_binary_path "$root")" || continue
		[ -x "$bin" ] || continue
		if [ -z "$newest_manifest" ] || [ "$manifest" -nt "$newest_manifest" ]; then
			newest_manifest="$manifest"
			newest_bin="$bin"
		fi
	done
	[ -n "$newest_bin" ] && printf '%s\n' "$newest_bin"
}

# cached_cenci_binary returns the binary belonging to the active plugin
# cache when SessionStart has already provisioned it.
cached_cenci_binary() {
	local root bin
	root="$(newest_cenci_root || true)"
	[ -n "$root" ] || return 1
	bin="$(plugin_cenci_binary_path "$root")" || return 1
	[ -x "$bin" ] || return 1
	printf '%s\n' "$bin"
}

# current_cenci_binary provisions and returns the binary belonging to the
# active plugin cache. Updates cannot rely on a later SessionStart hook: an old
# daemon may continue owning the sockets indefinitely.
current_cenci_binary() {
	local root bootstrap root_var
	if cached_cenci_binary; then
		return 0
	fi
	root="$(newest_cenci_root || true)"
	[ -n "$root" ] || return 1
	if cenci_root_uses_codex "$root"; then
		bootstrap="$root/codex/bootstrap.sh"
		root_var=PLUGIN_ROOT
	else
		bootstrap="$root/hooks/bootstrap.sh"
		root_var=CLAUDE_PLUGIN_ROOT
	fi
	if [ -f "$bootstrap" ]; then
		if [ "$root_var" = PLUGIN_ROOT ]; then
			(
				unset PLUGIN_DATA CLAUDE_PLUGIN_DATA
				PLUGIN_ROOT="$root" bash "$bootstrap" >/dev/null
			) || return 1
		else
			CLAUDE_PLUGIN_ROOT="$root" bash "$bootstrap" >/dev/null || return 1
		fi
	else
		return 1
	fi
	cached_cenci_binary
}

# restart_cenci_daemon replaces the standard plugin-managed daemon after
# an explicit update. It delegates to the binary's own `daemon restart`
# lifecycle verb (restart through the login service when one is enabled,
# otherwise stop the old daemon, spawn the new one and wait for it to become
# reachable — see runDaemonRestart in watch/daemon_cmd.go), so this installer
# path and a user running `cenci daemon restart` by hand share one
# implementation instead of install.sh reimplementing daemon process control.
#
# The exit status decides what happens next:
#   0      restarted.
#   2      the usage-error code: an older cached binary whose `daemon` group
#          has no `restart` subverb. Only then does the pre-daemon-lifecycle
#          pkill/nohup restart (restart_cenci_daemon_fallback) still run.
#   other  a real runtime failure (exit 1: e.g. the login service state could
#          not be read). The captured stderr is shown and the update fails;
#          pkill/nohup would pull the daemon out from under an enabled login
#          service, so it is never used here.
# A missing or non-executable binary fails without touching any process.
restart_cenci_daemon() {
	local bin="$1" out rc line
	if [ -z "$bin" ] || [ ! -x "$bin" ]; then
		fail "no usable cenci binary to restart"
		say "    run: cenci daemon restart"
		return 1
	fi
	if out="$("$bin" daemon restart 2>&1 >/dev/null)"; then
		if [ "$TUI" -eq 1 ]; then ok "Daemon restarted"; else ok "restarted cenci with the selected binary"; fi
		return 0
	else
		rc=$?
	fi
	if [ "$rc" -eq 2 ]; then
		warn "'$bin daemon restart' is not supported by this binary — falling back to a manual restart"
		if [ -n "$out" ]; then
			while IFS= read -r line; do
				say "    $line"
			done <<<"$out"
		fi
		restart_cenci_daemon_fallback "$bin"
		return
	fi
	fail "'$bin daemon restart' failed (exit $rc)"
	if [ -n "$out" ]; then
		while IFS= read -r line; do
			say "    $line"
		done <<<"$out"
	fi
	say "    run: cenci daemon restart"
	return 1
}

# restart_cenci_daemon_fallback is the pre-daemon-lifecycle ad-hoc
# restart: SIGTERM the old daemon, wait for it to exit, then nohup-spawn the
# given binary directly. The pgrep/pkill pattern matches both the bare
# `cenci daemon` form (hand-started in a pane) and `cenci daemon
# start` (the form Spawn/`daemon restart` itself use), mirroring
# daemonProcessPattern in watch/internal/daemon/processctl.go.
restart_cenci_daemon_fallback() {
	local bin="$1" i pid
	if ! have pkill || ! have pgrep; then
		fail "pkill/pgrep unavailable — restart cenci manually to finish the update"
		return 1
	fi

	pkill -TERM -f '[/]cenci daemon( start)?$' >/dev/null 2>&1 || true
	i=0
	while pgrep -f '[/]cenci daemon( start)?$' >/dev/null 2>&1 && [ "$i" -lt 30 ]; do
		sleep 0.1
		i=$((i + 1))
	done
	if pgrep -f '[/]cenci daemon( start)?$' >/dev/null 2>&1; then
		fail "the previous cenci daemon did not stop; restart it manually"
		return 1
	fi

	if [ -z "$bin" ] || [ ! -x "$bin" ]; then
		warn "no usable cenci binary to restart — the next agent session will bootstrap it"
		return 1
	fi

	nohup "$bin" daemon >/dev/null 2>&1 &
	pid=$!
	sleep 0.2
	if kill -0 "$pid" 2>/dev/null; then
		ok "restarted cenci with the selected binary"
	else
		fail "the updated cenci daemon did not stay running"
		return 1
	fi
}

step_cenci_watch_setup() {
	selected cenci-watch || return 0
	step "Setting up cenci"
	local cache_bin=""
	cache_bin="$(current_cenci_binary || true)"
	if [ -z "$cache_bin" ]; then
		if [ "$MODE" = update ]; then
			# The newest plugin version's binary couldn't be provisioned — most
			# often because its release isn't published yet (the manifest bump
			# reaches the plugin cache before the release assets exist, so the
			# bootstrap download 404s). Fall back to the newest previously
			# provisioned binary if one exists: the daemon keeps running on it
			# while the nonzero result makes the incomplete update visible.
			cache_bin="$(newest_provisioned_cenci_binary || true)"
			if [ -z "$cache_bin" ]; then
				fail "could not provision the cenci binary from the installed cenci-watch plugin"
				INSTALL_FAILED=1
				return 0
			fi
			fail "cenci binary update incomplete — could not provision the active cenci-watch version; keeping a previously provisioned binary. Retry cenci update after checking the bootstrap log"
			INSTALL_FAILED=1
			say "  ${DIM}log: \${TMPDIR:-/tmp}/cenci-bootstrap.log${RESET}"
		else
			# A fresh install stays useful without the binary: widgets come from
			# the checkout, and the first agent session bootstraps and links the
			# binary itself.
			warn "could not provision the cenci binary yet — the first agent session bootstraps it"
			say "  ${DIM}this can happen offline, or before release assets or the plugin cache are populated; log: \${TMPDIR:-/tmp}/cenci-bootstrap.log${RESET}"
		fi
	elif [ "$TUI" -eq 0 ]; then
		ok "the cenci binary is provisioned — the daemon self-manages from here"
		say "  ${DIM}first session may take a moment before status appears; log: \${TMPDIR:-/tmp}/cenci-bootstrap.log${RESET}"
	fi

	# Cached binaries skip bootstrap, so refresh the user link here too.
	# Neither the login service nor a system-wide link should point at a
	# foreign file when the user link could not be created.
	if [ -n "$cache_bin" ]; then
		if link_launcher cenci "$cache_bin"; then
			setup_desktop_path
			setup_cenci_login_service "$cache_bin"
		else
			INSTALL_FAILED=1
		fi
	fi
	if [ "$MODE" = update ] && ! restart_cenci_daemon "$cache_bin"; then
		INSTALL_FAILED=1
	fi
	post_setup_cenci_checks "$cache_bin"
	setup_cenci_widgets
}

# Some Linux compositors don't inherit ~/.local/bin. Only the interactive
# Linux review offers this link, and sudo always needs explicit consent.
setup_desktop_path() {
	local user_link="$HOME/.local/bin/cenci"
	[ "$GUI_LINK" = yes ] || return 0
	clear_progress
	if [ -e /usr/local/bin/cenci ] || [ -L /usr/local/bin/cenci ]; then
		warn "/usr/local/bin/cenci already exists — left untouched"
	elif sudo ln -s "$user_link" /usr/local/bin/cenci; then
		ok "linked /usr/local/bin/cenci → ~/.local/bin/cenci"
	else
		warn "could not create the GUI link — run: sudo ln -s \"$user_link\" /usr/local/bin/cenci"
	fi
}

# Mirror the desktop detection in each widget's own install script.
de_detected() {
	case "$1" in
	macos) [ "$OS" = macos ] && [ -d /Applications/SwiftBar.app ] ;;
	gnome) have gnome-shell || have gnome-extensions ;;
	plasma) have plasmashell ;;
	dms) have dms || [ -d "$HOME/.config/DankMaterialShell" ] ;;
	noctalia) have noctalia-shell || [ -d "$HOME/.config/noctalia" ] ;;
	*) return 1 ;;
	esac
}

de_label() {
	case "$1" in
	macos) printf 'SwiftBar' ;;
	gnome) printf 'GNOME Shell' ;;
	plasma) printf 'KDE Plasma' ;;
	dms) printf 'DankMaterialShell' ;;
	noctalia) printf 'noctalia-shell' ;;
	esac
}

# GNOME copies the extension. Other bars link to a marketplace or cache asset.
GNOME_UUID="cenci@matteobortolazzo.github.io"
widget_destination() {
	local folder
	case "$1" in
	gnome) printf '%s' "$HOME/.local/share/gnome-shell/extensions/$GNOME_UUID" ;;
	plasma) printf '%s' "$HOME/.local/share/plasma/plasmoids/com.github.matteobortolazzo.cenci" ;;
	dms) printf '%s' "$HOME/.config/DankMaterialShell/plugins/cenci" ;;
	noctalia) printf '%s' "$HOME/.config/noctalia/plugins/cenci" ;;
	macos)
		folder="${SWIFTBAR_PLUGIN_DIR:-}"
		if [ -z "$folder" ]; then folder="$(defaults read com.ameba.SwiftBar PluginDirectory 2>/dev/null)" || folder=""; fi
		printf '%s' "${folder:-$HOME/SwiftBarPlugins}/cenci.5s.sh"
		;;
	*) return 1 ;;
	esac
}

widget_installed() {
	local dest target rel="$1" client prefix version
	dest="$(widget_destination "$1")" || return 1
	if [ "$1" = gnome ]; then
		[ -d "$dest" ] && [ ! -L "$dest" ] && [ -f "$dest/metadata.json" ] && [ ! -L "$dest/metadata.json" ] &&
			jq -e --arg uuid "$GNOME_UUID" '.uuid == $uuid' "$dest/metadata.json" >/dev/null 2>&1
		return
	fi
	if [ "$1" = macos ]; then rel="macos/cenci.5s.sh"; fi
	[ -L "$dest" ] || return 1
	target="$(readlink "$dest")" || return 1
	for client in claude codex; do
		[ "$target" != "$HOME/.$client/plugins/marketplaces/$MARKETPLACE_NAME/watch/plugin/$rel" ] || return 0
		prefix="$HOME/.$client/plugins/cache/$MARKETPLACE_NAME/cenci-watch/"
		version="${target#"$prefix"}"
		version="${version%%/*}"
		if [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] && [ "$target" = "$prefix$version/$rel" ]; then return 0; fi
	done
	return 1
}

want_widget() {
	local dest
	if [ "$MODE" = install ] && [ "$TUI" -eq 1 ]; then
		[[ " $WIDGETS " == *" $1 "* ]] || return 1
	elif [ "$MODE" = update ] || [ "$ASSUME_YES" -ne 1 ]; then
		widget_installed "$1"
		return
	fi
	# Even an explicit install must never repoint a foreign symlink or
	# clear a directory that doesn't contain the cenci GNOME extension.
	dest="$(widget_destination "$1")" || return 1
	if { [ -e "$dest" ] || [ -L "$dest" ]; } && ! widget_installed "$1"; then
		warn "$(de_label "$1") widget: $dest is not cenci-managed — left untouched"
		return 1
	fi
	return 0
}

setup_cenci_widgets() {
	local de label script
	for de in $DESKTOPS; do
		de_detected "$de" || continue
		want_widget "$de" || continue
		label="$(de_label "$de")"
		if ! script=$(find_plugin_path "watch/plugin/$de/install.sh"); then
			warn "could not find watch/plugin/$de/install.sh in the marketplace checkout — re-run after refreshing the marketplace"
			INSTALL_FAILED=1
			continue
		fi
		clear_progress
		# Keep diagnostics (stderr) on updates without repeating symlink
		# paths and first-install instructions every time.
		if [ "$MODE" = update ] && [ "$TUI" -eq 1 ]; then
			if bash "$script" >/dev/null; then
				ok "$label widget updated"
				continue
			fi
		elif bash "$script"; then
			ok "$label widget installed"
			continue
		fi
		warn "$label widget setup failed — see watch/plugin/$de/README.md"
		INSTALL_FAILED=1
	done

	# waybar has no bundled widget — its config is hand-managed. Point at the
	# docs and the live-reload signal; write nothing.
	if [ "$MODE" = install ] && [ "$OS" = linux ] && have waybar; then
		say "  ${DIM}waybar detected — add the Cenci Watch module from watch/README.md (Waybar section),${RESET}"
		say "  ${DIM}then reload waybar to apply: pkill -SIGUSR2 waybar${RESET}"
	fi
}

# Each detected Linux bar has its own uninstaller. The single uninstall
# confirmation covers all of them. One failure doesn't block the others.
teardown_cenci_linux_widgets() {
	local de label script
	for de in gnome plasma dms noctalia; do
		de_detected "$de" || continue
		label="$(de_label "$de")"
		if ! script=$(find_plugin_path "watch/plugin/$de/uninstall.sh"); then
			warn "could not find watch/plugin/$de/uninstall.sh in the marketplace checkout — remove the $label widget manually"
			continue
		fi
		chmod +x "$script" 2>/dev/null || true
		if bash "$script"; then
			ok "$label widget removed and bar reloaded"
		elif [ "$?" -eq 2 ]; then
			warn "$label widget left untouched — a non-cenci file/dir is present at its plugin path"
		else
			warn "$label widget teardown failed — see watch/plugin/$de/README.md"
		fi
	done

	# waybar has no bundled widget, so there is nothing to remove — just point
	# at manual removal and the live-reload signal.
	if have waybar; then
		say "  ${DIM}waybar detected — remove the Cenci Watch module from your waybar config manually,${RESET}"
		say "  ${DIM}then reload waybar to apply: pkill -SIGUSR2 waybar${RESET}"
	fi
}

# ------------------------------------------------------------- lazyboards ----

# lazyboards is the optional board-orchestration layer
# (https://github.com/matteobortolazzo/lazyboards) — a separate project
# co-developed with cenci that dispatches the workflow from a kanban board via
# `cenci run`, labels, and the watch daemon (see docs/orchestration.md).
# New installs are opt-in. Keep externally installed copies (including
# `go install`) separate from the release binary that cenci can refresh.
check_legacy_board_config() {
	local file="${XDG_CONFIG_HOME:-$HOME/.config}/lazyboards/config.yml"
	if [ -f "$file" ] && grep -q 'git fetch origin {pr_branch}' "$file" 2>/dev/null; then
		warn "legacy ~/.config/lazyboards/config.yml: Checkout PR action uses the vulnerable git fetch/git switch pattern — update to gh pr checkout {pr_number}"
	fi
}

# GOBIN can itself be ~/.local/bin. A downloaded module has a checksum on
# its own "mod" record in the embedded Go build info. Release builds from
# a checkout can have checksums on "dep" lines. Read only the former,
# without running an unknown executable or requiring Go to remain installed.
lazyboards_go_install() {
	LC_ALL=C grep -aEq $'^mod\tgithub[.]com/'"$LAZYBOARDS_REPO"$'\tv[^\t]+\th1:' "$1" 2>/dev/null
}

detect_lazyboards() {
	BOARD_SOURCE=absent
	BOARD_BIN="$HOME/.local/bin/lazyboards"
	if [ -f "$BOARD_BIN" ] && [ -x "$BOARD_BIN" ] && [ ! -L "$BOARD_BIN" ]; then
		if lazyboards_go_install "$BOARD_BIN"; then
			BOARD_SOURCE=external
		elif [ "$?" -eq 1 ]; then
			BOARD_SOURCE=cenci
		else
			BOARD_SOURCE=external # An unreadable binary is never safe to replace.
		fi
	elif [ -L "$BOARD_BIN" ] && [ -f "$BOARD_BIN" ] && [ -x "$BOARD_BIN" ]; then
		BOARD_SOURCE=external
	elif BOARD_BIN="$(external_lazyboards_path)"; then
		BOARD_SOURCE=external
	fi
}

# A second installation may share config even when cenci's copy comes
# first on PATH. A non-login shell can also omit Go's bin directory.
external_lazyboards_path() {
	local path dir root="${GOPATH:-}" managed="$HOME/.local/bin/lazyboards"
	while IFS= read -r path; do
		if [ -f "$path" ] && [ -x "$path" ] && ! [ "$path" -ef "$managed" ]; then
			printf '%s\n' "$path"
			return 0
		fi
	done < <(type -aP lazyboards 2>/dev/null)
	root="${root%%:*}"
	for dir in "${GOBIN:-}" "${root:+$root/bin}" "$HOME/go/bin"; do
		[[ "$dir" = /* ]] || continue
		path="$dir/lazyboards"
		if [ -f "$path" ] && [ -x "$path" ] && ! [ "$path" -ef "$managed" ]; then
			printf '%s\n' "$path"
			return 0
		fi
	done
	return 1
}

# lazyboards_latest_version resolves the newest release by following the
# GitHub releases/latest redirect (no API token, no jq) and prints the bare
# semver. The value is validated strictly before use — it flows into a
# download URL and an archive filename, so a malformed redirect must never be
# trusted.
lazyboards_latest_version() {
	local url ver
	url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${LAZYBOARDS_REPO}/releases/latest" 2>/dev/null)" || return 1
	ver="${url##*/}"
	ver="${ver#v}"
	[[ "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 1
	printf '%s\n' "$ver"
}

# cenci_latest_ref resolves the newest release tag across all three cenci
# plugins by following the same GitHub releases/latest redirect (no API
# token, no jq) as lazyboards_latest_version above. Cenci tags are
# two-segment and per-plugin (`<layer>/vX.Y.Z`, e.g. `watch/v0.19.0`) rather
# than lazyboards' single-segment semver, so the tail is stripped up to
# `/releases/tag/` instead of lazyboards' `${url##*/}`. The result is
# strictly whole-string validated before use with bash `[[ =~ ]]` (not
# line-oriented grep) — it flows straight into a GitHub release asset
# download URL (releases/download/<tag>/...), so a malformed or injected
# redirect must never be trusted. This is the supply-chain trust boundary
# the immutable-tag default exists to enforce.
cenci_latest_ref() {
	local url tag
	url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${MARKETPLACE_REPO}/releases/latest" 2>/dev/null)" || return 1
	tag="${url#*/releases/tag/}"
	[[ "$tag" =~ ^(flow|watch|sandbox)/v[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 1
	printf '%s\n' "$tag"
}

# verify_installer_asset <file> <bundle> [label] — verifies <file> (a downloaded
# install.sh, or a library module such as install-lib-output.sh, which names
# itself in the error message through <label>, default install.sh) against
# <bundle> (its cosign sign-blob bundle) using the
# canonical release identity (#626, corrected #736). Requires cosign on
# PATH — cosign is a new mandatory prerequisite for the default verified
# install path — and dies with a distinct message for each failure class:
# cosign missing, or cosign verify-blob rejecting the bundle/file pair
# (corrupt/truncated/tampered download, signature mismatch, or any other
# verify-blob rejection). Never returns on failure; the caller must not
# exec the file unless this function returns 0. Both failure paths remove
# <file>/<bundle> before calling die() — the caller's staged temp files —
# so this function's failures clean up exactly like the pin block's other
# checks (which all go through its pin_die wrapper).
#
# The --certificate-identity-regexp below accepts exactly two canonical
# trigger identities, both documented on watch-release.yml itself: a
# `watch/v*` tag push (`.../watch-release.yml@refs/tags/watch/v<version>`)
# and a `workflow_dispatch` invocation with `--ref main`, which is how
# plugin-version-bump.yml actually dispatches every automated release
# (`.../watch-release.yml@refs/heads/main`). The dispatch path's
# Fulcio-issued certificate binds the ref that *triggered* the run
# (`refs/heads/main`), not the release tag the job later resolves and
# publishes to — the certificate cannot bind a value the workflow computes
# only after it starts — so a regexp that only matches the tag-push
# identity silently rejects every automated release's install.sh (#736).
# Both alternatives are pinned to *this* repo and *this* workflow file; the
# `\.` -escaped dots and the trailing `$` anchor keep the match from
# widening past those two exact identities.
verify_installer_asset() {
	local file="$1" bundle="$2" label="${3:-install.sh}"
	if ! command -v cosign >/dev/null 2>&1; then
		rm -f "$file" "$bundle"
		die "cosign not found — required to verify the installer before running it; install cosign (https://docs.sigstore.dev/system_config/installation/) and retry, or set CENCI_REF=main (or pass --ref main) to install from main instead (unverified)"
	fi
	cosign verify-blob \
		--bundle "$bundle" \
		--certificate-identity-regexp '^https://github\.com/matteobortolazzo/cenci/\.github/workflows/watch-release\.yml@refs/(heads/main|tags/watch/v[0-9]+\.[0-9]+\.[0-9]+)$' \
		--certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
		"$file" >/dev/null 2>&1 || {
		rm -f "$file" "$bundle"
		die "installer verification failed for the downloaded ${label} — cosign could not verify it against the pinned release identity (tampered, truncated, or mismatched signature); retry, or set CENCI_REF=main (or pass --ref main) to install from main instead (unverified)"
	}
}

# refuse_pinned_reexec — dies when this run is already a pinned child that is
# about to re-exec again. exec_pinned_installer stamps its child with
# CENCI_PINNED_CHILD=<release tag>; the marker is honoured only when it is
# exactly a watch/vX.Y.Z release tag (install_lib_release_ref), so a stale or
# hand-set value such as `1` never locks a user out of a normal run, and every
# re-exec site calls this before it resolves or downloads anything. A user who
# really exported a release tag here can recover with `unset
# CENCI_PINNED_CHILD` or an explicit --ref. The marker is unset again once
# the run is past every re-exec site (see the update bootstrap below), so it
# never reaches the nested commands an install runs.
refuse_pinned_reexec() {
	if install_lib_release_ref "${CENCI_PINNED_CHILD-}"; then
		die "refusing to re-exec the pinned installer twice — this run is already the pinned child of ${CENCI_PINNED_CHILD} but has no release ref of its own; pass an explicit --ref <tag>, or unset CENCI_PINNED_CHILD if it was set by hand"
	fi
}

# exec_pinned_installer <tag> — downloads release <tag>'s install.sh and
# install.sh.bundle, verifies them with verify_installer_asset, and execs the
# verified install.sh, replacing the running process. This is the shared
# download→verify→re-exec sequence originally inlined in the piped-invocation
# immutable release pin below; the update-mode bootstrap (#700) reuses it
# verbatim so there is exactly one implementation instead of two independently
# maintained copies. CENCI_REF="<tag>" on the re-exec is the loop guard the
# callers rely on: the child sees CENCI_REF already set and skips its own
# gate outright, so at most one re-exec ever happens per trigger. A second,
# independent guard backs it: the child also gets CENCI_PINNED_CHILD="<tag>",
# and refuse_pinned_reexec stops any run that is about to re-exec while that
# marker names a release tag, so a child that somehow lost its ref (the empty
# `--ref` that parsing now rejects was one way) dies instead of looping. Never
# returns on success; on any failure this cleans up its staged temp files and
# die()s with a message distinct per failure class — it never falls back to
# running an unverified or stale local installer.
exec_pinned_installer() {
	local tag="$1" release_base tmp bundle_tmp
	refuse_pinned_reexec
	if [ "$TUI" -eq 1 ]; then step "Downloading and verifying the installer"; fi
	release_base="https://github.com/${MARKETPLACE_REPO}/releases/download/${tag}"

	# pin_die <message> — reports a failure of this download-verify sequence:
	# cleans up whichever staged temp files exist so far, then die()s. Used
	# instead of repeating "rm -f $tmp $bundle_tmp" at every one of this
	# function's several fail-closed checks below.
	pin_die() {
		rm -f "$tmp" "$bundle_tmp"
		die "$1"
	}

	tmp="" bundle_tmp=""

	# Only watch/* releases publish a signed install.sh (#736) — flow/*
	# and sandbox/* version bumps create bare tags with no Release object
	# and never sign an install.sh asset at all, so resolving to one of
	# those as "latest" must fail fast here, before any network call,
	# with a message naming the invariant — never a confusing install.sh
	# download 404 further down.
	# The gate is the same strict watch/vX.Y.Z check the child's module loader
	# applies (install_lib_release_ref), so a pinned child can never carry a
	# CENCI_REF that the loader would fetch unverified.
	install_lib_release_ref "$tag" || pin_die "only watch/* releases publish a signed install.sh — got tag: $tag"

	tmp="$(mktemp)" || tmp=""
	if [ -z "$tmp" ] || [ ! -f "$tmp" ]; then
		pin_die "could not create a temporary file to stage the pinned install.sh"
	fi
	bundle_tmp="$(mktemp)" || bundle_tmp=""
	if [ -z "$bundle_tmp" ] || [ ! -f "$bundle_tmp" ]; then
		pin_die "could not create a temporary file to stage the pinned install.sh.bundle"
	fi
	if ! curl -fsSL -o "$tmp" "${release_base}/install.sh"; then
		pin_die "could not download install.sh from release tag '${tag}' — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	fi
	if [ ! -s "$tmp" ]; then
		pin_die "downloaded install.sh from release tag '${tag}' was empty — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	fi
	if ! curl -fsSL -o "$bundle_tmp" "${release_base}/install.sh.bundle"; then
		pin_die "could not download install.sh.bundle from release tag '${tag}' — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	fi
	if [ ! -s "$bundle_tmp" ]; then
		pin_die "downloaded install.sh.bundle from release tag '${tag}' was empty — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	fi
	verify_installer_asset "$tmp" "$bundle_tmp"
	rm -f "$bundle_tmp"
	clear_progress
	CENCI_REF="$tag" CENCI_PINNED_CHILD="$tag" exec bash "$tmp" ${CENCI_ORIG_ARGS[@]+"${CENCI_ORIG_ARGS[@]}"}
}

# managed_checkout_dir <script-path> — mirrors the `cenci` wrapper's own
# managed-vs-dev checkout discrimination (`cenci:68-97`) exactly, so the
# wrapper and this installer always agree on what "managed" means. Resolves
# <script-path>'s containing directory (symlink-resolved via `cd -P`, same as
# the wrapper) and, if it matches either client's managed marketplace
# checkout (~/.claude/plugins/marketplaces/cenci or
# ~/.codex/plugins/marketplaces/cenci), prints that resolved directory and
# returns 0. Otherwise — a dev run from a git source checkout, an unmanaged
# copy, or a resolution failure — prints nothing and returns 1. This is a
# gate, not a diagnostic: like resolve_install_ref, it must never print
# anything but the resolved path (or nothing), so `dir="$(managed_checkout_dir ...)"`
# callers never capture a leaked warning.
managed_checkout_dir() {
	local script_path="$1" parent resolved client managed_dir resolved_managed_dir
	parent="$(dirname "$script_path")" || return 1
	resolved="$(cd -P "$parent" >/dev/null 2>&1 && pwd)" || return 1

	for client in claude codex; do
		managed_dir="${HOME}/.${client}/plugins/marketplaces/cenci"
		[ -d "$managed_dir" ] || continue
		resolved_managed_dir="$(cd -P "$managed_dir" >/dev/null 2>&1 && pwd)" || continue
		if [ "$resolved" = "$resolved_managed_dir" ]; then
			printf '%s\n' "$resolved"
			return 0
		fi
	done
	return 1
}

# resolve_install_ref prints the ref that must govern this run's marketplace
# registration (and, through it, every installed plugin's content): the
# caller-selected CENCI_REF when set (env, --ref, or a piped re-exec's own
# CENCI_REF="$pin_tag" — see the immutable-release-pin block below), else the
# newest release tag via cenci_latest_ref. Applies uniformly to every
# dispatch path (install, `cenci-installer update`, repair, dev-from-clone),
# not just the piped re-exec (#625). Capture-only: prints exactly the ref and
# nothing else — no warn/echo leakage — so `ref="$(resolve_install_ref)"`
# callers never see a diagnostic swallowed into the captured value.
resolve_install_ref() {
	if [ -n "$CENCI_REF" ]; then
		printf '%s\n' "$CENCI_REF"
		return 0
	fi
	cenci_latest_ref
}

# validate_ref_format <ref> — whole-string whitelist ([A-Za-z0-9._/-]) via
# bash `[[ =~ ]]` (never line-oriented grep — a multi-line value with a
# matching first line must not slip through). The ref flows straight into a
# marketplace-registration URL/argv for both clients, so anything outside
# this whitelist (spaces, quotes, shell metacharacters) is rejected before
# it's ever interpolated. Also rejects a `..` path segment (which could let
# the ref_available manifest probe resolve a different ref's content than
# the one actually registered with the client CLI) and a leading `-` (which
# risks Codex's `--ref <value>` invocation being misparsed as another flag
# by some arg parsers) — both still empty-string-safe, and neither weakens
# the whitelist's acceptance of slash-containing tags like `watch/v1.2.3`.
validate_ref_format() {
	case "$1" in
	'' | -* | *..*) return 1 ;;
	esac
	[[ "$1" =~ ^[A-Za-z0-9._/-]+$ ]]
}

# ref_available <ref> — probes whether <ref> actually has published
# marketplace content by requesting the repo-root manifest
# (`.claude-plugin/marketplace.json`) both clients' registration ultimately
# reads from. A syntactically valid but unpublished ref (typo'd tag, deleted
# branch, or a release published before its plugin content) must fail here
# rather than silently registering a marketplace with nothing to install.
ref_available() {
	curl -fsSL -o /dev/null "https://raw.githubusercontent.com/${MARKETPLACE_REPO}/$1/.claude-plugin/marketplace.json" 2>/dev/null
}

# ------------------------------------------------------- library modules ----

# install/lib/<name>.sh modules (#1947) are loaded from the same ref this
# script runs from, so a module can never come from a different ref than the
# installer that needs it. load_install_libs runs once, AFTER the immutable
# release pin below: a run that has no trusted sibling (piped, or a lone
# downloaded file) and is not already a pinned child loads no module itself. It
# resolves the newest release (no ref) or takes the explicit release ref
# (CENCI_REF is exactly watch/vX.Y.Z) and re-execs that release's own install.sh
# — so main's installer never needs a module the chosen release lacks, and a
# release that predates modules (the latest, or an older explicit tag) simply
# runs its monolithic installer. A script loads modules in three cases, each
# from the ref that governs the rest of the run: a pinned child (CENCI_REF is
# its exact watch/vX.Y.Z tag and CENCI_PINNED_CHILD names the same tag), a
# trusted sibling checkout, or an explicit non-release ref such as main.
# docs/release-hygiene.md section 8 records the model, its limits and the
# reason for the sibling trust rule below.
#
# INSTALL_SELF is this script's own path, captured at top level. A piped run
# (`curl | bash`) has no BASH_SOURCE, so it stays empty and there is no sibling
# mode at all: an empty path must never be resolved against the working
# directory.
INSTALL_SELF="${BASH_SOURCE[0]:-}"

# install_lib_path_ok <path> — <path> is not a symlink, is owned by the current
# user and is not world-writable. This is hook_health_dir_ok's idiom without
# its group-write rule: a library gets the same trust as the script that loads
# it, and a checkout the client created can be group-writable. The positive
# `find` form fails closed — a missing or failing `find` prints nothing — and
# so does a missing path.
install_lib_path_ok() {
	local p="$1"
	[ ! -L "$p" ] && [ -O "$p" ] || return 1
	[ -n "$(find "$p" -prune ! -perm -002 -print 2>/dev/null)" ]
}

# install_lib_release_ref <ref> — <ref> is exactly watch/vX.Y.Z, the only ref
# shape that has signed library assets. The single definition both
# load_install_libs (the unset-ref guard) and fetch_install_lib (which picks
# the verified path) use, so the gate can never be looser than its consumer.
install_lib_release_ref() {
	[[ "$1" =~ ^watch/v[0-9]+\.[0-9]+\.[0-9]+$ ]]
}

# install_lib_sibling_state <script-dir> <lib-dir> <module-file> — prints how a
# sibling install/lib that exists (or is a symlink) must be treated:
#   untrusted  — the script dir, install/, install/lib/ or the module failed the
#                trust check (foreign owner, world-writable, symlink, not a
#                regular file, or no usable `find`); ignored with a note, never
#                a reason to exit
#   unreadable — the trusted install/lib cannot be both read and searched, so
#                it cannot be shown to be empty or complete; ignored like an
#                untrusted one, with its own note
#   empty      — the trusted, readable install/lib has no entries at all;
#                ignored too
#   missing    — a trusted, non-empty install/lib without the module
#   unusable   — a trusted regular module file that is empty or unreadable
#   ok         — source it
# The trust check runs before any absence check, so an attacker-planted
# directory can neither pass as trusted nor turn into a way to stop the run.
install_lib_sibling_state() {
	local script_dir="$1" lib_dir="$2" lib="$3" entry found=0
	if ! install_lib_path_ok "$script_dir" || ! install_lib_path_ok "$script_dir/install" || ! install_lib_path_ok "$lib_dir"; then
		printf 'untrusted\n'
		return 0
	fi
	if [ ! -r "$lib_dir" ] || [ ! -x "$lib_dir" ]; then
		printf 'unreadable\n'
		return 0
	fi
	for entry in "$lib_dir"/* "$lib_dir"/.[!.]* "$lib_dir"/..?*; do
		if [ -e "$entry" ] || [ -L "$entry" ]; then found=1; break; fi
	done
	if [ "$found" -eq 0 ]; then
		printf 'empty\n'
	elif [ -L "$lib" ]; then
		printf 'untrusted\n'
	elif [ ! -e "$lib" ]; then
		printf 'missing\n'
	elif [ ! -f "$lib" ] || ! install_lib_path_ok "$lib"; then
		printf 'untrusted\n'
	elif [ ! -s "$lib" ] || [ ! -r "$lib" ]; then
		printf 'unusable\n'
	else
		printf 'ok\n'
	fi
}

# install_lib_die <message> [staged files...] — removes the staged temp files,
# then die()s.
install_lib_die() {
	local msg="$1"
	shift
	if [ "$#" -gt 0 ]; then rm -f -- "$@"; fi
	die "$msg"
}

# fetch_install_lib <name> <ref> — stages install/lib/<name>.sh from <ref>,
# sources it, and removes the staged file. A release ref (exactly
# watch/vX.Y.Z) downloads the signed asset install-lib-<name>.sh plus its
# bundle and verifies them with verify_installer_asset — the single identity
# regexp — before anything is sourced; any download, empty-file or verification
# failure exits 1 before any change. Any other ref is the explicit opt-in to
# unverified code that --ref main already is: validate_ref_format, then the raw
# file. A staged file is never sourced before it is verified.
fetch_install_lib() {
	local name="$1" ref="$2" asset tmp="" bundle_tmp="" base
	local retry_main="retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	asset="install-lib-${name}.sh"
	tmp="$(mktemp)" || tmp=""
	if [ -z "$tmp" ] || [ ! -f "$tmp" ]; then
		die "could not create a temporary file to stage ${asset}"
	fi
	if install_lib_release_ref "$ref"; then
		bundle_tmp="$(mktemp)" || bundle_tmp=""
		if [ -z "$bundle_tmp" ] || [ ! -f "$bundle_tmp" ]; then
			install_lib_die "could not create a temporary file to stage ${asset}.bundle" "$tmp"
		fi
		base="https://github.com/${MARKETPLACE_REPO}/releases/download/${ref}"
		if ! curl -fsSL -o "$tmp" "${base}/${asset}"; then
			install_lib_die "could not download ${asset} from release tag '${ref}' — ${retry_main}" "$tmp" "$bundle_tmp"
		fi
		if [ ! -s "$tmp" ]; then
			install_lib_die "downloaded ${asset} from release tag '${ref}' was empty — ${retry_main}" "$tmp" "$bundle_tmp"
		fi
		if ! curl -fsSL -o "$bundle_tmp" "${base}/${asset}.bundle"; then
			install_lib_die "could not download ${asset}.bundle from release tag '${ref}' — ${retry_main}" "$tmp" "$bundle_tmp"
		fi
		if [ ! -s "$bundle_tmp" ]; then
			install_lib_die "downloaded ${asset}.bundle from release tag '${ref}' was empty — ${retry_main}" "$tmp" "$bundle_tmp"
		fi
		verify_installer_asset "$tmp" "$bundle_tmp" "$asset"
		rm -f "$bundle_tmp"
	else
		if ! validate_ref_format "$ref"; then
			install_lib_die "invalid ref '${ref}' — refs may only contain letters, digits, '.', '_', '/', and '-' — ${retry_main}" "$tmp"
		fi
		clear_progress
		printf 'Note: fetching install/lib/%s.sh unverified from %s (not a signed release tag)\n' "$name" "$ref" >&2
		if ! curl -fsSL -o "$tmp" "https://raw.githubusercontent.com/${MARKETPLACE_REPO}/${ref}/install/lib/${name}.sh"; then
			install_lib_die "could not download install/lib/${name}.sh from ref '${ref}' — retry, or use a published release tag" "$tmp"
		fi
		if [ ! -s "$tmp" ]; then
			install_lib_die "downloaded install/lib/${name}.sh from ref '${ref}' was empty — retry, or use a published release tag" "$tmp"
		fi
	fi
	# shellcheck source=/dev/null
	source "$tmp"
	rm -f "$tmp"
}

# load_install_libs — loads install/lib/output.sh exactly once (see the block
# comment above for the ordering rule), in this order:
#   1. a sibling install/lib beside this script. Sibling mode needs the running
#      script to BE the file named install.sh in its own resolved directory
#      (same inode as "$script_dir/install.sh") and not be a symlink itself: a
#      checkout's ./install.sh and the installed cenci-installer, which execs the
#      regular file <checkout>/install.sh. Never a script staged by the pin
#      re-exec — a bare `mktemp` file directly in $TMPDIR, whose directory a
#      user-owned, non-world-writable $TMPDIR (the macOS default, pam_tmpdir)
#      would otherwise make a "trusted" sibling host — and never a script merely
#      named differently beside an install/lib, nor any symlink, whatever its
#      name (a symlink named install.sh in another directory would otherwise
#      trust that directory's install/lib, which is not where the target lives).
#      Each takes the re-exec or fetch below. Such a script is simply not a
#      sibling, so it gets no note: nothing was ignored. For a sibling script,
#      the tree must pass install_lib_path_ok. A trusted tree whose module file
#      is absent, empty or unreadable exits 1; an untrusted tree (a module that
#      is not a regular file included), one that is not readable and
#      searchable, or an empty one is ignored with a one-line stderr note whose
#      last clause names what happens instead: a verified re-exec of a release
#      installer (case 2) or the module fetch (case 3).
#   2. no sibling, and either CENCI_REF unset (piped, or a lone downloaded file)
#      or CENCI_REF an exact release ref (watch/vX.Y.Z) that this script is not
#      already the pinned child of (CENCI_PINNED_CHILD differs from it): the
#      same verified re-exec the pin block does, so a script and its module
#      always share one verified ref. With no ref, resolve the newest release
#      tag; with one, take it. exec_pinned_installer dies on any tag that is not
#      exactly watch/vX.Y.Z and on a run whose marker names a release tag other
#      than the ref (the loop guard, refuse_pinned_reexec). The child has
#      CENCI_REF and the marker set to the tag, so it never loops, loads its
#      own module at that tag, and a release that predates modules (an older
#      explicit tag, or a latest release from before the split) runs as its own
#      monolithic installer. This script fetches no module itself on this path.
#   3. fetch_install_lib at the ref CENCI_REF names: for the pinned child of a
#      release tag the module is verified, for any other ref (main) it is the
#      explicit unverified raw opt-in.
# Afterwards every helper the module owns must exist, or the run exits 1.
# Only the helpers the module defines are used after this point; the output
# state they read (colours, TUI, PROGRESS) and die/step/clear_progress are
# defined above and never reset here. A module is sourced INSIDE this function,
# so load_install_libs's locals (name, ref, fn, state, ...) are visible to the
# module while it loads, and a top-level `declare` in a module is function-local
# here: a module must define functions, or use `declare -g` for state it keeps.
load_install_libs() {
	local name=output ref="" fn state="" self_dir="" script_dir="" lib_dir="" lib="" loaded=0 reason="" how=fetch
	if [ -z "$CENCI_REF" ]; then
		how=latest
	elif install_lib_release_ref "$CENCI_REF" && [ "${CENCI_PINNED_CHILD-}" != "$CENCI_REF" ]; then
		how=ref
	fi
	if [ -n "${INSTALL_SELF-}" ] && [ -f "$INSTALL_SELF" ] && [ ! -L "$INSTALL_SELF" ] &&
		self_dir="$(dirname -- "$INSTALL_SELF" 2>/dev/null)" && [ -n "$self_dir" ] &&
		script_dir="$(CDPATH='' cd -P -- "$self_dir" 2>/dev/null && pwd -P)" && [ -n "$script_dir" ] &&
		[ "$INSTALL_SELF" -ef "$script_dir/install.sh" ]; then
		lib_dir="$script_dir/install/lib"
		lib="$lib_dir/${name}.sh"
		if [ -e "$lib_dir" ] || [ -L "$lib_dir" ]; then
			state="$(install_lib_sibling_state "$script_dir" "$lib_dir" "$lib")"
			case "$state" in
			ok)
				# shellcheck source=install/lib/output.sh
				source "$lib"
				loaded=1
				;;
			missing | unusable)
				die "install library install/lib/${name}.sh is missing, empty or unreadable beside ${script_dir}/ — reinstall or update cenci; nothing was changed"
				;;
			empty) reason="it is empty" ;;
			unreadable) reason="it is not readable and searchable by you" ;;
			*) reason="it is not owned by you, is writable by others, is a symlink or not a regular file, or find is missing" ;;
			esac
			if [ "$loaded" -eq 0 ]; then
				clear_progress
				case "$how" in
				latest) printf 'Note: ignoring the install/lib beside %s (%s); re-executing the latest release installer instead\n' "$script_dir" "$reason" >&2 ;;
				ref) printf 'Note: ignoring the install/lib beside %s (%s); re-executing the %s release installer instead\n' "$script_dir" "$reason" "$CENCI_REF" >&2 ;;
				*) printf 'Note: ignoring the install/lib beside %s (%s); fetching install/lib/%s.sh instead\n' "$script_dir" "$reason" "$name" >&2 ;;
				esac
			fi
		fi
	fi
	if [ "$loaded" -eq 0 ]; then
		case "$how" in
		latest)
			refuse_pinned_reexec
			ref="$(cenci_latest_ref)" || die "could not resolve the latest cenci release tag to install from (offline, or no release has been published yet) — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
			exec_pinned_installer "$ref"
			;;
		ref)
			# exec_pinned_installer's own refuse_pinned_reexec dies when the marker
			# names a different release, so a child can never re-exec twice.
			exec_pinned_installer "$CENCI_REF"
			;;
		esac
		fetch_install_lib "$name" "$CENCI_REF"
	fi
	for fn in say ok detail_ok warn fail; do
		declare -F "$fn" >/dev/null || die "install library ${name}.sh did not define ${fn}() — retry, or use a published release tag"
	done
}

# lazyboards_installed_version prints the bare semver of the installed binary
# (`lazyboards --version` prints "lazyboards <version>", where a go-install
# build may carry a leading v).
lazyboards_installed_version() {
	[ "$BOARD_SOURCE" = cenci ] || return 1
	run_bounded 5 "$BOARD_BIN" --version 2>/dev/null | sed -n '1s/^lazyboards v\{0,1\}//p'
}

# install_lazyboards_binary <version> — download the GoReleaser archive for
# this platform, verify its sha256 against the release's checksums.txt, and
# install the binary at ~/.local/bin/lazyboards.
install_lazyboards_binary() {
	local ver="$1" goos sumtool archive url_base tmp sum dest_dir dest staged staged_ver
	local replace=-n
	if [ "$BOARD_SOURCE" = cenci ]; then replace=-f; fi
	case "$OS" in
	macos) goos=darwin ;;
	*) goos=linux ;;
	esac
	if have sha256sum; then
		sumtool="sha256sum"
	elif have shasum; then
		sumtool="shasum -a 256"
	else
		fail "lazyboards: neither sha256sum nor shasum is available to verify the download"
		return 1
	fi
	archive="lazyboards_${ver}_${goos}_${ARCH}.tar.gz"
	url_base="https://github.com/${LAZYBOARDS_REPO}/releases/download/v${ver}"
	# Verify temp-dir creation before use — an unchecked failure would let the
	# paths below collapse to the current directory.
	tmp="$(mktemp -d)" || tmp=""
	if [ -z "$tmp" ] || [ ! -d "$tmp" ]; then
		fail "lazyboards: could not create a temporary download directory"
		return 1
	fi
	if ! curl -fsSL -o "$tmp/$archive" "$url_base/$archive" ||
		! curl -fsSL -o "$tmp/checksums.txt" "$url_base/checksums.txt"; then
		fail "lazyboards: download failed ($url_base/$archive)"
		rm -rf "$tmp"
		return 1
	fi
	sum="$($sumtool "$tmp/$archive" | cut -d' ' -f1)" || sum=""
	if [ -z "$sum" ] || ! grep -q "^${sum}  ${archive}\$" "$tmp/checksums.txt"; then
		fail "lazyboards: checksum verification failed for $archive"
		rm -rf "$tmp"
		return 1
	fi
	if ! tar -xzf "$tmp/$archive" -C "$tmp" lazyboards; then
		fail "lazyboards: could not extract $archive"
		rm -rf "$tmp"
		return 1
	fi
	dest_dir="$HOME/.local/bin"
	dest="$dest_dir/lazyboards"
	if [ -L "$dest" ] || { [ -e "$dest" ] && [ ! -f "$dest" ]; }; then
		fail "lazyboards: $dest exists with an unsupported file type — left untouched"
		rm -rf "$tmp"
		return 1
	fi
	if ! mkdir -p "$dest_dir"; then
		fail "lazyboards: could not create $dest_dir"
		rm -rf "$tmp"
		return 1
	fi
	staged="$(mktemp "$dest_dir/.lazyboards.XXXXXX")" || staged=""
	if [ -z "$staged" ] || [ ! -f "$staged" ]; then
		fail "lazyboards: could not create a staged binary in $dest_dir"
		rm -rf "$tmp"
		return 1
	fi
	if ! cp "$tmp/lazyboards" "$staged" || ! chmod 755 "$staged"; then
		fail "lazyboards: could not stage the verified binary"
		rm -f "$staged"
		rm -rf "$tmp"
		return 1
	fi
	staged_ver="$(run_bounded 5 "$staged" --version 2>/dev/null | sed -n '1s/^lazyboards v\{0,1\}//p')"
	if [ "$staged_ver" != "$ver" ]; then
		fail "lazyboards: staged binary reports '${staged_ver:-no version}', expected $ver"
		rm -f "$staged"
		rm -rf "$tmp"
		return 1
	fi
	# A separate install may have finished while the release downloaded.
	# Only a previously managed file is eligible for replacement. With
	# mv -n, a skipped move can exit successfully and leave the stage behind.
	detect_lazyboards
	if [ "$BOARD_SOURCE" = external ]; then
		rm -f "$staged"
		rm -rf "$tmp"
		return 0
	fi
	if ! mv "$replace" "$staged" "$dest" || [ -e "$staged" ]; then
		fail "lazyboards: could not atomically install to $dest"
		rm -f "$staged"
		rm -rf "$tmp"
		return 1
	fi
	rm -rf "$tmp"
	BOARD_SOURCE=cenci
	BOARD_BIN="$dest"
	managed_lazyboards_result "$ver" installed
}

managed_lazyboards_result() {
	local label="lazyboards · managed copy" result="v$1 · $2"
	if [ "$TUI" -eq 1 ]; then
		if [ "$((5 + ${#label} + ${#result}))" -gt "$TERM_COLUMNS" ]; then
			ok "$label"
			say "    $result"
		else
			ok "$label $result"
		fi
	elif [ "$2" = installed ]; then
		ok "lazyboards v$1 installed → ~/.local/bin/lazyboards"
	else
		ok "Managed lazyboards v$1 is already up to date"
	fi
}

verify_lazyboards_resolution() {
	local managed="$HOME/.local/bin/lazyboards" resolved
	resolved="$(type -P lazyboards || true)"
	if [ ! -f "$resolved" ] || [ ! -x "$resolved" ]; then
		fail "lazyboards installed at $managed, but ~/.local/bin is not on PATH"
		return 1
	fi
	if ! [ "$resolved" -ef "$managed" ]; then
		# A separate install can intentionally take precedence. Identify
		# the active command without implying we updated that copy.
		if [ "$TUI" -eq 1 ]; then
			say "    PATH uses an external copy."
		else
			ok "PATH uses $resolved (managed externally)"
			say "    cenci manages $managed"
		fi
		return 0
	fi
	detail_ok "lazyboards command resolves to the managed binary"
}

refresh_lazyboards() {
	local installed_ver latest_ver
	step "Setting up lazyboards"
	installed_ver="$(lazyboards_installed_version || true)"
	if ! latest_ver="$(lazyboards_latest_version)"; then
		fail "could not resolve the latest lazyboards release — see https://github.com/${LAZYBOARDS_REPO}/releases"
		return 1
	fi
	if [ -n "$installed_ver" ] && [ "$installed_ver" = "$latest_ver" ]; then
		managed_lazyboards_result "$installed_ver" current
	else
		install_lazyboards_binary "$latest_ver"
	fi
}

step_lazyboards_setup() {
	[ "$LAZYBOARDS" != no ] || return 0
	# The review, plugin installs and sandbox build may have taken minutes.
	# Refresh ownership before probing a binary or requesting a release.
	detect_lazyboards
	if [ "$BOARD_SOURCE" = cenci ] || { [ "$BOARD_SOURCE" = absent ] && [ "$LAZYBOARDS" = yes ]; }; then
		if ! refresh_lazyboards; then
			INSTALL_FAILED=1
			return 0
		fi
	fi
	if [ "$BOARD_SOURCE" = cenci ]; then
		verify_lazyboards_resolution || INSTALL_FAILED=1
	elif [ "$BOARD_SOURCE" = external ]; then
		if ! type -P lazyboards >/dev/null; then
			if [ "$LAZYBOARDS" = yes ]; then
				fail "lazyboards is outside PATH. Add ${BOARD_BIN%/*} to PATH to use it."
				INSTALL_FAILED=1
			fi
		elif [ "$MODE" = update ]; then
			if [ "$TERM_COLUMNS" -lt 35 ]; then ok "lazyboards · external"; else ok "lazyboards · managed externally"; fi
		fi
	fi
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

step_cenci_notes() {
	selected cenci || return 0
	[ "$HAS_CLAUDE" -eq 1 ] || return 0
	step "cenci next steps"
	if have gh && gh auth status >/dev/null 2>&1; then
		ok "GitHub CLI is authenticated"
	else
		warn "cenci drives GitHub issues and PRs through the gh CLI — run: gh auth login"
	fi
	say "  then, in each project you want to use it in, run ${BOLD}/cenci:configure${RESET} once inside Claude Code"
}

terminal_summary() {
	local action=Install
	if [ "$MODE" = update ]; then action=Update; fi
	say ""
	if [ "$INSTALL_FAILED" -ne 0 ] || [ -z "$SELECTED" ]; then
		say "  ${RED}${BOLD}$action incomplete${RESET}"
		say "  See the errors above. Run cenci doctor to check your setup."
		return
	fi
	say "  ${GREEN}${BOLD}$action complete${RESET}"
	if [ "$MODE" = update ]; then
		say "  Restart agent sessions."
	else
		say "  Check setup with ${BOLD}cenci doctor${RESET}."
		if selected cenci && [ "$HAS_CLAUDE" -eq 1 ]; then
			if [ "$TERM_COLUMNS" -lt 58 ]; then
				say "  In Claude Code, run"
				say "  ${BOLD}/cenci:configure${RESET}."
			else
				say "  Run ${BOLD}/cenci:configure${RESET} in Claude Code to set up a project."
			fi
		fi
	fi
	if [ "$HAS_CODEX" -eq 1 ]; then
		say "  Check Codex hooks with ${BOLD}/hooks${RESET}."
	fi
	say ""
}

final_summary() {
	if [ "$TUI" -eq 1 ]; then terminal_summary; return; fi
	step "Done"
	if [ "$INSTALL_FAILED" -eq 1 ]; then
		say "  ${YELLOW}Some steps failed — see the ✗ lines above.${RESET}"
	fi
	if [ -z "$SELECTED" ]; then
		say "  ${YELLOW}No plugins ended up installed.${RESET}"
		return
	fi
	say "  Reconciled: ${BOLD}${SELECTED}${RESET}"
	say ""
	say "  Try it out:"
	if selected cenci-sandbox; then
		if [ "$HAS_CLAUDE" -eq 1 ] || [ "$HAS_CODEX" -eq 1 ]; then
			say "    cn                # Claude Code inside the container (alias for: cenci open)"
		fi
		if [ "$HAS_CLAUDE" -eq 1 ]; then
			say "    cn ch|cs|co|cf    # Claude in the container: haiku/sonnet/opus/fable"
		fi
		if [ "$HAS_CODEX" -eq 1 ]; then
			say "    cn xl|xt|xa|xs    # Codex in the container: luna/terra/astra/sol"
		fi
	fi
	if selected cenci && [ "$HAS_CLAUDE" -eq 1 ]; then
		say "    claude → /cenci:configure # one-time project setup"
	fi
	if selected cenci && [ "$HAS_CODEX" -eq 1 ]; then
		say "    codex                       # portable cenci conventions are available"
	fi
	if selected cenci-watch; then
		say "    (start a supported agent session — status appears in configured surfaces)"
		if [ "$(tmux_defaults_state "$(tmux_defaults_path)")" = managed ]; then
			say "    tmux -L cenci -f \"$(tmux_defaults_path)\" new-session -A -s cenci   # cenci's own tmux server with the shipped defaults"
		fi
	fi
	if [ "$BOARD_SOURCE" != absent ]; then
		if have tmux; then
			say "    tmux              # lazyboards dispatches into tmux windows — start it first"
		fi
		say "    lazyboards        # kanban board wired to the workflow — see docs/orchestration.md"
	fi
	if selected cenci-watch; then
		say ""
		say "  Autonomy stays off until you arm it (fleet-wide switches, per machine):"
		say "    cenci dispatch plan-refined on|off|status   # unattended planning pickup"
		say "    cenci automerge on|off|status               # hands-off PR merging"
		say "  Guide: docs/autonomous-loop.md"
	fi
	say ""
	say "  Check installation health: ${BOLD}cenci doctor${RESET}"
	say "  Update everything later:  ${BOLD}cenci update${RESET}"
	say "  Docs: https://github.com/$MARKETPLACE_REPO/blob/main/docs/getting-started.md"
}

# ---------------------------------------------------------------- uninstall ----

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

# Optional host customization. These steps never run in doctor/uninstall and
# default to no, including under --yes. Host approvals remain separate from
# the container's approval bypass and from Codex hook trust.
host_settings_update() {
	local file="$1" filter="$2" value="$3" tmp backup
	if [ -L "$file" ] || { [ -e "$file" ] && [ ! -f "$file" ]; }; then
		fail "host settings: refusing unsupported file $file"
		return 1
	fi
	mkdir -p "$(dirname "$file")" || return 1
	tmp="$(mktemp "${file}.cenci-tmp.XXXXXX")" || return 1
	if [ -f "$file" ]; then
		if ! jq -e 'type == "object"' "$file" >/dev/null 2>&1 ||
			! jq --arg value "$value" "$filter" "$file" >"$tmp"; then
			fail "host settings: invalid settings in $file; left untouched"
			rm -f "$tmp"
			return 1
		fi
		if cmp -s "$file" "$tmp"; then rm -f "$tmp"; return 0; fi
		backup="$(mktemp "${file}.cenci-backup.XXXXXX")" || { rm -f "$tmp"; return 1; }
		if ! cp "$file" "$backup"; then rm -f "$tmp"; return 1; fi
		ok "backed up $file to $backup"
	else
		if ! printf '{}\n' | jq --arg value "$value" "$filter" >"$tmp"; then
			rm -f "$tmp"
			return 1
		fi
	fi
	chmod 600 "$tmp" && mv "$tmp" "$file"
}

install_host_ccline() {
	# Same pinned release as sandbox/Dockerfile.base. Digests are the upstream
	# GitHub release asset SHA-256 values, fixed here rather than fetched beside
	# the archive being verified.
	local archive digest tmp actual dest staged
	case "$OS/$ARCH" in
	linux/amd64) archive=ccline-linux-x64-static.tar.gz; digest=9b7d4b2bdd8f24e6db09c837f4e464ec7aa5155d963cbec191b683b760bc2706 ;;
	linux/arm64) archive=ccline-linux-arm64-static.tar.gz; digest=4010abd7048bb14c65f4784d5bfe1e7a1ddeca3193172a0cc3cce4e3e121fcab ;;
	macos/amd64) archive=ccline-macos-x64.tar.gz; digest=33fb5ee0584495e9bab4b533dd920850628a5a3e2bdcfd241c07bb2c1fb88dfd ;;
	macos/arm64) archive=ccline-macos-arm64.tar.gz; digest=75f6a15a606c5a9d7fb0daebb0c76fec941add4e978e7efe127988bf3dcac2f7 ;;
	*) fail "ccline: unsupported host $OS/$ARCH"; return 1 ;;
	esac
	tmp="$(mktemp -d)" || return 1
	[ -n "$tmp" ] && [ -d "$tmp" ] || return 1
	if ! curl -fsSL -o "$tmp/archive" "https://github.com/Haleclipse/CCometixLine/releases/download/v1.1.2/$archive"; then
		rm -rf "$tmp"; return 1
	fi
	actual=""
	if have sha256sum; then actual="$(sha256sum "$tmp/archive")" || actual="";
	elif have shasum; then actual="$(shasum -a 256 "$tmp/archive")" || actual=""; fi
	if [ "${actual%% *}" != "$digest" ]; then
		fail "ccline: checksum verification failed for $archive"
		rm -rf "$tmp"; return 1
	fi
	# Extract only the executable, to stdout: archive paths and links cannot
	# create arbitrary filesystem entries.
	if ! tar -xOzf "$tmp/archive" ccline >"$tmp/ccline" || [ ! -s "$tmp/ccline" ]; then
		rm -rf "$tmp"; return 1
	fi
	dest="$HOME/.local/bin/ccline"
	if [ -L "$dest" ] || { [ -e "$dest" ] && [ ! -f "$dest" ]; }; then
		fail "ccline: refusing unsupported file $dest"; rm -rf "$tmp"; return 1
	fi
	mkdir -p "$HOME/.local/bin" || { rm -rf "$tmp"; return 1; }
	staged="$(mktemp "$HOME/.local/bin/.ccline.XXXXXX")" || { rm -rf "$tmp"; return 1; }
	if ! cp "$tmp/ccline" "$staged" || ! chmod 755 "$staged" || ! mv "$staged" "$dest"; then
		rm -f "$staged"; rm -rf "$tmp"; return 1
	fi
	rm -rf "$tmp"
	HOST_CCLINE_BIN="$dest"
}

setup_codex_host_permissions() {
	local rules="${CODEX_HOME:-$HOME/.codex}/rules/cenci-host.rules" tmp
	local policy='# Managed by cenci host permissions
prefix_rule(pattern=["gh"], decision="allow")'
	# A managed header can survive manual edits. Keep any added prompt or
	# deny rules, and leave an exact copy alone on subsequent runs.
	if [ -e "$rules" ] || [ -L "$rules" ]; then
		if [ -f "$rules" ] && [ ! -L "$rules" ] && printf '%s\n' "$policy" | cmp -s - "$rules"; then
			return 0
		fi
		fail "Existing Codex rules at $rules differ from cenci defaults. Review them before enabling host gh access."
		return 1
	fi
	if ! mkdir -p "${rules%/*}" || ! tmp="$(mktemp "${rules}.XXXXXX")"; then
		fail "Could not prepare Codex rules at $rules"
		return 1
	fi
	# Publish without replacing a rules file created during setup.
	if ! printf '%s\n' "$policy" >"$tmp" || ! chmod 600 "$tmp" || ! ln "$tmp" "$rules"; then
		rm -f "$tmp"
		fail "Could not install Codex rules at $rules"
		return 1
	fi
	rm -f "$tmp"
}

step_host_setup() {
	local settings command
	settings="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json"
	if [ "$HAS_CLAUDE" -eq 1 ] && [ "$HOST_CCLINE" = yes ]; then
		step "Host Claude status line"
		# Existing status lines belong to the user, including existing ccline.
		if [ -f "$settings" ] && jq -e 'has("statusLine")' "$settings" >/dev/null 2>&1; then
			ok "existing Claude status line preserved"
		else
			HOST_CCLINE_BIN="$(command -v ccline 2>/dev/null)" || HOST_CCLINE_BIN=""
			if [ -z "$HOST_CCLINE_BIN" ] && ! install_host_ccline; then
				fail "could not install host ccline"; INSTALL_FAILED=1
			else
				# @sh handles spaces and quotes in home/PATH entries.
				# shellcheck disable=SC2016 # jq variables
				if ! command="$(jq -nr --arg bin "$HOST_CCLINE_BIN" '$bin | @sh')" || [ -z "$command" ]; then
					fail "could not prepare the host ccline command"
					INSTALL_FAILED=1
				elif host_settings_update "$settings" '.statusLine = {type:"command",command:$value,padding:0}' "$command"; then
					ok "Claude status line configured"
				else
					fail "could not configure the Claude status line in $settings"
					INSTALL_FAILED=1
				fi
			fi
		fi
	fi
	if [ "$HOST_PERMISSIONS" = yes ]; then
		step "Host GitHub command permissions"
		if [ "$HAS_CLAUDE" -eq 1 ]; then
			host_settings_update "$settings" '.permissions.allow = (((.permissions.allow // []) + ["Bash(gh:*)"]) | unique)' '' || INSTALL_FAILED=1
		fi
		if [ "$HAS_CODEX" -eq 1 ]; then
			setup_codex_host_permissions || INSTALL_FAILED=1
		fi
		if [ "$INSTALL_FAILED" -eq 0 ]; then
			ok "GitHub setup finished; existing deny/prompt policies still apply. Restart host clients to load settings."
		fi
	fi
}

# ------------------------------------------------------------------- main ----

MODE=install
BUILD_IMAGE=ask
LAZYBOARDS=ask
BOARD_SOURCE=absent
BOARD_BIN=""
GUI_LINK=no
WIDGETS=""
TMUX_DEFAULTS=ask
LOGIN_SERVICE=ask
HOST_CCLINE=ask
HOST_PERMISSIONS=ask
INSTALL_FAILED=0
ONLY_GIVEN=0
ONLY_LIST=""
# Set when --no-tmux-defaults appears anywhere, so tmux-defaults mode can reject
# the contradiction even when a later --tmux-defaults overrides TMUX_DEFAULTS.
NO_TMUX_DEFAULTS_GIVEN=0
CENCI_REF="${CENCI_REF:-}"
# Captured before the arg-parse loop below consumes "$@" via shift, so the
# piped-release-pin re-exec can forward the caller's original arguments
# (including --ref) to the resolved tag's install.sh.
CENCI_ORIG_ARGS=("$@")

usage() {
	cat <<'EOF'
cenci installer — one command for the whole package.

Usage:
  cenci-installer              review setup and install or repair
  cenci-installer --host-ccline --host-permissions  optional host setup
  cenci-installer update       refresh plugins and existing integrations without prompts
  cenci-installer doctor       check prerequisites, change nothing
  cenci-installer tmux-defaults  install only the managed tmux defaults
                                (no network call from a checkout or the
                                installed cenci-installer; a lone downloaded
                                install.sh first verifies the latest release's
                                installer and its module; no other step runs)
  cenci-installer uninstall    remove plugins, PATH links, daemon, config,
                                and every cenci sandbox container/image/
                                volume on this machine

Initial install (one command):
  curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash

  Requires cosign to verify the downloaded release installer. See
  docs/getting-started.md to verify before executing the bootstrap itself.

  Resolves to the latest release tag by default (not live main) — a piped
  run with CENCI_REF unset re-execs itself, verified, from the newest
  release tag's install.sh. That resolved ref then pins the client
  marketplace registration and all three installed plugins' content too, on
  every path (install, update, repair, dev-from-clone) — not just which
  install.sh runs. Set CENCI_REF=main (or pass --ref main) to explicitly
  opt into bleeding-edge, unverified main instead (unsafe; development use
  only); it is the only path that intentionally tracks main.

From a source checkout, ./install.sh accepts the same arguments.

Terminal setup:
  Move with ↑/↓ or j/k. Space toggles an option. Enter installs. q cancels.
  On small or basic terminals, type a number to toggle it, then Enter to install.
  New widgets, lazyboards and host permissions start unchecked.
  Updates leave external lazyboards installs alone. Use --build to rebuild.

Flags:
  --host-ccline / --no-host-ccline       set up / skip host Claude status line (default No)
  --host-permissions / --no-host-permissions
                                        allow all host gh commands, including API writes
                                        / skip command grants (default No)
  --yes                                 skip the review and use plain output
                                         (install includes all detected widgets,
                                         skips image build unless --build)
  --build / --no-build                  force / skip the sandbox image build
  --lazyboards / --no-lazyboards        ensure lazyboards is present / skip it
                                         (uninstall removes the managed copy and
                                         legacy config, preserves external installs)
  --tmux-defaults / --no-tmux-defaults  force / skip cenci's managed tmux defaults for its own
                                         "cenci" tmux server (never your default server or
                                         tmux config). Installed by default; update mode
                                         creates a missing copy only with --tmux-defaults;
                                         uninstall mode keeps it with --no-tmux-defaults.
                                         For only this step, use the tmux-defaults mode
                                         (--no-tmux-defaults is a usage error there)
  --no-login-service                    skip starting the daemon at login
                                         (a systemd user unit or launchd agent)
  --ref <ref>                           marketplace + plugin content, and the installer
                                         itself, all come from this ref instead of the
                                         resolved latest release tag (e.g. --ref main,
                                         unverified — see above);
                                         same as CENCI_REF=<ref>
  --only <list> / --only=<list>         comma-separated subset of cenci, cenci-watch,
                                         cenci-sandbox. cenci-watch is mandatory: the cenci
                                         binary that flow and the sandbox launcher run ships
                                         in it. Update mode reconciles exactly the listed
                                         plugins (installs missing ones, updates installed
                                         ones) and leaves unlisted plugins untouched.
                                         Install and update only; doctor and uninstall
                                         always cover the whole stack, and tmux-defaults
                                         touches no plugin
  --help                                this text

Usage errors (unknown option, missing value, conflicting flags) exit 2.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	update | --update) MODE=update ;;
	doctor | --doctor) MODE=doctor ;;
	uninstall | --uninstall) MODE=uninstall ;;
	tmux-defaults) MODE=tmux-defaults ;;
	--yes | -y) ASSUME_YES=1 ;;
	--build) BUILD_IMAGE=yes ;;
	--no-build) BUILD_IMAGE=no ;;
	--lazyboards) LAZYBOARDS=yes ;;
	--no-lazyboards) LAZYBOARDS=no ;;
	--tmux-defaults) TMUX_DEFAULTS=yes ;;
	--no-tmux-defaults) TMUX_DEFAULTS=no; NO_TMUX_DEFAULTS_GIVEN=1 ;;
	--no-login-service) LOGIN_SERVICE=no ;;
	--host-ccline) [ "$HOST_CCLINE" != no ] || usage_die "conflicting host ccline flags"; HOST_CCLINE=yes ;;
	--no-host-ccline) [ "$HOST_CCLINE" != yes ] || usage_die "conflicting host ccline flags"; HOST_CCLINE=no ;;
	--host-permissions) [ "$HOST_PERMISSIONS" != no ] || usage_die "conflicting host permissions flags"; HOST_PERMISSIONS=yes ;;
	--no-host-permissions) [ "$HOST_PERMISSIONS" != yes ] || usage_die "conflicting host permissions flags"; HOST_PERMISSIONS=no ;;
	--ref)
		[ $# -ge 2 ] || usage_die "--ref requires a value (see --help)"
		[ -n "$2" ] || usage_die "--ref requires a non-empty value (see --help)"
		CENCI_REF="$2"
		shift
		;;
	--ref=*)
		# An empty ref would leave CENCI_REF unset and send the run to the
		# latest-release re-exec, whose child re-parses the same arguments and
		# resets CENCI_REF to empty again: reject it here, before any network call.
		[ -n "${1#--ref=}" ] || usage_die "--ref requires a non-empty value (see --help)"
		CENCI_REF="${1#--ref=}"
		;;
	--only)
		[ $# -ge 2 ] || usage_die "--only requires a value — a comma-separated list of: cenci, cenci-watch, cenci-sandbox (see --help)"
		[ "$ONLY_GIVEN" -eq 0 ] || usage_die "--only given more than once — pass one comma-separated list (see --help)"
		ONLY_GIVEN=1
		ONLY_LIST="$2"
		shift
		;;
	--only=*)
		[ "$ONLY_GIVEN" -eq 0 ] || usage_die "--only given more than once — pass one comma-separated list (see --help)"
		ONLY_GIVEN=1
		ONLY_LIST="${1#--only=}"
		;;
	--help | -h)
		usage
		exit 0
		;;
	*) usage_die "unknown option '$1' (see --help)" ;;
	esac
	shift
done

# --only is validated once, after the loop: a mode word may follow the flag
# (`--only cenci-watch doctor`), and a usage error must never pay for the
# release-pin network lookup below.
if [ "$ONLY_GIVEN" -eq 1 ]; then
	case "$MODE" in
	doctor | uninstall) usage_die "--only is not supported in $MODE mode — doctor and uninstall always cover the whole stack (see --help)" ;;
	tmux-defaults) usage_die "--only is not supported in $MODE mode — it only installs the managed tmux defaults and touches no plugin (see --help)" ;;
	esac
	apply_only_selection "$ONLY_LIST"
fi

# The mode installs exactly the tmux defaults, so skipping them contradicts it.
if [ "$MODE" = tmux-defaults ] && [ "$NO_TMUX_DEFAULTS_GIVEN" -eq 1 ]; then
	usage_die "--no-tmux-defaults conflicts with tmux-defaults mode — the mode installs only the tmux defaults (see --help)"
fi

if [ "$ASSUME_YES" -eq 1 ]; then
	BOLD='' DIM='' RED='' GREEN='' YELLOW='' BLUE='' RESET=''
elif have_controlling_tty; then
	INTERACTIVE=1
	case "$MODE" in
	install | update)
		if [ -t 1 ]; then
			TUI=1
			terminal_size
			step "Checking the cenci release"
		fi
		;;
	esac
fi

# ------------------------------------------------ immutable release pin ----

# Piped invocations (`curl -fsSL ... | bash`) have no on-disk script path:
# bash reports $0 (and BASH_SOURCE[0], when set) as the bare word "bash" —
# no path component, and not resolved against a real file — in that mode. A
# from-file run — a source checkout's ./install.sh, the cenci-installer
# wrapper, or `cenci-installer update` — always resolves to a real, readable
# file with a path component, so this guard is a no-op there (verified
# empirically; see the plan's Risks). Only the piped path, and only when
# CENCI_REF is still unset (env, --ref, or a prior re-exec's own
# CENCI_REF="$pin_tag" all skip this), resolves the latest release tag,
# downloads install.sh + install.sh.bundle from that release's assets,
# cryptographically verifies them with cosign, and only then re-execs — the
# AC1/AC2 default: a fresh piped install runs only cryptographically
# verified, release-pinned code, never live main, unless the caller
# explicitly opts out. Verification failure always calls die() with a
# distinct message per failure class and never falls back to running main
# or any other unverified ref (AC4).
pin_self="${BASH_SOURCE[0]:-$0}"
# A real `curl | bash` invocation reports $0 as the bare word "bash" — no
# path separator at all, since bash never resolves it against $PATH into a
# path for $0/BASH_SOURCE. A from-file run (source checkout's ./install.sh,
# the cenci-installer wrapper, `cenci-installer update`, or this script's own
# re-exec below) always has a path component. So the absence of a `/` in
# pin_self is itself sufficient evidence of a piped run, and — unlike -f/-r
# alone — can't be fooled by a coincidentally-named regular file called
# "bash" sitting in the caller's CWD (which would otherwise make -f/-r look
# like a from-file invocation). Blank out pin_self in that case so the -f/-r
# checks below correctly fall through to "piped". The `[ ! -t 0 ]` (stdin is
# not a terminal) check is a secondary guard: it stops an interactive
# from-file run with a bare-word BASH_SOURCE (unusual, but not impossible)
# from being misdetected as piped.
case "$pin_self" in
	*/*) : ;;
	*) pin_self="" ;;
esac
if [ -z "$CENCI_REF" ] && [ ! -t 0 ] && { [ -z "$pin_self" ] || [ ! -f "$pin_self" ] || [ ! -r "$pin_self" ]; }; then
	refuse_pinned_reexec
	pin_tag="$(cenci_latest_ref)" || die "could not resolve the latest cenci release tag to install from (offline, or no release has been published yet) — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
	# Re-exec from a temp *file*, never a re-pipe: the child then sees a
	# real, readable BASH_SOURCE[0] and skips this block outright. Setting
	# CENCI_REF="$pin_tag" for the child (inside exec_pinned_installer) is a
	# second, independent guard against an infinite re-exec loop, and the
	# CENCI_PINNED_CHILD marker it sets is a third (refuse_pinned_reexec).
	exec_pinned_installer "$pin_tag"
fi

# Library modules load here and nowhere earlier (#1947): only now does this
# script know its own ref. An unpinned piped parent never reaches this line —
# the block above re-execs the newest release's installer. The loader does the
# same, for the newest release or for an explicit release ref, when a script has
# no trusted sibling and is not already the pinned child of its ref; that
# installer loads its own module at its own tag. say/ok/detail_ok/warn/fail
# exist from this line on.
load_install_libs

# Without a terminal, avoid long builds unless the caller asked for one.
if [ "$BUILD_IMAGE" = ask ] && [ "$TUI" -eq 0 ]; then BUILD_IMAGE=no; fi

detect_platform
detect_clients

if [ "$TUI" -eq 0 ]; then
	say ""
	say "${BOLD}cenci installer${RESET} — $(platform_label)"
fi

if [ "$MODE" = doctor ]; then
	detect_lazyboards
	run_doctor
	exit $?
fi

if [ "$MODE" = uninstall ]; then
	if [ "$LAZYBOARDS" != no ]; then detect_lazyboards; fi
	run_uninstall
	exit $?
fi

# tmux-defaults mode runs only the managed tmux defaults step: no client is
# needed and nothing here resolves a release ref, so a run from a checkout or the
# installed cenci-installer (a trusted sibling install/lib) makes no network call.
# A lone downloaded install.sh, like a piped run, first resolves and verifies the
# latest release's installer (the re-exec above) and then that release's module.
# final_summary is skipped on purpose — its step heading and reconciled lines
# belong to the full chain.
if [ "$MODE" = tmux-defaults ]; then
	TMUX_DEFAULTS=yes
	step_tmux_defaults_setup
	exit $((INSTALL_FAILED))
fi

have_supported_client || die "no supported client found. Install Claude Code, Codex, or both, then re-run this script."

# ---------------------------------------------------- resolved install ref ----

# The ref that governs marketplace registration — and, through it, all three
# plugins' content — for the rest of this run. Applies to both dispatch
# branches below (install and update), matching the piped re-exec's own
# default: explicit CENCI_REF/--ref (including "main") wins, otherwise the
# latest release tag is resolved. Malformed, unavailable, or unresolvable
# refs are fatal here — never fall through to an unverified default-branch
# checkout (#625).
RESOLVED_REF="$(resolve_install_ref)" || die "could not resolve the latest cenci release tag to install from (offline, or no release has been published yet) — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
validate_ref_format "$RESOLVED_REF" || die "invalid ref '${RESOLVED_REF}' — refs may only contain letters, digits, '.', '_', '/', and '-' — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"
ref_available "$RESOLVED_REF" || die "ref '${RESOLVED_REF}' is not available (no published marketplace manifest was found at that ref) — retry, or set CENCI_REF=main (or pass --ref main) to install from main instead"

# ------------------------------------------------ update-mode bootstrap ----

# `cenci update` normally executes install.sh out of the installed
# marketplace checkout — the very artifact it is supposed to be updating
# (#700). On any install pinned before #678, that on-disk install.sh's own
# step_marketplace cannot move the pin (the managed checkout is a detached
# HEAD at a release tag, so a fetch/pull moves nothing), so the update is a
# permanent, silently-successful no-op. Mirror the piped path's fail-closed
# download→verify→re-exec via exec_pinned_installer so update mode always
# runs the *target* release's installer instead of trusting whatever happens
# to be on disk.
#
# Gated so this never fires outside the one case it exists for:
#   - only in update mode;
#   - only when CENCI_REF is still unset (env and --ref) — an explicit ref
#     (including "main") already pins this run and must never be silently
#     overridden (AC3);
#   - only when this script itself resolves inside a managed marketplace
#     checkout (managed_checkout_dir, mirroring the cenci wrapper's own
#     managed-vs-dev discrimination) — a dev run from a git source checkout
#     must never have its installer silently replaced by a released one
#     (AC4).
#
# Skipped (no download, no re-exec) when the checkout can already be proven
# current: its own `git describe --tags --exact-match HEAD` equals
# RESOLVED_REF (AC9). When that currency can't be proven at all (not a git
# repo, or describe fails — a corrupted or unusually shallow checkout), the
# bootstrap fires anyway: refreshing when unsure is safer than trusting
# unprovable local state, matching the fail-closed convention already used
# for cosign verification elsewhere in this file.
#
# exec_pinned_installer sets CENCI_REF="$RESOLVED_REF" on its re-exec, which
# is the loop guard: the child sees CENCI_REF already set and skips this
# block outright, so at most one re-exec ever happens per trigger (AC2). Its
# cosign-missing / verification-failure paths die() and never fall back to
# running the stale local installer — silently falling back would just
# reinstate this exact bug (AC5, AC6).
if [ "$MODE" = update ] && [ -z "$CENCI_REF" ]; then
	if update_checkout_dir="$(managed_checkout_dir "${BASH_SOURCE[0]:-$0}")"; then
		update_current_ref=""
		if ! update_current_ref="$(git -C "$update_checkout_dir" describe --tags --exact-match HEAD 2>/dev/null)" || [ "$update_current_ref" != "$RESOLVED_REF" ]; then
			exec_pinned_installer "$RESOLVED_REF"
		fi
	fi
fi

# Past every re-exec site: the loop-guard marker has done its job, so it must
# not leak into the nested commands this run starts (another installer run, a
# client CLI that re-invokes one).
unset CENCI_PINNED_CHILD

if [ "$MODE" = install ]; then
	if [ "$LAZYBOARDS" != no ]; then detect_lazyboards; fi
	if [ "$TUI" -eq 1 ]; then
		step "Checking your setup"
		check_install
		review_install
		say ""
		install_heading Install
		check_legacy_board_config
	else
		run_doctor || exit 1
	fi
elif [ "$TUI" -eq 1 ]; then
	say ""
	install_heading Update
fi
if [ "$TUI" -eq 1 ]; then say ""; fi

preflight_codex_hooks
step_marketplace
step_reconcile_plugins
step_cli_setup
step_host_setup
step_sandbox_setup
step_cenci_watch_setup
step_tmux_defaults_setup
if [ "$MODE" = update ]; then
	step_sandbox_refresh_plugins
	step_sandbox_update_agents
fi
step_lazyboards_setup
if [ "$MODE" = install ] && [ "$TUI" -eq 0 ]; then step_cenci_notes; fi
final_summary
exit $((INSTALL_FAILED))
