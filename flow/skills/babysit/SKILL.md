---
name: babysit
description: "Follow an open PR with the client-neutral cenci supervisor until it merges or closes."
compatibility: Portable — invokes the client-neutral `cenci babysit` CLI directly, no client-specific tools required.
argument-hint: <pr-number> [interval e.g. 15m]
user-invocable: true
disable-model-invocation: true
model: sonnet
allowed-tools: Read, Bash(cenci babysit:*), Bash(sh "${CLAUDE_PLUGIN_ROOT}/hooks/scripts/resolve-babysit-interval.sh":*)
---

# Babysit a pull request

This skill is a thin client adapter over the persistent `cenci babysit` supervisor. The
supervisor owns polling and retry state outside the repository, so it keeps running after
the invoking agent session exits. It launches an agent only when CI fails, actionable
review feedback arrives, merge conflicts need repair, or a retry cap needs human input.

Read the shared `shell-rules` skill before invoking the CLI.

## Invocation

Parse the first argument as a PR number, stripping a leading `#`. Reject missing or
non-numeric PRs. Parse the optional second argument as the interval.

Read `project-core`, resolve neutral configuration, and use the resulting config.

**Resolve the interval consistently with implement's auto-launched hand-off** (implement
Phase 9 arms `cenci babysit` the same way), so a manual and an auto-armed supervisor agree on
cadence: **explicit interval arg → the `babysitInterval` config field → `15m` default.** When
no second argument is given, resolve `.cenci/config.json`'s optional `babysitInterval` via the
shared `hooks/scripts/resolve-babysit-interval.sh` resolver — the single source of truth for
this field. Run it under Claude as:

```bash
sh "${CLAUDE_PLUGIN_ROOT}/hooks/scripts/resolve-babysit-interval.sh"
```

In Codex, substitute the quoted absolute plugin root two levels above this
installed skill directory for both `${PLUGIN_ROOT}` and `${CLAUDE_PLUGIN_ROOT}`.
Do not rely on an exported variable. For both clients, pass the affected
project's slug for a monorepo, no slug for a single-repo top-level lookup. Non-empty output →
use it as `<interval>`; empty output (field unset, or no config file) → omit `--interval`
entirely and let `cenci babysit` apply its built-in `15m` default. An explicit second argument
always wins over the config.

**Codex-only guard canary (run before arming under Codex; skip it under Claude).**
Codex skips pending or untrusted plugin hooks, so first run
`bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`, make exactly the tool calls its `PROBE` lines
list (a shell probe runs its `COMMAND` line verbatim), judge each from its own tool result (denied only
when the guard's message shows; blocked when Codex's sandbox or approval policy refused the call
before any guard answered; not-attempted when the call was never made; otherwise not-denied), then run the
`check` command it prints (`bash "${PLUGIN_ROOT}/codex/guard-canary.sh" check <run-dir> <n>=denied|not-denied|blocked|not-attempted…`).
A probe counts as denied only with the guard's own receipt. The `plan` output decides: `PROBE` lines mean probe, and a `plan` that prints
`CANARY_STATUS=active` with `CANARY_SOURCE=session-cache` means make no probe and run no `check`; never reuse a status remembered from an
earlier turn, and run `plan --fresh` after a resume, a compaction, `/hooks` or a plugin update. Arm only on `CANARY_STATUS=active`. On `CANARY_STATUS=refused` (or when `plan` cannot run), do not arm:
report the helper's text, which names pending or untrusted hooks as the likely cause and points to
`/hooks`, plus any `LEFTOVER:` path to remove by hand. In a sandbox session the output labels trust
"hook trust bypassed by launcher (explicit flag)"; cenci never changes hook trust. This check covers
only the session that arms; it does not carry over to the `ci-repair` and `babysit-attention` sessions
the supervisor starts later, which run their own canary.

Detect the current client and run exactly one of the two (dropping `--interval <interval>`
when the interval was neither passed as an argument nor resolved from config):

```bash
cenci babysit <pr> --agent claude --interval <interval>
```

```bash
cenci babysit <pr> --agent codex --interval <interval>
```

Use `--once` only when the user explicitly requests one tick. To stop a supervisor:

```bash
cenci babysit stop <pr>
```

