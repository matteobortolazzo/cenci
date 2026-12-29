# Coordinate a cenci run with Astra

Use `$cenci:orchestrate issue 42 through merge and pull` in a host Astra session.
Codex selects its conversation model outside the skill. Never claim a model
switch or substitute the read-only specialist for the operator. In Plan mode
stay read-only and return the proposed coordination steps. Run in Default mode.

Start with `sh "${PLUGIN_ROOT}/codex/require-runtime.sh"` and stop on failure.
Read `project-core`, resolve the project, then read `shell-rules` and
`subagent-safety`. For each mutating invocation, before launching, sending
input or making any other change, follow the `codex-runtime` Guard canary preflight
with `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`. On failure or
on any refusal stop, report the helper's text verbatim and any `LEFTOVER:` path.
Proceed only on `CANARY_STATUS=active`. Each mutating Codex workflow in a
different session or turn runs its own preflight, and its `plan` output decides: `PROBE` lines
mean probe, and `CANARY_STATUS=active` from `plan` (`CANARY_SOURCE=session-cache`) means no probe
and no `check`; never reuse a remembered status.

Follow `references/coordinate.md` beside this file. Resolve **Delegated decisions**
first and **Keep the run moving** through every handoff. Decide routine worker
questions, eligible L stories and splits yourself. Own routine refinement
and plan approvals within scope. Review the proposal, request corrections
or continue through delegated publication and authorized implementation
without asking again. Default to Codex for refinement and Claude for all
other worker stages. Execute an authorized
merge as soon as its gates pass. Surface human-only actions immediately in
the root conversation through the client's available user-input mechanism.

For milestone delivery, follow **Milestone scheduling** in the shared guide.
Use the durable grant, service live questions and resume existing work first.
Run eligible implementation ahead of new refinement.
After pickup use `route.mjs attention --wait` for issue, PR and milestone
workers. Leave `working` tabs alone. Read only the flagged tab when needed.

Never use `cenci run` on a bound target. It lacks coordinator registration.
To return to standalone runs, follow the owner's release procedure in
**Open a worker** and preserve the archived binding.

For **Open a worker**, own each handoff independently. Keep the coordinator
on the host. Never start a bare Claude or Codex worker there. Use only the
installed `scripts/route.mjs` to bind the assignment and open a Herdr Core
tab in the caller's space through `scripts/open.sh` and the audited cenci
sandbox. Immediately follow **Start and verify the worker**. For Claude,
use `invoke` with the authorized workflow on stdin at launch. For Codex,
use `send` at the verified prompt. Check `delivery` and workflow evidence for pickup.
Require `picked-up` for Claude and delegated Codex refinement. Use **Delegated Codex refinement** when
eligible. Use the same procedure to grant, revoke or transfer refinement
publication for a verified draft or checkpoint. Leave attended Codex persist
and apply to the human.
Keep **Context budgets** and the foreground loop active through approvals.
Use **Refinement recovery** on entry and at each milestone, including before
releasing a refiner. Only the guarded Default-mode host can save drafts.
Load the assigned worker client's instructions even across clients.
Use **Ask the coordinator** for a bound Claude worker's text question.
Run `question` and `answer` even for a completed turn. Leave menus to the user.
The following examples apply only to Codex workers.

Give the worker the **L stories** rule with every refinement and planning
request. Keep Plan mode read-only during sizing recovery too.
For delegated sizing, substitute the verified repository and source issue in
the examples and append any user constraints. Omit the second sentence when
sizing decisions are reserved. For eligible delegated refinement send the
guide's `--delegated=<handle>` command in Default mode and monitor that
worker through completion. This takes precedence over the attended examples
and approval handoff below. At the verified attended Codex prompt enter
`/plan $cenci:refine 42 Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42.`,
`/plan $cenci:implement 42 Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42.` or
`/plan $cenci:address-review 73` for the selected stage. For draft-only
publication use the command in **Hand off a draft** instead.

Only for attended Codex work, follow the `codex-runtime` **Approved-plan handoff**.
Never apply this handoff to delegated refinement or to Claude planning.
Verify the complete `CENCI-HANDOFF` line inside the proposal before
presenting it. Give the
human the explicit same-session Default-mode `persist` command. Never
recommend a generic implementation button or infer retained context from
its wording. Only a human issues
the fresh `apply` for that verified checkpoint. Give the exact next invocation
and session at each handoff. Never synthesize a user turn, edit authorization
or reuse the host canary in the sandbox. Observe an existing authorized dispatch
in place. Coordination creates no checkpoint, goal or dispatch loop of its own.
