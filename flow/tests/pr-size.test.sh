#!/usr/bin/env bash
# Behavioral suite for skills/implement/scripts/pr-size.sh -- Phase 9's
# measurement of the final diff against the S/M/L table (docs/ticket-sizing.md)
# and the PR-body `Size: <letter> (<files> files, <lines> lines) vs ticket
# <letter>` line. Builds a throwaway git repo per scenario; no gh, no network.
#
# Scenarios:
#   1 S diff vs ticket S -> mismatch=none, no flag line
#   2 M diff (lines > 400) vs ticket S -> mismatch=above, founder flag
#   3 letter read from --plan's `### Size Estimate: <letter>` heading
#   4 no ticket letter -> ticket=unknown, mismatch=unknown, unverified flag
#   5 > L bound (61 files) -> size=XL, mismatch=beyond, must-split flag
#   6 lines are insertions + deletions; a binary file counts as one file, 0 lines
#   7 bad base ref -> exit 2
#   9 (P9) --generated-glob budgets generated files separately: 250 hand-written
#     lines + 4,800 generated lines is size=S with the glob and size=XL without it,
#     each asserted against the exact full stdout
#  10 (P17) empty and `*`-only globs are ignored: output byte-identical to no glob
#  11 (P20) the fixed generated ceiling: 60 files / 10,000 lines is within, 61 files
#     or 10,001 lines is exceeds, and the flag line sits directly under `Size:`
#  12 (P21) a binary generated file counts as one generated file and zero lines
#  13 matcher parity with automerge.protectedPaths (docs/autonomous-loop.md)
#  14 `Generated globs matched:` lists only matching globs, in argument order
#  15 renames classify by destination path; unusual path bytes are read via -z
#  16 line order with a mismatch flag; --generated-glob without a value exits 2
#  17 the glob path fails closed: git's reason is kept, no temp files, and a
#     malformed `-z` numstat stream (PATH shim) each exit 2 with empty stdout
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "pr-size.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "pr-size.test.sh: failed to resolve flow directory." >&2; exit 2; }
SCRIPT="${FLOW_DIR}/skills/implement/scripts/pr-size.sh"
failures=0
fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }
assert_eq() { [[ "$1" == "$2" ]] || fail "$3: expected [$2], got [$1]"; }
assert_contains() { [[ "$1" == *"$2"* ]] || fail "$3: expected to contain [$2], got [$1]"; }
assert_not_contains() { [[ "$1" != *"$2"* ]] || fail "$3: expected NOT to contain [$2]"; }

[[ -r "${SCRIPT}" ]] || { fail "script missing: ${SCRIPT}"; echo "pr-size.test.sh: failures=${failures}"; exit 1; }
T="$(mktemp -d)" || { echo "mktemp failed" >&2; exit 2; }
trap 'rm -rf "${T}"' EXIT

# new_repo <dir> -- a repo with one base commit on `main`.
new_repo() {
  local d="$1"
  git init -q -b main "${d}" >/dev/null 2>&1 || git init -q "${d}"
  git -C "${d}" config user.email t@example.com
  git -C "${d}" config user.name t
  printf 'base\n' > "${d}/base.txt"
  git -C "${d}" add -A && git -C "${d}" commit -q -m base
  git -C "${d}" checkout -q -b feature
}
# add_lines <dir> <file> <n> -- append n lines to file.
add_lines() { local i; for ((i=0;i<$3;i++)); do echo "line $i $RANDOM" >> "$1/$2"; done; }

# --- 1. S vs S ------------------------------------------------------------------
R="${T}/r1"; new_repo "${R}"; add_lines "${R}" a.txt 50; add_lines "${R}" b.txt 50
git -C "${R}" add -A && git -C "${R}" commit -q -m s
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case1 exit"
assert_contains "${OUT}" "files=2 lines=100 size=S ticket=S mismatch=none" "case1 machine line"
assert_contains "${OUT}" "Size: S (2 files, 100 lines) vs ticket S" "case1 body line"
assert_not_contains "${OUT}" "Size mismatch" "case1 no flag"

