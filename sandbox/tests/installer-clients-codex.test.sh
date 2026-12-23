#!/usr/bin/env bash
# Codex-only installer cases, including the idle-process drift case. Cross-client cases stay in installer-clients.test.sh.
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

echo "installer-clients-codex.test.sh"

echo "case: Codex-only installs every component without invoking or recommending Claude"
run_case codex codex
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" "codex plugin add cenci@cenci"
assert_contains "${CASE_CALLS}" "codex plugin add cenci-watch@cenci"
assert_contains "${CASE_CALLS}" "codex plugin add cenci-sandbox@cenci"
assert_contains "${CASE_OUTPUT}" "cn xl|xt|xa|xs"
assert_not_contains "${CASE_OUTPUT}" "cn ch|cs|co|cf"
assert_not_contains "${CASE_OUTPUT}" "/cenci:configure"
[[ -L "${CASE_HOME}/.local/bin/cn" ]]
[[ ! -e "${CASE_HOME}/.local/bin/cenci-sand" ]]
[[ ! -e "${CASE_HOME}/.local/bin/sb" ]]
[[ ! -e "${CASE_HOME}/.local/bin/codex-sand" ]]
assert_cenci_installer_utility

echo "case: Codex-only image build runs 'cenci sandbox build' via the cached binary"
prepare_cache_cenci "${WORK}/codex-build/home" codex
run_case codex-build codex --build
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "sandbox image built"
assert_contains "${CASE_CALLS}" "cenci sandbox build"
assert_not_contains "${CASE_CALLS}" "--agents"

seed_codex_hook() {
    local name="$1" plugin="$2" base="${3:-${WORK}/$1/home/.codex}"
    PINNED_HOOK="${base}/plugins/cache/cenci/${plugin}/0.9.0/codex/trusted.sh"
    mkdir -p "${PINNED_HOOK%/*}"
    printf '%s\n' '#!/bin/sh' 'echo original-hook' >"${PINNED_HOOK}"
    chmod +x "${PINNED_HOOK}"
    printf '{}\n' >"${PINNED_HOOK%/*}/hooks.json"
    printf 'watch/v0.9.0' >"${WORK}/${name}/codex-marketplace"
    : >"${WORK}/${name}/codex-installed-${plugin}"
}

