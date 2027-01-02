#!/usr/bin/env bash
# Execute policy resolution against real configs; pin both clients' mutation
# boundary and the safety checks needed when final review is disabled.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || exit 1
python3 - "${SCRIPT_DIR}/../skills/refine" <<'PY'
import json
import pathlib
import subprocess
import sys
import tempfile

root = pathlib.Path(sys.argv[1])
resolver = root / "scripts/resolve-policy.sh"
assert resolver.is_file(), "refine must ship an executable policy resolver"

def resolve(config):
    with tempfile.TemporaryDirectory(prefix="refine-policy-") as directory:
        path = pathlib.Path(directory) / "config.json"
        path.write_text(json.dumps(config))
        result = subprocess.run(["bash", str(resolver), str(path)],
                                capture_output=True, text=True)
    assert result.returncode == 0, result.stderr
    return json.loads(result.stdout), result.stderr

defaults = {"confirmBeforeApply": False, "automerge": "off", "automergeMaxSize": "S"}
for config in ({}, {"refinement": {}}, {"refinement": {"autonomy": "lean"},
              "planning": {"autonomy": "lean", "attended": False},
              "dispatch": {"planRefined": True}, "automerge": {"enabled": True}}):
    policy, notice = resolve(config)
    assert policy == defaults and not notice, (config, policy, notice)
for invalid in (None, [], "lean", True, 0):
    policy, notice = resolve({"refinement": invalid})
    assert policy == {"confirmBeforeApply": True, "automerge": "off", "automergeMaxSize": "S"}
    assert "refinement invalid" in notice and "using confirmBeforeApply=true, automerge=off" in notice

# All combinations are independent of both planning and question autonomy.
for confirm in (False, True):
    for automerge in ("off", "eligible"):
        for question_mode in ("interactive", "lean"):
            for planning in ({}, {"autonomy": "lean", "attended": False},
                             {"autonomy": "interactive", "attended": True}):
                for plan_refined in (False, True):
                    for merge_enabled in (False, True):
                        config = {"refinement": {"confirmBeforeApply": confirm,
                                  "automerge": automerge, "autonomy": question_mode},
                                  "planning": planning, "dispatch": {"planRefined": plan_refined},
                                  "automerge": {"enabled": merge_enabled}}
                        policy, notice = resolve(config)
                        assert policy == {"confirmBeforeApply": confirm, "automerge": automerge,
                                          "automergeMaxSize": "S"}
                        assert not notice

for invalid in (None, "false", "true", 0, 1, [], {}, "eligible"):
    policy, notice = resolve({"refinement": {"confirmBeforeApply": invalid,
                                              "automerge": "eligible"}})
    assert policy == {"confirmBeforeApply": True, "automerge": "eligible", "automergeMaxSize": "S"}
    assert "refinement.confirmBeforeApply" in notice and "using true" in notice
for invalid in (None, True, False, 0, [], {}, "on", "ELIGIBLE"):
    policy, notice = resolve({"refinement": {"automerge": invalid}})
    assert policy == defaults
    assert "refinement.automerge" in notice and "using off" in notice

# P30: automergeMaxSize is the most restrictive valid `automerge.maxSize` across
# the top-level block and every projects[].automerge block. Absent, a block
# without maxSize and a non-object block all resolve to S silently; only a
# present maxSize that is not exactly "S" or "M" (null included) prints the
# notice, once, and also resolves to S.
NOTICE = "automerge.maxSize invalid; using S\n"

def max_size(config):
    policy, notice = resolve(config)
    return policy["automergeMaxSize"], notice

def project(**block):
    return {"path": "p", "automerge": block}

