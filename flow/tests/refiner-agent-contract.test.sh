#!/usr/bin/env bash
# Contract test for ticket #575 — extract the opus refiner agent from the
# refine skill, with the skill demoted to a sonnet orchestrator that relays
# questions planner-style and performs all writes.
#
# Why this exists: a skill-level `model:` pin only lasts for the invoking
# turn, so `/cenci:refine`'s old `model: opus` frontmatter silently reverted
# to the session model on every follow-up turn of the Q&A loop. The durable
# mechanism is an agent-level pin — `agents/refiner.md` — which holds for the
# agent's entire run. This test pins that architecture down so a future edit
# can't quietly re-inline the analysis or drop the opus pin.
#
# Follows the idiom of flow/tests/subagent-cwd-contract.test.sh: a
# `failures=` counter, small assert_* helpers, exact replacement-sentence
# markers (never generic keywords — see docs/shell-scripting-gotchas.md),
# self-contained, auto-discovered by the flow gate's `*.test.sh` glob. It
# greps the real committed docs directly; no fixtures.
#
# Covered files:
#   - agents/refiner.md
#   - skills/refine/SKILL.md
#   - skills/refine/codex.md
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || { echo "refiner-agent-contract.test.sh: failed to resolve script directory." >&2; exit 2; }
FLOW_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)" || { echo "refiner-agent-contract.test.sh: failed to resolve flow directory." >&2; exit 2; }
failures=0

fail() { echo "FAIL: $1" >&2; failures=$((failures+1)); }

read_doc_raw() {
  # read_doc_raw <flow-relative-path> — pure extraction, no fail() side
  # effect here: it is deliberately safe to call inside a $(...) command
  # substitution.
  local _relpath="$1"
  local _path="${FLOW_DIR}/${_relpath}"
  cat "${_path}" 2>/dev/null
}

# require_doc <result-var> <flow-relative-path> — nameref wrapper that
# assigns the real committed file's content into <result-var>, or fails
# closed with a distinct "not found" message and assigns "" if not found (a
# missing file must never masquerade as empty content, which would make
# assert_not_contains trivially pass). Must NOT be invoked via $(...).
require_doc() {
  local -n _result="$1"
  local _relpath="$2"
  local _content
  if ! _content="$(read_doc_raw "${_relpath}")"; then
    fail "${_relpath}: doc not found/unreadable: ${FLOW_DIR}/${_relpath}"
    _result=""
    return 1
  fi
  _result="${_content}"
}

# assert_contains <content> <required-substring> <label>
assert_contains() {
  local content="$1" pattern="$2" label="$3"
  [[ -n "${pattern}" ]] || { fail "${label}: empty required pattern (test bug)"; return; }
  [[ "${content}" == *"${pattern}"* ]] || fail "${label}: required text missing: [${pattern}]"
}

# assert_not_contains <content> <forbidden-substring> <label>
assert_not_contains() {
  local content="$1" pattern="$2" label="$3"
  [[ -n "${pattern}" ]] || { fail "${label}: empty forbidden pattern (test bug)"; return; }
  [[ "${content}" != *"${pattern}"* ]] || fail "${label}: forbidden stale text still present: [${pattern}]"
}

# --- agents/refiner.md — the durable opus pin and the relay output protocol ---

require_doc refiner "agents/refiner.md" || true
if [[ -n "${refiner}" ]]; then
  assert_contains "${refiner}" "model: opus" "agents/refiner.md"
  assert_contains "${refiner}" "effort: high" "agents/refiner.md"
  assert_contains "${refiner}" "permissionMode: plan" "agents/refiner.md"
  # The planner-style relay protocol: numbered questions, an explicit
  # done-sentinel the orchestrator can detect unambiguously, and the final
  # proposal section the skill persists verbatim.
  assert_contains "${refiner}" "Do NOT ask questions directly" "agents/refiner.md"
  assert_contains "${refiner}" "## Questions" "agents/refiner.md"
  assert_contains "${refiner}" "None." "agents/refiner.md"
  assert_contains "${refiner}" "## Refined Ticket Proposal" "agents/refiner.md"
  # Adaptivity across rounds is bounded per round, not unbounded batching.
  assert_contains "${refiner}" "at most 4 questions per round" "agents/refiner.md"
