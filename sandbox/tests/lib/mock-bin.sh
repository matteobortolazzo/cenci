# shellcheck shell=bash
# Shared PATH fakes for cenci's host-runnable installer suites (the ones that
# run install.sh against a mock PATH + fake HOME). Sourced by the
# sandbox/tests/*.test.sh installer suites. This file defines only functions: no
# `set`, no globals and no fail()/pass(), so sourcing it can neither change a
# suite's error mode nor shadow its own assert helpers. Every writer takes the
# mock bin directory first and chooses its behavior by an explicit mode, so each
# suite keeps the exact fake it used before (sandbox/docs/test-harness.md: a mock
# enforces the real command's contract unless a suite deliberately opts out).
#
#   link_tools <bin> <tools...>             symlink real tools into <bin> (+ find)
#   mock_ps_idle <bin>                      idle `ps` (TEST_CODEX_PS scripts it; live and
#                                           live-renamed list real test processes)
#   mock_docker <bin> [full|no-info|ok]     docker fake
#   mock_curl <bin> <generic|fail-closed|empty>
#   mock_cosign <bin> [verify|ok]           cosign fake

# link_tools <bin> <tools...> — creates <bin> and symlinks each named tool from
# the real PATH into it. Each suite passes the list it needs: the lists really
# differ, and a suite that wants a tool missing (tmux-defaults' sha256sum) just
# leaves it out. `find` is the one exception: install.sh's install/lib trust
# check (load_install_libs) reads permission bits with `find` and fails closed
# without it, so every installer PATH links `find` implicitly and no per-suite
# tool list needs it. A suite that models a host without `find` removes
# <bin>/find after linking.
link_tools() {
    local bin="$1" tool
    shift
    mkdir -p "${bin}"
    for tool in "$@"; do
        ln -s "$(command -v "${tool}")" "${bin}/${tool}"
    done
    if [ ! -e "${bin}/find" ] && [ ! -L "${bin}/find" ]; then
        ln -s "$(command -v find)" "${bin}/find"
    fi
}

# mock_ps_idle <bin> — installs a `ps` fake at <bin>/ps.
mock_ps_idle() {
    local bin="$1"
    mkdir -p "${bin}"
    # Keep the caller's real Codex sessions out of every installer fixture.
    cat >"${bin}/ps" <<'EOF'
#!/usr/bin/env bash
case "$*" in *args*|*command*|*env*) exit 2 ;; esac
case "$*" in
    *ppid=*)
        # The installer's parent-chain walk (`ps -o ppid= -p <pid>`). No parent
        # chain by default (init); TEST_CODEX_ANCESTOR makes that pid the
        # installer's parent, and TEST_CODEX_PPID_FAIL makes the query fail.
        [ -z "${TEST_CODEX_PPID_FAIL:-}" ] || exit 1
        if [ -n "${TEST_CODEX_ANCESTOR:-}" ] && [ "${*: -1}" = "$PPID" ]; then
            printf '%s\n' "${TEST_CODEX_ANCESTOR}"
        else
            printf '1\n'
        fi
        exit 0
        ;;
esac
case "${TEST_CODEX_PS:-idle}" in
    failed) exit 1 ;;
    empty) exit 0 ;;
    malformed) printf '42 invalid S bash\n'; exit 0 ;;
    partial) printf '42 %s S bash\n' "$EUID"; exit 0 ;;
