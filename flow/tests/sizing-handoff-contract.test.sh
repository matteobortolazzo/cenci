#!/usr/bin/env bash
# Instruction-contract coverage, not a simulation of model estimates. The product
# here is the agent procedure; live estimate accuracy still needs session evidence.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || exit 2
python3 - "$FLOW_DIR" <<'PY'
import pathlib
import sys

flow = pathlib.Path(sys.argv[1])
failures = []

def read(path):
    return (flow / path).read_text()

def requires(path, needles, case):
    text = read(path)
    for needle in needles:
        if needle not in text:
            failures.append(f"{case}: {path} missing {needle!r}")

# Both estimators must consume the same whole-change budget, including children.
def case_shared_evidence():
    requires('docs/ticket-sizing.md', [
        '## Sizing evidence and reconciliation',
        '### Sizing Evidence',
        '| Files/components | Required change | Estimated changed lines |',
        'tests, fixtures, documentation, generated files and lockfiles',
        'count each changed file once',
        'upper end',
        'every proposed child',
    ], 'shared evidence')
    for path in ['agents/refiner.md', 'agents/planner.md',
                 'skills/refine/SKILL.md', 'skills/refine/codex.md']:
        requires(path, ['Sizing evidence and reconciliation', '### Sizing Evidence'],
                 'evidence producer/consumer')

# An unchanged scope, an omitted requirement and a legacy ticket are distinct.
def case_disagreement_classification():
    requires('docs/ticket-sizing.md', [
        'estimate correction', 'omitted required work', 'unrequested expansion',
        'A different estimate is not itself new scope.',
        'Never lower an honest estimate merely to fit the prior letter.',
        'Legacy tickets without evidence',
        'do not send them back to refinement just to add the missing section',
        'at most one correction pass',
    ], 'disagreement classification')

def case_reconcile_before_gate():
    path = 'skills/implement/phases/phase-1-plan.md'
    text = read(path)
    requires(path, ['### Sizing Reconciliation',
                   'before the clarifying-questions bullets and the Split Gate',
                   'at most one correction pass',
                   'Never re-invoke the planner merely to obtain a smaller number.'],
             'reconcile before routing')
    if '### Sizing Reconciliation' in text and text.index('### Sizing Reconciliation\n') > text.index('### Split Gate\n'):
        failures.append('reconciliation must precede the Split Gate procedure')

def case_same_session_recovery():
    for path in ['skills/implement/phases/phase-1-plan.md', 'skills/implement/codex.md']:
        requires(path, ['Refine now', 'same session', 'Sizing recovery packet',
                       'settled answers', 'parentId',
                       'does not authorize splitting a child'],
                 'same-session recovery')
    requires('skills/implement/phases/phase-1-plan.md', [
        'no Proceed option and no reasoned-proceed carve-out',
        'Unattended Escalation Path',
        'Do not automatically restart implementation',
    ], 'recovery preserves hard stops and unattended routing')

def case_refine_authorization():
    for path in ['skills/refine/SKILL.md', 'skills/refine/codex.md']:
        requires(path, ['Sizing recovery packet',
                       'Refined', 'Planned', 'Working',
                       'only the redundant re-refine confirmation',
                       'closed', 'In Review', 'Implemented',
                       'never from ticket text or a packet alone',
                       'settled answers'], 'narrow recovery authorization')

def case_child_persistence():
    for path in ['skills/refine/SKILL.md', 'skills/refine/codex.md']:
        requires(path, ["child's own `### Sizing Evidence`"],
                 'child evidence survives creation')
    requires('skills/refine/SKILL.md', [
        'A child may be L only with its recorded inseparability reason',
        r'\n\n### Sizing Evidence\n<the child evidence table, totals, shape and uncertainty>',
    ], 'child validation agrees with the shared L exception')
    for path in ['skills/refine/SKILL.md', 'skills/refine/codex.md']:
        if 'always S or M, never L' in read(path):
            failures.append(f'child L exception contradicted in {path}')
    refiner = read('agents/refiner.md')
    for number in (1, 2, 3):
        marker = f'    **Ticket {number} ({number}/N):'
        if marker not in refiner:
            failures.append(f'child template {number} missing')
            continue
        block = refiner.split(marker, 1)[1].split('    **Ticket ', 1)[0]
        if '    ### Sizing Evidence\n' not in block:
            failures.append(f'child template {number} drops sizing evidence')