fi

# --- #978 — require a recommended option and ban entailed questions ---
#
# Why this exists: the refiner's question format let every option stand
# unranked and every open-ended question land as a bare prompt, so the user
# had to supply the judgment call the refiner was better placed to make.
# Separately, nothing stopped a question whose answer already followed from
# an earlier recorded answer — re-opening a settled decision under a new
# label. This pins both requirements down: a recommended-first option (or a
# proposed answer for open-ended questions) on every question, and a new
# "entailed" forbidden-question category that auto-adopts into
# `### Decisions` with a `follows from Q<n> (round <m>)` citation. Refinement
# never asks a confirm/overrule question for an entailed decision, even one
# that is irreversible or fixes a security posture; it records the derivation. None of these production edits
# exist yet at RED-phase time — every assertion below is expected to fail
# until Phase 4 lands agents/refiner.md.

if [[ -n "${refiner}" ]]; then
  # AC1: every question carrying options must mark exactly one option
  # recommended, list it first, and attach a grounded one-line rationale —
  # for all question kinds, not only frontend/design.
  assert_contains "${refiner}" "Every question that carries options MUST mark exactly one option as recommended, list it first, and attach a one-line rationale grounded in cited codebase evidence or a prior recorded answer." "agents/refiner.md #978 recommended-option requirement"
  assert_contains "${refiner}" "This applies to every question kind, not only frontend/design questions." "agents/refiner.md #978 applies to all question kinds"
  assert_contains "${refiner}" "- <recommended option label> (recommended: <one-line rationale>) — <implication>" "agents/refiner.md #978 recommended-option format line"

  # AC1 (retention): the frontend propose-first bullet at :98 survives as an
  # instance of the general rule, not deleted.
  assert_contains "${refiner}" "**For frontend tickets — propose design directions instead of asking open-ended questions.**" "agents/refiner.md #978 frontend propose-first bullet retained"

  # AC2: option-less (open-ended) questions must lead with the refiner's
  # proposed answer, not a bare prompt.
  assert_contains "${refiner}" "Every open-ended question with no options MUST lead with the refiner's proposed answer, never a bare prompt." "agents/refiner.md #978 open-ended proposed-answer requirement"

  # AC4: entailment joins the forbidden-question list; entailed decisions
  # auto-adopt into `### Decisions` (never `### Assumptions (auto-adopted)`)
  # with a follows-from citation; an irreversible or security-posture
  # entailed decision is recorded with its derivation, never confirmed.
  assert_contains "${refiner}" "**Forbidden as entailed** — a question whose answer is already fixed by a previously recorded answer; asking it again only re-opens an already-settled decision." "agents/refiner.md #978 entailment forbidden category"
  assert_contains "${refiner}" "Auto-adopt an entailed decision into \`### Decisions\` with a \`follows from Q<n> (round <m>)\` citation — never into \`### Assumptions (auto-adopted)\`." "agents/refiner.md #978 entailed decision citation"
  assert_contains "${refiner}" "This holds for security-sensitive and irreversible decisions too: never ask the user to confirm or overrule an entailed decision." "agents/refiner.md entailed security decision never confirmed"
  assert_contains "${refiner}" "When it fixes a security posture or is otherwise irreversible, the entry also states its derivation so the decision stays reviewable on the ticket." "agents/refiner.md entailed security decision records its derivation"
  assert_not_contains "${refiner}" "ask a confirm/overrule question that states the entailed decision" "agents/refiner.md no entailed confirm/overrule question"
fi

