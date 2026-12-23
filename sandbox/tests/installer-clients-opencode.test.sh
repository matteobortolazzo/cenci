#!/usr/bin/env bash
# OpenCode installer cases, including the contract case install.sh must never call the container-only seeding helper. Cross-client cases stay in installer-clients.test.sh.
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

echo "installer-clients-opencode.test.sh"

# --- OpenCode wiring (#491): install.sh has no HAS_OPENCODE detection,
# doctor_opencode_support, or step_opencode_setup yet, so every case below
# currently fails (RED). It's expected to pass end-to-end once #491 lands.
#
# Assumed doctor-output contract these cases pin down for the implementation
# to satisfy (mirrors doctor_codex_support's existing wording style):
#   "OpenCode detected" / "OpenCode not detected"            — Supported clients
#   "OpenCode <ver> supports cenci integration"               — diagnostic 1 (installed+version)
#   "OpenCode <ver> is unsupported — cenci requires 1.18.3 or newer"
#   "OpenCode provider authenticated" / "... not authenticated" — diagnostic 2
#   "OpenCode skills linked" / "OpenCode skills not linked"     — diagnostic 3 (part a)
#   "OpenCode plugin registered" / "OpenCode plugin not registered" — diagnostic 3 (part b)

echo "case: OpenCode absent does not alter Claude/Codex install output (regression guard, #491)"
run_case_opencode opencode-absent-install claude absent
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "claude plugin install cenci@cenci"
assert_not_contains "${CASE_OUTPUT}" "OpenCode"

echo "case: OpenCode absent still separates Claude/Codex detection from an explicit 'not detected' doctor line"
run_opencode_doctor_case opencode-absent-doctor claude absent
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Claude Code detected"
assert_contains "${DOCTOR_OUTPUT}" "OpenCode not detected"

echo "case: OpenCode detected reports itself and its version in doctor output"
run_opencode_doctor_case opencode-version-ok claude 1.18.3
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "OpenCode detected"
assert_contains "${DOCTOR_OUTPUT}" "OpenCode is temporarily disabled"

echo "case: an OpenCode version below 1.18.3 is flagged unsupported, not a hard doctor failure"
run_opencode_doctor_case opencode-version-old claude 1.17.0
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "OpenCode 1.17.0 is unsupported — cenci requires 1.18.3 or newer"

echo "case: OpenCode provider authentication is flagged absent when neither env vars nor auth.json are present"
run_opencode_doctor_case opencode-provider-absent claude 1.18.3
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "OpenCode provider not authenticated"

echo "case: OpenCode provider authentication is reported via an API key env var — no live API call"
name=opencode-provider-env
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
output="${WORK}/${name}/doctor-env-output"
set +e
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    ANTHROPIC_API_KEY="sk-ant-test-not-a-real-key" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
provider_env_exit=$?
set -e
[[ "${provider_env_exit}" -eq 0 ]]
assert_contains "${output}" "OpenCode provider authenticated"

echo "case: OpenCode provider authentication is also reported via ~/.local/share/opencode/auth.json"
name=opencode-provider-authjson
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
mkdir -p "${CASE_HOME}/.local/share/opencode"
printf '{}\n' >"${CASE_HOME}/.local/share/opencode/auth.json"
output="${WORK}/${name}/doctor-authjson-output"
set +e
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
provider_authjson_exit=$?
set -e
[[ "${provider_authjson_exit}" -eq 0 ]]
assert_contains "${output}" "OpenCode provider authenticated"

echo "case: OpenCode's cenci-integration diagnostics report independently — skills linked but the plugin not yet registered"
# Provisioned with opencode "absent" during the install run itself so
# step_opencode_setup never auto-links/auto-registers (which would otherwise
# fully complete both diagnostics before this case gets a chance to build a
# partial state — see the idempotent case below, which pins that a plain
# install run really does fully link+register when opencode is present).
# The opencode mock is added only for the follow-up doctor invocation, so
# doctor still detects and reports its version.
name=opencode-skills-only
run_case_opencode "${name}" claude absent
[[ "${CASE_EXIT}" -eq 0 ]]
make_opencode "${CASE_BIN}" 1.18.3
mkdir -p "${CASE_HOME}/.config/opencode/skills"
ln -s "${CASE_HOME}/.claude/plugins/marketplaces/cenci/flow/skills/testing" "${CASE_HOME}/.config/opencode/skills/testing"
output="${WORK}/${name}/doctor-output"
set +e
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
skills_only_exit=$?
set -e
[[ "${skills_only_exit}" -eq 0 ]]
assert_contains "${output}" "OpenCode is temporarily disabled"
assert_contains "${output}" "OpenCode skills linked"
assert_contains "${output}" "OpenCode plugin not registered"

