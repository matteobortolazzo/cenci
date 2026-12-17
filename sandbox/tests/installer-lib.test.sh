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
#   - a script and its module always share one verified ref: a run without a
#     trusted sibling (piped, or a lone downloaded file) loads no module itself.
#     With no ref it resolves the latest release; with an explicit release ref
#     (watch/vX.Y.Z) it takes that tag. Either way it verifies and re-execs that
#     release's own install.sh, which loads its module at that tag (a module-less
#     release simply runs standalone); a latest tag that is not exactly
#     watch/vX.Y.Z exits 1. Only the pinned child of a ref (CENCI_PINNED_CHILD
#     equal to CENCI_REF) fetches the module at that ref; a marker that differs
#     from the ref still hits the re-exec loop guard.
# Every failure case proves exit 1 BEFORE any change: no client call, the fake
# HOME tree unchanged, no marketplace probe, and stderr naming the module.
# The module list ends with uninstall (#1979), so `uninstall --yes` against a
# trusted sibling without install/lib/uninstall.sh removes nothing (case 25).
#
# Host-runnable: the real install.sh under a mock PATH and a fake HOME; tool
# links and the curl/cosign fakes come from sandbox/tests/lib/mock-bin.sh.
#
# INSTALLER_LIB_ROOT_CASES_ONLY=1 runs only the root-only ownership cases (9d, 9e
# and the 9g self-check) and FAILS, never skips, when the suite is not root: the
# ownership rule (`-O`) is only observable on a tree another user owns, and only
# root can create one. CI runs this mode with `sudo -n` after the discovery loop,
# because the CI runner itself is unprivileged and skips those cases in a normal
# run.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=lib/mock-bin.sh
source "${ROOT}/sandbox/tests/lib/mock-bin.sh"
WORK="$(mktemp -d)" || exit 1
[[ -n "${WORK}" && -d "${WORK}" ]] || exit 1
trap 'rm -rf "${WORK}"' EXIT

