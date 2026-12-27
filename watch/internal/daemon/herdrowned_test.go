package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// -- the owned world: a real record store over fake Core and process probes ------

const (
	ownedRepo = "Acme/Widget"
	// ownedRepoKey is the first 16 bytes of SHA-256("acme/widget"), the digest
	// `cenci run` puts in a terminal's cenci.repo label.
	ownedRepoKey = "b9d71e86eeaf925dc66a0442191b4200"
	ownedCore    = "/private/secret.sock"
)

// ownedWorld is one Core with its terminals, the store of launch records and the
// daemon that joins them. Off-loop passes run inline; drain applies their results.
type ownedWorld struct {
	t     *testing.T
	d     *Daemon
	dir   string
	store *refinerun.Store
	view  herdr.Observation
	clock time.Time
	// client is the agent of later launches and of hook events.
	client string

	mu sync.Mutex
	// core is what a Core get answers, gets how often it was asked per address.
	core map[string]herdr.Terminal
	gets map[string]int
	// dead launches have no process left; restarted pids have another start time.
	dead      map[string]bool
	restarted map[int]bool
	// gone terminal processes are positively missing on the host.
	gone map[int]bool
	// storeErr fails the listing after it ran, dropRows also empties it.
	storeErr error
	dropRows bool
	// changedRow adds the row of a record that changed while it was checked: it
	// has no handle, and the listing no error.
	changedRow bool
	// unreachable is the address whose Core get fails to reach Core.
	unreachable string
}

// ownedLaunch is one placed run.
type ownedLaunch struct {
	key      refinerun.Key
	address  string
	launchID string
	pid      int
}

func newOwnedWorld(t *testing.T) *ownedWorld {
	t.Helper()
	isolateModelSwitchEnv(t)
	w := &ownedWorld{
		t: t, d: newTestDaemon(&tmuxtest.MockClient{}), dir: filepath.Join(t.TempDir(), "refine-runs"),
		clock: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC), client: "claude",
		core: map[string]herdr.Terminal{}, gets: map[string]int{}, dead: map[string]bool{}, restarted: map[int]bool{},
		gone: map[int]bool{},
		view: herdr.Observation{
			Endpoint: ownedCore, Epoch: 1, Updated: time.Now().UTC(),
			Machines:  map[string]herdr.Machine{"": {ID: "secret-host", State: "connected"}, "box": {Name: "box", ID: "secret-peer", State: "connected"}},
			Terminals: map[string]herdr.ObservedTerminal{},
		},
	}
	w.store = refinerun.New(w.dir, refinerun.Options{Seams: refinerun.Seams{
		Process: func(int) (string, bool) { return "1000", true },
		Terminal: func(_ context.Context, target string) (herdr.Terminal, herdr.Result) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.gets[target]++
			if target == w.unreachable {
				return herdr.Terminal{}, herdr.Unreachable
			}
			term, ok := w.core[target]
			if !ok {
				return herdr.Terminal{}, herdr.Absent
			}
			return term, herdr.Present
		},
		HostProcess: func(pid int) refinerun.HostState {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.gone[pid] {
				return refinerun.HostState{Gone: true}
			}
			return refinerun.HostState{Start: ownedStart(pid), Instance: ctlInstance}
		},
		LaunchProcesses: func(_ context.Context, _, _, id string) ([]sandbox.ProcTarget, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.dead[id] {
				return nil, nil
			}
			return make([]sandbox.ProcTarget, 1), nil
		},
		Now: func() time.Time { return w.clock },
	}})
	w.d.now = func() time.Time { return w.clock }
	w.d.owned.list = func(ctx context.Context, probe func(refinerun.OwnedRun) bool) ([]refinerun.OwnedRun, error) {
		runs, err := w.store.OwnedAt(ctx, probe)
		if w.dropRows {
			runs = nil
		}
		if w.changedRow {
			runs = append(runs, refinerun.OwnedRun{Reason: "the record changed while it was checked"})
		}
		return runs, errors.Join(err, w.storeErr)
	}
	w.d.owned.legacy = w.store.LegacyHolds
	w.d.owned.sameProcess = func(pid int, start string) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.restarted[pid] && start == ownedStart(pid)
	}
	return w
}

func ownedStart(pid int) string { return fmt.Sprintf("%d@%s", pid, ctlBootID) }

// reserve starts a launch: its terminal exists, its record has no address yet.
// The returned func confirms the placement, as `cenci run` does after the spawn.
func (w *ownedWorld) reserve(n int, workflow string) (ownedLaunch, func()) {
	w.t.Helper()
	return w.reserveAt(n, workflow, fmt.Sprintf("t%d", n), 5000+n, 0xd1d1d1d1d1d1+n)
}

// reserveAt is reserve at a given terminal, for a second run of the same number.
func (w *ownedWorld) reserveAt(n int, workflow, address string, pid, launch int) (ownedLaunch, func()) {
	w.t.Helper()
	l := ownedLaunch{
		key: refinerun.Key{Repo: ownedRepo, Issue: n, Workflow: workflow}, address: address,
		launchID: fmt.Sprintf("%032x", launch), pid: pid,
	}
	name := l.key.TerminalName()
	res, err := w.store.Reserve(w.t.Context(), l.key, refinerun.Launch{
		LauncherPID: 4242, LauncherStart: "1000", Backend: refinerun.BackendHerdr, LaunchID: l.launchID, Name: name,
	})
	if err != nil || res.State != refinerun.Fresh {
		w.t.Fatalf("Reserve: %+v, %v", res, err)
	}
	w.mu.Lock()
	w.core[l.address] = herdr.Terminal{Address: l.address, Name: name, CreatedMs: ctlCreatedMs, Pid: l.pid, State: "live"}
	w.mu.Unlock()
	w.view.Terminals[l.address] = herdr.ObservedTerminal{
		Address: l.address, Name: name, CreatedMS: ctlCreatedMs, PID: uint32(l.pid), State: "live", Reported: true,
		Labels: herdr.Labels{Agent: w.client, Repo: ownedRepoKey}, Status: &herdr.Report{App: reportApp(w.client), State: "working"},
	}
	return l, func() {
		w.t.Helper()
		p := refinerun.Placement{Address: l.address, Container: "claude-cenci-r-1", Runtime: "docker"}
		if err := w.store.Confirm(l.key, l.launchID, res.Record.Generation, p); err != nil {
			w.t.Fatalf("Confirm: %v", err)
		}
		w.mu.Lock()
		clear(w.gets)
		w.mu.Unlock()
	}
}

func (w *ownedWorld) launch(n int, workflow string) ownedLaunch {
	w.t.Helper()
	l, confirm := w.reserve(n, workflow)
	confirm()
	return l
}

// snapshotOf is the view as Core publishes it: a value the daemon may keep.
func (w *ownedWorld) snapshotOf() herdr.Observation {
	v := w.view
	v.Terminals = maps.Clone(v.Terminals)
	return v
}

// observe publishes the view and applies every pass it led to.
func (w *ownedWorld) observe() {
	w.t.Helper()
	w.d.applyHerdr(w.snapshotOf())
	w.drain()
}

func (w *ownedWorld) drain() {
	w.t.Helper()
	for range 20 {
		select {
		case res := <-w.d.owned.results:
			w.d.applyOwned(res)
		default:
			return
		}
	}
	w.t.Fatal("the owned passes never settle")
}

// report publishes one terminal after change edited it.
func (w *ownedWorld) report(address string, change func(*herdr.ObservedTerminal)) {
	w.t.Helper()
	term := w.view.Terminals[address]
	change(&term)
	w.view.Terminals[address] = term
	w.observe()
}

// reportApp is the app Core reports for a client launched as agent.
func reportApp(agent string) string {
	if agent == "codex" {
		return "codex"
	}
	return "claude-code"
}

func program(state string) func(*herdr.ObservedTerminal) {
	return func(t *herdr.ObservedTerminal) {
		t.Status = &herdr.Report{App: reportApp(t.Labels.Agent), State: state}
	}
}

// hook sends one raw hook event of a session in the run's terminal.
func (w *ownedWorld) hook(l ownedLaunch, session, event, extra string) {
	w.t.Helper()
	newRawFeeder(w.t, w.d)(fmt.Sprintf(`{"event_type":%q,"session_id":%q,"agent":%q,"task_name":"hook-%s","herdr_terminal":%q,"herdr_scope":%q%s}`,
		event, session, w.client, session, l.address, herdr.TerminalScope(ownedCore), extra))
	w.drain()
}