echo "case: OpenCode's cenci-integration diagnostics report independently — plugin registered but skills not yet linked"
# Same "absent" provisioning rationale as the skills-only case above: keeps
# step_opencode_setup from auto-completing both diagnostics before this case
# builds its own partial (plugin-only) state.
name=opencode-plugin-only
run_case_opencode "${name}" claude absent
[[ "${CASE_EXIT}" -eq 0 ]]
make_opencode "${CASE_BIN}" 1.18.3
mkdir -p "${CASE_HOME}/.config/opencode"
printf '{"plugin": ["file://%s/watch/plugin/opencode"]}\n' "${CASE_HOME}/.claude/plugins/marketplaces/cenci" >"${CASE_HOME}/.config/opencode/opencode.json"
output="${WORK}/${name}/doctor-output"
set +e
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
plugin_only_exit=$?
set -e
[[ "${plugin_only_exit}" -eq 0 ]]
assert_contains "${output}" "OpenCode plugin registered"
assert_contains "${output}" "OpenCode skills not linked"

echo "case: install, rerun and update leave paused OpenCode untouched and quiet"
name=opencode-idempotent
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_OUTPUT}" "OpenCode"
[[ ! -e "${CASE_HOME}/.config/opencode" ]]

# Existing user configuration and skills must also survive install/update unchanged.
mkdir -p "${CASE_HOME}/.config/opencode/skills"
printf '{"theme":"dark","plugin":["user-plugin"],"permission":{"*":"ask"}}\n' >"${CASE_HOME}/.config/opencode/opencode.json"
cp "${CASE_HOME}/.config/opencode/opencode.json" "${WORK}/${name}/original-config"
printf 'user skill\n' >"${CASE_HOME}/.config/opencode/skills/my-skill"
second_output="${WORK}/${name}/second-run-output"
set +e
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build >"${second_output}" 2>&1
second_run_exit=$?
set -e
[[ "${second_run_exit}" -eq 0 ]]
assert_not_contains "${second_output}" "OpenCode"
cmp "${WORK}/${name}/original-config" "${CASE_HOME}/.config/opencode/opencode.json"
assert_contains "${CASE_HOME}/.config/opencode/skills/my-skill" "user skill"

update_output="${WORK}/${name}/update-output"
env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
    CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
    bash "${ROOT}/install.sh" update --yes --no-build >"${update_output}" 2>&1
assert_not_contains "${update_output}" "OpenCode"
cmp "${WORK}/${name}/original-config" "${CASE_HOME}/.config/opencode/opencode.json"
assert_contains "${CASE_HOME}/.config/opencode/skills/my-skill" "user skill"

echo "case: uninstall removes only cenci's OpenCode skill symlinks and plugin entry, preserving the user's own config and skills"
name=opencode-uninstall
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
# Seed a legacy installation; the paused installer must not recreate it.
mkdir -p "${CASE_HOME}/.config/opencode/skills"
ln -s "${CASE_HOME}/.claude/plugins/marketplaces/cenci/flow/skills/testing" "${CASE_HOME}/.config/opencode/skills/testing"
printf '{"plugin":["file://%s/watch/plugin/opencode"],"permission":{"*":"allow"},"autoupdate":false}\n' "${CASE_HOME}/.claude/plugins/marketplaces/cenci" >"${CASE_HOME}/.config/opencode/opencode.json"
echo "user content" >"${CASE_HOME}/.config/opencode/skills/my-own-skill"
jq '. + {"theme": "dark"}' "${CASE_HOME}/.config/opencode/opencode.json" >"${CASE_HOME}/.config/opencode/opencode.json.tmp"
mv "${CASE_HOME}/.config/opencode/opencode.json.tmp" "${CASE_HOME}/.config/opencode/opencode.json"

