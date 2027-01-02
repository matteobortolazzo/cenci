# Dispatch Reconciler: Bounded-Retry Counter Lifecycle

Captures the lesson from ticket #265: when a bounded-retry counter is added alongside the pure-engine/impure-runner split in `internal/dispatch`, the counter's lifecycle must be independently derived from and cross-checked against ALL of the pure engine's possible outputs.

## Rules

- **Distinguish state-changing vs. informational side effects**: When applying a recovery, separate label mutations (state-changing on GitHub) from comments (informational only). Count failures and bump the retry counter only on state-change failures, never on comment-only failures. GitHub's label state may have correctly transitioned even if the trailing comment failed.

- **Clear the retry counter only for healthy tickets, not deferred verdicts**: A ticket with no recovery produced this pass is healthy ONLY if it also has no observation carried into `result.NextObservations` (dropped, not deferred). If the pure engine deferred a verdict (nil Snapshot, or durable attempt-count read failed), it carries the observation forward; the counter must survive too, or a ticket whose apply keeps failing during an outage will reset mid-incident and escape the budget. Test: check that `recoveredKeys` and `result.NextObservations` membership are both consulted before clearing.

- **Check all recovery kinds in integration tests, not just the happy path**: Initial tests may only cover `RecoveryRetry` (which does not double-append to result aggregates), missing bugs in `RecoveryFailed`/`RecoveryPlanInvalid` (which are unconditionally appended by the pure engine before any apply is attempted). When the impure runner then escalates a failed apply for these kinds, ensure the same ticket is not appended twice to result aggregates — track which keys are already present and make the escalation append idempotent.

- **Carry the grace observation forward on apply failure**: When an apply mutation fails, the pure engine assumed the observation would clear because the mutation would land. It didn't, so re-inject the original first-seen time from the loaded state rather than letting the grace clock silently restart. This preserves the timing across retries (same pattern as the pure engine's grace-period logic).

