package daemon

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// babysitRecoverInterval is how often the loop rescans for lost supervisors (#1850). A
// package variable so tests can shorten it; it is not a config key.
var babysitRecoverInterval = 60 * time.Second

// babysitRecoverTimeout bounds one off-loop scan. Not the attention scan's 30 seconds: a
// scan makes a gh call for every stale PR (up to ghTimeout each) and a start waits for
// the new supervisor's confirmation. A package variable so tests can shorten it.
var babysitRecoverTimeout = 5 * time.Minute

// The babysit recovery scan (#1850, part of #1740) restarts the supervisors that died
// and reports what it found. The loop runs babysit.Recovery.Scan off the loop at its
// start, every babysitRecoverInterval and on a coalesced wake (wakeBabysitRecovery, a
// seam #1682 and #1683 feed; nothing in production calls it yet), at most one scan in
// flight and at most one follow-up for the wakes that arrive meanwhile. A tick during
// a scan starts nothing. Every restart is admitted through armReservations.admit, the
// forwarded arm's own cap check, which the scan reaches from its goroutine.
//
// The seam is nil in newDaemon, so a newDaemon-based daemon never scans, and nil from
// installHostSeams inside a sandbox or a supervisor's environment: a start refuses
// there only after its claim and attempt were written, which would burn the budget.
//
// The summary is the latest completed scan's: a failed, timed-out or overdue scan keeps
// the previous one and marks it stale (Stale), so `cenci status` never presents it as
// current. Every log line carries the "babysit-recovery:" prefix.

// babysitRecoverResult is what the off-loop scan hands back to the loop.
type babysitRecoverResult struct {
	report babysit.RecoveryReport
	err    error
}

// startBabysitRecovery begins one scan, unless the seam is not installed or the previous
// scan has not been applied yet. It runs on the loop.
func (d *Daemon) startBabysitRecovery() {
	if d.babysitRecover == nil || d.babysitRecoverInFlight {
		return
	}
	scan := d.babysitRecover
	results := d.babysitRecoverResults
	d.babysitRecoverInFlight = true
	d.babysitRecoverStarted = d.now()
	d.runOffLoop(babysitRecoverTimeout, func(ctx context.Context) {
		var res babysitRecoverResult
		// Sent in a defer so the loop's in-flight flag always clears; the channel's
		// capacity of 1 means this never blocks, even after the loop has exited.
		defer func() { results <- res }()
		res.report, res.err = scan(ctx)
	})
}

// tickBabysitRecovery is the interval tick: it starts a scan, or, with one still in
// flight past its bound, notices the overrun. It runs on the loop.
func (d *Daemon) tickBabysitRecovery() {
	if !d.babysitRecoverInFlight {
		d.startBabysitRecovery()
		return
	}
	// runInGoroutine only cancels the scan's context: a scan that ignores it never
	// delivers a result, so the loop is the one to say the summary is out of date.
	if d.babysitRecoverOverrun || d.now().Sub(d.babysitRecoverStarted) <= babysitRecoverTimeout {
		return
	}
	d.babysitRecoverOverrun = true
	log.Printf("babysit-recovery: a scan has been running for more than %v; the summary is marked stale until it finishes", babysitRecoverTimeout)
	d.markBabysitRecoveryStale()
}

// wakeBabysitRecovery asks for a scan without ever blocking: wakes coalesce in a
// capacity-1 channel the loop drains. Safe to call from any goroutine.
func (d *Daemon) wakeBabysitRecovery() {
	select {
	case d.babysitRecoverWake <- struct{}{}:
	default:
	}
}

// serveBabysitRecoveryWake handles a drained wake on the loop: a scan starts at once,
// or, with one in flight, the wake is remembered as the single follow-up.
func (d *Daemon) serveBabysitRecoveryWake() {
	if d.babysitRecover == nil {
		return
	}
	if d.babysitRecoverInFlight {
		d.babysitRecoverFollowUp = true
		return
	}
	d.startBabysitRecovery()
}

// finishBabysitRecovery applies a scan's result on the loop, then runs the follow-up
// the wakes during that scan asked for.
func (d *Daemon) finishBabysitRecovery(res babysitRecoverResult) {
	d.applyBabysitRecovery(res)
	if d.babysitRecoverFollowUp {
		d.babysitRecoverFollowUp = false
		d.startBabysitRecovery()
	}
}

// applyBabysitRecovery folds one scan into the daemon's state and broadcasts when the
// summary changed. It runs on the loop.
//
// A failed scan (a directory that cannot be listed, a timeout) keeps the previous
// summary and marks it stale: nothing was learned, so nothing is cleared. The failure is
// logged when it differs from the last one logged; a good scan forgets it.
func (d *Daemon) applyBabysitRecovery(res babysitRecoverResult) {
	d.babysitRecoverInFlight = false
	d.babysitRecoverOverrun = false
	if res.err != nil {
		if msg := res.err.Error(); msg != d.babysitRecoverErr {
			log.Printf("babysit-recovery: scan failed, keeping the previous summary: %v", res.err)
			d.babysitRecoverErr = msg
		}
		d.markBabysitRecoveryStale()
		return
	}
	d.babysitRecoverErr = ""
	next := babysitRecoverySummary(res.report)
	prev := d.babysitRecovery
	if prev != nil && prev.Pending == next.Pending && prev.Recovered == next.Recovered && prev.Blocked == next.Blocked &&
		prev.Stale == next.Stale && slices.Equal(prev.Entries, next.Entries) {
		return
	}
	d.babysitRecovery = next
	d.broadcast()
}

// markBabysitRecoveryStale flags the current summary as out of date and broadcasts it.
// There is nothing to flag before the first good scan. The summary is replaced by a
// copy, as a snapshot built earlier may still hold the old one.
func (d *Daemon) markBabysitRecoveryStale() {
	if d.babysitRecovery == nil || d.babysitRecovery.Stale {
		return
	}
	stale := *d.babysitRecovery
	stale.Stale = true
	d.babysitRecovery = &stale
	d.broadcast()
}

// babysitRecoverySummary is the snapshot object of one report: the counts of every
// outcome and an entry for each pending or blocked PR (a recovered one is only counted).
// Entries is never nil, so the JSON is an array. The entry texts are the fixed ones the
// scan produces.
func babysitRecoverySummary(r babysit.RecoveryReport) *watch.BabysitRecovery {
	s := &watch.BabysitRecovery{Pending: r.Pending, Recovered: r.Recovered, Blocked: r.Blocked, Entries: []watch.BabysitRecoveryEntry{}}
	for _, e := range r.Entries {
		if e.Outcome == babysit.RecoveryRecovered {
			continue
		}
		s.Entries = append(s.Entries, watch.BabysitRecoveryEntry{
			Repo: e.Repo, PR: e.PR, Outcome: string(e.Outcome), Reason: e.Reason, NextAction: e.NextAction,
		})
	}
	return s
}