func (w *ownedWorld) coreGets(address string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.gets[address]
}

// ownedRows is every owned window of the daemon's snapshot.
func (w *ownedWorld) ownedRows() []watch.WindowState {
	return slices.DeleteFunc(w.d.buildSnapshot().Windows, func(r watch.WindowState) bool { return !r.IsOwnedRun() })
}

// want asserts the snapshot is exactly the one owned run, counted once.
func (w *ownedWorld) want(step, owned, window string, sum watch.StatusSummary) watch.WindowState {
	w.t.Helper()
	snap := w.d.buildSnapshot()
	sum.Total = 1
	if len(snap.Windows) != 1 || snap.Windows[0].OwnedStatus != owned || snap.Windows[0].Status != window || snap.Summary != sum {
		w.t.Fatalf("%s: windows %+v, summary %+v; want one %q (%s) row and %+v", step, snap.Windows, snap.Summary, owned, window, sum)
	}
	return snap.Windows[0]
}

// wantIncomplete asserts what the snapshot says about missing owned runs.
func (w *ownedWorld) wantIncomplete(step string, want bool) {
	w.t.Helper()
	if got := w.d.buildSnapshot().OwnedIncomplete; got != want {
		w.t.Errorf("%s: snapshot ownedIncomplete = %v, want %v", step, got, want)
	}
}

// wantNone asserts the snapshot has no window and an empty summary.
func (w *ownedWorld) wantNone(step string) {
	w.t.Helper()
	if snap := w.d.buildSnapshot(); len(snap.Windows) != 0 || snap.Summary != (watch.StatusSummary{}) {
		w.t.Fatalf("%s: windows %+v, summary %+v; want neither", step, snap.Windows, snap.Summary)
	}
}

var (
	oneRunning = watch.StatusSummary{Running: 1}
	oneWaiting = watch.StatusSummary{NeedInput: 1}
	oneDone    = watch.StatusSummary{Done: 1}
	oneStopped = watch.StatusSummary{Stopped: 1}
)

// -- the status table ---------------------------------------------------------

// A unit test: a loop test cannot reach every evidence combination reliably.
func TestDeriveOwned_FirstMatchingRuleWins(t *testing.T) {
	bound := func(change func(*ownedEvidence)) ownedEvidence {
		e := ownedEvidence{verdict: herdr.Bound, lifecycle: herdr.LifecycleLive}
		change(&e)
		return e
	}
	live := func(p herdr.Program, hook detect.Status) ownedEvidence {
		return bound(func(e *ownedEvidence) { e.program, e.hook = p, hook })
	}
	ended := func(l herdr.Lifecycle, prior ownedStatus) ownedEvidence {
		return bound(func(e *ownedEvidence) { e.lifecycle, e.prior = l, prior })
	}
	// idle is a client at its prompt whose last turn ended in turnEnd.
	idle := func(app, turnEnd string, hook detect.Status) ownedEvidence {
		return bound(func(e *ownedEvidence) { e.program, e.app, e.turnEnd, e.hook = herdr.ProgramIdle, app, turnEnd, hook })
	}
	const none = detect.StatusUnknown
	for _, tt := range []struct {
		name   string
		e      ownedEvidence
		status string
		// window is the status's own row value, "" for not published. An
		// interrupted run that may still be at its prompt publishes unknown
		// instead (see rowStatus).
		window string
	}{
		{"unknown verdict", ownedEvidence{lifecycle: herdr.LifecycleLive, program: herdr.ProgramWorking}, "unknown", ""},
		{"reverify", ownedEvidence{verdict: herdr.Reverify, lifecycle: herdr.LifecycleLive, program: herdr.ProgramWorking}, "unknown", ""},
		{"degraded", ownedEvidence{verdict: herdr.Degraded, lifecycle: herdr.LifecycleLive, program: herdr.ProgramBlocked}, "unknown", ""},
		{"refused", ownedEvidence{verdict: herdr.Refused, hook: detect.StatusNeedInput}, "unknown", ""},
		{"finished after a turn", ended(herdr.LifecycleFinished, ownedTurnComplete), "turn complete", "done"},
		{"lost after a failure", ended(herdr.LifecycleLost, ownedFailed), "failed", "failed"},
		{"lost while working", ended(herdr.LifecycleLost, ownedWorking), "interrupted", "stopped"},
		{"finished while waiting", ended(herdr.LifecycleFinished, ownedWaiting), "interrupted", "stopped"},
		{"finished with nothing known", ended(herdr.LifecycleFinished, ownedUnknown), "unknown", "unknown"},
		{"failed over a hook question", live(herdr.ProgramFailed, detect.StatusNeedInput), "failed", "failed"},
		{"blocked over a working hook", live(herdr.ProgramBlocked, detect.StatusRunning), "waiting for input", "need-input"},
		{"blocked helper", bound(func(e *ownedEvidence) { e.program, e.helperBlocked = herdr.ProgramWorking, true }), "waiting for input", "need-input"},
		{"hook question over working", live(herdr.ProgramWorking, detect.StatusNeedInput), "waiting for input", "need-input"},
		{"working over a finished hook", live(herdr.ProgramWorking, detect.StatusDone), "working", "running"},
		{"working helper holds a finished turn", bound(func(e *ownedEvidence) { e.program, e.helperWorking = herdr.ProgramDone, true }), "working", "running"},
		{"background tasks hold a finished turn", bound(func(e *ownedEvidence) {
			e.program, e.hook, e.backgroundTasks = herdr.ProgramDone, detect.StatusRunning, true
		}), "working", "running"},
		{"hook interrupt", live(herdr.ProgramIdle, detect.StatusStopped), "interrupted", "stopped"},
		{"hook running, program idle", live(herdr.ProgramIdle, detect.StatusRunning), "working", "running"},
		{"hook running, nothing reported", live(herdr.ProgramNone, detect.StatusRunning), "working", "running"},
		{"hook running, report unreadable", live(herdr.ProgramUnknown, detect.StatusRunning), "working", "running"},
		{"program done", live(herdr.ProgramDone, none), "turn complete", "done"},
		{"idle after a completed turn", idle("claude-code", "done", none), "turn complete", "done"},
		{"interrupted claude-code", idle("claude-code", "idle", none), "interrupted", "stopped"},
		{"interrupted claude", idle("claude", "idle", none), "interrupted", "stopped"},
		{"interrupted codex", idle("codex", "idle", none), "interrupted", "stopped"},
		{"client that does not separate the two", idle("gemini", "idle", none), "unknown", "unknown"},
		{"idle, turn ending not seen", idle("claude-code", "", none), "unknown", "unknown"},
		{"hook done over an interrupted idle", idle("claude-code", "idle", detect.StatusDone), "turn complete", "done"},
		{"lost after an interruption", ended(herdr.LifecycleLost, ownedInterrupted), "interrupted", "stopped"},
		{"finished after an interruption", ended(herdr.LifecycleFinished, ownedInterrupted), "interrupted", "stopped"},
		{"hook done", live(herdr.ProgramNone, detect.StatusDone), "turn complete", "done"},
		{"idle before any turn", live(herdr.ProgramIdle, none), "unknown", "unknown"},
		{"cleared", live(herdr.ProgramCleared, detect.StatusRunning), "unknown", "unknown"},
		{"nothing reported", live(herdr.ProgramNone, none), "unknown", "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, publish := deriveOwned(tt.e)
			if got.String() != tt.status || publish != (tt.window != "") {
				t.Fatalf("deriveOwned = %q, publish %v; want %q, window %q", got, publish, tt.status, tt.window)
			}
			if publish && got.window() != tt.window {
				t.Errorf("window status = %q, want %q", got.window(), tt.window)
			}
		})
	}
	if ownedStatus(99).String() != "unknown" || ownedWorkflowComplete.window() != "done" || ownedEscalated.window() != "escalated" {
		t.Error("the closed set does not fail to unknown, or an overlay status has the wrong window status")
	}
}

// -- publishing ---------------------------------------------------------------

