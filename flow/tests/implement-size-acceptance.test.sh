#!/usr/bin/env bash
# Procedure contracts plus a real pr-size invocation against a local diff.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || exit 2
python3 - "$FLOW_DIR" <<'PY'
import pathlib
import subprocess
import sys
import tempfile
import tomllib

flow = pathlib.Path(sys.argv[1])
failures = []

def require(path, needles, case):
    text = (flow / path).read_text()
    for needle in needles:
        if needle not in text:
            failures.append(f'{case}: {path} missing {needle!r}')

def require_branch(path, start, end, needles, case):
    text = (flow / path).read_text()
    try:
        branch = text.split(start, 1)[1].split(end, 1)[0]
    except IndexError:
        failures.append(f'{case}: {path} missing branch {start!r}')
        return
    for needle in needles:
        if needle not in branch:
            failures.append(f'{case}: {path} branch {start!r} missing {needle!r}')

phase = 'skills/implement/phases/phase-1-plan.md'
codex = 'skills/implement/codex.md'
# #1709: the one within-bound reuse rule lives in docs/ticket-sizing.md; every
# other site cites it by this marker (the owner's lead carries a trailing period).
REUSE_REF = '**Reuse within the accepted bound**'
for path in (phase, codex):
    require(path, ['### Accepted M-to-L correction', 'Accept corrected L — keep the original scope',
                   'unchanged original-M scope', 'omitted required work',
                   'full founder read', 'at least two delegated lanes',
                   'never inferred from unattended execution',
                   '### Size Acceptance', 'Original size: M', 'Accepted size: L',
                   'Target:', 'Scope:', 'Supported estimate:', 'Human approval:',
                   'stale or mismatched acceptance',
                   'original M estimate', REUSE_REF],
            'explicit corrected-size decision and durable binding')
    require(path, ['Beyond L', 'unsupported evidence', 'unrequested expansion',
                   'single-lane L', 'no Proceed option'], 'hard-stop boundaries')
    require(path, ['slash-command invocation is unavailable', 'execute the procedure inline',
                   'one self-contained, copyable', 'without a second request',
                   'sibling', 'dependencies', 'Q&A', 'partial-write'],
            'actual recovery dispatch and immediate complete fallback')
    require(path, ['Release the stopped implementation issue',
                   'gh issue edit <sourceId> --repo <owner>/<repo> --remove-label Working',
                   'original child', 'preserve the assignee and all other labels',
                   'retry the failed step once', 'already absent',
                   'Refine now and Stop', 'Input Needed',
                   'never in explicit Plan mode', 'never on Proceed'],
            'stopped implementation releases Working without collateral changes')

require(phase, ['**Sizing decision on draft resume.**',
                'answer to the synthesized lean sizing question',
                'before step 6', 're-escalate',
                'never silently persist an unaccepted correction'],
        'authorized lean answer cannot bypass the size gate')
require(phase, ['**Saved acceptance reuse.**',
                'Do not ask the same sizing question again',
                'does not approve the implementation plan'], 'reuse stays narrow')
require('agents/planner.md', ['### Size Acceptance', 'eligible original-M correction',
                            'never manufacture human acceptance',
                            'Original ticket bound:', 'Effective accepted bound:'],
        'planner emits honest old and effective comparisons')

# Refinement calls the same role for evidence, not implementation planning.
# Both role instructions must select that bounded mode before their ordinary
# full-plan output contract, and both callers must actually request it.
planner = (flow / 'agents/planner.md').read_text()
inventory_heading = '## Refinement inventory mode'
if inventory_heading not in planner or planner.index(inventory_heading) > planner.index('## Before Planning'):
    failures.append('planner inventory-mode dispatch must precede Before Planning')
require_branch('agents/planner.md', inventory_heading, '## Before Planning',
               ['independent sizing inventory', 'read-only', '### Sizing Evidence',
                'registration and guard paths', 'generated assets', 'lockfiles',
                'tests, fixtures and docs', 'count unique paths once',
                'supported upper estimates', 'uncertainty',
                'Do not produce an implementation plan', 'do not ask questions',
                'never infer approval', 'Return after the inventory'],
               'planner bounded refinement mode overrides normal planning')
require('templates/codex/agent-roles/planner.toml',
        ['independent sizing inventory', 'read-only inventory mode takes precedence',
         'registration and guard paths', 'generated assets', 'lockfiles',
         'tests, fixtures and docs', 'count unique paths once',
         'supported upper estimates', 'uncertainty',
         'Do not produce an implementation plan', 'do not ask questions',
         'never infer approval', 'Return after the inventory'],
        'portable planner role preserves the same inventory-only contract')
