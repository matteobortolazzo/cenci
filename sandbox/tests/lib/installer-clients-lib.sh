# shellcheck shell=bash
# Shared fixtures and assert_* helpers for sandbox/tests/installer-clients.test.sh
# (moved verbatim from that suite — #1942, #1953). Sourced right after lib/mock-bin.sh.
# Relies on the sourcing suite's ROOT, WORK, `set -euo pipefail` and make_common_tools,
# all of which exist before any helper below runs, and sets the CASE_*, DOCTOR_* and
# UPDATE_* globals the suite reads after each run_* helper returns.

# make_claude <bin> — fake `claude` executable. Marketplace registration
# (#625) enforces the real CLI's interface contract (#490): `plugin
# marketplace add` is only accepted in the `owner/repo@ref` form and is
# rejected (nonzero, no state change) when the ref is missing, so a
# production regression back to a ref-less `marketplace add
# matteobortolazzo/cenci` call is caught instead of silently masked.
# CLAUDE_MARKETPLACE_FILE doubles as the recorded active ref: `add` writes
# the ref into it, `remove` deletes it (modeling the Q4 remove+re-add
# contract — `marketplace_registered` only checks the file's existence, so
# content changes are invisible to that check). `plugin install`/`update`
# stamp the resulting CLAUDE_INSTALLED_FILE-<plugin> marker with the
# currently-registered ref's content, so a test can prove which ref actually
# supplied the installed plugin content, not just which ref was requested.
make_claude() {
    local bin="$1"
    cat > "${bin}/claude" <<'EOF'
#!/bin/sh
printf 'claude %s\n' "$*" >>"${CALLS_FILE}"
# Regression probe (#353): if a host secret survives into this subprocess's
# environment, surface it in the captured calls so the sentinel-secret case
# can prove this test harness's env -i scrub keeps host secrets out.
[ -n "${OPENAI_API_KEY:-}" ] && printf 'env-leak OPENAI_API_KEY=%s\n' "${OPENAI_API_KEY}" >>"${CALLS_FILE}"
[ -n "${CONTEXT7_API_KEY:-}" ] && printf 'env-leak CONTEXT7_API_KEY=%s\n' "${CONTEXT7_API_KEY}" >>"${CALLS_FILE}"
record_marketplace() {
    printf '%s' "${1:-default-branch}" >"${CLAUDE_MARKETPLACE_FILE}"
    # Modern Claude versions persist the added marketplace in user settings.
    # Opt in for the dedicated compatibility case without changing unrelated
    # legacy-client fixtures in this shared mock.
    if [ "${CLAUDE_ADD_WRITES_SETTINGS:-}" = 1 ]; then
        mkdir -p "${HOME}/.claude"
        settings="${HOME}/.claude/settings.json"
        [ -f "${settings}" ] || printf '{}\n' >"${settings}"
        jq --arg ref "$1" '.extraKnownMarketplaces.cenci = {source: {source: "github", repo: "matteobortolazzo/cenci", ref: $ref}}' \
            "${settings}" >"${settings}.mock-staged"
        mv "${settings}.mock-staged" "${settings}"
    fi
}
case "$*" in
  "plugin marketplace list") [ -f "${CLAUDE_MARKETPLACE_FILE}" ] && echo cenci; exit 0 ;;
  "plugin marketplace add "*)
    # Managed declarations take precedence over user declarations. Any add
    # whose ref differs from the effective entry is refused.
    settings="${HOME}/.claude/settings.json"
    if [ -f "${CENCI_CLAUDE_MANAGED_SETTINGS:-}" ] && jq -e '.extraKnownMarketplaces.cenci' "${CENCI_CLAUDE_MANAGED_SETTINGS}" >/dev/null 2>&1; then
      settings="${CENCI_CLAUDE_MANAGED_SETTINGS}"
    fi
    if [ -f "${settings}" ] && jq -e '.extraKnownMarketplaces.cenci' "${settings}" >/dev/null 2>&1; then
      declared="$(jq -r '.extraKnownMarketplaces.cenci.source.ref // ""' "${settings}")"
      case "$4" in *@*) requested="${4#*@}" ;; *) requested="" ;; esac
      if [ "${requested}" != "${declared}" ]; then
        printf 'Failed to add marketplace: Cannot add marketplace "cenci": its source does not match its extraKnownMarketplaces entry in user or managed settings\n' >&2
        exit 1
      fi
      record_marketplace "${requested}"
      exit 0
    fi
    case "$4" in
      *@*)
        record_marketplace "${4#*@}"
        exit 0
        ;;
      *)
        printf 'error: plugin marketplace add requires owner/repo@ref (#490)\n' >&2
        exit 1
        ;;
    esac
    ;;
  "plugin marketplace update cenci") exit 0 ;;
  "plugin marketplace remove "*)
    # CLAUDE_REFRESH_FAIL_FILE (optional), when present, fails the remove
    # step of the Q4 remove+re-add contract — modeling a client that can't
    # tear down its existing registration, which must abort before any
    # re-add is attempted (destructive-prerequisite convention, #625).
    if [ -f "${CLAUDE_REFRESH_FAIL_FILE}" ]; then
      exit 1
    fi
    rm -f "${CLAUDE_MARKETPLACE_FILE}"
    exit 0
    ;;
  "plugin list")
    [ ! -f "${CLAUDE_LIST_FAIL_FILE}" ] || exit 1
    for p in cenci cenci-watch cenci-sandbox; do
      [ -f "${CLAUDE_INSTALLED_FILE}-${p}" ] && printf '%s@cenci\n' "${p}"
    done
    exit 0
    ;;
  "plugin install "*)
    p=${3%%@*}
    # CLAUDE_SKIP_INSTALL_PLUGIN (optional) simulates a specific plugin never
    # actually landing despite the install command reporting success — e.g. a
    # marketplace that doesn't (yet) carry it — so plugin_installed keeps
    # reporting it absent and prune_selected_to_installed prunes it from
    # SELECTED, the same as a real never-installed plugin.
    if [ "${p}" != "${CLAUDE_SKIP_INSTALL_PLUGIN:-}" ]; then
      [ -f "${CLAUDE_MARKETPLACE_FILE}" ] && cp "${CLAUDE_MARKETPLACE_FILE}" "${CLAUDE_INSTALLED_FILE}-${p}" || touch "${CLAUDE_INSTALLED_FILE}-${p}"
    fi
    exit 0
    ;;
  "plugin update "*)
    p=${3%%@*}
    [ -f "${CLAUDE_MARKETPLACE_FILE}" ] && cp "${CLAUDE_MARKETPLACE_FILE}" "${CLAUDE_INSTALLED_FILE}-${p}" || touch "${CLAUDE_INSTALLED_FILE}-${p}"
    exit 0
    ;;
esac
exit 0
EOF
    chmod +x "${bin}/claude"
}

# make_codex <bin> [list-format] — fake `codex` executable. Mirrors make_claude's ref
# recording/enforcement (#625, #490) for Codex's distinct `--ref <value>`
# flag form: `plugin marketplace add <repo> --ref <ref>` is only accepted
# with a non-empty --ref value, rejected otherwise. CODEX_MARKETPLACE_FILE
# doubles as the recorded active ref (add writes it, remove deletes it —
# same Q4 remove+re-add modeling as Claude). `plugin add` (used for both
# fresh installs and updates — see step_reconcile_plugins) stamps
# CODEX_INSTALLED_FILE-<plugin> with the currently-registered ref's content.
#
# `plugin list` prints the table Codex 0.177 prints: a header per registered
# marketplace, then one row per plugin with a status column of `installed,
# enabled` or `not installed`. [list-format] `legacy` selects the bare
# `<plugin>@cenci installed` lines older releases printed, with no row for a
# plugin that is not installed.
make_codex() {
    local bin="$1" list_format="${2:-current}"
    printf '%s\n' "${list_format}" >"${bin}/codex-list-format"
    cat > "${bin}/codex" <<'EOF'
#!/bin/sh
printf 'codex %s\n' "$*" >>"${CALLS_FILE}"
case "$*" in
  "plugin marketplace list") [ -f "${CODEX_MARKETPLACE_FILE}" ] && echo 'cenci local'; exit 0 ;;
  "plugin marketplace add "*)
    if [ "${5:-}" = "--ref" ] && [ -n "${6:-}" ]; then
      printf '%s' "$6" >"${CODEX_MARKETPLACE_FILE}"
      exit 0
    else
      printf 'error: plugin marketplace add requires --ref <value> (#490)\n' >&2
      exit 1
    fi
    ;;
  "plugin marketplace remove "*) rm -f "${CODEX_MARKETPLACE_FILE}"; exit 0 ;;
  "plugin list --json")
    [ -n "${CODEX_FIXTURE_INVENTORY:-}" ] && printf '%s\n' "$CODEX_FIXTURE_INVENTORY"
    exit 0
    ;;
  "plugin list")
    list_format=$(cat "$(dirname "$0")/codex-list-format")
    if [ "${list_format}" = legacy ]; then
      for p in cenci cenci-watch cenci-sandbox; do
        [ -f "${CODEX_INSTALLED_FILE}-${p}" ] && printf '%s@cenci installed\n' "${p}"
      done
      exit 0
    fi
    if [ -f "${CODEX_MARKETPLACE_FILE}" ]; then
      printf 'Marketplace `cenci`\n/fixture/marketplaces/cenci/.claude-plugin/marketplace.json\n\n'
      printf '%-20s %-19s %-8s %s\n' PLUGIN STATUS VERSION SOURCE
    fi
    for p in cenci cenci-watch cenci-sandbox; do
      if [ -f "${CODEX_INSTALLED_FILE}-${p}" ]; then
        status='installed, enabled'
      elif [ -f "${CODEX_MARKETPLACE_FILE}" ]; then
        status='not installed'
      else
        continue
      fi
      printf '%-20s %-19s %-8s %s\n' "${p}@cenci" "${status}" 1.0.0 "/fixture/marketplaces/cenci/${p}"
    done
    exit 0
    ;;
  "plugin add "*)
    p=${3%%@*}
    # Simulate the real CLI replacing the cached version, including a
    # pinned hook that a running session still needs at its original path.
    old="${CODEX_HOME:-$HOME/.codex}/plugins/cache/cenci/$p/0.9.0"
    if [ -f "$old/codex/trusted.sh" ]; then mv "$old" "$old.replaced" || exit 1; fi
    [ -f "${CODEX_MARKETPLACE_FILE}" ] && cp "${CODEX_MARKETPLACE_FILE}" "${CODEX_INSTALLED_FILE}-${p}" || touch "${CODEX_INSTALLED_FILE}-${p}"
    exit 0
    ;;
