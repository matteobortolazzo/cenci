# Direct implementation

This is the standalone Default-mode ticket path. Use the same Phase 1 and
authorization as Claude. The shared sections named below are normative.
Skip Claude's dispatcher, tool grants and model switches. Use the installed
`native-tools.md` and `native-roles.md` adapters throughout. The root owns
all authenticated writes and questions. Use native input for attended
questions, asking directly if unavailable. Never ask an unattended pane.

## Before any mutation

1. Parse the live request using SKILL.md Mode Detection, including numeric
   plan paths, draft restrictions, answer tokens and orchestrated sizing.
   Require a positive decimal ticket, safe slug and one unambiguous operation.
   Reject coordinator/delegation flags, misplaced or repeated controls and
   any plan-only token here. Never use an attachment as the plan.
2. Run `sh "${PLUGIN_ROOT}/codex/require-runtime.sh"`. Apply **Worker assignment**
   from codex.md and require exactly `standalone`. Read project-core and
   require a configured repository. Verify gh authentication and repository
   identity as in SKILL.md. Read subagent-safety and shell-rules.
3. From the physical main checkout run
   `node "${PLUGIN_ROOT}/codex/direct-implement.mjs" policy` once for
   Phase 1 **Resolve Planning Autonomy** A–C. Require success and one object.
   Use its `resolvedAutonomy` in triage, planning, the planner brief, questions,
   split handling and continuation. Print its warning and Step C's override
   notice when applicable. Use its separate `unattended` for unattended gates
   through publication. A host-config zero permits lean planning with an
   attended launch. Keep stop questions on the ticket for lean Codex.
   Refinement confirmation settings never authorize implementation.
4. Use `node "${PLUGIN_ROOT}/codex/checkpoint.mjs" get <ckpt> implement <id>`
   with `<ckpt>` = `.cenci/checkpoints/implement-<id>.json`. Exit 3 means
   absent. An existing v2 checkpoint belongs to the explicit Plan route.
   Require successful `verify` and the same target, path, digest and scope.
   Never replan over it or continue direct execution. Resume via the
   human-issued apply procedure only. Dispatch cannot issue apply.
   Stop on terminal, legacy, malformed or conflicting state, reporting
   any recorded PR and the runtime recovery guidance. Never clear it here.