template_planner = tomllib.loads((flow / 'templates/codex/agent-roles/planner.toml').read_text())
installed_planner = tomllib.loads((flow.parent / '.codex/agents/planner.toml').read_text())
if installed_planner['developer_instructions'] != template_planner['developer_instructions']:
    failures.append('tracked installed planner instructions must match the current portable role template')
for caller in ['skills/refine/SKILL.md', 'skills/refine/codex.md']:
    text = (flow / caller).read_text().lower()
    for needle in ['independent sizing inventory', '`planner`', 'refinement inventory mode',
                   'complete independent path/budget inventory', 'ignore extra sections',
                   'without configure']:
        if needle not in text:
            failures.append(f'{caller}: inventory role/caller compatibility missing {needle!r}')
require('skills/implement/phases/phase-3-test-red.md',
        ['### Size Acceptance', REUSE_REF,
         'full founder read'], 'apply-time acceptance validation')
require('skills/implement/phases/phase-9-pr.md',
        ['### Size Acceptance', 'original M estimate', 'full founder read',
         'original M with confirmed L requires a valid acceptance record',
         '--ticket L cannot bypass'],
        'PR carries decision and review requirement')
require_branch('skills/implement/phases/phase-3-test-red.md',
               'A lane larger than M, or a single-lane L,', '\n\n',
               ['Release the stopped implementation issue', 'source issue', 'explicit Plan mode', 'ticketless'],
               'over-M/single-lane preflight branch releases source Working')
require_branch('skills/implement/phases/phase-3-test-red.md',
               '**Structural re-check', '\n\n',
               ['Release the stopped implementation issue'],
               'structural over-M/single-lane branch retains cleanup')
require_branch(codex, 'second resume, is reported to the root as a split signal',
               'In ticket mode, `/plan`',
               ['Release the stopped implementation issue', 'original child', 'explicit Plan mode', 'ticketless'],
               'Codex context-budget branch releases source Working')
require('skills/implement/SKILL.md', ['Accepted M-to-L correction', 'Size Acceptance'],
        'router names corrected-size branch')

# --- #1638: an unattended sizing stop never lets a reply start refinement ----
# Whitespace-normalised slices so hard-wrapped docs and single-line prose
# match alike. Every slice is bounded by a start and an end marker that must
# both exist, in order; a missing marker is a failure, never a silent widening.
def squash(text):
    return ' '.join(text.split())

def squashed_text(path):
    return squash((flow / path).read_text())

def ws_slice(path, start, end, case):
    text = squashed_text(path)
    begin = text.find(squash(start))
    if begin < 0:
        failures.append(f'{case}: {path} missing slice start {start!r}')
        return None
    if end is None:
        return text[begin:]
    stop = text.find(squash(end), begin + len(squash(start)))
    if stop < 0:
        failures.append(f'{case}: {path} missing slice end {end!r} after {start!r}')
        return None
    return text[begin:stop]

def ws_require(piece, path, needles, case):
    if piece is None:
        return
    for needle in needles:
        if squash(needle) not in piece:
            failures.append(f'{case}: {path} slice missing {needle!r}')

def ws_lacks(piece, path, needles, case):
    if piece is None:
        return
    for needle in needles:
        if squash(needle) in piece:
            failures.append(f'{case}: {path} slice must not contain {needle!r}')

# Self-check: the slicer fails closed on a missing or misordered marker.
for probe_args in [
        ('skills/implement/codex.md', 'no such start marker 1638', None, 'self-check missing start'),
        ('skills/implement/codex.md', '## Interactive planning and apply', '## Dispatched plan-only',
         'self-check end before start')]:
    before = len(failures)
    probe_result = ws_slice(*probe_args)
    recorded = len(failures) - before
    del failures[before:]  # the probe's own failure record is the expected proof, not a real failure
    if probe_result is not None or recorded != 1:
        failures.append(f'{probe_args[3]}: ws_slice must return None and record exactly one failure')

CANON = ('No ticket reply routes a resumed implement run into Same-session sizing recovery '
         'or any refine procedure, whatever `refinement.autonomy` says.')
