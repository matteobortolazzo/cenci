# Codex configure procedure

Planning-request Plan-mode self-check first: before any other planning step, follow `codex-runtime`'s **Approved-plan handoff** (artifact `.plans/codex/configure-repo.md`, target `repo`).

Read `project-core` and `codex-runtime`. In Plan mode, inspect the repository and gather
configuration choices with Plan-mode questions. Produce a migration preview using
`"${PLUGIN_ROOT}/scripts/migrate-project-core.sh"`; do not apply it in Plan mode. After approval,
the persist step records the preview, the answers and the offered IDs in the approved-plan artifact,
and the user continues with `cenci run configure apply repo --agent codex`.
In `apply`, after `verify`, first run the guard canary preflight, `bash "${PLUGIN_ROOT}/codex/guard-canary.sh" plan`,
as `codex-runtime` describes; on any refusal stop with nothing changed, reporting the helper's text and any
`LEFTOVER:` path. The persist turn runs the same guard canary before it writes either the artifact or the checkpoint.
Only after `CANARY_STATUS=active`, in apply,
write `.cenci/config.json`, the `AGENTS.md` guidance files, `.claude/settings.json`,
`.codex/agents/*.toml`, and the legacy `.codex/config.toml` cleanup (its `[agents.<role>]` tables
removed, or the file deleted); preserve unknown keys and diff-gate substantive guidance.
Guidance is AGENTS.md-only by default: configure generates no `CLAUDE.md`, and a fallback adapter
exists only when the user opted in. Apply step 1 of `phases/guidance-settings.md`: an inert
`CLAUDE.md` or `.claude/CLAUDE.md` is removed without a prompt, a fallback-marked file and
`CLAUDE.local.md` are never touched, and a substantive file's merge preview and approval go through
a Plan-mode question, carried in the approved-plan artifact (a declined file stays byte-identical).
An inert file is removed only once the `AGENTS.md` beside it exists in the worktree, and a failing
`git -C <worktree-path> rm --quiet -- <path>` stops the run and reports the path. A `CLAUDE.md` or
`.claude/CLAUDE.md` that git does not track (untracked or gitignored) is reported as a suppressor in the
final report instead of being ignored. A non-zero exit from `migrate-project-core.sh`, in preview or apply,
stops the run: report its stderr verbatim, make no commit and remove nothing further.
A `skip: <project> (reason)` line from the script means that configured project was not migrated (an unsafe
or unresolvable path); report each such line in the final report. It does not stop the run.

The `docs` config field mirrors the `docs` schema paragraph in `references/config-schema.md` and, like `maintenance`, has no question.
Preserve the optional implementation controls of the `cenci` schema in `references/config-schema.md` on reconfiguration:
`cenci.compactImplementation` defaults to false (repository opt-in only),
`cenci.implementerConcurrency` defaults to `"parallel"`, and
`cenci.implementerMaxConcurrency` defaults to 2 and accepts positive integers.
The implement procedure applies that cap within dependency waves, further limited by
available worker slots; sequential mode still delegates each lane and keeps all gates.
Do not overwrite existing values with scaffold defaults or add a configure question.
`docs.policy` is an optional field that no configure prompt writes, and a configure re-run preserves it together with every unrelated key.
Plan-required and correctness documentation work always runs, while incidental documentation edits and lesson capture are what `minimal` suppresses.
Only the exact string `"minimal"` selects that policy; anything else, or no `docs` block, is the default. Do **not** add `docs` to the migration-removal list — it is a supported optional field, not a legacy one.

