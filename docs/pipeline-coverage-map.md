# Pipeline coverage map

This document is the committed source of truth tying every acceptance
criterion in the `#661` idempotent-refine/autonomous-chain split and the
repository activation that enables the completed chain
(`#876`-`#886`, `#912`-`#916`) — and every runtime-behavior claim restated by
this split's reconciled docs — to a named, currently-existing test. It also
maps ticket `#1131`'s lean decide-and-notify acceptance criteria, and ticket
`#1691`'s evidence-only decisions and decisions reused from a parent or sibling
(acceptance criteria and edge cases), to their contract tests, so its scope is
not limited to the `#661` split. It is
enforced by a fail-closed sync check in `flow/scripts/run-checks.sh`
(the `--- 1.5. Coverage-map sync check ---` block), which runs as part of
both CI's `flow-test` job and this repo's flow `gateCommand`
(`docs/health-gates.md`).

## Token grammar

Every inline-code span (`` `...` ``) anywhere in this document is a token
the sync check parses:

- A token matching `^Test[A-Za-z0-9_]+$` is a **Go-test-name token** —
  checked against `func <name>(` in any `watch/**/*_test.go` file.
- A token ending in the suite-file suffix (and containing no `::`) is a
  **flow-suite-path token** — checked as an existing regular file, repo-root
  relative (e.g. `flow/tests/adversarial-chain.test.sh`).
- A token containing the suite-file suffix followed by a `::` separator is a
  **path-and-literal token** — the part before `::` is checked as an
  existing regular file, and the part after `::` (the literal) must appear
  verbatim, on a single physical source line, in that file, as in
  `flow/tests/adversarial-chain.test.sh::SCENARIO_COUNT=8` below. Every
  literal used in this document is an exact substring of an existing suite
  comment/variable, never a paraphrase, per
  `flow/docs/shell-scripting-gotchas.md`'s line-wrapping-safety rule.

