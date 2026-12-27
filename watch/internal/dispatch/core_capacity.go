package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Dispatch's side of a finished Herdr Core worker (#2053). The release hands its
// ledger entry off once: the slot is freed and a handoff mark keeps the run
// handle. A later admission for that ticket, when nothing else refuses it, proves
// the run gone or stops its terminal through Store.Stop, the one kill path, and
// only then launches. Anything unreadable or unproven keeps the slot, stops
// nothing and launches nothing. No other terminal is ever closed here (#1744).
//
// The daemon can publish a `done` row up to 60s after it was true, and the fresh
// snapshot read below does not remove that bound; coreStopBudget limits only how
// long after that read the kill can still be issued.

// Hold reasons. They name the run handle, never a path, launch ID or generation.
const (
	reasonCoreNotProvenFinishedFmt = "capacity held: the earlier worker's terminal is not proven finished; see the logged cause and check `cenci runs ls`: if it still lists the run as active and its terminal is not working, `cenci runs stop %s`"
	reasonCoreResumedFmt           = "capacity held: the earlier worker resumed and is working, or does not report done; held until that run finishes; see `cenci runs ls`, and only to end it on purpose, `cenci runs stop %s`"
	reasonCoreNotProvenGoneFmt     = "capacity held: the earlier worker's terminal was stopped but is not proven gone; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop %s`, otherwise `cenci sandbox reap-orphans`"
)

// ownedStatusWorkflowComplete is the daemon's owned status of a run whose ticket
// work is over.
const ownedStatusWorkflowComplete = "workflow complete"

// coreRuns is the run-store surface dispatch reads and stops through.
type coreRuns interface {
	Inspect(ctx context.Context, handle string) (refinerun.Entry, error)
	StopIdle(ctx context.Context, handle string) (refinerun.StopResult, error)
}

var (
	coreRunsFn     = func() coreRuns { return refinerun.New(refinerun.Dir(), refinerun.Options{}) }
	coreSnapshotFn = func() (*watch.StateSnapshot, error) {
		return worktreeclean.ReadSnapshotWithin(watch.DefaultSocketPath(), statusSnapshotTimeout)
	}
	// coreStopBudget is Store.Stop's deadline, counted from just before the fresh
	// snapshot read. It ends the checks and the terminal kill; the sandbox launch
	// kill that follows a successful one runs on its own bound.
	coreStopBudget = 5 * time.Second
	// coreGoneWait bounds the wait for a stopped run to be proven gone.
	coreGoneWait = 10 * time.Second
	coreGonePoll = 500 * time.Millisecond
)

// ownedImplementRow is the one owned row of the ticket's repository-scoped
// implement terminal; none, two, or a row of another repository or workflow is no
// match.
func ownedImplementRow(snap *watch.StateSnapshot, repo string, ticket int) (watch.WindowState, bool) {
	name := refinerun.Key{Repo: repo, Issue: ticket, Workflow: refinerun.WorkflowImplement}.TerminalName()
	var row watch.WindowState
	matches := 0
	for _, w := range snap.Windows {
		if w.IsOwnedRun() && w.WindowName == name {
			row, matches = w, matches+1
		}
	}
	return row, matches == 1 && row.RepoKey == herdr.RepoKey(repo) && row.Workflow == refinerun.WorkflowImplement
}

// verifiedImplementRun reports whether entry is a verified implement run of
// repo#ticket.
func verifiedImplementRun(entry refinerun.Entry, repo string, ticket int) bool {
	rec := entry.Result.Record
	return entry.Result.Verdict == refinerun.VerdictVerified && rec.Workflow == refinerun.WorkflowImplement &&
		rec.Issue == ticket && strings.EqualFold(rec.Repo, repo)
}

// coreFinishedAt is finishedAt plus Planned: a finished planning worker holds the
// slot its own implementation needs. Tmux entries keep finishedAt.
func coreFinishedAt(t Ticket) string {
	if label := finishedAt(t); label != "" {
		return label
	}
	if hasLabel(t.Labels, labelPlanned) && !hasLabel(t.Labels, labelWorking) {
		return labelPlanned
	}
	return ""
}