5. On each mutating turn, including after questions, require Default again
   (use the dispatcher's implement-mode check when omitted), repeat runtime,
   worker and checkpoint checks and verify unchanged scope and policy.
   Run `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan` and the full
   codex-runtime **Guard canary preflight** before any writes, including
   prepare, ownership, local files or recovery. Use `plan --fresh` after
   compaction or resume. Require CANARY_STATUS=active. On refusal report
   the diagnostic and any LEFTOVER verbatim and stop. Repeat assignment
   before write batches, at worktree, baseline and publication boundaries.

## Discovery and planning

Run SKILL.md **Plan Verification** and **Resume Routing**, including the
already-published and unknown-stage stops before prepare or claim, stopped
issue handling, stale premises and all draft verification and restoration.
For an explicit path require an exact match to the sole returned artifact
inside the physical main checkout. Never turn a missing file into fresh work.
Run every direct-implement.mjs command from the verified physical main
checkout, including after switching worktrees. Use the validated
repo-relative `.plans/<id>-<slug>.md` as `<path>` only after verifying
its exact absolute match. Check the saved plan with
`node "${PLUGIN_ROOT}/codex/direct-implement.mjs" inspect <id> <path>`
before and after reading, retaining that SHA-256. Apply Existing Plan and
revalidate Size Acceptance and Orchestrated planning before proceeding.
Use only read-only checks here. Defer prepare until after dependency
checks. On both fresh and saved routes run `cenci pipeline prepare <id>`
once after dependencies clear and before ownership. Defer Existing Plan's
plan transition until after Ticket Ownership.
Require successful inspect before any pickup, replacement or approval.
A CENCI-HANDOFF marker requires the explicit checkpoint path, even if a
previous persist was interrupted. Never recreate the header.

Unattended dispatch narrows those rules as follows.

- A plan path without an answer token is execution only. Use
  `cenci pipeline plan-check <id> --require-authorized` for discovery.
  Require resume or stale, empty errors and warnings, one matching path
  and `plan.authorizedSha256` equal to the retained digest. Never replace
  or reauthorize. Check stale premises even when authorized.
- For a numeric launch, numeric replan or draft with an answer pointer,
  require lean and apply Phase 1 **Plan-only preflight** request/decision
  pairs and restrictions, including `--dispatch-replan`, exact draft,
  permission, stale replacement and restoration checks. Use plan-only
  readiness. Never reset state. These checks do not set planOnly.
  Reject other unattended forms. Never edit attendance or origin.

Continue SKILL.md **Context Gathering** through **Ticket Ownership** in
order. Enforce blocked dependencies on every pickup, including the saved
plan probe. Keep attachment selection, readiness, UI classification,
draft reservation or normal check, exclusive ownership, Working and all
unattended gate stops. Preserve raw provenance, omitComments on resume,
and the anchor, permission and single-answer limits. On a claimed draft
failure run the specified restore or reconciler path.

For new work run **Trivial-Ticket Triage** with all exclusions, then
`phases/phase-1-plan.md` with planOnly false. Apply the shared documentation,
sensitive exemptions, generated paths, planner, specialist, question,
sizing, eligibility, decision write-back and label ordering rules, including
all error and recovery branches. Use native apply_patch with verified
absolute paths for permitted plan writes unless a shared atomic helper is
required. Preserve full front matter including ticketId, slug, RFC3339
createdAt and planCommitSha. Keep all required sections and restrictions.
Take the digest of the final bytes before authorization and keep it through
execution. Never edit them to improve a verdict.

- For trivial tickets include Phase 1 step 3's file lists, Delegation
  Preflight and sequential assessment before writing the plan. Preserve
  these through the native in-memory assembly and digest check.
- Trivial and eligible lean continuations proceed in this turn only where
  Phase 1 sets hasPlanFile. The binding CLI verdict controls. A held,
  inconclusive, missing or discrepant verdict never starts execution.
- Interactive review, held outcomes, answered-draft handoffs and escalation
  end exactly where Phase 1 stops. Keep the saved plan or draft and report
  the actual outcome. For attended pickup use `$cenci:implement <id>` with
  the draft restriction if applicable. Never manufacture a Plan approval.
- A saved, validated plan skips fresh triage and planning. Only an attended
  human's explicit saved-plan launch (including numeric pickup) can release
  a hold here under Phase 2's Gate Check. A dispatched launch, a planner
  decision and a reply cannot.

## Execution

Require Phase 2 Gate Check cases and file checks, recheck digest, worker,
publication limit and ownership. On attended human pickup only, run the
shared `cenci pipeline plan <id> --approve`. For all routes now run
`node "${PLUGIN_ROOT}/codex/direct-implement.mjs" pin <id> <path> <sha256>`
using the retained repo-relative plan path and digest. This checks
`plan-check --require-authorized` and the actual file again. Require success,
valid premises and no unexpected change of stage, PR or worktree. For
unattended pickups and unattended same-turn continuations verify the
unchanged unattended pin, then run `cenci pipeline plan <id> --approve`
for the CLI's live policy recheck. Stop on any refusal. For attended
same-turn lean or trivial continuation use
`cenci pipeline plan <id> --use-authorization <sha256>`. On every route run
`cenci pipeline artifact <id> --plan <path>`. Render every transition and
stop on failure as in **Pipeline lifecycle**. Never fall back to approval.

Run `cenci pipeline execute <id> --use-authorization <sha256>` using
the same digest even on resume. Never retry unpinned.

Join codex.md at **Then create the worktree**, with the saved-plan route,
timing and resume brief. Its execution and apply steps include this route.
The shared pipeline owns recovery, as in Claude. Throughout direct execution
skip the duplicate execute call, all checkpoint/Goal calls and the apply
command suggestions. Keep all other gates, stops, artifacts and reporting.
Do not create a Codex checkpoint, handoff header or goal. On interruption
retain plan, branch, dirty files and stage. Re-enter with the numeric
ticket attended or the exact saved-plan path unattended. Keep original
restrictions, reverify authorization and resume from the
recorded stage. Re-run any review lacking evidence, and report a recorded
PR without creating another. Repeat the same direct-implement.mjs pin
from the physical main checkout before implementation delegation and
immediately before PR creation, including retries. This requires a known
stage from waiting_for_plan_approval onward and no recorded PR. On failure,
stop and use read-only plan-check for the Resume Routing diagnostic. Never
reset or approve to repair a failed pin. Keep the existing PR lookup and
recovery checks even on success. Keep bootstrap, baseline, test-first, lane, visual, acceptance,
review, documentation, release, PR holds, draft, recovery, babysit and
label gates.
