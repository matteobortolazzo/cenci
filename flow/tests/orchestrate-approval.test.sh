#!/usr/bin/env bash
# The CLI probes live in watch/pipeline_coordinated_test.go. Pin the handoff
# between the two independent Claude sessions here.
set -euo pipefail
directory="$(dirname "${BASH_SOURCE[0]}")" || exit 2
here="$(cd "$directory" && pwd -P)" || exit 2
python3 - "$here/../skills" <<'PY'
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

skills = Path(sys.argv.pop()).resolve()


def prose(path, heading=None):
    text = re.sub(r"^```.*?^```[ \t]*$", "", (skills / path).read_text(), flags=re.M | re.S)
    if heading:
        parts = re.split(r"^#{2,4} ", text, flags=re.M)
        [text] = [s for s in parts if s.startswith(heading + "\n")]
    return " ".join(text.split())


class Approval(unittest.TestCase):
    def test_delegated_refinement_verifies_the_launch_before_any_writes(self):
        dispatcher = prose("refine/SKILL.md").split("**Client dispatch**")[0]
        self.assertIn("Only in explicit Default mode", dispatcher)
        self.assertLess(dispatcher.index("--delegated="), dispatcher.index("1. A planning request"))
        for entry in ("SKILL.md", "codex.md"):
            self.assertIn("**Delegated Codex refinement**", prose("orchestrate/" + entry))
        guide = prose("orchestrate/references/coordinate.md", "Delegated Codex refinement")
        self.assertIn("refinement.confirmBeforeApply", guide)
        self.assertIn("Never convert an existing Plan session or attachment", guide)
        procedure = prose("refine/codex.md", "Delegated refinement")
        steps = ["require-runtime.sh", "delegated-refine <id> <handle>", "Guard canary preflight",
                 "Delegated Default-mode transport", "init <ckpt>", "verify <ckpt>",
                 "advance <ckpt>", "complete <ckpt>"]
        positions = [procedure.index(step) for step in steps]
        self.assertEqual(positions, sorted(positions))
        self.assertIn("Never implement source", procedure)
        self.assertIn("yield-refine <id> <handle> reply", procedure)
        completed = prose("orchestrate/references/coordinate.md", "Completed Codex turns")
        for action in ("reply", "release"):
            self.assertIn("CENCI-" + action.upper() + " <token>", procedure)
            self.assertIn(action + "-refine <id> <handle> <token>", completed)
        self.assertIn("human-only stops", completed)

    def test_coordinator_never_sends_plain_attended_implement(self):
        claude = prose("orchestrate/SKILL.md")
        self.assertIn("plan-check <id> --require-authorized", claude)
        self.assertIn("plan.authorizedSha256", claude)
        sizing = "Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42."
        self.assertIn(f"`/cenci:refine 42 {sizing}`", claude)
        self.assertCountEqual(re.findall(r"`/cenci:implement 42([^`]*)`", claude),
                              [f" --orchestrated=new {sizing}",
                               f" --orchestrated=<sha256> {sizing}"])
        self.assertIn("Only the human", claude)
        self.assertIn("cenci dispatch approve <id>", claude)

    def test_worker_rechecks_before_ordinary_resume(self):
        gate = prose("implement/SKILL.md", "Plan Verification")
        before_resume = gate.split("- **`resume`**", 1)[0]
        self.assertIn("--orchestrated=new", before_resume)
        self.assertIn("only `none`", before_resume)
        self.assertIn("plan-check <id> --require-authorized", before_resume)
        self.assertIn("plan.authorizedSha256", before_resume)
        self.assertIn("before any mutation", before_resume)
        self.assertIn("never fall back", before_resume)

    def test_only_a_completed_coordinated_planner_yields_its_tab(self):
        phase = "implement/phases/phase-1-plan.md"
        new = prose(phase, "New Plan")
        self.assertIn("**Coordinated planning handoff**", new)
        self.assertIn("--orchestrated=<sha256>", new)
        self.assertNotIn("Phases 2–9 require invocation with a plan-file argument", new)
        held = prose(phase, "Eligibility Verdict").split("**Held outcome.**")[1]
        self.assertIn("**Coordinated planning handoff**", held)
        stop = prose(phase, "Coordinated planning handoff")
        for rule in ("--orchestrated=new", "Recovery and release", "held", "awaiting-input",
                     "same-session", "last line", "no approval"):
            self.assertIn(rule, stop)
        self.assertNotIn("CENCI-RELEASE", prose(phase, "Plan-only handoff"))
        guide = prose("orchestrate/references/coordinate.md", "Recovery and release")
        self.assertIn("Coordinated planning handoff", guide)
        self.assertIn("plan-check <id> --require-authorized", guide)

    def test_both_transitions_consume_the_pin_even_on_resume(self):
        gate = prose("implement/phases/phase-2-worktree.md", "Gate Check")
        saved = gate.split("- (a)", 1)[1].split("- (b)", 1)[0]
        self.assertIn("--orchestrated=<sha256>", saved)
        self.assertIn("Plan Verification", saved)
        verify = gate.split("Verify:", 1)[1].split("2. The plan file", 1)[0]
        self.assertIn("case (a)", verify)
        for stage in ("plan", "execute"):
            self.assertIn(f"cenci pipeline {stage} <id> --use-authorization <sha256>", gate)
        self.assertIn("including no-op transitions", gate)
        self.assertIn("plan-check <id> --require-authorized", gate)
        self.assertIn("Never retry with `--approve`", gate)
        self.assertIn("cenci pipeline plan <id> --approve", gate)  # ordinary attended route

    def test_codex_still_requires_a_human_for_apply(self):
        codex = prose("orchestrate/codex.md")
        self.assertIn("Only a human issues the fresh `apply`", codex)
        self.assertNotIn("--orchestrated=", codex)

    def test_refinement_needs_no_context_meter_and_recovery_never_promotes_a_draft(self):
        runtime = prose("codex-runtime/SKILL.md", "Persist step")
        self.assertLess(runtime.index("Approval check, before anything else"), runtime.index("native low-context"))
        self.assertNotIn("budget refine", runtime)
        self.assertNotIn("unknown capacity", runtime)
        self.assertIn("never establishes approval", runtime)
        self.assertIn("Guard canary preflight", runtime)
        guide = prose("orchestrate/references/coordinate.md", "Context budgets")
        self.assertIn("Missing telemetry never blocks work", guide)
        self.assertNotIn("budget refine", guide)
        self.assertIn("native low-context", guide)
        for client in ("SKILL.md", "codex.md"):
            with self.subTest(client=client):
                entry = prose("refine/" + client).split("**Sizing recovery entry.**")[0]
                self.assertNotIn("budget refine", entry)
                for step in ("resume-refine", "pack-refine", "no numeric context check",
                             "native low-context", "Refinement recovery"):
                    self.assertIn(step, entry)
        recovery = prose("orchestrate/references/coordinate.md", "Refinement recovery")
        for gate in ("Plan mode", "coordinator", "save-refine", "same-session",
                     "human-only", "untrusted", "verify", "never infer approval"):
            self.assertIn(gate, recovery)


    def test_initial_grants_cannot_replace_a_prior_plan(self):
        phase = "implement/phases/phase-1-plan.md"
        for heading in ("Trivial Fast Path", "Lean Approval Path", "Persist the Plan"):
            with self.subTest(heading=heading):
                rule = prose(phase, heading)
                self.assertIn("publish-new-plan.sh", rule)
                self.assertIn("--new-plan-sha256 <sha256>", rule)
                self.assertIn("never drop", rule)

    def test_escalations_use_create_only_publication(self):
        for heading in ("Unattended Escalation Path", "Pane Stop Question"):
            with self.subTest(heading=heading):
                rule = prose("implement/phases/phase-1-plan.md", heading)
                before_post = rule.split("2. **Post the question", 1)[0]
                self.assertIn("--orchestrated=new", before_post)
                self.assertIn("publish-new-plan.sh", before_post)
                self.assertIn("stop before posting", before_post)