esac
exit 0
EOF
    chmod +x "${bin}/codex"
}

# make_opencode <bin> [version] — mocks the `opencode` executable that
# HAS_OPENCODE / doctor_opencode_support resolve via `have opencode` +
# `opencode --version`. Unlike make_claude/make_codex, OpenCode skill
# registration never goes through the `opencode` binary itself (no marketplace
# CLI) — a legacy installer symlinked skills via install-skills.sh and merged
# opencode.json directly, and host setup is now paused — so this mock only
# needs to report a version and log invocations, following the same
# CALLS_FILE-logging convention as the other client mocks.
make_opencode() {
    local bin="$1" version="${2:-1.18.3}"
    cat > "${bin}/opencode" <<EOF
#!/bin/sh
printf 'opencode %s\n' "\$*" >>"\${CALLS_FILE}"
case "\$*" in
  --version) printf '%s\n' "${version}" ;;
esac
exit 0
EOF
    chmod +x "${bin}/opencode"
}

prepare_checkout() {
    local home="$1" client="$2" checkout
    checkout="${home}/.${client}/plugins/marketplaces/cenci"
    mkdir -p "${checkout}"
    # shellcheck disable=SC2153 # ROOT is defined by the sourcing suite
    if [[ -f "${ROOT}/cenci" ]]; then
        cp "${ROOT}/cenci" "${checkout}/cenci"
        chmod +x "${checkout}/cenci"
    fi
    cp "${ROOT}/install.sh" "${checkout}/install.sh"
    # install.sh sources its library modules from a trusted sibling install/lib
    # (#1947); without it a checkout copy would fetch them from a release.
    mkdir -p "${checkout}/install/lib"
    cp "${ROOT}/install/lib/"*.sh "${checkout}/install/lib/"
    # The default-yes tmux-defaults step (#645) resolves its shipped asset
    # through find_plugin_path, so the fake checkout must carry it.
    mkdir -p "${checkout}/watch/plugin/tmux"
    cp "${ROOT}/watch/plugin/tmux/tmux.conf" "${checkout}/watch/plugin/tmux/tmux.conf"
}

# prepare_git_tagged_checkout <checkout-dir> <tag> — turns an existing
# checkout directory (already populated by prepare_checkout) into a git repo
# with a single commit tagged <tag> and checked out at that tag in detached
# HEAD (mirrors the real `claude`/`codex plugin marketplace add` git
# checkout mechanism, the #625/#678 remove+re-add contract), so `git -C
# <checkout-dir> describe --tags --exact-match HEAD` resolves to exactly
# <tag> — the same primitive both the update-mode bootstrap gate
# (managed_checkout_dir, #700) and the doctor stale-pin check use to
# determine "already current". A local user/email is configured so the
# commit succeeds regardless of the host's own git config.
prepare_git_tagged_checkout() {
    local dir="$1" tag="$2"
    git -C "${dir}" init -q
    git -C "${dir}" config user.email "cenci-test@example.com"
    git -C "${dir}" config user.name "cenci-test"
    git -C "${dir}" add -A
    git -C "${dir}" commit -q -m "checkout at ${tag}"
    git -C "${dir}" tag "${tag}"
    git -C "${dir}" -c advice.detachedHead=false checkout -q "${tag}"
}

# prepare_opencode_checkout_assets <home> <client> — stages the real,
# already-shipped OpenCode assets (flow/opencode/install-skills.sh,
# flow/skills/*, watch/plugin/opencode) into the marketplace checkout at the
# exact relative paths find_plugin_path resolves first (marketplace-checkout-
# first, no cache-fallback stripping needed), so the paused host
# step_opencode_setup has something genuine to leave untouched — mirroring how
# prepare_checkout stages the real cenci wrapper + install.sh rather than a
# fake stand-in. The container-only sandbox/lib/opencode-config.sh is
# deliberately not staged: the host installer never resolves it.
prepare_opencode_checkout_assets() {
    local home="$1" client="$2" checkout
    checkout="${home}/.${client}/plugins/marketplaces/cenci"
    mkdir -p "${checkout}/flow/opencode" "${checkout}/watch/plugin"
    cp "${ROOT}/flow/opencode/install-skills.sh" "${checkout}/flow/opencode/install-skills.sh"
    chmod +x "${checkout}/flow/opencode/install-skills.sh"
    cp -R "${ROOT}/flow/skills" "${checkout}/flow/skills"
    cp -R "${ROOT}/watch/plugin/opencode" "${checkout}/watch/plugin/opencode"
}

# prepare_opencode_cache_fallback_assets <home> <client> — like
# prepare_opencode_checkout_assets, but intentionally omits watch/plugin/opencode
# from the marketplace checkout, staging it only in the version-pinned plugin
# cache (mirroring prepare_bootstrap_cenci's cache root) so find_plugin_path
# falls through to its cache-fallback branch for that one asset: that branch
# strips the watch/plugin/ prefix before searching, producing a resolved path
# like .../cenci-watch/1.0.0/opencode with no watch/plugin/opencode substring
# in it at all — the exact shape that exposed the #491 review substring-
# matching bug in opencode_plugin_registered / uninstall_opencode_cleanup.
prepare_opencode_cache_fallback_assets() {
    local home="$1" client="$2" checkout cache_root
    checkout="${home}/.${client}/plugins/marketplaces/cenci"
    mkdir -p "${checkout}/flow/opencode"
    cp "${ROOT}/flow/opencode/install-skills.sh" "${checkout}/flow/opencode/install-skills.sh"
    chmod +x "${checkout}/flow/opencode/install-skills.sh"
    cp -R "${ROOT}/flow/skills" "${checkout}/flow/skills"
    if [[ "${client}" == claude ]]; then
        cache_root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
    else
        cache_root="${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
    fi
    mkdir -p "${cache_root}"
    cp -R "${ROOT}/watch/plugin/opencode" "${cache_root}/opencode"
}

# prepare_bootstrap_cenci provisions the installed plugin cache without a
# binary. Its bootstrap creates the binary, proving a fresh installer run does
# not depend on a prior agent session or image build to make `cenci` runnable.
prepare_bootstrap_cenci() {
    local home="$1" client="$2" root manifest_dir bootstrap root_var
    if [[ "${client}" == claude ]]; then
        root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.claude-plugin
        bootstrap="${root}/hooks/bootstrap.sh"
        root_var=CLAUDE_PLUGIN_ROOT
    else
        root="${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.codex-plugin
        bootstrap="${root}/codex/bootstrap.sh"
        root_var=PLUGIN_ROOT
    fi
    [[ -e "${root}/${manifest_dir}/plugin.json" ]] && return 0
    mkdir -p "${root}/${manifest_dir}" "$(dirname "${bootstrap}")"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/${manifest_dir}/plugin.json"
    cat >"${bootstrap}" <<EOF
#!/bin/sh
root=\${${root_var}}
mkdir -p "\${root}/bin"
cat >"\${root}/bin/cenci" <<'BIN'
#!/bin/sh
printf 'cenci %s\n' "\$*" >>"\${CALLS_FILE}"
exit 0
BIN
chmod +x "\${root}/bin/cenci"
EOF
    chmod +x "${bootstrap}"
}

# prepare_broken_cenci_cache <home> <client> — provisions only the
# version-pinned plugin cache manifest, with no bootstrap script and no
# binary. Simulates an offline machine, unpublished release assets, or an
# otherwise-unpopulated plugin cache: current_cenci_binary can't provision
# anything from this cache.
prepare_broken_cenci_cache() {
    local home="$1" client="$2" root manifest_dir
    if [[ "${client}" == claude ]]; then
        root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.claude-plugin
    else
        root="${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.codex-plugin
    fi
    mkdir -p "${root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/${manifest_dir}/plugin.json"
}

# run_case_broken_cenci_cache <name> <mode-and-flags...> — like run_case, but
# provisions a plugin cache with no bootstrap script (prepare_broken_cenci_cache)
# instead of a working one, so current_cenci_binary can't provision the cenci
# binary at all.
run_case_broken_cenci_cache() {
    local name="$1"
    shift
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    make_claude "${bin}"
    prepare_checkout "${home}" claude
    prepare_broken_cenci_cache "${home}" claude

    set +e
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_REFRESH_FAIL_FILE="${case_dir}/claude-refresh-fail" \
        CLAUDE_LIST_FAIL_FILE="${case_dir}/claude-list-fail" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        bash "${ROOT}/install.sh" --yes --no-build "$@" >"${output}" 2>&1
    CASE_EXIT=$?
    set -e
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    CASE_HOME="${home}"
}

# prepare_stale_newest_cenci_cache <home> <client> — provisions TWO version-
# pinned plugin cache roots: an older one (1.0.0) with a working bootstrapped
# binary, and a newer one (2.0.0) with only a manifest — no bootstrap, no binary.
# Simulates the manifest-ahead-of-release race: the plugin manifest bumped to a
# version whose release isn't published yet, so current_cenci_binary (which
# resolves the newest root) can't provision it, while the previous version's
# binary is still installed and usable. The newer manifest is stamped with a
# strictly newer mtime so newest_cenci_root resolves 2.0.0.
prepare_stale_newest_cenci_cache() {
    local home="$1" client="$2" old_root new_root manifest_dir
    if [[ "${client}" == claude ]]; then
        old_root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
        new_root="${home}/.claude/plugins/cache/cenci/cenci-watch/2.0.0"
        manifest_dir=.claude-plugin
    else
        old_root="${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
        new_root="${home}/.codex/plugins/cache/cenci/cenci-watch/2.0.0"
        manifest_dir=.codex-plugin
    fi
    # Older version: working binary that logs its invocations.
    mkdir -p "${old_root}/bin" "${old_root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${old_root}/${manifest_dir}/plugin.json"
    cat > "${old_root}/bin/cenci" <<'EOF'
#!/bin/sh
printf 'cenci %s\n' "$*" >>"${CALLS_FILE}"
exit 0
EOF
    chmod +x "${old_root}/bin/cenci"
    # STALE_NEWEST_HH_MODE / STALE_NEWEST_HH_VERSION (optional, prefix
    # assignments, #1419): swap the older binary for a tagged hook-health fake
    # (write_hook_health_fake, tag `cache`) so a test can prove the post-setup
    # checks run against this fallback binary.
    if [[ -n "${STALE_NEWEST_HH_MODE:-}" ]]; then
        write_hook_health_fake "${old_root}/bin/cenci" "${STALE_NEWEST_HH_MODE}" "${STALE_NEWEST_HH_VERSION:-empty}" cache
    fi
    # Newer version: manifest only — release assets not published yet.
    mkdir -p "${new_root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"2.0.0"}\n' >"${new_root}/${manifest_dir}/plugin.json"
    # Portable (GNU + BSD touch) mtime stamps so the newer root sorts newest.
    touch -t 202001010000 "${old_root}/${manifest_dir}/plugin.json"
    touch -t 202001020000 "${new_root}/${manifest_dir}/plugin.json"
}

