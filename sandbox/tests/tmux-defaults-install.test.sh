#!/usr/bin/env bash
# End-to-end regressions for the installer's tmux-defaults step (#645): the
# managed, sha256-headed copy of watch/plugin/tmux/tmux.conf at
# ${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf — install, skip, prompt,
# update refresh, uninstall, doctor, XDG, hash-tool and missing-asset failures,
# and the repo-wide "never source-file'd" grep invariants.
#
# Real install.sh under a mock PATH and a fake HOME (modelled on
# lazyboards-install.test.sh); the interactive prompt runs through a real PTY
# (script -qec, modelled on install-update.test.sh). The real-tmux isolation
# half of #645 lives in tmux-defaults-isolation.test.sh.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/mock-bin.sh
source "${ROOT}/sandbox/tests/lib/mock-bin.sh"
WORK="$(mktemp -d)" || { echo "FAIL: could not create a temp dir" >&2; exit 1; }
[[ -n "${WORK}" && -d "${WORK}" ]] || { echo "FAIL: temp dir missing" >&2; exit 1; }
trap 'rm -rf "${WORK}"' EXIT

ASSET="${ROOT}/watch/plugin/tmux/tmux.conf"
HEADER_PREFIX='# cenci-managed tmux defaults — sha256='
[[ -f "${ASSET}" ]] || { echo "FAIL: shipped asset missing: ${ASSET}" >&2; exit 1; }

# Per-case knobs, consumed (and reset) by run_installer / run_installer_pty.
CASE_ASSET=checkout # checkout | cache | empty | none — where find_plugin_path can see the asset (empty: present but zero bytes)
CASE_NO_SHA=0       # 1: neither sha256sum nor shasum on the mock PATH
CASE_SHASUM_ONLY=0  # 1: only a shasum wrapper on the mock PATH
CASE_XDG=""         # non-empty: exported as XDG_CONFIG_HOME
CASE_CORRUPT_CAT=0  # 1: a mock cat that makes the asset's body drift after it was hashed
CASE_NO_WATCH=0     # 1: the mock claude never lists cenci-watch, so the installer prunes it from SELECTED
CASE_LOG_CALLS=0    # 1: claude/codex/git/docker/podman/curl are logging fakes appending to ${CASE_CALLS}
CASE_NO_CLIENT=0    # 1: neither claude nor codex is on the mock PATH

sha256_of() {
    local out
    if command -v sha256sum >/dev/null 2>&1; then
        out="$(sha256sum)"
    else
        out="$(shasum -a 256)"
    fi
    printf '%s\n' "${out%% *}"
}

make_common_tools() {
    local bin="$1"
    # sha256sum is deliberately not in this list: the CASE_* knobs below decide
    # whether sha256sum or a shasum wrapper (or neither) is on the mock PATH.
    link_tools "${bin}" bash cat touch uname grep git mkdir dirname basename ln readlink sleep \
        pkill pgrep nohup chmod sed head tail rm rmdir mktemp cp mv tar gzip cut jq
    if [[ "${CASE_NO_SHA}" -eq 0 ]]; then
        if [[ "${CASE_SHASUM_ONLY}" -eq 1 ]]; then
            # A shasum that ignores its "-a 256" and delegates to the real
            # sha256sum, so the shasum fallback is exercised on Linux hosts.
            local real
            real="$(command -v sha256sum)"
            printf '#!/bin/sh\nexec "%s"\n' "${real}" >"${bin}/shasum"
            chmod +x "${bin}/shasum"
        else
            ln -s "$(command -v sha256sum)" "${bin}/sha256sum"
        fi
    fi
    if [[ "${CASE_CORRUPT_CAT}" -eq 1 ]]; then
        # A cat that appends a stray line when it reads the shipped asset, so the
        # body written after the header is not the body that was hashed.
        rm -f "${bin}/cat"
        local real_cat
        real_cat="$(command -v cat)"
        cat >"${bin}/cat" <<EOF
#!/bin/sh
"${real_cat}" "\$@"
case "\${1:-}" in
*/tmux/tmux.conf) printf '# drifted after hashing\n' ;;
esac
EOF
        chmod +x "${bin}/cat"
    fi
    mock_docker "${bin}" no-info
    mock_cosign "${bin}" ok
}

make_claude() {
    local bin="$1"
    cat >"${bin}/claude" <<'EOF'
#!/bin/sh
case "$*" in
  "plugin marketplace list") echo cenci; exit 0 ;;
  "plugin list") printf 'cenci@cenci\ncenci-watch@cenci\ncenci-sandbox@cenci\n'; exit 0 ;;
  "plugin marketplace add "*)
    case "$4" in
      *@*) exit 0 ;;
      *) printf 'error: plugin marketplace add requires owner/repo@ref (#490)\n' >&2; exit 1 ;;
    esac
    ;;
esac
exit 0
EOF
    if [[ "${CASE_NO_WATCH}" -eq 1 ]]; then
        # Drop cenci-watch from the mock's `plugin list` output: the installer's
        # prune_selected_to_installed then removes it from SELECTED, exactly as
        # for a user whose cenci-watch install did not take.
        sed 's/cenci-watch@cenci\\n//' "${bin}/claude" >"${bin}/claude.nowatch"
        mv "${bin}/claude.nowatch" "${bin}/claude"
    fi
    chmod +x "${bin}/claude"
}

make_curl() {
    local bin="$1"
    cat >"${bin}/curl" <<'EOF'
#!/bin/sh
url=
while [ "$#" -gt 0 ]; do
    case "$1" in
    -o | -w) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
    esac
done
case "${url}" in
*/matteobortolazzo/cenci/releases/latest)
    printf 'https://github.com/matteobortolazzo/cenci/releases/tag/watch/v1.0.0'
    ;;
esac
exit 0
EOF
    chmod +x "${bin}/curl"
}

