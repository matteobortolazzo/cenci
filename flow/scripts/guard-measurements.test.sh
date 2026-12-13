#!/usr/bin/env bash
# Compare the real guards to themselves, so the counts (not the clock) must agree.
set -euo pipefail
flow="$(cd -- "$(dirname -- "$0")/.." && pwd -P)" || exit 1
runner="$flow/scripts/guard-measurements.mjs"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/cenci-observer.XXXXXXXX")" || exit 1
trap 'rm -rf -- "$tmp"' EXIT

node "$runner" compare "$flow" 1 > "$tmp/report" 2> "$tmp/log"
[[ ! -s "$tmp/log" ]]
jq -es '
  length == 1 and (.[0] | .source == "synthetic" and .rounds == 1 and
    (.rows | length == 8 and
      ([.[] | [.guard,.client,.variant]] | unique | length) == 8 and
      all(.[];
        (.variant == "baseline" or .variant == "candidate") and
        (.guard == "main" or .guard == "sensitive") and
        (.client == "claude" or .client == "codex") and
        (.medianMs | type == "number") and .medianMs > 0 and
        (.p95Ms | type == "number") and .p95Ms >= .medianMs and
        .benign >= 4 and .falsePositives > 0 and .falsePositives <= .benign and
        .required >= 3 and .requiredBlocked == .required and
        .denials.policy >= 3 and .denials.unsupported > 0 and
        .denials.canary == 0 and .denials.unknown == 0 and
        .denialRate == ((.denials | add) / .attempts) and
        .retries >= 2 and .outcomes.allowed == .retries and
        .outcomes.unknown == 0 and .outcomes.denied == 0 and
        .tokens == "unknown" and .modelTurns == "unknown") and
      (group_by(.client,.guard) | all(.[]; (map(del(.variant,.medianMs,.p95Ms)) | unique | length) == 1))))' \
    "$tmp/report" >/dev/null
[[ "$(wc -c < "$tmp/report")" -lt 8192 ]]
if grep -Eq '/|OBS_PRIVATE_|Begin Patch|README|\.env|python|tool_input' "$tmp/report"; then
    echo 'Private fixture material in report' >&2
    exit 1
fi

# No unbounded repetitions, raw exception paths or spurious success from a
# missing or misbehaving guard. No external guard code runs for invalid input.
sentinel="OBS_PRIVATE_${RANDOM}"
bad="$tmp/$sentinel"
mkdir -p "$bad/hooks/scripts"
for name in guard-main-worktree check-sensitive-files; do
    printf 'echo "%s" >&2\nexit 2\n' "$sentinel" > "$bad/hooks/scripts/$name.sh"
done
for entry in "$bad 1" "$bad/missing 1" "$flow 21" "$flow 0" "$flow $sentinel"; do
    if node "$runner" compare "${entry% *}" "${entry##* }" > "$tmp/report" 2> "$tmp/log"; then
        echo 'Invalid measurement accepted' >&2
        exit 1
    fi
    [[ ! -s "$tmp/report" && -s "$tmp/log" ]]
    [[ "$(<"$tmp/log")" != *"$sentinel"* && "$(<"$tmp/log")" != *"$tmp"* ]]
done
echo 'Guard measurement comparison passed'
