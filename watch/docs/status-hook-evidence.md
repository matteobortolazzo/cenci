# Watch status verification

**Keep both Watch publishers enabled.** Neither Claude Code nor Codex has
verified coverage across the [required modes](status-hook-cutover.md#preparing-the-marketplace-release).
Terminal liveness, a zero exit code and an idle report cannot establish
that an agent completed a turn.

## Native runs on Herdr Core

[The native test](../native_status_test.go)
([#2098](https://github.com/matteobortolazzo/cenci/issues/2098)) runs Claude
Code 2.1.358 and Codex 0.180.0 on Herdr Core 0.1.23, Linux x86-64, with no
Watch status hooks. A [scripted loopback model](../native_model_server_test.go)
replaces the vendor account, and such a run counts as observed. Both placements
use the model that `cenci open` passes: `sonnet` (requests name
`claude-sonnet-5-6`) and `gpt-6.1-terra`.

Attended is the interactive client; batch is `claude -p` or `codex exec`.
Reports come from `herdr-core events --json`, without the sandbox launcher's own
startup `idle`. A launch with no model request fails the test, so "no client
report" means a client that ran and stayed silent. Attended Codex runs with
`--no-daemon` on the host. Container runs use the `cenci open` attach command in
a bare `ubuntu:24.04` container with the client packages mounted, not in the
built sandbox image.

### Batch verdict

A batch gap is judged on `active`, `failure` and `turn-terminal-live`. Host
batch runs reported nothing for either client, `ci-repair` included.

| Client | Host | Container | Verdict |
|---|---|---|---|
| Claude Code | All three observed fail | Pending | **batch gap confirmed** on the host |
| Codex | All three observed fail | Pending | **batch gap confirmed** on the host |

### Failed checks in attended runs

On the host, Claude Code passed every attended check. Codex failed three:

- `background` and `child`: it reported `done` while the work was still alive.
- `choice`: it stayed `working` while showing the question, never reported
  `blocked`, then reported `done`. The typed answer started a reported turn, so
  `resume` passed.

Both clients passed `interrupt` when attended (`idle` after Escape, `done` after
a completed turn) and failed it in batch (no report after either).

### Check rules

A check with no client report is always a fail. A failed check is a result and
does not fail the test.

| Check | Passes when |
|---|---|
| `session-start` | A client report arrives before any turn completes |
| `active` | The report is `working` while the model response is held open |
| `idle-without-completion` | A report exists and is not `done`: at the idle prompt when attended, during the held request in batch |
| `turn-terminal-live` | `done` arrives while the terminal is live |
| `session-end` | The client's report is cleared at exit |
| `interrupt` | A new report settles that is neither `working` nor the report after a completed turn |
| `background`, `child` | `working`, or a working child record, while the work is proven alive |
| `failure` | `error` after the model refuses the request |
| `choice` | `blocked`, or a blocked child record, while the question is shown |
| `resume` | `working` or `done` after the answer |
| `ci-repair` | `working` then `done`, for the command line a repair worker runs |

### Result rows

Docker was not available where the host rows were taken, so the container rows
are `unavailable`. Replace them with the rows `TestNativeStatusContainer` prints
in the pull request's `watch-integration` job log, then update the batch verdict.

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
| Claude Code | batch | host | ci-repair | Claude Code 2.1.358, Core 0.1.23 | observed fail |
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
| Codex | attended | host | resume | Codex 0.180.0, Core 0.1.23 | observed pass |
| Codex | batch | host | session-start | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | active | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | idle-without-completion | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | session-end | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | interrupt | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | background | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | child | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | failure | Codex 0.180.0, Core 0.1.23 | observed fail |
| Codex | batch | host | ci-repair | Codex 0.180.0, Core 0.1.23 | observed fail |
| Claude Code | attended | container | session-start | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | active | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | session-end | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | interrupt | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | background | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | child | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | failure | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | choice | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | attended | container | resume | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | session-start | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | active | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | idle-without-completion | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | turn-terminal-live | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | session-end | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | interrupt | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | background | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | child | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | failure | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Claude Code | batch | container | ci-repair | Claude Code 2.1.358, Core 0.1.23 | unavailable |
| Codex | attended | container | session-start | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | active | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | idle-without-completion | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | session-end | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | interrupt | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | background | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | child | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | failure | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | choice | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | attended | container | resume | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | session-start | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | active | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | idle-without-completion | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | turn-terminal-live | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | session-end | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | interrupt | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | background | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | child | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | failure | Codex 0.180.0, Core 0.1.23 | unavailable |
| Codex | batch | container | ci-repair | Codex 0.180.0, Core 0.1.23 | unavailable |

[^codex-choice]: The run enables `default_mode_request_user_input`, which
    Codex labels as under development. With `gpt-6.1-terra`, Codex 0.180.0
    offers only `request_user_input_async`, which does not hold the turn.

### Hook cost on the host

`TestNativeHookCostHost` runs one text turn with the Watch plugin off and on,
with a stub bootstrap. The 9 subprocesses are 4 wrappers, 4 `cenci notify`
calls and 1 bootstrap. Latency, from the model's last byte to `done` in Core
(off) or the daemon (on), is a single unasserted sample.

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

The tests need Linux and absolute paths to native executables, not script
wrappers: `CENCI_TEST_HERDR_CORE` (Core 0.1.23), `CENCI_TEST_CLAUDE` (from
`@anthropic-ai/claude-code-linux-x64`) and `CENCI_TEST_CODEX` (left in its
package's `vendor/` layout so it finds its resources). They skip when neither
client is set and fail on a partial set. The container test needs Docker with a
local `ubuntu:24.04` image (never pulled) and uses the host network.
[Watch CI](../../.github/workflows/watch-ci.yml) pins the versions and
checksums. From `watch/`, run
`go test -tags cenci_testhooks . -run '^TestNative' -v -count=1 -timeout 20m`.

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

## Unavailable or still unverified

Docker was unavailable for native sandbox runs of either client in either
mode. No physical phone was available for [#1524](https://github.com/matteobortolazzo/cenci/issues/1524).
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
