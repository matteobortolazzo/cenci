# Board-orchestration recipe

> The board dispatches the work. The workflow owns the decisions. The container is
> the security boundary. The watcher routes your attention.

This is the supported recipe for driving the whole package from a
[lazyboards](https://github.com/matteobortolazzo/lazyboards) kanban board — the
orchestration layer that sits on top of cenci (workflow), cenci-watch (attention),
and cenci-sandbox (isolation). See the [root overview](../README.md) for the
architecture; this document is the wiring. For the opt-in switches that let this
lifecycle run unattended — self-approving plans, dispatch-started planning sessions,
and automerge — start at [The autonomous loop](autonomous-loop.md).

Every card is a GitHub issue. A keypress on a card dispatches a coding-agent workflow
into a detached tmux window; the agent moves the card across the board by relabelling
the issue; live status flows back onto the card. Nothing here is bespoke to one
machine — the pieces are `cenci run` (the launcher), the cenci workflow skills (the
workflows), and the per-repo committed `.lazyboards.yml`. lazyboards is an optional
separate project, not a fourth installed layer — the cenci installer offers to
install the binary for you (or later: `cenci-installer --lazyboards`).

## The state machine: columns are labels

A lazyboards column **is** a GitHub label. Placement is by label name, matched
case-insensitively:

- an issue with no matching label lands in the **first** column;
- an issue with one matching label lands in that column;
- an issue with several matching labels lands in the **rightmost** matching column.

So the board and the cenci workflow skills share one vocabulary: the skills relabel the
issue, and the card moves on the next refresh. The lifecycle is:

```
New → Refined → Planned → Working → In Review → Implemented
```

| Transition | cenci skill | Label change |
|---|---|---|
| New → Refined | `/cenci:refine` | `+Working` while running, then `+Refined` `−Working` |
| Refined → Planned | `/cenci:implement` planning | Persists `.plans/<id>-*.md`, then `+Planned` `−Working` (trivial-ticket fast path and lean planning with no escalations: `Working` is retained, not removed — see note below) |
| Refined → Working (planning pickup) | `cenci dispatch` (planning pickup, `dispatch.planRefined: true`) | `+Working`; `Refined` retained — no plan file existed yet, so `cenci run implement <n>` launches a fresh planning session unattended, in lean-planning repos only |
| Planned → Working | plan-file implementation or `cenci dispatch` pickup | `+Working`; `Planned` remains as a milestone |
| Planned → Working (re-plan) | `cenci dispatch` (autonomous re-plan, `dispatch.planRefined: true`) | `+Working`; `Planned` retained — the existing plan was stale (past `planStalenessTolerance`) and its authorization releases it, so `cenci run implement "<n> replan"` relaunches planning against it unattended instead of terminally skipping. A held plan, or one changed or unrecorded below `plan_approved`, skips as `plan stale, re-plan blocked: <reason>` |
| Working → Input Needed (escalation) | `/cenci:implement` planning (unattended, `planning.autonomy: "lean"`) | Persists a draft `.plans/<id>-*.md` (`status: awaiting-input`), then `+Input Needed` `−Working` (`Refined` retained) |
| Input Needed → Working (resume) | `cenci dispatch` (auto-resume) or a manual `/cenci:implement <id>` re-run | `+Working` `−Input Needed` (atomic, one label call) once a qualifying human reply is detected after the escalation anchor (dispatch only while no trusted gate stop follows that anchor); `Refined` retained. Reverses to `+Input Needed` `−Working` on a failed auto-resume launch (unless the tmux window was demonstrably created) or on the reconciler's bounded interrupted-resume recovery |
| Working → In Review | `/cenci:implement` phase 9 | `+In Review` `−Working` when the PR opens |
| In Review → Implemented | `/cenci:babysit` (on PR merge, including merge-time split-parent reconciliation); `/cenci:close` (a split parent, after its coverage review) | `+Implemented` `−In Review` |

`automerge:ok` is a per-ticket grant governed by `refinement.automerge: "eligible"`
and each ticket's eligibility, never inherited. The default `"off"` withholds it.
Planning autonomy and attended mode do not participate in this decision. A split
child and a followup ticket never inherit the parent's grant.

Refinement applies once its questions and checks are complete, without a redundant
confirmation. `refinement.confirmBeforeApply: true` restores final review. Both
paths validate the proposal and recheck ownership, labels and dependencies before
the first mutation; the write order remains claim, `Working`, body/children,
final labels. Configure offers these controls independently.

`In Review` is applied when the PR **opens**, not when it merges — so a PR still
looping through review is visibly distinct from a merged one. `/cenci:babysit` owns
the final swap: it watches the open PR and, on merge, replaces `In Review` with
`Implemented` on only the closed issues in the PR's own repository (including a parent ticket reached via
`Fixes #<parent>` — written only after phase 9's Parent Close Gate verified the
parent's acceptance criteria against delivered evidence, and reconciled to the
current verdict on every re-entry rather than trusting an earlier attempt's write;
on gaps the last-child PR references the parent as `Related to` and the parent
stays open with a gap comment). PR-open never applies `Implemented`.

