# Codex sync procedure

Read `project-core`, `codex-runtime`, `shell-rules`, and `worktrees`.

Before any mutation, run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path. Only after `CANARY_STATUS=active` continue:

Checkpoint the worktree inventory and fetch in the root agent. Then, in this order:

1. Run `cenci worktrees prune --keep-other-environment`, the only way this procedure removes a worktree.
2. Then rebase active feature worktrees without destructive reset, and stop for conflicts with one blocking question.
3. Last, prune only merged branches.
   Delete a gone branch only when `git worktree list` shows no worktree on it; otherwise keep and report both.
   A worktree entry marked `prunable`, or whose directory is missing, still counts as a worktree on that branch.
   A `git branch -D` refusal is final: keep the branch and report it.

`cenci worktrees prune --keep-other-environment` applies the in-use, babysit and unsaved-work guards.
A worktree it keeps stays, with its branch, even when the request asks for more cleanup.
The flag keeps every worktree registered in the other environment (host or sandbox), even a finished one, and cenci reports it in a `kept` line.
An entry whose directory is missing stays registered, and cenci reports it in a `kept` line. The directory may exist on the other side of a sandbox mount and be in use.
The keep rule for `prunable` and other-environment worktrees wins over this reclaim and over gone-branch cleanup.
If `cenci` is missing or the command fails, leave every worktree and its branch in place and report why.
An older `cenci` rejects the flag and removes nothing: that is a failure too, so never retry without the flag.
When it keeps worktrees because a status is unknown (as inside a sandbox), report that and do not work around it.
Report every `removed` and `kept` line that `cenci worktrees prune --keep-other-environment` printed.

Never run `git worktree prune`, and never remove a worktree marked `prunable` or its branch.
`git worktree list` marks them, and git cannot tell a deleted worktree from one created in the other
environment (host or sandbox). Skip them when rebasing, leave them registered and report their paths.
This rule wins over merged-branch cleanup.

The cenci-watch daemon also reclaims finished and stale worktrees automatically
(`-worktree-cleanup-interval`, default 10m), those of the other environment included, so this procedure is the manual fallback for
repos where that pass is disabled or not running. A stale worktree (idle past `staleAfter`,
nothing unsaved) is removed with its branch kept, and a finished worktree with activity in
the last hour is kept.