MODULE="${ROOT}/install/lib/output.sh"
# The loader's own ordered module list (INSTALL_LIB_MODULES in install.sh): the
# suite loops over it, so a new module needs no edit to the per-module cases and
# no verify-blob count carries a literal.
MODULES=()
while IFS= read -r m; do MODULES+=("${m}"); done < <(sed -n 's/^INSTALL_LIB_MODULES=(\(.*\))$/\1/p' "${ROOT}/install.sh" | tr ' ' '\n')
NMOD="${#MODULES[@]}"
[[ "${NMOD}" -ge 1 ]] || { echo "could not read INSTALL_LIB_MODULES from install.sh" >&2; exit 1; }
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
# real install.sh and, with a second argument, every module of the loader's list
# under install/lib beside it.
stage_script() {
    local m
    mkdir -p "$1/install/lib"
    cp "${INSTALL_SRC:-${ROOT}/install.sh}" "$1/install.sh"
    if [[ -n "${2:-}" ]]; then
        for m in "${MODULES[@]}"; do cp "${ROOT}/install/lib/${m}.sh" "$1/install/lib/${m}.sh"; done
    fi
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
# current install.sh with load_install_libs replaced by every module's own text,
# so it needs no install/lib and no module fetch.
monolithic_installer() {
    local m files=()
    for m in "${MODULES[@]}"; do files+=("${ROOT}/install/lib/${m}.sh"); done
    awk -v mods="${files[*]}" '
        $0 == "load_install_libs" {
            n = split(mods, f, " ")
            for (i = 1; i <= n; i++) { while ((getline l < f[i]) > 0) print l; close(f[i]) }
            next
        }
        { print }' "${ROOT}/install.sh" >"$1"
    if grep -qx load_install_libs "$1"; then fail "monolithic_installer left the loader call in place"; fi
}

# pre_marker_installer <dest> — an already-released installer as the `update`
# parent: monolithic_installer's output with the CENCI_PINNED_CHILD assignment
# removed from exec_pinned_installer's re-exec line, because releases from before
# the marker set CENCI_REF for their pinned child and nothing else. The loop
# guard (refuse_pinned_reexec) stays: with no marker in the environment it never
# fires, so keeping it changes nothing the case can observe.
pre_marker_installer() {
    monolithic_installer "$1"
    # shellcheck disable=SC2016 # a sed program over install.sh's source text; nothing here should expand
    sed -i 's# CENCI_PINNED_CHILD="\$tag" exec bash# exec bash#' "$1"
    # shellcheck disable=SC2016 # literal install.sh source text; nothing here should expand
    if grep -Fq 'CENCI_PINNED_CHILD="$tag"' "$1"; then fail "pre_marker_installer left the marker assignment in place"; fi
    # shellcheck disable=SC2016 # literal install.sh source text; nothing here should expand
    grep -Fq 'CENCI_REF="$tag" exec bash "$tmp"' "$1" || fail "pre_marker_installer did not leave the CENCI_REF-only re-exec"
}

# The pinned child of TAG, as exec_pinned_installer re-execs it: CENCI_REF and the
# CENCI_PINNED_CHILD marker both name the tag. A from-file or piped run with only
# CENCI_REF set is NOT a pinned child: it first re-execs that release's installer.
PINNED_ENV=("CENCI_REF=${TAG}" "CENCI_PINNED_CHILD=${TAG}")

# finish_suite — reports every recorded failure and exits.
finish_suite() {
    if [[ "${#FAILED_CASES[@]}" -gt 0 ]]; then
        echo "installer-lib.test.sh: ${#FAILED_CASES[@]} assertion(s) failed:" >&2
        printf '  %s\n' "${FAILED_CASES[@]}" >&2
        exit 1
    fi
    echo "installer-lib.test.sh: all cases passed"
    exit 0
}

# first_line <file> <needle> — the number of the first line containing needle
# (empty when none), to assert the order of two log entries.
first_line() {
    grep -nF -- "$2" "$1" | sed -n '1s/:.*//p' || true
}

# A tree another user owns is the plain /tmp situation. Only root can hand a
# directory to somebody else, so the ownership rule (-O in install_lib_path_ok)
# is observable in isolation (mode 755, NOT world-writable) only when the suite
# runs as root. An unprivileged run skips these cases; CI runs them in a
# dedicated `sudo -n` step with INSTALLER_LIB_ROOT_CASES_ONLY=1, which fails
# instead of skipping when it is not root.
foreign_uid() {
    local uid
    uid="$(id -u nobody 2>/dev/null)" || uid=65534
    printf '%s' "${uid}"
}

run_root_owner_cases() {
    local src mutant
    if [[ "$(id -u)" -ne 0 ]]; then
        echo "case: (9d)/(9e)/(9g) ownership rule: skip: not root, a directory cannot be handed to another owner (CI runs them with INSTALLER_LIB_ROOT_CASES_ONLY=1 under sudo)"
        return 0
    fi

    echo "case: (9d) EMPTY install/lib in a script directory the caller does not own (not world-writable): ignored, fetch, not an exit"
    new_case foreign-owner-empty
    stage_script "${C_DIR}/foreign"
    chmod 755 "${C_DIR}/foreign" "${C_DIR}/foreign/install" "${C_DIR}/foreign/install/lib"
    chown -R "$(foreign_uid)" "${C_DIR}/foreign"
    RUN_ENV=("${PINNED_ENV[@]}")
    run_file "${C_DIR}/foreign/install.sh" --yes doctor
    assert_note_and_verified_fetch
    assert_rc 0

    echo "case: (9e) a canary install/lib/output.sh in a script directory the caller does not own (not world-writable): never sourced"
    new_case foreign-owner-canary
    stage_script "${C_DIR}/foreign" with-modules
    write_canary "${C_DIR}/foreign/install/lib/output.sh"
    chmod 755 "${C_DIR}/foreign" "${C_DIR}/foreign/install" "${C_DIR}/foreign/install/lib"
    chown -R "$(foreign_uid)" "${C_DIR}/foreign"
    RUN_ENV=("${PINNED_ENV[@]}")
    run_file "${C_DIR}/foreign/install.sh" --yes doctor
    assert_note_and_verified_fetch
    assert_rc 0

    # The self-check that keeps 9e honest: the same tree under an installer whose
    # ownership test is removed DOES source the canary, so 9e can fail.
    echo "case: (9g) self-check: with the ownership test removed from install_lib_path_ok, the 9e canary runs"
    new_case foreign-owner-mutant
    src="$(<"${ROOT}/install.sh")"
    # shellcheck disable=SC2016 # the pattern is install.sh's literal source text
    mutant="${src/'[ -O "$p" ]'/true}"
    if [[ "${mutant}" == "${src}" ]]; then
        fail "9g: the ownership test is no longer in install_lib_path_ok, so the self-check cannot mutate it"
    else
        printf '%s\n' "${mutant}" >"${C_DIR}/mutant-install.sh"
        INSTALL_SRC="${C_DIR}/mutant-install.sh"
        stage_script "${C_DIR}/foreign" with-modules
        INSTALL_SRC=""
        write_canary "${C_DIR}/foreign/install/lib/output.sh"
        chmod 755 "${C_DIR}/foreign" "${C_DIR}/foreign/install" "${C_DIR}/foreign/install/lib"
        chown -R "$(foreign_uid)" "${C_DIR}/foreign"
        RUN_ENV=("${PINNED_ENV[@]}")
        run_file "${C_DIR}/foreign/install.sh" --yes doctor
        [[ -e "${C_CANARY}" ]] || fail "9g: without the ownership test the foreign canary did not run, so 9e does not prove the owner rule"
    fi
}

if [[ -n "${INSTALLER_LIB_ROOT_CASES_ONLY:-}" ]]; then
    if [[ "$(id -u)" -ne 0 ]]; then
        fail "INSTALLER_LIB_ROOT_CASES_ONLY=1 requires root (run the suite with sudo -n): the ownership cases cannot run unprivileged and must not skip"
    else
        run_root_owner_cases
    fi
    finish_suite
fi

echo "case: (1) module bundle missing from the release: exit 1 before any change"
new_case bundle-missing
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_MISSING_LIB_BUNDLE=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "could not download install-lib-output.sh.bundle from release tag '${TAG}'"

echo "case: (2) module bundle empty: exit 1 before any change"
new_case bundle-empty
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_EMPTY_LIB_BUNDLE=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "downloaded install-lib-output.sh.bundle from release tag '${TAG}' was empty"
assert_not_in "${C_COSIGN}" "verify-blob"

echo "case: (3) module asset missing from the release: exit 1 before any change"
new_case asset-missing
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_MISSING_LIB=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "could not download install-lib-output.sh from release tag '${TAG}'"

echo "case: (3b) module asset empty: exit 1 before any change"
new_case asset-empty
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_EMPTY_LIB=1)
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "downloaded install-lib-output.sh from release tag '${TAG}' was empty"
assert_not_in "${C_COSIGN}" "verify-blob"

