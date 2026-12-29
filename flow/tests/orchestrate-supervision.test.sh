#!/usr/bin/env bash
# Check both adapters and the shared worker/arm handoffs without opening
# a real terminal, contacting a daemon or arming a PR.
set -euo pipefail
directory="$(dirname "${BASH_SOURCE[0]}")" || exit 2
here="$(cd "$directory" && pwd -P)" || exit 2
python3 - "$here/../skills/orchestrate" <<'PY'
from pathlib import Path
import re
import shlex
import sys
import unittest

skill = Path(sys.argv.pop()).resolve()
guide = (skill / "references/coordinate.md").read_text()


def between(source, start, end):
    """Treat only unfenced prose at this step as workflow instructions."""
    prose, fence = [], ""
    for line in source.splitlines():
        if fence:
            if re.fullmatch(r" {0,3}" + fence[0] + "{" + str(len(fence)) + r",}\s*", line):
                fence = ""
        else:
            match = re.match(r" {0,3}(`{3,}|~{3,})", line)
            if match:
                fence = match[1]
            else:
                prose.append(line)
    text = " ".join(" ".join(prose).split())
    if fence or text.count(start) != 1 or text.count(end) != 1 or text.index(start) >= text.index(end):
        raise ValueError(f"ambiguous instructions between {start} and {end}")
    return text.split(start)[1].split(end)[0]


class Delegation(unittest.TestCase):
    """Exercise the decision tables and actual handoffs used by both clients."""

    def test_clients_resolve_the_mandate_before_opening_a_worker(self):
        for client in ("SKILL.md", "codex.md"):
            with self.subTest(client=client):
                entry = between((skill / client).read_text(), "references/coordinate.md", "For **Open a worker**")
                self.assertIn("**Delegated decisions**", entry)
                self.assertIn("**Keep the run moving**", entry)
        scope = between(guide, "## Delegated decisions", "## Find the next action")
        for rule in ("act on my behalf", "through merge", "direct squash merge",
                     "without asking again", "reviewed PR", "only when requested",
                     "status", "draft", "stop before merge", "take precedence"):
            with self.subTest(rule=rule):
                self.assertIn(rule, scope)

    def test_default_decisions_are_distinct_from_human_authority(self):
        scope = between(guide, "## Delegated decisions", "## Find the next action")
        decisions = dict(re.findall(r"\| ([^|]+?) \| ([^|]+?) \|", scope))
        for case, action in (("Routine choice", "Decide"),
                             ("Routine refinement or plan", "Review"),
                             ("Eligible sizing or split", "Choose"),
                             ("Human-only gate", "Recommend"),
                             ("Unresolved material tradeoff", "Ask")):
            self.assertTrue(decisions[case].startswith(action))
        for client in ("SKILL.md", "codex.md"):
            entry = between((skill / client).read_text(), "references/coordinate.md", "For **Open a worker**")
            self.assertIn("Decide", entry)
            self.assertIn("Codex for refinement", entry)
            self.assertIn("Claude for all other", entry)

    def test_test_parameters_and_existing_decisions_are_not_new_product_choices(self):
        scope = between(guide, "## Delegated decisions", "## Find the next action")
        for rule in ("isolated test parameters", "production defaults", "original decision",
                     "Never clear an `Input Needed` hold", "recommendation and consequence"):
            self.assertIn(rule, scope)

    def test_handoffs_do_not_turn_into_idle_waits(self):
        loop = between(guide, "## Keep the run moving", "## Open a worker")
        for rule in ("before every wait", "Answer the live question", "next observation",
                     "Herdr", "immediately", "independent", "no progress",
                     "reconcile", "never wait silently"):
            with self.subTest(rule=rule):
                self.assertIn(rule, loop)
        advance = between(guide, "## Advance and verify", "1. **Refine.**")
        self.assertIn("**Keep the run moving**", advance)

    def test_foreground_wait_uses_core_attention_and_delegated_review(self):
        loop = between(guide, "## Keep the run moving", "## Open a worker")
        for rule in ("attention --wait", "working", "never read", "blocked", "done",
                     "delegate-refine", "needs-input", "reconcile"):
            self.assertIn(rule, loop.lower())
        for old in ("read the active workers", "check interactive prompts", "including other batches and live prompts",
                    "At most 60 seconds between observations"):
            self.assertNotIn(old.lower(), loop.lower())
        for client in ("SKILL.md", "codex.md"):
            entry = " ".join((skill / client).read_text().split())
            self.assertIn("routine refinement and plan approvals", entry)
            self.assertIn("attention --wait", entry)
            self.assertIn("working", entry)
        policy = between(guide, "## Delegated decisions", "## Find the next action")
        for rule in ("ordinary issue", "publication", "lean", "--require-authorized", "human-only"):
            self.assertIn(rule, policy.lower())

    def test_early_tick_and_input_interrupt_a_long_supervisor_delay(self):
        wait = between(guide, "## Keep the run moving", "## Open a worker")
        self.assertRegex(wait, r"local supervisor status at least once a minute")
        for rule in ("`nextCheckAt`", "`needs-input`", "`lastTickAt`",
                     "immediately", "without a second GitHub poller"):
            with self.subTest(rule=rule):
                self.assertIn(rule, wait)
        supervisor = between(guide, "4. **Supervise.**", "5. **Merge.**")
        self.assertIn("`lastTickAt`", supervisor)

    def test_pending_then_ready_or_blocked(self):
        checks = between(guide, "3. **Check the PR.**", "4. **Supervise.**")
        self.assertIn("gh pr checks <pr> --repo <owner>/<repo> --json bucket,name,state", checks)
        self.assertIn("nonempty all-pass", checks)
        self.assertIn("exit 8", checks)
        self.assertIn("after every head change", checks)
        merge = between(guide, "5. **Merge.**", "6. **Pull when requested.**")
        self.assertNotIn("Stop on any unmet or unknown condition, including pending checks", merge)
        for rule in ("**Delegated decisions**", "no competing writer", "required approvals",
                     "review threads", "closing set", "holds", "non-draft", "full founder",
                     "merge commit", "MERGED", "reconcile", "Never add a grant"):
            with self.subTest(rule=rule):
                self.assertIn(rule, merge)
        [command] = re.findall(r"`(gh pr merge [^`]+)`", merge)
        self.assertEqual(shlex.split(command), [
            "gh", "pr", "merge", "<pr>", "--repo", "<owner>/<repo>", "--squash",
            "--match-head-commit", "<full-sha>",
        ])
        rows = re.findall(r"\| ([^|]+?) \| ([^|]+?) \|", merge)
        self.assertEqual([state for state, _ in rows], [
            "Live state", "Human-only hold or unresolved evidence", "Queued or merging",
            "Pending checks, automated review or repair", "Failed CI, conflicts or actionable feedback",
            "Ready for a delegated direct merge", "Ready at the requested stopping point",
        ])
        for (_, action), expected in zip(rows[1:], ("escalate immediately", "follow", "recheck",
                                                   "repair", "merge now", "report")):
            self.assertIn(expected, action.lower())

    def test_idle_automation_does_not_mask_a_manual_merge_or_a_real_hold(self):
        step = between(guide, "4. **Supervise.**", "5. **Merge.**")
        for rule in ("cenci babysit list --json", "same repo and PR", "automergeDecision",
                     "automergeStage", "automergeReason", "holdReason", "nextCheckAt"):
            self.assertIn(rule, step)
        merge = between(guide, "5. **Merge.**", "6. **Pull when requested.**")
        for rule in ("missing grant alone", "revoked grant", "competing writer",
                     "pending verification", "use the delegated direct merge",
                     "head goes back through checks and review"):
            self.assertIn(rule, merge)