func TestOwnedRun_BoundRunAppearsOnceWithItsProvenance(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()

	got := w.want("bound", "working", "running", oneRunning)
	want := watch.WindowState{
		WindowName: l.key.TerminalName(), Status: "running", Agent: "claude", HerdrTerminal: l.address,
		Owned: watch.OwnedHerdr, OwnedStatus: "working", Workflow: "refine", RepoKey: ownedRepoKey,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("row = %+v\nwant  %+v", got, want)
	}

	// The broadcast socket is mounted into sandboxes.
	handle := slices.Collect(maps.Keys(w.d.owned.runs))[0]
	wire := strings.ToLower(snapshotJSON(t, w.d))
	for name, private := range map[string]string{
		"launch ID": l.launchID, "handle": handle, "store path": w.dir, "Core socket": ownedCore, "repository": ownedRepo, "start identity": ownedStart(l.pid),
	} {
		if private == "" || strings.Contains(wire, strings.ToLower(private)) {
			t.Errorf("the %s (%q) reached the socket: %s", name, private, wire)
		}
	}
}

func TestOwnedRun_UnprovenTerminalsAreAbsent(t *testing.T) {
	t.Run("unrecorded terminal", func(t *testing.T) {
		w := newOwnedWorld(t)
		l := w.launch(42, refinerun.WorkflowRefine)
		// Another terminal claims the same run by name and labels.
		term := w.view.Terminals[l.address]
		delete(w.view.Terminals, l.address)
		term.Address, term.CreatedMS = "t7", term.CreatedMS+1
		w.view.Terminals["t7"] = term
		w.observe()
		w.wantNone("unrecorded")
	})
	t.Run("failed verification", func(t *testing.T) {
		w := newOwnedWorld(t)
		l := w.launch(42, refinerun.WorkflowRefine)
		w.dead[l.launchID] = true
		logs := captureLog(t)
		w.observe()
		w.wantNone("unverified")
		if w.coreGets(l.address) != 1 {
			t.Errorf("Core gets = %d, want the one failed verification", w.coreGets(l.address))
		}
		w.view.Epoch++
		w.observe()
		if n := len(linesContaining(logs.String(), "herdr-owned: a run is not verified")); n != 1 || strings.Contains(logs.String(), l.launchID) {
			t.Errorf("logs = %q, want the reason once", logs.String())
		}
	})
	t.Run("remote address", func(t *testing.T) {
		w := newOwnedWorld(t)
		l := w.launch(42, refinerun.WorkflowRefine)
		term := w.view.Terminals[l.address]
		delete(w.view.Terminals, l.address)
		term.Address = "box/" + l.address
		w.view.Terminals[term.Address] = term
		w.observe()
		w.wantNone("remote")
		if w.coreGets(l.address) != 0 {
			t.Error("a remote terminal led to a verification")
		}
	})
}

// The daemon loop and its socket: reads are free, and the production runner
// publishes without a second observation.
func TestOwnedRun_SnapshotReadsNeverInspectCore(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	path := shortSocketPath(t)
	srv, err := ipc.NewServer(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	go srv.Accept(t.Context())
	updates := make(chan herdr.Observation, 1)
	w.d.cfg.SweepInterval = time.Millisecond
	w.d.runOffLoop = w.d.runInGoroutine
	w.d.ipc, w.d.herdrEvents = srv, updates
	startLoop(t, w.d)
	updates <- w.snapshotOf()
	awaitSnapshot(t, path, "the owned run", func(s *watch.StateSnapshot) bool { return len(s.Windows) == 1 && s.Windows[0].IsOwnedRun() })
	before := w.coreGets(l.address)

	for range 100 {
		if snap := readLatestSnapshot(path); snap == nil || len(snap.Windows) != 1 || snap.Summary.Running != 1 {
			t.Fatalf("snapshot = %+v, want the owned run", snap)
		}
	}

	if after := w.coreGets(l.address); before != 1 || after != before {
		t.Errorf("Core gets = %d before and %d after 100 reads, want 1 and 1", before, after)
	}
}

// -- verification -------------------------------------------------------------

func TestOwnedRun_VerifiedOncePerEpochIncludingALaterRun(t *testing.T) {
	w := newOwnedWorld(t)
	first := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.report(first.address, program("blocked"))
	w.report(first.address, program("working"))
	if n := w.coreGets(first.address); n != 1 {
		t.Fatalf("Core gets in one epoch = %d, want 1", n)
	}

	// The second run's agent reports before its launcher confirmed the record.
	second, confirm := w.reserve(43, refinerun.WorkflowImplement)
	w.observe()
	if rows := w.ownedRows(); len(rows) != 1 {
		t.Fatalf("a reserved run was published: %+v", rows)
	}
	confirm()
	w.clock = w.clock.Add(ownedPendingRetry)
	w.d.runSweep()
	w.drain()
	if rows := w.ownedRows(); len(rows) != 2 {
		t.Fatalf("owned rows = %+v, want both runs", rows)
	}
	w.clock = w.clock.Add(time.Hour)
	w.observe()
	if a, b := w.coreGets(first.address), w.coreGets(second.address); a != 0 || b != 1 {
		t.Errorf("Core gets after the second launch = %d and %d, want 0 and 1", a, b)
	}

	w.view.Epoch++
	w.observe()
	if a, b := w.coreGets(first.address), w.coreGets(second.address); a != 1 || b != 2 {
		t.Errorf("Core gets after a new epoch = %d and %d, want one more each", a, b)
	}
}

func TestOwnedRun_ReconnectDuringVerificationDoesNotPublish(t *testing.T) {
	w := newOwnedWorld(t)
	w.launch(42, refinerun.WorkflowRefine)
	w.d.applyHerdr(w.snapshotOf()) // Verified under epoch 1, not applied yet.
	w.view.Epoch++
	w.d.applyHerdr(w.snapshotOf())

	w.d.applyOwned(<-w.d.owned.results)
	w.wantNone("a verification from the previous epoch")

	w.drain()
	w.want("verified again", "working", "running", oneRunning)
}

func TestOwnedRun_ResyncKeepsTheRowUntilItsPassIsApplied(t *testing.T) {
	for _, tt := range []struct {
		name  string
		since func(*ownedWorld, ownedLaunch)
		stays bool
	}{
		{"verified again", func(*ownedWorld, ownedLaunch) {}, true},
		{"no longer verified", func(w *ownedWorld, l ownedLaunch) { w.dead[l.launchID] = true }, false},
		{"pass failed", func(w *ownedWorld, _ ownedLaunch) { w.storeErr, w.dropRows = errors.New("lock unavailable"), true }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newOwnedWorld(t)
			l := w.launch(42, refinerun.WorkflowRefine)
			w.report(l.address, program("blocked"))
			tt.since(w, l)
			w.view.Epoch++
			w.d.applyHerdr(w.snapshotOf())
			w.want("while the resync is verified", "waiting for input", "need-input", oneWaiting)
			w.drain()
			if tt.stays {
				w.want("after the pass", "waiting for input", "need-input", oneWaiting)
			} else {
				w.wantNone("after the pass")
			}
		})
	}
}

// A pass that ran out of time judged nothing: the store answers it with unproven
// runs, which must not settle them for the whole epoch.
func TestOwnedRun_TimedOutPassIsAFailureAndIsRepeatedInTheSameEpoch(t *testing.T) {
	w := newOwnedWorld(t)
	w.launch(42, refinerun.WorkflowRefine)
	inline := w.d.runOffLoop
	w.d.runOffLoop = func(_ time.Duration, fn func(context.Context)) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		fn(ctx)
	}
	w.observe()
	w.wantNone("timed out")
	w.wantIncomplete("timed out", true)
	w.d.runOffLoop = inline
	w.clock = w.clock.Add(ownedRetry)
	w.d.runSweep()
	w.drain()
	w.want("repeated", "working", "running", oneRunning)
	w.wantIncomplete("repeated", false)
}

func TestOwnedRun_StaleOrGoneTerminalRemovesTheRowAtOnce(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.view.Stale = true
	w.d.applyHerdr(w.snapshotOf())
	w.wantNone("stale view")

	// Coming back from an outage holds nothing: the row needs a new pass.
	w.view.Stale = false
	w.view.Epoch++
	w.d.applyHerdr(w.snapshotOf())
	w.wantNone("reconnected, not verified")
	w.drain()
	w.want("verified", "working", "running", oneRunning)

	delete(w.view.Terminals, l.address)
	w.d.applyHerdr(w.snapshotOf())
	w.wantNone("removed terminal")
}

