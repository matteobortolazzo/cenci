package daemon

import (
	"sort"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/measurement"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func (d *Daemon) broadcast() {
	if d.ipc != nil {
		// Only subscribers receive Core observations. Cleanup and other
		// operational callers of buildSnapshot see only the local registry.
		snap := d.buildSnapshot()
		snap.Herdr = d.herdrView
		// The socket directory is mounted into every sandbox and the server cannot tell
		// a sandbox subscriber from a host one, so the recovery summary goes out as
		// counts only (#1937): the entries name host repos and PRs. Host `cenci status`
		// reads them from the host-private file. A copy, so the daemon's own summary and
		// the in-process callers of buildSnapshot keep the entries.
		if r := snap.BabysitRecovery; r != nil {
			counts := *r
			counts.Entries = []watch.BabysitRecoveryEntry{}
			snap.BabysitRecovery = &counts
		}
		d.ipc.Broadcast(snap)
	}
}

func (d *Daemon) buildSnapshot() ipc.StateSnapshot {
	snap := ipc.StateSnapshot{
		LocalModeSupport:  true,
		StageAgentSupport: true,
		Timestamp:         time.Now().UTC().Format(time.RFC3339),
		Headroom:          d.headroom,
		Dispatch:          d.dispatch,
		BabysitRecovery:   d.babysitRecovery,
		OwnedIncomplete:   d.owned.incomplete,
	}

	type entry struct {
		w        ipc.WindowState
		paneless bool
		sortKey  string
	}
	entries := make([]entry, 0, len(d.sessions))
	for key, sess := range d.sessions {
		if d.foldedIntoOwned(key, sess) {
			continue
		}
		w := ipc.WindowState{
			TaskName: sess.TaskName,
			Status:   sess.Status.String(),
			Agent:    sess.Agent,

			ModelSwitches:     append([]watch.ModelSwitch(nil), sess.ModelSwitches...),
			ModelSwitchesMore: sess.ModelSwitchesMore,
			NativeMeasurement: sess.NativeMeasurement,
		}
		e := entry{sortKey: key, paneless: true}
		wi := d.frontend.WindowInfo(key)
		if sess.Agent == "codex" {
			w.Association = association(sess, wi != nil)
			// Only the unproven hint needs the id. The broadcast socket is
			// mounted into sandboxes, so proven and bound entries never carry a
			// host session id, and an id without the session-id shape is never
			// sent at all.
			if w.Association == watch.AssociationUnproven && measurement.ValidSessionID(sess.SessionID) {
				w.SessionID = sess.SessionID
			}
		}
		if wi != nil {
			w.Session = wi.Session
			w.WindowIndex = wi.WindowIndex
			w.PaneID = wi.PaneID
			w.Socket = wi.Socket
			w.WindowName = wi.WindowName
			w.ManuallyNamed = wi.ManuallyNamed
			e.paneless = false
			e.sortKey = wi.Session + ":" + wi.WindowIndex
		} else {
			// Paneless (or window unknown): no tmux fields; the task name is
			// the only display name available.
			w.WindowName = sess.TaskName
			if d.herdrScope != "" && d.herdrScope == sess.HerdrScope && sess.TmuxPane == "" && !sess.Unproven {
				w.HerdrTerminal = sess.HerdrTerminal
			}
		}
		e.w = w
		entries = append(entries, e)

		snap.Summary.Total++
		countStatus(&snap.Summary, sess.Status)
	}
	// The verified Herdr runs (#1907), each once: a linked hook session was skipped
	// above. A failed or escalated run counts like the overlays below, and an
	// unknown one only in the total.
	for _, e := range d.owned.runs {
		if !e.published {
			continue
		}
		status := d.ownedOutcome(e)
		w := d.ownedWindow(e, status)
		entries = append(entries, entry{w: w, paneless: true, sortKey: w.WindowName + " " + w.HerdrTerminal})
		snap.Summary.Total++
		if status == ownedFailed || status == ownedEscalated {
			countAttentionStatus(&snap.Summary, w.Status)
		} else {
			countStatus(&snap.Summary, status.session())
		}
	}

	// tmux entries first, ordered by session:index; paneless entries after,
	// ordered by session key (an owned run by its terminal name) for stable
	// output. Windows sharing session:index on
	// different tmux servers fall back to their socket, so the order is
	// deterministic.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].paneless != entries[j].paneless {
			return !entries[i].paneless
		}
		if entries[i].sortKey != entries[j].sortKey {
			return entries[i].sortKey < entries[j].sortKey
		}
		return entries[i].w.Socket < entries[j].w.Socket
	})
	for _, e := range entries {
		snap.Windows = append(snap.Windows, e.w)
	}

	// Append the reconciler's synthetic attention overlay (#46, extended by
	// #826 to include "escalated"). These entries have no backing session,
	// so they are counted here, after the real ones.
	for _, w := range d.attention {
		snap.Windows = append(snap.Windows, w)
		snap.Summary.Total++
		countAttentionStatus(&snap.Summary, w.Status)
	}
	// Then the babysit launch-target holds (#1711), a list of their own that the
	// dispatch overlay's updates never replace. Same status rule, no new status.
	for _, w := range d.babysitAttention {
		snap.Windows = append(snap.Windows, w)
		snap.Summary.Total++
		countAttentionStatus(&snap.Summary, w.Status)
	}
	return snap
}

// association classifies a Codex session's tmux association for the snapshot
// (#1529): bound (a binding with a window), proven (a window from a hook pane),
// unproven (a refused pane-carrying event left it paneless) or "" (no
// association to report, e.g. a session that never reported a pane).
func association(sess *frontend.SessionState, hasWindow bool) string {
	switch {
	case hasWindow && sess.Binding != nil:
		return watch.AssociationBound
	case hasWindow:
		return watch.AssociationProven
	case sess.Unproven:
		return watch.AssociationUnproven
	default:
		return ""
	}
}

// countAttentionStatus increments the summary counter matching a synthetic
// attention entry's status. "escalated" (#826) is narrowly excluded from
// the old blanket Failed++ and counted into its own Escalated field instead
// -- every other value, including today's "failed" and any future/unknown
// status, keeps the original visible fallback (watch's match-miss rule:
// narrow the exclusion to the exact case being excluded, never broaden into
// a silent discard).
func countAttentionStatus(sum *ipc.StatusSummary, status string) {
	switch status {
	case "escalated":
		sum.Escalated++
	default:
		sum.Failed++
	}
}

func countStatus(sum *ipc.StatusSummary, s detect.Status) {
	switch s {
	case detect.StatusIdle:
		sum.Idle++
	case detect.StatusRunning:
		sum.Running++
	case detect.StatusDone:
		sum.Done++
	case detect.StatusStopped:
		sum.Stopped++
	case detect.StatusNeedInput:
		sum.NeedInput++
	}
}