esac
printf '%s %s S bash\n' "$PPID" "$EUID"
case "${TEST_CODEX_PS:-idle}" in
    running) printf '101 %s S codex\n' "$EUID" ;;
    multi)
        printf '201 %s S codex\n' "$EUID"
        printf '202 %s S /opt/Codex App.app/Contents/MacOS/Codex\n' "$EUID"
        printf '203 %s S codex-x86_64-un\n' "$EUID"
        printf '204 %s Z codex\n205 %s S codex-helper\n' "$EUID" "$EUID"
        ;;
    match-then-malformed) printf '206 %s S codex\n207 invalid S bash\n' "$EUID" ;;
    desktop) printf '102 %s R /Applications/Codex App.app/Contents/MacOS/Codex\n' "$EUID" ;;
    truncated) printf '103 %s S codex-x86_64-un\n' "$EUID" ;;
    live|live-renamed)
        # Real processes the test started, one "<pid> <name> [<uid>]" per line in
        # TEST_CODEX_LIVE_FILE. A row shows only while its pid is alive, so a
        # real SIGTERM empties the listing. live-renamed reports every name as
        # bash from the second listing on (a pid reused by another program).
        renamed=0
        if [ "${TEST_CODEX_PS}" = live-renamed ]; then
            if [ -e "${TEST_CODEX_PS_STATE}" ]; then renamed=1; else : >"${TEST_CODEX_PS_STATE}"; fi
        fi
        while read -r live_pid live_name live_uid; do
            kill -0 "${live_pid}" 2>/dev/null || continue
            if [ "${renamed}" -eq 1 ]; then live_name=bash; fi
            printf '%s %s S %s\n' "${live_pid}" "${live_uid:-$EUID}" "${live_name}"
        done <"${TEST_CODEX_LIVE_FILE}"
        ;;
    late) if grep -q '^codex plugin marketplace add ' "$CALLS_FILE"; then printf '104 %s S codex\n' "$EUID"; fi ;;
    later) if grep -q '^codex plugin add cenci@' "$CALLS_FILE"; then printf '105 %s S codex\n' "$EUID"; fi ;;
    idle)
        printf '106 %s S codex\n' "$((EUID + 1))"
        printf '107 %s S codex-helper\n108 %s Z codex\n' "$EUID" "$EUID"
        ;;
esac
EOF
    chmod +x "${bin}/ps"
}

# mock_docker <bin> [full|no-info|ok] — installs a docker fake at <bin>/docker.
#   full (default) — `image inspect` fails (no cenci-sandbox:latest yet, the
#     existing convention). `info --format '{{json .Runtimes}}'` answers with
#     DOCKER_INFO_RUNTIMES when set (tests use this to script sysbox-runc
#     presence/absence for doctor_sysbox — #587, mirroring #585's
#     SysboxRegistered detection), else defaults to a runtimes map with no
#     sysbox-runc entry, so every existing case that never sets the env var
#     exercises the "absent" branch. DOCKER_INFO_FAIL (optional), when set,
#     instead makes `docker info --format ...` itself fail (exit 1, no
#     stdout) — simulating a genuine `docker info` failure (daemon down,
#     permission denied, misconfigured context) distinct from a Docker that's
#     up but genuinely has no sysbox-runc runtime registered. DOCKER_INFO_MALFORMED
#     (optional, #630), when set, instead prints unparsable non-JSON garbage
#     (exit 0) — a third distinct failure mode doctor_sysbox's 4-state parsing
#     must tell apart from both a query failure (DOCKER_INFO_FAIL) and a
#     genuinely absent sysbox-runc registration.
#   no-info — `image inspect` fails; every other call, `info` included, exits 0
#     with no output. For suites that never script sysbox presence.
#   ok — every call exits 0, `image inspect` included.
mock_docker() {
    local bin="$1" mode="${2:-full}"
    mkdir -p "${bin}"
    case "${mode}" in
        full|no-info)
            cat >"${bin}/docker" <<'EOF'
#!/bin/sh
if [ "${1:-}" = image ] && [ "${2:-}" = inspect ]; then exit 1; fi
EOF
            ;;
        ok) ;;
        *)
            echo "mock_docker: unknown mode '${mode}' (expected full, no-info or ok)" >&2
            return 1
            ;;
    esac
    case "${mode}" in
        full)
            cat >>"${bin}/docker" <<'EOF'