Parent completion is never inferred from a plan-time `isLastChild` value alone:
on every merged PR, babysit separately reconciles split-parent completion at merge
time from the live native GitHub parent/sub-issue graph. For each closed issue's
native `parent`, once every native sub-issue on that parent reads closed, babysit
closes a parent only when the merged PR closes it after a passed Parent Close Gate, and otherwise holds it for `/cenci:close <parent>`.
The Parent Close Gate holds every UI parent for `/cenci:close <parent>`, even when every criterion is met, because it cannot prove the required screenshots.
The merged PR's closing issues are matched by node ID. When two sibling PRs are open
at the same time, neither run can know it is last, so no audit runs automatically:
the parent is held, babysit prints the reason and posts a `parent-unaudited` comment
on it, once per review round. A live `parent-gap-report` marker (the same one the
Parent Close Gate posts above) takes precedence: the parent is left open and reported
as held for human triage, and a stale gap report holds it until a human resolves it.

The explicit way to resolve a held parent — or to close any split parent with the
coverage review on record — is `/cenci:close <parent>`: it refuses while any child is
open, has the acceptance reviewer compare the parent's original acceptance criteria and
edge cases item by item against the **merged** child PRs and their tests and docs (never
the child issue bodies), posts the result on the parent as a
`<!-- cenci-parent-close-review -->` comment, creates a new child under the same parent
(with the parent's milestone) for every partial or missing item and exits without closing,
and closes the parent only when zero items are partial or missing;
a UI parent closes only when its required screenshots are present as well,
and one that lacks only those is left open with the review posted and no new child.

`/cenci:babysit`'s merge is squash-only — no other merge method is ever
issued — and its evaluation immediately before issuing the merge command
rereads authoritative, current feedback and CI state (reviews, inline
comment threads, check runs) rather than trusting an earlier pass's
verdict; a thread resolved-then-reopened, or a check that regresses,
between the first pass and the merge attempt holds the merge and returns
to pending instead of merging on stale evidence
(`docs/pipeline-coverage-map.md`).

The `Refined → Planned → Working` transitions collapse into a single session on two
triggers: a ticket judged trivial by `/cenci:implement`'s Trivial-Ticket Triage, or a plan
produced under `planning.autonomy: "lean"` that comes back with no escalations (the Lean
Approval Path). In both cases there is no stop-and-relaunch between `Planned` and `Working`,
since planning and implementation run back-to-back without a human plan-review gate in
between. The labels and board columns themselves are unchanged; only the number of
sessions/relaunches differs.

The `Working → Input Needed` transition is the opposite case: `planning.autonomy: "lean"`
produced a plan that *does* have an unresolved escalation in an unattended run. The session
removes `Working` and keeps `Refined` — the ticket is no longer actively being worked (a
human's reply on the ticket is now the blocking dependency), but it was already refined
before the run started, so that milestone marker stays. Removing `Working` here is
deliberate, not cosmetic: a `Working` ticket whose tmux window/session has died is exactly
what the dispatch reconciler's crash-recovery retries (see `watch/docs/dispatch-reconcile.md`);
leaving `Working` on an escalated ticket would make it a retry candidate instead of the
human-input candidate it actually is. A human answer on the ticket, followed by a fresh
`/cenci:implement` session, resumes from the draft plan.

The `Input Needed → Working (resume)` transition is the round trip back, and it no longer
requires that manual re-run: `cenci dispatch` now probes every `Input Needed` ticket for a
qualifying human reply on the escalation comment — its anchor identity is the exact,
immutable numeric comment ID persisted in the draft's front matter (`escalationCommentId`),
verified by the matching `escalationNonce` marker in that comment's body, not a scan for
"the last comment that looks like an anchor" (ticket #849 hardens this after verifying the
pre-#849 marker-only anchor would silently never resume under an ordinary, non-bot-shaped
`gh` identity). A qualifying reply is positioned after that verified anchor, marker-free,
not authored by a `*[bot]`/`app/*` login or the REST API's `user.type == "Bot"`, posted
by an author whose association is one of `OWNER`, `MEMBER`, or `COLLABORATOR` (ticket #882:
a coarse prefilter only, never final authorization), AND currently holds `admin` or `write`
permission on the repository, resolved via `gh api repos/<owner>/<repo>/collaborators/<login>/permission`
(the endpoint's authoritative top-level `permission` field; `role_name` is never consulted).
A read/triage collaborator, a removed collaborator, or an organization member without this
repository's write access is denied even with an otherwise-qualifying association — and any
permission-probe failure (API error, timeout, truncated output, malformed JSON, a missing
`permission` field, or an unrecognized value) fails closed with its own distinct reason,
exactly like an unresolved comments probe. Permission is resolved fresh every pass — never
cached across passes, never treated as still current from an earlier resume. A trusted
`<!-- cenci-gate-stop -->` comment after the anchor ends this auto-resume (#2081). When a reply
qualifies and no such stop exists, dispatch swaps `+Working` `−Input Needed` in one atomic label call (`ticket #853`: the same
transition contract the manual `/cenci:implement <id>` re-run's `pipeline label --transition
working` uses) before relaunching the planning session against the persisted
`status: awaiting-input` draft. A draft whose anchor fields are missing, malformed,
or unverifiable (the stored comment ID absent from the thread, or its body lacking the exact
nonce marker) fails closed instead — dispatch never repairs an anchor itself, it only reports
the gap; repair is a separate, human-triggered `/cenci:implement <id>` run. This is the same relaunch shape
as an ordinary `Planned` pickup, just pointed at a draft instead of a finished plan. The relaunch
names the one authorized reply (an `answer-comment=<id>` token on the launch argument), and the
session re-checks that comment against GitHub and reads only its body, never the rest of the thread (#910).

**Failed-launch rollback and interrupted-resume recovery (ticket #853).** A resume launch
that fails to spawn a tmux window at all rolls the claim straight back to `+Input Needed`
`−Working`, so the ticket stays resumable on the next pass. A launch failure that happens
*after* the window was demonstrably created (e.g. the trailing `set-window-option` call)
instead retains `Working` — the session may well be alive — and leaves recovery to the
reconciler: a dead `Working` ticket whose matched plan is still `status: awaiting-input` is
classified as an interrupted resume, not an ordinary crashed implementation run, and is
restored to `+Input Needed` `−Working` rather than ever being converted to `+Planned` (which
would silently discard the still-open escalation). This restore is bounded by the same
durable attempt budget ordinary retries use — once exhausted it escalates to
`dispatch-failed` like any other stranded `Working` ticket instead of restoring indefinitely
(see `watch/docs/dispatch-reconcile.md`).

The relaunched session's re-delegation to the planner is freshness-aware, not an
unconditional "no re-exploration" rule: `cenci pipeline plan-check` computes a git-only
`draft_freshness` verdict (`fresh`/`stale`/`unknown`, the latter treated exactly like
`stale`) by counting commits behind the draft's `planCommitSha`, scoped to its
`stalenessPaths`. On `fresh` the session re-delegates with the draft's
`## Architectural Context` as its prior exploration and no re-exploration — the classic
no-re-exploration contract. On `stale`/`unknown` it instead routes through an autonomous
re-plan, passing the human's already-collected answers as fixed decisions (never re-opened)
while the planner re-explores the codebase for its architectural context; the draft's
original `planCommitSha`/`stalenessPaths` are preserved verbatim on the fresh path and
regenerated on the re-plan path, so the SHA itself can never be spoofed to claim a freshness
it doesn't have. Freshness is fresh/stale relative to the plan's declared `stalenessPaths`,
not an absolute guarantee that no relevant code changed elsewhere: a plan whose
`stalenessPaths` under- or mis-scopes its actual dependencies can still return `fresh` while a
relevant change lands outside that declared scope. Either way, the session appends the human's
answers to the ticket's `### Decisions`
section, and either finalizes the plan (`+Planned` `−Working`, same as any other planning
session) or re-escalates with a follow-up comment and a new trusted anchor when the answers
are incomplete or a re-plan surfaces a new escalation — it never guesses. This mirrors the
collapsed `Refined → Planned → Working` sessions above in spirit (no human plan-review gate
on the relaunch), but it is a distinct case: the plan itself was already escalated once, so
this round trip can repeat if answers stay incomplete, bounded by dispatch's existing
concurrency/budget/quiet-hours gates.

**Resume/escalation abort is restored in-session, not by the reconciler (ticket #880).** Every
hard stop after the `Working → resume` claim above — across the re-escalation round trip, the
unattended escalation path, and the human-triggered anchor-repair path — restores
`+Input Needed` `−Working` on a valid `status: awaiting-input` draft *before that same session
stops*, not by waiting on a later pass. One exception (#2081): an unattended gate stop whose comment
could not be posted leaves `Working`, so the reconciler's retry budget bounds the relaunches once the
pane is closed. The dispatch reconciler's interrupted-resume recovery
(described above) remains a backstop for a genuinely dead tmux window past its grace period,
never the normal abort mechanism a clean-but-failing session relies on. One consequence is
accepted deliberately rather than mitigated in this ticket: because restoring `Input Needed`
leaves the anchor and the human's already-collected answer unchanged, `cenci dispatch`
re-resumes the same ticket on its very next pass — a persistent failure loops
restore-then-re-resume unbounded, with no attempt counter guarding it (unlike the reconciler's
own `RetryBudget`-bounded dead-window recovery). Bounding this loop is deferred to a later
ticket in the #661 series.

**Stage-aware pickup closes the loop (ticket #828).** With `dispatch.planRefined:
true` in a repo's `dispatch` config, `cenci dispatch` no longer stops at `Planned`
tickets: a `Refined` ticket with no plan file yet becomes a planning pickup (the
`Refined → Working (planning pickup)` row above), and a `Planned` ticket whose
plan has gone stale — the routine case after an automerged dependency PR shifts
the shared files a sibling plan touched — becomes an autonomous re-plan (the
`Planned → Working (re-plan)` row above) instead of a terminal `plan stale,
re-plan` skip, provided the plan's authorization is non-held and matches its
current bytes (#2081). A held stale plan, or one changed or unrecorded below
`plan_approved`, waits for a human. Both launch the same `cenci run implement` command an ordinary
pickup does, under every other gate (assignee, dependency, sibling
serialization, capacity, budget, quiet hours) unchanged. Chained end to end,
this closes the full autonomous loop: refine → plan → implement → PR →
automerge → next dependent ticket's released stale plan self-heals and gets re-planned
→ implemented in turn, with no human touch between refine and merge while no
plan is held. This is
**lean-planning repos only**: `dispatch.planRefined` remains a fleet-wide kill
switch, but it is no longer sufficient authorization on its own (#851) —
dispatch also reads the repo's own committed `planning.autonomy` setting from
`.cenci/config.json` at the confirmed object ID of the remote's `main` tip
(never local `HEAD`, never the working tree, and only when this pass's `git
fetch origin` actually succeeded and `git ls-remote` confirmed that tip — #877,
#903) and requires the literal value
`"lean"` before treating a planning pickup or autonomous re-plan as authorized;
a missing, unreadable, malformed, or non-`"lean"` repo config denies both, with
its own distinct skip reason, and so does a fetch failure or an unconfirmable
remote `main` this pass (a
distinct, retryable reason — ordinary `Planned` pickup in the same repo is
unaffected). A repo's own unpushed local commits can never grant or revoke this
authorization; only the fetched remote object counts. A planning pickup or
re-plan is also held unless the ticket author and every commenter currently hold
`write` or `admin` (#847; see the "Trust boundary" note in
[the autonomous loop guide](autonomous-loop.md)). See [cenci-watch's
README](../watch/README.md#planning-pickup-and-autonomous-re-plan) for the
sibling-serialization and unbounded-re-plan limitations this loop accepts.

**`Working` is transient activity, not a persisted handoff.** lazyboards'
`working_label` (default
`Working`) renders a spinner on any card carrying that label **without** moving it,
and hides the label from the card's dot display. Each skill adds `Working` when it
starts and removes it when it hands off, so a card shows "an agent is on this right
now" while staying in its current column. `Planned` is the durable handoff and can be
picked up automatically by cenci dispatch.

**One GitHub assignee is the exclusive ticket owner.** Ticket-mode `refine` and
`implement` workflows claim an unassigned issue for the active `gh`
account, but never replace an existing assignee. They stop on foreign or multiple
assignees. Split children remain unassigned until their
own workflow starts. Dispatch applies the same rule: only a `Planned` ticket solely
assigned to the active `gh` user is eligible, so teammates can run independent
dispatch loops without selecting each other's work.

## The join key: `<number>-<skill>`

The ticket number ties the three layers together — the board card, the tmux window
the agent runs in, and the watcher's status snapshot:

```
board card  ──dispatch──▶  tmux window  ──daemon──▶  status snapshot
 issue #42                  42-implement               window_name: "42-implement"
```

`cenci run` names a numbered ticket's window `<number>-<skill>` — the skill is
the running workflow (`refine` / `implement`) — and sets
`automatic-rename off`. These names are short and uniform, so many tabs fit on the
tmux status line at once. When the cenci daemon later tracks that window it sees
the manual name and preserves it instead of overwriting it with the detected task — so
`<number>-<skill>` flows through to the snapshot's `window_name`, which lazyboards
reads over the public watcher client (`pkg/watch`,
[#39](https://github.com/matteobortolazzo/cenci/issues/39)) to badge the card.
See [cenci-watch's README](../watch/README.md#the-join-key-survives-the-daemon)
for the daemon side.

**lazyboards matches by ticket-number prefix.** Because the running skill isn't part
of a card's identity, lazyboards joins a snapshot window to a card when the window
name equals `<number>` or starts with `<number>-`, rather than reconstructing the full
name. The prefix boundary (`23-`) keeps card `#23` from matching `230-refine`. This is
backward-compatible with the older `<number>-<slug>` names, so it never needs to know
which skill is running.

**Herdr observations are display-only.** The Watch socket lists Core agents
under `herdr.machines` with local or machine-qualified terminal addresses.
Numbered Herdr launches also carry a display label for the agent and, when a
single GitHub origin is known, `cenci.repo`. That key is the first 16 bytes of
SHA-256 of lowercase `owner/repo`, encoded as 32 lowercase hex characters.
A tracked launch's name ends in `-<8 hex>`, for example
`42-implement-d782c874`; untracked launches keep the bare `42-implement`.
Board clients match the `<number>-` prefix together with `repo_key`, so the
same number in a different repository stays off the card. The key is
omitted from widget JSON. Neither labels nor observed status establish local
ownership. Only the local registry supplies workflow and cleanup targets.
The exception is a local run whose `cenci run` launch record the daemon has
verified: it gets a window entry of its own, and while it waits for input it
counts toward `dispatch.needInputThreshold`, so at the default of `1` it pauses
new pickups in every repository. It waits for input when its program or a helper
reports `blocked`, or its linked, current hook session needs input. Its ticket's
worktree is kept as `in use` until the run is proven exited, even while the daemon
still lists the finished terminal's row. The [observation guide](../watch/docs/herdr-observation.md#degraded-cases-and-recovery)
covers the degraded cases, including the pause lifting while Core is
unreachable.

## The board config

`/cenci:configure` generates the whole per-repo `.lazyboards.yml`, including its
`columns:`, when you answer its board-config question (step 5f — see
`flow/skills/configure/phases/lazyboards.md`). The file is self-contained and needs no other
config: lazyboards merges scalar fields and the `keymaps:` tables across a global
and a local config file, with local keys winning, so a stray machine-global
`~/.config/lazyboards/config.yml` is harmless — nothing in it can override what's
generated here.

**Everything is bound in the `keymaps:` namespace.** `columns:` is the board
layout — a bare name list, with each column's bindings living under
`keymaps.columns.<name>` (matched case-insensitively, and applied to the card list
and the detail panel alike).

The excerpt below — the two agent-launch actions (`C` Claude, `X` Codex), the `New`
column's `R` (Refine) and `M` (Refine in Claude) actions, and the auto-close
`cleanup` — is emitted in every generated `.lazyboards.yml`. `C`/`X` go in **both**
`keymaps.normal` and `keymaps.detail`, so they fire whether the card list or the
detail panel is focused; `R` and `M` live under `keymaps.columns.New`; `cleanup` is a
top-level scalar, outside `keymaps:`, because it is not a key binding:

```yaml
keymaps:
  # Board-level agent launchers. Emitted in BOTH tables so they fire whether the
  # card list or the detail panel is focused. `window:` opens a tmux window and
  # `focus: true` switches to it; lazyboards builds and escapes the tmux call.
  normal:
    C: { name: Claude, type: shell, window: "claude", focus: true, command: "cenci open --agent claude" }
    X: { name: Codex, type: shell, window: "codex", focus: true, command: "cenci open --agent codex" }
  detail:
    C: { name: Claude, type: shell, window: "claude", focus: true, command: "cenci open --agent claude" }
    X: { name: Codex, type: shell, window: "codex", focus: true, command: "cenci open --agent codex" }

  # Per-column overlays — these apply to normal + detail only, matched
  # case-insensitively against the column names declared in `columns:`.
  columns:
    New:
      R:
        name: Refine
        type: shell
        command: "cenci run refine {number}"
      M:
        name: Refine in Claude
        type: shell
        terminal: true
        command: 'cenci run refine {number} --agent claude --remote-control; s=$?; echo "Press Enter to return to the board"; read -r answer; exit "$s"'

# Auto-close a card's agent window when its ticket closes. `cleanup` stays a
# top-level scalar — it is not a key binding and has no place in `keymaps:`.
cleanup: "cenci close {number}"
```

**Per-column bindings** dispatch a workflow onto the selected card. The generated
keys are single letters (`R`, `M`, `I`) — any key of any case can be bound, there
is no reserved namespace; `cenci run <workflow> {number}`
builds the `<number>-<skill>` window and launches the agent.
`cenci run` chooses `refine`/`implement` from its built-in Claude templates
with zero extra config.

**`M` (Refine in Claude)** starts the same attended refinement for the selected `New`
card in the Claude app, or reopens it when one is already running. It reopens a running
refinement in the Claude app only when that run was started with Remote Control;
otherwise the `reopen:` line names only the terminal. `M` runs
`cenci run refine {number} --agent claude --remote-control` with `terminal: true`, so
the `launched`, `active`/`starting` or `unknown` result and its `reopen:` line show in
lazyboards' own terminal (a plain buffered shell action's output is discarded). It then
waits for Enter and exits with `cenci run`'s own status. `--agent claude` is explicit
because `--remote-control` is Claude-only and the configured `defaultAgent` may be
Codex; `R` stays the plain terminal action for either agent. `R`'s command is
unchanged, but on a host whose run config sets `remoteControl.refine` to `true` it
requests Remote Control too (for an eligible Claude launch; otherwise it runs plain
after one `remote-control: off:` line). `R` has no lazyboards terminal (no `terminal: true`), so it shows no
result lines: use `M` or a terminal to see `reopen:`. Like every shell action,
`M` is stripped until `lazyboards trust` is run against the file (the key does nothing
and the compact menu does not list it). Setup and the phone handoff are in
[`docs/claude-mobile-refine.md`](claude-mobile-refine.md).

**`cleanup`** fires when a card leaves the column (detected on refresh). A single
top-level `cleanup` covers every column that doesn't define its own. `cenci close
{number}` is the supported reaper: it asks the daemon for the window's exact
`session:index` target (correct across tmux sessions) and refuses to kill a window
whose agent is still running or awaiting input (unless passed `--force`). A
busy-skipped window is self-healing: `cenci close` registers it with the daemon as
pending-close, and the daemon closes it itself the moment it observes that session's
end — no second `cenci close` invocation (from lazyboards or anything else) is
required.

The same hook covers the ticket's Herdr runs, found in the launch records of the
repository `cenci close` runs in. A number matches every workflow of the ticket,
including runs a person started with `cenci run`. It stops a verified run that is
`turn complete`, `workflow complete`, `interrupted` or `failed`, under no babysit
supervisor, and whose terminal reports `done`, `idle` or `error` to Herdr Core,
and prints `closed` once the exit is proven. Every other matching run is printed as `retained` or `unverified` with
what to do about it, and the hook then exits `1`. Unlike a busy tmux window, a
busy Herdr run is not retried yet. When git cannot read the checkout's GitHub
`origin`, no Herdr run is stopped; matching runs are listed, and only one left
open makes the hook exit `1`. `--force` ends an agent that is still working, and
its unsent work is lost: it overrides the status and babysit guards and the
`done`, `idle` or `error` check, never an identity check. `--dry-run` previews and exits
`0`, without reading what the terminal reports to Core. cenci never removes a
terminal from Herdr's list: the output names `herdr-core rm <address>` for one
still listed. See [Herdr runs](../watch/README.md#herdr-runs).

The `cleanup` hook only fires while a lazyboards instance is running. The daemon's
window-cleanup pass is the backstop for when none is: every `-window-cleanup-interval`
(default `2m`, `0` disables it) it closes the windows of tickets whose issue is closed or
whose closing PR has merged, under the same busy and babysit guards. It is additive and
idempotent alongside `cleanup`. A repo opts out with `windowCleanup.enabled: false` in
`.cenci/config.json`. Windows without a recorded launch checkout are skipped, and so is a
running window the daemon has not seen a hook event from since its last restart. A
retained window whose panes are all dead (for example under `remain-on-exit`, after
`SessionEnd` or a daemon restart) is found from tmux's own inventory instead and is
closed only on the same finished verdict. See
[Automatic cleanup of finished tickets](../watch/README.md#automatic-cleanup-of-finished-tickets).

The daemon reclaims disk the same way for worktrees: every `-worktree-cleanup-interval`
(default `10m`, `0` disables it) it removes the `.worktrees/*` checkouts of finished
tickets (idle at least 1h, clean, nothing unpushed) and of stale ones (idle longer than
`staleAfter`, default `7d`, with no unsaved work) across a persisted repo registry
(`$XDG_STATE_HOME/cenci/worktree-repos.json`, built from `dispatch.repos[].dir` and each
window's `@cenci-repo-dir`). A repo tunes or opts out with `worktreeCleanup.enabled` /
`worktreeCleanup.staleAfter` in `.cenci/config.json`. Every removal is logged with its
reason and bytes freed. A ticket with a Herdr run not proven exited keeps its worktree;
a finished terminal that Herdr Core still lists does not, once its run's exit is proven.
It fails closed: inside the sandbox, when the tmux window list cannot be read (anything
but "no server running"), or when the Herdr run records cannot be read, it removes
nothing. `cenci worktrees
ls|prune [--dry-run] [--keep-other-environment]` is the manual front end and `/cenci:sync`
the manual fallback, which removes worktrees only through
`cenci worktrees prune --keep-other-environment`. So sync keeps every worktree registered
in the other environment (host or sandbox), while the daemon and a plain `prune` judge one
whose directory is present here like any other. Known limitations:
an agent in a non-ticket window is protected only by the 1h grace and the
pane-directory check; worktrees with a submodule or a repo-configured clean/process
filter are never reclaimed (#1264); repos without a parseable `origin` are skipped. See
[Automatic worktree cleanup](../watch/README.md#automatic-worktree-cleanup).

`cenci close` also refuses to kill a window whose ticket is still owned by a live
`cenci babysit` supervisor unless the supervisor's PR reads fully CI-green —
including through the deferred pending-close path above, where the daemon re-checks
the guard instead of killing at `SessionEnd`. The guard is default-deny: failing,
pending, unknown, and "never polled" all block, not just failing/pending, subject to
the settle-grace escape below. This matters because Phase 9 now arms the supervisor
*before* relabeling the ticket `Working` → `In Review` (moving the card, which fires
`cleanup`): the guard is live before the label swap can ever move the card, so
cleanup can no longer reap the window while CI is still running and review feedback
has not arrived. The skip is reported, `--force` overrides it, and the close happens
by itself once CI passes or the supervisor stops. Caveats:

- **The daemon's re-check matches on ticket number alone.** A registered
  pending-close carries no repo, so two repos babysitting PRs that close the same
  issue number at the same time cross-match. The failure mode is benign — a window
  stays open a little longer — and `--force` overrides. `cenci close` itself does
  scope the match to the current checkout's repo root.
- **The guard reads babysit's on-disk state, refreshed once per supervision
  interval** (default `15m`), so a window can stay closable-but-open for up to one
  interval after CI turns green. That is deliberate: the close path must make no
  network calls, since lazyboards runs it on every board refresh. Everything unknown
  or unreadable fails *open* (closes), so machines that never run babysit are
  unaffected.
- **An `unknown` CI verdict blocks only up to `checksSettleGrace` (10 minutes)**,
  timed from when it was first observed for the current commit — not unbounded.
  This bounds both causes of `unknown` (a PR with zero checks configured yet, and a
  genuine `gh pr view`/`gh pr checks` read failure), so a lost network connection or
  bad `gh` auth cannot wedge a window open forever with no self-heal; past the
  grace the guard stops blocking even if the supervisor's own polls keep failing.
- **Arming from inside a sandboxed `/cenci:implement` run answers `confirmed` only
  once the host supervisor owns the PR.** Arming forwards to the host daemon, which
  (since #1786) waits for the spawned supervisor to record itself as the PR's owner,
  and the arming child has already written the state file the guard reads before it
  starts that supervisor. Any other answer (`pending`, `refused`, `unknown`) claims
  nothing, and Phase 9 reports the PR as not watched. The one residual gap, when the
  arming child's own `gh pr view` fails, and the full contract are in
  [`watch/docs/babysit.md`](../watch/docs/babysit.md#forwarded-acknowledgement-1786).

When no window or Herdr run matches at all, `cenci close` produces no output and
exits `0` — safe on cards that never had an agent, and quiet enough that lazyboards never
surfaces a legitimate no-op as a spurious warning. A raw
`tmux kill-window -t ={window}` still works but resolves bare names only within
lazyboards' own tmux session; the
[lazyboards README](https://github.com/matteobortolazzo/lazyboards#column-cleanup)
documents that sharp edge. lazyboards' own `session_max_length` default (40) already
matches cenci's window-name cap, so the `{session}` template variable names the
right window in actions that create one — no config needed to keep the two in sync.

**In Review actions are `scope: pr`**: they require the selected card to have a
linked PR (auto-detected from the issue timeline), run immediately with one PR, and
open lazyboards' PR picker with several. There is no global file in the recipe —
In Review actions are generated per-repo (next section); a repo with no runnable
project simply gets an In Review column with no actions.

**Per-repo worktree, run, and test actions are generated for you.** `/cenci:configure`
detects each project's serve **and** test command and writes a committed
`.lazyboards.yml` whose In Review actions open the PR's **registered worktree**
(`{pr_worktree}`, resolved from `git worktree list` at action time — never the main
checkout). **`W`** opens that worktree in a tmux window with a plain shell — no
command, no project path — and is always emitted regardless of whether any project
is runnable or testable. Per project, a separate action starts it (**serve**) or
runs its tests (**test** — `dotnet test`, `npm test`, `go test ./...`,
`ng test --watch=false`, …) in the same worktree. A one-keypress "run the PR's tests
before merging" is the payoff. The two differ in where they run, by what they are:
a serve action keeps running alongside the board in its own detached tmux window
(lazyboards' `window:`/`cwd:` fields, which build and escape the `tmux new-window`
call for you), while a test action takes lazyboards' own terminal (`terminal: true`)
so you watch it to completion with full output and get the board back when it exits
— no multiplexer required. lazyboards supports multi-key sequences, so serve
and test keys no longer compete with `W` or with each other for scarce single
letters: a single-project repo gets plain `S` (serve) and `T` (test); a monorepo gets
`S`/`T` plus a project mnemonic — `"S b"`/`"T b"` for a backend project,
`"S f"`/`"T f"` for a frontend project, or the project slug's first letter when
neither fits — skipping the board-level keys `C`/`X` claimed above and never reusing
`W`. Sequences are written space-separated (`"S b"`); the concatenated `Sb` spelling
is a single two-character key, not a sequence.
A key that is a strict prefix of another key in the same effective table — built-in
defaults included — is a load-time config error, not a dispatch quirk, so the whole
file fails to load. `Planned` also carries local
`E` (Edit plan) and `V` (View plan) actions that open the ticket's saved
`.plans/<number>-*.md` file in `$EDITOR` and a pager respectively — both in
lazyboards' own terminal, like its built-in card editor.

Configure evaluates lazyboards on **every** run: with no `.lazyboards.yml` it offers
to generate one; with an existing file it compares against the recommended action set
and either suggests the missing actions (e.g. an absent test action) or, when the
file is already complete, skips silently with a short log line. Because a local
`columns:` list replaces the global list entirely (it never merges), the generated
file declares every column and its bindings inline under `keymaps.columns`: `New`
gets local `R` (Refine) and `M` (Refine in Claude) actions, `Refined` gets a local `I` (Implement) action,
and `Planned` gets a local `I` (Implement)
action so an already-planned ticket can still be manually re-dispatched from the
board, plus `E` (Edit plan) and `V` (View plan) actions on its saved plan file.
`Implemented` is a label in the ticket lifecycle but not a board column — only
`New`, `Refined`, `Planned`, and `In Review` are generated. When a repo has zero
runnable projects, `In Review` still carries `W` (Open worktree) — there is no
Checkout PR fallback beyond it.

**`C` (Claude) and `X` (Codex)** are the two board-level actions in the generated
`.lazyboards.yml`, bound in `keymaps.normal` and `keymaps.detail`. Each opens a
fresh agent in a detached tmux window
via the sandbox launcher (`cenci open --agent claude`, `cenci open --agent codex` — each
agent's own default model, not a pinned shortcut) so you can start
an ad-hoc session from the board without leaving it. They take no card variables,
so they work whether or not a card is selected.

The dispatch loop is no longer a board action — toggle it from the CLI with
`cenci dispatch loop on|off` (the board still reflects its state live; see the
dispatch panel below). Likewise there is no built-in jump-to-agent or annotate
action; the `{comment}` **comment mode** (`alt+key` on any key that reads
`{comment}`) and the `{window}` variable remain available if you want to add your
own board-level action for either.

Available template variables: `{number}`, `{title}` (slugified), `{tags}`
(comma-joined labels), `{session}` (`<number>-<slug>`, capped at `session_max_length`),
`{window}` (live cenci window name, falling back to `{session}`), `{comment}`,
`{repo_owner}`, `{repo_name}`, `{provider}` — plus, in `scope: pr` actions only,
`{pr_branch}`, `{pr_number}`, `{pr_url}`, `{pr_title}`, and `{pr_worktree}` (the
absolute path of the PR branch's registered git worktree, which every generated
In Review action uses). Actions default to
`scope: card`; `scope: board` actions (no selected card) may not use card- or
PR-specific variables. See the
[lazyboards README](https://github.com/matteobortolazzo/lazyboards#template-variables)
for the authoritative reference. `{pr_branch}` and `{pr_title}` come from the PR's
author and are not shell-safe inside a double-quoted command string — lazyboards'
single-quote escaping only defeats a single-quote-context breakout, so a value nested
inside an outer double-quoted string can still carry `$(...)`, backticks, or `\"`
through to the shell. Prefer `{pr_number}` (always a plain integer) for any
custom `scope: pr` action that shells out.

### Trust: the generated file is inert until you trust it

A repo-local `.lazyboards.yml` is attacker-controlled the moment you clone someone
else's repo, so lazyboards gates shell execution behind an explicit trust grant.
An untrusted local file still loads and its non-executing settings still apply
(columns, labels, keymap rebinds onto built-in commands), but **every `type: shell`
binding and the `cleanup:` line are silently stripped** — with a notice — before
they can run. cenci's generated file is entirely shell actions plus `cleanup`, so
on a fresh clone it comes up completely inert: every key does nothing and no card
window is ever reaped.

The fix is one argument-free command, run once from the repo root:

```bash
lazyboards trust     # `lazyboards untrust` revokes it
```

Two properties matter for a committed, regenerated file like this one:

- **Trust is keyed on the file's exact content hash, not its path.** A single
  changed byte — a comment, a whitespace tweak, a reviewer's edit to the configure
  PR — produces a different hash and drops back to untrusted. So trust must be
  re-granted after the configure PR merges if review touched the file, and after
  any later `/cenci:configure` regeneration. Because the key is content and not
  path, the same bytes are trusted from any checkout or worktree of the repo.
  Review the file's `type: shell` actions and `cleanup:` (for example with
  `git diff`) before granting trust.
- **It is per-machine and per-person.** The trust store is
  `~/.config/lazyboards/trust.yml`; committing the config grants nobody anything.
  Every teammate runs `lazyboards trust` once on their own clone. The global
  `~/.config/lazyboards/config.yml` is never gated — you wrote it yourself.

See the [lazyboards README](https://github.com/matteobortolazzo/lazyboards#trust-model)
for the full model.

## Fleet dispatch from the board

Pressing `D` in lazyboards opens the dispatch panel for the current repo: it shows
enrollment state (`Enter` toggles it, backed by `cenci dispatch enroll|unenroll`)
and a read-only line for the daemon-owned dispatch loop. The board's `Enter` toggle
never passes `--session`, so a repo enrolled from the panel has no tmux session set
and dispatch will skip it — run `cenci dispatch enroll --session <name>` (or hand-edit
the config) once for that repo before it will dispatch. `o` triggers a one-off
`cenci dispatch` pass — fleet-wide, across **all** enrolled repos, picking up any
`Planned` ticket with an approved `.plans/<id>-*.md` file. The recurring loop is
toggled from the CLI (`cenci dispatch loop on|off`); while it's on, the status bar shows a
`⟳ dispatch` segment fed by the same watcher socket as the agent badges, so it tracks
the loop (and daemon reachability) live. Concurrency, quiet hours, and budgets live in
cenci's own `dispatch` config block — see the
[cenci-watch README](../watch/README.md#configuration-1).
On a host, `/cenci:configure` offers machine-local setup through `cenci autonomy setup`. Run it from the checkout on each PC that will run Claude Code.

## Dispatching into the sandbox

Sandboxed dispatch is the **default** — the cenci-sandbox container
([#29](https://github.com/matteobortolazzo/cenci/issues/29)) is the mandatory
runtime and the security boundary. A bare `cenci run implement {number}` already
launches inside the container, so a board action needs no extra flag:

```yaml
      I:
        name: Implement
        type: shell
        command: "cenci run implement {number}"
```

To escape to a host launch instead, pass `--no-sandbox` (or set `"sandbox": false` in
cenci's `~/.config/cenci/config.json`):

```yaml
      H:
        name: Implement (host)
        type: shell
        command: "cenci run implement {number} --no-sandbox"
```

The default routes the launch through the sandbox launcher (the same engine behind
`cenci open`), running the agent under `--dangerously-skip-permissions` with the
container as the security boundary. Status still surfaces on the **host** board: the
launcher mounts the host cenci socket
directory (not the raw socket file) into the container at `/run/user/1000/cenci`
and forwards `TMUX_PANE`, so the agent's hook events reach the host daemon and the join
key flows through unchanged. The card badges exactly as a host dispatch would.

## Mixed-agent boards

Prepare both client-local plugin stores once. The installer does this automatically
when both CLIs are present; manual setup is:

```bash
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci cenci-watch cenci-sandbox
codex plugin marketplace add matteobortolazzo/cenci
codex plugin add cenci@cenci
codex plugin add cenci-watch@cenci
codex plugin add cenci-sandbox@cenci
```

Codex then discovers the native `$cenci:*` skills directly from the plugin, and those
skills carry the procedure (see [`flow/docs/codex.md`](../flow/docs/codex.md) for the
skill list and what each supports today). The repository's `AGENTS.md` only needs short
guidance pointing at them, such as
[`flow/templates/agents-md-codex.md`](../flow/templates/agents-md-codex.md).

Which agent runs a card is a **per-dispatch** choice — pass `--agent`:

```yaml
      I:
        name: Implement (Codex)
        type: shell
        command: "cenci run implement {number} --agent codex"
```

A Codex card launches in Default mode. Standalone Implement and Refine
run directly under repository policy. Eligible lean plans continue through
implementation. An interactive plan waits for review. Choose explicit
Plan mode for a read-only proposal and the optional
[Plan, persist and apply](../flow/docs/codex.md#plan-persist-and-apply) handoff.

The state-machine labels are agent-neutral, so a board can dispatch some cards to
Claude Code and others to Codex and both drive the same columns. Instructions are
shared: each directory's `AGENTS.md` (canonical) is read natively by both Claude Code and
Codex, so a dispatched Codex card sees the same project context as a Claude Code card. A
`CLAUDE.md` or `CLAUDE.local.md` at or above the working directory makes Claude Code skip
native `AGENTS.md` loading; see
[`flow/docs/claude-instruction-files.md`](../flow/docs/claude-instruction-files.md). `cenci run`
ships built-in templates for both agents, Codex `refine` included, so no config file is
needed: a sandbox launch goes through `cenci open --agent codex -- <prompt>`. See
[cenci-watch's README](../watch/README.md#dispatching-workflows-cenci-run)
for config precedence and launcher flags.
