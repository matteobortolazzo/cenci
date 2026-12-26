#!/usr/bin/env bash
# Contract coverage for the /cenci:sync safety guards. The skill is prose, so
# pin the exact guard sentences at their edit sites (Steps 1 and 2b to 6 of
# flow/skills/sync/SKILL.md) and the Codex procedure's matching summary in
# flow/skills/sync/codex.md:
#   1. branch deletion is restricted to branches marked `[gone]` that no
#      worktree is on;
#   2. worktrees are removed only through
#      `cenci worktrees prune --keep-other-environment`, never by the procedure
#      itself, and before the rebase;
#   3. dirty-worktree and detached-HEAD rebase skip rules;
#   4. the AskUserQuestion stash/commit/abort prompt (SKILL.md only);
#   5. prunable worktrees are never pruned or removed, and keep their branch.
#
# Every assertion is scoped to its own `### Step N` section so a marker that
# also appears elsewhere (e.g. `[gone]` in Step 3) cannot pass vacuously, and
# every phrase is a single unwrapped source line (docs/shell-scripting-gotchas.md).
# The whole-file checks are absences (no direct worktree removal, no fenced or
# granted git prune) and the order of the steps.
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

# assert_not_contains <content> <phrase> <label> -- empty content fails, so an
# unreadable procedure can never satisfy an absence claim.
assert_not_contains() {
  local content="$1" phrase="$2" label="$3"
  [[ -n "${content}" ]] || { fail "${label}: empty content (nothing was checked)"; return; }
  [[ -n "${phrase}" ]] || { fail "${label}: empty forbidden phrase (test bug)"; return; }
  [[ "${content}" != *"${phrase}"* ]] || fail "${label}: forbidden text present: [${phrase}]"
}