if [ "${1:-}" = info ] && [ "${2:-}" = --format ]; then
    if [ -n "${DOCKER_INFO_FAIL:-}" ]; then exit 1; fi
    if [ -n "${DOCKER_INFO_MALFORMED:-}" ]; then
        printf '%s\n' 'not-json-at-all{{{unterminated'
        exit 0
    fi
    runtimes=${DOCKER_INFO_RUNTIMES:-}
    if [ -z "$runtimes" ]; then
        runtimes='{"runc":{"path":"runc"}}'
    fi
    printf '%s\n' "$runtimes"
    exit 0
fi
exit 0
EOF
            ;;
        no-info)
            cat >>"${bin}/docker" <<'EOF'
exit 0
EOF
            ;;
        ok)
            cat >"${bin}/docker" <<'EOF'
#!/bin/sh
exit 0
EOF
            ;;
    esac
    chmod +x "${bin}/docker"
}

# mock_curl <bin> <generic|fail-closed|empty> — installs a curl fake at
# <bin>/curl. The mode is required and names what an unmatched URL does; an
# unknown mode prints a message and returns 1. Every mode shares the same
# logged, URL-routed head: every invocation is logged to CURL_LOG (defaulted to
# /dev/null so existing from-file cases that never set it stay silent),
# then branches on the requested URL:
#   */releases/latest — the redirect probe cenci_latest_ref() (#590) will
#     follow via `-fsSLI -o /dev/null -w '%{url_effective}'`; answers with
#     a fake .../releases/tag/<CENCI_FAKE_RELEASE_TAG> redirect (default
#     "watch/v1.0.0" when that env var is unset, so every from-file/
#     update case that never sets it still resolves a ref — #625's
#     default-pins-everywhere requirement), or prints nothing (simulating
#     an unresolvable release — offline / no releases yet) when
#     CENCI_FAKE_NO_RELEASE is set, which takes priority over the
#     default. Mirrors the existing lazyboards_latest_version mock
#     pattern in lazyboards-install.test.sh, but the tail after
#     CENCI_FAKE_RELEASE_TAG is caller-controlled so malformed/injected
#     values can be exercised directly (#590's two-segment tag trust
#     boundary).
#   */.claude-plugin/marketplace.json — the per-ref availability probe
#     ref_available() (#625) is expected to make before trusting a
#     resolved/explicit ref; succeeds by default (ref is "available"), or
#     fails (curl -f style nonzero exit, no output) when
#     CENCI_FAKE_REF_UNAVAILABLE is set — simulating a ref with no
#     published marketplace manifest (typo'd tag, deleted branch, etc.).
#   */install.sh — the tag's install.sh download; copies the real
#     checkout's install.sh (via $ROOT, threaded through explicitly since
#     piped cases run under a scrubbed env — see run_piped_case) so a
#     re-exec genuinely continues the installer from a file, not a stub.
#     CENCI_FAKE_EMPTY_INSTALL (optional), when set, instead leaves the
#     destination a 0-byte file — simulating a truncated/dropped download
#     that curl -fsSL still exits 0 for — to exercise install.sh's own
#     empty-download guard (#590). CENCI_FAKE_CORRUPT_INSTALL (optional),
#     when set, instead copies the real install.sh and appends a trailing
#     tamper marker — a non-empty but corrupted/truncated-in-transit body
#     (#626) — whose bytes no longer byte-match $ROOT/install.sh, so the
#     cosign mock's signature-mismatch check (see mock_cosign) rejects it
#     exactly like a real signature mismatch would, without a zero-byte
#     body (AC3: "testing is not limited to a zero-byte body").
#   */install.sh.bundle — the tag's cosign verify-blob bundle download
#     (#626). CENCI_FAKE_MISSING_BUNDLE (optional), when set, fails the
#     download outright (curl exit 1, nothing written) — simulating a
#     404/network failure, mirroring how a real `curl -fsSL` fails closed
#     on a missing asset. CENCI_FAKE_EMPTY_BUNDLE (optional), when set,
#     leaves the destination a 0-byte file — the bundle analogue of
#     CENCI_FAKE_EMPTY_INSTALL. Otherwise writes a fixed non-empty
#     placeholder bundle body (the cosign mock never parses real Sigstore
#     bundle bytes — it only checks non-emptiness plus the invocation
#     shape, see mock_cosign).
#   CENCI_FAKE_INSTALL_SRC (optional) names the file the */install.sh route
#     serves and the cosign mock treats as the signed reference, instead of
#     $ROOT/install.sh — how a suite models a release whose install.sh predates
#     the install/lib modules (a monolithic installer).
#   */install-lib-<name>.sh — a release's signed library module (#1947); copies
#     $ROOT/install/lib/<name>.sh. CENCI_FAKE_MISSING_LIB (optional) fails the
#     download (curl exit 22, the 404 shape); CENCI_FAKE_EMPTY_LIB leaves a
#     0-byte file; CENCI_FAKE_CORRUPT_LIB appends a tamper marker so the cosign
#     mock rejects it. CENCI_FAKE_NO_LIB_ASSETS (optional) fails every module
#     asset and bundle at once — a latest release published before modules.
#     CENCI_FAKE_ONLY_LIB=<name> (optional, #1978) narrows the MISSING, EMPTY and
#     CORRUPT toggles above (and the two *_BUNDLE ones) to that one module, so a
#     case can break a single module of the loader's list and leave the rest
#     healthy; unset, every toggle applies to every module as before.
#   */install-lib-<name>.sh.bundle — that module's bundle, whose body names the
#     module (`fake-sigstore-bundle-body install/lib/<name>.sh`) so the cosign
#     mock compares the right reference file. CENCI_FAKE_MISSING_LIB_BUNDLE and
#     CENCI_FAKE_EMPTY_LIB_BUNDLE are the bundle analogues of the install.sh
#     bundle toggles.
#   */install/lib/<name>.sh — the raw (unsigned) module an explicit non-release
#     ref such as main fetches from raw.githubusercontent.com; honours
#     CENCI_FAKE_MISSING_LIB, CENCI_FAKE_EMPTY_LIB and CENCI_FAKE_CORRUPT_LIB.
#   anything else — depends on the mode:
#     generic — legacy generic stub retained for the cenci-installer
#       wrapper's self-update fetch path (writes a forwarding installer
#       stub to the -o file).
#     fail-closed — prints "curl mock: unexpected URL '<url>'" to stderr and
#       exits 1, so an unexpected network call is loud.
#     empty — leaves the -o file (when given) a 0-byte file and exits 0.
mock_curl() {
    local bin="$1" mode="${2:-}"
    mkdir -p "${bin}"
    case "${mode}" in
        generic|fail-closed|empty) ;;
        *)
            echo "mock_curl: unknown mode '${mode}' (expected generic, fail-closed or empty)" >&2
            return 1
            ;;
    esac
    cat >"${bin}/curl" <<'EOF'
