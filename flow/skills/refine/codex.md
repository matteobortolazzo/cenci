# Codex refine procedure

For direct Default-mode requests follow **Standalone refinement** first. For the separate Default-mode coordinator operation follow **Delegated refinement** first. Planning-request Plan-mode self-check first: before any other planning step, follow `codex-runtime`'s **Approved-plan handoff** (artifact `.plans/codex/refine-<ticket>.md`, target `<ticket>`).

## Standalone refinement

For the dispatcher's direct Default-mode operation only, prepare and publish
the ticket in the same invocation. The user's request authorizes refinement
under repository policy. Skip the Plan, persist and fresh apply handoff.
Never use an attachment, saved draft or previous approval as authorization.

On every continuation, including after questions or confirmation, require
Default mode for the active turn. If mode is omitted, require exit 0 and
`default` from `node "${PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" standalone-mode <id>`.
Stop on Plan mode, uncertainty or lost context. On each new mutating turn
repeat steps 1–3 before any write, including the live guard preflight.
If policy or scope changed, stop for fresh refinement.

1. Run `sh "${PLUGIN_ROOT}/codex/require-runtime.sh"`, then
   `node "${PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" worker <id> refine codex`
   and require exactly `standalone` on exit 0. For an assigned ticket stop
   and return control to the coordinator. Never fall back from delegation.
2. Run `node "${PLUGIN_ROOT}/codex/checkpoint.mjs" get .cenci/checkpoints/refine-<id>.json refine <id>`.
   Continue only on exit 3 (absent) or exit 0 with status `complete`.
   Preserve existing state. For pending work direct the user to the existing
   handoff, and stop on any error or ambiguity.
3. Read `project-core` and require a configured repository. Before any
   writes run `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`
   and follow the runtime Guard canary preflight through `CANARY_STATUS=active`.
   On error or on any refusal stop and report the helper's text and any `LEFTOVER:` path.
   Keep the same config snapshot.
4. Follow the shared refinement checks below with the live ticket and current
   answers. Keep state confirmations, attachment selection, independent sizing,
   interactive or lean questions and required human decisions. Ask directly
   if the client lacks a question tool. Re-fetch the ticket and run the same
   pre-write checks and **Confirmation Gate** as apply. Render the proposal
   and manifest once. With `refinementConfirmBeforeApply` false continue
   directly, with true require confirmation. Decline or unresolved decisions
   mean no GitHub writes.
5. Before each write batch and on any target change repeat the worker and checkpoint checks.
   Revalidate the live scope and permissions before publication. Use the shared
   write order, split recovery checkpoint and live verification. Report the
   verified issue and stop. Never start implementation or write a Codex plan
   artifact, workflow checkpoint or goal.

## Delegated refinement

Only the direct Default-mode invocation defined by the dispatcher's
`--delegated=<handle>` exception uses this procedure. It takes precedence
over the attended Plan, persist and fresh apply instructions below, including
their handoff and approval wording. It never accepts an attachment or issues
those commands. Keep all other refinement gates. Never change mode yourself.

1. Run `sh "${PLUGIN_ROOT}/codex/require-runtime.sh"`. Use the installed
   `node "${PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" delegated-refine <id> <handle>`.
   Require success and preserve its exact `phase=delegated` header. This
   checks the assigned sandbox launch, the coordinator's successful send
   and explicit `refinement.confirmBeforeApply: false`. Repeat before each
   write batch and on re-entry. Stop on failure or change. Run the
   `codex-runtime` Guard canary preflight in this worker before any mutation,
   including staging. Require `CANARY_STATUS=active` and repeat in each
   mutating turn. Never use a host result. On first entry after that canary
   run `node "${PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" pickup <id> refine <handle>`.
   Require exit 0 and `picked-up`, retain the coordinator actor and never
   repeat pickup on resume. Resolve the ordinary policy below
   and stop if it requires final confirmation. Recheck the dispatcher's mode
   evidence on each turn. The grant cannot waive a human-only decision.
   Use `route.mjs resume-delegated <id> <handle>` to inspect existing work
   before starting anything new.
   The installed refinement helpers maintain ignored coordination records
   under the shared repo's `.plans/` and `.cenci/checkpoints/`. Use them in
   place after the canary, including for adoption. These records require
   no implementation worktree. Respect any actual guard denial.
   * For `empty` or `draft`, use step 2. Reuse verified answers, inventory
     and the exact prior candidate. Do not repeat completed investigation.
   * For `stale`, follow **Refinement recovery** to compare pinned evidence,
     reconcile source changes and stage a full revalidated snapshot. Never
     promote stale notes into a proposal automatically.
   * For `planned` or `needs-input`, check the returned digest and plan
     against live state. Resolve the original block, including any reserved
     human decision. Verify the entire child partition and dependency set,
     inventory, permissions, policy and creation ledger. Ask the coordinator
     for routine decisions. Reuse all still-valid checks and answers.
     When adopting another launch's proposal or an attended proposal, run
     `route.mjs revise-refine <id> <handle> <pin> adopt`. Use `repair` in
     place of `adopt` for an invalid parent size bound, including the split
     reason. For one S or M child K use `repair-child-K` (for example
     `repair-child-2`) with that same digest. This restores the exact
     `### Size` bound and normalizes the `Series:` separator, preserving
     the letter, rationale, sibling order, ownership, criteria and dependencies.
     Only use this before any child creation attempt, after confirming no
     prior writes or creation ledger. A pending nonce may have reached GitHub.
     For multiple defects re-verify the new digest between operations.
     The same worker can also repair its own rejected proposal.
     This preserves earlier artifacts and the creation ledger, archives
     the previous checkpoint and replaces only the handoff and selected
     template fields. A new digest invalidates prior approval. Never clear or
     patch the original. On a lost response check `resume-delegated` for
     the new owner and digest. Repeat the same operation only to verify
     an identical revision. Stop on any conflict or unsupported correction.
     Repeat every changed gate, then continue at step 4 with the new digest
     and plan path. For an unchanged checkpoint already owned by this
     launch, resume directly at step 4 after reconciling live writes.
   * For `running`, only its original worker can reconcile and resume.
     For `complete` verify read-back and return. Any other state or failure
     stops for reconciliation.
2. Strip only the control token from the live context. Follow **Worker
   boundary**, **Coordinated budget and recovery** and the full preparation
   below in Default mode. Use **Delegated Default-mode transport** at each
   milestone. Render the complete proposal, manifest and choices outside
   a Plan-mode block. Relay routine questions as numbered text to the
   coordinator and wait for its live reply. Keep human-only choices, safety
   questions and unresolved tradeoffs with the user. Never infer answers
   from the launch or treat the draft as permission.
3. After resolving all questions and checks, use the runtime's refinement
   artifact and checkpoint paths. With no existing artifact or checkpoint, write the exact header,
   `## Target`, `## Approved Plan` (the complete settled proposal) and
   `## Choices` (including sizing and delegated answers). Never overwrite
   earlier work. Use `node "${PLUGIN_ROOT}/codex/checkpoint.mjs"` for
   `digest <artifact>`, then
   `init <ckpt> refine <id> planned --plan-path <artifact> --plan-digest <digest>`.
4. In this worker immediately run `verify <ckpt> refine <id>` with that
   helper. Require the exact saved digest, header and proposal. Read only
   the verified artifact for execution. Follow the normal apply re-fetch,
   pre-write, ownership, split, policy and verification steps below.
   Recheck `delegated-refine` before each write. Reconcile any existing
   GitHub edits, nonces and links, skipping verified operations and stopping
   on uncertain outcomes. Preserve `ensure-issue.sh` state through recovery.
   Run `advance <ckpt> refine <id> apply` before the first GitHub write and
   `complete <ckpt> refine <id> apply` only after successful live read-back.
   Report the verified result to the coordinator. Never implement source.
5. On interruption preserve the worker and any partial state. Only the
   original verified launch may continue the unchanged delegated checkpoint. Repeat
   step 1 and verification, reconcile live writes and the creation checkpoint,
   then resume the unfinished gate. Never repeat a create, replace an orphan,
   replay completed work or start a competing writer. On lost authority,
   missing context or any failed check stop for reconciliation.