// probeAnswer is the log text of an Inspect answer that proved nothing wanted.
// The store's errors and reasons name no path or launch ID.
func probeAnswer(entry refinerun.Entry, err error) string {
	if err != nil {
		return err.Error()
	}
	return cmp.Or(entry.Result.Reason, "not this ticket's verified implement run")
}

// handOffCoreWorkers frees the slot of every confirmed dispatch Core entry whose
// worker is finished on verified evidence: it has a run handle and last changed
// before readAt, its one owned row is done, the run verifies as this launch at
// that row's address, and the ticket carries a finished label or the row reads
// `workflow complete`. It stops nothing.
func handOffCoreWorkers(ledger capacityLedger, entries []capacity.Entry, tickets []Ticket, snap *watch.StateSnapshot, readAt time.Time, prefix string, out io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), refinerun.CapacityProbeTimeout)
	defer cancel()
	for _, e := range entries {
		if e.State != capacity.StateConfirmed || e.Kind.Repair() || !e.Core() || e.RunHandle == "" || !e.UpdatedAt.Before(readAt) {
			continue
		}
		row, ok := ownedImplementRow(snap, e.Repo, e.Ticket)
		if !ok || row.Status != "done" {
			continue
		}
		why := ""
		if row.OwnedStatus == ownedStatusWorkflowComplete {
			why = ownedStatusWorkflowComplete
		} else if i := slices.IndexFunc(tickets, func(t Ticket) bool { return strings.EqualFold(t.Repo, e.Repo) && t.Number == e.Ticket }); i >= 0 {
			why = coreFinishedAt(tickets[i])
		}
		if why == "" {
			continue
		}
		entry, err := coreRunsFn().Inspect(ctx, e.RunHandle)
		rec := entry.Result.Record
		failed := ""
		switch {
		case err != nil || !verifiedImplementRun(entry, e.Repo, e.Ticket):
			failed = probeAnswer(entry, err)
		case rec.Address != row.HerdrTerminal:
			failed = "the daemon's row is at another terminal"
		case rec.LaunchID != e.LaunchID:
			failed = "the run is not this reservation's launch"
		}
		if failed != "" {
			logf(out, "%s: capacity: the finished worker of %q (run %s) is not handed off: %s; it keeps its slot\n", prefix, fmt.Sprintf("%s#%d", e.Repo, e.Ticket), e.RunHandle, failed)
			continue
		}
		moved, err := ledger.HandOff(e.HolderID, readAt)
		switch {
		case err != nil:
			logf(out, "%s: capacity: the %s reservation of %q could not be handed off (%v); it keeps its slot\n", prefix, e.Kind, fmt.Sprintf("%s#%d", e.Repo, e.Ticket), err)
		case moved:
			logf(out, "%s: capacity: handed off the %s reservation of %q (finished at %s; its terminal stays open)\n", prefix, e.Kind, fmt.Sprintf("%s#%d", e.Repo, e.Ticket), why)
		}
	}
}

// runGone reports whether the run of mark is proven gone, from what Inspect
// answered for its handle: an exited run, or a handle no record holds while the
// #2045 no-record rule finds no run behind the ticket's terminal name. Every
// other answer may be a live run.
func runGone(ctx context.Context, mark capacity.Handoff, entry refinerun.Entry, err error) bool {
	if errors.Is(err, refinerun.ErrNoRun) {
		if ctx.Err() != nil {
			return false
		}
		// An entry with no launch ID matches no record, so the evidence has a row
		// only while the terminal of that name may be the mark's own run, asked of
		// the Core the mark names (#2130).
		name := refinerun.Key{Repo: mark.Repo, Issue: mark.Ticket, Workflow: refinerun.WorkflowImplement}.TerminalName()
		inv, err := coreInventoryFn([]capacity.Entry{{Socket: capacity.CoreSocket, Repo: mark.Repo, Window: name, CoreEndpoint: mark.CoreEndpoint}})
		return err == nil && inv.Complete && len(inv.Windows) == 0
	}
	return err == nil && entry.Result.Verdict == refinerun.VerdictExited
}

