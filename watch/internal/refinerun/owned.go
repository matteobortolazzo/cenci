package refinerun

import (
	"context"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// The owned-run adapter (#1683): the store's Herdr runs as evidence the daemon
// can act on. It is a view over List, so it is read-only and classifies nothing
// of its own.

const (
	// reasonOwnedUnproven is the reason of a row that has no record to show.
	reasonOwnedUnproven = "the run's record could not be read or changed while it was checked, so it cannot be told from a Herdr run"
	// reasonOwnedUnchecked is the reason of the row OwnedAt's filter sees.
	reasonOwnedUnchecked = "the run has not been checked yet"
)

// OwnedRun is one Herdr run the store owns. It is in-process data that carries
// the private launch ID, so it is never printed, logged or sent over a socket.
// It holds no host path and no generation. A row for a record that could not be
// read, or changed while it was checked, has only its verdict, lifecycle and
// reason.
type OwnedRun struct {
	// Handle is the run's inventory handle.
	Handle     string
	LaunchID   string
	Repository string
	// Issue is the number of the issue or pull request the workflow runs on.
	Issue        int
	Workflow     string
	TerminalName string
	Address      string
	// CreatedMs, Pid and StartIdentity are the evidence recorded at Confirm, all
	// zero when the run recorded none.
	CreatedMs     int64
	Pid           int
	StartIdentity string
	// Receipt is what the launch recorded about where it was placed.
	Receipt Placement
	// Lifecycle is only what the store has proved: live for a verified run,
	// unknown otherwise.
	Lifecycle herdr.Lifecycle
	Verdict   Verdict
	Reason    string
	// WorkflowComplete says the run's ticket is finished. The store always
	// leaves it false; the daemon fills it from the ticket reader (#1909).
	WorkflowComplete bool
	// instance is the recorded Core instance, which only Identity hands out.
	instance string
}

// Identity is the run's recorded terminal identity, for herdr.Match and
// herdr.Bind. It is incomplete, and so never matches, when the run recorded no
// evidence.
func (r OwnedRun) Identity() herdr.Identity {
	return herdr.Identity{Address: r.Address, Name: r.TerminalName, CreatedMs: r.CreatedMs, Pid: r.Pid, Instance: r.instance}
}

// Owned lists the Herdr runs the store owns: every schema 3 Herdr record, and
// one unknown row for each record that cannot be proven to be anything else.
// tmux and legacy records are left out. The list is never nil; its error is
// List's, returned beside the rows that could still be built.
func (s *Store) Owned(ctx context.Context) ([]OwnedRun, error) {
	return ownedRuns(s.List(ctx))
}

// OwnedAt is Owned over the runs probe accepts. probe sees each schema 3 Herdr
// record as an unverified row (unknown verdict and lifecycle), on the caller's
// goroutine with the store unlocked; a record it refuses is neither probed nor
// returned. A record that cannot be read is not offered to probe and is always
// returned, so an incomplete set still shows.
func (s *Store) OwnedAt(ctx context.Context, probe func(OwnedRun) bool) ([]OwnedRun, error) {
	return ownedRuns(s.list(ctx, func(rec Record) bool {
		run, ok := ownedRunOf(Entry{Handle: handleOf(rec.Generation), Result: result(Unknown, reasonOwnedUnchecked, rec)})
		return ok && probe(run)
	}))
}

// LegacyHolds lists the Herdr runs an older release recorded (schemas 1 and 2)
// that may still be live, for worktree reclaim only: Owned leaves them out, so
// they are never published or counted. A run is left out only when launchAlive
// proves its launch processes gone, so an unreadable container or process
// listing holds. A reservation recorded no container, so nothing proves that for
// it. A record that cannot be read is the error. The list is never nil, and
// nothing is deleted or rewritten.
func (s *Store) LegacyHolds(ctx context.Context) ([]OwnedRun, error) {
	entries, err := s.list(ctx, func(rec Record) bool {
		return rec.Schema != schemaVersion && rec.Backend == BackendHerdr
	})
	runs := []OwnedRun{}
	for _, e := range entries {
		rec := e.Result.Record
		// An empty record is an unreadable one, which err already reports.
		if rec == (Record{}) || (rec.Container != "" && s.launchAlive(ctx, rec) == no) {
			continue
		}
		runs = append(runs, OwnedRun{
			Handle: e.Handle, Repository: rec.Repo, Issue: rec.Issue, Workflow: rec.Workflow,
			Lifecycle: herdr.LifecycleUnknown, Verdict: VerdictUnknown, Reason: e.Result.Reason,
		})
	}
	return runs, err
}

// SameProcess reports whether pid is still the process with the start identity
// start. Anything that cannot be read, and an empty start, is false.
func SameProcess(pid int, start string) bool {
	return start != "" && readHostState(pid).Start == start
}

// ownedRuns is the owned rows of an inventory listing, with its error.
func ownedRuns(entries []Entry, err error) ([]OwnedRun, error) {
	runs := []OwnedRun{}
	for _, e := range entries {
		if run, ok := ownedRunOf(e); ok {
			runs = append(runs, run)
		}
	}
	return runs, err
}

// ownedRunOf is the row for an inventory entry, and false for a record known to
// belong to tmux or to an older release.
func ownedRunOf(e Entry) (OwnedRun, bool) {
	rec := e.Result.Record
	if rec == (Record{}) {
		return OwnedRun{Lifecycle: herdr.LifecycleUnknown, Verdict: VerdictUnknown, Reason: reasonOwnedUnproven}, true
	}
	if rec.Schema != schemaVersion || rec.Backend != BackendHerdr {
		return OwnedRun{}, false
	}
	verdict, reason := e.Result.Verdict, e.Result.Reason
	if verdict == VerdictVerified && !rec.evidence().complete() {
		verdict, reason = VerdictUnknown, reasonUnverifiedActive
	}
	lifecycle := herdr.LifecycleUnknown
	if verdict == VerdictVerified {
		lifecycle = herdr.LifecycleLive
	}
	return OwnedRun{
		Handle:        e.Handle,
		LaunchID:      rec.LaunchID,
		Repository:    rec.Repo,
		Issue:         rec.Issue,
		Workflow:      rec.Workflow,
		TerminalName:  rec.Name,
		Address:       rec.Address,
		CreatedMs:     rec.TerminalCreatedMs,
		Pid:           rec.TerminalPid,
		StartIdentity: rec.TerminalStart,
		Receipt: Placement{
			WindowID: rec.WindowID, PaneID: rec.PaneID, Address: rec.Address,
			Container: rec.Container, Runtime: rec.Runtime,
		},
		Lifecycle: lifecycle,
		Verdict:   verdict,
		Reason:    reason,
		instance:  rec.CoreInstance,
	}, true
}
