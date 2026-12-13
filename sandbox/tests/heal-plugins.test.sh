#!/bin/bash
# Tests for the installed_plugins.json healing logic in
# sandbox/lib/migrate-settings.sh.
#
# An interrupted plugin auto-install leaves installed_plugins.json recording an
# installPath whose cache directory was never populated. Claude Code trusts the
# metadata, skips reinstall, finds no skill files, and every skill of that
# plugin becomes "Unknown command" — permanently, because nothing self-heals.
# These tests assert heal_plugin_installs() drops exactly the broken records so
# Claude Code reinstalls on next launch.
#
# Runs on the host with the system `jq` — no Docker required. Sources the same
# heal_plugin_installs() the entrypoint uses.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=../lib/migrate-settings.sh
source "${SCRIPT_DIR}/../lib/migrate-settings.sh"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/assert.sh
source "${SCRIPT_DIR}/lib/assert.sh"

# Neutralize any ambient CENCI_AGENT_CLI so every ${CENCI_AGENT_CLI:-claude} /
# ${CENCI_AGENT_CLI:-codex} fallback in migrate-settings.sh falls through to
# the bare name, which resolves through this suite's PATH="${FAKE_BIN}:${PATH}"
# overrides instead of an ambient absolute path.
unset CENCI_AGENT_CLI

# Likewise neutralize any ambient CENCI_SANDBOX_PLUGINS (suites can run inside a
# sandbox container that has it set) so cases without an explicit assignment see
# the unset/default behavior.
unset CENCI_SANDBOX_PLUGINS

# assert_file_jq <label> <file> <jq-filter-that-must-be-true>
assert_file_jq() {
    local label="$1" file="$2" filter="$3"
    if jq -e "${filter}" "${file}" >/dev/null 2>&1; then
        pass
    else
        fail "${label} (filter: ${filter})"
    fi
}

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

# new_case <name>: fresh fake plugins dir in PLUGINS_DIR, path to the metadata
# file in META.
new_case() {
    PLUGINS_DIR="${WORK}/$1/plugins"
    META="${PLUGINS_DIR}/installed_plugins.json"
    mkdir -p "${PLUGINS_DIR}"
}

# seed_cache <marketplace/plugin/version>: create a populated-looking cache dir
# and echo its absolute path.
seed_cache() {
    local dir="${PLUGINS_DIR}/cache/$1"
    mkdir -p "${dir}"
    touch "${dir}/plugin.json"
    echo "${dir}"
}

echo "heal-plugins.test.sh"

# ── Case 1: healthy metadata is left untouched ────────────────────
new_case healthy
GOOD_PATH="$(seed_cache cenci/cenci/3.0.0)"
cat > "${META}" <<EOF
{"version":2,"plugins":{"cenci@cenci":[{"scope":"user","installPath":"${GOOD_PATH}","version":"3.0.0"}]}}
EOF
BEFORE="$(jq -S . "${META}")"
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: healthy metadata untouched"
if [[ -f "${META}" && "$(jq -S . "${META}")" == "${BEFORE}" ]]; then
    pass
else
    fail "healthy installed_plugins.json was modified or removed"
fi

# ── Case 2: one broken plugin among two → only the broken one dropped ─
new_case one-broken
GOOD_PATH="$(seed_cache cenci/cenci-watch/2.2.1)"
cat > "${META}" <<EOF
{"version":2,"plugins":{
  "cenci-watch@cenci":[{"scope":"user","installPath":"${GOOD_PATH}","version":"2.2.1"}],
  "cenci@cenci":[{"scope":"user","installPath":"${PLUGINS_DIR}/cache/cenci/cenci/3.0.0","version":"3.0.0"}]
}}
EOF
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: one broken plugin among two"
assert_file_jq "drops the plugin with a missing installPath" "${META}" '.plugins | has("cenci@cenci") | not'
assert_file_jq "keeps the healthy plugin"                    "${META}" '.plugins["cenci-watch@cenci"][0].version == "2.2.1"'
assert_file_jq "preserves the version field"                 "${META}" '.version == 2'

# ── Case 3: one broken record inside a plugin's record array ─────
new_case one-broken-record
GOOD_PATH="$(seed_cache cenci/cenci/3.0.0)"
cat > "${META}" <<EOF
{"version":2,"plugins":{"cenci@cenci":[
  {"scope":"user","installPath":"${GOOD_PATH}","version":"3.0.0"},
  {"scope":"user","installPath":"${PLUGINS_DIR}/cache/cenci/cenci/2.9.0","version":"2.9.0"}
]}}
EOF
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: one broken record inside a plugin"
assert_file_jq "drops only the broken record" "${META}" '.plugins["cenci@cenci"] | length == 1'
assert_file_jq "keeps the healthy record"     "${META}" '.plugins["cenci@cenci"][0].version == "3.0.0"'

# ── Case 4: all installPaths missing → empty plugins object ──────
new_case all-broken
cat > "${META}" <<EOF
{"version":2,"plugins":{"cenci@cenci":[{"scope":"user","installPath":"${PLUGINS_DIR}/cache/cenci/cenci/3.0.0","version":"3.0.0"}]}}
EOF
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: all installPaths missing"
assert_file_jq "file is still valid JSON with empty plugins" "${META}" '.plugins == {}'
assert_file_jq "preserves the version field"                 "${META}" '.version == 2'

# ── Case 5: invalid JSON → file removed so Claude Code regenerates it ─
new_case invalid-json
echo 'not json {' > "${META}"
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: invalid JSON"
if [[ ! -e "${META}" ]]; then
    pass
else
    fail "invalid installed_plugins.json was not removed"
fi

# ── Case 6: no metadata file → no-op, no error ────────────────────
new_case no-file
echo "case: no metadata file"
if heal_plugin_installs "${PLUGINS_DIR}" && [[ ! -e "${META}" ]]; then
    pass
else
    fail "missing installed_plugins.json should be a successful no-op"
fi

# ── Case 7: idempotency ──────────────────────────────────────────
new_case idempotent
GOOD_PATH="$(seed_cache cenci/cenci-watch/2.2.1)"
cat > "${META}" <<EOF
{"version":2,"plugins":{
  "cenci-watch@cenci":[{"scope":"user","installPath":"${GOOD_PATH}","version":"2.2.1"}],
  "cenci@cenci":[{"scope":"user","installPath":"${PLUGINS_DIR}/cache/cenci/cenci/3.0.0","version":"3.0.0"}]
}}
EOF
heal_plugin_installs "${PLUGINS_DIR}"
ONCE="$(jq -S . "${META}")"
heal_plugin_installs "${PLUGINS_DIR}"
TWICE="$(jq -S . "${META}")"
echo "case: idempotency"
if [[ "${ONCE}" == "${TWICE}" ]]; then
    pass
else
    fail "running heal twice differs from running it once"
fi

####################################################################
# provision_plugins tests
#
# Claude Code 2.1.207's settings-driven auto-install (enabledPlugins +
# extraKnownMarketplaces) writes installed_plugins.json without ever
# populating plugins/cache/ — deterministic, reproduced on a bare
# `claude -p "hi"`. provision_plugins() stops trusting that path and
# calls the official `claude plugin marketplace add` / `claude plugin
# install` CLI directly, which is idempotent and (per manual testing)
# repairs a metadata-present/cache-missing state on its own.
#
# `claude` is stubbed with a recording fake prepended to PATH: it logs
# every invocation to CLAUDE_FAKE_LOG and, unless CLAUDE_FAKE_EXIT is
# set, simulates the side effects a real install/marketplace-add would
# have (populates marketplaces/<name> or cache/<mkt>/<plugin>/<version>
# plus a matching installed_plugins.json entry) so the heal->provision
# composition case can be exercised without Docker or a real network.
####################################################################

FAKE_BIN="${WORK}/fake-bin"
mkdir -p "${FAKE_BIN}"