// dropHandoff removes the mark of a run proven gone. A failure keeps the mark for
// a later pass to drop, and is logged.
func dropHandoff(ledger capacityLedger, mark capacity.Handoff, prefix string, out io.Writer) {
	ref := fmt.Sprintf("%s#%d", mark.Repo, mark.Ticket)
	if err := settleOnce(func() error { return ledger.DropHandoff(mark.RunHandle) }); err != nil {
		logf(out, "%s: capacity: the handoff mark of %q could not be dropped (%v)\n", prefix, ref, err)
		return
	}
	logf(out, "%s: capacity: dropped the handoff mark of %q; its run is gone\n", prefix, ref)
}

// dropGoneMarks drops the marks whose run is proven gone. One pass's probes share
// one bound, and a mark it does not reach stays.
func dropGoneMarks(ledger capacityLedger, marks []capacity.Handoff, out io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), refinerun.CapacityProbeTimeout)
	defer cancel()
	for i, mark := range marks {
		if ctx.Err() != nil {
			logf(out, "reconcile: capacity: the probe time ran out; %d handoff marks went unchecked\n", len(marks)-i)
			return
		}
		ref := fmt.Sprintf("%s#%d", mark.Repo, mark.Ticket)
		entry, err := coreRunsFn().Inspect(ctx, mark.RunHandle)
		switch {
		case runGone(ctx, mark, entry, err):
			dropHandoff(ledger, mark, "reconcile", out)
		case errors.Is(err, refinerun.ErrNoRun):
			name := refinerun.Key{Repo: mark.Repo, Issue: mark.Ticket, Workflow: refinerun.WorkflowImplement}.TerminalName()
			// The mark's own Core was asked (runGone), so the operator must ask
			// the same one; its path is never printed.
			onCore := ""
			if mark.CoreEndpoint != "" {
				onCore = " against the Core the run was launched on (set HC_SOCKET to it first; the path is the coreEndpoint field in ledger.json)"
			}
			logf(out, "reconcile: capacity: %q keeps its mark: it has no run record, but terminal %q is not proven absent; if `herdr-core ls`%s shows it as finished, run `herdr-core rm <address>`\n", ref, name, onCore)
		case err != nil || entry.Result.Verdict != refinerun.VerdictVerified:
			logf(out, "reconcile: capacity: %q keeps its mark (run %s): %s\n", ref, mark.RunHandle, probeAnswer(entry, err))
		}
	}
}

// closeFinished makes sure no earlier worker of an admitted ticket is left
// before it launches. It returns the reason to hold the ticket, or "".
func (a *admitter) closeFinished(d Decision) string {
	snap, err := a.ledger.Peek()
	if err != nil {
		return unreadableLedger(a.ledger, err)
	}
	for _, mark := range snap.Handoffs {
		if !strings.EqualFold(mark.Repo, d.Ticket.Repo) || mark.Ticket != d.Ticket.Number {
			continue
		}
		if reason := a.closeMark(d, mark); reason != "" {
			return reason
		}
		dropHandoff(a.ledger, mark, "dispatch", a.out)
	}
	return ""
}

// issueHold is why the live issue of d no longer lets its earlier terminal be
// stopped, or "".
func (a *admitter) issueHold(d Decision, live liveIssue) string {
	want := labelPlanned
	if d.Resume {
		want = labelInputNeeded
	}
	held, isHeld := defaultHoldSkip(buildFilterByRepo(a.cfg.Repos)[d.Ticket.Repo], Ticket{Labels: live.Labels})
	switch {
	case live.State != issueStateOpen:
		return "the issue is not open"
	case hasLabel(live.Labels, labelWorking):
		return "the issue carries " + labelWorking
	case isHeld:
		return held
	case !solelyAssignedTo(live.Assignees, a.deps.CurrentUser):
		return "the issue is not assigned to you alone"
	case !hasLabel(live.Labels, want):
		return "the issue lacks the " + want + " label"
	}
	return ""
}