# Absent and valid values, no notice.
for label, config, expected in (
    ("no automerge block", {}, "S"),
    ("top-level S", {"automerge": {"maxSize": "S"}}, "S"),
    ("top-level M", {"automerge": {"maxSize": "M"}}, "M"),
    ("top-level block with only enabled", {"automerge": {"enabled": True}}, "S"),
    ("top-level block with caps but no maxSize",
     {"automerge": {"maxChangedFiles": 10, "maxDiffLines": 400}}, "S"),
    ("top-level M, projects without an automerge key",
     {"automerge": {"maxSize": "M"}, "projects": [{"path": "a"}, {"path": "b"}]}, "M"),
    ("top-level M plus a project block without maxSize",
     {"automerge": {"maxSize": "M"}, "projects": [project(maxChangedFiles=30)]}, "S"),
    ("top-level M plus a project block with only enabled",
     {"automerge": {"maxSize": "M"}, "projects": [project(enabled=True)]}, "S"),
    ("top-level M plus a project S",
     {"automerge": {"maxSize": "M"}, "projects": [project(maxSize="S")]}, "S"),
    ("top-level S plus a project M",
     {"automerge": {"maxSize": "S"}, "projects": [project(maxSize="M")]}, "S"),
    ("top-level M plus a project M",
     {"automerge": {"maxSize": "M"}, "projects": [project(maxSize="M")]}, "M"),
    ("only project blocks, all M",
     {"projects": [project(maxSize="M"), project(maxSize="M")]}, "M"),
    ("only project blocks, one M",
     {"projects": [project(maxSize="M")]}, "M"),
    ("only project blocks, mixed S and M",
     {"projects": [project(maxSize="M"), project(maxSize="S")]}, "S"),
    ("only project blocks, mixed M and S in the other order",
     {"projects": [project(maxSize="S"), project(maxSize="M")]}, "S"),
    ("only project blocks, one of them with only enabled",
     {"projects": [project(maxSize="M"), project(enabled=True)]}, "S"),
    ("only project blocks, none sets maxSize",
     {"projects": [project(maxChangedFiles=10), project(maxChangedFiles=10)]}, "S"),
    ("project entries without a block next to an M project block",
     {"projects": [{"path": "a"}, project(maxSize="M")]}, "M"),
    ("empty projects array", {"projects": []}, "S"),
    ("M beside every other control on",
     {"automerge": {"maxSize": "M", "enabled": True},
      "refinement": {"automerge": "eligible", "confirmBeforeApply": False, "autonomy": "lean"},
      "planning": {"autonomy": "lean"}, "dispatch": {"planRefined": True}}, "M"),
):
    size, notice = max_size(config)
    assert size == expected and not notice, (label, size, notice)

# A non-object block is not a maxSize: S, and no notice.
for non_object in ("x", [], None, 5, True, False):
    size, notice = max_size({"automerge": non_object})
    assert size == "S" and not notice, ("top-level non-object", non_object, size, notice)
    size, notice = max_size({"projects": [{"path": "p", "automerge": non_object}]})
    assert size == "S" and not notice, ("project non-object", non_object, size, notice)

# Invalid maxSize values: S and exactly one notice line, at top level and in
# a projects[] block, alone or beside valid M blocks.
for invalid in ("L", None, 1, "m", "", [], {}, True, False, "s", "S ", "XL", 0, 2.5):
    size, notice = max_size({"automerge": {"maxSize": invalid}})
    assert size == "S" and notice == NOTICE, ("top-level invalid", invalid, size, notice)
    size, notice = max_size({"projects": [project(maxSize=invalid)]})
    assert size == "S" and notice == NOTICE, ("project invalid", invalid, size, notice)
    size, notice = max_size({"automerge": {"maxSize": "M"}, "projects": [project(maxSize=invalid)]})
    assert size == "S" and notice == NOTICE, ("project invalid beside top-level M", invalid, size, notice)
    size, notice = max_size({"automerge": {"maxSize": invalid}, "projects": [project(maxSize="M")]})
    assert size == "S" and notice == NOTICE, ("top-level invalid beside project M", invalid, size, notice)

# The notice is printed once however many blocks are invalid.
size, notice = max_size({"automerge": {"maxSize": "L"},
                         "projects": [project(maxSize="L"), project(maxSize=None),
                                      project(maxSize="M")]})
assert size == "S" and notice == NOTICE and notice.count("automerge.maxSize invalid") == 1, (size, notice)

# An invalid maxSize never disturbs, and is never disturbed by, the refinement
# controls: each prints its own notice and keeps its own resolution.
policy, notice = resolve({"automerge": {"maxSize": "L"},
                          "refinement": {"confirmBeforeApply": "no", "automerge": "eligible"}})
