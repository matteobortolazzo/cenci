package babysit

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

// tick is tickWith with no checkpoint: what every caller that does not persist
// the state mid-tick (the tests) uses.
func tick(s *State) (bool, time.Duration, error) {
	return tickWith(s, nil)
}

// tickWith is tickWithSettings with the fallback host settings (the 60m ceiling,
// probe off): the callers that run no Run loop (the tests) use it.
func tickWith(s *State, checkpoint func() error) (bool, time.Duration, error) {
	return tickWithSettings(s, checkpoint, fallbackSettings)
}

// tickWithSettings is one supervisor tick. checkpoint, when set, persists the
// state before the branch update's one mutation (#1475): if it fails, no update
// is made. Run passes a closure over save; tick passes nil. settings caps the
// quiet backoff and names what ends the wait in the quiet line (#1712).
//
// The tick is five steps over one tickRun (#1945), run in the order their side
// effects must happen: the terminal PR, the repair-writer selection, the feedback
// and discussion pass, the review launch and the automerge hand-off. A step that
// ends the tick says so in its result; this function owns the defer and the
// clearWait, so they cover every exit.
func tickWithSettings(s *State, checkpoint func() error, settings hostSettings) (bool, time.Duration, error) {
	// The pre-step's has-session answer (#1711) and Core's refusal (#2046) are good
	// for this tick only.
	defer func() { s.probe, s.coreDown = nil, nil }()
	// #1713: this tick records its own wait, so one that ends with no hold leaves
	// none (P30).
	clearWait(s)
	t := &tickRun{s: s, checkpoint: checkpoint, settings: settings}
	if done, terminal, err := handleTerminalPR(t); done {
		return terminal, 0, err
	}
	if delay, done, err := selectRepairWriter(t); done || err != nil {
		return false, delay, err
	}
	if err := feedbackAndDiscussionPass(t); err != nil {
		return false, 0, err
	}
	if err := reviewLaunchStep(t); err != nil {
		return false, 0, err
	}
	return false, handOffToAutomerge(t), nil
}

// tickRun is the state one tick's steps share (#1945). tickWithSettings used to
// hold these as locals that later blocks read and changed in place, so a value a
// step reads from an earlier step, or changes for a later one, lives here and is
// only ever read and written as t.<field>: never copied into a local and written
// back. The only locals a step makes of it are s and pr, which no step changes
// once handleTerminalPR has read the PR. Every field is zero until the step that
// owns it runs.
type tickRun struct {
	s          *State
	checkpoint func() error
	settings   hostSettings

	// pr is read once by handleTerminalPR; checks by selectRepairWriter.
	pr     prView
	checks []check

	// The ledger's answer for this tick (selectRepairWriter), and the flags the
	// repair-writer selection leaves for the review launch and the hand-off.
	ledgerHeld, ledgerKnown bool
	actionable              bool
	conflictHeld            bool
	ciLaunched              bool
	capWaiting              bool
	repairStarted           bool
	updateIssued            bool
	// writerBlocked: another run holds the PR, so no further writer starts.
	// mergeCapped: the merge-repair budget is used up, sent or unsent notice.
	writerBlocked, mergeCapped bool

	// observed is the tick's view of the repair workers: the pane inventory, read
	// lazily by live and memoized here, or a Core target's ledger entries.
	observed *workerLiveness
	// workerNotes carries this tick's recovery instructions into AutomergeDetail.
	workerNotes []string

	// The feedback reads (feedbackAndDiscussionPass) and what they were judged to.
	comments           []comment
	commentsComplete   bool
	reviews            []review
	reviewsComplete    bool
	discussion         []discussionComment
	discussionComplete bool
	permission         func(login string) writePermission
	discussionVerdict  feedbackVerdict
	receiptRejections  []string
	verdict            feedbackVerdict

	// fleetEnabled is the fleet automerge switch, read once by reviewLaunchStep.
	fleetEnabled bool
}

// live is the tick's one view of the repair workers (#1457), read lazily and
// memoized in t.observed, so a quiet green tick never probes panes. A Core
// target's view is the ledger's, filled by selectRepairWriter (#2046). A state
// with no recorded target can launch nothing, so it answers no worker and the
// launch site records its hold; automerge still reads t.observed. An unreadable
// inventory fails the tick (watch/docs/error-handling.md), never "no worker".
func (t *tickRun) live() (workerLiveness, error) {
	s := t.s
	if !usableTmuxTarget(s) && !coreArmed(s) {
		return workerLiveness{}, nil
	}
	if t.observed == nil {
		w, err := observeWorkers(s)
		if err != nil {
			recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
			recordFailureWait(s, reasonWorkflowLaunchFailed, err, conflictDetail(s, prConflicting(t.pr)))
			return w, err
		}
		t.observed = &w
	}
	return *t.observed, nil
}

// handleTerminalPR is the first step: it reads the PR and ends the tick for one
// that is MERGED or CLOSED. done says the tick ends here, with terminal as its
// first result and err as its error; a PR that is still open reads into t.pr and
// continues.
func handleTerminalPR(t *tickRun) (done, terminal bool, err error) {
	s := t.s
	if err := ghJSON(&t.pr, "pr", "view", s.PR, "--repo", s.Repo, "--json", prViewFields); err != nil {
		s.CIStatus = ciStatusUnknown
		// The PR body never decoded, so there is no fresh HeadRefOID to bind
		// the clock to; noteChecksUnknown with a blank headSHA neither
		// restarts nor adopts anything -- it only starts the clock if none
		// is running yet (#924 Q1: a genuine read failure shares the same
		// settle clock as the zero-checks cause).
		noteChecksUnknown(s, "")
		recordUpstreamReadFailure(s, reasonUpstreamPRUnreadable, err)
		// The logged reason only: the log's detail is the gh command line and its
		// class sits in the condition bracket, neither of them a hold reason.
		recordWait(s, reasonUpstreamPRUnreadable, conflictDetail(s, false), "")
		return true, false, err
	}
	pr := t.pr
	if pr.State == "MERGED" || pr.State == "CLOSED" {
		// #1469: a repair waiting for capacity is over with the PR. The wait is
		// dropped before Run removes the state file, so no record outlives it.
		dropCapacityWait(s)
		if pr.State == "MERGED" {
			_, _, _ = execGh("label", "create", "Implemented", "--repo", s.Repo, "--color", "6F42C1", "--description", "PR merged — done")
			var childErrs []error
			var closedChildren []int
			for _, i := range pr.ClosingIssuesReferences {
				// #2039: only a number in the PR's own repository names an issue
				// of s.Repo. A skip is not an error: retrying could not change it.
				switch classifyClosingIssue(pr.URL, i) {
				case issueRepoSame:
				case issueRepoOther:
					fmt.Printf("PR #%s: closing issue #%d is in another repository; not relabeled\n", s.PR, i.Number)
					continue
				default:
					fmt.Printf("PR #%s: closing issue #%d has an unknown repository; not relabeled\n", s.PR, i.Number)
					continue
				}
				if _, stderr, err := execGh("issue", "edit", strconv.Itoa(i.Number), "--repo", s.Repo, "--add-label", "Implemented", "--remove-label", "In Review"); err != nil {
					childErrs = append(childErrs, fmt.Errorf("label issue #%d: %s: %w", i.Number, strings.TrimSpace(stderr), err))
					continue
				}
				closedChildren = append(closedChildren, i.Number)
			}
			// #811: reconcile every native split-parent this tick's closed
			// children reach, before the terminal report below -- a held
			// parent (an unresolved gap report, or #2029's no coverage audit)
			// still prints its own distinguishable line first, and any
			// graph/comment-read or comment-post failure joins alongside
			// childErrs as a non-terminal error rather than silently
			// discarding the child relabel work that already succeeded above.
			// The audit evidence is the PR's full closing list, not
			// closedChildren: a failed parent relabel is no missing audit.
			outcomes, parentErr := reconcileParents(s.Repo, closedChildren, pr.ClosingIssuesReferences)
			for _, o := range outcomes {
				switch o.Kind {
				case parentOutcomeHeld:
					fmt.Printf("Parent #%d held: unresolved acceptance-criteria gap report on its comment thread; not auto-closing\n", o.Parent)
				case parentOutcomeUnaudited:
					fmt.Printf("Parent #%d held: no coverage audit ran; run /cenci:close %d\n", o.Parent, o.Parent)
				}
			}
			if err := errors.Join(append(childErrs, parentErr)...); err != nil {
				// The daemon loop retries without printing the error, so this
				// line is its only trace.
				fmt.Printf("PR #%s merged: reconciliation failed, will retry: %s\n", s.PR, sanitizeBounded(err.Error(), workerNoteMaxLen))
				return true, false, err
			}
		}
		fmt.Printf("PR #%s %s: %s %s\n", s.PR, strings.ToLower(pr.State), pr.Title, pr.URL)
		return true, true, nil
	}
	return false, false, nil
}

