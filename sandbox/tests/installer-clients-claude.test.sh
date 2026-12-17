#!/usr/bin/env bash
# Claude-only installer cases. Cross-client cases stay in installer-clients.test.sh.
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

echo "installer-clients-claude.test.sh"

echo "case: Claude-only installs every component and prints only Claude launch guidance"
run_case claude claude
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"
assert_contains "${CASE_CALLS}" "claude plugin install cenci-watch@cenci"
assert_contains "${CASE_CALLS}" "claude plugin install cenci-sandbox@cenci"
assert_contains "${CASE_OUTPUT}" "cn ch|cs|co|cf"
assert_not_contains "${CASE_OUTPUT}" "cn xl|xt|xa|xs"
[[ -L "${CASE_HOME}/.local/bin/cn" ]]
[[ -x "${CASE_HOME}/.local/bin/cenci" ]]
[[ -x "${CASE_HOME}/.local/bin/cn" ]]
[[ ! -e "${CASE_HOME}/.local/bin/cenci-sand" ]]
assert_cenci_installer_utility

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

run_declared_case() {
    prepare_declared_case "$@"
    execute_declared_case
}

file_mode() {
    stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

assert_declared_repaired() {
    local backup
    [[ "${declared_exit}" -eq 0 ]]
    assert_contains "${case_dir}/claude-marketplace" "watch/v9.9.9"
    for plugin in cenci cenci-watch cenci-sandbox; do
        assert_contains "${case_dir}/claude-installed-${plugin}" "watch/v9.9.9"
    done
    jq -e --slurpfile original "${case_dir}/original-settings.json" \
        '. == ($original[0] | del(.extraKnownMarketplaces.cenci))' "${home}/.claude/settings.json" >/dev/null
    local backups=("${home}/.claude/settings.json.cenci-backup."*)
    [[ "${#backups[@]}" -eq 1 && -f "${backups[0]}" ]]
    backup="${backups[0]}"
    cmp "${case_dir}/original-settings.json" "${backup}"
    [[ "$(file_mode "${backup}")" = 600 ]]
    assert_contains "${output}" "${backup}"
    assert_not_contains "${output}" "so it tracks that source instead of"
}

echo "case: a registered unpinned user declaration is backed up and repaired to the selected release"
run_declared_case declared-registered yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
assert_declared_repaired
assert_before "${calls}" "claude plugin marketplace remove cenci" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"

echo "case: repairing settings preserves their original permissions and keeps the backup private"
prepare_declared_case declared-permissions yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
chmod 640 "${home}/.claude/settings.json"
execute_declared_case
assert_declared_repaired
[[ "$(file_mode "${home}/.claude/settings.json")" = 640 ]]

echo "case: repaired settings do not freeze the next update at the previous release"
execute_declared_case watch/v9.9.10
[[ "${declared_exit}" -eq 0 ]]
assert_contains "${case_dir}/claude-marketplace" "watch/v9.9.10"
assert_contains "${case_dir}/claude-installed-cenci" "watch/v9.9.10"
backups=("${home}/.claude/settings.json.cenci-backup."*)
[[ "${#backups[@]}" -eq 1 ]]

echo "case: an unregistered unpinned user declaration is repaired before registration"
run_declared_case declared-unregistered no '{"source":"github","repo":"matteobortolazzo/cenci"}'
assert_declared_repaired
assert_not_contains "${calls}" "claude plugin marketplace remove"

echo "case: declarations created by modern Claude add do not freeze subsequent updates"
prepare_declared_case declared-modern yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
execute_declared_case watch/v9.9.9 1
[[ "${declared_exit}" -eq 0 ]]
jq -e --slurpfile original "${case_dir}/original-settings.json" \
    '. == ($original[0] | del(.extraKnownMarketplaces.cenci))' "${home}/.claude/settings.json" >/dev/null
assert_contains "${case_dir}/claude-installed-cenci" "watch/v9.9.9"
backups=("${home}/.claude/settings.json.cenci-backup."*)
[[ "${#backups[@]}" -eq 2 ]]
for backup in "${backups[@]}"; do assert_contains "${output}" "${backup}"; done
execute_declared_case watch/v9.9.10 1
[[ "${declared_exit}" -eq 0 ]]
assert_contains "${case_dir}/claude-installed-cenci" "watch/v9.9.10"
jq -e '(.extraKnownMarketplaces | has("cenci")) | not' "${home}/.claude/settings.json" >/dev/null
backups=("${home}/.claude/settings.json.cenci-backup."*)
[[ "${#backups[@]}" -eq 3 ]]

for empty_ref in null '""'; do
    echo "case: a null or empty ref is still an unpinned user declaration"
    run_declared_case "declared-empty-${empty_ref//\"/empty}" yes "{\"source\":\"github\",\"repo\":\"matteobortolazzo/cenci\",\"ref\":${empty_ref}}"
    assert_declared_repaired
done

echo "case: an unregistered marketplace declared with a ref in extraKnownMarketplaces is added at the declared ref, not the resolved one"
run_declared_case declared-ref no '{"source":"github","repo":"matteobortolazzo/cenci","ref":"watch/v1.0.0"}'
[[ "${declared_exit}" -eq 0 ]]
assert_contains "${calls}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v1.0.0"
assert_not_contains "${calls}" "claude plugin marketplace add matteobortolazzo/cenci@watch/v9.9.9"
assert_contains "${output}" "watch/v9.9.9"
cmp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
assert_contains "${output}" "extraKnownMarketplaces.cenci"
assert_contains "${output}" "cenci update"

echo "case: managed declarations take precedence and preserve the unpinned user entry"
prepare_declared_case declared-managed no '{"source":"github","repo":"matteobortolazzo/cenci"}'
printf '%s\n' '{"extraKnownMarketplaces":{"cenci":{"source":{"source":"github","repo":"matteobortolazzo/cenci","ref":"watch/v2.0.0"}}}}' >"${case_dir}/managed-settings.json"
cp "${case_dir}/managed-settings.json" "${case_dir}/original-managed.json"
execute_declared_case
[[ "${declared_exit}" -eq 0 ]]
cmp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
cmp "${case_dir}/original-managed.json" "${case_dir}/managed-settings.json"
assert_contains "${case_dir}/claude-marketplace" "watch/v2.0.0"
assert_contains "${output}" "${case_dir}/managed-settings.json"
assert_contains "${output}" "administrator"

echo "case: invalid managed JSON prevents automatic user settings repair"
prepare_declared_case declared-invalid-managed yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
printf '{invalid json\n' >"${case_dir}/managed-settings.json"
execute_declared_case
cmp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
assert_not_contains "${calls}" "claude plugin marketplace remove"
assert_contains "${output}" "${case_dir}/managed-settings.json"

echo "case: custom sources and entry options are preserved"
for variant in custom-repo custom-source custom-entry invalid-ref; do
    prepare_declared_case "declared-${variant}" yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
    case "${variant}" in
        custom-repo) filter='.extraKnownMarketplaces.cenci.source.repo = "example/cenci"' ;;
        custom-source) filter='.extraKnownMarketplaces.cenci.source.path = "custom/marketplace.json"' ;;
        custom-entry) filter='.extraKnownMarketplaces.cenci.autoUpdate = true' ;;
        invalid-ref) filter='.extraKnownMarketplaces.cenci.source.ref = false' ;;
    esac
    jq "${filter}" "${home}/.claude/settings.json" >"${case_dir}/original-settings.json"
    cp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
    execute_declared_case
    [[ "${declared_exit}" -eq 0 ]]
    cmp "${case_dir}/original-settings.json" "${home}/.claude/settings.json"
    assert_contains "${case_dir}/claude-marketplace" "default-branch"
    assert_not_contains "${calls}" "claude plugin marketplace remove"
    assert_contains "${output}" "extraKnownMarketplaces.cenci"
