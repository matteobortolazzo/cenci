package refinerun

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// The run evidence behind the admission ledger's Herdr Core entries (#2045):
// what a tmux listing is to a tmux worker, the run record and Core's terminal
// name are to a Core one.

// CapacityProbeTimeout bounds all the Core and container probes of one
// CapacityInventory call together. A probe the bound cuts off keeps its slot.
const CapacityProbeTimeout = 20 * time.Second

// CoreLaunchGrace is how long an entry with no confirmed run record keeps its
// slot without a probe, once a launch may be under way: a confirmed entry, or a
// reserved one that is launch-marked and whose launcher is gone. A killed `cenci
// run` may leave a herdr-core child that has not created the terminal yet. It is
// a heuristic, and a child slower than this can still create an uncounted
// terminal.
const CoreLaunchGrace = 2 * time.Minute

// ReadCapacityInventory is CapacityInventory of the per-user store, the reader
// babysit and dispatch use.
func ReadCapacityInventory(entries []capacity.Entry) (capacity.SocketInventory, error) {
	return New(Dir(), Options{}).CapacityInventory(context.Background(), entries)
}

// ReadCapacityInventoryAt is CapacityInventoryAt of the per-user store.
func ReadCapacityInventoryAt(socket string, entries []capacity.Entry) (capacity.SocketInventory, error) {
	return New(Dir(), Options{}).CapacityInventoryAt(context.Background(), socket, entries)
}

// CapacityInventory is CapacityInventoryAt with the ambient Core.
func (s *Store) CapacityInventory(ctx context.Context, entries []capacity.Entry) (capacity.SocketInventory, error) {
	return s.CapacityInventoryAt(ctx, "", entries)
}

// CapacityInventoryAt reads the capacity.CoreSocket inventory for the Core entries
// among entries. A row, matched by launch ID, keeps the entry's slot unless it
// is AllDead (a proven exit); an entry with no row is free:
//
//   - an entry in its launch grace (inLaunchGrace) with no confirmed run record
//     is kept without a probe; otherwise:
//   - a run record that is active, starting or unknown gives a live row, and one
//     that is exited a dead row; it is read through the endpoint the record
//     stores, or the ambient Core when it stores none;
//   - with no record, the entry has no row only when another launch's confirmed
//     record holds its terminal name, or the Core the entry names says no
//     terminal has that name; an entry naming none is judged by the Core at
//     socket (empty: the ambient one). A record on another named Core than the
//     entry's does not count. While a record file cannot be read, or Core does
//     not answer, it is kept.
//
// A store that cannot be listed or trusted is an incomplete inventory, which
// frees nothing, with its error. An unreadable record that held an entry back
// is returned as the error of a complete inventory.
//
// It takes no lock and creates, rewrites and deletes nothing: records are
// replaced by rename, so a lock-free read sees the old or the new file, which is
// what `cenci dispatch status` needs.
func (s *Store) CapacityInventoryAt(ctx context.Context, socket string, entries []capacity.Entry) (capacity.SocketInventory, error) {
	inv := capacity.SocketInventory{ReadAt: s.seams.Now()}
	recs, unreadable, err := s.scanUnlocked()
	if err != nil {
		return inv, mapErr(err)
	}
	ctx, cancel := context.WithTimeout(ctx, CapacityProbeTimeout)
	defer cancel()
	var keptBy error
	for _, e := range entries {
		if !e.Core() {
			continue
		}
		found := withLaunchID(recs, e.LaunchID)
		if !slices.ContainsFunc(found, func(nr namedRecord) bool { return nr.rec.Status == StatusConfirmed }) &&
			s.inLaunchGrace(e, inv.ReadAt) {
			inv.Windows = append(inv.Windows, capacity.Window{LaunchID: e.LaunchID})
			continue
		}
		for _, nr := range found {
			inv.Windows = append(inv.Windows, s.recordRow(ctx, nr))
		}
		switch {
		case len(found) > 0:
			continue
		case len(unreadable) > 0:
			keptBy = mapErr(unreadable[0])
		case nameTakenByAnother(recs, e) || (ctx.Err() == nil && s.probeHerdr(ctx, cmp.Or(e.CoreEndpoint, socket), e.Window) == herdr.Absent):
			continue
		}
		inv.Windows = append(inv.Windows, capacity.Window{LaunchID: e.LaunchID})
	}
	inv.Complete = true
	return inv, keptBy
}

// inLaunchGrace reports whether a launch of e may still be creating its terminal
// at now: e changed less than CoreLaunchGrace ago and is confirmed, or is a
// launch-marked reservation whose launcher is gone. A marked reservation whose
// launcher lives gets no grace: it may have launched nothing.
func (s *Store) inLaunchGrace(e capacity.Entry, now time.Time) bool {
	if now.Sub(e.UpdatedAt) >= CoreLaunchGrace {
		return false
	}
	switch e.State {
	case capacity.StateConfirmed:
		return true
	case capacity.StateReserved:
		return e.LaunchMarked && capacity.ProcessGone(s.seams.Process, e.LauncherPID, e.LauncherStart)
	}
	return false
}

// scanUnlocked is scanStore without the lock, so it creates nothing at all. An
// absent store holds no records.
func (s *Store) scanUnlocked() ([]namedRecord, []error, error) {
	present, err := s.store.Check()
	if err != nil || !present {
		return nil, nil, err
	}
	return s.scan()
}

// recordRow is the row of one run record, classified like the inventory verbs
// and re-read afterwards in place of their locked re-check. A legacy record
// proves no exit.
func (s *Store) recordRow(ctx context.Context, nr namedRecord) capacity.Window {
	row := capacity.Window{LaunchID: nr.rec.LaunchID}
	if nr.rec.Address != "" {
		row.PaneIDs = []string{nr.rec.Address}
	}
	if nr.rec.Schema != schemaVersion {
		return row
	}
	if state, _ := s.classify(ctx, nr.rec); state == Exited {
		cur, err := s.readByName(nr.name)
		row.AllDead = err == nil && sameRun(cur, nr.rec)
	}
	return row
}

// nameTakenByAnother reports whether a confirmed record of another launch in e's
// repository holds e's terminal name: the terminal of that name is that run's. A
// name is one Core's, so a record and an entry naming different Cores say nothing
// about each other; either naming none counts as the same Core.
func nameTakenByAnother(recs []namedRecord, e capacity.Entry) bool {
	for _, nr := range recs {
		if nr.rec.Status == StatusConfirmed && nr.rec.Name == e.Window && nr.rec.LaunchID != e.LaunchID &&
			strings.EqualFold(nr.rec.Repo, e.Repo) &&
			(e.CoreEndpoint == "" || nr.rec.Socket == "" || nr.rec.Socket == e.CoreEndpoint) {
			return true
		}
	}
	return false
}