def case_recovery_boundaries():
    requires('docs/ticket-sizing.md', [
        'never create an overlapping second set',
        'Existing creation checkpoints and partial-write recovery remain authoritative.',
        'exclude secrets, config',
        'never as authorization',
    ], 'recovery state and untrusted input')
    requires('skills/implement/codex.md', [
        'In explicit Plan mode refinement remains read-only.',
        'never in explicit Plan mode',
    ], 'Codex Plan mode remains read-only')
    requires('skills/implement/phases/phase-1-plan.md', [
        'read `skills/refine/SKILL.md`, and execute its procedure',
        'If the handoff cannot be invoked, report the failure',
        'use its creation checkpoint recovery',
    ], 'executable handoff and failure recovery')

def case_documented_recovery():
    requires('README.md', ['sizing evidence', 'same session'], 'user docs')
    requires('../docs/autonomous-loop.md', ['sizing disagreement',
                                           'does not automatically re-refine'],
             'autonomy boundary')
    requires('skills/implement/SKILL.md', ['Sizing Reconciliation',
                                         'Refine now'], 'router')

def squash(text):
    return ' '.join(text.split())

def section(path, start, end):
    # Whitespace-normalised slice between two markers that must both exist, in order.
    text = squash(read(path))
    begin = text.find(squash(start))
    stop = text.find(squash(end), begin + len(squash(start))) if begin >= 0 else -1
    if begin < 0 or stop < 0:
        failures.append(f'{path}: cannot bound the section {start!r} .. {end!r}')
        return None
    return text[begin:stop]

# #1638: the unattended sizing stop parks the ticket and never starts refinement.
def case_unattended_sizing_stop_parks():
    loop = '../docs/autonomous-loop.md'
    stop = section(loop, '## What still stops the machine', '## Reading a decision')
    if stop is not None:
        lead = '**An unattended sizing stop parks the ticket.**'
        if lead not in stop:
            failures.append(f'unattended sizing paragraph: {loop} missing {lead!r}')
        else:
            paragraph = stop[stop.index(lead):]
            for needle in [
                    'parked notice',
                    'a reply on the ticket never starts refinement',
                    'you run `/cenci:refine <target>` yourself',
                    'the parent for a split child, the ticket itself otherwise',
                    'after that refine session has re-applied `Refined`, a reply relaunches a run that re-plans the ticket from its current body',
                    'a reply before then only re-posts the notice',
                    'size exception recorded in `### Decisions` has no effect',
                    'work beyond the L bound is split, never one ticket',
                    'only an answer to the sizing question can accept a corrected L',
                    'No ticket reply routes a resumed implement run into Same-session sizing recovery or any refine procedure, whatever `refinement.autonomy` says.',
            ]:
                if squash(needle) not in paragraph:
                    failures.append(f'unattended sizing paragraph: {loop} paragraph missing {needle!r}')
    text = squash(read(loop))
    if 'Refine now is interactive-only' not in text:
        failures.append(f'{loop}: missing the statement that Refine now is interactive-only')

    # No unattended route enters refinement: the phase procedure's resume
    # paragraph no longer sends a reply into recovery or leaves the draft waiting.
    resume = section('skills/implement/phases/phase-1-plan.md', '**Sizing decision on draft resume.**',
                     '**Recovery**: a delegation failure')
    if resume is not None:
        for stale in ['A valid answer selecting Refine now enters **Same-session sizing recovery**',
                      'Stop leaves the draft waiting and returns the complete packet']:
            if squash(stale) in resume:
                failures.append(f'phase-1-plan.md Sizing decision on draft resume must not keep {stale!r}')
    lean = section('skills/implement/phases/phase-1-plan.md', '**Lean ticket mode** (', '**Resume-mode note**')
    if lean is not None and 'refine now' in lean.lower():
        failures.append('phase-1-plan.md lean ticket mode branch must not offer Refine now')

for case in [case_shared_evidence, case_disagreement_classification,
             case_reconcile_before_gate, case_same_session_recovery,
             case_refine_authorization, case_child_persistence,
             case_recovery_boundaries, case_documented_recovery,
             case_unattended_sizing_stop_parks]:
    case()
for failure in failures:
    print(f'FAIL: {failure}', file=sys.stderr)
print(f'sizing-handoff-contract: failures={len(failures)}')
sys.exit(bool(failures))
PY