#!/bin/sh
printf 'curl %s\n' "$*" >>"${CURL_LOG:-/dev/null}"
out= url=
while [ "$#" -gt 0 ]; do
    case "$1" in
      -o) out=$2; shift 2 ;;
      -w) shift 2 ;;
      -*) shift ;;
      *) url=$1; shift ;;
    esac
done
case "${url}" in
*/releases/latest)
    if [ -n "${CENCI_FAKE_NO_RELEASE:-}" ]; then
        exit 0
    fi
    printf 'https://github.com/matteobortolazzo/cenci/releases/tag/%s' "${CENCI_FAKE_RELEASE_TAG:-watch/v1.0.0}"
    exit 0
    ;;
*/.claude-plugin/marketplace.json)
    if [ -n "${CENCI_FAKE_REF_UNAVAILABLE:-}" ]; then
        exit 22
    fi
    exit 0
    ;;
*/install.sh)
    [ -n "${out}" ] || exit 1
    if [ -n "${CENCI_FAKE_EMPTY_INSTALL:-}" ]; then
        : >"${out}"
    elif [ -n "${CENCI_FAKE_CORRUPT_INSTALL:-}" ]; then
        cp "${CENCI_FAKE_INSTALL_SRC:-${ROOT}/install.sh}" "${out}"
        printf '\n# tampered-in-transit\n' >>"${out}"
    else
        cp "${CENCI_FAKE_INSTALL_SRC:-${ROOT}/install.sh}" "${out}"
    fi
    exit 0
    ;;