func TestOwnedRun_SamePidWithAnotherStartIsNeverPublished(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.restarted[l.pid] = true
	logs := captureLog(t)
	w.observe()
	w.wantNone("never published")
	w.clock = w.clock.Add(ownedRetry)
	w.report(l.address, program("blocked"))
	w.wantNone("another report")
	if n := len(linesContaining(logs.String(), "herdr-owned: a run's start check failed")); n != 1 {
		t.Errorf("logs = %q, want the failed check once", logs.String())
	}

	// The same holds for a run that was published before.
	w.restarted[l.pid] = false
	w.clock = w.clock.Add(ownedRetry)
	w.observe()
	w.want("control", "waiting for input", "need-input", oneWaiting)
	w.restarted[l.pid] = true
	w.report(l.address, program("working"))
	w.wantNone("restarted later")
}

func TestOwnedRun_StoreFailuresAreLoggedOnceAndRetriedLater(t *testing.T) {
	w := newOwnedWorld(t)
	logs := captureLog(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.storeErr, w.dropRows = errors.New("lock unavailable"), true
	w.observe()
	w.observe()
	if n := w.coreGets(l.address); n != 1 {
		t.Fatalf("passes right after a failure = %d, want no retry yet", n)
	}
	w.clock = w.clock.Add(ownedRetry)
	w.observe()
	if n := len(linesContaining(logs.String(), "herdr-owned:")); n != 1 || w.coreGets(l.address) != 2 {
		t.Fatalf("log lines = %d, passes = %d; want one line for two failed passes", n, w.coreGets(l.address))
	}
	w.wantNone("store down")
	w.wantIncomplete("store down", true)
	if wire := snapshotJSON(t, w.d); strings.Contains(wire, "lock unavailable") {
		t.Errorf("the store's error text reached the socket: %s", wire)
	}

	// One unreadable record hides neither the verified run nor the gap.
	w.storeErr, w.dropRows = nil, false
	bad := filepath.Join(w.dir, strings.Repeat("a", 64)+".json")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.clock = w.clock.Add(ownedRetry)
	w.observe()
	w.want("partial listing", "working", "running", oneRunning)
	w.wantIncomplete("partial listing", true)

	// The verified terminal is settled, so only a new epoch looks again.
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	w.clock = w.clock.Add(ownedRetry)
	w.view.Epoch++
	w.observe()
	w.want("complete again", "working", "running", oneRunning)
	w.wantIncomplete("complete again", false)
}

// A later check of the same epoch looks only at other terminals, so it says
// nothing about the record an earlier one missed.
func TestOwnedRun_LaterCheckOfTheSameEpochKeepsIncomplete(t *testing.T) {
	w := newOwnedWorld(t)
	logs := captureLog(t)
	first := w.launch(42, refinerun.WorkflowRefine)
	w.changedRow = true
	w.observe()
	w.wantIncomplete("partial check", true)

	w.clock = w.clock.Add(ownedRetry)
	w.view.Epoch++
	w.observe()
	want := "herdr-owned: some owned runs could not be checked: the record changed while it was checked"
	if n := len(linesContaining(logs.String(), want)); n != 1 {
		t.Errorf("logs = %q, want the reason once over two partial checks", logs.String())
	}

	w.changedRow = false
	second := w.launch(43, refinerun.WorkflowImplement)
	w.clock = w.clock.Add(ownedRetry)
	w.observe()
	if a, b := w.coreGets(first.address), w.coreGets(second.address); a != 0 || b != 1 {
		t.Fatalf("Core gets = %d and %d, want a check of the new terminal only", a, b)
	}
	w.wantIncomplete("a narrow check of the same epoch", true)

	w.view.Epoch++
	w.observe()
	w.wantIncomplete("a complete check of a new epoch", false)
}

// An owned run needs a local terminal, so without one there is nothing to miss
// and no further pass that would clear the flag.
func TestOwnedRun_IncompleteClearsOnACurrentViewWithoutALocalTerminal(t *testing.T) {
	failing := func(t *testing.T) (*ownedWorld, ownedLaunch) {
		t.Helper()
		w := newOwnedWorld(t)
		l := w.launch(42, refinerun.WorkflowRefine)
		w.storeErr, w.dropRows = errors.New("lock unavailable"), true
		return w, l
	}
	t.Run("the terminal goes after the failed check", func(t *testing.T) {
		w, l := failing(t)
		w.observe()
		w.wantIncomplete("failed check", true)

		// A remote terminal is never owned, so it cannot keep the flag set.
		term := w.view.Terminals[l.address]
		delete(w.view.Terminals, l.address)
		term.Address = "box/" + l.address
		w.view.Terminals[term.Address] = term
		w.view.Stale = true
		w.observe()
		w.wantIncomplete("a stale view proves nothing", true)

		w.view.Stale = false
		w.view.Epoch++
		w.observe()
		w.wantIncomplete("a current view with no local terminal", false)
	})
	t.Run("the terminal goes before the failed check is applied", func(t *testing.T) {
		w, l := failing(t)
		w.d.applyHerdr(w.snapshotOf()) // Failed, not applied yet.
		delete(w.view.Terminals, l.address)
		w.d.applyHerdr(w.snapshotOf())
		w.drain()
		w.wantIncomplete("applied without a local terminal", false)
	})
}

func TestOwnedRun_FailedCheckFromAnEarlierEpochDoesNotSetIncomplete(t *testing.T) {
	w := newOwnedWorld(t)
	w.launch(42, refinerun.WorkflowRefine)
	w.storeErr, w.dropRows = errors.New("lock unavailable"), true
	w.d.applyHerdr(w.snapshotOf()) // Failed under epoch 1, not applied yet.
	w.storeErr, w.dropRows = nil, false
	w.view.Epoch++
	w.d.applyHerdr(w.snapshotOf())

	w.d.applyOwned(<-w.d.owned.results)
	w.wantIncomplete("a failed check from the previous epoch", false)
}

func TestInstallHostSeams_WiresOwnedRunsOutsideASandboxOnly(t *testing.T) {
	for _, inSandbox := range []string{"", "1"} {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		t.Setenv("CENCI_SANDBOX", inSandbox)
		d := newTestDaemon(&tmuxtest.MockClient{})
		if d.owned.list != nil || d.owned.sameProcess != nil || d.owned.legacy != nil {
			t.Fatal("newDaemon wired the host's launch records")
		}
		d.installHostSeams(nil)
		if wired := d.owned.list != nil && d.owned.sameProcess != nil && d.owned.legacy != nil; wired != (inSandbox == "") {
			t.Fatalf("CENCI_SANDBOX=%q: wired = %v", inSandbox, wired)
		}
		if d.owned.list != nil {
			if runs, err := d.owned.list(t.Context(), func(refinerun.OwnedRun) bool { return true }); err != nil || len(runs) != 0 {
				t.Errorf("an absent store = %v, %v; want no runs", runs, err)
			}
		}
	}
}

// -- attention ----------------------------------------------------------------

func TestOwnedRun_AttentionFollowsQuestionAnswerResumeRestartAndChildren(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	// An older client: Core sees only the wrapper's idle, hooks say the rest.
	w.report(l.address, program("idle"))
	w.hook(l, "s1", "UserPromptSubmit", "")
	w.want("prompt", "working", "running", oneRunning)
	w.hook(l, "s1", "PreToolUse", `,"tool_name":"AskUserQuestion"`)
	w.want("question", "waiting for input", "need-input", oneWaiting)
	w.hook(l, "s1", "Stop", `,"agent_id":"child"`)
	w.want("a child finished", "waiting for input", "need-input", oneWaiting)
	w.hook(l, "s1", "PostToolUse", `,"tool_name":"AskUserQuestion"`)
	w.want("answer", "working", "running", oneRunning)
	w.hook(l, "s1", "Interrupt", "")
	w.want("interrupt", "interrupted", "unknown", oneStopped)
	w.hook(l, "s1", "UserPromptSubmit", "")
	w.want("resume", "working", "running", oneRunning)
	w.hook(l, "s1", "Stop", `,"background_tasks_active":true`)
	w.want("background tasks", "working", "running", oneRunning)
	w.hook(l, "s1", "Stop", "")
	w.want("turn over", "turn complete", "done", oneDone)

	// Core alone: a finished helper never ends its parent's turn.
	w.report(l.address, func(t *herdr.ObservedTerminal) {
		program("working")(t)
		t.Records = herdr.Records{"child": {App: "claude-code", State: "done"}}
	})
	w.want("helper done, parent working", "working", "running", oneRunning)

	// The client restarts with a question open. Its session never ended.
	w.report(l.address, program("idle"))
	w.hook(l, "s1", "PreToolUse", `,"tool_name":"AskUserQuestion"`)
	w.want("open question", "waiting for input", "need-input", oneWaiting)
	w.report(l.address, func(t *herdr.ObservedTerminal) { t.Foreground = &herdr.Process{Name: "claude", PID: 99} })
	w.want("restarted client", "unknown", "unknown", watch.StatusSummary{})
	w.clock = w.clock.Add(time.Second)
	w.hook(l, "s2", "UserPromptSubmit", "")
	if row := w.want("its new session", "working", "running", oneRunning); row.TaskName != "hook-s2" {
		t.Errorf("task name = %q, want the new session's", row.TaskName)
	}
	w.hook(l, "s2", "SessionEnd", "")
	w.want("session over", "unknown", "unknown", watch.StatusSummary{})
}

func TestOwnedRun_EndedTerminalKeepsItsOutcome(t *testing.T) {
	for state, want := range map[string]struct {
		owned, window string
		sum           watch.StatusSummary
	}{
		"working": {"interrupted", "stopped", oneStopped},
		"done":    {"turn complete", "done", oneDone},
		"failed":  {"failed", "failed", watch.StatusSummary{Failed: 1}},
	} {
		for _, ended := range []string{"finished", "lost"} {
			t.Run(state+" then "+ended, func(t *testing.T) {
				w := newOwnedWorld(t)
				l := w.launch(42, refinerun.WorkflowRefine)
				w.observe()
				w.report(l.address, program(state))
				term := w.core[l.address]
				term.State = ended
				w.core[l.address] = term
				w.report(l.address, func(t *herdr.ObservedTerminal) { t.State = ended })
				w.want("ended", want.owned, want.window, want.sum)
				w.view.Epoch++
				w.observe()
				w.want("after a resync", want.owned, want.window, want.sum)
				w.view.Stale = true
				w.observe()
				w.wantNone("stale view")
				w.view.Stale = false
				w.view.Epoch++
				w.observe()
				w.want("after the outage", want.owned, want.window, want.sum)
			})
		}
	}
}

// A second client, or a forged hint, never clears another session's wait.
func TestOwnedRun_AnyLinkedSessionKeepsItsAttention(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.report(l.address, program("idle"))
	w.hook(l, "s1", "PreToolUse", `,"tool_name":"AskUserQuestion"`)
	w.clock = w.clock.Add(time.Second)
	w.hook(l, "s2", "UserPromptSubmit", "")
	w.want("older session waiting", "waiting for input", "need-input", oneWaiting)
	w.hook(l, "s1", "Stop", `,"background_tasks_active":true`)
	w.hook(l, "s2", "Stop", "")
	w.want("older session's tasks", "working", "running", oneRunning)
}

// P16(1): after the run's process ended, Core keeps the tab open with a shell.
func TestOwnedRun_KeptShellIsFinishedWorkAndNeverALiveAgent(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.hook(l, "s1", "UserPromptSubmit", "")
	w.want("control", "working", "running", oneRunning)
	before := storeFiles(t, w.dir)
	kept := func() bool {
		runs := slices.Collect(maps.Values(w.d.owned.runs))
		return len(runs) == 1 && runs[0].keptShell && !runs[0].published
	}

	w.report(l.address, func(t *herdr.ObservedTerminal) { t.PID++ })
	w.wantNone("kept shell")
	if !kept() {
		t.Fatalf("no kept shell evidence: %+v", w.d.owned.runs)
	}
	// The reopened shell ends too: the dead run stays over, before and after a resync.
	shellEnds := func(step string) {
		t.Helper()
		shell, core := w.view.Terminals[l.address], w.core[l.address]
		w.core[l.address] = herdr.Terminal{Address: l.address, Name: core.Name, CreatedMs: ctlCreatedMs, State: "finished"}
		w.report(l.address, func(t *herdr.ObservedTerminal) { t.State, t.PID, t.Status = "finished", 0, nil })
		w.wantNone(step)
		w.view.Epoch++
		w.observe()
		w.wantNone(step + ", new epoch")
		w.core[l.address] = core
		w.report(l.address, func(t *herdr.ObservedTerminal) { *t = shell })
	}
	shellEnds("shell ended")
	w.mu.Lock()
	w.core[l.address] = herdr.Terminal{Address: l.address, Name: l.key.TerminalName(), CreatedMs: ctlCreatedMs, Pid: l.pid + 1, State: "live"}
	w.mu.Unlock()
	w.view.Epoch++
	w.observe()
	w.wantNone("kept shell in a new epoch")
	if !kept() || !maps.EqualFunc(before, storeFiles(t, w.dir), bytes.Equal) {
		t.Fatal("a new epoch lost the kept shell evidence or changed the launch record")
	}
	shellEnds("shell ended after a resync")
	// A later launch of the same run replaces the record.
	for path := range before {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	w.view.Epoch++
	w.observe()
	w.wantNone("record replaced")

	// A late event of the dead session stays hidden; an agent someone starts in
	// that shell is an ordinary session, not the run.
	w.hook(l, "s1", "Stop", "")
	w.wantNone("late event")
	w.hook(l, "s1", "UserPromptSubmit", "")
	if snap := w.d.buildSnapshot(); len(snap.Windows) != 1 || snap.Windows[0].IsOwnedRun() || snap.Windows[0].TaskName != "hook-s1" {
		t.Errorf("a resumed session in the shell = %+v, want its own row", snap.Windows)
	}
}

func storeFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no launch records in the store: %v", err)
	}
	files := map[string][]byte{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = data
	}
	return files
}

