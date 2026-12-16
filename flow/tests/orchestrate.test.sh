#!/usr/bin/env bash
# Exercise the installed skill's launcher at the cenci CLI boundary. No real
# credentials, model requests, container runtime or GitHub writes are needed.
set -euo pipefail
directory="$(dirname "${BASH_SOURCE[0]}")" || exit 2
here="$(cd "$directory" && pwd -P)" || exit 2
python3 - "$here/../skills/orchestrate" <<'PY'
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

skill = Path(sys.argv.pop()).resolve()
launcher = skill / "scripts/open.sh"


class Sandbox(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="cenci-orchestrate-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.env = {"PATH": f"{self.root}:/usr/bin:/bin", "HOME": str(self.root),
                    "OPENAI_API_KEY": "fixture-value-never-in-argv",
                    "CONTEXT7_API_KEY": "unrelated-fixture-value"}
        # Homebrew and other installations can keep jq outside /usr/bin.
        (self.root / "jq").symlink_to(shutil.which("jq"))
        subprocess.run(["git", "init", "-q"], cwd=self.root, env=self.env, check=True)
        fake = self.root / "cenci"
        fake.write_text("""#!/bin/bash
set -eu
printf '%s|%s%s\\n' "$*" "${OPENAI_API_KEY:+key-present}" "${CONTEXT7_API_KEY:+unexpected}" >> "$HOME/calls"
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
            "credentialSources": [{"type": "azure", "staged": False, "probe": "missing"}],
        }

    def launch(self, *args, success=True, cwd=None, **extra):
        calls = self.root / "calls"
        calls.write_text("")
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

    def test_standard_fable_and_astra_exclude_ambient_key(self):
        for client, shortcut in (("claude", "cf"), ("codex", "xa")):
            self.audit["agent"] = client
            self.assertEqual(self.launch(client, "standard"),
                             [f"audit --agent {client} --json|", f"open {shortcut}|"])

    def test_key_only_through_the_audited_environment(self):
        self.launch("codex", "openai", success=False)
        self.audit["forwardedEnv"].append({"name": "OPENAI_API_KEY", "secret": True})
        self.assertEqual(self.launch("codex", "openai"),
                         ["audit --agent codex --json|key-present", "open xa|key-present"])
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

    def test_azure_needs_both_scope_and_actual_staging(self):
        config = self.root / ".cenci/config.json"
        config.parent.mkdir()
        config.write_text('{"sandbox":{"azure":true}}')
        self.launch("codex", "azure", success=False)
        self.audit["credentialSources"][0].update(probe="present", staged=True)
        self.audit["mounts"].append({"kind": "azure-creds", "readOnly": True})
        self.launch("codex", "standard", success=False)
        self.assertEqual(self.launch("codex", "azure")[-1], "open xa|")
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
        self.assertEqual(self.launch("codex", "both")[-1], "open xa|key-present")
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
        result = subprocess.run(["bash", launcher, "codex", "standard"], cwd=self.root,
                                env={**self.env, "AUDIT": json.dumps(self.audit), "OPEN_EXIT": "17"})
        self.assertEqual(result.returncode, 17)
        self.assertEqual((self.root / "calls").read_text().splitlines(),
                         ["audit --agent codex --json|", "open xa|"])


if __name__ == "__main__":
    unittest.main()
PY
