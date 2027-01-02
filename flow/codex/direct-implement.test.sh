#!/usr/bin/env bash
set -euo pipefail
python3 - "$0" <<'PY'
import os, json, subprocess, sys, tempfile
from pathlib import Path
from hashlib import sha256

plugin = Path(sys.argv[1]).resolve().parents[1]
with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp).resolve()
    env = dict(os.environ, PATH=tmp + os.pathsep + os.environ['PATH'])
    env.pop('CENCI_ATTENDED', None)
    env.pop('CENCI_ATTENDED_ORIGIN', None)
    def run(*args, fail=False):
        result = subprocess.run(args, cwd=root, env=env, text=True, capture_output=True)
        assert (result.returncode != 0) == fail, (args, result.stderr, result.stdout)
        return result.stdout.strip()
    def direct(*args, fail=False):
        out = run('node', plugin/'codex/direct-implement.mjs', *args, fail=fail)
        if fail:
            assert not out
        else:
            return json.loads(out)
    run('git','init','-q')
    (root/'.cenci').mkdir()
    config = root/'.cenci/config.json'
    config.write_text('{"planning":{"autonomy":"lean"},"refinement":{"confirmBeforeApply":false}}')
    cli = root/'cenci'
    cli.write_text("""#!/bin/sh
case "$*" in
  'planning attended status --json') printf '%s' "$ATTENDANCE";;
  'pipeline plan-check 42 --require-authorized') printf '%s' "$CHECK";;
  *) exit 2;;
esac
""")
    cli.chmod(0o700)
    env['ATTENDANCE']='{"attended":true}'
    assert direct('policy')['resolvedAutonomy']=='interactive'
    env['ATTENDANCE']='{"attended":false}'
    assert direct('policy')['resolvedAutonomy']=='lean'
    env['ATTENDANCE']='{}'
    assert direct('policy')['warning']
    env['CENCI_ATTENDED']='1'
    assert direct('policy')['resolvedAutonomy']=='interactive'
    env['CENCI_ATTENDED']='0'
    assert direct('policy')['unattended']
    env['CENCI_ATTENDED_ORIGIN']='host-config'
    assert direct('policy')==dict(unattended=False,resolvedAutonomy='lean')
    config.write_text('{"refinement":{"autonomy":"lean"}}')
    assert direct('policy')['resolvedAutonomy']=='interactive'
    (root/'.plans').mkdir()
    path = '.plans/42-test.md'
    plan = root/path
    plan.write_text('plan')
    digest = sha256(plan.read_bytes()).hexdigest()
    result = dict(decision='resume', artifacts=[str(plan)], errors=[], warnings=[],
                  pipeline=dict(stage='waiting_for_plan_approval'), plan=dict(ticketId=42,authorizedSha256=digest))
    env['CHECK']=json.dumps(result)
    assert direct('pin','42',path,digest)==result
    for changes in [dict(decision='awaiting-input'),dict(errors=['held']),dict(artifacts=[]),
                    dict(pipeline=None),dict(pipeline={}),dict(pipeline=dict(stage='unknown')),
                    dict(pipeline=dict(stage='executed',prUrl='https://example.invalid/pr')),
                    dict(pipeline=dict(stage='waiting_for_input')),dict(pipeline=dict(stage='prepared')),
                    dict(plan=dict(ticketId=43,authorizedSha256=digest)),dict(plan=dict(ticketId=42))]:
        env['CHECK']=json.dumps(dict(result,**changes))
        direct('pin','42',path,digest,fail=True)
    env['CHECK']=json.dumps(result)
    direct('pin','42',path,'0'*64,fail=True)
    plan.write_text('changed')
    direct('pin','42',path,digest,fail=True)
    plan.write_text('---\nstatus: planned\n---\nCENCI-HANDOFF phase=persist apply=human-only\n')
    digest = sha256(plan.read_bytes()).hexdigest()
    result['plan']['authorizedSha256']=digest
    env['CHECK']=json.dumps(result)
    direct('pin','42',path,digest,fail=True)
    (root/'.cenci').rename(root/'.claude')
    (root/'.cenci').symlink_to(root/'missing')
    direct('policy',fail=True)
    assert not (root/'.cenci/checkpoints').exists()
PY