func TestOwnedRun_EscalationNeedsTheRepositoryAndThePullRequest(t *testing.T) {
	escalated, turnDone := watch.StatusSummary{Escalated: 1}, oneDone
	for _, tt := range []struct {
		name, workflow, program string
		hold                    babysit.TargetHold
		owned, window           string
		sum                     watch.StatusSummary
	}{
		{"match", refinerun.WorkflowCIRepair, "done", babysit.TargetHold{Repo: "acme/widget", PR: "42"}, "escalated", "escalated", escalated},
		{"match over unknown", refinerun.WorkflowMergeRepair, "idle", babysit.TargetHold{Repo: ownedRepo, PR: "42"}, "escalated", "escalated", escalated},
		{"still working", refinerun.WorkflowCIRepair, "working", babysit.TargetHold{Repo: ownedRepo, PR: "42"}, "working", "running", oneRunning},
		{"another repository", refinerun.WorkflowCIRepair, "done", babysit.TargetHold{Repo: "acme/other", PR: "42"}, "turn complete", "done", turnDone},
		{"another pull request", refinerun.WorkflowCIRepair, "done", babysit.TargetHold{Repo: ownedRepo, PR: "4"}, "turn complete", "done", turnDone},
		{"an issue with that number", refinerun.WorkflowImplement, "done", babysit.TargetHold{Repo: ownedRepo, PR: "42"}, "turn complete", "done", turnDone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newOwnedWorld(t)
			l := w.launch(42, tt.workflow)
			w.observe()
			w.report(l.address, program(tt.program))
			w.d.applyBabysitAttention(babysitScan{holds: []babysit.TargetHold{tt.hold}})

			snap := w.d.buildSnapshot()
			tt.sum.Total, tt.sum.Failed = 2, 1 // The hold keeps its own alert.
			if row := snap.Windows[0]; row.OwnedStatus != tt.owned || row.Status != tt.window || snap.Summary != tt.sum {
				t.Fatalf("row %+v, summary %+v; want %q and %+v", row, snap.Summary, tt.owned, tt.sum)
			}
		})
	}
}

// entry is the daemon's owned entry of the run at l's address.
func (w *ownedWorld) entry(l ownedLaunch) *ownedEntry {
	w.t.Helper()
	for _, e := range w.d.owned.runs {
		if e.run.Address == l.address {
			return e
		}
	}
	w.t.Fatalf("the daemon tracks no owned run at %s", l.address)
	return nil
}

func TestOwnedRun_WorkflowCompleteComesOnlyFromItsEvidence(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.report(l.address, program("done"))
	w.want("no evidence", "turn complete", "done", oneDone)
	w.entry(l).run.WorkflowComplete = true
	w.want("finished", "workflow complete", "done", oneDone)
	w.report(l.address, program("working"))
	w.want("working again", "working", "running", oneRunning)
}