// selectRepairWriter is the second step: the tick's inputs (launch target,
// ledger, closing issues, pin, checks, CI clock), the work hold, and the one
// branch writer a tick may start, in priority order: merge repair, then CI repair,
// then the branch update. done says the tick ends here with delay as its wait (the
// work hold and a held repair); an error ends it with a zero delay. It fills
// t.checks, the ledger flags, t.actionable and the writer flags the later steps
// read.
//
// The results are ordered delay, done, err on purpose: the old body's
// `return false, 0, err` and `return false, delay, nil` fail to compile here until
// they are converted.
func selectRepairWriter(t *tickRun) (delay time.Duration, done bool, err error) {
	s := t.s
	pr := t.pr
	// #1711: a supervisor counting target-gone launch failures, or held for a
	// missing launch target, probes its recorded target once before anything
	// launches this tick. A live target ends the count and the hold; a gone one
	// moves to the live enrolled session when there is one. It runs after the
	// MERGED/CLOSED return (no tmux read for a finished PR) and before the
	// workers are probed, so the tick launches on the target it settled on.
	ensureLaunchTarget(s)
	// #1469: every live tick lets the shared admission ledger release the
	// reservations a complete tmux inventory proves gone, whoever made them, so the
	// next admitter sees the freed slots.
	held, known := reconcileCapacity(s)
	t.ledgerHeld, t.ledgerKnown = len(held) > 0, known
	if !usableTmuxTarget(s) {
		w := ledgerWorkers(held, known)
		t.observed = &w
	}
	// Publish the close guard's join key from data this tick already fetched
	// — no extra API calls (#787) -- before the checks fetch runs, so a
	// checks failure still leaves it populated (#923).
	s.ClosingIssues = nil
	for _, i := range pr.ClosingIssuesReferences {
		s.ClosingIssues = append(s.ClosingIssues, i.Number)
	}
	// #870: the first successful view of a state with no pin (a failed arm read,
	// or a state written before the pin existed) pins here, before the checks
	// fetch, so a checks failure still leaves the pin persisted.
	pinGrantIfAbsent(s, pr)
	t.checks, err = fetchChecks(s.PR, s.Repo)
	if err != nil {
		s.CIStatus = ciStatusUnknown
		noteChecksUnknown(s, pr.HeadRefOID)
		recordUpstreamReadFailure(s, reasonUpstreamChecksUnreadable, err)
		recordWait(s, reasonUpstreamChecksUnreadable, conflictDetail(s, prConflicting(pr)), "")
		return 0, false, err
	}
	s.CIStatus = ciStatus(t.checks)
	if s.CIStatus == ciStatusUnknown {
		// Zero checks reported (#924 D2): start/maintain the same settle
		// clock a genuine read failure above uses.
		noteChecksUnknown(s, pr.HeadRefOID)
	} else {
		// Real checks are present again -- wipe any clock a prior tick's
		// zero-checks or read-failure observation started, so a later gap
		// starts its own fresh window (#924).
		clearChecksClock(s)
	}
	// Keep observing open PRs while local work is disabled. Preserve the
	// outstanding worker, attempt and feedback records for the next enabled
	// tick; no repair, attention window, branch update or merge may start.
	if hold := supervisorPolicy(s.Repo).WorkHold(); hold != "" {
		recordHold(s, hold, "", "")
		recordWait(s, hold, conflictDetail(s, prConflicting(pr)), "")
		dropCapacityWait(s)
		s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, false, nil, t.ledgerHeld, t.ledgerKnown)
		s.CurrentDelaySeconds = s.IntervalSeconds
		return time.Duration(s.CurrentDelaySeconds) * time.Second, true, nil
	}
	t.actionable = s.CIStatus == ciStatusPending || (s.CIStatus == ciStatusFailing && s.RepairPending)
	// Conflict repair owns the branch ahead of CI repair and review work.
	conflicting := prConflicting(pr)
	if prConflictCleared(pr) && (s.ConflictNotifiedSHA != "" || s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0) {
		// Release before CI dispatch: even a CI retry-cap return must retain
		// the authoritative observation that this conflict episode ended. A
		// merge-repair worker that outlives GitHub's clear read may still push,
		// so the release waits for the first clear tick after it has ended.
		w, err := t.live()
		if err != nil {
			return 0, false, err
		}
		if w.merging() {
			running := "merge-repair window " + s.PR + "-merge-repair is still running"
			if !w.mergeLive {
				running = w.describe(s.PR)
			}
			fmt.Printf("PR #%s reports no merge conflicts, but %s; keeping the conflict episode until it ends\n", s.PR, running)
		} else {
			s.ConflictNotifiedSHA = ""
			s.ConflictRepairSHA = ""
			s.ConflictFixAttempts = 0
			s.Status = "running"
		}
	}
	// UNKNOWN is not proof that a repair finished. Keep other branch writers
	// deferred until GitHub authoritatively reports this episode clear.
	t.conflictHeld = conflicting || s.ConflictRepairSHA != "" || s.ConflictNotifiedSHA != "" || s.ConflictFixAttempts != 0
	if t.conflictHeld {
		t.actionable = true
	}
	var failing []string
	for _, c := range t.checks {
		if c.Bucket == "fail" {
			failing = append(failing, c.Name)
		}
	}
	// At most one branch writer launches per tick, in priority order: merge
	// repair for an observed conflict, then CI repair, then babysit-review
	// below. A live CI or merge worker for this PR suppresses all of them.
	t.ciLaunched = false
	// #1469: capWaiting is set when the admission ledger refused a repair this
	// tick (it waits for capacity); repairStarted when one was launched.
	t.capWaiting, t.repairStarted = false, false
	switch {
	case conflicting:
		// Merge repair is independent of automerge policy. A successful
		// dispatch keeps polling so a repaired push can release the hold.
		t.actionable = true
		if pr.HeadRefOID == "" {
			// No key to dedup on -- opening a window every tick would be
			// wrong (the Assumptions' degenerate case), so this only
			// observes and prints, leaving repair bookkeeping untouched.
			// reasonHeadSHAUnknown's own automerge hold already covers the
			// same underlying condition.
			fmt.Printf("PR #%s %s\n", s.PR, mergeRepairUnknownHead)
			recordWait(s, mergeRepairUnknownHead, mergeRepairDetail(s), "")
			break
		}
		outcome, err := repairConflict(s, pr, t.live, t.checkpoint)
		if err != nil {
			return 0, false, err
		}
		if outcome == repairHeld {
			// #1738: the missing-Claude hold is this tick's automerge decision, and
			// runAutomerge below would overwrite it. Mirror the WorkHold return
			// above: no capacity wait, and the delay back at the base interval, so
			// the hold is rechecked every tick.
			dropCapacityWait(s)
			s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, false, nil, t.ledgerHeld, t.ledgerKnown)
			s.CurrentDelaySeconds = s.IntervalSeconds
			return time.Duration(s.CurrentDelaySeconds) * time.Second, true, nil
		}
		t.capWaiting = outcome == repairWaiting
		t.repairStarted = outcome == repairLaunched
		t.writerBlocked = outcome == repairBlocked
		t.mergeCapped = outcome == repairCapped
	case !t.conflictHeld && len(failing) > 0:
		if !s.CIRepairTracked && s.LastRepairedSHA != "" && s.LastRepairedSHA == pr.HeadRefOID {
			// Legacy hold: a state written before #1457 recorded this head's
			// launch without the tracking marker, and that worker (possibly a
			// pre-#1455 slug-named window) cannot be probed. Keep the old
			// same-head dedup and say how to recover, rather than silently
			// treating the worker as gone. A head change or a reset ends it.
			note := fmt.Sprintf("ci-repair was already launched for head commit %s by an earlier cenci version and cannot be tracked; let that worker finish in tmux session %s, or run cenci babysit reset %s to retry this head", pr.HeadRefOID, s.LaunchSession, s.PR)
			fmt.Printf("PR #%s has failing CI checks: %s\n", s.PR, note)
			t.workerNotes = append(t.workerNotes, note)
			break
		}
		w, err := t.live()
		if err != nil {
			return 0, false, err
		}
		if w.any() {
			// No launch and no attempt consumed, at this head or a new one:
			// an ended worker is retried on the first tick after it ends.
			fmt.Printf("PR #%s has failing CI checks at head commit %s; %s, no new window opened\n", s.PR, pr.HeadRefOID, w.describe(s.PR))
			if w.unknown || len(w.held) > 0 {
				recordWait(s, w.describe(s.PR), "", "") // a dead Core must not look like quiet polling
			}
			break
		}
		if s.FixAttempts >= fixCap {
			// #1456: the CI budget is used up. Open the one babysit-attention
			// session for the paused episode recorded here, and fall
			// through -- the rest of the tick (merge repair, feedback, review,
			// automerge, MERGED/CLOSED detection on later ticks) keeps running.
			// Only CI repair is paused. The pause is cleared by a fresh green
			// result below or a host reset, never by a poll, push or restart.
			// #1457: reached only with no live writer, whether or not the head
			// ever changed.
			// The pause is recorded even when the notice is held (#1682). A sent
			// notice asks for no launch, so it is checked before the hold.
			s.CIRepairPaused = true
			if s.CICapNotified || holdWorkerLaunch(s, "babysit-attention") {
				break
			}
			if err := openAttention(s, s.PR+" CI retry cap reached", t.checkpoint, func(sent bool) { s.CICapNotified = sent }); err != nil {
				// One-decision-per-tick (Decision 7, #854): without this, a
				// failed workflow dispatch on an enabled automerge tick
				// returned tick's error with no automerge decision recorded
				// at all, leaving a stale decision from the previous tick
				// displayed. CICapNotified stays false, so Run's retry
				// backoff retries the notification on a later tick.
				recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
				return 0, false, err
			}
			break
		}
		if holdWorkerLaunch(s, "ci-repair") {
			break
		}
		outcome, err := dispatchCIRepair(s, pr, failing, w)
		if err != nil {
			recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
			return 0, false, err
		}
		if outcome == repairWaiting {
			// #1469: the host is full. Nothing is consumed -- no retry budget, no
			// LastRepairedSHA -- and the tick stays at its base interval so the
			// repair is retried on the next poll.
			t.capWaiting = true
			t.actionable = true
			break
		}
		if outcome == repairBlocked {
			// #2046: another run holds the PR; nothing is consumed.
			t.writerBlocked, t.actionable = true, true
			break
		}
		// Consume the CI retry budget only for work dispatched.
		t.ciLaunched = true
		t.repairStarted = true
		s.FixAttempts++
		s.RepairPending = true
		s.LastHeadSHA = pr.HeadRefOID
		// LastRepairedSHA is history now (#1457): liveness gates the next
		// launch. CIRepairTracked marks it as written under that rule, so it
		// is never mistaken for the legacy same-head hold above.
		s.LastRepairedSHA = pr.HeadRefOID
		s.CIRepairTracked = true
		t.actionable = true
	case !t.conflictHeld && s.CIStatus == ciStatusGreen:
		// #1456: only a fresh green result read from GitHub in this tick proves
		// a repair succeeded or the pause is over -- never a CIStatus saved from
		// an earlier tick, and never pending/unknown/zero checks, a read error
		// or a head change alone. The reset is independent of the head, so a
		// failed check rerun that goes green at the same commit ends the
		// episode too. A tick in a conflict hold never resets: conflict repair
		// keeps priority until the first non-held green tick. A notification
		// still pending when the PR turns green is dropped here. #1457: a green
		// read while a branch writer is live is not yet success (it may still
		// push), so the reset waits for the first green tick after it ends.
		if s.FixAttempts > 0 || s.RepairPending || s.CIRepairPaused || s.CICapNotified {
			w, err := t.live()
			if err != nil {
				return 0, false, err
			}
			if w.any() {
				fmt.Printf("PR #%s CI is green at head commit %s, but %s; keeping the CI retry episode until it ends\n", s.PR, pr.HeadRefOID, w.describe(s.PR))
				break
			}
		}
		s.FixAttempts = 0
		s.RepairPending = false
		s.LastHeadSHA = pr.HeadRefOID
		s.CIRepairPaused = false
		s.CICapNotified = false
		s.Status = "running"
	}
	// #1456: the status is needs-input for as long as the CI budget is used up
	// and unresolved, whatever the merge-repair block above set; once the green
	// reset clears the pause it keeps what the merge branch or the reset set
	// (running).
	if s.CIRepairPaused {
		s.Status = "needs-input"
	}
	// #1475: the head-pinned, non-force update of a clean BEHIND PR. It runs after
	// the conflict and CI repair decisions above, because conflict repair owns the
	// branch first and a writer launched this tick (or refused for capacity) defers
	// it; a live pane or ledger writer defers it inside. updateIssued keeps the
	// babysit-review launch below off the tick that moved the branch.
	launchedWriter := ""
	if t.ciLaunched {
		launchedWriter = "ci-repair"
	}
	var updateInFlight bool
	updateInFlight, t.updateIssued, err = branchUpdateStep(s, pr, branchUpdateTick{
		conflictHeld: t.conflictHeld, launched: launchedWriter, waiting: t.capWaiting, blocked: t.writerBlocked, live: t.live, checkpoint: t.checkpoint,
	})
	if err != nil {
		return 0, false, err
	}
	if updateInFlight {
		t.actionable = true
	}
	return 0, false, nil
}

