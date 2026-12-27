#!/usr/bin/env bash
# End-to-end regressions for client detection and client-aware installer output.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/mock-bin.sh
source "${ROOT}/sandbox/tests/lib/mock-bin.sh"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/installer-clients-lib.sh
source "${ROOT}/sandbox/tests/lib/installer-clients-lib.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

make_common_tools() {
    local bin="$1"
    link_tools "${bin}" bash cat touch uname grep git mkdir dirname ln readlink sleep pkill pgrep nohup chmod sed head tail cut tr rm mktemp jq mv sort cp cmp sha256sum
    mock_ps_idle "${bin}"
    mock_docker "${bin}" full
    mock_curl "${bin}" generic
    # cosign mock: ambient like git/curl for every doctor-relevant and
    # update-mode setup path (#700), since promoting doctor's cosign check
    # from optional to required, plus the new update-mode bootstrap's own
    # hard cosign requirement, would otherwise fail nearly every existing
    # doctor/update case — none of which previously planted a cosign mock.
    # Default "pass" mode (mock_cosign verify, from lib/mock-bin.sh).
    # A case that needs cosign genuinely absent must `rm -f "${bin}/cosign"`
    # after calling make_common_tools, not merely skip a call that no longer
    # needs skipping.
    mock_cosign "${bin}" verify
}

echo "installer-clients.test.sh"

echo "case: image builds no longer select or bake agent CLIs"
prepare_cache_cenci "${WORK}/build-default/home" claude
run_case build-default dual --build
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "cenci sandbox build"
assert_not_contains "${CASE_CALLS}" "--agents"

echo "case: the removed installer --agents option is rejected"
prepare_cache_cenci "${WORK}/agents-removed/home" claude
run_case agents-removed dual --build --agents claude
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "unknown option '--agents'"
assert_not_contains "${CASE_CALLS}" "cenci sandbox build"

echo "case: a stale cenci-sand symlink is repointed at cenci, never recreated"
name=stale-sand
mkdir -p "${WORK}/${name}/home/.local/bin"
ln -s /nonexistent/old-cenci-sand "${WORK}/${name}/home/.local/bin/cenci-sand"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
[[ -L "${CASE_HOME}/.local/bin/cenci-sand" ]]
[[ "$(readlink "${CASE_HOME}/.local/bin/cenci-sand")" == "${CASE_HOME}/.local/bin/cenci" ]]
assert_contains "${CASE_OUTPUT}" "cenci-sand is deprecated"

echo "case: dual-client installs independently and exposes the cn launcher"
run_case dual dual
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"
assert_contains "${CASE_CALLS}" "codex plugin add cenci@cenci"
[[ -L "${CASE_HOME}/.local/bin/cn" ]]
[[ ! -e "${CASE_HOME}/.local/bin/cenci-sand" ]]
[[ ! -e "${CASE_HOME}/.local/bin/sb" ]]
[[ ! -e "${CASE_HOME}/.local/bin/codex-sand" ]]
assert_cenci_installer_utility
# Codex 0.177 lists an installed plugin as `installed, enabled`. The final
# inventory must confirm it instead of failing the whole install.
for p in cenci cenci-watch cenci-sandbox; do
    assert_contains "${CASE_OUTPUT}" "✓ Codex: ${p} installed"
done
assert_not_contains "${CASE_OUTPUT}" "could not confirm"
assert_not_contains "${CASE_OUTPUT}" "Some steps failed"

echo "case: doctor reports Codex plugins from the status-column listing, and never a 'not installed' row as installed"
invoke_doctor dual
[[ "${DOCTOR_EXIT}" -eq 0 ]]
for p in cenci cenci-watch cenci-sandbox; do
    assert_contains "${DOCTOR_OUTPUT}" "✓ Codex: ${p}"
    assert_not_contains "${DOCTOR_OUTPUT}" "Codex: ${p} not installed"
done
# The marketplace stays registered, so Codex still lists the removed plugin, as `not installed`.
rm "${WORK}/dual/codex-installed-cenci-watch"
invoke_doctor dual
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! Codex: cenci-watch not installed"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ Codex: cenci-watch"
assert_contains "${DOCTOR_OUTPUT}" "✓ Codex: cenci-sandbox"

seed_codex_hook() {
    local name="$1" plugin="$2" base="${3:-${WORK}/$1/home/.codex}"
    PINNED_HOOK="${base}/plugins/cache/cenci/${plugin}/0.9.0/codex/trusted.sh"
    mkdir -p "${PINNED_HOOK%/*}"
    printf '%s\n' '#!/bin/sh' 'echo original-hook' >"${PINNED_HOOK}"
    chmod +x "${PINNED_HOOK}"
    printf '{}\n' >"${PINNED_HOOK%/*}/hooks.json"
    printf 'watch/v0.9.0' >"${WORK}/${name}/codex-marketplace"
    : >"${WORK}/${name}/codex-installed-${plugin}"
}

echo "case: a running Codex client or an inconclusive process check preserves the exact trusted hook before either marketplace changes"
for mode in running desktop truncated failed empty partial malformed; do
    name="codex-hook-${mode}"
    seed_codex_hook "${name}" cenci
    TEST_CODEX_PS="${mode}" run_case "${name}" dual --no-build update
    [[ "${CASE_EXIT}" -eq 1 ]]
    assert_contains "${CASE_OUTPUT}" 'cenci update'
    case "${mode}" in
        running|desktop|truncated) assert_contains "${CASE_OUTPUT}" 'Codex is running' ;;
        *) assert_contains "${CASE_OUTPUT}" 'cannot verify whether hooks are in use' ;;
    esac
    assert_not_contains "${CASE_CALLS}" 'plugin marketplace remove'
    assert_not_contains "${CASE_CALLS}" 'plugin marketplace add'
    assert_not_contains "${CASE_CALLS}" 'plugin add '
    assert_not_contains "${CASE_CALLS}" 'cenci daemon restart'
    [[ ! -L "${PINNED_HOOK}" && -x "${PINNED_HOOK}" && "$("${PINNED_HOOK}")" = original-hook ]]
done

# --- Supply chain: an already-registered marketplace is removed and
# re-added at the resolved ref rather than merely refreshed in place (#625,
# Q4) — the deterministic remove+re-add contract, since neither client's
# in-place `add`/`update`/`upgrade` semantics for repointing an existing
# registration to a different ref are verified.

echo "case: an already-registered marketplace at a different ref is removed then re-added at the resolved ref, for both clients (#625, Q4)"
name=already-registered-different-ref
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
make_codex "${bin}"
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
printf 'main' >"${case_dir}/claude-marketplace"
printf 'main' >"${case_dir}/codex-marketplace"
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
    CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
    bash "${ROOT}/install.sh" --yes --no-build --ref watch/v9.9.9 >"${output}" 2>&1
already_registered_exit=$?
set -e
[[ "${already_registered_exit}" -eq 0 ]]
assert_before "${calls}" "claude plugin marketplace remove cenci" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"
assert_before "${calls}" "codex plugin marketplace remove cenci" "codex plugin marketplace add matteobortolazzo/cenci --ref watch/v9.9.9"
assert_contains "${case_dir}/claude-marketplace" "watch/v9.9.9"
assert_contains "${case_dir}/codex-marketplace" "watch/v9.9.9"

# extraKnownMarketplaces: Claude refuses `marketplace add` from any source
# other than the one a settings entry declares (the cenci sandbox seeds a
# ref-less entry). Repair must remove only a plain unpinned user entry before
# re-registering at the selected release, preserving intentional declarations.
prepare_declared_case() {
    local name="$1" registered="$2" entry="$3"
    case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    mkdir -p "${home}/.claude" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    make_claude "${bin}"
    prepare_checkout "${home}" claude
    prepare_bootstrap_cenci "${home}" claude
    printf '{"permissions":{"deny":["Read(.env)"]},"enabledPlugins":{"cenci@cenci":true},"extraKnownMarketplaces":{"other":{"source":{"source":"github","repo":"example/other"}},"cenci":{"source":%s}}}\n' "${entry}" >"${home}/.claude/settings.json"
    cp "${home}/.claude/settings.json" "${case_dir}/original-settings.json"
    if [ "${registered}" = yes ]; then printf 'default-branch' >"${case_dir}/claude-marketplace"; fi
}

execute_declared_case() {
    local ref="${1:-watch/v9.9.9}"
    set +e
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        CLAUDE_ADD_WRITES_SETTINGS="${2:-}" \
        CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
        CENCI_CLAUDE_MANAGED_SETTINGS="${case_dir}/managed-settings.json" \
        bash "${ROOT}/install.sh" --yes --no-build --ref "${ref}" >"${output}" 2>&1
    declared_exit=$?
    set -e
}

for failure in backup-mktemp backup-cp stage-mktemp stage-cp transform-jq rename-mv; do
    operation="${failure##*-}"
    case "${failure}" in
        backup-*) fail_pattern='*settings.json.cenci-backup.*' ;;
        stage-*) fail_pattern='*settings.json.cenci-tmp.*' ;;
        transform-jq) fail_pattern='*settings.json.cenci-backup.*' ;;
        rename-mv) fail_pattern='*settings.json' ;;
    esac
    echo "case: settings repair ${failure} failure preserves settings and registration, and skips Claude plugins"
    prepare_declared_case "declared-failed-${failure}" yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
    make_codex "${bin}"
    prepare_checkout "${home}" codex
    # Rename the symlink before writing the wrapper, so the host tool itself
    # is never overwritten. Match the backup/staged path so a failure at a
    # later stage cannot pass by accidentally failing the first prerequisite.
    mv "${bin}/${operation}" "${bin}/${operation}-real"
    cat >"${bin}/${operation}" <<EOF
#!/bin/sh
for arg do
    case "\$arg" in ${fail_pattern}) exit 1 ;; esac
done
exec "${bin}/${operation}-real" "\$@"
EOF
    chmod +x "${bin}/${operation}"
    execute_declared_case
    [[ "${declared_exit}" -ne 0 ]]
    cmp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
    assert_contains "${case_dir}/claude-marketplace" "default-branch"
    assert_not_contains "${calls}" "claude plugin marketplace remove"
    assert_not_contains "${calls}" "claude plugin marketplace add"
    assert_not_contains "${calls}" "claude plugin install"
    assert_not_contains "${calls}" "claude plugin update"
    assert_contains "${case_dir}/codex-installed-cenci" "watch/v9.9.9"
done

echo "case: marketplace re-registration is aborted when removing the existing registration fails — the destructive-prerequisite guard fires, no re-add is attempted (#625)"
name=refresh-failure
mkdir -p "${WORK}/${name}"
touch "${WORK}/${name}/claude-marketplace" "${WORK}/${name}/claude-refresh-fail"
run_case "${name}" claude
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "could not remove the existing marketplace registration"
assert_not_contains "${CASE_OUTPUT}" "Claude: cenci updated"
assert_not_contains "${CASE_CALLS}" "claude plugin marketplace add"

