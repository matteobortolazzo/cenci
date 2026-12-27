# Herdr run identity

The contract for anything that reads or acts on a run `cenci run` started on Herdr
Core: status, dispatch (#1681), supervision (#1682) and cleanup (#1744). The code is
authoritative: `internal/refinerun` (store and classifier), `internal/herdr` (Core
reads and kill) and `internal/run` (`remote.go`, the launch flow). User-facing
behavior is in [the watch README](../README.md#tracked-launches-on-herdr-core).

## Identity

A run is keyed by repository (lowercased `owner/name`), number and workflow. The
workflow set is closed: `refine` and `implement` run on an issue; `ci-repair`,
`merge-repair` and `babysit-review` run on a pull request. There is one record per
key, in `$XDG_STATE_HOME/cenci/refine-runs/`, named
`<SHA-256 of "owner/name\x00number\x00workflow">.json`.

| Identifier | What it is | Who may see it |
|---|---|---|
| Terminal name | `<number>-<workflow>-<first 8 hex of SHA-256(lowercased owner/name)>`, what `cenci run` passes as `--name`. A Herdr `refine` or `implement` record may also carry the bare `<number>-<workflow>` | Anyone |
| Address | Core's handle for the terminal, such as `t3`. It belongs to one Core, whose endpoint the record stores in `socket` ([which Core is read](#which-core-a-run-is-read-from)) | Anyone on the host |
| Launch ID | 32 hex, exported into the agent environment, so the agent and its container can read it. It never authorizes confirm, release or stop: at most it selects a record, and the verified record authorizes a kill inside its own sandbox | `cenci run --json` returns it to its caller; `cenci runs` never prints it |
| Generation | 32 hex, private to the host store and the reserving caller, always different from the launch ID. It authorizes confirm and release | Nobody: never printed, logged or exported |
| Handle | First 16 hex of `SHA-256("cenci refine-run handle v1\x00" + generation)`. Changes with every new reservation | Anyone: this is what `cenci runs` takes |

## Record schema

Schema 3 is the only schema written. Every key is present, none is `null`, there is
no other key and the file is at most 4096 bytes. The one exception is `requestedBy`,
which may be absent: a record from an earlier release has none.

A release from before `requestedBy` counts keys exactly, so it reads a record that
carries it as `unknown` with the corrupt-record reason. The effect is not limited to
that run. While the file exists, such a binary also:

- refuses every lookup by launch ID, so `cenci babysit stop` and `status` forwarded
  from a sandbox are rejected;
- fails `cenci runs inspect`, `probe` and `stop` for every handle;
- keeps each Herdr Core capacity slot that has no readable record;
- removes no worktree, because what is in use cannot be known.

A process started before an update keeps running the old binary. After updating,
restart the daemon (`cenci daemon restart`), re-arm each babysit supervisor still on
the old binary (`cenci babysit list`, then `cenci babysit stop <pr>` and arm again)
and restart any `cenci dispatch --interval` loop.

| Keys | Content |
|---|---|
| `schema`, `repo`, `issue`, `workflow`, `subject` | `3`, the key, and `issue` or `pr` derived from the workflow. `issue` holds the pull request number for a `pr` subject |
| `launcherPid`, `launcherStart` | The reserving process and its start time |
| `backend`, `socket`, `session` | `herdr` or `tmux`. `session` (the bare name) is for tmux. `socket` is the tmux server socket, or for Herdr the Core endpoint |
| `windowId`, `paneId`, `address` | Placement: the window and pane for tmux, the address for Herdr |
| `launchId`, `generation` | See above |
| `container`, `runtime` | The sandbox. Both empty for a Herdr host launch, otherwise both set |
| `name`, `status` | The terminal name, and `reserved` or `confirmed` |
| `requestedBy` | Who asked for the run's Remote Control session: `flag`, `config` or `none`. `Reserve` stores an unnamed requester as `none` and refuses a value outside these three. Not part of the run's identity |
| `reservedAt`, `confirmedAt` | Times. `confirmedAt` is zero while reserved |
| `terminalPid`, `terminalStart`, `terminalCreatedMs`, `coreInstance` | Herdr evidence: Core's process id, that process's start identity, Core's creation time of the terminal and `<parent pid>:<parent start>`. All set or all empty |

A `reserved` record has no placement and no evidence. Only a confirmed Herdr record
may carry evidence.

A record without `requestedBy` is read and classified as usual, and a result built from
it describes the current call's request; `Confirm` does not add the key. A release from
before the key was stored counts keys exactly, so it reads a record carrying it as
`unknown`. A `null`, an empty or any other value is corrupt.

The store reads a record only when it is a regular file owned by this user with no
group or other write, and decodes it strictly. Anything else is `unknown` and is
never rewritten or deleted.

Schemas 1 and 2 are read-only legacy records: `refine` or `implement` only, the bare
name, no subject and no evidence; schema 2 has a generation and schema 1 has none.
They are classified, deleted only on a proven exit, and never confirmed, released or
rewritten. An older binary reads schema 3 as unknown.

## Which Core a run is read from

A tracked Core launch resolves the Core endpoint once, cleans the path and stores
it in the record's `socket`. The stored value is the one used: the `herdr-core run`
child, the duplicate-name probe, the read at `Confirm`, every later classification
(`cenci run`, `cenci runs ls|inspect|probe`, the capacity inventory) and `cenci
runs stop` set `HC_SOCKET` to it, whatever the reader's environment names. It is
host state: no output, reason or `--json` result shows it (`terminal.socket` is
empty for Core).

- An empty `socket` means the ambient Core of whoever reads. It is what records
  from earlier releases carry, and what a launch stores when the endpoint does not
  resolve (a relative `HC_SOCKET`, for one). Nothing is pinned, and `runs stop`
  resolves the ambient endpoint once.
- `Reserve` refuses a Core socket that is not a clean absolute path, since such a
  run could never be verified. Reading existing records is unchanged, and an older
  binary accepts a filled `socket` and keeps asking its ambient Core.
- An untracked launch writes no record and is never pinned. Finding the caller's
  app space and naming its tab use the calling terminal's Core.
- An unreachable stored Core leaves the run `unknown` and keeps its slot. It never
  proves an exit.
- A pinned call starts a stopped Core, as an ambient one does. On Core 0.1.23,
  `run` and `get` with `HC_SOCKET` naming the stopped session's socket, its default
  or a custom one, started a server there, so a launch after a reboot should need
  no `herdr-core server start` (a reboot itself was not tried). A launch releases
  its reservation when `herdr-core` exits non-zero, and keeps it after a timeout or
  a signal.
- The `herdr-core attach <address>` line and the recovery line's `herdr-core rm
  <address>` name no Core. For a run on another Core, set `HC_SOCKET` by hand: an
  address is unique per Core only. For a record with a `socket`, the recovery line
  says so, without the path.

**An entry with no record is read through the Core its ledger entry names.** A Core
ledger entry stores that endpoint in `coreEndpoint`, set at admission: the recorded
endpoint of a Core-armed supervisor, or the one dispatch resolves, cleaned like the
record's. A handoff mark keeps it. Dispatch, `cenci dispatch status` and every supervisor
ask that Core for the terminal's name, whichever Core they use themselves. An empty value
means the reader's own Core: the ambient one for dispatch and `cenci dispatch status`, and
the endpoint recorded at arm time for a Core-armed supervisor (with none it reads no Core
evidence and keeps every Core entry).

- A record's `socket` wins: the entry's `coreEndpoint` is used only when there is no record.
- One case asks no Core: a confirmed record of another launch in the same repository holds
  the entry's terminal name and its `socket` is empty. The slot is then freed without a
  probe, even when the entry names a Core.
- It is host state, like `socket`: never printed, logged or put in an error.
- `cenci run --reservation` refuses, before anything is spawned, an entry that names
  another Core than the launch would use, and any entry that names one when the launch
  endpoint does not resolve. So the stored name is where the terminal really is. That
  refusal makes no `herdr-core` call when `HC_TERMINAL_ID` is empty; when it is set, the
  read-only app-space lookup of the caller's terminal still runs first.
- A read can contact, and so start, a Core other than the reader's own. One that does not
  answer keeps the slot and uses part of the read's 20-second bound, and entries the read
  does not reach keep theirs.

## Generation and conditional updates

- **Reserve** mints the generation before it reads or writes anything. It writes a
  `reserved` record only when the key has none, or the old run proves exited, so
  exactly one of concurrent callers gets `fresh`. Only `fresh` lets a caller launch,
  and only that result carries the generation.
- **Confirm** and **Release** act only on a schema 3 `reserved` record carrying both
  the caller's launch ID and generation. Anything else is `ErrNotOwned` and the record
  is left alone. A refused confirm means the terminal exists but nothing tracks it.
- **Confirm reads the evidence itself**: one Core `get` and one host process read,
  with the lock released, then a second ownership check before the write. If either
  read fails or does not match, the placement is confirmed with empty evidence, and
  that run is never verified. A caller cannot supply evidence.
- **Probes run unlocked.** The store snapshots the record under the lock, probes,
  locks again and acts only when launch ID, generation, schema and status are
  unchanged. Otherwise the result is `unknown`. The one exception: a `starting`
  reservation its own launch confirmed during the probe stays `starting`.
- **Delete** happens only on a proven exit (during `Lookup` or `Reserve`) or a
  `Release` before anything spawned. `List`, `Inspect`, `Probe`, `Owned`,
  `LookupLaunch`, `LegacyClaim`, `LegacyRuns` and `Stop` never delete or rewrite
  a record. `LegacyRuns` counts one repository's unfinished tmux records by
  `LegacyClaim`'s rule, creates nothing, and returns an error for an unreadable
  record, never a lower count.

## Verdict set

The store classifies a record into a state (`unknown`, `fresh`, `starting`,
`active`, `exited`) and derives one verdict from it. `unknown` is the zero value of
both, so a result nothing filled in claims nothing.

| Verdict | When |
|---|---|
| `pending` | `starting`, or the `fresh` of the caller's own reservation |
| `verified` | `active` on a schema 3 Herdr record |
| `exited` | `exited` |
| `unknown` | Everything else, including a tmux or legacy `active` and a lookup that found no record |

`verified` needs all of these from the same check:

- one Core `get` whose address, name, `created_ms` and `pid` equal the record's,
  whose state is `live` and whose terminal process has the recorded Core instance;
- that process still has its recorded start identity;
- a process carries the launch ID: found in the container, or, for a host launch, in
  the recorded terminal process's environment (unreadable on macOS, so a host launch
  there is never verified).

`exited` needs every process of the launch proven gone and one of these:

- the terminal is proven gone: Core reports no such terminal, or the address now has
  another name or `created_ms`;
- Core still lists the run's own terminal as `finished`, with the recorded address,
  name, `created_ms` and `pid`, and the recorded terminal process is proven gone. The
  `finished` state alone proves nothing.

A host launch with empty evidence can never prove an exit. For a host launch, the exit
proof covers only the recorded terminal process, not children that outlive it. An
unreadable probe never proves anything. The rule is the same for the fleet store
(`NewForFleet`).

A `reserved` record is `starting` while its launcher is alive. After the launcher
died, a tmux record is `exited` only when no window of its name exists. A Herdr
record, a legacy one included, is `exited` only when all three hold:

1. Core reports the terminal name absent.
2. A scan of this user's host processes proves that none carries
   `CENCI_RUN_LAUNCH_ID=<launch ID>`.
3. A probe of every running cenci sandbox container, on every installed runtime,
   finds no process carrying `CENCI_LAUNCH_ID=<launch ID>`.

The checks run in that order and stop at the first that keeps the slot. Anything
unproven is `unknown`, which keeps the record and its slot
([what holds it](#dead-herdr-reservations)). **macOS never proves a dead Herdr
reservation exited**: process environments cannot be read there. The fleet store
(`cenci fleet`, on the controller and on a worker) answers `unknown` for any dead
reserver before the name, host and container probes.

`cenci run` reports `launched`, `active`, `starting` or `unknown` with the verdict
beside it, and never prints `exited`: it relaunches and reports `previous:
finished`. `cenci runs` shows `starting`, `active`, `exited` or `unknown`, and shows
`active` only for a verified run.

## Dead Herdr reservations

If Core may still have the terminal, the reason is `the reserving launcher died
and a Herdr terminal of this run may exist`, with the ordinary recovery line. With
the name absent, these reasons hold the reservation:

| Reason | Cause |
|---|---|
| `the reserving launcher died and a process still carries the run's launch ID` | A host or sandbox process carries it |
| `the reserving launcher died and the host processes cannot be listed` | The process list cannot be read, always so on macOS |
| `the reserving launcher died and a newer host process cannot be read` | A process of this user, started at or after the launcher, has an environment that is unreadable, empty, or over 256 KiB with no match in the part read. With no launcher start recorded, any unreadable process holds |
| `the reserving launcher died and the host process list cannot be read in full` | The list has no pid 1, as with `hidepid` |
| `the reserving launcher died and the running sandbox containers cannot be listed` | An installed runtime does not answer, even if the other does |
| `the reserving launcher died and a sandbox container's processes cannot be read` | A probe failed on a container still listed, or found no match beside unreadable processes of any age |
| `the reserving launcher died and the process checks ran out of time` | The lookup's context ended during the checks |

The host scan skips another user's process (the real uid in its `status` file; an
unreadable owner counts as this user's). An unreadable process does not block when
it has vanished, is a zombie or dead, is a kernel thread or started before the
launcher. A container that stops during its probe holds nothing once a second
listing no longer names it.

For these reasons `cenci run` prints this recovery line: `confirm that no terminal
or process of this run remains on the host or in a sandbox, delete its record file
as described in watch/docs/herdr-run-identity.md, then run this command again`.

### False holds

The hold has no time limit. These can keep a reservation after its run is over:

- any newer unreadable process of this user, such as another Codex session or a
  browser, for as long as it lives;
- a daemon, Core server or tmux server started from inside the run: it inherits the
  launch ID and counts as a carrier;
- a hidden process table, or a container runtime that does not answer;
- on macOS, everything: the record stays until it is removed by hand.

Whether processes in rootless Podman or Sysbox containers can be read from the
host is unverified; one that cannot holds as above.

### Residual false exits

The three checks can miss a program that is still running:

- a process that changed uid is skipped as another user's;
- a child that dropped the launch-ID variable matches nothing;
- a process that forks after the listing and exits before it is read can hide its
  child, on the host and in a container;
- a container process whose environment reads empty, for instance in the middle of
  an exec, counts there as not carrying the ID (the host scan holds instead);
- a runtime missing from the reader's `PATH`, or a sandbox in an engine context the
  reader's `docker` or `podman` does not list, counts as no containers. So does a
  container that is not a cenci sandbox, which is never probed;
- a `herdr-core` child that has not started the program yet is covered only by the
  capacity ledger's 2-minute grace (`CoreLaunchGrace`); `cenci run`'s own lookup
  has none.

## Recovering a held reservation

1. `cenci runs ls` shows the run's repository, number, workflow and reason. When
   the reason says the checks ran out of time, or that containers cannot be
   listed or read, first run the command again, after starting a runtime that
   does not answer. Continue only if the run is still held.
2. Confirm that nothing of the run remains: no terminal named
   `<number>-<workflow>` or `<number>-<workflow>-<8 hex>` in `herdr-core ls` (set
   `HC_SOCKET` for a run on another Core), and no process of it on the host or in
   any sandbox (`cenci sandbox ls`). An installed docker or podman that does not
   answer keeps every dead reservation held, even when the other one works, so
   start it or check by hand that none of its sandboxes runs the program.
3. If the daemon was started from inside the run, run `cenci daemon restart` from a
   shell outside it. Run `cenci runs ls` again: once the run reads `exited`, the
   next `cenci run` replaces the record and nothing needs deleting.
4. Otherwise compute the record's file name. Type the repository in lower case:

   ```bash
   printf '%s\0%s\0%s' acme/widgets 42 refine | sha256sum      # Linux
   printf '%s\0%s\0%s' acme/widgets 42 refine | shasum -a 256  # macOS
   ```

5. Delete that one file from `$XDG_STATE_HOME/cenci/refine-runs/` (default
   `~/.local/state/cenci/refine-runs/`), then run the command again:

   ```bash
   rm "${XDG_STATE_HOME:-$HOME/.local/state}/cenci/refine-runs/<sha256-hex>.json"
   ```

A capacity slot kept for the run then frees once Core reports its name absent.

## Herdr Core behavior

Observed on the pinned Core 0.1.23 with a host launch. The
`TestHerdrCoreOnly...` and `TestHerdrCoreDuplicateRefineName` tests in
`internal/run/herdr_core_integration_test.go` run it; re-check there before relying
on a newer Core.

| Event | What Core does | What cenci says |
|---|---|---|
| The program exits | The terminal stays listed as `finished` | `launched` with `previous: finished` once the exit is proven; no `herdr-core rm` is needed. Until then `unknown`, record unchanged, with a recovery line that names `herdr-core rm <address>` |
| `get` cannot reach Core (the server runs, but its socket is missing) | `get` exits 5, kind `unavailable` | `unknown`, record kept. `active` again once Core answers |
| `server stop` | A later `get` restarts Core by itself, so it does not make Core unreachable. A terminal without `keep` reads `finished` | As for an exited program while Core still reports the recorded `pid`; otherwise `unknown`, record unchanged |
| `server stop` and `server start` with `keep` set | Same address, name and `created_ms`, a new pid running `/bin/sh` | `unknown`, no second launch |
| An attached operator hangs up | Same pid, still `live` | `active`, `verified` |
| A second `run` with a live terminal's `--name` | Refused | The launch is refused |
| The server is SIGKILLed | The program keeps running under its terminal's holder process (`coreInstance` is that holder, not the server). A later `get` starts a server that takes the terminal back: same address and pid, `live` | `active`, `verified`, no second launch |

Right after `server start`, a kept terminal briefly reads `state: live`, `pid: null`,
`reason: server_stop` with the old argv. **`live` alone is not proof** of anything.

The SIGKILL row covers Core 0.1.23 and a host program only, not a sandboxed launch
and not a program that ignores a hangup. In the observed run Core reported the
terminal name present afterwards; an absent name was not observed.

So a non-zero `herdr-core` exit never proves that nothing runs. Dispatch keeps the
slot and the run record after every non-zero exit of a started `herdr-core`, and
releases them only when `herdr-core` could not start
(`dispatch-reconcile.md`, "Herdr Core launch results"). **Remaining limit**: once
the launching process restarts, the reserved record follows the
[dead-reservation rule](#verdict-set), which has
[residual false exits](#residual-false-exits), so the operator first checks that no
process of the run is alive.

## What each consumer must do

All consumers:

- Read through `internal/refinerun`; never decode record files or re-implement the
  classifier.
- Never treat a terminal's name, labels, title or status as evidence. The terminal's
  own process can write them.
- Treat `unknown` as "may be running": do not launch over it, delete it, or count its
  ticket as free.
- Keep output path-free, and never log or publish the launch ID or generation.

**Status** is read-only: use `List`, or `Owned` for schema 3 Herdr runs. Show
`active` only for `verified`. Keep unreadable records as `unknown` rows. A store
error means the answer is unknown, even with an empty list, never "no runs". A
reader of the daemon's snapshot sees a store error as `ownedIncomplete`
([when it is set](herdr-observation.md#owned-runs-in-the-daemon)). Dispatch reads
it (#2053): it blocks a close, not a handoff, and defers recovery. `Owned` rows carry the
launch ID, so they stay in process: never log them or send that ID over the daemon socket.

**A print worker's own sandbox stop (#2105)** is read-only on the store. Outside tmux,
`cenci format-stream --sandbox` passes its `CENCI_RUN_LAUNCH_ID` to `LookupLaunch`, which
asks the Core in the record's `socket`. For a record with an empty `socket`, `Terminal` is
pinned to the Core at `$HC_TERMINAL_SOCKET` (unset, the default Core is asked; the
record's identity check still applies). It accepts only a Herdr match (a
tmux `active` is `unknown`). The match names the runtime and container whose processes of
that launch ID it kills. It never stops the terminal, writes a record or touches
`ledger.json`; on anything else it stops nothing in the sandbox
([cancellation](babysit.md)).

**Dispatch (#1681)** launches only through Reserve, spawn, then Confirm or Release,
and only on `fresh`. `starting`, `active` and `unknown` all hold the ticket. Release
only when nothing was provably created; after a timeout, a signal or an unreadable
receipt, keep the reservation. A refine-run record takes no
`dispatch.concurrencyCap` slot today, and changing that, like the storage for shared
admission, is #1681's decision. The identity rules above do not depend on it.

### Dispatch close and its time bounds (#2053)

Dispatch is a `Store.Stop` caller: it stops its own finished terminal only when that alone
blocks the ticket's next launch ([conditions](dispatch-reconcile.md)). No production path
creates a dispatch Core entry until #1681, so this is inert until then. It kills an idle
finished terminal even if the owner is attached and has unsent typed text; that text is lost.

`Store.Stop` keeps its own open race, the address-reuse window: from its final Core read to
the kill (500ms plus the time to issue the kill), a Core restart or terminal exit that frees
the address for reuse is not detected. Dispatch adds these bounds:

- A `done` row can be up to 60s old when read (daemon resync plus a queued start check), and
  the fresh snapshot read does not remove that. So dispatch calls `StopIdle`: the final Core
  read must also report `status.state` `done` or `idle` with no record in any other state,
  and **a terminal that resumed is not killed**. The program writes that report, so it can
  only refuse a kill. `cenci close` without `--force` makes the same check but also takes
  `error` (see Cleanup below).
  `cenci runs stop` does not check the report, and neither does the slot handoff, which can
  still free the slot of a worker that resumed.
- Dispatch gives `Store.Stop` a 5s deadline counted from just before that fresh read, so the
  kill can follow up to that much later. Text typed in that gap can be lost.
- The sandbox launch kill after a successful terminal kill keeps its own bound, so a close can
  exceed a minute, and then waits up to 10s more for proof the run is gone.
- A release or mark-drop pass spends at most 20s on probes (one last probe can overrun).

A terminal killed whose launch kill fails leaves the ticket held as "not proven finished".

**Repair slots (#2045).** A run holds a `dispatch.concurrencyCap` slot only through a
ledger entry that names it: `socket` `herdr-core` plus its launch ID, which
`cenci run --reservation` takes for the run. The ledger is a read-only consumer of the
records (`Store.CapacityInventory`) and of Core. `active`, `starting` and `unknown` keep
the slot; `exited` frees it. With no record, two things free it: the Core the entry's
`coreEndpoint` names (the reader's own when it names none) answering that no terminal has the
name, or a confirmed record of another launch holding that name on the same Core. The record's
`socket` and the entry's `coreEndpoint` count as the same Core when they are equal or either is
empty; a name on another Core says nothing about this one. A store that cannot
be read, or a Core that does not answer, keeps it. A `cenci run` that ended without an
exit code keeps it too, for a 2-minute grace (`CoreLaunchGrace`) from the entry's last
change while it has no confirmed record: a confirmed entry, or a `reserved` one that
carries a launch mark and whose launcher is gone. A marked reservation whose launcher
lives gets none, and nor does an unmarked one. The grace is a heuristic: an orphaned child
slower than that can still create an uncounted terminal. An entry absorbs at most one
joined daemon session. The read takes no lock and never deletes or rewrites a record.
A probe (`herdr-core get`, pinned to a record's `socket`, an entry's `coreEndpoint` or
neither) can start Core, from `cenci dispatch status` too.

**Supervision (#1682)** keys a repair by the pull request number and the `pr`
workflows, under the repo-scoped terminal name (there is no bare Herdr form for
them), and launches only on `fresh`. A Core-armed supervisor starts each through
`cenci run --reservation` ([Core launches](babysit.md#launch-target-1711)); around a
tmux-armed one's work, `cenci run` declines as described under
[Legacy tmux work](#legacy-tmux-work).

**Cleanup (#1744)** acts only on a verified identity, the way `Store.Stop` does: one
Core endpoint (the record's, else the ambient one resolved once), the evidence re-read on it immediately before the
action, and the record's owner re-checked last. It never deletes a record; the store
does that on a proven exit. `unknown` permits neither closing a terminal nor removing
a worktree. A kept shell at a run's address is not the run, and is not `active`.

`cenci close` does this through `Store.ClosePlan` (read-only) and `Store.Close`
(`Store.Stop`, then a bounded wait for `exited`), which the daemon's own closes
should reuse. `Store.ForceClose` is `cenci close --force` alone: never an
unattended caller's. A caller keeps these rules:

- Kill only through `Store.Stop`, and report `closed` only on a proven exit.
  Core keeps a killed terminal listed as `finished`; never remove it.
- Pass `Close` or `ForceClose` only a run planned `closed` and not yet ended.
  `retained` (still starting or a kept shell) and `unverified` are reported,
  never stopped.
- While any record is unreadable, `Stop` refuses every handle, so a verified run
  is planned `unverified`. It keeps its handle, like a run still starting: name
  `cenci runs stop <handle>` with what it waits for (a readable store, a
  confirmed terminal).
- The busy guard is the caller's: read the daemon's published status before the
  stop, and close only `turn complete`, `workflow complete`, `interrupted`
  and `failed`. No status, or no snapshot, keeps the run. A babysit supervisor
  holds it too, and an unreadable babysit state is `unverified`. Pass the same
  check to `Close` as its `Guard`: it runs after the stop's slow probes and just
  before the final identity read, so the 500ms cap on that read still holds.
  The published status can lag Core by up to 60s (above), so that final read
  also requires `status.state` `done`, `idle` or `error`, with helper records
  readable and none busy. `error` is what Core reports for a `failed` run, and
  only `close` takes it: `StopIdle`, which no person watches, stays `done` or
  `idle`. Anything else (`working`, `blocked`, unknown, unreadable or absent)
  makes the run `retained`.
- The guards are required. `Close` with a nil `Guard` stops nothing, and
  `closecmd.CloseRuns` without its babysit guard (unless forced) or its snapshot
  reader stops nothing and returns `ErrNoGuard`. Only `ForceClose` skips the
  guard and the idle check; it can kill a working agent.
- A published owned row with no readable record is `unverified`, also outside a
  repository. Only a row named as an unreadable record of the target (the name,
  or the name followed by `-`) is left to that record's line.
- Match the current repository's records only, and stop nothing outside one.
  There an unreadable record may be any run, so a target that starts with a
  number gets an `unverified` line. An origin git cannot read stops nothing,
  like "outside"; git's failure is printed only when a run matches.
- An older release's ended run is silent only when Core says its terminal is
  absent.
- Pipeline state files never prove that a run may be closed.

**Worktree reclaim (#1909)**, both the daemon pass and `cenci worktrees`, reads
`Owned` (every record, so it works with the daemon down) through
`daemon.OwnedInUse`. Only `exited` frees a worktree: `pending`, `verified` and
`unknown` hold it, and `workflow complete` changes nothing. A store error, or a
row with no number (an unreadable record, or one that changed while it was
checked), keeps every worktree as `in-use status unknown`.

A finished terminal still listed in Core no longer holds its worktree. The daemon
keeps publishing the run's row, and `OwnedInUse` passes each proven exit on as
evidence: both live-state reads skip an owned row whose terminal name and Core
address are that record's. A row that is `running` or `need-input`, a row of
another address or workflow (a newer run), a row with no matching record and a row
with no address hold as before. A proven exit releases only the run's hold: a
locked, dirty or unpublished worktree, or one under a babysit supervisor, stays.

- An issue run holds the worktrees of its number, in any repository.
- A pull request run records no ticket. It holds the tickets babysit state says its
  pull request may close, and every ticketed worktree when no state says.
- A worktree without a ticket number is not tied to any run, so a run started from
  inside one does not hold it.
- `Owned` does not return schema 1 and 2 records, so they are never published or
  counted toward capacity. Reclaim reads the Herdr ones through `LegacyHolds`: one
  holds its number until the launch-process probe answers a definite no. An unreadable
  listing is not a no, and neither is a reservation, which records no container.
  `cenci runs ls` shows them.
- A keep caused by a run names its workflow and number (`LiveState.RunHold`, from
  the store's run or else the listed owned row), on the `prune` line and in the
  daemon log without `-verbose`, and again only when the holder changes or the hold
  comes back.
- A guard that reads live sources before a destructive removal reads the slow sources
  first and the fast ones last. `ReadLiveState` reads the owned runs before the tmux
  pane listing, so the fast snapshot is as fresh as possible when the worktree is
  removed; a fast read taken before a slow probe is stale by the time the removal runs
  (#1909).

## Legacy tmux work

`cenci run` declines a tracked Herdr launch while tmux work may still hold the
ticket. The check only reads and migrates nothing. A Core ledger entry of the number
is not tmux work: the launch's admission judges it (`active`, runner `worker`, unless
it is the caller's `--reservation`). Besides tmux ledger entries and run records of the
number itself, it declines:

- `ci-repair`, `merge-repair` and `babysit-review` of a pull request with an armed
  supervisor with a tmux target;
- `refine` and `implement` of an issue that such a pull request closes;
- `refine` and `implement` of an issue while a repair worker of a pull request that
  closes it is in the capacity ledger, whether or not its supervisor still runs.

A pull request's closing issues are the latest read plus the first one babysit
pinned, which holds only the issues of the pull request's own repository (#2039).
While a state cannot say what it closes (never read or unreadable), every issue
of the repository is declined.

A repair worker of a pull request that no state file describes is the one case
where `cenci run` asks GitHub: it reads that pull request's closing issues with
`gh` and declines the issue only when the pull request closes it or the read
fails. Worktree reclaim shares the scan but never asks GitHub: there, a pull
request run whose pull request no state file describes still holds every issue.

It is not a complete view of tmux work. See the limits under
[Draining legacy tmux runs](../README.md#draining-legacy-tmux-runs).
