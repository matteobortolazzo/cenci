# Phase 2: Worktree Setup

Read this file only when Phase 2 starts.

## Gate Check

Stop without mutation if this invocation is `planOnly`, even if a saved plan is
present. The planner must not run Phase 2 for the next client.

Phase 2 runs in one of four cases.

- (a) a fresh session loaded a saved plan and set `hasPlanFile = true`.
  Standalone runs use mode detection for a ticketless `.plans/<filename>.md`
  or Plan Verification for a ticket. For a coordinated Claude resume, require
  the numeric ticket ID with `--orchestrated=<sha256>` and verify that
  Plan Verification's authorized digest matches both the invocation and the
  file read. Keep the stale-plan premise check.
- (b) the Trivial Fast Path in Phase 1 wrote a plan file this session (Trivial-Ticket Triage set `trivial = true`, and Phase 1's `## Trivial Fast Path` set `hasPlanFile = true`), or
- (c) the Lean Approval Path in Phase 1 wrote a plan file this session (`planning.autonomy: "lean"`, no escalations, and Phase 1's `## Lean Approval Path` set `hasPlanFile = true` after an unheld binding `decision`), or
- (d) Phase 1's `## Pane Stop Question` finalized a `lean-resumed` or `lean-decided` plan this session and set `hasPlanFile = true`, which a binding `decision: held` never does (`stopQuestions` resolved to `pane` and the stop question was answered in the pane; never under `planOnly`, where that section ends through Plan-only handoff and `hasPlanFile` stays unset).

In all four cases a plan file exists on disk and `hasPlanFile` is true — that is the actual invariant this gate protects, not literally "was the skill invoked with a path argument." A plan file written by Phase 1's `## New Plan` branch in the current session does NOT satisfy this gate: ordinary new-plan sessions end at Phase 1, and implementation resumes in a fresh session.

Verify:

1. Either the saved plan passed case (a), or the Trivial Fast Path ran this session, or the Lean Approval Path ran this session, or `## Pane Stop Question` finalized a pane-answered plan this session.
2. The plan file exists and was read.

If either check fails, stop. For a coordinated launch, return the failure to
the coordinator without suggesting a standalone launch. Otherwise tell the
user to run `/cenci:implement .plans/<filename>` in a fresh session.

**Coordinated Claude launch replaces step 3 below**, including no-op transitions
on every resume. For an existing plan keep the invocation digest. For a new
lean or trivial plan, first run `cenci pipeline plan-check <id> --require-authorized`
after Phase 1 records authorization. Require a successful `resume` or `stale`
for the same file, with `plan.authorizedSha256` matching the digest from
`publish-new-plan.sh` retained in Phase 1. Use that full lowercase SHA-256
for both calls in order.

1. `cenci pipeline plan <id> --use-authorization <sha256>`
2. `cenci pipeline execute <id> --use-authorization <sha256>`

Render the same state, next actions, warnings and errors as in step 3. Stop
immediately on a missing digest, mismatch, unsupported flag, error or uncertain
result. Never retry with `--approve` or an unguarded execute. Return control
to the coordinator for human review or a fresh handoff. After both calls
succeed, skip ordinary step 3 and continue at **Create Worktree**.

3. Ticket mode: pass the authorization gate and enter execute. The Gate Check passing above is not itself approval: a plan-file run launched by `cenci dispatch` is an unattended session, and a saved `## New Plan` plan is recorded `held` until a human releases it. Invoke `cenci pipeline plan <id> --approve` to advance to `plan_approved` — `plan --approve` takes no `--authorization` kind; it verifies the authorization already recorded for the plan file this session read. An attended session records `human` (source `attended-launch`) bound to that plan's SHA-256 when the record is `held`, absent or for different plan bytes, and leaves a matching `lean`, `trivial`, `lean-resumed` or `lean-decided` record unchanged; an unattended session refuses a `held`, changed or unrecorded plan. Then invoke `cenci pipeline execute <id>` to advance to `executed`. Render the returned `next_actions`/`warnings`/`errors`; if either call returns non-empty `errors[]`, treat it the same as a Gate Check failure above — stop and tell the user to run `/cenci:implement .plans/<filename>` in a fresh session. When the refused `plan --approve` names a held, changed, unrecorded or unreadable authorization (`awaiting human plan review`, `plan changed since approval`, `plan authorization unrecorded`, `plan authorization unreadable`), the stop message instead tells the human to review the plan and, from an attended session, run `cenci dispatch approve <id>` (or launch `/cenci:implement .plans/<filename>` attended); never retry the call, never edit `.plans/<filename>` or `.cenci/pipeline/<id>.json` to get past it, and never set `CENCI_ATTENDED` to change the outcome. `plan --approve` will self-adopt a pre-stage-tracking plan here when the session is attended: when the ticket's persisted pipeline stage predates or lacks `waiting_for_plan_approval` tracking (e.g. `.cenci/pipeline/` was deleted, or this plan was written before the tracking CLI existed) but the `.plans/<filename>` this session read is a valid, unambiguous match for `<id>`, the call still succeeds, records `human` for that plan and lands at `plan_approved` instead of erroring. An unattended session never adopts: with no authorization record to verify, the call is refused like any other unrecorded plan, so a pre-tracking plan reaches Phase 2 only after `cenci dispatch approve <id>` or an attended launch. A resulting `warnings[]` entry naming the adopted plan file is informational, not a failure — do not treat it as a Gate Check failure; render it as part of the status update like any other warning. On a resume (`SKILL.md`'s `#### Resume Routing`), both calls run unchanged and are monotonic no-ops at the stages that route here; show their no-op warnings in the status update, never as failures. Ticketless mode: skip both calls — the pipeline commands operate on ticket IDs. The `next_actions` obtained from `execute` here are what Phases 3–5 and the Baseline Gate Check's Proceed step below render as the "what's next" status, in place of per-phase transition prose.

## Create Worktree

Verify at least one commit exists:

```bash
git rev-parse HEAD 2>/dev/null
```

If the repository has no commits, write `chore: initial commit` to a private
`<message-file>` per `shell-rules` → **Commit messages** and run separately.

```bash
git -C "<repo-root>" add -A
git -C "<repo-root>" commit --allow-empty -F "<message-file>"
```

Create the worktree:

- Ticket mode, resume — an attach route from `SKILL.md`'s `#### Resume Routing` (`pipeline.stage` is `plan_approved`, `executed`, `reviewed`, or `finalized` without `prUrl`, and `pipeline.worktreeRegistered` is true): run `cenci pipeline worktree <id> --attach <worktreePath>`, with `<worktreePath>` taken from `pipeline.worktreePath` — it creates nothing, and the `--slug` call below is skipped. Render the returned `state`/`next_actions`/`warnings`/`errors`; a non-empty `errors[]` is the same error gate as below — stop and report. Then count `<n>` with `git -C <worktreePath> rev-list --count main..HEAD` and `<m>` as the line count of `git -C <worktreePath> status --short`, and print exactly one line: `Resuming #<id> from stage <stage> in <worktreePath> (branch <branch>, <n> commits ahead of main, <m> uncommitted files)`. The `main` is the literal local branch; if either count command fails (for example there is no local `main`), stop the resume with the git error and never guess a count. The crashed run's uncommitted changes are kept: never stash, reset or discard them.
- Ticket mode, recorded worktree not registered — `pipeline.worktreePath` is non-empty but `pipeline.worktreeRegistered` is false (no attach route is taken): if the directory `<worktreePath>` is gone, print `Recorded worktree <worktreePath> is gone — creating a fresh one` and run `--slug` as below; there is no resume route afterwards, Phase 3 runs with the standard brief. If the directory still exists (the registration was pruned, the branch was deleted, or it is the main checkout or a detached worktree), run `--slug`; when it returns `ErrWorktreeExists` (a leftover directory, or the recorded branch still existing locally), stop naming that directory or branch. Never remove the directory or delete the branch to make room.
- Ticket mode: `cenci pipeline worktree <id> --slug <description>` — creates `.worktrees/<id>-<description>` on branch `feature/<id>-<description>` (the same naming convention as before, now applied deterministically by the CLI) and records the branch and worktree path as artifacts. Render the returned `state`/`next_actions`/`warnings`/`errors`; if it returns non-empty `errors[]`, treat it as an error gate — stop and report the errors.
- Ticket mode, reuse trigger: when the plan file explicitly names an existing worktree/branch to reuse (rather than calling for a fresh `.worktrees/<id>-<description>`), use `cenci pipeline worktree <id> --attach <path>` instead of `--slug` — it validates `<path>` against `git worktree list --porcelain`, records the branch/worktree path as artifacts exactly like `--slug` does, and creates nothing. Render the returned `state`/`next_actions`/`warnings`/`errors` the same way; a non-empty `errors[]` is the same error gate as the `--slug` path above — stop and report the errors.
- Ticketless mode: `git -C <repo-root> worktree add .worktrees/<auto-slug> -b feature/<auto-slug> <default-branch>` — the pipeline CLI operates on ticket IDs, and ticketless mode has none, so this stays a direct git call. Resolve `<default-branch>` first with `git -C <repo-root> symbolic-ref --short refs/remotes/origin/HEAD` (prints `origin/<name>` — strip the `origin/` prefix; if the command errors because no remote HEAD is set, fall back to `main`). Never hardcode `main` in its place: on a repo whose default branch is `master` or `trunk`, the `worktree add` would fail outright with an invalid-reference error.

In both modes, run **Verify the target checkout** from `worktrees` before
bootstrap or delegation. Stop on failure and leave the checkout intact.
All subsequent phases run inside the worktree. Use absolute paths rooted at `<worktree-path>` when delegating file edits.

## Bootstrap Worktree

Before the baseline gate, copy the gitignored files the project needs into the new worktree and run its optional setup command, so the baseline is not red for want of a `.env` or a dependency install. The `worktreeBootstrap` key is hand-edited in the committed `.cenci/config.json` and documented in `skills/configure/references/config-schema.md`.

### Applicability

Run this step in every mode — ticket mode (`--slug`, reuse `--attach`, resume attach) and ticketless mode — after `## Create Worktree` and before the baseline gate. A config with no `worktreeBootstrap` key makes the script report `unset`: nothing is copied, nothing is printed, and Phase 2 continues unchanged.

**Attach route (resume).** When `## Create Worktree` took the resume attach route, re-run `git -C <worktreePath> status --short`. When it is non-empty — or when that command exits non-zero, which is treated as non-empty, never as a clean worktree — add the single argument `--skip-setup` to the invocation below and, once the result below is interpreted, print `Bootstrap setup: skipped — resumed worktree has <m> uncommitted files from the crashed run` (never when the status is `unset`, since nothing was configured to skip). The script still copies entries whose destination is missing and never overwrites an existing file, but it does not run `setupCommand` on a worktree the crashed run left dirty. A clean worktree runs the setup command normally.

### Invoke

Run it as its own single Bash call — one subshell that both `cd`s to the absolute worktree path and runs the script, never relying on an inherited `cd` from a prior call:

```bash
( cd "<abs-worktree-path>" && sh "${CLAUDE_PLUGIN_ROOT}/hooks/scripts/bootstrap-worktree.sh" )
```

### Interpret

The last stdout line is always `BOOTSTRAP_STATUS=<unset|done|refused|setup-failed>`; a setup failure also prints `BOOTSTRAP_LOG=<absolute path>` on the line just before it. Match the exit code and that last non-empty line together, and fail closed:

- `BOOTSTRAP_STATUS=unset` (exit 0) → print nothing and proceed.
- `BOOTSTRAP_STATUS=done` (exit 0) → relay the script's notice lines (copy summary, skipped missing sources, setup success) and proceed. Setup output is not printed on success.
- `BOOTSTRAP_STATUS=refused` (exit 1) → stop as **bootstrap refused** — the refusal reason is on stderr.
- `BOOTSTRAP_STATUS=setup-failed` (exit 1) → stop as **bootstrap setup failed**. The stdout carries the tail of the setup output (at most `cenci.gateOutputLines` lines, default 120), a failure or timeout line and `BOOTSTRAP_LOG=`; read the full log with `Grep`, then `Read` only the failing region. The printed tail is whatever the setup command wrote; the "never prints file contents" guarantee covers copied files only.
- A non-zero exit with **no** `BOOTSTRAP_STATUS=` line, an exit code that disagrees with the last line, a missing last line, or a last line that is not one of the four statuses → stop as **bootstrap could not run** — a script or config error (malformed `worktreeBootstrap`, missing `jq` or `ps`, not a linked worktree), reported with visibly different wording from the other two.

### Stop on failure

On any of the three stops, hard-stop before the baseline gate and Phase 3 and report the captured stdout and stderr, naming which stop it was. Call no `AskUserQuestion` — there is no choice to offer here, only a report. State explicitly that the worktree and branch are left in place, and that the user should fix the bootstrap configuration or setup and re-run `/cenci:implement .plans/<filename>` to retry; a resumed run copies only the entries still missing.

## Baseline Gate Check

Before handing off to Phase 3, confirm the worktree's own baseline is green — a repository that's already broken shouldn't have new work piled on top of it.

### 1. Applicability

Run this check only when the resolved config defines a top-level `gateCommand` (single-repo) or at least one `projects[]` entry (monorepo). If neither is present, skip this section silently and proceed to Phase 3 — there is nothing to gate on.

**Attach route (resume).** When `## Create Worktree` took the resume attach route, run this check only when `git -C <worktreePath> status --short` is empty. Otherwise skip the rest of this section, print `Baseline gate: skipped — resumed worktree has <m> uncommitted files from the crashed run`, and proceed — Phase 3 deliberately leaves failing tests uncommitted, so a gate on that worktree would hard-stop every resume past Phase 3. A clean worktree still runs the check below, which covers the gate-failed retry step 6 recommends.

### 2. Resolve targets

- **Single-repo**: one target, invoked with no slug.
- **Monorepo**: map the plan's affected components to the set of matching `projects[].slug` values:
  - Primary signal: the plan file's `## Project Context` section — for each project whose `AGENTS.md` was bundled there, read its leading `# Project: <name>` header and match `<name>` against `projects[].name` to get that entry's `slug`.
  - Fallback: the `### Technical Notes` "Affected services"/"Affected components" lines inside `## Ticket Details`, matched against each `projects[]` entry's `slug`, `name`, or `path`.
  - Deduplicate the resolved slugs. If nothing resolves (no match found either way, or only some affected components matched), this is a no-op for the unmatched portion, not an error — proceed to Phase 3 unchanged. This mapping is inherently fuzzy (free text matched against config), so when it under-matches, print a one-line notice such as "Baseline gate: could not map this ticket's affected components to a configured project — skipping the baseline check" so silent under-coverage stays visible in the chat-level summary rather than going unnoticed.

### 3. Invoke

For each resolved target, run it as its own single Bash call — one subshell that both `cd`s to the absolute worktree path and runs the script, never relying on an inherited `cd` from a prior call:

```bash
( cd "<abs-worktree-path>" && sh "${CLAUDE_PLUGIN_ROOT}/hooks/scripts/run-gate.sh" "<slug>" )
```

Omit the trailing `"<slug>"` argument entirely for the single-repo case; pass the resolved, quoted `projects[].slug` value for each monorepo target.

### 4. Interpret

Parse stdout for the `GATE_STATUS=` line:

- `GATE_STATUS=green` or `GATE_STATUS=unset` → this target passes.
- `GATE_STATUS=red` → this target fails as **"gate failed"** — capture the project slug (or "top-level" for single-repo) and the command's output.
- Non-zero exit with **no** `GATE_STATUS=` line at all → this target fails as **"gate could not run"** — capture the project slug and stderr/output. This is a script error (missing `jq`, malformed config, missing project directory, no-match/ambiguous slug), distinct from a red gate, and must be reported with visibly different wording than the "gate failed" case above.
- The captured stdout shows at most `cenci.gateOutputLines` trailing lines (default 120) of the gate command's combined stdout+stderr, not necessarily the whole thing; a red gate's stdout also carries a `GATE_LOG=<absolute path>` line where the full untruncated output is retrievable. Read the log rather than expecting the captured output to be complete.

### 5. Proceed

If every invoked target passes (green or unset), continue to Phase 3 — render the `execute` stage's `next_actions` obtained at the Gate Check above (see `## Gate Check`, step 3) as the status update; no other observable change to the pipeline.

On an attach route (resume) the next phase depends on the stage: `reviewed` and `finalized` without `prUrl` continue at Phase 6 (`phases/phase-6-7-review.md`), skipping Phases 3–5; `plan_approved` and `executed` continue to Phase 3, which applies its `## Resume Brief`. When the resumed worktree is clean (the `<n>` and `<m>` counted in `## Create Worktree` are both 0), print `Resumed worktree is clean — running Phase 3 with the standard brief` and continue to Phase 3 with the standard brief on every attach route, which replaces the Phase 6 route for `reviewed` and `finalized`.

### 6. Stop on failure

If any target fails (either "gate failed" or "gate could not run"):

1. Hard-stop and report which project's gate failed (or could not run), using the distinct wording from step 4, plus its captured output. When a `GATE_LOG=` line was captured, locate the failing detail in that full log with `Grep`, then read only the failing region with `Read`, rather than assuming the truncated tail already contains everything relevant. Do not call `AskUserQuestion` — there is no choice to offer here, only a report.
2. State explicitly that the worktree and branch are left in place, and that the user should fix the baseline and re-run `/cenci:implement .plans/<filename>` to retry.
