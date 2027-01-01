package main_test

import (
	"encoding/json"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func TestHerdrRemoteOnlyStatusAndWidgets(t *testing.T) {
	w := newBabysitWorld(t)
	refreshed := time.Now().UTC().Format(time.RFC3339)
	socket := w.broadcast(watch.StateSnapshot{Herdr: &watch.HerdrView{
		Total: 1, Attention: 1, RefreshedAt: refreshed,
		Machines: []watch.HerdrMachine{
			{Name: "box", State: "connected", Total: 1, Attention: 1, Agents: []watch.HerdrAgent{
				{ID: "a1", Terminal: "box/t3", Agent: "codex", Name: "42-refine", Status: "working"},
				{ID: "a2", Terminal: "box/t3", Agent: "codex", Name: "review", Status: "blocked", Helper: true},
			}},
			{Name: "lab", State: "needs_login", Stale: true, Agents: []watch.HerdrAgent{
				{ID: "b1", Terminal: "lab/t3", Agent: "claude", Status: "unknown", Stale: true},
			}},
		},
	}})
	human := w.run("", "status", "-socket", socket, "-event-socket", w.root+"/none.sock")
	if human.code != 0 {
		t.Fatal(human)
	}
	for _, want := range []string{"Herdr", "1 need", refreshed, "box/t3", "42-refine", "codex", "helper", "lab/t3", "stale", "login", "(unknown)"} {
		if !strings.Contains(human.stdout, want) {
			t.Errorf("missing %q in status:\n%s", want, human.stdout)
		}
	}
	for _, sub := range []string{"widget-json", "waybar"} {
		r := w.run("", sub, "-socket", socket, "-symbol-input", "!")
		var got struct {
			Text, Class, Alt, Tooltip string
			LocalText                 *string         `json:"local_text"`
			LocalTooltip              *string         `json:"local_tooltip"`
			Herdr                     watch.HerdrView `json:"herdr"`
		}
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil {
			t.Fatalf("%s: expected widget JSON for a remote-only snapshot, got %+v", sub, r)
		}
		if got.Alt != "active" || got.Class != "need-input" || got.Text != "! 1" ||
			got.LocalText == nil || *got.LocalText != "" || got.LocalTooltip == nil || *got.LocalTooltip != "" {
			t.Errorf("%s: wrong indicators: %s", sub, r.stdout)
		}
		if got.Herdr.Total != 1 || got.Herdr.Attention != 1 || got.Herdr.RefreshedAt != refreshed ||
			len(got.Herdr.Machines) != 2 || got.Herdr.Machines[0].Attention != 1 || len(got.Herdr.Machines[0].Agents) != 2 ||
			!got.Herdr.Machines[0].Agents[1].Helper || got.Herdr.Machines[0].Agents[1].Status != "blocked" ||
			got.Herdr.Machines[1].State != "needs_login" || !got.Herdr.Machines[1].Stale {
			t.Errorf("%s: missing per-machine state: %+v", sub, got.Herdr)
		}
		lines := strings.Split(got.Tooltip, "\n")
		if len(lines) != 6 || !strings.Contains(lines[0], refreshed) || !strings.Contains(lines[1], "1 needing attention") ||
			!strings.Contains(lines[2], "box/t3") || !strings.HasSuffix(lines[2], "(running)") ||
			!strings.Contains(lines[3], "helper") || !strings.HasSuffix(lines[3], "(need-input)") ||
			!strings.Contains(lines[4], "lab") || !strings.Contains(lines[4], "login") ||
			!strings.Contains(lines[5], "lab/t3") || !strings.Contains(lines[5], "login") || !strings.HasSuffix(lines[5], "(unknown)") {
			t.Errorf("%s: bad Linux widget rows: %q", sub, got.Tooltip)
		}
	}
	if w.ghCalls() != 0 {
		t.Fatal("reading Herdr status reached GitHub")
	}
}

// Owned runs (#1908).

const (
	ownedRunName    = "42-implement-d782c874"
	ownedRunRepoKey = "abcdef0123456789abcdef0123456789"
	ownedPairedLine = "Herdr t3 - " + ownedRunName + " (claude) · owned implement, waiting for input (need-input)"
	ownedAloneLine  = "(no session) - 43-refine-abcdef12 (codex) · owned refine, workflow complete (done)"
)

// ownedStatusSnapshot has an owned run paired with a Core terminal, an owned run
// with no terminal, an ordinary tmux session and a dispatch alert.
func ownedStatusSnapshot() watch.StateSnapshot {
	return watch.StateSnapshot{
		Windows: []watch.WindowState{
			{
				WindowName: ownedRunName, TaskName: "prompt fragment", Agent: "claude", Status: "need-input",
				HerdrTerminal: "t3", Owned: watch.OwnedHerdr, OwnedStatus: "waiting for input",
				Workflow: "implement", Model: "claude-opus-5-5", RepoKey: ownedRunRepoKey, ModelSwitchesMore: 3,
			},
			{
				WindowName: "43-refine-abcdef12", Agent: "codex", Status: "done", Owned: watch.OwnedHerdr,
				OwnedStatus: "workflow complete", Workflow: "refine", RepoKey: ownedRunRepoKey,
			},
			{
				Session: "work", WindowIndex: "2", WindowName: "77-implement", Agent: "codex", Status: "running",
				Socket: "/tmp/host-secret/tmux", SessionID: "secret-session-id", Association: watch.AssociationUnproven,
			},
			{WindowName: "7-implement", Status: "failed"},
		},
		Summary: watch.StatusSummary{Total: 4, Running: 1, NeedInput: 1, Done: 1, Failed: 1},
		Herdr: &watch.HerdrView{Total: 1, RefreshedAt: time.Now().UTC().Format(time.RFC3339), Machines: []watch.HerdrMachine{{
			Name: "local", Local: true, State: "connected", Total: 1, Agents: []watch.HerdrAgent{
				{ID: "a1", Terminal: "t3", Agent: "claude-code", Name: ownedRunName, Status: "working", RepoKey: ownedRunRepoKey},
			},
		}}},
	}
}

// lostTerminalSnapshot is an owned run whose Core terminal is only a stale row.
func lostTerminalSnapshot() watch.StateSnapshot {
	snap := ownedStatusSnapshot()
	snap.Windows = snap.Windows[:1]
	snap.Windows[0].Status, snap.Windows[0].OwnedStatus = "stopped", "interrupted"
	snap.Summary = watch.StatusSummary{Total: 1, Stopped: 1}
	snap.Herdr.Total = 0
	snap.Herdr.Machines[0].Total = 0
	snap.Herdr.Machines[0].Agents[0].Stale = true
	return snap
}

type statusJSON struct {
	Daemon struct {
		Running bool `json:"running"`
	} `json:"daemon"`
	SessionsError   string              `json:"sessions_error"`
	SessionCount    int                 `json:"session_count"`
	Sessions        json.RawMessage     `json:"sessions"`
	Alerts          json.RawMessage     `json:"alerts"`
	OwnedRuns       []map[string]string `json:"owned_runs"`
	Herdr           *watch.HerdrView    `json:"herdr"`
	OwnedIncomplete bool                `json:"owned_incomplete"`
}

// runStatusJSON runs `cenci status --json` against socket, which must succeed
// with exactly one object on stdout.
func runStatusJSON(t *testing.T, w *babysitWorld, socket string) (statusJSON, map[string]json.RawMessage, string) {
	t.Helper()
	r := w.run("", "status", "--json", "-socket", socket, "-event-socket", w.root+"/none.sock")
	var got statusJSON
	var keys map[string]json.RawMessage
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &got) != nil || json.Unmarshal([]byte(r.stdout), &keys) != nil {
		t.Fatalf("status --json: want exit 0 and one JSON object, got %+v", r)
	}
	return got, keys, r.stdout
}