done

echo "case: symlinked user settings are preserved with actionable instructions"
prepare_declared_case declared-symlink yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
mv "${home}/.claude/settings.json" "${case_dir}/linked-settings.json"
ln -s "${case_dir}/linked-settings.json" "${home}/.claude/settings.json"
execute_declared_case
[[ "${declared_exit}" -eq 0 && -L "${home}/.claude/settings.json" ]]
cmp "${case_dir}/original-settings.json" "${case_dir}/linked-settings.json"
assert_not_contains "${calls}" "claude plugin marketplace remove"
assert_contains "${output}" "extraKnownMarketplaces.cenci"
assert_contains "${output}" "cenci update"

echo "case: a concurrent settings edit is preserved and aborts marketplace and plugin changes"
prepare_declared_case declared-concurrent yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
jq '.permissions.deny += ["Read(concurrent-secret)"]' "${home}/.claude/settings.json" >"${case_dir}/concurrent-settings.json"
mv "${bin}/cmp" "${bin}/cmp-real"
cat >"${bin}/cmp" <<EOF
#!/bin/sh
case "\$*" in
    *settings.json.cenci-backup.*) cp "${case_dir}/concurrent-settings.json" "${home}/.claude/settings.json" ;;
esac
exec "${bin}/cmp-real" "\$@"
EOF
chmod +x "${bin}/cmp"
execute_declared_case
[[ "${declared_exit}" -ne 0 ]]
cmp "${case_dir}/concurrent-settings.json" "${home}/.claude/settings.json"
assert_contains "${case_dir}/claude-marketplace" "default-branch"
assert_not_contains "${calls}" "claude plugin marketplace remove"
assert_not_contains "${calls}" "claude plugin marketplace add"
assert_not_contains "${calls}" "claude plugin install"
assert_not_contains "${calls}" "claude plugin update"

