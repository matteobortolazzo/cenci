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
when a machine joins, returns or disappears and at least every five minutes.
After a link outage Watch waits for Core's mirror refresh before treating a
reconnected peer as current. A connected transport can precede its snapshot.
A disconnected machine can retain stale locators until the next authoritative
snapshot for that peer. A new Core identity or a reused alias cannot inherit
another machine's cached rows.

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

## Verification

Run `go test -race ./internal/herdr` in `watch/` for controlled disconnects,
gaps, missed snapshots, stale replays, burst delivery and slow consumers.
On Linux, set `CENCI_TEST_HERDR_CORE` to the absolute path of the pinned
binary and run `go test -count=1 -v -run '^TestHerdrCoreObservations$' ./internal/run`.
This starts two disposable Core sessions over local pipes. It compares ten
local CLI probes with ten reads of one shared observation, times a status
change and a restart, removes the peer and verifies the program survives
viewer cancellation. The reporters emit OSC 7501 without a Watch hook.