echo "case: a fresh install degrades gracefully when the cenci-watch bootstrap can't provision a binary yet"
run_case_broken_cenci_cache bootstrap-unavailable-install
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "could not provision the cenci binary yet"
assert_not_contains "${CASE_OUTPUT}" "could not provision the cenci binary from the installed cenci-watch plugin"

echo "case: an update still hard-fails when NO cenci binary can be provisioned anywhere"
run_case_broken_cenci_cache bootstrap-unavailable-update update
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "could not provision the cenci binary from the installed cenci-watch plugin"

echo "case: an incomplete update keeps the previously provisioned binary and returns failure"
run_case_stale_newest_cenci_cache bootstrap-stale-newest-update update
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "cenci binary update incomplete"
assert_not_contains "${CASE_OUTPUT}" "could not provision the cenci binary from the installed cenci-watch plugin"
# Fell back to the previously provisioned (1.0.0) binary and restarted the daemon with it.
assert_contains "${CASE_CALLS}" "cenci daemon restart"

echo "case: no supported client fails with a client-specific diagnostic"
run_case none none
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "Install Claude Code, Codex, or both"

echo "case: doctor reports the cenci daemon as running"
run_doctor_case_with_daemon_status doctor-daemon-up claude 0
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon: running"

echo "case: doctor reports the cenci daemon as not running, without failing doctor"
run_doctor_case_with_daemon_status doctor-daemon-down claude 1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon: not running"

echo "case: doctor's not-running text names the login service and no longer reads only 'first agent session' (#1168)"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci daemon: not running" "run: cenci daemon start"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci daemon: not running" "next agent session"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci daemon: not running" "at login with the login service"

echo "case: doctor maps service 'enabled' to an ok line after the running line, without failing doctor (#1168)"
run_doctor_case_with_service doctor-service-enabled enabled
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ cenci daemon service: enabled (starts at login)"
assert_before "${DOCTOR_OUTPUT}" "cenci daemon: running" "cenci daemon service: enabled"
assert_not_contains "${DOCTOR_OUTPUT}" "! cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ cenci daemon service"

echo "case: doctor maps service 'not-installed' to a warn naming install-service, without failing doctor (#1168)"
run_doctor_case_with_service doctor-service-not-installed not-installed
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! cenci daemon service: not installed — to start at login run: cenci daemon install-service"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ cenci daemon service"

echo "case: doctor maps service 'disabled' to a warn naming install-service, without failing doctor (#1168)"
run_doctor_case_with_service doctor-service-disabled disabled
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! cenci daemon service: installed but disabled — run: cenci daemon install-service"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ cenci daemon service"

echo "case: doctor maps service 'unsupported' to a plain info line (no ok/warn/fail mark), without failing doctor (#1168)"
run_doctor_case_with_service doctor-service-unsupported unsupported
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon service: unsupported on this host"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "! cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ cenci daemon service"

echo "case: the service line also prints when the daemon is not running (#1168)"
run_doctor_case_with_service doctor-service-enabled-daemon-down enabled 1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon: not running"
assert_contains "${DOCTOR_OUTPUT}" "✓ cenci daemon service: enabled (starts at login)"

echo "case: an older binary whose daemon service-status exits 2 yields only the running line, no service line and no failure (#1168)"
run_doctor_case_with_service doctor-service-older-binary unknown-subcommand
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon: running"
assert_not_contains "${DOCTOR_OUTPUT}" "cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "unknown subcommand"
assert_not_contains "${DOCTOR_OUTPUT}" "✗"

echo "case: an unrecognized service-status first line prints no service line and no failure (#1168)"
run_doctor_case_with_service doctor-service-garbage garbage
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon: running"
assert_not_contains "${DOCTOR_OUTPUT}" "cenci daemon service"
assert_not_contains "${DOCTOR_OUTPUT}" "✗"

echo "case: install --yes with no login service installed runs install-service on the provisioned binary and reports ok (#1168)"
run_install_case_with_service install-service-yes not-installed 0
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "cache daemon service-status"
assert_contains "${CASE_CALLS}" "cache daemon install-service"
assert_not_contains "${CASE_CALLS}" "--force"
assert_before "${CASE_CALLS}" "cache daemon service-status" "cache daemon install-service"
assert_contains "${CASE_OUTPUT}" "✓ cenci daemon login service installed"
assert_not_contains "${CASE_OUTPUT}" "✗"

echo "case: install --yes --no-login-service never calls install-service (#1168)"
run_install_case_with_service install-service-declined not-installed 0 --no-login-service
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CALLS}" "install-service"
assert_not_contains "${CASE_OUTPUT}" "login service installed"
assert_not_contains "${CASE_OUTPUT}" "✗"

echo "case: a failing install-service warns without failing the install (#1168)"
run_install_case_with_service install-service-failing not-installed 1
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "cache daemon install-service"
assert_contains "${CASE_OUTPUT}" "! could not install the cenci daemon login service"
assert_contains "${CASE_OUTPUT}" "cenci daemon install-service"
assert_not_contains "${CASE_OUTPUT}" "login service installed"
assert_not_contains "${CASE_OUTPUT}" "✗"

for service_mode in enabled disabled unsupported unknown-subcommand garbage; do
    echo "case: install --yes with service-status '${service_mode}' never calls install-service (#1168)"
    run_install_case_with_service "install-service-skip-${service_mode}" "${service_mode}" 0
    [[ "${CASE_EXIT}" -eq 0 ]]
    assert_contains "${CASE_CALLS}" "cache daemon service-status"
    assert_not_contains "${CASE_CALLS}" "install-service"
    assert_not_contains "${CASE_OUTPUT}" "login service installed"
done

echo "case: update mode never reads the service state, prompts for, or installs the login service (#1168)"
run_install_case_with_service install-service-update not-installed 0 update
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CALLS}" "service-status"
assert_not_contains "${CASE_CALLS}" "install-service"
assert_not_contains "${CASE_OUTPUT}" "login service"

# --- doctor's Herdr Core line (#2042): informational, from `cenci autonomy core`.
core_ready_line="  ✓ Herdr Core: ready — Herdr Core 0.1.23 is the tested version"
core_older_line="  ! Herdr Core: unverified — Herdr Core 0.1.22 is older than the tested 0.1.23; holds work: yes; next: herdr-core update --version 0.1.23"
core_newer_line="  ! Herdr Core: unverified — Herdr Core 0.1.24 is newer than the tested 0.1.23; holds work: no; next: no action needed"
core_down_line="  ! Herdr Core: unavailable — no Herdr Core is running; holds work: yes; next: herdr-core server start; needed only on a host that runs agents"

echo "case: doctor prints one Herdr Core line per Core state, with the same exit status for all of them (#2042)"
core_exit=""
for core_mode in ready older newer unavailable; do
    case "${core_mode}" in
        ready) core_line="${core_ready_line}" ;;
        older) core_line="${core_older_line}" ;;
        newer) core_line="${core_newer_line}" ;;
        unavailable) core_line="${core_down_line}" ;;
    esac
    run_doctor_case_with_core "doctor-core-${core_mode}" "${core_mode}"
    assert_core_line "${DOCTOR_OUTPUT}" "${core_line}"
    assert_contains "${CASE_CALLS}" "path autonomy core"
    core_exit="${core_exit:-${DOCTOR_EXIT}}"
    [[ "${DOCTOR_EXIT}" -eq "${core_exit}" ]]
done
[[ "${core_exit}" -eq 0 ]]

echo "case: doctor prints the same Herdr Core line and exit status with and without tmux on PATH (#2042)"
name=doctor-core-tmux
run_doctor_case_with_core "${name}" older
[[ ! -e "${WORK}/${name}/bin/tmux" ]]
core_no_tmux_exit="${DOCTOR_EXIT}"
assert_core_line "${DOCTOR_OUTPUT}" "${core_older_line}"
printf '#!/bin/sh\nexit 0\n' >"${WORK}/${name}/bin/tmux"
chmod +x "${WORK}/${name}/bin/tmux"
invoke_doctor "${name}"
assert_contains "${DOCTOR_OUTPUT}" "✓ tmux"
assert_core_line "${DOCTOR_OUTPUT}" "${core_older_line}"
[[ "${DOCTOR_EXIT}" -eq "${core_no_tmux_exit}" ]]

for core_mode in unknown-subcommand garbage; do
    echo "case: doctor warns once naming cenci update when the Core report is '${core_mode}', without failing (#2042)"
    name="doctor-core-${core_mode}"
    run_doctor_case_with_core "${name}" "${core_mode}"
    [[ "${DOCTOR_EXIT}" -eq 0 ]]
    assert_core_line "${DOCTOR_OUTPUT}" "  ! Herdr Core: not checked — ${WORK}/${name}/bin/cenci (version unknown) has no Core report; run: cenci update"
    assert_not_contains "${DOCTOR_OUTPUT}" "unknown subcommand"
    assert_not_contains "${DOCTOR_OUTPUT}" "something else entirely"
done

echo "case: a failed Core report warns 'not checked' and points at cenci autonomy core, never at cenci update (#2042)"
run_doctor_case_with_core doctor-core-nonzero nonzero
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_core_line "${DOCTOR_OUTPUT}" "  ! Herdr Core: not checked — the report failed; run: cenci autonomy core"

echo "case: doctor cuts off a hung Core report after 15s, warns 'not checked' and keeps its exit status (#2042)"
name=doctor-core-hung
write_core_timeout_fake "${WORK}/${name}/bin/timeout"
# The fake report answers 'ready', so an unbounded call fails here without hanging.
run_doctor_case_with_core "${name}" ready
[[ "${DOCTOR_EXIT}" -eq "${core_exit}" ]]
assert_line_count "${CASE_CALLS}" "timeout 15 ${WORK}/${name}/bin/cenci autonomy core" 1
assert_core_line "${DOCTOR_OUTPUT}" "  ! Herdr Core: not checked — the report failed; run: cenci autonomy core"

echo "case: with no cenci binary doctor warns once that Core was not checked and keeps its exit status (#2042)"
run_doctor_case_with_hook_health doctor-core-no-binary claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_core_line "${DOCTOR_OUTPUT}" "  ! Herdr Core: not checked — cenci binary not found"

echo "case: inside a sandbox doctor points at the host for Herdr Core and runs no Core report (#2042)"
run_doctor_case_with_core doctor-core-sandbox ready CENCI_SANDBOX=1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_core_line "${DOCTOR_OUTPUT}" "  Herdr Core: not checked inside a sandbox — run on the host: cenci autonomy core"
assert_contains "${CASE_CALLS}" "path daemon status"
assert_not_contains "${CASE_CALLS}" "autonomy core"

echo "case: doctor strips control bytes from the Core report before printing it (#2042)"
run_doctor_case_with_core doctor-core-control control
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_core_line "${DOCTOR_OUTPUT}" "  ! Herdr Core: unverified — Herdr Core is older; holds work: yes; next: update"

