package status

import (
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/modelswitch"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func herdrSnapshot(state string) *watch.StateSnapshot {
	return &watch.StateSnapshot{Herdr: &watch.HerdrView{Total: 1, Machines: []watch.HerdrMachine{{
		Name: "local", Local: true, State: "connected", Total: 1, Agents: []watch.HerdrAgent{{
			Terminal: "t3", ID: "a1", Agent: "codex", Name: "18-implement", Status: state,
		}},
	}}}}
}

// The desktop suites replay these exact widget payloads. Feed each sanitized
// Core view back through the formatter with its original local windows.
func TestHerdrDesktopWidgets(t *testing.T) {
	data, err := os.ReadFile("testdata/herdr-widgets.json")
	if err != nil {
		t.Fatal(err)
	}
	var widgets map[string]output
	if err := json.Unmarshal(data, &widgets); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mixed", "peers", "local", "blocked", "offline", "empty", "alerts", "partial"} {
		want := widgets[name]
		snap := &watch.StateSnapshot{Herdr: want.Herdr}
		switch name {
		case "local":
			snap.Windows = []watch.WindowState{{Session: "work", WindowIndex: "2", WindowName: "approval", Agent: "claude", Status: "need-input"}}
			snap.Summary = watch.StatusSummary{Total: 1, NeedInput: 1}
		case "alerts":
			snap.Windows = []watch.WindowState{{WindowName: "42-implement", Status: "escalated"}}
			snap.Summary = watch.StatusSummary{Total: 1, Escalated: 1}
		}
		expected, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(Format(snap, testConfig())); err != nil || string(got) != string(expected) {
			t.Errorf("%s: widget does not match fixture: %s (%v)", name, got, err)
		}
	}
}

func TestHerdrWidgetRecoveryAndSymbols(t *testing.T) {
	cfg := testConfig()
	cfg.SymbolIdle, cfg.SymbolEscalated, cfg.SymbolNeedInput = "quiet", "plan", "ask"
	snap := herdrSnapshot("idle")
	m := &snap.Herdr.Machines[0]
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t4", Status: "unknown"})
	m.Total, snap.Herdr.Total = 2, 2
	snap.Herdr.Machines = append(snap.Herdr.Machines, watch.HerdrMachine{Name: "lab", State: "needs_update"}, watch.HerdrMachine{Name: "box", State: "connecting"})
	snap.Windows = []watch.WindowState{{WindowName: "42-implement", Status: "escalated"}, {Agent: "claude", Status: "need-input"}}
	snap.Summary = watch.StatusSummary{Total: 2, Escalated: 1, NeedInput: 1}
	for _, stale := range []bool{false, true, false} {
		snap.Herdr.Stale = stale
		got := Format(snap, cfg)
		text, count := "quiet 1  unknown 1", 3
		if stale {
			text, count = "Herdr offline", 1
		}
		if got.Text != text+" · Local plan 1  ask 1" || got.Class != "escalated" || *got.SessionCount != count ||
			!strings.Contains(got.Tooltip, "needs update") || !strings.Contains(got.Tooltip, "connecting") {
			t.Errorf("stale %v: wrong summary or lost peers: %+v", stale, got)
		}
	}
}

func TestHerdrWidgetPartialDoesNotClaimCompletion(t *testing.T) {
	snap := herdrSnapshot("done")
	snap.Herdr.Truncated, snap.Herdr.Total = true, 10
	got := Format(snap, testConfig())
	if got.Text != "Herdr partial" || got.Class == "done" || *got.SessionCount != 10 {
		t.Errorf("partial list looks complete: %+v", got)
	}
}

func TestHerdrWidgetTerminalPriority(t *testing.T) {
	cfg := testConfig()
	cfg.SymbolFailed = "fail"
	snap := ownedSnapshot("working", ownedRow("escalated", "escalated"))
	m := &snap.Herdr.Machines[0]
	m.Attention, snap.Herdr.Attention = 1, 1
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Name: "review", Status: "blocked", Helper: true})
	if out := Format(snap, cfg); out.Text != "? 1" || out.Class != "escalated" {
		t.Errorf("helper overshadowed owned escalation: %+v", out)
	}
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b3", Terminal: "t3", Name: "lint", Status: "failed", Helper: true})
	if out := Format(snap, cfg); out.Text != "fail 1" || out.Class != "failed" || !strings.Contains(out.Tooltip, "lint") {
		t.Errorf("need one terminal failure and identifiable helper: %+v", out)
	}
	snap.Herdr.Truncated = true
	if out := Format(snap, cfg); out.Text != "Herdr partial fail" || out.Class != "failed" {
		t.Errorf("lost failure on partial snapshot: %+v", out)
	}
}

func TestHerdrWidgetHelpersWithoutRoot(t *testing.T) {
	snap := herdrSnapshot("working")
	m := &snap.Herdr.Machines[0]
	m.Agents[0].Helper = true
	check := func(text, class string, count int) {
		t.Helper()
		out := Format(snap, testConfig())
		if out.Text != text || out.Class != class || *out.SessionCount != count {
			t.Errorf("want %q, class %q, %d sessions; got %+v", text, class, count, out)
		}
	}
	check("Herdr 0", "none", 0)
	m.Attention, snap.Herdr.Attention = 1, 1
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Name: "review", Status: "blocked", Helper: true})
	check("! 1", "need-input", 1)
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b3", Terminal: "t3", Name: "lint", Status: "failed", Helper: true})
	check("✗ 1", "failed", 1)
	m.Stale = true
	check("Herdr 0", "none", 0)
}

