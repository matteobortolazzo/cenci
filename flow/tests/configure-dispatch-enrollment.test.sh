#!/usr/bin/env bash
# Drive the configure offer decision with the status JSON the host CLI emits.
set -eu
cd -- "$(dirname -- "$0")/.."
decide() {
  jq -er --argjson all "$1" -f skills/configure/scripts/onboarding-offer.jq <<<"$2"
}
expect() {
  local actual
  actual=$(decide "$2" "$3") || exit 1
  [[ "$actual" == "$1" ]] || { echo "expected $1, got $actual" >&2; exit 1; }
}
expect offer false '{"onboarding":"","enrolled":false,"session":""}'
expect skip false '{"onboarding":"declined","enrolled":false,"session":""}'
expect offer true '{"onboarding":"declined","enrolled":false,"session":""}'
expect skip false '{"onboarding":"configured","enrolled":true,"session":"work"}'
expect offer false '{"onboarding":"configured","enrolled":true,"session":""}'
expect offer false '{"onboarding":"","enrolled":true,"session":"work"}'
if decide false '{"enrolled":true}' >/dev/null 2>&1; then
  echo 'an old status response cannot authorize setup' >&2
  exit 1
fi

# Both clients use the same local decision and can report a sandbox handoff.
for procedure in skills/configure/phases/fleet-enrollment.md skills/configure/codex.md; do
  for term in 'onboarding-offer.jq' 'cenci autonomy status --json' 'cenci autonomy setup --decline' 'host-only: run cenci autonomy setup on the host'; do
    grep -Fq -- "$term" "$procedure" || { echo "missing $term in $procedure" >&2; exit 1; }
  done
done
# No repository question can newly stamp the historical machine-local offer.
jq -e 'all(.questions[]; .id != "dispatchEnroll")' skills/configure/question-keys.json >/dev/null