echo "case: the install run prints no Herdr Core line and runs no Core report (#2042)"
name=doctor-core-install
write_core_fake "${WORK}/${name}/bin/cenci" ready
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
# The preflight did reach this binary, so the absence below is not vacuous.
assert_contains "${CASE_CALLS}" "path daemon status"
assert_not_contains "${CASE_CALLS}" "autonomy core"
assert_not_contains "${CASE_OUTPUT}" "Herdr Core:"

echo "case: standalone doctor checks each installed Watch bundle separately from delivery (#1757)"
run_doctor_case_with_hook_health doctor-registrations dual healthy
bundle="${ROOT}/watch/plugin"
inventory='{"installed":[{"pluginId":"cenci-watch@other","version":"9.9.9","enabled":true},{"pluginId":"cenci-watch@cenci","version":"1.0.0","enabled":true,"installed":true}]}'
claude_record="$CASE_HOME/.claude/plugins/installed_plugins.json"
claude_cache="$CASE_HOME/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
codex_manifest="$CASE_HOME/.codex/plugins/cache/cenci/cenci-watch/1.0.0/.codex-plugin/plugin.json"
write_watch_record() {
    jq -n --arg p "$1" '{"plugins":{"cenci-watch@cenci":[{"scope":"project","version":"9.9.9"},
        {"scope":"user","version":"1.0.0","installPath":$p}]}}' > "$claude_record"
}
write_watch_record "$claude_cache"
for client in claude codex; do
    dir=hooks
    if [[ "$client" == codex ]]; then dir=codex; fi
    root="${CASE_HOME}/.$client/plugins/cache/cenci/cenci-watch"
    mkdir -p "$root/1.0.0/$dir" "$root/1.0.0/.$client-plugin" "$root/9.9.9/$dir"
    cp "$bundle/$dir/hooks.json" "$root/1.0.0/$dir/hooks.json"
    jq '.version="1.0.0"' "$bundle/.$client-plugin/plugin.json" > "$root/1.0.0/.$client-plugin/plugin.json"
    printf 'PRIVATE_STALE\n' > "$root/9.9.9/$dir/hooks.json"
done
check_regs() {
    invoke_doctor doctor-registrations "BUNDLE=$bundle" "CODEX_FIXTURE_INVENTORY=$inventory" "$@"
    [[ "$DOCTOR_EXIT" == 0 ]]
    assert_contains "$DOCTOR_OUTPUT" 'hook health: healthy'
    assert_not_contains "$DOCTOR_OUTPUT" 'PRIVATE'
}
check_regs
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations match the hook publisher'
assert_contains "$DOCTOR_OUTPUT" 'Codex Watch registrations match the hook publisher'
write_watch_record "$WORK/PRIVATE-missing"
jq '.version="1.0.0" | .hooks="./elsewhere.json"' "$bundle/.codex-plugin/plugin.json" > "$codex_manifest"
check_regs
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations unknown'
assert_contains "$DOCTOR_OUTPUT" 'Codex Watch registrations unknown'
assert_not_contains "$DOCTOR_OUTPUT" 'match the hook publisher'
write_watch_record "$claude_cache"
jq '.version="1.0.0"' "$bundle/.codex-plugin/plugin.json" > "$codex_manifest"
check_regs REGISTRATION_REPLY=core
assert_contains "$DOCTOR_OUTPUT" 'Codex Watch registrations select Herdr Core'
check_regs REGISTRATION_REPLY=drift
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations differ'
# A pilot bundle is a warning, never a match, and leaves the exit status (#2097).
check_regs REGISTRATION_REPLY=pilot
for label in Claude Codex; do
    assert_contains "$DOCTOR_OUTPUT" "  ! $label Watch registrations are a pilot bundle without status hooks. Restore the released plugin when the pilot ends. If you did not set up a pilot, run cenci update."
done
assert_not_contains "$DOCTOR_OUTPUT" 'match the hook publisher'
# Scoped to the registration lines: other doctor checks own their own wording.
grep -F 'Watch registrations' "$DOCTOR_OUTPUT" > "$WORK/pilot-registrations"
assert_not_contains "$WORK/pilot-registrations" 'unknown'
check_regs REGISTRATION_REPLY=watch REGISTRATION_EXIT=1
assert_contains "$DOCTOR_OUTPUT" 'Codex Watch registrations unknown'
assert_not_contains "$DOCTOR_OUTPUT" 'match the hook publisher'
check_regs REGISTRATION_REPLY=PRIVATE
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations unknown'
cp "$bundle/codex/hooks.json" "$CASE_HOME/.codex/hooks.json"
printf '%s\n' '{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/ordinary/notify.sh PRIVATE"}]}]}}' > "$CASE_HOME/.claude/settings.json"
check_regs
assert_contains "$DOCTOR_OUTPUT" 'Codex has a separate Watch hook in user settings'
assert_not_contains "$DOCTOR_OUTPUT" 'Claude has a separate Watch hook'
cmp "$bundle/codex/hooks.json" "$CASE_HOME/.codex/hooks.json"
printf '%s\n' '{"enabledPlugins":{"cenci-watch@cenci":false}}' > "$CASE_HOME/.claude/settings.json"
check_regs 'CODEX_FIXTURE_INVENTORY={"installed":[{"pluginId":"cenci-watch@cenci","version":"1.0.0","enabled":false}]}'
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch plugin is disabled'
assert_contains "$DOCTOR_OUTPUT" 'Codex Watch plugin is disabled'
assert_not_contains "$DOCTOR_OUTPUT" 'match the hook publisher'
# Dotfile managers link this file. A read-only check must follow the link.
mv "$CASE_HOME/.claude/settings.json" "$WORK/linked-settings.json"
ln -s "$WORK/linked-settings.json" "$CASE_HOME/.claude/settings.json"
check_regs
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch plugin is disabled'
assert_not_contains "$DOCTOR_OUTPUT" 'Claude user hook settings could not be verified'
rm "$CASE_HOME/.claude/settings.json"
printf '{}\n' > "$CASE_HOME/.claude/settings.json"
mv "$CASE_HOME/.claude/plugins/cache/cenci/cenci-watch/1.0.0/hooks/hooks.json" "$WORK/held-manifest"
check_regs
assert_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations unknown'
assert_not_contains "$DOCTOR_OUTPUT" 'Claude Watch registrations match'

echo "case: doctor maps hook-health 'healthy' to ok without failing doctor (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-healthy claude healthy
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ hook health: healthy"
assert_not_contains "${DOCTOR_OUTPUT}" "! hook health"

echo "case: doctor maps hook-health 'recovered' to ok (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-recovered claude recovered
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ hook health: recovered"
assert_not_contains "${DOCTOR_OUTPUT}" "! hook health"

