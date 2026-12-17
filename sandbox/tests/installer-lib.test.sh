#!/usr/bin/env bash
# install.sh library-module delivery (#1947): install/lib/output.sh is loaded
# from the same ref the installer itself runs from, and a missing, tampered or
# untrusted module can never run code or change anything.
#
# Contract under test (docs/release-hygiene.md section 8):
#   - a trusted sibling install/lib (script dir, install/, install/lib/ and the
#     module owned by the current user, none world-writable, no symlinks) is
#     sourced with no network call, but only when the running script is the
#     file named install.sh in that directory (never a pin-staged mktemp file
#     in $TMPDIR); a trusted tree that lacks the module, or whose regular
#     module file is empty or unreadable, exits 1 before any change;
#   - an untrusted sibling (foreign owner, world-writable, symlinked, a module
#     that is not a regular file, `find` missing) or an install/lib that is not
#     both readable and searchable is ignored with a one-line stderr note and
#     the module is fetched (or, with CENCI_REF unset, the latest release's
#     installer is re-exec'd, and the note says which);
#   - a symlink is never a sibling, whatever its name, and an empty `--ref` /
#     `--ref=` value is a usage error (exit 2) before any network call;
#   - a run whose CENCI_PINNED_CHILD marker names a release tag refuses to
#     re-exec again (the loop guard), while a stale non-tag marker is ignored;
#   - a release ref (exactly `watch/vX.Y.Z`) downloads install-lib-output.sh
#     plus its bundle and verifies them with cosign; any failure exits 1 before
#     any change; any other ref (`main`) fetches the raw file unverified, with a
#     stderr note saying so;
#   - an unpinned run without a trusted sibling (piped, or a lone downloaded
#     file) loads no module: it resolves the latest release, verifies and
#     re-execs that release's own install.sh, which loads its module at its own
#     tag (a module-less release simply runs standalone); a latest tag that is
#     not exactly watch/vX.Y.Z exits 1.
# Every failure case proves exit 1 BEFORE any change: no client call, the fake
# HOME tree unchanged, no marketplace probe, and stderr naming the module.
#
# Host-runnable: the real install.sh under a mock PATH and a fake HOME; tool
# links and the curl/cosign fakes come from sandbox/tests/lib/mock-bin.sh.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/mock-bin.sh
source "${ROOT}/sandbox/tests/lib/mock-bin.sh"
WORK="$(mktemp -d)" || exit 1
[[ -n "${WORK}" && -d "${WORK}" ]] || exit 1
trap 'rm -rf "${WORK}"' EXIT

MODULE="${ROOT}/install/lib/output.sh"
TAG="watch/v9.9.9"
HEADER="cenci installer"

# fail <message> — records the failure with the case's output and keeps going,
# so one run reports every broken case; the suite exits 1 at the end.
FAILED_CASES=()
fail() {
    echo "FAIL [${C_NAME:-setup}]: $*" >&2
    if [[ -n "${C_NAME:-}" ]]; then
        echo "--- stdout" >&2
        sed -n '1,12p' "${C_OUT}" >&2
        echo "--- stderr" >&2
        sed -n '1,12p' "${C_ERR}" >&2
        echo "--- curl log" >&2
        sed -n '1,12p' "${C_CURL}" >&2
    fi
    FAILED_CASES+=("${C_NAME:-setup}: $*")
}

assert_rc() {
    [[ "${RC}" -eq "$1" ]] || fail "expected exit $1, got ${RC}"
}

assert_in() {
    grep -Fq -- "$2" "$1" || fail "expected '$2' in $1"
}

assert_not_in() {
    if grep -Fq -- "$2" "$1"; then fail "did not expect '$2' in $1"; fi
}

count_in() {
    local n
    n="$(grep -Fc -- "$2" "$1")" || n=0
    printf '%s' "${n}"
}

snapshot() {
    {
        find "$1" | sort
        find "$1" -type f -exec cksum {} + | sort
    }
}