echo "case: (4) tampered module: verification fails, exit 1 before any change"
new_case tampered
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_CORRUPT_LIB=1)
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
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (5c2) trusted sibling whose module is a FIFO (not a regular file): sibling ignored, verified fetch"
new_case sibling-fifo
stage_script "${C_DIR}/script"
mkfifo "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("${PINNED_ENV[@]}")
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
        RUN_ENV=("${PINNED_ENV[@]}")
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
stage_script "${C_DIR}/script" with-modules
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
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (6b) world-writable install/lib/ under a trusted script dir: sibling ignored, verified fetch"
new_case writable-lib-dir
stage_script "${C_DIR}/script" with-module
write_canary "${C_DIR}/script/install/lib/output.sh"
chmod 777 "${C_DIR}/script/install/lib"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
chmod 755 "${C_DIR}/script/install/lib"
assert_note_and_verified_fetch
assert_rc 0
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh"
[[ "$(snapshot "${C_HOME}")" == "${before}" ]] || fail "the fake HOME changed before the fetch decision"

echo "case: (7) symlinked install/lib: sibling ignored, verified fetch"
new_case symlink-lib-dir
stage_script "${C_DIR}/script"
rmdir "${C_DIR}/script/install/lib"
mkdir "${C_DIR}/elsewhere"
write_canary "${C_DIR}/elsewhere/output.sh"
ln -s "${C_DIR}/elsewhere" "${C_DIR}/script/install/lib"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (8) symlinked module file: sibling ignored, verified fetch"
new_case symlink-module
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/real-module.sh"
ln -s "${C_DIR}/real-module.sh" "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (8b) world-writable module file in an otherwise trusted tree: sibling ignored, verified fetch, canary never runs"
new_case writable-module
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/script/install/lib/output.sh"
chmod 666 "${C_DIR}/script/install/lib/output.sh"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
[[ "$(snapshot "${C_HOME}")" == "${before}" ]] || fail "the fake HOME changed before the fetch decision"

echo "case: (8c) install/ itself a symlink to a real directory holding lib/output.sh: sibling ignored, verified fetch, canary never runs"
new_case symlink-install-dir
stage_script "${C_DIR}/script"
rm -rf "${C_DIR}/script/install"
mkdir -p "${C_DIR}/real-install/lib"
write_canary "${C_DIR}/real-install/lib/output.sh"
ln -s "${C_DIR}/real-install" "${C_DIR}/script/install"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
[[ "$(snapshot "${C_HOME}")" == "${before}" ]] || fail "the fake HOME changed before the fetch decision"

echo "case: (9a) EMPTY planted install/lib beside a script in a shared sticky dir: ignored, fetch, not an exit"
new_case shared-empty
stage_script "${C_DIR}/shared"
chmod 1777 "${C_DIR}/shared"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/shared/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

echo "case: (9b) planted install/lib with a canary beside a script in a shared sticky dir: never sourced"
new_case shared-canary
stage_script "${C_DIR}/shared"
write_canary "${C_DIR}/shared/install/lib/output.sh"
chmod 1777 "${C_DIR}/shared"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/shared/install.sh" --yes doctor
assert_note_and_verified_fetch
assert_rc 0