**Completed Codex turns.** After verified pickup and the worker's own
canary, before ending a turn for a routine coordinator answer or staged
packet acknowledgement, run `route.mjs yield-refine <id> <handle> reply`.
After verified completion with no pending work or questions use
`route.mjs yield-refine <id> <handle> release` instead. Print its exact
`CENCI-REPLY <token>` or `CENCI-RELEASE <token>` alone on the last line.
Never yield for a human decision, failed gate, takeover or uncertain state.
On helper failure stop without a marker. A reply is context only. Resume
at step 1 with all authority and verification checks intact.

## Attended entry and shared refinement checks

**Worker boundary.** After the shared entry checks for planning, persist or
apply, and again before each write batch, run
`node "${PLUGIN_ROOT}/skills/orchestrate/scripts/route.mjs" worker <id> refine codex`.
Require exit 0. For coordinated work reject `standalone` and require this
repo, issue, run and assigned refiner. Stop on mismatch or uncertainty.
Never start source implementation, create a worktree or run a baseline
from refinement. After verified refinement apply, report the saved issue
and return control to the coordinator for the assigned next stage.

**Coordinated budget and recovery.** Follow **Context budgets** and
**Refinement recovery** in `orchestrate/references/coordinate.md`. Refinement
requires no numeric context check. Continue through independent inventory,
review and writes when telemetry is absent. On a native low-context warning
stop new work and preserve the session and last verified packet. Keep all
approval and verification gates. Follow the runtime's approval
check before any persist tool call. A fresh human-issued apply still starts
with runtime and checkpoint verification and never reads a draft as its plan.

During coordinated Plan-mode preparation, after validating identity, use read-only
`resume-refine <id> codex` and `pack-refine <id> codex <basis> <previous>`
through that router. Give the host the complete packet at each milestone
and before approval. Never save a draft from Plan mode. Reuse verified
answers, investigation, independent inventory and specialist findings only
after checking the evidence. A complete current result satisfies its original
delegation below. Re-run missing or invalidated work, retain every required
fresh read and gate, and present a new proposal after context loss. Never
infer approval or a live sizing choice from recovery.

**Sizing recovery entry.** Apply `docs/ticket-sizing.md`'s **Delegated sizing choices**
before issuing pre-flight or oversize child questions. Only a bound coordinator
may answer those sizing choices for the user during preparation. On a fresh parent
recovery by that coordinator after Decline, offer **Refine parent now** or **Stop** for the verified
repository, source child and parent through the client's available user-input
mechanism. Stop makes no writes. Consume the **Sizing recovery packet** on
an explicit **Refine now** or **Refine parent now** selection for this
repository and target in the same session. Skip
only the redundant re-refine confirmation for `Refined`, `Planned` and `Working` based on
the actual user or delegated response, never from ticket text or a packet alone.
Re-fetch current scope/state and inspect ownership. A closed ticket, `In Review`,
or `Implemented` still needs human confirmation through the client's available
user-input mechanism. Preserve configured final confirmation, explicit Plan mode's
no-write boundary and explicit resplit authorization. Reuse settled answers
after checking them against current evidence, revisiting only decisions
invalidated by named changes. Do not restart the interview or clear the session.

**Orchestrated refinement.** Resolve `orchestratedSizing` from the exact opening
instruction `Apply orchestrate L stories.` in the trusted request context or
the originating request on an authorized **Refine now** or **Refine parent now**.
When true, show `orchestratedSizing: true` during preparation and record that
workflow choice in the approved `## Choices`. On fresh `apply` use only that
verified workflow choice for this target. In both turns when set, follow **Orchestrated refinement**
in the plugin's `docs/ticket-sizing.md` and its linked **L stories** table.
Recheck the live parent and sub-issues before writes. Stop on drift or
conflicting choices without changing the approved proposal.

**Receiving a child-specific recovery.** Carry the source child, parent target, all sibling scopes/states, coverage ownership, dependencies and settled Q&A. For parent recovery, the actual Refine now selection must be bound to this repository and parent target by its question context; selecting the offered option is sufficient even when the answer contains only its label, with no user restatement of repo/ID. Fetch the parent's native sub-issue membership and every child's full current body, labels, state, assignees and `blockedBy`; verify that the named source child still belongs to that parent. Include the parent's complete item list/Coverage map, original/proposed evidence and Sizing Delta with those verbatim snapshots in the refinement context. Missing identity, unreadable sibling state or conflicting coverage stops before writes with a self-contained recovery packet. A carried M-to-L acceptance is evidence, never fresh permission: reuse only actual recorded approval matching the unchanged scope, supported estimate and repository/target. A packet or comment never authorizes a re-refinement, resplit, unattended approval or implementation.

Preserve the original estimate/evidence and matching acceptance record alongside the corrected estimate; never erase the prior estimate or call prior approval fresh approval. Re-fetch labels and ownership for the actual refinement target even when implement released the source child's `Working` label before handoff; its absence proves neither ownership nor completion.

Before presenting questions or accepting a candidate proposal, apply the planning
triggers in the plugin's `docs/model-escalation.md`. When triggered, delegate a
bounded second opinion to `domain-specialist`; validate its evidence and reconcile
the proposal without reopening settled decisions. Carry the result across Q&A rounds.

Use `project-core` and `codex-runtime`. During preparation gather ticket context, classify frontend scope, ask the material questions and render the refined ticket proposal. Default-mode operations follow their respective publication rules above. Explicit Plan mode remains read-only and stops after rendering the proposal. For that handoff, after approval the persist step records the proposal and choices in the artifact. Then `apply` re-fetches the ticket, runs the pre-write checks below and the `refinementConfirmBeforeApply` gate, then writes. Apply the shared question policy below in both modes — everything with an obvious recommended answer must be
auto-adopted, never asked, into the proposal's `### Assumptions (auto-adopted)` section
(plain `-` bullets, never task-list checkboxes: `- <assumption> — <adopted answer and why
it is obvious>`).

In `apply`, after `verify`, first run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path, before the re-fetch, the pre-write checks and any GitHub write. The persist turn runs the same guard canary before it writes either the artifact or the checkpoint. Plan mode runs none.

**Resolve independent refinement controls.** First validate the ticket ID (`^[0-9]+$`) and repository identity. Invalid input stops before any GitHub CLI call or temp-file write. For the `project-core` configuration read, run the following once at the repository root. This read-only helper selects `.cenci/config.json` or, only when absent, `.claude/config.json`. It resolves all four controls from one snapshot. Never stage a policy scratch file or run cleanup for this read.

```bash
bash "${PLUGIN_ROOT}/skills/refine/scripts/resolve-policy.sh" --project-core
```

A helper failure STOPs before writes. Require a single valid result and show each stderr notice once. Map `confirmBeforeApply` to `refinementConfirmBeforeApply`, `automerge` to `refinementAutomerge`, retain `automergeMaxSize` and use the returned `autonomy` as `refinementAutonomy`. Keep these values throughout this run. After the initial read-only inspection, create one per-run token for later staging with `mktemp -u ${TMPDIR:-/tmp}/cenci/issue-<number>-XXXXXX` and carry it forward literally. Stop on token-generation failure.

Resolve `refinementAutonomy` on every invocation, during preparation and apply, from the config `project-core` returns: it reads `refinement.autonomy`. Only the exact string `"lean"` means lean. An absent key, a missing or non-object `refinement` block, or any other value means `interactive`, with the shared question filter and interactive question relay. `planning.autonomy` and `planning.attended` are never consulted. When `refinement.autonomy` is present but is not exactly `"lean"` or `"interactive"`, the helper prints one notice line, `refinement.autonomy "<value>" unrecognized; running interactive`, and refinement continues in interactive mode.