# new_case <name> — a fresh fake HOME, a mock PATH (tools, docker, curl routed
# by URL and failing closed, cosign verifying against the real files, a client
# fake that only logs) and empty call/curl/cosign logs.
new_case() {
    C_NAME="$1"
    C_DIR="${WORK}/${C_NAME}"
    C_HOME="${C_DIR}/home"
    C_BIN="${C_DIR}/bin"
    C_CALLS="${C_DIR}/calls"
    C_CURL="${C_DIR}/curl-log"
    C_COSIGN="${C_DIR}/cosign-log"
    C_OUT="${C_DIR}/stdout"
    C_ERR="${C_DIR}/stderr"
    C_CANARY="${C_DIR}/canary"
    mkdir -p "${C_HOME}" "${C_BIN}"
    : >"${C_CALLS}"
    : >"${C_CURL}"
    : >"${C_COSIGN}"
    : >"${C_OUT}"
    : >"${C_ERR}"
    link_tools "${C_BIN}" bash cat touch uname grep git mkdir dirname ln readlink sleep chmod sed head tail cut tr rm mktemp jq mv sort cp cmp sha256sum
    mock_docker "${C_BIN}" full
    mock_curl "${C_BIN}" fail-closed
    mock_cosign "${C_BIN}" verify
    cat >"${C_BIN}/claude" <<'EOF'
#!/bin/sh
printf 'claude %s\n' "$*" >>"${CALLS_FILE}"
exit 0
EOF
    chmod +x "${C_BIN}/claude"
    RUN_ENV=()
    RUN_CWD=""
}

# Per-run knobs, reset after every run: RUN_ENV (NAME=value pairs layered onto
# the env -i scrub) and RUN_CWD (the working directory, default the case dir).
RUN_ENV=()
RUN_CWD=""
run_env() {
    env -i HOME="${C_HOME}" PATH="${C_BIN}" CALLS_FILE="${C_CALLS}" ROOT="${ROOT}" \
        CURL_LOG="${C_CURL}" COSIGN_LOG="${C_COSIGN}" \
        ${RUN_ENV[@]+"${RUN_ENV[@]}"} "$@"
}

# run_file <script> [installer args...] — a from-file run (BASH_SOURCE is the
# script's absolute path).
run_file() {
    local script="$1"
    shift
    set +e
    (cd "${RUN_CWD:-${C_DIR}}" && run_env bash "${script}" "$@" >"${C_OUT}" 2>"${C_ERR}")
    RC=$?
    set -e
    RUN_ENV=()
    RUN_CWD=""
}

# run_piped [installer args...] — the documented `curl | bash` shape: the real
# install.sh on stdin, no on-disk script path.
run_piped() {
    set +e
    (cd "${RUN_CWD:-${C_DIR}}" && run_env bash -s -- "$@" <"${ROOT}/install.sh" >"${C_OUT}" 2>"${C_ERR}")
    RC=$?
    set -e
    RUN_ENV=()
    RUN_CWD=""
}

# stage_script <dir> [with-module] — a source-checkout-shaped directory: the
# real install.sh and, with a second argument, install/lib/output.sh beside it.
stage_script() {
    mkdir -p "$1/install/lib"
    cp "${ROOT}/install.sh" "$1/install.sh"
    if [[ -n "${2:-}" ]]; then cp "${MODULE}" "$1/install/lib/output.sh"; fi
}

# stage_bare <dir> — a lone downloaded install.sh: no install/ tree at all.
stage_bare() {
    stage_script "$1"
    rm -rf "$1/install"
}

# write_canary <path> — a module body that proves it ran by creating C_CANARY.
write_canary() {
    printf 'printf ran >"%s"\n' "${C_CANARY}" >"$1"
}