func TestHerdrWidgetExplainsOwnedAlerts(t *testing.T) {
	snap := ownedSnapshot("failed", ownedRow("running", "working"))
	m := &snap.Herdr.Machines[0]
	m.Attention, snap.Herdr.Attention = 1, 1
	out := Format(snap, testConfig())
	if out.Text != "✗ 1" || out.Class != "failed" || !strings.Contains(out.Tooltip, "Core failed") {
		t.Errorf("missing reason for failure on owned terminal: %+v", out)
	}

	// Older partial views can retain a quiet root while omitting its helper.
	// The same terminal may have a local escalation.
	snap.Herdr.Truncated = true
	m.Agents[0].Status = "working"
	snap.Windows[0] = ownedRow("escalated", "escalated")
	out = Format(snap, testConfig())
	if out.Class != "escalated" || !strings.Contains(out.Text, "? 1") || !strings.Contains(out.Tooltip, "1 total, 1 needing attention") {
		t.Errorf("lost escalation or doubled its terminal: %+v", out)
	}
}

func TestHerdrWidgetLifecycle(t *testing.T) {
	cfg := testConfig()
	for _, tt := range []struct {
		state, class, suffix string
	}{
		{"working", "running", "(running)"},
		{"failed", "failed", "(failed)"},
		{"blocked", "need-input", "(need-input)"},
		{"idle", "idle", "(idle)"},
		{"done", "done", "(done)"},
		{"unknown", "none", "(unknown)"},
	} {
		snap := herdrSnapshot(tt.state)
		if tt.state == "blocked" || tt.state == "failed" {
			snap.Herdr.Attention, snap.Herdr.Machines[0].Attention = 1, 1
		}
		got := Format(snap, cfg)
		if got.Alt != "active" || got.Class != tt.class || !strings.Contains(got.Tooltip, "Herdr t3") ||
			!strings.HasSuffix(got.Tooltip, tt.suffix) {
			t.Errorf("%s: wrong widget status %+v", tt.state, got)
		}
	}
	empty := Format(&watch.StateSnapshot{Herdr: &watch.HerdrView{}}, cfg)
	if empty.Alt != "active" || empty.Text != "Herdr 0" || !strings.Contains(empty.Tooltip, "no agents") {
		t.Errorf("no agents on a connected Core: %+v", empty)
	}
	for _, key := range []string{"herdr", "local_text", "local_tooltip", "session_count"} {
		if _, ok := marshalOutput(t, Format(babysitSnapshot(), cfg))[key]; ok {
			t.Errorf("%s leaked into legacy widget", key)
		}
	}
}

func TestHerdrWidgetSessionCountAndBoardPrivacy(t *testing.T) {
	snap := herdrSnapshot("working")
	m := &snap.Herdr.Machines[0]
	const repo = "abcdef0123456789abcdef0123456789"
	m.Agents[0].RepoKey = repo
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Agent: "codex", Status: "idle", Helper: true})
	snap.Herdr.Machines = append(snap.Herdr.Machines, watch.HerdrMachine{Name: "lab", State: "needs_login", Stale: true})
	snap.Dispatch = &watch.DispatchState{Enabled: true}
	snap.Headroom = map[string]float64{"codex": .25}
	got := Format(snap, testConfig())
	fields := marshalOutput(t, got)
	if got.Text != "▶ 1  codex 25%  ⟳" {
		t.Errorf("dispatch and headroom alone became a local session: %q", got.Text)
	}
	if strings.Contains(string(fields["herdr"]), "repo_key") || strings.Contains(string(fields["herdr"]), repo) {
		t.Errorf("board-only repo key reached widget: %s", fields["herdr"])
	}
	if snap.Herdr.Machines[0].Agents[0].RepoKey != repo {
		t.Error("rendering changed the source snapshot")
	}
	if count := string(fields["session_count"]); count != "1" ||
		!strings.Contains(got.Tooltip, "helper") || !strings.Contains(got.Tooltip, "lab") ||
		!strings.Contains(got.Tooltip, "dispatch") || !strings.Contains(got.Tooltip, "codex 25%") {
		t.Errorf("wanted one session plus supporting rows, got %+v", got)
	}
	snap.Herdr.Stale = true
	stale := Format(snap, testConfig())
	if string(marshalOutput(t, stale)["session_count"]) != "0" || stale.Alt == "none" || !strings.Contains(stale.Tooltip, "stale") {
		t.Errorf("a stale Core should still show its rows and an explicit zero count: %+v", stale)
	}
}

