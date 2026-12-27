# Codex maintain procedure

Planning-request Plan-mode self-check first: before any other planning step, follow `codex-runtime`'s **Approved-plan handoff** (artifact `.plans/codex/maintain-<mode>[-<scope>].md`, target `<mode>` or `<mode>-<scope>`).

Read `project-core`, `codex-runtime`, `shell-rules`, `subagent-safety`, and `worktrees`.
The planning turn runs in Plan mode; Phases 1–5 are repository-read-only and make
no file, worktree, checkpoint, ticket, label, commit, push, or pull-request mutation.
When the user approves an applying choice, return the approved finding IDs and repairs
as the apply plan; the persist step records it in the artifact and `apply` reads it from there.
Keep authenticated mutations and every user question in the root agent.

## Phase 1 — Scope

Parse the first argument as the mode when it is `structure`, `docs`, `clients`, `rules`,
`backlog`, or `all`; blank defaults to `all`. Mode `backlog` mutates GitHub issues rather
than repo files, so it is excluded from `all` and must be requested explicitly. Parse the
next token as scope only when it exactly matches a configured project slug. The remaining
text is additional context.

Read the root and applicable project `AGENTS.md` files. If mode is `structure`, `docs`, `clients`, or `all` and scope is `watch` or `sandbox`, report `not yet covered` and stop before Phase 2. Scope `flow`, or omitted scope in the configured repository, continues. Mode `rules` continues normally for scope `watch` or `sandbox` because the `context-budget` check in `check.sh` and `rules-maintainer` are both project-generic.

## Phase 2 — Deterministic check

Resolve `<repo-root>` to an absolute path and verify it is the intended checkout. Run `bash flow/skills/maintain/scripts/check.sh --advisory` with the shell tool working directory set to the verified absolute `<repo-root>`. Parse the JSON from stdout; do not use `--report-file` or redirect it into the repository. Advisory mode is the only checker mode allowed before approval because it runs repository-read-only static checks and explicitly skips executable and network checks.

If the checker exits 2, emits malformed JSON, or otherwise cannot provide a structured
summary, report the deterministic layer as incomplete and stop before worker delegation;
never invent a clean result.

## Phase 3 — Worker audit

Delegate only read-only analysis, including `## Critical Rules` / topic-doc rule curation,
using generated Codex agent adapters when available or built-in workers with the same
bounded prompts from `flow/agents/*-maintainer.md`:

- Mode `structure` launches only `structure-maintainer`.
- Mode `docs` launches only `docs-maintainer`.
- Mode `clients` launches only `portability-maintainer`.
- Mode `rules` launches only `rules-maintainer`.
- Mode `backlog` launches only `backlog-maintainer`; it is never part of `all`, since its
  apply path mutates GitHub issues rather than repo files.
- Mode `all` launches all four workers in parallel.

Give every worker the resolved mode, scope, additional context, applicable mode file,
the deterministic JSON, and the absolute path of the shared finding reference. Workers may
read and search only; they never edit files, mutate GitHub, create worktrees, or ask the
user questions.

The finding reference is `${PLUGIN_ROOT}/skills/maintain/finding-schema.md`. Resolve `${PLUGIN_ROOT}` to a literal absolute path before launch, put that absolute path in every worker prompt, and tell the worker to read it before analysis for the eight-field schema, the base redaction rule and the output template. A fresh worker does not inherit the parent's loaded skills, so never rely on the parent having loaded this file.

If `${PLUGIN_ROOT}` cannot be resolved to an existing `finding-schema.md` file, mark the maintainer workers incomplete and do not launch them.

Treat an errored, timed-out, or malformed worker result as an incomplete run for that
worker's categories. A worker whose result is the literal marker `INCOMPLETE AUDIT:` (finding
reference missing or unreadable) is also an incomplete run. Do not translate it into “no findings,” retry it as a different
category, or imply that category was verified clean.

## Phase 4 — Report

Before presenting recommendations, apply the synthesis trigger in the plugin's
`docs/model-escalation.md`. When completed audits contain conflicting architectural
recommendations, delegate their bounded reconciliation to `domain-specialist`.
Validate its source evidence and retain finding IDs, the eight-field schema, and
every incomplete-audit status; this pass does not expand the audit or approval scope.

Present the deterministic results grouped by pass, warn, fail, and skip, including each
non-pass result's concrete fix. Then list worker findings grouped by Structure,
Documentation drift, Generated index drift, Client mismatch, Test gap, Rule hygiene, and
Followup backlog, with severity and repair confidence visible.

List every incomplete worker category separately with its reason. Completion counts and
approval scope include only checks and workers that actually completed.

## Phase 5 — Approval

Ask exactly once with Codex's available user-input mechanism which actions to apply.
Offer only choices supported by the mode and findings that actually ran:

- **all deterministic repairs** — every deterministic repair plus High/Medium-confidence
  worker findings.
- **critical+high findings** — only Critical/High worker findings.
- **docs+indexes only** — only when mode `docs` or `all` ran.
- **rules only** — only when mode `rules` or `all` ran.
- **let me select findings** — present numbered finding IDs for explicit selection.
- **report only** — apply nothing.

Report only is terminal: do not create a worktree, mutate files or GitHub, commit, push, or open a PR. For an applying choice, emit an explicit apply plan containing the mode,
scope, completed/incomplete categories, selected finding IDs, and exact proposed repairs.
`apply` receives this approved plan only from the verified artifact; it must not expand
the selection or silently substitute a new audit.

## Phase 6 — Apply

In `apply`, after `verify`, first run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path. This covers `backlog`'s GitHub path and the four repo-audit modes, before the goal create step and the first
checkpoint `advance`. The persist turn runs the same guard canary before it writes either the artifact or the checkpoint; the Plan-mode phases above run none.