# assert_failed_clean <home-snapshot> — the shared "exit 1 before any change"
# assertions: exit 1, no client call, HOME unchanged, no marketplace probe.
assert_failed_clean() {
    assert_rc 1
    [[ ! -s "${C_CALLS}" ]] || fail "a client was called"
    [[ "$(snapshot "${C_HOME}")" == "$1" ]] || fail "the fake HOME changed"
    assert_not_in "${C_CURL}" "marketplace.json"
    [[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
}

assert_note_and_verified_fetch() {
    assert_in "${C_ERR}" "install/lib"
    assert_in "${C_ERR}" "ignoring"
    assert_in "${C_CURL}" "install-lib-output.sh.bundle"
    assert_in "${C_COSIGN}" "verify-blob"
    assert_in "${C_OUT}" "${HEADER}"
    [[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
}

echo "installer-lib.test.sh"

# monolithic_installer <dest> — an installer from before the module split: the
# current install.sh with load_install_libs replaced by the module's own text,
# so it needs no install/lib and no module fetch.
monolithic_installer() {
    awk -v mod="${MODULE}" '
        $0 == "load_install_libs" { while ((getline l < mod) > 0) print l; close(mod); next }
        { print }' "${ROOT}/install.sh" >"$1"
    if grep -qx load_install_libs "$1"; then fail "monolithic_installer left the loader call in place"; fi
}

echo "case: (1) module bundle missing from the release: exit 1 before any change"
new_case bundle-missing
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" CENCI_FAKE_MISSING_LIB_BUNDLE=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "could not download install-lib-output.sh.bundle from release tag '${TAG}'"

echo "case: (2) module bundle empty: exit 1 before any change"
new_case bundle-empty
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" CENCI_FAKE_EMPTY_LIB_BUNDLE=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "downloaded install-lib-output.sh.bundle from release tag '${TAG}' was empty"
assert_not_in "${C_COSIGN}" "verify-blob"

echo "case: (3) module asset missing from the release: exit 1 before any change"
new_case asset-missing
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" CENCI_FAKE_MISSING_LIB=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "could not download install-lib-output.sh from release tag '${TAG}'"

echo "case: (3b) module asset empty: exit 1 before any change"
new_case asset-empty
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" CENCI_FAKE_EMPTY_LIB=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "downloaded install-lib-output.sh from release tag '${TAG}' was empty"
assert_not_in "${C_COSIGN}" "verify-blob"

echo "case: (4) tampered module: verification fails, exit 1 before any change"
new_case tampered
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" CENCI_FAKE_CORRUPT_LIB=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "installer verification failed for the downloaded install-lib-output.sh"
assert_in "${C_COSIGN}" "verify-blob"

echo "case: (5) trusted sibling install/lib without the module: exit 1 before any change"
new_case sibling-missing
stage_script "${C_DIR}/script"
printf '# some other module\n' >"${C_DIR}/script/install/lib/other.sh"
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "install/lib/output.sh"
[[ ! -s "${C_CURL}" ]] || fail "a trusted sibling must never fetch"

echo "case: (5b) trusted sibling with an empty module: exit 1 before any change"
new_case sibling-empty
stage_script "${C_DIR}/script"
: >"${C_DIR}/script/install/lib/output.sh"
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "install/lib/output.sh"
[[ ! -s "${C_CURL}" ]] || fail "a trusted sibling must never fetch"

echo "case: (5c) trusted sibling whose module is a directory (not a regular file): sibling ignored, verified fetch"
new_case sibling-dir
stage_script "${C_DIR}/script"
mkdir "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (5c2) trusted sibling whose module is a FIFO (not a regular file): sibling ignored, verified fetch"
new_case sibling-fifo
stage_script "${C_DIR}/script"
mkfifo "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (5c3) trusted sibling whose module is a directory, non-release ref: sibling ignored, raw fetch"
new_case sibling-dir-main
stage_script "${C_DIR}/script"
mkdir "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=(CENCI_REF=main)
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_in "${C_ERR}" "ignoring"
assert_in "${C_CURL}" "raw.githubusercontent.com/matteobortolazzo/cenci/main/install/lib/output.sh"
[[ ! -s "${C_COSIGN}" ]] || fail "a raw fetch must make no cosign call"
assert_in "${C_OUT}" "${HEADER}"
assert_rc 0

echo "case: (5e) trusted sibling whose regular module is unreadable: exit 1 before any change"
if [[ "$(id -u)" -eq 0 ]]; then
    # root reads a mode-000 file, so the module would simply be sourced; the
    # unreadable branch is only observable as an unprivileged user.
    echo "skip: running as root, a mode-000 file stays readable"
else
    new_case sibling-unreadable
    stage_script "${C_DIR}/script" with-module
    chmod 000 "${C_DIR}/script/install/lib/output.sh"
    before="$(snapshot "${C_HOME}")"
    run_file "${C_DIR}/script/install.sh" --yes --no-build
    assert_failed_clean "${before}"
    assert_in "${C_ERR}" "install/lib/output.sh"
    [[ ! -s "${C_CURL}" ]] || fail "a trusted sibling must never fetch"
fi

echo "case: (5f) owned, non-world-writable install/lib that is not readable and searchable: untrusted, accurate note, verified fetch"
if [[ "$(id -u)" -eq 0 ]]; then
    # root reads and traverses a mode-000 directory, so it is never "unreadable";
    # the branch is only observable as an unprivileged user.
    echo "skip: running as root, a mode-000 directory stays readable and searchable"
else
    for mode in 000 600; do
        new_case "sibling-lib-unreadable-${mode}"
        stage_script "${C_DIR}/script" with-module
        write_canary "${C_DIR}/script/install/lib/output.sh"
        chmod "${mode}" "${C_DIR}/script/install/lib"
        RUN_ENV=("CENCI_REF=${TAG}")
        run_file "${C_DIR}/script/install.sh" --yes doctor
        chmod 755 "${C_DIR}/script/install/lib"
        assert_note_and_verified_fetch
        assert_rc 0
        assert_in "${C_ERR}" "not readable"
        assert_not_in "${C_ERR}" "it is empty"
    done
fi

echo "case: (5d) trusted sibling whose module lacks a required helper: exit 1 before any change"
new_case sibling-missing-helper
stage_script "${C_DIR}/script"
grep -v '^fail()' "${MODULE}" >"${C_DIR}/script/install/lib/output.sh"
if grep -q '^fail()' "${C_DIR}/script/install/lib/output.sh"; then fail "setup left fail() in the module"; fi
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "output.sh did not define fail()"
[[ ! -s "${C_CURL}" ]] || fail "a trusted sibling must never fetch"

echo "case: (6) world-writable install/ under a trusted script dir: sibling ignored, verified fetch"
new_case writable-install-dir
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/script/install/lib/output.sh"
chmod 777 "${C_DIR}/script/install"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (6b) world-writable install/lib/ under a trusted script dir: sibling ignored, verified fetch"
new_case writable-lib-dir
stage_script "${C_DIR}/script" with-module
write_canary "${C_DIR}/script/install/lib/output.sh"
chmod 777 "${C_DIR}/script/install/lib"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
chmod 755 "${C_DIR}/script/install/lib"
assert_note_and_verified_fetch
assert_rc 0
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the module)"
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh"
[[ "$(snapshot "${C_HOME}")" == "${before}" ]] || fail "the fake HOME changed before the fetch decision"

echo "case: (7) symlinked install/lib: sibling ignored, verified fetch"
new_case symlink-lib-dir
stage_script "${C_DIR}/script"
rmdir "${C_DIR}/script/install/lib"
mkdir "${C_DIR}/elsewhere"
write_canary "${C_DIR}/elsewhere/output.sh"
ln -s "${C_DIR}/elsewhere" "${C_DIR}/script/install/lib"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (8) symlinked module file: sibling ignored, verified fetch"
new_case symlink-module
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/real-module.sh"
ln -s "${C_DIR}/real-module.sh" "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (9a) EMPTY planted install/lib beside a script in a shared sticky dir: ignored, fetch, not an exit"
new_case shared-empty
stage_script "${C_DIR}/shared"
chmod 1777 "${C_DIR}/shared"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/shared/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (9b) planted install/lib with a canary beside a script in a shared sticky dir: never sourced"
new_case shared-canary
stage_script "${C_DIR}/shared"
write_canary "${C_DIR}/shared/install/lib/output.sh"
chmod 1777 "${C_DIR}/shared"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/shared/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

# A tree another user owns is the plain /tmp situation. Only root can hand a
# directory to somebody else, so the ownership rule (-O) is observable in
# isolation (mode 755, NOT world-writable) only when this suite runs as root. As
# an unprivileged user a foreign owner cannot be created, so 9a/9b above cover
# the world-writable half of the rule and the ownership half rests on `-O` in
# install_lib_path_ok, which is exercised wherever the suite runs as root (a
# container, CI).
foreign_uid() {
    local uid
    uid="$(id -u nobody 2>/dev/null)" || uid=65534
    printf '%s' "${uid}"
}

echo "case: (9d) EMPTY install/lib in a script directory the caller does not own (not world-writable): ignored, fetch, not an exit"
if [[ "$(id -u)" -ne 0 ]]; then
    echo "skip: not root, a directory cannot be handed to another owner (see the comment above)"
else
    new_case foreign-owner-empty
    stage_script "${C_DIR}/foreign"
    chmod 755 "${C_DIR}/foreign" "${C_DIR}/foreign/install" "${C_DIR}/foreign/install/lib"
    chown -R "$(foreign_uid)" "${C_DIR}/foreign"
    RUN_ENV=("CENCI_REF=${TAG}")
    run_file "${C_DIR}/foreign/install.sh" --yes doctor
    assert_note_and_verified_fetch
    assert_rc 0
fi

echo "case: (9e) a canary install/lib/output.sh in a script directory the caller does not own (not world-writable): never sourced"
if [[ "$(id -u)" -ne 0 ]]; then
    echo "skip: not root, a directory cannot be handed to another owner (see the comment above)"
else
    new_case foreign-owner-canary
    stage_script "${C_DIR}/foreign"
    write_canary "${C_DIR}/foreign/install/lib/output.sh"
    chmod 755 "${C_DIR}/foreign" "${C_DIR}/foreign/install" "${C_DIR}/foreign/install/lib"
    chown -R "$(foreign_uid)" "${C_DIR}/foreign"
    RUN_ENV=("CENCI_REF=${TAG}")
    run_file "${C_DIR}/foreign/install.sh" --yes doctor
    assert_note_and_verified_fetch
    assert_rc 0
fi

echo "case: (9c) trusted but EMPTY install/lib: ignored with a note, fetched, not an exit"
new_case trusted-empty-lib
stage_script "${C_DIR}/script"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (9f) trusted but EMPTY install/lib with CENCI_REF unset: the note names the re-exec, not a fetch"
new_case trusted-empty-lib-unpinned
stage_script "${C_DIR}/script"
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_rc 0
assert_in "${C_ERR}" "ignoring"
assert_in "${C_ERR}" "re-executing the latest release installer instead"
assert_not_in "${C_ERR}" "fetching install/lib"
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (10a) a ./install/lib/output.sh in the cwd of a piped run is never sourced"
new_case piped-cwd-canary
mkdir -p "${C_DIR}/cwd/install/lib"
write_canary "${C_DIR}/cwd/install/lib/output.sh"
RUN_CWD="${C_DIR}/cwd"
RUN_ENV=("CENCI_REF=${TAG}")
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
assert_in "${C_COSIGN}" "verify-blob"
assert_in "${C_OUT}" "${HEADER}"
[[ ! -e "${C_CANARY}" ]] || fail "the cwd module ran"

echo "case: (10b) an unpinned piped run with a cwd module re-execs and never sources it"
new_case piped-unpinned-canary
mkdir -p "${C_DIR}/cwd/install/lib"
write_canary "${C_DIR}/cwd/install/lib/output.sh"
RUN_CWD="${C_DIR}/cwd"
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh"
assert_in "${C_OUT}" "${HEADER}"
[[ ! -e "${C_CANARY}" ]] || fail "the cwd module ran"

echo "case: (11) find absent from PATH: sibling ignored (fail closed), note, verified fetch"
new_case no-find
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/script/install/lib/output.sh"
rm -f "${C_BIN}/find"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0
assert_in "${C_ERR}" "or find is missing"

echo "case: (12) piped parent, latest release has no module asset: re-execs the module-less installer"
new_case piped-latest-monolithic
monolithic_installer "${C_DIR}/monolithic-install.sh"
RUN_ENV=("CENCI_FAKE_INSTALL_SRC=${C_DIR}/monolithic-install.sh" CENCI_FAKE_NO_LIB_ASSETS=1)
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_not_in "${C_CURL}" "install-lib"
assert_not_in "${C_CURL}" "install/lib"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the installer only)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "output.sh"

echo "case: (13) an old monolithic installer in a managed checkout updates into the module-loading installer"
new_case old-installer-update
checkout="${C_HOME}/.claude/plugins/marketplaces/cenci"
mkdir -p "${checkout}"
monolithic_installer "${checkout}/install.sh"
run_file "${checkout}/install.sh" --yes --no-build update
# The logging-only claude fake cannot confirm any plugin, so an update always
# ends at the plugin step with exit 1; the case proves both installers got there.
assert_rc 1
assert_in "${C_OUT}" "Reconciling plugins"
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 2 ]] || fail "expected two verify-blob calls (installer, then the child's module)"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 2 ]] || fail "expected the old and the new installer to each print the header"

