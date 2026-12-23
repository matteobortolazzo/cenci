package status

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func herdrSnapshot(state string) *watch.StateSnapshot {
	return &watch.StateSnapshot{Herdr: &watch.HerdrView{Total: 1, Machines: []watch.HerdrMachine{{
		Name: "local", Local: true, State: "connected", Total: 1, Agents: []watch.HerdrAgent{{
			Terminal: "t3", ID: "a1", Agent: "codex", Name: "18-implement", Status: state,
		}},
	}}}}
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
		line, _, _ := strings.Cut(got.Tooltip, "\n")
		if root.Status != tt.core || root.LocalStatus != tt.local || !strings.HasSuffix(line, "("+tt.class+")") {
			t.Errorf("%+v: wrong Core or local signal in %+v and %q", tt, root, line)
		}
		if got.Class != tt.class || strings.Contains(got.Tooltip, "hidden") ||
			(tt.helperBlocked && got.Text != "Herdr 1 ! 1") {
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
	if !strings.Contains(got.Tooltip, "first") || !strings.Contains(got.Tooltip, "second") || !strings.Contains(got.Tooltip, "18-implement") {
		t.Errorf("a shared client process may have reported one terminal for two distinct sessions: %+v", got)
	}
}

func TestHerdrWidgetStaleAndTruncated(t *testing.T) {
	snap := herdrSnapshot("done")
	snap.Herdr.Stale, snap.Herdr.Truncated = true, true
	got := Format(snap, testConfig())
	if got.Class == "done" || !strings.Contains(got.Text, "?") || !strings.Contains(got.Tooltip, "stale") ||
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
	if strings.Contains(string(data), "forged") || strings.ContainsAny(got.Tooltip, "<>|&\n\x1b\u009b\u202e") ||
		!strings.Contains(got.Tooltip, "(unknown)") {
		t.Errorf("untrusted metadata reached a renderer: %s", data)
	}
}