# assert_bash_line <content> <command> <label> -- <command> is a whole line of
# a fenced bash block, so the step runs it rather than only mentioning it.
assert_bash_line() {
  local content="$1" command="$2" label="$3"
  awk -v want="${command}" '
    /^[[:space:]]*```bash[[:space:]]*$/ { f=1; next }
    /^[[:space:]]*```[[:space:]]*$/ { f=0; next }
    f { line=$0; sub(/^[[:space:]]+/, "", line); sub(/[[:space:]]+$/, "", line); if (line == want) found=1 }
    END { exit found ? 0 : 1 }
  ' <<<"${content}" || fail "${label}: no fenced bash line runs [${command}]"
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
STEP2B="$(section "${SKILL}" '### Step 2b: Reclaim finished worktrees')" || fail "Step 2b section not found in SKILL.md"
STEP3="$(section "${SKILL}" '### Step 3: Rebase active worktrees')" || fail "Step 3 section not found in SKILL.md"
STEP4="$(section "${SKILL}" '### Step 4: List prunable worktrees')" || fail "Step 4 section not found in SKILL.md"
STEP5="$(section "${SKILL}" '### Step 5: Clean up gone branches')" || fail "Step 5 section not found in SKILL.md"
STEP6="$(section "${SKILL}" '### Step 6: Report')" || fail "Step 6 section not found in SKILL.md"
SKILL_TEXT="$(cat "${SKILL}")" || fail "SKILL.md unreadable"
CODEX_TEXT="$(cat "${CODEX}")" || fail "codex.md unreadable"

# fenced <file> -- every line inside a ``` or ~~~ fence, whatever its indentation
# or language tag, with backslash continuations joined.
fenced() {
  awk '/^[[:space:]]*(```|~~~)/ { on = !on; next }
       !on { next }
       /\\$/ { held = held substr($0, 1, length($0) - 1); next }
       { print held $0; held = "" }' "$1"
}

# A fenced "git ... worktree prune", whatever options sit between the words.
PRUNE_COMMAND='(^|[^[:alnum:]_.-])git([[:space:]].*)?[[:space:]]worktree[[:space:]]+prune([^[:alnum:]_-]|$)'

assert_no_prune_command() {
  local file="$1" label="$2" lines
  lines="$(fenced "${file}")" || { fail "${label}: fences unreadable"; return; }
  grep -qE -- "${PRUNE_COMMAND}" <<<"${lines}"
  [[ $? -eq 1 ]] || fail "${label}: has a fenced git worktree prune command"
}

# A grant is a glob over the command line, ":*" being a trailing wildcard. It
# covers a prune if it matches one as written, or once its git options are dropped.
assert_no_prune_grant() {
  local file="$1" label="$2" grants grant inner bare command
  grants="$(grep -oE 'Bash\([^)]*\)' "${file}")"
  [[ $? -le 1 ]] || { fail "${label}: grants unreadable"; return; }
  while IFS= read -r grant; do
    # The rebase step needs this grant. It also covers "git -C <dir> worktree
    # prune", which only the prose rule and the fenced-command check hold back.
    [[ -n "${grant}" && "${grant}" != 'Bash(git -C:*)' ]] || continue
    inner="${grant#Bash(}"
    inner="${inner%)}"
    inner="${inner/%:\*/*}"
    bare="$(sed -E 's/[[:space:]]+(-[Cc][[:space:]]+[^[:space:]*]+|--[a-z-]+=[^[:space:]*]+)//g' <<<"${inner}")" || bare='*'
    for command in 'git worktree prune' 'git -C x worktree prune' 'git --git-dir=y worktree prune' 'git -c k=v worktree prune'; do
      # Unquoted right-hand sides: the grant is the pattern.
      if [[ "${inner}" == *'worktree prune'* || "${command}" == ${inner} || "${command}" == ${bare} ]]; then
        fail "${label}: ${grant} covers git worktree prune"
        break
      fi
    done
  done <<<"${grants}"
}

# --- 1. Branch deletion only for [gone] branches no worktree is on -----------
assert_contains "${STEP5:-}" 'List branches whose remote tracking branch has been deleted (marked `[gone]`):' "gone: Step 5 lists [gone] branches"
assert_contains "${STEP5:-}" 'git branch -v' "gone: Step 5 reads branch tracking state"
assert_before "${STEP5:-}" 'For each branch marked `[gone]`:' 'git branch -D "$branch"' "gone: branch -D only inside the [gone] loop"
assert_contains "${STEP5:-}" '2. Delete the local branch only when `git worktree list` shows no worktree on it:' "gone: deletion gated on no worktree"
assert_contains "${STEP5:-}" '3. Otherwise keep the branch and its worktree and report both, even when the user context asks for more cleanup.' "gone: a branch in a worktree is kept and reported"
assert_before "${STEP5:-}" 'shows no worktree on it' 'git branch -D "$branch"' "gone: gate precedes branch -D"
assert_before "${STEP5:-}" 'git worktree list' 'git branch -D "$branch"' "gone: inventory captured before branch -D"
assert_contains "${STEP5:-}" 'A worktree entry marked `prunable`, or whose directory is missing, still counts as a worktree on that branch.' "gone: a prunable or missing entry still holds its branch"
assert_contains "${STEP5:-}" 'A `git branch -D` refusal is final: keep the branch and report it.' "gone: a branch -D refusal is final"

# --- 2. Worktrees are removed only through cenci, keeping the other side's ---
assert_bash_line "${STEP2B:-}" 'cenci worktrees prune --keep-other-environment' "reclaim: Step 2b delegates removal to cenci"
assert_contains "${STEP2B:-}" 'This command is the only way this skill removes a worktree.' "reclaim: no other removal path"
assert_contains "${STEP2B:-}" 'A worktree it keeps stays, with its branch, even when the user context asks for more cleanup.' "reclaim: a keep is final"
assert_contains "${STEP2B:-}" 'If `cenci` is missing or the command fails, leave every worktree and its branch in place and report why.' "reclaim: missing or failing cenci removes nothing"
assert_contains "${STEP2B:-}" 'When it keeps worktrees because a status is unknown (as inside a sandbox), report that and do not work around it.' "reclaim: unknown status is reported"
assert_before "${SKILL_TEXT:-}" '### Step 2b: Reclaim finished worktrees' '### Step 3: Rebase active worktrees' "reclaim: reclaim step precedes rebase step"
assert_before "${SKILL_TEXT:-}" 'cenci worktrees prune --keep-other-environment' 'git -C <worktree-path> rebase main' "reclaim: prune precedes rebase"
assert_contains "${STEP6:-}" '- Reclaim results: every `removed` and `kept` line `cenci worktrees prune --keep-other-environment` printed, plus any `note:` or error line, or why it did not run' "reclaim: report carries prune output"
# A plain prune removes a finished worktree of the other environment, so neither
# procedure may name the command without the flag.
FLAGGED_PRUNE='cenci worktrees prune --keep-other-environment'
assert_not_contains "${SKILL_TEXT//"${FLAGGED_PRUNE}"/}" 'cenci worktrees prune' "reclaim: SKILL.md always passes the keep flag"
assert_not_contains "${CODEX_TEXT//"${FLAGGED_PRUNE}"/}" 'cenci worktrees prune' "reclaim: codex.md always passes the keep flag"
assert_contains "${STEP2B:-}" 'An older `cenci` rejects the flag and removes nothing: that is a failure too, so never retry without the flag.' "reclaim: an older cenci fails closed"
assert_contains "${STEP2B:-}" 'The keep rule for `prunable` and other-environment worktrees wins over this reclaim and over gone-branch cleanup.' "reclaim: keep rule precedence"
# Absent even as a prohibition, so no spelling of it (`git -C <path> ...`
# included) can be copied out of either procedure.
assert_not_contains "${SKILL_TEXT:-}" 'worktree remove' "reclaim: SKILL.md never removes a worktree itself"
assert_not_contains "${CODEX_TEXT:-}" 'worktree remove' "reclaim: codex.md never removes a worktree itself"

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
assert_contains "$(fenced "${SKILL}")" 'cenci worktrees prune' "prune: fenced blocks were extracted"
assert_no_prune_command "${SKILL}" "prune: SKILL.md"
assert_no_prune_command "${CODEX}" "prune: codex.md"
assert_no_prune_grant "${SKILL}" "prune: SKILL.md"
assert_no_prune_grant "${CODEX}" "prune: codex.md"

assert_before "${STEP3:-}" 'git worktree list' 'Skip a worktree that this output marks `prunable`' "rebase: list precedes the prunable skip"
assert_before "${STEP3:-}" 'Skip a worktree that this output marks `prunable`' '1. **Check for detached HEAD**' "rebase: prunable skip precedes the detached-HEAD check"
assert_contains "${STEP3:-}" 'record it as skipped because it is prunable, not as a detached HEAD.' "rebase: prunable skip reason"

assert_contains "${STEP4:-}" 'worktrees that `git worktree list` marks `prunable`' "list: names the prunable worktrees"
assert_contains "${STEP4:-}" 'They stay registered, because git cannot tell a deleted worktree from one created in the other environment (host or sandbox).' "list: stays registered, with the reason"

assert_before "${STEP5:-}" 'A `[gone]` branch whose worktree is marked `prunable` keeps both its worktree entry and its branch.' 'git branch -D "$branch"' "gone: prunable rule precedes remove"
assert_contains "${STEP5:-}" 'This rule wins over the removal steps below.' "gone: prunable rule precedence"

assert_contains "${STEP6:-}" 'Prunable worktrees left registered (list paths)' "report: prunable worktrees by path"

# --- 6. Codex procedure: reclaim, order and branch rules (#2103) -------------
assert_contains "${CODEX_TEXT:-}" 'Run `cenci worktrees prune --keep-other-environment`, the only way this procedure removes a worktree.' "codex: delegates removal to cenci"
assert_contains "${CODEX_TEXT:-}" 'A worktree entry marked `prunable`, or whose directory is missing, still counts as a worktree on that branch.' "codex: a prunable or missing entry still holds its branch"
assert_contains "${CODEX_TEXT:-}" 'A `git branch -D` refusal is final: keep the branch and report it.' "codex: a branch -D refusal is final"
assert_contains "${CODEX_TEXT:-}" 'A worktree it keeps stays, with its branch, even when the request asks for more cleanup.' "codex: a keep is final"
assert_contains "${CODEX_TEXT:-}" 'If `cenci` is missing or the command fails, leave every worktree and its branch in place and report why.' "codex: missing or failing cenci removes nothing"
assert_contains "${CODEX_TEXT:-}" 'An older `cenci` rejects the flag and removes nothing: that is a failure too, so never retry without the flag.' "codex: an older cenci fails closed"
assert_contains "${CODEX_TEXT:-}" 'The keep rule for `prunable` and other-environment worktrees wins over this reclaim and over gone-branch cleanup.' "codex: keep rule precedence"
assert_contains "${CODEX_TEXT:-}" 'When it keeps worktrees because a status is unknown (as inside a sandbox), report that and do not work around it.' "codex: unknown status is reported"
assert_contains "${CODEX_TEXT:-}" 'Delete a gone branch only when `git worktree list` shows no worktree on it; otherwise keep and report both.' "codex: deletion gated on no worktree"
assert_contains "${CODEX_TEXT:-}" 'Report every `removed` and `kept` line that `cenci worktrees prune --keep-other-environment` printed.' "codex: report carries prune output"
assert_before "${CODEX_TEXT:-}" 'cenci worktrees prune --keep-other-environment' 'rebase active feature worktrees without destructive' "codex: prune precedes rebase"
assert_before "${CODEX_TEXT:-}" 'rebase active feature worktrees without destructive' 'prune only merged branches' "codex: rebase precedes branch deletion"

if (( failures > 0 )); then
  echo "sync contract: ${failures} failure(s)" >&2
  exit 1
fi
echo 'sync safety-guard contracts passed'
