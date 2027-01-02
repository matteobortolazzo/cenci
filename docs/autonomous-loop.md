# The autonomous loop

> Refine a ticket, walk away, review the merged PR.

cenci asks refinement questions, then applies the resolved proposal without a
second confirmation by default. Planning and merging remain separate choices:
you can review plans and enable automerge, or automate planning and merge by hand.
The controls below can produce a loop that runs
**refine → plan → implement → PR → merge → next ticket**.

This page is the map: what each switch buys, how to turn them on, what still stops
the machine, and how to read a decision when it doesn't do what you expected. The
exhaustive reference for each piece lives elsewhere — see
[Where the details live](#where-the-details-live) at the bottom.

## Claude Code quick start

From the repository checkout on the host:

```sh
cenci autonomy setup
cenci autonomy status
cenci up
```

Choose **PR-only** for automatic planning, implementation and a PR for review. Choose **eligible-automerge** to additionally allow babysit to merge PRs that satisfy the repository policy and have explicit ticket grants. Setup displays the host changes before it applies them. Select one active runner per repository. The installed Claude rollout still awaits the [pilot evidence](claude-pilot-evidence.md).

An active mode starts the repo's session on the dedicated cenci tmux server, which needs the managed tmux config (`${XDG_CONFIG_HOME:-$HOME/.config}/cenci/tmux.conf`). When that file is missing, setup with an active mode refuses: it exits 1 before the preview, the apply prompt or any config write, and prints the same message as `cenci up`. On a host that predates the tmux defaults, install only that file with `cenci-installer tmux-defaults`, which runs no other installer step, then rerun setup. `off`, a stages-only change and `--decline` start no session and do not need the file.

Setup records `dispatch.repos[].mode`, `agent` and `concurrencyCap` in the host config. An enrollment with no mode keeps its legacy behavior. An invalid mode blocks automatic work until corrected. An unreadable or unparseable host config blocks it too, with the reason `local mode config unreadable: <cause>`, and lifts on the next tick once the config reads again; a blank or null entry, or an entry for another repo, does not hold a repo that has no valid entry of its own. Lowering the cap lets current workers finish and holds new admissions. Setup lists other enrollments that could gain planning, merging or dispatch from a fleet switch and leaves that switch for an explicit fleet-wide decision. This includes the dispatch loop: when the loop is off (for example after `cenci dispatch loop off`) and turning it on would resume pickup for another enrolled repo, setup, with or without `--yes`, leaves `dispatch.loopEnabled` off, names those repos and prints `cenci dispatch loop on` to run deliberately. When the loop is already on, or no other repo would resume, setup turns it on as before.

After upgrading an existing runner, check its daemon and already-armed PR supervisors before relying on a new local mode. If status reports an older daemon, run `cenci daemon restart`. Stop and re-arm any named older PR supervisor with the updated binary, then rerun status. Setup inspects the standard machine babysit state directory. A supervisor state whose recorded PID now belongs to a different process (left behind by a reboot) is not an active supervisor; a PID whose owner cannot be determined is still treated as one, without verified support. A supervisor left behind by a reboot in that standard state directory is restarted by the host daemon's recovery scan when an eligible supervision record exists, with no manual re-arm. The daemon scans no other directory: if you have started a supervisor with a custom `--state-dir`, check and re-arm that supervisor by hand.

A `Working` ticket assigned to the caller without a local pipeline claim appears as `another runner appears active`. Check the other runner before enabling this one. This check is a diagnostic heuristic.

If pickup stalls, read the failed or unverified prerequisite in `cenci autonomy status`. Fix the named prerequisite and rerun status. Shared planning and merge policy changes go through a PR on the actual default branch. A repo whose local mode is `eligible-automerge` reports `not ready (policy not on default branch)` in `cenci autonomy status` until its `automerge` policy block is merged to the default branch. A merged block that babysit rejects as malformed or over its `maxSize` bound reports `not ready (<babysit's reason>)` instead, for example `automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)`. Dispatch fetches at the start of a pass and fast-forwards the default checkout when safe. A behind PR gets a bounded, head-pinned update and must pass checks on its updated head. Selecting **off** suspends new automated work for this repo on this host.

### Herdr Core state

`cenci autonomy status` prints one `core:` line with the state of Herdr Core on this host, the reason and the next action; `--json` carries the same text as the `core` check. The tested version is 0.1.23. The older of the installed `herdr-core --version` and the running Core's own version decides. The check never starts Core and runs no tmux command.

| State | When | Holds automated work | Next action |
| --- | --- | --- | --- |
| `unavailable` | `herdr-core` is not on PATH | yes | install Herdr Core |
| `unavailable` | no Core is running | yes | `herdr-core server start` |
| `unavailable` | Core does not answer, or its socket address or path is unusable | yes | `herdr-core server status` |
| `unavailable` | another account owns the Core socket | yes | run cenci as the account that owns Herdr Core |
| `unverified` | the version is older than 0.1.23, a pre-release or unreadable | yes | `herdr-core update --version 0.1.23` |
| `unverified` | the version is newer than 0.1.23 | no | no action needed |
| `ready` | the version is 0.1.23 | no | no action needed |

If the hold remains after the update (a pre-release build of 0.1.23 can stay in place), reinstall Herdr Core.

A state that holds work makes the `mode:` line read `not ready (<reason>; next: <action>)`, unless an earlier prerequisite already holds; status still exits 0. `cenci autonomy setup` prints the same `mode:` line. A `ready` Core grants nothing on its own: the local mode, the default-branch policy, the fleet switches and the ticket grants still decide.

Status is read-only and gates no launch. Until [#1681](https://github.com/matteobortolazzo/cenci/issues/1681) moves dispatch to Core, dispatch still launches into the tmux session, so status can report a Core hold while dispatch keeps launching.

### Choose the planning and implementation clients

From an already-enrolled checkout on the host, select Codex to plan and Claude Code to implement:

```sh
cenci autonomy setup --plan-agent codex --implement-agent claude --yes
cenci autonomy status
```

With `--yes` this needs an enrolled repo that already records a valid mode; with none recorded (a legacy entry or an invalid mode) setup exits 2, so pass `--mode` (and `--capacity` or `--agent` as needed).

Update both cenci-watch and the cenci workflow plugin in the environments where
the clients run before enabling split routing. Restart an older host daemon when
setup reports that it does not support stage overrides.

The command leaves the repository's mode, capacity, and fleet switches unchanged. Change either
client independently by passing only its flag, or use `inherit` to clear that stage's override.
With no override, the stage uses the existing client selection, including the base
client set by `--agent`. Status shows the effective clients. The overrides belong to this
host enrollment, not the committed project config. On the host, `/cenci:configure`
offers both choices during setup, and `/cenci:configure --all` lets you revisit them.
In a sandbox, configure prints the host command instead.

For a direct Lazyboards Implement launch, Codex runs `$cenci:implement <id>`
in Default mode. On a fresh ticket the repository's lean setting and the
attended override determine how it plans. Eligible lean work can continue
in the same session. A held plan still needs human review. Explicit Plan mode
stays read-only and retains the separate persist and apply handoff.

Dispatch uses the planning client for new plans, stale replans, and drafts resumed
after an authorized answer. It uses the implementation client to pick up completed
plans. To have Codex pick them up, select `--implement-agent codex` in the
setup command above. This also works with a Codex planner. A base-only
`--agent codex` enrollment without stage overrides retains its existing
unattended hold. Adding a stage override removes that hold across dispatch
and babysit, so check the enrollment's mode before enabling it.
Codex requires a current authorization for the exact saved bytes even when
recovering after execution started. Review a changed or legacy plan before
releasing it with `cenci dispatch approve <id>`.
If an explicitly selected client cannot run its stage, dispatch reports the
problem without silently switching clients. With Codex planning and Claude Code
implementation, the existing lean and unattended policy still decides when Codex
can authorize a plan. Once authorized, Codex makes the saved plan ready and stops.
Claude Code picks up that plan without a new approval prompt. An outstanding review
hold or a changed plan still blocks automatic implementation.

Client selection grants no merge permission. The local mode, fleet switch, ticket
grant, repository policy, and existing PR checks still decide whether the PR can
automerge. Split-client routing and policy gates are tested with simulated dispatch.
Installed, native Codex acceptance is tracked in [#1196](https://github.com/matteobortolazzo/cenci/issues/1196).

## Independent controls

Each control is independently reversible. Refinement applies automatically once
its questions and checks are complete; automatic planning and merging require
their own opt-ins.

| Control | Where | Default | What it removes |
|---|---|---|---|
| `planning.autonomy: "lean"` | repo `.cenci/config.json` (committed) | `"interactive"` | The **plan-review gate**. An eligible plan with no escalations approves itself. In a split workflow the selected implementer picks up the saved plan. |
| `dispatch.planRefined: true` | `~/.config/cenci/config.json` | `false` | The **manual planning launch**. `cenci dispatch` by itself starts planning sessions for `Refined` tickets and re-plans stale plans whose authorization releases them. |
| `automerge` policy block | repo `.cenci/config.json` (committed) | absent = deny | Nothing on its own — it *defines* the risk envelope automerge is allowed to act inside. |
| `automerge.enabled: true` | `~/.config/cenci/config.json` | `false` | The **merge gate**. `cenci babysit` merges the PR itself once every condition holds. |
| `planning.attended: true` | `~/.config/cenci/config.json` | `false` | The **override on lean planning, per machine**, for when a human is at the keyboard right now and could just answer a clarifying question. `cenci dispatch` stops picking lean repos up for unattended planning here, and a planning session you launch yourself in a `"lean"` repo plans *interactively* — it asks you instead of posting the question to the ticket, and stops for plan review instead of self-approving. |
| `dispatch.repos[].stopQuestions: "pane"` | `~/.config/cenci/config.json` | `"ticket"` | Answer a lean planning stop question in the session's own tmux pane instead of waiting for the next dispatch pass. A dispatched Claude planning session asks the question in its own pane and finishes the plan in the same session, instead of stopping on the ticket as `Input Needed`. It narrows no autonomy and grants none: see [Pane questions](#pane-questions). |
| `refinement.autonomy: "lean"` | repo `.cenci/config.json` (committed) | `"interactive"` | Reduces refinement questions using grounded decisions. Unresolved consequential questions still block applying the proposal. |
| `refinement.confirmBeforeApply` | repo `.cenci/config.json` (committed) | `false` | Set `true` to restore a final proposal review. Missing or `false` applies after questions and validation; an invalid value requires review and prints a notice. |
| `refinement.automerge` | repo `.cenci/config.json` (committed) | `"off"` | Set `"eligible"` to allow refinement to grant `automerge:ok` to individually eligible tickets. Missing or invalid values withhold the grant. |

`/cenci:configure` offers each choice independently. Existing refinement settings
do not hide the new leaf settings on a delta run; `--all` reopens recorded choices.
On the host, configure offers the fleet planning, attended, and automerge controls
through their CLI commands. In a sandbox, it reports the host commands to run;
changing the container's config would not change the host daemon.

For example, `planning.autonomy: "interactive"` and
`refinement.automerge: "eligible"` allow reviewed plans with eligible automatic
merges, once the merge policy and fleet switch are enabled. Conversely,
`planning.autonomy: "lean"` and `refinement.automerge: "off"` allow automatic
planning while refinement withholds merge grants. `planning.attended` affects
planning only. Neither planning mode nor final refinement review grants automerge.

When an issue or milestone delegation includes publishing refinements,
an explicit `refinement.confirmBeforeApply: false` also enables
[Default-mode Codex refinement](../flow/skills/orchestrate/references/coordinate.md#delegated-codex-refinement).
The assigned worker saves, verifies and applies the proposal in one tab.
Milestone delivery includes routine publication. The coordinator records a
separate launch grant per issue, revokes it on withdrawal, and can transfer
verified prior work without obtaining or reusing an attended approval.
Revisions preserve earlier evidence and existing GitHub writes. Human-only
decisions and explicit limits still take precedence.
Leaving the setting out keeps the attended Codex handoff. Explicit Plan mode
stays read-only. Consequential decisions and implementation approvals keep
their own gates.

Planning, refinement and merge policy belong to the repository.
Refinement settings are read from the local checkout and have no fleet counterpart.
Planning pickup and automerge each have a fleet-wide kill switch on your machine: they can only ever
*permit* what a repo already opted into, never grant it. Turning on `planRefined`
fleet-wide does nothing to a repo that hasn't committed `planning.autonomy: "lean"`.
Attended planning is fleet-wide too, but runs the other direction: it can only ever *narrow*
what a repo already opted into (turning `"lean"` into a denial on this machine),
never grant lean to a repo that hasn't committed it, and never mask a distinct
reason a repo was already denied for (missing/malformed config, an unreadable
probe, an unconfirmed fetch each keep their own reason). It narrows in two places
for the same reason — dispatch stops starting unattended planning sessions here, and
a planning session that does run treats the repo as `"interactive"`; see
[The attended override](#the-attended-override) below.

## What the loop looks like

Before refinement writes implementation tickets, an independent planner inventories the minimum
work, including registration/guard paths, generated assets, tests and docs. Refinement reconciles
unique paths and supported upper estimates and re-cuts infeasible partitions before any writes.
A later sizing disagreement uses that evidence; missing legacy evidence is reconstructed during
planning, and unrequested expansion is removed. A human may explicitly accept a corrected L
estimate of unchanged original-M requirements, including required work omitted from the estimate,
with a reason to keep one PR. Splitting need not be impossible. The original ticket remains M;
`### Size Acceptance` in the plan and PR carries the actual approval, target, unchanged scope,
supported estimate/delta, rationale and exclusive M-bounded lanes. Full founder review remains
required. Over-L work, missing evidence and uncovered requirements still stop; unattended runs
cannot infer acceptance. Prior approval is reused while the re-measured work stays inside the
accepted bound (**Reuse within the accepted bound**). See [the correction policy](../flow/docs/ticket-sizing.md#accepted-m-to-l-estimate-correction).

Lean planning retains unresolved evidence and settled answers in its awaiting-input draft and
question; it does not automatically re-refine or create more children, and no ticket reply
starts refinement either. Refine now is interactive-only: in interactive ticket runs,
selecting **Refine now** immediately executes the current client's refinement procedure in the
same session. It carries the child and parent, named target, current sibling partition/coverage,
evidence, dependencies and Q&A; a split child's target is its parent. Reconcile existing siblings
before creating children to avoid duplicate work, retaining normal ownership, confirmation and
split-depth checks. If invocation is genuinely unavailable, immediately return one self-contained,
copyable client-native prompt containing that target and sanitized packet. This choice authorizes
refinement only and does not start implementation automatically. In an
interactive [orchestrated run](../flow/README.md#temporary-workflow-coordinator),
the coordinator can make that choice for the verified target under
[Delegated sizing choices](../flow/docs/ticket-sizing.md#delegated-sizing-choices).
Unattended dispatch, including pane questions, keeps its existing rules.

A sizing/split stop removes `Working` from the original ticket or child before either stopping
or handing off to **Refine now**; assignees and unrelated labels remain unchanged. Unattended
stops use the existing `Input Needed` path instead of leaving `Working`. Explicit client Plan
mode skips forbidden issue writes and reports the pending cleanup; ticketless runs have no issue
to update. An accepted correction that continues implementation retains `Working`.

```
  ┌─ you: /cenci:refine 42 ──────────────────────────────────────┐
  │   ticket scoped, acceptance criteria written                 │
  │   questions resolved → validate → apply                     │
  │   refinement.automerge → per-ticket automerge:ok verdict     │
  └──────────────────────────────┬───────────────────────────────┘
                                 │  label: Refined
                                 ▼
             cenci dispatch  ──── planning pickup ────▶  plan written
              (fleet pickup)                              (lean plan:
                                 │                        self-approved)
                                 │  label: Planned + Working
                                 ▼
                         implementation runs ───▶ tests, review agents, PR
                                 │
                                 │  label: In Review
                                 ▼
                        cenci babysit supervises
                        CI green? feedback clear?
                                 │
                                 │  fleet + policy + automerge:ok
                                 ▼
                              squash merge ───▶ label: Implemented
                                 │
                                 │  merged PR shifts shared files
                                 ▼
                    the next ticket's plan goes stale ───▶ auto re-plan
                                 │                          (fleet pickup)
                                 └────────▶ and around again
```

The re-plan step is what makes it a *loop* rather than a one-shot: after a dependency
merges, a sibling plan written against the old tree is detected as stale and
re-planned automatically instead of being skipped as unusable, unless that plan is held,
or is changed or unrecorded below `plan_approved`.

Two off-ramps exist and both are normal:

- **`Input Needed`** — planning hit one of three stop classes (security-sensitive,
  destructive/irreversible, scope blowup), where scope blowup means a real split
  recommendation; a unique grounded resolution is still auto-adopted silently (the
  resolution being fixed by a project doc or a checkable codebase/package fact), and
  contradictions and product ambiguities the planner can justify from the repo are decided
  and flagged rather than asked (see [Planner decisions](#1-let-plans-approve-themselves));
  they still stop when the contradiction makes an acceptance criterion unsatisfiable or
  changes its literal text, or when no option can be justified from the repo, except an
  evidence-only contradiction (one that keeps the criterion's observable outcome and replaces
  only how it is proved), which is decided and flagged like any other decision.
  It writes a draft plan, posts the question on the ticket, and stops
  — unless attended mode is on for this machine, in which case planning asks you directly instead
  (see [The attended override](#the-attended-override)), or, for a repo with
  `stopQuestions: "pane"`, asks in the dispatched session's own pane
  (see [Pane questions](#pane-questions)).
  The posted question opens with a cenci banner telling you that replying on the ticket
  is what resumes the run. Answer on the ticket and dispatch resumes it on its next pass
  — no manual re-run. The stopped run's window stays open at its prompt until you close it
  or window cleanup closes it once the ticket is finished; its dispatch slot is freed on
  the next dispatch pass, so the answered ticket is resumed rather than refused as `worker
  already reserved`. (A review-stage or publish-stage stop is the exception: see
  [What still stops the machine](#what-still-stops-the-machine). So is an unattended gate stop.)
- **A held merge** — babysit logs exactly why and retries next tick. Merge by hand any
  time; babysit never fights you for it.

## Manual setup and individual controls

### 0. Get dispatch working manually first

Autonomy is an amplifier, not a starting point. Before enabling anything below,
confirm an ordinary dispatch pickup works: enroll the repo, leave the loop off, and
run one pass by hand against a ticket that already has an approved plan.

```bash
cenci dispatch enroll                # from inside the repo
cenci dispatch status
cenci dispatch                       # one-off pass, fleet-wide
```

`enroll` detects the repo and directory but cannot guess where its windows should
spawn: set that repo's `repos[].session` to an existing tmux session name in
`~/.config/cenci/config.json` (enroll prints a reminder). A repo with no session, or
one naming a session that doesn't exist, is skipped for the whole pass.

If a `Planned` ticket still isn't picked up, fix that first — every switch below runs
through the same gate chain (assignee, dependencies, capacity, budget, quiet hours).

### 1. Let plans approve themselves

In the repo's committed `.cenci/config.json`:

```json
{
  "planning": { "autonomy": "lean" }
}
```

Any value other than the exact string `"lean"` — including a missing block — means
`"interactive"`: repo-supported choices are resolved and recorded, remaining consequential
or unresolved questions use the question tool, and the plan stops for human review.
Both modes use the same grounding and recommendation threshold; neither fills a
question quota. Interactive planning records its resolutions as `auto-adopted:`
answers (with rationale and the alternative for judgment calls), not lean decision
notifications. Refinement follows the same minimal-question approach in both modes
and applies after questions and checks complete. Set
`refinement.confirmBeforeApply: true` to request a final review before writing.

`/cenci:configure` offers `planning.autonomy` on a delta run when the key is absent
and has not been offered before, defaulting to `interactive`; `/cenci:configure --all`
re-offers it with the committed value pre-selected.

**Commit and push this to the repository's default branch** (`main`, `master`, `trunk`,
...; its name comes from the remote repository metadata, never from local `origin/HEAD`).
On each pass dispatch runs `git fetch`, then reads it from the
`refs/remotes/origin/<default>` commit it has confirmed against the remote's current
default-branch tip (`git ls-remote origin refs/heads/<default>`), never from your working
tree and never from local `HEAD`. An unpushed local edit grants nothing; a revocation
pushed to the default branch takes effect on the next pass. A default branch that was
deleted or renamed on the remote, or whose tip dispatch cannot confirm, denies unattended
planning for that pass (`fetch_unconfirmed`, retryable) instead of trusting a stale local
copy.

A plan approved this way says so. Its front matter carries `approval: lean`, and the
plan comment posted to the ticket opens with the auto-approved banner instead of the
ordinary one:

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning — auto-approved, no human review).
```

Other paths reach a plan without human review and are labelled distinctly:
`approval: trivial` (triage judged the ticket trivial and skipped planning entirely),
`approval: lean-resumed` (planning escalated, you answered the questions on the
ticket, and the plan those answers produced was never shown to you; before it is
recorded, the two deterministic backstops, the sensitive-path check and the
destructive-operation check, run over it, and a plan matching either is held as
`pending-human` instead — see [A resumed plan gets the same backstops](#what-still-stops-the-machine)),
and `approval: lean-decided` (the plan carries at least one planner decision, and its plan comment names them).
`approval: pending-human` is a plan saved for you to review: planning stopped short of
self-approval (a sensitive path, a destructive-operation signal, an unresolved Open Question, or an attended session),
and the plan is held until you release it. A recorded cause is one or more of
eight codes: `sensitive-path` (a listed path matches the sensitive-path set),
`destructive-signal` (a destructive-operation signal, or a required heading that is
missing, duplicated or inside an unclosed fence), `open-question` (an unresolved Open
Question), `size` (the Split Gate size rule), `attended` (an attended session overrode a
lean repo), `interactive` (the repo's planning autonomy is `interactive`), `escalated`
(planning escalated this session, or the plan is still an `awaiting-input` draft) and
`inconclusive` (the verdict could not be computed or trusted, so it failed closed).
The computed verdict records every condition that failed, not only the first; a hold the
session already knows (`interactive`, `attended`, `escalated`) records that one code. Ticket
and comment text never selects a hold code, whatever words it contains. A session-recorded
hold that still has no reason after one re-check of its conditions stays held, with no
`holdReason` key and no `Held for review:` line. The two backstops,
`sensitive-path` and `destructive-signal`, apply to fresh plans, resumed plans and plans
finalized from a pane answer alike. A held plan's comment keeps the ordinary banner and
adds a `Held for review:` line under it naming each condition and its matches, and its
front matter carries `holdReason: <code>[,<code>...]`.
`approval: human` is still read on old plans but is no longer written by any path.
Plans written before this key existed carry none — that means unrecorded, not unapproved.

**A held plan never launches by itself.** Front matter is only a label: the hold lives
in `.cenci/pipeline/<id>.json` as an `authorization` record bound to the SHA-256 of the
plan file's exact bytes. A plan saved for review records `held`, even when its front
matter reads `approval: lean-decided` (the value the self-approving path writes too).
The record also carries why it was held: an optional `reason` on the `held` record, a list
of up to eight conditions drawn from the eight codes above, each with the paths or
headings that matched for the two pattern conditions (at most 20 stored per condition,
with the number dropped kept as `omitted`). It holds only condition codes, built-in
pattern literals, the literal `security.sensitivePaths` (never your configured glob),
heading literals and repo-relative paths. It is not part of the plan's hash.
Every dispatch pass skips the plan with `awaiting human plan review (<reason>)`, launching
nothing and editing no label. `<reason>` lists the condition codes, then at most three
matches as `<location> [<pattern>]`, then `+<n> more`; for example
`skip: awaiting human plan review (sensitive-path, open-question: src/auth/x.go [*auth*], src/auth/y.go [*auth*], db/migrations/001.sql [*migrat*], +2 more)`.
A plan held before the reason was recorded, or a new hold saved without a reason, reads
`skip: awaiting human plan review (reason unrecorded)`: it is still held, and
`cenci dispatch approve` still releases it. Read the plan, then release exactly those bytes:

```bash
cenci dispatch approve <id>
# hold reason: sensitive-path (src/auth/x.go [*auth*], db/migrations/001.sql [*migrat*]); open-question
# approved #<id>: .plans/<id>-<slug>.md (sha256 <first 12 hex>)
```

The `hold reason:` line lists every stored condition and match, plus `+<n> omitted` for
dropped ones, so you read why the plan was held before it is released; a hold with no
recorded reason prints `hold reason: reason unrecorded`, and releasing a plan that was not
held prints no `hold reason:` line. The next pass launches it, unless the ticket still carries `Input Needed`:
then dispatch relaunches nothing, so re-run `/cenci:implement <id>` attended (the command prints a note saying so).
If the plan file changes after you approve it, the next pass
skips it with `plan changed since approval` until you approve it again. Launching
`/cenci:implement .plans/<file>` yourself releases it too: that attended run records
the same approval. `cenci dispatch approve` refuses to run in an unattended session,
and nothing posted on GitHub (a comment, a label, an answered question) can release a
held plan.

A hold also stops a run that is already past approval. In an unattended session
`cenci pipeline execute <id>` and `cenci pipeline worktree <id>` refuse a held or unreadable
record, for example one a re-plan saved, and name `cenci dispatch approve <id>`. Neither runs
the sensitive-path and destructive-operation checks or compares the plan's hash again, and a
ticket with no record still runs. If the pipeline state file itself cannot be read,
`cenci dispatch approve` cannot load it: run `cenci pipeline reset <id>` first.

These two gates, and the re-check at approval described
[below](#what-still-stops-the-machine), count a session as unattended only when
`CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`. An unset or
malformed `CENCI_ATTENDED` counts as **attended** there. That differs from the verdict
recorded at `plan --authorization`, where an unset variable asks `planning.attended` and any
value other than `1` or `0` is not attended.

When you delegate to `orchestrate`, the coordinator cannot approve a plan
by typing an attended Claude command. Review the current file yourself and
run `cenci dispatch approve <id>` to release a hold. The coordinator checks
the recorded approval against the plan's SHA-256 at handoff and again before
execution. An edited plan needs a fresh review. For Codex, keep using the
human checkpoint and apply steps.

**Planner decisions.** In lean mode the planner no longer stops to ask the contradiction
and product-ambiguity questions it can justify from the repo (one option, with a rationale
citing the ticket, the codebase, or project docs); it decides them and tells you. The
notification is one comment on the ticket listing each decided question, the option chosen,
and the alternative (opening with the cenci banner and carrying `<!-- cenci-decision -->`,
posted before the plan is labelled), and the pull request body lists the same decisions
under `## Planner Decisions`. The plan comment opens with a third banner naming the
decisions instead of the auto-approved one:

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning — with planner decisions; see the decision comment, overrule on the PR).
```

Overruling happens on the pull request: to overrule a decision, comment on the pull request
this run opens. An ordinary PR comment (one in the pull request's conversation, by a non-bot
author, not opening with the cenci banner) holds automerge until a nonce-bound review receipt
or `cenci babysit resolve` records it addressed: babysit launches one finite review worker
for it, and launching, exiting or pushing never clears the hold by itself; a reply left only
on the ticket is not acted on. The unattended worker only acts on feedback from authors with
write access, and the supervisor enforces that itself: it withholds the launch when every
pending item is from an author without write access, so that comment still holds automerge but
is left for a write-access human to handle and `cenci babysit resolve`; and after a launch that
carried such input leaves the PR head moved, it holds the PR for a human until `cenci babysit
resolve <pr> head:<sha>` names the new head. A
failed decision comment does not hold back the run — the pull request body is the durable
notice. Security-sensitive, destructive/irreversible, and scope-blowup questions are never
decided, and neither is a contradiction that would make an acceptance criterion
unsatisfiable or change its text, unless it is an evidence-only contradiction.

An **evidence-only contradiction** is decided and flagged rather than asked only when all
four conditions hold: (1) the criterion's observable outcome is unchanged by the resolution;
(2) the resolution replaces only how the outcome is proved (which test, which command, which
artifact) or corrects a factual reference (a name, a path, a date that has passed); (3) the
planner cites the repository fact that makes the original evidence impossible; and (4) the
criterion is not security-sensitive, destructive or a scope change. A unit suite that cannot
observe a database lookup, a "passes unchanged" test the change must touch, a string absent
from a generated document, a status code the test host cannot produce and a date already in
the past are the shapes it covers. It is always recorded as a `decided:` entry in lean mode
(never a silent `auto-adopted:` one, even when the replacement is unique), posted through the
decision comment and `## Planner Decisions`, listing the quoted criterion, the
replacement evidence and the cited fact. The criterion's text in the ticket is never edited,
and the acceptance review grades the criterion against the substituted evidence (its Proof
cell starts with `decided-evidence:`). Doubt about whether the outcome is unchanged, a
criterion on a sensitive path, an exact status code or string turning into a different value,
and a date that is not before the HEAD commit date all still stop. A plan carrying an
evidence entry is persisted as `approval: lean-decided`, and the existing overrule path
applies to it unchanged: a comment on the pull request holds automerge.

On automerge, there is no extra automerge hold: a `lean-decided` ticket carrying `automerge:ok` merges like any other, and
babysit's pre-merge feedback recheck still catches an overruling PR comment posted before the
merge; after a merge, overruling means a revert or a follow-up ticket.

#### The attended override

`planning.autonomy: "lean"` is a property of the repo, not of whoever is sitting in
front of it. When you launch `/cenci:implement` yourself, being asked a question and
answering it in one turn beats having it posted to the ticket and picked up a pass
later. `cenci planning attended on` says so, fleet-wide on this machine:

```bash
cenci planning attended on             # or: off
cenci planning attended status --json  # {"attended":true,...}
```

With it on, a planning session in a `"lean"` repo behaves as `"interactive"`:

- a clarifying question is asked directly instead of being posted to the ticket — no
  `Input Needed` label, no `awaiting-input` draft, and no waiting for the next dispatch pass;
- a plan with no escalations is **not** self-approved: it is saved, the session stops for
  you to read it, and its front matter records `approval: pending-human`, not `approval: lean`;
- supported contradiction and product-ambiguity choices are recorded as `auto-adopted:` answers for plan review; only consequential or unresolved questions are asked in the session. The planner emits no `decided:` entry and the fresh plan never records `approval: lean-decided`.

Attended mode can suspend lean planning on this host. Only the repository can opt in to lean planning.
An `"interactive"` repo is unaffected — attended mode gives it nothing it did not already
have. The trivial fast path (which never consults autonomy) and a draft resumed after an
earlier unattended escalation (still `approval: lean-resumed`) are unaffected too.

The override reaches the review stage and the publish stage as well, through the origin marker that travels with `CENCI_ATTENDED`. An attended session is asked a review-stage gate or a publish-stage push or PR-create failure in the pane, and so is a human sandbox session with `planning.attended` off: a human sandbox session with origin `host-config` is still asked in the pane. Any other `CENCI_ATTENDED=0` session (origin `config-unreadable` included) never is: it takes the ticket-posted stop under [What still stops the machine](#what-still-stops-the-machine), whatever the repo's `planning.autonomy`. The same test drives the unattended gate stop, which covers the implement run's other menu gates.

**In the sandbox.** The host's `~/.config/cenci/config.json` is invisible inside a `cenci
sandbox` container, so the flag is forwarded at exec time as `CENCI_ATTENDED=1` or
`CENCI_ATTENDED=0` — always explicitly, never "unset means off". Toggling it on the host
takes effect on the next `cenci open`, with no container rebuild. Sessions `cenci
dispatch` launches are pinned to `CENCI_ATTENDED=0` whatever the host flag says, and so
are the sessions `cenci babysit` launches: a detached tmux window must never stall on a
question nobody is there to answer.

**The resolution order** a planning session follows, first match wins:

1. `CENCI_ATTENDED=1` → attended; plan interactively.
2. `CENCI_ATTENDED=0` → use the repo's `planning.autonomy` as-is.
3. Variable absent (an ordinary host run) → `cenci planning attended status --json`, read its `attended` field.
4. Anything else, including a failed or unparseable query → use the repo's `planning.autonomy`, and say so in one line.

Nothing reads `~/.config/cenci/config.json` directly — the flag is only ever resolved
through the `cenci` binary or the forwarded variable.

#### Pane questions

A dispatched lean session that hits a stop question normally posts it on the ticket and
stops, and you answer on the ticket a dispatch pass later. If you would rather answer it
where the session is running, opt the repo in on this machine:

```jsonc
// ~/.config/cenci/config.json — your machine's fleet config, not the repo's
{
  "dispatch": {
    "repos": [
      { "repo": "owner/name", "dir": "/path/to/checkout", "session": "cenci", "stopQuestions": "pane" }
    ]
  }
}
```

`dispatch.repos[].stopQuestions` in `~/.config/cenci/config.json` takes `"pane"` or `"ticket"`.
An absent key or `null` means `"ticket"`; any other value is a config error that skips the pass.
For a `"pane"` repo, every Claude session `cenci dispatch` launches carries `CENCI_STOP_QUESTIONS=pane` beside `CENCI_ATTENDED=0`, and the sandbox launcher forwards it into the session. Codex launches never carry it.
A session honors `pane` only beside that unattended pin (`CENCI_ATTENDED` exactly `0` and an origin other than `host-config`); without it the value is ignored with one line and the question goes to the ticket as usual.

What a pane-mode session does with a stop question:

1. It writes the same `awaiting-input` draft and posts the same question comment on the
   ticket as the ticket path does, with one extra banner line: "This question is also open
   in the run's terminal session. A reply here is used only if that session ends without
   an answer." It does not apply `Input Needed` and it keeps `Working`.
2. Then the session asks it with `AskUserQuestion` in its own tmux pane, records your answer as a `cenci-pane-answer` comment on the ticket, finishes the plan in the same session and continues to implementation, with no new dispatch pass.

A plan with no stop question is unaffected: it still self-approves and proceeds exactly as lean planning does today.
The plan is recorded `lean-resumed` or `lean-decided`, never `human`, and pane mode never makes the session attended.
The `cenci-pane-answer` comment is an audit record carrying the questions and your chosen answers; it is never read as a reply.
A reply posted on the ticket while the session waits is not applied: the pane answer wins, and the audit comment says so.
The session re-checks that its draft is still the one the ticket is waiting on before it posts the audit comment, and the audit comment itself says that if the session stops before it finalizes the plan, the answer may already be recorded in the ticket body's `### Decisions` but no plan uses it, so it must be repeated on the ticket.
A sizing question in the pane offers the same replies as on the ticket: `Proceed as a single PR` and `Stop` for an ordinary soft gate, `Accept corrected L — keep the original scope` and `Stop` for an eligible original-M correction, and never a refine option. A genuine hard stop asks nothing in the pane: its parked notice goes on the ticket and sets `Input Needed`, exactly as without pane mode.
A pane answer cannot accept a corrected L estimate: choosing the accept or stop option of a sizing question, or typing any other answer to it, a request to refine included, posts the audit comment (best effort, like every audit comment), restores `Input Needed` and stops with the recovery packet, so acceptance still needs a verified answer on the ticket and refinement is a `/cenci:refine <target>` you run yourself. Only an ordinary within-bound soft gate's `Proceed as a single PR` continues.
The ticket, the plan and the planner record only the identifier-level part of a free-text answer: file contents, configuration or environment values, credentials, tokens and raw command output are dropped before anything is posted, written or handed to the planner, and a value-shaped token such as a `key=value` pair, a hex or base64-looking string or a URL carrying credentials is dropped whole, never paraphrased. The raw answer is handed to no writer and no planner, and for the rest of the session, implementation and the pull request included, it is never quoted, summarized or passed on to a subagent, commit message, pull request or comment; only the plan's filtered form is used.
Each answer the session adds to the ticket body's `### Decisions` ends with `(answered in the run's terminal session)`, so it is never mistaken for an answer that passed the ticket path's author-association and write-permission checks.
A failed audit comment does not stop the run; the answer is kept in the plan's `## Q&A from Planning` and the PR body names the failure.

If the session ends before you answer, the question is still on the ticket: dispatch restores `Input Needed` and resumes the run from your reply there, exactly as it does without pane mode.
The same holds when the session stops after you answered in the pane but before it finalized the plan (a failed check or write): before it finalized the plan, no plan uses that pane answer, and its filtered form may already be recorded in the ticket body's `### Decisions`, so repeat the answer as a reply on the ticket; the `cenci-pane-answer` comment is never read as that reply, and the stop report says so.
When a later round of questions stops the session, the stop report also says an earlier round's filtered answers may already be recorded in `### Decisions`.
When you repeat an answer, check `### Decisions`: a retry inside the same session appends an identical entry, which is skipped, but a reply on the ticket with a different answer to the same question may add a second entry beside the pane-sourced one (marked `(answered in the run's terminal session)`). Edit `### Decisions` if the recorded entries are not the answer you mean. The marker is a provenance note that also keeps the entry out of reuse: a pane-marked entry carries no `(answer comment <id>)` suffix and is never adopted across tickets by a sibling's or parent's planning run (see [Planning reuses a decision from a parent or sibling](#what-still-stops-the-machine)). Nothing else downstream treats a marked entry differently from any other.
If the session's `plan` authorization call fails after the plan is written, no authorization is recorded and the reconciler does not recover it: dispatch holds the plan (`plan authorization unrecorded`) until you re-run `/cenci:implement <ticket>` attended or approve it with `cenci dispatch approve <ticket>`, and the stop report says so.
If the session finalizes the plan but its `Planned` label call then fails, it stops with `Working` still applied and the plan finalized and authorized; the reconciler heals the label, so nothing needs repeating.

A waiting pane question counts as a session that needs input, so at the default `dispatch.needInputThreshold` of `1` every new pickup skips with `need-input pause`; raising `dispatch.needInputThreshold` lets pickups continue while it waits.
The waiting session also keeps its concurrency slot until it is answered or closed, so a pickup beyond `dispatch.concurrencyCap` still skips with `concurrency cap reached`: it keeps `Working` and carries no `Input Needed`, so the next-pass slot release for a worker whose run is over does not apply to it until a stop restores `Input Needed`.
There is no timeout: an unanswered pane question waits until it is answered or its window is closed with `cenci close <ticket>`.

**Trust boundary.** Anyone who can type into this machine's tmux pane answers the question, whatever the stop class, security-sensitive questions included. While the session is alive, nothing posted on GitHub can answer it.

Pane mode covers Phase 1 planning stop questions only: Phase 9 rebase-conflict questions, review-stage stops and sessions `cenci babysit` launches keep their existing paths.

### 2. Let dispatch start planning sessions

In `~/.config/cenci/config.json`:

```jsonc
// ~/.config/cenci/config.json — your machine's fleet config, not the repo's
{
  "dispatch": {
    "planRefined": true,
    "planStalenessTolerance": 5,
    "concurrencyCap": 3,
    // Opt-in: N dispatch launches per local calendar day, persisted across restarts.
    // Omit it (or write "off") for no daily limit; 0 pauses every dispatch.
    // "dailyQuota": 20,
    "quietHours": { "startHour": 22, "endHour": 7 }
  }
}
```

Launch capacity is controlled by `dispatch.concurrencyCap`, not by token usage: one
machine-wide limit on running workers that covers planning, implementation and every
automated babysit repair (CI repair, merge repair, review), shared by every dispatch pass
and babysit supervisor on the host. An optional `dispatch.repos[].concurrencyCap` sets a
lower limit for one repository. An optional `dispatch.repairReserve` (an integer, default 0,
below the cap) keeps that many of the machine slots free for babysit repairs, so a red or
conflicting PR is not starved by long implement runs: a new planning or implementation
launch is skipped with `capacity reserved for repairs` unless it leaves the reserve free,
while a repair still needs only one free slot under the cap. Running repairs count toward the
cap, and the reserve never stops a worker that is already running. `cenci dispatch status`
and `cenci autonomy status` then print `, <K> reserved for repairs` after the slot count. A
worker whose run is over for now, an `In Review` PR
handed to babysit or an `Input Needed` stop, leaves its window open at its prompt until a
human closes it, or window cleanup closes it once the ticket is finished; its slot is freed
on the next dispatch pass, and a window you later type into counts as a running worker
again. `dailyQuota` is off unless you set it. Its
count is in `daily-quota.json` until the first launch that uses it, and in `ledger.json`
after that, both under `$XDG_STATE_HOME/cenci/capacity/`. An unreadable count blocks
dispatch: before the import, remove `daily-quota.json` by hand (today's count restarts at
0); an unreadable `ledger.json` is recovered as the watch README's admission ledger section
says (see the `dailyQuota` row in [the watch README](../watch/README.md#configuration)). Token limits
(`agentLimits`, `agentBudgetFloors`) are local estimates of your own usage, never the
provider's entitlement, and a skip from them reads `estimated token budget exhausted`.

The switch itself doesn't need hand-editing:

```bash
cenci dispatch plan-refined on       # or: off
cenci dispatch plan-refined status   # fleet flag + this repo's autonomy (tracking ref as of the last fetch, unconfirmed) + combined verdict
```

writes `planRefined` with an atomic, key-preserving update (creating the file if
it doesn't exist yet); the tuning fields above (`planStalenessTolerance`, caps,
quiet hours) remain hand-edited.

`planRefined` turns two terminal skips into work: a `Refined` ticket with no plan
file becomes a planning pickup, and a `Planned` ticket whose plan has fallen more
than `planStalenessTolerance` commits behind becomes an autonomous re-plan. With or without split clients,
a stale plan needs a matching non-held authorization before dispatch re-plans it. A held plan, or
one changed or unrecorded below `plan_approved`, reads `plan stale, re-plan blocked: <reason>` and
waits for you (an attended re-run or `cenci dispatch approve <id>`).

> **Trust boundary.** A planning pickup consumes the ticket body and comments as its
> primary input, so dispatch holds a planning pickup or autonomous re-plan unless the
> issue author and every commenter currently hold `write` or `admin` on the repo
> (bots never count). The check is re-resolved every pass, with nothing carried over,
> and a held ticket reads `planning held: ...` (a held re-plan reads `plan stale,
> re-plan blocked: planning held: ...`). To release a held ticket, delete the
> untrusted comment (the next pass releases it), grant the author or commenter
> `write` access, or plan the ticket attended (`/cenci:implement <id>` in an attended
> session). **Not covered:** a comment posted between the gate and the launched
> session's own read of the ticket is not caught (a time-of-check/time-of-use window);
> closing it needs flow-side filtering inside the session. Still, do not enable
> `planRefined` for a repo that accepts issues from untrusted parties. (The
> `Input Needed` resume path has its own, unchanged rule: the replying author must
> currently hold `admin` or `write`, re-resolved every pass, and a trusted gate stop
> ends that resume. Ordinary `Planned` pickup and every autonomous re-plan also carry
> the plan-authorization hold.) Details:
> [watch's dispatch-reconcile rules](../watch/docs/dispatch-reconcile.md#planning-trust-gate-847).

> **Attended mode.** When you're sitting at this machine's keyboard and
> could just answer a clarifying question yourself, `cenci planning attended on`
> suppresses unattended planning pickups/re-plans for lean repos here — narrowing
> only, per machine: it never grants lean to a repo that hasn't committed it, and a
> repo whose commit was already denied for another reason keeps that reason. `cenci
> planning attended status` shows the fleet flag, this repo's autonomy (the
> tracking-ref value as of the last fetch, not confirmed against the remote, so it
> can lag the dispatch gate), `dispatch.planRefined`, and the same combined
> verdict `dispatch plan-refined status` prints — the two commands can never disagree. It also changes how
> a planning session that *does* run behaves; see [The attended override](#the-attended-override).

### 3. Declare what a merge is allowed to touch

In the repo's committed `.cenci/config.json`. This block is **deny-by-default**:
absent, unreadable, or malformed means no PR merges, and there are no built-in
fallback thresholds.

```json
{
  "automerge": {
    "protectedPaths": [
      "*.github/workflows/*",
      "*install.sh",
      "*/security/*"
    ],
    "maxChangedFiles": 25,
    "maxDiffLines": 800,
    "maxSize": "M",
    "mergeMethod": "squash"
  }
}
```

- `maxChangedFiles` and `maxDiffLines` are **required** whenever the block exists.
  Missing or non-positive makes the whole block malformed, which denies. They must also
  sit at or below the bound of the block's own `maxSize` in the ticket-size table
  (`flow/docs/ticket-sizing.md`): S is `10` files / `400` lines, M is `30` files /
  `2,000` lines. A block whose caps exceed that bound is malformed and holds with a
  reason naming `flow/docs/ticket-sizing.md`. Repos that raised their caps above S
  without setting `maxSize` are denied, not grandfathered. The example above is valid
  because it opts in to `M`.
- `maxSize` is optional and is exactly `"S"` or `"M"`: **`S` is the default** (an absent
  key means `S`), **`M` is an opt-in**, and **`L` is never automergeable**. Any other
  value, including `"L"`, `null` or a non-string, makes the block malformed
  (`automerge policy malformed`). A PR holds at the `size` stage when a closing ticket's
  `### Size Estimate:` letter exceeds the effective `maxSize`, even when its diff is
  within the caps, and the file and line caps are further tightened to the bound of the
  smallest closing-ticket letter (an S ticket stays within 10 files / 400 lines under an
  `M` opt-in). **Risk statement:** an `M` opt-in merges M PRs with bot review only. The
  founder skim that the sizing table gives M is what the opt-in gives up, and `maxSize:
  "M"` adds no merge condition beyond the existing chain.
- `protectedPaths` are globs where `*` matches any character including `/`,
  case-insensitive. Any changed file matching any pattern denies that PR. A pattern
  ending in `/` with no trailing `*` matches that directory and everything under it
  (e.g. `flow/skills/` protects the whole directory, not a literal-string match).
  A pattern with neither `*` nor a trailing `/` matches that exact path and everything under it
  when it names a directory (e.g. `flow/skills` covers the whole directory, while
  `watch/main.go` still matches only that file, not `watch/main.go.bak`).
  A pattern containing `*` gets no directory extension, because `*` already spans `/`.
  Each pattern is anchored against the **whole repo-relative path from the root**, so
  a bare pattern with no leading `*` (e.g. `install.sh`) only matches a file literally
  at the repo root — prefix with `*` to match anywhere (e.g. `*install.sh`).
- `mergeMethod` is read for compatibility, but only `squash` is ever executed —
  `merge` or `rebase` produces a logged hold, not a merge.
- The block is always read from the **PR's base branch**, so a PR can never widen its
  own policy to approve itself.

In a monorepo, put a block on each `projects[]` entry (a file falls to the entry with
the longest matching `path` prefix, then to the top-level block). When one PR spans
several blocks the effective policy is the *most restrictive* merge: the minimum of
each cap, the smallest `maxSize` (a block with no `maxSize` counts as `S`) and the union
of every `protectedPaths`.

Policy evaluation ignores `configVersion`: the block is interpreted the same way
whether the base branch's stamp is missing, older or newer, and no repo is blocked from
automerge because its stamp lags.
Changes to how a policy is interpreted only ever add protection, and removing protection requires a new explicit key.
A lagging stamp is reported only by the SessionStart nudge and by
`/cenci:maintain`'s `config-version` check, both advisory.

`/cenci:configure` offers to scaffold this block on a delta run only when `automerge`
is absent and has not been offered before — an existing block is reported verbatim and
never re-prompted, narrowed, or removed. `/cenci:configure --all` re-offers it with
"Keep current block(s) (Recommended)" pre-selected; choosing "Remove the block(s)"
deletes the top-level block and every `projects[]` block.

When it scaffolds the block, `/cenci:configure` offers `maxSize` with `S` recommended (`M` scaffolds 30 files / 2,000 lines caps).
The offer is a follow-up asked only after the scaffold is chosen, and an existing block is never offered it and never widened.

### 4. Arm the merge

Fleet switch, in `~/.config/cenci/config.json`:

```jsonc
// ~/.config/cenci/config.json — `enabled` lives here and nowhere else
{
  "automerge": { "enabled": true }
}
```

Or, without hand-editing:

```bash
cenci automerge on       # or: off
cenci automerge status   # fleet switch + this repo's per-scope policy summary
```

Set `refinement.automerge: "eligible"` through configure to let `/cenci:refine`
grant `automerge:ok` to eligible tickets. The default `"off"` withholds the grant,
even when planning is lean or final refinement review is enabled. The grant is
**never inherited** — each split child is evaluated independently. A PR that
closes several issues needs the grant on *every* one of them.

This setting governs refinement's label writes; it does not revoke existing
grants until a ticket is refined again. To stop merges immediately, use
`cenci automerge off` or remove the relevant issue's `automerge:ok` label.

Refinement also withholds a ticket larger than the repo's effective `maxSize` (the most
restrictive one across every `automerge` block; `S` when none sets it), even when the
refiner returned `grant`. For this check a split parent is judged by its largest child letter, so in an `M` repo a split parent sized L is not withheld for its own aggregate when every child is S or M.

A ticket without `automerge:ok` says why in its informational `### Automation`
section: the effective verdict, the refiner's reason, and the deciding factor (the
override that withheld it, or `none` when the refiner's own verdict stood). A size
withhold reads `size <letter> exceeds automerge maxSize <size>` there, and it is always
the last factor listed.
babysit reads only the label, so editing that section grants nothing. If a later
phase 9 hold removes the label, a `cenci-automerge-revoked` comment on the ticket
explains why. Tickets refined before this section existed carry none until they are
refined again.

A phase 9 revocation is not undone by refinement:
refinement will not re-grant `automerge:ok`
while a `cenci-automerge-revoked` comment is on the ticket, even if a human put the
label back. A re-refine of such a ticket
withholds with deciding factor `automerge-revoked comment` and removes the label,
so a human re-adds the label after review, including after any re-refine.
One gap remains: a phase 9 hold
posts no comment when the label was already absent, so a later re-refine of that
ticket has no signal and can still grant it.

The refiner withholds by default for security-sensitive paths, release/CI workflow
files, visually verifiable UI work, irreversible migrations — and whenever it's
uncertain.

### 5. Start the loop

```bash
cenci dispatch loop on      # recurring fleet-wide passes
cenci dispatch loop status
```

A good first run: refine one small ticket with `automerge:ok` granted, then watch it
land. `cenci status` shows live sessions; babysit's decision line (below) shows why a
PR did or didn't merge.

### 6. Ask fewer questions at refinement

The refinement mode controls question selection. Both modes resolve grounded choices and ask
only material questions. Once those answers are settled, refinement validates and
renders the proposal and applies it without another confirmation by default.
Lean mode keeps a short interview and records grounded decisions. A question cap
cannot authorize an unanswered consequential decision on the automatic path.
Refinement asks only open choices: a decision the repo or your earlier answers
already settle, including a security or irreversible one, is recorded in
`### Decisions` with its derivation and is never put to you as a confirm-or-overrule
question. Browser verification is never asked either; the `Browser` label is
derived from the ticket's classification. Once nothing is left to ask, refinement
runs its checks and writes the ticket.

```json
{
  "refinement": {
    "autonomy": "lean",
    "confirmBeforeApply": false,
    "automerge": "off"
  }
}
```

`refinement.autonomy` never grants `automerge:ok` and never controls final review.
Set `refinement.confirmBeforeApply: true` to request a final Confirm/Decline step;
that mode retains lean's numbered decisions and one overrule opportunity. The
automatic path still checks ownership, concrete criteria, size, split coverage,
and current labels and dependencies before its first write. A conflicting change
or unresolved question stops the run; removing the review prompt does not remove
those checks.

A malformed present `refinement` block requires confirmation and withholds merge
grants, with a notice. A missing block uses the defaults shown above.

Only the exact string `"lean"` changes behavior. A missing `refinement` block, a
missing `autonomy` key, or any other value means `"interactive"`.
`refinement.autonomy` is read from the local `.cenci/config.json` through `project-core`, never from `origin/main`, and no fleet switch exists for it.

`/cenci:configure` offers `refinement.autonomy` on a delta run when the key is absent and has not been offered before, recommending `lean` while an absent key still resolves to `interactive`; `/cenci:configure --all` re-offers it with the committed value pre-selected.
Declining writes nothing.

## Dedicating a machine to a queue

By default every machine running dispatch can pick up every eligible ticket in an
enrolled repo. To give a machine its own queue, add a `filters` object to that repo's
entry in the machine's own user config (`~/.config/cenci/config.json`) — for example
`"filters": { "milestones": [3] }` on one machine and `[7]` on another. You can also
filter on labels (`labelsAll`, `labelsAny`, `labelsNone`).

A filter only decides which tickets this machine considers; every other gate (ownership,
`Blocked`, dependencies, planning authorization, capacity, quota, budgets) still
applies, and a ticket it skips shows a `filter:` reason in the decision table. Filters
are never read from a committed `.cenci/config.json`, manual `/cenci:implement` runs and
babysit ignore them, and dispatch still reads at most 200 open issues per repo, so a
matching ticket beyond that window is not found.
Schema, combination rules, validation, the milestone-listing command and the skip reasons:
[cenci-watch README — Machine-local filters](../watch/README.md#machine-local-filters).

### Default holds

Whatever a repo's filters say, unattended dispatch holds work that belongs to a human, to
another machine or to a finished parent. There is no config key for it:

- A ticket labelled `Manual`, `Host`, `Followup` or `epic` (any letter case) is skipped on
  every unattended pickup path — Refined planning, stale re-plan, `Planned` dispatch and an
  answered `Input Needed` resume — with `default hold: label "<Label>"`. The reason names
  the first held label in that order, in its default spelling.
- A native parent whose sub-issues are all closed is skipped with
  `default hold: parent with only closed sub-issues`. A parent with an open sub-issue keeps
  `parent with open sub-issues`. Neither parent hold can be released.
- A positive `labelsAll` or `labelsAny` entry that names a held label releases that label
  for the repo; a `labelsNone` entry does not. Removing the label from a ticket clears its
  hold on the next pass.
- A `filter:` reason wins when both apply, because the hold is evaluated right after the
  filter. A held ticket claims no `Working` label, takes no capacity or quota, and gets no
  comment or window. A held `Input Needed` ticket keeps its label.
- Attended `cenci run implement` and `/cenci:implement` runs are not affected, and a
  `Working` ticket that gains one of these labels keeps running.

Preview the effect with `cenci dispatch --dry-run --once`, which prints
`<owner/repo>#<n> skip: default hold: …` for each held ticket, and with
`cenci dispatch status`, whose `Default holds:` line names the labels still held after
releases (`filters.defaultHolds` in `--json`).

A binary whose dry run prints no `default hold:` reason has no built-in hold. Get the same
effect with `filters.labelsNone`:

```json
"filters": { "labelsNone": ["Manual", "Host", "Followup", "epic"] }
```

**Pre-launch re-read.** In a real pass, after `Decide` and before capacity admission, label
edits and the spawn, dispatch re-reads each dispatching ticket's labels, assignees and state,
and the plan file's fingerprint when the decision has a plan. A ticket that gained a held label
or `Working`, is no longer assigned solely to the current user, was closed, or whose plan changed since the
pass collected it is skipped for that pass and nothing is claimed. Only those four things are
re-checked; the repo filter and the pickup labels other than `Working` are not re-run. The check fails closed: a
read that fails or times out skips the ticket too, and the next pass tries again. A dry run
does no re-read.

## What still stops the machine

These are not configurable away, and they're the reason the loop is safe to leave
running.

**Planning refuses to guess.** Even in lean mode, a plan is only self-approved when
*all* of these hold. Each can only disqualify — none can ever promote a ticket onto
the fast path:

- no stop-class escalation (security-sensitive, destructive or irreversible, scope blowup) and no contradiction or product-ambiguity question that must stop;
- no unresolved `### Open Questions` in the planner's output;
- no file in `### Files to Modify`/`### Files to Create` matching the sensitive-path
  set (auth, session, credential, token, `.pem`, `.env`, permission, rbac, crypto,
  payment, migration, schema, … unioned with your `security.sensitivePaths`);
- no destructive-operation signal (`drop table`, `delete from`, `push --force`,
  `reset --hard`, `rm -rf`, `irreversible`, `data loss`, … a built-in list) in
  `### Files to Modify`, `### Files to Create`, `### Implementation Order` or `### Risks`,
  matched as a case-insensitive substring with no semantic parsing, so even a negated
  mention holds the plan for you;
- size estimate is not `L` unless the planner's `### Split Recommendation` is a
  well-formed `None — <rationale>`, and there's no real split recommendation. That exception
  only lets the Split Gate pass: `cenci` holds every `L` lean plan with `size`, a reasoned
  no-split verdict included, so the session ends after planning and waits for your release;
- no `awaiting-input` draft for the ticket: neither the `plan-check` decision nor, on a re-plan, the draft being replaced.

Anything inconclusive fails closed: the plan is saved held. That covers a preview that does
not return a readable verdict (an unreadable or symlinked plan path, or a `cenci` binary
without `cenci planning eligibility`, for which the session tells you to update `cenci`) and
a confirmed-tip policy that cannot be read. Ticket and comment text is never a condition,
whatever words it contains, so a comment asking for a plan review does not hold the plan.
Draft state comes from the plan's own front matter, so `status: awaiting-input` quoted in
copied comments is not a draft.

**The pipeline records the verdict itself.** `cenci pipeline plan <id> --authorization <kind>`,
for every kind but `held`, judges the exact plan bytes it binds. The plan's front matter never
promotes it, and the kind the session requests selects which checks run. An ineligible plan is recorded `held` with the computed reason: the call exits 0
with `decision: held`, and you release it with `cenci dispatch approve <id>`. `lean` and
`lean-decided` get the open-question, sensitive-path, destructive-signal, size, draft, attended
and autonomy checks, so a plan you chose to `Proceed as a single PR` with is still held when it
is `L` or still recommends a split. `lean-resumed` gets the two backstops.
When it is recorded, `trivial` gets only a well-formed size estimate and the escalation check.
Every kind also requires a well-formed plan structure: closed front matter with no `#` line, no
open fence, and exactly one each of `## Ticket Details`, `## Implementation Plan` and
`## Architectural Context`. It also requires `status: planned`: `awaiting-input` holds
`escalated`, and a missing or other value holds `inconclusive`. The policy is read from the
confirmed tip of the default branch. For lean and resumed plans, a tip that cannot be confirmed
or read holds `inconclusive`, and so does a malformed `security.sensitivePaths` value there (the
config file or `security` is not a JSON object, or the key is not an array of strings). A
transient network failure therefore needs your release.

**The verdict is checked again before use.** When an unattended session approves a plan
recorded by any of the four autonomous kinds, `trivial` included, `cenci pipeline plan <id>
--approve` runs the sensitive-path and destructive-operation checks again, under policy read
afresh from the confirmed tip. For `trivial`, only the checked sections its plan has are
scanned, and a missing one is fine. A failure refuses the approval and saves the plan as held,
so you release it with `cenci dispatch approve <id>`. A tip that cannot be confirmed or read,
or a malformed `security.sensitivePaths` value, holds `inconclusive` this way, for `trivial`
too. Two things are not checked again: the coordinated `--use-authorization` calls, and an
eligible record a re-plan writes for a ticket already at or past `plan_approved`. A `trivial`
plan had neither check when it was recorded, so in those two cases neither check runs on it in
the pipeline.

**The planning session obeys that verdict.** A session asking to self-approve a plan first
previews the verdict with `cenci planning eligibility`, which writes nothing, writes the
plan's `approval` and `holdReason` and its comments from it, then makes the binding
`cenci pipeline plan --authorization` call. A binding `decision: held` ends the session, attended
or not: it never calls `--approve` or starts implementing, and the plan waits for
`cenci dispatch approve <id>` or your own attended `/cenci:implement` launch of the plan file.
`security.sensitivePaths` counts only as committed at the default-branch tip, so an entry
only in your working tree or on an unmerged branch holds nothing. Details:
[Plan authorization](../watch/README.md#plan-authorization).

**A resumed plan gets the same backstops.** The two deterministic checks in the list above,
the sensitive-path check and the destructive-operation check, are not only for a fresh plan.
They also run over the finalized plan when planning resumes from an answered draft and when a
dispatched session finalizes a plan from an answer you gave in its pane, before any
authorization is recorded. Both go through the same computed verdict as the fresh path,
with no scan by the session itself. A plan that matches either is saved as held (`approval: pending-human`, or
`approval: lean-decided` when it carries a planner decision), with its reason, and waits for
you exactly like a fresh held plan; a plan that matches neither is requested as `lean-resumed`
or `lean-decided` as before, and recorded so only when the pipeline's verdict agrees
(`lean-decided` also gets the size check, so an `L` plan is held). A resumed plan missing `### Risks` is held with `destructive-signal`
and the location `### Risks`, recorded with the pattern `missing heading`. The stop report of
a held resumed plan gives the recorded reason. **Your answer to the stop question is not plan
approval:** it only lets planning finish, and nothing you post on the ticket or type into
the pane releases a held plan; only `cenci dispatch approve <id>` or your own attended
launch of the plan does. Once a resumed plan is held, a retry of
`--authorization lean-resumed` for the same bytes returns the held record unchanged.

**Narrowing the sensitive-path set.** The built-in sensitive-path set is deliberately broad,
and `security.sensitivePaths` can only add to it. A repo whose own vocabulary collides with
it (a `docs/lessons/` tree matching `*sso*`, a `designs/` tree matching `*sign*`) can commit
`security.sensitivePathExemptions` in `.cenci/config.json`: an array of path globs with the
same semantics as `security.sensitivePaths` (whole path, `*` spans `/`, case-insensitive).
A path that matches an exemption, and no floor pattern, is not matched against the built-in
set by two planning consumers (the computed verdict that decides lean self-approval, fresh or
resumed, and the planner's security-sensitive stop class), but is still matched
against `security.sensitivePaths`. The risk is yours to weigh: an exempted path no longer
holds a lean plan for human review. `cenci planning sensitive-exemptions --json` reads the
key only from `.cenci/config.json` at the default-branch tip that `git ls-remote` confirms
during that call, never from the working tree, a feature branch or a local ref, so a change
cannot exempt itself. The floor stays in force.
An exemption never applies to a path starting with `.github/` or `.cenci/`, or matching `*.pem`, `*.key` or `*.env*`.
A failed or inconclusive read or a malformed key means no exemptions apply: planning prints
one line, `Sensitive-path exemptions unavailable (<status>) — applying the full built-in set`,
and the full built-in set applies exactly as before. Entries made only of `*` are ignored,
and trivial-ticket triage and parallel-lane eligibility always keep the full built-in set.
The exemption key is only as trustworthy as the default branch's review of `.cenci/config.json`: a lean plan whose only file is `.cenci/config.json` is not held by the built-in set, so keep `.cenci/` in the automerge protected-paths list.
`security.sensitivePathExemptions` does not narrow `automerge.protectedPaths`: the merge
gate's list is its own key, edited on its own.

**Budgeting generated files.** A repo that commits generated files can declare them in `.cenci/config.json` as `sizing.generatedPaths`: an array of path globs with the `automerge.protectedPaths` semantics above (anchored at the repo root, `*` spans `/`, case-insensitive, a trailing `/` or a bare directory name covers everything beneath it). Planning, the Split Gate, refinement evidence and the PR's `## Size` section then report hand-written and generated totals separately: the S, M and L proxies apply to the hand-written total only, and generated work is capped at a fixed ceiling of 60 files and 10,000 changed lines, a cenci extension to the Velka table that is not configurable and is a hard stop when exceeded. `cenci planning generated-paths --json` reads the key only from `.cenci/config.json` at the default-branch tip that `git ls-remote` confirms during that call, never from the working tree, a feature branch or a local ref, so a change cannot declare its own files generated. A failed, inconclusive or malformed read means no globs: planning prints one line, `Generated paths unavailable (<status>) — sizing every path as hand-written`, and every path counts as hand-written. Entries made only of `*` are ignored. The risk is yours to weigh: a declared glob removes the matching files from the S, M and L proxies, and a path counts as generated by its name, whatever its diff contains. Every hold stays: a generated path that matches `automerge.protectedPaths` still denies automerge, one that matches the sensitive-path set still holds a lean plan, and `automerge.maxDiffLines` and `automerge.maxChangedFiles` still count every changed line and file, generated ones included.

Planning also auto-adopts a settled posture: a posture already settled verbatim in a `Refined`, trusted-author ticket's `### Decisions`/`### Assumptions (auto-adopted)` is auto-adopted rather than re-asked. Refinement still asks consequential security and irreversible questions before applying; optional final review is not the evidence of those answers. This narrows only the confirm/overrule trigger, never its cap priority, and only when the delegation's forwarded provenance is positively verified (a `Refined` label plus a trusted author association, and a quotable bullet the codebase doesn't contradict); unverifiable provenance falls back to asking: missing provenance, a missing `Refined` label, an untrusted or unrecognized author association, ticketless mode, or a failed resume-time provenance read all ask exactly as before. Provenance also carries a freshness binding, the `refinedFresh:` digest line, which compares the body's `lastEditedAt` (else `createdAt`) with the most recent `Refined` label event: a body edited after the latest `Refined` label falls back to asking, and re-refining restores suppression, because refine removes and re-adds `Refined` so a fresh label event postdates its own body edit. One residual is accepted: a bot or app with `issues:write` that edits the body and then re-applies `Refined` is not detected by the binding.

**Planning reuses a decision from a parent or sibling.** Split children copy their parent's criteria, so the same contradiction question can come back on each child. For a split child with an open parent, an implement run (`includeDecisionSources`, never on a resumed run, which re-derives its own) reads the `### Decisions` sections of the parent and of the 10 lowest-numbered siblings, and the `decisionSource:` digest lines carry each source's provenance (`decisionSourcesSkipped:` counts siblings left unread). In both modes the planner adopts a source entry only when the source carries `Refined` and an `OWNER` or `COLLABORATOR` author; the entry is either bound to a verified answer comment (`(answer comment <id>)`) or a refinement entry on a source whose `refinedFresh` is `yes`; the entry quotes verbatim the child's own contradicted criterion, edge case or decision; neither the codebase nor the child's body contradicts it; and the question is not security-sensitive, destructive or a scope blowup. A comment is verified through metadata-only reads: not a bot, no `<!-- cenci-` marker, an `OWNER`, `MEMBER` or `COLLABORATOR` association, current `admin` or `write` permission, on the source issue, and created after the source's latest `Refined` event. The adoption is recorded as `auto-adopted: <answer> — adopted from #<source> (answer comment <id> | refinement)`, written back to the child's own `### Decisions` as `- auto-adopted from #<source>: Q: <question> / A: <answer>` before the plan is labelled, and listed in the pull request body under `## Adopted Decisions`, where a comment on the pull request overrules it. Nothing is adopted when a source entry conflicts with the child's own body or two sources disagree: the planner asks and quotes both entries with their ticket numbers. A pane-answered entry, an entry a child wrote back (`auto-adopted from #`), a stop-class question, an entry with no comment ID added after `Refined`, and a source whose read failed are never adopted, and the settled-posture rule above still reads only the ticket's own body. Metadata-only verification does not compare an entry's text with its comment's body, so one residual is accepted: someone with issue write access can edit an entry's text while keeping a valid comment ID, the same trust class as the `issues:write` residual above. The write-back edits the child's body, so its own `refinedFresh` reads `no` afterwards and its settled-posture suppression asks.

**Dispatch won't pick up into a starved container.** A repo whose most-loaded running container has less than `dispatch.memoryHeadroom` (default 25%) of its memory limit free is skipped until it recovers; an unreadable reading skips it too.

**A plan saved for review waits for you.** When planning stops short of self-approval,
the plan is saved as `held` and stays out of every dispatch pass until
`cenci dispatch approve <id>` (or your own attended launch of the plan) releases its
exact bytes. The hold says why: the dispatch skip line, `cenci dispatch approve`, the plan
comment and the plan's front matter all show the recorded reason (the condition codes, plus
the matching paths or headings for a sensitive path or destructive signal), and a hold saved
before the reason was recorded, or saved without one, reads `reason unrecorded`. A plan changed after approval waits
again. A plan whose authorization was
never recorded (saved by an older plugin) or cannot be read waits as well, under its own
reason. The same check runs again when the run reaches `cenci pipeline plan <id>
--approve`, so a plan-file launch alone never counts as approval in an unattended
session. A held ticket takes no concurrency slot.

**A review-stage gate stops the run on the ticket.** A session is unattended when `CENCI_ATTENDED` is exactly `0` and `CENCI_ATTENDED_ORIGIN` is not `host-config`, which covers every session `cenci dispatch` launches. When such a session reaches an implementation review gate that would ask a person — a second malformed acceptance table, acceptance still failing after two fix rounds, a security finding with an unclear fix, a code-review decision, an issue that persists after two fix attempts, the completed-change verification's hard gate, or a fix round whose requirements are unclear — it does not ask in the pane. An unattended run that hits a review-stage gate posts a `review-stop` comment, sets `Input Needed` and is not resumed by dispatch. The comment names the gate and its blocking rows or findings, never file contents, configuration values, credentials or raw command output. A human re-runs `/cenci:implement <id>` from an attended session and answers in-session; replies on the ticket are never read as answers. Separately, a criterion whose own text names proof that exists only once the PR is open (CI, the PR head, the PR body or description, the PR's checks) is graded `pending-pr` in the pre-PR review instead of failing the check forever. It does not block the run, but each such row is listed unchecked in the PR body, and a PR with pending PR-time acceptance items has its `automerge:ok` grant revoked until a human verifies them. Refinement keeps that class out of acceptance criteria: `flow/agents/refiner.md` forbids such items and moves proof the pipeline produces on every PR into an optional, ungraded `### PR Checks` section, and the **Acceptance-criteria evidence check** in `flow/skills/refine/SKILL.md` flags a `PR-time proof` item before any write.

**A publish-stage failure stops the run on the ticket.** The same unattended test applies at the end of the run. An unattended run whose push or PR creation fails posts a `publish-stop` comment, sets `Input Needed` and is not resumed by dispatch. The comment names the gate (`push` or `pr-create`), a fixed failed-step label and the numeric exit status, never the failing command, its error output, credentials or URLs. A human re-runs `/cenci:implement <id>` from an attended session; replies on the ticket are never read as answers. A `gh pr create` failure that only says a pull request already exists, a `--force-with-lease` refusal, a remote-tip check and the accepted-size and pending-row holds are not part of this stop.

**An unattended gate stop ends the run on the ticket.** The same unattended test covers the other places an implement run would raise a menu: several saved plans or an unreadable one; a ticket without `Refined` (a resumed draft or plan-only launch included), already `In Review` or `Implemented`, or `Planned` with no plan file; a stale plan whose premise is broken or cannot be checked; planning and Split Gate questions in an `"interactive"` repo; unclear requirements while writing tests; a documentation check that must stop; and, in ticketless mode, a rebase product decision. The run posts a `gate-stop` comment with the gate name and a one-line reason, never file contents, credentials, URLs or command output, sets `Input Needed` where it holds the ticket, and ends. A human re-runs `/cenci:implement <id>` from an attended session; replies on the ticket are never read as answers, and dispatch does not resume the stop: a trusted gate stop ends auto-resume of an escalation, whatever reply surrounds it. Watch keeps `Input Needed` on a gate stop taken at stage `waiting_for_plan_approval` or later, and on an earlier one whose plan dispatch would launch. Otherwise the plan heal can restore `Planned`, and dispatch holds the plan for its authorization. On a resumed draft whose stop comment could not be posted, the ticket keeps `Working` so the retry budget bounds the relaunches; that needs the run's pane closed, and until then nothing is shown. A stop posted by a bot, or by a login without write access, is ignored, so the old reply still resumes the draft and that loop stays unbounded (#2081). Attachment selection does not stop: an unattended run downloads every image and document and lists the binaries it skipped. A rebase product decision in ticket mode posts the `rebase-conflict` question and stops, in an `"interactive"` repo too. Lean planning questions keep their own routes, including [Pane questions](#pane-questions).

**A coordinated worker asks its coordinator in text.** A Claude worker with a verified coordinator binding writes its questions as numbered plain text and ends its turn. The coordinator answers through the worker's Stop hook, including when Core reports `done` (see the [coordinator guide](../flow/skills/orchestrate/references/coordinate.md), `## Ask the coordinator`). Choices only a human may make still need a menu answered in the worker's tab, and a text reply never selects one. An implement worker that is also pinned unattended takes the unattended path above instead. Refine, address-review and review have no such path, so a pinned worker there keeps its menus.

**An unattended sizing stop parks the ticket.** When a lean run's plan still sizes `L`,
recommends a split, or fails the size check, the Split Gate posts a sizing comment under the
usual escalation banner and sets `Input Needed`. It offers only replies a dispatched run can
act on: `Proceed as a single PR` and `Stop` for an ordinary soft gate, `Accept corrected L —
keep the original scope` and `Stop` for an eligible original-M correction, and, for every
genuine hard stop (beyond L, unsupported evidence, a single-lane `L`), a parked notice with no
continuing option. Refine now is interactive-only, so no option here starts refinement: a reply
on the ticket never starts refinement, and the parked notice says you run `/cenci:refine
<target>` yourself, where the target is the parent for a split child, the ticket itself
otherwise; after that refine session has re-applied `Refined`, a reply relaunches a run that
re-plans the ticket from its current body, which then finishes or stops again at the Split
Gate; a reply before then only re-posts the notice under a fresh anchor, so dispatch never
relaunches twice on the same reply. If the ticket's `### Decisions` records a size exception
the gate cannot consume (anything above `L`, or one given only as ticket text), the comment
says the size exception recorded in `### Decisions` has no effect, because work beyond the L
bound is split, never one ticket, or because only an answer to the sizing question can accept
a corrected L, and names the action to take instead. No ticket reply routes a resumed implement run into Same-session sizing recovery or any refine procedure, whatever `refinement.autonomy` says. That setting governs only the refine skill's question policy.
In a repo with pane questions on, the soft-gate and corrected-L sizing questions are asked in
the pane instead (see [Pane questions](#pane-questions)), while a genuine hard stop still posts
its parked notice on the ticket and sets `Input Needed`.

**A pane question waits for you.** In a repo with `dispatch.repos[].stopQuestions: "pane"`, a dispatched lean planning session that hits a stop question does not stop on the ticket: it asks in its own tmux pane and waits there, with no timeout. The waiting window pauses new pickups at the default `dispatch.needInputThreshold` of `1` and holds its concurrency slot, and the machine does not move on until you answer, close the window with `cenci close <ticket>`, or raise the threshold. Nothing is lost if the session dies first: the question is already on the ticket, so dispatch restores `Input Needed` and the run resumes from a reply there. An answer you gave in the pane that the session stopped before finalizing is not applied to any plan (its filtered form may already be recorded in the ticket body's `### Decisions`), and must be repeated as a reply on the ticket; the audit comment is never read as that reply. Pane mode still counts as unattended, so it keeps every refusal above: a held plan is not released from the pane, and a pane answer is never recorded as `human`. A plan the session finalizes from your pane answer gets the same two backstops as a resumed plan (see [A resumed plan gets the same backstops](#what-still-stops-the-machine)): one that matches is saved as held with its reason, the session stops there without entering implementation, and your answer is not plan approval. See [Pane questions](#pane-questions).

**Dispatch won't launch into a session that isn't there.** Before any capacity is
handed out, each repo's configured `repos[].session` is checked once per pass. A repo
with no session, a session tmux doesn't have, or a probe that fails has its tickets
skipped under that reason, and the slot goes to a healthy repo instead. Dispatch never
falls back to whichever tmux session happens to be current, and neither dispatch nor the
daemon ever creates a session or starts a tmux server. For a configured-mode repo the
recovery is `cenci up` run from that repo's checkout (`repos[].dir`): it creates the
missing session on the cenci server and prints `created session "<s>" for <owner/repo> on
<socket>`, leaves an existing session alone, and still enters the `cenci` session. For a
legacy-mode repo `cenci up` creates no repo session, so start the session on its server or
re-point it with `cenci dispatch enroll --session <name>`. When the daemon's loop finds a
repo's session absent on `dispatch.sessionMissingPasses` consecutive probed passes (default
`3`), it raises one `failed` attention entry named `<owner/repo> dispatch stalled`, logs one
`loop stalled` line and shows a `stalled:` line in `cenci status` and
`cenci dispatch loop status` naming the session, the socket and that recovery; the entry
clears on the first probed pass that finds the session. A pass that did not probe the repo
(no candidate ticket) or whose probe failed neither counts nor clears, a repo put on a
deliberate work hold (for example mode `off`) drops its stall at once, a daemon restart
starts the count again at 0, and a one-shot `cenci dispatch --once` or `--dry-run` never
raises one.

**A preview is only ever one pass.** `cenci dispatch --dry-run` previews a single pass
and changes nothing. `--dry-run` cannot be combined with `--interval`: that command exits
`2` before reading any config, because the continuous loop runs real passes. Use
`--dry-run --once` (or plain `--dry-run`) for a preview.

**An OOM-recovered ticket waits before it re-launches.** A session the kernel's out-of-memory killer ended is re-queued on its own `dispatch.oomRetryBudget` (default 3), and the ticket waits `dispatch.oomBackoff` (default 10m) before dispatch picks it up again.

**The merge chain is fail-closed at every link.** "Green" requires at least one check
to be `pass`; every other check may be `pass` or `skipping` — a paths-filtered
monorepo's unaffected-project checks (routinely `skipping`) no longer hold automerge
forever. A `fail`, `pending`, `cancel`, empty, or unrecognized bucket still holds under
its own reason, in the order checks appear; an all-`skipping` set with zero `pass`
holds too, under its own distinct reason separate from "no checks reported". This is a
merge-gate relaxation, not a new compensating control: a *required* check that gets
skipped by a paths-filter misconfiguration no longer holds automerge on its own.
Babysit adds no new probe for that case. A rejected merge still surfaces as its own
distinct hold reason (logged and retried, never bypassed), but GitHub's merge refusal is
not a backstop when the repository cannot mark status checks as required (for example a
private repo on a plan without branch protection): there GitHub accepts a merge while
later jobs have not registered yet, such as a first job that fans out into later jobs or
a second workflow that registers a few seconds after the first finishes. So before the
merge babysit settles the check set: its final recheck reads the PR's checks 3 times
(`checkSettleReads`), 20 seconds apart (`checkSettleInterval`), about 40 seconds in all
and below babysit's 1-minute minimum tick interval. If the multiset of check names
differs between any two reads (order does not matter, a repeated name counts), the merge
holds under `CI check set changed while settling` and retries on the next tick; a bucket
moving from `pending` to `pass` alone is not a change. This narrows the window rather
than closing it: a check that registers more than about 40 seconds after the first read
is still missed.
Review feedback resolution is GitHub-authoritative — pushing a commit does not clear
a thread; only `isResolved`, a `DISMISSED` review, or a newer `APPROVED` does, and only
when the actor behind it passes a check. A resolution, dismissal or approval counts only
from someone who is not the automation login (the one the supervisor's own `gh` reports,
which is also the identity of the workers babysit launches) and who is either the thread's
or review's own author or has `admin`/`write` access; one by the automation login, a
login without write access or an unknown actor holds under `review resolution actor not
authorized` until a host human attests it with `cenci babysit resolve <pr>
comment:<id>|review:<id>`. The one exception is an ordinary PR comment (`discussion:<id>`), which GitHub has no resolved
state for: it clears only through a nonce-bound receipt from the worker babysit launched
for it, or `cenci babysit resolve` (host-only, attended-only), and editing the comment
reopens it. Inline-thread and review feedback stay GitHub-authoritative. Any
state babysit cannot positively confirm (unreadable, truncated pagination, unknown,
unsupported) holds rather than proceeding.

**The verdict is re-checked immediately before mutating.** The fleet switch, the
feedback state, and the PR's head SHA are all re-read at merge time, and the PR's checks
are read 3 times, 20 seconds apart, so the check set must stop changing before the merge
(the settle reads above). The head the merge-queue probe reports is compared with the
head the recheck read, and a non-empty mismatch holds under `PR head commit changed
since evaluation`. A thread reopened, a check regressed, a check registered or dropped
during the settle reads, a commit pushed, or the kill switch flipped between evaluation
and merge holds the merge — each under its own distinct reason, so a late flip is never
confused with an ordinary first-pass hold.

**Merges are squash-only** and never `--delete-branch` (a PR worktree still
references the branch). A merge rejected by branch protection is logged and retried,
never bypassed. A zero-exit `gh pr merge` isn't taken as proof: babysit refetches
once and requires the refetch to report `MERGED` **at the head commit babysit
pinned** — a refetch reporting `MERGED` at a different (or empty) head commit
holds under its own distinct reason, never confirmed success, since another actor
could have merged a different commit in the race between babysit's own
validation and this refetch. Otherwise (not `MERGED` at all) the tick is
indeterminate, not successful.

**Arming from a sandbox is forwarded, not local.** Inside a `cenci sandbox` container,
sandboxed arming is forwarded to the host daemon, which spawns the supervisor host-side —
`cenci babysit` never starts a supervisor inside the container itself. Only `confirmed` waits for
the supervisor to record itself as the PR's owner; the daemon waits at most about 4 seconds for
that and answers `pending` at the end of the wait. `duplicate`, a `pending` for an arm already in
flight and a refusal can come earlier (a refusal as soon as the spawned process is seen to have
exited). `cenci babysit status <pr>` shows the record. A rejected forward, or a spawned supervisor that
exits before confirming, is **not armed** (`refused`): implement's Phase 9 prints the reason and
the host re-arm command instead of claiming the PR is being watched, and the loop stalls
honestly on that PR — an unarmed PR never reaches an automerge tick — rather than silently
pretending it is supervised. Two more results claim nothing either: `pending` (the supervisor
had not confirmed in time, or an older daemon acknowledged without saying so) and `unknown` (no
usable reply before the deadline). Both print `arm status unknown` and the same not-watched
report, so the PR is not called watched on either. For `pending` or `unknown`, follow daemon
recovery with no manual arm: check `cenci babysit status <pr>` and the `babysit recovery:` line of
`cenci status` on the host. It applies only when an eligible supervision record exists. A supervisor
stopped on purpose is never re-armed. Otherwise, when a later `cenci babysit status` on the host
reports `no supervisor found` or a `supervision.state` of `refused` and the PR is still open, the
`refused` instructions apply and replace "no manual arm". In every other state "no manual arm" stands.
The run that armed the PR never applies this route itself, and `status unavailable` never triggers it.
The only other exception: when `cenci status` on the host lists the PR as blocked under
`babysit recovery:`, follow the printed `next:` action. A `refused` arm, output
that could not be classified and an unverified PR keep the host arm command, run from a host tmux pane
only when both show no live or recovering supervision, and never for a supervisor stopped on purpose.
The wire contract and the timing are in [`watch/docs/babysit.md`](../watch/docs/babysit.md#forwarded-acknowledgement-1786).

## Reading a decision

### Dispatch

Every dispatch pass logs exactly one line per ticket, either `<repo>#<n> skip: <reason>`
or `<repo>#<n> dispatch (<agent>, <plan file>, session "<name>"): <reason>`. A note can
follow the reason after `; `; it never changes the outcome.

| Line text | Meaning |
|---|---|
| `skip: awaiting human plan review (<reason>)` (a re-plan: `skip: plan stale, re-plan blocked: awaiting human plan review (<reason>)`) | The plan is held for you; run `cenci dispatch approve <id>` after reading it. `<reason>` is the recorded condition codes, then at most three matches as `<location> [<pattern>]`, then `+<n> more`, or `reason unrecorded` for a hold saved before the reason was recorded or saved without one |
| `skip: plan changed since approval` (a re-plan: `skip: plan stale, re-plan blocked: plan changed since approval`) | The plan file changed after you approved it; approve it again |
| `skip: plan authorization unrecorded (legacy plan; run cenci dispatch approve)` (a re-plan adds the `plan stale, re-plan blocked: ` prefix) | No authorization was recorded for a plan that has not started executing. A re-plan that crashed after `cenci pipeline reset` lands here |
| `skip: plan authorization unreadable` (a re-plan adds the same prefix) | The authorization record or the ticket's pipeline state file cannot be read |
| `skip: plan ready but stopped at Input Needed; re-run /cenci:implement attended` | A run stopped on a plan dispatch would otherwise launch; `cenci dispatch approve` does not clear this |
| `skip: escalation resume ended by a gate stop` | A trusted gate-stop comment follows the escalation; re-run `/cenci:implement <id>` attended |
| `skip: parent with open sub-issues` | The ticket is a split or tracking parent: it has at least one open native GitHub sub-issue, so no pickup path (planning, re-plan, `Planned` launch, `Input Needed` resume) launches it; its children are unaffected. Once every sub-issue is closed it is held by `default hold: parent with only closed sub-issues` instead |
| `skip: default hold: parent with only closed sub-issues` | The ticket is a finished parent: it has native sub-issues and all of them are closed, so no pickup path launches it. No filter releases it |
| `skip: default hold: label "<Label>"` | The ticket carries `Manual`, `Host`, `Followup` or `epic` (any letter case); `<Label>` is the first of those in that order, in its default spelling. A positive `labelsAll`/`labelsAny` entry naming the label releases it; removing the label clears the hold on the next pass. See [Default holds](#default-holds) |
| `skip: pre-launch: issue re-read failed` | The re-read just before launch failed, timed out or returned an unrecognized state, so the ticket is skipped for this pass |
| `skip: pre-launch: issue closed` | The issue was closed after the pass collected it |
| `skip: pre-launch: default hold: label "<Label>"` | A held label was added after the pass collected the ticket |
| `skip: pre-launch: already Working` | The ticket gained `Working` after the pass collected it |
| `skip: pre-launch: assignees changed` | The assignees are no longer exactly the current user |
| `skip: pre-launch: plan re-read failed` | The plan file could not be re-read to prove it is unchanged |
| `skip: pre-launch: plan changed` | The plan file changed after `Decide` approved it |
| `skip: sub-issue state unreadable` | The ticket's sub-issue summary could not be read from `gh`, so it is held rather than treated as childless |
| `skip: session unconfigured` | The repo has no `repos[].session`; set one with `cenci dispatch enroll --session <name>` |
| `skip: session absent` | The configured tmux session does not exist on the probed server. A configured-mode repo recovers with `cenci up` run from its checkout; a legacy-mode repo starts the session on its server or re-points `repos[].session` with `cenci dispatch enroll --session <name>`. The line may carry `; no tmux server on <socket>` (nothing listens there) or `; server running, no session "<s>"`, and `; a session "<s>" exists on the default tmux server <socket>` when the same name lives on the default server. After `dispatch.sessionMissingPasses` absent passes the loop adds a `stalled:` notice |
| `skip: session probe failed` | tmux could not be asked whether the session exists |
| `skip: planning held: <why>` (a re-plan: `skip: plan stale, re-plan blocked: planning held: <why>`) | The planning trust gate held an unattended pickup or re-plan; `<why>` is `ticket author lacks write permission`, `comment <id> author not trusted`, `ticket trust unresolved`, `ticket trust permission unresolved` or `ticket trust probe unrecognized`. See the Trust boundary note above and [watch's planning trust gate](../watch/docs/dispatch-reconcile.md#planning-trust-gate-847) |
| `...; session not probed (dry-run)` | A preview: dry runs never ask tmux, so the session is unverified |
| `...; legacy approval (unrecorded provenance)` | An execution already under way before authorization records existed; it continues |

### Babysit

Every enabled tick logs exactly one line per PR, including ticks that failed to read
upstream state:

```
babysit: automerge PR #42 held: ticket lacks automerge:ok [enabled=yes label=no ci=- review=- mergeable=- headsha=- policy=- size=- files=- filecap=- lines=- protected=- method=- queue=-]
```

The bracket is the condition chain in evaluation order. `yes` = passed, `no` = the
stage that failed, `-` = never reached because an earlier stage short-circuited. So
the line above reads: the fleet switch is on, the label check failed, nothing after
it was evaluated.

| Key | Stage | Fails when |
|---|---|---|
| `enabled` | Fleet kill switch | `automerge.enabled` is not `true` in `~/.config/cenci/config.json` |
| `label` | Per-ticket grant | The PR's closing issues or base branch differ from the pin taken at arm (`closing issues changed since arm`, `base branch changed since arm`), the PR head is in another repository or its fork state is unknown (`PR head is in a different repository`, `PR cross-repository state unknown`), the pin is missing (`automerge grant pin missing`), the PR closes an issue in another repository (`PR closes an issue in another repository`) or one whose repository cannot be read (`closing issue repository unknown`), both of which a human merges, the PR closes no issue, an issue's labels are unreadable, or any closed issue lacks `automerge:ok` |
| `ci` | CI green (≥1 `pass`, rest `pass`/`skipping`) | No checks reported, zero `pass` with the rest `skipping`, any check's bucket is `fail`, `pending`, `cancel`, empty, or unrecognized, or the set of check names changed between the pre-merge settle reads (`CI check set changed while settling`; 3 reads, 20s apart) |
| `review` | Feedback | A CI, merge or review worker still running (`branch repair worker still running`), CI repair in flight, pending feedback (an unreceipted PR comment included), a reopened resolution, a resolution or dismissal by an unauthorized actor (`review resolution actor not authorized`), a review worker that ended without a receipt, or a detection read that couldn't be proven complete |
| `mergeable` | PR state | Draft, `MERGEABLE` unknown, or not mergeable (`PR has merge conflicts` when `mergeStateStatus` is `DIRTY`, `PR branch is behind base` when `BEHIND`, even if `mergeable` is `MERGEABLE`). A clean `BEHIND` PR gets one head-pinned, non-force update from babysit, and this stage holds `PR branch is behind base` only while `mergeStateStatus` is `BEHIND`, and once the head moves the `ci` and `review` stages and the pre-merge recheck gate the new head; conflicts go to `merge-repair`; an unsupported or exhausted update needs input, and `cenci babysit reset <pr>` re-arms it |
| `headsha` | Head commit | The PR's head SHA is unreadable at evaluation time |
| `files` | Diff readability | Zero changed files, or a truncated file list |
| `policy` | Policy block | The PR's base is not the repository's default branch (`PR base is not the default branch`), the default branch is unreadable (`default branch unreadable`), or `.cenci/config.json` on the base branch is unreadable, absent, or malformed. Malformed includes an `automerge.maxSize` other than `"S"` or `"M"` (`automerge policy malformed`) and caps above the bound of the block's `maxSize` (`automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)`) |
| `size` | Ticket size | A closing issue's body has no `### Size Estimate:` line (`ticket size missing`) or has several, or a letter other than `S`, `M` or `L` (`ticket size ambiguous`); a closing ticket's letter exceeds the effective `maxSize` (`ticket size exceeds automerge maxSize`); or every closing issue is a split parent, which is exempt from the check (`no sized closing issue`). The detail names the issue, e.g. `#12 is M; maxSize S`, never its body text |
| `filecap` | `maxChangedFiles` | The diff changes more files than the cap, or than the bound of the smallest closing-ticket letter (detail `S ticket bound: <= 10 changed files`) |
| `lines` | `maxDiffLines` | Additions + deletions exceed the cap, or the bound of the smallest closing-ticket letter (detail `S ticket bound: <= 400 changed lines`) |
| `protected` | `protectedPaths` | A changed file matches a protected glob |
| `method` | Merge method | Policy method isn't `squash`, or the repo disallows/doesn't report squash |
| `queue` | Merge queue | The PR requires or is in a merge queue, or the queue probe was unreadable |

A trailing `class=<class>` appears when the hold came from a `gh` failure
(command/timeout/cancelled/truncated/parse). Every hold has its own distinct reason
string — dozens of them, never collapsed into a shared one — precisely so a log line
tells you which link broke rather than a generic "not ready".

Once the `ci` stage is reached, a non-zero count of `skipping` checks renders as a
suffix, e.g. `ci=yes(skipped=6)` or `ci=no(skipped=9)` — diagnostic only, it never
changes the verdict. A zero skipped count renders the plain `ci=yes`/`ci=no`, and an
unreached `ci` stage still renders the plain `-` (as in the example above, where
`label` failed first and `ci` was never evaluated).

Five reasons need a human: `review feedback state
unreadable` (except a failed actor lookup, below), `review feedback state unknown` (GitHub stopped reporting a comment or
thread — deleted or purged), `unsupported review feedback type`, `closing issues
changed since arm` and `base branch changed since arm`. Merge those by hand. The first
three will not clear on their own. The last two are merge-by-hand holds with no
clearing command: babysit pins the PR's closing issues and base branch when it first
reads the PR, keeps that pin through `stop`, re-arm and `reset`, and holds automerge
whenever the PR differs from it. The comparison is stateless, so the hold lasts only
while the PR differs from the pin and ends if the PR returns to the pinned closing
issues and base; otherwise a human merges the PR by hand. A
deleted pending PR comment is the exception to the first three: `cenci babysit resolve
<pr> discussion:<id>` clears it (see [cenci-watch README —
Automerge](../watch/README.md#automerge-cenci-babysit)).
A sixth, `review resolution actor not authorized`, needs a human too but has its own
recovery: if the resolution or dismissal was yours, run `cenci babysit resolve <pr>
comment:<id>` (or `review:<id>`) from an attended host session, and the next tick treats the
key as addressed; otherwise have an authorized person resolve it on GitHub. A failed actor
lookup is not this hold: it holds under `review feedback state unreadable` and retries on its
own.

Two more holds need a human to merge: `PR closes an issue in another repository` and
`closing issue repository unknown`. Their detail starts with `merge by hand` and lists
the issue numbers. No command clears them; each ends if the reference is removed from
the PR. After a merge by hand, babysit still moves only the issues of the PR's own
repository to `Implemented`, and prints one line for each reference it skips.

`PR has merge conflicts` automatically launches Claude Opus to resolve the conflicts
against the fetched remote base, run local verification, and update the same PR with
a SHA-pinned `--force-with-lease`. This happens for every supervising client,
whatever the repo's `agent`, `planAgent` and `implementAgent` say, and independently of
automerge being enabled. If Claude's `merge-repair` workflow is unavailable, babysit holds
the PR before admission with `merge-repair needs claude` (no launch, no capacity permit,
no attempt counted, `needs-input`), rechecks every tick, and resumes once Claude is
enabled or cenci is updated. CI/review repair dispatch waits while that
conflict episode is active. An active repair window suppresses duplicate launches,
including across head changes. If that worker exits with conflicts remaining, babysit
retries at the same head SHA, up to three launches per continuous conflict episode;
an exhausted budget opens an attention session. An ambiguous resolution still needs a human. Babysit keeps polling
at its normal interval and releases the hold once GitHub confirms the conflict has
cleared and that merge worker has ended — no re-arm required.

`launch target missing` is the hold for a recorded tmux target that is gone: babysit
launches every worker into the session it recorded at arm time, and when that session (or
the whole tmux server on its socket) no longer exists the launch can never succeed. The
first two such ticks log `held: workflow launch failed (…)` and retry with the usual
backoff; the third sets the status to `needs-input`, logs `held: launch target missing`, and
stops backing off, re-checking the target every tick at the armed interval. Every one of
these lines ends with `; recover: cenci babysit reset <pr> --session <name> --tmux-socket
<path>`. The reason also shows in `cenci babysit status <pr>` (a `hold:` line on stderr and
the `holdReason` and `holdDetail` keys) and as a `failed` entry named `<owner/repo>#<pr>
babysit target missing` in `cenci status`. Nothing needs a command in the common case. When
the repo is enrolled in a configured mode (`pr-only` or `eligible-automerge`) and its
enrolled session is live on the dedicated `-L cenci` socket, babysit switches to it on its
next tick (`babysit: PR #<n> launch target switched from session "<old>" on <socket> to
session "<new>" on <socket>`) and launches there. When it is not, recreating the recorded
session resumes the supervisor by itself on the first tick that finds it. Merging does not
need tmux, so the hold does not block automerge. To move the supervisor yourself, run
`cenci babysit reset <pr> --session <name> --tmux-socket <path>`; with no flags, reset keeps
a live recorded target and otherwise takes the live enrolled session. A legacy-mode repo
never switches by itself. See [watch/docs/babysit.md](../watch/docs/babysit.md#launch-target-1711).

**Arming on Herdr Core.** `cenci babysit <pr>` needs no tmux. From a tmux pane, or with
`--session`, it records tmux; otherwise it records Herdr Core (`--backend herdr|tmux` picks).
A tracked sandboxed Core terminal with no pane can arm too; one started with `cenci open` has
no run record and needs a host arm. A Core-armed supervisor starts `ci-repair`, `merge-repair`,
`babysit-review` and `babysit-attention` on Core; the attention session opens once per hold
episode. An unavailable Core holds it
as `needs-input` with `Herdr Core is not available`, cleared by the next step the hold names; with
no recorded endpoint or target it holds until `cenci babysit reset <pr> --backend herdr`.
Automerge holds while the capacity ledger has a repair entry for the PR or cannot be read. See
[Launch target](../watch/docs/babysit.md#launch-target-1711).

#### What every supervisor is waiting for

`cenci babysit list` shows, from a host shell, what each armed PR is waiting for and when it is
checked next, without opening a log. It reads the state files, makes no `gh` call and writes nothing.
`cenci babysit list --json` prints the same rows as one JSON array (`[]` when nothing is armed), and
`--state-dir <dir>` reads another directory. Inside a sandbox it exits 1: the supervisors run on the
host. `cenci status` prints the same rows in a `babysit:` section (`babysit: host only` in a sandbox),
and `cenci widget-json` carries a `babysit_needs_input` count for a bar widget.

Each row is `<repo> #<pr> | <status> | hold: <reason> | automerge: <decision> (<first failing
stage>) | last tick | next check`, and a `needs-input` row adds `clear: <command>`. The status is:

| Status | Meaning |
|---|---|
| `arming` | The supervisor is still starting |
| `running` | A live supervisor; the next check is its scheduled tick |
| `retrying` | The last tick failed and the supervisor is backing off |
| `needs-input` | It waits for a human; `clear:` names the command (`cenci babysit reset <pr>`, `cenci babysit resolve <pr> <key>`) or `merge by hand` |
| `not running` | The recorded process is gone, not this PR's supervisor, or the PR was stopped; the host daemon's recovery scan restarts a lost supervisor only when an eligible supervision record exists (read the `babysit recovery:` line of `cenci status` on the host), a stopped PR stays stopped, and a custom `--state-dir` supervisor is re-armed by hand |
| `state unreadable` | The state file cannot be read; the other rows still print and the command exits 1 |

A PR with merge conflicts and no running merge-repair shows exactly one of nine hold reasons, in the
words the supervisor logs, with `merge-repair attempts: <n>/3`, unless a Herdr Core or
no-target hold replaces it:

- the local-mode hold (`local mode off`, `codex unattended handoff unverified` or the invalid-policy text);
- `PR view unreadable` or `CI checks unreadable`, a failed `gh` read;
- `has merge conflicts but its head commit SHA is unknown; not opening a new merge-repair window`;
- `workflow launch failed (<what failed>)` when the pane inventory cannot be read;
- `repair already dispatched or <kind> window <pr>-<kind> is still running, no new window opened`;
- `merge repair retry cap reached`, which needs `cenci babysit reset <pr>`;
- `<reason>; merge-repair waits for capacity`, for example `concurrency cap reached`;
- `workflow launch failed (<what failed>)` when the launch itself fails;
- `another run holds this PR on Herdr Core; no new worker was started`.

A tick that ends with no hold clears the reason, so the row shows none rather than a stale one. A
state written by a supervisor that predates hold reasons shows `not recorded`. A reason carries only
the leading clause of an error, never a host path. Nothing in these views changes a merge gate or a
repair budget. Every status, cause and exact wording is in [watch/docs/babysit.md](../watch/docs/babysit.md#listing-supervisors-and-hold-reasons-1713).

## Knowing a merge was automatic

The log line above lives in the supervisor's own log and expires with it. `gh` merges
under *your* GitHub account, so on GitHub an automerged PR would otherwise look exactly
like you clicking "Squash and merge".

So a confirmed merge also leaves a comment on the PR itself: the cenci attribution
banner, the head commit the merge was pinned to, and the same condition-chain bracket —
the durable half of the record, readable months later by anyone auditing the ticket.

```markdown
> 🤖 **cenci** — merged automatically by `cenci babysit` (automerge policy). No human approved this merge.
```

Two things it deliberately is not. It is **not proof**: the banner literal is public and
`gh` posts under your identity, so anyone can write a byte-identical comment — it records
what babysit did, it does not authenticate it. And it is **not part of the merge
decision**: it is posted after the merge is already confirmed, so a comment that fails to
post costs you an audit record and nothing else. Held and unconfirmed ticks leave no
comment at all — if there is no comment, no automerge landed.

## Turning it off

On the host run `cenci autonomy setup` and select `off` to pause pickup, repair and automatic merging for this repository. Existing workers finish and armed monitors keep observing their PRs. `pr-only` allows pickup and repairs while holding every merge, even when the ticket carries a grant.

| To stop… | Do this | Takes effect |
|---|---|---|
| All merging, everywhere | `cenci automerge off` (sets `automerge.enabled: false`) | Next tick, including a tick already mid-evaluation |
| Merging for one repo | Remove/narrow the repo's `automerge` block on the base branch | Next tick |
| Merging for one ticket | Remove `automerge:ok` from the issue | Next tick |
| Autonomous planning, everywhere | `cenci dispatch plan-refined off` | Next pass |
| Autonomous planning for one repo | Push `planning.autonomy` off `"lean"` to the default branch | Next pass whose fetch confirms the remote default-branch tip |
| Autonomous planning on this machine only, while a human is around | `cenci planning attended on` | Next dispatch pass; and the next planning session you launch |
| Pane questions for one repo | Remove `dispatch.repos[].stopQuestions` or set it to `"ticket"` | Next dispatch pass; a session already waiting keeps waiting |
| Lean refinement for one repo | Set `refinement.autonomy` to anything other than `"lean"` | Next `/cenci:refine` |
| Applying refinement without final review | Set `refinement.confirmBeforeApply: true` | Next `/cenci:refine` |
| New refinement automerge grants | Set `refinement.automerge: "off"` | Next `/cenci:refine`; existing grants remain until re-refined or removed |
| All dispatch | `cenci dispatch loop off` | Immediately; in-flight sessions finish |

A revocation pushed to the default branch is honored even if your local checkout still
has `"lean"` cached — the remote object is the only authority. Deleting or renaming the
remote default branch is honored too: the local `refs/remotes/origin/<default>` copy is
only trusted while it matches the remote's current default-branch tip, so a deleted,
renamed or unconfirmable remote default branch (including a custom `remote.origin.fetch`
that never updates it) denies unattended planning with `fetch_unconfirmed` until a pass
confirms the tip again.

## Known limits

Accepted and documented, not bugs:

- **Re-plans are unbounded.** Nothing caps how often a ticket whose plan stays released
  can be re-planned; one that ends held, or crashes after `cenci pipeline reset`, waits for you. A
  successful re-plan rewrites the plan's commit baseline, which self-limits the common
  case, but an over-broad `stalenessPaths` can re-plan repeatedly. `concurrencyCap` is
  the default rate limiter, and `dailyQuota` adds a daily limit only when you set one;
  raising `planStalenessTolerance` raises the trigger threshold.
- **Sibling serialization is inert for planning pickups.** It's derived from plan-file
  front matter, which doesn't exist yet for a `Refined` ticket, so several children of
  one parent can enter planning in the same pass. Declared blocked-by chains
  still serialize.
- **A persistently failing resume can loop.** A session that claims `Working` and then
  fails restores `Input Needed` in-session, so dispatch re-resumes it next pass, with
  no attempt counter guarding that specific loop. Bounding it is deferred.
- **Staleness is scoped, not absolute.** A plan whose `stalenessPaths` under-scopes its
  real dependencies can report `fresh` while a relevant change landed outside that
  scope.
- **Merge state can lag by one probe interval, or by one supervision interval with the
  probe off.** babysit re-evaluates on its own cadence (`babysitInterval`, default `15m`),
  and a quiet supervisor backs off up to `babysit.maxInterval` (default `60m`). While it
  sleeps, a PR probe (`babysit.probeInterval`, default `2m`, minimum `1m`) checks the head,
  the check rollup, mergeability and the comment count, and a change ends the sleep, so a
  PR can sit merge-ready for up to one probe interval. With `babysit.probeInterval` set to
  `"off"`, or a sleep no longer than the probe interval, it can sit for up to one
  supervision interval, which is up to `babysit.maxInterval` while backed off. A failed
  probe never wakes the supervisor, so it falls back to that same bound. To check now, run
  `cenci babysit wake <pr>` on the host; the supervisor ends its wait within 5 seconds.
  See [`watch/docs/babysit.md`](../watch/docs/babysit.md#waiting-between-ticks-ceiling-probe-and-wake-1712).
- **A `BEHIND` branch is updated once per (head, base) pair, and some cases still need
  you.** A clean `BEHIND` PR (`MERGEABLE`, no live branch writer) gets one server-side,
  head-pinned, non-force update from babysit (`updatePullRequestBranch`, merge method,
  `expectedHeadOid` set to the observed head); it never rebases, force-pushes or grants
  merge permission, and it runs with automerge on or off. The merge gate holds
  `PR branch is behind base` only while `mergeStateStatus` is `BEHIND`; once the head
  moves, the `ci` and `review` stages and the pre-merge recheck gate the new head's
  checks and feedback before any merge. A conflicting PR goes to the bounded
  `merge-repair` episode instead, and a live repair or branch writer defers the update.
  A rejected update is one failed attempt, a new base gets one new attempt, and three
  consecutive failures hold at `input needed: branch update attempts exhausted`; a fork
  PR, a merge-queue PR or a branch-protection refusal holds at `input needed: branch
  update unsupported (<reason>)`. Update the branch yourself, then `cenci babysit reset
  <pr>` re-arms it (`/cenci:sync` remains the manual way to rebase).

### Model fallback on flagged requests

Claude Code re-runs a flagged request on an older fallback model, and the session then stays on that model until someone runs `/model`; in an unattended run nobody sees the transcript notice. Verdict: a flag-triggered fallback **is** detectable without reading the transcript, because Claude Code's `PostModelSwitch` hook fires for it and reports `source: "auto"`, while an explicit `/model` or SDK switch reports another value.

That verdict comes from inspecting the shipped Claude Code bundle (version 2.1.319) and the hooks reference, not from a live flagged request, which was deliberately never provoked.

`switchModelsOnFlag: false` does not avoid the problem in non-interactive mode: a flagged request then ends the turn with a refusal instead of falling back. That is a refusal, not a model switch, so nothing is recorded for it. cenci does not change `switchModelsOnFlag`.

`cenci notify` records each `PostModelSwitch` event in a bounded per-session store under the session's own state directory, and forwards it to the daemon. The stored record survives a daemon restart and the paneless-session TTL; the daemon's own copy does not. It is shown in three places:

- **`cenci status`** — an indented `<previous> → <new>` line under the session (`+<n> more` past the cap). The switch never changes the session's status.
- **Widget JSON** — a per-session `model_switches` field, omitted when the session has none.
- **PR body** — Phase 9 reads the record with `cenci daemon model-switches` and writes a `## Model switches` section with one `Model switch: <from> → <to> (main session)` or `Model switch: <from> → <to> (subagent <agent_type>)` line per switch, ` — fallback` appended only when the source is `auto`, and `Model switch: +<n> more` past the cap. When the record cannot be read, the section says `Model switch status unknown`, never that no fallback happened. A session with no recorded switch gets no section.

Residual gaps:

- **Codex and OpenCode** have no flag-fallback behavior and register no `PostModelSwitch` hook, so their runs emit neither a switch line nor the unknown line.
- **Refusal mode** (`switchModelsOnFlag: false`, non-interactive) ends the turn with a refusal that this feature does not surface.
- **Cross-session resume.** The record is keyed by the Claude Code session id that runs Phase 9 and its subagents. A pipeline resumed in a fresh session, or after `/clear`, under-reports: earlier sessions' switches are not listed.
- **Automatic restores.** Claude Code also reports a restore to the earlier model as `source: "auto"`, so a restore reads as a fallback line too.
- **Sandboxes** carry the last published cenci-watch plugin, so the hook reaches a sandbox only after the release that registers it.
- **Status and widget are not durable.** They come from the daemon's in-memory copy, which is gone after a daemon restart or when the session ends. Only the PR line comes from the durable hook-side store.
- **The hook-side store is best-effort.** A switch can be lost, and Phase 9 then reads "no record", not "unknown". The CLI reports "unknown" only when:
  - the session id is missing or invalid;
  - the state directory cannot be resolved;
  - the store is untrusted (a symlink, not a directory, foreign-owned, or group- or other-writable);
  - a record is unreadable or corrupt;
  - a marked failed write (`.incomplete`) exists.

  These read as "no record", not "unknown":
  - a hook payload that does not decode (for example a wrongly typed `agent_id`, `cwd` or `session_id`, or a truncated stdin);
  - a payload with a missing or invalid session id;
  - a state directory that cannot be created or written (full or read-only disk, no permission);
  - a marker that could not be written;
  - a hook that cannot run (binary missing, or a plugin-local `cenci` older than the manifest);
  - a record or marker removed by pruning (older than 14 days, or past 256 sessions; a pruned marker turns an earlier "unknown" into "no record").
- **Excluded directories.** Sessions under a `watch.excludeCwd` directory are not recorded.
- **Unseen sessions.** A switch event for a session the daemon has not seen shows a session entry with no status until its next event.

Automerge and babysit gating are unchanged by a fallback. To put a session back on its configured model, run `/model`.

## Where the details live

| For… | Read… |
|---|---|
| The full board lifecycle, labels, and every transition | [Orchestration recipe](orchestration.md) |
| Dispatch gates, pickup rules, reconciliation, config reference | [cenci-watch README — Auto-dispatch](../watch/README.md#auto-dispatch-cenci-dispatch) |
| Giving one machine its own milestone or label queue | [cenci-watch README — Machine-local filters](../watch/README.md#machine-local-filters) |
| Every automerge condition, in full | [cenci-watch README — Automerge](../watch/README.md#automerge-cenci-babysit) |
| The `automerge` config schema, field by field | [configure skill](../flow/skills/configure/references/config-schema.md) |
| Every setup control's default, owner and disposition, and the rollback of a deprecated choice | [Configuration defaults](configuration-defaults.md) |
| Lean refinement as the refine skill executes it | [Refine skill](../flow/skills/refine/SKILL.md) |
| Lean planning as the planner actually executes it | [Phase 1 — Plan](../flow/skills/implement/phases/phase-1-plan.md) |
| How a session resolves attended vs. the repo's autonomy | [Phase 1 — Plan, `## Resolve Planning Autonomy`](../flow/skills/implement/phases/phase-1-plan.md) |
| Which test pins which claim on this page | [Pipeline coverage map](pipeline-coverage-map.md) |
| Where the supervisor runs, forwarded arming, and the arming/host verification recipe | [cenci-watch README — Automerge](../watch/README.md#automerge-cenci-babysit) |
| What a flag-triggered model fallback looks like in status, the widget JSON and the PR body | [Model fallback on flagged requests](#model-fallback-on-flagged-requests); the PR line as the pipeline writes it: [Phase 9 — PR](../flow/skills/implement/phases/phase-9-pr.md) |
