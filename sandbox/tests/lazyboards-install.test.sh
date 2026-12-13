#!/usr/bin/env bash
# End-to-end regressions for the installer's optional lazyboards step: the
# release-binary download (checksum-verified, opt-in only), the update-mode
# refresh of an existing install, the doctor report, and drift between the
# board-level actions step 5f's template emits and the excerpt documented in
# docs/orchestration.md. Step 5f lives in
# flow/skills/configure/phases/lazyboards.md and its full generated-file
# example in flow/skills/configure/references/lazyboards-example.md (#1342). The installer itself no
# longer seeds any board config — .lazyboards.yml is fully self-contained and
# generated per repo by /cenci:configure (#716).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

FAKE_VER="9.9.9"

# The archive name must match what install.sh derives from the host platform,
# since the mock curl serves files by basename.
case "$(uname -m)" in
x86_64 | amd64) HOST_ARCH=amd64 ;;
arm64 | aarch64) HOST_ARCH=arm64 ;;
*) HOST_ARCH="$(uname -m)" ;;
esac
case "$(uname -s)" in
Darwin) HOST_GOOS=darwin ;;
*) HOST_GOOS=linux ;;
esac
ARCHIVE="lazyboards_${FAKE_VER}_${HOST_GOOS}_${HOST_ARCH}.tar.gz"

make_common_tools() {
    local bin="$1" tool
    mkdir -p "${bin}"
    # jq is linked for the same reason as the cosign mock below: doctor's jq
    # check is `required` (#784 — check-pending-plans.sh now builds its
    # SessionStart payload exclusively through jq), so without it on PATH
    # doctor hard-fails before the lazyboards step is ever reached.
    for tool in bash cat touch uname grep git mkdir dirname basename ln readlink sleep \
        pkill pgrep nohup chmod sed head rm mktemp cp mv tar gzip cut sha256sum jq stty; do
        ln -s "$(command -v "${tool}")" "${bin}/${tool}"
    done
    cat >"${bin}/docker" <<'EOF'
#!/bin/sh
if [ "${1:-}" = image ] && [ "${2:-}" = inspect ]; then exit 1; fi
exit 0
EOF
    chmod +x "${bin}/docker"
    # Preflight requires cosign. These fixtures run from files outside a
    # managed checkout. installer-clients.test.sh covers signature checks.
    cat >"${bin}/cosign" <<'EOF'
#!/bin/sh
exit 0
EOF
    chmod +x "${bin}/cosign"
}

# make_claude installs a claude stub that reports every cenci plugin as
# already installed, so both install and update modes run their post-install
# steps without exercising the plugin-manager paths this suite doesn't test.
make_claude() {
    local bin="$1"
    cat >"${bin}/claude" <<'EOF'
#!/bin/sh
case "$*" in
  "plugin marketplace list") echo cenci; exit 0 ;;
  "plugin list") printf 'cenci@cenci\ncenci-watch@cenci\ncenci-sandbox@cenci\n'; exit 0 ;;
  # Minimal #625/#490 interface-contract guard: this suite is about
  # lazyboards install/verify, not ref pinning, but a regression back to a
  # ref-less `marketplace add` must not pass silently just because this fake
  # never checked. See installer-clients.test.sh's make_claude for the full
  # reference pattern.
  "plugin marketplace add "*)
    if [ -f "$HOME/during-setup" ]; then
      cp "$HOME/during-setup" "$HOME/.local/bin/lazyboards" || exit 1
    fi
    case "$4" in
      *@*) exit 0 ;;
      *) printf 'error: plugin marketplace add requires owner/repo@ref (#490)\n' >&2; exit 1 ;;
    esac
    ;;
esac
exit 0
EOF
    chmod +x "${bin}/claude"
}

# make_curl installs a curl stub that serves the fake GitHub release: the
# /releases/latest redirect resolve (printed via -w url_effective) and the
# archive/checksums downloads (-o <file> <url>, served by basename from
# RELEASE_DIR). Every invocation's argv is appended to CURL_LOG.
make_curl() {
    local bin="$1"
    cat >"${bin}/curl" <<'EOF'
#!/bin/sh
printf 'curl %s\n' "$*" >>"${CURL_LOG}"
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
*/matteobortolazzo/lazyboards/releases/latest)
    printf 'https://github.com/matteobortolazzo/lazyboards/releases/tag/v%s' "${FAKE_VER}"
    exit 0
    ;;
*/matteobortolazzo/cenci/releases/latest)
    # Answers install.sh's own resolved-ref resolution (#625), distinct from
    # the lazyboards release probe above (both hit "*/releases/latest") — a
    # fixed default tag, since this suite is about lazyboards install/verify,
    # not #625's own ref-pinning scenarios (installer-clients.test.sh covers
    # those directly).
    printf 'https://github.com/matteobortolazzo/cenci/releases/tag/watch/v1.0.0'
    exit 0
    ;;
*/.claude-plugin/marketplace.json)
    exit 0
    ;;
