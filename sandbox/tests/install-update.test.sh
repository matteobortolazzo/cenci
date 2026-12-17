#!/usr/bin/env bash
# End-to-end regression tests for host installer update behavior:
#
#   1. The daemon restart path (restart_cenci_daemon in install.sh) must
#      delegate to the just-installed binary's own `cenci daemon restart`
#      lifecycle verb rather than install.sh reimplementing pkill/nohup
#      restart logic itself. The old ad-hoc pkill/nohup restart survives only
#      as a fallback for when the binary can't do it itself.
#
#   2. installed_plugin_version <claude|codex> <plugin> must report the
#      client's authoritative active-install state (#492) — Claude's
#      ~/.claude/plugins/installed_plugins.json, Codex's `plugin list --json`
#      — not a guess derived from plugin-cache manifest mtimes. Binary
#      selection must agree with that state even when cache timestamps tie
#      or point at an inactive version.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/mock-bin.sh
source "${ROOT}/sandbox/tests/lib/mock-bin.sh"
WORK="$(mktemp -d)"
PIDS_FILE="${WORK}/daemon-pids"

cleanup() {
    if [[ -f "${PIDS_FILE}" ]]; then
        while IFS= read -r pid; do kill "${pid}" 2>/dev/null || true; done <"${PIDS_FILE}"
    fi
    rm -rf "${WORK}"
}
trap cleanup EXIT

make_tools() {
    local bin="$1"
    link_tools "${bin}" bash cat touch uname grep git mkdir dirname ln readlink sleep nohup chmod sed head tail sort rm mv mktemp jq sha256sum stty tr
    # The installer requires an idle client before replacing Codex hooks.
    mock_ps_idle "${bin}"
    mock_docker "${bin}" ok
    # curl mock: install.sh's resolved-ref resolution (#625) now runs on
    # every dispatch path, including plain `update`, so every layout in this
    # file needs a curl on PATH — this suite is about the daemon-restart and
    # authoritative-state (#492) flows, not ref pinning, so the fake answers
    # both probes as available (default "watch/v1.0.0" release tag,
    # always-published marketplace.json) and leaves any other download an
    # empty file, rather than modeling #625's own scenarios, which
    # installer-clients.test.sh already covers directly.
    mock_curl "${bin}" empty
    # Preflight requires cosign. These cases run from the source checkout,
    # so the signed re-exec is covered separately in installer-clients.
    mock_cosign "${bin}" ok
}

# make_logging_pkill_pgrep installs pkill/pgrep stubs (instead of the real
# system tools) that record every invocation to PKILL_LOG and behave like
# "nothing found" (pgrep's documented no-match exit code is 1), so a test can
# assert whether install.sh's own fallback path ever shelled out to them.
make_logging_pkill_pgrep() {
    local bin="$1"
    cat >"${bin}/pkill" <<'EOF'
#!/bin/sh
printf 'pkill %s\n' "$*" >>"${PKILL_LOG}"
exit 0
EOF
    cat >"${bin}/pgrep" <<'EOF'
#!/bin/sh
printf 'pgrep %s\n' "$*" >>"${PKILL_LOG}"
exit 1
EOF
    chmod +x "${bin}/pkill" "${bin}/pgrep"
}

make_client() {
    local bin="$1" client="$2"
    cat >"${bin}/${client}" <<EOF
#!/bin/sh
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = list ]; then
    if [ "${client}" = claude ]; then
        printf 'cenci@cenci\ncenci-watch@cenci\ncenci-sandbox@cenci\n'
    else
        printf 'cenci@cenci installed\ncenci-watch@cenci installed\ncenci-sandbox@cenci installed\n'
    fi
fi
exit 0
EOF
    chmod +x "${bin}/${client}"
}

# make_cenci writes a fake cenci binary at path that logs every
# invocation's argv (space-joined) to CALL_LOG. `daemon restart` exits
# restart_exit (0 = the binary handled its own restart; 2 = simulate a binary
# without the `restart` subverb, so install.sh's pkill/nohup fallback should
# kick in; 1 = a real runtime failure the installer must surface, never
# paper over with the fallback) after printing restart_stderr to stderr
# (default empty; interpreted with printf '%b', so "\n" separates lines). A
# bare `daemon` invocation (the fallback's nohup-spawned form) loops until
# signaled, recording its pid to PIDS_FILE for the harness to reap.
# `sandbox update-plugins --all` (the running-sandbox plugin refresh, #461)
# exits refresh_exit (default 0), so a test can simulate a refresh failure
# and assert it only warns rather than failing the update. `sandbox build
# --check` (#519) exits check_exit (default 1, image needs rebuilding).
# `sandbox update-agent --all` (the shared agent-CLI volume refresh,
# step_sandbox_update_agents, #709) exits agent_update_exit (default 0), so a
# test can simulate a refresh failure and assert it only warns rather than
# failing the update — mirrors refresh_exit's role for update-plugins --all.
make_cenci() {
    local path="$1" restart_exit="${2:-0}" refresh_exit="${3:-0}" check_exit="${4:-1}" agent_update_exit="${5:-0}" restart_stderr="${6:-}"
    mkdir -p "$(dirname "${path}")"
    cat >"${path}" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >>"\${CALL_LOG}"
# Regression probe (#353): if a host secret survives into this subprocess's
# environment, surface it in the captured call log so the sentinel-secret
# case can prove this test harness's env -i scrub keeps host secrets out.
[ -n "\${OPENAI_API_KEY:-}" ] && printf 'env-leak OPENAI_API_KEY=%s\n' "\${OPENAI_API_KEY}" >>"\${CALL_LOG}"
[ -n "\${CONTEXT7_API_KEY:-}" ] && printf 'env-leak CONTEXT7_API_KEY=%s\n' "\${CONTEXT7_API_KEY}" >>"\${CALL_LOG}"
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = restart ]; then
    printf '%b' '${restart_stderr}' >&2
    exit ${restart_exit}
fi
if [ "\$*" = 'daemon service-status' ]; then
    echo "service: \${TEST_SERVICE_STATUS:-not-installed}"
    exit 0
fi
if [ "\$*" = 'daemon hook-health' ]; then
    echo 'hook health: healthy'
    exit 0
fi
if [ "\${1:-}" = daemon ] && [ -z "\${2:-}" ]; then
    echo "\$\$" >>"\${PIDS_FILE}"
    trap 'exit 0' TERM INT
    while :; do sleep 1; done
fi
if [ "\$*" = 'sandbox update-plugins --help' ]; then
    printf 'Usage of sandbox update-plugins:\n  -all\n' >&2
    if [ "\${TEST_OLD_PLUGIN_CLI:-}" != 1 ]; then printf '  -require-idle-codex\n' >&2; fi
    exit 0
fi
if [ "\${1:-}" = sandbox ] && [ "\${2:-}" = update-plugins ] && [ "\${3:-}" = --all ]; then
    printf 'No running sandbox containers to refresh.\n'
    exit ${refresh_exit}
fi
if [ "\${1:-}" = sandbox ] && [ "\${2:-}" = build ] && [ "\${3:-}" = --check ]; then
    exit ${check_exit}
fi
if [ "\$*" = 'sandbox update-agent --help' ]; then
    printf 'Usage of sandbox update-agent:\n  -all\n  -agent string (OpenCode is temporarily disabled)\n' >&2
    if [ "\${TEST_OLD_AGENT_CLI:-}" != 1 ]; then printf '  -no-build\n' >&2; fi
    exit 0
fi
if [ "\${1:-}" = sandbox ] && [ "\${2:-}" = update-agent ] && [ "\${3:-}" = --all ]; then
    if [ "\${TEST_OLD_AGENT_CLI:-}" = 1 ] && [ "\${4:-}" = --no-build ]; then
        printf 'flag provided but not defined: -no-build\nUsage of sandbox update-agent:\n  -agent string (OpenCode is temporarily disabled)\n' >&2
        exit 2
    fi
    printf 'Skipping pinned agent.\n' >&2
    exit ${agent_update_exit}
fi
exit 0
EOF
    chmod +x "${path}"
}

# prepare_checkout provides the stable marketplace files used for the managed
# cenci-installer launcher. A successful plugin refresh must leave that
# launcher resolvable as well as refreshing the version-pinned watch cache.
prepare_checkout() {
    local home="$1" client="$2" checkout
    case "${client}" in
        claude) checkout="${home}/.claude/plugins/marketplaces/cenci" ;;
        codex) checkout="${home}/.codex/plugins/marketplaces/cenci" ;;
        *) echo "FAIL: unknown test client ${client}" >&2; exit 1 ;;
    esac
    mkdir -p "${checkout}"
    cp "${ROOT}/cenci" "${ROOT}/install.sh" "${checkout}/"
    chmod +x "${checkout}/cenci" "${checkout}/install.sh"
    # install.sh sources its library modules from a trusted sibling install/lib
    # (#1947); without it a checkout copy would fetch them from a release.
    mkdir -p "${checkout}/install/lib"
    cp "${ROOT}/install/lib/"*.sh "${checkout}/install/lib/"
    # The default-yes tmux-defaults step (#645) resolves its shipped asset
    # through find_plugin_path, so the fake checkout must carry it.
    mkdir -p "${checkout}/watch/plugin/tmux"
    cp "${ROOT}/watch/plugin/tmux/tmux.conf" "${checkout}/watch/plugin/tmux/tmux.conf"
}