func TestHerdrWidgetSeparatesLocalAlerts(t *testing.T) {
	snap := herdrSnapshot("failed")
	snap.Windows = []watch.WindowState{
		{WindowName: "42-implement", Status: "failed"},
		{HerdrTerminal: "t3", Agent: "codex", TaskName: "duplicate", Status: "running"},
	}
	snap.Summary = watch.StatusSummary{Total: 2, Failed: 1, Running: 1}
	out := Format(snap, testConfig())
	if string(marshalOutput(t, out)["session_count"]) != "1" || out.LocalTooltip == nil ||
		*out.LocalTooltip != "Alert · Ticket #42 (failed)" || !strings.Contains(out.Tooltip, "Herdr t3") ||
		strings.Count(out.Tooltip, "(failed)") != 2 || strings.Contains(out.Tooltip, "duplicate") {
		t.Errorf("expected one failed Herdr terminal and one separate local alert: %+v", out)
	}
}

func TestHerdrWidgetLocalHookDedup(t *testing.T) {
	snap := herdrSnapshot("idle")
	snap.Windows = []watch.WindowState{
		{HerdrTerminal: "t3", Agent: "codex", TaskName: "duplicate", Status: "need-input", ModelSwitchesMore: 2},
		{Session: "work", WindowIndex: "2", HerdrTerminal: "t3", Agent: "codex", TaskName: "build", Status: "running"},
		{HerdrTerminal: "t3", Agent: "claude", TaskName: "unrelated", Status: "done"},
	}
	snap.Summary = watch.StatusSummary{Total: 3, Running: 1, Done: 1, NeedInput: 1}
	snap.Headroom = map[string]float64{"codex": .15}
	snap.Dispatch = &watch.DispatchState{Enabled: true}
	before, _ := json.Marshal(snap)
	out := Format(snap, testConfig())
	after, _ := json.Marshal(snap)
	if string(before) != string(after) {
		t.Fatal("formatting modified the input snapshot")
	}
	got := marshalOutput(t, out)
	if string(got["session_count"]) != "3" {
		t.Errorf("expected 2 unmatched local sessions and 1 Herdr terminal, got %s", got["session_count"])
	}
	if string(got["local_text"]) != `"▶ 1  ✓ 1  codex 15%  ⟳"` || !strings.Contains(string(got["local_tooltip"]), "work:2 - build") ||
		!strings.Contains(string(got["local_tooltip"]), "unrelated") || strings.Contains(string(got["local_tooltip"]), "18-implement") ||
		len(out.ModelSwitches) != 1 || out.ModelSwitches[0].More != 2 || out.Headroom["codex"] != .15 || out.Dispatch == nil {
		t.Errorf("wrong local fields: %+v", out)
	}
	if strings.Contains(out.Tooltip, "duplicate") || !strings.Contains(out.Tooltip, "local") ||
		!strings.Contains(out.Tooltip, "(need-input)") || out.Class != "need-input" || strings.Count(out.Text, "! 1") != 1 {
		t.Errorf("lost or double-counted blocked hook: %+v", out)
	}
	var view watch.HerdrView
	if err := json.Unmarshal(got["herdr"], &view); err != nil || len(view.Machines) != 1 || len(view.Machines[0].Agents) != 1 {
		t.Fatalf("structured view: %s (%v)", got["herdr"], err)
	}
	if a := view.Machines[0].Agents[0]; a.LocalStatus != "need-input" || a.Status != "idle" || view.Attention != 0 {
		t.Errorf("local hook overwrote the Core observation: %+v", view)
	}
}

func TestHerdrWidgetLocalSignalPrecedence(t *testing.T) {
	for _, tt := range []struct {
		core, hook, class, local string
		helperBlocked            bool
	}{
		{"unknown", "running", "running", "running", false},
		{"idle", "running", "running", "running", false},
		{"idle", "done", "done", "done", false},
		{"unknown", "stopped", "stopped", "stopped", false},
		{"working", "need-input", "need-input", "need-input", true},
		{"working", "done", "running", "", false},
		{"failed", "need-input", "failed", "", false},
		{"failed", "stopped", "failed", "", false},
		{"blocked", "done", "need-input", "", false},
	} {
		snap := herdrSnapshot(tt.core)
		snap.Windows = []watch.WindowState{{Agent: "codex", HerdrTerminal: "t3", TaskName: "hidden", Status: tt.hook}}
		m := &snap.Herdr.Machines[0]
		if tt.helperBlocked {
			m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Agent: "codex", Status: "blocked", Helper: true})
		}
		if tt.helperBlocked || tt.core == "blocked" || tt.core == "failed" {
			snap.Herdr.Attention, m.Attention = 1, 1
		}
		got := Format(snap, testConfig())
		root := got.Herdr.Machines[0].Agents[0]
		line := linesContaining(got.Tooltip, "18-implement")[0]
		if root.Status != tt.core || root.LocalStatus != tt.local || !strings.HasSuffix(line, "("+tt.class+")") {
			t.Errorf("%+v: wrong Core or local signal in %+v and %q", tt, root, line)
		}
		if got.Class != tt.class || strings.Contains(got.Tooltip, "hidden") ||
			(tt.helperBlocked && got.Text != "! 1") {
			t.Errorf("%+v: wrong priority or duplicate count: %+v", tt, got)
		}
	}
}

