package main_test

import (
	"encoding/json"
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
		if got.Alt != "active" || got.Class != "need-input" || got.Text != "Herdr 1 ! 1 ?" ||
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
		if len(lines) != 3 || !strings.Contains(lines[0], "box/t3") || !strings.HasSuffix(lines[0], "(running)") ||
			!strings.Contains(lines[1], "helper") || !strings.HasSuffix(lines[1], "(need-input)") ||
			!strings.Contains(lines[2], "lab/t3") || !strings.Contains(lines[2], "login") || !strings.HasSuffix(lines[2], "(unknown)") {
			t.Errorf("%s: bad Linux widget rows: %q", sub, got.Tooltip)
		}
	}
	if w.ghCalls() != 0 {
		t.Fatal("reading Herdr status reached GitHub")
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