// feedbackAndDiscussionPass is the third step: the comment, review and discussion
// reads, the receipt consumption, the feedback reconcile and the detection of new
// feedback keys. It reads into t.comments, t.reviews and t.discussion, and leaves
// t.verdict, t.discussionVerdict, t.receiptRejections and t.permission for the
// review launch and the hand-off. A failed read ends the tick with its error
// before anything is touched.
func feedbackAndDiscussionPass(t *tickRun) error {
	s := t.s
	pr := t.pr
	var err error
	// Fully paginated (#854): fetchPaged follows every page up to
	// maxFeedbackPages, so a PR with more comments than one page no longer
	// silently misses them; commentsComplete records whether the traversal
	// actually proved completeness (a short/empty terminating page) or hit
	// the page cap while still full-sized.
	t.comments, t.commentsComplete, err = fetchPaged[comment]("repos/" + s.Repo + "/pulls/" + s.PR + "/comments")
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamCommentsUnreadable, err)
		return err
	}
	// Fully paginated (#854): reviewsComplete feeds feedbackState.ReviewsComplete
	// (feedback.go), replacing #850's reviewsPageSize length tripwire with the
	// actual completeness signal from the traversal.
	t.reviews, t.reviewsComplete, err = fetchPaged[review]("repos/" + s.Repo + "/pulls/" + s.PR + "/reviews")
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamReviewsUnreadable, err)
		return err
	}
	// #1472: ordinary PR discussion (`issues/<pr>/comments`). An unreadable read
	// returns before anything is touched (every key byte-identical, never an empty
	// set). A read that is not proven complete makes no discussion mutation, no
	// receipt consumption and no babysit-review launch, while the comment:/review:
	// pass below runs unchanged (Q&A 13). A complete read first consumes the
	// receipt of the outstanding launch (the only way a key becomes addressed from
	// here), then reconciles and detects discussion keys; reconcileFeedback's own
	// pass leaves discussion keys alone.
	t.discussion, t.discussionComplete, err = fetchDiscussion(s.Repo, s.PR)
	if err != nil {
		recordUpstreamReadFailure(s, reasonUpstreamDiscussionUnreadable, err)
		return err
	}
	// One lookup per login per tick, shared by receipt verification and the
	// launch's author-trust marking.
	t.permission = permissionResolver(s.Repo)
	if t.discussionComplete {
		t.receiptRejections = consumeReviewReceipt(s, t.discussion, t.permission)
		var changed bool
		t.discussionVerdict, changed = reconcileDiscussion(s, t.discussion)
		if changed {
			t.actionable = true
		}
	}
	// #897: snapshot the entry-time watermark before reconcileFeedback runs
	// below -- reconcileFeedback can advance s.LastCommentAt, so
	// detectNewFeedbackKeys compares this tick's new comments against this
	// snapshot rather than the (possibly already-advanced) live value. See
	// detectNewFeedbackKeys' own doc comment for why (AC 8's same-second
	// non-narrowing case).
	since := s.LastCommentAt
	// #850/#885/#897: re-fetch authoritative review-feedback state before
	// this tick's own new-feedback detection runs (reordered from "after,"
	// #897 AC 6/7/8) -- a brand-new comment on a thread GitHub already
	// reports resolved must not be classified away by this same tick's own
	// reconcile pass before the PendingKeys \ LaunchedKeys launch trigger
	// below ever sees it. Runs unconditionally, regardless of whether
	// automerge itself is enabled, since the launch-dedup/AddressedKeys
	// bookkeeping it performs matters independent of automerge.
	// reconcileFeedback also reclassifies every previously-addressed key
	// against fresh GitHub state (#885), so a reopened thread or review is
	// caught here even though its key already lives in AddressedKeys;
	// verdict.Reopened names any such key.
	actors := newLiveActorContext(s, t.permission)
	t.verdict = reconcileFeedback(s, t.reviews, t.reviewsComplete, actors)
	if len(t.verdict.Reopened) > 0 {
		t.actionable = true
	}
	keys, newest := detectNewFeedbackKeys(s, t.comments, t.reviews, since)
	if len(keys) > 0 {
		s.PendingKeys = append(s.PendingKeys, keys...)
		s.PendingCommentAt = newest
		s.PendingHeadSHA = pr.HeadRefOID
		t.actionable = true
	}
	// #897 (guards a #920 chain-suite regression): a newly-detected
	// CHANGES_REQUESTED review already superseded by a later effective
	// review from the same reviewer resolves immediately, in this same
	// tick -- unlike a comment on an already-resolved thread, a review's
	// resolution is fully determined by this tick's own already-fetched
	// reviews list (latestEffectiveReview), with no separate async fetch
	// whose result could go stale between detection and classification, so
	// there is no reason to defer it to the next tick the way the
	// comment-on-resolved-thread fix above must. Scoped to only the review
	// keys detectNewFeedbackKeys just returned -- never touches any
	// already-tracked pending/addressed key -- so it can never reintroduce
	// the comment-swallow bug the reorder above exists to fix. Gated on
	// reviewsComplete (#854): an unproven-complete reviews read must never
	// be trusted to declare a review already superseded.
	// #862: the same actor rule as every other resolution path -- the keys go
	// through classifyKey with this tick's actorContext, so a supersession by the
	// automation login (or any actor that fails the rule) leaves the key pending in
	// ActorHeldKeys, and a failed lookup leaves it pending under its own hold.
	if t.reviewsComplete {
		state := feedbackState{Reviews: t.reviews, ReviewsComplete: true, Attestations: s.ActorAttestations, Actors: actors, PR: s.PR}
		judged := map[string]keyVerdict{}
		for _, key := range keys {
			if strings.HasPrefix(key, "review:") {
				judged[key] = classifyKey(key, state)
			}
		}
		// A failed identity or timeline read holds the whole pass: no key moves.
		if actors.err != nil {
			hold, detail := feedbackErrHold(actors.err)
			t.verdict = combineHolds(t.verdict, feedbackVerdict{Hold: hold, Detail: detail})
			judged = nil
		}
		resolvedAny := false
		for _, key := range keys {
			v, ok := judged[key]
			if !ok {
				continue
			}
			switch v.Status {
			case keyResolved:
				s.PendingKeys = removeKeys(s.PendingKeys, []string{key})
				s.AddressedKeys = append(s.AddressedKeys, key)
				resolvedAny = true
			case keyActorDenied, keyActorLookupFailed:
				if v.Status == keyActorDenied {
					if s.ActorHeldKeys == nil {
						s.ActorHeldKeys = map[string]string{}
					}
					s.ActorHeldKeys[key] = v.Actor
				}
				hold, detail := holdFor(key, v, s.PR)
				t.verdict = combineHolds(t.verdict, feedbackVerdict{Hold: hold, Detail: detail})
			}
		}
		if resolvedAny && len(s.PendingKeys) == 0 && s.PendingCommentAt != "" {
			s.LastCommentAt = s.PendingCommentAt
			s.PendingCommentAt, s.PendingHeadSHA = "", ""
		}
	}
	return nil
}