*/install-lib-*.sh.bundle)
    [ -n "${out}" ] || exit 1
    name=${url##*/install-lib-}
    name=${name%.sh.bundle}
    if [ -n "${CENCI_FAKE_NO_LIB_ASSETS:-}" ] || { [ -n "${CENCI_FAKE_MISSING_LIB_BUNDLE:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; }; then
        exit 22
    fi
    if [ -n "${CENCI_FAKE_EMPTY_LIB_BUNDLE:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
        : >"${out}"
    else
        printf 'fake-sigstore-bundle-body install/lib/%s.sh\n' "${name}" >"${out}"
    fi
    exit 0
    ;;
*/install-lib-*.sh)
    [ -n "${out}" ] || exit 1
    name=${url##*/install-lib-}
    name=${name%.sh}
    if [ -n "${CENCI_FAKE_NO_LIB_ASSETS:-}" ] || { [ -n "${CENCI_FAKE_MISSING_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; }; then
        exit 22
    fi
    if [ -n "${CENCI_FAKE_EMPTY_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
        : >"${out}"
    else
        cp "${ROOT}/install/lib/${name}.sh" "${out}"
        if [ -n "${CENCI_FAKE_CORRUPT_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
            printf '\n# tampered-in-transit\n' >>"${out}"
        fi
    fi
    exit 0
    ;;
*/install/lib/*.sh)
    [ -n "${out}" ] || exit 1
    name=${url##*/}
    name=${name%.sh}
    if [ -n "${CENCI_FAKE_MISSING_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
        exit 22
    fi
    if [ -n "${CENCI_FAKE_EMPTY_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
        : >"${out}"
    else
        cp "${ROOT}/install/lib/${name}.sh" "${out}"
        if [ -n "${CENCI_FAKE_CORRUPT_LIB:-}" ] && [ -z "${CENCI_FAKE_ONLY_LIB:-}" -o "${name}" = "${CENCI_FAKE_ONLY_LIB:-}" ]; then
            printf '\n# tampered-in-transit\n' >>"${out}"
        fi
    fi
    exit 0
    ;;
*/install.sh.bundle)
    [ -n "${out}" ] || exit 1
    if [ -n "${CENCI_FAKE_MISSING_BUNDLE:-}" ]; then
        exit 1
    elif [ -n "${CENCI_FAKE_EMPTY_BUNDLE:-}" ]; then
        : >"${out}"
    else
        printf 'fake-sigstore-bundle-body\n' >"${out}"
    fi
    exit 0
    ;;
esac
EOF
    case "${mode}" in
        generic)
            cat >>"${bin}/curl" <<'EOF'
[ -n "${out}" ] || exit 1
cat >"${out}" <<'INSTALLER'
printf 'forwarded installer args: %s\n' "$*"
INSTALLER
EOF
            ;;
        fail-closed)
            cat >>"${bin}/curl" <<'EOF'
echo "curl mock: unexpected URL '${url}'" >&2
exit 1
EOF
            ;;
        empty)
            cat >>"${bin}/curl" <<'EOF'
[ -n "${out}" ] && : >"${out}"
exit 0
EOF
            ;;
    esac
    chmod +x "${bin}/curl"
}

# mock_cosign <bin> [verify|ok] — installs a scriptable cosign fake at
# <bin>/cosign.
#   ok — exits 0 for every call. For suites that only need preflight's
#     "cosign is on PATH" and run from a source checkout, so the signed re-exec
#     is covered separately in installer-clients.
#   verify (default) — the installer's cosign verify-blob call (#626). Every
#     invocation is logged to COSIGN_LOG (defaulted to /dev/null). COSIGN_MODE=fail
#     (optional) makes the mock exit non-zero unconditionally — simulating a
#     black-box verify-blob rejection unrelated to the downloaded content (the
#     "cosign-nonzero" test case). Otherwise ("pass", the default) the mock
#     still enforces the real cosign verify-blob interface contract rather than
#     permissively accepting anything (sandbox lesson #490 / this ticket's
#     Risks: "a permissive cosign mock could mask a real verify bug"): it only
#     exits 0 if invoked with the verify-blob subcommand, a non-empty --bundle
#     file, a --certificate-oidc-issuer of https://token.actions.githubusercontent.com,
#     a target file that exists, AND that target file's bytes exactly match the
#     known-good reference. That last check is what makes
#     CENCI_FAKE_CORRUPT_INSTALL (a genuinely tampered download) fail
#     verification on its own, the same way a real signature mismatch would,
#     without any separate opt-in from the caller — a real decoy, not a rubber
#     stamp. The reference is chosen from the bundle body, so a swapped blob
#     cannot pass: the module bundle body `fake-sigstore-bundle-body
#     install/lib/<name>.sh` selects $ROOT/install/lib/<name>.sh, and any other
#     body selects install.sh ($CENCI_FAKE_INSTALL_SRC when set, else
#     $ROOT/install.sh). Verifying a module against its install.sh bundle (or
#     the reverse) is therefore a signature mismatch.
#
#     --certificate-identity-regexp gets a *behavioral* contract (#736) instead
#     of the old literal-string match against one fixed pattern: rather than
#     asserting what the regexp's source text looks like, the mock takes the
#     regexp actually passed by the caller and, via `grep -E` (bash `[[ =~ ]]`
#     and POSIX ERE agree on this pattern's syntax), proves it behaves the way
#     the real Sigstore certificate-identity matcher must against real-world
#     sample identity strings: it must match BOTH documented canonical trigger
#     identities — the tag-push identity
#     (".../watch-release.yml@refs/tags/watch/v1.2.3") and the
#     workflow_dispatch-from-main identity
#     (".../watch-release.yml@refs/heads/main", what watch-release.yml actually
#     signs with today per plugin-version-bump.yml's `--ref main` dispatch) — and
#     must reject six decoys: a different workflow file, a different ref off
#     the right workflow, the right workflow/ref off a different repo, a ref
#     that merely starts with an allowed ref (`refs/heads/main-attacker`, `refs
#     /tags/watch/v1.2.3-evil` — proving the regexp's trailing `$` anchor is
#     intact), and a variant with the escaped literal dots swapped for a
#     different character (proving they aren't accidentally acting as `.`
#     any-char wildcards). Any failure exits non-zero with a message naming
#     which check failed, so a regression to an overly narrow OR overly
#     permissive regexp fails loudly instead of being silently masked.
mock_cosign() {
    local bin="$1" mode="${2:-verify}"
    mkdir -p "${bin}"
    case "${mode}" in
        verify)
            cat >"${bin}/cosign" <<'EOF'
#!/bin/sh
printf 'cosign %s\n' "$*" >>"${COSIGN_LOG:-/dev/null}"
if [ "${COSIGN_MODE:-pass}" = "fail" ]; then
    echo "cosign mock: verify-blob rejected (COSIGN_MODE=fail)" >&2
    exit 1
fi
bundle= identity_regexp= oidc_issuer= subcommand= target=
while [ "$#" -gt 0 ]; do
    case "$1" in
      verify-blob) subcommand=verify-blob; shift ;;
      --bundle) bundle=$2; shift 2 ;;
      --certificate-identity-regexp) identity_regexp=$2; shift 2 ;;
      --certificate-oidc-issuer) oidc_issuer=$2; shift 2 ;;
      -*) shift ;;
      *) target=$1; shift ;;
    esac
