# Observing Herdr Core

Watch can read the agent programs visible to one running Herdr Desktop/Core
session, including connected machines. Desktop owns the machine connections
and logins. Use the same OS account and Core session as Desktop. Discovery
uses `HC_SOCKET` when explicitly set, otherwise the running session's published
`core.lock` socket or the normal runtime path for `HC_SESSION` (default
`default`). Only the daemon needs that environment. The observer never starts
a server, logs in, attaches to a terminal or creates a network listener.

## Evidence and limits

The [v0.1.23 event stream](https://github.com/herdrdev/herdr-core/blob/v0.1.23/schema/README.md#events)
starts with a full `events.subscribe` snapshot. Watch tracks one sequence for
all machines. It ignores overlap, replaces the snapshot on `missed` and starts
over on a gap, invalid frame, heartbeat mismatch or 35 seconds without live
evidence. The wall clock check also covers waking from sleep. After an outage
the previous view becomes stale. Retries back off from one to 30 seconds.

Every five seconds Watch checks `machine.list` on the local socket because
link state can change without a terminal event. It renews the subscription
when a machine joins, changes identity or disappears and at least every five
minutes. After an outage, a connected transport can still have old terminal
data. Neither a subscription renewal nor a `missed` notification identifies
which peer refreshed. Watch shows returning peers with retained programs as
`connecting` until it can confirm their records.

On reconnect only, one asynchronous `terminal.list` checks all returning
peers over Core's existing connections. A peer's identity and terminal data
must agree with the stream before its rows become current. A slow or missing
reply leaves the affected rows stale. This check times out after four seconds
and retries with backoff up to 30 seconds. Local updates continue throughout.
Watch keeps offline locators separate from the stream, so an empty mirror
clears them when the machine returns. A new Core identity or a reused alias
cannot inherit another machine's cached rows.

One reader publishes the latest complete state to a single buffered slot,
coalescing bursts over 50 ms. Ordinary display reads never call a CLI. The
decoder caps individual frames at 8 MiB, machines at 1,024 remote entries,
terminals at 4,096 and helper records at 256 per terminal and 8,192 in total.
Malformed or oversized snapshots trigger recovery. There is no transcript,
screen, argument, working directory, SSH target or error text in the view.

A program can clear its report, finish a turn, lose its holder or restart
in a retained terminal. These are separate events. The `reported` bit only
says there was a past report. An agent's `done` state describes a turn.
No report, title, display label, machine alias, address or helper identity
proves local ownership, workflow success or permission to act. Operational
callers still use their own launch checks and the bounded single-terminal
`herdr.Probe`.

## One subscription

The daemon makes the only `herdr.Observe` call (`internal/daemon/daemon.go`).
Status, widgets and menus read the daemon's snapshot (`projectHerdr`), so no
terminal, widget or menu starts a subprocess, a poll or a second subscription.
A viewer has no launch or mutation rights: the observer sends only `hello`,
`machine.list`, `events.subscribe` and `terminal.list`.
`TestObserveSingleSubscriptionServesReads` pins this. The reaper's
`herdr.LiveLaunches` sweep keeps its own bounded snapshot, once per sweep.

## Binding to a verified launch

`herdr.Bind(view, address, identity, epoch)` is pure. It judges the one terminal
observed at `address` against an identity the caller verified through
`herdr.Inspect` (#1678), and returns a `Binding` of three closed sets and a
turn count. Each set has an `unknown` zero value and a `String()` that reads
`unknown` for anything outside it. None has a value meaning merged, safe to
terminate or workflow succeeded.

- Program: `unknown`, `none`, `cleared`, `working`, `blocked`, `idle`, `done`,
  `failed`. A live terminal that reported once and cleared its status is
  `cleared`. A terminal that never reported, or is not live, is `none`. A Core
  report state of `error` is `failed`, and any unrecognized state is `unknown`.
  `Turn` is separate, and `done` describes a turn, not the process.
- Lifecycle: `unknown`, `live`, `lost`, `finished`, `restarted`, `replaced`,
  `removed`. Another `created_ms` or name at the address is `replaced`. A live
  terminal with another pid is `restarted`. No row is `removed`. The pid is
  compared only while the terminal is live.
- Verdict: `unknown`, `bound`, `reverify`, `degraded`, `refused`.

The verdict is the first rule that applies:

1. A remote address (it contains `/`) or an invalid locator is `refused`, even
   when every other field matches.
2. An incomplete identity (a zero address, name, `created_ms` or pid) is
   `unknown`.
3. An identity for another address is `refused`: nothing verified this
   terminal, whatever its labels say.
4. A stale observation is `degraded`, with the last observed lifecycle.
5. Epoch 0, never subscribed, is `unknown`. It has no terminals, so it carries
   no lifecycle, program or turn (an empty map is not evidence of `removed`),
   and a stale one is `degraded` with none either.
6. A verification stamped with another epoch, older or newer, is `reverify`.
7. A lifecycle of `restarted`, `replaced` or `removed` is `unknown` with that
   lifecycle stated.
8. Otherwise `bound`. A `lost` or `finished` terminal stays `bound`, because
   its lifecycle already says the launch is over.

`refused` is only for remote, unrelated or unverified terminals. The program
and turn of a restarted, replaced or removed row, and of a `refused` or
`unknown` identity, are not reported: another process's report is not this
launch's. Labels, title, template and program status never decide a verdict.
Restart detection compares the pid, and the pid is compared as a full-width
integer, never narrowed to 32 bits. A restarted process that gets the same pid
back is therefore invisible to `Bind`, so the caller must also re-check the
process start time (`refinerun.SameProcess`) before acting on `bound`. `Identity.Instance` is not compared: the caller's own #1678
verification owns it.

`Observation.Epoch` counts from 1 per observer and advances on every
successful `events.subscribe`: a reconnect, the five minute resync and a change
of the peer set all count. It is meaningful only within one observer, so never
persist it or compare it across daemon restarts. `Bind` takes a bare epoch, so
stamp the observation's current `Epoch` first, then run the verification read
(`herdr.Inspect`), then call `Bind` with that stamp. A reconnect in between
then leaves the stamp older than the read, which `Bind` answers with
`reverify`. Stamping after the read could bind across a reconnect. After a
`reverify`, verify again with a new stamp.

## Owned runs in the daemon

`internal/daemon/herdrowned.go` is the one caller of `Bind` (#1907). It joins the
launch records of `cenci run` to the observation and publishes one `windows` entry
per bound run (`owned`, `owned_status`, `workflow`, `model`, `repo_key`), counted in
`summary`. A terminal without a verified record stays display-only.

The order is fixed: stamp the epoch, verify the records off the event loop
(`refinerun.Store.OwnedAt`), bind on the loop, re-check the start time off the
loop, publish. One pass is in flight at a time, bounded at 60 seconds.

- A new epoch verifies every record whose local terminal is present with the
  recorded name and `created_ms`, once. Within an epoch only a new terminal that has
  reported, or that a hook hint names, is looked up. Snapshot reads verify nothing.
- A pass that failed, timed out or met an unreadable record is repeated after 10
  seconds at the earliest, a run its launcher has not confirmed yet after one. The
  next observation, hook event or sweep tick starts it.
- The start time is checked only before a new or changed live status is published.
- **Resync hold.** A published row stays unchanged while a new epoch is verified,
  or waiting runs would leave `need_input` every five minutes. A stale view, a
  failed pass or a terminal that is gone or replaced removes it.

**Missing runs.** The snapshot key `ownedIncomplete` says owned runs may be
missing from `windows`. It is omitted when false, and it carries no error text,
which stays in the daemon log.

- Set by an applied verification when the record store failed, the pass timed out,
  or a record was unreadable or changed during the check. A pass from an earlier
  epoch is discarded and leaves it unchanged.
- Cleared by a complete check of a new epoch (a reconnect or the five minute
  resync): a later check of the same epoch looks only at other terminals, so it
  keeps the key. The exception is a whole check that failed on a new epoch (the
  store failed or the pass timed out, with no rows): it is retried, and a complete
  retry may clear the key. A record that stays unreadable sets the key again. It
  is also cleared by a current view (epoch above 0, not stale) with no local
  terminal: an owned run needs one, and no check would run to clear it.
- Not covered, so an absent key does not prove the list is complete: before the
  first check, a daemon inside a sandbox, an older daemon, a stale view (which
  starts no new check and does not by itself change the key), a record that was
  read but not verified, a failed or timed-out start check (the record was read;
  the entry is left out until a later start check confirms its process), records
  of an older schema, and owned entries dropped from an over-long snapshot line.

The status is the first row that applies:

| Evidence | `owned_status` | `status` |
|---|---|---|
| not `bound`, or the start check failed | `unknown` | not published |
| `lost` or `finished` after `turn complete` or `failed` | unchanged | `done` or `failed` |
| `finished` after `interrupted` | unchanged | `stopped` |
| `lost` after `interrupted` | unchanged | `unknown` |
| `lost` or `finished` while working or waiting | `interrupted` | `stopped` |
| `lost` or `finished` otherwise | `unknown` | `unknown` |
| program `failed` | `failed` | `failed` |
| program or helper `blocked`, or the hook needs input | `waiting for input` | `need-input` |
| program or helper `working`, or active background tasks | `working` | `running` |
| hook stopped | `interrupted` | `unknown` |
| hook running, program `idle`, `none` or `unknown` | `working` | `running` |
| program `done`, hook done, or `idle` whose turn ended in `done` | `turn complete` | `done` |
| `idle` straight after `working`, client `claude-code`, `claude` or `codex` | `interrupted` | `unknown` |
| anything else, `cleared` included | `unknown` | `unknown` |

In this table, a hook status is one that Core has not outdated (see
[Order of hook and Core evidence](#order-of-hook-and-core-evidence)).

**An interrupted run does not read `stopped` while it may still run.** Dispatch
reads a `stopped` row as a dead worker and recovers the ticket (new labels, a
counted retry). A run seen interrupted while its terminal was live therefore
publishes `status` `unknown`, also after its terminal is `lost`, and keeps
`owned_status` `interrupted`. It reads `stopped` once the terminal is
`finished`. A run whose terminal ends while working or waiting reads `stopped`,
so a crashed worker is still recovered. `summary.stopped` and the widget's count
include every `interrupted` run, whatever its row reads.

The order is deliberate where two rows match: a Core `failed` report outranks an
open hook question, so the run counts in `summary.failed` and not in
`summary.need_input`.

`turn complete`, `workflow complete`, `interrupted` and `failed` do not alone
let `cenci close` stop a run: without `--force` it also requires Core to report
the terminal `done`, `idle` or `error`, so a run that has resumed is kept
([Herdr run identity](herdr-run-identity.md), Cleanup).

A helper's `done` is never evidence about its parent. A babysit launch-target hold
on the run's own repository and pull request turns `turn complete` or `unknown`
into `escalated`. `workflow complete` replaces `turn complete` (still `done`) when
the ticket reader's verdict for the run's number is `Finished` (#1909). The
window-cleanup pass reads it off the loop, so it can lag by one
`-window-cleanup-interval`, and a snapshot read never calls GitHub.
`windowCleanup.enabled: false` does not stop that read; an interval of `0` does.
`NotFinished`, `Unknown` or a failed read leaves `turn complete`.

A hook session is linked to a run when its hint names the bound terminal on this
Core and its agent matches the reported one. It then shares the run's row instead
of adding a second one. The link survives the end of the display hint, but a
session without a current hint no longer affects the status. A hint never creates
or binds a run. With several linked sessions, a hint can add attention to a bound
run but not clear another session's wait. An ended run keeps its row across
resyncs, although it cannot be verified again.

### Order of hook and Core evidence

A client can send hook events while Core also reports on it (#2099). Events are
never merged or dropped for this. Core's change times only decide whether a
linked session's hook status still says something about the run.

The observer keeps three facts for each local terminal: when the root state last
changed (Core's `status_ms`), when work last started (the `status_ms` of the
latest `working`) and how the last turn ended. It carries them across a `missed`
snapshot and a new subscription for the same address, `created_ms` and pid, the
turn ending only while `status_ms` is unchanged. A helper's report changes none
of them.

A change on Core is newer than a hook status only when both hold:

- its `status_ms` is later than the time the daemon applied the hook event, on
  the host clock that Core and the daemon share, and
- the daemon first saw that time after it applied the event.

Neither is enough alone, because the clock can step back and a report can arrive
late. A tie or a missing time keeps the hook status.

- Newer `working` outdates a hook status: a question, running, stopped and
  done. A question whose follow-up event was lost therefore clears, and one asked
  after the last `working` stays.
- A newer interruption (`idle` straight after `working`) also outdates a running
  hook status.
- A subagent's question is not outdated, because the parent can work on while the
  child waits. The daemon knows a subagent asked from the event's agent id, and
  remembers it while the session waits, so a later `Notification` without one
  does not drop it.
- Active background tasks are not outdated. They still hold the run at `working`.

**Interruption.** Claude Code and Codex report `done` after a completed turn, so
`idle` straight after `working` is an interruption for `claude-code`, `claude`
and `codex` only ([observed](status-hook-evidence.md#result-rows)). Any other
client reads `unknown`. So does `blocked` then `idle`. A linked hook session
that says done still reads `turn complete`.

**A real question can be hidden.** With no Core `blocked` report, the order
above still hides an open question in these cases:

- A subagent's question whose events carry no agent id. The daemon cannot tell it
  from the main agent's, so newer root `working` outdates it. A `Notification`
  (`permission_prompt`, `agent_needs_input`, `elicitation_dialog`,
  `elicitation_url_dialog`, `quota_auto_resume_stale`) is not known to carry
  one: no test or recorded run shows that it does.
- A Codex question followed by any newer turn. Codex reports `done` with the
  question unanswered, so the next `working` reads as newer work.
- Core stamps new work, the clock then steps back, and the question arrives
  before the daemon has seen that work
  ([pinned as a known limit](../internal/daemon/herdrowned_test.go)).

Apart from that order, a main-agent hook event can clear a question (below), a
Core `failed` report outranks it, and a session that expires or a row that is
removed (a stale view) takes it along.

**A wait can be false.** Core's `done` and `idle` never clear a hook question, so
an answered question whose follow-up event was lost stays when Core starts no
newer work. This includes work already present when the daemon first saw the
terminal, which never outdates a hook status. Such a wait clears only on:

- a newer root `working`,
- an applied main-agent hook event,
- the session ending or expiring, or no longer being linked to the terminal, or
- the terminal ending, after which the run reads `interrupted` (`stopped`).

A single-turn worker can therefore show a false wait until it exits, and counts
toward the [need-input pause](dispatch-reconcile.md) until then.

A subagent's question has the same list **without** newer `working`. After it is
answered, the wait lasts until the next applied main-agent event, because the
subagent's own later events are ignored. That can be the subagent's whole
remaining runtime, as before #2099. The run counts toward the need-input pickup
pause meanwhile, and at the default `dispatch.needInputThreshold` of 1 it can stop
all pickups. A main-agent question asked while that wait is still held inherits
the subagent mark, so newer root `working` does not clear it either.

Other limits:

- A turn ending the daemon did not see reads `unknown`: a first report of `idle`,
  a state that changed while Watch was not subscribed, or a daemon restart. Core's
  turn count does not prove completion, because it rises on every exit from
  `working`.
- An older Claude Code or Codex that reports `idle` after completed turns reads
  `interrupted`, unless its `Stop` hook reports done.
- The observer publishes after 50 ms of coalescing. What changed within that time
  before a resync or a dropped connection is lost. The run can then read
  `unknown`, or keep the hook status it had, an open question included.
- A hook question can be cleared by a main-agent hook event, even when a
  subagent raised it (this predates #2099). Any main-agent event that reports
  activity or the end of a turn does so, except a `PostToolUse` of another tool
  while the question came from an input tool. A subagent's activity and end
  events do not clear it. A Core `blocked` report, of the root or a helper, still
  reads `waiting for input`.

**Kept shell.** When the run's process has ended and Core reopened its tab,
`Bind` reports `restarted`. The daemon marks the run `keptShell`, publishes no row
and hides the dead hook session, even after that shell ends or the record is
replaced, while the tab is there. It means finished work, never permission to
reclaim: a process of the launch may survive in its container. Nothing closes it:
`cenci close` reports it as `retained` and names its address.

**Display** (#1908, `internal/frontend/status`). Each owned run is shown once:

- A fresh local root terminal at its address is paired with it, with no agent
  comparison. The run's row replaces the Core row in text and tooltip.
- A lost terminal (stale root on a fresh machine) keeps the owned status. The run gets its
  own row, and that terminal's Core rows are hidden in text and tooltip.
- An expired view (stale view or stale local machine) does the same and shows `status` and
  `owned_status` as `unknown`. This applies only to a snapshot that still carries the run: the
  daemon drops owned rows once it sees a stale view, and only `herdr.stale` signals that.
- Remote terminals are never paired. `herdr` in JSON output keeps the full Core view.

### Signals

An owned run needs no status hook. The daemon derives its status (the table
above) from these:

| Signal | What it can show | Counts toward `NeedInput` |
|---|---|---|
| Core lifecycle (`Bind`) | whether the verified terminal is still the run's and its process is running | no |
| Program status | `working`, `blocked`, `idle`, `done`, `failed`, cleared | `blocked` |
| Helper records | a helper `blocked` or `working`; its `done` is ignored | `blocked` |
| Turn ending | what came before `idle`: `done` reads `turn complete`, `working` reads `interrupted` for Claude Code and Codex. Core's turn count is not used | no |
| Core change times (`status_ms`) | whether Core's work or interruption is newer than a hook status | no |
| Hook hint (optional) | a linked, current hook session: needs input, stopped, running, done, background tasks | needs input, unless Core has newer work than the main agent's question |
| Babysit launch-target hold | `escalated` | no |
| Ticket reader | `workflow complete` | no |

`summary.need_input` counts a published owned run that is `waiting for input`,
which `dispatch.needInputThreshold` reads. A `failed` program report outranks
a blocked helper and a hook that needs input. Core 0.1.23 drops a report state it does not know and keeps
the previous one. Invalid `cenci` labels leave the run's row unchanged.

### Degraded cases and recovery

Owned rows take no worker slot, so their effect on dispatch is the need-input
pause. Worktree holds come from the launch records, which are read directly, so
they outlast anything the daemon stops showing. A row the daemon still lists
also holds its ticket's worktree, unless the run of that same terminal is proven
exited ([After a proven exit](#degraded-cases-and-recovery)).

The worker slot of a dispatch Core entry is separate from the row. Dispatch hands
it off only while the run's row reads `done` (`turn complete` or
`workflow complete`), so a finished worker that reads `interrupted` or `unknown`
keeps its slot until its run is proven exited.

| Case | What you see | Need-input pause | Worktrees | Recovery |
|---|---|---|---|---|
| Stale view | `herdr.stale` is true and owned rows are gone. `owned_incomplete` does not report it | the run stops counting | kept | automatic: Watch resubscribes and verifies again |
| Lost Core connection or Core restart | the same as a stale view while it lasts; with Core unreachable, `cenci runs ls` says `unknown` | the run stops counting | kept | automatic once Core answers; retries back off from one to 30 seconds |
| `reverify` (a new epoch: reconnect, five minute resync, changed peer set) | a published row stays unchanged until the new check is applied; a run with no row gets none before then | a held waiting row keeps counting | kept | automatic; if the whole check fails, the row is removed and the check retried |
| `restarted` (Core reopened the tab with another process) | no row; the run's hook session is hidden too | not counted | kept while Core lists the terminal | remove the terminal from Core by hand, with no process of the launch left (`cenci close` only reports it) |
| `replaced` (the address names another terminal) | no row | not counted | kept until every process of the launch is proven gone | end any surviving process |
| `removed` (no terminal at the address) | no row | not counted | kept until every process of the launch is proven gone | end any surviving process |
| Missed event (a sequence gap) | the old status until the gap shows; then the view goes stale and rows are gone until the new subscription is verified | the lost change is not counted, and other waiting runs stop counting, until then | kept | automatic: a later event or Core's heartbeat (about 15 seconds on a quiet stream) exposes the gap |
| No report and no hook hint | no owned row until the next epoch, then `unknown`. `herdr` lists the terminal only if Core names a client for it | not counted | kept | the next epoch, at most five minutes later |
| Interrupted, client idle at its prompt | `interrupted`, `status` `unknown` | not counted | kept | resume the client, or end it. The run [holds its ticket](#an-interrupted-run-holds-its-ticket) meanwhile |
| Terminal lost, process survives (for example `herdr-core kill`) | a working or waiting run shows `interrupted` (`stopped`), an already interrupted one `interrupted` (`unknown`); `cenci runs ls` says `unknown` | not counted | kept, `in use (... run on #N; see cenci runs ls)` | end the process (`cenci runs ls` says `exited`), which releases the worktree; `herdr-core rm <address>` only removes the listed terminal |

#### An interrupted run holds its ticket

A run published as `interrupted` with `status` `unknown` counts as live, so
reconcile does not recover its ticket. Either of these releases it:

- its terminal is reported `finished`, so the row reads `stopped`, or
- the ticket has a recorded sandbox launch ID and that launch is dead. This
  releases the recovery of a `Working` ticket, whatever the row reads. The plan
  heals read only the row.

After either one, the usual grace period applies, and a dispatch Core entry or
handoff mark still in the capacity ledger defers recovery until it is freed.

**Residual:** a host launch has no recorded launch ID. If Core leaves its terminal
`lost`, the run holds its ticket until `herdr-core rm <address>` removes the
terminal, and the operator sees only `interrupted` (`unknown`).

A `missed` notification is different from a sequence gap: it replaces the
snapshot in place. The real-Core test recovered a dropped event in about one
second, because a later event exposed the gap. The heartbeat wait comes from
the code and was not observed.

**Widget counts.** The daemon marks a retained owned row with `herdr_finished`
when Core reports its terminal as `finished`. Only the widget omits `done`
rows with that marker. A lost terminal, a truncated view or an older daemon
without the marker cannot establish that the tab closed.

**After a proven exit.** A finished terminal that Core still lists keeps the
daemon's row, so status still shows how the run ended, but it no longer holds
its worktree. The row stops holding once the store proves that same terminal's
run exited (the record's address and terminal name), so the daemon pass and
`cenci worktrees prune` can reclaim the worktree without `herdr-core rm`. A row
that is still `running` or `need-input`, or that no exited record matches,
holds as before (see [the reclaim rule](herdr-run-identity.md)).

Two limits:

- A run that reports nothing and has no hook hint appears only at the next
  epoch, which can be five minutes away.
- While the view is stale, including a Core outage, a waiting run has no row and
  stops counting, so the pickup pause lifts. Only `herdr.stale` signals this.

The real-Core test (see [Verification](#verification)) exercises the lost
connection with its stale view, Core restart, missed event, no report,
lost terminal with a surviving process, `restarted` (as a kept shell) and
`removed` after the process had exited. It does not produce `replaced`, which
`internal/herdr/bind_test.go` covers, and does not assert the `reverify` hold,
which `internal/daemon/herdrowned_test.go` covers. It also does not assert that
the pickup pause lifts during an outage.

**Boundary.** No hook registration is removed here; #1757 owns removing
redundant status hooks. Hooks that enforce policy are independent of status
reporting and stay.

## Counters

`Observation.Stats` holds counts and one duration, never an address, path or
Core identity. The observer goroutine maintains them and stamps them on each
published view, and they are not part of `pkg/watch.HerdrView`.

| Field | Meaning |
|---|---|
| `Wakeups` | Notifications accepted as liveness evidence. Replays are not counted. |
| `SnapshotRequests` | `events.subscribe` requests sent. |
| `MachineLists` | `machine.list` requests sent, by the subscription and by each periodic machine check. |
| `TerminalLists` | `terminal.list` peer mirror checks started. |
| `Missed` | `missed` notifications at or above the current sequence. |
| `Duplicates` | `event` notifications at or below the current sequence. |
| `Reconnects` | Subscription dials after the observer's first, whatever ended the previous session. |
| `Converge` | Time from the end of the last connected session, or the observer's start, to the latest fresh snapshot published. |

## Verification

Run `go test -race ./internal/herdr` in `watch/` for controlled disconnects,
gaps, missed snapshots, stale replays, duplicates, burst delivery, slow
consumers and the binding rules. On Linux, set `CENCI_TEST_HERDR_CORE` to the
absolute path of the pinned binary and run, from `watch/`:

```sh
CENCI_TEST_HERDR_CORE=<abs path to herdr-core 0.1.23> go test -count=1 -v -run '^TestHerdrCoreObservations$' ./internal/run
go test -count=1 -v -run 'TestObserveCostComparison' ./internal/herdr
```

The first starts two disposable Core sessions over local pipes. It compares
ten local CLI probes with ten reads of one shared observation and logs the
stream's `Stats` around them. It binds a reporter without a hook, expects
`reverify` after `server restart` and `bound` after a fresh verification,
checks that an exited program reports `finished` or `removed` and that a new
terminal never binds to the earlier identity, times a status change and a
restart, and removes the peer. It also verifies the program survives viewer
cancellation, then stops and restarts Core to see the stream go stale and
converge, logging `Converge` for the restart and the failed connection. The
reporters emit OSC 7501 without a Watch hook. The second logs `Stats` for idle,
burst, dropped event, reconnect and restart phases.

The owned-run test drives tracked `cenci run` launches with no status hooks
through one real Core, a relay that can lose an event or the connection, the
built daemon and the user's own commands. Watch CI runs it. On Linux, from
`watch/`:

```sh
CENCI_TEST_HERDR_CORE=<abs path to herdr-core 0.1.23> go test -tags cenci_testhooks -count=1 -v -run '^TestHerdrCoreOwnedRuns$' .
```

It only logs view latency and recovery times, without asserting on them. It
does assert that 10 `status --json` and `widget-json` reads add no
`herdr-core get` call. Its agents and container runtime are fakes, so it shows
what Watch does with Core's reports, not what Claude Code or Codex report.