// reviewLaunchStep is the fourth step: the single per-tick babysit-review launch,
// the head-move check, the holds a launched key can raise and the clearing of a
// settled launch record. It reads the feedback the third step left in t, and
// writes t.verdict, t.discussionVerdict, t.fleetEnabled, t.workerNotes and the
// writer flags the hand-off reads. A failed pane read or launch ends the tick with
// its error.
func reviewLaunchStep(t *tickRun) error {
	s := t.s
	pr := t.pr
	// #885/#897/#1472: the single per-tick review launch trigger
	// (babysit-review), driven by PendingKeys \ LaunchedKeys \ HeldUntrustedKeys
	// (#1539) \ ActorHeldKeys (#862) \ ActorAttestations (#862) -- covers both this tick's brand-new keys
	// (detected above, after reconcileFeedback) and any key reconcileFeedback
	// just reopened above, exactly once per resolution episode (Decision 3).
	// Runs last, after both reconcileFeedback and detectNewFeedbackKeys, so
	// it always sees this tick's complete PendingKeys. A launch failure
	// still leaves the keys recorded as pending (merge safety must not
	// depend on launch success) but out of LaunchedKeys, so the very next
	// tick retries -- matching today's effectively-unbounded retry behavior,
	// no fixCap-style cap. #1457: review is the lowest-priority branch writer:
	// it waits while a conflict is held, when ci-repair launched this tick, and
	// while this PR's CI or merge worker is live. Deferred keys stay pending and
	// out of LaunchedKeys, so the first tick with no writer launches them.
	// #1472 (Q&A 8): the pane inventory is also read when a review launch is
	// outstanding, a launched discussion key still has no receipt, or the fleet
	// automerge switch is on, so a live review window holds automerge and the
	// ended-without-receipt hold knows the window has ended. A quiet tick with
	// automerge off and nothing outstanding still skips the probe.
	unreceipted := unreceiptedDiscussionKeys(s)
	t.fleetEnabled = loadFleetEnabled()
	if s.ReviewLaunch != nil || len(unreceipted) > 0 || t.fleetEnabled {
		if _, err := t.live(); err != nil {
			return err
		}
	}
	reviewWindowLive := t.observed != nil && t.observed.reviewing()
	launchedNow := false
	// #1539: the head-move check runs once per launch, on the first tick that sees
	// its window ended with a known live head, before this tick's own launch and
	// before the holds are combined, so it also catches a push made after the
	// receipt was posted. An unknown live head defers it (automerge is already held
	// by the headsha stage): while the check is owed (reviewHeadCheckOwed) the
	// launch record is never cleared and no new babysit-review launch supersedes
	// it, so the next tick with a known head still runs it. Once raised, the hold
	// is re-asserted every tick until an attended host `resolve <pr> head:<sha>`
	// clears it.
	if s.ReviewLaunch != nil && !s.ReviewLaunch.HeadChecked && !reviewWindowLive && pr.HeadRefOID != "" {
		checkReviewLaunchHead(s, pr.HeadRefOID)
	}
	var headMoveVerdict feedbackVerdict
	if s.HeadMoveHold != nil {
		headMoveVerdict = feedbackVerdict{Hold: reasonHeadMovedUntrustedReview, Detail: "the PR head is now " + s.HeadMoveHold.HeadSHA}
	}
	// A launched key whose worker has ended with no receipt for its revision
	// holds, lowest precedence, with no relaunch (it is still in LaunchedKeys)
	// until `cenci babysit resolve` or an edit. Evaluated before this tick's own
	// launch so a key launched just now is never "ended".
	if t.discussionComplete && !reviewWindowLive && len(unreceipted) > 0 {
		t.discussionVerdict = combineHolds(t.discussionVerdict, feedbackVerdict{
			Hold:   reasonReviewWorkerEndedWithoutReceipt,
			Detail: unreceipted[0] + ": the review worker ended without a valid receipt; once handled, run " + resolveHint(s.PR, unreceipted),
		})
	}
	// The head-move hold is combined first, so it wins a tie at the top rank.
	t.verdict = combineHolds(headMoveVerdict, combineHolds(t.verdict, t.discussionVerdict))
	// #1539: a held untrusted key stays held only while it is pending; one that
	// resolved on GitHub (comment:/review:) or was resolved leaves the set.
	s.HeldUntrustedKeys = slices.DeleteFunc(s.HeldUntrustedKeys, func(k string) bool { return !slices.Contains(s.PendingKeys, k) })
	// #862: likewise a key held for its resolution actor stays held only while it is
	// pending.
	maps.DeleteFunc(s.ActorHeldKeys, func(k, _ string) bool { return !slices.Contains(s.PendingKeys, k) })
	if len(s.ActorHeldKeys) == 0 {
		s.ActorHeldKeys = nil
	}
	// The launch trigger described above is skipped on an unproven-complete
	// discussion read (a partial read cannot say which keys are pending). Held
	// untrusted keys are left out of it (#1539): only an edit, a reopen or a human
	// releases them. So are the keys held for their resolution actor (#862): GitHub
	// already reports them resolved, so a worker has nothing to address, and an
	// addressed key that returned to pending must not relaunch one. Nor do the keys
	// a human attested (`cenci babysit resolve`): a tick whose feedback pass returned
	// early on a fetch failure has not yet moved one to addressed, and a relaunch
	// there would run a worker on a thread a human vouched for. An attestation is
	// dropped once GitHub reports the thread unresolved, so a reopen still relaunches.
	// An attested key that stays keyUnknown (the thread was deleted or purged) stays
	// excluded until the thread reappears or the attestation is dropped: it already
	// holds under reasonReviewStateUnknown and a worker has nothing to act on.
	heldKeys := slices.Concat(s.HeldUntrustedKeys, slices.Collect(maps.Keys(s.ActorHeldKeys)), slices.Collect(maps.Keys(s.ActorAttestations)))
	if toLaunch := removeKeys(removeKeys(s.PendingKeys, s.LaunchedKeys), heldKeys); t.discussionComplete && !t.conflictHeld && !t.ciLaunched && !t.capWaiting && !t.writerBlocked && !t.updateIssued && len(toLaunch) > 0 {
		w, err := t.live()
		if err != nil {
			return err
		}
		if w.any() {
			fmt.Printf("PR #%s has new review feedback, but %s; babysit-review waits for it\n", s.PR, w.describe(s.PR))
		} else if reviewHeadCheckOwed(s) {
			// The window has ended, so the check was deferred by an unknown live head:
			// a new launch would overwrite the record it needs. The keys stay pending
			// and unlaunched, no nonce is minted, and a tick with a known head launches.
			fmt.Printf("PR #%s has new review feedback, but the previous babysit-review launch's head check waits for a known PR head; babysit-review waits for it\n", s.PR)
		} else {
			plan := reviewLaunchKeys(s, toLaunch, t.discussion, t.comments, t.reviews, t.permission)
			for _, k := range plan.skipped {
				t.workerNotes = append(t.workerNotes, "author permission lookup failed for "+k+"; will retry")
			}
			if len(plan.held) > 0 {
				for _, k := range plan.held {
					if !slices.Contains(s.HeldUntrustedKeys, k) {
						s.HeldUntrustedKeys = append(s.HeldUntrustedKeys, k)
					}
				}
				fmt.Printf("PR #%s: holding untrusted review feedback for a write-access human, no worker launched for it: %s (capped: %s)\n", s.PR, strings.Join(plan.held, ", "), strings.Join(plan.capped, ", "))
			}
			if len(plan.keys) > 0 && !holdWorkerLaunch(s, "babysit-review") {
				outcome, err := launchBabysitReview(s, pr, plan.keys, plan.trusted, w)
				if err != nil {
					recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
					return err
				}
				// A refused review (#1469) leaves the keys pending and unlaunched,
				// the tick actionable, and launches the review on a later tick.
				t.capWaiting = t.capWaiting || outcome == repairWaiting
				launchedNow = outcome == repairLaunched
				t.repairStarted = t.repairStarted || launchedNow
				t.actionable = true
			}
		}
	}
	// The outstanding launch is cleared once its nonce is consumed (or every
	// discussion key it carried is resolved) and its window has ended. The pane
	// inventory was read before this tick's own launch, so a launch made now is
	// never cleared in the same tick: a comment:/review:-only launch is settled
	// the moment it exists and would otherwise lose its nonce before the worker's
	// zero-key receipt could consume it. #1539: a launch whose head check is still
	// owed is kept, settled or not, so the deferred check is not lost.
	if s.ReviewLaunch != nil && !launchedNow && !reviewWindowLive && !reviewHeadCheckOwed(s) && reviewLaunchSettled(s) {
		s.ReviewLaunch = nil
	}
	return nil
}

