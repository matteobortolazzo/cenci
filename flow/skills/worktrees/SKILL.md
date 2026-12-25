---
name: worktrees
description: Git worktree patterns for isolated parallel development. Use when creating feature branches, managing git worktrees, isolating feature work, parallel development, setting up a worktree, listing worktrees, worktree naming conventions, or cleaning up worktrees.
user-invocable: false
---

## Structure
```
project-root/          # Main worktree — stays on main, read-only for implementation
├── .worktrees/        # All feature worktrees (gitignored)
│   ├── 12345-feature-a/
│   └── 12346-feature-b/
```

## Rules
- **Never modify code in main worktree** — use it for reading/searching/comparing
- **One worktree per feature** (enables isolated or parallel agent sessions)
- **Naming**: `.worktrees/<ticket-id>-<short-description>`

## Commands
```bash
# Create worktree for a feature — use git -C from the repo root, no cd compound
git -C <repo-root> worktree add .worktrees/<id>-<desc> -b feature/<id>-<desc> main

# List worktrees
git -C <repo-root> worktree list
```

To inspect the new worktree, use the client's working-directory option or separate
`git -C`/inspection calls. Never combine `cd <repo>` with a redirection or write in
one shell call; see `shell-rules` for client-specific approval behavior.

## Worktrees created in the other environment

A worktree registered on the host may not work in the sandbox, and the reverse:
git fails inside it, or `git worktree list` shows a path that does not exist
here. Such a worktree is never repaired, pruned, removed or reached through git
overrides (`GIT_DIR`, `GIT_WORK_TREE`, `--git-dir`, `--work-tree`,
`core.worktree`). An override can leave `core.worktree` in the shared config and
break the other side's checkout.

Instead, create a differently named worktree on a new local branch started from
the same branch, and push to the original name:

```bash
git -C <repo-root> worktree add .worktrees/<id>-<desc>-2 -b <branch>-2 <branch>
git -C <repo-root>/.worktrees/<id>-<desc>-2 push origin HEAD:refs/heads/<branch>
```

Report any uncommitted changes in the other environment's worktree and never
copy them. A workflow's own stop rule for an existing worktree takes precedence
over creating the replacement; it does not permit the actions refused above.

## .gitignore
Ensure `.worktrees/` is in `.gitignore`.

`/cenci:implement` can bootstrap a new worktree with gitignored files and a setup command through `worktreeBootstrap` in `.cenci/config.json` (see `configure/references/config-schema.md`).
