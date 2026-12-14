# shellcheck shell=sh
# Shared cenci bootstrap logic sourced by watch/plugin/codex/bootstrap.sh,
# watch/plugin/hooks/bootstrap.sh and watch/plugin/opencode/bootstrap.sh.
#
# Runs detached from the SessionStart hook, so it MUST never block the agent
# and MUST never exit non-zero: every failure path logs one line and exits 0.
# When the release artifact matching the plugin version is missing from
# bin/, it is downloaded (with sha256 verification) from the GitHub release.
# The binary is then symlinked onto $PATH, but only when that link is missing
# or broken, or when this plugin's binary is the same version or newer than the
# one the link already points at (#1600): an older plugin never downgrades it.
# The daemon is finally started if it isn't already (the daemon's own
# already-running guard makes a redundant start a harmless no-op).
#
# Callers must set, before sourcing this file:
#   ROOT                  - resolved plugin root directory
#   PLUGIN_MANIFEST_REL   - path to plugin.json relative to ROOT
#   PATH_AUDIENCE         - tail clause of the "add to PATH" log hint (e.g.
#                            "Codex hooks can find it")
#   BIN_DIR               - optional runtime binary directory; an explicitly
#                           empty value is a resolution failure, never ROOT/bin

LOG="${TMPDIR:-/tmp}/cenci-bootstrap.log"
BIN_DIR="${BIN_DIR-$ROOT/bin}"
BIN="$BIN_DIR/cenci"
MARKER="$BIN_DIR/.cenci-version"
PLUGIN_JSON="$ROOT/$PLUGIN_MANIFEST_REL"

# shellcheck source-path=SCRIPTDIR
# shellcheck source=./resolve-bin.sh
. "$(dirname "$0")/../lib/resolve-bin.sh"
log() {
	printf '%s cenci-bootstrap: %s\n' \
		"$(date '+%Y-%m-%dT%H:%M:%S' 2>/dev/null || echo '-')" "$1" >>"$LOG" 2>/dev/null || true
}

# Fail open (#1239): diagnostics are best-effort, so a missing hook-health.sh
# (a partial plugin update) must never abort bootstrap. dash exits on a failed
# `.`, so test readability first and fall back to a no-op recorder that says so
# once in the log.
_hh_lib="$(dirname "$0")/../lib/hook-health.sh"
if [ -r "$_hh_lib" ]; then
	# shellcheck source-path=SCRIPTDIR
	# shellcheck source=./hook-health.sh
	. "$_hh_lib"
else
	cenci_hook_health_record() { :; }
	log "hook-health.sh missing; diagnostics disabled"
fi