canon_surfaces = [
    (phase, '**Sizing decision on draft resume.**', '**Recovery**: a delegation failure',
     'phase-1 Sizing decision on draft resume'),
    ('skills/implement/SKILL.md', '- **Answered** —', '- **Not answered** —',
     'SKILL.md awaiting-input Answered branch'),
    (codex, '## Dispatched plan-only', '## Interactive planning and apply',
     'codex.md detached lane'),
    ('docs/ticket-sizing.md', '### Sizing recovery packet', '## Split children are presumed sized',
     'ticket-sizing Sizing recovery packet'),
    ('../docs/autonomous-loop.md', '## What still stops the machine', '## Reading a decision',
     'autonomous-loop What still stops the machine'),
]
for path, start, end, case in canon_surfaces:
    ws_require(ws_slice(path, start, end, case), path, [CANON], f'canonical no-reply-refinement sentence: {case}')

# The stale clauses that let a reply enter refinement or leave the draft waiting are gone.
ws_lacks(ws_slice(phase, '**Sizing decision on draft resume.**', '**Recovery**: a delegation failure', 'stale clauses'),
         phase,
         ['A valid answer selecting Refine now enters **Same-session sizing recovery**',
          'Stop leaves the draft waiting and returns the complete packet'],
         'sizing decision on draft resume drops the reply-driven refinement and Stop clauses')

# Sizing-draft reply routing, per reply kind (phase-1 Resume From Draft, before the completeness check).
routing = ws_slice(phase, '**Sizing-draft reply routing', '**Completeness check — re-escalate, never guess.**',
                   'sizing-draft reply routing')
ws_require(routing, phase, [
    'whose `## Open Questions` holds the Split Gate\'s synthesized sizing question or the parked notice',
    CANON,
    'attended resumes included',
], 'routing: detection and scope')
ws_require(routing, phase, [
    '`Proceed as a single PR` (only where offered) and a verified `Accept corrected L — keep the original scope` finalize the plan as before',
], 'routing: Proceed and Accept finalize')
# Stop, a refine request, a legacy Refine now answer and free text each go to the check.
every_other = None
if routing is not None:
    lead = routing.find('Every other authorized reply')
    tail = routing.find('runs the **re-refinement check**', lead if lead >= 0 else 0)
    if lead < 0 or tail < 0:
        failures.append('routing: every other authorized reply must run the **re-refinement check**')
    else:
        every_other = routing[lead:tail]
for kind in ['`Stop`', 'a request to refine', 'a legacy `Refine now` answer', 'free text']:
    if every_other is not None and kind not in every_other:
        failures.append(f'routing: reply kind {kind!r} must be listed among the replies that run the re-refinement check')
ws_require(routing, phase, [
    'the most recent `Refined` `LabeledEvent` `createdAt` is later than the anchor comment\'s `created_at`',
    'a failed, empty or non-timestamp read means not re-refined',
], 'routing: re-refinement check definition')
ws_require(routing, phase, [
    'plan-check <id> --replan-requested',
    'returns `replan`',
    'same `artifacts[0]`',
    'empty `pipeline.worktreePath`',
    'never `pipeline reset`',
    'move the stale draft aside with one `mv`',
    '.plans/.<id>-<slug>.superseded-<session-uuid>.md',
    'planCheckDecision = replan',
    'clear `resumeFromDraft`',
    'continue at `## Planner Delegation`',
    'a failure before the `mv` takes the parked re-post route',
], 'routing: check passes -> replan-requested plus move-aside')
ws_require(routing, phase, [
    'freshly minted nonce and a new anchor comment ID',
    'Re-escalate through step 3\'s re-escalation sub-steps',
    'the persist-the-nonce write also replaces',
    'replaces `## Open Questions` with the parked notice',
    'keeps the draft, `planCommitSha`, `stalenessPaths` and recorded answers',
    'then end at `Input Needed`',
    'never re-plans and never restores `Input Needed` on the old anchor',
    'the new anchor comment ID is above the reply\'s comment ID, so dispatch never relaunches twice on the same reply',
], 'routing: check fails or unreadable -> parked re-post and Input Needed')

# The two supporting edits: the Plan-only preflight carve-out and path reuse on persist.
ws_require(ws_slice(phase, '## Plan-only preflight', '## Plan-only handoff', 'plan-only preflight'), phase, [
    'exactly one `plan-check <id> --replan-requested`',
    'sizing-draft reply routing',
    'never `pipeline reset`',
], 'plan-only preflight carve-out for the verified sizing-draft replan')
ws_require(ws_slice(phase, '## Persist the Plan', None, 'persist path reuse'), phase, [
    'a sizing-draft replan reuses the original `.plans/<id>-<slug>.md` path',
], 'persist reuses the draft path on a sizing-draft replan')