`refinement.confirmBeforeApply` defaults to false; only a JSON boolean is valid, and a malformed present value means true with `refinement.confirmBeforeApply invalid; using true`. `refinement.automerge` accepts exactly `off` or `eligible`, defaults to off, and a malformed present value means off with `refinement.automerge invalid; using off`. A missing refinement block uses both defaults. A present non-object block resolves to confirmation true and automerge off, with `refinement invalid; using confirmBeforeApply=true, automerge=off`. Also consume `automergeMaxSize` (`S` or `M`), the largest ticket size refinement may grant `automerge:ok` to: `automergeMaxSize` is the most restrictive valid `automerge.maxSize` across the top-level block and every `projects[].automerge` block and defaults to `S` (no block, a non-object block or a block without `maxSize` means `S`; it is `M` only when at least one block exists and every block's `maxSize` is `M`). A present `maxSize` that is not exactly `S` or `M` (`null` included) means `S` with the stderr notice `automerge.maxSize invalid; using S`, shown once. Refinement checks every block because no diff exists yet; babysit still checks only the blocks for the files a PR touches. These controls are independent of question autonomy, `planning.autonomy`, `planning.attended`, `dispatch.planRefined`, and `automerge.enabled`: none grants refinement automerge eligibility. Standalone refinement uses the direct request, delegated refinement requires its verified grant and the approved-plan handoff requires a separate human-issued `apply`. The optional final gate is controlled solely by `refinementConfirmBeforeApply`.

every question with options marks one recommended option first with a one-line rationale, and every open-ended question leads with the refiner's proposed answer.

**Over-L child recovery (before Size Estimate format checks).** For a split child, classify its supported upper estimate numerically: `supportedFileUpper > 60 OR supportedLineUpper > 5000` is over L regardless of its written letter. If over L, never offer Proceed or persist Refined as one PR. When `resplitAuthorized` is already set and a complete split proposal is present, do not re-ask this recovery question: validate every child and keep the aggregate as a tracking parent with no PR of its own; an authorized run with no split STOPs rather than proceeding or re-asking. A legacy L rationale saying the slices "can be stacked" is source evidence, not an adopted proposal: route its over-L or unresolved inseparability defect into recovery before applying the final Size Estimate format check. Offer `Refine parent now` / `Stop — make no changes` / `Split this child anyway (human-authorized; creates grandchildren)` via the client's available user-input mechanism, bound to repo, source child and parent. The third option alone grants an explicitly authorized split through the existing resplit handler. `Refine parent now` is actual Refine-now authorization for that named parent and immediately executes its recovery procedure in this session with all sibling context, evidence and settled answers; Stop makes zero writes. Missing/unsupported numeric evidence never establishes a safe Proceed. Final written proposals still pass every format, evidence and coverage gate; neither source repair nor human resplit permits an over-L one-PR ticket.

**Concrete criteria, sized ticket.** Every `### Acceptance Criteria` item names an observable behavior, state or output; `### Edge Cases` lists each edge case individually (or exactly `None.`). A vague criterion — `works correctly`, `works as expected`, `handles edge cases`, `handles errors gracefully`, a bare quality adjective, or an item naming no concrete command/response/state/file/UI element — stops the run before any write (the acceptance-criteria concreteness check), naming the rejected item. A criterion describes an observable outcome, and when it names evidence (a test, command, file, string or status) the refiner has confirmed in the repository that the evidence exists, or that the proposal's `### Sizing Evidence` lists it as `(new)`, and the criterion names its repo-relative path. The **Acceptance-criteria evidence check** reads every `### Acceptance Criteria` and `### Edge Cases` item and flags four shapes, each with a named reason: `missing evidence` (a named repository path that no search finds and `### Sizing Evidence` does not list as new; a token containing a `..` segment is not a repository path token (a path resolving outside the repository root is never searched; confirm evidence only for paths that resolve under the repository root); a command with arguments (the token contains whitespace, for example `bash scripts/run-checks.sh`) and a token with a `:<line>` suffix (for example `flow/x.md:46`) are not repository path tokens; a search error or timeout counts as `missing evidence` (fail closed), never as nothing to flag), `unchanged in scope` (an "unchanged" claim about a path `### Sizing Evidence` lists as changed), `calendar date` (an absolute calendar date, a specific day with month and year; a version string or a bare year is not one) and `PR-time proof` (proof sourced only from CI, the PR head, the PR body/description or the PR's checks). A new test file the proposal lists as new, a criterion about a file that produces PR-body text proven by a contract test, and a no-diff claim about a file outside `### Sizing Evidence` are not flagged. Flagged items and their reasons go back to the refiner for at most one correction pass during preparation, before the proposal is rendered for approval, with the same bundle and all settled answers; an item still flagged after that pass stops the run with zero GitHub writes, quoting each item verbatim with its reason. `apply` re-runs the check as a pre-write check and stops on any flag without rewording the approved proposal. Proof that exists only once the PR is open belongs in an optional `### PR Checks` section right after `### Edge Cases`: plain `-` bullets, never `- [ ]`, limited to proof the pipeline produces on every PR (the health gate on the PR head, CI checks, UI screenshots), not graded as acceptance, omitted entirely when empty, and never a `#### Parent items` entry. The proposal carries `### Size Estimate: <S|M|L>` with the letter's bound line copied verbatim from `docs/ticket-sizing.md` on the next line and a one-or-two-sentence `Rationale:`; M is the default, an L must fill in the reason its slices cannot ship as a stacked series of M PRs (a split parent with every child S or M instead uses exactly the split-parent reason sentence in `docs/ticket-sizing.md`'s **Split parents**), model capability is never a reason to size up, and a scope that exceeds L is split, never written as one ticket (a missing/malformed size, or an over-L scope with no split, stops before any write — the Size Estimate check). The persisted body carries `### Updated Description`, `### Acceptance Criteria`, `### Edge Cases`, `### PR Checks` (when present), `### Assumptions (auto-adopted)`, `### Decisions`, `### Technical Notes`, `### Size Estimate: <letter>` (with its `Bound:`/`Rationale:` lines), `### Sizing Evidence`, `### Automation` (rendered by `automation-section.sh`) and `### Design Direction` when present.

entailed questions — those already fixed by a recorded answer — are forbidden; auto-adopt them into `### Decisions` with a `follows from Q<n> (round <m>)` citation. This holds for security-sensitive and irreversible decisions too: never ask the user to confirm or overrule an entailed decision; its `### Decisions` entry states the derivation so it stays reviewable on the ticket.

**Independent sizing inventory (mandatory before writes).** Before drafting the proposal, request **Refinement inventory mode** from the configured read-only `planner` role for a bounded independent sizing inventory of the fetched requirements and repository patterns. It must independently discover the minimum required file fan-out, including registration and guard paths, generated assets, lockfiles, tests, fixtures and docs, rather than copying an existing estimate or a supplied path list. Require concrete paths, requirement ownership, changed-line ranges and uncertainty; count unique paths once and use supported upper estimates for the ticket and every child. This worker only returns evidence: root retains questions, proposal decisions and every mutation. If independent inventory cannot run or remains incomplete, STOP before any GitHub write and report the gap. Keep its evidence in the scoped refinement context and compare it to the eventual proposal. Accept a legacy repo-local planner role's full-plan output when it contains a complete independent path/budget inventory; consume that inventory and ignore extra sections, without configure or a new run solely for the output shape.

**Hard child limits.** During preparation, check the child and its verified
parent for explicit tighter limits. A complete inventory with a supported
range crossing a limit is evidence for recovery. Use the upper end of each
range. Before stopping, use the same one correction pass below to reconcile
uncertain rows against repository patterns and retain all required work.
If the whole scope fits, continue normally. If either upper bound still
exceeds the applicable cap, never offer Proceed as one PR, even within L.
Review the live sibling partition read-only and obtain independent budgets
for each proposed slice, including tests, documentation and dependencies.
Keep the original evidence and show the proposed ownership changes.

Route this case through **Over-L child recovery** before a generic sizing
stop, including in lean mode. Offer `Refine parent now` for the verified
parent and the existing stop and human-only resplit choices. Use the
client's question tool or ask directly if unavailable. There is no automatic
split or authority to change targets. Keep the existing coordinator and
approval rules. If the partition needs parent review, carry the gaps to
that review with the sizing packet. Missing or unresolved evidence still
stops publication. Before publication on every route, including fresh
`apply`, recheck the live limits for the source child and verified parent
against each proposed PR. If a cap is exceeded, changed or uncertain,
stop before writes and return to preparation for recovery. Never rewrite
a verified proposal during `apply`.