invoke_uninstall "${name}"
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
[[ ! -e "${CASE_HOME}/.config/opencode/skills/testing" ]]
[[ -f "${CASE_HOME}/.config/opencode/skills/my-own-skill" ]]
assert_contains "${CASE_HOME}/.config/opencode/opencode.json" "theme"
assert_contains "${CASE_HOME}/.config/opencode/opencode.json" "permission"
assert_contains "${CASE_HOME}/.config/opencode/opencode.json" "autoupdate"
assert_not_contains "${CASE_HOME}/.config/opencode/opencode.json" "watch/plugin/opencode"
# The legacy allow-all block survives (never auto-removed) but is flagged once.
jq -e '.permission == {"*":"allow"} and .autoupdate == false' "${CASE_HOME}/.config/opencode/opencode.json" >/dev/null
assert_allow_all_hint "${CASE_HOME}/.config/opencode/opencode.json"

# run_opencode_uninstall_case <name> <json> [NAME=value env...] — after a fresh
# install, seeds a legacy host opencode.json (the cenci-watch plugin spec is
# spliced into <json> at the __PLUGIN__ placeholder) at the path OpenCode
# resolves (XDG_CONFIG_HOME when passed), then uninstalls. Sets
# OPENCODE_CASE_CONFIG to that path plus UNINSTALL_EXIT/UNINSTALL_OUTPUT.
run_opencode_uninstall_case() {
    local name="$1" json="$2" config_dir
    shift 2
    run_case_opencode "${name}" claude 1.18.3
    [[ "${CASE_EXIT}" -eq 0 ]]
    config_dir="${CASE_HOME}/.config/opencode"
    local arg
    for arg in "$@"; do
        case "${arg}" in
        XDG_CONFIG_HOME=*) config_dir="${arg#XDG_CONFIG_HOME=}/opencode" ;;
        esac
    done
    OPENCODE_CASE_CONFIG="${config_dir}/opencode.json"
    mkdir -p "${config_dir}"
    printf '%s\n' "${json//__PLUGIN__/file://${CASE_HOME}/.claude/plugins/marketplaces/cenci/watch/plugin/opencode}" >"${OPENCODE_CASE_CONFIG}"
    invoke_uninstall "${name}" "$@"
}

echo "case: uninstall removes the plugin entry from a config holding only the plugin plus shorthand allow-all, then flags it without touching permission"
name=opencode-uninstall-shorthand
run_opencode_uninstall_case "${name}" '{"plugin":["__PLUGIN__"],"permission":"allow"}'
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
assert_contains "${UNINSTALL_OUTPUT}" "removed cenci's OpenCode plugin registration"
jq -e '(.plugin | length) == 0 and .permission == "allow"' "${OPENCODE_CASE_CONFIG}" >/dev/null
assert_allow_all_hint "${OPENCODE_CASE_CONFIG}"

echo "case: uninstall prints no allow-all hint for a non-global permission"
name=opencode-uninstall-nonglobal
run_opencode_uninstall_case "${name}" '{"plugin":["__PLUGIN__"],"permission":{"*":"ask","bash":"allow"}}'
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
assert_contains "${UNINSTALL_OUTPUT}" "removed cenci's OpenCode plugin registration"
assert_not_contains "${UNINSTALL_OUTPUT}" "older cenci versions may have added"
assert_not_contains "${UNINSTALL_OUTPUT}" "jq 'del(.permission, .autoupdate)'"

echo "case: uninstall prints no allow-all hint when permission is absent"
name=opencode-uninstall-no-permission
run_opencode_uninstall_case "${name}" '{"plugin":["__PLUGIN__"],"theme":"dark"}'
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
assert_contains "${UNINSTALL_OUTPUT}" "removed cenci's OpenCode plugin registration"
assert_not_contains "${UNINSTALL_OUTPUT}" "older cenci versions may have added"