- **First observation always defers mutations**: A ticket observed for the first time gets `firstSeen = Now`, so `Now.Sub(firstSeen) == 0 < GracePeriod` on that initial pass regardless of what `Now` is set to in the test. Tests expecting mutations from a single `applyReconcile` call against a virgin ticket will fail silently — either seed a prior observation timestamp in the initial `ReconcileState.Observations` before calling `applyReconcile`, or use a two-pass test where pass 1 records the observation and pass 2 (with advanced time) crosses the grace period. Tickets without prior state are always Write Only on their first pass (#883).
- **Print a recovery command only for a state that can act on it**: `Store.Stop` refuses any run that is not `Active`, so a hold that names `cenci runs stop <handle>` must carry the `if it still lists the run as active` condition, on every later pass too (#2053).

## Example Pattern

In `applyReconcile`:
1. Load persisted state with both `Observations` (grace clock) and `ApplyFailures` (retry counter).
2. Call pure `Reconcile()` engine → collects all tickets/plans/snapshot/attempts with prior state.
3. For each recovery:
   - Call `applyRecovery()` to apply state-changing mutations; track `mutated` (true if label edit succeeded, regardless of comment).
   - If `mutated`, delete counter and observation (recovery landed).
   - If NOT `mutated`, re-inject the prior observation and increment counter; if counter exceeds budget, escalate.
4. Clear a stale counter only when the ticket has no recovery, no pending observation
   and no hold or deferred edit. With zero grace, a failed edit can leave a counter
   without an observation.

## Automatic recovery after a restart

The daemon's combined pass requires a positive session verdict for the ticket's
repository and the active GitHub login as its sole assignee. The report starts
empty each pass, even when the observation cache or stall tracker is disabled.
An early dispatch error therefore cannot authorize recovery. The hold applies
immediately, before the stall warning threshold. Existing terminal labels and
`Input Needed` still appear in the snapshot. Local capacity cleanup still runs.

The pass preserves existing grace timestamps, OOM baselines and apply counters
for held candidates and for repositories whose issue list could not be read.
Tickets that have left the recovery states, for example on reaching `In Review`
alone, clear stale state. Before each proposed edit, including a `reconcile-stuck`
escalation, Watch re-reads the issue outside the shared cache. A failed read,
closed issue, changed labels or changed ownership defers the edit and suppresses
its proposed failure badge. The explicit `--reconcile` command remains independent
of the dispatch session and assignee gates.

## Interrupted-resume recovery (ticket #853)

`RecoveryResumeInterrupted` (`reconcile.go`) classifies a dead `Working`
ticket whose matched plan is still `status: awaiting-input` as an
interrupted resume — the manual or dispatch-triggered resume launch died
before it could finalize the plan — rather than an ordinary crashed
implementation run. It restores `+Input Needed` `−Working` instead of the
ordinary retry's `+Planned` `−Working`: converting an awaiting-input draft
to `Planned` would silently discard the still-open escalation (the human's
answer was never collected into a finalized plan) and route the ticket back
into ordinary dispatch as if it were a fresh, answerable plan. The
classification is checked in the `attempts < RetryBudget` branch, *before*
the stage-aware Refined-no-plan case, since `planByTicket[key] != nil`
already implies clean front-matter parsing (`ReadPlans` drops
probe-errored files) — no extra `PlanProbes` gate needed, unlike the
`plan == nil` cases.

**Shares the ordinary retry budget, not a second counter.** The recovery's
comment (`resumeInterruptedComment`) deliberately embeds the *same*
`attemptMarker` `retryComment` uses, so `countAttempts` tallies it into the
one durable, cross-restart counter every other retry consumes — a ticket
that alternates between ordinary retries and interrupted resumes for any
reason still terminates once `attempts >= RetryBudget`, escalating to the
existing `RecoveryFailed` branch (`+dispatch-failed −Working`) exactly like
any other stranded `Working` ticket. No unbounded restore loop, and no
distinct marker to double the budget. The tally counts only the comments the
active gh login posted, with the marker outside `>` lines (see
"Attempt-counting trust rule (#868)" below), so another user's forged or
quoted `attemptMarker` can never spend this shared budget and push a genuine
interrupted resume into `dispatch-failed`.

**Crash-after-partial-label-mutation cleanup.** The `Input Needed`
short-circuit (the branch that ordinarily records a ticket into
`Escalated` and never crash-recovers it; the plan heal below is its only other action) additionally emits a
`RecoveryResumeInterrupted` when the ticket carries **both** `Input Needed`
and `Working` — the signature of a crash between the two label edits of a
partial resume claim or rollback. This cleanup recovery uses `AddLabels:
nil` (Input Needed is already present — this is cleanup, not a fresh
restore) and `RemoveLabels: []string{labelWorking}` only. It applies the
same never-reconcile-blind, no-live-window/no-open-PR, and past-grace gates
the ordinary failure path uses, and the ticket is still recorded into
`Escalated` regardless of whether the cleanup recovery itself fires this
pass — it must never leak into `Failed` or feed dispatch's `NeedInput`
pause.

**Dispatch's own claim/rollback (`dispatch.go`)** realizes the mirror-image
contract on a failed resume launch: `errors.Is(err, run.ErrWindowSpawned)`
(the failure happened *after* `ctrl.NewWindow` already succeeded — a
demonstrably-created tmux window) retains `Working`, relying on this
section's interrupted-resume recovery as the backstop if that session turns
out to be dead. Every other resume spawn failure rolls the claim back to
`+Input Needed` `−Working` immediately via `mut.EditLabels`, so the ticket
stays resumable on the very next pass without waiting on the grace period.

## Open-PR-inventory-completeness defer (ticket #881)

`Reconcile`'s `hasLiveWindow(...) || t.HasOpenPR` label-mutation sites (the
`Input Needed` + `Working` crash-cleanup branch, the ordinary failure path,
missing-plan escalation and the plan-driven heals #926 A/B and #1241 C) all guard on
`t.OpenPRProbe`, mirroring the existing blind `in.Snapshot == nil` guard's
shape immediately above each: a non-complete probe means `t.HasOpenPR` could
not actually be proven false this pass, so no site may mutate a
ticket's labels on unverified input. Each guard defers exactly like the
snapshot-nil guard — no `Recovery` is produced, and any pending grace
observation is preserved (carried into `NextObservations`, never dropped),
per this doc's existing "clear the retry counter only for healthy tickets,
not deferred verdicts" rule: a ticket whose open-PR probe is chronically
non-complete must never quietly reset its grace clock and must resume the
moment the probe clears.

At the crash-cleanup site (`reconcile.go:215`), the ticket is still recorded
into `Escalated` regardless of whether the cleanup recovery itself fires
this pass — deferring the stray-`Working` cleanup must never also drop the
ticket from the daemon's escalated-tickets view.

A complete probe (`OpenPRProbeComplete`, including the zero value) never
triggers this guard, so it must never be mistaken for disabling either site
entirely — both continue to produce their ordinary recovery
(`RecoveryResumeInterrupted` / `RecoveryRetry`/`RecoveryFailed`) exactly as
before ticket #881 whenever the probe is complete.

`deferObservation(observations, next, key)` (`reconcile.go`) is the shared
helper every "must not act on unverified/blind input" guard in `Reconcile`
calls — the nil-snapshot guard, this section's non-complete-open-PR-probe
guard (both sites), the inverse-leak branch's plan-probe-error guard, and
plan heals A and C's guards — so the "preserve the pending grace observation, no `Recovery`, `continue`"
shape stays byte-identical across every guard site instead of being
hand-duplicated per guard.

## Plan-driven heal (ticket #926)

A ticket whose plan file already reads `status: planned` but whose board labels
never caught up was invisible to the reconciler: the failure path requires
`Working`, the inverse-leak branch requires `Planned`, and `Decide` skips a
`Refined` ticket without `Planned` as "not Planned". `Reconcile` now has three
plan-file-driven heals, all emitting `Kind: RecoveryRetry` with `Attempt: 0`,
told apart from the ordinary retry (and from each other) only by `Detail`:
`plan heal (Refined): ...`, `plan heal (Input Needed): ...` and `plan heal
(Planned): ...`. Heals A and B post a `planHealComment()` body; heal C (#1241)
posts `planHealAwaitingInputComment()`.

**Heal A, the `Refined` entry path.** Predicate: carries `Refined`, carries
neither `Planned` nor `Working`, and has a matched plan with `Status ==
"planned"`. Action: `+Planned`, no `RemoveLabels` (`Working` is provably absent).
Placed between the inverse-leak branch and the failure-path `Working` gate;
disjoint from both (the first requires `Planned`, the second `Working`), so a
`Refined` + `Working` ticket keeps the budgeted failure path verbatim, including
its `AttemptsUnknown` deferral, attempt tally, and `RecoveryFailed` terminal. The
`Refined` gate keeps a human who parked a ticket by removing board-state labels
from having `Planned` forcibly re-added. This also closes the self-inflicted
stranding: the stage-aware retry drops only `Working` for a `Refined` ticket
with a verified-absent plan, and a plan that becomes visible later is now healed.

**Heal B, the `Input Needed` entry path.** Predicate: carries `Input Needed` and
has a matched plan with `Status == "planned"` (no `Refined` requirement). This is
the escalation restore (`phase-1-plan.md` "Resume From Draft" step 6) running
`--transition input-needed` after a post-replace verification failure although
the `mv` had in fact landed: the board reads `Input Needed` while the draft reads
`planned`, and `Decide` skips it because the draft is not `awaiting-input`.
Action: `+Planned`, `RemoveLabels: [Working, Input Needed]`, emitted literally
even when `Working` is absent (removing an unapplied label is a no-op for
`gh issue edit`). The ticket is still appended to `Escalated` on every pass,
whether the heal fires or a guard defers it. An `Input Needed` ticket whose plan
reads `awaiting-input`, or with no matched plan, is untouched and records no
observation.

**Heal B is stage-aware (#1639, #2044).** The race it heals is a planning-stage one, so
it never fires once the ticket's recorded pipeline stage (`Ticket.StageProbe` /
`Ticket.Stage`, already collector-filled) is `waiting_for_plan_approval` or later,
compared through `pipeline.StageAtOrAfter` (`planHealPastPlanning`). Two kinds of
unattended stop leave exactly heal B's predicate shape (`Input Needed`, plan `planned`, a
stopped window, no PR). In a review- or finalize-stage stop (#1639), the implement
pipeline posts its findings, runs `pipeline label --transition input-needed`, leaves the
plan at `status: planned` and ends. In an unattended gate stop (#2044), the session hits a
menu gate, posts a `gate-stop` comment, sets `Input Needed` and ends. Healing either one
would strip the escalation and re-queue the ticket into the same stop. A re-plan whose
restore fails at or past that stage also keeps `Input Needed` for a human. Such a ticket
skips the heal and **falls through** to the stray-`Working` cleanup rather than
`continue`-ing, so a stray `Working` left by a partial label swap is still removed under
that cleanup's own guards (snapshot, open-PR probe, launch-ID/window liveness, grace);
neither path removes `Input Needed` or adds `Planned`. `StageProbeAbsent` (no pipeline run
recorded) or an earlier stage is the #926 case and heals as before. An unverified stage
read (`StageProbeError`, a present stage the pipeline does not register, an unrecognized
probe value) defers via `deferObservation` before any guard, so a blind signal never
drives the heal.

**Heal B is authorization-aware (#2081).** Below that stage, the heal also never fires for
a plan dispatch would launch, as judged by the same `authorizationSkip` that admits it
(*Plan authorization hold (#1464)* below). Such a ticket is what an approved run leaves
when it stops before `cenci pipeline plan` records a later stage (for example at the
`plan-premise` gate), so healing it would relaunch it into the same stop. It falls through
to the stray-`Working` cleanup, like a past-planning ticket. An unreadable authorization
record defers via `deferObservation`. Every other gated state (no record, `held`, a record
for other plan bytes) heals as before, and dispatch then holds the plan. `Decide` skips the
ticket left at `Input Needed` as `plan ready but stopped at Input Needed; re-run
/cenci:implement attended`; a ready plan it would not launch keeps `draft not awaiting
input`.

**Guards, in order** (all three heals; heal B first applies the stage and authorization guards above): verified plan inventory, `in.Snapshot !=
nil`, `OpenPRProbe == OpenPRProbeComplete`, no live window and no open PR, then
an elapsed `GracePeriod` observation. A new ticket always defers on its first pass
(rule 5). Heal B's inventory check is inline and load-bearing: its branch runs
upstream of the top-level plan-inventory hold, so a matched plan under a
`Partial` inventory is reachable there. Heals A's and C's are defense-in-depth
behind the top-level hold.

**The live-window difference.** The unverified-signal guards (inventory,
snapshot, probe) defer via `deferObservation` in all three heals. A live window or
open PR differs: heals A and C also defer (keep the pending grace observation),
while heal B does a plain `continue` that drops it, copying the `Input Needed`
branch's existing stray-`Working` cleanup. Grace-not-elapsed keeps `firstSeen` in
all three.

**Why budget-free.** A heal is label convergence toward a plan file whose state
the board has not caught up with, not a retry of failed work, so it never consumes
`RetryBudget`. It cannot loop: once `+Planned` lands the ticket no longer matches
heal A (and heal B no longer sees `Input Needed`), and a later crash lands in the
budgeted failure path, which still terminates at `dispatch-failed`. Heal C cannot
loop either: once `+Input Needed` lands, the `Input Needed` branch owns the ticket
and it no longer matches heal C.

**Why heal B supersedes the stray-`Working` cleanup.** It is evaluated first, and
when it fires the cleanup never runs: the cleanup would remove `Working` and leave
the ticket stranded at `Input Needed`, and that branch never reaches the budgeted
failure path, so the heal is its only recovery. With an `awaiting-input` plan the
cleanup is unchanged.

**Marker rule.** `planHealMarker` (`<!-- cenci-plan-heal -->`) is distinct from
`attemptMarker`, so `countAttempts` never tallies a heal as a dispatch attempt,
and it carries the `<!-- cenci-` prefix so the escalation answer classifier never
mistakes it for a human reply. The runner's escalation passthrough reuses
`rec.RemoveLabels` as-is: an exhausted apply of heal A becomes `+reconcile-stuck`
with an empty remove; heal B drops `Working` and `Input Needed` and becomes
terminal `reconcile-stuck`; heal C, like heal A, removes nothing, so `Planned`
stays and the ticket becomes terminal `reconcile-stuck`.

**Heal C, the `Planned` entry path (#1241).** The mirror of heal A and B.
Predicate: carries `Planned`, carries neither `Working` nor `Input Needed` (nor a
terminal label), and has a matched plan with `Status == "awaiting-input"` (no
`Refined` requirement). `Decide` skips such a ticket as "plan not ready", and
without `Input Needed` the `resuming` path is never taken; the inverse-leak branch
`continue`d on any matched plan, so nothing claimed it. It lives inside the
inverse-leak branch's matched-plan block, before its `continue`. Action:
`+Input Needed`, `Planned` kept, no `RemoveLabels` (the shape
`--transition input-needed` natively produces for a re-planned ticket), with a
`planHealAwaitingInputComment()` body. Guards: the same order as the other heals,
all via `deferObservation` (inventory is defense-in-depth behind the top-level
hold). Budget-free: a heal is label convergence, so it posts `planHealMarker`,
leaves `Attempt` at zero and never consumes `RetryBudget`.

It cannot loop: once `Input Needed` lands, the `Input Needed` branch owns the
ticket. On the next pass it is recorded in `Escalated` (not `Failed`), and
dispatch auto-resume picks it up once a human answers, under its existing anchor
and permission gates. A `Planned` + `Working` ticket with an `awaiting-input` plan
never reaches this branch and keeps the budgeted interrupted-resume path.

Human dismissal: if a human removes `Input Needed` again while the draft still
reads `awaiting-input`, the heal re-adds it after another grace period. This is
documented, not gated. The ways out are to answer the escalation, delete or
replace the draft, or remove `Planned`.

`Decide` is deliberately unchanged: it must not dispatch off a plan file directly,
since that would race the reconciler.

**Pipeline stage after heal B.** After a successful HS-R12 `mv` the pipeline stage
may still read `waiting_for_input`. `stageGateSkip` does not gate that stage, but
dispatch holds a healed ticket below `plan_approved` that has no authorization record,
with the reason `plan authorization unrecorded` (see *Plan authorization hold (#1464)*
below), so a gate stop that lost `Input Needed` here is not relaunched on its own. A human
releases it with an attended re-run or `cenci dispatch approve <id>`.

`cenci dispatch approve` releases such a ticket only after the heal has restored `Planned`.
Approving while the ticket is still at `Input Needed` keeps it there, because the approved
plan is then one heal B leaves alone, and an attended re-run (`/cenci:implement <id>`) is
the way forward. After a release, or when the plan is already authorized for its current
bytes, the command reads the ticket's labels and says so, or says it could not check them;
the release and the exit code are the same either way. The read names its repository (the
enrolled `dispatch.repos[]` entry holding the checkout, else its GitHub `origin`), so
`GH_REPO` or an `upstream` remote cannot point it at another issue of the same number. An
`awaiting-input` draft is refused before any of this, and the refusal names the attended
re-run too, because only the ticket thread shows whether a gate stop ended auto-resume.

## Repository-scoped window liveness (#2053)

Issue numbers repeat across repositories, so `hasLiveWindow`, `matchingWindow` and
sibling serialization (`ticketActive`) share one matcher, `ticketWindow`. A window named
for the number counts unless it is positively another repository's:

- an owned run row with a non-empty `repo_key` of another repository does not count;
- a tmux window is excluded only when its name matches the tmux inventory's and its
  recorded directory is exactly another enrolled repository's (`resolveWindowRepos`, read
  only with two or more enrolled directories);
- everything else counts, including a subdirectory, a worktree, a second checkout, a
  directory two repositories share and an unreadable inventory.

A `Decide` dry run reads no tmux. A `--reconcile` dry run reads tmux and the ledger and
writes nothing.

**Unknown liveness defers recovery.** A missing row proves nothing about a Herdr Core
worker (a stale Core view removes rows). So with no live window, recovery defers
(`deferObservation`) while the ledger holds a Core entry or handoff mark for the ticket,
or the snapshot sets `ownedIncomplete`. This covers the plan heals, the inverse leak and
the `Working` paths; a `dead` launch verdict still recovers. An unreadable ledger keeps the
old rules and logs `reconcile: <reason>; recovery does not wait for Herdr Core workers
this pass`. A deferring pass logs one line: `reconcile: recovery deferred for
<owner/repo>#<n>[, ...]: no live window, but a Herdr Core worker may still be
running (a capacity ledger entry or handoff mark, or incomplete owned runs, which one
unreadable run record can cause)`.

## Launch-ID liveness (#1292)

`hasLiveWindow` only approximates "the agent process is running": an agent OOM-killed
inside a surviving pane keeps its window `running`/`done`, and a session started by hand
runs in a window that is not named for the ticket. For the two `Working`-gated branches of
`Reconcile` -- the failure path and the `Input Needed` + `Working` stray cleanup -- the
live check is therefore two steps, in `sessionLive(t, key, in) (live, deferred)`:

1. **A recorded launch has a verdict** (`in.LaunchVerdicts[planKey]`): `live` is live
   whatever the window says, `dead` is not live whatever the window says (so a surviving
   `42-implement` window no longer keeps the ticket alive), and anything else defers.
2. **No verdict** (`LaunchVerdictNone`, the zero value) keeps `hasLiveWindow`, unchanged.

Heal A, B and C keep `hasLiveWindow`: the launch triple is written by the `working` claim,
so it only means something while the ticket is `Working`. An open PR still resets the
ticket whatever the verdict; only a ticket that would otherwise be acted on defers.

**The verdict is a closed set**, not a bool: `LaunchVerdictNone` (`""`, no recorded
launch), `live`, `dead`, `unknown`. `Reconcile` stays pure; the impure runner
(`resolveLaunchVerdicts`, `launchprobe.go`) computes the map once per pass, after
`ReadSnapshot`, exactly like `Attempts`/`AttemptsUnknown`. Default-deny: an `unknown` or
unrecognized value is never read as dead. It defers through `deferObservation` -- grace
clock preserved, no `Recovery`, no label write -- the same shape as the nil-snapshot and
non-complete-open-PR guards. Treat a new `LaunchVerdict` value like any closed-set enum:
add it to `sessionLive`'s switch deliberately, never let it fall into `dead`.

**What the runner probes.** A ticket is probed only when `needsLaunchProbe` holds: it has
`Working`, no terminal label, a non-nil snapshot, a complete open-PR probe, no open PR, and a
non-empty recorded launch (`Ticket.Launch`, filled by `probeStageState` from the same
`GetArtifacts` read as the stage -- no extra state-file read). At most one probe per ticket
per pass. The recorded values are agent-writable (`.cenci/pipeline/` is in the bind-mounted
repo), so the triple is re-validated (`ValidLaunchID`, `ValidSandboxContainerName`, runtime
in `docker`/`podman`) *before any call*; an invalid or incomplete triple is never probed,
earns no verdict (window-name rule) and logs one line naming the ticket, never the value. A
Working ticket whose state file is unreadable (`StageProbeError`) is logged once and judged by
the window-name rule; it never defers on that alone.

**Probe outcomes** (`probeLaunch`):

- `sandbox.ListLaunchProcesses` returns at least one process -> `live`; none -> `dead`.
- `sandbox.ErrUnreadableProcesses` with at least one process -> `live`; with none -> `unknown`
  (death cannot be proven).
- Any other probe error consults the runtime's running containers, listed **once per runtime
  per pass** (`sandbox.RunningContainerNames`, cached whether it succeeded or
  not): a container absent from a *successful* listing -- removed, or stopped -- is `dead`
  ("container gone" counts as dead); a failed listing, or a container that is still running
  while the probe keeps failing, is `unknown`. The exec error text is never classified.
- Every subprocess runs under a timeout context with `WaitDelay` and captured stderr
  (`runRuntime`), inside a whole-step budget (`launchProbePassTimeout`, 60s). A probe that
  overruns it is `unknown`, and tickets reached after it is spent are `unknown` without
  being probed.

**Dead in a surviving pane.** When the verdict is `dead` and a window named for the ticket
still exists, the retry, interrupted-resume and failed comments use a variant that names the
window and says its "agent process was gone" (`recoveryComments`). Markers are unchanged
(`attemptMarker` for retry and interrupted-resume, `failedMarker` for failed), so
`countAttempts` and the answer classifier see the same comments; every other case keeps
today's text byte for byte, and no launch ID or container name is ever written to a ticket.
The reconciler never kills a window and never signals a process -- the finished-ticket window
cleanup owns the window.

**The dispatcher clears the record at spawn** (`clearLaunchFn`, `dispatch.go`). In the
per-decision loop, before the resume `+Working -Input Needed` claim and before `runFn`, it
calls `pipeline.ClearLaunch` for the ticket (repo dir set only; `session.runId`/`reviewPath`
are kept). A failed clear (an unreadable state file) logs `dispatch: #N clearing recorded
launch failed` and skips that ticket for the pass -- no spawn, no label edit, and no returned
error (one broken state file must not fail the pass); a missing state file is not a failure.
Without the clear, a launch recorded before a crash and recovery would read `dead` for the
next dispatched session until it re-claims.

**Limits, by design.** A manually opened session is protected only once its run has claimed
the ticket with `cenci pipeline label --transition working` inside a sandbox (that call
records the launch; outside a sandbox it removes any stale one). A process that scrubbed
`CENCI_LAUNCH_ID` (`env -i`) is invisible to the probe and reads `dead`, the same limit the
reaper and `cenci close` have. A hostile agent can write its own record, so it can at most
keep its own ticket looking `live`; validation stops any argv injection.

**Host-side state access is hostile input.** The dispatcher's `pipeline.ClearLaunch` is the
first automatic host-side write to `.cenci/pipeline/<id>.json`, a file the sandboxed agent can
write through the bind mount, and the collector's `pipeline.GetArtifacts` reads it every pass.
Any host-side (daemon, dispatcher, babysit) read or write of a file under the repo must
therefore assume the agent planted a symlink, FIFO or oversized file at that path, or swaps a
directory for a symlink between two path-based operations. Do not use `path + ".tmp"` or
`path + ".lock"` with `os.WriteFile`/`O_CREATE`, and do not open the state by path.

All state access in `internal/pipeline` (the host-side callers and the in-container
`cenci pipeline` verbs alike, since the same code runs on both sides of the mount) goes through
one `os.Root`-scoped helper, `stateDir` in `stateroot.go`. It walks `.cenci` and then `pipeline`
one component at a time from an `os.Root` on the repo root (`Lstat` must show a plain
directory, then `OpenRoot`, then `os.SameFile` between the two), keeps only the innermost root,
and does every read, temp-file create, chmod, rename, remove and lock open through it, so a
directory swapped after the walk cannot redirect anything outside the repo. An explicit
`--state-dir` is entered the same way from its parent, so a symlink as its final component is
refused; symlinks in its parent path components are the operator's responsibility (it is an
operator-supplied CLI/test hook, and host-side automation always uses the repo layout). A state file is read with a non-blocking `O_NOFOLLOW` open, an
`Lstat`/`Fstat` regular-file and same-file check, and a 1 MiB cap (`maxStateFileBytes`): a
symlink, FIFO or oversized file fails fast with an error naming the path, never blocks and never
echoes content, which `probeStageState` maps to `StageProbeError` and the spawn path to a
logged "clearing recorded launch failed" skip. `os.Root.OpenFile` follows a final in-root
symlink despite `O_NOFOLLOW`, so the lock file and temp files are created `O_EXCL` and an
existing lock file must pass the same `Lstat`/`Fstat` check. Code that is safe inside the
container is not automatically safe once the same code runs on the host.

**Tests.** `reconcile_test.go` drives `Reconcile` with hand-built `LaunchVerdicts`;
`reconcile_run_test.go` drives `resolveLaunchVerdicts` through `launchProbeFn` /
`runningContainersFn`, once through `windowproctest`'s fake docker/podman (real argv, empty
call log for an invalid triple, no `kill`), and `RunReconcileOnce` end to end over a real state
file. Tests that run a probe set `PATH` to fakes only or stub both seams -- never a real
runtime.

## OOM classification (#1291)

A `Working` ticket whose session the kernel's out-of-memory killer ended used to read as any
other death: it burned `retryBudget` and re-launched at once into the same memory pressure.
The reconciler now classifies it from the container's `oom_kill` counter (the `memory.events`
line, read by `sandbox.ReadContainerOOMKills`) and recovers it on a separate budget with a
backoff. The signal only ever adds to a recovery the reconciler had already decided to make
(grace elapsed, not live, no open PR, attempts readable); no counter value can defer or
suppress one.

**What is read.** `defaultOOMProbe` (`oomprobe.go`) runs once per pass and only when the
pass has a non-terminal `Working` ticket, even a live one or one behind a nil snapshot: the
last-seen value must stay fresh while the session runs. A ticket with a valid recorded
launch (`pipeline.ValidLaunchTriple`) has exactly that `<runtime>/<container>` as its
candidate; any other ticket has every running workload container of its repo
(`sandbox.RepoWorkloadContainerNames`) on every installed runtime. Each runtime is listed
once and each container read at most once per pass, all under `oomProbePassTimeout` (60s).
The counters and candidates reach the pure `Reconcile` as `OOMCounters`/`OOMCandidates`.

**The baseline rule.** A ticket's baseline is the per-container last-seen value *as loaded
at the start of the pass that created its grace observation*, not the counter read in that
pass. The kill happens before the first pass that sees the ticket dead, so the counter has
already risen by then; a same-pass baseline would never show a delta. The baseline follows
the grace observation's lifecycle exactly: created with it, carried whenever
`NextObservations` carries the key (deferrals included, and re-injected next to the
observation when a label edit fails), dropped when the observation is dropped. A ticket
whose candidates had no last-seen value when its observation was created (first pass ever,
wiped OOM sections) has no baseline and takes the ordinary path. Last-seen is advanced once,
after every ticket of the pass was evaluated, so two tickets killed in one incident both
see the same delta. Last-seen entries are never pruned because a container went unprobed.

**The recreate rule.** A container whose counter reads *lower* than its stored last-seen
was recreated, and a new cgroup's counter cannot be compared with one taken on the old
one. Nothing is classified against it that pass (the lower value becomes the new last-seen),
and the container is dropped from every ticket's stored baseline, not only this pass's
classification.

**The unreadable-counter rule.** An unreadable counter fails open to the ordinary budgeted
retry: safe, because `retryBudget` still bounds that path. Unreadable means a recorded
launch container that is not running, a failed `ps` on its runtime, a failed, timed-out,
over-long or malformed read, or a container not reached before the pass deadline. Each logs
one `reconcile: OOM classification unavailable for container <name> on <runtime>: <cause>`
line per container per pass, at probe time; no runtime on `PATH` logs one `reconcile: OOM
classification unavailable: no docker or podman on PATH` line and makes no exec. A fallback
container that is simply not running is not a candidate and logs nothing. Probe failures
are never returned from `RunReconcileOnce`.

**The separate budget.** An OOM delta (candidates' counters above the baseline, summed)
selects `RecoveryRetryOOM`: the ordinary retry's labels (stage-aware like #828, shared with
`RecoveryRetry`), a comment with `oomRetryMarker` instead of `attemptMarker`, bounded by
`oomRetryBudget` (default `3`; an explicit `0` sends the first OOM recovery straight to
failed). `countAttempts` tallies the two markers separately from the same `gh issue view`
read, so an OOM retry is never counted by `retryBudget` and an ordinary retry never by
`oomRetryBudget`; both count only the active gh login's unquoted markers (#868, see
"Attempt-counting trust rule (#868)" below) and share `AttemptsUnknown`, so a failed comment
read or an unresolved login defers the ticket with its baseline kept.
When the budget is spent the recovery is `RecoveryFailed` with `failedMarker`, so the badge,
the `Failed` aggregation and the terminal short-circuit treat it like any `dispatch-failed`
ticket. The #853 interrupted-resume branch (a plan at `awaiting-input`) takes precedence
over the OOM branch and keeps `attemptMarker` and `retryBudget`; restoring `Input Needed`
is what that state needs. A ticket that OOM-died, was re-dispatched, then died for an
unrelated reason has no delta (its baseline already equals the advanced last-seen) and
takes the ordinary path, charging `retryBudget` for the first time.

**The backoff.** `applyReconcile` records `OOMRetryAt[key] = Now` in `reconcile.json` when an
OOM retry's *label edit lands* (even if its comment then fails); a failed label edit records
nothing. A landed recovery of any other kind deletes the ticket's entry, since its latest
recovery is no longer an OOM retry. Entries older than `oomBackoff` are pruned on the next
`Save`. Dispatch reads the map through `oomBackoffLoadFn` (once per pass, only when tickets
exist and `oomBackoff > 0`) into `Inputs.OOMBackoffSince`, and `Decide`'s pickup rule 6.5
(`oomBackoffSkip`, between sibling serialization and the capacity block) skips with `oom
backoff (<N>m left)`, whole minutes rounded up. An entry dated in the future (the clock moved
back) is capped at `oomBackoff` remaining, so skew cannot hold a ticket forever. Dispatch
only sees the entries when it shares the reconciler's host and state path, which
`runCombinedPass` does. An unreadable state file, or OOM sections that were dropped, logs one
`dispatch: ` line and applies no backoff: the memory-headroom gate (#1290) stays the
fail-closed safety, and a reconciler-owned enhancement file must not become a dispatch-wide
single point of failure.

**Invalid OOM sections.** `reconcile.json` gains three additive optional keys under
`schemaVersion: 1`: `oomLastSeen` (container key to counter), `oomBaselines` (ticket key to
container key to counter) and `oomRetryAt` (ticket key to time), all `omitempty`, so a pass
with no OOM data writes the same bytes as before. `decodeOOMSections` decodes and validates
them separately from `validateReconcileState`: a wrong-typed section, an empty key, a
negative counter or a zero timestamp in any one makes all three load empty and sets the
unpersisted `ReconcileState.OOMDropped`, which `applyReconcile` logs once
(`reconcile: OOM state in the state file is invalid, starting OOM classification fresh`).
This is deliberately **not** a `StateLoadError` hold: this state's loss degrades to today's
budgeted path, while #883's hold exists for grace and apply-retry state, whose loss is unsafe.
An older binary ignores the keys on read and drops them on save; a newer one reading an old
file starts with empty sections, i.e. the ordinary path on that first pass.

**Limits, by design.**

- *An init-killed container loses the signal.* If the OOM killer kills the container's init
  process the container stops, `docker exec` fails and the counter is unreadable. The ticket
  fails open to the ordinary budgeted retry: safe, but it is not classified.
- *A shared cgroup over-attributes.* The counter is per container, so another session's OOM
  in the same container during a ticket's grace window classifies an unrelated death as OOM.
  `oomRetryBudget` bounds the cost; a recorded launch container narrows the candidates to the
  right agent's cgroup, but not to the right session.
- *A stale last-seen can mislabel.* After a long idle (no `Working` pass saw a live session),
  a ticket that dies before any pass refreshes the value can show a false delta from an old
  OOM. Rare: the combined pass normally dispatches and reconciles in the same pass.
- *Split-host cron setups get no backoff.* The retry times live in the reconciler's state
  file; a dispatch on another host or state path never sees them. Classification and the
  separate budget still work.
- *A deferral without a grace observation still advances last-seen.* A pass that defers a
  `Working` ticket (nil snapshot, incomplete PR probe, unknown launch verdict) records no
  baseline but still advances last-seen, so a death first seen on a later pass has a baseline
  equal to the advanced value and takes the ordinary budgeted path.
- *`gracePeriod: 0` keeps no baseline on a failed label edit.* The ticket is created and
  recovered in one pass, so an OOM retry whose label edit fails has no baseline to re-inject.
- *Some ordinary-retry fallbacks are silent.* A recreated container, a ticket with no
  baseline and a ticket with no running candidate container take the ordinary retry without a
  log line (only unreadable counters log), because `Reconcile` is pure and has no writer.
- *A landed heal does not clear the backoff entry.* Only a landed retry, failure or stuck
  escalation that takes the ticket off `Working` ends the OOM episode; a plan heal (#926,
  #1241) on the now-`Planned` ticket leaves `oomRetryAt` for that ticket intact.

**Ticket comments never name the container, runtime or launch ID**, the same rule as #1292
above; log lines may.

**Tests and seams.** `reconcile_test.go` drives the pure `Reconcile` with hand-built
`OOMCounters`/`OOMCandidates`/`OOMLastSeen`/`OOMBaselines`; `reconcile_run_test.go` runs
`RunReconcileOnce` over a real state file with a stub probe; `oomprobe_test.go` drives the
real `defaultOOMProbe` over the fake-runtime harness of `memprobe_test.go`. The seams are
`oomProbeFn` (the whole probe), `oomRuntimesFn` and `oomKillReadFn` (its inner reads),
`oomProbePassTimeout` (a var so a test can shorten the 60s deadline) and `oomBackoffLoadFn`
(dispatch's state read). `TestMain` (`main_test.go`) stubs `oomProbeFn` to read nothing and
`oomBackoffLoadFn` to return `(nil, nil)`; without those stubs every `RunReconcileOnce` test
would exec the developer's real docker and read the real `reconcile.json`
(`watch/docs/test-isolation.md`). A test that exercises the wiring installs its own stub; one
that exercises the real probe sets `PATH` to fakes only.

## Cenci-authored comment markers

Every comment cenci itself posts to a ticket — the attempt marker on a retry
comment, the OOM retry marker `<!-- cenci-dispatch-oom-retry -->` (`oomRetryMarker`, #1291),
the terminal-state comments (`dispatch-failed`, `plan-invalid`,
`reconcile-stuck`), and the unattended planner's escalation comment — carries
a hidden HTML comment of the form `<!-- cenci-<kind> -->` as the first line of
its body (`cenciMarkerPrefix`, `reconcile.go`).

This is load-bearing for ticket #827's dispatch auto-resume: the escalation
answer classifier (`resume.go`'s `classifyComments`) treats any comment
positioned after the anchor as a human answer **unless** it carries a
`<!-- cenci-` marker (after `>`-quoted blockquote lines are stripped first),
its author login is bot-shaped (`*[bot]`/`app/*`) or its `user.type` is
`"Bot"` (the REST comments API's first-class bot flag, #849), or its author
association is not one of `OWNER`, `MEMBER`, or `COLLABORATOR`
(`isAuthorizedAssociation`, #827 review fix #1) — a required, additional
check, not a substitute for the marker/bot-shape checks. A future comment
helper that forgets to embed a marker would silently become a false
"answered" trigger — it would look exactly like a human reply and could
resume a ticket nobody actually answered.

**A trusted gate stop ends auto-resume (#2081).** An unattended run that stops at a menu
gate posts a comment carrying `<!-- cenci-gate-stop -->` (`gateStopMarker`). Before looking
for an answer, `classifyComments` looks for that marker on an unquoted line of any comment
after the verified anchor, from an author who passes the same checks as an answer (not a
bot, authorized association, current write permission). Such a stop returns
`AnswerProbeGateStopped` (comment ID `0`), and `Decide` skips the ticket as `escalation
resume ended by a gate stop`, whatever reply precedes or follows it. A stop before the
current anchor has no effect. With no trusted stop, an unresolved permission check on a
stop's author returns that failure class and blocks the resume.

Two bounds are not closed by the marker:

- **The stop comment was not posted.** On a resumed draft, the run then leaves the ticket at
  `Working` instead of setting `Input Needed`, so each relaunch is counted by the retry
  budget (the interrupted-resume recovery, or the ordinary retry once the plan reads
  `planned`) and ends at `dispatch-failed`. **This backstop needs the pane closed.** A
  finished turn reads `done`, and `hasLiveWindow`/`sessionLive` count that as live, so while
  the pane stays open the retry never fires and nothing is shown.
- **The stop was posted by a bot, or by a login without write access.** It is ignored like
  any other such comment, so the old reply is still the answer and that loop stays
  unbounded.

**Passing the association prefilter is necessary but not sufficient (#882).**
`isAuthorizedAssociation` only narrows the candidate set once the
marker/bot-shape checks already pass — it is not itself the final
authorization gate. The replying login must also positively hold `admin` or
`write` permission on the repository, re-verified every time against the
authoritative `gh api repos/<owner>/<repo>/collaborators/<login>/permission`
endpoint (`permission.go`) — a read/triage collaborator, a removed
collaborator, or an organization member without this repository's write
access is never authorized to resume an unattended planning session, no
matter how favorable their author association looks. See `permission.go` and
`watch/README.md`'s escalation section for the full authorization contract.

**The anchor itself is no longer located by scanning for a marker (#849).**
Pre-#849, `classifyComments` treated the *last* bot-authored comment
containing `<!-- cenci-planner-escalation -->` as "the" anchor — a content
scan, not an identity check. Ticket #849 replaces that with the persisted
plan's exact stored `escalationCommentId`: the anchor is the comment whose
numeric `id` matches that value, verified by confirming its
blockquote-stripped body contains the exact marker
`<!-- cenci-planner-escalation:<escalationNonce> -->`. The `<!-- cenci-`
marker-prefix convention above is now scoped to the *answer* exclusion only
(a candidate reply carrying any cenci marker is never treated as a human
answer) — it no longer has any role in finding the anchor itself, since a
forged or duplicate marker-shaped comment anywhere else in the thread can
never become "the" anchor once identity is a stored numeric ID rather than a
content match.

**Rule:** any new comment helper added to this package (or to a flow skill
that posts to a ticket cenci also dispatches) must embed a `<!-- cenci-<kind>
-->` marker as part of its body. `dispatch-failed`, `plan-invalid`, and
`reconcile-stuck` were back-filled with markers for exactly this reason
(`failedMarker`/`planInvalidMarker`/`reconcileStuckMarker`) — they previously
had none, since the classifier that would have cared about them didn't exist
yet. `countAttempts`' own marker match is unaffected: it looks for the exact
`attemptMarker` (and, separately, `oomRetryMarker`) string in the
blockquote-stripped body of the active gh login's comments (see
"Attempt-counting trust rule (#868)" below), and each marker is a distinct
string, so back-filling the other three never inflates the attempt tally.

- **Strip blockquote-prefixed lines before verifying the anchor's marker:** Strip `>`-prefixed blockquote lines from a comment's body before checking whether it contains the escalation anchor's marker. A human using GitHub's "Quote reply" on the escalation comment copies the marker verbatim into their own body's blockquoted lines; if the check does not strip blockquotes first, a quote-reply comment could be misread as carrying a genuine marker of its own (#827; still load-bearing under #849's exact-ID anchor matching, since the stripped check now runs both on the anchor comment's own body and on every candidate answer after it).

### Attempt-counting trust rule (#868)

`countAttempts(repo, number, viewer)` (`reconcile_run.go`) counts an
`attemptMarker` (for `RetryBudget`) or an `oomRetryMarker` (for
`OOMRetryBudget`) only on a comment cenci itself posted, under the
operator's own GitHub identity (`flow/docs/comment-attribution.md`):

- **Only the active gh login's comments count.** A comment counts only when
  its `author.login` (decoded from the same `gh issue view --json comments`
  read, so no extra call per ticket) equals `viewer`, compared with
  `strings.EqualFold`. Any other commenter's markers are ignored, so on a
  public or wide-collaborator repo nobody else can pre-load either counter.
- **Blockquoted markers are ignored.** The marker check runs on
  `stripBlockquoteLines(body)`, the rule `isCenciAuthored` already uses, so a
  human's "Quote reply" of a cenci comment is never an attempt. cenci's own
  comments put the marker on their unquoted first line.
- **Empty or ghost authors are ignored.** A deleted user's comment decodes to
  an empty login (`"author": {"login": ""}` or `"author": null`) and never
  counts. An empty `viewer` is an error, never a login to compare against.
- **An account switch resets the count.** Comments posted under the
  operator's previous gh account no longer match, so the ticket gets up to
  `RetryBudget` more retries under the new account, with no error.
- **An unresolved login means `AttemptsUnknown`.** `RunReconcileOnce`
  resolves `viewer` with `currentGitHubLogin` (`gh api user --jq .login`). If
  that call fails or returns an empty login, the pass logs
  `reconcile: detecting current GitHub user: <err>`, marks every `Working`
  ticket `AttemptsUnknown` (so `Reconcile` defers it with its grace
  observation kept, and makes no retry, interrupted-resume or failed label
  edit or comment), reads no comment thread, and returns the error. It never
  assumes zero attempts and never drops the filter.
- **One `gh api user` call per pass.** The login is resolved once, before the
  counting loop, and only when the pass collected at least one `Working`
  ticket, mirroring `dispatch.go`'s "empty passes need no identity" rule.

## Reconciliation state persistence (#883)

`reconcile.json` (`state.go`) is safety state, not disposable cache: it holds the
grace-observation map and the apply-retry-failure counters this file's bounded-retry
lifecycle above depends on. Losing or corrupting it resets grace clocks and apply-retry
budgets, which can trigger premature or endlessly repeated recovery decisions — the exact
failure this ticket closes off.

**Abort-before-mutation contract.** `stateStore.Load` classifies every failure into a
closed `StateProbe` set (`StateProbeReadError`/`StateProbeDecodeError`/
`StateProbeSchemaError`/`StateProbeInvalid`/`StateProbePathUnresolved`), wrapped in a `*StateLoadError` whose
`Unwrap() []error` keeps both the sentinel `ErrReconcileStateUnreadable` and the
underlying cause reachable via `errors.Is`/`errors.As`. `applyReconcile` treats **any**
non-nil `Load` error (not only the sentinel — default-deny for a third-party
`ReconcileStore`) as an abort: it returns before `Reconcile()` ever runs and before the
`dryRun` early-return, so corruption remains a hold even in dry-run. Because the abort
happens before `Reconcile()`, `store.Save` is never reached in the same pass — a load
failure is never overwritten by a later save (AC #3). `StateProbeAbsent` (the zero value,
"no file yet") is explicitly *not* an abort case: a missing file is valid empty initial
state, so a first run still reconciles and mutates normally.

**Why the sentinel must outrank `collectErr` in `RunReconcileOnce`.** `RunReconcileOnce`
returns `firstNonNil(collectErr, applyErr)`; naively, a same-pass `CollectTickets` failure
(a very likely co-occurrence — both can be driven by the same underlying outage) would
mask `applyErr`'s corruption sentinel behind the more mundane `reconcile_pass_failed`.
`RunReconcileOnce` special-cases `errors.Is(applyErr, ErrReconcileStateUnreadable)` before
falling back to `firstNonNil`, so the sentinel always wins. A cheap pre-collection probe
(`store.Load()` called once before `CollectTickets`, result discarded) also holds the pass
*before* burning any `gh issue list`/`gh issue view` budget — it reuses the same `Load`
classification `applyReconcile`'s own authoritative second load will use, so it can never
diverge from the abort contract's real coverage. `combined.go`'s `passError` mirrors the
same precedence: the sentinel outranks a simultaneous `dispatchErr`, because unlike a
transient dispatch hiccup it is the only reason that persists until a human acts.

**Why a held pass retains badges instead of clearing them.** `runCombinedPass` normally
rebuilds the caller-owned `*windows` slice from `result.Failed`/`result.Escalated` every
pass. On a corruption-held pass, both are empty because the pass never ran, not because
every previously-failed/escalated ticket recovered — rebuilding from them would clear
every existing badge and render a held reconciler as "all healthy" in `cenci
status`/waybar/noctalia, exactly the opposite of the hold's intent. `runCombinedPass`
special-cases `errors.Is(reconcileErr, ErrReconcileStateUnreadable)` to skip the rebuild
and retain `*windows` verbatim. This is scoped to the sentinel only — a generic
`reconcile_pass_failed` (a `CollectTickets`/`ReadPlans` outage with a healthy state file)
keeps the existing rebuild-from-result behavior; broadening the retention to any
`reconcileErr` would silently mask a genuinely-recovered ticket's badge clearing too.

**Crash-safe `Save`.** `stateStore.Save` writes a same-directory `os.CreateTemp`-named
temp file (the randomized name defeats a pre-planted symlink at a predictable path, e.g.
the legacy `path + ".tmp"` shape), fsyncs it, closes it, renames it over the final path,
then fsyncs the parent directory so the rename itself is durable. Every failure branch
after `CreateTemp` removes the temp file, so a failed save never leaves a stray `*.tmp`
behind and the final path is always either the previous complete state or the new
complete state, never truncated. `writeTemp`/`syncTemp`/`renameTemp` are nil-able
unexported function fields on `stateStore` (mirroring `GHMutator.createLabel`) that same-
package tests use to inject a failure at each boundary. `sweepStaleTemps` removes leftover
temp files older than 1h at the start of `Save`, best-effort and age-gated so it never
deletes a concurrently in-flight daemon/`--reconcile` cron writer's own temp file.

**Schema version and the `StateProbe` closed set.** `reconcileState.SchemaVersion`
(`currentReconcileSchema = 1`) distinguishes the current on-disk shape from the legacy
pre-#883 format (no `schemaVersion` key, decodes to the int zero value — treated
identically to an explicit `0`). `migrateReconcileState` accepts `0`/`1` and back-fills
nil maps; any other value (including negative) is `StateProbeSchemaError`.
`validateReconcileState` then checks integrity invariants migration alone can't establish
(non-empty ticket keys, non-zero observation timestamps, non-negative apply-failure
counters) and classifies a violation as `StateProbeInvalid`. Every `StateProbe` value
besides the zero-value `StateProbeAbsent` is a broken-input class that must default-deny —
adding a new failure class to `Load` without adding it to this closed set (and to the
abort contract above) would silently let a new corruption shape slip past the hold.
`StateProbePathUnresolved` (`path_unresolved`, #903) is the member for a store with no
usable path: `DefaultStatePath` follows the `internal/hookhealth.Dir` rule (`$XDG_STATE_HOME`
only when absolute, else `$HOME/.local/state` only when `$HOME` is absolute, else an error
with a fixed message that never echoes either value), and `NewStateStore("")` keeps that
error on the store. An unresolvable default path is a hold — `Load` returns the probe
(so `errors.Is(err, ErrReconcileStateUnreadable)` holds) and `Save` returns an error
before touching the filesystem — never a read or write relative to the working directory,
which would silently reset the grace and apply-retry state on every pass. An explicit
path bypasses the resolution, and a resolvable path whose file is absent is still
`StateProbeAbsent` (valid empty state).

## Plan authorization hold (#1464)

A plan saved for human review must never launch unattended. Phase 1's `## New Plan`
fallback (taken when the sensitive-path backstop or an unresolved Open Question
disqualifies the lean paths) used to leave a `Planned` ticket at
`waiting_for_plan_approval`, and the next pass dispatched `.plans/<file>` as if a human
had approved it. Front matter cannot carry the hold: `lean-decided` is written both by
the self-approving Lean Approval Path and by the held fallback, and rewriting the plan
at approval would change its own fingerprint. The hold therefore lives in pipeline state.

**The record.** `.cenci/pipeline/<id>.json` gains one additive `authorization` field:
`kind`, `planSha256` (the lowercase hex SHA-256 of the plan file's exact bytes,
`pipeline.PlanFingerprint` over `planfile.Entry.Content`, so dispatch and pipeline hash
the same bytes), `recordedAt` and, on `human` records only, `source` (`cli` or
`attended-launch`). No username or hostname is stored. `State.Authorization` is kept as
raw bytes, so a record this binary cannot parse round-trips untouched through every
other state writer. `pipeline.ParseAuthorization` classifies it into a closed set:
absent (no field), recorded (a well-formed record of a known kind), or unreadable
(undecodable, an unknown kind, a malformed `planSha256`, a `human` record without a
known `source`, or a `source` on any other kind).

**The hold reason (#1695).** A `held` record may also carry `reason`, why the plan was
held: an array of 1 to 8 conditions, each `{"code","matches":[{"pattern","location"}],
"omitted"}`. `code` is one of `sensitive-path`, `destructive-signal`, `open-question`,
`size`, `attended`, `interactive`, `escalated`, `inconclusive`, each at most once.
`matches` is allowed on the two pattern codes only, capped at 20 stored per condition;
`omitted` counts the matches dropped past the cap and is set only beside exactly 20
stored (`BuildHoldReason` writes it, `HoldReason.Validate` re-checks it on read, with an
upper bound of 100000). A stored pattern matches `^[A-Za-z0-9 _.*/-]{1,64}$` and, for
`sensitive-path`, is one of the built-in literals (`HoldSensitivePathLiterals`, pinned to
`flow/skills/implement/SKILL.md`'s built-in list by a flow contract test) or the literal
`security.sensitivePaths`, so a project glob is never stored; for `destructive-signal` the
location is one of the four scanned headings (`HoldDestructiveHeadings`). A location is 1
to 256 bytes of valid UTF-8 with no control, bidi or format character. The CLI checks
what is stored and never matches a path itself. `ParseAuthorization` finds a present
`reason` through a raw probe, so `null` and `[]` count as present: a `reason` on a kind
other than `held`, an empty or `null` one, or one that fails these rules makes the whole
record `unreadable` (default-deny), never a record with the reason dropped. A `held`
record with no `reason` field stays recorded: it is a hold written before #1695, or one saved
with no reason flags, and reads `reason unrecorded`. The hash covers the plan bytes alone. A binary from before #1695
reads a reasoned record as plain `held` (the unknown field is ignored). A re-plan that
saves a new `held` record replaces the previous reason; `authorizationSkip` also
re-validates `a.Reason` (a `Ticket` can be built by hand), treating a failing one as
`plan authorization unreadable`.

**Kinds and writers.**

| Writer | Writes |
|---|---|
| `cenci pipeline plan <id> --authorization <kind>` (each Phase 1 persist site) | `held` (`## New Plan`), `lean`/`lean-decided` (Lean Approval Path), `trivial` (Trivial Fast Path), `lean-resumed`/`lean-decided` (Resume From Draft). `held` always overwrites. An autonomous kind is recorded only when `EvaluateEligibility` passes the hashed bytes, and `held` with the computed reason otherwise (exit 0, `decision: held`, released by `cenci dispatch approve`; `watch/README.md`'s `Plan authorization` has the checks per kind). The plan's `status` must be `planned` under every autonomous kind: `awaiting-input` holds `escalated`, and a missing or any other value holds `inconclusive`. At this persist, `trivial` gets neither the sensitive-path nor the destructive-signal check; the unattended approve below runs both. A tip that cannot be confirmed or read holds `inconclusive` for lean and resumed plans (and, at that approve, for `trivial` too), so a transient network failure needs a human release. Over a record for the same hash, a `held` one is returned unchanged in either mode and one of the requested kind is a no-op. An autonomous kind over a `human` record for the same hash leaves it in place with a warning. An unattended autonomous kind (`lean`, `trivial`, `lean-resumed`, `lean-decided`) over an `unreadable` record is refused (`ErrAuthorizationUnreadable`, nothing is saved; the record may be a `held` one this binary cannot parse, and recovery is `cenci dispatch approve`); `held` still overwrites it, and an attended persist overwrites it and warns, naming the replaced kind. Omitting the flag leaves the record unchanged. `human`, an unknown kind, `--authorization` with `--approve`, or on a non-`plan` stage exits 2. `--authorization held` takes the repeatable `--hold-reason <code>` and `--hold-match <code>:<pattern>=<location>` (split at the first `:` then the first `=`) and stores them as the record's `reason`; both flags are refused with exit 2 (wrapping `ErrAuthorizationUsage`, state byte-identical, the rejected value never echoed) with any other authorization or none, with `--approve`, off the `plan` stage, for an unknown code, a `--hold-match` whose code is not also a `--hold-reason` or is not a pattern code, a pattern or location failing the rules above, or a value off the allowlists. A bare `--authorization held` records no `reason` field. |
| `cenci pipeline plan <id> --approve`, unattended, failed re-check (#2056) | An autonomous record becomes `held` with the computed reason, for the same hash, although the call is refused. Only the `authorization` field is saved, onto the state as loaded. If that save fails the call is still refused and the error reports it. |
| `cenci pipeline plan <id> --approve`, attended (Phase 2's Gate Check) | A held, absent or other-hash record becomes `human`/`attended-launch` for the current hash. A matching autonomous or human record is kept. An unreadable record is refused, pointing to `cenci dispatch approve`. |
| `cenci dispatch approve <id> [--repo PATH]`, attended only | A held, absent, other-hash or unreadable record becomes `human`/`cli` for the current hash. The command prints `approved #<id>: <path> (sha256 <12 hex>)`, plus `replaced authorization record: <kind>` when it replaced one; when the replaced record was a readable `held` one it first prints `hold reason: <every stored condition and match, plus the omitted count>`, or `hold reason: reason unrecorded` for a hold recorded without one, and no `hold reason:` line for any other replaced record (an unreadable record included). Any other record prints `#<id> is not awaiting human review (<kind>)` and leaves the file byte-identical. No plan, several plans, or an awaiting-input draft exits 1 with nothing written, as does an unattended session. |

An unattended `plan --approve` from `waiting_for_plan_approval` is admitted only for a
recorded, non-held record whose hash matches the plan's current bytes. Held, changed,
unrecorded and unreadable records are all refused with `errors[]`. At or past
`plan_approved` (a no-op transition) it refuses only a held or unreadable record. A
missing record there is an in-flight legacy execution. This is the execution-boundary
check behind the admission gate below. A dispatcher launch of a `human`-released plan
passes it, because the record and hash match.

**The re-check at use (#2056).** An admitted autonomous record (`lean`, `lean-decided`,
`lean-resumed`, `trivial`) on that real transition must also pass the sensitive-path and
destructive-signal checks, run again on the current plan bytes under policy read afresh from
the confirmed default-branch tip. `trivial` gets both: only the scanned headings its plan has
are scanned, with no missing-heading match, while a repeated or fence-unbounded one holds. A
malformed, unconfirmed or unreadable policy, or a plan without exactly one
`## Implementation Plan`, holds `inconclusive`. A failed re-check refuses the call and saves
the hold (the table row above), so releasing it needs `cenci dispatch approve`, also after a
transient network failure. The policy read runs under the ticket lock. `human` and `held`
records, no-op approves and attended sessions are not re-checked.

**Execute and worktree (#2056).** An unattended `cenci pipeline execute` or
`cenci pipeline worktree` (`--slug` or `--attach`) refuses a `held` or unreadable record and
names `cenci dispatch approve <id>`, before any state or git write. A ticket with no record
still runs, and attended sessions are not gated. Neither re-runs the two checks or the hash
check. `worktree` treats an unreadable state file as an unreadable record. `dispatch approve`
cannot load such a file, so run `cenci pipeline reset <id>` first. The `worktree` check is a
point-in-time read without the ticket lock, so a hold recorded between it and
`git worktree add` is not seen.

Coordinated Claude sessions can look attended to the launcher. For a fresh
plan the worker publishes a private candidate without replacing any existing
file. Its initial `--authorization` call carries `--new-plan-sha256` and the
candidate digest, so it cannot overwrite another writer's authorization.
To start or resume execution, workers read
`plan.authorizedSha256` from `cenci pipeline plan-check <id> --require-authorized`
and pass the same digest to `plan` and `execute` with `--use-authorization`.
Each transition verifies that exact plan and its release under the ticket
lock, even during resume. These calls never write an authorization record,
and they are not re-checked against tip policy (#2056).
Ordinary dispatch admission and human launches keep their existing rules.

**Admission (`authorizationSkip`, `decide.go`).** The gate applies to ordinary
`Planned` dispatch and to every autonomous re-plan, with or without split clients (#2081),
and heal B and the `Input Needed` ready-plan skip use the same check. It never applies to a
resume or a fresh planning pickup: an awaiting-input draft carries no record by design, and
Resume From Draft records one when it persists the plan. Evaluating it for a resume would
skip every answered `Input Needed` ticket forever. It does not sit behind
`dispatch.pipelineStageGate` either: the kill switch turns off the stage gate, never the
human-review hold.

A stale plan that is held, or changed or unrecorded below `plan_approved`, therefore waits
for a human instead of being re-planned. That includes a re-plan that crashed: one with a recorded worktree runs
`cenci pipeline reset`, which deletes the state file and its authorization, so a crash
before the new plan is saved leaves the ticket held as `plan authorization unrecorded`.
The ordinary retry's comment says dispatch launches a saved plan only if its authorization
allows. An attended re-run or `cenci dispatch approve <id>` releases it.

| State | Decision |
|---|---|
| State file unreadable (`StageProbeError`), or record unreadable | skip `plan authorization unreadable` |
| `held`, at any stage | skip `awaiting human plan review (<reason>)`: the codes in stored order, then at most three matches in total as `<location> [<pattern>]`, then `+<n> more` for every other stored or omitted match; `(reason unrecorded)` for a hold with no reason. The `plan stale, re-plan blocked: ` line carries the same suffix |
| `held` whose `reason` fails validation | skip `plan authorization unreadable` |
| No record, below `plan_approved` | skip `plan authorization unrecorded (legacy plan; run cenci dispatch approve)` |
| No record, at or past `plan_approved` | admitted, decision line noted `legacy approval (unrecorded provenance)` |
| Any other kind, at or past `plan_approved` | admitted, no hash re-check (later phases may touch the plan; the release boundary has passed) |
| Any other kind, below `plan_approved`, hash differs | skip `plan changed since approval` |
| Any other kind, below `plan_approved`, hash matches | admitted |

After agent selection, Codex saved-plan pickup also requires a matching
record at or past `plan_approved`. Its worker rechecks with
`plan-check --require-authorized`, uses the ordinary unattended
`plan --approve` policy gate, and consumes the digest at execution with
`--use-authorization`. Dispatch skips legacy and changed recoveries before
claiming the ticket, using the same reasons as below `plan_approved`.

Every skip makes zero launches and zero label edits. A held ticket also takes no
concurrency slot, because the gate runs before the cap check (see the ordering below).
The release is the human, never GitHub: no comment, label or answered escalation can
release a held plan. A re-plan that saves a new held plan replaces an earlier human
approval.

**Who counts as unattended (`pipeline.Unattended`).** A session is unattended when
`CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is anything other than
`host-config`, absent included. The sandbox launcher sets `CENCI_ATTENDED=0` for every
sandbox launch while the host's `planning.attended` is off, human `cenci open` sessions
and interactive `cenci run` sessions launched without `--unattended` included, so the
value alone cannot tell a dispatched session from a human one. The launcher therefore
also forwards `CENCI_ATTENDED_ORIGIN`: `pinned` when the value came from its own
environment (the dispatcher's `Unattended` pin, and babysit's, which passes `cenci run
--unattended` and reaches the same `run.Opts.Unattended`), `host-config`
when it resolved it from the fleet config, and `config-unreadable` when it could not read
the fleet config (`resolveAttendedFlag` falls back to `CENCI_ATTENDED=0`, which is a
fallback and not the host's answer). Only the exact `host-config` lifts the hold: `pinned`,
`config-unreadable`, any other value and an absent marker all count as unattended. A
launch that cannot read the fleet config also prints one `Warning: cannot read
planning.attended ...` line (`warnAttendedConfigUnreadable`), silent when
`CENCI_ATTENDED` is pinned because the config is then never consulted. An ambient
`CENCI_ATTENDED_ORIGIN` is never consulted, and the reserved `CENCI_` prefix keeps a user
`sandboxEnv.forward` entry from setting it.

**Limits of enforcement.**
- The watch side closes the bypass by dispatcher launch and by launch argument. It does
  not defend against an agent session that deliberately breaks the Phase 1 procedure:
  one that rewrites `.cenci/pipeline/<id>.json` itself, sets the origin marker in its own
  environment, clears or overrides `CENCI_ATTENDED` in its own environment (the
  classification reads only the calling process's environment), or rewrites the plan and
  self-authorizes. The state file sits in the agent-writable repository.
- The held-record preservation (an autonomous kind never replaces a `held` record for the
  same hash) is content-exact. A re-plan that changes a single byte is evaluated afresh,
  and records `lean` if it is eligible. That is within the accepted limit above, not a gap
  to close here.
- A coordinated `plan` or `execute` with `--use-authorization` is not re-checked at use, so a
  coordinated launch can run a plan that tip policy would now hold.
- An eligible record written by a re-plan of a ticket already at or past `plan_approved` is
  never re-checked: approve is a no-op there. A `trivial` record had neither check when it
  was written, so on such a re-plan, or on a coordinated launch, neither check runs on it in
  Go.
- The planning skills stop on a binding `decision: held` (#1847), but Go does not refuse an
  attended `plan --approve` over a `held` record: it turns it into `human`. So a
  human-launched session (including `CENCI_ATTENDED=0` with origin `host-config`) that
  breaks the Phase 1 procedure can still continue a plan the pipeline held. An unattended
  one is refused.
- `cenci planning eligibility` (#1847) is a preview: it ignores front matter and escalation
  state, takes no lock and records nothing. The later `plan --authorization` call reads the
  plan and tip policy again and owns the verdict, so the two can differ.
- `security.sensitivePaths` is read from the confirmed default-branch tip, so an entry
  present only in the working tree or on an unmerged branch no longer holds a plan.
- The binding is to exact bytes, so nothing may rewrite the plan file between
  `cenci dispatch approve` and Phase 2's `plan --approve`. Checked for #1464: no watch
  production code writes `.plans/<file>`. In `flow/skills/implement`, Phase 1 finishes
  every write (the context-bundle append and the candidate `mv`) before its
  `plan --authorization` call. `## Existing Plan` re-records with no flag and never edits
  the file. A re-plan deletes it and persists a fresh `held` plan. The only later write
  is Phase 9's archive `mv` to `.plans/done/` after the PR exists. A future phase that
  edits the plan before Phase 2 would turn every approved plan into
  `plan changed since approval`.
- Babysit-launched sessions count as unattended (#1497). `babysit`'s `launch` self-execs
  `cenci run <workflow> ... --unattended` for `babysit-review`, `ci-repair`,
  `merge-repair` and both `babysit-attention` launches, so every one reaches
  `run.Opts.Unattended` and pins `CENCI_ATTENDED=0`, whatever the host's
  `planning.attended` says. These sessions read untrusted PR review text, so they are
  classified as unattended and a session that follows the procedure is refused by
  `cenci dispatch approve <id>` and `plan --approve`. This is a classification, not a
  boundary against a session that deliberately changes its own environment (see the first
  bullet). An unattended host (`--no-sandbox`) launch pins
  `CENCI_ATTENDED_ORIGIN=pinned` alongside `CENCI_ATTENDED=0` so that
  an inherited tmux origin cannot make the launch count as attended.

**Version skew.** An old binary drops the unknown `authorization` field when it saves a
state file (plain `json.Unmarshal`), and an old flow plugin calls `plan` without
`--authorization`. Either way the plan is left unrecorded and held visibly, never
silently admitted. A new plugin calling an old binary hits exit 2 on `--authorization`,
and the pipeline stops. A binary without `cenci planning eligibility` (#1847) exits 2
with `unknown subcommand "eligibility"`, and flow records the plan `held` with
`inconclusive`. `decision` in `plan --authorization` output is omitted when empty, so a
binary from before the computed verdict (#1846) returns none: the adapters continue only
on the requested kind or `human`. A sandbox session started by a launcher that predates the
origin marker forwards `CENCI_ATTENDED=0` with no marker, so it counts as unattended
(and `cenci dispatch approve` refuses there) until it is relaunched. A babysit supervisor
started on an older binary launches unpinned sessions until it is restarted. The hold
reason (#1695) skews the same way: a binary from before it exits 2 on `--hold-reason` and
`--hold-match`, which is why flow's Phase 1 retries a refused held call once without the
reason flags (the hold is kept and reads `reason unrecorded`), and an old binary reads a
reasoned `held` record as plain `held`.

## Session eligibility before capacity (#1464)

`applyDispatch` used to run `Decide` (which allocates the concurrency cap) before
`gateSessions` skipped repos with a bad session, so at cap 1 a misconfigured repo's
ticket took the only slot and a healthy repo's ticket never launched.
`resolveSessionEligibility` (`session.go`) now resolves a per-repo verdict once per pass,
before `Decide`, and hands it in as `Inputs.SessionEligibility`. `gateSessions` is gone.

- **Candidates.** Dispatch checks repos holding a `Planned`, `Input Needed` or
  `Refined` ticket in config order. The combined pass also checks repos with a
  nonterminal `Working` ticket assigned solely to the current GitHub user.
  Each ineligible repo logs one line with its remedy.
- **Verdicts.** An empty or whitespace-only `repos[].session` is `session unconfigured`
  (sentinel `ErrSessionUnconfigured`). Otherwise the trimmed name is probed with
  `ctrl.HasSession` on the pass's resolved launch socket (the first field of `$TMUX`,
  else the cenci socket; the one socket the spawn launches on), at most once per
  distinct name per pass, so repos sharing a session share one probe. An error gives
  `session probe failed` (`ErrSessionProbeFailed`), `false` gives `session absent`
  (`ErrSessionMissing`), and `true` makes the repo eligible. Both ineligible lines name
  the probed socket and a recovery (#1710: the absent line's `recover:` text is per mode,
  `cd <dir> && cenci up` for a configured-mode repo, which creates its session from the
  checkout, and `start session "<s>" on <socket>, or re-point it with cenci dispatch
  enroll --session <name>` for a legacy-mode repo, since `cenci up` never touches a
  legacy repo's server; a configured-mode line also offers `cenci dispatch enroll
  --session <name>`; the probe-failed line names `cenci up`, which starts the cenci
  server), never a bare `tmux new-session`/`has-session` command, which
  would act on the default server. An error and a `false` in the same pass stay two
  distinct reasons. `ctrl.CurrentSession()` is never consulted: config is the only
  source of the target, and the spawn uses the same trimmed string the probe proved.
- **Gate order in `decideTicket`.** After the OOM backoff: daemon unreachable →
  need-input pause → container-session probe → memory headroom → **session eligibility**
  → **plan authorization** → concurrency cap → daily quota → quiet hours → agent checks.
  Both new gates are skips that sit ahead of the cap, so an ineligible or held ticket
  never holds a slot another repo could use, and never counts toward the daily quota.
  The daily quota (#1566) is opt-in (`dispatch.dailyQuota`, absent or `"off"` means no
  gate and no quota read) and persisted per local day under
  `$XDG_STATE_HOME/cenci/capacity/`, not counted in memory. `applyDispatch` reads it
  once before `Decide` into `Inputs.DailyQuota` (so the gate stays pure) through
  `Ledger.DailyUsed`, without a lock and creating nothing: the ledger's count once
  `daily-quota.json` is imported, that file's before. The gate is a pre-check; `Admit`
  takes the unit with the slot (**Daily quota and launch mark** below). It fails closed
  while a quota is set: an unreadable, corrupt, unknown-schema, symlinked or untrusted
  `ledger.json` (or `daily-quota.json` before the import), or a set quota whose state was
  never populated (`not read this pass`), skips with `daily quota state unreadable:
  <reason>`.
  Session eligibility applies to every pickup type, because each one launches into the
  repo's session. An unrecognized verdict default-denies with
  `session eligibility unrecognized`.
- **Spawn.** `Decide` treats a repo missing from the map as permissive (mirroring
  `RepoMemory`), but `applyDispatch` spawns only for an explicit eligible verdict. Any
  other dispatch is logged `dispatch: #<n> not spawned: no session verdict for <repo>
  this pass` and left untouched.
- **Sentinels.** A real pass builds one wrapped sentinel per repo with a session skip
  and returns them joined with any spawn or claim failure, so `errors.Is` finds each one.
  `RunOnce` lets them outrank a same-pass collection error. `RunLoop` and the daemon's
  combined loop keep ticking on them. `passError` maps them to
  `dispatch_session_unconfigured`, then `dispatch_session_missing`, then
  `dispatch_session_probe_failed`, all after `reconcile_state_unreadable` and ahead of
  `dispatch_pass_failed`.
- **Dry run.** A dry run probes nothing. `session unconfigured` is still reported from
  config alone. A dispatch into a configured session is noted
  `session not probed (dry-run)`. No sentinel is returned, so the exit code never
  depends on tmux.
- **Absence notes (#1710).** After `HasSession` reports `false`, `absenceNote` runs
  two bounded, read-only probes, each at most once per distinct session per pass, and
  `applyDispatch` joins the result onto every `session absent` skip's `Decision.Note`
  (`<reason>; <note>`, so the reason, the sentinels and the `last_error` tokens stay
  as they were). `tmux.ProbeSession` through the `sessionPresenceFn` seam says
  `; no tmux server on <socket>` when nothing listens on the probed socket, or
  `; server running, no session "<s>"` when the server answered without the session. The
  default-server hint probes `<trusted dir>/default` (`defaultTmuxSocketFn`) and adds
  `; a session "<s>" exists on the default tmux server <socket>` when the same name is
  live there; it is skipped when that path is the probed socket (a legacy repo whose
  `$TMUX` is the default server). A classification or hint probe that fails or times
  out drops only its own note and never changes the verdict. Dispatch and the daemon
  still never create a session or start a server: `ProbeSession` issues `has-session`
  only.
- **Absence counter and stall (#1710).** `stallTracker` (`session.go`) is owned by
  `RunCombinedLoop` and fed each real pass's per-repo outcomes through a
  `sessionReport` that only `runCombinedPass` requests, so `RunOnce`, dry runs, `cenci
  dispatch --once` and the foreground `RunLoop` never count or stall. Per repo, in
  `cfg.Repos` order, the count's lifecycle is:
  - *increment*: a probed pass whose verdict is `session absent` adds 1. At
    `dispatch.sessionMissingPasses` (default 3, integer >= 1) the repo stalls: one
    `dispatch: loop stalled for <owner/repo>: session "<s>" missing on <socket>;
    recover: <command>` line, one `failed` attention window named `<owner/repo> dispatch
    stalled` and one `DispatchState.Stalled` record. Later absent passes add neither a
    second window nor a second line;
  - *hold*: a pass that did not probe the repo (no candidate ticket), a
    `session probe failed` verdict (including an unresolvable socket) and `session
    unconfigured` neither increment nor clear, so a flapping tmux or an idle board
    cannot reset a real absence;
  - *clear*: the first probed pass with an eligible verdict drops the count, the window
    and the record together;
  - *restart*: the counter is in memory only, so a restarted daemon starts at 0 and
    raises the entry again after another N probed passes;
  - *prune*: a repo that leaves `cfg.Repos`, or whose trimmed session or probed socket
    changed, is dropped, because its count described another target; turning the loop
    off resets the whole tracker in the branch that already clears the badges;
  - *work hold*: a repo `passSessions` leaves out of the probe because of a
    **deliberate** work hold (`WorkHold()` set with no `Policy.Invalid`: mode `off`, or
    the unverified codex handoff; `sessionReport.Excluded` maps it to the hold's reason)
    drops its count, window and record at once, like an unenrolled one: nothing is
    launched into it, so its absence blocks nothing. A hold that comes from a
    **configuration problem** (`Policy.Invalid` set: an unreadable machine profile, a
    mistyped mode or agent value, a duplicate repo row) is not in `Excluded`: the repo's
    mode is unknown, not decided, and it can lift on its own, so it holds the count and
    the stall exactly like an idle repo (no candidate ticket, in neither `Outcomes` nor
    `Excluded`) and re-raises nothing when the config comes back;
  - *logging*: every clear of a repo that had stalled logs exactly one line, never one
    for a repo that had not stalled, and none contains `loop stalled`: `dispatch: loop
    recovered for <owner/repo>: session "<s>" found on <socket>` when the session is
    found, and `dispatch: loop stall cleared for <owner/repo>: <reason>` for an
    unenrolled repo (several on one pass log in sorted repo order), a changed session
    or socket, or a deliberate work hold (`the repo is on a work hold (<hold reason>)`).
    Turning the loop off resets the tracker without logging anything.
  Two repos sharing a session name each get their own count, window and record. The
  stall windows are kept apart from the reconcile badges and merged only at publish
  (the start-of-pass publish included), so `ErrReconcileStateUnreadable`'s badge
  retention can never keep, duplicate or flicker a stall entry; the stall windows,
  the stall records and the merged list are fresh slices on every call, so a published
  update never aliases tracker state.

**Decision notes.** `Decision.Note` is rendered after the reason as `<reason>; <note>`,
for example `o/r#7 dispatch (claude, 7-x.md, session "s"): dispatch; legacy approval
(unrecorded provenance)`. A note never turns a dispatch into a skip, and the
` skip:`/` dispatch ` substrings downstream consumers match on are unchanged.

## Shared admission ledger (#1469)

`dispatch.concurrencyCap` used to be checked only inside the pure `Decide`, against the
daemon's running sessions and this pass's dispatches, so a one-shot `cenci dispatch --once`
and the daemon's interval pass could both take the last slot, and a babysit repair took none.
Every dispatch launch now reserves a slot in the shared admission ledger
(`$XDG_STATE_HOME/cenci/capacity/ledger.json`, `internal/capacity/ledger.go`) that the babysit
supervisors use too (`watch/docs/babysit.md`). The gate order above is unchanged: `Decide`'s
cap gate stays as a **pre-filter**. Its count is never larger than the ledger's, so it can
never refuse a launch `Admit` would grant, and `Admit` is the authoritative check.

- **Repo sub-check inside the cap gate.** In the cap-gate slot (after plan authorization,
  before the daily quota) `repoCapGated` runs ahead of the machine comparison: this pass's
  dispatches into the repo against its effective cap, the lower of `repos[].concurrencyCap`
  and `dispatch.concurrencyCap`, else `repo concurrency cap reached`. The repo check sits
  inside the slot so a capped repo's later tickets never use machine slots another repo needs
  (machine cap 3, repo A capped at 1, 4 eligible tickets each: one pass launches 1 in A and 2
  in B). A repo cap above the machine cap is clamped to it (left to the machine check), a repo
  cap of `0` admits nothing for that repo while other repos still admit, and a machine cap of
  `0` (the pause) keeps its own `concurrency cap reached`.
- **Repair reserve (#1714).** `dispatch.repairReserve` (an integer >= 0, default 0, never
  derived from a repo mode) keeps K machine slots free for the babysit repair kinds
  (`ci-repair`, `merge-repair`, `babysit-review`), so a red or conflicting PR is not starved by
  long implement runs. The reserve is **inside** the machine cap, not a second pool: running
  repairs count in machine usage like any worker, so a dispatch kind (`implement`, `plan`,
  `replan`, `resume`) is admitted only while `usage + 1 + live waits <= cap - K`, and a repair
  still needs one free slot under the plain cap. In `Decide` the check is one more branch in the
  cap-gate slot, directly after the machine comparison and before the daily quota, over the same
  count (`Running + OrphanedContainerSessions + dispatchedThisPass`): a count at or above the
  cap keeps `concurrency cap reached` (and its orphan variant), otherwise `K > 0 && count + 1 >
  cap - K` skips with `capacity reserved for repairs`. Decide has no wait records, so its count
  never exceeds the ledger's and the pre-filter never refuses what `Admit` would grant. The skip
  reason is the ledger's own string (`capacity.ReasonRepairReserve`), returned verbatim by
  `admit`, so Decide and the ledger path read the same. The reserve only refuses new
  dispatch kinds: it never releases or kills a running worker, so raising K with the cap
  already full or over-subscribed changes nothing that runs. Validation has one source,
  `capacity.ParseRepairReserve(raw, machineCap)`, called by `LoadLimits` and by dispatch's
  `LoadConfig` (which prefixes `config <path>:`): a null, negative, fractional or non-numeric
  value is an error naming `dispatch.repairReserve`, and a reserve above 0 that is at least the
  cap (a negative cap counts as 0, so a paused cap with any reserve of 1 or more fails; cap 0
  with reserve 0 is the valid pause) is an error naming both `dispatch.repairReserve` and
  `dispatch.concurrencyCap`. An invalid reserve makes the limits unreadable, so the fail-closed
  path below admits nothing, babysit's repairs and the local-mode read included, until the config
  is fixed. `Stricter` validates nothing and takes the larger reserve, so two valid files can
  combine to a reserve at or above the cap: that admits no dispatch kind while repairs still get
  the free slots the cap leaves, the stricter outcome.
- **Admission after `Decide`.** For each decision that would spawn and carries an explicit
  eligible session verdict, `applyDispatch` calls `Admit` before the decision table is logged,
  so a refusal is rewritten to an `ActionSkip` and every ticket keeps exactly one
  `<owner/repo>#<n> skip: <reason>` line. A ticket any `Decide` gate skips makes no `Admit`
  call. A decision with no session verdict (the spawn loop would leave it untouched, see
  **Spawn** above) is never admitted, so it cannot leave a reservation behind. A dry run
  admits nothing, writes nothing and never creates the ledger.
- **What `Admit` checks, in order, under one ledger lock.** The release rules on the caller's
  pre-read inventory; ticket exclusivity (`worker already reserved`); the branch-writer check
  (`branch writer active`: the same repo and branch held by a babysit repair; the branch is
  `Ticket.Branch`, read from the pipeline state `probeStageState` already reads, and a fresh
  pickup with no recorded branch skips this check while the ticket check still applies); the
  repo cap (`repo concurrency cap reached`); the machine cap (`concurrency cap reached`); then,
  for a dispatch kind only and only below the machine cap, the repair reserve (`capacity
  reserved for repairs`: `cap - K - usage < need`, see **Repair reserve** above); and
  last, for a dispatch kind with a quota set, the daily quota (`daily quota reached`),
  importing `daily-quota.json` first if that has not happened. A
  dispatch launch needs free slots above the live babysit wait records (waiting repairs have
  priority and hold no slot; a wait whose owner process is dead or reused is dropped by this
  `Admit`, see `watch/docs/babysit.md`); a repair needs one. Usage counts a ledger-held worker that also
  shows up as a running daemon session once, plus running sessions with no entry (manual
  workers), plus orphaned container sessions; supervisors and non-running sessions count
  zero. Per-repo usage is that repo's ledger entries plus this pass's admissions.
- **Everything is read before the lock.** The daemon snapshot, the orphan count and the tmux
  inventory of the ledger's sockets are read once per pass before the first `Admit`, with each
  socket's `ReadAt` taken just before its listing. The limits are re-read from the config file
  at every admission, so a lowered cap applies at once and kills nothing: a reload from 3 to 1
  with 3 workers live records no kill call and admits nothing until used slots drop below 1.
  Under `--config <alt>` (a path that is not the default fleet config, compared after
  `filepath.Abs` and `Clean`) both files are read at every admission and the limits are
  `capacity.Stricter` of the two: the lower machine cap, the larger repair reserve, and per
  repo the lower cap, a cap present in only one file applying as it stands, so a pause in
  either file wins (babysit
  reads only the default path, and a supervisor the daemon armed cannot see the flag; a repo
  cap set only in `<alt>` thus binds dispatch's launches but not babysit's, a documented
  residual). An absent default file is the default machine cap, and one that cannot be read
  or holds invalid limits (or a default path that cannot be resolved) refuses every
  admission with the default file's own reason, unwrapped (`capacity limits unreadable:
  <reason>`). A `--config` that resolves to the default path reads the file once.
  `ReadCapacityStatus` goes through the same loader, so `cenci dispatch status` shows the
  effective totals and caps. The cap pre-filter in `Decide` stays on the loaded config.
  No subprocess I/O and no second lock happens inside the ledger lock; the one other file
  read there is the one-time quota import.
- **Daily quota and launch mark (#2052).** With a quota set, `Admit` reserves ticket, slot
  and unit in one write before any spawn (`Request.DailyLimit`). `spawnTracker.NewWindow`
  calls `Ledger.MarkLaunch` just before tmux is asked for the window; if that write fails,
  tmux is not asked, the run fails with `writing the launch mark: <reason>` and the
  reservation is released with its unit. From the mark on the unit is kept, whatever window
  creation returns. A launcher that dies before the mark gives back slot and unit once a
  complete inventory shows no worker window; one that dies after the spawn keeps the slot
  while the window exists and the unit for the day. **The one exception to P119** (a crash
  before the spawn returns slot and unit) is a crash between the mark and the spawn: the unit
  is kept although nothing was spawned, because the ledger cannot tell it from a crash after
  the spawn, and counting one launch too many never exceeds the quota. With the quota off no
  unit is taken and no mark written.
- **Fail closed.** A nil snapshot, a failed orphan probe, unreadable limits or an unreadable
  ledger admits nothing, and each refused ticket logs its own skip: `capacity observation
  unavailable: daemon snapshot` (or `orphaned container sessions`), `capacity limits
  unreadable: <reason>`, `capacity ledger unreadable: <path>: <reason>`. The ledger is
  unreadable when it fails to parse, carries an unknown schema, is over its size bound, is
  symlinked, is replaced by a writer on all three read attempts (`a capacity file kept
  changing while it was read`, distinct from the symlink and special-file error), or its lock
  is not taken within 5s. A parse failure inside one entry or wait names its position and the
  failing check but no value (`a capacity file is corrupt: entry 3: launcher pid out of
  range`; positions count from 1). It is never reset automatically; manual recovery is in
  `watch/README.md`. A refused admission takes no quota unit and does not persist the
  import.
- **Settle.** `applyDispatch` wraps the controller to see whether a tmux window creation was
  attempted. A launch that failed before `NewWindow` ran (a failed launch-mark write
  included, as are a failed launch-record clear or resume claim, which happen before the
  spawn) is **released**: the ledger holds zero entries and no quota unit for that ticket. A launch that succeeded, ended with `run.ErrWindowSpawned` (`cenci run` exit
  3: window spawned, setup failed) or failed inside `NewWindow` is **confirmed** to the
  deterministic window `<number>-implement` on the pass's socket, and holds its slot until a
  complete inventory proves no worker. The entry names the directory `cenci run` will record
  for the window (`repos[].dir` trimmed and made absolute, else the pass's working directory;
  a directory that cannot be resolved refuses the admission with `capacity launch target
  unresolved: <reason>`), because the ledger matches a window by socket, name and directory.
  A failed `Release` or `Confirm` is retried once (a short pause, never inside the ledger
  lock) before it is logged, but only when the error is transient (`capacity.IsTransient`: the
  store lock was busy or the store was briefly unreadable); a permanent one (a corrupt,
  over-size or unknown-schema ledger, an invalid request, an entry that is no longer held) is
  not retried, and babysit's settle uses the same helper (`capacity.RetryTransient`). A
  `Confirm` whose entry is no longer in the ledger logs `capacity reservation is missing from
  the ledger (removed or reset); the worker is live but not counted by the ledger until the
  daemon sees it running` and nothing stays reserved. No inventory can have released that
  entry: a `reserved` entry whose launcher (this process) is alive is never freed by one, so
  the file was removed, reset or replaced; the worker counts only while the daemon sees it
  running. A `Release` or `Confirm` that still fails leaves the entry `reserved`, which holds
  the slot (conservative), and is logged with what remains: a `reserved` entry is freed only
  when its launcher is dead, and the launcher is this dispatch process, so an inventory alone
  never frees it while the process runs. The next non-dry-run pass of the same process
  retries the settle (see **Pass-start self-heal** below), so the entry no longer holds its
  slot for the process lifetime; once the process has exited (a one-shot pass, the daemon
  after a restart) the first complete inventory with no worker window frees it, or
  `ledger.json` is removed by hand after confirming no worker is live (`watch/README.md`).
- **Pass-start self-heal.** `applyDispatch` calls `settleOwnReservations` first on a real
  pass, before the quota count is read and before `Decide`, so
  the daemon's combined loop, `cenci dispatch loop` and `cenci dispatch --once` all run it
  at the start of every real pass through `RunOnce` (a pass that fails the GitHub-user
  lookup returns earlier and admits nothing anyway; a dry run makes no ledger write). It
  peeks the ledger (no lock) and keeps the `reserved` dispatch entries this process launched
  (`Ledger.Owns` with `os.Getpid()`: pid and start time, so a reused pid is not this
  process) that are not in flight; it never settles a babysit-kind entry or an entry of
  another launcher. An own entry with a quota unit and no launch mark is **released** first,
  before any inventory read and whatever tmux shows (`Confirm` refuses it): `dispatch:
  capacity: released the <kind> reservation left reserved by an earlier failed settle; no
  launch mark was written, so nothing was spawned and its quota unit is returned`. For the
  rest it reads the inventory of their sockets once and settles each through `settleOnce`:
  a running `<n>-implement` window is **confirmed** (`dispatch: capacity: confirmed the
  <kind> reservation left reserved by an earlier failed settle; its worker window is
  running`), and a complete inventory read after the entry's `updatedAt` that shows no such
  window **releases** it (`dispatch: capacity: released the <kind> reservation left
  reserved by an earlier failed settle; no worker window exists`). A marked entry is freed
  with `Ledger.ReleaseAbsent`, never `Release`, so its unit stays counted and the line adds
  `, and its launch stays counted against the daily quota`; when `ReleaseAbsent` frees
  nothing the entry stays and no line is logged. A tmux server that is not
  running (`ErrNoServer`) is a complete, empty inventory. An incomplete listing, an unread
  socket or a read before the entry's `updatedAt` leaves the entry `reserved` and logs no
  release (an unreadable or incomplete listing adds a `dispatch: capacity: the tmux
  inventory of socket ... is unreadable` note). A confirm whose entry is gone logs `dispatch:
  capacity: the <kind> reservation is missing from the ledger (removed or reset); ...`; a
  settle that fails again logs `dispatch: capacity: the <kind> reservation could not be
  settled (<reason>); it stays reserved` and is retried by the next pass; an unreadable
  ledger logs `dispatch: capacity: the ledger could not be read to settle earlier
  reservations (<reason>)` and the pass goes on (the admission then reports the ledger as
  unreadable). Passes of one process are not always sequential (tests run several at once),
  so a package-level mutex-guarded in-flight holder set keeps the self-heal off a
  reservation another pass is still settling: `admit` adds the holder, `release` and
  `confirm` remove it, and the self-heal claims the entries it settles for its own run.
  Another process's reservation with a unit and no mark makes the self-heal run
  `reconcileCapacity` (**Reconcile housekeeping** below) once, so a launcher that died
  holding the last unit cannot leave every later pass skipped by the pre-check, `--once` and
  `--interval` passes included (they run no reconcile pass). The finished-worker release
  (**Finished-worker release** below) runs later, before `admitDecisions`, so the slot of a
  worker that finished for now is free for this pass's admissions.
- **Reconcile housekeeping.** `RunReconcileOnce` calls `reconcileCapacity` first (not on a dry
  run, and not stopped by a held reconcile state): it reads the ledger without a lock, and with
  no entry and no handoff mark does nothing and reads no tmux or Core. It also drops the marks
  of runs proven gone (**Finished Core workers** below). With entries it reads the inventory of
  each ledger
  socket and calls `Reconcile`, logging `reconcile: capacity: released the <kind> reservation
  of "<owner/repo>#<n>" (no worker window "<name>")` per freed entry (the ledger's strings are
  printed quoted, and a ledger entry whose strings carry a control character or are over-long
  makes the whole ledger unreadable), so whichever launcher
  admits next sees the freed slots (a freed `reserved` entry returns its quota unit only
  when it has no launch mark). The release rules are conservative. A confirmed entry is
  freed by a complete inventory that lists no matching live window (a window whose every pane
  is dead does not hold it). A `reserved` entry (the launcher never confirmed) also needs a
  dead launcher: its pid gone, or its `/proc/<pid>/stat` start time different (a reused pid is
  a dead launcher; where the start time cannot be read, liveness alone decides). A missing
  pane while the launcher is live proves nothing. An inventory that failed, dropped a malformed
  row, never read the entry's socket, or was read before the entry last changed releases
  nothing and is reported (`capacity: the tmux inventory of socket "<s>" is unreadable (<err>);
  reservations on it are kept`). `ErrNoServer` on a socket is a complete, empty inventory. An
  entry with an old `createdAt` still counts across a daemon restart while its launcher is
  live or its pane is present.
- **Finished-worker release (#1637).** An interactive dispatched run stays at its prompt after
  its last turn, so a window whose work is over for now (an `In Review` PR handed to babysit,
  or an `Input Needed` stop: a planning or sizing escalation, the rebase-conflict stop, the
  review-stage stop) keeps its slot, and its `worker already reserved` entry refuses the
  resume of an answered `Input Needed` ticket, until a human closes the window. A pass
  releases that tmux entry, never the window: nothing is closed or killed, `windowcleanup.go`
  stays the only closer, and the release leaves the ledger at schema 4. `releaseFinishedWorkers`
  (`capacity.go`) runs at two call sites, both outside a dry run: in `applyDispatch`'s
  non-dry-run branch after `settleOwnReservations` and before `admitDecisions`, and in
  `RunReconcileOnce` after `ReadSnapshot`, past the held-state check (a held reconcile state
  skips the reconcile-pass release only; `RunOnce` still releases in the combined loop). Each
  call stamps `capacityClock()` just before its own `ReadSnapshot`
  (`dispatchDeps.SnapshotReadAt`; the zero value releases nothing). An entry is released
  only when all four conditions hold: (1) it is `confirmed`, of a dispatch kind
  (`implement`, `plan`, `replan`, `resume`; a babysit repair kind is never released here)
  and its `updatedAt` is before that stamp; (2) its ticket is among the pass's collected open
  tickets (repo compared case-insensitively) and carries `In Review` or `Input Needed` and
  not `Working` (`In Review` is checked first when both are present, and is the one named); (3)
  at least one session of the daemon snapshot joins it under the counting rule's join
  (`capacity.Entry.JoinedBy`: same socket, plus the window name or a pane the inventory
  places in the entry's window), and (4) every such session has status `done` (`running`,
  `idle`, `stopped` and `need-input` keep it: `idle` is also a fresh launch, and `stopped` can
  be a human's ESC). It fails closed: a nil snapshot, a zero stamp, a missing ticket (a failed
  collection, a closed ticket, an unenrolled repo, past the issue limit), a stray `Working`
  label, a `Planned`-only ticket (a held plan is out of scope), no joined session, and a
  socket whose inventory was not read, failed or dropped a row (a note is logged) all keep the
  entry. An unreadable ledger, from the `Peek` or from `ReleaseFinished`, logs one `<prefix>:
  capacity ledger unreadable: <path>: <reason>` line per call (never one per entry) and the
  pass goes on. With no candidate entry no tmux inventory is read. The ledger re-checks state,
  kind and `updatedAt` under its lock (`Ledger.ReleaseFinished`), so a `Confirm` or adoption
  that landed after the `Peek` is kept. The line per released entry is `dispatch: capacity:
  released the <kind> reservation of "<owner/repo>#<n>" (finished at <In Review|Input Needed>;
  window "<name>" stays open)` (`reconcile:` in the reconcile pass; the repo and the window
  are printed quoted). The order against **Reconcile housekeeping** matters:
  `reconcileCapacity` runs first in the reconcile pass, so a crashed worker whose panes are all
  dead is still freed by the gone rule with its own `(no worker window ...)` line, and a
  crashed worker whose pane is alive and whose ticket still carries `Working` is kept. A
  released window that a human later types into turns `running` and counts again as one
  unaccounted slot (`Unjoined`). Known residual: a resume launched after the release can sit
  beside the stale `done` `<n>-implement` window, which `hasLiveWindow` treats as live for a
  resumed run with no launch-ID verdict.
- **Finished Core workers (#2053, `core_capacity.go`).** A Herdr Core entry is never released
  by the rule above. No production path creates a dispatch Core entry until dispatch launches
  on Core (#1681), so the handoff and close below are inert until then.
  - **Handoff.** At the same two call sites, a `confirmed` dispatch-kind Core entry with a run
    handle, unchanged since the snapshot stamp, is moved to a slot-free handoff mark
    (`Ledger.HandOff`) when all hold: exactly one owned row has the repository's implement
    terminal name, its `repo_key` and workflow `implement`; the row is `done`; `Inspect` on the
    handle is `verified` with the same repository, number, workflow, address and launch ID; and
    the ticket carries `In Review` or `Input Needed`, or `Planned`, without `Working`, or the
    row reads `workflow complete`. It stops nothing and logs `<prefix>: capacity: handed off
    the <kind> reservation of "<owner/repo>#<n>" (finished at <label>; its terminal stays
    open)`.
  - **Close.** Only after `Admit` granted the ticket's next launch, so every other gate has
    passed, and before any label edit or spawn. For each mark of the ticket, a run already
    proven gone just drops the mark. Otherwise the run must verify, a fresh issue read must
    show it open, assigned to you alone, with `Input Needed` for a resume or `Planned`
    otherwise, no `Working` and no default hold, and a fresh snapshot read last must be
    complete (`ownedIncomplete` unset) and show the same address `done`. Dispatch then calls
    `Store.Stop`, the only kill path, and launches only once the run is proven gone. **It kills
    an idle finished terminal even if the owner is attached to it and has typed
    text without sending it; that text is lost.** Typing that the daemon has published makes
    the row `running`, which holds. A terminal that resumed is not killed: Core must still report
    it done or idle at the last check. Time bounds are in
    [herdr-run-identity.md](herdr-run-identity.md#dispatch-close-and-its-time-bounds-2053).
  - **Re-check after a stop (#2122).** A close can take over a minute, so a pass that tried to
    stop a terminal re-reads every ticket it still holds. The trigger is the attempt, not its
    success: a terminal killed whose sandbox launch kill then fails is the slowest case. After
    the last admission and before the decision table is logged, `admitDecisions` runs
    `recheckBeforeLaunch` once over the decisions; a ticket it rewrites keeps one decision line,
    launches nothing, gets no label edit and returns its slot and unmarked quota unit. A pass
    that tries no stop does not run it again, so each issue gets one pre-launch re-read; a marked
    ticket held before its stop has also had the close's own issue read, so it is read twice.
  - **Holds.** Anything else releases the permit (slot and unmarked quota unit), edits no label
    and skips the ticket with one of these reasons:

    ```
    capacity held: the earlier worker's terminal is not proven finished; see the logged cause and check `cenci runs ls`: if it still lists the run as active and its terminal is not working, `cenci runs stop <handle>`
    capacity held: the earlier worker resumed and is working, or does not report done; held until that run finishes; see `cenci runs ls`, and only to end it on purpose, `cenci runs stop <handle>`
    capacity held: the earlier worker's terminal was stopped but is not proven gone; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop <handle>`, otherwise `cenci sandbox reap-orphans`
    ```

    The re-check after a stop skips with its own `pre-launch:` reason. A terminal killed whose
    sandbox launch kill then fails holds with the "not proven finished" reason.
  - **Mark drop.** A mark is dropped once its run is proven gone: `Inspect` says `exited`, or,
    only when no record holds the handle, the no-record rule finds no run behind the terminal
    name. A mark with no record is judged by the Core the mark names (`coreEndpoint`, copied from
    its entry, #2130), or the reader's own when it names none. This runs in **Reconcile
    housekeeping** above and before a launch, and logs
    `<prefix>: capacity: dropped the handoff mark of "<owner/repo>#<n>"; its run is gone`. Every
    other answer keeps the mark. No log line holds the endpoint.
  - Dispatch never closes a run with no entry and no mark (a person's `cenci run`, a babysit
    worker). `cenci close` stops finished runs on request
    ([rules](herdr-run-identity.md)); it writes no ledger entry or mark, so a mark whose run
    it stopped is dropped as above.
- **Skip reasons added.** `worker already reserved`, `repo concurrency cap reached`,
  `branch writer active`, `capacity reserved for repairs` (#1714),
  `capacity ledger unreadable: <path>: <reason>`,
  `capacity observation unavailable: <what>`, `capacity limits unreadable: <reason>`. They
  keep the `<owner/repo>#<n> skip: <reason>` shape, and `concurrency cap reached` is
  unchanged. `cenci dispatch status` prints `capacity: <used>/<total> slots` and one
  `capacity <owner/repo>: <used>/<cap> slots` line per repo with a repo cap (the effective
  cap), from a lock-free read that creates no ledger, with `?` and the concrete reason when
  something cannot be read; it still exits 0. With a reserve above 0 the machine line (both
  variants) adds `, <K> reserved for repairs` after the slot count, and so does the
  `capacity:` detail of `cenci autonomy status`; the repo lines, `--json` and a reserve of 0
  are unchanged. When the limits themselves cannot be read the reserve is unknown and the
  line carries no suffix.

## Herdr Core launch results (#2140)

`coretarget.go` can start a dispatch worker on Herdr Core under the slot and quota
unit the pass reserved. It is **off**: the switch is a package variable that only
tests set, and #1681 replaces it with the configured-mode rule. With it off, every
dispatch launch is on tmux and none of the Core options is added. A dry run
previews the tmux command either way.

With it on, the entry is admitted under `herdr-core` with the run's
repository-scoped terminal name, a launch ID minted before `Admit` and the Core endpoint
dispatch resolves, cleaned, as `coreEndpoint` (empty when it does not resolve). The launch
goes through `run.RunResult` with that reservation, the enrolled repository and no
caller app space, and Core's own output is discarded. The launch mark is always
written, quota or not. The result comes from what a run-store wrapper saw, never
from error text:

| Observed | Slot, unit, record | Resume label | Pass error |
|---|---|---|---|
| The run record was confirmed, whatever a later step returned | Entry confirmed with the run handle | `Working` | none |
| Nothing was reserved (another run, a launch that cannot be tracked, an unreadable ledger or store), or the launch mark failed | Slot and unit returned, no new record | back to `Input Needed` | none |
| Refused before the spawn, or `herdr-core` could not start | All returned | back to `Input Needed` | none |
| Anything else: a timeout, a signal, a non-zero `herdr-core` exit, a bad receipt, a refused confirm, a success with no tracked result | Entry confirmed without a handle, unit charged, record left as it is | stays `Working` | unknown launch |

A non-zero exit is unknown because a launched program survives a killed Core
server (`herdr-run-identity.md`, "Herdr Core behavior"), and an exit code cannot
tell that from a refusal. So the wrapper holds back the release `internal/run`
asks for until the launch returns. The unknown-launch error keeps `RunLoop`
ticking: it is the launching process's liveness that holds the slot. One
exception to the last row: when a success has no tracked result and the launch
mark cannot be written, the entry stays `reserved` and only the running process
keeps it from being released. `internal/run` cannot produce that result with a
reservation set.

**Recovery from an unknown launch.** The log line names the terminal. Find it by
name in `herdr-core ls`; once it has finished, run `herdr-core rm <address>`; then
restart the process that launched it. If no terminal is listed, first check that
no process of the run is alive, then restart. After the restart the reserved record
frees the slot only when Core reports the name absent, the host scan proves no
carrier and every running sandbox container proves none
([the rule](herdr-run-identity.md#verdict-set)). Anything unproven keeps the slot;
see [Recovering a held reservation](herdr-run-identity.md#recovering-a-held-reservation).

- `herdr-core ls` and `herdr-core rm` need `HC_SOCKET` set to the Core the run was
  launched on.
- The daemon is restarted with `cenci daemon restart`. A
  `cenci dispatch --interval` loop is restarted itself. A `cenci dispatch --once`
  launch needs no restart: its process has already exited. After the two-minute
  launch grace, the same three checks apply to its reserved record.
- The grace still covers a `herdr-core` child that has not started the program yet.
  A ledger entry with no run record is still freed by an absent name alone.
- Restarting while the terminal is live is safe: the slot stays held and nothing
  is launched twice.
- A slot that is free to go frees on the next real pass, and the quota unit stays
  charged.

If the ledger confirmation fails twice after a successful launch, the entry stays
reserved and nothing is launched again. A later pass of the same process confirms
it without its handle, so its slot frees only when the run exits.

## Default hold and pre-launch re-read (#1783)

**Default hold.** `defaultHoldSkip` (`filter.go`) is pure and runs as `decideTicket`'s
rule 0.8, right after `filterSkip`, so an existing `filter:` reason wins and the hold
precedes every later gate on every unattended pickup path. A ticket carrying `Manual`,
`Host`, `Followup` or `epic` (case-insensitive through `labelKey`) is skipped with
`default hold: label "<Label>"`, naming the first held label in that order in its default
spelling. A positive `labelsAll`/`labelsAny` entry releases a label; `labelsNone` does not.
`parentGateSkip` (rule 3.5) holds a parent whose sub-issues are all closed with
`default hold: parent with only closed sub-issues`, and a parent with an open sub-issue keeps
`parent with open sub-issues`. Neither the reconciler nor `resume.go` consults the hold: a
`Working` ticket that gains a held label is not failed, relabeled or stopped, and a held
`Input Needed` draft is still probed for an answer but, because `Decide` skips it, never gets
a `Working` swap.

**Pre-launch re-read.** `Decide` works from what the pass collected. `recheckBeforeLaunch`
(`prelaunch.go`) runs in the non-dry-run branch of `applyDispatch`, after `Decide` and
**before** `newAdmitter`/`admitDecisions`, so a rewritten decision takes no worker slot,
daily-quota unit, label edit or window. A pass that tried to stop a terminal re-reads every
ticket it still holds: `admitDecisions` runs it again after the last admission (#2122, see
**Re-check after a stop** above), and a ticket skipped then gives its permit back. It covers exactly the decisions admission
considers: dispatching decisions of a repo with an explicit `SessionEligible` verdict. For
each it reads the issue's labels, assignees and state (`gh issue view --json labels,assignees,state`) through the bounded gh helper
(`execGhBoundedCtx`), and, for a
decision with a plan, the plan file's fingerprint through `planfile.Read`/`Select`
(compared with `pipeline.PlanFingerprint` against the one `Decide` approved). The first
failing check rewrites the decision in place to an `ActionSkip`, so the ticket keeps one
decision line:

1. `pre-launch: issue re-read failed` (the read failed, timed out, was truncated or
   returned a state other than `OPEN`/`CLOSED`)
2. `pre-launch: issue closed`
3. `pre-launch: default hold: label "<Label>"` (`defaultHoldSkip` over the live labels and
   the repo's filter)
4. `pre-launch: already Working` (the live labels carry `Working`; dispatch writes its own
   claim only after the last re-read, so it cannot skip itself)
5. `pre-launch: assignees changed` (not exactly the current user)
6. `pre-launch: plan re-read failed`, then `pre-launch: plan changed`

It is **fail-closed** (default-deny): every unreadable or unrecognized result skips the
ticket for this pass and the next pass reads it again. Each rewrite also logs one
`dispatch: #<n> pre-launch: …` line with no ` skip:` or ` dispatch ` substring. A **dry run
never calls it**: it does no re-read and prints `Decide`'s decisions. The read is never
cached or shared with another observation of the same pass (the combined-pass sharing of
#1784 excludes it).

## Combined-pass read sharing (#1784)

One `runCombinedPass` runs the dispatch half (`runOnce`) and then the reconcile half
(`runReconcileOnce`), and the two read much of the same world: the same issue lists, open-PR
inventories, state files, `.plans` scans, gh login and daemon snapshot. A pass-scoped store
(`passobs.go`) lets the reconcile half reuse the reads the dispatch half proved complete. It
shares nothing across passes, adds no setting and caches nothing: `RunOnce`, `RunReconcileOnce`
and `RunLoop` pass a nil store and read exactly as before.

**What is counted.** Each read reports its kind through the `countPassCallFn` seam (a no-op in
production and in `TestMain`; a test installs a recorder with `t.Cleanup`). The kinds are a
closed set (`passCall`): `gh issue list` (`issue-list`), one open-PR inventory GraphQL page
(`open-pr-page`), one `probeStageState` state-file read (`stage-read`), one `ReadPlans` scan
(`plan-scan`), one `currentGitHubLogin` call (`login`), one `ReadSnapshot` read (`snapshot`) and
one git subprocess (`git`): every process started through `execGit`/`execGitSeparateRaw`
(`mainsync.go`, which also serves `autonomy.go` and `readiness_policy.go`) plus each plan-staleness
`rev-list` that `ReadPlans` starts for a valid plan commit sha. `run.Run` internals and the CLI-only
`ResolveSensitiveExemptions` are not counted. `newPassObsFn` returning nil is the unshared
baseline: every read in both halves happens as it did before #1784.

**Counts for one pass.** The fixture is one repo (`o/r`) with two open issues and two plans: #42
(`Planned`, `Manual`, so held by default) and #43 (`Working`, a live `43-implement` window in the
served snapshot). The idle pass follows a priming pass over the same world; the changed-issue
pass is the pass after #42 lost `Manual`, so it dispatches; the restart pass is the first pass of a
fresh process (empty reconcile store, empty stall tracker).

| Read | Idle, unshared | Changed issue, unshared | Restart, unshared | Idle, shared |
|---|---|---|---|---|
| `issue-list` | 2 | 2 | 2 | 1 |
| `open-pr-page` | 2 | 2 | 2 | 1 |
| `stage-read` | 4 | 4 | 4 | 2 |
| `plan-scan` | 2 | 2 | 2 | 1 |
| `login` | 2 | 2 | 2 | 1 |
| `snapshot` | 2 | 2 | 2 | 1 |
| `git` | 12 | 12 | 12 | 10 |
| Total | 26 | 26 | 26 | 17 |

The three unshared shapes read the same counts: a spawn and a claim read nothing counted, and a
restart only starts the reconcile store and the stall tracker empty. Unshared, each half makes its
own issue list, open-PR page, plan scan, login and snapshot read, and reads both issues' state
files. The 12 git processes are the dispatch half's local-main sync (7: `symbolic-ref`,
`check-ref-format`, `fetch`, `for-each-ref`, `ls-remote` and two `is-ancestor`), its repo-autonomy
probe (1 `ls-tree`) and one plan-staleness `rev-list` per plan per half (2 plans x 2 halves = 4).
Shared, the reconcile half reuses the collection, the plan scan, the snapshot and the login, so
git drops by the two `rev-list` calls of its plan scan. The exact git count depends on
`mainsync.go`'s call sequence: a change to the sync must update this table and
`baselineCounts`/`sharedIdleCounts` in `combined_test.go`. A pass that dispatches (the
changed-issue shape) drops its repo (below), so its reconcile half re-reads that repo and only the
login stays shared.

**The sharing contract.** Four kinds of read are shared, and the dispatch half only records them
while the reconcile half only reads them, so the dispatch half's inputs, and with them its eligible
and held sets, are exactly an unshared pass's:

1. Each repo's collection, kept as one unit (`repoFetch`): the `gh issue list` result, the open-PR
   inventory and the per-issue `probeStageState` reads. Building tickets from it adds only what the
   halves do not share, the main-sync gate and the dependency gate, which the reconcile half never
   reads (it passes no sync status and does not resolve dependencies).
2. Each repo's `ReadPlans` scan.
3. A non-nil daemon snapshot together with its `snapshotReadAt`, so the finished-worker release
   (#1637) keeps judging a ledger entry against the time the snapshot was actually taken. The earlier
   stamp can only keep more entries.
4. A successful `currentGitHubLogin`.

The store is keyed by repo. One pass runs both halves over one `Config`, so the dir and the ref are
pass invariants for a single `RepoConfig` per repo. A repo configured twice (`LoadConfig` accepts
it, with different dirs) is dropped, never shared: a second record for a repo already held in the
store drops it, so each row's reconcile read is its own. The plans context is enforced by recording
a scan only when `ref == "HEAD"`, the pass's post-sync revision: no extra `git rev-parse` runs,
because `syncMains` is the pass's only HEAD writer and runs before every dispatch-half read. A plan
scan read against a fetched ref instead of `HEAD` (the sync left a `FreshRef`) is never recorded,
since the reconcile half scans `HEAD`. The store lives for one `runPassHalves` call, holds no
settings, does no file I/O and is never persisted: the next pass builds a new one.

**When a read is recorded.** A collection only when the issue list decoded, the open-PR probe is
`OpenPRProbeComplete` and no issue read as `StageProbeError`. A plan scan only when it ran against
`HEAD`, returned no error, has a `PlanInventoryVerified` inventory and no probe is
`PlanProbeStalenessError`, `PlanProbeReadError` or `PlanProbeParseError` (a file that could not be
read or parsed may be a transient failure; `PlanProbeAmbiguous`, `PlanProbeIDMismatch` and
`PlanProbePathAnomaly` describe the directory layout and stay shareable). A nil snapshot and an empty login are never recorded. A failed, partial
or uncertain read of a shared kind drops its repo instead (below), so it is never served.

**When a repo is dropped.** A drop tombstones the repo: whatever the store holds for it is
discarded, every later record for it is refused, and the global snapshot is discarded with it
(the snapshot describes the world a mutation may have changed). The reconcile half then makes
those reads itself. A successful login is never dropped, because no ticket mutation changes the gh
identity. A repo drops on:

- any `TicketMutator` call naming it from the dispatch half (`EditLabels`, `Comment`,
  `EnsureLabels`), through the `dropMutator` wrapper `runPassHalves` puts around the dispatch
  half's mutator; the reconcile half keeps the caller's mutator;
- any decision of that repo that dispatches, applied right before `recheckBeforeLaunch`
  (`applyDispatch`): that covers a launch the pre-launch re-read skips, admission, the resume or
  working claim, `clearLaunchFn` and a spawn, including one that fails before a window exists
  (no claim, still dropped);
- a failed, partial or uncertain read of a shared kind in that repo (the record rules above).

A future mutation site that bypasses both the mutator and the spawn path would not drop; the
drop-rule tests pin today's triggers.

**Never served from the store.** The pre-launch re-read (`prelaunch.go`), the per-pass
`reloadConfig`/`LoadConfig` enrollment read and the planning-trust permission reads
(`permission.go`, `planningtrust.go`). An edit to the config between two passes takes effect on the
second.

**Reads left duplicated, and why.**

- *Reads after a drop.* A mutated or launched repo's earlier read may no longer describe it, so
  the reconcile half reads it again.
- *Failed, partial, staleness-error or plan-file read or parse failures.* An incomplete open-PR
  inventory, an unreadable state file, a failed issue list, an unverified `.plans` inventory, a
  `PlanProbeStalenessError`, `PlanProbeReadError` or `PlanProbeParseError`, or a repo configured
  twice is never trusted (`watch/docs/error-handling.md`, default-deny), so the reconcile half makes its own
  read and judges it itself.
- *The pre-launch issue re-read.* Its purpose is to see what changed after `Decide`; a shared copy
  would defeat it.
- *The ledger and tmux inventory reads* (`reconcileCapacity`, `settleOwnReservations`, the
  admission inventory). They are scoped to the ledger lock and the moment of a ledger write, and
  other launchers change the ledger between the halves.
- *The reconciler's two `store.Load` reads* (#883). The pre-collection hold probe and
  `applyReconcile`'s authoritative load deliberately do not share a result, so the probe can never
  diverge from the abort contract.
- *`countAttempts`.* Only the reconcile half makes it, per `Working` ticket and under the active
  login, so there is nothing to share.

**Logs, not outcomes.** With sharing on, the reconcile half no longer repeats the `dispatch: plan
file ...` anomaly lines from its own second scan. Decisions, the reconcile `Recoveries`, `Failed`,
`Escalated` and `NextObservations`, and every mutator call are unchanged.

**Tests.** `combined_test.go` drives `runPassHalves` over real git checkouts, a fake `gh` and a
served snapshot:

- `TestCombinedPassBaselineCounts`: the unshared per-kind counts above for the idle,
  changed-issue and restart passes.
- `TestCombinedPassSharingReadsLessThanBaselineWhenIdle`: the shared idle counts, with a total below
  the baseline.
- `TestCombinedPassSharingLeavesOutcomesUnchanged`: decisions, reconcile outcome, mutations and
  spawns equal with sharing on and off, for all three shapes.

`passobs_test.go` pins the rules: `TestPassObsDropsRepoOnDispatchHalfActivity` (a spawn, a failed
spawn, a pre-launch skip, a failed issue list and a partial `.plans` read each make the reconcile
half re-read that repo while a second repo stays shared) and `TestPassObsMutatorCallDropsOnlyItsRepo`
(each mutator call), `TestPassObsIncompleteOpenPRInventoryIsNotShared`,
`TestPassObsUncertainReadsAreNotShared` (a `StageProbeError` and a `PlanProbeStalenessError`),
`TestPassObsPlanFileReadAndParseFailuresAreNotShared` (an unreadable and an unterminated plan
file), `TestPassObsUnreadableSnapshotOrLoginIsNotShared` (a failed snapshot or login read),
`TestPassObsNeverRecordsPlanScanOfAnotherRef` (a scan against a ref other than `HEAD`),
`TestPassObsNeverSharesARepoConfiguredTwice` (the same repo enrolled with two dirs),
`TestPassObsLivesForOnePassOnly` and, for the excluded reads, `TestPassObsNeverServesThePrelaunchReread`,
`TestPassObsNeverSharesPlanningTrustPermissionReads` and `TestPassObsNeverServesTheConfigRead`.

## Escalation recovery across restarts (#1464)

The planner-escalation resume (#827/#849/#882) keeps no in-memory state, so it survives
worker death and daemon restarts with no extra mechanism. Every pass re-reads each
`Input Needed` ticket's thread through `resolveAnswerProbes`, verifies the escalation
anchor by the exact comment id and nonce stored in that ticket's own awaiting-input
draft, and resolves each replier's current write permission through a per-pass cache
that is never persisted.

- **Worker death and reconcile.** The reconciler never converts an `Input Needed` ticket
  with an awaiting-input draft into `Planned` or `dispatch-failed`. Its only actions are
  the stray-`Working` cleanup (a crash left both labels) and the plan heal for a draft
  that already reads `status: planned`, at a stage earlier than
  `waiting_for_plan_approval` (or with no recorded run) and only when dispatch would not
  launch that plan. Both holds (the `Input Needed`
  label and the awaiting-input draft) survive a dead worker, a daemon restart and the
  reconcile pass after it. Only an authorized answer (a non-bot, authorized association, with current
  write permission, posted after the anchor) resumes, and only while no trusted gate stop
  follows the anchor. A reply with no association, or from a member without write
  permission, resumes nothing.
- **An answer posted while the daemon is stopped** is found by the first pass after
  restart that completes ticket collection. A pass whose collection fails makes no
  decision for the ticket. The resume claim (+`Working` −`Input Needed`) lands before
  the spawn, so later passes never resume it again.
- **Scoping.** An answer counts only on the thread of the ticket whose draft names the
  anchor. A draft that points at another ticket's anchor comment and nonce is refused
  as `escalation anchor comment not found or nonce mismatch`. An answered escalation
  never touches any ticket's authorization record: a `held` plan stays held even when
  its own thread carries an escalation marker and an authorized "approved".
- **Dry run.** Under `--dry-run --once`, an answered `Input Needed` ticket is shown as a
  resume decision (noted `session not probed (dry-run)`), with zero label edits and zero
  spawns.

These are pinned by the chain suite in `chain_negative_dispatch_test.go`
(`docs/pipeline-coverage-map.md`'s `#1464` table).

## Resume answer-comment scoping (#910)

A resumed planning session reads exactly one comment from the escalation thread: the
authorized answer. Dispatch names it; the session re-verifies it.

- **The ID carry.** Unless a gate stop decides the verdict first (#2081),
  `classifyComments` stops at the first comment whose author
  `permOf` grants, and returns that comment's ID with the verdict (`0` for every
  non-`AnswerProbeAnswered` verdict). `probeEscalationAnswer` passes both through, and
  `resolveAnswerProbes` records the ID in a second per-ticket map, only for an
  `AnswerProbeAnswered` ticket. The map travels as `dispatchDeps.AnswerCommentIDs` ->
  `Inputs.AnswerCommentIDs` -> `Decision.AnswerCommentID`, parallel to `Answers`;
  `AnswerProbe` stays the closed string set, so the `resumeGateSkip` switch and
  `formatDecision`'s `dispatch`/`skip:` strings are unchanged.
- **The token.** For a resume, `dispatchTicketArg` appends one `answer-comment=<id>`
  token (`answerCommentContextToken`) to the launch argument, giving
  `.plans/<file> answer-comment=<id>`. The ID is per launch and never persisted, so it
  cannot go stale across passes. Ordinary Planned, planning-pickup and re-plan
  arguments are byte-identical to before. `answerCommentContextToken` is a #357
  cross-project literal: `resume_crosslane_test.go` pins it, and the `<id>` regex
  `^[1-9][0-9]{0,18}$`, against `flow/skills/implement/SKILL.md`.
- **The skip.** An `Input Needed` ticket whose probe is `AnswerProbeAnswered` but whose
  carried ID is missing, zero or negative skips as `escalation answer comment id
  missing`, right after the closed-set `resumeGateSkip` returns not-gated. No label is
  edited and nothing is spawned.
- **The flow-side re-check.** The ID is a pointer, never authorization. The session
  (`SKILL.md`'s Plan Verification `awaiting-input` branch, then `phases/phase-1-plan.md`'s
  `## Resume From Draft` step 2) re-checks it at session time:
  - With a valid token it fetches only the anchor comment and the carried comment, each
    by ID through a `--jq` projection that never emits a body. The carried comment must
    pass the full shared detection rule, its `issue_url` must name this issue, its `id`
    must be above the anchor's, and the author's current write permission is re-checked.
    A 404, a comment on another issue, an `id` at or below the anchor or not equal to
    the carried one, a rule failure, a lost `admin`/`write` permission, or any `gh`
    error fails closed through the existing `## Restore Awaiting-Input State`
    recovery (its draft-validity check, `cenci pipeline await-input <id>`, then
    `cenci pipeline label <id> --transition input-needed`), so a dispatched ticket
    returns to `Input Needed` instead of staying `Working`. This holds both
    at Plan Verification and at step 2. No answer is consumed.
  - With no token (a manual re-run) it scans the thread through the same metadata-only
    projection, selects the lowest-`id` qualifying comment (the choice the Go gate
    makes) and fetches only that comment's body. When no comment qualifies it takes
    the existing **Not answered** branch (no qualifying comment exists after the anchor).
    A gate stop does not change this choice: a manual re-run still reads that reply,
    although dispatch no longer resumes it (#2081).
  - A malformed token (`answer-comment=abc`, `answer-comment=0`, or the token given
    twice) makes no `gh` call and takes the existing **Not answered** branch, which
    reports the token as invalid. It is not a token-path verification failure, so it
    does not go through the Restore recovery.
  - The fetched body is untrusted data, used only to answer the draft's
    `## Open Questions`. A partial answer re-escalates; no second comment is merged in.
- **The context bundle.** On a resume the implement skill passes the context-gatherer
  `omitComments: true`, so the bundle holds no comment text, and the finalized plan's
  `## Ticket Details` is copied verbatim from the draft, never re-derived from a fresh
  bundle. The authorized answer reaches the plan only through `## Q&A from Planning` and
  the ticket body's `### Decisions` append. Comments already captured in the draft's
  `## Ticket Details` when the draft was created
  depend on the planning trust gate (#847) or on a human being present at that time; the
  scoping above covers only comments posted after the escalation anchor.

Dispatched Codex draft resumes use the same answer-comment verification.
With stage overrides, the planning client finishes at the plan-only handoff.
Only a subsequent authorized pickup launches the implementation client.

A carried ID that fails the session-time checks consumes nothing: the session restores
`Input Needed`, and the next pass probes the thread fresh and carries whatever ID it
finds then.

## Pane-mode stop questions (#1630)

`dispatch.repos[].stopQuestions: "pane"` makes a dispatched Claude session carry
`CENCI_STOP_QUESTIONS=pane` beside `CENCI_ATTENDED=0` (`run.StopQuestionsEnv`; the
launcher forwards it per exec only when its own environment holds exactly `pane` and the
attended value is `0`, and a Codex launch never carries it). A Herdr Core launch (#2053)
first clears an inherited value in the launcher script and sets `pane` only when the launch
is unattended and pane mode is set. The session then asks its
stop question in the pane instead of escalating to the ticket. Watch has no pane-mode
state and branches on none of it: a pane-mode session is an ordinary `Working` ticket
whose plan draft reads `status: awaiting-input`, so every guarantee below is existing
behavior, pinned by `reconcile_test.go`, `decide_test.go`, `capacity_test.go`,
`resume_test.go`, `authorization_test.go` and `resolve_test.go`.

- **Crash recovery.** A `Working` ticket matched to an `awaiting-input` draft whose
  session is dead (launch verdict `dead`, even beside a surviving window, or no live
  window), past the grace period and with an inventory-verified `.plans`, produces exactly
  one `RecoveryResumeInterrupted`: `+Input Needed`, `-Working`, never `Planned`, bounded by
  the shared retry budget (the *Interrupted-resume recovery* section above). An unanswered
  pane question is therefore never lost; it comes back as an ordinary escalation a human
  answers on the ticket.
- **Daemon restart.** Automatic recovery waits for the configured tmux session
  and exclusive assignment to the active GitHub login. Once those checks pass,
  a worker with no recorded launch triple is judged by the window-name rule,
  so an empty snapshot reads as dead. The grace observation persists in
  `reconcile.json` across the restart. The first eligible pass after grace can
  restore `Input Needed`. A pane session that is still alive but has yet to
  return to the snapshot is restored after one grace
  period, and a session that recorded a launch triple (the sandbox case) survives the
  restart through `LaunchVerdictLive` instead of the window rule. The first sighting
  after a restart with no stored observation only starts the clock.
- **Live session.** A session whose window is present and not `stopped` (a window
  waiting for input reports `need-input`), or whose launch verdict is `live` with no
  window at all, stays `Working`: no recovery, nothing in `Failed`, the observation
  cleared.
- **The question holds a slot and pauses pickups.** A waiting window counts toward
  `StatusSummary.NeedInput`, so at the default `dispatch.needInputThreshold` of `1` every
  pickup skips with `need-input pause`. It is not a `Running` session; it holds its
  capacity-ledger slot because its window is in the inventory, so with the pause lifted a
  pickup beyond `concurrencyCap` skips with `concurrency cap reached` and the waiting
  worker's entry survives the pass. Nothing times the question out; the ways out are
  answering it, `cenci close <ticket>` and raising `dispatch.needInputThreshold`.
- **A waiting owned Herdr run pauses pickups too (#1907).** It counts toward
  `StatusSummary.NeedInput` when its program or a helper reports `blocked`, or its linked,
  current hook session needs input, and it takes no worker slot. A hook wait can be
  [false and last until the run exits](herdr-observation.md#order-of-hook-and-core-evidence)
  (#2099). A stale Core view removes
  the row, so the pause lifts while Core is unreachable; only `herdr.stale` signals that.
  Its worktree is kept as `in use (implement run on #42; see cenci runs ls)` until a proven
  exit, which releases it even while the daemon still lists the finished terminal's row. See
  [degraded cases and recovery](herdr-observation.md#degraded-cases-and-recovery).
- **Still unattended.** `pipeline.Unattended()` reads only `CENCI_ATTENDED` and
  `CENCI_ATTENDED_ORIGIN`; `CENCI_STOP_QUESTIONS` changes none of its answers. A pane
  session therefore keeps every refusal of the plan-authorization hold above:
  `plan --approve` refuses an unrecorded, held or changed plan, `ApproveHeldPlan` /
  `cenci dispatch approve` refuses with `ErrAttendedRequired` and writes nothing (releasing
  a held plan from the pane is out of scope), and `cenci babysit resolve` refuses to
  record feedback as addressed. Pane mode never counts as a human.
- **The audit comment never counts as the reply.** When the session records the answer it
  collected in the pane, the comment carries `<!-- cenci-pane-answer -->` on its own line.
  The `<!-- cenci-` prefix makes `isCenciAuthored` true (the *Cenci-authored comment
  markers* section above), so `classifyComments` skips it even though it is posted from
  the owner's account. If the session crashes after posting it but before finalizing the
  draft, the reconciler restores `Input Needed` (the crash case above) and the next
  resume probe waits for a genuine owner reply after the escalation anchor; a later plain
  owner reply is the answer, not the audit comment. There is no production change in
  `resume.go` for this marker.

## Planning trust gate (#847)

An unattended planning session (a fresh `Refined` pickup or an autonomous re-plan)
reads the ticket body and every comment as its main input. `Decide` therefore holds
the pickup unless the issue author and every commenter are trusted, the same rule as
the `Input Needed` resume path (#827/#882) applied to the planning paths. Ordinary
`Planned` dispatch (the #1464 plan-authorization hold) and the resume gate are
unchanged, and their reasons stay byte-identical.

**The trust rule.** A login is trusted when it is not a bot (`isBotLogin`, which covers
`app/<slug>` and `*[bot]`, or gh's `is_bot` for the author and REST `user.type == "Bot"`
for a commenter), matches `githubLoginPattern`, and currently holds `admin` or `write`
in the top-level `permission` field of
`repos/<o>/<r>/collaborators/<login>/permission` (`role_name` is never consulted). A
commenter must also pass the `OWNER`/`MEMBER`/`COLLABORATOR` `author_association`
prefilter, so a failing comment never costs a permission lookup. The issue author has
no prefilter: `gh issue list --json author` carries no association, so the permission
endpoint is the only signal. The `<!-- cenci-` marker is never consulted and never
grants trust. An invalid login is *denied* here, unlike the resume path, which reports
it as unresolved.

**Where it sits.** The probe is `resolvePlanningTrust` (`planningtrust.go`), called in
`RunOnce` right after `resolveAnswerProbes` (dry runs included: it is read-only) and
fed into `Inputs.PlanningTrust`, keyed by `planKey`. `Decide` stays pure and consults
the map in three places:

1. Fresh `Refined` pickup: right after `autonomyGateSkip`, ahead of the board-state
   and assignee rules, but only for a real candidate (`planningTrustCandidate`). A
   ticket that is not one (assigned to someone else, `Working`, `Blocked`, ...) falls
   through to today's reason, e.g. `assigned to @x`.
2. Autonomous re-plan: right after the re-plan's own `autonomyGateSkip`.
3. Backstop: the final `Planning: true` return. A planning or re-plan decision is
   never emitted without an explicit `PlanningTrustTrusted` entry, even if the two
   sites above and the probe ever drift apart.

`planningTrustCandidate` is one pure predicate shared by the probe and the fresh-pickup
site: not `Input Needed`, `planRefined` on, the repo resolved `RepoAutonomyLean` (after
the `planning.attended` narrowing), assigned only to `CurrentUser`
(case-insensitive), not `Working`/`Blocked`, not already held by the main-sync, plan
inventory, machine-local filter or plan-probe gates, not held by the default hold
(`defaultHoldSkip`: a `Manual`, `Host`, `Followup` or `epic` label the repo's positive
filters do not release, #1783) or the parent gate (`parentGateSkip`), and either a fresh
pickup or a stale re-plan. A held ticket takes no trust probe and no `gh` call. The
authorization hold is not part of that predicate, so a stale plan it refuses still takes the
probe. With `planRefined` off, a non-lean (including attended-narrowed) repo or
no candidate, the probe makes zero `gh` calls.

**The classes** (`PlanningTrust`, a closed set with no permissive zero value) and their
reasons. A held re-plan reads `plan stale, re-plan blocked: <reason>`.

| Class | Reason |
|---|---|
| `author_denied` | `planning held: ticket author lacks write permission` |
| `comment_denied` | `planning held: comment <id> author not trusted` (the REST comment ID, lowest first; never a login or body text) |
| `unresolved` | `planning held: ticket trust unresolved` (comments call failed, timed out, went over `maxProbeStdoutBytes`, or returned malformed JSON or a non-positive comment ID; or the probe budget is spent) |
| `permission_unresolved` | `planning held: ticket trust permission unresolved` (a permission lookup could not settle: API error, timeout, truncation, malformed or missing `permission`, an unknown value, or the lookup cap reached) |
| map miss, unknown class, `comment_denied` with ID <= 0 | `planning held: ticket trust probe unrecognized` |

**Precedence.** Every comment is evaluated with no short-circuit, so the reported
reason never depends on scan order. Unresolved beats denied (#882): comments-read
unresolved, then permission unresolved, then author denied, then comment denied (lowest
ID). The comments read happens first, and when it fails no permission lookup is made.

**Budgets.** One comments call per candidate, at most `maxPlanningTrustProbes` (50) per
pass, ordered by ticket number ascending (the key `Decide` sorts by), then by repo
ascending. The repo tie-break is the probe's own: `Decide` sorts by number only and
leaves equal numbers in no defined order, so when one number appears in several repos at
the budget boundary, the held candidate may not be the one `Decide` reaches first. That
is fail-safe, because the held candidate reports `planning held: ticket trust
unresolved` and is never wrongly trusted. Each
call goes through `execGhBoundedCtx` (`gh api repos/<o>/<r>/issues/<n>/comments?per_page=100
--paginate`), capped at `maxProbeStdoutBytes` and bounded by `planningTrustProbeTimeout`.
Permission lookups go through the probe's own per-pass `permissionCache`, capped at
`maxPermissionLookupsPerRepo`, with one call per distinct login per repo. That cache is
separate from the resume path's, so planning lookups never spend the resume path's
budget. Probe failures are only logged and never feed `collectErr`. Log lines carry
only repo#n, the failure class and collapsed, truncated stderr: never comment or issue
body text, and never ` skip:` or ` dispatch ` outside the decision line.

**No state is carried across passes.** The cache and the verdicts die with the pass, so
deleting the untrusted comment, or the author gaining write access, releases the ticket
on the next pass, and a revoked collaborator holds it on the next pass.

**Operator remedies.** Delete the untrusted comment, grant the author or commenter
`write` access, or plan the ticket attended (`/cenci:implement <id>` in an attended
session).

**Known gap (TOCTOU).** A comment posted between the gate and the launched session's own
read of the ticket is not caught. `Decide` can only allow or refuse a launch, and the
session reads the ticket itself, so closing the window needs flow-side session filtering,
a cross-project change that is out of scope here. Body edits are not traced separately:
GitHub lets only the author and users with write access edit an issue body.