*/releases/download/*)
    [ -n "${out}" ] || exit 1
    if [ -f "$HOME/during-download" ]; then
        cp "$HOME/during-download" "$HOME/.local/bin/lazyboards" || exit 1
    fi
    f="${RELEASE_DIR}/$(basename "${url}")"
    [ -f "${f}" ] || exit 22
    cp "${f}" "${out}"
    exit 0
    ;;
esac
exit 0
EOF
    chmod +x "${bin}/curl"
}

# make_release builds the fake GoReleaser release assets: a lazyboards
# "binary" (a script that answers --version with the given version), the
# platform archive, and a checksums.txt covering it.
make_release() {
    local dir="$1" stage
    stage="${WORK}/release-stage"
    rm -rf "${stage}" "${dir}"
    mkdir -p "${stage}" "${dir}"
    cat >"${stage}/lazyboards" <<EOF
#!/bin/sh
if [ "\${1:-}" = --version ] || [ "\${1:-}" = -v ] || [ "\${1:-}" = version ]; then
    echo "lazyboards ${FAKE_VER}"
fi
exit 0
EOF
    chmod +x "${stage}/lazyboards"
    tar -czf "${dir}/${ARCHIVE}" -C "${stage}" lazyboards
    (cd "${dir}" && sha256sum "${ARCHIVE}" >checksums.txt)
}

# make_blocking_lazyboards <home> plants an installed lazyboards binary that
# simulates a build that doesn't recognize --version: instead of answering it
# behaves like the launched TUI and blocks. The sleep is finite so a probe
# regression fails the suite's duration assertion instead of hanging CI.
make_blocking_lazyboards() {
    local home="$1"
    mkdir -p "${home}/.local/bin"
    cat >"${home}/.local/bin/lazyboards" <<'EOF'
#!/bin/sh
exec sleep 300
EOF
    chmod +x "${home}/.local/bin/lazyboards"
}

# make_installed_lazyboards <home> <version> plants an already-installed
# lazyboards binary reporting the given version.
make_installed_lazyboards() {
    local home="$1" ver="$2"
    mkdir -p "${home}/.local/bin"
    cat >"${home}/.local/bin/lazyboards" <<EOF
#!/bin/sh
if [ "\${1:-}" = --version ] || [ "\${1:-}" = -v ] || [ "\${1:-}" = version ]; then
    echo "lazyboards ${ver}"
fi
exit 0
EOF
    chmod +x "${home}/.local/bin/lazyboards"
}

make_path_lazyboards() {
    local path="$1" ver="$2"
    mkdir -p "$(dirname "${path}")"
    cat >"${path}" <<EOF
#!/bin/sh
if [ "\${1:-}" = --version ]; then
    echo "lazyboards ${ver}"
fi
exit 0
EOF
    chmod +x "${path}"
}

# prepare_checkout provisions the marketplace checkout files the installer
# resolves via find_plugin_path: the cenci CLI.
prepare_checkout() {
    local home="$1" root
    local checkout="${home}/.claude/plugins/marketplaces/cenci"
    mkdir -p "${checkout}"
    if [[ -f "${ROOT}/cenci" ]]; then
        cp "${ROOT}/cenci" "${checkout}/cenci"
        chmod +x "${checkout}/cenci"
    fi
    # The default-yes tmux-defaults step (#645) resolves its shipped asset
    # through find_plugin_path, so the fake checkout must carry it.
    mkdir -p "${checkout}/watch/plugin/tmux"
    cp "${ROOT}/watch/plugin/tmux/tmux.conf" "${checkout}/watch/plugin/tmux/tmux.conf"
    root="${home}/.claude/plugins/cache/cenci/cenci-watch/1.0.0"
    mkdir -p "${root}/bin" "${root}/.claude-plugin"
    printf '{"name":"cenci-watch","version":"1.0.0"}\n' >"${root}/.claude-plugin/plugin.json"
    cat >"${root}/bin/cenci" <<'EOF'
#!/bin/sh
exit 0
EOF
    chmod +x "${root}/bin/cenci"
}

# run_installer <name> <mode-and-flags...> — fresh HOME + mock PATH, then run
# install.sh with the given arguments under a scrubbed environment.
run_installer() {
    local name="$1"
    shift
    local home="${WORK}/${name}/home" bin="${WORK}/${name}/bin"
    CASE_HOME="${home}"
    CASE_OUTPUT="${WORK}/${name}/output"
    CASE_CURL_LOG="${WORK}/${name}/curl-calls"
    if [[ ! -d "${home}" ]]; then mkdir -p "${home}"; fi
    mkdir -p "${bin}"
    : >"${CASE_CURL_LOG}"
    make_common_tools "${bin}"
    make_claude "${bin}"
    make_curl "${bin}"
    prepare_checkout "${home}"

    set +e
    local path="${bin}"
    if [[ -z "${OMIT_GO_BIN:-}" ]]; then path="${path}:${home}/go/bin"; fi
    if [[ -z "${OMIT_LOCAL_BIN:-}" ]]; then path="${path}:${home}/.local/bin"; fi
    local -a installer=(env -i HOME="${home}" PATH="${path}"
        CURL_LOG="${CASE_CURL_LOG}" RELEASE_DIR="${RELEASE_DIR}" FAKE_VER="${FAKE_VER}"
        TERM=xterm-256color bash "${ROOT}/install.sh" "$@")
    if [[ -n "${REVIEW_KEYS:-}" ]]; then
        local command
        printf -v command '%q ' "${installer[@]}"
        printf '%b' "${REVIEW_KEYS}" | timeout 15 script -qec "stty cols ${TEST_COLS:-80} rows 24 && ${command}" /dev/null >"${CASE_OUTPUT}" 2>&1
    else
        "${installer[@]}" >"${CASE_OUTPUT}" 2>&1
    fi
    CASE_EXIT=$?
    set -e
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

RELEASE_DIR="${WORK}/release"
make_release "${RELEASE_DIR}"

echo "lazyboards-install.test.sh"

echo "case: --lazyboards installs the checksum-verified binary"
run_installer opt-in --yes --no-build --lazyboards
[[ "${CASE_EXIT}" -eq 0 ]]
[[ -x "${CASE_HOME}/.local/bin/lazyboards" ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]
assert_contains "${CASE_OUTPUT}" "lazyboards v${FAKE_VER} installed"
# Board config is no longer a machine-global install concern (#716) — it's a
# per-repo committed .lazyboards.yml generated by /cenci:configure.
[[ ! -e "${CASE_HOME}/.config/lazyboards/config.yml" ]]
assert_not_contains "${CASE_OUTPUT}" "seeded default board config"
# The final "Try it out" hint always names lazyboards; with no tmux on PATH
# (make_common_tools installs none) it must NOT tell the user to start tmux.
assert_contains "${CASE_OUTPUT}" "kanban board wired to the workflow"
assert_not_contains "${CASE_OUTPUT}" "lazyboards dispatches into tmux windows"

echo "case: installer rejects the removed --cleanup / --no-cleanup flags"
run_installer removed-cleanup-flag --yes --no-build --lazyboards --cleanup
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "unknown option '--cleanup'"
run_installer removed-no-cleanup-flag --yes --no-build --lazyboards --no-cleanup
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" "unknown option '--no-cleanup'"

echo "case: the try-it-out hint tells the user to start tmux first when tmux is present"
name=tmux-hint
mkdir -p "${WORK}/${name}/bin"
cat >"${WORK}/${name}/bin/tmux" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod +x "${WORK}/${name}/bin/tmux"
run_installer "${name}" --yes --no-build --lazyboards
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "lazyboards dispatches into tmux windows — start it first"
assert_contains "${CASE_OUTPUT}" "kanban board wired to the workflow"

echo "case: a legacy global board config is left untouched by install"
name=keep-config
mkdir -p "${WORK}/${name}/home/.config/lazyboards"
printf 'columns: [sentinel-user-config]\n' >"${WORK}/${name}/home/.config/lazyboards/config.yml"
run_installer "${name}" --yes --no-build --lazyboards
[[ "${CASE_EXIT}" -eq 0 ]]
[[ "$(cat "${CASE_HOME}/.config/lazyboards/config.yml")" == "columns: [sentinel-user-config]" ]]

echo "case: --yes without --lazyboards never touches the lazyboards release"
run_installer default-skip --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
# Scoped to the lazyboards repo specifically: install.sh's own #625
# ref-resolution now always probes matteobortolazzo/cenci's releases/latest
# (and .claude-plugin/marketplace.json) on every run, unrelated to whether
# lazyboards is selected — only the lazyboards-repo probe must be absent here.
assert_not_contains "${CASE_CURL_LOG}" "matteobortolazzo/lazyboards/releases/latest"
assert_not_contains "${CASE_CURL_LOG}" "releases/download"

echo "case: lazyboards found only on PATH is a valid external install"
name="path-only-unmanaged"
make_path_lazyboards "${WORK}/${name}/bin/lazyboards" 1.0.0
run_installer "${name}" --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
assert_contains "${CASE_OUTPUT}" "managed externally"
assert_not_contains "${CASE_OUTPUT}" "reconcile it with"
assert_not_contains "${CASE_OUTPUT}" "! lazyboards"
# Scoped to the lazyboards repo specifically: install.sh's own #625
# ref-resolution now always probes matteobortolazzo/cenci's releases/latest
# (and .claude-plugin/marketplace.json) on every run, unrelated to whether
# lazyboards is selected — only the lazyboards-repo probe must be absent here.
assert_not_contains "${CASE_CURL_LOG}" "matteobortolazzo/lazyboards/releases/latest"
assert_not_contains "${CASE_CURL_LOG}" "releases/download"

echo "case: install lazyboards from the review only when selected"
for choice in selected skipped; do
    keys='\n'
    if [[ "${choice}" == selected ]]; then keys=' \n'; fi
    REVIEW_KEYS="${keys}" run_installer "review-${choice}" --no-build --no-login-service --no-tmux-defaults --no-host-ccline --no-host-permissions
    [[ "${CASE_EXIT}" == 0 ]]
    assert_contains "${CASE_OUTPUT}" 'Install lazyboards'
    if [[ "${choice}" == selected ]]; then
        [[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]
    else
        [[ ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
        assert_not_contains "${CASE_CURL_LOG}" "/lazyboards/releases"
    fi
done

echo "case: go install lazyboards stays in place across install, update and doctor, even with --lazyboards"
for mode in install update doctor install-explicit update-explicit; do
    name="go-${mode}"
    go_bin="${WORK}/${name}/home/go/bin/lazyboards"
    make_path_lazyboards "${go_bin}" v1.2.3
    args=(--yes --no-build)
    case "${mode}" in
        update* | doctor) args+=("${mode%-explicit}") ;;
    esac
    if [[ "${mode}" == *-explicit ]]; then args+=(--lazyboards); fi
    run_installer "${name}" "${args[@]}"
    [[ "${CASE_EXIT}" == 0 && ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
    [[ "$("${go_bin}" --version)" == "lazyboards v1.2.3" ]]
    assert_not_contains "${CASE_CURL_LOG}" "/lazyboards/releases"
    assert_not_contains "${CASE_OUTPUT}" "unmanaged lazyboards"
    assert_not_contains "${CASE_OUTPUT}" "reconcile it with"
    assert_not_contains "${CASE_OUTPUT}" "! lazyboards"
    if [[ "${mode}" == doctor || "${mode}" == *-explicit ]]; then
        assert_contains "${CASE_OUTPUT}" "managed externally"
    fi
    if [[ "${mode}" == doctor ]]; then assert_contains "${CASE_OUTPUT}" "${go_bin}"; fi
done

echo "case: a Go module in ~/.local/bin stays user-owned without the Go toolchain"
name=go-in-local-bin
make_installed_lazyboards "${WORK}/${name}/home" v1.2.3
# Go embeds tab-delimited build info directly in the executable. The mock
# PATH deliberately has no go binary, as on a host where Go was removed.
printf '\000\npath\tgithub.com/matteobortolazzo/lazyboards\nmod\tgithub.com/matteobortolazzo/lazyboards\tv1.2.3\th1:example\n' \
    >>"${WORK}/${name}/home/.local/bin/lazyboards"
run_installer "${name}" update --yes
[[ "${CASE_EXIT}" == 0 ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards v1.2.3" ]]
assert_not_contains "${CASE_CURL_LOG}" "/lazyboards/releases"
assert_not_contains "${CASE_OUTPUT}" "! lazyboards"

echo "case: a separate Go install can appear while setup or the verified download runs"
for stage in during-setup during-download; do
    home="${WORK}/${stage}/home"
    mkdir -p "${home}/.local/bin"
    cp "${WORK}/go-in-local-bin/home/.local/bin/lazyboards" "${home}/${stage}"
    run_installer "${stage}" --yes --no-build --lazyboards
    [[ "${CASE_EXIT}" == 0 ]]
    cmp "${home}/${stage}" "${home}/.local/bin/lazyboards"
    if [[ "${stage}" == during-setup ]]; then
        assert_not_contains "${CASE_CURL_LOG}" '/lazyboards/releases'
    else
        assert_contains "${CASE_CURL_LOG}" '/lazyboards/releases/download'
    fi
done

echo "case: doctor and explicit requests explain how to reach a Go install outside PATH"
for mode in doctor update; do
    name="off-path-${mode}"
    home="${WORK}/${name}/home"
    mkdir -p "${home}/.local/bin"
    cp "${WORK}/go-in-local-bin/home/.local/bin/lazyboards" "${home}/.local/bin/lazyboards"
    OMIT_LOCAL_BIN=1 run_installer "${name}" "${mode}" --yes --lazyboards
    if [[ "${mode}" == doctor ]]; then [[ "${CASE_EXIT}" == 0 ]]; else [[ "${CASE_EXIT}" == 1 ]]; fi
    assert_contains "${CASE_OUTPUT}" 'lazyboards is outside PATH'
    assert_not_contains "${CASE_CURL_LOG}" '/lazyboards/releases'
    cmp "${WORK}/go-in-local-bin/home/.local/bin/lazyboards" "${home}/.local/bin/lazyboards"
done

echo "case: a Go install outside the current PATH prevents a duplicate install"
name=go-outside-path
go_bin="${WORK}/${name}/home/go/bin/lazyboards"
make_path_lazyboards "${go_bin}" v1.2.3
OMIT_GO_BIN=1 run_installer "${name}" update --yes --lazyboards
[[ "${CASE_EXIT}" == 1 && ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
assert_contains "${CASE_OUTPUT}" 'lazyboards is outside PATH'
assert_contains "${CASE_OUTPUT}" "${CASE_HOME}/go/bin"
assert_not_contains "${CASE_CURL_LOG}" '/lazyboards/releases'

echo "case: dependency checksums do not misclassify a release built from a checkout"
name=release-build-info
make_installed_lazyboards "${WORK}/${name}/home" 1.0.0
printf '\000\npath\tgithub.com/matteobortolazzo/lazyboards\nmod\tgithub.com/matteobortolazzo/lazyboards\tv1.0.0\t\ndep\texample.org/dependency\tv1.2.3\th1:example\n' \
    >>"${WORK}/${name}/home/.local/bin/lazyboards"
run_installer "${name}" update --yes
[[ "${CASE_EXIT}" == 0 ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]
assert_contains "${CASE_CURL_LOG}" "/lazyboards/releases/download/"

echo "case: a checksum mismatch fails the step and installs nothing"
sed 's/^[0-9a-f]\{8\}/deadbeef/' "${RELEASE_DIR}/checksums.txt" >"${RELEASE_DIR}/checksums.txt.tmp"
mv "${RELEASE_DIR}/checksums.txt.tmp" "${RELEASE_DIR}/checksums.txt"
run_installer bad-checksum --yes --no-build --lazyboards
[[ "${CASE_EXIT}" -ne 0 ]]
[[ ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
assert_contains "${CASE_OUTPUT}" "checksum verification failed"
make_release "${RELEASE_DIR}"

echo "case: update refreshes an outdated installed lazyboards"
name=update-refresh
make_installed_lazyboards "${WORK}/${name}/home" 1.0.0
run_installer "${name}" update --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]
assert_contains "${CASE_OUTPUT}" "lazyboards v${FAKE_VER} installed"

echo "case: rerunning install refreshes an outdated managed lazyboards"
name=install-refresh
make_installed_lazyboards "${WORK}/${name}/home" 1.0.0
run_installer "${name}" --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]

echo "case: an active external lazyboards and an older managed copy coexist"
for mode in update doctor terminal terminal-current; do
    name="path-shadow-${mode}"
    version=1.0.0
    if [[ "${mode}" == terminal-current ]]; then version="${FAKE_VER}"; fi
    make_installed_lazyboards "${WORK}/${name}/home" "${version}"
    go_bin="${WORK}/${name}/home/go/bin/lazyboards"
    make_path_lazyboards "${go_bin}" v1.2.3
    cp "${go_bin}" "${WORK}/original-external"
    case "${mode}" in
        terminal*) TEST_COLS=32 REVIEW_KEYS='\n' run_installer "${name}" update --no-build ;;
        *) run_installer "${name}" "${mode}" --yes --no-build ;;
    esac
    [[ "${CASE_EXIT}" -eq 0 ]]
    cmp "${go_bin}" "${WORK}/original-external"
    if [[ "${mode}" == doctor ]]; then
        assert_not_contains "${CASE_CURL_LOG}" "/lazyboards/releases"
    else
        [[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards ${FAKE_VER}" ]]
    fi
    if [[ "${mode}" == terminal* ]]; then
        assert_contains "${CASE_OUTPUT}" "lazyboards · managed copy"
        if [[ "${mode}" == terminal-current ]]; then
            assert_contains "${CASE_OUTPUT}" "    v${FAKE_VER} · current"
        else
            assert_contains "${CASE_OUTPUT}" "    v${FAKE_VER} · installed"
        fi
        assert_contains "${CASE_OUTPUT}" "PATH uses an external copy."
        assert_contains "${CASE_OUTPUT}" "Update complete"
    else
        assert_contains "${CASE_OUTPUT}" "PATH uses ${go_bin} (managed externally)"
        assert_contains "${CASE_OUTPUT}" "cenci manages ${CASE_HOME}/.local/bin/lazyboards"
    fi
    assert_not_contains "${CASE_OUTPUT}" "remove the older copy"
    assert_not_contains "${CASE_OUTPUT}" "PATH resolution needs attention"
done

echo "case: a managed lazyboards with no runnable command on PATH still fails"
name=managed-outside-path
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
OMIT_LOCAL_BIN=1 run_installer "${name}" update --yes --no-build
[[ "${CASE_EXIT}" -ne 0 ]]
assert_contains "${CASE_OUTPUT}" ".local/bin is not on PATH"

echo "case: an existing lazyboards symlink is never followed or overwritten"
name=symlink-target
mkdir -p "${WORK}/${name}/home/.local/bin"
sentinel="${WORK}/${name}/sentinel"
printf 'keep-me\n' >"${sentinel}"
ln -s "${sentinel}" "${WORK}/${name}/home/.local/bin/lazyboards"
run_installer "${name}" --yes --no-build --lazyboards
[[ "${CASE_EXIT}" -ne 0 ]]
[[ "$(cat "${sentinel}")" == keep-me ]]
[[ -L "${CASE_HOME}/.local/bin/lazyboards" ]]

# Regression (#448): a symlinked ~/.local/bin/lazyboards used to be treated as
# a managed install (lazyboards_managed_binary didn't check -L), so a plain
# `update --yes` (no --lazyboards) fell through to install_lazyboards_binary,
# which then permanently hard-failed on every future update because it
# refuses to overwrite a symlinked dest. It must instead be recognized as
# external and left alone.
echo "case: update leaves a symlinked ~/.local/bin/lazyboards untouched"
name=symlink-target-update
target="${WORK}/${name}/target/lazyboards"
make_path_lazyboards "${target}" 1.0.0
mkdir -p "${WORK}/${name}/home/.local/bin"
ln -s "${target}" "${WORK}/${name}/home/.local/bin/lazyboards"
run_installer "${name}" update --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ -L "${CASE_HOME}/.local/bin/lazyboards" ]]
[[ "$(readlink "${CASE_HOME}/.local/bin/lazyboards")" == "${target}" ]]
assert_not_contains "${CASE_OUTPUT}" "unmanaged lazyboards"
assert_not_contains "${CASE_OUTPUT}" "reconcile it with"
# Scoped to the lazyboards repo specifically: install.sh's own #625
# ref-resolution now always probes matteobortolazzo/cenci's releases/latest
# (and .claude-plugin/marketplace.json) on every run, unrelated to whether
# lazyboards is selected — only the lazyboards-repo probe must be absent here.
assert_not_contains "${CASE_CURL_LOG}" "matteobortolazzo/lazyboards/releases/latest"
assert_not_contains "${CASE_CURL_LOG}" "releases/download"

echo "case: update leaves an up-to-date lazyboards alone"
name=update-current
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
run_installer "${name}" update --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "already up to date"
assert_not_contains "${CASE_CURL_LOG}" "releases/download"

echo "case: --no-lazyboards skips an installed lazyboards during update"
name=update-explicit-skip
make_installed_lazyboards "${WORK}/${name}/home" 1.0.0
run_installer "${name}" update --yes --no-build --no-lazyboards
[[ "${CASE_EXIT}" -eq 0 ]]
[[ "$("${CASE_HOME}/.local/bin/lazyboards" --version)" == "lazyboards 1.0.0" ]]
# Scoped to the lazyboards repo specifically: install.sh's own #625
# ref-resolution now always probes matteobortolazzo/cenci's releases/latest
# (and .claude-plugin/marketplace.json) on every run, unrelated to whether
# lazyboards is selected — only the lazyboards-repo probe must be absent here.
assert_not_contains "${CASE_CURL_LOG}" "matteobortolazzo/lazyboards/releases/latest"
assert_not_contains "${CASE_CURL_LOG}" "releases/download"

echo "case: update without lazyboards installed skips the step entirely"
run_installer update-absent update --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
[[ ! -e "${CASE_HOME}/.local/bin/lazyboards" ]]
# Scoped to the lazyboards repo specifically: install.sh's own #625
# ref-resolution now always probes matteobortolazzo/cenci's releases/latest
# (and .claude-plugin/marketplace.json) on every run, unrelated to whether
# lazyboards is selected — only the lazyboards-repo probe must be absent here.
assert_not_contains "${CASE_CURL_LOG}" "matteobortolazzo/lazyboards/releases/latest"

echo "case: doctor reports lazyboards state without failing when absent"
run_installer doctor-absent doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "lazyboards not installed"
assert_contains "${CASE_OUTPUT}" "install with: cenci-installer --lazyboards"
assert_contains "${CASE_OUTPUT}" "re-run the installer to create it"
assert_not_contains "${CASE_OUTPUT}" "re-run the installer to seed the default"

echo "case: doctor never hangs on a lazyboards binary that ignores --version"
name=doctor-blocking
make_blocking_lazyboards "${WORK}/${name}/home"
probe_start=${SECONDS}
run_installer "${name}" doctor
probe_elapsed=$((SECONDS - probe_start))
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "lazyboards installed"
if [[ "${probe_elapsed}" -ge 60 ]]; then
    echo "FAIL: doctor took ${probe_elapsed}s — the lazyboards version probe is unbounded again" >&2
    exit 1
fi

echo "case: install preflight labels missing launchers as created by this run, not a re-run"
run_installer preflight-hints --yes --no-build
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "cenci-installer utility — created later in this run"
assert_contains "${CASE_OUTPUT}" "cn launcher (cenci open) — created later in this run"
assert_not_contains "${CASE_OUTPUT}" "re-run the installer to create it"

echo "case: doctor reports an installed lazyboards with its version"
name=doctor-present
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
mkdir -p "${WORK}/${name}/home/.config/lazyboards"
touch "${WORK}/${name}/home/.config/lazyboards/config.yml"
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "lazyboards installed (v${FAKE_VER})"
# cenci no longer creates or expects a global board config, so doctor no
# longer announces its presence as a positive signal (#716).
assert_not_contains "${CASE_OUTPUT}" "board config"

echo "case: doctor does not warn about a missing global board config"
name=doctor-no-global-config
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_OUTPUT}" "no board config"

echo "case: doctor warns (without failing) when the installed board config still has the vulnerable Checkout PR pattern"
name=doctor-vulnerable-config
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
mkdir -p "${WORK}/${name}/home/.config/lazyboards"
cat >"${WORK}/${name}/home/.config/lazyboards/config.yml" <<'EOF'
columns:
  - name: In Review
    actions:
      W:
        name: Checkout PR
        type: shell
        scope: pr
        command: 'tmux new-window -d -n pr-{pr_number} "git fetch origin {pr_branch} && git switch {pr_branch}"'
EOF
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "Checkout PR action uses the vulnerable git fetch/git switch pattern"
assert_contains "${CASE_OUTPUT}" "update to gh pr checkout {pr_number}"

echo "case: doctor stays clean when the installed board config already uses gh pr checkout"
name=doctor-clean-config
make_installed_lazyboards "${WORK}/${name}/home" "${FAKE_VER}"
mkdir -p "${WORK}/${name}/home/.config/lazyboards"
cat >"${WORK}/${name}/home/.config/lazyboards/config.yml" <<'EOF'
columns:
  - name: In Review
    actions:
      W:
        name: Checkout PR
        type: shell
        scope: pr
        command: 'tmux new-window -d -n pr-{pr_number} "gh pr checkout {pr_number}"'
EOF
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_not_contains "${CASE_OUTPUT}" "Checkout PR action uses the vulnerable git fetch/git switch pattern"

echo "case: doctor warns about the vulnerable legacy config even when lazyboards is unmanaged (PATH-only, not cenci-installed)"
name=doctor-vulnerable-config-unmanaged
make_path_lazyboards "${WORK}/${name}/bin/lazyboards" 1.0.0
mkdir -p "${WORK}/${name}/home/.config/lazyboards"
cat >"${WORK}/${name}/home/.config/lazyboards/config.yml" <<'EOF'
columns:
  - name: In Review
    actions:
      W:
        name: Checkout PR
        type: shell
        scope: pr
        command: 'tmux new-window -d -n pr-{pr_number} "git fetch origin {pr_branch} && git switch {pr_branch}"'
EOF
run_installer "${name}" doctor
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "managed externally"
assert_contains "${CASE_OUTPUT}" "Checkout PR action uses the vulnerable git fetch/git switch pattern"
assert_contains "${CASE_OUTPUT}" "update to gh pr checkout {pr_number}"

# --- Regressions for #406 and the keymaps migration: the 5f per-repo
# `.lazyboards.yml` template must declare every binding explicitly, in
# lazyboards' `keymaps:` namespace, instead of claiming bare `- name:` entries
# "inherit" global actions (they don't — a local `columns:` list replaces the
# global list entirely, per lazyboards' documented behavior) or emitting the
# unsupported `actions:`/`columns[].actions:` blocks. Scoped to the 5f template
# region only, since "Designed" and "Implemented" legitimately appear
# elsewhere in SKILL.md's label/lifecycle tables.
SKILL_MD="${ROOT}/flow/skills/configure/SKILL.md"
LAZYBOARDS_PHASE="${ROOT}/flow/skills/configure/phases/lazyboards.md"
LAZYBOARDS_EXAMPLE="${ROOT}/flow/skills/configure/references/lazyboards-example.md"

# require_nonempty <file> <what> -- the extractions below are awk filters, so a
# wrong anchor or a missing file would otherwise yield an empty file that every
# grep -q guard and assert_not_contains passes against vacuously.
require_nonempty() {
    if [[ ! -s "$1" ]]; then
        echo "FAIL: $2 is missing or empty: $1" >&2
        exit 1
    fi
}
require_nonempty "${SKILL_MD}" "configure SKILL.md"
require_nonempty "${LAZYBOARDS_PHASE}" "configure phases/lazyboards.md (question 10 and step 5f)"
require_nonempty "${LAZYBOARDS_EXAMPLE}" "configure references/lazyboards-example.md (the generated-file example)"

# Step 5f is the last item in phases/lazyboards.md, so its region runs from the
# list item to the end of the file.
EXTRACTED_5F="${WORK}/skill-5f-template.md"
awk '/^5f\. \*\*Generate `\.lazyboards\.yml`\*\*/{f=1} f{print}' \
    "${LAZYBOARDS_PHASE}" >"${EXTRACTED_5F}"
