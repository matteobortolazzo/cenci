// Package closecmd implements `cenci close`: resolving a ticket number
// or window name to the exact tmux windows the daemon's registry knows
// about, and killing the non-busy ones (Run), and to the Herdr runs the
// launch records hold, stopping the finished ones (CloseRuns, #1744). The
// daemon-owned snapshot is the single source of truth for session/window
// location, so this package never re-derives a tmux target itself the way
// lazyboards' own cleanup config used to (a bare window name only resolves
// within the caller's own tmux session — see ticket #314).
package closecmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Action describes what Run decided to do about one matched window.
type Action string

const (
	ActionClosed         Action = "closed"          // window was killed
	ActionWouldClose     Action = "would-close"     // --dry-run: window would be killed
	ActionSkippedBusy    Action = "skipped-busy"    // running/need-input and --force not set
	ActionSkippedBabysit Action = "skipped-babysit" // a live babysit supervisor still owns the ticket's PR (#787)
)

// Decision records the outcome for one matched window.
type Decision struct {
	Window watch.WindowState
	Action Action
	// Reason carries the guard's human-readable explanation for an
	// ActionSkippedBabysit decision (e.g. "babysit supervising PR #790, CI
	// not green"). Empty for every other action, whose rendering is derived
	// from Window alone (#787).
	Reason string
}

// windowKiller is the minimal seam Run needs to kill a tmux window.
// Production wiring is (*tmux.ExecClient).KillWindow. Kept as a small
// consumer-defined interface rather than growing tmux.Client, mirroring the
// launcher-facing-method precedent documented on tmux.ExecClient.
type windowKiller interface {
	KillWindow(socket, target string) error
}

// Opts holds the resolved options for one close invocation.
type Opts struct {
	// Target is the ticket number or exact window name to match.
	Target string
	// Force closes windows even if their status is running/need-input.
	Force bool
	// DryRun reports decisions without killing any window.
	DryRun bool
	// SocketPath is the cenci broadcast socket to read a snapshot from.
	SocketPath string
	// ReadSnapshot performs a one-shot daemon snapshot read. Production:
	// dispatch.ReadSnapshot. Injected so tests can simulate daemon-down /
	// daemon-up without a real socket.
	ReadSnapshot func(socketPath string) (*watch.StateSnapshot, error)
	// Killer kills a resolved tmux window target. Production:
	// (*tmux.ExecClient).KillWindow.
	Killer windowKiller
	// Register, if non-nil, registers a busy-skipped window with the daemon
	// as pending-close so the daemon retries the close itself at the
	// session's SessionEnd (#522). Production: a closure wrapping
	// ipc.SendPendingClose against ipc.DefaultEventSocketPath(). Called only
	// for busy-skip decisions and never under --dry-run/--force. Best-effort:
	// a Register error never fails Run or changes rendered decisions, since
	// the snapshot read already succeeded.
	Register func(watch.WindowState) error
	// Guard, if non-nil, reports whether a window's ticket is still owned by
	// a live `cenci babysit` supervisor whose PR has not gone green, plus a
	// reason for the skip line (#787). Production: a closure over
	// babysit.BlocksClose bound to the caller's repo root. Injected like
	// ReadSnapshot/Killer/Register so this package's tests stay
	// filesystem-free. It is consulted only for windows whose name carries a
	// ticket number and never under --force; it must fail open (report
	// false) on any error except a refused babysit state file (#1985), which
	// babysit.BlocksClose holds with a path-free reason, and must make no
	// network calls — lazyboards runs `cenci close` on every board refresh.
	Guard func(ticket string) (bool, string)
	// KillProcesses, if non-nil, kills the process tree behind a resolved
	// window target (the stable pane ID) on the tmux server at socket (the
	// window's recorded socket; empty: the ambient server) before KillWindow
	// runs (#1253, #1430). Production: a closure over windowproc.Killer. It runs
	// only for windows about to be closed -- never for --dry-run, busy or
	// babysit-skipped windows -- and its error is collected but never stops
	// KillWindow: a failed process kill must not strand the window.
	KillProcesses func(socket, target string) error
}

// ErrNoSnapshot: the daemon snapshot could not be read, so nothing was closed.
var ErrNoSnapshot = errors.New("reading cenci snapshot")