// handOffToAutomerge is the last step: it settles the tick's status, hold notes
// and capacity wait, hands the decision to runAutomerge and returns the wait until
// the next tick. It cannot fail: every error the tick can return came from an
// earlier step.
func handOffToAutomerge(t *tickRun) time.Duration {
	s := t.s
	pr := t.pr
	// blocked/failed receipts and the recovery for every hold the supervisor
	// cannot clear itself lead AutomergeDetail; status is recomputed every tick,
	// after the green reset above.
	// #1539: the head-move hold and the held untrusted keys also need a human, and
	// their recovery notes go first, ahead of every other note, because the notes
	// are capped at workerNoteMaxLen. #862: so do the keys held for their
	// resolution actor.
	var leadingNotes []string
	if s.HeadMoveHold != nil {
		leadingNotes = append(leadingNotes, headMoveNote(s.PR, s.HeadMoveHold))
	}
	if len(s.HeldUntrustedKeys) > 0 {
		leadingNotes = append(leadingNotes, heldUntrustedNote(s.PR, s.HeldUntrustedKeys))
	}
	if len(s.ActorHeldKeys) > 0 {
		leadingNotes = append(leadingNotes, actorHeldNote(s.PR, s.ActorHeldKeys))
	}
	// #1475: an unsupported or exhausted branch update also needs a human; it
	// stays needs-input, in this recompute and across a restart, until
	// `cenci babysit reset <pr>` clears the record.
	if note := branchUpdateHoldNote(s); note != "" {
		leadingNotes = append(leadingNotes, note)
	}
	needsHuman := needsHumanDiscussionKeys(s)
	if len(needsHuman) > 0 {
		t.workerNotes = append(t.workerNotes, needsHumanNote(s.PR, needsHuman))
	}
	// #1711: a recorded launch-target hold keeps it needs-input too, and keeps the
	// tick actionable, so a held supervisor polls at its armed interval with no
	// backoff and notices its target returning within one interval.
	// #2046: a used-up merge-repair budget whose notice is unsent is needs-input
	// too.
	if len(needsHuman) > 0 || len(leadingNotes) > 0 || s.HoldReason != "" || t.mergeCapped {
		s.Status = "needs-input"
	} else if s.Status == "needs-input" && !s.CIRepairPaused && s.ConflictNotifiedSHA == "" {
		s.Status = "running"
	}
	if s.HoldReason != "" {
		t.actionable = true
	}
	// #1713: a needs-input tick records its cause and the command that clears it.
	recordNeedsInput(s)
	t.workerNotes = append(t.workerNotes, t.receiptRejections...)
	// A live writer keeps the tick actionable, holds automerge, and its
	// unknown-ownership notes lead the recorded AutomergeDetail, after the
	// human-recovery notes above.
	workerLive := t.observed != nil && t.observed.any()
	if workerLive && !usableTmuxTarget(s) {
		t.workerNotes = append(t.workerNotes, "a repair entry of this PR is in the capacity ledger, or the ledger cannot be read")
	}
	t.actionable = t.actionable || workerLive
	// #1469: the capacity wait lasts exactly as long as a repair is still refused;
	// a tick that needs none (it launched, or nothing is wanted) ends it. The live
	// repair worker is persisted for `cenci babysit status`; a quiet tick takes it
	// from the ledger's release above, with no pane read.
	if !t.capWaiting {
		dropCapacityWait(s)
	}
	s.RepairWorkerLive = repairWorkerLive(s.RepairWorkerLive, t.repairStarted, t.observed, t.ledgerHeld, t.ledgerKnown)
	if t.observed != nil {
		t.workerNotes = append(slices.Clone(t.observed.notes), t.workerNotes...)
	}
	t.workerNotes = append(leadingNotes, t.workerNotes...)
	if runAutomerge(s, pr, t.checks, t.verdict, t.commentsComplete, t.reviewsComplete, t.discussionComplete, workerLive, t.fleetEnabled, strings.Join(t.workerNotes, "; ")) {
		t.actionable = true
	}
	// #1539: on a complete discussion read (never a partial one, which cannot say
	// which receipts are still on the PR), the consumed nonces shrink to the ones a
	// current receipt comment still carries plus the outstanding launch's, after
	// this tick's own launch.
	if t.discussionComplete {
		outstanding := ""
		if s.ReviewLaunch != nil {
			outstanding = s.ReviewLaunch.Nonce
		}
		before := len(s.ConsumedReviewNonces)
		s.ConsumedReviewNonces = pruneConsumedReviewNonces(s.ConsumedReviewNonces, t.discussion, outstanding)
		if pruned := before - len(s.ConsumedReviewNonces); pruned > 0 {
			fmt.Printf("PR #%s: pruned %d consumed review nonce(s) no current receipt comment carries\n", s.PR, pruned)
		}
	}
	switch {
	case s.HoldReason == reasonCoreOutage:
		// #2046: only the operator can start Core, so an outage backs off like a
		// quiet tick even when the PR is otherwise actionable.
		s.CurrentDelaySeconds *= 2
		capDelay(s, t.settings.ceiling)
		fmt.Printf("PR #%s: %s — next check in ~%dm (backing off); run cenci babysit wake %s to check now.\n", s.PR, s.HoldReason, s.CurrentDelaySeconds/60, s.PR)
	case t.actionable:
		s.CurrentDelaySeconds = s.IntervalSeconds
	default:
		s.CurrentDelaySeconds *= 2
		capDelay(s, t.settings.ceiling)
		// #1712 P15: the quiet line says what ends the wait early.
		if t.settings.probe > 0 {
			fmt.Printf("PR #%s quiet — no new actionable work. Next check in ~%dm (backing off); a PR change ends the wait early (probe every %s), or run cenci babysit wake %s.\n", s.PR, s.CurrentDelaySeconds/60, durationText(t.settings.probe), s.PR)
		} else {
			fmt.Printf("PR #%s quiet — no new actionable work. Next check in ~%dm (backing off; probe off) — run cenci babysit wake %s to check now.\n", s.PR, s.CurrentDelaySeconds/60, s.PR)
		}
	}
	return time.Duration(s.CurrentDelaySeconds) * time.Second
}