# --- 2. M diff vs ticket S -> one size above, flagged to the founder -------------
R="${T}/r2"; new_repo "${R}"; add_lines "${R}" a.txt 450
git -C "${R}" add -A && git -C "${R}" commit -q -m m
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case2 exit (a mismatch is a flag, not an error)"
assert_contains "${OUT}" "files=1 lines=450 size=M ticket=S mismatch=above" "case2 machine line"
assert_contains "${OUT}" "Size: M (1 files, 450 lines) vs ticket S" "case2 body line"
assert_contains "${OUT}" "**Size mismatch**: the PR is one size above its ticket (M vs S) — founder decision required; do not merge on green checks alone." "case2 founder flag"

# --- 3. letter from the plan file -------------------------------------------------
printf -- '---\nticketId: 42\n---\n## Implementation Plan\n### Size Estimate: M\nBound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.\nRationale: two files.\n' > "${T}/plan.md"
OUT="$(bash "${SCRIPT}" "${R}" main --plan "${T}/plan.md" 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case3 exit"
assert_contains "${OUT}" "size=M ticket=M mismatch=none" "case3 letter read from the plan heading"
OUT="$(bash "${SCRIPT}" "${R}" main --plan "${T}/plan.md" --ticket L 2>/dev/null)"
assert_contains "${OUT}" "ticket=L mismatch=below" "case3b --ticket overrides --plan"

# --- 4. unknown ticket size ------------------------------------------------------
OUT="$(bash "${SCRIPT}" "${R}" main 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case4 exit"
assert_contains "${OUT}" "ticket=unknown mismatch=unknown" "case4 machine line"
assert_contains "${OUT}" "vs ticket unknown" "case4 body line"
assert_contains "${OUT}" "**Size unverified**" "case4 unverified flag"

# --- 5. beyond L ---------------------------------------------------------------------
R="${T}/r5"; new_repo "${R}"; for ((i=0;i<61;i++)); do printf 'x\n' > "${R}/f${i}.txt"; done
git -C "${R}" add -A && git -C "${R}" commit -q -m xl
OUT="$(bash "${SCRIPT}" "${R}" main --ticket L 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case5 exit"
assert_contains "${OUT}" "files=61 lines=61 size=XL ticket=L mismatch=beyond" "case5 machine line"
assert_contains "${OUT}" "Size: beyond L (61 files, 61 lines) vs ticket L" "case5 body line"
assert_contains "${OUT}" "it must be split; do not merge" "case5 split flag"

# --- 6. insertions + deletions; binary counts as a file with 0 lines ------------
R="${T}/r6"; new_repo "${R}"
printf 'one\ntwo\nthree\n' > "${R}/base.txt"   # 1 deletion (base) + 3 insertions
printf '\x89PNG\x00\x01\x02\x00\xff\xfe\x00' > "${R}/img.bin"
git -C "${R}" add -A && git -C "${R}" commit -q -m mix
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S 2>/dev/null)"
assert_contains "${OUT}" "files=2 lines=4 size=S" "case6 insertions+deletions, binary = 0 lines"

# --- 7. git failure -> exit 2 ----------------------------------------------------------
bash "${SCRIPT}" "${R}" no-such-ref --ticket S >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7 bad base ref exits 2"
bash "${SCRIPT}" "${R}" main --ticket Q >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case7b invalid --ticket letter exits 2"

# --- 8. Documented trivial plans, with real fenced context-bundle contents -------
python3 - "${SCRIPT}" "${R}" "${T}" <<'PY' || fail "case8 trivial-plan compatibility"
import pathlib
import subprocess
import sys

