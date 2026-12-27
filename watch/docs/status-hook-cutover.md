# Watch status publishers

**Both clients still use Watch for routine status.** Starting a terminal in
Herdr Core does not establish an agent's identity, activity or exit. The
[native verification record](status-hook-evidence.md) tracks what has been
observed and what is unavailable. Neither client has enough verified coverage
to retire its publisher. There is no status-source preference.

With no Watch hooks, on a host and in a container, attended Claude Code 2.1.358
passed every check, attended Codex 0.180.0 failed background, child and choice,
and batch runs of both reported nothing to Core 0.1.23.

## What is registered

Claude Code discovers [hooks/hooks.json](../plugin/hooks/hooks.json).
The [Codex plugin manifest](../plugin/.codex-plugin/plugin.json) selects
[codex/hooks.json](../plugin/codex/hooks.json). Each contains one command per
event. A normal command runs that client's `notify.sh`, which resolves the
binary and execs `cenci notify -agent claude` or `cenci notify -agent codex`.
The Codex `Stop` command also returns an empty JSON object. These are Watch
registrations only.

| Watch event | Clients | Current use and owner after verified cutover |
|---|---|---|
| `SessionStart` | Both | Mark startup, resume or clear. Core takes over the status report. The detached bootstrap stays independent. |
| `UserPromptSubmit` | Both | Start work. Core needs to identify the active turn. Codex currently sends a compact task label. |
| `PreToolUse`, `PostToolUse` | Both | Detect activity, a choice and resumption. Retire both subscriptions when Core can distinguish these states, including late completions and child work. |
| `PermissionRequest` | Both | Show a pending approval. Verify Core preserves the wait until the main agent resumes. |
| `Notification` | Claude | Handle attention dialogs and explicit agent completion. Verify the origin and ignore unrelated notifications. |
| `PermissionDenied` | Claude | The agent can continue after a denied tool call. Verify Core resumes activity. |
| `PostToolUseFailure`, `StopFailure` | Claude | Distinguish retryable tool failure, interruption and turn failure in Core. |
| `Interrupt` | Codex | Observe an interrupted turn in Core. Older Codex releases can omit this event. |
| `Stop` | Both | Verify turn completion in a live terminal. Active background work and children require separate observation. |
| `SessionEnd` | Both | Use verified session identity for teardown. A Claude clear or resume can hand off the same terminal. A child exit cannot close the parent. |
| `PostModelSwitch` | Claude | Keep the independent, local [model-switch record](../README.md#model-switches-cenci-daemon-model-switches) for the workflow summary. It confers no authority over status or exit. |

For a demonstrated gap, first check the client's own report and any existing
workflow receipt. For example, the tmux frontend can read a Codex action
title when the client omits the input-tool event. A paneless session has no
such title. A workflow result can prove that step finished, but a live launch
still needs a trusted identity and an exit check. Terminal idleness never
proves that a turn finished. The approved fallback adapters are for
[Claude batch runs](#claude-batch-adapter) and [Codex batch runs](#codex-batch-adapter).

## Claude batch adapter

**Gap.** A Claude batch run reports nothing to Core. `TestNativeStatusHost`
and `TestNativeStatusContainer` in the [native test](../native_status_test.go)
showed it on the host and in a container, recorded as the
[batch verdict](status-hook-evidence.md#batch-verdict).

**Adapter.** [`cenci format-stream`](../README.md#readable-progress-and-self-closing-windows-cenci-format-stream),
which already reads Claude's result stream on the host for both placements,
writes Core's OSC 7501 report to its own terminal: `working` once the agent
starts, `done` at a success result, and `error` at an error result or when the
run ends without a result or cannot start. A report carries only the state and
the client name `claude-code`. It reports only when its stdout is a Core
terminal, so a tmux window or a pipe gets nothing.

It covers only the commands `cenci run` wraps in the formatter: the built-in
Claude `ci-repair`, `babysit-review` and `merge-repair` workers. A `claude -p`
run started any other way still reports nothing. It does not replace Watch
coverage, so keep both publishers enabled.

## Codex batch adapter

**Gap.** A `codex exec` run reports nothing to Core. `TestNativeStatusHost` and
`TestNativeStatusContainer` in the [native test](../native_status_test.go)
showed it on the host and in a container, recorded as the
[batch verdict](status-hook-evidence.md#batch-verdict).

**Adapter.** The same [`cenci format-stream`](../README.md#readable-progress-and-self-closing-windows-cenci-format-stream),
run with `--agent codex`, reads the `codex exec --json` events and writes the
same report with the client name `codex`: `working` once the agent starts,
`done` at `turn.completed`, and `error` at `turn.failed`, or when the run ends
with neither or cannot start. A top-level `error` event is only progress,
because Codex also prints one for each reconnect attempt.

It covers only the commands `cenci run` wraps in the formatter: the built-in
Codex `ci-repair` and `babysit-review` workers. Codex has no `merge-repair`
template. A `codex exec` run started any other way still reports nothing, and
`babysit-attention` stays interactive. It does not replace Watch coverage, so
keep both publishers enabled.

## Integrations that stay separate

* **Bootstrap.** Both clients start a detached `bootstrap.sh` for
  `startup|resume|clear`. It provisions the versioned binary, maintains its
  command-line link and starts the daemon on the host. A sandbox relies on the
  host daemon. Claude stores the binary under the plugin root and Codex uses
  [external runtime storage](../plugin/codex/README.md#binary-and-daemon-self-bootstrapping).
  Setup also invokes bootstrap when the active binary is missing. The
  candidate manifest retains this command without chaining a notification.
* **Optional displays.** Claude's [register.js](../plugin/hooks/register.js)
  supplies the read-only `/cenci-status` command and optional
  [native measurements](claude-native-measurements.md). Both options default
  off. Measurements are display-only and never report lifecycle transitions.
  The Claude status line and Codex `[tui] status_line` show local information.
  Neither publishes status to Watch.
* **Setup.** [The host installer](../../install.sh) and the
  [sandbox provisioning helpers](../../sandbox/lib/migrate-settings.sh)
  install or refresh the selected marketplace plugins. The sandbox merges
  Claude's `enabledPlugins` and seeds [Codex UI settings](../../sandbox/lib/codex-config.sh).
  Keep the plugin selection and personal settings intact. Do not copy
  marketplace hooks into a settings file or modify an installed bundle.
  Codex can require review when any plugin content changes.
* **Diagnostics.** `cenci doctor` checks registration separately from
  [hook delivery](../README.md#hook-health-cenci-daemon-hook-health).
  The latter records wrapper, bootstrap, parsing and delivery failures, plus
  the last successful delivery. A success for one client cannot establish
  another client's health or prove Core coverage. `cenci diagnose` can surface
  the sandbox's failed event delivery. A missing provider report must stay
  visible as unknown or degraded.
* **Flow and receipts.** The [Claude](../../flow/hooks/hooks.json) and
  [Codex](../../flow/codex/hooks.json) Flow manifests own their own
  `PreToolUse` commands, including `check-sensitive-files.sh` and
  `guard-main-worktree.sh`. Keep both guard paths, the
  [Codex canary](../../flow/codex/guard-canary.sh), lifecycle guidance and
  workflow receipts. Launcher records, CI repair results and supervisor
  outcomes remain independent of Watch status.

## Preparing the marketplace release

One static manifest serves every mode of a given client. The
[release policy](../internal/statushooks/coverage.go) requires reviewed
targets with exact client and Core versions. Each pair must pass attended
and batch checks on the host and in the sandbox. Watch keeps publishing if
any required observation is missing, failed, simulated, unavailable or
linked to the wrong issue. Approving one client leaves the other unchanged.

The release review must verify the underlying evidence. The offline tool
checks the recorded result and issue reference, and never fetches a report
or trusts metadata supplied by the session. A link alone proves nothing.

| Evidence | Required demonstration |
|---|---|
| [#1678](https://github.com/matteobortolazzo/cenci/issues/1678) | Trusted launch identity |
| [#1756](https://github.com/matteobortolazzo/cenci/issues/1756) | Native start, activity, interruption, background and child work, failure, completed turn, idle without completion and end. Include choice and resume for attended runs and CI repair for batch. |
| [#1683](https://github.com/matteobortolazzo/cenci/issues/1683) | A working status feed and explicit degraded or unknown behavior when a report goes missing |
| [#1757](https://github.com/matteobortolazzo/cenci/issues/1757) | Deduplication with mixed versions, plus status preservation outside Core and for unrecognized versions |
| [#1524](https://github.com/matteobortolazzo/cenci/issues/1524) | A physical phone shows normal status without routine `cenci notify` forwarding |

From `watch/`, these development commands print the expected marketplace
manifests. Compare their output to the checked-in files before packaging.
Do not redirect output to the input file.

```sh
go run ./internal/statushooks/cmd claude < plugin/hooks/hooks.json
go run ./internal/statushooks/cmd codex < plugin/codex/hooks.json
go test -count=1 ./internal/statushooks/...
```

The generator recognizes the Watch bootstrap and exact managed command,
event, timeout and matcher. It reconciles duplicate old and new registrations
before the client starts any process. It leaves custom siblings and unknown
metadata intact, preserves the independent Claude module, and restores the
legacy publisher if the release loses coverage. An unchanged manifest passes
through byte-for-byte. The release tests compare both real bundles.

If a custom handler uses the Watch command with a different timeout,
matcher or other metadata, generation stops without writing a replacement.
This avoids deleting a customization or adding another publisher. The
registration report returns `unknown` for that conflict or a malformed
command or module. Check the original manifest before retrying.

Mixed registrations and already delivered events are different problems.
Current hook messages have no trusted cross-provider event ID. Deduplicating
by session, event name or second-resolution timestamp could drop separate
tool calls, so events are never merged. Instead, an owned run shows one status by
[ordering hook status against Core's change times](herdr-observation.md#order-of-hook-and-core-evidence).
That rule shipped on **simulated** evidence
([results](status-hook-evidence.md#mixed-version-result-per-client)). **Native
mixed-version verification is still pending.** No additional event stream runs
beside Watch here.

## Simulated hook workload

On Linux, `TestMarketplaceHookWorkload` replays six events in order,
`SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `Stop` and
`SessionEnd`. This is a shell simulation with real notification wrappers,
logging stand-ins for bootstrap and the cenci binary, and instrumented
external resolver commands. Each row gives counts per replay and the median
summed command time over 21 runs. A wrapper execs the binary in the same
process. Do not add the two columns as separate process launches.

| Client and manifest | Hook commands | Wrapper processes | Notify execs | Bootstrap processes | Resolver calls | Median |
|---|---:|---:|---:|---:|---:|---:|
| Claude before | 6 | 6 | 6 | 1 | 0 | 8.850 ms |
| Claude current | 6 | 6 | 6 | 1 | 0 | 7.520 ms |
| Claude simulated retirement | 1 | 0 | 0 | 1 | 0 | 1.021 ms |
| Codex before | 6 | 6 | 6 | 1 | 18 | 25.308 ms |
| Codex current | 6 | 6 | 6 | 1 | 6 | 16.834 ms |
| Codex simulated retirement | 1 | 0 | 0 | 1 | 0 | 1.020 ms |

Codex now reads the first matching version with one `sed` process and
resolves the script directory in the shell. The Claude notification path
is unchanged, so treat its timing difference as run-to-run variation.
These numbers exclude client work, provisioning, daemon IPC, Core latency
and shell-internal forks. The simulation establishes no mobile parity.

```sh
go test -count=21 -v -run '^TestMarketplaceHookWorkload$' ./internal/statushooks
```