# Codex detached lane: same routing, by reference to the shared procedure.
ws_require(ws_slice(codex, '## Dispatched plan-only', '## Interactive planning and apply', 'codex routing'), codex, [
    'Sizing-draft reply routing',
    're-refinement check',
    '--replan-requested',
    'parked notice',
], 'codex detached lane carries the sizing-draft resume routing')
ws_require(ws_slice('skills/implement/SKILL.md', '- **Answered** —', '- **Not answered** —', 'SKILL routing pointer'),
           'skills/implement/SKILL.md', ['Sizing-draft reply routing'],
           'SKILL.md Answered branch points at the sizing-draft routing')

# --- #1709: reuse an accepted size while re-measured work stays in its bound ----
# The rule is stated once, in docs/ticket-sizing.md. Every other site cites it by
# REUSE_REF. The reuse decision is prose run by the model, so the rule's
# conditions and its worked-example rows are pinned inside the owner section.
SIZING_DOC = 'docs/ticket-sizing.md'
RULE_LEAD = '**Reuse within the accepted bound.**'
RULE_CANON = ('A recorded `### Size Acceptance` is reused without a new sizing question '
              'while the re-measured work stays inside the accepted bound.')
owner = ws_slice(SIZING_DOC, '## Accepted M-to-L estimate correction', '### Sizing recovery packet',
                 'reuse rule owner section')
ws_require(owner, SIZING_DOC, [RULE_LEAD], 'reuse rule lives in the accepted-correction section')
rule = ws_slice(SIZING_DOC, RULE_LEAD, '### Sizing recovery packet', 'reuse rule paragraph')
ws_require(rule, SIZING_DOC, [RULE_CANON], 'P10 canonical rule sentence')
ws_require(rule, SIZING_DOC, [
    'the same target and the same `Scope:` snapshot',
    'every re-measured hand-written total is at or below 60 files and 5,000 changed lines',
    'every re-measured generated total is within the fixed generated ceiling',
    'no lane or project is added',
    'A project is a top-level project directory touched by the re-measured plan but not by the accepted `Supported estimate:`',
], 'P10/P11 reuse conditions')
ws_require(rule, SIZING_DOC, [
    'An added or removed requirement voids reuse',
    'A failed condition voids reuse and falls through to the existing sizing question or stop path unchanged',
], 'P11 failed condition falls through')
# An unevaluable condition fails closed: it counts as failed, right after the
# failed-condition sentence, and takes the same sizing-question or stop path.
ws_require(rule, SIZING_DOC, [
    'A failed condition voids reuse and falls through to the existing sizing question or stop path unchanged. '
    'A condition that cannot be evaluated counts as failed',
    'a missing or unparseable re-measured total',
    'a missing or unparseable `Scope:`, `Supported estimate:` or `Lanes:` snapshot',
    'an unreadable provenance source',
    'falls through to the existing sizing question or stop path',
], 'unevaluable reuse condition counts as failed')
ws_require(rule, SIZING_DOC, [
    'Re-verify the `Human approval:` provenance first',
    'a reuse never substitutes for provenance',
], 'P27 provenance is checked before reuse')
ws_require(rule, SIZING_DOC, [
    'a record whose approval fails re-verification is not reused whatever the totals. '
    'An unreadable, unavailable or inconclusive provenance re-verification counts as a failed re-verification',
], 'inconclusive provenance re-verification counts as failed')
ws_require(rule, SIZING_DOC, [
    'an existing lane may gain files only while every lane stays at most M with exclusive ownership',
    'otherwise Phase 3\'s Delegation Preflight re-check stops',
], 'P28 existing lane growth')
ws_require(rule, SIZING_DOC, [
    '`Re-measured estimate:`',
    '`Reuse: reused within accepted bound`',
    'are written only on reuse',
    '`Supported estimate:` stays the accepted snapshot',
    'A record without these lines stays valid',
], 'P12 reuse record lines')
ws_require(rule, SIZING_DOC, [
    'Only a planning-time `### Size Acceptance` is reusable',
    'an ordinary-L `Proceed as a single PR` answer is never reusable',
], 'P36 ordinary-L Proceed answers stay non-reusable')
ws_require(rule, SIZING_DOC, [
    'Work beyond L stays refused',
    'a size exception written only as ticket text stays refused',
], 'P34 beyond L and ticket-text exceptions stay refused')
# One row per worked example: P15 (55 to 59 reuses, 61 asks, changed Scope asks),
# P24 lower reuses, P25 exact 60/5,000 reuses, P26 generated overrun voids,
# P27 failed provenance is not reused, P28 lane growth, added lane asks.
ws_require(rule, SIZING_DOC, [
    '| 55 files accepted, 59 re-measured, same `Scope:` | Reuse |',
    '| Re-measured totals lower than the accepted totals | Reuse |',
    '| Exactly 60 files and 5,000 changed lines | Reuse |',
    '| 61 files | Ask the sizing question |',
    '| Generated total over the fixed generated ceiling, hand-written inside L | Void reuse; ask |',
    '| Changed `Scope:` snapshot | Ask the sizing question |',
    '| `Human approval:` fails re-verification, every total inside the bound | Not reused |',
    '| Existing lane gains files, every lane still at most M and exclusive | Reuse |',
    '| Existing lane grows above M | Phase 3 stops |',
    '| A lane or project added | Ask the sizing question |',
], 'P15/P24-P28 worked-example rows')
ws_lacks(owner, SIZING_DOC, [
    'Any later estimate must still fit the accepted evidence.',
    'Acceptance applies only to the same target, unchanged scope, supported estimate and lane ownership.',
    'A changed target, scope, estimate or ownership needs a fresh human decision.',
], 'the conflicting exact-match sentences are removed from the owner section')

