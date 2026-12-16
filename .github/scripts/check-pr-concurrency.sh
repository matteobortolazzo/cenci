#!/usr/bin/env bash
# Statically validates that every workflow triggered by `pull_request` cancels
# a run a newer push to the same PR has superseded, WITHOUT ever cancelling or
# queueing runs for pushes to main.
#
# Why: a superseded PR run keeps burning runner minutes (mostly the long flow
# job) unless the workflow declares a concurrency group that cancels it. The
# opposite mistake is worse: an unconditional `cancel-in-progress: true`, or a
# group shared by every push, makes one main commit's run cancel (or replace
# the pending run of) another, and release/version-bump logic and the
# post-merge signal depend on every main commit keeping its own full run.
#
# The accepted shape (GitHub documents `cancel-in-progress` as accepting an
# expression, and workflow-level `concurrency` as limited to the github,
# inputs and vars contexts):
#
#   concurrency:
#     group: ${{ github.workflow }}-${{ github.event.pull_request.number || github.sha }}
#     cancel-in-progress: ${{ github.event_name == 'pull_request' }}
#
# Rules enforced, for every workflow whose `on:` includes `pull_request`
# (scalar, sequence and mapping forms of `on:` are all understood):
#   1. At least one such workflow must be discovered — guards against a yq
#      path typo silently passing with zero workflows checked.
#   2. A top-level `concurrency:` mapping with a non-empty `group` must exist.
#   3. The group must contain github.workflow, so two different workflows
#      never share a group and cancel each other.
#   4. The group must be keyed per pull request (github.event.pull_request.number
#      or github.head_ref), so a new push to the same PR lands in the same group.
#   5. If the workflow has any trigger besides pull_request (push to main,
#      workflow_dispatch, ...), the group must fall back to a per-run unique
#      value (github.sha or github.run_id) for those events, so they never
#      share a group and never queue behind, or replace, each other.
#   6. `cancel-in-progress` must cancel on pull_request only: an expression
#      containing github.event_name == 'pull_request' (whitespace-insensitive).
#      Absent or false never cancels a superseded run. A literal true is
#      accepted only on a workflow whose sole trigger is pull_request.
#
# Out of scope: `pull_request_target` workflows and job-level `concurrency:`
# blocks are not inspected.
#
# Failures are accumulated rather than exiting on the first one, so a single
# run reports every offending file. GitHub Actions' default `run:` shell has
# errexit (-e) ON, which would otherwise abort this script at the first
# failed assertion before the rest of the files are checked — `set +e` below
# disables that. This also makes the script safe to run manually as a plain
# bash script outside of Actions.
set -uo pipefail
set +e

WORKFLOWS_DIR=".github/workflows"

FAILED=0
DISCOVERED=0

fail() {
  echo "FAIL: $*" >&2
  FAILED=1
}

if ! command -v yq >/dev/null 2>&1; then
  echo "FAIL: yq is required but was not found on PATH" >&2
  exit 1
fi

yq_version=$(yq --version 2>&1) || {
  echo "FAIL: yq --version failed to execute" >&2
  exit 1
}
if [[ "$yq_version" != *mikefarah* ]]; then
  echo "FAIL: yq must be mikefarah/yq (Go-yq); found: $yq_version" >&2
  exit 1
fi

if [ ! -d "$WORKFLOWS_DIR" ]; then
  fail "rule 1 violated — $WORKFLOWS_DIR does not exist; no pull_request workflows discovered"
  exit 1
fi

