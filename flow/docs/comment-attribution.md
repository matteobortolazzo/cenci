# Comment attribution — banners and `<!-- cenci-<kind> -->` markers

`gh` posts every flow-initiated comment under the human operator's own GitHub
identity, so without extra framing a cenci-authored comment (an escalation
question, a plan copy, a review report) is indistinguishable from something
the human typed themselves. `watch`'s Go helpers already solve this for their
own comments (`watch/internal/dispatch/reconcile.go`'s `cenciMarkerPrefix` and
the visible attribution line each posted message opens with); this doc
extends the same convention to every comment `flow`'s skills post, and is the
registry a future call site must update in the same PR (#951).

**The banner is human-facing attribution only, never a trust signal.**
Because `gh` posts under the operator's own identity and the banner literal
is public (it is committed, byte-exact, in this repo), any GitHub user can
post a comment carrying a byte-identical banner. No consumer today treats the
banner itself as proof of cenci authorship, and none ever should: the only
machine-trustworthy signals are the `<!-- cenci-<kind> -->` marker — read
*after* `stripBlockquoteLines` strips every blockquoted line, so a forged
banner-only comment with no real marker never passes — and, for the one
nonce-bearing kind, the posting comment's own immutable numeric ID.

**Narrow exception (#897): `watch/internal/babysit`'s new-feedback detection
filter.** This is the one sanctioned machine-read of the banner text itself,
and it takes precedence over the "none ever should" rule above for this one
bounded case only. `detectNewFeedbackKeys` (`watch/internal/babysit/babysit.go`)
matches a PR comment's **first line only** against the banner's documented
prefix (`> 🤖 **cenci** —`, through the em dash) to exclude cenci's own
address-review inline replies from re-triggering dispatch once a reply lands
on an already-resolved thread. Blast radius is bounded and one-directional: a
forged or quoted banner can only suppress that *same* comment's own ability
to register as new feedback — it can never forge resolution of another
comment, and it authenticates nothing. Every other consumer, and the
`<!-- cenci-<kind> -->` marker's own role as the sole *authentication*
signal, are unchanged by this exception. The same first-line match now also
filters the supervisor's PR conversation comments (`issues/<pr>/comments`), so
a banner-first comment, including every review receipt, never registers as new
discussion feedback; a quoted or forged banner suppresses only that same comment.

## The convention

Every flow-posted comment body opens with a **blockquoted** cenci attribution
banner naming the skill/phase that produced it:

```markdown
> 🤖 **cenci** — <what> posted by `/cenci:<skill>` (<phase>).
```

Every flow-posted **issue** comment additionally embeds a hidden
`<!-- cenci-<kind> -->` marker, with `<kind>` distinct per call site, on its
own **non-blockquoted** line elsewhere in the body (never inside the
blockquote).

### Why the marker must never be blockquoted

`stripBlockquoteLines` (`watch/internal/dispatch/resume.go`) strips every
`>`-prefixed line out of a comment body *before* `isCenciAuthored` scans for
the `<!-- cenci-` prefix, and before the escalation anchor's own nonce check
runs. A blockquoted banner is safe — it is never inspected for markers or
nonces, so its exact wording is free to read naturally as prose. A
blockquoted marker would be invisible to every one of those consumers: it
would never be detected as cenci-authored, and an anchor placed inside a
blockquote would never be found by the nonce scan either. This is why the
banner and the marker/anchor are always split across separate lines with
different quoting — the banner blockquoted, the marker/anchor bare.

### `<kind>` registry

Every marker-bearing flow comment uses one of the `<kind>` values below;
`<kind>` is unique per call site so a consumer can tell which flow code path
produced a given comment. flow's fourteen kinds:

| Kind | File / call site | Marker | Consumers |
|---|---|---|---|
| `plan-comment` | `skills/implement/phases/phase-1-plan.md` — `## Persist the Plan`'s `planComment` step | `<!-- cenci-plan-comment -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) |
| `parent-gap-report` | `skills/implement/phases/phase-9-pr.md` — the Parent Close Gate's gap report on a held parent: unmet acceptance criteria and, for a UI parent (always held), the `/cenci:close` screenshot line | `<!-- cenci-parent-gap-report -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); `watch/internal/babysit` (merge-time parent-close gate) |
| `followup-tracked` | `skills/implement/phases/phase-9-pr.md` — the followups-tracked comment | `<!-- cenci-followup-tracked -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) |
| `rebase-conflict` | `skills/implement/phases/phase-9-pr.md` — `## Rebase Conflicts`' lean-ticket product-decision question | `<!-- cenci-rebase-conflict -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); Phase 9 re-entry, which reads the latest human reply after it |
| `review-stop` | `skills/implement/phases/phase-6-7-review.md` — `## Unattended Review Stop`'s ticket comment for an unattended session's review-stage gate | `<!-- cenci-review-stop -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); human triage of the ticket — no flow code reads it back |
| `publish-stop` | `skills/implement/phases/phase-9-pr.md` — `## Unattended Publish Stop`'s ticket comment for an unattended session's push or PR-create failure | `<!-- cenci-publish-stop -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); human triage of the ticket — no flow code reads it back |
| `gate-stop` | `skills/implement/SKILL.md` — `## Unattended Gate Stop`'s ticket comment for an unattended session's remaining menu gates (mirrored by `skills/implement/codex.md`) | `<!-- cenci-gate-stop -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); `classifyComments` (same file), which ends dispatch's auto-resume on a trusted one (#2081); human triage of the ticket — no flow code reads it back |
| `planner-escalation` | `skills/implement/phases/phase-1-plan.md` — `## Escalation Anchor` and its five call sites (Unattended Escalation Path step 2, Repair Escalation Anchor cases (ii) and (iii), Resume From Draft step 3, and Pane Stop Question step 2, whose banner line 2 differs) | `<!-- cenci-planner-escalation:<nonce> -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) |
| `oversize-child` | `skills/implement/phases/phase-1-plan.md` — the Split Gate's split-child Stop branch and its lean-ticket-mode escalation branch (two call sites) | `<!-- cenci-oversize-child -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) |
| `decision` | `skills/implement/phases/phase-1-plan.md` — `## Decision Comment` and its three call sites (Lean Approval Path step 4, `## Persist the Plan`'s Mark-Planned prose, `## Resume From Draft` step 7) | `<!-- cenci-decision -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) |
| `pane-answer` | `skills/implement/phases/phase-1-plan.md` — `## Pane Stop Question`'s audit comment, posted once per round after a dispatched lean session collected the answer to its stop question in the pane (`dispatch.repos[].stopQuestions: "pane"`) and passed the read-only re-verification, plus its not-applied variant for a sizing answer that cannot be applied (two call sites: step 8 and step 6) | `<!-- cenci-pane-answer -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`) — so the audit comment is never read as the human's reply; human triage of the ticket |
| `parent-close-review` | `skills/close/scripts/close-parent.sh` (invoked by `skills/close/SKILL.md` step 5 and `skills/close/codex.md`) — the split-parent coverage review posted on the parent before it is closed or gains gap children, or when a UI parent is left open only because required screenshots are missing (`evidence-missing`) | `<!-- cenci-parent-close-review -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); human triage of the parent; `watch/internal/babysit` (a newer review starts a new unaudited-hold comment round) |
| `review-receipt` | `skills/address-review/SKILL.md` and `skills/address-review/codex.md` — the `## Finite Receipt Branch (babysit-review)`'s one receipt comment, posted on the **PR** conversation thread | `<!-- cenci-review-receipt:<32-hex> -->` | `watch/internal/babysit` receipt verification (`watch/internal/babysit/discussion.go`) — see the machine-read below; not `isCenciAuthored`, which never scans a PR thread |
| `automerge-revoked` | `skills/implement/scripts/accepted-size-hold.sh` — the revocation note posted on the source ticket when the script itself removes `automerge:ok` (invoked by the Phase 9 holds in `skills/implement/phases/phase-9-pr.md` and by `skills/implement/codex.md`'s mirror; never posted when the label was already absent) | `<!-- cenci-automerge-revoked -->` | `isCenciAuthored` (`watch/internal/dispatch/resume.go`); human triage of the ticket; the refine Confirmation Gate (`skills/refine/SKILL.md` step 4 and `skills/refine/codex.md`, through `automation-section.sh revoked`), which withholds `automerge:ok` while the marker is on the ticket |

### `automerge-revoked` is read by refine

`automation-section.sh revoked` looks for a comment line equal to `<!-- cenci-automerge-revoked -->` once surrounding whitespace is dropped, and a blockquoted line never matches.
So refine reads this marker by identity after blockquote exclusion, without an author check.
This is not authentication: a forged marker can only cause a withhold, which is the safe direction.
Renaming the literal disables refine's detection unless `REVOKED_MARKER` in `automation-section.sh` changes with it; `flow/tests/accepted-size-hold.test.sh` feeds the posted body to the helper so that drift fails the suite.

### `parent-gap-report` is a cross-project contract

`parent-gap-report` is the first kind read *by identity* by a non-flow consumer:
`watch/internal/babysit`'s merge-time parent-close gate (`watch/internal/babysit/parent.go`)
greps a parent issue's comment thread for the literal `<!-- cenci-parent-gap-report -->`
string, after `stripBlockquoteLines` strips every blockquoted line, to decide whether to
hold the parent open at merge time — not merely checking `isCenciAuthored` the way every
other consumer does. That makes this marker's literal a cross-project contract, not an
internal flow implementation detail: renaming it in `phase-9-pr.md` without updating the
matching Go constant silently disables babysit's hold detection, so a later merged PR that
closes the parent would close it over the recorded gap report.
The marker only stops babysit's own close: it cannot undo GitHub's close of the parent from a
closing reference in a merged PR.

### `parent-close-review` is read by babysit

`watch/internal/babysit` posts its `parent-unaudited` comment once per review round: after it
has posted one, only a `parent-close-review` comment newer than it lets it post again. It matches
both kinds' literals only as a whole line, after `stripBlockquoteLines`, without an author check.
A forged `parent-close-review` marker can only add or suppress that comment, never close a parent.
Renaming the literal in `close-parent.sh` without updating the matching Go constant stops a new
round from being reported.

`watch`'s kinds, recorded here for reference only — they
are `watch`'s own convention (`cenciMarkerPrefix`,
`watch/internal/dispatch/reconcile.go`), and never
appear under `flow/skills/`:

| Kind | Marker |
|---|---|
| `dispatch-attempt` | `<!-- cenci-dispatch-attempt -->` |
| `dispatch-failed` | `<!-- cenci-dispatch-failed -->` |
| `plan-invalid` | `<!-- cenci-plan-invalid -->` |
| `reconcile-stuck` | `<!-- cenci-reconcile-stuck -->` |
| `parent-unaudited` | `<!-- cenci-parent-unaudited -->` |

`parent-unaudited` is posted by `watch/internal/babysit` on a split parent it holds because
the merged PR did not close it, so no coverage audit is known to have run.

### `plan-comment` is the one kind with three banner forms

Every other kind has exactly one banner literal. `plan-comment` has three,
selected by the plan's `approval` front-matter key (`skills/implement/phases/phase-1-plan.md`'s
`## Persist the Plan`). A plan held for human review (`pending-human`, the value
the `## New Plan` path writes) keeps the original wording, as does a legacy
`human` plan written before #1464:

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning).
```

Every other `approval` value except `lean-decided` — `lean`, `trivial`,
`lean-resumed` — uses the auto-approved variant instead:

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning — auto-approved, no human review).
```

A `lean-decided` plan uses the planner-decisions variant instead (the plan
carries at least one `decided:` entry, which replaces `lean`, `lean-resumed` and
`pending-human`):

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning — with planner decisions; see the decision comment, overrule on the PR).
```

The selection rule: `pending-human` and `human` take the original form,
`lean-decided` takes the planner-decisions form, and every other value (`lean`,
`trivial`, `lean-resumed`) takes the auto-approved form. A `pending-human` plan
never takes the auto-approved variant: it is held for human review, so
"auto-approved" would be false for it. The third form deliberately avoids the
words "auto-approved" for the same reason: a `lean-decided` plan persisted
through the `## New Plan` fallback is held for human review too.

