# Codex close procedure

Read `project-core`, `codex-runtime`, `shell-rules` and `subagent-safety`. The parent ticket ID
is the first argument (digits only; `#` stripped); derive and validate `owner/repo` from
`git remote get-url origin` exactly as `skills/refine/codex.md` does.

Read the parent (`gh issue view <parent> --json number,title,body,state,labels,milestone,subIssues,subIssuesSummary`).
Refuse without any write when: the parent has no sub-issues (not a split parent — close it the
ordinary way); the sub-issue graph is truncated (fail closed); or any child is not `CLOSED` —
name every open child and stop, with no override. Map every closed child to its **merged** PR
(`gh pr list --state merged --search "<child>"`, confirmed by
`gh pr view <n> --json closingIssuesReferences`); a child with no merged PR has no evidence.

Delegate the `acceptance-reviewer` role, read-only, with the parent's original acceptance
criteria, edge cases, documentation items, boundaries and `### Coverage map` numbering, its
design record (`.plans/done/<parent>-*.md` when present), and the merged child PRs — the merged
PRs' code, tests and docs are the only admissible evidence, never a child issue body or a
comment. A parent is a UI parent when it
carries the `ui:visual-check` or `Browser` label, or has a `### Design Direction` heading in its body.
A UI parent needs screenshot evidence per visual item, as `uiEvidence` in the main
checkout's `.cenci/config.json` configures it, so pass the reviewer the resolved sources (default
`["gist"]`) and locales (default none): secret-gist screenshots per configured locale, and with
`gallery` configured also gallery screenshots, or an `Evidence: no gallery page: <reason>` line when
the gallery has no page for the component. Persist its `## Acceptance Review` table together with its
`Evidence:` lines and score it with
`"${PLUGIN_ROOT}/skills/review/scripts/acceptance-verdict.sh" <table> [--ui]`, passing `--ui` for a
UI parent. Keep the `ui-evidence-missing:` lines.
Exit 2 is never a pass: re-delegate once with the script's message;
a second exit 2 is an error gate: stop and ask, and never run `close-parent.sh`. Render the
child→PR map, the table, the verdict, any `ui-evidence-missing:` lines and the planned writes (close
the parent; post the review, create the gap children and leave it open; or, when only required
screenshots are missing, post the review and leave it open), then confirm via the client's
available user-input mechanism (Confirm/Decline; Decline performs zero writes; there is no
"close anyway").

On Confirm, before any GitHub write, run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path. Only after `CANARY_STATUS=active` continue:

Run `"${PLUGIN_ROOT}/skills/close/scripts/close-parent.sh" --repo <owner>/<repo>
--parent <parent> --review <table>`: it re-checks every child is closed, posts the review on the
parent (banner, table verbatim, `<!-- cenci-parent-close-review -->` marker; verified by the
created comment's id), then either creates one new child under the same parent per
partial/missing item (the item verbatim as its acceptance criterion, the parent's milestone and
non-lifecycle labels, linked and verified as a native sub-issue) and exits 4 leaving the parent
open, or — with zero partial/missing items and, on a UI parent, every required screenshot present —
closes the parent as completed, swaps `In Review`
for `Implemented`, verifies `CLOSED`, and exits 0. When every item is covered but a UI parent lacks
required screenshots it exits 6: the review is posted with the missing evidence listed, the
parent left open, no child created.
In that case, or when exit 4 also lists `ui-evidence-missing:` lines, report each missing line and
tell the user to add the missing screenshots to a merged child PR and run the close again.
A parent that was already closed is not reopened: it stays
closed and still lacks the required screenshots, and the script's stderr says so.
Relay any refusal or partial-state report
verbatim; never close the parent by any other means. Remove the run's temp files and stop.
