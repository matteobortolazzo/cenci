#!/usr/bin/env bash
# Simulated clients, sandbox, Core and GitHub. Real router, audit adapter,
# checkpoint, Stop hook, admission log, linked worktree, squash and ff pull.
set -eu
python3 - "$0" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest

flow = Path(sys.argv.pop()).resolve().parents[1]
route = flow / "skills/orchestrate/scripts/route.mjs"
checkpoint = flow / "codex/checkpoint.mjs"
thread = "019c2b54-9913-711e-a615-7c58ac3469ac"
branch = "feature/42-normalize"


class Delivery(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name).resolve()
        self.repo = self.home / "repo"
        self.peer = self.home / "peer"
        self.tree = self.repo / ".worktrees/42-normalize"
        self.env = dict(PATH=f"{self.home}:{os.environ['PATH']}", HOME=str(self.home),
                        GIT_ALLOW_PROTOCOL="file", CODEX_THREAD_ID="coordinator-original",
                        GIT_AUTHOR_NAME="Fixture", GIT_COMMITTER_NAME="Fixture",
                        GIT_AUTHOR_EMAIL="fixture@example.org", GIT_COMMITTER_EMAIL="fixture@example.org",
                        TEST_PID=str(os.getpid()), BRANCH=branch)
        self.call("git", "init", "-qb", "main", self.peer, cwd=self.home)
        (self.peer / ".gitignore").write_text(".plans/\n.cenci/\n.worktrees/\n")
        self.call("git", "add", ".gitignore", cwd=self.peer)
        self.call("git", "commit", "-qm", "base", cwd=self.peer)
        self.call("git", "clone", "-qo", "fixture", self.peer, self.repo, cwd=self.home)
        self.call("git", "remote", "add", "origin", "https://github.com/org/demo.git")
        self.tabs = self.home / "tabs"
        self.tabs.write_text("[]")
        self.stub("herdr-core", """
tabs = json.loads((home / "tabs").read_text())
if args[0] == "ls":
    print(json.dumps(dict(terminals=tabs)))
elif args[0] == "get":
    print(json.dumps(next(t for t in reversed(tabs) if args[1] in (t["address"], t["name"]))))
elif args[0] == "run":
    name = args[args.index("--name") + 1]
    assert not any(t["name"] == name and t["state"] == "live" for t in tabs)
    argv = args[args.index("--") + 1:]
    addr = "t" + str(len(tabs) + 1)
    app = "codex" if argv[2] == "codex" else "claude-code"
    tabs.append(dict(name=name, address=addr, pid=int(os.environ["TEST_PID"]), created_ms=100+len(tabs),
                     state="live", status=dict(state="idle", app=app), turn=0, stage=argv[5], records={}))
    (home / "tabs").write_text(json.dumps(tabs))
    subprocess.run(argv, check=True, env=dict(os.environ, HC_TERMINAL_ID=addr,
                   HC_TERMINAL_SOCKET=str(home / "socket")))
    print(json.dumps(dict(address=addr)))
elif args[0] == "read":
    print(tabs[-1]["message"] + "\\n─────\\n❯ \\n─────")
elif args[0] == "send" and args[1:] == ["--", tabs[-1]["address"], "/exit"]:
    assert tabs[-1]["status"]["state"] == "done"
    tabs[-1]["state"] = "finished"
    (home / "tabs").write_text(json.dumps(tabs))
elif args[0] == "send":
    assert args[1:5] == ["--if", "idle", "--", tabs[-1]["address"]]
    assert tabs[-1]["status"]["state"] == "idle" and args[5].startswith("$cenci:refine 42 --delegated=")
    with (home / "sent").open("x") as out: out.write(args[5])
else: sys.exit(9)
""")
        self.stub("cenci", """
if args[0] == "audit":
    root = str(Path.cwd())
    print(json.dumps(dict(basis="planned", agent=args[2], scope="repo", repoRoot=root,
        workspace=dict(hostPath=root, containerPath="/workspace", readOnly=False),
        mounts=[dict(kind="workspace", source=root, destination="/workspace", readOnly=False)],
        env=[], forwardedEnv=[], boundaryWeakenings=[], credentialSources=[dict(type="azure", staged=False)],
        azureCredentials=dict(staged=False, reason="not-requested"))))
elif args[0] == "open":
    assert args[1:] == ["--agent","codex"] or (args[1:5] == ["cf","--","--prompt-suggestions","off"] and len(args) == 6)
    (home / "launch").write_text(os.environ["CENCI_RUN_LAUNCH_ID"])
    if args[1] == "cf": (home / "prompt").write_text(args[5])
elif args == ["pipeline", "plan-check", "42", "--require-authorized"]:
    print((home / "plan-check").read_text())
else: sys.exit(8)
""")
        self.stub("gh", """
peer = home / "peer"
def git(*a):
    return subprocess.check_output(["git", *a], cwd=peer, text=True).strip()
def once(key):
    with (home / "mutations").open("a") as out: print(key, file=out)
    (home / key).touch(exist_ok=False)
merged = (home / "merged").exists()
labels = [dict(name="Refined")] if (home / "published").exists() else []
if (home / "plan-check").exists(): labels.append(dict(name="Planned"))
issue = dict(number=42, title="Normalize names", body="Trim and lowercase", updatedAt="2026-03-19T10:00:00Z",
             milestone=dict(number=28), state="closed" if merged else "open",
             labels=labels, sub_issues_summary=dict(total=0))
if labels: issue["body"] = (home / "saved-body").read_text()
pr = dict(number=73, closingIssuesReferences=[dict(number=42, url="https://github.com/org/demo/issues/42")])
def page(items):
    assert "--paginate" in args
    print(json.dumps([items] if "--slurp" in args else items))
if args[0] == "api" and "milestone=28" in args[1]:
    page([] if (home / "removed").exists() else [issue])
elif args[0] == "api" and "/42/dependencies/blocked_by" in args[1]:
    state = "closed" if (home / "dependency-closed").exists() else "open"
    page([dict(number=40,state=state)])
elif args[:3] == ["issue", "view", "42"]:
    print(json.dumps(dict(issue, state="CLOSED" if (home/"auto-closed").exists() else issue["state"].upper())))
elif args[:3] == ["issue", "edit", "42"]:
    assert args[-2:] == ["--add-label", "Refined"]
    body = Path(args[args.index("--body-file")+1]).read_text()
    assert "Bound: <=" in body and "CENCI-HANDOFF" not in body
    (home / "saved-body").write_text(body)
    once("published")
elif args[:2] == ["pr", "create"]:
    assert labels and git("rev-parse", os.environ["BRANCH"])
    once("created")
    print(json.dumps(pr))
elif args[:2] == ["pr", "list"]:
    print(json.dumps([pr] if (home / "created").exists() and not merged else []))
elif args[0] == "pr" and args[2] == "73" and (home / "created").exists():
    head = git("rev-parse", os.environ["BRANCH"])
    if args[1] == "view":
        print(json.dumps(dict(pr, headRefOid=head, state="MERGED" if merged else "OPEN",
              mergeCommit=dict(oid=git("rev-parse","main")) if merged else None)))
    elif args[1] == "checks":
        assert args[-2:] == ["--json", "bucket,name,state"]
        source = git("show", head + ":normalize.py")
        ok = not subprocess.run([sys.executable, "-c", source + "\\nassert normalize(' A ') == 'a'"]).returncode
        if ok: (home / "passed").write_text(head)
        print(json.dumps([dict(bucket="pass" if ok else "fail", name="normalize", state="SUCCESS" if ok else "FAILURE")]))
        sys.exit(0 if ok else 1)
    elif args[1] == "merge":
        assert args[3:] == ["--repo", "org/demo", "--squash", "--match-head-commit", head]
        assert (home / "passed").read_text() == (home / "reviewed").read_text() == head
        git("merge", "--squash", head)
        git("commit", "-qm", "Normalize names (#73)")
        once("merged")
    else: sys.exit(7)
else: sys.exit(6)
""")

    def stub(self, name, code):
        file = self.home / name
        file.write_text("#!/usr/bin/env python3\nimport json, os, subprocess, sys\nfrom pathlib import Path\n"
                        "home = Path(os.environ['HOME'])\nargs = sys.argv[1:]\n" + code)
        file.chmod(0o700)

    def call(self, *args, data="", cwd=None, worker=False, code=0):
        p = subprocess.run(args, env=self.worker if worker else self.env, cwd=cwd or self.repo,
                           input=data, capture_output=True, text=True)
        self.assertEqual(p.returncode, code, (args, p.stderr))
        return p.stdout.strip()

    def cli(self, *args, **kw):
        return self.call("node", route, *args, **kw)

    def ms(self, op, *args, **kw):
        return json.loads(self.cli("milestone", op, "28", *args, **kw))

    def stage(self, stage, target="42", context=""):
        pr = (target,) if target != "42" else ()
        self.ms("set", "42", stage, *pr, data='["normalize.py"]')
        return self.launch(stage, target, context)

    def launch(self, stage, target, context):
        self.assertEqual(self.ms("next")["launch"], dict(issue="42", id=target, stage=stage))
        args = (target, stage, "standard")
        if stage == "refine":
            handle = self.cli("open", *args)
        else:
            handle = self.cli("invoke", *args, data=f"/cenci:{stage} {target}" + context)
        self.worker = dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=(self.home / "launch").read_text(),
                           CODEX_THREAD_ID=thread, CLAUDE_PLUGIN_ROOT=str(flow))
        if stage != "refine":
            digest = (self.home / "prompt").read_text().split("--invocation=")[1]
            self.assertEqual(self.cli("delivery", target, handle), "unconfirmed")
            receipt = json.loads(self.cli("pickup", target, stage, digest, worker=True))
            self.assertEqual(receipt["command"] + (" " + receipt["constraints"] if receipt["constraints"] else ""),
                             f"/cenci:{stage} {target}" + context)
            self.assertEqual(self.cli("delivery", target, handle), "picked-up")
        return handle

    def finish(self, handle):
        tabs = json.loads(self.tabs.read_text())
        tabs[-1]["state"] = "finished"
        self.tabs.write_text(json.dumps(tabs))
        item = self.ms("next")["attention"][0]
        self.assertEqual((item["action"], item["handle"]), ("handoff", handle))

    def attended(self):
        # A previous attended session already prepared the proposal.
        launch = self.cli("register", "42", "refine", "codex")
        self.worker = dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=launch)
        rel = ".plans/codex/refine-42.md"
        source = self.repo / rel
        source.parent.mkdir()
        old = self.cli("header", "refine", "42", worker=True) + (
            "\n## Approved Plan\n### Size Estimate: S\nBound: invalid sentence\n"
            "Rationale: one function\nTrim and lowercase.\n## Choices\nNo new dependencies\n")
        source.write_text(old)
        pin = self.call("node", checkpoint, "digest", rel)
        def ck(op, *args, **kw):
            return self.call("node", checkpoint, op, ".cenci/checkpoints/refine-42.json",
                             "refine", "42", *args, worker=True, **kw)
        ck("init", "planned", "--plan-path", rel, "--plan-digest", pin)
        ck("block", "apply")
        return ck, source, pin, old

    def refine(self, ck, source, pin, old):
        handle = self.stage("refine")
        config = self.repo / ".cenci/config.json"
        config.write_text('{"refinement":{"autonomy":"lean","confirmBeforeApply":true}}')
        self.cli("grant-refine", "42", handle, pin, code=2)
        config.write_text('{"refinement":{"autonomy":"lean","confirmBeforeApply":false}}')
        (self.home / "removed").touch()
        self.cli("grant-refine", "42", handle, pin, code=2)
        (self.home / "removed").unlink()
        self.cli("grant-refine", "42", handle, pin)
        self.cli("send", "42", handle, data=f"$cenci:refine 42 --delegated={handle} Apply orchestrate L stories.")
        history = self.home / ".codex/sessions/2026/12/28" / f"rollout-fixture-{thread}.jsonl"
        history.parent.mkdir(parents=True)
        history.write_text(json.dumps(dict(type="session_meta", payload=dict(id=thread))) + "\n" +
                           json.dumps(dict(type="event_msg", payload=dict(type="task_started", turn_id="1",
                                      collaboration_mode_kind="default"))) + "\n")
        self.assertEqual(self.cli("delegated-mode", "42", handle, worker=True), "default")
        self.cli("pickup", "42", "refine", handle, worker=True)
        self.assertEqual(self.cli("delivery", "42", handle), "picked-up")
        args = ("revise-refine", "42", handle, pin, "repair")
        fixed = json.loads(self.cli(*args, worker=True))
        self.env["CODEX_THREAD_ID"] = "coordinator-restart"
        self.assertEqual(self.cli("recover", "42", "refine"), handle)
        self.assertEqual(self.ms("next")["attention"][0]["handle"], handle)
        self.cli("open", "42", "refine", "standard", code=2)
        self.assertEqual(json.loads(self.cli(*args, worker=True)), fixed)
        self.assertEqual(source.read_text(), old)
        self.assertNotEqual(fixed["planDigest"], pin)
        self.assertEqual(json.loads(ck("verify"))["planDigest"], fixed["planDigest"])
        ck("advance", "apply")
        body = (self.repo / fixed["planPath"]).read_text().split("## Approved Plan\n")[1].split("## Choices\n")[0]
        proposal = self.home / "proposal"
        proposal.write_text(body)
        self.call("gh", "issue", "edit", "42", "--body-file", proposal, "--add-label", "Refined", worker=True)
        self.assertEqual(json.loads(self.call("gh", "issue", "view", "42"))["body"], body)
        ck("complete", "apply")
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "implement")
        self.finish(handle)

    def answer(self, handle):
        tabs = json.loads(self.tabs.read_text())
        tabs[-1].update(turn=1, status=dict(app="claude-code", state="done"))
        self.tabs.write_text(json.dumps(tabs))
        hooks = json.loads((flow / "hooks/hooks.json").read_text())["hooks"]["Stop"]
        [hook] = [h for group in hooks for h in group["hooks"] if "question-hook.mjs" in h["command"]]
        self.assertTrue(hook["asyncRewake"])
        with subprocess.Popen(["sh", "-c", hook["command"]], cwd=self.repo, env=self.worker, text=True,
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as p:
            try:
                p.stdin.write(json.dumps(dict(hook_event_name="Stop", session_id="worker",
                              last_assistant_message="CENCI-QUESTION\n1. Use a library or the standard library?")))
                p.stdin.close()
                p.stdin = None
                self.assertEqual(self.ms("next")["attention"][0]["action"], "question")
                for _ in range(20):
                    q = json.loads(self.cli("question", "42", handle))
                    if q: break
                    time.sleep(.025)
                self.assertIn("standard library", q["question"])
                answer = ("answer", "42", handle, q["token"])
                self.cli(*answer, data="1. Use the standard library.")
                self.cli(*answer, data="Duplicate", code=2)
                _, err = p.communicate(timeout=5)
                self.assertEqual(p.returncode, 2)
                self.assertIn("Use the standard library.", err)
            finally:
                if p.poll() is None: p.terminate()

    def write(self, expression):
        (self.tree / "normalize.py").write_text("def normalize(value):\n    return " + expression + "\n")
        self.call("git", "add", "normalize.py", cwd=self.tree)
        self.call("git", "commit", "-qm", "Update normalization", cwd=self.tree)
        self.call("git", "push", "-q", "fixture", branch, cwd=self.tree)

    def test_delivery(self):
        self.cli("bind", "42", "refine")
        existing = self.attended()
        grant = self.ms("start", "pull", "5", "2")
        self.assertEqual((grant["workers"], grant["implementations"]), (5, 2))
        self.ms("set", "42", "refine", data="[]")
        self.assertIsNone(self.ms("next")["launch"])
        self.cli("open", "42", "refine", "standard", code=2)
        (self.home / "dependency-closed").touch()
        self.refine(*existing)
        h = self.stage("implement", context=" --orchestrated=new Apply orchestrate L stories. " + "Constraints " * 400)
        self.answer(h)
        self.call("git", "worktree", "add", "-qb", branch, self.tree)
        self.write("value")
        pr = json.loads(self.call("gh", "pr", "create", "--head", branch, worker=True))
        self.finish(h)
        self.assertEqual(pr["number"], 73)
        self.cli("bind", "73", "address-review")
        h = self.stage("review", "73")
        self.assertNotIn(".strip()", (self.tree / "normalize.py").read_text())
        self.finish(h)
        h = self.stage("address-review", "73")
        self.write("value.strip()")
        self.finish(h)
        checks = ("gh", "pr", "checks", "73", "--json", "bucket,name,state")
        self.assertEqual(json.loads(self.call(*checks, code=1))[0]["bucket"], "fail")
        h = self.stage("ci-repair", "73")
        self.write("value.strip().lower()")
        self.finish(h)
        head = self.call("git", "rev-parse", "HEAD", cwd=self.tree)
        self.assertEqual(json.loads(self.call("gh", "pr", "view", "73"))["headRefOid"], head)
        self.assertIn(".strip().lower()", (self.tree / "normalize.py").read_text())
        (self.home / "reviewed").write_text(head)
        self.assertEqual([row["bucket"] for row in json.loads(self.call(*checks))], ["pass"])
        status = self.ms("next")
        self.assertEqual((status["open"], status["grant"]["through"]), (0, "pull"))
        self.assertEqual(self.ms("authority", "42", "merge")["through"], "pull")
        self.call("gh", "pr", "merge", "73", "--repo", "org/demo", "--squash", "--match-head-commit", head)
        pr = json.loads(self.call("gh", "pr", "view", "73"))
        self.assertEqual((pr["state"], pr["headRefOid"]), ("MERGED", head))
        self.assertFalse(self.call("git", "status", "--porcelain"))
        self.assertEqual(self.ms("authority", "42", "pull")["through"], "pull")
        self.call("git", "pull", "--ff-only")
        self.call("git", "merge-base", "--is-ancestor", pr["mergeCommit"]["oid"], "HEAD")
        self.assertEqual((self.repo / "normalize.py").read_bytes(), (self.tree / "normalize.py").read_bytes())
        self.ms("set", "42", "done", data="[]")
        self.assertTrue(self.ms("end")["ended"])
        self.assertEqual((self.home / "mutations").read_text().splitlines(), ["published","created","merged"])
        self.assertEqual([t["stage"] for t in json.loads(self.tabs.read_text())],
                         ["refine","implement","review","address-review","ci-repair"])

    def claude_done(self, message):
        tabs = json.loads(self.tabs.read_text())
        tabs[-1].update(turn=1, status=dict(app="claude-code", state="done"),
                        status_ms=int(time.time()*1000), message=message)
        self.tabs.write_text(json.dumps(tabs))
        self.call("node", route.with_name("question-hook.mjs"), worker=True, data=json.dumps(dict(
            hook_event_name="Stop", session_id="worker", last_assistant_message=message)))

    def planner_handoff(self, approved_before_release):
        self.cli("bind", "42", "implement")
        self.ms("start", "pull")
        (self.home / "dependency-closed").touch()
        (self.home / "published").touch()
        (self.home / "saved-body").write_text("Trim and lowercase")
        handle = self.stage("implement", context=" --orchestrated=new")
        plan = self.repo / ".plans/42-normalize.md"
        plan.write_text("## Implementation Plan\nTrim and lowercase.\n")
        pin = hashlib.sha256(plan.read_bytes()).hexdigest()
        check = self.home / "plan-check"
        check.write_text(json.dumps(dict(errors=["held"])))

        def authorize():
            check.write_text(json.dumps(dict(decision="resume", plan=dict(ticketId=42, authorizedSha256=pin),
                pipeline=dict(stage="waiting_for_plan_approval", worktreeRegistered=False),
                artifacts=[".plans/42-normalize.md"], warnings=[], errors=[])))

        # Feed the actual worker instructions' closing lines to both the Stop hook and Core.
        phase = (flow / "skills/implement/phases/phase-1-plan.md").read_text()
        handoff = phase.partition("\n### Coordinated planning handoff\n")[2]
        self.assertIn("```text\n", handoff, "Missing coordinated planner response")
        tail = handoff.split("```text\n", 1)[1].split("\n```", 1)[0]
        self.claude_done(plan.read_text() + "\nHeld for review.\n" + tail)
        if approved_before_release:
            authorize()
        self.cli("finished", "42", handle, code=2)
        self.assertIsNone(self.ms("next")["launch"])
        self.cli("milestone", "set", "28", "42", "implement", data='["normalize.py"]', code=2)
        self.assertEqual(self.cli("release", "42", handle), "submitted")
        self.assertEqual(self.cli("finished", "42", handle), "finished")
        self.ms("set", "42", "implement", data='["normalize.py"]')
        if not approved_before_release:
            self.assertIsNone(self.ms("next")["launch"])
            self.cli("milestone", "reuse", "28", "42", pin, code=2)
            authorize()

        # Only the independent authorization check may supply the next invocation's digest.
        [row] = self.ms("next")["attention"]
        self.assertEqual((row["action"], row["authorizedSha256"]), ("resume", pin))
        self.ms("reuse", "42", row["authorizedSha256"])
        successor = self.launch("implement", "42", " --orchestrated=" + row["authorizedSha256"])
        self.assertNotEqual(handle, successor)
        self.assertEqual(len(json.loads(self.tabs.read_text())), 2)

    def test_approval_during_done_waits_for_planner_exit_before_resuming(self):
        self.planner_handoff(approved_before_release=True)

    def test_planner_exit_preserves_hold_until_separate_authorization(self):
        self.planner_handoff(approved_before_release=False)

    def test_eligible_worker_can_release_after_automatic_closure(self):
        self.cli("bind", "42", "refine")
        existing = self.attended()
        self.ms("start", "pull")
        (self.home / "dependency-closed").touch()
        self.refine(*existing)
        handle = self.stage("implement", context=" --orchestrated=new")
        (self.home/"auto-closed").touch()
        self.claude_done("Completed.\nCENCI-RELEASE")
        self.assertEqual(self.cli("release","42",handle),"submitted")
        self.assertEqual(self.cli("finished","42",handle),"finished")

    def test_rejected_invocation_reuses_assignment_after_handoff(self):
        self.cli("bind", "42", "implement")
        self.ms("start", "pull")
        (self.home / "dependency-closed").touch()
        (self.home / "published").touch()
        (self.home / "saved-body").write_text("verified")
        self.ms("set", "42", "implement", data='["file"]')
        self.cli("register", "42", "implement", "claude", code=2)
        handle = self.cli("invoke", "42", "implement", "standard",
                          data="/cenci:implement 42 --orchestrated=new")
        pin = (self.home / "prompt").read_text().split("--invocation=")[1]
        self.worker = dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=(self.home / "launch").read_text())
        self.cli("reject-invocation", "42", "implement", pin, worker=True)
        self.finish(handle)
        retry = ("retry", "42", handle, "standard")
        self.cli(*retry, code=2)
        self.ms("set", "42", "implement", data='["file"]')
        successor = self.cli(*retry)
        self.worker["CENCI_LAUNCH_ID"] = (self.home / "launch").read_text()
        new = (self.home / "prompt").read_text().split("--invocation=")[1]
        self.cli("pickup", "42", "implement", new, worker=True)
        self.assertEqual(self.cli("delivery", "42", successor), "picked-up")
        self.cli(*retry, code=2)
        self.assertEqual(len(json.loads(self.tabs.read_text())), 2)

    def test_revocation_prevents_pickup_and_new_grants(self):
        self.cli("bind", "42", "implement")
        self.ms("start", "pull")
        (self.home / "dependency-closed").touch()
        (self.home / "published").touch()
        (self.home / "saved-body").write_text("verified")
        self.ms("set", "42", "implement", data='["file"]')
        handle = self.cli("invoke", "42", "implement", "standard",
                          data="/cenci:implement 42 --orchestrated=new")
        pin = (self.home / "prompt").read_text().split("--invocation=")[1]
        self.worker = dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=(self.home / "launch").read_text())
        self.ms("revoke")
        self.cli("pickup", "42", "implement", pin, worker=True, code=2)
        self.assertEqual(self.ms("next")["attention"][0]["handle"], handle)

unittest.main()
PY