echo "case: doctor maps hook-health 'no-evidence' to warn, never a failure (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-no-evidence claude no-evidence
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: no evidence"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: doctor maps hook-health 'current-failure' to warn naming the failure, never a failure (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-current-failure claude current-failure
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: current failure"
assert_contains "${DOCTOR_OUTPUT}" "delivery-failure"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: doctor warns to update when the binary predates the hook-health subverb (exit 2, unknown subcommand) (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-older-binary claude unknown-subcommand
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable"
assert_contains "${DOCTOR_OUTPUT}" "cenci update"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: doctor warns on an unrecognized hook-health first line (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-garbage claude garbage
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"

echo "case: doctor warns on a non-zero reporter exit even when its first line says healthy (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-nonzero claude nonzero
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"

hh_now="$(date +%s)"
# The exact no-binary, no-usable-record warning: asserting it (not just the
# absence of the "was missing when" text) proves which branch ran.
hh_no_record="hook health: no evidence yet — cenci binary not found and no recent missing-binary or bootstrap-failure record found (not proof hooks work)"
# The fixed untrusted-store warning, identical for the binary-present
# no-evidence arm and the no-binary path (#1416). Doctor prints its own text and
# never echoes the reporter's `untrusted store:` line.
hh_untrusted="hook health: no evidence — the hook-health store is untrusted (symlinked, foreign-owned or group/other-writable), so hooks cannot record; fix its owner and permissions"
# The exact no-binary bootstrap-failure warning for a 120 s old claude record.
hh_bootstrap_claude="hook health: installing the cenci binary failed when a claude hook last ran (2m ago) — check the bootstrap log and network access, then restart the session; if it persists, run: cenci update"
# The exact binary-present no-evidence warning with no untrusted line (#1239).
hh_generic_no_evidence="hook health: no evidence yet (absent or stale records are not proof hooks work) — details: cenci daemon hook-health"

echo "case: doctor warns that the store is untrusted when the reporter's no-evidence output carries an untrusted store line, never a failure (#1416)"
run_doctor_case_with_hook_health doctor-hook-health-no-evidence-untrusted claude no-evidence-untrusted
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_untrusted}"
assert_not_contains "${DOCTOR_OUTPUT}" "hook health: no evidence yet"
assert_not_contains "${DOCTOR_OUTPUT}" "stubbed reporter reason line"
assert_not_contains "${DOCTOR_OUTPUT}" "✓ hook health"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: doctor keeps the generic no-evidence warning when line 2 is not an untrusted store line, as an older binary prints it (#1416)"
run_doctor_case_with_hook_health doctor-hook-health-no-evidence-generic claude no-evidence-generic
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_generic_no_evidence}"
assert_not_contains "${DOCTOR_OUTPUT}" "hook-health store is untrusted"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: doctor keeps the generic no-evidence warning when the reporter prints a single no-evidence line (#1416)"
run_doctor_case_with_hook_health doctor-hook-health-no-evidence-single-line claude no-evidence
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_generic_no_evidence}"
assert_not_contains "${DOCTOR_OUTPUT}" "hook-health store is untrusted"

echo "case: an untrusted store line under a healthy first line does not trigger the untrusted warning (#1416)"
run_doctor_case_with_hook_health doctor-hook-health-healthy-untrusted claude healthy-untrusted
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ hook health: healthy"
assert_not_contains "${DOCTOR_OUTPUT}" "hook-health store is untrusted"
assert_not_contains "${DOCTOR_OUTPUT}" "! hook health"

echo "case: an untrusted store line under a current-failure first line does not trigger the untrusted warning (#1416)"
run_doctor_case_with_hook_health doctor-hook-health-current-failure-untrusted claude current-failure-untrusted
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: current failure"
assert_not_contains "${DOCTOR_OUTPUT}" "hook-health store is untrusted"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary and a fresh missing-binary record warns naming the failure, never a failure (#1239)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-fresh/home/.local/state" missing-binary "$((hh_now - 120)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-record-fresh claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "binary not found yet"
assert_contains "${DOCTOR_OUTPUT}" "! hook health: cenci binary was missing when a claude hook last ran"
assert_contains "${DOCTOR_OUTPUT}" "cenci update"
assert_not_contains "${DOCTOR_OUTPUT}" "hook health: no evidence"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary reads the record from an absolute XDG_STATE_HOME (#1239)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-xdg/xdg-state" missing-binary "$((hh_now - 30)) codex\n"
run_doctor_case_with_hook_health doctor-hook-health-record-xdg codex none "XDG_STATE_HOME=${WORK}/doctor-hook-health-record-xdg/xdg-state"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: cenci binary was missing when a codex hook last ran"

echo "case: no binary treats a relative XDG_STATE_HOME as unset and falls back to \$HOME/.local/state (#1239)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-relxdg/home/.local/state" missing-binary "$((hh_now - 30)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-record-relxdg claude none "XDG_STATE_HOME=relative/state"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: cenci binary was missing when a claude hook last ran"

echo "case: no binary and no record warns no-evidence, never a failure (#1239)"
run_doctor_case_with_hook_health doctor-hook-health-record-absent claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "binary not found yet"
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary treats a relative HOME as no record, even when the relative path holds one (#1239)"
hh_rel_case="doctor-hook-health-record-relhome"
seed_hook_health_record "${WORK}/${hh_rel_case}/rel-home/.local/state" missing-binary "$((hh_now - 30)) claude\n"
pushd "${WORK}/${hh_rel_case}" >/dev/null
run_doctor_case_with_hook_health "${hh_rel_case}" claude none "HOME=rel-home"
popd >/dev/null
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"

echo "case: no binary counts a stale (older than 24h) missing-binary record as absent (#1239)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-stale/home/.local/state" missing-binary "$((hh_now - 90000)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-record-stale claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"

echo "case: no binary counts a future-dated missing-binary record as absent (#1239)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-future/home/.local/state" missing-binary "$((hh_now + 3600)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-record-future claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"

echo "case: no binary counts malformed missing-binary and bootstrap-failure records as absent (#1239, #1416)"
hh_malformed_n=0
for hh_category in missing-binary bootstrap-failure; do
    for hh_bad in \
        "garbage\n" \
        "${hh_now} opencode\n" \
        "${hh_now} claude" \
        "${hh_now} claude\nextra\n" \
        "${hh_now} claude                          padded-beyond-32-bytes\n" \
        "\n"; do
        hh_malformed_n=$((hh_malformed_n + 1))
        hh_case="doctor-hook-health-record-malformed-${hh_malformed_n}"
        seed_hook_health_record "${WORK}/${hh_case}/home/.local/state" "${hh_category}" "${hh_bad}"
        run_doctor_case_with_hook_health "${hh_case}" claude none
        [[ "${DOCTOR_EXIT}" -eq 0 ]]
        assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
        assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
        assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"
    done
done

echo "case: no binary counts a symlinked missing-binary record as absent (#1239)"
hh_link_state="${WORK}/doctor-hook-health-record-symlink/home/.local/state"
seed_hook_health_record "${hh_link_state}" decoy "${hh_now} claude\n"
ln -s decoy "${hh_link_state}/cenci/hook-health/missing-binary"
run_doctor_case_with_hook_health doctor-hook-health-record-symlink claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"

echo "case: no binary reports a group/other-writable store dir as untrusted and ignores its record (#1239, #1416)"
seed_hook_health_record "${WORK}/doctor-hook-health-record-wide/home/.local/state" missing-binary "$((hh_now - 30)) claude\n"
chmod 777 "${WORK}/doctor-hook-health-record-wide/home/.local/state/cenci/hook-health"
HH_SNAPSHOT_ROOT="${WORK}/doctor-hook-health-record-wide/home/.local/state" \
    run_doctor_case_with_hook_health doctor-hook-health-record-wide claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_untrusted}"
assert_not_contains "${DOCTOR_OUTPUT}" "hook health: no evidence yet"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary reports an untrusted leaf as untrusted without listing either valid fresh record (#1416)"
hh_wide_both_state="${WORK}/doctor-hook-health-untrusted-both/home/.local/state"
seed_hook_health_record "${hh_wide_both_state}" missing-binary "$((hh_now - 30)) claude\n"
seed_hook_health_record "${hh_wide_both_state}" bootstrap-failure "$((hh_now - 30)) claude\n"
chmod 777 "${hh_wide_both_state}/cenci/hook-health"
HH_SNAPSHOT_ROOT="${hh_wide_both_state}" \
    run_doctor_case_with_hook_health doctor-hook-health-untrusted-both claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_untrusted}"
assert_not_contains "${DOCTOR_OUTPUT}" "${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary reports a symlinked leaf as untrusted even when it points at a trusted dir holding fresh records (#1416)"
hh_link_leaf_state="${WORK}/doctor-hook-health-untrusted-symlink-leaf/home/.local/state"
seed_hook_health_record "${hh_link_leaf_state}" missing-binary "$((hh_now - 30)) claude\n"
seed_hook_health_record "${hh_link_leaf_state}" bootstrap-failure "$((hh_now - 30)) claude\n"
mv "${hh_link_leaf_state}/cenci/hook-health" "${hh_link_leaf_state}/cenci/real-store"
ln -s real-store "${hh_link_leaf_state}/cenci/hook-health"
HH_SNAPSHOT_ROOT="${hh_link_leaf_state}" \
    run_doctor_case_with_hook_health doctor-hook-health-untrusted-symlink-leaf claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_untrusted}"
assert_not_contains "${DOCTOR_OUTPUT}" "${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary reports a group/other-writable state root with an absent leaf as untrusted (#1416)"
hh_wide_root_state="${WORK}/doctor-hook-health-untrusted-root/home/.local/state"
mkdir -p "${hh_wide_root_state}/cenci"
chmod 777 "${hh_wide_root_state}/cenci"
HH_SNAPSHOT_ROOT="${hh_wide_root_state}" \
    run_doctor_case_with_hook_health doctor-hook-health-untrusted-root claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_untrusted}"
assert_not_contains "${DOCTOR_OUTPUT}" "${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary treats a trusted state root with an absent leaf as plain no-record, not untrusted (#1416)"
mkdir -p "${WORK}/doctor-hook-health-absent-leaf/home/.local/state/cenci"
chmod 700 "${WORK}/doctor-hook-health-absent-leaf/home/.local/state/cenci"
HH_SNAPSHOT_ROOT="${WORK}/doctor-hook-health-absent-leaf/home/.local/state" \
    run_doctor_case_with_hook_health doctor-hook-health-absent-leaf claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "hook-health store is untrusted"

echo "case: no binary and a fresh bootstrap-failure record warns naming the failure and its age, never a failure (#1416)"
# Re-read the clock right before seeding: hh_now was captured earlier, and the
# exact "(2m ago)" text drifts to "3m ago" once the suite has run for a minute.
now_fresh="$(date +%s)"
seed_hook_health_record "${WORK}/doctor-hook-health-bootstrap-fresh/home/.local/state" bootstrap-failure "$((now_fresh - 120)) claude\n"
HH_SNAPSHOT_ROOT="${WORK}/doctor-hook-health-bootstrap-fresh/home/.local/state" \
    run_doctor_case_with_hook_health doctor-hook-health-bootstrap-fresh claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "binary not found yet"
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_bootstrap_claude}"
assert_not_contains "${DOCTOR_OUTPUT}" "was missing when"
assert_not_contains "${DOCTOR_OUTPUT}" "hook health: no evidence"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

echo "case: no binary reads the bootstrap-failure record from an absolute XDG_STATE_HOME (#1416)"
seed_hook_health_record "${WORK}/doctor-hook-health-bootstrap-xdg/xdg-state" bootstrap-failure "$((hh_now - 30)) codex\n"
run_doctor_case_with_hook_health doctor-hook-health-bootstrap-xdg codex none "XDG_STATE_HOME=${WORK}/doctor-hook-health-bootstrap-xdg/xdg-state"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: installing the cenci binary failed when a codex hook last ran"

echo "case: no binary treats a relative XDG_STATE_HOME as unset for the bootstrap-failure record too (#1416)"
seed_hook_health_record "${WORK}/doctor-hook-health-bootstrap-relxdg/home/.local/state" bootstrap-failure "$((hh_now - 30)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-bootstrap-relxdg claude none "XDG_STATE_HOME=relative/state"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: installing the cenci binary failed when a claude hook last ran"

echo "case: no binary treats a relative HOME as no bootstrap-failure record, even when the relative path holds one (#1416)"
hh_bs_rel_case="doctor-hook-health-bootstrap-relhome"
seed_hook_health_record "${WORK}/${hh_bs_rel_case}/rel-home/.local/state" bootstrap-failure "$((hh_now - 30)) claude\n"
pushd "${WORK}/${hh_bs_rel_case}" >/dev/null
run_doctor_case_with_hook_health "${hh_bs_rel_case}" claude none "HOME=rel-home"
popd >/dev/null
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"

echo "case: no binary counts a stale (older than 24h) bootstrap-failure record as absent (#1416)"
seed_hook_health_record "${WORK}/doctor-hook-health-bootstrap-stale/home/.local/state" bootstrap-failure "$((hh_now - 90000)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-bootstrap-stale claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"

echo "case: no binary counts a future-dated bootstrap-failure record as absent (#1416)"
seed_hook_health_record "${WORK}/doctor-hook-health-bootstrap-future/home/.local/state" bootstrap-failure "$((hh_now + 3600)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-bootstrap-future claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"

echo "case: no binary counts a symlinked bootstrap-failure record as absent (#1416)"
hh_bs_link_state="${WORK}/doctor-hook-health-bootstrap-symlink/home/.local/state"
seed_hook_health_record "${hh_bs_link_state}" decoy "${hh_now} claude\n"
ln -s decoy "${hh_bs_link_state}/cenci/hook-health/bootstrap-failure"
run_doctor_case_with_hook_health doctor-hook-health-bootstrap-symlink claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_no_record}"
assert_not_contains "${DOCTOR_OUTPUT}" "installing the cenci binary failed"

echo "case: no binary with both fresh records prints the missing-binary warning first, then the bootstrap-failure warning (#1416)"
hh_both_state="${WORK}/doctor-hook-health-both-records/home/.local/state"
now_fresh="$(date +%s)"
seed_hook_health_record "${hh_both_state}" missing-binary "$((now_fresh - 60)) claude\n"
seed_hook_health_record "${hh_both_state}" bootstrap-failure "$((now_fresh - 120)) claude\n"
run_doctor_case_with_hook_health doctor-hook-health-both-records claude none
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: cenci binary was missing when a claude hook last ran"
assert_contains "${DOCTOR_OUTPUT}" "! ${hh_bootstrap_claude}"
assert_before "${DOCTOR_OUTPUT}" "was missing when" "installing the cenci binary failed"
assert_not_contains "${DOCTOR_OUTPUT}" "hook health: no evidence"
assert_not_contains "${DOCTOR_OUTPUT}" "✗ hook health"

# --- #1419: hook health is checked against the freshly provisioned cache
# binary after setup, and a stale `cenci` earlier on PATH is named.

