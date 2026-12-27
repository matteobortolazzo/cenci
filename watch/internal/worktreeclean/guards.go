package worktreeclean

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// snapshotTimeout bounds the production daemon-snapshot read: an unreachable
// daemon fails at once, and one that accepts but never speaks must not hang a
// pass.
const snapshotTimeout = 5 * time.Second

// Snapshot statuses the daemon synthesizes for tickets with no live window
// (dispatch's attention overlay); they say nothing about a worktree being in use.
const (
	statusFailed    = "failed"
	statusEscalated = "escalated"
)

// LiveState is what is live right now, read once per pass from tmux, the daemon
// snapshot, the owned-run source and the sandbox gate. Guards built from it read
// none of those again, so one pass sees one consistent picture.
type LiveState struct {
	// WindowTickets holds the tickets with a live tmux window or any tracked
	// non-synthetic snapshot window (a tracked window is renamed to its task, so
	// its name alone does not show the ticket).
	WindowTickets map[int]bool
	// PaneCwds holds the cleaned absolute working directory of every readable pane.
	PaneCwds []string
	// BusyTickets holds the tickets with a running or need-input session.
	BusyTickets map[int]bool
	// WindowsErr is why the tmux windows and pane directories could not be fully
	// read (inside the sandbox, a tmux failure other than "no server running", or
	// a pane directory that is empty, relative or unclean); WindowTickets and
	// PaneCwds then hold only what was readable. SnapshotErr is why the daemon
	// snapshot could not be read.
	WindowsErr, SnapshotErr error
	// OwnedRuns holds the owned Herdr runs not proven exited, and OwnedErr why
	// they could not be read (#1909).
	OwnedRuns []OwnedRun
	OwnedErr  error
	// ExitedRuns holds the runs proven exited. They hold nothing: each only says
	// that the snapshot's row of its terminal is stale (#2103).
	ExitedRuns []OwnedRun
	// rowWorkflows is the workflow of each ticket's first owned snapshot row that
	// holds, to name a run the store read did not.
	rowWorkflows map[int]string
}

// OwnedRun is an owned Herdr run. Number is the issue number, or the pull request
// number when PullRequest is set. Terminal and Address are the name and the Core
// address of its terminal, and Exited says the run is proven ended.
type OwnedRun struct {
	Repo        string
	Workflow    string
	Number      int
	PullRequest bool
	Exited      bool
	Terminal    string
	Address     string
}

// LiveSources are the seams ReadLiveState reads through; a nil field uses the
// production source, except OwnedRuns, which has none.
type LiveSources struct {
	// ListPanes defaults to tmux.ListLivePanes.
	ListPanes func() ([]tmux.LivePane, error)
	// ReadSnapshot defaults to one bounded read of the daemon's default socket.
	ReadSnapshot func() (*watch.StateSnapshot, error)
	// InSandbox defaults to CENCI_SANDBOX=1 in the environment.
	InSandbox func() bool
	// OwnedRuns reads the owned Herdr runs, the ones proven exited flagged so. It
	// has no production default: this leaf package cannot read the run store.
	OwnedRuns func(context.Context) ([]OwnedRun, error)
}

