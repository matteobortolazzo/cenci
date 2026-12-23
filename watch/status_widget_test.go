package main_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// TestWidgetJSONAndWaybarSubcommandsBothRoute covers the widget-json split
// (#daemon-lifecycle PR): "widget-json" (the renamed hidden plumbing
// subcommand) and its pre-existing hidden alias "waybar" must both route to
// the same Waybar-JSON status frontend that plain `status` used to. With no
// daemon on the socket they exit 1 with no output — never the "unknown
// subcommand" error, and never route to the new human-readable `status`.
func TestWidgetJSONAndWaybarSubcommandsBothRoute(t *testing.T) {
	isolateBabysitState(t)
	for _, sub := range []string{"widget-json", "waybar"} {
		cmd := exec.Command(binaryPath, sub, "-socket", filepath.Join(t.TempDir(), "nope.sock"))
		output, err := cmd.CombinedOutput()

		if strings.Contains(string(output), "unknown subcommand") {
			t.Errorf("%s: expected routing to the widget-json frontend, got:\n%s", sub, output)
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("%s: expected exit error (daemon not running), got %T: %v", sub, err, err)
		}
		if exitErr.ExitCode() != 1 {
			t.Errorf("%s: expected exit code 1 when daemon not running, got %d", sub, exitErr.ExitCode())
		}
	}
}

// TestWidgetJSONAndWaybarOutputByteIdentical drives a real broadcast snapshot
// through both "widget-json" and its "waybar" alias and asserts byte-for-byte
// identical output — the split (#daemon-lifecycle PR) must not change a
// single byte of what widget frontends parse as JSON.
func TestWidgetJSONAndWaybarOutputByteIdentical(t *testing.T) {
	isolateBabysitState(t)
	socket := filepath.Join(t.TempDir(), "aw.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	snap := ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "running"},
		},
		Summary: ipc.StatusSummary{Total: 1, Running: 1},
	}

	outputs := make(map[string]string, 2)
	for _, sub := range []string{"widget-json", "waybar"} {
		srv.Broadcast(snap)
		time.Sleep(20 * time.Millisecond)
		cmd := exec.Command(binaryPath, sub, "-socket", socket)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", sub, err, out)
		}
		outputs[sub] = string(out)
	}

	if outputs["widget-json"] != outputs["waybar"] {
		t.Errorf("widget-json and waybar output differ:\nwidget-json: %q\nwaybar:      %q", outputs["widget-json"], outputs["waybar"])
	}
	if !strings.Contains(outputs["widget-json"], `"text"`) || !strings.Contains(outputs["widget-json"], "77-implement") {
		t.Errorf("expected Waybar JSON with the session tooltip, got: %q", outputs["widget-json"])
	}
}

// TestWidgetJSON_EscalatedDefaultSymbolAndFlagOverride (#826) covers
// status_cmd.go's wiring of the new counter into widget-json's rendered
// text: the default "?" symbol renders for a broadcast snapshot carrying
// Summary.Escalated, and -symbol-escalated overrides it.
func TestWidgetJSON_EscalatedDefaultSymbolAndFlagOverride(t *testing.T) {
	isolateBabysitState(t)
	socket := filepath.Join(t.TempDir(), "esc.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	snap := ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{WindowName: "42-implement", Status: "escalated"},
		},
		Summary: ipc.StatusSummary{Total: 1, Escalated: 1},
	}

	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)
	defaultOut, err := exec.Command(binaryPath, "widget-json", "-socket", socket).CombinedOutput()
	if err != nil {
		t.Fatalf("widget-json (default symbol): %v\n%s", err, defaultOut)
	}
	if !strings.Contains(string(defaultOut), `"text":"? 1"`) {
		t.Errorf("widget-json default output = %q, want it to contain the default escalated symbol/count %q", defaultOut, `"text":"? 1"`)
	}

	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)
	overrideOut, err := exec.Command(binaryPath, "widget-json", "-socket", socket, "-symbol-escalated", "@").CombinedOutput()
	if err != nil {
		t.Fatalf("widget-json (-symbol-escalated override): %v\n%s", err, overrideOut)
	}
	if !strings.Contains(string(overrideOut), `"text":"@ 1"`) {
		t.Errorf("widget-json overridden output = %q, want it to contain the overridden escalated symbol/count %q", overrideOut, `"text":"@ 1"`)
	}
}

