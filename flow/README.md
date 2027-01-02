# cenci — Engineering Conventions and Claude Code Workflow

> Part of [cenci](../README.md) — the **workflow layer**. See the root README for
> the one-command install and how the isolation, workflow, and attention layers fit together.

Turn a GitHub ticket into a tested, specialist-reviewed pull request while keeping
scope and planning decisions human-gated.

![cenci moves a ticket through human-gated refinement and planning, an autonomous engineering run, and PR follow-through](../docs/assets/cenci-pipeline.svg)

## How a ticket becomes a PR

1. **Refine the issue.** Clarify intent, write concrete acceptance criteria and edge cases,
   size the ticket (`S`/`M`/`L` with its bound — see [Ticket sizes](#ticket-sizes)), split
   work that exceeds L as a coverage exercise, and surface risks before implementation starts.
2. **Save the plan.** Planning produces a durable `.plans/` handoff that can be reviewed,
   resumed, or picked up by automatic dispatch — after checking the plan still fits the
   ticket's size evidence, resolving eligible human-accepted M-to-L corrections, and inventorying its delegation lanes.
3. **Run the engineering loop.** cenci creates an isolated worktree, proves the tests red,
   implements them green (every lane briefed with a context budget of about half its model's
   window), refactors, grades the result against the ticket item by item (the acceptance
   review), and only then runs security, quality, and silent-failure reviews.
4. **Open and follow the PR.** The pipeline rebases, pushes, and opens the pull request with
   its measured size and the acceptance table in the body; babysitting can then drive CI and
   review activity through merge. A split parent closes through `/cenci:close`, after a
   coverage review of its merged child PRs.

The implementation loop runs inside [cenci-sandbox](../sandbox/README.md), while
[cenci-watch](../watch/README.md) publishes live session state to tmux and optional
desktop surfaces.

## Start here

After the [one-command cenci install](../docs/getting-started.md), launch Claude Code
from the target repository and run:

```text
/cenci:configure
/cenci:refine 42
/cenci:implement 42
```

In Claude Code, paste `/cenci:refine 42` or say “Refine #42 and focus on
error handling.” If Claude receives the command as chat, it may ask for
permission to use the skill. Approve it to continue with the same ticket,
extra context and configured confirmation steps. No retyping is needed.

In Codex Default mode, run `$cenci:refine 42` or press **R** in Lazyboards
when Codex is the configured refiner. Standalone refinement uses the same
question and confirmation settings as Claude Code and updates the ticket
in the same run. Use `/plan $cenci:refine 42` for a read-only preview.

The complete interactive workflow is Claude Code-only today. Codex has the portable
engineering conventions and native workflow foundations described in
[the Codex guide](docs/codex.md).

## Workflow commands

| Skill | Description |
|-------|-------------|
| `/cenci:configure` | Interactive project setup: tech stack, sandboxing, MCP/LSP servers |
| `/cenci:orchestrate [issue\|pr\|milestone] <number> [goal]` | [Coordinate delivery](#temporary-workflow-coordinator), including sizing, splits and authorized merges |
| `/cenci:refine <ticket-id>` | Iterative ticket refinement until it's ready for planning |
| `/cenci:implement <ticket-id>` | Full pipeline: plan, test, implement, refactor, security review, code review, lessons, PR |
| `/cenci:refactor [scope]` | Analyze a codebase with specialized subagents and propose refactoring tickets |
| `/cenci:review <pr-number \| file-paths>` | Review code with specialized security, quality, and silent-failure subagents; in PR mode the acceptance reviewer grades the PR against its ticket first |
| `/cenci:close <parent-ticket-id>` | Close a split parent only after every child is closed and the acceptance reviewer has compared the parent's original criteria and edge cases, item by item, against the merged child PRs — a partial or missing item becomes a new child instead |
| `/cenci:address-review <pr-number> \| --notes <abs-path> [--worktree <abs-path>]` | Address PR review comments — fetch, evaluate, fix, reply, push, re-request review. `--notes` is a local notes mode for before a PR exists: it resolves your line-anchored notes file against the worktree's diff, fixes only the notes that anchor, and leaves the changes uncommitted with a per-note report |
| `/cenci:babysit <pr-number>` | Persistent PR follow-through — periodically checks CI and new review comments and drives them to resolution until the PR merges or closes |
| `/cenci:sync` | Pull latest main, prune stale remotes, reclaim finished and stale worktrees through `cenci worktrees prune --keep-other-environment` (never removing one itself), rebase the remaining ones, and delete merged branches that no worktree is on. Worktrees registered in the other environment (host or sandbox) are kept with their branches and reported |
| `/cenci:maintain [structure\|docs\|clients\|rules\|backlog]` | Audit and repair the project's workflow structure, documentation and generated indexes, client-adapter consistency (Claude Code, Codex, OpenCode), accumulated rules, and the open `Followup` backlog — `rules` replaces the retired garden skill. Runs the four repo-audit modes by default, or a single named mode; `backlog` mutates GitHub issues instead of repo files and is excluded from the default run, so it must be requested explicitly. Reports findings with proposed repairs for approval, then applies them in one PR (except `backlog`, which applies as GitHub-issue mutations, no PR). Independent of lazyboards |

**Configure re-runs**: a re-run of `/cenci:configure` asks only new or never-offered questions; `/cenci:configure --all` replays every question. Answers you already gave (including declines) are carried through and listed in the end-of-run summary, and a marker-managed `.cenci/Dockerfile` is refreshed without asking.

**Codex support**: Codex receives the portable convention skills below plus native
staged procedures (each workflow's `codex.md` companion) for the workflows marked Yes or
In development in the [Skill portability](#skill-portability) table. The full gated
ticket-to-PR pipeline is still in development on Codex. See [`docs/codex.md`](docs/codex.md).

**OpenCode support is temporarily disabled.** Skill installation refuses; removal of
legacy cenci symlinks remains available. Implementation and the portable-skill inventory
below are retained for a future restart, not an active support claim. Work resumes only
upon owner opt-in in the [deferred milestone](https://github.com/matteobortolazzo/cenci/milestone/18).
See [`docs/opencode.md`](docs/opencode.md).

## Temporary workflow coordinator

Start in the host checkout with the flow plugin installed. Use
`/cenci:orchestrate issue 42 through merge and pull` in Claude Code (Fable) or
`$cenci:orchestrate issue 42 through merge and pull` in a Codex Astra session.
Use `pr 73` to pick up a PR. For example, you can say

- `$cenci:orchestrate issue 42 act on my behalf, including splits and merges`
- `$cenci:orchestrate milestone 22 refine with Codex, implement with Claude, stop before merge`
- `/cenci:orchestrate pr 73 merge when ready`
- `$cenci:orchestrate pr 73 verify CI and answer review questions, stop before merge`
- `/cenci:orchestrate issue 42 draft only, leave Azure verification for the host`

The [coordinator](skills/orchestrate/SKILL.md) checks existing work and starts
each worker in an audited cenci sandbox. Claude receives the slash command
as its first argument with a digest for the coordinator and constraints.
The coordinator checks the worker's [pickup receipt](skills/orchestrate/references/coordinate.md#start-and-verify-the-worker)
for Claude and delegated Codex refinement before counting work as started.
It recovers interrupted starts without replaying an uncertain command.
It answers routine questions itself, records the decision and continues. A
Claude worker bound to the coordinator asks its questions as text in its tab so
the coordinator can reply through a Claude Code Stop hook, even after Core
reports `done`. A delegated Codex refiner can request a single routine reply
or release its completed tab. Neither requires you to focus the tab.
A choice only you may make still opens a menu in that tab. At a
human-only gate it gives a recommendation and the exact action you must take.
See [Core turn checks](docs/orchestrate-turns.md) for client requirements,
the opt-in smoke test and what it verifies.
A bare `$cenci:orchestrate milestone 28` delegates the whole milestone,
including policy-permitted merge and fast-forward pull. To stop earlier, say
`stop before merge`. To adjust concurrency, include e.g. `at most four tabs
and one implementation`. The defaults are five open workers and two concurrent
implementations. Waiting and completed turns still count until release.
The [scheduler](skills/orchestrate/references/coordinate.md#milestone-scheduling)
resumes the saved grant, worker handles and next decisions in the same checkout.
It runs in the foreground. After a coordinator restart, resume the same
milestone. A revoked grant cannot launch a replacement.

A plain issue or PR request goes through a reviewed PR under the existing
automerge policy. For delivery, “act on my behalf” or “through merge” also
authorizes a direct squash merge when the repo permits it and the reviewed
head passes all gates. The coordinator follows pending CI, repairs and queued
merges, verifies the result on GitHub and fast-forwards your clean, idle local
default branch only when you request a pull. Your narrower limits always win.

For [L stories](skills/orchestrate/references/coordinate.md#l-stories), the
coordinator keeps repetitive work such as updating callers after an API rename
in one PR when the sizing rules allow it. It splits other L stories and
over-limit work, revisiting the verified parent for an existing child. It
chooses the interactive refinement action itself and follows the resulting
in-scope work in dependency order, one PR per child. It never creates
grandchildren on your behalf. An M-to-L correction still needs verified human
acceptance. L requires a full founder review and cannot automerge.

After pickup the coordinator waits for Herdr Core to flag a worker. It
leaves running tabs alone, including during long jobs. A blocked helper,
completed turn or unexpected status brings that worker back for inspection.
Local PR supervisors keep their own status checks.

The coordinator reviews routine refinements and plans on your behalf.
It can request corrections, publish an eligible refinement, continue lean
planning or resume an already authorized plan without asking you again.
If you reserved approval or a gate requires you, it identifies the exact
action and tab. Examples include a held plan, attended Codex approval and
fresh apply, or required founder review.

Run the coordinator on a host with Herdr Core and Node 18+. It records each
assignment under the main checkout's ignored `.plans/`. By default Codex
refines the issue and Claude handles implementation planning, execution,
review and repair. Explicit worker choices take precedence. From a Herdr app
tab, each worker opens in a separate tab in the same space. Outside the app,
or while a tab is still appearing, use `herdr-core attach <address>`
for human actions. The coordinator stays in the foreground through pending
approvals, reviews and repairs even with dispatch disabled. It respects an
existing supervisor. Keep the coordinator running until the requested stop.
After interruption, repeat the same request to reconcile live workers and
saved results. A conflicting assignment stops that issue for review.

New orchestrated Codex workers use the ordinary `cenci open --agent codex`
model default. Ordinary issue and milestone delivery include publishing
routine refinements. When publication is in scope and the repository
explicitly sets `refinement.confirmBeforeApply: false`, the coordinator
starts a Default-mode worker. It saves and verifies the proposal and updates
the issue in the same tab. You can leave the tab alone unless a decision
requires you. The worker stages recovery packets in the shared checkout so
terminal wrapping and scrollback limits cannot truncate the transfer.

For attended Codex refinement assigned by the coordinator, check the `CENCI-HANDOFF` line and use explicit
`$cenci:refine persist 42` in the same session. Approval only saves the plan
and checkpoint. In a fresh assigned Codex worker issue
`$cenci:refine apply 42` yourself to update GitHub. Once the coordinator
verifies the saved refinement, it can open Claude for implementation planning.
No refinement approval authorizes source changes. Missing handoff metadata
or lost approval context requires a fresh proposal.

Orchestrated refinement works without token counters or a known model
window. Workers use bounded reads and preserve verified work on a native
low-context warning. The optional `refinement.contextBudget` setting applies
only to the [standalone estimate](skills/configure/references/config-schema.md).
Other phases retain their [lane limits](skills/orchestrate/references/coordinate.md#context-budgets).

The [coordinator saves drafts](skills/orchestrate/references/coordinate.md#refinement-recovery)
locally under `.plans/` as work progresses. Repeat the same orchestration
request after an interruption. A fresh worker verifies the last saved draft,
reuses current answers and evidence, and picks up unfinished work. Changes
to the issue or repository require reconciliation. A draft grants no approval.
For attended work after losing session context, review the proposal again in Codex Plan mode
before same-session persistence. A verified checkpoint still requires a
fresh human-issued apply.

The [launch procedure](skills/orchestrate/references/coordinate.md#open-a-worker)
checks the sandbox with `cenci audit`. The default omits `OPENAI_API_KEY` and
`CONTEXT7_API_KEY`. Say when the worker needs the host's OpenAI key or an
approved Azure target. Keep key values out of the request. Claude needs
[host forwarding](../watch/README.md#forwarding-extra-host-env-vars-sandboxenvforward)
for OpenAI. Azure needs the repo opt-in and read-only credential staging.
If the worker cannot get the right access, the coordinator leaves a draft PR
where publication is allowed, or hands off the saved work and remaining checks
to a host agent. [Draft handoffs](skills/orchestrate/references/coordinate.md#hand-off-a-draft)
skip automatic supervision. The host verifies the exact draft head and
checks for active or pending writers before taking over. This requires
Watch support for `cenci babysit status <pr> --require-idle --json`.

## Skill portability

The same `skills/` directory is installed across clients. Portable skills avoid
depending on one client's tools; Claude-only descriptions are deliberately visible in
Codex and OpenCode so neither mistakes a pipeline command for a supported workflow.

| Skill | Claude Code | Codex | OpenCode | Notes |
|-------|-------------|-------|----------|-------|
| `attachments` | Yes | Yes | Yes | Uses the active client's user-input and file/image tools |
| `frontend-classification` | Yes | Yes | Yes | Pure classification rule |
| `pr-comment-filter` | Yes | Yes | Yes | Pure review-filtering rule |
| `project-core` | Yes | Yes | Yes | Client-neutral config/guidance resolution; portable because Codex's portable `babysit` consults it |
| `shell-rules` | Yes | Yes | Yes | Shared rules with client-specific approval notes |
| `stack-angular` | Yes | Yes | Yes | Framework and test conventions |
| `stack-dotnet` | Yes | Yes | Yes | Framework and test conventions |
| `stack-go` | Yes | Yes | Yes | Framework and test conventions; documentation lookup is client-neutral |
| `subagent-safety` | Yes | Yes | Yes | Shared delegation boundary with client-specific notes |
| `testing` | Yes | Yes | Yes | TDD and test-quality conventions |
| `verify-ui` | Yes | Yes | Yes | Playwright visual-verification procedure; browser tooling availability is client-neutral |
| `worktrees` | Yes | Yes | Yes | Git worktree conventions |
| `address-review` | Yes | In development | No | Native approval/checkpoint foundation |
| `babysit` | Yes | Yes | No | Thin wrapper over the client-neutral `cenci babysit` supervisor; portable for Codex, retired for OpenCode (it cannot arm a supervisor) |
| `babysit-attention` | Yes | Yes | No | Launcher-dispatched by `cenci babysit` when a decision needs a human; offers "leave paused for manual repair", "retry with a fresh budget" (`cenci babysit reset <pr>`, host-only) and "stop babysitting"; Codex companion is `codex.md`, no OpenCode companion yet |
| `ci-repair` | Yes | Yes | No | Launcher-dispatched by `cenci babysit` on failing CI; Codex companion is `codex.md` (never enters `/plan`), no OpenCode companion yet |
| `close` | Yes | In development | No | Split-parent coverage review before closing; the writes run through `scripts/close-parent.sh` on both clients |
| `merge-repair` | Yes | No | No | Babysit always dispatches conflict resolution to Claude Opus, including for Codex/OpenCode supervisors |
| `configure` | Yes | In development | No | Neutral/adapters foundation present |
| `implement` | Yes | In development | No | Agents/checkpoints foundation |
| `maintain` | Yes | Yes | No | Full six-phase deterministic-check + worker-audit procedure |
| `orchestrate` | Yes | Yes | No | Temporary Fable/Astra operator. OpenCode delivery is paused. |
| `refactor` | Yes | In development | No | Native analysis foundation |
| `refine` | Yes | In development | No | Plan/apply foundation |
| `review` | Yes | In development | No | Native reviewer foundation |
| `sync` | Yes | In development | No | Native procedure foundation |

The table above is hand-curated: whether a pipeline skill counts as fully "Yes" for
Codex vs. still "In development" reflects the state of the native Codex procedure as a
whole, not a single mechanically-derivable fact, so `flow/skills/maintain/scripts/check.sh`
does not regenerate it. The **generated** skill inventory below cross-checks the more
narrowly-derivable facts (front matter, `PORTABLE_SKILLS`, presence of a `codex.md`
companion) for every skill, including the internal ones not listed above.

<details>
<summary><strong>Generated maintainer inventories</strong> — skills, agents, dependencies, and docs</summary>

<!-- cenci-maintain:skills:start -->
<!-- Auto-generated by flow/skills/maintain/scripts/check.sh --write. Do not hand-edit. -->

| Skill | Description | OpenCode | User-invocable | Claude Code | Codex |
|---|---|---|---|---|---|
| `address-review` | Address PR review comments by fetching, evaluating, fixing, replying, pushing, and re-requesting review. | No | Yes | Yes | Yes |
| `attachments` | Discover, select, download, and inspect GitHub ticket attachments. Use when an issue or pull request contains screenshots, mockups, documents, or uploaded files needed as task context. | Yes | No | Yes | Yes |
| `babysit-attention` | Resolve a paused PR supervisor decision with explicit human input. | No | Yes | Yes | Yes |
| `babysit` | Follow an open PR with the client-neutral cenci supervisor until it merges or closes. | No | Yes | Yes | Yes |
| `ci-repair` | Diagnose and repair failing CI for an existing pull request without reopening the implementation pipeline. | No | Yes | Yes | Yes |
| `close` | Close a split parent ticket only after an item-by-item coverage review of its merged child PRs. | No | Yes | Yes | Yes |
| `codex-runtime` | Shared native Codex stage, checkpoint, goal, and agent-adapter contract. | No | No | Yes | No |
| `configure` | Configure cenci's neutral project core and generate Claude/Codex adapters. | No | Yes | Yes | Yes |
| `frontend-classification` | Classify whether a ticket is frontend or UI work. Use when deciding whether design-aware planning, visual verification, UI tests, or screenshot capture applies. | Yes | No | Yes | Yes |
| `implement` | Run the full cenci plan, test, implementation, review, and pull-request pipeline. | No | Yes | Yes | Yes |
| `maintain` | Audit and repair structure, documentation, client-portability, and rule/lesson-hygiene drift through a deterministic check plus specialized agents, gated by human approval. | No | Yes | Yes | Yes |
| `merge-repair` | Resolve an existing pull request's conflicts with its remote base, verify locally, and update that PR branch. | No | Yes | Yes | No |
| `orchestrate` | Use when the user delegates a cenci milestone, issue or PR to Fable or Astra. Answer worker questions, decide whether to accept L or split, follow CI and reviews, and merge when authorized. | No | Yes | Yes | Yes |
| `pr-comment-filter` | Decide which pull-request review comments are actionable. Use when addressing review feedback, monitoring a PR, or filtering already-handled comments. | Yes | No | Yes | Yes |
| `project-core` | Resolve cenci's neutral project configuration and shared guidance consistently. | Yes | No | Yes | Yes |
| `refactor` | Analyze a codebase with specialized agents and propose refactoring tickets. | No | Yes | Yes | Yes |
| `refine` | Refine a ticket interactively until it is ready for planning. | No | Yes | Yes | Yes |
| `review` | Review code with specialized security, quality, and silent-failure agents. | No | Yes | Yes | Yes |
| `shell-rules` | Shared shell rules for portable, approval-friendly agent commands. Use when running git, GitHub CLI, builds, tests, cross-directory commands, or commands that write files. | Yes | No | Yes | Yes |
| `stack-angular` | Angular frontend conventions, patterns, and test infrastructure. Use when working with Angular components, services, modules, RxJS, Angular CLI, ng commands, Jasmine tests, Component Harnesses, HttpTestingController, Angular routing, Angular forms, Angular pipes, or Angular dependency injection. | Yes | No | Yes | Yes |
| `stack-dotnet` | .NET backend conventions, patterns, and test infrastructure. Use when working with C# files, .csproj projects, ASP.NET APIs, xUnit tests, FluentAssertions, Entity Framework, WebApplicationFactory, dotnet CLI, NuGet packages, .NET dependency injection, middleware, or controller patterns. | Yes | No | Yes | Yes |
| `stack-go` | Go backend conventions, patterns, and test infrastructure. Use when working with Go files, go.mod projects, Go modules, Go CLI, go build, go test, BubbleTea TUI apps, Lip Gloss styling, Charm libraries, goroutines, channels, interfaces, or Go dependency management. | Yes | No | Yes | Yes |
| `subagent-safety` | Decide which work is safe to delegate to worker agents. Use before delegating tasks that may require user interaction, approval, authentication, external writes, or shared-state mutation. | Yes | No | Yes | Yes |
| `sync` | Sync main, rebase active worktrees, and clean up merged branches safely. | No | Yes | Yes | Yes |
| `testing` | TDD patterns and test quality guidelines. Use when writing tests, setting up test infrastructure, TDD workflow, integration tests, unit tests, test strategy, mocking, test fixtures, test helpers, assertion patterns, test coverage, red-green-refactor cycle, failing tests, test quality review, or test anti-patterns. | Yes | No | Yes | Yes |
| `ticket-ownership` | Establish and verify exclusive ownership of a GitHub issue before refine or implementation work begins. Use from ticket-mode workflows that must claim an unassigned issue for the active GitHub CLI user without replacing existing assignees. | No | No | Yes | No |
| `verify-ui` | Visually verify UI changes with Playwright screenshots before proceeding. Use when a change touches frontend/UI files and needs visual confirmation, not just passing tests. | Yes | No | Yes | Yes |
| `worktrees` | Git worktree patterns for isolated parallel development. Use when creating feature branches, managing git worktrees, isolating feature work, parallel development, setting up a worktree, listing worktrees, worktree naming conventions, or cleaning up worktrees. | Yes | No | Yes | Yes |
<!-- cenci-maintain:skills:end -->

<!-- cenci-maintain:agents:start -->
<!-- Auto-generated by flow/skills/maintain/scripts/check.sh --write. Do not hand-edit. -->

| Agent | Purpose | Referencing skills |
|---|---|---|
| `acceptance-reviewer` | Acceptance reviewer that compares a ticket's acceptance criteria, edge cases, boundaries and documentation items — item by item — against a PR's code, tests, docs and screenshots, and reports each as covered, partial, missing, or unrequested (plus pending-pr, in the pipeline's pre-PR pass only, for a criterion provable only once the PR exists). Use after implementation and before code review, in `/cenci:review` PR mode, and when closing a split parent. | close,codex-runtime configure,implement review |
| `backlog-maintainer` | Audits the open Followup-ticket backlog for duplicates and small items worth grouping, producing consolidation findings with proposed merges, promotions, and batch polish tickets. Use from the /cenci:maintain skill's backlog mode. Read-only: it inventories issues and classifies them, it never closes, edits, or creates anything. | maintain |
| `code-reviewer` | Strict senior developer that reviews PRs for quality, conventions, bugs, and test coverage. Use after implementation for final review before PR. | configure,implement review |
| `context-gatherer` | Gathers ticket and project context into a compact bundle file before planning. Use at the start of the implement pipeline so large context (ticket body, comments, per-project CLAUDE.md) stays out of the main conversation. | attachments,configure implement,refine |
| `docs-maintainer` | Audits the flow project's documentation and generated-index consistency for maintenance drift, producing findings with proposed repairs. Use from the /cenci:maintain skill's docs and all modes. | maintain |
| `domain-specialist` | Read-only second opinion for difficult architecture, security boundaries, silent failures, unresolved bugs, and conflicting audit findings. Invoke only for a bounded escalation under docs/model-escalation.md. | address-review,ci-repair configure,implement maintain,refactor refine,review |
| `duplication-analyzer` | Analyzes codebase for duplicated code patterns, copy-paste code, and extraction opportunities. Use from the /cenci:refactor skill's Phase 3 parallel analysis when checking for repeated logic across files. | — |
| `implementer` | Senior developer that implements features using TDD — writes tests first, then implementation. Use from the /cenci:implement skill's Phases 3–5 and review fix rounds for writing code, tests, and making builds pass. | configure,implement |
| `lessons-collector` | Reviews implementation sessions and routes genuine mistakes into the repository's own lesson system, or into the existing owner doc that owns the subject, for future prevention. Use after implementation only when something actually went wrong. | implement |
| `planner` | Senior architect that analyzes tickets and produces implementation plans. Use from the /cenci:implement skill's Phase 1 when planning feature work, analyzing ticket requirements, or breaking down complex tasks. | configure,implement refine |
| `portability-maintainer` | Audits client-portability consistency (Claude Code, Codex, OpenCode) for maintenance drift, producing Client mismatch findings with proposed repairs. Use from the /cenci:maintain skill's clients and all modes. | maintain |
| `refiner` | Senior tech lead that analyzes tickets during backlog refinement — finds ambiguity, drafts clarifying questions, and produces the refined ticket proposal (scope, acceptance criteria, sizing, splits). Use from the refine skill's Q&A relay loop. | refine |
| `rules-maintainer` | Audits the repo's rule sources (CLAUDE.md/AGENTS.md Critical Rules, topic-doc rule bullets, and legacy lessons-learned files) for curation drift, producing findings with proposed repairs. Use from the /cenci:maintain skill's rules and all modes. | maintain |
| `security-analyzer` | Analyzes codebase for security vulnerabilities using OWASP guidelines and official library documentation via Context7. Use from the /cenci:refactor skill's Phase 3 parallel analysis for security audits of application code. | — |
| `security-reviewer` | Security-focused code reviewer that checks for OWASP vulnerabilities, auth issues, and sensitive data exposure. Use after implementation to review security. | implement |
| `silent-failure-hunter` | Detects silent failure patterns — empty catch blocks, swallowed errors, missing error propagation, and silent fallbacks. Use alongside security and code reviewers during the review phase. | implement |
| `structure-analyzer` | Analyzes file sizes, test organization, and module structure to suggest splits and reorganization. Use from the /cenci:refactor skill's Phase 3 parallel analysis when checking for oversized files and structural improvements. | configure |
| `structure-maintainer` | Audits the flow project's structural conventions and test-suite coverage for maintenance drift, producing findings with proposed repairs. Use from the /cenci:maintain skill's structure and all modes. | maintain |
<!-- cenci-maintain:agents:end -->

<!-- cenci-maintain:workflow-deps:start -->
<!-- Auto-generated by flow/skills/maintain/scripts/check.sh --write. Do not hand-edit. -->

| Skill | Procedure files | Reference skills | Scripts | Agents |
|---|---|---|---|---|
| `address-review` | codex.md | babysit, codex-runtime, configure, implement, maintain, pr-comment-filter, project-core, refactor, refine, shell-rules, subagent-safety, verify-ui, worktrees | resolve-notes.sh | domain-specialist |
| `attachments` | — | shell-rules | — | context-gatherer |
| `babysit-attention` | codex.md | codex-runtime, merge-repair, project-core, shell-rules, subagent-safety | — | — |
| `babysit` | — | babysit-attention, ci-repair, close, merge-repair, project-core, shell-rules | — | — |
| `ci-repair` | codex.md | codex-runtime, project-core, shell-rules, subagent-safety, testing, worktrees | — | domain-specialist |
| `close` | codex.md | babysit, codex-runtime, frontend-classification, project-core, shell-rules, subagent-safety | close-parent.sh | acceptance-reviewer |
| `codex-runtime` | — | address-review, babysit, babysit-attention, ci-repair, close, configure, implement, maintain, orchestrate, project-core, refactor, refine, sync | — | acceptance-reviewer |
| `configure` | codex.md, phases/autonomy-settings.md, phases/ci-dockerfile.md, phases/commit-pr.md, phases/detection-and-delta.md, phases/fleet-enrollment.md, phases/guidance-settings.md, phases/lazyboards.md, phases/mcp-lsp-ui-questions.md, phases/project-questions.md, phases/runtime-ci-sandbox-questions.md, phases/write-config.md, references/config-schema.md, references/lazyboards-example.md, references/migrations.md, references/settings-template.md | babysit, codex-runtime, project-core, shell-rules, testing, verify-ui | detect-project.sh, merge-sandbox-config.sh, resolve-delta.sh | acceptance-reviewer, code-reviewer, context-gatherer, domain-specialist, implementer, planner, structure-analyzer |
| `frontend-classification` | — | implement, refine | — | — |
| `implement` | codex.md, direct.md, native-roles.md, native-tools.md, phases/phase-1-plan.md, phases/phase-2-worktree.md, phases/phase-3-test-red.md, phases/phase-4-implement-green.md, phases/phase-5-refactor.md, phases/phase-6-7-review.md, phases/phase-8-docs.md, phases/phase-9-pr.md, timing.md | attachments, babysit, ci-repair, close, codex-runtime, frontend-classification, project-core, review, shell-rules, subagent-safety, testing, ticket-ownership, verify-ui, worktrees | accepted-size-hold.sh, doc-conventions.sh, docs-policy.sh, draft-handoff.sh, pr-size.sh, publish-new-plan.sh, run-artifact-dir.sh | acceptance-reviewer, code-reviewer, context-gatherer, domain-specialist, implementer, lessons-collector, planner, security-reviewer, silent-failure-hunter |
| `maintain` | base-freshness.md, codex.md, finding-schema.md, modes/backlog.md, modes/clients.md, modes/docs.md, modes/rules.md, modes/structure.md | codex-runtime, project-core, shell-rules, subagent-safety, worktrees | check.sh | backlog-maintainer, docs-maintainer, domain-specialist, portability-maintainer, rules-maintainer, structure-maintainer |
| `merge-repair` | — | project-core, shell-rules, worktrees | — | — |
| `orchestrate` | codex.md, references/coordinate.md | address-review, ci-repair, codex-runtime, implement, merge-repair, project-core, refine, review, shell-rules, subagent-safety, worktrees | open.sh | — |
| `pr-comment-filter` | — | address-review, babysit | — | — |
| `project-core` | — | — | — | — |
| `refactor` | codex.md | codex-runtime, project-core, shell-rules, subagent-safety | — | domain-specialist |
| `refine` | codex.md, parent-blockers.md | attachments, close, codex-runtime, frontend-classification, project-core, shell-rules, subagent-safety, ticket-ownership | automation-section.sh, coverage-map.sh, ensure-issue.sh, resolve-policy.sh | context-gatherer, domain-specialist, planner, refiner |
| `review` | codex.md | close, codex-runtime, project-core, shell-rules, subagent-safety | acceptance-verdict.sh | acceptance-reviewer, code-reviewer, domain-specialist |
| `shell-rules` | — | implement | — | — |
| `stack-angular` | — | testing | — | — |
| `stack-dotnet` | — | — | — | — |
| `stack-go` | — | — | — | — |
| `subagent-safety` | — | — | — | — |
| `sync` | codex.md | codex-runtime, project-core, shell-rules, worktrees | — | — |
| `testing` | — | — | — | — |
| `ticket-ownership` | — | — | — | — |
| `verify-ui` | — | address-review, frontend-classification, implement | — | — |
| `worktrees` | — | shell-rules | — | — |
<!-- cenci-maintain:workflow-deps:end -->

<!-- cenci-maintain:docs-nav:start -->
<!-- Auto-generated by flow/skills/maintain/scripts/check.sh --write. Do not hand-edit. -->

**Optional integrations**
- `docs/codex.md`
- `docs/opencode.md`

**Core workflow docs**
- `docs/adapter-contract.md`
- `docs/board-labels.md`
- `docs/claude-bash-matcher-evidence.md`
- `docs/claude-instruction-files.md`
- `docs/codex-native-evidence.md`
- `docs/comment-attribution.md`
- `docs/followup-triage.md`
- `docs/guard-diagnostics.md`
- `docs/guard-guidance.md`
- `docs/model-escalation.md`
- `docs/orchestrate-turns.md`
- `docs/pipeline-safety.md`
- `docs/shell-scripting-gotchas.md`
- `docs/skill-authoring.md`
- `docs/ticket-sizing.md`

**Maintainer operations**
<!-- cenci-maintain:docs-nav:end -->

**Repo-root docs** (shared by every project, not under `flow/docs/`)
- `<repo-root>/docs/git-workflow.md`

</details>

## Prerequisites

### Required
- **Claude Code** CLI installed and authenticated
- **GitHub CLI** (`gh`): for GitHub Issues and PRs — [install](https://cli.github.com/)
- **jq**: required by several hooks and installer checks for JSON parsing — [install](https://jqlang.github.io/jq/download/)
- **Node.js**: required (18 or newer, on `PATH`) to run Codex workflows, which use Node helpers; `cenci doctor` reports it on its own "Codex workflow runtime" line. Otherwise only needed if using Context7 (MCP server for live documentation lookup)

### Optional: LSP Servers

LSP servers provide real-time diagnostics (type errors, unused variables, dead code) during implementation. Install any that match your stack:

| Stack | Server | Install Command |
|-------|--------|----------------|
| TypeScript / JavaScript | typescript-language-server | `npm install -g typescript-language-server typescript` |
| Python | pyright | `pip install pyright` or `npm install -g pyright` |
| Rust | rust-analyzer | See [rust-analyzer docs](https://rust-analyzer.github.io/manual.html#installation) |
| C# / .NET | csharp-ls | `dotnet tool install --global csharp-ls` |
| Go | gopls | `go install golang.org/x/tools/gopls@latest` |

Run `/cenci:configure` to detect and enable LSP servers for your project.

### Authentication

```bash
gh auth login
```
The `gh` CLI stores credentials in `~/.config/gh/hosts.yml`. It also respects `GITHUB_TOKEN`/`GH_TOKEN` env vars as a fallback for non-interactive environments.

### Runtime — the cenci-sandbox container

cenci runs inside the [`sandbox`](../sandbox) container with `--dangerously-skip-permissions`. The **container is the security boundary** — it provides the filesystem and network isolation for autonomous execution, so Claude Code's own host sandbox stays disabled. `permissions.allow`/`deny` are still written to `.claude/settings.json` as defense-in-depth for the case where you run plain `claude` (no skip-permissions) inside the container, e.g. via `cenci open --shell`; the deny list covers the broader destructive/history-rewriting git surface (config/exec-path tampering, working-tree destruction, history rewriting), not just force-push and hard-reset. These are ordinary Claude Code rules and plugin hooks, so an installed Claude Code mod can approve past or short-circuit the plugin hooks, and `permissions.deny` does not reach a mod's own `$.fs` / `$.process` calls; the container stays the boundary — see [Claude Code mods and plugin guards](../SECURITY.md#claude-code-mods-and-plugin-guards) and the official [mods overview](https://code.claude.com/docs/en/plugins/mods/overview).

There are no bubblewrap/socat prerequisites — the container supplies the isolation. Launch it with `cn` / `cenci open` (see the [`sandbox` README](../sandbox)), then run `/cenci:configure` inside it.

## Installation

The [one-command installer](../docs/getting-started.md) installs cenci together with
the other layers, checks prerequisites, and walks you through the setup:

```bash
(
  set -e
  dir="$(mktemp -d)"
  cd "$dir"
  curl -fsSL -o install.sh https://github.com/matteobortolazzo/cenci/releases/latest/download/install.sh
  curl -fsSL -o install.sh.bundle https://github.com/matteobortolazzo/cenci/releases/latest/download/install.sh.bundle
  cosign verify-blob --bundle install.sh.bundle \
    --certificate-identity-regexp '^https://github\.com/matteobortolazzo/cenci/\.github/workflows/watch-release\.yml@refs/(heads/main|tags/watch/v[0-9]+\.[0-9]+\.[0-9]+)$' \
    --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' \
    install.sh
  bash install.sh
)
```

The block works in a fresh temporary directory (a subshell, so a failed step leaves your
shell where it was): the installer loads its library module from a sibling `install/lib`
only when you own it, it is not world-writable and it is not a symlink (group-writable
is accepted) and the script is the file named `install.sh` beside it; a lone downloaded
file otherwise verifies and re-execs the latest release's installer, which verifies its
own module.

Requires [cosign](https://docs.sigstore.dev/system_config/installation/) — the installer
verifies its own bytes against the release before running, and fails closed with no
fallback to an unverified ref. The legacy one-liner still works and re-execs itself
through this same verified path:

```bash
curl -fsSL https://raw.githubusercontent.com/matteobortolazzo/cenci/main/install.sh | bash
```

Set `CENCI_REF=main` (or pass `--ref main`) to explicitly opt into bleeding-edge,
unverified main instead (unsafe; development use only).

### Advanced / development: standalone installation

```bash
# Claude Code
claude plugin marketplace add matteobortolazzo/cenci
claude plugin install cenci

# Codex (separate client-local install, same marketplace)
codex plugin marketplace add matteobortolazzo/cenci
codex plugin add cenci@cenci
```

To update later, run the cenci installer or the corresponding client's
marketplace/plugin update commands.

### Manual (per-session)

```bash
claude --plugin-dir /path/to/flow
```

## Working from your phone

cenci skills (`/cenci:refine`, `/cenci:implement`) are **interactive** — they ask clarifying questions and iterate. Triggering them via one-shot mechanisms (GitHub Actions, webhook, `claude --print`) drops all conversation state after each turn, which defeats their whole design.

**The fit-for-purpose answer is SSH + tmux**, which you probably already have:

1. **On laptop**: keep Claude Code running in a named tmux window (e.g. `tmux new -As cenci`).
2. **Expose the laptop to your phone** via [Tailscale](https://tailscale.com) (or any VPN/SSH-accessible network).
3. **On phone**: install an SSH client — [Blink](https://blink.sh) (iOS), [Termius](https://termius.com) (iOS/Android), or [Termux](https://termux.dev) (Android).
4. **From phone**: SSH into your laptop, `tmux attach -t cenci`, and type `/cenci:refine 42` — you get the full interactive experience. Close the app; tmux keeps the session alive; reconnect anytime.

**Why this beats GH-comment or remote bots:**
- Real conversation state — skills ask questions, you answer, they proceed. Just like your desk.
- `/clear`, `/compact`, and every other Claude Code feature works normally.
- No new code to maintain, no webhook infra, no session-resume plumbing.
- Browse issues in the GH mobile app; trigger skills via SSH. Two apps, zero friction.

### What `/cenci:configure` creates

```
your-project/
├── AGENTS.md              # canonical shared project guidance (read natively by Claude Code and Codex)
├── .claudeignore          # Files tracked by git but excluded from Claude's context
├── docs/
│   └── git-workflow.md    # On-demand reference: branching, commits, PRs
├── .cenci/config.json     # canonical client-neutral configuration
├── .claude/settings.json  # Claude-specific adapter
└── .worktrees/            # Git worktrees for feature branches (gitignored)
```

Configure generates no `CLAUDE.md`. An optional fallback adapter is available for Claude Code builds that cannot load `AGENTS.md` natively; see [`docs/claude-instruction-files.md`](docs/claude-instruction-files.md) for the version floor, the suppression trap, and how to opt in.

**Where reference docs live**

- `docs/<topic>.md` — on-demand reference docs read by skills/agents when their topic intersects the work. The lessons-collector appends a flat bullet here when a lesson's subject has an existing owner doc; once a `## Rules` section is at the checker's topic-doc bullet cap, it writes a numbered sub-item under the closest bullet instead.
- `AGENTS.md` — canonical shared critical rules and project-wide invariants.
- `CLAUDE.md` — opt-in fallback adapter only (`templates/claude-md-adapter.md`, marked `<!-- cenci:agents-md-fallback -->`), copied to the root and every configured project; configure never generates it.
- `.claude/rules/` — reserved for files explicitly `@`-imported by `AGENTS.md` or a fallback adapter (auto-loaded at session start). Configure does not create files here today.

**Lesson lifecycle**

Rules only enter through the lessons-collector (append or a numbered sub-item, after implementation sessions) and only leave through `/cenci:maintain rules` (curation, human-gated). Because `AGENTS.md` is loaded into every session, each rule it holds is a permanent context cost — maintenance periodically merges duplicates, moves non-invariants into on-demand `docs/<topic>.md` files, demotes rules that a regression test or lint gate now enforces, and archives rules whose subject no longer exists. The collector suggests a maintenance run in its summary when a session pushes a rules section past its size threshold or merges a lesson into a section at its cap.

**Backward compatibility**

If your project already has `.claude/rules/lessons-learned.md` (or `lessons-learned-<slug>.md`) from an earlier cenci setup, cenci leaves it in place and skills still read it as a legacy fallback. New lessons go to `docs/` or `AGENTS.md` only.

### Monorepo Support

For monorepos, `/cenci:configure` detects projects automatically and creates a **progressive disclosure** structure — project-specific context only loads when Claude accesses files in that subtree, saving tokens.

**Three-tier strategy:**

| Tier | Mechanism | Loading | Content |
|------|-----------|---------|---------|
| Root | `AGENTS.md` at repo root | Eager | Repo-wide conventions, projects table, critical rules |
| Project | `packages/api/AGENTS.md` etc. | Lazy (on file access) | Stack, build/test commands, project conventions |
| Reference docs | `docs/<topic>.md` at repo root | On-demand | Git workflow + topic-specific lessons routed by the collector |

**Monorepo file structure:**

```
your-project/
├── AGENTS.md                  # Root — projects table + shared critical rules
├── .claudeignore              # Files tracked by git but excluded from Claude's context
├── docs/
│   └── git-workflow.md        # On-demand reference (read by skills as needed)
├── packages/
│   ├── api/
│   │   └── AGENTS.md          # Per-project — stack, build/test
│   └── web/
│       └── AGENTS.md
├── .cenci/config.json         # canonical config (includes projects)
├── .claude/settings.json      # Claude-specific adapter
└── .worktrees/
```

Lessons go to the repository's own lesson system when it has one, and otherwise become a flat bullet in the existing doc that owns their subject (see [Documentation policy](#documentation-policy)), rather than being dumped into a single growing log. Only a repository with no documentation convention gets new topic docs (`docs/caching.md`, `docs/migrations.md`, …) or `AGENTS.md` Critical Rules created for its lessons.

## Implementation Pipeline

When you run `/cenci:implement <ticket-id>`, the pipeline executes these phases:

1. **Plan** — Context-gatherer agent bundles the ticket, design, and project context into a file (only a short digest enters the main context); planner agent reads the bundle, analyzes the codebase, and asks clarifying questions where your answers would change the plan; it then compares Files to Modify and sizing evidence against the ticket's `### Size Estimate: <letter>` (`### Size Check`). An unchanged original-M estimate correction within L may be explicitly accepted by a human with a reason to keep one PR; required work omitted from the estimate is eligible, new scope is not. Other over-bound plans stop before implementation and return a split proposal. The plan records the confirmed size and any `### Size Acceptance`, preserves the original estimate, and inventories `### Delegation Preflight` lanes (each at most one M; L always several exclusive lanes and full founder review). Once no questions remain, the plan is saved directly — no generic approval prompt — and presented for review before implementation. **Trivial-ticket fast path**: a narrowly-scoped, unambiguous, non-UI/non-security/auth/payment/migration ticket that is fully specified by its own body skips the planner and Q&A entirely and proceeds straight into implementation in the same session — it still passes through the `Planned` label milestone with a minimal plan file on disk.
2. **Worktree Setup** — Creates an isolated git worktree for the feature branch, then, when `.cenci/config.json` has a hand-edited `worktreeBootstrap` object, copies the listed gitignored files from the main checkout and runs its optional setup command before the baseline gate (see `skills/configure/references/config-schema.md`)
3. **Test First (Red)** — Implementer agent writes failing tests
4. **Implement (Green)** — Implementer agent makes tests pass; UI tickets also get visual verification, with final screenshots persisted for the PR as `uiEvidence` configures them (see [UI tickets](#ui-tickets)). Every implementer lane is briefed that its working budget is about half its model's advertised context window with autocompact disabled; a lane reporting low context, or needing a second resume, stops the run as a split signal — it is never retried with a longer lane
5. **Refactor** — Implementer agent simplifies and cleans up
6. **Acceptance Review** — Acceptance reviewer agent (opus) reads the ticket before the code and grades every acceptance criterion, edge case, boundary and documentation item as covered (naming the proving test, screenshot or doc), partial, missing, or unrequested; in this pre-PR pass only, a row whose quoted phrase names a proof source that exists only after the PR opens (CI, the PR head, the PR body/description, the PR's checks) is graded `pending-pr` — listed, never blocking, and never used in `/cenci:review` PR mode or parent closure — while a row the worktree could prove locally stays `partial` or `missing`; a UI ticket needs the screenshot evidence its repository configures (see [UI tickets](#ui-tickets)). Any partial or missing item returns the run to implementation before code review starts. Then **Security Review** — Security reviewer agent checks for OWASP vulnerabilities
7. **Code Review** — Code reviewer agent does a final PR-style review
8. **Capture Lessons** — Lessons collector deduplicates each candidate against the existing owner docs and lesson records, then routes a genuine mistake into the repository's own lesson system or a flat bullet in the existing owner doc (opt-in; most sessions capture nothing); this phase also owns doc ownership: `README.md`, `AGENTS.md`/`CLAUDE.md`, and `docs/**` updates for the run, written to the repository's discovered owner docs (see [Documentation routing](#documentation-routing))
9. **Create PR** — Rebases on latest main, commits, pushes, measures the final diff against the size table (`Size: <letter> (<files> files, <lines> lines) vs ticket <letter>` in the PR body, flagged when the PR is one size above its ticket — such a PR is reported to the founder and must not be merged on green checks alone), embeds the acceptance reviewer's item table, and creates a pull request; UI tickets get a `## Screenshots` section in the PR body

### Resuming a crashed run

`cenci pipeline plan-check <id>` echoes the ticket's persisted pipeline state (`stage`, `worktreePath`, `branch`, `prUrl`, `prNumber`, and whether the recorded worktree is still registered). When `/cenci:implement <id>` finds a saved plan (`resume`, or `stale` when the plan's starting premises still hold or you choose to continue), it routes on that stage instead of starting over. A stage is recorded when its phase starts, so the route follows the phase the crashed run entered:

| Recorded stage | What happens |
|---|---|
| `new`, `prepared`, `waiting_for_input`, `waiting_for_plan_approval` | the normal flow |
| `plan_approved`, `executed` | Phase 2 attaches the recorded worktree, then Phase 3 re-runs with a resume brief (`git status --short`, `git diff --stat HEAD`, `git log --oneline main..HEAD`) so implementers check which plan tasks are already done |
| `reviewed`, `finalized` without a PR | Phase 2 attaches, then the run continues at Phase 6 |
| `finalized` with a PR | stops with `#<id> already has PR <prUrl> — nothing to resume`; the In Review label and the babysit arm may not have run |
| anything else | stops with `Unknown pipeline stage <stage> for #<id> — not resuming` |

`cenci run implement apply <ticket> --agent codex` follows the same table: the Codex procedure records the same pipeline stages and routes on them, attaching the recorded worktree and continuing at its Implementation dispatch or its acceptance review in place of Phase 3 or Phase 6.

The pipeline commits only in Phase 9, so a crashed run's work is usually uncommitted in the worktree. It is kept, never stashed or discarded; the baseline health gate runs on an attached worktree only when it has no uncommitted files. The `worktreeBootstrap` step copies only the entries still missing from an attached worktree, never overwriting a file, and runs its setup command only when the worktree has no uncommitted files. A recorded worktree whose directory is gone is recreated; a leftover directory or branch stops with the `ErrWorktreeExists` error and is never removed for you.

Re-planning (`replan`, or "Re-plan from scratch" at the `stale` or `multiple` prompt) over a ticket whose state records a worktree runs `cenci pipeline reset <id>` then `cenci pipeline prepare <id>` before the planner. The worktree and branch on disk are left alone, so the new plan's Phase 2 fails until you remove them, and the new plan records that in its risks.

### Board lifecycle

The skills drive a ticket through a label-based state machine (`gh issue edit`). Each label maps to a board column:

| State | Applied by | Meaning |
|---|---|---|
| `Refined` | `/cenci:refine` | Scoped and ready for implementation |
| `Planned` | `/cenci:implement` — Phase 1, when the plan is persisted | Plan on disk (`.plans/`), ready to pick up |
| `Working` | `/cenci:implement` — at pipeline start | Actively being implemented |
| `In Review` | `/cenci:implement` — Phase 9, at PR-open | PR is open, under review / CI running |
| `Implemented` | `/cenci:babysit` — on PR merge, including split-parent reconciliation from the live sub-issue graph; `/cenci:close` — on a split parent, after the coverage review | PR merged — done; a split parent closes on merge only when every native sub-issue is closed, no `parent-gap-report` marker holds it and the merged PR closes it after a passed Parent Close Gate, or when `/cenci:close`'s item-by-item review of the merged child PRs finds zero partial or missing items (a UI parent closes only when its required screenshots are present as well) |
| `Followup` | `/cenci:implement` — Phase 9, and `/cenci:address-review` | Deferred/out-of-scope item captured from a session — triage before working |

`Followup` is a separate capture tag applied to followup tickets created at PR time (and appended to by `address-review`'s Acknowledge action) — it is an untriaged capture queue, never release-blocking, not a board-progression state, and not part of the linear lifecycle below. Items leave the queue only when triaged: grouped and supersede-closed via `/cenci:maintain backlog`, or promoted via `/cenci:refine` (see `flow/docs/followup-triage.md`).

`automerge:ok` is likewise a non-column marker: a per-ticket grant that tells `/cenci:babysit` it may merge that ticket's PR without human review, subject to its merge policy and checks. Refinement grants it only with `refinement.automerge: "eligible"`, a positive eligibility verdict for that ticket, and a ticket size within the repo's `automerge.maxSize` (`S` unless the repo sets `M`; a split parent is judged by its largest child); the default `"off"` withholds it. Planning autonomy and final refinement review do not control the grant. Parent and split children are evaluated independently, and a split child or followup never inherits it. Split children likewise earn `Browser`/`ui:visual-check` on their own merit.

Full lifecycle: `New → Refined → Planned → Working → In Review → Implemented`. A planning session ends on **`Planned`** — a saved plan sits in `.plans/`, waiting; picking it up with `/cenci:implement .plans/<file>` swaps `Planned → Working` — except the Trivial Fast Path and the Lean Approval Path, both of which continue into Phase 2 without a separate plan-file relaunch unless the plan is held. Opening the PR (Phase 9) only advances the ticket to **`In Review`**; the transition to **`Implemented`** happens when the PR merges — [babysit](#babysitting-a-pr) performs that swap on only the closed issues in the PR's own repository, read from the merged PR's `closingIssuesReferences`. (`configure` documents these labels but does not create them; add the matching columns to your board.)

### Babysitting a PR

Once a PR is open, `/cenci:babysit <pr-number>` or `$cenci:babysit <pr-number>` starts a
client-neutral background supervisor. It polls without keeping an agent session open and
launches the selected client only for actionable work. The default interval is 15 minutes;
pass a second argument to change it (for example `42 10m`). Each tick:

1. **Fetches PR state** — if the PR has **merged or closed**, it reports a final summary,
   stops the supervisor, and cleans up. On **merge**, it also performs the `In Review → Implemented`
   board transition, relabeling only the closed issues in the PR's own repository (from
   `closingIssuesReferences`; one in another or an unknown repository is skipped and reported), and
   reconciles split-parent completion at merge time from the live native GitHub parent/sub-issue
   graph: for each closed issue's native `parent`, once every native sub-issue on that parent
   reads closed, the parent closes and relabels to `Implemented` only when the merged PR's closing issues include that same parent
   (matched by node ID). A live `parent-gap-report` marker (`docs/comment-attribution.md`) holds it
   first, for human triage. Without the closing reference it is held as unaudited: babysit prints
   the reason and comments on the parent naming `/cenci:close <parent>`, once per review round.
   A PR closed **without** merging leaves labels untouched.
2. **Auto-fixes red CI** — diagnoses the failing checks, pushes a fix (never force-pushes),
   and retries up to a per-commit cap. When the cap is hit or the cause is ambiguous
   (flaky/infra/external), it escalates to you via a question instead of looping blindly.
3. **Drives new review comments** through [`/cenci:address-review`](#workflow-commands), which
   keeps its own approval gate — you still confirm the plan before any fix is pushed. A
   watermark tracks already-handled comments so the same feedback is never re-addressed.

A quiet tick (green CI, no new comments) just reports one line and schedules the next check —
each successive quiet tick doubles the wait (capped at 60 minutes), so a stalled PR is checked
less and less often, while any actionable tick (a CI fix or an addressed comment) resets the
pacing back to the base interval.

- **Session-independent.** State is stored under `$XDG_STATE_HOME/cenci/babysit` (or
  `~/.local/state/cenci/babysit`) and survives the invoking Claude or Codex session.
- **Always host-side.** The supervisor always runs on the host. Arming from inside a `cenci
  sandbox` container forwards the arm request to the host daemon instead of starting a local
  supervisor in the container, so the state dir above is always the host's own — never the
  sandbox's.
- **CLI control.** Use `cenci babysit <pr> --agent <claude|codex> --interval 15m`, add
  `--once` for one foreground tick, or run `cenci babysit stop <pr>` to stop it. Inside a
  sandbox `stop` is forwarded to the host daemon; `cenci babysit status <pr>` prints the
  supervisor's state (status, repair attempt counts, whether it is live) as one JSON line;
  `cenci babysit reset <pr>` gives a paused PR a fresh repair budget and re-arms it, and is
  host-only (it refuses inside a sandbox and is never forwarded).
- **Human gates preserved.** The `address-review` approval, the CI-escalation question, and
  the never-force-push rule all hold — babysit automates the checking and the safe fixes,
  not the decisions.

On merge, babysit performs the `In Review → Implemented` board transition (see the terminal-tick behavior above and the [Board lifecycle](#board-lifecycle) table) — relabeling only the closed issues in the PR's own repository — and reconciles split-parent completion at merge time from the live native GitHub parent/sub-issue graph, deferring to any recorded `parent-gap-report` marker rather than auto-closing over it; a stale gap report holds the parent indefinitely until a human resolves it. Babysit closes a parent only when the merged PR closes it after a passed Parent Close Gate, and otherwise holds it for `/cenci:close <parent>`.

### Maintaining the project

Maintenance is a core cenci workflow feature, independent of lazyboards — it works the
same whether or not a board is set up.

**On demand, full audit.** `/cenci:maintain [structure|docs|clients|rules|backlog] [scope]`
pairs the deterministic checker (`flow/skills/maintain/scripts/check.sh`) with five
analyzer agents:

- `structure` — workflow structural conventions and test-suite coverage
- `docs` — documentation and generated-index drift
- `clients` — Claude Code/Codex/OpenCode client-adapter consistency
- `rules` — curates `AGENTS.md`/`CLAUDE.md` Critical Rules and topic-doc rule bullets;
  this mode replaces the retired garden skill's curation duties
- `backlog` — consolidates the open `Followup` backlog (merges duplicates, promotes
  ready items, batches small items into polish tickets); unlike the other modes its
  apply phase mutates GitHub issues, not repo files, so it's excluded from `all` and
  only runs when requested explicitly

An omitted mode (or `all`) runs the four repo-audit modes together; `backlog` never
runs as part of `all`. Each run reports every finding with evidence and a proposed
repair, then asks once which actions to apply (all deterministic repairs, critical+high
only, docs+indexes only, rules only, pick individually, or report only) — nothing is
written until you approve. Approved repairs are applied in a dedicated worktree,
re-verified against the checker and the project's health gate, and shipped as a single
reviewed PR (Phase 6 Apply) — the same worktree/single-PR guarantee every other
pipeline skill follows, except `backlog`, whose Phase 6 applies GitHub-issue mutations
directly with no worktree, branch, commit, or PR.

**Automatic, during-implement.** `/cenci:implement`'s Phase 8 already runs the
deterministic maintenance checker automatically against doc-affecting changed files on
every run — repairing safe findings and reporting the rest, no setup required. This is
core correctness behavior: it still runs when `maintenance.enabled` is false. The optional
`.cenci/config.json` `maintenance` block controls policy around that check:
`checkDuringImplement: false` keeps the Phase 8 check but makes every repair report-only,
including CI-blocking `fail` results, which disables the Phase 9 push gate;
`generatedDocs` controls marker-bounded generated-section maintenance; `remindAfterDays`
sets reminder cadence; and `maintenance.enabled` gates only optional scheduled-maintenance
and reminder UX. See [`flow/skills/configure/references/config-schema.md`](skills/configure/references/config-schema.md) for the
schema and defaults.

### Documentation policy

`docs.policy` in `.cenci/config.json` sets how much documentation work `/cenci:implement`'s
Phase 8 does. It is optional and `/cenci:configure` never asks about it — add it by hand as
`{"docs": {"policy": "minimal"}}`; a configure re-run preserves it.

- `"minimal"` (the exact, case-sensitive string) — the minimal policy below.
- absent, or any other value — the default policy: Phase 8 behaves as it always has. An
  unknown value prints one warning naming `docs.policy`; an unreadable or malformed config
  falls back to the default and reports `docs: error (policy unresolved)`.

Plan-required and correctness documentation work always runs, while incidental documentation edits and lesson capture are what `minimal` suppresses.
In `minimal` mode, Phase 8 edits documentation only for a doc file the plan names, a
`Docs to update:` item the implementer reported, a changed reading trigger (an
`AGENTS.md`/`CLAUDE.md` read-when pointer whose target this run added, renamed, removed or
made inaccurate), or an admitted lesson (a non-obvious failure or rework a written lesson
could prevent). A run with none of these makes no documentation edits and does not launch the lessons collector.
Phase 8 never looks for new documentation opportunities, but a doc this change made
inaccurate is still recorded and repaired. Maintenance `warn` and `skip` results are reported
without a question; a `fail` still asks Fix now / Stop / Push anyway, and
`maintenance.checkDuringImplement: false` still makes it report-only.

In `minimal` mode, the PR checklist carries one docs status line instead of
`Documentation updated`:

- `docs: none (minimal policy)` — the PR changes no documentation
- `docs: updated <paths>` — the documentation paths the PR changes (`README.md`,
  `AGENTS.md`/`CLAUDE.md`, `docs/**`, and plan-named doc files), comma-separated, including
  docs the run newly created; if the changed files cannot be listed, the line is
  `docs: error (changed-file discovery failed)`, never `none`
- `docs: error (<reason>)` — unchecked; for example an unreadable `Docs to update:` handoff
  (`docs: error (docs-to-update.txt unreadable)`), never reported as `none`

Maintenance failures and coverage gaps still appear in the PR's `## Checklist` and
`## Notes`.

In the default policy, the checklist keeps `- [ ] Documentation updated`, and when Phase 8 records a documentation error the PR's `## Notes` also carries one `Documentation status: docs: error (<reason>)` line naming every recorded reason.

**Checker status, in every mode.** Phase 8 records each documentation validation — the
maintenance checker and any repository docs check the plan names — as `pass`, `fail`,
`skipped (<reason>)` or `unavailable`. A repository docs command runs through your client's
normal permission prompt; cenci adds no allow-list entry for it. A repository without
`flow/skills/maintain/scripts/check.sh` (every repository except cenci's own — the checker
ships inside the plugin)
gets a plain `Maintenance check not run` note under `### Considered and discarded` and no checklist row,
where it previously got a silent skip and then an unchecked row; only `skipped (no doc-affecting changes)`
still renders as a checked `not applicable`.

**Lessons fallback.** When discovery finds no structured lesson tree (`lessons: fallback`), the lessons collector appends one flat `docs/<topic>.md` bullet to the existing owner doc that owns the lesson's subject, and a repository's own lesson system takes precedence over that: with `lessons: structured` it writes one new record in the record directory in the admission doc's format instead, never a flat bullet, and never edits the admission doc or an existing record. The collector deduplicates each candidate against owner docs and records first and reports a duplicate as `Dropped (already owned)` without writing. In `minimal` mode with no lesson system and no fitting existing owner, an admitted lesson is dropped and listed as one line under the PR's `## Notes` → `### Considered and discarded`, and no file is created; a new topic doc or a `## Critical Rules` bullet appears only in `default` mode when no convention is discovered (`convention: none`). A repository's lesson-validation command runs only when the plan's `Validations:` line names it, and a failure goes through the same Fix now / Stop / Push anyway question as any other docs check.

### Documentation routing

Documentation edits land in the repository's actual owner docs rather than in a layout the
pipeline assumes. Phase 1 runs the read-only `scripts/doc-conventions.sh discover` against
the repository and forwards its output to the planner as a `Documentation discovery:` block.
The script prints paths and classification lines only, never a file's content: `agents:`
(each `AGENTS.md`, or a legacy `CLAUDE.md` with no sibling `AGENTS.md`), `index:` (a
`docs/index.md` or `docs/README.md`), `owner:` (every other Markdown file under a `docs/`
directory at any depth, root or per-project), exactly one `lessons:` line
(`structured admission=<path> records=<dir>` or `fallback`), and `skipped:` for a symlink
that was not read (outside the repository, dangling, a loop, or resolving into a pruned
directory such as `.git`). Classification is by path alone. A
repository with none of these prints `convention: none` followed by a `recommend:` block of
`evidence:`-backed suggestions: a root `AGENTS.md` router and `docs/<topic>.md` focused
owners. A large repository prints a long `owner:` list, which costs planner context; the
output is paths only.

The planner records the result in a `### Documentation Routing` section of the plan
(Discovery, Routers, Index, Owners, Lessons, Validations, Recommendation). A
`convention: none` recommendation is only ever a recommendation there, never a migration
step in `### Files to Modify`. The section is forwarded verbatim to the implementer, the
Phase 6 + 7 reviewers and Phase 8. Discovery is advisory: when the script cannot run (any
non-zero exit, or empty stdout), the plan records `Discovery: unavailable (<reason>)` and
Phase 8 runs `discover` itself against the worktree. A plan written before routing existed
gets the same Phase 8 fallback. When that second discovery is unavailable too, Phase 8
reads the root and project `AGENTS.md` and any docs index directly, writes only to owners
the plan names or those files route to, and creates no new file.

Phase 8 then routes writes to the discovered owners. It checks which Markdown files still
name a user-visible term the change altered (`scripts/doc-conventions.sh mentions`),
updates those the change made inaccurate, and leaves `AGENTS.md` and any `README.md` that
does not name the term unchanged. A router (`AGENTS.md`/`CLAUDE.md`) changes only when the
run adds a new focused owner doc or makes an existing reading trigger inaccurate, or when
the user or the plan explicitly requires the edit; feature contracts, component catalogs,
setup detail and operational procedures go to their focused owner doc. A `CLAUDE.md` that is
only `@AGENTS.md` stays exactly that import. Only when no convention is discovered do the
old fallbacks remain (append under `## Critical Rules`, a new topic doc for clustered
lessons). A doc file the plan names is always written, in every `docs.policy`, and explicit
user instructions and approved plan deliverables override the `minimal` restrictions.

### UI tickets

UI implementations are the most error-prone, so the pipeline adds a guard for tickets classified as frontend:

- **PR screenshots** — screenshots captured during visual verification (`playwright-cli`) are embedded in the PR body to speed up review. They're hosted in a temporary **secret gist** rather than committed to the repo; delete it after merge with `gh gist delete <gist-id>` (the PR body includes the command).
- **Acceptance evidence** — the optional `uiEvidence` object in `.cenci/config.json` declares which screenshots a UI ticket needs: `sources` (`gist`, and optionally `gallery` for the component gallery page) and `locales`. Without it, one gist screenshot is enough (one local capture before the gist exists), and no gallery or locale is asked for. A `gist` value must be an https URL with a host and a path; a `gallery` or `capture` value must be such a URL or a path ending in png, jpg, jpeg, webp or gif. A line with any other value counts as missing evidence. A diff-only review of a UI ticket still fails.
- **No gallery page** — when `gallery` is configured but the gallery has no page for the changed component, the acceptance reviewer searches the gallery and records an `Evidence: no gallery page: <reason>` line, which is accepted in place of the gallery screenshots.

The value is read from the main checkout only; see `skills/configure/references/config-schema.md` for the fields. **Upgrading:** a repository that relies on the gallery screenshot rule must set `uiEvidence` before upgrading, or the gallery check stops without a warning.

### Usage controls

For lower limit pressure without removing quality gates, add optional settings to `.cenci/config.json`:

```json
{
  "cenci": {
    "compactImplementation": false,
    "reviewConcurrency": "parallel",
    "implementerConcurrency": "parallel",
    "implementerMaxConcurrency": 2,
    "diffContextMode": "inline",
    "liteReviewEnabled": true
  }
}
```

- `compactImplementation: true` lets small S, low-risk tickets with one delegated lane combine red/green/refactor into one implementer turn while still requiring red failures, green implementation, refactor/reuse checks, and its final build/test/lint run as the single Completed-Change Verification. Default false; this repository opts in. UI visual checks and screenshots still run.
- `implementerConcurrency: "parallel"` (default) runs eligible independent lanes in parallel in both Claude and Codex; `"sequential"` runs one worker per lane in dependency order. Plans always explain their parallelism decision. UI, sensitive work and unisolated test resources stay sequential. Either way, one Completed-Change Verification covers the combined change.
- `implementerMaxConcurrency: 2` (default) caps simultaneous implementers, further limited by the client's available worker slots; sequential mode uses one. Shared foundation/interface work can finish in an earlier wave, followed by independent consumers. Every file has one owner across all waves. Workers run scoped tests; after all waves comes refactor, then one Completed-Change Verification (the lane barrier: full build/test/lint), then the usual reviews. Failed prerequisites stop queued and dependent work.
- `reviewConcurrency: "sequential"` runs the same security, code, and silent-failure reviewers one after another instead of in parallel.
- `diffContextMode: "file"` passes reviewers a patch file path and changed-file list for large diffs instead of duplicating the full diff in every prompt.
- `liteReviewEnabled: true` (default) classifies each diff into `full` (all three reviewers), `lite-docs` (no reviewers, for docs-only diffs), or `lite-small` (`code-reviewer` only, for small config/data-only diffs). Anything touching `.claude/**`, `skills/**`, `agents/**`, `CLAUDE.md`, or a danger pattern (auth/security/secrets/CI workflows) always forces `full`. Set to `false` to force the full trio on every run.

Planning and refinement both resolve obvious defaults and repo-supported choices before asking questions. A conventional ticket can need no clarifying questions; question caps are ceilings, never quotas. Interactive refinement records judgment calls with their rationale and alternative in `### Decisions` and asks only consequential or unresolved choices through the question tool. A choice the repo or earlier answers already settle is recorded, never asked as a confirmation. Once questions and validation are complete, refinement updates GitHub without another confirmation. Set `refinement.confirmBeforeApply: true` to request final review; an invalid value requires review with a notice. Lean mode controls question selection independently, and unanswered consequential questions still block automatic application.

`/cenci:configure` exposes final refinement review, refinement automerge eligibility, planning autonomy, and the fleet planning/attended/automerge controls separately. Existing refinement settings do not suppress new leaf questions on a delta run; `--all` reopens recorded choices. Host fleet changes use the corresponding CLI commands; sandbox configure runs report host instructions instead of claiming to change the daemon's settings.

Refinement never asks a browser-access question, whatever the ticket's classification: for frontend/UI work it assumes interactive browser verification in both modes and records that assumption, and for other work it records the derived outcome. Explicit restrictions on browser use and genuine product or security decisions still need resolution. Each ticket's `Browser` label and automerge eligibility are computed and displayed before writing, including every split child.

Not a usage control, but a related toggle documented here since it also changes planning session shape: top-level `"planning": { "autonomy": "lean" }` is a **safety/checkpoint toggle**, not a cost control. (For how this combines with dispatch's planning pickup and babysit's automerge into an unattended chain, see [The autonomous loop](../docs/autonomous-loop.md).) Default (unset, or any value other than the exact string `"lean"`): `"interactive"` — planning resolves supported choices as `auto-adopted:` answers, asks consequential or unresolved questions through the question tool, and stops for human plan review. Both modes let the planner self-answer everything outside three stop classes (security-sensitive, destructive/irreversible, scope blowup — scope blowup means a real split recommendation), and settle the contradiction and product-ambiguity questions it can justify from the repo instead of asking them. In `"lean"`, each judgment call is recorded as a `decided:` entry (a contradiction or ambiguity with exactly one grounded resolution is still self-answered silently), announced in one `<!-- cenci-decision -->` ticket comment and a `## Planner Decisions` section of the PR body, and overruled by commenting on the pull request; such a plan is persisted as `approval: lean-decided`. A contradiction that makes an acceptance criterion unsatisfiable (or changes its text), or a question with no option justifiable from the repo, still stops. The one exception is an evidence-only contradiction — the criterion's observable outcome is unchanged and only how it is proved (or a factual reference such as a name, a path or a date that has passed) is replaced, with the repository fact cited and the criterion neither security-sensitive, destructive nor a scope change — which is decided and notified as a `decided:` entry like any other, leaving the criterion's text unedited. When a plan comes back with no escalations, the session takes the Lean Approval Path (see the [board lifecycle](#board-lifecycle) section above) and `cenci` computes the verdict over the saved plan (see [Plan authorization](../watch/README.md#plan-authorization)): an eligible plan is approved and continues straight into Phase 2 in the same session, and a held one ends the session until `cenci dispatch approve` or an attended launch. An `L` estimate with a reasoned `None — <rationale>` no-split verdict passes the Split Gate but is held with `size`, so it no longer continues in the same session. When lean planning *does* hit an escalation, it never falls back to an interactive prompt: it persists a draft plan (`status: awaiting-input`), posts the question as a ticket comment, swaps the board label to `Input Needed`, and stops — a human answers on the ticket, and `cenci dispatch` now relaunches it automatically once it detects that answer (a fresh manual `/cenci:implement` run also still picks the draft back up, for a repo not running the dispatch loop).

### Optional: RTK command-output compression

cenci also benefits from external command-output compression tools such as [RTK](https://github.com/rtk-ai/rtk). RTK is a CLI proxy that filters common development command output before it enters the LLM context, with claimed 60-90% reductions on commands such as `git diff`, `rg`, test runners, build tools, Docker, and GitHub CLI.

RTK is especially useful for cenci phases that run command-heavy verification and review:

- Phase 3-5: test, build, lint, and type-check output
- Phase 6-7: `git diff`, changed-file lists, and reviewer context
- Phase 9: `git status`, `git log`, `gh`, push/rebase diagnostics

Install and initialize RTK separately:

```bash
# Linux/macOS quick install
curl -fsSL https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh

# Initialize for Claude Code
rtk init -g
```

After restarting Claude Code, Bash commands are rewritten through RTK automatically where supported. Claude Code built-in tools such as `Read`, `Grep`, and `Glob` do not pass through RTK hooks, so keep using cenci's lazy phase files and concise agent outputs for context reduction inside the plugin itself.

## Ticket sizes

Before writing implementation tickets, an independent planner inventories minimum work,
including registration/guard paths, generated assets, tests and docs. Refinement reconciles
unique paths and supported upper estimates and re-cuts infeasible partitions in the same pass.
Refinement records shared sizing evidence for the whole change and for every proposed
child: affected files, estimated changed lines, tests/docs, shape and uncertainty.
Planning compares against that evidence before escalating a size disagreement, separating
omitted required work from estimate corrections and unrequested expansion. Legacy tickets
get their missing evidence reconstructed during planning. A human may explicitly accept an
unchanged original-M correction within L, including previously unbudgeted required work, with
a one-PR rationale rather than an inseparability claim. Keep original M visible and accepted L
and `### Size Acceptance` in the plan and PR, with full founder review and several exclusive
M-bounded lanes. Unattended runs cannot infer approval; prior approval is reused only under
**Reuse within the accepted bound** in `docs/ticket-sizing.md`. Over-L work, incomplete evidence and uncovered requirements
still stop. Refine now is interactive-only: in an interactive session, selecting **Refine now**
immediately runs refinement in the same session, carrying
child/parent, target, sibling partition/coverage, dependencies, evidence and Q&A. An unattended
(lean) sizing stop offers only `Proceed as a single PR` and `Stop`, or `Accept corrected L — keep
the original scope` and `Stop`, or, on a hard stop, a parked notice with no option; a reply on
the ticket never starts refinement, whatever `refinement.autonomy` says. You run
`/cenci:refine <target>` yourself; once that refine session has re-applied `Refined`, a reply
relaunches a run that re-plans the ticket from its current body. A split child
targets its parent; reconcile siblings before creating children. Normal ownership, confirmation
and split-depth gates remain. If invocation is genuinely unavailable, return one self-contained,
copyable client-native prompt immediately with the target and complete sanitized packet.
On sizing/split stops, remove `Working` from the original ticket/child before stopping or
handing off, preserving assignees and unrelated labels; unattended stops use `Input Needed`.
Explicit client Plan mode skips forbidden issue writes and reports pending cleanup; ticketless
runs have no issue to update. Accepted-and-continuing work retains `Working`.
Accepted corrections use `Size: L (<files> files, <lines> lines) vs accepted L (original ticket M)`
in the PR, with the acceptance record and explicit full founder read requirement; green checks
alone do not grant merge authority.
See [Sizing evidence and reconciliation](docs/ticket-sizing.md#sizing-evidence-and-reconciliation).

Every refined ticket carries `### Size Estimate: <letter>` with the letter's bound line and a rationale — the contract in [`docs/ticket-sizing.md`](docs/ticket-sizing.md), mirrored from the Velka workflow docs:

| Size | Bound | Review |
|---|---|---|
| **S** | `<= 10 changed files, <= 400 changed lines`, one concern in one project, no schema change, no automerge protected path | Bot review; automergeable |
| **M** (default) | `<= 30 changed files, <= 2,000 changed lines`, one feature slice, API plus UI allowed, at most one migration | Bot review plus founder skim unless the repo sets `maxSize: "M"` |
| **L** | `<= 60 changed files, <= 5,000 changed lines`, several coupled slices with a recorded stacked-M rationale, or an explicitly accepted unchanged original-M correction above | Bot review plus full founder read |

Lines are insertions plus deletions, generated files and lockfiles included. Anything beyond L is split, never written as one ticket; model capability is never a reason to size up; which sizes may automerge is the repo's `automerge.maxSize` (`S` default, `M` opt-in, `L` never), with `maxChangedFiles`/`maxDiffLines` capped at that size's bound (S: 10 / 400, M: 30 / 2,000) and an `M` opt-in merging M PRs with bot review only. The size is enforced four times: `/cenci:refine` writes it (and rejects vague acceptance criteria — every criterion names an observable behavior, state or output, and edge cases are listed individually; refine also flags criteria whose named evidence is missing, that claim an already-in-scope path is "unchanged", that carry a calendar date, or whose proof exists only at PR time); the planner's `### Size Check` stops unresolved over-bound work before implementation, with only the explicitly accepted unchanged M-to-L correction defined above; every implementation lane is at most one M with a context budget of about half the model's window; and Phase 9 writes the measured `Size: … vs ticket …` line into the PR body, keeping mismatches visible and carrying accepted L and its human acceptance without granting merge authority from green checks alone. A repo that declares `sizing.generatedPaths` in `.cenci/config.json` (read only through `cenci planning generated-paths --json` from the confirmed default-branch tip) gets a planner `### Size Check`, a Split Gate and a PR `Size:` line that report hand-written and generated totals separately: the S, M and L proxies read the hand-written total, generated work has its own fixed ceiling (a cenci extension to the table, not configurable), and every sensitive-path hold and automerge cap still counts every path.

## Ticket Splitting

When a ticket's scope exceeds L during `/cenci:refine`, the skill splits it into numbered child tickets (e.g., "(1/3)", "(2/3)", "(3/3)") with explicit dependency ordering — which children can be implemented in parallel and which are sequential. Splitting is a **coverage exercise**: the refiner enumerates every acceptance criterion, edge case, verification step, documentation item and boundary of the parent as a numbered list and assigns each number to exactly one child, whose acceptance criteria are the parent items it owns copied verbatim plus its own (never a summary, never an edge case compressed into a heading); an item that fits no child fails the split — `scripts/coverage-map.sh` checks this mechanically before any write and again against the created children, and the parent gains a `### Coverage map` naming each item's owner while its own criteria stay unchanged. Each child carries its own `### Size Estimate` (at most M unless it records why it is L), its series position and sibling names, the parent's milestone, and native relations only. Each child references the parent in its body and is linked to the parent as a native GitHub sub-issue, so the parent renders the child enumeration and progress directly in the GitHub UI; dependency ordering lives in the child bodies (and, when non-trivial, a short prose "Execution Order" note on the parent). Closing the parent is `/cenci:close`'s job: it refuses until every child is closed and the acceptance reviewer has compared the parent's original criteria and edge cases, item by item, against the **merged** child PRs and their tests and docs (never the child issue bodies), posts the result on the parent, turns every partial or missing item into a new child under the same parent, and closes only on zero gaps; a UI parent closes only when its required screenshots are present as well, and one that lacks only those is left open with the review posted and no new child. Children inherit the parent's milestone and every parent label except the lifecycle markers and per-ticket refinement grants (`Refined`, `Working`, `Planned`, `In Review`, `Implemented`, `automerge:ok`, `Browser`, `ui:visual-check`). Of the remaining labels, UI classification labels reach only frontend children, while priority, team and other labels and the milestone are always inherited, so a split never drops its children out of the milestone. `automerge:ok`, `Browser` and `ui:visual-check` are never inherited — each child earns them independently, or not, at refine's Confirmation Gate. When `/cenci:implement` creates a PR for the last open child, phase 9's Parent Close Gate audits the parent's acceptance criteria first: the PR closes a non-UI parent alongside the child only when every criterion has concrete delivered evidence (in this worktree's diff or a merged sibling PR); on any gap the PR references the parent as `Related to`, the unmet criteria are posted as a comment on the parent, and the parent stays open for triage (#661) — and a retry reconciles the commit trailer, PR body, and GitHub's closing reference to whatever verdict this entry's fresh audit produces, not the verdict an earlier attempt may have written (#879). That trailer is babysit's evidence: parent completion itself is reconciled by `cenci babysit` at merge time from the live native sub-issue graph plus the gap-report check, and babysit closes a parent only when the merged PR closes it after a passed Parent Close Gate, and otherwise holds it for `/cenci:close <parent>`. The Parent Close Gate holds every UI parent for `/cenci:close <parent>`, even when every criterion is met, because it cannot prove the required screenshots. A plan-time `isLastChild` value recorded when the plan was written never closes the parent: phase 9 re-reads the live sub-issues on every entry, and two sibling PRs open at the same time end in a hold rather than an unaudited close.

## Architecture

The plugin uses specialized agents with isolated contexts:

| Agent | Role | Model | Effort | Permission Mode |
|-------|------|-------|--------|-----------------|
| **context-gatherer** | Bundles ticket, design, and project context into a file for the planner | haiku | n/a (haiku) | acceptEdits |
| **refiner** | Refinement analysis for `/cenci:refine`: ambiguity, questions, refined ticket proposal | opus | high (pinned) | plan (read-only) |
| **planner** | Analyzes tickets, produces implementation plans | opus | high (pinned) | plan (read-only) |
| **implementer** | TDD: writes tests first, then implementation | sonnet | high (pinned) | acceptEdits |
| **security-reviewer** | OWASP-focused security review | opus | high (pinned) | plan (read-only) |
| **acceptance-reviewer** | Grades a PR against its ticket's acceptance criteria, edge cases, boundaries and documentation items (covered/partial/missing/unrequested, plus `pending-pr` in the pre-PR pass only); runs after implementation, before code review, in `/cenci:review` PR mode, and for `/cenci:close` | opus | high (pinned) | plan (read-only) |
| **code-reviewer** | PR-style quality review | sonnet | high (pinned) | plan (read-only) |
| **silent-failure-hunter** | Swallowed-error and silent-fallback detection | sonnet | high (pinned) | plan (read-only) |
| **duplication-analyzer** | Copy-paste and extraction analysis for `/cenci:refactor` | sonnet | high (pinned) | plan (read-only) |
| **structure-analyzer** | File-size and test-organization analysis for `/cenci:refactor` | haiku | n/a (haiku) | plan (read-only) |
| **security-analyzer** | OWASP audit for `/cenci:refactor` | sonnet | high (pinned) | plan (read-only) |
| **domain-specialist** | Bounded second opinion for difficult planning, security, diagnosis, and conflicting findings | fable | high (pinned) | plan (read-only) |
| **lessons-collector** | Routes genuine mistakes to the repository's lesson system or an existing owner doc | haiku | n/a (haiku) | acceptEdits |
| **backlog-maintainer** | Audits Followup tickets for duplicates and consolidation opportunities | sonnet | medium (pinned) | plan (read-only) |
| **docs-maintainer** | Audits documentation accuracy and completeness | sonnet | medium (pinned) | plan (read-only) |
| **rules-maintainer** | Audits project rules and accumulated lessons | sonnet | medium (pinned) | plan (read-only) |
| **portability-maintainer** | Audits client configuration and adapter portability | sonnet | medium (pinned) | plan (read-only) |
| **structure-maintainer** | Audits project structure and file organization | sonnet | medium (pinned) | plan (read-only) |

**Model & effort tiering**: Opus where judgment is concentrated — the **refiner**, **planner**, **acceptance-reviewer**, and **security-reviewer** agents run opus because refinement scope, acceptance criteria, and splits steer every later phase, the saved plan steers the whole unattended pipeline, deciding whether a ticket was actually delivered is the judgment the founder relies on most, and a missed vulnerability is the costliest review failure. Refinement's opus lives in the **refiner agent** rather than the refine skill's frontmatter because a skill-level `model:` pin only lasts the invoking turn — in a multi-turn Q&A loop every follow-up turn silently reverts to the session model, while an agent-level pin holds for the agent's entire run. Sonnet for pipeline orchestration and implementation (`/cenci:refine` and `/cenci:implement` pin `model: sonnet` for orchestration, relaying, and writes; `/cenci:babysit` pins `model: sonnet` so long-lived loop ticks stay cheap). Haiku for mechanical work — context-gatherer, structure-analyzer, lessons-collector, and `/cenci:sync`.

Effort is the second lever: model picks how *capable* the agent is (failures that look like "it didn't know enough"), effort picks how *thorough* it is (failures that look like "it didn't try hard enough"). Subagents inherit the **session** effort level by default. Core pipeline agents pin `effort: high` for refinement, planning, implementation, reviews, duplication/security analysis, and specialist escalation. Anthropic's Opus 5.5 guidance reports low-effort Opus 5.5 reviewing at least as well as prior high-effort Opus, so lowering reviewer effort is a reasonable experiment once you trust the baseline — the pins stay so a low-effort session never silently degrades the unattended pipeline. The backlog, docs, rules, portability, and structure maintainers pin `effort: medium` as a predictable baseline for routine audits instead of inheriting the session setting. These are defaults, subject to the overrides below; an effort setting does not guarantee review quality. Skills deliberately stay unpinned: they run during interactive phases, where the user's session effort preference should win. Haiku agents can't be tuned — haiku doesn't support effort.

Routine tiering stops at Opus. The **domain-specialist** adds a read-only Fable second opinion for difficult planning, security boundaries, silent failures, repeated unexplained defects, and conflicting audit findings. Codex ships the same role pinned to **gpt-6.2-astra**, high effort. Skills apply the bounded triggers in [Selective model escalation](docs/model-escalation.md); the normal agents retain their models and all edits, questions, approval gates, and verification stay with their existing owners. Model-access failures are reported, never silently downgraded, and do not extend repair budgets. OpenCode remains paused.

These pins are visible in each skill's and agent's frontmatter and override the session model for that skill/agent only. **Caveat**: the `CLAUDE_CODE_SUBAGENT_MODEL` pin (see Troubleshooting) overrides agent frontmatter and flattens the model tiering — set it only on 1M-context sessions where the delegation gate applies. For effort, `CLAUDE_CODE_EFFORT_LEVEL` takes precedence over both agent frontmatter and per-invocation overrides, flattening the effort tiering while set. On Claude Code v2.1.292+, a per-invocation `effort` parameter for a non-fork subagent overrides its frontmatter and persists when resumed. Leave the environment override unset to preserve per-role effort. See [Claude Code's effort precedence](https://code.claude.com/docs/en/sub-agents#choose-an-effort-level).

External integrations use the `gh` CLI rather than MCP servers, keeping permissions simple and avoiding token overhead. Optional MCP servers: Context7 (live documentation lookup).

> **Migration (Context7 moved to project scope)**: existing users lose the plugin-provided
> Context7 server when they update to this version — cenci no longer ships a plugin-scoped
> `.mcp.json`. Re-run `/cenci:configure --all` and select Context7 to write it into the project's
> own `.mcp.json` (pinned to a specific version, with `CONTEXT7_API_KEY` read from the shell
> environment). The same run also heals any stale `mcp__plugin_cenci_context7__*` permission
> entries left over from the old plugin-scoped setup.

## Known Limitations

- **SSH git remotes in the container**: The sandbox container injects the `gh` CLI's HTTPS credentials only (`~/.config/gh/hosts.yml`) — your SSH keys are **not** mounted into the container. So pushing to an SSH remote (`git@github.com:...`) has no credentials and fails. **Recommended**: use HTTPS remotes (`git remote set-url origin https://github.com/<owner>/<repo>.git`) so the `gh` credential helper authenticates the push, or push manually when prompted.
- **New repos with no commits**: `git worktree add` requires at least one commit. The pipeline handles this automatically by creating an initial commit if needed.

## Troubleshooting

### A write guard stopped a call

Read the first line for the reason and the supported next step. For a search,
shorten the literal and use Grep or plain `rg`. For an authorized source edit,
verify the feature worktree and use Edit or `apply_patch` at the absolute path.
Keep protected files unchanged. See [guard guidance](docs/guard-guidance.md)
for the session scope, live checks and local diagnostics.

### `git push` fails inside the container
The container has no SSH keys — only the `gh` CLI's HTTPS credentials are injected. An SSH remote (`git@github.com:...`) has nothing to authenticate with. Options:
1. Switch to HTTPS so the `gh` credential helper authenticates the push: `git remote set-url origin https://github.com/<owner>/<repo>.git`
2. Push manually when the pipeline prompts you

### `git worktree add` fails with "not a valid reference"
Your repo has no commits. The pipeline should handle this automatically. If it doesn't, create an initial commit: `git add -A && git commit -m "chore: initial commit" --allow-empty`

### GitHub CLI not authenticated
Run `gh auth login` and follow the prompts. Verify with `gh auth status`.

### Agent prompts for file edit permissions
This should not happen inside the sandbox container, where Claude Code runs with `--dangerously-skip-permissions` and ignores `permissions.allow`/`deny` entirely. If you see prompts, you are likely running plain `claude` (no skip-permissions) — verify `.claude/settings.json` includes `Write` and `Edit` in `permissions.allow`, or re-run `/cenci:configure` to regenerate settings.

### Subagent reviews blocked: "Usage credits required for 1M context"
The pipeline ran inline and skipped the dedicated reviewer agents (security-reviewer, code-reviewer, silent-failure-hunter). This happens when your session runs a **1M-context** model (model ID ends in `[1m]`, e.g. `claude-opus-4-8[1m]`).

The `[1m]` flag is session-level: every subagent inherits it but **not** the session's extra-usage entitlement, so `Task` delegation is gated — even with a `model: sonnet` override and even with usage credits enabled (Claude Code bug [#51060](https://github.com/anthropics/claude-code/issues/51060) / [#57249](https://github.com/anthropics/claude-code/issues/57249)). cenci's reviewers need the standard 200K context.

- **Permanently (keeps your main session on 1M):** run `/cenci:configure --all` and answer **Yes** to "Pin subagents to 200K" — it sets `CLAUDE_CODE_SUBAGENT_MODEL=claude-sonnet-5` in `~/.claude/settings.json` so every subagent runs on Sonnet 200K while your main session keeps 1M. Restart for it to take effect. (Pin Sonnet, not Opus: Opus auto-upgrades to 1M on Max/Team/Enterprise plans and would re-trigger the gate. Note the pin overrides agent `model:` frontmatter, flattening cenci's model tiering while set — unset it on standard 200K sessions.)
- **Now (this session), or if pinning doesn't clear the gate:** run `/model sonnet` to put the whole session on 200K, then re-invoke the skill. Note `/model opus` will *not* drop you to 200K on a plan that auto-upgrades Opus to 1M.

## Project Structure

```
flow/
├── .claude-plugin/   # Claude Code plugin manifest (plugin.json)
├── .codex-plugin/    # Codex plugin manifest (plugin.json)
├── agents/           # Subagent definitions used by the pipeline, review, refactor and maintain skills
├── skills/           # One directory per skill: SKILL.md (Claude Code), optional codex.md (Codex), phases/, references/, scripts/
├── hooks/            # Claude Code hooks (hooks.json) and their guard/bootstrap scripts under hooks/scripts/
├── codex/            # Codex hooks, guard canary, checkpoint runtime, agent-role install and their tests
├── opencode/         # OpenCode portable-skill installer (currently disabled) and its test
├── scripts/          # Repo-level tooling, including run-checks.sh (the single test + validation entry point)
├── tests/            # Contract and regression suites run by scripts/run-checks.sh
├── templates/        # Files configure writes into target repos (AGENTS.md variants, settings, Codex config, docs)
│   └── docs/
│       └── git-workflow.md   # Template copied into generated repos
├── docs/             # On-demand topic docs for flow maintainers
│                     # (git workflow lives at <repo-root>/docs/git-workflow.md, not here)
├── AGENTS.md         # Project instructions for agents working on flow
└── README.md
```

For the per-file inventory of skills, agents, workflow dependencies and docs, see the
generated maintainer inventories under [Skill portability](#skill-portability); they
are regenerated by `skills/maintain/scripts/check.sh --write`.