func TestHerdrStatusTextShowsOwnedRunsOnce(t *testing.T) {
	w := newBabysitWorld(t)
	socket := w.broadcast(ownedStatusSnapshot())
	r := w.run("", "status", "-socket", socket, "-event-socket", w.root+"/none.sock")
	if r.code != 0 {
		t.Fatal(r)
	}
	for _, want := range []string{"    " + ownedPairedLine, "  " + ownedAloneLine} {
		if got := strings.Count("\n"+r.stdout, "\n"+want+"\n"); got != 1 {
			t.Errorf("line %q appears %d times, want 1:\n%s", want, got, r.stdout)
		}
	}
	if got := strings.Count(r.stdout, ownedRunName); got != 1 {
		t.Errorf("the paired run is named %d times, want 1:\n%s", got, r.stdout)
	}
	for _, want := range []string{"sessions (2):", "work:2 - 77-implement", "1 needing attention", "3 more", "Ticket #7 (failed)"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("missing %q in status:\n%s", want, r.stdout)
		}
	}
	for _, leak := range []string{ownedRunRepoKey, "prompt fragment"} {
		if strings.Contains(r.stdout, leak) {
			t.Errorf("%q reached status:\n%s", leak, r.stdout)
		}
	}
}

func TestHerdrStatusJSONShowsOwnedRuns(t *testing.T) {
	w := newBabysitWorld(t)
	got, keys, stdout := runStatusJSON(t, w, w.broadcast(ownedStatusSnapshot()))

	if got.Daemon.Running || got.SessionCount != 3 {
		t.Errorf("daemon.running = %v, session_count = %d, want false and 3", got.Daemon.Running, got.SessionCount)
	}
	want := []map[string]string{
		{
			"terminal": "t3", "name": ownedRunName, "agent": "claude", "status": "need-input", "owned": "herdr",
			"owned_status": "waiting for input", "workflow": "implement", "model": "claude-opus-5-5",
		},
		{
			"name": "43-refine-abcdef12", "agent": "codex", "status": "done", "owned": "herdr",
			"owned_status": "workflow complete", "workflow": "refine",
		},
	}
	if !slices.EqualFunc(got.OwnedRuns, want, maps.Equal) {
		t.Errorf("owned_runs = %v, want %v", got.OwnedRuns, want)
	}
	if s := string(got.Sessions); !strings.Contains(s, "77-implement") || strings.Contains(s, ownedRunName) ||
		strings.Contains(s, "43-refine") || strings.Contains(s, `"7-implement"`) {
		t.Errorf("sessions = %s, want only the rows that are not owned", s)
	}
	if s := string(got.Alerts); !strings.Contains(s, "7-implement") || strings.Contains(s, "43-refine") {
		t.Errorf("alerts = %s, want the dispatch alert", s)
	}
	if got.Herdr == nil || got.Herdr.Total != 1 || len(got.Herdr.Machines) != 1 || len(got.Herdr.Machines[0].Agents) != 1 ||
		got.Herdr.Machines[0].Agents[0].Terminal != "t3" || got.Herdr.Machines[0].Agents[0].Status != "working" {
		t.Errorf("herdr no longer describes the full Core view: %+v", got.Herdr)
	}
	for _, key := range []string{"sessions_error", "owned_incomplete"} {
		if _, ok := keys[key]; ok {
			t.Errorf("%s present: %s", key, stdout)
		}
	}
	for _, leak := range []string{"host-secret", "secret-session-id", "session_id", "socket", "repo_key", ownedRunRepoKey, "prompt fragment", w.root} {
		if strings.Contains(stdout, leak) {
			t.Errorf("%q reached status --json: %s", leak, stdout)
		}
	}
	if w.ghCalls() != 0 {
		t.Fatal("reading status reached GitHub")
	}
}

