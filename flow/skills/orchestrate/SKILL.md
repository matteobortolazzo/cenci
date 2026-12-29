---
name: orchestrate
description: "Use when the user delegates a cenci milestone, issue or PR to Fable or Astra. Answer worker questions, decide whether to accept L or split, follow CI and reviews, and merge when authorized."
compatibility: Requires cenci, Node 18+, Herdr Core and an interactive Claude Code or Codex session.
argument-hint: "[issue|pr|milestone] <number> [goal and constraints]"
user-invocable: true
model: fable
allowed-tools: Read, Grep, Glob, AskUserQuestion, Bash(git worktree list:*), Bash(git status:*), Bash(git remote get-url:*), Bash(gh issue view:*), Bash(gh pr view:*), Bash(gh pr list:*), Bash(gh pr checks:*), Bash(cenci status:*), Bash(cenci pipeline plan-check:*), Bash(cenci babysit status:*), Bash(cenci babysit list --json)
---

> **Client dispatch**: In Codex, read `codex-runtime` and `orchestrate/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

# Coordinate a cenci run with Fable

Use this temporary bridge when the user delegates a workflow, for example
`/cenci:orchestrate issue 42 through merge and pull`. Leave ordinary single-skill
requests with their existing workflow. Fable owns this conversation. Keep the
normal models, reviewers and permissions of the workflows it coordinates.

Read `project-core`, `shell-rules` and `subagent-safety`. Resolve the project and
apply `references/coordinate.md` to `$ARGUMENTS`. Resolve **Delegated decisions**
first and **Keep the run moving** through every handoff. Decide routine
questions, eligible L stories and splits yourself. Own routine refinement
and plan approvals within scope. Review the proposal, request corrections
or continue through delegated publication and authorized implementation
without asking again. Default to Codex for refinement and Claude for all
other worker stages. Execute an authorized
merge as soon as its gates pass. Use `AskUserQuestion` immediately for
questions or confirmations only the user can resolve, including recovery.
If unavailable, return the proposed answer and blocker.

For milestone delivery, follow **Milestone scheduling** in the shared guide.
Use the durable grant, service live questions and resume existing work first.
Run eligible implementation ahead of new refinement.
After pickup use `route.mjs attention --wait` for issue, PR and milestone
workers. Leave `working` tabs alone. Read only the flagged tab when needed.

Never use `cenci run` on a bound target. It lacks coordinator registration.
To return to standalone runs, follow the owner's release procedure in
**Open a worker** and preserve the archived binding.

For **Open a worker**, own each handoff independently. Run the coordinator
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
releasing a refiner. Only the host coordinator saves a draft.
Load the assigned worker client's instructions even across clients.
The following examples apply only to Claude workers.

Give the worker the **L stories** rule with every refinement and planning
request, including lean runs that can continue without a prompt.
For delegated sizing, substitute the verified repository and source issue in
the examples and append any user constraints. Omit the second sentence when
sizing decisions are reserved. On stdin to `invoke` use
`/cenci:refine 42 Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42.`
or `/cenci:address-review 73` as appropriate. Finish refinement before
starting a separate planning session.
A bound Claude worker asks in text under **Ask the coordinator** in the guide;
use `question` and `answer` even for a completed turn, and alert the user for a human-only menu.

**Claude implementation.** A plain attended launch can grant human approval.
Verify that the worker's installed `implement` supports coordinated launches
before sending anything. Recheck ownership and `cenci pipeline plan-check <id>`
before every handoff, including recovery.

* For `none` with no existing work, invoke
  `/cenci:implement 42 --orchestrated=new Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42.`
  Let an authorized lean run continue in place. Keep the sizing check even
  for tickets that appear trivial. If planning ends with a saved plan,
  follow **Coordinated planning handoff** in the guide. Verify the old
  worker is `finished` before resuming, even if approval arrived first.
* For `resume` or `stale`, require `cenci pipeline plan-check <id> --require-authorized`
  to succeed for the same file. Use its full 64-character lowercase hex
  `plan.authorizedSha256` in
  `/cenci:implement 42 --orchestrated=<sha256> Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42.`
  in a fresh session. Leave the stale-plan premise check in force.
* A `Planned` label or a worker asking for approval is a cue to check
  authorization first. Resume a verified plan yourself. On a hold, missing
  authorization or changed plan, reconcile the exact cause. Only the human
  may run `cenci dispatch approve <id>`
  from an attended session. Check for an existing dispatch before resuming.
  A chat answer cannot release the hold. Hand off ambiguous plans, pending
  input, re-planning, failures and unsupported versions through their native
  recovery paths. Never send a bare implement command or change attendance.
