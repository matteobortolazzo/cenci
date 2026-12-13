#!/bin/bash
# Shared settings migration + plugin provisioning/update helpers for the
# sandbox home volume.
#
# Sourced by entrypoint.sh (in the container), by `cenci sandbox
# update-plugins` (via the copy baked at /usr/local/bin/lib/), and by the
# test harnesses (sandbox/tests/settings-merge.test.sh,
# sandbox/tests/heal-plugins.test.sh) on the host, so this logic lives in
# exactly one place.
#
# What the migration does, in one idempotent pass:
#   * seeds the container-only bypass-mode keys (see entrypoint.sh for why
#     these are safe only inside the container),
#   * enables the cenci-watch/cenci plugins named by CENCI_SANDBOX_PLUGINS
#     (default both) from the cenci marketplace so coding-agent sessions are
#     visible on the host status bar, and disables the ones it excludes,
#   * removes the stale pre-rename muxwatch/ccflow plugins and the old
#     claude-tools marketplace, which would otherwise 404 on bootstrap and
#     shadow the renamed plugins,
#   * seeds the ccline status line and the default UI preferences (fullscreen
#     TUI, clear-context-on-plan-accept) when the volume has none of its own.

# Container-only bypass settings. The container boundary is what makes bypass
# mode safe — these must never reach the host ~/.claude/settings.json.
BYPASS_SETTINGS='{"skipDangerousModePermissionPrompt":true,"permissions":{"defaultMode":"bypassPermissions"}}'

# The cenci marketplace the sandbox plugins come from. Seeded by migrate_settings
# only when CENCI_SANDBOX_PLUGINS names at least one plugin. Which plugins are
# enabled is decided from that list, not from this constant.
MARKETPLACE_SETTINGS='{"extraKnownMarketplaces":{"cenci":{"source":{"source":"github","repo":"matteobortolazzo/cenci"}}}}'

# Status line rendered by the CCometixLine binary baked into the base image
# (Dockerfile.base). Seeded only when the volume has no statusLine of its own:
# unlike the bypass keys there is no safety reason to force it, so a user
# customization in the home volume wins.
STATUSLINE_SETTINGS='{"statusLine":{"type":"command","command":"/usr/local/bin/ccline","padding":0}}'

# Default UI preferences for a fresh sandbox session: the flicker-free
# fullscreen renderer, and offering to clear context from the plan-approval
# dialog. Seeded key-by-key only when the volume has none of its own — same
# non-forcing rationale as STATUSLINE_SETTINGS above.
UI_PREFERENCE_SETTINGS='{"tui":"fullscreen","showClearContextOnPlanAccept":true}'

