---
name: sync
description: "Sync main, rebase active worktrees, and clean up merged branches safely."
compatibility: Requires Claude Code skill arguments and model-selection extensions.
argument-hint: [additional context]
user-invocable: true
disable-model-invocation: true
model: haiku
allowed-tools: Read, AskUserQuestion, Bash(git status:*), Bash(git stash:*), Bash(git add:*), Bash(mktemp -d "${TMPDIR:-/tmp}/cenci-commit.XXXXXXXX"), Bash(git commit:*), Bash(git fetch:*), Bash(git checkout:*), Bash(git pull --ff-only:*), Bash(git branch -v:*), Bash(git branch -D:*), Bash(git worktree list:*), Bash(cenci worktrees prune --keep-other-environment), Bash(git -C:*)
---

> **Client dispatch**: In Codex, read `codex-runtime` and `sync/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

> **Interaction rule**: Every question, confirmation, or approval directed at the user — anywhere in this skill, including error recovery — MUST be asked with the `AskUserQuestion` tool. Never ask in plain text. If an instruction says "ask the user" or "confirm", that means `AskUserQuestion`.

## Task

Sync the local repository: pull latest main, prune stale remote references, reclaim finished and stale worktrees, rebase the remaining worktrees onto updated main, and clean up local branches left over from merged PRs.

> **Note**: The cenci-watch daemon also reclaims finished and stale worktrees automatically (`-worktree-cleanup-interval`, default 10m). This skill runs that reclaim on demand through `cenci worktrees prune --keep-other-environment`, which, unlike the daemon, keeps the worktrees of the other environment (host or sandbox). It remains the manual fallback for repos where that pass is disabled or not running.

**What the reclaim removes.** Every finished or stale local worktree, not only those on `[gone]` branches. It does so even when `worktreeCleanup.enabled` is `false`: that key only switches off the daemon's pass, and `cenci worktrees prune --keep-other-environment` prints a note and carries on.
- A stale worktree (idle past `staleAfter`, nothing unsaved) is removed with its branch kept.
- A finished worktree (issue closed, or PR merged or closed) is removed after one hour without activity, when its tree is clean and its HEAD is pushed or, for a merged PR, covered by the PR's merged head. Its local branch is then deleted, `[gone]` or not, if the tip has not moved.

**What is lost, and what protects work.** Git-ignored files, such as local settings and build output, are deleted with the worktree and never count as activity. A worktree with modified, untracked or unpushed work, or a locked one, is kept. A person counts as using a worktree only through a tmux pane inside it (ticket windows, Herdr runs and babysit supervisors also hold it). Work in an editor or a shell outside tmux is protected only by the clean-tree check and the idle time: one hour for a finished worktree, `staleAfter` for a stale one.

### Parse `$ARGUMENTS`

All of `$ARGUMENTS` is optional **user context** (additional instructions or focus areas).
If empty, proceed normally with full sync.

## Process

If user context was provided, use it to steer the sync (e.g., skip certain steps, focus on specific cleanup).

### Step 1: Check for uncommitted work

```bash
git status --short
```

If the current branch has uncommitted changes, use `AskUserQuestion` to ask how to proceed, with options:
- **Stash** — `git stash -u` the changes, then continue
- **Commit** — commit the changes on the current branch, then continue
  (use `shell-rules` → **Commit messages** and `git -C "<worktree-path>" commit -F "<message-file>"`)
- **Abort** — stop the sync entirely, leaving the changes untouched

### Step 2: Update main

Fetch all remotes and prune deleted remote branches, as its own Bash call:
```bash
git fetch --all --prune
```

Switch to `main` as its own standalone call:
```bash
git checkout main
```
If that call fails (no `main` branch in this repo), switch to `master` instead, as a
second standalone call — never compound the two with `||` (shell-rules: every segment
of a compound is evaluated independently by the approval system):
```bash
git checkout master
```

Fast-forward to latest, as its own Bash call:
```bash
git pull --ff-only
```

If `pull --ff-only` fails (local main has diverged), **stop and warn the user** — do not force-reset.

### Step 2b: Reclaim finished worktrees

This step runs before the rebase, because a rebase would make a removable worktree look unpublished and be kept.

Let cenci remove the finished and stale worktrees, as its own Bash call:
```bash
cenci worktrees prune --keep-other-environment
```

This command is the only way this skill removes a worktree. It applies the in-use, babysit and unsaved-work guards.
The flag keeps every worktree registered in the other environment (host or sandbox), even a finished one, and cenci reports it in a `kept` line.
An entry whose directory is missing stays registered, and cenci reports it in a `kept` line. The directory may exist on the other side of a sandbox mount and be in use.
The keep rule for `prunable` and other-environment worktrees wins over this reclaim and over gone-branch cleanup.
A worktree it keeps stays, with its branch, even when the user context asks for more cleanup.
If `cenci` is missing or the command fails, leave every worktree and its branch in place and report why. Then continue with Step 3.
An older `cenci` rejects the flag and removes nothing: that is a failure too, so never retry without the flag.
When it keeps worktrees because a status is unknown (as inside a sandbox), report that and do not work around it.

### Step 3: Rebase active worktrees

First list the registered worktrees, as its own Bash call, and keep the output in context:
```bash
git worktree list
```

For each non-main worktree (skip any marked `[gone]` in `git branch -v`):

Skip a worktree that this output marks `prunable` before running any check below:
record it as skipped because it is prunable, not as a detached HEAD.

1. **Check for detached HEAD** — skip if detached:
   ```bash
   git -C <worktree-path> symbolic-ref --short HEAD
   ```
   If this fails, the worktree is in detached HEAD state — skip it.

2. **Check for uncommitted changes** — skip if dirty:
   ```bash
   git -C <worktree-path> status --porcelain
   ```
   If output is non-empty, skip this worktree (uncommitted changes would conflict with rebase).

3. **Rebase onto main**:
   ```bash
   git -C <worktree-path> rebase main
   ```

4. **If rebase fails** (conflicts): abort and note the failure, then continue to the next worktree:
   ```bash
   git -C <worktree-path> rebase --abort
   ```

Track results for the report: which worktrees were rebased, skipped (dirty/detached/prunable), or had conflicts.

### Step 4: List prunable worktrees

Note the paths of the worktrees that `git worktree list` marks `prunable`, using the output from Step 3 (run that command now if Step 3 was skipped).

They stay registered, because git cannot tell a deleted worktree from one created in the other environment (host or sandbox).
Never prune them, and never remove them or their branches.

### Step 5: Clean up gone branches

List branches whose remote tracking branch has been deleted (marked `[gone]`):

```bash
git branch -v
```

Run `git worktree list` once as its own Bash call and keep its output in context:

```bash
git worktree list
```

A `[gone]` branch whose worktree is marked `prunable` keeps both its worktree entry and its branch.
Skip the removal and the branch deletion for it. This rule wins over the removal steps below.

For each branch marked `[gone]`:
1. Match the branch name against that captured output in reasoning (no further shell
   call needed — this is a text comparison over output already in context, not a new
   command).
   A worktree entry marked `prunable`, or whose directory is missing, still counts as a worktree on that branch.
2. Delete the local branch only when `git worktree list` shows no worktree on it:
   ```bash
   git branch -D "$branch"
   ```
   A `git branch -D` refusal is final: keep the branch and report it.
3. Otherwise keep the branch and its worktree and report both, even when the user context asks for more cleanup.

### Step 6: Report

Summarize what was done:
- Current main commit (short hash + subject)
- Reclaim results: every `removed` and `kept` line `cenci worktrees prune --keep-other-environment` printed, plus any `note:` or error line, or why it did not run
- Rebase results: which worktrees were rebased successfully, which were skipped (dirty/detached/prunable), which had conflicts
- Number of branches cleaned up (list them)
- Each `[gone]` branch kept because a worktree is still on it, with that worktree's path
- Prunable worktrees left registered (list paths). A person can run `git worktree prune` after checking that none of them belongs to the other environment
- Any remaining worktrees (`git worktree list`)

If nothing needed cleaning or rebasing, say so.