for f in "$WORKFLOWS_DIR"/*.yml "$WORKFLOWS_DIR"/*.yaml; do
  [ -f "$f" ] || continue
  if [ ! -r "$f" ]; then
    fail "$f: file exists but is not readable"
    continue
  fi

  on_tag=$(yq '.on | tag' "$f") || {
    fail "$f: yq failed to read the .on tag"
    continue
  }
  case "$on_tag" in
    '!!map') on_query='.on | keys | .[]' ;;
    '!!seq') on_query='.on[]' ;;
    '!!str') on_query='.on' ;;
    '!!null') continue ;;
    *)
      fail "$f: .on has unexpected YAML type '$on_tag'"
      continue
      ;;
  esac
  triggers=$(yq "$on_query" "$f") || {
    fail "$f: yq failed to read the workflow triggers from .on"
    continue
  }

  has_pr=0
  has_other=0
  while IFS= read -r trigger; do
    [ -n "$trigger" ] || continue
    if [ "$trigger" = "pull_request" ]; then
      has_pr=1
    else
      has_other=1
    fi
  done <<< "$triggers"

  [ "$has_pr" -eq 1 ] || continue
  DISCOVERED=$((DISCOVERED + 1))

  # --- Rule 2: a concurrency mapping with a group ---------------------------
  conc_tag=$(yq '.concurrency | tag' "$f") || {
    fail "$f: yq failed to read the .concurrency tag"
    continue
  }
  if [ "$conc_tag" = "!!null" ]; then
    fail "$f: rule 2 violated — pull_request workflow has no top-level concurrency: block, so a superseded PR run is never cancelled"
    continue
  fi
  if [ "$conc_tag" != "!!map" ]; then
    fail "$f: rule 2 violated — concurrency: must be a mapping with group and cancel-in-progress (got tag $conc_tag)"
    continue
  fi

  group=$(yq '.concurrency.group // ""' "$f") || {
    fail "$f: yq failed to read .concurrency.group"
    continue
  }
  # No `// ""` fallback here: false is itself falsy under yq's `//`, which
  # would mask an explicit `false` as "absent".
  cancel=$(yq '.concurrency."cancel-in-progress"' "$f") || {
    fail "$f: yq failed to read .concurrency.cancel-in-progress"
    continue
  }

  if [ -z "$group" ]; then
    fail "$f: rule 2 violated — concurrency.group is missing or empty"
    group_ok=0
  else
    group_ok=1
  fi

  # Expressions are compared with all whitespace removed so cosmetic spacing
  # inside ${{ }} cannot make an equivalent expression fail.
  group_n="${group//[[:space:]]/}"
  cancel_n="${cancel//[[:space:]]/}"

  if [ "$group_ok" -eq 1 ]; then
    # --- Rule 3: the group is scoped to this workflow ------------------------
    case "$group_n" in
      *github.workflow*) : ;;
      *) fail "$f: rule 3 violated — concurrency.group '$group' must contain github.workflow, or different workflows share a group and cancel each other" ;;
    esac

    # --- Rule 4: the group is keyed per pull request -------------------------
    case "$group_n" in
      *github.event.pull_request.number* | *github.head_ref*) : ;;
      *) fail "$f: rule 4 violated — concurrency.group '$group' must be keyed per pull request (github.event.pull_request.number or github.head_ref) so a new push to the same PR shares the group" ;;
    esac

    # --- Rule 5: other triggers get a per-run unique group -------------------
    if [ "$has_other" -eq 1 ]; then
      case "$group_n" in
        *github.sha* | *github.run_id*) : ;;
        *) fail "$f: rule 5 violated — concurrency.group '$group' must fall back to github.sha or github.run_id for non-PR events, or every push to main shares one group and queues behind (or replaces) the others" ;;
      esac
    fi
  fi

  # --- Rule 6: cancel-in-progress cancels on pull_request only --------------
  case "$cancel_n" in
    true)
      if [ "$has_other" -eq 1 ]; then
        fail "$f: rule 6 violated — cancel-in-progress is an unconditional 'true' on a workflow that also runs on other triggers (e.g. push to main); use \${{ github.event_name == 'pull_request' }} so main runs are never cancelled"
      fi
      ;;
    null | false | '')
      fail "$f: rule 6 violated — cancel-in-progress is '${cancel_n:-<empty>}' so a superseded PR run is never cancelled; use \${{ github.event_name == 'pull_request' }}"
      ;;
    *"github.event_name=='pull_request'"*) : ;;
    *)
      fail "$f: rule 6 violated — cancel-in-progress '$cancel' must be an expression containing github.event_name == 'pull_request' so only pull_request runs are cancelled"
      ;;
  esac
done

if [ "$DISCOVERED" -eq 0 ]; then
  fail "rule 1 violated — no pull_request workflows discovered under ${WORKFLOWS_DIR} — check for a yq query or path typo"
  exit 1
fi

echo "Discovered ${DISCOVERED} pull_request workflow(s) under ${WORKFLOWS_DIR}."

if [ "$FAILED" -ne 0 ]; then
  echo "check-pr-concurrency: FAILED" >&2
  exit 1
fi

echo "check-pr-concurrency: all checks passed"