// Run reads a one-shot snapshot from the daemon, matches Target against the
// window registry, and closes every non-busy match (or every match, with
// Force). A daemon read failure is a hard fail-safe: Run returns before any
// matching or killing happens, so a stopped or unreachable daemon results in
// zero tmux calls. Individual kill failures are collected rather than
// aborting the rest of the matches (mirrors the per-repo best-effort
// collection in internal/dispatch/collect.go's CollectTickets). For each
// window it closes, Run first kills the window's process tree through
// Opts.KillProcesses (#1253); a failure there is collected and the window is
// still killed. Both calls target the window's recorded tmux socket
// (WindowState.Socket, #1430), so a kill never reaches a same-numbered pane on
// another tmux server; an empty socket is the ambient server.
func Run(opts Opts) ([]Decision, error) {
	snap, err := opts.ReadSnapshot(opts.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoSnapshot, err)
	}

	matches := matchWindows(opts.Target, snap)

	var decisions []Decision
	var errs []error
	for _, w := range matches {
		if !sandbox.ValidPaneID(w.PaneID) {
			errs = append(errs, fmt.Errorf("refusing to close %s (%s:%s): missing or invalid stable pane identity %q; restart the daemon and retry with a fresh snapshot", w.WindowName, w.Session, w.WindowIndex, w.PaneID))
			continue
		}
		// Status values are compared against detect.Status.String() output,
		// never a literal copied from a doc comment: pkg/watch's WindowState
		// doc comment still (incorrectly) says "need_input", but the daemon
		// actually serializes detect.StatusNeedInput.String(), which is
		// hyphenated "need-input".
		busy := w.Status == detect.StatusRunning.String() || w.Status == detect.StatusNeedInput.String()
		if busy && !opts.Force {
			decisions = append(decisions, Decision{Window: w, Action: ActionSkippedBusy})
			// Registration is best-effort and only meaningful outside
			// --dry-run (a dry run never records daemon-side state) and
			// never reached under --force (handled above by the busy
			// guard). A failed registration must not fail Run — the
			// snapshot read already succeeded and rendered decisions must
			// stand regardless (#522).
			if !opts.DryRun && opts.Register != nil {
				_ = opts.Register(w)
			}
			continue
		}
		// A window whose agent has already gone idle can still be the
		// working window of a PR `cenci babysit` is supervising — Phase 9
		// arms the supervisor as its last act, so the session ends while CI
		// is still running (#787). Unlike a busy skip this registers no
		// pending-close: the guard is tied to the PR's lifetime, not the
		// session's, and the daemon re-checks the guard on its own deferred
		// closes.
		if opts.Guard != nil && !opts.Force {
			if ticket := detect.TicketFromWindowName(w.WindowName); ticket != "" {
				if blocked, reason := opts.Guard(ticket); blocked {
					decisions = append(decisions, Decision{Window: w, Action: ActionSkippedBabysit, Reason: reason})
					continue
				}
			}
		}
		if opts.DryRun {
			decisions = append(decisions, Decision{Window: w, Action: ActionWouldClose})
			continue
		}
		// Retain the selected identity across process shutdown: indexes can
		// shift or be reused while the process killer waits for exit.
		target := w.PaneID
		if opts.KillProcesses != nil {
			if perr := opts.KillProcesses(w.Socket, target); perr != nil {
				errs = append(errs, fmt.Errorf("killing processes of %s (%s): %w", w.WindowName, target, perr))
			}
		}
		// A window that closed itself between the snapshot and now (its agent
		// exited) is closed, not a failure; any other kill-window error is still
		// reported.
		if kerr := opts.Killer.KillWindow(w.Socket, target); kerr != nil && !errors.Is(kerr, tmux.ErrWindowGone) {
			errs = append(errs, fmt.Errorf("killing %s (%s): %w", w.WindowName, target, kerr))
			continue
		}
		decisions = append(decisions, Decision{Window: w, Action: ActionClosed})
	}
	return decisions, errors.Join(errs...)
}

