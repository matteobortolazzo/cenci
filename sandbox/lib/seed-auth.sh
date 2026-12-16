#!/bin/bash
# seed_credential — seed-once copy of a staged host credential (#259).
#
# Claude Code and Codex OAuth use refresh-token rotation: every refresh issues
# a new refresh token and invalidates the old one. The moment a container
# refreshes a credential seeded from the host, the host copy and the volume
# copy become independent token chains — re-copying the (now dead) host file
# over the volume's live chain on a later start logs the sandbox out for no
# reason. So a credential is seeded only when the volume has none yet;
# CENCI_SANDBOX_RESEED_CREDS=1 (cenci open --reseed-creds) forces a re-copy for
# recovery, e.g. after revoking all sessions.
#
# The GitHub CLI (hosts.yml) has no refresh cycle, so its copies never fork
# into independent chains and this seed-once caution doesn't apply — it keeps
# the unconditional copy so host re-auths propagate, but only when the host
# file actually carries the token; see seed_gh_hosts below.

# seed_credential <staged-src> <dest>
seed_credential() {
    local staged="$1" dest="$2"
    [[ -f "${staged}" ]] || return 0
    if [[ ! -f "${dest}" || "${CENCI_SANDBOX_RESEED_CREDS:-0}" == "1" ]]; then
        if [[ -L "${dest}" ]]; then
            rm -f "${dest}"
        fi
        mkdir -p "$(dirname "${dest}")"
        cp "${staged}" "${dest}"
        chmod 600 "${dest}"
    fi
    return 0
}

# seed_gh_hosts — token-aware seeding of the GitHub CLI's hosts.yml.
#
# gh has no refresh cycle, so its copies never fork into the independent token
# chains #259 guards against, and the host copy stays canonical: an
# unconditional copy propagates host re-auths. Note this is *not* the same as
# the token being stable — GitHub issues one OAuth token per user per app, so a
# fresh `gh auth login` anywhere invalidates every other copy. Overwriting the
# container copy from a token-carrying host file is the recovery path for that,
# not a hazard. What the copy does require is that the host file actually
# carries the token. Under gh's default secure storage the token
# lives in the host OS keyring and hosts.yml lists the account with no
# `oauth_token:` at all — and the container can't reach a host keyring (there
# is no secret-service provider in the image, and a session bus alone doesn't
# supply one).
#
# Copying such a token-less file in is strictly worse than copying nothing:
# gh's multi-account config migration finds an account whose token it cannot
# resolve and aborts, so *every* gh invocation fails — including `gh --version`,
# and including runs with GH_TOKEN set, because the migration happens on config
# load, before auth resolution. With no hosts.yml at all, gh works normally and
# honours GH_TOKEN. So a token-less staged file is skipped, never copied, and
# an in-container `gh auth login` result is never clobbered by one.

# _gh_hosts_has_token <file>
_gh_hosts_has_token() {
    [[ -f "$1" ]] || return 1
    grep -Eq '^[[:space:]]*oauth_token:[[:space:]]*[^[:space:]#]' "$1"
}

# seed_gh_hosts <staged-src> <dest>
seed_gh_hosts() {
    local staged="$1" dest="$2"
    [[ -f "${staged}" ]] || return 0

    if _gh_hosts_has_token "${staged}"; then
        if [[ -L "${dest}" ]]; then
            rm -f "${dest}"
        fi
        mkdir -p "$(dirname "${dest}")"
        cp "${staged}" "${dest}"
        chmod 600 "${dest}"
        return 0
    fi

    if _gh_hosts_has_token "${dest}"; then
        echo "warning: the host's ~/.config/gh/hosts.yml carries no oauth_token (host gh stores it in the OS keyring) — keeping this sandbox's own gh login instead of overwriting it" >&2
        return 0
    fi

    echo "warning: gh is unauthenticated in this sandbox. The host's ~/.config/gh/hosts.yml names an account but carries no oauth_token, because host gh keeps it in the OS keyring, which the container cannot reach. Not copying that file in: a token-less hosts.yml makes every gh command fail its config migration, even with GH_TOKEN set. Fix it on the host with 'gh auth login --insecure-storage' and re-open the sandbox, or run 'gh auth login' inside the container — an in-container login now persists in the home volume." >&2
    return 0
}

