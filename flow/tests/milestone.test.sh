#!/usr/bin/env bash
set -eu
python3 - "$0" <<'PY'
import concurrent.futures, json, os, pathlib, subprocess, sys, tempfile, unittest
Path = pathlib.Path
route = Path(sys.argv.pop()).resolve().parents[1] / 'skills/orchestrate/scripts/route.mjs'

class Milestone(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.env = {k:v for k,v in os.environ.items() if not k.startswith(('CENCI_', 'HC_', 'GIT_'))}
        self.env.update(PATH=str(self.root)+':'+os.environ['PATH'], CODEX_THREAD_ID='initial')
        self.git('init', '-q')
        self.git('remote', 'add', 'origin', 'https://github.com/org/demo.git')
        self.stub('gh', """
if sys.argv[1:3]==['pr','list']:
    print(Path('prs').read_text())
elif 'milestone=28' in sys.argv[2]:
    issues=json.loads(Path('issues').read_text())
    print(json.dumps(issues[:4]))
    print(json.dumps(issues[4:]))
elif '/dependencies/blocked_by' in sys.argv[2]:
    print(json.dumps(json.loads(Path('blocks').read_text()).get(sys.argv[2].split('/')[4],[])))
else: sys.exit(9)
""")
        self.stub('herdr-core', """
tabs=json.loads(Path('tabs').read_text())
if sys.argv[1]=='ls':
    print(json.dumps(dict(terminals=[{k:t[k] for k in ('address','name','state','status')}
          for t in tabs if '--all' in sys.argv or t['state']=='live'])))
elif sys.argv[1]=='get': print(json.dumps(next(t for t in tabs if sys.argv[2] in [t['name'],t['address']])))
elif sys.argv[1]=='run':
    name=sys.argv[sys.argv.index('--name')+1]
    addr='t'+str(len(tabs)+1)
    tabs.append(dict(name=name,pid=int(os.environ['TEST_PID']),address=addr,argv=sys.argv[sys.argv.index('--')+1:],
                     created_ms=100+len(tabs),state='live',status=dict(state='working')))
    Path('tabs').write_text(json.dumps(tabs))
    if Path('lost').exists(): sys.exit(1)
    print(json.dumps(dict(address=addr)))
else: sys.exit(8)
""")
        self.env.update(TEST_PID=str(os.getpid()))
        self.issues = [dict(number=i,state='open',milestone=dict(number=28),labels=[dict(name='Refined')] if i<6 else [],
                            sub_issues_summary=dict(total=0)) for i in range(1,11)]
        self.write('issues',self.issues)
        self.write('blocks',{})
        self.write('prs',[])
        self.write('tabs',[])

    def stub(self,name,code):
        p=self.root/name
        p.write_text('#!/usr/bin/env python3\nimport sys,json,os\nfrom pathlib import Path\n'+code)
        p.chmod(0o700)

    def git(self,*args):
        subprocess.run(['git',*args],cwd=self.root,env=self.env,check=True)

    def write(self,name,data):
        (self.root/name).write_text(json.dumps(data))

    def tabs(self):
        return json.loads((self.root/'tabs').read_text())

    def call(self,*args,data='',ok=True):
        p=subprocess.run(['node',route,*map(str,args)],input=data,cwd=self.root,env=self.env,
                         capture_output=True,text=True)
        self.assertEqual(p.returncode==0,ok,(args,p.stderr))
        return p.stdout.strip()

    def ms(self,op,*args,**kw):
        raw=self.call('milestone',op,28,*args,**kw)
        return json.loads(raw) if raw else None

    def prepare(self,i,paths,action=None,**kw):
        stage=action or ('implement' if i<6 else 'refine')
        self.call('bind',i,stage)
        self.ms('set',i,stage,data=json.dumps(paths),**kw)

    def test_capacity_restart_overlap_and_priority(self):
        grant=self.ms('start','pull')
        self.assertEqual((grant['workers'],grant['implementations']),(5,2))
        self.ms('start','review',ok=False)
        self.prepare(6,[])
        for i in (1,2,3,4,5): self.prepare(i,['src/a'] if i==2 else ['src/a/b'] if i==1 else [f'src/{i}'])
        for i in (7,8,9): self.prepare(i,[])
        self.write('blocks',{'3':[dict(state='open')]})
        self.call('open',6,'refine','standard',ok=False)
        self.call('open',1,'implement','standard')
        self.env['CODEX_THREAD_ID']='restart'
        self.assertEqual(self.ms('next')['launch']['id'],'4')
        self.call('open',4,'implement','standard')
        for i in (6,7,8): self.call('open',i,'refine','standard')
        tabs=self.tabs()
        for row,state in zip(tabs,['working','done','blocked','idle','working']):
            row['status']['state']=state
        self.write('tabs',tabs)
        status=self.ms('next')
        self.assertEqual(status['open'],5)
        self.assertIsNone(status['launch'])
        self.assertEqual([(r['id'],r['action']) for r in status['attention']],
                         [('4','question'),('6','question'),('7','inspect')])
        self.assertEqual(status['writers'],2)
        pairs = [part for i in ('1','4','6','7','8') for part in (i,status['progress'][i]['handle'])]
        tabs[0]['created_ms']+=1
        self.write('tabs',tabs)
        ready=json.loads(self.call('attention',*pairs))
        self.assertEqual([(r['id'],r['action']) for r in ready],
                         [('1','reconcile'),('4','question'),('6','question'),('7','inspect')])
        tabs[0]['created_ms']-=1
        # A helper can be waiting for input while its parent is still working.
        tabs[0]['records']={'helper':dict(state='blocked')}
        self.write('tabs',tabs)
        self.assertEqual(self.ms('next')['attention'][0]['id'],'1')
        self.ms('limits',2,1)
        self.assertTrue(self.ms('next')['drain'])
        self.call('open',9,'refine','standard',ok=False)
        self.assertEqual(len(self.tabs()),5)
        self.ms('revoke')
        self.assertIsNone(self.ms('next')['launch'])
        self.call('open',9,'refine','standard',ok=False)

    def test_lost_launch_is_reserved_even_after_restart(self):
        self.ms('start','review',3,1)
        self.prepare(1,['a'])
        (self.root/'lost').touch()
        self.call('open',1,'implement','standard',ok=False)
        self.env['CODEX_THREAD_ID']='resumed'
        self.call('open',1,'implement','standard',ok=False)
        self.assertEqual(len(self.tabs()),1)
        self.assertIn('reconcile',[item['action'] for item in self.ms('next')['attention']])
        self.ms('recover',1,ok=False)
        env=dict(self.env,HC_TERMINAL_ID='t1',HC_TERMINAL_SOCKET='/tmp/sock')
        env['CENCI_RESERVATION']=self.tabs()[0]['argv'][-1].split('=')[1]
        subprocess.run(['node',route,'register','1','implement','claude','herdr'],env=env,cwd=self.root,
                       capture_output=True,check=True)
        handle=self.ms('recover',1)['handle']
        recovered=self.ms('next')
        self.assertEqual(recovered['progress']['1']['handle'],handle)
        self.assertEqual(recovered['attention'],[])
        self.assertEqual((recovered['open'],recovered['writers']),(1,1))
        self.assertEqual(len(self.tabs()),1)

    def test_lost_launch_finishes_before_reconciliation(self):
        self.ms('start','pull')
        self.prepare(1,['a'])
        (self.root/'lost').touch()
        self.call('open',1,'implement','standard',ok=False)
        env=dict(self.env,HC_TERMINAL_ID='t1',HC_TERMINAL_SOCKET='/tmp/sock')
        env['CENCI_RESERVATION']=self.tabs()[0]['argv'][-1].split('=')[1]
        subprocess.run(['node',route,'register','1','implement','claude','herdr'],env=env,cwd=self.root,
                       capture_output=True,check=True)
        tabs=self.tabs()
        tabs[0].update(state='finished',created_ms=999)
        self.write('tabs',tabs)
        self.ms('recover',1,ok=False)
        tabs[0]['created_ms']=100
        self.write('tabs',tabs)
        self.env['CODEX_THREAD_ID']='resumed'
        handle=self.ms('recover',1)['handle']
        self.assertEqual(self.ms('next')['attention'][0]['handle'],handle)
        self.call('open',1,'implement','standard',ok=False)
        self.ms('set',1,'done',data='[]')
        self.assertEqual(len(self.tabs()),1)

    def test_early_failure_needs_exact_core_launch_record(self):
        self.ms('start','pull')
        self.prepare(1,['a'])
        (self.root/'lost').touch()
        self.call('open',1,'implement','standard',ok=False)
        tabs=self.tabs()
        tabs[0].update(state='finished',reason='exited',exit_code=1)
        last=tabs[0]['argv'][-1]
        tabs[0]['argv'][-1]='wrong'
        self.write('tabs',tabs)
        self.ms('recover',1,ok=False)
        tabs[0]['argv'][-1]=last
        self.write('tabs',tabs)
        self.assertEqual(self.ms('recover',1)['status'],'exited-before-registration')
        self.assertIsNone(self.ms('next')['launch'])
        self.ms('set',1,'implement',data='["a"]')
        self.assertEqual(self.ms('next')['launch']['id'],'1')

    def test_ownership_human_gate_native_blocks_and_fresh_reads(self):
        self.ms('start','merge')
        for i in range(1,6): self.prepare(i,[f'src/{i}'])
        self.ms('set',1,'human',data='[]')
        self.write('blocks',{'2':[dict(state='open')]})
        self.write('prs',[dict(number=51,closingIssuesReferences=[dict(number=3,url='https://github.com/org/demo/issues/3')])])
        self.issues[3]['sub_issues_summary']['total']=2
        self.write('issues',self.issues)
        self.git('-c','user.name=Test','-c','user.email=test@example.org','commit','--allow-empty','-qm','base')
        self.git('worktree','add','-qb','feature/5-existing','.worktrees/5-existing')
        self.assertIsNone(self.ms('next')['launch'])
        self.write('blocks',{'2':[dict(state='closed')]})
        self.assertEqual(self.ms('next')['launch']['id'],'2')
        self.write('blocks',{'2':[dict(state='unknown')]})
        self.call('open',2,'implement','standard',ok=False)
        self.ms('set',1,'implement',data='["../a"]',ok=False)
        self.assertEqual(self.tabs(),[])

    def test_fresh_ownership_and_hold_labels_block_admission(self):
        self.ms('start','pull')
        self.prepare(1,['a'])
        self.assertEqual(self.ms('next')['launch']['id'],'1')
        for label in ('Working','Input Needed','In Review','Implemented','plan-invalid','Planned'):
            self.issues[0]['labels']=[dict(name='Refined'),dict(name=label)]
            self.write('issues',self.issues)
            self.call('open',1,'implement','standard',ok=False)
        self.assertEqual(self.tabs(),[])

    def test_reopened_member_and_scope_change(self):
        self.write('issues',self.issues[:2])
        self.ms('start','pull')
        self.prepare(1,['a'])
        self.prepare(2,['b'])
        self.issues[0]['state']='closed'
        self.write('issues',self.issues[:1])
        self.ms('set',1,'done',data='[]')
        self.ms('set',1,'removed',data='[]',ok=False)
        self.ms('set',2,'removed',data='[]')
        self.issues[0]['state']='open'
        self.write('issues',self.issues[:1])
        self.assertEqual(self.ms('next')['attention'][0]['issue'],'1')
        self.ms('end',ok=False)
        self.issues[0]['state']='closed'
        self.write('issues',self.issues[:1])
        self.assertTrue(self.ms('end')['ended'])

    def test_racing_launches_and_handoff(self):
        self.ms('start','pull')
        self.prepare(1,['a'])
        def launch(_):
            return subprocess.run(['node',route,'open','1','implement','standard'],env=self.env,
                                  cwd=self.root,capture_output=True).returncode
        with concurrent.futures.ThreadPoolExecutor(2) as pool:
            self.assertEqual(sorted(pool.map(launch,range(2))),[0,2])
        tabs=self.tabs()
        self.assertEqual(len(tabs),1)
        tabs[0]['state']='finished'
        self.write('tabs',tabs)
        self.assertEqual(self.ms('next')['attention'][0]['action'],'handoff')
        self.call('open',1,'implement','standard',ok=False)
        self.ms('set',1,'done',data='[]')
        self.assertIsNone(self.ms('next')['launch'])
        self.ms('end',ok=False)

    def test_explicit_reuse_requires_the_same_retained_tree_and_authorized_command(self):
        self.ms('start','pull')
        self.prepare(1,['src'])
        self.git('-c','user.name=Test','-c','user.email=test@example.org','commit','--allow-empty','-qm','base')
        self.git('worktree','add','-qb','feature/1-existing','.worktrees/1-existing')
        self.assertIsNone(self.ms('next')['launch'])
        self.ms('reuse',1,'a'*64)
        self.call('invoke',1,'implement','standard',data='/cenci:implement 1 --orchestrated=new',ok=False)
        self.assertEqual(self.ms('next')['launch']['id'],'1')
        self.git('-C','.worktrees/1-existing','-c','user.name=Test','-c','user.email=test@example.org',
                 'commit','--allow-empty','-qm','externally changed')
        self.assertIsNone(self.ms('next')['launch'])
        self.assertEqual(self.tabs(),[])

    def test_authorized_plan_before_first_worktree(self):
        self.ms('start','pull')
        self.prepare(1,['src'])
        labels=self.issues[0]['labels']
        labels.append(dict(name='Planned'))
        self.write('issues',self.issues)
        self.stub('cenci', """
assert sys.argv[1:]==['pipeline','plan-check','1','--require-authorized']
print(Path('check').read_text())
""")
        self.assertIsNone(self.ms('next')['launch'])
        pin='a'*64
        pipeline=dict(stage='waiting_for_plan_approval',worktreeRegistered=False)
        result=dict(decision='resume',plan=dict(ticketId=1,authorizedSha256=pin),pipeline=pipeline,
                    artifacts=['.plans/1-story.md'],warnings=[],errors=[])
        for bad in [dict(decision='none'), dict(artifacts=[]), dict(pipeline=dict(pipeline,branch='feature/1-other')),
                    dict(artifacts=[None]), dict(pipeline=dict(pipeline,prNumber=73)), dict(warnings=['ambiguous']),
                    dict(plan=dict(ticketId=1)), dict(plan=dict(ticketId=1,authorizedSha256='bad')),
                    dict(plan=dict(ticketId=2,authorizedSha256=pin)),
                    dict(pipeline=dict(pipeline,worktreeRegistered=True)), dict(errors=['held'])]:
            self.write('check',dict(result,**bad))
            blocked=self.ms('next')
            self.assertIsNone(blocked['launch'])
            self.assertEqual(blocked['attention'][0]['action'],'reconcile')
            self.assertNotIn('authorizedSha256',blocked['attention'][0])
            self.ms('reuse',1,pin,ok=False)
        self.write('check',result)
        ready=self.ms('next')
        self.assertIsNone(ready['launch'])
        row=ready['attention'][0]
        self.assertEqual((row['action'], row['authorizedSha256']),('resume',pin))
        self.ms('reuse',1,row['authorizedSha256'])
        self.assertEqual(self.ms('next')['launch']['id'],'1')
        for label in ('Working','Input Needed'):
            labels.append(dict(name=label))
            self.write('issues',self.issues)
            self.assertIsNone(self.ms('next')['launch'])
            labels.pop()
        self.write('issues',self.issues)
        def launch(value,ok=False):
            self.call('invoke',1,'implement','standard',data='/cenci:implement 1 --orchestrated='+value,ok=ok)
        launch('new')
        launch('b'*64)
        self.write('check',dict(result,plan=dict(ticketId=1,authorizedSha256='b'*64)))
        launch(pin)
        self.assertEqual(self.tabs(),[])
        self.write('check',result)
        launch(pin,ok=True)
        self.assertEqual(len(self.tabs()),1)
        self.assertFalse((self.root/'.worktrees').exists())

    def test_first_checkout_appearing_after_pin_blocks_launch(self):
        self.ms('start','pull')
        self.prepare(1,['src'])
        self.issues[0]['labels'].append(dict(name='Planned'))
        self.write('issues',self.issues)
        self.stub('cenci', """print(json.dumps(dict(decision='stale',plan=dict(ticketId=1,authorizedSha256='a'*64),
            pipeline=dict(stage='plan_approved',worktreeRegistered=False),artifacts=['p'],warnings=[],errors=[])))""")
        self.ms('reuse',1,'a'*64)
        self.git('-c','user.name=Test','-c','user.email=test@example.org','commit','--allow-empty','-qm','base')
        self.git('worktree','add','-qb','feature/1-existing','.worktrees/1-existing')
        self.assertIsNone(self.ms('next')['launch'])
        self.call('invoke',1,'implement','standard',data='/cenci:implement 1 --orchestrated='+'a'*64,ok=False)
        self.assertEqual(self.tabs(),[])

    def test_review_only_does_not_authorize_merge(self):
        self.ms('start','review')
        self.prepare(1,['src'])
        self.ms('authority',1,'merge',ok=False)
        self.ms('authority',1,'pull',ok=False)
        self.ms('note',1,data='reviewing head')
        self.assertEqual(self.ms('next')['progress']['1']['note'],'reviewing head')

    def test_existing_registered_tab_survives_start_and_cannot_reopen(self):
        self.call('bind',1,'implement')
        handle=self.call('open',1,'implement','standard')
        env=dict(self.env,HC_TERMINAL_ID='t1',HC_TERMINAL_SOCKET='/tmp/sock')
        registered=subprocess.run(['node',route,'register','1','implement','claude','herdr'],env=env,cwd=self.root,
                                  text=True,capture_output=True,check=True)
        worker=dict(self.env,CENCI_SANDBOX='1',CENCI_LAUNCH_ID=registered.stdout.strip())
        self.ms('start','pull')
        self.prepare(1,['lib'])
        self.prepare(2,['other'])
        self.assertIsNone(self.ms('next')['launch'])
        self.assertEqual(self.ms('recover',1)['handle'],handle)
        state=self.ms('next')
        self.assertEqual(state['progress']['1']['handle'],handle)
        self.assertEqual(state['attention'],[])
        self.assertEqual(state['launch']['id'],'2')
        self.call('open',1,'implement','standard',ok=False)
        self.assertEqual(len(self.tabs()),1)
        def verify():
            return subprocess.run(['node',route,'worker','1','implement','claude'],env=worker,cwd=self.root,
                                  capture_output=True).returncode
        self.assertEqual(verify(),0)
        self.ms('revoke')
        self.assertEqual(verify(),2)

    def test_two_issues_do_not_open_two_writers_for_the_same_pr(self):
        self.ms('start','pull')
        self.call('bind',71,'address-review')
        self.write('prs',[dict(number=71,closingIssuesReferences=[
          dict(number=i,url=f'https://github.com/org/demo/issues/{i}') for i in [1,2]])])
        self.ms('set',1,'ci-repair',71,data='["x"]')
        self.ms('set',2,'review',71,data='["x"]',ok=False)
        self.assertEqual(self.ms('next')['launch']['id'],'71')

unittest.main()
PY