# make_fake_claude: (re)writes the fake `claude` executable. Reads
# CLAUDE_FAKE_LOG, CLAUDE_FAKE_CWD_LOG, CLAUDE_FAKE_PLUGINS_DIR,
# CLAUDE_FAKE_MARKETPLACE and (optionally) CLAUDE_FAKE_EXIT and
# CLAUDE_FAKE_FAIL_SCOPE from the environment at call time.
#
# It is scope-aware like the real CLI: `--scope <s>` is parsed (no flag means
# `user`), `plugin update` rewrites only the record of that scope -- a
# local/project record only when its projectPath equals the fake's cwd -- and
# `plugin install` replaces or appends only the user-scope record. Every call
# logs "$*" to CLAUDE_FAKE_LOG and "$*<TAB>$PWD" to CLAUDE_FAKE_CWD_LOG, so a
# test can assert both the exact command line and the directory it ran from.
# CLAUDE_FAKE_FAIL_SCOPE makes `plugin update` exit 1 for that one scope.
make_fake_claude() {
    cat > "${FAKE_BIN}/claude" <<'FAKE'
#!/bin/bash
echo "$*" >> "${CLAUDE_FAKE_LOG}"
printf '%s\t%s\n' "$*" "${PWD}" >> "${CLAUDE_FAKE_CWD_LOG:-/dev/null}"
if [[ "${CLAUDE_FAKE_EXIT:-0}" -ne 0 ]]; then
    exit "${CLAUDE_FAKE_EXIT}"
fi
scope=user
prev=""
for arg in "$@"; do
    [[ "${prev}" == "--scope" ]] && scope="${arg}"
    prev="${arg}"
done
if [[ "$1" == "plugin" && "$2" == "marketplace" && "$3" == "add" ]]; then
    mkdir -p "${CLAUDE_FAKE_PLUGINS_DIR}/marketplaces/${CLAUDE_FAKE_MARKETPLACE}"
elif [[ "$1" == "plugin" && "$2" == "marketplace" && "$3" == "update" ]]; then
    : # refresh is a no-op: tests seed marketplace.json directly
elif [[ "$1" == "plugin" && "$2" == "update" ]]; then
    if [[ -n "${CLAUDE_FAKE_FAIL_SCOPE:-}" && "${CLAUDE_FAKE_FAIL_SCOPE}" == "${scope}" ]]; then
        exit 1
    fi
    spec="$3"
    plugin="${spec%@*}"
    mkt="${spec#*@}"
    manifest="${CLAUDE_FAKE_PLUGINS_DIR}/marketplaces/${mkt}/.claude-plugin/marketplace.json"
    version="$(jq -r --arg name "${plugin}" '[.plugins[]? | select(.name == $name) | .version][0]' "${manifest}")"
    cache_dir="${CLAUDE_FAKE_PLUGINS_DIR}/cache/${mkt}/${plugin}/${version}"
    mkdir -p "${cache_dir}"
    touch "${cache_dir}/plugin.json"
    meta="${CLAUDE_FAKE_PLUGINS_DIR}/installed_plugins.json"
    jq --arg key "${spec}" --arg path "${cache_dir}" --arg v "${version}" \
        --arg s "${scope}" --arg cwd "${PWD}" \
        '.plugins[$key] = ((.plugins[$key] // []) | map(
            if ((.scope // "user") == $s) and ($s == "user" or .projectPath == $cwd)
            then .version = $v | .installPath = $path
            else . end))' \
        "${meta}" > "${meta}.tmp" && mv "${meta}.tmp" "${meta}"
elif [[ "$1" == "plugin" && "$2" == "install" ]]; then
    spec="$3"
    plugin="${spec%@*}"
    mkt="${spec#*@}"
    cache_dir="${CLAUDE_FAKE_PLUGINS_DIR}/cache/${mkt}/${plugin}/1.0.0"
    mkdir -p "${cache_dir}"
    touch "${cache_dir}/plugin.json"
    meta="${CLAUDE_FAKE_PLUGINS_DIR}/installed_plugins.json"
    [[ -f "${meta}" ]] || echo '{"version":2,"plugins":{}}' > "${meta}"
    jq --arg key "${spec}" --arg path "${cache_dir}" \
        '{"scope":"user","installPath":$path,"version":"1.0.0"} as $rec
         | (.plugins[$key] // []) as $cur
         | .plugins[$key] = (
             if any($cur[]; (.scope // "user") == "user")
             then $cur | map(if (.scope // "user") == "user" then $rec else . end)
             else $cur + [$rec] end)' \
        "${meta}" > "${meta}.tmp" && mv "${meta}.tmp" "${meta}"
fi
exit 0
FAKE
    chmod +x "${FAKE_BIN}/claude"
}

# new_provision_case <name>: fresh fake plugins dir + fake claude log, no
# claude on PATH by default (tests opt in with WITH_FAKE_CLAUDE).
new_provision_case() {
    PLUGINS_DIR="${WORK}/$1/plugins"
    mkdir -p "${PLUGINS_DIR}"
    CLAUDE_FAKE_LOG="${WORK}/$1/claude.log"
    : > "${CLAUDE_FAKE_LOG}"
    export CLAUDE_FAKE_LOG
    CLAUDE_FAKE_CWD_LOG="${WORK}/$1/claude-cwd.log"
    : > "${CLAUDE_FAKE_CWD_LOG}"
    export CLAUDE_FAKE_CWD_LOG
    export CLAUDE_FAKE_PLUGINS_DIR="${PLUGINS_DIR}"
    export CLAUDE_FAKE_MARKETPLACE="cenci"
    unset CLAUDE_FAKE_EXIT CLAUDE_FAKE_FAIL_SCOPE
}

log_count() {
    wc -l < "${CLAUDE_FAKE_LOG}" | tr -d ' '
}

echo
echo "provision_plugins tests"

# ── Case 8: no claude on PATH → no-op, exit 0 ─────────────────────
new_provision_case no-claude
PATH_NO_CLAUDE="$(echo "${PATH}" | tr ':' '\n' | grep -v "^${FAKE_BIN}$" | paste -sd: -)"
echo "case: no claude on PATH"
if PATH="${PATH_NO_CLAUDE}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch; then
    pass
else
    fail "provision_plugins should return 0 when claude is not on PATH"
fi

# ── Case 9: marketplace present + both plugins already installed → zero calls ─
new_provision_case already-provisioned
make_fake_claude
mkdir -p "${PLUGINS_DIR}/marketplaces/cenci"
AF_PATH="${PLUGINS_DIR}/cache/cenci/cenci/3.0.0"
AW_PATH="${PLUGINS_DIR}/cache/cenci/cenci-watch/2.2.1"
mkdir -p "${AF_PATH}" "${AW_PATH}"
cat > "${PLUGINS_DIR}/installed_plugins.json" <<EOF
{"version":2,"plugins":{
  "cenci@cenci":[{"scope":"user","installPath":"${AF_PATH}","version":"3.0.0"}],
  "cenci-watch@cenci":[{"scope":"user","installPath":"${AW_PATH}","version":"2.2.1"}]
}}
EOF
echo "case: already provisioned"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations, got $(log_count): $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 10: marketplace dir missing → marketplace add invoked ───
new_provision_case missing-marketplace
make_fake_claude
AF_PATH="${PLUGINS_DIR}/cache/cenci/cenci/3.0.0"
mkdir -p "${AF_PATH}"
cat > "${PLUGINS_DIR}/installed_plugins.json" <<EOF
{"version":2,"plugins":{"cenci@cenci":[{"scope":"user","installPath":"${AF_PATH}","version":"3.0.0"}]}}
EOF
echo "case: marketplace dir missing"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci
if grep -q "^plugin marketplace add matteobortolazzo/cenci$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected 'plugin marketplace add matteobortolazzo/cenci' in log: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 11: one plugin missing from metadata → exactly one install call ─
new_provision_case one-missing-plugin
make_fake_claude
mkdir -p "${PLUGINS_DIR}/marketplaces/cenci"
AW_PATH="${PLUGINS_DIR}/cache/cenci/cenci-watch/2.2.1"
mkdir -p "${AW_PATH}"
cat > "${PLUGINS_DIR}/installed_plugins.json" <<EOF
{"version":2,"plugins":{"cenci-watch@cenci":[{"scope":"user","installPath":"${AW_PATH}","version":"2.2.1"}]}}
EOF
echo "case: one plugin missing from metadata"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch
INSTALL_CALLS="$(grep -c "^plugin install " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${INSTALL_CALLS}" -eq 1 ]] && grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly one 'plugin install cenci@cenci', got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 12: heal -> provision composition ────────────────────────
new_provision_case heal-then-provision
make_fake_claude
mkdir -p "${PLUGINS_DIR}/marketplaces/cenci"
cat > "${PLUGINS_DIR}/installed_plugins.json" <<EOF
{"version":2,"plugins":{"cenci@cenci":[{"scope":"user","installPath":"${PLUGINS_DIR}/cache/cenci/cenci/3.0.0","version":"3.0.0"}]}}
EOF
heal_plugin_installs "${PLUGINS_DIR}"
echo "case: heal drops broken record, provision reinstalls it"
assert_file_jq "heal dropped the broken record first" "${PLUGINS_DIR}/installed_plugins.json" '.plugins == {}'
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci
assert_file_jq "provision reinstalled cenci" "${PLUGINS_DIR}/installed_plugins.json" '.plugins["cenci@cenci"][0].installPath | length > 0'
if grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected provision to reinstall the plugin heal dropped: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 13: claude exits 1 → provision still returns 0 (never blocks boot) ─
new_provision_case claude-fails
make_fake_claude
export CLAUDE_FAKE_EXIT=1
echo "case: claude failures never block boot"
if PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch 2>/dev/null; then
    pass
else
    fail "provision_plugins must return 0 even when claude fails"
fi
unset CLAUDE_FAKE_EXIT

# ── Case 14: idempotency — second run makes zero claude calls ────
new_provision_case provision-idempotent
make_fake_claude
echo "case: idempotency"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch >/dev/null
FIRST_RUN_CALLS="$(log_count)"
: > "${CLAUDE_FAKE_LOG}"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch >/dev/null
SECOND_RUN_CALLS="$(log_count)"
if [[ "${FIRST_RUN_CALLS}" -gt 0 && "${SECOND_RUN_CALLS}" -eq 0 ]]; then
    pass
else
    fail "expected calls on first run and zero on second, got ${FIRST_RUN_CALLS} then ${SECOND_RUN_CALLS}"
fi

####################################################################
# update_plugins tests
#
# provision_plugins only installs what's missing — it never version-checks,
# so an existing home volume keeps stale plugins forever while the
# marketplace auto-bumps on every push to main. update_plugins() refreshes
# the marketplace clone (`claude plugin marketplace update`), then checks every
# installed_plugins.json record on its own against the clone's marketplace.json
# and runs one `claude plugin update <key> --scope <scope>` per stale
# user/project/local record (local/project from the record's projectPath;
# managed records are never touched). A stamp file TTL-gates the whole pass
# (ttl 0 = forced, the manual `cenci sandbox update-plugins` path), and like
# provisioning it never blocks boot.
####################################################################

STAMP_NAME=".cenci-sand-update-stamp"
TAB="$(printf '\t')"

# seed_marketplace <version>: write a marketplace.json advertising cenci
# and cenci-watch at <version> in the fake marketplace clone.
seed_marketplace() {
    local dir="${PLUGINS_DIR}/marketplaces/cenci/.claude-plugin"
    mkdir -p "${dir}"
    jq -n --arg v "$1" \
        '{name:"cenci", plugins:[{name:"cenci",version:$v},{name:"cenci-watch",version:$v}]}' \
        > "${dir}/marketplace.json"
}

# seed_installed <plugin> <version>: populated cache dir + metadata record.
seed_installed() {
    local path meta="${PLUGINS_DIR}/installed_plugins.json"
    path="$(seed_cache "cenci/$1/$2")"
    [[ -f "${meta}" ]] || echo '{"version":2,"plugins":{}}' > "${meta}"
    jq --arg key "$1@cenci" --arg path "${path}" --arg v "$2" \
        '.plugins[$key] = [{"scope":"user","installPath":$path,"version":$v}]' \
        "${meta}" > "${meta}.tmp" && mv "${meta}.tmp" "${meta}"
}

# seed_record <plugin> <version> <scope> [projectPath|--absent]: append one
# more record (populated cache dir) to the plugin's record array without
# touching the others. With no fourth argument, or --absent, the record has no
# projectPath key; any other value (including "") is stored verbatim.
seed_record() {
    local path meta="${PLUGINS_DIR}/installed_plugins.json" has_pp=false
    if [[ $# -ge 4 && "$4" != "--absent" ]]; then has_pp=true; fi
    path="$(seed_cache "cenci/$1/$2")"
    [[ -f "${meta}" ]] || echo '{"version":2,"plugins":{}}' > "${meta}"
    jq --arg key "$1@cenci" --arg path "${path}" --arg v "$2" --arg s "$3" \
        --argjson has_pp "${has_pp}" --arg pp "${4:-}" \
        '{"scope":$s,"installPath":$path,"version":$v} as $base
         | (if $has_pp then $base | .projectPath = $pp else $base end) as $rec
         | .plugins[$key] = ((.plugins[$key] // []) + [$rec])' \
        "${meta}" > "${meta}.tmp" && mv "${meta}.tmp" "${meta}"
}

# scope_records <plugin> <scope>: the plugin's records of one scope as sorted
# compact JSON (a missing scope key counts as user), for before/after equality.
scope_records() {
    jq -S -c --arg key "$1@cenci" --arg s "$2" \
        '[(.plugins[$key] // [])[] | select((.scope // "user") == $s)]' \
        "${PLUGINS_DIR}/installed_plugins.json"
}

# assert_log_count <label> <grep-pattern> <expected>: number of claude log
# lines matching the pattern.
assert_log_count() {
    local label="$1" pattern="$2" expected="$3" got
    got="$(grep -c -- "${pattern}" "${CLAUDE_FAKE_LOG}" || true)"
    if [[ "${got}" -eq "${expected}" ]]; then
        pass
    else
        fail "${label}: expected ${expected} log line(s) matching ${pattern}, got ${got}: $(cat "${CLAUDE_FAKE_LOG}")"
    fi
}

# assert_cwd_logged <label> <claude-args> <dir>: the call ran from <dir>.
assert_cwd_logged() {
    if grep -Fxq -- "$2${TAB}$3" "${CLAUDE_FAKE_CWD_LOG}"; then
        pass
    else
        fail "$1: expected '$2' to run from $3, cwd log: $(cat "${CLAUDE_FAKE_CWD_LOG}")"
    fi
}

# assert_same <label> <expected> <actual>
assert_same() {
    if [[ "$2" == "$3" ]]; then
        pass
    else
        fail "$1: expected $2, got $3"
    fi
}

echo
echo "update_plugins tests"

# ── Case 15: stale plugin → exactly one plugin update call ───────
new_provision_case stale-plugin
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
seed_installed cenci-watch 4.7.1
echo "case: stale plugin is updated"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci cenci-watch
if grep -q "^plugin marketplace update cenci$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected 'plugin marketplace update cenci' in log: $(cat "${CLAUDE_FAKE_LOG}")"
fi
UPDATE_CALLS="$(grep -c "^plugin update " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${UPDATE_CALLS}" -eq 1 ]] && grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly one 'plugin update cenci@cenci', got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
assert_file_jq "metadata ends at the marketplace version" \
    "${PLUGINS_DIR}/installed_plugins.json" '.plugins["cenci@cenci"][0].version == "4.7.1"'
if [[ -f "${PLUGINS_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected update stamp to be created"
fi

# ── Case 16: everything current → marketplace refresh only ───────
new_provision_case all-current
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.7.1
seed_installed cenci-watch 4.7.1
# Every scope current, not just user: a stale-looking extra scope would show up
# as a spurious update call.
ALL_CURRENT_PROJ="${WORK}/all-current/project"
mkdir -p "${ALL_CURRENT_PROJ}"
seed_record cenci 4.7.1 local "${ALL_CURRENT_PROJ}"
seed_record cenci 4.7.1 project "${ALL_CURRENT_PROJ}"
seed_record cenci-watch 4.7.1 local "${ALL_CURRENT_PROJ}"
echo "case: up-to-date plugins are not updated"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci cenci-watch
if ! grep -q "^plugin update " "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected zero 'plugin update' calls, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
assert_log_count "all-current: one marketplace refresh" "^plugin marketplace update cenci$" 1
assert_log_count "all-current: nothing but the marketplace refresh" "^plugin " 1

# ── Case 17: fresh stamp within TTL → zero claude calls ──────────
new_provision_case fresh-stamp
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
touch "${PLUGINS_DIR}/${STAMP_NAME}"
echo "case: fresh stamp within TTL skips everything"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci cenci-watch
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations, got $(log_count): $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 18: stale stamp (older than TTL) → update runs ──────────
new_provision_case stale-stamp
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
touch -d '31 minutes ago' "${PLUGINS_DIR}/${STAMP_NAME}"
echo "case: stale stamp runs the update"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci
if grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected stale stamp to trigger an update: $(cat "${CLAUDE_FAKE_LOG}")"
fi
# ...and the stamp was refreshed (newer than the 31-minutes-ago seed).
if [[ -n "$(find "${PLUGINS_DIR}/${STAMP_NAME}" -mmin -1 2>/dev/null)" ]]; then
    pass
else
    fail "expected the stamp to be refreshed after an update pass"
fi

# ── Case 19: ttl 0 forces the update despite a fresh stamp ───────
new_provision_case forced-update
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
touch "${PLUGINS_DIR}/${STAMP_NAME}"
echo "case: ttl 0 forces the update"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
if grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected ttl 0 to bypass the stamp: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 20: claude exits 1 → returns 0 (never blocks boot) ──────
new_provision_case update-claude-fails
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
export CLAUDE_FAKE_EXIT=1
echo "case: claude failures never block boot"
if PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci 2>/dev/null; then
    pass
else
    fail "update_plugins must return 0 even when claude fails"
fi
unset CLAUDE_FAKE_EXIT

# ── Case 21: marketplace.json missing → no update calls, exit 0 ──
new_provision_case no-manifest
make_fake_claude
seed_installed cenci 4.0.0
echo "case: missing marketplace.json"
if PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci; then
    pass
else
    fail "update_plugins must return 0 when marketplace.json is missing"
fi
if ! grep -q "^plugin update " "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected no 'plugin update' calls without a manifest: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 22: plugin not installed → left to provision_plugins ────
new_provision_case not-installed
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci-watch 4.7.1
echo "case: uninstalled plugin is not updated"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci cenci-watch
if ! grep -q "^plugin update " "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected no 'plugin update' calls for an uninstalled plugin: $(cat "${CLAUDE_FAKE_LOG}")"
fi

# ── Case 23: no claude on PATH → no-op, exit 0, no stamp ─────────
# An empty PATH dir (not PATH_NO_CLAUDE, which only strips the fake bin and
# would fall through to a real host `claude`) — update_plugins must bail on
# `command -v claude` before touching anything.
new_provision_case update-no-claude
EMPTY_BIN="${WORK}/empty-bin"
mkdir -p "${EMPTY_BIN}"
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
echo "case: no claude on PATH"
if PATH="${EMPTY_BIN}" update_plugins "${PLUGINS_DIR}" cenci 30 cenci; then
    pass
else
    fail "update_plugins should return 0 when claude is not on PATH"
fi
if [[ ! -f "${PLUGINS_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected no stamp without a claude binary"
fi

####################################################################
# Per-scope refresh (#1599)
#
# `claude plugin update <key>` with no --scope resolves to the most specific
# scope for the current project, so one call refreshed one record and a stale
# record in another scope stayed stale (a worktree session then loaded a
# month-old user-scope plugin while /workspace had a current local one).
# update_plugins now checks every record on its own and runs one
# `plugin update <key> --scope <scope>` per distinct stale user/project/local
# target, from the record's projectPath for local/project; managed records are
# never touched. provision_plugins installs at --scope user and skips only when
# a user-scope record exists.
####################################################################

echo
echo "update_plugins per-scope tests (#1599)"

# ── Case 24: stale user + current local → only the user record is refreshed ──
new_provision_case scope-regression
make_fake_claude
seed_marketplace 4.7.1
SC_PROJ="${WORK}/scope-regression/project"
mkdir -p "${SC_PROJ}"
seed_installed cenci 4.0.0
seed_record cenci 4.7.1 local "${SC_PROJ}"
SC_LOCAL_BEFORE="$(scope_records cenci local)"
echo "case: stale user record is refreshed although a local record is current"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
assert_log_count "regression: one user-scope update" "^plugin update cenci@cenci --scope user$" 1
assert_log_count "regression: no local-scope update" "--scope local" 0
assert_log_count "regression: exactly one update call" "^plugin update " 1
assert_file_jq "user record ends at the marketplace version" "${PLUGINS_DIR}/installed_plugins.json" \
    '[.plugins["cenci@cenci"][] | select(.scope == "user")] | length == 1 and .[0].version == "4.7.1"'
assert_same "local record is unchanged" "${SC_LOCAL_BEFORE}" "$(scope_records cenci local)"

# ── Case 25: stale local/project record → one update, run from its projectPath ─
for SC_SCOPE in local project; do
    new_provision_case "stale-${SC_SCOPE}-other-dir"
    make_fake_claude
    seed_marketplace 4.7.1
    SC_PROJ="${WORK}/stale-${SC_SCOPE}-other-dir/project"
    mkdir -p "${SC_PROJ}"
    seed_installed cenci 4.7.1
    seed_record cenci 4.0.0 "${SC_SCOPE}" "${SC_PROJ}"
    SC_CALLER_DIR="${PWD}"
    echo "case: stale ${SC_SCOPE} record outside /workspace is updated from its projectPath"
    PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
    assert_log_count "${SC_SCOPE}: one scoped update" "^plugin update cenci@cenci --scope ${SC_SCOPE}$" 1
    assert_log_count "${SC_SCOPE}: exactly one update call" "^plugin update " 1
    assert_cwd_logged "${SC_SCOPE}: runs from projectPath" "plugin update cenci@cenci --scope ${SC_SCOPE}" "${SC_PROJ}"
    assert_file_jq "${SC_SCOPE}: record ends at the marketplace version" "${PLUGINS_DIR}/installed_plugins.json" \
        "[.plugins[\"cenci@cenci\"][] | select(.scope == \"${SC_SCOPE}\")] | length == 1 and .[0].version == \"4.7.1\""
    assert_same "${SC_SCOPE}: the caller's directory is unchanged" "${SC_CALLER_DIR}" "${PWD}"
done

# ── Case 26: one scope's update fails → warn, still refresh the other, exit 0 ─
for SC_FAIL in user local; do
    if [[ "${SC_FAIL}" == user ]]; then SC_OK=local; else SC_OK=user; fi
    new_provision_case "update-fails-${SC_FAIL}-scope"
    make_fake_claude
    seed_marketplace 4.7.1
    SC_PROJ="${WORK}/update-fails-${SC_FAIL}-scope/project"
    mkdir -p "${SC_PROJ}"
    seed_installed cenci 4.0.0
    seed_record cenci 4.0.0 local "${SC_PROJ}"
    export CLAUDE_FAKE_FAIL_SCOPE="${SC_FAIL}"
    SC_ERR="${WORK}/update-fails-${SC_FAIL}-scope/stderr"
    echo "case: failing ${SC_FAIL}-scope update warns and the ${SC_OK} record is still refreshed"
    PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci 2>"${SC_ERR}"
    SC_RC=$?
    unset CLAUDE_FAKE_FAIL_SCOPE
    assert_same "fail ${SC_FAIL}: update_plugins returns 0" 0 "${SC_RC}"
    if grep -Fq "warning: failed to update plugin cenci@cenci at scope ${SC_FAIL}" "${SC_ERR}"; then
        pass
    else
        fail "fail ${SC_FAIL}: expected a per-scope warning on stderr, got: $(cat "${SC_ERR}")"
    fi
    if ! grep -Fq "at scope ${SC_OK}" "${SC_ERR}"; then
        pass
    else
        fail "fail ${SC_FAIL}: unexpected warning for the ${SC_OK} scope: $(cat "${SC_ERR}")"
    fi
    assert_file_jq "fail ${SC_FAIL}: the ${SC_OK} record is refreshed" "${PLUGINS_DIR}/installed_plugins.json" \
        "[.plugins[\"cenci@cenci\"][] | select(.scope == \"${SC_OK}\")] | .[0].version == \"4.7.1\""
    assert_file_jq "fail ${SC_FAIL}: the failed record stays at its old version" "${PLUGINS_DIR}/installed_plugins.json" \
        "[.plugins[\"cenci@cenci\"][] | select(.scope == \"${SC_FAIL}\")] | .[0].version == \"4.0.0\""
done

# ── Case 27: unusable projectPath → warn (key + scope), skip it, keep going ──
for SC_SCOPE in local project; do
    for SC_KIND in empty absent missing relative; do
        SC_CASE="unusable-projectpath-${SC_SCOPE}-${SC_KIND}"
        case "${SC_KIND}" in
            empty)    SC_PP="" ;;
            absent)   SC_PP="--absent" ;;
            missing)  SC_PP="${WORK}/${SC_CASE}/does-not-exist" ;;
            relative) SC_PP="." ;; # "." is an existing directory: only the absolute-path rule rejects it
        esac
        new_provision_case "${SC_CASE}"
        make_fake_claude
        seed_marketplace 4.7.1
        seed_installed cenci 4.0.0
        seed_record cenci 4.0.0 "${SC_SCOPE}" "${SC_PP}"
        SC_BEFORE="$(scope_records cenci "${SC_SCOPE}")"
        SC_ERR="${WORK}/${SC_CASE}/stderr"
        echo "case: ${SC_SCOPE} record with a ${SC_KIND} projectPath is skipped with a warning"
        PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci 2>"${SC_ERR}"
        SC_RC=$?
        assert_same "${SC_CASE}: update_plugins returns 0" 0 "${SC_RC}"
        assert_log_count "${SC_CASE}: no ${SC_SCOPE}-scope update" "--scope ${SC_SCOPE}" 0
        assert_log_count "${SC_CASE}: the other record is still updated" "^plugin update cenci@cenci --scope user$" 1
        assert_log_count "${SC_CASE}: exactly one update call" "^plugin update " 1
        if grep -Eq "^warning: skipping plugin cenci@cenci at scope ${SC_SCOPE}: projectPath is not an existing directory" "${SC_ERR}"; then
            pass
        else
            fail "${SC_CASE}: expected a warning naming key and scope on stderr, got: $(cat "${SC_ERR}")"
        fi
        assert_same "${SC_CASE}: the skipped record is unchanged" "${SC_BEFORE}" "$(scope_records cenci "${SC_SCOPE}")"
    done
done

# ── Case 28: managed records are never touched, stale or current ─
new_provision_case managed-scope
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.7.1
seed_installed cenci-watch 4.7.1
seed_record cenci 4.0.0 managed
seed_record cenci-watch 4.7.1 managed
SC_STALE_BEFORE="$(scope_records cenci managed)"
SC_CURRENT_BEFORE="$(scope_records cenci-watch managed)"
SC_ERR="${WORK}/managed-scope/stderr"
echo "case: managed-scope records never produce an update"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci cenci-watch 2>"${SC_ERR}"
SC_RC=$?
assert_same "managed: update_plugins returns 0" 0 "${SC_RC}"
assert_log_count "managed: no update call" "^plugin update " 0
assert_same "managed: stale record JSON is unchanged" "${SC_STALE_BEFORE}" "$(scope_records cenci managed)"
assert_same "managed: current record JSON is unchanged" "${SC_CURRENT_BEFORE}" "$(scope_records cenci-watch managed)"
if [[ ! -s "${SC_ERR}" ]]; then
    pass
else
    fail "managed: a known scope left alone on purpose must be skipped silently, got: $(cat "${SC_ERR}")"
fi

# ── Case 29: unrecognized scope → no update call, warning, exit 0 ─
new_provision_case unknown-scope
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.7.1
seed_record cenci 4.0.0 enterprise
SC_BEFORE="$(scope_records cenci enterprise)"
SC_ERR="${WORK}/unknown-scope/stderr"
echo "case: an unrecognized scope is never updated"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci 2>"${SC_ERR}"
SC_RC=$?
assert_same "unknown scope: update_plugins returns 0" 0 "${SC_RC}"
assert_log_count "unknown scope: no update call" "^plugin update " 0
assert_same "unknown scope: record is unchanged" "${SC_BEFORE}" "$(scope_records cenci enterprise)"
if grep -Fxq "warning: skipping plugin cenci@cenci: unrecognized install scope 'enterprise'; that record stays stale this session" "${SC_ERR}"; then
    pass
else
    fail "unknown scope: expected a warning naming the key and scope on stderr, got: $(cat "${SC_ERR}")"
fi

# ── Case 29b: hostile or empty scope → printed as `invalid`, never raw ─
# installed_plugins.json is agent-writable and the warning reaches the host
# terminal, so a scope carrying an escape sequence must never be echoed.
for SC_KIND in escape empty newline uppercase; do
    case "${SC_KIND}" in
        escape)    SC_RAW='"\u001b]52;c;AAAA\u0007"' ;;
        empty)     SC_RAW='""' ;;
        newline)   SC_RAW='"user\nlocal"' ;;
        uppercase) SC_RAW='"User"' ;;
    esac
    SC_CASE="invalid-scope-${SC_KIND}"
    new_provision_case "${SC_CASE}"
    make_fake_claude
    seed_marketplace 4.7.1
    seed_installed cenci 4.7.1
    seed_record cenci 4.0.0 placeholder
    jq --argjson raw "${SC_RAW}" '.plugins["cenci@cenci"] |= map(if .scope == "placeholder" then .scope = $raw else . end)' \
        "${PLUGINS_DIR}/installed_plugins.json" > "${PLUGINS_DIR}/installed_plugins.json.tmp" \
        && mv "${PLUGINS_DIR}/installed_plugins.json.tmp" "${PLUGINS_DIR}/installed_plugins.json"
    SC_BEFORE="$(jq -S -c . "${PLUGINS_DIR}/installed_plugins.json")"
    SC_ERR="${WORK}/${SC_CASE}/stderr"
    echo "case: a ${SC_KIND} scope warns as 'invalid' and is never updated"
    PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci 2>"${SC_ERR}"
    SC_RC=$?
    assert_same "${SC_CASE}: update_plugins returns 0" 0 "${SC_RC}"
    assert_log_count "${SC_CASE}: no update call" "^plugin update " 0
    assert_same "${SC_CASE}: metadata is unchanged" "${SC_BEFORE}" "$(jq -S -c . "${PLUGINS_DIR}/installed_plugins.json")"
    if grep -Fxq "warning: skipping plugin cenci@cenci: unrecognized install scope 'invalid'; that record stays stale this session" "${SC_ERR}"; then
        pass
    else
        fail "${SC_CASE}: expected the warning with scope 'invalid', got: $(cat -v "${SC_ERR}")"
    fi
    if LC_ALL=C grep -q "$(printf '\033')" "${SC_ERR}"; then
        fail "${SC_CASE}: stderr carries an ESC byte: $(cat -v "${SC_ERR}")"
    else
        pass
    fi
done

# ── Case 29c: wrong-shaped .plugins → warn per plugin, no calls, exit 0 ─
for SC_SHAPE in '[]' '"x"'; do
    SC_CASE="wrong-shape-plugins-${#SC_SHAPE}"
    new_provision_case "${SC_CASE}"
    make_fake_claude
    seed_marketplace 4.7.1
    printf '{"version":2,"plugins":%s}' "${SC_SHAPE}" > "${PLUGINS_DIR}/installed_plugins.json"
    cp "${PLUGINS_DIR}/installed_plugins.json" "${WORK}/${SC_CASE}/original.json"
    SC_ERR="${WORK}/${SC_CASE}/stderr"
    echo "case: .plugins of ${SC_SHAPE} warns per plugin instead of skipping silently"
    PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci cenci-watch 2>"${SC_ERR}"
    SC_RC=$?
    assert_same "${SC_CASE}: update_plugins returns 0" 0 "${SC_RC}"
    assert_log_count "${SC_CASE}: no update call" "^plugin update " 0
    for SC_PLUGIN in cenci cenci-watch; do
        if grep -Fxq "warning: could not read install records for ${SC_PLUGIN}@cenci; it may be stale this session" "${SC_ERR}"; then
            pass
        else
            fail "${SC_CASE}: expected a could-not-read warning for ${SC_PLUGIN}, got: $(cat "${SC_ERR}")"
        fi
    done
    if cmp -s "${PLUGINS_DIR}/installed_plugins.json" "${WORK}/${SC_CASE}/original.json"; then
        pass
    else
        fail "${SC_CASE}: installed_plugins.json was modified"
    fi
done

# ── Case 30: installed_plugins.json missing → no calls, exit 0, nothing created ─
new_provision_case no-metadata
make_fake_claude
seed_marketplace 4.7.1
echo "case: missing installed_plugins.json is a no-op"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci cenci-watch
SC_RC=$?
assert_same "missing metadata: update_plugins returns 0" 0 "${SC_RC}"
assert_log_count "missing metadata: no update call" "^plugin update " 0
if [[ ! -e "${PLUGINS_DIR}/installed_plugins.json" ]]; then
    pass
else
    fail "missing metadata: update_plugins must not create installed_plugins.json"
fi

# ── Case 31: malformed installed_plugins.json → no calls, exit 0, bytes kept ─
new_provision_case malformed-metadata
make_fake_claude
seed_marketplace 4.7.1
printf 'not json {' > "${PLUGINS_DIR}/installed_plugins.json"
cp "${PLUGINS_DIR}/installed_plugins.json" "${WORK}/malformed-metadata/original.json"
echo "case: malformed installed_plugins.json is left byte-identical"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci cenci-watch 2>/dev/null
SC_RC=$?
assert_same "malformed metadata: update_plugins returns 0" 0 "${SC_RC}"
assert_log_count "malformed metadata: no update call" "^plugin update " 0
if cmp -s "${PLUGINS_DIR}/installed_plugins.json" "${WORK}/malformed-metadata/original.json"; then
    pass
else
    fail "malformed metadata: installed_plugins.json was modified"
fi

# ── Case 32: two stale local records with different paths → two calls ─
new_provision_case two-local-paths
make_fake_claude
seed_marketplace 4.7.1
SC_PROJ_A="${WORK}/two-local-paths/project-a"
SC_PROJ_B="${WORK}/two-local-paths/project-b"
mkdir -p "${SC_PROJ_A}" "${SC_PROJ_B}"
seed_installed cenci 4.7.1
seed_record cenci 4.0.0 local "${SC_PROJ_A}"
seed_record cenci 4.0.0 local "${SC_PROJ_B}"
echo "case: two stale local records each get their own update from their own directory"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
assert_log_count "two locals: two local-scope updates" "^plugin update cenci@cenci --scope local$" 2
assert_log_count "two locals: exactly two update calls" "^plugin update " 2
assert_cwd_logged "two locals: first runs from its path" "plugin update cenci@cenci --scope local" "${SC_PROJ_A}"
assert_cwd_logged "two locals: second runs from its path" "plugin update cenci@cenci --scope local" "${SC_PROJ_B}"
assert_file_jq "two locals: both records are refreshed" "${PLUGINS_DIR}/installed_plugins.json" \
    '[.plugins["cenci@cenci"][] | select(.scope == "local")] | length == 2 and (map(.version == "4.7.1") | all)'

# ── Case 33: duplicate stale records of one target → one call per target ─
new_provision_case duplicate-targets
make_fake_claude
seed_marketplace 4.7.1
SC_PROJ="${WORK}/duplicate-targets/project"
mkdir -p "${SC_PROJ}"
seed_installed cenci 4.0.0
seed_record cenci 3.0.0 user
seed_record cenci 4.0.0 local "${SC_PROJ}"
seed_record cenci 3.5.0 local "${SC_PROJ}"
echo "case: duplicate stale records of the same target share one update call"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
assert_log_count "duplicates: one user-scope update" "^plugin update cenci@cenci --scope user$" 1
assert_log_count "duplicates: one local-scope update" "^plugin update cenci@cenci --scope local$" 1
assert_log_count "duplicates: exactly two update calls" "^plugin update " 2

# ── Case 34: a record with no scope key counts as user ─
new_provision_case legacy-no-scope
make_fake_claude
seed_marketplace 4.7.1
SC_LEGACY_PATH="$(seed_cache cenci/cenci/4.0.0)"
jq -n --arg path "${SC_LEGACY_PATH}" \
    '{version:2, plugins:{"cenci@cenci":[{installPath:$path, version:"4.0.0"}]}}' \
    > "${PLUGINS_DIR}/installed_plugins.json"
echo "case: a stale record without a scope key is refreshed as user scope"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
assert_log_count "legacy: one user-scope update" "^plugin update cenci@cenci --scope user$" 1
assert_log_count "legacy: exactly one update call" "^plugin update " 1
assert_file_jq "legacy: the record ends at the marketplace version" "${PLUGINS_DIR}/installed_plugins.json" \
    '.plugins["cenci@cenci"] | length == 1 and .[0].version == "4.7.1"'

# ── Case 35: provision with only a local record → one user-scope install ─
new_provision_case provision-local-only
make_fake_claude
mkdir -p "${PLUGINS_DIR}/marketplaces/cenci"
SC_PROJ="${WORK}/provision-local-only/project"
mkdir -p "${SC_PROJ}"
seed_record cenci 4.7.1 local "${SC_PROJ}"
SC_LOCAL_BEFORE="$(scope_records cenci local)"
echo "case: a local-only record does not suppress the user-scope install"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci
assert_log_count "local-only: one user-scope install" "^plugin install cenci@cenci --scope user$" 1
assert_log_count "local-only: exactly one install call" "^plugin install " 1
assert_file_jq "local-only: a user-scope record now exists" "${PLUGINS_DIR}/installed_plugins.json" \
    '[.plugins["cenci@cenci"][] | select(.scope == "user")] | length == 1'
assert_same "local-only: the local record survives unchanged" "${SC_LOCAL_BEFORE}" "$(scope_records cenci local)"

# ── Case 36: a record with no version key is stale ───────────────
new_provision_case versionless-records
make_fake_claude
seed_marketplace 4.7.1
SC_PROJ="${WORK}/versionless-records/project"
mkdir -p "${SC_PROJ}"
seed_installed cenci 4.0.0
seed_record cenci 4.0.0 local "${SC_PROJ}"
# Strip the version key from every record so a null version must differ from
# the marketplace's 4.7.1 (seed helpers always write one).
jq 'del(.plugins[][].version)' "${PLUGINS_DIR}/installed_plugins.json" \
    > "${PLUGINS_DIR}/installed_plugins.json.tmp" \
    && mv "${PLUGINS_DIR}/installed_plugins.json.tmp" "${PLUGINS_DIR}/installed_plugins.json"
assert_file_jq "versionless: precondition, no record carries a version" "${PLUGINS_DIR}/installed_plugins.json" \
    '[.plugins["cenci@cenci"][] | has("version")] | any | not'
echo "case: a record without a version key is refreshed"
PATH="${FAKE_BIN}:${PATH}" update_plugins "${PLUGINS_DIR}" cenci 0 cenci
assert_log_count "versionless: one user-scope update" "^plugin update cenci@cenci --scope user$" 1
assert_log_count "versionless: one local-scope update" "^plugin update cenci@cenci --scope local$" 1
assert_log_count "versionless: exactly two update calls" "^plugin update " 2
assert_file_jq "versionless: every record ends at the marketplace version" "${PLUGINS_DIR}/installed_plugins.json" \
    '.plugins["cenci@cenci"] | length == 2 and (map(.version == "4.7.1") | all)'

# ── Case 37: provisioning treats scope-less records as user scope ─
new_provision_case provision-legacy-no-scope
make_fake_claude
mkdir -p "${PLUGINS_DIR}/marketplaces/cenci"
seed_installed cenci 4.7.1
seed_installed cenci-watch 4.7.1
# Strip the scope key from every record (seed helpers always write one) so only
# the (.scope // "user") default can make provisioning see a user-scope record.
jq 'del(.plugins[][].scope)' "${PLUGINS_DIR}/installed_plugins.json" \
    > "${PLUGINS_DIR}/installed_plugins.json.tmp" \
    && mv "${PLUGINS_DIR}/installed_plugins.json.tmp" "${PLUGINS_DIR}/installed_plugins.json"
assert_file_jq "provision-legacy: precondition, no record carries a scope" "${PLUGINS_DIR}/installed_plugins.json" \
    '[.plugins[][] | has("scope")] | length == 2 and (any | not)'
SC_LEGACY_BEFORE="$(jq -S -c . "${PLUGINS_DIR}/installed_plugins.json")"
echo "case: scope-less records suppress the user-scope install"
PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch
assert_log_count "provision-legacy: zero install calls" "^plugin install " 0
assert_same "provision-legacy: the records are unchanged" "${SC_LEGACY_BEFORE}" "$(jq -S -c . "${PLUGINS_DIR}/installed_plugins.json")"

####################################################################
# Codex plugin provisioning/update tests
####################################################################

make_fake_codex() {
    cat > "${FAKE_BIN}/codex" <<'FAKE'
#!/bin/bash
echo "$*" >> "${CODEX_FAKE_LOG}"
if [[ "${CODEX_FAKE_EXIT:-0}" -ne 0 ]]; then
    exit "${CODEX_FAKE_EXIT}"
fi
case "$1 $2 $3" in
    "plugin marketplace list")
        [[ "${CODEX_FAKE_MARKETPLACE_PRESENT:-false}" == true ]] && echo "cenci /fake/cenci"
        ;;
    "plugin marketplace add")
        export CODEX_FAKE_MARKETPLACE_PRESENT=true
        ;;
    "plugin marketplace upgrade") ;;
    "plugin list --json")
        # Older codex releases have no --json; simulate them with a usage
        # error so the version gate falls back to the re-add path.
        if [[ "${CODEX_FAKE_NO_JSON:-false}" == true ]]; then
            echo "error: unknown flag --json" >&2
            exit 2
        fi
        printf '{"installed":['
        sep=""
        if [[ "${CODEX_FAKE_CENCI_PRESENT:-false}" == true ]]; then
            printf '%s{"pluginId":"cenci@cenci","version":"%s"}' "${sep}" "${CODEX_FAKE_CENCI_VERSION:-1.0.0}"
            sep=","
        fi
        if [[ "${CODEX_FAKE_CENCI_WATCH_PRESENT:-false}" == true ]]; then
            printf '%s{"pluginId":"cenci-watch@cenci","version":"%s"}' "${sep}" "${CODEX_FAKE_CENCI_WATCH_VERSION:-1.0.0}"
        fi
        printf ']}\n'
        ;;
    "plugin list "*)
        [[ "${CODEX_FAKE_CENCI_PRESENT:-false}" == true ]] && echo "cenci@cenci installed enabled"
        [[ "${CODEX_FAKE_CENCI_WATCH_PRESENT:-false}" == true ]] && echo "cenci-watch@cenci installed enabled"
        ;;
    "plugin add cenci@cenci")
        export CODEX_FAKE_CENCI_PRESENT=true
        ;;
    "plugin add cenci-watch@cenci")
        export CODEX_FAKE_CENCI_WATCH_PRESENT=true
        ;;