# seed_azure_creds — seed-once copy of the host's Azure CLI auth state.
#
# Unlike the single-file credentials above, `az` splits its auth state across
# several files under ~/.azure that only make sense together: azureProfile.json
# names the signed-in identity and its subscriptions, msal_token_cache.json
# holds the tokens for that identity, and service_principal_entries.json holds
# service-principal secrets. Seeding them per-file would let a container-side
# `az login` end up with the host's profile and its own token cache (or the
# reverse) — two identity chains spliced into one broken login. So the set is
# seeded atomically: only when the destination has NO azure credential at all.
#
# MSAL refresh tokens rotate like the OAuth chains in seed_credential above, so
# the same #259 seed-once contract applies — a container that has refreshed its
# tokens is never overwritten by the (now diverged) host copy, and
# CENCI_SANDBOX_RESEED_CREDS=1 forces a re-copy for recovery.
#
# Only auth state crosses the boundary. ~/.azure also holds telemetry, command
# caches and logs that can run to hundreds of megabytes; none of it is copied.
AZURE_CRED_FILES=(
    azureProfile.json
    msal_token_cache.json
    service_principal_entries.json
)

# _azure_dest_has_creds <dest-dir>
_azure_dest_has_creds() {
    local dest_dir="$1" name
    for name in "${AZURE_CRED_FILES[@]}"; do
        [[ -f "${dest_dir}/${name}" ]] && return 0
    done
    return 1
}

# The marker records that this volume holds Azure copies seeded from the host.
# The launcher reads it (watch/internal/sandbox/launcher/azure.go,
# azureSeededMarkerPath) to warn, once a host grant is withdrawn, that those
# copies were kept. Its content is a fixed non-empty token: the launcher reads
# empty content as absent, and never prints what it reads (the container can
# write it). Cenci never deletes seeded copies on withdrawal; the marker is
# cleared only when no auth file remains (e.g. after the user removed them).
AZURE_SEEDED_MARKER_NAME=".cenci-host-seeded"
AZURE_SEEDED_MARKER_TOKEN="cenci-host-seeded-v1"

# _azure_write_marker <dest-dir> — mode 600, never following a symlink. A
# failure (including a failed final chmod) fails closed and leaves any existing
# marker as it was: the new content is written aside, then renamed into place.
_azure_write_marker() {
    local marker="$1/${AZURE_SEEDED_MARKER_NAME}" tmp="$1/.${AZURE_SEEDED_MARKER_NAME}.cenci-tmp"
    [[ -d "${marker}" ]] && return 1
    rm -f "${tmp}" || return 1
    if ! (umask 077 && printf '%s\n' "${AZURE_SEEDED_MARKER_TOKEN}" > "${tmp}") || ! chmod 600 "${tmp}"; then
        rm -f "${tmp}"
        return 1
    fi
    if [[ -L "${marker}" ]] && ! rm -f "${marker}"; then
        rm -f "${tmp}"
        return 1
    fi
    mv -f "${tmp}" "${marker}" || { rm -f "${tmp}"; return 1; }
}

# _azure_tmp_path <dest-dir> <name> — where a staged file is copied before it
# replaces its final name.
_azure_tmp_path() {
    printf '%s/.%s.cenci-tmp' "$1" "$2"
}

# _azure_remove_temps <dest-dir> — removes the temporary copies, by exact name.
_azure_remove_temps() {
    local dest_dir="$1" name
    [[ -n "${dest_dir}" ]] || return 0
    for name in "${AZURE_CRED_FILES[@]}"; do
        rm -f "$(_azure_tmp_path "${dest_dir}" "${name}")"
    done
}

