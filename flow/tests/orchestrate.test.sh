#!/usr/bin/env bash
# Check the shared instructions and exercise the launcher at the cenci CLI
# boundary. No credentials, models, container runtime or GitHub writes needed.
set -euo pipefail
directory="$(dirname "${BASH_SOURCE[0]}")" || exit 2
here="$(cd "$directory" && pwd -P)" || exit 2
python3 - "$here/../skills/orchestrate" <<'PY'
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

skill = Path(sys.argv.pop()).resolve()
launcher = skill / "scripts/open.sh"


class DelegatedSizing(unittest.TestCase):
    """Read the actual decision table shared by the two clients. No live model."""

    def setUp(self):
        self.guide = (skill / "references/coordinate.md").read_text()

    def test_both_clients_pass_the_rule_to_refine_and_implement(self):
        for client in ("SKILL.md", "codex.md"):
            with self.subTest(client=client):
                instructions = " ".join((skill / client).read_text().split())
                self.assertIn("references/coordinate.md", instructions)
                self.assertIn("Give the worker the **L stories** rule with every refinement and planning request",
                              instructions)

    def section(self, guide, title="L stories"):
        prose = re.sub(r"^```.*?^```[ \t]*$", "", guide, flags=re.M | re.S)
        sections = re.split(r"^## ", prose, flags=re.M)
        matches = [s for s in sections[1:] if s.startswith(title + "\n")]
        self.assertEqual(len(matches), 1, f"expected one {title} section")
        return matches[0]

    def test_check_both_stages_even_without_a_prompt(self):
        steps = " ".join(self.section(self.guide, "Advance and verify").split())
        refine, plan = steps.split("2. **Plan and implement.**")
        self.assertIn("size against the request", refine)
        self.assertIn("Apply **L stories**", refine)
        self.assertIn("Recheck **L stories**", plan.split("3. **Check the PR.**")[0])
        self.assertIn("before implementation even if no question appears",
                      " ".join(self.section(self.guide).split()))

    def test_story_size_and_relationship_determine_the_action(self):
        policy = self.section(self.guide)
        rows = [tuple(cell.strip() for cell in line.strip("|").split("|"))
                for line in policy.splitlines() if line.startswith("|")]
        self.assertTrue(rows, "missing sizing table")
        self.assertEqual(rows[0], ("Supported estimate", "Split child", "Standalone story"))
        self.assertCountEqual(rows[2:], [
            ("Mechanical L", "Keep one PR", "Keep one PR"),
            ("Non-mechanical L", "Re-partition the parent", "Split this story"),
            ("Beyond L", "Re-partition the parent", "Split this story"),
        ])

    def test_sizing_decisions_respect_native_stops(self):
        policy = " ".join(self.section(self.guide).split())
        for rule in ("on the user's behalf", "one repeatable change", "Sizing Evidence",
                     "unresolved evidence stops", "cannot ship as stacked M PRs",
                     "Choose the offered `Proceed` yourself", "without waiting",
                     "verified human acceptance", "Never select the human-only acceptance option",
                     "full founder review", "no automerge"):
            with self.subTest(rule=rule):
                self.assertIn(rule, policy)

    def test_recovery_follows_through_on_the_verified_target(self):
        policy = " ".join(self.section(self.guide).split())
        for rule in ("revise the current partition before creation", "verify the parent-child link",
                     "Never choose `Split this child anyway`", "`Decline` makes no changes",
                     "choose `Refine now`", "`Refine parent now`", "run `refine` on the verified target",
                     "Reconcile existing siblings, dependencies and coverage",
                     "unattended sizing stop", "Verify the saved partition",
                     "Never answer an `Input Needed` issue for them"):
            with self.subTest(rule=rule):
                self.assertIn(rule, policy)
        self.assertNotIn("require the user's own choice", policy)
        self.assertNotIn("Recommend the offered", policy)

    def test_operator_and_both_workers_agree_on_who_can_answer(self):
        sizing = " ".join(self.section(self.guide).split())
        self.assertIn("**Delegated sizing choices**", sizing)
        binding = "`Coordinator answers sizing for <owner>/<repo>#<source>.`"
        self.assertIn(binding, sizing)
        rules = (skill.parents[1] / "docs/ticket-sizing.md").read_text()
        [choices] = re.findall(r"^### Delegated sizing choices\n(.*?)(?=^#{2,3} )", rules, re.M | re.S)
        for rule in (binding, "live", "interactive", "same session", "verified parent",
                     "Refine now", "Refine parent now", "never from", "resplitAuthorized",
                     "M-to-L", "configured confirmation", "unattended"):
            self.assertIn(rule, " ".join(choices.split()))
        for path, start, end in (
                ("implement/phases/phase-1-plan.md", "#### Same-session sizing recovery", "#### Feedback to the parent"),
                ("implement/codex.md", "**Same-session sizing recovery.**", "**Release the stopped implementation issue.**"),
                ("refine/SKILL.md", "**Sizing recovery entry.**", "**Receiving a child-specific recovery.**"),
                ("refine/codex.md", "**Sizing recovery entry.**", "**Receiving a child-specific recovery.**")):
            with self.subTest(path=path):
                text = (skill.parent / path).read_text()
                section = " ".join(text[text.index(start):text.index(end, text.index(start))].split())
                self.assertIn("**Delegated sizing choices**", section)
                self.assertIn("coordinator", section)

    def test_delivery_continues_only_for_the_verified_split(self):
        steps = " ".join(self.section(self.guide, "Advance and verify").split())
        refine, _ = steps.split("2. **Plan and implement.**")
        for rule in ("refinement only", "coverage map", "dependency order",
                     "one PR per child", "unrelated siblings", "recheck ownership",
                     "already split", "resume each child", "existing PR"):
            self.assertIn(rule, refine)

    def test_in_session_choice_precedes_any_repeat_question(self):
        claude = (skill.parent / "refine/SKILL.md").read_text()
        preflight = self.section(claude, "Pre-flight Checks")
        self.assertLess(preflight.index("**Delegated sizing choices**"),
                        preflight.index('Has "Refined" label/tag'))
        for path in ("refine/SKILL.md", "refine/codex.md"):
            with self.subTest(path=path):
                text = " ".join((skill.parent / path).read_text().split())
                entry = text[text.index("**Sizing recovery entry.**"):text.index("**Orchestrated refinement.**")]
                self.assertIn("fresh parent", entry)
                self.assertIn("Refine parent now", entry)
                self.assertIn("only the redundant re-refine confirmation", entry)
                self.assertIn("configured final confirmation", entry)

    def test_example_or_unrelated_section_cannot_supply_a_missing_rule(self):
        example = "```md\n## L stories\nKeep one PR\n```"
        self.assertNotIn("Keep one PR", self.section(
            example + "\n## L stories\nStop\n## Other\nKeep one PR\n"))


