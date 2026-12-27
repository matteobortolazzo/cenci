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

# Supplied repository (#2125): the launch's repository is used for every gh call, and
# `origin` is only compared with it, to stop.
RULE="$(awk 'index($0, "**Repository.**") == 1 {on=1} on && /^$/ {exit} on {print}' "$SKILL" | tr '\n' ' ' | tr -s ' ')"
rule_need() {
  [[ "$RULE" == *"$1"* ]] || { echo "missing in merge-repair SKILL.md Repository rule: [$1]" >&2; exit 1; }
}
rule_need 'run `printenv CENCI_RUN_REPO` as its own shell call'
rule_need 'the repository the launch supplies'
rule_need 'a set, non-empty value that fails this check stops the run with no write'
rule_need 'pass `--repo <owner>/<repo>` on each one'
rule_need 'never choose the repository from `origin`'
rule_need '`origin` is read only to compare, ignoring letter case'
rule_need 'an `origin` that names another repository, cannot be read, or has any other shape stops the run before any write'
rule_need 'with a supplied value also run `git remote get-url --push --all origin` and parse every line it prints the same way'
rule_need 'any push URL that names another repository or has any other shape stops the run before any write too, as does a failed or empty read'
rule_need 'advise the user to update `origin`'
rule_need "a renamed repository's old name stops this way too"
rule_need 'unset only when that call exits 1 and prints nothing, and empty only when it exits 0 and prints an empty line'
rule_need 'stops the run with no write and is never read as unset'
rule_need 'a URL containing `?`, `#`, `\`, whitespace or a control character'
rule_need 'in the https form only, first drop any userinfo from the host segment'
# Both branch names are checked before either reaches a command.
need 'Both branch names must match `^[A-Za-z0-9._/-]+$`'
need 'A name that starts with `-` is rejected like a pattern failure.'
need 'git check-ref-format refs/heads/<branch>'
rule_need 'then strip one trailing `/`; in every form then strip one trailing `.git`'
rule_need 'the host is exactly `github.com`, so a URL with a port stops'
rule_need "this rule adds no check and no stop: the repository is resolved as this procedure's own 'Without a supplied repository' line says"
# Without a supplied repository `gh` resolves it from the checkout, as before the rule.
WITHOUT="$(awk 'index($0, "**Without a supplied repository.**") == 1 {on=1} on && /^$/ {exit} on {print}' "$SKILL" | tr '\n' ' ' | tr -s ' ')"
for phrase in 'Omit `--repo <owner>/<repo>` from every `gh` command below' 'write each `gh api` path as `repos/{owner}/{repo}/`'; do
  [[ "$WITHOUT" == *"$phrase"* ]] || { echo "missing in merge-repair SKILL.md Without a supplied repository: [$phrase]" >&2; exit 1; }
done
before '**Repository.**' 'gh pr view <pr>'
before '**Repository.**' 'Find the PR branch'
need 'gh pr view <pr> --repo <owner>/<repo> --json'
if grep -qE 'gh pr view <pr> --json' "$SKILL"; then
  echo 'merge-repair SKILL.md: gh pr view without the supplied repository' >&2
  exit 1
fi
echo 'merge-repair workflow contracts passed'