// repairConflict handles a conflicting tick with a known head (#1457: one
// writer per tick). A live CI or merge worker for this PR, ours or of unknown
// ownership, means no launch: the episode is recorded (a manual worker keeps
// ownership across a later UNKNOWN tick) and an ended worker is retried on the
// first tick after it ends. Otherwise the cap branch opens attention (once per
// head on tmux, once per hold episode on Core, #2125, where any recorded
// ConflictNotifiedSHA counts), or merge-repair launches -- if Claude's
// merge-repair workflow is available (#1738) and the admission ledger grants it a
// slot (#1469). Without Claude it is repairHeld, checked before admission so no
// permit exists. A refusal is repairWaiting: it is recorded as a capacity wait and
// leaves the attempt count and the conflict episode untouched.
func repairConflict(s *State, pr prView, live func() (workerLiveness, error), checkpoint func() error) (repairOutcome, error) {
	// Probe even before our first recorded dispatch: a manually-started
	// repair owns the same branch and must not receive a second writer.
	w, err := live()
	if err != nil {
		return repairNone, err
	}
	switch {
	case w.any():
		if s.ConflictRepairSHA == "" {
			s.ConflictRepairSHA = pr.HeadRefOID
		}
		s.Status = "running"
		held := "repair already dispatched or " + w.describe(s.PR) + ", no new window opened"
		fmt.Printf("PR #%s has merge conflicts at head commit %s; %s\n", s.PR, pr.HeadRefOID, held)
		recordWait(s, held, mergeRepairDetail(s), "")
	case s.ConflictFixAttempts >= fixCap:
		// #2046: the cap and needs-input are recorded before the hold is asked, so a
		// notice that is held back still shows them.
		recordWait(s, reasonMergeRepairRetryCap, mergeRepairDetail(s), resetCommand(s.PR))
		s.Status = "needs-input"
		notified := s.ConflictNotifiedSHA == pr.HeadRefOID || coreArmed(s) && s.ConflictNotifiedSHA != ""
		if !notified && !holdWorkerLaunch(s, "babysit-attention") {
			mark := func(sent bool) {
				s.ConflictNotifiedSHA = ""
				if sent {
					s.ConflictNotifiedSHA = pr.HeadRefOID
				}
			}
			if err := openAttention(s, s.PR+" "+reasonMergeRepairRetryCap, checkpoint, mark); err != nil {
				recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
				return repairNone, err
			}
		}
		return repairCapped, nil
	case holdWorkerLaunch(s, "merge-repair"):
		// Held (#1682): repairNone, so the rest of the tick still runs.
	default:
		// #1738: merge-repair always runs Claude, so check Claude's workflow before
		// anything is admitted. Held here, no permit exists, no attempt is counted
		// and the conflict episode is untouched; the next tick rechecks.
		if InstalledMergeRepairRefusal() != "" {
			recordHold(s, reasonMergeRepairClaudeMissing, "merge-repair needs the built-in claude merge-repair workflow, which is not available; enable Claude or update cenci. Rechecked every tick, so the hold lifts once it is available.", "")
			s.Status = "needs-input"
			fmt.Printf("PR #%s has merge conflicts at head commit %s; %s, no merge-repair launched\n", s.PR, pr.HeadRefOID, reasonMergeRepairClaudeMissing)
			return repairHeld, nil
		}
		permit, reason := admitRepair(s, pr, capacity.KindMergeRepair, w)
		if permit == nil {
			recordCapacityWait(s, capacity.KindMergeRepair, reason)
			return repairWaiting, nil
		}
		if err := launch(s, "merge-repair", s.PR, permit); err != nil {
			if errors.Is(err, errCoreRunElsewhere) {
				noteRunElsewhere(s, "merge-repair", mergeRepairDetail(s))
				return repairBlocked, nil
			}
			recordUpstreamReadFailure(s, reasonWorkflowLaunchFailed, err)
			recordFailureWait(s, reasonWorkflowLaunchFailed, err, mergeRepairDetail(s))
			return repairNone, err
		}
		s.ConflictRepairSHA = pr.HeadRefOID
		s.ConflictFixAttempts++
		s.Status = "running"
		fmt.Printf("PR #%s has merge conflicts at head commit %s; opened merge-repair with Claude Opus\n", s.PR, pr.HeadRefOID)
		return repairLaunched, nil
	}
	return repairNone, nil
}