func TestHerdrWidgetUnmatchedHookStaysVisible(t *testing.T) {
	for name, alter := range map[string]func(*watch.HerdrMachine){
		"remote":         func(m *watch.HerdrMachine) { m.Local = false; m.Name = "box"; m.Agents[0].Terminal = "box/t3" },
		"stale":          func(m *watch.HerdrMachine) { m.Stale = true },
		"helper":         func(m *watch.HerdrMachine) { m.Agents[0].Helper = true },
		"other terminal": func(m *watch.HerdrMachine) { m.Agents[0].Terminal = "t4" },
	} {
		snap := herdrSnapshot("done")
		alter(&snap.Herdr.Machines[0])
		snap.Windows = []watch.WindowState{{HerdrTerminal: "t3", Agent: "codex", TaskName: "urgent", Status: "need-input"}}
		snap.Summary = watch.StatusSummary{Total: 1, NeedInput: 1}
		got := Format(snap, testConfig())
		if got.Class != "need-input" || !strings.Contains(got.Tooltip, "urgent") || !strings.Contains(got.Text, "! 1") ||
			!strings.Contains(got.Tooltip, "18-implement") {
			t.Errorf("%s suppressed a local session: %+v", name, got)
		}
	}
}

func TestHerdrWidgetSharedHookHintIsAmbiguous(t *testing.T) {
	snap := herdrSnapshot("working")
	snap.Windows = []watch.WindowState{
		{HerdrTerminal: "t3", Agent: "codex", TaskName: "first", Status: "need-input"},
		{HerdrTerminal: "t3", Agent: "codex", TaskName: "second", Status: "running"},
	}
	snap.Summary = watch.StatusSummary{Total: 2, Running: 1, NeedInput: 1}
	got := Format(snap, testConfig())
	if got.Text != "▶ 1 · Local ▶ 1  ! 1" || !strings.Contains(got.Tooltip, "first") || !strings.Contains(got.Tooltip, "second") || !strings.Contains(got.Tooltip, "18-implement") {
		t.Errorf("a shared client process may have reported one terminal for two distinct sessions: %+v", got)
	}
}

func TestHerdrWidgetStaleAndTruncated(t *testing.T) {
	snap := herdrSnapshot("done")
	snap.Herdr.Stale, snap.Herdr.Truncated = true, true
	got := Format(snap, testConfig())
	if got.Class == "done" || got.Text != "Herdr offline" || !strings.Contains(got.Tooltip, "stale") ||
		!strings.Contains(got.Tooltip, "truncated") || !strings.Contains(got.Tooltip, "(unknown)") ||
		strings.Contains(got.Tooltip, "(done)") || strings.Contains(string(marshalOutput(t, got)["herdr"]), `"done"`) {
		t.Errorf("stale state looks current: %+v", got)
	}
	snap.Herdr.Machines = nil
	if out := Format(snap, testConfig()); out.Alt == "none" || !strings.Contains(out.Tooltip, "stale") {
		t.Errorf("lost Core with no prior rows: %+v", out)
	}
}

func TestHerdrWidgetValidatesOriginalLocator(t *testing.T) {
	for _, tt := range []struct {
		machine, address string
		local, valid     bool
	}{
		{"bad/name", "unknown/t3", false, false},
		{"unknown", "unknown/t3", false, true},
		{"--peer", "--peer/t3", false, false},
		{"t1", "t1/t3", false, false},
		{"box", "box/t3", false, true},
		{"box", "box/token", false, false},
		{"box", "t3", true, false},
		{"local", "t3", true, true},
		{"local", "box/t3", true, false},
	} {
		snap := herdrSnapshot("done")
		m := &snap.Herdr.Machines[0]
		m.Name, m.Local, m.Agents[0].Terminal = tt.machine, tt.local, tt.address
		a := Format(snap, testConfig()).Herdr.Machines[0].Agents[0]
		if tt.valid && (a.Stale || a.Terminal != tt.address || a.Status != "done") ||
			!tt.valid && (!a.Stale || a.Terminal != "unknown" || a.Status != "unknown") {
			t.Errorf("%+v: wrong locator: %+v", tt, a)
		}
	}
}

// Owned runs (#1908): the daemon publishes them as windows entries, and every
// display shows each one once, with its owned status and provenance.

const (
	ownedName    = "42-implement-d782c874"
	ownedRepoKey = "abcdef0123456789abcdef0123456789"
)

// ownedRow is a daemon-published owned run at the terminal herdrSnapshot observes.
func ownedRow(status, ownedStatus string) watch.WindowState {
	return watch.WindowState{
		WindowName: ownedName, TaskName: "prompt fragment", Agent: "claude", Status: status,
		HerdrTerminal: "t3", Owned: watch.OwnedHerdr, OwnedStatus: ownedStatus,
		Workflow: "implement", RepoKey: ownedRepoKey,
	}
}

// ownedSnapshot is the Core view of one terminal plus the owned run in it.
func ownedSnapshot(core string, row watch.WindowState) *watch.StateSnapshot {
	snap := herdrSnapshot(core)
	snap.Herdr.Machines[0].Agents[0].Agent = "claude-code"
	snap.Herdr.Machines[0].Agents[0].Name = ownedName
	snap.Windows = []watch.WindowState{row}
	snap.Summary = watch.StatusSummary{Total: 1}
	countStatus(&snap.Summary, row.Status)
	return snap
}

