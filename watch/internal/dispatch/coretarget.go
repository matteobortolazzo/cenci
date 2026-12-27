package dispatch

// The Herdr Core launch path (#2140, part of #1677): dispatch starts one worker on
// Core under the slot and quota unit it has already reserved, and settles both for
// every launch result. The result is taken from what the run store saw, never from
// error text (watch/docs/dispatch-reconcile.md).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// coreDispatch is the switch of the Core launch path. Only tests set it: with it
// off, every dispatch launch is on tmux and none of the Core options below is
// added. #1681 replaces it with the configured-mode rule and deletes it.
var coreDispatch bool

var (
	// coreRunFn is the Core launch seam, the sibling of runFn.
	coreRunFn = run.RunResult
	// coreStoreFn is the run store a Core launch reserves in.
	coreStoreFn = func() run.RunStore { return refinerun.New(refinerun.Dir(), refinerun.Options{}) }
)

// errCoreLaunchUnknown reports a launch whose result is unknown. The pass logged
// the recovery, and RunLoop keeps ticking: the launching process's liveness is
// what holds the slot, so it must not exit over it.
var errCoreLaunchUnknown = errors.New("dispatch: a Herdr Core launch has an unknown result; see the logged recovery")

// coreOutcome is what a Core launch came to. The zero value is coreUnknown, so an
// outcome nothing set keeps the slot.
type coreOutcome int

const (
	// coreUnknown: a terminal may exist. The slot and unit are kept.
	coreUnknown coreOutcome = iota
	// coreStarted: the run is confirmed.
	coreStarted
	// coreReturned: nothing was spawned, and the slot and unit were given back.
	coreReturned
)

// coreTerminalName is the repository-scoped Core terminal name of t's run, the one
// both the ledger entry and `cenci run` give it.
func coreTerminalName(t Ticket) string {
	return refinerun.Key{Repo: t.Repo, Issue: t.Number, Workflow: refinerun.WorkflowImplement}.TerminalName()
}

// coreLaunchStore watches one launch through the run store. It writes the launch
// mark between a fresh reservation and the spawn, and it holds back the record's
// release until the launch has returned: run releases after every non-zero
// herdr-core exit, which does not prove that nothing runs, because a program
// survives a killed Core server.
type coreLaunchStore struct {
	run.RunStore
	mark func() error

	// marked is a fresh reservation whose launch mark is written: only then may
	// anything be spawned.
	marked, markFailed, confirmed bool
	handle                        string
	// release is the held-back Release, nil when the launch asked for none.
	release func() error
}

func (s *coreLaunchStore) Reserve(ctx context.Context, k refinerun.Key, l refinerun.Launch) (refinerun.Result, error) {
	res, err := s.RunStore.Reserve(ctx, k, l)
	if err != nil || res.State != refinerun.Fresh {
		return res, err
	}
	if err := s.mark(); err != nil {
		// Nothing has been spawned yet: refuse, and give the record back once
		// the launch has returned.
		s.markFailed = true
		return refinerun.Result{}, errors.Join(err, s.Release(k, l.LaunchID, res.Record.Generation))
	}
	s.marked, s.handle = true, refinerun.HandleOf(res.Record.Generation)
	return res, nil
}

func (s *coreLaunchStore) Confirm(k refinerun.Key, launchID, generation string, p refinerun.Placement) error {
	err := s.RunStore.Confirm(k, launchID, generation, p)
	s.confirmed = err == nil
	return err
}

func (s *coreLaunchStore) Release(k refinerun.Key, launchID, generation string) error {
	s.release = func() error { return s.RunStore.Release(k, launchID, generation) }
	return nil
}

// notStarted reports whether err is herdr-core failing to start at all.
func notStarted(err error) bool {
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && pathErr.Op == "fork/exec"
}