// ReadLiveState gathers a LiveState from src. Inside the sandbox tmux is not
// consulted at all: the host's windows are out of reach, so whatever a
// sandbox-local tmux says about "no server" is not an answer.
func ReadLiveState(ctx context.Context, src LiveSources) LiveState {
	if src.ListPanes == nil {
		src.ListPanes = tmux.ListLivePanes
	}
	if src.ReadSnapshot == nil {
		src.ReadSnapshot = func() (*watch.StateSnapshot, error) {
			return ReadSnapshotWithin(watch.DefaultSocketPath(), snapshotTimeout)
		}
	}
	if src.InSandbox == nil {
		src.InSandbox = func() bool { return os.Getenv("CENCI_SANDBOX") == "1" }
	}

	ls := LiveState{WindowTickets: map[int]bool{}, BusyTickets: map[int]bool{}}
	if err := ctx.Err(); err != nil {
		ls.WindowsErr, ls.SnapshotErr, ls.OwnedErr = err, err, err
		return ls
	}

	// Inside the sandbox the host's run store is out of reach too; WindowsErr
	// already fails a strict pass closed there.
	if src.InSandbox() {
		ls.WindowsErr = errors.New("inside the sandbox the host's tmux windows cannot be read")
	} else {
		// Order matters: the owned read probes every run record and can take
		// seconds. It goes first so the fast pane and snapshot reads are the
		// freshest when the caller removes a worktree.
		ls.readOwned(ctx, src.OwnedRuns)
		ls.readPanes(src.ListPanes)
	}
	ls.readSnapshot(src.ReadSnapshot)
	return ls
}

// readOwned records the owned runs. The rows that came back beside an error are
// kept, so a lenient pass still judges on them.
func (ls *LiveState) readOwned(ctx context.Context, read func(context.Context) ([]OwnedRun, error)) {
	if read == nil {
		ls.OwnedErr = errors.New("read owned runs: no source is wired")
		return
	}
	runs, err := read(ctx)
	for _, r := range runs {
		if r.Exited {
			ls.ExitedRuns = append(ls.ExitedRuns, r)
		} else {
			ls.OwnedRuns = append(ls.OwnedRuns, r)
		}
	}
	if err != nil {
		ls.OwnedErr = fmt.Errorf("read owned runs: %w", err)
	}
}

func (ls *LiveState) readPanes(list func() ([]tmux.LivePane, error)) {
	panes, err := list()
	if err != nil {
		if !errors.Is(err, tmux.ErrNoServer) {
			ls.WindowsErr = fmt.Errorf("read tmux windows: %w", err)
		}
		return
	}
	for _, p := range panes {
		if n := windowTicket(p.WindowName); n > 0 {
			ls.WindowTickets[n] = true
		}
		if !filepath.IsAbs(p.CurrentPath) || filepath.Clean(p.CurrentPath) != p.CurrentPath {
			ls.WindowsErr = fmt.Errorf("tmux pane %s has no usable working directory (%q)", p.PaneID, p.CurrentPath)
			continue
		}
		ls.PaneCwds = append(ls.PaneCwds, p.CurrentPath)
	}
}

func (ls *LiveState) readSnapshot(read func() (*watch.StateSnapshot, error)) {
	snap, err := read()
	if err != nil {
		ls.SnapshotErr = fmt.Errorf("read daemon snapshot: %w", err)
		return
	}
	ls.applySnapshot(snap)
}

// applySnapshot records the window and busy tickets of snap; a nil snap sets
// SnapshotErr.
func (ls *LiveState) applySnapshot(snap *watch.StateSnapshot) {
	if snap == nil {
		ls.SnapshotErr = errors.New("read daemon snapshot: no snapshot")
		return
	}
	// Every window counts into Total, so a shorter list lost rows to the line
	// limit: what it cannot name may be in use.
	if snap.Summary.Total > len(snap.Windows) {
		ls.SnapshotErr = errors.New("read daemon snapshot: windows were left out of an oversize line")
	}
	for _, w := range snap.Windows {
		n := windowTicket(w.WindowName)
		// A failed or escalated entry is the reconciler's overlay for a ticket
		// with no window, unless it is an owned run, which is a real one.
		if n == 0 || (!w.IsOwnedRun() && (w.Status == statusFailed || w.Status == statusEscalated)) {
			continue
		}
		busy := w.Status == detect.StatusRunning.String() || w.Status == detect.StatusNeedInput.String()
		if !busy && ls.exitedRow(w) {
			continue
		}
		ls.WindowTickets[n] = true
		if busy {
			ls.BusyTickets[n] = true
		}
		if _, ok := ls.rowWorkflows[n]; !ok && w.IsOwnedRun() {
			if ls.rowWorkflows == nil {
				ls.rowWorkflows = map[int]string{}
			}
			ls.rowWorkflows[n] = w.Workflow
		}
	}
}

