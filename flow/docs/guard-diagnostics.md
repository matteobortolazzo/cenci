# Guard diagnostics

Both PreToolUse guards return exit 2 on a denial. The first line gives the
constraint and a next step in under 160 characters. A reason such as
`[unsupported/search]` describes what the guard could establish. It cannot
establish the caller's intent.

| First-line category | Meaning | Next step |
|---|---|---|
| `policy` | A parsed target matched a protected scope or filename, or a command would override the git location (`policy/git-location`: a `GIT_DIR`/`GIT_WORK_TREE` assignment or a `core.worktree` write). | Leave protected files alone. For an authorized source edit, use Edit or the native patch tool at the verified absolute feature-worktree path. For `policy/git-location`, drop the override and follow the `worktrees` skill. |
| `unsupported` | Shell or patch syntax prevents a safe decision. | For a literal search, use Grep or plain `rg` with a short pattern and no shell operators. For an inline source edit, switch to the native editing tool. |
| `unverifiable` | A path, working directory, payload or prerequisite could not be verified. | Resolve the named uncertainty first. |
| `Expected guard check — probe <n> of <total> (<tool>)` | The denied call matched a registered probe and wrote a receipt. | Complete the [canary check](adapter-contract.md#codex-hook-activation-precondition). One denial cannot establish readiness. |

Never repeat an identical denied request, invent a write for a read, move a
script into a file to avoid inspection or switch to an in-place shell editor.
An alternative still needs the same authorization and guard checks.

The expected-probe message requires the ordered Codex manifest, recorded
probe group, tool, guard, single target and command shape to agree. A wrong
known tool leaves its actual name in the receipt for the checker to reject.
It counts as an ordinary denial. No payload flag can assert a canary result.
A `plan` answered from the per-thread session cache prints no probes, so it
produces no expected-check denial; every refusal clears that cache.
The probe number, the total and the tool in the first line come only from the
validated record: the receipt helper prints them after its tool check, the
total from a separate read of the manifest, and a guard accepts the label only
as a single digit, a single digit and `Bash` or `apply_patch`. Anything else
keeps the unnumbered `Expected guard check — <guard phrase>` line.
The existing receipt protocol assumes a trusted local user who controls the
private run directory. Only the live verification procedure can establish
hook activation.

## Reading a blocked command

The four numbered denials sharing a `cenci-guard-canary-` run ID test the
two write guards through patch and shell calls. One `CANARY_STATUS=active`
covers the group. A refusal keeps the per-probe results. Raw client logs
may show each denial even when the session groups them.

A guard refusal exits 2. Exit 127 usually means the command or its loader failed
to start. Check which process reported it. For a tool command, inspect the
missing executable or shared library in that environment. For a hook,
check the installed plugin and [hook launch evidence](codex-native-evidence.md)
before relying on protection. A successful tool call cannot establish
that a hook ran.

## Observe one guard locally

For a diagnostic harness, supply a PreToolUse event on stdin and open file
descriptor 3 for a single record. For example, from a configured repository
with `FLOW` set to the absolute path of a trusted plugin checkout, this
synthetic call sends the record to the terminal.

```sh
printf '%s\n' '{"tool_name":"Bash","tool_input":{"command":"rg example README.md"}}' |
  /bin/sh "$FLOW/hooks/scripts/check-sensitive-files.sh" --observe 3>&1
```

Use `--observe-claude` or `--observe-codex` only when the harness knows which
client launched the guard. Use `--observe` for unknown provenance. Both clients
can send Bash calls. A client label in a payload or observation grants nothing.
This option belongs to the local harness. Installed hooks need no settings,
timer, files or service for measurements.

Each observed invocation emits at most one fixed JSON object under 350 bytes
to descriptor 3. The harness must drain the descriptor. The guard creates no
measurement files. Missing or broken output can lose a sample. The guard
keeps its original decision. The separate native Codex working-directory
experiment is disabled in this mode.

* `source` is `hook`. `guard` is `main` or `sensitive`. `client` is `claude`,
  `codex` or `unknown`. Each record counts one guard attempt.
* `decision` is `allow`, `deny` or `unknown`. `denial` is `none`, `policy`,
  `unsupported`, `unverifiable`, `canary` or `unknown`. An allowance can be
  an inapplicable guard, including the main-worktree guard outside a configured repo.
* `latencyMs` measures elapsed wall-clock time inside the observed hook, including
  timer overhead. It is `unknown` without a millisecond clock or when outside
  0–60,000 ms. It excludes client dispatch and tool execution.
* `retries`, `outcome`, `falsePositive`, `modelTurns` and `tokens` are `unknown`.
  Neither client's PreToolUse event provides reliable linkage from a denial to
  a corrected call, the completed task or its model usage. A later allowance
  could be unrelated. No identities, prompts, payloads, paths, command text,
  secrets or raw error details enter the record.

## Compare labeled fixtures

Run the development harness from the candidate checkout with an existing
trusted baseline **flow directory**. It executes shell scripts from both
checkouts. Review both before running.

```sh
node flow/scripts/guard-measurements.mjs compare "$BASELINE_FLOW" 5
```

One to twenty rounds are supported, with five by default. The harness creates
a private disposable repository under `/var/tmp` and a linked worktree. It
warms each guard, then alternates revisions on the same JSON and working
directory, one `/bin/sh` invocation at a time. It never executes the proposed
commands or patches. The output is one aggregate JSON object with eight rows
covering both guards, both client envelopes and both revisions. Only the
report goes to stdout. Raw baseline diagnostics stay in memory and are discarded.

Each row counts 22 measured invocations per round across the two directories.
Ten initial reads include the known benign searches from #1765, a plain
search and a piped literal search in each directory. Only labeled benign
reads denied by a recognized policy or unsupported form count as
`falsePositives`. Six required denials cover a redirect, `tee` and a native
edit or patch. A missing policy denial or missing inline-script block fails
the comparison. Four control calls pair each piped search with a plain
search and each quoted Python edit with a native edit or patch. Both
revisions run every control for comparable timing. Only a control after
an actual denial counts towards `retries` and `outcomes`.

`denialRate` is all denied attempts divided by all attempts in this workload.
`medianMs` and nearest-rank `p95Ms` include guard process startup. This
synthetic workload deliberately concentrates difficult cases. Keep it
separate from native observations and canary results. It cannot estimate a
production denial rate, model turns or token costs.

### Piped search comparison

On 2026-12-27 ten rounds comparing Flow 1.68.2 with the extended search
grammar produced the following totals across both guards and both client
envelopes. The Python comparison fixture is in `tests/guard-searches.sh`,
outside this fixed timing workload.

| Synthetic result | 1.68.2 | Extended grammar |
|---|---:|---:|
| Benign reads denied | 80 / 400 | 0 / 400 |
| Required policy denials | 240 / 240 | 240 / 240 |
| Paired controls after a denial | 160 | 80 |
| Unsupported Python edits denied | 80 / 80 | 80 / 80 |

### Synthetic comparison for #1766

On 2026-12-13 the harness ran 20 rounds in one Linux development container,
interleaving baseline `07342396` and the #1766 guards. Each cell reports
milliseconds per invocation. The client names describe fixture envelopes.

| Guard | Client | Baseline median | #1766 median | Baseline p95 | #1766 p95 |
|---|---|---:|---:|---:|---:|
| Main worktree | Claude | 13.977 | 13.378 | 15.882 | 15.209 |
| Main worktree | Codex | 14.767 | 14.133 | 16.234 | 15.466 |
| Sensitive files | Claude | 6.782 | 6.217 | 9.107 | 8.442 |
| Sensitive files | Codex | 6.977 | 6.332 | 9.530 | 8.851 |

For **each** row, both versions denied 320 of 440 attempts (72.73%),
including all 120 required writes and 40 unverifiable inline scripts. All
80 scripted retries were allowed. Both versions blocked 160 of 200 labeled
reads. The independent search classification change in #1765 was absent
from both. These counts establish the enforcement and retry controls for
this workload. They do not predict the number of retries a model will make.
Model turns and token totals are unknown for both versions. No canary
attempts enter this comparison.