esac
exit 0
FAKE
    chmod +x "${FAKE_BIN}/codex"
}

new_codex_case() {
    CODEX_DIR="${WORK}/$1/codex"
    mkdir -p "${CODEX_DIR}"
    CODEX_FAKE_LOG="${WORK}/$1/codex.log"
    : > "${CODEX_FAKE_LOG}"
    export CODEX_FAKE_LOG
    export CODEX_FAKE_MARKETPLACE_PRESENT=false
    export CODEX_FAKE_CENCI_PRESENT=false
    export CODEX_FAKE_CENCI_WATCH_PRESENT=false
    unset CODEX_FAKE_EXIT CODEX_FAKE_NO_JSON CODEX_FAKE_CENCI_VERSION CODEX_FAKE_CENCI_WATCH_VERSION
}

# write_codex_snapshot_manifest <cenci-version> <cenci-watch-version>: seed
# the marketplace snapshot manifest the version gate reads, mirroring where
# codex clones marketplaces (<codex-home>/.tmp/marketplaces/<name>).
write_codex_snapshot_manifest() {
    mkdir -p "${CODEX_DIR}/.tmp/marketplaces/cenci/.claude-plugin"
    cat > "${CODEX_DIR}/.tmp/marketplaces/cenci/.claude-plugin/marketplace.json" <<EOF
{"name":"cenci","plugins":[{"name":"cenci","version":"$1"},{"name":"cenci-watch","version":"$2"}]}
EOF
}