# Stated once: the canonical sentence and lead exist only in the owner; the six
# restatement sites cite the marker and carry neither retired phrase.
owner_text = squashed_text(SIZING_DOC)
for needle in (RULE_CANON, RULE_LEAD):
    if owner_text.count(squash(needle)) != 1:
        failures.append(f'stated once: {SIZING_DOC} must hold {needle!r} exactly once, found {owner_text.count(squash(needle))}')
RETIRED_PHRASES = ['same target, scope, evidence, supported upper totals and lanes',
                   'reusable only while target, scope, evidence and lanes match',
                   # The other exact-match restatements the plan replaces (#979: every site).
                   'matching the target/scope/estimate/lanes',
                   'changed scope, estimate/evidence or lanes require a new decision',
                   'prior approval must match target, scope, supported estimate and ownership',
                   'original scope, evidence, supported upper totals, lanes and actual human approval']
reuse_sites = [phase, 'skills/implement/phases/phase-3-test-red.md', 'skills/implement/phases/phase-9-pr.md',
               codex, '../docs/autonomous-loop.md', 'README.md']
for path in reuse_sites:
    site_text = squashed_text(path)
    if squash(REUSE_REF) not in site_text:
        failures.append(f'reuse reference: {path} missing {REUSE_REF!r}')
    if squash(RULE_CANON) in site_text:
        failures.append(f'stated once: {path} must cite the rule, not restate its canonical sentence')
    for phrase in RETIRED_PHRASES:
        if squash(phrase) in site_text:
            failures.append(f'retired restatement: {path} must not contain {phrase!r}')
for phrase in RETIRED_PHRASES:
    if squash(phrase) in owner_text:
        failures.append(f'retired restatement: {SIZING_DOC} must not contain {phrase!r}')

# A failed or unevaluable reuse condition returns to planning read-only at the
# sites that cannot ask the sizing question (apply and PR time), like an invalid record.
ws_require(ws_slice('skills/implement/phases/phase-3-test-red.md', 'If the plan carries `### Size Acceptance`',
                    'This does not change the exclusive M-bounded lane checks below.', 'phase 3 reuse site'),
           'skills/implement/phases/phase-3-test-red.md', [
    'Missing, stale or malformed acceptance returns to planning read-only',
    'A failed or unevaluable reuse condition returns to planning read-only, the same as an invalid record',
    'An over-M lane keeps the split-signal handoff below (stop recommending `/cenci:refine`); the read-only return to '
    'planning covers only the other failed or unevaluable reuse conditions.',
], 'phase 3 failed or unevaluable reuse condition returns to planning')
ws_require(ws_slice('skills/implement/phases/phase-9-pr.md', '**Accepted corrected size.**',
                    'It still needs a full founder read', 'phase 9 reuse site'),
           'skills/implement/phases/phase-9-pr.md', [
    'An invalid record returns to planning; never silently compare it as accepted L.',
    'A failed or unevaluable reuse condition returns to planning, the same as an invalid record, '
    'because this phase cannot ask the sizing question',
    'A within-L diff uses the accepted L bound without requesting the same sizing decision again while every reuse condition holds',
], 'phase 9 failed or unevaluable reuse condition returns to planning')
ws_require(ws_slice(codex, 'Re-verify actual human provenance, then apply **Reuse within the accepted bound** on saved-plan reuse',
                    'References must locate full preserved snapshots', 'codex apply reuse site'),
           codex, [
    'a failed condition requires the sizing question or stop path as before',
    'A condition that cannot be evaluated counts as failed; at apply and PR creation a failed or unevaluable condition '
    'returns to planning read-only, the same as an invalid record',
], 'codex apply failed or unevaluable reuse condition returns to planning')
ws_require(ws_slice(codex, 'Before PR creation, require a valid `### Size Acceptance`',
                    'The script uses confirmed L as the effective comparison', 'codex PR reuse site'),
           codex, [
    'A failed or unevaluable reuse condition returns to planning, the same as an invalid record',
], 'codex PR failed or unevaluable reuse condition returns to planning')

