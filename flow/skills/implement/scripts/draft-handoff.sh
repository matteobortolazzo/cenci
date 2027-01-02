#!/usr/bin/env bash
# A ticket-local restriction, never a grant. No command arms, stops or resets a
# supervisor. Host verification is a snapshot, not a lock on future writers.
set -euo pipefail
stop() { echo "draft-handoff: $1" >&2; exit 2; }

case "${1:-}" in
  reserve|check)
    [[ ${2:-} =~ ^[1-9][0-9]*$ ]] || stop 'invalid ticket'
    if [[ $1 == reserve ]]; then
      [[ $# == 2 ]] || stop 'expected reserve <ticket>'
      mode=draft
    else
      [[ $# == 3 && ($3 == normal || $3 == draft) ]] || stop 'expected check <ticket> normal|draft'
      mode=$3
    fi
    common="$(git rev-parse --path-format=absolute --git-common-dir)" || stop 'cannot locate main checkout'
    [[ $common == /*/.git && -d $common && ! -L $common ]] || stop 'unverified main checkout'
    plans=${common%/.git}/.plans
    marker=$plans/.draft-handoff-$2
    [[ ! -L $plans && -x ${common%/.git} ]] || stop 'unverified plans directory'
    if [[ ! -e $plans ]]; then
      if [[ $mode == normal ]]; then echo 'publication=normal'; exit 0; fi
      [[ $1 == reserve ]] || stop 'plans directory unavailable'
      mkdir -m 700 -- "$plans" || stop 'cannot create plans directory'
    fi
    [[ -d $plans && ! -L $plans && -x $plans && ! -L $marker ]] || stop 'publication limit unavailable'
    if [[ $1 == reserve && ! -e $marker ]]; then
      mkdir -m 700 -- "$marker" || stop 'cannot reserve draft publication'
    fi
    if [[ $mode == draft ]]; then
      [[ -d $marker && ! -L $marker ]] || stop 'draft reservation missing'
    else
      [[ ! -e $marker ]] || stop 'draft handoff reserved, normal publication refused'
      # Between Codex persist and apply only the approved plan carries the
      # restriction. Any occurrence is a veto, never authority to publish.
      [[ -r $plans ]] || stop 'plan inventory unavailable'
      unset GLOBIGNORE
      set +f
      shopt -s nullglob
      for plan in "$plans/$2"-*.md; do
        [[ -f $plan && ! -L $plan ]] || stop 'unverified plan'
        if grep -E '^[[:space:]]*Publication limit: draft handoff[[:space:]]*$' "$plan" >/dev/null; then
          stop 'saved plan limits publication to a draft'
        else
          [[ $? == 1 ]] || stop 'plan read failed'
        fi
      done
    fi
    echo "publication=$mode"
    exit 0 ;;
  worker|host) kind=draft; draft=true; state=all ;;
  ready) kind=ready; draft=false; state=open ;;
  *) stop 'expected reserve, check, worker, host or ready' ;;
esac

[[ $# == 8 ]] || stop 'expected <owner/repo> <pr> <base> <branch> <head-sha> <ticket> <pr-url>'
repo=$2 pr=$3 base=$4 branch=$5 sha=$6 ticket=$7 url=$8
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ && $repo != *..* && $pr =~ ^[1-9][0-9]*$ &&
   $ticket =~ ^[1-9][0-9]*$ && $url == https://*/"$repo"/pull/"$pr" &&
   -n $base && -n $branch && $sha =~ ^[a-f0-9]{40}$ ]] || stop 'invalid PR target'

if [[ $1 == host ]]; then
  [[ -z ${CENCI_SANDBOX:-} ]] || stop 'verify supervision on the host'
  # babysit resolves its target from this checkout, including for a missing record.
  current="$(gh repo view --json nameWithOwner --jq .nameWithOwner)" || stop 'cannot identify host repository'
  [[ $current == "$repo" ]] || stop 'host repository mismatch'
  # Require the dedicated host snapshot. A legacy status record or diagnostic
  # cannot certify that no conflicting lock or recovery is pending.
  status="$(cenci babysit status "$pr" --require-idle --json)" || stop 'idle proof unavailable'
  jq -se --arg repo "$repo" --arg pr "$pr" '
    length == 1 and (.[0] |
    keys == ["pr", "repo", "status", "supervisorLive"] and .repo == $repo
    and (.pr | type == "number" and tostring == $pr) and .supervisorLive == false
    and (.status == "absent" or .status == "stopped"))
  ' <<<"$status" >/dev/null || stop 'invalid idle proof'
fi

# Use the same immutable issue identity as accepted-size-hold.sh without
# changing grants. A matching issue number in another repository is insufficient.
issue="$(gh issue view "$ticket" --repo "$repo" --json id,number)" || stop 'source issue unreadable'
node="$(jq -ser --arg ticket "$ticket" '
  select(length == 1) | .[0] | select(.number | type == "number" and tostring == $ticket)
  | .id | select(type == "string" and length > 0 and (test("[[:space:][:cntrl:]]") | not))
' <<<"$issue")" || stop 'source issue identity unavailable'

# A draft handoff also refuses branch reuse across closed PRs. Ordinary
# publication needs exactly one open PR on the branch.
pulls="$(gh pr list --repo "$repo" --head "$branch" --state "$state" --limit 2 --json number,url,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,closingIssuesReferences)" ||
  stop 'PR lookup failed'
jq -se --arg pr "$pr" --arg base "$base" --arg branch "$branch" --arg sha "$sha" \
  --arg url "$url" --arg ticket "$ticket" --arg node "$node" --argjson draft "$draft" '
  length == 1 and (.[0] | type == "array" and length == 1 and (.[0] |
  (.number | type == "number" and tostring == $pr) and .state == "OPEN" and .isDraft == $draft
  and .isCrossRepository == false and .baseRefName == $base
  and .headRefName == $branch and .headRefOid == $sha and .url == $url
  and (.closingIssuesReferences | type == "array")
  and any(.closingIssuesReferences[]; (.number | type == "number" and tostring == $ticket) and .id == $node)))
' <<<"$pulls" >/dev/null || stop "expected one source-linked open $kind PR on the verified head"
echo "$kind=verified"