# migrate_settings: read a settings.json object from stdin, write the merged +
# migrated object to stdout. Reads `{}` when given an empty/whitespace input so
# fresh and invalid volumes get seeded too. Idempotent: running it on its own
# output is a no-op.
#
# Which cenci plugins are enabled comes from the environment:
# ${CENCI_SANDBOX_PLUGINS-cenci cenci-watch} — unset (a container created before
# the launcher set it) keeps today's pair, a set list names exactly the plugins
# to enable, and an explicitly empty list enables none. Within the closed set
# {cenci, cenci-watch} a listed plugin is force-enabled and an excluded one has
# its enabledPlugins entry deleted, because this runs on every boot against a
# persistent home volume: a narrowed list must disable what an earlier boot
# enabled. Every other enabledPlugins key is left alone. The deletions (these
# and the stale claude-tools ones) apply only to an object-typed
# enabledPlugins/extraKnownMarketplaces; a non-object value (string, array) has
# nothing to delete, so it is left as it is and the migration still succeeds —
# a failed jq would leave settings.json untouched and skip the bypass seed. A
# list that merges into a key (any token for the marketplace, a known plugin
# for enabledPlugins) still replaces such a value with an object, as the old
# unconditional merge did; an empty or whitespace-only list merges nothing. The
# cenci marketplace is seeded only for a non-empty list; an already-registered
# one is never removed. Installed plugin files are never touched here. The merge order
# (marketplace before enabledPlugins, cenci-watch before cenci) is the
# pre-list order on purpose: an unset variable must reproduce the old output
# byte for byte, so an unchanged sandbox rewrites no settings.json bytes.
migrate_settings() {
    jq --argjson bypass "${BYPASS_SETTINGS}" --argjson marketplace "${MARKETPLACE_SETTINGS}" --arg list "${CENCI_SANDBOX_PLUGINS-cenci cenci-watch}" --argjson statusline "${STATUSLINE_SETTINGS}" --argjson uiprefs "${UI_PREFERENCE_SETTINGS}" '
        def drop($key; $names): if (.[$key] | type) == "object" then del(.[$key][$names[]]) else . end;
        ([$list | splits("\\s+") | select(length > 0)]) as $wanted
        | (["cenci-watch", "cenci"] | map(select(. as $p | $wanted | index($p) != null))) as $enable
        | (. * $bypass
            * (if ($wanted | length) > 0 then $marketplace else {} end)
            * (if ($enable | length) > 0 then {enabledPlugins: ($enable | map({(. + "@cenci"): true}) | add)} else {} end))
        | reduce ("cenci-watch", "cenci") as $p (.;
            if ($enable | index($p)) == null then drop("enabledPlugins"; [$p + "@cenci"]) else . end)
        | drop("enabledPlugins"; ["muxwatch@claude-tools", "ccflow@claude-tools"])
        | drop("extraKnownMarketplaces"; ["claude-tools"])
        | if has("statusLine") then . else . + $statusline end
        | reduce ($uiprefs | to_entries[]) as $pref (.; if has($pref.key) then . else . + {($pref.key): $pref.value} end)
    '
}

# Onboarding state lives in /home/dev/.claude.json (NOT settings.json). Marking
# it complete skips Claude Code's first-run wizard — theme picker, terminal
# "anti-flicker" setup, and the account/login step — on a fresh home volume.
# Login itself still works via the host credentials the entrypoint injects.
ONBOARDING_SETTINGS='{"hasCompletedOnboarding":true}'

# seed_onboarding: read a .claude.json object from stdin, write it back with the
# onboarding flag set. Deep-merges so oauthAccount, project trust, and history
# are preserved. Idempotent. The caller must only pipe VALID JSON through this:
# .claude.json holds unrecoverable state, so a corrupt file is left untouched
# rather than clobbered.
seed_onboarding() {
    jq --argjson onboarding "${ONBOARDING_SETTINGS}" '. * $onboarding'
}