// exitedRow reports whether w is the row of a run proven exited: an owned row on
// that very terminal, by name and address. A row without an address matches none.
func (ls *LiveState) exitedRow(w watch.WindowState) bool {
	return w.IsOwnedRun() && w.HerdrTerminal != "" && slices.ContainsFunc(ls.ExitedRuns, func(r OwnedRun) bool {
		return r.Address == w.HerdrTerminal && r.Terminal == w.WindowName
	})
}

// SnapshotLiveState is the LiveState a daemon snapshot alone yields: no tmux read,
// no sandbox gate. It holds the same window and busy tickets ReadLiveState takes
// from a snapshot (synthetic failed/escalated entries excluded, owned runs kept
// unless exited proves their terminal's run over), so the daemon can build guards
// from its own in-memory state without a git, tmux or socket call. A nil snapshot
// sets SnapshotErr.
func SnapshotLiveState(snap *watch.StateSnapshot, exited []OwnedRun) LiveState {
	ls := LiveState{WindowTickets: map[int]bool{}, BusyTickets: map[int]bool{}, ExitedRuns: exited}
	ls.applySnapshot(snap)
	return ls
}

// TargetOf is the Target a guard is asked about for e: the ticket its dir name
// carries (0 when none), the name and the local path.
func TargetOf(e Entry) Target {
	ticket, _ := ticketOf(e.Name)
	return Target{Ticket: ticket, Name: e.Name, LocalPath: e.LocalPath}
}