echo "case: uninstall without jq prints only the existing manual-removal warning, no allow-all hint, and leaves the file byte-identical"
name=opencode-uninstall-no-jq
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
rm "${CASE_BIN}/jq"
mkdir -p "${CASE_HOME}/.config/opencode"
printf '{"plugin":["file://%s/.claude/plugins/marketplaces/cenci/watch/plugin/opencode"],"permission":"allow"}\n' "${CASE_HOME}" >"${CASE_HOME}/.config/opencode/opencode.json"
cp "${CASE_HOME}/.config/opencode/opencode.json" "${WORK}/${name}/fixture-original"
invoke_uninstall "${name}"
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
assert_contains "${UNINSTALL_OUTPUT}" "jq not found — remove the cenci plugin entry"
assert_not_contains "${UNINSTALL_OUTPUT}" "older cenci versions may have added"
cmp "${WORK}/${name}/fixture-original" "${CASE_HOME}/.config/opencode/opencode.json"

echo "case: uninstall still prints the allow-all hint when OpenCode is not detected (cleanup is not gated on HAS_OPENCODE)"
name=opencode-uninstall-undetected
run_case_opencode "${name}" claude absent
[[ "${CASE_EXIT}" -eq 0 ]]
undetected_config="${CASE_HOME}/.config/opencode/opencode.json"
mkdir -p "${CASE_HOME}/.config/opencode"
printf '{"plugin":["file://%s/.claude/plugins/marketplaces/cenci/watch/plugin/opencode"],"permission":{"*":"allow"}}\n' "${CASE_HOME}" >"${undetected_config}"
invoke_uninstall "${name}"
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
assert_contains "${UNINSTALL_OUTPUT}" "removed cenci's OpenCode plugin registration"
jq -e '(.plugin | length) == 0 and .permission == {"*":"allow"}' "${undetected_config}" >/dev/null
assert_allow_all_hint "${undetected_config}"

echo "case: with XDG_CONFIG_HOME set, uninstall cleans and flags \$XDG_CONFIG_HOME/opencode/opencode.json, not ~/.config"
name=opencode-uninstall-xdg
xdg_dir="${WORK}/${name}/xdg"
run_opencode_uninstall_case "${name}" '{"plugin":["__PLUGIN__"],"permission":{"*":"allow"}}' "XDG_CONFIG_HOME=${xdg_dir}"
[[ "${UNINSTALL_EXIT}" -eq 0 ]]
[[ "${OPENCODE_CASE_CONFIG}" == "${xdg_dir}/opencode/opencode.json" ]]
assert_contains "${UNINSTALL_OUTPUT}" "removed cenci's OpenCode plugin registration"
assert_not_contains "${OPENCODE_CASE_CONFIG}" "watch/plugin/opencode"
assert_allow_all_hint "${xdg_dir}/opencode/opencode.json"
assert_not_contains "${UNINSTALL_OUTPUT}" "${CASE_HOME}/.config/opencode/opencode.json"

echo "case: OpenCode plugin registration is recognized (install, doctor, and uninstall) even when find_plugin_path resolves watch/plugin/opencode via the plugin-cache fallback branch, not the marketplace checkout (#491 review fix — substring-matching bug)"
name=opencode-cache-fallback
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
make_opencode "${bin}" 1.18.3
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
prepare_opencode_cache_fallback_assets "${home}" claude
# Simulate the registration left by an older installer/cache layout.
mkdir -p "${home}/.config/opencode"
printf '{"plugin":["file://%s/.claude/plugins/cache/cenci/cenci-watch/1.0.0/opencode"]}\n' "${home}" >"${home}/.config/opencode/opencode.json"

set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" --yes --no-build >"${output}" 2>&1
cache_fallback_install_exit=$?
set -e
[[ "${cache_fallback_install_exit}" -eq 0 ]]
assert_not_contains "${output}" "OpenCode"
assert_contains "${home}/.config/opencode/opencode.json" "cenci-watch/1.0.0/opencode"

doctor_output="${WORK}/${name}/doctor-output"
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" doctor >"${doctor_output}" 2>&1
cache_fallback_doctor_exit=$?
set -e
[[ "${cache_fallback_doctor_exit}" -eq 0 ]]
assert_contains "${doctor_output}" "OpenCode plugin registered"