# seed_azure_creds <staged-dir> <dest-dir>
#
# With a staged directory the host's auth files are seeded as one all-or-nothing
# set (see above):
#   1. every staged name's destination is checked first — a directory (or any
#      other non-file entry) there rejects the seed before anything changes;
#   2. each staged file is copied to a temporary name inside <dest-dir>;
#   3. only when every copy succeeded is the marker written, FIRST, so seeded
#      copies always imply a marker;
#   4. then each temporary copy is renamed over its final name.
# Any failure up to step 3 removes the temporary copies and changes nothing: no
# final file, no marker, no deletion. Under CENCI_SANDBOX_RESEED_CREDS=1 the
# volume must then hold exactly the host's set, so the container-side auth files
# the host did not stage are removed — by exact name, one logged line each, and
# only after every rename succeeded.
#
# With no staged directory (grant withdrawn, or none ever given) no auth file
# is ever touched or deleted, not even under a reseed; only the marker is
# dropped, and only when none of the auth files remain.
seed_azure_creds() {
    local staged_dir="$1" dest_dir="$2" name tmp final
    local -a seed_names=()

    if [[ ! -d "${staged_dir}" ]]; then
        if [[ -n "${dest_dir}" ]] && ! _azure_dest_has_creds "${dest_dir}"; then
            rm -f "${dest_dir}/${AZURE_SEEDED_MARKER_NAME}"
        fi
        return 0
    fi

    if _azure_dest_has_creds "${dest_dir}" && [[ "${CENCI_SANDBOX_RESEED_CREDS:-0}" != "1" ]]; then
        return 0
    fi

    for name in "${AZURE_CRED_FILES[@]}"; do
        [[ -f "${staged_dir}/${name}" ]] && seed_names+=("${name}")
    done

    # A staged directory holding none of the auth files is not a seed.
    if [[ "${#seed_names[@]}" -eq 0 ]]; then
        return 0
    fi

    # Pre-flight, before anything is mutated: a destination that exists but is
    # not a file (or a symlink to one) can never be replaced by a copy.
    for name in "${seed_names[@]}"; do
        if [[ -e "${dest_dir}/${name}" && ! -f "${dest_dir}/${name}" ]]; then
            echo "warning: could not seed ${name} into ${dest_dir} — ${dest_dir}/${name} is not a regular file; nothing was changed" >&2
            return 0
        fi
    done

    if ! mkdir -p "${dest_dir}" || ! chmod 700 "${dest_dir}"; then
        echo "warning: could not prepare ${dest_dir} for the Azure login; nothing was changed" >&2
        return 0
    fi

    for name in "${seed_names[@]}"; do
        tmp="$(_azure_tmp_path "${dest_dir}" "${name}")"
        if ! rm -f "${tmp}" \
            || ! (umask 077 && cp "${staged_dir}/${name}" "${tmp}") \
            || ! chmod 600 "${tmp}"; then
            echo "warning: could not seed ${name} into ${dest_dir} — nothing was changed" >&2
            _azure_remove_temps "${dest_dir}"
            return 0
        fi
    done

    if ! _azure_write_marker "${dest_dir}"; then
        echo "warning: could not record the host-seeded marker in ${dest_dir} — nothing was changed" >&2
        _azure_remove_temps "${dest_dir}"
        return 0
    fi

    for name in "${seed_names[@]}"; do
        tmp="$(_azure_tmp_path "${dest_dir}" "${name}")"
        final="${dest_dir}/${name}"
        if [[ -L "${final}" ]] && ! rm -f "${final}"; then
            echo "warning: could not replace ${final} — the Azure login may hold a partial seed; reseed was not run" >&2
            _azure_remove_temps "${dest_dir}"
            return 0
        fi
        if ! mv -f "${tmp}" "${final}"; then
            echo "warning: could not seed ${name} into ${dest_dir} — the Azure login may hold a partial seed; reseed was not run" >&2
            _azure_remove_temps "${dest_dir}"
            return 0
        fi
    done

    if [[ "${CENCI_SANDBOX_RESEED_CREDS:-0}" == "1" && -n "${dest_dir}" ]]; then
        for name in "${AZURE_CRED_FILES[@]}"; do
            [[ -f "${staged_dir}/${name}" ]] && continue
            [[ -e "${dest_dir}/${name}" || -L "${dest_dir}/${name}" ]] || continue
            if rm -f "${dest_dir}/${name}"; then
                echo "removed container-side ${name}: the host did not stage it (reseed)" >&2
            else
                echo "warning: could not remove container-side ${name} during the reseed" >&2
            fi
        done
    fi
    return 0
}