# hh1419_paths <case-name> — sets the per-case paths the #1419 cases assert on:
# hh_home, hh_bin (the case PATH dir) and hh_cache (the plugin-cache binary).
hh1419_paths() {
    hh_home="${WORK}/$1/home"
    hh_bin="${WORK}/$1/bin"
    hh_cache="$(cache_hook_health_root "${hh_home}" claude)/bin/cenci"
}

# assert_install_hook_health_never_updates <output> — no output line of an
# install/update run pairs `hook health` with `cenci update`, and no PATH-shadow
# warning line mentions `cenci update` (#1419 AC8).
assert_install_hook_health_never_updates() {
    assert_no_line_with_both "$1" "hook health" "cenci update"
    assert_no_line_with_both "$1" "cenci on PATH" "cenci update"
}

echo "case: install checks hook health on the freshly provisioned cache binary, not a stale PATH cenci, and names the shadow (#1419)"
name=hh1419-install-stale-path
hh1419_paths "${name}"
write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
prepare_cache_hook_health_cenci "${hh_home}" claude healthy "cenci 2.43.1"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
step_section "${CASE_OUTPUT}" "Checking your system" "${WORK}/${name}/preflight"
step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
# The post-setup result comes from the cache binary, never the stale PATH one.
assert_contains "${WORK}/${name}/setup" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_not_contains "${CASE_CALLS}" "path daemon hook-health"
# The preflight prints no hook-health result and exactly one neutral deferral line.
assert_not_contains "${WORK}/${name}/preflight" "✓ hook health"
assert_not_contains "${WORK}/${name}/preflight" "! hook health"
assert_not_contains "${WORK}/${name}/preflight" "✗ hook health"
assert_line_count "${WORK}/${name}/preflight" "hook health" 1
assert_line_count "${WORK}/${name}/preflight" "hook health: checked after setup later in this run" 1
# One shadow warning naming both paths and both versions.
assert_line_count "${CASE_OUTPUT}" "cenci on PATH is" 1
assert_contains "${WORK}/${name}/setup" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_install_hook_health_never_updates "${CASE_OUTPUT}"

echo "case: update prints the same post-setup hook-health result from the cache binary and still names the shadow (#1419)"
name=hh1419-update-stale-path
hh1419_paths "${name}"
write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
prepare_cache_hook_health_cenci "${hh_home}" claude healthy "cenci 2.43.1"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
: >"${CASE_CALLS}"
run_update_again "${name}"
[[ "${UPDATE_EXIT}" -eq 0 ]]
assert_not_contains "${UPDATE_OUTPUT}" "Checking your system"
step_section "${UPDATE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/update-setup"
assert_contains "${WORK}/${name}/update-setup" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_not_contains "${CASE_CALLS}" "path daemon hook-health"
assert_line_count "${UPDATE_OUTPUT}" "cenci on PATH is" 1
assert_contains "${WORK}/${name}/update-setup" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_install_hook_health_never_updates "${UPDATE_OUTPUT}"

echo "case: doctor's reporter-unavailable warning names the PATH binary and its version, and still says run: cenci update (#1419)"
name=hh1419-doctor-text-versioned
hh1419_paths "${name}"
HH_PATH_VERSION="cenci 2.40.0" run_doctor_case_with_hook_health "${name}" claude unknown-subcommand
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — ${hh_bin}/cenci (cenci 2.40.0) predates it; run: cenci update"

echo "case: doctor's reporter-unavailable warning says version unknown when the binary's version verb fails (#1419)"
name=hh1419-doctor-text-version-unknown
hh1419_paths "${name}"
HH_PATH_VERSION=fail run_doctor_case_with_hook_health "${name}" claude unknown-subcommand
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — ${hh_bin}/cenci (version unknown) predates it; run: cenci update"

echo "case: doctor's unrecognized-output warning carries the binary path and version (#1419)"
name=hh1419-doctor-text-garbage
hh1419_paths "${name}"
HH_PATH_VERSION="cenci 2.40.0" run_doctor_case_with_hook_health "${name}" claude garbage
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — unrecognized output from ${hh_bin}/cenci (cenci 2.40.0); run: cenci update"

echo "case: unrecognized-output warning without a readable version says version unknown (#1419)"
name=hh1419-doctor-text-garbage-unknown
hh1419_paths "${name}"
HH_PATH_VERSION=empty run_doctor_case_with_hook_health "${name}" claude garbage
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — unrecognized output from ${hh_bin}/cenci (version unknown); run: cenci update"

echo "case: a pinned cache binary without the reporter warns with its path and version, never cenci update (#1419)"
name=hh1419-install-pinned-no-reporter
hh1419_paths "${name}"
prepare_cache_hook_health_cenci "${hh_home}" claude unknown-subcommand "cenci 2.40.0"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
assert_contains "${WORK}/${name}/setup" "! hook health: reporter unavailable — ${hh_cache} (cenci 2.40.0): the installed cenci-watch release has no hook-health reporter"
assert_not_contains "${CASE_OUTPUT}" "✓ hook health"
assert_install_hook_health_never_updates "${CASE_OUTPUT}"

echo "case: the in-sandbox shadow at the system link names the host mount and cenci sandbox stop, no link or update command (#1419)"
name=hh1419-shadow-sandbox
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" file "cenci 2.40.0" CENCI_SANDBOX=1 "CENCI_INSTALLER_SYSTEM_LINK=${WORK}/${name}/bin/cenci"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Required tools are present."
assert_line_count "${DOCTOR_OUTPUT}" "cenci on PATH is" 1
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "host binary mounted when this sandbox container was created"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "update cenci on the host"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci sandbox stop"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "relaunch"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "ln -sf"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci update"

echo "case: CENCI_SANDBOX=1 with the shadow somewhere other than the system link gets the regular-file hint, not the host-mount text (#1419)"
name=hh1419-shadow-sandbox-elsewhere
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" file "cenci 2.40.0" CENCI_SANDBOX=1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "remove it"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "sandbox container"

echo "case: a symlink shadow gets the ln -sf hint to ~/.local/bin/cenci, without sudo outside /usr/local/bin (#1419)"
name=hh1419-shadow-symlink
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" symlink "cenci 2.40.0"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Required tools are present."
assert_line_count "${DOCTOR_OUTPUT}" "cenci on PATH is" 1
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "ln -sf \"${hh_home}/.local/bin/cenci\" ${hh_bin}/cenci"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "sudo"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci update"
[[ -L "${hh_bin}/cenci" ]]

echo "case: a symlink shadow at the system link gets the sudo ln -sf hint (#1419)"
name=hh1419-shadow-symlink-system
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" symlink "cenci 2.40.0" "CENCI_INSTALLER_SYSTEM_LINK=${WORK}/${name}/bin/cenci"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "sudo ln -sf \"${hh_home}/.local/bin/cenci\" ${hh_bin}/cenci"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci update"

echo "case: a stale ~/.local/bin/cenci symlink is re-pointed at the cache binary, never at itself (#1419)"
name=hh1419-shadow-local-link
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" local-link "cenci 2.40.0" "PATH=${WORK}/${name}/home/.local/bin:${WORK}/${name}/bin"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_home}/.local/bin/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "ln -sf \"${hh_cache}\" \"${hh_home}/.local/bin/cenci\""
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "ln -sf \"${hh_home}/.local/bin/cenci\" ${hh_home}/.local/bin/cenci"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci update"

echo "case: a regular-file shadow gets the remove-or-link hint and is left byte-identical (#1419)"
name=hh1419-shadow-regular-file
hh1419_paths "${name}"
write_hook_health_fake "${WORK}/${name}/expected-shadow" unknown-subcommand "cenci 2.40.0" path
run_shadow_doctor_case "${name}" file "cenci 2.40.0"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Required tools are present."
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "remove it"
assert_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "link to ~/.local/bin/cenci"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "ln -sf"
assert_no_line_with_both "${DOCTOR_OUTPUT}" "cenci on PATH is" "cenci update"
[[ -f "${hh_bin}/cenci" && ! -L "${hh_bin}/cenci" ]]
cmp "${WORK}/${name}/expected-shadow" "${hh_bin}/cenci"

echo "case: no shadow warning when PATH resolves to the cache binary through a symlink chain, doctor (#1419)"
name=hh1419-chain-doctor
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" chain empty
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_not_contains "${DOCTOR_OUTPUT}" "cenci on PATH is"

echo "case: no shadow warning when the PATH entry chains through ~/.local/bin to the cache binary, install (#1419)"
name=hh1419-chain-install
hh1419_paths "${name}"
prepare_cache_hook_health_cenci "${hh_home}" claude healthy "cenci 2.43.1"
mkdir -p "${hh_bin}"
ln -sf "${hh_home}/.local/bin/cenci" "${hh_bin}/cenci"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
assert_contains "${WORK}/${name}/setup" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_not_contains "${CASE_OUTPUT}" "cenci on PATH is"

echo "case: no shadow warning when the PATH cenci is the same version, newer, or a dev build (#1419)"
for hh_version in "cenci 2.43.1" "cenci 2.50.0" "cenci dev"; do
    name="hh1419-not-older-${hh_version//[^A-Za-z0-9]/_}"
    hh1419_paths "${name}"
    run_shadow_doctor_case "${name}" file "${hh_version}"
    [[ "${DOCTOR_EXIT}" -eq 0 ]]
    # Precondition: the PATH binary really was the one doctor looked at.
    assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — ${hh_bin}/cenci (${hh_version}) predates it"
    assert_not_contains "${DOCTOR_OUTPUT}" "cenci on PATH is"
done

echo "case: a PATH cenci whose version verb fails or prints nothing is warned about with version unknown (#1419)"
for hh_version in fail empty; do
    name="hh1419-version-unknown-${hh_version}"
    hh1419_paths "${name}"
    run_shadow_doctor_case "${name}" file "${hh_version}"
    [[ "${DOCTOR_EXIT}" -eq 0 ]]
    assert_line_count "${DOCTOR_OUTPUT}" "cenci on PATH is" 1
    assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (version unknown) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
done

echo "case: a sort that cannot compare versions still yields the shadow warning (#1419)"
name=hh1419-sort-cannot-compare
hh1419_paths "${name}"
# A PATH cenci NEWER than the cache binary is never stale under a working sort
# (the not-older case above); the warning here can only come from the
# sort-failed fallthrough. The stub fails only the `sort -V -C` comparison.
run_shadow_doctor_case "${name}" file "cenci 2.50.0"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_not_contains "${DOCTOR_OUTPUT}" "cenci on PATH is"
real_sort="$(command -v sort)"
rm -f "${hh_bin}/sort"
cat > "${hh_bin}/sort" <<EOF
#!/bin/sh
case " \$* " in
    *" -V "*) case " \$* " in *" -C "*) exit 2 ;; esac ;;
