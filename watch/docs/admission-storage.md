# Admission storage: the decision and its evidence

Where dispatch keeps its admission state: the worker slots and the daily launch quota
(#2050, part of #1677). No production behavior changed with this decision. #2051
implements it in the ledger (as schema 3; the current schema is 4, which adds a Core worker's
`coreEndpoint`, #2130), and since #2052 dispatch reserves its unit there and
writes [the launch mark](#the-launch-mark). This document's description of the `current`
candidate, including the pending-launch functions, records the behavior before #2052.

## Decision

**Keep the file ledger and move the daily quota into it**, so that one atomic file
replacement admits a slot and charges its quota unit under one lock. SQLite is not adopted.

- The single-file candidate was correct in every asserted race, restart and failure scenario
  below. It reuses the ledger's store, lock and admission rules.
- SQLite was also correct, but it adds a dependency and build cost, and nothing measured here
  needs it. Latency and file mode depend on prototype settings and are not reasons.
- The current ledger plus separate quota file admitted two launches for the last quota unit
  whenever both processes checked before either charged, and failed the midnight rollover and
  failed-charge scenarios.
- One gap is shared by all three and does not bear on file versus SQLite: a launcher killed
  after the spawn loses its quota unit. `current` loses it at once; the other two keep it only
  while the worker is alive ([the launch mark](#the-launch-mark) closes this).

The decision rests on the Linux numbers. **A macOS result that contradicts it reopens the
decision.** #2051 has since built on the file ledger, so another store would also have to
replace that work.

## Candidates

| Name | Store | Admission |
|---|---|---|
| `current` | shipped `ledger.json` and `daily-quota.json` | dispatch's order: read the count, `Admit`, spawn, `Confirm`, `Record` |
| `file-atomic` | one `admission.json` with entries, waits and quota | one `Store.WithLock` hold, one `Store.WriteFile` |
| `sqlite` | the same state as rows (`modernc.org/sqlite` v1.64.0) | one `BEGIN IMMEDIATE` transaction, WAL, `synchronous=FULL`, `fullfsync`, 5s busy timeout |

`file-atomic` and `sqlite` share one set of admission rules (the ledger's own release and
admission functions), so only the transaction differs. They are test-local prototypes. They
show the transaction shape, not the ledger schema or migration #2051 will write.

## Run it

The test is `internal/capacity/admission_compare_test.go`. Only `file-atomic`'s correctness
results fail it; the other candidates' results are logged. Timings are never asserted. The
log starts with `GOOS`, the Go version and the store path.

Stores are created under `t.TempDir()`, so `TMPDIR` must be on the filesystem that holds the
state directory (`$XDG_STATE_HOME`, else `$HOME/.local/state`). A memory filesystem makes
syncs almost free. `GOTMPDIR` overrides `TMPDIR` when set, so the command clears it. The test
never opens the real store.

On Linux and on macOS, from `watch/`:

```bash
GOTMPDIR= TMPDIR="$HOME/.local/state" go test -tags cenci_testhooks ./internal/capacity -run '^TestAdmissionCompare' -v -count=1
```

`$HOME/.local/state` must exist. If it does not, use `TMPDIR="$HOME"`. If `XDG_STATE_HOME` is
set to another filesystem, point `TMPDIR` there instead.

## Environment

| | Linux (recorded 2026-12-24) | macOS |
|---|---|---|
| Result | recorded below | **pending** |
| [Directory sync](#directory-sync) | tested in `store_test.go` (#2051) | **pending** |
| Host | cenci sandbox container, kernel 7.3.9-1-cachyos | pending |
| Platform | `linux/amd64`, Go 1.27.5, `GOMAXPROCS=24` | pending |
| Filesystem | btrfs on NVMe (`noatime,compress=zstd:1,ssd,discard=async`), a container volume | pending |

The recorded runs are three passes (`-count=3`) of the command above, and every number below
is from that one session on one machine. A further `-count=5 -cpu 1,4` pass (10 runs)
passed. `-cpu` changes the parent test only, not the two racing processes. CI runs Go 1.26.x;
these numbers are from 1.27.5.

## Correctness

Each race starts two processes, 20 rounds, each on a fresh store with two different tickets.
Each process reports its admit decision and settles only after **both** have reported, so the
two always overlap between the check and the charge. The results say whether a candidate
holds under that overlap, not how often it happens. A new process then reopens all 20 stores.

| Case | Correct result | `current` | `file-atomic` | `sqlite` |
|---|---|---|---|---|
| One free slot (cap 3, 2 held, quota off) | one admitted | correct | correct | correct |
| Last quota unit (cap 3, 1 held, limit 5, 4 used) | one admitted | **wrong in every round** | correct | correct |
| Restart after each race | same counts, a further launch refused | wrong after the last-unit race | correct | correct |
| Quota off | admitted, no unit | correct | correct | correct |
| Repair with the quota used up | admitted, no unit | correct | correct | correct |
| Midnight rollover | the new day's count unchanged | **wrong** (1 became 0) | correct | correct |
| Failed charge | no launch goes ahead, the injected error is reported, store not changed | **wrong** (launched uncounted) | correct | correct |
| Killed before the spawn | slot and unit returned | correct | correct | correct |
| Killed after the spawn, worker running | slot and unit kept | **wrong** (unit lost) | correct | correct |
| The worker then exits (logged, not asserted) | unit kept, the launch happened | unit lost | **unit lost** | **unit lost** |

The failed charge is forced per store: an unreadable quota file (`current`); a failing write
with reads still working, an unreadable quota and a `null` quota (`file-atomic`); an aborting
trigger (`sqlite`). No race round in any run reported a lock or busy error, and the races were
also correct for `file-atomic` and `sqlite` in all 10 stress runs.

### `current`: the last quota unit

Both processes read the count before either records, so both are admitted: 3 slots and 6 of 5
units in all 60 recorded and all 200 stress rounds. Without the forced overlap the outcome
depends on timing. These rates say nothing about production frequency. The test spawns
nothing, while dispatch reads the count once per pass and records after the launch
(`internal/dispatch/dispatch.go`), so the real window contains the whole launch.

### `current`: the other three

- **Midnight.** `RecordN` treats a stored date other than its own as zero, so a late `Record`
  for day D overwrites the D+1 count.
- **Failed charge.** The quota file is made unreadable between `Admit` and `Record`. The
  result **excludes dispatch's pending-launch flush**, which the test adapter does not model.
  In dispatch a failed `Record` is logged and kept as an in-process pending count
  (`addPendingLaunch`). The next real pass writes the pending launches of that day with one
  `RecordN` before it reads the count, and holds the pass while that write fails
  (`settlePendingLaunches`). A dry run with launches pending also holds. Pending launches of
  an earlier day are dropped, and all of them are lost if the process exits first. So in
  dispatch the launch is counted late, not at once, and only if the same process sees the
  file repaired that day.
- **Killed after the spawn.** The unit is recorded after the spawn, so a killed launcher
  never records it.

## Latency

Two processes contend in every sample. Each cell is the range over the three recorded runs,
40 samples per run. `admit` is the decision. `admit+settle` adds `Confirm` (and `Record` for
`current`) and leaves out the wait between the two. Wall time is the sum of the 20 rounds and
includes that wait. In the last-unit race both `current` processes settle, not one.

| Candidate, race | admit p50 | admit p95 | admit+settle p50 | admit+settle p95 | wall |
|---|---|---|---|---|---|
| `current`, free slot | 6.8-20.7 ms | 10.6-41.0 ms | 10.6-40.9 ms | 13.1-68.1 ms | 342-1182 ms |
| `current`, last unit | 6.6-37.8 ms | 18.3-75.7 ms | 30.8-115.6 ms | 50.4-203.2 ms | 1047-3503 ms |
| `file-atomic`, free slot | 6.6-10.5 ms | 10.3-24.5 ms | 10.4-19.0 ms | 12.7-34.5 ms | 334-531 ms |
| `file-atomic`, last unit | 6.6-10.2 ms | 10.3-12.1 ms | 10.4-12.4 ms | 12.7-18.5 ms | 334-356 ms |
| `sqlite`, free slot | 33.6 ms | 34.5-53.8 ms | 33.6-33.7 ms | 44.1-53.8 ms | 987-1058 ms |
| `sqlite`, last unit | 24.6-33.7 ms | 33.8-38.0 ms | 31.1-34.4 ms | 33.8-39.4 ms | 970-1124 ms |

Read these as contended waits under prototype settings, not storage cost. A process that
finds the file lock held sleeps 10 ms before it tries again (`lockPoll` in `store.go`).
SQLite waits in the driver's busy handler, whose sleeps grow with each retry. The test does
not separate waiting from writing.

## Writes

Counted by the adapters in a single-process pass with no contention.

**One write is one crash-durable commit of admission state asked of the store:** one file
replacement (temp file, sync, rename) for the file candidates, one committed transaction that
changed at least one row for `sqlite`. Reads and refusals that change nothing count 0. The
number does **not** compare bytes written, syncs or syscalls inside a commit, SQLite
checkpoints, lock files or first-time creation.

| Step | `current` | `file-atomic` | `sqlite` |
|---|---|---|---|
| Admit a dispatch launch | 1 | 1 | 1 |
| Settle it after the spawn | 2 (`Confirm`, `Record`) | 1 | 1 |
| Refused launch of the same ticket | 0 | 0 | 0 |
| Admit a repair | 1 | 1 | 1 |
| Settle the repair | 1 | 1 | 1 |
| Recovery releasing both | 1 | 1 | 1 |
| Recovery with nothing to release | 0 | 0 | 0 |
| **Total** | **6** | **5** | **5** (7 rows) |

## Comparison

### Schema compatibility

- `current`: the compared `ledger.json` was schema 2 and read schema 1; `daily-quota.json` is
  schema 1. An unknown schema is refused and never reset.
- `file-atomic`: moving the quota into the ledger needs a new ledger schema. By the rule
  above, an older binary reads it as unknown and admits nothing. #2051 wrote that migration,
  schema 3, including the one-time import of `daily-quota.json` (`watch/README.md`).
- `sqlite`: the prototype refuses an unknown `user_version`. An older binary does not know the
  database file at all, and reads an absent `ledger.json` as empty, so a migration would have
  to stop older binaries on purpose.

### File permissions

The store directory is `0700` and every file `0600` for all three, and the test fails on any
other file mode: `.lock`, `ledger.json`, `daily-quota.json` (`current`); `.lock`,
`admission.json` (`file-atomic`); `admission.db`, `-wal` and `-shm` (`sqlite`). The SQLite
prototype creates the database `0600` before opening it, and the other two take its mode.
Left to the driver, the files follow the umask.

### Contention

- `current`: each operation takes the whole-store lock separately, so the quota check and the
  charge are not one step. That is the last-unit race.
- `file-atomic`: one lock hold covers the check, the slot and the charge (5s lock timeout).
- `sqlite`: the write lock is taken at `BEGIN` and covers the same steps.

### Crash recovery

The scenarios SIGKILL a launcher after its admission has committed. No test kills a process
in the middle of a write, and power loss was not tested for any candidate. `file-atomic`
relies on rename for atomicity. `sqlite` relies on its WAL.

The compared file candidates wrote with `Store.WriteFile`, which syncs the temp file and
renames it, but **does not sync the directory**. `sqlite` ran with `synchronous=FULL`. The
measured stores were therefore not proven equally durable. Ledger writes have synced the
directory since #2051 ([Directory sync](#directory-sync)).

### Build cost (`CGO_ENABLED=0`)

Measured with a throwaway program outside the repository that opens a database and runs one
statement, with and without the driver import: `linux/amd64`, `-ldflags "-s -w"`, an empty
`GOCACHE` for each of three builds, 24 CPUs. Measured apart from the recorded test runs and
not repeated with them.

| | without driver | with driver |
|---|---|---|
| Cold build, wall | 3.1-3.7 s | 11.2-12.9 s |
| Cold build, user CPU | 9.8 s | 33.6-34.2 s |
| Binary size | 1,986,720 bytes | 6,484,128 bytes (+4,497,408) |

The driver is pure Go. It adds `modernc.org/sqlite` and seven indirect modules to
`watch/go.mod`. It is imported only from the test file:
`TestAdmissionCompareKeepsSQLiteOutOfTheProductionBuild` fails if any SQLite package enters
the `cenci` dependency list on `linux` or `darwin`, `amd64` or `arm64`. Every test run of
`internal/capacity` does pay the compile cost on a cold cache.

## Transaction boundary

| Ticket | Relation to the ledger transaction |
|---|---|
| Ledger write | Ticket or branch, slot and quota unit, all in one write |
| #1678 run record | Separate store and lock (`watch/internal/refinerun/`). To be linked by launch ID (a ledger entry has the field; dispatch does not set it today). The generation stays in the run record |
| #1739 supervision record | Separate per-PR record (`watch/internal/babysit/supervision.go`) with its own generation-checked transitions |
| #1740 recovery claim | `claimRecovery` moves that record's generation. It takes no slot or unit; a repair is admitted later through the ledger |

## The launch mark

**A launch that happened keeps its unit.** A launcher killed after the spawn and before
`Confirm` leaves a `reserved` entry, so `reserved` is not proof that nothing was launched.

- The launcher writes a launch mark (`Ledger.MarkLaunch`) before anything is spawned, and
  spawns nothing if that write fails. `Confirm` refuses an entry that holds a unit and has no
  mark.
- A release that only proves the worker gone (`Admit`, `Reconcile` or `ReleaseAbsent`) keeps a
  marked entry's unit and returns an unmarked one's.
- `Release` is the launcher's statement that nothing was spawned, so it returns the unit of a
  `reserved` entry, marked or not.
- A crash between the mark and the spawn keeps the unit: counting one launch too many never
  exceeds the quota.
- A stored run handle belongs to one launch ID. A `Confirm` with a different launch ID and no
  handle is refused with `ErrInvalidRequest` and leaves the entry unchanged.

The proof is `TestUnitStaysChargedWhenTheLauncherDiesAfterTheSpawn` in
`internal/capacity/ledger_test.go`: after the second recovery there are 0 slots and 1 unit.
The comparison prototypes in `admission_compare_test.go` have no mark and still log 0 units.
Dispatch writes it just before it asks tmux for the window (`spawnTracker` in
`internal/dispatch/capacity.go`, #2052); [dispatch-reconcile.md](dispatch-reconcile.md) has
its retry rules.

## Directory sync

**Ledger writes sync the capacity directory after the rename**, because a power loss could
otherwise undo the charge for a launch that happened. A failed sync of it is reported as a
failed write although the file was already replaced, and the caller launches nothing. The
first write also syncs the parent directory, before writing, so a failure there leaves no
file and the next write retries it. Only the ledger does this: the other users of
`Store.WriteFile` gain nothing from a new failure mode.
The tests in `internal/capacity/store_test.go` cover the order and the failure; the sync on
macOS is pending, with the comparison run above.

**Known limit:** the `cenci` state directory's own entry, in its parent directory, is never
synced. When that directory was only just created, a power loss around the very first write
could lose the ledger.