uninstall_output="${WORK}/${name}/uninstall-output"
set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    bash "${ROOT}/install.sh" uninstall --yes >"${uninstall_output}" 2>&1
cache_fallback_uninstall_exit=$?
set -e
[[ "${cache_fallback_uninstall_exit}" -eq 0 ]]
assert_not_contains "${home}/.config/opencode/opencode.json" "cenci-watch/1.0.0/opencode"

echo "case: a cenci-watch that never installs cannot register a deselected OpenCode plugin (#491)"
name=opencode-cenci-watch-deselected
case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
mkdir -p "${home}" "${bin}"
: >"${calls}"
make_common_tools "${bin}"
make_claude "${bin}"
make_opencode "${bin}" 1.18.3
prepare_checkout "${home}" claude
prepare_bootstrap_cenci "${home}" claude
prepare_opencode_checkout_assets "${home}" claude

set +e
env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
    CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
    CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
    CLAUDE_SKIP_INSTALL_PLUGIN="cenci-watch" \
    bash "${ROOT}/install.sh" --yes --no-build >"${output}" 2>&1
deselected_exit=$?
set -e
[[ "${deselected_exit}" -eq 1 ]]
assert_contains "${output}" "Claude Code could not confirm cenci-watch"
assert_not_contains "${output}" "Setting up OpenCode integration"
assert_not_contains "${output}" "OpenCode plugin registered"
[[ ! -e "${home}/.config/opencode/opencode.json" ]]

# --- Legacy host OpenCode allow-all (#1018): doctor warns, never modifies.

echo "case: doctor flags a host opencode.json granting global allow-all (shorthand, object, object with exceptions) without modifying it"
name=opencode-allow-all
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
allow_all_config="${CASE_HOME}/.config/opencode/opencode.json"
for allow_all_json in '{"permission":"allow"}' '{"permission":{"*":"allow"}}' '{"permission":{"*":"allow","bash":"ask"},"autoupdate":false}'; do
    opencode_doctor_with_fixture "${name}" "${allow_all_json}"
    assert_allow_all_warning "${allow_all_config}"
done

echo "case: doctor stays silent for non-global, absent, missing, invalid, non-object and per-agent permissions"
for silent_json in \
    '{"permission":{"*":"ask","bash":"allow"}}' \
    '{"theme":"dark"}' \
    '{"autoupdate":false}' \
    'not json {' \
    '[]' \
    '{"permission":true}' \
    '{"permission":[]}' \
    '{"agent":{"x":{"permission":{"*":"allow"}}}}'; do
    opencode_doctor_with_fixture "${name}" "${silent_json}"
    assert_no_allow_all_warning
done
rm -f "${allow_all_config}"
invoke_doctor "${name}"
assert_no_allow_all_warning
[[ ! -e "${allow_all_config}" ]]

echo "case: an allow-all finding is a warning only, so doctor's exit status matches the same config without permission"
opencode_doctor_with_fixture "${name}" '{"theme":"dark"}'
benign_doctor_exit="${DOCTOR_EXIT}"
[[ "${benign_doctor_exit}" -eq 0 ]]
opencode_doctor_with_fixture "${name}" '{"permission":{"*":"allow"}}'
assert_allow_all_warning "${allow_all_config}"
[[ "${DOCTOR_EXIT}" -eq "${benign_doctor_exit}" ]]

echo "case: with XDG_CONFIG_HOME set, doctor inspects \$XDG_CONFIG_HOME/opencode/opencode.json, not ~/.config"
xdg_dir="${WORK}/${name}/xdg"
mkdir -p "${xdg_dir}/opencode"
printf '{"permission":{"*":"allow"}}\n' >"${xdg_dir}/opencode/opencode.json"
rm -f "${allow_all_config}"
invoke_doctor "${name}" "XDG_CONFIG_HOME=${xdg_dir}"
assert_allow_all_warning "${xdg_dir}/opencode/opencode.json"
assert_not_contains "${DOCTOR_OUTPUT}" "${allow_all_config}"
printf '{"theme":"dark"}\n' >"${xdg_dir}/opencode/opencode.json"
opencode_doctor_with_fixture "${name}" '{"permission":{"*":"allow"}}' "XDG_CONFIG_HOME=${xdg_dir}"
assert_no_allow_all_warning

