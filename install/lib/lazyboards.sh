# shellcheck shell=bash
# shellcheck disable=SC2034 # INSTALL_FAILED is read by install.sh, not here
# cenci installer library module: the optional lazyboards board-orchestration layer: detection, install and refresh (#1978).
#
# Never run directly. install.sh loads this file once, after argument parsing
# and the immutable-release pin, from the same ref the installer itself runs
# from (load_install_libs in install.sh): a trusted sibling checkout, a
# cosign-verified release asset (install-lib-lazyboards.sh), or, for an explicit
# non-release ref, the raw file. docs/release-hygiene.md section 8 records the
# delivery model and its trust limits.
#
# The functions below are a byte-identical move out of install.sh. They define
# functions only: no top-level assignment and no `declare`, because the module
# is sourced inside load_install_libs, where a top-level `declare` would be
# function-local. The globals they read (LAZYBOARDS, LAZYBOARDS_REPO, BOARD_SOURCE, BOARD_BIN) are initialised in
# install.sh above the loader call, and nothing here runs before that call.
#
# A script and its modules share one verified ref (a pinned child fetches its
# own tag's copy, a sibling checkout holds both). Version skew exists only
# across an `update` re-exec between two releases, so keep changes to this file
# additive for one release.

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
