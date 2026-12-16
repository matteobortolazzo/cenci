package fleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

const demoRepo = "acme/widgets"

type simulatedWorkers struct {
	mu       sync.Mutex
	launched []Request
	lost     bool
	inspect  string
	refuse   string
	busy     bool
}

func (s *simulatedWorkers) call(_ context.Context, name, dir string, r Request) (Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !r.Valid() || dir != "/srv/"+name {
		return Report{}, errors.New("bad request or checkout")
	}
	out := Report{Version: 1, ID: r.ID, LaunchID: r.LaunchID}
	switch r.Action {
	case "probe":
		out.State, out.Limit, out.Busy = "ready", 3, []string{}
		if s.busy && name == "one" {
			out.State, out.Reason, out.Limit = "refused", "tracked", 0
		}
	case "launch":
		s.launched = append(s.launched, r)
		if s.lost {
			return Report{}, errors.New("lost acknowledgement")
		}
		if s.refuse != "" {
			out.State, out.Reason = "refused", s.refuse
		} else {
			out.State, out.Address = Active, "t2"
		}
	case "inspect":
		out.State = s.inspect
		if out.State == Active {
			out.Address = "t2"
		}
	}
	return out, nil
}

func demoController(t *testing.T, sim *simulatedWorkers) Controller {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	c := Controller{Ledger: NewLedger(filepath.Join(t.TempDir(), "fleet")), Call: sim.call,
		Machines: make(map[string]herdr.Machine)}
	for i, name := range []string{"one", "two"} {
		id := strings.Repeat([]string{"a", "b"}[i], 32)
		c.Machines[name] = herdr.Machine{Name: name, ID: id, State: "connected"}
		c.Workers = append(c.Workers, Worker{Name: name, ID: id, Slots: i + 1,
			Agents: []string{"claude", "codex"}, Repos: map[string]string{demoRepo: "/srv/" + name}})
	}
	return c
}

func TestControllerLostAckRechecksOriginalHostAndPinsNextStage(t *testing.T) {
	sim := &simulatedWorkers{lost: true, inspect: Active}
	c := demoController(t, sim)
	job := Job{Repo: demoRepo, Ticket: 42, Agent: "codex", Workflow: "refine"}
	first, err := c.Run(t.Context(), job, "", false)
	if err == nil || first.Worker != "two" || first.State != "unknown" || len(sim.launched) != 1 {
		t.Fatalf("lost launch = %+v, %v", first, err)
	}
	sim.lost = false
	peer := c.Machines["two"]
	delete(c.Machines, "two")
	if v, err := c.Run(t.Context(), job, "", false); err == nil || v.Terminal != "" || v.State != "unknown" {
		t.Fatalf("lost contact = %+v, %v", v, err)
	}
	if err := c.Release(t.Context(), job.Repo, job.Ticket); err == nil {
		t.Fatal("released while disconnected")
	}
	other := job
	other.Ticket++
	if v, err := c.Run(t.Context(), other, "", false); err != nil || v.Terminal != "one/t2" {
		t.Fatalf("healthy peer = %+v, %v", v, err)
	}
	c.Machines["two"] = peer
	if v, err := c.Run(t.Context(), job, "", false); err != nil || v.Terminal != "two/t2" || v.State != Active || len(sim.launched) != 2 {
		t.Fatalf("recovered = %+v, %v, %d launches", v, err, len(sim.launched))
	}
	if err := c.Release(t.Context(), job.Repo, job.Ticket); err == nil {
		t.Fatal("released active")
	}
	sim.inspect = Idle
	job.Workflow, job.Agent = "implement", "claude"
	if _, err := c.Run(t.Context(), job, "one", false); err == nil {
		t.Fatal("moved checkout between stages")
	}
	next, err := c.Run(t.Context(), job, "", false)
	if err != nil || next.Terminal != "two/t2" || len(sim.launched) != 3 ||
		sim.launched[2].Job != job || sim.launched[2].LaunchID == sim.launched[0].LaunchID {
		t.Fatalf("next stage = %+v, %v, launches %+v", next, err, sim.launched)
	}
	if err := c.Release(t.Context(), job.Repo, job.Ticket); err != nil {
		t.Fatalf("release exited: %v", err)
	}
	if list, err := c.Ledger.List(); err != nil || len(list) != 1 || list[0].Ticket != other.Ticket {
		t.Fatalf("released wrong assignment: %+v, %v", list, err)
	}
}

