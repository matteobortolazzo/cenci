package status

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/modelswitch"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// ErrNoOutput signals that the waybar module should be hidden (exit 1).
var ErrNoOutput = errors.New("no output")

// DefaultSymbolDispatch is the default glyph shown when the fleet dispatch
// loop is enabled (U+27F3, per planning Q&A #1). It lives in this package
// (not internal/config) since SymbolDispatch is status-render-only, mirroring
// the SymbolFailed wiring precedent.
const DefaultSymbolDispatch = "⟳"

// DefaultSymbolDispatchRunning is the default glyph shown when a fleet
// dispatch pass is actively running (U+2699, per planning Q&A #1). The
// plain gear was chosen specifically to match the size/weight of the
// existing ⟳/▶ glyphs, avoiding the heavier-glyph size mismatch observed in
// DMS. Like DefaultSymbolDispatch, it lives in this package (not
// internal/config) since it is status-render-only, mirroring the
// DefaultSymbolDispatch precedent.
const DefaultSymbolDispatchRunning = "⚙"

// pangoReplacer escapes the three Pango markup-special characters for text
// interpolated into the Waybar tooltip, which Waybar renders as Pango
// markup. This is a single non-overlapping left-to-right pass, so the "&"
// it introduces when escaping "<"/">" is never itself re-escaped. This is
// distinct from sanitizeLastError in internal/dispatch/combined.go, which
// defends SwiftBar (a different renderer with a different threat model) —
// do not merge the two.
var pangoReplacer = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// escapePango escapes &, <, > for safe interpolation into Pango markup.
func escapePango(s string) string {
	return pangoReplacer.Replace(s)
}

// Identity is a no-op escape function for FormatSessionLine callers that
// render plain text (no markup) and so don't need Pango escaping — e.g.
// renderHumanStatus in status_cmd.go.
func Identity(s string) string { return s }

// FormatSessionLine renders the unified per-window session line shared by
// `cenci status` (human output, via renderHumanStatus in status_cmd.go) and
// `widget-json`/waybar (tooltip, via Format below), so the two render sites
// can't drift out of sync (#405):
//
//   - Tmux-backed:  "session:index - name (agent) (status)"
//   - Sessionless:  "(no session) - name (agent) (status)"
//
// A missing/blank name renders as the literal placeholder "(untitled)"
// (never blank); a missing/blank agent renders as "(unknown)" (never
// blank/silently dropped). status stays the trailing parenthesized token,
// unchanged in wording — several plugins parse tooltip lines by an
// end-anchored "(status)" regex, so status must never move out of the final
// position.
//
// An owned run has its own form, which names the run and never its
// prompt-derived task, and says where it runs and what cenci knows about it:
//
//	"Herdr t3 - name (agent) · owned workflow, owned status (status)"
//	"(no session) - name (agent) · owned workflow, owned status (status)"
//
// escape is applied to every free-text field (session, name, agent) before
// interpolation. Pass escapePango for markup-rendering consumers (the waybar
// tooltip) or Identity for plain-text consumers (the human status line).
func FormatSessionLine(w ipc.WindowState, escape func(string) string) string {
	agent := w.Agent
	if agent == "" {
		agent = "unknown"
	}
	agent = escape(agent)

	if w.IsOwnedRun() {
		where := "(no session)"
		if w.HerdrTerminal != "" {
			where = "Herdr " + escape(w.HerdrTerminal)
		}
		return fmt.Sprintf("%s - %s (%s) · owned %s, %s (%s)", where, escape(w.WindowName), agent,
			escape(w.Workflow), escape(w.OwnedStatus), escape(w.Status))
	}

	name := escape(SessionName(w))
	if w.Session == "" {
		return fmt.Sprintf("(no session) - %s (%s) (%s)", name, agent, w.Status)
	}
	return fmt.Sprintf("%s:%s - %s (%s) (%s)", escape(w.Session), w.WindowIndex, name, agent, w.Status)
}

// SessionName is the name a session is shown under.
func SessionName(w ipc.WindowState) string {
	if !w.ManuallyNamed && w.TaskName != "" {
		return w.TaskName
	}
	if w.WindowName == "" {
		return "(untitled)"
	}
	return w.WindowName
}

// OwnedRun is the JSON entry for one owned run, paired with a Core terminal or
// not. It carries no repository key.
type OwnedRun struct {
	Terminal    string `json:"terminal,omitempty"`
	Name        string `json:"name"`
	Agent       string `json:"agent"`
	Status      string `json:"status"`
	Owned       string `json:"owned"`
	OwnedStatus string `json:"owned_status"`
	Workflow    string `json:"workflow"`
	Model       string `json:"model,omitempty"`
}

