package fleet

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

const assignmentFile = "assignments.json"

type ledgerState struct {
	Schema      int          `json:"schema"`
	Assignments []Assignment `json:"assignments"`
}

// Ledger serializes placement across controller processes. Worker calls are
// outside the lock. The durable launch ID binds a reply to a single attempt.
type Ledger struct{ store *capacity.Store }

// NewLedger refuses relative paths so an unresolved state root can never
// turn the current repository into the controller's trusted store.
func NewLedger(dir string) *Ledger {
	if !validDir(dir) {
		dir = ""
	}
	return &Ledger{store: capacity.NewStore(dir)}
}

func validAssignment(a Assignment) bool {
	if !a.Valid() || !ValidName(a.Worker) || !validID(a.ID) || !validDir(a.Dir) || !validID(a.LaunchID) {
		return false
	}
	if a.State == Active {
		return herdr.ValidLocator("local", true, a.Address)
	}
	return (a.State == Pending || a.State == Idle) && a.Address == ""
}

// List returns a consistent snapshot in repository and ticket order, without
// creating files. Only an absent ledger means there are no assignments.
func (l *Ledger) List() ([]Assignment, error) {
	data, exists, err := l.store.ReadLedgerFile(assignmentFile)
	if err != nil {
		return nil, err
	}
	if !exists {
		return []Assignment{}, nil
	}
	var st ledgerState
	if Decode(data, &st) != nil || st.Assignments == nil {
		return nil, capacity.ErrCorrupt
	}
	if st.Schema != 1 {
		return nil, capacity.ErrUnknownSchema
	}
	list := st.Assignments
	slices.SortFunc(list, func(a, b Assignment) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Ticket, b.Ticket))
	})
	ids := make(map[string]bool, len(list))
	for i, a := range list {
		if !validAssignment(a) || ids[a.LaunchID] ||
			(i > 0 && list[i-1].Repo == a.Repo && list[i-1].Ticket == a.Ticket) {
			return nil, capacity.ErrCorrupt
		}
		ids[a.LaunchID] = true
	}
	return list, nil
}

func marshalLedger(list []Assignment) ([]byte, error) {
	data, err := json.Marshal(ledgerState{Schema: 1, Assignments: list})
	if err != nil {
		return nil, capacity.ErrIO
	}
	// A pending launch may become active after the file fills up. Keep room
	// for every receipt, including the longest address herdr.ValidLocator accepts.
	needed := len(data)
	for _, a := range list {
		if a.State == Pending {
			needed += len(`,"address":"t6kf3jk5"`) + len(Active) - len(Pending)
		}
	}
	if needed > capacity.LedgerFileLimit {
		return nil, capacity.ErrTooLarge
	}
	return data, nil
}

// A nil replacement leaves the ledger byte-for-byte unchanged.
func (l *Ledger) update(edit func([]Assignment) ([]Assignment, error)) error {
	return l.store.WithLock(func() error {
		list, err := l.List()
		if err != nil {
			return err
		}
		next, err := edit(list)
		if err != nil || next == nil {
			return err
		}
		data, err := marshalLedger(next)
		if err != nil {
			return err
		}
		return l.store.WriteFile(assignmentFile, data)
	})
}

// Preview predicts placement on a read-only snapshot, including projected
// exits the worker verified but a dry run must not persist.
func Preview(job Job, on string, candidates []Candidate, snapshot []Assignment) (Assignment, bool, error) {
	a, next, err := reserve(job, on, candidates, slices.Clone(snapshot))
	if err != nil || next == nil {
		return a, false, err
	}
	if _, err := marshalLedger(next); err != nil {
		return Assignment{}, false, err
	}
	return a, true, nil
}

// Reserve rechecks all current claims before allocating a slot. Only a new
// reservation persisted by this caller returns true.
func (l *Ledger) Reserve(job Job, on string, candidates []Candidate) (Assignment, bool, error) {
	var result Assignment
	reserved := false
	err := l.update(func(list []Assignment) ([]Assignment, error) {
		a, next, err := reserve(job, on, candidates, list)
		result, reserved = a, next != nil
		return next, err
	})
	if err != nil {
		return Assignment{}, false, err
	}
	return result, reserved, nil
}

func reserve(job Job, on string, candidates []Candidate, list []Assignment) (Assignment, []Assignment, error) {
	if !job.Valid() || (on != "" && !ValidName(on)) {
		return Assignment{}, nil, errors.New("invalid fleet job or worker")
	}
	i := slices.IndexFunc(list, func(a Assignment) bool {
		return a.Repo == job.Repo && a.Ticket == job.Ticket
	})
	var pin Assignment
	if i >= 0 {
		pin = list[i]
		if (on != "" && on != pin.Worker) || (pin.State != Idle && pin.Job != job) {
			return Assignment{}, nil, fmt.Errorf("ticket already assigned to %s for %s with %s", pin.Worker, pin.Workflow, pin.Agent)
		}
		if pin.State != Idle {
			return pin, nil, nil
		}
	}
	w, err := place(job, on, candidates, pin, list)
	if err != nil {
		return Assignment{}, nil, err
	}
	id, err := sandbox.NewLaunchID()
	if err != nil {
		return Assignment{}, nil, err
	}
	a := Assignment{Job: job, Worker: w.Name, ID: w.ID, Dir: w.Repos[job.Repo], LaunchID: id, State: Pending}
	if !validAssignment(a) {
		return Assignment{}, nil, errors.New("invalid fleet worker placement")
	}
	if i >= 0 {
		list[i] = a
		return a, list, nil
	}
	return a, append(list, a), nil
}

func (l *Ledger) change(a Assignment, edit func([]Assignment, int) ([]Assignment, error)) error {
	return l.update(func(list []Assignment) ([]Assignment, error) {
		for i, cur := range list {
			if cur.LaunchID == a.LaunchID && cur.Job == a.Job && cur.ID == a.ID && cur.Worker == a.Worker && cur.Dir == a.Dir {
				return edit(list, i)
			}
		}
		return nil, errors.New("fleet assignment changed, ignoring stale result")
	})
}

// Settle records a matching worker receipt. An exit makes the slot available
// but keeps the checkout pinned. Silence or an uncertain result changes nothing.
func (l *Ledger) Settle(a Assignment, state, address string) error {
	return l.change(a, func(list []Assignment, i int) ([]Assignment, error) {
		cur := list[i]
		if cur.State == state && cur.Address == address {
			return nil, nil
		}
		list[i].State, list[i].Address = state, address
		if !validAssignment(list[i]) || cur.State == Idle || (cur.State == Active && state != Idle) {
			return nil, errors.New("invalid fleet assignment transition")
		}
		return list, nil
	})
}

// Release removes a pin only after the same attempt has settled to idle.
func (l *Ledger) Release(a Assignment) error {
	return l.change(a, func(list []Assignment, i int) ([]Assignment, error) {
		if list[i].State != Idle {
			return nil, errors.New("worker exit is not confirmed, keeping the fleet assignment")
		}
		return slices.Delete(list, i, i+1), nil
	})
}