func TestControllerRejectsReusedAliasAndHoldsWorkerConflicts(t *testing.T) {
	sim := &simulatedWorkers{busy: true}
	c := demoController(t, sim)
	j := Job{Repo: demoRepo, Ticket: 3, Agent: "codex", Workflow: "implement"}
	if _, err := c.Run(t.Context(), j, "", false); err == nil || !strings.Contains(err.Error(), "tracked") {
		t.Fatalf("duplicate on another worker allowed: %v", err)
	}
	if _, err := c.Run(t.Context(), j, "two", false); err == nil || !strings.Contains(err.Error(), "tracked") {
		t.Fatalf("explicit placement bypassed a conflict on another worker: %v", err)
	}
	sim.busy = false
	c.Machines["two"] = herdr.Machine{Name: "two", ID: strings.Repeat("c", 32), State: "connected"}
	if _, err := c.Run(t.Context(), j, "two", false); err == nil || len(sim.launched) != 0 {
		t.Fatal("contacted a replaced worker")
	}
	if v, err := c.Run(t.Context(), j, "", true); err != nil || v.Worker != "one" || v.State != "planned" {
		t.Fatalf("dry run = %+v, %v", v, err)
	}
	if a, err := c.Ledger.List(); err != nil || len(a) != 0 || len(sim.launched) != 0 {
		t.Fatalf("dry run wrote or launched %+v, %v", a, err)
	}
	sim.refuse = "full"
	if _, err := c.Run(t.Context(), j, "", false); err == nil || !strings.Contains(err.Error(), "full") {
		t.Errorf("missing worker refusal: %v", err)
	}
	if a, err := c.Ledger.List(); err != nil || len(a) != 1 || a[0].State != Idle {
		t.Fatalf("clear refusal held the only slot: %+v, %v", a, err)
	}
}

func TestControllerChecksLocalOwnershipBeforePlacement(t *testing.T) {
	for _, conflict := range []string{"refine", "implement", "ci-repair", "merge-repair", "babysit-review", "dispatch", "loop", "unreadable"} {
		t.Run(conflict, func(t *testing.T) {
			sim := &simulatedWorkers{}
			c := demoController(t, sim)
			job := Job{Repo: demoRepo, Ticket: 9, Agent: "codex", Workflow: "implement"}
			switch conflict {
			case "refine", "implement", "ci-repair", "merge-repair", "babysit-review":
				store := refinerun.New(refinerun.Dir(), refinerun.Options{})
				key := refinerun.Key{Repo: "Acme/Widgets", Issue: job.Ticket, Workflow: conflict}
				if res, err := store.Reserve(t.Context(), key, refinerun.Launch{
					LauncherPID: os.Getpid(), Backend: refinerun.BackendHerdr, LaunchID: workerLaunchID,
				}); err != nil || res.State != refinerun.Fresh {
					t.Fatalf("seed controller run: %v, %v", res.State, err)
				}
			case "dispatch":
				ledger := capacity.NewLedger(capacity.Dir(), capacity.Options{})
				if decision, err := ledger.Admit(capacity.Request{
					Kind: capacity.KindImplement, Ticket: job.Ticket, Repo: job.Repo, Limits: capacity.Limits{Machine: 5},
				}); err != nil || !decision.Admitted {
					t.Fatalf("seed controller reservation: %v, %v", decision, err)
				}
			case "loop":
				workerConfig(t, `{"dispatch":{"loopEnabled":true,"repos":[{"repo":"Acme/Widgets"}]}}`)
			case "unreadable":
				if err := capacity.NewStore(capacity.Dir()).WriteFile("ledger.json", []byte("{")); err != nil {
					t.Fatal(err)
				}
			}
			for _, dry := range []bool{true, false} {
				if v, err := c.Run(t.Context(), job, "", dry); err == nil || !strings.Contains(err.Error(), "controller") {
					t.Fatalf("allowed local conflict, dry=%t: %+v, %v", dry, v, err)
				}
			}
			if rows, err := c.Ledger.List(); err != nil || len(rows) != 0 || len(sim.launched) != 0 {
				t.Fatalf("launched or reserved on local conflict: %+v, %v", rows, err)
			}
		})
	}
}