# The hook-health client is derived from the manifest dir the caller already
# supplies (#1239): .codex-plugin/... is codex, .claude-plugin/... is claude.
# Anything else records nothing.
case "$PLUGIN_MANIFEST_REL" in
.codex-plugin/*) HOOK_HEALTH_CLIENT=codex ;;
.claude-plugin/*) HOOK_HEALTH_CLIENT=claude ;;
*) HOOK_HEALTH_CLIENT="" ;;
esac

if [ -z "$BIN_DIR" ]; then
	log "could not resolve a safe runtime binary directory"
	[ -z "$HOOK_HEALTH_CLIENT" ] || cenci_hook_health_record bootstrap-failure "$HOOK_HEALTH_CLIENT"
	exit 0
fi

# start_daemon launches the daemon detached. The already-running guard in the
# binary makes this a no-op when a daemon already owns the socket. Inside a
# cenci sandbox container (CENCI_SANDBOX=1), a container-local daemon controls
# nothing on the host and would only mask real wiring failures (#195, #202),
# so this is skipped regardless of mount status.
start_daemon() {
	[ -x "$BIN" ] || return 0
	if [ "${CENCI_SANDBOX:-}" = "1" ]; then
		log "CENCI_SANDBOX=1; not starting a local daemon"
		return 0
	fi
	nohup "$BIN" daemon >/dev/null 2>&1 &
}

# download fetches $1 into $2 using curl, falling back to wget. Returns non-zero
# when the fetch fails or neither tool is available.
download() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -qO "$2" "$1"
	else
		log "neither curl nor wget available"
		return 1
	fi
}

# download_binary downloads, verifies, and installs the release artifact.
# Returns non-zero (after logging) on any failure so install_binary can fall
# back to adopt_fallback_binary.
download_binary() {
	VERSION=$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$PLUGIN_JSON" 2>/dev/null | head -n1)
	if [ -z "$VERSION" ]; then
		log "could not read version from $PLUGIN_JSON"
		return 1
	fi

	# Already installed and up to date — nothing to download.
	if [ -x "$BIN" ] && [ -f "$MARKER" ] && [ "$(cat "$MARKER" 2>/dev/null)" = "$VERSION" ]; then
		return 0
	fi

	os=$(uname -s 2>/dev/null)
	arch=$(uname -m 2>/dev/null)
	case "$os" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*)
		log "unsupported OS '$os'; install the cenci binary manually"
		return 1
		;;
	esac
	case "$arch" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*)
		log "unsupported arch '$arch'; install the cenci binary manually"
		return 1
		;;
	esac

	base="https://github.com/matteobortolazzo/cenci/releases/download/watch/v${VERSION}"
	tarball="cenci_${VERSION}_${os}_${arch}.tar.gz"

	tmp=$(mktemp -d 2>/dev/null) || {
		log "mktemp failed"
		return 1
	}

	if ! download "$base/$tarball" "$tmp/$tarball"; then
		log "download failed (no release yet or no network): $base/$tarball"
		rm -rf "$tmp"
		return 1
	fi
	if ! download "$base/checksums.txt" "$tmp/checksums.txt"; then
		log "checksums download failed: $base/checksums.txt"
		rm -rf "$tmp"
		return 1
	fi

	expected=$(awk -v f="$tarball" '$2 == f {print $1}' "$tmp/checksums.txt" 2>/dev/null | head -n1)
	if command -v sha256sum >/dev/null 2>&1; then
		actual=$(sha256sum "$tmp/$tarball" 2>/dev/null | awk '{print $1}')
	elif command -v shasum >/dev/null 2>&1; then
		actual=$(shasum -a 256 "$tmp/$tarball" 2>/dev/null | awk '{print $1}')
	else
		log "no sha256 tool (sha256sum/shasum) available"
		rm -rf "$tmp"
		return 1
	fi
	if [ -z "$expected" ] || [ "$expected" != "$actual" ]; then
		log "checksum mismatch for $tarball (expected='$expected' actual='$actual')"
		rm -rf "$tmp"
		return 1
	fi

	if ! tar -xzf "$tmp/$tarball" -C "$tmp" 2>/dev/null; then
		log "extract failed for $tarball"
		rm -rf "$tmp"
		return 1
	fi
	if [ ! -f "$tmp/cenci" ]; then
		log "binary 'cenci' not found in archive $tarball"
		rm -rf "$tmp"
		return 1
	fi

	mkdir -p "$BIN_DIR" 2>/dev/null || true
	if ! mv "$tmp/cenci" "$BIN" 2>/dev/null && ! cp "$tmp/cenci" "$BIN" 2>/dev/null; then
		log "failed to install binary to $BIN"
		rm -rf "$tmp"
		return 1
	fi
	chmod +x "$BIN" 2>/dev/null || true
	printf '%s\n' "$VERSION" >"$MARKER" 2>/dev/null || true
	rm -rf "$tmp"
	log "installed cenci $VERSION ($os/$arch)"
	return 0
}

# adopt_fallback_binary copies a working cenci binary found via
# resolve_cenci_bin() (see lib/resolve-bin.sh) into place when the real
# download failed, so a hook event on this session still has a usable
# binary. The adopted marker value ("fallback:<source-path>") can never
# equal a real $VERSION string, so download_binary()'s own
# already-installed short-circuit above cannot latch onto it — a correct
# release supersedes the fallback automatically on the next session.
# Returns non-zero (after logging) when no candidate resolves.
adopt_fallback_binary() {
	# A healthy fallback (or a real install that raced ahead of us) is
	# already in place — never re-copy or re-probe on later sessions.
	[ -x "$BIN" ] && return 0

	# Older Codex releases provisioned inside ROOT. During an offline upgrade,
	# copy that working binary out without changing the reviewed plugin tree.
	if [ "$HOOK_HEALTH_CLIENT" = codex ] && [ -x "$ROOT/bin/cenci" ] &&
		"$ROOT/bin/cenci" --version >/dev/null 2>&1; then
		candidate="$ROOT/bin/cenci"
	else
		candidate=$(resolve_cenci_bin) || return 1
	fi
	[ -n "$candidate" ] || return 1

	mkdir -p "$BIN_DIR" 2>/dev/null || true
	if ! cp "$candidate" "$BIN" 2>/dev/null; then
		log "failed to adopt fallback cenci from $candidate"
		return 1
	fi
	chmod +x "$BIN" 2>/dev/null || true
	printf 'fallback:%s\n' "$candidate" >"$MARKER" 2>/dev/null || true
	log "adopted fallback cenci from $candidate (no release artifact for ${VERSION:-unknown})"
	return 0
}

# install_binary wraps download_binary with a fallback-adoption attempt: if
# the real download fails for any reason, try to adopt a working cenci
# binary found elsewhere (see resolve-bin.sh) before giving up. Adoption is
# only ever attempted AFTER download_binary's own attempt fails, never
# before — adopting first would pay a copy cost on every healthy plugin
# version bump. Never blocks, never exits non-zero.
install_binary() {
	if download_binary; then
		return 0
	fi
	if adopt_fallback_binary; then
		return 0
	fi
	log "no cenci binary available: download failed and no fallback found"
	return 1
}

# _cenci_semver_num succeeds when $1 is a semver numeric identifier: digits
# only, no leading zero, and at most 18 digits so shell arithmetic never
# overflows. The link lock's owner record fields use the same shape.
_cenci_semver_num() (
	case "$1" in
	'' | *[!0-9]* | 0?*) return 1 ;;
	esac
	[ "${#1}" -le 18 ]
)

# _cenci_semver_norm <version> prints the version without its build metadata
# and fails when it is not MAJOR.MINOR.PATCH[-prerelease][+build] (semver 2.0:
# numeric fields and numeric pre-release identifiers carry no leading zero, a
# leading "v" or any other shape is unparseable).
_cenci_semver_norm() (
	_n_v="$1"
	case "$_n_v" in
	*+*)
		_n_build="${_n_v#*+}"
		_n_v="${_n_v%%+*}"
		case "$_n_build" in
		'' | *[!A-Za-z0-9.-]* | .* | *. | *..*) return 1 ;;
		esac
		;;
	esac
	_n_pre=""
	case "$_n_v" in
	*-*)
		_n_pre="${_n_v#*-}"
		_n_v="${_n_v%%-*}"
		case "$_n_pre" in
		'' | *[!A-Za-z0-9.-]* | .* | *. | *..*) return 1 ;;
		esac
		;;
	esac
	case "$_n_v" in
	*.*.*.*) return 1 ;;
	*.*.*) ;;
	*) return 1 ;;
	esac
	_n_mid="${_n_v#*.}"
	_cenci_semver_num "${_n_v%%.*}" || return 1
	_cenci_semver_num "${_n_mid%%.*}" || return 1
	_cenci_semver_num "${_n_mid#*.}" || return 1
	_n_rest="$_n_pre"
	while [ -n "$_n_rest" ]; do
		case "$_n_rest" in
		*.*)
			_n_id="${_n_rest%%.*}"
			_n_rest="${_n_rest#*.}"
			;;
		*)
			_n_id="$_n_rest"
			_n_rest=""
			;;
		esac
		case "$_n_id" in
		*[!0-9]*) ;;
		*) _cenci_semver_num "$_n_id" || return 1 ;;
		esac
	done
	if [ -n "$_n_pre" ]; then
		printf '%s-%s\n' "$_n_v" "$_n_pre"
	else
		printf '%s\n' "$_n_v"
	fi
)

# _cenci_semver_ge <a> <b> succeeds when version a ranks at or above version b
# under semver 2.0 ordering (build metadata ignored) and fails when it ranks
# below or when either one is unparseable. A release ranks above its
# pre-releases, numeric pre-release identifiers rank below alphanumeric ones,
# and with an equal shared prefix the shorter identifier list ranks lower.
_cenci_semver_ge() (
	_g_a=$(_cenci_semver_norm "$1") || return 1
	_g_b=$(_cenci_semver_norm "$2") || return 1
	_g_ac="${_g_a%%-*}"
	_g_bc="${_g_b%%-*}"
	_g_ap=""
	_g_bp=""
	case "$_g_a" in *-*) _g_ap="${_g_a#*-}" ;; esac
	case "$_g_b" in *-*) _g_bp="${_g_b#*-}" ;; esac
	_g_i=0
	while [ "$_g_i" -lt 3 ]; do
		_g_x="${_g_ac%%.*}"
		_g_y="${_g_bc%%.*}"
		if [ "$_g_x" -gt "$_g_y" ]; then
			return 0
		fi
		if [ "$_g_x" -lt "$_g_y" ]; then
			return 1
		fi
		_g_ac="${_g_ac#*.}"
		_g_bc="${_g_bc#*.}"
		_g_i=$((_g_i + 1))
	done
	[ -n "$_g_ap" ] || return 0
	[ -n "$_g_bp" ] || return 1
	while :; do
		_g_x="${_g_ap%%.*}"
		_g_y="${_g_bp%%.*}"
		if [ "$_g_x" != "$_g_y" ]; then
			case "$_g_x" in *[!0-9]*) _g_xn=0 ;; *) _g_xn=1 ;; esac
			case "$_g_y" in *[!0-9]*) _g_yn=0 ;; *) _g_yn=1 ;; esac
			if [ "$_g_xn$_g_yn" = 11 ]; then
				[ "$_g_x" -gt "$_g_y" ]
				return
			fi
			if [ "$_g_xn" = 1 ]; then
				return 1
			fi
			if [ "$_g_yn" = 1 ]; then
				return 0
			fi
			# POSIX [ has no string ordering; the x prefix keeps expr from
			# reading an identifier as a number or a keyword.
			[ "$(LC_ALL=C expr "x$_g_x" \> "x$_g_y")" = 1 ]
			return
		fi
		case "$_g_ap" in *.*) _g_ap="${_g_ap#*.}" ;; *) _g_ap="" ;; esac
		case "$_g_bp" in *.*) _g_bp="${_g_bp#*.}" ;; *) _g_bp="" ;; esac
		if [ -z "$_g_ap" ]; then
			[ -z "$_g_bp" ]
			return
		fi
		[ -n "$_g_bp" ] || return 0
	done
)

# _cenci_bin_version <binary> prints the version of a cenci binary: the
# .cenci-version marker beside it when it holds a valid semver, else the
# `<binary> --version` output without its "cenci " prefix. When neither is
# parseable it prints the first line of that output (control and other odd
# characters dropped, at most 64 characters, "unknown" when empty) and fails.
# --version only runs for a binary with no semver marker, and `cenci
# --version` does no I/O, so a hung binary is not a practical risk.
_cenci_bin_version() (
	_bv_m=""
	if [ -r "${1%/*}/.cenci-version" ]; then
		IFS= read -r _bv_m <"${1%/*}/.cenci-version" || true
	fi
	if _cenci_semver_norm "$_bv_m" >/dev/null; then
		printf '%s\n' "$_bv_m"
		return 0
	fi
	_bv_v=$("$1" --version 2>/dev/null </dev/null | head -n1)
	_bv_v="${_bv_v#cenci }"
	if _cenci_semver_norm "$_bv_v" >/dev/null; then
		printf '%s\n' "$_bv_v"
		return 0
	fi
	_bv_v=$(printf '%s' "$_bv_v" | tr -cd 'A-Za-z0-9._+:/ -' | cut -c1-64)
	printf '%s\n' "${_bv_v:-unknown}"
	return 1
)

# _cenci_lock_owner reads the owner record of the lock in $_lk_dir into
# _lk_opid and _lk_ots; both are empty when there is no record.
_cenci_lock_owner() {
	_lk_opid=""
	_lk_ots=""
	if [ -r "$_lk_dir/owner" ]; then
		IFS=' ' read -r _lk_opid _lk_ots _ <"$_lk_dir/owner" || true
	fi
}

# uutils 0.10.0 can report success to concurrent mkdir callers (#1878).
# Claim the record with noclobber in a subshell so $$ still names the
# bootstrap and the option stays local. Return 0 for ownership, 1 for
# contention and 2 for an I/O failure.
_cenci_claim_link_owner() (
	set -C
	if { printf '%s %s\n' "$$" "$_lk_now" || return 2; } >"$_lk_dir/owner"; then
		return 0
	fi

	# Only a failed open reaches here. A peer may have already released
	# the directory by the time our successful mkdir returns.
	if [ -f "$_lk_dir/owner" ] || [ ! -d "$_lk_dir" ]; then
		return 1
	fi
	return 2
)

# _cenci_link_lock takes the per-user link lock <S>/cenci/link.lock and sets
# _lk_dir to it. S is the hook-health state root ($XDG_STATE_HOME when
# absolute, else $HOME/.local/state). Only the bootstrap that exclusively
# creates the "<pid> <epoch>" owner file may relink.
# Waits about 5 s, polling every 0.1 s. A lock is stale when
# its owner pid is dead, its record is over 30 s old or more than 5 s in the
# future. A peer's live lock has no owner record between its mkdir and its
# owner write, so a lock with no valid owner record is stale only on the final
# attempt, and only when this waiter never read a valid record during the wait
# (_lk_seen): a lock whose record was seen and then vanished is not taken over.
# A stale lock is reclaimed with one rename-then-remove after the record is
# re-read unchanged, and the reclaim is logged. A failed owner write removes
# the lock with rmdir, so a directory that holds a peer's record survives. A
# partly written owner file survives the rmdir too, so the next waiter reclaims
# that owner-less lock on its final attempt.
# Fails when the state root is unsafe (the same test as hook-health.sh's
# _hh_safe_dir, inlined because that file may be missing) or the lock is not
# obtained in time.
# Not a full serialization: for waiters that never saw an owner record, with a
# leftover owner-less link.lock, two waiters whose final attempts land within
# the same instant can both take over, and the older version can link last.
# Two waiters reclaiming one dead-owner lock at once is a known gap as well.
_cenci_link_lock() {
	case "${XDG_STATE_HOME:-}" in
	/*) _lk_s="$XDG_STATE_HOME" ;;
	*)
		case "${HOME:-}" in
		/*) _lk_s="$HOME/.local/state" ;;
		*) return 1 ;;
		esac
		;;
	esac
	_lk_root="$_lk_s/cenci"
	mkdir -p "$_lk_s" 2>/dev/null || return 1
	mkdir -m 700 "$_lk_root" 2>/dev/null || true
	[ ! -L "$_lk_root" ] || return 1
	[ -d "$_lk_root" ] || return 1
	_lk_uid=$(id -u 2>/dev/null) || return 1
	[ -n "$_lk_uid" ] || return 1
	_lk_ok=$(find "$_lk_root" -prune -user "$_lk_uid" ! -perm -020 ! -perm -002 -print 2>/dev/null) || return 1
	[ -n "$_lk_ok" ] || return 1
	_lk_dir="$_lk_root/link.lock"
	_lk_end=""
	_lk_rn=0
	_lk_seen=0
	while :; do
		_lk_now=$(date +%s 2>/dev/null) || return 1
		case "$_lk_now" in
		'' | *[!0-9]*) return 1 ;;
		esac
		[ -n "$_lk_end" ] || _lk_end=$((_lk_now + 5))
		if mkdir "$_lk_dir" 2>/dev/null; then
			_cenci_claim_link_owner 2>/dev/null
			case $? in
			0) return 0 ;;
			1) ;; # A peer won. Join the normal wait below.
			*)
				rmdir "$_lk_dir" 2>/dev/null || true
				return 1
				;;
			esac
		fi
		_lk_last=0
		[ "$_lk_now" -lt "$_lk_end" ] || _lk_last=1
		_cenci_lock_owner
		_lk_pid="$_lk_opid"
		_lk_ts="$_lk_ots"
		_lk_stale=0
		if _cenci_semver_num "$_lk_pid" && [ "$_lk_pid" -gt 0 ] && _cenci_semver_num "$_lk_ts"; then
			_lk_seen=1
			if ! kill -0 "$_lk_pid" 2>/dev/null ||
				[ $((_lk_now - _lk_ts)) -gt 30 ] ||
				[ "$_lk_ts" -gt $((_lk_now + 5)) ]; then
				_lk_stale=1
			fi
		elif [ "$_lk_last" = 1 ] && [ "$_lk_seen" = 0 ]; then
			_lk_stale=1
		fi
		if [ "$_lk_stale" = 1 ] && [ "$_lk_rn" -lt 3 ]; then
			_lk_rn=$((_lk_rn + 1))
			_cenci_lock_owner
			if [ "$_lk_opid" = "$_lk_pid" ] && [ "$_lk_ots" = "$_lk_ts" ] &&
				mv "$_lk_dir" "$_lk_dir.stale.$$" 2>/dev/null; then
				rm -rf "$_lk_dir.stale.$$"
				log "reclaimed a stale link lock"
			fi
			continue
		fi
		[ "$_lk_last" = 0 ] || return 1
		sleep 0.1 2>/dev/null || sleep 1
	done
}

# _cenci_link_unlock releases the lock _cenci_link_lock took, only while its
# owner record still names this process.
_cenci_link_unlock() {
	_cenci_lock_owner
	if [ "$_lk_opid" = "$$" ]; then
		rm -rf "$_lk_dir"
	fi
	return 0
}

# _cenci_relink is install_on_path's critical section, run under the link
# lock: it re-points $dest at $BIN only when $dest is missing or broken (a
# dangling link, a link to a directory or to a non-executable) or when $BIN's
# version is the same as or newer than the one $dest works with, and logs one
# line for every outcome. An unparseable version on either side keeps a
# working link. Always returns 0.
_cenci_relink() {
	if [ -e "$dest" ] && [ ! -L "$dest" ]; then
		log "$dest exists and is not a symlink; left untouched"
		return 0
	fi
	if [ -L "$dest" ] && [ -f "$dest" ] && [ -x "$dest" ]; then
		_rl_target=$(readlink "$dest" 2>/dev/null) || _rl_target="$dest"
		case "$_rl_target" in
		/*) ;;
		*) _rl_target="$dir/$_rl_target" ;;
		esac
		_rl_bad=0
		_rl_cur=$(_cenci_bin_version "$_rl_target") || _rl_bad=1
		_rl_cand=$(_cenci_bin_version "$BIN") || _rl_bad=1
		if [ "$_rl_bad" = 1 ]; then
			log "kept cenci at $dest: unparseable version (current '$_rl_cur', this plugin '$_rl_cand')"
			return 0
		fi
		if ! _cenci_semver_ge "$_rl_cand" "$_rl_cur"; then
			log "kept cenci $_rl_cur at $dest; this plugin is $_rl_cand"
			return 0
		fi
	fi
	if ! ln -sfn "$BIN" "$dest" 2>/dev/null; then
		log "could not link cenci at $dest"
		return 0
	fi
	case ":$PATH:" in
	*":$dir:"*) log "linked cenci at $dest" ;;
	*) log "linked cenci at $dest; add \"$dir\" to your PATH so $PATH_AUDIENCE" ;;
	esac
	return 0
}

# install_on_path maintains one predictable launcher at ~/.local/bin/cenci.
# The link is re-pointed at this plugin's binary only when it is missing or
# broken, or when that binary is the same version or newer than the one the
# link works with (#1600): the last SessionStart no longer wins, so an older
# plugin never downgrades it. Regular files and directories are never
# overwritten. A per-user lock serializes concurrent bootstraps so the final
# link is the newest; when it cannot be taken in time the link is left alone.
# The lock is not a full serialization (see _cenci_link_lock): for waiters that
# never saw an owner record, with a leftover owner-less link.lock, two waiters
# whose final attempts land within the same instant can both take over, and the
# older version can link last.
# The operation is idempotent and non-fatal. Uses $PATH_AUDIENCE (set by the
# caller) as the tail clause of the log hint when the resolved bin dir isn't
# already on $PATH.
install_on_path() {
	[ -x "$BIN" ] || return 0
	dir="$HOME/.local/bin"
	dest="$dir/cenci"
	mkdir -p "$dir" 2>/dev/null || true
	if [ -e "$dest" ] && [ ! -L "$dest" ]; then
		log "$dest exists and is not a symlink; left untouched"
		return 0
	fi
	if ! _cenci_link_lock; then
		log "could not acquire link lock; left $dest unchanged"
		return 0
	fi
	_cenci_relink
	_cenci_link_unlock
	return 0
}

# Only a terminal install_binary failure (no download and no fallback) leaves
# a hook-health record: intermediate download failures that end in a fallback
# adoption, and a failed PATH link, still leave a working binary and only log.
if ! install_binary; then
	[ -z "$HOOK_HEALTH_CLIENT" ] || cenci_hook_health_record bootstrap-failure "$HOOK_HEALTH_CLIENT"
fi
install_on_path || true
start_daemon
exit 0