class Sandbox(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="cenci-orchestrate-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.env = {"PATH": f"{self.root}:/usr/bin:/bin", "HOME": str(self.root),
                    "HC_TERMINAL_ID": "t7", "HC_TERMINAL_SOCKET": str(self.root / "core.sock"),
                    "OPENAI_API_KEY": "fixture-value-never-in-argv",
                    "CONTEXT7_API_KEY": "unrelated-fixture-value"}
        # Homebrew and other installations can keep jq outside /usr/bin.
        (self.root / "jq").symlink_to(shutil.which("jq"))
        subprocess.run(["git", "init", "-q"], cwd=self.root, env=self.env, check=True)
        # Isolate the access matrix here. orchestrate-herdr.test.sh exercises
        # real registration with the Core terminal and both sandbox clients.
        registry = self.root / "node"
        registry.write_text("""#!/bin/sh
set -eu
[ "$2" = register ] && [ "$3" = 42 ] && [ "$4" = refine ] &&
  [ "$6" = herdr ] && [ "$HC_SOCKET" = "$HC_TERMINAL_SOCKET" ] || exit 1
printf '%032d' 1
""")
        registry.chmod(0o700)
        fake = self.root / "cenci"
        fake.write_text("""#!/bin/bash
set -eu
printf '%s|%s%s\\n' "$*" "${OPENAI_API_KEY:+key-present}" "${CONTEXT7_API_KEY:+unexpected}" >> "$HOME/calls"
printf '%s %s %s\\n' "$1" "${CENCI_RUN_REPO-unset}" "${GH_REPO-unset}" >> "$HOME/pins"
case $1 in
    audit) printf '%s\\n' "$AUDIT"; exit "${AUDIT_EXIT:-0}" ;;
    open) exit "${OPEN_EXIT:-0}" ;;
    *) exit 99 ;;
esac
""")
        fake.chmod(0o700)
        self.audit = {
            "basis": "planned", "agent": "codex", "scope": "repo", "repoRoot": str(self.root),
            "workspace": {"hostPath": str(self.root), "containerPath": "/workspace", "readOnly": False},
            "image": {"type": "repo"}, "boundaryWeakenings": [],
            "mounts": [{"kind": "workspace", "source": str(self.root),
                        "destination": "/workspace", "readOnly": False}],
            "env": [{"name": "WORKSPACE_SCOPE", "secret": False}],
            "forwardedEnv": [{"name": "CENCI_ATTENDED", "secret": False}],
            "azureCredentials": {"staged": False, "reason": "not-requested"},
            "credentialSources": [{"type": "azure", "staged": False, "probe": "missing"}],
        }

    def launch(self, *args, success=True, cwd=None, routed=True, **extra):
        calls = self.root / "calls"
        calls.write_text("")
        if routed:
            args += ("42", "refine")
        result = subprocess.run(["bash", launcher, *args], cwd=cwd or self.root,
                                env={**self.env, "AUDIT": json.dumps(self.audit), **extra},
                                text=True, capture_output=True)
        record = calls.read_text()
        for value in (self.env["OPENAI_API_KEY"], self.env["CONTEXT7_API_KEY"], "private-host-path"):
            self.assertNotIn(value, record + result.stdout + result.stderr)
        if success:
            self.assertEqual(result.returncode, 0, result.stderr)
        else:
            self.assertIn(result.returncode, (1, 2), result.stderr)
            self.assertIn("orchestrate:", result.stderr)
            self.assertNotIn("open ", record)
        return record.splitlines()

    def test_standard_fable_and_default_codex_exclude_ambient_key(self):
        for client, shortcut in (("claude", "cf"), ("codex", "--agent codex")):
            self.audit["agent"] = client
            self.assertEqual(self.launch(client, "standard"),
                             [f"audit --agent {client} --json|", f"open {shortcut}|"])

    def test_audit_and_open_see_no_inherited_repository_pin(self):
        cases = (
            ("matching pin", dict(CENCI_RUN_REPO="acme/widgets", GH_REPO="acme/widgets"), "unset unset"),
            ("other repository", dict(CENCI_RUN_REPO="acme/widgets", GH_REPO="team/other"), "unset team/other"),
            ("only GH_REPO", dict(GH_REPO="acme/widgets"), "unset acme/widgets"),
            ("empty pin", dict(CENCI_RUN_REPO="", GH_REPO="acme/widgets"), "unset acme/widgets"),
            ("neither set", dict(), "unset unset"),
        )
        pins = self.root / "pins"
        for name, extra, seen in cases:
            with self.subTest(name):
                pins.unlink(missing_ok=True)
                self.launch("codex", "standard", **extra)
                self.assertEqual(pins.read_text().splitlines(), [f"audit {seen}", f"open {seen}"])

    def test_key_only_through_the_audited_environment(self):
        self.launch("codex", "openai", success=False)
        self.audit["forwardedEnv"].append({"name": "OPENAI_API_KEY", "secret": True})
        self.assertEqual(self.launch("codex", "openai"),
                         ["audit --agent codex --json|key-present", "open --agent codex|key-present"])
        self.launch("codex", "openai", OPENAI_API_KEY="", success=False)
        self.audit["forwardedEnv"][-1]["secret"] = False
        self.launch("codex", "openai", success=False)

    def test_claude_key_needs_existing_explicit_forward(self):
        self.audit["agent"] = "claude"
        self.launch("claude", "openai", success=False)
        self.audit["forwardedEnv"].append({"name": "OPENAI_API_KEY", "secret": True})
        self.launch("claude", "openai", success=False)
        self.audit["boundaryWeakenings"] = [{"option": "sandboxEnv.forward", "active": True}]
        self.assertEqual(self.launch("claude", "openai")[-1], "open cf|key-present")
        self.audit["forwardedEnv"].append({"name": "UNEXPECTED", "secret": True})
        self.launch("claude", "openai", success=False)

    def test_azure_decision_must_match_access_even_when_the_mounts_already_match(self):
        # A missing or stale image can be rebuilt during open. A running
        # container's mounts can also differ from the next launch decision.
        config = self.root / ".cenci/config.json"
        config.parent.mkdir()
        config.write_text('{"sandbox":{"azure":true}}')
        workspace = self.audit["mounts"][0]
        for basis in ("planned", "running"):
            self.audit["basis"] = basis
            for access in ("standard", "openai", "azure", "both"):
                azure = access in ("azure", "both")
                key = access in ("openai", "both")
                suffix = "key-present" if key else ""
                self.audit["forwardedEnv"] = [{"name": "OPENAI_API_KEY", "secret": True}] if key else []
                self.audit["credentialSources"][0].update(probe="present", staged=azure)
                self.audit["mounts"] = [workspace]
                if azure:
                    self.audit["mounts"].append({"kind": "azure-creds", "readOnly": True})
                allowed_reasons = ("staged",) if azure else ("denied", "no-grant")
                for reason in allowed_reasons:
                    with self.subTest(basis=basis, access=access, reason=reason):
                        self.audit["azureCredentials"] = {"staged": azure, "reason": reason}
                        self.assertEqual(self.launch("codex", access)[-1], f"open --agent codex|{suffix}")

                matching_reason = allowed_reasons[0]
                opposite_reason = "denied" if azure else "staged"
                for decision in (
                    {"staged": False, "reason": "capability-stale"},
                    {"staged": False, "reason": "capability-unverifiable"},
                    {"staged": False, "reason": "capability-unsupported"},
                    {"staged": not azure, "reason": opposite_reason},
                    {"staged": not azure, "reason": matching_reason},
                    {"staged": azure, "reason": opposite_reason},
                    {"staged": azure, "reason": "private-host-path"},
                    {"staged": azure}, {"reason": matching_reason}, None,
                ):
                    with self.subTest(basis=basis, access=access, decision=decision):
                        if decision is None:
                            self.audit.pop("azureCredentials")
                        else:
                            self.audit["azureCredentials"] = decision
                        self.assertEqual(self.launch("codex", access, success=False),
                                         [f"audit --agent codex --json|{suffix}"])

    def test_policy_block_cannot_override_a_running_mount_or_staged_source(self):
        self.audit["basis"] = "running"
        self.audit["mounts"].append({"kind": "azure-creds", "readOnly": True})
        self.launch("codex", "standard", success=False)
        self.audit["mounts"].pop()
        self.audit["credentialSources"][0]["staged"] = True
        self.launch("codex", "standard", success=False)

    def test_azure_needs_both_scope_and_actual_staging(self):
        config = self.root / ".cenci/config.json"
        config.parent.mkdir()
        config.write_text('{"sandbox":{"azure":true}}')
        self.launch("codex", "azure", success=False)
        self.audit["azureCredentials"] = {"staged": True, "reason": "staged"}
        self.audit["credentialSources"][0].update(probe="present", staged=True)
        self.audit["mounts"].append({"kind": "azure-creds", "readOnly": True})
        self.launch("codex", "standard", success=False)
        self.assertEqual(self.launch("codex", "azure")[-1], "open --agent codex|")
        self.audit["basis"] = "running"
        self.audit["image"]["type"] = "monolith"
        self.launch("codex", "azure", success=False)
        self.audit["image"]["type"] = "repo"
        self.audit["credentialSources"][0]["probe"] = "error"
        self.launch("codex", "azure", success=False)
        self.audit["credentialSources"][0]["probe"] = "present"
        for stale in ('{"sandbox":{"azure":false}}', '{"sandbox":{"azure":"true"}}', '{}', 'bad'):
            config.write_text(stale)
            self.launch("codex", "azure", success=False)
        config.write_text('{"sandbox":{"azure":true}}')
        self.audit["forwardedEnv"].append({"name": "OPENAI_API_KEY", "secret": True})
        self.launch("codex", "openai", success=False)
        self.assertEqual(self.launch("codex", "both")[-1], "open --agent codex|key-present")
        self.audit["mounts"][-1]["readOnly"] = False
        self.launch("codex", "both", success=False)
        self.audit["mounts"].pop()
        self.launch("codex", "both", success=False)

    def test_azure_does_not_follow_a_linked_opt_in(self):
        config = self.root / ".cenci/config.json"
        config.parent.mkdir()
        target = self.root / "elsewhere"
        target.write_text('{"sandbox":{"azure":true}}')
        config.symlink_to(target)
        self.audit["azureCredentials"] = {"staged": True, "reason": "staged"}
        self.audit["credentialSources"][0].update(probe="present", staged=True)
        self.audit["mounts"].append({"kind": "azure-creds", "readOnly": True})
        self.assertFalse(self.launch("codex", "azure", success=False))

    def test_running_container_needs_the_actual_workspace_and_no_unknown_mounts(self):
        self.audit["basis"] = "running"
        mount = self.audit["mounts"][0]
        self.launch("codex", "standard")
        for mounts in ([], [mount, mount], [mount, {"kind": "unknown"}],
                       [{**mount, "source": "/other"}], [{**mount, "destination": "/other"}],
                       [{**mount, "readOnly": True}]):
            with self.subTest(mounts=mounts):
                self.audit["mounts"] = mounts
                self.launch("codex", "standard", success=False)

    def test_refuse_unverified_or_broader_launch(self):
        for change in ({"agent": "claude"}, {"scope": "named"}, {"repoRoot": "/elsewhere"},
                       {"workspace": {"hostPath": "/elsewhere"}}, {"basis": "unknown"},
                       {"inspectWarning": "private-host-path"}, {"credentialSources": []},
                       {"boundaryWeakenings": [{"option": "--host-network", "active": True}]},
                       {"env": [{"name": "OPENAI_API_KEY", "secret": True}]},
                       {"forwardedEnv": [{"name": "CONTEXT7_API_KEY", "secret": True}]},
                       {"forwardedEnv": [{"name": "UNEXPECTED", "secret": True}]}):
            with self.subTest(change=change):
                original = self.audit
                self.audit = {**original, **change}
                self.launch("codex", "standard", success=False)
                self.audit = original
        for raw in ("", "private-host-path", "null", "{}\n" + json.dumps(self.audit)):
            self.launch("codex", "standard", success=False, AUDIT=raw)
        self.launch("codex", "standard", success=False, AUDIT_EXIT="1")

    def test_no_nested_or_arbitrary_launch(self):
        self.assertFalse(self.launch("codex", "standard", CENCI_SANDBOX="1", success=False))
        for args in (("unknown", "standard"), ("codex", "--shell"), ("claude", "standard", "extra")):
            self.assertFalse(self.launch(*args, success=False))

    def test_refuse_unbound_and_non_herdr_launch_before_open(self):
        for client in ("claude", "codex"):
            self.audit["agent"] = client
            self.assertFalse(self.launch(client, "standard", routed=False, success=False))
            self.assertFalse(self.launch(client, "standard", HC_TERMINAL_ID="", success=False))
            self.assertFalse(self.launch(client, "standard", HC_TERMINAL_SOCKET="relative", success=False))

    def test_require_the_main_checkout_even_when_audit_would_match(self):
        def git(*args):
            subprocess.run(["git", *args], cwd=self.root, env=self.env, check=True, capture_output=True)

        git("-c", "user.name=Test", "-c", "user.email=test@example.com",
            "commit", "--allow-empty", "-m", "fixture")
        linked = self.root / ".worktrees/feature"
        git("worktree", "add", "-b", "feature", str(linked))
        for directory in (linked, linked.parent):
            self.audit["repoRoot"] = self.audit["workspace"]["hostPath"] = str(directory)
            self.assertFalse(self.launch("codex", "standard", success=False, cwd=directory))

    def test_launch_error_returns_to_the_operator_without_a_second_attempt(self):
        result = subprocess.run(["bash", launcher, "codex", "standard", "42", "refine"], cwd=self.root,
                                env={**self.env, "AUDIT": json.dumps(self.audit), "OPEN_EXIT": "17"})
        self.assertEqual(result.returncode, 17)
        self.assertEqual((self.root / "calls").read_text().splitlines(),
                         ["audit --agent codex --json|", "open --agent codex|"])


if __name__ == "__main__":
    unittest.main()
PY