# run_case_stale_newest_cenci_cache <name> <mode-and-flags...> — like
# run_case_broken_cenci_cache, but the newest plugin version has no binary while
# a previous version's binary is present (prepare_stale_newest_cenci_cache).
run_case_stale_newest_cenci_cache() {
    local name="$1"
    shift
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    make_claude "${bin}"
    prepare_checkout "${home}" claude
    prepare_stale_newest_cenci_cache "${home}" claude

    set +e
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_REFRESH_FAIL_FILE="${case_dir}/claude-refresh-fail" \
        CLAUDE_LIST_FAIL_FILE="${case_dir}/claude-list-fail" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        bash "${ROOT}/install.sh" --yes --no-build "$@" >"${output}" 2>&1
    CASE_EXIT=$?
    set -e
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    CASE_HOME="${home}"
}

# prepare_cache_cenci <home> <client> — provision a fake cenci binary in the
# version-pinned plugin cache (what current_cenci_binary resolves), logging
# every invocation to CALLS_FILE, so the `cenci sandbox build` step can run.
prepare_cache_cenci() {
    local home="$1" client="$2" root manifest_dir
    if [[ "${client}" == claude ]]; then
        root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.claude-plugin
    else
        root="${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
        manifest_dir=.codex-plugin
    fi
    mkdir -p "${root}/bin" "${root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/${manifest_dir}/plugin.json"
    cat > "${root}/bin/cenci" <<'EOF'
#!/bin/sh
printf 'cenci %s\n' "$*" >>"${CALLS_FILE}"
exit 0
EOF
    chmod +x "${root}/bin/cenci"
}

run_case() {
    local name="$1" clients="$2"
    local build_flag="${3:---no-build}"
    local extra=()
    if [ "$#" -gt 3 ]; then extra=("${@:4}"); fi
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    case "${clients}" in
      claude) make_claude "${bin}"; prepare_checkout "${home}" claude; prepare_bootstrap_cenci "${home}" claude ;;
      codex) make_codex "${bin}" "${TEST_CODEX_LIST_FORMAT:-current}"; prepare_checkout "${home}" codex; prepare_bootstrap_cenci "${home}" codex ;;
      dual) make_claude "${bin}"; make_codex "${bin}" "${TEST_CODEX_LIST_FORMAT:-current}"; prepare_checkout "${home}" claude; prepare_bootstrap_cenci "${home}" claude ;;
    esac

    # TEST_TTY_KEYS (set, possibly empty) runs without --yes behind a pseudo
    # terminal that types those keys (printf %b), so a prompt reads them from
    # /dev/tty; CASE_TTY holds what the terminal showed. TEST_NO_TTY=1 runs
    # without --yes in a new session that has no controlling terminal.
    local yes_flag=(--yes)
    if [[ -n "${TEST_TTY_KEYS+x}" || -n "${TEST_NO_TTY:-}" ]]; then yes_flag=(); fi
    local install_cmd=(env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}"
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace"
        CLAUDE_REFRESH_FAIL_FILE="${case_dir}/claude-refresh-fail"
        CLAUDE_LIST_FAIL_FILE="${case_dir}/claude-list-fail"
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed"
        CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace"
        CODEX_INSTALLED_FILE="${case_dir}/codex-installed"
        CODEX_HOME="${TEST_CODEX_HOME:-${home}/.codex}" TEST_CODEX_PS="${TEST_CODEX_PS:-idle}"
        TEST_CODEX_LIVE_FILE="${TEST_CODEX_LIVE_FILE:-}" TEST_CODEX_PS_STATE="${TEST_CODEX_PS_STATE:-}"
        TEST_CODEX_ANCESTOR="${TEST_CODEX_ANCESTOR:-}" TEST_CODEX_PPID_FAIL="${TEST_CODEX_PPID_FAIL:-}"
        CENCI_TEST_CODEX_STOP_POLLS="${TEST_CODEX_STOP_POLLS:-}"
        CLAUDE_SKIP_INSTALL_PLUGIN="${TEST_SKIP_CLAUDE_PLUGIN:-}"
        bash "${ROOT}/install.sh" ${yes_flag[@]+"${yes_flag[@]}"} "${build_flag}" ${extra[@]+"${extra[@]}"})
    CASE_TTY="${case_dir}/tty"
    : >"${CASE_TTY}"

    set +e
    if [[ -n "${TEST_TTY_KEYS+x}" ]]; then
        local start="${case_dir}/start" quoted
        printf -v quoted '%q ' "${install_cmd[@]}"
        printf '#!/bin/sh\nexec %s >%q 2>&1\n' "${quoted}" "${output}" >"${start}"
        chmod +x "${start}"
        printf '%b' "${TEST_TTY_KEYS}" | timeout 20 script -qec "${start}" /dev/null >"${CASE_TTY}" 2>&1
    elif [[ -n "${TEST_NO_TTY:-}" ]]; then
        setsid --wait "${install_cmd[@]}" </dev/null >"${output}" 2>&1
    else
        "${install_cmd[@]}" >"${output}" 2>&1
    fi
    CASE_EXIT=$?
    set -e
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    CASE_HOME="${home}"
    CASE_BIN="${bin}"
}

# run_piped_case <name> <clients> <env_extra> [install.sh args...] — simulates
# the documented `curl -fsSL .../main/install.sh | bash` one-liner: install.sh
# is read from stdin (no on-disk script path for $0/BASH_SOURCE to resolve),
# the exact shape the new piped-only release-tag resolution + re-exec guard
# (#590) must detect. `bash -s -- <args>` is the standard way to forward
# arguments into a piped script's "$@" (see the plan's Architectural Context /
# Assumptions). <env_extra> is a single word-split string of NAME=value pairs
# (e.g. "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9 CENCI_REF=main") layered onto the
# env -i scrub — pass "" for none. Sets CASE_CURL_LOG (every curl-mock
# invocation, argv only — never the resolved redirect body) and
# CASE_COSIGN_LOG (every cosign-mock invocation, argv only — #626) alongside
# the usual run_case CASE_* outputs, so callers can assert whether/how the
# /releases/latest probe, the tag's install.sh + install.sh.bundle download,
# and the cosign verify-blob call happened.
#
# A cosign mock (mock_cosign, "pass" mode) is placed on this case's PATH by
# default — cosign is a new mandatory prerequisite for the default piped
# install path (#626), so every case that doesn't specifically test cosign's
# absence needs it present to reach a genuine verified success. Passing the
# literal token "COSIGN_MODE=absent" anywhere in <env_extra> both skips
# planting the mock (so `command -v cosign` genuinely fails, exercising the
# cosign-missing die path) and is otherwise inert once forwarded into the
# env -i call below (no mock exists to read it).
#
# Every case's CWD-for-the-invocation is case_dir, and case_dir always
# contains a readable regular file literally named "bash" (a decoy) planted
# before the run. In a real piped invocation $0 is the bare word "bash" (no
# path separator), so a naive from-file check (`[ -f "$pin_self" ]` alone)
# would resolve that -f/-r against CWD and be fooled into thinking this is a
# from-file run whenever the caller's CWD happens to contain a file named
# "bash" — silently skipping the release-tag pin. Planting the decoy in
# every piped case's CWD (not just one dedicated case) proves the guard's
# bare-word/no-path-separator detection (install.sh) isn't fooled by it,
# across every piped scenario this suite exercises.
run_piped_case() {
    local name="$1" clients="$2" env_extra="$3"
    shift 3
    local install_args=("$@")
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    local curl_log="${WORK}/${name}/curl-log" cosign_log="${WORK}/${name}/cosign-log"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    : >"${curl_log}"
    : >"${cosign_log}"
    # Decoy: a readable regular file literally named "bash" in the CWD the
    # piped invocation below runs from (see doc comment above).
    printf 'not a real shell\n' >"${case_dir}/bash"
    make_common_tools "${bin}"
    case "${env_extra}" in
      # make_common_tools now plants cosign ambiently (#700); genuine
      # absence must remove it again after that setup ran.
      *COSIGN_MODE=absent*) rm -f "${bin}/cosign" ;;
      *) mock_cosign "${bin}" ;;
    esac
    case "${clients}" in
      claude) make_claude "${bin}"; prepare_checkout "${home}" claude; prepare_bootstrap_cenci "${home}" claude ;;
      codex) make_codex "${bin}"; prepare_checkout "${home}" codex; prepare_bootstrap_cenci "${home}" codex ;;
    esac

    set +e
    # shellcheck disable=SC2086 # env_extra is intentionally word-split into
    # zero or more separate NAME=value tokens for env -i (see doc comment).
    # Run from case_dir (which holds the "bash" decoy file) so $0's bare-word
    # "bash" would resolve -f/-r false-positive against it if the guard
    # regressed to CWD-relative detection alone.
    (
        cd "${case_dir}" && \
        env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
            ROOT="${ROOT}" CURL_LOG="${curl_log}" COSIGN_LOG="${cosign_log}" \
            CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
            CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
            CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
            CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
            ${env_extra} \
            bash -s -- --yes --no-build ${install_args[@]+"${install_args[@]}"} <"${ROOT}/install.sh" >"${output}" 2>&1
    )
    CASE_EXIT=$?
    set -e
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    CASE_CURL_LOG="${curl_log}"
    CASE_COSIGN_LOG="${cosign_log}"
    CASE_HOME="${home}"
    CASE_BIN="${bin}"
}