require_nonempty "${EXTRACTED_5F}" "the 5f region of phases/lazyboards.md"

# DEDENTED_5F holds the fenced ```yaml block of the generated-file example. The
# example file fences it at column 0 (no list indent to remove), so top-level
# placement (e.g. the `keymaps:` and `cleanup:` keys) is provable rather than
# inferred from a substring. Exits at the first closing fence, so it captures
# the whole example.
DEDENTED_5F="${WORK}/skill-5f-dedented.md"
awk '/^```yaml$/{f=1;next} f && /^```$/{exit} f{print}' \
    "${LAZYBOARDS_EXAMPLE}" >"${DEDENTED_5F}"
require_nonempty "${DEDENTED_5F}" "the column-0 yaml fence of references/lazyboards-example.md"

echo "case: docs/orchestration.md's board config block matches the C/X and cleanup lines the 5f template emits"
ORCH_BLOCK="${WORK}/orchestration-board-config.yml"
awk '/^## The board config/{s=1} s && /^```yaml$/{f=1; next} f && /^```$/{exit} f{print}' \
    "${ROOT}/docs/orchestration.md" >"${ORCH_BLOCK}"
# head -1: C/X are emitted twice (keymaps.normal and keymaps.detail), so each
# grep matches two byte-identical lines — one is enough for the parity check.
C_LINE="$(grep -F 'C: { name: Claude' "${DEDENTED_5F}" | head -1)"
X_LINE="$(grep -F 'X: { name: Codex' "${DEDENTED_5F}" | head -1)"
CLEANUP_LINE="$(grep -F 'cleanup: "cenci close {number}"' "${DEDENTED_5F}")"
assert_contains "${ORCH_BLOCK}" "${C_LINE}"
assert_contains "${ORCH_BLOCK}" "${X_LINE}"
assert_contains "${ORCH_BLOCK}" "${CLEANUP_LINE}"
assert_contains "${ORCH_BLOCK}" "keymaps:"

