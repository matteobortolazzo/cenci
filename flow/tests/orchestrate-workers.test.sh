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

    def call(self, *argv, accepted=True, env=None):
        p = subprocess.run(argv, capture_output=True, text=True, cwd=self.repo, env=env or self.env)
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