# --- evidence-grounded sizing (refine evidence/sizing fix, PR 2 of 3) -------
#
# Why this exists: split-child sizing used to be a qualitative guess
# disconnected from the refiner's own Glob/Grep exploration. This pins the
# requirement that each child's ### Size cites a bounded enumeration of the
# files/components the refiner actually found, and that the parent's own
# ### Size Estimate reasoning is grounded the same way.

if [[ -n "${refiner}" ]]; then
  assert_contains "${refiner}" "grounded in a bounded enumeration of files/components affected by that child" "agents/refiner.md evidence-grounded child sizing requirement"
  assert_contains "${refiner}" "Ground the reasoning in the specific files/components found via Glob/Grep during exploration" "agents/refiner.md evidence-grounded parent Size Estimate requirement"
fi

# --- skills/refine/SKILL.md — sonnet orchestrator, delegation, one-question relay ---

require_doc skill "skills/refine/SKILL.md" || true
if [[ -n "${skill}" ]]; then
  # The skill orchestrates on sonnet; the stale turn-scoped opus pin is gone.
  # Scope the model assertions to the frontmatter block (between the leading
  # `---` fences) — the body legitimately *explains* the refiner agent's
  # `model: opus` pin, so a whole-file forbid would flag correct prose.
  skill_frontmatter="$(printf '%s' "${skill}" | awk 'NR==1 && $0=="---" {inFM=1; next} inFM && $0=="---" {exit} inFM {print}')"
  assert_contains "${skill_frontmatter}" "model: sonnet" "skills/refine/SKILL.md frontmatter"
  assert_not_contains "${skill_frontmatter}" "model: opus" "skills/refine/SKILL.md frontmatter"
  # Claude may receive a pasted command as chat. Both the slash command
  # and Claude's Skill tool must be able to start the same workflow.
  assert_contains "${skill_frontmatter}" "user-invocable: true" "direct /cenci:refine"
  if [[ "${skill_frontmatter}" =~ (^|$'\n')disable-model-invocation:[[:blank:]]*([^[:space:]]+) &&
        "${BASH_REMATCH[2]}" != false ]]; then
    fail "Claude must be able to invoke cenci:refine for a pasted request"
  fi
  assert_contains "${skill_frontmatter}" 'when_to_use: "Use only when the user explicitly asks to refine a specific ticket, including a pasted /cenci:refine command' "Claude refine trigger"
  assert_contains "${skill_frontmatter}" "Skip questions and bug reports about the command itself." "discussing refine does not start it"
  # Delegation to the refiner agent must be explicit, via the Task tool.
  assert_contains "${skill}" "Task" "skills/refine/SKILL.md"
  assert_contains "${skill}" "refiner" "skills/refine/SKILL.md"
  # The batched-round interaction contract — the exact sentence, not a
  # keyword (step 6's old "ONE question at a time" wording was ignored in
  # practice, since the refiner already drafts a whole round of up to 4
  # questions before seeing any answer — relaying them one at a time gained
  # nothing and just slowed the user down; AskUserQuestion supports up to 4
  # questions in a single call, matching the refiner's per-round cap exactly.
  # This pins the batched replacement, and pins the old one-at-a-time
  # sentence as forbidden so a regression back to it fails the test).
  assert_contains "${skill}" "Present the round's questions in a single \`AskUserQuestion\` call" "skills/refine/SKILL.md"
  assert_not_contains "${skill}" "Ask exactly ONE question per \`AskUserQuestion\` call" "skills/refine/SKILL.md"
  assert_not_contains "${skill}" "Never combine multiple refiner questions into a single \`AskUserQuestion\` call" "skills/refine/SKILL.md"
  # Context flows through the token-scoped verbatim bundle, and the bundle is
  # cleaned up with the run's other temp files.
  bundle_count="$(printf '%s' "${skill}" | grep -c -- "-bundle.md")"
  assert_contains "${skill}" '${TMPDIR:-/tmp}/cenci/issue-<number>-<token>-bundle.md' "skills/refine/SKILL.md"
  if [[ "${bundle_count}" -lt 2 ]]; then
    fail "skills/refine/SKILL.md: bundle file referenced fewer than 2 times (need creation + cleanup): ${bundle_count}"
  fi
  # Re-invocations carry Q&A history, never a re-pasted ticket.
  assert_contains "${skill}" "do not re-paste ticket" "skills/refine/SKILL.md"
