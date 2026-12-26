# Watch status verification

**Keep both Watch publishers enabled.** Neither Claude Code nor Codex has
verified coverage across the [required modes](status-hook-cutover.md#preparing-the-marketplace-release).
Terminal liveness, a zero exit code and an idle report cannot establish
that an agent completed a turn.

## Observed on a Linux host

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
[owned runs](herdr-observation.md#owned-runs-in-the-daemon). The native matrix
is still unverified, including choice and resume, interruptions, background
and child activity, failure, CI repair and a completed turn in a live
terminal. The [#1683](https://github.com/matteobortolazzo/cenci/issues/1683)
status feed and its unknown and degraded states have only the simulated
evidence above. Keep Watch coverage for unverified versions and sessions
outside Core. Require trusted launch identity and live mixed-version
deduplication before approving a replacement.