// matchWindows returns every tmux window in snap whose name matches target. A
// published owned Herdr run is not a window, so it is left to CloseRuns.
func matchWindows(target string, snap *watch.StateSnapshot) []watch.WindowState {
	if snap == nil {
		return nil
	}
	var out []watch.WindowState
	for _, w := range snap.Windows {
		if !w.IsOwnedRun() && nameMatches(target, w.WindowName) {
			out = append(out, w)
		}
	}
	return out
}

// nameMatches reports whether name matches target. A numeric target matches
// names exactly the number or prefixed "<number>-" (the "<ticket>-<skill>"
// naming convention; see pkg/watch.WindowState's WindowName doc). The prefix
// check requires the separating hyphen so "42" never matches "420-x"
// (generalizes matchingWindow in internal/dispatch/reconcile.go, which returns
// only the first match, to return every match). A non-numeric target matches
// that exact name.
func nameMatches(target, name string) bool {
	if n, err := strconv.Atoi(target); err == nil {
		prefix := strconv.Itoa(n)
		return name == prefix || strings.HasPrefix(name, prefix+"-")
	}
	return name == target
}

// -- Herdr runs (#1744) --------------------------------------------------------

// Fixed reasons of CloseRuns. None carries a path or a value read from the
// snapshot or a state file.
const (
	reasonOutsideRepo     = "not run inside a GitHub repository, so the run is not stopped"
	reasonWorking         = "the run is working or has background tasks running"
	reasonWaiting         = "the run is waiting for input"
	reasonEscalated       = "the run is escalated and needs a person"
	reasonStatusUnknown   = "the run's status is unknown"
	reasonNoRow           = "the daemon publishes no status for the run"
	reasonSnapshotLost    = "the daemon cannot be read, so the run is not stopped"
	reasonBabysitUnknown  = "the babysit state cannot be read; cenci babysit list shows it"
	reasonUnrecordedInRow = "the daemon publishes this run but no readable record holds it"
	reasonOutsideUnread   = "not run inside a GitHub repository and a record in the store cannot be read, so a run may be open"
)

// ErrNoGuard: CloseRuns was given no way to apply one of its guards, so nothing
// was stopped.
var ErrNoGuard = errors.New("closing Herdr runs: a guard is missing, so nothing is stopped")

// RunStore is the part of *refinerun.Store that CloseRuns uses.
type RunStore interface {
	ClosePlan(ctx context.Context, q refinerun.CloseQuery) (refinerun.CloseSet, error)
	Close(ctx context.Context, handle string, guard refinerun.Guard) refinerun.CloseResult
	ForceClose(ctx context.Context, handle string) refinerun.CloseResult
}

// RunOpts holds the resolved options for closing the Herdr runs of one target.
type RunOpts struct {
	// Target is the ticket number or exact terminal name to match.
	Target string
	// Repo is the current checkout's `owner/name`. Empty means outside one,
	// where no run is stopped.
	Repo string
	// Force overrides the status and babysit guards, never an identity check: a
	// working run is stopped too.
	Force bool
	// DryRun reports the planned outcomes and stops nothing.
	DryRun bool
	// SocketPath and ReadSnapshot are those of Opts. ReadSnapshot is required.
	SocketPath   string
	ReadSnapshot func(socketPath string) (*watch.StateSnapshot, error)
	Store        RunStore
	// Babysit reports whether a babysit supervisor holds the run open, with a
	// path-free reason. An error means that cannot be told. Required unless Force.
	// Production: BabysitHold.
	Babysit func(run refinerun.CloseRun) (bool, string, error)
	// Timeout, when positive, bounds each stop.
	Timeout time.Duration
}

// RunDecision is one matching run with its final outcome, or its planned one
// under DryRun.
type RunDecision struct {
	refinerun.CloseRun
	// Forceable: a guard or the idle check, which Force overrides, held the run
	// open.
	Forceable bool
	// StoreUnreadable: some record cannot be read, so the store refuses to stop
	// any handle until it can.
	StoreUnreadable bool
}