// OwnedRuns lists every owned run in snapshot order. It is never nil.
func (d Display) OwnedRuns() []OwnedRun {
	runs := make([]OwnedRun, 0, len(d.owned))
	for _, w := range d.owned {
		runs = append(runs, OwnedRun{
			Terminal: w.HerdrTerminal, Name: w.WindowName, Agent: w.Agent, Status: w.Status,
			Owned: w.Owned, OwnedStatus: w.OwnedStatus, Workflow: w.Workflow, Model: w.Model,
		})
	}
	return runs
}

// SessionCount is the number of sessions shown, each owned terminal once.
// Alerts, helpers and stale Core rows are not counted.
func (d Display) SessionCount() int {
	if d.Herdr == nil {
		return len(d.Windows)
	}
	return len(d.Windows) + d.Herdr.Total
}

// FormatAlertLine turns the reconciler's ticket join key into a ticket
// reference. Stall and babysit messages already describe their source.
// Keep the final status token for desktop plugins that parse it.
func FormatAlertLine(w ipc.WindowState, escape func(string) string) string {
	name := w.WindowName
	if number, ok := strings.CutSuffix(name, "-implement"); ok {
		if n, err := strconv.ParseUint(number, 10, 64); err == nil && n > 0 {
			name = "Ticket #" + number
		}
	}
	return fmt.Sprintf("%s (%s)", escape(name), w.Status)
}

// Config holds the symbol settings for waybar output.
type Config struct {
	SocketPath      string
	SymbolIdle      string
	SymbolRunning   string
	SymbolDone      string
	SymbolNeedInput string
	SymbolStopped   string
	SymbolFailed    string
	// SymbolEscalated (#826) is the glyph for Summary.Escalated -- a ticket
	// the unattended planner escalated (Input Needed), distinct from
	// SymbolNeedInput's live-session-mid-turn meaning. Deliberately a
	// different glyph from both SymbolNeedInput and SymbolFailed so the two
	// concepts never render identically.
	SymbolEscalated       string
	SymbolDispatch        string
	SymbolDispatchRunning string
	// BabysitNeedsInput (#1713) counts the babysit supervisors waiting for a human.
	BabysitNeedsInput func() *int
}

// output is the Waybar custom module JSON protocol.
type output struct {
	Text     string               `json:"text"`
	Tooltip  string               `json:"tooltip"`
	Class    string               `json:"class"`
	Alt      string               `json:"alt"`
	Headroom map[string]float64   `json:"headroom,omitempty"`
	Dispatch *watch.DispatchState `json:"dispatch,omitempty"`
	// ModelSwitches (#1179) carries one entry per session that has model
	// switches. Omitted when no session has one; the tooltip is unchanged.
	ModelSwitches []SessionModelSwitches `json:"model_switches,omitempty"`
	// BabysitNeedsInput (#1713) is how many babysit supervisors wait for a
	// human, 0 included. Omitted when Config.BabysitNeedsInput is unset or
	// answers nil; the text, tooltip and class are unchanged.
	BabysitNeedsInput *int `json:"babysit_needs_input,omitempty"`
	// Structured clients group Core terminals themselves. Empty local strings
	// are significant when Herdr is the only source of activity.
	Herdr        *watch.HerdrView `json:"herdr,omitempty"`
	LocalText    *string          `json:"local_text,omitempty"`
	LocalTooltip *string          `json:"local_tooltip,omitempty"`
	// Alerts, helpers and stale Core rows are visible without contributing
	// to the session count. Supply the count even when it is zero.
	SessionCount *int `json:"session_count,omitempty"`
	// OwnedRuns (#1908) is omitted when there is no owned run.
	OwnedRuns []OwnedRun `json:"owned_runs,omitempty"`
}

// SessionModelSwitches is the widget JSON entry for one session's model
// switches: the window identity plus the switches the daemon kept and the count
// past its cap.
type SessionModelSwitches struct {
	Session     string              `json:"session"`
	WindowIndex string              `json:"window_index"`
	WindowName  string              `json:"window_name"`
	Switches    []watch.ModelSwitch `json:"switches"`
	More        int                 `json:"more"`
}

// modelSwitchEntries collects the per-session model switch entries in window
// order; a session with neither switches nor overflow contributes nothing.
// The snapshot comes from a socket, so the switch values are sanitized again.
func modelSwitchEntries(windows []ipc.WindowState) []SessionModelSwitches {
	var entries []SessionModelSwitches
	for _, w := range windows {
		if len(w.ModelSwitches) == 0 && w.ModelSwitchesMore == 0 {
			continue
		}
		// A copy that is never nil: an overflow-only entry encodes [] not null.
		switches := make([]watch.ModelSwitch, 0, len(w.ModelSwitches))
		for _, sw := range w.ModelSwitches {
			sw.FromModel = modelswitch.SanitizeModel(sw.FromModel)
			sw.ToModel = modelswitch.SanitizeModel(sw.ToModel)
			sw.Source = modelswitch.SanitizeSource(sw.Source)
			if sw.AgentType != "" { // set only for a subagent
				sw.AgentType = modelswitch.SanitizeAgentType(sw.AgentType)
			}
			switches = append(switches, sw)
		}
		entries = append(entries, SessionModelSwitches{
			Session:     w.Session,
			WindowIndex: w.WindowIndex,
			WindowName:  w.WindowName,
			Switches:    switches,
			More:        w.ModelSwitchesMore,
		})
	}
	return entries
}