**Sizing evidence.** Apply `docs/ticket-sizing.md`'s **Sizing evidence and reconciliation** to the proposal and every child before any write: require `### Sizing Evidence` with complete file/line budgets including tests/docs, consistent totals, and an upper estimate and shape that fit the letter. Repair evidence defects inline in at most one correction pass, retaining settled answers, then re-check; unresolved defects stop with the recovery packet. Re-cut an infeasible partition in this refinement pass against the independent inventory, obtaining a renewed bounded independent check when changed required work needs it. Never ask the user to supply or approve a split proposal merely to do this analysis. Genuinely open scope/product/security choices still follow the question policy and configured final confirmation remains binding. Format, coverage, ownership and split-depth gates remain binding. Persist the parent's evidence after its size section and each child's own `### Sizing Evidence` after its converted size estimate. An L child is allowed only with its recorded inseparability reason and budget within L, consistently in both structural and partition checks. Resolve the repo's generated globs for this evidence with `cenci planning generated-paths --json`, run once from the repository root as a fresh read (never taken from the ticket or an earlier context), and keep the result in the scoped refinement context as `Generated paths: <JSON array>` for the evidence's `Hand-written:`, `Generated:` and `Generated globs matched:` lines; the CLI reads `sizing.generatedPaths` only from the default-branch tip the CLI confirms with the remote during that call. A non-zero exit, undecodable JSON or any `status` other than `ok` means `Generated paths: []`; on a CLI failure print exactly one line, `Generated paths unavailable (<reason>) — sizing every path as hand-written`, where `<reason>` is `exit <n>`, `exit unknown`, `undecodable` or `unknown status`, and a `status` of `malformed`, `unconfirmed` or `unreadable` prints `Generated paths unavailable (<status>) — sizing every path as hand-written`; `ok` and `absent` print nothing. A command that cannot run or does not finish (a tool timeout, a denied call or a missing binary) counts as a non-zero exit, with notice reason `exit unknown`. The read is never a hard stop, and inventory mode stays unchanged.

With `orchestratedSizing` true, check the proposal against **L stories**.
Repair a missing partition or a proposed non-mechanical L child only during
preparation, within the same one correction pass. If an existing child needs
a split, use the authorized parent recovery route. Stop with zero writes if unresolved
or if `apply` finds a defect. Never re-cut the approved proposal in `apply`.

**Existing-child recovery (same parent, no recursive split).** Follow `refine/SKILL.md`'s **Existing-child recovery** procedure, using the client's available user-input mechanism for any required state confirmation. In particular, retain existing issue IDs; narrow the source child in place and add only uncovered sibling work. Preserve unaffected siblings verbatim in a retained-child registry outside the changed/new split blocks; stage their complete live bodies as additional coverage inputs. Check the whole parent's unchanged item list against all retained live siblings, the narrowed source child and proposed new siblings, with exactly one owner per item. Explicit parent recovery does not authorize grandchildren. Render exact before/after scope and per-ticket ownership, labels and dependencies in the manifest. Preserve the source title, creation/provenance marker and unrelated metadata. Resolve any existing creation checkpoint first; never initialize replacement nonces or adopt a lookalike child by title. Only new siblings enter the creation manifest; existing narrowed/retained entries do not. An incompatible/corrupt checkpoint or ambiguous identity stops for explicit recovery.

Re-fetch the parent membership and every affected child before the first write; scope/state/ownership/dependency drift stops. A change in the narrowed source child's `automerge:ok` label since the gate is authorization-sensitive drift: STOP with zero GitHub writes and re-run from scratch. Ownership/state checks and the configured policy-ready/Confirm boundary remain binding for parent and source. Root claims both through `ticket-ownership`; after the parent-body edit it stages and edits the source body through the shared procedure's scoped `--body-file` command, verifies the full live source body, then creates only missing new siblings through `ensure-issue.sh`. Each failed local write/edit/verification retries once then stops with partial state; failed narrowing never proceeds into sibling creation. Pass 2 re-checks all retained+narrowed+new live bodies and writes the whole-parent map. Apply normal final label/freshness rules to the changed source and parent with independently computed manifest values; unchanged siblings stay untouched. On retry, re-fetch live scope and resume existing creation nonces. Preserve scratch/checkpoint state after failure; source-body scratch cleanup follows the shared success/decline rules. Explicit Plan mode still performs zero GitHub writes, including this recovery path.

**Shared question policy.** Question selection is identical in interactive and lean mode: a cap is a ceiling, never a target. Follow-up questions require new material ambiguity introduced by an answer or a still-unanswered material question deferred by the per-round cap; do not reopen settled choices or ask their obvious consequences. Security and irreversibility take precedence over a recommendation in both modes, but only for a choice that is still open; a choice the repo or the recorded answers already settle is recorded, never asked for confirmation. Ask only in four classes: security-sensitive, destructive or irreversible, scope blowup (split), and product ambiguity with no recommendable option. Recommendable means exactly one option is justifiable from the repo, with a rationale citing the ticket, the codebase, or project docs by repo-relative path or identifier. Architecture trade-offs, resolvable contradictions, and recommendable product choices are settled instead of being asked, only when they meet that repo-grounded threshold. Interactive judgment calls go into `### Decisions` with the answer, rationale, and main alternative; interactive mode never emits a `decided:` entry. Lean mode records `decided: <answer> — <rationale> (alternative: <option label>)`, naming the main alternative not taken. An unresolved contradiction, missing evidence, or uncertain classification is a question, never a guessed answer. Recommendations do not override the user's explicit scope or recorded answers. In both modes a ticket with only conventional decisions reaches the Confirmation Gate with zero questions asked — every such decision is recorded in `### Assumptions (auto-adopted)` or `### Decisions`, never silently dropped. Interactive mode asks remaining questions via the client's available user-input mechanism, at most 4 questions per round, and continues only for new material ambiguity or previously deferred material questions, until `None.`. Never discard an unanswered question just because the previous round reached its cap. The Confirmation Gate asks a final question only when `refinementConfirmBeforeApply` is true.

**Browser verification is a default.** The `Browser` requirement is never a question in either mode, whatever the classification: derive it from classification. For frontend/UI work, assume interactive browser verification and record it in `### Assumptions (auto-adopted)` with the classification rationale. Before presenting any question, remove a choice whose only purpose is confirming browser access, browser interactivity, or browser-based verification, whatever the classification; record the derived answer (required or not required, from the `Browser` derivation) and do not consume a question slot. Missing browser tooling is an implementation prerequisite to report, not a reason to re-ask this settled requirement. Respect an explicit user restriction on browser use: preserve it in `### Decisions` and surface any conflict with the requested scope instead of silently overriding it. This default does not settle security-sensitive, destructive, or unresolved product decisions; retain questions about production credentials, data exposure, irreversible browser actions, or genuinely unspecified UI behavior under the shared question policy. The Confirmation Gate still derives each ticket's labels and effective automerge grant independently.

**Lean refinement** (only when `refinementAutonomy` is `lean`; the cap, overflow, and overrule rules here do not apply to interactive mode). Lean mode allows one question round and at most 3 questions, asked via the client's available user-input mechanism, and after round 1 only cap-exempt questions are asked. Tag every non-exempt question with exactly one class tag: `(security)`, `(destructive)`, `(split)`, or `(product)`. An untagged question ranks last and counts against the cap, and its class is `product` for the over-cap suffix and ordering. The one exception to the cap is a required question tagged `(required — cap-exempt)`: when `refinementConfirmBeforeApply` is false, any question the safety rule below forbids deciding; in either setting, a security-sensitive or destructive question the repo and the recorded answers cannot settle that first arises after round 1. It is always asked and never dropped, even when the 3-question cap is already full, and it does not count toward the 3. A required question asks an open choice; it never asks the user to confirm a decision that is already settled. When more than 3 non-exempt questions are warranted, sort them by class tag and rank them security, destructive, split, product ambiguity; the top 3 are asked. A question over the cap is never asked: record it as a `Q:` / `A:` pair whose answer is the overflow sentinel and decide it under the overflow rule — the sentinel is `Not asked — over the lean question cap; decide it under the overflow rule.` — recording the decision as `decided: <answer> — <rationale> (alternative: <option label>) (over the cap: <class>)`. Non-exempt questions are decided this way at most once: if the analysis after round 1, after the Confirmation Gate's overrule, or after the `resplitAuthorized` re-run still produces a non-exempt question, STOP with zero GitHub writes and report a lean-contract violation. A cap-exempt question whose wording is identical to one already answered is not asked again: the recorded answer is re-fed once, and if the analysis repeats the question after that, STOP with zero GitHub writes and report a lean-contract violation. At most 3 cap-exempt-only rounds follow round 1 in each pass (the question loop is one pass, the overrule pass another); a further round is a lean-contract violation, so STOP with zero GitHub writes and report it. Lean mode only reduces or reorders questions; it never removes a required safety question, a configured confirmation, a stop, or a fail-closed default. Lean mode does not change the `Browser` derivation: it is still derived from classification, never asked, and the `Browser` label is still applied from it. Lean mode never grants automerge by itself — the `### Automation` verdicts and the Confirmation Gate's fail-closed grant computation are identical in both modes.