echo "case: installed Codex plugins are protected even when the cache path is unavailable"
name=codex-hook-listed-only
mkdir -p "${WORK}/${name}"
: >"${WORK}/${name}/codex-installed-cenci-watch"
TEST_CODEX_HOME="${WORK}/${name}/other" TEST_CODEX_PS=running run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" 'Codex is running'
assert_not_contains "${CASE_CALLS}" 'plugin marketplace add'
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: the Codex refusal names each blocking process and the exact kill command (#2005, #2007)"
name=codex-refusal-names-one
seed_codex_hook "${name}" cenci-watch
TEST_CODEX_PS=running run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" 'Codex is running (PID 101 codex)'
# shellcheck disable=SC2016  # literal backticks in the expected message
assert_contains "${CASE_OUTPUT}" 'run `kill 101`'
assert_not_contains "${CASE_OUTPUT}" 'app-server daemon stop'
assert_not_contains "${CASE_OUTPUT}" 'app-server daemon start'
assert_contains "${CASE_OUTPUT}" 'Close Codex and any shared app-server, then rerun cenci update from a separate terminal'

echo "case: the Codex refusal lists every matching process by name only, skipping zombies and non-Codex names (#2005)"
name=codex-refusal-names-many
seed_codex_hook "${name}" cenci-watch
TEST_CODEX_PS=multi run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" 'Codex is running (PID 201 codex, PID 202 Codex, PID 203 codex-x86_64-un)'
assert_not_contains "${CASE_OUTPUT}" 'PID 204'
assert_not_contains "${CASE_OUTPUT}" 'PID 205'
assert_not_contains "${CASE_OUTPUT}" '/opt/'
assert_not_contains "${CASE_OUTPUT}" 'MacOS'
# shellcheck disable=SC2016  # literal backticks in the expected message
assert_contains "${CASE_OUTPUT}" 'run `kill 201 202 203`'
assert_not_contains "${CASE_OUTPUT}" 'app-server daemon stop'
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: a malformed ps row after a Codex match still refuses as running, naming the match (#2005)"
name=codex-refusal-match-then-malformed
seed_codex_hook "${name}" cenci-watch
TEST_CODEX_PS=match-then-malformed run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" 'Codex is running (PID 206 codex)'
assert_not_contains "${CASE_OUTPUT}" 'cannot verify whether hooks are in use'
assert_not_contains "${CASE_CALLS}" 'plugin add '

# Offer to stop the blocking Codex processes (#2007). The ps fake lists real
# sleep processes the test started, so the installer's real SIGTERM is what
# empties the listing. Each is double-forked so it is reparented and reaped when
# it dies, and a pid the fake lists can never be one this suite did not start.
LIVE_PIDS=""
trap 'kill -KILL ${LIVE_PIDS} 2>/dev/null || true; rm -rf "${WORK}"' EXIT

# start_live <file> <name> [<uid>] [ignore-term] appends a live row and sets STARTED_PID.
start_live() {
    local file="$1" label="$2" uid="${3:-${EUID}}" ignore_term="${4:-}" pidfile="${WORK}/live-pid"
    if [[ -n "${ignore_term}" ]]; then
        # shellcheck disable=SC2217  # stdin from /dev/null keeps the sleep off the test pty
        (trap '' TERM; sleep 120 </dev/null >/dev/null 2>&1 & echo $! >"${pidfile}")
    else
        # shellcheck disable=SC2217  # stdin from /dev/null keeps the sleep off the test pty
        (sleep 120 </dev/null >/dev/null 2>&1 & echo $! >"${pidfile}")
    fi
    STARTED_PID="$(<"${pidfile}")"
    LIVE_PIDS+=" ${STARTED_PID}"
    printf '%s %s %s\n' "${STARTED_PID}" "${label}" "${uid}" >>"${file}"
}

assert_alive() { kill -0 "$1" 2>/dev/null || { echo "FAIL: pid $1 should still be running" >&2; exit 1; }; }
assert_gone() { if kill -0 "$1" 2>/dev/null; then echo "FAIL: pid $1 should have stopped" >&2; exit 1; fi; }

echo "case: answering y stops exactly the listed same-user Codex processes with SIGTERM, then the update continues (#2007)"
name=codex-stop-yes
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; first="${STARTED_PID}"
start_live "${live}" Codex; second="${STARTED_PID}"
start_live "${live}" codex-helper; helper="${STARTED_PID}"
start_live "${live}" codex "$((EUID + 1))"; other_user="${STARTED_PID}"
TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_TTY_KEYS='y\n' run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_TTY}" "Codex is running (PID ${first} codex, PID ${second} Codex)."
assert_contains "${CASE_TTY}" 'Stop these Codex processes now? [y/N]'
assert_gone "${first}"
assert_gone "${second}"
assert_alive "${helper}"
assert_alive "${other_user}"
assert_contains "${CASE_CALLS}" 'codex plugin add cenci-watch@cenci'

for answer in 'n\n' '\n'; do
    echo "case: answering '${answer}' kills nothing and refuses with the kill command (#2007)"
    name="codex-stop-decline-${#answer}"
    seed_codex_hook "${name}" cenci-watch
    live="${WORK}/${name}/live"
    start_live "${live}" codex; first="${STARTED_PID}"
    start_live "${live}" codex; second="${STARTED_PID}"
    TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_TTY_KEYS="${answer}" run_case "${name}" codex --no-build update
    [[ "${CASE_EXIT}" -eq 1 ]]
    assert_contains "${CASE_TTY}" 'Stop these Codex processes now? [y/N]'
    assert_contains "${CASE_OUTPUT}" "Codex is running (PID ${first} codex, PID ${second} codex)"
    assert_contains "${CASE_OUTPUT}" "run \`kill ${first} ${second}\`"
    assert_contains "${CASE_OUTPUT}" 'Close Codex and any shared app-server, then rerun cenci update from a separate terminal'
    assert_not_contains "${CASE_OUTPUT}" 'app-server daemon stop'
    assert_alive "${first}"
    assert_alive "${second}"
    assert_not_contains "${CASE_CALLS}" 'plugin add '
done

echo "case: --yes never kills and never prompts, even though the default answer is a refusal (#2007)"
name=codex-stop-assume-yes
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; first="${STARTED_PID}"
TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "run \`kill ${first}\`"
assert_not_contains "${CASE_OUTPUT}" 'Stop these Codex processes'
assert_alive "${first}"
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: a run with no terminal and no --yes never kills and refuses (#2007)"
if command -v setsid >/dev/null 2>&1; then
    name=codex-stop-no-tty
    seed_codex_hook "${name}" cenci-watch
    live="${WORK}/${name}/live"
    start_live "${live}" codex; first="${STARTED_PID}"
    TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_NO_TTY=1 run_case "${name}" codex --no-build update
    [[ "${CASE_EXIT}" -eq 1 ]]
    assert_contains "${CASE_OUTPUT}" "run \`kill ${first}\`"
    assert_alive "${first}"
    assert_not_contains "${CASE_CALLS}" 'plugin add '
else
    echo "skipped: setsid is not installed"
fi

echo "case: a process that survives SIGTERM leads to the refusal and is never sent SIGKILL (#2007)"
name=codex-stop-survivor
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; obedient="${STARTED_PID}"
start_live "${live}" codex "${EUID}" ignore-term; stubborn="${STARTED_PID}"
TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_CODEX_STOP_POLLS=3 TEST_TTY_KEYS='y\n' run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_contains "${CASE_OUTPUT}" "Codex is running (PID ${stubborn} codex)"
assert_contains "${CASE_OUTPUT}" "run \`kill ${stubborn}\`"
assert_not_contains "${CASE_OUTPUT}" "PID ${obedient}"
assert_gone "${obedient}"
assert_alive "${stubborn}"
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: an update running inside a listed Codex process is never offered a stop, even with y typed (#2007)"
name=codex-stop-ancestor
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; parent="${STARTED_PID}"
start_live "${live}" codex; sibling="${STARTED_PID}"
TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_CODEX_ANCESTOR="${parent}" TEST_TTY_KEYS='y\n' run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_not_contains "${CASE_TTY}" 'Stop these Codex processes'
assert_contains "${CASE_OUTPUT}" "Codex is running (PID ${parent} codex, PID ${sibling} codex)"
assert_contains "${CASE_OUTPUT}" 'running inside Codex'
assert_contains "${CASE_OUTPUT}" 'rerun cenci update from a separate terminal'
assert_alive "${parent}"
assert_alive "${sibling}"
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: an unreadable parent chain fails safe: no prompt, nothing killed, refusal (#2007)"
name=codex-stop-ppid-unknown
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; first="${STARTED_PID}"
TEST_CODEX_PS=live TEST_CODEX_LIVE_FILE="${live}" TEST_CODEX_PPID_FAIL=1 TEST_TTY_KEYS='y\n' run_case "${name}" codex --no-build update
[[ "${CASE_EXIT}" -eq 1 ]]
assert_not_contains "${CASE_TTY}" 'Stop these Codex processes'
assert_contains "${CASE_OUTPUT}" "Codex is running (PID ${first} codex)"
assert_contains "${CASE_OUTPUT}" 'could not check whether it is running inside Codex'
assert_alive "${first}"
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: a pid whose name changed before the kill is not signalled (#2007)"
name=codex-stop-renamed
seed_codex_hook "${name}" cenci-watch
live="${WORK}/${name}/live"
start_live "${live}" codex; reused="${STARTED_PID}"
TEST_CODEX_PS=live-renamed TEST_CODEX_LIVE_FILE="${live}" TEST_CODEX_PS_STATE="${WORK}/${name}/ps-state" TEST_TTY_KEYS='y\n' run_case "${name}" codex --no-build update
assert_alive "${reused}"
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" 'codex plugin add cenci-watch@cenci'

echo "case: a cached hook in a custom CODEX_HOME is protected even without the marketplace listing or hook manifest"
name=codex-hook-orphan
custom="${WORK}/${name}/Codex Home"
seed_codex_hook "${name}" cenci-watch "${custom}"
mv "${WORK}/${name}/codex-installed-cenci-watch" "${WORK}/${name}/unlisted"
mv "${PINNED_HOOK%/*}/hooks.json" "${WORK}/${name}/old-manifest"
TEST_CODEX_HOME="${custom}" TEST_CODEX_PS=running run_case "${name}" codex --no-build update --only cenci-watch
[[ "${CASE_EXIT}" -eq 1 && -x "${PINNED_HOOK}" && "$("${PINNED_HOOK}")" = original-hook ]]
assert_not_contains "${CASE_CALLS}" 'plugin marketplace remove'
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: re-running install also protects existing hook paths"
seed_codex_hook codex-hook-reinstall cenci-watch
TEST_CODEX_PS=running run_case codex-hook-reinstall codex
[[ "${CASE_EXIT}" -eq 1 && -x "${PINNED_HOOK}" ]]
assert_not_contains "${CASE_CALLS}" 'plugin add '

echo "case: recheck immediately before replacement if Codex starts during the update"
for mode in late later; do
    name="codex-hook-${mode}"
    seed_codex_hook "${name}" cenci-watch
    if [[ "${mode}" = late ]]; then
        mv "${WORK}/${name}/codex-installed-cenci-watch" "${WORK}/${name}/unlisted"
    fi
    TEST_CODEX_PS="${mode}" run_case "${name}" codex --no-build update
    [[ "${CASE_EXIT}" -eq 1 && -x "${PINNED_HOOK}" ]]
    assert_contains "${CASE_CALLS}" 'codex plugin marketplace add '
    assert_not_contains "${CASE_CALLS}" 'codex plugin add cenci-watch@cenci'
    assert_not_contains "${CASE_CALLS}" 'cenci daemon restart'
done

echo "case: idle replacement, first install and a selection that omits the cached hook still work"
seed_codex_hook codex-hook-idle cenci-watch
run_case codex-hook-idle codex --no-build update
[[ "${CASE_EXIT}" -eq 0 && ! -e "${PINNED_HOOK}" ]]
assert_contains "${CASE_CALLS}" 'codex plugin add cenci-watch@cenci'
# prepare_bootstrap_cenci pre-creates a Watch binary cache in the fixture's
# default home. Point the client at a truly empty cache for first install.
TEST_CODEX_HOME="${WORK}/codex-hook-first/fresh" TEST_CODEX_PS=running run_case codex-hook-first codex
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_CALLS}" 'codex plugin add cenci@cenci'
custom="${WORK}/codex-hook-subset/selected"
seed_codex_hook codex-hook-subset cenci "${custom}"
TEST_CODEX_HOME="${custom}" TEST_CODEX_PS=running run_case codex-hook-subset codex --no-build update --only=cenci-watch
[[ "${CASE_EXIT}" -eq 0 && -x "${PINNED_HOOK}" ]]
assert_not_contains "${CASE_CALLS}" 'codex plugin add cenci@cenci'
assert_contains "${CASE_CALLS}" 'codex plugin add cenci-watch@cenci'

# The installer's idle check (install/lib/client-detect.sh) and the launcher's
# refresh guard in the Go engine each list the Codex process names that block a
# plugin replacement. Only those names must agree; the ps flags legitimately
# differ (the installer scans every user's rows, the guard filters to $EUID).
# The module puts the alternatives on the line after the marker below, engine.go
# on the marker's own line.
# shellcheck disable=SC2016 # the marker is literal shell text in the sources, not an expansion here
CODEX_IDLE_MARKER='case "${comm##*/}" in'

# codex_idle_names <file> prints the process-name alternatives that follow the
# marker, whitespace removed, or fails naming the file when none are found, so
# two empty extractions can never compare equal.
codex_idle_names() {
    local file="$1" names
    names="$(awk -v marker="${CODEX_IDLE_MARKER}" '
        pending { sub(/\).*/, ""); gsub(/[[:space:]]/, ""); print; exit }
        {
            at = index($0, marker)
            if (!at) next
            rest = substr($0, at + length(marker))
            if (rest ~ /[^[:space:]]/) { sub(/\).*/, "", rest); gsub(/[[:space:]]/, "", rest); print rest; exit }
            pending = 1
        }' "${file}")" || return 1
    if [[ -z "${names}" ]]; then
        echo "FAIL: no Codex process-name alternatives found in ${file}" >&2
        return 1
    fi
    printf '%s\n' "${names}"
}

# codex_idle_names_match <a> <b> fails with both lists in the message when they differ.
codex_idle_names_match() {
    if [[ "$1" != "$2" ]]; then
        echo "FAIL: Codex idle-check process names drifted: $1 != $2" >&2
        return 1
    fi
}

echo "case: the Codex idle check names the same processes in install/lib/client-detect.sh and in the launcher's refresh guard"
CODEX_IDLE_INSTALL="$(codex_idle_names "${ROOT}/install/lib/client-detect.sh")" || exit 1
CODEX_IDLE_ENGINE="$(codex_idle_names "${ROOT}/watch/internal/sandbox/launcher/engine.go")" || exit 1
codex_idle_names_match "${CODEX_IDLE_INSTALL}" "${CODEX_IDLE_ENGINE}" || exit 1
# Positive control: both source layouts, with different spacing, extract to the
# same list, so a pass above means equal lists and not an extractor that reads
# only one layout.
CODEX_IDLE_LIST='codex|Codex|codex-x86_64-*|codex-aarch64-*|codex-arm64-*|codex-x64-*'
printf '\t%s\n\t%s)\n\t\tdie x\n' "${CODEX_IDLE_MARKER}" "codex | Codex | codex-x86_64-* | codex-aarch64-* | codex-arm64-* | codex-x64-*" >"${WORK}/codex-idle-next-line.sh"
printf 'x; %s codex|Codex|codex-x86_64-*|codex-aarch64-*|codex-arm64-*|codex-x64-*) exit 75 ;; esac\n' "${CODEX_IDLE_MARKER}" >"${WORK}/codex-idle-same-line.go"
for layout in codex-idle-next-line.sh codex-idle-same-line.go; do
    names="$(codex_idle_names "${WORK}/${layout}")" || exit 1
    if [[ "${names}" != "${CODEX_IDLE_LIST}" ]]; then
        echo "FAIL: ${layout} extracted '${names}', want '${CODEX_IDLE_LIST}'" >&2
        exit 1
    fi
done
codex_idle_names_match "$(codex_idle_names "${WORK}/codex-idle-next-line.sh")" "$(codex_idle_names "${WORK}/codex-idle-same-line.go")" || exit 1
# Negative control (empty extraction): a file with no marker, and a marker with
# no alternatives, must fail the extraction and name the file.
printf 'no process-name match here\n' >"${WORK}/codex-idle-no-marker.sh"
printf '%s\n\t)\n' "${CODEX_IDLE_MARKER}" >"${WORK}/codex-idle-no-names.sh"
for empty in codex-idle-no-marker.sh codex-idle-no-names.sh; do
    if empty_out="$(codex_idle_names "${WORK}/${empty}" 2>&1)"; then
        echo "FAIL: extracting from ${empty} must fail, got '${empty_out}'" >&2
        exit 1
    fi
    printf '%s\n' "${empty_out}" >"${WORK}/${empty}.err"
    assert_contains "${WORK}/${empty}.err" "FAIL: no Codex process-name alternatives found in ${WORK}/${empty}"
done
# Negative control (drift): dropping one alternative from the install.sh list
# must be reported as a mismatch.
CODEX_IDLE_DRIFTED="${CODEX_IDLE_INSTALL/|Codex|/|}"
if [[ "${CODEX_IDLE_DRIFTED}" = "${CODEX_IDLE_INSTALL}" ]]; then
    echo "FAIL: the drift control could not remove an alternative from '${CODEX_IDLE_INSTALL}'" >&2
    exit 1
fi
if drift_out="$(codex_idle_names_match "${CODEX_IDLE_DRIFTED}" "${CODEX_IDLE_ENGINE}" 2>&1)"; then
    echo "FAIL: a list missing an alternative must not match '${CODEX_IDLE_ENGINE}'" >&2
    exit 1
fi
printf '%s\n' "${drift_out}" >"${WORK}/codex-idle-drift.err"
assert_contains "${WORK}/codex-idle-drift.err" "FAIL: Codex idle-check process names drifted: ${CODEX_IDLE_DRIFTED} != ${CODEX_IDLE_ENGINE}"

echo "case: updating an existing Codex install reports each plugin as updated and confirms it"
mkdir -p "${WORK}/codex-update-listed"
printf 'watch/v0.9.0' >"${WORK}/codex-update-listed/codex-marketplace"
for p in cenci cenci-watch cenci-sandbox; do : >"${WORK}/codex-update-listed/codex-installed-${p}"; done
run_case codex-update-listed codex --no-build update
[[ "${CASE_EXIT}" -eq 0 ]]
for p in cenci cenci-watch cenci-sandbox; do
    assert_contains "${CASE_OUTPUT}" "✓ Codex: ${p} updated"
    assert_not_contains "${CASE_OUTPUT}" "Codex: ${p} installed"
done
assert_not_contains "${CASE_OUTPUT}" "could not confirm"

echo "case: the bare 'installed' lines older Codex releases print are still recognized"
TEST_CODEX_LIST_FORMAT=legacy run_case codex-legacy-list codex
[[ "${CASE_EXIT}" -eq 0 ]]
assert_contains "${CASE_OUTPUT}" "✓ Codex: cenci-watch installed"
assert_not_contains "${CASE_OUTPUT}" "could not confirm"
invoke_doctor codex-legacy-list
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "✓ Codex: cenci-watch"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex: cenci-watch not installed"

echo "case: doctor separates clients, components, launchers, and image readiness"
run_doctor_case doctor-codex codex
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Required platform dependencies"
assert_contains "${DOCTOR_OUTPUT}" "Supported clients (at least one required)"
assert_contains "${DOCTOR_OUTPUT}" "Installed stack components"
assert_contains "${DOCTOR_OUTPUT}" "Launchers and container image"
assert_contains "${DOCTOR_OUTPUT}" "cn launcher (cenci open)"
assert_not_contains "${DOCTOR_OUTPUT}" "cenci-sand launcher"
assert_contains "${DOCTOR_OUTPUT}" "Codex: cenci"
assert_contains "${DOCTOR_OUTPUT}" "cenci-installer utility"
assert_contains "${DOCTOR_OUTPUT}" "cenci daemon"
assert_not_contains "${DOCTOR_OUTPUT}" "binary not found yet"
# #1213: doctor reports Codex hook protection as unverified and never as active.
assert_contains "${DOCTOR_OUTPUT}" "hook protection is not verified by doctor"
assert_contains "${DOCTOR_OUTPUT}" "inactive protection"
assert_contains "${DOCTOR_OUTPUT}" "review them with /hooks"
assert_contains "${DOCTOR_OUTPUT}" "implement, address-review, refactor, ci-repair, babysit-attention, refine, configure, maintain, sync and babysit's arm step run a guard canary"
assert_not_contains "${DOCTOR_OUTPUT}" "not yet covered"
assert_not_contains "${DOCTOR_OUTPUT}" "mutating Codex workflows run a guard canary"
assert_contains "${DOCTOR_OUTPUT}" "hook trust bypassed by launcher (explicit flag)"
assert_contains "${DOCTOR_OUTPUT}" "cenci never changes trust"
assert_not_contains "${DOCTOR_OUTPUT}" "supports cenci hooks"
# The "Neutral project config: <path>" line echoes the checkout path, which can
# itself contain "trusted" (e.g. a worktree named after an untrusted-store ticket),
# so the wording check must not see it.
DOCTOR_OUTPUT_NO_PATHS="${DOCTOR_OUTPUT}.no-paths"
# grep exits 1 when no line is left, which is fine; exit 2 is a read error.
grep -v 'Neutral project config:' "${DOCTOR_OUTPUT}" > "${DOCTOR_OUTPUT_NO_PATHS}" || [[ $? -eq 1 ]]
assert_not_contains "${DOCTOR_OUTPUT_NO_PATHS}" "trusted"
assert_not_contains "${DOCTOR_OUTPUT}" "protection active"

echo "case: doctor reports the Codex workflow runtime separately from plugin installation, ok with Node 18+ on PATH (#1233)"
run_doctor_case_with_node doctor-codex-node-ok codex v20.11.0
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node 20.11.0 on PATH"
assert_contains "${DOCTOR_OUTPUT}" "Codex: cenci"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable"

echo "case: doctor warns, without failing, when Node is absent from PATH (plugin installed, runtime not executable) (#1233)"
run_doctor_case_with_node doctor-codex-node-absent codex absent
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable: Node.js 18+ not found on PATH (found: none)"
assert_contains "${DOCTOR_OUTPUT}" "install Node 18+"
assert_contains "${DOCTOR_OUTPUT}" "Codex: cenci"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node"

echo "case: doctor warns, without failing, when Node on PATH is older than 18 and names the version found (#1233)"
run_doctor_case_with_node doctor-codex-node-old codex v16.20.0
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable: Node.js 18+ not found on PATH (found: 16.20.0)"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node"

echo "case: doctor applies require-runtime.sh's version grammar: unparseable output warns, the 18 boundary is exact (#1233)"
for bad in banana v20.1.2garbage v20.1 v20.1.2.3 v1234567.0.0; do
    run_doctor_case_with_node "doctor-codex-node-bad-${bad}" codex "${bad}"
    [[ "${DOCTOR_EXIT}" -eq 0 ]]
    assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable: Node.js 18+ not found on PATH (found: unparseable)"
    assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node"
done
run_doctor_case_with_node doctor-codex-node-min codex v18.0.0
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node 18.0.0 on PATH"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable"
run_doctor_case_with_node doctor-codex-node-below-min codex v17.9.1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime not executable: Node.js 18+ not found on PATH (found: 17.9.1)"
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node"
run_doctor_case_with_node doctor-codex-node-prerelease codex v20.0.0-rc.1
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime: Node 20.0.0 on PATH"

echo "case: doctor skips the Codex workflow runtime line when Codex is not detected (#1233)"
run_doctor_case_with_node doctor-claude-node-skip claude absent
[[ "${DOCTOR_EXIT}" -eq 0 ]]
assert_not_contains "${DOCTOR_OUTPUT}" "Codex workflow runtime"

echo "case: doctor's Codex notification hint reflects the user-level config.toml, never a differing project-level override Codex itself ignores (#416)"
name=doctor-codex-config-precedence
run_case "${name}" codex
[[ "${CASE_EXIT}" -eq 0 ]]
project="${WORK}/${name}/project"
mkdir -p "${project}/.codex" "${CASE_HOME}/.codex"
git -C "${project}" init -q
printf 'notification_method = "osc9"\n' >"${CASE_HOME}/.codex/config.toml"
printf 'notification_method = "bel"\n' >"${project}/.codex/config.toml"
output="${WORK}/${name}/doctor-precedence-output"
set +e
(
    cd "${project}" &&
    env -i HOME="${CASE_HOME}" PATH="${CASE_BIN}" CALLS_FILE="${CASE_CALLS}" \
        CODEX_MARKETPLACE_FILE="${WORK}/${name}/codex-marketplace" \
        CODEX_INSTALLED_FILE="${WORK}/${name}/codex-installed" \
        bash "${ROOT}/install.sh" doctor
) >"${output}" 2>&1
precedence_exit=$?
set -e
[[ "${precedence_exit}" -eq 0 ]]
assert_contains "${output}" "Codex notification_method: osc9"
assert_not_contains "${output}" "Codex notification_method: bel"

echo "passed: Codex installer cases"