# run_update_bootstrap_case <name> <clients> <env_extra> <checkout_tag>
# [install.sh args...] — simulates `cenci update` running straight out of an
# installed, managed marketplace checkout, the way the `cenci` wrapper execs
# it (`installer=${source_dir}/install.sh`, cenci:44): BASH_SOURCE[0]
# resolves inside ~/.claude or ~/.codex's plugins/marketplaces/cenci
# checkout, so the update-mode bootstrap gate (managed_checkout_dir, #700)
# can fire. Unlike run_piped_case (stdin, no on-disk path), this is a
# genuine from-file invocation of the checkout's own install.sh. <env_extra>
# follows run_piped_case's convention: a single word-split string of
# NAME=value pairs layered onto the env -i scrub (pass "" for none); the
# literal token "COSIGN_MODE=absent" additionally removes the ambient
# cosign mock (make_common_tools, #700) so `command -v cosign` genuinely
# fails. <checkout_tag> — pass "" to leave the checkout a plain (non-git)
# directory, which drives the bootstrap gate's fail-closed "can't prove
# currency" branch (`git describe` fails outright); pass a tag (e.g.
# "watch/v0.27.7") to git-tag the checkout via prepare_git_tagged_checkout
# so the gate instead exercises its actual `update_current_ref !=
# RESOLVED_REF` stale-tag comparison. Sets CASE_CURL_LOG / CASE_COSIGN_LOG
# (argv-only invocation logs) alongside the usual run_case CASE_* outputs so
# callers can assert whether/how the bootstrap's releases/latest probe,
# install.sh + install.sh.bundle download, and cosign verify-blob call
# happened.
run_update_bootstrap_case() {
    local name="$1" clients="$2" env_extra="$3" checkout_tag="$4"
    shift 4
    local install_args=("$@")
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    local curl_log="${WORK}/${name}/curl-log" cosign_log="${WORK}/${name}/cosign-log"
    local checkout
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    : >"${curl_log}"
    : >"${cosign_log}"
    make_common_tools "${bin}"
    case "${env_extra}" in
      *COSIGN_MODE=absent*) rm -f "${bin}/cosign" ;;
    esac
    case "${clients}" in
      claude)
        make_claude "${bin}"
        prepare_checkout "${home}" claude
        prepare_bootstrap_cenci "${home}" claude
        checkout="${home}/.claude/plugins/marketplaces/cenci"
        ;;
      codex)
        make_codex "${bin}"
        prepare_checkout "${home}" codex
        prepare_bootstrap_cenci "${home}" codex
        checkout="${home}/.codex/plugins/marketplaces/cenci"
        ;;
    esac
    if [[ -n "${checkout_tag}" ]]; then
        prepare_git_tagged_checkout "${checkout}" "${checkout_tag}"
    fi

    set +e
    # shellcheck disable=SC2086 # env_extra is intentionally word-split into
    # zero or more separate NAME=value tokens for env -i (see run_piped_case's
    # identical convention).
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        ROOT="${ROOT}" CURL_LOG="${curl_log}" COSIGN_LOG="${cosign_log}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
        ${env_extra} \
        bash "${checkout}/install.sh" --yes --no-build update ${install_args[@]+"${install_args[@]}"} >"${output}" 2>&1
    CASE_EXIT=$?
    set -e
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    # shellcheck disable=SC2034 # read by the sourcing suite
    CASE_CURL_LOG="${curl_log}"
    # shellcheck disable=SC2034 # read by the sourcing suite
    CASE_COSIGN_LOG="${cosign_log}"
    CASE_HOME="${home}"
    CASE_BIN="${bin}"
}

# run_doctor_case <name> <clients> [extra NAME=value env assignments for the
# doctor run...] — extra args are forwarded to `env -i` ahead of the doctor
# invocation, so callers can script additional env vars the mocked tools on
# PATH read (e.g. DOCKER_INFO_RUNTIMES for the docker mock).
run_doctor_case() {
    local name="$1" clients="$2"
    shift 2
    run_case "${name}" "${clients}"
    invoke_doctor "${name}" "$@"
}

# invoke_doctor <name> [NAME=value env assignments...] — runs `install.sh
# doctor` for an already-prepared case (run_case) under `env -i`, setting
# DOCTOR_EXIT and DOCTOR_OUTPUT.
invoke_doctor() {
    local name="$1"
    shift
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/doctor-output"
    set +e
    env -i HOME="${CASE_HOME}" PATH="${bin}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        "$@" \
        bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
    DOCTOR_EXIT=$?
    set -e
    DOCTOR_OUTPUT="${output}"
}

# run_doctor_case_with_daemon_status is run_doctor_case plus a fake
# `cenci` on the doctor-run PATH that exits daemon_exit on `daemon
# status` (0 = running, 1 = not running — mirrors runDaemonStatus in
# watch/main.go). Pre-creating "${WORK}/${name}/bin/cenci" before
# run_case's `mkdir -p` (idempotent) and make_common_tools (which only
# symlinks its own fixed tool list) leaves this fake in place for the doctor
# run that follows.
run_doctor_case_with_daemon_status() {
    local name="$1" clients="$2" daemon_exit="$3"
    local bin="${WORK}/${name}/bin"
    mkdir -p "${bin}"
    cat > "${bin}/cenci" <<EOF
#!/bin/sh
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = status ]; then
    exit ${daemon_exit}
fi
exit 0
EOF
    chmod +x "${bin}/cenci"
    run_doctor_case "${name}" "${clients}"
}

# write_service_fake <path> <service-mode> <daemon-exit> <install-exit> <tag> —
# writes a fake `cenci` at <path> for the login-service flows (#1168). Every call
# appends `<tag> <argv>` to CALLS_FILE. `daemon status` exits <daemon-exit>;
# `daemon install-service` exits <install-exit> (printing a reason on stderr when
# non-zero). <service-mode> selects the `daemon service-status` answer:
# enabled|disabled|not-installed|unsupported print `service: <mode>` and exit 0;
# `unknown-subcommand` is an older binary (stderr message, exit 2); `garbage`
# exits 0 with a first line that is not a service token. Every other verb
# exits 0 with no output.
write_service_fake() {
    local path="$1" mode="$2" daemon_exit="$3" install_exit="$4" tag="$5"
    mkdir -p "$(dirname "${path}")"
    cat > "${path}" <<EOF
#!/bin/sh
printf '%s %s\n' '${tag}' "\$*" >>"\${CALLS_FILE:?CALLS_FILE not set}"
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = status ]; then
    exit ${daemon_exit}
fi
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = service-status ]; then
    case '${mode}' in
        unknown-subcommand)
            echo "cenci: unknown subcommand 'service-status'" >&2
            exit 2
            ;;
        garbage)
            echo "something else entirely"
            exit 0
            ;;
        *)
            echo "service: ${mode}"
            exit 0
            ;;
    esac
fi
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = install-service ]; then
    if [ ${install_exit} -ne 0 ]; then
        echo "systemctl --user enable --now cenci-watch.service: exit status 1" >&2
    fi
    exit ${install_exit}
fi
exit 0
EOF
    chmod +x "${path}"
}

# run_doctor_case_with_service <name> <service-mode> [daemon-exit] — a doctor run
# whose PATH `cenci` answers `daemon service-status` per write_service_fake
# (`daemon status` exits <daemon-exit>, default 0 = running).
run_doctor_case_with_service() {
    local name="$1" mode="$2" daemon_exit="${3:-0}"
    mkdir -p "${WORK}/${name}/bin"
    write_service_fake "${WORK}/${name}/bin/cenci" "${mode}" "${daemon_exit}" 0 path
    run_doctor_case "${name}" claude
}

# run_install_case_with_service <name> <service-mode> <install-exit> [install.sh
# args...] — an install run (run_case, so --yes --no-build plus the extra args)
# whose plugin-cache binary (tag `cache`, the one step_cenci_watch_setup
# provisions) is a write_service_fake. Pre-seeding the cache manifest makes
# prepare_bootstrap_cenci return early, so this fake is the binary the installer
# resolves.
run_install_case_with_service() {
    local name="$1" mode="$2" install_exit="$3"
    shift 3
    local root="${WORK}/${name}/home/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
    mkdir -p "${root}/.claude-plugin"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/.claude-plugin/plugin.json"
    write_service_fake "${root}/bin/cenci" "${mode}" 1 "${install_exit}" cache
    run_case "${name}" claude --no-build "$@"
}

# write_core_fake <path> <mode> — writes a fake `cenci` at <path> for doctor's
# Herdr Core line (#2042). Every call appends `path <argv>` to CALLS_FILE. The
# report text repeats what `cenci autonomy core` prints; the `autonomy core`
# tests in watch/autonomy_status_cmd_test.go pin the real lines. <mode>:
#   ready|older|newer|unavailable — that report, exit 0;
#   control      — an older-Core report whose values carry control bytes;
#   unknown-subcommand — an older binary without the subverb (exit 2);
#   garbage      — exits 0 with an unrecognized first line;
#   nonzero      — prints a ready report but exits 1.
# Every other verb exits 0 with no output.
write_core_fake() {
    local path="$1" mode="$2"
    mkdir -p "$(dirname "${path}")"
    cat > "${path}" <<EOF
#!/bin/sh
printf 'path %s\n' "\$*" >>"\${CALLS_FILE:?CALLS_FILE not set}"
[ "\${1:-}" = autonomy ] && [ "\${2:-}" = core ] || exit 0
report() {
    printf 'core: %s\nreason: %s\nholds work: %s\nnext: %s\n' "\$1" "\$2" "\$3" "\$4"
}
case '${mode}' in
    ready) report ready 'Herdr Core 0.1.23 is the tested version' no 'no action needed' ;;
    older) report unverified 'Herdr Core 0.1.22 is older than the tested 0.1.23' yes 'herdr-core update --version 0.1.23' ;;
    newer) report unverified 'Herdr Core 0.1.24 is newer than the tested 0.1.23' no 'no action needed' ;;
    unavailable) report unavailable 'no Herdr Core is running' yes 'herdr-core server start' ;;
    control)
        printf 'core: unverified\nreason: Herdr\001 Core\a is\033 older\r\nholds work: y\001es\nnext: up\033date\a\n'
        ;;
    unknown-subcommand)
        echo "cenci autonomy: unknown subcommand 'core'" >&2
        exit 2
        ;;
    garbage) echo "something else entirely" ;;
    nonzero)
        report ready 'Herdr Core 0.1.23 is the tested version' no 'no action needed'
        exit 1
        ;;
    *) exit 64 ;;
esac
exit 0
EOF
    chmod +x "${path}"
}

# write_core_timeout_fake <path> — writes a fake `timeout` at <path>, which
# run_bounded prefers over its own watchdog. It models a hung `autonomy core`:
# that call is not run, `timeout <limit> <argv>` is appended to CALLS_FILE and
# the exit status is 124, as GNU timeout reports an expired limit. Every other
# command runs unbounded.
write_core_timeout_fake() {
    local path="$1"
    mkdir -p "$(dirname "${path}")"
    cat > "${path}" <<'EOF'
#!/bin/sh
limit="$1"
shift
case "$*" in
    *" autonomy core")
        printf 'timeout %s %s\n' "${limit}" "$*" >>"${CALLS_FILE:?CALLS_FILE not set}"
        exit 124
        ;;