// windowTicket is the ticket a window name carries, or 0. It reads the number
// the way ticketOf reads a worktree name ("042-x" is ticket 42 for both), so a
// window never fails to match the worktree classify.go attributes to its ticket.
func windowTicket(name string) int {
	n, err := strconv.Atoi(detect.TicketFromWindowName(name))
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// InUseGuard blocks a worktree whose ticket has a live window, whose directory
// holds a pane's working directory, whose ticket has a running or need-input
// session, or whose ticket an owned run may be working on. A worktree without a
// ticket is matched by directory only. With strict, anything in ls.StrictErr (an
// unreadable window list, a daemon snapshot that failed for a reason other than
// the daemon not running, or unreadable owned runs) is an error and the worktree
// is kept as unknown, ahead of any block; without strict the checks run on what
// was readable.
func InUseGuard(ls LiveState, strict bool) Guard {
	return func(_ context.Context, t Target) (bool, error) {
		if strict {
			if err := ls.StrictErr(); err != nil {
				return false, err
			}
		}
		if t.Ticket > 0 && (ls.WindowTickets[t.Ticket] || ls.BusyTickets[t.Ticket]) {
			return true, nil
		}
		for _, cwd := range ls.PaneCwds {
			if cwd == t.LocalPath || strings.HasPrefix(cwd, t.LocalPath+"/") {
				return true, nil
			}
		}
		if t.Ticket > 0 {
			_, held, err := ls.ownedHolder(t.Ticket)
			return held, err
		}
		return false, nil
	}
}

// RunHold names the owned run that holds ticket's worktree, to explain an in-use
// keep, and "" when none does. The run the store read comes first, then an owned
// snapshot row, both in the same words. An answer that cannot be told is "" too:
// InUseGuard reports that one as an error. It carries no path or launch ID.
func (ls LiveState) RunHold(ticket int) string {
	if ticket <= 0 {
		return ""
	}
	run, held, err := ls.ownedHolder(ticket)
	if err != nil {
		return ""
	}
	if !held {
		workflow, listed := ls.rowWorkflows[ticket]
		if !listed {
			return ""
		}
		run = rowRun(workflow, ticket)
	}
	subject := "#"
	if run.PullRequest {
		subject = "PR #"
	}
	return fmt.Sprintf("%s run on %s%d; see cenci runs ls", cmp.Or(run.Workflow, "Herdr"), subject, run.Number)
}

// rowRun is the run a listed owned row names. The workflow comes off the daemon
// socket and ends up in logs and on the terminal, so only a known one is repeated.
func rowRun(workflow string, number int) OwnedRun {
	switch workflow {
	case "refine", "implement":
		return OwnedRun{Workflow: workflow, Number: number}
	case "ci-repair", "merge-repair", "babysit-review":
		return OwnedRun{Workflow: workflow, Number: number, PullRequest: true}
	}
	return OwnedRun{Number: number}
}

// ownedHolder is the owned run that may be working on ticket, if any. An issue
// run holds its own number, whatever its repository. A pull request run records
// no ticket, so it holds every ticket its pull request may close, which is all of
// them while no babysit state says otherwise; an unreadable state is an error.
func (ls LiveState) ownedHolder(ticket int) (OwnedRun, bool, error) {
	i := slices.IndexFunc(ls.OwnedRuns, func(r OwnedRun) bool { return !r.PullRequest && r.Number == ticket })
	if i >= 0 {
		return ls.OwnedRuns[i], true, nil
	}
	for _, r := range ls.OwnedRuns {
		if !r.PullRequest {
			continue
		}
		claim, err := babysit.ArmedTmuxSupervisor("", r.Repo, ticket, false, r.Number)
		if err != nil {
			return OwnedRun{}, false, fmt.Errorf("check which tickets pull request #%d may close (see cenci runs ls): %w", r.Number, err)
		}
		if claim.Worker {
			return r, true, nil
		}
	}
	return OwnedRun{}, false, nil
}

// BabysitGuard blocks a worktree whose ticket has an armed babysit supervisor,
// as answered by blocks (babysit.BlocksCloseStrict in production). An error from
// blocks is returned, so the worktree is kept as unknown rather than read as
// "not armed". A ticketless worktree is never asked.
func BabysitGuard(blocks func(ticket string) (bool, string, error)) Guard {
	return func(_ context.Context, t Target) (bool, error) {
		if t.Ticket == 0 {
			return false, nil
		}
		blocked, _, err := blocks(strconv.Itoa(t.Ticket))
		return blocked, err
	}
}

// StrictErr is why the in-use status is unknown under strict mode, or nil: the
// tmux windows could not be fully read, the owned runs could not be read, or the
// daemon snapshot failed for any reason other than the daemon not running. A
// daemon that is not running (an error wrapping watch.ErrDaemonUnreachable) is
// benign: there is no snapshot to miss, and tmux and the owned runs are still
// checked. Everything else -- a timeout, a malformed or closed reply, permission
// denied, no snapshot at all -- hides renamed tracked windows and busy sessions,
// so it is an unknown.
func (ls LiveState) StrictErr() error {
	if ls.WindowsErr != nil {
		return ls.WindowsErr
	}
	if ls.SnapshotErr != nil && !errors.Is(ls.SnapshotErr, watch.ErrDaemonUnreachable) {
		return ls.SnapshotErr
	}
	return ls.OwnedErr
}

// ReadSnapshotWithin reads one daemon snapshot from the socket at path, giving
// up after timeout. A daemon that is not running wraps watch.ErrDaemonUnreachable.
func ReadSnapshotWithin(path string, timeout time.Duration) (*watch.StateSnapshot, error) {
	client, err := watch.Dial(path)
	if err != nil {
		return nil, err
	}
	// Closing the connection also ends the reading goroutine on a timeout.
	defer func() { _ = client.Close() }()

	type result struct {
		snap *watch.StateSnapshot
		err  error
	}
	done := make(chan result, 1)
	go func() {
		snap, err := client.ReadSnapshot()
		done <- result{snap, err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.snap, r.err
	case <-timer.C:
		return nil, fmt.Errorf("the daemon sent no snapshot within %s", timeout)
	}
}
