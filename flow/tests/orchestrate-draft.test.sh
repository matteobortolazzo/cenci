#!/usr/bin/env bash
# Exercise the installed handoff guard and check both native publication routes.
set -euo pipefail
directory="$(dirname "${BASH_SOURCE[0]}")" || exit 2
here="$(cd "$directory" && pwd -P)" || exit 2
python3 - "$here/../skills" <<'PY'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

skills = Path(sys.argv.pop()).resolve()
guard = skills / "implement/scripts/draft-handoff.sh"
sha = "a" * 40
target = ("owner/repo", "73", "main", "feature/42-example", sha, "42", "https://github.com/owner/repo/pull/73")


class Guard(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.plans = self.root / ".plans"
        self.plans.mkdir()
        self.marker = self.plans / ".draft-handoff-42"
        self.issue = dict(number=42, id="ISSUE_node_owner_repo_42")
        self.pr = dict(number=73, isDraft=True, state="OPEN", isCrossRepository=False,
                       baseRefName="main", headRefName=target[3], headRefOid=sha,
                       url=target[6], closingIssuesReferences=[self.issue])
        self.stopped = dict(pr=73, repo="owner/repo", status="stopped", supervisorLive=False)
        self.env = dict(PATH=f"{self.root}:{os.environ['PATH']}", CENCI_SANDBOX="",
                        HOME=str(self.root), GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                        REPO=target[0], PULLS=json.dumps([self.pr]), STATUS=json.dumps(self.stopped),
                        ISSUE=json.dumps(self.issue))
        subprocess.run(["git", "init", "-q"], cwd=self.root, env=self.env, check=True)
        for name, body in {
            "gh": '''case "$*" in
    "repo view --json nameWithOwner --jq .nameWithOwner") echo "$REPO" ;;
    "issue view 42 --repo owner/repo --json id,number") echo "$ISSUE"; exit "${ISSUE_EXIT:-0}" ;;
    "pr list --repo owner/repo --head feature/42-example --state ${LOOKUP_STATE:-all} --limit 2 --json "*)
        case "$*" in *closingIssuesReferences*) ;; *) exit 98 ;; esac
        case "$*" in *url*) ;; *) exit 98 ;; esac
        echo "$PULLS"; exit "${PR_EXIT:-0}" ;;
    *) exit 99 ;;
esac''',
            "cenci": '''test "$*" = "babysit status 73 --require-idle --json" || exit 99
if [ "${ERROR_ONLY:-0}" = 1 ]; then echo "$STATUS" >&2; else echo "$STATUS"; fi
exit "${RESULT:-0}"''',
        }.items():
            path = self.root / name
            path.write_text('#!/bin/sh\necho "$0 $*" >> calls\n' + body + '\n')
            path.chmod(0o700)

    def check(self, *args, expected=None, cwd=None, **extra):
        result = subprocess.run(["bash", guard, *args], cwd=cwd or self.root, env={**self.env, **extra},
                                text=True, capture_output=True)
        if expected is None:
            self.assertEqual(result.returncode, 2, result)
            self.assertEqual(result.stdout, "")
        else:
            self.assertEqual(result.returncode, 0, result)
            self.assertEqual(result.stdout, expected + "\n")

    def test_linked_worker_and_main_share_one_publication_limit(self):
        worker = self.root / ".worktrees" / "ticket"

        def git(*args):
            subprocess.run(["git", *args], cwd=self.root, env=self.env, check=True)

        git("-c", "user.name=Test", "-c", "user.email=test@example.invalid",
            "commit", "-q", "--allow-empty", "-m", "fixture")
        git("worktree", "add", "-q", "--detach", str(worker))
        self.check("reserve", "42", expected="publication=draft", cwd=worker)
        self.assertTrue(self.marker.is_dir())
        self.assertFalse((worker / ".plans").exists())
        self.check("check", "42", "normal")
        self.check("check", "42", "draft", expected="publication=draft")
        self.check("check", "42", "normal", cwd=worker)
        self.check("check", "42", "draft", expected="publication=draft", cwd=worker)

    def test_codex_persisted_limit_blocks_unflagged_resume_before_apply(self):
        # A Codex persist writes the approved artifact and checkpoint only.
        # The reservation directory does not exist until the apply step.
        plan = self.plans / "42-approved.md"
        template = ("---\nticketId: 42\n---\n## Ticket Details\nTicket\n## Implementation Plan\nChange\n"
                    "## Architectural Context\nContext\n## Choices\n")
        plan.write_text(template + "Keep compatibility\n")
        self.check("check", "42", "normal", expected="publication=normal")
        plan.write_text(template + "Publication limit: draft handoff\n")
        (self.plans / "42-second.md").write_text(template)
        self.check("check", "42", "normal")
        self.check("check", "43", "normal", expected="publication=normal")
        (self.plans / "43-other.md").symlink_to(plan)
        self.check("check", "43", "normal")
        self.assertFalse(self.marker.exists())
        self.check("reserve", "42", expected="publication=draft")

    def test_limit_survives_retry_and_plan_archive(self):
        self.plans.rmdir()
        self.check("check", "42", "normal", expected="publication=normal")
        self.check("check", "42", "draft")
        self.check("reserve", "42", expected="publication=draft")
        self.assertTrue(self.marker.is_dir())
        plan = self.plans / "42-example.md"
        plan.write_text("approved plan")
        self.assertEqual(list(self.plans.glob("42-*.md")), [plan])
        self.check("reserve", "42", expected="publication=draft")
        archive = self.plans / "done"
        archive.mkdir()
        plan.rename(archive / plan.name)
        self.check("check", "42", "normal")
        self.check("check", "42", "draft", expected="publication=draft")
        self.check("check", "43", "normal", expected="publication=normal")
        self.check("reserve", "../42")
        self.check("check", "42", "other")

    def test_ambiguous_marker_or_plans_never_means_absent(self):
        for path in (self.marker, self.plans):
            if path == self.plans:
                path.rmdir()
            for dest in (self.root / "missing", self.root):
                path.symlink_to(dest)
                self.check("reserve", "42")
                self.check("check", "42", "normal")
                self.check("check", "42", "draft")
                path.unlink()
            path.touch()
            self.check("reserve", "42")
            self.check("check", "42", "normal")
            path.unlink()
        self.assertFalse((self.root / self.marker.name).exists())

    def test_normal_publication_requires_a_unique_ready_pr_on_the_verified_head(self):
        ready = dict(self.pr, isDraft=False)
        data = dict(LOOKUP_STATE="open", PULLS=json.dumps([ready]))
        self.check("ready", *target, expected="ready=verified", **data)
        self.assertNotIn("cenci babysit", (self.root / "calls").read_text())
        for change in (dict(number=74), dict(isDraft=True), dict(isDraft=None),
                       dict(state="CLOSED"), dict(isCrossRepository=True), dict(baseRefName="dev"),
                       dict(headRefName="another"), dict(headRefOid="b" * 40), dict(url=target[6] + "1"),
                       dict(closingIssuesReferences=[]),
                       dict(closingIssuesReferences=[dict(number=42, id="ISSUE_other_repo")])):
            self.check("ready", *target, LOOKUP_STATE="open", PULLS=json.dumps([{**ready, **change}]))
        self.check("ready", *target, LOOKUP_STATE="open", PULLS=json.dumps([ready, ready]))
        self.check("ready", *target, PR_EXIT="1", **data)
        self.check("ready", *target, ISSUE_EXIT="1", **data)

    def test_exact_draft_required_on_fresh_recovery_and_transfer(self):
        self.check("worker", *target, expected="draft=verified", CENCI_SANDBOX="1")
        self.assertNotIn("cenci babysit", (self.root / "calls").read_text())
        for phase in ("worker", "host"):
            for change in (dict(number=74), dict(isDraft=False), dict(isDraft="true"),
                           dict(state="CLOSED"), dict(isCrossRepository=True), dict(baseRefName="dev"),
                           dict(headRefName="feature/43-example"), dict(headRefOid="b" * 40)):
                self.check(phase, *target, PULLS=json.dumps([{**self.pr, **change}]))
            for response in ("[]", "{}", "bad", self.env["PULLS"] * 2, json.dumps([self.pr] * 2)):
                self.check(phase, *target, PULLS=response)
            self.check(phase, *target, PR_EXIT="1")

    def test_source_node_id_and_expected_url_are_required_on_both_paths(self):
        for phase in ("worker", "host"):
            links = [dict(number=40, id="ISSUE_parent"), self.issue]
            self.check(phase, *target, expected="draft=verified",
                       PULLS=json.dumps([{**self.pr, "closingIssuesReferences": links}]))
            for links in ([], None, [dict(number=42, id="ISSUE_node_other_repo_42")],
                          [dict(number=43, id=self.issue["id"])], [dict(number=42)]):
                self.check(phase, *target, PULLS=json.dumps([{**self.pr, "closingIssuesReferences": links}]))
            self.check(phase, *target, PULLS=json.dumps([{**self.pr, "url": target[6] + "1"}]))
            self.check(phase, *target[:-1], "https://another.host/owner/repo/pull/73")
            for source in (dict(number=42, id=""), dict(number=43, id=self.issue["id"]), {}):
                self.check(phase, *target, ISSUE=json.dumps(source))
            self.check(phase, *target, ISSUE_EXIT="1")
            blank = dict(number=42, id=" ")
            self.check(phase, *target, ISSUE=json.dumps(blank),
                       PULLS=json.dumps([{**self.pr, "closingIssuesReferences": [blank]}]))

    def test_only_host_can_certify_stopped_or_explicitly_absent(self):
        self.check("host", *target, expected="draft=verified")
        self.check("host", *target, expected="draft=verified", STATUS=json.dumps({**self.stopped, "status": "absent"}))
        self.check("host", *target, CENCI_SANDBOX="1")
        self.check("host", *target, REPO="other/repo")
        self.check("host", *target, RESULT="1")
        self.check("host", *target, ERROR_ONLY="1")
        for state in ("requested", "pending", "confirmed", "unreadable", "stale", "refused"):
            self.check("host", *target, STATUS=json.dumps({**self.stopped, "status": state}))
        for change in (dict(repo="o/r"), dict(pr=74), dict(pr="73"), dict(supervisorLive=True), dict(supervisorLive=None),
                       dict(status="needs-input"), dict(status="arming"), dict(supervision=None)):
            self.check("host", *target, STATUS=json.dumps({**self.stopped, **change}))
        for message in ("", "{}", "bad", self.env["STATUS"] * 2):
            self.check("host", *target, STATUS=message)

    def test_idle_proof_never_falls_back_to_legacy_status(self):
        self.check("host", *target, RESULT="1", ERROR_ONLY="1",
                   STATUS="cenci babysit status: no supervisor found for PR #73")
        self.check("host", *target, RESULT="2", ERROR_ONLY="1",
                   STATUS="flag provided but not defined: -require-idle")
        self.check("host", *target, STATUS=json.dumps({**self.stopped,
                   "supervision": {"state": "stopped"}, "ciFixAttempts": 0}))
        calls = (self.root / "calls").read_text().splitlines()
        self.assertEqual([line for line in calls if "/cenci " in line],
                         [f"{self.root}/cenci babysit status 73 --require-idle --json"] * 3)
        self.assertFalse(any("pr list" in line for line in calls))


def section(path, start, end=None):
    text = re.sub(r"^```.*?^```[ \t]*$", "", (skills / path).read_text(), flags=re.M | re.S)
    text = text.split("\n" + start + "\n", 1)[1]
    return " ".join((text.split("\n" + end + "\n", 1)[0] if end else text).split())


class Procedures(unittest.TestCase):
    def test_launch_examples_keep_sizing_after_publication_controls(self):
        codex = (skills / "orchestrate/codex.md").read_text()
        sizing = "Apply orchestrate L stories. Coordinator answers sizing for owner/repo#42."
        for stage in ("refine", "implement"):
            self.assertIn(f"`/plan $cenci:{stage} 42 {sizing}`", codex)
        worker = section("implement/codex.md", "## Interactive planning and apply")
        self.assertLess(worker.index("Remove `--draft-handoff` from the live ticket context"),
                        worker.index("If the live ticket context starts with"))
        self.assertIn("both choices in the same `## Choices` section", worker)
        handoff = section("orchestrate/references/coordinate.md", "## Hand off a draft", "## Learn while using cenci")
        for command in ("/cenci:implement 42 --orchestrated=new",
                        "/cenci:implement 42 --orchestrated=<sha256>",
                        "/plan $cenci:implement 42"):
            self.assertIn(f"`{command} --draft-handoff {sizing}`", handoff)

    def test_implement_plan_uses_choices_without_other_workflows_wrapper(self):
        runtime = section("codex-runtime/SKILL.md", "### Persist step", "### Apply")
        self.assertIn("Implement is the exception", runtime)
        self.assertIn("appending a `## Choices` heading", runtime)
        self.assertIn("writes only the plan artifact and the checkpoint", runtime)
        codex = section("implement/codex.md", "## Interactive planning and apply").split(
            "Apply the plugin's `docs/model-escalation.md`")[0]
        self.assertIn("Publication limit: draft handoff", codex)
        self.assertIn("`## Choices`", codex)
        self.assertNotIn("`## Approved Plan`", codex)
        self.assertIn("before replacing", codex)
        self.assertIn("draft-handoff.sh check <id> normal", codex)

    def test_both_clients_select_the_limit_before_publication_and_suppress_arm(self):
        claude = "implement/phases/phase-9-pr.md"
        self.assertIn("--draft-handoff", section("implement/SKILL.md", "## Context", "## Context Gathering (Delegated)"))
        claim = section("implement/SKILL.md", "## Ticket Ownership", "## Trivial-Ticket Triage")
        self.assertLess(claim.index("reserve <id>"), claim.index("--transition working"))
        self.assertLess(claim.index("check <id> normal"), claim.index("--transition working"))
        resume = section("implement/phases/phase-1-plan.md", "## Persist the Plan")
        self.assertIn("repeat `--draft-handoff`", resume)
        self.assertIn("Draft safeguards", section(claude, "## Push", "## Screenshots (UI Work)"))
        pr = section(claude, "## PR", "## Cleanup")
        arm = section(claude, "## Babysit", "## Labels")
        codex = section("implement/codex.md", "## Interactive planning and apply")
        self.assertIn("before pushing or creating", pr)
        self.assertIn("skip push and create", pr)
        self.assertIn("before any write", pr)
        self.assertLess(codex.index("draft-handoff.sh worker"), codex.index("Before rewriting commits"))
        self.assertIn("immutable issue node ID", pr)
        self.assertIn("<head-sha> <ticketId> <pr-url>", pr)
        self.assertLess(pr.index("**Pending-row hold"), pr.index("gh pr create --draft"))
        self.assertIn("no automatic or suggested manual arm", section(
            "implement/SKILL.md", "#### Resume Routing", "## Context Gathering (Delegated)"))
        self.assertIn("no automatic or suggested manual arm", codex)
        self.assertIn("directly to `## Labels`", arm)
        self.assertIn("replace the babysit attempt", section("codex-runtime/SKILL.md", "### Apply", "### Re-plan"))
        for phrase in ("--draft-handoff", "digest-verified", "draft-handoff.sh reserve"):
            self.assertIn(phrase, codex)
        for route in (pr, codex):
            self.assertIn("gh pr create --draft", route)
            self.assertIn("draft-handoff.sh worker", route)
            self.assertIn("every recovery", route)
        for route, launch in ((arm, "Resolve the interval"), (codex, "hand the open PR to the persistent supervisor")):
            self.assertLess(route.index("**never arm**"), route.index(launch))
            self.assertLess(route.index("draft-handoff.sh check <id> <mode>"), route.index("**never arm**"))
            self.assertIn("`isDraft` explicitly false", route)

    def test_transfer_requires_worker_exit_and_current_host_evidence(self):
        handoff = section("orchestrate/references/coordinate.md", "## Hand off a draft", "## Learn while using cenci")
        for phrase in ("--draft-handoff", "draft-handoff.sh host", "dispatched repair", "same head",
                       "<head-sha> <ticketId> <pr-url>", "cenci babysit status <pr> --require-idle --json",
                       "Never stop", "Keep a draft-only request in draft"):
            self.assertIn(phrase, handoff)
        self.assertLess(handoff.index("dispatched repair"), handoff.index("draft-handoff.sh host"))


unittest.main()
PY
