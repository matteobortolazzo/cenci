package dispatch

import (
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Stage-gate skip reasons (#732). reasonStageProbeUnknown is deliberately
// distinct from reasonPipelineUnreadable: watch/docs/go-gotchas.md #598
// requires the enum switch's default to be asserted by a test, and #446
// requires content-specific assertions per failure class -- if the default
// reused reasonPipelineUnreadable, that test would pass identically after a
// regression collapsed the default into the StageProbeError branch,
// defeating its purpose.
const (
	reasonPipelineFinalized  = "pipeline finalized (reset to re-dispatch)"
	reasonPipelineUnreadable = "pipeline state unreadable"
	reasonStageProbeUnknown  = "pipeline stage probe unrecognized"
)

// Main-sync gate skip reasons (#822). reasonMainSyncUnknown is deliberately
// distinct from reasonMainSyncFailed for the same reason reasonStageProbeUnknown
// is distinct from reasonPipelineUnreadable above: a regression collapsing the
// default branch into a known case must be caught by a content-specific
// assertion (#446/#598), not silently pass.
const (
	reasonMainDiverged    = "local main diverged"
	reasonMainSyncFailed  = "local main sync failed"
	reasonMainSyncUnknown = "local main sync probe unrecognized"
)

// New gated checkout-state skip reasons (#851): a repo parked off `main`,
// detached, or configured-but-absent from disk is untrustworthy for both
// plan-freshness and pipeline-stage gating, so it gates every pickup in the
// repo exactly like reasonMainDiverged/reasonMainSyncFailed above -- each
// with its own distinct reason, per the plan's Q&A 1 resolution.
const (
	reasonMainNotMain  = "local main not on main"
	reasonMainDetached = "local main detached"
	reasonMainMissing  = "local main missing"
)

// Default-branch sync gated skip reasons (#1475), each distinct from every
// reason above so a regression collapsing one status into another is caught by
// a content-specific assertion (#446/#598). reasonMainFetchFailed is
// retryable: the next pass fetches again.
const (
	reasonMainFetchFailed          = "default branch fetch failed (retryable)"
	reasonMainNotDefault           = "local checkout not on the default branch"
	reasonMainDirty                = "local default branch has conflicting local changes"
	reasonMainDefaultBranchUnknown = "remote default branch unreadable"
)

// Repo-autonomy gate skip reasons (#851). reasonAutonomyUnknown is
// deliberately distinct from every other reason below for the same reason
// reasonMainSyncUnknown is distinct from reasonMainSyncFailed above: a
// regression collapsing the switch's default branch into a known case must
// be caught by a content-specific assertion (#446/#598). A nil
// Inputs.RepoAutonomy map, a map lookup miss, or an explicit zero-value
// RepoAutonomy("") entry all land here too, since RepoAutonomy deliberately
// has no permissive zero-value constant (types.go).
const (
	reasonAutonomyInteractive = "repo autonomy not lean"
	reasonAutonomyMissing     = "repo config missing"
	reasonAutonomyMalformed   = "repo config malformed"
	reasonAutonomyUnreadable  = "repo config unreadable"
	reasonAutonomyUnknown     = "repo autonomy probe unrecognized"
	// reasonAutonomyFetchUnconfirmed (#877) is content-distinct from every
	// reason above, including reasonAutonomyUnknown: it is not an
	// unrecognized enum value, it is the documented RepoAutonomyFetchUnconfirmed
	// classification for "no remote-confirmed object this pass" (`git fetch
	// origin` failed, the repo carries no syncs entry at all, or the remote
	// default-branch tip could not be confirmed, #903) -- explicitly retryable, since
	// the very next pass may confirm a fetch.
	reasonAutonomyFetchUnconfirmed = "remote main not fetched this pass (retryable)"
	// reasonAutonomyAttended (#1086) is content-distinct from every reason
	// above, including reasonAutonomyInteractive: it names the fleet-wide
	// planning.attended switch as the specific cause of the denial (a human
	// is at the keyboard on this machine, so unattended planning pickups are
	// suppressed here), rather than the misleading "repo autonomy not lean"
	// -- the repo IS lean; this machine's own attended flag is what narrowed
	// it. Produced only for RepoAutonomyAttended, which RunOnce's narrowing
	// step (never the probe) is the sole producer of. Deliberately does NOT
	// contain the literal phrase "planning attended mode on" -- that exact
	// phrase is reserved for narrowAutonomiesAttended's once-per-pass
	// narrowing-count log line (dispatch.go), and every per-ticket skip
	// line already carries the lazyboards-reserved " skip:" substring
	// (formatDecision), so this reason's text must never let a decision
	// line collide with a consumer's "is this the narrowing summary line"
	// substring match.
	reasonAutonomyAttended = "attended mode on for this repo"
)

// Dependency-gate skip reasons (#825). reasonDependencyStateUnknownFmt is
// deliberately distinct from both reasonDependencyWaitingFmt and
// reasonDependencyUnresolvedFmt for the same reason reasonStageProbeUnknown
// and reasonMainSyncUnknown are each distinct from their sibling reasons
// above: a regression collapsing the gate switch's default branch into a
// known case must be caught by a content-specific assertion (#446/#598), not
// silently pass.
const (
	reasonDependencyWaitingFmt      = "waiting on dependency #%d"
	reasonDependencyUnresolvedFmt   = "dependency #%d unresolved"
	reasonDependencyStateUnknownFmt = "dependency #%d state unrecognized"
	// reasonDependencyMalformedFmt (#852) names the malformed token itself
	// (already truncated to maxDependencyTokenBytes by parseDependsOn) so a
	// syntactically matching "Depends on #N" number that overflows or
	// cannot be represented is reported distinctly from every known
	// DependencyState reason above -- fails closed rather than being
	// silently dropped as "no dependency declared".
	reasonDependencyMalformedFmt = "dependency reference malformed: %q"
	// reasonNativeDependencyAnomalyFmt names a native "Blocked by" link that
	// could not be expressed as a same-repo issue number (a cross-repo link,
	// or a partially-paged blocker list; nativedeps.go). Kept distinct from
	// reasonDependencyMalformedFmt above because the two are different
	// failure classes with different operator fixes -- a malformed prose
	// reference is fixed by editing the ticket body, a cross-repo native link
	// by removing the link or moving the blocker into this repo -- and the
	// gate switch must not collapse them (#446/#598).
	reasonNativeDependencyAnomalyFmt = "native dependency unusable: %q"
)

// Plan-probe gate skip reasons (#852). reasonPlanProbeUnknown is
// deliberately distinct from every other reason here, for the same reason
// reasonStageProbeUnknown/reasonMainSyncUnknown/reasonDependencyStateUnknownFmt
// are each distinct from their siblings above: a regression collapsing the
// gate switch's default branch into a known case must be caught by a
// content-specific assertion (#446/#598), not silently pass.
const (
	reasonPlanProbeUnreadable      = "plan file unreadable"
	reasonPlanProbeMalformed       = "plan file malformed"
	reasonPlanProbeTicketIDInvalid = "plan file ticket id unresolvable"
	reasonPlanProbeStale           = "plan staleness could not be determined"
	reasonPlanProbeUnknown         = "plan probe unrecognized"
	// reasonPlanProbeAmbiguous (#884, AC3/AC4) fires when two or more
	// claims (any mix of healthy/broken) attribute themselves to one plan
	// key -- never resolved first-wins.
	reasonPlanProbeAmbiguous = "plan file ambiguous: multiple claims for this ticket"
	// reasonPlanProbeIdentityMismatch (#884, Q2) fires when a plan file's
	// numeric filename prefix and front-matter ticketId disagree (or the
	// ticketId is missing entirely, Q4) -- both the filename claim and the
	// front-matter claim are held with this same reason.
	reasonPlanProbeIdentityMismatch = "plan file ticket identity mismatch"
	// reasonPlanProbePathAnomaly (#884) fires when a .plans entry
	// attributable to this ticket by filename is not a regular file (a
	// symlink, a directory, or other non-regular entry).
	reasonPlanProbePathAnomaly = "plan file path anomaly"
)

// Plan-inventory gate skip reasons (#884). reasonPlanInventoryUnknown is
// deliberately distinct from reasonPlanInventoryUnreadable/
// reasonPlanInventoryPartial for the same reason reasonPlanProbeUnknown is
// distinct from its siblings above: a regression collapsing the gate
// switch's default branch into a known case must be caught by a
// content-specific assertion (#446/#598).
const (
	reasonPlanInventoryUnreadable = "plan inventory directory unreadable"
	reasonPlanInventoryPartial    = "plan inventory directory partially read"
	reasonPlanInventoryUnknown    = "plan inventory probe unrecognized"
)

// Capacity-gate skip reasons (#1218). reasonContainerSessionProbeUnknown is
// deliberately distinct from reasonContainerSessionProbeFailed for the same
// reason reasonPlanInventoryUnknown is distinct from its siblings above: a
// regression collapsing the gate switch's default branch into a known case
// must be caught by a content-specific assertion (#446/#598).
// reasonConcurrencyCapOrphansFmt takes the orphaned container session count.
const (
	reasonContainerSessionProbeFailed  = "container session probe failed"
	reasonContainerSessionProbeUnknown = "container session probe unrecognized"
	reasonConcurrencyCap               = "concurrency cap reached"
	reasonConcurrencyCapOrphansFmt     = "concurrency cap reached (%d orphaned container sessions)"
)

// Admission skip reasons (#1469), the refusals of the capacity ledger's Admit
// after Decide: the repo's own ceiling (also Decide's own per-repo pre-filter),
// the machine slots kept free for babysit repairs (#1714, also Decide's own
// pre-filter after the machine cap), and why the host's load could not be
// known. A refusal for a worker already holding the ticket (`worker already
// reserved`) or a babysit repair writing the ticket's branch (`branch writer
// active`) carries the ledger's own string (capacity.Reason*), one definition
// shared with babysit's capacity wait reasons.
// The formats take the ledger path and reason, the observation that was
// unavailable, and the limits reason.
const (
	reasonRepoConcurrencyCap = capacity.ReasonRepoCap
	reasonRepairReserve      = capacity.ReasonRepairReserve

	reasonCapacityLedgerUnreadableFmt       = "capacity ledger unreadable: %s: %s"
	reasonCapacityObservationUnavailableFmt = "capacity observation unavailable: %s"
	reasonCapacityLimitsUnreadableFmt       = "capacity limits unreadable: %s"
)

// Memory-headroom gate skip reasons (#1290). reasonMemoryProbeUnknown is
// deliberately distinct from reasonMemoryProbeFailed for the same reason
// reasonContainerSessionProbeUnknown is distinct above (#446/#598).
// reasonMemoryHeadroomFmt takes the threshold percent, the repo, and the used
// percent of the repo's most-loaded limited container.
const (
	reasonMemoryHeadroomFmt  = "memory headroom below %d%% (%s container at %d%%)"
	reasonMemoryProbeFailed  = "memory probe failed"
	reasonMemoryProbeUnknown = "memory probe unrecognized"
)

// reasonOOMBackoffFmt (#1291) takes the minutes left of the post-OOM-retry
// backoff, rounded up to a whole minute (minimum 1).
const reasonOOMBackoffFmt = "oom backoff (%dm left)"

// Session-eligibility gate skip reasons (#1464), one per SessionEligibility
// failure class plus a distinct one for an unrecognized value (#446/#598).
// sessionSkipSentinels (session.go) maps the first three to their sentinels.
const (
	reasonSessionUnconfigured       = "session unconfigured"
	reasonSessionAbsent             = "session absent"
	reasonSessionProbeFailed        = "session probe failed"
	reasonSessionEligibilityUnknown = "session eligibility unrecognized"
)

// Plan-authorization hold reasons (#1464). The texts match the pipeline
// package's ErrAuthorization* sentinels, so the dispatch log and a refused
// `cenci pipeline plan --approve` name a hold the same way. noteLegacyApproval
// is a Decision.Note on an admitted dispatch, never a skip reason.
//
// A held plan's skip line is reasonAuthorizationHeldFmt over the record's
// summary (#1695): `awaiting human plan review (<codes>[: <up to three matches>
// [, +<n> more]])`, or `(reason unrecorded)` for a hold with no reason. The
// `plan stale, re-plan blocked: ` prefix carries the same suffix.
// reasonAuthorizationHeld is the sentinel text the line starts with.
const (
	reasonAuthorizationHeld       = "awaiting human plan review"
	reasonAuthorizationHeldFmt    = reasonAuthorizationHeld + " (%s)"
	reasonAuthorizationChanged    = "plan changed since approval"
	reasonAuthorizationUnrecorded = "plan authorization unrecorded (legacy plan; run cenci dispatch approve)"
	reasonAuthorizationUnreadable = "plan authorization unreadable"
	noteLegacyApproval            = "legacy approval (unrecorded provenance)"
)

// Resume-gate skip reasons (#827). reasonAnswerProbeUnknown is deliberately
// distinct from the enumerated probe-class reasons below, for the same
// reason reasonStageProbeUnknown is distinct from reasonPipelineUnreadable
// above: a regression collapsing the switch's default branch into a known
// case must be caught by a content-specific assertion (#446/#598). A map
// miss in Inputs.Answers (an `Input Needed` ticket resolveAnswerProbes never
// covered this pass) also lands here, since AnswerProbe deliberately has no
// permissive zero-value constant (types.go).
const (
	reasonAnswerWaiting         = "escalation still awaiting a human answer"
	reasonAnswerUnresolved      = "escalation answer probe failed"
	reasonAnswerProbeUnknown    = "escalation answer probe unrecognized"
	reasonDraftNotAwaitingInput = "draft not awaiting input"
	// The two #2081 reasons: an unattended run already stopped this ticket, so
	// only an attended re-run moves it on.
	reasonPlanStoppedAtInputNeeded = "plan ready but stopped at Input Needed; re-run /cenci:implement attended"
	reasonAnswerGateStopped        = "escalation resume ended by a gate stop"
)

// reasonAnswerCommentIDMissing (#910) is the skip for an Answered resume whose
// answering comment ID is missing, zero or negative: the resume launch names
// that one comment to the session, so a resume that cannot name it never
// launches. Content-distinct from every reason above (#446/#598); it is
// checked after resumeGateSkip, not inside its closed-set switch.
const reasonAnswerCommentIDMissing = "escalation answer comment id missing"

// Anchor-identity skip reasons (#849): resumeGateSkip's dedicated cases for
// AnswerProbeAnchorUnset/AnswerProbeAnchorMismatch, each content-distinct
// from reasonAnswerProbeUnknown and from each other (#446/#598).
const (
	reasonAnswerAnchorUnset    = "escalation anchor missing or malformed"
	reasonAnswerAnchorMismatch = "escalation anchor comment not found or nonce mismatch"
)

// Write-permission gate skip reasons (#882): resumeGateSkip's dedicated
// cases for every AnswerProbe permission-failure class, each
// content-distinct from every other reason in this file and from each other
// (#446/#598) -- a regression collapsing any two of these into the same
// string must be caught by an exact-string assertion, not a bare
// non-empty check.
const (
	reasonAnswerUnauthorized           = "replying login lacks current repository write permission"
	reasonAnswerPermissionLoginInvalid = "replying login shape invalid"
	reasonAnswerPermissionAPIError     = "write-permission probe failed"
	reasonAnswerPermissionTimeout      = "write-permission probe timed out"
	reasonAnswerPermissionTruncated    = "write-permission probe response truncated"
	reasonAnswerPermissionMalformed    = "write-permission probe response malformed"
	reasonAnswerPermissionMissingField = "write-permission probe response missing permission field"
	reasonAnswerPermissionUnknownValue = "write-permission probe returned unrecognized value"
	reasonAnswerPermissionCapExhausted = "write-permission lookup cap reached"
)

// Planning trust gate skip reasons (#847), one per PlanningTrust failure
// class plus a distinct one for a map miss or unrecognized value, each
// content-distinct from every other reason in this file (#446/#598). A held
// re-plan composes these behind "plan stale, re-plan blocked: ". Reasons name
// only the numeric comment ID, never a login or body text.
const (
	reasonPlanningAuthorDenied              = "planning held: ticket author lacks write permission"
	reasonPlanningCommentDeniedFmt          = "planning held: comment %d author not trusted"
	reasonPlanningTrustUnresolved           = "planning held: ticket trust unresolved"
	reasonPlanningTrustPermissionUnresolved = "planning held: ticket trust permission unresolved"
	reasonPlanningTrustUnknown              = "planning held: ticket trust probe unrecognized"
)

// reasonReplanBlockedFmt composes a re-plan denial with the staleness fact
// (#851, #847).
const reasonReplanBlockedFmt = "plan stale, re-plan blocked: %s"

// Open-PR-inventory-completeness gate skip reasons (#881).
// reasonOpenPRProbeUnknown is deliberately distinct from every other reason
// here, for the same reason reasonStageProbeUnknown/reasonMainSyncUnknown/
// reasonPlanProbeUnknown are each distinct from their siblings above: a
// regression collapsing the switch's default branch into a known case must
// be caught by a content-specific assertion (#446/#598).
const (
	reasonOpenPRCapExhausted = "open PR state incomplete: pagination cap exhausted"
	reasonOpenPRTruncated    = "open PR state incomplete: closing-issue references truncated"
	reasonOpenPRMalformed    = "open PR state unreadable: malformed page"
	reasonOpenPRTimeout      = "open PR state unreadable: probe timed out"
	reasonOpenPRUnreadable   = "open PR state unreadable: pagination failed"
	reasonOpenPRProbeUnknown = "open PR probe unrecognized"
)

// Agent-capability gate (#1215): dispatch launches only the built-in
// "implement" workflow, so a primary agent without that capability skips the
// ticket with an explicit reason that names the agent as trimmed.
const (
	dispatchWorkflow                     = "implement"
	reasonAgentNoBuiltinWorkflowFmt      = "agent %q has no built-in %q workflow"
	reasonCodexImplementationUnsupported = "implementation client \"codex\" does not support unattended plan pickup"
)

// Inputs is the full, explicit input to Decide. Now is an injected clock value
// and Snapshot is nil when the daemon is unreachable — both keep Decide pure.
type Inputs struct {
	Tickets     []Ticket
	Plans       []Plan
	Snapshot    *watch.StateSnapshot // nil ⇒ daemon unreachable
	Budgets     BudgetProvider
	Now         time.Time // injected clock value
	CurrentUser string    // active gh login; tickets must be solely assigned to it
	Config      Config

	// DailyQuota (#1566) is the once-per-pass read of the persisted daily launch
	// count, resolved by applyDispatch before Decide runs so the gate stays pure.
	// It is consulted only when Config.DailyQuota is set; a set quota with a
	// zero-value state is denied, never permitted.
	DailyQuota DailyQuotaState

	// Answers maps planKey(repo, number) -> the resolved AnswerProbe for
	// every ticket that carried `Input Needed` this pass (#827), resolved by
	// resolveAnswerProbes (resume.go) before Decide is ever called -- all
	// I/O for the probe happens in RunOnce, never inside this gate chain
	// (Decide's own purity contract). A ticket not present in this map (any
	// non-`Input Needed` ticket) is simply never a resume candidate. As of
	// #882, a qualifying comment's author association alone is no longer
	// sufficient: resolveAnswerProbes also resolves the replying login's
	// CURRENT repository write permission (permission.go) before this map
	// can ever record AnswerProbeAnswered -- every permission-failure class
	// (denied, invalid login, API error, timeout, truncated, malformed,
	// missing field, unrecognized value, per-repo cap exhausted) has its own
	// distinct AnswerProbe value and resumeGateSkip reason.
	Answers map[string]AnswerProbe

	// AnswerCommentIDs maps planKey(repo, number) -> the ID of the comment that
	// answered the ticket's escalation (#910), resolved by resolveAnswerProbes
	// next to Answers and recorded ONLY for an AnswerProbeAnswered ticket. A
	// parallel map rather than a widened AnswerProbe, so the closed-set
	// resumeGateSkip switch and every AnswerProbe comparison stay unchanged.
	// Decide skips a resume whose entry is missing, zero or negative
	// (reasonAnswerCommentIDMissing) and carries a positive one into
	// Decision.AnswerCommentID. The ID is a pointer for the launched session
	// to re-verify, never authorization.
	AnswerCommentIDs map[string]int64

	// RepoAutonomy maps repo -> the resolved RepoAutonomy for that repo this
	// pass (#851, #877), resolved by probeRepoAutonomies (autonomy.go) before
	// Decide is ever called -- all I/O for the probe happens in RunOnce,
	// never inside this gate chain (Decide's own purity contract, mirroring
	// Answers above). Consulted only when Config.PlanRefined is true AND the
	// ticket is a fresh Refined planning candidate or an autonomous re-plan
	// candidate -- never for an ordinary already-Planned dispatch, and never
	// at all when PlanRefined is false (dispatch.planRefined remains the
	// fleet kill switch, but repo-lean alone never authorizes planning).
	//
	// #877: every non-fetch-unconfirmed value here is remote-confirmed --
	// probeRepoAutonomies only ever probes at a repo's confirmed AutonomyRef
	// (mainSyncResult.AutonomyRef: the object ID of the remote default branch's tip,
	// confirmed against `git ls-remote` this pass, #903), never a bare local
	// ref that could be stale or unpushed. A repo whose fetch did not succeed
	// this pass, whose remote default-branch tip could not be confirmed (a deleted or
	// renamed remote default branch, a stale tracking ref), or that carries no syncs
	// entry at all resolves RepoAutonomyFetchUnconfirmed -- the probe never
	// ran, and the gate denies with its own explicitly retryable reason,
	// distinct from every other denial.
	RepoAutonomy map[string]RepoAutonomy

	// PlanProbes maps planKey(repo, ticketId) -> the resolved PlanProbe for
	// every plan file ReadPlans encountered this pass (#852), resolved
	// entirely inside the collector -- Decide only ever reads this map, it
	// never does I/O itself (Decide's own purity contract, mirroring
	// Answers above). A ticket with no entry here is the true "verified
	// absent" case (PlanProbeAbsent, the zero value).
	PlanProbes map[string]PlanProbe

	// PlanInventories maps repo -> the resolved PlanInventory for that
	// repo's `.plans` directory read this pass (#884), resolved entirely
	// inside the collector (readPlansForRepos) -- Decide only ever reads
	// this map, it never does I/O itself (Decide's own purity contract,
	// mirroring PlanProbes above). A repo with no entry here (a nil map, or
	// a map lookup miss) is the permissive zero value (PlanInventoryVerified),
	// mirroring RepoAutonomy's own map-miss convention documented at
	// types.go.
	PlanInventories map[string]PlanInventory

	// OrphanedContainerSessions is the number of distinct (tmux socket, launch
	// ID) launches (or (tmux socket, pane) pairs for processes without a launch
	// ID) `cenci sandbox reap-orphans` would classify as dead reap targets
	// across every sandbox container (#1218, #1252), added to
	// Snapshot.Summary.Running at the capacity gate. ContainerSessionProbe
	// says whether that count is trustworthy. Both are resolved by
	// resolveContainerSessions (containers.go) before Decide is ever called --
	// all I/O for the probe happens in RunOnce, never inside this gate chain
	// (Decide's own purity contract, mirroring PlanInventories above).
	OrphanedContainerSessions int
	ContainerSessionProbe     ContainerSessionProbe

	// RepoMemory maps repo -> that repo's most-loaded limited container
	// reading this pass (#1290), resolved by resolveMemoryHeadroom
	// (containers.go) before Decide is ever called. A missing entry is the
	// permissive zero value.
	RepoMemory map[string]RepoMemory

	// OOMBackoffSince maps planKey(repo, ticketId) -> the time the reconciler
	// last recovered that ticket as an OOM kill (#1291), loaded by RunOnce from
	// reconcile.json before Decide is ever called (Decide does no I/O). A
	// ticket with no entry (a nil map, an ordinary retry) is never gated; with
	// Config.OOMBackoff <= 0 the gate is disabled.
	OOMBackoffSince map[string]time.Time

	// SessionEligibility maps repo -> that repo's session verdict this pass
	// (#1464), resolved by resolveSessionEligibility (session.go) before Decide
	// is ever called. A missing entry is permissive, mirroring RepoMemory; the
	// spawn loop still launches only for an explicit SessionEligible.
	SessionEligibility map[string]SessionEligibility

	// PlanningTrust maps planKey(repo, number) -> the planning trust verdict
	// (#847) for every unattended planning pickup or re-plan candidate,
	// resolved by resolvePlanningTrust (planningtrust.go) before Decide is
	// ever called. Unlike RepoMemory a missing entry is NOT permissive: a
	// candidate with no entry is held as "ticket trust probe unrecognized".
	// Never consulted for ordinary Planned dispatch or a resume.
	PlanningTrust map[string]PlanningTrustProbe
}

func configuredModes(cfg Config) localmode.Index {
	modes := localmode.Index{}
	for _, repo := range cfg.Repos {
		modes.Add(repo.Repo, repo.Mode, repo.Agent, repo.PlanAgent, repo.ImplementAgent)
	}
	return modes
}

// Decide is pure: identical Inputs yield an identical ordered []Decision with no
// I/O. Tickets are evaluated in ascending number order; every ticket yields
// exactly one Decision. The first failing gate wins the skip reason.
func Decide(in Inputs) []Decision {
	return decide(in, configuredModes(in.Config))
}

func decide(in Inputs, modes localmode.Index) []Decision {
	tickets := make([]Ticket, len(in.Tickets))
	copy(tickets, in.Tickets)
	sort.Slice(tickets, func(i, j int) bool { return tickets[i].Number < tickets[j].Number })

	// Match a plan to a ticket by (repo, ticketId) — issue numbers are only
	// unique within a repo, so a bare ticketId would collide across repos.
	// First wins on duplicates. indexPlans is shared with RunOnce/
	// resolveAnswerProbes (#849) so both consumers agree on exactly the same
	// "which plan belongs to this ticket" rule.
	planByTicket := indexPlans(in.Plans)

	// Running tallies so a single pass never over-commits beyond caps, plus the
	// per-parent record of children dispatched this pass (sibling serialization).
	// The parent key is (repo, parentId) so parents don't collide across repos.
	dispatchedThisPass := 0
	dispatchedByRepo := map[string]int{}
	dispatchedChildByParent := map[string]int{}

	// Machine-local pickup filters (#1385), resolved once per pass from the
	// user config's repos (last entry wins on a duplicated repo, like
	// buildSessionByRepo). Filters gate launch eligibility only: the full
	// ticket inventory still feeds dependency and sibling checks below.
	filterByRepo := buildFilterByRepo(in.Config.Repos)

	decisions := make([]Decision, 0, len(tickets))
	for _, t := range tickets {
		d := decideTicket(t, in, planByTicket, filterByRepo, modes.For(t.Repo), dispatchedThisPass, dispatchedByRepo[t.Repo], dispatchedChildByParent)
		if d.Action == ActionDispatch {
			dispatchedThisPass++
			dispatchedByRepo[t.Repo]++
			if d.Plan != nil && d.Plan.IsChild {
				dispatchedChildByParent[planKey(t.Repo, d.Plan.ParentID)] = t.Number
			}
		}
		decisions = append(decisions, d)
	}
	return decisions
}

// planKey namespaces a ticket/parent id by its repo so ids from different repos
// never collide.
func planKey(repo string, id int) string {
	return repo + "#" + strconv.Itoa(id)
}

func solelyAssignedTo(assignees []string, login string) bool {
	return login != "" && len(assignees) == 1 && strings.EqualFold(assignees[0], login)
}

// indexPlans builds a plan lookup keyed by planKey(repo, ticketId), first
// wins on duplicates (#849): shared by Decide (matching a plan to each
// ticket in the pure gate chain) and RunOnce/resolveAnswerProbes (matching a
// plan to look up its escalation anchor fields for the REST probe), so both
// consumers agree on exactly the same "which plan belongs to this ticket"
// rule.
func indexPlans(plans []Plan) map[string]*Plan {
	m := make(map[string]*Plan, len(plans))
	for i := range plans {
		p := &plans[i]
		key := planKey(p.Repo, p.TicketID)
		if _, ok := m[key]; !ok {
			m[key] = p
		}
	}
	return m
}

func decideTicket(t Ticket, in Inputs, planByTicket map[string]*Plan, filterByRepo map[string]RepoFilter, mode localmode.Policy, dispatchedThisPass, dispatchedThisRepo int, dispatchedChildByParent map[string]int) Decision {
	skip := func(reason string) Decision {
		return Decision{Ticket: t, Action: ActionSkip, Reason: reason}
	}

	// A machine-local revocation holds every pickup, including a resume.
	if reason := mode.WorkHold(); reason != "" {
		return skip(reason)
	}
	// Pickup rule 0: local default-branch sync (#822, #1475). Evaluated first,
	// before every other gate -- plan freshness (CommitsBehind) and the
	// pipeline stage gate are both computed against the local tree, so nothing
	// downstream in this chain is trustworthy when the default branch failed
	// to sync. A repo whose sync was never attempted or itself skipped
	// (MainSyncSkipped, the zero value) is deliberately left ungated; a failed
	// fetch (MainSyncFetchFailed, retryable next pass) is gated since #1475.
	if reason, gated := mainSyncSkip(t); gated {
		return skip(reason)
	}

	// Pickup rule 0.5: plan inventory (#884, Q5). Evaluated immediately
	// after the local-main-sync gate and before the plan lookup: an
	// unreadable or mid-enumeration-partial `.plans` directory can never
	// prove absence for ANY ticket in the repo, so it holds every ticket in
	// that repo -- ordinary Planned dispatch, resume, and planning pickup
	// alike, not merely the ticket whose own plan file happened to be
	// unreadable.
	if reason, gated := planInventorySkip(in.PlanInventories[t.Repo]); gated {
		return skip(reason)
	}

	// Pickup rule 0.75: machine-local filter (#1385). Evaluated right after
	// the plan-inventory gate and before the resuming/planning flags and the
	// plan-probe gate, so one pure gate covers every pickup path (Planned,
	// Refined planning, stale-plan re-plan, answered Input Needed resume) and
	// an excluded ticket never reaches a later gate -- it takes no capacity or
	// quota and triggers no claim, comment or window. The two earlier gates keep
	// precedence. A repo with no filter is unrestricted (the zero RepoFilter).
	if reason, excluded := filterSkip(filterByRepo[t.Repo], t); excluded {
		return skip(reason)
	}

	// Pickup rule 0.8: default label hold (#1783). Evaluated right after the
	// machine-local filter, so a ticket the filter already excludes keeps its
	// `filter:` reason, and before every later gate on every pickup path: a ticket
	// carrying Manual, Host, Followup or epic (any letter case) is a human's or
	// another machine's work, and unattended dispatch never claims it, takes
	// capacity or quota for it, or edits it. A positive labelsAll/labelsAny entry
	// naming the label releases it. The closed-children parent hold is the other
	// half of the default hold and lives in rule 3.5.
	if reason, held := defaultHoldSkip(filterByRepo[t.Repo], t); held {
		return skip(reason)
	}

	// resuming (#827) is true when this ticket carries `Input Needed`: the
	// unattended planner escalated it and stopped cleanly, and it is a
	// dispatch candidate again once a human answers. Swaps only rule 1's
	// board-state check and rule 3's plan-status check below (an escalated
	// ticket never carries `Planned`, and its plan is `awaiting-input`, not
	// `planned`); skips rule 4 freshness entirely; every other gate
	// (assignee, dependency, sibling, capacity/budget) is shared verbatim
	// with the ordinary path, because it is literally the same code.
	resuming := hasLabel(t.Labels, labelInputNeeded)
	splitClients := mode.HasStageAgents()

	// Plan lookup is hoisted above rule 1 (#828, pure map read, no I/O and no
	// behavior change) so `planning` can be computed before the board-state
	// gate: a Refined ticket with no plan must be admitted past rule 1
	// instead of being turned away as "not Planned".
	plan := planByTicket[planKey(t.Repo, t.Number)]

	// Plan-probe gate (#852), evaluated immediately after the plan lookup
	// and BEFORE planning (below) is computed: a plan file that exists but
	// is broken in some way (unreadable, malformed front matter, an
	// unresolvable ticket id) must never be treated as "no plan file" and
	// fall through into the stage-aware planning-pickup gate as a fresh
	// planning candidate (AC4, the ticket's headline regression) -- that
	// would launch a spurious/duplicate planning session on top of a plan
	// file that is simply mid-write or otherwise broken. A verified-absent
	// plan (PlanProbeAbsent, the zero value -- no entry in PlanProbes at
	// all) and a healthy plan (PlanProbeOk) both pass through unaffected,
	// as does a staleness-calculation error (PlanProbeStalenessError,
	// handled separately at rule 4 below, since content-trust and
	// staleness are distinct failure classes).
	if reason, gated := planProbeSkip(in.PlanProbes[planKey(t.Repo, t.Number)]); gated {
		return skip(reason)
	}

	// planning (#828) is true when this ticket is a fresh stage-aware
	// planning candidate: dispatch.planRefined is on, it carries Refined but
	// not yet Planned, and no plan file has been matched to it yet.
	// Deliberately implies plan == nil (mirrors resuming's shape above) --
	// every gate below that dereferences plan guards on !planning (or
	// plan != nil) accordingly. The sibling case -- an existing but stale
	// plan re-planned autonomously -- is the separate replanning flag
	// computed at rule 4 below; Decision.Planning is set on both paths, but
	// only replanning also sets Decision.Replan.
	planning := !resuming && in.Config.PlanRefined && plan == nil &&
		hasLabel(t.Labels, labelRefined) && !hasLabel(t.Labels, labelPlanned)

	// Per-repository lean-authorization gate (#851): a fresh Refined
	// planning candidate additionally requires the repo's own committed
	// `planning.autonomy` to resolve lean -- dispatch.planRefined (the fleet
	// kill switch) is necessary but no longer sufficient. Evaluated here,
	// immediately after planning is determined and before every board-state
	// gate below, so a denial reports its own specific reason rather than
	// falling through to "not Planned". Never consulted for an ordinary
	// already-Planned ticket (planning is false there).
	if planning {
		if reason, gated := autonomyGateSkip(in.RepoAutonomy[t.Repo]); gated {
			return skip(reason)
		}
		// Planning trust gate (#847), right after the autonomy gate. Only a
		// real candidate (planningTrustCandidate, shared with the probe)
		// consults the trust map here; any other ticket falls through to the
		// board-state and assignee gates below with today's reasons
		// ("already Working", "assigned to @x", ...).
		if planningTrustCandidate(t, in, plan, filterByRepo[t.Repo]) {
			if reason, gated := planningTrustSkip(in.PlanningTrust, planKey(t.Repo, t.Number)); gated {
				return skip(reason)
			}
		}
	}

	// Pickup rule 1: board state.
	if !resuming && !planning && !hasLabel(t.Labels, "Planned") {
		return skip("not Planned")
	}
	if hasLabel(t.Labels, "Working") {
		return skip("already Working")
	}
	if hasLabel(t.Labels, "Blocked") {
		return skip("blocked")
	}
	// Open-PR-inventory-completeness gate (#881), evaluated immediately
	// before the ordinary HasOpenPR check below: a non-complete probe means
	// t.HasOpenPR could not actually be proven false, so it must never fall
	// through to that check on unverified input -- an affected repo reports
	// this one uniform reason across all its tickets.
	if reason, gated := openPRGateSkip(t); gated {
		return skip(reason)
	}
	if t.HasOpenPR {
		return skip("open PR exists")
	}
	if in.Config.PipelineStageGate {
		if reason, gated := stageGateSkip(t); gated {
			return skip(reason)
		}
	}

	// Pickup rule 2: exclusive human ownership. Multiple assignees are
	// intentionally ambiguous even when CurrentUser is among them.
	switch len(t.Assignees) {
	case 0:
		return skip("unassigned")
	case 1:
		if !solelyAssignedTo(t.Assignees, in.CurrentUser) {
			return skip("assigned to @" + t.Assignees[0])
		}
	default:
		return skip("multiple assignees")
	}

	// Pickup rule 3: a matching plan exists, in the status this path expects
	// -- except for a planning candidate, which by definition (above) has no
	// matched plan yet and skips this check entirely rather than terminally
	// "no plan file".
	if plan == nil {
		if !planning {
			return skip("no plan file")
		}
	} else if resuming {
		if plan.Status != "awaiting-input" {
			// #2081: a plan dispatch would launch, still at Input Needed, is a
			// stopped run. Heal B leaves it there, so say how to proceed.
			if plan.Status == "planned" {
				if _, _, gated := authorizationSkip(t, plan); !gated {
					return skip(reasonPlanStoppedAtInputNeeded)
				}
			}
			return skip(reasonDraftNotAwaitingInput)
		}
	} else if plan.Status != "planned" {
		return skip("plan not ready")
	}

	// Pickup rule 3.5: parent gate (#1616, #1783). A ticket with an open native
	// sub-issue is a split or tracking parent, and one whose sub-issues are all
	// closed (`default hold: parent with only closed sub-issues`) is a finished
	// one that ships no PR of its own; none of the four pickup paths may launch
	// either, and no positive filter releases the closed-children hold. A ticket
	// whose sub-issue state is unreadable is held too. It is a dependency-class
	// gate (like rule 5) but cannot sit beside it: it must precede the resume
	// answer gate and the re-plan trust gate below, which a parent must never
	// reach. It follows rules 1-3 so a parent that is not a pickup candidate keeps
	// its existing reason ("not Planned", "already Working", "unassigned", ...),
	// and it precedes every slot, quota and probe-backed gate. A planning
	// candidate that is a parent is not a planning trust candidate either
	// (planningTrustCandidate), so it never takes a trust probe.
	if reason, gated := parentGateSkip(t); gated {
		return skip(reason)
	}

	// Resume-only gate (#827): does the ticket's comment thread hold a human
	// answer to its escalation? Zero I/O here -- the probe was already
	// resolved by resolveAnswerProbes/RunOnce before Decide was ever called
	// (Decide's own purity contract, mirroring dependencyGateSkip's doc
	// comment above).
	if resuming {
		if reason, gated := resumeGateSkip(t, in.Answers[planKey(t.Repo, t.Number)]); gated {
			return skip(reason)
		}
		// #910: an Answered probe must also carry the answering comment's
		// ID, because the resume launch names that one comment to the
		// session (dispatchTicketArg). A map miss, zero or negative ID fails
		// closed here -- a separate check AFTER resumeGateSkip, so the
		// closed-set probe switch stays untouched and every non-answered
		// probe keeps its own reason.
		if in.AnswerCommentIDs[planKey(t.Repo, t.Number)] <= 0 {
			return skip(reasonAnswerCommentIDMissing)
		}
		if splitClients {
			if reason, gated := autonomyGateSkip(in.RepoAutonomy[t.Repo]); gated {
				return skip("resume blocked: " + reason)
			}
		}
	}

	// Pickup rule 4: plan freshness. Deliberately skipped when resuming,
	// mirroring CheckPlan's own awaiting-input-before-planIsStale
	// short-circuit (watch/internal/pipeline/planfile.go:165-173): a draft
	// that waited days on a human is almost always commits-behind, and
	// applying this gate here would mean it could never re-resume. Also
	// skipped when planning: a planning candidate has no matched plan (nil),
	// so there is nothing to measure staleness against. When the plan IS
	// stale, dispatch.planRefined off keeps today's terminal skip byte-
	// identical ("plan stale, re-plan"); on, it turns into an actionable
	// autonomous re-plan (#828) -- replanning falls through the remaining
	// gates instead of terminating here.
	replanning := false
	if !resuming && !planning {
		// A staleness-calculation error (#852 AC5) must never resolve to
		// unknown-fresh: it is checked alongside the CommitsBehind
		// comparison, inside this same !resuming && !planning guard, so it
		// never gates a resuming ticket (mirroring CheckPlan's own
		// awaiting-input-before-planIsStale short-circuit) and never
		// applies to a planning candidate (which has no matched plan to
		// measure staleness against in the first place).
		if reason, gated := planStalenessSkip(in.PlanProbes[planKey(t.Repo, t.Number)]); gated {
			return skip(reason)
		}
		if plan.CommitsBehind > in.Config.PlanStalenessTolerance {
			if !in.Config.PlanRefined {
				return skip("plan stale, re-plan")
			}
			// Per-repository lean-authorization gate (#851): an autonomous
			// re-plan is subject to the same repo-lean requirement as a fresh
			// planning pickup above. A denial composes the staleness fact with
			// the autonomy reason, rather than either the flag-off literal
			// "plan stale, re-plan" (which would misleadingly imply the flag
			// itself is off) or the bare autonomy reason alone (which would lose
			// the staleness context).
			if reason, gated := autonomyGateSkip(in.RepoAutonomy[t.Repo]); gated {
				return skip(fmt.Sprintf(reasonReplanBlockedFmt, reason))
			}
			// Planning trust gate (#847) on the re-plan path, right after its
			// autonomy gate: every gate that planningTrustCandidate checks has
			// already passed by here, so the trust map is consulted directly
			// and a map miss fails closed.
			if reason, gated := planningTrustSkip(in.PlanningTrust, planKey(t.Repo, t.Number)); gated {
				return skip(fmt.Sprintf(reasonReplanBlockedFmt, reason))
			}
			// An autonomous re-plan refreshes released bytes only (#2081): it
			// never discards a review hold, nor replaces a plan that is edited or
			// unrecorded below plan_approved.
			if reason, _, gated := authorizationSkip(t, plan); gated {
				return skip(fmt.Sprintf(reasonReplanBlockedFmt, reason))
			}
			// Split planning additionally never resets a pipeline that has
			// already started implementation.
			if splitClients && t.DispatchReplanHold != "" {
				return skip(fmt.Sprintf(reasonReplanBlockedFmt, t.DispatchReplanHold))
			}
			replanning = true
		}
	}

	// Pickup rule 5: ticket dependency gate (#825), over the merged union of
	// native blocked-by links and legacy "Depends on #N" lines. A plan written
	// before its dependency merges is stale on arrival, so this sits right
	// after plan freshness -- see dependencyGateSkip's doc comment.
	if reason, gated := dependencyGateSkip(t); gated {
		return skip(reason)
	}

	// Pickup rule 6: serialize siblings — at most one child per parent active.
	// No-ops for a planning candidate (plan == nil, #828 Q2/Risks: sibling
	// serialization is derived from the plan file, which doesn't exist yet
	// for a Refined-with-no-plan ticket -- documented limitation, not a bug).
	if plan != nil && plan.IsChild {
		if m, blocked := blockingSibling(t, plan, in, dispatchedChildByParent); blocked {
			return skip(fmt.Sprintf("waiting on sibling #%d", m))
		}
	}

	// Pickup rule 6.5: OOM backoff (#1291). A ticket the reconciler just
	// recovered as an OOM kill waits Config.OOMBackoff before it is picked up
	// again, so recovered tickets spread out instead of re-launching together.
	// It runs ahead of every fleet-wide gate below (including "daemon
	// unreachable") and applies to every pickup type that reaches it; a ticket
	// with no entry (an ordinary retry) is never gated.
	if since, ok := in.OOMBackoffSince[planKey(t.Repo, t.Number)]; ok {
		if reason, gated := oomBackoffSkip(since, in.Config.OOMBackoff, in.Now); gated {
			return skip(reason)
		}
	}

	// Capacity/budget gates, in order.
	if in.Snapshot == nil {
		return skip("daemon unreachable")
	}
	if in.Snapshot.Summary.NeedInput >= in.Config.NeedInputThreshold {
		return skip("need-input pause")
	}
	if reason, gated := containerSessionProbeSkip(in.ContainerSessionProbe); gated {
		return skip(reason)
	}
	if reason, gated := memoryHeadroomSkip(in.Config.MemoryHeadroom, t.Repo, in.RepoMemory[t.Repo]); gated {
		return skip(reason)
	}
	// Session eligibility (#1464), before the cap check so a repo whose session
	// cannot take a launch never holds a slot another repo could use. Applies
	// to every pickup type: each one launches into the repo's session.
	if reason, gated := sessionEligibilitySkip(in.SessionEligibility, t.Repo); gated {
		return skip(reason)
	}
	// Plan-authorization hold (#1464), also before the cap check. Ordinary
	// Planned dispatch only: an answered `Input Needed` draft and a fresh
	// planning pickup carry no record by design (Phase 1 records one when it
	// persists the plan), and an autonomous re-plan already passed this check
	// at rule 4 (#2081). Deliberately not behind Config.PipelineStageGate: the
	// kill switch turns off the stage gate, never the human-review hold.
	var note string
	if !resuming && !planning && !replanning {
		reason, n, gated := authorizationSkip(t, plan)
		if gated {
			return skip(reason)
		}
		note = n
	}
	// The cap gate: the repo's own ceiling against this pass's dispatches into the
	// repo first (#1469), then the machine ceiling, then the machine slots kept
	// free for babysit repairs (#1714). The repo check sits inside this slot so a
	// capped repo's later tickets never use the machine slots another repo needs;
	// the ledger's Admit stays the authoritative check and adds the entries other
	// launchers hold. The reserve check runs only below the machine cap, so a full
	// host keeps its own reason, and never refuses what Admit would grant: this
	// count is at most the ledger's usage and the reserve at most the Stricter one.
	if repoCapGated(in.Config, t.Repo, dispatchedThisRepo) {
		return skip(reasonRepoConcurrencyCap)
	}
	// Owned runs (#1683) take no slot. The clamp keeps a Summary that does not
	// count them from lowering the number below the other two terms.
	running := max(in.Snapshot.Summary.Running-ownedRunning(in.Snapshot), 0) + in.OrphanedContainerSessions + dispatchedThisPass
	if running >= in.Config.ConcurrencyCap {
		if in.OrphanedContainerSessions > 0 {
			return skip(fmt.Sprintf(reasonConcurrencyCapOrphansFmt, in.OrphanedContainerSessions))
		}
		return skip(reasonConcurrencyCap)
	}
	if in.Config.RepairReserve > 0 && running >= in.Config.ConcurrencyCap-in.Config.RepairReserve {
		return skip(reasonRepairReserve)
	}
	if reason, gated := dailyQuotaSkip(in.Config.DailyQuota, in.DailyQuota, dispatchedThisPass); gated {
		return skip(reason)
	}
	if in.Config.QuietHours != nil && in.Config.QuietHours.Contains(in.Now) {
		return skip("quiet hours")
	}

	preferences := agentPreference(t, in.Config)
	primary := t.Agent
	if primary == "" {
		primary = in.Config.DefaultAgent
	}
	if mode.Agent != "" {
		primary = mode.Agent
		preferences = []string{mode.Agent}
	}
	planningStage := planning || replanning || resuming
	stageAgent := mode.ImplementAgent
	if planningStage {
		stageAgent = mode.PlanAgent
	}
	if stageAgent != "" {
		primary = stageAgent
		preferences = []string{stageAgent}
	}
	if splitClients && !planningStage && primary == "codex" {
		return skip(reasonCodexImplementationUnsupported)
	}
	if reason := sandbox.AgentDisabledReason(primary); reason != "" {
		return skip(reason)
	}
	// An unsupported primary agent skips the ticket outright rather than
	// falling through to another agent (#1215, #1156: never silently switch
	// agents). An empty primary is not gated; the fallback walk filters it.
	if name := strings.TrimSpace(primary); name != "" && !run.BuiltinCapability(name, dispatchWorkflow) {
		return skip(fmt.Sprintf(reasonAgentNoBuiltinWorkflowFmt, name, dispatchWorkflow))
	}
	agent := resolveAgent(preferences, in)
	if agent == "" {
		return skip(reasonTokenBudgetExhausted)
	}
	if splitClients && !planningStage && agent == "codex" {
		return skip(reasonCodexImplementationUnsupported)
	}
	planOnly := splitClients && planningStage

	if resuming {
		return Decision{Ticket: t, Plan: plan, Action: ActionDispatch, Resume: true, AnswerCommentID: in.AnswerCommentIDs[planKey(t.Repo, t.Number)], Reason: "resume — human answered", Agent: agent, PlanOnly: planOnly}
	}
	if planning || replanning {
		// Trust backstop (#847): a planning session is never launched without
		// an explicit trusted verdict, even if planningTrustCandidate and the
		// gate sites above ever drift apart.
		if p, ok := in.PlanningTrust[planKey(t.Repo, t.Number)]; !ok || p.Class != PlanningTrustTrusted {
			if replanning {
				return skip(fmt.Sprintf(reasonReplanBlockedFmt, reasonPlanningTrustUnknown))
			}
			return skip(reasonPlanningTrustUnknown)
		}
		if replanning {
			return Decision{Ticket: t, Plan: plan, Action: ActionDispatch, Planning: true, Replan: true, Reason: "re-plan — plan stale", Agent: agent, PlanOnly: planOnly}
		}
		return Decision{Ticket: t, Plan: nil, Action: ActionDispatch, Planning: true, Reason: "plan — Refined, no plan file", Agent: agent, PlanOnly: planOnly}
	}
	return Decision{Ticket: t, Plan: plan, Action: ActionDispatch, Reason: "dispatch", Agent: agent, Note: note}
}

// planningTrustSkip evaluates the planning trust gate (#847) for key, with zero
// I/O. Only an explicit PlanningTrustTrusted entry passes. A map miss, the
// zero value, an unrecognized class and a comment-denied entry with a
// non-positive comment ID all default-deny with reasonPlanningTrustUnknown.
func planningTrustSkip(trust map[string]PlanningTrustProbe, key string) (string, bool) {
	p, ok := trust[key]
	if !ok {
		return reasonPlanningTrustUnknown, true
	}
	switch p.Class {
	case PlanningTrustTrusted:
		return "", false
	case PlanningTrustAuthorDenied:
		return reasonPlanningAuthorDenied, true
	case PlanningTrustCommentDenied:
		if p.CommentID <= 0 {
			return reasonPlanningTrustUnknown, true
		}
		return fmt.Sprintf(reasonPlanningCommentDeniedFmt, p.CommentID), true
	case PlanningTrustUnresolved:
		return reasonPlanningTrustUnresolved, true
	case PlanningTrustPermissionUnresolved:
		return reasonPlanningTrustPermissionUnresolved, true
	default:
		return reasonPlanningTrustUnknown, true
	}
}

// sessionEligibilitySkip evaluates the session-eligibility gate (#1464) for
// repo. A repo with no entry is permissive (mirroring RepoMemory's map miss);
// only SessionEligible passes an explicit entry, and an unrecognized value
// (the zero value included) default-denies with its own reason.
func sessionEligibilitySkip(eligibility map[string]SessionEligibility, repo string) (string, bool) {
	e, ok := eligibility[repo]
	if !ok {
		return "", false
	}
	switch e {
	case SessionEligible:
		return "", false
	case SessionUnconfigured:
		return reasonSessionUnconfigured, true
	case SessionAbsent:
		return reasonSessionAbsent, true
	case SessionProbeFailed:
		return reasonSessionProbeFailed, true
	default:
		return reasonSessionEligibilityUnknown, true
	}
}

// pastPlanApproval reports whether a persisted stage is at or past
// plan_approved: the release boundary has been crossed, so admission no longer
// re-checks the plan's hash (later phases may legitimately touch the file).
func pastPlanApproval(s pipeline.Stage) bool {
	switch s {
	case pipeline.StagePlanApproved, pipeline.StageExecuted, pipeline.StageReviewed, pipeline.StageFinalized:
		return true
	default:
		return false
	}
}

// authorizationSkip evaluates the plan-authorization hold (#1464) for ticket t
// with its matched plan. It is the one definition of "dispatch would launch this
// plan", shared by ordinary Planned dispatch, every autonomous re-plan, the
// ready-plan-at-Input-Needed reason and the reconciler's plan heal B (#2081).
// Default-deny: it returns (reason, "", true) for every state that does not
// prove a release of these plan bytes, and ("", note, false) otherwise.
//
//   - an unreadable state file, or an unreadable/unrecognized record: unreadable
//     (a StageProbeError ticket maps here even when the stage gate is off);
//   - a held record: awaiting human plan review (<reason summary>), at any
//     stage; a held record whose reason fails validation is unreadable;
//   - no record: unrecorded below plan_approved; at or past it, a legacy
//     in-flight execution, admitted with noteLegacyApproval;
//   - any other known kind: admitted at or past plan_approved without a hash
//     re-check, and below it only when its hash is the plan's current one
//     (otherwise plan changed since approval).
func authorizationSkip(t Ticket, plan *Plan) (reason, note string, gated bool) {
	if t.StageProbe == StageProbeError {
		return reasonAuthorizationUnreadable, "", true
	}
	past := t.StageProbe == StageProbePresent && pastPlanApproval(pipeline.Stage(t.Stage))
	switch t.AuthorizationProbe {
	case AuthorizationProbeAbsent:
		if past {
			return "", noteLegacyApproval, false
		}
		return reasonAuthorizationUnrecorded, "", true
	case AuthorizationProbeRecorded:
	default:
		return reasonAuthorizationUnreadable, "", true
	}

	a := t.Authorization
	if !pipeline.IsPlanFingerprint(a.PlanSHA256) {
		return reasonAuthorizationUnreadable, "", true
	}
	switch a.Kind {
	case pipeline.AuthorizationHeld:
		// Default-deny: the record was classified on read, but a Ticket is also
		// built by hand, so a reason that fails validation is an unreadable
		// record and its text never reaches the log.
		if len(a.Reason) > 0 && a.Reason.Validate() != nil {
			return reasonAuthorizationUnreadable, "", true
		}
		return fmt.Sprintf(reasonAuthorizationHeldFmt, pipeline.HoldSummary(a.Reason)), "", true
	case pipeline.AuthorizationLean, pipeline.AuthorizationTrivial, pipeline.AuthorizationLeanResumed, pipeline.AuthorizationLeanDecided, pipeline.AuthorizationHuman:
	default:
		return reasonAuthorizationUnreadable, "", true
	}
	if past {
		return "", "", false
	}
	if plan == nil || a.PlanSHA256 != plan.Sha256 {
		return reasonAuthorizationChanged, "", true
	}
	return "", "", false
}

// blockingSibling returns the number of the sibling that blocks dispatch of
// child t, if any. A sibling shares the same ParentID; it blocks when its ticket
// is currently active (Working, HasOpenPR, or a running window in the snapshot)
// or was already dispatched earlier this pass. The lowest such number is
// reported for determinism.
func blockingSibling(t Ticket, plan *Plan, in Inputs, dispatchedChildByParent map[string]int) (int, bool) {
	parent := plan.ParentID
	blocking := -1
	consider := func(n int) {
		if n > 0 && (blocking < 0 || n < blocking) {
			blocking = n
		}
	}

	if n, ok := dispatchedChildByParent[planKey(t.Repo, parent)]; ok {
		consider(n)
	}
	for i := range in.Plans {
		sp := &in.Plans[i]
		// Siblings share the repo and parent, are themselves children, and are
		// not this ticket.
		if sp.Repo != t.Repo || sp.TicketID == t.Number || sp.ParentID != parent || !sp.IsChild {
			continue
		}
		if st := ticketByNumber(in.Tickets, sp.Repo, sp.TicketID); st != nil && ticketActive(*st, in.Snapshot) {
			consider(sp.TicketID)
		}
	}

	if blocking >= 0 {
		return blocking, true
	}
	return 0, false
}

// ticketActive reports whether a ticket is currently in flight: it carries the
// Working label, has an open PR, or owns a running window in the snapshot (a
// window named "<number>" or "<number>-...").
func ticketActive(t Ticket, snap *watch.StateSnapshot) bool {
	if hasLabel(t.Labels, "Working") || t.HasOpenPR {
		return true
	}
	if snap == nil {
		return false
	}
	prefix := strconv.Itoa(t.Number)
	for _, w := range snap.Windows {
		if w.Status != "running" {
			continue
		}
		if w.WindowName == prefix || strings.HasPrefix(w.WindowName, prefix+"-") {
			return true
		}
	}
	return false
}

func ticketByNumber(tickets []Ticket, repo string, n int) *Ticket {
	for i := range tickets {
		if tickets[i].Repo == repo && tickets[i].Number == n {
			return &tickets[i]
		}
	}
	return nil
}

// resolveAgent walks the agent preference list — ticket label, then config
// preferences — and returns the first agent with budget. Agents without a
// built-in dispatch workflow are passed over silently (#1215). An empty return
// means all usable agents are exhausted.
func resolveAgent(preferences []string, in Inputs) string {
	for _, agent := range preferences {
		if !run.BuiltinCapability(strings.TrimSpace(agent), dispatchWorkflow) {
			continue
		}
		b := in.Budgets.Budget(agent)
		if b.Unlimited || b.Remaining > 0 {
			return agent
		}
	}
	return ""
}

// agentPreference builds the ordered list of agents to try for a ticket.
// The ticket's agent: label (or config default) comes first, then the config
// AgentPreference list with duplicates removed.
func agentPreference(t Ticket, cfg Config) []string {
	var prefs []string
	primary := t.Agent
	if primary == "" {
		primary = cfg.DefaultAgent
	}
	if primary != "" {
		prefs = append(prefs, primary)
	}
	for _, a := range cfg.AgentPreference {
		if !containsStr(prefs, a) {
			prefs = append(prefs, a)
		}
	}
	if len(prefs) == 0 && cfg.DefaultAgent != "" {
		prefs = append(prefs, cfg.DefaultAgent)
	}
	return prefs
}

func containsStr(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

// stageGateSkip evaluates the persisted-pipeline-stage gate (#732) for t.
// It returns (reason, true) when the ticket should be skipped on stage
// grounds, and ("", false) when the gate passes.
func stageGateSkip(t Ticket) (string, bool) {
	switch t.StageProbe {
	case StageProbeAbsent:
		return "", false // no pipeline run here: the documented permissive exception
	case StageProbeError:
		return reasonPipelineUnreadable, true // broken input, not absent input
	case StageProbePresent:
		switch {
		case pipeline.Stage(t.Stage) == pipeline.StageFinalized:
			return reasonPipelineFinalized, true
		case !pipeline.IsKnownStage(pipeline.Stage(t.Stage)):
			// Defensive: today's collector classifies an unrecognized stage
			// as StageProbeError, so this pair is unreachable via
			// CollectTickets. Checked anyway (default-deny per
			// watch/docs/error-handling.md #636) so a future collector
			// change can never make an unknown stage dispatch silently.
			return reasonPipelineUnreadable, true
		default:
			return "", false // prepared/waiting/plan_approved/executed/reviewed: NOT gated
		}
	default:
		// Unrecognized StageProbe value: default-deny with its own distinct
		// reason (not reasonPipelineUnreadable) so a regression collapsing
		// this branch into StageProbeError is caught by assertion, per
		// #446/#598.
		return reasonStageProbeUnknown, true
	}
}

// mainSyncSkip evaluates the local-default-branch-sync gate (#822, #1475) for
// t. It returns (reason, true) when t's repo failed to sync its default branch
// and every ticket in that repo must be skipped, and ("", false) when the gate
// passes: only a synced repo, or one never synced at all (MainSyncSkipped, no
// Dir configured). MainSyncFetchFailed is gated since #1475 (it was ungated
// through #822/#851 because a transient failure self-heals): without a fetch
// there is no remote-confirmed default branch to trust. The reason is
// retryable, and the next pass fetches again.
func mainSyncSkip(t Ticket) (string, bool) {
	switch t.MainSync {
	case MainSyncSkipped, MainSyncSynced:
		return "", false
	case MainSyncFetchFailed:
		return reasonMainFetchFailed, true
	case MainSyncNotDefault:
		return reasonMainNotDefault, true
	case MainSyncDirty:
		return reasonMainDirty, true
	case MainSyncDefaultBranchUnreadable:
		return reasonMainDefaultBranchUnknown, true
	case MainSyncDiverged:
		return reasonMainDiverged, true
	case MainSyncFailed:
		return reasonMainSyncFailed, true
	case MainSyncNotMain:
		return reasonMainNotMain, true
	case MainSyncDetached:
		return reasonMainDetached, true
	case MainSyncMissing:
		return reasonMainMissing, true
	default:
		// Unrecognized MainSync value: default-deny with its own distinct
		// reason (not reasonMainSyncFailed) so a regression collapsing this
		// branch is caught by assertion, per #446/#598.
		return reasonMainSyncUnknown, true
	}
}

// autonomyGateSkip evaluates the per-repository lean-authorization gate
// (#851) for a: it returns (reason, true) when a denies an unattended
// planning/re-plan dispatch, and ("", false) only for RepoAutonomyLean.
// Called only when Config.PlanRefined is true AND the ticket is a fresh
// Refined planning candidate or an autonomous re-plan candidate (decideTicket
// below) -- dispatch.planRefined remains the fleet kill switch, but is
// insufficient alone to authorize unattended planning.
func autonomyGateSkip(a RepoAutonomy) (string, bool) {
	switch a {
	case RepoAutonomyLean:
		return "", false
	case RepoAutonomyInteractive:
		return reasonAutonomyInteractive, true
	case RepoAutonomyMissing:
		return reasonAutonomyMissing, true
	case RepoAutonomyMalformed:
		return reasonAutonomyMalformed, true
	case RepoAutonomyUnreadable:
		return reasonAutonomyUnreadable, true
	case RepoAutonomyFetchUnconfirmed:
		return reasonAutonomyFetchUnconfirmed, true
	case RepoAutonomyAttended:
		return reasonAutonomyAttended, true
	default:
		// Unrecognized/nil-map-miss/zero-value RepoAutonomy: default-deny
		// with its own distinct reason so a regression collapsing this
		// branch is caught by assertion, per #446/#598.
		return reasonAutonomyUnknown, true
	}
}

// planProbeSkip evaluates the content-trust half of the plan-probe gate
// (#852) for probe -- the PlanProbe classification of the plan file matched
// (or not) to one ticket. It returns (reason, true) when the plan file is
// broken input that must default-deny, and ("", false) for the three
// classes that pass: PlanProbeAbsent (verified absence -- no plan file
// matched this ticket at all, the zero value), PlanProbeOk (a healthy,
// cleanly parsed plan), and PlanProbeStalenessError (a distinct failure
// class handled separately by planStalenessSkip at rule 4, since a
// staleness-calculation error does not impugn the plan's own content).
func planProbeSkip(probe PlanProbe) (string, bool) {
	switch probe {
	case PlanProbeAbsent, PlanProbeOk, PlanProbeStalenessError:
		return "", false
	case PlanProbeReadError:
		return reasonPlanProbeUnreadable, true
	case PlanProbeParseError:
		return reasonPlanProbeMalformed, true
	case PlanProbeTicketIDError:
		return reasonPlanProbeTicketIDInvalid, true
	case PlanProbeAmbiguous:
		return reasonPlanProbeAmbiguous, true
	case PlanProbeIDMismatch:
		return reasonPlanProbeIdentityMismatch, true
	case PlanProbePathAnomaly:
		return reasonPlanProbePathAnomaly, true
	default:
		// Unrecognized PlanProbe value: default-deny with its own distinct
		// reason (not any of the known reasons above) so a regression
		// collapsing this branch is caught by assertion, per #446/#598.
		return reasonPlanProbeUnknown, true
	}
}

// planInventorySkip evaluates the plan-inventory gate (#884) for inv -- the
// PlanInventory classification of the repo's whole `.plans` directory read
// this pass. It returns (reason, true) when the directory could not be
// fully enumerated (unreadable or a mid-enumeration partial read), and
// ("", false) only for PlanInventoryVerified (the permissive zero value,
// including a nil-map/map-miss repo).
func planInventorySkip(inv PlanInventory) (string, bool) {
	switch inv {
	case PlanInventoryVerified:
		return "", false
	case PlanInventoryUnreadable:
		return reasonPlanInventoryUnreadable, true
	case PlanInventoryPartial:
		return reasonPlanInventoryPartial, true
	default:
		// Unrecognized PlanInventory value: default-deny with its own
		// distinct reason so a regression collapsing this branch is caught
		// by assertion, per #446/#598.
		return reasonPlanInventoryUnknown, true
	}
}

// containerSessionProbeSkip evaluates the container-session probe gate (#1218)
// for probe. It returns (reason, true) when the orphan count is unknown
// (ContainerSessionProbeFailed) or the value is unrecognized, and ("", false)
// only for ContainerSessionProbeOK (the permissive zero value).
func containerSessionProbeSkip(probe ContainerSessionProbe) (string, bool) {
	switch probe {
	case ContainerSessionProbeOK:
		return "", false
	case ContainerSessionProbeFailed:
		return reasonContainerSessionProbeFailed, true
	default:
		// Unrecognized ContainerSessionProbe value: default-deny with its
		// own distinct reason so a regression collapsing this branch is
		// caught by assertion, per #446/#598.
		return reasonContainerSessionProbeUnknown, true
	}
}

// oomBackoffSkip evaluates the OOM backoff gate (#1291) for a ticket the
// reconciler recovered as an OOM kill at since. backoff <= 0 disables the gate.
// Otherwise it returns (reason, true) while less than backoff has elapsed by
// now, with the remaining time rounded up to whole minutes (minimum 1), and
// ("", false) once it has. A since in the future (the clock moved back) counts
// as just recorded, so the remaining time never exceeds backoff and a skew
// cannot hold a ticket forever.
func oomBackoffSkip(since time.Time, backoff time.Duration, now time.Time) (string, bool) {
	if backoff <= 0 {
		return "", false
	}
	elapsed := max(now.Sub(since), 0)
	remaining := backoff - elapsed
	if remaining <= 0 {
		return "", false
	}
	minutes := int((remaining + time.Minute - 1) / time.Minute)
	return fmt.Sprintf(reasonOOMBackoffFmt, max(minutes, 1)), true
}

const (
	reasonDailyQuotaReached = "daily quota reached"
	// reasonDailyQuotaUnreadableFmt is the fail-closed reason (#1566): the
	// persisted count could not be read with certainty, so no launch is admitted.
	// The reason inserted is path-free and never contains " dispatch " or
	// " skip:", the formatDecision substrings lazyboards matches on.
	reasonDailyQuotaUnreadableFmt = "daily quota state unreadable: %s"
	// reasonDailyQuotaNotRead is the reason for a set quota whose Inputs.DailyQuota
	// was never populated: a zero-value state is never permissive.
	reasonDailyQuotaNotRead = "not read this pass"
	// reasonDailyQuotaRecordPending is the dry-run reason when launches from today
	// are still unrecorded in the persisted count: a dry run never writes, so the
	// count cannot be trusted. It is fixed text, path-free, and never contains
	// " dispatch " or " skip:".
	reasonDailyQuotaRecordPending = "unrecorded launch pending"
	// reasonTokenBudgetExhausted is the token gate's skip reason. The limits
	// behind it are local estimates, never provider entitlement.
	reasonTokenBudgetExhausted = "estimated token budget exhausted"
)

// DailyQuotaState is the once-per-pass reading of the persisted daily launch
// count (#1566). Read is true once the store answered for this pass, with Used
// launches recorded on the current local day. Unreadable, when non-empty, is the
// path-free reason the store could not answer. The zero value (nothing read) is
// treated as unreadable by dailyQuotaSkip.
type DailyQuotaState struct {
	Read       bool
	Used       int
	Unreadable string
}

// repoCapGated evaluates the per-repo half of the cap gate (#1469): whether this
// pass's dispatches into repo have reached its effective ceiling, the lower of its
// dispatch.repos[].concurrencyCap and the machine cap. A repo with no cap, or a
// cap above the machine's, is left to the machine check that follows (the same
// clamp the ledger applies), so a cap of 0 admits nothing for the repo and the
// machine pause keeps its own reason.
func repoCapGated(cfg Config, repo string, dispatchedThisRepo int) bool {
	for _, rc := range cfg.Repos {
		if rc.ConcurrencyCap == nil || !strings.EqualFold(rc.Repo, repo) {
			continue
		}
		if *rc.ConcurrencyCap <= cfg.ConcurrencyCap && dispatchedThisRepo >= *rc.ConcurrencyCap {
			return true
		}
	}
	return false
}

// dailyQuotaSkip evaluates the daily-quota gate (#1566). A nil limit (quota off)
// never gates, whatever the state. Otherwise it returns (reason, true) when the
// state is unreadable or was never read (default-deny), or when the persisted
// count plus the launches already admitted this pass reaches the limit; a limit
// of 0 therefore pauses every dispatch. Otherwise ("", false).
func dailyQuotaSkip(limit *int, state DailyQuotaState, dispatchedThisPass int) (string, bool) {
	if limit == nil {
		return "", false
	}
	if state.Unreadable != "" {
		return fmt.Sprintf(reasonDailyQuotaUnreadableFmt, state.Unreadable), true
	}
	if !state.Read {
		return fmt.Sprintf(reasonDailyQuotaUnreadableFmt, reasonDailyQuotaNotRead), true
	}
	if state.Used+dispatchedThisPass >= *limit {
		return reasonDailyQuotaReached, true
	}
	return "", false
}

// memoryHeadroomSkip evaluates the memory-headroom gate (#1290) for repo's
// reading mem. headroom 0 disables the gate entirely, including on a failed
// probe. Otherwise it returns (reason, true) when the probe failed, the status
// or a limited reading is unusable (unrecognized status, non-positive Max:
// default-deny, never a division by zero), or the most-loaded limited
// container has less than headroom percent of its limit free; and ("", false)
// for a healthy reading with enough room, or no limited container at all (none
// running, or all unlimited). The comparison is exact big-integer arithmetic,
// (max-current)*100 < headroom*max, so a byte-scale limit can never overflow;
// the reported used percent is current*100/max, integer division, unclamped.
func memoryHeadroomSkip(headroom int, repo string, mem RepoMemory) (string, bool) {
	if headroom == 0 {
		return "", false
	}
	switch mem.Probe {
	case MemoryProbeOK:
	case MemoryProbeFailed:
		return reasonMemoryProbeFailed, true
	default:
		return reasonMemoryProbeUnknown, true
	}
	if !mem.Limited {
		return "", false
	}
	if mem.Max <= 0 {
		return reasonMemoryProbeUnknown, true
	}
	maxBytes := big.NewInt(mem.Max)
	free := new(big.Int).Sub(maxBytes, big.NewInt(mem.Current))
	free.Mul(free, big.NewInt(100))
	need := new(big.Int).Mul(big.NewInt(int64(headroom)), maxBytes)
	if free.Cmp(need) >= 0 {
		return "", false
	}
	used := new(big.Int).Mul(big.NewInt(mem.Current), big.NewInt(100))
	used.Quo(used, maxBytes)
	return fmt.Sprintf(reasonMemoryHeadroomFmt, headroom, repo, used), true
}

// planStalenessSkip evaluates the staleness-calculation half of the
// plan-probe gate (#852) for probe. Only PlanProbeStalenessError gates here
// -- every other PlanProbe value (including an unrecognized one, already
// caught by planProbeSkip above) is content-trust territory, not staleness.
// A staleness-calculation error must never resolve to unknown-fresh (AC5):
// treating it as "0 commits behind" would silently readmit a ticket whose
// freshness could not actually be verified.
func planStalenessSkip(probe PlanProbe) (string, bool) {
	if probe == PlanProbeStalenessError {
		return reasonPlanProbeStale, true
	}
	return "", false
}

// dependencyGateSkip evaluates the dependency gate (#825) for t, with zero
// I/O -- every DependencyState was already resolved by the collector
// (nativedeps.go/dependency.go/collect.go), never here (Decide's own purity
// contract). The gate is source-agnostic by design: t.DependsOn is already
// the merged union of GitHub's native "Blocked by" links and any legacy
// "Depends on #N" body line, so this function needs no notion of which
// source a number came from. It returns (reason, true) when the lowest-numbered blocking
// dependency in t.DependsOn should skip dispatch, and ("", false) when every
// dependency resolves DependencyStateClosed (including the empty/nil
// DependsOn zero value, the true "ungated" case). Mirrors blockingSibling's
// lowest-number-wins determinism rather than reporting body-parse order: the
// lowest blocking number is reported when multiple dependencies block.
//
// t.DependencyAnomalies (#852) is checked first, before the numeric loop:
// a ticket whose body declares a syntactically matching "Depends on #N"
// reference that could not be classified as a valid dependency at all (an
// overflowing/out-of-range number) must hold rather than silently dispatch
// as if the reference never existed. The first anomaly in body order is
// reported (AC2), naming the malformed token via reasonDependencyMalformedFmt.
//
// t.NativeDependencyAnomalies is checked on the same fail-closed principle,
// and before the numeric loop for the same reason: a native "Blocked by"
// link that could not be reduced to a same-repo number (cross-repo, or a
// partially-paged list) leaves a real blocker unrepresented in DependsOn, so
// the ticket must hold rather than dispatch against a knowingly incomplete
// blocker set. It is reported via its own reasonNativeDependencyAnomalyFmt
// and checked after DependencyAnomalies purely for determinism -- a ticket
// carrying both classes reports the prose one first, a fixed order rather
// than a meaningful precedence.
func dependencyGateSkip(t Ticket) (string, bool) {
	if len(t.DependencyAnomalies) > 0 {
		return fmt.Sprintf(reasonDependencyMalformedFmt, t.DependencyAnomalies[0]), true
	}
	if len(t.NativeDependencyAnomalies) > 0 {
		return fmt.Sprintf(reasonNativeDependencyAnomalyFmt, t.NativeDependencyAnomalies[0]), true
	}

	blocking := -1
	var reason string
	consider := func(n int, r string) {
		if blocking < 0 || n < blocking {
			blocking = n
			reason = r
		}
	}

	for _, n := range t.DependsOn {
		switch t.DependencyStates[n] {
		case DependencyStateClosed:
			// not blocking
		case DependencyStateOpen:
			consider(n, fmt.Sprintf(reasonDependencyWaitingFmt, n))
		case DependencyStateUnresolved:
			consider(n, fmt.Sprintf(reasonDependencyUnresolvedFmt, n))
		default:
			// Unrecognized/missing DependencyState (a DependencyStates map
			// lookup miss for a number the ticket DOES declare a dependency
			// on): default-deny with its own distinct reason (not either
			// known reason above) so a regression collapsing this branch is
			// caught by assertion, per #446/#598.
			consider(n, fmt.Sprintf(reasonDependencyStateUnknownFmt, n))
		}
	}

	if blocking >= 0 {
		return reason, true
	}
	return "", false
}

// resumeGateSkip evaluates the escalation-answer gate (#827) for a resuming
// ticket t, with zero I/O -- probe was already resolved by
// resolveAnswerProbes/RunOnce, never here (Decide's own purity contract,
// mirroring dependencyGateSkip's doc comment above). It returns (reason,
// true) when probe should skip dispatch, and ("", false) only for
// AnswerProbeAnswered. A map miss (the zero value "" -- Inputs.Answers never
// covered this ticket) lands in the default branch alongside any other
// unrecognized value, since AnswerProbe deliberately has no permissive
// zero-value constant (types.go). t is accepted (unused today) to keep this
// gate's signature symmetric with the ticket-scoped gates above and leave
// room for a future ticket-scoped reason without an incompatible signature
// change.
func resumeGateSkip(t Ticket, probe AnswerProbe) (string, bool) {
	switch probe {
	case AnswerProbeAnswered:
		return "", false
	case AnswerProbeGateStopped:
		return reasonAnswerGateStopped, true
	case AnswerProbeWaiting:
		return reasonAnswerWaiting, true
	case AnswerProbeUnresolved:
		return reasonAnswerUnresolved, true
	case AnswerProbeAnchorUnset:
		return reasonAnswerAnchorUnset, true
	case AnswerProbeAnchorMismatch:
		return reasonAnswerAnchorMismatch, true
	case AnswerProbeUnauthorized:
		return reasonAnswerUnauthorized, true
	case AnswerProbeLoginInvalid:
		return reasonAnswerPermissionLoginInvalid, true
	case AnswerProbePermissionAPIError:
		return reasonAnswerPermissionAPIError, true
	case AnswerProbePermissionTimeout:
		return reasonAnswerPermissionTimeout, true
	case AnswerProbePermissionTruncated:
		return reasonAnswerPermissionTruncated, true
	case AnswerProbePermissionMalformed:
		return reasonAnswerPermissionMalformed, true
	case AnswerProbePermissionMissingField:
		return reasonAnswerPermissionMissingField, true
	case AnswerProbePermissionUnknownValue:
		return reasonAnswerPermissionUnknownValue, true
	case AnswerProbePermissionCapExhausted:
		return reasonAnswerPermissionCapExhausted, true
	default:
		// Unrecognized/missing AnswerProbe value: default-deny with its own
		// distinct reason (not any of the known reasons above) so a
		// regression collapsing this branch is caught by assertion, per
		// #446/#598.
		return reasonAnswerProbeUnknown, true
	}
}

// openPRGateSkip evaluates the open-PR-inventory-completeness gate (#881)
// for t, with zero I/O -- t.OpenPRProbe was already resolved by the
// collector's openPRInventory call (collect.go), never here (Decide's own
// purity contract, mirroring dependencyGateSkip's doc comment above). It
// returns (reason, true) when the probe could not prove t.HasOpenPR false,
// and ("", false) only for OpenPRProbeComplete (including the zero value --
// every pre-#881 Ticket construction site keeps today's ungated behavior).
func openPRGateSkip(t Ticket) (string, bool) {
	switch t.OpenPRProbe {
	case OpenPRProbeComplete:
		return "", false
	case OpenPRProbeCapExhausted:
		return reasonOpenPRCapExhausted, true
	case OpenPRProbeTruncated:
		return reasonOpenPRTruncated, true
	case OpenPRProbeMalformed:
		return reasonOpenPRMalformed, true
	case OpenPRProbeTimeout:
		return reasonOpenPRTimeout, true
	case OpenPRProbeUnreadable:
		return reasonOpenPRUnreadable, true
	default:
		// Unrecognized OpenPRProbe value: default-deny with its own distinct
		// reason (not any of the five known reasons above) so a regression
		// collapsing this branch is caught by assertion, per #446/#598.
		return reasonOpenPRProbeUnknown, true
	}
}

func hasLabel(labels []string, name string) bool {
	for _, l := range labels {
		if l == name {
			return true
		}
	}
	return false
}
