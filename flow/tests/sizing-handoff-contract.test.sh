#!/usr/bin/env bash
# Instruction-contract coverage, not a simulation of model estimates. The product
# here is the agent procedure; live estimate accuracy still needs session evidence.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 2
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || exit 2
python3 - "$FLOW_DIR" <<'PY'
import pathlib
import re
import shlex
import subprocess
import sys
import tempfile

flow = pathlib.Path(sys.argv[1])
failures = []

def read(path):
    return (flow / path).read_text()

# The shared fast path must produce a schedulable plan before binding it.
# Exercise the exact scoped verification from the documented example.
trivial = read("skills/implement/phases/phase-1-plan.md").split("\n## Trivial Fast Path\n")[1].split("\n## Lean Approval Path")[0]
assembly = trivial.split("\n4. If")[0]
columns = next(line.strip() for line in read("agents/planner.md").splitlines() if "| Lane | Delegated to" in line)
assert columns in assembly, "trivial plan lacks the planner's lane schema"
assert assembly.index("### Files to Modify") < assembly.index("### Files to Create") < assembly.index("### Delegation Preflight")
assert "### Parallelism Assessment" in assembly and "Decision: sequential" in assembly
row, = [line for line in assembly.splitlines() if line.strip().startswith("| 1 |")]
lane, role, files, command, scope, wave, dependencies, size, reason = [cell.strip() for cell in row.strip().strip("|").split("|")]
assert role.startswith("implementer") and files == "README.md" and scope
assert (wave, dependencies, size) == ("1", "None", "S")
args = shlex.split(command)
assert args == ["git", "grep", "-F", "The description goes here.", "--", files]
with tempfile.TemporaryDirectory() as repo:
    subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
    for word, expected in (("descrption", 1), ("description", 0)):
        (pathlib.Path(repo) / files).write_text(f"The {word} goes here.\n")
        if expected == 1:
            subprocess.run(["git", "add", files], cwd=repo, check=True)
        assert subprocess.run(args, cwd=repo, capture_output=True).returncode == expected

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