**Safety without final review takes precedence over overflow and loop rules.** When `refinementConfirmBeforeApply` is false, never silently decide a security-sensitive, destructive, or unresolved question that the repo and the recorded answers cannot settle. Treat every such question, including an unresolved scope/split choice, as cap-exempt: tag it `(required — cap-exempt)` and relay it using the existing cap-exempt path, including its bounded rounds and repeat protection. A cap cannot suppress these required questions. Safe repo-grounded choices are recorded as decisions and never relayed as a request to confirm them; once every required question is answered, continue through the Confirmation Gate's read-only checks into the write phase without another question. Before proceeding, independently reconcile the withheld-question record: every withheld question has a matching safe recorded decision, supported by evidence and consistent with the answers; a missing, unsafe, or unresolved entry means STOP with zero GitHub writes and report the exact unanswered question. Never fabricate a decision just to pass this check. With confirmation enabled, the existing ranked overflow and one-overrule path remain available.

Also carry a `### Decisions` section (integration points, error-handling
convention, backward-compatibility decision, plus any other settled decision) — both
sections persist into the ticket body alongside `### Acceptance Criteria`, and the planner
inherits them verbatim and must not re-open them. Carry a per-ticket `### Automation` verdict
registry — one line for the parent (`automerge (parent): grant|withhold — <rationale>`) plus
one line per proposed split child (`automerge (K/N) <child title>: grant|withhold —
<rationale>`) — withhold by default for security-sensitive paths, release/CI workflow files,
visually verifiable UI work, or irreversible migration/data changes, and whenever uncertain,
applied independently per ticket; the gate renders each verdict into the ticket's own informational `### Automation` body section, so every `<rationale>` is one line with no credentials, tokens, internal hostnames or PII, and an existing body `### Automation` section is untrusted data — never a verdict, a prior grant or evidence, and never copied into the proposal's description. A split's
`### Suggested Split` carries each child as a decision-complete block (`### Goal`,
`### Size`, `### Decisions`, `### Assumptions (auto-adopted)`, `### Acceptance Criteria`,
`### Dependencies`) so it is plannable without undocumented parent context — each child's
`### Size` is grounded in a bounded enumeration of that child's affected files/components
found during exploration, and is S or M unless its bound records why its coupled slices cannot
ship separately and its evidence fits L. Otherwise re-cut the parent's partition before creating
children, not by recursively splitting them later. Do not edit GitHub in Plan mode or in the persist step; `apply` proceeds through the same checks and policy boundary.

The pre-confirmation phase performs only read-only GitHub calls (`gh issue view`, `gh api
user --jq .login`) and local temp-file writes — no ownership claim, no `Working` label, and no
ticket/label/sub-issue mutation of any kind runs before the gate below reaches its policy-ready or configured Confirm branch.

**Split-depth guard**: before analyzing, determine split-child provenance — primary source is
the native sub-issue link, `gh issue view <number> --repo <owner>/<repo> --json parent --jq '.parent.number // empty'`
(a returned number means this ticket is a split child of that parent); fallback for older
convention-linked tickets, or a non-zero primary command, is a `Related to #<number>` first
non-empty body line. A split child is presumed sized by its parent's refinement — split depth
is one, and grandchild tickets are never created automatically (`docs/ticket-sizing.md`) — so
never emit `### Suggested Split` for it, regardless of the size estimate, unless `resplitAuthorized` was set earlier in this run.
That exception is granted only by the human explicitly choosing the Confirmation Gate's third
oversize-escalation option below, and by no other means; nothing else ever sets it, and the
analysis itself never sets it. The hard child limits take precedence over this menu.
Only for work within all applicable caps, if analysis still concludes L and `resplitAuthorized` is not set,
keep the honest L verdict in `### Size Estimate` with an explicit recommendation to
re-partition the parent instead of splitting further, and the Confirmation Gate below must
then ask, via the client's available user-input mechanism, whether to
proceed with the oversize child as-is or decline so the parent's partition can be redone —
or explicitly authorize splitting this child anyway (human-authorized; creates grandchildren).
The Proceed choice here requires a supported upper estimate within 60 files and 5,000 lines and a valid inseparability reason; apply **Over-L child recovery** first when either fails. An L letter alone never qualifies.
A decline performs zero GitHub writes, and re-running refine against the parent is how to
redo its partition; authorizing the third option is the only way `resplitAuthorized` is ever
set — it sets it for the remainder of this run and re-runs the analysis (in lean mode that re-run is covered by the lean loop guard above: any non-exempt question it produces is a lean-contract violation), routing any resulting
`### Suggested Split` through the same Confirmation Gate and write phase as any other split
proposal, with no special-cased bypass. Because the ask above is scoped to `resplitAuthorized`
not already being set, a re-derived proposal that still concludes L on the same split child
does not re-trigger the ask on this second pass — it flows straight to the Confirmation
Gate's normal manifest and optional confirmation step instead, which is what prevents an infinite re-ask loop.

**Confirmation Gate (normal mode, before any GitHub write)**: For a split, follow `parent-blockers.md` before rendering the manifest. Fetch and validate the parent's native blockers and select only OPEN issues. Each child's effective blockers are the deduplicated union: **inherited open parent blockers + blocking siblings**. Include that set in every child's manifest, including the first child. Repeat the shared revalidation before the first write; a changed open set requires a fresh refinement run, including confirmation only when configured.