// A verification replaces the evidence with what the store says, which never
// includes completion: it carries over for the same run and for no other (#1909).
func TestOwnedRun_WorkflowCompleteSurvivesAReverificationButNotANewRun(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.report(l.address, program("done"))
	w.entry(l).run.WorkflowComplete = true
	handle := w.entry(l).run.Handle

	w.view.Epoch++
	w.observe()
	if n := w.coreGets(l.address); n != 2 {
		t.Fatalf("Core gets = %d, want the run verified again in the new epoch", n)
	}
	w.want("verified again", "workflow complete", "done", oneDone)

	// A later launch of the same run replaces its record, so its handle.
	for path := range storeFiles(t, w.dir) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	l = w.launch(42, refinerun.WorkflowRefine)
	w.view.Epoch++
	w.observe()
	w.report(l.address, program("done"))
	if w.entry(l).run.Handle == handle {
		t.Fatal("fixture premise broken: the new run kept the old handle")
	}
	w.want("a new run", "turn complete", "done", oneDone)
}

// -- hook events and Core's own times (#2099) ---------------------------------

const askUser = `,"tool_name":"AskUserQuestion"`

func unixMS(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.UnixMilli())
}

// coreSays publishes a root report as the observer does: the state, when it last
// changed, when work last started and how the last turn ended. A zero time is one
// Core did not send.
func coreSays(state string, at, working time.Time, turnEnd string) func(*herdr.ObservedTerminal) {
	return func(t *herdr.ObservedTerminal) {
		program(state)(t)
		t.StatusMS, t.WorkingMS, t.TurnEnd = unixMS(at), unixMS(working), turnEnd
	}
}

func coreWorking(at time.Time) func(*herdr.ObservedTerminal) {
	return coreSays("working", at, at, "")
}

// idleRun is a published run whose client has reported only its idle prompt, as
// an older client behind a wrapper does.
func idleRun(t *testing.T) (*ownedWorld, ownedLaunch) {
	t.Helper()
	return idleRunOf(t, "claude")
}

// idleRunOf is idleRun for a run and hook events of the given agent.
func idleRunOf(t *testing.T, agent string) (*ownedWorld, ownedLaunch) {
	t.Helper()
	w := newOwnedWorld(t)
	w.client = agent
	l := w.launch(42, refinerun.WorkflowRefine)
	w.observe()
	w.report(l.address, coreSays("idle", w.clock, time.Time{}, ""))
	return w, l
}

func TestOwnedRun_NewerCoreWorkClearsALostQuestion(t *testing.T) {
	// asked is a run with an open question and the time it was asked.
	asked := func(t *testing.T) (*ownedWorld, ownedLaunch, time.Time) {
		t.Helper()
		w, l := idleRun(t)
		w.hook(l, "s1", "PreToolUse", askUser)
		w.want("question", "waiting for input", "need-input", oneWaiting)
		at := w.clock
		w.clock = w.clock.Add(5 * time.Second)
		return w, l, at
	}
	t.Run("work, then done, resync and a subagent's event", func(t *testing.T) {
		w, l, _ := asked(t)
		working := w.clock
		w.report(l.address, coreWorking(working))
		w.want("newer work", "working", "running", oneRunning)

		// Its suppressed event is not evidence about the question's age.
		w.clock = w.clock.Add(time.Second)
		w.hook(l, "s1", "PreToolUse", `,"tool_name":"Bash","agent_id":"child"`)
		w.want("after a subagent's event", "working", "running", oneRunning)

		w.report(l.address, coreSays("done", w.clock, working, "done"))
		w.want("done", "turn complete", "done", oneDone)
		w.view.Epoch++
		w.observe()
		w.want("after a resync", "turn complete", "done", oneDone)
	})
	t.Run("work and done in one flush", func(t *testing.T) {
		w, l, at := asked(t)
		w.report(l.address, coreSays("done", w.clock, at.Add(time.Second), "done"))
		w.want("done after unseen work", "turn complete", "done", oneDone)
	})
	t.Run("work, then an interruption", func(t *testing.T) {
		w, l, _ := asked(t)
		working := w.clock
		w.report(l.address, coreWorking(working))
		w.report(l.address, coreSays("idle", working.Add(time.Second), working, "idle"))
		w.want("interrupted", "interrupted", "unknown", oneStopped)
	})
}

// Every other hook status is as outdated as a question once Core reports newer
// work. Reported background tasks still hold the run.
func TestOwnedRun_NewerCoreWorkOutdatesOtherHookStates(t *testing.T) {
	for _, tt := range []struct {
		name, event, extra, end string
		state                   string
		owned, window           string
		sum                     watch.StatusSummary
	}{
		{"interrupt, then a completed turn", "Interrupt", "", "done", "idle", "turn complete", "done", oneDone},
		{"done, then an interruption", "Stop", "", "idle", "idle", "interrupted", "unknown", oneStopped},
		{"running, then an unseen ending", "UserPromptSubmit", "", "", "idle", "unknown", "unknown", watch.StatusSummary{}},
		{"background tasks", "Stop", `,"background_tasks_active":true`, "done", "done", "working", "running", oneRunning},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, l := idleRun(t)
			w.hook(l, "s1", tt.event, tt.extra)
			working := w.clock.Add(time.Second)
			w.clock = w.clock.Add(5 * time.Second)
			w.report(l.address, coreWorking(working))
			w.report(l.address, coreSays(tt.state, w.clock, working, tt.end))
			w.want(tt.name, tt.owned, tt.window, tt.sum)
		})
	}
}

func TestOwnedRun_AQuestionAfterCoresLastWorkStillWaits(t *testing.T) {
	t.Run("work before the question", func(t *testing.T) {
		w, l := idleRun(t)
		working := w.clock
		w.report(l.address, coreWorking(working))
		w.clock = w.clock.Add(time.Second)
		w.hook(l, "s1", "PreToolUse", askUser)
		w.want("question", "waiting for input", "need-input", oneWaiting)
		w.view.Epoch++
		w.observe()
		w.want("after a resync", "waiting for input", "need-input", oneWaiting)
		// Codex reports done while its question is still open.
		w.report(l.address, coreSays("done", w.clock.Add(time.Second), working, "done"))
		w.want("after done", "waiting for input", "need-input", oneWaiting)
		w.report(l.address, coreSays("idle", w.clock.Add(2*time.Second), working, "done"))
		w.want("after idle", "waiting for input", "need-input", oneWaiting)
	})
	t.Run("work that reaches the daemon after the question", func(t *testing.T) {
		w, l := idleRun(t)
		working := w.clock
		w.clock = w.clock.Add(time.Second)
		w.hook(l, "s1", "PreToolUse", askUser)
		w.report(l.address, coreWorking(working))
		w.want("older work", "waiting for input", "need-input", oneWaiting)
	})
}

// The clock can step back further than the turn is old. The question then reads
// as older than the work that was already running when it was asked, so the
// daemon's own order keeps it: it had seen that work first.
func TestOwnedRun_AClockStepAfterTheWorkIsSeenKeepsTheQuestion(t *testing.T) {
	w, l := idleRun(t)
	turn := w.clock
	w.report(l.address, coreWorking(turn))
	w.want("turn", "working", "running", oneRunning)

	w.clock = turn.Add(-10 * time.Second)
	w.hook(l, "s1", "PreToolUse", askUser)
	w.want("question after the step", "waiting for input", "need-input", oneWaiting)
	w.view.Epoch++
	w.observe()
	w.want("after a resync", "waiting for input", "need-input", oneWaiting)
	w.report(l.address, coreSays("done", turn.Add(time.Second), turn, "done"))
	w.want("done", "waiting for input", "need-input", oneWaiting)

	// Work that starts after the question still clears it.
	w.clock = turn.Add(2 * time.Second)
	w.report(l.address, coreWorking(w.clock))
	w.want("newer work", "working", "running", oneRunning)
}

// A change already there when the daemon first sees the terminal was not seen
// after the question, however the clock has stepped since Core stamped it.
func TestOwnedRun_AFirstSightingNeverOutdatesAQuestion(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	turn := w.clock
	w.clock = turn.Add(-10 * time.Second)
	w.hook(l, "s1", "PreToolUse", askUser)
	w.report(l.address, coreWorking(turn))
	w.want("first sighting", "waiting for input", "need-input", oneWaiting)

	// A further change, seen after the question, still clears it.
	w.clock = turn.Add(2 * time.Second)
	w.report(l.address, coreWorking(turn.Add(time.Second)))
	w.want("newer work", "working", "running", oneRunning)
}