// Run connects to the IPC socket, reads one snapshot, prints Waybar JSON, and exits.
func Run(cfg Config) error {
	client, err := ipc.Dial(cfg.SocketPath)
	if err != nil {
		// Daemon not running — tell caller to hide the module.
		return ErrNoOutput
	}
	defer func() { _ = client.Close() }()

	snap, err := client.ReadSnapshot()
	if err != nil {
		// Read error — tell caller to hide the module.
		return ErrNoOutput
	}

	out := Format(snap, cfg)
	if out.Alt == "none" {
		// No sessions, Herdr view or dispatch loop — hide the module.
		return ErrNoOutput
	}
	return printJSON(out)
}

// Format converts a state snapshot into Waybar output. The babysit count is read
// only for a module that is shown, and only here, after a snapshot exists.
func Format(snap *ipc.StateSnapshot, cfg Config) output {
	out := formatSnapshot(widgetSnapshot(snap), cfg)
	if out.Alt != "none" && cfg.BabysitNeedsInput != nil {
		out.BabysitNeedsInput = cfg.BabysitNeedsInput()
	}
	return out
}

// widgetSnapshot keeps completed turns visible until Core finishes the terminal.
// Keep failures and interruptions visible, and leave the full history for status.
func widgetSnapshot(snap *ipc.StateSnapshot) *ipc.StateSnapshot {
	finished := func(w watch.WindowState) bool {
		return w.IsOwnedRun() && w.HerdrFinished && w.Status == "done"
	}
	if !slices.ContainsFunc(snap.Windows, finished) {
		return snap
	}
	view := *snap
	view.Windows = slices.DeleteFunc(slices.Clone(snap.Windows), finished)
	removed := len(snap.Windows) - len(view.Windows)
	view.Summary.Done -= removed
	view.Summary.Total -= removed
	return &view
}

func formatSnapshot(snap *ipc.StateSnapshot, cfg Config) output {
	dispatchGlyph, dispatchLine := formatDispatch(cfg, snap.Dispatch)
	dispatchEnabled := snap.Dispatch != nil && snap.Dispatch.Enabled

	if len(snap.Windows) == 0 && snap.Herdr == nil {
		out := output{
			Text:    "",
			Tooltip: "no agent sessions",
			Class:   "none",
			Alt:     "none",
		}
		appendDispatch(&out, dispatchGlyph, dispatchLine)
		if dispatchEnabled {
			out.Alt = "dispatch-only"
			out.Dispatch = snap.Dispatch
		}
		return out
	}

	// Build text: counts for non-zero statuses. Failed leads — it is the
	// loudest and highest-priority state; Escalated (#826) is next, ahead of
	// need-input/running.
	display := ForDisplay(snap)
	sum := display.summary
	var parts []string
	if sum.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolFailed, sum.Failed))
	}
	if sum.Escalated > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolEscalated, sum.Escalated))
	}
	if sum.Running > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolRunning, sum.Running))
	}
	if sum.NeedInput > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolNeedInput, sum.NeedInput))
	}
	if sum.Done > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolDone, sum.Done))
	}
	if sum.Stopped > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolStopped, sum.Stopped))
	}
	if sum.Idle > 0 {
		parts = append(parts, fmt.Sprintf("%s %d", cfg.SymbolIdle, sum.Idle))
	}
	text := strings.Join(parts, "  ")

	// List real sessions first, then identify each non-session alert.
	var lines []string
	for _, w := range display.Windows {
		lines = append(lines, FormatSessionLine(w, escapePango))
	}
	for _, w := range display.Alerts {
		lines = append(lines, "Alert · "+FormatAlertLine(w, escapePango))
	}
	tooltip := strings.Join(lines, "\n")

	// Class: highest-priority status.
	class := highestClass(sum)

	out := output{
		Text:    text,
		Tooltip: tooltip,
		Class:   class,
		Alt:     "active",

		ModelSwitches: modelSwitchEntries(display.all),
		OwnedRuns:     display.OwnedRuns(),
	}

	if len(snap.Headroom) > 0 {
		headroomText := formatHeadroom(snap.Headroom)
		if out.Text != "" {
			out.Text += "  " + headroomText
		} else {
			out.Text = headroomText
		}
		if out.Tooltip != "" {
			out.Tooltip += "\n" + headroomText
		} else {
			out.Tooltip = headroomText
		}
		out.Headroom = snap.Headroom
	}

	appendDispatch(&out, dispatchGlyph, dispatchLine)
	if dispatchEnabled {
		out.Dispatch = snap.Dispatch
	}
	if display.Herdr != nil {
		display.appendHerdr(&out, cfg)
	} else if len(display.Alerts) > 0 {
		count := display.SessionCount()
		out.SessionCount = &count
	}

	return out
}