echo "case: (14a) positive control: a pinned child downloads, verifies and proceeds"
new_case pinned-child
stage_bare "${C_DIR}/bare"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh"
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the module)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "ignoring"

echo "case: (14b) positive control: CENCI_REF=main from a bare file does the raw unverified fetch"
new_case main-raw
stage_bare "${C_DIR}/bare"
RUN_ENV=(CENCI_REF=main)
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_in "${C_CURL}" "raw.githubusercontent.com/matteobortolazzo/cenci/main/install/lib/output.sh"
[[ ! -s "${C_COSIGN}" ]] || fail "a raw fetch must make no cosign call"
assert_in "${C_OUT}" "${HEADER}"
assert_in "${C_ERR}" "install/lib/output.sh unverified from main"

echo "case: (14c) positive control: a trusted sibling is sourced with no network call"
new_case sibling-ok
stage_script "${C_DIR}/script" with-module
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_CURL}" "install-lib"
assert_not_in "${C_CURL}" "install/lib"
[[ ! -s "${C_COSIGN}" ]] || fail "a trusted sibling must make no cosign call"
assert_not_in "${C_ERR}" "ignoring"

echo "case: (14d) positive control: a bare file with no ref verifies and re-execs the latest release's installer, whose child verifies its module"
new_case latest-bare
stage_bare "${C_DIR}/bare"
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 2 ]] || fail "expected two verify-blob calls (installer, then the child's module)"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 1 ]] || fail "expected only the re-exec'd child to print the header"

