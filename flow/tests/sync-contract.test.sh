#!/usr/bin/env bash
# Contract coverage for the /cenci:sync safety guards. The skill is prose, so
# pin the exact guard sentences at their edit sites (Step 1, Step 3, Step 5 of
# flow/skills/sync/SKILL.md) and the Codex procedure's matching summary in
# flow/skills/sync/codex.md:
#   1. branch deletion is restricted to branches marked `[gone]`;
#   2. worktree removal is guarded by "not the main worktree";
#   3. dirty-worktree and detached-HEAD rebase skip rules;
#   4. the AskUserQuestion stash/commit/abort prompt (SKILL.md only).
#
# Every assertion is scoped to its own `### Step N` section so a marker that
# also appears elsewhere (e.g. `[gone]` in Step 3) cannot pass vacuously, and
# every phrase is a single unwrapped source line (docs/shell-scripting-gotchas.md).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "sync-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "sync-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
SKILL="${FLOW_DIR}/skills/sync/SKILL.md"
CODEX="${FLOW_DIR}/skills/sync/codex.md"
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

assert_contains() {
  local content="$1" phrase="$2" label="$3"
  [[ -n "${phrase}" ]] || { fail "${label}: empty required phrase (test bug)"; return; }
  [[ "${content}" == *"${phrase}"* ]] || fail "${label}: required text missing: [${phrase}]"
}