# Ordering: provenance, target and `Scope:` are checked before measuring; totals, the
# generated ceiling and lane/project conditions only after the size script reports; the
# return to planning follows the measurement and still covers the earlier checks.
def ws_ordered(piece, path, needles, case):
    if piece is None:
        return
    positions = [piece.find(squash(needle)) for needle in needles]
    if -1 in positions:
        for needle, pos in zip(needles, positions):
            if pos < 0:
                failures.append(f'{case}: {path} slice missing {needle!r}')
    elif positions != sorted(positions) or len(set(positions)) != len(positions):
        failures.append(f'{case}: {path} clauses out of order: {needles!r}')

ws_ordered(ws_slice('skills/implement/phases/phase-9-pr.md', '**Accepted corrected size.**',
                    'It still needs a full founder read', 'phase 9 reuse ordering slice'),
           'skills/implement/phases/phase-9-pr.md', [
    'Before measuring, re-verify any `### Size Acceptance`\'s actual human approval first, then check the current target and `Scope:`',
    'After `pr-size.sh` reports, evaluate the re-measured totals, the generated ceiling and the lane/project conditions against its output',
    'A failed or unevaluable reuse condition returns to planning',
    'including the earlier provenance, target and `Scope:` checks',
], 'phase 9 reuse conditions are evaluated in measurement order')
ws_ordered(ws_slice(codex, 'Before PR creation, require a valid `### Size Acceptance`',
                    'The script uses confirmed L as the effective comparison', 'codex PR reuse ordering slice'),
           codex, [
    'Before measuring, re-verify any `### Size Acceptance`\'s human approval, then check the target and `Scope:`',
    'After the size script reports, evaluate the re-measured totals, the generated ceiling and the lane/project conditions against its output',
    'A failed or unevaluable reuse condition returns to planning',
    'including the earlier provenance, target and `Scope:` checks',
], 'codex PR reuse conditions are evaluated in measurement order')

# P12: the plan's record template and the PR's `## Size` carry the reuse lines.
for path in (phase, codex, 'skills/implement/phases/phase-9-pr.md'):
    site_text = squashed_text(path)
    for needle in ('Re-measured estimate:', 'Reuse: reused within accepted bound'):
        if needle not in site_text:
            failures.append(f'P12 reuse lines: {path} missing {needle!r}')