# setup_layout provisions a fake HOME with a client plugin cache containing
# a single "updated" cenci binary (current_cenci_binary always finds
# a binary already in place, so step_cenci_setup's update path calls
# restart_cenci_daemon immediately, no bootstrap needed). make_client reports
# cenci/cenci-watch/cenci-sandbox as all already installed, so
# step_sandbox_refresh_plugins's `selected cenci-sandbox` gate stays true and
# it also runs on update; refresh_exit scripts that step's
# `sandbox update-plugins --all` exit code (default 0); check_exit scripts
# that binary's `sandbox build --check` exit code (default 1 — see
# make_cenci) for the #519 image freshness cases below; agent_update_exit
# scripts step_sandbox_update_agents's `sandbox update-agent --all` exit code
# (default 0, #709); restart_stderr is what `daemon restart` prints to stderr
# (default empty, see make_cenci).
setup_layout() {
    local name="$1" client="$2" restart_exit="$3" refresh_exit="${4:-0}" check_exit="${5:-1}" agent_update_exit="${6:-0}" restart_stderr="${7:-}"
    local home="${WORK}/${name}/home" mock_bin="${WORK}/${name}/bin"
    local call_log="${WORK}/${name}/calls" pkill_log="${WORK}/${name}/pkill-calls"
    mkdir -p "${home}"
    : >"${call_log}"
    : >"${pkill_log}"
    make_tools "${mock_bin}"
    make_logging_pkill_pgrep "${mock_bin}"
    make_client "${mock_bin}" "${client}"
    prepare_checkout "${home}" "${client}"

    local cache_dir manifest_dir new_root new_bin
    if [[ "${client}" == claude ]]; then
        cache_dir="${home}/.claude/plugins/cache/cenci/cenci-watch"
        manifest_dir=.claude-plugin
    else
        cache_dir="${home}/.codex/plugins/cache/cenci/cenci-watch"
        manifest_dir=.codex-plugin
    fi
    new_root="${cache_dir}/2.0.0"
    new_bin="${new_root}/bin/cenci"
    make_cenci "${new_bin}" "${restart_exit}" "${refresh_exit}" "${check_exit}" "${agent_update_exit}" "${restart_stderr}"
    mkdir -p "${new_root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"2.0.0"}\n' >"${new_root}/${manifest_dir}/plugin.json"

    LAYOUT_HOME="${home}"
    LAYOUT_BIN="${mock_bin}"
    LAYOUT_CALL_LOG="${call_log}"
    LAYOUT_PKILL_LOG="${pkill_log}"
    LAYOUT_NEW_BIN="${new_bin}"
}

# Exercise the real controlling terminal, including the case where no keys
# arrive. No separate question should consume input after the review screen.
run_installer_pty() {
    local mode="$1" feed="$2" mode_arg="" args=""
    shift 2
    [ "${mode}" = update ] && mode_arg=update
    if [ "$#" -gt 0 ]; then printf -v args '%q ' "$@"; fi
    local wrapper="${WORK}/pty-wrapper-$$-${RANDOM}.sh"
    cat >"${wrapper}" <<EOF
#!/bin/sh
stty cols ${TEST_COLS:-80} rows 24 || exit 1
exec env -i HOME="${LAYOUT_HOME}" PATH="${LAYOUT_BIN}:${LAYOUT_HOME}/.local/bin" TERM=xterm-256color CALL_LOG="${LAYOUT_CALL_LOG}" \
    PIDS_FILE="${PIDS_FILE}" PKILL_LOG="${LAYOUT_PKILL_LOG}" TEST_SERVICE_STATUS="${TEST_SERVICE_STATUS:-not-installed}" \
    TEST_OLD_AGENT_CLI="${TEST_OLD_AGENT_CLI:-}" \
    bash "${ROOT}/install.sh" ${mode_arg} --no-lazyboards --no-tmux-defaults --no-host-ccline --no-host-permissions ${args}
EOF
    chmod +x "${wrapper}"
    set +e
    printf '%b' "${feed}" | timeout 20 script -qec "${wrapper}" /dev/null >"${WORK}/last-output" 2>&1
    PTY_EXIT=$?
    set -e
}

# setup_broken_binary_layout provisions a fake HOME with all three plugins
# reported installed (make_client), but a version-pinned cenci-watch cache
# manifest with no bootstrap script and no binary — current_cenci_binary can
# never provision a binary from this cache (mirrors
# prepare_broken_cenci_cache in sandbox/tests/lib/installer-clients-lib.sh).
# Regression for
# step_sandbox_refresh_plugins's silent-failure guard (#461 follow-up): an
# update run with cenci-sandbox selected must warn instead of silently
# skipping the running-sandbox plugin refresh when current_cenci_binary
# fails.
setup_broken_binary_layout() {
    local name="$1" client="$2"
    local home="${WORK}/${name}/home" mock_bin="${WORK}/${name}/bin"
    local call_log="${WORK}/${name}/calls" pkill_log="${WORK}/${name}/pkill-calls"
    mkdir -p "${home}"
    : >"${call_log}"
    : >"${pkill_log}"
    make_tools "${mock_bin}"
    make_logging_pkill_pgrep "${mock_bin}"
    make_client "${mock_bin}" "${client}"
    prepare_checkout "${home}" "${client}"

    local cache_dir manifest_dir
    if [[ "${client}" == claude ]]; then
        cache_dir="${home}/.claude/plugins/cache/cenci/cenci-watch"
        manifest_dir=.claude-plugin
    else
        cache_dir="${home}/.codex/plugins/cache/cenci/cenci-watch"
        manifest_dir=.codex-plugin
    fi
    mkdir -p "${cache_dir}/1.0.0/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${cache_dir}/1.0.0/${manifest_dir}/plugin.json"

    LAYOUT_HOME="${home}"
    LAYOUT_BIN="${mock_bin}"
    LAYOUT_CALL_LOG="${call_log}"
    LAYOUT_PKILL_LOG="${pkill_log}"
}

run_update() {
    set +e
    env -i HOME="${LAYOUT_HOME}" PATH="${LAYOUT_BIN}" CALL_LOG="${LAYOUT_CALL_LOG}" \
        PIDS_FILE="${PIDS_FILE}" PKILL_LOG="${LAYOUT_PKILL_LOG}" \
        "$@" bash "${ROOT}/install.sh" update --yes --no-build >"${WORK}/last-output" 2>&1
    UPDATE_EXIT=$?
    set -e
}

# assert_not_leaked fails the suite if a sentinel secret value shows up in a
# captured file (the daemon call log or run_update's output). Also reused
# below (#492) to assert that a foreign-marketplace/similarly-named plugin's
# noise version never leaks into the reconciliation output.
assert_not_leaked() {
    local needle="$1" file="$2"
    if grep -Fq -- "${needle}" "${file}"; then
        echo "FAIL: sentinel value '${needle}' leaked into ${file}" >&2
        cat "${file}" >&2
        exit 1
    fi
}

# ---------------------------------------------------------------------------
# Authoritative-state fixtures (#492): installed_plugin_version <claude|codex>
# <plugin> must report the client's authoritative active-install state, not a
# guess derived from plugin-cache manifest mtimes. The transition cases also
# assert the resulting host launcher so version reporting cannot mask a
# stale binary selection.
# ---------------------------------------------------------------------------

# new_layout <name> <client> [jq=yes|no] provisions a fresh fake HOME + mock
# PATH (shared tool/pkill/pgrep stubs) and the marketplace checkout, without
# any plugin-specific client stub or cache — callers add those.
new_layout() {
    local name="$1" client="$2" want_jq="${3:-yes}"
    local home="${WORK}/${name}/home" mock_bin="${WORK}/${name}/bin"
    local call_log="${WORK}/${name}/calls" pkill_log="${WORK}/${name}/pkill-calls"
    mkdir -p "${home}"
    : >"${call_log}"
    : >"${pkill_log}"
    make_tools "${mock_bin}"
    if [[ "${want_jq}" == no ]]; then
        rm -f "${mock_bin}/jq"
    fi
    make_logging_pkill_pgrep "${mock_bin}"
    prepare_checkout "${home}" "${client}"

    LAYOUT_HOME="${home}"
    LAYOUT_BIN="${mock_bin}"
    LAYOUT_CALL_LOG="${call_log}"
    LAYOUT_PKILL_LOG="${pkill_log}"
}

# watch_cache_dir/watch_manifest_dir resolve the version-pinned cenci-watch
# cache location for a client, matching newest_cenci_root's glob targets.
watch_cache_dir() {
    if [[ "$2" == claude ]]; then
        printf '%s/.claude/plugins/cache/cenci/cenci-watch\n' "$1"
    else
        printf '%s/.codex/plugins/cache/cenci/cenci-watch\n' "$1"
    fi
}

watch_manifest_dir() {
    if [[ "$1" == claude ]]; then printf '.claude-plugin\n'; else printf '.codex-plugin\n'; fi
}

# seed_watch_cache <home> <client> <version> [restart_exit] — populates a
# single version-pinned cenci-watch cache entry with a working binary: the
# minimum current_cenci_binary/newest_cenci_root need to provision a binary
# and let the update proceed to daemon restart. Deliberately never touched
# again by the authoritative-state fixtures below.
seed_watch_cache() {
    local home="$1" client="$2" version="$3" restart_exit="${4:-0}"
    local cache_dir manifest_dir
    cache_dir="$(watch_cache_dir "${home}" "${client}")"
    manifest_dir="$(watch_manifest_dir "${client}")"
    make_cenci "${cache_dir}/${version}/bin/cenci" "${restart_exit}"
    mkdir -p "${cache_dir}/${version}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"%s"}\n' "${version}" >"${cache_dir}/${version}/${manifest_dir}/plugin.json"
}

# claude_meta_file <home> — ensures and prints the path to Claude's
# authoritative active-install record.
claude_meta_file() {
    local meta="$1/.claude/plugins/installed_plugins.json"
    mkdir -p "$(dirname "${meta}")"
    printf '%s\n' "${meta}"
}

# claude_meta_json <key=version=installPath[=scope]> ... — builds a compact
# installed_plugins.json "plugins" object via the host's own jq (fixture
# construction only; the generated claude stub below never shells out to jq
# itself — it only ever printfs a pre-baked snapshot, per the plan's
# printf-only stub constraint). scope defaults to "user" when omitted.
# Passing multiple specs for the *same* key appends multiple coexisting
# records to that key's array (in the order given), letting a test construct
# the multi-record-per-key shape claude_plugin_version's scope preference
# resolves (#492 regression 6) instead of the single-record-per-key shape
# every other fixture uses.
claude_meta_json() {
    local json='{"version":2,"plugins":{}}' spec key rest version rest2 path scope
    for spec in "$@"; do
        key="${spec%%=*}"
        rest="${spec#*=}"
        version="${rest%%=*}"
        rest2="${rest#*=}"
        path="${rest2%%=*}"
        if [[ "${rest2}" == *"="* ]]; then
            scope="${rest2#*=}"
        else
            scope="user"
        fi
        json="$(jq -c --arg k "${key}" --arg v "${version}" --arg p "${path}" --arg s "${scope}" \
            '.plugins[$k] = ((.plugins[$k] // []) + [{"scope":$s,"installPath":$p,"version":$v}])' <<<"${json}")"
    done
    printf '%s' "${json}"
}

