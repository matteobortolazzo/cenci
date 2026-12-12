#!/usr/bin/env bash
# Revoke the live source-issue automerge grant for a root-validated Size
# Acceptance. Call on every publish attempt and immediately before arming.
# Phase 9 also calls it, at the same two points, for pending PR-time acceptance rows.
# Usage: accepted-size-hold.sh <owner/repo> <source-ticket> --reason size-acceptance|pending-rows [--pr <number>]
# Posts one cenci-automerge-revoked ticket comment only when this run removed the grant.
# Exit 0 only after a live read verifies absence; every error exits 2.
set -euo pipefail

die() { echo "accepted-size-hold.sh: $*" >&2; exit 2; }
REPO="${1:-}"; TICKET="${2:-}"; PR=""; REASON=""; HAVE_REASON=0
[[ $# -ge 2 ]] || die 'expected repository and source ticket'
shift 2
[[ "${REPO}" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ && "${REPO}" != *..* ]] || die 'invalid repository'
[[ "${TICKET}" =~ ^[1-9][0-9]*$ ]] || die 'invalid source ticket'
while [[ $# -gt 0 ]]; do
  case "$1" in
    --reason)
      [[ "${HAVE_REASON}" -eq 0 && $# -ge 2 ]] || die 'invalid --reason argument'
      HAVE_REASON=1; REASON="$2"; shift 2 ;;
    --pr)
      [[ -z "${PR}" && $# -ge 2 && "$2" =~ ^[1-9][0-9]*$ ]] || die 'invalid PR argument'
      PR="$2"; shift 2 ;;
    *) die 'unexpected argument' ;;
  esac
done
# The validated value is the one the comment names, never the raw argument.
case "${REASON}" in
  size-acceptance) TRIGGER='Trigger: size-acceptance (a validated Size Acceptance needs a full founder read before merge).' ;;
  pending-rows) TRIGGER='Trigger: pending-rows (the PR has pending PR-time acceptance rows that a human must verify before merge).' ;;
  *) die '--reason size-acceptance|pending-rows is required' ;;
esac
command -v jq >/dev/null 2>&1 || die 'jq is required'

read_issue() {
  local response
  response="$(gh issue view "${TICKET}" --repo "${REPO}" --json id,number,labels)" || die 'source issue labels unreadable; hold not verified'
  jq -ce --argjson ticket "${TICKET}" '
    if type == "object" and .number == $ticket and (.id | type == "string" and length > 0)
       and (.labels | type == "array")
       and all(.labels[]; type == "object" and (.name | type == "string"))
    then {id, labels: [.labels[].name]} else error("invalid source issue labels") end
  ' <<< "${response}" || die 'invalid source issue labels; hold not verified'
}

# Best effort: a failed post is a warning, never a failed hold. The warning is
# one stderr line carrying the cause: gh's exit code and its first stderr line.
post_revocation_comment() {
  local err rc=0 first
  err="$(printf '%s\n' \
    '> 🤖 **cenci** — automerge revocation posted by `/cenci:implement` (Phase 9).' \
    '' \
    '<!-- cenci-automerge-revoked -->' \
    'The `automerge:ok` label was removed from this ticket, so babysit will not automerge its PR.' \
    "${TRIGGER}" \
    'Phase 9 does not restore the grant; a human re-grants it after the required review, or a later refinement may re-apply it.' \
    | gh issue comment "${TICKET}" --repo "${REPO}" --body-file - 2>&1 >/dev/null)" || rc=$?
  if [[ "${rc}" -ne 0 ]]; then
    first="${err%%$'\n'*}"
    first="$(printf '%s' "${first}" | LC_ALL=C tr -d '[:cntrl:]' | cut -c1-200)" || first=''
    echo "accepted-size-hold.sh: warning: revocation comment not posted (gh exit ${rc}${first:+: ${first}})" >&2
  fi
  return 0
}

ISSUE="$(read_issue)" || exit 2
SOURCE_ID="$(jq -r '.id' <<< "${ISSUE}")" || die 'source issue identity unreadable'
REMOVED=0
if jq -e '.labels | index("automerge:ok") != null' <<< "${ISSUE}" >/dev/null; then
  # Narrow removal preserves all other labels, including concurrent additions.
  gh issue edit "${TICKET}" --repo "${REPO}" --remove-label 'automerge:ok' >/dev/null || die 'grant revocation failed; hold not verified'
  REMOVED=1
fi
# Always re-fetch, even when the initial read already lacked the grant.
ISSUE="$(read_issue)" || exit 2
jq -e --arg id "${SOURCE_ID}" '.id == $id and (.labels | index("automerge:ok") == null)' <<< "${ISSUE}" >/dev/null || die 'source issue identity changed or still grants automerge; hold not verified'

# Only a removal this run made and then verified is worth explaining.
if [[ "${REMOVED}" -eq 1 ]]; then
  post_revocation_comment
fi

if [[ -n "${PR}" ]]; then
  # Babysit consumes every closing issue's live labels, not PR labels. The
  # revoked source must actually participate in that merge-time condition.
  REFERENCES="$(gh pr view "${PR}" --repo "${REPO}" --json closingIssuesReferences)" || die 'PR closing issues unreadable; hold not verified'
  jq -e --argjson ticket "${TICKET}" --arg id "${SOURCE_ID}" '
    type == "object" and (.closingIssuesReferences | type == "array")
    and any(.closingIssuesReferences[]; .number == $ticket and .id == $id)
  ' <<< "${REFERENCES}" >/dev/null || die 'PR does not close the revoked source issue; hold not verified'
fi
printf 'hold=verified source=%s#%s grant=absent\n' "${REPO}" "${TICKET}"