# Original details may precede the confirmed size. Prefer Implementation Plan;
# a missing confirmed estimate must not silently read the original ticket size.
with tempfile.TemporaryDirectory(prefix='cenci-size-acceptance-') as tmp:
    root = pathlib.Path(tmp)
    def git(*args):
        return subprocess.run(['git', '-C', str(root), *args], check=True,
                              capture_output=True, text=True).stdout.strip()
    git('init', '-q')
    git('config', 'user.name', 'Sizing fixture')
    git('config', 'user.email', 'sizing@example.invalid')
    (root / 'change.txt').write_text('base\n')
    git('add', 'change.txt')
    git('commit', '-qm', 'base')
    base = git('rev-parse', 'HEAD')
    (root / 'change.txt').write_text('base\n' + 'changed\n' * 2100)
    git('add', 'change.txt')
    git('commit', '-qm', 'L diff')
    cases = [
        ('accepted', '## Ticket Details\n### Size Estimate: M\noriginal\n'
         '## Implementation Plan\n### Size Estimate: L\nconfirmed\n'
         '### Size Acceptance\nTarget: owner/repo#1\nOriginal size: M\nAccepted size: L\n'
         'Scope: unchanged criteria\nSupported estimate: 1 file; 2100 lines; evidence snapshot\n'
         'Lanes: two exclusive M lanes\nReason to retain one PR: same slice\n'
         'Review: full founder read; no automerge\nHuman approval: explicit user turn 3\n', 'L', 'none'),
        ('legacy', '### Size Estimate: M\nlegacy\n', 'M', 'above'),
        ('missing-confirmed', '## Ticket Details\n### Size Estimate: M\noriginal\n'
         '## Implementation Plan\n### Summary\nmissing\n', 'unknown', 'unknown'),
        ('fenced', '## Ticket Details\n### Size Estimate: L\noriginal\n'
         '## Implementation Plan\n```markdown\n### Size Estimate: S\n```\n'
         '### Size Estimate: L\nconfirmed\n', 'L', 'none'),
    ]
    for name, plan, ticket, mismatch in cases:
        path = root / f'{name}.md'
        path.write_text(plan)
        result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                                 str(root), base, '--plan', str(path)],
                                capture_output=True, text=True)
        expected = f'size=L ticket={ticket} mismatch={mismatch}'
        if result.returncode or expected not in result.stdout:
            failures.append(f'PR confirmed size {name}: expected {expected!r}, got {result.stdout!r} {result.stderr!r}')
        if name == 'accepted' and ('vs accepted L (original ticket M)' not in result.stdout
                                   or 'full founder read required before merge; no automerge' not in result.stdout):
            failures.append('accepted correction must preserve original M and full L review in actual PR output')

    accepted_plan = cases[0][1]
    path = root / 'accepted-override.md'
    path.write_text(accepted_plan)
    result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                             str(root), base, '--plan', str(path), '--ticket', 'L'],
                            capture_output=True, text=True)
    if result.returncode or 'vs accepted L (original ticket M)' not in result.stdout or 'accepted=true' not in result.stdout:
        failures.append(f'explicit matching override must retain accepted-size audit/review output: {result!r}')
    result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                             str(root), base, '--plan', str(path), '--ticket', 'M'],
                            capture_output=True, text=True)
    if result.returncode != 2 or 'conflicts with the plan Size Acceptance' not in result.stderr or result.stdout:
        failures.append(f'conflicting override must not discard acceptance: {result!r}')
    # Real bundles fence attacker-controlled Ticket Details with a delimiter
    # longer than any body fence. Its headings never become plan sections.
    fenced_original = accepted_plan.replace('## Ticket Details\n### Size Estimate: M\noriginal\n',
        '## Ticket Details\n````text\n## Description\noriginal\n'
        '### Size Estimate: M\n```text\n## Implementation Plan\n'
        '### Size Estimate: S\n```\n````\n')
    path = root / 'fenced-original.md'
    path.write_text(fenced_original)
    result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                             str(root), base, '--plan', str(path)],
                            capture_output=True, text=True)
    if result.returncode or 'size=L ticket=L mismatch=none' not in result.stdout or 'vs accepted L (original ticket M)' not in result.stdout:
        failures.append(f'real fenced Ticket Details must preserve original M without accepting embedded plan headings: {result!r}')
    for name, malformed in [
        ('missing-human', accepted_plan.replace('Human approval: explicit user turn 3\n', '')),
        ('empty-human', accepted_plan.replace('Human approval: explicit user turn 3', 'Human approval:   ')),
        ('missing-original', accepted_plan.replace('## Ticket Details\n### Size Estimate: M\noriginal\n', '')),
        ('wrong-confirmed', accepted_plan.replace('### Size Estimate: L', '### Size Estimate: M')),
        ('duplicate-acceptance', accepted_plan + '\n### Size Acceptance\nHuman approval: ambiguous duplicate\n'),
        ('duplicate-human', accepted_plan + 'Human approval: conflicting second claim\n'),
        ('conflicting-size', accepted_plan + 'Accepted size: M\n'),
    ]:
        path = root / f'{name}.md'
        path.write_text(malformed)
        for override in [[], ['--ticket', 'L']]:
            result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                                     str(root), base, '--plan', str(path), *override],
                                    capture_output=True, text=True)
            if result.returncode != 2 or 'incomplete or inconsistent' not in result.stderr or result.stdout:
                failures.append(f'malformed acceptance {name} {override!r} must fail closed, got {result!r}')

    # A confirmed L alone is not approval of an original-M correction. Check
    # both plan orders/fencing and the CLI override so neither is an escape.
    no_acceptance = accepted_plan.split('### Size Acceptance\n', 1)[0]
    fenced_no_acceptance = fenced_original.split('### Size Acceptance\n', 1)[0]
    for name, unsafe_plan in [('missing-acceptance', no_acceptance),
                              ('fenced-missing-acceptance', fenced_no_acceptance),
                              ('override-only', no_acceptance.replace('### Size Estimate: L', '### Size Estimate: M'))]:
        path = root / f'{name}.md'
        path.write_text(unsafe_plan)
        overrides = [[], ['--ticket', 'L']] if name != 'override-only' else [['--ticket', 'L']]
        for override in overrides:
            result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                                     str(root), base, '--plan', str(path), *override],
                                    capture_output=True, text=True)
            if result.returncode != 2 or 'Size Acceptance' not in result.stderr or result.stdout:
                failures.append(f'unaccepted original-M correction {name} {override!r} must fail closed, got {result!r}')

    # Existing --ticket behavior remains available for unrelated legacy plans
    # that have no original-M baseline or corrected-size acceptance record.
    path = root / 'legacy-override.md'
    path.write_text('## Implementation Plan\n### Size Estimate: M\nlegacy\n')
    result = subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                             str(root), base, '--plan', str(path), '--ticket', 'L'],
                            capture_output=True, text=True)
    if result.returncode or 'size=L ticket=L mismatch=none' not in result.stdout:
        failures.append(f'unrelated legacy explicit size override regressed: {result!r}')