esac
exec "$@"
EOF
    chmod +x "${path}"
}

# run_doctor_case_with_core <name> <mode> [NAME=value env assignments for the
# doctor run...] — a doctor run whose PATH `cenci` answers `autonomy core` per
# write_core_fake.
run_doctor_case_with_core() {
    local name="$1" mode="$2"
    shift 2
    write_core_fake "${WORK}/${name}/bin/cenci" "${mode}"
    run_doctor_case "${name}" claude "$@"
}

# assert_core_line <output-file> <line> — <output-file> holds exactly one
# `Herdr Core:` line and it is exactly <line>, mark and indent included.
assert_core_line() {
    local file="$1" want="$2" got
    assert_line_count "${file}" "Herdr Core:" 1
    got="$(grep -F -- "Herdr Core:" "${file}")"
    if [[ "${got}" != "${want}" ]]; then
        echo "FAIL: unexpected Herdr Core line in ${file}" >&2
        printf 'want: %q\n got: %q\n' "${want}" "${got}" >&2
        exit 1
    fi
}

# seed_hook_health_record <state_root> <record_name> <content> — plants a
# plain-text record at <state_root>/cenci/hook-health/<record_name> with the
# store's modes (dirs 0700, file 0600). <state_root> is a per-case temp dir, so
# the real hook-health store is never touched. Content is written verbatim
# (printf %b, so callers control the trailing newline).
seed_hook_health_record() {
    local root="$1" record="$2" content="$3"
    mkdir -p "${root}"
    mkdir -p "${root}/cenci/hook-health"
    chmod 700 "${root}/cenci" "${root}/cenci/hook-health"
    printf '%b' "${content}" >"${root}/cenci/hook-health/${record}"
    chmod 600 "${root}/cenci/hook-health/${record}"
}

# write_hook_health_fake <path> <mode> <version-mode> <tag> — writes a fake
# `cenci` executable at <path> (#1419). Every call appends `<tag> <argv>` to
# CALLS_FILE, so a test can tell WHICH binary ran a verb (`path` for a fake on
# the case PATH, `cache` for the plugin-cache binary). <mode> selects the
# `cenci daemon hook-health` answer (healthy|recovered|no-evidence|
# current-failure|…|unknown-subcommand|garbage|nonzero, see
# run_doctor_case_with_hook_health). <version-mode> selects the `cenci version`
# answer: `fail` exits 1 with no output, `empty` exits 0 with no output,
# `noisy` prints a first line carrying non-printable bytes (0x01, BEL) plus a
# second line `second-line-marker`, and anything else is printed verbatim as
# the single first line (e.g. `cenci 2.43.1`). Every other verb exits 0.
write_hook_health_fake() {
    local path="$1" mode="$2" version_mode="$3" tag="$4"
    mkdir -p "$(dirname "${path}")"
    cat > "${path}" <<EOF
#!/bin/sh
printf '%s %s\n' '${tag}' "\$*" >>"\${CALLS_FILE:?CALLS_FILE not set}"
if [ "\${1:-}" = version ]; then
    case '${version_mode}' in
        fail) exit 1 ;;
        empty) exit 0 ;;
        noisy)
            printf 'cenci\001 2.40.0\a\nsecond-line-marker\n'
            exit 0
            ;;
        *)
            printf '%s\n' '${version_mode}'
            exit 0
            ;;
    esac
fi
if [ "\${1:-}" = daemon ] && [ "\${2:-}" = hook-health ]; then
    if [ "\${3:-}" = --registrations ]; then
        case "\${4:-}" in
            claude) dir=hooks ;;
            codex) dir=codex ;;
            *) exit 2 ;;
        esac
        # Demand the actual active manifest on stdin, not a stale cache.
        cmp -s - "\${BUNDLE:?}/\$dir/hooks.json" || exit 1
        printf 'registrations: %s\n' "\${REGISTRATION_REPLY:-watch}"
        exit "\${REGISTRATION_EXIT:-0}"
    fi
    case '${mode}' in
        unknown-subcommand)
            echo "cenci: unknown subcommand 'hook-health'" >&2
            exit 2
            ;;
        garbage)
            echo "something else entirely"
            exit 0
            ;;
        nonzero)
            echo "hook health: healthy"
            exit 1
            ;;
        current-failure)
            echo "hook health: current-failure"
            echo "  delivery-failure (claude, 2026-01-01T00:00:00Z): daemon unreachable"
            exit 0
            ;;
        no-evidence-untrusted)
            echo "hook health: no-evidence"
            echo "  untrusted store: stubbed reporter reason line"
            exit 0
            ;;
        no-evidence-generic)
            echo "hook health: no-evidence"
            echo "  no recent records: this is not proof of health (hooks may not have run, or records are older than 24h)"
            exit 0
            ;;
        healthy-untrusted)
            echo "hook health: healthy"
            echo "  untrusted store: stubbed reporter reason line"
            exit 0
            ;;
        current-failure-untrusted)
            echo "hook health: current-failure"
            echo "  untrusted store: stubbed reporter reason line"
            exit 0
            ;;
        *)
            echo "hook health: ${mode}"
            exit 0
            ;;
    esac
fi
exit 0
EOF
    chmod +x "${path}"
}

# cache_hook_health_root <home> <client> — echoes the version-pinned plugin
# cache root prepare_cache_hook_health_cenci provisions.
cache_hook_health_root() {
    local home="$1" client="$2"
    if [[ "${client}" == claude ]]; then
        printf '%s\n' "${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
    else
        printf '%s\n' "${home}/.codex/plugins/cache/cenci/cenci-watch/1.0.0"
    fi
}

# prepare_cache_hook_health_cenci <home> <client> <mode> <version-line> —
# pre-seeds the plugin-cache binary (tag `cache`) BEFORE run_case: with the
# manifest already present, prepare_bootstrap_cenci returns early, so the
# installer's current_cenci_binary / cached_cenci_binary resolve this fake
# instead of the generic bootstrapped one (#1419).
prepare_cache_hook_health_cenci() {
    local home="$1" client="$2" mode="$3" version_line="$4" root manifest_dir
    root="$(cache_hook_health_root "${home}" "${client}")"
    if [[ "${client}" == claude ]]; then
        manifest_dir=.claude-plugin
    else
        manifest_dir=.codex-plugin
    fi
    mkdir -p "${root}/${manifest_dir}"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/${manifest_dir}/plugin.json"
    write_hook_health_fake "${root}/bin/cenci" "${mode}" "${version_line}" cache
}

# run_update_again <name> — re-runs the installer in update mode for an
# already-installed run_case <name> (the opencode-idempotent update pattern),
# setting UPDATE_EXIT and UPDATE_OUTPUT.
run_update_again() {
    local name="$1"
    local case_dir="${WORK}/${name}"
    UPDATE_OUTPUT="${case_dir}/update-output"
    set +e
    env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        bash "${ROOT}/install.sh" update --yes --no-build >"${UPDATE_OUTPUT}" 2>&1
    # shellcheck disable=SC2034 # read by the sourcing suite
    UPDATE_EXIT=$?
    set -e
}

# run_shadow_doctor_case <name> <shape> <path-version-mode> [NAME=value env
# assignments for the doctor run...] — a `--doctor` run with a seeded healthy
# cache binary (`cenci 2.43.1`) and a stale `cenci` earlier on the doctor PATH
# (#1419). The install (run_case) happens first with no PATH `cenci`, then the
# shadow is arranged, then invoke_doctor runs. <shape>:
#   file       — a regular file at <bin>/cenci;
#   symlink    — <bin>/cenci -> <case>/stale/cenci (a link into an old cache);
#   chain      — <bin>/cenci -> ~/.local/bin/cenci -> the cache binary (not a
#                shadow at all: it IS the cache binary);
#   local-link — ~/.local/bin/cenci -> <case>/stale/cenci, with the doctor
#                PATH forced to ~/.local/bin first (forward PATH= yourself).
# <path-version-mode> is write_hook_health_fake's version mode for the stale
# fake. Sets STALE_BIN (the stale fake) and CACHE_BIN (the cache binary).
run_shadow_doctor_case() {
    local name="$1" shape="$2" version_mode="$3"
    shift 3
    local home="${WORK}/${name}/home" bin="${WORK}/${name}/bin"
    local stale_fake="${WORK}/${name}/stale/cenci"
    prepare_cache_hook_health_cenci "${home}" claude healthy "cenci 2.43.1"
    CACHE_BIN="$(cache_hook_health_root "${home}" claude)/bin/cenci"
    run_case "${name}" claude
    mkdir -p "${home}/.local/bin"
    case "${shape}" in
        file)
            STALE_BIN="${bin}/cenci"
            write_hook_health_fake "${STALE_BIN}" unknown-subcommand "${version_mode}" path
            ;;
        symlink)
            STALE_BIN="${stale_fake}"
            write_hook_health_fake "${stale_fake}" unknown-subcommand "${version_mode}" path
            ln -sf "${stale_fake}" "${bin}/cenci"
            ;;
        chain)
            STALE_BIN="${CACHE_BIN}"
            ln -sf "${CACHE_BIN}" "${home}/.local/bin/cenci"
            ln -sf "${home}/.local/bin/cenci" "${bin}/cenci"
            ;;
        local-link)
            STALE_BIN="${stale_fake}"
            write_hook_health_fake "${stale_fake}" unknown-subcommand "${version_mode}" path
            ln -sf "${stale_fake}" "${home}/.local/bin/cenci"
            ;;
        *)
            echo "FAIL: unknown shadow shape '${shape}'" >&2
            exit 1
            ;;
    esac
    invoke_doctor "${name}" "$@"
}