script, repo, tmp = sys.argv[1:]
# Full legacy Claude persistence shape: main-agent sections followed by the
# context-gatherer's fenced ticket body. Approval, a one-line prose plan and
# the original estimate are all required to enable compatibility.
legacy = '''---
version: 1
mode: ticket
ticketId: 42
ticketTitle: "Fix a label"
slug: fix-a-label
isChild: false
isLastChild: false
parentId: null
createdAt: 2026-11-22T10:30:00Z
status: planned
approval: trivial
planCommitSha: abc123def
stalenessPaths: flow/example.md
---

## User Context
None

## Q&A from Planning
No questions asked

## Implementation Plan
Trivial ticket — implementation follows the ticket body directly; see ## Ticket Details.

## Architectural Context
N/A — no codebase exploration; triage judged the ticket unambiguous from its own body.

## Attachment Summaries
None

## Ticket Details
Fix a label
````text
## Description
Correct the existing label in one file.
### Size Estimate: M
Bound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.
Rationale: One label correction.
### Acceptance Criteria
- The existing label is corrected.
```markdown
## Implementation Plan
### Size Estimate: L
```
````

## Project Context
Use existing patterns.
'''
marker = 'Trivial ticket — implementation follows the ticket body directly; see ## Ticket Details.'
confirmed = '''### Size Estimate: M
Bound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.
Rationale: One label correction.
'''
smaller_confirmed = '''### Size Estimate: S
Bound: <= 10 changed files, <= 400 changed lines, one concern in one project, no schema change, no automerge protected path.
Rationale: The existing ticket requires one label correction.
'''
cases = [
    ('legacy-trivial', legacy, 'M', 0),
    ('paraphrased-legacy-S', legacy.replace(marker, 'See Ticket Details for implementation.')
        .replace('### Size Estimate: M\nBound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.',
                 '### Size Estimate: S\nBound: <= 10 changed files, <= 400 changed lines, one concern in one project, no schema change, no automerge protected path.'), 'S', 0),
    ('new-trivial', legacy.replace(marker, marker + '\n\n' + confirmed), 'M', 0),
    ('confirmed-takes-precedence', legacy.replace(marker, marker + '\n\n' + smaller_confirmed), 'S', 0),
    ('regular-missing-confirmed', legacy.replace('approval: trivial', 'approval: pending-human')
        .replace(marker, '### Summary\nImplement the ticket.'), 'unknown', 0),
    ('empty-plan', legacy.replace(marker, ''), 'unknown', 0),
    ('marker-alone', legacy.replace('approval: trivial', 'approval: pending-human'), 'unknown', 0),
    ('duplicate-approval', legacy.replace('approval: trivial', 'approval: trivial\napproval: pending-human'), 'unknown', 0),
    ('extra-plan-work', legacy.replace(marker, marker + '\n### Files to Modify\nflow/example.md'), 'unknown', 0),
    ('malformed-confirmed', legacy.replace(marker, marker + '\n### Size Estimate: XL'), 'unknown', 0),
    ('malformed-size-only', legacy.replace(marker, '### Size Estimate: XL'), 'unknown', 0),
    ('empty-confirmed-size', legacy.replace(marker, '### Size Estimate:'), 'unknown', 0),
    ('heading-only-plan', legacy.replace(marker, '# Implementation follows the ticket'), 'unknown', 0),
    ('fenced-plan', legacy.replace(marker, '```text\nSee Ticket Details for implementation.\n```'), 'unknown', 0),
    ('missing-original', legacy.replace('### Size Estimate: M\n', ''), 'unknown', 0),
    ('invalid-original', legacy.replace('### Size Estimate: M\n', '### Size Estimate: XL\n'), 'unknown', 0),
    ('fenced-approval', legacy.replace('approval: trivial\n', '').replace('Fix a label\n````text',
        'Fix a label\n````text\napproval: trivial'), 'unknown', 0),
    ('unaccepted-correction', legacy.replace(marker, marker + '\n### Size Estimate: L'), None, 2),
    ('malformed-acceptance', legacy.replace(marker, marker + '\n### Size Acceptance\nOriginal size: M\nAccepted size: L'), None, 2),
]
for name, plan, ticket, expected_rc in cases:
    path = pathlib.Path(tmp) / f'{name}.md'
    path.write_text(plan)
    result = subprocess.run(['bash', script, repo, 'main', '--plan', str(path)],
                            capture_output=True, text=True)
    assert result.returncode == expected_rc, (name, result)
    if expected_rc:
        assert not result.stdout and 'Size Acceptance' in result.stderr, (name, result)
    else:
        assert f'ticket={ticket} mismatch=' in result.stdout, (name, result)
        assert 'accepted=false' in result.stdout, (name, result)
        if ticket != 'unknown':
            assert f'vs ticket {ticket}' in result.stdout, (name, result)
            assert '**Size unverified**' not in result.stdout, (name, result)
        if name == 'paraphrased-legacy-S':
            assert 'original=S accepted=false' in result.stdout, (name, result)