// openAttention launches the one babysit-attention session of a hold and records
// the notice through mark. On Core (#2125) the marker is persisted through
// checkpoint before the launch, so a restart opens no second session, and it is
// removed, and persisted again, only when nothing was opened. On tmux it is set
// after a success.
func openAttention(s *State, arg string, checkpoint func() error, mark func(sent bool)) error {
	markFirst := coreArmed(s)
	if markFirst {
		mark(true)
		if checkpoint != nil {
			if err := checkpoint(); err != nil {
				mark(false)
				err = fmt.Errorf("babysit-attention: the notice could not be persisted, so no session was started: %w", err)
				fmt.Printf("PR #%s: warning: %v\n", s.PR, err)
				return err
			}
		}
	}
	if err := launch(s, "babysit-attention", arg, nil); err != nil {
		if markFirst {
			mark(false)
			fmt.Printf("PR #%s: warning: %v\n", s.PR, err)
			if checkpoint != nil {
				if cpErr := checkpoint(); cpErr != nil {
					return fmt.Errorf("%w; the cleared notice marker could not be saved: %w", err, cpErr)
				}
			}
		}
		return err
	}
	mark(true)
	return nil
}

// dispatchCIRepair starts one finite ci-repair worker for the failing checks
// (#1455). The argument leads with the PR number, so `cenci run` names the
// window `<PR>-ci-repair`; the prose after it is unchanged. tick has already
// read the pane inventory and found no live writer (#1457), and w is that
// reading. The admission ledger must grant a slot first (#1469): a refusal is
// repairWaiting, recorded as a capacity wait, with nothing launched and nothing
// consumed. A `cenci run` that spawned the window but failed its post-spawn setup
// (exit 3) is a dispatched attempt: the worker is starting. Any other error is a
// launch that consumed nothing.
func dispatchCIRepair(s *State, pr prView, failing []string, w workerLiveness) (repairOutcome, error) {
	permit, reason := admitRepair(s, pr, capacity.KindCIRepair, w)
	if permit == nil {
		recordCapacityWait(s, capacity.KindCIRepair, reason)
		return repairWaiting, nil
	}
	prompt := fmt.Sprintf("%s PR #%s (%s) has failing CI checks: %s. Diagnose, fix, test, commit, and push without force-pushing.", s.PR, s.PR, pr.HeadRefName, strings.Join(failing, ", "))
	if err := launch(s, "ci-repair", prompt, permit); err != nil {
		if errors.Is(err, errCoreRunElsewhere) {
			noteRunElsewhere(s, "ci-repair", "")
			return repairBlocked, nil
		}
		if !errors.Is(err, errWindowSpawned) {
			return repairNone, err
		}
		fmt.Printf("warning: PR #%s: %v; the ci-repair window was spawned, counting the attempt as dispatched\n", s.PR, err)
	}
	return repairLaunched, nil
}

// consumeReviewReceipt verifies the outstanding launch's receipt against the
// complete discussion read and applies it onto s (#1472). The receipt is the only
// evidence that moves a discussion key to addressed: the nonce must be the
// recorded one, the author must have write permission (looked up only for a
// comment carrying the outstanding nonce), created_at must be after the launch,
// and each listed revision must equal the key's current body hash. An accepted
// receipt consumes the nonce; `addressed` and `no-action` keys move to
// AddressedKeys with their evidence, `blocked` and `failed` keys stay pending and
// launched (recorded, no relaunch for the same revision). It returns the
// rejection notes for automergeDetail.
func consumeReviewReceipt(s *State, comments []discussionComment, permission func(login string) writePermission) []string {
	res := verifyReceipt(s.ReviewLaunch, s.ConsumedReviewNonces, comments, discussionRevisionMap(comments), permission)
	var notes []string
	for _, r := range res.Rejections {
		notes = append(notes, r.String())
	}
	if !res.Accepted {
		return notes
	}
	notes = append(notes, res.Refused...)
	if s.ConsumedReviewNonces == nil {
		s.ConsumedReviewNonces = map[string]int64{}
	}
	s.ConsumedReviewNonces[res.Nonce] = res.ReceiptCommentID
	if s.DiscussionReceipts == nil {
		s.DiscussionReceipts = map[string]discussionReceipt{}
	}
	for _, key := range sortedKeys(res.Addressed) {
		rec := res.Addressed[key]
		markDiscussionAddressed(s, key, rec)
		if s.DiscussionRevisions == nil {
			s.DiscussionRevisions = map[string]string{}
		}
		s.DiscussionRevisions[key] = rec.Revision
	}
	for _, key := range sortedKeys(res.Unresolved) {
		s.DiscussionReceipts[key] = res.Unresolved[key]
	}
	return notes
}

// sortedKeys returns m's keys in comment-id order, so applying a receipt is
// deterministic.
func sortedKeys(m map[string]discussionReceipt) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareDiscussionKeys)
	return keys
}

// reviewLaunchPlan is reviewLaunchKeys' decision for one tick (#1539). keys are
// carried by the launch (none when no candidate is trusted) and trusted is the
// subset recorded as the launch's allow-list. skipped are keys whose author lookup
// failed (left pending, not held, retried next tick); held are the keys to hold
// for a write-access human, of which capped are the untrusted discussion keys
// past their launch cap.
type reviewLaunchPlan struct {
	keys, trusted, skipped, held, capped []string
}

// reviewLaunchKeys picks the feedback keys one babysit-review launch carries from
// the pending, unlaunched and unheld toLaunch: every comment:/review: key, plus at
// most maxReviewLaunchKeys discussion keys whose comment is still on the PR at the
// recorded revision (a deleted or just-edited comment is not launched; the rest
// stay pending and unlaunched for a later tick).
//
// Every candidate's author is looked up through permission (#1539): a discussion
// key's comment author, a comment: key's inline-comment `user.login` and a
// review: key's review `user.login`, read from this tick's already-fetched lists.
// An author missing from them is the empty login, which fetchWritePermission
// denies without a gh call. Granted (`admin`/`write`) keys are trusted: the launch
// records exactly these as its allow-list. A failed lookup (`unknown`: a gh error,
// timeout or decode failure) is not a denial: that key is skipped -- left pending
// and unlaunched, not carried, not held -- so the next tick looks again, exactly
// as the receipt-author lookup retries. A denied key is untrusted: a discussion
// key already carried in fixCap launches is capped and held; any other denied key
// rides along only with a trusted key (an untrusted discussion key marked
// `:untrusted` in the argument). With no trusted key, nothing launches: every
// denied key is held, unless some lookup was unknown, in which case only the
// capped keys are held this tick (the retried key may yet be trusted company).
func reviewLaunchKeys(s *State, toLaunch []string, discussion []discussionComment, comments []comment, reviews []review, permission func(login string) writePermission) reviewLaunchPlan {
	current := discussionRevisionMap(discussion)
	authors := map[string]string{}
	for _, c := range humanDiscussion(discussion) {
		authors[discussionKey(c.ID)] = c.Login
	}
	for _, c := range comments {
		authors["comment:"+strconv.FormatInt(c.ID, 10)] = c.User.Login
	}
	for _, r := range reviews {
		authors["review:"+strconv.FormatInt(r.ID, 10)] = r.User.Login
	}
	var plan reviewLaunchPlan
	var untrusted []string
	carried := map[string]bool{}
	discussionKeys := 0
	for _, k := range toLaunch {
		isDiscussion := isDiscussionKey(k)
		if isDiscussion {
			if discussionKeys >= maxReviewLaunchKeys {
				continue
			}
			if rev := s.DiscussionRevisions[k]; rev == "" || current[k] != rev {
				continue
			}
		}
		switch permission(authors[k]) {
		case writePermissionGranted:
			plan.trusted = append(plan.trusted, k)
		case writePermissionDenied:
			if isDiscussion && s.UntrustedLaunchCounts[k] >= fixCap {
				plan.capped = append(plan.capped, k)
				continue
			}
			untrusted = append(untrusted, k)
		default:
			plan.skipped = append(plan.skipped, k)
			continue
		}
		carried[k] = true
		if isDiscussion {
			discussionKeys++
		}
	}
	plan.held = slices.Clone(plan.capped)
	switch {
	case len(plan.trusted) > 0:
		for _, k := range toLaunch {
			if carried[k] {
				plan.keys = append(plan.keys, k)
			}
		}
	case len(plan.skipped) == 0:
		plan.held = append(plan.held, untrusted...)
	}
	return plan
}