To give a paused PR a fresh retry budget (host only, see "Where the supervisor runs"):

```bash
cenci babysit reset <pr>
```

Report the command's result. Do not reproduce the polling pipeline in the agent session,
arm Claude `/loop`, create a Codex goal, or maintain `${TMPDIR:-/tmp}/cenci` state.

## Where the supervisor runs

The supervisor always runs on the host — never inside a `cenci sandbox` container. Running
`cenci babysit` from inside a sandboxed session (`CENCI_SANDBOX=1`) never starts a local
supervisor there; the CLI forwards the arm request to the host daemon over its event socket.
An automated caller launches with `--json`: the CLI then prints exactly one JSON object
(`outcome`, `pr`, `repo`, `generation`, `where`, `reason`) and the caller classifies by its
`outcome` key alone. Only `confirmed` and `duplicate` mean the PR is watched, and the CLI
exits 0 for just those two: `confirmed` means the supervisor took its lock and runs on the
host (`where` says whether the arm was `host` or `forwarded`), and `duplicate` means a live
supervisor already watches the PR. `pending` (the arm was recorded, but the supervisor had
not confirmed within the bounded wait), `unknown` (no usable receipt, for example the host
daemon did not respond before the deadline) and `refused` (the request was rejected, or the
supervisor died before it confirmed — the `reason` is relayed verbatim, never re-derived or
re-worded) mean the PR is not being watched, and the CLI exits 1. After `pending` or `unknown`,
follow daemon recovery with no manual arm: check `cenci babysit status <pr>` and the
`babysit recovery:` line of `cenci status` on the host. Recovery applies only when an eligible
supervision record exists. A supervisor stopped on purpose is never re-armed. Otherwise, when a later
`cenci babysit status` on the host reports `no supervisor found` or a `supervision.state` of
`refused` and the PR is still open, the `refused` instructions apply and replace "no manual arm".
In every other state "no manual arm" stands. The run that armed the PR never applies this route
itself, and `status unavailable` never triggers it. The only other exception: when `cenci status`
on the host lists the PR as blocked under `babysit recovery:`, follow the printed `next:` action.
After `refused`, output that could not be classified or an unverified PR, check both first and,
only when they show no live or recovering supervision, arm from a host tmux pane
(`cenci babysit <pr> --agent <agent>`). Never re-arm a supervisor stopped on purpose.
A supervisor lost to a crash, restart or reboot is restarted by the host daemon's recovery scan when an
eligible supervision record exists in the standard state directory, which is the only directory it scans,
so a custom `--state-dir` supervisor is re-armed by hand.

`cenci babysit stop <pr>` is forwarded the same way from inside a sandbox and reports one of three outcomes: **stopped**
(`Stopped babysitting PR #<pr> on the host.`, exit 0), **not stopped** (`not stopped: <reason>`,
the host daemon rejected the request and its reason is relayed verbatim, exit 1), or **stop
status unknown** (the host daemon did not respond before the deadline, exit 1). Both failures
name the host command to run instead: `cenci babysit stop <pr>` from a host tmux pane.

`cenci babysit reset <pr>` is host-only and is never forwarded: a reset lifts the cap on automated
repair launches, so inside a sandbox it exits 1 without sending any event-socket message and says the
supervisor runs on the host and the budget can only be reset there. On the host it stops a live
supervisor, zeroes the CI and merge repair budgets and clears the CI-cap markers `ciRepairPaused`
and `ciCapNotified` (feedback bookkeeping is kept) and re-arms with
the recorded agent, interval, launch session and launch dir. Run it from a host tmux pane.

**Verify with `status`.** `cenci babysit status <pr>` works on the host and inside a sandbox
(where it is forwarded to the host daemon). It prints one JSON line with `pr`, `repo`, `status`,
`ciFixAttempts`, `conflictFixAttempts`, `fixCap` and `supervisorLive`, and exits 1 with
`no supervisor found for PR #<pr>` when no state exists. After `cenci babysit stop <pr>` the state is kept
as `"status":"stopped"` (only the unresolved and addressed feedback bookkeeping survives, so a re-arm
restores the holds); an unreadable state file exits 1 with `babysit state unreadable: <path>: <cause>`.
Inside a sandbox, a rejected or
unanswered status request exits 1 and names `cenci babysit status <pr>` as the host command.