# Structural legacy recognition must not allow the explicit override to skip
# original-M correction approval either.
path = pathlib.Path(tmp) / 'legacy-trivial-override.md'
path.write_text(legacy)
result = subprocess.run(['bash', script, repo, 'main', '--plan', str(path), '--ticket', 'L'],
                        capture_output=True, text=True)
assert result.returncode == 2 and not result.stdout and 'Size Acceptance' in result.stderr, result
# The Claude procedure must actually carry that estimate into the main-agent
# section before appending the ticket bundle; the bundle alone is insufficient.
phase = (pathlib.Path(script).parent.parent / 'phases/phase-1-plan.md').read_text()
trivial = phase.split('## Trivial Fast Path\n', 1)[1].split('\n## Lean Approval Path', 1)[0]
assert 'Follow it with the confirmed `### Size Estimate: <letter>` and its `Bound:` and `Rationale:` lines, copied verbatim from the ticket body in the existing context bundle.' in trivial
assert 'if that estimate is missing, malformed or ambiguous, leave this branch for `## New Plan` before persisting or continuing.' in trivial
print(f'trivial-plan fixtures: {len(cases)} passed')
PY

# --- generated-file budgeting (#1708) ----------------------------------------------
CEILING_FLAG='**Generated ceiling exceeded**: generated files exceed the fixed cenci ceiling (<= 60 generated files, <= 10,000 generated changed lines) — it must be split; do not merge.'

# commit_all <dir> <message>
commit_all() { git -C "$1" add -A && git -C "$1" commit -q -m "$2"; }
# write_lines <dir> <file> <n> -- create (with parents) a file of n lines.
write_lines() { mkdir -p "$(dirname "$1/$2")" && seq 1 "$3" > "$1/$2"; }
# line_n <text> <n> -- the nth line of text.
line_n() { printf '%s\n' "$1" | sed -n "${2}p"; }

# --- 9. (P9) hand-written vs generated: 250 + 4,800 lines ------------------------------
R="${T}/r9"; new_repo "${R}"
write_lines "${R}" src/a.txt 100; write_lines "${R}" src/b.txt 100; write_lines "${R}" src/c.txt 50
write_lines "${R}" gen/api.gen.txt 4800
commit_all "${R}" mixed
EXPECT_WITH_GLOB=$'files=3 lines=250 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=1 generated_lines=4800 generated=within\nSize: S (3 files, 250 lines) vs ticket S; generated: 1 files, 4800 lines\nGenerated globs matched: gen/'
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case9 exit with a glob"
assert_eq "${OUT}" "${EXPECT_WITH_GLOB}" "case9 exact stdout with a matching glob (size=S on hand-written totals)"
EXPECT_NO_GLOB=$'files=4 lines=5050 size=XL ticket=S mismatch=beyond original=unknown accepted=false\nSize: beyond L (4 files, 5050 lines) vs ticket S\n**Size mismatch**: the PR exceeds the L bound (<= 60 changed files, <= 5,000 changed lines) — it must be split; do not merge.'
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case9 exit without a glob"
assert_eq "${OUT}" "${EXPECT_NO_GLOB}" "case9 exact stdout with no glob (size=XL, byte-identical to today)"
EXPECT_MISS=$'files=4 lines=5050 size=XL ticket=S mismatch=beyond original=unknown accepted=false generated_files=0 generated_lines=0 generated=within\nSize: beyond L (4 files, 5050 lines) vs ticket S; generated: 0 files, 0 lines\nGenerated globs matched: none\n**Size mismatch**: the PR exceeds the L bound (<= 60 changed files, <= 5,000 changed lines) — it must be split; do not merge.'
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'nothing/here/' 2>"${T}/err")"
assert_eq "${OUT}" "${EXPECT_MISS}" "case9 a glob that matches nothing keeps every path hand-written and lists none"