run_root_owner_cases

echo "case: (9c) trusted but EMPTY install/lib: ignored with a note, fetched, not an exit"
new_case trusted-empty-lib
stage_script "${C_DIR}/script"
RUN_ENV=("${PINNED_ENV[@]}")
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

echo "case: (10a) a piped run with an explicit release ref re-execs that release's installer, which then loads its module; a cwd module is never sourced"
new_case piped-cwd-canary
mkdir -p "${C_DIR}/cwd/install/lib"
write_canary "${C_DIR}/cwd/install/lib/output.sh"
RUN_CWD="${C_DIR}/cwd"
RUN_ENV=("CENCI_REF=${TAG}")
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/${TAG}/install.sh.bundle"
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh.bundle"
installer_line="$(first_line "${C_CURL}" "download/${TAG}/install.sh")"
module_line="$(first_line "${C_CURL}" "download/${TAG}/install-lib-output.sh")"
[[ -n "${installer_line}" && -n "${module_line}" && "${installer_line}" -lt "${module_line}" ]] ||
    fail "expected the installer download (line '${installer_line}') before the module download (line '${module_line}')"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
assert_in "${C_OUT}" "${HEADER}"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 1 ]] || fail "expected only the re-exec'd child to print the header"
[[ ! -e "${C_CANARY}" ]] || fail "the cwd module ran"

echo "case: (10c) an explicit ref to an OLDER release with no module asset runs that release's own installer"
new_case piped-older-tag-monolithic
monolithic_installer "${C_DIR}/monolithic-install.sh"
OLD_TAG="watch/v0.1.0"
RUN_ENV=("CENCI_REF=${OLD_TAG}" "CENCI_FAKE_INSTALL_SRC=${C_DIR}/monolithic-install.sh" CENCI_FAKE_NO_LIB_ASSETS=1)
run_piped --yes doctor
assert_rc 0
assert_in "${C_CURL}" "download/${OLD_TAG}/install.sh.bundle"
assert_not_in "${C_CURL}" "install-lib"
assert_not_in "${C_CURL}" "install/lib"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq 1 ]] || fail "expected exactly one verify-blob (the installer only)"
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_ERR}" "output.sh"

echo "case: (10d) a bare file with an explicit release ref re-execs that release's installer (no module fetch by the parent)"
new_case bare-explicit-ref
stage_bare "${C_DIR}/bare"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_rc 0
installer_line="$(first_line "${C_CURL}" "download/${TAG}/install.sh")"
module_line="$(first_line "${C_CURL}" "download/${TAG}/install-lib-output.sh")"
[[ -n "${installer_line}" && -n "${module_line}" && "${installer_line}" -lt "${module_line}" ]] ||
    fail "expected the installer download (line '${installer_line}') before the module download (line '${module_line}')"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 1 ]] || fail "expected only the re-exec'd child to print the header"

echo "case: (10e) an ignored sibling plus an explicit release ref: the note names the release re-exec, the canary never runs"
new_case ignored-sibling-explicit-ref
stage_script "${C_DIR}/script"
write_canary "${C_DIR}/script/install/lib/output.sh"
chmod 777 "${C_DIR}/script/install"
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_rc 0
assert_in "${C_ERR}" "ignoring"
assert_in "${C_ERR}" "re-executing the ${TAG} release installer instead"
assert_not_in "${C_ERR}" "fetching install/lib"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"

echo "case: (10f) a marker that names a different release than the ref still hits the loop guard"
new_case marker-differs-from-ref
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("CENCI_REF=${TAG}" "CENCI_PINNED_CHILD=watch/v9.9.8")
run_file "${C_DIR}/bare/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "refusing to re-exec the pinned installer twice"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (10g) a pinned child given a different release by --ref cannot re-exec a second time"
new_case child-other-ref
stage_bare "${C_DIR}/bare"
before="$(snapshot "${C_HOME}")"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/bare/install.sh" --ref watch/v9.9.8 --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "refusing to re-exec the pinned installer twice"
assert_not_in "${C_CURL}" "releases/download"