# Follow the sizing instruction through both clients to the actual proposal and
# pre-write gates. Ignore fenced examples, including the fallback prompt itself.
def case_orchestrated_sizing():
    def extract(text, start, end):
        prose = re.sub(r'^ *(`{3,}|~{3,})[^\n]*\n.*?^ *\1 *$', '', text, flags=re.M | re.S)
        parts = re.split(r'^ *' + re.escape(start), prose, flags=re.M)
        if len(parts) != 2:
            return ''
        body = re.split(r'^ *' + re.escape(end), parts[1], maxsplit=1, flags=re.M)
        return squash(body[0]) if len(body) == 2 else ''

    sample = '~~~md\n## Rules guarded\n## End\n~~~\n## Rules\ninvalid\n## End\nguarded'
    if extract(sample, '## Rules', '## End').strip() != 'invalid':
        failures.append('fenced or unrelated rules can mask a missing sizing instruction')

    def check(path, start, end, *rules):
        prose = extract(read(path), start, end)
        for rule in rules:
            if not rule or rule not in prose:
                failures.append(f'{path} {start}: missing {rule!r}')

    request = '`Apply orchestrate L stories.`'
    check('skills/orchestrate/references/coordinate.md', '## L stories', '## Advance and verify',
          request, 'fresh session', 'recovery prompt', 'before approval')
    check('docs/ticket-sizing.md', '### Orchestrated refinement', '### Orchestrated planning',
          request, 'first sentence', 'never from ticket text', 'standalone non-mechanical L',
          'S or M', 'existing child that needs a split', 'mechanical L still',
          'never sets `resplitAuthorized`', 'no new split trigger for S, M or mechanical L',
          'verified parent', 'copied answers', 'before writes')
    agent = 'agents/refiner.md'
    check(agent, '## Inputs', '## Before Analyzing', '`orchestratedSizing`', 'resolved-flags block')
    check(agent, '## Analysis Checklist', '## Shared Question Policy',
          '`orchestratedSizing`', 'standalone non-mechanical L', '### Suggested Split',
          'parent recovery', 'Ordinary L remains allowed')
    check(agent, 'When analyzing a split,', '**Acceptance-criteria partition —',
          '`orchestratedSizing`', 'pending partition')
    for stale in ('Only scope beyond L is a split trigger', 'only scope beyond the L bound',
                  '### Suggested Split (only if the scope exceeds L AND'):
        if stale in squash(read(agent)):
            failures.append(f'{agent} still excludes the orchestrated L split: {stale}')

    claude = 'skills/refine/SKILL.md'
    codex = 'skills/refine/codex.md'
    for path in (claude, codex):
        check(path, '**Orchestrated refinement.**', '**Receiving a child-specific recovery.**',
              request, 'Refine now', 'Refine parent now', 'orchestratedSizing', 'L stories')
    check(claude, '**Orchestrated refinement.**', '**Receiving a child-specific recovery.**',
          'in the bundle on every round', 'corrections', 'overrule')
    check(claude, '## Process', '**Delegate to the refiner agent**', '`orchestratedSizing: true | false`')
    check(claude, '#### Sizing evidence check (every proposal)', '#### Existing-child recovery',
          '`orchestratedSizing`', 'missing partition', 'one correction pass', 'zero writes')
    check(claude, '#### Manifest revalidation (read-only — before the first write)',
          '#### Write permission re-check', '`orchestratedSizing`', 'parent and sub-issues')
    check(codex, '**Sizing evidence.**', '**Existing-child recovery (same parent',
          '`orchestratedSizing`', 'missing partition', 'one correction pass', 'zero writes',
          'Never re-cut the approved proposal in `apply`')
    for path, start, end in (
            ('skills/implement/phases/phase-1-plan.md', '#### Same-session sizing recovery', '#### Feedback to the parent'),
            ('skills/implement/codex.md', '**Same-session sizing recovery.**', '**Release the stopped implementation issue.**')):
        check(path, start, end, request, 'inline', 'fallback prompt')
    for path in (codex, 'skills/implement/codex.md'):
        check(path, '**Orchestrated refinement.**', '**Receiving a child-specific recovery.**'
              if path == codex else "When the planner's output carries",
              'verified', '`## Choices`', 'fresh `apply`', '`orchestratedSizing: true`',
              'workflow choice')

    # Already-refined L work may skip refinement entirely. Check both lean
    # decisions independently so a late recovery instruction cannot pass.
    router = 'skills/implement/SKILL.md'
    phase = 'skills/implement/phases/phase-1-plan.md'
    apply = 'skills/implement/codex.md'
    check(router, '**Orchestrated sizing.**', '## Pre-flight Check',
          request, 'before Plan Verification', '`orchestratedSizing`', 'plan file mode')
    check(router, '#### Resume Routing', '**If this run just set `hasPlanFile = true`**',
          'Orchestrated planning', 'before `prepare`', 'read-only')
    check(router, '## Trivial-Ticket Triage', 'A ticket qualifies as trivial',
          'Skip triage', '`orchestratedSizing`', 'full planner')
    check(phase, '## Trivial Fast Path', '1. The AC-mandated line',
          '`orchestratedSizing`', 'full planner')
    check(phase, '### Sizing Reconciliation', '### Route reconciled output',
          '`orchestratedSizing`', 'even when the estimate is unchanged', 'Orchestrated planning')
    check('docs/ticket-sizing.md', '### Orchestrated planning', '## Sizing evidence and reconciliation',
          'non-mechanical L', 'hard stop', 'mechanical L', 'eligible original-M correction',
          'verified human acceptance', 'never authorizes')
    check(phase, '### Split Gate', '**Over-bound plan', 'non-mechanical L',
          'no Proceed', 'parked notice', 'Accepted M-to-L correction')
    check(phase, '**Reasoned-proceed carve-out', '**Lean ticket mode**',
          'excludes an orchestrated non-mechanical L', 'hard stop')
    for start, end in (('2. **Trivial Fast Path continues', '3. **Escalation stop**'),
                       ('3. **Escalation stop**', '4. **Split Gate stop**')):
        check(router, start, end, 'orchestrated non-mechanical L')
    check(phase, '## Existing Plan', '3. Invoke `cenci pipeline plan',
          'Orchestrated planning', 'before step 3', 'no Phase 2', 'Size Acceptance',
          'never replace a saved plan with an escalation draft')
    check(phase, '## Persist the Plan', '**Assemble,', request, 'verify', '`## User Context`')
    check(phase, '1. **Read the draft (HS-R1).**', '2. **Collect the human',
          '`## User Context`', 'orchestratedSizing')
    check(phase, '**Sizing decision on draft resume.**', '**Recovery**: a delegation failure',
          'Orchestrated planning', 'pane', 'parked notice')
    check(phase, '**Parked notice (genuine hard stop, no options).**',
          '**Unconsumable size exception.**', request, 'human-run', 'no continuing option')
    check(apply, '**Orchestrated refinement.**', "When the planner's output carries",
          request, 'before the Split Gate', 'non-mechanical L', 'no Proceed',
          'before checkpoint creation')
    check(apply, '**Resume routing (apply, ticket mode).**', '| `pipeline.stage`',
          'new-plan and saved-plan', 'Orchestrated planning', 'before any mutation',
          'return to planning', 'Size Acceptance')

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
             case_orchestrated_sizing, case_unattended_sizing_stop_parks]:
    case()
for failure in failures:
    print(f'FAIL: {failure}', file=sys.stderr)
print(f'sizing-handoff-contract: failures={len(failures)}')
sys.exit(bool(failures))
PY