// ownedRuns decodes the widget's owned_runs key, keeping absent fields absent.
func ownedRuns(t *testing.T, out output) []map[string]string {
	t.Helper()
	raw, ok := marshalOutput(t, out)["owned_runs"]
	if !ok {
		return nil
	}
	var runs []map[string]string
	if err := json.Unmarshal(raw, &runs); err != nil {
		t.Fatalf("owned_runs: %s (%v)", raw, err)
	}
	return runs
}

func linesContaining(text, part string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestHerdrWidgetOwnedTerminalIsOneRow(t *testing.T) {
	row := ownedRow("need-input", "waiting for input")
	row.Model = "claude-opus-5-5"
	snap := ownedSnapshot("working", row)
	out := Format(snap, testConfig())
	fields := marshalOutput(t, out)

	if got := string(fields["session_count"]); got != "1" {
		t.Errorf("session_count = %s, want 1", got)
	}
	want := "Herdr t3 - " + ownedName + " (claude) · owned implement, waiting for input (need-input)"
	if out.Tooltip != "Herdr local · 1 total, 1 needing attention\n"+want {
		t.Errorf("tooltip = %q, want the one owned row %q", out.Tooltip, want)
	}
	if out.Class != "need-input" || out.Text != "! 1" {
		t.Errorf("class = %q, text = %q, want need-input and %q", out.Class, out.Text, "! 1")
	}
	if string(fields["local_text"]) != `""` || string(fields["local_tooltip"]) != `""` {
		t.Errorf("a paired run is not a local row: %s / %s", fields["local_text"], fields["local_tooltip"])
	}
	wantRun := map[string]string{
		"terminal": "t3", "name": ownedName, "agent": "claude", "status": "need-input",
		"owned": "herdr", "owned_status": "waiting for input", "workflow": "implement", "model": "claude-opus-5-5",
	}
	if runs := ownedRuns(t, out); len(runs) != 1 || !maps.Equal(runs[0], wantRun) {
		t.Errorf("owned_runs = %v, want [%v]", runs, wantRun)
	}
	agents := out.Herdr.Machines[0].Agents
	if len(agents) != 1 || agents[0].Terminal != "t3" || agents[0].Status != "working" || out.Herdr.Total != 1 {
		t.Errorf("herdr no longer describes the full Core view: %+v", out.Herdr)
	}
	data, _ := json.Marshal(out)
	if strings.Contains(string(data), ownedRepoKey) || strings.Contains(string(data), "repo_key") {
		t.Errorf("repository key reached the widget: %s", data)
	}
}

func TestHerdrWidgetOwnedStatusDrivesTheRow(t *testing.T) {
	for _, tt := range []struct {
		core, status, owned, class string
		attention                  bool
	}{
		{"working", "running", "working", "running", false},
		{"working", "need-input", "waiting for input", "need-input", true},
		{"idle", "done", "turn complete", "done", false},
		{"idle", "done", "workflow complete", "done", false},
		{"done", "failed", "failed", "failed", false},
		{"done", "escalated", "escalated", "escalated", false},
		{"working", "stopped", "interrupted", "stopped", false},
		// A run that may still be at its prompt still counts as interrupted.
		{"idle", "unknown", "interrupted", "stopped", false},
		{"working", "unknown", "unknown", "none", false},
		{"working", "queued", "unknown", "none", false},
	} {
		out := Format(ownedSnapshot(tt.core, ownedRow(tt.status, tt.owned)), testConfig())
		if out.Text == "" {
			t.Errorf("owned status %q left the bar blank", tt.status)
		}
		want := "Herdr t3 - " + ownedName + " (claude) · owned implement, " + tt.owned + " (" + tt.status + ")"
		if got := linesContaining(out.Tooltip, ownedName); len(got) != 1 || got[0] != want {
			t.Errorf("%s over Core %s: tooltip = %q, want %q", tt.owned, tt.core, out.Tooltip, want)
		}
		if out.Class != tt.class || strings.Contains(out.Text, "! 1") != tt.attention {
			t.Errorf("%s over Core %s: class = %q, text = %q, want class %q and attention %v",
				tt.owned, tt.core, out.Class, out.Text, tt.class, tt.attention)
		}
		if got := string(marshalOutput(t, out)["session_count"]); got != "1" {
			t.Errorf("%s over Core %s: session_count = %s, want 1", tt.owned, tt.core, got)
		}
		if got := out.Herdr.Machines[0].Agents[0].Status; got != tt.core {
			t.Errorf("%s: Core status = %q, want %q kept", tt.owned, got, tt.core)
		}
	}
}

func TestHerdrWidgetOwnedEscalationOverACoreDoneTurn(t *testing.T) {
	out := Format(ownedSnapshot("done", ownedRow("escalated", "escalated")), testConfig())
	root := out.Herdr.Machines[0].Agents[0]
	if out.Text != "? 1" || root.LocalStatus != "escalated" || root.Status != "done" {
		t.Errorf("root = %+v, want Core done with local_status escalated", root)
	}
	if got := AdditionalAttention(out.Herdr.Machines[0]); got != 1 {
		t.Errorf("AdditionalAttention = %d, want 1", got)
	}
}

func TestHerdrWidgetUnownedTerminalStaysInHerdrRows(t *testing.T) {
	snap := ownedSnapshot("working", ownedRow("running", "working"))
	m := &snap.Herdr.Machines[0]
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "c3", Terminal: "t4", Agent: "codex", Name: "43-refine", Status: "working"})
	m.Total, snap.Herdr.Total = 2, 2
	out := Format(snap, testConfig())
	fields := marshalOutput(t, out)

	if got := string(fields["session_count"]); got != "2" {
		t.Errorf("session_count = %s, want the owned run and the unowned terminal", got)
	}
	want := "Herdr t4 - 43-refine (codex) (running)"
	if got := linesContaining(out.Tooltip, "43-refine"); len(got) != 1 || got[0] != want {
		t.Errorf("unowned rows = %q, want [%q]", got, want)
	}
	if string(fields["local_tooltip"]) != `""` {
		t.Errorf("an unowned Core terminal became a local row: %s", fields["local_tooltip"])
	}
	if runs := ownedRuns(t, out); len(runs) != 1 || runs[0]["terminal"] != "t3" || runs[0]["name"] != ownedName {
		t.Errorf("owned_runs = %v, want only the owned run at t3", runs)
	}

	snap.Windows, snap.Summary = nil, watch.StatusSummary{}
	if _, ok := marshalOutput(t, Format(snap, testConfig()))["owned_runs"]; ok {
		t.Error("owned_runs present without any owned run")
	}
}