codex_log_count() {
    wc -l < "${CODEX_FAKE_LOG}" | tr -d ' '
}

echo
echo "Codex plugin tests"

new_codex_case codex-missing-all
make_fake_codex
echo "case: Codex provisions a missing marketplace and plugins"
PATH="${FAKE_BIN}:${PATH}" provision_codex_plugins "${CODEX_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch
if grep -q '^plugin marketplace add matteobortolazzo/cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex marketplace was not added"; fi
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci was not installed"; fi
if grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci-watch was not installed"; fi

new_codex_case codex-idempotent
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
echo "case: Codex provisioning is idempotent"
PATH="${FAKE_BIN}:${PATH}" provision_codex_plugins "${CODEX_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch
if ! grep -Eq '^plugin (marketplace add|add) ' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "Codex provisioning mutated an already provisioned home: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case codex-ttl
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
touch "${CODEX_DIR}/${STAMP_NAME}"
echo "case: Codex fresh TTL stamp skips refresh"
PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 30 cenci cenci-watch
if [[ "$(codex_log_count)" -eq 0 ]]; then pass; else fail "Codex TTL did not skip all CLI calls"; fi

new_codex_case codex-forced-current
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.0.0 2.0.0
touch "${CODEX_DIR}/${STAMP_NAME}"
echo "case: Codex ttl 0 refreshes the marketplace but skips re-adding current plugins"
PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 0 cenci cenci-watch
if grep -q '^plugin marketplace upgrade cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex marketplace was not forcibly refreshed"; fi
if ! grep -q '^plugin add ' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "Codex re-added plugins although installed versions match the snapshot: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case codex-forced-stale
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.0.0 2.1.0
touch "${CODEX_DIR}/${STAMP_NAME}"
echo "case: Codex ttl 0 re-adds only the plugin whose snapshot version moved"
PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 0 cenci cenci-watch
if grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex stale cenci-watch was not refreshed"; fi
if ! grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "Codex re-added cenci although its version is current: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case codex-forced-no-json
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_NO_JSON=true
write_codex_snapshot_manifest 1.0.0 2.0.0
touch "${CODEX_DIR}/${STAMP_NAME}"
echo "case: Codex without plugin list --json falls back to re-adding (repair-safe)"
PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 0 cenci cenci-watch
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci cache was not refreshed on --json fallback"; fi
if grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci-watch cache was not refreshed on --json fallback"; fi

