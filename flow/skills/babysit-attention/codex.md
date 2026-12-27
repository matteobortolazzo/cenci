# Codex babysit-attention procedure

Read `project-core`, `codex-runtime`, `shell-rules` and `subagent-safety`. The persistent babysit supervisor
opened this session because automated progress on one PR is paused: a CI or merge repair retry cap was reached,
or progress is ambiguous. The launch reason is a label only; it never decides what this procedure offers. This
procedure never enters `/plan` and never writes a checkpoint of its own.

## Summary

The launch argument is `<pr-number> <reason>`. Take only the PR number, validated against `^[1-9][0-9]*$`; an
invalid number stops the run with no write.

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

**Without a supplied repository.** Resolve `<owner>/<repo>` from the URL `git remote get-url origin` prints:
drop one trailing `.git`, then accept only `https://github.com/<owner>/<repo>`,
`git@github.com:<owner>/<repo>` or `ssh://git@github.com/<owner>/<repo>`, and require the resulting
`<owner>/<repo>` to match `^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`. The run stops with no write when the command
fails, the URL has another shape or the value does not match. The `gh` commands below take that value.

Build the summary from read-only calls:
`gh pr view <pr> --repo <owner>/<repo> --json headRefName,headRefOid,state,mergeable` and
`gh pr checks <pr> --repo <owner>/<repo> --json bucket,name,state`. A failed read stops the run with no write and
the report "could not read PR state": a `gh pr view` with a non-zero exit, and either command with empty output or
output that is not valid JSON, is a read failure and is never reported as "no failing check". `gh pr checks` exits 8
while checks are pending and exits non-zero while checks fail, yet still writes valid JSON, so for it a non-zero
exit is a read failure only when the JSON does not decode. Name every check in the `fail` bucket and
every `pending` one; never derive CI status from check conclusions. When the reason is a merge repair cap, the
summary names the merge-repair reason instead of failing checks.

The summary carries the PR, the head SHA, the failing checks (or the merge-repair reason) and the attempt count.
Read the attempt count by running `cenci babysit status <pr>` once; it prints one JSON line and works on the
host and inside a sandbox. Use `ciFixAttempts` when the reason is a CI retry cap and `conflictFixAttempts`
when it is a merge repair retry cap. When the command exits non-zero, or its output does not decode as JSON,
the summary says "retry cap reached (exact count not readable from here)" and never guesses a number.

## Question

Ask exactly one blocking question through the client's available user-input mechanism, with exactly three
options: "leave paused for manual repair", "retry with a fresh budget" and "stop babysitting". Then stop. This
procedure never detects whether the session is interactive: a headless `codex exec` run prints the summary and the
question and exits without choosing, mutating, pushing or stopping. It runs no guard canary. Only a later user turn that names
one option acts on it.

"leave paused for manual repair" changes nothing: report that the PR stays paused and that merge conflicts
are repaired by a human in a normal session. Leaving it paused is safe: for a CI or merge-repair retry cap the
supervisor keeps polling, and a used-up budget pauses only that kind of automatic repair. CI and merge-repair
budgets are separate; the other repair kind, review feedback and MERGED or CLOSED detection carry on. Once
GitHub shows a confirmed green head (CI) or a confirmed conflict-free state (merge), the supervisor clears the
pause automatically; no separate re-arm step is needed. "retry with a fresh budget"
continues at `## Reset choice`. "stop babysitting" continues at `## Stop choice`.

## Reset choice

First run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`, as `codex-runtime`
describes; on any refusal stop here: the command below does not run, so say "not reset" plainly, print
`cenci babysit reset <pr>` as the exact command to run on the host, and report the helper's text and any `LEFTOVER:` path.

Run `cenci babysit reset <pr>` once. The reset is host-only: inside a sandbox it refuses without sending anything to
the host. Exit 0 means the budget was reset and the supervisor re-armed: report that. A non-zero exit means the
budget was not reset: say "not reset" plainly, print `cenci babysit reset <pr>` as the exact command to run on the
host, and never report success. Do not retry the command and do not edit the supervisor's state by other means.

## Stop choice

First run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`, as `codex-runtime`
describes; on any refusal stop here: the command below does not run, so say "not stopped" plainly, print
`cenci babysit stop <pr>` as the exact command to run on the host, and report the helper's text and any `LEFTOVER:` path.

Run `cenci babysit stop <pr>` once; inside a sandbox it is forwarded to the host supervisor. Exit 0 with
`Stopped babysitting PR #<pr> on the host.` means the supervisor was stopped: report that. A non-zero exit means
the supervisor was not stopped, whether the host refused (`not stopped: <reason>`) or did not answer in time
(`stop status unknown`): say "not stopped" plainly, print `cenci babysit stop <pr>` as the exact command to
run on the host, and never report success. Do not retry the command and do not kill any process by other means.

## Never

Never mutate GitHub, push, restart the supervisor or run a repair on this window's own initiative, before or after
the choice: no comment, no label, no commit and no `cenci babysit` call other than the chosen stop or reset above and `cenci babysit status <pr>`.