assert policy == {"confirmBeforeApply": True, "automerge": "eligible", "automergeMaxSize": "S"}, policy
assert notice.count("automerge.maxSize invalid; using S") == 1, notice
assert notice.count("refinement.confirmBeforeApply invalid; using true") == 1, notice
policy, notice = resolve({"automerge": {"maxSize": "M"},
                          "refinement": {"automerge": "eligible", "confirmBeforeApply": False}})
assert policy == {"confirmBeforeApply": False, "automerge": "eligible", "automergeMaxSize": "M"}, policy
assert not notice, notice
policy, notice = resolve({"automerge": {"maxSize": "M"}, "refinement": None})
assert policy == {"confirmBeforeApply": True, "automerge": "off", "automergeMaxSize": "M"}, policy
assert notice.count("refinement invalid") == 1 and "automerge.maxSize" not in notice, notice

# The configuration is resolved as data: a malformed config still fails closed.
with tempfile.TemporaryDirectory(prefix="refine-policy-") as directory:
    path = pathlib.Path(directory) / "bad.json"
    for payload in ("{", "null", "[]", "false", "{} {}"):
        path.write_text(payload)
        result = subprocess.run(["bash", str(resolver), str(path)],
                                capture_output=True, text=True)
        assert result.returncode != 0 and not result.stdout, payload
    result = subprocess.run(["bash", str(resolver), str(path.parent / "missing")],
                            capture_output=True, text=True)
    assert result.returncode != 0 and not result.stdout

with tempfile.TemporaryDirectory(prefix="refine-project-policy-") as directory:
    repo = pathlib.Path(directory)
    def project(ok=True):
        before = {p: p.read_bytes() for p in repo.rglob("*") if p.is_file()}
        result = subprocess.run(["bash", str(resolver.resolve()), "--project-core"],
                                cwd=repo, capture_output=True, text=True)
        assert before == {p: p.read_bytes() for p in repo.rglob("*") if p.is_file()}
        assert "PRIVATE_MARKER" not in result.stdout + result.stderr
        if not ok:
            assert result.returncode != 0 and not result.stdout
            return
        assert result.returncode == 0, result.stderr
        return json.loads(result.stdout), result.stderr

    project(ok=False)
    legacy = repo / ".claude/config.json"
    legacy.parent.mkdir()
    legacy.write_text('{"ignored":"PRIVATE_MARKER"}')
    assert project() == (dict(defaults, autonomy="interactive"), "")
    primary = repo / ".cenci/config.json"
    primary.parent.mkdir()
    primary.write_text(json.dumps({
        "refinement": {"confirmBeforeApply": True, "automerge": "eligible", "autonomy": "lean"},
        "projects": [{"automerge": {"maxSize": "M"}}], "ignored": "PRIVATE_MARKER"}))
    assert project() == (dict(confirmBeforeApply=True, automerge="eligible",
                              automergeMaxSize="M", autonomy="lean"), "")
    primary.write_text('{"refinement":{"autonomy":"Lean","confirmBeforeApply":0}}')
    policy, notice = project()
    assert policy == dict(defaults, confirmBeforeApply=True, autonomy="interactive")
    assert 'refinement.autonomy "Lean" unrecognized; running interactive' in notice
    assert "refinement.confirmBeforeApply invalid; using true" in notice
    for payload in ("", "null", "{", "{} {}"):
        primary.write_text(payload)
        project(ok=False)
    primary.unlink()
    primary.symlink_to(legacy)
    project(ok=False)

for name in ("SKILL.md", "codex.md"):
    doc = (root / name).read_text()
    flat = " ".join(doc.split())
    for stale_boundary in ("reached only via the gate's Confirm branch",
                           "Reached immediately after the gate's Confirm,",
                           "first action after the gate's Confirm,"):
        assert stale_boundary not in flat, (name, stale_boundary)
    for rule in ("resolve-policy.sh", "confirmBeforeApply", "refinement.automerge",
                 "refinementAutomerge is exactly", "AND NOT", "policy-ready branch",
                 "never silently decide a security-sensitive, destructive, or unresolved question that the repo and the recorded answers cannot settle",
                 "every withheld question has a matching safe recorded decision",
                 "STOP with zero GitHub writes", "fresh refinement run"):
        assert rule in flat, (name, rule)
    assert "matches the rendered manifest" in flat, name

