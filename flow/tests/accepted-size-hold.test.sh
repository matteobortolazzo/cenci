#!/usr/bin/env bash
# Exercise the documented publish/arm entry points against a live-label fixture.
set -euo pipefail
TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
python3 - "${TEST_DIR}/.." <<'PY'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

flow = Path(sys.argv[1]).resolve()
helper = flow / 'skills/implement/scripts/accepted-size-hold.sh'
assert helper.is_file(), 'missing supervisor-effective accepted-size hold'
with tempfile.TemporaryDirectory(prefix='cenci-accepted-size-hold-') as temp:
    root = Path(temp)
    state = root / 'state.json'
    bindir = root / 'bin'
    bindir.mkdir()
    gh = bindir / 'gh'
    gh.write_text('''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
p = Path(os.environ['HOLD_STATE'])
s = json.loads(p.read_text())
a = sys.argv[1:]
s['calls'].append(a)
p.write_text(json.dumps(s))
if a[:2] == ['issue', 'view']:
    assert a == ['issue', 'view', '42', '--repo', 'owner/repo', '--json', 'id,number,labels'], a
    if s.get('read_fail') or (s.get('verify_fail') and s.get('edited')):
        sys.exit(1)
    if s.get('malformed'):
        print('{}'); sys.exit(0)
    print(json.dumps({'id': s.get('id', 'I_source42'), 'number': s.get('number', 42), 'labels': [{'name': x} for x in s['labels']]}))
elif a[:2] == ['issue', 'edit']:
    assert a == ['issue', 'edit', '42', '--repo', 'owner/repo', '--remove-label', 'automerge:ok'], a
    if s.get('edit_fail'):
        sys.exit(1)
    if not s.get('retained_grant'):
        s['labels'] = [x for x in s['labels'] if x != 'automerge:ok']
    s['edited'] = True
    p.write_text(json.dumps(s))
elif a[:2] == ['issue', 'comment']:
    assert a == ['issue', 'comment', '42', '--repo', 'owner/repo', '--body-file', '-'], a
    s.setdefault('comments', []).append(sys.stdin.read())
    p.write_text(json.dumps(s))
    if s.get('comment_fail'):
        sys.stderr.write('HTTP 403: Resource not accessible by integration\\nsecond diagnostic line\\n')
        sys.exit(1)
elif a[:2] == ['pr', 'view']:
    assert a == ['pr', 'view', '7', '--repo', 'owner/repo', '--json', 'closingIssuesReferences'], a
    if s.get('pr_fail'):
        sys.exit(1)
    print(json.dumps({'closingIssuesReferences': s.get('references', [{'id': 'I_source42', 'number': n} for n in s.get('closing', [42])])}))
elif a[:2] == ['pr', 'create']:
    assert 'automerge:ok' not in s['labels'], 'grant present at create'
elif a[:1] == ['babysit']:
    assert 'automerge:ok' not in s['labels'], 'grant present at arm'
else:
    raise AssertionError(a)
''')
    gh.chmod(0o755)
    (bindir / 'cenci').symlink_to(gh)
    env = dict(os.environ, PATH=f'{bindir}:{os.environ["PATH"]}', HOLD_STATE=str(state),
               CLAUDE_PLUGIN_ROOT=str(flow), PLUGIN_ROOT=str(flow))

    def reset(**kwargs):
        state.write_text(json.dumps(dict(labels=['Working', 'track:workflow', 'automerge:ok'],
                                         calls=[], **kwargs)))

    def run(args, ok=True):
        result = subprocess.run(args, env=env, text=True, capture_output=True)
        assert (result.returncode == 0) == ok, (args, result.stdout, result.stderr)
        if not ok:
            assert 'hold=verified' not in result.stdout
        return result

    def calls():
        return json.loads(state.read_text())['calls']

    def comment_calls():
        return [a for a in calls() if a[:2] == ['issue', 'comment']]

    def comment_bodies():
        return json.loads(state.read_text()).get('comments', [])

    # An accepted M-to-L plan can finish with an S diff: size thresholds alone
    # cannot supply its promised founder-review hold.
    repo = root / 'repo'
    run(['git', 'init', '-q', '--initial-branch=main', str(repo)])
    run(['git', '-C', str(repo), 'config', 'user.email', 'fixture@example.invalid'])
    run(['git', '-C', str(repo), 'config', 'user.name', 'Fixture'])
    (repo / 'example.txt').write_text('base\n')
    run(['git', '-C', str(repo), 'add', 'example.txt'])
    run(['git', '-C', str(repo), 'commit', '-qm', 'base'])
    run(['git', '-C', str(repo), 'checkout', '-qb', 'feature'])
    (repo / 'example.txt').write_text('base\naccepted correction\n')
    run(['git', '-C', str(repo), 'add', 'example.txt'])
    run(['git', '-C', str(repo), 'commit', '-qm', 'small final diff'])
    plan = root / 'plan.md'
    plan.write_text('''## Ticket Details
### Size Estimate: M
Bound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.
Rationale: original estimate.
## Implementation Plan
### Size Estimate: L
Bound: <= 60 changed files, <= 5,000 changed lines, unchanged original-M scope; reason to retain one PR: coupled review.
Rationale: accepted estimate correction.
### Size Acceptance
Target: owner/repo#42
Original size: M
Accepted size: L
Scope: unchanged requirements snapshot
Supported estimate: 40 files, 3000 lines; complete sizing evidence
Lanes: exclusive first and second lane snapshots, each within M
Reason to retain one PR: coupled review
Human approval: founder answer recorded on source issue
Review: full founder read; no automerge
''')
    measurement = run(['bash', str(flow / 'skills/implement/scripts/pr-size.sh'),
                       str(repo), 'main', '--plan', str(plan)]).stdout
    assert 'size=S ticket=L' in measurement and 'accepted=true' in measurement, measurement

    # Both clients' actual commands must guard creation and arming, including retries.
    for doc in ['skills/implement/phases/phase-9-pr.md', 'skills/implement/codex.md']:
        text = (flow / doc).read_text()
        commands = re.findall(r'^bash .*accepted-size-hold\.sh.*$', text, re.M)
        assert len(commands) == 2, (doc, 'creation and arm commands required', commands)
        assert '--pr' not in commands[0] and '--pr' in commands[1], doc
        assert all('--reason size-acceptance' in c for c in commands), (doc, commands)
        create = text.index('gh pr create', text.index(commands[0]))
        arm_match = re.search(r'cenci babysit <pr(?:-number)?>', text[text.index(commands[1]):])
        assert arm_match, (doc, 'missing guarded supervisor launch')
        arm = text.index(commands[1]) + arm_match.start()
        assert text.index(commands[0]) < create < text.index(commands[1]) < arm, doc
        assert 'regardless of the measured size' in text, doc
        assert 'already exists' in text and 'archived' in text, doc
        for command, action in zip(commands, [['gh', 'pr', 'create'], ['cenci', 'babysit', '7']]):
            command = command.replace('<owner>/<repo>', 'owner/repo').replace('<ticketId>', '42').replace('<pr>', '7')
            reset()
            run(['bash', '-c', command])
            run(action)
            s = json.loads(state.read_text())
            assert s['labels'] == ['Working', 'track:workflow'], (doc, s)
            assert len(comment_calls()) == 1 and 'Trigger: size-acceptance' in comment_bodies()[0], (doc, command)
            # Retried/reused PRs may have a newly re-granted label: revoke again.
            s['labels'].append('automerge:ok')
            state.write_text(json.dumps(s))
            run(['bash', '-c', command])
            run(action)
            assert len([a for a in json.loads(state.read_text())['calls'] if a[:2] == ['issue', 'edit']]) == 2
            for case in ['read_fail', 'edit_fail', 'verify_fail', 'retained_grant']:
                reset(**{case: True})
                # Drive the documented command as a real gate: no action may
                # occur after failure, even if creation/arming was retried.
                run(['bash', '-c', command + ' && ' + ' '.join(action)], ok=False)
                assert not any(a[:2] == ['pr', 'create'] or a[:1] == ['babysit']
                               for a in json.loads(state.read_text())['calls'])

    base = ['bash', str(helper), 'owner/repo', '42']
    size = ['--reason', 'size-acceptance']
    for case in ['read_fail', 'edit_fail', 'verify_fail', 'retained_grant', 'malformed', 'pr_fail']:
        reset(**{case: True})
        run([*base, *size, '--pr', '7'], ok=False)
    for closing in [[], [43]]:
        reset(closing=closing)
        run([*base, *size, '--pr', '7'], ok=False)
    # Numbers are repository-local. Another repo's #42 is not the revoked
    # source; missing or malformed node IDs cannot establish the connection.
    for reference in [{'number': 42, 'id': 'I_foreign42'}, {'number': 42},
                      {'number': 42, 'id': None}, {'number': 42, 'id': []}]:
        reset(references=[reference])
        run([*base, *size, '--pr', '7'], ok=False)
    for issue_id in [None, '', 42, []]:
        reset(id=issue_id)
        run([*base, *size, '--pr', '7'], ok=False)
    reset(number=43)
    run([*base, *size], ok=False)
    reset()
    run(['bash', str(helper), 'owner/repo', 'parent', *size], ok=False)
    assert not calls(), 'invalid source must not touch GitHub'
    for arguments in [['owner/repo', '42', *size, '--pr', 'bad'], ['bad repo', '42', *size]]:
        reset()
        run(['bash', str(helper), *arguments], ok=False)
        assert not calls()
    # An already absent grant is idempotent and preserves unrelated labels.
    reset()
    s = json.loads(state.read_text())
    s['labels'].remove('automerge:ok')
    state.write_text(json.dumps(s))
    run([*base, *size, '--pr', '7'])
    assert not any(a[:2] == ['issue', 'edit'] for a in calls())

    # P3 (both triggers): removing the grant posts one marked revocation
    # comment that names the validated trigger. Flags may come in any order.
    for reason, flags in [('size-acceptance', ['--reason', 'size-acceptance']),
                          ('pending-rows', ['--reason', 'pending-rows', '--pr', '7']),
                          ('pending-rows', ['--pr', '7', '--reason', 'pending-rows'])]:
        reset()
        result = run([*base, *flags])
        assert result.stdout.strip() == 'hold=verified source=owner/repo#42 grant=absent', result.stdout
        posted = comment_calls()
        assert posted == [['issue', 'comment', '42', '--repo', 'owner/repo', '--body-file', '-']], posted
        body = comment_bodies()
        assert len(body) == 1, body
        lines = body[0].splitlines()
        assert lines[0].startswith('> \U0001F916 **cenci** — '), lines[0]
        assert lines.count('<!-- cenci-automerge-revoked -->') == 1, lines
        assert not any(l.startswith('>') and 'cenci-automerge-revoked' in l for l in lines), lines
        assert any(l.startswith(f'Trigger: {reason}') for l in lines), (reason, lines)
        other = 'pending-rows' if reason == 'size-acceptance' else 'size-acceptance'
        assert not any(f'Trigger: {other}' in l for l in lines), (reason, lines)
        assert any('Phase 9 does not restore the grant' in l and 'refinement will not re-apply it' in l and 'a human re-grants it after the required review' in l for l in lines), lines
        assert 'later refinement may re-apply it' not in body[0], body[0]
        assert not any('never restored by cenci' in l for l in lines), lines
        # Producer -> consumer: refine's detector must read the very comment this
        # script posted, so the marker literal cannot drift between the scripts.
        thread = root / 'revoked-thread.json'
        thread.write_text(json.dumps({'comments': [{'body': body[0]}]}))
        consumer = run(['bash', str(flow / 'skills/refine/scripts/automation-section.sh'),
                        'revoked', '--comments', str(thread)])
        assert consumer.stdout.strip() == 'revoked=true', (reason, consumer.stdout, consumer.stderr)
        names = [a[:2] for a in calls()]
        assert names.index(['issue', 'comment']) > names.index(['issue', 'edit']), names

    # P3 negative: a ticket without the grant posts no comment.
    reset()
    s = json.loads(state.read_text())
    s['labels'].remove('automerge:ok')
    state.write_text(json.dumps(s))
    result = run([*base, '--reason', 'pending-rows'])
    assert 'hold=verified' in result.stdout and not comment_calls(), calls()

    # P25: a second run after the removal posts no second comment.
    reset()
    run([*base, '--reason', 'pending-rows'])
    result = run([*base, '--reason', 'pending-rows'])
    assert 'hold=verified' in result.stdout, result.stdout
    assert len(comment_calls()) == 1 and len(comment_bodies()) == 1, calls()

    # The comment is evidence of a verified removal that already happened: a
    # later --pr failure still leaves the one comment, and exits 2.
    reset(pr_fail=True)
    run([*base, '--reason', 'pending-rows', '--pr', '7'], ok=False)
    assert len(comment_calls()) == 1, calls()

    # No comment unless this run's removal was verified.
    for case in ['read_fail', 'edit_fail', 'verify_fail', 'retained_grant', 'malformed']:
        reset(**{case: True})
        run([*base, '--reason', 'pending-rows'], ok=False)
        assert not comment_calls(), (case, calls())

    # P26: a failed post is a stderr warning, never a failed hold.
    reset(comment_fail=True)
    result = run([*base, '--reason', 'size-acceptance', '--pr', '7'])
    assert result.stdout.strip() == 'hold=verified source=owner/repo#42 grant=absent', result.stdout
    assert 'warning' in result.stderr.lower() and 'revocation' in result.stderr.lower(), result.stderr
    assert len(result.stderr.strip().splitlines()) == 1, result.stderr
    # The one warning line carries the cause: the exit code and gh's first stderr line.
    assert 'exit 1' in result.stderr, result.stderr
    assert 'HTTP 403: Resource not accessible by integration' in result.stderr, result.stderr
    assert 'second diagnostic line' not in result.stderr, result.stderr
    assert 'automerge:ok' not in json.loads(state.read_text())['labels']
    assert len(comment_calls()) == 1

    # Argument validation: --reason is required and validated before any gh call.
    for arguments in [[], ['--pr', '7'], ['--reason'], ['--reason', ''], ['--reason', 'bogus'],
                      ['--reason', 'Size-Acceptance'], ['--reason', 'size-acceptance', '--reason', 'pending-rows'],
                      ['--reason', 'size-acceptance', '--pr'], ['--reason', 'size-acceptance', 'extra'],
                      ['--pr', '7', '--pr', '8', '--reason', 'size-acceptance']]:
        reset()
        run([*base, *arguments], ok=False)
        assert not calls(), (arguments, calls())

    # The prose commands of the pending-row trigger run as written.
    phase9 = (flow / 'skills/implement/phases/phase-9-pr.md').read_text()
    prose = re.findall(r'`(accepted-size-hold\.sh [^`]*)`', phase9)
    assert len(prose) == 2, prose
    assert '--pr' not in prose[0] and '--pr' in prose[1], prose
    assert all('--reason pending-rows' in c for c in prose), prose
    for command in prose:
        command = command.replace('accepted-size-hold.sh', str(helper))
        command = command.replace('<owner>/<repo>', 'owner/repo').replace('<ticketId>', '42').replace('<pr>', '7')
        reset()
        run(['bash', '-c', 'bash ' + command])
        assert len(comment_calls()) == 1 and 'Trigger: pending-rows' in comment_bodies()[0], command

    # Each restatement site names the comment, its idempotency and the warn-only failure.
    for doc in ['skills/implement/phases/phase-9-pr.md', 'skills/implement/codex.md']:
        text = (flow / doc).read_text()
        assert 'cenci-automerge-revoked' in text, doc
        assert 'only when' in text[text.index('cenci-automerge-revoked'):][:600], doc
        assert 'warning' in text[text.index('cenci-automerge-revoked'):][:600], doc
    skill = (flow / 'skills/implement/SKILL.md').read_text()
    assert 'revocation comment' in skill, 'implement SKILL.md must name the revocation comment'

print('accepted-size-hold: all behavioral fixtures passed')
PY
