#!/usr/bin/env bash
# Codex 0.180 rejects dotted fixture paths in project config overrides.
# Exercise real installation and parsing with independent rollout fixtures.
set -euo pipefail
root="$(mktemp -d)" || exit 2
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/sessions"
cat >"$root/codex" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  --version) echo 'codex-cli 0.180.0'; exit ;;
  login) exit ;;
  exec) if [[ "$2" == --help ]]; then echo '      --subagents'; exit; fi ;;
  *) exit 2 ;;
esac
[[ "$5" != *.* && -f "$5/.codex/agents/planner.toml" ]] || exit 1
[[ "$8" == --subagents ]] || exit 1
case "${!#}" in
  *planner*) role=planner; model=parent ;;
  *implementer*) role=implementer; model=override ;;
  *critical-reviewer*) role=critical-reviewer; model=cenci-unavailable-model-1191 ;;
  *) exit 2 ;;
esac
cd "$CODEX_HOME/sessions"
echo '{"type":"thread.started","thread_id":"root-'"$role"'"}'
echo '{"type":"session_meta","payload":{"id":"root-'"$role"'"}}' >"rollout-root-$role.jsonl"
echo '{"type":"turn_context","payload":{"model":"parent","effort":"medium"}}' >>"rollout-root-$role.jsonl"
if [[ "$role" == critical-reviewer ]]; then
  echo '{"type":"item.completed","item":{"type":"collab_tool_call","tool":"'"${FAILED_TOOL:-spawn_agent}"'","status":"failed","error":"cenci-unavailable-model-1191"}}'
  if [[ "${EXTRA_CHILD:-}" == yes ]]; then
    echo '{"type":"session_meta","payload":{"id":"generic","parent_thread_id":"root-critical-reviewer","agent_role":null}}' >rollout-generic.jsonl
    echo '{"type":"turn_context","payload":{"model":"parent","effort":"medium"}}' >>rollout-generic.jsonl
  fi
  exit
fi
# Another active thread with the right role cannot stand in for our child.
parent=root-$role
if [[ "${UNRELATED:-}" == yes ]]; then parent=another; fi
echo '{"type":"session_meta","payload":{"id":"child-'"$role"'","source":{"subagent":{"thread_spawn":{"parent_thread_id":"'"$parent"'","agent_role":"'"$role"'"}}}}}' >"rollout-child-$role.jsonl"
echo '{"type":"turn_context","payload":{"model":"'"$model"'","effort":"medium"}}' >>"rollout-child-$role.jsonl"
STUB
chmod +x "$root/codex"
export CODEX_HOME="$root" PATH="$root:$PATH" CENCI_CODEX_NATIVE=1
export CENCI_CODEX_NATIVE_OVERRIDE_MODEL=override CENCI_CODEX_NATIVE_OVERRIDE_EFFORT=medium
unset CENCI_CODEX_NATIVE_OUT
runner="$(dirname "$0")/native-agent-roles.test.sh"
bash "$runner" >"$root/out"
grep -qx 'RESULT: OK' "$root/out"
rc=0
UNRELATED=yes bash "$runner" >"$root/out" || rc=$?
[[ "$rc" == 3 ]]
grep -qx 'RESULT: INCONCLUSIVE' "$root/out"
rc=0
FAILED_TOOL=wait bash "$runner" >"$root/out" || rc=$?
[[ "$rc" == 3 ]]
grep -qx 'RESULT: INCONCLUSIVE' "$root/out"
rc=0
EXTRA_CHILD=yes bash "$runner" >"$root/out" || rc=$?
[[ "$rc" == 3 ]]
grep -qx 'RESULT: INCONCLUSIVE' "$root/out"
