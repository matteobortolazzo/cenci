---
name: babysit-attention
description: Resolve a paused PR supervisor decision with explicit human input.
argument-hint: <pr-number> <reason>
user-invocable: true
disable-model-invocation: true
allowed-tools: Bash(printenv CENCI_RUN_REPO)
---

> **Client dispatch**: In Codex, read `codex-runtime` and `babysit-attention/codex.md`, execute that native procedure, and do not continue into the Claude procedure below.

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

This window was opened by the persistent babysit supervisor because automated progress is
ambiguous or a CI or merge repair retry cap was reached. The launch reason is a label only;
it never changes what is offered. Summarize the exact PR, head SHA, failing checks (or the
merge-repair reason) and attempt count, built from
`gh pr view <pr> --repo <owner>/<repo> --json headRefName,headRefOid,state,mergeable` and
`gh pr checks <pr> --repo <owner>/<repo> --json bucket,name,state` plus the one-line JSON that
`cenci babysit status <pr>` prints, which works on the host and inside a sandbox: read `ciFixAttempts` when the launch reason
is a CI retry cap and `conflictFixAttempts` when it is a merge repair retry cap. When
`cenci babysit status <pr>` exits non-zero, or its output does not decode as JSON, say
"retry cap reached (exact count not readable from here)" rather than a number.

Then ask one `AskUserQuestion` with exactly three options: "leave paused for manual repair",
"retry with a fresh budget" and "stop babysitting". Never mutate GitHub, push, or restart
automatically before that choice.

- "leave paused for manual repair" changes nothing. Conflicts ordinarily go straight to Claude
  Opus through `merge-repair`; this window is the exhausted-budget fallback, so a human may run
  `/cenci:merge-repair <pr>` to inspect and repair that PR. Leaving it paused is safe: for a CI or
  merge-repair retry cap the supervisor keeps polling, and a used-up budget pauses only that kind of
  automatic repair. CI and merge-repair budgets are separate; the other repair kind, review feedback
  and MERGED or CLOSED detection carry on. Once GitHub shows a confirmed green head (CI) or a confirmed
  conflict-free state (merge), the supervisor clears the pause automatically; no separate re-arm step
  is needed.
- "retry with a fresh budget" runs `cenci babysit reset <pr>` once. The reset is host-only: inside a
  sandbox the command refuses without sending anything to the host. Exit 0 means the budget was reset
  and the supervisor re-armed: report that. On a non-zero exit, say the budget was **not reset**,
  print `cenci babysit reset <pr>` as the exact command to run on the host, and never report
  success. Do not retry the command.
- "stop babysitting" runs `cenci babysit stop <pr>`, which inside a sandbox is forwarded to the host
  supervisor. Exit 0 with `Stopped babysitting PR #<pr> on the host.` means it was stopped. On a
  non-zero exit, including `not stopped: <reason>` (the host refused) and `stop status unknown` (no
  reply from the host), say the supervisor was not stopped, print `cenci babysit stop <pr>` as the
  exact command to run on the host, and never report success.