# prepare_checkout provisions the marketplace checkout and plugin cache the
# installer resolves via find_plugin_path. CASE_ASSET decides which branch of
# find_plugin_path can see the shipped tmux asset.
prepare_checkout() {
    local home="$1" checkout root
    checkout="${home}/.claude/plugins/marketplaces/cenci"
    root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
    mkdir -p "${checkout}" "${root}/bin" "${root}/.claude-plugin"
    if [[ -f "${ROOT}/cenci" ]]; then
        cp "${ROOT}/cenci" "${checkout}/cenci"
        chmod +x "${checkout}/cenci"
    fi
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/.claude-plugin/plugin.json"
    printf '#!/bin/sh\nexit 0\n' >"${root}/bin/cenci"
    chmod +x "${root}/bin/cenci"
    case "${CASE_ASSET}" in
    checkout)
        mkdir -p "${checkout}/watch/plugin/tmux"
        cp "${ASSET}" "${checkout}/watch/plugin/tmux/tmux.conf"
        ;;
    cache)
        mkdir -p "${root}/tmux"
        cp "${ASSET}" "${root}/tmux/tmux.conf"
        ;;
    empty)
        mkdir -p "${checkout}/watch/plugin/tmux"
        : >"${checkout}/watch/plugin/tmux/tmux.conf"
        ;;
    none) ;;
    esac
}

# make_logging_fakes <bin> <calls-file> — replaces every tool an installer step
# beyond the tmux defaults would call with a fake that only records its
# invocation, so a test can prove none of them ran.
make_logging_fakes() {
    local bin="$1" calls="$2" tool
    for tool in claude codex git docker podman curl; do
        rm -f "${bin}/${tool}"
        printf '#!/bin/sh\nprintf "%%s %%s\\n" "%s" "$*" >>"%s"\nexit 0\n' "${tool}" "${calls}" >"${bin}/${tool}"
        chmod +x "${bin}/${tool}"
    done
}

# setup_case <name> — fresh mock PATH, fake HOME (kept if pre-seeded), checkout.
setup_case() {
    local name="$1"
    CASE_HOME="${WORK}/${name}/home"
    CASE_BIN="${WORK}/${name}/bin"
    CASE_OUTPUT="${WORK}/${name}/output"
    CASE_ERR="${WORK}/${name}/stderr"
    CASE_CALLS="${WORK}/${name}/calls"
    CASE_CONF="${CASE_HOME}/.config/cenci/tmux.conf"
    rm -rf "${CASE_BIN}"
    mkdir -p "${CASE_HOME}" "${CASE_BIN}"
    : >"${CASE_CALLS}"
    make_common_tools "${CASE_BIN}"
    make_claude "${CASE_BIN}"
    make_curl "${CASE_BIN}"
    prepare_checkout "${CASE_HOME}"
    if [[ "${CASE_LOG_CALLS}" -eq 1 ]]; then
        make_logging_fakes "${CASE_BIN}" "${CASE_CALLS}"
    fi
    if [[ "${CASE_NO_CLIENT}" -eq 1 ]]; then
        rm -f "${CASE_BIN}/claude" "${CASE_BIN}/codex"
    fi
}

reset_case_knobs() {
    CASE_ASSET=checkout
    CASE_NO_SHA=0
    CASE_SHASUM_ONLY=0
    CASE_XDG=""
    CASE_CORRUPT_CAT=0
    CASE_NO_WATCH=0
    CASE_LOG_CALLS=0
    CASE_NO_CLIENT=0
}

# installer_exec <mode-and-flags...> — runs install.sh in the scrubbed env of the
# current case; the caller redirects stdout and stderr.
installer_exec() {
    local -a extra=()
    [[ -z "${CASE_XDG}" ]] || extra=("XDG_CONFIG_HOME=${CASE_XDG}")
    env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}:${CASE_HOME}/.local/bin" \
        ${extra[@]+"${extra[@]}"} \
        bash "${ROOT}/install.sh" "$@"
}

# run_installer <name> <mode-and-flags...> — scrubbed env, captured output.
run_installer() {
    local name="$1"
    shift
    setup_case "${name}"
    set +e
    installer_exec "$@" >"${CASE_OUTPUT}" 2>&1
    CASE_EXIT=$?
    set -e
    reset_case_knobs
}

# run_installer_split <name> <mode-and-flags...> — like run_installer, but
# stdout lands in ${CASE_OUTPUT} and stderr separately in ${CASE_ERR}.
run_installer_split() {
    local name="$1"
    shift
    setup_case "${name}"
    set +e
    installer_exec "$@" >"${CASE_OUTPUT}" 2>"${CASE_ERR}"
    CASE_EXIT=$?
    set -e
    reset_case_knobs
}

# run_installer_pty <name> <feed> <args...> — the same, through a real
# controlling terminal. <feed> is interpreted with printf '%b'.
run_installer_pty() {
    local name="$1" feed="$2"
    shift 2
    setup_case "${name}"
    local wrapper="${WORK}/${name}/pty-wrapper.sh" args
    printf -v args '%q ' "$@"
    cat >"${wrapper}" <<EOF
#!/bin/sh
exec env -i HOME="${CASE_HOME}" TERM=dumb PATH="${CASE_BIN}:${CASE_HOME}/.local/bin" \\
    bash "${ROOT}/install.sh" ${args} --no-host-ccline --no-host-permissions
EOF
    chmod +x "${wrapper}"
    set +e
    printf '%b' "${feed}" | timeout 30 script -qec "${wrapper}" /dev/null >"${CASE_OUTPUT}" 2>&1
    CASE_EXIT=$?
    set -e
    reset_case_knobs
}

expect_exit_ok() {
    if [[ "${CASE_EXIT}" -ne 0 ]]; then
        echo "FAIL: installer exited ${CASE_EXIT}, expected 0; output:" >&2
        sed -n '1,200p' "${CASE_OUTPUT}" >&2
        exit 1
    fi
}

expect_exit_fail() {
    if [[ "${CASE_EXIT}" -eq 0 ]]; then
        echo "FAIL: installer exited 0, expected a non-zero exit; output:" >&2
        sed -n '1,200p' "${CASE_OUTPUT}" >&2
        exit 1
    fi
}

