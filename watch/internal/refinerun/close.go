package refinerun

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Closing the Herdr runs of a number (#1744): ClosePlan matches and previews
// them, read-only, and Close (or ForceClose) stops one through Stop and proves
// its exit. None of them deletes or rewrites a record, and every kill is Stop's.

// The exit-proof poll of Close, variables so tests stay fast.
var (
	closeProofTimeout  = 10 * time.Second
	closeProofInterval = 200 * time.Millisecond
)

// Fixed reasons of a close; the classifier's and Stop's own are used as they are
// for everything they judge.
const (
	reasonClosePlanned         = "the run's terminal is verified and can be stopped"
	reasonCloseEnded           = "the run had already ended"
	reasonCloseStopped         = "the run's terminal was stopped and its exit is proven"
	reasonCloseUnproven        = "the run's terminal was killed but its exit was not proven in time"
	reasonCloseStoreUnreadable = "a record in the store cannot be read, so no run can be stopped"
	reasonCloseLegacy          = "the run was recorded by an older release and its launch processes are not proven gone"
	reasonCloseEndedUnprobed   = "the run had already ended, but its recorded terminal may still be listed"
	reasonCloseNoGuard         = "the close has no guard, so nothing was stopped"
	ReasonCloseNotIdle         = "the run's Herdr terminal does not report done, idle or error, so nothing was stopped"
)

// CloseOutcome is what a close did, or would do, with a run. The zero value is
// CloseUnverified, so a result nothing set claims nothing.
type CloseOutcome int

const (
	// CloseUnverified: the run's identity or exit is not proven; it may be running.
	CloseUnverified CloseOutcome = iota
	// CloseClosed: the exit is proven (Ended), or, in a preview, the run is
	// verified and would be stopped.
	CloseClosed
	// CloseRetained: the run is left open on purpose: it is still starting, its
	// terminal does not report done, idle or error, or its terminal is a kept
	// shell.
	CloseRetained
)

// String returns a fixed name; any value outside the set reads as "unverified".
func (o CloseOutcome) String() string {
	switch o {
	case CloseClosed:
		return "closed"
	case CloseRetained:
		return "retained"
	}
	return "unverified"
}

// CloseQuery selects runs: those of Number, or, when Number is zero, those whose
// recorded terminal name is exactly Name. Repo is `owner/name`, matched without
// case; empty matches every repository.
type CloseQuery struct {
	Repo   string
	Number int
	Name   string
}

// CloseResult is one run's outcome with a fixed, path-free reason.
type CloseResult struct {
	Outcome CloseOutcome
	Reason  string
	// Ended: the exit is proven.
	Ended bool
	// Listed: the run has ended and Core still lists its terminal as finished.
	Listed bool
	// KeptShell: the terminal is live but is not running the run.
	KeptShell bool
	// OtherProcess: a kept shell that runs another process than the recorded one.
	// Without it the run may still be starting.
	OtherProcess bool
	// MayBeListed: an ended run of an older release whose terminal Core does not
	// report absent.
	MayBeListed bool
}

// Guard is a caller's last check before Close kills, run after the classifier's
// slow probes. A nil result allows the kill; any other refuses it and is what
// Close answers. Close requires one: with a nil Guard it stops nothing.
type Guard func() *CloseResult

// CloseRun is one matching Herdr run as ClosePlan found it. It carries no
// generation, launch ID or container.
type CloseRun struct {
	// Handle is what Close and Stop take; empty for an older release's record,
	// which Stop refuses, and for one that could not be read or changed while it
	// was checked. Stop also refuses it, for now, while CloseSet.Unreadable or
	// while Address is empty.
	Handle   string
	Repo     string
	Number   int
	Workflow string
	// Subject is SubjectIssue or SubjectPR: what Number names.
	Subject string
	// Name and Address are the recorded terminal; Address is empty for a
	// reservation and for a record that could not be read.
	Name    string
	Address string
	// CloseResult is the planned outcome. A CloseClosed run that has not Ended is
	// the one to pass to Close.
	CloseResult
}

// CloseSet is ClosePlan's answer.
type CloseSet struct {
	// Runs holds every matching run, ended ones included, so a caller can tell an
	// ended run from one with no record.
	Runs []CloseRun
	// Unreadable: some record in the store cannot be read, so Runs may not be
	// every run and Stop refuses every handle.
	Unreadable bool
}

// ClosePlan previews a close of the Herdr runs q selects. It is read-only: it
// stops nothing, never deletes or rewrites a record and creates no store. Tmux
// records are left out. A query with neither a number nor a name is ErrInvalid,
// and a store that cannot be listed is its typed error.
//
// A matching record that cannot be read is an unverified run under its bare run
// name, found by the file name of each workflow's key, so it needs q.Repo.
func (s *Store) ClosePlan(ctx context.Context, q CloseQuery) (CloseSet, error) {
	if q.Number < 0 || (q.Number == 0 && q.Name == "") {
		return CloseSet{}, ErrInvalid
	}
	recs, unreadable, err := s.scanStore()
	if errors.Is(err, errAbsentStore) {
		return CloseSet{}, nil
	}
	if err != nil {
		return CloseSet{}, err
	}
	set := CloseSet{Unreadable: len(unreadable) > 0}
	for _, nr := range recs {
		if q.matches(nr.rec) {
			set.Runs = append(set.Runs, s.plannedRun(ctx, nr, set.Unreadable))
		}
	}
	if set.Unreadable {
		runs, err := s.unreadableRuns(q.keys())
		if err != nil {
			return CloseSet{}, err
		}
		set.Runs = append(set.Runs, runs...)
	}
	return set, nil
}

// Close stops the run handle names through Stop, which asks guard and then
// re-verifies the run right before the kill. That last read also requires the
// terminal to report done, idle or error with no helper busy (ReasonCloseNotIdle
// otherwise), because the status a guard reads can lag Core. Unlike StopIdle it
// takes error: a person asked to close, and the last turn has ended. A nil guard
// stops nothing and is CloseUnverified: a caller that forgets it never kills.
//
// It reports CloseClosed only once the exit is proven. The proof runs on its own
// deadline, because a launch kill can use up the caller's context. A run Stop did
// not stop is closed when it has already ended, retained when that read refuses
// it, it is still starting or it is a kept shell, and unverified with Stop's
// reason otherwise.
func (s *Store) Close(ctx context.Context, handle string, guard Guard) CloseResult {
	if guard == nil {
		return CloseResult{Outcome: CloseUnverified, Reason: reasonCloseNoGuard}
	}
	var held *CloseResult
	// The error is the reason's own fixed text, and the outcome says the rest.
	refuse := refuseNotIdle(ReasonCloseNotIdle, "done", "idle", "error")
	stop, _ := s.stop(ctx, handle, refuse, func() bool { held = guard(); return held == nil })
	if held != nil {
		return *held
	}
	if stop.Reason == ReasonCloseNotIdle {
		return CloseResult{Outcome: CloseRetained, Reason: stop.Reason}
	}
	return s.closeResult(ctx, handle, stop)
}

// ForceClose is Close for a person who asked to end the run whatever it is doing:
// it asks no guard and does not read what the terminal reports, so it can kill a
// working agent. Stop's identity checks and the exit proof still apply.
func (s *Store) ForceClose(ctx context.Context, handle string) CloseResult {
	stop, _ := s.stop(ctx, handle, nil, nil)
	return s.closeResult(ctx, handle, stop)
}

// closeResult is what Stop's answer for handle means for a close.
func (s *Store) closeResult(ctx context.Context, handle string, stop StopResult) CloseResult {
	proofCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeProofTimeout)
	defer cancel()
	if stop.Outcome == OutcomeStopped {
		return s.proveExit(proofCtx, handle)
	}
	// A failed inspection is an Unknown entry, which reads as unverified.
	e, _ := s.Inspect(proofCtx, handle)
	res := closeResultOf(e.Result)
	if res.Ended || res.Outcome == CloseRetained {
		return res
	}
	return CloseResult{Outcome: CloseUnverified, Reason: stop.Reason}
}