echo "case: generated worktree actions use lazyboards' window:/cwd: fields, never a hand-written tmux call"
# lazyboards assembles the `tmux new-window` invocation itself and escapes the
# window name, the working directory, and the command as single shell tokens
# (action.TmuxNewWindow/WithDir, lazyboards v1.2.1). A template that writes the
# tmux call by hand puts the escaping of provider-derived values -- worktree
# paths, PR numbers, project subpaths -- back on the generated file, which is
# what the `-c {pr_worktree}/'apps/web-client'` spelling existed to work
# around. No generated action may assemble one.
if grep -q 'tmux new-window' "${DEDENTED_5F}"; then
    echo "FAIL: 5f template still hand-writes a tmux new-window invocation" >&2
    grep -n 'tmux new-window' "${DEDENTED_5F}" >&2
    exit 1
fi
# The monorepo project path is a plain `cwd:` segment now -- no nested POSIX
# quoting, because cwd: is escaped as one token after expansion.
assert_contains "${DEDENTED_5F}" 'cwd: "{pr_worktree}/apps/web-client"'
# The forbidden spellings must be absent from every file that can hold the
# generation text (the router, the phase and the example).
for configure_file in "${SKILL_MD}" "${LAZYBOARDS_PHASE}" "${LAZYBOARDS_EXAMPLE}"; do
    assert_not_contains "${configure_file}" "-c {pr_worktree}/'apps/web-client'"
    assert_not_contains "${configure_file}" '"cd {pr_worktree}'