# write_managed <path> <body> — a copy the installer considers managed: valid
# header over <body> (hash of every byte after the first line).
write_managed() {
    local dest="$1" body="$2" hash
    mkdir -p "$(dirname "${dest}")"
    hash="$(printf '%s' "${body}" | sha256_of)"
    {
        printf '%s%s\n' "${HEADER_PREFIX}" "${hash}"
        printf '%s' "${body}"
    } >"${dest}"
}

assert_contains() {
    local file="$1" needle="$2"
    if ! grep -Fq -- "${needle}" "${file}"; then
        echo "FAIL: expected '${needle}' in ${file}" >&2
        sed -n '1,200p' "${file}" >&2
        exit 1
    fi
}

assert_not_contains() {
    local file="$1" needle="$2"
    if grep -Fq -- "${needle}" "${file}"; then
        echo "FAIL: did not expect '${needle}' in ${file}" >&2
        sed -n '1,200p' "${file}" >&2
        exit 1
    fi
}

assert_same() {
    local want="$1" got="$2" what="$3"
    if ! cmp -s "${want}" "${got}"; then
        echo "FAIL: ${what}: ${got} differs from ${want}" >&2
        exit 1
    fi
}

assert_managed_current() {
    local file="$1" first hash body_hash
    if [[ ! -f "${file}" ]]; then
        echo "FAIL: expected a managed copy at ${file}; last installer output:" >&2
        sed -n '1,200p' "${CASE_OUTPUT}" >&2
        exit 1
    fi
    IFS= read -r first <"${file}"
    if [[ "${first}" != "${HEADER_PREFIX}"* ]] || ! [[ "${first#"${HEADER_PREFIX}"}" =~ ^[0-9a-f]{64}$ ]]; then
        echo "FAIL: ${file}: first line is not a managed header: ${first}" >&2
        exit 1
    fi
    hash="${first#"${HEADER_PREFIX}"}"
    body_hash="$(tail -n +2 "${file}" | sha256_of)"
    if [[ "${hash}" != "${body_hash}" ]]; then
        echo "FAIL: ${file}: header hash ${hash} != body hash ${body_hash}" >&2
        exit 1
    fi
    tail -n +2 "${file}" >"${WORK}/body-compare"
    assert_same "${ASSET}" "${WORK}/body-compare" "installed body vs shipped asset"
}

# keep_copy <file> <name> — snapshot a file's bytes for a later byte-for-byte check.
keep_copy() { cp -P "$1" "${WORK}/snap-$2"; }

echo "tmux-defaults-install.test.sh"

