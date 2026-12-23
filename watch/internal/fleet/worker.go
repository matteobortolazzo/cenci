package fleet

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

type workerHost struct {
	machines func(context.Context) (map[string]herdr.Machine, error)
	runs     *refinerun.Store
	run      func(run.Opts, run.Controller) (run.RemoteResult, error)
}

// Handle answers one request inside the checkout selected by Herdr. The worker
// resolves all paths, templates and sandbox placement locally.
func Handle(ctx context.Context, req Request, placement func(agent, dir string) (container, runtime string, err error)) (Report, error) {
	host := workerHost{machines: herdr.Machines, runs: refinerun.NewForFleet(refinerun.Dir(), refinerun.Options{}), run: run.RunResult}
	return host.handle(ctx, req, placement)
}

func (host workerHost) handle(ctx context.Context, req Request, placement func(string, string) (string, string, error)) (Report, error) {
	if !req.Valid() {
		return Report{}, errors.New("invalid fleet worker request")
	}
	reply := Report{Version: req.Version, ID: req.ID, LaunchID: req.LaunchID, State: "unknown"}
	refuse := func(reason string) (Report, error) {
		r := reply
		if req.Action != "inspect" {
			r.State, r.Reason = "refused", reason
		}
		return r, nil
	}
	// No spawn is possible until launch is called. A failed read during
	// admission should not strand a new controller claim. A probe or inspect
	// with the same read failure still has no trustworthy answer.
	readFailure := func() (Report, error) {
		if req.Action == "launch" {
			return refuse("runtime")
		}
		return reply, nil
	}
	machines, err := host.machines(ctx)
	if err != nil || ctx.Err() != nil {
		return readFailure()
	}
	if machines[""].ID != req.ID {
		return refuse("identity")
	}
	dir, err := os.Getwd()
	if err != nil || !validDir(dir) {
		return refuse("checkout")
	}
	id, github, err := ticketstate.ResolveLaunch(ctx, dir)
	if err != nil || !github || dir != id.Toplevel || !strings.EqualFold(id.Repo.Owner+"/"+id.Repo.Name, req.Repo) {
		return refuse("checkout")
	}
	if req.Action == "inspect" {
		return host.inspect(ctx, req, reply), nil
	}
	// Take the admission snapshots after template resolution. A conflicting
	// run takes priority over a template refusal, even if the config changed.
	opts := run.Opts{
		Workflow: req.Workflow, Ticket: strconv.Itoa(req.Ticket), Agent: req.Agent, Dir: dir,
		Backend: refinerun.BackendHerdr, RequireTrackedRepo: req.Repo, NoRemoteControl: true,
		Sandbox: true, SandboxSet: true, DryRun: true, Out: io.Discard, Warn: io.Discard,
		Refine: run.RefineSeams{Store: host.runs, Placement: placement,
			NewLaunchID: func() (string, error) { return req.LaunchID, nil }},
	}
	var preflightErr error
	if req.Ticket != 0 {
		_, preflightErr = host.run(opts, nil)
	}
	if req.Action == "probe" && req.Ticket != 0 {
		// An unrelated Core timeout must not conceal a known ticket conflict
		// from the controller. These early checks can only veto placement.
		// Admission still requires the complete, current snapshots below.
		if _, conflict, _ := dispatchSnapshot(req); conflict {
			return refuse("dispatch")
		}
		if workflow, _ := host.runs.TicketClaim(ctx, req.Repo, req.Ticket); workflow != "" {
			return refuse("tracked")
		}
	}
	rows, inventoryErr := host.runs.Inventory(ctx)
	if inventoryErr != nil {
		// An unrelated damaged or changing record can invalidate the whole
		// snapshot. Recover a replay from its own key before refusing.
		if req.Action == "launch" {
			row, err := host.runs.InspectKey(ctx, runKey(req))
			if err == nil && row.Record.LaunchID == req.LaunchID {
				return inspectRun(req, reply, row), nil
			}
			return readFailure()
		}
		if req.Ticket == 0 {
			return readFailure()
		}
		// A partial inventory can never prove spare capacity. A readable
		// claim can still prevent a duplicate on a different worker.
		if workflow, _ := host.runs.TicketClaim(ctx, req.Repo, req.Ticket); workflow != "" {
			return refuse("tracked")
		}
	}
	// A repeated launch may recover the same live locator. Never reuse its ID
	// to start another terminal, even if the original run has exited.
	for _, row := range rows {
		if req.LaunchID != "" && row.Record.LaunchID == req.LaunchID {
			return inspectRun(req, reply, row), nil
		}
	}
	ready, reason, err := workerCapacity(req, rows)
	if reason != "" {
		return refuse(reason)
	}
	if inventoryErr != nil || err != nil || ctx.Err() != nil {
		return readFailure()
	}
	if preflightErr != nil {
		return refuse("template")
	}
	if req.Action == "probe" {
		return ready, nil
	}
	if len(ready.Busy)+ready.Other >= ready.Limit {
		return refuse("full")
	}
	if ctx.Err() != nil {
		return readFailure()
	}
	return host.launch(ctx, opts, req, reply), nil
}