echo "case: (10h) a trusted sibling with an explicit release ref is unchanged: sourced, no network call"
new_case sibling-explicit-ref
stage_script "${C_DIR}/script" with-module
RUN_ENV=("CENCI_REF=${TAG}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_rc 0
assert_in "${C_OUT}" "${HEADER}"
assert_not_in "${C_CURL}" "releases/download"
[[ ! -s "${C_COSIGN}" ]] || fail "a trusted sibling must make no cosign call"
assert_not_in "${C_ERR}" "ignoring"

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
RUN_ENV=("${PINNED_ENV[@]}")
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
pre_marker_installer "${checkout}/install.sh"
run_file "${checkout}/install.sh" --yes --no-build update
# The logging-only claude fake cannot confirm any plugin, so an update always
# ends at the plugin step with exit 1; the case proves both installers got there.
assert_rc 1
assert_in "${C_OUT}" "Reconciling plugins"
assert_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle"
assert_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle"
# A released parent predates CENCI_PINNED_CHILD: it sets CENCI_REF for the new
# installer it pins but not the marker, so that child is not yet a pinned child
# (load_install_libs: CENCI_REF is a release ref and the marker is unset). With
# no trusted sibling it re-verifies and re-execs the same release once through
# the new exec_pinned_installer, which does set the marker; the grandchild then
# loads its module. Three verifications, bounded: the marker ends the chain.
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((2 + NMOD))" ]] || fail "expected the parent's installer, the child's re-exec of the same installer and one per grandchild module (2 + ${NMOD})"
[[ "$(grep -Ec 'download/watch/v1\.0\.0/install\.sh$' "${C_CURL}")" -eq 2 ]] || fail "expected the installer asset downloaded twice (the parent's pin, then the new child's re-exec)"
[[ "$(count_in "${C_CURL}" "download/watch/v1.0.0/install.sh.bundle")" -eq 2 ]] || fail "expected the installer bundle downloaded twice"
[[ "$(count_in "${C_CURL}" "download/watch/v1.0.0/install-lib-output.sh.bundle")" -eq 1 ]] || fail "expected the module bundle downloaded once, by the grandchild"
[[ "$(count_in "${C_OUT}" "${HEADER} — ")" -eq 2 ]] || fail "expected the old and the final installer to each print the header"

echo "case: (14a) positive control: a pinned child downloads, verifies and proceeds"
new_case pinned-child
stage_bare "${C_DIR}/bare"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/bare/install.sh" --yes doctor
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh"
assert_in "${C_CURL}" "download/${TAG}/install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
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
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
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
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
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
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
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
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (17) a script not named install.sh beside a trusted install/lib is not a sibling: verified fetch, canary never sourced"
new_case renamed-script
stage_script "${C_DIR}/script"
mv "${C_DIR}/script/install.sh" "${C_DIR}/script/renamed.sh"
write_canary "${C_DIR}/script/install/lib/output.sh"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/renamed.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
assert_in "${C_OUT}" "${HEADER}"

echo "case: (17b) a symlink to a checkout's install.sh from another directory is not a sibling either: verified fetch"
new_case renamed-symlink
stage_script "${C_DIR}/checkout" with-module
mkdir -p "${C_DIR}/linkdir/install/lib"
write_canary "${C_DIR}/linkdir/install/lib/output.sh"
ln -s "${C_DIR}/checkout/install.sh" "${C_DIR}/linkdir/link-to-installer.sh"
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/linkdir/link-to-installer.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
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
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/linkdir/install.sh" --yes doctor
assert_rc 0
[[ ! -e "${C_CANARY}" ]] || fail "a planted module ran"
assert_in "${C_CURL}" "install-lib-output.sh.bundle"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected one verify-blob per module (${NMOD} modules)"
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
RUN_ENV=("${PINNED_ENV[@]}")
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

# --- the several-module loader (#1978) --------------------------------------
# Every module of INSTALL_LIB_MODULES gets the same four exit-before-change modes
# as output.sh above, looped over the loader's own list so a module added later
# is covered by adding its name to that list and nothing here.

# module_fns <module> — the functions a module defines, one per line.
module_fns() {
    grep -oE '^[a-z_][a-z0-9_]*\(\)' "${ROOT}/install/lib/$1.sh" | tr -d '()'
}

echo "case: (21) the loader's module list equals the set of module files under install/lib"
new_case loader-contract # its own label, so a failing contract assertion is not attributed to the previous case
listed="$(printf '%s\n' "${MODULES[@]}" | sort)"
present="$(cd "${ROOT}/install/lib" && for f in *.sh; do printf '%s\n' "${f%.sh}"; done | sort)"
[[ "${listed}" == "${present}" ]] || fail "INSTALL_LIB_MODULES (${listed//$'\n'/ }) differs from the files under install/lib (${present//$'\n'/ })"
[[ "${MODULES[0]}" == output ]] || fail "output must load first: it is the only module whose helpers other modules' callers rely on at once"
# uninstall loads last: it calls tmux_defaults_* and detect_lazyboards, so both of
# those modules must come earlier in the list.
[[ "${MODULES[$((NMOD - 1))]}" == uninstall ]] || fail "uninstall must be the last module of the loader's list (got '${MODULES[$((NMOD - 1))]}')"
for m in tmux-defaults lazyboards; do
    pos=-1
    for i in "${!MODULES[@]}"; do [[ "${MODULES[$i]}" != "${m}" ]] || pos="${i}"; done
    if [[ "${pos}" -lt 0 || "${pos}" -ge $((NMOD - 1)) ]]; then fail "${m} must be listed before uninstall in the loader's module list"; fi
done

# top_level_module_calls <install.sh> — every non-comment line outside a function
# body, above the load_install_libs call, that names a function any module defines.
top_level_module_calls() {
    local script="$1" names m
    names="$(for m in "${MODULES[@]}"; do module_fns "${m}"; done | sort -u | paste -sd'|' -)"
    [[ -n "${names}" ]] || { echo "no module functions found" >&2; return 2; }
    awk -v re="(^|[^A-Za-z0-9_])(${names})([^A-Za-z0-9_]|$)" '
        /^load_install_libs$/ { seen = 1; exit }
        infn { if ($0 == "}") infn = 0; next }
        /^[A-Za-z_][A-Za-z0-9_]*\(\) *\{$/ { infn = 1; next }
        /^[A-Za-z_][A-Za-z0-9_]*\(\) *\{.*\}$/ { next }
        /^[[:space:]]*#/ { next }
        $0 ~ re { print NR ": " $0 }
        END { if (!seen) print "0: no load_install_libs call found" }
    ' "${script}"
}

echo "case: (21b) no function defined in a module is called at the top level of install.sh above the loader call"
offending="$(top_level_module_calls "${ROOT}/install.sh")" || fail "could not scan install.sh"
[[ -z "${offending}" ]] || fail "a module function is called before the loader point: ${offending}"
# Negative control: the same scan must catch a call planted above the loader.
first_mod_fn="$(module_fns "${MODULES[$((NMOD - 1))]}" | sed -n 1p)"
awk -v fn="${first_mod_fn}" '$0 == "load_install_libs" { print fn } { print }' "${ROOT}/install.sh" >"${WORK}/install-early-call.sh"
planted="$(top_level_module_calls "${WORK}/install-early-call.sh")" || true
[[ "${planted}" == *"${first_mod_fn}"* ]] || fail "the top-level call scan did not catch ${first_mod_fn} planted above the loader"

# module_top_level_code <file> — every non-blank, non-comment line outside a
# function body. A module sourced inside load_install_libs must hold function
# definitions only: a top-level assignment or declare would be function-local.
module_top_level_code() {
    awk '
        infn { if ($0 == "}") infn = 0; next }
        /^[A-Za-z_][A-Za-z0-9_]*\(\) *\{$/ { infn = 1; next }
        /^[A-Za-z_][A-Za-z0-9_]*\(\) *\{.*\}$/ { next }
        /^[[:space:]]*(#.*)?$/ { next }
        { print NR ": " $0 }' "$1"
}

echo "case: (21c) every module defines functions only: no assignment, declare or call outside a function body"
for mod in "${MODULES[@]}"; do
    code="$(module_top_level_code "${ROOT}/install/lib/${mod}.sh")"
    [[ -z "${code}" ]] || fail "install/lib/${mod}.sh has top-level code: ${code}"
done
printf 'X=1\nf() {\n\ttrue\n}\n' >"${WORK}/module-with-assignment.sh"
[[ -n "$(module_top_level_code "${WORK}/module-with-assignment.sh")" ]] || fail "the functions-only scan did not catch a top-level assignment"

# expected_fns_of <install.sh> <module> — what that installer's loader expects the
# module to define, by running its own install_lib_expected_fns.
expected_fns_of() {
    local fn_text
    fn_text="$(awk '/^install_lib_expected_fns\(\) \{$/ { on = 1 } on { print } on && $0 == "}" { exit }' "$1")"
    [[ -n "${fn_text}" ]] || return 2
    bash -c "${fn_text}"$'\n''install_lib_expected_fns "$1"' _ "$2" | tr ' ' '\n' | sort
}

echo "case: (21d) the loader's expected-function list for each module equals the functions the module file defines"
for mod in "${MODULES[@]}"; do
    want="$(expected_fns_of "${ROOT}/install.sh" "${mod}")" || { fail "could not read the expected-function list for ${mod}"; continue; }
    have="$(module_fns "${mod}" | sort)"
    [[ -n "${want}" ]] || fail "empty expected-function list for ${mod}"
    [[ "${want}" == "${have}" ]] || fail "expected-function list for ${mod} differs from its definitions: $(diff <(printf '%s\n' "${want}") <(printf '%s\n' "${have}") | tr '\n' ' ')"
done
# Negative control: a list missing one function must be reported as a difference.
sed 's/ refresh_lazyboards / /' "${ROOT}/install.sh" >"${WORK}/install-short-list.sh"
[[ "$(expected_fns_of "${WORK}/install-short-list.sh" lazyboards)" != "$(module_fns lazyboards | sort)" ]] || fail "the list comparison did not catch a dropped refresh_lazyboards"

echo "case: (21e) a module in the loader's list with no expected-function list exits 1 before any change"
new_case module-without-list
sed 's/^INSTALL_LIB_MODULES=(\(.*\))$/INSTALL_LIB_MODULES=(\1 extra)/' "${ROOT}/install.sh" >"${C_DIR}/install-extra.sh"
grep -q '^INSTALL_LIB_MODULES=(.* extra)$' "${C_DIR}/install-extra.sh" || fail "setup did not add a module to the staged copy's list"
INSTALL_SRC="${C_DIR}/install-extra.sh"
stage_script "${C_DIR}/script" with-modules
INSTALL_SRC=""
printf 'extra_fn() { :; }\n' >"${C_DIR}/script/install/lib/extra.sh"
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "install library extra.sh has no expected-function list"

for mod in "${MODULES[@]}"; do
    [[ "${mod}" != output ]] || continue
    first_fn="$(module_fns "${mod}" | sed -n 1p)"
    [[ -n "${first_fn}" ]] || { fail "module ${mod} defines no function"; continue; }

    echo "case: (22:${mod}) release asset missing: exit 1 before any change"
    new_case "asset-missing-${mod}"
    stage_bare "${C_DIR}/bare"
    before="$(snapshot "${C_HOME}")"
    RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_MISSING_LIB=1 "CENCI_FAKE_ONLY_LIB=${mod}")
    run_file "${C_DIR}/bare/install.sh" --yes --no-build
    assert_failed_clean "${before}"
    assert_in "${C_ERR}" "could not download install-lib-${mod}.sh from release tag '${TAG}'"

    echo "case: (22:${mod}) release asset tampered: cosign verification fails, exit 1 before any change"
    new_case "asset-tampered-${mod}"
    stage_bare "${C_DIR}/bare"
    before="$(snapshot "${C_HOME}")"
    RUN_ENV=("${PINNED_ENV[@]}" CENCI_FAKE_CORRUPT_LIB=1 "CENCI_FAKE_ONLY_LIB=${mod}")
    run_file "${C_DIR}/bare/install.sh" --yes --no-build
    assert_failed_clean "${before}"
    assert_in "${C_ERR}" "installer verification failed for the downloaded install-lib-${mod}.sh"
    assert_in "${C_COSIGN}" "verify-blob"

    echo "case: (22:${mod}) trusted sibling install/lib without the module: exit 1 before any module is sourced"
    new_case "sibling-missing-${mod}"
    stage_script "${C_DIR}/script" with-modules
    rm -f "${C_DIR}/script/install/lib/${mod}.sh"
    # A canary where output.sh sits proves no module ran: output is checked first
    # in list order, so a loader that sourced as it went would run it.
    write_canary "${C_DIR}/script/install/lib/output.sh"
    before="$(snapshot "${C_HOME}")"
    run_file "${C_DIR}/script/install.sh" --yes --no-build
    assert_failed_clean "${before}"
    assert_in "${C_ERR}" "install/lib/${mod}.sh is missing, empty or unreadable"
    assert_not_in "${C_CURL}" "install-lib-"

    echo "case: (22:${mod}) sibling module lacking one expected function: exit 1 before any change"
    new_case "sibling-missing-fn-${mod}"
    stage_script "${C_DIR}/script" with-modules
    awk -v fn="${first_fn}" '
        $0 ~ ("^" fn "\\(\\) *\\{") { skip = 1 }
        !skip { print }
        skip && $0 == "}" { skip = 0 }' "${ROOT}/install/lib/${mod}.sh" >"${C_DIR}/script/install/lib/${mod}.sh"
    if grep -Eq "^${first_fn}\(\)" "${C_DIR}/script/install/lib/${mod}.sh"; then fail "setup left ${first_fn}() in the module"; fi
    before="$(snapshot "${C_HOME}")"
    run_file "${C_DIR}/script/install.sh" --yes --no-build
    assert_failed_clean "${before}"
    assert_in "${C_ERR}" "install library ${mod}.sh did not define ${first_fn}()"
done

echo "case: (23) a trusted sibling that holds output but lacks lazyboards: exit 1 before any change, no module sourced"
[[ " ${MODULES[*]} " == *" lazyboards "* ]] || fail "lazyboards is not in the loader's module list"
new_case sibling-no-lazyboards
stage_script "${C_DIR}/script" with-modules
rm -f "${C_DIR}/script/install/lib/lazyboards.sh"
write_canary "${C_DIR}/script/install/lib/output.sh"
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" --yes --no-build
assert_failed_clean "${before}"
assert_in "${C_ERR}" "install/lib/lazyboards.sh is missing, empty or unreadable"

echo "case: (24) a sibling tree in which only one module is a symlink is ignored as a whole: one note, every module from the fetch"
[[ " ${MODULES[*]} " == *" tmux-defaults "* ]] || fail "tmux-defaults is not in the loader's module list"
new_case sibling-one-symlink
stage_script "${C_DIR}/script" with-modules
mv "${C_DIR}/script/install/lib/tmux-defaults.sh" "${C_DIR}/real-tmux-defaults.sh"
ln -s "${C_DIR}/real-tmux-defaults.sh" "${C_DIR}/script/install/lib/tmux-defaults.sh"
for m in "${MODULES[@]}"; do
    [[ "${m}" == tmux-defaults ]] || write_canary "${C_DIR}/script/install/lib/${m}.sh"
done
RUN_ENV=("${PINNED_ENV[@]}")
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_rc 0
[[ "$(count_in "${C_ERR}" "ignoring the install/lib beside")" -eq 1 ]] || fail "expected exactly one ignore note for the whole tree"
[[ ! -e "${C_CANARY}" ]] || fail "a sibling module ran although the tree was ignored"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "${NMOD}" ]] || fail "expected every module verified from the fetch (${NMOD} verify-blob calls)"
for m in "${MODULES[@]}"; do assert_in "${C_CURL}" "download/${TAG}/install-lib-${m}.sh.bundle"; done