Only the banner line differs; the `<!-- cenci-plan-comment -->` marker and its
own non-blockquoted line are identical in all three forms, so the marker invariant
and every `isCenciAuthored` consumer are unaffected by which form was posted.
The split exists because the plan comment is the only view of a plan most
readers ever open, and most of the paths that persist a plan never stop
for human review — a merged ticket whose plan nobody read should say so in the
line a thread-scanner actually sees. This is attribution, not authorization:
like every banner in this doc it is public, forgeable text, and no consumer may
branch on which form it finds. The machine-readable answer is the `approval`
key in the plan's own front matter.

A plan held for human review (#1695) adds one more **blockquoted** line
directly under the banner line of whichever form it takes, `lean-decided`
included, before the blank line and the marker:
`> Held for review: <condition>[; <condition>...]`. This is the same two-line
banner shape the pane-mode escalation comment uses below. Each condition is one code of the
plan's `holdReason` front-matter key (`sensitive-path`, `destructive-signal`,
`open-question`, `size`, `attended`, `interactive`, `escalated`,
`inconclusive`). For a hold the verdict computed, the text is the `summary`
field of `cenci planning eligibility`, copied verbatim (#1762): the codes in
Go's order, with a pattern condition (`sensitive-path`, `destructive-signal`)
listing its matches as `<location> [<pattern>]`. A hold the session records
itself, including a failed preview, lists only the codes it passes as
`--hold-reason` to `cenci pipeline plan <id> --authorization held`. The line is
written with the front matter, before the `cenci pipeline plan` call, so it is
the preview's reason even if the binding call records another, and a hold
retried without its reason (the CLI refused a reason flag, and the record then reads
`reason unrecorded`) still names its reason in the comment. It holds only condition
codes, built-in pattern literals, the literal `security.sensitivePaths`, heading
literals and repo-relative paths, never a configured glob, file contents or
raw command output, and it is never on a plan that is not held. A plan held
with no recorded reason (#2030) carries no `Held for review:` line. Like the
banner it is blockquoted, so `stripBlockquoteLines` removes it before any
consumer scans the comment: it is human-facing text, never read by a consumer
and never a trust signal, and the marker stays on its own non-blockquoted line:

```markdown
> 🤖 **cenci** — implementation plan posted by `/cenci:implement` (planning).
> Held for review: sensitive-path (src/auth/session.go [*auth*]); open-question

<!-- cenci-plan-comment -->
```

### `planner-escalation` is the one nonce-bearing kind

Every other kind's marker is a fixed literal. `planner-escalation` is the
sole exception: its marker carries a per-escalation nonce
(`<!-- cenci-planner-escalation:<nonce> -->`, see
`skills/implement/phases/phase-1-plan.md`'s `## Escalation Anchor`) because
that comment doubles as the durable anchor a resumed session or `cenci
dispatch` must locate by exact identity, not merely recognize as
cenci-authored. It needs no *second*, plain `<!-- cenci-planner-escalation -->`
marker alongside the nonce-bearing one — the nonce-bearing marker already
carries the `<!-- cenci-` prefix `isCenciAuthored` scans for, so it already
satisfies the marker invariant on its own.

In pane mode (`CENCI_STOP_QUESTIONS=pane`, see `docs/autonomous-loop.md`'s "Pane questions"),
the same marker anchors the question comment, and its banner gains a **second blockquoted
line** right after the first: "This question is also open in the run's terminal session. A
reply here is used only if that session ends without an answer." The marker, the nonce and
its own non-blockquoted line are unchanged, so the anchor lookup is unaffected, and the
banner line stays human-facing attribution. The answer collected in the pane is then posted
as a `pane-answer` comment, one per round (a round is one set of planner questions), after
the read-only plan-check re-verification has passed: the blockquoted banner, the questions
and the identifier-level (filtered) form of the chosen answers, two fixed sentences (replies
posted while the session waited were not applied; if the session stops before it finalizes
the plan, no plan uses the answer, its filtered form may already be recorded under
`### Decisions` in the ticket body, and it must be repeated as a reply on the ticket), and
`<!-- cenci-pane-answer -->` on its own non-blockquoted line. The comment is a best-effort
write: a failed post or read-back never stops the run and is named in the PR body instead. A sizing answer that cannot
be applied posts one more variant of the same kind, carrying a "not applied" sentence in
place of the two fixed ones, just before the session restores `Input Needed` and stops.
The marker's `<!-- cenci-` prefix makes `isCenciAuthored` true, so a later resume probe
never mistakes any of those audit comments for the human's reply.

### `review-receipt` is the one sanctioned PR-thread marker

Every other marker lives on the ticket's **issue** thread. `review-receipt` is
the exception: the finite `babysit-review` worker posts it on the **PR**
conversation thread, so `cenci babysit` can learn which `discussion:<id>` keys
the worker handled. It is nonce-bearing like `planner-escalation`, but the nonce
is a per-launch secret the supervisor mints and passes in the launch argument
(`<pr> --receipt-nonce <nonce> discussion:<id>=<sha256> …`), not an anchor the
worker mints. The grammar is load-bearing and strict:

```markdown
> 🤖 **cenci** — review receipt posted by `/cenci:address-review` (babysit-review).
<!-- cenci-review-receipt:<32-hex> -->
head: <40|64-hex>
- discussion:<id> revision=<64-hex> outcome=<addressed|no-action|blocked|failed>
```

The banner is blockquoted and first; the marker is on its own non-blockquoted
line; the body has exactly one marker line and exactly one `head:` line, one
`- discussion:` line per listed key (zero lines for a launch carrying only
inline or review keys), and no duplicate keys. A `- discussion:` line that does
not match rejects the whole receipt.

**The sanctioned machine-read.** The babysit supervisor reads this marker, and
only after stripping every `>`-blockquote line (the `stripBlockquoteLines`
rule above), so a banner-only or quoted-marker comment never counts. It accepts
a receipt only when all of these hold: the nonce exactly matches the
supervisor's recorded outstanding nonce (and was not already consumed); the
author has write permission on the repository (`admin` or `write`); `created_at`
is after the launch; the comment is unedited (`updated_at` equals `created_at`);
and each listed revision equals the current body hash of that discussion
comment. The banner stays a non-trust signal: authentication rests on the nonce
and the permission check, never on the banner text. The literals are pinned
across `watch/internal/babysit/discussion.go`, the address-review procedures
and this doc by `flow/tests/review-receipt-contract.test.sh`.

## Why every issue comment gets a marker (defense in depth)

This is defense in depth, not a fix for a reproducible bug today.
Answer-detection treats *"positioned after the anchor + no `<!-- cenci-`
marker + non-bot author + write permission"* as the human's answer
(`skills/implement/phases/phase-1-plan.md`'s `## Resume From Draft` step 2).
flow's marker-less comments did not previously collide with this rule only
by ordering happening to save them — while a ticket sits `awaiting-input`
the flow session has stopped, so the
only comments still arriving are `watch`'s, which are all marked already.
That safety was incidental, not structural: any future flow comment posted
on a ticket after its anchor, under the operator's own account, would
satisfy every clause of the human-answer test. Marking every flow-posted
issue comment makes the invariant enforced rather than emergent, and the
marker doubles as the machine-readable half of the attribution banner.

## Other `<!-- cenci-*` markers under `flow/skills/`

Two other hidden-HTML-comment markers already exist under `flow/skills/`,
predating this ticket and unrelated to the comment-attribution banner
convention above — recorded here only so this doc stays the complete,
sync-checked enumeration of every `<!-- cenci-<kind> -->`-shaped marker in
the tree, not because either one carries an attribution banner:

| Kind | File / call site | Marker | What it actually is |
|---|---|---|---|
| `maintain` | `skills/maintain/scripts/check.sh` | `<!-- cenci-maintain:<id>:start -->` / `<!-- cenci-maintain:<id>:end -->` | A paired start/end marker delimiting an auto-generated section of `flow/README.md` (e.g. the docs-nav block) — not a GitHub comment at all. |
| `refine-create` | `skills/refine/scripts/ensure-issue.sh` | `<!-- cenci-refine-create:<nonce> -->` | The pre-existing issue-creation dedup marker `/cenci:refine` embeds in a newly created child/companion issue's **body** (never a comment), so a resumed refine session can recover the same issue by nonce instead of re-POSTing. |

## PR comments: banner only, no marker

**Precedence (#979):** the `review-receipt` comment above is the one sanctioned
PR-thread marker. Where this section says a PR comment carries "no marker",
that holds for every PR-thread call site *except* the review receipt, and the
receipt exception takes precedence for that comment only: `cenci babysit` reads
`issues/<pr>/comments` and does consume `<!-- cenci-review-receipt:<32-hex> -->`
(after stripping blockquote lines). The inline replies and general PR comments
below stay marker-less, and no other kind may borrow the exception.

Four call sites post to a **PR** thread rather than the ticket's issue
thread — `skills/review/SKILL.md`'s Phase 4 report,
`skills/address-review/SKILL.md`'s general PR comment and inline
thread-reply template, and `watch`'s post-merge automerge attribution
comment (`watch/internal/babysit/attribution.go`, #1049). All four carry the
attribution banner but no `<!-- cenci-<kind> -->` marker: this covers inline
review-thread replies as well as general PR comments, so the banner-only
rule reads as universal across both PR posting paths. The marker invariant
this doc documents is issue-thread-scoped: `classifyComments`
(`watch/internal/dispatch/resume.go`) only ever scans
`repos/<owner>/<repo>/issues/<number>/comments` on the ticket itself, never a
PR's own comment thread, so a marker on a PR comment would never be read by
any consumer — it would be inert weight with no compensating benefit.

The automerge comment is the first PR-thread call site outside `flow/skills/`.
It follows this doc's banner convention rather than `watch`'s own
`cenciMarkerPrefix` convention precisely because it posts to a PR thread,
where the marker half of `watch`'s convention has no consumer either. Its
banner names the supervisor rather than a skill, since no `/cenci:<skill>`
invocation produced it:

```markdown
> 🤖 **cenci** — merged automatically by `cenci babysit` (automerge policy). No human approved this merge.
```

It is also the one call site that states the not-a-trust-signal rule in the
comment body itself. Every other banner is read by a human already in the loop;
this one is read by someone auditing a merge that happened with no human in the
loop at all, which is exactly the reader most likely to mistake a public,
forgeable banner for proof of who merged.