// The `herdr` object keeps every Core row, while the text shows the owned one.
func TestHerdrStatusOwnedRunOnALostTerminal(t *testing.T) {
	w := newBabysitWorld(t)
	socket := w.broadcast(lostTerminalSnapshot())
	got, _, stdout := runStatusJSON(t, w, socket)
	if got.SessionCount != 1 || len(got.OwnedRuns) != 1 || got.OwnedRuns[0]["status"] != "stopped" ||
		got.OwnedRuns[0]["owned_status"] != "interrupted" {
		t.Errorf("wanted one interrupted owned run: %s", stdout)
	}
	if got.Herdr == nil || len(got.Herdr.Machines) != 1 || len(got.Herdr.Machines[0].Agents) != 1 {
		t.Errorf("herdr dropped a Core row: %+v", got.Herdr)
	}

	r := w.run("", "status", "-socket", socket, "-event-socket", w.root+"/none.sock")
	want := "  Herdr t3 - " + ownedRunName + " (claude) · owned implement, interrupted (stopped)"
	if r.code != 0 || !strings.Contains(r.stdout, "sessions (1):\n"+want+"\n") || strings.Count(r.stdout, "t3 - ") != 1 {
		t.Errorf("want only %q under sessions, got %+v", want, r)
	}
}

func TestHerdrStatusJSONReportsIncompleteOwnedRuns(t *testing.T) {
	w := newBabysitWorld(t)
	got, keys, stdout := runStatusJSON(t, w, w.broadcast(watch.StateSnapshot{OwnedIncomplete: true}))
	if !got.OwnedIncomplete || got.SessionCount != 0 {
		t.Errorf("want owned_incomplete true and session_count 0: %s", stdout)
	}
	for _, key := range []string{"sessions", "alerts", "owned_runs"} {
		if string(keys[key]) != "[]" {
			t.Errorf("%s = %s, want []", key, keys[key])
		}
	}
	if _, ok := keys["sessions_error"]; ok {
		t.Errorf("sessions_error present: %s", stdout)
	}
}