Deterministic detection is scripted, same as the Claude procedure: run `bash
"${PLUGIN_ROOT}/skills/configure/scripts/detect-project.sh" --plugin-root
"${PLUGIN_ROOT}"` from the repo root and consume its JSON (platform, container,
package manager, MCP/LSP/dind/Playwright triggers, plugin version) instead of
re-deriving them; fall back to the manual detection in the Claude procedure's phase
files (`phases/detection-and-delta.md` for platform and container,
`phases/mcp-lsp-ui-questions.md` for dependencies, LSP and dind,
`phases/runtime-ci-sandbox-questions.md` for the package manager) only when the
script cannot run. When writing `.cenci/config.json`, always stamp `configVersion`
with the resolved plugin version — the staleness advisories (Claude's SessionStart
hook and maintain's `config-version` check) rely on it to tell users when a
configure re-run would pick up new features.

Nested Docker (dind) is asked as its own independent Plan-mode question,
regardless of how the per-repo sandbox Dockerfile question was answered —
enabling or declining the Dockerfile never gates it. Default it to Yes when
`detection.dindDetected` is true (else No) on a first-ever run; on
reconfiguration, default to the existing `existingConfig.sandbox.dind` value
instead, so re-running configure never silently flips an already-made choice.

The Azure CLI (`sandbox.azure`) is asked the same way: its own independent
Plan-mode question, ungated by the other two. There is no detection behind it
— an Azure repo can be written in any language — so default it to No on a
first-ever run and to the existing `existingConfig.sandbox.azure` value on
reconfiguration. When Yes, the generated `.cenci/Dockerfile` must include
`sandbox/fragments/azure.dockerfile`, and unlike dind there is no monolith
fallback: a Yes here with a No to the Dockerfile question leaves the repo with
no `az` at all, which the user should be told. When Yes, also tell the user
that `sandbox.azure` only installs `az` and does not stage their host
`~/.azure` login: staging needs the host grant `sandboxAzure.repositories`
(a host-only key that configure never writes) and an image that provides the
Azure CLI, and then `cenci open` stages the login read-only and seeds it once
into the sandbox's home volume.

Produce the `sandbox` field the same way step 6 in `phases/write-config.md` does — by invoking
the shared, deterministic merge script rather than hand-merging the object,
so equivalent Dockerfile/dind/azure answers produce byte-equivalent `sandbox`
JSON for both clients:

```bash
bash "${PLUGIN_ROOT}/skills/configure/scripts/merge-sandbox-config.sh" \
  <path to existingConfig, or "-" piped from stdin when null> \
  --dockerfile <true|false, from the sandbox Dockerfile question> \
  --dind <true|false, from the nested Docker question> \
  --azure <true|false, from the Azure CLI question>
```

On success (exit 0), write its stdout as the new `.cenci/config.json` content
(after stamping `configVersion`). On any non-zero exit, do not use its
(possibly empty) stdout as the new config content — read stderr for the
cause. The script fails closed (exit 2) for several distinct reasons: `jq`
missing, an unreadable existing config, invalid existing JSON, a
missing/invalid `--dockerfile`/`--dind`/`--azure` value, or an
unknown argument. Every boolean flag is required — omitting one would default
it to false and silently delete an existing opt-in. If `jq` is genuinely
unavailable, fall back to the merge
outcomes documented in `phases/write-config.md` (its `sandbox` merge section)
and hand-construct the object from that table; for any other validation
failure, fix the inputs and retry the script rather than falling back. Never
construct the `sandbox` object by hand outside of that jq-unavailable
fallback.

Install missing native agents with `PLUGIN_ROOT=<plugin-root> sh
"${PLUGIN_ROOT}/codex/install-agents.sh" .`, only in the apply step. Generated roles inherit the
parent session's model and effort by default: the six normal role templates carry no `model` or
`model_reasoning_effort`, and `domain-specialist` keeps its pinned escalation model. Never overwrite
an existing agent file; the script skips it.

- **Override question (Plan mode).** For each role the install will newly create (its file does not
  exist yet), ask one Plan-mode question: inherit (the default) or a `<model>[:<effort>]` of the user's
  choosing. Roles that already have a file are never asked. This question has no ID in
  `question-keys.json`. The answers travel in the approved-plan artifact and its checkpoint like
  every other answer, and apply passes each non-inherit answer as a repeatable
  `--role-override <role>=<model>[:<effort>]`, in one install run. Before building the command,
  check that each user-typed `<model>[:<effort>]` matches `^[A-Za-z0-9._-]+(:[a-z]+)?$` (model
  `[A-Za-z0-9._-]+`, optional `:effort` `[a-z]+`). A value that does not match, in particular one
  containing `'`, `$`, backticks, spaces, quotes or newlines, is re-asked and nothing is run. Only a
  checked value is passed, as one single-quoted argument (`--role-override
  'implementer=<model>:<effort>'`); never build the command from an unchecked answer, because the
  agent's own shell would expand `$()` or backticks before the script sees it. The script validates
  the value again, refuses a malformed one with exit 2 before writing anything, and an override is
  applied to a newly created file only. If `install-agents.sh` exits 2 (a refusal; nothing was
  written), stop, report its refusal message, and re-ask the override question instead of continuing.
- **Migration of old pins.** In Plan mode, run `sh "${PLUGIN_ROOT}/codex/install-agents.sh" .
  --migrate-preview` (read-only) and show its `diff -u` output in the plan; it lists a role file
  only when its `model` and `model_reasoning_effort` exactly match a default that role's template
  once shipped, so a user-chosen pin or a file with no pin is never listed. Do not ask: a listed
  pin is a stale shipped default, so it is migrated to the latest (inherit). Carry the listed role
  names in the plan artifact. In apply, run
  `sh "${PLUGIN_ROOT}/codex/install-agents.sh" . --migrate-apply <role>...` for every listed
  role; it removes exactly those two lines and refuses (exit 2, nothing written) a role that is no
  longer eligible. On exit 2, stop and report the refusal message.
- **Validate.** Then run `bash "${PLUGIN_ROOT}/codex/validate-agent-roles.sh" .codex/agents`, in
  addition to the existing read-only `--strict-config` Codex smoke check. Exit 3 means Python 3.11+
  with `tomllib` is missing or unusable (the validator printed `found: unusable`): report that
  prerequisite, not an invalid role. Exit 1 means at least one failing finding: report those findings
  (they are drift in the role files) and do not claim success.
- **Legacy `.codex/config.toml` tables.** The script alone decides what is removable and what needs
  review; never classify or edit the file yourself. In Plan mode, run
  `sh "${PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --preview` (read-only) and show its output in
  the plan. When the preview has at least one `remove: [agents.<role>]` line, ask one Plan-mode
  question, "Remove the legacy tables (Recommended)" or "Keep unchanged", and carry the listed role
  names and the answer in the approved-plan artifact. With no `remove:` line, ask nothing. In apply,
  only after `CANARY_STATUS=active` and only after "Remove", check that each role name read from the
  artifact exactly equals one of `planner`, `implementer`, `critical-reviewer`,
  `acceptance-reviewer`, `context-gatherer`, `structure-analyzer` or `domain-specialist`; any other
  value stops the run with nothing executed. Then run
  `sh "${PLUGIN_ROOT}/codex/clean-legacy-config.sh" . --apply <role>...` once with exactly those
  roles. "Keep unchanged" skips `--apply`. On exit 2 (refused, nothing written), stop and report the
  script's message. On
  any non-zero exit other than 2: stop with no commit. Report each removed table, a deleted
  `.codex/config.toml` and every `review:` line in the final report (`phases/commit-pr.md`); a
  `review:` line never stops the run.
- **Truthful diagnostics.** An override stays unverified until a native Codex spawn confirms it,
  and the validator never checks model names. Nothing is substituted. If a spawn later fails because
  the configured model or effort is unavailable, the run stops and reports the role, the configured
  value and Codex's error. The built-in-worker fallback in `codex-runtime` covers missing roles and
  the exact unpinned legacy acceptance template only.

Fleet dispatch enrollment follows `### Fleet Dispatch Enrollment` in `phases/fleet-enrollment.md`.
In a sandbox print `host-only: run cenci autonomy setup on the host` and the split-client
example from that section. Skip all host onboarding probes and writes there. On the host
use `cenci autonomy status --json` and the same `scripts/onboarding-offer.jq` decision with the
explicit `--all` flag. On `offer`, collect the local choices through the available user-input
mechanism, including the independent planning and implementation clients from question 11.
Use Claude Code as the default base client. Host onboarding is checked independently on a delta run.
`--all` reopens both choices for enrolled checkouts. Carry the confirmed stage choices in the approved-plan artifact,
distinguishing Keep (no flag) from `inherit` (clear override).

During apply only, follow question 12 to pass the confirmed selections to `cenci autonomy setup`,
including `--plan-agent` and `--implement-agent` for explicit choices, or record an explicit decline
with `cenci autonomy setup --decline`. Recheck the container guard in the apply process before any
host onboarding command. If the current environment is a sandbox or host detection is inconclusive,
report the confirmed setup command for the user to run on the host. Keep local choices out of the
configure PR. A failed setup is reported and never recorded as configured.

Delta re-runs mirror the Claude procedure's `### Delta Resolution` section (in
`phases/detection-and-delta.md`). On a re-run
(an `existingConfig` exists, or a `migrationBase` merged from both `.cenci/config.json` and
`.claude/config.json`), run `bash
"${PLUGIN_ROOT}/skills/configure/scripts/resolve-delta.sh" <config-path>` as its own
command, and use its JSON line. A `migrationBase` is materialized to a slug-scoped scratch
file first, and that file is removed afterwards even when the resolver or a later overlay
fails. A legacy-only run (only `.claude/config.json`, no `.cenci/config.json`) is a full run
and never calls the resolver. Delta mode asks only the question IDs the resolver lists in `ask` and carries the rest,
so a carried answer skips only the prompt and its value still drives every generation
step. A leading `--all` in the user's request replays every question and ignores the ledger
(it never removes ledger entries); under `--all`, question 13 re-offers "Keep current (Recommended)" or a switch, question 14 re-offers "Keep current block(s) (Recommended)" or "Remove the block(s)", and question 15 re-offers "Keep current (Recommended)" or a switch.
If the resolver fails, it falls back to a full replay and says why. A resolver result whose
`ask` or `carried` is not a JSON array fails the same check
(`jq -e '(.ask | type) == "array" and (.carried | type) == "array"'`) and falls back the same way.
A fallback full replay is not an `--all` run: it does not re-offer a present `planning`,
`automerge` or `refinement` value, so a fallback never puts the destructive "Remove the block(s)" option in front of the user.