echo "case: fresh non-interactive --tmux-defaults install writes a managed copy whose header hash matches its body (AC1)"
run_installer fresh --yes --no-build --tmux-defaults
expect_exit_ok
[[ -f "${CASE_CONF}" && ! -L "${CASE_CONF}" ]]
assert_managed_current "${CASE_CONF}"
first_line="$(head -n 1 "${CASE_CONF}")"
[[ "${first_line}" =~ ^'# cenci-managed tmux defaults — sha256='[0-9a-f]{64}$ ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults"
# The final summary names the start command when the copy is installed.
assert_contains "${CASE_OUTPUT}" "tmux -L cenci -f \"${CASE_CONF}\" new-session -A -s cenci"
# The installer leaves no staging temp file behind in the config dir.
[[ "$(find "${CASE_HOME}/.config/cenci" -type f | wc -l)" -eq 1 ]]

echo "case: the install never touches ~/.tmux.conf or ~/.config/tmux/tmux.conf (AC2, present and absent)"
name=personal-present
mkdir -p "${WORK}/${name}/home/.config/tmux"
printf 'set -g status-style bg=red\n' >"${WORK}/${name}/home/.tmux.conf"
printf 'set -g mouse off\n' >"${WORK}/${name}/home/.config/tmux/tmux.conf"
keep_copy "${WORK}/${name}/home/.tmux.conf" dot-tmux-conf
keep_copy "${WORK}/${name}/home/.config/tmux/tmux.conf" xdg-tmux-conf
run_installer "${name}" --yes --no-build --tmux-defaults
expect_exit_ok
[[ -f "${CASE_CONF}" ]]
assert_same "${WORK}/snap-dot-tmux-conf" "${CASE_HOME}/.tmux.conf" "dot tmux.conf after install"
assert_same "${WORK}/snap-xdg-tmux-conf" "${CASE_HOME}/.config/tmux/tmux.conf" "XDG tmux.conf after install"
run_installer personal-absent --yes --no-build --tmux-defaults
expect_exit_ok
[[ ! -e "${CASE_HOME}/.tmux.conf" && ! -e "${CASE_HOME}/.config/tmux/tmux.conf" && ! -e "${CASE_HOME}/.config/tmux" ]]

echo "case: --no-tmux-defaults leaves no copy; a non-interactive install with neither flag writes one (AC9)"
run_installer opt-out --yes --no-build --no-tmux-defaults
expect_exit_ok
[[ ! -e "${CASE_CONF}" ]]
assert_not_contains "${CASE_OUTPUT}" "tmux -L cenci"
run_installer default-yes --yes --no-build
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: the last flag wins — --tmux-defaults --no-tmux-defaults skips, --no-tmux-defaults --tmux-defaults installs"
run_installer last-no --yes --no-build --tmux-defaults --no-tmux-defaults
expect_exit_ok
[[ ! -e "${CASE_CONF}" ]]
run_installer last-yes --yes --no-build --no-tmux-defaults --tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: a basic terminal supports the tmux default without ANSI controls"
run_installer_pty pty-default '\n' --no-build --no-lazyboards --no-login-service
expect_exit_ok
assert_contains "${CASE_OUTPUT}" 'tmux defaults'
assert_not_contains "${CASE_OUTPUT}" $'\033'
assert_managed_current "${CASE_CONF}"

echo "case: the numbered choice in a basic terminal skips tmux defaults"
run_installer_pty pty-decline '1\n\n' --no-build --no-lazyboards --no-login-service
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "tmux defaults"
[[ ! -e "${CASE_CONF}" ]]
assert_not_contains "${CASE_OUTPUT}" "tmux -L cenci"

echo "case: an unconfirmed cenci-watch install fails and skips even explicit --tmux-defaults"
CASE_NO_WATCH=1
run_installer no-watch --yes --no-build --tmux-defaults
expect_exit_fail
assert_contains "${CASE_OUTPUT}" "Claude Code could not confirm cenci-watch"
# Guard against a vacuous pass: the mock must really have hidden cenci-watch
# while leaving the rest of the install running.
assert_not_contains "${CASE_BIN}/claude" "cenci-watch@cenci"
assert_contains "${CASE_OUTPUT}" "Reconciling plugins"
[[ ! -e "${CASE_CONF}" && ! -e "${CASE_HOME}/.config/cenci" ]]
assert_not_contains "${CASE_OUTPUT}" "Setting up tmux defaults"
assert_not_contains "${CASE_OUTPUT}" "tmux defaults:"
assert_not_contains "${CASE_OUTPUT}" "tmux -L cenci"
assert_not_contains "${CASE_OUTPUT}" "skipped — install later with: cenci-installer tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "install later with: cenci-installer --tmux-defaults"

echo "case: the shipped asset also resolves through the cenci-watch plugin cache (find_plugin_path cache branch)"
CASE_ASSET=cache
run_installer from-cache --yes --no-build --tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: shasum is used when sha256sum is absent"
CASE_SHASUM_ONLY=1
run_installer shasum-only --yes --no-build --tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: install refreshes an existing managed, unmodified copy without prompting; a current one is reported up to date"
name=install-refresh
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# stale shipped body\nset -g mouse off\n'
run_installer "${name}" --yes --no-build
expect_exit_ok
assert_managed_current "${CASE_CONF}"
# A second run over the now-current copy (same fake HOME) changes nothing.
keep_copy "${CASE_CONF}" uptodate
run_installer "${name}" --yes --no-build
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "already up to date"
assert_same "${WORK}/snap-uptodate" "${CASE_CONF}" "current managed copy after a second install"

echo "case: update refreshes a managed, unmodified copy whose body differs from the shipped asset (AC11)"
name=update-refresh
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# old shipped body\nset -g mouse off\n'
run_installer "${name}" update --yes --no-build
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: update with no existing copy and no flag creates no file; update --tmux-defaults creates it (edge)"
run_installer update-none update --yes --no-build
expect_exit_ok
[[ ! -e "${CASE_CONF}" ]]
run_installer update-create update --yes --no-build --tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"

echo "case: update --no-tmux-defaults skips the step and keeps an existing managed copy byte-identical"
name=update-optout
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# old shipped body\n'
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" update-optout
run_installer "${name}" update --yes --no-build --no-tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-update-optout" "${CASE_CONF}" "managed copy after update --no-tmux-defaults"

echo "case: an existing copy without the managed header stays byte-identical across install, update and uninstall, each warning with the path (edge)"
name=unmanaged
mkdir -p "${WORK}/${name}/home/.config/cenci"
printf 'set -g status-style bg=blue\n' >"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" unmanaged
run_installer "${name}" --yes --no-build
expect_exit_ok
assert_same "${WORK}/snap-unmanaged" "${CASE_CONF}" "unmanaged copy after install"
assert_contains "${CASE_OUTPUT}" "${CASE_CONF}"
assert_contains "${CASE_OUTPUT}" "not cenci-managed"
run_installer "${name}" update --yes --no-build
expect_exit_ok
assert_same "${WORK}/snap-unmanaged" "${CASE_CONF}" "unmanaged copy after update"
assert_contains "${CASE_OUTPUT}" "${CASE_CONF}"
assert_contains "${CASE_OUTPUT}" "not cenci-managed"
run_installer "${name}" uninstall --yes
expect_exit_ok
assert_same "${WORK}/snap-unmanaged" "${CASE_CONF}" "unmanaged copy after uninstall"
assert_contains "${CASE_OUTPUT}" "kept ${CASE_CONF}"
assert_not_contains "${CASE_OUTPUT}" "removed ${CASE_CONF}"

echo "case: a managed copy whose body was edited is kept byte-identical by update and uninstall (edge)"
name=modified
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '# my own edit\n' >>"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" modified
run_installer "${name}" update --yes --no-build
expect_exit_ok
assert_same "${WORK}/snap-modified" "${CASE_CONF}" "modified copy after update"
assert_contains "${CASE_OUTPUT}" "modified locally — not refreshed"
assert_contains "${CASE_OUTPUT}" "${CASE_CONF}"
run_installer "${name}" uninstall --yes
expect_exit_ok
assert_same "${WORK}/snap-modified" "${CASE_CONF}" "modified copy after uninstall"
assert_contains "${CASE_OUTPUT}" "kept ${CASE_CONF}"

echo "case: an explicit --tmux-defaults still never overwrites a modified or unmanaged copy, and says to remove it and re-run (edge)"
name=explicit-modified
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '# my own edit\n' >>"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" explicit-modified
run_installer "${name}" --yes --no-build --tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-explicit-modified" "${CASE_CONF}" "modified copy after explicit --tmux-defaults"
assert_contains "${CASE_OUTPUT}" "remove ${CASE_CONF} and re-run: cenci-installer tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "re-run: cenci-installer --tmux-defaults"
name=explicit-unmanaged
mkdir -p "${WORK}/${name}/home/.config/cenci"
printf 'set -g mouse off\n' >"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" explicit-unmanaged
run_installer "${name}" --yes --no-build --tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-explicit-unmanaged" "${CASE_CONF}" "unmanaged copy after explicit --tmux-defaults"
assert_contains "${CASE_OUTPUT}" "remove ${CASE_CONF} and re-run: cenci-installer tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "re-run: cenci-installer --tmux-defaults"

echo "case: a symlinked cenci/tmux.conf is unmanaged — never followed, replaced or deleted"
name=symlink
mkdir -p "${WORK}/${name}/home/.config/cenci"
write_managed "${WORK}/${name}/user-real.conf" $'# a managed-looking body\n'
keep_copy "${WORK}/${name}/user-real.conf" symlink-target
ln -s "${WORK}/${name}/user-real.conf" "${WORK}/${name}/home/.config/cenci/tmux.conf"
run_installer "${name}" --yes --no-build --tmux-defaults
expect_exit_ok
[[ -L "${CASE_CONF}" && "$(readlink "${CASE_CONF}")" == "${WORK}/${name}/user-real.conf" ]]
assert_same "${WORK}/snap-symlink-target" "${WORK}/${name}/user-real.conf" "symlink target after install"
run_installer "${name}" update --yes --no-build
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "${CASE_CONF} is not cenci-managed"
[[ -L "${CASE_CONF}" ]]
assert_same "${WORK}/snap-symlink-target" "${WORK}/${name}/user-real.conf" "symlink target after update"
run_installer "${name}" uninstall --yes
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "kept ${CASE_CONF} (not cenci-managed)"
[[ -L "${CASE_CONF}" ]]
assert_same "${WORK}/snap-symlink-target" "${WORK}/${name}/user-real.conf" "symlink target after uninstall"

echo "case: uninstall --yes removes a managed, unmodified copy, prints 'removed <path>', and previews the path (AC12)"
name=uninstall
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
run_installer "${name}" uninstall --yes
expect_exit_ok
[[ ! -e "${CASE_CONF}" ]]
assert_contains "${CASE_OUTPUT}" "removed ${CASE_CONF}"
assert_contains "${CASE_OUTPUT}" "This will remove:"
assert_contains "${CASE_OUTPUT}" "• ${CASE_CONF} (cenci-managed tmux defaults)"

echo "case: the uninstall preview lists neither an unmanaged copy nor an absent one"
run_installer uninstall-absent uninstall --yes
expect_exit_ok
# Positive control: the uninstall ran through to its end (past the tmux-defaults
# step), so the missing bullet and report are real omissions.
assert_contains "${CASE_OUTPUT}" "This will remove:"
assert_contains "${CASE_OUTPUT}" "cenci has been uninstalled."
assert_not_contains "${CASE_OUTPUT}" "removed ${CASE_CONF}"
assert_not_contains "${CASE_OUTPUT}" "kept ${CASE_CONF}"
assert_not_contains "${CASE_OUTPUT}" "cenci-managed tmux defaults"
run_installer "unmanaged" uninstall --yes
expect_exit_ok
# Positive control: this run reached the tmux-defaults uninstall step and kept
# the file, so the missing preview bullet is a real omission.
assert_contains "${CASE_OUTPUT}" "kept ${CASE_CONF} (not cenci-managed)"
assert_not_contains "${CASE_OUTPUT}" "cenci-managed tmux defaults"

echo "case: uninstall --yes --no-tmux-defaults keeps a managed, unmodified copy byte-identical (edge)"
name=uninstall-keep
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" uninstall-keep
run_installer "${name}" uninstall --yes --no-tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-uninstall-keep" "${CASE_CONF}" "managed copy after uninstall --no-tmux-defaults"
assert_contains "${CASE_OUTPUT}" "kept ${CASE_CONF}"
assert_not_contains "${CASE_OUTPUT}" "cenci-managed tmux defaults)"

echo "case: uninstall removes the cenci config dir when tmux.conf and config.json were its only files, and keeps it when a kept tmux.conf remains (edge)"
name=uninstall-dir
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '{}\n' >"${WORK}/${name}/home/.config/cenci/config.json"
run_installer "${name}" uninstall --yes
expect_exit_ok
[[ ! -e "${CASE_HOME}/.config/cenci" ]]
name=uninstall-dir-kept
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '# my own edit\n' >>"${WORK}/${name}/home/.config/cenci/tmux.conf"
printf '{}\n' >"${WORK}/${name}/home/.config/cenci/config.json"
run_installer "${name}" uninstall --yes
expect_exit_ok
[[ -f "${CASE_CONF}" && ! -e "${CASE_HOME}/.config/cenci/config.json" ]]

echo "case: with XDG_CONFIG_HOME set, the copy is written to and removed from \$XDG_CONFIG_HOME/cenci, never under \$HOME/.config/cenci (edge)"
xdg="${WORK}/xdg-case/xdg"
mkdir -p "${xdg}"
CASE_XDG="${xdg}"
run_installer xdg-case --yes --no-build --tmux-defaults
expect_exit_ok
assert_managed_current "${xdg}/cenci/tmux.conf"
[[ ! -e "${CASE_HOME}/.config/cenci" ]]
assert_contains "${CASE_OUTPUT}" "tmux -L cenci -f \"${xdg}/cenci/tmux.conf\""
CASE_XDG="${xdg}"
run_installer xdg-case uninstall --yes
expect_exit_ok
[[ ! -e "${xdg}/cenci/tmux.conf" ]]
assert_contains "${CASE_OUTPUT}" "removed ${xdg}/cenci/tmux.conf"
[[ ! -e "${CASE_HOME}/.config/cenci" ]]

echo "case: neither sha256sum nor shasum — the step fails naming both tools, writes no file, and the installer exits non-zero (edge)"
CASE_NO_SHA=1
run_installer no-hash-tool --yes --no-build --tmux-defaults
expect_exit_fail
[[ ! -e "${CASE_CONF}" ]]
assert_contains "${CASE_OUTPUT}" "sha256sum"
assert_contains "${CASE_OUTPUT}" "shasum"
[[ ! -e "${CASE_HOME}/.config/cenci" || -z "$(find "${CASE_HOME}/.config/cenci" -type f)" ]]

echo "case: an unresolvable shipped asset fails the step naming watch/plugin/tmux/tmux.conf and writes no file (edge)"
CASE_ASSET=none
run_installer no-asset --yes --no-build --tmux-defaults
expect_exit_fail
[[ ! -e "${CASE_CONF}" ]]
assert_contains "${CASE_OUTPUT}" "watch/plugin/tmux/tmux.conf"

echo "case: an empty shipped asset is treated as unresolvable — the step fails naming watch/plugin/tmux/tmux.conf and writes no file (edge)"
CASE_ASSET=empty
run_installer empty-asset --yes --no-build --tmux-defaults
expect_exit_fail
[[ ! -e "${CASE_CONF}" ]]
[[ ! -e "${CASE_HOME}/.config/cenci" || -z "$(find "${CASE_HOME}/.config/cenci" -type f)" ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults: could not find the shipped watch/plugin/tmux/tmux.conf"

echo "case: a staged copy whose body drifted from its header hash never lands — the step fails and leaves no file or temp file (edge)"
CASE_CORRUPT_CAT=1
run_installer drifted-asset --yes --no-build --tmux-defaults
expect_exit_fail
[[ ! -e "${CASE_CONF}" ]]
[[ ! -e "${CASE_HOME}/.config/cenci" || -z "$(find "${CASE_HOME}/.config/cenci" -type f)" ]]
assert_contains "${CASE_OUTPUT}" "staged copy failed its integrity check"

echo "case: doctor prints exactly one tmux-defaults status line per state and its exit code is unchanged (AC13)"
run_installer doctor-absent doctor
doctor_exit="${CASE_EXIT}"
# The mock environment is healthy enough that doctor exits 0, so comparing the
# other states against it proves the tmux-defaults line never changes the exit.
if [[ "${doctor_exit}" -ne 0 ]]; then
    echo "FAIL: baseline doctor run exited ${doctor_exit}, expected 0; output:" >&2
    sed -n '1,200p' "${CASE_OUTPUT}" >&2
    exit 1
fi
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults not installed — install with: cenci-installer tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "cenci-installer --tmux-defaults"
name=doctor-managed
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults installed"
name=doctor-modified
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '# my own edit\n' >>"${WORK}/${name}/home/.config/cenci/tmux.conf"
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults modified locally — not refreshed by updates"
name=doctor-unmanaged
mkdir -p "${WORK}/${name}/home/.config/cenci"
printf 'set -g mouse off\n' >"${WORK}/${name}/home/.config/cenci/tmux.conf"
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults present but not cenci-managed"
keep_copy "${CASE_CONF}" doctor-unmanaged
assert_same "${WORK}/snap-doctor-unmanaged" "${CASE_CONF}" "doctor must not touch the copy"

echo "case: doctor degrades to one non-failing line when a header is present but no hash tool exists"
name=doctor-no-hash
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
CASE_NO_SHA=1
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults present — integrity not verifiable (neither sha256sum nor shasum found)"

echo "case: the install-mode preflight adapts the not-installed hint to how the step will resolve"
run_installer preflight-yes --yes --no-build
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "tmux defaults not installed — installed later in this run"
run_installer preflight-no --yes --no-build --no-tmux-defaults
expect_exit_ok
# Positive control: the preflight did print the tmux-defaults line, with the
# plain install hint rather than the "later in this run" wording.
assert_contains "${CASE_OUTPUT}" "tmux defaults not installed — install with: cenci-installer tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "cenci-installer --tmux-defaults"
assert_not_contains "${CASE_OUTPUT}" "installed later in this run"

echo "case: doctor notes a personal tmux config that references @cenci-* variables, naming the cenci server, and never edits it (AC14)"
name=doctor-personal
mkdir -p "${WORK}/${name}/home"
printf 'set -g window-status-format "#{@cenci-symbol} #W"\n' >"${WORK}/${name}/home/.tmux.conf"
keep_copy "${WORK}/${name}/home/.tmux.conf" doctor-personal
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
assert_contains "${CASE_OUTPUT}" "tmux -L cenci"
assert_contains "${CASE_OUTPUT}" "#646"
assert_same "${WORK}/snap-doctor-personal" "${CASE_HOME}/.tmux.conf" "personal ~/.tmux.conf after doctor"
run_installer doctor-no-personal doctor
[[ "${CASE_EXIT}" -eq "${doctor_exit}" ]]
# Positive control: doctor ran through the tmux section (its status line is
# there), so the missing #646 note is a real omission.
[[ "$(grep -c 'tmux defaults' "${CASE_OUTPUT}" || true)" -eq 1 ]]
assert_not_contains "${CASE_OUTPUT}" "#646"

echo "case: --help lists --tmux-defaults / --no-tmux-defaults (AC15)"
help_out="${WORK}/help-output"
bash "${ROOT}/install.sh" --help >"${help_out}" 2>&1
assert_contains "${help_out}" "--tmux-defaults / --no-tmux-defaults"

echo "case: help lists the tmux-defaults mode with a one-line description (#1619 AC3)"
grep -Eq 'cenci-installer tmux-defaults +install only the managed tmux defaults' "${help_out}" || {
    echo "FAIL: --help has no one-line 'cenci-installer tmux-defaults' mode description" >&2
    sed -n '1,200p' "${help_out}" >&2
    exit 1
}

echo "case: --help and a tmux-defaults usage error (exit 2) finish before the loader runs: a lone script fetches no module (#1978)"
# A bare install.sh with no install/ tree and a curl fake that logs and fails: the
# loader would have to fetch (or re-exec) to get any module, so an empty log proves
# both end before load_install_libs.
bare="${WORK}/bare-before-loader"
mkdir -p "${bare}/bin" "${bare}/home"
cp "${ROOT}/install.sh" "${bare}/install.sh"
cat >"${bare}/bin/curl" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >>"${bare}/curl-log"
exit 22
EOF
chmod +x "${bare}/bin/curl"
: >"${bare}/curl-log"
set +e
env -i HOME="${bare}/home" PATH="${bare}/bin:/usr/bin:/bin" bash "${bare}/install.sh" --help >"${bare}/help.out" 2>"${bare}/help.err"
bare_help_rc=$?
env -i HOME="${bare}/home" PATH="${bare}/bin:/usr/bin:/bin" bash "${bare}/install.sh" tmux-defaults --no-such-flag >"${bare}/usage.out" 2>"${bare}/usage.err"
bare_usage_rc=$?
set -e
[[ "${bare_help_rc}" -eq 0 ]] || { echo "FAIL: a lone script's --help exited ${bare_help_rc}, expected 0" >&2; exit 1; }
[[ "${bare_usage_rc}" -eq 2 ]] || { echo "FAIL: a lone script's tmux-defaults usage error exited ${bare_usage_rc}, expected 2" >&2; exit 1; }
[[ ! -s "${bare}/curl-log" ]] || { echo "FAIL: --help or a usage error fetched something:" >&2; cat "${bare}/curl-log" >&2; exit 1; }

# narrow_conf_dir_absent — the mode wrote nothing under the fake HOME's cenci config dir.
narrow_conf_dir_absent() {
    [[ ! -e "${CASE_CONF}" && ! -e "${CASE_HOME}/.config/cenci" ]]
}

echo "case: tmux-defaults mode on a host without the copy writes a managed copy, prints 'tmux defaults installed → <path>' and exits 0 (#1619 AC1)"
run_installer_split narrow-fresh tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"
assert_contains "${CASE_OUTPUT}" "tmux defaults installed → ${CASE_CONF}"
[[ ! -s "${CASE_ERR}" ]]
[[ "$(find "${CASE_HOME}/.config/cenci" -type f | wc -l)" -eq 1 ]]

echo "case: tmux-defaults mode runs no other installer step, calls no tool and makes no network lookup (#1619 AC2)"
CASE_LOG_CALLS=1
run_installer_split narrow-steps tmux-defaults
expect_exit_ok
assert_managed_current "${CASE_CONF}"
# Positive control: the one step it is allowed to run did print its heading.
assert_contains "${CASE_OUTPUT}" "Setting up tmux defaults"
for heading in 'Checking your system' 'Reconciling the cenci marketplace' 'Reconciling plugins' \
    'Setting up the cenci installer command' 'Setting up the sandbox launcher' 'Setting up cenci' \
    'OpenCode' 'Setting up lazyboards' 'Refreshing ' 'Host ' 'cenci next steps' 'Done'; do
    assert_not_contains "${CASE_OUTPUT}" "${heading}"
    assert_not_contains "${CASE_ERR}" "${heading}"
done
# The fakes record claude, codex, git, docker, podman and curl — so this also
# covers the release-tag lookup (curl) and any plugin, marketplace or container call.
if [[ -s "${CASE_CALLS}" ]]; then
    echo "FAIL: tmux-defaults mode called a tool; call log:" >&2
    sed -n '1,50p' "${CASE_CALLS}" >&2
    exit 1
fi
# Vacuity guard: the same fakes do record calls when the full chain runs.
CASE_LOG_CALLS=1
run_installer_split narrow-steps-control --yes --no-build --tmux-defaults
[[ -s "${CASE_CALLS}" ]]

# expect_narrow_usage_error <name> <stderr-needle> <install.sh args...> — a
# tmux-defaults mode usage error: exit 2, exactly one stderr line, in die()'s
# `Error:` format, no file created and no tool called.
expect_narrow_usage_error() {
    local name="$1" needle="$2"
    shift 2
    CASE_LOG_CALLS=1
    run_installer_split "${name}" "$@"
    if [[ "${CASE_EXIT}" -ne 2 ]]; then
        echo "FAIL: ${name}: installer exited ${CASE_EXIT}, expected 2; stderr:" >&2
        sed -n '1,50p' "${CASE_ERR}" >&2
        exit 1
    fi
    [[ "$(wc -l <"${CASE_ERR}")" -eq 1 ]]
    [[ "$(grep -c '^Error:' "${CASE_ERR}" || true)" -eq 1 ]]
    assert_contains "${CASE_ERR}" "${needle}"
    narrow_conf_dir_absent
    [[ ! -s "${CASE_CALLS}" ]]
}

echo "case: tmux-defaults with --only or --no-tmux-defaults is a one-line usage error (exit 2), in either order, creating no file (#1619 AC4)"
expect_narrow_usage_error narrow-only-after "--only is not supported in tmux-defaults mode" tmux-defaults --only cenci-watch
expect_narrow_usage_error narrow-only-before "--only is not supported in tmux-defaults mode" --only cenci-watch tmux-defaults
expect_narrow_usage_error narrow-only-equals "--only is not supported in tmux-defaults mode" tmux-defaults --only=cenci-watch
expect_narrow_usage_error narrow-no-flag-after "--no-tmux-defaults conflicts with tmux-defaults mode" tmux-defaults --no-tmux-defaults
expect_narrow_usage_error narrow-no-flag-before "--no-tmux-defaults conflicts with tmux-defaults mode" --no-tmux-defaults tmux-defaults
# The conflict is the flag being given at all, not only its final value.
expect_narrow_usage_error narrow-no-flag-then-yes "--no-tmux-defaults conflicts with tmux-defaults mode" tmux-defaults --no-tmux-defaults --tmux-defaults

echo "case: tmux-defaults keeps a locally modified or an unmanaged copy byte-identical, warns, names the narrow remedy and exits 0 (#1619 AC9)"
name=narrow-modified
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# shipped body\n'
printf '# my own edit\n' >>"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" narrow-modified
run_installer_split "${name}" tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-narrow-modified" "${CASE_CONF}" "modified copy after tmux-defaults mode"
assert_contains "${CASE_OUTPUT}" "modified locally — not refreshed"
assert_contains "${CASE_OUTPUT}" "remove ${CASE_CONF} and re-run: cenci-installer tmux-defaults"
name=narrow-unmanaged
mkdir -p "${WORK}/${name}/home/.config/cenci"
printf 'set -g mouse off\n' >"${WORK}/${name}/home/.config/cenci/tmux.conf"
keep_copy "${WORK}/${name}/home/.config/cenci/tmux.conf" narrow-unmanaged
run_installer_split "${name}" tmux-defaults
expect_exit_ok
assert_same "${WORK}/snap-narrow-unmanaged" "${CASE_CONF}" "unmanaged copy after tmux-defaults mode"
assert_contains "${CASE_OUTPUT}" "not cenci-managed — left untouched"
assert_contains "${CASE_OUTPUT}" "remove ${CASE_CONF} and re-run: cenci-installer tmux-defaults"

echo "case: tmux-defaults over an up-to-date managed copy reports it and leaves it byte-identical (#1619 edge)"
name=narrow-uptodate
run_installer_split "${name}" tmux-defaults
expect_exit_ok
keep_copy "${CASE_CONF}" narrow-uptodate
run_installer_split "${name}" tmux-defaults
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "tmux defaults already up to date → ${CASE_CONF}"
assert_same "${WORK}/snap-narrow-uptodate" "${CASE_CONF}" "current managed copy after a second tmux-defaults run"

echo "case: tmux-defaults over a stale managed copy rewrites it and prints 'tmux defaults refreshed → <path>' (#1619 edge)"
name=narrow-stale
write_managed "${WORK}/${name}/home/.config/cenci/tmux.conf" $'# old shipped body\nset -g mouse off\n'
run_installer_split "${name}" tmux-defaults
expect_exit_ok
assert_contains "${CASE_OUTPUT}" "tmux defaults refreshed → ${CASE_CONF}"
assert_managed_current "${CASE_CONF}"

echo "case: tmux-defaults with no shipped asset creates no file and exits non-zero (#1619 edge)"
CASE_ASSET=none
run_installer_split narrow-no-asset tmux-defaults
expect_exit_fail
narrow_conf_dir_absent
assert_contains "${CASE_OUTPUT}" "could not find the shipped watch/plugin/tmux/tmux.conf"

echo "case: tmux-defaults with neither sha256sum nor shasum creates no file and exits non-zero (#1619 edge)"
CASE_NO_SHA=1
run_installer_split narrow-no-hash tmux-defaults
expect_exit_fail
narrow_conf_dir_absent
assert_contains "${CASE_OUTPUT}" "sha256sum"

echo "case: tmux-defaults on a host with neither claude nor codex still installs and exits 0 (#1619 edge)"
CASE_NO_CLIENT=1
run_installer_split narrow-no-client tmux-defaults
expect_exit_ok
# Guard against a vacuous pass: neither client may be on the mock PATH.
[[ ! -e "${CASE_BIN}/claude" && ! -e "${CASE_BIN}/codex" ]]
assert_managed_current "${CASE_CONF}"
assert_not_contains "${CASE_OUTPUT}" "no supported client found"
assert_not_contains "${CASE_ERR}" "no supported client found"

echo "case: tmux-defaults honours XDG_CONFIG_HOME (#1619 edge)"
xdg="${WORK}/narrow-xdg/xdg"
mkdir -p "${xdg}"
CASE_XDG="${xdg}"
run_installer_split narrow-xdg tmux-defaults
expect_exit_ok
assert_managed_current "${xdg}/cenci/tmux.conf"
[[ ! -e "${CASE_HOME}/.config/cenci" ]]
assert_contains "${CASE_OUTPUT}" "tmux defaults installed → ${xdg}/cenci/tmux.conf"

echo "case: no installer hint names the full-chain flag as the tmux defaults remedy (#1619 hints)"
[[ -s "${ROOT}/install/lib/uninstall.sh" ]] || { echo "FAIL: install/lib/uninstall.sh is missing, so the source-text scans below would silently skip it" >&2; exit 1; }
if grep -n 'cenci-installer --tmux-defaults' "${ROOT}/install.sh" "${ROOT}/install/lib/tmux-defaults.sh" "${ROOT}/install/lib/uninstall.sh"; then
    echo "FAIL: install.sh, install/lib/tmux-defaults.sh or install/lib/uninstall.sh still names 'cenci-installer --tmux-defaults'" >&2
    exit 1
fi

echo "case: the shipped asset contains no source-file or run-shell directive (AC8a)"
if grep -En 'source-file|run-shell' "${ASSET}"; then
    echo "FAIL: shipped asset mentions source-file or run-shell" >&2
    exit 1
fi
# No plugin-manager style non-comment directive either (run, source, tpm).
if grep -Ev '^[[:space:]]*#' "${ASSET}" | grep -E '^[[:space:]]*(run|run-shell|source|source-file)([[:space:]]|$)|tpm' >/dev/null; then
    echo "FAIL: shipped asset has a run/source/plugin-manager directive" >&2
    exit 1
fi

echo "case: no line in install.sh, install/lib/tmux-defaults.sh, install/lib/uninstall.sh, docs/**, watch/README.md or watch/internal/** has source-file together with cenci/tmux.conf (AC8b)"
(
    cd "${ROOT}"
    grep -rIn 'cenci/tmux.conf' install.sh install/lib/tmux-defaults.sh install/lib/uninstall.sh docs watch/README.md watch/internal >"${WORK}/conf-mentions" || true
)
[[ -s "${WORK}/conf-mentions" ]] # the scan must see the doc/installer mentions, or it proves nothing
if grep -F 'source-file' "${WORK}/conf-mentions"; then
    echo "FAIL: a line pairs source-file with cenci/tmux.conf" >&2
    exit 1
fi
(
    cd "${ROOT}"
    grep -rIn 'source-file' install.sh install/lib/tmux-defaults.sh install/lib/uninstall.sh docs watch/README.md watch/internal >"${WORK}/source-file-mentions" || true
)
if grep -F 'cenci/tmux.conf' "${WORK}/source-file-mentions"; then
    echo "FAIL: a source-file line mentions cenci/tmux.conf" >&2
    exit 1
fi

echo "passed: tmux defaults install, skip, prompt, update, uninstall, doctor, XDG, failure and grep-invariant paths"