# assert_before <content> <first> <second> <label> -- both present and the
# first occurrence of <first> precedes the first occurrence of <second>.
assert_before() {
  local content="$1" first="$2" second="$3" label="$4"
  [[ "${content}" == *"${first}"* ]] || { fail "${label}: missing [${first}]"; return; }
  [[ "${content}" == *"${second}"* ]] || { fail "${label}: missing [${second}]"; return; }
  local pre_first="${content%%"${first}"*}" pre_second="${content%%"${second}"*}"
  (( ${#pre_first} < ${#pre_second} )) || fail "${label}: [${first}] must precede [${second}]"
}

# section <file> <heading-prefix> -- print lines from the heading through the
# line before the next `### ` heading. Fails closed on an empty extraction.
section() {
  local file="$1" heading="$2" out
  out="$(awk -v h="${heading}" 'index($0, h) == 1 { on=1; print; next } on && /^### / { exit } on { print }' "${file}")" || return 1
  [[ -n "${out}" ]] || return 1
  printf '%s\n' "${out}"
}

for f in "${SKILL}" "${CODEX}"; do
  [[ -s "${f}" ]] || { echo "FAIL: missing or empty procedure: ${f}" >&2; exit 1; }
done

STEP1="$(section "${SKILL}" '### Step 1: Check for uncommitted work')" || fail "Step 1 section not found in SKILL.md"
STEP3="$(section "${SKILL}" '### Step 3: Rebase active worktrees')" || fail "Step 3 section not found in SKILL.md"
STEP4="$(section "${SKILL}" '### Step 4: List prunable worktrees')" || fail "Step 4 section not found in SKILL.md"
STEP5="$(section "${SKILL}" '### Step 5: Clean up gone branches')" || fail "Step 5 section not found in SKILL.md"
STEP6="$(section "${SKILL}" '### Step 6: Report')" || fail "Step 6 section not found in SKILL.md"
SKILL_TEXT="$(cat "${SKILL}")" || fail "SKILL.md unreadable"
# Every line inside a ``` fence, whatever its indentation or language tag.
FENCED="$(awk '/^[[:space:]]*```/ { on = !on; next } on { print }' "${SKILL}")" || fail "SKILL.md fences unreadable"
CODEX_TEXT="$(cat "${CODEX}")" || fail "codex.md unreadable"

# --- 1. Branch deletion only for [gone] branches -----------------------------
assert_contains "${STEP5:-}" 'List branches whose remote tracking branch has been deleted (marked `[gone]`):' "gone: Step 5 lists [gone] branches"
assert_contains "${STEP5:-}" 'git branch -v' "gone: Step 5 reads branch tracking state"
assert_before "${STEP5:-}" 'For each branch marked `[gone]`:' 'git branch -D "$branch"' "gone: branch -D only inside the [gone] loop"

# --- 2. Worktree removal guarded by "not the main worktree" ------------------
assert_contains "${STEP5:-}" '2. If a worktree exists and is **not** the main worktree, remove it:' "worktree: main-worktree guard"
assert_before "${STEP5:-}" 'is **not** the main worktree' 'git worktree remove <worktree-path>' "worktree: guard precedes remove"
assert_before "${STEP5:-}" 'git worktree list' 'git worktree remove <worktree-path>' "worktree: inventory captured before remove"

# --- 3. Dirty / detached-HEAD rebase skip rules ------------------------------
assert_contains "${STEP3:-}" 'For each non-main worktree (skip any marked `[gone]` in `git branch -v`):' "rebase: only non-main, non-gone worktrees"
assert_contains "${STEP3:-}" '1. **Check for detached HEAD** — skip if detached:' "rebase: detached-HEAD skip rule"
assert_contains "${STEP3:-}" 'git -C <worktree-path> symbolic-ref --short HEAD' "rebase: detached-HEAD check command"
assert_contains "${STEP3:-}" 'If this fails, the worktree is in detached HEAD state — skip it.' "rebase: detached-HEAD failure skips"
assert_contains "${STEP3:-}" '2. **Check for uncommitted changes** — skip if dirty:' "rebase: dirty skip rule"
assert_contains "${STEP3:-}" 'git -C <worktree-path> status --porcelain' "rebase: dirty check command"
assert_contains "${STEP3:-}" 'If output is non-empty, skip this worktree (uncommitted changes would conflict with rebase).' "rebase: non-empty status skips"
assert_before "${STEP3:-}" 'skip if detached' 'git -C <worktree-path> rebase main' "rebase: detached check precedes rebase"
assert_before "${STEP3:-}" 'skip if dirty' 'git -C <worktree-path> rebase main' "rebase: dirty check precedes rebase"
assert_contains "${STEP3:-}" 'git -C <worktree-path> rebase --abort' "rebase: conflicts abort"

# --- 4. AskUserQuestion stash prompt (SKILL.md only) -------------------------
assert_contains "${STEP1:-}" 'If the current branch has uncommitted changes, use `AskUserQuestion` to ask how to proceed, with options:' "stash: AskUserQuestion prompt"
assert_contains "${STEP1:-}" '- **Stash** — `git stash -u` the changes, then continue' "stash: stash option"
assert_contains "${STEP1:-}" '- **Abort** — stop the sync entirely, leaving the changes untouched' "stash: abort option"
assert_contains "${STEP1:-}" '- **Commit** — commit the changes on the current branch, then continue' "stash: commit option"

# --- Codex procedure: its own summary of the same guards ---------------------
assert_contains "${CODEX_TEXT:-}" 'rebase active feature worktrees without destructive' "codex: no destructive reset during rebase"
assert_contains "${CODEX_TEXT:-}" 'prune only merged branches' "codex: prune only merged branches"
assert_before "${CODEX_TEXT:-}" 'prune only merged branches' 'Never run `git worktree prune`, and never remove a worktree marked `prunable` or its branch.' "codex: never prune or remove a prunable worktree"

# --- 5. Prunable worktrees are never pruned or removed (#2089) ---------------
# git cannot tell a deleted worktree from one created in the other environment.
assert_contains "${FENCED:-}" 'git worktree remove' "prune: fenced blocks were extracted"
[[ "${FENCED:-}" != *'git worktree prune'* ]] || fail "prune: SKILL.md has a fenced git worktree prune command"
[[ "${SKILL_TEXT:-}" != *'Bash(git worktree prune'* ]] || fail "prune: SKILL.md still grants git worktree prune"

assert_before "${STEP3:-}" 'git worktree list' 'Skip a worktree that this output marks `prunable`' "rebase: list precedes the prunable skip"
assert_before "${STEP3:-}" 'Skip a worktree that this output marks `prunable`' '1. **Check for detached HEAD**' "rebase: prunable skip precedes the detached-HEAD check"
assert_contains "${STEP3:-}" 'record it as skipped because it is prunable, not as a detached HEAD.' "rebase: prunable skip reason"

assert_contains "${STEP4:-}" 'worktrees that `git worktree list` marks `prunable`' "list: names the prunable worktrees"
assert_contains "${STEP4:-}" 'They stay registered, because git cannot tell a deleted worktree from one created in the other environment (host or sandbox).' "list: stays registered, with the reason"

assert_before "${STEP5:-}" 'A `[gone]` branch whose worktree is marked `prunable` keeps both its worktree entry and its branch.' 'git worktree remove <worktree-path>' "gone: prunable rule precedes remove"
assert_contains "${STEP5:-}" 'This rule wins over the removal steps below.' "gone: prunable rule precedence"

assert_contains "${STEP6:-}" 'Prunable worktrees left registered (list paths)' "report: prunable worktrees by path"

if (( failures > 0 )); then
  echo "sync contract: ${failures} failure(s)" >&2
  exit 1
fi
echo 'sync safety-guard contracts passed'