# --- 10. (P17) empty and *-only globs are ignored --------------------------------------
for ignored in '*' '**' '***' ''; do
  OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob "${ignored}" 2>"${T}/err")"; rc=$?
  assert_eq "${rc}" "0" "case10 exit for ignored glob [${ignored}]"
  assert_eq "${OUT}" "${EXPECT_NO_GLOB}" "case10 glob [${ignored}] is ignored: output byte-identical to no glob"
done
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob '*' --generated-glob '**' 2>"${T}/err")"
assert_eq "${OUT}" "${EXPECT_NO_GLOB}" "case10 several ignored globs together are still byte-identical to no glob"
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob '*' --generated-glob 'gen/' --generated-glob '' 2>"${T}/err")"
assert_eq "${OUT}" "${EXPECT_WITH_GLOB}" "case10 a real glob next to ignored ones behaves as the real glob alone"

# --- 11. (P20) the fixed generated ceiling ---------------------------------------------
# make_gen_repo <dir> <generated-files> <generated-lines> -- gen/f0 carries the
# remainder, every other generated file is one line; src/h.txt is hand-written.
make_gen_repo() {
  local d="$1" n="$2" total="$3" i
  new_repo "${d}"
  write_lines "${d}" src/h.txt 3
  write_lines "${d}" gen/f0.txt "$((total - (n - 1)))"
  for ((i=1;i<n;i++)); do write_lines "${d}" "gen/f${i}.txt" 1; done
  commit_all "${d}" gen
}
R="${T}/r11a"; make_gen_repo "${R}" 60 10000
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case11a exit"
assert_eq "$(line_n "${OUT}" 1)" "files=1 lines=3 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=60 generated_lines=10000 generated=within" "case11a exactly 60 files / 10,000 lines is within"
assert_eq "$(line_n "${OUT}" 2)" "Size: S (1 files, 3 lines) vs ticket S; generated: 60 files, 10000 lines" "case11a Size line carries the generated totals"
assert_eq "$(line_n "${OUT}" 3)" "Generated globs matched: gen/" "case11a no ceiling flag when within"
assert_not_contains "${OUT}" "Generated ceiling exceeded" "case11a within the ceiling prints no flag"

R="${T}/r11b"; make_gen_repo "${R}" 61 10000
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case11b exit (the ceiling is a flag, not an error)"
assert_contains "$(line_n "${OUT}" 1)" "generated_files=61 generated_lines=10000 generated=exceeds" "case11b 61 files exceeds"
assert_contains "$(line_n "${OUT}" 2)" "Size: S (1 files, 3 lines) vs ticket S; generated: 61 files, 10000 lines" "case11b Size line"
assert_eq "$(line_n "${OUT}" 3)" "${CEILING_FLAG}" "case11b the ceiling flag is directly under the Size line"
assert_eq "$(line_n "${OUT}" 4)" "Generated globs matched: gen/" "case11b matched globs follow the flag"

R="${T}/r11c"; make_gen_repo "${R}" 60 10001
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"
assert_contains "$(line_n "${OUT}" 1)" "generated_files=60 generated_lines=10001 generated=exceeds" "case11c 10,001 lines exceeds"
assert_eq "$(line_n "${OUT}" 3)" "${CEILING_FLAG}" "case11c the ceiling flag is directly under the Size line"
assert_eq "$(line_n "${OUT}" 4)" "Generated globs matched: gen/" "case11c matched globs follow the flag"

