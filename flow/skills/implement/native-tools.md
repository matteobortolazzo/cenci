# Native Codex implementation tools

These rules override staging, cleanup and tool **mechanics** in the shared
phases and shell rules on every Codex route, including retries and stops.
Keep every gate, order, verification and recovery step. Never bypass
a denial, change permissions or disable hooks.

Substitute the quoted absolute installed plugin root two levels above
this skill directory for `${PLUGIN_ROOT}`, `${CLAUDE_PLUGIN_ROOT}` and
the shared examples' `flow/` prefix. The maintenance checker alone is
consumer-local. Never rely on an exported variable or executable bit.
Set the shell tool's working directory per call, recheck `git worktree list`
after a change, and use verified absolute paths and native `apply_patch`
for authorized edits. Never edit the main checkout's source.

## Planning

Run discovery from the main checkout and again from the worktree when
required, as one read-only call without stderr staging. The helper emits
only classified stdout on success. On any nonzero exit discard all output
as evidence and take the discovery-unavailable path.

```bash
bash "${PLUGIN_ROOT}/skills/implement/scripts/doc-conventions.sh" discover "<root>"
```

Keep everything in memory in Plan mode. After the canary on a mutating
route, retain the exact gathered bundle tail as data when assembling the
plan. Keep exploration notes and resumed decision sources in memory.
Pass the latter verbatim with their provenance and fences, discard on all
exits and never append a freshly gathered bundle on draft resume.

For **Resume From Draft** step 6 run these calls from the verified main
checkout root in place of scratch tail files. Keep the existing candidate
assembly, verified
main-checkout paths and exclusive ownership of the candidate. Reject
symlinks and unexpected pre-existing candidates. On retry, after verifying
ownership and matching the same draft identity, rebuild the known candidate
from the owned sections before appending. Stop for inspection on uncertainty.
Append only to a newly assembled dot-prefixed candidate ending in a newline.

```bash
node "${PLUGIN_ROOT}/skills/implement/scripts/draft-tail.mjs" copy "<draft>" >> "<candidate>"
```

Run the candidate eligibility and three-heading checks, then independently
re-extract and byte-compare both tails in memory before the atomic rename.

```bash
node "${PLUGIN_ROOT}/skills/implement/scripts/draft-tail.mjs" verify "<draft>" "<candidate>"
```

Require exit zero from each command and agreement with all heading checks.
On failure preserve the original draft and candidate, stop through **Restore
Awaiting-Input State**. Keep the post-replace verification. Skip the shared
scratch cleanup on every branch.

## Bodies and artifacts

For decisions, escalations, parent feedback, plan comments, stop notices,
body edits and PR creation, use `--body-file -` or REST `-F body=@-` only
when the client supplies the exact bytes on a separate stdin channel and
recovery does not need a file. Never embed bodies in shell commands or
heredocs. A Markdown banner starting with `>` can trigger the redirect guard.

With a shell-only interface, use the private directory below and native
`apply_patch` on a verified absolute path. Check the exact file contents
including banners, markers and final newline before sending. For example,
the Decision Comment post uses this command with the actual directory:

```bash
gh api repos/<owner>/<repo>/issues/<id>/comments -F body=@"<run-dir>/decision.md" --jq .id
```

Use distinct files for different bodies. Keep the shared endpoint, title
handling, readback, retry limits, IDs, anchors, secrecy, idempotency and
label ordering. Apply each step's own failure path on staging or posting
failure. A failed decision notice remains non-blocking and must be reported.
An escalation still requires its verified anchor. Never retry a guard denial.

For required files run `bash "${PLUGIN_ROOT}/skills/implement/scripts/run-artifact-dir.sh"`
and verify exit zero and the private absolute directory as in shell rules
**before use**. Use run-local paths including for ticketless stop bodies.
Keep the same review directory through reruns. Never generate cleanup
commands for temporary files or directories. Leave private required
artifacts to host temp retention and report their directory. Keep normal
plan archiving, durable records, screenshots and failed-run recovery.

## Worktree through handoff

From the verified feature worktree, invoke these commands separately at
their respective phase gates. Substitute only resolved arguments. Omit
absent slugs, include resume bootstrap flags and UI and generated-path
options exactly as directed in the procedure.

```bash
sh "${PLUGIN_ROOT}/hooks/scripts/bootstrap-worktree.sh"
sh "${PLUGIN_ROOT}/hooks/scripts/run-gate.sh" "<slug>"
bash "${PLUGIN_ROOT}/skills/review/scripts/acceptance-verdict.sh" "<table>" --allow-pending-pr
bash "${PLUGIN_ROOT}/skills/implement/scripts/docs-policy.sh" "<worktree>"
bash "${PLUGIN_ROOT}/skills/implement/scripts/doc-conventions.sh" mentions "<worktree>" '<term>'
bash "${PLUGIN_ROOT}/skills/implement/scripts/pr-size.sh" "<worktree>" origin/main --plan "<plan>"
sh "${PLUGIN_ROOT}/hooks/scripts/resolve-babysit-interval.sh" "<slug>"
```

On every review or changed-files pass invalidate prior results in memory.
For Phase 6 + 7 use Shared Context's `--merge-base origin/main` commands
for the tracked list, patch and stat, including on every resumed review.
Skip its removal commands even after a failure. Discard the whole pass
and stop on a missing or ambiguous base.
Capture tracked and untracked paths separately, checking each exit before
combining. Preserve the untracked set for classification and include file
contents in review. Rebuild the union and stat from this pass only. Stop
on failed or truncated captures. Use files for large outputs and mandatory
evidence, overwriting only this run's designated results after success.
Never infer success from file presence. Score the table separately and
persist the verdict only after checking its exit status.

Keep stdout separate from diagnostics. If the shell merges streams for
a command with warnings, capture stderr separately in the verified private
directory (e.g. `2>"<run-dir>/docs-policy.stderr"`) and read that capture
too. Never treat a warning as a policy or interval. An unreadable policy
takes the unresolved path. Use `bash flow/skills/maintain/scripts/check.sh`
only under the checker applicability rule. Continue with the normal
publication checks, archive, arm restrictions, supervision classification
and final label transition. Never infer a live watcher from an open PR.