**On the host**, the supervisor's own state directory holds the same data:

```text
$XDG_STATE_HOME/cenci/babysit   (fallback: ~/.local/state/cenci/babysit)
  <12-hex-repo-hash>-<pr>.json  — the supervisor's persisted state for that PR
  <12-hex-repo-hash>-<pr>.log   — the detached supervisor's stdout/stderr
```

A `<pr>.json`/`<pr>.log` pair present for the PR means a supervisor is (or was) running for
it; `supervisorLive` in the `status` output is the authoritative liveness check.

## Safety guarantees

The supervisor never pushes itself. It launches the selected client through `cenci run`
for CI repair or review handling. Merge conflicts automatically launch `merge-repair`
with `--agent claude --model opus`, regardless of the supervising client. The repair
fetches the actual remote PR base, resolves in the PR's feature worktree, verifies
locally, and updates the same branch with an explicit SHA-pinned `--force-with-lease`.
It asks for human input only when resolution requires an unresolved decision. CI
and review repair dispatch waits while the PR conflicts, avoiding competing edits.
The supervisor waits while the recorded repair window has a live worker, including
across head changes, and keeps polling. If the worker exits while conflicts remain,
it retries even at the same head SHA; three launches in a continuous conflict
episode exhaust the budget and open an attention window. Probe failures are reported
without launching a second worker. A confirmed conflict-free state resets that budget. Launched
repair agents confirm a fix against the project's local gate (`docs/health-gates.md`,
exit-0-is-healthy) before pushing, so a broken fix is caught locally instead of via a
CI round-trip. CI repair has its own budget: after three `ci-repair` launches it pauses
CI repair for that PR (status `needs-input`) and opens one visible babysit window for human
direction. The supervisor does not exit: it keeps polling, so review and merge repair on its own
budget and MERGED or CLOSED detection continue. The pause ends, and `ciFixAttempts`
and the pause markers reset, only when the supervisor reads a confirmed green head from GitHub
with no conflict hold, which includes a rerun that goes green at the same head. Pending or
unknown checks, zero checks, a failed read and a head change alone never end it.

On a merged PR, the `In Review` label swaps to `Implemented` first, on
only the closed issues in the PR's own repository; a closing issue in another or an
unknown repository is skipped and reported. The supervisor then
reconciles split-parent completion at merge
time from the live native GitHub parent/sub-issue graph — never from a plan-time
`isLastChild` value. For each closed issue's native `parent`, once every native
`subIssues` node on that parent reads `CLOSED`, the parent is eligible to close.
Babysit then closes a parent only when the merged PR closes it after a passed Parent Close Gate, and otherwise holds it for `/cenci:close <parent>`.
The checks run in this order. A live (non-blockquoted) `parent-gap-report` marker
(`docs/comment-attribution.md`) leaves the parent untouched and reports a
distinguishable "held by a recorded acceptance-criteria gap report" outcome for
human triage. Otherwise the merged PR's closing issues must include the parent's
node ID — Phase 9 writes that reference only on a `close` verdict, and a matching
issue number alone is no evidence. With it, babysit closes and relabels the parent
`Implemented`. Without it, the parent stays open: babysit prints that no coverage
audit ran, naming `/cenci:close <parent>`, and posts a `parent-unaudited` comment on
the parent saying the same, once per review round (a newer `parent-close-review`
comment starts the next round). A failed post is a retryable error and the parent
stays open. Parents finished by Codex, by hand-written PRs or by two PRs open at
the same time are held this way. An unreadable, empty, or truncated sub-issue
graph, or an unreadable or truncated comment read, fails closed with no parent
mutation. An already-closed parent is an idempotent no-op.
A stale gap report holds the parent indefinitely until a human resolves it — by
editing or deleting the comment, or by closing the parent manually, or — the supported path — running
`/cenci:close <parent>`, whose item-by-item coverage review of the merged child PRs
closes the parent on zero gaps and otherwise turns each gap into a new child;
babysit only detects a recorded gap report, it never supersedes or re-audits one.
A PR closed without merging leaves labels unchanged.
