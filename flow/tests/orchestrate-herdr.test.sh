#!/usr/bin/env bash
# Drive the complete launcher in a disposable checkout, with stub Core and cenci.
set -euo pipefail
here="$(dirname "${BASH_SOURCE[0]}")" || exit 2
python3 - "$here/../skills/orchestrate/scripts/route.mjs" <<'PY'
import json
import os
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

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
    fi ;;
  read)
    if [ -f screen ] && [ "$3" = --lines ] && [ "$4" -gt 20 ]; then cat screen; fi
    echo 'verified prompt'; if [ -f change ]; then echo '{}' > terminal; fi ;;
  send)
    [ "$2" = --if ] && [ "$3" = idle ] && [ "$4" = -- ] && [ "$5" = t1 ] &&
      [ "$#" = 6 ] || exit 2
    [ ! -f busy ] || exit 1
    if [ -n "${HC_TERMINAL_ID:-}" ]; then printf '<hc from="%s">' "$HC_TERMINAL_ID" > sent; exit; fi
    printf '%s' "$6" > sent ;;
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
    [ "$2" = "${EXPECT:-xa}" ] && [ -z "${TMUX:-}${TMUX_PANE:-}" ] && [ "${#CENCI_RUN_LAUNCH_ID}" = 32 ] || exit 1
    if [ -n "${ROUTE:-}" ]; then
      CENCI_SANDBOX=1 CENCI_LAUNCH_ID="$CENCI_RUN_LAUNCH_ID" node "$ROUTE" worker 42 "$STAGE" "$CLIENT" > verified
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
        (self.root / "terminal").write_text(json.dumps({**self.live, **kw}))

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

    def start_refinement(self, client="codex"):
        self.invoke("git", "-c", "user.name=Test", "-c", "user.email=test@example.com",
                    "commit", "-qm", "seed", "--allow-empty")
        self.issue = "42" if client == "codex" else "43"
        self.client = client
        if client == "claude":
            run = json.loads(self.cli("bind", self.issue, "refine-only", client, "codex"))["run"]
            self.live["name"] = "cenci-" + run[:20]
            self.save()
            self.env.update(EXPECT="cf", NAME=self.live["name"],
                            AUDIT=json.dumps(dict(json.loads(self.env["AUDIT"]), agent=client)))
        self.stub("gh", """[ "$1 $2" = "issue view" ] && [ "$3" = "$ISSUE" ] || exit 1
cat issue""")
        self.env["ISSUE"] = self.issue
        self.source = dict(number=int(self.issue), title="Demo", body="Keep this scope",
                           updatedAt="2026-03-19T10:00:00Z", state="OPEN", labels=[])
        (self.root / "issue").write_text(json.dumps(self.source))
        self.handle = self.cli("open", self.issue, "refine", "standard")
        self.notes = dict(answers=["Q1 → local only"], decisions=["No polling"],
                          assumptions=["Linux and macOS"], investigation=["Existing retry is idempotent"],
                          sizing=["Independent planner: 2 files, 90–140 lines, tests included"],
                          specialist=["Validated ordering, re-read before retry"],
                          sources=["src/service.go:44-59", "tests/test.go:22", "issue comment 739"],
                          remaining=["Check coverage", "Render proposal"], proposal=None)

    def resume(self, *args):
        return json.loads(self.cli("resume-refine", self.issue, self.client, *args))

    def pack(self, state, **kw):
        return self.cli("pack-refine", self.issue, self.client, state["basis"], state.get("digest", "new"),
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
        self.cli("check", "refine", self.issue, data=packet, ok=False)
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
        self.cli("resume-refine", self.issue, self.client, digest, ok=False)
        self.assertGreater(self.resume()["bytes"], len(self.notes["proposal"].encode()))
        self.assertEqual(self.resume(new_digest, "sizing")["notes"], {"sizing": self.notes["sizing"]})
        self.cli("resume-refine", self.issue, self.client, new_digest, "__proto__", ok=False)
        self.assertEqual(self.resume(new_digest)["notes"], self.notes)
        self.assertFalse((self.root / ".cenci").exists())
        self.assertFalse((plans / "codex").exists())

    def test_draft_rejects_stale_sources_wrong_assignment_and_mutation_from_a_worker(self):
        self.start_refinement()
        initial = self.resume()
        packet = self.pack(initial)
        self.cli("resume-refine", "42", "claude", ok=False)
        self.cli("resume-refine", "43", "codex", ok=False)
        self.env.update(CENCI_SANDBOX="1", CENCI_LAUNCH_ID="wrong")
        self.cli("resume-refine", "42", "codex", ok=False)
        self.publish(packet, ok=False)
        self.env.pop("CENCI_SANDBOX")
        self.env.pop("CENCI_LAUNCH_ID")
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
        self.cli("resume-refine", "42", "codex", ok=False)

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
            self.cli("resume-refine", "42", "codex", ok=False)
            self.publish(packet, ok=False)
            self.assertEqual(file.read_text(), broken)
        file.rename(self.root / "private")
        (self.root / "private").write_text(original)
        file.symlink_to(self.root / "private")
        self.cli("resume-refine", "42", "codex", ok=False)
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
        self.cli("resume-refine", "42", "codex", ok=False)
        self.cli("resume-refine", "42", "codex", second, ok=False)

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
        self.cli("resume-refine", self.issue, self.client, "0" * 64, "proposal", ok=False)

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

    def test_persist_finishing_during_a_live_read_takes_priority_over_draft_data(self):
        self.start_refinement()
        pin = self.publish(self.pack(self.resume()))
        state = self.resume()
        checkpoint = route.parents[3] / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        rel = ".plans/codex/refine-42.md"
        (self.root / rel).parent.mkdir()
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
        screen.write_text("status\n  " + "\r\n  ".join(packet[i:i+80] for i in range(0, len(packet), 80)) + "\n")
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

    def test_draft_requires_the_audited_refiner_and_a_live_source_read(self):
        (self.root / "skip-audit").touch()
        self.start_refinement()
        packet = self.pack(self.resume())
        self.publish(packet, ok=False)
        (self.root / "issue").write_text(json.dumps(dict(self.source, number=43)))
        self.cli("resume-refine", self.issue, self.client, ok=False)
        (self.root / "issue").write_text(json.dumps(dict(self.source, updatedAt="1")))
        self.cli("resume-refine", self.issue, self.client, ok=False)
        (self.root / "issue").write_text("{}")
        self.cli("resume-refine", self.issue, self.client, ok=False)
        self.stub("gh", "exit 1")
        self.cli("resume-refine", self.issue, self.client, ok=False)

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

        self.start_refinement()
        h = self.handle
        self.cli("send", "42", h, data="/plan $cenci:refine 42 Apply orchestrate L stories.")
        approved = self.cli("header", "refine", "42") + "\nScope and acceptance criteria\n"
        self.notes.update(proposal=approved, remaining=["Same-session approval and persist"])
        pending = self.pack(self.resume())
        pin = self.publish(pending)
        self.assertEqual(self.resume(pin)["notes"]["proposal"], approved)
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
        digest = self.invoke("node", checkpoint, "digest", rel)
        ck("init", "planned", "--plan-path", rel, "--plan-digest", digest)
        self.assertEqual(self.resume(), {"status": "planned"})
        self.publish(pending, ok=False)
        (self.root / rel).write_text(approved + "tampering")
        self.cli("resume-refine", "42", "codex", ok=False)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "hold")
        (self.root / rel).write_text(approved)
        self.assertEqual(json.loads(self.cli("poll", "42"))[0]["action"], "await-human-apply")
        self.cli("open", "42", "implement", "standard", ok=False)
        close(h)

        fresh = self.open()
        self.assertNotEqual(h, fresh)
        self.cli("send", "42", fresh, data="$cenci:refine apply 42", ok=False)
        # Simulate the human apply worker's checkpoint and the GitHub read-back.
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
        impl = self.cli("open", "42", "implement", "standard")
        self.assertEqual(json.loads((self.root / "verified").read_text())["implementer"], "claude")
        self.cli("send", "42", impl, data="/cenci:implement 42 --orchestrated=new Apply orchestrate L stories.")
        self.assertTrue((self.root / "sent").read_text().startswith("/cenci:implement 42 --orchestrated=new"))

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
        self.env.update(NAME="cenci-" + run[:20])
        for generation, stage in enumerate(("review", "ci-repair", "address-review"), 1):
            self.save(name=self.env["NAME"], created_ms=1000 + generation)
            h = self.cli("open", "44", stage, "standard")
            self.cli("send", "44", h, data="/cenci:merge-repair 44", ok=False)
            prefix = "/plan " if stage == "address-review" else ""
            text = prefix + "$cenci:" + stage + " 44"
            self.cli("send", "44", h, data=text)
            self.assertEqual((self.root / "sent").read_text(), text)
        self.cli("open", "44", "merge-repair", "standard", ok=False)
        self.assertFalse((self.root / "forbidden").exists())

    def test_reject_failed_audit_without_opening_client(self):
        self.env["AUDIT"] = "{}"
        self.open(ok=False)
        self.assertFalse((self.root / "opened").exists())


unittest.main()
PY