// A tracked launch can spawn only after acquiring a fresh reservation. Run
// releases it only on proof that no terminal was created. Failed release,
// interrupted launch and failed confirmation all retain the controller claim.
type launchAttempt struct {
	run.RunStore
	held bool
}

func (a *launchAttempt) Reserve(ctx context.Context, key refinerun.Key, launch refinerun.Launch) (refinerun.Result, error) {
	row, err := a.RunStore.Reserve(ctx, key, launch)
	if err == nil && row.State == refinerun.Fresh {
		a.held = true
	}
	return row, err
}

func (a *launchAttempt) Release(key refinerun.Key, id, generation string) error {
	err := a.RunStore.Release(key, id, generation)
	if err == nil {
		a.held = false
	}
	return err
}

func (host workerHost) launch(ctx context.Context, opts run.Opts, req Request, reply Report) Report {
	attempt := &launchAttempt{RunStore: host.runs}
	opts.Refine.Store = attempt
	opts.DryRun = false
	res, err := host.run(opts, nil)
	if err != nil {
		if !attempt.held && res == (run.RemoteResult{}) && !errors.Is(err, run.ErrWindowSpawned) {
			reply.State, reply.Reason = "refused", "runtime"
		}
		return reply
	}
	if !res.Tracked || res.Terminal.Backend != refinerun.BackendHerdr ||
		!strings.EqualFold(res.Repo, req.Repo) || res.Issue != req.Ticket || res.Workflow != req.Workflow {
		return reply
	}
	if !attempt.held && res.LaunchID != req.LaunchID {
		// Run can finish admission without an error or a reservation. The
		// same empty ID after a lost confirmation is ambiguous and still
		// has a held reservation, so it never reaches this branch.
		switch {
		case res.LaunchID == "" && res.Terminal.Address == "":
			if res.State == run.StateActive && res.Runner == run.RunnerWorker {
				reply.State, reply.Reason = "refused", "dispatch"
			} else if res.State == run.StateUnknown && res.Runner == req.Workflow {
				reply.State, reply.Reason = "refused", "runtime"
			}
		case res.State != run.StateLaunched && res.Runner == req.Workflow && validID(res.LaunchID):
			row, err := host.runs.InspectKey(ctx, runKey(req))
			if err == nil && row.Record.LaunchID == res.LaunchID && row.Verdict != refinerun.VerdictExited {
				reply.State, reply.Reason = "refused", "tracked"
			}
		}
		return reply
	}
	if res.LaunchID != req.LaunchID || res.Runner != req.Workflow {
		return reply
	}
	switch res.State {
	case run.StateLaunched, run.StateActive:
		if !herdr.ValidLocator("local", true, res.Terminal.Address) {
			return reply
		}
		// A receipt says Core created a terminal. The agent may still be
		// starting and the address is safe to show only after verification.
		verified := host.inspect(ctx, req, reply)
		if verified.State == Active && verified.Address == res.Terminal.Address {
			return verified
		}
		if res.State == run.StateLaunched && verified.State != Active {
			reply.State = Pending
		}
	case run.StateStarting:
		reply.State = Pending
	}
	return reply
}

func runKey(req Request) refinerun.Key {
	return refinerun.Key{Repo: req.Repo, Issue: req.Ticket, Workflow: req.Workflow}
}

func (host workerHost) inspect(ctx context.Context, req Request, reply Report) Report {
	row, err := host.runs.InspectKey(ctx, runKey(req))
	if err != nil {
		return reply
	}
	return inspectRun(req, reply, row)
}