echo "case: modern Claude declaration cleanup failure is reported before plugin installation"
prepare_declared_case declared-modern-cleanup-failure yes '{"source":"github","repo":"matteobortolazzo/cenci"}'
mv "${bin}/mv" "${bin}/mv-real"
cat >"${bin}/mv" <<EOF
#!/bin/sh
case "\$*" in
    *settings.json.cenci-tmp.*)
        if grep -Fxq 'watch/v9.9.9' "${case_dir}/claude-marketplace"; then exit 1; fi
        ;;
esac
exec "${bin}/mv-real" "\$@"
EOF
chmod +x "${bin}/mv"
execute_declared_case watch/v9.9.9 1
[[ "${declared_exit}" -ne 0 ]]
assert_contains "${case_dir}/claude-marketplace" "watch/v9.9.9"
jq -e --slurpfile original "${case_dir}/original-settings.json" \
    '. == ($original[0] | .extraKnownMarketplaces.cenci.source.ref = "watch/v9.9.9")' "${home}/.claude/settings.json" >/dev/null
assert_not_contains "${calls}" "claude plugin install"
assert_not_contains "${calls}" "claude plugin update"
assert_contains "${output}" "generated settings declaration could not be cleaned up"
assert_contains "${output}" "extraKnownMarketplaces.cenci"
assert_contains "${output}" "cenci update"

echo "case: install repairs a missing core plugin without substring false positives"
name=repair-missing-core
mkdir -p "${WORK}/${name}"
touch "${WORK}/${name}/claude-marketplace"
touch "${WORK}/${name}/claude-installed-cenci-watch"
touch "${WORK}/${name}/claude-installed-cenci-sandbox"
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"
assert_contains "${CASE_CALLS}" "claude plugin update cenci-watch@cenci"
assert_contains "${CASE_CALLS}" "claude plugin update cenci-sandbox@cenci"

echo "case: rerunning install updates every existing required plugin"
name=reconcile-existing
mkdir -p "${WORK}/${name}"
touch "${WORK}/${name}/claude-marketplace"
for p in cenci cenci-watch cenci-sandbox; do
    touch "${WORK}/${name}/claude-installed-${p}"
done
run_case "${name}" claude
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin update cenci@cenci"
assert_contains "${CASE_CALLS}" "claude plugin update cenci-watch@cenci"
assert_contains "${CASE_CALLS}" "claude plugin update cenci-sandbox@cenci"

echo "case: a plugin-list query failure is visible and non-zero, not a false 'not installed'"
name=list-failure
mkdir -p "${WORK}/${name}"
touch "${WORK}/${name}/claude-marketplace" "${WORK}/${name}/claude-list-fail"
run_case "${name}" claude
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "could not query installed plugins"

echo "passed: Claude installer cases"