echo "case: (15) a latest release that is not watch/* dies with the existing message"
new_case latest-not-watch-piped
RUN_ENV=(CENCI_FAKE_RELEASE_TAG=flow/v1.2.3)
run_piped --yes doctor
assert_rc 1
assert_in "${C_ERR}" "only watch/* releases publish a signed install.sh"
assert_not_in "${C_CURL}" "releases/download"
new_case latest-not-watch-bare
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=(CENCI_FAKE_RELEASE_TAG=flow/v1.2.3)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "only watch/* releases publish a signed install.sh"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (15b) an unset-ref run accepts only the strict watch/vX.Y.Z tag, even if cenci_latest_ref were loosened"
new_case latest-loosened
stage_bare "${C_DIR}/bare"
# Loosen cenci_latest_ref's whole-string tag check in a copy of the installer,
# so a non-release tag under watch/ reaches the bare file's re-exec: the strict
# gate in exec_pinned_installer must still refuse it instead of re-execing an
# installer that would fall through to the raw, unverified fetch.
# shellcheck disable=SC2016 # a sed program over install.sh's source text; nothing here should expand
sed -i 's#\[\[ "\$tag" =~ \^(flow|watch|sandbox)/v.*\]\] || return 1#[[ "$tag" =~ ^(flow|watch|sandbox)/.+$ ]] || return 1#' "${C_DIR}/bare/install.sh"
grep -Fq '=~ ^(flow|watch|sandbox)/.+$ ]] || return 1' "${C_DIR}/bare/install.sh" || fail "setup did not loosen cenci_latest_ref"
before="$(snapshot "${C_HOME}")"
RUN_ENV=(CENCI_FAKE_RELEASE_TAG=watch/v1.0.0-rc1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "only watch/* releases publish a signed install.sh"
assert_in "${C_ERR}" "watch/v1.0.0-rc1"
assert_not_in "${C_CURL}" "raw.githubusercontent.com"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (15c) a piped parent re-execs only a strict watch/vX.Y.Z tag, even if cenci_latest_ref were loosened"
new_case latest-loosened-piped
stage_bare "${C_DIR}/bare"
# shellcheck disable=SC2016 # a sed program over install.sh's source text; nothing here should expand
sed -i 's#\[\[ "\$tag" =~ \^(flow|watch|sandbox)/v.*\]\] || return 1#[[ "$tag" =~ ^(flow|watch|sandbox)/.+$ ]] || return 1#' "${C_DIR}/bare/install.sh"
grep -Fq '=~ ^(flow|watch|sandbox)/.+$ ]] || return 1' "${C_DIR}/bare/install.sh" || fail "setup did not loosen cenci_latest_ref"
before="$(snapshot "${C_HOME}")"
RUN_ENV=(CENCI_FAKE_RELEASE_TAG=watch/v1.0.0-rc1)
# The piped parent reads the loosened copy from stdin, so exec_pinned_installer
# is the gate that must refuse the tag: a pinned child carries CENCI_REF and
# would otherwise reach the module loader's raw, unverified fetch.
set +e
(cd "${C_DIR}" && run_env bash -s -- --yes doctor <"${C_DIR}/bare/install.sh" >"${C_OUT}" 2>"${C_ERR}")
RC=$?
set -e
RUN_ENV=()
assert_failed_clean "${before}"
assert_in "${C_ERR}" "only watch/* releases publish a signed install.sh"
assert_in "${C_ERR}" "watch/v1.0.0-rc1"
assert_not_in "${C_CURL}" "raw.githubusercontent.com"
assert_not_in "${C_CURL}" "releases/download"

# A pin-staged child is a mktemp file directly in $TMPDIR. A $TMPDIR that the
# user owns and that is not world-writable (the macOS default, pam_tmpdir)
# passes the sibling trust check, so the child must never treat its staging
# directory as a checkout: only the file named install.sh in its own directory
# is a sibling.
echo "case: (16a) piped install with a user-owned, non-world-writable TMPDIR holding an unrelated install/lib: verified module fetch, no exit"
new_case tmpdir-unrelated-lib
mkdir -p "${C_DIR}/tmpd/install/lib"
printf '# some other module\n' >"${C_DIR}/tmpd/install/lib/other.sh"
chmod 755 "${C_DIR}/tmpd"
RUN_ENV=("TMPDIR=${C_DIR}/tmpd")
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 2 ]] || fail "expected two verify-blob calls (installer, then the child's module)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "ignoring"

