package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/closecmd"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func twoCores() herdr.Observation {
	return herdr.Observation{
		Endpoint: "/private/secret.sock", Updated: time.Now().UTC(),
		Machines: map[string]herdr.Machine{
			"":     {ID: "secret-host", State: "connected"},
			"box":  {Name: "box", ID: "secret-peer", State: "connected"},
			"away": {Name: "away", ID: "secret-third", State: "needs_login"},
		},
		Terminals: map[string]herdr.ObservedTerminal{
			"t3": {Address: "t3", CreatedMS: 12, State: "live", PID: 12, Status: &herdr.Report{App: "codex", State: "idle"}},
			"box/t3": {Address: "box/t3", CreatedMS: 12, State: "live", PID: 12,
				Status: &herdr.Report{App: "claude-code", State: "working"}, Labels: herdr.Labels{Cenci: "42-refine", Repo: "0123456789abcdef0123456789abcdef"},
				Records: herdr.Records{"secret-id": {App: "codex", State: "blocked"}, "secret-id2": {App: "codex", State: "failed"}}},
			"box/t1":  {Address: "box/t1", CreatedMS: 42, PID: 31, State: "live", Name: "reader", Foreground: &herdr.Process{Name: "codex", PID: 19}},
			"away/t3": {Address: "away/t3", CreatedMS: 10, PID: 17, State: "live", Status: &herdr.Report{App: "pi", State: "done"}},
		},
	}
}

