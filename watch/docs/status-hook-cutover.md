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

The registration report,
`cenci daemon hook-health --registrations <client>`, prints `watch` for the
current publisher, `pilot` for a [pilot bundle](#pilot-without-status-hooks),
`core` for an approved release, `drift` for a bundle that needs
reconciliation and `unknown` otherwise.

Mixed registrations and already delivered events are different problems.
Current hook messages have no trusted cross-provider event ID. Deduplicating
by session, event name or second-resolution timestamp could drop separate
tool calls, so events are never merged. Instead, an owned run shows one status by
[ordering hook status against Core's change times](herdr-observation.md#order-of-hook-and-core-evidence).
That rule shipped on **simulated** evidence
([results](status-hook-evidence.md#mixed-version-result-per-client)). **Native
mixed-version verification is still pending.** No additional event stream runs
beside Watch here.

## Pilot without status hooks

A pilot runs a client without Watch status hooks before that client is
approved. It approves nothing and changes no released manifest. The
bootstrap stays, and so do Claude's `PostModelSwitch` record and
`register.js` module. The Flow guards belong to the `cenci` plugin and stay.
Watch shows no status for a client on a pilot bundle.

A pilot needs the release that added pilot mode, or a later one. An older
`cenci` binary reports `drift` for a pilot bundle. It also holds Claude
readiness, so `cenci autonomy status` reports
`hook settings or workspace trust unverified`. Run `cenci update` before you
start.

### Generate the pilot manifest

Use a separate clone, never an installed bundle or your working checkout.
Replace `<tag>` with a `watch/v*` release tag that contains pilot mode.

```sh
git clone https://github.com/matteobortolazzo/cenci "$HOME/cenci-pilot"
git -C "$HOME/cenci-pilot" checkout <tag>
```

From `$HOME/cenci-pilot/watch`, run the line for each client you pilot.

```sh
go run ./internal/statushooks/cmd --pilot claude < plugin/hooks/hooks.json > "$HOME/pilot-hooks.json" && cp "$HOME/pilot-hooks.json" plugin/hooks/hooks.json
go run ./internal/statushooks/cmd --pilot codex < plugin/codex/hooks.json > "$HOME/pilot-hooks.json" && cp "$HOME/pilot-hooks.json" plugin/codex/hooks.json
```

Never redirect onto the input file. The shell empties it before the tool
reads it. A failed run prints no manifest and skips the copy.

### Host: turn status hooks off

In Claude Code, removing the `cenci` marketplace uninstalls every plugin from
it and deletes their saved options, such as `nativeMeasurements`. Note your
options first and set them again after each switch.

Before you switch either client, stop its running sessions and run
`cenci dispatch loop off`. From `marketplace remove` until the `cenci`
reinstall succeeds, the Flow guards are not installed.

Keep dispatch stopped for the whole host pilot, of either client, or use only
sandbox launches whose sandbox keeps `cenci-watch`. A tmux worker launched on
the host (`sandbox: false`) has no recorded launch ID, so the reconciler judges
it only by the windows of the daemon's hook-tracked sessions. A piloted client
sends no hooks, so the reconciler can treat its running worker as dead and
release the ticket.

**Claude Code.** Register the clone and reinstall all three plugins.
Reinstalling `cenci` brings the Flow guards back.

```sh
claude plugin marketplace remove cenci
claude plugin marketplace add "$HOME/cenci-pilot"
claude plugin install cenci@cenci --scope user
claude plugin install cenci-watch@cenci --scope user
claude plugin install cenci-sandbox@cenci --scope user
```

Restart Claude Code and run `"$HOME/cenci-pilot/cenci" doctor`. Only the line
`Claude Watch registrations are a pilot bundle without status hooks` confirms
the switch.

Plain `cenci doctor` may not work during a host pilot, because the installed
`cenci-installer` links into the marketplace checkout that
`marketplace remove` deletes. It works again after the restore. Do not follow
its advice to re-run the installer, which would end the pilot.

That line covers only the Watch plugin. To confirm the Flow guards are back,
check that `claude plugin list` shows `cenci@cenci` enabled. In a repository
whose Claude workers launch on the host, `cenci autonomy status` must also
print `hooks: configured`, or `planning hooks:` and `implementation hooks:`
lines when the stages have separate agents. With sandbox launches those lines
describe the sandbox, not the host.

Keep the clone in place and do not change it during the pilot. Claude Code
reports the plugin as read from the clone (`readFromFolder`), while the doctor
command and `cenci autonomy status` read the copy in the plugin cache.
After any change to the clone, repeat the commands above so both agree.

**Codex (not yet verified).** These steps have not been run with the `codex`
CLI. Close running Codex sessions first.

```sh
codex plugin marketplace remove cenci
codex plugin marketplace add "$HOME/cenci-pilot"
codex plugin add cenci@cenci
codex plugin add cenci-watch@cenci
codex plugin add cenci-sandbox@cenci
```

Start a new session and trust the changed hooks in `/hooks`, the Flow guards
included. Then run `"$HOME/cenci-pilot/cenci" doctor`. Only the line
`Codex Watch registrations are a pilot bundle without status hooks` confirms
the switch. As with Claude Code, plain `cenci doctor` may not work until the
restore, and re-running the installer would end the pilot.

How Codex stores a plugin from a local marketplace, including the name of its
cache folder, is unverified. The doctor command inspects only a cache folder
named by an `x.y.z` version. With any other name it reports `unknown`, never a
false pass. In that case check the installed manifest offline. Replace
`<folder>` with the `cenci-watch` folder that Codex created under
`${CODEX_HOME:-$HOME/.codex}/plugins/cache/cenci/`, and expect
`registrations: pilot`.

```sh
cenci daemon hook-health --registrations codex < "<folder>/codex/hooks.json"
```

Record the cache folder and the doctor output in
[#2102](https://github.com/matteobortolazzo/cenci/issues/2102), so these steps
can be corrected.

Do not run `cenci update` during a pilot. It points Codex back at the release.
It keeps Claude on the clone only while Claude's settings declare that
marketplace under `extraKnownMarketplaces`.

### Host: turn status hooks back on

Stop sessions and the dispatch loop as above, then run the block for each
client you switched.

```sh
claude plugin marketplace remove cenci
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci@cenci --scope user
claude plugin install cenci-watch@cenci --scope user
claude plugin install cenci-sandbox@cenci --scope user
```

```sh
codex plugin marketplace remove cenci
codex plugin marketplace add matteobortolazzo/cenci
codex plugin add cenci@cenci
codex plugin add cenci-watch@cenci
codex plugin add cenci-sandbox@cenci
```

Then run `cenci update`, which returns both clients to the release, and
restart them. In Codex, trust the changed hooks in `/hooks` again.
`cenci doctor` should report that each client's Watch registrations match the
hook publisher. Confirm the Claude Flow guards as after the first switch. Once
both checks pass, run `cenci dispatch loop on` if the loop was on before.

To confirm delivery, send one prompt and run `cenci daemon hook-health`. Its
`last-ok` line should name that client, with a time after the restore. The
record holds one client and is rewritten at most once every 10 minutes. If it
names another client or an older time, wait 10 minutes, send another prompt
and check again.

### Sandbox

A host pilot does not change a sandbox, which installs its plugins from
GitHub into its own home volume. A sandbox pilot leaves `cenci-watch` out
with [`sandbox.plugins`](../../sandbox/README.md#plugin-selection-sandboxplugins).

To turn status hooks off, set this in the repository's `.cenci/config.json`
and do not commit it. Then run `cenci sandbox stop <name>` and relaunch.

```json
{ "sandbox": { "plugins": ["cenci"] } }
```

The key covers both clients in the repository, so recreate only the container
you are testing. To turn status hooks back on, remove the key or restore its
earlier value, then stop and relaunch.

A sandbox pilot has three limits.

* An existing Codex sandbox keeps its installed `cenci-watch` plugin active,
  so it needs its home volume
  [reset](../../sandbox/README.md#reset-an-instance). That also clears its
  sign-in and caches.
* Leaving Watch out also drops the model-switch record.
* `cenci autonomy status` then reports `watch plugin unavailable` for Claude.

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
