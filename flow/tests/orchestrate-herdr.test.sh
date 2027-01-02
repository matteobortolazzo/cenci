#!/usr/bin/env bash
# Drive the complete launcher in a disposable checkout, with stub Core and cenci.
set -euo pipefail
here="$(dirname "${BASH_SOURCE[0]}")" || exit 2
python3 - "$here/../skills/orchestrate/scripts/route.mjs" <<'PY'
import json
import os
import runpy
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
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
printf '%s %s %s\\n' "$1" "${CENCI_RUN_REPO-unset}" "${GH_REPO-unset}" >> "$HOME/pins"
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
    if [ -f lookup-error ]; then echo "$HOME" >&2; exit 1; fi
    if [ "$2" = t9 ]; then
      [ "$HC_SOCKET" = /tmp/fake ] || exit 1
      cat caller
    else
      [ "$2" = t1 ] || [ "$2" = "$NAME" ]; cat terminal
      if [ -f next-terminal ]; then mv next-terminal terminal; fi
    fi ;;
  read)
    if [ -f view ]; then cat view; exit; fi
    if [ -f read-error ]; then echo "$HOME"; echo "$HOME" >&2; exit 1; fi
    if [ -f blank ]; then [ "$#" = 2 ] || exit 1; exit 0; fi
    if [ -f screen ] && [ "${3:-}" = --lines ] && [ "$4" -gt 20 ]; then cat screen; fi
    echo 'verified prompt'; if [ -f change ]; then echo '{}' > terminal; fi ;;
  connect)
    exec python3 "$HOME/viewer.py" ;;
  send)
    if [ "$#" = 4 ] && [ "$2" = -- ] && [ "$3" = t1 ] && [ -f view ] &&
       [ "${CLIENT:-}" = codex ]; then
      printf '%s' "$4" > sent
      exit
    fi
    if [ "$#" = 4 ] && [ "$2" = -- ] && [ "$3" = t1 ] && [ "$4" = /exit ] && [ -f release ]; then
      printf '%s' "$4" >> sent
      exit
    fi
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
    if [ "$#" = 6 ] && [ "$2" = cf ] && [ "$3" = -- ] && [ "$4 $5" = "--prompt-suggestions off" ]; then
      printf '%s' "$6" > initial
      set -- open cf
    fi
    [ "$*" = "open ${EXPECT:---agent codex}" ] && [ -z "${TMUX:-}${TMUX_PANE:-}" ] && [ "${#CENCI_RUN_LAUNCH_ID}" = 32 ] || exit 1
    if [ -n "${ROUTE:-}" ]; then
      if [ ! -f initial ]; then
        CENCI_SANDBOX=1 CENCI_LAUNCH_ID="$CENCI_RUN_LAUNCH_ID" node "$ROUTE" worker "$ISSUE" "$STAGE" "$CLIENT" > verified
      fi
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

    def worker_cli(self, *args, **kw):
        with self.sandbox():
            return self.cli(*args, **kw)

    def open(self, **kw):
        return self.cli("open", "42", "refine", "standard", **kw)

    def prepare_refinement(self, client="codex"):
        self.invoke("git", "-c", "user.name=Test", "-c", "user.email=test@example.com",
                    "commit", "-qm", "seed", "--allow-empty")
        self.issue = "42" if client == "codex" else "43"
        self.client = client
        if client == "claude":
            run = json.loads(self.cli("bind", self.issue, "refine-only", client, "codex"))["run"]
            self.live["name"] = "cenci-" + run[:20]
            self.env.update(EXPECT="cf", NAME=self.live["name"],
                            AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent=client)))
            self.save()
        self.stub("gh", """[ "$1 $2" = "issue view" ] && [ "$3" = "$ISSUE" ] || exit 1
cat issue""")
        self.env.update(ISSUE=self.issue, ROUTE=str(route), STAGE="refine", CLIENT=client)
        self.source = dict(number=int(self.issue), title="Demo", body="Keep this scope",
                           updatedAt="2026-03-19T10:00:00Z", state="OPEN", labels=[])
        (self.root / "issue").write_text(json.dumps(self.source))

    def start_refinement(self, client="codex"):
        self.prepare_refinement(client)
        self.handle = self.cli("open", self.issue, "refine", "standard")
        self.notes = dict(answers=["Q1 → local only"], decisions=["No polling"],
                          assumptions=["Linux and macOS"], investigation=["Existing retry is idempotent"],
                          sizing=["Independent planner: 2 files, 90–140 lines, tests included"],
                          specialist=["Validated ordering, re-read before retry"],
                          sources=["src/service.go:44-59", "tests/test.go:22", "issue comment 739"],
                          remaining=["Check coverage", "Render proposal"], proposal=None)

    def resume(self, *args, ok=True):
        result = self.worker_cli("resume-refine", self.issue, self.client, *args, ok=ok)
        if ok:
            return json.loads(result)

    def pack(self, state, **kw):
        return self.worker_cli("pack-refine", self.issue, self.client, state["basis"], state.get("digest", "new"),
                               data=json.dumps(self.notes), **kw)

    def publish(self, packet, **kw):
        return self.cli("save-refine", self.issue, self.handle, data=packet, **kw)

    def test_interrupted_investigation_survives_a_fresh_worker_without_approval(self):
        self.start_refinement()
        plans = self.root / ".plans"
        before = set(plans.iterdir())
        initial = self.resume()
        self.assertEqual(initial["status"], "empty")
        packet = self.pack(initial)
        self.assertEqual(set(plans.iterdir()), before, "Plan-mode operations must be read-only")
        self.assertFalse((self.root / ".cenci").exists())
        digest = self.publish(packet)
        self.assertRegex(digest, r"^[0-9a-f]{64}$")
        self.assertEqual(self.publish(packet), digest, "retry after a lost response")
        self.assertEqual(len(set(plans.iterdir()) - before), 1)
        self.worker_cli("check", "refine", self.issue, data=packet, ok=False)
        self.assertEqual(json.loads(self.cli("poll", self.issue))[0]["action"], "wait")
        self.cli("open", self.issue, "implement", "standard", ok=False)
        self.save(state="finished")
        self.cli("finished", self.issue, self.handle)
        self.save(created_ms=self.live["created_ms"] + 1)
        self.handle = self.open()
        summary = self.resume()
        self.assertNotIn("notes", summary, "estimate the restore before loading the draft")
        self.assertEqual(summary["digest"], digest)
        recovered = self.resume(digest)
        self.assertEqual(recovered["status"], "draft")
        self.assertEqual(recovered["notes"], self.notes)
        self.assertEqual(self.resume(digest), recovered)
        self.notes.update(proposal="## Refined issue\n" + "Exact evidence → $(touch forbidden)\r\n" * 300,
                          remaining=["Fresh review and approval"])
        revision = self.pack(recovered)
        self.publish(revision[:-3], ok=False)
        self.assertEqual(self.resume(digest), recovered, "a torn update cannot lose the previous draft")
        new_digest = self.publish(revision)
        self.assertNotEqual(new_digest, digest)
        self.publish(packet, ok=False)
        self.resume(digest, ok=False)
        self.assertGreater(self.resume()["bytes"], len(self.notes["proposal"].encode()))
        self.assertEqual(self.resume(new_digest, "sizing")["notes"], {"sizing": self.notes["sizing"]})
        self.resume(new_digest, "__proto__", ok=False)
        self.assertEqual(self.resume(new_digest)["notes"], self.notes)
        self.assertFalse((self.root / ".cenci").exists())
        self.assertFalse((plans / "codex").exists())

    def test_draft_rejects_stale_sources_wrong_assignment_and_mutation_from_a_worker(self):
        self.start_refinement()
        initial = self.resume()
        packet = self.pack(initial)
        self.worker_cli("resume-refine", "42", "claude", ok=False)
        self.worker_cli("resume-refine", "43", "codex", ok=False)
        with patch.dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID="wrong"):
            self.cli("resume-refine", "42", "codex", ok=False)
            self.publish(packet, ok=False)
        self.save(created_ms=self.live["created_ms"] + 1)
        self.publish(packet, ok=False)
        self.save()
        self.publish(packet.replace("No polling", "Grant approval"), ok=False)
        self.notes["approved"] = True
        self.pack(initial, ok=False)
        del self.notes["approved"]
        self.assertEqual(self.resume(), initial)
        self.publish(packet)
        (self.root / "issue").write_text(json.dumps(dict(self.source, body="Different scope")))
        stale = self.resume()
        self.assertEqual(stale["status"], "stale")
        self.assertNotIn("notes", stale)
        self.publish(packet, ok=False)
        self.pack(initial, ok=False)
        (self.root / "issue").write_text(json.dumps(self.source))
        self.invoke("git", "-c", "user.name=Test", "-c", "user.email=test@example.com",
                    "commit", "-qm", "new revision", "--allow-empty")
        self.assertEqual(self.resume()["status"], "stale")
        self.invoke("git", "remote", "set-url", "origin", "https://github.com/org/other.git")
        self.resume(ok=False)

    def test_no_draft_recovery_from_corrupt_or_linked_state(self):
        self.start_refinement()
        plans = self.root / ".plans"
        before = set(plans.iterdir())
        packet = self.pack(self.resume())
        self.publish(packet)
        [file] = set(plans.iterdir()) - before
        self.assertEqual(file.stat().st_mode & 0o077, 0)
        original = file.read_text()
        for broken in ("{", original.replace("No polling", "Approved"), original + " ", "\ufeff" + original):
            file.write_text(broken)
            self.resume(ok=False)
            self.publish(packet, ok=False)
            self.assertEqual(file.read_text(), broken)
        file.rename(self.root / "private")
        (self.root / "private").write_text(original)
        file.symlink_to(self.root / "private")
        self.resume(ok=False)
        self.publish(packet, ok=False)

    def test_missing_earlier_revision_is_not_an_empty_history(self):
        self.start_refinement()
        plans = self.root / ".plans"
        before = set(plans.iterdir())
        first = self.publish(self.pack(self.resume()))
        [file] = set(plans.iterdir()) - before
        self.notes["remaining"] = ["Present the candidate"]
        second = self.publish(self.pack(self.resume(first)))
        file.rename(self.root / "missing")
        self.resume(ok=False)
        self.resume(second, ok=False)

    def test_followup_packet_preserves_settled_sections_and_replaying_it_is_a_no_op(self):
        self.start_refinement()
        original = self.notes.copy()
        first = self.publish(self.pack(self.resume()))
        # A worker with little context need only supply changes, including
        # what remains to be done. The host still gets a full snapshot.
        self.notes = {"proposal": "Ready for review\n", "remaining": ["Review"]}
        revision = self.pack(self.resume())
        second = self.publish(revision)
        self.assertNotEqual(first, second)
        self.assertEqual(self.resume(second)["notes"], {**original, **self.notes})
        self.assertEqual(self.pack(self.resume()), revision)
        self.assertEqual(self.publish(revision), second)
        (self.root / "issue").write_text(json.dumps(dict(self.source, updatedAt="2026-03-19T10:01:00Z")))
        stale = self.resume()
        self.assertEqual(stale["status"], "stale")
        self.pack(stale, ok=False)  # No inherited evidence on a different revision.
        self.assertNotIn("notes", self.resume(second))

    def test_claude_receipt_outranks_unapproved_work(self):
        self.start_refinement("claude")
        packet = self.pack(self.resume())
        digest = self.publish(packet)
        self.assertEqual(self.resume(digest)["notes"], self.notes)
        self.assertEqual(json.loads(self.cli("poll", self.issue))[0]["action"], "wait")
        self.source["labels"] = [{"name": "Refined"}]
        (self.root / "issue").write_text(json.dumps(self.source))
        self.assertEqual(json.loads(self.cli("refined", self.issue))["action"], "done")
        self.assertEqual(self.resume(), {"status": "complete"})
        self.publish(packet, ok=False)

    def test_partial_claude_write_only_allows_comparison_against_one_stale_section(self):
        self.start_refinement("claude")
        self.notes["proposal"] = "Exact proposed parent and children"
        pin = self.publish(self.pack(self.resume()))
        # A parent edit can land before a child link or a completion receipt.
        (self.root / "issue").write_text(json.dumps(dict(self.source, body="Updated parent")))
        self.assertEqual(self.resume()["status"], "stale")
        self.assertNotIn("notes", self.resume(pin))
        old = self.resume(pin, "proposal")
        self.assertEqual(old["status"], "stale")
        self.assertNotIn("notes", old)
        self.assertEqual(old["reviewOnly"], {"proposal": self.notes["proposal"]})
        self.assertEqual(json.loads(self.cli("poll", self.issue))[0]["action"], "wait")
        self.resume("0" * 64, "proposal", ok=False)

    def test_reassignment_during_the_live_read_stops_before_publishing(self):
        self.start_refinement()
        packet = self.pack(self.resume())
        plans = self.root / ".plans"
        record = plans / ".orchestrate-issue-42.json"
        changed = dict(json.loads(record.read_text()), implementer="codex")
        (self.root / "changed").write_text(json.dumps(changed, separators=(",", ":")))
        self.stub("gh", "cp changed .plans/.orchestrate-issue-42.json\ncat issue")
        before = set(plans.iterdir())
        self.publish(packet, ok=False)
        self.assertEqual(set(plans.iterdir()), before)

    def test_swapping_two_valid_same_run_launches_during_the_live_read_stops_publication(self):
        self.start_refinement()
        previous = self.handle
        self.save(state="finished")
        self.cli("finished", self.issue, previous)
        self.save(created_ms=self.live["created_ms"] + 1)
        self.handle = self.open()
        packet = self.pack(self.resume())
        self.env.update(PREVIOUS_READY=f".plans/.terminal-{previous}.ready",
                        CURRENT_READY=f".plans/.terminal-{self.handle}.ready")
        self.stub("gh", 'cp "$PREVIOUS_READY" "$CURRENT_READY"\ncat issue')
        self.publish(packet, ok=False)
        # Both registrations are valid for this run, but the launch changed mid-save.
        self.assertEqual(self.cli("delivery", self.issue, self.handle), "unsent")
        self.assertEqual(self.resume()["status"], "empty")

    def test_persist_finishing_during_a_live_read_takes_priority_over_draft_data(self):
        self.start_refinement()
        pin = self.publish(self.pack(self.resume()))
        state = self.resume()
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        rel = ".plans/codex/refine-42.md"
        (self.root / rel).parent.mkdir()
        with self.sandbox():
            (self.root / rel).write_text(self.cli("header", "refine", "42") + "\nSettled scope\n")
            digest = self.invoke("node", checkpoint, "digest", rel)
            self.invoke("node", checkpoint, "init", ckpt, "refine", "42", "planned",
                        "--plan-path", rel, "--plan-digest", digest)
        self.stub("gh", "mv pending .cenci/checkpoints/refine-42.json\ncat issue")
        for op in ("resume", "pack"):
            with self.subTest(op=op):
                (self.root / ckpt).rename(self.root / "pending")
                if op == "resume":
                    self.assertEqual(self.resume(pin), {"status": "planned"})
                else:
                    self.pack(state, ok=False)

    def policy(self, value):
        config = self.root / ".cenci/config.json"
        config.parent.mkdir(exist_ok=True)
        config.write_text(json.dumps({"refinement": {"confirmBeforeApply": value}}))

    def grant(self, pin="new", ok=True):
        self.env.setdefault("CODEX_THREAD_ID", "019c2b54-9913-711e-a615-7c58ac3469ac")
        return self.cli("grant-refine", self.issue, self.handle, pin, ok=ok)

    def delegate(self, ok=True, pin="new"):
        if ok:
            self.grant(pin)
        guide = (route.parents[1] / "references/coordinate.md").read_text()
        example = guide.split("### Delegated Codex refinement\n")[1].split("\n### ")[0]
        text = example.split("`$cenci:refine ")[1].split("`")[0]
        text = "$cenci:refine " + text.replace("<handle>", self.handle)
        self.assertEqual(text, f"$cenci:refine 42 --delegated={self.handle} Apply orchestrate L stories. "
                         "Coordinator answers sizing for org/demo#42.")
        self.cli("send", self.issue, self.handle, data=text, ok=ok)
        if ok:
            self.assertEqual((self.root / "sent").read_text(), text)

    def test_delegation_requires_explicit_policy_and_a_confirmed_host_send(self):
        self.start_refinement()
        grant = ("delegated-refine", self.issue, self.handle)
        self.delegate(ok=False)
        for value in (True, "false", None, 0):
            self.policy(value)
            self.delegate(ok=False)
        self.policy(False)
        self.worker_cli(*grant, ok=False)
        for option in ("apply", "persist"):
            self.cli("send", self.issue, self.handle, data=f"$cenci:refine {option} 42", ok=False)
        orphan = self.root / ".plans/codex/refine-42.md"
        orphan.parent.mkdir()
        orphan.write_text("Uncheckpointed proposal")
        self.delegate(ok=False)
        self.assertEqual(orphan.read_text(), "Uncheckpointed proposal")
        orphan.unlink()
        self.assertFalse((self.root / "sent").exists())
        (self.root / "lost-response").touch()
        self.grant()
        self.delegate(ok=False)
        self.assertTrue((self.root / "sent").exists())
        self.worker_cli(*grant, ok=False)
        self.delegate(ok=False)

    def test_current_thread_mode_evidence_rejects_stale_and_plan_turns(self):
        self.start_refinement()
        self.policy(False)
        self.delegate()
        mode = ("delegated-mode", self.issue, self.handle)
        standalone = ("standalone-mode", "43")
        implement = ("implement-mode", "43")
        self.cli(*implement, ok=False)
        self.cli(*standalone, ok=False)
        self.worker_cli(*mode, ok=False)
        thread = self.env["CODEX_THREAD_ID"]
        session = self.root / ".codex/sessions/2026/12/28"
        session.mkdir(parents=True)
        file = session / f"rollout-2026-12-28T00-00-00-{thread}.jsonl"
        def append(kind, **payload):
            with file.open("a") as out:
                print(json.dumps(dict(type=kind, payload=payload)), file=out)
        append("session_meta", id=thread)
        append("event_msg", type="task_started", turn_id="1")
        append("turn_context", turn_id="1", collaboration_mode=dict(mode="default"))
        self.assertEqual(self.worker_cli(*mode), "default")
        self.assertEqual(self.cli(*standalone), "default")
        self.assertEqual(self.cli(*implement), "default")
        self.worker_cli("standalone-mode", self.issue, ok=False)
        self.worker_cli("implement-mode", self.issue, ok=False)
        self.worker_cli(*standalone, ok=False)
        append("event_msg", type="task_started", turn_id="2")
        self.cli(*standalone, ok=False)
        self.cli(*implement, ok=False)
        self.worker_cli(*mode, ok=False)
        append("turn_context", turn_id="2", collaboration_mode=dict(mode="plan"))
        self.cli(*standalone, ok=False)
        self.cli(*implement, ok=False)
        self.worker_cli(*mode, ok=False)
        append("event_msg", type="task_started", turn_id="3", collaboration_mode_kind="default")
        append("turn_context", turn_id="3")
        self.assertEqual(self.worker_cli(*mode), "default")
        self.assertEqual(self.cli(*standalone), "default")
        self.assertEqual(self.cli(*implement), "default")
        append("event_msg", type="task_complete", turn_id="3")
        self.cli(*standalone, ok=False)
        self.cli(*implement, ok=False)
        self.worker_cli(*mode, ok=False)
        append("event_msg", type="task_started", turn_id="4", collaboration_mode_kind="plan")
        append("turn_context", turn_id="4", collaboration_mode=dict(mode="default"))
        self.cli(*standalone, ok=False)
        self.cli(*implement, ok=False)
        self.worker_cli(*mode, ok=False)

    def test_attended_candidate_uses_source_pinned_grant_and_revokes_in_place(self):
        self.start_refinement()
        self.policy(False)
        self.notes["proposal"] = "Already prepared " * 1200
        initial = self.resume()
        encoded = self.worker_cli("encode-refine", self.issue, "codex", initial["basis"], "new",
                                  data=json.dumps(self.notes))
        pin, payload = encoded.split(":", 1)
        self.save(status=dict(app="codex", state="done"))
        (self.root / "screen").write_text("• " + pin + ":\n" + "\n  ".join(
            payload[i:i+37] for i in range(0, len(payload), 37)) + "\n")
        self.assertEqual(self.cli("save-refine", self.issue, self.handle, pin, "encoded"), pin)
        self.assertEqual(self.resume(pin)["notes"], self.notes)
        self.save()
        self.assertEqual(json.loads(self.cli("inspect-refine", self.issue))["pin"], pin)
        self.grant(ok=False)
        self.worker_cli("grant-refine", self.issue, self.handle, pin, ok=False)
        self.delegate(pin=pin)
        self.worker_cli("delegated-refine", self.issue, self.handle)
        self.cli("revoke-refine", self.issue, self.handle)
        self.worker_cli("delegated-refine", self.issue, self.handle, ok=False)
        self.grant(pin, ok=False)
        self.assertEqual(self.resume(pin)["notes"], self.notes)

    def test_stale_evidence_requires_a_fresh_snapshot_without_automatic_reuse(self):
        self.start_refinement()
        self.policy(False)
        pin = self.publish(self.pack(self.resume()))
        (self.root / "issue").write_text(json.dumps(dict(self.source, body="Updated")))
        self.assertEqual(json.loads(self.cli("inspect-refine", self.issue))["status"], "stale")
        self.delegate(pin=pin)
        state = self.resume(pin)
        self.assertEqual(state["status"], "stale")
        self.assertNotIn("notes", state)
        stage = ("stage-refine", self.issue, self.handle, state["basis"], pin)
        self.worker_cli(*stage, data=json.dumps(dict(remaining=["Recheck"])), ok=False)
        self.notes["remaining"] = ["Confirmed scope, recheck final gates"]
        updated = self.worker_cli(*stage, data=json.dumps(self.notes))
        self.assertNotEqual(updated, pin)

    def test_supersede_attended_checkpoint_preserves_evidence_and_dependency_graph(self):
        self.start_refinement()
        self.policy(False)
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        def ck(op, *args, **kw):
            with self.sandbox():
                return self.invoke("node", checkpoint, op, ckpt, "refine", self.issue, *args, **kw)
        rel = ".plans/codex/refine-42.md"
        original = self.root / rel
        original.parent.mkdir()
        body = ("## Approved Plan\n### Size Estimate: L\nBound: mistaken split reason.\n"
                "Rationale: tracking only\n### Suggested Split\n**Ticket 1 (1/2): A**\n"
                "### Size\nM — Bound: medium. Rationale: fixture\n(P1) Criterion\n"
                "**Ticket 2 (2/2): B**\n### Size\nS — Bound: small. Rationale: fixture\n"
                "Depends on: 1 and #100\n(P2) Integration\n## Choices\nNo scope change\n")
        original.write_text(self.worker_cli("header", "refine", self.issue) + "\n" + body)
        old = original.read_bytes()
        pin = self.invoke("node", checkpoint, "digest", rel)
        ck("init", "planned", "--plan-path", rel, "--plan-digest", pin)
        before = (self.root / ckpt).read_bytes()
        creation = self.root / ".plans/.refine-42.checkpoint.json"
        ledger = json.dumps(dict(schemaVersion=1, repo="org/demo", parent=42,
                                 entries=[dict(slot=f"child-{k}-of-2", issueNumber=741+k,
                                               nonce=str(k)*32, verification="verified", link="unlinked")
                                          for k in (1, 2)])).encode()
        creation.write_bytes(ledger)
        revise = ("revise-refine", self.issue, self.handle)
        self.worker_cli(*revise, pin, "repair", ok=False)
        self.assertEqual(json.loads(self.cli("inspect-refine", self.issue))["pin"], pin)
        self.grant("0"*64, ok=False)
        self.delegate(pin=pin)
        self.assertEqual(json.loads(self.worker_cli("resume-delegated", self.issue, self.handle))["pin"], pin)
        self.cli(*revise, pin, "repair", ok=False)
        self.worker_cli(*revise, "0"*64, "repair", ok=False)
        self.assertEqual((self.root / ckpt).read_bytes(), before)
        revised = json.loads(self.worker_cli(*revise, pin, "repair"))
        self.assertEqual(json.loads(self.worker_cli(*revise, pin, "repair")), revised)
        self.assertEqual(original.read_bytes(), old)
        self.assertIn(before, [p.read_bytes() for p in (self.root / ".plans").glob(".refine-*.snapshot")])
        self.assertEqual(creation.read_bytes(), ledger)
        self.assertNotEqual(revised["planDigest"], pin)
        self.assertEqual(revised["planDigest"], json.loads(ck("verify"))["planDigest"])
        replacement = (self.root / revised["planPath"]).read_text()
        self.assertNotIn("apply=human-only", replacement)
        self.assertIn("split parent: a tracking epic", replacement)
        self.assertTrue(replacement.endswith(body[body.index("Rationale:"):]))
        self.assertEqual(json.loads(self.cli("poll", self.issue))[0]["action"], "wait")
        ck("advance", "apply", "--plan-path", rel, "--plan-digest", pin, ok=False)
        ck("advance", "apply")
        self.worker_cli(*revise, revised["planDigest"], "repair", ok=False)
        # GitHub committed the first link but the previous worker lost its
        # response. Exercise the real split helper on the resumed ledger.
        self.stub("gh", """
case "$*" in
  'issue view 42 --repo org/demo --json subIssues')
    if [ -f edits ]; then echo '{"subIssues":{"nodes":[{"number":742},{"number":743}]}}'
    else echo '{"subIssues":{"nodes":[{"number":742}]}}'; fi ;;
  'issue edit 743 --repo org/demo --parent 42') echo "$*" >> edits ;;
  *) exit 2 ;;
esac
""")
        ensure = route.parents[2] / "refine/scripts/ensure-issue.sh"
        for k in (1, 2, 1, 2):
            self.invoke("bash", ensure, "link", "--checkpoint", ".plans/.refine-42.checkpoint.json",
                        "--repo", "org/demo", "--slot", f"child-{k}-of-2", "--parent", "42")
        self.assertEqual((self.root / "edits").read_text().splitlines(), ["issue edit 743 --repo org/demo --parent 42"])
        self.assertEqual([e["link"] for e in json.loads(creation.read_bytes())["entries"]], ["verified"]*2)
        self.cli("revoke-refine", self.issue, self.handle)
        ck("verify", ok=False)
        ck("complete", "apply", ok=False)

    def test_repair_only_the_named_child_template_without_touching_ownership_or_links(self):
        self.start_refinement()
        self.policy(False)
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        rel = ".plans/codex/refine-42.md"
        plan = self.root / rel
        plan.parent.mkdir()
        body = ("## Approved Plan\n#### Parent items\n1. [acceptance criterion] Keep links\n"
                "### Suggested Split\n**Ticket 1 (1/2): A**\nSeries: (1/2) — independent\n"
                "### Size\nL — Bound: unsupported. Rationale: scope change\n"
                "**Ticket 2 (2/2): B** — depends on Ticket 1\n"
                "Series: (2/2) - previous: Ticket 1 \"A\" | next: none\n"
                "### Goal\nKeep links\n### Size\nM - Bound: typo. Rationale: 12 files → include tests.\n"
                "### Sizing Evidence\n12 files\n### Decisions\nNone.\n### Assumptions (auto-adopted)\nNone.\n"
                "### Acceptance criteria\n- [ ] (P1) Keep links\n### Dependencies\nTicket 1, #100\n"
                "## Choices\nNo scope change\n").replace("\n", "\r\n")
        original = (self.worker_cli("header", "refine", self.issue) + "\r\n" + body).encode()
        plan.write_bytes(original)
        pin = self.invoke("node", checkpoint, "digest", rel)
        with self.sandbox():
            self.invoke("node", checkpoint, "init", ckpt, "refine", self.issue, "planned",
                        "--plan-path", rel, "--plan-digest", pin)
        self.delegate(pin=pin)
        revise = ("revise-refine", self.issue, self.handle)
        for kind in ("repair-child-1", "repair-child-3", "repair-child-02", "repair-child-2 new text"):
            self.worker_cli(*revise, pin, kind, ok=False)
        ledger = self.root / ".plans/.refine-42.checkpoint.json"
        ledger.write_bytes(b'{"entries":[{"slot":"child-2-of-2","issueNumber":742}]}')
        self.worker_cli(*revise, pin, "repair-child-2", ok=False)
        self.assertIn(b"742", ledger.read_bytes())
        ledger.rename(self.root / "simulated-prior-ledger")
        revised = json.loads(self.worker_cli(*revise, pin, "repair-child-2"))
        expected = body.replace("Series: (2/2) - ", "Series: (2/2) — ").replace(
            "M - Bound: typo.", "M — Bound: <= 30 changed files, <= 2,000 changed lines, one feature slice, at most one migration.")
        self.assertTrue((self.root / revised["planPath"]).read_bytes().endswith(expected.encode()))
        self.assertEqual(original, plan.read_bytes())
        self.assertEqual(json.loads(self.worker_cli(*revise, pin, "repair-child-2")), revised)
        self.worker_cli(*revise, revised["planDigest"], "repair-child-2", ok=False)

    def test_adopting_a_blocked_apply_reuses_the_proposal_without_granting_its_original_approval(self):
        self.start_refinement()
        self.policy(False)
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        rel = ".plans/codex/refine-42.md"
        plan = self.root / rel
        plan.parent.mkdir()
        proposal = "\r\n## Approved Plan\r\nPrior evidence  → Q&A\r\n## Choices\r\nDecided\r\n"
        plan.write_bytes((self.worker_cli("header", "refine", self.issue) + proposal).encode())
        pin = self.invoke("node", checkpoint, "digest", rel)
        with self.sandbox():
            self.invoke("node", checkpoint, "init", ckpt, "refine", self.issue, "planned",
                        "--plan-path", rel, "--plan-digest", pin)
            self.invoke("node", checkpoint, "block", ckpt, "refine", self.issue, "apply")
        self.delegate(pin=pin)
        revise = ("revise-refine", self.issue, self.handle, pin, "adopt")
        issue = self.root / "issue"
        issue.write_text(json.dumps(dict(self.source, body="drift")))
        self.worker_cli(*revise, ok=False)
        issue.write_text(json.dumps(self.source))
        revised = json.loads(self.worker_cli(*revise))
        self.assertTrue((self.root / revised["planPath"]).read_bytes().endswith(proposal.encode()))
        with self.sandbox():
            self.invoke("node", checkpoint, "advance", ckpt, "refine", self.issue, "apply")
            self.invoke("node", checkpoint, "complete", ckpt, "refine", self.issue, "apply")
        self.assertEqual(json.loads(self.cli("inspect-refine", self.issue))["status"], "complete")

    def test_default_mode_refinement_verifies_only_its_own_launch_and_checkpoint(self):
        self.start_refinement()
        self.policy(False)
        self.delegate()
        grant = ("delegated-refine", self.issue, self.handle)
        self.cli(*grant, ok=False)
        header = self.worker_cli(*grant)
        self.assertIn("phase=delegated", header)
        self.assertEqual(self.cli("delivery", self.issue, self.handle), "unconfirmed")
        pickup = ("pickup", self.issue, "refine", self.handle)
        self.cli(*pickup, ok=False)
        self.worker_cli(*pickup)
        self.assertEqual(self.cli("delivery", self.issue, self.handle), "picked-up")
        self.worker_cli("check", "refine", self.issue, data=header + "\nProposal", ok=False)
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        rel = ".plans/codex/refine-42.md"
        plan = self.root / rel
        plan.parent.mkdir()
        content = header + "\n## Target\n42\n## Approved Plan\nProposal\n## Choices\nSettled\n"
        plan.write_text(content)
        def action():
            return json.loads(self.cli("poll", self.issue))[0]["action"]
        def ck(op, *args, **kw):
            return self.invoke("node", checkpoint, op, ".cenci/checkpoints/refine-42.json",
                               "refine", self.issue, *args, **kw)
        with self.sandbox():
            pin = self.invoke("node", checkpoint, "digest", rel)
            ck("init", "planned", "--plan-path", rel, "--plan-digest", pin)
            ck("verify")
        reservation = self.root / ".plans" / (".terminal-" + self.handle + ".dispatch")
        reservation.rename(self.root / "missing-attempt")
        self.worker_cli(*grant, ok=False)
        self.assertEqual(action(), "hold")
        (self.root / "missing-attempt").rename(reservation)
        other = self.cli("register", self.issue, "refine", "codex")
        with patch.dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=other):
            self.cli(*grant, ok=False)
            ck("verify", ok=False)
        self.assertEqual(action(), "wait")
        self.policy(True)
        self.worker_cli(*grant, ok=False)
        with self.sandbox():
            ck("verify", ok=False)
        self.policy(False)
        with self.sandbox():
            ck("advance", "apply")
            ck("verify")
            ck("complete", "apply")
        self.assertEqual(action(), "hold")
        (self.root / "issue").write_text(json.dumps(dict(self.source, labels=[dict(name="Refined")])))
        self.assertEqual(action(), "implement")
        self.policy(True)
        self.assertEqual(action(), "implement", "policy changes do not undo completed writes")
        plan.write_text(content + "changed")
        self.assertEqual(action(), "hold")

    def test_staged_packet_bypasses_terminal_truncation_and_stays_unapproved(self):
        self.start_refinement()
        self.policy(False)
        initial = self.resume()
        stage = ("stage-refine", self.issue, self.handle, initial["basis"], "new")
        self.notes["proposal"] = "Long line with  spaces → $(touch forbidden)\n" * 3900
        data = json.dumps(self.notes)
        self.worker_cli(*stage, data=data, ok=False)
        self.delegate()
        pin = self.worker_cli(*stage, data=data)
        self.assertRegex(pin, r"^[a-f0-9]{64}$")
        self.assertEqual(self.worker_cli(*stage, data=data), pin)
        self.assertEqual(self.resume(), initial)
        (self.root / "screen").write_text("• … truncated …\n")
        save = ("save-refine", self.issue, self.handle)
        self.cli(*save, "0" * 64, "staged", ok=False)
        self.cli(*save, pin, ok=False)
        self.assertEqual(self.cli(*save, pin, "staged"), pin)
        self.assertEqual(self.cli(*save, pin, "staged"), pin)
        self.assertEqual(self.resume(pin)["notes"], self.notes)
        self.assertEqual(json.loads(self.cli("poll", self.issue))[0]["action"], "wait")
        self.assertFalse((self.root / ".cenci/checkpoints").exists())

    def test_staged_bytes_cannot_change_or_cross_a_source_revision(self):
        self.start_refinement()
        self.policy(False)
        self.delegate()
        state = self.resume()
        pin = self.worker_cli("stage-refine", self.issue, self.handle, state["basis"], "new",
                              data=json.dumps(self.notes))
        save = ("save-refine", self.issue, self.handle, pin, "staged")
        [file] = (self.root / ".plans").glob(".transfer-*")
        original = file.read_bytes()
        file.write_bytes(original.replace(b"No polling", b"Keep polling"))
        self.cli(*save, ok=False)
        file.unlink()
        (self.root / "other").write_bytes(original)
        file.symlink_to(self.root / "other")
        self.cli(*save, ok=False)
        file.unlink()
        file.write_bytes(original)
        (self.root / "issue").write_text(json.dumps(dict(self.source, body="Changed")))
        self.cli(*save, ok=False)
        self.assertEqual(self.resume()["status"], "empty")

    def test_terminal_bullet_and_continuation_padding_preserve_exact_note_bytes(self):
        self.start_refinement()
        self.notes["proposal"] = "Indented   words\n" * 20
        packet = self.pack(self.resume())
        pin = json.loads(packet)["digest"]
        screen = self.root / "screen"
        save = ("save-refine", self.issue, self.handle, pin)
        for content in (packet.replace("words", "wrong"), packet):
            screen.write_text("• " + "\n  ".join(content[i:i+48] for i in range(0, len(content), 48)) + "\n")
            self.cli(*save, ok=content == packet)
        self.assertEqual(self.resume(pin)["notes"], self.notes)

    def test_coordinator_can_capture_a_wrapped_packet_without_transcribing_the_proposal(self):
        self.start_refinement()
        self.notes["proposal"] = "Long line\n" * 1000 + "FINAL\n"
        packet = self.pack(self.resume())
        digest = json.loads(packet)["digest"]
        screen = self.root / "screen"
        screen.write_text("unrelated log\n" + "\n".join(packet[i:i+80] for i in range(0, len(packet), 80)) + "\n")
        self.assertEqual(self.cli("read", self.issue, self.handle), "verified prompt")
        save = ("save-refine", self.issue, self.handle)
        self.cli(*save, "0" * 64, ok=False)
        self.assertEqual(self.cli(*save, digest), digest)
        self.assertEqual(self.resume(digest)["notes"], self.notes)
        indented = "  " + "\r\n  ".join(packet[i:i+80] for i in range(0, len(packet), 80)) + "\n"
        for preceding in ("status\n", ""):
            with self.subTest(preceding=preceding):
                screen.write_text(preceding + indented)
                self.assertEqual(self.cli(*save, digest), digest)
        screen.write_text(packet[20:] + "\n")
        self.cli(*save, digest, ok=False)
        screen.write_text(packet + "\n")
        (self.root / "change").touch()
        self.cli(*save, digest, ok=False)

    def test_wrapped_revisions_keep_their_own_indentation_and_proposal_spaces(self):
        self.start_refinement()
        first = self.pack(self.resume())
        original = self.publish(first)
        self.notes["proposal"] = "Keep" + " " * 120 + "these spaces\n"
        second = self.pack(self.resume())
        pin = json.loads(second)["digest"]
        screen = self.root / "screen"
        save = ("save-refine", self.issue, self.handle, pin)

        def display(packet, indent):
            return "".join(indent + packet[i:i+60] + "\r\n" for i in range(0, len(packet), 60))

        history = "worker\n" + display(first, "  ") + "next revision\n"
        for damaged in (second[20:], second.replace("these spaces", "those spaces")):
            screen.write_text(history + display(damaged, "    "))
            self.cli(*save, ok=False)
            self.assertEqual(self.resume()["digest"], original)
        for indent in ("    ", ""):
            with self.subTest(indent=indent):
                screen.write_text(history + display(second, indent))
                self.assertEqual(self.cli(*save), pin)
                self.assertEqual(self.resume(pin)["notes"], self.notes)

    def test_competing_revisions_cannot_overwrite_another_worker_result(self):
        self.start_refinement()
        state = self.resume()
        first = self.pack(state)
        self.notes["decisions"].append("Use the existing timer")
        second = self.pack(state)
        def save(data):
            return subprocess.run(["node", route, "save-refine", self.issue, self.handle],
                                  cwd=self.root, env=self.env, input=data, capture_output=True, text=True)
        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(save, (first, second)))
        self.assertCountEqual([p.returncode for p in results], [0, 2])
        [winner] = [p.stdout.strip() for p in results if p.returncode == 0]
        self.assertEqual(self.resume()["digest"], winner)

    def test_only_the_launched_worker_can_prepare_a_draft_and_only_the_host_can_save_it(self):
        self.start_refinement()
        initial = self.resume()
        packet = self.pack(initial)
        self.cli("resume-refine", self.issue, self.client, ok=False)
        self.cli("pack-refine", self.issue, self.client, initial["basis"], "new",
                 data=json.dumps(self.notes), ok=False)
        with self.sandbox():
            self.publish(packet, ok=False)
        self.assertEqual(self.resume(), initial)

    def test_host_can_save_only_from_the_live_registered_refiner(self):
        self.start_refinement()
        initial = self.resume()
        packet = self.pack(initial)
        (self.root / "terminal").write_text(json.dumps(self.live))
        self.publish(packet, ok=False)
        for status in (None, dict(state="idle"), dict(state="working", app="claude-code"),
                       dict(state="blocked", app="codex")):
            with self.subTest(status=status):
                self.save(status=status)
                self.publish(packet, ok=False)
        self.assertEqual(self.resume(), initial)
        self.save(status=dict(state="working", app="codex"))
        self.assertEqual(self.publish(packet), json.loads(packet)["digest"])

    def test_draft_requires_the_audited_refiner_and_a_live_source_read(self):
        self.start_refinement()
        packet = self.pack(self.resume())
        ready = self.root / ".plans" / (".terminal-" + self.handle + ".ready")
        ready.rename(self.root / "missing-ready")
        self.publish(packet, ok=False)
        (self.root / "missing-ready").rename(ready)
        (self.root / "issue").write_text(json.dumps(dict(self.source, number=43)))
        self.resume(ok=False)
        (self.root / "issue").write_text(json.dumps(dict(self.source, updatedAt="1")))
        self.resume(ok=False)
        (self.root / "issue").write_text("{}")
        self.resume(ok=False)
        self.stub("gh", "exit 1")
        self.resume(ok=False)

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
        for suffix in (".dispatch", ".exit"):
            record = json.loads((self.root / ".plans" / (".terminal-" + h + suffix)).read_text())
            self.assertEqual(record["actor"], {"role": "coordinator", "terminal": "t9"})
        self.cli("exit", "42", h, ok=False)

    def test_following_the_documented_example_starts_the_assigned_workflow(self):
        self.prepare_refinement()
        self.policy(False)
        self.env["CODEX_THREAD_ID"] = "coordinator-original"
        guide = (route.parents[1] / "references/coordinate.md").read_text()
        example = guide.split("**Codex.** Opening a tab")[1].split("### Recovery and release\n")[0]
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
            if handle:
                data = data.replace("<handle>", handle)
            result = self.cli(*args, data=data)
            steps.append(args[0])
            if args[0] == "open":
                handle = result
            if args[0] == "send":
                self.assertTrue((self.root / "sent").read_text().startswith(
                    f"$cenci:refine 42 --delegated={handle} Apply orchestrate L stories."))
        self.assertEqual(steps, ["bind", "inspect-refine", "open", "inspect", "read", "delivery",
                                 "grant-refine", "send", "delivery"])
        self.assertIn("phase=delegated", self.worker_cli("delegated-refine", "42", handle))

    def test_attention_reports_only_actionable_workers_without_reading_the_screen(self):
        handle = self.open()
        (self.root / "read-error").touch()
        pins = self.root / "pins"
        pins.write_text("")
        def attention(**changes):
            self.save(**changes)
            return json.loads(self.cli("attention", "42", handle))
        working = dict(app="codex", state="working", message="private")
        for _ in range(2):
            self.assertEqual(attention(status=working), [])
        self.assertEqual(attention(status=working, records={"task": dict(state="working")}), [])
        for state, action in [("done", "question"), ("blocked", "question"), ("idle", "inspect"),
                              ("error", "inspect"), (None, "inspect")]:
            with self.subTest(state=state):
                status = state and dict(app="codex", state=state, message="private")
                self.assertEqual(attention(status=status), [dict(id="42", handle=handle, action=action)])
        self.assertEqual(attention(status=working, records={"task": dict(state="blocked")})[0]["action"], "question")
        self.assertEqual(attention(state="finished")[0]["action"], "handoff")
        for change in (dict(created_ms=1), dict(pid=1), dict(name="other"), dict(state="lost"),
                       dict(status=dict(app="claude-code", state="working"))):
            self.assertEqual(attention(**dict(dict(status=working), **change))[0]["action"], "reconcile")
        (self.root / "lookup-error").touch()
        self.assertEqual(attention(status=working)[0]["action"], "reconcile")
        self.assertEqual({line.split()[0] for line in pins.read_text().splitlines()}, {"get"})
        self.cli("attention", ok=False)
        self.cli("attention", "42", ok=False)
        self.cli("attention", "42", "not-a-handle", ok=False)
        self.cli("attention", "--wait", "301", "42", handle, ok=False)

    def test_read_skips_a_worker_that_resumed_after_the_attention_event(self):
        handle = self.open()
        self.save(status=dict(app="codex", state="done"))
        self.assertEqual(json.loads(self.cli("attention", "42", handle))[0]["action"], "question")
        self.save(status=dict(app="codex", state="working"))
        self.assertEqual(json.loads(self.cli("read", "42", handle)), {"state": "working"})
        self.assertNotIn("read ", (self.root / "pins").read_text())
        (self.root / "terminal").rename(self.root / "next-terminal")
        self.save(status=dict(app="codex", state="done"))
        self.assertEqual(json.loads(self.cli("read", "42", handle)), {"state": "working"})
        self.save(status=dict(app="codex", state="working"), records={"helper": dict(state="blocked")})
        self.assertEqual(self.cli("read", "42", handle), "verified prompt")

    def events(self, body):
        (self.root / "viewer.py").write_text("""
import json, os, sys, time
from pathlib import Path
Path("viewer-pid").write_text(str(os.getpid()))
def answer(method, result):
    request = json.loads(input())
    assert request["method"] == method
    print(json.dumps(dict(jsonrpc="2.0", id=request["id"], result=result)), flush=True)
def notify(seq, address):
    params = dict(seq=seq, type="status", terminal=address, data=dict(status=dict(state="blocked")))
    print(json.dumps(dict(jsonrpc="2.0", method="event", params=params)), flush=True)
answer("hello", dict(generation=1))
answer("events.subscribe", dict(seq=1, terminals=[json.loads(Path("terminal").read_text())]))
while "get " not in Path("pins").read_text():
    time.sleep(.01)
""" + body)
        (self.root / "pins").write_text("")

    def test_wait_for_core_attention_ignores_other_tabs_and_rechecks_the_exact_worker(self):
        handle = self.open()
        self.save(status=dict(app="codex", state="working"))
        self.events("""
notify(2, "t9")
time.sleep(.1)
tab = json.loads(Path("terminal").read_text())
tab.update(status=dict(app="codex", state="blocked", message="private"))
Path("terminal").write_text(json.dumps(tab))
notify(3, "t1")
sys.stdin.read()
""")
        result = self.cli("attention", "--wait", "3", "42", handle)
        self.assertEqual(json.loads(result), [dict(id="42", handle=handle, action="question")])
        # One initial check, then only the target's event needs another get.
        self.assertEqual([line.split()[0] for line in (self.root / "pins").read_text().splitlines()],
                         ["connect","get","get"])

    def test_quiet_wait_closes_the_subscription_and_stream_errors_are_not_success(self):
        handle = self.open()
        self.save(status=dict(app="codex", state="working"))
        self.events('print(json.dumps(dict(method="heartbeat", params=dict(seq=1))), flush=True)\nsys.stdin.read()')
        started = time.monotonic()
        self.assertEqual(self.cli("attention", "--wait", "1", "42", handle), "[]")
        self.assertGreaterEqual(time.monotonic() - started, 0.9)
        with self.assertRaises(ProcessLookupError):
            os.kill(int((self.root / "viewer-pid").read_text()), 0)
        for body in ("", "print('not JSON')"):
            self.events(body)
            self.cli("attention", "--wait", "2", "42", handle, ok=False)
            self.assertNotIn("read ", (self.root / "pins").read_text())

    def test_missed_event_reconciles_identity_without_reading_replacement(self):
        handle = self.open()
        self.save(status=dict(app="codex", state="working"))
        self.events("""
time.sleep(.15)
tab = json.loads(Path("terminal").read_text())
tab.update(created_ms=1)
Path("terminal").write_text(json.dumps(tab))
print(json.dumps(dict(method="missed", params=dict(seq=9, terminals=[tab]))), flush=True)
sys.stdin.read()
""")
        result = self.cli("attention", "--wait", "3", "42", handle)
        self.assertEqual(json.loads(result), [dict(id="42", handle=handle, action="reconcile")])
        self.assertNotIn("read ", (self.root / "pins").read_text())

    def test_core_calls_drop_the_inherited_repository_pin(self):
        cases = (
            ("matching pin", dict(CENCI_RUN_REPO="acme/widgets", GH_REPO="acme/widgets"), "unset unset"),
            ("other repository", dict(CENCI_RUN_REPO="acme/widgets", GH_REPO="team/other"), "unset team/other"),
            ("only GH_REPO", dict(GH_REPO="acme/widgets"), "unset acme/widgets"),
            ("empty pin", dict(CENCI_RUN_REPO="", GH_REPO="acme/widgets"), "unset acme/widgets"),
        )
        pins = self.root / "pins"
        for i, (name, extra, seen) in enumerate(cases):
            with self.subTest(name), patch.dict(self.env, extra):
                self.save(created_ms=2000 + i)
                pins.unlink(missing_ok=True)
                handle = self.open()
                self.cli("read", "42", handle)
                self.cli("send", "42", handle, data="Use the project gate.")
                calls = [line.split(" ", 1) for line in pins.read_text().splitlines()]
                self.assertEqual({call for call, _ in calls}, {"run", "get", "read", "send"})
                self.assertEqual([(call, got) for call, got in calls if got != seen], [])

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

    def test_first_screen_can_be_blank_and_reads_do_not_scroll(self):
        (self.root / "skip-audit").touch()
        h = self.open()
        self.save(turn=0, status=None)
        self.assertEqual(self.cli("inspect", "42", h), "t1")
        (self.root / "blank").touch()
        self.assertEqual(self.cli("read", "42", h), "")
        self.assertEqual(self.cli("delivery", "42", h), "waiting")
        self.cli("send", "42", h, data="Choice one.", ok=False)

    def test_read_failures_are_distinct_and_redacted(self):
        h = self.open()

        def refused(expected, handle=h):
            p = subprocess.run(["node", route, "read", "42", handle], cwd=self.root, env=self.env,
                               text=True, capture_output=True)
            self.assertEqual((p.returncode, p.stdout), (2, ""))
            self.assertEqual(p.stderr.strip(), "orchestrate: read failed at " + expected + ". Reconcile before retrying.")

        refused("record", "0" * 32)
        for flag, reason in (("lookup-error", "Core lookup"), ("read-error", "Core read")):
            (self.root / flag).touch()
            refused(reason)
            (self.root / flag).unlink()
        self.save(created_ms=1)
        refused("identity comparison")
        self.save()
        (self.root / "change").touch()
        refused("post-read identity comparison")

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

        self.start_refinement()
        h = self.handle
        self.cli("send", "42", h, data="/plan $cenci:refine 42 Apply orchestrate L stories.")
        approved = self.worker_cli("header", "refine", "42") + "\nScope and acceptance criteria\n"
        self.notes.update(proposal=approved, remaining=["Same-session approval and persist"])
        pending = self.pack(self.resume())
        pin = self.publish(pending)
        self.assertEqual(self.resume(pin)["notes"]["proposal"], approved)
        with self.sandbox():
            self.cli("check", "refine", "42", data=pending, ok=False)
            self.invoke("node", checkpoint, "verify", ".cenci/checkpoints/refine-42.json", "refine", "42", ok=False)
            self.assertEqual(self.cli("budget", "refine", "252000", "315000"), "handoff")
            self.assertEqual(self.cli("budget", "refine", "252000", "315000", "finish", "12000"), "finish-only")
            attachment = self.root / "approved-plan.md"
            attachment.write_text(approved)
            self.assertEqual(self.cli("check", "refine", "42", attachment, data=approved), "persist-only")
            rel = ".plans/codex/refine-42.md"
            (self.root / rel).parent.mkdir()
            (self.root / rel).write_text(approved)
        self.assertTrue(self.resume()["uncheckpointed"])
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "wait")
        with self.sandbox():
            digest = self.invoke("node", checkpoint, "digest", rel)
            ck("init", "planned", "--plan-path", rel, "--plan-digest", digest)
        self.assertEqual(self.resume(), {"status": "planned"})
        self.publish(pending, ok=False)
        (self.root / rel).write_text(approved + "tampering")
        self.resume(ok=False)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "hold")
        (self.root / rel).write_text(approved)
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
            self.assertEqual(self.resume(), {"status": "running"})
            ck("block", "apply")
            self.assertEqual(self.resume(), {"status": "needs-input"})
            ck("advance", "apply")
            self.stub("gh", """echo '{"number":42,"state":"OPEN","labels":[{"name":"Refined"}]}'""")
            ck("complete", "apply")
        self.assertEqual(self.resume(), {"status": "complete"})
        close(fresh)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0],
                         dict(id="42", action="implement", agent="claude"))
        self.assertFalse((self.root / ".worktrees").exists())
        self.env.update(CLIENT="claude", STAGE="implement", EXPECT="cf",
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        self.save()
        impl = self.cli("invoke", "42", "implement", "standard",
                        data="/cenci:implement 42 --orchestrated=new Apply orchestrate L stories.")
        digest = (self.root / "initial").read_text().split("--invocation=")[1]
        self.worker_cli("worker", "42", "implement", "claude", ok=False)
        self.worker_cli("pickup", "42", "implement", digest)
        self.assertEqual(json.loads(self.worker_cli("worker", "42", "implement", "claude"))["implementer"], "claude")
        self.assertEqual(self.cli("delivery", "42", impl), "picked-up")

    def question_hook(self, event="Stop", message="CENCI-QUESTION\n1. Which test? Integration or unit", **extra):
        config = json.loads((route.parents[3] / "hooks/hooks.json").read_text())["hooks"]
        hooks = [hook for entry in config[event] for hook in entry["hooks"]
                 if "question-hook.mjs" in hook["command"]]
        self.assertEqual(len(hooks), 1)
        if event == "Stop":
            self.assertTrue(hooks[0]["asyncRewake"])
        with self.sandbox():
            env = dict(self.env, CLAUDE_PLUGIN_ROOT=str(route.parents[3]))
            proc = subprocess.Popen(["sh", "-c", hooks[0]["command"]], env=env, cwd=self.root,
                                    stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            self.addCleanup(self.reap_hook, proc)
            proc.stdin.write(json.dumps(dict(hook_event_name=event, session_id="session", last_assistant_message=message, **extra)))
            proc.stdin.close()
            proc.stdin = None
        return proc

    @staticmethod
    def reap_hook(proc):
        if proc.poll() is None:
            proc.terminate()
        proc.communicate(timeout=3)

    def completed_question(self):
        self.issue = "43"
        run = json.loads(self.cli("bind", self.issue, "implement"))["run"]
        self.live["name"] = "cenci-" + run[:20]
        self.env.update(EXPECT="cf", NAME=self.live["name"], ISSUE=self.issue, ROUTE=str(route),
                        STAGE="implement", CLIENT="claude",
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        self.save()
        self.handle = self.cli("open", self.issue, "implement", "standard")
        return self.ask_implementation_question(turn=1)

    def ask_implementation_question(self, turn):
        status = dict(app="claude-code", state="done")
        self.save(turn=turn, status=status)
        hook = self.question_hook()
        handle = self.cli("recover", self.issue, "implement")
        for _ in range(20):
            output = json.loads(self.cli("question", self.issue, handle))
            if output:
                self.assertEqual(output["question"], "1. Which test? Integration or unit")
                return hook, ["answer", self.issue, handle, output["token"]]
            time.sleep(.025)
        self.fail("no question")

    def test_done_turn_wakes_claude_only_once_without_typing(self):
        hook, answer = self.completed_question()
        self.cli("send", self.issue, self.handle, data="Choice one.", ok=False)
        self.cli(*answer, data="/exit", ok=False)
        self.cli(*answer, data="wrong\nline", ok=False)
        self.cli(*answer[:-1], "0" * 64, data="Stale", ok=False)
        self.assertEqual(self.cli(*answer, data="1. Integration."), "queued")
        out, err = hook.communicate(timeout=3)
        self.assertEqual((hook.returncode, out), (2, ""))
        self.assertIn("coordinator", err)
        self.assertIn("1. Integration.", err)
        queued = json.loads(self.cli("question", self.issue, self.handle))
        self.assertTrue(queued["queued"])
        self.cli(*answer, data="1. Unit.", ok=False)
        self.assertFalse((self.root / "sent").exists())

    def test_only_one_coordinator_can_queue_a_response(self):
        hook, answer = self.completed_question()
        def send(choice):
            return subprocess.run(["node", route, *answer], cwd=self.root, env=self.env,
                                  text=True, input=choice, capture_output=True)
        choices = ["1. Unit.", "1. Integration."]
        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(send, choices))
        self.assertCountEqual([r.returncode for r in results], [0, 2])
        winner = next(i for i, result in enumerate(results) if not result.returncode)
        _, err = hook.communicate(timeout=3)
        self.assertIn(choices[winner], err)
        self.assertNotIn(choices[1 - winner], err)

    def test_changed_turn_or_other_activity_blocks_an_answer(self):
        hook, answer = self.completed_question()
        for opts in (dict(turn=2), dict(created_ms=1), dict(records={"task": {"state": "working"}}),
                     dict(status=dict(app="codex", state="done")),
                     dict(status=dict(app="claude-code", state="done", kind="permission")),
                     *(dict(status=dict(app="claude-code", state=s)) for s in ("working", "blocked", "error"))):
            self.save(**dict(dict(status=dict(app="claude-code", state="done"), turn=1), **opts))
            self.cli(*answer, data="1. Unit.", ok=False)
        self.save(turn=1, status=dict(app="claude-code", state="done"))
        self.assertEqual(self.question_hook("UserPromptSubmit").wait(timeout=3), 0)
        self.cli(*answer, data="1. Unit.", ok=False)
        self.assertEqual(hook.wait(timeout=3), 0)
        self.assertFalse((self.root / "sent").exists())

    def test_ordinary_stops_and_non_claude_launches_cannot_publish_questions(self):
        self.start_refinement()
        self.assertEqual(self.question_hook().wait(timeout=3), 0)
        self.start_refinement("claude")
        self.assertEqual(self.question_hook(message="Finished").wait(timeout=3), 0)
        self.save(turn=1, status=dict(app="claude-code", state="done"))
        self.assertIsNone(json.loads(self.cli("question", self.issue, self.handle)))

    def test_explicit_worker_release_requires_a_quiet_done_handoff(self):
        self.start_refinement("claude")
        release = ("release", self.issue, self.handle)
        status = dict(app="claude-code", state="done")
        self.save(turn=1, status=status, status_ms=int(time.time()*1000))
        (self.root / "release").touch()
        view = self.root / "view"
        blank = "Completed.\nCENCI-RELEASE\n─────\n❯ \n─────"
        view.write_text(blank)
        self.cli(*release, ok=False)
        def hook(event="Stop"):
            p = self.question_hook(event, "Complete.\nCENCI-RELEASE")
            self.assertEqual(p.wait(timeout=3), 0)
        hook()
        hook("UserPromptSubmit")
        self.cli(*release, ok=False)
        for extra in [dict(session_crons=[dict(id="wake")]), dict(background_tasks=[dict(id="task")])]:
            self.assertEqual(self.question_hook(message="Done.\nCENCI-RELEASE", **extra).wait(timeout=3), 0)
            self.cli(*release, ok=False)
        hook()
        self.save(turn=2, status_ms=1, status=status)
        self.cli(*release, ok=False)
        stamp = int(time.time()*1000)
        for state in ["working", "idle", "blocked"]:
            self.save(turn=1, status_ms=stamp, status=dict(status,state=state))
            self.cli(*release, ok=False)
        self.save(turn=1, status_ms=stamp, status=status)
        for text in ["", "❯", blank + "\n❯ draft", blank.replace("❯ ","❯ draft"),
                     blank.replace("❯ ","❯ \n  unfinished"), blank + "\n1. Yes",
                     blank.replace("CENCI-RELEASE","CENCI-RELEASE\n● New answer.")]:
            view.write_text(text)
            self.cli(*release, ok=False)
        view.write_text(blank)
        self.assertFalse((self.root / "sent").exists())
        self.assertEqual(self.cli(*release), "submitted")
        self.cli(*release, ok=False)
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def release_during_planner_stop(self, changed=False, prior=None):
        invoke = self.claude_implementation()
        self.issue = "43"
        handle = self.cli(*invoke, data="/cenci:implement 43 --orchestrated=new")
        digest = (self.root / "initial").read_text().split("--invocation=")[1]
        self.worker_cli("pickup", self.issue, "implement", digest)
        if prior:
            hook, answer = self.ask_implementation_question(turn=6)
            self.assertEqual(self.cli(*answer, data="1. Integration."), "queued")
            self.assertEqual(hook.wait(timeout=3), 2)
            if prior == "closed":
                self.assertEqual(self.question_hook("UserPromptSubmit").wait(timeout=3), 0)
        message = "Plan saved.\nCENCI-RELEASE"
        (self.root / "view").write_text(message + "\n─────\n❯ \n─────")
        (self.root / "release").touch()
        status = dict(status=dict(app="claude-code", state="done"), status_ms=int(time.time()*1000))
        # Core consumes next-terminal after returning its first snapshot. Start
        # the real asynchronous Stop hook only once the host has seen done.
        following = self.root / "next-terminal"
        turn = 7 if prior else 6
        self.save(turn=turn + 1 if changed else turn, **status)
        (self.root / "terminal").rename(following)
        self.save(turn=turn, **status)
        with ThreadPoolExecutor(max_workers=1) as pool:
            result = pool.submit(self.cli, "release", self.issue, handle, ok=not changed)
            deadline = time.monotonic() + 3
            while following.exists() and time.monotonic() < deadline:
                time.sleep(.01)
            self.assertFalse(following.exists())
            self.assertEqual(self.question_hook(message=message).wait(timeout=3), 0)
            return result.result(timeout=5)

    def test_planner_can_release_when_done_precedes_the_receipt(self):
        self.assertEqual(self.release_during_planner_stop(), "submitted")
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_planner_can_release_when_done_still_shows_the_previous_answer(self):
        self.assertEqual(self.release_during_planner_stop(prior="answered"), "submitted")
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_planner_can_release_when_done_still_shows_the_closed_inbox(self):
        self.assertEqual(self.release_during_planner_stop(prior="closed"), "submitted")
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_late_receipt_cannot_release_another_turn(self):
        self.release_during_planner_stop(changed=True)
        self.assertFalse((self.root / "sent").exists())

    def test_neither_a_question_nor_its_answer_is_a_release_receipt(self):
        hook, answer = self.completed_question()
        self.save(turn=1, status=dict(app="claude-code", state="done"), status_ms=int(time.time()*1000))
        (self.root / "view").write_text("Plan saved.\nCENCI-RELEASE\n─────\n❯ \n─────")
        (self.root / "release").touch()
        self.cli("release", self.issue, self.handle, ok=False)
        self.assertEqual(self.cli(*answer, data="1. Integration."), "queued")
        self.assertEqual(hook.wait(timeout=3), 2)
        self.cli("release", self.issue, self.handle, ok=False)
        self.assertFalse((self.root / "sent").exists())

    def test_release_viewer_only_focuses_the_identified_done_turn(self):
        self.start_refinement("claude")
        status = dict(app="claude-code", state="done")
        self.save(turn=1, status=status, cols=80, rows=24)
        focus = ("focus", self.issue, self.handle)
        (self.root / "viewer.py").write_text(r"""
import json, struct, sys
from pathlib import Path
r, w = sys.stdin.buffer, sys.stdout.buffer
def request(method, result):
    channel, kind, length = struct.unpack('<IBI', r.read(9))
    body = json.loads(r.read(length))
    assert (channel, kind, body["method"], body["params"]["terminal"]) == (0, 0, method, "t1")
    if method == 'terminal.attach':
        assert body["params"]["cols"] == 80 and body["params"]["rows"] == 24
    data = json.dumps(dict(id=body["id"], result=result)).encode()
    w.write(struct.pack('<IBI', 0, 0, len(data)) + data)
    w.flush()
hello = json.loads(r.readline())
assert hello['method'] == "hello" and hello["params"]["framed"]
print(json.dumps(dict(id=hello["id"], result=dict(generation=1,framed=True))), flush=True)
terminal = Path('terminal')
row = json.loads(terminal.read_text())
request('terminal.get', row)
request('terminal.attach', dict(channel=7))
assert struct.unpack('<IBIB', r.read(10)) == (7, 4, 1, 1)
Path('focused').touch()
row["status"]["state"] = 'idle'
terminal.write_text(json.dumps(row))
assert struct.unpack('<IBI', r.read(9)) == (7, 2, 0)
Path('detached').touch()
""")
        for screen in ("", "❯ unsent", "Select an option", "❯\n❯ draft"):
            (self.root / "view").write_text(screen)
            self.cli(*focus, ok=False)
        self.assertFalse((self.root / "focused").exists())
        (self.root / "view").write_text("Completed.\n❯ ")
        self.assertEqual(self.cli(*focus), "idle")
        self.assertTrue((self.root / "detached").exists())
        self.assertFalse((self.root / "sent").exists())

    def test_completed_codex_turn_requires_an_explicit_single_use_handoff(self):
        self.start_refinement()
        self.policy(False)
        self.delegate()
        handoff = ("yield-refine", self.issue, self.handle)
        self.worker_cli(*handoff, "reply", ok=False)
        self.worker_cli("pickup", self.issue, "refine", self.handle)
        self.cli(*handoff, "reply", ok=False)
        self.worker_cli(*handoff, "approve", ok=False)
        marker = self.worker_cli(*handoff, "reply")
        self.assertRegex(marker, r"^CENCI-REPLY [0-9a-f]{32}$")
        reply = ("reply-refine", self.issue, self.handle, marker.split()[1])
        self.save(turn=1, status=dict(app="codex", state="done"), status_ms=int(time.time()*1000))
        prompt = "› Ask Codex to do anything"
        screen = self.root / "view"
        text = f"• Ready.\n  {marker}\n\n  Worked for 1s • 8:00 AM\n\n{prompt}"
        footer = "\n\n  Model high · /workspace · Context 18% used\n  ← for agents · ? for shortcuts"
        (self.root / "sent").unlink()
        for bad in [prompt, text+" else", text+"\n  draft", text+"\n\n1. Yes", text+footer+"\n› draft",
                    text.replace(marker,marker+"\nAnother message")]:
            screen.write_text(bad)
            self.cli(*reply, data="Continue", ok=False)
        with patch.dict(self.env, PLUGIN_ROOT=str(route.parents[3])):
            hook = json.loads(self.invoke("sh", route.parents[3] / "codex/hook-output.sh", "stop"))["systemMessage"]
        actual = text.replace("  Worked for 1s • 8:00 AM", "↳ Hook · " + hook)
        screen.write_text(actual + footer)
        for bad in ["", "/exit", "$cenci:refine apply 42", "one\ntwo"]:
            self.cli(*reply, data=bad, ok=False)
        self.cli("release-refine", *reply[1:], ok=False)
        self.cli("send",self.issue,self.handle,data="Continue",ok=False)
        done = dict(turn=1, status=dict(app="codex", state="done"), status_ms=int(time.time()*1000))
        for conflict in [dict(status_ms=1), dict(turn=0), dict(records={"task": {"state":"working"}}),
                         dict(status=dict(app="codex", state="done", kind="permission")),
                         dict(status=dict(app="codex", state="working")), dict(created_ms=1)]:
            self.save(**dict(done, **conflict))
            self.cli(*reply, data="Continue", ok=False)
        self.save(**done)
        (self.root / "next-terminal").write_text(json.dumps({**self.live, **done, "turn":2}))
        self.cli(*reply, data="Continue", ok=False)
        self.save(**done)
        self.assertFalse((self.root / "sent").exists())
        self.assertEqual(self.cli(*reply, data="Continue"), "submitted")
        self.cli(*reply, data="Replay", ok=False)
        self.assertEqual((self.root / "sent").read_text(), "Continue")
        marker = self.worker_cli(*handoff, "release")
        screen.write_text("• " + marker + "\n↳ Hook · " + hook.replace("Shared guidance", "\n  Shared guidance")
                          + "\n\n" + prompt + footer)
        release = ("release-refine", self.issue, self.handle, marker.split()[1])
        self.save(turn=2, status=dict(app="codex", state="done"), status_ms=int(time.time()*1000))
        self.assertEqual(self.cli(*release), "submitted")
        self.cli(*release, ok=False)
        self.assertEqual((self.root / "sent").read_text(), "/exit")

    def test_revocation_cancels_an_outstanding_codex_reply(self):
        self.start_refinement()
        self.policy(False)
        self.delegate()
        self.worker_cli("pickup", self.issue, "refine", self.handle)
        marker = self.worker_cli("yield-refine", self.issue, self.handle, "reply")
        (self.root / "view").write_text("• " + marker + "\n\n› Ask Codex to do anything")
        self.save(turn=1, status=dict(app="codex", state="done"), status_ms=int(time.time()*1000))
        self.cli("revoke-refine", self.issue, self.handle)
        self.cli("reply-refine", self.issue, self.handle, marker.split()[1], data="Continue", ok=False)
        self.assertNotEqual((self.root / "sent").read_text(), "Continue")

    def claude_implementation(self):
        run = json.loads(self.cli("bind", "43", "implement"))["run"]
        self.env.update(EXPECT="cf", NAME="cenci-" + run[:20],
                        CLIENT="claude", ISSUE="43", STAGE="implement", ROUTE=str(route),
                        HC_TERMINAL_ID="t9", HC_TERMINAL_SOCKET="/tmp/fake",
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        (self.root / "caller").write_text(json.dumps(dict(address="t9", state="live")))
        self.live.update(name=self.env["NAME"], turn=5)
        self.save()
        return ("invoke", "43", "implement", "standard")

    def test_long_constraints_never_pasted_and_only_bound_workflow_can_pick_up(self):
        invoke = self.claude_implementation()
        command = "/cenci:implement 43 --orchestrated=" + "a" * 64 + " --draft-handoff"
        constraints = 'Apply orchestrate L stories. ' + 'Keep "→" $(touch forbidden) ' * 500
        h = self.cli(*invoke, data=command + " " + constraints)
        self.assertTrue((self.root / "opened").exists())
        self.assertFalse((self.root / "sent").exists())
        initial = (self.root / "initial").read_text()
        self.assertRegex(initial, "^" + command + " --invocation=[a-f0-9]{64}$")
        digest = initial.split("--invocation=")[1]
        self.assertEqual(self.cli("recover", "43", "implement"), h)
        self.assertEqual(self.cli("delivery", "43", h), "unconfirmed")
        self.save(status=dict(state="working", app="claude-code"))
        self.assertEqual(self.cli("delivery", "43", h), "unconfirmed")
        self.save(turn=6)
        self.assertEqual(self.cli("delivery", "43", h), "unconfirmed")
        self.cli("pickup", "43", "implement", digest, ok=False)
        self.worker_cli("pickup", "43", "implement", "0" * 64, ok=False)
        self.worker_cli("pickup", "43", "refine", digest, ok=False)
        self.worker_cli("pickup", "42", "implement", digest, ok=False)
        wrong = self.cli("register", "43", "implement", "claude")
        with patch.dict(self.env, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=wrong):
            self.cli("pickup", "43", "implement", digest, ok=False)
        request = self.root / ".plans" / (".invocation-" + digest)
        packet = request.read_bytes()
        request.write_bytes(packet.replace(b"Keep", b"Skip"))
        self.worker_cli("pickup", "43", "implement", digest, ok=False)
        request.write_bytes(packet)
        result = json.loads(self.worker_cli("pickup", "43", "implement", digest))
        self.assertEqual(result["command"], command)
        self.assertEqual(result["constraints"], constraints)
        self.assertEqual(result["actor"], dict(role="coordinator", terminal="t9"))
        self.assertEqual(self.cli("delivery", "43", h), "picked-up")
        self.worker_cli("pickup", "43", "implement", digest, ok=False)
        self.worker_cli("reject-invocation", "43", "implement", digest, ok=False)
        self.cli("send", "43", h, data="Use the project gate.")
        self.cli("send", "43", h, data=command, ok=False)
        self.assertTrue((self.root / "sent").read_text().startswith('<hc from="t9">'))
        self.save(state="finished")
        self.cli("retry", "43", h, "standard", ok=False)
        self.save(created_ms=1234568)
        self.cli("delivery", "43", h, ok=False)

    def test_retry_requires_explicit_sandbox_rejection_finished_and_single_successor(self):
        invoke = self.claude_implementation()
        command = "/cenci:implement 43 --orchestrated=new"
        h = self.cli(*invoke, data=command)
        digest = (self.root / "initial").read_text().split("--invocation=")[1]
        retry = ("retry", "43", h, "standard")
        self.save(state="finished")
        self.cli(*retry, ok=False)
        self.save()
        self.cli("reject-invocation", "43", "implement", digest, ok=False)
        self.worker_cli("reject-invocation", "43", "implement", digest)
        self.worker_cli("worker", "43", "implement", "claude", ok=False)
        self.worker_cli("pickup", "43", "implement", digest, ok=False)
        self.assertEqual(self.cli("delivery", "43", h), "rejected")
        self.cli(*retry, ok=False)
        self.save(state="finished")
        self.cli("retry", "43", h, "openai", ok=False)
        self.save(created_ms=1234568)
        (self.root / "terminal").rename(self.root / "next-terminal")
        self.save(state="finished")
        fresh = self.cli(*retry)
        self.assertNotEqual(fresh, h)
        successor = (self.root / "initial").read_text().split("--invocation=")[1]
        self.assertNotEqual(successor, digest)
        self.worker_cli("pickup", "43", "implement", digest, ok=False)
        self.worker_cli("pickup", "43", "implement", successor)
        self.assertEqual(self.cli("delivery", "43", fresh), "picked-up")
        self.save(state="finished")
        self.cli(*retry, ok=False)

    def test_direct_review_and_repair_are_pinned_to_their_stage(self):
        run = json.loads(self.cli("bind", "44", "address-review"))["run"]
        self.env.update(EXPECT="cf", NAME="cenci-" + run[:20], ROUTE=str(route),
                        AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent="claude")))
        for generation, stage in enumerate(("review", "address-review", "ci-repair", "merge-repair"), 1):
            self.save(name=self.env["NAME"], created_ms=1000 + generation)
            command = "/cenci:" + stage + " 44"
            h = self.cli("invoke", "44", stage, "standard", data=command)
            initial = (self.root / "initial").read_text()
            self.assertRegex(initial, "^" + command + " --invocation=[a-f0-9]{64}$")
            digest = initial.split("--invocation=")[1]
            self.worker_cli("pickup", "44", "implement", digest, ok=False)
            self.worker_cli("pickup", "44", stage, digest)
            self.assertEqual(self.cli("delivery", "44", h), "picked-up")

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
            self.cli("invoke", "43", "implement", "standard", data=text, ok=False)
        self.assertFalse((self.root / "sent").exists())
        text = "/cenci:implement 43 --orchestrated=new Apply orchestrate L stories."
        self.cli("send", "43", h, data=text, ok=False)
        self.assertFalse((self.root / "sent").exists())
        for bad in (" --orchestrated=new", " --plan-only", " --invocation=fake", "\n/exit", "\x1b[A"):
            self.cli("invoke", "43", "implement", "standard", data=text + bad, ok=False)
        self.assertFalse((self.root / "initial").exists())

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


if os.environ.get("CENCI_TEST_CLAUDE_CLIENT") == "1":
    native = runpy.run_path(str(route.parents[3] / "tests/orchestrate-client-smoke.py"))
    def smoke(self):
        invoke = self.claude_implementation()
        text = "/cenci:implement 43 --orchestrated=new Apply orchestrate L stories. " + "Scope " * 1200
        h = self.cli(*invoke, data=text)
        with self.sandbox():
            native["check"](route, self.root, self.env["CENCI_LAUNCH_ID"])
        self.assertEqual(self.cli("delivery", "43", h), "picked-up")
    Herdr.test_native = smoke
    unittest.main(argv=[sys.argv[0], "Herdr.test_native"])
else:
    unittest.main()
PY