func TestHerdrWidgetOwnedTerminalKeepsItsHelperRows(t *testing.T) {
	snap := ownedSnapshot("working", ownedRow("running", "working"))
	m := &snap.Herdr.Machines[0]
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Agent: "codex", Name: "review", Status: "working", Helper: true})
	out := Format(snap, testConfig())

	want := "Herdr t3 - " + ownedName + " (claude) · owned implement, working (running)\n" +
		"Herdr t3 - review (codex) helper (running)"
	if out.Tooltip != "Herdr local · 1 total, 0 needing attention\n"+want {
		t.Errorf("tooltip = %q, want %q", out.Tooltip, want)
	}
	if got := string(marshalOutput(t, out)["session_count"]); got != "1" {
		t.Errorf("session_count = %s, want 1 (helpers are not counted)", got)
	}
}

func TestHerdrWidgetSecondHookOnAnOwnedTerminalStaysVisible(t *testing.T) {
	snap := ownedSnapshot("idle", ownedRow("done", "turn complete"))
	snap.Windows = append(snap.Windows,
		watch.WindowState{HerdrTerminal: "t3", Agent: "claude", TaskName: "second session", Status: "need-input"})
	snap.Summary = watch.StatusSummary{Total: 2, Done: 1, NeedInput: 1}
	out := Format(snap, testConfig())

	if got := string(marshalOutput(t, out)["session_count"]); got != "2" {
		t.Errorf("session_count = %s, want the owned run and the second hook", got)
	}
	if len(linesContaining(out.Tooltip, "second session")) != 1 || len(linesContaining(out.Tooltip, ownedName)) != 1 {
		t.Errorf("tooltip = %q, want one owned row and one separate hook row", out.Tooltip)
	}
	if got := out.Herdr.Machines[0].Agents[0].LocalStatus; got == "need-input" {
		t.Error("the second hook's wait was attached to the owned run's Core row")
	}
	if out.Class != "need-input" {
		t.Errorf("class = %q, want need-input from the separate row", out.Class)
	}
}

func TestHerdrWidgetOwnedRunOnALostTerminal(t *testing.T) {
	snap := ownedSnapshot("done", ownedRow("done", "turn complete"))
	m := &snap.Herdr.Machines[0]
	m.Agents[0].Stale = true
	m.Agents = append(m.Agents, watch.HerdrAgent{ID: "b2", Terminal: "t3", Agent: "codex", Name: "review", Status: "working", Stale: true, Helper: true})
	m.Total, snap.Herdr.Total = 0, 0
	out := Format(snap, testConfig())

	want := "Herdr t3 - " + ownedName + " (claude) · owned implement, turn complete (done)"
	if got := linesContaining(out.Tooltip, "t3 - "); len(got) != 1 || got[0] != want {
		t.Errorf("rows at t3 = %q, want only %q", got, want)
	}
	if got := string(marshalOutput(t, out)["session_count"]); got != "1" {
		t.Errorf("session_count = %s, want 1", got)
	}
	if out.Class != "done" {
		t.Errorf("class = %q, want done", out.Class)
	}
	if runs := ownedRuns(t, out); len(runs) != 1 || runs[0]["status"] != "done" || runs[0]["owned_status"] != "turn complete" {
		t.Errorf("owned_runs = %v, want the run's last status", runs)
	}
	if got := len(out.Herdr.Machines[0].Agents); got != 2 {
		t.Errorf("herdr agents = %d, want the full Core view of 2", got)
	}
}

