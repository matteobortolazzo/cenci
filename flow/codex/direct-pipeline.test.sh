#!/usr/bin/env bash
# From the repository root with cenci installed:
# CENCI_DIRECT_PIPELINE_TEST=1 bash flow/codex/direct-pipeline.test.sh
# Read-only with respect to the checkout and host. All pipeline and Git writes
# stay inside a disposable consumer repository. Only gh is simulated.
set -euo pipefail
if [[ ${CENCI_DIRECT_PIPELINE_TEST:-} != 1 ]]; then
  echo 'SKIP: set CENCI_DIRECT_PIPELINE_TEST=1 to test the installed cenci CLI'
  exit 0
fi

python3 -I - "$0" <<'PY'
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

helper = Path(sys.argv[1]).resolve().with_name('direct-implement.mjs')
with tempfile.TemporaryDirectory() as temp:
    root = Path(temp).resolve()
    tools = root / 'bin'
    tools.mkdir()
    repo = root / 'consumer'
    repo.mkdir()
    for name in ['git', 'node', 'cenci']:
        exe = shutil.which(name)
        if not exe:
            sys.exit(f'Missing executable: {name}')
        (tools / name).symlink_to(Path(exe).resolve())

    # No inherited credentials, Git config, remote services or launcher state.
    env = dict(HOME=str(root), PATH=f'{tools}:/usr/bin:/bin', TMPDIR=str(root),
               GIT_CONFIG_NOSYSTEM='1', GIT_ALLOW_PROTOCOL='file', GIT_TERMINAL_PROMPT='0')
    gh = tools / 'gh'
    gh.write_text("""#!/bin/sh
case "$*" in
  'issue view 42 --json number,title,state'|'issue view 42 --json state,updatedAt')
    echo '{"number":42,"title":"demo","state":"OPEN","updatedAt":"2026-01-01T00:00:00Z"}' ;;
  *) echo unexpected > "$HOME/unexpected-gh"; exit 2 ;;
esac
""")
    gh.chmod(0o700)

    def run(*args, rc=0):
        proc = subprocess.run(args, cwd=repo, env=env, capture_output=True, text=True, timeout=30)
        assert not (root / 'unexpected-gh').exists(), 'unexpected gh invocation'
        assert proc.returncode == rc, (args, proc.returncode, proc.stderr, proc.stdout)
        return proc.stdout.strip()

    def pipeline(stage, *args, rc=0):
        result = json.loads(run('cenci', 'pipeline', stage, '42', *args, rc=rc))
        assert bool(result['errors']) == bool(rc), result
        return result

    run('git', 'init', '-qb', 'main')
    run('git', 'remote', 'add', 'origin', str(root / 'fixture.git'))
    run('git', '-c', 'user.name=Fixture', '-c', 'user.email=test@example.invalid',
        'commit', '-qm', 'base', '--allow-empty')
    sha = run('git', 'rev-parse', 'HEAD')
    assert pipeline('prepare')['state'] == 'prepared'
    path = '.plans/42-demo.md'
    file = repo / path
    file.parent.mkdir(exist_ok=True)
    file.write_text(f"""---
mode: ticket
slug: demo
ticketId: 42
createdAt: 2027-01-01T00:00:00Z
status: planned
planCommitSha: {sha}
approval: pending-human
---
## Implementation Plan
### Size Estimate: S
Write docs.
## Architectural Context
Docs only.
## Ticket Details
Demo.
""")
    digest = hashlib.sha256(file.read_bytes()).hexdigest()
    pin = ('node', helper, 'pin', '42', path, digest)
    assert run('node', helper, 'inspect', '42', path) == digest
    result = pipeline('plan', '--authorization', 'held', '--hold-reason', 'interactive')
    assert result['state'] == 'waiting_for_plan_approval'
    env.update(CENCI_ATTENDED='0', CENCI_ATTENDED_ORIGIN='pinned')
    assert not run(*pin, rc=1)
    denied = pipeline('plan', '--approve', rc=1)
    assert 'awaiting human' in ' '.join(denied['errors'])
    assert not (repo / '.worktrees/42-demo').exists()

    # Simulate a separate attended pickup through the real approval command.
    env.pop('CENCI_ATTENDED')
    env.pop('CENCI_ATTENDED_ORIGIN')
    assert pipeline('plan', '--approve')['state'] == 'plan_approved'
    env.update(CENCI_ATTENDED='0', CENCI_ATTENDED_ORIGIN='pinned')
    check = json.loads(run(*pin))
    assert check['decision'] == 'resume' and check['plan']['authorizedSha256'] == digest
    pipeline('plan', '--approve')
    pipeline('artifact', '--plan', path)
    assert pipeline('execute', '--use-authorization', digest)['state'] == 'executed'
    pipeline('worktree', '--slug', 'demo')
    work = repo / '.worktrees/42-demo'
    assert f'worktree {work}' in run('git', 'worktree', 'list', '--porcelain').splitlines()
    dirty = work / 'unfinished.md'
    dirty.write_text('keep on resume')
    state = json.loads(run(*pin))['pipeline']
    assert state['stage'] == 'executed' and state['worktreeRegistered']
    assert state['worktreePath'] == str(work)
    pipeline('worktree', '--attach', state['worktreePath'])
    assert dirty.read_text() == 'keep on resume'

    # Both the adapter and the pipeline must still refuse changed bytes on re-entry.
    file.write_text(file.read_text() + 'drift\n')
    assert not run(*pin, rc=1)
    pipeline('execute', '--use-authorization', digest, rc=1)
    assert dirty.read_text() == 'keep on resume'
    file.write_text(file.read_text().removesuffix('drift\n'))
    pipeline('review')
    assert json.loads(run(*pin))['pipeline']['stage'] == 'reviewed'
    pipeline('finalize')
    assert json.loads(run(*pin))['pipeline']['stage'] == 'finalized'
    pipeline('artifact', '--pr', 'https://github.com/cenci-native/fixture/pull/7', '--pr-number', '7')
    # A concurrent publisher can finish after discovery. The same bytes
    # remain authorized, but a second run may no longer continue.
    assert not run(*pin, rc=1)
    assert dirty.read_text() == 'keep on resume'
    print('PASS: installed pipeline held, released, executed, reattached and rejected drift')
PY
