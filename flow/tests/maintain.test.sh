#!/usr/bin/env bash
# Integration tests for flow/skills/maintain/scripts/check.sh — the deterministic,
# LLM-free repo checker for ticket #530. Follows the fixture-driven idiom of
# flow/hooks/scripts/run-gate.test.sh: mktemp -d synthetic repos, a `failures=`
# counter, self-contained, auto-discovered by the flow gate's `*.test.sh` glob.
#
# check.sh does not exist yet (RED phase) — every case below is expected to fail
# until it is implemented. This file pins the contract the implementation must
# satisfy (JSON schema is fixed by the plan; the CLI surface below is this test
# suite's concrete proposal for the parts the plan left open):
#
#   Modes:
#     check.sh                          full repo check (default)
#     check.sh --changed <file> ...      only checks relevant to the given
#                                        repo-root-relative paths; unrelated
#                                        context-budget breaches downgrade to
#                                        "warn"
#     check.sh --strict                 full check; any "warn" also fails CI
#     check.sh --skip-gate              never executes the gateCommand; records
#                                        gate-command as "skip" (never "pass")
#                                        for a caller whose CI already runs the
#                                        identical gate in another job; combines
#                                        with any mode (case 15d)
#     check.sh --write                 regenerate marker-bounded generated
#                                        sections in place from canonical
#                                        sources (never touches content
#                                        outside a marker pair); fails closed
#                                        (no mutation, non-zero exit, actionable
#                                        stderr) on malformed/missing/duplicate
#                                        marker pairs — see docs/skill-authoring.md
#
#   Output: concise text to stdout (one line per non-pass result:
#     "FAIL/WARN/SKIP <check> <target>: <message> -> fix: <fix>", plus a
#     summary line) and a JSON report written to
#     "<repo-root>/.cenci/maintain-report.json" per the plan's schema:
#     { "summary": {pass,warn,fail,skip,mode}, "results": [{check,target,status,message,fix}] }
#
#   Exit codes: 0 unless a "fail" result exists (default/--changed); --strict
#     additionally fails on any "warn". "skip" never blocks.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
CHECK="${FLOW_DIR}/skills/maintain/scripts/check.sh"
failures=0

# The live flow plugin version — check.sh's config-version check compares
# fixture configs against the *bundled* plugin manifest, so the base fixture
# stamps this value dynamically to stay version-proof across releases.
FLOW_PLUGIN_VERSION="$(jq -r .version "${FLOW_DIR}/.claude-plugin/plugin.json")"

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_eq() { [[ "$1" == "$2" ]] || fail "$3: expected [$2], got [$1]"; }
assert_contains() { [[ "$1" == *"$2"* ]] || fail "$3: expected output to contain: $2 (actual: $1)"; }

# --- JSON report helpers --------------------------------------------------
# REPORT_JSON / REPORT_TEXT / REPORT_CODE are populated by run_check.

run_check() {
  local root="$1"; shift
  local json_path="${root}/.cenci/maintain-report.json"
  rm -f "${json_path}"
  REPORT_TEXT="$(cd "${root}" && bash "${CHECK}" "$@" 2>&1)"
  REPORT_CODE=$?
  if [[ -f "${json_path}" ]]; then
    REPORT_JSON="$(cat "${json_path}")"
  else
    REPORT_JSON="null"
  fi
}

# run_advisory <root> [args...] — advisory mode emits its report as the only
# stdout payload and must never create the default repository report.
run_advisory() {
  local root="$1"; shift
  local json_path="${root}/.cenci/maintain-report.json"
  local stderr_path
  stderr_path="$(mktemp)"
  rm -f "${json_path}"
  REPORT_STDOUT="$(cd "${root}" && bash "${CHECK}" --advisory "$@" 2>"${stderr_path}")"
  REPORT_CODE=$?
  REPORT_STDERR="$(cat "${stderr_path}")"
  rm -f "${stderr_path}"
  REPORT_JSON="${REPORT_STDOUT}"
  REPORT_TEXT="${REPORT_STDOUT}${REPORT_STDERR}"
}

# run_explicit_report <root> <path> [args...] — selects a non-default report.
run_explicit_report() {
  local root="$1" report_path="$2"; shift 2
  local stderr_path
  stderr_path="$(mktemp)"
  rm -f "${root}/.cenci/maintain-report.json"
  [[ -d "${report_path}" ]] || rm -f "${report_path}"
  REPORT_STDOUT="$(cd "${root}" && bash "${CHECK}" --report-file "${report_path}" "$@" 2>"${stderr_path}")"
  REPORT_CODE=$?
  REPORT_STDERR="$(cat "${stderr_path}")"
  rm -f "${stderr_path}"
  REPORT_TEXT="${REPORT_STDOUT}${REPORT_STDERR}"
  if [[ -f "${report_path}" ]]; then
    REPORT_JSON="$(cat "${report_path}")"
  else
    REPORT_JSON="null"
  fi
}

# report_is_valid — true only when REPORT_JSON is a parseable report with a
# results array. run_check falls back to REPORT_JSON="null" when check.sh wrote
# no report (e.g. it crashed), and `.results[]?` over null yields zero matches,
# so every "expected 0 results" assertion would pass vacuously.
report_is_valid() {
  printf '%s' "${REPORT_JSON}" | jq -e '(.results | type) == "array"' >/dev/null 2>&1
}

# count_results <check-id> <status> — number of results matching both, or the
# non-numeric "no-report" when there is no valid report, so is_eq0/is_ge1 both
# fail loudly instead of treating a missing report as "zero results".
count_results() {
  if ! report_is_valid; then
    printf 'no-report'
    return 0
  fi
  printf '%s' "${REPORT_JSON}" | jq --arg c "$1" --arg s "$2" \
    '[.results[]? | select(.check==$c and .status==$s)] | length' 2>/dev/null
}

is_ge1() { [[ "${1:-}" =~ ^[0-9]+$ ]] && [[ "$1" -ge 1 ]]; }
is_eq0() { [[ "${1:-}" =~ ^[0-9]+$ ]] && [[ "$1" -eq 0 ]]; }

assert_has_result() {
  local check="$1" status="$2" label="$3"
  local n; n="$(count_results "${check}" "${status}")"
  is_ge1 "${n}" || fail "${label}: expected >=1 '${check}' result with status=${status}, got '${n:-N/A}' (report: ${REPORT_JSON})"
}

# assert_no_result_status <check-id> <status> <label> — asserts a check
# produced zero results at the given status, while still allowing its other
# statuses. Distinct from assert_no_result, which requires the category to be
# absent entirely: a check that always emits a summary `pass` row can only be
# asserted clean this way.
assert_no_result_status() {
  local check="$1" status="$2" label="$3"
  local n; n="$(count_results "${check}" "${status}")"
  is_eq0 "${n}" || fail "${label}: expected 0 '${check}' results with status=${status}, got '${n:-N/A}' (report: ${REPORT_JSON})"
}

assert_no_result() {
  local check="$1" label="$2"
  local n
  report_is_valid || { fail "${label}: no valid report to assert against (report: ${REPORT_JSON})"; return; }
  n="$(printf '%s' "${REPORT_JSON}" | jq --arg c "$1" '[.results[]? | select(.check==$c)] | length' 2>/dev/null)"
  is_eq0 "${n}" || fail "${label}: expected 0 results for '${check}' (narrowed-out category), got '${n:-N/A}'"
}

# assert_check_ran <check-id> <label> — opposite of assert_no_result: asserts
# the given check produced at least one result (any status), proving a
# --changed mapping actually invoked it instead of leaving it a silent no-op.
assert_check_ran() {
  local check="$1" label="$2"
  local n
  n="$(printf '%s' "${REPORT_JSON}" | jq --arg c "$1" '[.results[]? | select(.check==$c)] | length' 2>/dev/null)"
  is_ge1 "${n}" || fail "${label}: expected '${check}' to have produced at least one result (not a no-op), got '${n:-N/A}'"
}

assert_all_fixes_present() {
  local label="$1"
  local n
  report_is_valid || { fail "${label}: no valid report to assert against (report: ${REPORT_JSON})"; return; }
  n="$(printf '%s' "${REPORT_JSON}" | jq \
    '[.results[]? | select((.status=="fail" or .status=="warn") and ((.fix // "")==""))] | length' 2>/dev/null)"
  is_eq0 "${n}" || fail "${label}: found fail/warn result(s) with empty fix (count='${n:-N/A}')"
}

assert_clean_report() {
  local label="$1"
  local n
  report_is_valid || { fail "${label}: no valid report to assert against (report: ${REPORT_JSON})"; return; }
  n="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.status=="fail" or .status=="warn")] | length' 2>/dev/null)"
  is_eq0 "${n}" || fail "${label}: expected a fully clean report (no fail/warn), got '${n:-N/A}'"
}

assert_exit_zero() { [[ "${REPORT_CODE}" -eq 0 ]] || fail "$1: expected exit 0, got ${REPORT_CODE}"; }
assert_exit_nonzero() { [[ "${REPORT_CODE}" -ne 0 ]] || fail "$1: expected non-zero exit, got 0"; }
assert_exit_two() { [[ "${REPORT_CODE}" -eq 2 ]] || fail "$1: expected exit 2, got ${REPORT_CODE}"; }

# strip_marker_bodies — reads a file on stdin, prints it back with all lines
# strictly between a "cenci-maintain:<id>:start" and its matching ":end"
# marker removed (marker lines themselves are kept). Used to assert marker
# replacement only ever touches marker-bounded spans, without pinning the
# exact generated table format check.sh chooses.
strip_marker_bodies() {
  awk '
    /<!-- cenci-maintain:[a-zA-Z0-9_-]+:start -->/ { print; skip=1; next }
    /<!-- cenci-maintain:[a-zA-Z0-9_-]+:end -->/ { skip=0; print; next }
    skip { next }
    { print }
  '
}

# --- Base fixture: a repo that should pass every check cleanly -----------
setup_base() {
  local root="$1"
  mkdir -p "${root}/.cenci"
  git -C "${root}" init -q
  git -C "${root}" config user.email test@example.com
  git -C "${root}" config user.name "Test"

  cat > "${root}/.gitignore" <<'EOF'
.worktrees/
.plans/
.cenci/pipeline/
EOF

  cat > "${root}/AGENTS.md" <<'EOF'
# demo-repo

## Critical Rules
- Rule one.
- Rule two.
- Rule three.
EOF

  cat > "${root}/.cenci/config.json" <<EOF
{
  "configVersion": "${FLOW_PLUGIN_VERSION}",
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "projects": [
    { "slug": "flow", "path": "flow", "gateCommand": "true" }
  ]
}
EOF

  mkdir -p "${root}/flow/docs"
  cat > "${root}/flow/AGENTS.md" <<'EOF'
# Project: flow

## Critical Rules
- Flow rule one.
- Flow rule two.

## Reference Docs
- `docs/sample-topic.md` — sample topic doc.
EOF

  cat > "${root}/flow/docs/sample-topic.md" <<'EOF'
# Sample topic

## Rules
- Sample rule one.
- Sample rule two.
EOF

  mkdir -p "${root}/flow/skills/demo/scripts"
  cat > "${root}/flow/skills/demo/SKILL.md" <<'EOF'
---
name: demo
description: "Demo skill for maintain checker fixtures."
user-invocable: true
codex-support: yes
---

Uses `scripts/helper.sh` for local demo logic and delegates to the `demo-agent` agent.
EOF

  cat > "${root}/flow/skills/demo/scripts/helper.sh" <<'EOF'
#!/usr/bin/env bash
echo "helper"
EOF

  mkdir -p "${root}/flow/agents"
  cat > "${root}/flow/agents/demo-agent.md" <<'EOF'
---
name: demo-agent
description: "Demo agent for maintain checker fixtures."
---

Referenced by the `demo` skill only.
EOF

  mkdir -p "${root}/flow/opencode"
  cat > "${root}/flow/opencode/install-skills.sh" <<'EOF'
#!/bin/sh
# Portable skills installed as real symlinks for OpenCode.
# Drift guard: flow/skills/maintain/scripts/check.sh's capability-table check
# keeps this list in sync with flow/README.md's generated skill inventory.
PORTABLE_SKILLS="demo"
EOF

  mkdir -p "${root}/flow/tests"
  cat > "${root}/flow/tests/sample.test.sh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
echo "sample.test.sh: failures=0"
exit 0
EOF

  cat > "${root}/flow/README.md" <<'EOF'
# flow

Intro prose kept outside every generated marker.

<!-- cenci-maintain:skills:start -->
<!-- cenci-maintain:skills:end -->

<!-- cenci-maintain:agents:start -->
<!-- cenci-maintain:agents:end -->

<!-- cenci-maintain:workflow-deps:start -->
<!-- cenci-maintain:workflow-deps:end -->

<!-- cenci-maintain:docs-nav:start -->
<!-- cenci-maintain:docs-nav:end -->

Trailing prose kept outside every generated marker.
EOF
}

bootstrap_markers() {
  run_check "$1" --write
}

# add_second_project <root> <slug> -- registers a second, non-flow project in
# the base fixture's .cenci/config.json, with a small in-budget AGENTS.md at
# "<slug>/AGENTS.md" and a "<slug>/docs/" directory ready for topic docs.
# Verified side-effect free per the #753 plan: check_gate_command only ever
# reads the "flow" project entry, and no other check body iterates
# projects[] -- only the widened context-budget scan (#753) does.
add_second_project() {
  local root="$1" slug="$2"
  mkdir -p "${root}/${slug}/docs"
  cat > "${root}/${slug}/AGENTS.md" <<EOF
# Project: ${slug}

## Critical Rules
- ${slug} rule one.
- ${slug} rule two.
EOF
  jq --arg slug "${slug}" --arg path "${slug}" \
    '.projects += [{"slug": $slug, "path": $path}]' \
    "${root}/.cenci/config.json" > "${root}/.cenci/config.json.tmp"
  mv "${root}/.cenci/config.json.tmp" "${root}/.cenci/config.json"
}

add_fixture_client_matrix() {
  local root="$1"
  awk '
    /^<!-- cenci-maintain:skills:start -->/ && !done {
      print "## Skill portability"
      print ""
      print "| Skill | Claude Code | Codex | OpenCode | Notes |"
      print "|-------|-------------|-------|----------|-------|"
      print "| `demo` | Yes | Yes | Yes | Fixture skill |"
      print ""
      done=1
    }
    { print }
  ' "${root}/flow/README.md" > "${root}/flow/README.md.tmp"
  mv "${root}/flow/README.md.tmp" "${root}/flow/README.md"
}

# =====================================================================
# Case 1: a valid synthetic repo passes cleanly (bootstrap, then validate)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
# #1448 (P11): the shared fixture is AGENTS.md-only; no CLAUDE.md anywhere.
[[ ! -e "${ROOT}/CLAUDE.md" && ! -e "${ROOT}/flow/CLAUDE.md" ]] || fail "case1 fixture must not create a CLAUDE.md at the root or in flow"
bootstrap_markers "${ROOT}"
assert_exit_zero "case1 bootstrap (--write)"
run_check "${ROOT}"
assert_exit_zero "case1 valid repo clean pass"
assert_clean_report "case1 valid repo clean pass"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq -r '.summary.mode')" "full" "case1 summary.mode"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq -r '.summary.fail')" "0" "case1 summary.fail"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq -r '.summary.warn')" "0" "case1 summary.warn"
assert_has_result "github-labels" "skip" "case1 github-labels must skip offline, not silently pass"
rm -rf "${ROOT}"

# =====================================================================
# Case 2: front-matter — missing required 'name' field fails; a
# colon-containing quoted description still parses cleanly (Risk mitigation)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'
---
description: "Demo skill for maintain checker fixtures."
user-invocable: true
---

Uses `scripts/helper.sh` for local demo logic and delegates to the `demo-agent` agent.
EOF
run_check "${ROOT}"
assert_has_result "front-matter" "fail" "case2 missing name in front matter"
assert_all_fixes_present "case2 front-matter fail must carry a fix"
assert_contains "${REPORT_TEXT}" "FAIL front-matter" "case2 text output line"
assert_contains "${REPORT_TEXT}" "fix:" "case2 text output fix pointer"
assert_exit_nonzero "case2 default mode exits non-zero on fail"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'
---
name: demo
description: "Demo: colon-containing, quoted description for parser robustness."
user-invocable: true
codex-support: yes
---

Uses `scripts/helper.sh` for local demo logic and delegates to the `demo-agent` agent.
EOF
run_check "${ROOT}"
n_fm_fail="$(count_results "front-matter" "fail")"
is_eq0 "${n_fm_fail}" || fail "case2b: quoted colon-containing description must not fail front-matter parsing (got ${n_fm_fail})"
rm -rf "${ROOT}"

# =====================================================================
# Case 3: duplicate-names — two skills declaring the same front-matter name
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo-dup"
cat > "${ROOT}/flow/skills/demo-dup/SKILL.md" <<'EOF'
---
name: demo
description: "Duplicate name of the demo skill."
user-invocable: true
---

Deliberately duplicates the `demo` skill's front-matter name.
EOF
run_check "${ROOT}"
assert_has_result "duplicate-names" "fail" "case3 duplicate skill name"
assert_all_fixes_present "case3 duplicate-names fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 4: broken-refs — a skill references a path that does not exist
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'
---
name: demo
description: "Demo skill for maintain checker fixtures."
user-invocable: true
codex-support: yes
---

Uses `scripts/helper.sh` and `scripts/does-not-exist.sh` for local demo logic,
and delegates to the `demo-agent` agent.
EOF
run_check "${ROOT}"
assert_has_result "broken-refs" "fail" "case4 broken script reference"
assert_all_fixes_present "case4 broken-refs fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 5: orphan-files — a script not referenced by any skill/agent/doc
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/skills/demo/scripts/orphan.sh" <<'EOF'
#!/usr/bin/env bash
echo "nobody calls me"
EOF
run_check "${ROOT}"
assert_has_result "orphan-files" "fail" "case5 orphan script"
assert_all_fixes_present "case5 orphan-files fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 6: instruction-docs — a configured project's instruction file is missing
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/flow/AGENTS.md"
run_check "${ROOT}"
assert_has_result "instruction-docs" "fail" "case6 missing flow/AGENTS.md"
assert_all_fixes_present "case6 instruction-docs fail must carry a fix"
# #1448 (P8): the failing result names the configured project path, not just any file.
CASE6_TARGETS="$(printf '%s' "${REPORT_JSON}" | jq -r '[.results[]? | select(.check=="instruction-docs" and .status=="fail") | (.target + " " + .message)] | join(" | ")' 2>/dev/null)"
assert_contains "${CASE6_TARGETS}" "flow/AGENTS.md" "case6 fail names the project path flow/AGENTS.md"
rm -rf "${ROOT}"

# =====================================================================
# Case 7: topic-docs — a referenced topic doc file is missing (dangling ref)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/flow/docs/sample-topic.md"
run_check "${ROOT}"
assert_has_result "topic-docs" "fail" "case7 dangling docs/sample-topic.md reference"
assert_all_fixes_present "case7 topic-docs fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 7b: topic-docs — a doc file exists under flow/docs/ but is not
# referenced by flow/AGENTS.md's Reference Docs list (orphan direction)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/docs/unreferenced-topic.md" <<'EOF'
# Unreferenced topic

Not referenced by flow/AGENTS.md's Reference Docs list.
EOF
run_check "${ROOT}"
assert_has_result "topic-docs" "fail" "case7b orphan topic doc not referenced by any Reference Docs list"
assert_all_fixes_present "case7b topic-docs fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 8: invalid-json — .cenci/config.json is not valid JSON
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
printf '{ "isMonorepo": true, oops' > "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "invalid-json" "fail" "case8 malformed config.json"
assert_all_fixes_present "case8 invalid-json fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 9: shell-syntax — a shell script fails `bash -n`
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/opencode/install-skills.sh" <<'EOF'
#!/bin/sh
PORTABLE_SKILLS="demo
EOF
run_check "${ROOT}"
assert_has_result "shell-syntax" "fail" "case9 unmatched quote in install-skills.sh"
assert_all_fixes_present "case9 shell-syntax fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 10: stale-generated — a canonical fact changes without regenerating
# the marker-bounded section that depends on it
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
sed -i 's/Demo skill for maintain checker fixtures\./Demo skill, description changed after bootstrap./' \
  "${ROOT}/flow/skills/demo/SKILL.md"
run_check "${ROOT}"
assert_has_result "stale-generated" "fail" "case10 skill description changed without regenerating README"
assert_all_fixes_present "case10 stale-generated fail must carry a fix"
# default (non-write) mode must never mutate the file it is reporting on
after_content="$(cat "${ROOT}/flow/README.md")"
run_check "${ROOT}"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${after_content}" "case10 default mode must not mutate README.md"
rm -rf "${ROOT}"

# =====================================================================
# Case 11: capability-table — README's generated OpenCode column disagrees
# with install-skills.sh's PORTABLE_SKILLS (folds in the retired
# flow/opencode/portability.test.sh drift guard)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
# Hand-edit the generated skills marker's OpenCode cell for "demo" to "No"
# while install-skills.sh still lists it as portable -- a direct disagreement.
sed -i '/cenci-maintain:skills:start/,/cenci-maintain:skills:end/ s/Yes/No/' "${ROOT}/flow/README.md"
run_check "${ROOT}"
assert_has_result "capability-table" "fail" "case11 README OpenCode column disagrees with PORTABLE_SKILLS"
assert_all_fixes_present "case11 capability-table fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 11b (#1217): a skill in OPENCODE_RETIRED_SKILLS is portable (Codex keeps
# it) but not delivered to OpenCode, so the README showing OpenCode "Yes" for it
# must fail capability-table and name the skill.
# =====================================================================
ROOT="$(mktemp -d)" || exit 1
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
# bootstrap rendered demo as portable (OpenCode "Yes", Codex "Yes"); now retire
# it for OpenCode without regenerating the README.
printf 'OPENCODE_RETIRED_SKILLS="demo"\n' >> "${ROOT}/flow/opencode/install-skills.sh"
run_check "${ROOT}"
assert_has_result "capability-table" "fail" "case11b README OpenCode Yes for a retired skill"
N_RETIRED_NAMED_11B="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="capability-table" and .status=="fail" and .target=="demo")] | length' 2>/dev/null)"
is_ge1 "${N_RETIRED_NAMED_11B}" || fail "case11b: expected a capability-table fail targeting demo, got '${N_RETIRED_NAMED_11B:-N/A}' (report: ${REPORT_JSON})"
assert_all_fixes_present "case11b capability-table fail must carry a fix"
rm -rf "${ROOT}"

# Case 11c (#1217): once the README is regenerated, the OpenCode cell reads
# "No" while the Codex cell stays "Yes", and capability-table passes.
ROOT="$(mktemp -d)" || exit 1
setup_base "${ROOT}"
printf 'OPENCODE_RETIRED_SKILLS="demo"\n' >> "${ROOT}/flow/opencode/install-skills.sh"
bootstrap_markers "${ROOT}"
DEMO_ROW_11C="$(grep -F '| `demo` |' "${ROOT}/flow/README.md" | head -n 1)"
[[ "${DEMO_ROW_11C}" == *"| No | "*"| Yes | Yes |" ]] || fail "case11c: expected the generated demo row to read OpenCode No and Codex Yes, got: ${DEMO_ROW_11C}"
run_check "${ROOT}"
assert_no_result_status "capability-table" "fail" "case11c regenerated README matches the delivery set"
assert_has_result "capability-table" "pass" "case11c capability-table actually ran and passed (not a vacuous absence)"
rm -rf "${ROOT}"

# Case 11d (#1217): the hand-curated Skill portability table is held to the same
# delivery set -- a retired skill still showing OpenCode "Yes" there fails and
# names the skill, even when the regenerated inventory is correct.
ROOT="$(mktemp -d)" || exit 1
setup_base "${ROOT}"
add_fixture_client_matrix "${ROOT}"
printf 'OPENCODE_RETIRED_SKILLS="demo"\n' >> "${ROOT}/flow/opencode/install-skills.sh"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
N_HC_RETIRED_11D="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="capability-table" and .status=="fail" and .target=="demo" and (.message|test("hand-curated")))] | length' 2>/dev/null)"
is_ge1 "${N_HC_RETIRED_11D}" || fail "case11d: expected a hand-curated capability-table fail targeting demo, got '${N_HC_RETIRED_11D:-N/A}' (report: ${REPORT_JSON})"
rm -rf "${ROOT}"