func TestHerdrWidgetOwnedRunWhenTheViewExpired(t *testing.T) {
	for name, expire := range map[string]func(*watch.HerdrView){
		"view": func(v *watch.HerdrView) { v.Stale = true },
		"local machine": func(v *watch.HerdrView) {
			v.Machines[0].Stale, v.Machines[0].State = true, "connecting"
			v.Total, v.Machines[0].Total = 0, 0 // the daemon counts fresh roots only
		},
	} {
		snap := ownedSnapshot("working", ownedRow("need-input", "waiting for input"))
		expire(snap.Herdr)
		before, _ := json.Marshal(snap)
		out := Format(snap, testConfig())
		after, _ := json.Marshal(snap)

		if string(before) != string(after) {
			t.Fatalf("%s: formatting modified the input snapshot", name)
		}
		want := "Herdr t3 - " + ownedName + " (claude) · owned implement, unknown (unknown)"
		if got := linesContaining(out.Tooltip, ownedName); len(got) != 1 || got[0] != want {
			t.Errorf("%s: owned rows = %q, want [%q]", name, got, want)
		}
		// A connected machine is not named as such on a stale line.
		if strings.Contains(out.Tooltip, "connected") {
			t.Errorf("%s: tooltip = %q, want no connected state on a stale row", name, out.Tooltip)
		}
		if got := string(marshalOutput(t, out)["session_count"]); got != "1" {
			t.Errorf("%s: session_count = %s, want 1", name, got)
		}
		if out.Class == "need-input" || strings.Contains(out.Text, "! ") {
			t.Errorf("%s: an expired owned status still looks current: %q %q", name, out.Class, out.Text)
		}
		if runs := ownedRuns(t, out); len(runs) != 1 || runs[0]["status"] != "unknown" || runs[0]["owned_status"] != "unknown" {
			t.Errorf("%s: owned_runs = %v, want status and owned_status unknown", name, runs)
		}
		if got := len(out.Herdr.Machines[0].Agents); got != 1 {
			t.Errorf("%s: herdr agents = %d, want the full Core view of 1", name, got)
		}
	}
}

func TestHerdrWidgetFinishedRunWithoutCoreView(t *testing.T) {
	closed := ownedRow("done", "turn complete")
	closed.HerdrFinished = true
	snap := &watch.StateSnapshot{
		Windows: []watch.WindowState{closed}, Summary: watch.StatusSummary{Total: 1, Done: 1},
	}
	if out := Format(snap, testConfig()); out.Alt != "none" || len(out.OwnedRuns) != 0 {
		t.Fatalf("finished run alone kept the widget visible: %+v", out)
	}

	failed := ownedRow("failed", "failed")
	failed.HerdrTerminal, failed.HerdrFinished = "t4", true
	local := watch.WindowState{WindowName: "local", Status: "done"}
	snap.Windows = append(snap.Windows, failed, local)
	snap.Summary = watch.StatusSummary{Total: 3, Done: 2, Failed: 1}
	out := Format(snap, testConfig())
	if out.Text != "✗ 1  ✓ 1" || len(out.OwnedRuns) != 1 || out.OwnedRuns[0].Terminal != "t4" {
		t.Errorf("want the failure and local completion only, got %+v", out)
	}
}

func TestHerdrWidgetOwnedRunWithoutACoreRow(t *testing.T) {
	paneless := ownedRow("done", "turn complete")
	paneless.HerdrTerminal = ""

	out := Format(&watch.StateSnapshot{
		Windows: []watch.WindowState{paneless}, Summary: watch.StatusSummary{Total: 1, Done: 1},
	}, testConfig())
	want := "(no session) - " + ownedName + " (claude) · owned implement, turn complete (done)"
	if out.Tooltip != want {
		t.Errorf("tooltip = %q, want %q", out.Tooltip, want)
	}
	runs := ownedRuns(t, out)
	if len(runs) != 1 {
		t.Fatalf("owned_runs = %v, want one entry", runs)
	}
	for _, key := range []string{"terminal", "model"} {
		if _, ok := runs[0][key]; ok {
			t.Errorf("an empty %s was not omitted: %v", key, runs[0])
		}
	}

	other := ownedRow("running", "working")
	other.HerdrTerminal = "t9"
	snap := ownedSnapshot("working", other)
	snap.Herdr.Machines[0].Agents[0].Name = "unrelated"
	out = Format(snap, testConfig())
	if got := string(marshalOutput(t, out)["session_count"]); got != "2" {
		t.Errorf("session_count = %s, want 2 for a run at a terminal Core does not show", got)
	}
	want = "Herdr t9 - " + ownedName + " (claude) · owned implement, working (running)"
	if got := linesContaining(out.Tooltip, ownedName); len(got) != 1 || got[0] != want {
		t.Errorf("owned rows = %q, want [%q]", got, want)
	}
}

func TestHerdrWidgetOwnedRunIsNeverAnAlert(t *testing.T) {
	row := ownedRow("failed", "failed")
	row.Agent, row.HerdrTerminal = "", "" // an oversized snapshot line drops the terminal hint
	out := Format(&watch.StateSnapshot{
		Windows: []watch.WindowState{row, {WindowName: "7-implement", Status: "failed"}},
		Summary: watch.StatusSummary{Total: 2, Failed: 2},
	}, testConfig())

	want := "(no session) - " + ownedName + " (unknown) · owned implement, failed (failed)\nAlert · Ticket #7 (failed)"
	if out.Tooltip != want {
		t.Errorf("tooltip = %q, want %q", out.Tooltip, want)
	}
}