The check fails closed on: a missing/unreadable map, zero tokens extracted
overall, zero Go-test tokens, or zero flow-suite tokens. It also runs a
**backward** (anti-rot) invariant scoped to the adversarial suites (every
`func Test*` in `watch/internal/dispatch/chain*_test.go` and both
`flow/tests/adversarial-chain.test.sh` /
`flow/tests/escalation-hardstop-matrix.test.sh` must appear somewhere in
this map), an **AC4** invariant (every suite named in
`## Adversarial suite bounds` must not appear in `run-checks.sh`'s
`EXCLUDE` allowlist), and a **registration** invariant (`flow-ci.yml`'s
`flow:` path filter must list this file's path and a `watch/**` test glob).

Map rot in the other direction (a non-adversarial test renamed without
updating this doc) is caught only by the forward check, on the next PR that
disturbs the row citing the renamed test — this is deliberate: a repo-wide
backward invariant over all 62 flow suites plus every watch package would
be noise, not signal.

## Acceptance-criterion coverage

### Split planning and implementation clients

The dispatch fixtures use simulated clients and GitHub, with the real dispatcher,
pipeline mechanics and merge evaluator. They do not prove an installed native
handoff. That acceptance remains tracked in [#1196](https://github.com/matteobortolazzo/cenci/issues/1196).

| Claim | Test |
|---|---|
| An enrolled repo can change or clear an override without changing mode, capacity or fleet switches. Sandbox setup only emits the host command. | `TestSetupStageOnlyUpdateAndClear` |
| Status exposes both clients and distinguishes PR-only from eligible-automerge independently of the pair. | `TestAutonomyStatusChecksActualDefaultAndLocalClaims`, `TestStageSelectionDoesNotOverrideLocalMergeMode` |
| Refined planning and answered-draft resume select Codex; Claude gets the exact saved plan. A grant is still required before existing merge checks. | `TestRunOnce_SplitClientsFreshPlanWithoutHumanAnswer`, `TestAutonomousChain_PositiveEndToEnd` |
| Stale split dispatch rechecks trust, execution state and exact authorization, and preserves a human hold. | `TestRunOnce_PlanningTrust_StaleReplanGate`, `TestRunOnce_SplitClientsKeepStaleHumanReviewHold`, `TestPipelinePlanCheck_DispatchReplanRequiresCurrentRelease` |
| Edits after authorization require fresh approval. | `TestAutonomousChain_ChangedPlanAfterApprovalNeedsFreshApproval` |
| The Claude and Codex configure procedures expose both host-only overrides. | `flow/tests/configure-dispatch-enrollment.test.sh` |

### #876 — idempotent child/design-ticket creation

| AC | Claim | Test |
|---|---|---|
| 1 | Timeout after GitHub accepts a POST is recovered without creating a duplicate. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC-7 (a):` |
| 2 | Crash after POST but before numeric-ID persistence is recovered by the exact creation marker. | `flow/skills/refine/scripts/ensure-issue.test.sh::crash between POST and number persistence recovers via the` |
| 3 | A known issue with a wrong title, body, labels, assignee, or milestone is repaired and reverified rather than recreated. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC-7 (c):` |
| 4 | Zero, one, and multiple marker-match cases have distinct outcomes; multiple matches fail closed. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC-7 (d):` |
| 5 | Retry after successful native-subissue linking does not relink incorrectly or create another child. | `flow/skills/refine/scripts/ensure-issue.test.sh::after the link failure must not create a second child.` |
| 6 | Restart after any creation/link/verification boundary resumes from durable checkpoint state. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC1 (#913): real process kill mid-` |
| 7 | Behavior-level tests exercise actual producer payloads and fake GitHub responses for accepted-then-timeout, malformed response, mismatch repair, duplicate marker, and partial-link failure. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC-7 (b):` |

### #877 — remote-confirmed lean autonomy grant

| AC | Claim | Test |
|---|---|---|
| 1 | Remote `lean` plus fleet grant and successful fetch authorizes planning; local-only `lean` does not. | `TestRunOnce_LeanRepoConfigPassesAutonomyGate` |
| 2 | Remote revocation to interactive is honored even when local main still contains lean after the last successful pass. | `TestProbeRepoAutonomy_RemoteRevokedToInteractive_LocalMainStillLean_DeniesAtRemoteRef` |
| 3 | Fetch failure holds planning/replanning distinctly and launches no process. | `TestRunOnce_FetchOutage_HoldsEveryPickupInThatRepo_OtherRepoStillDispatches` |
| 4 | Ordinary eligible implementation behavior under fetch failure is explicitly tested and documented: as of #1475 a failed fetch gates every pickup in that repo for the pass, ordinary `Planned` included, with its own retryable reason, while other repos still dispatch. | `TestDecideMainSyncGate_DefaultBranchStatesGateEveryPickupType` |
| 5 | Local-ahead main cannot supply the autonomy grant; remote config remains authoritative. | `TestProbeRepoAutonomy_LocalAheadUnpushedLean_CannotGrant_RemoteRefDenies` |
| 6 | Dry-run and real pass use the same fetched object and produce the same authorization/staleness decision. | `TestProbeRepoAutonomies_DryRunAndRealPassAgreeUsingSameFreshRef` |
| 7 | Mixed-fleet tests cover remote/local combinations, fetch outage, forced stale refs, malformed config, branch changes, and timeout. | `TestRunOnce_MixedFleet_RemoteLocalCombinationsAndFailureModes` |

### #878 — refinement's pre-write boundary (confirmation when enabled)

| AC | Claim | Test |
|---|---|---|
| 1 | No GitHub write occurs before proposal validation and manifest rendering; final confirmation is additionally required when enabled. | `flow/tests/refine-write-order.test.sh::Any prefix of the pre-gate command inventory: zero` |
| 2 | Declining leaves title, body, labels, assignees, milestone, and native subissues state-for-state unchanged. | `flow/tests/refine-write-order.test.sh::Decline: zero gh/git calls at all in the declined branch` |
| 3 | Passing the pre-write gate performs ownership claim and `Working` transition before subsequent writes. | `flow/tests/refine-write-order.test.sh::canonical section -- both docs carry it` |
| 4 | An ownership conflict at pre-write revalidation stops without editing the proposal/body or creating children. | `flow/tests/refine-write-order.test.sh::re-verify exclusive ownership` |
| 5 | Parent metadata drift affecting automation/browser/visual authorization stops for a fresh refinement run; cosmetic inherited-label drift is handled explicitly and tested. | `flow/tests/refine-write-order.test.sh::require a fresh refinement run` |
| 6 | Claude and Codex procedures describe one non-contradictory mutation boundary. | `flow/tests/refine-write-order.test.sh::refine/codex.md Write order parity block` |
| 7 | Behavioral tests assert the exact write order and prove zero writes for optional-review decline and pre-gate interruption. | `flow/tests/refine-write-order.test.sh::Non-vacuity self-test: a deliberately broken COPY of the declined-branch` |

### Independent refinement controls

These suites execute the policy resolver, configure delta resolver and configuration
overlays. Markdown assertions pin the instructions for both clients; they do not
claim to execute a live agent's questionnaire or GitHub mutations.

| Claim | Test |
|---|---|
| Missing controls skip final review and withhold automerge; explicit controls are independent of planning and question autonomy. | `flow/tests/refine-independent-policy.test.sh::All combinations are independent` |
| Invalid control values and unreadable/malformed configuration are handled explicitly. | `flow/tests/refine-independent-policy.test.sh::for invalid in` |
| Existing refinement objects and old ledger entries cannot hide the new configure questions. | `flow/tests/configure-independent-controls.test.sh::legacy parent keys/ledger must not suppress new leaf questions` |
| Selected false/off values persist while preserving sibling settings and the merge risk policy. | `flow/tests/configure-independent-controls.test.sh::independent leaves preserve siblings and explicit false` |
| Delta carries answered controls and `--all` reopens the independent choices. | `flow/tests/configure-independent-controls.test.sh::--all reopens every independent control` |

### #879 — parent-audit close/hold retry idempotency

| AC | Claim | Test |
|---|---|---|
| 1 | `close -> hold` retry removes every effective parent-closing reference before push/recovery continues. | `flow/tests/parent-close-reconcile.test.sh::Scenario 1: close -> hold` |
| 2 | `hold -> close` retry adds and verifies the parent-closing reference. | `flow/tests/parent-close-reconcile.test.sh::Scenario 2: hold -> close` |
| 3 | Unchanged verdict retries remain idempotent and do not create empty commits or duplicate PRs. | `flow/tests/parent-close-reconcile.test.sh::Scenario 3: unchanged verdict, both directions` |
| 4 | A newly added/open sibling forces `hold` even when plan front matter says `isLastChild: true`. | `flow/tests/parent-close-reconcile.test.sh::the shape that forces hold even when isLastChild is true` |
| 5 | An unreadable audit, commit message, PR body, or GitHub closing-reference read fails closed. | `flow/tests/parent-close-reconcile.test.sh::Failure injection: an unreadable closing-refs read must be` |
| 6 | Tests cover failures after commit, push, PR creation, label transition, and parent cascade for both verdict directions. | `flow/tests/parent-close-reconcile.test.sh::Scenario 6: failure-after-X re-entry converges, no duplicates` |

### #880 — escalation/resume crash recovery

| AC | Claim | Test |
|---|---|---|
| 1 | Re-escalation persists and verifies its nonce before any comment POST. | `flow/tests/resume-abort-contract.test.sh::persist-nonce precedes the POST literal, which precedes the` |
| 2 | Crash after nonce persistence, POST acceptance, readback, comment-ID persistence, label mutation, planner delegation, candidate-plan assembly, and final replacement is recoverable without duplicate active anchors. | `flow/tests/resume-abort-contract.test.sh::bidirectional one-to-one coverage: every` |
| 3 | Every hard stop after `Working` immediately restores `Input Needed` and a valid awaiting-input draft before stopping. | `flow/tests/resume-abort-contract.test.sh::## Restore Awaiting-Input State` |
| 4 | A malformed candidate final plan cannot destroy or replace the last valid awaiting-input draft. | `flow/tests/resume-abort-contract.test.sh::Candidate-plan path: assembled and validated before ever replacing the` |
| 5 | The exact stored comment ID and nonce remain the only active anchor; replies to orphan/old anchors never resume planning. | `flow/tests/resume-abort-contract.test.sh::Repair Escalation Anchor case (iii): mint+persist a fresh nonce, so` |
| 6 | Fresh resumes avoid re-exploration; stale/unknown resumes re-plan with human answers fixed. | `TestResumeCrossLane_UnknownStaleRuleStatedInPhase1PlanMatchesDraftFreshnessValues` |
| 7 | Cross-lane behavioral tests use the real producer front matter/comment payload and the real dispatch consumer parser. | `TestResumeCrossLane_ProducerTemplateThroughRealClassifyComments` |

### #881 — open-PR pagination completeness gate

| AC | Claim | Test |
|---|---|---|
| 1 | A linked PR beyond the first 200 open PRs still blocks duplicate dispatch. | `TestOpenPRInventory_LinkedPRBeyondFirstPageBound_StillDetected` |
| 2 | Pagination truncation, cap exhaustion, malformed page, timeout, and mid-pagination failure gate with distinct reasons. | `TestOpenPRInventory_CapExhaustion_PageBoundReachedWithHasNextPageTrue` |
| 3 | Empty and small complete inventories preserve current eligible behavior. | `TestOpenPRInventory_EmptyInventory_OneCallComplete` |
| 4 | Multiple PRs closing one issue and one PR closing multiple issues are mapped correctly. | `TestOpenPRInventory_MultiMapping_SplitAcrossPageBoundary` |
| 5 | Dry-run and real pass render/consume the same decision. | `TestRunOnce_DryRunAndRealPassProduceIdenticalOpenPRGateReason` |
| 6 | Tests assert bounded call counts and prove no implementation/planning process is spawned on incomplete inventory. | `TestApplyDispatchOrdinaryPlannedPickup_IncompleteOpenPRInventory_NeverSpawnsOrClaims` |

### #882 — write-permission-gated resume authorization

| AC | Claim | Test |
|---|---|---|
| 1 | Current `push`, `maintain`, and `admin` users can answer and resume. | `TestFetchWritePermission_GrantedForAdminAndWrite` |
| 2 | Organization members without repository write permission cannot resume. | `TestFetchWritePermission_DeniedForReadTriageNone` |
| 3 | Read/triage collaborators, former collaborators, outside commenters, bots, and apps cannot resume. | `TestClassifyComments_AllCandidatesDenied_Unauthorized` |
| 4 | Permission revocation between comments/passes is honored on the next probe. | `TestResolveAnswerProbes_PermissionCacheDoesNotPersistAcrossPasses` |
| 5 | Permission API error, timeout, truncation, malformed JSON, missing field, and future unknown values fail closed with distinct bounded reasons. | `TestFetchWritePermission_UnknownValueForFutureString` |
| 6 | Manual and automatic resume use the same producer payload and authorization contract. | `TestResumeCrossLane_ProducerTemplateThroughRealClassifyComments` |
| 7 | Tests prove no label mutation or process launch occurs for every unauthorized/unknown path. | `TestApplyDispatchResumeUnauthorizedProbe_NeverSpawnsOrClaims` |

### #883 — reconciliation state crash-durability

| AC | Claim | Test |
|---|---|---|
| 1 | A crash during save leaves either the previous complete state or the new complete state, never truncated final JSON. | `TestStateStoreSaveInjectedWriteFailureLeavesPreviousStateIntact` |
| 2 | Missing state initializes cleanly; unreadable, malformed, unknown-schema, or integrity-invalid state stops all GitHub recovery mutations. | `TestApplyReconcileAbortsOnSentinelLoadErrorZeroMutatorCalls` |
| 3 | A load failure is not overwritten by a later save in the same pass. | `TestApplyReconcileAbortsOnSentinelLoadErrorZeroSaveCalls` |
| 4 | Observation timestamps and apply-failure counters survive restart exactly. | `TestStateStoreSaveThenLoadRoundTripPreservesObservationsAndApplyFailures` |
| 5 | Temp files are scoped, permissioned, and cleaned/recovered without following unsafe symlinks. | `TestStateStoreSaveDoesNotFollowPlantedSymlinkAtLegacyTempName` |
| 6 | Tests inject partial write, fsync, rename, permission, decode, and migration failures and assert zero mutator calls on every unsafe path. | `TestStateStoreSaveInjectedSyncFailureLeavesPreviousStateIntact` |

### #884 — plan-inventory fail-closed ambiguity handling

| AC | Claim | Test |
|---|---|---|
| 1 | Missing `.plans` and an existing empty `.plans` directory are verified absence; unreadable directory is a distinct hold. | `TestRead_MissingPlansDir_ReturnsAbsent` |
| 2 | Filename/front-matter ticket mismatch is held and reported without dispatch. | `TestSelect_FilenameFrontMatterMismatch_BothKeysHeldWithSameReason` |
| 3 | Two or more healthy plans claiming one ticket are held as ambiguous regardless of sort order. | `TestSelect_TwoHealthyDuplicateClaims_AmbiguousRegardlessOfSortOrder` |
| 4 | Broken-plus-healthy duplicates do not silently become healthy; the full inventory verdict is explicit. | `TestSelect_BrokenPlusHealthyDuplicate_HealthyFirst_AmbiguousNeverHealthy` |
| 5 | Manual `plan-check`, dispatch, resume probing, and reconciliation select the same plan or the same failure reason. | `TestParity_IdentityMismatch_BothSidesHoldSameFailureClass` |
| 6 | Permission errors, partial writes, symlink/path anomalies, duplicate files, malformed front matter, and staleness failures have explicit behavior tests. | `TestRead_SymlinkEntry_ClassifiesPathAnomaly_NeverRead` |
| 7 | Only proven complete absence can launch a `Refined` planning pickup. | `TestSelect_IncompleteInventory_AlwaysBroken` |

### #885 — final-evaluation feedback-state re-read

| AC | Claim | Test |
|---|---|---|
| 1 | Resolved-then-reopened inline threads hold the final merge and return to pending. | `TestClassifyFeedbackReopensAddressedCommentKey` |
| 2 | Reopened threads are detected even when their comment ID already exists in `AddressedKeys`. | `TestReconcileFeedbackGraphQLGateWidenedToAddressedCommentKeys` |
| 3 | The final pre-merge evaluation rereads authoritative thread state rather than carrying the first-pass verdict. | `TestTickPreMergeRecheckRevalidatesFeedbackReopenedSinceFirstPass` |
| 4 | Same-timestamp `APPROVED`/`CHANGES_REQUESTED` sequences select the higher review ID regardless of response ordering. | `TestLatestEffectiveReviewSameTimestampTieBreakHigherIDWins` |
| 5 | Mixed reopened, resolved, new, deleted, and unknown feedback states fail closed correctly. | `TestClassifyFeedbackMixedState` |
| 6 | Supervisor restart preserves correct resolution-episode and launch-dedup behavior. | `TestTickAfterSchema2RestartDoesNotRelaunchAlreadyLaunchedReopen` |
| 7 | Exact tests prove no merge command is issued for every reopened/unknown/truncated path. | `TestTickPreMergeRecheckHoldsOnTruncatedThreadRead` |

### #886 — merge-command evidence supervisor

| AC | Claim | Test |
|---|---|---|
| 1 | Non-check `gh` commands with nonzero exit and valid JSON fail closed. | `TestExecGh_NonzeroExitReturnsGhExitError` |
| 2 | `gh pr checks` accepts only the documented pending exit with complete valid JSON; other failures remain errors. | `TestClassifyGhFailure_PrecedenceMatrix` |
| 3 | Nonzero merge exit followed by `MERGED` records confirmed success and allows normal lifecycle reconciliation. | `TestTickAutomergeMergeNonzeroExitButRefetchConfirmsMerged` |
| 4 | Any merge attempt followed by unreadable or readable non-merged state never records success. | `TestTickAutomergeMergeNonzeroExitThenRefetchUnreadableNeverSucceeds` |
| 5 | An enabled-to-disabled fleet switch change between evaluations prevents the merge command. | `TestTickAutomergeRecheckKillSwitchHoldsMatrix` |
| 6 | Missing/malformed/unreadable final kill-switch config holds distinctly. | `TestTickAutomergeRecheckKillSwitchExplicitDisableRendersEnabledNo` |
| 7 | Timeout, cancellation, truncation, and stderr/stdout separation tests prove the supervisor cannot hang or silently accept partial evidence. | `TestExecuteMerge_RealTimeoutOnMergeCallClassifiesFailureClassTimeout` |

### #912 — golden fixture and adversarial-chain orchestration (1/5 of the split)

| AC | Claim | Test |
|---|---|---|
| 1 | A committed golden fixture encodes the post-refinement issue graph, and the flow driver and the watch chain suite each assert against it independently. | `TestGoldenGraph_SchemaInvariants` |
| 2 | `flow/tests/adversarial-chain/lib.sh` orchestrates the existing extractors/oracles as stage drivers, producing one ordered recorded `gh`/`git` stream across refine to escalation/resume to parent-close. | `flow/tests/adversarial-chain.test.sh::AC2: one ordered recorded gh/git stream spans refine ->` |
| 3 | Declined refinement with final review enabled and every pre-gate interruption produce zero write-classified commands in the recorded stream. | `flow/tests/adversarial-chain.test.sh::AC3: declined refinement and every pre-confirmation` |
| 4 | Parent-audit `close -> hold` and `hold -> close` retries reconcile commit message, PR body, and GitHub closing references, and an open sibling forces hold. | `flow/tests/adversarial-chain.test.sh::AC4: parent-audit close<->hold retries reconcile commit` |

### #913 — `ensure-issue.sh` real-process crash injection (2/5 of the split)

| AC | Claim | Test |
|---|---|---|
| 1 | `ensure-issue.sh` is crash-tested by real process kill between subcommands against the real on-disk checkpoint. | `flow/skills/refine/scripts/ensure-issue.test.sh::AC1 (#913): real process kill mid-` |
| 2 | Every `HS-*` row in `phase-1-plan.md` implementing one of the seven named boundary kinds is exercised across all three sections by truncate-and-re-enter replay. | `flow/tests/resume-abort-contract.test.sh::Strengthened bidirectional check: verifying an HS-* ID token appears` |

### #914 — watch chain suite full positive scenario (3/5 of the split)

| AC | Claim | Test |
|---|---|---|
| 1 | The watch chain suite runs the full positive scenario against real production code with fake external boundaries only. | `TestAutonomousChain_PositiveEndToEnd` |
| 2 | Restart/reload is exercised for every persisted state type; authorization, retry budgets, and active identities survive unchanged. | `TestAutonomousChain_ReconcileStateSurvivesReExec` |
| 3 | The chain fake models ambiguous success, truncation, timeout, pagination, and state change between first and final evaluation, with a fixed scenario count. | `TestChainFake_ScenarioInventoryIsFixed` |

### #915 — dispatch-boundary and babysit-boundary negative variants (4/5 and 5/5 of the split)

| AC | Claim | Test |
|---|---|---|
| 1 | Variants (1), (2), (3), and (5) — the babysit evaluation-boundary group — each have their own named test. | `TestAutonomousChain_ResolvedFeedbackReopenedBetweenEvaluationsHoldsTheMerge` |
| 2 | Variant (4) is proven by two named tests, including a companion test in `package babysit` producing a genuine timeout classification through the real `execGh`. | `TestExecuteMerge_RealTimeoutOnMergeCallClassifiesFailureClassTimeout` |
| 3 | Variants (6), (7), and (8) each have their own named test per distinct stop reason. | `TestAutonomousChain_UnreadablePlanDirectoryHoldsEveryTicketInTheRepo` |
| 4 | Variants (9) and (10) each have their own named test per distinct stop reason. | `TestAutonomousChain_CorruptReconcileStateHoldsWithoutMutatingOrOverwriting` |
| 5 | Any new fault-injection capability is expressed on the existing mechanism, and `chainAmbiguityScenarios`/`chainScenarioCount` are updated so the scenario-inventory test stays green. | `TestChainFake_ScenarioInventoryIsFixed` |
| 6 | `make test` in `watch/` passes with the complete negative-variant suite present, and each variant's named test carries a doc comment recording the facts this coverage map must cite. | `TestAutonomousChain_MergeAcceptedButClientSeesFailureIsSettledByPostMergeRefetch` |

### #916 — coverage map, doc reconciliation, and the #887 split close (5/5 of the split)

| AC | Claim | Test |
|---|---|---|
| 1 | A committed coverage-map doc maps every acceptance criterion in `#876`-`#886`/`#912`-`#916` and every reconciled runtime-behavior claim to a named test; unmapped ACs are explicit followup rows. | `flow/scripts/run-checks.test.sh::Case 17: Happy path -- a well-formed fixture (valid map, all tokens` |
| 2 | A single bash check in `run-checks.sh` scans flow and watch test sources and fails on a mapped AC/doc claim naming no existing test or a disappeared test; the map path and `watch/**` test globs are registered in `flow-ci.yml`'s `flow` path filter. | `flow/scripts/run-checks.test.sh::Case 9: Missing coverage map file.` |
| 3 | `watch/README.md`, `docs/orchestration.md`, `flow/docs/pipeline-safety.md`, `.cenci/config.json` examples, and the lifecycle-label descriptions state the final authority model. | `TestProbeRepoAutonomy_RemoteRevokedToInteractive_LocalMainStillLean_DeniesAtRemoteRef`, `TestFetchWritePermission_GrantedForAdminAndWrite`, `flow/tests/refine-write-order.test.sh::re-verify exclusive ownership`, `TestTickAutomergeSquashOnlyHoldsOnNonSquashPolicy` |
| 4 | The coverage map records each adversarial suite's bounded scenario count and runtime ceiling, and no adversarial suite appears in `run-checks.sh`'s `EXCLUDE` allowlist. | `flow/scripts/run-checks.test.sh::Case 15: An adversarial suite injected into EXCLUDE in the fixture's` |
| 5 | A final verification run passes `bash scripts/run-checks.sh` in `flow/` and complete `make test` in `watch/` together. | `flow/scripts/run-checks.test.sh`, `TestChainFake_ScenarioInventoryIsFixed` |
| 6 | `#887` is closed by this child's PR after every sibling closes and the parent-close audit is current; the PR description explicitly flags `#661` as requiring manual/follow-up closure. | none — procedural close-audit criterion, not test-observable; see Followups |

### #661 — repository activation

| AC | Claim | Test |
|---|---|---|
| 1 | This repository states its planning autonomy explicitly (one of the two documented values) while missing or malformed authorization remains fail-closed in the runtime implemented by the split. | `flow/tests/repo-activation-config.test.sh`, `TestRunOnce_LeanRepoConfigPassesAutonomyGate` |
| 2 | Flow, watch, and sandbox each have positive bounded squash policies, while root-owned files remain ineligible without a top-level policy. | `flow/tests/repo-activation-config.test.sh`, `TestRepositoryAutomergePolicyDogfood` |
| 3 | Representative control-plane, runtime, and supply-chain paths are protected through the production matcher; representative docs and tests remain eligible. | `TestRepositoryAutomergePolicyDogfood` |
| 4 | Config-only changes trigger both the authored-config contract and the production policy-resolver dogfood test in CI. | `flow/tests/repo-activation-config.test.sh` |

### #1131 — lean decide-and-notify

| AC | Claim | Test |
|---|---|---|
| 1 | In lean ticket mode, a plan whose only open questions are decidable contradiction or product-ambiguity questions self-approves through the Lean Approval Path with no `Input Needed` label, draft, or escalation comment. | `flow/tests/lean-planning-contract.test.sh::must route a decisions-only run through the Lean Approval Path with no Input Needed (AC1)` |
| 2 | Each decided question is a `decided:` entry in `## Auto-Adopted Answers` and `## Q&A from Planning`, distinct from the `auto-adopted:` form. | `flow/tests/lean-planning-contract.test.sh::decided: <answer> — <rationale> (alternative: <option label>)`, `flow/tests/lean-planning-contract.test.sh::must carry decided: entries into ## Q&A from Planning verbatim (AC2)` |
| 3 | Phase 1 posts exactly one bannered `<!-- cenci-decision -->` comment per run that made decisions, listing each question, chosen option and alternative; the `decision` kind is registered. | `flow/tests/lean-planning-contract.test.sh::must carry <!-- cenci-decision --> on its own non-blockquoted line (AC3)`, `flow/tests/lean-planning-contract.test.sh::must post exactly one comment per run that made decisions (AC3)`, `flow/tests/lean-planning-contract.test.sh::registry must add the decision kind row pointing at phase-1-plan.md's ## Decision Comment (AC3)` |
| 4 | The decision comment is posted before `cenci pipeline plan <id>` and the label call at all three call sites, and its body uses repo-relative paths or identifiers only. | `flow/tests/lean-planning-contract.test.sh::the decision comment must be posted before the cenci pipeline plan <id> call of step 5 (AC4)`, `flow/tests/lean-planning-contract.test.sh::the decision comment must be posted before the cenci pipeline plan <id> call (AC4)`, `flow/tests/lean-planning-contract.test.sh::the decision comment must be posted before the cenci pipeline plan <id> call of step 7 (AC4)`, `flow/tests/lean-planning-contract.test.sh::must restrict the body to repo-relative paths or identifiers (AC4 secrecy)` |
| 5 | Phase 9 lists every `decided:` entry under a section stating a PR comment overrules a decision, and lists nothing when there are none. | `flow/tests/lean-planning-contract.test.sh::## Planner Decisions must state that a PR comment overrules a decision (AC5)`, `flow/tests/lean-planning-contract.test.sh::must omit ## Planner Decisions entirely when there is no decided: entry (AC5)` |
| 6 | Security-sensitive and destructive or irreversible escalation bullets remain pinned byte-for-byte. Scope blowup preserves hard stops for ineligible overruns; an eligible unchanged original-M correction within L requires root-owned explicit human acceptance and cannot be approved by the planner. | `flow/tests/lean-planning-contract.test.sh::the security-sensitive escalation bullet must carry the #1621 exemption and floor wording after its unchanged #1199 text`, `flow/tests/lean-planning-contract.test.sh::the destructive-or-irreversible escalation bullet must stay byte-for-byte unchanged (#1199)`, `flow/tests/lean-planning-contract.test.sh::the scope-blowup stop-class bullet must preserve hard stops and explicit corrected-size acceptance` |
| 7 | A contradiction that makes an acceptance criterion unsatisfiable, or whose resolution would change its literal text, still stops. | `flow/tests/lean-planning-contract.test.sh::must still stop a contradiction that makes an acceptance criterion unsatisfiable or changes its literal text (AC7)` |
| 8 | A decide-class question with no repo-justifiable recommendation still stops; the policy defines the bar with one decide example and one stop example. | `flow/tests/lean-planning-contract.test.sh::must define the recommendable bar: exactly one option, rationale cited by repo-relative path or identifier (AC8)`, `flow/tests/lean-planning-contract.test.sh::Decide example (d) must show the decision being recorded as a decided: entry, not asked`, `flow/tests/lean-planning-contract.test.sh::Stop example (f) must be a question with no repo-justifiable recommendation` |
| 9 | With a stop-class question in the run, decide-class questions are asked alongside it, stop-class first, under the 6-question cap; overflow stays decided and recorded. | `flow/tests/lean-planning-contract.test.sh::must ask the decide-class questions alongside a stop-class question instead of deciding them (AC9)`, `flow/tests/lean-planning-contract.test.sh::must keep the cap priority: confirm/overrule first, then stop-class, then decide-class (AC9, #979 anti-starvation)`, `flow/tests/lean-planning-contract.test.sh::must keep decide-class overflow decided and recorded (AC9)` |
| 10 | Plan front matter carries `approval: lean-decided` whenever the plan has a `decided:` entry, replacing `lean` on the Lean Approval Path and `lean-resumed` on Resume From Draft. | `flow/tests/lean-planning-contract.test.sh::step 2 must write approval: lean-decided instead of lean when there is at least one decision (AC10)`, `flow/tests/lean-planning-contract.test.sh::step 6 must write approval: lean-decided instead of lean-resumed when there is a decision (AC10)` |
| 11 | A `lean-decided` plan's plan comment uses a third banner form naming the planner decisions, and all three banner forms are documented. | `flow/tests/plan-approval-provenance.test.sh::the planner-decisions banner variant must be present`, `flow/tests/plan-approval-provenance.test.sh::the attribution registry must explain why plan-comment has three forms` |
| 12 | `lean-decided` plans stay healthy (`resume`) through the real `CheckPlan`. | `TestCheckPlan_ApprovalKeyPresent_StillHealthy` |
| 13 | Attended sessions use shared question filtering, record supported resolutions as `auto-adopted:`, and ask remaining questions in-session via `AskUserQuestion`; human approval provenance stays unchanged (supersedes the original ask-all AC13). | `flow/tests/attended-autonomy-contract.test.sh::must keep attended resolutions auto-adopted and unresolved questions in-session`, `flow/tests/attended-autonomy-contract.test.sh::must share question filtering with attended and interactive delegations` |
| 14 | Interactive mode now shares grounded self-answering, but never emits a `decided:` entry or gains autonomous approval; the Trivial Fast Path is unchanged. | `flow/tests/lean-planning-contract.test.sh::interactive-mode clause must say interactive mode never emits a decided: entry (AC14)`, `flow/tests/lean-planning-contract.test.sh::must turn a decided: entry under interactive autonomy into a question (AC14 backstop)`, `flow/tests/lean-planning-contract.test.sh::Lean Approval Path entry conditions must state Trivial Fast Path precedence` |
| 15 | `docs/autonomous-loop.md` and `flow/skills/implement/SKILL.md` (session shapes 2, 3, 4) describe decide-and-notify, the PR-comment overrule channel, and `lean-decided`. | `flow/tests/lean-planning-contract.test.sh::Input Needed off-ramp must name the three stop classes (AC15)`, `flow/tests/lean-planning-contract.test.sh::approval values paragraph must add lean-decided (AC15)`, `flow/tests/lean-planning-contract.test.sh::Planning refuses to guess must replace the five-named-classes bullet with the three stop classes (AC15)`, `flow/tests/lean-planning-contract.test.sh::session shape 2 must say a decided-only plan self-approves as lean-decided with one decision comment (AC15)`, `flow/tests/lean-planning-contract.test.sh::session shape 3 must say only stop-class questions escalate (AC15)`, `flow/tests/lean-planning-contract.test.sh::session shape 4 must say a planner decision never replaces the Split Gate or scope blowup (AC15)` |
| 16 | This coverage map gains a #1131 section mapping each criterion to its named test; the sync check fails closed on any token that stops resolving. | `flow/scripts/run-checks.test.sh::Case 17: Happy path -- a well-formed fixture (valid map, all tokens` |
| 17 | Contract tests cover the class split, the decided-entry format, the decision comment, the approval value, and the attended behavior; `run-checks.sh` and `go test ./...` pass. | `flow/tests/lean-planning-contract.test.sh`, `flow/tests/plan-approval-provenance.test.sh`, `flow/tests/attended-autonomy-contract.test.sh`, `TestCheckPlan_ApprovalKeyPresent_StillHealthy` |

### #1464 — unattended admission: plan-review hold, continuous dry-run, session eligibility, escalation recovery

The chain tests below drive real plan persistence (`pipeline.Run` with
`--authorization`), the real label transitions, the real
`cenci dispatch approve` engine and real `RunOnce`/`RunReconcileOnce` passes.
The harness pins the dispatcher's unattended posture (`CENCI_ATTENDED=0`, no
origin marker) so the result never depends on the developer's shell.

| AC | Claim | Test |
|---|---|---|
| Sensitive-path hold | A `## New Plan` fallback plan (`approval: pending-human`, a `held` record, +Planned −Working) is skipped with `awaiting human plan review`: zero launches, zero label edits, no stage change, and the identical result after a restart. | `TestAutonomousChain_SensitivePathFallbackHoldsPlanForHumanReview` |
| Open Questions hold | The same hold for a plan sent to the fallback by an unresolved Open Question. | `TestAutonomousChain_OpenQuestionsFallbackHoldsPlanForHumanReview` |
| `lean-decided` fallback hold | The same hold when the held plan's front matter reads `approval: lean-decided`. | `TestAutonomousChain_LeanDecidedFallbackHoldsPlanForHumanReview` |
| CLI approval releases the exact plan | `cenci dispatch approve` exits 0, prints the path and 12-hex hash, and records `human`/`cli` for that hash; the next pass launches the `.plans/<file>` argument. | `TestDispatchApprove_AttendedReleasesTheExactPlan`, `TestAutonomousChain_CLIApprovalReleasesTheExactPlanThenLaunches` |
| Changed plans need fresh approval | Changed bytes after approval skip with `plan changed since approval` and launch nothing; approving again releases. | `TestAutonomousChain_ChangedPlanAfterApprovalNeedsFreshApproval`, `TestDispatchApprove_ChangedPlanIsReleasedAgainByAFreshApproval` |
| Unattended approve is refused | Exit 1, state byte-identical. | `TestDispatchApprove_UnattendedIsRefusedAndLeavesStateByteIdentical`, `TestApproveHeldPlan_UnattendedIsRefusedWithNoWriteAtAll` |
| Attended launch records approval | Attended `plan --approve` over a `held` record writes `human` and advances. | `TestPipelinePlanApprove_AttendedAgainstHeldRecordsHumanAndAdvances` |
| Unattended execution-time hold | Unattended `plan --approve` over held or changed records is refused for every start form. | `TestPipelinePlanApprove_UnattendedHold_EachStartForm` |
| Legitimate autonomous paths still progress | An eligible plan requested as `lean`, `trivial`, `lean-resumed` or `lean-decided` is recorded so and reaches `plan_approved` unattended, and a resumed plan dispatches through the full chain. | `TestRun_PersistAutonomousKinds_RecordEachKindUnattended`, `TestPipelinePlanApprove_UnattendedLegitimatePaths_ReachPlanApprovedInOneSession`, `TestAutonomousChain_PositiveEndToEnd` |
| Interrupted executions and legacy records | Past `plan_approved` admits a non-held record without a hash re-check, and a missing one with `legacy approval (unrecorded provenance)`; below it, missing or broken records are held visibly. | `TestDecideAuthorizationPastApproval`, `TestDecideAuthorizationHold`, `TestApplyDispatch_LegacyApprovalNoteOnDecisionLine`, `TestApplyDispatch_AuthorizationHoldsMakeNoMutation` |
| The hold never blocks a resume or planning pickup, and takes no slot | — | `TestDecideAuthorizationHold_NotAppliedToResumeOrPlanning`, `TestDecideAuthorizationHold_TakesNoCapacity` |
| Continuous dry-run rejected | `--dry-run` with `--interval` exits 2 before loading config, with zero fake-binary calls; the neighbouring forms keep today's behaviour. | `TestDispatchDryRunInterval_RejectedWithExit2AndNoCalls`, `TestDispatchDryRunInterval_RejectedBeforeLoadingConfig`, `TestDispatchDryRunIntervalZero_IsSinglePreviewPass`, `TestDispatchDryRunOnceWithInterval_SinglePreviewPassNoMutation`, `TestDispatchDryRunFalseWithInterval_EntersLoop` |
| Session eligibility before capacity | A bad repo's ticket never takes the only slot; three distinct failures; repeated passes; no phantom capacity; exact session targeting. | `TestApplyDispatch_HealthyRepoLaunchesAtCapOne`, `TestSessionGate_ThreeDistinctFailures`, `TestSessionGate_ErrorAndFalseInSamePass`, `TestApplyDispatch_RepeatedPassesStayHealthy`, `TestApplyDispatch_NoPhantomCapacity`, `TestSessionGate_ProbeAndSpawnUseTrimmedConfiguredSession`, `TestDecideSessionEligibility_GateOrder`, `TestRunLoop_SessionProbeFailedKeepsTicking` |
| Dry-run session reporting | `session unconfigured` without a probe; configured sessions noted `session not probed (dry-run)`. | `TestApplyDispatchDryRun_SessionReporting` |
| P1 | After worker death, a restarted daemon's reconcile and further restarts, an `Input Needed` ticket keeps both holds (label and awaiting-input draft); unauthorized replies resume nothing; only an authorized answer resumes. | `TestAutonomousChain_EscalationHoldsSurviveWorkerDeathRestartAndReconcile` |
| P18 | An authorized answer posted while the daemon is stopped resumes exactly once, on the first successful pass after restart (never on a failed one). | `TestAutonomousChain_AnswerPostedWhileDaemonStoppedResumesExactlyOnce` |
| Escalation answers stay scoped | An answer to ticket A's escalation resumes A alone: not an unanswered ticket B, not a draft anchored to A's comment and nonce, and never a `held` plan. | `TestAutonomousChain_EscalationAnswerStaysScopedToItsTicket` |
| Dry-run resume | `--dry-run --once` shows an answered `Input Needed` ticket as a resume with zero label edits and zero spawns. | `TestAutonomousChain_DryRunOnceShowsResumeWithoutMutation`, `TestApplyDispatchDryRun_AnsweredResumeShownWithoutMutation` |

### #2081 — no relaunch of stopped unattended re-plans and resumed drafts

| Claim | Test |
|---|---|
| Every autonomous re-plan needs a matching non-held authorization, a crashed re-plan included; a held pass launches and edits nothing. | `TestDecideReplan_AuthorizationHold`, `TestApplyDispatch_NonSplitStaleHeldPlan_LaunchesAndEditsNothing` |
| The plan heal leaves a plan dispatch would launch at `Input Needed`, defers on an unreadable record and heals the gated ones, which dispatch then holds. | `TestReconcilePlanHeal_InputNeededAuthorizedPlan_NoHeal`, `TestReconcilePlanHeal_InputNeededAuthorizationUnreadable_Defers`, `TestReconcilePlanHeal_InputNeededWorkingAuthorizedPlan_StrayWorkingCleanedOnly`, `TestReconcilePlanHeal_InputNeededGatedAuthorization_StillHeals`, `TestReconcilePlanHeal_InputNeededHealedStalePlan_DecideHoldsReplan`, `TestRunReconcilePlanHealInputNeeded_ApprovedStopIsUntouched` |
| A ready plan left at `Input Needed` skips with its own reason, and `cenci dispatch approve` says an attended re-run is needed. | `TestDecideResume_ApprovedPlanAtInputNeeded`, `TestDispatchApprove_ReleaseOfInputNeededTicket_SaysAttendedRerun`, `TestDispatchApprove_ReleaseWithUnreadableLabels_SaysTheyCouldNotBeChecked`, `TestDispatchApprove_ReleaseWithoutInputNeeded_PrintsNoNote`, `TestDispatchApprove_NotReleasedInputNeededTicket_SaysAttendedRerun` |
| A trusted gate stop after the anchor ends auto-resume, with its own skip reason and a marker pinned to the flow registry. | `TestClassifyComments_GateStop`, `TestDecideResumeGate_GateStoppedSkipsWithOwnReason`, `TestResumeCrossLane_GateStopMarkerMatchesRegistryRow` |
| Unattended resumed drafts and plan-only launches without `Refined` take the gate stop, and an unposted stop on a resumed draft keeps `Working`. Skill text only: no live agent runs. | `flow/tests/implement-gate-unattended-stop.test.sh` |

### #1695 — hold reason and resume approval backstops

Part 1 records why a plan is held (an optional `reason` on the `held` authorization
record) and shows it in the dispatch skip line, `cenci dispatch approve`, the plan
comment and the plan front matter. Part 2 runs the sensitive-path and
destructive-signal backstops over a resumed or pane-finalized plan before any
authorization call; since #1762 the computed verdict runs them, not the session's own
scan. The Go tests drive the real `pipeline.Run`, the built `cenci pipeline`
command, the real `ParseAuthorization`, `Decide` and `RunOnce` over real state files, and
the real `cenci dispatch approve` core. The skill side is covered by contract suites that
pin the skill text and its ordering: they do not execute a live agent, so they prove the
documented procedure, not a model's run of it. The existing `#1464` chain tests above
(`TestAutonomousChain_SensitivePathFallbackHoldsPlanForHumanReview`,
`TestAutonomousChain_OpenQuestionsFallbackHoldsPlanForHumanReview`,
`TestAutonomousChain_LeanDecidedFallbackHoldsPlanForHumanReview`) now hold a plan saved with
a reason, so they also prove that a reasoned hold launches nothing across a restart.

| Claim | Test |
|---|---|
| `--hold-reason` (repeatable, the 8 codes) and `--hold-match <code>:<pattern>=<location>` on `cenci pipeline plan <id> --authorization held` exit 0 and store a `reason` that lists each condition with its matches, in the order given; the CLI wiring records the same through the built command. | `TestRun_PersistHeldWithReason_RoundTripsEachCode`, `TestRun_PersistHeldWithReason_KeepsEveryConditionInGivenOrder`, `TestPipelineHold_ReasonIsRecordedWithItsMatches`, `TestPipelineHold_EachCodeIsAccepted` |
| A `--hold-match` splits at the first `:` then the first `=`; a destructive-signal match takes the scanned heading literals as its location. | `TestRun_HoldMatch_SplitsAtTheFirstColonThenTheFirstEquals`, `TestRun_HoldMatch_DestructiveSignalPatternsAndHeadings` |
| Held with no reason flag still exits 0 and records a `held` record with no `reason` field. | `TestRun_PersistHeldWithoutReason_RecordsNoReasonField`, `TestPipelineHold_NoReasonFlagsRecordsAHeldRecordWithoutAReasonField` |
| Every usage refusal exits 2, wraps `ErrAuthorizationUsage`, leaves the state file byte-identical and never echoes the rejected raw value: a reason or match with any other `--authorization` or with `--approve`, an unknown code, a match whose code is missing from the reasons or is not a pattern code, a bad pattern, a location that is empty, over 256 bytes or holds a control character. The built command also writes the refusal's rule (never the value) as one stderr line before its usage hint. | `TestRun_HoldFlagMisuse_IsAUsageErrorAndLeavesTheStateByteIdentical`, `TestPipelineHold_UsageErrors_Exit2AndStateIsByteIdentical`, `TestPipelineHold_RefusalNamesTheReasonOnStderrWithoutTheRawValue`, `TestBuildHoldReason_RefusalsWrapTheUsageSentinel`, `TestBuildHoldReason_NoFlagsIsNoReason`, `TestPipelineHold_UsageLineNamesTheFlags` |
| The closed allowlist: only a built-in sensitive-path pattern literal or the literal `security.sensitivePaths` is stored, never a configured glob, and a destructive-signal location must be a scanned heading. | `TestRun_HoldMatch_AcceptsEveryBuiltInSentinelAndTheConfigLiteral`, `TestRun_HoldFlagMisuse_IsAUsageErrorAndLeavesTheStateByteIdentical` |
| A condition given more than 20 matches stores 20 plus an `omitted` count; 25 sensitive paths store 20 plus `omitted: 5`. | `TestRun_PersistHeld_CapsMatchesAtTwentyAndCountsTheOmitted`, `TestPipelineHold_TwentyFiveMatchesStoreTwentyAndFiveOmitted` |
| `ParseAuthorization` returns `unreadable` for a `reason` on a non-`held` kind, an unknown code, or a match that fails the write-time pattern or location rule (an ESC included), and returns the stored conditions for a valid one. | `TestParseAuthorization_Reason_Classes`, `TestParseAuthorization_Reason_ReturnsTheStoredConditions` |
| The summary lists codes in stored order, shows at most 3 matches as `<location> [<pattern>]`, then `+<n> more` (3 shown then `+22 more` for 25 paths); the full form lists every stored match and the omitted count. | `TestHoldSummary_And_HoldFull`, `TestHoldFull_ListsEveryStoredMatchAndTheOmittedCount`, `TestDecideAuthorizationHold_ReasonSummary` |
| The dispatch skip line reads `skip: awaiting human plan review (<summary>)` (a re-plan carries the `plan stale, re-plan blocked: ` prefix with the same suffix), a held record without `reason` reads `(reason unrecorded)`, and an unreadable reason prints `skip: plan authorization unreadable` and never the raw text. A reasoned hold keeps every hold property: no launch, no label edit, no capacity slot. | `TestDecideAuthorizationHold_ReasonSummary`, `TestDecideAuthorizationHold_ReasonedHoldKeepsEveryHoldProperty`, `TestHeldRecordOnDisk_ReasonReachesTheSkipLineOrIsUnreadable`, `TestDecideAuthorizationHold` |
| `cenci dispatch approve` over a `held` record prints `hold reason:` before its `approved #<id>:` line with every stored condition, match and the omitted count, or `hold reason: reason unrecorded` for a legacy hold; over a record that was not held it prints no `hold reason:` line. | `TestDispatchApprove_HeldWithReason_PrintsTheFullReasonBeforeTheApprovalLine`, `TestDispatchApprove_HeldWithTwentyMatches_PrintsEveryMatchAndTheOmittedCount`, `TestDispatchApprove_LegacyHeldRecord_PrintsReasonUnrecorded`, `TestDispatchApprove_NoHeldRecordReplaced_PrintsNoHoldReasonLine`, `TestApproveHeldPlan_ReportsTheReplacedHoldReason`, `TestApproveHeldPlan_LegacyHeldRecord_IsReleasedWithNoReason`, `TestApproveHeldPlan_NoHeldRecordReplaced_ReportsNoHold`, `TestApproveHeldPlan_NotHeld_ReportsNoHold` |
| Backward compatibility: the hash covers only the plan bytes; a binary from before this change reads a reasoned record as `held`; a re-plan that saves a new held record replaces the reason; an autonomous retry over a reasoned hold for the same bytes returns the held record as it is, and an unattended approve stays refused. | `TestRun_PersistHeld_ReasonDoesNotChangeThePlanHash`, `TestRun_PersistHeld_LegacyDecoderStillReadsAReasonedRecordAsHeld`, `TestRun_PersistHeld_ReplanReplacesThePreviousReason`, `TestRun_PersistAutonomous_OverHeldSameHash_ReturnsItUnchanged`, `TestPipelineHold_ReasonedHoldSurvivesAutonomousRetryAndBlocksUnattendedApprove` |
| Every `--authorization held` fence line and code span in `phase-1-plan.md`, `SKILL.md` and `codex.md` names its `--hold-reason`, and a mutated copy proves the scan fires. | `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (#1695)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md self-test (the held fence line made bare)`, `flow/tests/plan-approval-provenance.test.sh::SKILL.md (#1695)`, `flow/tests/plan-approval-provenance.test.sh::codex.md (#1695)` |
| The held front matter carries `holdReason`, the plan comment carries the `Held for review:` line above the marker, a refused reasoned call is retried once plain, and the attribution registry documents the line. | `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) front-matter template must carry the holdReason key (#1695)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must retry a refused reasoned held call once plain (exit 2, #1695)`, `flow/tests/plan-approval-provenance.test.sh::the attribution registry must document the Held for review: line under the plan-comment banner forms (#1695)` |
| `phase-1-plan.md` passes no `--hold-match`, because Go computes the matches, and `## Persist the Plan` keeps the held fence line with its reason code. | `flow/tests/resume-approval-backstops-contract.test.sh::must no longer pass --hold-match (#1762)`, `flow/tests/resume-approval-backstops-contract.test.sh::the held fence line is missing` |
| The held persist routes and the Codex `--hold-reason interactive` apply sites keep their exact lines. | `flow/tests/lean-planning-contract.test.sh`, `flow/tests/plan-label-ordering-contract.test.sh`, `flow/tests/implement-codex-resume-contract.test.sh` |
| `## Resume From Draft` (the whole section) and `## Pane Stop Question` (its step 9 block only, because the section's intro already names the check) name the **Eligibility Verdict** and its binding `decision` before the first `--authorization lean-resumed` or `--authorization lean-decided`; a mutated fixture (a marker deleted, the authorization call moved up, and in the pane block the backstop bullet deleted or moved after the `lean-resumed` bullet) is reported and a correctly ordered synthetic section is not. | `flow/tests/resume-approval-backstops-contract.test.sh`, `flow/tests/resume-approval-backstops-contract.test.sh::PANE: the step 9 backstop bullet deleted`, `flow/tests/resume-approval-backstops-contract.test.sh::PANE: the step 9 backstop bullet moved after the lean-resumed bullet`, `flow/tests/resume-approval-backstops-contract.test.sh::self-test: a correctly ordered synthetic section was flagged`, `flow/tests/resume-approval-backstops-contract.test.sh::the extractor is not fence-aware` |
| The backstop is an unnumbered paragraph between step 5 and step 6 with no scan of its own; it pre-evaluates the candidate while the stage is still `waiting_for_input`, after the tail copy and before the re-extraction. | `flow/tests/resume-approval-backstops-contract.test.sh::the backstop paragraph must sit between step 5 and step 6`, `flow/tests/resume-approval-backstops-contract.test.sh::Go must own the resume verdict`, `flow/tests/resume-approval-backstops-contract.test.sh::the resume pre-evaluation must run before the binding call moves the stage`, `flow/tests/resume-approval-backstops-contract.test.sh::step 6 must pre-evaluate and edit the candidate between the tail copy and the re-extraction` |
| A resumed plan the verdict holds is saved held (plain label call, never `--trivial`, step 8 reports the binding call's reason); a human's answer is not plan approval. | `flow/tests/resume-approval-backstops-contract.test.sh::step 6 must write the held front matter with holdReason`, `flow/tests/resume-approval-backstops-contract.test.sh::the held branch must use the plain label call`, `flow/tests/resume-approval-backstops-contract.test.sh::the held branch must not name --trivial (the label call is the plain one)`, `flow/tests/resume-approval-backstops-contract.test.sh::step 8 must report the binding call's reason`, `flow/tests/resume-approval-backstops-contract.test.sh::the section must say a human's answer is not plan approval` |
| A pane-answered plan the verdict holds is held in step 10: the verdict procedure runs in step 9, the plain label call, `hasPlanFile` unset and no Phase 2. | `flow/tests/resume-approval-backstops-contract.test.sh::step 9 must run the verdict procedure`, `flow/tests/resume-approval-backstops-contract.test.sh::step 9 must hold what the verdict holds`, `flow/tests/resume-approval-backstops-contract.test.sh::step 10 must carry the held branch`, `flow/tests/resume-approval-backstops-contract.test.sh::the held branch must not name --trivial` |
| The Go allowlist of recordable patterns and headings equals the `SKILL.md` built-in sensitive-path list and the `planner.md` output template headings (a drift check with mutated sides). | `flow/tests/resume-approval-backstops-contract.test.sh::a pattern dropped from the SKILL.md list`, `flow/tests/resume-approval-backstops-contract.test.sh::a heading dropped from the planner template` |
| The behavior `docs/autonomous-loop.md` describes is pinned where it is implemented, not in that doc: the resume section of `phase-1-plan.md` says a human's answer is not plan approval, the dispatch skip line carries the `(<reason>)` summary, and `cenci dispatch approve` prints the `hold reason:` line. No test reads `docs/autonomous-loop.md`, so its own prose (the 8 codes, the backstops on resume and in the pane, the exemption-site clarification) has no test coverage and is checked in review. | `flow/tests/resume-approval-backstops-contract.test.sh::the section must say a human's answer is not plan approval`, `TestDecideAuthorizationHold_ReasonSummary`, `TestDispatchApprove_HeldWithReason_PrintsTheFullReasonBeforeTheApprovalLine` |

### #1691 — evidence-only decisions and decisions reused from a parent or sibling

Part 1 lets the planner decide and notify a contradiction that concerns only the
evidence an acceptance criterion names; Part 2 lets a split child reuse an answer a
human already gave on its parent or a sibling. The skill and agent side is Markdown
procedure, so the tests below are contract suites that pin that text and its ordering:
they do not execute a live agent, so they prove the documented procedure, not a
model's run of it. The one executable part is the gatherer's four jq filters, which
`flow/tests/sibling-decision-reuse-contract.test.sh` runs against inline fixtures and
also pins verbatim in both the gatherer and `## Resume From Draft` step 4. The `gh`
calls (the permission probe and the GraphQL reads) cannot run in a contract test, so
their wiring is pinned as prose and the executable fixtures cover only the filters.
`docs/autonomous-loop.md` is pinned by the doc-sync assertions named in the last rows.

| AC | Claim | Test |
|---|---|---|
| P1-1 | `planner.md` defines the evidence-only contradiction as a sub-class of the contradicts-the-refined-ticket decide class with the four conditions verbatim; Decide and notify clause (a), Grounded resolution (i)/(ii) and the auto-adoption sentence each say a qualifying contradiction is decided and anything else still stops. | `flow/tests/evidence-only-decision-contract.test.sh::must define the evidence-only contradiction as a sub-class of the contradicts-the-refined-ticket decide class`, `flow/tests/evidence-only-decision-contract.test.sh::condition 1 must be copied verbatim from the ticket`, `flow/tests/evidence-only-decision-contract.test.sh::condition 4 must be copied verbatim from the ticket`, `flow/tests/evidence-only-decision-contract.test.sh::Grounded resolution (i)/(ii) must state an evidence-only contradiction meeting all four conditions is decided and anything else still stops (AC1)`, `flow/tests/evidence-only-decision-contract.test.sh::the auto-adoption-never-edits-literal-text sentence must say an evidence-only contradiction is a notified decision`, `flow/tests/evidence-only-decision-contract.test.sh::Decide and notify clause (a) must carry the evidence-only exception and say anything else under clause (a) still stops (AC1)`, `flow/tests/lean-planning-contract.test.sh::Decide and notify clause (a) must carry the evidence-only exception and say anything else under clause (a) still stops (#1691)`, `flow/tests/lean-planning-contract.test.sh::Grounded resolution must carry the evidence-only exception to (i)/(ii) and say anything else under (i) or (ii) still stops (#1691)` |
| P1-2 | A qualifying contradiction is recorded as `decided: evidence for "<verbatim criterion text>" — <replacement evidence>; fact: <path or identifier> (alternative: <original evidence>)` (an `auto-adopted:` prefix interactively), posted through the `cenci-decision` comment and listed in `## Planner Decisions`, with the quoted criterion, the replacement evidence and the cited fact in both items. | `flow/tests/evidence-only-decision-contract.test.sh::must record a qualifying contradiction as decided: evidence for`, `flow/tests/evidence-only-decision-contract.test.sh::must record the same text with an auto-adopted: prefix in interactive mode (AC2)`, `flow/tests/evidence-only-decision-contract.test.sh::## Decision Comment body template must show the evidence item: the quoted criterion, the replacement evidence and the cited fact (AC2)`, `flow/tests/evidence-only-decision-contract.test.sh::## Planner Decisions template must show the evidence item with the quoted criterion, the replacement evidence and the cited fact (AC2)` |
| P1-3 | An evidence-only resolution is always `decided:` in lean mode, never a silent `auto-adopted:` entry, even when mechanically unique. | `flow/tests/evidence-only-decision-contract.test.sh::must say an evidence-only resolution is always decided: in lean mode, never a silent auto-adopted: entry, even when mechanically unique (AC3)` |
| P1-4 | The run edits no acceptance-criterion text in the ticket body; the plan's `## Q&A from Planning` carries the evidence entry verbatim. | `flow/tests/evidence-only-decision-contract.test.sh::must say the run edits no acceptance-criterion text and the plan's Q&A carries the entry verbatim (AC4)`, `flow/tests/evidence-only-decision-contract.test.sh::the Lean Approval Path must carry an evidence entry into ## Q&A from Planning verbatim, count it toward lean-decided and edit no criterion text (AC4, AC6)` |
| P1-5 | The acceptance reviewer and its Codex role grade a criterion with an evidence entry against the substituted evidence, its Proof cell starts with `decided-evidence:`, and its Status stays one of the existing values. | `flow/tests/evidence-only-decision-contract.test.sh::acceptance-reviewer.md must grade the criterion against the substituted evidence (AC5)`, `flow/tests/evidence-only-decision-contract.test.sh::acceptance-reviewer.md must start the row's Proof cell with decided-evidence: followed by the substituted proof (AC5)`, `flow/tests/evidence-only-decision-contract.test.sh::acceptance-reviewer.md must keep Status to the existing values (AC5)`, `flow/tests/evidence-only-decision-contract.test.sh::the Codex acceptance-reviewer role must grade against the substituted evidence (AC5)`, `flow/tests/acceptance-verdict.test.sh` |
| P1-6 | A lean plan carrying an evidence entry is persisted with `approval: lean-decided` and passed `--authorization lean-decided`; `docs/autonomous-loop.md` says the existing overrule path (a PR comment holds automerge) applies to it. | `flow/tests/evidence-only-decision-contract.test.sh::the Lean Approval Path must carry an evidence entry into ## Q&A from Planning verbatim, count it toward lean-decided and edit no criterion text (AC4, AC6)`, `flow/tests/evidence-only-decision-contract.test.sh::docs/autonomous-loop.md must state the existing overrule path (a PR comment holds automerge) applies to a lean-decided evidence plan (AC6)` |
| P1-7 | Three worked non-qualifying examples, each ending in a stop under `## Clarifying Questions`: an outcome change, a dropped criterion, a security-sensitive path. | `flow/tests/evidence-only-decision-contract.test.sh::n1 (the resolution changes the observable outcome, AC7)`, `flow/tests/evidence-only-decision-contract.test.sh::n2 (the resolution drops a criterion, AC7)`, `flow/tests/evidence-only-decision-contract.test.sh::n3 (the criterion sits on a security-sensitive path, AC7)`, `flow/tests/evidence-only-decision-contract.test.sh::must end in its stop under ## Clarifying Questions, not merely mention it`, `flow/tests/evidence-only-decision-contract.test.sh::self-test: removing n1's stop tail was not detected by the example line check` |
| P1-8 | Counter-example (c) is rewritten as (c1), a doc-hinted workaround that replaces only the proof and is decided, and (c2), one that changes the outcome and stops. | `flow/tests/evidence-only-decision-contract.test.sh::Counter-example (c1) (a doc-hinted workaround that replaces only the proof qualifies and is decided, AC8)`, `flow/tests/evidence-only-decision-contract.test.sh::Counter-example (c2) (a workaround that changes the outcome stops, AC8)`, `flow/tests/lean-planning-contract.test.sh::must no longer carry the single Counter-example (c) (#1691)` |
| P1-9 | Five worked qualifying examples, one per field-report shape. | `flow/tests/evidence-only-decision-contract.test.sh::e1 (unit suite cannot observe a database lookup, AC9)`, `flow/tests/evidence-only-decision-contract.test.sh::for a test the change must touch, AC9)`, `flow/tests/evidence-only-decision-contract.test.sh::e3 (a string absent from a generated document, AC9)`, `flow/tests/evidence-only-decision-contract.test.sh::e4 (a status code the test host cannot produce, AC9)`, `flow/tests/evidence-only-decision-contract.test.sh::e5 (a date already in the past, AC9)`, `flow/tests/evidence-only-decision-contract.test.sh::self-test: deleting example e3 was not detected by the example line check`, `flow/tests/evidence-only-decision-contract.test.sh::self-test: a duplicated example e1 was not detected by the example line check` |
| P1-10 | The new `flow/tests/evidence-only-decision-contract.test.sh` asserts each of the 5 + 3 examples by its own marker and the entry shape. | `flow/tests/evidence-only-decision-contract.test.sh` |
| P2-1 | Resume From Draft step 4 appends each ticket-path answer as `- Q: <question> / A: <answer> (answer comment <answerCommentId>)`; pane entries keep the terminal-session suffix and carry no comment ID. | `flow/tests/sibling-decision-reuse-contract.test.sh::step 4 must append each ticket-path answer as - Q: <question> / A: <answer> (answer comment <answerCommentId>)`, `flow/tests/sibling-decision-reuse-contract.test.sh::step 4 must keep the terminal-session suffix on a pane entry and attach no comment ID to it`, `flow/tests/pane-question-contract.test.sh::must say a pane entry carries no answer-comment ID suffix (#1691)`, `flow/tests/sibling-decision-reuse-contract.test.sh::Pane Stop Question step 9 must say a pane entry carries no (answer comment <id>) suffix` |
| P2-2 | The gatherer's new section runs only in ticket mode with `includeDecisionSources`, for a split child with an open parent, writes a fenced `## Decision Sources` section and returns one `decisionSource:` line per source. | `flow/tests/sibling-decision-reuse-contract.test.sh::must add the optional includeDecisionSources input (AC: gatherer)`, `flow/tests/sibling-decision-reuse-contract.test.sh::must add the §2a decision-sources section, gated on the input`, `flow/tests/sibling-decision-reuse-contract.test.sh::§2a must run only in ticket mode, with the input set, omitComments unset and an open parent`, `flow/tests/sibling-decision-reuse-contract.test.sh::the Decision Sources section must be fenced with the longest-backtick-run rule`, `flow/tests/sibling-decision-reuse-contract.test.sh::the digest template must carry the decisionSource: line (source number, role, Refined, association, refinedFresh, verified comments)` |
| P2-3 | An answer-comment ID is verified only when every metadata-only read passes (exists, not a bot, no marker, association, current permission, issue, after `Refined`), and no step outputs a comment body. | `flow/tests/sibling-decision-reuse-contract.test.sh::must list the conditions under which an answer-comment ID is verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::AC: no step of the verification outputs a comment body`, `flow/tests/sibling-decision-reuse-contract.test.sh::comment projection: a clean answer yields identifiers and booleans only`, `flow/tests/sibling-decision-reuse-contract.test.sh::comment projection: the output keys are exactly the identifier and boolean set` |
| P2-4 | The planner adopts a source entry, in both modes, only when the source is `Refined` with an `OWNER` or `COLLABORATOR` author, the entry is verified-comment-bound or a refinement entry on a fresh source, it quotes the child's contradicted text verbatim, nothing contradicts it and it is not a stop class; adoption is recorded as `auto-adopted: <answer> — adopted from #<source> (...)`. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 1 (same-criterion sibling adopted)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 2 (untrusted source)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 5 (refinement entry)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 6 (verified comment-bound entry)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 7 (no comment ID after Refined)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 8 (stop class)` |
| P2-5 | `planner.md` requires a contradiction question about an acceptance criterion to quote that criterion's text verbatim. | `flow/tests/evidence-only-decision-contract.test.sh::must require a contradiction question about an acceptance criterion to quote the criterion's text verbatim` |
| P2-6 | A pane-sourced entry and an entry starting `auto-adopted from #` are never adopted across tickets. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 3 (pane-sourced entry)`, `flow/tests/sibling-decision-reuse-contract.test.sh::an entry a child wrote back (auto-adopted from #) must never be re-adopted across tickets`, `flow/tests/sibling-decision-reuse-contract.test.sh::write-back entry: the child's own written-back entry is dropped by the pane filter` |
| P2-7 | A security-sensitive, destructive or scope-blowup question is never adopted, and settled-posture still reads only the ticket's own body. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 8: a stop-class question stops exactly as today and settled-posture still reads only the ticket's own body` |
| P2-8 | A conflict between a source entry and the child's body, or between two sources, adopts nothing and asks with both entries and their ticket numbers. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 4 (conflict)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 4: a conflict adopts nothing and asks, quoting both entries with their source ticket numbers` |
| P2-9 | Each adopted entry is written to the child's own `### Decisions` as `- auto-adopted from #<source>: Q: <question> / A: <answer>` at the Lean Approval Path step 4, `## Persist the Plan` and Resume From Draft step 7, before the `cenci pipeline plan` call and the label call; a re-fetch confirms it and an identical entry is not appended twice. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 9 (write-back shape): the write-back procedure must read identically at the Lean Approval Path step 4, Persist the Plan and Resume From Draft step 7`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 9: the Lean Approval Path write-back must land before the cenci pipeline plan call of step 5 and the label call`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 9: the write-back must be named at exactly the three body-edit sites` |
| P2-10 | `phase-9-pr.md` adds `## Adopted Decisions` under "A comment on this PR overrules an adopted decision", omitted when there are none. | `flow/tests/sibling-decision-reuse-contract.test.sh::phase-9-pr.md must add the ## Adopted Decisions PR-body section`, `flow/tests/sibling-decision-reuse-contract.test.sh::## Adopted Decisions must sit under 'A comment on this PR overrules an adopted decision.'`, `flow/tests/sibling-decision-reuse-contract.test.sh::## Adopted Decisions must be omitted entirely when there is no adopted entry` |
| P2-11 | Resume From Draft step 4 re-derives the decision sources with the same procedure, restated, before its own body append, and forwards the lines on both branches of step 5; `SKILL.md` passes, stores and forwards them. | `flow/tests/sibling-decision-reuse-contract.test.sh::step 4 must restate the §2a derivation (no digest exists on the resume path), not reference it`, `flow/tests/sibling-decision-reuse-contract.test.sh::the decision-sources re-derivation must come before its own body append (AC)`, `flow/tests/sibling-decision-reuse-contract.test.sh::step 5 must forward the decisionSource: lines and the file path on both the fresh and stale/unknown branches`, `flow/tests/sibling-decision-reuse-contract.test.sh::must pass includeDecisionSources: true in ticket mode when resumeFromDraft is unset`, `flow/tests/sibling-decision-reuse-contract.test.sh::must store the decisionSource: and decisionSourcesSkipped: lines verbatim for the whole session`, `flow/tests/sibling-decision-reuse-contract.test.sh::## Planner Delegation must forward the decisionSource: and decisionSourcesSkipped: lines verbatim and unconditionally` |
| P2-12 | The new `flow/tests/sibling-decision-reuse-contract.test.sh` covers the nine named cases and executes the four filters against inline fixtures (extraction, pane filtering, comment-ID parsing, the comment-after-`Refined` comparison). | `flow/tests/sibling-decision-reuse-contract.test.sh`, `flow/tests/sibling-decision-reuse-contract.test.sh::extraction: the section runs to the next ### heading and includes a #### sub-heading`, `flow/tests/sibling-decision-reuse-contract.test.sh::pane filter: a terminal-session entry and a written-back auto-adopted from # entry (indented too) are dropped, everything else kept`, `flow/tests/sibling-decision-reuse-contract.test.sh::comment IDs: unique, ascending, only from pane-filtered entries inside the section`, `flow/tests/sibling-decision-reuse-contract.test.sh::a comment created after the latest Refined event is after` |
| P2-13 | The four filters are held verbatim in both the gatherer and Resume From Draft step 4, so a drifted filter in either file fails. | `flow/tests/sibling-decision-reuse-contract.test.sh::must hold the ### Decisions extraction filter verbatim on one line (def decisionsSection)`, `flow/tests/sibling-decision-reuse-contract.test.sh::must hold the comment-after-Refined timestamp comparison verbatim on one line (def commentAfterRefined)`, `flow/tests/sibling-decision-reuse-contract.test.sh::must hold each jq def exactly once in Resume From Draft step 4 (no drifting duplicate)` |
| Docs | `docs/autonomous-loop.md` is updated in its four places (the `Input Needed` off-ramp, Planner decisions, the reuse paragraph, the pane paragraph, with the old "nothing downstream treats a marked entry differently" sentence replaced), and `flow/README.md`'s decide/stop restatement names the exception. | `flow/tests/evidence-only-decision-contract.test.sh::docs/autonomous-loop.md Input Needed off-ramp must name the evidence-only exception to the contradiction stop (AC, off-ramp)`, `flow/tests/evidence-only-decision-contract.test.sh::docs/autonomous-loop.md Planner decisions must define the evidence-only class with its four conditions (AC, Planner decisions)`, `flow/tests/sibling-decision-reuse-contract.test.sh::docs/autonomous-loop.md must add the sibling/parent reuse paragraph (AC, docs)`, `flow/tests/sibling-decision-reuse-contract.test.sh::docs/autonomous-loop.md pane paragraph must state pane-marked entries are never adopted across tickets (AC, pane paragraph)`, `flow/tests/sibling-decision-reuse-contract.test.sh::docs/autonomous-loop.md pane paragraph must replace the no-downstream-difference sentence with the never-adopted rule`, `flow/tests/pane-question-contract.test.sh::autonomous-loop.md must say the suffix is a provenance marker that keeps a pane-marked entry out of cross-ticket reuse (#1691)`, `flow/tests/evidence-only-decision-contract.test.sh::flow/README.md decide/stop restatement must name the evidence-only exception (README AC)` |
| Map | This coverage map gains the #1691 section and the sync check fails closed on any token that stops resolving; the three existing pin files carry the moved wording. | `flow/scripts/run-checks.test.sh::Case 17: Happy path -- a well-formed fixture (valid map, all tokens`, `flow/tests/lean-planning-contract.test.sh`, `flow/tests/planning-provenance-contract.test.sh`, `flow/tests/pane-question-contract.test.sh` |
| Edge: date | A date-shaped evidence contradiction cites the HEAD commit date (`git log -1 --format=%cs`); a date not before it stops. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: a date cites the HEAD commit date (git log -1 --format=%cs) and one not before it stops` |
| Edge: sensitive path | A criterion naming a sensitive path stops as security-sensitive. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: a criterion naming a sensitive path stops as security-sensitive` |
| Edge: exact value | A resolution that turns an exact status code or string into a different value is an outcome change and stops. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: an exact status code or string turning into a different value is an outcome change and stops` |
| Edge: doubt | Doubt about condition 1 asks. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: doubt about condition 1 asks the question instead of deciding it` |
| Edge: cap | With a stop-class question in the run, an evidence-only question is asked alongside it under the 6-question cap in the existing order; one that does not fit stays decided. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: with a stop-class question present, an evidence-only question is asked under the 6-question cap in the existing order, else stays decided` |
| Edge: failed decision comment | A failed `cenci-decision` post for an evidence entry is non-blocking and the PR's `## Planner Decisions` still lists the entry. | `flow/tests/evidence-only-decision-contract.test.sh::a failed decision-comment post for an evidence entry must be non-blocking and leave the PR section listing it (edge case)` |
| Edge: unverifiable comment | A comment that returns 404, whose author lost `write`, whose `issue_url` names a different issue, that predates the source's latest `Refined`, whose stripped body carries a marker or whose author is a bot is not verified; a login failing the grammar is never interpolated into the permission endpoint. | `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a source answer comment that returns 404 is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: an author who has lost write permission is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a comment whose issue_url names a different issue is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a comment created before the source's latest Refined event is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::a comment created before the latest Refined event is not after (the source was re-refined after the answer)`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a comment whose stripped body carries a cenci marker is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a bot author or a malformed login is not verified`, `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a login failing the grammar is never interpolated into the permission endpoint`, `flow/tests/sibling-decision-reuse-contract.test.sh::(a login that fails the grammar must never reach the permission endpoint)` |
| Edge: not a split child | A ticket that is not a split child, a split child whose parent is closed, a ticketless run and a refine-skill run read no decision sources and behave exactly as today. | `flow/tests/sibling-decision-reuse-contract.test.sh::a non-split ticket, a closed parent, ticketless mode and a refine run must behave exactly as before (edge cases)`, `flow/tests/sibling-decision-reuse-contract.test.sh::a run where §2a did not run must emit neither line` |
| Edge: more than 10 siblings | A parent with more than 10 other children reads the 10 lowest-numbered siblings and the digest adds `decisionSourcesSkipped: <k>`; skipped siblings are never adopted. | `flow/tests/sibling-decision-reuse-contract.test.sh::must read the parent plus the 10 lowest-numbered siblings and render decisionSourcesSkipped: <k> for the rest (edge case: more than 10 siblings)`, `flow/tests/sibling-decision-reuse-contract.test.sh::a skipped sibling or a source with an unknown field must never be adopted from` |
| Edge: failed source read | A failed read for one source renders `unknown` fields, does not fill `errors:` and the run continues; its entries are not adopted. | `flow/tests/sibling-decision-reuse-contract.test.sh::edge case: a failed source read renders unknown fields, never fills errors:, and the run continues (#979 precedence over the report-the-exact-error rule)`, `flow/tests/sibling-decision-reuse-contract.test.sh::source projection: a missing labels array renders refined unknown, never no`, `flow/tests/sibling-decision-reuse-contract.test.sh::an absent or unknown decisionSource: line must never be a digest error or stop the run` |
| Edge: resumed run | A resumed run with `omitComments` set reads no comment body text, and the gatherer's new input is never passed on a resume. | `flow/tests/sibling-decision-reuse-contract.test.sh::step 4's re-derivation must read no comment body and never read the ticket's own thread (#910)`, `flow/tests/sibling-decision-reuse-contract.test.sh::must never pass includeDecisionSources on a resumed run (omitComments is set; step 4 re-derives)` |
| Edge: write-back | A failed write-back is reported and does not block the plan, the plan's Q&A and the PR's `## Adopted Decisions` still show the adoption, a retried write-back does not append twice, and the child's own `refinedFresh` reads `no` afterwards. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 9: a failed write-back must stay non-blocking at all three sites, with the plan's Q&A and the PR's Adopted Decisions still showing the adoption`, `flow/tests/sibling-decision-reuse-contract.test.sh::## Adopted Decisions must list an entry whether or not its write-back succeeded (edge case: failed write-back)`, `flow/tests/sibling-decision-reuse-contract.test.sh::case 9: the secrecy and fails-closed-settled-posture sentence must be restated at all three write-back sites (#979)`, `flow/tests/sibling-decision-reuse-contract.test.sh::docs/autonomous-loop.md must state the write-back makes the child's own settled-posture suppression fail closed` |
| Edge: older entry | A source entry written before this change, with no `(answer comment <id>)` suffix and added after `Refined`, is never adopted. | `flow/tests/sibling-decision-reuse-contract.test.sh::case 7 (no comment ID after Refined)`, `flow/tests/sibling-decision-reuse-contract.test.sh::comment IDs: an entry with no ID suffix contributes none` |
| Edge: planOnly and status reporting | Under `planOnly` the Lean Approval Path's step 8 never runs, so the Plan-only handoff's step 4 report (also on a pane-answered plan) names the decision-comment outcome and the adopted-decision write-back outcome; each of the three write-back sites says where a failed write-back is reported, and the Lean step 8, Resume step 8, Pane step 10 and Persist final-message additions name its outcome. | `flow/tests/sibling-decision-reuse-contract.test.sh::Plan-only handoff step 4 must report the saved path and the two non-blocking outcomes`, `flow/tests/sibling-decision-reuse-contract.test.sh::Plan-only handoff step 4 must name the decision-comment outcome and the adopted-decision write-back outcome`, `flow/tests/sibling-decision-reuse-contract.test.sh::the pane-answered plan-only sentence must name both outcomes in step 4's report`, `flow/tests/sibling-decision-reuse-contract.test.sh::the Lean Approval Path write-back must say a failure is reported in the status summary`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume From Draft step 7's write-back must say a failure is reported in step 8's report`, `flow/tests/sibling-decision-reuse-contract.test.sh::Persist the Plan's write-back must say a failure is reported in this phase's final message`, `flow/tests/sibling-decision-reuse-contract.test.sh::Lean Approval Path step 8 must add adopted: <n> and the write-back outcome to the status summary`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume From Draft step 8 must name the step-7 write-back outcome in the stop report`, `flow/tests/sibling-decision-reuse-contract.test.sh::Pane Stop Question step 10 must name the write-back outcome in its status summary`, `flow/tests/sibling-decision-reuse-contract.test.sh::Persist the Plan's final message must name the write-back outcome` |
| Edge: resume verification list | Resume From Draft step 4 restates the gatherer's answer-comment verification list word for word, every condition pinned (non-null `login` and `type`, an empty or unparseable result fails the read, permission, `afterRefined`, issue URL, marker, bot, association). | `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4's verification list must open with the gatherer's lead`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4's verification list must restate the gatherer's condition word for word`, `flow/tests/sibling-decision-reuse-contract.test.sh::the gatherer's verification list must require the projected id to equal the requested <id>` |
| Edge: failed parent state read | A failed or unparseable parent `state` read derives nothing, the same as a closed parent, in §2a and in Resume From Draft step 4. | `flow/tests/sibling-decision-reuse-contract.test.sh::§2a must say a failed or unparseable parent state read derives nothing`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4 must say a failed or unparseable parent state read derives nothing` |
| Edge: decision-sources file cleanup | The scoped `cenci-decision-sources` file is removed before Resume step 4 re-derives and on every stop path from step 4 onward (HS-R9 stop, pane stop, Restore Awaiting-Input State including its cannot-complete stop, the step 5 delegation-failure recovery), not only in step 5; the step 4 `Write` of the sources' entries to that file is pinned scoped to step 4. | `flow/tests/sibling-decision-reuse-contract.test.sh::step 4 must write the sources to the run-scoped decision-sources file (the Write sentence, scoped to step 4)`, `flow/tests/sibling-decision-reuse-contract.test.sh::Restore Awaiting-Input State's cannot-complete stop must also remove the decision-sources file`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's delegation-failure recovery must remove the decision-sources file and no longer claim it leaves no new on-disk state`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's recovery must not keep the stale no-new-on-disk-state claim`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4 must remove a leftover decision-sources file before it re-derives`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4 must name every stop path that removes the decision-sources file`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 4's own HS-R9 stop must remove the decision-sources file`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5 must say the file is removed on every stop path from step 4 onward`, `flow/tests/sibling-decision-reuse-contract.test.sh::Restore Awaiting-Input State must remove the decision-sources file before it stops`, `flow/tests/sibling-decision-reuse-contract.test.sh::Pane Stop Question step 9 must remove the decision-sources file on every stop after Resume step 4` |
| Edge: carried-forward adoption | On a resume a carried-forward `auto-adopted:` entry carrying `adopted from #<n>` survives only when the freshly re-derived `decisionSource:` line for its source passes every reuse condition (`refined=yes`, `authorAssociation` exactly `OWNER` or `COLLABORATOR`, no `unknown` field, and the comment-ID or `refinement` with `refinedFresh=yes` binding), at both `phase-1-plan.md` step 6 and `planner.md`. The check runs immediately after step 5's planner return, before the approval backstops: a failing entry is dropped from the Q&A and the write-back and its question is treated as unanswered, re-escalating with the entry's question text through step 3's existing path when the planner's return has no matching `## Clarifying Questions` item. | `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5 must run the carried-forward adoption re-check immediately after the planner return`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's re-check must restate every reuse condition`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's re-check must drop a failing entry from the Q&A and the write-back`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's re-check must re-escalate with the entry's question text when the planner's return has no matching Clarifying Questions item`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 5's re-check must state it precedes the approval backstops and step 6`, `flow/tests/sibling-decision-reuse-contract.test.sh::the carried-forward adoption re-check must precede the approval backstops on resume`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 6 must drop a carried-forward adopted entry and re-ask`, `flow/tests/sibling-decision-reuse-contract.test.sh::Resume step 6 must say a draft's own copy never proves provenance`, `flow/tests/sibling-decision-reuse-contract.test.sh::planner.md's reuse paragraph must state a resumed run re-verifies a carried-forward adoption`, `flow/tests/sibling-decision-reuse-contract.test.sh::planner.md must drop a carried-forward adopted entry and re-ask` |
| Edge: unreadable commit date | An unreadable or unparseable HEAD commit date (a failed `git log -1 --format=%cs`, a shallow or empty checkout) does not qualify an evidence-only contradiction and stops. | `flow/tests/evidence-only-decision-contract.test.sh::edge case: an unreadable or unparseable HEAD commit date` |
| Edge: reviewer evidence form | The acceptance reviewer, its Codex role template and the repo-level Codex copy accept the interactive `auto-adopted:` evidence form only when the plan's `approval` is exactly `pending-human` (any other or absent value grades a normal row with no proof substitution), never treat an entry ending in `adopted from #<n> (…)` as an evidence entry, and the two TOML copies stay byte-identical. | `flow/tests/evidence-only-decision-contract.test.sh::must accept the auto-adopted: evidence form only when the plan's approval is exactly pending-human`, `flow/tests/evidence-only-decision-contract.test.sh::must never treat an entry ending in adopted from #<n>`, `flow/tests/evidence-only-decision-contract.test.sh::must stay byte-identical (cmp)` |
| Edge: CRLF and fenced-block fixtures | The extraction heading, a pane-suffix entry, an `(answer comment N)` entry and a following `## Next` heading are executed with CRLF line ends, and a `### Decisions` line inside a fenced block is pinned as known behavior in both positions: AFTER the real heading it ends the section like any heading (fewer entries), BEFORE the real heading the `first`-match filter starts at the fenced line and returns the fenced entries (and their comment IDs) while the real section is never read, so that case is NOT fail-closed and is only contained by the answer-comment verification (the filter is unchanged). The documented command shape is pinned shell-safe: no verbatim jq def line holds a single quote, and the programs are run inside a real single-quoted `--jq` shell argument. | `flow/tests/sibling-decision-reuse-contract.test.sh::extraction (fenced ### Decisions BEFORE the real heading, known behavior, NOT fail-closed)`, `flow/tests/sibling-decision-reuse-contract.test.sh::extraction (fenced ### Decisions BEFORE the real heading, known behavior): the fenced entry's comment ID is parsed`, `flow/tests/sibling-decision-reuse-contract.test.sh::shell safety: the jq program constant`, `flow/tests/sibling-decision-reuse-contract.test.sh::shell safety: the pane filter run inside a real single-quoted shell argument must still drop the apostrophe suffix entry`, `flow/tests/sibling-decision-reuse-contract.test.sh::shell safety: the source-issue program run inside a real single-quoted shell argument`, `flow/tests/sibling-decision-reuse-contract.test.sh::extraction (CRLF): a heading with trailing spaces and a carriage return after it still matches`, `flow/tests/sibling-decision-reuse-contract.test.sh::extraction (CRLF): a ## heading after a CRLF section still ends it`, `flow/tests/sibling-decision-reuse-contract.test.sh::pane filter (CRLF): the terminal-session suffix followed by a carriage return is still dropped`, `flow/tests/sibling-decision-reuse-contract.test.sh::comment IDs (CRLF): an (answer comment N) suffix followed by a carriage return is still parsed`, `flow/tests/sibling-decision-reuse-contract.test.sh::extraction (fenced ### Decisions AFTER the real heading, known behavior): the fenced line ends the real section like any heading` |

### #1846 — computed eligibility verdict at plan authorization

The Go tests drive `pipeline.Run` over real state files, the built `cenci pipeline` command
against a confirmed-tip fixture and the real `RunOnce` chain.

| Criterion | Claim | Named tests |
| --- | --- | --- |
| P15 | The attended input follows Phase 1 Step B order. | `TestPipelinePlanAuthorization_ResolvesAttendedInStepBOrder` |
| P16, P17, P18 | The verdict of the hashed bytes is recorded: an ineligible plan, an `awaiting-input` draft or a caller without inputs ends `held`, and the policy is read only when the rule set needs it. | `TestPipelinePlanAuthorization_RecordsTheVerdictOfTheHashedPlan`, `TestRun_PersistAutonomous_IneligiblePlan_IsRecordedHeld`, `TestRun_PersistAutonomous_AwaitingInputPlan_HoldsEscalated`, `TestRun_PersistAutonomous_NoAttendedValueOrPolicySource_Holds`, `TestRun_PersistAuthorization_ReadsThePolicyOnlyWhenTheRuleSetNeedsIt`, `TestPlanningPolicy_MapsOntoTheEvaluatorPolicy` |
| P19, P21 | Existing records are preserved, a repeated call changes nothing, and `cenci dispatch approve` releases a computed hold. | `TestRun_PersistAutonomous_SameKindSameHash_IsANoOp`, `TestPipelinePlanAuthorization_RepeatLeavesTheRecordAndApproveFollowsIt`, `TestApproveHeldPlan_ReleasesAComputedHold`, `TestDispatchApprove_ReleasesAComputedHold` |
| P22 | A plan held by the computed verdict never reaches a launch, execute or a worktree in an unattended session. | `TestAutonomousChain_ComputedHoldNeverExecutesUnattended` |

### #2056 — the approval backstops at use

The Go tests drive `pipeline.Run` and the worktree engine over real state files and git
repositories, the built `cenci pipeline` command against a confirmed-tip fixture and the real
dispatch chain harness.

| Criterion | Claim | Named tests |
| --- | --- | --- |
| P20 | An unattended approve over an autonomous record re-runs both checks under fresh tip policy and saves `held` when they fail, also for an unreadable policy or an unscopable plan. | `TestRun_ApproveUnattended_ReCheck_EligiblePlanIsAdmittedWithOnePolicyRead`, `TestRun_ApproveUnattended_ReCheck_SizeOnlyTrivialPlanIsAdmitted`, `TestRun_ApproveUnattended_ReCheck_IneligibleBytesAreHeld`, `TestRun_ApproveUnattended_ReCheck_UntrustedPolicyHoldsInconclusive`, `TestRun_ApproveUnattended_ReCheck_UnscopablePlanHoldsInconclusive`, `TestPipelinePlanApprove_UnattendedRechecksTheTipPolicy` |
| P20 | Only the authorization is saved, against the loaded state, and policy is read only when the re-check runs. | `TestRun_ApproveUnattended_ReCheck_SavesOnlyTheAuthorization`, `TestRun_ApproveUnattended_ReCheck_AfterAdoption_KeepsThePersistedStage`, `TestRun_ApproveUnattended_ReCheck_SaveFailureStillRefuses`, `TestRun_ApproveUnattended_ReCheck_SecondApproveIsRefusedAsHeldWithoutAPolicyRead`, `TestRun_ApproveUnattended_ReCheck_ReleasedHoldIsAdmittedWithoutAPolicyRead`, `TestRun_Approve_ReadsNoPolicyWhenNoReCheckRuns`, `TestPipelineCoordinatedUseAuthorizationIsNotRechecked` |
| Missing headings | Only a `trivial` record is excused a missing scanned heading; a duplicate heading or an open fence still holds. | `TestRecheckBackstops_EligiblePlanHoldsNoKind`, `TestRecheckBackstops_MissingHeadingPerKind`, `TestRecheckBackstops_TrivialDuplicateHeadingAndOpenFenceStillHold`, `TestRecheckBackstops_OpenFenceInAnUnscannedSectionHoldsInconclusive` |
| Execute refusal | An unattended `execute` refuses a held or unreadable record; other and absent records and attended sessions run. | `TestRun_ExecuteUnattended_HeldOrUnreadable_IsRefused`, `TestRun_ExecuteUnattended_AbsentOrOtherRecord_Runs`, `TestRun_ExecuteUnattended_BelowPlanApproved_KeepsTheTooEarlyError`, `TestRun_ExecuteAttended_HeldRecord_RunsAndKeepsTheRecord`, `TestPipelineExecute_UnattendedRefusesAHeldRecord`, `TestAutonomousChain_ReplanHoldBlocksExecuteAndWorktree` |
| Worktree refusal | An unattended `worktree` refuses a held or unreadable record before any git write. | `TestCreateWorktree_UnattendedHeldOrUnreadable_IsRefusedBeforeAnyGitWrite`, `TestAttachWorktree_UnattendedHeldOrUnreadable_IsRefusedAndRecordsNothing`, `TestCreateWorktree_UnattendedHeldOverARecordedWorktree_RefusesAndLeavesIt`, `TestCreateWorktree_UnattendedAbsentOrLeanRecord_Creates`, `TestAttachWorktree_UnattendedUnreadableStateFile_IsRefused`, `TestWorktree_AttendedSessions_RunOverAHeldRecordAndLeaveIt`, `TestPipelineWorktree_SlugUnattendedOverAHeldRecord_Exit1`, `TestAutonomousChain_ReplanHoldBlocksExecuteAndWorktree` |
| `status` | A plan `status` other than `planned` is held. | `TestRun_PersistAutonomous_PlanStatusNotPlanned_HoldsInconclusive`, `TestRun_PersistAutonomous_PlanStatusNotPlanned_ListsInconclusiveOnceInOrder` |

### #2030 — comment text never selects a hold

The two flow suites pin the procedure text, not a live model run.

| Criterion | Claim | Named tests |
| --- | --- | --- |
| Complete set | The Lean Approval Path's entry conditions and the **Eligibility Verdict** are the complete set, ticket and comment text is never a condition (an explicit review request included), a failed listed condition wins, and a plan with none continues with step 1. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) complete set of hold conditions (#2030)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) must state the listed conditions are the complete set of hold conditions (#2030)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) must state ticket body and comment text is never a hold condition (#2030)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) must state an explicit review request in a comment does not hold (#2030)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) must give a failed listed condition precedence over comment text (#2030)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md (## Lean Approval Path) must continue with step 1 when no condition failed (#2030)` |
| Draft probe | Superseded by #1762: Phase 1 has no durable-draft probe. A preview that yields no readable verdict holds `inconclusive`, and an `awaiting-input` draft is recognized from its front matter by Go. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md must no longer carry the in-model scan or probe (#1762 P25)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ### Eligibility Verdict`, `TestRun_PersistAutonomous_AwaitingInputPlan_HoldsEscalated` |
| Empty reason | An empty `holdReasons` on a held plan is re-evaluated once before the front matter; if still empty the plan stays held with no key, comment line or reason flags, is never self-approved, and is not recorded `inconclusive`. | `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must scope the empty-reason rule to a plan being saved held (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must re-evaluate an empty holdReasons once before the front matter (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must record every condition the re-evaluation finds failed (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must keep a plan with no recorded reason held (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must omit the holdReason key, comment line and reason flags (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must have the final message say no reason was recorded (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must never self-approve a held plan with an empty holdReasons (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must drop the inconclusive fallback for an empty holdReasons (#2030)`, `flow/tests/plan-approval-provenance.test.sh::phase-1-plan.md (## Persist the Plan) must place the empty-reason rule before the plan assembly steps (#2030)` |
| Go regression | Comment text that mentions plan review stays eligible under the full lean rule set, fenced or as plain text. | `TestEligibilityCommentTextNeverHolds` |

### #1762 — Phase 1 takes the computed verdict (#1847)

These are the adapter criteria of #1762. The Go tests run the built command. The flow
suites pin procedure text, not a live model run.

| Criterion | Claim | Named tests |
| --- | --- | --- |
| P24 | `cenci planning eligibility` prints the decision and ordered reasons for a named plan file, ignores front matter and escalation, and writes nothing. | `TestPlanningEligibility_EligiblePlanNamesTheRequestedKind`, `TestPlanningEligibility_HeldListsCodesInOrderAndAgreesWithTheBindingCall`, `TestPlanningEligibility_FrontMatterNeverChangesTheVerdict`, `TestPlanningEligibility_CandidateIsJudgedWhileTheDraftIsInPlace`, `TestPlanningEligibility_WritesNothing`, `TestPlanningEligibility_NoStateFileReadsAsNew`, `TestPlanningEligibility_UnreadableStateExits1`, `TestPlanningEligibility_UsageErrorsExit2`, `TestPlanningEligibility_FailedReadsHoldAndNameThemselves` |
| P25 | Phase 1 has no probe or scan: every autonomous site pre-evaluates, writes, binds and routes on the binding `decision`. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md must no longer carry the in-model scan or probe (#1762 P25)`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ### Eligibility Verdict`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ## Lean Approval Path`, `flow/tests/resume-approval-backstops-contract.test.sh::step 9 must run the verdict procedure`, `flow/tests/resume-approval-backstops-contract.test.sh::binding route allowlist missing`, `flow/tests/implement-split-gate-contract.test.sh::must say a reasoned-proceed L plan is held with size (#1762)` |
| P26 | An `escalated` session records its own hold and never asks for an autonomous kind. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ## Lean Approval Path`, `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ### Eligibility Verdict` |
| P27 | Codex's plan-only lane uses the same verdict, and interactive apply still records the `interactive` hold. | `flow/tests/implement-codex-resume-contract.test.sh::codex.md plan-only must pin the CLI verdict (#1762)`, `flow/tests/implement-codex-resume-contract.test.sh::codex.md plan-only must drop the in-model backstops (#1762)`, `flow/tests/implement-codex-resume-contract.test.sh::the apply step must run plan --authorization held --hold-reason interactive on a new-plan apply (#1464, #1695)` |
| P28 | An exit 2 or unknown subcommand records `inconclusive`, never an autonomous kind. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ### Eligibility Verdict` |
| P29 | This section maps the adapter criteria, and the sync check fails closed on a token that stops resolving. | `flow/scripts/run-checks.test.sh::Case 17: Happy path -- a well-formed fixture (valid map, all tokens` |
| P30 | The prose and CLI paths are compared in `flow/docs/adapter-contract.md`. A recorded comparison, checked in review, with no test. | — |
| P31 | `SKILL.md` and `config-schema.md` name the CLI as the policy consumer; `watch/README.md` documents the command (checked in review). | `flow/tests/sensitive-path-exemptions-contract.test.sh::SKILL.md's backstop section must name the CLI verdict as the exemption consumer`, `flow/tests/sensitive-path-exemptions-contract.test.sh::config-schema.md must name the CLI verdict as the exemption consumer`, `flow/tests/sensitive-path-exemptions-contract.test.sh::config-schema.md must say a working-tree-only security.sensitivePaths entry stops holding`, `TestPlanningEligibility_HelpListsVerb` |
| P42 | Any other `--plan-file` value is refused with no verdict. | `TestPlanningEligibility_RefusesAnyOtherPlanFile` |
| P43 | Ticketless mode makes no eligibility or plan call. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ### Eligibility Verdict` |
| P44 | The plan-only handoff never approves. | `flow/tests/lean-planning-contract.test.sh::phase-1-plan.md ## Plan-only handoff (#1762 P44): must never call cenci pipeline plan <id> --approve` |
| P45 | Judgments stay in the prompts, and the Go evaluator reads no file or state. | `TestEligibilityStaysPure`, `flow/tests/lean-planning-contract.test.sh::the destructive-or-irreversible stop-class bullet must stay byte-for-byte unchanged` |
| P47 | Saving and reconciling a planning outcome is out of scope, so nothing is added to test. | — |

## Doc-claim coverage

Per Q1/Q2's answer, scope is AC3's four authority-model claim families plus
any other runtime claim this PR's own reconciliation edits introduce. Each
row names the test that proves the underlying runtime behavior the doc
prose restates; per Q2, three of the four surfaces already stated the
model correctly and needed no prose change (verification-only), and
`docs/orchestration.md` needed one gap-fill (see the Implementation notes
below).

| Claim | Doc surface(s) | Test |
|---|---|---|
| Remote-confirmed lean config is authoritative over local-only lean. | `watch/README.md`, `docs/orchestration.md`, `flow/skills/configure/references/config-schema.md` | `TestProbeRepoAutonomy_RemoteRevokedToInteractive_LocalMainStillLean_DeniesAtRemoteRef` |
| Current write permission (not the commenter's permission at plan time) authorizes resume answers. | `watch/README.md`, `docs/orchestration.md` | `TestResolveAnswerProbes_PermissionCacheDoesNotPersistAcrossPasses` |
| Refinement's validated pre-write gate, with final confirmation only when enabled, precedes the first mutation. | `flow/docs/pipeline-safety.md`, `docs/orchestration.md` | `flow/tests/refine-write-order.test.sh::re-verify exclusive ownership` |
| Merges are squash-only, and the merge evaluation always uses current (immediately-before-merge) feedback state, not a stale first-pass verdict. | `docs/orchestration.md` | `TestTickAutomergeSquashOnlyHoldsOnNonSquashPolicy`, `TestTickPreMergeRecheckRevalidatesFeedbackReopenedSinceFirstPass` |

## Adversarial suite bounds

| Suite | Scenario count | Runtime ceiling | EXCLUDE status |
|---|---|---|---|
| `flow/tests/adversarial-chain.test.sh::SCENARIO_COUNT=8` | 8 (pinned, ~1.0s measured) | 30s | not excluded |
| `flow/tests/escalation-hardstop-matrix.test.sh::HARDSTOP_SCENARIO_COUNT=21` | 21 (pinned, ~1.2s measured) | 30s | not excluded |
| `watch/internal/dispatch/chain*_test.go::TestChainFake_ScenarioInventoryIsFixed` | fixed inventory, pinned in-suite (~5.5s measured) | 60s | not excluded |

`run-checks.sh`'s `EXCLUDE` array is confirmed empty (`EXCLUDE=()`); every
suite above is discovered and executed on every run.

### Complete `watch/internal/dispatch/chain*_test.go` roster

The sync check's backward invariant requires every `func Test*` in
`watch/internal/dispatch/chain*_test.go` to appear somewhere in this map.
The scenario tests already cited by name in the AC tables above are not
repeated below; every remaining named test in those files is rostered here
so none can silently drop out of the map on a future rename.

| Test | Coverage note |
|---|---|
| `TestAutonomousChain_ComputedHoldNeverExecutesUnattended` | A `lean` request over a sensitive-path plan is held and never launched, approved, executed or given a worktree (#1846). |
| `TestAutonomousChain_CancelledCIStopsBeforeMerge` | Positive-chain negative branch: cancelled CI status halts before merge. |
| `TestAutonomousChain_UnresolvedReviewStopsBeforeMerge` | Positive-chain negative branch: an unresolved review halts before merge. |
| `TestAutonomousChain_NonLeanRepoConfigStopsBeforeUnattendedPlanning` | Interactive-config repo never launches unattended planning. |
| `TestAutonomousChain_StaleResumeRoutesToReplanAndCannotBeStampedFreshByAnAnswer` | A stale resume routes to replan; an answer alone cannot re-stamp it fresh. |
| `TestAutonomousChain_FailedMainSyncStopsDependentPickupAtRepoGate` | A failed main-sync result gates every dependent pickup at the repo level. |
| `TestAutonomousChain_PermissionDeniedAnswererNeverResumes` | The already-covered organization-member/read-collaborator authorization clause (#915 AC3's cited precedent). |
| `TestAutonomousChain_PipelineStageStateSurvivesReload` | Persisted pipeline-stage state survives an in-process reload (#914 AC2). |
| `TestAutonomousChain_BabysitDecisionStateSurvivesReload` | Persisted babysit-decision state survives an in-process reload (#914 AC2). |
| `TestAutonomousChain_DuplicatePlanClaimsHoldTheTicket` | #915 variant (7): duplicate healthy plan claims hold rather than dispatch. |
| `TestAutonomousChain_PlanIdentityMismatchHoldsBothClaimedTickets` | #915 variant (7): filename/front-matter identity mismatch holds both claimed tickets. |
| `TestAutonomousChain_LinkedPRBeyondFirstTwoHundredResultsStillPreventsDuplicateDispatch` | #915 variant (8): pagination beyond the first 200 results still blocks duplicate dispatch. |
| `TestAutonomousChain_OpenPRPaginationCapExhaustedHoldsPickup` | #915 variant (8): an incomplete pagination verdict holds pickup. |
| `TestAutonomousChain_PermissionProbeFetchFailureNeverResumes` | #915 variant (10): a permission-probe fetch failure never resumes. |
| `TestAutonomousChain_LocalOnlyLeanGrantNeverAuthorizesPlanning` | #915 variant (10): a local-only (unpushed) lean grant never authorizes planning. |
| `TestAutonomousChain_RemotelyRevokedLeanGrantStopsPlanning` | #915 variant (10): a remotely revoked lean grant stops planning. |
| `TestAutonomousChain_FleetKillSwitchDisabledBetweenEvaluationsIsDistinctFromFirstPassDisabled` | #915 variant (5): a fleet automerge kill-switch flip between evaluations renders a distinct reason from first-pass-disabled. |
| `TestAutonomousChain_SameTimestampReviewTieBreakDecidesReopenByReviewID` | #915 variant (2): same-timestamp review histories resolve deterministically by review ID. |
| `TestAutonomousChain_UpstreamPRReadNonzeroExitWithParseableJSONStillFails` | #915 variant (3): a non-check `gh` nonzero exit with parseable JSON remains a failure. |
| `TestChainFake_AmbiguousSuccess` | Chain-fake self-test: models an ambiguous-success (server accepted, client saw a nonzero exit) route. |
| `TestChainFake_Indeterminate` | Chain-fake self-test: models an indeterminate evidence route. |
| `TestChainFake_Truncation` | Chain-fake self-test: models a bounded-output truncation route. |
| `TestChainFake_Timeout` | Chain-fake self-test: models a deadline-exceeded route. |
| `TestChainFake_PaginationHasNextPage` | Chain-fake self-test: models an incomplete-pagination `hasNextPage` route. |
| `TestChainFake_PaginationEndCursorMalformed` | Chain-fake self-test: models a malformed pagination cursor route. |
| `TestChainFake_PaginationTotalCountExceedsCap` | Chain-fake self-test: models a pagination cap-exhaustion route. |
| `TestChainFake_PaginationNestedTruncation` | Chain-fake self-test: models nested (closing-issues) pagination truncation. |
| `TestChainFake_StateChangeBetweenEvaluations` | Chain-fake self-test: models GitHub-side state changing between first and final evaluation. |
| `TestChainGhFakeHelper` | Chain-fake harness self-test for the shared `ghWorld` fake `gh` boundary. |
| `TestChainReconcileHelper` | Chain-fake harness self-test for the shared reconciliation-state helper. |
| `TestGoldenGraph_RoundTripsThroughCollectAndDecide` | #912 AC1: the golden fixture round-trips through `CollectTickets`/`Decide` unchanged. |
| `TestGoldenGraph_PlanFrontMatterRoundTripsThroughCheckPlan` | #912 AC1: the golden fixture's plan front matter round-trips through `CheckPlan` unchanged. |
| `TestTruncateReconcileStateProducesDecodeError` | Reconciliation-state fault injection: a truncated state file produces a decode error, never a silent empty state. |

## Followups

- **#916 AC6** ("#887 is closed by this child's PR after every sibling
  closes and the parent-close audit is current") is a procedural,
  process-level criterion evaluated by Phase 9's audit against this ticket's
  `parentId: 887` front matter and the four siblings' closed state — it has
  no code-level runtime behavior a named test could assert, so it is listed
  here rather than in the AC-coverage table's `Test` column.