// proveExit polls the run until it is proven exited or ctx ends.
func (s *Store) proveExit(ctx context.Context, handle string) CloseResult {
	for {
		// A failed inspection proves nothing; the next poll asks again.
		e, _ := s.Inspect(ctx, handle)
		if e.Result.State == Exited {
			res := closeResultOf(e.Result)
			res.Reason = reasonCloseStopped
			return res
		}
		select {
		case <-ctx.Done():
			return CloseResult{Outcome: CloseUnverified, Reason: reasonCloseUnproven}
		case <-time.After(closeProofInterval):
		}
	}
}

// closeResultOf is what a classification means for a close. CloseClosed without
// Ended is a verified run that is still to be stopped.
func closeResultOf(res Result) CloseResult {
	switch {
	case res.State == Exited:
		return CloseResult{Outcome: CloseClosed, Reason: reasonCloseEnded, Ended: true, Listed: res.EndedListed()}
	case res.State == Starting:
		return CloseResult{Outcome: CloseRetained, Reason: res.Reason}
	case res.KeptShell():
		return CloseResult{Outcome: CloseRetained, Reason: res.Reason, KeptShell: true, OtherProcess: res.Reason == reasonOtherProcess}
	case res.Verdict == VerdictVerified:
		return CloseResult{Outcome: CloseClosed, Reason: reasonClosePlanned}
	}
	return CloseResult{Outcome: CloseUnverified, Reason: res.Reason}
}

