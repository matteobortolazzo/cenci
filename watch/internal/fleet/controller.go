package fleet

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// Controller is one invocation on the scheduling host. Only the ledger is
// shared between invocations. No network request runs under its lock.
type Controller struct {
	Workers  []Worker
	Machines map[string]herdr.Machine
	Ledger   *Ledger
	Call     func(context.Context, string, string, Request) (Report, error)
}

type TicketView struct {
	Job
	Worker   string `json:"worker"`
	State    string `json:"state"`
	Terminal string `json:"terminal,omitempty"`
}

type WorkerView struct {
	Name   string   `json:"name"`
	State  string   `json:"state"`
	Used   int      `json:"used"`
	Slots  int      `json:"slots"`
	Agents []string `json:"agents"`
}

type Summary struct {
	Workers     []WorkerView `json:"workers"`
	Assignments []TicketView `json:"assignments"`
}

func view(a Assignment) TicketView {
	v := TicketView{Job: a.Job, Worker: a.Worker, State: a.State}
	if a.State == Active {
		v.Terminal = a.Worker + "/" + a.Address
	}
	return v
}

// Allow one call per configured worker (at most 32) at a time. Every peer
// gets the full deadline even if earlier peers do not respond.
func (c Controller) readWorkers(ctx context.Context, read func(context.Context, int, Worker)) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, w := range c.Workers {
		if c.connected(w) {
			wg.Go(func() { read(ctx, i, w) })
		}
	}
	wg.Wait()
}

func (c Controller) connected(w Worker) bool {
	m, ok := c.Machines[w.Name]
	return ok && m.ID == w.ID && m.State == "connected"
}

func (c Controller) request(ctx context.Context, name, dir string, r Request) Report {
	out, err := c.Call(ctx, name, dir, r)
	if err != nil || !out.Valid(r) {
		return Report{State: "unknown"}
	}
	return out
}

func (c Controller) inspect(ctx context.Context, a Assignment) Report {
	for _, w := range c.Workers {
		if w.Name == a.Worker && w.ID == a.ID && w.Repos[a.Repo] == a.Dir && c.connected(w) {
			return c.request(ctx, a.Worker, a.Dir, Request{
				Version: 1, ID: a.ID, Job: a.Job, LaunchID: a.LaunchID, Action: "inspect",
			})
		}
	}
	return Report{State: "unknown"}
}

// refresh projects unknown state for display while preserving the original
// reservation on disk. A stale response never overwrites a newer generation.
func (c Controller) refresh(ctx context.Context, persist bool, focus Job) ([]Assignment, error) {
	list, err := c.Ledger.List()
	if err != nil {
		return nil, err
	}
	queued := make(map[string][]int)
	for i, a := range list {
		if a.State == Idle {
			continue
		}
		indices := append(queued[a.Worker], i)
		if a.Repo == focus.Repo && a.Ticket == focus.Ticket {
			// A requested ticket is first in line on its worker.
			indices[0], indices[len(indices)-1] = i, indices[0]
		}
		queued[a.Worker] = indices
	}
	reports := make([]Report, len(list))
	c.readWorkers(ctx, func(ctx context.Context, _ int, w Worker) {
		for _, i := range queued[w.Name] {
			if ctx.Err() != nil {
				break
			}
			reports[i] = c.inspect(ctx, list[i])
		}
	})
	for i, a := range list {
		if a.State == Idle {
			continue
		}
		r := reports[i]
		switch {
		case r.State == Idle, r.State == Active && (a.State == Pending || a.Address == r.Address):
			if persist && a.State != r.State {
				if err := c.Ledger.Settle(a, r.State, r.Address); err != nil {
					return nil, err
				}
			}
			list[i].State, list[i].Address = r.State, r.Address
		case r.State == Pending && a.State == Pending:
		default:
			list[i].State, list[i].Address = "unknown", ""
		}
	}
	return list, nil
}

func (c Controller) probe(ctx context.Context, job Job) []Report {
	reports := make([]Report, len(c.Workers))
	c.readWorkers(ctx, func(ctx context.Context, i int, w Worker) {
		j := job
		if j.Repo == "" {
			// Status checks capacity at a deterministic registered checkout.
			j.Repo = slices.Sorted(maps.Keys(w.Repos))[0]
		}
		if w.Repos[j.Repo] == "" {
			return
		}
		reports[i] = c.request(ctx, w.Name, w.Repos[j.Repo], Request{Version: 1, Action: "probe", ID: w.ID, Job: j})
	})
	return reports
}

func workerCandidate(w Worker, r Report) Candidate {
	if r.State == "ready" {
		w.Slots = min(w.Slots, r.Limit)
	}
	return Candidate{Worker: w, Busy: r.Busy, Other: r.Other}
}

func (c Controller) Status(ctx context.Context, reconcile bool) (Summary, error) {
	list, err := c.refresh(ctx, reconcile, Job{})
	if err != nil {
		return Summary{}, err
	}
	out := Summary{Assignments: make([]TicketView, 0, len(list))}
	for _, a := range list {
		out.Assignments = append(out.Assignments, view(a))
	}
	for i, r := range c.probe(ctx, Job{}) {
		w := c.Workers[i]
		budget := workerCandidate(w, r)
		state := r.State
		if state == "" {
			state = "unavailable"
		} else if r.Reason != "" {
			state = r.Reason
		}
		out.Workers = append(out.Workers, WorkerView{Name: w.Name, State: state,
			Agents: w.Agents, Used: budget.Used(list), Slots: budget.Worker.Slots})
	}
	return out, nil
}