Sandbox flags for `merge-sandbox-config.sh` are derived per question ID on a delta run. Questions
9, 9b and 9c (`sandbox.enabled`, `sandbox.dind`, `sandbox.azure`) listed in the resolver's `carried`
are never asked, so the flag for a carried ID is derived from the existing `sandbox.*` value
(`true` when it is `true`, `false` only for an absent key), never a bare `false` that would delete
an opt-in; an ID listed in `ask` (for example `sandbox.dind` and `sandbox.azure` on a config that
predates them) uses the answer collected this run, so a just-answered Yes is written and consumed.
Generate or refresh the managed `.cenci/Dockerfile` whenever the effective `sandbox.enabled` is
`true`, carried or just answered. Select fragments exactly as the Claude procedure does, including
one `lsp-<server>` fragment for each `lspServers` entry set to `true` whose runtime fragment is also
selected (see the LSP rule under question 9 in `phases/runtime-ci-sandbox-questions.md`).

Every write stamps `configureOffered`: Codex stamps `configureOffered` with the same sorted, de-duplicated union as the Claude procedure,
recording only the questions actually put to the user and applied or explicitly declined. The question 13/14/15 overlays and
the ledger stamp use the exact programs the Claude procedure keeps between its
`cenci:configure-q13-switch`, `cenci:configure-q14-remove`, `cenci:configure-q15-switch` and
`cenci:configure-offered-ledger` markers: Codex uses the same marker-bounded jq programs as `phases/autonomy-settings.md`
(the `cenci:configure-offered-ledger` program from step 6 in `phases/write-config.md`),
and validates each overlay before the write: the `jq` call must exit 0 and the result must pass
`jq -e 'type == "object"'` (an empty output passes `jq empty`, so that alone is not a gate). When a question 13/14/15 overlay
falls back, its answer was not applied: the apply step tells the user (that the question will be asked
again on the next delta run only when its key is absent and its ID is not already in the existing ledger,
otherwise to re-run `/cenci:configure --all` to apply it), removes that question's ID
from the offered set before stamping the ledger, and reports only the overlay actually applied
(including the `## Review required — automerge policy removed` section). Historical `dispatchEnroll` entries are preserved.