// CloseRuns stops the Herdr runs of opts.Target and reports one decision per
// run. A run is stopped only when the store verifies it, the daemon publishes a
// finished status for it, no babysit supervisor holds it (both checked before the
// stop and again by the store right before its kill) and Core reports its terminal
// done, idle or error. Force skips all of these but the verification, so it can
// end a working agent. An ended run whose terminal
// is gone gets no decision. A published run with no readable record is
// unverified. Outside a repository, where no key can be named, an unreadable
// record gets one unverified decision with no identity when the target starts
// with a number, as every run name does. A first snapshot read that fails is
// ErrNoSnapshot with nothing done; a later one is returned beside the decisions.
// A missing guard (see RunOpts) is ErrNoGuard with nothing done.
func CloseRuns(ctx context.Context, opts RunOpts) ([]RunDecision, error) {
	if opts.Target == "" {
		return nil, nil
	}
	if opts.ReadSnapshot == nil || !opts.Force && opts.Babysit == nil {
		return nil, ErrNoGuard
	}
	// Read before the store: a run's record is written before its row is
	// published, so a row read first can never be ahead of its record.
	snap, err := opts.ReadSnapshot(opts.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoSnapshot, err)
	}
	q := refinerun.CloseQuery{Repo: opts.Repo, Name: opts.Target}
	if n, err := strconv.Atoi(opts.Target); err == nil && n > 0 {
		q = refinerun.CloseQuery{Repo: opts.Repo, Number: n}
	}
	set, err := opts.Store.ClosePlan(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("reading the Herdr runs: %w", err)
	}
	var (
		out  []RunDecision
		errs []error
	)
	for _, run := range set.Runs {
		if run.Ended && !run.Listed && !run.MayBeListed {
			continue
		}
		d, err := closeRun(ctx, opts, run)
		out = append(out, d)
		errs = append(errs, err)
	}
	out = append(out, unrecordedRuns(opts, snap, set)...)
	// Inside a repository ClosePlan names the unreadable records of the target.
	if opts.Repo == "" && set.Unreadable && leadingNumber(opts.Target) {
		out = append(out, RunDecision{CloseRun: refinerun.CloseRun{
			CloseResult: refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: reasonOutsideUnread},
		}})
	}
	for i := range out {
		out[i].StoreUnreadable = set.Unreadable
	}
	return out, errors.Join(errs...)
}

// leadingNumber reports whether target starts with a number.
func leadingNumber(target string) bool {
	prefix, _, _ := strings.Cut(target, "-")
	n, err := strconv.Atoi(prefix)
	return err == nil && n > 0
}

// closeRun applies the guards to one planned run and stops it. The error is why
// the daemon could not be read again.
func closeRun(ctx context.Context, opts RunOpts, run refinerun.CloseRun) (RunDecision, error) {
	d := RunDecision{CloseRun: run}
	switch {
	case run.Ended:
		return d, nil
	case opts.Repo == "":
		d.Outcome, d.Reason = refinerun.CloseRetained, reasonOutsideRepo
		return d, nil
	case run.Outcome != refinerun.CloseClosed:
		return d, nil
	}
	var readErr error
	// check reads again, since a run can turn busy at any time, and returns what
	// keeps the run open, or nil.
	check := func() *refinerun.CloseResult {
		var held *refinerun.CloseResult
		held, d.Forceable, readErr = guardRun(opts, run)
		return held
	}
	if held := check(); held != nil {
		d.CloseResult = *held
		return d, readErr
	}
	if opts.DryRun {
		return d, nil
	}
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	if opts.Force {
		d.CloseResult = opts.Store.ForceClose(ctx, run.Handle)
		return d, readErr
	}
	// The store's own probes are slow, so it checks again right before the kill, and
	// then stops only a terminal that itself reports done, idle or error.
	d.CloseResult = opts.Store.Close(ctx, run.Handle, check)
	d.Forceable = d.Forceable || d.Reason == refinerun.ReasonCloseNotIdle
	return d, readErr
}

