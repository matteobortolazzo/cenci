package daemon

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// pendingCloseRecheckInterval throttles how often one blocked pending-close
// re-consults the babysit close guard (#787). runSweep ticks every second and
// the guard reads the filesystem, while babysit itself refreshes its state at
// most once per supervision interval (default 15m) — so a much finer cadence
// would only burn syscalls without noticing anything sooner.
const pendingCloseRecheckInterval = 30 * time.Second

// pendingKey identifies one pending-close registration: the tmux server socket
// the window lives on (empty: the ambient server) and its pane id. Pane ids
// repeat across tmux servers, so the pane alone would let a registration for one
// server's %5 match another server's %5 (#1430).
type pendingKey struct {
	socket, pane string
}

// pendingCloseEntry is one entry of the pending-close registry: the
// registration itself plus the bookkeeping for a close deferred a second time
// by the babysit guard (#787).
type pendingCloseEntry struct {
	pc ipc.PendingClose
	// blocked records that the guard held this close back, so runSweep knows
	// to keep re-evaluating it after the owning session has already ended.
	blocked bool
	// lastChecked is when the guard was last consulted for this entry.
	lastChecked time.Time
}

// registerPendingClose records pc in the daemon's in-memory pending-close
// registry, keyed by (tmux socket, stable pane identity). pc.Socket is checked
// like a hook event's socket (sanitizeTmuxSocket); a rejected value becomes empty,
// the ambient server, with one verbose-gated line that names the rejection
// class; a malformed value is never echoed (#1430). Registering the same (socket, pane)
// twice is a no-op past the first call, so a repeated lazyboards cleanup
// invocation before the session ends never produces more than one eventual
// kill (#522 dedup AC).
func (d *Daemon) registerPendingClose(pc ipc.PendingClose) {
	if !sandbox.ValidPaneID(pc.PaneID) {
		log.Printf("pending-close: refusing registration for %q:%q: missing or invalid stable pane identity %q; restart the daemon and retry with a fresh snapshot", pc.Session, pc.WindowIndex, pc.PaneID)
		return
	}
	var rejection string
	pc.Socket, rejection = d.sanitizeTmuxSocket(pc.Socket)
	if rejection != "" && d.cfg.Verbose {
		log.Printf("pending-close: registration for %s: socket %s, using the default server", pc.PaneID, rejection)
	}
	key := pendingKey{socket: pc.Socket, pane: pc.PaneID}
	if _, exists := d.pending[key]; exists {
		return
	}
	d.pending[key] = &pendingCloseEntry{pc: pc}
	if d.cfg.Verbose {
		log.Printf("pending-close: registered %s (%s)", pc.PaneID, pc.WindowName)
	}
}

// killPendingClose kills wi's window (and, first, the processes behind it, off
// the event loop -- see killWindowTarget) if it matches a registered
// pending-close, and removes the entry regardless of kill success (a
// disappeared window is nothing to retry). wi is nil for paneless sessions,
// which never have a tracked window to match against.
//
// A close still held by the babysit guard is the one exception: the entry is
// kept and marked blocked instead of fired, because the agent's session
// ending is not the same as its PR being done. This is the path #787 is most
// likely hitting today — lazyboards' cleanup fires while the implement agent
// is mid-Phase-9, gets deferred here, and then the window is destroyed the
// instant that session exits, with `cenci babysit` still supervising CI.
//
// The registry is keyed by (socket, pane id), so a window only ever matches the
// registration made for its own tmux server, and the kill runs on that server
// (#1430).
func (d *Daemon) killPendingClose(wi *frontend.WindowInfo) {
	if wi == nil {
		return
	}
	key := pendingKey{socket: wi.Socket, pane: wi.PaneID}
	entry, ok := d.pending[key]
	if !ok {
		return
	}
	if blocked, reason := d.babysitBlocks(entry); blocked {
		entry.blocked = true
		entry.lastChecked = d.now()
		if d.cfg.Verbose {
			log.Printf("pending-close: holding %s (%s): %s", key.pane, entry.pc.WindowName, reason)
		}
		return
	}
	delete(d.pending, key)
	d.killWindowTarget(key.socket, key.pane, key.pane, "pending-close", nil)
}

// retryBlockedPendingCloses re-evaluates every pending-close the babysit
// guard held back, firing the ones whose guard has since cleared (CI green,
// PR merged, supervisor stopped). Called from runSweep, and throttled per
// entry to pendingCloseRecheckInterval (#787).
//
// An entry is dropped as soon as its guard clears, whether or not the kill
// lands — a blocked entry whose window disappeared some other way (its
// session is already gone, so prunePendingCloseForWindow no longer sees it)
// therefore costs one logged kill failure at most, never an unbounded
// registry.
func (d *Daemon) retryBlockedPendingCloses() {
	now := d.now()
	for key, entry := range d.pending {
		if !entry.blocked || now.Sub(entry.lastChecked) < pendingCloseRecheckInterval {
			continue
		}
		entry.lastChecked = now
		if blocked, _ := d.babysitBlocks(entry); blocked {
			continue
		}
		delete(d.pending, key)
		if d.cfg.Verbose {
			log.Printf("pending-close: babysit guard cleared for %s (%s), closing now", key.pane, entry.pc.WindowName)
		}
		d.killWindowTarget(key.socket, key.pane, key.pane, "pending-close", nil)
	}
}