skill = (root / "SKILL.md").read_text()
assert skill.index("**Ticket ID validation**") < skill.index("3. **Create the per-run temp-file token.**") < skill.index('\nbash "${CLAUDE_PLUGIN_ROOT}/skills/refine/scripts/resolve-policy.sh"') < skill.index("4. **Write the context bundle.**")
assert "-policy-config.json" in skill
assert "Remove this policy scratch file on both helper success and failure" in skill
assert 'effective grant(T) = refinementAutomerge is exactly "eligible" AND ### Automation verdict for T is exactly "grant" AND NOT browserRequired AND NOT visual-check-signals-match' in skill
assert 'child\'s own `childBrowserRequired(K)` and `childVisualCheck(K)`' in skill
assert "Steps 11-12 consume that already-computed value; they never re-derive it" in skill
assert "each child's own earned `automerge:ok`/`Browser`/`ui:visual-check`" in skill

codex = (root / "codex.md").read_text()
for helper, actions in (("automation-section", ("render", "count", "insert", "revoked")),
                        ("coverage-map", ("check",))):
    for action in actions:
        assert f'bash "${{PLUGIN_ROOT}}/skills/refine/scripts/{helper}.sh" {action}' in codex, action
assert 'installed skill directory' in (root / "SKILL.md").read_text()
assert '--json milestone,labels > <parent-meta-file>' in codex
assert 'bash "${PLUGIN_ROOT}/skills/refine/scripts/resolve-policy.sh" --project-core' in codex
assert "-policy-config.json" not in codex and "If scratch cleanup fails" not in codex
assert "use the returned `autonomy` as `refinementAutonomy`" in codex
assert '`refinementAutomerge is exactly "eligible"` AND `### Automation` verdict is' in codex
assert "Require `/plan`" not in codex
codex_flat = " ".join(codex.split())
assert "normal invocation continues through preparation and apply in the same run" not in codex_flat
assert "do not require a separate `/plan`" not in codex_flat
assert "`codex-runtime`'s **Approved-plan handoff**" in codex_flat
assert "`apply` re-fetches the ticket" in codex_flat
assert "Explicit Plan mode remains read-only" in codex_flat
assert "`refinementConfirmBeforeApply`" in codex_flat
assert "Only a Confirm proceeds" not in codex
agent = (root.parent.parent / "agents/refiner.md").read_text()
assert "refinementConfirmBeforeApply" in agent
assert "never silently decide a security-sensitive, destructive, or unresolved question that the repo and the recorded answers cannot settle" in agent
# P30 wiring: the resolved size reaches the refiner and the render step. Each
# phrase sits on one source line in the skill; the Codex mirror carries the same
# consumption and notice, and the refiner reads the flag from the bundle.
MAXSIZE_CONSUMPTION = "`automergeMaxSize` is the most restrictive valid `automerge.maxSize` across the top-level block and every `projects[].automerge` block and defaults to `S`"
MAXSIZE_NOTICE = "automerge.maxSize invalid; using S"
for name, doc in (("SKILL.md", skill), ("codex.md", codex)):
    flat_doc = " ".join(doc.split())
    assert MAXSIZE_CONSUMPTION in flat_doc, (name, "automergeMaxSize consumption sentence")
    assert MAXSIZE_NOTICE in flat_doc, (name, "automerge.maxSize notice")
assert "`automergeMaxSize: S | M`" in skill, "bundle resolved-flags block must carry automergeMaxSize"
assert "`automergeMaxSize` is `S` or `M` (absent means S)" in agent, "refiner must read automergeMaxSize from the bundle flags"

blockers = (root / "parent-blockers.md").read_text()
assert "fresh refinement run" in blockers
assert "request a fresh refinement\nconfirmation" not in blockers
print("refine-independent-policy.test.sh: all checks passed.")
PY
