#!/usr/bin/env bash
# Resolve independent refinement controls from project-core's config snapshot.
# Output is JSON; malformed present controls fail closed with visible stderr notices.
# automergeMaxSize is the most restrictive valid automerge.maxSize across the
# top-level block and every projects[].automerge block: M only when at least one
# block exists and every block says M, otherwise S (an invalid value also prints a notice).
set -euo pipefail
if [[ $# -ne 1 ]]; then
  echo 'Usage: resolve-policy.sh <resolved-config.json> | --project-core' >&2
  exit 2
fi
config=$1
project=false
if [[ $config == --project-core ]]; then
  project=true
  # Run from the checkout root. Only absence permits the legacy fallback.
  config=.cenci/config.json
  if [[ -L .cenci || ( -e .cenci && ( ! -d .cenci || ! -x .cenci ) ) ]]; then
    echo 'Unable to inspect project configuration.' >&2
    exit 2
  fi
  if [[ ! -e $config && ! -L $config ]]; then
    config=.claude/config.json
  fi
  if [[ -L ${config%/*} || -L $config || ! -f $config ]]; then
    echo 'Expected a regular project configuration file.' >&2
    exit 2
  fi
fi
resolved=$(jq -c -s --argjson project "$project" '
  if length != 1 or (.[0] | type) != "object" then
    error("expected one configuration object")
  else .[0] end
  | (has("refinement") and (.refinement | type) != "object") as $invalidBlock
  | (if (.refinement | type) == "object" then .refinement else {} end) as $r
  | ((if has("automerge") then [.automerge] else [] end)
     + (if (.projects | type) == "array"
        then [.projects[] | select(type == "object" and has("automerge")) | .automerge]
        else [] end)
     | map(if type == "object" and has("maxSize") then .maxSize else "S" end)) as $sizes
  | {
      confirmBeforeApply: (if $invalidBlock then true elif ($r | has("confirmBeforeApply")) then
        if ($r.confirmBeforeApply | type) == "boolean" then $r.confirmBeforeApply else true end
        else false end),
      automerge: (if $r.automerge == "eligible" then "eligible" else "off" end),
      automergeMaxSize: (if ($sizes | length) > 0 and all($sizes[]; . == "M") then "M" else "S" end),
      notices: [
        (if $project and ($r | has("autonomy")) and $r.autonomy != "lean" and $r.autonomy != "interactive"
         then "refinement.autonomy " + (if ($r.autonomy | type) == "string" then ($r.autonomy | tojson) else "\"<invalid>\"" end)
              + " unrecognized; running interactive" else empty end),
        (if $invalidBlock then "refinement invalid; using confirmBeforeApply=true, automerge=off" else empty end),
        (if ($r | has("confirmBeforeApply")) and ($r.confirmBeforeApply | type) != "boolean"
         then "refinement.confirmBeforeApply invalid; using true" else empty end),
        (if ($r | has("automerge")) and $r.automerge != "off" and $r.automerge != "eligible"
         then "refinement.automerge invalid; using off" else empty end),
        (if any($sizes[]; . != "S" and . != "M")
         then "automerge.maxSize invalid; using S" else empty end)
      ]
    }
  + (if $project then {autonomy: (if $r.autonomy == "lean" then "lean" else "interactive" end)} else {} end)
' "$config") || { echo 'Unable to resolve refinement policy; stop before writes.' >&2; exit 2; }
jq -r '.notices[]' <<< "$resolved" >&2
jq -c 'del(.notices)' <<< "$resolved"