// Known limit: the order needs the daemon to have seen the work. When Core
// stamps the work, the clock then steps back and the question arrives before the
// daemon has seen that work, the work reads as newer and hides a real question.
// This pins the current behavior, which is not the wanted one.
func TestOwnedRun_KnownLimit_AClockStepBeforeTheWorkIsSeenHidesAQuestion(t *testing.T) {
	w, l := idleRun(t)
	stamped := w.clock.Add(time.Second) // Core's time for work not yet published
	w.clock = stamped.Add(-10 * time.Second)
	w.hook(l, "s1", "PreToolUse", askUser)
	w.want("question", "waiting for input", "need-input", oneWaiting)
	w.report(l.address, coreWorking(stamped))
	w.want("the unseen work hides it", "working", "running", oneRunning)
}

// A subagent's question is not answered by newer work of the run: the parent can
// work on while the child waits. Only an applied main-agent event clears it.
func TestOwnedRun_ASubagentsQuestionIsNotOutdatedByCoresWork(t *testing.T) {
	for _, question := range []struct{ event, extra string }{
		{"PermissionRequest", `,"tool_name":"Bash","agent_id":"child"`},
		{"PreToolUse", `,"tool_name":"AskUserQuestion","agent_id":"child"`},
	} {
		t.Run(question.event, func(t *testing.T) {
			w, l := idleRun(t)
			w.hook(l, "s1", "UserPromptSubmit", "") // only the main agent carries the hint
			w.hook(l, "s1", question.event, question.extra)
			w.want("question", "waiting for input", "need-input", oneWaiting)
			// The notification that follows names no agent.
			w.hook(l, "s1", "Notification", `,"notification_type":"permission_prompt"`)

			working := w.clock.Add(time.Second)
			w.clock = w.clock.Add(5 * time.Second)
			w.report(l.address, coreWorking(working))
			w.want("newer work", "waiting for input", "need-input", oneWaiting)
			w.report(l.address, coreSays("done", w.clock, working, "done"))
			w.want("done", "waiting for input", "need-input", oneWaiting)
			w.hook(l, "s1", "PostToolUse", `,"tool_name":"Bash","agent_id":"child"`)
			w.want("the subagent's own event", "waiting for input", "need-input", oneWaiting)

			clearing := "PostToolUse"
			if question.event == "PreToolUse" {
				// The notification keeps the input tool's source (#2127), so
				// another tool's result cannot clear the question; its start does.
				w.hook(l, "s1", clearing, `,"tool_name":"Bash"`)
				w.want("another tool's result", "waiting for input", "need-input", oneWaiting)
				clearing = "PreToolUse"
			}

			w.hook(l, "s1", clearing, `,"tool_name":"Bash"`)
			w.want("a main-agent event", "turn complete", "done", oneDone)

			// The next question is the main agent's, so newer work outdates it again.
			w.hook(l, "s1", "PreToolUse", askUser)
			w.want("main question", "waiting for input", "need-input", oneWaiting)
			w.clock = w.clock.Add(time.Second)
			w.report(l.address, coreWorking(w.clock))
			w.want("newer work over it", "working", "running", oneRunning)
		})
	}
}

// cenci's Claude repair and review workers run `claude -p` behind format-stream,
// which reports working, then done or error, to Core beside the hooks (#2100).
func TestOwnedRun_AClaudeBatchWorkerHasOneStatusFromCoreAndHooks(t *testing.T) {
	for _, tt := range []struct {
		result, owned, window string
		sum                   watch.StatusSummary
	}{
		{"done", "turn complete", "done", oneDone},
		{"error", "failed", "failed", watch.StatusSummary{Failed: 1}},
	} {
		t.Run(tt.result, func(t *testing.T) {
			w := newOwnedWorld(t)
			l := w.launch(42, refinerun.WorkflowCIRepair)
			started := w.clock
			w.report(l.address, coreWorking(started))
			w.want("the formatter's start", "working", "running", oneRunning)
			w.clock = w.clock.Add(time.Second)
			for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"} {
				w.hook(l, "s1", event, `,"tool_name":"Bash"`)
			}
			w.want("the hook's stop before the result", "working", "running", oneRunning)

			w.report(l.address, coreSays(tt.result, w.clock.Add(time.Second), started, tt.result))
			w.want("the result", tt.owned, tt.window, tt.sum)
			w.hook(l, "s1", "SessionEnd", "")
			w.want("the session's end", tt.owned, tt.window, tt.sum)
		})
	}
}

// The same order guards the other states: a time the daemon had already seen
// before the hook event is not newer, whatever the stepped clock says.
func TestOwnedRun_ABackwardClockStepKeepsALaterHookStateOverSeenWork(t *testing.T) {
	t.Run("a completed turn over work already seen", func(t *testing.T) {
		w, l := idleRun(t)
		turn := w.clock
		w.report(l.address, coreWorking(turn))
		w.clock = turn.Add(-10 * time.Second)
		w.hook(l, "s1", "Stop", "")
		w.report(l.address, coreSays("idle", turn.Add(time.Second), turn, "idle"))
		w.want("hook done", "turn complete", "done", oneDone)
	})
	t.Run("a prompt over an interrupted idle already seen", func(t *testing.T) {
		w, l := idleRun(t)
		idle := w.clock.Add(time.Second)
		w.report(l.address, coreSays("idle", idle, time.Time{}, "idle"))
		w.want("interrupted", "interrupted", "unknown", oneStopped)
		w.clock = idle.Add(-10 * time.Second)
		w.hook(l, "s1", "UserPromptSubmit", "")
		w.want("the next prompt", "working", "running", oneRunning)
	})
}

func TestOwnedRun_ATiedOrUnstampedReportKeepsTheQuestion(t *testing.T) {
	for _, tt := range []struct {
		name string
		// later is how far into the millisecond of Core's report the hook event
		// was applied.
		later   time.Duration
		stamped bool
	}{
		{"the same instant", 0, true},
		{"the same millisecond", 400 * time.Microsecond, true},
		{"no status_ms", 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, l := idleRun(t)
			var at time.Time
			if tt.stamped {
				at = w.clock.Add(time.Second)
			}
			w.clock = w.clock.Add(time.Second + tt.later)
			w.hook(l, "s1", "PreToolUse", askUser)
			w.report(l.address, coreWorking(at))
			w.want("tied or unstamped work", "waiting for input", "need-input", oneWaiting)
			// One millisecond later is newer.
			w.report(l.address, coreWorking(w.clock.Add(time.Millisecond)))
			w.want("newer work", "working", "running", oneRunning)
		})
	}
}

// Hook events are never merged by time: each call in one second counts.
func TestOwnedRun_TwoToolCallsInTheSameSecondAreBothApplied(t *testing.T) {
	w, l := idleRun(t)
	w.hook(l, "s1", "PreToolUse", askUser)
	w.want("first question", "waiting for input", "need-input", oneWaiting)
	w.hook(l, "s1", "PostToolUse", askUser)
	w.want("answer", "working", "running", oneRunning)
	w.hook(l, "s1", "PreToolUse", askUser)
	w.want("second question", "waiting for input", "need-input", oneWaiting)

	// Core's work of the answered call, stamped in the second question's millisecond.
	w.report(l.address, coreWorking(w.clock))
	w.want("tied work", "waiting for input", "need-input", oneWaiting)
	w.report(l.address, coreWorking(w.clock.Add(time.Millisecond)))
	w.want("newer work", "working", "running", oneRunning)
}

func TestOwnedRun_InterruptionIsReportedOnlyWhereTheClientSeparatesIt(t *testing.T) {
	for _, client := range []struct {
		app       string
		separates bool
	}{{"claude-code", true}, {"claude", true}, {"codex", true}, {"gemini", false}, {"opencode", false}} {
		for _, end := range []string{"idle", "done", "", "blocked"} {
			owned, window, sum := "unknown", "unknown", watch.StatusSummary{}
			switch {
			case end == "done":
				owned, window, sum = "turn complete", "done", oneDone
			case end == "idle" && client.separates:
				owned, window, sum = "interrupted", "unknown", oneStopped
			}
			t.Run(fmt.Sprintf("%s after %q", client.app, end), func(t *testing.T) {
				w := newOwnedWorld(t)
				l := w.launch(42, refinerun.WorkflowRefine)
				w.observe()
				w.report(l.address, func(t *herdr.ObservedTerminal) {
					coreSays("idle", w.clock, w.clock.Add(-time.Second), end)(t)
					// A turn count rises on every exit from working: no proof.
					t.Status.App, t.Turn = client.app, 1
				})
				w.want("idle", owned, window, sum)
			})
		}
	}
}

