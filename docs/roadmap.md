# cenci roadmap

The goal is to refine a GitHub issue from a phone, let cenci deliver it, and
return only when a decision needs attention. On a Mac, the Watch menu should
show which agents need help across the machines connected to Herdr Desktop.

The **2026-12-12** decision replaces the delivery order in the
[November reset](roadmap-reset-2026-11-10.md). Herdr Core is the target for new
terminal work. Keep macOS distribution, launchd, SwiftBar and ordinary Mac
sandboxes. Docker-in-Docker on Mac stays out of scope. Use a Linux runner for
the installed phone-to-merge pilot.

The **2026-12-14** re-triage made each milestone title carry its priority and
moved every open ticket to the milestone that matches it. `01 START HERE` had
grown to about a hundred tickets, because split children and follow-ups inherit
their parent’s milestone. It now holds live defects only. See
[Where a new ticket goes](#where-a-new-ticket-goes) before filing or moving one.

The **2026-12-23** decision puts the orchestrator ahead of the setup UI. Its
defects get their own `03 NOW` milestone. The setup UI moves from `03 NOW` to
`04 NEXT`, and every later milestone moves down one number.

## What works today

[Manual Herdr Mobile launches](../watch/README.md#refine-and-implement-from-herdr-mobile)
already let you open a sandboxed agent and answer questions in its terminal.
The phone needs a reachable host. Leaving the viewer does not stop the job.
The [Claude app handoff](claude-mobile-refine.md) is a separate attended option.

The existing [autonomous loop](autonomous-loop.md) still uses tmux for dispatch,
supervision and cleanup. The [Mac menu](../watch/plugin/macos/README.md)
shows local Watch status and Herdr agents across connected machines. The
[installed pilot record](claude-pilot-evidence.md) distinguishes observed outcomes from tests and pending runs. The changes below
are planned until their acceptance evidence is available.

## Delivery queues

| Priority | Milestone | Holds |
|---|---|---|
| 01 START HERE | [Protect credentials and fix PR automation](https://github.com/matteobortolazzo/cenci/milestone/23) | Live defects that expose credentials, cross a trust boundary, or make PR automation report or do the wrong thing, and the direct prerequisite of each fix. |
| 02 NOW | [Go from issue to merge with Herdr Mobile](https://github.com/matteobortolazzo/cenci/milestone/22) | What [#1677] and the phone pilot [#1524] cannot finish without, including supervision recovery in [#1740]. |
| 03 NOW | [Run delegated work through the orchestrator](https://github.com/matteobortolazzo/cenci/milestone/28) | What a run delegated to a coordinator through the [orchestrate skill](../flow/skills/orchestrate/SKILL.md) cannot finish without. |
| 04 NEXT | [Replace the configure skill with a terminal UI](https://github.com/matteobortolazzo/cenci/milestone/24) | What [#1750] needs to replace the setup interview, including the installer handoff in [#1006]. |
| 05 NEXT | [Fix sandbox builds and installer updates](https://github.com/matteobortolazzo/cenci/milestone/21) | Sandbox image, build and plugin isolation work that no NOW outcome needs. |
| 06 NEXT | [Show Herdr agents across machines in the Mac menu bar](https://github.com/matteobortolazzo/cenci/milestone/26) | The installed Mac check in [#1749]. |
| 07 LATER | [Test Claude and Codex on real installations](https://github.com/matteobortolazzo/cenci/milestone/20) | Installed evidence, and real work that no NOW or NEXT outcome needs yet. |
| 08 OWNER-LED | [Set up CI runners and verify Azure staging](https://github.com/matteobortolazzo/cenci/milestone/25) | Work that needs the owner’s accounts, credentials, devices or infrastructure approvals. |
| 09 REFACTOR | [Clean up babysit recovery, daemon and installer code](https://github.com/matteobortolazzo/cenci/milestone/27) | Cleanup with no behavior change that no other milestone needs. |

The title prefix is the priority. GitHub’s milestone numbers (20 to 28) are
identifiers and impose no order. Start `01` and `02` together. The setup and
Mac Watch work can proceed against their shared dependencies as those land.
Follow each ticket’s native blockers.

### Where a new ticket goes

Use these rules when you file a ticket, triage a `Followup`, or re-check a split
child. Apply the first rule that matches.

1. A defect that exposes credentials or crosses a trust boundary today, or that
   makes PR automation report or do the wrong thing today, goes to
   `01 START HERE`. So does the direct prerequisite of such a fix. An
   enhancement, a port of working instructions into Go, or hardening with no
   observed failure never goes there.
2. Work that [#1677] or [#1524] cannot finish without goes to `02 NOW`. A
   defect or gap in the orchestrate skill or its helpers goes to `03 NOW`,
   unless rule 1 already claims it. Work that [#1750] cannot finish without
   goes to `04 NEXT`. Work already in flight
   (a merged sibling, an open PR or a saved plan) stays with its family until
   it lands.
3. Sandbox image, build and plugin isolation work that no NOW outcome needs
   goes to `05 NEXT`. Mac Watch across machines goes to `06 NEXT`.
4. Installed-client evidence captures go to `07 LATER`. So does real work on
   any theme that no NOW or NEXT outcome needs yet. Say so in the ticket and
   name the milestone it returns to when an outcome starts to depend on it.
5. Work that only the owner can do goes to `08 OWNER-LED`. An evidence capture
   that the owner runs stays in `07 LATER`.

Split children and `Followup` tickets inherit their parent’s milestone when they
are created (see [followup triage](../flow/docs/followup-triage.md)). Treat
that as a starting point. Re-check the milestone against these rules when you
refine a split, promote a `Followup`, or notice a family that no longer matches
its milestone. Keep a parent and its children together unless one child is the
only live defect. A ticket with no milestone is untriaged.

## Phone to merge

1. **Start and reconnect.** [#1678] gives each launch a verified identity, and
   [#1799], [#1800], [#1801] and [#1802] complete it.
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
   [#1741] would let the owner hand off verified split children in one
   decision. It waits in `07 LATER` until the pilot needs it.
4. **Recover and clean up.** [#1744] verifies ownership before stopping orphan
   processes and confirms exit before releasing their slots or reclaiming a
   worktree. An unreachable Core preserves claims and worktrees. Cleanup
   never treats a mobile disconnect as an exit. [#1740] reconciles supervision
   lost in a crash or restart in the existing daemon, while honoring explicit
   stops, prior approvals, repair budgets and single-writer rules. No second
   scheduling agent is needed.
5. **Prove the result.** [#1524] starts with a new issue on a real phone away
   from the runner’s network. Demonstrate automatic planning, one PR, failed
   checks and conflict repair, a policy-granted merge, an ineligible hold,
   reconnect, recovery and release of resources. Record locked-phone
   notification behavior and a fallback. Only then complete [#1748], retiring
   the remaining tmux runtime. Protect or drain old sessions without silently
   migrating them or deleting personal configuration.

## Start here: credentials and PR automation

`01 START HERE` holds four defect chains.

- **Azure credentials.** [#1771] labels and classifies the image, [#1803]
  requires a host grant before any credential is staged, and [#1804] warns
  about copies kept after a grant is withdrawn. Until [#1803] lands, a
  repository’s `sandbox.azure` setting alone stages host credentials.
- **Confirmed supervision.** [#1739] distinguishes a published PR from a
  confirmed watcher. [#1786] bounds the forwarded arm acknowledgement and
  [#1787] classifies its result.
- **Forwarded controls.** [#1568] binds forwarded supervisor stop and status
  to the requesting launch. [#1835] is its remaining slice.
- **Bootstrap link.** [#1878] stops concurrent plugin bootstraps from leaving
  `cenci` linked to an older version.

[#1601] explains incompatible arm clients. It blocks [#1682], so it sits with
the Herdr work in `02 NOW`.

## Orchestrator

`03 NOW` holds the first field reports from a delegated run. [#2025] settles
whether the helper may send a slash command without the coordinator's Herdr
identity. [#2026] explains why a bound ticket refuses `cenci run` workers and
decides whether coordinated workers become tracked runs. [#2027] makes a
failed helper read say which step failed. Defects that the same run exposed
in PR automation sit in `01 START HERE`.

## What belongs in the CLI

The [pipeline migration in #479](https://github.com/matteobortolazzo/cenci/issues/479)
set the pattern. Continue it as each step changes. The model reasons about requirements, plans, implements, reviews
and resolves ambiguity. Tested Go operations own the mechanics. Each migration
returns structured state, next actions, artifacts, warnings and errors, and
removes the matching instructions from both Claude and Codex skills in the
same PR. These changes support mobile delivery without adding a rollout gate.

| Workflow step | Owner | Milestone |
|---|---|---|
| Validate automatic eligibility against the actual plan and policy | [#1762] | `02 NOW`, in flight |
| Choose a safe resume point and verify the answer or approval | [#1746] | `02 NOW` |
| Confirm supervision and recover it | [#1739], [#1740] | `01 START HERE`, `02 NOW` |
| Verify split coverage, reconcile children and hand off only with consent | [#1741] | `07 LATER` |
| Save plans, reconcile questions and transition issue labels once | [#1763] | `07 LATER` |
| Publish the reviewed head once and recover a lost push or PR response | [#1764] | `07 LATER` |

The three ports in `07 LATER` replace instructions that work today, and no
failure has been reported against them. Move one to `02 NOW` when the pilot or
[#1746] starts to depend on it.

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

Use the Mac’s existing Herdr Desktop connections. [#1758] built a read-only
view that includes agents launched outside cenci and distinguishes identical
terminal addresses on different machines. [#1759] groups them in SwiftBar
with attention counts and stale indicators. Both have shipped. [#1749]
compared the installed menu with Desktop across disconnects, reconnects and
sleep. Its [installed record](../watch/plugin/macos/README.md#installed-mac-verification)
lists each scenario's outcome.

Observation gives no right to send input, launch, merge, close or prune.
Only verified owned work contributes to local dispatch and cleanup decisions.
The viewer needs no local runner enrollment or Docker-in-Docker.

## One setup path

The proposed setup UI in [#1750] should run in a phone-width terminal without
a model session. [#1751] consolidated defaults, [#1752] detects the
project and [#1753] publishes the exact reviewed repository diff through a PR.
[#1754] presents the terminal UI. [#1773], the reviewed sandbox recipe, blocks
the renderers and cannot be refined until its parent [#1770] is re-cut.

[#1005] preserves installed subsets on upgrade. [#1006] connects the installer
to setup without a second wizard. Both sit in `04 NEXT`, because [#1748] cannot
retire tmux without them. The four deletion batches [#1823] to [#1826] remove
files that the redirect has already made unreachable. They wait in `07 LATER`
with [#1755], the installed check that closes the retirement.

Offer one delivery choice among off, PR-only and eligible automerge. Recommend
PR-only for a new runner. Show host enrollment and fleet effects
separately from repository changes. Preserve existing choices and denials.
Activation and eligible automerge require explicit consent. A merge still
requires trusted policy, an `automerge:ok` grant for every closing issue and
the full set of current PR checks and review gates.

## Running this backlog

On an enrolled host, review the [machine-local filters](../watch/README.md#machine-local-filters).
A runner still restricted to the archived milestone 19 will miss current work.
For a runner dedicated to delivery, select milestones 23 (`01 START HERE`) and
22 (`02 NOW`) and review the dry-run before activation. The [#1742] default hold is built in: unattended
dispatch skips `Manual`, `Host`, `Followup` and `epic` tickets and parents whose
sub-issues are all closed, and the dry-run prints each as `default hold:`. Only a binary
whose dry-run prints no `default hold:` reason needs `Manual`, `Host`, `Followup` and
`epic` in `filters.labelsNone`. Preserve stricter limits. The `priority: now` label
indicates suggested starting points only.

The roadmap changes no host configuration, assignments, plan approvals,
permissions or running sessions. [#1674] records the installed Claude rollout,
[#1648] the optional Codex planning handoff and [#1647] the Claude app phone
test. A closed implementation issue does not substitute for installed evidence.

[#2025]: https://github.com/matteobortolazzo/cenci/issues/2025
[#2026]: https://github.com/matteobortolazzo/cenci/issues/2026
[#2027]: https://github.com/matteobortolazzo/cenci/issues/2027
[#1005]: https://github.com/matteobortolazzo/cenci/issues/1005
[#1006]: https://github.com/matteobortolazzo/cenci/issues/1006
[#1524]: https://github.com/matteobortolazzo/cenci/issues/1524
[#1568]: https://github.com/matteobortolazzo/cenci/issues/1568
[#1601]: https://github.com/matteobortolazzo/cenci/issues/1601
[#1647]: https://github.com/matteobortolazzo/cenci/issues/1647
[#1648]: https://github.com/matteobortolazzo/cenci/issues/1648
[#1674]: https://github.com/matteobortolazzo/cenci/issues/1674
[#1677]: https://github.com/matteobortolazzo/cenci/issues/1677
[#1678]: https://github.com/matteobortolazzo/cenci/issues/1678
[#1681]: https://github.com/matteobortolazzo/cenci/issues/1681
[#1682]: https://github.com/matteobortolazzo/cenci/issues/1682
[#1683]: https://github.com/matteobortolazzo/cenci/issues/1683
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
[#1770]: https://github.com/matteobortolazzo/cenci/issues/1770
[#1771]: https://github.com/matteobortolazzo/cenci/issues/1771
[#1773]: https://github.com/matteobortolazzo/cenci/issues/1773
[#1786]: https://github.com/matteobortolazzo/cenci/issues/1786
[#1787]: https://github.com/matteobortolazzo/cenci/issues/1787
[#1799]: https://github.com/matteobortolazzo/cenci/issues/1799
[#1800]: https://github.com/matteobortolazzo/cenci/issues/1800
[#1801]: https://github.com/matteobortolazzo/cenci/issues/1801
[#1802]: https://github.com/matteobortolazzo/cenci/issues/1802
[#1803]: https://github.com/matteobortolazzo/cenci/issues/1803
[#1804]: https://github.com/matteobortolazzo/cenci/issues/1804
[#1823]: https://github.com/matteobortolazzo/cenci/issues/1823
[#1826]: https://github.com/matteobortolazzo/cenci/issues/1826
[#1835]: https://github.com/matteobortolazzo/cenci/issues/1835
[#1878]: https://github.com/matteobortolazzo/cenci/issues/1878