new_codex_case codex-forced-no-manifest
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
touch "${CODEX_DIR}/${STAMP_NAME}"
echo "case: Codex without a snapshot manifest falls back to re-adding (repair-safe)"
PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 0 cenci cenci-watch
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci cache was not refreshed on manifest fallback"; fi
if grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then pass; else fail "Codex cenci-watch cache was not refreshed on manifest fallback"; fi

new_codex_case codex-fails
make_fake_codex
export CODEX_FAKE_EXIT=1
echo "case: Codex CLI failures never block boot"
if PATH="${FAKE_BIN}:${PATH}" provision_codex_plugins "${CODEX_DIR}" cenci matteobortolazzo/cenci cenci cenci-watch 2>/dev/null \
    && PATH="${FAKE_BIN}:${PATH}" update_codex_plugins "${CODEX_DIR}" cenci 0 cenci cenci-watch 2>/dev/null; then
    pass
else
    fail "Codex plugin helpers must remain non-fatal"
fi
unset CODEX_FAKE_EXIT

####################################################################
# CENCI_SANDBOX_PLUGINS selection (#1003)
#
# entrypoint.sh passes ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch} (unquoted, so
# it word-splits into one argument per plugin) as the plugin list of all four
# Claude/Codex helpers: unset keeps today's pair, a subset provisions exactly
# that subset, and an explicitly empty list makes the helpers do nothing at all
# -- no marketplace registration, no installs, no refresh, no stamp. The
# wrappers below mirror those entrypoint call lines so the suite exercises the
# same expansion the container does; a grep contract at the end of the section
# pins the entrypoint itself to it.
####################################################################

