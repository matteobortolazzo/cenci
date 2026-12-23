#!/usr/bin/env bash
set -euo pipefail
here="$(dirname "${BASH_SOURCE[0]}")" || exit 2
python3 - "$here/.." <<'PY'
import os
from pathlib import Path
import tempfile
import subprocess
import json
import unittest
import sys

flow = Path(sys.argv.pop()).resolve()
route = flow / 'skills/orchestrate/scripts/route.mjs'
checkpoint = flow / 'codex/checkpoint.mjs'


class Routing(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.env = dict(os.environ, PATH=str(self.root) + ':' + os.environ['PATH'])
        self.env.pop('CENCI_LAUNCH_ID', None)
        self.env.pop('CENCI_SANDBOX', None)
        self.env.pop('HC_TERMINAL_ID', None)
        self.env.pop('HC_TERMINAL_SOCKET', None)
        self.call('git', 'init', '-q')
        self.call('git', 'remote', 'add', 'origin', 'git@github.com:org/demo.git')
        self.stub('tmux', 'touch forbidden; exit 1')
        self.stub('gh', 'cat issue')
        self.stub('herdr-core', """echo "$@" >> calls
case "$1" in
  run) echo '{"address":"t8"}' ;;
  get) cat terminal ;;
  read) echo 'ready' ;;
  *) exit 1 ;;
esac""")
        self.bind()
        self.refiner = self.sandbox('1601', 'refine', 'codex')

    def stub(self, name, script):
        p = self.root / name
        p.write_text('#!/bin/sh\nset -eu\n' + script + '\n')
        p.chmod(0o700)

    def call(self, *args, ok=True, data='', env=None):
        p = subprocess.run(args, cwd=self.root, env=env or self.env, input=data, capture_output=True, text=True)
        self.assertEqual(p.returncode == 0, ok, (args, p.stderr, p.stdout))
        if not ok:
            self.assertEqual(p.stdout, '')
        return p.stdout.strip()

    def run_route(self, *args, **kwargs):
        return self.call('node', route, *args, **kwargs)

    def sandbox(self, issue, stage, client):
        launch = self.run_route('register', issue, stage, client)
        return dict(self.env, CENCI_SANDBOX='1', CENCI_LAUNCH_ID=launch)

    def refine(self, *args, **kwargs):
        return self.run_route(*args, env=self.refiner, **kwargs)

    def bind(self, issue='1601', first='refine', refiner='codex', implementer='claude', **kwargs):
        return self.run_route('bind', issue, first, refiner, implementer, **kwargs)

    def ck(self, action, *args, **kwargs):
        kwargs.setdefault('env', self.refiner)
        return self.call('node', checkpoint, action, '.cenci/checkpoints/refine-1601.json',
                         'refine', '1601', *args, **kwargs)

    def persist(self, text):
        rel = '.plans/codex/refine-1601.md'
        plan = self.root / rel
        plan.parent.mkdir(exist_ok=True)
        plan.write_text(text + '\n## Approved Plan\nRefine only\n')
        digest = self.call('node', checkpoint, 'digest', rel)
        self.ck('init', 'planned', '--plan-path', rel, '--plan-digest', digest)
        return plan

    def test_attachment_is_persist_only_and_session_reset_keeps_assignment(self):
        self.run_route('header', 'refine', '1601', ok=False)
        header = self.refine('header', 'refine', '1601')
        self.assertIn('phase=persist', header)
        self.assertIn('writes=artifact,checkpoint', header)
        self.assertIn('implementer=claude', header)
        self.assertIn('nextAgent=claude', header)
        self.run_route('check', 'refine', '1601', data=header + '\nPlan', ok=False)
        self.refine('check', 'refine', '1601', data=header + '\nPlan')
        self.bind(implementer='codex', ok=False)
        self.refine('header', 'implement', '1601', ok=False)
        self.refine('check', 'implement', '1601', data=header, ok=False)
        for bad in ['', 'implement it', header, header + '\n' + header, header.replace('persist', 'apply'),
                    header.replace('artifact,checkpoint', 'source'), header.replace('claude', 'codex'),
                    header.replace('1601', '1851')]:
            self.refine('check', 'refine', '1601', data=bad if bad == header else bad + '\nProposal', ok=False)
        self.persist(header)
        self.ck('verify', env=self.env, ok=False)
        self.ck('verify', env=self.sandbox('1601', 'refine', 'codex'))
        self.assertFalse((self.root / '.worktrees').exists())

    def test_digest_alone_never_approves_a_missing_or_false_header(self):
        self.persist('Read the approved plan and implement it')
        self.ck('verify', ok=False)

    def test_attachment_must_match_the_original_even_with_a_valid_header(self):
        body = self.refine('header', 'refine', '1601') + '\nRefinement proposal\n'
        attachment = self.root / 'approved-plan.md'
        attachment.write_text(body)
        args = ('check', 'refine', '1601', attachment)
        self.assertEqual(self.refine(*args, data=body), 'persist-only')
        attachment.write_text(body + 'Implement it now\n')
        self.refine(*args, data=body, ok=False)
        link = self.root / 'redirect'
        link.symlink_to(attachment)
        self.refine('check', 'refine', '1601', link, data=attachment.read_text(), ok=False)

    def test_pending_independent_resume_and_herdr_only_delivery(self):
        self.bind('1851', 'implement')
        def poll():
            return json.loads(self.run_route('poll', '1601', '1851'))
        self.assertEqual([x['action'] for x in poll()], ['wait', 'implement'])
        header = self.refine('header', 'refine', '1601')
        plan = self.persist(header)
        self.assertEqual(poll()[0]['action'], 'await-human-apply')
        self.run_route('open', '1601', 'implement', 'standard', ok=False)
        self.assertFalse((self.root / 'calls').exists())
        self.ck('advance', 'apply')
        self.assertEqual(poll()[0]['action'], 'wait')
        self.ck('complete', 'apply')
        issue = self.root / 'issue'
        issue.write_text('{"number":1601,"state":"OPEN","labels":[]}')
        self.assertEqual(poll()[0]['action'], 'hold')
        issue.write_text('{"number":1601,"state":"OPEN","labels":[{"name":"Refined"}]}')
        self.assertEqual(poll()[0]['agent'], 'claude')
        self.assertEqual(poll()[0]['action'], 'implement')
        impl = self.sandbox('1601', 'implement', 'claude')
        self.run_route('worker', '1601', 'implement', 'codex', env=impl, ok=False)
        self.run_route('worker', '1601', 'implement', 'claude', env=impl)
        terminal = self.root / 'terminal'
        live = dict(address='t8', pid=os.getpid(), created_ms=1234, state='live',
                    name='cenci-' + json.loads(self.bind())['run'][:20])
        terminal.write_text(json.dumps(live))
        handle = self.run_route('open', '1601', 'implement', 'standard')
        self.assertIn('open.sh claude standard', (self.root / 'calls').read_text())
        self.assertEqual(self.run_route('read', '1601', handle), 'ready')
        terminal.write_text(json.dumps(dict(live, pid=os.getpid()+1)))
        self.run_route('read', '1601', handle, ok=False)
        self.assertFalse((self.root / 'forbidden').exists())
        plan.write_text(header + '\nChanged')
        self.assertEqual(poll()[0]['action'], 'hold')

    def test_refiner_cannot_create_or_edit_a_worktree_after_reset(self):
        (self.root / '.cenci').mkdir()
        (self.root / '.cenci/config.json').write_text('{}')
        launch = self.run_route('register', '1601', 'refine', 'codex')
        self.assertRegex(launch, '^[a-f0-9]{32}$')
        self.env['CENCI_LAUNCH_ID'] = launch
        self.env['CENCI_SANDBOX'] = '1'
        self.run_route('worker', '1601', 'refine', 'codex')
        self.run_route('worker', '1601', 'implement', 'claude', ok=False)
        self.run_route('header', 'implement', '1851', ok=False)
        guard = flow / 'hooks/scripts/guard-main-worktree.sh'
        for tool, field, content, ok in [
            ('Bash', 'command', 'git worktree add .worktrees/1601 -b feature/1601', False),
            ('Bash', 'command', 'git worktree list', True),
            ('Bash', 'command', 'cenci pipeline execute 1601', False),
            ('Write', 'file_path', str(self.root / '.worktrees/1601/code'), False),
            ('Write', 'file_path', str(self.root / '.plans/codex/refine-1601.md'), True),
        ]:
            self.call('sh', guard, data=json.dumps(dict(tool_name=tool, tool_input={field: content})), ok=ok)

    def test_wait_wakes_on_verified_persist_without_dispatch(self):
        header = self.refine('header', 'refine', '1601')
        with subprocess.Popen(['node', route, 'wait', '1601'], cwd=self.root, env=self.env,
                              stdout=subprocess.PIPE, text=True) as watcher:
            try:
                with self.assertRaises(subprocess.TimeoutExpired):
                    watcher.wait(timeout=0.4)
                self.persist(header)
                stdout, _ = watcher.communicate(timeout=6)
                self.assertEqual(json.loads(stdout)[0]['action'], 'await-human-apply')
            finally:
                if watcher.poll() is None:
                    watcher.terminate()

    def test_refine_only_has_no_implementation_route(self):
        self.bind('70', 'refine-only', 'claude', 'codex')
        (self.root / 'issue').write_text('{"number":70,"state":"OPEN","labels":[{"name":"Refined"}]}')
        self.assertEqual(json.loads(self.run_route('refined', '70'))['action'], 'done')
        self.run_route('worker', '70', 'implement', 'codex', ok=False)
        self.run_route('open', '70', 'implement', 'standard', ok=False)
        self.assertFalse((self.root / 'calls').exists())

    def test_registered_refinement_requires_advance_before_completion(self):
        self.persist(self.refine('header', 'refine', '1601'))
        self.ck('complete', 'apply', ok=False)
        self.assertEqual(json.loads(self.ck('get'))['status'], 'planned')
        self.ck('block', 'apply')
        self.assertEqual(json.loads(self.run_route('poll', '1601'))[0]['action'], 'needs-input')
        self.ck('complete', 'apply', ok=False)
        self.ck('advance', 'apply')
        self.ck('complete', 'apply')

    def test_budget_reserves_handoff_and_rejects_bad_inputs(self):
        self.assertEqual(self.run_route('budget', 'refine', '95999', '258400'), 'continue')
        self.assertEqual(self.run_route('budget', 'refine', '96000', '258400'), 'handoff')
        self.assertEqual(self.run_route('budget', 'refine', '40000', '100000'), 'handoff')
        self.assertEqual(self.run_route('budget', 'review', '19200', '258400'), 'handoff')
        for phase in ('refine', 'plan', 'implement', 'review', 'repair'):
            self.assertEqual(self.run_route('budget', phase, '1', '200000'), 'continue')
            self.assertEqual(self.run_route('budget', phase, '8100', '20000'), 'handoff')
            self.assertEqual(self.run_route('budget', phase, '100000', '1000000'), 'handoff')
            self.run_route('budget', phase, 'unknown', '200000', ok=False)

    def test_defaults_assign_only_refinement_to_codex(self):
        self.run_route('bind', '71', 'refine')
        header = self.run_route('header', 'refine', '71', env=self.sandbox('71', 'refine', 'codex'))
        self.assertIn('refiner=codex implementer=claude nextAgent=claude', header)
        self.run_route('bind', '72', 'implement')
        impl = self.sandbox('72', 'implement', 'claude')
        self.run_route('worker', '72', 'implement', 'claude', env=impl)
        self.run_route('worker', '72', 'implement', 'codex', env=impl, ok=False)
        self.run_route('bind', '73', 'address-review')
        for stage in ('review', 'address-review', 'ci-repair', 'merge-repair'):
            repair = self.sandbox('73', stage, 'claude')
            self.run_route('worker', '73', stage, 'claude', env=repair)
            self.run_route('worker', '73', stage, 'codex', env=repair, ok=False)
        self.bind('74', 'implement', 'codex', 'codex')
        self.run_route('bind', '74', 'implement', ok=False)
        self.run_route('worker', '74', 'implement', 'codex', env=self.sandbox('74', 'implement', 'codex'))
        self.run_route('bind', '75', 'refine', 'claude', ok=False)

    def test_ambiguous_route_and_changed_origin_refuse(self):
        self.call('git', 'remote', 'set-url', 'origin', 'https://github.com/org/other.git')
        self.refine('header', 'refine', '1601', ok=False)
        self.bind('../outside', ok=False)
        self.bind('1', implementer='astra', ok=False)


unittest.main()
PY
