# Installed Claude Code pilot

The rollout is awaiting an installed run. This development workspace has no Claude Code executable, host tmux server or container runtime. The live write and merge scenarios also require a disposable GitHub repository selected by its owner.

| Scenario | Outcome |
|---|---|
| Refine a ticket, plan unattended, create its worktree, observe red and green tests, review, open exactly one PR and arm babysit in PR-only mode | not run (host runtime unavailable) |
| Merge an eligible PR with an explicit grant on every closing issue and passing checks | not run (installed host and disposable target required) |
| Hold for human plan approval, then release the approved bytes | not run (host runtime unavailable) |
| Hold after an ordinary PR overrule, then resolve it | not run (host runtime unavailable) |
| Observe implementation and repair competing at capacity one, interrupt a worker, recover with one PR | not run (host runtime unavailable) |
| Fast-forward the base, unblock a dependent, update a behind branch and observe fresh checks | not run (installed host and disposable target required) |
| Set up a second clean host profile and repeat with identical choices | not run (installed host unavailable) |

For each installed run record the candidate commit, binary and plugin versions, selected mode and observed capacity. Capture ticket and PR numbers, head SHA, arming output and every check bucket. For an eligible merge include the merging tick and each closing issue's grant. For holds and recovery include the actual hold and release lines. A failed run records the failing stage. Keep credentials and machine paths out of this record.

Codex is tracked by [#1196](https://github.com/matteobortolazzo/cenci/issues/1196).