# run_doctor_case_with_hook_health <name> <clients> <mode> [NAME=value env
# assignments for the doctor run...] — drives doctor_hook_health (#1239). <mode>
# selects the fake `cenci` on the doctor-run PATH:
#   healthy|recovered|no-evidence|current-failure — `cenci daemon hook-health`
#       prints that state's stable first line (`hook health: <token>`) and
#       exits 0, as the real reporter does (plus a detail line for
#       current-failure);
#   no-evidence-untrusted — first line `hook health: no-evidence`, then the
#       reporter's `  untrusted store: …` reason line (#1416);
#   no-evidence-generic — first line `hook health: no-evidence`, then today's
#       `  no recent records: …` line, as an older binary prints it (#1416);
#   healthy-untrusted|current-failure-untrusted — a first line that is NOT
#       no-evidence followed by an `  untrusted store: …` line 2: only the
#       no-evidence arm may react to that line (#1416);
#   unknown-subcommand — an older binary without the subverb: prints "unknown
#       subcommand" on stderr and exits 2;
#   garbage — exits 0 but prints a first line that is not a known token;
#   nonzero — prints a valid healthy first line but exits 1;
#   none — no cenci binary at all: the bootstrapped cache binary and any PATH
#       entry are removed after the install, so doctor must read the
#       missing-binary and bootstrap-failure records directly. Seed them first with
#       seed_hook_health_record into "${WORK}/<name>/home/.local/state" (the
#       default state root, since the doctor env has only HOME and PATH) or
#       into another root selected through a forwarded XDG_STATE_HOME=...
run_doctor_case_with_hook_health() {
    local name="$1" clients="$2" mode="$3"
    shift 3
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/doctor-output"
    if [[ "${mode}" != none ]]; then
        # HH_PATH_VERSION (optional, a prefix assignment like HH_SNAPSHOT_ROOT)
        # selects what the PATH fake answers to `cenci version` (see
        # write_hook_health_fake's version modes); default `empty` keeps the
        # fake as silent about its version as it was before #1419.
        write_hook_health_fake "${bin}/cenci" "${mode}" "${HH_PATH_VERSION:-empty}" path
        run_doctor_case "${name}" "${clients}" "$@"
        return 0
    fi

    run_case "${name}" "${clients}"
    rm -f "${bin}/cenci" \
        "${CASE_HOME}"/.claude/plugins/cache/cenci/cenci-watch/*/bin/cenci \
        "${CASE_HOME}"/.codex/plugins/cache/cenci/cenci-watch/*/bin/cenci
    # The no-binary doctor path needs the clock and find(1); the minimal case
    # PATH carries neither.
    ln -sf "$(command -v date)" "${bin}/date"
    ln -sf "$(command -v find)" "${bin}/find"
    # HH_SNAPSHOT_ROOT (optional, set by the caller as a prefix assignment):
    # the state root whose whole tree must come out of doctor exactly as it went
    # in. The snapshot is taken after the install and before the doctor run, so
    # only doctor's own effect is compared (#1416: doctor never creates, chmods,
    # chowns or removes anything in the store).
    local before="" after=""
    if [[ -n "${HH_SNAPSHOT_ROOT:-}" ]]; then
        before="${WORK}/${name}/store-before"
        after="${WORK}/${name}/store-after"
        snapshot_tree "${HH_SNAPSHOT_ROOT}" >"${before}"
    fi
    invoke_doctor "${name}" "$@"
    if [[ -n "${HH_SNAPSHOT_ROOT:-}" ]]; then
        snapshot_tree "${HH_SNAPSHOT_ROOT}" >"${after}"
        if ! cmp -s "${before}" "${after}"; then
            echo "FAIL: doctor changed the hook-health store tree under ${HH_SNAPSHOT_ROOT}" >&2
            diff "${before}" "${after}" >&2 || true
            exit 1
        fi
    fi
}

# snapshot_tree <dir> — prints a stable description of everything under <dir>
# (including <dir> itself): per entry its path, type, mode, owner, group, size
# and mtime, a symlink's target, and a regular file's exact bytes. Two
# snapshots are equal only when nothing was created, removed, chmod'd, chown'd,
# rewritten or retargeted in between. Fails the whole suite loudly when <dir> is
# missing, when find fails, or when the listing is empty or lacks <dir> itself,
# so a vacuous snapshot can never pass a comparison. Uses GNU stat or BSD stat,
# detected once.
SNAPSHOT_STAT_FLAVOR=""
snapshot_tree() {
    local dir="$1" entry listing
    if [[ ! -e "${dir}" && ! -L "${dir}" ]]; then
        echo "FAIL: snapshot root does not exist: ${dir}" >&2
        exit 1
    fi
    if [[ -z "${SNAPSHOT_STAT_FLAVOR}" ]]; then
        if stat -c '%n' / >/dev/null 2>&1; then
            SNAPSHOT_STAT_FLAVOR="gnu"
        else
            SNAPSHOT_STAT_FLAVOR="bsd"
        fi
    fi
    listing="$(find "${dir}")" || {
        echo "FAIL: find failed while snapshotting ${dir}" >&2
        exit 1
    }
    listing="$(printf '%s\n' "${listing}" | sort)" || {
        echo "FAIL: sort failed while snapshotting ${dir}" >&2
        exit 1
    }
    if [[ -z "${listing}" || $'\n'"${listing}"$'\n' != *$'\n'"${dir}"$'\n'* ]]; then
        echo "FAIL: snapshot of ${dir} is empty or lacks the root entry" >&2
        exit 1
    fi
    while IFS= read -r entry; do
        if [[ "${SNAPSHOT_STAT_FLAVOR}" == "gnu" ]]; then
            stat -c '%n|%F|%a|%u|%g|%s|%Y' "${entry}" || exit 1
        else
            stat -f '%N|%HT|%Lp|%u|%g|%z|%m' "${entry}" || exit 1
        fi
        if [[ -L "${entry}" ]]; then
            readlink "${entry}"
        elif [[ -f "${entry}" ]]; then
            cat "${entry}"
        fi
    done <<<"${listing}"
}

# run_doctor_case_with_docker_runtimes <name> <clients> <runtimes_json> — like
# run_doctor_case, but sets DOCKER_INFO_RUNTIMES for the doctor invocation so
# the docker mock's `docker info --format '{{json .Runtimes}}'` branch answers
# with <runtimes_json>, exercising doctor_sysbox's presence/absence branches
# (#587, mirroring #585's SysboxRegistered detection: presence of the
# "sysbox-runc" key in the Runtimes map).
run_doctor_case_with_docker_runtimes() {
    local name="$1" clients="$2" runtimes_json="$3"
    run_doctor_case "${name}" "${clients}" "DOCKER_INFO_RUNTIMES=${runtimes_json}"
}

# run_doctor_case_with_docker_info_failure <name> <clients> — like
# run_doctor_case, but sets DOCKER_INFO_FAIL for the doctor invocation so the
# docker mock's `docker info --format '{{json .Runtimes}}'` branch itself
# fails (exit 1, no stdout), exercising doctor_sysbox's distinct "could not
# query docker info" path (#587 review fix) rather than the generic
# "not registered" message a genuinely-absent sysbox-runc runtime produces.
run_doctor_case_with_docker_info_failure() {
    local name="$1" clients="$2"
    run_doctor_case "${name}" "${clients}" "DOCKER_INFO_FAIL=1"
}

# run_doctor_case_with_podman <name> <clients> — like run_doctor_case, but
# stubs a `podman` executable onto the case's PATH before the run so
# container_runtime() resolves "podman" (have podman is checked before
# docker), exercising doctor_sysbox's runtime-gated self-skip: #585's sysbox
# preflight/detection is Docker-only, so the doctor check must not run at all
# under Podman.
run_doctor_case_with_podman() {
    local name="$1" clients="$2"
    local bin="${WORK}/${name}/bin"
    mkdir -p "${bin}"
    cat > "${bin}/podman" <<'EOF'
#!/bin/sh
exit 0
EOF
    chmod +x "${bin}/podman"
    run_doctor_case "${name}" "${clients}"
}

# run_doctor_case_with_podman_preferred_and_docker_runtimes <name> <clients>
# <runtimes_json> — like run_doctor_case_with_podman, but ALSO scripts
# DOCKER_INFO_RUNTIMES for the run (make_common_tools already stubs a docker
# mock unconditionally). This is the dual-runtime host #630 fixes:
# container_runtime() still resolves "podman" first (have podman is checked
# before docker), but doctor_sysbox must now probe Docker's sysbox
# registration independently whenever `have docker`, regardless of which
# runtime is preferred for ordinary launches.
run_doctor_case_with_podman_preferred_and_docker_runtimes() {
    local name="$1" clients="$2" runtimes_json="$3"
    local bin="${WORK}/${name}/bin"
    mkdir -p "${bin}"
    cat > "${bin}/podman" <<'EOF'
#!/bin/sh
exit 0
EOF
    chmod +x "${bin}/podman"
    run_doctor_case "${name}" "${clients}" "DOCKER_INFO_RUNTIMES=${runtimes_json}"
}

# make_sysbox_runc_binary <path> <version-line> [exit-code=0] — writes an
# executable at an arbitrary absolute path (not necessarily on PATH) that
# answers `<path> --version` with <version-line>, simulating the real
# sysbox-runc binary doctor_sysbox resolves via the "path" field of the
# `docker info --format '{{json .Runtimes}}'` sysbox-runc entry (#630's Q2).
make_sysbox_runc_binary() {
    local path="$1" version_line="$2" exit_code="${3:-0}"
    mkdir -p "$(dirname "${path}")"
    cat > "${path}" <<EOF
#!/bin/sh
if [ "\${1:-}" = --version ]; then
    printf '%s\n' "${version_line}"
    exit ${exit_code}
fi
exit 0
EOF
    chmod +x "${path}"
}

# run_doctor_case_with_sysbox_path_fallback <name> <clients> <runtimes_json>
# <version-line> — like run_doctor_case_with_docker_runtimes, but pre-creates
# a `sysbox-runc` binary directly on the case's own PATH (its bin dir)
# BEFORE run_case's own `mkdir -p` (idempotent, same pre-creation order as
# run_doctor_case_with_daemon_status above) so it's in place when doctor_sysbox
# falls back to `sysbox-runc --version` on PATH — exercised when the
# runtimes_json's sysbox-runc entry has no usable "path" field (#630's Q2
# fallback chain: JSON path -> PATH -> "unknown").
run_doctor_case_with_sysbox_path_fallback() {
    local name="$1" clients="$2" runtimes_json="$3" version_line="$4"
    local bin="${WORK}/${name}/bin"
    mkdir -p "${bin}"
    cat > "${bin}/sysbox-runc" <<EOF
#!/bin/sh
if [ "\${1:-}" = --version ]; then
    printf '%s\n' "${version_line}"
    exit 0
fi
exit 0
EOF
    chmod +x "${bin}/sysbox-runc"
    run_doctor_case_with_docker_runtimes "${name}" "${clients}" "${runtimes_json}"
}