// TestFormatEquivalence_WidgetJSONTooltipMatchesHumanStatusLine drives the
// same WindowState through both "widget-json" (status.Format's tooltip) and
// "status" (renderHumanStatus's human output) and asserts they render the
// same unified per-session line shape: "session:index - name (agent)
// (status)". #405's fix must land in both render sites identically, not
// just one, so this line shape can't silently drift out of sync again.
func TestFormatEquivalence_WidgetJSONTooltipMatchesHumanStatusLine(t *testing.T) {
	isolateBabysitState(t)
	socket := filepath.Join(t.TempDir(), "aw.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	snap := ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "sess-b", WindowIndex: "2", TaskName: "launch feature", Agent: "codex", Status: "need-input"},
		},
		Summary: ipc.StatusSummary{Total: 1, NeedInput: 1},
	}
	wantLine := "sess-b:2 - launch feature (codex) (need-input)"

	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)
	widgetOut, err := exec.Command(binaryPath, "widget-json", "-socket", socket).CombinedOutput()
	if err != nil {
		t.Fatalf("widget-json: %v\n%s", err, widgetOut)
	}
	var decoded struct {
		Tooltip string `json:"tooltip"`
	}
	if err := json.Unmarshal(widgetOut, &decoded); err != nil {
		t.Fatalf("json.Unmarshal widget-json output: %v\nraw: %s", err, widgetOut)
	}
	if !strings.Contains(decoded.Tooltip, wantLine) {
		t.Errorf("widget-json tooltip: expected %q in %q", wantLine, decoded.Tooltip)
	}

	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)
	statusOut, err := exec.Command(binaryPath, "status",
		"-socket", socket,
		"-event-socket", filepath.Join(t.TempDir(), "nope-events.sock")).CombinedOutput()
	if err != nil {
		t.Fatalf("status: %v\n%s", err, statusOut)
	}
	if !strings.Contains(string(statusOut), wantLine) {
		t.Errorf("status: expected %q in %q", wantLine, statusOut)
	}
}

// TestWidgetJSON_ExposesModelSwitchesField asserts AC6's widget half through
// the real binary: widget-json carries the top-level model_switches array.
func TestWidgetJSON_ExposesModelSwitchesField(t *testing.T) {
	isolateBabysitState(t)
	socket := broadcastModelSwitchSnapshot(t)

	out, err := exec.Command(binaryPath, "widget-json", "-socket", socket).CombinedOutput()
	if err != nil {
		t.Fatalf("widget-json: %v\n%s", err, out)
	}
	var decoded struct {
		ModelSwitches []struct {
			Session     string `json:"session"`
			WindowIndex string `json:"window_index"`
			WindowName  string `json:"window_name"`
			More        int    `json:"more"`
			Switches    []struct {
				FromModel string `json:"from_model"`
				ToModel   string `json:"to_model"`
				Source    string `json:"source"`
				Subagent  bool   `json:"subagent"`
				AgentType string `json:"agent_type"`
				Fallback  bool   `json:"fallback"`
			} `json:"switches"`
		} `json:"model_switches"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("decode widget-json output: %v\n%s", err, out)
	}
	if len(decoded.ModelSwitches) != 1 {
		t.Fatalf("expected 1 model_switches entry, got %d: %s", len(decoded.ModelSwitches), out)
	}
	entry := decoded.ModelSwitches[0]
	if entry.Session != "sess-a" || entry.WindowIndex != "0" || entry.WindowName != "77-implement" || entry.More != 4 || len(entry.Switches) != 2 {
		t.Errorf("entry = %+v", entry)
	}
	if first := entry.Switches[0]; first.FromModel != "claude-sonnet-5-5" || first.ToModel != "claude-opus-5-5" || !first.Fallback {
		t.Errorf("first switch = %+v", first)
	}
	if second := entry.Switches[1]; !second.Subagent || second.AgentType != "cenci:reviewer" {
		t.Errorf("second switch = %+v", second)
	}
}

// widget-json never shows the association fields: its output for a snapshot
// with them is byte-identical to the same snapshot without them.
func TestWidgetJSON_ShapeUnchangedByAssociationFields(t *testing.T) {
	isolateBabysitState(t)
	socket := filepath.Join(t.TempDir(), "aw.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	plain := ipc.WindowState{TaskName: "stale thread", WindowName: "stale thread", Status: "running", Agent: "codex"}
	associated := plain
	associated.Association, associated.SessionID = watch.AssociationUnproven, "019a-thread"
	var outputs []string
	for _, w := range []ipc.WindowState{plain, associated} {
		srv.Broadcast(ipc.StateSnapshot{Windows: []ipc.WindowState{w}, Summary: ipc.StatusSummary{Total: 1, Running: 1}})
		time.Sleep(20 * time.Millisecond)
		out, err := exec.Command(binaryPath, "widget-json", "-socket", socket).CombinedOutput()
		if err != nil {
			t.Fatalf("widget-json: %v\n%s", err, out)
		}
		outputs = append(outputs, string(out))
	}
	if outputs[0] != outputs[1] {
		t.Errorf("widget-json changed with the association fields:\nwithout: %s\nwith:    %s", outputs[0], outputs[1])
	}
	if strings.Contains(outputs[1], "association") || strings.Contains(outputs[1], "019a-thread") {
		t.Errorf("widget-json leaked the association fields: %s", outputs[1])
	}
}