// untrustedSuffix marks a discussion key in the babysit-review launch argument
// whose comment author lacks write permission.
const untrustedSuffix = ":untrusted"

// reviewLaunchArg renders the babysit-review argument: `<pr> --receipt-nonce
// <nonce>` followed by each carried discussion key with its revision,
// `discussion:<id>=<sha256>`, so the worker echoes revisions it was given rather
// than hashing bodies itself. comment:/review: keys ride in the launch record
// only (the worker resolves them from GitHub), exactly as the old launch passed
// just the PR. A discussion key not in trusted carries the `:untrusted` suffix
// (`discussion:<id>=<sha256>:untrusted`); trusted keys are unchanged.
func reviewLaunchArg(s *State, nonce string, keys, trusted []string) string {
	parts := []string{s.PR, "--receipt-nonce", nonce}
	for _, k := range keys {
		if isDiscussionKey(k) {
			token := k + "=" + s.DiscussionRevisions[k]
			if !slices.Contains(trusted, k) {
				token += untrustedSuffix
			}
			parts = append(parts, token)
		}
	}
	return strings.Join(parts, " ")
}

// launchBabysitReview dispatches one finite babysit-review worker for keys, with
// a fresh nonce bound to this launch (#1472). `cenci run` exit status 3 (window
// spawned, post-spawn setup failed) counts as dispatched, like ci-repair: the
// worker is starting. Any other failure consumes nothing: no nonce is recorded
// and the keys stay unlaunched. A still-outstanding earlier nonce is superseded
// (recorded in ConsumedReviewNonces with comment id 0), so a late receipt for it
// is a rejection. #1539: the launch records pr's head, the PR head it starts
// from, for the head-move check, and every dispatched launch (exit 3 included)
// counts once toward each untrusted discussion key's launch cap. #1469: the
// admission ledger must grant a slot first (w is the tick's worker liveness); a
// refusal is repairWaiting, recorded as a capacity wait, and mints and records
// nothing: no nonce is consumed and the keys stay pending and unlaunched.
func launchBabysitReview(s *State, pr prView, keys, trusted []string, w workerLiveness) (repairOutcome, error) {
	permit, reason := admitRepair(s, pr, capacity.KindBabysitReview, w)
	if permit == nil {
		recordCapacityWait(s, capacity.KindBabysitReview, reason)
		return repairWaiting, nil
	}
	nonce, err := newReviewNonce()
	if err != nil {
		settlePermit(s, "babysit-review", permit, launchNotRun)
		return repairNone, err
	}
	launchedAt := launchClock()
	if err := launch(s, "babysit-review", reviewLaunchArg(s, nonce, keys, trusted), permit); err != nil {
		if errors.Is(err, errCoreRunElsewhere) {
			noteRunElsewhere(s, "babysit-review", "")
			return repairBlocked, nil
		}
		if !errors.Is(err, errWindowSpawned) {
			return repairNone, err
		}
		fmt.Printf("warning: PR #%s: %v; the babysit-review window was spawned, counting the launch as dispatched\n", s.PR, err)
	}
	if old := s.ReviewLaunch; old != nil {
		if _, used := s.ConsumedReviewNonces[old.Nonce]; !used {
			if s.ConsumedReviewNonces == nil {
				s.ConsumedReviewNonces = map[string]int64{}
			}
			s.ConsumedReviewNonces[old.Nonce] = 0
		}
	}
	s.ReviewLaunch = &reviewLaunchRecord{Nonce: nonce, LaunchedAt: launchedAt, Keys: slices.Clone(keys), TrustedKeys: slices.Clone(trusted), HeadSHA: pr.HeadRefOID}
	s.LaunchedKeys = append(s.LaunchedKeys, keys...)
	for _, k := range keys {
		if isDiscussionKey(k) && !slices.Contains(trusted, k) {
			if s.UntrustedLaunchCounts == nil {
				s.UntrustedLaunchCounts = map[string]int{}
			}
			s.UntrustedLaunchCounts[k]++
		}
	}
	return repairLaunched, nil
}

// checkReviewLaunchHead is the head-move check (#1539), run once per launch on
// the first tick that sees its window ended with a known live head: it marks the
// check done and, when the launch carried an untrusted key and its recorded head
// (empty for a legacy launch, which fails closed) differs from the live head,
// raises the head-move hold -- or, with one already recorded, replaces its head
// with this newer one, so a single resolve covers everything up to it.
func checkReviewLaunchHead(s *State, liveHead string) {
	l := s.ReviewLaunch
	l.HeadChecked = true
	if !launchCarriedUntrusted(l) || l.HeadSHA == liveHead {
		return
	}
	launchHead := l.HeadSHA
	if launchHead == "" {
		launchHead = "an unrecorded head"
	}
	fmt.Printf("PR #%s: the babysit-review launch that carried untrusted input started at %s and its window ended at head %s; holding for a human: %s\n", s.PR, launchHead, liveHead, headMoveResolveHint(s.PR, liveHead))
	if s.HeadMoveHold != nil {
		s.HeadMoveHold.HeadSHA, s.HeadMoveHold.LaunchHeadSHA, s.HeadMoveHold.Nonce = liveHead, l.HeadSHA, l.Nonce
		return
	}
	s.HeadMoveHold = &headMoveHold{HeadSHA: liveHead, LaunchHeadSHA: l.HeadSHA, Nonce: l.Nonce, RaisedAt: launchClock().UTC()}
}

// reviewHeadCheckOwed reports whether the outstanding launch's head-move check
// (#1539) has not run yet. The check sets HeadChecked whenever it runs with a known
// live head, whatever the launch carried, so an unchecked launch whose window has
// ended was deferred by an unknown head. It is the one predicate that gates both
// clearing the launch record and superseding it with a new launch: either would
// drop the recorded HeadSHA and skip the check, defaulting to allow (fail open).
func reviewHeadCheckOwed(s *State) bool {
	return s.ReviewLaunch != nil && !s.ReviewLaunch.HeadChecked
}

// headMoveResolveHint is the recovery for the head-move hold at head.
func headMoveResolveHint(pr, head string) string {
	return "review every change up to " + head + ", then run `cenci babysit resolve " + pr + " head:" + head + "`"
}

// headMoveNote is the head-move hold's AutomergeDetail note.
func headMoveNote(pr string, h *headMoveHold) string {
	return reasonHeadMovedUntrustedReview + ": the PR head is now " + h.HeadSHA + "; " + headMoveResolveHint(pr, h.HeadSHA)
}

// reviewLaunchSettled reports whether the outstanding launch needs no further
// receipt: its nonce was consumed by an accepted receipt, or no discussion key it
// carried is pending any more (resolved, or addressed some other way).
func reviewLaunchSettled(s *State) bool {
	if id, ok := s.ConsumedReviewNonces[s.ReviewLaunch.Nonce]; ok && id != 0 {
		return true
	}
	for _, k := range s.ReviewLaunch.Keys {
		if isDiscussionKey(k) && slices.Contains(s.PendingKeys, k) {
			return false
		}
	}
	return true
}