// babysitBlocks asks the injected close guard whether entry's ticket is still
// owned by a live babysit supervisor. Windows whose name carries no ticket
// number (free-text/slug windows) have nothing to join a supervisor on and
// are never blocked — the guard fails open, matching `cenci close` (#787).
func (d *Daemon) babysitBlocks(entry *pendingCloseEntry) (bool, string) {
	if d.closeGuard == nil {
		return false, ""
	}
	ticket := detect.TicketFromWindowName(entry.pc.WindowName)
	if ticket == "" {
		return false, ""
	}
	return d.checkCloseGuard(ticket)
}

// checkCloseGuard is every automatic close path's guard call. It logs a refused-state
// hold (#1985) whatever -verbose says, once: a not-blocked answer proves no refused
// file exists (a refusal holds every ticket) and re-arms it, while another block reason
// says nothing about the file. Loop-only, like its callers.
func (d *Daemon) checkCloseGuard(ticket string) (bool, string) {
	blocked, reason := d.closeGuard(ticket)
	switch {
	case !blocked:
		d.refusedHoldLogged = false
	case babysit.IsRefusedStateReason(reason) && !d.refusedHoldLogged:
		d.refusedHoldLogged = true
		log.Printf("close-guard: a refused babysit state file is holding the automatic close of ticket windows; " +
			"find it with cenci babysit list, check it and remove it by hand; cenci close --force bypasses the hold")
	}
	return blocked, reason
}

// killWindowTarget kills processes and then the window off the event loop, both
// on the tmux server at socket (the window's recorded socket; empty: the ambient
// server, #1430). A process-kill failure is logged and does not prevent closing
// the window; an already-gone window counts as closed. The closure captures only
// locals. desc names the window in log lines. A
// deferred kill must pass a target that cannot drift to another window between
// scheduling and the kill: a "=session:index" is resolved again at kill time,
// after the grace wait, so a renumber or index reuse in between would hit the
// wrong window; a pane id ("%N") is never reused while the tmux server runs.
//
// check, when non-nil, revalidates the window against tmux (#1458): it runs
// before the process cleanup and again before kill-window, and an error from it
// keeps the window open -- logged as kept, or, for a tmux.ErrWindowGone (the
// target is already gone), as closed under -verbose, with no other target tried.
// The pending-close and tracked-window callers pass nil.
//
// ctx is checked before every revalidation, before the process kill and before
// kill-window, so a cancelled daemon or an exhausted bound never issues the next
// irreversible step; the window then stays open. An exhausted bound is logged
// whatever -verbose says (nothing retries the window); a daemon-shutdown cancel
// only under -verbose.
func (d *Daemon) killWindowTarget(socket, target, desc, prefix string, check func(ctx context.Context) error) {
	if !sandbox.ValidPaneID(target) {
		log.Printf("%s: refusing to close %q: missing or invalid stable pane identity %q", prefix, desc, target)
		return
	}
	killer, procKiller, verbose := d.killer, d.procKiller, d.cfg.Verbose
	d.runOffLoop(sandbox.GraceFromEnv()+sandbox.CloseKillMargin, func(ctx context.Context) {
		// live reports whether the context still allows the next step. An exhausted
		// bound is always logged: the registry entry is already gone, so nothing
		// retries the window. A daemon-shutdown cancel is expected and logs only under
		// -verbose.
		live := func() bool {
			err := ctx.Err()
			if err != nil && (verbose || errors.Is(err, context.DeadlineExceeded)) {
				log.Printf("%s: not closing %s: %v", prefix, desc, err)
			}
			return err == nil
		}
		// revalidated reports whether the window still passes its revalidation (always,
		// with no check).
		revalidated := func() bool {
			if check == nil {
				return true
			}
			err := check(ctx)
			switch {
			case err == nil:
				return true
			case errors.Is(err, tmux.ErrWindowGone):
				if verbose {
					log.Printf("%s: %s already gone, counted as closed", prefix, desc)
				}
			default:
				log.Printf("%s: keeping %s: %v", prefix, desc, err)
			}
			return false
		}
		// mayProceed gates each irreversible step: the context first, then the
		// revalidation (which can itself have taken the rest of the bound).
		mayProceed := func() bool { return live() && revalidated() && live() }
		if !mayProceed() {
			return
		}
		if procKiller != nil {
			if err := procKiller.KillWindowProcesses(ctx, socket, target); err != nil {
				log.Printf("%s: error killing processes of %s: %v", prefix, desc, err)
			}
		}
		if !mayProceed() {
			return
		}
		err := killer.KillWindow(socket, target)
		switch {
		case errors.Is(err, tmux.ErrWindowGone):
			if verbose {
				log.Printf("%s: %s already gone, counted as closed", prefix, desc)
			}
		case err != nil:
			log.Printf("%s: error killing %s: %v", prefix, desc, err)
		}
	})
}

// prunePendingCloseForWindow removes any pending-close registry entry for
// wi's window. wi must be resolved by the caller *before* the state-mutating
// call that tears the window down (d.frontend.Sweep for runSweep,
// delete(d.sessions, key) for ttlSweep) — mirroring handleEvent's SessionEnd
// handling in event.go, which resolves WindowInfo before OnSessionEnd for
// the same reason. In particular, Sweep's own stale-window cleanup already
// forgets the window (via restoreWindow) before runSweep gets a chance to
// call WindowInfo on it, so resolving after Sweep returns would always see
// nil and silently no-op the prune (#522). Called from runSweep/ttlSweep so
// entries left behind by a window closed through other means (manual kill,
// --force elsewhere) don't grow the registry forever (#522 risk
// mitigation). A no-op when wi is nil, which covers paneless sessions (never
// have a tracked window to match against).
func (d *Daemon) prunePendingCloseForWindow(wi *frontend.WindowInfo) {
	if wi == nil {
		return
	}
	delete(d.pending, pendingKey{socket: wi.Socket, pane: wi.PaneID})
}
