# cenci roadmap

The goal is to refine a GitHub issue from a phone, let cenci deliver it, and
return only when a decision needs attention. On a Mac, the Watch menu should
show which agents need help across the machines connected to Herdr Desktop.

The **2026-12-12** decision replaces the delivery order in the
[November reset](roadmap-reset-2026-11-10.md). Herdr Core is the target for new
terminal work. Keep macOS distribution, launchd, SwiftBar and ordinary Mac
sandboxes. Docker-in-Docker on Mac stays out of scope. Use a Linux runner for
the installed phone-to-merge pilot.

## What works today

[Manual Herdr Mobile launches](../watch/README.md#refine-and-implement-from-herdr-mobile)
already let you open a sandboxed agent and answer questions in its terminal.
The phone needs a reachable host. Leaving the viewer does not stop the job.
The [Claude app handoff](claude-mobile-refine.md) is a separate attended option.

The existing [autonomous loop](autonomous-loop.md) still uses tmux for dispatch,
supervision and cleanup. The current [Mac menu](../watch/plugin/macos/README.md)
reads local status. The [installed pilot record](claude-pilot-evidence.md)
distinguishes observed outcomes from tests and pending runs. The changes below
are planned until their acceptance evidence is available.

## Delivery queues

| Milestone | Outcome |
|---|---|
| [Herdr Mobile · Phone to merge](https://github.com/matteobortolazzo/cenci/milestone/22) | [#1677] takes a new issue through delivery, intervention and cleanup without tmux. |
| [Delivery reliability](https://github.com/matteobortolazzo/cenci/milestone/23) | The CLI validates and publishes work, verifies supervision and recovers after interruption. |
| [Configure](https://github.com/matteobortolazzo/cenci/milestone/24) | [#1750] replaces the setup interview with a terminal UI and fewer decisions. |
| [Mac Watch](https://github.com/matteobortolazzo/cenci/milestone/26) | [#1749] shows local and remote Herdr agents in SwiftBar. |
| [Installed evidence](https://github.com/matteobortolazzo/cenci/milestone/20) | Verify installed Claude and Codex behavior. Keep optional client and telemetry evidence independent of the phone pilot. |
| [Sandbox and installation](https://github.com/matteobortolazzo/cenci/milestone/21) | Preserve selected components on upgrade and isolate approved host preferences and plugins. |
| [Infrastructure](https://github.com/matteobortolazzo/cenci/milestone/25) | Track trusted CI and Azure staging separately from product delivery. |

Start runtime and reliability work together. The setup and Mac Watch teams can
work against their shared dependencies as those land. Follow each ticket’s
native blockers. Milestone numbers do not impose an execution order.

## Phone to merge

1. **Start and reconnect.** [#1678] gives each launch a verified identity.
   [#1743] reopens the same interview, [#1745] checks runner readiness and
   [#1747] migrates board commands. A second tap must never start another agent.
2. **Observe work.** [#1756] reads Core snapshots and events. [#1683] translates
   observations into attention and worktree protection. [#1757] removes
   duplicate client status hooks after proving coverage. Keep pre-tool
   protections and independent workflow receipts. A completed turn alone
   cannot prove that the worker exited or a PR can merge.
3. **Dispatch and supervise.** [#1681] runs authorized plans and implementations.
   [#1682] arms babysit and launches CI repair, merge repair, review and
   attention workers. [#1746] returns a blocked step to the phone.
   [#1741] lets the owner hand off verified split children in one decision.
4. **Recover and clean up.** [#1744] verifies ownership before stopping orphan
   processes and confirms exit before releasing their slots or reclaiming a
   worktree. An unreachable Core preserves claims and worktrees. Cleanup
   never treats a mobile disconnect as an exit.
5. **Prove the result.** [#1524] starts with a new issue on a real phone away
   from the runner’s network. Demonstrate automatic planning, one PR, failed
   checks and conflict repair, a policy-granted merge, an ineligible hold,
   reconnect, recovery and release of resources. Record locked-phone
   notification behavior and a fallback. Only then complete [#1748], retiring
   the remaining tmux runtime. Protect or drain old sessions without silently
   migrating them or deleting personal configuration.

## Delivery reliability

Resolve plugin drift and version skew in [#1599], [#1600] and [#1601].
Bind forwarded supervisor controls to their launch in [#1568]. Preserve the
Claude merge-repair adapter under split routing in [#1738].

[#1713] shows existing supervisors and hold reasons. [#1739] distinguishes a
published PR from a confirmed watcher. [#1740] reconciles missing supervision
in the existing daemon while honoring explicit stops, prior approvals,
repair budgets and single-writer rules. No second scheduling agent is needed.

## What belongs in the CLI

Continue the [pipeline migration in #479](https://github.com/matteobortolazzo/cenci/issues/479)
as each step changes. The model reasons about requirements, plans, implements, reviews
and resolves ambiguity. Tested Go operations own the mechanics. Each migration
returns structured state, next actions, artifacts, warnings and errors, and
removes the matching instructions from both Claude and Codex skills in the
same PR. These changes support mobile delivery without adding a rollout gate.

| Workflow step | Owner |
|---|---|
| Verify split coverage, reconcile children and hand off only with consent | [#1741] |
| Validate automatic eligibility against the actual plan and policy | [#1762] |
| Save plans, reconcile questions and transition issue labels once | [#1763] |
| Choose a safe resume point and verify the answer or approval | [#1746] |
| Publish the reviewed head once, confirm supervision and recover it | [#1764], [#1739], [#1740] |

**Keep authority explicit.** Markdown plans hold the work, configuration sets
policy and GitHub owns shared lifecycle state. Only trusted host records plus
live verification can establish process ownership. Repository-writable
pipeline files cannot. In [#1681], compare host-local SQLite with the existing
file ledger for atomic capacity and quota reservations under contention and
crashes. Check how launch and supervisor records would participate. Keep the
smallest safe design and avoid a wholesale migration or storage preference.

**Reduce guard friction.** [#1766] gives agents the applicable constraints at
startup, after compaction and on delegation. A denial should explain one safe
next step and distinguish policy, unsupported syntax and expected canaries.
[#1765] builds on [the guard fix in #1084](https://github.com/matteobortolazzo/cenci/issues/1084)
for proven read-only searches. Required denials stay in force independently of
the status hooks retired by [#1757].

**Measure each change.** Compare the same workflow before and after. Record
wall time, model turns, tokens, Git subprocesses, GitHub requests, plan scans, polls
and repeated context gathering. Track guard latency, guard denials, confirmed
false positives, retries and recovery time after interruption. Record sanitized
totals and mark unavailable data explicitly. Use [#1524] for installed evidence.
Prove equivalent outcomes, idempotent retry and preserved safeguards in
behavioral tests. Reuse verified reads within a pass, invalidate on changes
and require fresh authorization before acting. Prefer Herdr events with
bounded reconciliation on gaps, restart and reconnect.

## Mac Watch across machines

Use the Mac’s existing Herdr Desktop connections. [#1758] builds a read-only
view that includes agents launched outside cenci and distinguishes identical
terminal addresses on different machines. [#1759] groups them in SwiftBar
with attention counts and stale indicators. [#1749] compares the installed
menu with Desktop across disconnects, reconnects and sleep.

Observation gives no right to send input, launch, merge, close or prune.
Only verified owned work contributes to local dispatch and cleanup decisions.
The viewer needs no local runner enrollment or Docker-in-Docker.

## One setup path

The proposed setup UI in [#1750] should run in a phone-width terminal without
a model session. [#1751] consolidates defaults, [#1752] detects the
project and [#1753] publishes the exact reviewed repository diff through a PR.
[#1754] presents the terminal UI and [#1755] retires the old interviews.
[#1005] preserves installed subsets on upgrade. [#1006] connects the installer
to setup without a second wizard.

Offer one delivery choice among off, PR-only and eligible automerge. Recommend
PR-only for a new runner. Show host enrollment and fleet effects
separately from repository changes. Preserve existing choices and denials.
Activation and eligible automerge require explicit consent. A merge still
requires trusted policy, an `automerge:ok` grant for every closing issue and
the full set of current PR checks and review gates.

## Running this backlog

On an enrolled host, review the [machine-local filters](../watch/README.md#machine-local-filters).
A runner still restricted to the archived milestone 19 will miss current work.
For a runner dedicated to delivery, select milestones 22 and 23 and review the
dry-run before activation. The [#1742] default hold is built in: unattended
dispatch skips `Manual`, `Host`, `Followup` and `epic` tickets and parents whose
sub-issues are all closed, and the dry-run prints each as `default hold:`. Only a binary
whose dry-run prints no `default hold:` reason needs `Manual`, `Host`, `Followup` and
`epic` in `filters.labelsNone`. Preserve stricter limits. The `priority: now` label
indicates suggested starting points only.

The roadmap changes no host configuration, assignments, plan approvals,
permissions or running sessions. [#1674] records the installed Claude rollout,
[#1648] the optional Codex planning handoff and [#1647] the Claude app phone
test. A closed implementation issue does not substitute for installed evidence.

[#1005]: https://github.com/matteobortolazzo/cenci/issues/1005
[#1006]: https://github.com/matteobortolazzo/cenci/issues/1006
[#1524]: https://github.com/matteobortolazzo/cenci/issues/1524
[#1568]: https://github.com/matteobortolazzo/cenci/issues/1568
[#1599]: https://github.com/matteobortolazzo/cenci/issues/1599
[#1600]: https://github.com/matteobortolazzo/cenci/issues/1600
[#1601]: https://github.com/matteobortolazzo/cenci/issues/1601
[#1647]: https://github.com/matteobortolazzo/cenci/issues/1647
[#1648]: https://github.com/matteobortolazzo/cenci/issues/1648
[#1674]: https://github.com/matteobortolazzo/cenci/issues/1674
[#1677]: https://github.com/matteobortolazzo/cenci/issues/1677
[#1678]: https://github.com/matteobortolazzo/cenci/issues/1678
[#1681]: https://github.com/matteobortolazzo/cenci/issues/1681
[#1682]: https://github.com/matteobortolazzo/cenci/issues/1682
[#1683]: https://github.com/matteobortolazzo/cenci/issues/1683
[#1713]: https://github.com/matteobortolazzo/cenci/issues/1713
[#1738]: https://github.com/matteobortolazzo/cenci/issues/1738
[#1739]: https://github.com/matteobortolazzo/cenci/issues/1739
[#1740]: https://github.com/matteobortolazzo/cenci/issues/1740
[#1741]: https://github.com/matteobortolazzo/cenci/issues/1741
[#1742]: https://github.com/matteobortolazzo/cenci/issues/1742
[#1743]: https://github.com/matteobortolazzo/cenci/issues/1743
[#1744]: https://github.com/matteobortolazzo/cenci/issues/1744
[#1745]: https://github.com/matteobortolazzo/cenci/issues/1745
[#1746]: https://github.com/matteobortolazzo/cenci/issues/1746
[#1747]: https://github.com/matteobortolazzo/cenci/issues/1747
[#1748]: https://github.com/matteobortolazzo/cenci/issues/1748
[#1749]: https://github.com/matteobortolazzo/cenci/issues/1749
[#1750]: https://github.com/matteobortolazzo/cenci/issues/1750
[#1751]: https://github.com/matteobortolazzo/cenci/issues/1751
[#1752]: https://github.com/matteobortolazzo/cenci/issues/1752
[#1753]: https://github.com/matteobortolazzo/cenci/issues/1753
[#1754]: https://github.com/matteobortolazzo/cenci/issues/1754
[#1755]: https://github.com/matteobortolazzo/cenci/issues/1755
[#1756]: https://github.com/matteobortolazzo/cenci/issues/1756
[#1757]: https://github.com/matteobortolazzo/cenci/issues/1757
[#1758]: https://github.com/matteobortolazzo/cenci/issues/1758
[#1759]: https://github.com/matteobortolazzo/cenci/issues/1759
[#1762]: https://github.com/matteobortolazzo/cenci/issues/1762
[#1763]: https://github.com/matteobortolazzo/cenci/issues/1763
[#1764]: https://github.com/matteobortolazzo/cenci/issues/1764
[#1765]: https://github.com/matteobortolazzo/cenci/issues/1765
[#1766]: https://github.com/matteobortolazzo/cenci/issues/1766
