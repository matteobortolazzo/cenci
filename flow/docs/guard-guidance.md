# Guard guidance in Claude Code and Codex

The first line of a denial describes the constraint and a supported next
step. A literal search that looks like shell syntax can often be simplified.
For source changes, use Edit in Claude Code or `apply_patch` in Codex at a
verified absolute feature-worktree path. Leave sensitive files untouched.
Moving a blocked script to disk or retrying it through another shell editor
doesn't establish what the interpreter will write.

The [recognized read-only forms](adapter-contract.md#literal-searches-in-both-bash-write-guards)
include `rg -n 'tee' README.md | head -n 10` and quoted Python heredocs
that verify text with assertions such as `assert s.count('v1') >= 2`.
The guard checks the entire request, including later commands in a batch.

Never strip Herdr sender identity manually. The installed [coordinator
route](../skills/orchestrate/references/coordinate.md#recovery-and-release)
records attribution before using literal framing solely for validated Codex
workflow control and `/exit`. Core's sender wrapper would turn those into
prose. Claude workflows use an audited launch argument, and ordinary answers
keep Core attribution. These rules never permit a human approval by proxy.

The opt-in smoke `CENCI_TEST_CLAUDE_CLIENT=1 bash flow/tests/orchestrate-herdr.test.sh`
passed with Claude Code 2.1.358. The real client in print mode expanded the
checkout's implementation skill from the launch argument, ran pickup and
returned the long constraints to a scripted loopback model. The test uses
a private home, dummy key, simulated Core and sandbox, and no GitHub writes.
It does not establish interactive paste behavior or a length cutoff.

## One source, refreshed in place

[The policy helper](../hooks/scripts/guard-guidance.sh) runs once per matching
event in each plugin. Both [Claude Code](https://code.claude.com/docs/en/hooks#sessionstart)
and [Codex](https://developers.openai.com/codex/hooks/) deliver the event's
`hookSpecificOutput.additionalContext` to the agent.

| Event | Context |
|---|---|
| `SessionStart`, including startup, resume, clear and compact | Recompute in the current checkout. The existing pre-compaction hook preserves references separately. |
| `SubagentStart` | Recompute for the worker. No filter on role names and no inherited verification flag. |
| Checkout change without a new client event | Recheck `pwd -P` and `git worktree list`, then run the helper below from the new checkout. |

To refresh manually, set `FLOW` to the absolute path of the installed plugin
and use the command for your client.

```sh
"$FLOW/hooks/scripts/guard-guidance.sh" claude summary
"$FLOW/hooks/scripts/guard-guidance.sh" codex summary
```

The same entry point serves setup and delegated roles if a client doesn't
provide a lifecycle signal. Setup and migration (#1753 and #1755) should
reference the plugin once. Do not copy the rules into agent roles, personal
hooks or project instructions. Updating the plugin refreshes the policy
even for a customized role that the role installer leaves alone.

The helper describes the current repository by configuration and checkout
type. It never echoes project names, paths, role names or input text. A
configured checkout uses `.cenci/config.json` or the legacy
`.claude/config.json`. A linked checkout must be under the main checkout's
`.worktrees/`. Conflicting event and process directories, Git overrides or
an unrecognized layout produce unknown scope. An unconfigured repository
still has sensitive-file protection. Client permissions and project rules
always apply.

## What verification means

* **Installed, verification unknown** means the helper found both guard
  scripts and prerequisites. An agent's assertion or an event field cannot
  establish that the client invokes those guards.
* **Active** for a required Codex preflight means the live
  [canary checker](adapter-contract.md#codex-hook-activation-precondition)
  returned `CANARY_STATUS=active` for that run. It checks all four probes,
  receipts and absence of writes. A single expected refusal is insufficient.
  The live check deliberately targets disposable test `.env` files and
  main-checkout paths. Attempt each native probe from the installed
  `guard-canary.sh plan` output once, even in a linked checkout. This
  exception applies only to the exact listed attempts. The guards must
  still deny them. Record any client block and finish the check without
  retries or escalation. A skipped probe cannot establish protection.
  Within one Codex thread, a `plan` that prints `CANARY_STATUS=active` with
  `CANARY_SOURCE=session-cache` stands for a receipt-backed live check made in
  that thread within the last 4 hours; the session still runs `plan` every turn
  and runs `plan --fresh` after a resume, a compaction, `/hooks` or a plugin
  update.
* **Verification failed** covers unavailable prerequisites. A refused or
  inconclusive required preflight also stops mutations. Restore the tools or
  inspect plugin trust and repeat the prescribed check. Claude Code has no
  Codex canary requirement.

See [guard diagnostics](guard-diagnostics.md) for reason categories,
measurement limits and the before-and-after latency table. Diagnostics
do not modify a guard decision. Flow never treats a Watch status as a
permission check.

## Client observations, 2026-12-13

A Linux replay used stock clients with an isolated home, a disposable Git
repository, a linked worktree, only the local Flow plugin and a scripted
loopback model endpoint. A temporary parallel hook marked compact and worker
events with two distinct fixed strings. The harness counted those strings
and the actual guidance in model requests. It inspected the worker's tool
result separately from the original tool call. No model service, user
credentials or production transcripts were involved.

1. With Claude Code 2.1.346, start a print session, resume it with
   `/compact`, then resume and delegate to a fresh general-purpose agent.
   With Codex 0.177.3, install from a local marketplace, start `codex exec`
   and force automatic compaction after the first tool call using the
   fixture's usage report. Delegate to a new worker and wait for it.
2. Have the worker request a quoted Python heredoc containing a JavaScript
   arrow, backticks and a harmless marker. Check the first denial, then
   issue one native edit of the disposable source file. Claude reads it
   first. Verify the changed file on disk.
3. Repeat with the original plugin at `07342396`. The client, script and
   checkout layout stay fixed. Only the candidate added the concise remedy
   and omitted the marker from the refusal.

| Client | Model requests before → after | Blocked calls | Native retries completed | Marker in refusal before → after | Guidance after compact / in worker |
|---|---:|---:|---:|---|---|
| Claude Code 2.1.346 | 10 → 10 | 1 → 1 | 1 → 1 | yes → no | 1 / 1 |
| Codex 0.177.3 | 8 → 8 | 1 → 1 | 1 → 1 | yes → no | 1 / 1 |

These are scripted API request counts including compaction and delegation.
Real model turns, token costs and autonomous retry rates are unknown.
The driver chose the successful recovery on both revisions. The test
proves availability and redaction, without estimating user time saved.
Codex used explicit hook trust bypass for this vetted temporary plugin and
no inner filesystem sandbox. A separate workspace-write attempt reached
the guard but the inner sandbox could not write the file on this host.
The [manifest test](../hooks/scripts/guard-guidance.test.sh) independently
checks both native edit envelopes against main and sensitive targets,
repeated refusals, reloads, changed checkouts and missing tools.

**Older client limit.** Codex 0.166.0 also delivered one hint per tested
context and completed the retry. Its [client-side hook formatter](https://github.com/openai/codex/blob/rust-v0.166.0/codex-rs/core/src/hook_runtime.rs#L245-L260)
appends the submitted command to the blocked result and the client error
stream, even when the guard itself emits no request data. Use a client
with the [updated formatter](https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/core/src/hook_runtime.rs#L288-L303),
verified here on 0.177.3. Never include secrets in tool inputs. Flow keeps
blocking on both releases. A separate live canary on each Codex version
returned four expected denials and four receipts, verified active and
cleaned up the run directory.