# run_doctor_case_with_cosign <name> <clients> <present|absent> — like
# run_doctor_case, but explicitly controls cosign's presence for the doctor
# run specifically. make_common_tools now plants a "pass"-mode cosign mock
# ambiently (like git/curl) for every setup path (#700), so this can no
# longer simply skip planting one to model "absent" — run_case's own
# make_common_tools call (inside the inlined run_doctor_case body below)
# would recreate it before the doctor invocation ran. Instead this inlines
# run_doctor_case's body with an `rm -f "${bin}/cosign"` interposed between
# run_case's setup and the doctor invocation itself, so <cosign_present>=
# "absent" still genuinely exercises cosign's absence (#626); any other
# value (e.g. "present") leaves the ambient mock as-is. Exercises doctor's
# cosign check, promoted from optional to required (#700) since cosign is
# now also a hard prerequisite for the update-mode bootstrap, not only the
# piped install path.
run_doctor_case_with_cosign() {
    local name="$1" clients="$2" cosign_present="$3"
    run_case "${name}" "${clients}"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/doctor-output"
    [ "${cosign_present}" = present ] || rm -f "${bin}/cosign"
    set +e
    env -i HOME="${CASE_HOME}" PATH="${bin}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
    DOCTOR_EXIT=$?
    set -e
    DOCTOR_OUTPUT="${output}"
}

# run_doctor_case_with_node <name> <clients> <node-version|absent> — like
# run_doctor_case, but plants a fake `node` printing <node-version> for
# `node --version` on the doctor-run PATH (or none for "absent"), exercising
# doctor_codex_support's Codex workflow runtime line (#1233). The fake is
# planted after run_case's setup so make_common_tools cannot interfere.
run_doctor_case_with_node() {
    local name="$1" clients="$2" node_version="$3"
    run_case "${name}" "${clients}"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/doctor-output"
    rm -f "${bin}/node"
    if [ "${node_version}" != absent ]; then
        printf '#!/bin/sh\nprintf '"'"'%%s\\n'"'"' "%s"\n' "${node_version}" >"${bin}/node"
        chmod +x "${bin}/node"
    fi
    set +e
    env -i HOME="${CASE_HOME}" PATH="${bin}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
    DOCTOR_EXIT=$?
    set -e
    DOCTOR_OUTPUT="${output}"
}

# run_doctor_case_with_stale_pin_checkout <name> <clients> <checkout-tag>
# <release-env> — like run_doctor_case, but pre-tags the managed marketplace
# checkout at <checkout-tag> (prepare_git_tagged_checkout) before the doctor
# run, and layers <release-env> (a single NAME=value token, e.g.
# "CENCI_FAKE_RELEASE_TAG=watch/v9.9.9" or "CENCI_FAKE_NO_RELEASE=1") onto
# the doctor invocation's env. Exercises check_stale_marketplace_pin's
# comparison between the checkout's actual pinned ref and cenci_latest_ref
# (#700) — AC7/AC8.
run_doctor_case_with_stale_pin_checkout() {
    local name="$1" clients="$2" checkout_tag="$3" release_env="$4"
    local home="${WORK}/${name}/home" bin="${WORK}/${name}/bin"
    local calls="${WORK}/${name}/calls" output="${WORK}/${name}/doctor-output"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    case "${clients}" in
      claude)
        make_claude "${bin}"
        prepare_checkout "${home}" claude
        prepare_git_tagged_checkout "${home}/.claude/plugins/marketplaces/cenci" "${checkout_tag}"
        prepare_bootstrap_cenci "${home}" claude
        ;;
      codex)
        make_codex "${bin}"
        prepare_checkout "${home}" codex
        prepare_git_tagged_checkout "${home}/.codex/plugins/marketplaces/cenci" "${checkout_tag}"
        prepare_bootstrap_cenci "${home}" codex
        ;;
    esac
    set +e
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        "${release_env}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
    DOCTOR_EXIT=$?
    set -e
    DOCTOR_OUTPUT="${output}"
}

# run_case_opencode <name> <clients> <opencode-version|absent> [build_flag]
# [extra args...] — like run_case, but additionally provisions a mocked
# `opencode` executable (unless <opencode-version> is the literal string
# "absent") plus the real OpenCode assets step_opencode_setup will resolve
# via find_plugin_path (prepare_opencode_checkout_assets). step_opencode_setup
# (#491, not yet implemented) is assumed to gate its own ask_yn opt-in with a
# "y" default — mirroring the existing SwiftBar-widget precedent
# (step_cenci_watch_setup's `ask_yn "SwiftBar detected..." y`) for an
# already-detected optional integration — so plain --yes (no interactive tty
# stub) is expected to proceed with it once implemented.
run_case_opencode() {
    local name="$1" clients="$2" opencode_version="$3"
    shift 3
    local build_flag="${1:---no-build}"
    local extra=()
    if [ "$#" -gt 1 ]; then extra=("${@:2}"); fi
    local case_dir="${WORK}/${name}" home="${WORK}/${name}/home"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/output" calls="${WORK}/${name}/calls"
    mkdir -p "${home}" "${bin}"
    : >"${calls}"
    make_common_tools "${bin}"
    case "${clients}" in
    claude)
        make_claude "${bin}"
        prepare_checkout "${home}" claude
        prepare_bootstrap_cenci "${home}" claude
        prepare_opencode_checkout_assets "${home}" claude
        ;;
    codex)
        make_codex "${bin}"
        prepare_checkout "${home}" codex
        prepare_bootstrap_cenci "${home}" codex
        prepare_opencode_checkout_assets "${home}" codex
        ;;
    dual)
        make_claude "${bin}"
        make_codex "${bin}"
        prepare_checkout "${home}" claude
        prepare_bootstrap_cenci "${home}" claude
        prepare_opencode_checkout_assets "${home}" claude
        ;;
    esac
    if [ "${opencode_version}" != absent ]; then
        make_opencode "${bin}" "${opencode_version}"
    fi

    set +e
    env -i HOME="${home}" PATH="${bin}" CALLS_FILE="${calls}" \
        CLAUDE_MARKETPLACE_FILE="${case_dir}/claude-marketplace" \
        CLAUDE_REFRESH_FAIL_FILE="${case_dir}/claude-refresh-fail" \
        CLAUDE_LIST_FAIL_FILE="${case_dir}/claude-list-fail" \
        CLAUDE_INSTALLED_FILE="${case_dir}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${case_dir}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${case_dir}/codex-installed" \
        bash "${ROOT}/install.sh" --yes "${build_flag}" ${extra[@]+"${extra[@]}"} >"${output}" 2>&1
    # shellcheck disable=SC2034 # read by the sourcing suite
    CASE_EXIT=$?
    set -e
    # shellcheck disable=SC2034 # read by the sourcing suite
    CASE_OUTPUT="${output}"
    CASE_CALLS="${calls}"
    CASE_HOME="${home}"
    CASE_BIN="${bin}"
}

# run_opencode_doctor_case <name> <clients> <opencode-version|absent> — like
# run_doctor_case, but runs run_case_opencode first so the mocked `opencode`
# executable and checkout assets are in place for doctor to detect.
run_opencode_doctor_case() {
    local name="$1" clients="$2" opencode_version="$3"
    run_case_opencode "${name}" "${clients}" "${opencode_version}"
    local bin="${WORK}/${name}/bin" output="${WORK}/${name}/doctor-output"
    set +e
    env -i HOME="${CASE_HOME}" PATH="${bin}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        bash "${ROOT}/install.sh" doctor >"${output}" 2>&1
    # shellcheck disable=SC2034 # read by the sourcing suite
    DOCTOR_EXIT=$?
    set -e
    DOCTOR_OUTPUT="${output}"
}

# opencode_doctor_with_fixture <name> <json> [NAME=value env assignments...] —
# for a case prepared by run_case_opencode: writes <json> as the host
# ~/.config/opencode/opencode.json, runs doctor (invoke_doctor), and proves
# doctor never modified the file (cmp against a copy taken beforehand).
opencode_doctor_with_fixture() {
    local name="$1" json="$2"
    shift 2
    local config="${CASE_HOME}/.config/opencode/opencode.json"
    mkdir -p "${CASE_HOME}/.config/opencode"
    printf '%s\n' "${json}" >"${config}"
    cp "${config}" "${WORK}/${name}/fixture-original"
    invoke_doctor "${name}" "$@"
    cmp "${WORK}/${name}/fixture-original" "${config}"
}

# assert_allow_all_line <output-file> <config-path> — <output-file> holds
# exactly one allow-all finding, it is a `warn` line (install.sh's warn prints
# `  ! ` when colors are off, as under env -i without a tty), and that ONE line
# carries the finding text, the config path, the remediation framing and the
# manual jq command.
assert_allow_all_line() {
    local file="$1" config="$2" count line needle rc=0
    count="$(grep -cF -- "grants global allow-all permissions" "${file}")" || rc=$?
    if [ "${rc}" -gt 1 ]; then
        echo "FAIL: grep errored (rc ${rc}) counting allow-all lines in ${file}" >&2
        exit 1
    fi
    [ "${rc}" -eq 1 ] && count=0
    if ! [[ "${count}" =~ ^[0-9]+$ ]]; then
        echo "FAIL: non-numeric allow-all line count '${count}' for ${file}" >&2
        exit 1
    fi
    if [ "${count}" -ne 1 ]; then
        echo "FAIL: expected exactly one allow-all line in ${file}, got ${count}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
    line="$(grep -F -- "grants global allow-all permissions" "${file}")"
    case "${line}" in
    "  ! "*) ;;
    *)
        echo "FAIL: allow-all finding is not a warn line ('  ! ' marker): ${line}" >&2
        exit 1
        ;;
    esac
    for needle in \
        "grants global allow-all permissions" \
        "${config}" \
        "older cenci versions may have added" \
        "if you did not set these yourself" \
        "jq 'del(.permission, .autoupdate)'" \
        "cat \"${config}.tmp\" > \"${config}\" && rm \"${config}.tmp\""; do
        case "${line}" in
        *"${needle}"*) ;;
        *)
            echo "FAIL: allow-all line lacks '${needle}': ${line}" >&2
            exit 1
            ;;
        esac
    done
}

# assert_allow_all_warning <config-path> — the last doctor run flagged
# <config-path> as granting global allow-all permissions, with the manual
# remediation, all on one warn line.
assert_allow_all_warning() {
    local config="$1"
    assert_contains "${DOCTOR_OUTPUT}" "grants global allow-all permissions"
    assert_contains "${DOCTOR_OUTPUT}" "${config}"
    assert_contains "${DOCTOR_OUTPUT}" "older cenci versions may have added"
    assert_contains "${DOCTOR_OUTPUT}" "if you did not set these yourself"
    assert_contains "${DOCTOR_OUTPUT}" "jq 'del(.permission, .autoupdate)'"
    assert_allow_all_line "${DOCTOR_OUTPUT}" "${config}"
}