func TestOwnedRun_HookAndCoreAgreeOnHowATurnEnded(t *testing.T) {
	// started is a hook session whose prompt Core then reports as work.
	started := func(t *testing.T) (*ownedWorld, ownedLaunch, time.Time) {
		t.Helper()
		w, l := idleRun(t)
		w.hook(l, "s1", "UserPromptSubmit", "")
		working := w.clock.Add(time.Second)
		w.clock = working
		w.report(l.address, coreWorking(working))
		w.clock = w.clock.Add(time.Second)
		return w, l, working
	}
	t.Run("a completed turn of a client that reports idle", func(t *testing.T) {
		w, l, working := started(t)
		w.hook(l, "s1", "Stop", "")
		w.report(l.address, coreSays("idle", w.clock.Add(time.Second), working, "idle"))
		w.want("hook done", "turn complete", "done", oneDone)
	})
	t.Run("an interruption the hooks did not report", func(t *testing.T) {
		w, l, working := started(t)
		w.report(l.address, coreSays("idle", w.clock, working, "idle"))
		w.want("interrupted", "interrupted", "unknown", oneStopped)

		w.clock = w.clock.Add(time.Second)
		w.hook(l, "s1", "UserPromptSubmit", "")
		w.want("the next prompt", "working", "running", oneRunning)
	})
	t.Run("a prompt in the same millisecond as the idle report", func(t *testing.T) {
		w, l, working := started(t)
		w.hook(l, "s1", "UserPromptSubmit", "")
		w.report(l.address, coreSays("idle", w.clock, working, "idle"))
		w.want("tied", "working", "running", oneRunning)
	})
}

// Codex asks through either of the hooks its plugin registers.
func TestOwnedRun_ACodexHookQuestionFollowsCoresOrder(t *testing.T) {
	for _, question := range []struct{ event, extra string }{
		{"PreToolUse", `,"tool_name":"request_user_input"`},
		{"PermissionRequest", `,"tool_name":"Bash"`},
	} {
		t.Run(question.event+" lost its follow-up", func(t *testing.T) {
			w, l := idleRunOf(t, "codex")
			w.hook(l, "s1", question.event, question.extra)
			if row := w.want("question", "waiting for input", "need-input", oneWaiting); row.Agent != "codex" {
				t.Fatalf("agent = %q, want a codex run", row.Agent)
			}
			working := w.clock.Add(time.Second)
			w.clock = w.clock.Add(5 * time.Second)
			w.report(l.address, coreWorking(working))
			w.want("newer work", "working", "running", oneRunning)
			w.report(l.address, coreSays("done", w.clock, working, "done"))
			w.want("done", "turn complete", "done", oneDone)
		})
		t.Run(question.event+" after the last work", func(t *testing.T) {
			w, l := idleRunOf(t, "codex")
			working := w.clock
			w.report(l.address, coreWorking(working))
			w.clock = w.clock.Add(time.Second)
			w.hook(l, "s1", question.event, question.extra)
			w.want("question", "waiting for input", "need-input", oneWaiting)
			// Codex reports done while its question is still open.
			w.report(l.address, coreSays("done", w.clock.Add(time.Second), working, "done"))
			w.want("after done", "waiting for input", "need-input", oneWaiting)
			w.view.Epoch++
			w.observe()
			w.want("after a resync", "waiting for input", "need-input", oneWaiting)
		})
	}
}

func TestOwnedRun_ACodexHookTurnEndsAsItDid(t *testing.T) {
	for _, tt := range []struct {
		name, hook, state, end string
		owned, window          string
		sum                    watch.StatusSummary
	}{
		{"interrupt hook", "Interrupt", "idle", "idle", "interrupted", "unknown", oneStopped},
		{"interruption only Core saw", "", "idle", "idle", "interrupted", "unknown", oneStopped},
		{"stop hook and Core done", "Stop", "done", "done", "turn complete", "done", oneDone},
		{"stop hook over an idle report", "Stop", "idle", "idle", "turn complete", "done", oneDone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, l := idleRunOf(t, "codex")
			w.hook(l, "s1", "UserPromptSubmit", "")
			working := w.clock.Add(time.Second)
			w.clock = working
			w.report(l.address, coreWorking(working))
			w.want("turn", "working", "running", oneRunning)
			w.clock = w.clock.Add(time.Second)
			if tt.hook != "" {
				w.hook(l, "s1", tt.hook, "")
			}
			w.report(l.address, coreSays(tt.state, w.clock.Add(time.Second), working, tt.end))
			w.want("ended", tt.owned, tt.window, tt.sum)
		})
	}
}

// A client that sends Core no report (Codex batch, or a Claude batch run that
// format-stream does not wrap) has its hooks as the only status source.
func TestOwnedRun_WithoutACoreReportTheStatusIsTheHooks(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			w := newOwnedWorld(t)
			w.client = agent
			l := w.launch(42, refinerun.WorkflowRefine)
			w.report(l.address, func(t *herdr.ObservedTerminal) { t.Status, t.Reported = nil, false })
			w.want("no report", "unknown", "unknown", watch.StatusSummary{})
			w.hook(l, "s1", "UserPromptSubmit", "")
			w.want("prompt", "working", "running", oneRunning)
			w.hook(l, "s1", "PermissionRequest", `,"tool_name":"Bash"`)
			w.want("question", "waiting for input", "need-input", oneWaiting)
			w.hook(l, "s1", "PostToolUse", `,"tool_name":"Bash"`)
			w.want("answer", "working", "running", oneRunning)
			w.hook(l, "s1", "Stop", "")
			if row := w.want("turn over", "turn complete", "done", oneDone); row.Agent != agent {
				t.Errorf("agent = %q, want %q", row.Agent, agent)
			}
		})
	}
}

func TestOwnedRun_AHelperDoneNeverCompletesItsParentsTurn(t *testing.T) {
	for _, tt := range []struct {
		name, state, end string
		owned, window    string
		sum              watch.StatusSummary
	}{
		{"working parent", "working", "", "working", "running", oneRunning},
		{"idle parent before any turn", "idle", "", "unknown", "unknown", watch.StatusSummary{}},
		{"interrupted parent", "idle", "idle", "interrupted", "unknown", oneStopped},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newOwnedWorld(t)
			l := w.launch(42, refinerun.WorkflowRefine)
			w.observe()
			w.report(l.address, func(t *herdr.ObservedTerminal) {
				coreSays(tt.state, w.clock, time.Time{}, tt.end)(t)
				t.Records = herdr.Records{"child": {App: "claude-code", State: "done"}}
			})
			w.want(tt.name, tt.owned, tt.window, tt.sum)
		})
	}
}

// Dispatch reads a "stopped" row as a dead worker. An interrupted client still
// sits at its prompt, so its row reads "stopped" only once its process is proven
// to have finished.
func TestOwnedRun_AnInterruptedRunReadsStoppedOnlyOnceItsTerminalFinished(t *testing.T) {
	for source, interrupt := range map[string]func(*ownedWorld, ownedLaunch){
		"Core idle": func(w *ownedWorld, l ownedLaunch) {
			w.report(l.address, coreSays("idle", w.clock, w.clock.Add(-time.Second), "idle"))
		},
		"hook Interrupt": func(w *ownedWorld, l ownedLaunch) { w.hook(l, "s1", "Interrupt", "") },
	} {
		for ended, window := range map[string]string{"finished": "stopped", "lost": "unknown"} {
			t.Run(source+" then "+ended, func(t *testing.T) {
				w, l := idleRun(t)
				interrupt(w, l)
				w.want("interrupted", "interrupted", "unknown", oneStopped)
				term := w.core[l.address]
				term.State = ended
				w.core[l.address] = term
				w.report(l.address, func(t *herdr.ObservedTerminal) { t.State = ended })
				w.want("ended", "interrupted", window, oneStopped)
				w.view.Epoch++
				w.observe()
				w.want("after a resync", "interrupted", window, oneStopped)
				w.view.Stale = true
				w.observe()
				// A hook session gets its own row back meanwhile.
				if rows := w.ownedRows(); len(rows) != 0 {
					t.Fatalf("stale view: owned rows = %+v, want none", rows)
				}
				w.view.Stale = false
				w.view.Epoch++
				w.observe()
				w.want("after the outage", "interrupted", window, oneStopped)
			})
		}
	}
}