# --- 12. (P21) a binary generated file is one file and zero lines ---------------------
R="${T}/r12"; new_repo "${R}"
write_lines "${R}" src/a.txt 10
printf '\x89PNG\x00\x01\x02\x00\xff\xfe\x00' > "${R}/src/logo.bin"
mkdir -p "${R}/gen"
printf '\x89PNG\x00\x01\x02\x00\xff\xfe\x00' > "${R}/gen/img.bin"
write_lines "${R}" gen/t.txt 5
commit_all "${R}" bin
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"
assert_eq "$(line_n "${OUT}" 1)" "files=2 lines=10 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=2 generated_lines=5 generated=within" "case12 binary generated = 1 file, 0 lines; hand-written binary stays hand-written"
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/img.bin' 2>"${T}/err")"
assert_contains "$(line_n "${OUT}" 1)" "files=3 lines=15 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=1 generated_lines=0 generated=within" "case12 a lone binary generated file counts 1 file and 0 lines"

# --- 13. matcher parity with automerge.protectedPaths semantics -------------------------
# probe <glob> <path> <yes|no> <label> -- does <glob> classify <path> as generated?
PROBE_REPO="${T}/probe"; new_repo "${PROBE_REPO}"
git -C "${PROBE_REPO}" config diff.renames true
probe() {
  local glob="$1" path="$2" want="$3" label="$4" out first expect
  git -C "${PROBE_REPO}" checkout -q -B probe main || { fail "probe checkout failed: ${label}"; return; }
  mkdir -p "$(dirname "${PROBE_REPO}/${path}")" && printf 'x\n' > "${PROBE_REPO}/${path}"
  commit_all "${PROBE_REPO}" probe >/dev/null 2>&1 || { fail "probe commit failed: ${label}"; return; }
  out="$(bash "${SCRIPT}" "${PROBE_REPO}" main --ticket S --generated-glob "${glob}" 2>"${T}/err")"
  first="$(line_n "${out}" 1)"
  if [[ "${want}" == "yes" ]]; then expect="files=0 lines=0 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=1 generated_lines=1 generated=within"
  else expect="files=1 lines=1 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=0 generated_lines=0 generated=within"; fi
  assert_eq "${first}" "${expect}" "case13 ${label}: glob [${glob}] vs path [${path}] expected ${want}"
}
probe 'flow/skills/' 'flow/skills/implement/SKILL.md' yes "trailing / covers everything beneath"
probe 'flow/skills/' 'flow/skillsx/a.md' no "trailing / needs the slash"
probe 'flow/skills' 'flow/skills/implement/SKILL.md' yes "bare directory name covers everything beneath"
probe 'flow/skills' 'flow/skills' yes "bare name matches the exact path"
probe 'flow/skills' 'flow/skills-extra/a.md' no "bare name does not match a sibling prefix"
probe 'watch/main.go' 'watch/main.go' yes "exact file"
probe 'watch/main.go' 'watch/main.go.bak' no "exact file does not match .bak"
probe 'watch/plugin' 'watch/plugin/x.go' yes "bare directory watch/plugin"
probe 'watch/plugin' 'watch/plugins/x.go' no "watch/plugin does not match plugins/"
probe 'install.sh' 'install.sh' yes "root file"
probe 'install.sh' 'sub/install.sh' no "pattern is anchored at the repo root"
probe '*install.sh' 'sub/install.sh' yes "leading * matches anywhere"
probe '*install.sh' 'install.sh' yes "leading * also matches the root file"
probe '*.github/workflows/*' '.github/workflows/ci.yml' yes "protectedPaths example *.github/workflows/*"
probe '*/security/*' 'a/security/b.go' yes "protectedPaths example */security/*"
probe 'docs/API/' 'Docs/api/x.md' yes "case-insensitive"
probe 'gen/*.go' 'gen/a/b/c.go' yes "* spans /"
probe 'gen/*.go' 'gen/x.go/extra' no "a pattern containing * gets no directory extension"
probe 'a/**/b' 'a/x/b' yes "** is two stars"
probe 'docs/a?.md' 'docs/a?.md' yes "? is a literal character"
probe 'docs/a?.md' 'docs/ab.md' no "? is not a single-character wildcard"
probe 'docs/[ab].md' 'docs/[ab].md' yes "[ is a literal character"
probe 'docs/[ab].md' 'docs/a.md' no "[ab] is not a character class"
probe 'gen/*/' 'gen/a/b' yes "trailing / after * still covers everything beneath"
probe 'gen/x*y/z' 'gen/xay/z' yes "middle *"
probe 'gen/x*y/z' 'gen/xay/zz' no "last segment is a suffix"