esac
exec "${real_sort}" "\$@"
EOF
chmod +x "${hh_bin}/sort"
invoke_doctor "${name}"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_line_count "${DOCTOR_OUTPUT}" "cenci on PATH is" 1
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.50.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"

echo "case: no shadow warning when the cache binary's version cannot be read but the PATH cenci's can (#1419)"
for hh_version in fail empty; do
    name="hh1419-cache-version-unknown-${hh_version}"
    hh1419_paths "${name}"
    write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
    prepare_cache_hook_health_cenci "${hh_home}" claude healthy "${hh_version}"
    run_case "${name}" claude
    [[ "${CASE_EXIT}" -eq 0 ]]
    step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
    # Preconditions: the post-setup checks ran against the cache binary, and
    # both binaries were asked for their version, so the absence is meaningful.
    assert_contains "${WORK}/${name}/setup" "✓ hook health: healthy"
    assert_contains "${CASE_CALLS}" "cache version"
    assert_contains "${CASE_CALLS}" "path version"
    assert_not_contains "${CASE_OUTPUT}" "cenci on PATH is"
done

echo "case: multi-line / non-printable version output is reduced to a clean first line (#1419)"
name=hh1419-version-noisy
hh1419_paths "${name}"
run_shadow_doctor_case "${name}" file noisy
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "! cenci on PATH is ${hh_bin}/cenci (cenci 2.40.0) but the active plugin binary is ${hh_cache} (cenci 2.43.1)"
assert_not_contains "${DOCTOR_OUTPUT}" "second-line-marker"
assert_not_contains "${DOCTOR_OUTPUT}" $'\001'
assert_not_contains "${DOCTOR_OUTPUT}" $'\a'

echo "case: an install where the cache binary could not be provisioned prints no post-setup hook-health or shadow line (#1419)"
name=hh1419-install-unprovisioned
hh1419_paths "${name}"
write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
run_case_broken_cenci_cache "${name}"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "could not provision the cenci binary yet"
assert_not_contains "${CASE_OUTPUT}" "✓ hook health"
assert_not_contains "${CASE_OUTPUT}" "! hook health"
assert_not_contains "${CASE_OUTPUT}" "✗ hook health"
assert_not_contains "${CASE_OUTPUT}" "cenci on PATH is"
assert_not_contains "${CASE_CALLS}" "daemon hook-health"
assert_install_hook_health_never_updates "${CASE_OUTPUT}"

echo "case: an incomplete update runs the post-setup hook-health check against the previously provisioned fallback binary and still fails (#1419)"
name=hh1419-update-fallback-binary
hh1419_paths "${name}"
STALE_NEWEST_HH_MODE=healthy STALE_NEWEST_HH_VERSION="cenci 2.43.1" run_case_stale_newest_cenci_cache "${name}" update
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "cenci binary update incomplete"
step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
assert_contains "${WORK}/${name}/setup" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_install_hook_health_never_updates "${CASE_OUTPUT}"

echo "case: a cenci-watch that never installs gets no post-setup hook-health or shadow check (#1419)"
name=hh1419-install-deselected
hh1419_paths "${name}"
write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
prepare_cache_hook_health_cenci "${hh_home}" claude healthy "cenci 2.43.1"
make_common_tools "${hh_bin}"
make_claude "${hh_bin}"
prepare_checkout "${hh_home}" claude
: >"${WORK}/${name}/calls"
set +e
env -i HOME="${hh_home}" PATH="${hh_bin}" CALLS_FILE="${WORK}/${name}/calls" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    CLAUDE_SKIP_INSTALL_PLUGIN="cenci-watch" \
    bash "${ROOT}/install.sh" --yes --no-build >"${WORK}/${name}/output" 2>&1
hh_deselected_exit=$?
set -e
[[ "${hh_deselected_exit}" -eq 1 ]]
assert_contains "${WORK}/${name}/output" "Claude Code could not confirm cenci-watch"
assert_not_contains "${WORK}/${name}/output" "Claude: cenci-watch installed"
assert_not_contains "${WORK}/${name}/output" "==> Setting up cenci"
assert_not_contains "${WORK}/${name}/output" "✓ hook health"
assert_not_contains "${WORK}/${name}/output" "! hook health"
assert_not_contains "${WORK}/${name}/output" "✗ hook health"
assert_not_contains "${WORK}/${name}/output" "cenci on PATH is"
assert_not_contains "${WORK}/${name}/calls" "daemon hook-health"

echo "case: scripted update confirms each client even if only one reports Watch"
TEST_SKIP_CLAUDE_PLUGIN=cenci-watch run_case unconfirmed-claude dual --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "Claude Code could not confirm cenci-watch"
assert_not_contains "${CASE_OUTPUT}" "Claude: cenci-watch installed"
assert_contains "${CASE_OUTPUT}" "Codex: cenci-watch installed"
assert_contains "${CASE_CALLS}" "daemon restart"

