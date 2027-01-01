package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/status"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const hookScope = "1234567890abcdef1234567890abcdef"

func TestHerdrWidgetDropsDoneRunsOnlyWhenTheirTerminalFinishes(t *testing.T) {
	w := newOwnedWorld(t)
	first := w.launch(42, refinerun.WorkflowRefine)
	second := w.launch(43, refinerun.WorkflowImplement)
	w.observe()
	w.report(first.address, program("done"))
	w.report(second.address, program("done"))
	w.entry(second).run.WorkflowComplete = true

	path := shortSocketPath(t)
	srv, err := ipc.NewServer(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	go srv.Accept(t.Context())
	w.d.ipc = srv
	check := func(text string, count int) {
		t.Helper()
		w.d.broadcast()
		snap := awaitSnapshot(t, path, text, func(s *watch.StateSnapshot) bool {
			return s.Herdr != nil && s.Herdr.Total == count
		})
		out := status.Format(snap, status.Config{SymbolDone: "✓"})
		if out.Text != text || out.SessionCount == nil || *out.SessionCount != count || len(out.OwnedRuns) != count {
			t.Fatalf("want %q and %d sessions, got %+v", text, count, out)
		}
		if count < 2 && strings.Contains(out.Tooltip, first.key.TerminalName()) {
			t.Errorf("closed tab in tooltip: %q", out.Tooltip)
		}
		if count == 0 && out.Class == "done" {
			t.Error("closed tabs still set the widget color")
		}
		if snap.Summary.Done != 2 || len(status.ForDisplay(snap).OwnedRuns()) != 2 {
			t.Error("both outcomes must remain available to status")
		}
	}
	check("Herdr 2", 2)
	w.report(first.address, func(t *herdr.ObservedTerminal) { t.State = "finished" })
	check("Herdr 1", 1)
	w.report(second.address, func(t *herdr.ObservedTerminal) { t.State = "finished" })
	check("Herdr 0", 0)
}

func TestHerdrTruncatedHelperDoesNotDoubleCountHook(t *testing.T) {
	v := twoCores()
	delete(v.Machines, "box")
	delete(v.Machines, "away")
	a := v.Terminals["t3"]
	a.Status.State = "working"
	a.Records = herdr.Records{"one": {App: "codex", State: "blocked"}}
	v.Terminals["t3"] = a
	s := watch.StateSnapshot{
		Windows: []watch.WindowState{{Agent: "codex", HerdrTerminal: "t3", Status: "need-input"}},
		Summary: watch.StatusSummary{Total: 1, NeedInput: 1}, Herdr: projectHerdr(v),
	}
	// Leave room for only the root and the truncation marker.
	s.Herdr.Truncated = true
	s.Herdr.Machines[0].Agents = s.Herdr.Machines[0].Agents[:1]
	base, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	s.Windows[0].TaskName = strings.Repeat("x", 65535-len(base))
	s.Herdr = projectHerdr(v)
	path := shortSocketPath(t)
	srv, err := ipc.NewServer(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	go srv.Accept(t.Context())
	srv.Broadcast(s)
	got := awaitSnapshot(t, path, "truncated Core", func(s *watch.StateSnapshot) bool { return s.Herdr != nil })
	out := status.Format(got, status.Config{SymbolNeedInput: "!"})
	if !got.Herdr.Truncated || out.SessionCount == nil || *out.SessionCount != 1 || out.Text != "Herdr 1 ! 1 ?" {
		t.Fatalf("expected one terminal needing attention, got %q with %d unmatched windows", out.Text, len(status.ForDisplay(got).Windows))
	}
}

// An older hook-enabled client in an owned terminal is the same work as the run:
// one window, one count, and one Core row in every display (#1907).
func TestHerdrHookOnAnOwnedTerminalIsCountedOnce(t *testing.T) {
	w := newOwnedWorld(t)
	l := w.launch(42, refinerun.WorkflowRefine)
	w.hook(l, "s1", "UserPromptSubmit", "") // Before the daemon knows the run.
	w.observe()
	w.hook(l, "s1", "PostModelSwitch", `,"from_model":"opus","to_model":"sonnet"`)
	w.hook(l, "s1", "PostModelSwitch", `,"from_model":"sonnet","to_model":"haiku","agent_id":"child","agent_type":"Explore"`)
	w.hook(l, "s1", "PreToolUse", `,"tool_name":"AskUserQuestion"`)

	row := w.want("hook and Core", "waiting for input", "need-input", oneWaiting)
	if row.WindowName != l.key.TerminalName() || row.TaskName != "hook-s1" || row.Model != "sonnet" || len(row.ModelSwitches) != 2 {
		t.Errorf("merged row = %+v, want the run with its hook's task, model and switches", row)
	}
	snap := w.d.buildSnapshot()
	snap.Herdr = w.d.herdrView
	view := status.ForDisplay(&snap)
	if len(view.Windows) != 0 || !view.Hooks[l.address].IsOwnedRun() || view.Herdr.Machines[0].Agents[0].LocalStatus != "need-input" {
		t.Errorf("display = %+v, want the row paired with its Core terminal", view)
	}

	// A hint alone is no proof: another agent's session stays its own row.
	newRawFeeder(t, w.d)(`{"event_type":"UserPromptSubmit","session_id":"s2","agent":"codex","herdr_terminal":"` + l.address + `","herdr_scope":"` + herdr.TerminalScope(ownedCore) + `"}`)
	w.drain()
	if got := w.d.buildSnapshot().Summary; got != (watch.StatusSummary{Total: 2, Running: 1, NeedInput: 1}) {
		t.Errorf("summary with a foreign session = %+v", got)
	}
	delete(w.d.sessions, "s2")

	// With no provable run the hook session is an ordinary row again.
	w.view.Stale = true
	w.observe()
	snap = w.d.buildSnapshot()
	if len(snap.Windows) != 1 || snap.Windows[0].IsOwnedRun() || snap.Windows[0].TaskName != "hook-s1" || snap.Summary != (watch.StatusSummary{Total: 1, NeedInput: 1}) {
		t.Errorf("stale Core = %+v, %+v; want the hook session's own row", snap.Windows, snap.Summary)
	}
}

func TestHerdrHookDoesNotFollowTerminalReuse(t *testing.T) {
	for _, change := range []string{"new foreground process", "root disappears", "switch Core"} {
		t.Run(change, func(t *testing.T) {
			isolateModelSwitchEnv(t)
			d := newTestDaemon(&tmuxtest.MockClient{})
			scope := herdr.TerminalScope(twoCores().Endpoint)
			send := newRawFeeder(t, d)
			send(`{"event_type":"UserPromptSubmit","session_id":"old","task_name":"42-refine","agent":"codex"}`)
			send(`{"event_type":"PreToolUse","tool_name":"request_user_input","session_id":"old","task_name":"42-refine","agent":"codex","herdr_terminal":"t3","herdr_scope":"` + scope + `"}`)
			send(`{"event_type":"PostModelSwitch","session_id":"old","agent":"codex","from_model":"a","to_model":"b"}`)

			path := shortSocketPath(t)
			srv, err := ipc.NewServer(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			go srv.Accept(t.Context())
			updates := make(chan herdr.Observation, 1)
			events := make(chan ipc.HookEvent, 1)
			d.cfg.SweepInterval = time.Hour
			d.ipc, d.herdrEvents, d.events = srv, updates, events
			startLoop(t, d)
			tick := time.Now().UTC().Add(-10 * time.Second)
			observe := func(v herdr.Observation) *watch.StateSnapshot {
				t.Helper()
				tick = tick.Add(time.Second)
				v.Updated = tick
				updates <- v
				return awaitSnapshot(t, path, "Core refresh", func(s *watch.StateSnapshot) bool {
					return s.Herdr != nil && s.Herdr.RefreshedAt == v.Updated.Format(time.RFC3339)
				})
			}
			first := twoCores()
			a := first.Terminals["t3"]
			a.Foreground = &herdr.Process{Name: "codex", PID: 31}
			first.Terminals["t3"] = a
			checkMatch := func(v herdr.Observation) {
				t.Helper()
				view := status.ForDisplay(observe(v))
				if len(view.Windows) != 0 || view.Hooks["t3"].TaskName != "42-refine" || view.Herdr.Machines[0].Agents[0].LocalStatus != "need-input" {
					t.Fatalf("lost original hook: %+v", view)
				}
			}
			// A hook can arrive before Core reports the new foreground app.
			before := twoCores()
			before.Terminals["t3"].Status.App = "claude-code"
			if view := status.ForDisplay(observe(before)); len(view.Hooks) != 0 {
				t.Fatal("joined a different foreground app")
			}
			checkMatch(first)
			stale := first
			stale.Stale = true
			observe(stale)
			checkMatch(first)

			// A crash can leave the old hook alive until its paneless TTL.
			next := twoCores()
			switch change {
			case "new foreground process":
				a.Foreground = &herdr.Process{Name: "codex", PID: 32}
			case "root disappears":
				gap := twoCores()
				delete(gap.Terminals, "t3")
				observe(gap)
			case "switch Core":
				other := twoCores()
				other.Endpoint = "/another/core.sock"
				observe(other)
			}
			next.Terminals["t3"] = a
			snap := observe(next)
			view := status.ForDisplay(snap)
			if len(view.Hooks) != 0 || len(view.Windows) != 1 || view.Herdr.Machines[0].Agents[0].LocalStatus != "" {
				t.Fatalf("replacement inherited old hook: %+v", view)
			}
			if w := windowByTask(snap, "42-refine"); w == nil || w.HerdrTerminal != "" || w.Status != "need-input" ||
				len(w.ModelSwitches) != 1 || snap.Summary != (watch.StatusSummary{NeedInput: 1, Total: 1}) {
				t.Fatalf("changed operational session or kept expired hint: %+v", snap)
			}

			events <- ipc.HookEvent{EventType: "UserPromptSubmit", Agent: "codex", SessionID: "new", TaskName: "7-plan", HerdrTerminal: "t3", HerdrScope: scope}
			view = status.ForDisplay(awaitSnapshot(t, path, "replacement hook", func(s *watch.StateSnapshot) bool { return len(s.Windows) == 2 }))
			if len(view.Windows) != 1 || view.Windows[0].TaskName != "42-refine" || view.Hooks["t3"].TaskName != "7-plan" {
				t.Fatalf("new hook must match independently: %+v", view)
			}
		})
	}
}

func TestHerdrHookDisplayHint(t *testing.T) {
	mc := &tmuxtest.MockClient{}
	d := newTestDaemon(mc)
	d.cfg.Verbose = true
	logs := captureLog(t)
	send := newRawFeeder(t, d)
	const event = `{"event_type":"UserPromptSubmit","session_id":"local","agent":"codex","task_name":"42-refine"`
	const hint = `,"herdr_terminal":"t3","herdr_scope":"` + hookScope + `"`
	send(`{"event_type":"UserPromptSubmit"` + hint + `}`)
	if got := d.buildSnapshot(); len(got.Windows) != 0 {
		t.Fatal("terminal alone created a session")
	}
	send(event + hint + `}`)
	check := func(want string) {
		t.Helper()
		s := d.buildSnapshot()
		if len(s.Windows) != 1 || s.Summary.Total != 1 || s.Summary.Running != 1 {
			t.Fatalf("changed local tracking: %+v", s)
		}
		w := s.Windows[0]
		if w.HerdrTerminal != want || w.PaneID != "" || w.Session != "" || w.Socket != "" || w.WindowName != "42-refine" {
			t.Fatalf("got %+v, want paneless hint %q and original join key", w, want)
		}
		if data := snapshotJSON(t, d); strings.Contains(data, hookScope) || strings.Contains(data, "herdr_scope") {
			t.Fatalf("endpoint fingerprint on broadcast: %s", data)
		}
	}
	check("") // No Core selected yet.
	d.herdrScope = hookScope
	check("t3")
	d.herdrScope = "abcdefabcdefabcdefabcdefabcdefab"
	check("") // Another Core can also have a t3.
	d.herdrScope = hookScope
	send(event + `,"agent_id":"child","herdr_terminal":"t7","herdr_scope":"` + hookScope + `"}`)
	check("t3")
	send(event + `,"herdr_terminal":"t9","herdr_scope":"` + hookScope + `"}`)
	check("t9")
	send(event + `}`)
	check("")
	for _, invalid := range []string{
		`"herdr_terminal":"unsafe/t3","herdr_scope":"` + hookScope + `"`,
		`"herdr_terminal":"t12345678901234","herdr_scope":"` + hookScope + `"`,
		`"herdr_terminal":"t3","herdr_scope":"/private/unsafe.sock"`,
		`"herdr_terminal":"t3"`,
		`"tmux_socket":"invalid","herdr_terminal":"t3","herdr_scope":"` + hookScope + `"`,
	} {
		send(event + hint + `}`)
		check("t3")
		send(event + "," + invalid + `}`)
		check("")
	}
	if strings.Contains(logs.String(), "unsafe") || !strings.Contains(logs.String(), "herdr_terminal") {
		t.Fatalf("want a redacted diagnostic: %s", logs)
	}
	if mc.ListCalls != 0 || len(mc.Renames)+len(mc.WindowOpts) != 0 {
		t.Fatal("Herdr hints triggered tmux calls")
	}
}

func TestHerdrHookHintClearedOnPaneAndBind(t *testing.T) {
	for _, bind := range []bool{false, true} {
		e := newBindEnv(t)
		e.d.herdrScope = hookScope
		send := newRawFeeder(t, e.d)
		const hint = `{"event_type":"UserPromptSubmit","session_id":"first","task_name":"first","agent":"codex","herdr_terminal":"t3","herdr_scope":"` + hookScope + `"}`
		send(hint)
		if w := entryByTask(t, e.d.buildSnapshot(), "first"); w.HerdrTerminal != "t3" {
			t.Fatalf("no initial hint: %+v", w)
		}
		if bind {
			e.mustBind(t, "first", paneB)
		} else {
			e.event("PreToolUse", "first", paneB, livePID)
		}
		send(hint) // A late paneless event cannot supersede a pane.
		if w := entryByTask(t, e.d.buildSnapshot(), "first"); w.HerdrTerminal != "" || w.PaneID != paneB {
			t.Fatalf("bind=%v: stale hint on tmux window: %+v", bind, w)
		}
		e.event("UserPromptSubmit", "second", stalePane, livePID)
		e.mustBind(t, "second", paneB)
		if w := entryByTask(t, e.d.buildSnapshot(), "first"); w.HerdrTerminal != "" || w.PaneID != "" {
			t.Fatalf("bind=%v: hint revived after detach: %+v", bind, w)
		}
	}
}