# --- 14. `Generated globs matched:` lists only matching globs, in argument order -------
R="${T}/r14"; new_repo "${R}"
write_lines "${R}" gen/a.txt 2; write_lines "${R}" src/b.txt 3; write_lines "${R}" docs/c.txt 4
commit_all "${R}" order
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'zzz/' --generated-glob 'SRC/b.txt' --generated-glob 'gen/' --generated-glob 'qqq*' 2>"${T}/err")"
assert_eq "$(line_n "${OUT}" 3)" "Generated globs matched: SRC/b.txt, gen/" "case14 only matching globs, in argument order, as given"
assert_eq "$(line_n "${OUT}" 1)" "files=1 lines=4 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=2 generated_lines=5 generated=within" "case14 a path is generated when any glob matches"
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' --generated-glob 'gen/' 2>"${T}/err")"
assert_eq "$(line_n "${OUT}" 3)" "Generated globs matched: gen/" "case14 a repeated glob is listed once"

# --- 15. renames classify by destination; odd path bytes are read via -z ---------------
R="${T}/r15"; new_repo "${R}"; git -C "${R}" config diff.renames true
git -C "${R}" checkout -q main
write_lines "${R}" old/a.txt 30
commit_all "${R}" old
git -C "${R}" checkout -q -B feature main
mkdir -p "${R}/gen"
git -C "${R}" mv old/a.txt gen/a.txt
printf 'extra 1\nextra 2\n' >> "${R}/gen/a.txt"
printf 'x\n' > "${R}/gen/café name.txt"
printf 'x\n' > "${R}/gen/line"$'\n'"break.txt"
commit_all "${R}" rename
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"
assert_eq "$(line_n "${OUT}" 1)" "files=0 lines=0 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=3 generated_lines=4 generated=within" "case15 a rename into gen/ and quoted/newline path names are all generated"
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'old/' 2>"${T}/err")"
assert_eq "$(line_n "${OUT}" 3)" "Generated globs matched: none" "case15 the source side of a rename never matches"
assert_contains "$(line_n "${OUT}" 1)" "files=3 " "case15 the rename counts as one hand-written file when only the old path is globbed"

# --- 16. line order with a mismatch flag; missing value is a usage error ---------------
R="${T}/r16"; new_repo "${R}"
write_lines "${R}" src/big.txt 450; write_lines "${R}" gen/g.txt 7
commit_all "${R}" flagged
OUT="$(bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"
EXPECT_ORDER=$'files=1 lines=450 size=M ticket=S mismatch=above original=unknown accepted=false generated_files=1 generated_lines=7 generated=within\nSize: M (1 files, 450 lines) vs ticket S; generated: 1 files, 7 lines\nGenerated globs matched: gen/\n**Size mismatch**: the PR is one size above its ticket (M vs S) — founder decision required; do not merge on green checks alone.'
assert_eq "${OUT}" "${EXPECT_ORDER}" "case16 matched-globs line sits before the unchanged mismatch line"
bash "${SCRIPT}" "${R}" main --ticket S --generated-glob >/dev/null 2>"${T}/err"; rc=$?
assert_eq "${rc}" "2" "case16 --generated-glob without a value exits 2"