# =====================================================================
# Case 12: adapter-drift — install-skills.sh's PORTABLE_SKILLS names a skill
# that has no corresponding flow/skills/<name>/ directory
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
cat > "${ROOT}/flow/opencode/install-skills.sh" <<'EOF'
#!/bin/sh
PORTABLE_SKILLS="demo ghost-skill"
EOF
run_check "${ROOT}"
assert_has_result "adapter-drift" "fail" "case12 PORTABLE_SKILLS references a nonexistent skill directory"
assert_all_fixes_present "case12 adapter-drift fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 12b: adapter-drift — a portable skill must be self-contained on the
# OpenCode client. OpenCode delivery is a symlink of the skill directory
# alone (flow/opencode/install-skills.sh), so a skill in PORTABLE_SKILLS
# that it is DIRECTED TO CONSULT and that is NOT in PORTABLE_SKILLS ships to
# OpenCode users pointing at a skill they do not have. Ticket #1042.
#
# Direction is the discriminator: a skill that merely names other skills in
# prose (typically documenting its own callers, e.g. verify-ui naming
# `implement` and `address-review`) depends on nothing and must not fail —
# only an outbound "Read `X`"-style directive does.
#   12b-1: portable -> non-portable *directive* reference fails.
#   12b-2: the same reference passes once the referenced skill is portable
#          too, proving the check keys on portability and not merely on the
#          presence of a cross-skill reference.
#   12b-3: a prose mention of a non-portable skill, with no consult verb,
#          does not fail — the false-positive shape that would otherwise make
#          this gate unusable.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/neighbor"
cat > "${ROOT}/flow/skills/neighbor/SKILL.md" <<'EOF'
---
name: neighbor
description: "Neighbor skill referenced by demo in maintain checker fixtures."
user-invocable: false
---

Resolves shared configuration for other skills.
EOF
printf '\nRead `neighbor` before resolving configuration.\n' >> "${ROOT}/flow/skills/demo/SKILL.md"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_has_result "adapter-drift" "fail" "case12b-1 portable skill is directed to consult a non-portable skill"
assert_all_fixes_present "case12b-1 adapter-drift fail must carry a fix"

cat > "${ROOT}/flow/opencode/install-skills.sh" <<'EOF'
#!/bin/sh
PORTABLE_SKILLS="demo neighbor"
EOF
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_no_result_status "adapter-drift" "fail" "case12b-2 both skills portable must not report adapter drift"
rm -rf "${ROOT}"

# 12b-3: prose mention only — `neighbor` is named as a caller, never consulted.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/neighbor"
cat > "${ROOT}/flow/skills/neighbor/SKILL.md" <<'EOF'
---
name: neighbor
description: "Neighbor skill referenced by demo in maintain checker fixtures."
user-invocable: false
---

Resolves shared configuration for other skills.
EOF
printf '\nThis is the single source of truth for the demo rule. `neighbor` and any\nother caller apply exactly this rule — never restate it inline.\n' \
  >> "${ROOT}/flow/skills/demo/SKILL.md"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_no_result_status "adapter-drift" "fail" "case12b-3 prose mention of a non-portable skill must not report adapter drift"
rm -rf "${ROOT}"

# =====================================================================
# Case 13: structural-tests — non-executing discovery assertion (ticket
# #720). check_structural_tests no longer executes any suite (that's owned
# exclusively by flow/scripts/run-checks.sh, invoked by both CI and the flow
# gateCommand); it only asserts that discovery itself is healthy.
#   13a: an empty discovered suite fails.
#   13b: a *failing* suite is no longer this checker's concern -- gate-command
#        owns that (already covered by case 15a) -- and discovery must never
#        execute it.
#   13c: an unreadable discovered suite fails, but this is unobservable under
#        root (uid 0 bypasses DAC read permission bits), so it's guarded with
#        an id -u check per flow/docs/shell-scripting-gotchas.md and
#        flow/tests/root-safe-perms-contract.test.sh (which requires the
#        guard to appear within the 10 lines AFTER the permission-removing
#        chmod call).
# =====================================================================

# 13a: an empty discovered suite fails.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
: > "${ROOT}/flow/tests/empty.test.sh"
run_check "${ROOT}"
assert_has_result "structural-tests" "fail" "case13a empty discovered suite fails"
assert_all_fixes_present "case13a structural-tests fail must carry a fix"
rm -rf "${ROOT}"

# 13b: a failing (but readable, non-empty) suite is not structural-tests'
# concern, and discovery never executes it.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/flow/tests/broken.test.sh" <<'EOF'
#!/usr/bin/env bash
touch "$(dirname "$0")/../../structural-executed"
exit 1
EOF
run_check "${ROOT}"
assert_eq "$(count_results "structural-tests" "fail")" "0" "case13b a failing discovered suite is not structural-tests' concern"
[[ ! -e "${ROOT}/structural-executed" ]] || fail "case13b discovery executed a discovered suite"
rm -rf "${ROOT}"

# 13c: an unreadable discovered suite fails (root-unobservable; guarded).
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
: > "${ROOT}/flow/tests/unreadable.test.sh"
chmod 000 "${ROOT}/flow/tests/unreadable.test.sh"
if [[ "$(id -u)" -eq 0 ]]; then
  echo "SKIP: case13c unreadable-suite assertion requires a non-root user (uid 0 reads any regular file)"
else
  run_check "${ROOT}"
  assert_has_result "structural-tests" "fail" "case13c unreadable discovered suite fails"
fi
chmod 644 "${ROOT}/flow/tests/unreadable.test.sh"
rm -rf "${ROOT}"

# =====================================================================
# Case 14: worktree-ignored / plans-ignored / pipeline-state-ignored —
# the worktree, plan-file, and pipeline-state directories are not
# git-ignored
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
printf '' > "${ROOT}/.gitignore"
run_check "${ROOT}"
assert_has_result "worktree-ignored" "fail" "case14 .worktrees/ missing from .gitignore"
assert_has_result "plans-ignored" "fail" "case14 .plans/ missing from .gitignore"
assert_has_result "pipeline-state-ignored" "fail" "case14 .cenci/pipeline/ missing from .gitignore"
assert_all_fixes_present "case14 gitignore-entry fails must carry a fix"
rm -rf "${ROOT}"

# Case 14b: only .plans/ missing — plans-ignored fails in isolation,
# worktree-ignored/pipeline-state-ignored still pass
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.gitignore" <<'EOF'
.worktrees/
.cenci/pipeline/
EOF
run_check "${ROOT}"
assert_has_result "plans-ignored" "fail" "case14b .plans/ missing from .gitignore"
assert_has_result "worktree-ignored" "pass" "case14b .worktrees/ still ignored"
assert_has_result "pipeline-state-ignored" "pass" "case14b .cenci/pipeline/ still ignored"
rm -rf "${ROOT}"

# Case 14c: only .cenci/pipeline/ missing — pipeline-state-ignored fails
# in isolation, worktree-ignored/plans-ignored still pass
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.gitignore" <<'EOF'
.worktrees/
.plans/
EOF
run_check "${ROOT}"
assert_has_result "pipeline-state-ignored" "fail" "case14c .cenci/pipeline/ missing from .gitignore"
assert_has_result "worktree-ignored" "pass" "case14c .worktrees/ still ignored"
assert_has_result "plans-ignored" "pass" "case14c .plans/ still ignored"
rm -rf "${ROOT}"

# =====================================================================
# Case 15: gate-command
#  15a. configured gateCommand exits non-zero -> fail
#  15b. gateCommand key missing entirely -> fail
#  15c. gateCommand cannot be run in this environment -> explicit skip
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.cenci/config.json" <<'EOF'
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "projects": [
    { "slug": "flow", "path": "flow", "gateCommand": "false" }
  ]
}
EOF
run_check "${ROOT}"
assert_has_result "gate-command" "fail" "case15a gateCommand exits non-zero"
assert_all_fixes_present "case15a gate-command fail must carry a fix"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.cenci/config.json" <<'EOF'
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "projects": [
    { "slug": "flow", "path": "flow" }
  ]
}
EOF
run_check "${ROOT}"
assert_has_result "gate-command" "fail" "case15b gateCommand missing entirely"
assert_all_fixes_present "case15b gate-command fail must carry a fix"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.cenci/config.json" <<'EOF'
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "projects": [
    { "slug": "flow", "path": "flow", "gateCommand": "definitely-not-a-real-command-xyz" }
  ]
}
EOF
run_check "${ROOT}"
assert_has_result "gate-command" "skip" "case15c unrunnable gateCommand must skip, never silently pass"
n_gc_pass="$(count_results "gate-command" "pass")"
is_eq0 "${n_gc_pass}" || fail "case15c: unrunnable gateCommand must not report pass (got ${n_gc_pass} pass results)"
rm -rf "${ROOT}"

# =====================================================================
# Case 15d: --skip-gate — the narrowest explicit opt-out for a caller whose
# CI run already executes the identical gate in another job (flow-ci.yml's
# flow-maintenance job when its flow-test job runs flow/scripts/run-checks.sh).
#  15d-1. gate is not executed, gate-command is a skip (never pass, never
#         fail -- even for a gate that would be red), with a message that
#         names the opt-out; every other check is unaffected; the summary
#         counts the skip.
#  15d-2. works on either side of --changed <files>, and is still narrowed
#         by --changed for the other checks.
#  15d-3. without the flag the same gate does run (control: the opt-out is
#         explicit, never a default).
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
jq '(.projects[] | select(.slug=="flow") | .gateCommand) = "touch skip-gate-ran; false"' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}" --skip-gate
assert_exit_zero "case15d-1 --skip-gate with an otherwise-red gate exits zero"
assert_has_result "gate-command" "skip" "case15d-1 --skip-gate records gate-command as skip"
assert_eq "$(count_results "gate-command" "pass")" "0" "case15d-1 --skip-gate must never report a gate-command pass"
assert_eq "$(count_results "gate-command" "fail")" "0" "case15d-1 --skip-gate must not run (and so cannot fail) the gate"
assert_contains "${REPORT_TEXT}" "SKIP gate-command" "case15d-1 text output names the skipped gate-command"
assert_contains "${REPORT_TEXT}" "--skip-gate" "case15d-1 skip message names the --skip-gate opt-out"
assert_has_result "front-matter" "pass" "case15d-1 other checks still run"
assert_has_result "structural-tests" "pass" "case15d-1 structural-tests still run"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq '.summary.skip == ([.results[] | select(.status=="skip")] | length)')" "true" "case15d-1 summary.skip counts the skipped gate"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq '.summary.skip >= 1')" "true" "case15d-1 summary.skip includes the gate skip"
assert_contains "${REPORT_TEXT}" "summary: pass=" "case15d-1 summary line is still printed"
[[ ! -e "${ROOT}/flow/skip-gate-ran" ]] || fail "case15d-1 --skip-gate executed the gateCommand"

run_check "${ROOT}" --changed flow/README.md --skip-gate
assert_has_result "gate-command" "skip" "case15d-2 --skip-gate after --changed <files>"
assert_eq "$(count_results "gate-command" "pass")" "0" "case15d-2 no gate-command pass"
assert_exit_zero "case15d-2 --changed ... --skip-gate exits zero"
run_check "${ROOT}" --skip-gate --changed flow/README.md
assert_has_result "gate-command" "skip" "case15d-2 --skip-gate before --changed <files>"
assert_eq "$(count_results "gate-command" "pass")" "0" "case15d-2 no gate-command pass (flag first)"
[[ ! -e "${ROOT}/flow/skip-gate-ran" ]] || fail "case15d-2 --skip-gate with --changed executed the gateCommand"

run_check "${ROOT}"
assert_has_result "gate-command" "fail" "case15d-3 without --skip-gate the red gate still fails"
[[ -e "${ROOT}/flow/skip-gate-ran" ]] || fail "case15d-3 without --skip-gate the gateCommand did not run"
rm -rf "${ROOT}"

# =====================================================================
# Case 16: claude-rules-imports — .claude/rules/ contains a file not
# explicitly @-imported by the applicable project instructions
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/.claude/rules"
cat > "${ROOT}/.claude/rules/orphan.md" <<'EOF'
# Orphan rule file

Not imported by any AGENTS.md/CLAUDE.md.
EOF
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case16 unimported .claude/rules/ file"
assert_all_fixes_present "case16 claude-rules-imports fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 17: legacy-lessons — a legacy lessons-learned*.md file remains
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/.claude/rules"
cat > "${ROOT}/.claude/rules/lessons-learned.md" <<'EOF'
# Legacy lessons

- Some old incident-derived rule.
EOF
run_check "${ROOT}"
assert_has_result "legacy-lessons" "warn" "case17 legacy lessons-learned.md remains"
assert_all_fixes_present "case17 legacy-lessons warn must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 18: github-labels — offline/unauthenticated runs must skip, never pass
# (dedicated fixture; this synthetic repo has no real GitHub remote or gh auth)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_has_result "github-labels" "skip" "case18 offline/unauthenticated github-labels must skip"
n_gh_pass="$(count_results "github-labels" "pass")"
is_eq0 "${n_gh_pass}" || fail "case18: offline github-labels must not report pass (got ${n_gh_pass} pass results)"
rm -rf "${ROOT}"

# =====================================================================
# Case 19: context-budget — over-threshold Critical Rules / topic-doc rules
# (CRITICAL_RULES_MAX=10, TOPIC_DOC_RULES_MAX=25 per the plan)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  for i in $(seq 1 11); do echo "- Rule number ${i}."; done
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case19 root Critical Rules exceeds 10 bullets"
assert_all_fixes_present "case19 context-budget fail must carry a fix"
assert_contains "${REPORT_TEXT}" "maintain" "case19 fix should point at /cenci:maintain rules"
rm -rf "${ROOT}"

# =====================================================================
# Case 20: --changed narrows correctly — only checks relevant to the given
# file list run; unrelated categories produce no results at all
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
cat > "${ROOT}/flow/opencode/install-skills.sh" <<'EOF'
#!/bin/sh
PORTABLE_SKILLS="demo
EOF
printf '{ "isMonorepo": true, oops' > "${ROOT}/.cenci/config.json"

run_check "${ROOT}" --changed flow/opencode/install-skills.sh
assert_has_result "shell-syntax" "fail" "case20 changed file's own category still runs"
assert_no_result "invalid-json" "case20 unrelated invalid-json category must not run"
assert_exit_nonzero "case20 affected changed-file breach still blocks"

run_check "${ROOT}" --changed flow/docs/sample-topic.md
assert_no_result "shell-syntax" "case20b unrelated shell-syntax must not run"
assert_no_result "invalid-json" "case20b unrelated invalid-json must not run"
rm -rf "${ROOT}"

# =====================================================================
# Case 21: --changed context-budget affected-vs-unrelated (the CI gate
# behavior flow-ci.yml depends on)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  for i in $(seq 1 11); do echo "- Root rule number ${i}."; done
} > "${ROOT}/AGENTS.md"
{
  echo "# Sample topic"
  echo
  echo "## Rules"
  for i in $(seq 1 26); do echo "- Topic rule number ${i}."; done
} > "${ROOT}/flow/docs/sample-topic.md"

run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case21 full mode: root breach is a fail"
n_cb_fail_full="$(count_results "context-budget" "fail")"
is_ge1 "${n_cb_fail_full}" || fail "case21: full mode expected >=1 context-budget fail, got ${n_cb_fail_full}"
[[ "${n_cb_fail_full}" -ge 2 ]] || fail "case21: full mode expected both breaches to fail, got ${n_cb_fail_full}"
assert_exit_nonzero "case21 full mode with two real breaches exits non-zero"

run_check "${ROOT}" --changed AGENTS.md
assert_has_result "context-budget" "fail" "case21b affected (AGENTS.md) breach still fails"
assert_has_result "context-budget" "warn" "case21b unrelated (sample-topic.md) breach downgrades to warn"
assert_exit_nonzero "case21b affected breach still blocks CI"

run_check "${ROOT}" --changed flow/opencode/install-skills.sh
n_cb_fail_unrelated="$(count_results "context-budget" "fail")"
is_eq0 "${n_cb_fail_unrelated}" || fail "case21c: both breaches unrelated to changed file must not fail, got ${n_cb_fail_unrelated} fail(s)"
n_cb_warn_unrelated="$(count_results "context-budget" "warn")"
[[ "${n_cb_warn_unrelated:-0}" -ge 2 ]] 2>/dev/null || fail "case21c: expected both breaches to warn, got ${n_cb_warn_unrelated:-N/A}"
assert_exit_zero "case21c both breaches unrelated to changed file: non-blocking"
rm -rf "${ROOT}"

# =====================================================================
# Case 22: --strict produces CI-appropriate exit codes (warn also blocks)
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
mkdir -p "${ROOT}/.claude/rules"
cat > "${ROOT}/.claude/rules/lessons-learned.md" <<'EOF'
# Legacy lessons

- Some old incident-derived rule.
EOF

run_check "${ROOT}"
assert_has_result "legacy-lessons" "warn" "case22 warn-only repo (default mode)"
assert_exit_zero "case22 default mode: warn-only repo does not block"

run_check "${ROOT}" --strict
assert_has_result "legacy-lessons" "warn" "case22b warn-only repo (--strict mode)"
assert_exit_nonzero "case22b --strict mode: warn-only repo blocks"
assert_eq "$(printf '%s' "${REPORT_JSON}" | jq -r '.summary.mode')" "strict" "case22b summary.mode"
rm -rf "${ROOT}"

# =====================================================================
# Case 23: marker replacement (--write) only ever touches marker-bounded
# content — everything outside every marker pair is byte-identical after
# a run that changes a canonical source
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
before_skeleton="$(strip_marker_bodies < "${ROOT}/flow/README.md")"

mkdir -p "${ROOT}/flow/skills/demo2"
cat > "${ROOT}/flow/skills/demo2/SKILL.md" <<'EOF'
---
name: demo2
description: "Second demo skill, added after bootstrap."
user-invocable: true
codex-support: yes
---

A second skill so regeneration has something new to add.
EOF
cat >> "${ROOT}/flow/opencode/install-skills.sh" <<'EOF'
EOF
sed -i 's/PORTABLE_SKILLS="demo"/PORTABLE_SKILLS="demo demo2"/' "${ROOT}/flow/opencode/install-skills.sh"

run_check "${ROOT}" --write
assert_exit_zero "case23 --write regenerates cleanly"
after_skeleton="$(strip_marker_bodies < "${ROOT}/flow/README.md")"
assert_eq "${after_skeleton}" "${before_skeleton}" "case23 content outside every marker must be byte-identical after --write"

run_check "${ROOT}"
assert_clean_report "case23 repo is clean again after --write"
rm -rf "${ROOT}"

# =====================================================================
# Case 24: malformed marker states fail closed (per docs/skill-authoring.md's
# "malformed marker states must be defined too" convention) -- never guess a
# replacement span, never mutate the file
# =====================================================================

# 24a. Missing end marker for one pair.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
grep -v '<!-- cenci-maintain:docs-nav:end -->' "${ROOT}/flow/README.md" > "${ROOT}/flow/README.md.tmp"
mv "${ROOT}/flow/README.md.tmp" "${ROOT}/flow/README.md"

before_content="$(cat "${ROOT}/flow/README.md")"
run_check "${ROOT}"
assert_exit_nonzero "case24a missing end marker must fail closed"
assert_contains "${REPORT_TEXT}" "docs-nav" "case24a error must name the malformed marker id"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${before_content}" "case24a must not mutate the file"
run_check "${ROOT}" --write
assert_exit_nonzero "case24a --write on missing end marker must also fail closed"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${before_content}" "case24a --write must not guess a replacement span"
rm -rf "${ROOT}"

# 24b. Duplicate marker pair for the same id.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
{
  echo ""
  echo "<!-- cenci-maintain:skills:start -->"
  echo "<!-- cenci-maintain:skills:end -->"
} >> "${ROOT}/flow/README.md"
before_content="$(cat "${ROOT}/flow/README.md")"
run_check "${ROOT}"
assert_exit_nonzero "case24b duplicate marker pair must fail closed"
assert_contains "${REPORT_TEXT}" "skills" "case24b error must name the duplicated marker id"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${before_content}" "case24b must not mutate the file"
rm -rf "${ROOT}"

# 24c. Reversed start/end marker pair for the same id: exactly one start and
# one end marker are present (counts pass), but the end line appears before
# the start line in the file. This is the silent-data-loss case:
# replace_marker_body's awk state machine goes "inside" at the (later) start
# marker and never sees a closing end marker again, so on --write it would
# otherwise delete every real line through EOF with no error and exit 0.
# validate_markers must also assert ordering, not just counts, and fail
# closed -- never mutate the file, in default mode or --write.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
awk '
  BEGIN { s="<!-- cenci-maintain:docs-nav:start -->"; e="<!-- cenci-maintain:docs-nav:end -->" }
  { lines[NR]=$0; if ($0==s) sidx=NR; if ($0==e) eidx=NR }
  END {
    for (i=1;i<=NR;i++) {
      if (i==eidx) continue
      if (i==sidx) print lines[eidx]
      print lines[i]
    }
  }
' "${ROOT}/flow/README.md" > "${ROOT}/flow/README.md.tmp"
mv "${ROOT}/flow/README.md.tmp" "${ROOT}/flow/README.md"

before_content="$(cat "${ROOT}/flow/README.md")"
run_check "${ROOT}"
assert_exit_nonzero "case24c reversed marker pair must fail closed"
assert_contains "${REPORT_TEXT}" "docs-nav" "case24c error must name the reversed marker id"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${before_content}" "case24c must not mutate the file (default mode)"

run_check "${ROOT}" --write
assert_exit_nonzero "case24c --write on reversed marker pair must also fail closed"
assert_eq "$(cat "${ROOT}/flow/README.md")" "${before_content}" "case24c --write must not silently delete content after the reversed start marker"
rm -rf "${ROOT}"

# =====================================================================
# Case 25: command-flags — stale `cenci <verb>` references (ticket #532,
# Q2 cross-reference: watch/*_cmd.go, docs/cli-conventions.md, skills)
# =====================================================================

# 25a. A `cenci <renamed-verb>` span in a repo-root doc that resolves in none
# of the definition surfaces must fail, with a fix pointer.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/example.md" <<'EOF'
# Example doc

Run `cenci ghost-verb --ghost-flag` to do a thing that was renamed away.
EOF
run_check "${ROOT}"
assert_has_result "command-flags" "fail" "case25a stale cenci command/flag reference"
assert_all_fixes_present "case25a command-flags fail must carry a fix"
rm -rf "${ROOT}"

# 25b. A valid `cenci <verb>` present in a watch/*_cmd.go fixture must not be
# flagged for the doc span that references it.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch"
cat > "${ROOT}/watch/real_cmd.go" <<'EOF'
package main

import "flag"

func realVerbCmd() {
	fs := flag.NewFlagSet("real-verb", flag.ExitOnError)
	_ = fs.Bool("real-flag", false, "real flag")
}
EOF
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/example.md" <<'EOF'
# Example doc

Run `cenci real-verb` to do a real, still-supported thing.
EOF
run_check "${ROOT}"
n_cf_fail="$(count_results "command-flags" "fail")"
is_eq0 "${n_cf_fail}" || fail "case25b: valid cenci command present in watch/*_cmd.go must not fail command-flags (got ${n_cf_fail})"
rm -rf "${ROOT}"

# 25c. Comments and unrelated string literals in Go sources are not command
# or flag registrations and therefore cannot validate stale documentation.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch" "${ROOT}/docs"
cat > "${ROOT}/watch/ghost_cmd.go" <<'EOF'
package main

// fs := flag.NewFlagSet("ghost-verb", flag.ExitOnError)
const note = `fs.Bool("ghost-flag", false, "not registration")`
EOF
cat > "${ROOT}/docs/example.md" <<'EOF'
# Example doc

Run `cenci ghost-verb --ghost-flag`.
EOF
run_check "${ROOT}"
assert_has_result "command-flags" "fail" "case25c comments and unrelated strings cannot register CLI tokens"
rm -rf "${ROOT}"

# =====================================================================
# Case 26: config-examples — config-shaped fenced ```json blocks (ticket #532,
# Q3 cross-reference: the live .cenci/config.json key set)
# =====================================================================

# 26a. A config-shaped block with a renamed/invalid field absent from the
# fixture's live .cenci/config.json schema must fail, with a fix pointer.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/getting-started.md" <<'EOF'
# Getting started

Example `.cenci/config.json`:

```json
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "gateCommandRenamed": "npm test"
}
```
EOF
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26a config example uses a field not present in the live config schema"
assert_all_fixes_present "case26a config-examples fail must carry a fix"
rm -rf "${ROOT}"

# 26b. A malformed (unparseable) config-shaped block must fail with a
# parse-error message, not be silently skipped.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/health-gates.md" <<'EOF'
# Health gates

Example (malformed) `.cenci/config.json` snippet:

```json
{
  "isMonorepo": true,
  "gateCommand": "npm test",
```
EOF
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26b malformed config example fails to parse as JSON"
assert_all_fixes_present "case26b config-examples parse-error fail must carry a fix"
rm -rf "${ROOT}"

# 26c. A config-shaped block whose fields all match the live schema must not
# be flagged.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/getting-started.md" <<'EOF'
# Getting started

Example `.cenci/config.json`:

```json
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "refinement": { "autonomy": "lean", "confirmBeforeApply": false, "automerge": "eligible" },
  "projects": [
    { "slug": "flow", "path": "flow", "gateCommand": "true" }
  ]
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26c: valid config example matching the live schema must not fail config-examples (got ${n_ce_fail})"
rm -rf "${ROOT}"

# 26d. A non-config-shaped json block (e.g. a plugin manifest) must be
# ignored entirely -- no fail or warn triggered by it.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/plugin-example.md" <<'EOF'
# Plugin manifest example

```json
{
  "name": "cenci-sandbox",
  "version": "1.0.0",
  "author": "cenci"
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26d: plugin-manifest-shaped json block must not be flagged by config-examples (got ${n_ce_fail} fail)"
n_ce_warn="$(count_results "config-examples" "warn")"
is_eq0 "${n_ce_warn}" || fail "case26d: plugin-manifest-shaped json block must not warn either (got ${n_ce_warn})"
rm -rf "${ROOT}"

# 26e. Optional-only top-level blocks are detected from the canonical schema.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/security.md" <<'EOF'
# Security config

```json
{
  "security": {
    "sensitivePaths": "wrong"
  }
}
```
EOF
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26e optional-only security block has wrong nested type"
rm -rf "${ROOT}"

# 26e-2 (#1621). security.sensitivePathExemptions is a registered array-of-strings
# key: a valid array passes config-examples, a bare string is a config-schema finding.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/exemptions.md" <<'EOF'
# Sensitive-path exemptions

```json
{
  "security": {
    "sensitivePathExemptions": ["docs/lessons/*"]
  }
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26e-2: a valid sensitivePathExemptions array must not fail config-examples (got ${n_ce_fail})"
sed -i 's|\["docs/lessons/\*"\]|"docs/*"|' "${ROOT}/docs/exemptions.md"
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26e-2 sensitivePathExemptions given as a string instead of an array of strings fails"
rm -rf "${ROOT}"

# 26e-3 (#1708). sizing.generatedPaths is a registered array-of-strings key
# under the top-level sizing object: a valid array passes config-examples, a bare
# string is a config-schema finding.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/generated-paths.md" <<'EOF'
# Generated paths

```json
{
  "sizing": {
    "generatedPaths": ["docs/api/generated/"]
  }
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26e-3: a valid sizing.generatedPaths array must not fail config-examples (got ${n_ce_fail})"
sed -i 's|\["docs/api/generated/"\]|"docs/api/generated/"|' "${ROOT}/docs/generated-paths.md"
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26e-3 generatedPaths given as a string instead of an array of strings fails"
rm -rf "${ROOT}"

# 26e-4 (#2032). uiEvidence.sources and uiEvidence.locales are registered
# array-of-strings keys under the top-level uiEvidence object: valid arrays pass
# config-examples, a bare string for either field is a config-schema finding.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
write_ui_evidence_example() { # <sources json> <locales json>
  cat > "${ROOT}/docs/ui-evidence.md" <<EOF
# UI evidence

\`\`\`json
{
  "uiEvidence": {
    "sources": $1,
    "locales": $2
  }
}
\`\`\`
EOF
}
write_ui_evidence_example '["gallery", "gist"]' '["en-US", "it-IT"]'
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26e-4: valid uiEvidence arrays must not fail config-examples (got ${n_ce_fail})"
write_ui_evidence_example '"gist"' '["en-US", "it-IT"]'
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26e-4 uiEvidence.sources given as a string instead of an array of strings fails"
write_ui_evidence_example '["gallery", "gist"]' '"en-US"'
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26e-4 uiEvidence.locales given as a string instead of an array of strings fails"
rm -rf "${ROOT}"

# 26f. playwrightCli is a configure-owned optional boolean.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/playwright.md" <<'EOF'
# Playwright config

```json
{
  "playwrightCli": true
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26f: valid playwrightCli boolean must not fail config-examples (got ${n_ce_fail})"
sed -i 's/"playwrightCli": true/"playwrightCli": "true"/' "${ROOT}/docs/playwright.md"
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26f wrong playwrightCli type fails"
rm -rf "${ROOT}"

# 26g. Optional-only refinement examples are recognized without any other
# config signal key, and the new independent controls retain their JSON types.
ROOT="$(mktemp -d)" || exit 1
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/refinement.md" <<'EOF'
# Refinement config

```json
{ "refinement": { "autonomy": "interactive", "confirmBeforeApply": true, "automerge": "off" } }
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case26g: optional-only refinement config must not fail (got ${n_ce_fail})"
sed -i 's/"confirmBeforeApply": true/"confirmBeforeApply": "true"/' "${ROOT}/docs/refinement.md"
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26g wrong refinement confirmation boolean type fails"
sed -i 's/"confirmBeforeApply": "true"/"confirmBeforeApply": true/; s/"automerge": "off"/"automerge": true/' "${ROOT}/docs/refinement.md"
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case26g wrong refinement automerge enum type fails"
rm -rf "${ROOT}"

# =====================================================================
# Case 27: roadmap-status — docs/roadmap.md name-reference staleness only
# (ticket #532; label words like `Planned`/`Working` must never false-positive)
# =====================================================================

# 27a. docs/roadmap.md naming a deleted docs/gone.md and a missing
# /cenci:ghost skill must produce two fails.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/roadmap.md" <<'EOF'
# Roadmap

- See `docs/gone.md` for background (file was deleted).
- The `/cenci:ghost` skill will land in a future milestone.
EOF
run_check "${ROOT}"
n_rm_fail="$(count_results "roadmap-status" "fail")"
[[ "${n_rm_fail:-0}" =~ ^[0-9]+$ ]] && [[ "${n_rm_fail}" -ge 2 ]] || fail "case27a: expected >=2 roadmap-status fails (deleted doc + missing skill), got ${n_rm_fail:-N/A}"
assert_all_fixes_present "case27a roadmap-status fails must carry a fix"
rm -rf "${ROOT}"

# 27b. Label words like `Planned`/`Working` appearing in roadmap.md must not
# be misread as broken file/skill references.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/roadmap.md" <<'EOF'
# Roadmap

- Ticket #532 status: `Planned`.
- Ticket #533 status: `Working`.
- Ticket #534 status: `Refined`.
EOF
run_check "${ROOT}"
n_rm_fail="$(count_results "roadmap-status" "fail")"
is_eq0 "${n_rm_fail}" || fail "case27b: label words like Planned/Working must not be flagged as broken references (got ${n_rm_fail} fail)"
rm -rf "${ROOT}"

# =====================================================================
# Case 28: watch/sandbox --changed relevance mapping (ticket #532, Q4:
# relevance-mapping-only -- watch/** and sandbox/** stop being silent no-ops
# for the cross-project checks, but existing flow-scoped check bodies are
# unaffected)
# =====================================================================

# 28a. `--changed watch/foo_cmd.go` must trigger command-flags and
# roadmap-status (not a silent no-op).
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
run_check "${ROOT}" --changed watch/foo_cmd.go
assert_check_ran "command-flags" "case28a watch/foo_cmd.go must trigger command-flags (not a silent no-op)"
assert_check_ran "roadmap-status" "case28a watch/foo_cmd.go must trigger roadmap-status (not a silent no-op)"
rm -rf "${ROOT}"

# 28b. `--changed sandbox/lib/x.sh` must trigger roadmap-status via the new
# file_under_project mechanism (not a silent no-op). file_under_project maps
# a changed path to a *configured* project's directory, so this fixture's
# .cenci/config.json must register "sandbox" as a project (setup_base's base
# config only registers "flow") for the mapping to have anything to match --
# without this, the assertion below could never legitimately pass regardless
# of the checker's implementation.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cat > "${ROOT}/.cenci/config.json" <<'EOF'
{
  "isMonorepo": true,
  "guidanceLocation": "AGENTS.md",
  "projects": [
    { "slug": "flow", "path": "flow", "gateCommand": "true" },
    { "slug": "sandbox", "path": "sandbox", "gateCommand": "true" }
  ]
}
EOF
run_check "${ROOT}" --changed sandbox/lib/x.sh
assert_check_ran "roadmap-status" "case28b sandbox/lib/x.sh must trigger roadmap-status via file_under_project (not a silent no-op)"
rm -rf "${ROOT}"

# 28c. Existing flow-only check bodies (e.g. invalid-json) stay flow-scoped:
# a broken watch/*.json file must not be picked up by invalid-json's body,
# even though it is relevant under --changed (per Q4, only is_relevant's
# --changed mapping and the three new checks gain project awareness).
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch"
printf '{ "broken": true, oops' > "${ROOT}/watch/broken.json"
run_check "${ROOT}" --changed watch/broken.json
n_ij_fail="$(count_results "invalid-json" "fail")"
is_eq0 "${n_ij_fail}" || fail "case28c: invalid-json check body must stay flow-scoped and not fail on watch/broken.json (got ${n_ij_fail})"
rm -rf "${ROOT}"

# =====================================================================
# Case 29: command-flags tokenizer/corpus fix cycle (ticket #532 review
# round 2, item A) -- placeholder/bracket-shaped doc phrasing must not be
# required to match a definition surface verbatim, and a command dispatched
# only from a main.go-style file (no *_cmd.go) must still resolve.
# =====================================================================

# 29a. A doc's shortened bracket-flag phrasing (`[--volumes]`) must resolve
# against a definition surface whose real text has additional bracketed
# flags (`[--images] [--volumes]`) -- the bracketed token must stop the verb
# chain instead of forcing the whole span to match verbatim.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch"
cat > "${ROOT}/watch/sandbox_cmd.go" <<'EOF'
package main

import "flag"

func sandboxPruneCmd() {
	fs := flag.NewFlagSet("sandbox prune", flag.ExitOnError)
	_ = fs
}
EOF
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/example.md" <<'EOF'
# Example doc

Run `cenci sandbox prune [--volumes]` to clean up.
EOF
run_check "${ROOT}"
n_cf_fail="$(count_results "command-flags" "fail")"
is_eq0 "${n_cf_fail}" || fail "case29a: doc's bracketed-flag phrasing must resolve against a corpus fixture with additional bracketed flags (got ${n_cf_fail})"
rm -rf "${ROOT}"

# 29b. A command dispatched only from a main.go-style fixture (not a
# *_cmd.go file) must still resolve -- watch/main.go is part of the corpus.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch"
cat > "${ROOT}/watch/main.go" <<'EOF'
package main

func main() {
	switch "doctor" {
	case "doctor":
	}
}
EOF
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/example2.md" <<'EOF'
# Example doc

Run `cenci doctor` to check your setup.
EOF
run_check "${ROOT}"
n_cf_fail="$(count_results "command-flags" "fail")"
is_eq0 "${n_cf_fail}" || fail "case29b: a command defined only in a main.go-style fixture must resolve (got ${n_cf_fail})"
rm -rf "${ROOT}"

# =====================================================================
# Case 30: extract_json_blocks must not silently drop an unterminated
# ```json fence (ticket #532 review round 2, item B) -- a fenced block that
# is opened but never closed before EOF must still produce a result.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/unterminated.md" <<'EOF'
# Unterminated example

```json
{
  "isMonorepo": true,
  "gateCommand": "npm test"
EOF
run_check "${ROOT}"
assert_has_result "config-examples" "fail" "case30 unterminated \`\`\`json fence must still produce a config-examples result, not be silently ignored"
assert_all_fixes_present "case30 config-examples fail must carry a fix"
rm -rf "${ROOT}"

# =====================================================================
# Case 31: config-version — .cenci/config.json's configVersion stamp vs the
# bundled flow plugin version (advisory: warn, never fail). The staleness
# decision itself is owned by hooks/scripts/check-config-staleness.sh (see
# its own test file); these cases pin check.sh's wiring of that resolver.
# =====================================================================

# 31a: configVersion behind the plugin's major.minor -> warn with both versions
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '.configVersion = "0.0.1"' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp" \
  && mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}" --write   # bootstrap generated sections, as in case 1
run_check "${ROOT}"
assert_exit_zero "case31a stale configVersion is advisory (warn must not block default mode)"
assert_has_result "config-version" "warn" "case31a stale configVersion warns"
assert_contains "${REPORT_TEXT}" "0.0.1" "case31a warn names the stamped version"
assert_contains "${REPORT_TEXT}" "/cenci:configure" "case31a fix points at configure"
assert_all_fixes_present "case31a config-version warn must carry a fix"
rm -rf "${ROOT}"

# 31b: config without configVersion (pre-stamping configure) -> warn
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq 'del(.configVersion)' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp" \
  && mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "config-version" "warn" "case31b unstamped config warns"
assert_all_fixes_present "case31b config-version warn must carry a fix"
rm -rf "${ROOT}"

# 31c: configVersion ahead of the plugin (downgrade) -> pass, never a nag
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '.configVersion = "999.999.999"' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp" \
  && mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "config-version" "pass" "case31c ahead-of-plugin config passes"
n_cv_warn="$(count_results "config-version" "warn")"
is_eq0 "${n_cv_warn}" || fail "case31c: ahead-of-plugin config must not warn (got ${n_cv_warn})"
rm -rf "${ROOT}"

# 31d: patch-only drift stays current -> pass (re-run nags are reserved for
# minor/major feature bumps)
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
FLOW_PLUGIN_MM="$(printf '%s' "${FLOW_PLUGIN_VERSION}" | cut -d. -f1,2)"
jq --arg v "${FLOW_PLUGIN_MM}.999" '.configVersion = $v' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp" \
  && mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "config-version" "pass" "case31d patch-only drift passes"
rm -rf "${ROOT}"

# 31e: --changed narrowing — unrelated file skips the check entirely; a
# changed .cenci/config.json runs it
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
run_check "${ROOT}" --changed flow/skills/sample/SKILL.md
assert_no_result "config-version" "case31e config-version not relevant to an unrelated changed file"
run_check "${ROOT}" --changed .cenci/config.json
assert_check_ran "config-version" "case31e config-version runs when .cenci/config.json changed"
rm -rf "${ROOT}"

# 31f-31i (#1245): the warn names the config keys a configure re-run would ask
# about. The configureOffered ledger is built from the REAL question table so
# these cases track the table: every ID is ledgered except the ones under test.
QUESTION_TABLE="${FLOW_DIR}/skills/configure/question-keys.json"

# ledger_without <id>... — JSON array of every table ID except the given ones.
ledger_without() {
  jq -c '[.questions[].id] - $ARGS.positional' "${QUESTION_TABLE}" --args "$@" 2>/dev/null
}

# config_version_message — the config-version result's message(s), joined.
# Reading the result (not REPORT_TEXT) keeps other checks' text out of scope.
config_version_message() {
  printf '%s' "${REPORT_JSON}" | jq -r \
    '[.results[]? | select(.check == "config-version") | .message] | join(" | ")' 2>/dev/null
}

# set_config <root> <jq-filter> <ledger-json> — rewrites the base fixture's
# config: filter applied, then configureOffered set to the given ledger.
set_config() {
  local root="$1" filter="$2" ledger="$3"
  jq --argjson ledger "${ledger}" "${filter} | .configureOffered = \$ledger" \
    "${root}/.cenci/config.json" > "${root}/.cenci/config.json.tmp" \
    && mv "${root}/.cenci/config.json.tmp" "${root}/.cenci/config.json"
}

# 31f: stale config missing planning + automerge -> warn naming exactly them
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
LEDGER="$(ledger_without planning automerge)"
[[ -n "${LEDGER}" ]] || fail "case31f: could not build the ledger from ${QUESTION_TABLE}"
set_config "${ROOT}" '.configVersion = "0.0.1"' "${LEDGER}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_exit_zero "case31f stale config with missing keys is still advisory"
assert_has_result "config-version" "warn" "case31f stale config warns"
MSG="$(config_version_message)"
assert_contains "${MSG}" "planning" "case31f warn names the missing planning key"
assert_contains "${MSG}" "automerge" "case31f warn names the missing automerge key"
[[ "${MSG}" != *cicd* ]] || fail "case31f: warn must not name a ledgered key (cicd): ${MSG}"
assert_contains "${MSG}" "0.0.1" "case31f warn still names the stamped version"
assert_all_fixes_present "case31f config-version warn must carry a fix"
rm -rf "${ROOT}"

# 31g: unstamped config missing planning + automerge -> warn naming them
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
LEDGER="$(ledger_without planning automerge)"
[[ -n "${LEDGER}" ]] || fail "case31g: could not build the ledger from ${QUESTION_TABLE}"
set_config "${ROOT}" 'del(.configVersion)' "${LEDGER}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_exit_zero "case31g unstamped config with missing keys is still advisory"
assert_has_result "config-version" "warn" "case31g unstamped config warns"
MSG="$(config_version_message)"
assert_contains "${MSG}" "planning" "case31g warn names the missing planning key"
assert_contains "${MSG}" "automerge" "case31g warn names the missing automerge key"
[[ "${MSG}" != *cicd* ]] || fail "case31g: warn must not name a ledgered key (cicd): ${MSG}"
assert_all_fixes_present "case31g config-version warn must carry a fix"
rm -rf "${ROOT}"

# 31h: stale config with nothing missing -> still warns, no key sentence
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
LEDGER="$(ledger_without)"
[[ -n "${LEDGER}" ]] || fail "case31h: could not build the ledger from ${QUESTION_TABLE}"
set_config "${ROOT}" '.configVersion = "0.0.1"' "${LEDGER}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_exit_zero "case31h stale config is advisory"
assert_has_result "config-version" "warn" "case31h stale config warns even with nothing missing"
MSG="$(config_version_message)"
assert_contains "${MSG}" "0.0.1" "case31h warn names the stamped version"
[[ "${MSG}" != *"would ask"* ]] || fail "case31h: nothing is missing, so the warn must not say a re-run would ask: ${MSG}"
assert_all_fixes_present "case31h config-version warn must carry a fix"
rm -rf "${ROOT}"

# 31i: no .cenci/config.json -> config-version is skipped (the absent state)
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "config-version" "skip" "case31i absent config skips config-version"
n_cv_warn="$(count_results "config-version" "warn")"
is_eq0 "${n_cv_warn}" || fail "case31i: absent config must not warn (got ${n_cv_warn})"
rm -rf "${ROOT}"

# =====================================================================
# Ticket #666 checker hardening
# =====================================================================

# Case 32: every generated marker pair is required, including the case where
# both halves of one pair are absent.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
grep -v 'cenci-maintain:docs-nav:' "${ROOT}/flow/README.md" > "${ROOT}/flow/README.md.tmp"
mv "${ROOT}/flow/README.md.tmp" "${ROOT}/flow/README.md"
run_check "${ROOT}"
assert_has_result "stale-generated" "fail" "case32 an entirely missing marker pair fails"
assert_contains "${REPORT_TEXT}" "docs-nav" "case32 names the missing marker pair"
rm -rf "${ROOT}"

# Case 33: a clean generated-section comparison emits an explicit pass.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}"
assert_has_result "stale-generated" "pass" "case33 clean generated sections emit a pass"
rm -rf "${ROOT}"

# Case 34: zero structural test scripts is a failure, never a vacuous pass.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/flow/tests/sample.test.sh"
run_check "${ROOT}"
assert_has_result "structural-tests" "fail" "case34 zero structural tests fails"
rm -rf "${ROOT}"

# Case 35: scripts/ references resolve relative to their owning skill. A
# same-named script under another skill must not mask the missing owner file.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/flow/skills/demo/scripts/helper.sh"
mkdir -p "${ROOT}/flow/skills/other/scripts"
cat > "${ROOT}/flow/skills/other/SKILL.md" <<'EOF'
---
name: other
description: "Other fixture skill."
---

Uses `scripts/helper.sh`.
EOF
cat > "${ROOT}/flow/skills/other/scripts/helper.sh" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
run_check "${ROOT}"
assert_has_result "broken-refs" "fail" "case35 duplicate basename in another skill cannot satisfy owner-relative reference"
assert_contains "${REPORT_TEXT}" "flow/skills/demo" "case35 identifies the owning skill"
rm -rf "${ROOT}"

# Case 36: phase, mode, and Codex companion files participate in dependency
# indexes, not only the owning SKILL.md.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/phases" "${ROOT}/flow/skills/demo/modes"
cat > "${ROOT}/flow/skills/demo/phases/phase-one.md" <<'EOF'
Use the `phase-agent`.
EOF
cat > "${ROOT}/flow/skills/demo/modes/sample.md" <<'EOF'
Use the `mode-agent`.
EOF
cat > "${ROOT}/flow/skills/demo/codex.md" <<'EOF'
Use the `codex-agent`.
EOF
for agent in phase-agent mode-agent codex-agent; do
  cat > "${ROOT}/flow/agents/${agent}.md" <<EOF
---
name: ${agent}
description: "${agent} fixture."
---
EOF
done
run_check "${ROOT}" --write
README_CONTENT="$(cat "${ROOT}/flow/README.md")"
assert_contains "${README_CONTENT}" '| `phase-agent` | phase-agent fixture. | demo |' "case36 phase dependency is indexed"
assert_contains "${README_CONTENT}" '| `mode-agent` | mode-agent fixture. | demo |' "case36 mode dependency is indexed"
assert_contains "${README_CONTENT}" '| `codex-agent` | codex-agent fixture. | demo |' "case36 Codex dependency is indexed"
assert_contains "${README_CONTENT}" '| Skill | Procedure files | Reference skills | Scripts | Agents |' "case36 dependency index names its procedure-files column"
assert_contains "${README_CONTENT}" 'codex.md, modes/sample.md, phases/phase-one.md' "case36 dependency index lists Codex, mode, and phase files"
rm -rf "${ROOT}"

# Case 37: CLI documentation never validates itself. Repeating a stale
# command and flag in convention/skill prose cannot make them canonical.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/cli-conventions.md" <<'EOF'
Run `cenci ghost-verb --ghost-flag`.
EOF
cat >> "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'

Also run `cenci ghost-verb --ghost-flag`.
EOF
run_check "${ROOT}"
assert_has_result "command-flags" "fail" "case37 stale command repeated only in docs still fails"
rm -rf "${ROOT}"

# Case 38: commands and flags registered in Go CLI source remain valid.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/watch" "${ROOT}/docs"
cat > "${ROOT}/watch/real_cmd.go" <<'EOF'
package main

import "flag"

func realCmd(args []string) {
	fs := flag.NewFlagSet("real-verb", flag.ContinueOnError)
	_ = fs.Bool("real-flag", false, "fixture flag")
}
EOF
cat > "${ROOT}/docs/example.md" <<'EOF'
Run `cenci real-verb --real-flag`.
EOF
run_check "${ROOT}"
n_cf_fail="$(count_results "command-flags" "fail")"
is_eq0 "${n_cf_fail}" || fail "case38 Go-registered command and flag must pass (got ${n_cf_fail})"
rm -rf "${ROOT}"

# Case 39: canonical config metadata covers optional nested fields even when
# the live fixture omits them, and rejects wrong nesting/types.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/optional-config.md" <<'EOF'
```json
{
  "maintenance": {
    "enabled": true,
    "checkDuringImplement": false,
    "remindAfterDays": 14,
    "generatedDocs": true
  }
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case39a absent optional maintenance schema fields must pass (got ${n_ce_fail})"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/wrong-config.md" <<'EOF'
```json
{
  "generatedDocs": true,
  "maintenance": {
    "enabled": "yes"
  }
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
[[ "${n_ce_fail:-0}" =~ ^[0-9]+$ ]] && [[ "${n_ce_fail}" -ge 2 ]] || fail "case39b wrong config nesting and type must each fail (got ${n_ce_fail:-N/A})"
rm -rf "${ROOT}"

# Case 39c: schema paths carrying two [] array markers (e.g.
# projects[].stack.testing[]) must match literally — an unquoted bash pattern
# match misparses them as bracket expressions and falsely rejects a
# schema-valid array example.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
cat > "${ROOT}/docs/array-testing-config.md" <<'EOF'
```json
{
  "isMonorepo": true,
  "projects": [
    { "slug": "api", "path": "api", "stack": { "testing": ["xunit", "jasmine"] } }
  ]
}
```
EOF
run_check "${ROOT}"
n_ce_fail="$(count_results "config-examples" "fail")"
is_eq0 "${n_ce_fail}" || fail "case39c projects[].stack.testing array example is schema-valid and must not fail config-examples (got ${n_ce_fail})"
rm -rf "${ROOT}"

# Case 40: the hand-curated client matrix row set is exactly the union of
# portable and user-invocable skills.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_fixture_client_matrix "${ROOT}"
sed -i '/`demo`/d' "${ROOT}/flow/README.md"
run_check "${ROOT}"
assert_has_result "capability-table" "fail" "case40a missing expected client row fails"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_fixture_client_matrix "${ROOT}"
sed -i 's/`demo`/`renamed-demo`/' "${ROOT}/flow/README.md"
run_check "${ROOT}"
n_cap_fail="$(count_results "capability-table" "fail")"
[[ "${n_cap_fail:-0}" =~ ^[0-9]+$ ]] && [[ "${n_cap_fail}" -ge 2 ]] || fail "case40b renamed row reports missing and unexpected entries (got ${n_cap_fail:-N/A})"
rm -rf "${ROOT}"

# Case 41: configured project paths cannot escape the repository.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '(.projects[] | select(.slug=="flow") | .path) = "../outside"' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_exit_nonzero "case41 escaping project path is rejected"
assert_contains "${REPORT_TEXT}" "escapes repository root" "case41 path diagnostic is explicit"
rm -rf "${ROOT}"

# Case 41b: symlink escapes, including a missing tail below a symlink
# ancestor, fail closed and never execute the configured gate.
for project_path in linked linked/missing; do
  ROOT="$(mktemp -d)"
  OUTSIDE="$(mktemp -d)"
  setup_base "${ROOT}"
  ln -s "${OUTSIDE}" "${ROOT}/linked"
  jq --arg path "$project_path" '
    (.projects[] | select(.slug=="flow") | .path) = $path |
    (.projects[] | select(.slug=="flow") | .gateCommand) = "touch gate-ran"
  ' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
  mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
  run_check "${ROOT}"
  assert_exit_nonzero "case41b symlink escaping project path is rejected"
  assert_has_result "gate-command" "skip" "case41b unsafe path skips executable gate"
  [[ ! -e "${OUTSIDE}/gate-ran" ]] || fail "case41b unsafe project path executed a gate outside the repository"
  rm -rf "${ROOT}" "${OUTSIDE}"
done

# Case 41c: path safety remains portable when a host realpath rejects GNU -m.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
mkdir -p "${ROOT}/bin"
cat > "${ROOT}/bin/realpath" <<'EOF'
#!/usr/bin/env bash
echo "fixture realpath must not be called" >&2
exit 2
EOF
chmod +x "${ROOT}/bin/realpath"
PATH="${ROOT}/bin:${PATH}" run_check "${ROOT}"
assert_exit_zero "case41c checker does not depend on GNU realpath -m"
[[ "${REPORT_TEXT}" != *"fixture realpath"* ]] || fail "case41c checker invoked realpath"
rm -rf "${ROOT}"

# Case 41d (#1191): the agent-roles check reaches the validator only through
# check-agent-role-drift.sh --plain. Clean (with unverified notes) passes, drift
# warns, and a missing Python 3.11+ is a distinct warn — never skip, never
# "invalid".
agent_roles_field() {  # agent_roles_field <status> <jq-field> — field of the agent-roles result
  printf '%s' "${REPORT_JSON}" | jq -r --arg s "$1" --arg f "$2" \
    '[.results[]? | select(.check=="agent-roles" and .status==$s)][0][$f] // ""' 2>/dev/null
}

write_agent_role() {  # write_agent_role <root> <stem> [extra toml lines...]
  local root="$1" stem="$2"; shift 2
  mkdir -p "${root}/.codex/agents"
  {
    printf 'name = "%s"\n' "${stem}"
    printf 'description = "A test role."\n'
    printf 'developer_instructions = "Do the thing."\n'
    local line
    for line in "$@"; do printf '%s\n' "${line}"; done
  } > "${root}/.codex/agents/${stem}.toml"
}

# Clean role files pass with no notes.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
write_agent_role "${ROOT}" planner
run_check "${ROOT}"
assert_has_result "agent-roles" "pass" "case41d clean role files pass"
assert_no_result_status "agent-roles" "warn" "case41d clean role files do not warn"
assert_no_result_status "agent-roles" "skip" "case41d clean role files are not skipped"
rm -rf "${ROOT}"

# Unverified key: pass, and the unverified key is listed.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
write_agent_role "${ROOT}" planner 'retirement_plan = "none"'
run_check "${ROOT}"
assert_has_result "agent-roles" "pass" "case41d unverified-only role files pass"
assert_no_result_status "agent-roles" "warn" "case41d unverified-only role files do not warn"
assert_contains "$(agent_roles_field pass message)" "retirement_plan" "case41d pass lists the unverified key"
rm -rf "${ROOT}"

# Drift: warn with the failing finding and a non-empty fix.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
write_agent_role "${ROOT}" planner 'retirement_plan = "none"'
printf 'name = "implementer"\ndeveloper_instructions = "Do the thing."\n' > "${ROOT}/.codex/agents/implementer.toml"
run_check "${ROOT}"
assert_has_result "agent-roles" "warn" "case41d drift warns"
assert_no_result_status "agent-roles" "pass" "case41d drift is not a pass"
assert_contains "$(agent_roles_field warn message)" "missing-field" "case41d drift message names the failing finding"
[[ "$(agent_roles_field warn message)" != *"retirement_plan"* ]] || fail "case41d drift message must not list the unverified note"
[[ -n "$(agent_roles_field warn fix)" ]] || fail "case41d drift warn carries a fix"
rm -rf "${ROOT}"

# Unavailable (stub python3 cannot import tomllib): a distinct warn naming
# Python 3.11+ with an install fix.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
write_agent_role "${ROOT}" planner
mkdir -p "${ROOT}/bin"
printf '#!/bin/sh\nexit 1\n' > "${ROOT}/bin/python3"
chmod +x "${ROOT}/bin/python3"
PATH="${ROOT}/bin:${PATH}" run_check "${ROOT}"
assert_has_result "agent-roles" "warn" "case41d unavailable is a warn"
assert_no_result_status "agent-roles" "skip" "case41d unavailable is never a skip"
assert_no_result_status "agent-roles" "pass" "case41d unavailable is not a pass"
assert_contains "$(agent_roles_field warn message)" "Python 3.11+" "case41d unavailable message names the prerequisite"
assert_contains "$(agent_roles_field warn fix)" "Install Python 3.11" "case41d unavailable fix says how to install"
UNAVAILABLE_LOWER="$(printf '%s %s' "$(agent_roles_field warn message)" "$(agent_roles_field warn fix)" | tr '[:upper:]' '[:lower:]')"
[[ "${UNAVAILABLE_LOWER}" != *invalid* ]] || fail "case41d unavailable must never say 'invalid' (got: ${UNAVAILABLE_LOWER})"
rm -rf "${ROOT}"

# Case 42: advisory mode is repository-read-only, emits pure JSON on stdout,
# and explicitly skips executable/network checks.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
rm -f "${ROOT}/.cenci/maintain-report.json"
cat > "${ROOT}/flow/tests/sample.test.sh" <<'EOF'
#!/usr/bin/env bash
touch advisory-structural-ran
exit 0
EOF
jq '(.projects[] | select(.slug=="flow") | .gateCommand) = "touch advisory-gate-ran"' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
BEFORE_HASHES="$(find "${ROOT}" -type f ! -path '*/.git/*' -print0 | sort -z | xargs -0 sha256sum)"
run_advisory "${ROOT}"
assert_exit_zero "case42 advisory clean run exits zero"
jq -e '.summary.mode == "advisory"' <<< "${REPORT_STDOUT}" >/dev/null 2>&1 || fail "case42 advisory stdout is one valid JSON report"
assert_has_result "structural-tests" "pass" "case42 structural tests run (read-only discovery) even in advisory mode"
assert_has_result "gate-command" "skip" "case42 gate command explicitly skips"
assert_has_result "github-labels" "skip" "case42 GitHub check explicitly skips"
[[ ! -e "${ROOT}/advisory-gate-ran" && ! -e "${ROOT}/advisory-structural-ran" ]] || fail "case42 advisory executed a skipped check"
[[ ! -e "${ROOT}/.cenci/maintain-report.json" ]] || fail "case42 advisory wrote the default report"
AFTER_HASHES="$(find "${ROOT}" -type f ! -path '*/.git/*' -print0 | sort -z | xargs -0 sha256sum)"
assert_eq "${AFTER_HASHES}" "${BEFORE_HASHES}" "case42 advisory must not mutate repository files"
rm -rf "${ROOT}"

# Case 43: --report-file selects an explicit report, and report-write
# failures exit 2 without printing a summary.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
run_explicit_report "${ROOT}" "${ROOT}/.cenci/custom-report.json" --strict
assert_exit_zero "case43a strict explicit report succeeds"
jq -e '.summary.mode == "strict"' <<< "${REPORT_JSON}" >/dev/null 2>&1 || fail "case43a strict explicit report is valid JSON"
[[ ! -e "${ROOT}/.cenci/maintain-report.json" ]] || fail "case43a explicit report also wrote the default"

printf 'not a directory\n' > "${ROOT}/blocked-parent"
run_explicit_report "${ROOT}" "${ROOT}/blocked-parent/report.json"
assert_exit_two "case43b report write failure exits 2"
[[ "${REPORT_TEXT}" != *"summary:"* ]] || fail "case43b report write failure printed a summary"
[[ ! -e "${ROOT}/.cenci/maintain-report.json" ]] || fail "case43b failure wrote the default report"

mkdir -p "${ROOT}/report-is-directory"
run_explicit_report "${ROOT}" "${ROOT}/report-is-directory"
assert_exit_two "case43c directory report destination exits 2"
[[ "${REPORT_TEXT}" != *"summary:"* ]] || fail "case43c directory report destination printed a summary"
rm -rf "${ROOT}"

# Case 44: generatedDocs=false skips only generated-section maintenance.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '.maintenance = {"generatedDocs": false}' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "stale-generated" "skip" "case44 generatedDocs=false explicitly skips generated sections"
assert_has_result "front-matter" "pass" "case44 core checks still run"
assert_has_result "structural-tests" "pass" "case44 executable checks still run outside advisory"
rm -rf "${ROOT}"

# Case 44b: structural-tests discovery reaches nested subdirectories (e.g.
# tests/parity/-shaped paths) -- the divergence this ticket exists to close:
# the old check_structural_tests glob (flow/tests/*.test.sh, non-recursive)
# missed tests/parity/parity.test.sh entirely.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/tests/parity"
cat > "${ROOT}/flow/tests/parity/nested.test.sh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
echo "nested.test.sh: failures=0"
exit 0
EOF
run_check "${ROOT}"
assert_has_result "structural-tests" "pass" "case44b nested tests/parity/*.test.sh is discovered"
N_STRUCTURAL_FAIL="$(count_results "structural-tests" "fail")"
is_eq0 "${N_STRUCTURAL_FAIL}" || fail "case44b nested suite unexpectedly failed discovery (count=${N_STRUCTURAL_FAIL})"
rm -rf "${ROOT}"

# Case 44c: --changed relevance widened to flow/*.test.sh (ticket #720) -- a
# changed suite outside flow/tests/ still triggers structural-tests in
# --changed mode, closing the same enumeration divergence one level up
# (is_relevant's structural-tests mapping now matches any flow/**/*.test.sh,
# not just flow/tests/*.test.sh).
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
run_check "${ROOT}" --changed flow/codex/hooks.test.sh
assert_check_ran "structural-tests" "case44c --changed flow/codex/*.test.sh triggers structural-tests (widened is_relevant)"
rm -rf "${ROOT}"

# =====================================================================
# Case 45: context-budget is config-driven -- an over-cap Critical Rules
# section in a non-flow configured project's AGENTS.md (ticket #753) fails
# the same way a flow-scoped breach would, naming that project's file.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" "watch"
{
  echo "# Project: watch"
  echo
  echo "## Critical Rules"
  for i in $(seq 1 11); do echo "- Watch rule number ${i}."; done
} > "${ROOT}/watch/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case45 non-flow project Critical Rules exceeds threshold"
assert_contains "${REPORT_TEXT}" "watch/AGENTS.md" "case45 report names the non-flow project's AGENTS.md"
rm -rf "${ROOT}"

# =====================================================================
# Case 46: context-budget's docs/*.md scan is likewise config-driven -- an
# over-cap ## Rules topic doc under a non-flow project's docs/ fails,
# naming that file.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" "watch"
{
  echo "# Watch topic"
  echo
  echo "## Rules"
  for i in $(seq 1 26); do echo "- Watch topic rule number ${i}."; done
} > "${ROOT}/watch/docs/topic.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case46 non-flow project topic-doc Rules section exceeds threshold"
assert_contains "${REPORT_TEXT}" "watch/docs/topic.md" "case46 report names the non-flow project's topic doc"
rm -rf "${ROOT}"

# =====================================================================
# Case 47: new per-bullet length cap (300 chars), scoped to AGENTS.md's
# ## Critical Rules only -- a single over-length bullet fails with a fix,
# while the identical bullet text in a topic doc's ## Rules section (not
# length-capped, per plan) produces no context-budget result at all.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
LONG_BULLET_BODY="$(printf 'A%.0s' $(seq 1 398))"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo "- ${LONG_BULLET_BODY}"
  echo "- Rule three."
} > "${ROOT}/AGENTS.md"
{
  echo "# Sample topic"
  echo
  echo "## Rules"
  echo "- Sample rule one."
  echo "- ${LONG_BULLET_BODY}"
} > "${ROOT}/flow/docs/sample-topic.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case47 over-length (400-char) Critical Rules bullet fails"
assert_all_fixes_present "case47 length-cap fail must carry a fix"
N_CB_FAIL_47="$(count_results "context-budget" "fail")"
[[ "${N_CB_FAIL_47}" -eq 1 ]] || fail "case47: expected exactly 1 context-budget fail (topic-doc ## Rules bullets are not length-capped), got ${N_CB_FAIL_47}"
N_TOPIC_LEN_47="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and (.target|test("sample-topic.md")))] | length' 2>/dev/null)"
is_eq0 "${N_TOPIC_LEN_47}" || fail "case47: topic-doc ## Rules bullets must not be length-capped, got ${N_TOPIC_LEN_47} context-budget result(s) naming sample-topic.md"
rm -rf "${ROOT}"

# =====================================================================
# Case 47b (Q2 regression): the loophole-closing case -- the same
# over-length bullet content hard-wrapped across three source lines, each
# individually under 300 chars, must still fail once its logical bullet is
# reassembled by joining continuation lines.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
WRAP_A="$(printf 'A%.0s' $(seq 1 100))"
WRAP_B="$(printf 'B%.0s' $(seq 1 100))"
WRAP_C="$(printf 'C%.0s' $(seq 1 100))"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo "- ${WRAP_A}"
  echo "${WRAP_B}"
  echo "${WRAP_C}"
  echo "- Rule three."
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case47b hard-wrapped bullet (3 lines, each <300 chars) still exceeds the length cap once joined"
N_JOINED_LEN_MSG="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and .status=="fail" and (.message|test("chars \\(max 300\\)")))] | length' 2>/dev/null)"
is_ge1 "${N_JOINED_LEN_MSG}" || fail "case47b: expected a context-budget fail whose message reports the joined length against the 300-char cap, got ${N_JOINED_LEN_MSG:-N/A}"
rm -rf "${ROOT}"

# =====================================================================
# Case 48: anti-evasion warn -- a non-rule-ledger ## section with >=5
# top-level bullets warns (never fails); the same bullet count under an
# allowlisted structural heading is silent; heading matching is exact and
# case-sensitive (Q3), so a lowercase variant of an allowlisted heading is
# NOT exempt and still warns.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo
  echo "## Deployment patterns"
  for i in $(seq 1 6); do echo "- Deployment bullet ${i}."; done
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "warn" "case48a non-allowlisted ## section with >=5 bullets triggers the anti-evasion warn"
assert_exit_zero "case48a default mode: anti-evasion warn alone does not block"
run_check "${ROOT}" --strict
assert_exit_nonzero "case48a --strict mode: anti-evasion warn blocks"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo
  echo "## Project Structure"
  for i in $(seq 1 6); do echo "- Structure bullet ${i}."; done
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
N_EVASION_ALLOWLISTED="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and .status=="warn" and (.message|test("Project Structure")))] | length' 2>/dev/null)"
is_eq0 "${N_EVASION_ALLOWLISTED}" || fail "case48b allowlisted heading ## Project Structure must not trigger the anti-evasion warn, got ${N_EVASION_ALLOWLISTED}"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo
  echo "## project structure"
  for i in $(seq 1 6); do echo "- lowercase structure bullet ${i}."; done
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "warn" "case48c lowercase '## project structure' does not case-insensitively match the allowlist (Q3) and still warns"
rm -rf "${ROOT}"

# =====================================================================
# Case 48b (Q3 rollup): bullets nested under a ### sub-heading roll up into
# their parent ## section's total -- 3 direct bullets (under threshold
# alone) plus 3 nested ### bullets reach the >=5 threshold together.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  echo "- Rule one."
  echo
  echo "## Deployment patterns"
  echo "- Deployment bullet 1."
  echo "- Deployment bullet 2."
  echo "- Deployment bullet 3."
  echo
  echo "### Sub-heading"
  echo "- Sub bullet 1."
  echo "- Sub bullet 2."
  echo "- Sub bullet 3."
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "warn" "case48b nested ### sub-heading bullets roll up into the parent ## section's bullet total (Q3), reaching the >=5 threshold"
rm -rf "${ROOT}"

# =====================================================================
# Case 49 (Q4): with no .cenci/config.json at all, the implicit flow/
# fallback scan is dropped -- an over-budget flow/AGENTS.md produces no
# context-budget fail, but an over-budget root AGENTS.md in the same
# absent-config repo still fails (root is always scanned).
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/.cenci/config.json"
{
  echo "# Project: flow"
  echo
  echo "## Critical Rules"
  for i in $(seq 1 11); do echo "- Flow rule number ${i}."; done
} > "${ROOT}/flow/AGENTS.md"
run_check "${ROOT}"
N_CB_FAIL_49_NOCFG="$(count_results "context-budget" "fail")"
is_eq0 "${N_CB_FAIL_49_NOCFG}" || fail "case49: absent .cenci/config.json must drop the implicit flow/ fallback scan, got ${N_CB_FAIL_49_NOCFG} context-budget fail(s)"
N_FLOW_NAMED_49="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and (.target|test("flow/AGENTS.md")))] | length' 2>/dev/null)"
is_eq0 "${N_FLOW_NAMED_49}" || fail "case49: absent .cenci/config.json must not scan flow/AGENTS.md at all, got ${N_FLOW_NAMED_49} context-budget result(s) naming it"

{
  echo "# demo-repo"
  echo
  echo "## Critical Rules"
  for i in $(seq 1 11); do echo "- Root rule number ${i}."; done
} > "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "context-budget" "fail" "case49b absent .cenci/config.json still scans root AGENTS.md"
N_ROOT_NAMED_49="$(printf '%s' "${REPORT_JSON}" | jq --arg root "${ROOT}" '[.results[]? | select(.check=="context-budget" and .status=="fail" and .target=="AGENTS.md")] | length' 2>/dev/null)"
is_ge1 "${N_ROOT_NAMED_49}" || fail "case49b: expected a context-budget fail targeting root AGENTS.md, got ${N_ROOT_NAMED_49:-N/A}"
rm -rf "${ROOT}"

# =====================================================================
# Case 50: a configured project whose path escapes the repository root is
# excluded from the context-budget scan (never crashes the checker), while
# the existing config-paths fail for that escaping path still fires --
# mirrors Case 41's shape for the widened, config-driven scan.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" "extra"
jq '(.projects[] | select(.slug=="extra") | .path) = "../outside"' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
[[ "${REPORT_JSON}" != "null" ]] || fail "case50: expected a JSON report to be written (checker must not crash on an escaping project path)"
assert_exit_nonzero "case50 escaping second project path is rejected"
assert_has_result "config-paths" "fail" "case50 config-paths fail still fires for the escaping second project"
N_EXTRA_NAMED_50="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and (.target|test("extra")))] | length' 2>/dev/null)"
is_eq0 "${N_EXTRA_NAMED_50}" || fail "case50: escaping project must be excluded from the context-budget scan, got ${N_EXTRA_NAMED_50} context-budget result(s) naming it"
rm -rf "${ROOT}"

# =====================================================================
# Case 51: context-budget — an unreadable scanned AGENTS.md must fail, not
# silently pass (#753 review fix, silent-failure-hunter WARNING). Without an
# explicit [[ -r ]] guard, awk/grep on an unreadable file fail silently to
# stderr, counts become empty strings, and every threshold comparison
# evaluates false -- a false "pass" for a file the checker never actually
# inspected. Mirrors case 13c's chmod 000 pattern (root-unobservable; guarded
# per flow/docs/shell-scripting-gotchas.md and
# flow/tests/root-safe-perms-contract.test.sh).
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
chmod 000 "${ROOT}/AGENTS.md"
if [[ "$(id -u)" -eq 0 ]]; then
  echo "SKIP: case51 unreadable-AGENTS.md assertion requires a non-root user (uid 0 reads any regular file)"
else
  run_check "${ROOT}"
  assert_has_result "context-budget" "fail" "case51 unreadable root AGENTS.md fails, not a silent pass"
  N_CB_UNREADABLE_MSG="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and .status=="fail" and (.message|test("is not readable")))] | length' 2>/dev/null)"
  is_ge1 "${N_CB_UNREADABLE_MSG}" || fail "case51: expected a context-budget fail whose message reports the file as not readable, got ${N_CB_UNREADABLE_MSG:-N/A}"
fi
chmod 644 "${ROOT}/AGENTS.md"
rm -rf "${ROOT}"

# =====================================================================
# Case 52: context-budget — a symlinked leaf topic doc (the file itself is a
# symlink, not just under a symlinked directory) is excluded from the scan,
# not followed (#753 Phase 6+7 review fix, security-reviewer +
# silent-failure-hunter). context_budget_path_safe() previously only
# canonicalized the candidate's *parent directory* and re-appended
# basename, so a symlinked leaf (e.g. docs/sample-topic.md -> an outside
# file) still resolved back under $ROOT and was wrongly treated as safe,
# even though [[ -f ]]/awk transparently follow the symlink and would leak
# the external target's content into the report. Mirrors Case 50's
# escaping-path exclusion shape (silently excluded, not a fail/warn), but
# for a symlink at the leaf rather than an escaping directory path.
# =====================================================================
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
OUTSIDE="$(mktemp -d)"
{
  echo "# outside-secret"
  echo
  echo "## Rules"
  for i in $(seq 1 26); do echo "- Outside rule number ${i}."; done
} > "${OUTSIDE}/leaked.md"
rm -f "${ROOT}/flow/docs/sample-topic.md"
ln -s "${OUTSIDE}/leaked.md" "${ROOT}/flow/docs/sample-topic.md"
run_check "${ROOT}"
[[ "${REPORT_JSON}" != "null" ]] || fail "case52: expected a JSON report to be written (checker must not crash on a symlinked leaf topic doc)"
N_SYMLINK_NAMED_52="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and (.target|test("sample-topic")))] | length' 2>/dev/null)"
is_eq0 "${N_SYMLINK_NAMED_52}" || fail "case52: symlinked topic doc must be excluded from the context-budget scan, got ${N_SYMLINK_NAMED_52} context-budget result(s) naming it"
N_LEAKED_52="$(printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="context-budget" and ((.message // "")|test("outside-secret")))] | length' 2>/dev/null)"
is_eq0 "${N_LEAKED_52}" || fail "case52: symlink target content (outside-secret heading) must never leak into a context-budget message"
rm -rf "${ROOT}" "${OUTSIDE}"

# =====================================================================
# Case 53 (#1341): references/*.md files are first-class skill procedure
# files, like phases/*.md. An unnamed references file is an orphan, a named
# one has its `scripts/` citations checked for existence, and its agent
# citations feed the generated agents and workflow-deps README sections.
# =====================================================================
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
fail "case53: mktemp -d failed or produced no directory, case body skipped"
else
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/references"
cat >> "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'

Read `references/used.md` when the legacy path applies.
EOF
cat > "${ROOT}/flow/skills/demo/references/orphan.md" <<'EOF'
Nothing in SKILL.md names this file.
EOF
cat > "${ROOT}/flow/skills/demo/references/used.md" <<'EOF'
Run `scripts/missing.sh` and then hand off to the `ref-agent`.
EOF
cat > "${ROOT}/flow/agents/ref-agent.md" <<'EOF'
---
name: ref-agent
description: "Agent referenced only from a references file."
---
EOF
run_check "${ROOT}" --write
run_check "${ROOT}"
ORPHAN_REL_53="flow/skills/demo/references/orphan.md"
USED_REL_53="flow/skills/demo/references/used.md"
N_ORPHAN_53="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${ORPHAN_REL_53}" \
  '[.results[]? | select(.check=="orphan-files" and .status=="fail" and .target==$t)] | length' 2>/dev/null)"
is_ge1 "${N_ORPHAN_53}" || fail "case53: expected an orphan-files fail targeting ${ORPHAN_REL_53}, got '${N_ORPHAN_53:-N/A}' (report: ${REPORT_JSON})"
# Paired absence: the references file SKILL.md names is not an orphan. The
# orphan fail above proves the references/ orphan loop ran at all.
N_USED_ORPHAN_53="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${USED_REL_53}" \
  '[.results[]? | select(.check=="orphan-files" and .target==$t)] | length' 2>/dev/null)"
is_eq0 "${N_USED_ORPHAN_53}" || fail "case53: a references file named in SKILL.md must not be an orphan, got '${N_USED_ORPHAN_53:-N/A}' orphan-files result(s) for ${USED_REL_53}"
N_BROKEN_53="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${USED_REL_53}" \
  '[.results[]? | select(.check=="broken-refs" and .status=="fail" and .target==$t)] | length' 2>/dev/null)"
is_ge1 "${N_BROKEN_53}" || fail "case53: expected a broken-refs fail targeting ${USED_REL_53} for its missing scripts/missing.sh, got '${N_BROKEN_53:-N/A}' (report: ${REPORT_JSON})"
README_53="$(cat "${ROOT}/flow/README.md")"
assert_contains "${README_53}" 'references/used.md' "case53 workflow-deps row lists the named references file"
assert_contains "${README_53}" '| `ref-agent` | Agent referenced only from a references file. | demo |' "case53 agents table lists ref-agent with skill demo"
assert_contains "${README_53}" '| Skill | Procedure files |' "case53 workflow-deps table exists (existence marker for the row assertion above)"
rm -rf "${ROOT}"
fi

# =====================================================================
# Case 54 (#1341): a skill named only from a references/*.md file feeds both
# skill-reference scans: other_skill_refs (README "Reference skills" column)
# and portable_dependency_refs (adapter-drift's OpenCode self-containment
# gate). The neighbor skill is named ONLY in references/used.md, never in
# SKILL.md, so either scan dropping references/*.md loses the result.
# =====================================================================
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
fail "case54: mktemp -d failed or produced no directory, case body skipped"
else
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/references" "${ROOT}/flow/skills/neighbor"
cat > "${ROOT}/flow/skills/neighbor/SKILL.md" <<'EOF'
---
name: neighbor
description: "Neighbor skill named only from a demo references file."
user-invocable: false
---

Resolves shared configuration for other skills.
EOF
cat >> "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'

Read `references/used.md` when the legacy path applies.
EOF
cat > "${ROOT}/flow/skills/demo/references/used.md" <<'EOF'
Read `neighbor` before resolving configuration.
EOF
run_check "${ROOT}" --write
README_54="$(cat "${ROOT}/flow/README.md")"
# Existence markers: the table header and the demo row must be present, so the
# column assertion below cannot pass against an empty or missing row.
assert_contains "${README_54}" '| Skill | Procedure files | Reference skills | Scripts | Agents |' "case54 workflow-deps table exists (existence marker)"
# The capability and agents tables also carry `demo` rows; the workflow-deps
# row is the one whose Procedure files column names the references file.
DEMO_ROW_54="$(printf '%s\n' "${README_54}" | grep -F '| `demo` | ' | grep -F 'references/used.md')" || fail "case54: no workflow-deps row for demo in README"
assert_contains "${DEMO_ROW_54}" 'references/used.md' "case54 demo row lists the references file (existence marker)"
REFSKILLS_COL_54="$(printf '%s' "${DEMO_ROW_54}" | awk -F'|' '{gsub(/^[[:space:]]+|[[:space:]]+$/, "", $4); print $4}')"
assert_eq "${REFSKILLS_COL_54}" "neighbor" "case54 demo Reference skills column lists the skill named only in references/used.md"
# portable_dependency_refs: demo is portable, neighbor is not, so the consult
# directive in the references file must fail adapter-drift for demo.
run_check "${ROOT}"
N_DRIFT_54="$(printf '%s' "${REPORT_JSON}" | jq \
  '[.results[]? | select(.check=="adapter-drift" and .status=="fail" and .target=="demo" and (.message|test("neighbor")))] | length' 2>/dev/null)"
is_ge1 "${N_DRIFT_54}" || fail "case54: expected an adapter-drift fail for demo directed to consult neighbor from references/used.md, got '${N_DRIFT_54:-N/A}' (report: ${REPORT_JSON})"
rm -rf "${ROOT}"
fi

# =====================================================================
# Case 55 (#1341): command-flags scans references/*.md like phases/*.md and
# SKILL.md -- a stale `cenci <verb> --flag` span there must fail, targeting
# the references file, while a clean references file in the same skill does not.
# =====================================================================
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
fail "case55: mktemp -d failed or produced no directory, case body skipped"
else
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/references"
cat > "${ROOT}/flow/skills/demo/references/stale.md" <<'EOF'
Run `cenci ghost-verb --ghost-flag` to do a thing that was renamed away.
EOF
cat > "${ROOT}/flow/skills/demo/references/clean.md" <<'EOF'
Nothing CLI-shaped is named in this file.
EOF
run_check "${ROOT}"
STALE_REL_55="flow/skills/demo/references/stale.md"
CLEAN_REL_55="flow/skills/demo/references/clean.md"
N_STALE_55="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${STALE_REL_55}" \
  '[.results[]? | select(.check=="command-flags" and .status=="fail" and .target==$t)] | length' 2>/dev/null)"
is_ge1 "${N_STALE_55}" || fail "case55: expected a command-flags fail targeting ${STALE_REL_55}, got '${N_STALE_55:-N/A}' (report: ${REPORT_JSON})"
# Paired absence: the stale fail above proves the references/ loop ran at all.
N_CLEAN_55="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${CLEAN_REL_55}" \
  '[.results[]? | select(.check=="command-flags" and .target==$t)] | length' 2>/dev/null)"
is_eq0 "${N_CLEAN_55}" || fail "case55: a clean references file must not produce command-flags results, got '${N_CLEAN_55:-N/A}' for ${CLEAN_REL_55}"
rm -rf "${ROOT}"
fi

# =====================================================================
# Case 56 (#1341): agent_refs scans references/*.md. The agent is named ONLY
# in references/used.md (never in SKILL.md or any other procedure file), so
# the workflow-deps row's Agents column loses it if agent_refs drops the
# references glob. Case 53 covers the separate referencing_skills table.
# =====================================================================
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
fail "case56: mktemp -d failed or produced no directory, case body skipped"
else
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/references"
cat >> "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'

Read `references/used.md` when the legacy path applies.
EOF
cat > "${ROOT}/flow/skills/demo/references/used.md" <<'EOF'
Hand off to the `ref-agent` for the legacy path.
EOF
cat > "${ROOT}/flow/agents/ref-agent.md" <<'EOF'
---
name: ref-agent
description: "Agent referenced only from a references file."
---
EOF
run_check "${ROOT}" --write
README_56="$(cat "${ROOT}/flow/README.md")"
# Existence markers: the table header and the demo workflow-deps row (the one
# whose Procedure files column names the references file) must be present, so
# the Agents-column assertion cannot pass against a missing row.
assert_contains "${README_56}" '| Skill | Procedure files | Reference skills | Scripts | Agents |' "case56 workflow-deps table exists (existence marker)"
DEMO_ROW_56="$(printf '%s\n' "${README_56}" | grep -F '| `demo` | ' | grep -F 'references/used.md')" || fail "case56: no workflow-deps row for demo in README"
AGENTS_COL_56="$(printf '%s' "${DEMO_ROW_56}" | awk -F'|' '{gsub(/^[[:space:]]+|[[:space:]]+$/, "", $6); print $6}')"
assert_contains "${AGENTS_COL_56}" 'ref-agent' "case56 demo Agents column lists the agent named only in references/used.md"
rm -rf "${ROOT}"
fi

# =====================================================================
# Case 57 (#1341): check_orphan_files counts references/*.md as a script
# source. scripts/refonly.sh is named ONLY from references/used.md, so it is
# an orphan if the references glob is dropped from the source list. The
# unreferenced scripts/unref.sh must still be reported, which proves the
# script-orphan loop ran at all (paired existence marker).
# =====================================================================
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
fail "case57: mktemp -d failed or produced no directory, case body skipped"
else
setup_base "${ROOT}"
mkdir -p "${ROOT}/flow/skills/demo/references"
cat >> "${ROOT}/flow/skills/demo/SKILL.md" <<'EOF'

Read `references/used.md` when the legacy path applies.
EOF
cat > "${ROOT}/flow/skills/demo/references/used.md" <<'EOF'
Run `scripts/refonly.sh` for the legacy path.
EOF
cat > "${ROOT}/flow/skills/demo/scripts/refonly.sh" <<'EOF'
#!/usr/bin/env bash
echo "named only from a references file"
EOF
cat > "${ROOT}/flow/skills/demo/scripts/unref.sh" <<'EOF'
#!/usr/bin/env bash
echo "nobody calls me"
EOF
run_check "${ROOT}"
UNREF_REL_57="flow/skills/demo/scripts/unref.sh"
REFONLY_REL_57="flow/skills/demo/scripts/refonly.sh"
N_UNREF_57="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${UNREF_REL_57}" \
  '[.results[]? | select(.check=="orphan-files" and .status=="fail" and .target==$t)] | length' 2>/dev/null)"
is_ge1 "${N_UNREF_57}" || fail "case57: expected an orphan-files fail targeting ${UNREF_REL_57}, got '${N_UNREF_57:-N/A}' (report: ${REPORT_JSON})"
N_REFONLY_57="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${REFONLY_REL_57}" \
  '[.results[]? | select(.check=="orphan-files" and .target==$t)] | length' 2>/dev/null)"
is_eq0 "${N_REFONLY_57}" || fail "case57: a script named only from a references file must not be an orphan, got '${N_REFONLY_57:-N/A}' orphan-files result(s) for ${REFONLY_REL_57}"
rm -rf "${ROOT}"
fi

# =====================================================================
# Cases 58-79 (#1200): the lint-command check. Missing lint configuration is
# detected by the plugin-bundled resolver hooks/scripts/check-lint-command.sh
# (--plain), which check.sh renders as one `lint-command` result per project
# (one `(repo)` result for a single-repo config). Most cases run in --advisory
# mode: the check executes no configured command, so it runs there too, and
# the run never touches the fixture's report file.
# =====================================================================

assert_lacks_text() { [[ "$1" != *"$2"* ]] || fail "$3: expected text NOT to contain [$2], got [$1]"; }

# set_lint_config <root> <jq-filter> — rewrites the base fixture's config.
set_lint_config() {
  local root="$1" filter="$2"
  jq "${filter}" "${root}/.cenci/config.json" > "${root}/.cenci/config.json.tmp" \
    && mv "${root}/.cenci/config.json.tmp" "${root}/.cenci/config.json"
}

# lint_n <target> <status> — number of lint-command results matching both.
lint_n() {
  printf '%s' "${REPORT_JSON}" | jq --arg t "$1" --arg s "$2" \
    '[.results[]? | select(.check=="lint-command" and .target==$t and .status==$s)] | length' 2>/dev/null
}

# assert_lint <target> <status> <label> — exactly one lint-command result.
assert_lint() {
  local n; n="$(lint_n "$1" "$2")"
  [[ "${n}" == "1" ]] || fail "$3: expected exactly 1 lint-command ${2} result for ${1}, got '${n:-N/A}' (report: ${REPORT_JSON})"
}

# lint_total — number of lint-command results of any status.
lint_total() {
  printf '%s' "${REPORT_JSON}" | jq '[.results[]? | select(.check=="lint-command")] | length' 2>/dev/null
}

# lint_field <target> <status> <field> — message or fix of that result.
lint_field() {
  printf '%s' "${REPORT_JSON}" | jq -r --arg t "$1" --arg s "$2" --arg f "$3" \
    '[.results[]? | select(.check=="lint-command" and .target==$t and .status==$s) | .[$f]] | (first | if . == null then "" else . end)' 2>/dev/null
}

# lint_all_text — every lint-command message and fix, joined.
lint_all_text() {
  printf '%s' "${REPORT_JSON}" | jq -r \
    '[.results[]? | select(.check=="lint-command") | (.message + " " + .fix)] | join(" | ")' 2>/dev/null
}

# lint_fixture <jq-filter> — fresh base fixture (ROOT) with the filter applied
# to its config, then an advisory run.
lint_fixture() {
  ROOT="$(mktemp -d)" || ROOT=""
  if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
    fail "lint_fixture: mktemp -d failed"
    return 1
  fi
  setup_base "${ROOT}"
  set_lint_config "${ROOT}" "$1"
  run_advisory "${ROOT}"
}

# Case 58 (AC3): dotnet10 without lintCommand -> fail, fix names the command
lint_fixture '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}}]'
assert_lint "api" "fail" "case58 dotnet10 without lintCommand"
assert_contains "$(lint_field api fail fix)" "dotnet format --verify-no-changes" "case58 fix names the row's command"
assert_contains "$(lint_field api fail fix)" "projects[].lintCommand" "case58 fix names the per-project field"
assert_contains "$(lint_field api fail fix)" "'api'" "case58 fix names the slug"
assert_eq "$(lint_total)" "1" "case58 exactly one lint-command result for one project"
rm -rf "${ROOT}"

# Case 59 (AC4): dotnet10 with lintCommand "" -> fail
lint_fixture '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}, lintCommand:""}]'
assert_lint "api" "fail" "case59 dotnet10 with an empty lintCommand"
rm -rf "${ROOT}"

# Case 60 (AC5): angular21 with a custom lintCommand -> pass, value not compared
lint_fixture '.projects = [{slug:"web", path:"web", stack:{framework:"angular21"}, lintCommand:"npm run lint:ci"}]'
assert_lint "web" "pass" "case60 angular21 with a custom lintCommand"
assert_eq "$(lint_n web fail)" "0" "case60 no fail for a configured lintCommand"
assert_lacks_text "$(lint_all_text)" "npm run lint:ci" "case60 the configured lintCommand value is never echoed"
rm -rf "${ROOT}"

# Case 61 (AC6): markdown-shell without lintCommand -> skip, no lint-command fail
lint_fixture '.projects = [{slug:"docs", path:"docs", stack:{framework:"markdown-shell"}}]'
assert_lint "docs" "skip" "case61 markdown-shell without lintCommand"
assert_no_result_status "lint-command" "fail" "case61 markdown-shell produces no lint-command fail"
rm -rf "${ROOT}"

# Case 62 (AC7): unrecognized token (elixir) -> skip, separate from case 61
lint_fixture '.projects = [{slug:"svc", path:"svc", stack:{framework:"elixir"}}]'
assert_lint "svc" "skip" "case62 unrecognized token without lintCommand"
assert_no_result_status "lint-command" "fail" "case62 unrecognized token produces no lint-command fail"
rm -rf "${ROOT}"

# Case 63 (AC8): single-repo go1.25 without lintCommand -> (repo) fail with the
# row's command; with a top-level lintCommand -> (repo) pass
lint_fixture 'del(.isMonorepo) | del(.projects) | .stack = {backend:"go1.25"}'
assert_lint "(repo)" "fail" "case63a single-repo go1.25 without lintCommand"
assert_contains "$(lint_field '(repo)' fail fix)" "golangci-lint run ./..." "case63a fix names the go row's command"
assert_contains "$(lint_field '(repo)' fail fix)" "top-level" "case63a fix names the top-level field"
rm -rf "${ROOT}"
lint_fixture 'del(.isMonorepo) | del(.projects) | .stack = {backend:"go1.25"} | .lintCommand = "make lint"'
assert_lint "(repo)" "pass" "case63b single-repo go1.25 with a top-level lintCommand"
rm -rf "${ROOT}"

# Case 64 (edge): no stack object, or a stack without framework -> skip
lint_fixture '.projects = [{slug:"nostack", path:"nostack"}, {slug:"nofw", path:"nofw", stack:{testing:"x"}}]'
assert_lint "nostack" "skip" "case64a project without a stack object"
assert_lint "nofw" "skip" "case64b stack without framework"
assert_no_result_status "lint-command" "fail" "case64 neither shape may fail"
rm -rf "${ROOT}"

# Case 65 (edge): a project without a slug is reported as (unknown)
lint_fixture '.projects = [{path:"anon", stack:{framework:"dotnet10"}}]'
assert_lint "(unknown)" "fail" "case65 missing slug reports (unknown)"
rm -rf "${ROOT}"

# Case 65b (edge): a monorepo project whose configured slug is literally (repo)
# cannot impersonate the single-repo target — it is reported as (unknown) and
# its fix names the per-project field, never the top-level one
if lint_fixture '.projects = [{slug:"(repo)", path:"api", stack:{framework:"go"}}]'; then
  assert_lint "(unknown)" "fail" "case65b config slug (repo) is reported as (unknown)"
  assert_eq "$(lint_n '(repo)' fail)" "0" "case65b no monorepo project claims the (repo) target"
  assert_contains "$(lint_field '(unknown)' fail fix)" "projects[].lintCommand" "case65b fix names the per-project field"
  assert_lacks_text "$(lint_field '(unknown)' fail fix)" "top-level" "case65b fix never tells a monorepo project to set the top-level lintCommand"
  rm -rf "${ROOT}"
fi

# Case 66 (edge): whitespace-only lintCommand is empty -> fail
lint_fixture '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}, lintCommand:"   "}]'
assert_lint "api" "fail" "case66 whitespace-only lintCommand"
rm -rf "${ROOT}"

# Case 67 (edge): non-string lintCommand (true) on a Lint-row stack -> fail
lint_fixture '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}, lintCommand:true}]'
assert_lint "api" "fail" "case67 non-string lintCommand"
rm -rf "${ROOT}"

# Case 68 (edge): go and go1.25 match the go row; gopher does not
lint_fixture '.projects = [{slug:"a", path:"a", stack:{framework:"go"}}, {slug:"b", path:"b", stack:{framework:"go1.25"}}, {slug:"c", path:"c", stack:{framework:"gopher"}}]'
assert_lint "a" "fail" "case68a go matches the go row"
assert_lint "b" "fail" "case68b go1.25 matches the go row"
assert_lint "c" "skip" "case68c gopher does not match"
rm -rf "${ROOT}"

# Case 69 (edge): next and react19 each suggest npx eslint .
lint_fixture '.projects = [{slug:"n", path:"n", stack:{framework:"next"}}, {slug:"r", path:"r", stack:{framework:"react19"}}]'
assert_lint "n" "fail" "case69a next matches the react/next row"
assert_lint "r" "fail" "case69b react19 matches the react/next row"
assert_contains "$(lint_field n fail fix)" "npx eslint ." "case69a fix suggests npx eslint ."
assert_contains "$(lint_field r fail fix)" "npx eslint ." "case69b fix suggests npx eslint ."
rm -rf "${ROOT}"

# Case 70 (edge): single-repo backend dotnet10 + frontend angular21 -> ONE (repo)
# fail whose fix names both commands
lint_fixture 'del(.isMonorepo) | del(.projects) | .stack = {backend:"dotnet10", frontend:"angular21"}'
assert_lint "(repo)" "fail" "case70 single-repo with two Lint-row stacks"
assert_eq "$(lint_total)" "1" "case70 exactly one (repo) result"
assert_contains "$(lint_field '(repo)' fail fix)" "dotnet format --verify-no-changes" "case70 fix names the dotnet command"
assert_contains "$(lint_field '(repo)' fail fix)" "ng lint" "case70 fix names the angular command"
rm -rf "${ROOT}"

# Case 71 (edge): a monorepo's top-level lintCommand is not inherited
lint_fixture '.lintCommand = "make lint" | .projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}}]'
assert_lint "api" "fail" "case71 top-level lintCommand does not satisfy a project"
rm -rf "${ROOT}"

# Case 72 (edge): a monorepo with an empty projects list -> one (repo) skip
lint_fixture '.projects = []'
assert_lint "(repo)" "skip" "case72 empty projects list"
assert_eq "$(lint_total)" "1" "case72 never zero results and never more than one"
rm -rf "${ROOT}"

# Case 73 (edge): a missing config -> (repo) skip; an unparseable one too
if lint_fixture '.'; then
  rm -f "${ROOT}/.cenci/config.json"
  run_advisory "${ROOT}"
  assert_lint "(repo)" "skip" "case73a missing config"
  rm -rf "${ROOT}"
fi
if lint_fixture '.'; then
  printf '{ not json' > "${ROOT}/.cenci/config.json"
  run_advisory "${ROOT}"
  assert_lint "(repo)" "skip" "case73b unparseable config"
  assert_no_result_status "lint-command" "fail" "case73b unparseable config never fails lint-command"
  rm -rf "${ROOT}"
fi

# Case 74 (edge): the bundled resolver missing next to check.sh -> (repo) skip
# with a "not found" message; never exit 2. SELF_DIR resolves the resolver
# relative to the checker, so the checker is copied into a tree without
# hooks/scripts/.
LINT_COPY_DIR="$(mktemp -d)" || LINT_COPY_DIR=""
if [[ -z "${LINT_COPY_DIR}" || ! -d "${LINT_COPY_DIR}" ]]; then
  fail "case74: mktemp -d failed or produced no directory, case body skipped"
else
  mkdir -p "${LINT_COPY_DIR}/skills/maintain/scripts"
  cp "${CHECK}" "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh"
  if lint_fixture '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}}]'; then
    REPORT_JSON="$(cd "${ROOT}" && bash "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh" --advisory 2>/dev/null)"
    REPORT_CODE=$?
    assert_lint "(repo)" "skip" "case74 missing bundled resolver"
    assert_contains "$(lint_field '(repo)' skip message)" "not found" "case74 message says the resolver was not found"
    [[ "${REPORT_CODE}" -ne 2 ]] || fail "case74: a missing bundled resolver must not exit 2"
    rm -rf "${ROOT}"
  fi
  rm -rf "${LINT_COPY_DIR}"
fi

# Case 75 (edge): unsafe slug/token -> (redacted), status unchanged, and the raw
# value is in no message or fix
if lint_fixture '.'; then
  jq --arg slug 'bad slug;$(echo pwned)' --arg fw 'dotnet10 $(echo pwned2)' \
    '.projects = [{slug:$slug, path:"x", stack:{framework:"dotnet10"}}, {slug:"tok", path:"tok", stack:{framework:$fw}}]' \
    "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp" \
    && mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
  run_advisory "${ROOT}"
  assert_lint "(redacted)" "fail" "case75a unsafe slug is redacted and still fails"
  assert_lint "tok" "fail" "case75b unsafe token still matches the dotnet row and fails"
  assert_lacks_text "$(lint_all_text)" "pwned" "case75 no raw slug or token in any lint-command message or fix"
  assert_lacks_text "$(printf '%s' "${REPORT_JSON}" | jq -r '[.results[]? | select(.check=="lint-command") | .target] | join(" ")')" "pwned" "case75 no raw value in any target"
  rm -rf "${ROOT}"
fi

# Case 76: check.sh re-applies the charset guard to a misbehaving resolver, and
# unrecognised resolver output degrades to skip rather than a made-up status
LINT_COPY_DIR="$(mktemp -d)" || LINT_COPY_DIR=""
if [[ -z "${LINT_COPY_DIR}" || ! -d "${LINT_COPY_DIR}" ]]; then
  fail "case76: mktemp -d failed or produced no directory, case body skipped"
else
  mkdir -p "${LINT_COPY_DIR}/skills/maintain/scripts" "${LINT_COPY_DIR}/hooks/scripts"
  cp "${CHECK}" "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh"
  cat > "${LINT_COPY_DIR}/hooks/scripts/check-lint-command.sh" <<'EOF'
#!/usr/bin/env bash
printf 'fail\tevil slug$(id)\tbad;tok\tbad;tok:echo $(id)|dotnet10:dotnet format --verify-no-changes\n'
EOF
  if lint_fixture '.'; then
    REPORT_JSON="$(cd "${ROOT}" && bash "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh" --advisory 2>/dev/null)"
    assert_lint "(redacted)" "fail" "case76a second-layer guard redacts the target and keeps the status"
    assert_lacks_text "$(lint_all_text)" '$(id)' "case76a raw resolver fields never reach a message or fix"
    assert_lacks_text "$(lint_all_text)" "evil" "case76a raw slug never reaches a message or fix"
    assert_contains "$(lint_field '(redacted)' fail fix)" "dotnet format --verify-no-changes" "case76a a well-formed pair keeps its command"
    cat > "${LINT_COPY_DIR}/hooks/scripts/check-lint-command.sh" <<'EOF'
#!/usr/bin/env bash
printf 'weird output that is not a result line\n'
EOF
    REPORT_JSON="$(cd "${ROOT}" && bash "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh" --advisory 2>/dev/null)"
    assert_lint "(repo)" "skip" "case76b unrecognised resolver output degrades to skip"
    assert_no_result_status "lint-command" "fail" "case76b unrecognised output never fails"
    rm -rf "${ROOT}"
  fi
  rm -rf "${LINT_COPY_DIR}"
fi

# Case 77 (AC9): --advisory emits the lint-command results
if lint_fixture '.'; then
  assert_check_ran "lint-command" "case77 advisory mode runs lint-command"
  rm -rf "${ROOT}"
fi

# Case 78 (edge): --changed relevance — .cenci/config.json, the resolver and the
# Stack-to-CI table doc run the check; an unrelated file does not
if lint_fixture '.'; then
  run_check "${ROOT}" --changed flow/skills/sample/SKILL.md
  assert_no_result "lint-command" "case78 lint-command not relevant to an unrelated changed file"
  run_check "${ROOT}" --changed .cenci/config.json
  assert_check_ran "lint-command" "case78 lint-command runs when .cenci/config.json changed"
  run_check "${ROOT}" --changed flow/hooks/scripts/check-lint-command.sh
  assert_check_ran "lint-command" "case78 lint-command runs when the resolver changed"
  run_check "${ROOT}" --changed flow/skills/configure/phases/runtime-ci-sandbox-questions.md
  assert_check_ran "lint-command" "case78 lint-command runs when the Stack-to-CI table doc changed"
  rm -rf "${ROOT}"
fi

# Case 78b: every command in the resolver's marker-bounded LINT_MAP survives
# check.sh's second-layer command guard unchanged. A Lint-row edit that adds a
# character the guard rejects would otherwise render as (redacted) in the fix
# text. The real map is extracted from the resolver; a stub resolver in a copied
# tree feeds each of its commands to the real check.sh.
LINT_MAP_RESOLVER="${FLOW_DIR}/hooks/scripts/check-lint-command.sh"
LINT_MAP_BLOCK="$(awk '/^# cenci-lint-map:start$/ {on = 1; next} /^# cenci-lint-map:end$/ {on = 0} on' "${LINT_MAP_RESOLVER}")" || LINT_MAP_BLOCK=""
LINT_MAP_TEXT="$(bash -uc "${LINT_MAP_BLOCK}"$'\n''printf "%s\n" "$LINT_MAP"' 2>/dev/null)" || LINT_MAP_TEXT=""
LINT_COPY_DIR="$(mktemp -d)" || LINT_COPY_DIR=""
if [[ -z "${LINT_MAP_TEXT}" ]]; then
  fail "case78b: could not extract any LINT_MAP rows from ${LINT_MAP_RESOLVER} (markers missing or map empty)"
elif [[ -z "${LINT_COPY_DIR}" || ! -d "${LINT_COPY_DIR}" ]]; then
  fail "case78b: mktemp -d failed or produced no directory, case body skipped"
else
  mkdir -p "${LINT_COPY_DIR}/skills/maintain/scripts" "${LINT_COPY_DIR}/hooks/scripts"
  cp "${CHECK}" "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh"
  printf '#!/usr/bin/env bash\ncat "$(dirname "$0")/rows.tsv"\n' > "${LINT_COPY_DIR}/hooks/scripts/check-lint-command.sh"
  : > "${LINT_COPY_DIR}/hooks/scripts/rows.tsv"
  map_rows=0
  while IFS= read -r map_line; do
    [[ -n "${map_line}" ]] || continue
    map_rows=$((map_rows + 1))
    printf 'fail\tproj%s\ttok%s\ttok%s:%s\n' "${map_rows}" "${map_rows}" "${map_rows}" "${map_line#*|}" >> "${LINT_COPY_DIR}/hooks/scripts/rows.tsv"
  done <<< "${LINT_MAP_TEXT}"
  [[ "${map_rows}" -gt 0 ]] || fail "case78b: LINT_MAP yielded zero rows"
  if lint_fixture '.'; then
    REPORT_JSON="$(cd "${ROOT}" && bash "${LINT_COPY_DIR}/skills/maintain/scripts/check.sh" --advisory 2>/dev/null)"
    assert_eq "$(lint_total)" "${map_rows}" "case78b one lint-command result per LINT_MAP row"
    assert_lacks_text "$(lint_all_text)" "(redacted)" "case78b no LINT_MAP command is redacted by check.sh's command guard"
    map_rows=0
    while IFS= read -r map_line; do
      [[ -n "${map_line}" ]] || continue
      map_rows=$((map_rows + 1))
      assert_contains "$(lint_field "proj${map_rows}" fail fix)" "\`${map_line#*|}\` (for tok${map_rows})" "case78b LINT_MAP command '${map_line#*|}' reaches the fix text unchanged"
    done <<< "${LINT_MAP_TEXT}"
    rm -rf "${ROOT}"
  fi
  rm -rf "${LINT_COPY_DIR}"
fi

# Case 79 (AC9): this repo's own config -> flow skip, watch pass, sandbox skip,
# zero lint-command fails. --advisory keeps the real repo's report untouched.
LINT_REAL_ROOT="$(cd "${FLOW_DIR}/.." && pwd)" || LINT_REAL_ROOT=""
if [[ -z "${LINT_REAL_ROOT}" || ! -d "${LINT_REAL_ROOT}" ]]; then
  fail "case79: could not resolve the repo root"
else
  REPORT_JSON="$(cd "${LINT_REAL_ROOT}" && bash "${CHECK}" --advisory 2>/dev/null)"
  assert_lint "flow" "skip" "case79 flow (markdown-shell) skips"
  assert_lint "watch" "pass" "case79 watch (go1.25, make lint) passes"
  assert_lint "sandbox" "skip" "case79 sandbox (docker-shell) skips"
  assert_no_result_status "lint-command" "fail" "case79 this repo has no lint-command fail"
fi

# Case 80 (edge): a non-string lintCommand (true) is reported by BOTH checks,
# each from the input it actually reads. lint-command reads the live
# .cenci/config.json and fails the Lint-row stack; config-examples reads only
# fenced ```json blocks in docs and reports its own type finding for a doc
# example giving lintCommand a boolean. A valid-string example is the control
# proving the config-examples assertion is not vacuous.
ROOT="$(mktemp -d)" || ROOT=""
if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
  fail "case80: mktemp -d failed or produced no directory, case body skipped"
else
  setup_base "${ROOT}"
  set_lint_config "${ROOT}" '.projects = [{slug:"api", path:"api", stack:{framework:"dotnet10"}, lintCommand:true}]'
  mkdir -p "${ROOT}/docs"
  cat > "${ROOT}/docs/lint-example.md" <<'EOF'
# Lint config

```json
{
  "lintCommand": "make lint"
}
```
EOF
  run_advisory "${ROOT}"
  assert_lint "api" "fail" "case80 control: non-string lintCommand in the live config fails lint-command"
  assert_no_result_status "config-examples" "fail" "case80 control: a string lintCommand example does not fail config-examples"
  sed -i 's/"lintCommand": "make lint"/"lintCommand": true/' "${ROOT}/docs/lint-example.md"
  run_advisory "${ROOT}"
  assert_lint "api" "fail" "case80 non-string lintCommand still fails lint-command"
  assert_has_result "config-examples" "fail" "case80 non-string lintCommand example fails config-examples"
  CE_MSG="$(printf '%s' "${REPORT_JSON}" | jq -r '[.results[]? | select(.check=="config-examples" and .status=="fail") | .message] | join(" | ")' 2>/dev/null)"
  assert_contains "${CE_MSG}" "lintCommand" "case80 config-examples message names the lintCommand field"
  assert_contains "${CE_MSG}" "type boolean; canonical type is string" "case80 config-examples message reports the type mismatch"
  rm -rf "${ROOT}"
fi

# =====================================================================
# #1448 -- AGENTS.md-only setup is first-class for instruction-docs and
# claude-rules-imports. The shared fixture carries no CLAUDE.md; each case
# adds exactly the files it needs. Ancestor cases nest the repo at
# "$PARENT/repo" so the ancestor walk meets only files the case created
# (the assumption that /tmp and / hold no CLAUDE.md is what keeps case 1's
# clean report host-independent).
# =====================================================================
INSTR_DOC="flow/docs/claude-instruction-files.md"
INSTR_FALLBACK_MARKER='<!-- cenci:agents-md-fallback -->'
INSTR_SHIPPED_ADAPTER="${FLOW_DIR}/templates/claude-md-adapter.md"

# instr_n <status> <target> -- number of instruction-docs results with that
# exact status and target.
instr_n() {
  if ! report_is_valid; then
    printf 'no-report'
    return 0
  fi
  printf '%s' "${REPORT_JSON}" | jq --arg s "$1" --arg t "$2" \
    '[.results[]? | select(.check=="instruction-docs" and .status==$s and .target==$t)] | length' 2>/dev/null
}

# instr_field <status> <target> <field> -- field of the matching results, joined.
instr_field() {
  printf '%s' "${REPORT_JSON}" | jq -r --arg s "$1" --arg t "$2" --arg f "$3" \
    '[.results[]? | select(.check=="instruction-docs" and .status==$s and .target==$t) | .[$f]] | join(" | ")' 2>/dev/null
}

# instr_all <status> -- every instruction-docs result of that status as
# "target: message -> fix", joined; used for "names X" / "does not name X".
instr_all() {
  printf '%s' "${REPORT_JSON}" | jq -r --arg s "$1" \
    '[.results[]? | select(.check=="instruction-docs" and .status==$s) | (.target + ": " + .message + " -> " + .fix)] | join(" | ")' 2>/dev/null
}

assert_instr() {
  local status="$1" target="$2" label="$3" n
  n="$(instr_n "${status}" "${target}")"
  is_ge1 "${n}" || fail "${label}: expected >=1 instruction-docs ${status} result with target '${target}', got '${n:-N/A}' (report: ${REPORT_JSON})"
}

assert_no_instr() {
  local status="$1" target="$2" label="$3" n
  n="$(instr_n "${status}" "${target}")"
  is_eq0 "${n}" || fail "${label}: expected 0 instruction-docs ${status} results with target '${target}', got '${n:-N/A}'"
}

# no_claude_md_under <root> -- true when no CLAUDE.md exists in the tree
# outside .git (the AGENTS.md-only precondition of P7).
no_claude_md_under() {
  local found
  found="$(find "$1" -name 'CLAUDE.md' -not -path "$1/.git/*" 2>/dev/null)"
  [[ -z "${found}" ]]
}

# set_guidance_location <root> <value|-> -- sets (or, with "-", removes) the
# fixture config's guidanceLocation.
set_guidance_location() {
  local root="$1" value="$2"
  if [[ "${value}" == "-" ]]; then
    jq 'del(.guidanceLocation)' "${root}/.cenci/config.json" > "${root}/.cenci/config.json.tmp"
  else
    jq --arg v "${value}" '.guidanceLocation = $v' "${root}/.cenci/config.json" > "${root}/.cenci/config.json.tmp"
  fi
  mv "${root}/.cenci/config.json.tmp" "${root}/.cenci/config.json"
}

write_import_adapter() { printf '@AGENTS.md\n' > "$1"; }

write_marked_adapter() {
  printf '%s\n@AGENTS.md\n' "${INSTR_FALLBACK_MARKER}" > "$1"
}

# --- 80b: a missing report is never read as "zero results" ---------------------
# Non-vacuity self-test for the negative-assertion helpers: with no report
# (REPORT_JSON=null, what run_check leaves when check.sh crashes) count_results
# and instr_n must return a non-numeric value, so assert_no_result_status's
# is_eq0 cannot pass.
SAVED_REPORT_JSON="${REPORT_JSON}"
REPORT_JSON="null"
assert_eq "$(count_results instruction-docs warn)" "no-report" "case80b count_results flags a null report"
assert_eq "$(instr_n warn "CLAUDE.md")" "no-report" "case80b instr_n flags a null report"
if is_eq0 "$(count_results instruction-docs warn)"; then
  fail "case80b a null report must not satisfy an 'expected 0 results' assertion"
fi
REPORT_JSON="not json at all"
assert_eq "$(count_results instruction-docs warn)" "no-report" "case80b count_results flags an unparseable report"
REPORT_JSON="${SAVED_REPORT_JSON}"

# --- 81 (P7): root + two projects, AGENTS.md-only: pass message ---------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
no_claude_md_under "${ROOT}" || fail "case81 precondition: no CLAUDE.md anywhere in the fixture"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "fail" "case81 AGENTS.md-only repo has no instruction-docs fail"
assert_no_result_status "instruction-docs" "warn" "case81 AGENTS.md-only repo has no instruction-docs warn"
assert_instr "pass" "(repo)" "case81 instruction-docs passes"
CASE81_MSG="$(instr_field pass "(repo)" message)"
assert_contains "${CASE81_MSG}" "canonical" "case81 pass message says canonical guidance is present"
assert_contains "${CASE81_MSG}" "every configured project" "case81 normal-path pass message covers every configured project"
assert_contains "${CASE81_MSG}" "runtime loading is not verified" "case81 pass message says runtime loading is not verified"
assert_contains "${CASE81_MSG}" "${INSTR_DOC}" "case81 pass message names the owner doc"
rm -rf "${ROOT}"

# --- 82a (P8): missing root AGENTS.md ------------------------------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
rm -f "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_instr "fail" "AGENTS.md" "case82a missing root AGENTS.md fails naming it"
assert_all_fixes_present "case82a every instruction-docs fail carries a fix"
rm -rf "${ROOT}"

# --- 82b (P32): guidanceLocation is the required root file ---------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
set_guidance_location "${ROOT}" "docs/GUIDE.md"
run_check "${ROOT}"
assert_instr "fail" "docs/GUIDE.md" "case82b configured guidanceLocation missing fails naming it"
rm -f "${ROOT}/AGENTS.md"
mkdir -p "${ROOT}/docs"
printf '# Guide\n\n## Critical Rules\n- Guide rule.\n' > "${ROOT}/docs/GUIDE.md"
run_check "${ROOT}"
assert_no_instr "fail" "docs/GUIDE.md" "case82b present GUIDE.md does not fail"
assert_no_instr "fail" "AGENTS.md" "case82b no root AGENTS.md fail when guidanceLocation points at GUIDE.md"
assert_no_result_status "instruction-docs" "fail" "case82b GUIDE.md as root guidance leaves no instruction-docs fail"
assert_instr "pass" "(repo)" "case82b GUIDE.md present: instruction-docs ran and passes"
set_guidance_location "${ROOT}" "-"
run_check "${ROOT}"
assert_instr "fail" "AGENTS.md" "case82b absent guidanceLocation falls back to AGENTS.md"
rm -rf "${ROOT}"

# --- 83a (P9, P28): root CLAUDE.local.md warns, never fails --------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
bootstrap_markers "${ROOT}"
printf 'my private notes\n' > "${ROOT}/CLAUDE.local.md"
run_check "${ROOT}"
assert_instr "warn" "CLAUDE.local.md" "case83a root CLAUDE.local.md warns"
assert_no_result_status "instruction-docs" "fail" "case83a CLAUDE.local.md never fails"
assert_exit_zero "case83a CLAUDE.local.md leaves exit 0"
assert_contains "$(instr_field warn "CLAUDE.local.md" fix)" "claude-md-and-agents-md" "case83a fix names the user-scope remedy"
assert_eq "$(cat "${ROOT}/CLAUDE.local.md")" "my private notes" "case83a CLAUDE.local.md is never modified"
rm -rf "${ROOT}"

# --- 83b (P9): project CLAUDE.local.md warns -----------------------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
printf 'private\n' > "${ROOT}/flow/CLAUDE.local.md"
run_check "${ROOT}"
assert_instr "warn" "flow/CLAUDE.local.md" "case83b project CLAUDE.local.md warns naming it"
assert_no_result_status "instruction-docs" "fail" "case83b project CLAUDE.local.md never fails"
rm -rf "${ROOT}"

# --- 83c (P9): ancestor CLAUDE.md / CLAUDE.local.md warn as ../ paths ----------
PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}"
setup_base "${ROOT}"
write_import_adapter "${PARENT}/CLAUDE.md"
printf 'parent private\n' > "${PARENT}/CLAUDE.local.md"
run_check "${ROOT}"
assert_instr "warn" "../CLAUDE.md" "case83c ancestor CLAUDE.md warns as ../CLAUDE.md"
assert_instr "warn" "../CLAUDE.local.md" "case83c ancestor CLAUDE.local.md warns as ../CLAUDE.local.md"
assert_no_result_status "instruction-docs" "fail" "case83c ancestor files never fail"
assert_contains "$(instr_field warn "../CLAUDE.md" fix)" "claude-md-and-agents-md" "case83c ancestor fix names the user-scope remedy"
# The fallback adapter does not remove the suppression trap for an ancestor
# outside the repository (flow/docs/claude-instruction-files.md), so the
# ancestor-specific fix must not offer it.
[[ "$(instr_field warn "../CLAUDE.md" fix)" != *fallback* ]] || fail "case83c ancestor CLAUDE.md fix must not offer the fallback adapter (got: $(instr_field warn "../CLAUDE.md" fix))"
[[ "$(instr_field warn "../CLAUDE.local.md" fix)" != *fallback* ]] || fail "case83c ancestor CLAUDE.local.md fix must not offer the fallback adapter (got: $(instr_field warn "../CLAUDE.local.md" fix))"
rm -rf "${PARENT}"

# --- 84a (P10, P14): a deliberate fallback set passes --------------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
cp "${INSTR_SHIPPED_ADAPTER}" "${ROOT}/CLAUDE.md"
cp "${INSTR_SHIPPED_ADAPTER}" "${ROOT}/flow/CLAUDE.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "warn" "case84a shipped fallback adapters at root and flow do not warn"
assert_no_result_status "instruction-docs" "fail" "case84a shipped fallback adapters at root and flow do not fail"
assert_instr "pass" "(repo)" "case84a fallback set passes"
rm -rf "${ROOT}"

# --- 84b (P10): fallback root leaves a project uncovered -----------------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
write_marked_adapter "${ROOT}/CLAUDE.md"
write_marked_adapter "${ROOT}/flow/CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "watch/CLAUDE.md" "case84b fallback root without a watch adapter warns naming watch"
assert_no_instr "warn" "flow/CLAUDE.md" "case84b covered flow project does not warn"
assert_no_result_status "instruction-docs" "fail" "case84b uncovered project warns, never fails"
assert_contains "$(instr_field warn "watch/CLAUDE.md" fix)" "claude-md-adapter.md" "case84b fallback fix names the fallback template"
assert_all_fixes_present "case84b every warn carries a fix"
rm -rf "${ROOT}"

# --- 85 (unchecked AC): unmarked root CLAUDE.md leaves flow uncovered ----------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
write_import_adapter "${ROOT}/CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "flow/CLAUDE.md" "case85 unmarked root CLAUDE.md with no flow/CLAUDE.md warns naming flow"
assert_no_result_status "instruction-docs" "fail" "case85 uncovered project never fails"
assert_contains "$(instr_field warn "flow/CLAUDE.md" fix)" "/cenci:configure" "case85 legacy-root fix points at /cenci:configure"
assert_all_fixes_present "case85 every warn carries a fix"
rm -rf "${ROOT}"

# --- 86 (unchecked AC): CLAUDE.md files without the import line warn -----------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
printf '# notes without an import\n' > "${ROOT}/CLAUDE.md"
printf '# notes without an import\n' > "${ROOT}/flow/CLAUDE.md"
mkdir -p "${ROOT}/.claude"
printf '@AGENTS.md\n' > "${ROOT}/.claude/CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "CLAUDE.md" "case86 root CLAUDE.md without an import warns"
assert_instr "warn" "flow/CLAUDE.md" "case86 flow/CLAUDE.md without an import warns"
assert_instr "warn" ".claude/CLAUDE.md" "case86 .claude/CLAUDE.md without @../AGENTS.md warns"
assert_no_result_status "instruction-docs" "fail" "case86 missing imports never fail"
assert_all_fixes_present "case86 every warn carries a fix"
printf '@AGENTS.md\n' > "${ROOT}/CLAUDE.md"
printf '@AGENTS.md\n' > "${ROOT}/flow/CLAUDE.md"
printf '@../AGENTS.md\n' > "${ROOT}/.claude/CLAUDE.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "warn" "case86 control: files carrying their import line do not warn"
assert_instr "pass" "(repo)" "case86 control: instruction-docs ran and passes"
rm -rf "${ROOT}"

# --- 87 (P29): unsafe project paths are skipped by instruction-docs ------------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '.projects += [{"slug":"outside","path":"../outside"},{"slug":"dotdot","path":"a/../b"}]' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "config-paths" "fail" "case87 config-paths still fails on unsafe project paths"
# Positive anchors first: the negative assertions below pass vacuously when
# instruction-docs emitted nothing, so prove it ran and said what it skipped.
assert_instr "pass" "(repo)" "case87 instruction-docs ran and passes for the safe projects"
assert_contains "$(instr_field pass "(repo)" message)" "skipped" "case87 pass message mentions the skipped unsafe entries"
CASE87_ALL="$(printf '%s' "${REPORT_JSON}" | jq -r '[.results[]? | select(.check=="instruction-docs") | (.target + ": " + .message + " -> " + .fix)] | join(" | ")' 2>/dev/null)"
[[ "${CASE87_ALL}" != *"../outside"* ]] || fail "case87 instruction-docs must skip '../outside' (got: ${CASE87_ALL})"
[[ "${CASE87_ALL}" != *"a/../b"* ]] || fail "case87 instruction-docs must skip 'a/../b' (got: ${CASE87_ALL})"
assert_no_result_status "instruction-docs" "fail" "case87 safe projects still pass with unsafe siblings skipped"
rm -rf "${ROOT}"

# --- 88 (P30): legacy project with only a substantive CLAUDE.md fails ----------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/legacy"
printf '# Legacy rules\n\n- Never ship on Fridays.\n' > "${ROOT}/legacy/CLAUDE.md"
jq '.projects += [{"slug":"legacy","path":"legacy"}]' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_instr "fail" "legacy/AGENTS.md" "case88 legacy project without AGENTS.md fails naming it"
assert_contains "$(instr_field fail "legacy/AGENTS.md" message)" "legacy" "case88 message names the legacy project"
assert_contains "$(instr_field fail "legacy/AGENTS.md" fix)" "/cenci:configure" "case88 fix points at /cenci:configure migration"
assert_all_fixes_present "case88 every fail carries a fix"
rm -rf "${ROOT}"

# --- 89a/89b/89c (P12): rules imports come from every AGENTS.md source ---------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
mkdir -p "${ROOT}/.claude/rules"
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
printf '\n@.claude/rules/x.md\n' >> "${ROOT}/watch/AGENTS.md"
no_claude_md_under "${ROOT}" || fail "case89a precondition: no CLAUDE.md anywhere"
run_check "${ROOT}"
assert_no_result_status "claude-rules-imports" "fail" "case89a rule imported only from watch/AGENTS.md is accepted without any CLAUDE.md"
assert_has_result "claude-rules-imports" "pass" "case89a claude-rules-imports passes"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/.claude/rules"
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
printf '@AGENTS.md\n@.claude/rules/x.md\n' > "${ROOT}/CLAUDE.md"
run_check "${ROOT}"
assert_no_result_status "claude-rules-imports" "fail" "case89b rule imported only from root CLAUDE.md is accepted"
assert_has_result "claude-rules-imports" "pass" "case89b claude-rules-imports passes"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
set_guidance_location "${ROOT}" "docs/GUIDE.md"
mkdir -p "${ROOT}/docs" "${ROOT}/.claude/rules"
printf '# Guide\n\n@.claude/rules/x.md\n' > "${ROOT}/docs/GUIDE.md"
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
run_check "${ROOT}"
assert_no_result_status "claude-rules-imports" "fail" "case89c rule imported only from the guidanceLocation file is accepted"
assert_has_result "claude-rules-imports" "pass" "case89c claude-rules-imports passes"
rm -rf "${ROOT}"

# --- 90: a complete legacy inert adapter set stays warn-free (strict-safe) -----
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
write_import_adapter "${ROOT}/CLAUDE.md"
write_import_adapter "${ROOT}/flow/CLAUDE.md"
write_import_adapter "${ROOT}/watch/CLAUDE.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "warn" "case90 complete legacy inert adapter set must not warn"
assert_no_result_status "instruction-docs" "fail" "case90 complete legacy inert adapter set must not fail"
assert_instr "pass" "(repo)" "case90 instruction-docs ran and passes on the legacy inert set"
rm -rf "${ROOT}"

# --- 91: this repo's own four adapters still pass instruction-docs -------------
INSTR_REAL_ROOT="$(cd "${FLOW_DIR}/.." && pwd)" || INSTR_REAL_ROOT=""
if [[ -z "${INSTR_REAL_ROOT}" || ! -d "${INSTR_REAL_ROOT}" ]]; then
  fail "case91: could not resolve the repo root"
else
  REPORT_JSON="$(cd "${INSTR_REAL_ROOT}" && bash "${CHECK}" --advisory 2>/dev/null)"
  assert_no_result_status "instruction-docs" "fail" "case91 this repo has no instruction-docs fail"
  assert_has_result "instruction-docs" "pass" "case91 this repo's instruction-docs passes"
fi

# --- 92: every new instruction-docs fail and warn carries a fix ----------------
PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
write_import_adapter "${PARENT}/CLAUDE.md"
printf 'parent private\n' > "${PARENT}/CLAUDE.local.md"
rm -f "${ROOT}/AGENTS.md"
printf 'private\n' > "${ROOT}/CLAUDE.local.md"
printf 'private\n' > "${ROOT}/flow/CLAUDE.local.md"
printf '# no import\n' > "${ROOT}/CLAUDE.md"
mkdir -p "${ROOT}/.claude"
printf '# no import\n' > "${ROOT}/.claude/CLAUDE.md"
rm -f "${ROOT}/watch/AGENTS.md"
printf '# no import\n' > "${ROOT}/watch/CLAUDE.md"
run_check "${ROOT}"
CASE92_FAILS="$(count_results instruction-docs fail)"
CASE92_WARNS="$(count_results instruction-docs warn)"
[[ "${CASE92_FAILS}" =~ ^[0-9]+$ && "${CASE92_FAILS}" -ge 2 ]] || fail "case92 expected >=2 instruction-docs fails (root + watch AGENTS.md), got '${CASE92_FAILS}'"
[[ "${CASE92_WARNS}" =~ ^[0-9]+$ && "${CASE92_WARNS}" -ge 8 ]] || fail "case92 expected >=8 instruction-docs warns (local x2, ancestor x2, imports x3, coverage x1), got '${CASE92_WARNS}'"
assert_all_fixes_present "case92 every instruction-docs fail and warn carries a fix"
rm -rf "${PARENT}"

# --- 93: a root .claude/CLAUDE.md alone also leaves a project uncovered --------
# A root .claude/CLAUDE.md suppresses native AGENTS.md loading exactly like a
# root CLAUDE.md, so the "configured project left uncovered" warn must fire for
# it too (no root CLAUDE.md, no project adapters).
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/.claude"
printf '@../AGENTS.md\n' > "${ROOT}/.claude/CLAUDE.md"
[[ ! -f "${ROOT}/CLAUDE.md" ]] || fail "case93 precondition: no root CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "flow/CLAUDE.md" "case93 root .claude/CLAUDE.md only: uncovered flow project warns naming it"
assert_contains "$(instr_field warn "flow/CLAUDE.md" message)" "flow" "case93 message names the uncovered project"
assert_contains "$(instr_field warn "flow/CLAUDE.md" message)" ".claude/CLAUDE.md" "case93 message names the root .claude/CLAUDE.md that suppresses loading"
assert_contains "$(instr_field warn "flow/CLAUDE.md" fix)" "/cenci:configure" "case93 legacy-root fix points at /cenci:configure"
assert_no_instr "warn" ".claude/CLAUDE.md" "case93 the import line is present so no import warn"
assert_no_result_status "instruction-docs" "fail" "case93 uncovered project never fails"
assert_all_fixes_present "case93 every warn carries a fix"
# A fallback-marked root .claude/CLAUDE.md gets the fallback-set coverage fix.
printf '%s\n@../AGENTS.md\n' "${INSTR_FALLBACK_MARKER}" > "${ROOT}/.claude/CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "flow/CLAUDE.md" "case93 fallback root .claude/CLAUDE.md: uncovered flow project warns"
assert_contains "$(instr_field warn "flow/CLAUDE.md" fix)" "claude-md-adapter.md" "case93 fallback fix names the fallback template"
assert_all_fixes_present "case93 every fallback warn carries a fix"
# Control: the legacy complete inert set (root .claude/CLAUDE.md + project
# adapters) stays warn-free, as does a root CLAUDE.md with project adapters.
printf '@../AGENTS.md\n' > "${ROOT}/.claude/CLAUDE.md"
write_import_adapter "${ROOT}/flow/CLAUDE.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "warn" "case93 control: root .claude/CLAUDE.md plus a project adapter does not warn"
assert_instr "pass" "(repo)" "case93 control: instruction-docs ran and passes"
rm -rf "${ROOT}"

# --- 94: the pass message never overclaims when project coverage was limited ---
# (a) an unsafe project entry was dropped; (b) .cenci/config.json is unparseable
# so the project list is unknown. Neither may claim "every configured project".
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
run_check "${ROOT}"
assert_contains "$(instr_field pass "(repo)" message)" "every configured project" "case94 control: the normal pass message covers every configured project"
jq '.projects += [{"slug":"outside","path":"../outside"}]' \
  "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_instr "pass" "(repo)" "case94a unsafe project entry: instruction-docs still passes with a limit"
CASE94A_MSG="$(instr_field pass "(repo)" message)"
[[ "${CASE94A_MSG}" != *"every configured project"* ]] || fail "case94a pass message must not claim every configured project (got: ${CASE94A_MSG})"
assert_contains "${CASE94A_MSG}" "skipped" "case94a pass message says unsafe project entries were skipped"
assert_contains "${CASE94A_MSG}" "canonical" "case94a pass message still says canonical guidance"
assert_contains "${CASE94A_MSG}" "runtime loading is not verified" "case94a pass message still says runtime loading is not verified"
assert_contains "${CASE94A_MSG}" "${INSTR_DOC}" "case94a pass message still names the owner doc"
printf '{ this is not json\n' > "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_has_result "invalid-json" "fail" "case94b the unparseable config is still reported by invalid-json"
assert_instr "pass" "(repo)" "case94b unparseable config: instruction-docs still passes with a limit"
CASE94B_MSG="$(instr_field pass "(repo)" message)"
[[ "${CASE94B_MSG}" != *"every configured project"* ]] || fail "case94b pass message must not claim every configured project (got: ${CASE94B_MSG})"
assert_contains "${CASE94B_MSG}" "root" "case94b pass message says only the root was checked"
assert_contains "${CASE94B_MSG}" "could not be parsed" "case94b pass message says the config could not be parsed"
assert_contains "${CASE94B_MSG}" "runtime loading is not verified" "case94b pass message still says runtime loading is not verified"
assert_contains "${CASE94B_MSG}" "${INSTR_DOC}" "case94b pass message still names the owner doc"
rm -rf "${ROOT}"

# (c) the config is valid JSON but the project list cannot be read (string
# entries make jq exit non-zero; a null entry yields an empty path): neither may
# claim "every configured project", and the positive pass anchor proves
# instruction-docs ran rather than emitted nothing.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
jq '.projects = ["flow"]' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_instr "pass" "(repo)" "case94c string project entries: instruction-docs still passes with a limit"
CASE94C_MSG="$(instr_field pass "(repo)" message)"
[[ "${CASE94C_MSG}" != *"every configured project"* ]] || fail "case94c pass message must not claim every configured project for an unreadable project list (got: ${CASE94C_MSG})"
assert_contains "${CASE94C_MSG}" "root" "case94c pass message says only the root was checked"
assert_contains "${CASE94C_MSG}" "could not be read" "case94c pass message says the project list could not be read"
assert_contains "${CASE94C_MSG}" "canonical" "case94c pass message still says canonical guidance"
assert_contains "${CASE94C_MSG}" "runtime loading is not verified" "case94c pass message still says runtime loading is not verified"
assert_contains "${CASE94C_MSG}" "${INSTR_DOC}" "case94c pass message still names the owner doc"
CASE94C_SKIP="$(printf '%s' "${REPORT_JSON}" | jq -r '[.results[]? | select(.check=="config-paths" and .status=="skip") | .message] | join(" | ")' 2>/dev/null)"
assert_contains "${CASE94C_SKIP}" "could not be read" "case94c config-paths skip says the projects could not be read"
[[ "${CASE94C_SKIP}" != *"invalid JSON"* ]] || fail "case94c config-paths skip must not blame invalid JSON for valid JSON (got: ${CASE94C_SKIP})"
jq '.projects = [null]' "${ROOT}/.cenci/config.json" > "${ROOT}/.cenci/config.json.tmp"
mv "${ROOT}/.cenci/config.json.tmp" "${ROOT}/.cenci/config.json"
run_check "${ROOT}"
assert_instr "pass" "(repo)" "case94c null project entry: instruction-docs still passes with a limit"
CASE94C_NULL_MSG="$(instr_field pass "(repo)" message)"
[[ "${CASE94C_NULL_MSG}" != *"every configured project"* ]] || fail "case94c null entry pass message must not claim every configured project (got: ${CASE94C_NULL_MSG})"
assert_contains "${CASE94C_NULL_MSG}" "root" "case94c null entry pass message names the root"
rm -rf "${ROOT}"

# --- 95: guidanceLocation is path-vetted before it is read as a file -----------
PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}"
setup_base "${ROOT}"
printf '# Outside guidance\n' > "${PARENT}/x"
set_guidance_location "${ROOT}" "../x"
run_check "${ROOT}"
assert_instr "fail" "guidanceLocation" "case95 a ../x guidanceLocation fails instead of satisfying the root -f test"
assert_contains "$(instr_field fail "guidanceLocation" message)" "../x" "case95 the fail names the offending value"
assert_no_instr "pass" "(repo)" "case95 an unsafe guidanceLocation never yields a pass"
assert_all_fixes_present "case95 the guidanceLocation fail carries a fix"
set_guidance_location "${ROOT}" "/etc/passwd"
run_check "${ROOT}"
assert_instr "fail" "guidanceLocation" "case95 an absolute guidanceLocation fails"
# The rules-imports scan must not read the out-of-repo file either.
set_guidance_location "${ROOT}" "../x"
mkdir -p "${ROOT}/.claude/rules"
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
printf '@.claude/rules/x.md\n' > "${PARENT}/x"
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case95 an import found only in an out-of-repo guidanceLocation is not accepted"
rm -rf "${PARENT}"

# --- 96: a guidance file that is a symlink is accepted only inside the repo ----
# project_path_is_safe was built for directories and rejects any leaf symlink, so
# a root AGENTS.md symlinked to an in-repo file (fine under the old -f test) must
# not start failing, while a symlink escaping the repo must fail with a message
# that names the symlink, not the guidanceLocation key.
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
mv "${ROOT}/AGENTS.md" "${ROOT}/docs/real-agents.md"
ln -s docs/real-agents.md "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "fail" "case96a a root AGENTS.md symlinked to an in-repo file does not fail"
assert_instr "pass" "(repo)" "case96a symlinked in-repo AGENTS.md: instruction-docs ran and passes"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
mkdir -p "${ROOT}/docs"
printf '# Guide\n' > "${ROOT}/docs/real-guide.md"
ln -s real-guide.md "${ROOT}/docs/GUIDE.md"
set_guidance_location "${ROOT}" "docs/GUIDE.md"
run_check "${ROOT}"
assert_no_result_status "instruction-docs" "fail" "case96b a docs/GUIDE.md guidanceLocation symlinked to an in-repo file does not fail"
assert_instr "pass" "(repo)" "case96b symlinked in-repo guidanceLocation: instruction-docs ran and passes"
rm -rf "${ROOT}"

PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}"
setup_base "${ROOT}"
printf '# Outside guidance\n' > "${PARENT}/outside.md"
rm -f "${ROOT}/AGENTS.md"
ln -s "${PARENT}/outside.md" "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_instr "fail" "AGENTS.md" "case96c a root AGENTS.md symlinked outside the repo fails naming the file"
CASE96C_MSG="$(instr_field fail "AGENTS.md" message)"
assert_contains "${CASE96C_MSG}" "symlink" "case96c the fail says it is a symlink"
assert_contains "${CASE96C_MSG}" "outside" "case96c the fail says it resolves outside the repository"
[[ "${CASE96C_MSG}" != *"guidanceLocation"* ]] || fail "case96c the fail must not blame guidanceLocation for a symlink escape (got: ${CASE96C_MSG})"
assert_no_instr "pass" "(repo)" "case96c a symlink escaping the repo never yields a pass"
assert_all_fixes_present "case96c the symlink-escape fail carries a fix"
rm -f "${ROOT}/AGENTS.md"
printf '# Root\n' > "${ROOT}/AGENTS.md"
mkdir -p "${ROOT}/docs" "${ROOT}/.claude/rules"
ln -s "${PARENT}/outside.md" "${ROOT}/docs/GUIDE.md"
set_guidance_location "${ROOT}" "docs/GUIDE.md"
run_check "${ROOT}"
assert_instr "fail" "docs/GUIDE.md" "case96c a guidanceLocation symlinked outside the repo fails naming the file"
assert_all_fixes_present "case96c the guidanceLocation symlink-escape fail carries a fix"
# The rules-imports scan must not follow the escaping symlink either.
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
printf '@.claude/rules/x.md\n' > "${PARENT}/outside.md"
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case96c an import found only through an escaping guidance symlink is not accepted"
rm -rf "${PARENT}"

# --- 96d: a '..' hop inside a symlink chain is resolved physically -------------
# AGENTS.md -> l/../x with l -> an outside directory: a textual '..' collapse
# lands on $ROOT/x (inside) while the kernel opens $PARENT/o/x (outside).
PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}" "${PARENT}/o/d"
setup_base "${ROOT}"
printf '# Outside guidance\n' > "${PARENT}/o/x"
rm -f "${ROOT}/AGENTS.md"
ln -s "${PARENT}/o/d" "${ROOT}/l"
ln -s "l/../x" "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_instr "fail" "AGENTS.md" "case96d a root AGENTS.md reaching outside through a l/../x symlink hop fails naming the file"
CASE96D_MSG="$(instr_field fail "AGENTS.md" message)"
assert_contains "${CASE96D_MSG}" "symlink" "case96d the fail says it is a symlink"
assert_contains "${CASE96D_MSG}" "outside" "case96d the fail says it resolves outside the repository"
[[ "${CASE96D_MSG}" != *"guidanceLocation"* ]] || fail "case96d the fail must not blame guidanceLocation (got: ${CASE96D_MSG})"
assert_no_instr "pass" "(repo)" "case96d a '..' symlink hop escaping the repo never yields a pass"
assert_all_fixes_present "case96d the escaping-hop fail carries a fix"
rm -rf "${PARENT}"

# --- 96e: no candidate source file escapes the repo (rules-imports scan) -------
# The root AGENTS.md is a leaf symlink to an outside file that imports x.md. The
# guidanceLocation candidate is vetted, but the AGENTS.md/CLAUDE.md candidates
# are appended per scan directory, so each must be vetted too: x.md is imported
# by nothing trusted, so claude-rules-imports fails, and instruction-docs keeps
# the visible root fail.
PARENT="$(mktemp -d)"
ROOT="${PARENT}/repo"
mkdir -p "${ROOT}/.claude/rules"
setup_base "${ROOT}"
printf '# Shared rule\n' > "${ROOT}/.claude/rules/x.md"
printf '# Outside\n\n@.claude/rules/x.md\n' > "${PARENT}/outside.md"
rm -f "${ROOT}/AGENTS.md"
ln -s "${PARENT}/outside.md" "${ROOT}/AGENTS.md"
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case96e an import found only in an escaping root AGENTS.md is not accepted"
assert_instr "fail" "AGENTS.md" "case96e the escaping root AGENTS.md stays a visible instruction-docs fail"
assert_no_instr "pass" "(repo)" "case96e an escaping root AGENTS.md never yields an instruction-docs pass"
# The same through a root CLAUDE.md symlinked outside the repo.
rm -f "${ROOT}/AGENTS.md"
printf '# Root\n' > "${ROOT}/AGENTS.md"
ln -s "${PARENT}/outside.md" "${ROOT}/CLAUDE.md"
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case96e an import found only in an escaping root CLAUDE.md is not accepted"
rm -f "${ROOT}/CLAUDE.md"
# A project AGENTS.md symlinked outside the repo is not read either.
add_second_project "${ROOT}" watch
rm -f "${ROOT}/watch/AGENTS.md"
ln -s "${PARENT}/outside.md" "${ROOT}/watch/AGENTS.md"
run_check "${ROOT}"
assert_has_result "claude-rules-imports" "fail" "case96e an import found only in an escaping project AGENTS.md is not accepted"
# Control: the same import through an in-repo symlinked project AGENTS.md is read.
rm -f "${ROOT}/watch/AGENTS.md"
mkdir -p "${ROOT}/watch/docs"
printf '# Watch\n\n@.claude/rules/x.md\n' > "${ROOT}/watch/docs/real-agents.md"
ln -s docs/real-agents.md "${ROOT}/watch/AGENTS.md"
run_check "${ROOT}"
assert_no_result_status "claude-rules-imports" "fail" "case96e control: an import in an in-repo symlinked project AGENTS.md is accepted"
assert_has_result "claude-rules-imports" "pass" "case96e control: claude-rules-imports passes"
rm -rf "${PARENT}"

# --- 97: CRLF line endings do not hide the import line or fallback marker ------
ROOT="$(mktemp -d)"
setup_base "${ROOT}"
printf '@AGENTS.md\r\n' > "${ROOT}/CLAUDE.md"
printf '@AGENTS.md\r\n' > "${ROOT}/flow/CLAUDE.md"
run_check "${ROOT}"
assert_no_instr "warn" "CLAUDE.md" "case97 a CRLF-ended root CLAUDE.md with @AGENTS.md has no import warn"
assert_no_instr "warn" "flow/CLAUDE.md" "case97 a CRLF-ended project CLAUDE.md with @AGENTS.md has no import warn"
assert_no_result_status "instruction-docs" "warn" "case97 a complete CRLF legacy inert set does not warn"
rm -rf "${ROOT}"

ROOT="$(mktemp -d)"
setup_base "${ROOT}"
add_second_project "${ROOT}" watch
printf '%s\r\n@AGENTS.md\r\n' "${INSTR_FALLBACK_MARKER}" > "${ROOT}/CLAUDE.md"
printf '%s\r\n@AGENTS.md\r\n' "${INSTR_FALLBACK_MARKER}" > "${ROOT}/flow/CLAUDE.md"
run_check "${ROOT}"
assert_instr "warn" "watch/CLAUDE.md" "case97 a CRLF fallback-marked root leaves the watch project uncovered"
assert_contains "$(instr_field warn "watch/CLAUDE.md" message)" "fallback adapter" "case97 a CRLF fallback marker is still detected (the message is the fallback-root one, not the legacy-root one)"
assert_contains "$(instr_field warn "watch/CLAUDE.md" fix)" "a fallback set needs an adapter" "case97 a CRLF fallback marker is still detected (the fix is the fallback-set one)"
rm -rf "${ROOT}"

# =====================================================================
# Case 98 (#1556): the lessons-collector's at-cap merge, driven against the real
# checker. A topic doc whose `## Rules` section holds exactly 25 top-level
# bullets (5 of them under a `###` sub-heading, which check.sh rolls up) takes the
# collector's documented sub-item example without a `context-budget` fail; the
# same lesson as a 26th top-level bullet fails. The example is extracted from the
# collector's `### At-cap merge entries` fence, so the asserted shape is tied to
# the contract text; a missing or malformed fence fails closed.
# =====================================================================
ATCAP_COLLECTOR="${FLOW_DIR}/agents/lessons-collector.md"
ATCAP_DOC_REL="flow/docs/sample-topic.md"

# atcap_example <collector-path> -- prints the body of the first fenced block under
# the `### At-cap merge entries` heading; nothing when the heading or fence is absent.
atcap_example() {
  awk '
    /^### At-cap merge entries$/ { on = 1; next }
    !on { next }
    /^```/ { if (infence) { exit } infence = 1; next }
    infence { print; next }
    /^#+ / { exit }
  ' "$1"
}

# atcap_doc_body <total-bullets> <example-bullet> -- a topic doc whose Rules section
# holds <total> top-level bullets: total-5 direct ones, then a `### Sub-heading`
# with 5, the third of them being <example-bullet> byte for byte.
atcap_doc_body() {
  local total="$1" bullet="$2" direct i
  direct=$((total - 5))
  printf '# Sample topic\n\n## Rules\n'
  for ((i = 1; i <= direct; i++)); do
    printf -- '- Direct rule %d.\n' "${i}"
  done
  printf '\n### Sub-heading\n\n- Sub rule one.\n- Sub rule two.\n%s\n- Sub rule four.\n- Sub rule five.\n' "${bullet}"
}

# atcap_count <doc> -- check.sh's own top-level bullet count for a Rules section.
atcap_count() {
  awk '/^## Rules/{f=1;next} /^## /{f=0} f && /^- /{c++} END{print c+0}' "$1"
}

# atcap_fixture <root> <total-bullets> <example-bullet> -- base fixture with the
# topic doc replaced, then bootstrapped so the generated README sections match.
atcap_fixture() {
  local root="$1"
  setup_base "${root}"
  atcap_doc_body "$2" "$3" > "${root}/${ATCAP_DOC_REL}" || fail "case98 could not write the fixture topic doc"
  bootstrap_markers "${root}"
}

# atcap_insert_after <doc> <exact-line> <new-line> -- inserts <new-line> right after
# the one line equal to <exact-line>, in place; fails when that line is not unique.
atcap_insert_after() {
  local doc="$1" tmp
  tmp="${doc}.insert.tmp"
  if ! AFTER="$2" NEWLINE="$3" awk '{ print } $0 == ENVIRON["AFTER"] { print ENVIRON["NEWLINE"]; n++ } END { if (n != 1) exit 3 }' "${doc}" > "${tmp}"; then
    rm -f "${tmp}"
    return 1
  fi
  mv "${tmp}" "${doc}"
}

# assert_budget_fail_on <doc-rel> <label> -- a context-budget fail whose target is the doc.
assert_budget_fail_on() {
  local target="$1" label="$2" n
  n="$(printf '%s' "${REPORT_JSON}" | jq --arg t "${target}" \
    '[.results[]? | select(.check=="context-budget" and .status=="fail" and .target==$t)] | length' 2>/dev/null)"
  is_ge1 "${n}" || fail "${label}: expected a context-budget fail targeting ${target}, got '${n:-N/A}' (report: ${REPORT_JSON})"
}

ATCAP_TEXT="$(atcap_example "${ATCAP_COLLECTOR}")"
ATCAP_BULLET="$(grep -E '^- ' <<<"${ATCAP_TEXT}")"
ATCAP_SUBITEM="$(grep -E '^  [0-9]+\. ' <<<"${ATCAP_TEXT}")"
ATCAP_BULLET_COUNT="$(grep -cE '^- ' <<<"${ATCAP_TEXT}")"
ATCAP_SUBITEM_COUNT="$(grep -cE '^  [0-9]+\. ' <<<"${ATCAP_TEXT}")"
ATCAP_BULLET_AT="$(grep -nE '^- ' <<<"${ATCAP_TEXT}" | cut -d: -f1)"
ATCAP_SUBITEM_AT="$(grep -nE '^  [0-9]+\. ' <<<"${ATCAP_TEXT}" | cut -d: -f1)"
ATCAP_FIRST_SUBITEM_RE='^  1\. '
ATCAP_READY=1
if [[ -z "${ATCAP_TEXT}" ]]; then
  fail "case98 the collector has no fenced example under '### At-cap merge entries' (fail closed)"
  ATCAP_READY=0
elif [[ "${ATCAP_BULLET_COUNT}" != "1" || "${ATCAP_SUBITEM_COUNT}" != "1" ]]; then
  fail "case98 the at-cap example must hold exactly one '- ' bullet and one numbered sub-item line (bullets=${ATCAP_BULLET_COUNT}, sub-items=${ATCAP_SUBITEM_COUNT})"
  ATCAP_READY=0
elif [[ ! "${ATCAP_SUBITEM}" =~ ${ATCAP_FIRST_SUBITEM_RE} ]]; then
  fail "case98 the at-cap example sub-item must be indented two spaces and numbered 1 (got [${ATCAP_SUBITEM}])"
  ATCAP_READY=0
elif [[ "${ATCAP_SUBITEM_AT}" -ne $((ATCAP_BULLET_AT + 1)) ]]; then
  fail "case98 the at-cap example sub-item must directly follow its bullet (bullet line ${ATCAP_BULLET_AT}, sub-item line ${ATCAP_SUBITEM_AT})"
  ATCAP_READY=0
fi

if [[ "${ATCAP_READY}" -eq 1 ]]; then
  ATCAP_LESSON="${ATCAP_SUBITEM#*. }"

  # --- 98a: the merge at exactly 25 bullets adds no top-level bullet and no fail.
  WORK="$(mktemp -d)" || WORK=""
  ROOT="$(mktemp -d)" || ROOT=""
  if [[ -z "${WORK}" || ! -d "${WORK}" || -z "${ROOT}" || ! -d "${ROOT}" ]]; then
    fail "case98a: mktemp -d failed or produced no directory, sub-case skipped"
    [[ -n "${WORK}" ]] && rm -rf "${WORK}"
    [[ -n "${ROOT}" ]] && rm -rf "${ROOT}"
  else
    atcap_fixture "${ROOT}" 25 "${ATCAP_BULLET}"
    DOC="${ROOT}/${ATCAP_DOC_REL}"
    cp "${DOC}" "${WORK}/before.md" || fail "case98a could not save the before copy"
    assert_eq "$(atcap_count "${DOC}")" "25" "case98a the fixture starts at exactly 25 top-level bullets"
    assert_eq "$(grep -cxF -e "${ATCAP_BULLET}" "${DOC}")" "1" "case98a the example bullet is one of the 25 fixture bullets"
    if ! atcap_insert_after "${DOC}" "${ATCAP_BULLET}" "${ATCAP_SUBITEM}"; then
      fail "case98a could not insert the example sub-item after the example bullet"
    fi
    run_check "${ROOT}" --changed "${ATCAP_DOC_REL}"
    assert_no_result_status "context-budget" "fail" "case98a the at-cap sub-item merge produces no context-budget fail"
    assert_has_result "context-budget" "pass" "case98a the context-budget check ran and passed (non-vacuity)"
    assert_exit_zero "case98a the at-cap sub-item merge exits 0"
    assert_eq "$(atcap_count "${DOC}")" "25" "case98a the Rules section still holds 25 top-level bullets after the merge"
    assert_eq "$(grep -cxF -e "${ATCAP_SUBITEM}" "${DOC}")" "1" "case98a the sub-item line was inserted exactly once"
    # Byte-identity: every original bullet line, in order, and every other line.
    grep '^- ' "${WORK}/before.md" > "${WORK}/before.bullets"
    grep '^- ' "${DOC}" > "${WORK}/after.bullets"
    cmp -s "${WORK}/before.bullets" "${WORK}/after.bullets" || fail "case98a the 25 original bullet lines are not byte-identical and in order after the merge"
    grep -vxF -e "${ATCAP_SUBITEM}" "${DOC}" > "${WORK}/after.stripped.md"
    cmp -s "${WORK}/before.md" "${WORK}/after.stripped.md" || fail "case98a the doc minus the inserted sub-item line is not byte-identical to the original"
    rm -rf "${ROOT}" "${WORK}"
  fi

  # --- 98b: negative control. The same lesson as a 26th top-level bullet fails.
  ROOT="$(mktemp -d)" || ROOT=""
  if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
    fail "case98b: mktemp -d failed or produced no directory, sub-case skipped"
  else
    atcap_fixture "${ROOT}" 25 "${ATCAP_BULLET}"
    DOC="${ROOT}/${ATCAP_DOC_REL}"
    printf -- '- %s\n' "${ATCAP_LESSON}" >> "${DOC}"
    assert_eq "$(atcap_count "${DOC}")" "26" "case98b the appended lesson makes 26 top-level bullets (the ### bullets count toward the cap)"
    run_check "${ROOT}" --changed "${ATCAP_DOC_REL}"
    assert_budget_fail_on "${ATCAP_DOC_REL}" "case98b a 26th top-level bullet fails the context-budget check"
    assert_exit_nonzero "case98b a 26th top-level bullet blocks"
    rm -rf "${ROOT}"
  fi

  # --- 98c: edge case, 24 bullets plus one new top-level bullet is 25 and passes.
  ROOT="$(mktemp -d)" || ROOT=""
  if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
    fail "case98c: mktemp -d failed or produced no directory, sub-case skipped"
  else
    atcap_fixture "${ROOT}" 24 "${ATCAP_BULLET}"
    DOC="${ROOT}/${ATCAP_DOC_REL}"
    printf -- '- %s\n' "${ATCAP_LESSON}" >> "${DOC}"
    assert_eq "$(atcap_count "${DOC}")" "25" "case98c 24 bullets plus one new top-level bullet is 25"
    run_check "${ROOT}" --changed "${ATCAP_DOC_REL}"
    assert_no_result_status "context-budget" "fail" "case98c a 25th top-level bullet is below the fail threshold"
    assert_has_result "context-budget" "pass" "case98c the context-budget check ran and passed (non-vacuity)"
    assert_exit_zero "case98c a 25th top-level bullet exits 0"
    rm -rf "${ROOT}"
  fi

  # --- 98d: edge case, a section already at 26 stays 26 with a sub-item and still fails.
  ROOT="$(mktemp -d)" || ROOT=""
  if [[ -z "${ROOT}" || ! -d "${ROOT}" ]]; then
    fail "case98d: mktemp -d failed or produced no directory, sub-case skipped"
  else
    atcap_fixture "${ROOT}" 26 "${ATCAP_BULLET}"
    DOC="${ROOT}/${ATCAP_DOC_REL}"
    if ! atcap_insert_after "${DOC}" "${ATCAP_BULLET}" "${ATCAP_SUBITEM}"; then
      fail "case98d could not insert the example sub-item after the example bullet"
    fi
    assert_eq "$(atcap_count "${DOC}")" "26" "case98d a sub-item leaves an over-cap section at 26 top-level bullets"
    run_check "${ROOT}" --changed "${ATCAP_DOC_REL}"
    assert_budget_fail_on "${ATCAP_DOC_REL}" "case98d the pre-existing overflow still fails (the sub-item hides nothing)"
    assert_exit_nonzero "case98d the pre-existing overflow still blocks"
    rm -rf "${ROOT}"
  fi
fi

# =====================================================================
# Skill markdown contract cases (ticket #545) -- grep-based anchor-phrase
# assertions against flow/skills/maintain/{SKILL.md,codex.md,modes/*.md},
# none of which exist yet at RED-phase time (the skill/mode/agent files are
# Phase 4's job). Mirrors the anchor-phrase idiom in
# flow/tests/parity/parity.test.sh: assert the exact edit-site text, never a
# bare generic marker that could vacuously match unrelated prose -- see
# docs/shell-scripting-gotchas.md's grep-based contract-test-marker
# guidance. Every phrase below is written as a single unwrapped source line
# in the skill/mode markdown authored in Phase 4, specifically to avoid the
# Markdown line-wrap pitfall also documented there (a phrase split across
# two source lines would make a naive grep -F false-negative even though the
# semantic content is correct).
# =====================================================================

MAINTAIN_SKILL_DIR="${FLOW_DIR}/skills/maintain"
MAINTAIN_SKILL_MD="${MAINTAIN_SKILL_DIR}/SKILL.md"
MAINTAIN_CODEX_MD="${MAINTAIN_SKILL_DIR}/codex.md"
MAINTAIN_MODE_STRUCTURE="${MAINTAIN_SKILL_DIR}/modes/structure.md"
MAINTAIN_MODE_DOCS="${MAINTAIN_SKILL_DIR}/modes/docs.md"
MAINTAIN_MODE_CLIENTS="${MAINTAIN_SKILL_DIR}/modes/clients.md"
MAINTAIN_MODE_RULES="${MAINTAIN_SKILL_DIR}/modes/rules.md"
MAINTAIN_AGENT_RULES="${FLOW_DIR}/agents/rules-maintainer.md"
MAINTAIN_MODE_BACKLOG="${MAINTAIN_SKILL_DIR}/modes/backlog.md"
MAINTAIN_AGENT_BACKLOG="${FLOW_DIR}/agents/backlog-maintainer.md"

# assert_file_has_phrase <file> <phrase> <label> -- fails if the file is
# missing OR the exact (grep -F, literal) phrase is not present.
assert_file_has_phrase() {
  local file="$1" phrase="$2" label="$3"
  [[ -n "${phrase}" ]] || { fail "${label}: test bug -- empty required phrase"; return; }
  [[ -f "${file}" ]] || { fail "${label}: file not found: ${file}"; return; }
  grep -qF -- "${phrase}" "${file}" || fail "${label}: expected ${file} to contain: ${phrase}"
}

# assert_file_lacks_phrase <file> <phrase> <label> -- fails if the file is
# missing (a "must not contain" claim about a nonexistent file is meaningless
# and must never vacuously pass) OR the exact phrase IS present.
assert_file_lacks_phrase() {
  local file="$1" phrase="$2" label="$3"
  [[ -n "${phrase}" ]] || { fail "${label}: test bug -- empty required phrase"; return; }
  [[ -f "${file}" ]] || { fail "${label}: file not found: ${file}"; return; }
  grep -qF -- "${phrase}" "${file}" && fail "${label}: expected ${file} to NOT contain: ${phrase}"
  return 0
}

# --- Mode parsing: each modes/*.md names its one analyzer -----------------
assert_file_has_phrase "${MAINTAIN_MODE_STRUCTURE}" "structure-maintainer" "MC1 structure.md names structure-maintainer"
assert_file_has_phrase "${MAINTAIN_MODE_DOCS}" "docs-maintainer" "MC2 docs.md names docs-maintainer"
assert_file_has_phrase "${MAINTAIN_MODE_CLIENTS}" "portability-maintainer" "MC3 clients.md names portability-maintainer"

# --- One-mode-one-analyzer gating: negative cross-mode assertions, plus
# mode "all" launching all three (SKILL.md must name all three agents by
# their backticked name so check.sh's generated workflow-deps/agents tables
# resolve the references -- see plan Files to Create) ----------------------
assert_file_lacks_phrase "${MAINTAIN_MODE_STRUCTURE}" "docs-maintainer" "MC4 structure.md must not name docs-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_STRUCTURE}" "portability-maintainer" "MC5 structure.md must not name portability-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_DOCS}" "structure-maintainer" "MC6 docs.md must not name structure-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_DOCS}" "portability-maintainer" "MC7 docs.md must not name portability-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_CLIENTS}" "structure-maintainer" "MC8 clients.md must not name structure-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_CLIENTS}" "docs-maintainer" "MC9 clients.md must not name docs-maintainer"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "structure-maintainer" "MC10 SKILL.md (mode 'all') names structure-maintainer"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "docs-maintainer" "MC11 SKILL.md (mode 'all') names docs-maintainer"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "portability-maintainer" "MC12 SKILL.md (mode 'all') names portability-maintainer"

# --- Approval options per mode: mode-scoped options incl. "report only".
# Ticket #546 flips MC17 to assert presence of the rules-only option in
# SKILL.md (the only file that ever documents approval options -- Phase 5 is
# shared/central, not per-mode). MC18-MC20 stay lacks-assertions: mode files
# never document approval options themselves regardless of whether rules
# mode exists (see modes/structure.md's own "Approval" section: it points at
# SKILL.md's Phase 5, it doesn't restate options). MC21 also stays a
# lacks-assertion: codex.md gets a one-line rule-curation mention (tested
# separately below) and now carries the full rules-only approval contract. ---
MAINTAIN_OPT_ALL_REPAIRS="all deterministic repairs"
MAINTAIN_OPT_CRIT_HIGH="critical+high findings"
MAINTAIN_OPT_SELECT="let me select findings"
MAINTAIN_OPT_REPORT_ONLY="report only"
MAINTAIN_OPT_RULES_ONLY="rules only"

assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_OPT_ALL_REPAIRS}" "MC13 approval options include: all deterministic repairs"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_OPT_CRIT_HIGH}" "MC14 approval options include: critical+high findings"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_OPT_SELECT}" "MC15 approval options include: let me select findings"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_OPT_REPORT_ONLY}" "MC16 approval options include: report only"

assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_OPT_RULES_ONLY}" "MC17 SKILL.md now offers a rules only approval option"
assert_file_lacks_phrase "${MAINTAIN_MODE_STRUCTURE}" "${MAINTAIN_OPT_RULES_ONLY}" "MC18 structure.md must not offer a rules only approval option"
assert_file_lacks_phrase "${MAINTAIN_MODE_DOCS}" "${MAINTAIN_OPT_RULES_ONLY}" "MC19 docs.md must not offer a rules only approval option"
assert_file_lacks_phrase "${MAINTAIN_MODE_CLIENTS}" "${MAINTAIN_OPT_RULES_ONLY}" "MC20 clients.md must not offer a rules only approval option"
assert_file_has_phrase "${MAINTAIN_CODEX_MD}" "${MAINTAIN_OPT_RULES_ONLY}" "MC21 codex.md offers the full rules only approval option"

# --- Report-only no-mutation: SKILL.md documents report-only as terminal
# (no worktree/file/ticket/label/commit/push/PR) and restates that
# pre-approval phases are read-only ----------------------------------------
MAINTAIN_REPORT_ONLY_TERMINAL="Choosing it must end after reporting: no worktree, file mutation, ticket/label mutation, commit, push, or pull request."
MAINTAIN_PRE_APPROVAL_READONLY="Pre-approval phases must remain read-only"

assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_REPORT_ONLY_TERMINAL}" "MC22 SKILL.md documents report-only as terminal (no worktree/file/ticket/label/commit/push/PR)"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_PRE_APPROVAL_READONLY}" "MC23 SKILL.md restates that pre-approval phases are read-only"

# --- Scope no-op: watch/sandbox is an explicit "not yet covered" no-op ----
MAINTAIN_SCOPE_NOOP_PHRASE="not yet covered"
MAINTAIN_SCOPE_PROJECTS_PHRASE='`watch`/`sandbox`'

assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_SCOPE_NOOP_PHRASE}" "MC24 SKILL.md documents the out-of-scope-project no-op wording (not yet covered)"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_SCOPE_PROJECTS_PHRASE}" "MC25 SKILL.md names watch/sandbox as the out-of-scope no-op projects"

# --- Ticket #753: the watch/sandbox no-op narrows to structure/docs/clients/
# all only; SKILL.md must name all four no-op modes and explicitly exempt
# rules mode (context-budget is now cross-project and rules-maintainer is
# already project-generic, so /cenci:maintain rules watch|sandbox run
# normally instead of no-opping). ------------------------------------------
MAINTAIN_SCOPE_NOOP_MODES_PHRASE='for modes `structure`/`docs`/`clients`/`all`'
MAINTAIN_SCOPE_RULES_EXEMPT_PHRASE='Mode `rules` is the exception: `/cenci:maintain rules watch` and `/cenci:maintain rules sandbox` run normally, because the `context-budget` check in `scripts/check.sh` and `rules-maintainer` are both project-generic.'

assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_SCOPE_NOOP_MODES_PHRASE}" "MC26 SKILL.md names the four no-op modes (structure/docs/clients/all)"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_SCOPE_RULES_EXEMPT_PHRASE}" "MC27 SKILL.md exempts rules mode from the watch/sandbox no-op"

# =====================================================================
# Ticket #546 -- port Garden's rule curation into /cenci:maintain rules mode.
# Grep-based anchor-phrase assertions against modes/rules.md,
# agents/rules-maintainer.md, SKILL.md's rules wiring, and codex.md's
# rule-curation mention -- none of these production files/edits exist yet at
# RED-phase time (Phase 4's job). Mirrors the #545 anchor-phrase idiom above:
# assert the exact edit-site text, single unwrapped source line, never a bare
# generic marker that could vacuously match unrelated prose.
# =====================================================================

# --- Mode parsing: rules.md names rules-maintainer as its sole analyzer,
# mirroring MC1-3 -----------------------------------------------------------
assert_file_has_phrase "${MAINTAIN_MODE_RULES}" "rules-maintainer" "MC26 rules.md names rules-maintainer"

# --- One-mode-one-analyzer gating: rules.md must not name the other three
# analyzers, mirroring the MC4-9 cross-mode negative-test pattern -----------
assert_file_lacks_phrase "${MAINTAIN_MODE_RULES}" "structure-maintainer" "MC27 rules.md must not name structure-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_RULES}" "docs-maintainer" "MC28 rules.md must not name docs-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_RULES}" "portability-maintainer" "MC29 rules.md must not name portability-maintainer"

# --- SKILL.md wiring: mode "all" also launches rules-maintainer, backtick-
# named so check.sh's generated agents/workflow-deps tables resolve the
# reference (mirrors MC10-12) -----------------------------------------------
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "rules-maintainer" "MC30 SKILL.md (mode 'all') names rules-maintainer"

# --- SKILL.md Phase 3 dispatch: mode rules launches only rules-maintainer,
# same phrasing pattern as the other three modes' dispatch lines ("launch
# only \`structure-maintainer\`" etc.) --------------------------------------
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "launch only \`rules-maintainer\`" "MC31 SKILL.md Phase 3 dispatches mode rules to launch only rules-maintainer"

# --- SKILL.md grammar: rules is now a valid first-token mode alongside
# structure/docs/clients, and the "not yet a valid mode" sentence is gone --
MAINTAIN_MODE_LIST_PHRASE='`structure`, `docs`, `clients`, `rules`, or `backlog`'
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "${MAINTAIN_MODE_LIST_PHRASE}" "MC32 SKILL.md grammar lists rules and backlog as valid mode tokens"
assert_file_lacks_phrase "${MAINTAIN_SKILL_MD}" "is not yet a valid mode" "MC33 SKILL.md no longer says rules is not yet a valid mode"

# --- codex.md parity mention: a rule/lesson-curation mention is added to the
# audited-drift sentence, per Q&A round 1 -- literal quoted from the plan's
# Files to Modify example so Phase 4 has an unambiguous target -------------
MAINTAIN_CODEX_RULE_MENTION='`## Critical Rules` / topic-doc rule curation'
assert_file_has_phrase "${MAINTAIN_CODEX_MD}" "${MAINTAIN_CODEX_RULE_MENTION}" "MC34 codex.md mentions rule/lesson curation for Claude/Codex parity"

# --- agents/rules-maintainer.md: shared finding schema + Garden's evidence
# discipline preserved verbatim ---------------------------------------------
assert_file_has_phrase "${MAINTAIN_AGENT_RULES}" "Rule hygiene" "MC35 rules-maintainer.md documents Category: Rule hygiene"
assert_file_has_phrase "${MAINTAIN_AGENT_RULES}" "Demote and Archive require fresh \`Grep\`/\`Read\` evidence" "MC36 rules-maintainer.md preserves fresh Grep/Read evidence discipline for Demote/Archive"
assert_file_has_phrase "${MAINTAIN_AGENT_RULES}" "Quote each bullet being merged" "MC37 rules-maintainer.md preserves quoted-bullets evidence discipline for Merge"
assert_file_has_phrase "${MAINTAIN_AGENT_RULES}" "Default is Keep" "MC38 rules-maintainer.md preserves default-Keep classification"
assert_file_has_phrase "${MAINTAIN_AGENT_RULES}" "you never edit files" "MC39 rules-maintainer.md states it is read-only and never edits files"

# --- modes/rules.md: references check.sh as the threshold source of truth,
# never restates the numeric marks, and states the legacy lessons-learned*.md
# migration behavior (survivors relocated + legacy file deleted, same PR) --
assert_file_has_phrase "${MAINTAIN_MODE_RULES}" "scripts/check.sh" "MC40 rules.md references scripts/check.sh as the source of truth for context-budget thresholds"
assert_file_lacks_phrase "${MAINTAIN_MODE_RULES}" "~10" "MC41 rules.md must not restate the Critical-Rules numeric threshold"
assert_file_lacks_phrase "${MAINTAIN_MODE_RULES}" "~25" "MC42 rules.md must not restate the topic-doc numeric threshold"
assert_file_has_phrase "${MAINTAIN_MODE_RULES}" "lessons-learned*.md" "MC43 rules.md names legacy lessons-learned*.md files"
assert_file_has_phrase "${MAINTAIN_MODE_RULES}" "same PR" "MC44 rules.md states legacy survivors are relocated and the legacy file deleted in the same PR"

# =====================================================================
# backlog mode -- consolidation of the open Followup queue (merge dups,
# batch small items, promote). backlog is a fifth single mode, deliberately
# EXCLUDED from `all` because its apply path mutates GitHub issues, not repo
# files. Mirrors the #545/#546 anchor-phrase idiom above.
# =====================================================================

# --- Mode parsing: backlog.md names backlog-maintainer as its sole analyzer,
# mirroring MC1-3/MC26 -------------------------------------------------------
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "backlog-maintainer" "MCB1 backlog.md names backlog-maintainer"

# --- One-mode-one-analyzer gating: backlog.md must not name the other four
# analyzers, mirroring the MC4-9/MC27-29 negative-test pattern ---------------
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" "structure-maintainer" "MCB2 backlog.md must not name structure-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" "docs-maintainer" "MCB3 backlog.md must not name docs-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" "portability-maintainer" "MCB4 backlog.md must not name portability-maintainer"
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" "rules-maintainer" "MCB5 backlog.md must not name rules-maintainer"

# --- SKILL.md Phase 3 dispatch: mode backlog launches only backlog-maintainer,
# same "launch only \`<agent>\`" phrasing as the other modes (also the
# backtick reference check.sh --write resolves into the agents/workflow-deps
# tables) -------------------------------------------------------------------
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "launch only \`backlog-maintainer\`" "MCB6 SKILL.md Phase 3 dispatches mode backlog to launch only backlog-maintainer"

# --- backlog is excluded from `all` in both client files (it mutates GitHub
# issues, not repo files) ---------------------------------------------------
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "is excluded from \`all\`" "MCB7 SKILL.md documents backlog as excluded from all"
assert_file_has_phrase "${MAINTAIN_CODEX_MD}" "is excluded from \`all\`" "MCB8 codex.md documents backlog as excluded from all"

# --- codex.md dispatch parity: mode backlog launches only backlog-maintainer,
# and mode all still launches exactly the four repo-audit workers -----------
assert_file_has_phrase "${MAINTAIN_CODEX_MD}" "Mode \`backlog\` launches only \`backlog-maintainer\`" "MCB9 codex.md dispatches mode backlog to backlog-maintainer"
assert_file_has_phrase "${MAINTAIN_CODEX_MD}" "Mode \`all\` launches all four workers in parallel." "MCB10 codex.md keeps mode all at the four repo-audit workers (backlog excluded)"

# --- backlog-maintainer.md: sole-owned category, read-only discipline, the
# default-Keep classification, and no stale-close action --------------------
assert_file_has_phrase "${MAINTAIN_AGENT_BACKLOG}" "Followup backlog" "MCB11 backlog-maintainer.md documents Category: Followup backlog"
assert_file_has_phrase "${MAINTAIN_AGENT_BACKLOG}" "you never close, edit, or create issues" "MCB12 backlog-maintainer.md states it is read-only and never mutates GitHub"
assert_file_has_phrase "${MAINTAIN_AGENT_BACKLOG}" "Default is Keep" "MCB13 backlog-maintainer.md preserves default-Keep classification"
assert_file_has_phrase "${MAINTAIN_AGENT_BACKLOG}" "no Close-stale action" "MCB14 backlog-maintainer.md has no stale-close action (no expiry)"

# --- modes/backlog.md apply path: GitHub-issue mutations, not a worktree/PR;
# supersede-close preserves content; created polish ticket carries no Followup
# label ---------------------------------------------------------------------
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "no worktree, no branch, no commit, no PR" "MCB15 backlog.md apply path opens no worktree/branch/commit/PR"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "Superseded by #<new> — consolidated via /cenci:maintain backlog." "MCB16 backlog.md supersede-closes each source with the consolidation comment"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "Create the ticket with **no** \`Followup\` label" "MCB17 backlog.md creates the polish ticket without the Followup label"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "stop before closing any source" "MCB18 backlog.md never closes a source before the new ticket exists"

# =====================================================================
# #740 -- migrate backlog mode's polish-ticket create off the
# `TITLE=$(cat ...) && [[ -n "$TITLE" ]] && gh issue create ... --title
# "$TITLE"` read-back pattern (a `&&` compound that can never auto-approve
# under any prefix rule) onto `gh api repos/<owner>/<repo>/issues -X POST
# --input <json-file>` with a Write-authored JSON payload, and narrow
# maintain's allowed-tools to drop the three grants (`cat`/`rm`/`mkdir`) that
# existed only to support that pattern and are otherwise unused in SKILL.md
# or modes/*.md. None of these production edits exist yet at RED-phase time
# (a later implementation phase's job) -- every assertion below is expected
# to fail until then.
# =====================================================================

assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "-X POST --input" "MCB19 backlog.md Batch create uses gh api ... -X POST --input"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "--jq .number" "MCB20 backlog.md Batch create parses the new issue number via --jq .number"
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" 'TITLE=$(cat' "MCB21 backlog.md must not read a title back via TITLE=\$(cat"
assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" '--title "$TITLE"' "MCB22 backlog.md must not inline-interpolate --title \"\$TITLE\""

# --- SKILL.md frontmatter: drop the three grants that existed only to
# support the removed read-back pattern (neither cat, rm, nor mkdir is
# invoked anywhere in SKILL.md or modes/*.md once the migration lands) -----
assert_file_lacks_phrase "${MAINTAIN_SKILL_MD}" "Bash(cat:*)" "MCB23 SKILL.md frontmatter must not grant Bash(cat:*)"
assert_file_lacks_phrase "${MAINTAIN_SKILL_MD}" "Bash(rm:*)" "MCB24 SKILL.md frontmatter must not grant Bash(rm:*)"
assert_file_lacks_phrase "${MAINTAIN_SKILL_MD}" "Bash(mkdir:*)" "MCB25 SKILL.md frontmatter must not grant Bash(mkdir:*)"

# --- Over-migration guard: the unchanged gh issue close / --remove-label
# calls (Duplicate merge / Promote) carry no interpolated free text and must
# still be present verbatim -- only title-carrying writes migrate ----------
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "gh issue close" "MCB26 backlog.md still uses gh issue close for Duplicate merge/supersede"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" '--remove-label "Followup"' "MCB27 backlog.md still uses --remove-label \"Followup\" for Promote"

# =====================================================================
# #756 -- MCB28+ hardening: backlog.md's Batch polish-ticket payload build
# migrates from hand-escaped JSON ("Escape every ...") to mechanical
# jq -n --rawfile encoding, per the canonical snippet centralized in
# shell-rules/SKILL.md. maintain's allowed-tools gains a symmetric
# Bash(jq -n:*) grant (backlog.md's jq -n is maintain's first jq binary
# invocation -- without the grant it hard-prompts). None of these
# production edits exist yet at RED-phase time (a later implementation
# phase's job) -- every assertion below is expected to fail until then.
# =====================================================================

assert_file_lacks_phrase "${MAINTAIN_MODE_BACKLOG}" "Escape every" "MCB28 backlog.md must not retain a hand-escaping instruction"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "jq -n" "MCB29 backlog.md Batch create payload built with jq -n"
assert_file_has_phrase "${MAINTAIN_MODE_BACKLOG}" "--rawfile" "MCB30 backlog.md Batch create payload uses --rawfile for the raw title/body"
assert_file_has_phrase "${MAINTAIN_SKILL_MD}" "Bash(jq -n:*)" "MCB31 SKILL.md frontmatter grants Bash(jq -n:*), symmetric with refine"

# --- Garden retirement (#547): flow/skills/garden/ must be gone, and no
# retired-command literal (the old skill's slash-invocation prefixed with
# either the Claude or Codex client sigil) may remain live anywhere in the
# repo. The needle is built from concatenated parts so this assertion's own
# source line never self-matches its own grep. -------------------------------
if [[ -d "${FLOW_DIR}/skills/garden" ]]; then
  fail "MC45 flow/skills/garden/ must be deleted (garden is retired)"
fi

REPO_ROOT="$(cd "${FLOW_DIR}/.." && pwd)"
if [[ -z "${REPO_ROOT}" || ! -d "${REPO_ROOT}" ]]; then
  fail "MC46 setup: REPO_ROOT resolution failed (cd \"${FLOW_DIR}/..\" did not resolve to a real directory)"
else
  GARDEN_NEEDLE_PART1="cenci:"
  GARDEN_NEEDLE_PART2="garden"
  GARDEN_NEEDLE="${GARDEN_NEEDLE_PART1}${GARDEN_NEEDLE_PART2}"
  GARDEN_GREP_STDERR="$(mktemp)"
  GARDEN_HITS="$(grep -rlF \
    --exclude-dir=.git \
    --exclude-dir=.worktrees \
    --exclude-dir=worktrees \
    --exclude="migrating-to-cenci.md" \
    -- "${GARDEN_NEEDLE}" "${REPO_ROOT}" \
    2>"${GARDEN_GREP_STDERR}")"
  GARDEN_GREP_CODE=$?
  if [[ "${GARDEN_GREP_CODE}" -gt 1 ]]; then
    fail "MC46 setup: grep search over ${REPO_ROOT} failed (exit ${GARDEN_GREP_CODE}): $(cat "${GARDEN_GREP_STDERR}")"
  elif [[ -n "${GARDEN_HITS}" ]]; then
    fail "MC46 no live retired-garden-command reference may remain outside docs/migrating-to-cenci.md; found in: ${GARDEN_HITS}"
  fi
  rm -f "${GARDEN_GREP_STDERR}"
fi

echo "maintain.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