# shellcheck disable=SC2086 # host-validated closed set of plugin names; word splitting is the point
ep_provision_claude() { provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}; }
# shellcheck disable=SC2086
ep_update_claude() { update_plugins "${PLUGINS_DIR}" cenci 30 ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}; }
# shellcheck disable=SC2086
ep_provision_codex() { provision_codex_plugins "${CODEX_DIR}" cenci matteobortolazzo/cenci ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}; }
# shellcheck disable=SC2086
ep_update_codex() { update_codex_plugins "${CODEX_DIR}" cenci 0 ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}; }

echo
echo "CENCI_SANDBOX_PLUGINS selection tests"

new_provision_case plugins-claude-subset
make_fake_claude
echo "case: Claude provisions exactly the listed subset"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS=cenci ep_provision_claude
INSTALL_CALLS="$(grep -c "^plugin install " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${INSTALL_CALLS}" -eq 1 ]] && grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly one 'plugin install cenci@cenci', got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
if ! grep -q "cenci-watch" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected no cenci-watch call for list 'cenci', got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-unset
make_fake_claude
echo "case: Claude unset list provisions the default pair"
PATH="${FAKE_BIN}:${PATH}" ep_provision_claude
if grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}" && grep -q "^plugin install cenci-watch@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected both installs for an unset list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-empty
make_fake_claude
echo "case: Claude empty list provisions nothing and registers no marketplace"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS='' ep_provision_claude
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations for an empty list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
if [[ ! -d "${PLUGINS_DIR}/marketplaces/cenci" ]]; then
    pass