done

echo "case: 5f template binds everything under \`keymaps:\`, never an actions block"
grep -q '^keymaps:$' "${DEDENTED_5F}"
# The inverse of the pre-migration assertion: neither a top-level `actions:`
# map nor a per-column `columns[].actions:` block may appear anywhere in the
# generated template.
if grep -qE '^[[:space:]]*actions:' "${DEDENTED_5F}"; then
    echo "FAIL: 5f template still emits an \`actions:\` block" >&2
    cat "${DEDENTED_5F}" >&2
    exit 1
fi
# `columns:` survives as the board layout — a bare name list.
grep -q '^columns:$' "${DEDENTED_5F}"
assert_contains "${DEDENTED_5F}" "  - name: In Review"

# extract_keymap_table <mode> [file] — prints one `keymaps.<mode>` table (a
# 2-space key under `keymaps:`), stopping at the next sibling key. Blank lines
# inside the table are skipped rather than terminating it. The file defaults to
# the example's yaml fence (DEDENTED_5F).
extract_keymap_table() {
    local mode="$1" file="${2:-${DEDENTED_5F}}"
    awk -v mode="${mode}" '
        $0 ~ "^  " mode ":[[:space:]]*$" { f=1; next }
        f && /^[[:space:]]*$/ { next }
        f && $0 !~ /^    / { exit }
        f { print }
    ' "${file}"
}