// closeMark proves the run of one mark gone, stopping its terminal when it is a
// verified finished one and the fresh issue and snapshot still say so; stopTried
// is set once a stop is attempted, whatever comes of it. It returns "" once the
// run is proven gone, else the hold reason.
func (a *admitter) closeMark(d Decision, mark capacity.Handoff) string {
	hold := func(why string) string {
		logf(a.out, "dispatch: #%d held for the earlier worker's terminal: %s\n", d.Ticket.Number, truncateDetail(collapseLines(why), maxProbeLogDetailBytes))
		return fmt.Sprintf(reasonCoreNotProvenFinishedFmt, mark.RunHandle)
	}
	runs := coreRunsFn()
	ctx, cancel := context.WithTimeout(context.Background(), refinerun.CapacityProbeTimeout)
	defer cancel()
	entry, err := runs.Inspect(ctx, mark.RunHandle)
	if runGone(ctx, mark, entry, err) {
		return ""
	}
	if err != nil || !verifiedImplementRun(entry, d.Ticket.Repo, d.Ticket.Number) {
		return hold("the run is not verified: " + probeAnswer(entry, err))
	}

	// The slow reads come first and the snapshot last, right before the stop.
	live, err := prelaunchIssueFn(d.Ticket)
	if err != nil {
		return hold("the issue re-read failed: " + err.Error())
	}
	if why := a.issueHold(d, live); why != "" {
		return hold(why)
	}
	readAt := time.Now()
	fresh, err := coreSnapshotFn()
	switch {
	case err != nil:
		return hold("the daemon snapshot could not be read: " + err.Error())
	case fresh == nil || fresh.OwnedIncomplete:
		return hold("the daemon snapshot is incomplete")
	}
	row, ok := ownedImplementRow(fresh, d.Ticket.Repo, d.Ticket.Number)
	switch {
	case !ok:
		return hold("the daemon has no single row of the terminal")
	case row.HerdrTerminal != entry.Result.Record.Address:
		return hold("the daemon's row is at another terminal")
	case row.Status != "done":
		hold("the terminal's status is " + row.Status)
		return fmt.Sprintf(reasonCoreResumedFmt, mark.RunHandle)
	}

	stopCtx, cancelStop := context.WithDeadline(context.Background(), readAt.Add(coreStopBudget))
	defer cancelStop()
	a.stopTried = true
	res, err := runs.StopIdle(stopCtx, mark.RunHandle)
	if err != nil {
		return hold("the stop of the earlier worker's terminal did not complete: " + err.Error())
	}
	if res.Outcome != refinerun.OutcomeStopped {
		why := hold("the stop of the earlier worker's terminal did not complete: " + res.Reason)
		if res.Reason == refinerun.ReasonStopNotIdle {
			return fmt.Sprintf(reasonCoreResumedFmt, mark.RunHandle)
		}
		return why
	}
	logf(a.out, "dispatch: #%d stopped the earlier worker's finished terminal\n", d.Ticket.Number)
	if gone, last := awaitGone(runs, mark); !gone {
		logf(a.out, "dispatch: #%d the stopped terminal is not proven gone within %s: %s\n", d.Ticket.Number, coreGoneWait, last)
		return fmt.Sprintf(reasonCoreNotProvenGoneFmt, mark.RunHandle)
	}
	return ""
}

// awaitGone polls the run of mark until it is proven gone, for coreGoneWait, and
// else returns the last answer's log text.
func awaitGone(runs coreRuns, mark capacity.Handoff) (bool, string) {
	deadline := time.Now().Add(coreGoneWait)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	for {
		entry, err := runs.Inspect(ctx, mark.RunHandle)
		if runGone(ctx, mark, entry, err) {
			return true, ""
		}
		if !time.Now().Before(deadline) {
			return false, probeAnswer(entry, err)
		}
		time.Sleep(coreGonePoll)
	}
}