func TestControllerReadOnlyStatusAndExplicitReconciliation(t *testing.T) {
	sim := &simulatedWorkers{inspect: Idle}
	c := demoController(t, sim)
	j := Job{Repo: demoRepo, Ticket: 8, Agent: "claude", Workflow: "implement"}
	if _, err := c.Run(t.Context(), j, "one", false); err != nil {
		t.Fatal(err)
	}
	if view, err := c.Status(t.Context(), false); err != nil || len(view.Assignments) != 1 ||
		view.Assignments[0].State != Idle || len(view.Workers) != 2 || view.Workers[0].Used != 0 {
		t.Fatalf("status = %+v, %v", view, err)
	}
	if a, err := c.Ledger.List(); err != nil || len(a) != 1 || a[0].State != Active {
		t.Fatalf("status wrote ledger: %+v, %v", a, err)
	}
	if _, err := c.Status(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if a, err := c.Ledger.List(); err != nil || len(a) != 1 || a[0].State != Idle {
		t.Fatalf("reconcile lost exit: %+v, %v", a, err)
	}
}

// Each slow call unblocks only when the healthy peer has been reached.
// The deadline keeps a regression from hanging the suite.
func TestControllerSlowPeersDoNotStarvePlacementOrInspection(t *testing.T) {
	for _, inspect := range []bool{false, true} {
		t.Run(fmt.Sprintf("inspect=%t", inspect), func(t *testing.T) {
			sim := &simulatedWorkers{inspect: Active}
			c := demoController(t, sim)
			fast := c.Workers[1]
			c.Workers = nil
			job := Job{Repo: demoRepo, Ticket: 20, Agent: "codex", Workflow: "refine"}
			for i := range 8 {
				name := fmt.Sprintf("slow-%d", i)
				w := Worker{Name: name, ID: fmt.Sprintf("%032x", i+1), Slots: 1,
					Agents: fast.Agents, Repos: map[string]string{demoRepo: "/srv/" + name}}
				c.Machines[name] = herdr.Machine{Name: name, ID: w.ID, State: "connected"}
				c.Workers = append(c.Workers, w)
				if inspect {
					slowJob := job
					slowJob.Ticket = i + 1
					reserveForTest(t, c.Ledger, slowJob, Candidate{Worker: w})
				}
			}
			c.Workers = append(c.Workers, fast)
			if inspect {
				reserveForTest(t, c.Ledger, job, Candidate{Worker: fast})
			}
			reached := make(chan struct{})
			c.Call = func(ctx context.Context, name, dir string, r Request) (Report, error) {
				if name == fast.Name {
					close(reached)
					return sim.call(ctx, name, dir, r)
				}
				select {
				case <-reached:
				case <-ctx.Done():
				}
				return Report{}, errors.New("unresponsive peer")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got, err := c.Run(ctx, job, fast.Name, true)
			if err != nil || got.Worker != fast.Name || inspect && got.State != Active || !inspect && got.State != "planned" {
				t.Fatalf("healthy worker was starved: %+v, %v", got, err)
			}
		})
	}
}