# assert_no_allow_all_warning — the last doctor run reached the OpenCode block
# (so silence is not vacuous) yet printed no allow-all finding and no jq error.
assert_no_allow_all_warning() {
    assert_contains "${DOCTOR_OUTPUT}" "OpenCode skills"
    assert_not_contains "${DOCTOR_OUTPUT}" "grants global allow-all permissions"
    assert_not_contains "${DOCTOR_OUTPUT}" "older cenci versions may have added"
    assert_not_contains "${DOCTOR_OUTPUT}" "jq: error"
}

# invoke_uninstall <name> [NAME=value env assignments...] — runs `install.sh
# uninstall --yes` for a case prepared by run_case_opencode under `env -i`,
# setting UNINSTALL_EXIT and UNINSTALL_OUTPUT.
invoke_uninstall() {
    local name="$1"
    shift
    local output="${WORK}/${name}/uninstall-output"
    set +e
    env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/${name}/claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/${name}/claude-installed" \
        "$@" \
        bash "${ROOT}/install.sh" uninstall --yes >"${output}" 2>&1
    # shellcheck disable=SC2034 # read by the sourcing suite
    UNINSTALL_EXIT=$?
    set -e
    UNINSTALL_OUTPUT="${output}"
}

# assert_allow_all_hint <config-path> — the last uninstall printed exactly one
# legacy allow-all hint line naming <config-path> with the manual remediation.
assert_allow_all_hint() {
    local config="$1" hint_lines rc=0
    assert_contains "${UNINSTALL_OUTPUT}" "older cenci versions may have added"
    assert_contains "${UNINSTALL_OUTPUT}" "if you did not set these yourself"
    assert_contains "${UNINSTALL_OUTPUT}" "${config}"
    assert_contains "${UNINSTALL_OUTPUT}" "jq 'del(.permission, .autoupdate)'"
    assert_allow_all_line "${UNINSTALL_OUTPUT}" "${config}"
    hint_lines="$(grep -cF -- "older cenci versions may have added" "${UNINSTALL_OUTPUT}")" || rc=$?
    if [ "${rc}" -gt 1 ]; then
        echo "FAIL: grep errored (rc ${rc}) counting hint lines in ${UNINSTALL_OUTPUT}" >&2
        exit 1
    fi
    [ "${rc}" -eq 1 ] && hint_lines=0
    if ! [[ "${hint_lines}" =~ ^[0-9]+$ ]]; then
        echo "FAIL: non-numeric hint line count '${hint_lines}' in ${UNINSTALL_OUTPUT}" >&2
        exit 1
    fi
    if [ "${hint_lines}" -ne 1 ]; then
        echo "FAIL: expected exactly one allow-all hint line in ${UNINSTALL_OUTPUT}, got ${hint_lines}" >&2
        sed -n '1,240p' "${UNINSTALL_OUTPUT}" >&2
        exit 1
    fi
}

# references_container_seeder <file> — true when a CODE line of <file> mentions
# the container-only seeding helper (seed_opencode_config or the basename
# opencode-config.sh, which also catches relative sources such as
# "${SCRIPT_DIR}/lib/opencode-config.sh"). Full-line `#` comments are skipped so the
# pause-stub comment may name the helper it forbids; a trailing comment after
# code still counts. grep rc 1 means "no match"; rc >= 2 is an error and fails
# the suite instead of reading as "clean" (flow/docs/shell-scripting-gotchas.md).
references_container_seeder() {
    local file="$1" hits="" code="" rc=0
    hits="$(grep -nF -e seed_opencode_config -e opencode-config.sh -- "${file}")" || rc=$?
    if [ "${rc}" -gt 1 ]; then
        echo "FAIL: grep errored (rc ${rc}) scanning ${file}" >&2
        exit 1
    fi
    [ "${rc}" -eq 0 ] || return 1
    rc=0
    code="$(printf '%s\n' "${hits}" | grep -vE '^[0-9]+:[[:space:]]*#')" || rc=$?
    if [ "${rc}" -gt 1 ]; then
        echo "FAIL: grep errored (rc ${rc}) filtering comment lines of ${file}" >&2
        exit 1
    fi
    [ -n "${code}" ]
}

# assert_detects_seeder_reference <file> — the contract detector must flag
# <file> (an injected copy of install.sh); a silent miss would make the
# contract case vacuous.
assert_detects_seeder_reference() {
    if ! references_container_seeder "$1"; then
        echo "FAIL: references_container_seeder did not flag the injected reference in $1" >&2
        exit 1
    fi
}

assert_contains() {
    local file="$1" needle="$2"
    if ! grep -Fq -- "${needle}" "${file}"; then
        echo "FAIL: expected '${needle}' in ${file}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
}

assert_not_contains() {
    local file="$1" needle="$2"
    if grep -Fq -- "${needle}" "${file}"; then
        echo "FAIL: did not expect '${needle}' in ${file}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
}

# assert_before <file> <first> <second> — asserts <first>'s earliest matching
# line number is strictly less than <second>'s in <file>, proving call
# ordering (e.g. the Q4 remove+re-add contract: `marketplace remove` must be
# recorded before the ref-carrying `marketplace add`, #625).
assert_before() {
    local file="$1" first="$2" second="$3" line1 line2
    # `|| true` on each assignment: under `set -e` + `pipefail`, grep finding
    # no match makes the whole pipeline (and thus this plain assignment)
    # exit nonzero, which would abort the script here — before the explicit
    # "expected both ... in file" diagnostic below ever runs. Suppress that
    # so a genuinely missing needle is reported with a clear message instead
    # of a silent, unexplained script exit.
    line1="$(grep -Fn -- "${first}" "${file}" | head -n1 | cut -d: -f1)" || true
    line2="$(grep -Fn -- "${second}" "${file}" | head -n1 | cut -d: -f1)" || true
    if [ -z "${line1}" ] || [ -z "${line2}" ]; then
        echo "FAIL: expected both '${first}' and '${second}' in ${file}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
    if [ "${line1}" -ge "${line2}" ]; then
        echo "FAIL: expected '${first}' before '${second}' in ${file} (got lines ${line1} and ${line2})" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
}

# collect_lines_with_both <file> <first> <second> — sets BOTH_HITS to the lines
# of <file> containing both fixed strings. grep exit 1 (no match) is an empty
# result; exit >=2 (missing/unreadable file, bad usage) fails loudly instead of
# reading as "no match".
collect_lines_with_both() {
    local file="$1" first="$2" second="$3" first_hits rc
    first_hits="$(grep -F -- "${first}" "${file}")" && rc=0 || rc=$?
    if [[ "${rc}" -ge 2 ]]; then
        echo "FAIL: grep could not read ${file} (exit ${rc})" >&2
        exit 1
    fi
    BOTH_HITS=""
    if [[ -n "${first_hits}" ]]; then
        BOTH_HITS="$(printf '%s\n' "${first_hits}" | grep -F -- "${second}")" && rc=0 || rc=$?
        if [[ "${rc}" -ge 2 ]]; then
            echo "FAIL: grep failed filtering ${file} (exit ${rc})" >&2
            exit 1
        fi
    fi
}

# assert_line_with_both <file> <first> <second> — asserts at least one single
# line of <file> contains both fixed strings (so a hint is proven to sit on the
# same warning line as its anchor, not merely somewhere in the output). The
# match is captured instead of piped into `grep -q`, which could SIGPIPE the
# first grep and read as "no match" under pipefail.
assert_line_with_both() {
    local file="$1" first="$2" second="$3" hits
    collect_lines_with_both "${file}" "${first}" "${second}"
    hits="${BOTH_HITS}"
    if [[ -z "${hits}" ]]; then
        echo "FAIL: expected one line in ${file} containing both '${first}' and '${second}'" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
}

# assert_no_line_with_both <file> <first> <second> — the negative twin of
# assert_line_with_both: no single line may contain both fixed strings.
assert_no_line_with_both() {
    local file="$1" first="$2" second="$3" hits
    collect_lines_with_both "${file}" "${first}" "${second}"
    hits="${BOTH_HITS}"
    if [[ -n "${hits}" ]]; then
        echo "FAIL: did not expect a line in ${file} containing both '${first}' and '${second}':" >&2
        printf '%s\n' "${hits}" >&2
        exit 1
    fi
}

# assert_line_count <file> <needle> <count> — asserts exactly <count> lines of
# <file> contain the fixed string <needle>.
assert_line_count() {
    local file="$1" needle="$2" want="$3" got rc
    got="$(grep -Fc -- "${needle}" "${file}")" && rc=0 || rc=$?
    if [[ "${rc}" -ge 2 ]]; then
        echo "FAIL: grep could not read ${file} (exit ${rc})" >&2
        exit 1
    fi
    if [[ "${got}" -ne "${want}" ]]; then
        echo "FAIL: expected ${want} line(s) containing '${needle}' in ${file}, found ${got}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
}

# step_section <file> <title> <dest> — writes the installer output between the
# `==> <title>…` step heading and the next step heading to <dest> (heading
# included in neither), so an assertion can be pinned to ONE phase of the run
# (e.g. the preflight `Checking your system`, or `Setting up cenci`, where the
# post-setup hook-health check prints). Fails loudly when the heading is absent.
step_section() {
    local file="$1" title="$2" dest="$3"
    if ! grep -Fq -- "==> ${title}" "${file}"; then
        echo "FAIL: no '==> ${title}' step heading in ${file}" >&2
        sed -n '1,240p' "${file}" >&2
        exit 1
    fi
    awk -v t="==> ${title}" 'index($0, t) == 1 { f = 1; next } f && /^==> / { exit } f' "${file}" >"${dest}"
}

assert_cenci_installer_utility() {
    local output="${CASE_HOME}/cenci-installer-output"
    [[ -L "${CASE_HOME}/.local/bin/cenci-installer" ]]
    HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
        CLAUDE_MARKETPLACE_FILE="${WORK}/wrapper-claude-marketplace" \
        CLAUDE_INSTALLED_FILE="${WORK}/wrapper-claude-installed" \
        CODEX_MARKETPLACE_FILE="${WORK}/wrapper-codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/wrapper-codex-installed" \
        "${CASE_HOME}/.local/bin/cenci-installer" doctor >"${output}"
    assert_contains "${output}" "cenci installer"
}