echo "case: (16b) an update through a managed checkout whose staged child gets such a TMPDIR: verified module fetch, no exit"
new_case tmpdir-unrelated-lib-update
checkout="${C_HOME}/.claude/plugins/marketplaces/cenci"
stage_script "${checkout}" with-module
mkdir -p "${C_DIR}/tmpd/install/lib"
printf '# some other module\n' >"${C_DIR}/tmpd/install/lib/other.sh"
chmod 755 "${C_DIR}/tmpd"
RUN_ENV=("TMPDIR=${C_DIR}/tmpd")
run_file "${checkout}/install.sh" --yes --no-build update
# The logging-only claude fake cannot confirm any plugin, so every update ends at
# the plugin step with exit 1; what matters here is that the staged child got
# that far (past its module load) instead of exiting on the TMPDIR's install/lib.
assert_rc 1
assert_in "${C_OUT}" "Reconciling plugins"
assert_not_in "${C_ERR}" "install/lib"
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 2 ]] || fail "expected two verify-blob calls (installer, then the child's module)"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 2 ]] || fail "expected the parent and the staged child to each print the header"

echo "case: (16c) a canary install/lib/output.sh in a user-owned, non-world-writable TMPDIR is never sourced by a pinned child"
new_case tmpdir-canary-lib
mkdir -p "${C_DIR}/tmpd/install/lib"
write_canary "${C_DIR}/tmpd/install/lib/output.sh"
chmod 755 "${C_DIR}/tmpd"
RUN_ENV=("TMPDIR=${C_DIR}/tmpd")
run_piped --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "the module planted in TMPDIR ran"
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 2 ]] || fail "expected two verify-blob calls (installer, then the child's module)"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (17) a script not named install.sh beside a trusted install/lib is not a sibling: verified fetch, canary never sourced"
new_case renamed-script
stage_script "${C_DIR}/script"
mv "${C_DIR}/script/install.sh" "${C_DIR}/script/renamed.sh"
write_canary "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/renamed.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the module)"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (17b) a symlink to a checkout's install.sh from another directory is not a sibling either: verified fetch"
new_case renamed-symlink
stage_script "${C_DIR}/checkout" with-module
mkdir -p "${C_DIR}/linkdir/install/lib"
write_canary "${C_DIR}/linkdir/install/lib/output.sh"
ln -s "${C_DIR}/checkout/install.sh" "${C_DIR}/linkdir/link-to-installer.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/linkdir/link-to-installer.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the module)"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (18) a bare file with no ref whose latest release has no module asset: re-execs the module-less installer, like a piped run"
new_case latest-bare-monolithic
stage_bare "${C_DIR}/bare"
monolithic_installer "${C_DIR}/monolithic-install.sh"
RUN_ENV=("CENCI_FAKE_INSTALL_SRC=${C_DIR}/monolithic-install.sh" CENCI_FAKE_NO_LIB_ASSETS=1)
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_not_in "${C_CURL}" "install-lib"
assert_not_in "${C_CURL}" "install/lib"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the installer only)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "output.sh"

