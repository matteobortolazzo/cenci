# Babysit Tick Logic: Comments vs. Reviews Data Sources

Guidance for refactoring and testing `tick()`, the core reconciliation loop that detects and resolves feedback.

A host enrollment with local mode `off` retains its monitors and holds new automatic workers, behind-branch updates and merges. `pr-only` permits repairs and holds merging. `eligible-automerge` allows the normal merge checks, including the final local-mode reread. Enrollments without a mode retain their previous behavior.

The supervisor rereads the host config on every tick and launch (`localmode.Read`). Entries it cannot attribute to a repo (a null or blank-named entry, `"dispatch": null`, a null or missing `repos`, a top-level `null`) are skipped exactly as the dispatch loader skips them, and another repo's entry never affects this one, so a repo with no valid entry of its own reads as legacy. A config that cannot be read or parsed at all (an I/O error, a file over 1 MiB, invalid JSON, a `dispatch` or `repos` of the wrong shape, an unresolved path) leaves the repo's mode unknowable, since an explicit `off` cannot be ruled out: merging stays denied and new workers and behind-branch updates are held, recorded as `local mode config unreadable: <cause>` (a fixed cause string, never config content). The hold lifts on the first tick that can read the config again; a missing file is the legacy profile, not a hold.

Merge conflicts dispatch `merge-repair` automatically through Claude Opus (`--agent claude
--model opus`), including supervisors armed with Codex or OpenCode, and whatever the repo's
`dispatch.repos[]` enrollment says: `agent`, `planAgent` and `implementAgent` never reach
`merge-repair` (#1738). CI repair, `babysit-review` and `babysit-attention` use the repo
`agent` when the enrollment has one (a configured `mode` with no `agent` defaults it to
`claude`; a legacy enrollment with no `mode` has none) and otherwise the supervisor's arming
agent, and pass no `--model`. The supervisor retains its recorded tmux session and directory.
`WorkHold()` still gates `merge-repair` first (local mode `off`, an invalid config or an
unverified Codex-only handoff). When Claude's built-in `merge-repair` workflow is not
available (a disabled Claude, a build without the workflow, or a supervisor no caller wired
the capability check into, which fails closed), a conflicting PR holds before admission, after
the live-worker and retry-cap checks: no `cenci run`, no capacity permit and no attempt
counted, with `Status` `needs-input`. The reason `merge-repair needs claude` is recorded as
the state's `automergeReason` and in the supervisor log's `held:` line, and
`cenci babysit status` shows `needs-input` (`holdReason` stays reserved for the launch
target holds). The hold is rechecked every tick at the base interval and lifts by itself once
Claude is available again: enable Claude or update cenci, no re-arm needed.
The built-in repair template runs Claude in one-shot print mode, streaming JSON
(`--print --output-format stream-json --verbose`) under `cenci format-stream` (#1604).
On the host the window runs `cenci format-stream -- claude [--model <m>] --print
--output-format stream-json --verbose -- <prompt>`; in a sandbox it runs `cenci
format-stream --sandbox -- cenci open [--model <m>] -- --print --output-format
stream-json --verbose <prompt>`, forwarding `--print` through `cenci open --`.
Completion or failure exits the worker instead of leaving an interactive prompt that
would block retries. `format-stream` renders the stream as readable progress in the
window, stops the agent 3s after the `result` event if it is still running and then
exits, so the window closes by itself (details in the CI repair paragraph below).
Host launches retain the user's configured tool permissions; a denial reports
failure rather than bypassing permissions.
Each successful repair launch records the head SHA. Each tick reads the panes of the
exact recorded tmux session at most once (#1457), lazily, the first time a decision
needs liveness: a conflict, failing checks, a green tick with budget state to reset,
unlaunched review keys, an outstanding review launch (#1472), a launched discussion key
that still has no receipt, or the fleet automerge switch being on (so a live review window
holds automerge). A quiet green tick with automerge off and nothing outstanding, a MERGED or
CLOSED tick and a state with no recorded session never read it. That one `list-panes -s`
read on the recorded socket,
format `#{window_name}\t#{pane_dead}\t#{@cenci-repo-dir}`, supplies CI, merge and review
liveness. Only the trailing `\n` is trimmed, so a row with an empty `@cenci-repo-dir`
keeps all three columns; any other column count, an empty name or a `pane_dead` other than
`0`/`1` is malformed. A pane is this PR's worker only when its window is exactly
`<pr>-ci-repair`, `<pr>-merge-repair`, `<pr>-babysit-review` or `<pr>-address-review`, `pane_dead` is `0`, and its `@cenci-repo-dir`
(written by `cenci run`) is this repository: equal after `filepath.Clean` to the recorded
launch directory or repository root, or in the same git common directory (one bounded
`git rev-parse --git-common-dir` call, only when the paths differ). A live same-name window
that provably belongs to another repository is ignored with a printed note. One whose
`@cenci-repo-dir` is empty, relative, or cannot be resolved is a live writer of unknown
ownership: it suppresses launches, prints and records in `automergeDetail` the instruction
to let that worker finish or to close its window once its edits are preserved (for a
`ci-repair` or `merge-repair` window only, `cenci babysit reset <pr>` re-arms the retry
budget; a review window has no retry budget), and stops blocking when it ends. The note never
echoes the raw repo-dir. The supervisor never kills a worker.
Live workers suppress another launch, including across head changes; missing
windows or retained dead panes permit another attempt even at the same SHA.
Unreadable, empty, truncated or malformed pane inventories fail visibly without
authorizing a duplicate worker. If the recorded session no longer exists, `list-panes`
fails and every tick that needs liveness fails with `workflow launch failed` and
launches nothing. The daemon's recovery scan (Supervision recovery below) restarts a
supervisor lost to a crash, restart or reboot into the live recorded or enrolled session,
only when an eligible supervision record exists in the standard state directory: a refused,
budget-exhausted or policy-held record is not restarted, and a custom `--state-dir`
supervisor is re-armed by hand. It never restarts a live one whose session is gone: that one holds `launch target missing`
with its reset command (Launch target below). Failed launches leave the marker and attempt count
unchanged so the next tick retries. A manually started live repair also suppresses
an initial duplicate and retains the conflict episode across unknown mergeability.

CI repair is a finite worker too (#1455). For failing checks the supervisor runs `cenci run ci-repair "<pr> PR #<pr> (<branch>) has failing CI checks:
<names>. Diagnose, fix, test, commit, and push without force-pushing."` with its
recorded agent, session and directory. The leading token is the validated `State.PR`,
so the window is named `<pr>-ci-repair` (the numeric identity liveness and window
cleanup join on) whatever the branch and check names contain; the prose after it is
unchanged. The built-in templates are one-shot: Claude print mode (`--print
--output-format stream-json --verbose`, through `cenci open --` in a sandbox, both wrapped
in `cenci format-stream`) and `codex exec --json` (#2101). On the host the Codex window
runs `cenci format-stream --agent codex -- codex exec [--model <m>] --json <prompt>`; in a
sandbox it runs `cenci format-stream --agent codex --sandbox -- cenci open [--model <m>]
--agent codex -- exec --json <prompt>`, where the launcher puts the Codex flags after
`exec` and, because the formatter gives it `/dev/null`, attaches with `docker exec` and
neither `-i` nor `-t`. On stderr, so straight in the pane, Codex may print a notice that it
is reading input from stdin; it is harmless for the same reason. Host
launches keep the user's configured permissions, so a denial ends the run with a
reported failure. Before dispatching, the supervisor uses the pane inventory above: a
live `<pr>-ci-repair` or `<pr>-merge-repair` window suppresses the launch and consumes
no attempt; a retained dead pane, or a live sibling such as `42-ci-repair-old` or
`142-ci-repair` for PR 42, does not block; an unreadable inventory fails the tick with
`workflow launch failed` and consumes nothing. With no recorded session the launch fails
with its own error.
A pre-spawn refusal (missing session, grouped session, unavailable Codex adapter)
leaves `ciFixAttempts` and the dedup state unchanged. `cenci run` exit status 3
means the window was spawned but its post-spawn setup failed; the supervisor prints a
warning and counts that as a dispatched attempt, so while that window is live the next
tick opens no second worker. A `@cenci-repo-dir` write failure only warns (`cenci run`
exits 0) and is dispatched too.

The CI retry episode is liveness-based (#1457). A worker that has ended (a dead pane, or
no window) without the checks going green is retried at the same failing head, one
attempt per tick, until `ciFixAttempts` reaches `fixCap`; only a live worker suppresses
the launch, and a head change alone grants no extra attempt. Each dispatched launch
records `lastRepairedCiHeadSha` (history only) and sets `ciRepairTracked`; `cenci babysit
reset <pr>` clears both. A state written by an earlier version has `lastRepairedCiHeadSha`
without `ciRepairTracked`; its worker (possibly a pre-#1455 slug-named window) cannot be
probed, so while it equals the failing head that legacy hold keeps the old same-head
dedup, and the supervisor prints and records in `automergeDetail` the instruction to let
that worker finish in the recorded session or run `cenci babysit reset <pr>`. A different
failing head or the reset ends the hold; a legacy hold does not defer `babysit-review`.
A custom `agents.<agent>.workflows.ci-repair` template is used verbatim, never
rewritten to print or exec mode, so it must itself be finite: a custom worker that keeps
its pane live suppresses every relaunch for as long as it lives, and nothing kills it.
The same holds per side for the formatter (#1604): a config file that sets `args` for a
built-in Claude `ci-repair`, `babysit-review` or `merge-repair`, or a built-in Codex
`ci-repair` or `babysit-review`, runs that host argv exactly as configured, with no `cenci
format-stream` prefix and no added flags, and one that sets `sandboxArgs` does the same for
the sandbox argv. The side the file leaves alone keeps its built-in argv and its formatter.
Overriding only `command`, `sandboxCommand` or `model`, or setting an empty array, keeps
both built-in argvs and the formatter. Every other workflow is never wrapped.

**Worker window lifecycle (`cenci format-stream`, #1604).** `cenci format-stream
[--sandbox] [--agent claude|codex] -- <agent argv>` runs the agent as its child (stdin on `/dev/null`, stdout
piped, stderr straight to the pane) and prints each stream line as readable text:
`[start]`, assistant text, `[tool] <name>: <summary>`, `[tool error]`, `[result]`,
`[error]`, `[raw]` for a line it cannot read and `[cenci]` for the formatter's own notes.
With `--agent codex` (#2101) it reads `codex exec --json` events: the result is
`turn.completed` or `turn.failed` (`[result] completed`, `[result] failed (error)`), and a
top-level `error` event is only an `[error]` progress line, because Codex also prints one
for each reconnect attempt before a turn that then succeeds.
The formatter keeps at most 8 MiB of any one line: past that it prints one
`[raw] … [truncated]` line, discards the rest up to the next newline and never parses the
discarded part, so a process that writes a never-ending line cannot exhaust host memory. A
real read error on the stream (not end of file) is printed as `[cenci] stream read failed:
<err>` instead of being taken for the end of the run.
Once the child has reported its `result`, it has 3s to exit on its own; if it is still
running the formatter sends SIGTERM and, after `sandbox.GraceFromEnv()` (default 5s),
SIGKILL, then exits itself. A stream that ends without a `result` is stopped the same way
and prints `[cenci] run ended without a result (<status>)`. The exit code is 0 for a
successful `result` and 1 for an error result, a missing result or a start failure; 2 is a
usage error. Babysit never reads it. With `--sandbox` (set only for the sandbox argv) the
stop first calls `sandbox.KillLaunch` for this worker's launch, then signals the host
`docker exec` client. Inside tmux (`$TMUX` or `$TMUX_PANE` set) the launch is the one
recorded in the pane's own `@cenci-launch-id`, `@cenci-container` and `@cenci-runtime`
options; on Herdr Core it comes from the run record (below). A launch that cannot be
identified prints `[cenci] in-container agent not stopped: <reason>` and the host child is
still stopped. Without `--sandbox` the formatter reads neither pane options nor the run
record. Because the formatter exits, the tmux window closes:
`cenci run` sets no `remain-on-exit`, and the liveness rule above (`pane_dead`, or no
window) is unchanged. When its stdin is a terminal the formatter also runs `stty -echo`
for its lifetime and restores the saved state on exit, so keys typed into the window do
not echo. The sandbox attach for such a launch is `docker exec -i` for Claude and `docker
exec` with neither `-i` nor `-t` for Codex, never `-it`; see `watch/README.md` for the
rule.

**Cancelling a print worker on Herdr Core (#2105).** A Core terminal has no tmux pane
tags. When a sandboxed print worker is interrupted, or runs past its `result`, with
neither `$TMUX` nor `$TMUX_PANE` set:

- The launch ID is `CENCI_RUN_LAUNCH_ID`, which the Herdr launch exported into the
  terminal. The formatter looks it up with `LookupLaunch` in the host's private run
  record store, and asks the Core in the record's `socket` about the recorded terminal.
  A record without one is checked on the Core at `$HC_TERMINAL_SOCKET`, or on the
  default Core when that is unset; the record's identity check still applies.
  The ID only selects the record; the verified record names the runtime and container
  (see [the identity contract](herdr-run-identity.md)).
- Only a verified run is stopped: `sandbox.KillLaunch` signals the processes carrying that
  launch ID, a late child included, and leaves every other process in the container alone.
- A missing, malformed or unverified ID stops no sandbox process and prints one `[cenci]
  in-container agent not stopped: <reason>` line. A run not yet confirmed counts as
  unverified. The lookup and the kill share one time bound, and neither blocks the exit.
- A terminal that is already gone no longer verifies, and the formatter may be killed
  before it handles the signal. The [launch watchdog](../README.md#refine-and-implement-from-herdr-mobile) stops the agent then.
- Babysit's tmux workers use their pane tags; its [Core workers](#launch-target-1711) take this path.

**Status reports to Herdr Core (#2100).** When its stdout is a terminal and it runs in a
Core terminal (`herdr.InTerminal()`), the formatter also writes Core's OSC 7501 report
with the client name `claude-code`, or `codex` with `--agent codex`: `working` once the
agent has started, `done` at a success `result`, and `error` at an error `result`, when the run ends without one (a
signal before it included) or when the agent cannot start. Each change is reported once,
at the result rather than at exit, and a report holds no output text. A failed write is
ignored. The formatter exits no sooner than 500ms after its last report, because Core
clears the status when the program exits. A tmux window reports nothing, so babysit's own
windows get no status; tracked `cenci run` `ci-repair`,
`merge-repair` and `babysit-review` runs on Core do. A side whose config `args` or
`sandboxArgs` override runs unwrapped gets no report either.

Limits of the batch report:

- Only tracked `cenci run` workers on Core benefit today.
- The 500ms wait can be too short for the daemon. While another owned-run check is in
  flight (bounded at 60s), a success or failure can end as `interrupted` in
  `cenci status`. A start failure may never appear, because a launch that is not yet
  confirmed is looked at again only after 1s.
- Core clears the status when the terminal exits, so the phone may show the outcome for
  only about half a second.
- The report write has no timeout, so a stalled terminal could block it.
- A Claude `result` whose `is_error` is false or absent counts as success, whatever its
  `subtype`.
- Codex exits right after its final event, so a Codex outcome is held only for the 500ms
  above.
- A Codex turn that ends with a question, or with background work still running, reports
  `done`: `turn.completed` is all the stream says about it.
- Run by hand, `format-stream` does not check which client the command is: any command on
  a Core terminal is reported as the `--agent` client, `claude-code` by default.

Known risk: Claude Code can emit an early `result` event for each background-task
notification. The fixed 3s grace starts at the first `result`, so a run that is still
working on a background task could be stopped. The grace is deliberately not adaptive; a
follow-up may key the stop on the child's own exit or on `terminal_reason` instead. On
Core the same early `result` shows `done` or `error` until a later `result` changes it.

A conflict episode allows three repair launches before
opening `babysit-attention` for input (once per head on tmux, once per episode on Herdr Core,
see "Attention on Core" below) while continuing to poll for recovery. A known
non-conflicting GitHub observation clears the episode; unknown mergeability
preserves its retry budget.
The older `conflictNotifiedHeadSha` state field remains readable, but an old
attention notification does not suppress the first automatic repair after upgrade.
Apart from those automatic clears (a fresh green read of the current head, a conflict
episode ending), `cenci babysit reset <pr>` (host-only; refuses inside a sandbox) is the
supported way to zero a paused PR's budget while keeping its feedback bookkeeping. It
also clears `ciRepairPaused`, `ciCapNotified`, `ciRepairTracked` and `branchUpdate` (#1475, the
behind-branch update record below) and the three launch-target hold fields (`targetGoneTicks`,
`holdReason`, `holdDetail`, #1711, see "Launch target" below); with the five budget fields that is
twelve fields in all. A recorded PID that is no longer
running is treated as gone: its stale lock is cleared before the reset re-arms. A lock
naming a live supervisor for the PR, or an empty or unparseable lock, is refused and
nothing is changed (confirm no supervisor is running and delete the lock file to
recover), and a live PID that fails the state-PID check (#2070, under "Stop ends every
supervisor it reports stopped" below) is also refused. The lock refusal names what the lock
holds; an empty one reads `supervisor already running for PR #<pr> (the lock file is empty)`,
and with no recorded PID an unreadable one reads `(the lock file could not be read: <OS error>)`,
keeping the OS error. A
`stopped` state (what `cenci babysit stop` leaves, below) has no agent or budget to
reset, so reset refuses it with the `cenci babysit <pr> --agent <agent>` re-arm hint.

CI repair has its own budget, separate from the merge-repair budget; each is capped
at `fixCap` (3) launches. When a tick reaches the CI cap (failing checks, no conflict hold, no live
CI or merge worker, budget used up, whether or not the head ever changed) the supervisor records a lasting `ciRepairPaused` episode, sets the status to
`needs-input` and opens one `babysit-attention` session for that episode, marked sent in
`ciCapNotified`. The session is not reopened on later failing heads, on retried
reads or across supervisor restarts. If the launch fails, the cap and the automerge reason
`workflow launch failed` stay, the tick returns the error and `Run`'s retry backoff tries the
notification again. On tmux `ciCapNotified` is set only after a successful launch; on Herdr
Core it is saved before the launch ("Attention on Core" below). The
supervisor does not exit and keeps its PID. While CI repair is paused every tick still
reads the PR and its checks, reconciles review feedback, runs merge repair on its own
budget (conflict repair goes first) and detects MERGED or CLOSED. A notification still
pending while a conflict hold is active or any CI or merge worker is live (the merge-repair
cap attention included) waits until none is, and opens at most once per episode.

The episode ends only on a fresh green read of the current head, taken in that tick, on
a tick with no conflict hold and no live CI or merge worker. That includes a failed check
that is rerun green at the same head with no push. It resets `ciFixAttempts`,
`ciRepairPending` and both markers, and the status goes back to `running`. A green read
taken while a worker is live changes none of that: it may still push, so `ciRepairPending`
stays set and automerge is held with the reason `branch repair worker still running` (the
`review` stage, ahead of `CI repair pending`; any unknown-ownership note still reaches
`automergeDetail` when automerge is disabled). Pending, unknown (for example a `cancel` bucket),
zero checks, read errors, a head change alone, a restart, a push, a poll and an attention
launch never reset it, and a head change alone never authorizes a merge. A status file
written before the markers existed (`needs-input`, `ciFixAttempts` at the cap, empty
`conflictNotifiedHeadSha`) is read as already paused and notified when the supervisor
loads it, so arming it again does not open a second attention session.

A live CI, merge or review worker for this PR suppresses every other branch writer
(merge-repair, ci-repair, babysit-review) for the whole tick, across head changes, and at
most one writer launches per tick. With none live the priority is an observed conflict
(merge repair), then failing CI (ci-repair), then pending review feedback
(babysit-review), which also waits while CI repair is eligible, so its wait is bounded
by `fixCap`. A conflict seen
while this PR's CI worker is live launches nothing but records the conflict episode, so
a later unknown mergeability keeps CI and review deferred. A known non-conflicting read
while this PR's merge-repair worker is still live keeps the episode
(`conflictRepairHeadSha`, `conflictFixAttempts`) and keeps CI and review deferred; it is
released on the first clear tick after that worker has ended, and a later conflict starts a
fresh episode. While conflicting, or while mergeability is unknown during a conflict
episode, CI repair and review dispatch wait for merge repair. Deferred CI work consumes
neither its retry budget nor its dedup state, so a failing
check at the same SHA can dispatch after the conflict clears. Review feedback
remains pending and unlaunched until it can dispatch safely. Neither repair launch
nor a changed head counts as proof that CI or review feedback has been resolved;
the existing automerge gates still apply.

The per-PR liveness above sees only this PR's windows. Another launcher can still be
writing the same branch, so the ledger-locked admission below also checks the branch
(`headRefName`) across launchers: a dispatch worker holding that repo and branch defers
the repair with the reason `branch writer active`, and dispatch skips a ticket whose
recorded pipeline branch a babysit repair holds, with the same reason. The per-PR check
and this one run in the same critical section as the capacity check, so they cannot
disagree. A dispatch pickup with no recorded branch skips the branch check (the ticket
exclusivity still applies).

## Capacity: the shared worker limit (#1469)

Every branch-writing launch (`merge-repair`, `ci-repair`, `babysit-review`) reserves a slot
in the shared admission ledger, `$XDG_STATE_HOME/cenci/capacity/ledger.json`, immediately
before `launch()` runs `cenci run` (`admitRepair`, `internal/babysit/capacity.go`).
`launch()` itself refuses to run any of the three without a permit of its own kind, so a
new call site cannot start an uncounted worker. The slot counts against
`dispatch.concurrencyCap` (the machine cap, default 3) and, for a repo listed in
`dispatch.repos[]`, its `concurrencyCap` (clamped to the machine cap); a repo absent from
`dispatch.repos[]` is bound by the machine cap only. The count is the one dispatch uses:
ledger entries, plus running sessions no entry accounts for (manual workers included),
plus orphaned container sessions. Supervisor processes and sessions in a non-running
status count zero. A machine cap of `0` (the pause) admits no repair. A repair is admitted
when one slot is free, first come first served. `babysit-attention` is a human attention
prompt, not branch-writing work, so it is never charged and takes no permit. Nested LLM
subagents inside a worker are governed by their own bounded fan-out, not by this cap: a
worker holds one slot however many subagents it starts. Lowering a cap never terminates a
worker or a repair; admission only waits until used slots drop below the new cap.

Every tick of a live PR first lets the ledger release the reservations a complete tmux
inventory proves gone (the supervisor's own socket and every socket the ledger names; a
ledger with no entry costs no tmux read), whoever made them, so the next admitter sees the
freed slots. The limits are re-read from the fleet `config.json` at every admission, and
the daemon snapshot, the orphan count and the inventory are read just before the ledger
lock is taken, never inside it.

**Herdr Core entries.** A repair on Herdr Core is an entry with `socket` `herdr-core` and the
launch ID and repository-scoped window set at admission; `cenci run --reservation <holder-id>`
launches under it ([Core launches](#launch-target-1711)). Its slot is judged from run evidence, never a tmux
inventory: kept while the run is active, starting or unknown, freed once after a proven exit,
and released when there is no record and Core says no terminal has its name. An unreadable run
store or a silent Core keeps it. When `cenci run` returns, its
[result](#launch-target-1711) settles the slot. A run
that ended without an exit code (killed or timed out) keeps the slot, because its
`herdr-core` child may still create the terminal: a confirmed entry with no confirmed run
record is kept for a 2-minute grace from its confirmation before the rules above apply. A
launcher that died in the middle of the spawn gets the same grace: a `reserved` entry that
carries a launch mark, whose launcher is gone and that has no confirmed run record keeps its
slot for 2 minutes from the mark, and after that only run evidence frees it. A marked entry
whose launcher lives gets no grace, and nor does an unmarked one. Dispatch and a supervisor's
Core repairs write the mark before anything is spawned. The
grace is a heuristic: an orphaned child slower than that can still create a terminal that is
not counted. A ledger that cannot be read after `cenci run` returns leaves the reservation
for the next tick. A Core entry is never adopted, and it
absorbs at most one joined daemon session (matched by terminal address). Reading the evidence
takes no lock. A run is read through the Core its record stores
([which Core is read](herdr-run-identity.md#which-core-a-run-is-read-from)); an entry with no
record is read through the Core the entry names in `coreEndpoint`, which a repair sets from the
supervisor's recorded endpoint, and only an entry that names none is asked of the reader's own
Core. The exception: a confirmed record of another launch in the same repository with the
same terminal name and an empty `socket` frees the slot without a probe. Either probe
(`herdr-core get`) can start Core, from `cenci dispatch status` too.

A refused repair is a **capacity wait**. The supervisor prints `PR #<pr>: <reason>; <kind>
waits for capacity, no window opened` (the reason is `concurrency cap reached` when the host
is full), records `capacityWait` (`reason`, `since`, `refreshedAt`) in its state for every reason, and,
only when the reason is `concurrency cap reached` (the host is full), writes a wait record to
the ledger. Any other refusal (a writer on the branch, the repo cap, an unreadable limit or
snapshot) is not a wait for a slot the repair could use, so it leaves no ledger wait, and a
wait the PR already held is dropped, so it cannot throttle dispatch into another repo. Nothing
is consumed: `ciFixAttempts`, `conflictFixAttempts`,
`lastRepairedCiHeadSha` and the conflict episode are unchanged, and pending feedback keys
stay in `pendingCommentKeys`, unlaunched, with no review nonce minted. The tick stays at its
base poll interval, so the repair is retried on the next poll. A wait record holds no slot.
It is refreshed on every tick the repair is still refused and expires after 3 poll
intervals (3 times the supervisor's sleep, one minute at least) without a refresh. It is
dropped on the first tick that no longer needs a repair, when the PR merges or closes
(before the state file is removed), and by `cenci babysit stop <pr>`. Waiting repairs have
priority over new dispatch pickups: dispatch admits only when its free slots exceed the
live wait records, while a repair needs a single free slot, and waiting repairs do not block
each other.

A wait record is owned by the process that wrote it, the supervisor (`ownerPid` and
`ownerStart`, the pid and `/proc/<pid>/stat` start time the ledger also records for an
entry's launcher; a refresh by another process takes the ownership over). A supervisor killed
without cleaning up therefore does not leave dispatch one slot short until the wait expires:
a wait whose owner is dead, or whose pid now has a different start time (a reused pid), is
dropped by the next `Admit`, `Reconcile` or `Wait`, and a dispatch `Admit` with exactly one
free slot is then admitted. Where the start time cannot be read (`ownerStart` empty), a wait
is dropped only when its owner pid is not alive, and otherwise expires by time. A wait of a
schema 1 ledger (`ownerPid` 0) has no owner: it is never dropped by the owner check, only at
`expiresAt` or by `DropWait`. A live owner's wait keeps the priority rule above unchanged.
`ledger.json` is schema 4 (the owner keys arrived with schema 2, `coreEndpoint` with schema 4;
schemas 1 to 3 are still read). An older binary, or an older
supervisor that is still running, reads it as unreadable and admits nothing until upgraded or
restarted (`watch/README.md`).

The wait reasons fail closed: whenever the host's load cannot be known, nothing is admitted
and the reason says why.

| Reason | Meaning |
|--------|---------|
| `concurrency cap reached` | the machine cap is full |
| `repo concurrency cap reached` | the PR's repo reached its `repos[].concurrencyCap` |
| `worker already reserved` | another launcher holds a slot for this PR |
| `branch writer active` | a worker of the other launcher family (dispatch) holds this branch, or a live writer was observed |
| `capacity observation unavailable: daemon snapshot` | the daemon is not running or did not answer a snapshot within 5s |
| `capacity observation unavailable: orphaned container sessions` | the orphan count failed |
| `capacity limits unreadable: <reason>` | the fleet `config.json` is unreadable or invalid |
| `capacity launch target unresolved: <reason>` | the tmux socket or launch directory `cenci run` would use cannot be resolved (`$TMUX` with an empty socket field, or a working directory that is gone) |
| `capacity ledger unreadable: <path>: <reason>` | the ledger is corrupt (a bad entry or wait is named by position and failing check, never a value), has an unknown schema, is symlinked, was replaced by a writer on all three read attempts (`a capacity file kept changing while it was read`) or its lock was not taken within 5s; it is never reset automatically (manual recovery: `watch/README.md`) |

The entry names the socket and directory `cenci run` will record for the window, because the
ledger matches a window by socket, name and directory: an empty recorded socket is
`tmux.ResolveSocket()` (the first field of `$TMUX`, else the cenci socket) and the recorded
`--dir` is made absolute (else the supervisor's working directory), the way `cenci run`
resolves them. When the empty socket or the directory cannot be resolved, the repair waits
with `capacity launch target unresolved: <reason>` and nothing is stored. (A recorded socket
that is not a valid path is refused by `launch()`'s own re-check with its typed error, as
before; its transient reservation is released.)

A restarted supervisor adopts its own entry (same repo, PR and kind) left by a killed
predecessor instead of admitting a second one; an entry of a live foreign launcher is never
adopted. Adoption makes the entry a launch in flight again: it is `reserved` with the adopter
as its launcher and its `updatedAt` is now, so no inventory, however fresh, can release it
before the adopter confirms or releases it (a supervisor never adopts while this PR's worker
is live, so a running worker keeps its `confirmed` entry). After the launch, once `cenci run`
ran, whatever its exit status (3 means the window exists), the reservation is confirmed to the
deterministic window `<PR>-<workflow>`, and only a later complete inventory showing no such
window frees it. When `cenci run` never ran (for example `launch()` refused with `no tmux
session was recorded`), a fresh reservation is released, but an **adopted** one is restored,
never deleted: the predecessor's entry may be a `confirmed` one with a live worker (with no
recorded `LaunchSession` the supervisor reads no inventory for its own socket, so adoption
could not tell), and releasing it would undercount that worker. `Ledger.Restore` puts the
entry back to its pre-adoption `state`, `launcherPid` and `launcherStart` (carried in memory
on the permit as `PrevLauncherPID`/`PrevLauncherStart`; the file format is unchanged) and
sets `updatedAt` to now, so an inventory read before the restore cannot judge it. It changes
the entry only while it is still `reserved` and launched by this supervisor, so an entry
another process or a confirm already took over is left as it is, and it creates nothing: an
entry that is gone is logged with the existing `reservation is missing from the ledger`
line below and none is created. A restored entry is left to the ordinary release rules: a
`confirmed` one is freed by a complete inventory with no matching live window, and a
`reserved` one also needs its (dead) predecessor launcher, as before the adoption. A restore
that fails twice leaves the entry `reserved` under this supervisor, and the next tick's
self-heal (below) settles it from the entry's own socket inventory, which is correct whether
the worker is live or gone.

A `Release`, `Restore` or `Confirm` that fails with a transient error (the store lock was busy or the
store was briefly unreadable) is retried once after a short pause, the same bounded retry
dispatch uses (`capacity.RetryTransient`); a permanent error (a corrupt or unknown-schema
ledger, an invalid request) is not retried. A `Confirm` whose entry is no longer in the
ledger logs `capacity reservation is missing from the ledger (removed or reset)`: the
ledger file was removed, reset or replaced, and the worker is counted only while the daemon
sees it running. One that still fails leaves the entry `reserved` and the log line says so
(after a transient error the next tick retries it; after a permanent one, which also fails
the next tick's ledger read, the line points at the `capacity ledger unreadable` line and the
manual recovery in `watch/README.md`):
the entry's launcher is this supervisor, and a `reserved` entry is freed only when its
launcher is dead, so no inventory frees it while the supervisor runs; it holds its slot,
`repairWorkerLive` reads true and a repair of a different kind for the PR is refused `worker
already reserved`. The supervisor therefore settles its own stranded entry at the start of
the next tick, before any admission (the tick is synchronous, so nothing it launched is still
in flight), from the inventory the tick reads anyway: for a `reserved` repair entry of this
PR whose launcher is this supervisor (its pid and start time, the ledger's own ownership
rule, so a reused pid is not), a worker window that is running confirms it
(`capacity: confirmed the <kind> reservation left reserved by an earlier failed settle`), a
complete inventory read after the entry last changed with no live worker window releases it
(`capacity: released the <kind> reservation ...`), and an inventory that cannot say (a socket
not read, an incomplete or malformed listing) leaves it for a later tick. A settle that fails
again is logged as `the <kind> reservation could not be settled (<reason>); it stays
reserved` (a confirm whose entry is gone is logged as missing from the ledger instead). An entry of another PR, another repo, a dispatch worker or another live launcher
is never touched, and a dead launcher's entry is the adoption path's, not this one's.

`cenci babysit status <pr>` adds an `activity` key to its one JSON object, derived from the
persisted state alone (no tmux or ledger read), with this precedence: `needs-input` (the
persisted status is `needs-input`), then `repairing` (`repairWorkerLive`), then
`waiting-for-capacity` (a `capacityWait` refreshed within 3 poll intervals), then
`monitoring`. Every existing key is unchanged, and the state fields `capacityWait` and
`repairWorkerLive` are additive `omitempty` fields with no schema bump. `repairWorkerLive`
is true when the tick launched a repair or saw a live `<PR>-ci-repair`,
`<PR>-merge-repair` or `<PR>-babysit-review` pane. A quiet tick that needed no decision
reads no pane inventory (#1457) and so observes nothing; it takes the flag from the ledger
instead, after its own release of the entries a complete inventory proves gone: true while
the ledger still holds a repair entry of this PR, so a repair that is still running keeps
reading `repairing`, and false once that entry is released (the worker is gone). When the
ledger cannot be read, nothing proved the worker gone and the previous value stands. A
repair worker with no ledger entry (launched before the ledger existed) reads
`monitoring` on a quiet tick until a tick that probes.

## Behind-branch update (#1475)

A PR whose branch is behind its base used to hold forever at `PR branch is behind base`. The
supervisor now catches it up itself, once per observed (head OID, base OID) pair, with one
server-side update that is never a rebase and never a force-push. The code is
`internal/babysit/branchupdate.go`; the call sits in `tick` right after the conflict and CI
repair decisions, because conflict repair owns the branch first.

**When it happens.** Only for a clean `BEHIND` PR: `mergeStateStatus` `BEHIND` and `mergeable`
`MERGEABLE`, with a known head, base and head branch name and no live branch writer. The call
is the GraphQL `updatePullRequestBranch` mutation, issued through `gh api graphql` with
`updateMethod: MERGE` and `expectedHeadOid` set to the head this tick observed, so a push by
anyone else between the read and the call is refused by the server and never merged over. It
is not `gh pr update-branch` (which re-reads the head itself and pins to that) and never uses
`--rebase`. Just before the call a preflight query re-reads the PR's node id, head, base,
merge-queue state, fork state and `mergeStateStatus`; if the head or base differs from the tick's
first read, or the PR is no longer `BEHIND`, the tick makes no call and logs `branch update
skipped: ...` (the next tick re-evaluates from fresh reads). An update targets the PR's own
`baseRefName`: a stacked PR is caught up against its base, never retargeted, and the merge
policy still holds it with `PR base is not the default branch`.

The update never writes `automerge:ok` or any other merge grant. It runs the same way with the
fleet `automerge.enabled` on and in PR-only mode, as part of ordinary supervision (there is no
separate setting; an armed PR under the usual enrollment and automatic-work controls gets it),
and a PR updated with automerge off is never merged.

**Conflicts.** A `CONFLICTING`/`DIRTY` PR makes zero update calls: it opens the existing bounded
`merge-repair` episode (three launches, then input needed, above). A PR that turns `DIRTY` after
an update, for example through a base race, goes to that episode too, not to another update.
While a conflict episode is held, or `mergeable` is `UNKNOWN`, no update is made.

**One attempt per pair; the cap of three.** The record is `State.BranchUpdate` (`branchUpdate`
in the JSON, additive and `omitempty`, no schema bump): the pair `headSha`/`baseSha` the last
attempt was made at, its `outcome` (`issued`, `updated`, `failed`, `unsupported`),
`failedAttempts`, `reason`, `attemptedAt` and `notified`. A pair gets at most one attempt,
whatever it came to: polls and supervisor restarts at the same (head, base) make no second call.
A new base OID (or a new head) is a new pair and starts one new attempt.

- A successful call is recorded `issued`, logged `branch update issued for head <h> on base
  <b>`, and settled by a later tick's read: a head that moved off the attempted one records
  `updated`, zeroes the failure streak and ends the update. The merge commit is created
  asynchronously, so a successful call whose re-read head is unchanged stays `issued`: it is
  never recorded as updated, it makes no second call, and the tick stays actionable until the head
  moves. The babysit-review launch waits out the tick that issued the update.
- Any `gh` or API error, a timeout and a server rejection (an `expectedHeadOid` race
  included) is one failed attempt: `branch update failed (attempt N of 3): <reason>`, with the
  cause sanitized to one line. The third consecutive failed attempt across base movements is the
  exhausted hold below.
- `UNKNOWN` mergeability, a failed PR read, an unknown head or base, a failed or stale
  preflight read, an unreadable capacity ledger and any deferral consume no attempt.

**Deferral to a live writer.** The update spawns no worker, so it takes no capacity slot, but it
never writes a branch another writer holds. It defers, logging `PR #<pr>: branch update
deferred: <writer> active`, when any of these is true: a `<pr>-ci-repair`,
`<pr>-merge-repair`, `<pr>-babysit-review` or `<pr>-address-review` window is live in the
recorded session (the same per-tick pane read as above); a repair was launched this tick or was
refused for capacity and will launch later (`a repair is waiting for capacity`); or the shared
capacity ledger holds an entry for this repo and `headRefName`, whatever its kind, dispatch's
or babysit's (the `<writer>` is that entry's kind). An unreadable ledger cannot say there is no
such writer, so it defers too, with the ledger's reason. A deferral consumes nothing; the next
tick tries again. Two supervisors for one PR cannot both run (the supervisor lock), so one (head,
base) pair never sees two calls.

**Unsupported and exhausted holds.** Two outcomes need a human and are sticky: no further
update is made at that PR until `cenci babysit reset <pr>`.

- *Unsupported*: a cross-repository (fork) PR, a PR in a merge queue, or an update the server
  refused with a GraphQL `FORBIDDEN` error (branch protection or the token's permissions).
  Recorded `unsupported` with the reason `cross-repository PR`, `merge queue` or `branch
  protection`; the status reads `input needed: branch update unsupported (<reason>)`.
- *Exhausted*: three consecutive failed attempts. The status reads `input needed: branch update
  attempts exhausted`.

Each hold sets status `needs-input`, appends its note to `automergeDetail` and opens one
`babysit-attention` session (the `babysit-attention` notice), once per hold, marked in
`notified`. A failed launch fails the tick and is retried on a later one. On tmux `notified` is
set only after a successful launch; on Herdr Core it is saved before the launch ("Attention on
Core" below). The note ends
`; update the PR branch yourself, then cenci babysit reset <pr> re-arms the branch update`. The
hold survives a restart (a re-armed supervisor starts as `needs-input`) and `cenci babysit stop`
(which keeps the record, above). `cenci babysit reset <pr>` clears the record, so a PR that is still `BEHIND` is tried
again once. Neither hold clears by itself, not even when the head or base moves (for example
after you update the branch by hand): the reset is the recovery.

**Restart safety.** The attempt is written to the state file before the call (the `Run` loop calls
`tickWith` with a checkpoint; `tick` is the wrapper that passes none). A supervisor that dies between the call and its next save restarts to find
that pair already attempted and makes no second call; the next tick's read settles it as
`updated` or leaves it `issued`. A checkpoint that cannot be written makes no call and the tick
returns the error.

**The merge gate is unchanged and stricter.** The `mergeable` stage now holds `PR branch is behind
base` whenever `mergeStateStatus` is `BEHIND`, even when `mergeable` is `MERGEABLE`, so a green
behind PR can no longer reach `gh pr merge` on a stale base. After an update the PR waits on the
checks and feedback of the new head (a check in the `pending` bucket holds), and the final
`recheckAutomergeInputs` still re-reads the head (the `--match-head-commit` pin), CI buckets,
feedback state, repo policy and the per-ticket grant on the new head: a change in any one holds
the merge under that gate's own reason. No command in this path pushes with force, resets,
stashes or discards.

**The check set must settle before the merge (#1622).** On a repository that cannot mark status
checks as required, GitHub gives no backstop when later jobs have not registered yet (a first job
that fans out through `needs:`, or a second workflow that registers a few seconds after the first
finishes). So `recheckAutomergeInputs` reads `gh pr checks` `checkSettleReads` times (3), separated
by `checkSettleInterval` (20s, through the `sleep` seam), about 40s in all and below the 1-minute
minimum tick interval; the last read is the check list the recheck evaluates. The sorted multiset of
check names must be identical on every read (order is ignored, a duplicated name counts). A
difference holds the merge under `CI check set changed while settling`, a `ci`-stage hold with no
failure class that retries on the next tick; its detail names the read and the added and removed
checks. The verdict is evaluated before the bucket classifier, so a changed set that also has a
`pending` check reports the settle reason, while a `pending` to `pass` move on unchanged names is not
a change. A failed settle read holds under `CI checks unreadable`. The settle window is pinned to the
head the recheck's `gh pr view` reported: the merge-queue probe runs after the settle reads, and its
`headRefOid`, when non-empty and different, holds under `PR head commit changed since evaluation`
(an empty one does not hold on its own; `--match-head-commit` still pins the merge). The window is
bounded: a check that registers more than about 40s after the first read is still missed.

## PR discussion, the review worker and receipts (#1472)

Ordinary PR discussion is a fourth feedback source, read next to inline comments and
reviews. `cenci run address-review` still works for a human and keeps its behavior, but
the supervisor no longer launches it: its review worker is `babysit-review`, finite and
nonce-bound.

**Ingestion.** Every tick, after the inline-comment and review reads, the supervisor reads
`repos/<repo>/issues/<pr>/comments` through the same paged, completeness-signalled helper,
and the final pre-merge recheck reads it again (read-only: it never consumes a receipt). Each
comment is a `discussion:<comment id>` key. Its revision is the hex SHA-256 of the body, and
the state keeps a seen-set of `(key, revision)` (`discussionRevisions`), not a `>=` timestamp
watermark, so two comments with equal timestamps returned on different ticks both register
and an edit is detected. Only two mechanical exclusions apply: a `[bot]` login, and a comment
whose first line is the cenci banner (which covers every receipt). A human quoting a banner
or a receipt marker below their own first line is ordinary feedback. Every other comment is
pending; whether it is actionable is the worker's call, recorded as `no-action`. Discussion
keys never go through review-thread lookup, so a state holding only `discussion:` keys makes
no `gh api graphql` call in a tick.

An edit to a pending key leaves `launchedFeedbackKeys` (a new episode, so a new launch for
the new revision). An edit to an addressed key drops its receipt and moves it back to
pending under `review feedback reopened`. A pending comment GitHub no longer reports holds
under `review feedback state unknown` until `cenci babysit resolve` clears it (below); an
already-addressed discussion comment that a complete read no longer reports is pruned with no
hold, together with its `discussionRevisions` and `discussionReceipts` entries. That covers a
deleted comment and also one edited so it no longer qualifies (for example a first line that makes
it a cenci banner). It is not new work, and `untrustedLaunchCounts` is kept, so a re-reported key
stays capped. If the comment is restored or reported again it is a new pending key and launches
one more review. A hold on it would have no recovery, because `resolve` only accepts pending keys.
An incomplete read prunes nothing, and an addressed
`comment:`/`review:` key GitHub stops reporting is never pruned and still holds (#885). A state written before this feature has no discussion
fields: its seen-set is empty, so on its first tick every non-excluded human discussion comment
is pending and launches (one burst on upgrade).

**Launch.** A review launch needs keys in `pendingCommentKeys` but neither in
`launchedFeedbackKeys` nor in `heldUntrustedKeys` (the trigger is pending minus launched minus
held-untrusted keys; see Author trust), a complete discussion read, no conflict hold, no CI
repair launched this tick and no live writer. The call is `cenci run babysit-review "<pr> --receipt-nonce
<nonce> discussion:<id>=<sha256> …"`, pinned `--unattended`. The nonce is 32 hex characters
from `crypto/rand`, minted per launch; each discussion key rides with its revision, so the
worker echoes what it was given.

**Author trust.** The worker is unattended and reads untrusted text, so it may only act on
feedback from someone with write access, and the supervisor enforces that in Go for every key
type (#1539). Building a launch, it looks up each candidate's author through the per-tick
permission resolver (one lookup per login per tick): a `discussion:` key's comment author, a
`comment:` key's inline-comment `user.login` and a `review:` key's review `user.login`, the
last two read from the tick's already-fetched lists. A key whose item is missing from that read
or whose login is not a valid GitHub login is denied with no `gh` call. An author who is
definitely denied (the lookup answered something other than `admin` or `write`) is untrusted; an
untrusted `discussion:` key is marked `:untrusted` in the launch argument,
`discussion:<id>=<sha256>:untrusted`, while a trusted author's token is unchanged and
`comment:`/`review:` keys carry no token. A lookup that fails (a `gh` error, a timeout, an
undecodable answer) is not a denial: that key is skipped for this launch, left pending and
unlaunched, so the next tick looks again (with every candidate skipped there is no launch that
tick and no nonce is minted), and `automergeDetail` notes `author permission lookup failed for
<key>; will retry`. Trust is default-deny: the launch records the keys whose author was granted
as an allow-list, `reviewLaunch.trustedKeys` (additive, no schema bump; it now covers
`comment:` and `review:` keys as well), and a key in the launch that is not in it is untrusted,
so a state with no such record (a launch saved by an earlier build) reads as untrusted, never as
trusted. For an untrusted discussion key the worker never changes code, pushes or posts
replies: its outcome is `no-action` (the comment requests nothing) or `blocked` (a write-access
human must decide), and the supervisor refuses an `addressed` outcome for it (see Receipt). The
worker still checks each author's permission itself, as defense in depth.

*No untrusted-only launches.* Untrusted keys ride along only with a trusted one. When no
candidate has a trusted author, nothing launches and no nonce is minted: every untrusted
candidate is held for a write-access human in `heldUntrustedKeys` (additive state). A held key
stays pending, so automerge holds under `review feedback pending`, status is `needs-input` and
`automergeDetail` names the recovery: `cenci babysit resolve <pr> discussion:<id>` for a
discussion key, and "resolve `<key>` on GitHub, then run `cenci babysit resolve <pr> <key>` if it
was resolved as the automation login" for each `comment:`/`review:` key (#862, see Resolution
actor below). Such a key moves to addressed through the ordinary feedback path once GitHub's
resolution passes the actor rule, and leaves the held set (status returns to `running` once
nothing else needs a human). A held key is never in `launchedFeedbackKeys`, so
it never raises `review worker ended without receipt`. When no candidate is trusted but some
lookup came back unknown, nothing launches and the unknown key is retried next tick; denied
candidates are held once that lookup settles. The held set is left out of the launch trigger, so
a held key is looked at again only when a human acts: an edit or reopen of a held `discussion:`
key releases it, and the tick that reads the edit looks its author up afresh (still denied: held
again with its launch count kept; now `admin`/`write`: launched as trusted). A `[bot]`
author's inline comment or review is still excluded from detection and triggers no lookup.

*Untrusted launch cap.* An untrusted `discussion:` key rides in at most `fixCap` (3) launches
across all of its edits, counted per key in `untrustedLaunchCounts` (additive state; every
dispatched launch counts, `cenci run` exit status 3 included). Once a key is at the cap and its
author is still denied it is held like an untrusted-only key, so an outside author editing one
comment over and over cannot drive unbounded launches. Trusted `discussion:` keys never count:
a write-access author's edits keep launching once per revision. The count is kept when a
held key is edited and survives `reset`. A key already at its cap stays held even on a tick where
an unknown lookup defers holding the other untrusted candidates.

A launch carries at most 40 discussion keys. The rest stay
pending and unlaunched and go out on a later tick with no live writer (a deferred launch, not
a retry policy). A key whose comment is no longer on the PR at its recorded revision is not
launched.
`comment:` and `review:` keys ride in the launch record only; the worker resolves them from
GitHub. The built-in template runs Claude in `--print --output-format stream-json --verbose`
mode and Codex in `exec --json` mode, both under `cenci format-stream` (the window closes
when the formatter exits), so the window ends. The launch records the nonce, the launch time, the key set and the PR head it
started from (`reviewLaunch.headSha`, used by the head-move hold below) in `reviewLaunch`
and adds the keys to `launchedFeedbackKeys`; a nonce it supersedes before consumption is
recorded as consumed, so a late receipt for it is rejected. `cenci run` exit status 3 counts as
dispatched. Any other failure consumes nothing: no nonce is saved and the keys stay
unlaunched.

**Receipt.** The worker posts one comment per launch:

```
> 🤖 **cenci** — review receipt posted by `/cenci:address-review` (babysit-review).
<!-- cenci-review-receipt:<32-hex nonce> -->
head: <40|64-hex>
- discussion:<id> revision=<64-hex> outcome=<addressed|no-action|blocked|failed>
```

The parser drops blockquote lines first and requires exactly one marker line and exactly one
`head:` line. A line starting `- discussion:` that does not match, or a duplicate key, rejects
the whole receipt. A receipt may list zero keys (a launch that carried only `comment:` or
`review:` keys); it consumes the nonce and moves nothing. A comment with no marker line is
not a receipt and produces no rejection. Receipts are checked in comment-id order, and one is
accepted only when all of these hold:

- its nonce equals the outstanding launch's nonce and has not been consumed;
- it is unedited (`updated_at` equals `created_at`);
- `created_at` is strictly after the launch time truncated to the second;
- its author's collaborator permission is exactly `admin` or `write` (`read`, `triage`,
  `maintain`, `none` and anything unrecognized are denied, recorded as `author lacks write
  permission`; the lookup runs only for a comment carrying the outstanding nonce). A lookup
  that fails (a `gh` error or timeout, an undecodable answer) is a distinct, also fail-closed
  rejection, `write permission lookup failed; will retry`: it does not consume the nonce, so
  the same receipt is accepted on a later tick once the lookup answers.

An accepted receipt consumes the nonce (`consumedReviewNonces` maps it to the receipt's comment
id) and then applies per key. `addressed` and `no-action` move a key to
`addressedCommentKeys` when the key was in the launch's set and the listed revision equals the
comment's current body hash; the state records, per key, the comment id, revision, processed
head SHA, outcome and receipt comment id (`discussionReceipts`, source `receipt`). A key outside
the launch's set, with a stale revision or with no current comment is left unchanged. A stale
revision therefore leaves the key pending, and a new episode launches once the worker ends.
`blocked` and `failed` keep the key pending and launched (no relaunch for the same revision),
set the status to `needs-input` and name `cenci babysit resolve <pr> <key>` in
`automergeDetail` (the automerge reason stays `review feedback pending`). An `addressed` outcome
for a discussion key in the launch that is not in its `trustedKeys` is not accepted as
addressing it: the receipt is still authentic and consumes its nonce, but that key is recorded
as `blocked`, stays pending and launched, sets `needs-input` and names `cenci babysit resolve
<pr> <key>`, and a note says its comment author is not recorded as having write permission so
the receipt cannot mark it addressed. `no-action`,
`blocked` and `failed` are accepted as reported for an untrusted key. Recovery: a write-access
human reads the comment, handles it or decides it needs nothing, and runs `resolve`. The
`:untrusted` suffix lives only in the launch argument; the receipt grammar is unchanged. A rejected receipt addresses nothing, launches nothing and is recorded in
`automergeDetail` as `receipt comment <id> rejected: <reason>`: a wrong, unknown or superseded
nonce, a consumed nonce reused (the comment that consumed it is skipped silently on later
ticks; any other carrying it is a rejection), an edited receipt, one created before the launch,
an author without write permission, or a malformed grammar. A receipt posted while its worker
pane is still live addresses its keys, but automerge stays held with `branch repair worker still
running` until the pane ends. The outstanding launch is cleared once its nonce is consumed (or
none of its discussion keys is pending), its window has ended and its head-move check (below)
has run; it is never cleared in the
tick that created it, so a launch carrying only `comment:` or `review:` keys (settled the moment
it exists) stays outstanding until the worker's zero-key receipt consumes its nonce, or, with no
receipt, until a later tick sees its window ended.

**Nonce pruning (#1539).** On a tick whose discussion read is complete (never a truncated one,
which cannot say which receipts are still on the PR), `consumedReviewNonces` shrinks to the
nonces a receipt marker in a current PR conversation comment still carries, plus the
outstanding launch's nonce whether or not a comment carries it; the prune runs at the end of the
tick, after any launch. A kept nonce keeps its comment's silent skip or its `nonce already
consumed` rejection (a superseded nonce, recorded with comment id 0, stays while its late
receipt comment is on the PR). A pruned nonce can only come back in a new comment, which is
rejected as `nonce is not the outstanding launch's` and addresses nothing.

**Liveness and priority.** `<pr>-babysit-review` is a counted branch writer beside
`<pr>-ci-repair` and `<pr>-merge-repair`, under the same ownership rule. A live review
window makes zero `ci-repair`, `merge-repair` and `babysit-review` launches, at an unchanged
head, after a head change and after a stop and re-arm that reloads state. A conflict seen
meanwhile records `conflictRepairHeadSha` and launches nothing, and the first tick after the
window ends launches `merge-repair` before any `ci-repair` or `babysit-review`. A discussion
comment created while the window is live is pending but unlaunched, and the earlier receipt does
not address it (it is outside that launch's key set); the first tick after the window ends
launches it. A live `<pr>-address-review` window (human-launched, or interactive and launched
before an upgrade) also blocks every supervisor launch and automerge with `branch repair worker
still running`, and because it never exits by itself its note always adds that you can close
it once its edits are preserved. Liveness covers only windows in the recorded tmux session: a
`/cenci:address-review` typed into an unnamed window cannot be detected. An unreadable pane
inventory, or a recorded session that no longer exists, makes zero launches and records `workflow
launch failed`, with every key still pending. A live `<pr>-babysit-review` pane whose
`@cenci-repo-dir` is provably another repository does not block.

**Resolution actor (#862).** GitHub stays authoritative for `comment:` and `review:` keys, but a
GitHub-side resolution counts as reviewer acceptance only when its actor is acceptable. The
signals are a resolved thread (`resolvedBy`), a `DISMISSED` review (the actor of its
`ReviewDismissedEvent`, read from the PR timeline) and a newer same-reviewer `APPROVED` or
`DISMISSED` review (its author, or its own dismissal actor); a newer `CHANGES_REQUESTED` review
supersedes nothing and triggers no lookup. The rule, in order:

1. An attestation recorded for exactly this key and this actor (`actorAttestations`, below)
   accepts.
2. A null or unmatched actor (a deleted account, or a dismissal with no event in a complete
   timeline read) is denied: detail `resolver unknown` for a thread, `dismissal actor unknown` for
   a dismissed review, `approver unknown` for a superseding approval with no author login.
3. An actor that equals the automation login, compared case-insensitively (`strings.EqualFold`),
   is denied, even when it is the thread's or review's own author. The automation login is the
   login the supervisor's own `gh api user` reports.
4. An actor equal to the thread's (first comment's) or review's own author is accepted with no
   permission lookup.
5. Anyone else needs `admin` or `write` collaborator permission, through the per-tick permission
   resolver (one lookup per login). A login that does not look like a GitHub login (a `[bot]` or
   App login) is denied with no `gh` call.

The automation login, the dismissal timeline and each permission are read lazily, at most once per
tick and once per pre-merge recheck, only when a `comment:`/`review:` key's verdict depends on them:
a state with only `discussion:` keys makes none of those calls. The rule runs on every resolution
path: the tick's feedback pass, its same-tick review-supersession block and the pre-merge recheck
(which stays read-only). It also re-checks addressed keys on every tick, so a key already addressed
whose current resolution fails the rule moves back to pending under the new hold below.

*Upgrade wave.* Because addressed keys are re-checked, a PR already supervised when this rule
shipped can hold once for each addressed key GitHub reports resolved by the automation login. And
since the workers babysit launches act under the supervisor's own `gh` identity, every resolution a
worker makes (and any a maintainer makes through that same login) now needs an attended host
`cenci babysit resolve`, so expect more `needs-input` than before.

*Residual risk.* GitHub reports no resolution timestamp for a review thread, so a thread that the
same attested actor unresolves and re-resolves between two ticks is invisible: the attestation
still matches. A worker that uses a different GitHub credential than the supervisor's `gh` is
outside the automation-login match; it is accepted only if it is the thread's author or has write
access.

**Holds and their recovery.** Each reason below is a recorded `automergeReason`, except the last,
which refuses at arm and in `status` because no tick runs. (Held untrusted keys, above, are not a
separate reason: they stay pending under `review feedback pending` with status `needs-input`.)

- `PR discussion unreadable`: the `issues/<pr>/comments` read failed (a `gh` failure, a page that
  does not decode, or a comment object without `id`, `user.login` or `body`). The tick returns the
  error with every key byte-identical, never an empty discussion set, and the recheck fails the
  same way. Recovery: a transient failure (a `gh` error, a timeout) clears on its own, since the
  supervisor retries with backoff and the hold clears on the first tick whose read succeeds. A
  deterministic one (a comment object returned without `user.login`, for instance `user: null`)
  never succeeds: the PR holds on every tick until the offending comment is
  fixed or removed on GitHub, or you merge the PR by hand; the supervisor keeps retrying with
  backoff meanwhile.
- `PR discussion detection read truncated`: the page cap (10 pages of 100) was reached with a
  full last page. That tick makes no discussion mutation, consumes no receipt and launches
  nothing; the `comment:` and `review:` pass runs unchanged. Recovery: the hold clears on the
  first tick whose read is proven complete; a conversation that stays at the cap never clears,
  so merge by hand.
- `review worker ended without receipt`: a launched key is still pending with no receipt for its
  current revision and its `<pr>-babysit-review` window has ended. It stays pending and launched
  (no relaunch for the same revision), at lowest precedence among feedback holds, and
  `automergeDetail` names `cenci babysit resolve <pr> <key>`. Recovery: handle the comment and
  run `resolve`, or edit the comment so a new revision starts a new launch.
- `head moved during untrusted review launch` (#1539, `headMoveHold`): a review launch carried
  an untrusted item (a key outside its `trustedKeys`, which for a launch saved by an earlier
  build includes every `comment:`/`review:` key) and the PR head differs from the head the
  launch recorded (`reviewLaunch.headSha`). The worker acts under the maintainer's GitHub
  identity and could forge any GitHub-side signal, so only a human on the host clears this
  hold. It is checked once per launch, on the first tick that sees the launch's
  `<pr>-babysit-review` window ended (before that tick's own launch, with or without a receipt,
  so a push made after the receipt is caught) and a known live head. An unknown live head defers
  the check to the next tick with a known head: until it runs, `reviewLaunch` is kept even when
  its receipt was accepted (or it carried only `comment:`/`review:` keys), and no new
  babysit-review launch is made, so newly pending keys stay pending and launch on that tick. A
  missing recorded head fails closed. No hold is raised for a launch whose keys
  were all trusted, or whose head is unchanged. The hold records the head it saw. A second raise
  while it is recorded replaces that head with the newer one, so a single resolve covers
  everything up to it and a resolve naming the older SHA exits 1. It ranks at the top tier, above
  every other feedback hold. It blocks automerge and sets status `needs-input` only: CI repair,
  merge repair and review launches keep running. It survives a green CI read, a further head
  change, `cenci babysit stop` followed by a re-arm, and `reset`; a re-armed supervisor starts
  as `needs-input`. `automergeDetail` names `cenci babysit resolve <pr> head:<sha>` for the
  recorded head. Recovery: review every change up to that head, then run
  `cenci babysit resolve <pr> head:<sha>` (below). The guarantee that only an attended host
  `resolve` clears it relies on the worker running in the sandbox, where the babysit state
  directory is not mounted and `resolve`'s `CENCI_SANDBOX`/`CENCI_ATTENDED`/
  `CENCI_BABYSIT_SUPERVISOR` refusals apply; a worker launched on the host as the same user is
  outside that guarantee.
- `review resolution actor not authorized` (#862): GitHub reports a `comment:`/`review:` key
  resolved (a resolved thread, a dismissed review, a newer approval) but its actor fails the
  actor rule above. The key stays pending (an addressed key moves back to pending) and is
  recorded in `actorHeldKeys` (additive state, key to the actor login seen, `""` for an unknown
  actor), automerge holds under this reason and status is `needs-input`. `automergeDetail` reads
  `<key>: <why>; run cenci babysit resolve <pr> <key>`, where `<why>` is `resolver unknown`,
  `dismissal actor unknown` or `approver unknown` (the actor is null or unmatched), or
  `resolved by <login>, which is the automation login or lacks write access`, with `dismissed by`
  (a dismissed review) or `approved by` (a superseding approval) in place of `resolved by`. A held key is never relaunched to `babysit-review`
  (GitHub already reports it resolved, so a worker has nothing to address), nor is a key a human
  attested (`actorAttestations`) while it is still pending; GitHub reporting the thread unresolved
  drops the attestation, so a genuine reopen relaunches. Two lookup failures
  are not denials and are not held under this reason: they hold under `review feedback state
  unreadable` with the keys left exactly where they were, no `actorHeldKeys` change, and the next
  tick retries. They are `automation identity lookup failed` (the `gh api user` read failed or
  reported an unusable login; it fails the whole comment/review pass closed) and
  `resolution actor permission lookup failed for <key>; will retry`. A dismissal-timeline read
  that fails holds under `review feedback state unreadable`, and one that hits the page cap with
  more pages reported holds under `review feedback state truncated`; neither resolves a `review:`
  key that tick. Only a definite denial, the automation login or a null actor enters
  `actorHeldKeys`; only the held-key case sets `needs-input`, while the unreadable and truncated
  holds clear on their own. It ranks in the top tier with the other classification-level holds.
  Recovery: if the resolution was yours, an attended host runs `cenci babysit resolve <pr>
  <key>` (below), and the next tick moves the key to addressed; otherwise have an authorized
  person resolve (or unresolve) the thread on GitHub. The note for a held
  untrusted `comment:`/`review:` key (`heldUntrustedKeys`) gives the same two steps.
- `babysit state unreadable`: the state file cannot be read or decoded. Arming exits 1 with
  `babysit state unreadable: <path>: <cause>`, leaves the file byte-identical and starts no
  supervisor (the old fail-open load started from an empty `pendingCommentKeys`). `cenci babysit
  status <pr>` prints the same line to stderr and exits 1; the daemon-relayed reason stays
  path-free. Recovery: on the host, `cenci babysit stop <pr>` removes the unreadable file (the one
  case where stop removes instead of keeping state), then re-arm. It first ends the supervisor the
  supervision record names, and removes the file only once that owner has exited. It refuses,
  keeping the file, when the record is unreadable or untrusted, names a live PID it cannot verify,
  or a lock blocks (empty, unparseable or another verified supervisor's). It fails, also keeping
  the file, when the owner does not exit or the record cannot be marked while a supervisor may
  still run or start; re-run it then. See "Stop ends every supervisor it reports stopped" below.
  The feedback bookkeeping is lost, so every comment is detected again. A stop forwarded from a
  sandbox refuses it and keeps the file. A file the read refuses outright (#1934: a symlink, a file another user owns, one
  group or others can write, or one over 4 MiB, each read with `O_NOFOLLOW` and bounded) is
  unreadable for every reader that goes through the strict read (arming, `status`, `stop`,
  `reset`, `wake`, `resolve`, `list`, the recovery scan and the close and cap guards), and `stop` does
  not remove it, on the host or forwarded: it signals nothing, fails with
  `babysit state unreadable: <path>: <cause>` on the host (the forwarded stop's text stays
  path-free: `babysit state for PR #<pr> could not be read`) and leaves the file exactly as
  found, because the file may belong to a live supervisor. Remove or repair such a file by
  hand, then re-arm. A corrupt, undecodable, directory or FIFO state is still removed by a host
  `stop`, unless it refuses or fails as above. A refused file also holds `cenci close` (and the daemon's pending-close and window
  cleanup) for every ticket, when no readable state blocks first, with the path-free
  `babysit state refused: ... remove it by hand` reason until it is removed (`cenci close
  --force` bypasses it, and `cenci babysit list` names the file on stderr; every other read
  error leaves the close guard fail-open, #1985). It also counts toward its repo's arm cap
  (`arm supervisor limit reached`) when its name is `<12 hex>-<pr>.json`, and toward the host
  cap, though never as a live supervisor.

**`cenci babysit resolve <pr> discussion:<id>|comment:<id>|review:<id>|head:<sha> [--state-dir <dir>]`**
is how a human settles those holds. It is host-only and attended-only: it refuses, changing nothing and exiting
1, with `CENCI_SANDBOX=1`, with `CENCI_ATTENDED=0` (whatever set it, so a supervisor-launched
worker can never use it) or with `CENCI_BABYSIT_SUPERVISOR` set. A `discussion:` key must be in
`pendingCommentKeys` (this covers a held untrusted discussion key), and a key not pending exits 1.
It records a receipt with source `human-cli` at the recorded revision (an edit still reopens the
key) and removes the key from `heldUntrustedKeys`. A `comment:<id>` or `review:<id>` target (#862,
positive integer id, otherwise a usage error) is accepted only while the key is pending and in
`actorHeldKeys`; any other `comment:`/`review:` key exits 1, leaves the state byte-identical and
points at resolving it on GitHub. It never marks the key addressed: it records an attestation
(`actorAttestations`, key to the actor the supervisor saw, an attestation time and source
`human-cli`) and removes the key from `actorHeldKeys` and `heldUntrustedKeys`, then prints
`Resolved <key> for PR #<pr>.`. GitHub stays authoritative: on the next tick the key moves to
addressed while GitHub still reports it resolved by that same actor. An attestation vouches only
for that actor: a different resolver is re-evaluated under the actor rule, and one whose thread
GitHub later reports unresolved is dropped, so a later re-resolution by the automation login holds
the key again. `actorAttestations` only ever holds pending or addressed keys: each successful
feedback pass drops an entry whose key is in neither list, with no numeric cap, and a failed read
drops nothing. A `head:<sha>` target (#1539) is the only way to clear
the `head moved during untrusted review launch` hold: `<sha>` must be 40 or 64 lowercase hex
characters (anything else is a usage error, exit 2), and it must name the head the hold
currently records. With no hold recorded, or a different SHA (including an older one after a
second raise replaced the head), it exits 1 and leaves the state byte-identical; otherwise it
clears `headMoveHold` and prints `Resolved the head-move hold at <sha> for PR #<pr>.`. Either
target follows reset: a live owned supervisor is terminated and re-armed with its recorded
settings, while a `stopped` state is written but not re-armed. Exit codes: 0 resolved, 1 refusal
or runtime failure, 2 usage error or an agent arming would refuse. It clears the `review
feedback state unknown` hold of a deleted pending comment.

**Stop ends every supervisor it reports stopped (#2023).** Success means no supervisor is left
running and none can start from the stopped arm. `Stop`, `StopRepo` and `StopForwarded` share
`stopRepoOwned`, and the record is marked through `stopCurrent`: one read, check and mark under
the record store lock, of whatever generation is current, returning the owner recorded at that
instant. A `requested`, `pending` or `confirmed` record becomes `stopped`; a `stopped` or
`refused` one is not rewritten; with no record nothing is created.

- **Live, verified state PID:** terminated first and its lock removed, then the record is
  marked. A different live owner the record names is verified and terminated too, also when
  the record cannot be marked (it is then read lock-free); an unverified
  one is `ErrStopFailed` (`refusing to signal pid <n>`) with the record unmarked and the state
  not rewritten. A record that cannot be marked only warns (`the supervision record was not
  marked stopped`) and the stop succeeds, because the recovery scan never restarts a PR whose
  state is `stopped`.
- **No live state PID** (PID 0, a gone PID, or on the host an undecodable state): the
  supervisor is the record's owner, since a child confirms its record before it saves its PID.
  Under the store lock a live owner of a `confirmed` or `stopped` record is verified and the
  lock is classified, then the record is marked; only then is the owner terminated, so a
  recovery scan cannot claim the PR in between. An owner that does not exit within the SIGTERM
  wait is `ErrStopFailed` with the record already `stopped`, and the next stop finds it through
  that record.
- **Refused (`ErrSupervisorUnverified`, nothing signalled or changed):** the state PID is live
  and fails the state-PID check below; or, with no live state PID, the record names a live PID
  that is not verified, the lock is empty, unparseable or names a verified supervisor other than
  the record's owner (with or without a record), or the record is unreadable or untrusted. A
  record owner needs a start time that can be read now, `processOwned`, and either a recorded
  start equal to it or, with no recorded start, the supervisor's command line. Each check reads
  the start once and judges liveness and identity from that reading, so a failed read refuses on
  every host and running `stop` again is safe. A stopped record with no recorded start whose pid
  was reused refuses stop until a re-arm. A confirmed one in that state also refuses, and arming
  answers `duplicate`, until that process exits or the record file is moved aside.
- **Failed, safe to re-run (`ErrStopFailed`):** with no state PID to signal, the record cannot be
  marked (a busy store or an I/O error). It still succeeds when a lock-free read shows no
  record, a `refused` one or a `stopped` one with no live owner, and no blocking lock. A failure
  names what blocks it and why the mark failed. A PR `.lock` file that cannot be read or removed
  is `ErrStopFailed` too, with the OS error kept: the lock check before anything is marked says
  `nothing was stopped`, while a failure after the stop has passed its checks does not.

**The state-PID check (#2070).** `stop`, `reset` and `resolve` signal the PID in the state file
only when all of these hold:

- `processOwned` confirms the PID. It goes first, so a gone PID's command line is never read.
- When the state records `pidStart`, the start time read now is the same. A differing start
  refuses, and so does one that cannot be read now.
- The supervisor's command line names this PR, on every host, because `processOwned` may answer
  from liveness alone. It is read from `/proc/<pid>/cmdline` where procfs is readable (`ps` is
  never run there) and through one bounded `ps` where procfs is unavailable entirely (macOS, or
  a Linux host with no readable `/proc`). A command line that cannot be read refuses.

A `ps` that fails or times out therefore refuses a healthy supervisor, and running the command
again is safe.

`pidStart` is the supervisor's own start time, saved in the state file beside `pid` when it takes
its lock, `--once` included: the `/proc/<pid>/stat` start where procfs is readable, Unix seconds
from `ps -o lstart=` where it is unavailable. It is additive (`omitempty`, no
`stateSchemaVersion` bump) and cleared wherever `pid` is, so a `stopped` state never carries it.
A state with a PID and no `pidStart` (written by an older supervisor, or after a failed start
read) has no start to compare: the command line decides, and the start check applies from the
next arm. A supervisor that cannot read its own start says `own start time could not be read;
pidStart not recorded` on its stderr.

**Second check before the signal (#2070).** `terminateAndWait` opens the process handle, repeats
the caller's check (the state-PID check, or the record-owner check) and sends SIGTERM through
that same handle. On Linux with pidfd support this closes the gap between check and signal: a
PID reused after the check cannot receive it. Elsewhere the gap is only narrowed. A process that
has exited by the second check counts as stopped. A live one that fails it is not signalled. For
a state PID, `stop`, `reset` and `resolve` return `ErrSupervisorUnverified`
(`refusing to signal pid <n>`) with the state and lock files unchanged. For a record owner,
`stop` returns `ErrStopFailed` with the same `refusing to signal pid <n>` text; with no live
state PID its record is already `stopped` by then, so the next stop finds it through that record.
It is also already `stopped` (unless marking it failed, which only warns) when a live state PID
was terminated first: that supervisor is gone and its lock removed, but the state file is not
rewritten, and running `stop` again is safe.

**`ps` evidence (#2070).** Run on Linux with the installed `ps`:

- `TestStop_`, `TestReset_` and `TestResolve_WithoutProcfsTheInstalledPSDecidesWhichStatePIDIsSignalled`,
  with procfs reported unavailable and neither `ps` reader stubbed: each command terminates a
  real supervisor fixture and refuses a real unrelated process.
- `TestInstalledPSReadsTheWholeCommandLineAndAStartTime`: a command line whose `babysit 42`
  tokens start past column 200 is returned whole, with a numeric start time for the same PID.

macOS: not run: no macOS host

On the host, the unverified-PID, unreadable-record, blocking-lock, unreadable-lock and
SIGTERM-timeout errors also end with what to do next. One lock error does not: when removing
the lock fails right after `stop` has signalled the state file's own supervisor, `stop` returns
the bare OS error. Running `stop` again finds that PID gone, and ends with what to do next only
if the lock still cannot be read or removed. `reset` and `resolve` keep their short texts, and
the reasons relayed to a sandbox are unchanged.

A lock naming a gone or unrelated process is stale and removed. A lock another verified
supervisor holds after the mark is left: an arm in progress may briefly hold it, or rewrite the
state as `arming`, before its confirmation is rejected, but no supervisor runs. To recover from
an unreadable record, make sure no `cenci babysit <pr>` process is running, repair the owner and
mode of the record file (see Record below) or move it aside, and stop again.

**Stop keeps feedback.** `cenci babysit stop <pr>` terminates the supervisor, waits for it
to exit, removes the lock and rewrites the state with status `stopped` and PID 0 (and no
`pidStart`), keeping only
the feedback bookkeeping: pending, addressed and launched keys, the comment watermarks, discussion
revisions and receipts, the outstanding review launch and consumed nonces, plus the untrusted
bookkeeping (`heldUntrustedKeys`, `untrustedLaunchCounts`, kept even for a pruned discussion key (#1539), and `headMoveHold`, so a stop and
re-arm never drops a security hold), the resolution-actor bookkeeping (`actorHeldKeys` and
`actorAttestations`, #862, limited to pending and addressed keys; `reset` never clears either) and `automergePin` (#870: the
closing issues of the PR's own repository (#2039) and base ref pinned at arm or on the first successful tick; it survives stop,
re-arm and `reset`, is never overwritten, and is gone only with the state file) and `branchUpdate`
(#1475, the per-pair update record: a stop and re-arm never repeats an update already issued at
the same (head, base) pair and never drops an unsupported or exhausted hold; unlike the pin,
`reset` clears it). Budgets, the agent,
CI status and closing issues are cleared, so a re-arm adopts a fresh agent, the retry budgets
restart as they always have and unresolved feedback keeps its hold. A comment posted while
supervision was down is collected on the first tick after re-arm. `status` prints `stopped` for
such a state.

## Launch target (#1711)

Every worker the supervisor launches (`ci-repair`, `merge-repair`, `babysit-review`,
`babysit-attention`) goes to the **recorded launch target**, resolved once at arm time. A tmux
target is one session on one server, `State.LaunchSession` on `State.LaunchSocket`, from
`--session` and `--tmux-socket` or from the arming pane. A Herdr Core target is one Core
endpoint. The code is `internal/babysit/launchtarget.go` and `target.go`; the launch is
`runWorkflow` in `babysit.go` (tmux) or `launchCore` in `coreworker.go` (Core).

**Backend and arming (#1682).** `State.LaunchBackend` (`launchBackend`) is `tmux` or `herdr`.
`--backend herdr` records Herdr Core. `--backend tmux`, `--session` or `--tmux-socket` records
tmux, and is refused when there is no session (`no tmux session to record for the tmux
backend; pass --session <name>`, exit 1). With none of the three, a session resolved from the
arming pane records tmux and anything else records Core, so arming needs no tmux; a set
`TMUX_PANE` that yields no session warns on stderr. `--backend herdr` with either tmux flag, or
another value, exits 2. Inside a sandbox the flag is checked but not sent: a request with a
pane is armed on tmux and a paneless one on Core. A host arm that records Core over a tmux
target that was not stopped prints one stderr line naming the replaced session and
`cenci babysit reset <pr> --session <name>` (plus `--tmux-socket <path>` when a socket was recorded).

For Core, the arming process resolves the endpoint from its own environment into
`State.LaunchEndpoint` (`launchEndpoint`), in the host-private state file; it never enters a
sandbox or argv. Core need not be running. An endpoint that cannot be resolved warns, is
recorded empty and does not fail the arm. A restart reuses a recorded endpoint and resolves an
empty one again.

**Core launches (#2046).** A Core-armed supervisor starts `ci-repair`, `merge-repair` and
`babysit-review` with `cenci run <workflow> … --backend herdr --repo <owner/name> --reservation
<holder-id> --json --unattended`, `HC_SOCKET` set to the recorded endpoint, for at most 3 minutes,
after its [ledger entry](#capacity-the-shared-worker-limit-1469) and launch mark are written
(`merge-repair` runs Claude Opus here too, on a supervisor armed with Codex included):

| `cenci run` result | Slot; attempt; next writer |
|---|---|
| `launched`, exit 3, killed or timed out | Confirmed; spent; blocked |
| `active` or `starting` | Released; none; no writer or branch update this tick (wait `another run holds this PR on Herdr Core; no new worker was started`) |
| Anything else, with a run of this launch ID or unreadable evidence | Confirmed; spent; blocked |
| The same with a complete read and no such run, or nothing run (no mark, binary not started) | Released; none; the tick fails and backs off |

**Core liveness.** No pane or reported status (`done` included) is read. A worker is live while the
ledger holds a repair entry of the PR after the tick's reconcile (tmux leftovers included) or
cannot be read. It blocks every branch writer and branch update, holds automerge (`branch repair
worker still running`) and keeps the CI retry episode; a `merge-repair` entry also keeps the
conflict episode, and a `babysit-review` one defers the review head check. The log says `the
capacity ledger still holds this PR's <kinds> worker`, or `the capacity ledger cannot be read, so a
running worker cannot be ruled out`. Limits: a `cenci run` started by hand without `--reservation`
writes no entry, so it holds no automerge, branch update, retry or conflict episode or other writer;
only a supervisor launch of the same workflow is refused, while that run is a tracked Core one. A
human `address-review` window has no entry either. Core dying between the readiness check and the
launch counts as started and spends an attempt. A CI repair blocked by an entry records the log's words as its wait; a refused launch records `cenci run`'s recovery line as its wait detail.

**Attention on Core (#2125).** The CI-cap, merge-cap and branch-update sites each open one
`babysit-attention` session per hold episode: `cenci run babysit-attention "<pr> <reason>" …
--backend herdr --repo <owner/name> --unattended`, with the recorded agent and directory,
`HC_SOCKET` set to the recorded endpoint and the same 3 minute bound. It takes no ledger entry
or capacity permit and has no run record or terminal name, so the exit status of `cenci run` is
the only evidence. An episode ends when its hold is resolved (a fresh green read, or a conflict
episode ending) or reset with `cenci babysit reset <pr>`; a branch-update hold ends only by
reset. A new head during a merge-repair hold opens no second session.

The marker (`ciCapNotified`, `conflictNotifiedHeadSha` or the branch update's `notified`) is
saved before the launch, so a restart opens no second session; if it cannot be saved, nothing is
launched and the tick returns the error. It is removed only when `cenci run` reports that the
launch opened nothing:

| `cenci run` result | Marker; tick |
|---|---|
| Exit 0 or 3, or killed or timed out | Kept, the notice counts as sent; the tick goes on |
| Never started, or any other exit status | Removed; the tick fails and the backoff retries the notice |

A removal is saved at once and the launch error is logged as a warning. If that save fails too,
the tick returns both errors, and a supervisor restarted before a later save succeeds reads the
notice as sent.

Limits: a supervisor killed after saving the marker but before the launch never opens that
session. The status still reads `needs-input`. And `cenci run` exits 1 when `herdr-core` ends with
its own non-zero status, which it reads as a refusal; a Core server killed during the launch can
look the same with the program still running
([Herdr Core behavior](herdr-run-identity.md#herdr-core-behavior)), so the retry may then open a
second session.

**Core holds** are raised only when a worker is needed. They set `needs-input`, spend no attempt,
add no ledger entry or wait, mark no notice sent and let the tick go on. A Core arm drops a leftover `launch target missing` hold.
- *Outage:* the readiness check on the recorded endpoint (it never starts Core) refuses before
  admission. Reason `Herdr Core is not available`, detail `<workflow> was not started: <readiness
  reason>; next: <readiness step>`, clear command `<readiness step>`. The delay doubles up to the
  ceiling (`PR #<pr>: Herdr Core is not available — next check in ~<m>m (backing off); run cenci
  babysit wake <pr> to check now.`). Run the step: a later tick launches, with no reset.
- *No endpoint:* `no Herdr Core endpoint recorded; run cenci babysit reset <pr> --backend herdr`,
  detail `<workflow> was not started`. Core evidence is not read and Core entries are kept, so a
  held repair entry reads as a live worker and raises no hold. A state with neither a backend nor
  a session holds with `no launch target recorded; run cenci babysit reset <pr> --backend herdr`.
- *Attention:* a notice not yet sent raises the same holds as a worker and stays unsent, so a
  later tick opens it. A sent notice asks for no launch and does not check Core.

**Why it can differ from the enrollment.** Dispatch launches a repo's runs on the session its
`dispatch.repos[].session` names, on the dedicated `-L cenci` socket (`cenci up` starts both).
A supervisor armed by hand from another tmux session, or on another server, records *that*
session instead, and it keeps launching there after the arming pane's session is closed, the
tmux server restarts or `cenci up` is run again. So the recorded target and the enrolled
session are two facts, not one, and a supervisor can outlive the first. The state file keeps
the recorded one; the enrollment is read fresh, through `localmode.ReadSession`, whenever the
supervisor needs it.

**What counts as gone.** Only a `tmux has-session -t =<name>` that answers "no" (exit non-zero,
which also covers "no server running on that socket") on the recorded socket: `runWorkflow`'s
probe before `cenci run`, and, when `observeWorkers` cannot read the pane inventory, one
has-session probe that says the session is absent. A probe that errors or times out, a socket
that fails the shape or trusted-directory check and a live session whose inventory is merely
unreadable are all ordinary launch failures: the status stays `retrying` with a doubling delay,
and nothing counts toward the hold. A `cenci run` failure on a live target is the same.

**The bound: three ticks, then a hold.** `State.TargetGoneTicks` counts consecutive ticks whose
launch failed because the target was gone, in `recordUpstreamReadFailure`, the one place every
launch failure of the tick passes through, so the count and the tick's one automerge line cannot
disagree. The first two such ticks keep today's behavior (status `retrying`, the delay doubles,
reason `workflow launch failed`). The third, `targetGoneCap` (mirrors `fixCap`), records the hold:
`State.HoldReason` = `launch target missing`, `State.HoldDetail` (the recorded session and socket,
that recreating it resumes the supervisor by itself, and the recovery command), status
`needs-input`, and the automerge reason `launch target missing`. Every target-gone line,
whether it counts or holds, ends `; recover: cenci babysit reset <pr> --session <name>
--tmux-socket <path>`. The three fields are additive `omitempty` fields with no schema bump, kept
apart from `AutomergeReason` on purpose: the fleet automerge switch rewrites that reason to
`automerge disabled`, and every later tick overwrites it with its own decision. With the switch
off the automerge line still reads `automerge disabled` while `HoldReason` stays `launch target
missing`. The hold opens no `babysit-attention` window: the launch it would need is the one that
cannot run. A launch that fails for another reason in the same tick is not counted, and a
launch that succeeds, or any tick whose probe finds the target live, zeroes the count.

**While held.** Each tick re-checks the recorded target first (`ensureLaunchTarget`, called by
`tick` after the MERGED/CLOSED return, only while `TargetGoneTicks` is counting or a hold is
recorded). The tick then runs as usual: CI, feedback and merge detection keep working, merging
needs no tmux so the hold does not block automerge, and a held supervisor keeps its own pid, so
MERGED or CLOSED is still noticed and the state removed. The status recompute keeps
`needs-input` while `HoldReason` is set, and the supervisor polls at its armed interval with no
doubling, so it notices a returning target within one interval. The no-doubling rule is for a
tick that fails because of the target (a clean tick, or a launch failing as target gone). A tick
that fails for any other reason, such as a `gh` outage, still doubles its delay while the
supervisor stays `needs-input` and held. When the re-check itself errors (a timeout, a refused
socket), the hold stays as it was and the supervisor prints `babysit: PR #<n> launch target probe
failed, keeping the hold: <error>` to stderr once per tick; the counting phase prints nothing. A
failed state save while held prints `babysit: PR #<n>: could not persist state: <error>`. A
restarted supervisor over a held state also starts as `needs-input`.

**Recovering by itself.** Two ways, both on the first tick that finds them:

- *The recorded session returns* (someone recreates it, or the server comes back): the probe
  finds it live, `TargetGoneTicks`, `HoldReason` and `HoldDetail` are cleared, and the tick
  launches as if nothing happened. No `cenci babysit reset` is needed, and no retry budget
  (`ciFixAttempts`, `conflictFixAttempts`) was spent while the target was gone.
- *The enrolled session is live.* When the recorded target is gone, the repo is enrolled in a
  configured mode (not legacy, and nothing holds its work: not `off`, not an unreadable
  config), `repos[].session` is a valid string, it is not the recorded target itself, and it is
  live on the dedicated socket (`tmux.CenciSocketPath()`, probed with the same has-session), the
  supervisor persists that session and socket as its target, logs `babysit: PR #<n> launch target
  switched from session "<old>" on <old socket> to session "<new>" on <new socket>`, clears the
  hold and launches there. A legacy-mode repo, an enrollment without a session, an ambiguous
  (duplicate or non-string) one and an enrolled session that is not live never switch: the
  supervisor stays on its recorded target and keeps counting or holding. An empty recorded
  socket is described as `the default tmux server` in messages.

The switch is the supervisor's own decision, so it applies only to a running supervisor. One
caveat: `Run` re-resolves its launch target from its argv when it starts, and only `cenci
babysit reset` and a re-arm restart a supervisor, both passing the recorded target. A
supervisor restarted by hand with its original `--session`/`--tmux-socket` argv therefore
returns to that old target and counts again.

**Recovering by command.** `cenci babysit reset <pr> [--backend herdr|tmux] [--session <name>]
[--tmux-socket <path>]` (host-only, like every reset) resolves the target before it signals the
supervisor or writes anything, so a refusal changes nothing. `--backend herdr` takes Core and
resolves the endpoint again (`launch target: Herdr Core (from flags)`). With tmux flags the
target is taken as given and not probed (`launch target: session "<s>" on <socket> (from
flags)`); either flag may be given alone, and the other keeps its recorded value. `--backend
tmux` with no recorded session takes the current pane's session, else is refused. With no flags
a recorded Core target is kept unprobed (`launch target: Herdr Core (recorded)`), a live
recorded tmux target is kept (`(recorded)`), a gone one is replaced by the live enrolled
session (`(from enrollment)`), and otherwise the reset exits 1 naming `--session` and
`--tmux-socket`. A probe that errors is a refusal too: a reset never guesses a target is live.
A state with neither a backend nor a session takes the reset with no probe, and the re-arm
applies the arm rule above. `--tmux-socket` takes the arm flag's
shape check (absolute, no tab or newline) and a bad value exits 2 before anything runs. The reset
clears the three hold fields with the retry budget, and `cenci babysit stop` drops them with the
rest of what it does not keep.

**Where it shows.** `cenci babysit status <pr>` prints `hold: <reason> — <detail>` on stderr,
adds `holdReason` and `holdDetail` to the stdout object when a hold is recorded, and with
`--json` leaves the stderr line out. This hold's `holdDetail` names a host path, so the host daemon
strips it before relaying a status into a sandbox (`holdReason` stays); it strips no other hold's
detail, since those are path-free ([hold reasons](#listing-supervisors-and-hold-reasons-1713)). The
daemon also scans the babysit
state files on its own off-loop ticker (`babysit.TargetHolds`) and adds one `failed` entry named
`<owner/repo>#<pr> babysit target missing` per held supervisor to the snapshot `cenci status`
reads, independent of the dispatch loop and without touching tmux; the entry goes when the
supervisor leaves the hold. Supervisors are independent throughout: two supervisors of one repo
with different recorded sockets are counted, held, switched and listed separately.

## Waiting between ticks: ceiling, probe and wake (#1712)

A quiet or failing supervisor doubles its delay up to a ceiling, and a PR that becomes actionable
during that sleep used to wait it out. Two host keys and one verb change when the next tick
starts, never what a tick does once it runs: the delay rules, gates and budgets are the tick's own
(a tick woken early that finds nothing actionable doubles the delay exactly as a scheduled one).
The code is `internal/babysit/wake.go` (the wait, the probe, the marker, `Wake`) and
`internal/babysit/hostconfig.go` (the two keys).

**The two keys.** Both live in a top-level `"babysit"` block of the host fleet `config.json`, the
file `capacity.go` reads for the worker limits (`limitsPath`):

| Key | Default | Minimum | Meaning |
|-----|---------|---------|---------|
| `babysit.maxInterval` | `60m` | `1m` | The backoff ceiling. Replaces the hard-coded 3,600 seconds at both backoff sites: `Run`'s failed tick and the quiet tick (`capDelay`). A Go duration string, so `"2h"` lets the delay reach 7,200 seconds and `"30m"` caps it at 1,800 |
| `babysit.probeInterval` | `2m` | `1m` | How often a sleep asks GitHub whether the PR changed. `"off"` turns the probe off |

`--interval` (`babysitInterval`) stays clamped to 1m-1h; only the ceiling is configurable. A missing
file, block or key keeps the default. Anything that cannot be used falls back to today's behavior
(a `60m` ceiling, probe off) and prints one stderr line when the supervisor starts, each prefixed
`babysit: PR #<n>: `:

- `babysit.maxInterval <value> is not a Go duration of at least 1m; using the 60m default ceiling`
- `babysit.probeInterval <value> is not "off" or a Go duration of at least 1m; the PR probe is off`
- `the fleet config could not be read (<reason>); babysit.maxInterval falls back to 60m and babysit.probeInterval to off`
- `the fleet config is not valid JSON; babysit.maxInterval falls back to 60m and babysit.probeInterval to off`
- `babysit in the fleet config is not an object; babysit.maxInterval falls back to 60m and babysit.probeInterval to off`

**A ceiling below the base interval.** A `babysit.maxInterval` under the PR's own `babysitInterval`
makes the base interval the ceiling, with `babysit.maxInterval 10m is below this PR's
babysitInterval 15m; using 15m as the backoff ceiling`, so a supervisor never backs off to less
than it polls at. A value under `1m` or one that does not parse is the invalid case above, not
this one. The keys are matched exactly (`"MaxInterval"` is ignored), and each key's problem logs
once, independent of the other.

**When the keys are read.** Once, when the supervisor starts after it takes its lock (`--once`
included). A changed key takes effect on re-arm: `cenci babysit stop <pr>` then arm again, or
`cenci babysit reset <pr>`. A running supervisor never re-reads them, which is also why each
fallback line prints once.

**The probe.** A sleep longer than `babysit.probeInterval` makes one probe per interval; a sleep
no longer than it makes none, and `--once` never probes (it never sleeps). A probe is one `gh api
graphql` call through `execGh` (so it carries the `gh` timeout, `WaitDelay` and bounded output) that
reads the head SHA (`headRefOid`), the check-rollup state of the head commit, `mergeable`,
`mergeStateStatus` and a comment count, which is issue comments plus reviews (a review, or a reply
to a review thread, adds a review). Those fields only exist in the probe's own response, since the
tick's `gh pr view` reads neither the rollup nor a count, so the probe compares against its own
**baseline**: one probe runs as the sleep starts, which is the end of the tick, and each later probe
is compared with it. A different fingerprint prints `PR #<n> changed while waiting (head, checks,
mergeability or comments); checking now.` on stdout and ends the sleep; the next tick runs at once.
A GraphQL `errors` array, a null PR or an undecodable body counts as a failure, never as a
fingerprint.

**A failing probe never wakes.** A failed probe does not end the sleep and does not change
`currentDelaySeconds`; the loop carries on to the scheduled check. The first failure of a run of
consecutive failures prints one stderr line, and no further failure prints until a probe succeeds
(the run spans sleeps):

```
babysit: PR #42: PR probe failed (class=<command|timeout|cancelled|truncated|parse>): <detail>; the wait continues to the scheduled check (logged once until a probe succeeds)
```

If the baseline probe failed, the first probe that succeeds becomes the baseline and does not wake
the loop, because nothing was recorded to compare it with.

**The wake marker.** `cenci babysit wake <pr> [--state-dir <dir>]` writes `<state>.json.wake`
(mode 0600, opened `O_NOFOLLOW` and without truncation) beside the state file and changes
nothing else: no gate, budget or state field. An existing marker is truncated and set to 0600 only
when the open handle is a regular file with one link owned by the current user; a hard link, a
non-regular file or a marker owned by someone else is refused with exit 1 before anything is
written (the error is wrapped as `not woken: write the wake marker for PR #<n>: …`), so `wake`
never changes a file it does not own. A sleeping supervisor polls for it every 5 seconds
(`wakePollPeriod`, which keeps the 10-second bound with margin), removes it and runs a full tick,
printing `PR #<n>: woken by cenci babysit wake; checking now.`. Only "no marker" (the file is
absent) means nothing to wake: a marker that cannot be removed for any other reason is not a wake,
and the supervisor writes `babysit: PR #<n>: cannot remove wake marker: <error>` to its log once
per `Run`, with the path left out. Every state-dir scanner filters on
the `.json` and `.json.lock` suffixes, so the marker is never read as a state. A marker is removed
at every tick start and again when the sleep starts, so a marker written while a tick is running is
served by that tick and causes no second tick (the success line says as much). A marker left behind
by a stopped supervisor is harmless: the next supervisor's first tick removes it. With the marker
poll and the probe both off (a test seam, never production) the wait is one plain sleep.

**`wake` and its exit codes.** It is host-only, like `reset`: the supervisor and its state live on
the host, nothing is sent over the event socket and no daemon handler carries it. Checks run in
this order, and every refusal exits 1 without writing a marker:

| Exit | Output (stderr prefixed `cenci babysit wake: `) |
|------|--------|
| 2 | `usage: cenci babysit wake <pr> [--state-dir <dir>]`; also a PR that is not a positive integer, extra arguments or an unknown flag |
| 1 | In a sandbox (`CENCI_SANDBOX=1`): `not woken: cenci babysit wake <pr> is host-only, because the babysit supervisor runs on the host; run cenci babysit wake 42 from a host shell` |
| 1 | No state: `no supervisor found for PR #42`; an unreadable one: `babysit state for PR #42 could not be read` |
| 1 | Not running (no recorded pid, or one `processOwned` does not verify, the `SupervisorLive` rule): `not woken: the supervisor for PR #42 is not running; nothing to wake (re-arm it with cenci babysit 42 --agent <claude\|codex>)` |
| 1 | No `wakeSupport` in the state: `not woken: the supervisor for PR #42 predates cenci babysit wake; it checks at its next scheduled tick` |
| 0 | stdout: `Wake requested for PR #42: the supervisor ends its wait within 5s and runs a full check; a check already running counts.` |

**What the quiet line says.** The quiet tick names what ends the wait early, with the real PR
number and the delay in whole minutes:

```
PR #42 quiet — no new actionable work. Next check in ~2m (backing off); a PR change ends the wait early (probe every 2m), or run cenci babysit wake 42.
PR #42 quiet — no new actionable work. Next check in ~2m (backing off; probe off) — run cenci babysit wake 42 to check now.
```

The first form is printed whenever the probe is on, even for a sleep no longer than the probe
interval, which makes no probe; the second whenever it is off.

**State fields for readers (#1713).** Seven additive fields, no `stateSchemaVersion` bump, each
absent when it has no value. The first three are the wait; the last four are the hold reason
([below](#listing-supervisors-and-hold-reasons-1713)):

| Field | Written | Meaning |
|-------|---------|---------|
| `nextCheckAt` | RFC3339, before every sleep (the failed-tick path too) | When the scheduled full tick runs. It is not cleared when a wait ends early or a tick starts, so while a tick runs it still holds the previous sleep's value |
| `probeIntervalSeconds` | before every sleep | `babysit.probeInterval` in seconds; absent when the probe is off |
| `wakeSupport` | after the supervisor takes its lock, like `localModeSupport` | `true` when this supervisor polls for the marker; the arming parent clears it, since its record does not attest to its child. A supervisor started before this change never has it, which is the `predates cenci babysit wake` refusal above |
| `waitReason`, `waitDetail`, `clearCommand` | by the site that holds the PR, cleared when each tick starts | Why the supervisor is waiting, its detail and, for `needs-input`, the command that clears it |
| `waitReasonSupport` | after the supervisor takes its lock, like `wakeSupport` | `true` when this supervisor records the three fields above; the arming parent clears it. A state without it is shown as `not recorded`, except one recorded `arming` or `stopped` |

Every supervisor start, `--once` included, clears `nextCheckAt` and `probeIntervalSeconds` after
taking its lock, because a check scheduled by an earlier supervisor is not this one's; `--once`
then records neither, since it never sleeps (it still records `wakeSupport`). It clears the wait
fields too and, for a restarted `needs-input` supervisor, records the cause again before the first
tick. `cenci babysit status` prints `nextCheckAt` (only while the supervisor is live) and the wait
as `holdReason`/`holdDetail`, and does not print `probeIntervalSeconds` or `wakeSupport`; a
`stopped` state drops them with the rest.

**The probe budget.** A 60m sleep at the `2m` default is one baseline plus a probe every 2 minutes,
about 30 `gh` calls per supervisor-hour per PR, on top of the tick's own calls. Several armed PRs
add up against the host's GitHub rate limit. `"probeInterval": "off"` is the escape hatch: no probe
call is made and the supervisor sleeps the full delay, still woken by `cenci babysit wake <pr>`. A
backed-off supervisor that is not probed notices a change at its next scheduled check, up to
`babysit.maxInterval` away (`docs/autonomous-loop.md`, Known limits).

## Listing supervisors and hold reasons (#1713)

`cenci babysit list [--json] [--state-dir <dir>]` shows on one screen what every supervised PR is
waiting for and when it is checked next, without opening a per-PR log. The code is
`internal/babysit/list.go` (the read-only scan and the renderers) and `internal/babysit/waitreason.go`
(the write side). `cenci status`, the widget count and `cenci babysit status` read the same fields.

**Read-only.** `List` makes no `gh` call and writes nothing: it reads each `*.json` file in the state
directory read-only through the strict read (#1985; a refused, over-size or FIFO file is a `state
unreadable` row), asks `processOwned` whether the recorded supervisor still runs, and derives the
rest from the recorded fields. Nothing in the list, the status section or the widget changes a merge
gate, a repair budget or a delay (P41): the hold reason lives in display-only fields, apart from
`State.HoldReason`, which stays the launch-target hold that forces `needs-input` and drives polling.

**It is host-only**, like `reset` and `wake`: the state files live on the host, and there is no
daemon relay for `list`. The directory defaults to `$XDG_STATE_HOME/cenci/babysit`; `--state-dir`
overrides it. Rows are sorted by repo (case-insensitively), then PR number.
Arming records a `--state-dir` under the default `state-dirs/` for `cenci run`, and fails if it cannot (#1802). `cenci run` skips a recorded directory that no longer exists; to delete its record, follow [Draining legacy tmux runs](../README.md#draining-legacy-tmux-runs).

| Exit | Meaning |
|------|---------|
| 0 | Listed, or nothing armed (a missing or empty directory prints `No armed babysit supervisors.`, and `--json` prints `[]`) |
| 1 | In a sandbox (`CENCI_SANDBOX=1`): `cenci babysit list is host-only, because the babysit supervisors run on the host; run it from a host shell`; the directory cannot be listed; or at least one state file is unreadable (its row still prints, then stderr names the file) |
| 2 | Usage: `cenci babysit list: usage: cenci babysit list [--json] [--state-dir <dir>]`, for an unknown flag or an extra argument |

**Text.** One line per state file, `-` for an empty value:

```
owner/repo #42 | needs-input | hold: merge repair retry cap reached — merge-repair attempts: 3/3 | clear: cenci babysit reset 42 | automerge: held (label: ticket lacks automerge:ok) | last tick: 2026-12-13T09:30:00Z | next check: 2026-12-13T09:45:00Z probe every 2m
```

The `clear:` part appears only when a command is recorded. `probe every <n>m` follows the next check
while the supervisor's PR probe is on. A `state unreadable` row prints only `? #<pr> | state
unreadable`.

**JSON.** `--json` prints one array on one line, `[]` when there is no row, with these keys always
present on every object: `repo`, `pr` (a string), `status`, `holdReason`, `holdDetail`,
`clearCommand`, `automergeDecision`, `automergeStage`, `automergeReason`, `lastTickAt`,
`nextCheckAt` (RFC 3339 in UTC, `""` for none) and `probeIntervalSeconds`. It is the input a later
TUI or Lazyboards view will read; none is built here (P42).

**Status.** The supervisor status of a row is one of:

| Status | Meaning |
|--------|---------|
| `arming` | The detaching parent wrote the state and the supervisor has not started, inside the arming grace |
| `running` | A live supervisor, recorded `running` |
| `retrying` | A live supervisor whose last tick failed and is backing off |
| `needs-input` | A live supervisor waiting for a human; the row names the cause and the command that clears it |
| `not running` | No recorded PID, a gone PID, a live PID `processOwned` does not verify as this PR's supervisor, a `stopped` state, or an `arming` one past the grace. This is stricter than `SupervisorLive`, which still counts an old PID-0 `needs-input` state for the close guard |
| `state unreadable` | The file cannot be read or decoded, or its JSON value is `{}` (an object with no keys) or `null`. The PR comes from the file name, else `?`; the other rows still print |

**Next check.** `-` (`""` in JSON) for a row that is not running or is still arming. For a live
supervisor it is the recorded `nextCheckAt`, or `updatedAt + currentDelaySeconds` for a state that has
none. `lastTickAt` is the state's `updatedAt`.

**Automerge.** `automergeDecision` is the recorded decision. For a held one `automergeStage` is the
first stage of the condition chain that was reached and failed, rendered `<key>: <reason>` (for
example `label: ticket lacks automerge:ok`), or `held: <reason>` when no stage failed (no conditions
recorded, or a merge the chain passed but GitHub rejected). It is worked out at read time from the
recorded conditions; no new field holds it.

**Hold reason.** The row shows the words the supervisor logs for the site that holds the PR, plus a
detail. Every site writes `waitReason`, `waitDetail` and `clearCommand`, and each tick clears them
first, so a tick that ends with no hold leaves none (the row shows `-`, never a stale reason).
Reasons that carry an error keep only its leading clause (the text before the first `: `), because
the rest of an error carries socket and host paths; the full error stays in the host log. A launch
target hold keeps its own `holdReason`/`holdDetail` and wins in the row; its detail names the host tmux socket, so it is never copied into `waitDetail`. A failed tick at a site that records no reason of its own shows the status word `retrying` as the hold reason.

A PR with merge conflicts and no running merge-repair shows exactly one of these nine, each with
the detail `merge-repair attempts: <n>/<cap>` (the cap is 3), unless a
[Core or no-target hold](#launch-target-1711) replaces it:

| Cause | Hold reason |
|-------|-------------|
| Local mode holds work | The policy's hold: `local mode off`, `codex unattended handoff unverified`, or the invalid-policy text |
| The PR or its checks cannot be read | `PR view unreadable` or `CI checks unreadable`, the reason the supervisor logs (`held: PR view unreadable (<detail>)`); its detail is the `gh` command line and its `class=` sits in the log's condition bracket, so neither is recorded |
| The head SHA is unknown | `has merge conflicts but its head commit SHA is unknown; not opening a new merge-repair window` |
| The pane inventory cannot be read | `workflow launch failed (<leading clause>)`, for example `workflow launch failed (read the pane inventory of tmux session "<s>")` |
| A repair worker is live or its owner unknown | `repair already dispatched or <kind> window <pr>-<kind> is still running, no new window opened` |
| The attempt cap is reached | `merge repair retry cap reached`; status `needs-input`, cleared by `cenci babysit reset <pr>` |
| Capacity refused the repair | `<reason>; merge-repair waits for capacity`, for example `concurrency cap reached; merge-repair waits for capacity`. A ci-repair or review refusal records the same words with its own kind and no attempts detail |
| The launch failed | `workflow launch failed (<leading clause>)` |
| Another run holds the PR on Core | `another run holds this PR on Herdr Core; no new worker was started` |

The local-mode hold, the read failures and the pane inventory failure can also hold a PR with no
conflict; they then name the attempts only while the PR is conflicting or a conflict episode is in
progress, so a PR with no conflict never shows `merge-repair attempts`.

**`needs-input` causes and clear commands.** The reason is recomputed from the state at the end of
every tick and at supervisor start, in a fixed order, and `clearCommand` is the command that ends it:

| Cause (in precedence order) | Clear command |
|-----------------------------|---------------|
| `launch target missing` | `cenci babysit reset <pr> --session <name> --tmux-socket <path>` |
| The [Core outage hold](#launch-target-1711) | `<readiness step>` |
| The [no-endpoint or no-target hold](#launch-target-1711) | `cenci babysit reset <pr> --backend herdr` |
| Head moved during an untrusted review launch | `cenci babysit resolve <pr> head:<sha>` |
| Held untrusted discussion or comment keys | `cenci babysit resolve <pr> <key>` (the first key, a discussion first) |
| Review resolution by an unauthorized actor | `cenci babysit resolve <pr> <key>` |
| Behind-branch update unsupported or exhausted | `cenci babysit reset <pr>` |
| CI retry cap reached | `cenci babysit reset <pr>` (detail `ci-repair attempts: <n>/<cap>`) |
| `merge repair retry cap reached` | `cenci babysit reset <pr>` |
| A review worker reported blocked or failed | `cenci babysit resolve <pr> <key>` |
| Anything else (reason `needs-input`, the status word) | `merge by hand` |

**`not recorded` and `state unreadable`.** A state written by a supervisor that predates hold reasons
has no `waitReasonSupport`, so the row shows the hold reason `not recorded` instead of a blank that
could be read as "no hold" (a state recorded `arming`, inside the arming grace or past it, and the
`stopped` state `cenci babysit stop` leaves are exempt: neither predates hold reasons).
`not recorded` appears in the list only; `cenci babysit status` prints no hold for such a state. A file
that cannot be decoded shows `state unreadable` as its status and makes the command exit 1, and so does
a file whose JSON value is `{}` (an object with no keys) or `null`, whitespace allowed.

**In `cenci status` and the widget.** `cenci status` prints a `babysit:` section with one line per row,
`#<pr> <repo> <status>[; hold: <reason>]; next: <time or ->`, or one of three single lines: `babysit:
none` (nothing armed), `babysit: unavailable (<reason>)` (the directory cannot be listed) and `babysit:
host only` (inside a sandbox). An unreadable file shows as a `state unreadable` line, and the report
still exits 0. `cenci widget-json` carries `babysit_needs_input`, the number of `needs-input` rows (0
included), and omits the key in a sandbox, when the directory cannot be listed, when any state file is unreadable, when the daemon
snapshot could not be read, or for a hidden module (`alt` is `none`); the count is read only after a
snapshot was.

**`cenci babysit status`.** `holdReason` and `holdDetail` now also carry the recorded wait, and
`nextCheckAt` appears while the supervisor is live (`SupervisorLive`); a status with no hold is
byte-identical to before. The stderr `hold:` line prints for a wait too, and `--json` leaves it out.
The sandbox relay strips only the `launch target missing` detail (the host socket) and forwards every
other hold detail, which is a path-free template.

## Supervision handoff (#1739)

A host `cenci babysit <pr>` reports the PR as watched only after the detached child confirms it owns the PR. The code is `internal/babysit/supervision.go` (record) and `Arm` in `babysit.go` (parent and child).

**Record.** One file per (repo, PR) at `<babysit state dir>/supervision/<sha256(repo)[:6]>-<pr>.json`, directory 0700, file 0600, owner-checked, written by temp file and rename under a store lock. It sits in a subdirectory so the `*.json` globs of the close guard never read it. Its state is one of `requested|pending|confirmed|refused|stopped`; `refused` carries a fixed, path-free `reason`. The originating run is the SHA-256 of `CENCI_LAUNCH_ID` when set (the ID itself is never stored), else the invoking pid plus start time. An unreadable, forged (repo/PR not matching its file key, foreign owner, group/other-writable) or unknown-schema record refuses the arm and is never rewritten.

**Owner and generation.** An owner is a pid plus its process start time. Only a `confirmed` record whose owner pid is live with a matching start time is a live owner: a lock file, a reused pid or a start-time mismatch never is. The start is `/proc/<pid>/stat`'s where procfs is readable (Linux). Where procfs is unavailable entirely (macOS), `probeSupervision` (`supervisionProbe`'s production value, over `capacity.ProbeProcess`, which is unchanged) reads it through one bounded `ps -o lstart= -p <pid>` (#1987): a fixed argv, no shell, an absolute `/bin/ps` or `/usr/bin/ps`, exactly `LC_ALL=C` and `TZ=UTC` as the environment with nothing inherited, a 1 second timeout, a 16 KiB output cap and stderr discarded, normalized to decimal Unix seconds (a 1 second granularity: a pid reused within the same second with a matching command line is the accepted residual risk). It runs only where procfs is unavailable (macOS, or a Linux host with no readable `/proc`) and the pid is alive with no start from the base probe, so it never runs for a gone pid or where procfs supplies the start. A read that fails, times out, passes the cap, prints nothing or prints an unparsable date leaves the start empty and the check falls back to pid liveness. On macOS, a daemon that has not been restarted since the upgrade still records empty start times, while the arming child reads a real one, so a forwarded arm stays `pending` until the daemon restarts. The generation starts at 1 and increases on every supersede; the record is never deleted, so it never goes back. A transition naming another generation or owner is rejected, so a stale receipt cannot replace a newer owner and a `stopped` record never becomes `confirmed`. A stop (host or daemon-forwarded, whatever generation is current) and the owning child on a merged or closed PR write `stopped`. A `stopped` record keeps its owner, which is how a second stop finds a supervisor the first could not end.

**In flight.** A record that is `requested` with a live requester inside `ArmingLivenessGrace`, or `pending` with a live child, is another arm in flight: the new arm writes nothing, starts nothing and reports `pending`. Any other non-live record (dead requester or child, `refused`, `stopped`, `confirmed` with a gone owner) is superseded with generation+1. A live lock with no confirmed record (a supervisor from before this record, or `--once`) is `refused`.

**Wait and handoff.** The parent writes `requested`, spawns the child with `CENCI_BABYSIT_GENERATION` and `CENCI_BABYSIT_REPO`, then polls the record lock-free every 25ms for up to 3s (`supervisionConfirmWait`, under the daemon's 4s `armSpawnBudget`). The two waits are not ordered: the arming child's 3s starts only after its stale-lock check, `gh pr view`, state save and exec, while the daemon's budget started at the spawn, so the daemon may answer `pending` before the child marks the record `pending`; a confirmation after either is still taken for the same generation. The child takes the lock and confirms before any `gh` call; a rejected confirmation exits without supervising. A child started without both variables runs as before and writes no record. A child that confirms after the wait ends the record `confirmed` at the same generation, visible in `cenci babysit status`.

| Outcome | When | Exit |
|---------|------|------|
| `confirmed` | the child recorded itself owner within the wait and that owner is live with a matching start time | 0 |
| `duplicate` | a confirmed live owner already holds the PR; nothing started | 0 |
| `pending` | the wait ended unconfirmed, or another arm is in flight; forwarded, also a bare ack from a daemon that predates `outcome` | 1 |
| `unknown` | the record could not be read, a `confirmed` record whose owner is no longer running, or (forwarded) no usable daemon reply: silence, a write failure, an undecodable or self-contradicting reply, or the daemon closing after it read the request | 1 |
| `refused` | the child exited unconfirmed, an unreadable record, an unverified live lock, the arm was stopped before the supervisor confirmed, or a `not armed` refusal; forwarded, also an unreachable daemon or any daemon reason listed under Forwarded acknowledgement | 1 |

A usage error (including `--json` with `--once`) exits 2.

**Status (#1798).** `cenci babysit status` applies the same owner, requester and child liveness rules as the arm (`liveOwner` and `inFlight`). A `confirmed` record whose owner is not live, a `requested` one whose requester is gone or past `ArmingLivenessGrace`, and a `pending` one whose child is gone read `supervision.state` `stale` with the record's generation and a fixed `reason` (`owner no longer running`, `requester gone or arming grace expired`, `child no longer running`). `stale` is reported only: it is never stored and the decoder still refuses it, and `refused`, `stopped` and an unreadable record are reported as they are, without a liveness probe. Status never rewrites, supersedes or locks the record; superseding stays the next arm's job. With no state file a `stale` `requested` or `pending` arm prints `status` `stopped` rather than `arming`. The owner check falls back to pid liveness alone (see Owner and generation) when the record was written with an empty owner start (a macOS record from before the `ps` start read, or one whose read failed) or when the bounded `ps` start read fails for a live pid now (a timeout, an error or an unparsable date), so a reused pid can still read `confirmed` in either case.

**Recovery primitives (#1848).** Three same-package building blocks for restarting a supervisor that died; the recovery scan (see Supervision recovery below) is their only caller. The claim (`claimRecovery`) writes `requested` at generation+1 with a `process:` origin naming the claimer, only if the generation the caller read is still current. It returns `errSupervisionStale` and writes nothing for a live owner, an arm in flight, a `stopped` or `refused` record (an explicit stop always wins) and a moved-on generation. The attempt store keeps one file per PR in `supervision-recovery/` (a subdirectory beside `supervision/`, so no `*.json` glob of the state directory reads it), owner-checked and strictly decoded like the record, with the attempt count and the next-retry time. A file that is not trusted or does not decode is `recovery budget unreadable` for that PR alone, while an untrusted `supervision-recovery/` directory blocks every PR; nothing is ever rewritten or reset. `record` consumes one launch and, once 3 are spent, returns `recovery attempts exhausted` and writes nothing, so a caller that claims, records and then starts never starts a fourth time; `settle` returns the count to 0 only when the record is `confirmed` with a live owner. The start (`startClaimed`) is host-only, takes the repo and the claimed generation explicitly, runs no `gh repo view` and spawns the child with `CENCI_BABYSIT_GENERATION` and `CENCI_BABYSIT_REPO` only while the record is still `requested` at that generation. The scan resolves the cenci binary through `selfexe.Resolve` (#1934) before it claims anything and starts the child from that path, not from `os.Args[0]`, which names a deleted directory after a plugin refresh. Every supervisor spawn (a host arm, a re-arm and a recovery start) removes `CENCI_LAUNCH_ID`, `CENCI_RUN_LAUNCH_ID`, `CENCI_BABYSIT_GENERATION`, `CENCI_BABYSIT_REPO`, `CENCI_BABYSIT_ARM_GENERATION`, `CENCI_BABYSIT_ARM_REPO`, `CENCI_SANDBOX` and `CENCI_BABYSIT_SUPERVISOR` from the inherited environment (`ScrubSupervisorEnv`, the one list the daemon's forwarded arm shares) before it appends its own handoff, so a daemon autostarted by a hook never passes another launch's ID on. The scan starts it with the recorded state file's options (`recordedOptions`): its agent, interval, launch target and counters. A failed start (the process cannot start, the child exits, the wait runs out, or a live lock with no confirmed record) never writes `refused`: it leaves the record claimable once the child is gone. It costs one attempt, except when no child was spawned: a start that failed before the process existed gives its attempt back (`refund`), keeping the retry delay, and a refund that itself fails is logged and leaves the attempt spent. A child that was spawned and then exited, timed out or stayed unconfirmed keeps its attempt. A refusal before the spawn leaves the record `requested` until its arming grace expires.

### Forwarded acknowledgement (#1786)

A sandboxed `cenci babysit <pr>` forwards the arm to the host daemon (`hostArmSpawn`, `internal/daemon/armspawn.go`), which no longer acknowledges straight after starting the child. One request gets one reply with an `outcome` (`confirmed`, `duplicate`, `pending` or `refused`) and the record's `generation`.

**Refused before the record.** `handleArmRequest` (`internal/daemon/arm.go`) checks the PR, repo, agent, capability and interval first, then the pane and launch ID in the order below. Each refusal is `refused` with no generation, takes no rate-limit token and is logged only under verbose.

1. A non-empty pane that is not `%<digits>`: `tmux pane must match %<digits>`.
2. Missing identity, no `launch_id` (#1601): `arm request carried no sandbox launch identity; run cenci update on the host, relaunch this sandbox, then arm again`.
3. Generic, a malformed `launch_id`: `arm request could not be matched to its sandbox launch`.

A request that passes these can still be refused with the generic reason by the pane binding in `hostArmSpawn`, also before the record: an untagged pane, a mismatched ID, a malformed pane read or a bad recorded container or runtime.

**Paneless arms (#1682).** A request with an empty pane, for example from a tracked Herdr Core terminal, is admitted only through an `Active` Herdr Core refine-run record carrying its launch ID, and only for that record's repository; the supervisor is started for that same repository (below). The record of a tracked tmux run that omits its pane is refused (#2111), since its supervisor would be started on Core; `stop` and `status` still accept it. A request with a pane is judged by the pane alone. No match (none, ended, unreachable Core), a bad recorded container or runtime, or a tmux run record gets the generic reason, a lookup past the budget `host repo resolution timed out`, and a record of another repository `host repo could not be resolved`, all before any container inspect. The supervisor starts with `--backend herdr` (a paned one with `--backend tmux`). Workers started with `cenci open` have no record and are armed from the host.

**Enrolled repository (#2112).** A sandbox can write to its checkout, git config included, so what the checkout says about its repository can be redirected. `dispatch.repos[].dir` and `.repo` in the host config cannot, and the daemon (forwarded `arm`, `stop` and `status`) and the host commands (arm, `status` with or without `--require-idle`, `stop`, `reset`, `resolve`, `wake`) both hold a checkout to them on every request:

| Checkout | Repository | Result |
|----------|------------|--------|
| Inside an enrolled directory | The enrolled one | Allowed |
| Inside an enrolled directory | Another one, forwarded request | Refused |
| Inside an enrolled directory | Host command | Always uses the enrolled repository |
| Not enrolled | Enrolled at another directory | Refused |
| Not enrolled | Not enrolled anywhere | Works as before |

- **Matching.** By path only, never through git metadata. The checkout path and its symlink-resolved form are each matched against the enrolled directories, the deepest directory wins and repository names ignore letter case. Worktrees under an enrolled directory, such as `.worktrees/<slug>`, are covered; a second clone or a worktree outside it is refused for that repository. A clone of another repository nested inside an enrolled directory counts as the enclosing repository unless it is enrolled itself. Two different repositories at one directory, or reached by the two path forms, are ambiguous and refused. So is a path whose deepest match exists only where an enrolled link resolves, while another repository's recorded directory holds that path. An entry with no `dir` enrolls its repository nowhere.
- **Forwarded requests** are checked after the container resolution, which still requires `origin` to name the requested repository. A refusal by the table is `host repo could not be resolved`; a broken config or an ambiguous directory is `host repo resolution failed`. A refused arm makes no `gh` call, record or process.
- **Host commands** look up the working directory (not `--dir`). In an enrolled checkout they make one `gh repo view <enrolled repository>` call, whose answer supplies the spelling used for state files, so in an enrolled fork they act on the fork. In an unenrolled one they ask `gh repo view` as before and, if that repository is enrolled elsewhere, fail before any state read, signal or write, naming the repository and its directory: run the command there. Inside a sandbox the client reads no enrollment.
- **Broken config.** A missing file enrolls nothing. A file that exists but cannot be read or parsed, or a `dir` that is not a string or is a relative path, refuses every forwarded request and every host command listed above, `stop` included, until it is fixed; the host error names the file.
- **Enrolling.** Enroll the primary checkout with `cenci dispatch enroll` and check the repository name it prints: enrollment reads `origin` once. After a GitHub rename, a forwarded request under the new name from the enrolled checkout is refused until the old enrollment is replaced: point `origin` at the new name, run `cenci dispatch unenroll --repo <old name>`, then `cenci dispatch enroll`. Unenrolling removes the whole entry, so restore its settings (`--session` and any others) on the new one. Until the enrollment is replaced, the new name is not protected from unenrolled checkouts.
- **Links.** Always enroll the real path. An enrollment recorded through a symlink can stop holding its checkout if a sandbox can replace another enrolled directory. A nested enrolled directory reached through a link inside the outer checkout is matched by its recorded path only. A forwarded request needs the container's checkout path itself to be in the enrolled directory: a symlink pointing into it is not enough.
- **Known gap: an enrolled directory inside, or aliased into, a sandbox mount.** An enrolled directory must not live inside, or be aliased into, a checkout a sandbox mounts. `cenci open` mounts the whole repository around the directory it is run in, and from any directory outside a git repository all of `~/Repos`. Reachable from such a default mount: (a) an enrolled repository nested inside another checkout, enrolled or not: that checkout's sandbox can write everything in it, and when the outer checkout is not enrolled it can also replace the enrolled directory with a symlink; (b) a repository recorded through an alias that points into another checkout: that checkout's sandbox can replace what the alias leads to with a symlink, and one sandbox is enough when the outer checkout is unenrolled; (c) a swapped link inside an enrolled checkout, reached through such an alias, that points at an unenrolled one. A link target that another repository's recorded directory holds is refused as ambiguous. Any other target (an unenrolled directory, or one enrolled only through an alias) counts as the replaced directory's repository: a checkout there is treated as enrolled for it, by forwarded requests and host commands alike.
- **Rollout and limit.** The daemon applies this only after `cenci` is updated on the host and the daemon restarted (`cenci daemon restart`). Running supervisors and recovery restarts keep their recorded repository. One unenrolled repository can still reach another unenrolled one ("Remaining gaps" in [`tmux.md`](tmux.md)).

**Record before start.** After the rate limit, the pane and launch binding, the repo resolution (the enrollment check included), the canonical-name check (below) and the supervisor caps (`admit`), the daemon writes the `requested` record (`babysit.RequestForwarded`) before `armStartBabysit`. Its requester is the daemon and its origin is `launch:<sha256 of the launch ID>`, never the ID. The key is the request's repo, already verified against the bound container's `origin`, the host enrollment of its checkout and GitHub's spelling. An unreadable record is refused with no process started and the file untouched; a live confirmed owner is answered `duplicate` and an arm in flight `pending`, and neither starts anything.

**Canonical name (#2111).** A state file, its lock and its supervision record are named by the exact repository spelling, and the arming child no longer asks GitHub for it. So after the repo resolution and before `admit`, the daemon runs `gh repo view <requested repo> --json nameWithOwner` on the host and admits the arm only when the answer is byte for byte the requested repository. Otherwise another spelling could start a second supervisor, or give a stopped one a fresh state without its automerge pin and holds. The call runs from `/`, never the container-writable checkout, with `GH_REPO` cleared, inside `armSpawnBudget` and outside the reservation lock. A lookup past the budget is refused with `host repo resolution timed out`, any other `gh` failure or unusable answer with `host repo resolution failed`, and another name (other letter case, or the new name of a renamed repository) with `host repo could not be resolved`. None of them writes a record or starts a process. Forwarded `stop` and `status` and recovery restarts make no such check.

**One spelling per PR (#2111).** `admit` also refuses a (repo, PR) that is live or reserved only under another letter case, with `host repo could not be resolved` and no record or process; the recorded spelling is still admitted. The recovery scan reports the same refusal as `PR is supervised under another spelling of the repository`. A supervisor under an old spelling arises only after the repository is re-cased or renamed on GitHub. `admit` catches the re-case; after a rename the new name is another repository to it, so an arm under the new name is not refused because of the old supervisor. Host `stop`, `status` and `reset` look a supervisor up by the spelling `gh repo view` reports now (in an enrolled checkout, for the enrolled repository), so they do not find one recorded under the old one. It ends when its PR is merged or closed. Ending the process its state file records as `pid` is not enough: its supervision record still reads `confirmed`, so the daemon's recovery scan starts it again under the recorded spelling.

**The child's repository (#2111).** For a pane-bound and a paneless arm alike, the daemon hands its arming child the repository it verified in `CENCI_BABYSIT_ARM_REPO`, beside the record's generation in `CENCI_BABYSIT_ARM_GENERATION`, which marks the child (`ForwardedArm.ChildEnv`). A marked child uses only that repository and runs no `gh repo view`, so an `upstream` remote or a `gh repo set-default` in the container-writable checkout cannot move a host supervisor to another repository. The child reads and unsets both variables before it starts any subprocess (`takeForwardedArmEnv`) and checks the marker first. A marker that is not a positive integer is refused with `the forwarded arm's generation marker is invalid`, and a marked child whose repository is missing or not `owner/name` with `` the forwarded arm names no valid repository; restart the host daemon with `cenci daemon restart` ``. Neither falls back to a lookup, and neither writes anything. A daemon started before #2111 marks its child without naming a repository, so its forwarded arms are refused until it is restarted. The daemon starts the child with no stdout or stderr, so the sandbox does not see the child's reason: the arm ends with `the spawned process exited without taking over the arm`. Restart the host daemon with `cenci daemon restart`, then arm again. A daemon that predates the marker sends neither variable, and its child still looks the repository up until that daemon is restarted. A host arm has no marker and ignores `CENCI_BABYSIT_ARM_REPO`.

**Parent-bound adoption.** The arming child runs `requestAdopting()`; no environment variable or request field hands it a record (the daemon hands it only the repository and the generation marker above), and `CENCI_LAUNCH_ID`, `CENCI_RUN_LAUNCH_ID`, `CENCI_BABYSIT_GENERATION` and `CENCI_BABYSIT_REPO` are stripped from its environment. `requestAdopting` adopts the daemon's record (generation and origin kept, the child becomes the requester) only when it is `requested`, its requester is the child's own parent (pid plus start time from `os.Getppid()`, read through the same probe the daemon used for its own identity; on macOS both sides carry the start `probeSupervision` reads through `ps -o lstart=` (see Owner and generation), and where that read fails both are empty and the pid alone decides, the rule `capacity.ProcessGone` applies to liveness, while a start time on one side only never matches), its origin is a `launch:` fingerprint, it is inside `ArmingLivenessGrace` and its `child` is the adopting process itself (#1888). Only the child the daemon started can take the record over; the rule has three parts:

- The daemon records the child it started, its pid and start time, in the record's existing `child` field (`babysit.ForwardedSpawned`, reached through the `armRecordChild` seam) right after `armStartBabysit` returns and before the reaper and the wait start. It writes only on a `requested` record of the arm's own generation and reads the start time once through the same probe; any other state or generation is an error and leaves the record byte for byte as it was. No schema change: `child` already exists, and the supervisor still records itself there after adopting.
- Adoption requires `child` to equal the adopting process (pid and start time; a start time on one side only never matches). A record whose `child` is zero or names another process is never adopted, so another child of the same daemon, one for the same repo and PR, cannot take it and be answered `confirmed` for a supervisor the daemon did not start for that request. An old daemon's child-less record is likewise never adopted: the arm ends `pending` and the old reaper refuses it. There is no compatibility fallback.
- The arming child can read the record before the daemon's write lands, so while the record is still its parent's launch-origin `requested` record with no `child` it re-reads every `supervisionPoll` for at most `adoptionChildWait` (1 second, below `supervisionConfirmWait` and the 4s `armSpawnBudget`) and adopts as soon as the record names it; otherwise it ends `pending`, as an arm in flight does. A record that names another child, or a host arm's `process:` origin, is never waited on.

A `stop` before the adoption is final for that arm (#2023). The daemon marks the child it starts with its record's generation in `CENCI_BABYSIT_ARM_GENERATION` (above); the child unsets it before it starts anything, and `ScrubSupervisorEnv` strips it from every supervisor. A record `stopped` at that generation or a later one is left unwritten, whatever parent or child it names, and the child ends `refused` with `the arm was stopped before the supervisor confirmed` and starts no supervisor, even when stop landed before the daemon recorded a child that has since been reparented or cannot read its parent's start. A child of a daemon that predates the marker still recognizes a `stopped` record with a `launch:` origin whose requester is its own parent or whose `child` is itself. A daemon started before this change passes no marker, so the old stop-then-start window (stop lands before the daemon records a child that is then reparented or cannot read its parent's start) stays reachable until that daemon is restarted. A host arm has no marker and takes the next generation, and a new forwarded arm is a new record, so neither is blocked.

Anything else is classified as before, and a host arm, whose parent is a shell, never adopts. If the daemon cannot record the child, it writes one always-on log line (see **Log**), never kills the child and never answers `confirmed`.

**Wait.** After the start the daemon polls the record lock-free, on the connection goroutine and never `d.loop`, for `min(what is left of armSpawnBudget, armConfirmWait)`. `armSpawnBudget` (4s) also paid for the pane read, the repo resolution, the canonical-name `gh repo view` and the record write, and sits under the client's 5s response deadline. The daemon never writes the record during the wait. The arming child saves the `arming` state file the close guard reads, with the PR's closing issues, before it starts the supervisor, and the supervisor confirms only after that, so `confirmed` never precedes the file. If the child's own `gh pr view` failed, it still saves the file but without the closing issues (it prints `could not resolve closing issues yet`), and the guard joins on the ticket from the supervisor's first tick.

| Found by the wait | Reply (`ok`) | Reason |
|-------------------|--------------|--------|
| confirmed, live owner, this generation | `confirmed` (true) | |
| still `requested` or `pending` at the end | `pending` (false); the record is left as it is, so a duplicate delivery spawns nothing | `the supervisor has not confirmed ownership yet` |
| refused | `refused` (false) | the stored text if it is one of the three the Reaper paragraph names, else the exit text |
| unreadable | `refused` | `the supervision record is unreadable` |
| unreadable for another reason | `refused` | `the supervision record is unavailable` |
| absent or another generation | `refused` | `the supervision record moved on to another arm` |
| `stopped`, even after confirming | `refused` | `the supervision was stopped before the arm was acknowledged` |
| confirmed, owner gone | `refused` | `the supervisor recorded as owner is not running` |

`ok` is true only for `confirmed` and `duplicate`, so an older sandbox client never reads `pending` as success: it prints `not armed: …`. A new client reads `ok` true with no `outcome` (an older daemon) as `pending`. `unknown` exists only in the client. The ipc receiver's own nacks (an undecodable `babysit-arm` body, no handler) carry `refused`; the connection-limit close, an oversize line and an undecodable envelope never reach the kind and reply nothing, which the client reads as `unknown`.

**Reaper.** `reapArmSpawn` is the one writer after the child exits, in this order: `Wait`, `RefuseForwardedOnExit`, then closing the channel the wait watches, so the wait's last poll sees the refusal. It refuses only a `requested` record still requested by the daemon (`the spawned process exited without taking over the arm`; this includes a record that names the child the daemon started, `ReasonArmNotAdopted`, when that child exited without adopting it, and a child that exited before the daemon recorded it), and a `requested` record whose adopted requester and recorded child are both gone (an adopted record always names the adopting child, so its gone requester is normally that child itself), or a `pending` one whose child is gone (`the supervisor process exited before it confirmed ownership; see the supervisor log`). A failed start is refused with `failed to spawn host babysit supervisor`. Any other record, a confirmed one above all, is left alone. Only those three texts are relayed to a sandbox; any other stored reason is answered with the exit text and stays readable through host `cenci babysit status`.

**Client.** A dial failure is `refused`; a transport error or silence is `unknown`; a nack with outcome `refused` or none is `refused` with the reason verbatim; `pending` and a bare ack are `pending`; `confirmed` and `duplicate` need `ok` true; any other combination is `unknown`. `--json` reports `where` `forwarded` and the daemon's generation. Only `confirmed` prints `…the supervisor now runs on the host`; `duplicate` is an error starting `supervisor already running for PR #`, `pending` and `unknown` print `arm status unknown: …; check with cenci babysit status <pr>`, and `refused` prints `not armed: <reason>`. The old `verify or re-arm` instruction is gone from the client.

**Log.** Each outcome that has a record writes one always-on line, `arm: forwarded arm outcome=… pr=… repo=… generation=… reason=…`; when the record held a refusal text the daemon did not write itself (answered with the exit text), the same line ends with ` stored="…"`, the stored text stripped of control characters and cut to 256 bytes, so the host log keeps the real reason. A started child the daemon could not record in `child` writes one line, `arm: could not record the started babysit child pr=… repo=… generation=…: <error>; the record cannot be adopted by the started child`, with the package's path-free error. The line promises no later refusal, because the record may meanwhile have been stopped, refused or moved on, and the reaper leaves such a record alone. Each reaper refusal writes one more line, and a refusal the reaper could not write (an unreadable record, a busy lock, an I/O error; the record may then read in flight until its arming grace ends and the daemon may already have answered `pending`) writes one line saying so, with the package's path-free error. All of them run only after a token from the rate limiter, and a child starts only for an admitted request, so the lines are bounded by the token bucket (`TestForwardedArm_AlwaysOnLinesBoundedByTokenBucket`). Rate-limited requests and rejects before the record stay verbose-only, so a container cannot flood the log. No line carries the launch ID.

**Comparison with the prior flow (P33).** The prior flow answered ok right after `Start`, with no record, no wait and no read. Counts come from the seams, not a benchmark: `TestForwardedArm_SeamCounts` (`internal/daemon/armspawn_test.go`) for one forwarded arm that confirms at once, `TestRun_DaemonChildAdoptionCosts` (`internal/babysit/babysit_test.go`) for the child, and `TestForwardedArm_RecoveryTimeFromChildExitToRefusedRecord`.

| Measure | Prior flow | This flow |
|---------|------------|-----------|
| Process starts | 1 | 1 |
| Daemon supervision-record process probes | 0 | 3 (its own identity when it writes the record, the started child's start time when it records `child`, the owner's liveness at the first poll) |
| Daemon `gh` calls | 0 | 1 (`gh repo view <repo> --json nameWithOwner`, the canonical-name check) |
| Arming child `gh` calls | 2 (`gh repo view`, `gh pr view`) | 1 (`gh pr view`; the repository comes from the daemon), with 1 supervisor start and 4 probes counted for the adoption |
| Pane reads and bound-container resolves | 1 and 1 | 1 and 1 |
| Daemon-side wall time to a `confirmed` reply (the floor, with a fake supervisor that confirms synchronously) | none: ok straight after `Start`, before any supervisor confirmed | tens of milliseconds (13 ms in the last run; asserted under 3 s, a generous bound for a loaded or `-race` run). A real `confirmed` reply also waits for the daemon's `gh repo view`, the arming child's `gh pr view`, the exec and the supervisor's own confirm, bounded by the 4s budget |
| Wait for a child that never confirms | none: the ack claimed success | 4s (`armSpawnBudget`); the client's elapsed time is asserted under the 5s deadline |
| Recovery from a child exit to a `refused` record | never: no record, and the daemon had already said ok | about 20 ms (asserted under 3 s) |

## Supervision recovery (#1740)

`Recovery.Scan` (`internal/babysit/recover.go`, #1849) finds supervisors that died and restarts them through #1848's claim, attempt store and start. `NewRecovery(admit)` takes the daemon's `armReservations.admit` (`func(repo, pr) (release, reason, err)`); a nil `admit` fails closed. It returns one `RecoveryEntry` per PR that needs reporting (`repo`, `pr`, `outcome` `pending|recovered|blocked`, a fixed `reason`, a `nextAction`) and a report with the three counts. Its caller, the daemon (#1850, `internal/daemon/babysitrecover.go`), runs it off the loop and never twice at once, because a start blocks for up to `supervisionConfirmWait`.

**Daemon caller (#1850).** The loop scans once at its start, then every 60 seconds (`babysitRecoverInterval`) and on a coalesced wake (`wakeBabysitRecovery`, a seam #1682 and #1683 can feed; the only callers today are tests, so production triggers are the startup scan and the timer). One scan is in flight at most, under a 5 minute bound (`babysitRecoverTimeout`, not the attention scan's 30 seconds, because every stale PR costs a `gh` call and a start waits for its confirmation); a tick during a scan starts nothing, and wakes during it give exactly one follow-up. Every restart is admitted through `armReservations.admit` (8 per repository, 24 per host), so a forwarded arm and a recovery start for the same PR start one child. `installHostSeams` wires the scan only when neither `CENCI_SANDBOX=1` nor `CENCI_BABYSIT_SUPERVISOR` is set: a start refuses under either, but only after its claim and attempt are written, and a daemon that a supervisor's `cenci run` autostarted inherits the second, so without this gate every lost PR would burn its 3 attempts. A gated daemon logs one `babysit-recovery: disabled (...)` line at start, naming the sandbox or `CENCI_BABYSIT_SUPERVISOR`, and publishes no summary, so `cenci status` keeps showing `unknown (not reported)`. The report becomes the omitempty `babysitRecovery` snapshot object that host `cenci status` prints as `babysit recovery:` lines. The broadcast carries the counts and the stale flag only, with `entries` always `[]` (#1937: the socket directory is mounted into every sandbox); the full entries go to the owner-only host-private file `$XDG_STATE_HOME/cenci/babysit-recovery/summary.json`, written on every change and when the summary is marked `stale`, and host `cenci status` reads the blocked PR lines from it (and prints `host summary: unavailable (missing|unreadable|out of date)` when the file cannot vouch for the counts, its blocked entries included). A failed write logs one `babysit-recovery:` line until a write succeeds, and the broadcast still goes out; the write is retried on every following scan, changed summary or not, until it succeeds. The file is never written in a sandbox or under a supervisor, since the same gate leaves its seam nil. A scan that fails (a directory that cannot be listed, a timeout) keeps the previous summary, marks it `stale`, and logs one `babysit-recovery:` line until a scan succeeds; a scan still running past its bound does the same (the loop notices on a tick, because a hung `gh` call ignores its context), and the next good scan clears `stale`.

**Scope.** Only `<babysit state dir>/supervision/` of the standard host state directory is listed, and only names of the form `<12 hex>-<pr>.json`. A record under a repository's `.cenci/pipeline/`, in a copied directory or in a custom `--state-dir` is never read and nothing under it is touched; a supervisor armed with `--state-dir` stays manual. A record that another uid owns, that group or others can write, that does not decode strictly or whose repo and PR do not match its file name is reported `supervision record unreadable` (repo `?`, the PR from the file name) and left byte-identical. A state file with no supervision record (a crash before the record existed) belongs to #1764: no entry. A directory that cannot be listed is an error with no path; an absent one is an empty report.

**Classification**, first match wins, from the record alone:
- `stopped`: no entry, uncounted.
- `refused`: `blocked` `supervisor arm refused` (never retried; the arm will not start a supervisor). The record's stored reason is printable and bounded but not path-free, and an entry reaches the sandbox-mounted broadcast socket, so it is never reported (#1850; this replaces the pass-through #1849 had). Host `cenci babysit status` still shows it.
- a process the state is judged by that is alive while its start time cannot be read although the record has one: `blocked` `supervisor liveness unknown`, delayed in memory like the outcomes under the attempt budget below, with no attempt spent.
- `confirmed` with a live owner that has no start time to compare, because the record's owner start is empty (a macOS record written before the `ps` start read, or one whose read failed) or the probe reads none now (the line above takes a record that has a start while the probe reads none), and whose command line does not confirm the PR's supervisor: `blocked` `supervisor liveness unverified` (#1936). The command line is skipped only when the recorded and the probed start are both non-empty (#1987), so a record written with an empty start keeps this check even when the probe now returns a start; a macOS owner whose recorded start differs from the probed one is not a live owner at all, so its record is stale and recovered. The liveness alone cannot tell the supervisor from an unrelated process that reuses its pid, so the scan reads the owner's command line and tests it with `cmdlineIsSupervisor` (it needs the PR number, or `#<pr>`, as the token right after `babysit`: the supervisor's own argv is `babysit <pr> --agent ...`, and a foreground `babysit #<pr> --once` run keeps its hash in argv, so `babysit 142`, `babysit #142`, `babysit-42` and `babysit stop 42` are not PR 42's supervisor), without `processOwned`'s #787 liveness fallback. Where procfs is readable, the command line is `/proc/<pid>/cmdline` and one that cannot be read (a hidden or reused pid) is not a confirmation; `ps` is never run. Where procfs is unavailable entirely (macOS), the command line comes from one bounded `ps -ww -o command= -p <pid>` (fixed argv, no shell, an absolute `/bin/ps` or `/usr/bin/ps`, a 1 second timeout, a 16 KiB output cap, stderr discarded). A command line that names the PR's supervisor confirms it: no entry, and the attempt count settles (below). Another command line, or a `ps` that fails, times out or prints nothing, leaves the entry. So on macOS a healthy supervisor verifies through `ps` and settles as on Linux, and the entry shows for a foreign pid holder or for a `ps` that did not answer. The entry is fresh on every scan: no in-memory delay, so a real death is recovered on the scan that sees it, and the attempt count never settles while it shows (below). It clears by itself: when the pid holder exits, the record goes stale and the next scan recovers it, and when a later `ps` read confirms the supervisor, the next scan reports nothing. To check by hand, look in the host process list for a `cenci babysit <pr>` process. `cenci babysit status <pr>` cannot settle it: for a record with no start, where procfs is missing, it is pid-only too (#787), so a reused pid can still read `confirmed` and live there. On every host, Linux included, `cenci babysit stop`, `reset` and `resolve` refuse a state-file PID whose command line does not confirm the PR's supervisor (`refusing to signal pid <n>`) and signal nothing (#2070, see "The state-PID check" above). Linux owners always have a readable start time and are classified as before, with no command-line read, and so is a macOS owner recorded and probed through the `ps` start read.
- `confirmed` with any other live owner: no entry, and the attempt count settles (below).
- an arm in flight (`requested` with a live requester inside `armingLivenessGrace`, `pending` with a live child) or a `requested` record whose recorded child is alive: `pending` `arm in progress`, never claimed.
- anything else is stale and recoverable: a `confirmed` record whose owner is gone, a `pending` one whose child is gone, a `requested` one whose requester and child are gone or whose grace ended.

**A stale record**, in this order, with no supervision or attempt store lock held across a `gh` or tmux call. Before the PR read, the attempt file is read (`recovery budget unreadable` blocks that PR) and the PR waits until its retry time; then the repository's `localmode` `WorkHold()` (`blocked`, `reason` the hold's fixed leading text, else `local policy hold`, so no config content or path reaches an entry). Then `gh pr view --repo` (`GitHub unavailable` when it fails or the state is not `OPEN`, `MERGED` or `CLOSED`): a merged or closed PR moves its record to `stopped` through a generation-checked host stop, with no entry and no file deleted. Then the attempt budget. Then the state file and launch target (a recorded directory that is not absolute counts as gone), then the cenci binary (`selfexe.Resolve`; when it fails the entry is `pending` `supervisor start failed`, the cause goes to the host log only (the daemon's stderr; on macOS, when the launchd agent started the daemon, `~/Library/Logs/cenci-watch.log`), and nothing below runs: no claim, no admission, no attempt), then a lock-free re-read that reclassifies the whole record, so a stop, a late confirmation or a newer arm that landed meanwhile is not claimed over (the next scan reclassifies). Then `admit`, `claimRecovery` (a stale claim gives the reservation back and adds no entry), the attempt record and `startClaimed`.
- A stopped or unreadable state file never restarts a PR (`supervision record unreadable`), and a missing one starts only a `requested` record (`no recorded agent` otherwise). That record starts with the policy's agent, the enrolled `repos[].dir` (`localmode.ReadDir`) and session and `defaultResetInterval`, or is `blocked` `no recorded agent` when the policy names no agent.
- A recorded Herdr Core target is restarted with no tmux probe; only the directory rule applies. Otherwise the launch target is the recorded session when its tmux session is live, else the repository's enrolled session when live on the dedicated socket (`enrolledTarget`), else `blocked` `launch target missing`. An empty recorded session or directory counts as gone, so `resolveLaunchTarget`'s ambient tmux fallback is never reached; a probe that errors is `launch target unknown`.
- A confirmed start is `recovered` and its reservation stays held; an unconfirmed one is `pending` `supervisor confirmation pending`; a failed one is `pending` `supervisor start failed`, with the cause logged on the host only. Both leave the record `pending` (never `refused` or `stopped`) and give the reservation back.

**Reasons and next actions.** The reason set is closed; the only texts outside it are the `WorkHold()` leading texts (`local mode off`, `codex unattended handoff unverified`, `invalid local mode`, `local mode config unreadable`, ...).

| Reason | Outcome | Next action |
|--------|---------|-------------|
| `supervisor restarted` | recovered | none; the supervisor is running |
| `arm in progress`, `supervisor confirmation pending`, `supervisor start failed`, `recovery retry scheduled`, `supervisor cap reached`, `supervisor count unavailable`, `PR is supervised under another spelling of the repository` | pending | wait; the next scan retries on its own |
| `supervisor liveness unknown`, `GitHub unavailable`, `launch target unknown` | blocked | wait; the next scan retries on its own |
| `supervisor liveness unverified` | blocked | check that the PR's supervisor is still running; the next recovery scan checks again |
| a work hold | blocked | clear the local policy hold; the next scan retries on its own |
| `supervision record unreadable`, `recovery budget unreadable` | blocked | inspect and fix the host babysit files for the PR, then `cenci babysit <pr> --agent <agent>` |
| `supervisor arm refused`, `recovery attempts exhausted (3/3)`, `no recorded agent` | blocked | `cenci babysit <pr> --agent <agent>` (the agent from the state file, then the policy, else the placeholder) |
| `launch target missing` | blocked | `cenci babysit reset <pr> --session <name> --tmux-socket <path>` |

**Attempt budget and backoff.** A PR gets 3 launches, persisted in `supervision-recovery/<sha256(repo)[:6]>-<pr>.json` beside `supervision/` (the count and the next-retry time, the #1848 store). A launch records its attempt after a successful claim and before the start, and sets the next-retry time to now plus 60 seconds doubled once per attempt already spent (60s, 120s, 240s). A scan before that time starts nothing and makes no `gh` call: it repeats the last entry, or reports `pending` `recovery retry scheduled` when it has none (a restarted daemon keeps the persisted time). Any outcome after the PR read that starts nothing (`GitHub unavailable`, a refused admission, a state file or launch-target reason, an unresolvable cenci binary, exhausted), a start that spawned no child (its attempt is given back) and an unknown liveness, spends no attempt; it delays the next retry in memory by `min(60s << step, defaultMaxInterval)`, where the step is the persisted attempts plus the consecutive such outcomes of that PR (up to the 60-minute ceiling), so a stuck PR costs a bounded number of `gh` calls. A failure that spawns no child (#1934: an unresolvable binary, a refused state file read inside the start, a stale lock that cannot be cleared) is never exhausted, because it spends no attempt: it stays `pending` `supervisor start failed` and retries at that backed-off pace until the cause is fixed or the PR merges or closes (the in-memory step restarts at 60 seconds after a daemon restart). The cause is on the host log only (on macOS, when the launchd agent started the daemon, `~/Library/Logs/cenci-watch.log`; the directory must exist), so check it when the entry repeats. An exhausted PR still stops once it merges. The count returns to 0 only through `settle`, which the scan calls only once `now` is past the persisted next-retry time by the healthy window (`recoveryHealthyWindow`, 30 minutes: far past the longest retry delay of 4 minutes and the 60 second scan cadence, well under the 2 hours after which a supervisor is plainly healthy): a supervisor that confirms and dies within that window, including one that survives two minutes, keeps spending attempts and ends `blocked` `recovery attempts exhausted (3/3)`, while one that stays confirmed past it starts fresh. The count never settles for an owner reported `supervisor liveness unverified`, which also leaves the in-memory delay untouched.

**What the scan writes (P43).** Its own writes are the generation-checked record transitions (a claim, the stop of a merged or closed PR) and the attempt store; it never deletes a supervision record, a state file or a lock, and its blocked, skipped, stopped, merged and closed paths delete nothing. Only #1848's start path clears a stale lock, and only one whose pid is provably gone (`clearStaleLock`); the record, the state file and the `supervision/` and `supervision-recovery/` store locks remain after a start. An unreadable file is never rewritten.

**Measured cost of one scan (#1851).** One PR, from `watch/babysit_recovery_test.go` (only host effects replaced; counts asserted exactly, time only bounded at 20s). "Owner checks" are the state reads: one per record or attempt file read, two per state file read. The confirmation wait's own polling is excluded.

| Scenario (test, `TestBabysitRecoveryE2E_` prefix) | Time to recover | Owner checks (state files / records) | Process probes | Launches | `gh` calls |
|---|---|---|---|---|---|
| Steady state, live owner (`RestartInAFreshProcess`, `RepeatedScansAfterConfirmationStartNothing`) | nothing to recover, under 1 ms | 2 (0 / 2) | 3 | 0 | 0 |
| Outage, GitHub down (`AGitHubOutageSpendsNothingAndTheFirstEligibleRetryRecovers`) | not recovered | 1 (0 / 1) | 2 | 0 | 1 |
| Outage, first eligible retry (same test) | about 45 ms after the 60s delay | 10 (2 / 6) | 9 | 1 | 2 |
| Reboot, stale record (`RestartInAFreshProcess`) | about 45-100 ms | 10 (2 / 6) | 9 | 1 | 2 |

## Rules

- **Distinguish comment staleness from review-resolution completeness.** In `tick()`, comments are detected asynchronously via `detectNewFeedbackKeys()` and can arrive mid-tick on already-resolved review threads (a new comment on a closed thread is a valid, late event). Review resolution, by contrast, is fully determined by the `reviews` slice fetched at tick-start and cannot become stale within the tick — a `CHANGES_REQUESTED` review that appears alongside a later `APPROVED` review in the same first-ever tick is a valid supersession, not a race. When reordering `tick()` operations (e.g., moving `reconcileFeedback` before `detectNewFeedbackKeys` to fix new-comment detection), verify the reorder's scope against the data source's guarantee: a reorder that protects asynchronous comment arrival must preserve the existing same-tick review-supersession logic for already-fetched data, or fix it separately with a narrowly-scoped block gated on `reviewsComplete`. Do not assume that breaking existing cross-package tests with a reorder means the old code was incorrect — audit the data source's completeness first (#897).
- **When a hold set gates a launch, enumerate every key state that exists while the confirming read is failing, not only the held state.** An attestation or held set that suppresses a `babysit-review` launch must also exclude the attested or held key from the launch trigger itself: after a human attests a held key, a failed feedback read on the next tick leaves that key pending and unheld, and without that exclusion the tick relaunches a worker on a thread GitHub already reports resolved and attested. Two independent reviewers flagged this on #862; cover it with a test that fails the confirming read after the attestation.
- A side-effect added to a babysit tick (a comment post, a label write) must log its own error at the failing site. The detached supervisor loop prints and stores no tick error, so a persistent failure shows only the `retrying` status and the side-effect fails silently. Log one sanitized, path-free line where the call fails (see `watch/internal/babysit/tick.go`, #2029).
- **A babysit state field read at arm time must record a failed read as unknown, never as empty.** `babysit` arming fetches `ClosingIssues` from `gh` and persists the result. An empty list written after a failed read reads as "closes nothing" to a later fail-closed reader such as `ArmedTmuxSupervisor` (`watch/internal/babysit/target.go`), which then lets a launch through. Persist the failure as its own unknown marker (or refuse the arm), have readers hold on unknown, and cover it with a test where the read fails at arm time (#1802).
- **A new early hold or `break` in a babysit tick must come after the lasting state write it would skip.** A hold that replaces a worker launch (`watch/internal/babysit/tick.go`) placed above the `CIRepairPaused` write left a used-up CI budget unrecorded, so a later `deriveLegacyCIPause` read would have marked the cap notice as sent. Write the state first, then check the hold, and cover it with a test that reads the state back after the held tick (#1682).
- **Before replacing a lookup with a value passed in, check what normalization the lookup did, and whether state keys or policy depend on it.** The arming child's `gh repo view` also canonicalized the `owner/name` spelling. Babysit state is keyed on the exact spelling (`statePath` in `watch/internal/babysit/state.go`), so a sandbox-chosen letter case after stop and re-arm started fresh state and lost the automerge pin and holds. The canonical-name check in the daemon (`watch/internal/daemon/armrepo.go`) restores that normalization; a plan that only refuses other spellings of live or reserved state misses stopped state and the reverse arm order. Cover it with a re-arm test under another letter case, both with stopped state and in reverse order (#2111).
- **A supervisor that consumes `cenci run --json` must surface `recovery`, not only `state`.** In `--json` mode an `unknown` result writes nothing to stderr and `Reason` is not serialized, so the `recovery` key is the only explanation. Decoding `state` alone drops it and leaves the held supervisor with no reason. Carry `recovery` into the supervisor's own hold or log line, and test the printed output for an `unknown` run (#2046).