// Exercise the daemon loop, cached Unix socket broadcast and operational close
// consumer together. No hook, tmux session or launch record exists for any of the
// observers: these pins cover unowned terminals, which stay display-only. A
// terminal a verified record owns gets a window (herdrowned_test.go).
func TestHerdrBroadcast(t *testing.T) {
	dir, err := os.MkdirTemp("", "obs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "watch.sock")
	srv, err := ipc.NewServer(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	d := newTestDaemon(&tmuxtest.MockClient{})
	updates := make(chan herdr.Observation, 4)
	d.cfg.SweepInterval = time.Hour
	d.ipc, d.herdrEvents = srv, updates
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go srv.Accept(ctx)
	done := make(chan error, 1)
	go func() { done <- d.loop(ctx, nil) }()
	v := twoCores()
	updates <- v
	snap := awaitSnapshot(t, path, "two Core agents called t3", func(s *watch.StateSnapshot) bool { return s.Herdr != nil })
	h := snap.Herdr
	if h.Stale || h.Total != 3 || h.Attention != 1 || h.RefreshedAt != v.Updated.Format(time.RFC3339) || len(h.Machines) != 3 {
		t.Fatalf("unexpected summary: %+v", h)
	}
	local, away, box := h.Machines[0], h.Machines[1], h.Machines[2]
	if !local.Local || local.Name != "local" || local.Total != 1 || len(local.Agents) != 1 || local.Agents[0].Terminal != "t3" || local.Agents[0].Status != "idle" {
		t.Fatalf("local: %+v", local)
	}
	if away.State != "needs_login" || !away.Stale || away.Total != 0 || len(away.Agents) != 1 || !away.Agents[0].Stale || away.Agents[0].Status != "unknown" {
		t.Fatalf("offline completion appeared fresh: %+v", away)
	}
	if box.Name != "box" || box.Local || box.Stale || box.Total != 2 || box.Attention != 1 || len(box.Agents) != 4 {
		t.Fatalf("remote helper inflated counts: %+v", box)
	}
	root, child, child2, silent := box.Agents[0], box.Agents[1], box.Agents[2], box.Agents[3]
	if root.Name != "42-refine" || root.RepoKey != "0123456789abcdef0123456789abcdef" || root.Agent != "claude-code" || root.Terminal != "box/t3" || root.Helper || root.Status != "working" ||
		!child.Helper || !child2.Helper || child.Terminal != root.Terminal || child.Status != "blocked" || child2.Status != "failed" ||
		silent.Terminal != "box/t1" || silent.Agent != "codex" || silent.Status != "unknown" || silent.Name != "reader" {
		t.Fatalf("lost or mis-ordered rows: %+v", box)
	}
	ids := map[string]bool{}
	for _, a := range append(box.Agents, local.Agents...) {
		if len(a.ID) != 32 || ids[a.ID] {
			t.Fatalf("duplicate/missing identity: %+v", a)
		}
		ids[a.ID] = true
	}
	data, err := json.Marshal(snap)
	if err != nil || strings.Contains(string(data), "secret") {
		t.Fatalf("private Core evidence crossed IPC: %s (%v)", data, err)
	}
	if len(snap.Windows) != 0 || snap.Summary != (watch.StatusSummary{}) || !reflect.DeepEqual(snap.Dispatch, d.dispatch) {
		t.Fatalf("unowned Core terminals changed operational state: %+v", snap)
	}
	killer := &fakeKiller{}
	if state := worktreeclean.SnapshotLiveState(snap, nil); len(state.BusyTickets) != 0 || len(state.WindowTickets) != 0 || state.SnapshotErr != nil {
		t.Fatalf("remote work changed the prune guard: %+v", state)
	}
	for _, force := range []bool{false, true} {
		decisions, err := closecmd.Run(closecmd.Opts{Target: "42", Force: force, Killer: killer,
			ReadSnapshot:  func(string) (*watch.StateSnapshot, error) { return snap, nil },
			Guard:         func(string) (bool, string) { t.Fatal("consulted PR supervision"); return false, "" },
			KillProcesses: func(string, string) error { t.Fatal("attempted process kill"); return nil },
			Register:      func(watch.WindowState) error { t.Fatal("scheduled a close"); return nil },
		})
		if err != nil || len(decisions) != 0 || len(killer.killed) != 0 {
			t.Fatalf("foreign close decision: %v %v", decisions, err)
		}
	}
	v.Stale = true
	updates <- v
	stale := awaitSnapshot(t, path, "stale Core", func(s *watch.StateSnapshot) bool { return s.Herdr != nil && s.Herdr.Stale }).Herdr
	if stale.Total != 0 || stale.Attention != 0 || stale.RefreshedAt != h.RefreshedAt || !stale.Machines[2].Agents[0].Stale || stale.Machines[2].Agents[0].Status != "unknown" {
		t.Fatalf("stale counts or evidence: %+v", stale)
	}
	v.Stale = false
	updates <- v
	got := awaitSnapshot(t, path, "reconnected Core", func(s *watch.StateSnapshot) bool { return s.Herdr != nil && !s.Herdr.Stale })
	if !reflect.DeepEqual(got.Herdr, h) {
		t.Fatalf("duplicates or changed identity on reconnect: %+v", got.Herdr)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon stalled")
	}
	if d.herdrScope != herdr.TerminalScope(v.Endpoint) || len(d.sessions) != 0 || len(d.worktreeWindowDirs()) != 0 || d.buildSnapshot().Herdr != nil || len(d.killer.(*fakeKiller).killed) != 0 {
		t.Fatal("viewer leaked into operational session, cleanup or authorization state")
	}
}

func TestHerdrForegroundDiscoveryKeepsFocusIdentity(t *testing.T) {
	v := twoCores()
	program := v.Terminals["t3"]
	program.Records = herdr.Records{"child": {App: "codex", State: "blocked"}}
	rows := func(pid uint32) []watch.HerdrAgent {
		if pid != 0 {
			program.Foreground = &herdr.Process{PID: pid}
		}
		v.Terminals["t3"] = program
		return projectHerdr(v).Machines[0].Agents
	}
	// Core may publish the first report before its foreground sample.
	before, same, next := rows(0), rows(program.PID), rows(program.PID+1)
	if len(before) != 2 || before[0].Helper || !before[1].Helper || !reflect.DeepEqual(before, same) {
		t.Fatalf("discovering the terminal's own PID changed a root or helper: %v -> %v", before, same)
	}
	if len(next) != 2 || next[0].ID == before[0].ID || next[1].ID == before[1].ID {
		t.Fatalf("replacement process inherited a previous focus target: %v -> %v", before, next)
	}
}

func TestHerdrDisplayLifecycle(t *testing.T) {
	v := twoCores()
	rows := func() []watch.HerdrAgent { return projectHerdr(v).Machines[0].Agents }
	prior := rows()[0].ID
	a := v.Terminals["t3"]
	a.Status = &herdr.Report{App: "codex", State: "done"}
	a.Turn++
	v.Terminals["t3"] = a
	if got := rows()[0]; got.ID != prior || got.Status != "done" {
		t.Fatalf("turn replaced program: %+v", got)
	}
	a.PID++
	v.Terminals["t3"] = a
	if rows()[0].ID == prior {
		t.Fatal("new process kept focus identity")
	}
	a.Status = nil
	a.Reported = true
	v.Terminals["t3"] = a
	if len(rows()) != 0 {
		t.Fatal("cleared report on plain shell looked active")
	}
	a.Reported = false
	a.Records = herdr.Records{"one": {App: "opencode", State: "blocked"}}
	v.Terminals["t3"] = a
	if got := rows(); len(got) != 1 || !got[0].Helper || projectHerdr(v).Machines[0].Attention != 1 {
		t.Fatalf("helper without a root report: %+v", got)
	}
	a.Records = nil
	a.Template = "codex"
	v.Terminals["t3"] = a
	if got := rows()[0]; got.Status != "unknown" || got.Stale || got.Agent != "codex" {
		t.Fatalf("silent client: %+v", got)
	}
	a.State = "lost"
	v.Terminals["t3"] = a
	if got := rows()[0]; !got.Stale || got.Status != "unknown" || projectHerdr(v).Machines[0].Total != 0 {
		t.Fatalf("lost client counted: %+v", got)
	}
	a.State = "finished"
	v.Terminals["t3"] = a
	if len(rows()) != 0 {
		t.Fatal("finished client still visible")
	}
	delete(v.Machines, "box")
	h := projectHerdr(v)
	if len(h.Machines) != 2 || h.Total != 0 || len(h.Machines[0].Agents) != 0 {
		t.Fatalf("removed machine survived: %+v", h)
	}
	if got := projectHerdr(herdr.Observation{Stale: true}); !got.Stale || got.RefreshedAt != "" || got.Machines == nil {
		t.Fatalf("initially unavailable Core: %+v", got)
	}
}

func TestHerdrOrderOnLimitedDisplays(t *testing.T) {
	v := twoCores()
	v.Terminals["box/t3"].Records["third"] = herdr.Report{App: "pi", State: "done"}
	agents := projectHerdr(v).Machines[2].Agents
	if agents[1].Status != "blocked" || agents[2].Status != "failed" || agents[3].Status != "done" {
		t.Fatalf("attention hidden behind completed helper: %+v", agents)
	}
}
