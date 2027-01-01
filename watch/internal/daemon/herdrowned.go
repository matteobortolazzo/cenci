package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/modelswitch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Owned Herdr runs (#1907): the launch records `cenci run` wrote, joined to the
// daemon's one Core observation. The order is the contract of
// docs/herdr-observation.md: stamp the epoch, verify the records off the loop,
// bind on the loop, re-check the process start time off the loop, and only then
// publish. A terminal no record owns never gets here, whatever its name, labels
// or hook hints say.

const (
	// ownedPassTimeout bounds one off-loop pass.
	ownedPassTimeout = 60 * time.Second
	// ownedRetry is the least time between a failed or incomplete pass, or a
	// failed start check, and the next try.
	ownedRetry = 10 * time.Second
	// ownedPendingRetry is the same for a run its launcher has not confirmed yet.
	ownedPendingRetry = time.Second
)

// ownedStatus is what the daemon derives for an owned run, a closed set whose
// zero value is unknown.
type ownedStatus int

const (
	ownedUnknown ownedStatus = iota
	ownedWorking
	ownedWaiting
	ownedInterrupted
	ownedTurnComplete
	ownedWorkflowComplete
	ownedFailed
	ownedEscalated
)

// String returns a fixed name; any value outside the set reads as "unknown".
func (s ownedStatus) String() string {
	switch s {
	case ownedWorking:
		return "working"
	case ownedWaiting:
		return "waiting for input"
	case ownedInterrupted:
		return "interrupted"
	case ownedTurnComplete:
		return "turn complete"
	case ownedWorkflowComplete:
		return "workflow complete"
	case ownedFailed:
		return "failed"
	case ownedEscalated:
		return "escalated"
	}
	return "unknown"
}

// session is the session status the owned status counts as. Failed and escalated
// have none (see window), and neither does unknown.
func (s ownedStatus) session() detect.Status {
	switch s {
	case ownedWorking:
		return detect.StatusRunning
	case ownedWaiting:
		return detect.StatusNeedInput
	case ownedInterrupted:
		return detect.StatusStopped
	case ownedTurnComplete, ownedWorkflowComplete:
		return detect.StatusDone
	}
	return detect.StatusUnknown
}

// window is the WindowState.Status of the run's row.
func (s ownedStatus) window() string {
	if s == ownedFailed || s == ownedEscalated {
		return s.String()
	}
	return s.session().String()
}

// ownedEvidence is everything the status of one run is derived from.
type ownedEvidence struct {
	verdict   herdr.Verdict
	lifecycle herdr.Lifecycle
	// prior is the last status published while the terminal was live.
	prior   ownedStatus
	program herdr.Program
	// app is the terminal's client, and turnEnd how its last turn ended.
	app, turnEnd string
	// helperBlocked and helperWorking say some helper record is in that state. A
	// helper that is done is no evidence about its parent, so it has no field.
	helperBlocked, helperWorking bool
	// hook is what the linked hook sessions still say (see hookStatus), unknown
	// without one.
	hook detect.Status
	// backgroundTasks says that session's finished turn left tasks running.
	backgroundTasks bool
}

// deriveOwned is the status table: the first rule that applies wins. publish is
// false when the evidence is not bound to the run.
func deriveOwned(e ownedEvidence) (status ownedStatus, publish bool) {
	if e.verdict != herdr.Bound {
		return ownedUnknown, false
	}
	if ownedEnded(e.lifecycle) {
		switch e.prior {
		case ownedTurnComplete, ownedFailed, ownedInterrupted:
			return e.prior, true
		case ownedWorking, ownedWaiting:
			return ownedInterrupted, true
		}
		return ownedUnknown, true
	}
	silent := e.program == herdr.ProgramIdle || e.program == herdr.ProgramNone || e.program == herdr.ProgramUnknown
	switch {
	case e.program == herdr.ProgramFailed:
		return ownedFailed, true
	case e.program == herdr.ProgramBlocked || e.helperBlocked || e.hook == detect.StatusNeedInput:
		return ownedWaiting, true
	case e.program == herdr.ProgramWorking || e.helperWorking || e.backgroundTasks:
		return ownedWorking, true
	case e.hook == detect.StatusStopped:
		return ownedInterrupted, true
	case e.hook == detect.StatusRunning && silent:
		return ownedWorking, true
	case e.program == herdr.ProgramDone || e.hook == detect.StatusDone || e.program == herdr.ProgramIdle && e.turnEnd == "done":
		return ownedTurnComplete, true
	case e.program == herdr.ProgramIdle && e.turnEnd == "idle" && separatesInterrupts(e.app):
		return ownedInterrupted, true
	}
	return ownedUnknown, true
}

// separatesInterrupts says app reports done after a completed turn, so its idle
// straight after working is an interruption (docs/status-hook-evidence.md).
func separatesInterrupts(app string) bool {
	switch app {
	case "claude-code", "claude", "codex":
		return true
	}
	return false
}

// coreTime is one of Core's change times and the daemon's order in which it
// first saw it, zero for one already there when it first saw the terminal.
type coreTime struct{ ms, seen uint64 }

// coreTimes are the two change times of a terminal that can outdate a hook status.
type coreTimes struct{ status, working coreTime }

// noteCoreTimes remembers when the daemon first saw each local terminal's change
// times. It goes by the observation, not by the runs, which may be verified
// later. What a terminal carries at its first sighting gets no order: it may be
// far older than a hook status already applied. A stale view brings nothing new
// and forgets nothing.
func (o *ownedState) noteCoreTimes() {
	if o.view.Stale {
		return
	}
	note := func(prev coreTime, ms uint64, known bool) coreTime {
		switch {
		case ms == 0 || ms == prev.ms:
			return prev
		case !known:
			return coreTime{ms: ms}
		}
		return coreTime{ms, o.nextOrder()}
	}
	times := make(map[ownedTerminal]coreTimes, len(o.view.Terminals))
	for addr, t := range o.view.Terminals {
		if !isLocalTerminal(addr) {
			continue
		}
		id := ownedTerminal{addr, t.Name, t.CreatedMS}
		prev, known := o.times[id]
		times[id] = coreTimes{status: note(prev.status, t.StatusMS, known), working: note(prev.working, t.WorkingMS, known)}
	}
	o.times = times
}

// nextOrder places one more thing the daemon saw after all earlier ones.
func (o *ownedState) nextOrder() uint64 {
	o.order++
	return o.order
}

// outdated says Core's change at c is newer than the hook status of sess: its
// time is later and the daemon first saw it after it applied that status.
// Neither alone is enough, as the clock can step back and a report can arrive
// late. A missing time or a tie keeps the status. Both can still hold for older
// work: a clock step before the daemon saw it (docs/herdr-observation.md).
func outdated(sess *frontend.SessionState, c coreTime) bool {
	return !sess.StatusAt.IsZero() && c.seen > sess.StatusOrder && sess.StatusAt.UnixMilli() < int64(c.ms)
}

// hookStatus is sess's status as evidence about the run now: unknown once Core
// has reported newer work, or, for running, a newer interruption. A subagent's
// question stays: the run's work says nothing about it.
func hookStatus(sess *frontend.SessionState, times coreTimes, interrupted bool) detect.Status {
	if sess.Status == detect.StatusNeedInput && sess.SubagentQuestion {
		return sess.Status
	}
	if outdated(sess, times.working) || sess.Status == detect.StatusRunning && interrupted && outdated(sess, times.status) {
		return detect.StatusUnknown
	}
	return sess.Status
}

func ownedEnded(l herdr.Lifecycle) bool {
	return l == herdr.LifecycleLost || l == herdr.LifecycleFinished
}

// ownedState is the daemon's owned-run state. Everything but the seams is
// loop-owned; a pass gets copies and reports through results (see runPass).
type ownedState struct {
	// list verifies the records probe accepts and sameProcess re-checks a start
	// time. legacy lists the older releases' runs that may still be live; only
	// the worktree pass reads it, so they are never published. All are nil in
	// newDaemon, which turns all of this off; installHostSeams wires them
	// outside a sandbox.
	list        func(ctx context.Context, probe func(refinerun.OwnedRun) bool) ([]refinerun.OwnedRun, error)
	legacy      func(ctx context.Context) ([]refinerun.OwnedRun, error)
	sameProcess func(pid int, start string) bool

	view herdr.Observation
	// times and order say which came first, a hook status or a change Core
	// reports (see outdated).
	times map[ownedTerminal]coreTimes
	order uint64
	// runs are the records whose terminal is present, by handle.
	runs map[string]*ownedEntry
	// links are the hook sessions proven to be a run's client: session key to
	// handle. They outlive the display hint (retireHerdrHints), so a client that
	// died never turns into a second row.
	links map[string]string
	// epoch is the last epoch a whole pass was applied for, settled the terminals
	// that need no other look within it.
	epoch   uint64
	settled map[ownedTerminal]bool
	// incomplete says owned runs may be missing: a verification applied for the
	// current epoch could not read every record, or the latest one failed. It is
	// published as StateSnapshot.OwnedIncomplete, and reconcileOwned also clears
	// it once a current view has no local terminal.
	incomplete bool
	inFlight   bool
	results    chan ownedPass
	retryAt    time.Time
	lastErr    string
	// partialErr is lastErr for a pass that was partial without an error, which
	// applyOwned sees as a success.
	partialErr string
}

// ownedEntry is one record and what became of it.
type ownedEntry struct {
	run refinerun.OwnedRun
	// epoch stamps the last verification, verified is its answer.
	epoch    uint64
	verified bool
	// published says the run has a row, with status. live is the last status
	// published while the terminal was live.
	published    bool
	status, live ownedStatus
	// finished says the status is that of a terminal whose process exited.
	finished bool
	agent    string
	// checked is the status whose observation a start check has just confirmed,
	// recheckAt the earliest next check after a failed one.
	checked   *ownedStatus
	recheckAt time.Time
	// keptShell says the run's terminal has run another process: the run is
	// finished work and its tab was kept open. It never means safe to reclaim,
	// because a process of the launch may survive in its container (#1744).
	keptShell bool
	// The last logged verification and start-check failures (see logOnce).
	unverifiedLog, checkLog string
}

// ownedTerminal is one incarnation of a local terminal.
type ownedTerminal struct {
	address, name string
	created       uint64
}

// ownedCheck is one start check: is the process still the recorded one, now that
// status was observed for it?
type ownedCheck struct {
	handle string
	status ownedStatus
	pid    int
	start  string
	same   bool
}

// ownedPass is what one off-loop pass hands back: a verification of the records
// of the wanted terminals, or a list of start checks.
type ownedPass struct {
	epoch  uint64
	wanted map[ownedTerminal]bool
	runs   []refinerun.OwnedRun
	// pending are the terminal names of reservations with no address yet.
	pending map[string]bool
	checks  []ownedCheck
	err     error
}

func newOwnedState() ownedState {
	return ownedState{
		runs:    make(map[string]*ownedEntry),
		links:   make(map[string]string),
		results: make(chan ownedPass, 1),
	}
}

// hostOwnedRuns is the real list seam: the host's launch records, resolved on
// each call.
func hostOwnedRuns(ctx context.Context, probe func(refinerun.OwnedRun) bool) ([]refinerun.OwnedRun, error) {
	return refinerun.New(refinerun.Dir(), refinerun.Options{}).OwnedAt(ctx, probe)
}

// hostLegacyHolds is the real legacy seam, over the same records.
func hostLegacyHolds(ctx context.Context) ([]refinerun.OwnedRun, error) {
	return refinerun.New(refinerun.Dir(), refinerun.Options{}).LegacyHolds(ctx)
}

// reconcileOwned binds every known run against the latest observation and starts
// the next pass that is due, if none is in flight. It runs on the loop, probes
// nothing itself and is cheap when nothing changed. Start checks go before a
// verification: they are what a waiting run's attention hangs on.
func (d *Daemon) reconcileOwned() {
	o := &d.owned
	if o.list == nil {
		return
	}
	o.noteCoreTimes()
	// An owned run needs a local terminal, and without one no pass would clear this.
	if o.incomplete && o.view.Epoch != 0 && !o.view.Stale && !hasLocalTerminal(o.view) {
		o.incomplete = false
	}
	maps.DeleteFunc(o.links, func(key, handle string) bool {
		sess := d.sessions[key]
		return sess == nil || sess.TmuxPane != "" || o.runs[handle] == nil
	})
	var checks []ownedCheck
	for handle, e := range o.runs {
		if status, due := d.bindOwned(e); due {
			checks = append(checks, ownedCheck{handle: handle, status: status, pid: e.run.Pid, start: e.run.StartIdentity})
		}
	}
	epoch, same, list := o.view.Epoch, o.sameProcess, o.list
	if len(checks) > 0 {
		runPass(d, ownedPassTimeout, &o.inFlight, o.results,
			func(context.Context) ownedPass {
				for i := range checks {
					checks[i].same = same(checks[i].pid, checks[i].start)
				}
				return ownedPass{epoch: epoch, checks: checks}
			},
			func(err error) ownedPass { return ownedPass{epoch: epoch, checks: checks, err: err} })
		return
	}
	wanted := d.ownedWanted()
	if len(wanted) == 0 {
		return
	}
	runPass(d, ownedPassTimeout, &o.inFlight, o.results,
		func(ctx context.Context) ownedPass {
			res := ownedPass{epoch: epoch, wanted: wanted, pending: make(map[string]bool)}
			res.runs, res.err = list(ctx, func(run refinerun.OwnedRun) bool {
				if run.Address == "" {
					res.pending[run.TerminalName] = true
				}
				return wanted[ownedTerminalOf(run)]
			})
			// A probe that ran out of time reads as an unproven run, not an error.
			if err := ctx.Err(); err != nil {
				res.runs, res.err = nil, err
			}
			return res
		},
		func(err error) ownedPass { return ownedPass{epoch: epoch, wanted: wanted, err: err} })
}

func ownedTerminalOf(run refinerun.OwnedRun) ownedTerminal {
	return ownedTerminal{run.Address, run.TerminalName, uint64(run.CreatedMs)}
}

// ownedWanted is the terminals whose record still needs a verification in the
// current epoch: at first all of them, later only a new one that has reported or
// has a hook hint. A terminal's record is reserved before the terminal exists, so
// one look settles a terminal, except while its launch is unconfirmed.
func (d *Daemon) ownedWanted() map[ownedTerminal]bool {
	o := &d.owned
	if o.inFlight || o.view.Stale || o.view.Epoch == 0 || d.now().Before(o.retryAt) {
		return nil
	}
	hinted := make(map[string]bool)
	for _, sess := range d.sessions {
		if d.hintedAt(sess, sess.HerdrTerminal) {
			hinted[sess.HerdrTerminal] = true
		}
	}
	wanted := make(map[ownedTerminal]bool)
	for addr, t := range o.view.Terminals {
		if !isLocalTerminal(addr) {
			continue // A remote terminal is never owned.
		}
		id := ownedTerminal{addr, t.Name, t.CreatedMS}
		if o.epoch != o.view.Epoch || !o.settled[id] && (t.Reported || t.Status != nil || hinted[addr]) {
			wanted[id] = true
		}
	}
	return wanted
}

// isLocalTerminal reports whether address is on this machine: a remote one names
// its machine before a "/".
func isLocalTerminal(address string) bool { return !strings.Contains(address, "/") }

func hasLocalTerminal(view herdr.Observation) bool {
	for address := range view.Terminals {
		if isLocalTerminal(address) {
			return true
		}
	}
	return false
}

// hintedAt reports whether the session's hook hint names the local terminal at
// address on the observed Core.
func (d *Daemon) hintedAt(sess *frontend.SessionState, address string) bool {
	return address != "" && sess.HerdrTerminal == address && sess.TmuxPane == "" &&
		d.herdrScope != "" && sess.HerdrScope == d.herdrScope
}

// bindOwned judges one run against the latest observation and updates its row.
// due asks for a start check of status before it may be published.
//
// A resync moves the epoch, so Bind answers reverify until its pass is applied. A
// published row stays as it is until then, or NeedInput would drop to zero every
// five minutes. A stale view, or a terminal that is gone or runs something else,
// removes the row at once.
func (d *Daemon) bindOwned(e *ownedEntry) (status ownedStatus, due bool) {
	b := herdr.Bind(d.owned.view, e.run.Address, e.run.Identity(), e.epoch)
	// Sticky: the reopened shell ending later reads as finished or lost, which must
	// bring back neither the dead run's row nor its hidden session's.
	e.keptShell = e.keptShell || b.Lifecycle == herdr.LifecycleRestarted
	if e.keptShell {
		e.published, e.checked = false, nil
		return ownedUnknown, false
	}
	ended := ownedEnded(b.Lifecycle)
	held := e.published && b.Verdict == herdr.Reverify && (ended || b.Lifecycle == herdr.LifecycleLive)
	if !held && (!e.verified || b.Verdict != herdr.Bound) {
		e.published, e.checked = false, nil
		return ownedUnknown, false
	}
	term := d.owned.view.Terminals[e.run.Address]
	app := terminalApp(term, term.Status)
	for key, sess := range d.sessions {
		if d.hintedAt(sess, e.run.Address) && herdr.MatchesAgent(sess.Agent, app) {
			d.owned.links[key] = e.run.Handle
		}
	}
	if held {
		return ownedUnknown, false
	}

	ev := ownedEvidence{verdict: b.Verdict, lifecycle: b.Lifecycle, prior: e.live, program: b.Program, app: app, turnEnd: term.TurnEnd}
	times := d.owned.times[ownedTerminal{e.run.Address, term.Name, term.CreatedMS}]
	interrupted := b.Program == herdr.ProgramIdle && term.TurnEnd == "idle"
	for _, r := range term.Records {
		ev.helperBlocked = ev.helperBlocked || r.State == "blocked"
		ev.helperWorking = ev.helperWorking || r.State == "working"
	}
	// A session whose hint was retired belongs to a client that is gone: it stays
	// folded into the run but says nothing about its current state.
	if sess := d.ownedSession(e); sess != nil && d.hintedAt(sess, e.run.Address) {
		ev.hook = hookStatus(sess, times, interrupted)
	}
	// Any current session adds attention: a hint never clears another's wait.
	for key, handle := range d.owned.links {
		if s := d.sessions[key]; handle == e.run.Handle && s != nil && d.hintedAt(s, e.run.Address) {
			if hookStatus(s, times, interrupted) == detect.StatusNeedInput {
				ev.hook = detect.StatusNeedInput
			}
			ev.backgroundTasks = ev.backgroundTasks || s.BackgroundTasksActive
		}
	}
	status, _ = deriveOwned(ev)
	switch {
	case ended:
		// The process is gone, so there is no start time left to check. A run that
		// was never published has nothing proven to report; one that was comes
		// back after an outage or a failed pass.
		e.status, e.published = status, e.published || e.live != ownedUnknown
		e.finished = b.Lifecycle == herdr.LifecycleFinished
		return status, false
	case e.published && e.status == status:
	case e.checked != nil && *e.checked == status:
		e.published, e.status = true, status
	default:
		e.checked = nil
		return status, !d.now().Before(e.recheckAt)
	}
	e.live, e.finished, e.checked, e.agent = status, false, nil, app
	if app == "claude-code" {
		e.agent = "claude"
	}
	return status, false
}

// ownedSession is the linked hook session that speaks for the run: one whose hint
// still names the terminal before one whose client is gone, then the latest.
func (d *Daemon) ownedSession(e *ownedEntry) *frontend.SessionState {
	var best *frontend.SessionState
	for _, key := range slices.Sorted(maps.Keys(d.owned.links)) {
		sess := d.sessions[key]
		if d.owned.links[key] != e.run.Handle || sess == nil {
			continue
		}
		if best == nil {
			best = sess
			continue
		}
		current, bestCurrent := d.hintedAt(sess, e.run.Address), d.hintedAt(best, e.run.Address)
		if current && !bestCurrent || current == bestCurrent && sess.LastEvent.After(best.LastEvent) {
			best = sess
		}
	}
	return best
}

// unlinkOwned drops a session's link when a main-agent event shows it is not the
// run's client any more: it moved elsewhere, or it starts work in the shell the
// finished run left behind. Any other event there is a late one of the dead
// client. reconcileOwned makes the links.
func (d *Daemon) unlinkOwned(key string, sess *frontend.SessionState, eventType string) {
	e := d.owned.runs[d.owned.links[key]]
	starts := eventType == "SessionStart" || eventType == "UserPromptSubmit"
	if e == nil || !d.hintedAt(sess, e.run.Address) || e.keptShell && starts {
		delete(d.owned.links, key)
	}
}

// applyOwned folds one pass into the owned state and reconciles, which may start
// the next pass. It runs on the loop.
func (d *Daemon) applyOwned(res ownedPass) {
	o := &d.owned
	o.inFlight = false
	if res.wanted != nil || res.err != nil {
		logOnce(&o.lastErr, res.err, "herdr-owned: checking the owned runs failed: %v")
	}
	for _, c := range res.checks {
		e := o.runs[c.handle]
		if e == nil || res.epoch != o.view.Epoch || e.epoch != res.epoch {
			continue
		}
		var mismatch error
		if c.same {
			e.checked = &c.status
		} else {
			e.published, e.recheckAt = false, d.now().Add(ownedRetry)
			mismatch = errors.New("its process is not confirmed as the recorded one")
		}
		logOnce(&e.checkLog, mismatch, "herdr-owned: a run's start check failed: %v")
	}
	if res.wanted != nil {
		d.applyOwnedRuns(res)
	}
	d.reconcileOwned()
	d.broadcast()
}

// applyOwnedRuns applies a verification. One stamped with an earlier epoch is
// discarded: a reconnect came in between, so it has to be repeated.
func (d *Daemon) applyOwnedRuns(res ownedPass) {
	o := &d.owned
	failed := res.err != nil && len(res.runs) == 0
	incomplete := res.err != nil
	var partial error
	seen, answered := make(map[string]bool), make(map[ownedTerminal]bool)
	for _, run := range res.runs {
		if run.Handle == "" { // Unreadable, or it changed during the check.
			incomplete = true
			if res.err == nil {
				partial = errors.New(run.Reason) // A fixed, path-free text.
			}
			continue
		}
		seen[run.Handle] = true
		answered[ownedTerminalOf(run)] = true
	}
	if incomplete {
		o.retryAt = d.now().Add(ownedRetry)
	}
	if res.epoch != o.view.Epoch {
		return
	}
	logOnce(&o.partialErr, partial, "herdr-owned: some owned runs could not be checked: %v")
	// A later pass of the same epoch looks only at other terminals, so it cannot
	// clear what an earlier one missed. o.epoch still names the last applied one.
	o.incomplete = incomplete || o.incomplete && o.epoch == res.epoch
	if failed {
		// Nothing was learned, so a row held over a resync has no proof left.
		for _, e := range o.runs {
			e.published = e.published && e.epoch == res.epoch
		}
		return
	}
	if o.epoch != res.epoch {
		o.epoch, o.settled = res.epoch, make(map[ownedTerminal]bool)
		// A kept shell outlives its record, which a later launch of the same run
		// replaces: the dead session stays hidden while the tab is there.
		maps.DeleteFunc(o.runs, func(handle string, e *ownedEntry) bool {
			t := o.view.Terminals[e.run.Address]
			there := ownedTerminal{e.run.Address, t.Name, t.CreatedMS} == ownedTerminalOf(e.run)
			return !seen[handle] && (!e.keptShell || !there)
		})
	}
	for _, run := range res.runs {
		if run.Handle == "" {
			continue
		}
		e := o.runs[run.Handle]
		if e == nil {
			e = &ownedEntry{}
			o.runs[run.Handle] = e
		}
		// An ended terminal cannot be verified again: the earlier answer stands.
		ended := e.verified && ownedEnded(herdr.Bind(o.view, run.Address, run.Identity(), res.epoch).Lifecycle)
		// The store never says a workflow is complete: the ticket reader's last
		// answer for this handle stands.
		run.WorkflowComplete = e.run.WorkflowComplete
		e.run, e.epoch, e.verified = run, res.epoch, ended || run.Verdict == refinerun.VerdictVerified
		var unverified error
		if !e.verified {
			unverified = errors.New(run.Reason) // A fixed, path-free text.
		}
		logOnce(&e.unverifiedLog, unverified, "herdr-owned: a run is not verified: %v")
	}
	for id := range res.wanted {
		switch {
		case answered[id] || !incomplete && !res.pending[id.name]:
			o.settled[id] = true
		case !incomplete:
			o.retryAt = d.now().Add(ownedPendingRetry)
		}
	}
}

// foldedIntoOwned reports whether the hook session has no row of its own: its run
// has one, or the run is over and only its shell is left.
func (d *Daemon) foldedIntoOwned(key string, sess *frontend.SessionState) bool {
	e := d.owned.runs[d.owned.links[key]]
	return e != nil && (e.published || e.keptShell) && sess.TmuxPane == ""
}

// ownedOutcome is the run's status with the facts Core and hooks cannot know. A
// supervisor waiting for a human on this very pull request outranks a finished
// turn; dispatch's escalated entries name no repository, so they prove nothing.
func (d *Daemon) ownedOutcome(e *ownedEntry) ownedStatus {
	if e.status != ownedTurnComplete && e.status != ownedUnknown {
		return e.status
	}
	switch e.run.Workflow {
	case refinerun.WorkflowCIRepair, refinerun.WorkflowMergeRepair, refinerun.WorkflowBabysitReview:
		held := babysitHoldName(e.run.Repository, fmt.Sprint(e.run.Issue))
		if slices.ContainsFunc(d.babysitAttention, func(w watch.WindowState) bool { return strings.EqualFold(w.WindowName, held) }) {
			return ownedEscalated
		}
	}
	if e.status == ownedTurnComplete && e.run.WorkflowComplete {
		return ownedWorkflowComplete
	}
	return e.status
}

// rowStatus is the WindowState.Status of the run's row. Dispatch reads a
// "stopped" row as a dead worker, so a client that was seen interrupted while
// its terminal was live, and has not finished, reads unknown instead: it may
// still sit at its prompt. A run interrupted by its terminal's end stays
// "stopped", so a crashed worker is recovered.
func (e *ownedEntry) rowStatus(status ownedStatus) string {
	if status == ownedInterrupted && e.live == ownedInterrupted && !e.finished {
		return ownedUnknown.window()
	}
	return status.window()
}

// ownedWindow is the run's row, with its hook session's details folded in. It
// carries no launch ID, handle, host path or plain repository name: the broadcast
// socket is mounted into sandboxes. HerdrTerminal lets a display pair the row
// with its Core terminal instead of counting both.
func (d *Daemon) ownedWindow(e *ownedEntry, status ownedStatus) watch.WindowState {
	w := watch.WindowState{
		WindowName: e.run.TerminalName, Status: e.rowStatus(status), Agent: e.agent, HerdrTerminal: e.run.Address,
		HerdrFinished: e.finished,
		Owned:         watch.OwnedHerdr, OwnedStatus: status.String(), Workflow: e.run.Workflow, RepoKey: herdr.RepoKey(e.run.Repository),
	}
	if sess := d.ownedSession(e); sess != nil {
		w.TaskName = sess.TaskName
		w.ModelSwitches = append([]watch.ModelSwitch(nil), sess.ModelSwitches...)
		w.ModelSwitchesMore = sess.ModelSwitchesMore
		w.NativeMeasurement = sess.NativeMeasurement
		w.Model = reportedModel(sess)
	}
	return w
}

// reportedModel is the model the main agent last switched to, or "" when none was
// reported, it was invalid, or a later switch past the cap was not kept.
func reportedModel(sess *frontend.SessionState) string {
	if sess.ModelSwitchesMore > 0 {
		return ""
	}
	for _, sw := range slices.Backward(sess.ModelSwitches) {
		if !sw.Subagent {
			if sw.ToModel == modelswitch.InvalidModel {
				return ""
			}
			return sw.ToModel
		}
	}
	return ""
}
