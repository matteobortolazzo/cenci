---
name: ci-repair
description: Diagnose and repair failing CI for an existing pull request without reopening the implementation pipeline.
argument-hint: <pr-number> <head-branch> <failing-checks>
user-invocable: true
disable-model-invocation: true
---

> **Client dispatch**: In Codex, read `codex-runtime` and `ci-repair/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

For Claude and Codex, apply the diagnosis trigger in the plugin's
`docs/model-escalation.md`: after two failed attempts at the same unexplained
defect, delegate a bounded second opinion to `domain-specialist` with logs,
source paths, and attempted fixes. Validate its evidence before applying advice.
This does not add repair attempts or defer the ambiguity stop below; if that stop
already applies, return the diagnosis through it without another fix attempt.

The babysit supervisor launches this procedure with the prose argument
`<n> PR #<n> (<branch>) has failing CI checks: ...`: the leading token is the PR number (it names the
`<n>-ci-repair` window) and the prose follows. Take the leading token as the PR number; the manual
`<pr-number> <head-branch> <failing-checks>` form still works. The run is one-shot (finite): it never waits
for input and ends with a reported outcome (success, a blocked or failed repair, or a permission denial).

Read `project-core`, `testing`, `shell-rules`, and `subagent-safety`. Diagnose the named
failing jobs, work only in the PR branch worktree, reproduce the root cause locally, make
the smallest test-backed fix, verify the fix is green via the project's local gate
(`docs/health-gates.md`) before pushing. Use `shell-rules` → **Commit messages** and
`git -C "<worktree-path>" commit -F "<message-file>"`, then push normally.
Never force-push, change lifecycle labels, open another PR, or mark an
infrastructure/flaky/external failure as repaired. If the cause is ambiguous, checkpoint
evidence and return control to the babysit supervisor for human input.