// A loop can be paused while work it started is still running. Check both
// kinds of local claims before assigning a new launch to a different host.
func checkLocal(ctx context.Context, job Job) error {
	if DispatchConflict(job.Repo) {
		return errors.New("check the controller's dispatch config and disable overlapping automatic pickup for this repository")
	}
	snap, err := capacity.NewLedger(capacity.Dir(), capacity.Options{}).Peek()
	if err != nil {
		return errors.New("cannot verify dispatch reservations on the controller")
	}
	for _, entry := range snap.Entries {
		if strings.EqualFold(entry.Repo, job.Repo) && entry.Ticket == job.Ticket {
			return errors.New("the controller already holds a dispatch reservation for this ticket")
		}
	}
	store := refinerun.NewForFleet(refinerun.Dir(), refinerun.Options{})
	for _, workflow := range []string{"refine", "implement"} {
		row, err := store.Inspect(ctx, refinerun.Key{Repo: job.Repo, Issue: job.Ticket, Workflow: workflow})
		if err != nil {
			return errors.New("cannot verify local runs on the controller")
		}
		if row.State != refinerun.Fresh && row.Verdict != refinerun.VerdictExited {
			return fmt.Errorf("the controller already tracks a %s run for this ticket", workflow)
		}
	}
	return nil
}

// Run schedules an explicitly requested job. An existing assignment is
// resolved before any new launch, even if its worker has gone offline.
func (c Controller) Run(ctx context.Context, job Job, on string, dry bool) (TicketView, error) {
	if !job.Valid() || on != "" && !ValidName(on) {
		return TicketView{}, errors.New("invalid fleet job or worker")
	}
	list, err := c.refresh(ctx, !dry, job)
	if err != nil {
		return TicketView{}, err
	}
	for _, a := range list {
		if a.Repo != job.Repo || a.Ticket != job.Ticket {
			continue
		}
		if on != "" && on != a.Worker || a.State != Idle && a.Job != job {
			return view(a), fmt.Errorf("ticket already assigned to %s for %s with %s", a.Worker, a.Workflow, a.Agent)
		}
		if a.State == "unknown" {
			return view(a), errors.New("worker state unknown, assignment retained. Run cenci fleet reconcile")
		}
		if a.State != Idle {
			return view(a), nil
		}
		on = a.Worker
	}
	if err := checkLocal(ctx, job); err != nil {
		return TicketView{}, err
	}
	var candidates []Candidate
	var details []string
	// --on only narrows placement. A different worker may already own the ticket.
	for i, r := range c.probe(ctx, job) {
		w := c.Workers[i]
		if r.Reason == "tracked" || r.Reason == "dispatch" {
			return TicketView{}, fmt.Errorf("worker %s already manages this work (%s)", w.Name, r.Reason)
		}
		if !w.Supports(job) || on != "" && w.Name != on {
			continue
		}
		if r.State == "ready" {
			candidates = append(candidates, workerCandidate(w, r))
		} else {
			reason := r.Reason
			if reason == "" {
				reason = "unavailable"
			}
			details = append(details, w.Name+" "+reason)
		}
	}
	if err := ctx.Err(); err != nil {
		return TicketView{}, err
	}
	var a Assignment
	var fresh bool
	if dry {
		a, fresh, err = Preview(job, on, candidates, list)
	} else {
		a, fresh, err = c.Ledger.Reserve(job, on, candidates)
	}
	if err != nil {
		if len(details) > 0 {
			err = fmt.Errorf("%w (%s)", err, strings.Join(details, ", "))
		}
		return TicketView{}, err
	}
	if !fresh {
		// A second controller process won the race since our last probe.
		// Do not display its terminal without checking it first.
		a.State, a.Address = Pending, ""
		return view(a), nil
	}
	if dry {
		a.State = "planned"
		return view(a), nil
	}
	return c.launch(ctx, a)
}

func (c Controller) launch(ctx context.Context, a Assignment) (TicketView, error) {
	r := c.request(ctx, a.Worker, a.Dir, Request{
		Version: 1, Action: "launch", ID: a.ID, Job: a.Job, LaunchID: a.LaunchID,
	})
	switch r.State {
	case Active:
		if err := c.Ledger.Settle(a, Active, r.Address); err != nil {
			return view(a), fmt.Errorf("worker launched but confirmation failed: %w", err)
		}
		a.State, a.Address = Active, r.Address
		return view(a), nil
	case Pending:
		return view(a), nil
	case "refused":
		if err := c.Ledger.Settle(a, Idle, ""); err != nil {
			return view(a), err
		}
		a.State = "refused"
		return view(a), fmt.Errorf("worker %s refused the launch (%s)", a.Worker, r.Reason)
	default:
		a.State = "unknown"
		return view(a), errors.New("launch unconfirmed, assignment retained. Run cenci fleet reconcile")
	}
}

func (c Controller) Release(ctx context.Context, repo string, ticket int) error {
	list, err := c.Ledger.List()
	if err != nil {
		return err
	}
	for _, a := range list {
		if a.Repo == repo && a.Ticket == ticket {
			if a.State != Idle && c.inspect(ctx, a).State == Idle {
				if err := c.Ledger.Settle(a, Idle, ""); err != nil {
					return err
				}
			}
			return c.Ledger.Release(a)
		}
	}
	return errors.New("no assignment for this ticket")
}