class Supervision(unittest.TestCase):
    def test_examples_do_not_count_as_worker_instructions(self):
        for fence in ("````", "~~~"):
            source = f"start\n{fence}md\nstart\n```\nwrong\nend\n{fence}\nnext\nstep\nend\nwrong"
            self.assertEqual(between(source, "start", "end").strip(), "next step")
            with self.assertRaises(ValueError):
                between(source + "\nstart", "start", "end")

    def test_both_clients_use_bound_herdr_launch(self):
        for client in ("SKILL.md", "codex.md"):
            launch = between((skill / client).read_text(), "For **Open a worker**", "Give the worker the **L stories**")
            self.assertIn("Herdr Core", launch)
            self.assertIn("route.mjs", launch)
            self.assertIn("**Start and verify the worker**", launch)
            self.assertIn("sandbox", launch)
            self.assertIn("on the host", launch)
            self.assertNotIn("tmux", launch)

    def test_coordinator_owns_the_first_turn_and_recovers_without_replay(self):
        start = between(guide, "## Start and verify the worker", "## Answer the live question")
        for rule in ("cenci open", "blank prompt", "unsent", "send", "unconfirmed",
                     "same handle", "before opening another", "never replay", "human-only",
                     "working", "turn-advanced", "workflow-specific", "independent"):
            self.assertIn(rule, start.lower())
        self.assertIn("**Start and verify the worker**",
                      between(guide, "## Keep the run moving", "## Open a worker"))

    def test_live_identity_and_recovery_before_input(self):
        opening = between(guide, "## Open a worker", "## L stories")
        for rule in ("before publication", "reuse", "verified", "foreground", "identity",
                     "herdr-core attach", "herdr-core send", "never fabricate", "changed"):
            self.assertIn(rule, opening)
        self.assertNotIn("tmux", opening)

    def test_pending_approvals_keep_loop_alive(self):
        loop = between(guide, "## Keep the run moving", "## Open a worker")
        for rule in ("do not end the turn", "dispatch is disabled", "poll", "independent",
                     "await-human-apply", "resume automatically"):
            self.assertIn(rule, loop)

    def test_no_new_tmux_supervisor_needed(self):
        step = between(guide, "4. **Supervise.**", "5. **Merge.**")
        self.assertIn("explicit no-supervisor response", step)
        self.assertIn("foreground", step)
        self.assertIn("Herdr", step)
        self.assertNotIn("--tmux-socket", step)

    def test_watching_and_repair_are_separate(self):
        step = between(guide, "4. **Supervise.**", "5. **Merge.**")
        for rule in ("Let a live supervisor own repair", "Respect explicit stops and retry caps",
                     "`pending`", "`unknown`", "`refused`", "live host status",
                     "`confirmed` and `duplicate`", "do not prove a repair target",
                     "`where`", "`supervisorLive` true", "`supervision.state` of `confirmed`",
                     "`supervision.generation` matching the original arm", "original target",
                     "A duplicate keeps the earlier target", "Never race an in-flight arm",
                     "`launch target missing`", "observe only", "never reset or re-arm"):
            with self.subTest(rule=rule):
                self.assertIn(rule, step)


unittest.main()
PY
