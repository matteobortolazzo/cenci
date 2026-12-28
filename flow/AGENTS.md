# Project: flow

Claude Code plugin — Markdown skills, JSON config, shell hooks.
GitHub Issues for tracking. GitHub for code and PRs.

## Critical Rules
- ALWAYS read relevant `docs/` files when working in their topic area (e.g., `<repo-root>/docs/git-workflow.md` before commits/PRs).
- No secrets, credentials, API keys, PII, or stack traces in code or user-facing error responses.
- Interactive (Claude-only) skills must route every user question/confirmation through `AskUserQuestion` and never say a bare "ask the user"; cross-tool-portable skills use abstract wording instead (e.g., "the client's available user-input mechanism").
- One exception to the `AskUserQuestion` rule above, and it takes precedence: a Claude worker with a verified coordinator binding asks in plain text under `## Ask the coordinator` in `flow/skills/orchestrate/references/coordinate.md`; human-only choices stay menus.
- Shared temp files written by phases or agents must be uniquely scoped by worktree path, run ID, or session UUID — never a fixed path. See `docs/pipeline-safety.md`.
- Multi-phase pipeline safety: a mandatory-restart rule must document recovery/idempotency for every downstream step, and any safety rule reused on a new automated path must be re-evaluated for its new risk profile. See `docs/pipeline-safety.md`.
- Read `docs/shell-scripting-gotchas.md` before writing verification-critical shell commands, jq fallback chains, or grep-based contract tests. A fail-closed bugfix's own newly-introduced code is itself security-critical and needs the same review rigor as the bug it fixes (#812).
- Every flow-posted comment opens with a blockquoted cenci attribution banner; every flow-posted **issue** comment also carries a distinct `<!-- cenci-<kind> -->` marker on its own non-blockquoted line. See `docs/comment-attribution.md`.
- Changing a safety/restrictive rule in a procedural doc: state conflict precedence, update every restatement site, and define priority under capacity limits — see `docs/skill-authoring.md` (#979).

## Build & Test

- No build step (Markdown skills, JSON config, shell hooks).
- Tests + JSON validation: `bash scripts/run-checks.sh` (run from `flow/`) — the single entry point shared by CI's `flow-test` job and this repo's flow `gateCommand`.

## Reference Docs
CLI grammar, alias, env-var, and naming conventions: `<repo-root>/docs/cli-conventions.md`.
Git workflow (branching, commits, PRs, versioning, PR size): `<repo-root>/docs/git-workflow.md`.
On-demand topic docs live at `docs/`:
- `docs/board-labels.md` — the board lifecycle labels (color, description, applier) in one table, and the ensure-then-add procedure every skill that creates a label follows; read before adding or changing a label or a `gh label create` literal
- `docs/skill-authoring.md` — the three client surfaces (Claude Code `SKILL.md`, Codex `codex.md`, OpenCode `PORTABLE_SKILLS`) every skill change must reconcile before it is finished; writing skills that generate/regenerate files, especially with external-sourced values; and changing a safety/restrictive rule in a procedural doc (conflict precedence, every restatement site, priority under capacity limits, #979)
- `docs/model-escalation.md` — bounded Fable/Astra specialist triggers, dispatch, evidence validation, and failure handling; read before changing model escalation or its workflow call sites
- `docs/ticket-sizing.md` — the S/M/L ticket-size table (file/line bounds, lane size, the half-window context budget) mirrored from the Velka workflow docs, the four points where it is enforced (refine, planner Size Check, implementation lanes, PR size line), and when to split; read before touching any of those
- `docs/pipeline-safety.md` — restart/recovery, risk-profile re-evaluation, and shared-temp-file scoping rules for multi-phase pipelines
- `docs/shell-scripting-gotchas.md` — narrow shell/jq/grep pitfalls (CWD persistence, jq fallback semantics, contract-test markers)
- `docs/adapter-contract.md` — the 8-property behavioral-parity contract client adapters (Claude Code, Codex) must satisfy, and its enforcement points
- `docs/guard-guidance.md` — how Claude Code and Codex refresh guard guidance at startup, compaction and delegation, with native observations and client limitations
- `docs/orchestrate-turns.md` — Core turn verification, coordinator replies through Claude Code hooks, and the isolated transport smoke test
- `docs/guard-diagnostics.md` — redacted denials, canary receipts, local measurements and the labeled comparison of guard decisions
- `docs/codex-native-evidence.md` — the sanitized record of opt-in native Codex runs (`flow/codex/native-hooks.test.sh`, `flow/codex/native-workflows.test.sh`): hook launch/127 investigation, deny matrix, payload/hook/effective cwd table, the launch-failure finding, and the `ci-repair`/`babysit-attention` native-run results, and the Plan-mode self-check, new-process plan → apply handoff and goal-lifecycle (create, skip, complete) native-run results with the interactive Plan-mode record, and the guard canary result (`flow/codex/guard-canary.sh`, host and `cn xt`) with the pending `CODEX_THREAD_ID` session-cache rows; read before changing the relative-`apply_patch` resolution in the guards, the guard canary, the native `ci-repair`/`babysit-attention` procedures, the Plan-mode/handoff/goal procedures in `codex-runtime`, or `docs/codex.md`'s native-behavior claims
- `docs/followup-triage.md` — the `Followup` capture-queue invariant and the `/cenci:maintain backlog` consolidation (merge/batch/supersede) mechanics
- `docs/claude-instruction-files.md` — Claude Code's `CLAUDE.md` versus `AGENTS.md` loading: the tested version floor, default-mode suppression (including the `.worktrees/<slug>/` case), the user-scope `claude-md-and-agents-md` remedy, the opt-in fallback adapter, what `check.sh` does and does not verify, and the sanitized canary and configure-run evidence; read before changing configure's AGENTS.md-only output or compatibility notice, the migration script's `CLAUDE.md` handling, or `check.sh`'s `instruction-docs` check
- `docs/claude-bash-matcher-evidence.md` — the sanitized `claude -p` Bash-matcher probe record (tested version, procedure, S1–S7 semantics, final-template coverage and positive controls); read before changing `permissions.deny` or its gap prose
- `docs/comment-attribution.md` — the cenci attribution banner and `<!-- cenci-<kind> -->` marker convention every flow-posted comment follows, its `<kind>` registry, and why the marker must never be blockquoted

`.claude/rules/` is reserved for files explicitly `@`-imported by this AGENTS.md (auto-loaded at session start). It is not used today.