echo "case: (18b) the re-exec forwards the original arguments (a bare file with no ref)"
new_case latest-bare-args
stage_bare "${C_DIR}/bare"
run_file "${C_DIR}/bare/install.sh" --yes --no-build doctor
assert_rc 0
assert_in "${C_OUT}" "Checking your system"
assert_not_in "${C_OUT}" "Reconciling"

echo "case: (17c) a symlink NAMED install.sh in another directory is not a sibling: verified fetch, canary never sourced"
new_case named-symlink
stage_script "${C_DIR}/checkout" with-module
mkdir -p "${C_DIR}/linkdir/install/lib"
write_canary "${C_DIR}/linkdir/install/lib/output.sh"
ln -s "${C_DIR}/checkout/install.sh" "${C_DIR}/linkdir/install.sh"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/linkdir/install.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the module)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "ignoring"

# An empty --ref value is a usage error before any network call (#1947 review):
# with CENCI_REF empty the run would resolve the latest tag and re-exec it, and
# the child's own `--ref ''` would reset CENCI_REF to empty again, forever.
echo "case: (19a) a piped run with --ref '' is a usage error: exit 2, no network call"
new_case empty-ref-piped
before="$(snapshot "${C_HOME}")"
run_piped --ref '' --yes doctor
assert_rc 2
assert_in "${C_ERR}" "--ref requires a non-empty value (see --help)"
[[ ! -s "${C_CURL}" ]] || fail "an empty --ref made a network call"
[[ "$(snapshot "${C_HOME}")" == "${before}" ]] || fail "the fake HOME changed"

