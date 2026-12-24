package refinerun

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
)

// InventoryLimit bounds retained records, including exits. A scheduler must
// leave room for every new reservation so the next inventory will still fit.
const InventoryLimit = 1024

var errRecordChanged = errors.New(reasonChanged)

// NewForFleet applies the fleet's one extra rule to both read-only probes and
// the launcher's final Lookup and Reserve: an unconfirmed reservation whose
// launcher died is never released. Every other rule is New's.
func NewForFleet(dir string, opts Options) *Store {
	s := New(dir, opts)
	s.fleet = true
	return s
}

// InspectKey probes just one key without creating, deleting or disclosing a
// reservation generation. A missing record is Fresh, never proof of an exit.
func (s *Store) InspectKey(ctx context.Context, key Key) (Result, error) {
	k, name, err := s.prepare(key)
	if err != nil {
		return unknown(err)
	}
	read := func() (Record, error) {
		var rec Record
		err := s.store.WithReadLock(func() error {
			r, _, err := s.read(name, k)
			rec = r
			return err
		})
		return rec, err
	}
	if err := ctx.Err(); err != nil {
		return result(Unknown, err.Error(), Record{}), err
	}
	before, err := read()
	if err != nil {
		return unknown(err)
	}
	if before == (Record{}) {
		return result(Fresh, "", Record{}), nil
	}
	row := s.inventoryResult(ctx, before)
	after, err := read()
	if err != nil {
		return unknown(err)
	}
	if err := ctx.Err(); err != nil {
		return result(Unknown, err.Error(), Record{}), err
	}
	if before != after {
		return result(Unknown, reasonChanged, Record{}), errRecordChanged
	}
	return row, nil
}

func (s *Store) inventoryResult(ctx context.Context, rec Record) Result {
	state, reason := s.classify(ctx, rec)
	// A dead launcher and an absent name cannot exclude a delayed Core
	// launch. Only a confirmed run has enough evidence to release its slot.
	if rec.Status == StatusReserved && state == Exited {
		state, reason = Unknown, "the launcher exited before confirming this reservation"
	}
	rec.Generation = ""
	return result(state, reason, rec)
}

// TicketClaim returns the workflow holding a ticket, or an empty string
// if none is known. A changed record cannot supply a locator, but is still
// a conflict. An unreadable key cannot hide evidence on another workflow.
// The controller requires a clean result. Workers also require a complete
// capacity snapshot before admission.
func (s *Store) TicketClaim(ctx context.Context, repo string, issue int) (string, error) {
	var readErr error
	for workflow := range workflowSubject {
		row, err := s.InspectKey(ctx, Key{Repo: repo, Issue: issue, Workflow: workflow})
		if errors.Is(err, errRecordChanged) || (err == nil && row.State != Fresh && row.Verdict != VerdictExited) {
			return workflow, nil
		}
		if err != nil {
			readErr = err
		}
	}
	return "", readErr
}

// Inventory classifies all local run records without deleting exited runs
// or exposing reservation generations. Only VerdictExited frees capacity.
// The probes run outside the store lock. A partial or changing inventory
// cannot establish spare capacity, so any such error discards every row.
func (s *Store) Inventory(ctx context.Context) ([]Result, error) {
	before, err := s.inventorySnapshot(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]Result, 0, len(before))
	for _, item := range before {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows = append(rows, s.inventoryResult(ctx, item.rec))
	}
	after, err := s.inventorySnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(before, after) {
		return nil, errRecordChanged
	}
	return rows, nil
}

func (s *Store) inventorySnapshot(ctx context.Context) ([]namedRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var records []namedRecord
	err := s.store.WithReadLock(func() error {
		dir, err := os.Open(s.dir)
		if err != nil {
			return ErrIO
		}
		// Bound unrelated files separately. They must not consume the last
		// slot a scheduler believes it can safely reserve.
		const maxIgnored = 64
		const maxEntries = InventoryLimit + 1 + maxIgnored // plus .lock
		names, err := dir.Readdirnames(maxEntries + 1)
		if dir.Close() != nil || (err != nil && !errors.Is(err, io.EOF)) || len(names) > maxEntries {
			return ErrIO
		}
		slices.Sort(names)
		seen := make(map[string]bool)
		ignored := 0
		for _, name := range names {
			if name == ".lock" {
				continue
			}
			if !recordFileName.MatchString(name) {
				ignored++
				if ignored > maxIgnored {
					return ErrIO
				}
				continue
			}
			if len(records) == InventoryLimit {
				return ErrIO
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rec, err := s.readByName(name)
			if err != nil {
				return err
			}
			if seen[rec.LaunchID] {
				return ErrCorrupt
			}
			seen[rec.LaunchID] = true
			records = append(records, namedRecord{name, rec})
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, mapErr(err)
	}
	return records, nil
}
