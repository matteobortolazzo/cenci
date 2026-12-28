#!/usr/bin/env bash
# Feed rendered workflow calls to both real PreToolUse guards. Never execute
# the payloads. An optional installed plugin root supports a host smoke test.
set -eu
python3 - "$0" "${1:-}" <<'PY'
import json, os, re, subprocess, sys, tempfile
from pathlib import Path

flow = Path(sys.argv[1]).resolve().parents[1]
hooks = (Path(sys.argv[2]) if sys.argv[2] else flow) / 'hooks/scripts'
skills = flow / 'skills'
phases = skills / 'implement/phases'
review = (phases / 'phase-6-7-review.md').read_text()
pr = (phases / 'phase-9-pr.md').read_text()
with tempfile.TemporaryDirectory() as tmp:
    repo = Path(tmp).resolve()
    env = {k:v for k,v in os.environ.items() if not k.startswith('GIT_')}
    env.update(HOME=str(repo / 'home'), TMPDIR=str(repo.parent))
    Path(env['HOME']).mkdir()
    subprocess.run(['git', 'init', '-q'], cwd=repo, env=env, check=True)
    (repo / '.cenci').mkdir()
    (repo / '.cenci/config.json').write_text('{}')
    def guard(script, command, expected=0):
        payload = dict(tool_name='Bash', cwd=str(repo), tool_input=dict(command=command))
        result = subprocess.run(['sh', hooks / (script + '.sh')], cwd=repo, env=env,
                                text=True, input=json.dumps(payload), capture_output=True)
        if result.returncode != expected:
            sys.exit(f'{script} {command}: {result.returncode} {result.stderr[:160]}')
    main = 'guard-main-worktree'
    sensitive = 'check-sensitive-files'
    guard(main, 'echo ok > /tmp/x; echo evil | {tee,-a,~/.bashrc}', 2)
    guard(sensitive, 'echo x > .env', 2)
    calls = []
    for doc in (review, pr, (skills/'review/SKILL.md').read_text(), (skills/'close/SKILL.md').read_text()):
        line, = re.findall(r'^ *bash .*acceptance-verdict[.]sh".*$', doc, re.M)
        if '$RUN_DIR' in line:
            sys.exit('review helper still depends on a transient shell variable')
        calls.append(line.strip())
    calls.extend(re.findall(r'^(?:git -C|sort -u|rm -f) .*\$RUN_DIR.*$', review, re.M))
    if len(calls) != 10:
        sys.exit('missing review calls')
    cleanup, = re.findall(r'^rm -r.*$', pr, re.M)
    calls.append(cleanup)
    for call in calls:
        call = re.sub(r'<(?:pr-number|parent|token)>', '123', call)
        call = call.replace('<worktree-path>', str(repo / '.worktrees/fixture'))
        for marker in ('<run-dir>', '$RUN_DIR'):
            call = call.replace(marker, '/tmp/cenci/cenci-run-A1B2C3')
        if '&&' in call or ';' in call:
            sys.exit('compound review command')
        for script in (main, sensitive):
            guard(script, call)
PY