# codex_state_json <pluginId=version> ... — same idea for the JSON the fake
# Codex's `plugin list --json` reads from a state file.
codex_state_json() {
    local json='{"installed":[]}' spec id version
    for spec in "$@"; do
        id="${spec%%=*}"
        version="${spec#*=}"
        json="$(jq -c --arg id "${id}" --arg v "${version}" '.installed += [{"pluginId":$id,"version":$v}]' <<<"${json}")"
    done
    printf '%s' "${json}"
}

# make_claude_version_stub <bin> <plugin_list_body> <update_cases> writes the
# fake `claude` used by every authoritative-state case: `plugin list` /
# `plugin marketplace list` start from fixture text. Successful installs
# appear in subsequent lists, and `plugin update <key>@cenci` rewrites the caller's
# installed_plugins.json via a plain `printf` of a pre-baked snapshot (see
# claude_meta_json) — never jq — matching real Claude's behavior of updating
# its own active-install record on a successful update. <update_cases> is
# built by the caller (which already knows the meta file path) and spliced
# verbatim into a `case "$2:$3" in ... esac` dispatch, so a scenario with no
# matching arm leaves the meta file completely untouched (used by the
# missing/corrupt-state cases).
# Keep both parentheses on case patterns inside $(cat <<CASE_EOF ...).
# Bash 3.2 otherwise reads a lone ')' as the end of the substitution and
# can exit this suite during parsing with status zero.
make_claude_version_stub() {
    local bin="$1" plugin_list="$2" update_cases="$3"
    printf '%s\n' "${plugin_list}" >"${bin}/claude-list"
    cat >"${bin}/claude" <<EOF
#!/bin/sh
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = list ]; then
    cat "${bin}/claude-list"
elif [ "\${1:-}" = plugin ] && [ "\${2:-}" = install ]; then
    printf '%s\n' "\$3" >>"${bin}/claude-list"
fi
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = marketplace ] && [ "\${3:-}" = list ]; then
    printf 'cenci installed\n'
fi
# Minimal #625/#490 interface-contract guard: this suite is about the
# daemon-restart and authoritative-state (#492) flows, not ref pinning, but a
# regression back to a ref-less \`marketplace add\` must not pass silently
# just because this fake never checked. See make_claude in
# sandbox/tests/lib/installer-clients-lib.sh for the full reference pattern.
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = marketplace ] && [ "\${3:-}" = add ]; then
    case "\${4:-}" in
      *@*) : ;;
      *) printf 'error: plugin marketplace add requires owner/repo@ref (#490)\n' >&2; exit 1 ;;
    esac
fi
case "\${2:-}:\${3:-}" in
${update_cases}
esac
exit 0
EOF
    chmod +x "${bin}/claude"
}

# make_codex_version_stub <bin> <json_state_file> <plugin_list_body>
# <add_cases> [list_json_exit=0] — Codex analog: `plugin list --json` cats the
# current contents of <json_state_file> (letting a test flip, corrupt, or
# delete it independently of `plugin add`); `plugin add <key>@cenci`
# overwrites it via printf per <add_cases>, same no-jq-in-the-stub constraint
# as Claude. <list_json_exit> lets a test simulate the `codex plugin list
# --json` command itself failing (#492 regression 8a), distinct from it
# succeeding but emitting invalid/empty JSON.
make_codex_version_stub() {
    local bin="$1" state_file="$2" plugin_list="$3" add_cases="$4" list_json_exit="${5:-0}"
    printf '%s\n' "${plugin_list}" >"${bin}/codex-list"
    cat >"${bin}/codex" <<EOF
#!/bin/sh
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = list ] && [ "\${3:-}" = --json ]; then
    [ -f "${state_file}" ] && cat "${state_file}"
    exit ${list_json_exit}
fi
if [ "\${1:-}" = plugin ] && [ "\${2:-}" = list ]; then
    cat "${bin}/codex-list"
elif [ "\${1:-}" = plugin ] && [ "\${2:-}" = add ]; then
    grep -Fxq "\$3 installed" "${bin}/codex-list" || printf '%s installed\n' "\$3" >>"${bin}/codex-list"
fi
case "\${2:-}:\${3:-}" in
${add_cases}
esac
exit 0
EOF
    chmod +x "${bin}/codex"
}

echo "install-update.test.sh"

echo "case: update invokes 'daemon restart' on the updated Claude-cache binary, never pkill"
setup_layout happy-claude claude 0
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -qx "daemon restart" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected 'daemon restart' invocation in ${LAYOUT_CALL_LOG}" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if [[ -s "${LAYOUT_PKILL_LOG}" ]]; then
    echo "FAIL: expected pkill/pgrep to never be invoked when 'daemon restart' succeeds" >&2
    cat "${LAYOUT_PKILL_LOG}" >&2
    exit 1