Mode `backlog` uses a different apply path: it consolidates GitHub issues (merge duplicates,
batch small items, promote) and mutates no repository files, so it creates no worktree,
branch, commit, or PR, and skips the `check.sh`/health-gate re-verify — follow the
GitHub-issue apply path in `modes/backlog.md`. Its title-carrying polish-ticket create uses
`gh api ... --input` with a payload `jq`-composed from file-tool-authored raw title/body
inputs, never an inline `--title` and never a hand-escaped JSON literal. The rest of this
section applies to the four repo-audit modes, and follows `base-freshness.md` for the base
resolution, freshness probe, integration, push-policy, and gate mechanics below.

Resolve `<base>` first, before generating the run token: `git -C <repo-root> symbolic-ref
--short refs/remotes/origin/HEAD` prints `origin/<name>` — strip the `origin/` prefix; if
it errors because no remote HEAD is set, fall back to `main`. Carry `<base>` forward as
literal text; the dedicated worktree branches from `<base>`, never a hardcoded `main`.

Verify `apply` read the approved apply plan from the artifact `verify` proved. Run the **Goal lifecycle**
create step (`<path>` is `verify`'s repo-relative `planPath`), then advance the maintain
checkpoint to `worktree`, passing the step's outcome as `--goal`, and generate and validate one run token following the shared worktree
procedure; reject an empty, dot-only, traversal-containing, or non-portable token. Create
the dedicated worktree from `<base>` and the verified repository root and record its
resolved absolute path as `<worktree-path>`.

Create the dedicated worktree before any repository mutation. Every edit and generated
file must resolve beneath the absolute `<worktree-path>` and contain a `/.worktrees/`
segment. Only the private commit message and its temporary directory specified by
`shell-rules` are exempt.
Apply only the selected repairs. Run `check.sh --write` only when a selected
Generated index drift repair requires it and `maintenance.generatedDocs` is not explicitly
`false`.

**Gate A** — with the approved edits complete, run `base-freshness.md`'s freshness probe
against `<base>` now, before the verification below. If the probe reports the base
advanced, integrate it via `base-freshness.md`'s Integrate the base routine (rebase when
the branch is unpublished, a non-rewriting merge when it's already published), then rerun
the complete verification before continuing. An unfetchable base or a genuine probe error
stops the run here, fail closed, the same as any other Phase 6 failure below.

Every checker invocation in this phase uses the shell tool working directory set to the verified absolute `<worktree-path>`. Run the executable/default checker only after approval:
`bash flow/skills/maintain/scripts/check.sh`. Re-run it after any approved `--write` or
manual repair, and require a structured summary with zero warn/fail results. Then run
Flow's configured health gate from the same absolute worktree according to
`docs/health-gates.md`.

If the checker crashes, any selected finding remains, the checker reports warn/fail, or
the health gate is not green, run `checkpoint.mjs block`, leave the goal as it is (**Goal lifecycle** stop step), retain the worktree and
branch, and stop without committing, pushing, or opening a PR. Report the distinct failure
and its captured output.

**Gate B** — immediately before the first push, run the freshness probe again. If the base
advanced again, integrate it, rerun the complete verification, and probe again.
Repeat until the probe reports fresh in the same turn as the push.
Never push, and never open a PR, from a tree the probe has not just confirmed fresh. Once
fresh, push the branch:

```bash
git -C <worktree-path> push -u origin chore/maintain-<run-token>
```

per `base-freshness.md`'s push policy: a plain push only, never a history-rewriting or
hook-skipping flag of any kind. A non-fast-forward rejection means the remote branch
advanced further: fetch it, integrate with a non-rewriting merge, rerun the complete
verification, push again — never force.

After both verification layers are clean and Gate B confirms freshness, review the diff.
Follow `shell-rules` → **Commit messages** and run `git -C "<worktree-path>" commit -F "<message-file>"`.
Push the branch (above) and open one PR containing only the approved maintenance
repairs, targeting `<base>`.
Recover an already-open PR for the branch by reading its real URL; never fabricate one. A failed PR creation with no recoverable open PR is a stop: run `checkpoint.mjs block` at `pr` and apply the **Goal lifecycle** stop step.

**Gate C** — after the PR exists or is recovered above, follow `base-freshness.md`'s Gate C
mergeability query. A `CONFLICTING` result means the run is **not** complete: integrate the
base, resolve conflicts, rerun the complete verification, push, and re-query.
Bound the repair to two attempts.
If still `CONFLICTING` after two attempts, run `checkpoint.mjs block`, leave the goal as it is
(**Goal lifecycle** stop step), retain the worktree and branch, report the PR URL and the
conflicting state, and ask exactly one blocking question with Codex's available user-input mechanism.
Never report the run as successfully completed on a `CONFLICTING` PR.
An `UNKNOWN` result is re-queried up to three times and, if still unresolved, reported as
mergeability explicitly unverified — never claimed mergeable and never claimed conflicting.

Run the **Goal lifecycle** complete step only after the PR exists and its mergeability is confirmed not
`CONFLICTING`. An `UNKNOWN` mergeability that stays unresolved after the re-queries is not confirmed: run no complete step, leave the goal as it is, and report the PR as open with the mergeability-unverified note; the checkpoint is left at `pr` with status `running` and the goal unchanged, so a later `apply` re-queries mergeability and runs the complete step if it is then not `CONFLICTING`. Finish with deterministic and worker finding counts, incomplete categories,
the approval choice, applied finding IDs, verification results, the PR URL, whether the
base advanced and how it was integrated at each gate, and the final mergeability state.