// guardRun applies the status and babysit guards to a fresh snapshot: what keeps
// the run open, or nil, and whether --force overrides it. A snapshot that cannot
// be read keeps the run even under Force, and is returned as the error.
func guardRun(opts RunOpts, run refinerun.CloseRun) (*refinerun.CloseResult, bool, error) {
	hold := func(outcome refinerun.CloseOutcome, reason string) *refinerun.CloseResult {
		return &refinerun.CloseResult{Outcome: outcome, Reason: reason}
	}
	snap, err := opts.ReadSnapshot(opts.SocketPath)
	if err != nil {
		return hold(refinerun.CloseUnverified, reasonSnapshotLost), false, fmt.Errorf("reading cenci snapshot again for %s: %w", run.Name, err)
	}
	if opts.Force {
		return nil, false, nil
	}
	if reason := statusHold(snap, run); reason != "" {
		return hold(refinerun.CloseRetained, reason), true, nil
	}
	// The error carries paths, so the reason names the command that shows it.
	blocked, reason, err := opts.Babysit(run)
	switch {
	case blocked:
		return hold(refinerun.CloseRetained, reason), true, nil
	case err != nil:
		return hold(refinerun.CloseUnverified, reasonBabysitUnknown), true, nil
	}
	return nil, false, nil
}

// statusHold returns why the run's published status keeps it open, or "" when
// the status is one that may be closed. Every other value, and no row at all,
// keeps it. Passing it is not enough: the store then requires Core to report
// done, idle or error (a "failed" run's terminal reports error).
func statusHold(snap *watch.StateSnapshot, run refinerun.CloseRun) string {
	if snap == nil {
		return reasonNoRow
	}
	for _, w := range snap.Windows {
		if !w.IsOwnedRun() || w.HerdrTerminal != run.Address || w.WindowName != run.Name {
			continue
		}
		switch w.OwnedStatus {
		case "turn complete", "workflow complete", "interrupted", "failed":
			return ""
		case "working":
			return reasonWorking
		case "waiting for input":
			return reasonWaiting
		case "escalated":
			return reasonEscalated
		}
		return reasonStatusUnknown
	}
	return reasonNoRow
}

// unrecordedRuns reports every published owned run that matches the target, of
// the repository or, outside one, of any, and that none of the planned runs is. A
// row an unreadable record of the target may hold is left to that record's line.
func unrecordedRuns(opts RunOpts, snap *watch.StateSnapshot, set refinerun.CloseSet) []RunDecision {
	if snap == nil {
		return nil
	}
	repoKey := herdr.RepoKey(opts.Repo)
	var out []RunDecision
	for _, w := range snap.Windows {
		if !w.IsOwnedRun() || (opts.Repo != "" && w.RepoKey != repoKey) || !nameMatches(opts.Target, w.WindowName) {
			continue
		}
		if slices.ContainsFunc(set.Runs, func(r refinerun.CloseRun) bool {
			if set.Unreadable && r.Handle == "" && r.Address == "" {
				return w.WindowName == r.Name || strings.HasPrefix(w.WindowName, r.Name+"-")
			}
			return r.Address == w.HerdrTerminal && r.Name == w.WindowName
		}) {
			continue
		}
		out = append(out, RunDecision{CloseRun: refinerun.CloseRun{
			Name: w.WindowName, Address: w.HerdrTerminal,
			CloseResult: refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: reasonUnrecordedInRow},
		}})
	}
	return out
}

// BabysitHold returns the production RunOpts.Babysit over the babysit state
// directory (stateDirOverride mirrors --state-dir; "" is the standard one). A
// pull request run is held by a live supervisor of that pull request. An issue
// run is held as a worktree is (babysit.BlocksCloseStrict, in any checkout): by
// a supervisor whose pull request closes the issue and is not green. A state
// that cannot be read is an error, never "not held".
func BabysitHold(stateDirOverride string) func(refinerun.CloseRun) (bool, string, error) {
	return func(run refinerun.CloseRun) (bool, string, error) {
		if run.Subject != refinerun.SubjectPR {
			return babysit.BlocksCloseStrict(strconv.Itoa(run.Number), "", stateDirOverride)
		}
		rows, unreadable, err := babysit.List(stateDirOverride)
		if err != nil {
			return false, "", err
		}
		pr := strconv.Itoa(run.Number)
		for _, row := range rows {
			live := row.Status != babysit.ListStatusNotRunning && row.Status != babysit.ListStatusUnreadable
			if live && row.PR == pr && strings.EqualFold(row.Repo, run.Repo) {
				return true, "babysit supervising PR #" + pr, nil
			}
		}
		if len(unreadable) > 0 {
			return false, "", errors.New("a babysit state file cannot be read")
		}
		return false, "", nil
	}
}