echo "case: (24b) the same tree with no ref: ignored as a whole, one note, the latest release's installer loads every module"
new_case sibling-one-symlink-latest
stage_script "${C_DIR}/script" with-modules
mv "${C_DIR}/script/install/lib/tmux-defaults.sh" "${C_DIR}/real-tmux-defaults.sh"
ln -s "${C_DIR}/real-tmux-defaults.sh" "${C_DIR}/script/install/lib/tmux-defaults.sh"
for m in "${MODULES[@]}"; do
    [[ "${m}" == tmux-defaults ]] || write_canary "${C_DIR}/script/install/lib/${m}.sh"
done
run_file "${C_DIR}/script/install.sh" --yes doctor
assert_rc 0
[[ "$(count_in "${C_ERR}" "ignoring the install/lib beside")" -eq 1 ]] || fail "expected exactly one ignore note for the whole tree"
assert_in "${C_ERR}" "re-executing the latest release installer instead"
[[ ! -e "${C_CANARY}" ]] || fail "a sibling module ran although the tree was ignored"
[[ "$(count_in "${C_COSIGN}" verify-blob)" -eq "$((1 + NMOD))" ]] || fail "expected the installer's verify-blob plus one per module (1 + ${NMOD})"

# uninstall is the destructive mode, so a missing uninstall module must stop the
# run before it removes or even lists anything. The seeded HOME holds a file the
# uninstall removes (config.json), so a removal would show in the snapshot.
seed_uninstall_home() {
    mkdir -p "${C_HOME}/.config/cenci"
    printf '{}\n' >"${C_HOME}/.config/cenci/config.json"
}