class FirstPublication(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        subprocess.run(["git", "init", "-q"], cwd=self.root, check=True)
        self.plans = self.root / ".plans"
        self.plans.mkdir()
        self.target = self.plans / "42-add-thing.md"
        self.private = self.root / "private"
        self.private.mkdir(mode=0o700)
        self.candidate = self.private / "plan.md"
        self.body = b"private fixture\r\nwith exact bytes\n"
        self.candidate.write_bytes(self.body)
        fake = self.root / "cenci"
        fake.write_text("""#!/usr/bin/env bash
set -eu
[[ $* == 'pipeline plan-check 42' ]] || exit 2
if [[ -f fail ]]; then exit 1; fi
if compgen -G '.plans/42-*.md' >/dev/null; then
    echo '{"decision":"resume","pipeline":{"stage":"prepared"},"warnings":[]}'
else
    echo '{"decision":"none","pipeline":{"stage":"prepared"},"warnings":[]}'
fi
""")
        fake.chmod(0o700)
        self.env = {"PATH": f"{self.root}:/usr/bin:/bin", "HOME": str(self.root)}

    def publish(self, slug="add-thing"):
        return subprocess.run(
            ["bash", skills / "implement/scripts/publish-new-plan.sh", "42", slug, self.candidate],
            cwd=self.root, env=self.env, capture_output=True)

    def test_installs_exact_bytes_once_and_returns_their_digest(self):
        result = self.publish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip().decode(), hashlib.sha256(self.body).hexdigest())
        self.candidate.write_bytes(b"later mutation")
        self.assertEqual(self.target.read_bytes(), self.body)
        self.assertEqual(list(self.plans.iterdir()), [self.target])

    def test_racing_writer_wins_without_being_overwritten(self):
        self.target.write_bytes(b"another writer")
        result = self.publish()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(result.stdout)
        self.assertEqual(self.target.read_bytes(), b"another writer")
        self.assertEqual(list(self.plans.iterdir()), [self.target])

    def test_rejects_path_escape_and_linked_destination(self):
        self.assertNotEqual(self.publish("../escape").returncode, 0)
        real = self.root / "elsewhere"
        self.plans.rename(real)
        self.plans.symlink_to(real, target_is_directory=True)
        self.assertNotEqual(self.publish().returncode, 0)
        self.assertEqual(list(real.iterdir()), [])

    def test_two_titles_do_not_publish_two_plans_for_one_ticket(self):
        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(self.publish, ["title-a", "title-b"]))
        self.assertEqual(sum(r.returncode == 0 for r in results), 1)
        [winner] = self.plans.glob("42-*.md")
        self.assertEqual(winner.read_bytes(), self.body)
        self.assertNotEqual(self.publish("title-c").returncode, 0)

    def test_failed_inventory_cannot_be_taken_as_absence(self):
        (self.root / "fail").touch()
        self.assertNotEqual(self.publish().returncode, 0)
        self.assertEqual(list(self.plans.iterdir()), [])

    def test_no_candidate_symlink_or_empty_plan(self):
        self.candidate.rename(self.private / "other")
        self.candidate.symlink_to(self.private / "other")
        self.assertNotEqual(self.publish().returncode, 0)
        self.candidate.unlink()
        self.candidate.touch()
        self.assertNotEqual(self.publish().returncode, 0)
        self.assertFalse(self.target.exists())

    def test_draft_with_the_right_header_and_digest_cannot_be_applied(self):
        route = skills / "orchestrate/scripts/route.mjs"
        checkpoint = skills.parent / "codex/checkpoint.mjs"
        ckpt = ".cenci/checkpoints/refine-42.json"
        host = dict(PATH=f"{self.root}:" + os.environ["PATH"], HOME=str(self.root))
        def call(*args, ok=True, data="", env=host, reason=None):
            result = subprocess.run(args, cwd=self.root, env=env, input=data, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0 if ok else 2, (args, result.stderr))
            if reason:
                self.assertIn(reason, result.stderr)
            return result.stdout.strip()
        call("git", "remote", "add", "origin", "https://github.com/org/demo.git")
        call("git", "-c", "user.name=Test", "-c", "user.email=test@example.com",
             "commit", "-qm", "seed", "--allow-empty")
        gh = self.root / "gh"
        gh.write_text("""#!/bin/sh
echo '{"number":42,"title":"Test","body":"","state":"OPEN","updatedAt":"2026-01-02T00:00:00Z"}'
""")
        gh.chmod(0o700)
        call("node", route, "bind", "42", "refine")
        launch = call("node", route, "register", "42", "refine", "codex")
        sandbox = dict(host, CENCI_SANDBOX="1", CENCI_LAUNCH_ID=launch)
        call("node", route, "header", "refine", "42", ok=False)
        proposal = call("node", route, "header", "refine", "42", env=sandbox) + "\nThe original candidate"
        basis = json.loads(call("node", route, "resume-refine", "42", "codex", env=sandbox))["basis"]
        notes = dict(proposal=proposal, answers=[], decisions=[], assumptions=[], investigation=[],
                     sizing=[], specialist=[], sources=["issue 42"], remaining=["Approval"])
        draft = call("node", route, "pack-refine", "42", "codex", basis, "new",
                     data=json.dumps(notes), env=sandbox)
        self.assertEqual(json.loads(draft)["notes"]["proposal"], proposal)
        attachment = self.root / "approved-plan.md"
        attachment.write_text(proposal)
        check = ("node", route, "check", "refine", "42", attachment)
        call(*check, data=proposal, ok=False)
        self.assertEqual(call(*check, data=proposal, env=sandbox), "persist-only")
        attachment.write_text(draft)
        call(*check, data=proposal, env=sandbox, ok=False)
        rel = ".plans/codex/refine-42.md"
        (self.plans / "codex").mkdir()
        (self.root / rel).write_text(draft)
        digest = call("node", checkpoint, "digest", rel, env=sandbox)
        self.assertEqual(digest, hashlib.sha256(draft.encode()).hexdigest())
        call("node", checkpoint, "init", ckpt, "refine", "42", "planned",
             "--plan-path", rel, "--plan-digest", digest, env=sandbox)
        before = (self.root / ckpt).read_bytes()
        call("node", checkpoint, "verify", ckpt, "refine", "42", env=sandbox, ok=False,
             reason="missing or conflicting plan handoff")
        call("node", route, "resume-refine", "42", "codex", env=sandbox, ok=False)
        self.assertEqual(json.loads(call("node", route, "poll", "42"))[0]["action"], "hold")
        self.assertEqual((self.root / ckpt).read_bytes(), before)


unittest.main()
PY