# extract_action_block <file> <key-line-regex> — prints one action's field
# block (8-space fields) out of a column overlay table, stopping at the next
# sibling key. Used to prove a field lands on the right action rather than
# merely appearing somewhere in the column.
extract_action_block() {
    awk -v key="$2" '
        $0 ~ key { f=1; next }
        f && /^[[:space:]]*$/ { next }
        f && $0 !~ /^        / { exit }
        f { print }
    ' "$1"
}

# extract_keymap_column <name> [file] — prints one `keymaps.columns.<name>`
# overlay table (a 4-space key under `keymaps.columns:`), stopping at the next
# sibling column. The name may be quoted in the template ("In Review"). The
# file defaults to the example's yaml fence (DEDENTED_5F).
extract_keymap_column() {
    local col="$1" file="${2:-${DEDENTED_5F}}"
    awk -v col="${col}" '
        $0 ~ "^    \"?" col "\"?:[[:space:]]*$" { f=1; next }
        f && /^[[:space:]]*$/ { next }
        f && $0 !~ /^      / { exit }
        f { print }
    ' "${file}"
}

echo "case: 5f template gives the New column an R (Refine) binding under keymaps.columns"
NEW_COL="${WORK}/skill-5f-col-new.md"
extract_keymap_column "New" >"${NEW_COL}"
assert_contains "${NEW_COL}" "name: Refine"
assert_contains "${NEW_COL}" 'command: "cenci run refine {number}"'
grep -q '^      R:$' "${NEW_COL}"

echo "case: 5f template gives the Refined column an I (Implement) binding"
REFINED_COL="${WORK}/skill-5f-col-refined.md"
extract_keymap_column "Refined" >"${REFINED_COL}"
assert_contains "${REFINED_COL}" "name: Implement"
assert_contains "${REFINED_COL}" 'command: "cenci run implement {number}"'

echo "case: 5f template gives the Planned column I (Implement), E (Edit plan), and V (View plan) bindings"
PLANNED_COL="${WORK}/skill-5f-col-planned.md"
extract_keymap_column "Planned" >"${PLANNED_COL}"
assert_contains "${PLANNED_COL}" "name: Implement"
assert_contains "${PLANNED_COL}" 'command: "cenci run implement {number}"'
assert_contains "${PLANNED_COL}" "name: Edit plan"
assert_contains "${PLANNED_COL}" "name: View plan"
assert_contains "${PLANNED_COL}" '.plans/{number}-*.md'
# Both open an interactive pager/editor, so they take lazyboards' own terminal
# (`terminal: true`) rather than a detached tmux window -- the same shape
# lazyboards' built-in `e` (edit card) uses, and one that needs no multiplexer.
EDIT_BLOCK="${WORK}/skill-5f-action-edit.md"
VIEW_BLOCK="${WORK}/skill-5f-action-view.md"
extract_action_block "${PLANNED_COL}" '^      E:$' >"${EDIT_BLOCK}"
extract_action_block "${PLANNED_COL}" '^      V:$' >"${VIEW_BLOCK}"
assert_contains "${EDIT_BLOCK}" "terminal: true"
assert_contains "${VIEW_BLOCK}" "terminal: true"
assert_not_contains "${EDIT_BLOCK}" "window:"
assert_not_contains "${VIEW_BLOCK}" "window:"

echo "case: 5f template always emits W (Open worktree) on In Review, with sequence keys space-separated"
IN_REVIEW_COL="${WORK}/skill-5f-col-in-review.md"
extract_keymap_column "In Review" >"${IN_REVIEW_COL}"
assert_contains "${IN_REVIEW_COL}" "name: Open worktree"
grep -q '^      W:$' "${IN_REVIEW_COL}"
# W opens a tmux window on the PR's worktree and runs nothing: `window:` is
# what makes an action open a window, `cwd:` is its start directory, and
# `command:` is optional exactly here (lazyboards runs the default shell).
W_BLOCK="${WORK}/skill-5f-action-w.md"
extract_action_block "${IN_REVIEW_COL}" '^      W:$' >"${W_BLOCK}"
assert_contains "${W_BLOCK}" 'window: "pr-{pr_number}"'
assert_contains "${W_BLOCK}" 'cwd: "{pr_worktree}"'
assert_not_contains "${W_BLOCK}" "command:"
assert_not_contains "${W_BLOCK}" "terminal:"
# Canonical, space-separated, quoted sequence keys — never the concatenated
# `Sw`/`Tw` spelling, which `keymaps:` reads as a single two-character key.
grep -q '^      "S w":$' "${IN_REVIEW_COL}"
grep -q '^      "T w":$' "${IN_REVIEW_COL}"
if grep -qE '^      (S|T)[a-z]+:' "${IN_REVIEW_COL}"; then
    echo "FAIL: In Review uses concatenated sequence keys" >&2
    cat "${IN_REVIEW_COL}" >&2
    exit 1
fi

echo "case: In Review serve actions run in a detached tmux window, test actions in the foreground terminal"
# The two long-running patterns are not interchangeable: a serve command has to
# keep running alongside the board (`window:`), a test command is watched to
# completion and then hands the board back (`terminal: true`). `window:` and
# `terminal:` are mutually exclusive at load time, so neither block may carry
# both.
SERVE_BLOCK="${WORK}/skill-5f-action-serve.md"
TEST_BLOCK="${WORK}/skill-5f-action-test.md"
extract_action_block "${IN_REVIEW_COL}" '^      "S w":$' >"${SERVE_BLOCK}"
extract_action_block "${IN_REVIEW_COL}" '^      "T w":$' >"${TEST_BLOCK}"
assert_contains "${SERVE_BLOCK}" 'window: "pr-{pr_number}"'
assert_contains "${SERVE_BLOCK}" 'cwd: "{pr_worktree}/apps/web-client"'
assert_not_contains "${SERVE_BLOCK}" "terminal:"
assert_contains "${TEST_BLOCK}" "terminal: true"
assert_contains "${TEST_BLOCK}" 'cwd: "{pr_worktree}/apps/web-client"'
assert_not_contains "${TEST_BLOCK}" "window:"
# The zero-runnable-projects fallback keeps W and adds no Checkout PR action.
assert_not_contains "${EXTRACTED_5F}" \
    'tmux new-window -d -n pr-{pr_number} "gh pr checkout {pr_number}"'
