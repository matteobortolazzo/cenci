#!/usr/bin/env bash
# Execute the worker checks exactly as routed by the client instructions.
set -euo pipefail
here="$(dirname "${BASH_SOURCE[0]}")" || exit 2
python3 - "$here/.." <<'PY'
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile
import unittest

flow = Path(sys.argv.pop()).resolve()
skills = flow / 'skills'
route = skills / 'orchestrate/scripts/route.mjs'


class Workers(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.repo = Path(work.name).resolve()
        self.env = dict(os.environ)
        self.env.pop('CENCI_SANDBOX', None)
        self.env.pop('CENCI_LAUNCH_ID', None)
        self.call('git', 'init', '-q')
        self.call('git', 'remote', 'add', 'origin', 'https://github.com/acme/demo.git')

    def call(self, *argv, accepted=True, env=None, data=''):
        p = subprocess.run(argv, input=data, capture_output=True, text=True, cwd=self.repo, env=env or self.env)
        self.assertEqual(p.returncode, 0 if accepted else 2, (argv, p.stderr))
        return p.stdout.strip()

    def test_worker_accepts_only_its_assigned_role(self):
        for skill, client, before in [
                ('refine', 'claude', '**Fetch the ticket:**'),
                ('implement', 'claude', '### Plan Verification'),
                ('implement', 'codex', '## Dispatched plan-only')]:
            with self.subTest(skill=skill, client=client):
                file = 'SKILL.md' if client == 'claude' else 'codex.md'
                entry = (skills / skill / file).read_text().split(before, 1)[0]
                [cmd] = re.findall(r'node "[^"]+/route\.mjs" worker <id> \S+ (?:claude|codex)', entry)
                root = '${CLAUDE_PLUGIN_ROOT}' if client == 'claude' else '${PLUGIN_ROOT}'
                self.assertIn(root, cmd)
                self.assertIn('standalone', entry)
                self.assertIn('Context budgets', entry)
                if client == 'claude':
                    self.assertIn('.plans/.orchestrate-issue-<id>.json', entry)
                    self.assertIn('symlink', entry)
                for phase, refiner, implementer in [('refine', 'codex', 'claude'),
                                                     ('refine', 'claude', 'codex'),
                                                     ('implement', 'codex', 'claude'),
                                                     ('implement', 'claude', 'codex')]:
                    issue = str(len(list((self.repo / '.plans').glob('*.json'))) + 1)
                    argv = shlex.split(cmd.replace(root, str(flow)).replace('<id>', issue))
                    self.assertEqual(self.call(*argv), 'standalone')
                    self.call('node', route, 'bind', issue, phase, refiner, implementer)
                    ok = phase == skill and client == (refiner if phase == 'refine' else implementer)
                    self.call(*argv, accepted=False)  # A bound host is never the worker.
                    assigned = refiner if phase == 'refine' else implementer
                    launch = self.call('node', route, 'register', issue, phase, assigned)
                    sandbox = dict(self.env, CENCI_SANDBOX='1', CENCI_LAUNCH_ID=launch)
                    result = self.call(*argv, accepted=ok, env=sandbox)
                    if ok:
                        self.assertEqual(json.loads(result)['id'], issue)
                    else:
                        self.assertFalse(result)

    def test_bound_worker_requires_both_sandbox_and_matching_registration(self):
        self.call('node', route, 'bind', '42', 'implement')
        worker = ('node', route, 'worker', '42', 'implement', 'claude')
        self.call(*worker, accepted=False)
        launch = self.call('node', route, 'register', '42', 'implement', 'claude')
        env = dict(self.env, CENCI_LAUNCH_ID=launch)
        self.call(*worker, env=env, accepted=False)
        self.call(*worker, env=dict(env, CENCI_SANDBOX='0'), accepted=False)
        self.call(*worker, env=dict(env, CENCI_SANDBOX='1'))
        self.call('node', route, 'worker', '43', 'implement', 'claude',
                  env=dict(env, CENCI_SANDBOX='1'), accepted=False)
        self.assertEqual(self.call('node', route, 'worker', '43', 'implement', 'claude'), 'standalone')

    def test_fresh_sandbox_cannot_reuse_another_worker_launch(self):
        for issue in ('1601', '1851'):
            self.call('node', route, 'bind', issue, 'implement', 'codex', 'claude')
        launch = self.call('node', route, 'register', '1601', 'implement', 'claude')
        self.env['CENCI_SANDBOX'] = '1'
        self.call('node', route, 'worker', '1601', 'implement', 'claude', accepted=False)
        self.env['CENCI_LAUNCH_ID'] = launch
        self.call('node', route, 'worker', '1601', 'implement', 'claude')
        self.call('node', route, 'worker', '1851', 'implement', 'claude', accepted=False)
        self.call('node', route, 'worker', '1601', 'implement', 'codex', accepted=False)
        self.call('node', route, 'worker', '1601', 'refine', 'codex', accepted=False)

    def test_recovery_requires_a_live_refiner_launch_and_only_the_host_can_save(self):
        def cli(*args, **kw):
            return self.call('node', route, *args, **kw)

        def stub(name, script):
            path = self.repo / name
            path.write_text('#!/bin/sh\nset -eu\n' + script)
            path.chmod(0o700)

        host = self.env = dict(PATH=f"{self.repo}:{os.environ['PATH']}", HOME=str(self.repo))
        self.call('git', '-c', 'user.name=Test', '-c', 'user.email=test@example.com',
                  'commit', '-qm', 'seed', '--allow-empty')
        stub('gh', '''[ -z "${REVOKE:-}" ] || mv "$REVOKE" revoked
echo '{"number":42,"title":"Test","body":"","state":"OPEN","updatedAt":"2026-01-02T00:00:00Z"}'
''')
        run = json.loads(cli('bind', '42', 'refine'))['run']
        terminal = dict(address='t1', pid=os.getpid(), name='cenci-' + run[:20], created_ms=1, state='live',
                        status=dict(app='codex', state='working'))
        stub('herdr-core', "echo '" + json.dumps(terminal) + "'")
        handle = cli('open', '42', 'refine', 'standard')
        terminal_env = dict(host, HC_TERMINAL_ID='t1', HC_TERMINAL_SOCKET=str(self.repo / 'socket'))
        launch = cli('register', '42', 'refine', 'codex', 'herdr', env=terminal_env)
        plans = self.repo / '.plans'
        before = {p: p.read_bytes() for p in plans.iterdir()}
        sandbox = dict(host, CENCI_SANDBOX='1', CENCI_LAUNCH_ID=launch)
        basis = json.loads(cli('resume-refine', '42', 'codex', env=sandbox))['basis']
        notes = dict(answers=['Local only'], decisions=[], assumptions=[], investigation=[], sizing=[],
                     specialist=[], sources=['issue 42'], remaining=['Review'], proposal=None)
        packet = cli('pack-refine', '42', 'codex', basis, 'new', data=json.dumps(notes), env=sandbox)
        cli('save-refine', '42', handle, data=packet, env=sandbox, accepted=False)
        self.assertEqual({p: p.read_bytes() for p in plans.iterdir()}, before)

        pin = cli('save-refine', '42', handle, data=packet)
        cli('bind', '43', 'refine')
        other = cli('register', '43', 'refine', 'codex')
        cli('bind', '42', 'address-review', 'codex', 'codex')
        review = cli('register', '42', 'review', 'codex')
        records = set(plans.iterdir())
        fresh = cli('register', '42', 'refine', 'codex')
        [marker] = set(plans.iterdir()) - records
        sandbox = dict(host, CENCI_SANDBOX='1', CENCI_LAUNCH_ID=fresh)
        self.assertEqual(json.loads(cli('resume-refine', '42', 'codex', pin, env=sandbox))['notes'], notes)
        for op, args in [('resume-refine', [pin]), ('pack-refine', [basis, pin])]:
            self.assertFalse(cli(op, '42', 'codex', *args, data=json.dumps(notes), accepted=False))
            self.assertFalse(cli(op, '42', 'codex', *args, env=dict(host, CENCI_LAUNCH_ID=fresh),
                                 data=json.dumps(notes), accepted=False))
            for label, token, client in [('missing', '', 'codex'), ('other issue', other, 'codex'),
                                         ('other stage', review, 'codex'), ('other agent', fresh, 'claude'),
                                         ('revoked during read', fresh, 'codex')]:
                with self.subTest(op=op, case=label):
                    env = dict(host, CENCI_SANDBOX='1', CENCI_LAUNCH_ID=token)
                    if label == 'revoked during read':
                        env['REVOKE'] = str(marker)
                    self.assertFalse(cli(op, '42', client, *args, data=json.dumps(notes), env=env, accepted=False))
            (self.repo / 'revoked').rename(marker)

    def test_coordinator_return_cannot_skip_holds_or_arm(self):
        for file, hold, arm in [
                ('phases/phase-9-pr.md', '**Pending-row hold before arming.**', '**Resume check — before arming.**'),
                ('codex.md', 'Before the final handoff', 'As the final step once the complete step has run')]:
            text = (skills / 'implement' / file).read_text()
            step = text[text.index(hold):text.index(arm)]
            self.assertIn('**Herdr coordinator return.**', step)
            for rule in ('assignment', 'never arm', 'foreground', 'Labels', 'head', 'recovery'):
                self.assertIn(rule, ' '.join(step.split('**Herdr coordinator return.**')[1].split()))


unittest.main()
PY