done
if [ "${subcommand}" != verify-blob ]; then
    echo "cosign mock: expected verify-blob subcommand, got '${subcommand}'" >&2
    exit 1
fi
if [ -z "${bundle}" ] || [ ! -s "${bundle}" ]; then
    echo "cosign mock: --bundle missing or empty" >&2
    exit 1
fi
if [ -z "${identity_regexp}" ]; then
    echo "cosign mock: --certificate-identity-regexp missing" >&2
    exit 1
fi
if ! printf '%s' "https://github.com/matteobortolazzo/cenci/.github/workflows/watch-release.yml@refs/tags/watch/v1.2.3" | grep -Eq -- "${identity_regexp}"; then
    echo "cosign mock: --certificate-identity-regexp '${identity_regexp}' does not match the tag-push identity (.../watch-release.yml@refs/tags/watch/v1.2.3)" >&2
    exit 1
fi
if ! printf '%s' "https://github.com/matteobortolazzo/cenci/.github/workflows/watch-release.yml@refs/heads/main" | grep -Eq -- "${identity_regexp}"; then
    echo "cosign mock: --certificate-identity-regexp '${identity_regexp}' does not match the workflow_dispatch-from-main identity (.../watch-release.yml@refs/heads/main)" >&2
    exit 1
fi
for decoy in \
    "https://github.com/matteobortolazzo/cenci/.github/workflows/evil.yml@refs/heads/main" \
    "https://github.com/matteobortolazzo/cenci/.github/workflows/watch-release.yml@refs/heads/attacker" \
    "https://github.com/someone-else/other-repo/.github/workflows/watch-release.yml@refs/heads/main" \
    "https://github.com/matteobortolazzo/cenci/.github/workflows/watch-release.yml@refs/heads/main-attacker" \
    "https://github.com/matteobortolazzo/cenci/.github/workflows/watch-release.yml@refs/tags/watch/v1.2.3-evil" \
    "https://github.com/matteobortolazzo/cenci/Xgithub/workflows/watch-releaseXyml@refs/heads/main"; do
    if printf '%s' "${decoy}" | grep -Eq -- "${identity_regexp}"; then
        echo "cosign mock: --certificate-identity-regexp '${identity_regexp}' incorrectly matches decoy identity '${decoy}'" >&2
        exit 1
    fi
done
if [ "${oidc_issuer}" != "https://token.actions.githubusercontent.com" ]; then
    echo "cosign mock: unexpected --certificate-oidc-issuer '${oidc_issuer}'" >&2
    exit 1
fi
if [ -z "${target}" ] || [ ! -f "${target}" ]; then
    echo "cosign mock: target file missing" >&2
    exit 1
fi
body=$(cat "${bundle}")
case "${body}" in
  "fake-sigstore-bundle-body install/lib/"*) reference="${ROOT:-}/${body#fake-sigstore-bundle-body }" ;;
  *) reference="${CENCI_FAKE_INSTALL_SRC:-${ROOT:-}/install.sh}" ;;
esac
if [ -z "${ROOT:-}" ] || ! cmp -s "${target}" "${reference}"; then
    echo "cosign mock: signature mismatch against ${reference}" >&2
    exit 1
fi
exit 0
EOF
            ;;
        ok)
            cat >"${bin}/cosign" <<'EOF'
#!/bin/sh
exit 0
EOF
            ;;
        *)
            echo "mock_cosign: unknown mode '${mode}' (expected verify or ok)" >&2
            return 1
            ;;
    esac
    chmod +x "${bin}/cosign"
}
