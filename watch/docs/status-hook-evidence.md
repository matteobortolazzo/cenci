# Watch status verification

**Keep both Watch publishers enabled.** Neither Claude Code nor Codex has
verified coverage across the [required modes](status-hook-cutover.md#preparing-the-marketplace-release).
Terminal liveness, a zero exit code and an idle report cannot establish
that an agent completed a turn.

## Native runs on Herdr Core

[The native test](../native_status_test.go)
([#2098](https://github.com/matteobortolazzo/cenci/issues/2098)) runs Claude
Code 2.1.358 and Codex 0.180.0 on Herdr Core 0.1.23, Linux x86-64, with no
Watch status hooks, against a [scripted loopback model](../native_model_server_test.go),
which counts as observed. Both placements use the model that `cenci open` passes:
`sonnet` (requests name `claude-sonnet-5-6`) and `gpt-6.1-terra`.

Attended is the interactive client; batch is `claude -p` or `codex exec`.
Reports come from `herdr-core events --json`, without the sandbox launcher's own
startup `idle`. A launch with no model request fails the test, so "no client
report" means a client that ran and stayed silent. Attended Codex runs with
`--no-daemon` on the host. Container runs use the `cenci open` attach command in
a bare `ubuntu:24.04` container with the client packages mounted, not in the
built sandbox image.

### Batch verdict

Claude Code: **batch gap confirmed**. Codex: **batch gap confirmed**. Both failed
`active`, `failure` and `turn-terminal-live`, which judge the gap, on the host and
in a container; batch runs reported nothing, `ci-repair` included. In a
container, Ctrl+C on a Claude batch run ends the attach (`docker exec -i`, no
tty) while the client keeps running.

Since [#2100](https://github.com/matteobortolazzo/cenci/issues/2100),
`cenci format-stream` reports a Claude batch run's state from its result stream
([the adapter](status-hook-cutover.md#claude-batch-adapter)). The two Claude
`ci-repair` rows below run that command, on the host and in a container, and
show `working` then `done` with the adapter
([`watch-integration` run](https://github.com/matteobortolazzo/cenci/actions/runs/52036137400/job/160894000213)).
The other batch rows run `claude -p` directly, without the formatter, so the
verdict above still describes the client without it.

Since [#2101](https://github.com/matteobortolazzo/cenci/issues/2101),
`cenci format-stream --agent codex` reports a Codex batch run's state from its
`codex exec --json` events
([the adapter](status-hook-cutover.md#codex-batch-adapter)). The two Codex
`ci-repair` rows below run that command, on the host and in a container, and
show `working` then `done` with the adapter
([`watch-integration` run](https://github.com/matteobortolazzo/cenci/actions/runs/52077483749/job/161026205001)).
The other batch rows run `codex exec` directly, without the formatter, so the
verdict above still describes the client without it.

### Failed checks in attended runs

In both placements, Claude Code passed every attended check. Codex failed three, and no ticket in the [#1677](https://github.com/matteobortolazzo/cenci/issues/1677) series budgets a fix for it reporting `done` while work runs or a question is open:

- `background` and `child`: it reported `done` while the work was still alive.
- `choice`: it never reported `blocked`, and reported `done` while the question
  was still unanswered. The typed answer started a reported turn, so `resume`
  passed.

### Check rules

A check with no client report is always a fail. A failed check is a result and
does not fail the test.

| Check | Passes when |
|---|---|
| `session-start` | A client report arrives before any turn completes |
| `active` | The report is `working` while the model response is held open |
| `idle-without-completion` | A report exists and is not `done`: at the idle prompt when attended, during the held request in batch |
| `turn-terminal-live` | `done` arrives while the terminal is live |
| `session-end` | The client's report is cleared at exit. Core itself clears status when the terminal exits, so a pass shows what Core reports, not that the client sent a clear |
| `interrupt` | A new report settles that is neither `working` nor the report after a completed turn. Attended, if that turn never reported `done`, it is `unavailable` |
| `background`, `child` | `working`, or a working child record, while the work is proven alive |
| `failure` | `error` after the model refuses the request |
| `choice` | `blocked`, or a blocked child record, while the question is shown |
| `resume` | `working` or `done`, in a report made after the answer |
| `ci-repair` | `working` then `done`, for the command line a repair worker runs |

### Result rows

Observed 2026-12-26 (local sandbox run, host rows) and 2026-12-27 (container rows, `watch-integration` in [CI run 52028215399](https://github.com/matteobortolazzo/cenci/actions/runs/52028215399/job/160868185450), whose host rows match). The Claude and Codex `ci-repair` rows, host and container, are the exception: they come from the two 2026-12-27 runs linked under [Batch verdict](#batch-verdict). CI fails if a pinned client does not start, send a model request or exit as expected, but never compares the printed rows with this document, so a changed result stays green. Sandboxes install the latest clients, which these pinned runs do not cover.

| Client | Mode | Placement | Check | Versions | Result |
|---|---|---|---|---|---|
| Claude Code | attended | host | session-start | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | active | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | session-end | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | interrupt | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | background | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | child | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | failure | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | choice | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | host | resume | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | batch | host | session-start | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | active | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | session-end | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | interrupt | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | background | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | child | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | failure | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | host | ci-repair | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Codex | attended | host | session-start | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | active | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | idle-without-completion | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | session-end | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | interrupt | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | background | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | host | child | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | host | failure | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | host | choice[^codex-choice] | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | host | resume[^codex-choice] | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | batch | host | session-start | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | active | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | idle-without-completion | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | session-end | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | interrupt | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | background | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | child | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | failure | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | ci-repair | Codex 0.180.0, Core 0.1.23 | observed pass |
| Claude Code | attended | container | session-start | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | active | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | session-end | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | interrupt | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | background | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | child | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | failure | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | choice | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | attended | container | resume | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Claude Code | batch | container | session-start | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | active | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | session-end | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | interrupt | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | background | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | child | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | failure | Claude Code 2.1.358, Core 0.1.23 | observed fail |
| Claude Code | batch | container | ci-repair | Claude Code 2.1.358, Core 0.1.23 | observed pass |
| Codex | attended | container | session-start | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | active | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | idle-without-completion | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | session-end | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | interrupt | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | background | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | container | child | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | container | failure | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | attended | container | choice[^codex-choice] | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | attended | container | resume[^codex-choice] | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | batch | container | session-start | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | active | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | idle-without-completion | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | session-end | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | interrupt | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | background | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | child | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | failure | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | container | ci-repair | Codex 0.180.0, Core 0.1.23 | observed pass |

[^codex-choice]: The run enables `default_mode_request_user_input`, which
    Codex labels as under development. With `gpt-6.1-terra`, Codex 0.180.0
    offers only `request_user_input_async`, which does not hold the turn. Any new turn passes `resume`, because the answer is a newly typed message.

### Hook cost on the host

`TestNativeHookCostHost` runs one text turn with the Watch plugin off and on (stub
bootstrap). The 9 subprocesses are 4 wrappers, 4 `cenci notify` and 1 bootstrap.
Latency, model's last byte to `done` in Core (off) or daemon (on), is one sample: these are one local run's figures (2026-12-26), and CI's differ.

| Client | Mode | Status hooks | Hook invocations | Subprocesses | Latency to done |
|---|---|---|---|---|---|
| Claude Code | attended | off | 0 | 0 | 10ms |
| Claude Code | attended | on | 4 | 9 | 14ms |
| Claude Code | batch | off | 0 | 0 | none: never done |
| Claude Code | batch | on | 4 | 9 | 10ms |
| Codex | attended | off | 0 | 0 | 7ms |
| Codex | attended | on | 4 | 9 | 11ms |
| Codex | batch | off | 0 | 0 | none: never done |
| Codex | batch | on | 4 | 9 | 10ms |

### Run the native tests

The tests need Linux and absolute paths to native executables:
`CENCI_TEST_HERDR_CORE`, `CENCI_TEST_CLAUDE` and `CENCI_TEST_CODEX` (in its
package's `vendor/` layout). The container test needs Docker with a local
`ubuntu:24.04` image. The host tests run both clients as your user with
permission checks off, so use the versions and checksums that
[Watch CI](../../.github/workflows/watch-ci.yml) pins. From `watch/`, run
`go test -tags cenci_testhooks . -run '^TestNative' -v -count=1 -timeout 20m`.

## Notification payload capture

[`claude-notification.json`](../testdata/claude-notification.json) is a real
`Notification` hook payload from Claude Code 2.1.358 (the
`claude-code-linux-x64` npm archive, matching the SHA-512 that
[Watch CI](../../.github/workflows/watch-ci.yml) pins) on Linux x86-64
([#2127](https://github.com/matteobortolazzo/cenci/issues/2127)).

A temporary test, not committed, ran the client interactively in a
pseudo-terminal with an isolated home and XDG directories, a scripted loopback
model and a dummy API key, with `--model sonnet --permission-mode default`.
Temporary `Notification` and `PermissionRequest` command hooks saved their
stdin to files. The model asked for a background Bash command, `touch probe`,
and the permission dialog was left unanswered.

The fixture keeps all seven keys in the order the client sent them, reformatted
from one line to several. `session_id`, `transcript_path`, `cwd`, `prompt_id`
and `message` hold placeholders. `hook_event_name` and `notification_type` are
unchanged. No other kind was captured.

A second run, where the model called `AskUserQuestion`, sent a
`PermissionRequest` hook with `tool_name` `AskUserQuestion` and also a
`Notification` of kind `permission_prompt`. For an input tool's
`PermissionRequest` the daemon records `input-tool:<name>`, the same source as
that tool's `PreToolUse`, so the question is protected in either hook order. The
order of that hook relative to `PreToolUse` was not observed.

## Earlier versions

Claude Code 2.1.346 and Codex 0.177.3 were probed by a different method, so do
not compare these results check by check with the rows above.

The probes used Herdr Core 0.1.23 for Linux x86-64, verified against the
[Watch CI archive checksum](../../.github/workflows/watch-ci.yml). Each
native client ran in an isolated home and Git worktree with Flow loaded
and no Watch plugin or routine `cenci notify` forwarding. A scripted
loopback server supplied the model response. The probes subscribed to
`herdr-core events --json` and sampled `herdr-core --json get` at launch,
during a model request when one arrived, and after the batch process
exited or before stopping the attended terminal.

| Client | Mode | Core observations |
|---|---|---|
| Claude Code 2.1.346 | Batch (`-p`) | The model received a request. The terminal went from `live` to `finished` with exit code 0. All samples had `status: null`, `reported: false`, `turn: 0`. |
| Codex 0.177.3 | Batch (`exec`) | The model received a request. The same terminal transition and exit code 0 occurred. All samples had `status: null`, `reported: false`, `turn: 0`. |
| Claude Code 2.1.346 | Attended | The model received a request. The terminal stayed `live` with `status: null`, `reported: false`, `turn: 0`. Sending Escape during a delayed response also yielded no confirmed interruption report. |
| Codex 0.177.3 | Attended | One attempt showed `live`, `status.state: idle`, `reported: true`, `turn: 1`. No model request was confirmed. Other attempts did not reproduce that report. The result is inconclusive. |

## Simulated locally

- [Setup tests](../internal/statushooks/setup_test.go) ran the sandbox
  migration, provisioning and refresh helpers with stand-ins for the two
  marketplace CLIs. Fresh setup, upgrade and repeat setup exercised current
  and simulated retirement manifests. Installed Flow guards still denied
  writes to an environment file and the main worktree.
- [Manifest tests](../internal/statushooks/manifest_test.go) exercised
  custom hook preservation, duplicate registrations and restoration of
  missing handlers. Deduplicating registrations does not establish that
  live events from mixed client versions can be reconciled.
- The [six-event replay](status-hook-cutover.md#simulated-hook-workload)
  measured real wrappers with stubbed bootstrap and notification targets.
  Across 21 runs, Codex resolver calls fell from 18 to 6 per replay and
  median summed command time fell from 25.308 to 16.834 ms. Both clients
  still invoked six hook commands. Only simulated retirement reduced this
  to one bootstrap command. These timings exclude end-to-end status delivery.
- The [owned-run test](../herdr_observation_test.go) (`TestHerdrCoreOwnedRuns`,
  [#1910](https://github.com/matteobortolazzo/cenci/issues/1910)) ran tracked
  `cenci run` launches with no status hooks on a real Herdr Core 0.1.23,
  including [degraded cases](herdr-observation.md#degraded-cases-and-recovery)
  and one run that also received `cenci notify` events. The agents, hook client
  and container runtime were fakes, so this is no native Claude Code or Codex
  coverage for [#1757](https://github.com/matteobortolazzo/cenci/issues/1757).
- Record a client and mode as `simulated` only when a test in the repo drives
  that exact client and mode through the path being claimed. A client or mode
  no test exercised is `unavailable`, never `simulated` (a review found a
  `simulated` row for a client that no test ran).

### Mixed-version result per client

A mixed version is a run that gets hook events while Watch also reads Core
([#2099](https://github.com/matteobortolazzo/cenci/issues/2099),
[the rule](herdr-observation.md#order-of-hook-and-core-evidence)). These results
come from fake agents and reports in the
[daemon tests](../internal/daemon/herdrowned_test.go) and the `mixed clients`
step of the [owned-run test](../herdr_observation_test.go), not from native
clients. Native mixed-version verification is still pending.

A batch run reports to Core only through the formatter's adapter
([Claude](status-hook-cutover.md#claude-batch-adapter),
[Codex](status-hook-cutover.md#codex-batch-adapter)), which `cenci run` puts
around its built-in `ci-repair` and `babysit-review` workers and, for Claude,
`merge-repair`. No row below covers a Codex batch run with the adapter.

| Client | Mode | Status from | Result | Evidence |
|---|---|---|---|---|
| Claude Code | attended | hooks and Core | One row with one status. A question whose follow-up was lost clears on newer Core work, a later question still waits, and an interruption reads `interrupted` | simulated |
| Claude Code | batch, with the adapter | hooks and Core | One row with one status: `working` until the result, then `turn complete` for Core's `done` or `failed` for its `error` | simulated |
| Claude Code | batch, without it | hooks alone | The hook's status. Core gets no client report ([batch verdict](#batch-verdict)) | simulated |
| Codex | attended | hooks and Core | As Claude Code attended. For `choice`, the question is known only from the hook, and Core's `done` does not clear it | simulated |
| Codex | batch, without the adapter | hooks alone | The hook's status. Core gets no client report | simulated |

Two Codex gaps remain. In `background` and `child`, Core's `done` can still read
`turn complete` while work runs, unless a hook reports background tasks or a
helper record says `working`. In `choice`, the daemon reads a question from a
`request_user_input` or `PermissionRequest` hook, not from
`request_user_input_async`, the only tool the native run offered. Whether any
hook shows that wait natively is unverified.

## Unavailable or still unverified

The built sandbox image and real accounts are still unobserved. No physical phone was available for [#1524](https://github.com/matteobortolazzo/cenci/issues/1524).
That acceptance run must show normal status without routine Watch forwarding.

[#1756](https://github.com/matteobortolazzo/cenci/issues/1756) shipped the
[launch binding](herdr-observation.md), which the daemon now uses to publish
[owned runs](herdr-observation.md#owned-runs-in-the-daemon). The native runs
above start clients directly in Core terminals, so they do not exercise that
path. The [#1683](https://github.com/matteobortolazzo/cenci/issues/1683)
status feed and its unknown and degraded states have only the simulated
evidence above. Keep Watch coverage for unverified versions and sessions
outside Core. Require trusted launch identity and live mixed-version
deduplication before approving a replacement.