echo "case: doctor prints no allow-all warning when OpenCode is not detected, even with an allow-all host config"
name=opencode-allow-all-undetected
run_case_opencode "${name}" claude absent
[[ "${CASE_EXIT}" -eq 0 ]]
opencode_doctor_with_fixture "${name}" '{"permission":{"*":"allow"}}'
assert_not_contains "${DOCTOR_OUTPUT}" "OpenCode skills"
assert_not_contains "${DOCTOR_OUTPUT}" "grants global allow-all permissions"

echo "case: without jq on PATH doctor prints no allow-all line and its exit status matches a config without permission"
name=opencode-allow-all-no-jq
run_case_opencode "${name}" claude 1.18.3
[[ "${CASE_EXIT}" -eq 0 ]]
rm "${CASE_BIN}/jq"
opencode_doctor_with_fixture "${name}" '{"theme":"dark"}'
no_jq_benign_exit="${DOCTOR_EXIT}"
# Without jq doctor's required "jq" check fails, so the benign baseline is a
# known non-zero status (1) for exactly that reason, not an unrelated failure.
assert_contains "${DOCTOR_OUTPUT}" "install jq from your package manager"
[[ "${no_jq_benign_exit}" -eq 1 ]]
opencode_doctor_with_fixture "${name}" '{"permission":{"*":"allow"}}'
assert_no_allow_all_warning
[[ "${DOCTOR_EXIT}" -eq "${no_jq_benign_exit}" ]]

echo "case: contract — install.sh never calls or sources the container-only seeding helper (code lines; full-line comments are exempt)"
if references_container_seeder "${ROOT}/install.sh"; then
    echo "FAIL: ${ROOT}/install.sh references seed_opencode_config or sandbox/lib/opencode-config.sh on a code line" >&2
    exit 1
fi
# The library modules hold the code that moved out of install.sh (#1978, #1979).
for lib_module in "${ROOT}"/install/lib/*.sh; do
    if references_container_seeder "${lib_module}"; then
        echo "FAIL: ${lib_module} references seed_opencode_config or sandbox/lib/opencode-config.sh on a code line" >&2
        exit 1
    fi
done
# Non-vacuity: the detector must flag injected copies, and only on code lines.
contract_dir="${WORK}/seeder-contract"
mkdir -p "${contract_dir}"
cp "${ROOT}/install.sh" "${contract_dir}/injected-call.sh"
printf '%s\n' "seed_opencode_config \"\$f\" \"\$s\"" >>"${contract_dir}/injected-call.sh"
assert_detects_seeder_reference "${contract_dir}/injected-call.sh"
cp "${ROOT}/install.sh" "${contract_dir}/injected-source.sh"
printf '%s\n' "source \"\${dir}/sandbox/lib/opencode-config.sh\"" >>"${contract_dir}/injected-source.sh"
assert_detects_seeder_reference "${contract_dir}/injected-source.sh"
cp "${ROOT}/install.sh" "${contract_dir}/injected-relative-source.sh"
printf '%s\n' "source \"\${SCRIPT_DIR}/lib/opencode-config.sh\"" >>"${contract_dir}/injected-relative-source.sh"
assert_detects_seeder_reference "${contract_dir}/injected-relative-source.sh"
cp "${ROOT}/install.sh" "${contract_dir}/injected-trailing.sh"
printf '%s\n' 'true # seed_opencode_config' >>"${contract_dir}/injected-trailing.sh"
assert_detects_seeder_reference "${contract_dir}/injected-trailing.sh"
cp "${ROOT}/install.sh" "${contract_dir}/injected-comment.sh"
printf '%s\n' '	# re-enablement must never call seed_opencode_config' >>"${contract_dir}/injected-comment.sh"
if references_container_seeder "${contract_dir}/injected-comment.sh"; then
    echo "FAIL: a full-line comment naming seed_opencode_config must not trip the contract" >&2
    exit 1
fi

echo "passed: OpenCode installer cases"
