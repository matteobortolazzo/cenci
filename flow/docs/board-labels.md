# Board labels

The board lifecycle labels have one home: the `## Labels` table below. It holds each label's
color, description and applier. Skills that create a label read this doc (as "the plugin's
`docs/board-labels.md`") instead of carrying their own table.

## Ensure-then-add procedure

`gh issue edit --add-label` fails when the label does not exist in the repository, so every
path that adds a label follows the same ensure-then-add rule:

1. Ensure the label exists with the color and description from the table, creating it only when
   it is missing: `gh label create "<name>" --repo <owner>/<repo> --color "<color>"
   --description "<description>"`. Never modify or recolor a label that already exists.
2. Add the label with `gh issue edit`.

`/cenci:configure` step 3c (in `skills/configure/phases/guidance-settings.md`) runs step 1 for the whole set up front (`gh label list` once, then one
`gh label create` per missing label). The skills that add a label later repeat step 1 for that one
label just before adding it, so a repository configured before a label was introduced still
works.

The inline `gh label create "<name>" … --color "<color>" --description "<description>"` commands
in the skills (markdown and shell) stay where they are: they are exact, allow-listed commands that
run without an extra read. `flow/tests/board-labels-drift-contract.test.sh` keeps every such
literal identical to its row here, so a change to a color or description is made in this table
first and the test then points at every literal that must follow.

## Labels

| Label | Color | Description | Applied by |
|---|---|---|---|
| `Working` | `FBCA04` | Actively being refined or implemented | refine (after questions are resolved) / implement (at start) |
| `Refined` | `0E8A16` | Ready for implementation | refine |
| `Planned` | `1D76DB` | Plan on disk, ready to pick up | implement Phase 1 (plan persisted) |
| `In Review` | `A2EEEF` | PR open, under review / CI running | implement Phase 9 (at PR-open) |
| `Implemented` | `6F42C1` | PR merged — done | babysit (on PR merge) |
| `Input Needed` | `D4C5F9` | Planner escalated a question — answer on the ticket to auto-resume | implement's unattended lean-mode escalation path and Phase 6 + 7 review-stage stop and Phase 9 publish-stop and unattended gate stop (`cenci pipeline label --transition input-needed`) |
| `Followup` | `C5DEF5` | Deferred/out-of-scope item captured from a session — triage before working | implement Phase 9 / address-review |
| `Browser` | `BFD4F2` | Implementation needs interactive browser access (Playwright CLI) | refine |
| `ui:visual-check` | `FEF2C0` | Visual/layout change — verify in a browser before merge | refine |
| `automerge:ok` | `006B75` | Repository policy granted hands-off merge at refinement — babysit may merge this PR without review | refine (per-ticket grant under `refinement.automerge: "eligible"`) |
| `dispatch-failed` | `b60205` | cenci: dispatched work failed after exhausting its retry budget | cenci dispatch reconciler |
| `plan-invalid` | `d93f0b` | cenci: ticket is Planned but has no parseable plan file | cenci dispatch reconciler |
| `reconcile-stuck` | `5319e7` | cenci: reconciliation itself is stuck (apply-retry budget exhausted) | cenci dispatch reconciler |

`Refined`, `Planned`, `Working`, `In Review` and `Implemented` are the board columns of the
`New → Refined → Planned → Working → In Review → Implemented` lifecycle. A ticket judged
trivial by implement's Trivial-Ticket Triage still transits through `Planned`: same labels, no
new label state, just collapsed into one session instead of a stop-and-relaunch between
`Planned` and `Working`. The other rows are orthogonal markers, never part of that chain:

- `Followup` is a capture-queue marker, never release-blocking; it is removed when the item is
  triaged out of the queue (see `docs/followup-triage.md`).
- `Browser`, `ui:visual-check` and `automerge:ok` are refine-applied markers.
  `automerge:ok` in particular is a per-ticket grant made after eligibility checks and is never
  inherited by split children or followups.
- `Input Needed` marks a ticket waiting for an answer; it is removed (swapping back to `Working`)
  when the ticket resumes. A Phase 6 + 7 review-stop is the exception to the description's
  "auto-resume": dispatch does not resume it, and a human re-runs `/cenci:implement <id>` from
  an attended session.
  A Phase 9 publish-stop, like a review-stop, is not resumed by dispatch.
  An unattended gate stop is not resumed by dispatch either, and a trusted one ends auto-resume of an escalation. Watch keeps `Input Needed` on a gate stop taken at stage `waiting_for_plan_approval` or later, and on an earlier one whose plan dispatch would launch. Otherwise the plan heal can restore `Planned`, and dispatch holds the plan for its authorization: a stale plan needs a matching non-held authorization before dispatch re-plans it (#2081). A resumed draft whose stop comment was not posted keeps `Working` instead of `Input Needed`.
- `dispatch-failed`, `plan-invalid` and `reconcile-stuck` are applied by the dispatch reconciler,
  not by refine or implement.
- When a new unattended stop sets `Input Needed` (#2031), check it against every dispatch resume and heal path before it ships: the `Input Needed` resume, heals A, B and C in `watch/docs/dispatch-reconcile.md`, and the gate-stop end of auto-resume. Heal B can lift a stop only while the recorded stage is earlier than `waiting_for_plan_approval` (or none is recorded) and dispatch would not launch the plan: if the plan still reads `status: planned`, it then removes `Input Needed` and restores `Planned`. Check what dispatch does next with every gate that can stop that early, and check that a gate a resumed draft re-enters cannot loop, an unposted comment included.

## How existence is ensured

The labels reach the repository by one of three routes. All three write the color and
description from the table above.

1. **Skill-level fallback** — `gh label create … || true` in the skill, just before adding the
   label, with the table's color and description. refine ensures `Working`, `Refined`, `Browser`,
   `ui:visual-check` and `automerge:ok`. The close skill's `close-parent.sh` does the same for
   `Implemented` when it closes a split parent.
2. **CLI self-heal** — `cenci pipeline label` creates the label through the Go `ghLabelCreate`
   when it applies a transition, passing the table's `--color` and `--description` through
   `ghLabelCreate`'s extra arguments. This covers implement's `Working`, `Planned` and
   `In Review`, plus `Input Needed`. It is not a skill-level `|| true` fallback: a create
   failure other than "already exists" is returned as an error.
3. **Reconciler self-heal** — the dispatch reconciler's `GHMutator.EnsureLabels` creates
   `dispatch-failed`, `plan-invalid` and `reconcile-stuck` with the table's values
   (`managedLabelSpecs`). Babysit's Go code self-heals `Implemented` and `In Review` with the
   table's values, and `cenci pipeline followup` self-heals `Followup` with the table's color
   and description before it creates a ticket (so implement Phase 9 and address-review carry no
   `Followup` `gh label create` of their own).

Every route is create-only: a label that already exists is never edited or recolored.
`/cenci:configure` step 3c (in `skills/configure/phases/guidance-settings.md`) additionally creates every missing label up front with the table's
color and description, so a board that skips it is not blocked: the routes above heal the label
when it is first needed, with the same color and description.

`flow/tests/board-labels-drift-contract.test.sh` covers the markdown skills and the shell
appliers under `flow/skills/` (for example `close/scripts/close-parent.sh`): any `gh label create
"<name>"` literal in a `*.md` or `*.sh` there is checked against the table. The Go appliers
(`watch/internal/babysit`, `watch/internal/pipeline` and `watch/internal/dispatch`) are outside
that scan; their own exact-argument Go tests pin each color and description, so a change to a
table row must be made in those Go sites and tests as well.