else
    fail "expected no marketplace registration for an empty list"
fi

new_provision_case plugins-claude-update-subset
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
seed_installed cenci-watch 4.0.0
echo "case: Claude update refreshes only the listed subset"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS=cenci ep_update_claude
UPDATE_CALLS="$(grep -c "^plugin update " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${UPDATE_CALLS}" -eq 1 ]] && grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected only 'plugin update cenci@cenci' with both plugins stale, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-update-unset
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
seed_installed cenci-watch 4.0.0
echo "case: Claude update with an unset list refreshes the default pair"
PATH="${FAKE_BIN}:${PATH}" ep_update_claude
if grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}" && grep -q "^plugin update cenci-watch@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected both updates for an unset list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-update-empty
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
echo "case: Claude update with an empty list makes no calls and writes no stamp"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS='' ep_update_claude
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations for an empty list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
if [[ ! -f "${PLUGINS_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected no update stamp for an empty list"
fi

new_codex_case plugins-codex-subset
make_fake_codex
echo "case: Codex provisions exactly the listed subset"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS=cenci-watch ep_provision_codex
if grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected Codex to install cenci-watch, got: $(cat "${CODEX_FAKE_LOG}")"
fi
if ! grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected no Codex cenci install for list 'cenci-watch', got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-unset
make_fake_codex
echo "case: Codex unset list provisions the default pair"
PATH="${FAKE_BIN}:${PATH}" ep_provision_codex
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}" && grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected both Codex installs for an unset list, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-empty
make_fake_codex
echo "case: Codex empty list provisions nothing and registers no marketplace"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS='' ep_provision_codex
if [[ "$(codex_log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero codex invocations for an empty list, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-subset
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update refreshes only the listed subset"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS=cenci ep_update_codex
PLUGIN_ADD_CALLS="$(grep -c '^plugin add ' "${CODEX_FAKE_LOG}" || true)"
if [[ "${PLUGIN_ADD_CALLS}" -eq 1 ]] && grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected only 'plugin add cenci@cenci' with both plugins stale, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-unset
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update with an unset list refreshes the default pair"
PATH="${FAKE_BIN}:${PATH}" ep_update_codex
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}" && grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected both Codex refreshes for an unset list, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-empty
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update with an empty list makes no calls and writes no stamp"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS='' ep_update_codex
if [[ "$(codex_log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero codex invocations for an empty list, got: $(cat "${CODEX_FAKE_LOG}")"
fi
if [[ ! -f "${CODEX_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected no Codex update stamp for an empty list"
fi

# ── Padded / multi-space / whitespace-only list values ────────────────
# The host validates the value, but a hand-set or padded one must still behave:
# the unquoted expansion drops empty tokens, so repeated or surrounding spaces
# name the same plugins, and a whitespace-only value is an empty list.
PADDED_PAIR='  cenci   cenci-watch  '
PADDED_ONE=' cenci '
BLANK='   '

new_provision_case plugins-claude-padded-pair
make_fake_claude
echo "case: Claude provision with a padded pair installs exactly both plugins"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_PAIR}" ep_provision_claude
INSTALL_CALLS="$(grep -c "^plugin install " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${INSTALL_CALLS}" -eq 2 ]] \
    && grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}" \
    && grep -q "^plugin install cenci-watch@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly the two named installs for a padded pair, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-padded-one
make_fake_claude
echo "case: Claude provision with a padded single value installs only that plugin"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_ONE}" ep_provision_claude
INSTALL_CALLS="$(grep -c "^plugin install " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${INSTALL_CALLS}" -eq 1 ]] && grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly one 'plugin install cenci@cenci' for a padded single value, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-blank
make_fake_claude
echo "case: Claude provision with a whitespace-only value behaves like an empty list"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${BLANK}" ep_provision_claude
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations for a whitespace-only list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
if [[ ! -d "${PLUGINS_DIR}/marketplaces/cenci" ]]; then
    pass