# --- 17. the glob path fails closed: a git failure never prints a size ----
# A bad base ref with a glob exits 2, prints nothing on stdout and keeps git's reason.
OUT="$(LC_ALL=C bash "${SCRIPT}" "${R}" no-such-ref --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "2" "case17a bad base ref with a glob exits 2"
assert_eq "${OUT}" "" "case17a bad base ref with a glob prints nothing on stdout"
assert_contains "$(<"${T}/err")" "unknown revision" "case17a the die message carries git's reason"
# No scratch space is needed even with generated globs.
OUT="$(TMPDIR="${T}/no-such-tmpdir" bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
assert_eq "${rc}" "0" "case17b an unusable TMPDIR needs no fallback"
assert_eq "${OUT}" "${EXPECT_ORDER}" "case17b the generated counts remain exact"
OUT="$(TMPDIR="${T}/no-such-tmpdir" bash "${SCRIPT}" "${R}" main --ticket S 2>/dev/null)"; rc=$?
assert_eq "${rc}" "0" "case17b the no-glob path does not need a temp file"

# A malformed `git diff --numstat -z` stream must die, never print a smaller size. A
# PATH shim answers the -z numstat call with a fixed stream and passes every other git
# call to the real binary; the first stream is valid, so a vacuous shim would show up.
REAL_GIT="$(command -v git)" || { echo "pr-size.test.sh: git not found" >&2; exit 2; }
SHIM_DIR="${T}/shim"; mkdir -p "${SHIM_DIR}"
cat > "${SHIM_DIR}/git" <<SHIM
#!/usr/bin/env bash
for a in "\$@"; do
  if [[ "\${a}" == "-z" ]]; then cat "${T}/numstat-stream"; exit "\${SHIM_RC:-0}"; fi
done
exec "${REAL_GIT}" "\$@"
SHIM
chmod +x "${SHIM_DIR}/git"
# shim_run <stream-printf-format> -- run pr-size.sh with the shimmed numstat stream.
shim_run() {
  printf -- "$1" > "${T}/numstat-stream"
  OUT="$(PATH="${SHIM_DIR}:${PATH}" bash "${SCRIPT}" "${R}" main --ticket S --generated-glob 'gen/' 2>"${T}/err")"; rc=$?
}
shim_run '3\t1\tsrc/a.txt\0' ; assert_eq "${rc}" "0" "case17c shim sanity: a plain record is accepted"
assert_eq "$(line_n "${OUT}" 1)" "files=1 lines=4 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=0 generated_lines=0 generated=within" "case17c shim sanity: the shimmed stream is what pr-size.sh measured"
shim_run '1\t1\t\0old.txt\0gen/new.txt\0' ; assert_eq "${rc}" "0" "case17c shim sanity: a complete rename record is accepted"
assert_eq "$(line_n "${OUT}" 1)" "files=0 lines=0 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=1 generated_lines=2 generated=within" "case17c shim sanity: the rename is classified by its destination"
shim_run '-\t-\tgen/img.bin\0' ; assert_eq "${rc}" "0" "case17c shim sanity: a binary record (- counts) is accepted"
assert_eq "$(line_n "${OUT}" 1)" "files=0 lines=0 size=S ticket=S mismatch=none original=unknown accepted=false generated_files=1 generated_lines=0 generated=within" "case17c shim sanity: the binary record counts one generated file, zero lines"
SHIM_RC=1 shim_run '3\t1\tsrc/a.txt\0'
assert_eq "${rc}" "2" "case17c failed git after a valid record exits 2"
assert_eq "${OUT}" "" "case17c partial counts withheld on late failure"
for malformed in \
  '1\t1\t\0old.txt\0' \
  '1\t1\t\0' \
  '1\t1\t\0old.txt' \
  'x\ty\tsrc/a.txt\0' \
  '1\t1\tsrc/a.txt' \
  'garbage\0' \
  '3\t1\tsrc/a.txt\0\0'; do
  shim_run "${malformed}"
  assert_eq "${rc}" "2" "case17c malformed numstat stream [${malformed}] exits 2"
  assert_eq "${OUT}" "" "case17c malformed numstat stream [${malformed}] prints nothing on stdout"
  assert_contains "$(<"${T}/err")" "malformed" "case17c malformed numstat stream [${malformed}] is reported as malformed"
done

echo "pr-size.test.sh: failures=${failures}"
[[ "${failures}" -eq 0 ]]