// JSON encoding leaves DEL, C1 and bidi characters as they are, so the printed
// session and alert fields are cleaned first.
func TestHerdrStatusJSONCleansSessionAndAlertFields(t *testing.T) {
	w := newBabysitWorld(t)
	const hostile = "a\x7fb\u009bc\u202ed"
	const cleaned = "a b c d"
	got, _, stdout := runStatusJSON(t, w, w.broadcast(watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: hostile, WindowIndex: "2", WindowName: hostile, Agent: hostile, Status: hostile},
		{WindowName: hostile, Status: "failed"},
	}}))

	if strings.ContainsAny(stdout, "\x7f\u009b\u202e") {
		t.Errorf("a control character reached status --json: %q", stdout)
	}
	for name, tt := range map[string]struct {
		raw  json.RawMessage
		want map[string]string
	}{
		"sessions": {got.Sessions, map[string]string{
			"session": cleaned, "window_index": "2", "name": cleaned, "agent": cleaned, "status": cleaned,
		}},
		"alerts": {got.Alerts, map[string]string{
			"session": "", "window_index": "", "name": cleaned, "agent": "", "status": "failed",
		}},
	} {
		var rows []map[string]string
		if err := json.Unmarshal(tt.raw, &rows); err != nil || len(rows) != 1 || !maps.Equal(rows[0], tt.want) {
			t.Errorf("%s = %s (%v), want [%v]", name, tt.raw, err, tt.want)
		}
	}
}

// A daemon that is down or answers garbage still gives exit 0 and fixed text.
func TestHerdrStatusJSONWithoutAReadableSnapshot(t *testing.T) {
	w := newBabysitWorld(t)
	garbage := w.root + "/garbage.sock"
	listener, err := net.Listen("unix", garbage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("not json\n"))
			_ = conn.Close()
		}
	}()

	for name, socket := range map[string]string{"daemon down": w.root + "/nope.sock", "unreadable snapshot": garbage} {
		got, keys, stdout := runStatusJSON(t, w, socket)
		if got.Daemon.Running || got.SessionsError == "" || got.SessionCount != 0 {
			t.Errorf("%s: want daemon not running and a sessions_error: %s", name, stdout)
		}
		if strings.Contains(stdout, w.root) || strings.Contains(stdout, "invalid character") {
			t.Errorf("%s: a raw error reached status --json: %s", name, stdout)
		}
		for _, key := range []string{"sessions", "alerts", "owned_runs"} {
			if string(keys[key]) != "[]" {
				t.Errorf("%s: %s = %s, want []", name, key, keys[key])
			}
		}
	}
}

func TestHerdrMatchedHookKeepsItsMeasurements(t *testing.T) {
	snap := watch.StateSnapshot{
		Windows: []watch.WindowState{{
			Agent: "claude", HerdrTerminal: "t3", TaskName: "prompt fragment", Status: "running",
			ModelSwitchesMore: 3, NativeMeasurement: &watch.NativeMeasurement{},
		}},
		Summary: watch.StatusSummary{Total: 1, Running: 1},
		Herdr: &watch.HerdrView{Total: 1, RefreshedAt: time.Now().UTC().Format(time.RFC3339), Machines: []watch.HerdrMachine{{
			Name: "local", Local: true, State: "connected", Total: 1, Agents: []watch.HerdrAgent{
				{ID: "a1", Terminal: "t3", Agent: "claude-code", Name: "7-refine", Status: "working"},
			},
		}}},
	}
	out := runNativeStatus(t, snap)
	if !strings.Contains(out, "7-refine") || !strings.Contains(out, "t3") || strings.Contains(out, "prompt fragment") ||
		!strings.Contains(out, "3 more") || !strings.Contains(out, "context") {
		t.Errorf("wanted one Herdr row and its local metrics:\n%s", out)
	}
}