On a delta run, Codex refreshes a valid marker-managed `.cenci/Dockerfile` without asking, and leaves a `.cenci/Dockerfile` with no markers or malformed markers untouched and reported;
`--all` restores the Overwrite/Skip/Show prompt. Board Config's
suggest-or-skip analyzer only reports on a delta run. Plan mode and the apply step split the work: the resolver runs read-only during `/plan`; the ledger, overlay and Dockerfile writes happen only in the apply step
(`cenci run configure apply repo --agent codex`). The offered IDs and the collected
answers (the resolver's `ask` and `carried`, the effective sandbox flags, and the question 11/13/14/15/16/17 answers and the independent fleet 18–20 choices)
travel in the approved-plan artifact; the apply step reads them from there and never re-derives
them from the resolver, whose result may differ by then.

When committing in the apply step, follow `phases/commit-pr.md` and `shell-rules` →
**Commit messages**. Use `git -C "<worktree-path>" commit -F "<message-file>"`.

The apply step's report carries the same obligations as the final report in `phases/commit-pr.md`: the
carried-through summary (question IDs and config key names, never values in the PR body, and saying
`--all` would re-open them), the Dockerfile report (the block diff for a refreshed block, or "left untouched"
for no or malformed markers), the lazyboards report including the notice when question 10 is carried but
`.lazyboards.yml` is missing (it is not regenerated; `--all` re-offers it), and a ledger-not-stamped
notice when the ledger overlay fell back, so this run's questions will be asked again. It also prints
the instruction-file compatibility notice from `phases/commit-pr.md`, with the `Claude Code >= <version>`
floor read from `${PLUGIN_ROOT}/docs/claude-instruction-files.md` (if it cannot be read, the rest of the report still prints and the notice is reported as omitted, with the reason, never a guessed version),
and names each declined substantive guidance file with the suppression trap and any `CLAUDE.local.md`
seen. A fallen-back
question 13/14/15 overlay is reported the same conditional way: asked
again on the next delta run only when the key is absent and the ID is not already in the existing ledger,
otherwise re-run `/cenci:configure --all`.

Autonomy Settings mirrors the Claude procedure's `### Autonomy Settings` section in `phases/autonomy-settings.md`: the procedure on a delta run asks
about `planning`, `automerge` and `refinement` only when absent and not already offered — an already-present value (top-level or,
for `automerge`, any `projects[]` entry) is reported verbatim and never re-prompted, narrowed,
or removed on a delta run, and `--all` re-offers all three with keep-or-change options. It defaults the planning and automerge offers to the conservative answer — `interactive` for planning,
no automerge block — while question 15 recommends `lean` and an absent `refinement` key still resolves to `interactive`. The automerge offer adds a size follow-up after "Scaffold a starter block for hand review": "`S` — 10 files / 400 lines (Recommended)" or "`M` — 30 files / 2,000 lines". The follow-up is never asked when the offer is skipped, `M` is the `cenci:automerge-scaffold-m` block merged over the template before any overlay, and a present `automerge` block is never offered the size question and never widened; the offer is never a field-by-field sub-wizard. Question 15 (`refinement`) mirrors question 13 with the options "Switch to `lean` (Recommended)" and "Keep `interactive`"; under `--all` with `refinement` present it offers "Keep current (Recommended)" or the switch to the other value, and any value other than the exact string `lean` is treated as `interactive`. Declining question 15 writes no `refinement` key. Refinement autonomy controls question selection only; confirmation and automerge grants use questions 16 and 17 independently. Because all three keys land in the apply
step's config write, never during `/plan`, Plan mode only gathers the answers and previews the
scaffold; the actual `.cenci/config.json` write happens in
`cenci run configure apply repo --agent codex`, same as every other field.

Independent controls mirror questions 16–17 in `phases/autonomy-settings.md` and 18–20 in `phases/fleet-enrollment.md` using the client's
available Plan-mode question mechanism. Preserve any hand-edited `refinement.contextBudget`
through every overlay, including `--all`. Never prompt for or insert it.
`refinement.confirmBeforeApply` defaults to
false: offer apply immediately (Recommended) or require confirmation. Record the
boolean in `confirmBeforeApplyAnswer`, preserving an explicit false. Invalid values
resolve to true with a notice. `refinement.automerge` defaults to off: offer off
(Recommended) or eligible. Record `refinementAutomergeAnswer`; malformed values
resolve to off with a notice. `eligible` grants only tickets passing refine's
eligibility checks, independently of `planning.autonomy` and `refinement.autonomy`.
Question selection never itself grants merging or changes confirmation.

Both leaves have independent stable question IDs in `question-keys.json`: an existing
`refinement` object or old `refinement` ledger entry never suppresses either leaf.
Delta runs offer absent/unoffered leaves; carried leaves are preserved, and `--all`
re-offers each with its current value first. Resolver-failure full runs carry present
leaves. Carry both collected answers and offered IDs in the approved-plan artifact.
After the Q13/14/15 overlays and before the ledger overlay, apply the exact
`cenci:configure-confirm-before-apply` and `cenci:configure-refinement-automerge`
marker-bounded jq programs from `phases/autonomy-settings.md`, with `--argjson confirmBeforeApply
<true|false>` and `--arg automerge <off|eligible>` respectively. Validate answer types
and allowed values first, then check exit 0 and the object gate after each overlay.
Apply based on answer presence, never truthiness or a jq `//` fallback that loses
false. Failed leaf overlays keep the previous candidate and remove only that leaf's
ID from the offered set; report the answer as not applied. The programs preserve
all siblings; off never removes the separate top-level/per-project risk policy.

Independently offer the keyless fleet question IDs `dispatch.planRefined`,
`automerge.enabled`, and `planning.attended` (keep current/On/Off). They never derive
answers from another control or write fleet fields into repo config. Use the existing
Fleet Dispatch Enrollment container guard. On the host, probe their states separately
with `cenci dispatch plan-refined status`, `cenci automerge status`, and
`cenci planning attended status --json`. Probe failure leaves state unknown and still
allows an explicit choice. Apply each on/off answer through its matching CLI command
only in the apply step: `cenci dispatch plan-refined on|off`, `cenci automerge on|off`,
`cenci planning attended on|off`. Never read/write the host config file directly.
Only successful CLI calls or explicit keep choices stamp their own ledger IDs;
on failure the setting may already have persisted before a later status query failed.
Report an unknown or potentially partially applied outcome, never unchanged, and add
no ID. Re-probe through the matching status command when possible and report only
what it verifies. In a sandbox, collect the desired
answers but run no fleet status or mutation calls; print concrete host on/off commands
for explicit choices and never claim deferred fleet choices were applied. Deferred
choices are not stamped. Report all independent choices' actual outcomes after apply.