fi
if [[ ! -L "${LAYOUT_HOME}/.local/bin/cenci" ]] ||
    [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${LAYOUT_NEW_BIN}" ]]; then
    echo "FAIL: Claude cache launcher does not point to the updated binary" >&2
    exit 1
fi

echo "case: update invokes 'daemon restart' on the updated Codex-cache binary, never pkill"
setup_layout happy-codex codex 0
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -qx "daemon restart" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected 'daemon restart' invocation (codex cache) in ${LAYOUT_CALL_LOG}" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if [[ -s "${LAYOUT_PKILL_LOG}" ]]; then
    echo "FAIL: expected pkill/pgrep to never be invoked when 'daemon restart' succeeds (codex cache)" >&2
    cat "${LAYOUT_PKILL_LOG}" >&2
    exit 1
fi

# Model the storage API shipped by newer Codex plugins. The installer must
# consume the returned path rather than assume that a binary lives in ROOT/bin.
# The hook suite exercises the real helper and bootstrap, including immutable
# plugin contents; these cases drive the complete installer against that API.
seed_codex_storage_helper() {
    local root="$1"
    mkdir -p "${root}/lib"
    cat >"${root}/lib/codex-bin-dir.sh" <<'EOF'
cenci_codex_bin_dir() {
    [ -z "${PLUGIN_DATA:-}${CLAUDE_PLUGIN_DATA:-}" ] || return 1
    printf '%s/cenci/codex/%s/bin\n' "${XDG_CACHE_HOME:-$HOME/.cache}" "${1##*/}"
}
EOF
}

assert_external_codex_update() {
    if [[ "${UPDATE_EXIT}" -ne 0 ]] ||
        ! grep -qx 'daemon restart' "${LAYOUT_CALL_LOG}" ||
        [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${EXTERNAL_BIN}" ]]; then
        echo 'FAIL: update must restart and link the external Codex binary' >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    [[ ! -e "${STORAGE_ROOT}/bin" ]] || {
        echo 'FAIL: installer wrote into the Codex plugin bundle' >&2
        exit 1
    }
}

echo 'case: update discovers a provisioned external Codex binary and ignores unrelated plugin data'
new_layout codex-external codex
make_client "${LAYOUT_BIN}" codex
STORAGE_ROOT="${LAYOUT_HOME}/.codex/plugins/cache/cenci/cenci-watch/2.0.0"
mkdir -p "${STORAGE_ROOT}/.codex-plugin"
printf '{"name":"cenci-watch","version":"2.0.0"}\n' >"${STORAGE_ROOT}/.codex-plugin/plugin.json"
seed_codex_storage_helper "${STORAGE_ROOT}"
EXTERNAL_BIN="${LAYOUT_HOME}/custom cache/cenci/codex/2.0.0/bin/cenci"
make_cenci "${EXTERNAL_BIN}"
run_update "XDG_CACHE_HOME=${LAYOUT_HOME}/custom cache" \
    "PLUGIN_DATA=${WORK}/unrelated-plugin" "CLAUDE_PLUGIN_DATA=${WORK}/unrelated-legacy-plugin"
assert_external_codex_update

echo 'case: an unavailable update preserves the previous external Codex binary and reports failure'
NEW_STORAGE_ROOT="${LAYOUT_HOME}/.codex/plugins/cache/cenci/cenci-watch/3.0.0"
mkdir -p "${NEW_STORAGE_ROOT}/.codex-plugin"
printf '{"name":"cenci-watch","version":"3.0.0"}\n' >"${NEW_STORAGE_ROOT}/.codex-plugin/plugin.json"
seed_codex_storage_helper "${NEW_STORAGE_ROOT}"
touch -t 200001010000 "${STORAGE_ROOT}/.codex-plugin/plugin.json"
touch -t 200101010000 "${NEW_STORAGE_ROOT}/.codex-plugin/plugin.json"
: >"${LAYOUT_CALL_LOG}"
run_update "XDG_CACHE_HOME=${LAYOUT_HOME}/custom cache"
if [[ "${UPDATE_EXIT}" -eq 0 ]] ||
    ! grep -q 'cenci binary update incomplete' "${WORK}/last-output" ||
    ! grep -qx 'daemon restart' "${LAYOUT_CALL_LOG}" ||
    [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${EXTERNAL_BIN}" ]]; then
    echo 'FAIL: failed update must retain the previous external binary without reporting success' >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo 'case: update provisions the external Codex binary with plugin-data variables cleared'
new_layout codex-external-bootstrap codex
make_client "${LAYOUT_BIN}" codex
STORAGE_ROOT="${LAYOUT_HOME}/.codex/plugins/cache/cenci/cenci-watch/2.0.0"
mkdir -p "${STORAGE_ROOT}/.codex-plugin" "${STORAGE_ROOT}/codex"
printf '{"name":"cenci-watch","version":"2.0.0"}\n' >"${STORAGE_ROOT}/.codex-plugin/plugin.json"
seed_codex_storage_helper "${STORAGE_ROOT}"
EXTERNAL_BIN="${LAYOUT_HOME}/.cache/cenci/codex/2.0.0/bin/cenci"
make_cenci "${WORK}/external-binary-fixture"
cat >"${STORAGE_ROOT}/codex/bootstrap.sh" <<'EOF'
#!/bin/sh
[ -z "${PLUGIN_DATA:-}${CLAUDE_PLUGIN_DATA:-}" ] || exit 1
. "$PLUGIN_ROOT/lib/codex-bin-dir.sh"
bin_dir=$(cenci_codex_bin_dir "$PLUGIN_ROOT") || exit 1
mkdir -p "$bin_dir" || exit 1
cat "$CENCI_TEST_BINARY" >"$bin_dir/cenci" || exit 1
chmod +x "$bin_dir/cenci"
EOF
run_update "CENCI_TEST_BINARY=${WORK}/external-binary-fixture" \
    "PLUGIN_DATA=${WORK}/unrelated-plugin" "CLAUDE_PLUGIN_DATA=${WORK}/unrelated-legacy-plugin"
assert_external_codex_update

echo 'case: a Claude cache with both manifests uses Claude bootstrap and bundle-local storage'
new_layout claude-dual-manifests claude
make_client "${LAYOUT_BIN}" claude
STORAGE_ROOT="${LAYOUT_HOME}/.claude/plugins/cache/cenci/cenci-watch/2.0.0"
mkdir -p "${STORAGE_ROOT}/.claude-plugin" "${STORAGE_ROOT}/.codex-plugin" "${STORAGE_ROOT}/hooks" "${STORAGE_ROOT}/codex"
printf '{"name":"cenci-watch","version":"2.0.0"}\n' >"${STORAGE_ROOT}/.claude-plugin/plugin.json"
cp "${STORAGE_ROOT}/.claude-plugin/plugin.json" "${STORAGE_ROOT}/.codex-plugin/plugin.json"
seed_codex_storage_helper "${STORAGE_ROOT}"
make_cenci "${WORK}/claude-binary-fixture"
cat >"${STORAGE_ROOT}/hooks/bootstrap.sh" <<'EOF'
#!/bin/sh
mkdir -p "$CLAUDE_PLUGIN_ROOT/bin" || exit 1
cat "$CENCI_TEST_BINARY" >"$CLAUDE_PLUGIN_ROOT/bin/cenci" || exit 1
chmod +x "$CLAUDE_PLUGIN_ROOT/bin/cenci"
EOF
printf '#!/bin/sh\nexit 1\n' >"${STORAGE_ROOT}/codex/bootstrap.sh"
run_update "CENCI_TEST_BINARY=${WORK}/claude-binary-fixture"
if [[ "${UPDATE_EXIT}" -ne 0 ]] ||
    [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${STORAGE_ROOT}/bin/cenci" ]]; then
    echo 'FAIL: the cache client must determine bootstrap and binary storage' >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: when 'daemon restart' exits 2 (a binary without the subverb), the installer falls back to a manual pkill/nohup restart"
setup_layout fallback claude 2
run_update
if ! grep -qx "daemon restart" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected the installer to still try 'daemon restart' first" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if ! grep -q '^pkill ' "${LAYOUT_PKILL_LOG}"; then
    echo "FAIL: expected the fallback path to invoke pkill after 'daemon restart' failed" >&2
    cat "${LAYOUT_PKILL_LOG}" >&2
    exit 1
fi
if ! grep -qx "daemon" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected the fallback path to nohup-spawn a bare 'daemon' invocation" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if ! grep -q "restarted cenci with the selected binary" "${WORK}/last-output"; then
    echo "FAIL: expected the fallback restart to report success" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: when 'daemon restart' exits 2 with multi-line stderr (a Go panic), the installer shows every stderr line and still falls back to pkill/nohup"
setup_layout fallback-panic claude 2 0 1 0 'panic: runtime error: invalid memory address\ngoroutine 1 [running]:\nmain.main()\n'
run_update
for line in \
    'panic: runtime error: invalid memory address' \
    'goroutine 1 [running]:' \
    'main.main()'; do
    if ! grep -Fqx "    ${line}" "${WORK}/last-output"; then
        echo "FAIL: expected exit-2 stderr line '${line}' shown indented in the installer output" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
done
if ! grep -q '^pkill ' "${LAYOUT_PKILL_LOG}"; then
    echo "FAIL: expected the exit-2 fallback to still invoke pkill when stderr is shown" >&2
    cat "${LAYOUT_PKILL_LOG}" >&2
    exit 1
fi
if ! grep -qx "daemon" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected the exit-2 fallback to still nohup-spawn a bare 'daemon' invocation" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi

# assert_restart_refused <case-label> asserts the shared shape of a surfaced
# `daemon restart` runtime failure (exit 1): the installer ends non-zero,
# never reaches pkill/pgrep or the nohup-spawned bare `daemon`, never claims
# success, and prints the manual remedy. Reads the current layout/run_update
# globals.
assert_restart_refused() {
    local label="$1"
    if ! grep -qx "daemon restart" "${LAYOUT_CALL_LOG}"; then
        echo "FAIL: (${label}) expected the installer to try 'daemon restart'" >&2
        cat "${LAYOUT_CALL_LOG}" >&2
        exit 1
    fi
    if [[ -s "${LAYOUT_PKILL_LOG}" ]]; then
        echo "FAIL: (${label}) pkill/pgrep must never run after 'daemon restart' exits 1" >&2
        cat "${LAYOUT_PKILL_LOG}" >&2
        exit 1
    fi
    if grep -qx "daemon" "${LAYOUT_CALL_LOG}"; then
        echo "FAIL: (${label}) the installer must not nohup-spawn a bare 'daemon' after 'daemon restart' exits 1" >&2
        cat "${LAYOUT_CALL_LOG}" >&2
        exit 1
    fi
    if [[ "${UPDATE_EXIT}" -eq 0 ]]; then
        echo "FAIL: (${label}) expected a non-zero installer exit (INSTALL_FAILED)" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    if grep -q "restarted cenci with the selected binary" "${WORK}/last-output"; then
        echo "FAIL: (${label}) the installer must not report a successful restart" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    if ! grep -Fq "run: cenci daemon restart" "${WORK}/last-output"; then
        echo "FAIL: (${label}) expected the manual remedy 'run: cenci daemon restart'" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
}

echo "case: when 'daemon restart' exits 1, the installer shows every stderr line, never runs pkill, prints the remedy and fails"
setup_layout restart-fails claude 1 0 1 0 'cenci daemon restart: cannot read the login service state (timed out)\nsecond line of detail\nthird line of detail\n'
run_update
assert_restart_refused "exit 1, multi-line stderr"
for line in \
    'cenci daemon restart: cannot read the login service state (timed out)' \
    'second line of detail' \
    'third line of detail'; do
    if ! grep -Fqx "    ${line}" "${WORK}/last-output"; then
        echo "FAIL: expected stderr line '${line}' shown indented in the installer output" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
done

echo "case: when 'daemon restart' exits 1 with empty stderr, the failure line names the command and its exit status"
setup_layout restart-fails-silent claude 1
run_update
assert_restart_refused "exit 1, empty stderr"
if ! grep -Fq "'${LAYOUT_NEW_BIN} daemon restart'" "${WORK}/last-output"; then
    echo "FAIL: expected the failure line to name '${LAYOUT_NEW_BIN} daemon restart'" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if ! grep -Fq "exit 1" "${WORK}/last-output"; then
    echo "FAIL: expected the failure line to name the exit status 1" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

# run_restart_function <layout-name> <bin-path> runs restart_cenci_daemon (and
# the output helpers and fallback it uses, extracted verbatim from install.sh)
# in a bash subprocess on the layout's mock PATH. update mode only ever passes
# a binary that already passed `[ -x ]`, so the missing/non-executable guard is
# unreachable through a black-box `install.sh update` run. Sets RESTART_EXIT;
# output lands in "${WORK}/last-output".
run_restart_function() {
    local name="$1" bin="$2" script="${WORK}/$1-extract.sh"
    {
        printf 'GREEN= YELLOW= RED= RESET=\n'
        # The line printers live in the library module (#1947); have() stays in install.sh.
        sed -n -e '/^say()/p' -e '/^ok()/p' -e '/^warn()/p' -e '/^fail()/p' "${ROOT}/install/lib/output.sh"
        sed -n -e '/^have()/p' "${ROOT}/install.sh"
        sed -n '/^restart_cenci_daemon() {$/,/^}$/p' "${ROOT}/install.sh"
        sed -n '/^restart_cenci_daemon_fallback() {$/,/^}$/p' "${ROOT}/install.sh"
        # shellcheck disable=SC2016 # "$1" must stay literal: it expands in the generated script
        printf 'set -u\nrestart_cenci_daemon "$1"\n'
    } >"${script}"
    set +e
    env -i PATH="${LAYOUT_BIN}" PKILL_LOG="${LAYOUT_PKILL_LOG}" \
        bash "${script}" "${bin}" >"${WORK}/last-output" 2>&1
    RESTART_EXIT=$?
    set -e
}

assert_unusable_binary_refused() {
    local label="$1"
    if [[ "${RESTART_EXIT}" -eq 0 ]]; then
        echo "FAIL: (${label}) expected restart_cenci_daemon to return non-zero" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    if ! grep -Fq "no usable cenci binary to restart" "${WORK}/last-output"; then
        echo "FAIL: (${label}) expected 'no usable cenci binary to restart'" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    if ! grep -Fq "run: cenci daemon restart" "${WORK}/last-output"; then
        echo "FAIL: (${label}) expected the manual remedy 'run: cenci daemon restart'" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
    if [[ -s "${LAYOUT_PKILL_LOG}" ]]; then
        echo "FAIL: (${label}) pkill/pgrep must never run without a usable binary" >&2
        cat "${LAYOUT_PKILL_LOG}" >&2
        exit 1
    fi
}

echo "case: restart_cenci_daemon with a missing binary fails with the remedy and never runs pkill"
new_layout restart-missing-bin claude
run_restart_function restart-missing-bin "${WORK}/restart-missing-bin/no-such-cenci"
assert_unusable_binary_refused "missing binary"

echo "case: restart_cenci_daemon with a non-executable binary fails with the remedy and never runs pkill"
new_layout restart-noexec-bin claude
printf '#!/bin/sh\nexit 0\n' >"${WORK}/restart-noexec-bin/cenci"
chmod 0644 "${WORK}/restart-noexec-bin/cenci"
run_restart_function restart-noexec-bin "${WORK}/restart-noexec-bin/cenci"
assert_unusable_binary_refused "non-executable binary"

echo "case: host secrets in the parent env never reach the daemon call log or run_update output (regression, #353)"
setup_layout sentinel-secrets claude 0
export OPENAI_API_KEY="sk-test-sentinel-should-not-leak"
export CONTEXT7_API_KEY="ctx7-test-sentinel-should-not-leak"
run_update
unset OPENAI_API_KEY CONTEXT7_API_KEY
[[ "${UPDATE_EXIT}" -eq 0 ]]
assert_not_leaked "sk-test-sentinel-should-not-leak" "${LAYOUT_CALL_LOG}"
assert_not_leaked "sk-test-sentinel-should-not-leak" "${WORK}/last-output"
assert_not_leaked "ctx7-test-sentinel-should-not-leak" "${LAYOUT_CALL_LOG}"
assert_not_leaked "ctx7-test-sentinel-should-not-leak" "${WORK}/last-output"

echo "case: an older binary supporting --all without the Codex hook guard never refreshes running sandboxes"
setup_layout sandbox-old-plugin-refresh claude 0
run_update TEST_OLD_PLUGIN_CLI=1
[[ "${UPDATE_EXIT}" -eq 0 ]]
grep -Fq 'Codex hooks' "${WORK}/last-output"
! grep -q '^sandbox update-plugins --all' "${LAYOUT_CALL_LOG}" || exit 1
! grep -Fq 'Usage of sandbox update-plugins' "${WORK}/last-output" || exit 1
grep -qx 'sandbox update-agent --all --no-build' "${LAYOUT_CALL_LOG}"

echo "case: update refreshes plugins in running sandbox containers via 'sandbox update-plugins --all' (#461)"
setup_layout sandbox-refresh claude 0
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
grep -Fq 'No running sandbox containers to refresh.' "${WORK}/last-output"
! grep -Fq 'refreshed plugins in running sandbox containers' "${WORK}/last-output" || exit 1
if ! grep -qx "sandbox update-plugins --all --require-idle-codex" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected 'sandbox update-plugins --all' invocation in ${LAYOUT_CALL_LOG}" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi

echo "case: a sandbox plugin refresh failure warns but does not fail the update (#461)"
setup_layout sandbox-refresh-fails claude 0 1
run_update
if ! grep -qx "sandbox update-plugins --all --require-idle-codex" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected 'sandbox update-plugins --all' to still be attempted" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if [[ "${UPDATE_EXIT}" -ne 0 ]]; then
    echo "FAIL: a sandbox plugin refresh failure must not fail the update (UPDATE_EXIT=${UPDATE_EXIT})" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if ! grep -q "sandbox update-plugins --all" "${WORK}/last-output"; then
    echo "FAIL: expected the refresh failure to be reported (warned) in the update output" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: when current_cenci_binary can't provision a binary, the sandbox plugin refresh warns instead of failing silently (#461)"
setup_broken_binary_layout no-binary claude
run_update
if ! grep -q "cenci binary not available — skipping running-sandbox plugin refresh; run manually with: cenci sandbox update-plugins --all" "${WORK}/last-output"; then
    echo "FAIL: expected the sandbox plugin refresh to warn when current_cenci_binary fails" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if grep -q "^sandbox update-plugins --all" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected the refresh to never invoke 'sandbox update-plugins --all' without a resolvable binary" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi

echo "case: update refreshes shared agent CLI volumes via 'sandbox update-agent --all' (#709, step_sandbox_update_agents)"
setup_layout agent-refresh claude 0
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -qx "sandbox update-agent --all --no-build" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: agent refresh must respect --no-build in scripted updates" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi

echo "case: a shared agent CLI volume refresh failure warns but does not fail the update (#709)"
setup_layout agent-refresh-fails claude 0 0 1 1
run_update
if ! grep -qx "sandbox update-agent --all --no-build" "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected 'sandbox update-agent --all' to still be attempted" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi
if [[ "${UPDATE_EXIT}" -ne 0 ]]; then
    echo "FAIL: a shared agent CLI volume refresh failure must not fail the update (UPDATE_EXIT=${UPDATE_EXIT})" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if ! grep -q "cenci sandbox update-agent --all" "${WORK}/last-output"; then
    echo "FAIL: expected the refresh failure's manual-command hint to be reported (warned) in the update output" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: when current_cenci_binary can't provision a binary, the shared agent CLI volume refresh warns instead of failing silently (#709)"
setup_broken_binary_layout no-binary-agent-refresh claude
run_update
if ! grep -q "cenci binary not available — skipping shared agent CLI volume refresh; run manually with: cenci sandbox update-agent --all" "${WORK}/last-output"; then
    echo "FAIL: expected the shared agent CLI volume refresh to warn when current_cenci_binary fails" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if grep -q '^sandbox update-agent ' "${LAYOUT_CALL_LOG}"; then
    echo "FAIL: expected the refresh to never invoke 'sandbox update-agent --all' without a resolvable binary" >&2
    cat "${LAYOUT_CALL_LOG}" >&2
    exit 1
fi

# run_prereq_function <name> <function> <selected yes|no> <runtime> <binary> [args...]
# runs one install.sh function (sandbox_step_prereqs or either post-update
# sandbox step, extracted verbatim) in a bash subprocess whose gates are
# stubbed: `selected cenci-sandbox`, `container_runtime`, `current_cenci_binary`
# answer from the arguments (an empty runtime or binary means "none found"),
# `run_bounded` reports a client that supports every flag the steps probe for,
# and `run_refresh` only records the command it was asked to run. The
# subprocess starts with SANDBOX_STEP_CENCI_BIN set to a stale value so a step
# that reuses a previous binary instead of resolving its own shows up. Sets
# PREREQ_EXIT and the PREREQ_OUT / PREREQ_ERR / PREREQ_LOG (the refresh
# command line, if any) / PREREQ_BIN (SANDBOX_STEP_CENCI_BIN afterwards) files.
run_prereq_function() {
    local name="$1" fn="$2" selected="$3" runtime="$4" binary="$5" script="${WORK}/$1-extract.sh"
    shift 5
    PREREQ_OUT="${WORK}/${name}.out"
    PREREQ_ERR="${WORK}/${name}.err"
    PREREQ_LOG="${WORK}/${name}.refresh"
    PREREQ_BIN="${WORK}/${name}.bin"
    : >"${PREREQ_LOG}"
    {
        printf 'GREEN= YELLOW= RED= RESET= PROGRESS= BUILD_IMAGE=yes\n'
        sed -n '/^clear_progress() {$/,/^}$/p' "${ROOT}/install.sh"
        sed -n -e '/^say()/p' -e '/^warn()/p' "${ROOT}/install/lib/output.sh"
        sed -n -e '/^sandbox_step_prereqs() {$/,/^}$/p' \
            -e '/^step_sandbox_refresh_plugins() {$/,/^}$/p' \
            -e '/^step_sandbox_update_agents() {$/,/^}$/p' "${ROOT}/install.sh"
        cat <<'EOF'
selected() { [ "${1:-}" = cenci-sandbox ] && [ "${STUB_SELECTED:-}" = yes ]; }
container_runtime() { [ -n "${STUB_RUNTIME:-}" ] || return 1; printf '%s\n' "${STUB_RUNTIME}"; }
current_cenci_binary() { [ -n "${STUB_BINARY:-}" ] || return 1; printf '%s\n' "${STUB_BINARY}"; }
run_bounded() { printf '  --require-idle-codex\n  --no-build\n'; }
run_refresh() { shift; printf '%s\n' "$*" >>"${REFRESH_LOG}"; }
set -u
SANDBOX_STEP_CENCI_BIN=/stale/cenci
"$@"
rc=$?
printf '%s' "${SANDBOX_STEP_CENCI_BIN-}" >"${BIN_OUT}"
exit "${rc}"
EOF
    } >"${script}"
    if ! grep -q "^${fn}() {\$" "${script}"; then
        echo "FAIL: install.sh defines no ${fn}() function to extract" >&2
        exit 1
    fi
    set +e
    env -i PATH="${LAYOUT_BIN}" STUB_SELECTED="${selected}" STUB_RUNTIME="${runtime}" STUB_BINARY="${binary}" \
        REFRESH_LOG="${PREREQ_LOG}" BIN_OUT="${PREREQ_BIN}" \
        bash "${script}" "${fn}" "$@" >"${PREREQ_OUT}" 2>"${PREREQ_ERR}"
    PREREQ_EXIT=$?
    set -e
}

# prereq_fail <message> — reports a failed prereqs assertion with every
# captured stream of the last run_prereq_function call.
prereq_fail() {
    echo "FAIL: $1 (exit ${PREREQ_EXIT})" >&2
    echo "--- stdout" >&2
    cat "${PREREQ_OUT}" >&2
    echo "--- stderr" >&2
    cat "${PREREQ_ERR}" >&2
    echo "--- refresh command" >&2
    cat "${PREREQ_LOG}" >&2
    exit 1
}

echo "case: sandbox_step_prereqs skips silently when cenci-sandbox is unselected or no runtime exists, warns with the caller's message when no binary exists"
new_layout prereq-steps claude
PREREQ_BINARY="${WORK}/prereq-steps/bin dir/cenci"
PREREQ_SKIP_MESSAGE="skip message supplied by the caller"
for step in step_sandbox_refresh_plugins step_sandbox_update_agents; do
    case "${step}" in
        step_sandbox_refresh_plugins)
            step_warning="cenci binary not available — skipping running-sandbox plugin refresh; run manually with: cenci sandbox update-plugins --all"
            step_invocation="${PREREQ_BINARY} sandbox update-plugins --all --require-idle-codex"
            ;;
        *)
            step_warning="cenci binary not available — skipping shared agent CLI volume refresh; run manually with: cenci sandbox update-agent --all"
            step_invocation="${PREREQ_BINARY} sandbox update-agent --all"
            ;;
    esac

    for gate in unselected no-runtime; do
        if [[ "${gate}" = unselected ]]; then
            run_prereq_function "prereq-${step}-${gate}" "${step}" no docker "${PREREQ_BINARY}"
        else
            run_prereq_function "prereq-${step}-${gate}" "${step}" yes "" "${PREREQ_BINARY}"
        fi
        [[ "${PREREQ_EXIT}" -eq 0 ]] || prereq_fail "${step} (${gate}) must return 0"
        [[ ! -s "${PREREQ_OUT}" && ! -s "${PREREQ_ERR}" ]] || prereq_fail "${step} (${gate}) must print nothing"
        [[ ! -s "${PREREQ_LOG}" ]] || prereq_fail "${step} (${gate}) must not refresh anything"
    done

    run_prereq_function "prereq-${step}-no-binary" "${step}" yes docker ""
    [[ "${PREREQ_EXIT}" -eq 0 ]] || prereq_fail "${step} (no binary) must warn and still return 0"
    grep -Fxq -- "  ! ${step_warning}" "${PREREQ_OUT}" || prereq_fail "${step} (no binary) must warn with its exact skip text"
    [[ ! -s "${PREREQ_LOG}" ]] || prereq_fail "${step} (no binary) must not refresh with a stale or missing binary"

    run_prereq_function "prereq-${step}-ready" "${step}" yes docker "${PREREQ_BINARY}"
    [[ "${PREREQ_EXIT}" -eq 0 ]] || prereq_fail "${step} (ready) must return 0"
    if grep -Fq 'cenci binary not available' "${PREREQ_OUT}"; then prereq_fail "${step} (ready) must not warn"; fi
    grep -Fxq -- "${step_invocation}" "${PREREQ_LOG}" || prereq_fail "${step} (ready) must refresh with the resolved binary (${step_invocation})"
done

# Called directly, the helper reports skip through its status, warns only for a
# missing binary, and hands the binary back through SANDBOX_STEP_CENCI_BIN
# rather than stdout, where a $(...) caller would capture the warning with it.
run_prereq_function prereq-direct-unselected sandbox_step_prereqs no docker "${PREREQ_BINARY}" "${PREREQ_SKIP_MESSAGE}"
[[ "${PREREQ_EXIT}" -ne 0 ]] || prereq_fail "sandbox_step_prereqs (unselected) must tell the caller to skip"
[[ ! -s "${PREREQ_OUT}" && ! -s "${PREREQ_ERR}" ]] || prereq_fail "sandbox_step_prereqs (unselected) must print nothing"

run_prereq_function prereq-direct-no-runtime sandbox_step_prereqs yes "" "${PREREQ_BINARY}" "${PREREQ_SKIP_MESSAGE}"
[[ "${PREREQ_EXIT}" -ne 0 ]] || prereq_fail "sandbox_step_prereqs (no runtime) must tell the caller to skip"
[[ ! -s "${PREREQ_OUT}" && ! -s "${PREREQ_ERR}" ]] || prereq_fail "sandbox_step_prereqs (no runtime) must print nothing"

run_prereq_function prereq-direct-no-binary sandbox_step_prereqs yes docker "" "${PREREQ_SKIP_MESSAGE}"
[[ "${PREREQ_EXIT}" -ne 0 ]] || prereq_fail "sandbox_step_prereqs (no binary) must tell the caller to skip"
grep -Fxq -- "  ! ${PREREQ_SKIP_MESSAGE}" "${PREREQ_OUT}" || prereq_fail "sandbox_step_prereqs (no binary) must warn with the caller's message"
[[ ! -s "${PREREQ_BIN}" ]] || prereq_fail "sandbox_step_prereqs (no binary) must not leave a stale binary behind"

run_prereq_function prereq-direct-ready sandbox_step_prereqs yes docker "${PREREQ_BINARY}" "${PREREQ_SKIP_MESSAGE}"
[[ "${PREREQ_EXIT}" -eq 0 ]] || prereq_fail "sandbox_step_prereqs (ready) must return 0"
[[ ! -s "${PREREQ_OUT}" ]] || prereq_fail "sandbox_step_prereqs (ready) must print nothing to stdout"
[[ "$(cat "${PREREQ_BIN}")" = "${PREREQ_BINARY}" ]] || prereq_fail "sandbox_step_prereqs (ready) must expose the binary through SANDBOX_STEP_CENCI_BIN"

echo "case: Claude real transition — authoritative state moves 1.0.0 -> 2.0.0 despite coexisting caches with a misleading mtime (#492 regression 1)"
new_layout claude-coexist claude
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
seed_watch_cache "${LAYOUT_HOME}" claude 2.0.0
seed_watch_cache "${LAYOUT_HOME}" claude 1.0.0
# The old (1.0.0) manifest gets an equal/newer mtime than the new (2.0.0) one
# without ever touching 2.0.0 (the winner) — the fixture must not force the
# old mtime heuristic to point at the correct answer.
touch -r "${CACHE_DIR}/2.0.0/.claude-plugin/plugin.json" "${CACHE_DIR}/1.0.0/.claude-plugin/plugin.json"
META="$(claude_meta_file "${LAYOUT_HOME}")"
printf '%s\n' "$(claude_meta_json "cenci-watch@cenci=1.0.0=${CACHE_DIR}/1.0.0")" >"${META}"
AFTER_JSON="$(claude_meta_json "cenci-watch@cenci=2.0.0=${CACHE_DIR}/2.0.0")"
UPDATE_CASES=$(cat <<CASE_EOF
(update:cenci-watch@cenci)
    printf '%s\n' '${AFTER_JSON}' > "${META}"
    ;;
CASE_EOF
)
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" "${UPDATE_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch 1.0.0 → 2.0.0' "${WORK}/last-output"; then
    echo "FAIL: expected 'Claude: cenci-watch 1.0.0 → 2.0.0' despite coexisting 1.0.0/2.0.0 caches" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${CACHE_DIR}/2.0.0/bin/cenci" ]]; then
    echo "FAIL: update reported 2.0.0 but linked the old Claude binary" >&2
    exit 1
fi
# This layout's plugin list reports only cenci-watch. Reconciliation must add
# both missing components instead of treating update as a no-op for
# partially-installed stacks.
if ! grep -q 'Claude: cenci installed$' "${WORK}/last-output" || \
    ! grep -q 'Claude: cenci-sandbox installed$' "${WORK}/last-output"; then
    echo "FAIL: expected update to repair the missing cenci and cenci-sandbox plugins" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: Codex real transition — authoritative state and linked binary move 1.0.0 -> 2.0.0 despite tied cache timestamps"
new_layout codex-transition codex
seed_watch_cache "${LAYOUT_HOME}" codex 1.0.0
seed_watch_cache "${LAYOUT_HOME}" codex 2.0.0
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" codex)"
touch -r "${CACHE_DIR}/1.0.0/.codex-plugin/plugin.json" "${CACHE_DIR}/2.0.0/.codex-plugin/plugin.json"
STATE_FILE="${WORK}/codex-transition/codex-state.json"
printf '%s\n' "$(codex_state_json "cenci-watch@cenci=1.0.0")" >"${STATE_FILE}"
ADD_CASES=$(cat <<CASE_EOF
(add:cenci-watch@cenci)
    printf '%s\n' '$(codex_state_json "cenci-watch@cenci=2.0.0")' > "${STATE_FILE}"
    ;;
CASE_EOF
)
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-watch@cenci installed" "${ADD_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-watch 1.0.0 → 2.0.0' "${WORK}/last-output"; then
    echo "FAIL: expected 'Codex: cenci-watch 1.0.0 → 2.0.0' in the update output" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${CACHE_DIR}/2.0.0/bin/cenci" ]]; then
    echo "FAIL: update reported 2.0.0 but linked the old Codex binary" >&2
    exit 1
fi

echo "case: dual-client update uses the newer active version, ignoring foreign and inactive caches"
new_layout dual-active claude
seed_watch_cache "${LAYOUT_HOME}" claude 2.9.0
seed_watch_cache "${LAYOUT_HOME}" codex 2.10.0
seed_watch_cache "${LAYOUT_HOME}" codex 9.0.0
META="$(claude_meta_file "${LAYOUT_HOME}")"
CLAUDE_CACHE="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
CODEX_CACHE="$(watch_cache_dir "${LAYOUT_HOME}" codex)"
printf '%s\n' "$(claude_meta_json "cenci-watch@cenci=2.9.0=${CLAUDE_CACHE}/2.9.0")" >"${META}"
make_claude_version_stub "${LAYOUT_BIN}" 'cenci-watch@cenci' ''
STATE_FILE="${WORK}/dual-active/codex-state.json"
printf '%s\n' "$(codex_state_json 'cenci-watch@cenci=2.10.0')" >"${STATE_FILE}"
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" 'cenci-watch@cenci installed' ''
FOREIGN_ROOT="${LAYOUT_HOME}/.claude/plugins/cache/foreign/cenci-watch/99.0.0"
make_cenci "${FOREIGN_ROOT}/bin/cenci"
mkdir -p "${FOREIGN_ROOT}/.claude-plugin"
printf '%s\n' '{"version":"99.0.0"}' >"${FOREIGN_ROOT}/.claude-plugin/plugin.json"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
[[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" == "${CODEX_CACHE}/2.10.0/bin/cenci" ]]

echo "case: missing active binary preserves a fallback but fails the update visibly"
new_layout active-unavailable claude
seed_watch_cache "${LAYOUT_HOME}" claude 1.0.0
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
META="$(claude_meta_file "${LAYOUT_HOME}")"
printf '%s\n' "$(claude_meta_json "cenci-watch@cenci=2.0.0=${CACHE_DIR}/2.0.0")" >"${META}"
make_claude_version_stub "${LAYOUT_BIN}" 'cenci-watch@cenci' ''
run_update
[[ "${UPDATE_EXIT}" -ne 0 ]]
grep -q 'cenci binary update incomplete' "${WORK}/last-output"
[[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" == "${CACHE_DIR}/1.0.0/bin/cenci" ]]

echo "case: macOS relinks an already-provisioned active binary"
setup_layout macos-active claude 0
rm "${LAYOUT_BIN}/uname"
cat >"${LAYOUT_BIN}/uname" <<'EOF'
#!/bin/sh
case "$1" in
    -s) echo Darwin ;;
    -m) echo arm64 ;;
    *) exit 1 ;;
esac
EOF
chmod +x "${LAYOUT_BIN}/uname"
mkdir -p "${LAYOUT_HOME}/.local/bin"
ln -s /old/cenci "${LAYOUT_HOME}/.local/bin/cenci"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if [[ "$(readlink "${LAYOUT_HOME}/.local/bin/cenci")" != "${LAYOUT_NEW_BIN}" ]]; then
    echo "FAIL: macOS update left the old host launcher in place" >&2
    exit 1
fi

echo "case: Claude true no-op — authoritative state is 2.0.0 before and after (#492 regression 3, Claude)"
new_layout claude-noop claude
seed_watch_cache "${LAYOUT_HOME}" claude 2.0.0
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
META="$(claude_meta_file "${LAYOUT_HOME}")"
STATE_JSON="$(claude_meta_json "cenci-watch@cenci=2.0.0=${CACHE_DIR}/2.0.0")"
printf '%s\n' "${STATE_JSON}" >"${META}"
UPDATE_CASES=$(cat <<CASE_EOF
(update:cenci-watch@cenci)
    printf '%s\n' '${STATE_JSON}' > "${META}"
    ;;
CASE_EOF
)
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" "${UPDATE_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch 2.0.0 (already up to date)' "${WORK}/last-output"; then
    echo "FAIL: expected 'Claude: cenci-watch 2.0.0 (already up to date)' for a true no-op" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: Codex true no-op — authoritative state is 2.0.0 before and after (#492 regression 3, Codex)"
new_layout codex-noop codex
seed_watch_cache "${LAYOUT_HOME}" codex 2.0.0
STATE_FILE="${WORK}/codex-noop/codex-state.json"
STATE_JSON="$(codex_state_json "cenci-watch@cenci=2.0.0")"
printf '%s\n' "${STATE_JSON}" >"${STATE_FILE}"
ADD_CASES=$(cat <<CASE_EOF
(add:cenci-watch@cenci)
    printf '%s\n' '${STATE_JSON}' > "${STATE_FILE}"
    ;;
CASE_EOF
)
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-watch@cenci installed" "${ADD_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-watch 2.0.0 (already up to date)' "${WORK}/last-output"; then
    echo "FAIL: expected 'Codex: cenci-watch 2.0.0 (already up to date)' for a true no-op" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: update output reports 'updated to <version>' when no authoritative record existed before the update"
new_layout claude-fresh-record claude
seed_watch_cache "${LAYOUT_HOME}" claude 2.0.0
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
META="$(claude_meta_file "${LAYOUT_HOME}")"
rm -f "${META}"
AFTER_JSON="$(claude_meta_json "cenci-watch@cenci=2.0.0=${CACHE_DIR}/2.0.0")"
UPDATE_CASES=$(cat <<CASE_EOF
(update:cenci-watch@cenci)
    printf '%s\n' '${AFTER_JSON}' > "${META}"
    ;;
CASE_EOF
)
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" "${UPDATE_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch updated to 2.0.0' "${WORK}/last-output"; then
    echo "FAIL: expected 'Claude: cenci-watch updated to 2.0.0' when no prior authoritative record existed" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: update succeeds despite a corrupt installed_plugins.json — falls back to the plain 'updated' wording (#492 regression 4a)"
new_layout claude-corrupt-meta claude
seed_watch_cache "${LAYOUT_HOME}" claude 1.0.0
META="$(claude_meta_file "${LAYOUT_HOME}")"
printf 'not json {\n' >"${META}"
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" ""
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch updated$' "${WORK}/last-output"; then
    echo "FAIL: expected the bare 'Claude: cenci-watch updated' fallback with a corrupt installed_plugins.json" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if ! grep -Fq 'not json {' "${META}"; then
    echo "FAIL: expected the corrupt installed_plugins.json to remain unreadable (before and after)" >&2
    exit 1
fi

echo "case: update succeeds when jq is absent from PATH — falls back to the plain 'updated' wording (#492 regression 4b, jq-absent guard)"
new_layout claude-no-jq claude no
seed_watch_cache "${LAYOUT_HOME}" claude 1.0.0
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
META="$(claude_meta_file "${LAYOUT_HOME}")"
printf '%s\n' "$(claude_meta_json "cenci-watch@cenci=1.0.0=${CACHE_DIR}/1.0.0")" >"${META}"
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" ""
if [[ -e "${LAYOUT_BIN}/jq" ]]; then
    echo "FAIL: test setup error — jq must be absent from the mock PATH for this case" >&2
    exit 1
fi
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch updated$' "${WORK}/last-output"; then
    echo "FAIL: expected the bare 'Claude: cenci-watch updated' fallback when jq is unavailable" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: exact <plugin>@cenci identity — a foreign marketplace and a similarly-named plugin never influence version resolution, and 'cenci' never resolves to cenci-watch's version (#492 regression 5)"
new_layout claude-identity claude
seed_watch_cache "${LAYOUT_HOME}" claude 2.0.0
META="$(claude_meta_file "${LAYOUT_HOME}")"
STATE_JSON="$(claude_meta_json \
    "cenci@cenci=3.0.0=/fake/cache/cenci/3.0.0" \
    "cenci-watch@cenci=2.0.0=/fake/cache/cenci-watch/2.0.0" \
    "cenci-sandbox@cenci=1.5.0=/fake/cache/cenci-sandbox/1.5.0" \
    "cenci-watch@other=9.9.9=/fake/other-cache/cenci-watch/9.9.9" \
    "cenci-watch-extra@cenci=8.8.8=/fake/cache/cenci-watch-extra/8.8.8")"
printf '%s\n' "${STATE_JSON}" >"${META}"
PLUGIN_LIST=$'cenci@cenci\ncenci-watch@cenci\ncenci-sandbox@cenci'
UPDATE_CASES=$(cat <<CASE_EOF
(update:cenci@cenci)
    printf '%s\n' '${STATE_JSON}' > "${META}"
    ;;
(update:cenci-watch@cenci)
    printf '%s\n' '${STATE_JSON}' > "${META}"
    ;;
(update:cenci-sandbox@cenci)
    printf '%s\n' '${STATE_JSON}' > "${META}"
    ;;
CASE_EOF
)
make_claude_version_stub "${LAYOUT_BIN}" "${PLUGIN_LIST}" "${UPDATE_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
for line in \
    'Claude: cenci 3.0.0 (already up to date)' \
    'Claude: cenci-watch 2.0.0 (already up to date)' \
    'Claude: cenci-sandbox 1.5.0 (already up to date)'; do
    if ! grep -Fq "${line}" "${WORK}/last-output"; then
        echo "FAIL: expected '${line}' in the update output" >&2
        cat "${WORK}/last-output" >&2
        exit 1
    fi
done
assert_not_leaked "9.9.9" "${WORK}/last-output"
assert_not_leaked "8.8.8" "${WORK}/last-output"

echo "case: claude_plugin_version prefers the 'user'-scope record when multiple coexist for one key, not the first array element (#492 regression 6, scope-preference)"
new_layout claude-scope-pref claude
seed_watch_cache "${LAYOUT_HOME}" claude 2.0.0
META="$(claude_meta_file "${LAYOUT_HOME}")"
# Order deliberately puts the non-"user" record first and the "user" record
# last, so a naive "first record wins" implementation would report 9.9.9
# (the "project"-scope record) as the old version instead of the correct
# "user"-scope 1.0.0.
STATE_JSON="$(claude_meta_json \
    "cenci-watch@cenci=9.9.9=/fake/cache/cenci-watch/9.9.9=project" \
    "cenci-watch@cenci=1.0.0=/fake/cache/cenci-watch/1.0.0=user")"
printf '%s\n' "${STATE_JSON}" >"${META}"
AFTER_JSON="$(claude_meta_json "cenci-watch@cenci=2.0.0=/fake/cache/cenci-watch/2.0.0=user")"
UPDATE_CASES=$(cat <<CASE_EOF
(update:cenci-watch@cenci)
    printf '%s\n' '${AFTER_JSON}' > "${META}"
    ;;
CASE_EOF
)
make_claude_version_stub "${LAYOUT_BIN}" "cenci-watch@cenci" "${UPDATE_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Claude: cenci-watch 1.0.0 → 2.0.0' "${WORK}/last-output"; then
    echo "FAIL: expected claude_plugin_version to prefer the 'user'-scope record (1.0.0), not the first array element ('project' scope, 9.9.9)" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
assert_not_leaked "9.9.9" "${WORK}/last-output"

echo "case: Codex real transition — authoritative state moves 1.0.0 -> 2.0.0 for cenci-sandbox (#492 regression 7, resolver genericity)"
new_layout codex-sandbox-transition codex
seed_watch_cache "${LAYOUT_HOME}" codex 1.0.0
STATE_FILE="${WORK}/codex-sandbox-transition/codex-state.json"
printf '%s\n' "$(codex_state_json "cenci-sandbox@cenci=1.0.0")" >"${STATE_FILE}"
ADD_CASES=$(cat <<CASE_EOF
(add:cenci-sandbox@cenci)
    printf '%s\n' '$(codex_state_json "cenci-sandbox@cenci=2.0.0")' > "${STATE_FILE}"
    ;;
CASE_EOF
)
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-sandbox@cenci installed" "${ADD_CASES}"
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-sandbox 1.0.0 → 2.0.0' "${WORK}/last-output"; then
    echo "FAIL: expected 'Codex: cenci-sandbox 1.0.0 → 2.0.0' in the update output (resolver must be generic across plugins, not cenci-watch-specific)" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: Codex update succeeds when 'codex plugin list --json' itself fails — falls back to the plain 'updated' wording (#492 regression 8a, codex command-failure guard)"
new_layout codex-list-fails codex
seed_watch_cache "${LAYOUT_HOME}" codex 1.0.0
# STATE_FILE deliberately never created: the stub's --json branch exits
# non-zero instead of emitting any state, exercising codex_plugin_version's
# `codex plugin list --json ... || return 0` guard rather than its
# invalid-JSON guard (covered separately below).
STATE_FILE="${WORK}/codex-list-fails/codex-state.json"
ADD_CASES=$(cat <<CASE_EOF
(add:cenci-watch@cenci)
    printf '%s\n' '$(codex_state_json "cenci-watch@cenci=2.0.0")' > "${STATE_FILE}"
    ;;
CASE_EOF
)
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-watch@cenci installed" "${ADD_CASES}" 1
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-watch updated$' "${WORK}/last-output"; then
    echo "FAIL: expected the bare 'Codex: cenci-watch updated' fallback when 'codex plugin list --json' fails" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

echo "case: Codex update succeeds despite a corrupt state file — falls back to the plain 'updated' wording (#492 regression 8b, codex invalid-JSON guard)"
new_layout codex-corrupt-state codex
seed_watch_cache "${LAYOUT_HOME}" codex 1.0.0
STATE_FILE="${WORK}/codex-corrupt-state/codex-state.json"
printf 'not json {\n' >"${STATE_FILE}"
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-watch@cenci installed" ""
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-watch updated$' "${WORK}/last-output"; then
    echo "FAIL: expected the bare 'Codex: cenci-watch updated' fallback with a corrupt codex state file" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi
if ! grep -Fq 'not json {' "${STATE_FILE}"; then
    echo "FAIL: expected the corrupt codex state file to remain unreadable (before and after)" >&2
    exit 1
fi

echo "case: Codex update succeeds when jq is absent from PATH — falls back to the plain 'updated' wording (#492 regression 8c, codex jq-absent guard)"
new_layout codex-no-jq codex no
seed_watch_cache "${LAYOUT_HOME}" codex 1.0.0
STATE_FILE="${WORK}/codex-no-jq/codex-state.json"
printf '%s\n' "$(codex_state_json "cenci-watch@cenci=1.0.0")" >"${STATE_FILE}"
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" "cenci-watch@cenci installed" ""
if [[ -e "${LAYOUT_BIN}/jq" ]]; then
    echo "FAIL: test setup error — jq must be absent from the mock PATH for this case" >&2
    exit 1
fi
run_update
[[ "${UPDATE_EXIT}" -eq 0 ]]
if ! grep -q 'Codex: cenci-watch updated$' "${WORK}/last-output"; then
    echo "FAIL: expected the bare 'Codex: cenci-watch updated' fallback when jq is unavailable (codex path)" >&2
    cat "${WORK}/last-output" >&2
    exit 1
fi

# ---------------------------------------------------------------------------
echo "case: a terminal update groups plugin versions by client and keeps child diagnostics"
new_layout terminal-dual claude
for client in claude codex; do seed_watch_cache "${LAYOUT_HOME}" "${client}" 2.0.0; done
CACHE_DIR="$(watch_cache_dir "${LAYOUT_HOME}" claude)"
META="$(claude_meta_file "${LAYOUT_HOME}")"
claude_meta_json "cenci-watch@cenci=1.0.0=${CACHE_DIR}/1.0.0" >"${META}"
AFTER_JSON="$(claude_meta_json "cenci-watch@cenci=2.0.0=${CACHE_DIR}/2.0.0")"
make_claude_version_stub "${LAYOUT_BIN}" $'cenci@cenci\ncenci-watch@cenci\ncenci-sandbox@cenci' \
    "update:cenci-watch@cenci) printf '%s\\n' '${AFTER_JSON}' > '${META}' ;;"
STATE_FILE="${WORK}/terminal-dual/codex.json"
codex_state_json "cenci-watch@cenci=2.0.0" >"${STATE_FILE}"
make_codex_version_stub "${LAYOUT_BIN}" "${STATE_FILE}" $'cenci@cenci installed\ncenci-watch@cenci installed\ncenci-sandbox@cenci installed' ''
run_installer_pty update ""
[[ "${PTY_EXIT}" -eq 0 ]]
grep -Eq 'Plugin +Claude Code +Codex' "${WORK}/last-output"
grep -Eq 'Watch .*1\.0\.0 → 2\.0\.0 +2\.0\.0 .*current' "${WORK}/last-output"
grep -Fq 'No running sandbox containers to refresh.' "${WORK}/last-output"
grep -Fq 'Skipping pinned agent.' "${WORK}/last-output"
! grep -Eq 'already up to date|refreshed plugins in running sandbox containers' "${WORK}/last-output" || exit 1

echo "case: a 32-column update keeps each client status and recovery command readable"
TEST_COLS=32 run_installer_pty update ""
[[ "${PTY_EXIT}" -eq 0 ]]
python3 - "${WORK}/last-output" <<'PY'
import re, sys
data = re.sub(rb"\033\[[0-9;?]*[a-zA-Z]", b"", open(sys.argv[1], "rb").read()).decode()
lines = [line.rstrip() for line in data.splitlines()]
assert sum("current" in line for line in lines) == 2, lines
assert any("cenci sandbox build" in line for line in lines), lines
assert "No running sandbox containers to refresh." in " ".join(" ".join(lines).split())
assert any("Hooks healthy" in line for line in lines), lines
too_wide = [line for line in lines if len(line) > 32]
assert not too_wide, too_wide
PY

# The installed binary checks image freshness AFTER the plugin refresh.
# A routine update must finish even with a stale image and no input.
for freshness in 0 1; do
    echo "case: a terminal update needs no input (build --check exit ${freshness})"
    setup_layout "check-update-${freshness}" claude 0 0 "${freshness}"
    run_installer_pty update ""
    [[ "${PTY_EXIT}" -eq 0 ]]
    grep -qx "sandbox build --check" "${LAYOUT_CALL_LOG}"
    ! grep -qx "sandbox build" "${LAYOUT_CALL_LOG}" || exit 1
    grep -qx "daemon restart" "${LAYOUT_CALL_LOG}"
    grep -qx "sandbox update-plugins --all --require-idle-codex" "${LAYOUT_CALL_LOG}"
    grep -qx "sandbox update-agent --all --no-build" "${LAYOUT_CALL_LOG}"
    grep -q "Update complete" "${WORK}/last-output"
    if grep -Eq 'Build the sandbox container|\[Y/n\]|\[y/N\]|Try it out|sudo ln' "${WORK}/last-output"; then
        echo "FAIL: unexpected setup prompts on update" >&2
        exit 1
    fi
    if [[ "${freshness}" == 0 ]]; then
        ! grep -Fq 'cenci sandbox build' "${WORK}/last-output" || exit 1
    else
        grep -Fq 'cenci sandbox build' "${WORK}/last-output"
    fi

    echo "case: Enter accepts build-if-needed on install (build --check exit ${freshness})"
    setup_layout "check-install-${freshness}" claude 0 0 "${freshness}"
    run_installer_pty install '\n'
    [[ "${PTY_EXIT}" -eq 0 ]]
    grep -q 'Build sandbox' "${WORK}/last-output"
    grep -qx "daemon install-service" "${LAYOUT_CALL_LOG}"
    grep -qx "sandbox build --check" "${LAYOUT_CALL_LOG}"
    if [[ "${freshness}" == 0 ]]; then
        ! grep -qx 'sandbox build' "${LAYOUT_CALL_LOG}" || exit 1
    else
        grep -qx 'sandbox build' "${LAYOUT_CALL_LOG}"
    fi
done

echo "case: Space disables the image build before applying the install"
setup_layout build-off claude 0
run_installer_pty install ' \n'
[[ "${PTY_EXIT}" -eq 0 && -L "${LAYOUT_HOME}/.local/bin/cn" ]]
! grep -q '^sandbox build' "${LAYOUT_CALL_LOG}" || exit 1

echo "case: the service choice only appears when it could enable login"
setup_layout login-skip claude 0
run_installer_pty install ' \n' --no-build
[[ "${PTY_EXIT}" -eq 0 ]]
grep -q 'Start daemon at login' "${WORK}/last-output"
! grep -qx 'daemon install-service' "${LAYOUT_CALL_LOG}" || exit 1
for service in enabled disabled unsupported; do
    setup_layout "login-${service}" claude 0
    TEST_SERVICE_STATUS="${service}" run_installer_pty install '\n' --no-build
    [[ "${PTY_EXIT}" -eq 0 ]]
    ! grep -q 'Start daemon at login' "${WORK}/last-output" || exit 1
    ! grep -qx 'daemon install-service' "${LAYOUT_CALL_LOG}" || exit 1
done

echo "case: terminal refresh failures keep both remedies without failing the update"
setup_layout refresh-warnings claude 0 1 0 1
run_installer_pty update ""
[[ "${PTY_EXIT}" -eq 0 ]]
grep -Fq 'cenci sandbox update-plugins --all' "${WORK}/last-output"
grep -Fq 'cenci sandbox update-agent --all' "${WORK}/last-output"
grep -Fq 'Update complete' "${WORK}/last-output"

echo "case: the explicit update flags still force and skip the image build"
setup_layout force-build claude 0 0 0
run_installer_pty update "" --build
[[ "${PTY_EXIT}" -eq 0 ]]
grep -qx 'sandbox build' "${LAYOUT_CALL_LOG}"
grep -qx 'sandbox update-agent --all' "${LAYOUT_CALL_LOG}"
setup_layout skip-build claude 0
run_installer_pty update "" --no-build
[[ "${PTY_EXIT}" -eq 0 ]]
! grep -q '^sandbox build' "${LAYOUT_CALL_LOG}" || exit 1
grep -qx 'sandbox update-agent --all --no-build' "${LAYOUT_CALL_LOG}"

echo "case: an older Watch binary never retries without the build restriction or leaks usage"
for output_mode in terminal scripted; do
    setup_layout "old-agent-${output_mode}" claude 0
    if [[ "${output_mode}" == terminal ]]; then
        TEST_OLD_AGENT_CLI=1 run_installer_pty update ""
        [[ "${PTY_EXIT}" -eq 0 ]]
    else
        run_update TEST_OLD_AGENT_CLI=1
        [[ "${UPDATE_EXIT}" -eq 0 ]]
    fi
    ! grep -qx 'sandbox update-agent --all' "${LAYOUT_CALL_LOG}" || exit 1
    ! grep -Eq 'OpenCode|Usage of sandbox|flag provided but not defined' "${WORK}/last-output" || exit 1
    grep -Fq 'cenci sandbox update-agent --all' "${WORK}/last-output"
done

echo "case: a failed terminal update keeps the error, remedy and nonzero status"
setup_layout restart-error-tty claude 1 0 0 0 'login service unreachable'
run_installer_pty update ""
[[ "${PTY_EXIT}" -eq 1 ]]
grep -Fq 'login service unreachable' "${WORK}/last-output"
grep -Fq 'cenci daemon restart' "${WORK}/last-output"
grep -Fq 'Update incomplete' "${WORK}/last-output"
! grep -Fq 'Update complete' "${WORK}/last-output" || exit 1

echo "passed: daemon restart and fallback, authoritative plugin versions, sandbox refresh, terminal setup and non-prompting updates"
