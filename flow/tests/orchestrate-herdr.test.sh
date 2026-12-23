#!/usr/bin/env bash
# Drive the complete launcher in a disposable checkout, with stub Core and cenci.
set -euo pipefail
here="$(dirname "${BASH_SOURCE[0]}")" || exit 2
python3 - "$here/../skills/orchestrate/scripts/route.mjs" <<'PY'
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

route = Path(sys.argv.pop()).resolve()


class Herdr(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.env = dict(PATH=f"{self.root}:" + os.environ["PATH"], HOME=str(self.root))
        self.invoke("git", "init", "-q")
        self.invoke("git", "remote", "add", "origin", "https://github.com/org/demo.git")
        run = json.loads(self.cli("bind", "42", "refine", "codex", "claude"))["run"]
        self.live = dict(address="t1", pid=os.getpid(), name="cenci-" + run[:20],
                         created_ms=1234567, state="live")
        self.save()
        self.stub("tmux", "touch forbidden; exit 1")
        for binary in ("claude", "codex"):
            self.stub(binary, "touch forbidden; exit 1")
        self.stub("herdr-core", """
case "$1" in
  run)
    shift
    : > placement
    while [ "$1" != '--' ]; do
      if [ "$1" = --name ]; then [ "$2" = "$NAME" ]; fi
      if [ "$1" = --label ]; then printf '%s\\n' "$2" >> placement; shift; fi
      shift
    done
    shift
    if [ ! -f skip-audit ]; then
      if [ -f stripped-path ]; then PATH="$HOME/bin:/usr/bin:/bin"; fi
      HC_TERMINAL_ID=t1 HC_TERMINAL_SOCKET=/tmp/fake TMUX=stale TMUX_PANE=stale "$@"
    fi
    echo '{"address":"t1"}' ;;
  get)
    if [ "$2" = t9 ]; then
      [ "$HC_SOCKET" = /tmp/fake ] || exit 1
      cat caller
    else
      [ "$2" = t1 ] || [ "$2" = "$NAME" ]; cat terminal
      if [ -f next-terminal ]; then mv next-terminal terminal; fi
    fi ;;
  read) echo 'verified prompt'; if [ -f change ]; then echo '{}' > terminal; fi ;;
  send)
    [ "$2" = --if ] && [ "$3" = idle ] && [ "$4" = -- ] && [ "$5" = t1 ] &&
      [ "$#" = 6 ] || exit 2
    [ ! -f busy ] || exit 1
    if [ -n "${HC_TERMINAL_ID:-}" ]; then printf '<hc from="%s">' "$HC_TERMINAL_ID" > sent; exit; fi
    printf '%s' "$6" > sent
    [ ! -f lost-response ] ;;
  *) exit 2 ;;
esac
""")
        self.env["NAME"] = self.live["name"]
        self.env["AUDIT"] = json.dumps({
            "basis": "planned", "agent": "codex", "scope": "repo", "repoRoot": str(self.root),
            "workspace": {"hostPath": str(self.root), "containerPath": "/workspace", "readOnly": False},
            "mounts": [{"kind": "workspace", "source": str(self.root),
                        "destination": "/workspace", "readOnly": False}],
            "env": [], "forwardedEnv": [], "boundaryWeakenings": [],
            "azureCredentials": {"staged": False, "reason": "not-requested"},
            "credentialSources": [{"type": "azure", "staged": False}],
        })
        self.stub("cenci", """
case "$1" in
  audit) [ -z "${TMUX:-}${TMUX_PANE:-}${CENCI_LAUNCH_ID:-}" ] || exit 1; echo "$AUDIT" ;;
  open)
    [ "$#" = 2 ] && [ "$2" = "${EXPECT:-xa}" ] && [ -z "${TMUX:-}${TMUX_PANE:-}" ] && [ "${#CENCI_RUN_LAUNCH_ID}" = 32 ] || exit 1
    if [ -n "${ROUTE:-}" ]; then
      CENCI_SANDBOX=1 CENCI_LAUNCH_ID="$CENCI_RUN_LAUNCH_ID" node "$ROUTE" worker 42 "$STAGE" "$CLIENT" > verified
      # Bridge this mock container's private environment to its next CLI call.
      (umask 077; printf '%s' "$CENCI_RUN_LAUNCH_ID" > mock-launch)
    fi
    touch opened ;;
  *) exit 2 ;;
esac
""")

    def stub(self, name, body):
        file = self.root / name
        file.write_text("#!/bin/sh\nset -eu\n" + body)
        file.chmod(0o700)

    def save(self, **kw):
        app = "claude-code" if self.env.get("EXPECT") == "cf" else "codex"
        kw.setdefault("status", dict(state="idle", app=app))
        (self.root / "terminal").write_text(json.dumps({**self.live, **kw}))

    def sandbox(self):
        return patch.dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=(self.root / "mock-launch").read_text())

    def invoke(self, *args, data="", ok=True):
        p = subprocess.run(args, cwd=self.root, env=self.env, input=data, text=True, capture_output=True)
        self.assertEqual(p.returncode == 0, ok, (args, p.stderr))
        self.assertFalse((self.root / "forbidden").exists())
        if not ok:
            self.assertEqual(p.stdout, "")
        return p.stdout.strip()

    def cli(self, *args, **kw):
        return self.invoke("node", route, *args, **kw)

    def open(self, **kw):
        return self.cli("open", "42", "refine", "standard", **kw)

    def test_registration_finds_user_core_with_minimal_server_path(self):
        (self.root / "stripped-path").touch()
        for directory in ("bin", ".local/bin"):
            (self.root / directory).mkdir(parents=True)
        (self.root / ".local/bin/herdr-core").symlink_to(self.root / "herdr-core")
        for tool in ("node", "jq", "cenci"):
            target = shutil.which(tool, path=self.env["PATH"])
            (self.root / "bin" / tool).symlink_to(target)
        h = self.open()
        self.assertEqual(self.cli("inspect", "42", h), "t1")
        self.assertTrue((self.root / "opened").exists())

    def test_tab_in_callers_space_and_literal_plan_and_exit(self):
        self.env.update(HC_TERMINAL_ID="t9", HC_TERMINAL_SOCKET="/tmp/fake")
        space = "sp-1 $(touch forbidden) — work"
        (self.root / "caller").write_text(json.dumps(
            dict(address="t9", state="live", labels={"herdr.space": space, "herdr.tab": "old"})))
        h = self.open()
        self.assertEqual((self.root / "placement").read_text(), "herdr.space=" + space + "\n")
        text = "/plan $cenci:refine 42 Apply orchestrate L stories."
        self.cli("send", "42", h, data=text)
        self.assertEqual((self.root / "sent").read_text(), text)
        self.cli("send", "42", h, data="$cenci:refine apply 42", ok=False)
        self.cli("exit", "42", h)
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_following_the_documented_example_starts_the_assigned_workflow(self):
        guide = (route.parents[1] / "references/coordinate.md").read_text()
        example = guide.split("## Start and verify the worker\n")[1].split("### Recovery and release\n")[0]
        steps = []
        handle = None
        for line in example.splitlines():
            if not line.startswith(('node "', "printf ")):
                continue
            argv = shlex.split(line)
            data = ""
            if argv[0] == "printf":
                self.assertEqual(argv[:2], ["printf", "%s\\n"])
                self.assertEqual(argv[3], "|")
                data, argv = argv[2], argv[4:]
            self.assertEqual(argv[:2], ["node", "<installed-helper>/route.mjs"])
            args = [handle if arg == "<handle>" else arg for arg in argv[2:]]
            result = self.cli(*args, data=data)
            steps.append(args[0])
            if args[0] == "open":
                handle = result
            if args[0] == "send":
                self.assertTrue((self.root / "sent").read_text().startswith(
                    "/plan $cenci:refine 42 Apply orchestrate L stories."))
        self.assertEqual(steps, ["bind", "open", "inspect", "read", "delivery", "send", "delivery", "read"])

    def test_no_guessed_space_outside_the_app(self):
        self.open()
        self.assertEqual((self.root / "placement").read_text(), "")
        self.env.update(HC_TERMINAL_ID="t9", HC_TERMINAL_SOCKET="/tmp/fake")
        for i, labels in enumerate(({}, {"herdr.space": 7}, {"herdr.space": " "},
                                    {"herdr.space": "a\nb"}, {"herdr.space": "é" * 129})):
            self.save(created_ms=2000 + i)
            (self.root / "caller").write_text(json.dumps(
                dict(address="t9", state="live", labels=labels)))
            self.open()
            self.assertEqual((self.root / "placement").read_text(), "")

    def test_wrong_caller_or_conflicting_socket_never_launches(self):
        self.env.update(HC_TERMINAL_ID="t9", HC_TERMINAL_SOCKET="/tmp/fake")
        for addr, state in (("t8", "live"), ("t9", "finished")):
            (self.root / "caller").write_text(json.dumps(
                dict(address=addr, state=state, labels={"herdr.space": "s1"})))
            self.open(ok=False)
        self.env["HC_SOCKET"] = "/tmp/other"
        (self.root / "caller").write_text(json.dumps(
            dict(address="t9", state="live", labels={"herdr.space": "s1"})))
        self.open(ok=False)
        self.assertFalse((self.root / "placement").exists())

    def test_actual_launcher_recovery_input_and_new_generation(self):
        h = self.open()
        self.assertTrue((self.root / "opened").exists())
        self.assertEqual(self.cli("recover", "42", "refine"), h)
        self.assertEqual(self.cli("inspect", "42", h), "t1")
        self.assertEqual(self.cli("read", "42", h), "verified prompt")
        self.cli("recover", "42", "implement", ok=False)
        text = "/plan $cenci:refine 42 Apply orchestrate L stories. $(touch forbidden)"
        self.cli("send", "42", h, data=text)
        self.assertEqual((self.root / "sent").read_text(), text)
        self.cli("exit", "42", h)
        self.assertEqual((self.root / "sent").read_text(), "/exit")
        self.cli("finished", "42", h, ok=False)
        self.save(state="finished")
        self.assertEqual(self.cli("finished", "42", h), "finished")
        self.cli("recover", "42", "refine", ok=False)
        self.save(created_ms=1234568)
        self.cli("finished", "42", h, ok=False)
        second = self.open()
        self.assertNotEqual(second, h)
        self.assertEqual(self.cli("recover", "42", "refine"), second)
        self.cli("send", "42", h, data="stale", ok=False)
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_approval_then_fresh_apply_then_claude_without_tmux(self):
        self.env.update(ROUTE=str(route), STAGE="refine", CLIENT="codex")
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        def ck(action, *args):
            return self.invoke("node", checkpoint, action, ".cenci/checkpoints/refine-42.json",
                               "refine", "42", *args)
        def close(h):
            self.cli("exit", "42", h)
            self.save(state="finished", created_ms=self.live["created_ms"])
            self.cli("finished", "42", h)
            self.live["created_ms"] += 1
            self.save()

        h = self.open()
        self.cli("send", "42", h, data="/plan $cenci:refine 42 Apply orchestrate L stories.")
        with self.sandbox():
            approved = self.cli("header", "refine", "42") + "\nScope and acceptance criteria\n"
            attachment = self.root / "approved-plan.md"
            attachment.write_text(approved)
            self.assertEqual(self.cli("check", "refine", "42", attachment, data=approved), "persist-only")
            rel = ".plans/codex/refine-42.md"
            (self.root / rel).parent.mkdir()
            (self.root / rel).write_text(approved)
            digest = self.invoke("node", checkpoint, "digest", rel)
            ck("init", "planned", "--plan-path", rel, "--plan-digest", digest)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "await-human-apply")
        self.cli("open", "42", "implement", "standard", ok=False)
        close(h)

        fresh = self.open()
        self.assertNotEqual(h, fresh)
        self.cli("send", "42", fresh, data="$cenci:refine apply 42", ok=False)
        # Simulate the human apply worker's checkpoint and the GitHub read-back.
        with self.sandbox():
            ck("verify")
            ck("advance", "apply")
            self.stub("gh", """echo '{"number":42,"state":"OPEN","labels":[{"name":"Refined"}]}'""")
            ck("complete", "apply")
        close(fresh)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0],
                         dict(id="42", action="implement", agent="claude"))
        self.assertFalse((self.root / ".worktrees").exists())
        self.env.update(CLIENT="claude", STAGE="implement", EXPECT="cf",
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        self.save()
        impl = self.cli("open", "42", "implement", "standard")
        self.assertEqual(json.loads((self.root / "verified").read_text())["implementer"], "claude")
        self.cli("send", "42", impl, data="/cenci:implement 42 --orchestrated=new Apply orchestrate L stories.")
        self.assertTrue((self.root / "sent").read_text().startswith("/cenci:implement 42 --orchestrated=new"))

    def test_idle_claude_is_not_work_and_recovery_cannot_replay_the_workflow(self):
        run = json.loads(self.cli("bind", "43", "implement"))["run"]
        self.env.update(EXPECT="cf", NAME="cenci-" + run[:20],
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        self.live.update(name=self.env["NAME"], turn=5)
        self.save()
        h = self.cli("open", "43", "implement", "standard")
        self.assertTrue((self.root / "opened").exists())
        self.assertFalse((self.root / "sent").exists())
        self.assertEqual(self.cli("recover", "43", "implement"), h)
        self.assertEqual(self.cli("delivery", "43", h), "unsent")
        text = "/cenci:implement 43 --orchestrated=new Apply orchestrate L stories."
        self.assertEqual(self.cli("send", "43", h, data=text), "submitted")
        self.assertEqual((self.root / "sent").read_text(), text)
        self.assertEqual(self.cli("delivery", "43", h), "unconfirmed")
        self.save(status=dict(state="working", app="claude-code"))
        self.assertEqual(self.cli("delivery", "43", h), "working")
        self.save(turn=6)
        self.assertEqual(self.cli("delivery", "43", h), "turn-advanced")
        self.cli("send", "43", h, data="Use the project gate.")
        self.cli("send", "43", h, data=text, ok=False)
        self.assertEqual((self.root / "sent").read_text(), "Use the project gate.")
        self.save(created_ms=1234568)
        self.cli("delivery", "43", h, ok=False)
        fresh = self.cli("open", "43", "implement", "standard")
        self.assertEqual(self.cli("delivery", "43", fresh), "unsent")

    def test_lost_send_result_is_ambiguous_even_after_recovery(self):
        h = self.open()
        text = "/plan $cenci:refine 42 Apply orchestrate L stories."
        (self.root / "lost-response").touch()
        self.cli("send", "42", h, data=text, ok=False)
        self.assertEqual((self.root / "sent").read_text(), text)
        (self.root / "lost-response").unlink()
        h = self.cli("recover", "42", "refine")
        self.assertEqual(self.cli("delivery", "42", h), "unconfirmed")
        self.cli("send", "42", h, data=text + " changed", ok=False)
        self.assertEqual((self.root / "sent").read_text(), text)

    def test_old_registration_without_delivery_tracking_never_invites_a_resend(self):
        h = self.open()
        # Previous releases recorded only a fingerprint, even after a send.
        ready = self.root / ".plans" / (".terminal-" + h + ".ready")
        ready.write_text(json.dumps({"fingerprint": json.loads(ready.read_text())["fingerprint"]},
                                    separators=(",", ":")))
        self.assertEqual(self.cli("delivery", "42", h), "unconfirmed")
        self.cli("send", "42", h, data="/plan $cenci:refine 42", ok=False)
        self.assertFalse((self.root / "sent").exists())

    def test_start_requires_the_assigned_client_at_an_idle_prompt(self):
        h = self.open()
        text = "/plan $cenci:refine 42 Apply orchestrate L stories."
        for status in (None, dict(app="claude-code", state="idle"), dict(app="codex", state="blocked")):
            self.save(status=status)
            self.cli("send", "42", h, data=text, ok=False)
        self.assertFalse((self.root / "sent").exists())
        self.save()
        self.assertEqual(self.cli("delivery", "42", h), "unsent")
        self.cli("send", "42", h, data=text)
        self.save(turn=1)
        self.assertEqual(self.cli("delivery", "42", h), "turn-advanced")

    def test_change_between_reservation_and_input_stops_the_send(self):
        h = self.open()
        (self.root / "next-terminal").write_text(json.dumps({
            **self.live, "status": dict(app="claude-code", state="idle")}))
        self.cli("send", "42", h, data="/plan $cenci:refine 42", ok=False)
        self.assertFalse((self.root / "sent").exists())
        self.save()
        self.assertEqual(self.cli("delivery", "42", h), "unconfirmed")

    def test_reject_unsafe_input_or_changed_identity(self):
        h = self.open()
        for text in ("", "one\ntwo", "one\rtwo", "\x1b[A", "/plan $cenci:implement 42",
                     "$cenci:refine apply 42", "/plan $cenci:refine 43"):
            self.cli("send", "42", h, data=text, ok=False)
        for changes in (dict(name="changed"), dict(created_ms=1234568), dict(state="lost"),
                        dict(address="remote/t1"), dict(pid=os.getppid())):
            self.save(**changes)
            self.cli("send", "42", h, data="no", ok=False)
            self.cli("inspect", "42", h, ok=False)
        self.save()
        (self.root / "busy").touch()
        self.cli("send", "42", h, data="no", ok=False)
        self.assertFalse((self.root / "sent").exists())
        (self.root / "change").touch()
        self.cli("read", "42", h, ok=False)

    def test_no_input_before_audited_registration(self):
        (self.root / "skip-audit").touch()
        h = self.open()
        self.assertEqual(self.cli("delivery", "42", h), "waiting")
        self.cli("send", "42", h, data="no", ok=False)
        self.assertFalse((self.root / "sent").exists())

    def test_claude_implementation_requires_coordinated_control(self):
        run = json.loads(self.cli("bind", "43", "implement", "codex", "claude"))["run"]
        self.env.update(EXPECT="cf", NAME="cenci-" + run[:20],
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        self.save(name=self.env["NAME"])
        h = self.cli("open", "43", "implement", "standard")
        for text in ("/cenci:implement 43", "/cenci:implement 43 --orchestrated=short",
                     "/plan $cenci:implement 43", "/cenci:refine 43", "/cenci:implement 42 --orchestrated=new"):
            self.cli("send", "43", h, data=text, ok=False)
        self.assertFalse((self.root / "sent").exists())
        text = "/cenci:implement 43 --orchestrated=new Apply orchestrate L stories."
        self.cli("send", "43", h, data=text)
        self.assertEqual((self.root / "sent").read_text(), text)

    def test_review_and_ci_repair_use_bound_herdr_client_and_keep_stage(self):
        run = json.loads(self.cli("bind", "44", "address-review", "claude", "codex"))["run"]
        self.env.update(NAME="cenci-" + run[:20], HC_TERMINAL_ID="t9", HC_TERMINAL_SOCKET="/tmp/fake")
        (self.root / "caller").write_text(json.dumps(dict(address="t9", state="live", labels={"herdr.space": "s1"})))
        for generation, stage in enumerate(("review", "ci-repair", "address-review"), 1):
            self.save(name=self.env["NAME"], created_ms=1000 + generation)
            h = self.cli("open", "44", stage, "standard")
            self.cli("send", "44", h, data="/cenci:merge-repair 44", ok=False)
            prefix = "/plan " if stage == "address-review" else ""
            text = prefix + "$cenci:" + stage + " 44"
            self.cli("send", "44", h, data=text)
            self.assertEqual((self.root / "sent").read_text(), text)
            self.cli("send", "44", h, data="Use the existing project gate.")
            self.assertTrue((self.root / "sent").read_text().startswith('<hc from="t9">'))
        self.cli("open", "44", "merge-repair", "standard", ok=False)
        self.assertFalse((self.root / "forbidden").exists())

    def test_reject_failed_audit_without_opening_client(self):
        self.env["AUDIT"] = "{}"
        self.open(ok=False)
        self.assertFalse((self.root / "opened").exists())


unittest.main()
PY