echo "case: doctor with a PATH cenci and no cache binary names no shadow and checks hook health on the PATH binary (#1419)"
name=hh1419-doctor-no-cache
hh1419_paths "${name}"
write_hook_health_fake "${hh_bin}/cenci" unknown-subcommand "cenci 2.40.0" path
run_case "${name}" claude
rm -f "${hh_home}"/.claude/plugins/cache/cenci/cenci-watch/*/bin/cenci
: >"${CASE_CALLS}"
invoke_doctor "${name}"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "path daemon hook-health"
assert_contains "${DOCTOR_OUTPUT}" "! hook health: reporter unavailable — ${hh_bin}/cenci (cenci 2.40.0) predates it; run: cenci update"
assert_not_contains "${DOCTOR_OUTPUT}" "cenci on PATH is"

echo "case: with ~/.local/bin off PATH and no other cenci, the post-setup hook-health check still runs and no shadow is named (#1419)"
name=hh1419-install-no-path-cenci
hh1419_paths "${name}"
prepare_cache_hook_health_cenci "${hh_home}" claude healthy "cenci 2.43.1"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
[[ ! -e "${hh_bin}/cenci" ]]
step_section "${CASE_OUTPUT}" "Setting up cenci" "${WORK}/${name}/setup"
assert_contains "${WORK}/${name}/setup" "✓ hook health: healthy"
assert_contains "${CASE_CALLS}" "cache daemon hook-health"
assert_not_contains "${CASE_OUTPUT}" "cenci on PATH is"
assert_install_hook_health_never_updates "${CASE_OUTPUT}"

echo "case: doctor hard-fails when cosign is absent — cosign is a mandatory prerequisite for both the default verified piped install path (#626) and the update-mode bootstrap (#700), promoted from optional to required"
run_doctor_case_with_cosign doctor-cosign-absent claude absent
[[ "${DOCTOR_EXIT}" -ne 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cosign"
assert_contains "${DOCTOR_OUTPUT}" "install cosign"

echo "case: doctor reports cosign present without the absence warning (#626)"
run_doctor_case_with_cosign doctor-cosign-present claude present
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "cosign"
assert_not_contains "${DOCTOR_OUTPUT}" "install cosign"

echo "case: doctor fails when no supported client is available"
run_doctor_case doctor-none none
[[ "${DOCTOR_EXIT}" -ne 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "no supported client"

echo "case: host secrets in the parent env never reach captured calls or output (regression, #353)"
export OPENAI_API_KEY="sk-test-sentinel-should-not-leak"
export CONTEXT7_API_KEY="ctx7-test-sentinel-should-not-leak"
run_case sentinel-secrets claude
unset OPENAI_API_KEY CONTEXT7_API_KEY
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CALLS}" "sk-test-sentinel-should-not-leak"
assert_not_contains "${CASE_OUTPUT}" "sk-test-sentinel-should-not-leak"
assert_not_contains "${CASE_CALLS}" "ctx7-test-sentinel-should-not-leak"
assert_not_contains "${CASE_OUTPUT}" "ctx7-test-sentinel-should-not-leak"

# --- Direct coverage of the repo-root `cenci` wrapper itself (the stable
# front door installed at ~/.local/bin/cenci-installer): it decides whether
# to refresh the owning client's marketplace checkout before exec'ing
# install.sh, and refuses to run as an updater from an unmanaged copy.

echo "case: the cenci wrapper's --help skips the marketplace refresh entirely"
name=wrapper-help
home="${WORK}/${name}/home" bin="${WORK}/${name}/bin"
output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude

set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    "${home}/.claude/plugins/marketplaces/cenci/cenci" --help >"${output}" 2>&1
wrapper_help_exit=$?
set -e
[[ "${wrapper_help_exit}" -eq 0 ]]
assert_contains "${output}" "Usage:"
assert_not_contains "${calls}" "claude plugin marketplace update"

echo "case: the cenci wrapper still resolves ~/.claude when it is itself a symlink, and lets install.sh's own marketplace step register cenci at the resolved ref (no wrapper-side refresh needed since #625)"
name=wrapper-symlinked-claude-home
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
# make_common_tools already plants cosign ambiently (#700); this explicit
# call is kept for clarity even though it's now redundant, per the plan's
# fix for this test (this run now hits the update-mode bootstrap gate,
# which hard-requires cosign).
mock_cosign "${bin}"

real_claude_dir="${home}/dot-claude"
checkout="${real_claude_dir}/plugins/marketplaces/cenci"
mkdir -p "${checkout}"
cp "${ROOT}/cenci" "${checkout}/cenci"
chmod +x "${checkout}/cenci"
cp "${ROOT}/install.sh" "${checkout}/install.sh"
# install.sh loads install/lib from the sibling checkout (#1947).
mkdir -p "${checkout}/install/lib"
cp "${ROOT}/install/lib/"*.sh "${checkout}/install/lib/"
ln -s "${real_claude_dir}" "${home}/.claude"
prepare_bootstrap_cenci "${home}" claude

set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" ROOT="${ROOT}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    "${home}/.claude/plugins/marketplaces/cenci/cenci" update --yes >"${output}" 2>&1
wrapper_update_exit=$?
set -e
[[ "${wrapper_update_exit}" -eq 0 ]]
assert_contains "${calls}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v1.0.0"
assert_not_contains "${calls}" "claude plugin marketplace update cenci"

echo "case: the cenci wrapper refuses to update from an unexpected installer root, but --help still works"
name=wrapper-unexpected-root
plain="${WORK}/${name}/plain" bin="${WORK}/${name}/bin"
mkdir -p "${plain}" "${WORK}/${name}/home" "${bin}"
make_common_tools "${bin}"
cp "${ROOT}/cenci" "${plain}/cenci"
chmod +x "${plain}/cenci"
cp "${ROOT}/install.sh" "${plain}/install.sh"

update_output="${WORK}/${name}/update-output"
set +e
env -i HOME="${WORK}/${name}/home" PATH="${bin}" \
    "${plain}/cenci" update >"${update_output}" 2>&1
wrapper_root_update_exit=$?
set -e
[[ "${wrapper_root_update_exit}" -ne 0 ]]
assert_contains "${update_output}" "refusing to update from unexpected installer root"

help_output="${WORK}/${name}/help-output"
set +e
env -i HOME="${WORK}/${name}/home" PATH="${bin}" \
    "${plain}/cenci" --help >"${help_output}" 2>&1
wrapper_root_help_exit=$?
set -e
[[ "${wrapper_root_help_exit}" -eq 0 ]]
assert_contains "${help_output}" "Usage:"

# --- Supply chain: install.sh defaults to an immutable release tag instead
# of main (#590), via cenci_latest_ref() and a piped-only re-exec guard.

echo "case: a default piped run resolves the latest release tag and re-execs install.sh from it, even with a coincidentally-named readable file called 'bash' sitting in the caller's CWD (run_piped_case always plants one — see its doc comment) — proves the guard's bare-word/no-path-separator detection isn't fooled into a false 'from-file' read (#590 review fix)"
run_piped_case piped-default claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CURL_LOG}" "releases/latest"
assert_contains "${CASE_CURL_LOG}" "watch/v9.9.9"
assert_contains "${CASE_CURL_LOG}" "install.sh"
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: CENCI_REF=main skips release-tag resolution entirely on a piped run (#590)"
run_piped_case piped-cenci-ref-main claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_REF=main"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CURL_LOG}" "releases/latest"
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: --ref main skips release-tag resolution entirely on a piped run (#590)"
run_piped_case piped-ref-flag-main claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9" --ref main
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CURL_LOG}" "releases/latest"
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: an unresolvable release tag (offline / no releases yet) hard-fails with a clear error naming the CENCI_REF=main override, never a silent fall-through (#590, AC5)"
run_piped_case piped-resolve-failure claude "CENCI_FAKE_NO_RELEASE=1"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"

echo "case: a malformed/injected release-tag redirect (failing the ^(flow|watch|sandbox)/v[0-9]+.[0-9]+.[0-9]+\$ regex) is rejected and never flows into a download URL (#590, trust boundary)"
run_piped_case piped-malformed-tag claude "CENCI_FAKE_RELEASE_TAG=../../etc/passwd"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CURL_LOG}" "../../etc/passwd"

echo "case: a resolved release tag whose install.sh download is empty (curl -fsSL exits 0 on a truncated/dropped body) hard-fails with a clear error naming the CENCI_REF=main override, never a silent no-op (#590, AC5)"
run_piped_case piped-empty-download claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_FAKE_EMPTY_INSTALL=1"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"

# --- Supply chain: verify the release-pinned install.sh + install.sh.bundle
# with cosign before executing them (#626). Every case below reuses
# run_piped_case's default "cosign present, pass mode" mock unless
# specifically exercising cosign's own absence/failure.

echo "case: install.sh + install.sh.bundle both download successfully and cosign verify-blob succeeds — the verified installer proceeds to run (#626 AC2/AC7)"
run_piped_case piped-verify-valid claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CURL_LOG}" "install.sh.bundle"
assert_contains "${CASE_COSIGN_LOG}" "verify-blob"
assert_contains "${CASE_COSIGN_LOG}" "--certificate-identity-regexp"
assert_contains "${CASE_COSIGN_LOG}" "--certificate-oidc-issuer"
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: install.sh.bundle download failure hard-fails with a distinct message naming the bundle, never falls back to main (#626 AC2/AC4)"
run_piped_case piped-verify-missing-bundle claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_FAKE_MISSING_BUNDLE=1"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "could not download install.sh.bundle"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: an empty (but present) install.sh.bundle hard-fails with a distinct message, never falls back to main (#626 AC3/AC4)"
run_piped_case piped-verify-empty-bundle claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_FAKE_EMPTY_BUNDLE=1"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "install.sh.bundle"
assert_contains "${CASE_OUTPUT}" "was empty"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: a non-empty but corrupted/tampered install.sh download fails cosign verify-blob on the real byte mismatch, never falls back to main — testing is not limited to a zero-byte body (#626 AC3/AC4)"
run_piped_case piped-verify-corrupt-install claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_FAKE_CORRUPT_INSTALL=1"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "installer verification failed"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: cosign absent from PATH hard-fails with a distinct 'cosign not found' message, never falls back to main — cosign is a new mandatory prerequisite (#626)"
run_piped_case piped-verify-cosign-missing claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 COSIGN_MODE=absent"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "cosign not found"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: cosign present but verify-blob exits non-zero hard-fails with the same 'installer verification failed' message class as a corrupt install.sh, never falls back to main (#626 AC4)"
run_piped_case piped-verify-cosign-nonzero claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 COSIGN_MODE=fail"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "installer verification failed"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"

echo "case: a resolved release tag that is not watch/* (only watch releases publish and sign install.sh — flow/sandbox version bumps create bare tags with no Release object) is rejected by exec_pinned_installer's own prefix guard before any install.sh download is attempted, with a distinct message naming the invariant, never a confusing download 404 (#736)"
run_piped_case piped-verify-non-watch-prefix claude "CENCI_FAKE_RELEASE_TAG=flow/v1.0.0"
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "only watch/* releases publish a signed install.sh"
assert_not_contains "${CASE_CURL_LOG}" "/install.sh"

echo "case: a normal from-file install.sh run never re-execs itself via the piped-only pin block (regression — proves the piped-only guard can't break existing from-file suites, #590), but — per #625's Q1 — DOES resolve and pin the marketplace + plugin content to the default release ref since CENCI_REF is unset, not live main"
name=onfile-no-reexec-but-pins-default-ref
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
curl_log="${WORK}/${name}/curl-log"
mkdir -p "${home}" "${bin}"
: >"${calls}"
: >"${curl_log}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude

set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" ROOT="${ROOT}" CURL_LOG="${curl_log}" \
    CENCI_FAKE_RELEASE_TAG="watch/v9.9.9" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build >"${output}" 2>&1
onfile_no_probe_exit=$?
set -e
[[ "${onfile_no_probe_exit}" -eq 0 ]]
# The piped-only re-exec pin block never fires from a file: no fresh
# install.sh download is staged and re-exec'd (#590 regression).
assert_not_contains "${curl_log}" "/install.sh"
assert_contains "${calls}" "claude plugin install cenci@cenci"
# #625, Q1 + test case 2: a from-file run with CENCI_REF unset still
# resolves the latest release tag (a *different*, new call path than the
# #590 piped pin block above) and pins the marketplace + installed plugin
# content to it — never main.
assert_contains "${curl_log}" "releases/latest"
assert_contains "${calls}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"
assert_contains "${case_dir}/claude-installed-cenci" "watch/v9.9.9"
assert_not_contains "${case_dir}/claude-installed-cenci" "@main"

echo "case: cenci-installer update (from-file, CENCI_REF unset) also resolves and pins the marketplace + plugin content to the default release ref, never main — covers the update-mode dispatch path distinctly from plain install (#625, Q1)"
name=update-mode-pins-default-ref
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_codex "${bin}"
prepare_checkout "${home}" codex
prepare_bootstrap_cenci "${home}" codex
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CENCI_FAKE_RELEASE_TAG="watch/v9.9.9" \
    CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
    CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
    bash "${ROOT}/install.sh" --yes --no-build update >"${output}" 2>&1
update_mode_exit=$?
set -e
[[ "${update_mode_exit}" -eq 0 ]]
assert_contains "${calls}" "codex plugin marketplace add matteobortolazzo/cenci --ref watch/v9.9.9"
assert_contains "${case_dir}/codex-installed-cenci" "watch/v9.9.9"

# --- Supply chain: CENCI_REF/--ref pins marketplace manifests and installed
# plugin content — not just the installer re-exec — for every entry path
# (#625). See docs/getting-started.md and README.md for the user-facing
# summary of this contract.

echo "case: a default piped run (CENCI_FAKE_RELEASE_TAG set, CENCI_REF unset) pins the marketplace registration and installed plugin content to the resolved release ref, not main, for Claude (#625, test case 1)"
run_piped_case piped-default-ref-pin-claude claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"
assert_contains "${WORK}/piped-default-ref-pin-claude/claude-installed-cenci" "watch/v9.9.9"
assert_not_contains "${WORK}/piped-default-ref-pin-claude/claude-installed-cenci" "@main"

echo "case: a default piped run (CENCI_FAKE_RELEASE_TAG set, CENCI_REF unset) pins the marketplace registration and installed plugin content to the resolved release ref, not main, for Codex (#625, test case 1)"
run_piped_case piped-default-codex codex "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "codex plugin marketplace add matteobortolazzo/cenci --ref watch/v9.9.9"
assert_contains "${CASE_CALLS}" "codex plugin add cenci@cenci"
assert_contains "${WORK}/piped-default-codex/codex-installed-cenci" "watch/v9.9.9"
assert_not_contains "${WORK}/piped-default-codex/codex-installed-cenci" "main"

echo "case: an explicit --ref <tag-or-commit> (from-file) pins the marketplace + installed plugin content to exactly that ref for Claude, no resolution involved (#625, test case 3)"
run_case explicit-ref-claude claude --no-build --ref watch/v2.3.4
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v2.3.4"
assert_contains "${WORK}/explicit-ref-claude/claude-installed-cenci" "watch/v2.3.4"

echo "case: an explicit --ref <tag-or-commit> (from-file) pins the marketplace + installed plugin content to exactly that ref for Codex, no resolution involved (#625, test case 3)"
run_case explicit-ref-codex codex --no-build --ref watch/v2.3.4
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "codex plugin marketplace add matteobortolazzo/cenci --ref watch/v2.3.4"
assert_contains "${WORK}/explicit-ref-codex/codex-installed-cenci" "watch/v2.3.4"

echo "case: --ref main is the only path that actually registers the marketplace and installs plugin content at main for Claude (#625, test case 4, AC3)"
run_case explicit-main claude --no-build --ref main
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin marketplace add matteobortolazzo/cenci@main"
assert_contains "${WORK}/explicit-main/claude-installed-cenci" "main"

echo "case: CENCI_REF=main is the only path that actually registers the marketplace and installs plugin content at main for Codex (#625, test case 4, AC3)"
name=explicit-main-env
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_codex "${bin}"
prepare_checkout "${home}" codex
prepare_bootstrap_cenci "${home}" codex
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" CENCI_REF=main \
    CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
    CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
    bash "${ROOT}/install.sh" --yes --no-build >"${output}" 2>&1
explicit_main_env_exit=$?
set -e
[[ "${explicit_main_env_exit}" -eq 0 ]]
assert_contains "${calls}" "codex plugin marketplace add matteobortolazzo/cenci --ref main"
assert_contains "${case_dir}/codex-installed-cenci" "main"

echo "case: a malformed --ref value (space/shell metacharacter) is rejected before any marketplace mutation, never silently accepted (#625, test case 6)"
name=malformed-ref
run_case "${name}" claude --no-build --ref 'bad ref!'
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "invalid ref"
assert_not_contains "${CASE_CALLS}" "marketplace add"
assert_not_contains "${CASE_CALLS}" "marketplace remove"

echo "case: a --ref value containing a '..' path segment is rejected before any marketplace mutation — closes the gap where the ref_available manifest probe could resolve a different ref's content than what gets registered with the client CLI (#625 review fix)"
name=dotdot-ref
run_case "${name}" claude --no-build --ref '../cenci/main'
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "invalid ref"
assert_not_contains "${CASE_CALLS}" "marketplace add"
assert_not_contains "${CASE_CALLS}" "marketplace remove"

echo "case: a --ref value with a leading '-' is rejected before any marketplace mutation — closes the gap where Codex's --ref <value> invocation risks the value being misparsed as another flag (#625 review fix)"
name=leading-dash-ref
run_case "${name}" claude --no-build --ref '-x'
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "invalid ref"
assert_not_contains "${CASE_CALLS}" "marketplace add"
assert_not_contains "${CASE_CALLS}" "marketplace remove"

echo "case: a syntactically valid but unavailable ref (marketplace.json probe 404s) is rejected before any marketplace mutation, never falls through to main (#625, test case 7)"
name=unavailable-ref
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" CENCI_FAKE_REF_UNAVAILABLE=1 \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build --ref does-not-exist >"${output}" 2>&1
unavailable_ref_exit=$?
set -e
[[ "${unavailable_ref_exit}" -ne 0 ]]
assert_contains "${output}" "not available"
assert_contains "${output}" "CENCI_REF=main"
assert_not_contains "${calls}" "marketplace add"
assert_not_contains "${calls}" "@main"
assert_not_contains "${calls}" "--ref main"

echo "case: an unresolvable release (offline, no release published yet) hard-fails on a from-file cenci-installer update run with the CENCI_REF=main hint, before any marketplace mutation (#625, test case 8, Q2)"
name=unresolvable-release-from-file
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" CENCI_FAKE_NO_RELEASE=1 \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build update >"${output}" 2>&1
unresolvable_release_exit=$?
set -e
[[ "${unresolvable_release_exit}" -ne 0 ]]
assert_contains "${output}" "CENCI_REF=main"
assert_not_contains "${calls}" "marketplace add"
assert_not_contains "${calls}" "marketplace remove"

# --- cenci update bootstraps the resolved release's installer instead of
# trusting a stale local copy (#700): on installs pinned before #678, the
# installed installer's own step_marketplace can't move the pin, so
# `cenci update` was a permanent silent no-op. Every case below invokes the
# checkout's own install.sh directly (run_update_bootstrap_case), the same
# way the `cenci` wrapper execs it, so BASH_SOURCE[0] resolves inside the
# managed marketplace checkout and the new bootstrap gate can fire.

echo "case: AC1 - cenci update from a managed checkout registered at an old ref bootstraps the target release's installer and installs the new plugin versions through it, not the on-disk installer's own step_marketplace (verified via the ref that actually supplied installed content, not merely which ref was requested)"
name=update-bootstrap-repoints-stale-pin
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9" "watch/v0.27.7"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CURL_LOG}" "install.sh"
assert_contains "${CASE_COSIGN_LOG}" "verify-blob"
assert_contains "${WORK}/${name}/claude-installed-cenci" "watch/v9.9.9"
assert_not_contains "${WORK}/${name}/claude-installed-cenci" "watch/v0.27.7"

echo "case: AC2 - the update-mode bootstrap re-execs at most once — install.sh is fetched exactly one time from the resolved release, the child never re-enters the gate (#700)"
name=update-bootstrap-single-reexec
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9" ""
[[ "${CASE_EXIT}" -eq 0 ]]
[[ "$(grep -c '/install\.sh$' "${CASE_CURL_LOG}")" -eq 1 ]] # the slash keeps install-lib-uninstall.sh (#1979) from counting as an installer fetch

echo "case: AC3 - an explicit --ref suppresses the update-mode bootstrap entirely, even for a checkout whose currency can't be proven, and pins the marketplace + installed content to exactly that ref"
name=update-bootstrap-suppressed-by-ref-flag
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9" "" --ref watch/v2.3.4
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CURL_LOG}" "install.sh"
assert_not_contains "${CASE_COSIGN_LOG}" "verify-blob"
assert_contains "${WORK}/${name}/claude-installed-cenci" "watch/v2.3.4"

echo "case: AC3 - CENCI_REF=main suppresses the update-mode bootstrap entirely — the only path that actually pins the marketplace and installed plugin content to live main"
name=update-bootstrap-suppressed-by-cenci-ref-main
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_REF=main" ""
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_CURL_LOG}" "install.sh"
assert_not_contains "${CASE_COSIGN_LOG}" "verify-blob"
assert_contains "${WORK}/${name}/claude-installed-cenci" "main"

echo "case: AC4 - a dev run directly from the git source checkout (\$ROOT/install.sh update) never downloads or re-execs a pinned installer — the managed-checkout gate excludes a source checkout even though CENCI_REF is unset and its currency can't be proven"
name=update-dev-checkout-no-bootstrap
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
curl_log="${WORK}/${name}/curl-log"
mkdir -p "${home}" "${bin}"
: >"${calls}"
: >"${curl_log}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" ROOT="${ROOT}" CURL_LOG="${curl_log}" \
    CENCI_FAKE_RELEASE_TAG="watch/v9.9.9" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build update >"${output}" 2>&1
dev_checkout_update_exit=$?
set -e
[[ "${dev_checkout_update_exit}" -eq 0 ]]
assert_not_contains "${curl_log}" "/install.sh"
assert_contains "${calls}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"

echo "case: AC5 - cosign missing hard-fails the update-mode bootstrap with the actionable install-cosign message, never falling back to the stale local installer's own marketplace mutation"
name=update-bootstrap-cosign-missing
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 COSIGN_MODE=absent" ""
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "cosign not found"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "marketplace add"

echo "case: AC6 - a corrupted/tampered install.sh downloaded by the update-mode bootstrap fails cosign verification and never falls back to running the stale local installer's own marketplace mutation"
name=update-bootstrap-corrupt-install
mkdir -p "${WORK}/${name}"
printf 'watch/v0.27.7' >"${WORK}/${name}/claude-marketplace"
run_update_bootstrap_case "${name}" claude "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_FAKE_CORRUPT_INSTALL=1" ""
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "installer verification failed"
assert_contains "${CASE_OUTPUT}" "CENCI_REF=main"
assert_not_contains "${CASE_CALLS}" "marketplace add"

echo "case: AC9 - cenci update from a managed checkout already pinned at the resolved latest ref performs no installer download — the bootstrap skips its own re-exec when the checkout is provably current"
name=update-bootstrap-skips-when-current
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
curl_log="${WORK}/${name}/curl-log" cosign_log="${WORK}/${name}/cosign-log"
mkdir -p "${home}" "${bin}"
: >"${calls}"
: >"${curl_log}"
: >"${cosign_log}"
make_common_tools "${bin}"
make_claude "${bin}"
prepare_checkout "${home}" claude
prepare_git_tagged_checkout "${home}/.claude/plugins/marketplaces/cenci" "watch/v9.9.9"
prepare_bootstrap_cenci "${home}" claude
printf 'watch/v9.9.9' >"${case_dir}/claude-marketplace"
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" ROOT="${ROOT}" \
    CURL_LOG="${curl_log}" COSIGN_LOG="${cosign_log}" \
    CENCI_FAKE_RELEASE_TAG="watch/v9.9.9" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${home}/.claude/plugins/marketplaces/cenci/install.sh" --yes --no-build update >"${output}" 2>&1
already_current_exit=$?
set -e
[[ "${already_current_exit}" -eq 0 ]]
assert_contains "${curl_log}" "releases/latest"
assert_not_contains "${curl_log}" "/install.sh"

# --- cenci doctor: stale marketplace pin detection (#700). The only signal
# a stranded pre-#678 install can get — must warn (never fail doctor) on a
# stale pin, and must never conflate "couldn't determine latest" (offline)
# with "your pin is stale".

echo "case: AC7 - cenci doctor warns on a stale marketplace pin and prints the exact remove/re-add/update recovery commands, without failing doctor"
run_doctor_case_with_stale_pin_checkout doctor-stale-pin-warns claude "watch/v0.27.7" "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "claude plugin marketplace remove cenci"
assert_contains "${DOCTOR_OUTPUT}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"
assert_contains "${DOCTOR_OUTPUT}" "cenci update"

echo "case: AC8 - cenci doctor degrades gracefully when it can't reach the latest release (offline) — reports that it could not determine the latest release, and never claims the pin is stale or prints the stale-pin recovery commands"
run_doctor_case_with_stale_pin_checkout doctor-stale-pin-offline claude "watch/v1.0.0" "CENCI_FAKE_NO_RELEASE=1"
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "could not determine the latest release"
assert_not_contains "${DOCTOR_OUTPUT}" "claude plugin marketplace remove cenci"

# --- doc regression assertions (#630) ----------------------------------------
# Direct content checks against the checked-out repo's own doc files (no
# install.sh run involved) — the natural home per the plan's Assumptions,
# since no dedicated docs-guidance.test.sh exists yet and these are small,
# focused regression assertions alongside the installer's own doc-content
# conventions.

echo "case: the retired --docker (DooD host-socket) guidance is no longer present in the sandbox boundary diagram"
assert_not_contains "${ROOT}/docs/assets/cenci-sandbox-boundary.svg" "--docker mounts the host socket"

echo "case: watch/README.md's canonical CLI reference includes direct cenci open --dind and --no-dind examples"
assert_contains "${ROOT}/watch/README.md" "cenci open --dind"
assert_contains "${ROOT}/watch/README.md" "cenci open --no-dind"

echo "case: SECURITY.md describes DinD volumes as potentially sensitive application/build state"
assert_contains "${ROOT}/SECURITY.md" "potentially sensitive application/build state"

echo "case: SECURITY.md explains DinD retains an inner daemon and shared-kernel attack surface rather than implying VM-grade isolation"
assert_contains "${ROOT}/SECURITY.md" "inner daemon"
assert_contains "${ROOT}/SECURITY.md" "shared-kernel attack surface"
assert_not_contains "${ROOT}/SECURITY.md" "VM-grade isolation"

echo "case: optional host permissions reach both clients during install and update"
for host_mode in install update; do
    host_flags=()
    if [[ "${host_mode}" == update ]]; then host_flags=(update); fi
    run_case "host-grants-${host_mode}" dual --no-build ${host_flags[@]+"${host_flags[@]}"} --host-permissions --no-host-ccline
    [[ "${CASE_EXIT}" -eq 0 ]]
    jq -e '.permissions.allow | index("Bash(gh:*)")' "${CASE_HOME}/.claude/settings.json" >/dev/null
    assert_contains "${CASE_HOME}/.codex/rules/cenci-host.rules" 'prefix_rule(pattern=["gh"], decision="allow")'
done

echo "passed: client detection, installation, launchers, and summaries"
