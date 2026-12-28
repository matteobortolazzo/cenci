---
name: ci-repair
description: Diagnose and repair failing CI for an existing pull request without reopening the implementation pipeline.
argument-hint: <pr-number> <head-branch> <failing-checks>
user-invocable: true
disable-model-invocation: true
allowed-tools: Bash(printenv CENCI_RUN_REPO), Bash(mktemp -d "${TMPDIR:-/tmp}/cenci-commit.XXXXXXXX")
---

> **Client dispatch**: In Codex, read `codex-runtime` and `ci-repair/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

**Coordinated Claude invocation.** If the incoming command contains
`--invocation`, first follow **Claude pickup** in
`orchestrate/references/coordinate.md` with stage `ci-repair`.
Stop before any work on failure. Use the verified arguments and constraints
below. This never grants human approval.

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

**Repository.** Before any `gh` call or write, run `printenv CENCI_RUN_REPO` as its own shell call: it
prints the repository the launch supplies. The variable is unset only when that call exits 1 and prints
nothing, and empty only when it exits 0 and prints an empty line. Every other result without a value (a
denial, exit 126 or 127, a timeout) stops the run with no write and is never read as unset. A value is valid
only when it matches `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$` and neither part is `.` or `..` or starts with `-`;
a set, non-empty value that fails this check stops the run with no write. A valid value is `<owner>/<repo>`
for every `gh` call: pass `--repo <owner>/<repo>` on each one (`gh api` names it in its
`repos/<owner>/<repo>/` path instead), and never choose the repository from `origin`. With a supplied value,
`origin` is read only to compare, ignoring letter case: an `origin` that names another repository, cannot be
read, or has any other shape stops the run before any write, because `git push origin` follows the checkout.
Read it with `git remote get-url origin`; a URL containing `?`, `#`, `\`, whitespace or a control character
(the line break that ends it aside) stops the run before anything is dropped from it. Reduce any other URL to
`<owner>/<repo>`: in the https form only, first drop any userinfo from the host segment
(between `https://` and the next `/`, everything through its
last `@`, never an `@` after that `/`) and then strip one trailing `/`; in every form then strip one trailing
`.git`. The only accepted shapes are `https://github.com/<owner>/<repo>`, `git@github.com:<owner>/<repo>` and
`ssh://git@github.com/<owner>/<repo>`: the host is exactly `github.com`, so a URL with a port stops. A push
URL can differ from that one, so with a supplied value also run `git remote get-url --push --all origin` and
parse every line it prints the same way: any push URL that names another repository or has any other shape
stops the run before any write too, as does a failed or empty read. Report the stop and advise the user to
update `origin` to the supplied repository; never change `origin` yourself and never print any of its URLs.
A checkout that still uses a renamed repository's old name stops this way too. Without a supplied repository
(unset or empty) this rule adds no check and no stop: the repository is resolved as this procedure's own
'Without a supplied repository' line says.

**Without a supplied repository.** Omit `--repo <owner>/<repo>` from every `gh` command below, so `gh`
resolves the repository on its own (a set `GH_REPO`, else the checkout), and write each `gh api` path as
`repos/{owner}/{repo}/`.

**Push destination.** Before any edit, pull or push, with or without a supplied repository, read the PR with
`gh pr view <pr> --repo <owner>/<repo> --json headRefName,headRefOid,isCrossRepository,state`.
`<headRefName>` is the value that read returns, never taken from the launch text; require the branch to
match `^[A-Za-z0-9._/-]+$` (a name that starts with `-` is rejected like a pattern failure), and only then
check it with `git check-ref-format refs/heads/<headRefName>`, run as its own Bash call. A failed or
unreadable read or a rejected branch name stops the run with no write, and no command that carries a
rejected name is run or shown. With a supplied repository, continue only when
`isCrossRepository` reads exactly `false` and `state` reads `OPEN`: `true` (a fork PR), a missing value, a
failed or unreadable read or a rejected branch name stops the run with no write. The only push is then
`git -C <worktree> push origin HEAD:refs/heads/<headRefName>`. Without a supplied repository, push as this
procedure otherwise says, after the same branch-name check.

Read `project-core`, `testing`, `shell-rules`, and `subagent-safety`. Diagnose the named
failing jobs, work only in the PR branch worktree, reproduce the root cause locally, make
the smallest test-backed fix, verify the fix is green via the project's local gate
(`docs/health-gates.md`) before pushing. Use `shell-rules` → **Commit messages** and
`git -C "<worktree-path>" commit -F "<message-file>"`, then push normally.
Never force-push, change lifecycle labels, open another PR, or mark an
infrastructure/flaky/external failure as repaired. If the cause is ambiguous, checkpoint
evidence and return control to the babysit supervisor for human input.