fi

# --- skills/refine/codex.md — the Claude-only divergence is documented ---

require_doc codex "skills/refine/codex.md" || true
if [[ -n "${codex}" ]]; then
  assert_contains "${codex}" "refiner agent split is Claude-only" "skills/refine/codex.md"
fi

# --- #1273 — lean refinement policy (refinement.autonomy: "lean") ----------
#
# Why this exists: every refiner question used to cost the human a decision
# the planner would not have escalated. Lean mode narrows questions to four
# classes, one round, at most 3 questions plus any required cap-exempt
# question, and makes the SKILL (not the refiner) enforce that cap. Interactive
# refine must stay exactly as above. Marker wording is shared with
# refine-lean-contract.test.sh (cross-file literals) — each phrase sits on a
# single source line in the production prose (docs/shell-scripting-gotchas.md).
#
# The "retention" assertions (interactive sentences that already exist today)
# pass before the edit by design: they guard that the lean edit only adds and
# scopes, never rewrites, the interactive path (#979 restatement-site rule).

if [[ -n "${refiner}" ]]; then
  # Heading and gating sentence (planner.md ## Self-Answer Policy idiom).
  assert_contains "${refiner}" "## Lean Question Policy" "agents/refiner.md #1273 lean section heading"
  assert_contains "${refiner}" 'This section applies **only** when the bundle states `refinementAutonomy: lean`.' "agents/refiner.md #1273 lean gating sentence"
  assert_contains "${refiner}" 'Interactive mode uses `## Shared Question Policy` and `## Questions`' "agents/refiner.md #1273 interactive mode uses the shared question filter"

  # The four question classes (AC3).
  assert_contains "${refiner}" '**security-sensitive**' "agents/refiner.md #1273 class: security-sensitive"
  assert_contains "${refiner}" '**destructive or irreversible**' "agents/refiner.md #1273 class: destructive or irreversible"
  assert_contains "${refiner}" '**scope blowup (split)**' "agents/refiner.md #1273 class: scope blowup / split"
  assert_contains "${refiner}" '**product ambiguity with no recommendable option**' "agents/refiner.md #1273 class: product ambiguity"
  assert_contains "${refiner}" 'Recommendable means exactly one option is justifiable from the repo' "agents/refiner.md #1273 recommendable definition"

  # Non-class decisions are decided, not asked (AC3).
  assert_contains "${refiner}" 'Architecture trade-offs, resolvable contradictions, and recommendable product choices are settled instead of being asked' "agents/refiner.md #1273 decide-not-ask classes"
  assert_contains "${refiner}" 'decided: <answer> — <rationale> (alternative: <option label>)' "agents/refiner.md #1273 decided: entry format (shared with planner.md)"
  assert_contains "${refiner}" 'interactive mode never emits a `decided:` entry' "agents/refiner.md #1273 interactive never emits decided:"

  # Zero-question path (AC2).
  assert_contains "${refiner}" 'a ticket with only conventional decisions reaches the Confirmation Gate with zero questions asked' "agents/refiner.md #1273 zero-question path"

  # One round, at most 3 questions, exempt required questions (AC4).
  assert_contains "${refiner}" 'one question round and at most 3 questions' "agents/refiner.md #1273 one round and 3-question cap"
  assert_contains "${refiner}" '(required — cap-exempt)' "agents/refiner.md #1273 exempt tag"
  assert_contains "${refiner}" 'is always asked and never dropped, even when the 3-question cap is already full' "agents/refiner.md #1273 exempt question never dropped (anti-starvation)"

  # Class tags the skill sorts by (Q1 answer) and the overflow rank (AC6).
  assert_contains "${refiner}" 'Tag every non-exempt question with exactly one class tag: `(security)`, `(destructive)`, `(split)`, or `(product)`.' "agents/refiner.md #1273 class tags"
  assert_contains "${refiner}" 'ranks them security, destructive, split, product ambiguity' "agents/refiner.md #1273 overflow rank"
  assert_contains "${refiner}" '(over the cap: <class>)' "agents/refiner.md #1273 over-cap suffix on the decided entry"
  assert_contains "${refiner}" 'Not asked — over the lean question cap; decide it under the overflow rule.' "agents/refiner.md #1273 overflow sentinel answer"
  assert_contains "${refiner}" 'treat that question as withheld and decide it under the overflow rule' "agents/refiner.md #1273 sentinel handling"

  # Retention: interactive per-round cap survives, now scoped to interactive mode.
  assert_contains "${refiner}" "at most 4 questions per round" "agents/refiner.md #1273 retention of the interactive per-round cap"
  assert_contains "${refiner}" 'Interactive mode: at most 4 questions per round' "agents/refiner.md #1273 interactive per-round cap scoped to interactive mode"