# Exercise the actual measured L/beyond-L boundaries with original-M acceptance
# records. These are diff/reporting checks; models still validate the scope and
# human provenance in the procedure, not in this measurement script.
def measure_boundary(count, total, plan_text):
    """Run pr-size.sh on a fresh repo whose diff is `count` files and `total` lines."""
    global root
    with tempfile.TemporaryDirectory(prefix='cenci-size-boundary-') as tmp:
        root = pathlib.Path(tmp)
        git('init', '-q')
        git('config', 'user.name', 'Sizing fixture')
        git('config', 'user.email', 'sizing@example.invalid')
        (root / 'base.txt').write_text('base\n')
        git('add', 'base.txt')
        git('commit', '-qm', 'base')
        base = git('rev-parse', 'HEAD')
        for number in range(count):
            lines = total // count + (number < total % count)
            (root / f'change-{number}.txt').write_text('changed\n' * lines)
        git('add', '.')
        git('commit', '-qm', 'sizing boundary')
        path = root / 'plan.md'
        path.write_text(plan_text)
        return subprocess.run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                               str(root), base, '--plan', str(path)],
                              capture_output=True, text=True)

for count, total, expected_size, mismatch in [(31, 2090, 'L', 'none'),
                                               (38, 2040, 'L', 'none'),
                                               (61, 2090, 'XL', 'beyond'),
                                               (38, 5001, 'XL', 'beyond')]:
    result = measure_boundary(count, total, accepted_plan)
    expected = f'files={count} lines={total} size={expected_size} ticket=L mismatch={mismatch}'
    if result.returncode or expected not in result.stdout:
        failures.append(f'measured boundary {count}/{total}: expected {expected!r}, got {result.stdout!r}')
    if mismatch == 'beyond' and 'it must be split; do not merge' not in result.stdout:
        failures.append(f'beyond-L {count}/{total} must remain a split stop after prior acceptance')

# #1709: a reused acceptance keeps the accepted snapshot and adds the optional
# re-measured/reuse lines. pr-size.sh ignores unknown record lines, so the same
# measured boundaries must hold with them: 55 -> 59 files and exactly 60 files /
# 5,000 lines stay accepted L, while 61 files is still a split stop (P15, P25).
reuse_plan = accepted_plan.replace('Supported estimate: 1 file; 2100 lines; evidence snapshot',
                                   'Supported estimate: 55 files; 2090 lines; evidence snapshot')
if reuse_plan == accepted_plan:
    failures.append('reuse fixture: accepted_plan Supported estimate line changed; update the replacement')
reuse_plan += ('Re-measured estimate: {files} files; {lines} lines; two exclusive M lanes\n'
               'Reuse: reused within accepted bound\n')
for count, total, expected_size, mismatch in [(59, 4000, 'L', 'none'),
                                               (60, 5000, 'L', 'none'),
                                               (61, 4000, 'XL', 'beyond')]:
    result = measure_boundary(count, total,
                              reuse_plan.replace('{files}', str(count)).replace('{lines}', str(total)))
    expected = f'files={count} lines={total} size={expected_size} ticket=L mismatch={mismatch}'
    if result.returncode or expected not in result.stdout:
        failures.append(f'reuse boundary {count}/{total}: expected {expected!r}, got {result.stdout!r} {result.stderr!r}')
    if mismatch == 'none' and 'vs accepted L (original ticket M)' not in result.stdout:
        failures.append(f'reuse boundary {count}/{total} must keep the accepted-L audit line: {result.stdout!r}')
    if mismatch == 'beyond' and 'it must be split; do not merge' not in result.stdout:
        failures.append(f'reuse boundary {count}/{total} must remain a split stop')

for failure in failures:
    print(f'FAIL: {failure}', file=sys.stderr)
print(f'implement-size-acceptance: failures={len(failures)}')
sys.exit(bool(failures))
PY
