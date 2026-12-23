# Installed Claude Code pilot

The rollout is awaiting an installed run. The implementation shipped in [#1614](https://github.com/matteobortolazzo/cenci/pull/1614) with follow-ups #1615, #1623 and #1633, but the owner-run pilot on the host has not happened yet. The development sandbox has no Claude Code executable, host tmux server or container runtime, and `cenci autonomy setup` refuses to run inside it. The live write and merge scenarios also require a disposable GitHub repository selected by its owner. Every row below stays `not run` until the owner records an installed run; no fixture or source-test result is substituted.

| Scenario | Outcome |
|---|---|
| Refine a ticket, plan unattended, create its worktree, observe red and green tests, review, open exactly one PR and arm babysit in PR-only mode | not run (owner-run host pilot pending) |
| Merge an eligible PR with an explicit grant on every closing issue and passing checks | not run (owner-run host pilot pending; disposable target not yet selected) |
| Hold for human plan approval, then release the approved bytes | not run (owner-run host pilot pending) |
| Hold after an ordinary PR overrule, then resolve it | not run (owner-run host pilot pending) |
| Observe implementation and repair competing at capacity one, interrupt a worker, recover with one PR | not run (owner-run host pilot pending) |
| Fast-forward the base, unblock a dependent, update a behind branch and observe fresh checks | not run (owner-run host pilot pending; disposable target not yet selected) |
| Set up a second clean host profile and repeat with identical choices | not run (owner-run host pilot pending) |

For each installed run record the candidate commit, binary and plugin versions, selected mode and observed capacity. Capture ticket and PR numbers, head SHA, arming output and every check bucket. For an eligible merge include the merging tick and each closing issue's grant. For holds and recovery include the actual hold and release lines. A failed run records the failing stage. Keep credentials and machine paths out of this record.

Codex is tracked by [#1196](https://github.com/matteobortolazzo/cenci/issues/1196).

## Board to Claude app phone acceptance

One physical-phone run proves the board handoff from [Refine in Claude from the board](claude-mobile-refine.md). The owner runs it with a physical phone and an authorized disposable story that carries a genuine product decision. The row stays `not run` until the owner records that run; no fixture or source-test result is substituted.

| Scenario | Outcome |
|---|---|
| Start the story from the board with `M`, lock the phone, record notification delivery, answer a choice and a free-text question, switch away and return, and see the same interview write the agreed criteria once and the board refresh to Refined | not run (owner-run phone acceptance pending) |

Record each run with these fields:

- lazyboards, cenci, Claude Code and Claude app versions
- phone OS
- the disposable story's number
- notification delivery while the phone is locked (delivered or not, and how)
- choice answer received
- free-text answer received
- switch away and return
- answers consumed by the same interview
- agreed criteria written to that story exactly once
- refreshed board column
- manual steps or failure

Session links, QR codes and private content are never recorded here. Keep credentials and machine paths out too.

## First launch vs reopen

A reopen of a live run (`cenci run refine <n>` again while its run is `active`) starts no worker, so it opens no second interview. The tests assert the spawn-count and GitHub-call rows below in `watch/internal/run/remote_test.go` (`TestRemoteReopenOfAnActiveRunSpawnsNothingAndReadsNoOutcome`, for tmux and Herdr Core, with and without Remote Control); the model-turn and context-load rows follow from zero spawns. Wall time and tokens can only be measured in an installed run, so they stay open until the physical-phone proof, [#1524](https://github.com/matteobortolazzo/cenci/issues/1524).

| Field | First launch | Reopen of an `active` run | Evidence |
|---|---|---|---|
| Spawn count | 1 | 0 | test |
| GitHub calls (ticket-outcome reads) | 0 | 0 | test |
| Model turns | one interview | 0 (no worker starts) | follows from 0 spawns |
| Repeated context loads | the first load | 0 (no worker starts) | follows from 0 spawns |
| Wall time | measured by #1524 | measured by #1524 | not measured here |
| Tokens | measured by #1524 | measured by #1524 | not measured here |

The ticket outcome is read only for a relaunch after a proven exit (one read, `previous` `finished`), never for a first launch of a new run or a reopen. Checking the origin remote is a local git read, not a GitHub call.