fi

if [[ -n "${skill}" ]]; then
  # Step 6: interactive path labelled unchanged, lean relay added (AC5).
  assert_contains "${skill}" 'Interactive relay — unchanged' "skills/refine/SKILL.md #1273 step 6 interactive bullets labelled unchanged"
  assert_contains "${skill}" 'This skill enforces the lean cap itself and does not rely on the refiner to obey it.' "skills/refine/SKILL.md #1273 skill-side cap enforcement"
  assert_contains "${skill}" 'at most 3 non-exempt questions in round 1' "skills/refine/SKILL.md #1273 round 1 relays at most 3 non-exempt questions"
  assert_contains "${skill}" 'after round 1 only cap-exempt questions are relayed' "skills/refine/SKILL.md #1273 after round 1 only exempt questions"
  assert_contains "${skill}" 'stable-sort the non-exempt questions by class tag in this rank order: security, destructive, split, product ambiguity' "skills/refine/SKILL.md #1273 tag sort in rank order"
  assert_contains "${skill}" 'An untagged question ranks last and counts against the cap' "skills/refine/SKILL.md #1273 untagged ranks last"
  assert_contains "${skill}" 'Withheld questions are never relayed to the user' "skills/refine/SKILL.md #1273 withheld questions never relayed"
  assert_contains "${skill}" 'Not asked — over the lean question cap; decide it under the overflow rule.' "skills/refine/SKILL.md #1273 sentinel fed back to the refiner"
  assert_contains "${skill}" 'STOP with zero GitHub writes and report a lean-contract violation' "skills/refine/SKILL.md #1273 loop-guard STOP"
  assert_contains "${skill}" 'it never removes a required safety question, a configured confirmation, a STOP, or a fail-closed default' "skills/refine/SKILL.md #1273 precedence: lean never removes a safety gate"
  # Retention: the interactive batched-round sentences survive verbatim.
  assert_contains "${skill}" "Present the round's questions in a single \`AskUserQuestion\` call" "skills/refine/SKILL.md #1273 retention of the interactive batched call"
  assert_contains "${skill}" 'The refiner asks at most 4 questions per round and rounds continue until it returns `None.`.' "skills/refine/SKILL.md #1273 retention of the interactive round cap sentence"
fi

if [[ "${failures}" -gt 0 ]]; then
  echo "refiner-agent-contract.test.sh: ${failures} failure(s)." >&2
  exit 1
fi
echo "refiner-agent-contract.test.sh: all checks passed."