func inspectRun(req Request, reply Report, row refinerun.Result) Report {
	r := row.Record
	if r.LaunchID != req.LaunchID || r.Schema != 3 || r.Backend != refinerun.BackendHerdr || r.Workflow != req.Workflow ||
		!strings.EqualFold(r.Repo, req.Repo) || r.Issue != req.Ticket {
		return reply
	}
	switch row.Verdict {
	case refinerun.VerdictVerified:
		if herdr.ValidLocator("local", true, r.Address) {
			reply.State, reply.Address = Active, r.Address
		}
	case refinerun.VerdictPending:
		reply.State = Pending
	case refinerun.VerdictExited:
		if req.Action == "inspect" {
			reply.State = Idle
		}
	}
	return reply
}

// DispatchConflict keeps the controller from scheduling work alongside an
// embedded dispatch loop. Treat an unreadable configuration as a conflict.
func DispatchConflict(repo string) bool {
	conflict, err := dispatchConflict(repo)
	return err != nil || conflict
}

func dispatchConflict(repo string) (bool, error) {
	cfg, err := dispatch.LoadConfig("")
	if err != nil || !cfg.LoopEnabled {
		return false, err
	}
	for _, r := range cfg.Repos {
		if strings.EqualFold(r.Repo, repo) {
			return true, nil
		}
	}
	return false, nil
}

// dispatchSnapshot reports a known conflict even if the other source is
// unreadable. Neither a broken config nor broken limits erase a reservation.
func dispatchSnapshot(req Request) (capacity.Snapshot, bool, error) {
	var configErr error
	if req.Ticket != 0 {
		var conflict bool
		conflict, configErr = dispatchConflict(req.Repo)
		if conflict {
			return capacity.Snapshot{}, true, nil
		}
	}
	snap, err := capacity.NewLedger(capacity.Dir(), capacity.Options{}).Peek()
	if err != nil {
		return capacity.Snapshot{}, false, err
	}
	for _, entry := range snap.Entries {
		if req.Ticket != 0 && entry.Ticket == req.Ticket && strings.EqualFold(entry.Repo, req.Repo) {
			return snap, true, nil
		}
	}
	return snap, false, configErr
}

// workerCapacity takes a fresh snapshot for both probe and launch. Only a
// proven exit frees a tracked slot. A dispatch entry for the same launch uses
// the tracked slot once, and repair waits retain their place in line.
func workerCapacity(req Request, rows []refinerun.Result) (Report, string, error) {
	rep := Report{Version: req.Version, ID: req.ID, State: "ready", Busy: []string{}}
	tracked := make(map[string]bool)
	repoUse := 0
	for _, row := range rows {
		if row.Verdict == refinerun.VerdictExited {
			continue
		}
		rec := row.Record
		if strings.EqualFold(rec.Repo, req.Repo) {
			if req.Ticket != 0 && req.Ticket == rec.Issue {
				return Report{}, "tracked", nil
			}
			repoUse++
		}
		tracked[rec.LaunchID] = true
		rep.Busy = append(rep.Busy, rec.LaunchID)
	}
	snap, conflict, err := dispatchSnapshot(req)
	if conflict {
		return Report{}, "dispatch", nil
	}
	if err != nil {
		return Report{}, "", err
	}
	rep.Other = snap.LiveWaits(time.Now())
	for _, entry := range snap.Entries {
		if !tracked[entry.LaunchID] {
			rep.Other++
			if strings.EqualFold(entry.Repo, req.Repo) {
				repoUse++
			}
		}
	}
	limits, err := capacity.LoadLimits(run.DefaultConfigPath())
	if err != nil {
		return Report{}, "", err
	}
	rep.Limit = limits.Machine - limits.RepairReserve
	if req.Ticket != 0 {
		// Exits free machine slots but remain on disk. Bound concurrent
		// admissions by the number of records that will still fit.
		used := len(rep.Busy) + rep.Other
		rep.Limit = min(rep.Limit, used+refinerun.InventoryLimit-len(rows))
		if limit, ok := limits.EffectiveRepoCap(req.Repo); ok {
			rep.Limit = min(rep.Limit, used-repoUse+limit)
		}
	}
	if !rep.Valid(Request{Version: req.Version, ID: req.ID, Action: "probe", Job: req.Job}) {
		return Report{}, "", errors.New("invalid fleet capacity")
	}
	return rep, "", nil
}
