---
name: orchestrate
description: "Use when the user delegates a cenci issue or PR to Fable or Astra. Coordinate sandboxed work, answer routine questions from refinement through merge and pull, and report cenci improvements."
compatibility: Requires cenci and an interactive Claude Code or Codex session.
argument-hint: "[issue|pr] <number> [goal and constraints]"
user-invocable: true
model: fable
allowed-tools: Read, Grep, Glob, AskUserQuestion, Bash(git worktree list:*), Bash(git status:*), Bash(git remote get-url:*), Bash(gh issue view:*), Bash(gh pr view:*), Bash(gh pr list:*), Bash(gh pr checks:*), Bash(cenci status:*), Bash(cenci pipeline plan-check:*), Bash(cenci babysit status:*)
---

> **Client dispatch**: In Codex, read `codex-runtime` and `orchestrate/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

# Coordinate a cenci run with Fable

Use this temporary bridge when the user delegates a workflow, for example
`/cenci:orchestrate issue 42 through merge and pull`. Leave ordinary single-skill
requests with their existing workflow. Fable owns this conversation. Keep the
normal models, reviewers and permissions of the workflows it coordinates.

Read `project-core`, `shell-rules` and `subagent-safety`. Resolve the project and
apply `references/coordinate.md` to `$ARGUMENTS`. Route every question or
confirmation for the user, including recovery, through `AskUserQuestion`.
If unavailable, return the proposed answer and blocker.

For **Open a worker**, use the installed helper and approved access choice.
Follow the shared instructions and use tmux for any stage that can arm
`babysit`. This direct PTY example is for refinement only.

```bash
bash "${CLAUDE_PLUGIN_ROOT}/skills/orchestrate/scripts/open.sh" claude standard
```

Give the worker the **L stories** rule with every refinement and planning
request, including lean runs that can continue without a prompt.
In the verified Claude input, issue `/cenci:refine 42`, `/cenci:implement 42`
or `/cenci:address-review 73` as appropriate. Give constraints with the request.
Finish refinement before starting a separate planning session. If planning
stops for human review, present the saved plan. Only after the required approval
use a fresh session for `/cenci:implement 42` to rediscover the verified plan.
Let an authorized lean run continue in place.