// appendDispatch appends the dispatch glyph/tooltip line to an in-progress
// output, following the same "append with separator, else set" pattern used
// for headroom text. No-op when glyph/line are empty (loop disabled/absent).
func appendDispatch(out *output, glyph, line string) {
	if glyph != "" {
		if out.Text != "" {
			out.Text += "  " + glyph
		} else {
			out.Text = glyph
		}
	}
	if line != "" {
		if out.Tooltip != "" {
			out.Tooltip += "\n" + line
		} else {
			out.Tooltip = line
		}
	}
}

// formatDispatch renders the fleet dispatch loop's compact glyph and tooltip
// summary line. Returns empty strings for both when the loop is nil or
// disabled, so callers can byte-compatibly skip the indicator entirely.
func formatDispatch(cfg Config, d *watch.DispatchState) (glyph string, line string) {
	if d == nil || !d.Enabled {
		return "", ""
	}

	summary := "dispatch: on"
	if d.Interval != "" {
		summary = fmt.Sprintf("dispatch: on (%s)", d.Interval)
	}
	switch {
	case d.LastError != "":
		summary += fmt.Sprintf(" — last run failed: %s", escapePango(d.LastError))
	case d.LastRunAt != "":
		summary += fmt.Sprintf(" — last run %s, %d dispatched / %d skipped", formatLastRunTime(d.LastRunAt), d.LastDispatched, d.LastSkipped)
	}

	glyph = cfg.SymbolDispatch
	if d.PassRunning {
		glyph = cfg.SymbolDispatchRunning
	}

	return glyph, summary
}

// formatLastRunTime renders an RFC 3339 timestamp as local HH:MM. Falls back
// to the raw string on a parse error (defensive; the daemon always emits
// RFC 3339).
func formatLastRunTime(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return rfc3339
	}
	return t.Local().Format("15:04")
}

// formatHeadroom renders per-agent headroom percentages sorted by agent key
// for stable, deterministic output (map iteration order is nondeterministic).
// Invariant: agent keys are currently a fixed claude/codex whitelist from
// local config, not attacker/session-controllable — if that ever becomes
// dynamic/user-derived, re-check this (and the JXA mirror in
// cenci.5s.sh) for injection into downstream rendering.
func formatHeadroom(headroom map[string]float64) string {
	keys := make([]string, 0, len(headroom))
	for k := range headroom {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d%%", k, headroomPercent(headroom[k])))
	}
	return strings.Join(parts, "  ")
}

// headroomPercent converts a 0.0-1.0 headroom fraction to an integer percent,
// rounding half up (e.g. 0.156 -> 16).
func headroomPercent(frac float64) int {
	return int(math.Floor(frac*100 + 0.5))
}

// headroomClass returns the threshold class for a headroom percentage:
// >25% normal, 10-25% (inclusive) warning, <10% critical.
//
// Not called from Format(): per the plan's Q&A, waybar renders headroom as
// plain-text percentages only (no Pango markup, so no in-text coloring is
// possible there) — see formatHeadroom. Threshold coloring is a SwiftBar-only
// concern (colorForHeadroom in cenci.5s.sh), and JXA cannot call into Go,
// so that JS mirrors this logic rather than sharing it. This function exists
// as the canonical, independently-tested definition of the threshold rule
// (see TestHeadroomClass_Boundaries) that the JXA implementation is kept in
// sync with.
func headroomClass(pct int) string {
	switch {
	case pct > 25:
		return "normal"
	case pct >= 10:
		return "warning"
	default:
		return "critical"
	}
}

// highestClass returns the CSS class for the highest-priority status:
// failed > escalated > need-input > running > done > stopped > idle (#826
// inserted escalated between failed and need-input).
func highestClass(sum ipc.StatusSummary) string {
	if sum.Failed > 0 {
		return "failed"
	}
	if sum.Escalated > 0 {
		return "escalated"
	}
	if sum.NeedInput > 0 {
		return "need-input"
	}
	if sum.Running > 0 {
		return "running"
	}
	if sum.Done > 0 {
		return "done"
	}
	if sum.Stopped > 0 {
		return "stopped"
	}
	if sum.Idle > 0 {
		return "idle"
	}
	return "none"
}

func printJSON(out output) error {
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(data))
	return err
}