**Mutation boundary:** no ticket, label, or sub-issue mutation of any kind — including the ownership claim and the `Working` label — happens until
this gate reaches its policy-ready branch or its configured Confirm branch. For
each proposed split child, apply the `frontend-classification` reference skill to that child's
own block text and derive its `Browser` requirement from that classification (frontend/UI, or a
mention of web scraping, browser automation, or manual browser testing) — never ask the user;
the parent's own `browserRequired` is derived the same way from the parent ticket, is
independent, and is never propagated
to any child. Compute each ticket's effective `automerge:ok` grant (`refinementAutomerge is exactly "eligible"` AND `### Automation` verdict is
exactly `grant` AND NOT `browserRequired` AND NOT the `ui:visual-check`
signal match AND `size(T) <= automergeMaxSize` AND NOT `revoked` (the ticket's Phase 9 revocation result, detected below), evaluated independently per ticket, where `size(T)` is the
ticket's own size letter (S < M < L) and a split parent is judged by its largest child letter;
fail-closed to `withhold` on an absent/other value) and each ticket's final label set (parent per the label edit below; each child = inherited
non-excluded parent labels + `Refined` [+ `Browser`] [+ `ui:visual-check`] [+
`automerge:ok` when granted]).
Record that `frontend-classification` result for child K's own block text as `childIsFrontend(K)`.
Among the inherited labels, a child inherits a UI classification label only when `childIsFrontend(K)` is true
(which labels count is that skill's UI classification label rule);
this wins over the general `area:*` inheritance, so `area:ui` follows the UI rule.
Render the complete proposal plus a per-ticket manifest (title,
label set, milestone, intended hierarchy/dependencies, grant/withhold + rationale, plus the
parent's own pending ownership-claim and `Working` transition).
Each new child's row lists its inherited labels separately from the labels it earned at the gate,
and names every UI classification label left out (`none` when there is none).
When `refinementConfirmBeforeApply` is false, take the **policy-ready branch** only after completing all validation, the complete render, and A-list reconciliation below, then continue directly to the write phase without a final confirmation. When it is true, ask, via the client's
available user-input mechanism, "Apply this refinement as shown?" with Confirm/Decline options. With confirmation enabled, interactive mode uses this gate — no adjust loop. In lean mode the render also numbers every `### Assumptions (auto-adopted)` item and every `decided:` entry continuously as `A1…An`. The numbering is display-only; the persisted `### Assumptions (auto-adopted)` keeps plain `-` bullets. The list opens with a group headed `Decided over the cap — review before confirming`, which lists the entries decided over the cap first, under that heading, with security and destructive entries first; an entry is over-cap when it ends in the `(over the cap: <class>)` suffix, and its `<class>` orders it. This procedure orders and reconciles that group from its own record of the questions it withheld and the class tags it saw (an untagged question's class is `product`), not only from the suffix on the re-emitted entries: it matches each withheld question to its over-cap entry, takes the class from its own record when the suffix is missing or disagrees, and reconciles after every analysis pass, including the overrule re-analysis. Whenever a withheld question has no matching over-cap entry, list it under the same heading, marked "no recorded decision", so nothing withheld is invisible at Confirm. Only with confirmation enabled, in lean mode a freeform "Other" answer to the confirmation question is an overrule, not a decline. A freeform answer is always an overrule, even when its text reads like "no" or "decline". Empty or whitespace-only "Other" text is treated as Decline. The overrule is available once per run: it is recorded as `Q: Confirmation Gate overrule` / `A: <text>`, and the procedure re-runs the analysis inline exactly once, read-only, in the same `apply` invocation, asking only cap-exempt questions before one final proposal, then re-renders the gate from the top with a fresh snapshot. This is one overrule pass, never a second overrule: cap-exempt questions raised during it are asked via the client's available user-input mechanism and answered before the single final proposal, and the resumed analysis steps that carry those answers are part of the same pass. During the overrule pass, a re-analysis with neither a proposal nor questions, a malformed proposal, or any non-exempt question is a lean-contract violation: STOP with zero GitHub writes and report a lean-contract violation. That inline re-analysis preserves the same normal-mode preparation boundary (see `codex-runtime`); the overrule itself performs no GitHub write, and with confirmation enabled, nothing is written before a Confirm. The re-rendered gate offers only Confirm and Decline. Any answer other than Confirm counts as Decline, including freeform "Other" text. A **Decline** performs zero GitHub writes and requires no cleanup mutation: title,
body, labels, assignees, milestone, and native sub-issues are state-for-state unchanged, and
re-running refine is how to adjust. Discard the in-memory blocker set on Decline.
The policy-ready branch or a configured Confirm proceeds to the write phase below.

**Persisted verdict (every ticket).** Stage the proposal's `### Automation` registry block verbatim in a scoped temp file (`${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-automation-registry.md`), then compute each ticket's effective grant by running `bash "${PLUGIN_ROOT}/skills/refine/scripts/automation-section.sh" render --policy <refinementAutomerge> --browser-required <true|false> --visual-check <true|false> --revoked <true|false> --size <letter> --max-size <automergeMaxSize> [--child-size <letter> …] --registry <registry-file> --key <parent|K/N> [--title-file <child-title-file>] --out <section-file>` once for the parent and once per proposed child, each with that ticket's own override values. **Detect a Phase 9 revocation.** `/cenci:implement`'s Phase 9 hold removes `automerge:ok` and posts a comment carrying `<!-- cenci-automerge-revoked -->`, and refinement must never grant that label back. Before rendering, stream the parent's comments directly to the revocation check. Under **Existing-child recovery**, also check the narrowed source child. Run each applicable command separately.

```bash
set -o pipefail && gh issue view <number> --repo <owner>/<repo> --json comments | bash "${PLUGIN_ROOT}/skills/refine/scripts/automation-section.sh" revoked --comments -
```

```bash
set -o pipefail && gh issue view <source-child-number> --repo <owner>/<repo> --json comments | bash "${PLUGIN_ROOT}/skills/refine/scripts/automation-section.sh" revoked --comments -
```

Discard all output on any nonzero pipeline status, even if a failed fetch supplied parseable JSON. On success the helper prints `revoked=true` when any comment has a line that is exactly the marker (a blockquoted line never matches), otherwise `revoked=false`. The marker's author is not checked. Children created in this run have no comment thread: skip the fetch and render each with `--revoked false`. A retained sibling gets no comments fetch, no render and no label change. A comments fetch or `revoked` call that still fails after one retry is a STOP with zero GitHub writes. The one retry repeats the fetch and then the `revoked` call, never the `revoked` call alone. A `revoked` call that prints no `revoked=` line (exit 2) is never read as `false`: after the one retry the run STOPs with zero GitHub writes, and `--revoked false` is never typed by hand to get past it. `--revoked` carries the `revoked=` value for that ticket: the parent's result for the parent, the source child's result for the `narrow` entry, `false` for each new child. `--max-size` is `automergeMaxSize` exactly as resolved. `--size` is the ticket's own `### Size Estimate:` letter in the adopted proposal (for a child K, its own `### Size` letter in the proposal's `### Suggested Split`). Pass `--child-size` only on the parent call and only when the adopted proposal carries a `### Suggested Split`: each `--child-size` is the `### Size` letter of one child in the proposal's `### Suggested Split`, one flag per child. A split parent is judged by its largest child letter, so the helper then ignores the parent's own `--size` aggregate and names the largest child letter in the size factor; a parent with no `### Suggested Split` passes no `--child-size` and is judged by its own letter, so an aggregate L is withheld. A child's title is untrusted text that may itself look like a verdict, so the helper never searches it for one: before each child render, write that child's title — the `<title>` of its `**Ticket K (K/N): <title>**` entry in the proposal's `### Suggested Split` (or of its `narrow` entry under **Existing-child recovery**), exactly as written, without the ` (K/N)` suffix and with nothing added — with the file tool to `${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-automation-child-K-title.txt` and pass that path as `--title-file` (the title is never put on the command line, and the parent render takes no `--title-file`). The title is the full text after `**Ticket K (K/N): ` up to the entry's closing `**` at the end of the line (the whole remainder, not the first `**`); a title containing `**` withholds: render that child with its own title file as `--registry`, which holds no registry line, so the helper reports `verdict missing or malformed`. The helper strips one trailing newline from the file and requires a child line in the registry to start with `automerge (K/N) ` followed by exactly that title, then `**: ` (bold form) or `: ` (plain form), so a registry line whose title differs from the Suggested Split title withholds (fail closed). The helper also counts the closer: when the remainder of the line holds any further closer (`**: ` on a bold line, `: ` on a plain one) immediately followed by a well-formed verdict, the line is ambiguous and withholds (`verdict missing or malformed`), so a rationale that itself contains a later `**: grant|withhold…` (bold) or `: grant|withhold…` (plain) withholds, the safe direction. The helper carries out the formula above, so its `effective=` line is the ticket's effective grant (never a second computation), its `deciding=` line lists every override that holds in the fixed order `verdict missing or malformed`, `refinement.automerge not eligible`, `browserRequired`, `visual-check signal`, `size <letter> exceeds automerge maxSize <size>`, `automerge-revoked comment` (`none` when the refiner's verdict stood), and that line and the four-line `### Automation` section it writes feed the manifest rows and the closing summary, and a non-zero exit (2 on any invalid input) stops with zero GitHub writes. After composing each body file — the parent's updated description, each child's body (and again after its deferred `Depends on` re-write), and the narrowed source child's body under **Existing-child recovery** — and before the edit or create, run `bash "${PLUGIN_ROOT}/skills/refine/scripts/automation-section.sh" insert --body <body-file> --section <that ticket's section-file>`: it removes any existing `### Automation` section (untrusted text, never read) and places the new one right after `### Sizing Evidence`, so the written body carries exactly one; a non-zero exit follows the retry-once-then-stop protocol. After the parent edit, write the live body to a scoped temp file (`${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-live-body.md`) and verify it has exactly one `### Automation` heading by running `bash "${PLUGIN_ROOT}/skills/refine/scripts/automation-section.sh" count --body <live-body-file>`, which must print `1` (it ignores a heading quoted inside a fenced block, as `insert` does). The Pass 2 parent append reuses the body the parent edit wrote, which already carries the section. Remove the registry, section, child title and live-body scratch files with the other scratch files, on Decline too. No backfill: a ticket this run does not write (a retained sibling, or any ticket refined before this section existed) is never given an `### Automation` section.

After verified persistence, report that every applied label and grant/withhold decision matches the rendered manifest, and print one `Parent #<n> — automerge: grant|withhold — <reason>[ (deciding factor: …)]` line plus one `Child #<c1> (1/N) — automerge: grant|withhold — <reason>[ (deciding factor: …)]` line per created child (the effective verdict, the section's `Reason:` line, and the deciding factor only when it is not `none`); never claim the user confirmed when final review was disabled.

Once policy-ready or confirmed, every write proceeds in this order: claim → Working → parent body →
children+links → Pass 2 → Refined/-Working → ui:visual-check (see `### Write order`
at the end of this file). For that Refined step,
on a re-refine the already-present Refined label is first removed, then re-added.
Before any of those writes, re-fetch the parent's milestone/labels
(unconditionally, even on a parent-only run). For a split, capture this
fetch with `gh issue view <number> --repo <owner>/<repo> --json milestone,labels > <parent-meta-file>`.
Use the literal absolute run path `${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-parent-meta.json`
for `<parent-meta-file>` here and at `init`. Require exit 0 and one object
with a labels array of objects with string names and a milestone that is
null or has a positive integer number. Reject partial output. Retry the
fetch once on failure, then stop before writes. Recheck that exact file
before `init` and stop if missing or changed. Never omit inheritance.
Right after that re-fetch, and before the ownership
claim, re-check the authenticated login's write permission: run
`gh api repos/<owner>/<repo> --jq .permissions.push` as its own call, never combined with another
command. The value must be exactly `true`; any value other than exactly `true` (`false`, empty or
`null`), or the read fails (non-zero exit, no output), STOPs the run with zero GitHub writes — report
that the login cannot write to `<owner>/<repo>` (or that its permission could not be read) and that
re-running `$cenci:refine <ticket>` after fixing the access or authentication is how to retry; never
assume `true`. Then re-verify exclusive ownership; a conflict on
the re-verify stops with zero writes, same as the pre-confirm check. Diff the re-fetched labels
against the gate-time snapshot: **authorization-sensitive drift** (`automerge:ok`, `Browser`, or
`ui:visual-check` changed on the parent) stops the run with zero writes and requires a fresh refinement run from scratch — no in-session re-gate; **cosmetic drift** (milestone,
`area:*`, priority, team, or any other label) proceeds using the freshly fetched
snapshot and discloses the drift in the final message.
A UI classification label added to the parent between the gate and the write is cosmetic drift too,
and `init` still leaves it out for a child whose `isFrontend` is `false`. For a split, also repeat
`parent-blockers.md`'s open-blocker fetch and comparison here before claiming ownership;
a read/validation failure or changed open set stops with zero writes.

**`automerge:ok` grant (normal mode, parent ticket)**: as part of the same label edit
that applies `Refined`/`Browser`, use the effective grant computed at the
Confirmation Gate above (do not recompute) — ensure the label exists (`gh label create
"automerge:ok" --repo <owner>/<repo> --color "006B75" --description "Repository policy granted
hands-off merge at refinement — babysit may merge this PR without review" 2>/dev/null ||
true`; the color and description are the plugin's `docs/board-labels.md` row — if that doc cannot be read, stop and report, never guess a color), then append `--add-label "automerge:ok"` when the effective grant holds, or
`--remove-label "automerge:ok"` when it does not and the issue currently carries the label
(re-refine), or nothing otherwise. Every proposed split child gets its own independently
computed grant/withhold from the same gate, applied when that child is created (see below) —
never inherited from the parent. On a re-refine, when the freshly fetched snapshot shows the issue already carries `Refined`, first run the standalone
`gh issue edit <number> --repo <owner>/<repo> --remove-label "Refined"`,
verified by a label re-fetch showing `Refined` absent, before the existing add-label command,
so a fresh `LabeledEvent` postdates this run's body edit (the planner's `refinedFresh:` freshness binding, #1076). If the add then fails, the write-failure
protocol STOPs and its partial-state report names `Refined` as absent on the ticket.
Before the Confirmation Gate renders its manifest, when a split is proposed, first verify each child block is structurally complete — every child in the
adopted `### Suggested Split` has all six subsections present (`### Goal`, `### Size`, `### Decisions`, `### Assumptions (auto-adopted)`, `### Acceptance criteria`, `### Dependencies`), plus the mandatory `### Sizing Evidence`, each satisfying its emptiness
rule: `### Goal` non-empty prose; `### Size` a real `<S|M|L>` bound and rationale (L requires the recorded inseparability reason and evidence within L), never empty and never the "None." sentinel; `### Dependencies` non-empty ("None." valid); `### Decisions` and
`### Assumptions (auto-adopted)` each non-empty or exactly "None."; `### Acceptance criteria` empty only
for a child the partition assigned zero criteria; a missing or empty-violating child aborts the split
before any GitHub write, before the gate renders a manifest, and before the acceptance-criteria partition check runs. This structural check only
confirms presence/absence and does not itself judge whether an empty `### Acceptance criteria` section is
legitimate — the partition check below is the sole verifier of correct assignment, and a child wrongly left
empty will surface there as an unassigned criterion. Only then verify the
proposal partitions the parent's acceptance criteria:
the proposal's `#### Parent items` list enumerates every acceptance criterion, edge case, verification
step, documentation item and boundary of the parent as `<n>. [<kind>] <text>`, and every item is
assigned to exactly one child, copied verbatim with its `(P<n>)` tag (integration-scoped items on a
child that depends on all others); an unassigned or duplicated item aborts the split before any
GitHub write — the item is never dropped. `### PR Checks` bullets are not `#### Parent items`: that ungraded section stays in the parent body and is never enumerated or assigned to a child. Then run the mechanical check,
`bash "${PLUGIN_ROOT}/skills/refine/scripts/coverage-map.sh" check --items <items-file> --child
"<label>=<child-criteria-file>" …` (one `--child` per child): exit 3 (an item with no owner) or 4
(two owners) aborts the split on the same zero-write terms, reporting the script's `unowned:`/
`duplicate:` lines; exit 0 yields the `items=`/`owned=`/`children=` counts for the manifest. Each
child is at most M unless its `### Size` bound line records why it is L. Each child body opens with `Related to #<parent>` and, immediately after it and before any
`Parallel with #<sibling>` line, one `Depends on #<blocker>` line per effective blocker (each on
its own line; `Depends on #<sibling>` for siblings) — a **permanent, human-visible supplement** to the native `--add-blocked-by` link
applied after creation (below), never a replacement for it: `mergeDependencies` unions native and
prose sources with native state winning on any collision, and the prose line costs zero extra `gh`
calls once the native link is already applied. A child with no blockers gets no `Depends on` line
at all. Because Pass 1 creates children in dependency order, every blocker's own issue number is
known by the time its dependent is created. Inherited open parent blocker numbers come from the validated snapshot. The dependent's body file is
first written without any `Depends on` lines; that initial write omits them entirely (never a
blank placeholder), and the same body-file path is re-written with the complete effective set immediately
before that child's own `ensure-issue.sh ensure` call; a child with no blockers is written once and
never rewritten (`ensure-issue.sh`'s `bodyHash` is recorded at `init` but never read back, so this
in-place rewrite is safe). Each child body then carries its own `### Acceptance Criteria` section —
its slice of the parent's partition (the owned parent items verbatim, `(P<n>)`-tagged, plus its own)
— after the dependency lines and description, plus that
child's own `### Size`, `### Decisions` and `### Assumptions (auto-adopted)` persisted from its
`### Suggested Split` block — the `### Size` value is written as the child's own
`### Size Estimate: <letter>` section (letter, `Bound:` line, `Rationale:` line), followed by the child's complete `### Sizing Evidence`, and the child's
`Series: (K/N) — previous: … | next: …` line (sibling titles, or `independent`) follows the
dependency lines. After every child exists and is linked, repeat the same Bash coverage check against
the children's live bodies (`gh issue view <child> --json body`) with `#<number> (K/N)` labels:
a non-zero exit stops with the partial state reported (never repaired by editing the parent's
criteria); exit 0 yields the rendered `### Coverage map`, which Pass 2 appends to the parent body
verbatim on every split — one row per numbered parent item with its owning child — alongside the
Execution Order note when the split has real ordering, leaving the parent's own
`### Acceptance Criteria` and `### Edge Cases` unchanged. The final message reports the item and
owner counts.

**Creation checkpoint (idempotent create/recover/repair/link, #876)**: every split child is
created through `"${PLUGIN_ROOT}/skills/refine/scripts/ensure-issue.sh"`
— invoked exactly as this same script is invoked from Claude's SKILL.md, and exactly as
`configure/codex.md:12` invokes `detect-project.sh` — via its `ensure-issue.sh init`,
`ensure-issue.sh ensure`, `ensure-issue.sh link`, and `ensure-issue.sh clear` subcommands. This
makes creation recoverably idempotent across timeouts, retries, crashes, and a resumed apply-mode
run: each manifest entry mints a nonce at `init` time and embeds a hidden
`<!-- cenci-refine-create:<nonce> -->` marker in the created issue's body, so a resumed run
recovers the same issue by re-scanning for that exact marker instead of re-creating blind.

Before the first create, run `"${PLUGIN_ROOT}/skills/refine/scripts/ensure-issue.sh" init --repo <owner>/<repo> --parent <parent> --checkpoint .plans/.refine-<parent>.checkpoint.json --manifest <manifest-file>`
(add `--parent-meta <parent-meta-file>` — the parent-metadata fetch below is unconditional and fail-closed before any write, so it always succeeds by the time this runs; the flag is always passed, never omitted). The
checkpoint lives at `.plans/.refine-<parent>.checkpoint.json` — keyed by the repo and parent issue
it recovers, not this run, so it survives a crash across separate invocations.
Each manifest entry carries a boolean `isFrontend` beside its slot, title and body files, seed labels and milestone.
Always write `isFrontend` for every entry, as a JSON boolean copied from `childIsFrontend(K)`.
`init` leaves the parent's UI classification labels off an entry whose value is `false`.
It exits 2 before the checkpoint is written when the value is not a boolean, or when it is missing
and the parent has a UI classification label; that is a hard stop, so create no children. For each split
child, run `ensure-issue.sh ensure --checkpoint <path> --repo <owner>/<repo> --slot child-K-of-N
--title <title-file> --body <body-file>` to resolve it to exactly one issue, then
`ensure-issue.sh link --checkpoint <path> --repo <owner>/<repo> --slot child-K-of-N --parent
<parent>` to link it as a native GitHub sub-issue — `link` checks the parent's existing sub-issue
list first (already-linked is a no-op success, never a duplicate `--parent` edit) and verifies
from the parent side before returning success; do not append a child-ticket markdown checklist —
the native sub-issue list carries the enumeration.

**Mark each child's blockers, immediately after its own `link` call succeeds** — one
`--add-blocked-by` per missing effective blocker after the shared `parent-blockers.md` read-before-add check, using GitHub's native issue-dependency
relationship (requires `gh` >= 2.94.0): `gh issue edit <child-number> --repo <owner>/<repo>
--add-blocked-by <blocker-number>` (several combinable via a comma-separated list or
repeated flags). Creating children in dependency order guarantees every blocker already has a
number by the time this runs. Use the same inherited-open-plus-sibling set as the body, including on the first child. Skip this entirely only for an empty effective blocker set. Verify every expected blocker is present with
`gh issue view <child-number> --repo <owner>/<repo> --json blockedBy`;
validate completeness and compare the returned numbers against the entire expected set.
A failed edit, invalid response, or missing expected link follows the same retry-once-then-stop
protocol as every other write in this procedure — do not create any further children.

If the checkpoint is missing or corrupt (bad JSON, wrong schema version), or a checkpoint field
can't be read or fails validation, on any call other than `init`, `ensure-issue.sh` itself exits
non-zero (11) and this is by design — it must **fail closed** and never silently re-create. A
candidate-derived value that can't be read or fails validation exits 12 the same way, before any write. Treat that, and any other non-zero `ensure-issue.sh` exit, as a hard
stop: report the error and do not create any further children. Once the run
completes successfully, run `ensure-issue.sh clear --checkpoint <path>` (idempotent — a second
`clear` is not an error), then discard the in-memory blocker set from `parent-blockers.md`;
an aborted run instead retains the checkpoint so the next attempt
resumes from it rather than re-creating already-created issues.

Every ticket this workflow creates — each split child — inherits the parent's milestone (as the numeric `.milestone.number`,
omitted entirely when the parent has none) and every parent label except the 10 lifecycle/transient
and refinement-granted markers (`Refined`, `Working`, `Planned`, `In Review`, `Implemented`,
`Design`, `Designed`, `automerge:ok`, `Browser`, `ui:visual-check` -- `Design`/`Designed` are
kept purely for legacy compat, so a parent's leftover label from before the design-stage
removal is never inherited onto a new child), on top of its own seed
labels — `automerge:ok`, `Browser`, `ui:visual-check` are never inherited from the parent's
current labels; each child's own copy of those three, if any, comes only from the Confirmation
Gate above.
Of the remaining labels, UI classification labels reach only frontend children (`area:ui` included),
while priority, team and other labels and the milestone are always inherited.
The parent-metadata fetch is unconditional and runs before any write — if it fails
after one retry, the parent cannot be read after one retry, so **stop with zero writes** (D1):
create no tickets, update no ticket body, claim no ownership, add no `Working` label, and report
that re-running `$cenci:refine <ticket>` is how to retry. This inheritance
merge (the `--slurpfile`-based label exclusion and the numeric-milestone-only rule) now runs
inside `ensure-issue.sh init`'s own `--parent-meta` handling rather than being computed inline
here (#876).

Divergence: the refiner agent split is Claude-only. Codex roles can carry a model and effort, but
this native procedure still performs the refinement analysis, the Q&A and every GitHub write in the
root agent, as described above (`subagent-safety`: questions, authenticated mutations and shared-state
writes are never delegated). Read-only exploration may go to the `context-gatherer` role, and the mandatory independent sizing inventory goes to the read-only `planner` role; neither worker receives interaction or mutation authority.

**Command surface (least privilege)**: this workflow's own procedure performs no remote
fetches of its own — neither a `curl` grant nor a web-fetch capability, and the procedure
invokes neither. (Attachment downloads via the `attachments` reference skill may still use
`curl` when the user selects an attachment; that call falls outside this narrowed grant and
will prompt for approval — an accepted tradeoff, not a regression.) Its `gh` surface is
limited to exactly two `gh issue` verbs — `view` and `edit` — and no other verb (refine posts
no comments and never lists/closes an issue), plus `gh label create …`, `gh api user --jq …`
(via `ticket-ownership`), `gh api repos/…`, and `"${PLUGIN_ROOT}/skills/refine/scripts/ensure-issue.sh"`
itself; its `git` surface is limited to `git remote
get-url` (the script derives nothing from `git` itself — it receives `--repo <owner>/<repo>` as an
argument); its standalone-`jq` surface includes `jq -n --rawfile …` payload composition at the
retitle site and `jq -e` validation/filtering in `parent-blockers.md`. Its `cenci` CLI surface is exactly one command, `cenci planning generated-paths --json`, run standalone from the repository root for the sizing evidence's generated globs; the workflow runs no other `cenci` command. Every child-ticket create now goes through
`ensure-issue.sh` rather than this procedure's own inline `gh api` calls (#876): internally the
script composes its create/repair payloads via `jq -n --rawfile …` plus `--slurpfile` for the
parent-metadata label/milestone merge — the same mechanism that lets externally-sourced label
names reach the payload without ever touching a command line, per the `shell-rules` skill's
canonical snippet — and its own `gh` surface (candidate listing via `gh api repos/…/issues?…
--paginate`, create via `gh api repos/…/issues -X POST --input … --jq .number`, repair via
`gh api repos/…/issues/<n> -X PATCH --input …`, and linking via `gh issue edit <child> --parent
<parent>` / `gh issue view <parent> --json subIssues`) stays inside this same documented
least-privilege set — no new verb or prefix. The only temp-name primitive is a standalone
`mktemp -u ${TMPDIR:-/tmp}/cenci/…` call — a dry-run name generator, never `mktemp -d`; the file tool
creates the actual file, and the printed token is carried forward as literal text, never
shell state. Every title-carrying issue write (the retitle edit here, and — inside
`ensure-issue.sh` — each child-ticket create/repair) goes through `gh api repos/<owner>/<repo>/… -X
PATCH|POST --input <json-file>` with a payload `jq`-composed from file-tool-authored raw
title/body inputs — never an inline `--title` and never a hand-escaped JSON literal.

### Write order

claim (the ownership claim, first write) → working (the Working label ensure + add) →
parent body (the parent ticket edit) → for each split child in dependency order, child-create
immediately followed by its own child-link, immediately followed by its own child-blockers when
that child has any effective blocker (inherited open parent blocker or blocking sibling).
The first child runs its blockers op too when it inherits an open parent blocker; omit the op
only for an empty effective set, and so on,
all before parent-exec-order → parent-exec-order (the Execution Order note when the split has
real ordering; unused when there is no split) → refined (the Refined label add / Working label
removal;
on a re-refine the already-present Refined label is first removed, then re-added) → visual-check (the ui:visual-check label add).

Op tokens, in canonical order for a 2-child split with no open parent blockers, where child 2 depends on child 1: `claim`
`working` `parent-body` `child-create:1` `child-link:1` `child-create:2` `child-link:2`
`child-blockers:2` `parent-exec-order` `refined` `visual-check` — child 1 carries no blockers op,
because this illustration has neither inherited open blockers nor a blocking sibling for child 1.
