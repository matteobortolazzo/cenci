#!/usr/bin/env bash
# Exercise documented commands as argv from an unrelated consumer worktree.
set -eu
python3 -I - "$0" <<'PY'
from pathlib import Path
import json, os, re, shlex, shutil, subprocess, sys, tempfile

flow = Path(sys.argv[1]).resolve().parents[1]
with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp).resolve()
    plugin = root / 'installed flow'
    main = root / 'consumer'
    work = main / '.worktrees/feature'
    main.mkdir()
    env = dict(os.environ, TMPDIR=str(root))
    for key in ('PLUGIN_ROOT', 'CLAUDE_PLUGIN_ROOT', 'GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE'):
        env.pop(key, None)

    def call(*args, cwd=main, rc=0):
        r = subprocess.run(args, cwd=cwd, env=env, capture_output=True)
        assert r.returncode == rc, (args, r.returncode, r.stdout, r.stderr)
        return r.stdout

    def commit(cwd):
        call('git', 'add', '.', cwd=cwd)
        call('git', '-c', 'user.name=Fixture', '-c', 'user.email=test@example.invalid',
             'commit', '-qm', 'fixture', cwd=cwd)

    call('git', 'init', '-qb', 'main')
    (main / '.cenci').mkdir()
    (main / '.cenci/config.json').write_text(
        '{"docs":{"policy":"minimal"},"babysitInterval":"4m","gateCommand":"test -f AGENTS.md"}')
    (main / 'AGENTS.md').write_text('Read the guide.\n')
    commit(main)
    call('git', 'worktree', 'add', '-qb', 'feature', str(work))
    assert str(work).encode() in call('git', 'worktree', 'list', '--porcelain', cwd=work)

    def invoke(doc, name, *args, rc=0):
        # Only run fixed, allowlisted interpreters and the fixture's own copied files.
        procedure = (flow / 'skills' / doc).read_text()
        match = re.search(r'(bash|sh|node) "\${PLUGIN_ROOT}/([\w./-]+/' + re.escape(name) + ')"', procedure)
        assert match, (doc, name)
        assert not procedure[:match.start()].rstrip().endswith("&&"), (doc, name, "compound call")
        interpreter, path = match.groups()
        assert '..' not in path and path.startswith(('skills/', 'hooks/'))
        file = plugin / path
        file.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(flow / path, file)
        file.chmod(0o644)
        cwd = main if name == 'draft-tail.mjs' else work
        return call(interpreter, file, *args, cwd=cwd, rc=rc)

    def run(name, *args, rc=0):
        output = invoke('implement/native-tools.md', name, *args, rc=rc)
        if name != 'draft-tail.mjs':
            assert invoke('implement/codex.md', name, *args, rc=rc) == output
        return output

    assert b'agents: AGENTS.md' in run('doc-conventions.sh', 'discover', main)

    # A decision banner starts with a Markdown blockquote. Passing it in
    # shell source looks like a relative redirect to the live write guard.
    def guard(command):
        payload = dict(tool_name='Bash', cwd=str(main), tool_input=dict(command=command))
        return subprocess.run(['sh', flow/'hooks/scripts/guard-main-worktree.sh'],
                              cwd=main, env=env, input=json.dumps(payload),
                              text=True, capture_output=True)

    body = '> cenci decision\n\n1. Keep the existing API.\n'
    prefix = 'gh api repos/owner/repo/issues/42/comments -F '
    unsafe = guard(prefix + "body=@- --jq .id <<'END'\n" + body + "END")
    assert unsafe.returncode == 2 and 'unverifiable/cwd' in unsafe.stderr, unsafe
    directory = Path(invoke('implement/native-tools.md', 'run-artifact-dir.sh').decode().strip())
    assert directory.is_absolute() and directory.is_dir() and directory.parent == root/'cenci'
    file = directory/'decision.md'
    file.write_text(body)
    procedure = (flow/'skills/implement/native-tools.md').read_text()
    example = next(line for line in procedure.splitlines() if line.startswith('gh api repos/'))
    command = example.replace('<owner>/<repo>', 'owner/repo').replace('<id>', '42').replace('<run-dir>', str(directory))
    assert shlex.split(command) == shlex.split(prefix) + ['body=@' + str(file), '--jq', '.id']
    assert guard(command).returncode == 0
    run('bootstrap-worktree.sh')
    run('run-gate.sh')
    (work / 'guide.md').write_text('Use --new-option.\n')
    (work / 'generated').mkdir()
    (work / 'generated/data').write_text('one\ntwo\n')
    commit(work)
    table = root / 'acceptance.md'
    for status, rc in [('missing', 1), ('covered', 0), ('unknown', 2)]:
        table.write_text(f'## Acceptance Review\n| 1 | criterion | New option | {status} | guide.md |\n')
        for doc in ['implement/native-tools.md', 'implement/codex.md', 'review/codex.md', 'close/codex.md']:
            output = invoke(doc, 'acceptance-verdict.sh', table, rc=rc)
            assert (b'verdict=pass' in output) == (rc == 0)
    assert run('docs-policy.sh', work) == b'minimal\n'
    assert run('doc-conventions.sh', 'mentions', work, '--new-option') == b'guide.md\n'
    size = run('pr-size.sh', work, 'main', '--generated-glob', 'generated/')
    assert b'files=1 lines=1' in size and b'generated_files=1 generated_lines=2' in size
    assert run('resolve-babysit-interval.sh') == b'4m\n'

    (main / '.plans').mkdir()
    draft = main / '.plans/11-demo.md'
    candidate = main / '.plans/.11-demo.candidate.md'
    tail = b'## Ticket Details\r\n~~~~\n## Ticket Details\n~~~\n~~~~\n## Project Context\nlast'
    draft.write_bytes(b'```\n## Ticket Details\n```\n' + tail)
    assert run('draft-tail.mjs', 'copy', draft) == tail
    candidate.write_bytes(b'## Implementation Plan\n' + tail)
    run('draft-tail.mjs', 'verify', draft, candidate)
    for invalid in [tail + b'\n', tail + b'\n## Ticket Details', tail + b'\n~~~', b'']:
        candidate.write_bytes(invalid)
        assert run('draft-tail.mjs', 'verify', draft, candidate, rc=2) == b''
    candidate.unlink()
    candidate.symlink_to(draft)
    run('draft-tail.mjs', 'verify', draft, candidate, rc=2)
print('Installed implementation helpers passed')
PY
