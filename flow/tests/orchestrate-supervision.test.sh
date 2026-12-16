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


class Supervision(unittest.TestCase):
    def test_examples_do_not_count_as_worker_instructions(self):
        for fence in ("````", "~~~"):
            source = f"start\n{fence}md\nstart\n```\nwrong\nend\n{fence}\nnext\nstep\nend\nwrong"
            self.assertEqual(between(source, "start", "end").strip(), "next step")
            with self.assertRaises(ValueError):
                between(source + "\nstart", "start", "end")

    def test_client_launch_examples_limit_direct_pty(self):
        for client in ("SKILL.md", "codex.md"):
            with self.subTest(client=client):
                launch = between((skill / client).read_text(), "For **Open a worker**", "Give the worker the **L stories**")
                self.assertIn("tmux for any stage that can arm `babysit`", launch)
                self.assertIn("direct PTY example is for refinement only", launch)

    def test_choose_the_terminal_before_work_can_auto_arm(self):
        opening = between(guide, "## Open a worker", "## Answer the live question")
        for rule in ("direct PTY only for a stage that cannot arm `babysit`",
                     "before sending the workflow", "ticket implementation",
                     "lean planning", "fresh apply", "recovery",
                     "dedicated window", "live, ungrouped session",
                     "trusted socket", "user can attach", "hand off before launch"):
            with self.subTest(rule=rule):
                self.assertIn(rule, opening)

    def test_sandbox_arm_requires_the_matching_launch_even_on_reuse(self):
        opening = between(guide, "## Open a worker", "## Answer the live question")
        for rule in ("reuse of an existing worker", "`TMUX_PANE`", "`CENCI_TMUX_SOCKET`", "`CENCI_LAUNCH_ID`",
                     "before publication or arm", "never fabricate", "stop the transition and hand off to the host"):
            with self.subTest(rule=rule):
                self.assertIn(rule, opening)

    def test_verified_target_is_bound_to_the_host_arm(self):
        step = between(guide, "4. **Supervise.**", "5. **Merge.**")
        self.assertIn("explicit no-supervisor response", step)
        self.assertIn("from a verified host tmux pane", step)
        commands = re.findall(r"`(cenci babysit <pr> --agent [^`]+)`", step)
        self.assertEqual(len(commands), 1)
        self.assertEqual(shlex.split(commands[0]), [
            "cenci", "babysit", "<pr>", "--agent", "<agent>", "--session", "<session>",
            "--tmux-socket", "<socket>", "--json",
        ])

    def test_watching_and_repair_are_separate(self):
        step = between(guide, "4. **Supervise.**", "5. **Merge.**")
        for rule in ("Let a live supervisor own repair", "Respect explicit stops and retry caps",
                     "`pending`", "`unknown`", "`refused`", "live host status",
                     "`confirmed` and `duplicate`", "do not prove a repair target",
                     "`where`", "`supervisorLive` true", "`supervision.state` of `confirmed`",
                     "`supervision.generation` matching the original arm", "session and socket",
                     "A duplicate keeps the earlier target", "Never race an in-flight arm",
                     "`launch target missing`", "observe only", "never reset or re-arm"):
            with self.subTest(rule=rule):
                self.assertIn(rule, step)


unittest.main()
PY