else
    fail "expected no marketplace registration for a whitespace-only list"
fi

new_provision_case plugins-claude-update-padded-pair
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
seed_installed cenci-watch 4.0.0
echo "case: Claude update with a padded pair refreshes exactly both plugins"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_PAIR}" ep_update_claude
UPDATE_CALLS="$(grep -c "^plugin update " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${UPDATE_CALLS}" -eq 2 ]] \
    && grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}" \
    && grep -q "^plugin update cenci-watch@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected exactly the two named updates for a padded pair, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-update-padded-one
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
seed_installed cenci-watch 4.0.0
echo "case: Claude update with a padded single value refreshes only that plugin"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_ONE}" ep_update_claude
UPDATE_CALLS="$(grep -c "^plugin update " "${CLAUDE_FAKE_LOG}" || true)"
if [[ "${UPDATE_CALLS}" -eq 1 ]] && grep -q "^plugin update cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected only 'plugin update cenci@cenci' for a padded single value, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_provision_case plugins-claude-update-blank
make_fake_claude
seed_marketplace 4.7.1
seed_installed cenci 4.0.0
echo "case: Claude update with a whitespace-only value makes no calls and writes no stamp"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${BLANK}" ep_update_claude
if [[ "$(log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero claude invocations for a whitespace-only list, got: $(cat "${CLAUDE_FAKE_LOG}")"
fi
if [[ ! -f "${PLUGINS_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected no update stamp for a whitespace-only list"
fi

new_codex_case plugins-codex-padded-pair
make_fake_codex
echo "case: Codex provision with a padded pair installs exactly both plugins"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_PAIR}" ep_provision_codex
PLUGIN_ADD_CALLS="$(grep -c '^plugin add ' "${CODEX_FAKE_LOG}" || true)"
if [[ "${PLUGIN_ADD_CALLS}" -eq 2 ]] \
    && grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}" \
    && grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected exactly the two named Codex installs for a padded pair, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-padded-one
make_fake_codex
echo "case: Codex provision with a padded single value installs only that plugin"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_ONE}" ep_provision_codex
PLUGIN_ADD_CALLS="$(grep -c '^plugin add ' "${CODEX_FAKE_LOG}" || true)"
if [[ "${PLUGIN_ADD_CALLS}" -eq 1 ]] && grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected exactly one 'plugin add cenci@cenci' for a padded single value, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-blank
make_fake_codex
echo "case: Codex provision with a whitespace-only value behaves like an empty list"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${BLANK}" ep_provision_codex
if [[ "$(codex_log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero codex invocations for a whitespace-only list, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-padded-pair
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update with a padded pair refreshes exactly both plugins"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_PAIR}" ep_update_codex
PLUGIN_ADD_CALLS="$(grep -c '^plugin add ' "${CODEX_FAKE_LOG}" || true)"
if [[ "${PLUGIN_ADD_CALLS}" -eq 2 ]] \
    && grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}" \
    && grep -q '^plugin add cenci-watch@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected exactly the two named Codex refreshes for a padded pair, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-padded-one
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update with a padded single value refreshes only that plugin"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${PADDED_ONE}" ep_update_codex
PLUGIN_ADD_CALLS="$(grep -c '^plugin add ' "${CODEX_FAKE_LOG}" || true)"
if [[ "${PLUGIN_ADD_CALLS}" -eq 1 ]] && grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected only 'plugin add cenci@cenci' for a padded single value, got: $(cat "${CODEX_FAKE_LOG}")"
fi

new_codex_case plugins-codex-update-blank
make_fake_codex
export CODEX_FAKE_MARKETPLACE_PRESENT=true
export CODEX_FAKE_CENCI_PRESENT=true
export CODEX_FAKE_CENCI_WATCH_PRESENT=true
export CODEX_FAKE_CENCI_VERSION=1.0.0 CODEX_FAKE_CENCI_WATCH_VERSION=2.0.0
write_codex_snapshot_manifest 1.1.0 2.1.0
echo "case: Codex update with a whitespace-only value makes no calls and writes no stamp"
PATH="${FAKE_BIN}:${PATH}" CENCI_SANDBOX_PLUGINS="${BLANK}" ep_update_codex
if [[ "$(codex_log_count)" -eq 0 ]]; then
    pass
else
    fail "expected zero codex invocations for a whitespace-only list, got: $(cat "${CODEX_FAKE_LOG}")"
fi
if [[ ! -f "${CODEX_DIR}/${STAMP_NAME}" ]]; then
    pass
else
    fail "expected no Codex update stamp for a whitespace-only list"
fi

# The entrypoint cannot run on the host, so pin its call lines instead: all four
# Claude/Codex helper calls must carry the expansion, and none may still pass
# the literal pair. OpenCode's calls take no plugin list and are unaffected.
ENTRYPOINT="${SCRIPT_DIR}/../entrypoint.sh"
echo "case: entrypoint.sh passes the configured plugin list to every Claude/Codex helper"
EXPANSION_LINES="$(grep -cE '^[[:space:]]*(provision|update)_(codex_)?plugins .* \$\{CENCI_SANDBOX_PLUGINS-cenci cenci-watch\}$' "${ENTRYPOINT}" || true)"
if [[ "${EXPANSION_LINES}" -eq 4 ]]; then
    pass
else
    fail "expected exactly 4 helper call lines using \${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}, got ${EXPANSION_LINES}"
fi
if ! grep -qE '^[[:space:]]*(provision|update)_(codex_)?plugins .* cenci cenci-watch$' "${ENTRYPOINT}"; then
    pass
else
    fail "entrypoint.sh still has a helper call line passing the literal 'cenci cenci-watch'"
fi

####################################################################
# CENCI_AGENT_CLI leak regression (#430)
#
# provision_plugins/provision_codex_plugins default the CLI to
# ${CENCI_AGENT_CLI:-claude}/${CENCI_AGENT_CLI:-codex}. When CENCI_AGENT_CLI
# is set, `command -v` resolves that value directly -- an absolute path
# bypasses PATH entirely. These two cases point CENCI_AGENT_CLI explicitly
# at this suite's own fake binaries to prove the suite, not the ambient
# environment, controls which binary runs.
####################################################################

new_provision_case explicit-agent-cli-claude
make_fake_claude
echo "case: explicit CENCI_AGENT_CLI still resolves to the fake claude"
CENCI_AGENT_CLI="${FAKE_BIN}/claude" PATH="${FAKE_BIN}:${PATH}" provision_plugins "${PLUGINS_DIR}" cenci matteobortolazzo/cenci cenci
if grep -q "^plugin install cenci@cenci --scope user$" "${CLAUDE_FAKE_LOG}"; then
    pass
else
    fail "expected CENCI_AGENT_CLI=${FAKE_BIN}/claude to invoke the fake claude: $(cat "${CLAUDE_FAKE_LOG}")"
fi

new_codex_case explicit-agent-cli-codex
make_fake_codex
echo "case: explicit CENCI_AGENT_CLI still resolves to the fake codex"
CENCI_AGENT_CLI="${FAKE_BIN}/codex" PATH="${FAKE_BIN}:${PATH}" provision_codex_plugins "${CODEX_DIR}" cenci matteobortolazzo/cenci cenci
if grep -q '^plugin add cenci@cenci$' "${CODEX_FAKE_LOG}"; then
    pass
else
    fail "expected CENCI_AGENT_CLI=${FAKE_BIN}/codex to invoke the fake codex: $(cat "${CODEX_FAKE_LOG}")"
fi

# ── Summary ──────────────────────────────────────────────────────
print_summary
[[ "${FAILURES}" -eq 0 ]]