// launchCore launches d on Herdr Core under permit and settles the permit and the
// run record. opts is the launch as tmux would get it; the Core options are added
// here.
//
//   - A confirmed run record is a started run, whatever a later step returned.
//   - A launch that never reserved, that asked for its release without an error,
//     or whose herdr-core never started spawned nothing: everything goes back.
//   - Anything else is unknown: the slot, the unit and the record are kept.
func (a *admitter) launchCore(opts run.Opts, d Decision, permit *capacity.Permit, ctrl run.Controller) coreOutcome {
	number := d.Ticket.Number
	// An empty reservation would launch a run no ledger entry accounts for.
	if permit == nil || permit.HolderID == "" {
		logf(a.out, "dispatch: #%d not launched on Herdr Core: the capacity reservation has no holder ID\n", number)
		a.release(permit, number)
		return coreReturned
	}
	store := &coreLaunchStore{RunStore: coreStoreFn(), mark: func() error { return a.ledger.MarkLaunch(*permit) }}
	opts.Backend = "herdr"
	opts.Reservation = permit.HolderID
	opts.Repo = d.Ticket.Repo
	// No caller app space: reading it contacts Core, a dry run included. It
	// returns not-found, because any returned text would become a label.
	opts.HerdrSpace = func(string) (string, bool) { return "", false }
	opts.Refine = run.RefineSeams{Store: store, Ledger: a.ledger}
	// Core's stderr is not a stable contract: dispatch logs its own fixed reasons.
	opts.Out, opts.Warn = io.Discard, io.Discard

	res, err := coreRunFn(opts, ctrl)

	// A nil error with an untracked result would mean a launch no record holds.
	untracked := err == nil && !res.Tracked
	spawnedNothing := !untracked &&
		(!store.marked || (store.release != nil && (err == nil || notStarted(err))))
	switch {
	case store.confirmed:
		a.confirmCore(permit, d, store.handle)
		if err != nil {
			logf(a.out, "dispatch: #%d launched on Herdr Core, but a later launch step failed\n", number)
		}
		return coreStarted
	case spawnedNothing:
		if store.release != nil && store.release() != nil {
			logf(a.out, "dispatch: #%d the run record could not be released; check cenci runs ls\n", number)
		}
		logf(a.out, "dispatch: #%d not launched on Herdr Core: %s; its slot is returned\n", number, coreRefusal(res, err, store.markFailed))
		a.release(permit, number)
		return coreReturned
	}
	// Confirm refuses a quota unit with no mark, which an untracked launch never got.
	marked := store.marked
	if !marked {
		err := a.ledger.MarkLaunch(*permit)
		if marked = err == nil; !marked {
			logf(a.out, "dispatch: #%d the launch mark could not be written for the unknown launch\n", number)
		}
	}
	// An unmarked entry is not settled: its holder stays in inFlight, so
	// settleOwnReservations cannot release it as never launched while this
	// process lives.
	if marked {
		a.confirmCore(permit, d, "")
	}
	logf(a.out, "dispatch: #%d the Herdr Core launch result is unknown, so its slot is kept. Cause: %s. Find the terminal %q by name in `herdr-core ls`; once it has finished, run `herdr-core rm <address>`; then restart the process that launched it (`cenci daemon restart` for the daemon). If no terminal is listed, first check that no process of the run is alive, then restart.\n", number, unknownCause(res, err, store.release != nil), coreTerminalName(d.Ticket))
	return coreUnknown
}

// unknownCause is the fixed cause of a launch whose result is unknown. Like
// coreRefusal it never echoes err. releaseAsked is that the launch asked for its
// record back, which it does after any non-zero herdr-core exit.
func unknownCause(res run.RemoteResult, err error, releaseAsked bool) string {
	var exitErr *exec.ExitError
	switch {
	case errors.Is(err, run.ErrWindowSpawned):
		return "the run record could not be confirmed"
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		return fmt.Sprintf("herdr-core exited with status %d", exitErr.ExitCode())
	case errors.As(err, &exitErr), errors.Is(err, exec.ErrWaitDelay):
		return "herdr-core timed out or was ended by a signal"
	case err == nil && res.Reason != "":
		return res.Reason
	case err != nil && releaseAsked:
		// A refusal over a live terminal of the same name drops the status.
		return "herdr-core exited with a non-zero status"
	}
	return "the launch receipt was invalid or unrecognized"
}

// coreMissing reports herdr-core not being on PATH. The name is checked because
// the launch looks up the agent's launcher too.
func coreMissing(err error) bool {
	var lookErr *exec.Error
	return errors.As(err, &lookErr) && lookErr.Name == "herdr-core" && errors.Is(err, exec.ErrNotFound)
}

// coreRefusal is the fixed reason of a launch that spawned nothing. res.Reason is
// itself one of internal/run's and refinerun's fixed, path-free strings; err is
// never echoed, because it can name a path.
func coreRefusal(res run.RemoteResult, err error, markFailed bool) string {
	switch {
	case markFailed:
		return "the launch mark could not be written"
	case errors.Is(err, run.ErrReservationUnsupported):
		return "this launch cannot be tracked on Herdr Core"
	case notStarted(err):
		return "herdr-core could not be started"
	case coreMissing(err):
		return "herdr-core is not on PATH"
	case err != nil:
		return "the launch failed before herdr-core was started"
	case res.State == run.StateActive:
		return "another run of this ticket is already active"
	case res.State == run.StateStarting:
		return "another run of this ticket is starting"
	case res.Reason != "":
		return res.Reason
	}
	return "the launch was refused before herdr-core was started"
}