echo "case: (19b) a bare file with --ref= is a usage error: exit 2, no network call"
new_case empty-ref-equals
stage_bare "${C_DIR}/bare"
run_file "${C_DIR}/bare/install.sh" --ref= --yes doctor
assert_rc 2
assert_in "${C_ERR}" "--ref requires a non-empty value (see --help)"
[[ ! -s "${C_CURL}" ]] || fail "an empty --ref= made a network call"

echo "case: (19c) update --ref '' through a managed checkout is a usage error: exit 2, no network call"
new_case empty-ref-update
checkout="${C_HOME}/.claude/plugins/marketplaces/cenci"
stage_script "${checkout}" with-module
run_file "${checkout}/install.sh" --yes --no-build update --ref ''
assert_rc 2
assert_in "${C_ERR}" "--ref requires a non-empty value (see --help)"
[[ ! -s "${C_CURL}" ]] || fail "an empty --ref made a network call"

# The independent loop guard: exec_pinned_installer marks the child with
# CENCI_PINNED_CHILD=<tag>, and a run that is about to re-exec while that marker
# names a release tag has lost its ref somewhere, so it dies instead of looping.
echo "case: (20a) the loop guard: a bare file with the marker set and no ref dies instead of re-execing"
new_case pinned-marker-bare
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_PINNED_CHILD=${TAG}")
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "refusing to re-exec the pinned installer twice"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (20b) the loop guard: a piped run with the marker set and no ref dies instead of re-execing"
new_case pinned-marker-piped
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_PINNED_CHILD=${TAG}")
run_piped --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "refusing to re-exec the pinned installer twice"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (20c) the loop guard covers the update bootstrap too"
new_case pinned-marker-update
checkout="${C_HOME}/.claude/plugins/marketplaces/cenci"
mkdir -p "${checkout}"
monolithic_installer "${checkout}/install.sh"
RUN_ENV=("CENCI_PINNED_CHILD=${TAG}")
run_file "${checkout}/install.sh" --yes --no-build update
assert_rc 1
assert_in "${C_ERR}" "refusing to re-exec the pinned installer twice"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (20d) a stale marker that is not a release tag never locks anyone out"
new_case stale-marker
stage_bare "${C_DIR}/bare"
RUN_ENV=("CENCI_PINNED_CHILD=1")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (20e) a pinned child (ref set, marker set) loads its module normally"
new_case marker-with-ref
stage_bare "${C_DIR}/bare"
RUN_ENV=("CENCI_REF=${TAG}" "CENCI_PINNED_CHILD=${TAG}")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh.bundle"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (20f) the real re-exec carries the marker to the child and a stale marker is overwritten"
new_case child-env
stage_bare "${C_DIR}/bare"
# A fake installer that records the environment it was re-exec'd with.
cat >"${C_DIR}/fake-install.sh" <<'EOF'
#!/usr/bin/env bash
printf 'REF=%s MARKER=%s\n' "${CENCI_REF-}" "${CENCI_PINNED_CHILD-}" >"${CHILD_ENV_FILE}"
EOF
RUN_ENV=("CENCI_FAKE_INSTALL_SRC=${C_DIR}/fake-install.sh" "CENCI_PINNED_CHILD=1" "CHILD_ENV_FILE=${C_DIR}/child-env")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
assert_in "${C_DIR}/child-env" "REF=watch/v1.0.0 MARKER=watch/v1.0.0"

if [[ "${#FAILED_CASES[@]}" -gt 0 ]]; then
    echo "installer-lib.test.sh: ${#FAILED_CASES[@]} assertion(s) failed:" >&2
    printf '  %s\n' "${FAILED_CASES[@]}" >&2
    exit 1
fi
echo "installer-lib.test.sh: all cases passed"
