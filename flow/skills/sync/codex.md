# Codex sync procedure

Read `project-core`, `codex-runtime`, `shell-rules`, and `worktrees`.

Before any mutation, run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path. Only after `CANARY_STATUS=active` continue:

Checkpoint the worktree inventory, fetch in the root agent, rebase active feature worktrees without destructive
reset, prune only merged branches, and stop for conflicts with one blocking question.

Never run `git worktree prune`, and never remove a worktree marked `prunable` or its branch.
`git worktree list` marks them, and git cannot tell a deleted worktree from one created in the other
environment (host or sandbox). Skip them when rebasing, leave them registered and report their paths.
This rule wins over merged-branch cleanup.

The cenci-watch daemon also reclaims finished and stale worktrees automatically
(`-worktree-cleanup-interval`, default 10m), so this procedure is the manual fallback for
repos where that pass is disabled or not running.
