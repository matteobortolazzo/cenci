#!/usr/bin/env bash
# The workflow is prose; pin its execution boundaries and shared rebase helper.
set -euo pipefail
TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
FLOW_DIR="$(cd "$TEST_DIR/.." && pwd)" || exit 2
for PROCEDURE in skills/implement/codex.md skills/implement/phases/phase-9-pr.md skills/merge-repair/SKILL.md; do
  FILE="$FLOW_DIR/$PROCEDURE"
  [[ -s "$FILE" ]] || { echo "missing procedure: $PROCEDURE" >&2; exit 1; }
  grep -qF '/hooks/scripts/rebase-remote-base.sh"' "$FILE"
  grep -qF 'REBASE_STATUS=ready' "$FILE"
  grep -qF -- '--force-with-lease=refs/heads/' "$FILE"
done
SKILL="$FLOW_DIR/skills/merge-repair/SKILL.md"
grep -qxF 'model: opus' "$SKILL"
grep -qF -- '--force-with-lease=refs/heads/<head-branch>:<expected-head-sha>' "$SKILL"
grep -qF 'to `<abs-worktree-path>`:' "$SKILL"
grep -qF '/hooks/scripts/run-gate.sh" "<slug>"' "$SKILL"
grep -qF '.plans/.merge-repair-<pr>.json' "$SKILL"
grep -qF 'recovery record before rebasing' "$SKILL"
grep -qF 'phase: prepared' "$SKILL"
grep -qF 'phase: verified' "$SKILL"
grep -qF 'Never use bare force' "$SKILL"

need() { grep -qF -- "$1" "$SKILL" || { echo "missing in merge-repair SKILL.md: [$1]" >&2; exit 1; }; }
# before <first> <second>: both present, first occurrence of <first> earlier.
before() {
  local text pre1 pre2
  text="$(cat "$SKILL")" || { echo "unreadable: $SKILL" >&2; exit 1; }
  need "$1"; need "$2"
  pre1="${text%%"$1"*}"; pre2="${text%%"$2"*}"
  (( ${#pre1} < ${#pre2} )) || { echo "order violated: [$1] must precede [$2]" >&2; exit 1; }
}

# Rebased phase is recorded after the rebase completes.
need '(`phase: rebased`)'
before 'phase: prepared' '(`phase: rebased`)'
before '(`phase: rebased`)' 'phase: verified'

# Open, same-repository PR required; fork PRs stop. The live read must fetch
# the field the same-repository check consumes.
need 'state,headRefName,headRefOid,baseRefName,isCrossRepository,headRepositoryOwner'
need 'Require an OPEN, same-repository PR and validate both branch names with'
need 'A failed read, missing SHA/base, fork PR, or unexpected state stops with'

# Live PR re-read happens before the push and pins the original lease SHA.
need 'then re-read the live PR before pushing: require OPEN, the same base/head branch,'
need 'and the original expected head SHA. If another writer changed the PR, stop.'
before 're-read the live PR before pushing' 'push --force-with-lease=refs/heads/<head-branch>:<expected-head-sha>'

# Recovery record is removed only after the pushed head SHA is verified.
need "require its head SHA to equal local HEAD, then remove only this PR's verified"
before 'Re-read the PR after success,' "require its head SHA to equal local HEAD, then remove only this PR's verified"
before 'push --force-with-lease=refs/heads/<head-branch>:<expected-head-sha>' "then remove only this PR's verified"

# Re-entry: only a verified record proves a prior push landed.
need 'resumes at step 3; it is never evidence of a completed push.'
need 'and retains the original lease. Only a `verified` record whose local head'
need 'now equals the fetched/live head proves the prior push landed: fetch the'
echo 'merge-repair workflow contracts passed'