echo "case: (25) uninstall --yes against a trusted sibling without uninstall.sh: exit 1 before any removal"
new_case uninstall-module-missing
[[ " ${MODULES[*]} " == *" uninstall "* ]] || fail "uninstall is not in the loader's module list"
seed_uninstall_home
stage_script "${C_DIR}/script" with-modules
rm -f "${C_DIR}/script/install/lib/uninstall.sh"
write_canary "${C_DIR}/script/install/lib/output.sh"
before="$(snapshot "${C_HOME}")"
run_file "${C_DIR}/script/install.sh" uninstall --yes
assert_failed_clean "${before}"
assert_in "${C_ERR}" "install/lib/uninstall.sh is missing, empty or unreadable"
assert_not_in "${C_OUT}" "This will remove:"
assert_not_in "${C_CURL}" "install-lib-"
[[ -f "${C_HOME}/.config/cenci/config.json" ]] || fail "config.json was removed although the uninstall module is missing"

echo "case: (25b) positive control: the same seeded HOME with the complete module set removes config.json"
new_case uninstall-module-present
seed_uninstall_home
stage_script "${C_DIR}/script" with-modules
[[ -s "${C_DIR}/script/install/lib/uninstall.sh" ]] || fail "setup: the staged tree has no install/lib/uninstall.sh"
run_file "${C_DIR}/script/install.sh" uninstall --yes
assert_in "${C_OUT}" "This will remove:"
[[ ! -e "${C_HOME}/.config/cenci/config.json" ]] || fail "uninstall with every module present did not remove config.json"

finish_suite