assert_not_contains "${DEDENTED_5F}" \
    'tmux new-window -d -n pr-{pr_number} "gh pr checkout {pr_number}"'

echo "case: 5f template never re-emits Designed or Implemented as generated columns"
assert_not_contains "${EXTRACTED_5F}" "- name: Designed"
assert_not_contains "${EXTRACTED_5F}" "- name: Implemented"
# The yaml template lives in references/lazyboards-example.md, not the phase
# prose, so the same absence is pinned against the example's fenced block.
assert_not_contains "${DEDENTED_5F}" "- name: Designed"
assert_not_contains "${DEDENTED_5F}" "- name: Implemented"

echo "case: 5f template emits the C/X launch actions under BOTH keymaps.normal and keymaps.detail"
NORMAL_TABLE="${WORK}/skill-5f-keymaps-normal.md"
DETAIL_TABLE="${WORK}/skill-5f-keymaps-detail.md"
extract_keymap_table "normal" >"${NORMAL_TABLE}"
extract_keymap_table "detail" >"${DETAIL_TABLE}"
# Both tables are required: board-level launchers must fire from the card list
# AND the detail panel, so `keymaps.normal` alone would silently kill these
# while the detail panel is focused.
# Long-form `cenci open --agent <agent>`, never a one-token shortcut: the
# shortcut table has exactly one home in docs (watch/README.md's CLI
# reference) and must not be copied into a generated template — the same rule
# setup-skill-content.test.sh enforces for skill content (#790, #800).
for table in "${NORMAL_TABLE}" "${DETAIL_TABLE}"; do
    assert_contains "${table}" 'C: { name: Claude, type: shell, window: "claude", focus: true, command: "cenci open --agent claude" }'
    assert_contains "${table}" 'X: { name: Codex, type: shell, window: "codex", focus: true, command: "cenci open --agent codex" }'
done