func (q CloseQuery) matches(rec Record) bool {
	if rec.Backend != BackendHerdr || (q.Repo != "" && !strings.EqualFold(rec.Repo, q.Repo)) {
		return false
	}
	if q.Number > 0 {
		return rec.Issue == q.Number
	}
	return rec.Name == q.Name
}

// keys are the keys a run q selects can be recorded under: none without a
// repository, because a record's file name is a hash that includes it. A name
// selects only the keys it names.
func (q CloseQuery) keys() []Key {
	if q.Repo == "" {
		return nil
	}
	number := q.Number
	if number == 0 {
		prefix, _, _ := strings.Cut(q.Name, "-")
		// A name with no leading number names no key: prepare refuses zero.
		number, _ = strconv.Atoi(prefix)
	}
	var keys []Key
	for _, workflow := range []string{WorkflowRefine, WorkflowImplement, WorkflowCIRepair, WorkflowMergeRepair, WorkflowBabysitReview} {
		k := Key{Repo: strings.ToLower(q.Repo), Issue: number, Workflow: workflow}
		if q.Number > 0 || q.Name == k.runName() || q.Name == k.TerminalName() {
			keys = append(keys, k)
		}
	}
	return keys
}

// unreadableRuns is one unverified run per key whose record file exists and
// cannot be read.
func (s *Store) unreadableRuns(keys []Key) ([]CloseRun, error) {
	var runs []CloseRun
	err := s.store.WithLock(func() error {
		for _, key := range keys {
			k, name, err := s.prepare(key)
			if err != nil {
				continue
			}
			if _, _, err := s.read(name, k); err != nil {
				runs = append(runs, CloseRun{
					Repo: k.Repo, Number: k.Issue, Workflow: k.Workflow, Subject: k.Subject(), Name: k.runName(),
					CloseResult: CloseResult{Outcome: CloseUnverified, Reason: mapErr(err).Error()},
				})
			}
		}
		return nil
	})
	return runs, mapErr(err)
}

// plannedRun classifies one matching record. Its identity fields come from the
// scanned record, so a run that changes while it is checked is still named.
func (s *Store) plannedRun(ctx context.Context, nr namedRecord, storeUnreadable bool) CloseRun {
	rec := nr.rec
	run := CloseRun{
		Repo: rec.Repo, Number: rec.Issue, Workflow: rec.Workflow,
		Subject: Key{Workflow: rec.Workflow}.Subject(), Name: rec.Name, Address: rec.Address,
	}
	if rec.Schema != schemaVersion {
		// No handle: Stop refuses an older release's record, so it is not one a
		// caller can act on.
		run.CloseResult = s.legacyCloseResult(ctx, rec)
		return run
	}
	// A failed re-check is an Unknown entry, which reads as unverified.
	e, _ := s.entryOf(ctx, nr)
	run.Handle = e.Handle
	run.CloseResult = closeResultOf(e.Result)
	if storeUnreadable && run.Outcome == CloseClosed && !run.Ended {
		// Stop refuses every handle while a record is unreadable, so this run is
		// not one to Close.
		run.CloseResult = CloseResult{Outcome: CloseUnverified, Reason: reasonCloseStoreUnreadable}
	}
	return run
}

// legacyCloseResult judges a schema 1 or 2 record, which is never stopped: it
// has ended only when its launch processes are proven gone. A reservation
// records no container, so it proves nothing. An ended run's terminal is probed,
// so the run is called gone only when Core says it is absent.
func (s *Store) legacyCloseResult(ctx context.Context, rec Record) CloseResult {
	if rec.Status != StatusConfirmed || s.launchAlive(ctx, rec) != no {
		return CloseResult{Outcome: CloseUnverified, Reason: reasonCloseLegacy}
	}
	if s.seams.Herdr(ctx, rec.Address) != herdr.Absent {
		return CloseResult{Outcome: CloseClosed, Reason: reasonCloseEndedUnprobed, Ended: true, MayBeListed: true}
	}
	return CloseResult{Outcome: CloseClosed, Reason: reasonCloseEnded, Ended: true}
}