# heal_plugin_installs <plugins-dir>: repair <plugins-dir>/installed_plugins.json
# so Claude Code reinstalls plugins whose cache is gone. An interrupted
# auto-install writes the metadata before populating the cache directory it
# points at; Claude Code then trusts the metadata, skips reinstall, and every
# skill of that plugin is "Unknown command" until the entry is removed.
#
# .plugins maps each plugin key to an ARRAY of install records: drop records
# whose installPath is missing on disk, then drop keys left with no records.
# jq cannot stat, so the paths are checked in bash and fed back in via --args.
# An invalid file is deleted outright — unlike .claude.json it holds no
# unrecoverable state, Claude Code just regenerates it. Atomic write,
# idempotent.
heal_plugin_installs() {
    local plugins_file="$1/installed_plugins.json"
    [[ -f "${plugins_file}" ]] || return 0

    if ! jq -e . "${plugins_file}" >/dev/null 2>&1; then
        rm -f "${plugins_file}"
        return 0
    fi

    local path missing=()
    while IFS= read -r path; do
        [[ -e "${path}" ]] || missing+=("${path}")
    done < <(jq -r '(.plugins // {})[][]?.installPath // empty' "${plugins_file}")
    [[ "${#missing[@]}" -eq 0 ]] && return 0

    if jq '
        .plugins |= (
            (. // {})
            | map_values([ .[] | select(.installPath as $p | ($ARGS.positional | index($p)) | not) ])
            | with_entries(select(.value | length > 0))
        )
    ' "${plugins_file}" --args "${missing[@]}" > "${plugins_file}.tmp"; then
        mv "${plugins_file}.tmp" "${plugins_file}"
    else
        rm -f "${plugins_file}.tmp"
    fi
}

# provision_plugins <plugins-dir> <marketplace-name> <marketplace-repo> <plugin>...
#
# Claude Code 2.1.207's settings-driven auto-install (enabledPlugins +
# extraKnownMarketplaces in settings.json) is broken: at session startup it
# writes installed_plugins.json with correct versions and installPaths but
# never populates plugins/cache/ — deterministic, reproduced on a bare
# `claude -p "hi"` with no login. heal_plugin_installs alone can't fix this:
# it drops the resulting broken records, but the next session just rewrites
# them broken again, looping forever with no cache ever materializing.
#
# The official CLI path works and is idempotent: `claude plugin marketplace
# add <repo>` clones+registers (or no-ops if already on disk), and
# `claude plugin install <plugin>@<marketplace>` populates the cache and
# writes correct metadata — even when metadata already claims the plugin is
# installed. So provision_plugins stops trusting the settings-driven path
# and calls the CLI directly. The install is always `--scope user`, because
# user is the only scope that applies to every project path — /workspace and
# every worktree under it — while a local/project record loads only for its
# own projectPath. A plugin therefore counts as installed only when a
# user-scope record exists; a volume holding just a local record still gets the
# user-scope install. Never blocks container start: a missing
# `claude` binary (Codex-agent containers mount none) or an offline/failed
# CLI call just warns to stderr and returns 0.
provision_plugins() {
    local plugins_dir="$1" marketplace_name="$2" marketplace_repo="$3"
    local agent_cli="${CENCI_AGENT_CLI:-claude}"
    shift 3

    # No plugins requested (an explicitly empty CENCI_SANDBOX_PLUGINS): do
    # nothing at all — not even register the marketplace.
    [[ $# -gt 0 ]] || return 0

    if ! command -v "${agent_cli}" >/dev/null 2>&1; then
        echo "warning: agent CLI '${agent_cli}' not found; skipping plugin provisioning this session" >&2
        return 0
    fi

    if [[ ! -d "${plugins_dir}/marketplaces/${marketplace_name}" ]]; then
        if ! "${agent_cli}" plugin marketplace add "${marketplace_repo}" >/dev/null 2>&1; then
            echo "warning: failed to add marketplace ${marketplace_repo}; plugins may be unavailable this session" >&2
        fi
    fi

    local meta="${plugins_dir}/installed_plugins.json"
    local plugin key
    for plugin in "$@"; do
        key="${plugin}@${marketplace_name}"
        # Only a user-scope record counts as installed: a project/local record
        # applies to one project path, so a volume holding only that still
        # needs the user-scope install every other path loads.
        if [[ -f "${meta}" ]] && jq -e --arg key "${key}" '[(.plugins // {})[$key] // [] | arrays | .[] | objects | select((.scope // "user") == "user")] | length > 0' "${meta}" >/dev/null 2>&1; then
            continue
        fi
        if ! "${agent_cli}" plugin install "${key}" --scope user >/dev/null 2>&1; then
            echo "warning: failed to install plugin ${key}; it may be unavailable this session" >&2
        fi
    done

    return 0
}

# update_plugins <plugins-dir> <marketplace-name> <ttl-minutes> <plugin>...
#
# provision_plugins only installs what's missing — it never version-checks, so
# an existing home volume would keep stale plugins forever while the
# marketplace auto-bumps on every push to main. This refreshes the marketplace
# clone (`claude plugin marketplace update`, the only network step), then
# checks every install record of each plugin on its own against the refreshed
# clone's marketplace.json. Each stale user/project/local target gets exactly
# one `claude plugin update <key> --scope <scope>`; a record already at the
# marketplace version gets none — so a current volume costs exactly one git
# pull, and nothing else.
#
# Scope matters: without --scope the CLI updates only the most specific record
# for the current project, leaving a stale record in another scope (typically
# user, which every worktree loads) untouched. A local/project update runs from
# inside the record's projectPath, in a subshell so the caller's directory is
# unchanged; an unusable projectPath (empty, absent, relative, missing) warns
# and is skipped. managed records are never touched, and an unrecognized scope
# (including an empty or non-word one, shown as `invalid`) warns and is skipped.
# A record with no scope counts as user. An installed_plugins.json whose shape
# can't be read warns per plugin and moves on.
#
# The whole pass is TTL-gated on a stamp file so rapid stop/start cycles stay
# quiet: <ttl-minutes> 0 forces it (the manual `cenci sandbox update-plugins`
# path). The stamp is touched even when the refresh fails, so an offline boot
# doesn't retry on every restart within the window. Same guarantee as
# provisioning: failures warn to stderr and never block container start.
update_plugins() {
    local plugins_dir="$1" marketplace_name="$2" ttl_minutes="$3"
    local agent_cli="${CENCI_AGENT_CLI:-claude}"
    shift 3

    # No plugins requested: skip the marketplace refresh and the stamp too.
    [[ $# -gt 0 ]] || return 0

    if ! command -v "${agent_cli}" >/dev/null 2>&1; then
        echo "warning: agent CLI '${agent_cli}' not found; skipping plugin update this session" >&2
        return 0
    fi

    local stamp="${plugins_dir}/.cenci-sand-update-stamp"
    if [[ "${ttl_minutes}" -gt 0 && -f "${stamp}" ]] \
        && [[ -n "$(find "${stamp}" -mmin "-${ttl_minutes}" 2>/dev/null)" ]]; then
        return 0
    fi

    if ! "${agent_cli}" plugin marketplace update "${marketplace_name}" >/dev/null 2>&1; then
        echo "warning: failed to refresh marketplace ${marketplace_name}; plugins may be stale this session" >&2
    fi
    touch "${stamp}"

    local manifest="${plugins_dir}/marketplaces/${marketplace_name}/.claude-plugin/marketplace.json"
    local meta="${plugins_dir}/installed_plugins.json"
    jq -e . "${manifest}" >/dev/null 2>&1 || return 0
    jq -e . "${meta}" >/dev/null 2>&1 || return 0

    local plugin key desired stale scope project_path
    for plugin in "$@"; do
        key="${plugin}@${marketplace_name}"
        desired="$(jq -r --arg name "${plugin}" '[.plugins[]? | select(.name == $name) | .version][0] // empty' "${manifest}")"
        [[ -n "${desired}" ]] || continue
        # Distinct stale (scope, projectPath) targets, \x1f-separated so an
        # empty projectPath survives `read`. Computed in full before any CLI
        # call, which rewrites the file. Not installed at all → no output →
        # provision_plugins' job, not ours. The scope comes from an
        # agent-writable file and is echoed in a warning that reaches the host
        # terminal, so anything but a short lowercase word (an empty string, an
        # escape sequence, a newline) becomes the literal `invalid`.
        if ! stale="$(jq -r --arg key "${key}" --arg v "${desired}" '
            [ (.plugins // {})[$key] // [] | arrays | .[] | objects
              | select(.version != $v)
              | ((.scope // "user") | tostring | if test("\\A[a-z]{1,16}\\z") then . else "invalid" end) as $s
              | [ $s,
                  (if $s == "user" then ""
                   else ((.projectPath // "") | tostring | if test("[\n\u001f]") then "" else . end)
                   end) ]
            ] | unique | .[] | join("\u001f")
        ' "${meta}" 2>/dev/null)"; then
            echo "warning: could not read install records for ${key}; it may be stale this session" >&2
            continue
        fi
        [[ -n "${stale}" ]] || continue
        while IFS=$'\x1f' read -r scope project_path; do
            # The jq above never yields an empty scope, so this only skips a
            # genuinely blank here-string line, never a stale record.
            [[ -n "${scope}" ]] || continue
            case "${scope}" in
                user)
                    "${agent_cli}" plugin update "${key}" --scope user </dev/null >/dev/null 2>&1 || {
                        echo "warning: failed to update plugin ${key} at scope ${scope}; it may be stale this session" >&2
                    }
                    ;;
                local | project)
                    if [[ "${project_path}" != /* || ! -d "${project_path}" ]]; then
                        echo "warning: skipping plugin ${key} at scope ${scope}: projectPath is not an existing directory; that record stays stale this session" >&2
                        continue
                    fi
                    ( cd -- "${project_path}" && "${agent_cli}" plugin update "${key}" --scope "${scope}" ) </dev/null >/dev/null 2>&1 || {
                        echo "warning: failed to update plugin ${key} at scope ${scope}; it may be stale this session" >&2
                    }
                    ;;
                managed) ;;
                *)
                    echo "warning: skipping plugin ${key}: unrecognized install scope '${scope}'; that record stays stale this session" >&2
                    ;;
            esac
        done <<< "${stale}"
    done

    return 0
}

# provision_codex_plugins <codex-dir> <marketplace-name> <marketplace-repo> <plugin>...
#
# Codex keeps its own marketplace registry and plugin cache under ~/.codex;
# Claude's installed_plugins.json and cache are not shared with it. Register the
# marketplace and install only missing plugins through the native Codex CLI.
# Every failure is deliberately non-fatal so an offline marketplace cannot
# prevent the sandbox from starting.
provision_codex_plugins() {
    local codex_dir="$1" marketplace_name="$2" marketplace_repo="$3"
    local agent_cli="${CENCI_AGENT_CLI:-codex}"
    shift 3

    # No plugins requested: do nothing at all, including marketplace registration.
    [[ $# -gt 0 ]] || return 0

    if ! command -v "${agent_cli}" >/dev/null 2>&1; then
        echo "warning: agent CLI '${agent_cli}' not found; skipping Codex plugin provisioning this session" >&2
        return 0
    fi
    mkdir -p "${codex_dir}" || {
        echo "warning: failed to create Codex config directory ${codex_dir}; plugins may be unavailable this session" >&2
        return 0
    }

    local marketplaces=""
    if ! marketplaces="$("${agent_cli}" plugin marketplace list 2>/dev/null)"; then
        echo "warning: failed to list Codex marketplaces; attempting to provision ${marketplace_name}" >&2
    fi
    if ! grep -Eq "^${marketplace_name}[[:space:]]" <<< "${marketplaces}"; then
        if ! "${agent_cli}" plugin marketplace add "${marketplace_repo}" >/dev/null 2>&1; then
            echo "warning: failed to add Codex marketplace ${marketplace_repo}; plugins may be unavailable this session" >&2
        fi
    fi

    local installed=""
    if ! installed="$("${agent_cli}" plugin list 2>/dev/null)"; then
        echo "warning: failed to list Codex plugins; attempting to provision required plugins" >&2
    fi

    local plugin key
    for plugin in "$@"; do
        key="${plugin}@${marketplace_name}"
        if grep -Eq "^${key}[[:space:]]+installed" <<< "${installed}"; then
            continue
        fi
        if ! "${agent_cli}" plugin add "${key}" >/dev/null 2>&1; then
            echo "warning: failed to install Codex plugin ${key}; it may be unavailable this session" >&2
        fi
    done

    return 0
}

# update_codex_plugins <codex-dir> <marketplace-name> <ttl-minutes> <plugin>...
#
# Refresh the Codex marketplace snapshot, then re-add each installed required
# plugin whose installed version no longer matches the refreshed snapshot.
# `codex plugin add` is never a no-op upstream — it re-clones the plugin
# source and rewrites the whole cache dir on every call — so the re-add is
# version-gated: desired from the snapshot manifest under
# <codex-dir>/.tmp/marketplaces/<name>/ (where codex keeps marketplace
# clones), installed from `codex plugin list --json`. When either side is
# unavailable (older codex without --json, missing manifest) fall back to
# re-adding unconditionally — the repair-safe direction.
# A shared 30-minute-style stamp prevents network work on rapid restarts; ttl 0
# forces a refresh. Missing plugins are provisioned by provision_codex_plugins,
# which callers run first for both normal startup and forced updates.
update_codex_plugins() {
    local codex_dir="$1" marketplace_name="$2" ttl_minutes="$3"
    local agent_cli="${CENCI_AGENT_CLI:-codex}"
    shift 3

    # No plugins requested: skip the marketplace refresh and the stamp too.
    [[ $# -gt 0 ]] || return 0

    if ! command -v "${agent_cli}" >/dev/null 2>&1; then
        echo "warning: agent CLI '${agent_cli}' not found; skipping Codex plugin update this session" >&2
        return 0
    fi

    local stamp="${codex_dir}/.cenci-sand-update-stamp"
    if [[ "${ttl_minutes}" -gt 0 && -f "${stamp}" ]] \
        && [[ -n "$(find "${stamp}" -mmin "-${ttl_minutes}" 2>/dev/null)" ]]; then
        return 0
    fi

    if ! "${agent_cli}" plugin marketplace upgrade "${marketplace_name}" >/dev/null 2>&1; then
        echo "warning: failed to refresh Codex marketplace ${marketplace_name}; plugins may be stale this session" >&2
    fi
    if ! touch "${stamp}"; then
        echo "warning: failed to record Codex plugin refresh time; startup will retry next time" >&2
    fi

    local installed=""
    if ! installed="$("${agent_cli}" plugin list 2>/dev/null)"; then
        echo "warning: failed to list Codex plugins after refreshing ${marketplace_name}" >&2
        return 0
    fi

    local manifest="${codex_dir}/.tmp/marketplaces/${marketplace_name}/.claude-plugin/marketplace.json"
    local versions_json=""
    if ! versions_json="$("${agent_cli}" plugin list --json 2>/dev/null)" \
        || ! jq -e . <<< "${versions_json}" >/dev/null 2>&1; then
        versions_json=""
    fi

    local plugin key desired current
    for plugin in "$@"; do
        key="${plugin}@${marketplace_name}"
        grep -Eq "^${key}[[:space:]]+installed" <<< "${installed}" || continue
        if [[ -n "${versions_json}" ]] && jq -e . "${manifest}" >/dev/null 2>&1; then
            desired="$(jq -r --arg name "${plugin}" '[.plugins[]? | select(.name == $name) | .version][0] // empty' "${manifest}")"
            current="$(jq -r --arg id "${key}" '[.installed[]? | select(.pluginId == $id) | .version][0] // empty' <<< "${versions_json}")"
            if [[ -n "${desired}" && -n "${current}" && "${current}" == "${desired}" ]]; then
                continue
            fi
        fi
        if ! "${agent_cli}" plugin add "${key}" >/dev/null 2>&1; then
            echo "warning: failed to refresh Codex plugin ${key}; it may be stale this session" >&2
        fi
    done

    return 0
}

# provision_opencode_plugins <src-dir> <repo-url>
#
# OpenCode has no marketplace CLI like `claude plugin marketplace add` /
# `codex plugin marketplace add`, so the analogous mechanism is a plain `git
# clone` of the cenci monorepo into <src-dir> (the sandbox home volume's
# "cenci-src" directory), giving PLUGIN_ROOT=<src-dir>/flow for
# flow/opencode/install-skills.sh — the merged #489 primitive that symlinks
# the portable skills into ~/.config/opencode/skills/. Clone-once: an
# existing <src-dir> is left alone here (update_opencode_plugins below is the
# refresh path). Every failure is deliberately non-fatal so a missing git or
# an offline clone cannot prevent the sandbox from starting.
provision_opencode_plugins() {
    local src_dir="$1" repo_url="$2"

    if ! command -v git >/dev/null 2>&1; then
        echo "warning: git not found; skipping OpenCode plugin/skill provisioning this session" >&2
        return 0
    fi

    if [[ ! -d "${src_dir}" ]]; then
        if ! git clone "https://github.com/${repo_url}.git" "${src_dir}" >/dev/null 2>&1; then
            echo "warning: failed to clone ${repo_url}; OpenCode plugin/skills may be unavailable this session" >&2
            return 0
        fi
    fi

    local install_skills="${src_dir}/flow/opencode/install-skills.sh"
    if [[ ! -x "${install_skills}" ]]; then
        echo "warning: install-skills.sh not found; skipping OpenCode skill staging this session" >&2
        return 0
    fi
    if ! PLUGIN_ROOT="${src_dir}/flow" "${install_skills}" install >/dev/null 2>&1; then
        echo "warning: failed to install OpenCode skills; they may be unavailable this session" >&2
    fi

    return 0
}

# update_opencode_plugins <src-dir> <repo-url> <ttl-minutes>
#
# Refreshes the cenci-src clone (`git -C <src-dir> pull`) so a long-lived
# home volume doesn't keep a stale flow/skills/ snapshot forever, then
# re-runs install-skills.sh to link any newly-portable skill. TTL-gated on a
# stamp file, same convention as update_plugins/update_codex_plugins: <ttl-
# minutes> 0 forces it (the manual `cenci sandbox update-plugins` path). The
# stamp is touched even when the pull fails, so an offline boot doesn't retry
# on every restart within the window. Every failure warns to stderr and never
# blocks container start.
update_opencode_plugins() {
    local src_dir="$1" repo_url="$2" ttl_minutes="$3"

    if ! command -v git >/dev/null 2>&1; then
        echo "warning: git not found; skipping OpenCode plugin/skill update this session" >&2
        return 0
    fi

    local stamp="${src_dir}/.cenci-sand-update-stamp"
    if [[ "${ttl_minutes}" -gt 0 && -f "${stamp}" ]] \
        && [[ -n "$(find "${stamp}" -mmin "-${ttl_minutes}" 2>/dev/null)" ]]; then
        return 0
    fi

    if [[ ! -d "${src_dir}" ]]; then
        if ! git clone "https://github.com/${repo_url}.git" "${src_dir}" >/dev/null 2>&1; then
            echo "warning: failed to clone ${repo_url}; OpenCode plugin/skills may be stale this session" >&2
        fi
    elif ! git -C "${src_dir}" pull >/dev/null 2>&1; then
        echo "warning: failed to refresh cenci-src clone at ${src_dir}; OpenCode plugin/skills may be stale this session" >&2
    fi
    if ! touch "${stamp}"; then
        echo "warning: failed to record OpenCode plugin refresh time; startup will retry next time" >&2
    fi

    local install_skills="${src_dir}/flow/opencode/install-skills.sh"
    if [[ -x "${install_skills}" ]]; then
        if ! PLUGIN_ROOT="${src_dir}/flow" "${install_skills}" install >/dev/null 2>&1; then
            echo "warning: failed to refresh OpenCode skills; they may be stale this session" >&2
        fi
    else
        echo "warning: install-skills.sh not found; skipping OpenCode skill refresh this session" >&2
    fi

    return 0
}