echo "case: every generated \`focus:\` sits on an action that also declares \`window:\`"
# `focus:` without `window:` is a load-time config error -- it only says which
# window to switch to. In the generated template focus only ever appears on the
# one-line board launchers, where `window:` is on the same line.
while IFS= read -r line; do
    # Comment lines explain the fields, they declare nothing.
    trimmed="${line#"${line%%[![:space:]]*}"}"
    [[ "${trimmed}" == \#* ]] && continue
    case "${line}" in
    *focus:*)
        if [[ "${line}" != *window:* ]]; then
            echo "FAIL: 5f template declares focus: without a window: -> ${line}" >&2
            exit 1
        fi
        ;;
    esac
done <"${DEDENTED_5F}"

echo "case: 5f template emits a top-level \`cleanup:\` auto-close action, outside keymaps"
grep -q '^cleanup: "cenci close {number}"$' "${DEDENTED_5F}"

echo "case: 5f offers \`lazyboards trust\` and always states the content-hash caveat"
assert_contains "${EXTRACTED_5F}" "lazyboards trust"
assert_contains "${EXTRACTED_5F}" "keyed to the file's exact"
assert_contains "${EXTRACTED_5F}" "regeneration"

echo "case: the suggest-or-skip delta reads the keymaps tables and rewrites in keymaps form"
assert_contains "${EXTRACTED_5F}" "\`keymaps.normal\`/\`keymaps.detail\`/\`keymaps.columns.<name>\`"
assert_contains "${EXTRACTED_5F}" "Both rewrite paths always emit \`keymaps:\` form"

echo "case: the .lazyboards.yml file-exists conflict check fires unconditionally regardless of prior lazyboards.enabled state"
assert_contains "${EXTRACTED_5F}" \
    "**unconditionally** whenever \`.lazyboards.yml\` already exists at the repo"
assert_contains "${EXTRACTED_5F}" \
    "regardless of any prior \`lazyboards.enabled\` state recorded in"

echo "case: 5f's recommended action set includes the top-level C/X actions and cleanup"
assert_contains "${EXTRACTED_5F}" \
    "board-level \`C\`/\`X\` launch actions and \`cleanup: \"cenci close {number}\"\`"

echo "case: 5f only runs on an in-session Yes answer to question 10, not a stale lazyboards.enabled flag"
Q10_REGION="${WORK}/skill-q10-region.md"
# Question 10 runs from its heading to the next `### ` heading (step 5f's own
# heading follows it in phases/lazyboards.md).
awk '/^### Board Config \(lazyboards\)$/{f=1; next} f && /^### /{exit} f{print}' \
    "${LAZYBOARDS_PHASE}" >"${Q10_REGION}"
require_nonempty "${Q10_REGION}" "the question 10 region of phases/lazyboards.md"
assert_contains "${Q10_REGION}" "recorded from a prior run"
assert_contains "${Q10_REGION}" "never authorizes silently regenerating"
assert_contains "${EXTRACTED_5F}" "question 10 was asked and answered Yes"
assert_contains "${EXTRACTED_5F}" "in this session"

echo "case: key assignment uses canonical space-separated sequences and honors lazyboards' reserved keys"
assert_contains "${Q10_REGION}" 'space-separated form and quoted'
assert_contains "${Q10_REGION}" "\`\"S b\"\`"
assert_contains "${Q10_REGION}" "\`\"T b\"\`"
# The prefix rule is a load-time config error over the fully resolved
# namespace (built-in defaults included), not a dispatch-order quirk.
assert_contains "${Q10_REGION}" "load-time config error"
assert_contains "${Q10_REGION}" "built-in defaults"
# ctrl+c may never be bound *or* unbound.
assert_contains "${Q10_REGION}" "Never bind or unbind \`ctrl+c\`"

# --- #1647: the New-column `M` (Refine in Claude) board action. It must be
# declared identically in the three places that hold the board recipe: the
# generated-file example, this repo's own .lazyboards.yml and the recipe in
# docs/orchestration.md (ORCH_BLOCK above).
REPO_BOARD="${ROOT}/.lazyboards.yml"
require_nonempty "${REPO_BOARD}" "the repo's own .lazyboards.yml"
require_nonempty "${ORCH_BLOCK}" "the yaml fence of docs/orchestration.md's board config section"

# assert_line <file> <exact-line> — whole-line match (grep -Fx), so a longer
# line that merely starts with the expected text cannot satisfy it. Needed for
# `name: Refine`, which is a prefix of `name: Refine in Claude`.
assert_line() {
    local file="$1" line="$2"
    if ! grep -Fxq -- "${line}" "${file}"; then
        echo "FAIL: expected the exact line '${line}' in ${file}" >&2
        sed -n '1,80p' "${file}" >&2
        exit 1
    fi
}

# A key `M`, or a sequence key starting `M ` (a bare M would be a load-time
# prefix error against it), at any depth.
M_BINDING_RE='^[[:space:]]+["'"'"']?M[ "'"'"':]'

# assert_no_m_binding <file> <what> — the file holds no M binding.
assert_no_m_binding() {
    if grep -qE "${M_BINDING_RE}" "$1"; then
        echo "FAIL: unexpected M binding in $2" >&2
        grep -nE "${M_BINDING_RE}" "$1" >&2
        exit 1
    fi
}

M_COMMAND_LINE="        command: 'cenci run refine {number} --agent claude --remote-control; s=\$?; echo \"Press Enter to return to the board\"; read -r answer; exit \"\$s\"'"

# The three sources, as "label|file" pairs consumed by the loops below.
BOARD_SOURCES=("example|${DEDENTED_5F}" "repo|${REPO_BOARD}" "orchestration|${ORCH_BLOCK}")

echo "case: every board recipe declares New M as 'Refine in Claude', a terminal action that pauses for Enter and keeps cenci run's exit status"
for source in "${BOARD_SOURCES[@]}"; do
    label="${source%%|*}"
    file="${source#*|}"
    new_col="${WORK}/m-${label}-new.md"
    m_block="${WORK}/m-${label}-block.md"
    extract_keymap_column "New" "${file}" >"${new_col}"
    require_nonempty "${new_col}" "${label}: keymaps.columns.New"
    assert_line "${new_col}" '      M:'
    extract_action_block "${new_col}" '^      M:$' >"${m_block}"
    require_nonempty "${m_block}" "${label}: the New M action block"
    assert_line "${m_block}" '        name: Refine in Claude'
    assert_line "${m_block}" '        type: shell'
    assert_line "${m_block}" '        terminal: true'
    # window:/focus: are load-time errors with terminal:; scope: board would
    # hide the action on a selected card.
    assert_not_contains "${m_block}" "window:"
    assert_not_contains "${m_block}" "focus:"
    assert_not_contains "${m_block}" "scope:"
    # The block is exactly these four fields -- nothing smuggled in beside them.
    [[ "$(wc -l <"${m_block}")" -eq 4 ]]
    # The command: flags after the positional, then the Enter prompt, then the
    # preserved exit status. Pinned as one exact line and as its parts so a
    # failure names the piece that drifted.
    assert_line "${m_block}" "${M_COMMAND_LINE}"
    assert_contains "${m_block}" 'cenci run refine {number} --agent claude --remote-control;'
    assert_contains "${m_block}" 's=$?;'
    assert_contains "${m_block}" 'echo "Press Enter to return to the board";'
    assert_contains "${m_block}" 'read -r answer;'
    # shellcheck disable=SC2016 # literal `exit "$s"` we grep for in the generated block, not expanded here
    assert_contains "${m_block}" 'exit "$s"'
    # M follows R under New.
    r_line="$(grep -n '^      R:$' "${new_col}" | cut -d: -f1)"
    m_line="$(grep -n '^      M:$' "${new_col}" | cut -d: -f1)"
    [[ "${m_line}" -gt "${r_line}" ]]
done

echo "case: the M action is byte-identical across the example, .lazyboards.yml and the orchestration recipe"
for label in repo orchestration; do
    if ! cmp -s "${WORK}/m-example-block.md" "${WORK}/m-${label}-block.md"; then
        echo "FAIL: the New M block differs between the example and ${label}" >&2
        diff "${WORK}/m-example-block.md" "${WORK}/m-${label}-block.md" >&2 || true
        exit 1
    fi
done

echo "case: the New R (Refine) action keeps its exact block in all three places"
# `name: Refine` is a prefix of `name: Refine in Claude`, so a substring check
# would pass whether or not R changed; compare R's whole block instead.
R_EXPECTED="${WORK}/m-r-expected.md"
printf '%s\n' '        name: Refine' '        type: shell' '        command: "cenci run refine {number}"' >"${R_EXPECTED}"
for source in "${BOARD_SOURCES[@]}"; do
    label="${source%%|*}"
    r_block="${WORK}/m-${label}-r-block.md"
    extract_action_block "${WORK}/m-${label}-new.md" '^      R:$' >"${r_block}"
    require_nonempty "${r_block}" "${label}: the New R action block"
    if ! cmp -s "${R_EXPECTED}" "${r_block}"; then
        echo "FAIL: the New R block changed in ${label}" >&2
        diff "${R_EXPECTED}" "${r_block}" >&2 || true
        exit 1
    fi
done

echo "case: Refined and Planned keep their I (Implement) action, in the example and .lazyboards.yml"
# docs/orchestration.md's recipe carries only the New overlay (the Refined and
# Planned I actions stay described in its prose), so it is not part of this loop.
I_EXPECTED="${WORK}/m-i-expected.md"
printf '%s\n' '        name: Implement' '        type: shell' '        command: "cenci run implement {number}"' >"${I_EXPECTED}"
for source in "example|${DEDENTED_5F}" "repo|${REPO_BOARD}"; do
    label="${source%%|*}"
    file="${source#*|}"
    for col in Refined Planned; do
        i_block="${WORK}/m-${label}-${col}-i-block.md"
        extract_keymap_column "${col}" "${file}" >"${WORK}/m-${label}-${col}.md"
        require_nonempty "${WORK}/m-${label}-${col}.md" "${label}: keymaps.columns.${col}"
        extract_action_block "${WORK}/m-${label}-${col}.md" '^      I:$' >"${i_block}"
        require_nonempty "${i_block}" "${label}: the ${col} I action block"
        if ! cmp -s "${I_EXPECTED}" "${i_block}"; then
            echo "FAIL: the ${col} I block changed in ${label}" >&2
            diff "${I_EXPECTED}" "${i_block}" >&2 || true
            exit 1
        fi
    done
done

echo "case: no M binding appears in any other column, in keymaps.normal or in keymaps.detail"
for source in "${BOARD_SOURCES[@]}"; do
    label="${source%%|*}"
    file="${source#*|}"
    for mode in normal detail; do
        mode_table="${WORK}/m-${label}-${mode}.md"
        extract_keymap_table "${mode}" "${file}" >"${mode_table}"
        require_nonempty "${mode_table}" "${label}: keymaps.${mode}"
        assert_no_m_binding "${mode_table}" "${label} keymaps.${mode}"
    done
    # The two other-column checks run only where the file declares the column;
    # the orchestration recipe declares New alone.
    if [[ "${label}" != orchestration ]]; then
        for col in Refined Planned "In Review"; do
            other_col="${WORK}/m-${label}-other.md"
            extract_keymap_column "${col}" "${file}" >"${other_col}"
            require_nonempty "${other_col}" "${label}: keymaps.columns.${col}"
            assert_no_m_binding "${other_col}" "${label} column ${col}"
        done
    fi
    # Exactly one M key in the whole file, and it is the New one proven above.
    m_count="$(grep -cE "${M_BINDING_RE}" "${file}" || true)"
    [[ "${m_count}" -eq 1 ]]
done

echo "case: question 10 lists every generated key including M"
# shellcheck disable=SC2016 # literal backticked key list asserted in the question text, not expanded
assert_contains "${Q10_REGION}" '`R M I E V W C X S T`'

echo "case: the existing trust-after-rewrite rule, which the M rewrite relies on, still re-runs the trust sub-step because the file's bytes changed"
# EXTRACTED_5F is hard-wrapped, so flatten it before matching a sentence.
FLAT_5F="${WORK}/skill-5f-flat.md"
tr '\n' ' ' <"${EXTRACTED_5F}" | tr -s ' ' >"${FLAT_5F}"
require_nonempty "${FLAT_5F}" "the flattened 5f region"
assert_contains "${FLAT_5F}" 'Whenever this branch **rewrote** the file (case 3), run the trust sub-step above as well'
assert_contains "${FLAT_5F}" 'any trust previously granted for it is void'

echo "passed: opt-in install, explicit update skip, checksum gate, doctor, board-config drift guard, safe board actions"