// A remote address names its machine before a "/", and an owned run is always
// local, so it never pairs with a remote terminal.
func TestHerdrWidgetOwnedRunNeverPairsARemoteTerminal(t *testing.T) {
	for _, tt := range []struct {
		terminal, prefix, listed string
	}{
		{"t3", "Herdr t3", "t3"},
		{"box/t3", "(no session)", ""},
	} {
		row := ownedRow("done", "turn complete")
		row.HerdrTerminal = tt.terminal
		snap := ownedSnapshot("working", row)
		m := &snap.Herdr.Machines[0]
		m.Name, m.Local, m.Agents[0].Terminal = "box", false, "box/t3"
		out := Format(snap, testConfig())

		if got := string(marshalOutput(t, out)["session_count"]); got != "2" {
			t.Errorf("%s: session_count = %s, want the local run and the remote terminal", tt.terminal, got)
		}
		owned := tt.prefix + " - " + ownedName + " (claude) · owned implement, turn complete (done)"
		remote := "Herdr box/t3 - " + ownedName + " (claude-code) (running)"
		if got := linesContaining(out.Tooltip, ownedName); len(got) != 2 || got[0] != owned || got[1] != remote {
			t.Errorf("%s: rows = %q, want [%q %q]", tt.terminal, got, owned, remote)
		}
		if got := out.Herdr.Machines[0].Agents[0].LocalStatus; got != "" {
			t.Errorf("%s: remote row took local_status %q", tt.terminal, got)
		}
		if runs := ownedRuns(t, out); len(runs) != 1 || runs[0]["terminal"] != tt.listed {
			t.Errorf("%s: owned_runs = %v, want terminal %q", tt.terminal, runs, tt.listed)
		}
	}
}

func TestHerdrWidgetRejectsUntrustedOwnedValues(t *testing.T) {
	forged := watch.WindowState{
		WindowName: "<b>forged", TaskName: "forged", Agent: "forged\u009b", Status: "done)\nforged",
		HerdrTerminal: "t3 | shell=forged", Owned: watch.OwnedHerdr, OwnedStatus: "forged",
		Workflow: "forged\u202e", Model: "/private/forged | bash=forged", RepoKey: "forged",
		ModelSwitches: []watch.ModelSwitch{{
			FromModel: "forged | bash=forged", ToModel: "<b>forged", Source: "forged\u202e",
			Subagent: true, AgentType: "forged\x1b",
		}},
	}
	want := map[string]string{
		"name": "unknown", "agent": "unknown", "status": "unknown", "owned": "herdr",
		"owned_status": "unknown", "workflow": "unknown", "model": modelswitch.InvalidModel,
	}
	for name, view := range map[string]*watch.HerdrView{"without Core": nil, "with Core": herdrSnapshot("idle").Herdr} {
		snap := &watch.StateSnapshot{Windows: []watch.WindowState{forged}, Summary: watch.StatusSummary{Total: 1}, Herdr: view}
		before, _ := json.Marshal(snap)
		out := Format(snap, testConfig())
		after, _ := json.Marshal(snap)

		if string(before) != string(after) {
			t.Fatalf("%s: formatting modified the input snapshot", name)
		}
		data, _ := json.Marshal(out)
		if strings.Contains(string(data), "forged") || strings.ContainsAny(out.Tooltip, "<>|&\x1b\u009b\u202e") {
			t.Errorf("%s: untrusted owned values reached a renderer: %s", name, data)
		}
		if runs := ownedRuns(t, out); len(runs) != 1 || !maps.Equal(runs[0], want) {
			t.Errorf("%s: owned_runs = %v, want [%v]", name, runs, want)
		}
		if got := out.ModelSwitches; len(got) != 1 || got[0].WindowName != "unknown" || len(got[0].Switches) != 1 {
			t.Errorf("%s: model_switches = %+v, want one sanitized entry", name, got)
		}
	}
}

func TestHerdrWidgetRejectsUntrustedFields(t *testing.T) {
	snap := herdrSnapshot("idle")
	m := &snap.Herdr.Machines[0]
	m.Name, m.State, snap.Herdr.RefreshedAt = "<b>forged", "\nforged", "forged"
	a := &m.Agents[0]
	a.Status, a.LocalStatus = "done)\nforged", "forged"
	a.ID, a.Agent, a.Terminal = "forged\u202e", "forged\u009b", "t3 | shell=forged"
	a.Name = "/private/forged <b> & | bash=forged\x1b[2J"
	got := Format(snap, testConfig())
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), "forged") || strings.ContainsAny(got.Tooltip, "<>|&\x1b\u009b\u202e") || strings.Count(got.Tooltip, "\n") != 1 ||
		!strings.Contains(got.Tooltip, "(unknown)") {
		t.Errorf("untrusted metadata reached a renderer: %s", data)
	}
}
