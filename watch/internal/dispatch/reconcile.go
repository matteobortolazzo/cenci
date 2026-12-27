package dispatch

import (
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Board-state labels the reconciler reads and writes.
const (
	labelWorking        = "Working"
	labelPlanned        = "Planned"
	labelDispatchFailed = "dispatch-failed"
	labelPlanInvalid    = "plan-invalid"
	// labelInputNeeded (#826) marks a ticket the unattended planner
	// escalated: it stopped cleanly (no dispatched work in flight, so it is
	// never a dispatch failure), and is blocked on a human answering the
	// open questions posted on the ticket. Distinct from labelDispatchFailed
	// and labelPlanInvalid -- see ReconcileResult.Escalated.
	labelInputNeeded = "Input Needed"
	// labelInReview (#1637) marks a ticket whose implement run opened its PR and
	// handed it to babysit. With labelInputNeeded it is one of the two stops at
	// which a finished worker's ledger slot is released
	// (releaseFinishedWorkers).
	labelInReview = "In Review"
	// labelRefined (#828) marks a ticket the refiner has broken down into an
	// actionable plan candidate but not yet planned -- the stage-aware
	// planning pickup gate (decide.go) and the crashed-planning-pickup
	// recovery branch below both key off it.
	labelRefined = "Refined"
	// labelReconcileStuck (#265) is a terminal label the reconciler may apply:
	// it marks a ticket whose apply-retry budget was exhausted, i.e.
	// reconciliation itself is stuck (distinct from dispatch-failed, which
	// means the dispatched work failed). Recognized by the terminal
	// short-circuit below, so an escalated ticket is never touched again.
	labelReconcileStuck = "reconcile-stuck"
)

// hasTerminalLabel reports whether labels carry one of the reconciler's terminal
// leak labels: such a ticket is surfaced for a human and never touched again.
func hasTerminalLabel(labels []string) bool {
	return hasLabel(labels, labelDispatchFailed) || hasLabel(labels, labelPlanInvalid) || hasLabel(labels, labelReconcileStuck)
}

// cenciMarkerPrefix is the hidden-HTML-comment prefix every cenci-authored
// ticket comment must carry, from #827 onward: the escalation answer
// classifier (resume.go's classifyComments/isCenciAuthored) treats any
// marker-free, non-bot comment posted after the escalation anchor as a human
// answer, so an unmarked future comment helper would silently become a false
// "answered" trigger. Every comment helper in this file embeds a marker with
// this prefix as the body's first line.
const cenciMarkerPrefix = "<!-- cenci-"

// attemptMarker is the hidden HTML comment stamped on every retry comment so
// countAttempts can tally durable attempts from the ticket thread across cron
// invocations and daemon restarts (in-memory state would be amnesiac). The
// tally trusts the marker only on a comment the active gh login authored, and
// only outside `>`-blockquoted lines (#868): every comment helper here puts it
// on the body's unquoted first line, and cenci posts under the operator's own
// identity, so a foreign-authored or quote-replied copy never counts.
const attemptMarker = cenciMarkerPrefix + "dispatch-attempt -->"

// failedMarker, planInvalidMarker, and reconcileStuckMarker (#827) back-fill
// hidden markers onto the three comment helpers below that previously had
// none, so they are never mistaken for a human escalation answer by
// resume.go's classifier. Each is distinct from attemptMarker and from each
// other, per watch/docs/error-handling.md #446 -- countAttempts' own
// attemptMarker match (on the blockquote-stripped body of the active gh
// login's comments, #868) must never match any of them.
const (
	failedMarker         = cenciMarkerPrefix + "dispatch-failed -->"
	planInvalidMarker    = cenciMarkerPrefix + "plan-invalid -->"
	reconcileStuckMarker = cenciMarkerPrefix + "reconcile-stuck -->"
)

// planHealMarker (#926, #1241) is stamped on the comment all three plan-driven
// heals post. It is deliberately distinct from attemptMarker, so countAttempts
// never tallies a heal as a dispatch attempt: a heal is label convergence toward
// a plan file that already reads status: planned (heals A and B) or
// status: awaiting-input (heal C), not a retry of failed work, and must never
// consume the durable RetryBudget.
const planHealMarker = cenciMarkerPrefix + "plan-heal -->"

// oomRetryMarker (#1291) is stamped on every OOM retry comment. It is distinct
// from attemptMarker, so countAttempts never charges an OOM death against
// RetryBudget; countAttempts tallies it separately for OOMRetryBudget, under
// the same author and blockquote filter as attemptMarker (#868).
const oomRetryMarker = cenciMarkerPrefix + "dispatch-oom-retry -->"

// RecoveryKind is the class of leak a Recovery addresses.
type RecoveryKind string

const (
	RecoveryRetry       RecoveryKind = "retry"        // Working→Planned (or the #926 plan heals: +Planned; the #1241 heal: +Input Needed), re-enters the dispatch queue
	RecoveryFailed      RecoveryKind = "failed"       // Working→dispatch-failed, surfaced for a human
	RecoveryPlanInvalid RecoveryKind = "plan-invalid" // Planned with no parseable plan file
	RecoveryOrphanPlan  RecoveryKind = "orphan-plan"  // plan file whose ticket is not open (report only)
	// RecoveryReconcileStuck (#265) is synthesized by the impure runner
	// (applyReconcile), never by the pure engine: it escalates a recovery whose
	// gh apply kept failing for cfg.ApplyRetryBudget consecutive passes to the
	// reconcile-stuck terminal label.
	RecoveryReconcileStuck RecoveryKind = "reconcile-stuck"
	// RecoveryResumeInterrupted (#853) classifies a dead Working ticket whose
	// matched plan is a still-open awaiting-input draft: the resume launch
	// (manual or dispatch-triggered) was interrupted before it could finalize
	// -- Working→Input Needed, restoring the ticket to the human-input queue
	// rather than converting it to ordinary Planned, which would silently
	// discard the unanswered escalation. Also covers the crash-after-partial-
	// label-mutation cleanup: a ticket already carrying both Input Needed and
	// Working (a claim or rollback that landed its first label edit but not
	// its second) removes the stray Working with no relabeling needed.
	RecoveryResumeInterrupted RecoveryKind = "resume-interrupted"
	// RecoveryRetryOOM (#1291) is the ordinary retry's labels (+Planned
	// -Working, stage-aware like #828) for a ticket whose container's oom_kill
	// counter rose above its baseline: the session was OOM-killed, so the
	// recovery posts oomRetryMarker instead of attemptMarker and is bounded by
	// OOMRetryBudget, never RetryBudget.
	RecoveryRetryOOM RecoveryKind = "oom-retry"
)

// Recovery is the reconciler's verdict for a single stranded item. AddLabels/
// RemoveLabels/Comment are empty for report-only kinds (orphan-plan).
type Recovery struct {
	Ticket       Ticket
	Kind         RecoveryKind
	AddLabels    []string
	RemoveLabels []string
	Comment      string
	Attempt      int    // the attempt number this recovery represents (retry) or reached (failed)
	Detail       string // human-readable log context
}

// WindowRef names one tmux pane of the daemon snapshot.
type WindowRef struct{ Socket, PaneID string }

// ReconcileInputs is the full, explicit input to Reconcile. Observations maps
// ticketKey→first-seen-failing (the grace clock) and Attempts maps
// ticketKey→prior durable attempt-comment count. Snapshot is nil when the
// daemon is unreachable — Reconcile then never reconciles blind.
type ReconcileInputs struct {
	Tickets      []Ticket
	HeldTickets  map[string]bool // ticket keys the daemon may observe but must not repair this pass
	Plans        []Plan
	Snapshot     *watch.StateSnapshot // nil ⇒ daemon unreachable
	Now          time.Time            // injected clock value
	Observations map[string]time.Time // ticketKey → first-seen-failing
	Attempts     map[string]int       // ticketKey → prior attempt-comment count
	// AttemptsUnknown holds ticket keys whose durable attempt count could not be
	// read this pass (a gh error, or an unresolved active gh login, #868).
	// Reconcile refuses to pick retry-vs-fail on an assumed-zero count for these
	// — acting blind would exceed the retry budget — so it preserves the grace
	// clock and defers the decision to a later pass.
	AttemptsUnknown map[string]bool
	Config          Config

	// PlanProbes maps planKey(repo, ticketId) -> the resolved PlanProbe for
	// every plan file ReadPlans encountered this pass (#852), mirroring
	// Inputs.PlanProbes (decide.go): lets Reconcile distinguish a
	// verified-absent plan from one that is broken in some way (read/parse/
	// ticket-id/staleness error), so the inverse-leak branch below defers
	// (preserves the grace clock) instead of escalating to plan-invalid on a
	// transient read/parse hiccup.
	PlanProbes map[string]PlanProbe

	// PlanInventories maps repo -> the resolved PlanInventory for that
	// repo's `.plans` directory read this pass (#884), mirroring
	// Inputs.PlanInventories (decide.go): a top-level, repo-wide hold near
	// the start of Reconcile's per-ticket loop (review round 2 finding #1)
	// defers every ticket in a repo whose inventory could not be fully
	// proven this pass -- preserving the grace clock -- before it can ever
	// reach a plan-dependent recovery decision (the inverse-leak
	// plan-invalid escalation, the interrupted-resume restore, the
	// stage-aware AddLabels-nil branch, the ordinary +Planned retry, and
	// the Refined plan heal A and the Planned plan heal C alike). Those
	// individual branches keep their own inline PlanInventoryVerified checks
	// as defense-in-depth, but are no longer the only thing standing between
	// an unproven directory read and a durable GitHub mutation. The one
	// exception is the Input Needed plan heal B (#926): its branch runs
	// upstream of the top-level hold, so its inline check is the only
	// inventory gate that ticket gets.
	PlanInventories map[string]PlanInventory

	// LaunchVerdicts maps planKey(repo, number) -> the launch-ID liveness
	// verdict resolveLaunchVerdicts computed for a Working ticket with a
	// recorded launch this pass (#1292). A missing key (the zero value,
	// LaunchVerdictNone) means "no recorded launch to judge by": the two
	// Working-gated branches then keep the hasLiveWindow rule. Precomputed by the
	// impure runner like Attempts, so Reconcile stays pure.
	LaunchVerdicts map[string]LaunchVerdict

	// OOM classification (#1291). OOMCounters and OOMCandidates are this pass's
	// probe result (oomProbeResult): the oom_kill counter of every container
	// read this pass ("<runtime>/<container>" keys, readable ones only) and the
	// containers each Working ticket's delta may come from. OOMLastSeen and
	// OOMBaselines are the loaded state (ReconcileState). OOMRetries maps
	// ticketKey to the durable OOM-marker comment count, read with Attempts.
	OOMCounters   map[string]int64
	OOMCandidates map[string][]string
	OOMLastSeen   map[string]int64
	OOMBaselines  map[string]map[string]int64
	OOMRetries    map[string]int

	// WindowRepos maps a tmux window to the enrolled repository whose directory
	// it was launched in (resolveWindowRepos). A window with no entry may belong
	// to any repository.
	WindowRepos map[WindowRef]string
	// CoreHeld marks, by planKey, the tickets the ledger still holds a Herdr
	// Core entry or handoff mark for.
	CoreHeld map[string]bool
}

// ReconcileResult is Reconcile's output. NextObservations is the grace map to
// persist for the next pass; Failed lists every ticket that ends this pass in a
// surfaced leak state (dispatch-failed or plan-invalid) so the daemon can badge
// the snapshot. Escalated (#826) lists every ticket labeled Input Needed --
// a distinct, non-failure attention state (see watch/pkg/watch/snapshot.go's
// reciprocal NeedInput/Escalated doc comments): it must never be appended to
// Failed, and must never feed dispatch's fleet-wide NeedInput pause.
//
// NextOOMLastSeen and NextOOMBaselines (#1291) are the OOM state to persist:
// last-seen advanced once after every ticket was evaluated, and one baseline
// per key in NextObservations that has one (created with the observation,
// carried with it, dropped with it).
type ReconcileResult struct {
	Recoveries       []Recovery
	NextObservations map[string]time.Time
	Failed           []Ticket
	Escalated        []Ticket
	NextOOMLastSeen  map[string]int64
	NextOOMBaselines map[string]map[string]int64
	// Unseen lists the tickets whose recovery was deferred because no window of
	// theirs is visible while a Herdr Core worker may still be running.
	Unseen []Ticket
}

// Reconcile is pure: identical ReconcileInputs yield an identical ordered
// []Recovery with no I/O. Tickets are evaluated in ascending (repo, number)
// order, then orphan plans in (repo, ticketId, path) order, for determinism.
func Reconcile(in ReconcileInputs) ReconcileResult {
	tickets := make([]Ticket, len(in.Tickets))
	copy(tickets, in.Tickets)
	sort.Slice(tickets, func(i, j int) bool {
		if tickets[i].Repo != tickets[j].Repo {
			return tickets[i].Repo < tickets[j].Repo
		}
		return tickets[i].Number < tickets[j].Number
	})

	// Match a plan to a ticket by (repo, ticketId), first-wins on duplicates —
	// mirrors Decide's planByTicket.
	planByTicket := make(map[string]*Plan, len(in.Plans))
	for i := range in.Plans {
		p := &in.Plans[i]
		key := planKey(p.Repo, p.TicketID)
		if _, ok := planByTicket[key]; !ok {
			planByTicket[key] = p
		}
	}

	openTicket := make(map[string]bool, len(tickets))
	for _, t := range tickets {
		openTicket[planKey(t.Repo, t.Number)] = true
	}

	res := ReconcileResult{NextObservations: make(map[string]time.Time)}
	// unseen defers a ticket with no window visible while a Herdr Core worker of
	// it may still be running.
	unseen := func(t Ticket, key string) bool {
		if !in.CoreHeld[key] && !in.Snapshot.OwnedIncomplete {
			return false
		}
		res.Unseen = append(res.Unseen, t)
		deferObservation(in.Observations, res.NextObservations, key)
		return true
	}
	// Holds include previously observed tickets whose repository could not
	// be read at all. Those tickets won't appear in the loop below.
	for key, held := range in.HeldTickets {
		if held {
			deferObservation(in.Observations, res.NextObservations, key)
		}
	}
	recreated := oomRecreatedContainers(in)

	for _, t := range tickets {
		key := planKey(t.Repo, t.Number)

		// Terminal leak states: surface for a human, never touch again. Cleared
		// only by a human or a re-plan (which drops the label). reconcile-stuck
		// (#265) is terminal too: once the apply-retry budget escalates a
		// ticket, reconciliation stops touching it so reconcile_pass_failed
		// never resurfaces for it again.
		if hasTerminalLabel(t.Labels) {
			res.Failed = append(res.Failed, t)
			continue
		}

		// Escalated (#826): the unattended planner stopped cleanly to ask a
		// human a question. The run ended its work, it did not crash, so it must
		// never enter crash-recovery. An interactive launch keeps its window open
		// at its prompt, and the slot that window holds is freed by the
		// finished-worker release (releaseFinishedWorkers, #1637), never by this
		// pass and never by closing the window. Record it and move on, distinct
		// from every leak state above (never Failed)
		// and never crash-recovered. It is reconciled only in two narrow,
		// plan-file-driven ways, each below: the plan heal (#926) when the
		// matched plan already reads status: planned, the recorded stage is
		// earlier than waiting_for_plan_approval (or no run is recorded) and
		// dispatch would not launch the plan (#2081), and the stray-Working
		// cleanup (#853) otherwise. With no Working label, a ticket with an
		// awaiting-input plan, no matched plan, a stage at or past that
		// threshold, or an authorized plan produces no Recovery and no grace
		// observation.
		escalated := hasLabel(t.Labels, labelInputNeeded)
		if escalated {
			res.Escalated = append(res.Escalated, t)
		}

		// Existing GitHub alerts remain visible during a hold. Defer before
		// every recovery, including both repairs of an escalated ticket.
		if in.HeldTickets[key] {
			continue
		}

		if escalated {
			// Plan heal B (#926): an Input Needed ticket whose matched plan
			// already reads status: planned is a stale escalation -- the
			// escalation restore (flow phase-1 "Resume From Draft" step 6) can
			// record Input Needed after the draft's promoting `mv` had in fact
			// landed, leaving the board at Input Needed while the plan is
			// ready. Decide would skip it forever (the draft is not
			// awaiting-input), so converge it: +Planned, and drop both Working
			// and Input Needed, whether or not Working is present.
			//
			// This is evaluated BEFORE the stray-Working cleanup below and
			// supersedes it when the predicate holds: that cleanup would only
			// remove Working and leave the ticket stranded at Input Needed, and
			// this branch never reaches the budgeted failure path, so there is
			// no other recovery for it. The ticket stays in Escalated on every
			// pass, whether the heal fires or a guard defers it. An
			// awaiting-input plan or no matched plan falls through to the
			// stray-Working cleanup untouched, and records no observation.
			//
			// This branch runs upstream of the top-level plan-inventory hold,
			// so it carries its own inventory check: a matched plan under an
			// unverified inventory (reachable here, unlike in the later
			// branches) must never drive a durable label mutation.
			//
			// The guards mirror the stray-Working cleanup's: a live window or
			// open PR drops the observation (plain continue); every blind or
			// unverified signal defers it (deferObservation).
			//
			// Stage guard (#1639, #2044): the heal exists for a planning-stage
			// race, so it never fires once the ticket's recorded pipeline stage
			// is waiting_for_plan_approval or later. An unattended gate, review
			// or finalize stop (flow's implement pipeline) leaves exactly this
			// shape -- Input Needed, a plan still reading status: planned
			// (deliberately no awaiting-input draft), a stopped window, no PR --
			// and the heal would strip the escalation and re-queue the ticket
			// into the same stop. A re-plan whose restore failed at or past that
			// stage keeps Input Needed for a human the same way. Such a ticket
			// skips the heal and FALLS THROUGH to the stray-Working cleanup
			// below instead of continuing, so a stray Working left by a partial
			// label swap is still removed under that cleanup's own guards;
			// neither path ever removes Input Needed or adds Planned. No
			// recorded run (StageProbeAbsent) or an earlier stage is the #926
			// case and heals as before. A stage read that is not verified
			// (StageProbeError, a stage the pipeline does not register, an
			// unrecognized probe value) defers like every other blind signal
			// here, never healing and never reading as "before".
			//
			// Authorization guard (#2081): below that stage the heal also never
			// fires for a plan dispatch would launch (authorizationSkip admits
			// it). Such a ticket is one an approved run stopped before the plan
			// was recorded, so healing it would relaunch it into the same stop;
			// it falls through to the stray-Working cleanup like a
			// past-planning one. An unreadable record is a blind signal and
			// defers. Every other gated state heals, and dispatch then holds
			// the plan.
			healB := false
			if p := planByTicket[key]; p != nil && p.Status == "planned" {
				past, known := planHealPastPlanning(t)
				if !known {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if !past {
					reason, _, gated := authorizationSkip(t, p)
					if gated && reason == reasonAuthorizationUnreadable {
						deferObservation(in.Observations, res.NextObservations, key)
						continue
					}
					healB = gated
				}
			}
			if healB {
				if in.PlanInventories[t.Repo] != PlanInventoryVerified {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if in.Snapshot == nil {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if t.OpenPRProbe != OpenPRProbeComplete {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if hasLiveWindow(t, in.Snapshot, in.WindowRepos) || t.HasOpenPR {
					continue
				}
				if unseen(t, key) {
					continue
				}
				firstSeen, ok := in.Observations[key]
				if !ok {
					firstSeen = in.Now
				}
				if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
					res.NextObservations[key] = firstSeen
					continue
				}
				res.Recoveries = append(res.Recoveries, Recovery{
					Ticket:       t,
					Kind:         RecoveryRetry,
					AddLabels:    []string{labelPlanned},
					RemoveLabels: []string{labelWorking, labelInputNeeded},
					Comment:      planHealComment(),
					Detail:       "plan heal (Input Needed): plan already reads status: planned; applying Planned and clearing the stale escalation",
				})
				continue
			}

			// Crash-after-partial-label-mutation cleanup (#853 AC3): a
			// ticket carrying BOTH Input Needed and Working is the
			// signature of a crash between the two label edits of a
			// partial resume-rollback or claim -- Input Needed is
			// already present, so this is cleanup (remove the stray
			// Working), not a fresh restore (AddLabels stays nil). It
			// still must never reconcile blind, never fire on a live
			// window/open PR, and only fire once past grace -- exactly
			// the same signals the ordinary failure path below applies
			// to a stranded Working ticket.
			if hasLabel(t.Labels, labelWorking) {
				if in.Snapshot == nil {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				// A non-complete open-PR probe (#881) means t.HasOpenPR
				// could not actually be proven false -- defer (preserve the
				// grace observation), mirroring the blind in.Snapshot == nil
				// guard just above, rather than risking a stray-Working
				// cleanup on unverified input.
				if t.OpenPRProbe != OpenPRProbeComplete {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				// Launch-ID liveness (#1292), shared with the failure path
				// below: a recorded launch is judged by its verdict, anything
				// else by hasLiveWindow. An open PR still resets the ticket;
				// only an otherwise-actionable ticket defers on an unproven
				// verdict.
				live, deferred := sessionLive(t, key, in)
				if live || t.HasOpenPR {
					continue
				}
				if deferred {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if in.LaunchVerdicts[key] == LaunchVerdictNone && unseen(t, key) {
					continue
				}
				firstSeen, ok := in.Observations[key]
				if !ok {
					firstSeen = in.Now
				}
				if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
					res.NextObservations[key] = firstSeen
					continue
				}
				res.Recoveries = append(res.Recoveries, Recovery{
					Ticket:       t,
					Kind:         RecoveryResumeInterrupted,
					RemoveLabels: []string{labelWorking},
					Detail:       "ticket carries both Input Needed and Working (crash after partial label mutation); removing the stray Working",
				})
			}
			continue
		}

		// Plan-inventory hold (#884, Q5; review round 2 finding #1): mirrors
		// decide.go's rule 0.5 (planInventorySkip), placed before every
		// plan-dependent branch below -- an unreadable or mid-enumeration-
		// partial `.plans` directory for this ticket's repo can never prove
		// ANY plan-dependent fact (absence, a matched plan's status, its
		// staleness) for ANY ticket in that repo this pass, so it defers
		// every such ticket wholesale rather than letting it fall through to
		// a plan-dependent recovery decision.
		//
		// This is load-bearing beyond the two individually-gated branches
		// below (inverse leak, stage-aware AddLabels-nil -- both keep their
		// own inline PlanInventories checks as defense-in-depth): a real
		// ReadPlans directory-read failure always yields planByTicket[key]
		// == nil (ReadPlans returns an empty Plans slice on that error), so
		// the interrupted-resume branch's own `p != nil` guard below can
		// never even enter its body in production -- without this top-level
		// gate, control would silently fall through to the ordinary
		// RecoveryRetry path and mutate GitHub state (+Planned, -Working,
		// comment) on an unproven plan state, discarding what may actually
		// be a still-open awaiting-input escalation. Terminal-state and
		// Escalated-crash-cleanup bookkeeping above are unaffected: neither
		// reads plan data.
		if in.PlanInventories[t.Repo] != PlanInventoryVerified {
			if ts, ok := in.Observations[key]; ok {
				res.NextObservations[key] = ts
			}
			continue
		}

		// Inverse leak: a Planned, not-Working ticket with a verified-absent
		// plan file (no PlanProbes entry, or PlanProbeAbsent -- #852). A plan
		// that exists but does not yet carry status: planned is a normal
		// human-in-loop state — left alone, except status: awaiting-input,
		// which plan heal C (#1241) converges to Input Needed.
		//
		// The `&& !hasLabel(t.Labels, labelWorking)` guard is load-bearing
		// (#828 review fix #1): Planned is never removed while Working is
		// added, so a Planned+Working ticket is the NORMAL state of every
		// in-flight implementation or crashed-planning-pickup session, not
		// just a plan-missing leak. Without this guard, this branch would
		// `continue` for every such ticket whenever a plan file is present,
		// permanently starving the failure/grace/retry path below --
		// including this ticket's own stage-aware RecoveryRetry branch --
		// of any Planned+Working ticket, so a crashed session would never
		// retry or escalate.
		if hasLabel(t.Labels, labelPlanned) && !hasLabel(t.Labels, labelWorking) {
			if p := planByTicket[key]; p != nil {
				// Plan heal C (#1241): a Planned, not-Working ticket without
				// Input Needed (that branch ran upstream and owns it) whose
				// matched plan reads status: awaiting-input is stranded: Decide
				// skips it as "plan not ready" and, without Input Needed, never
				// takes the resuming path. Converge it to the shape
				// --transition input-needed natively produces for a re-planned
				// ticket: +Input Needed, Planned kept. Any other plan status is
				// left alone.
				//
				// Budget-free, like heal A: it posts planHealAwaitingInputComment
				// (never attemptMarker) and leaves Attempt at zero. It cannot
				// loop: once +Input Needed lands, the Input Needed branch owns the
				// ticket (Escalated, then auto-resume once answered) and it no
				// longer matches. A Planned+Working ticket never reaches this
				// branch and keeps the budgeted interrupted-resume path.
				//
				// Guards mirror heal A's, in the same order, every one via
				// deferObservation (inventory is defense-in-depth behind the
				// top-level hold above).
				if p.Status == "awaiting-input" {
					if in.PlanInventories[t.Repo] != PlanInventoryVerified {
						deferObservation(in.Observations, res.NextObservations, key)
						continue
					}
					if in.Snapshot == nil {
						deferObservation(in.Observations, res.NextObservations, key)
						continue
					}
					if t.OpenPRProbe != OpenPRProbeComplete {
						deferObservation(in.Observations, res.NextObservations, key)
						continue
					}
					if hasLiveWindow(t, in.Snapshot, in.WindowRepos) || t.HasOpenPR {
						deferObservation(in.Observations, res.NextObservations, key)
						continue
					}
					if unseen(t, key) {
						continue
					}
					firstSeen, ok := in.Observations[key]
					if !ok {
						firstSeen = in.Now
					}
					if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
						res.NextObservations[key] = firstSeen
						continue
					}
					res.Recoveries = append(res.Recoveries, Recovery{
						Ticket:    t,
						Kind:      RecoveryRetry,
						AddLabels: []string{labelInputNeeded},
						Comment:   planHealAwaitingInputComment(),
						Detail:    "plan heal (Planned): plan reads status: awaiting-input without Input Needed; restoring the escalation label",
					})
				}
				continue
			}
			// A plan-probe error (#852) -- the plan file exists but could not
			// be read/parsed/attributed, or its staleness could not be
			// computed -- must never be escalated to plan-invalid on what may
			// be a transient hiccup (a mid-write file, a momentary read
			// error): defer instead, preserving the grace observation exactly
			// like the nil-snapshot guard below, so a later pass can retry
			// once the condition clears. Only a genuinely verified-absent
			// plan (PlanProbeAbsent, the zero value -- no entry at all) falls
			// through to the escalation path.
			if _, gated := planProbeSkip(in.PlanProbes[key]); gated {
				deferObservation(in.Observations, res.NextObservations, key)
				continue
			}
			// A repo whose `.plans` directory could not be fully enumerated
			// this pass (#884, Q5) can never prove this ticket's plan file
			// is genuinely absent -- defer exactly like the planProbeSkip
			// guard above, rather than escalating to plan-invalid on an
			// unproven repo-wide read failure. Defense-in-depth only (review
			// round 2 finding #1): the top-level plan-inventory hold above
			// already `continue`s past this whole branch whenever
			// PlanInventories[t.Repo] != PlanInventoryVerified, so this
			// condition can never actually be true here today -- kept so a
			// future refactor that removes or narrows the top-level gate
			// cannot silently reopen this branch's own exposure.
			if in.PlanInventories[t.Repo] != PlanInventoryVerified {
				if ts, ok := in.Observations[key]; ok {
					res.NextObservations[key] = ts
				}
				continue
			}
			// A Planned ticket with a verified-absent local plan file is not
			// always a leak: plan files are ephemeral and may be mid-write, or
			// the plan legitimately lives on another host (cenci treats
			// "Planned, no local plan" as a normal state). So this path
			// mirrors the failure path's guards. A live window or an open
			// linked PR is positive evidence of progress and resets grace.
			if in.Snapshot == nil || t.OpenPRProbe != OpenPRProbeComplete {
				deferObservation(in.Observations, res.NextObservations, key)
				continue
			}
			if hasLiveWindow(t, in.Snapshot, in.WindowRepos) || t.HasOpenPR {
				continue
			}
			if unseen(t, key) {
				continue
			}
			firstSeen, ok := in.Observations[key]
			if !ok {
				firstSeen = in.Now
			}
			if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
				res.NextObservations[key] = firstSeen
				continue
			}
			res.Recoveries = append(res.Recoveries, Recovery{
				Ticket:       t,
				Kind:         RecoveryPlanInvalid,
				AddLabels:    []string{labelPlanInvalid},
				RemoveLabels: []string{labelPlanned},
				Comment:      planInvalidComment(),
				Detail:       "Planned ticket has no parseable plan file",
			})
			res.Failed = append(res.Failed, t)
			continue
		}

		// Plan heal A (#926): a Refined ticket carrying neither Planned nor
		// Working whose matched plan already reads status: planned never got its
		// Planned label (a plan that became visible after the stage-aware retry
		// below dropped only Working, a late write, a plan under a path the
		// collector had not scanned yet). Decide skips it as "not Planned" and
		// nothing else claims it, so converge it: +Planned.
		//
		// Disjoint by construction from its neighbors: the inverse-leak branch
		// above requires Planned (absent here), and the failure path below
		// requires Working (absent here), so a ticket matches at most one of the
		// three. A Refined+Working ticket therefore keeps the budgeted failure
		// path verbatim -- its AttemptsUnknown deferral, attempt tally, and
		// RecoveryFailed terminal.
		//
		// Budget-free: this is label convergence toward a plan that is already
		// ready, not a retry of failed work, so it posts planHealComment (never
		// attemptMarker) and leaves Attempt at zero. It cannot loop: once
		// +Planned lands the ticket carries Planned and no longer matches, and a
		// later crash lands in the budgeted failure path, which still terminates
		// at dispatch-failed.
		//
		// Every deferring guard -- including the live-window and open-PR ones,
		// like heal C and unlike heal B -- keeps the pending grace observation via
		// deferObservation, in the same order the failure path applies them.
		// The inventory check is defense-in-depth: the top-level hold above
		// already defers every ticket in a repo whose inventory is unverified.
		// A predicate miss (any other plan status, no matched plan) falls through
		// to the Working gate below and records no observation.
		if hasLabel(t.Labels, labelRefined) && !hasLabel(t.Labels, labelPlanned) && !hasLabel(t.Labels, labelWorking) {
			if p := planByTicket[key]; p != nil && p.Status == "planned" {
				if in.PlanInventories[t.Repo] != PlanInventoryVerified {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if in.Snapshot == nil {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if t.OpenPRProbe != OpenPRProbeComplete {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if hasLiveWindow(t, in.Snapshot, in.WindowRepos) || t.HasOpenPR {
					deferObservation(in.Observations, res.NextObservations, key)
					continue
				}
				if unseen(t, key) {
					continue
				}
				firstSeen, ok := in.Observations[key]
				if !ok {
					firstSeen = in.Now
				}
				if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
					res.NextObservations[key] = firstSeen
					continue
				}
				res.Recoveries = append(res.Recoveries, Recovery{
					Ticket:    t,
					Kind:      RecoveryRetry,
					AddLabels: []string{labelPlanned},
					Comment:   planHealComment(),
					Detail:    "plan heal (Refined): plan already reads status: planned; applying the missing Planned label",
				})
				continue
			}
		}

		// Failure path: dispatched work that may have stranded. Only Working
		// tickets qualify — a Working ticket is never re-dispatched, so the
		// reconciler and dispatcher never race over it.
		if !hasLabel(t.Labels, labelWorking) {
			continue
		}

		// Never reconcile blind: without a snapshot we cannot distinguish a dead
		// window from a healthy one, so preserve the pending grace observation
		// untouched and take no action.
		if in.Snapshot == nil {
			deferObservation(in.Observations, res.NextObservations, key)
			continue
		}

		// A non-complete open-PR probe (#881) means t.HasOpenPR could not
		// actually be proven false -- defer (preserve the grace
		// observation), mirroring the blind in.Snapshot == nil guard just
		// above, rather than risking a retry/failed label mutation on
		// unverified input.
		if t.OpenPRProbe != OpenPRProbeComplete {
			deferObservation(in.Observations, res.NextObservations, key)
			continue
		}

		// A live session or an open PR means the work reached far enough (phase 9
		// opens the PR before moving the label). Clear the grace clock and leave
		// it alone. The session is live by launch-ID verdict when the ticket has
		// a recorded launch (#1292), else by the window-name rule; an unproven
		// verdict (unknown, or unrecognized) defers exactly like the blind
		// guards above, preserving the grace observation.
		live, deferred := sessionLive(t, key, in)
		if live || t.HasOpenPR {
			continue
		}
		if deferred {
			deferObservation(in.Observations, res.NextObservations, key)
			continue
		}
		if in.LaunchVerdicts[key] == LaunchVerdictNone && unseen(t, key) {
			continue
		}

		// The failure signal holds. Start or continue the grace clock, keeping the
		// original first-seen time so the window survives restart/renumber races.
		firstSeen, ok := in.Observations[key]
		if !ok {
			firstSeen = in.Now
		}
		if in.Now.Sub(firstSeen) < in.Config.GracePeriod {
			res.NextObservations[key] = firstSeen
			continue
		}

		// Grace elapsed: recover. Durable attempt count chooses retry vs fail.
		// If the count could not be read this pass, defer rather than act on an
		// assumed zero (which would re-dispatch past the retry budget and could
		// keep a genuinely-failed ticket from ever reaching dispatch-failed).
		if in.AttemptsUnknown[key] {
			res.NextObservations[key] = firstSeen
			continue
		}
		attempts := in.Attempts[key]
		win := matchingWindow(t, in.Snapshot, in.WindowRepos)
		name, lastStatus := windowDetail(t.Number, win)
		// Dead in a surviving pane (#1292): the launch is provably dead but a
		// window named for the ticket is still open, so the comments say so
		// instead of claiming the window is gone. Only a dead verdict with a
		// surviving window changes any text; every other case keeps today's.
		comments := recoveryComments{
			window:     name,
			status:     lastStatus,
			deadInPane: in.LaunchVerdicts[key] == LaunchVerdictDead && win != nil,
		}

		// Stage-aware retry labels (#828), shared by the ordinary retry and the
		// OOM retry below: a Working ticket carrying Refined with no matched plan
		// file is a crashed planning pickup, not a crashed implementation run --
		// Planned may or may not also be present (the inverse-leak branch above
		// only claims Planned tickets that are not Working, so a
		// Planned+Refined+Working ticket with no plan file legitimately reaches
		// here too; see
		// TestReconcileWorkingRefinedAndPlannedNoPlan_FallsThroughToStageAwareRetry).
		// Recovering it with today's +Planned would dead-end it at plan-invalid
		// next pass (Planned added, still no plan file); instead, drop only
		// Working so it returns to plain Refined and is re-picked as a planning
		// candidate. Every other Working ticket keeps today's +Planned -Working
		// retry verbatim. planByTicket[key] == nil is ambiguous exactly the way
		// #852 exists to fix: nil both for a verified-absent plan and for a plan
		// file that exists but hit a probe error (ReadPlans drops probe-errored
		// files from `plans`, so they are indistinguishable from "no file at
		// all" here). Only a verified-absent plan (PlanProbeAbsent, the zero
		// value -- no PlanProbes entry at all) may nil AddLabels; a probe-errored
		// plan must defer to the ordinary +Planned retry rather than being
		// treated as verified absence (Phase 6+7 review finding #2) -- this is a
		// state-mutating call site (a durable GitHub label change plus a
		// comment), so acting on unverified input here is exactly the class of
		// bug this ticket closes, mirroring the inverse-leak branch's
		// planProbeSkip gate above. Additionally requires PlanInventoryVerified
		// (#884, Q5): a repo-wide directory read failure can never prove this
		// ticket's plan is genuinely absent either, so an unverified inventory
		// falls through to the ordinary +Planned retry instead of nil-ing
		// AddLabels. Defense-in-depth only (review round 2 finding #1): the
		// top-level plan-inventory hold at the top of the loop already defers
		// the whole ticket before this point whenever the inventory is
		// unverified, so this comparison is always true here today -- kept as a
		// backstop if the top-level gate is ever narrowed.
		addLabels := []string{labelPlanned}
		if hasLabel(t.Labels, labelRefined) && planByTicket[key] == nil && in.PlanProbes[key] == PlanProbeAbsent && in.PlanInventories[t.Repo] == PlanInventoryVerified {
			addLabels = nil
		}

		// OOM classification (#1291): every gate above already decided to
		// recover (grace elapsed, not live, no open PR, attempts readable). An
		// interrupted resume (awaiting-input plan) keeps the #853 path below
		// whatever its counter says. Otherwise a counter above the ticket's
		// baseline makes this an OOM death: the ordinary retry's labels, but
		// bounded by OOMRetryBudget instead of RetryBudget, so it is checked
		// before the attempts < RetryBudget split. No usable delta -- unreadable,
		// no baseline, a recreated container -- falls through to the ordinary
		// path unchanged: the signal only ever adds to a decision already made.
		if p := planByTicket[key]; p == nil || p.Status != "awaiting-input" {
			if delta := oomDelta(key, in, recreated); delta > 0 {
				ooms := in.OOMRetries[key]
				if ooms < in.Config.OOMRetryBudget {
					n := ooms + 1
					res.Recoveries = append(res.Recoveries, Recovery{
						Ticket:       t,
						Kind:         RecoveryRetryOOM,
						AddLabels:    addLabels,
						RemoveLabels: []string{labelWorking},
						Comment:      oomRetryComment(n, in.Config.OOMRetryBudget, delta),
						Attempt:      n,
						Detail:       fmt.Sprintf("window %s, last status %s (OOM retry %d of %d, oom_kill +%d)", name, lastStatus, n, in.Config.OOMRetryBudget, delta),
					})
					continue
				}
				res.Recoveries = append(res.Recoveries, Recovery{
					Ticket:       t,
					Kind:         RecoveryFailed,
					AddLabels:    []string{labelDispatchFailed},
					RemoveLabels: []string{labelWorking},
					Comment:      oomFailedComment(ooms),
					Attempt:      ooms,
					Detail:       fmt.Sprintf("window %s, last status %s (OOM retry budget %d exhausted, oom_kill +%d)", name, lastStatus, in.Config.OOMRetryBudget, delta),
				})
				res.Failed = append(res.Failed, t)
				continue
			}
		}

		if attempts < in.Config.RetryBudget {
			attempt := attempts + 1

			// Interrupted resume (#853): a Working ticket matched to a
			// plan still at status: awaiting-input is a resume launch
			// (manual or dispatch-triggered) that never finalized -- the
			// human's answer was collected but the session died before
			// it could complete. Recovering it with the ordinary
			// +Planned retry below would silently discard the still-open
			// escalation and route the ticket back into dispatch as if
			// it were a fresh, answerable plan (the plan's central
			// never-Planned invariant). Restore Input Needed instead,
			// bounded by the same durable attempt budget (Q2): the
			// comment below shares attemptMarker with retryComment, so
			// countAttempts tallies it, and once attempts >= RetryBudget
			// the existing RecoveryFailed branch below takes over -- no
			// unbounded restore loop. planByTicket[key] != nil already
			// implies clean front-matter parsing (ReadPlans drops
			// probe-errored files), so no extra PlanProbes gate is
			// needed here -- unlike the plan == nil cases below, which
			// remain ambiguous per #852.
			if p := planByTicket[key]; p != nil && p.Status == "awaiting-input" {
				// A repo whose `.plans` directory could not be fully
				// enumerated this pass (#884, Q5) can never prove this
				// resumed ticket's matched plan/status either -- defer
				// exactly like the inverse-leak branch above, rather than
				// taking this state-mutating action (label swap + comment)
				// on unproven inventory data (Phase 6+7 review finding #2).
				// Defense-in-depth only (review round 2 finding #1): the
				// top-level plan-inventory hold at the top of the loop
				// already defers the whole ticket before this branch is
				// ever reached whenever the inventory is unverified -- this
				// specific branch additionally requires p != nil, which a
				// real ReadPlans directory-read failure can never produce
				// (Plans is always empty on that error), so this condition
				// is unreachable in production today. Kept only as a
				// backstop if the top-level gate is ever narrowed --
				// nothing currently distinguishes this inner guard from the
				// top-level one in either production or tests.
				if in.PlanInventories[t.Repo] != PlanInventoryVerified {
					res.NextObservations[key] = firstSeen
					continue
				}
				res.Recoveries = append(res.Recoveries, Recovery{
					Ticket:       t,
					Kind:         RecoveryResumeInterrupted,
					AddLabels:    []string{labelInputNeeded},
					RemoveLabels: []string{labelWorking},
					Comment:      comments.resumeInterrupted(attempt),
					Attempt:      attempt,
					Detail:       fmt.Sprintf("window %s, last status %s (attempt %d): resume interrupted, restoring Input Needed", name, lastStatus, attempt),
				})
				continue
			}

			res.Recoveries = append(res.Recoveries, Recovery{
				Ticket:       t,
				Kind:         RecoveryRetry,
				AddLabels:    addLabels,
				RemoveLabels: []string{labelWorking},
				Comment:      comments.retry(attempt),
				Attempt:      attempt,
				Detail:       fmt.Sprintf("window %s, last status %s (attempt %d)", name, lastStatus, attempt),
			})
			// Observation resolved into an action; drop it (the ticket leaves
			// Working and re-enters the dispatch queue via its still-present plan).
			continue
		}

		res.Recoveries = append(res.Recoveries, Recovery{
			Ticket:       t,
			Kind:         RecoveryFailed,
			AddLabels:    []string{labelDispatchFailed},
			RemoveLabels: []string{labelWorking},
			Comment:      comments.failed(attempts),
			Attempt:      attempts,
			Detail:       fmt.Sprintf("window %s, last status %s (%d attempts exhausted)", name, lastStatus, attempts),
		})
		res.Failed = append(res.Failed, t)
	}

	res.NextOOMLastSeen, res.NextOOMBaselines = nextOOMState(in, res.NextObservations, recreated)

	// Orphan plans: plan files whose ticket is not open. Report only — no gh
	// mutation, no auto-delete.
	plans := make([]Plan, len(in.Plans))
	copy(plans, in.Plans)
	sort.Slice(plans, func(i, j int) bool {
		if plans[i].Repo != plans[j].Repo {
			return plans[i].Repo < plans[j].Repo
		}
		if plans[i].TicketID != plans[j].TicketID {
			return plans[i].TicketID < plans[j].TicketID
		}
		return plans[i].Path < plans[j].Path
	})
	for i := range plans {
		p := plans[i]
		if openTicket[planKey(p.Repo, p.TicketID)] {
			continue
		}
		res.Recoveries = append(res.Recoveries, Recovery{
			Ticket: Ticket{Repo: p.Repo, Number: p.TicketID},
			Kind:   RecoveryOrphanPlan,
			Detail: fmt.Sprintf("orphan plan %s (ticket #%d not open)", p.Path, p.TicketID),
		})
	}

	return res
}

// deferObservation preserves key's pending grace-clock observation (if any)
// from observations into next, without producing a Recovery. Shared by every
// "must not act on unverified or blind input" guard in Reconcile -- a nil
// snapshot, a non-complete open-PR probe (#881), or a plan-probe error
// (#852) -- so a ticket stuck behind a chronically blind/non-complete signal
// never silently resets its grace clock (watch/docs/dispatch-reconcile.md's
// "clear the retry counter only for healthy tickets, not deferred verdicts"
// rule).
func deferObservation(observations, next map[string]time.Time, key string) {
	if ts, ok := observations[key]; ok {
		next[key] = ts
	}
}

// oomRecreatedContainers returns the containers whose counter read this pass is
// below their stored last-seen value (#1291): the container was recreated, so
// its new cgroup's counter cannot be compared with anything stored for the old
// one. Nothing is classified against it this pass, and nextOOMState drops it
// from every ticket's baseline.
func oomRecreatedContainers(in ReconcileInputs) map[string]bool {
	recreated := map[string]bool{}
	for c, cur := range in.OOMCounters {
		if prev, ok := in.OOMLastSeen[c]; ok && cur < prev {
			recreated[c] = true
		}
	}
	return recreated
}

// oomBaseline is the baseline key's delta is measured from: the stored one
// when the grace observation already existed at the start of this pass, else
// (the observation is created this pass) the start-of-pass last-seen values of
// its candidates -- the reading from before the death was first seen.
// Recreated containers are left out either way.
func oomBaseline(key string, in ReconcileInputs, recreated map[string]bool) map[string]int64 {
	var src map[string]int64
	if _, had := in.Observations[key]; had {
		src = in.OOMBaselines[key]
	} else {
		src = map[string]int64{}
		for _, c := range in.OOMCandidates[key] {
			if v, ok := in.OOMLastSeen[c]; ok {
				src[c] = v
			}
		}
	}
	base := map[string]int64{}
	for c, v := range src {
		if !recreated[c] {
			base[c] = v
		}
	}
	return base
}

// oomDelta is how far key's candidate containers' counters rose above its
// baseline this pass (#1291). A candidate that is unreadable this pass, has no
// baseline, or was recreated contributes nothing, so 0 means "no OOM evidence"
// and never defers anything.
func oomDelta(key string, in ReconcileInputs, recreated map[string]bool) int64 {
	base := oomBaseline(key, in, recreated)
	var delta int64
	for _, c := range in.OOMCandidates[key] {
		b, hasBase := base[c]
		cur, readable := in.OOMCounters[c]
		if hasBase && readable && cur > b {
			delta += cur - b
		}
	}
	return delta
}

// nextOOMState builds the OOM state to persist (#1291). Last-seen is advanced
// once, after every ticket was evaluated, to each counter read this pass; a
// container not read keeps its old value (never pruned: the probe skips repos
// with no Working ticket, and the recreate rule keeps stale values safe). A
// baseline exists exactly for the keys in next (the observations to persist)
// that have one, so it is created, carried and dropped with the observation.
func nextOOMState(in ReconcileInputs, next map[string]time.Time, recreated map[string]bool) (map[string]int64, map[string]map[string]int64) {
	lastSeen := make(map[string]int64, len(in.OOMLastSeen)+len(in.OOMCounters))
	maps.Copy(lastSeen, in.OOMLastSeen)
	maps.Copy(lastSeen, in.OOMCounters)
	baselines := map[string]map[string]int64{}
	for key := range next {
		if base := oomBaseline(key, in, recreated); len(base) > 0 {
			baselines[key] = base
		}
	}
	return lastSeen, baselines
}

// planHealPastPlanning (#1639, #2044) reports whether t's recorded pipeline
// stage is waiting_for_plan_approval or later, the point past which plan heal B
// must not fire, and whether that could be verified at all. known is false --
// and the caller defers -- for a StageProbeError, a probe value outside the
// closed set, and a present probe whose stage the pipeline does not register
// (pipeline.StageAtOrAfter reports the latter), so an unverified read never
// reads as "before waiting_for_plan_approval". No recorded pipeline run
// (StageProbeAbsent) is verified and not past planning.
func planHealPastPlanning(t Ticket) (past, known bool) {
	switch t.StageProbe {
	case StageProbeAbsent:
		return false, true
	case StageProbePresent:
		return pipeline.StageAtOrAfter(pipeline.Stage(t.Stage), pipeline.StageWaitingForPlanApproval)
	default:
		return false, false
	}
}

// numberedWindow reports whether name is "<number>" or "<number>-...".
func numberedWindow(number int, name string) bool {
	prefix := strconv.Itoa(number)
	return name == prefix || strings.HasPrefix(name, prefix+"-")
}

// ticketWindow reports whether w may be a window of t: named for its number and
// not positively another repository's. An owned run names its repository, and a
// tmux window is placed by repos (resolveWindowRepos). A row that says neither
// counts.
func ticketWindow(t Ticket, w watch.WindowState, repos map[WindowRef]string) bool {
	if !numberedWindow(t.Number, w.WindowName) {
		return false
	}
	if w.IsOwnedRun() {
		return w.RepoKey == "" || w.RepoKey == herdr.RepoKey(t.Repo)
	}
	repo, placed := repos[WindowRef{Socket: w.Socket, PaneID: w.PaneID}]
	return !placed || strings.EqualFold(repo, t.Repo)
}

// hasLiveWindow reports whether the snapshot holds a window of t (ticketWindow)
// that is not stopped; a missing or stopped window is dead.
func hasLiveWindow(t Ticket, snap *watch.StateSnapshot, repos map[WindowRef]string) bool {
	if snap == nil {
		return false
	}
	for _, w := range snap.Windows {
		if ticketWindow(t, w, repos) && w.Status != "stopped" {
			return true
		}
	}
	return false
}

// sessionLive reports whether t's session counts as live in the two
// Working-gated branches (#1292), and whether the judgment must be deferred.
// The ticket's launch-ID verdict decides when it has one: live is live, dead is
// not live whatever the window is named or says, and unknown -- or any value
// outside the closed set, failing closed -- is neither: deferred=true, and the
// caller preserves the grace observation and produces no Recovery. A ticket with
// no verdict (LaunchVerdictNone: no recorded launch, an invalid one, or an
// unreadable state file) keeps the window-name rule, hasLiveWindow, unchanged.
//
// Only the failure path and the Input Needed + Working stray cleanup call it;
// the plan heals A, B and C keep hasLiveWindow.
func sessionLive(t Ticket, key string, in ReconcileInputs) (live, deferred bool) {
	switch in.LaunchVerdicts[key] {
	case LaunchVerdictNone:
		return hasLiveWindow(t, in.Snapshot, in.WindowRepos), false
	case LaunchVerdictLive:
		return true, false
	case LaunchVerdictDead:
		return false, false
	default: // LaunchVerdictUnknown and anything unrecognized
		return false, true
	}
}

// matchingWindow returns the first window of t (ticketWindow), regardless of
// status, so a recovery can report the dead window's name and last status.
func matchingWindow(t Ticket, snap *watch.StateSnapshot, repos map[WindowRef]string) *watch.WindowState {
	if snap == nil {
		return nil
	}
	for i := range snap.Windows {
		if ticketWindow(t, snap.Windows[i], repos) {
			return &snap.Windows[i]
		}
	}
	return nil
}

// windowDetail resolves the window name and last status to report. A missing
// window reports the bare number and "gone".
func windowDetail(number int, w *watch.WindowState) (name, status string) {
	if w == nil {
		return strconv.Itoa(number), "gone"
	}
	status = w.Status
	if status == "" {
		status = "unknown"
	}
	return w.WindowName, status
}

// recoveryComments picks, per recovery kind, between today's comment (the
// window is gone) and the dead-in-pane variant (#1292: the window survived but
// its launch has no process left). Both variants of a kind carry the same
// marker, so countAttempts and the escalation-answer classifier treat them
// alike.
type recoveryComments struct {
	window, status string
	deadInPane     bool
}

func (c recoveryComments) retry(attempt int) string {
	if c.deadInPane {
		return retryDeadInPaneComment(attempt, c.window, c.status)
	}
	return retryComment(attempt, c.window, c.status)
}

func (c recoveryComments) resumeInterrupted(attempt int) string {
	if c.deadInPane {
		return resumeInterruptedDeadInPaneComment(attempt, c.window, c.status)
	}
	return resumeInterruptedComment(attempt, c.window, c.status)
}

func (c recoveryComments) failed(attempts int) string {
	if c.deadInPane {
		return failedDeadInPaneComment(attempts, c.window, c.status)
	}
	return failedComment(attempts, c.window, c.status)
}

// deadInPaneText is the phrase every dead-in-pane comment carries (AC8). It
// names only the window -- never the launch ID or container, which are internals.
const deadInPaneText = "is still open but its agent process was gone"

// requeueText ends both retry comments. It promises no relaunch: a re-plan that
// died after `cenci pipeline reset` has no authorization left and is held
// (#2081).
const requeueText = "The ticket goes back to dispatch, which launches a saved plan only if its authorization allows; " +
	"if dispatch holds it, review the plan and run `cenci dispatch approve` or re-run `/cenci:implement` attended."

// retryDeadInPaneComment is retryComment for a window that survived its dead
// agent (#1292); same attemptMarker.
func retryDeadInPaneComment(attempt int, window, status string) string {
	return fmt.Sprintf("%s\n🔄 cenci dispatch attempt %d: window `%s` %s (last status %s). "+
		"%s", attemptMarker, attempt, window, deadInPaneText, status, requeueText)
}

// resumeInterruptedDeadInPaneComment is resumeInterruptedComment for a window
// that survived its dead agent (#1292); same attemptMarker.
func resumeInterruptedDeadInPaneComment(attempt int, window, status string) string {
	return fmt.Sprintf("%s\n↩️ cenci dispatch attempt %d: the resumed session's window `%s` %s (last status %s) "+
		"before it could finish. Restoring `%s` so the escalation can be re-triggered.", attemptMarker, attempt, window, deadInPaneText, status, labelInputNeeded)
}

// failedDeadInPaneComment is failedComment for a window that survived its dead
// agent (#1292); same failedMarker.
func failedDeadInPaneComment(attempts int, window, status string) string {
	return fmt.Sprintf("%s\n⛔ cenci dispatch failed after %d attempt(s): window `%s` %s (last status %s). "+
		"Labeled `%s` — clear the label or re-plan to retry.", failedMarker, attempts, window, deadInPaneText, status, labelDispatchFailed)
}

func retryComment(attempt int, window, status string) string {
	return fmt.Sprintf("%s\n🔄 cenci dispatch attempt %d: window `%s` is gone (last status %s). "+
		"%s", attemptMarker, attempt, window, status, requeueText)
}

// resumeInterruptedComment (#853) is posted when the reconciler classifies a
// dead Working ticket with an awaiting-input draft as an interrupted resume.
// It deliberately embeds the SAME attemptMarker retryComment uses, so
// countAttempts' shared durable tally is not doubled by a distinct marker
// (Q2's bounded-restore requirement) -- its text is otherwise content-
// distinct from retryComment (#446). The tally counts it only when the active
// gh login posted it and the marker sits outside `>` lines (#868), so forged
// or quoted copies never spend this shared budget.
func resumeInterruptedComment(attempt int, window, status string) string {
	return fmt.Sprintf("%s\n↩️ cenci dispatch attempt %d: the resumed session's window `%s` is gone (last status %s) "+
		"before it could finish. Restoring `%s` so the escalation can be re-triggered.", attemptMarker, attempt, window, status, labelInputNeeded)
}

func failedComment(attempts int, window, status string) string {
	return fmt.Sprintf("%s\n⛔ cenci dispatch failed after %d attempt(s): window `%s` is gone (last status %s). "+
		"Labeled `%s` — clear the label or re-plan to retry.", failedMarker, attempts, window, status, labelDispatchFailed)
}

// oomRemediesText names the three settings a human can change when sessions
// keep getting OOM-killed (#1291).
const oomRemediesText = "raise `sandbox.memoryLimit`, lower `dispatch.concurrencyCap`, or raise `dispatch.memoryHeadroom`"

// oomRetryComment (#1291) is posted by an OOM retry: retry n of budget, with
// the counter delta that classified it. It carries oomRetryMarker -- never
// attemptMarker -- and, like every ticket comment, names no container,
// runtime or launch ID.
func oomRetryComment(n, budget int, delta int64) string {
	return fmt.Sprintf("%s\n🧠 cenci OOM retry %d of %d: the out-of-memory killer ended this session "+
		"(its container's `oom_kill` counter rose by %d). This retry is not charged against `dispatch.retryBudget`; "+
		"the ticket is re-queued for pickup after `dispatch.oomBackoff`. If this keeps happening, %s.",
		oomRetryMarker, n, budget, delta, oomRemediesText)
}

// oomFailedComment (#1291) is posted when an OOM-classified recovery finds
// dispatch.oomRetryBudget spent. It carries failedMarker, so it is the same
// terminal dispatch-failed state as failedComment for every consumer.
func oomFailedComment(oomRetries int) string {
	return fmt.Sprintf("%s\n⛔ cenci dispatch failed: the out-of-memory killer ended this session again after %d OOM "+
		"retr(ies) (`dispatch.oomRetryBudget`). Labeled `%s` — %s, then clear the label or re-plan to retry.",
		failedMarker, oomRetries, labelDispatchFailed, oomRemediesText)
}

// planHealComment (#926) is posted by heals A and B (Refined without Planned,
// and a stale Input Needed escalation): the ticket's plan file already reads
// status: planned, so Planned was applied (and a stale Input Needed cleared, if
// present). Dispatch may still hold the plan, so the comment promises no launch.
// It carries planHealMarker -- never attemptMarker.
func planHealComment() string {
	return fmt.Sprintf("%s\n🩹 cenci: this ticket's plan file already reads `status: planned`, so `%s` was applied "+
		"(and a stale `%s` escalation cleared, if present). Dispatch launches it only if the plan's authorization "+
		"allows. If dispatch holds it, review the plan, then run `cenci dispatch approve` or re-run "+
		"`/cenci:implement` attended.",
		planHealMarker, labelPlanned, labelInputNeeded)
}

// planHealAwaitingInputComment (#1241) is posted by heal C (a Planned ticket
// without Input Needed whose plan file reads status: awaiting-input): the
// escalation label was restored. It carries planHealMarker -- never
// attemptMarker -- and quotes no plan contents or config values.
func planHealAwaitingInputComment() string {
	return fmt.Sprintf("%s\n🩹 cenci: this ticket's plan file reads `status: awaiting-input`, so `%s` was restored. "+
		"Once the escalation's question is answered on this ticket, the run resumes if its escalation anchor is still valid.",
		planHealMarker, labelInputNeeded)
}

func planInvalidComment() string {
	return fmt.Sprintf("%s\n⚠️ cenci: this ticket is `%s` but has no parseable plan file in `.plans/`. "+
		"Labeled `%s` — re-run planning to produce a plan.", planInvalidMarker, labelPlanned, labelPlanInvalid)
}

// reconcileStuckComment (#265) is posted when the runner escalates a ticket
// whose gh apply kept failing for the apply-retry budget. It is distinct from
// failedComment: dispatch-failed means the dispatched work failed, while
// reconcile-stuck means reconciliation itself could not apply its verdict.
func reconcileStuckComment() string {
	return fmt.Sprintf("%s\n🛑 cenci: this ticket's reconciliation could not be applied after repeated attempts. "+
		"Labeled `%s` — reconciliation itself is stuck (distinct from `%s`, which means the dispatched work failed). "+
		"Clear the label once `gh` connectivity/permissions are restored to retry.", reconcileStuckMarker, labelReconcileStuck, labelDispatchFailed)
}
