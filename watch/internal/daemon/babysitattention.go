package daemon

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

// babysitAttentionInterval is how often the loop rescans the babysit state files
// (#1711). A package variable so tests can shorten it; it is not a config key.
var babysitAttentionInterval = 60 * time.Second

// babysitScanTimeout bounds one off-loop scan: a directory listing and one small
// file read per supervisor.
const babysitScanTimeout = 30 * time.Second

// The babysit attention scan (#1711) surfaces every supervisor in the
// `launch target missing` hold as one synthetic "failed" entry, named
// "<owner/repo>#<pr> babysit target missing", so `cenci status` shows a hold that
// would otherwise only be in a state file. It reads the files off the loop
// (startBabysitAttention) and applies the result on the loop
// (applyBabysitAttention), at most one scan in flight, like the window-cleanup pass.
//
// It never touches tmux and does not depend on the dispatch loop: the entries live
// in d.babysitAttention, a field of their own, and buildSnapshot appends them after
// d.attention, which the dispatch loop replaces wholesale on every update. The
// attention status stays "failed"; no new status value exists for this.

// babysitHoldName is the entry name of a hold on repo's pull request pr.
func babysitHoldName(repo, pr string) string { return repo + "#" + pr + " babysit target missing" }

// babysitScan is what the off-loop scan hands back to the loop.
type babysitScan struct {
	holds      []babysit.TargetHold
	unreadable []string
	err        error
}

// startBabysitAttention begins one scan, unless the seam is not installed (nil, as
// newDaemon leaves it, so a newDaemon-based daemon never reads the state
// directory) or the previous scan has not been applied yet. It runs on the loop.
func (d *Daemon) startBabysitAttention() {
	if d.babysitHolds == nil {
		return
	}
	holds := d.babysitHolds
	// A failed scan carries only its error, which applyBabysitAttention reads as "keep
	// the previous entries"; a zero babysitScan would read as "no holds" and wipe them.
	runPass(d, babysitScanTimeout, &d.babysitInFlight, d.babysitResults,
		func(context.Context) babysitScan {
			var res babysitScan
			res.holds, res.unreadable, res.err = holds("")
			return res
		},
		func(err error) babysitScan { return babysitScan{err: err} })
}

// applyBabysitAttention folds one scan into the daemon's state and broadcasts when
// the entries changed. It runs on the loop.
//
// A listing error keeps the previous entries and the unreadable set: nothing was
// learned, so nothing is cleared, and the error is logged when it differs from the
// last one logged. An unreadable state file adds no entry and is logged once; it is
// logged again only after having been readable or gone, because the set of paths
// remembered is replaced by each good scan's.
func (d *Daemon) applyBabysitAttention(res babysitScan) {
	d.babysitInFlight = false
	logOnce(&d.babysitScanErr, res.err, "babysit-attention: scan failed, keeping the previous entries: %v")
	if res.err != nil {
		return
	}

	seen := make(map[string]bool, len(res.unreadable))
	for _, path := range res.unreadable {
		seen[path] = true
		if !d.babysitUnreadable[path] {
			log.Printf("babysit-attention: skipping unreadable state file %s", path)
		}
	}
	d.babysitUnreadable = seen

	// TargetHolds orders by repo and then numeric PR, which is the order kept.
	entries := make([]ipc.WindowState, 0, len(res.holds))
	for _, h := range res.holds {
		entries = append(entries, ipc.WindowState{WindowName: babysitHoldName(h.Repo, h.PR), Status: "failed"})
	}
	if slices.EqualFunc(entries, d.babysitAttention, func(a, b ipc.WindowState) bool {
		return a.WindowName == b.WindowName && a.Status == b.Status
	}) {
		return
	}
	d.babysitAttention = entries
	d.broadcast()
}
