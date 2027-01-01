package status

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/modelswitch"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Display separates ordinary sessions, alerts and the read-only Core view. Hook
// details such as native measurements stay attached to their local terminal,
// and an owned run takes the place of its terminal's Core row.
// The daemon's actual Windows and Summary always remain untouched.
type Display struct {
	Windows []watch.WindowState
	Alerts  []watch.WindowState
	Herdr   *watch.HerdrView
	// Hooks is the hook session or owned run paired with each local terminal.
	Hooks map[string]watch.WindowState
	// all is every window with owned values cleaned, paired and alert rows
	// included.
	all []watch.WindowState
	// owned is every owned run, paired or not, in snapshot order.
	owned []watch.WindowState
	// replaced names the local terminals whose stale Core rows an owned run
	// stands in for. Herdr itself keeps them.
	replaced map[string]bool
	summary  watch.StatusSummary
}

// ForDisplay keeps operational alerts visible without counting them as agents.
// Split after matching so the summary keeps the alerts' priority, including
// when a duplicate local hook was removed from the Core view.
func ForDisplay(snap *watch.StateSnapshot) Display {
	d := matchHerdr(snap)
	var sessions []watch.WindowState
	for _, w := range d.Windows {
		// An owned run is never an alert: an oversized snapshot can strip
		// the terminal hint that would otherwise set it apart.
		if (w.Status == "failed" || w.Status == "escalated") && !w.IsOwnedRun() &&
			w.Agent == "" && w.Session == "" && w.WindowIndex == "" && w.PaneID == "" &&
			w.SessionID == "" && w.HerdrTerminal == "" && w.Association == "" {
			d.Alerts = append(d.Alerts, w)
			continue
		}
		sessions = append(sessions, w)
	}
	d.Windows = sessions
	return d
}

// matchHerdr pairs an owned run with the fresh local root terminal at its
// address, and a paneless hook only with the same agent on such a terminal.
// Remote aliases, helpers and ticket names never match either.
func matchHerdr(snap *watch.StateSnapshot) Display {
	windows := cleanOwned(snap.Windows)
	d := Display{Windows: windows, all: windows, summary: snap.Summary}
	if snap.Herdr == nil {
		d.owned = ownedRows(windows)
		return d
	}
	d.Herdr = cleanView(*snap.Herdr)
	// An expired view makes every owned status old too.
	expired := d.Herdr.Stale
	roots := make(map[string]*watch.HerdrAgent)
	listed := make(map[string]bool) // local root terminals, stale ones included
	for _, m := range d.Herdr.Machines {
		expired = expired || m.Local && m.Stale
		for i := range m.Agents {
			a := &m.Agents[i]
			if !m.Local || a.Helper || !herdr.ValidAddress(a.Terminal) {
				continue
			}
			listed[a.Terminal] = true
			if !a.Stale {
				roots[a.Terminal] = a
			}
		}
	}

	pairs := make(map[int]*watch.HerdrAgent) // window index to its terminal
	claimed := make(map[string]bool)         // terminals an owned run holds
	d.replaced = make(map[string]bool)
	for i := range windows {
		w := &windows[i]
		if !w.IsOwnedRun() {
			continue
		}
		if expired {
			w.Status, w.OwnedStatus = "unknown", "unknown"
		}
		if a := roots[w.HerdrTerminal]; a != nil && !claimed[a.Terminal] {
			pairs[i], claimed[a.Terminal] = a, true
		} else if a == nil && listed[w.HerdrTerminal] {
			d.replaced[w.HerdrTerminal] = true
		}
	}
	d.owned = ownedRows(windows)

	// Shared clients can report one terminal for multiple sessions. Such
	// hints are ambiguous. Leave all those sessions visible.
	matches := make(map[string]int)
	for _, w := range windows {
		if matchesRoot(w, roots[w.HerdrTerminal]) {
			matches[w.HerdrTerminal]++
		}
	}
	for i, w := range windows {
		if matches[w.HerdrTerminal] == 1 && !claimed[w.HerdrTerminal] && matchesRoot(w, roots[w.HerdrTerminal]) {
			pairs[i] = roots[w.HerdrTerminal]
		}
	}
	// The daemon's summary stands unless a row is paired or expiry changed an
	// owned status.
	recount := len(pairs) > 0 || expired && len(d.owned) > 0
	if !recount {
		return d
	}

	d.Windows = make([]watch.WindowState, 0, len(windows))
	d.Hooks = make(map[string]watch.WindowState)
	d.summary = watch.StatusSummary{}
	for i, w := range windows {
		a, paired := pairs[i]
		if !paired {
			d.Windows = append(d.Windows, w)
			countStatus(&d.summary, countedStatus(w))
			continue
		}
		d.Hooks[a.Terminal] = w
		// A wrapper's initial idle may be the only report from an older client.
		// Keep stronger hook signals visible, separately from Core's words.
		switch w.Status {
		case "failed", "escalated":
			a.LocalStatus = w.Status
		case "need-input":
			if a.Status != "blocked" && a.Status != "failed" {
				a.LocalStatus = w.Status
			}
		case "running", "done", "stopped":
			if a.Status == "idle" || a.Status == "unknown" {
				a.LocalStatus = w.Status
			}
		}
	}
	return d
}

// cleanOwned copies the windows and rechecks every value an owned row renders,
// as cleanView does for the Core view. The snapshot itself is not changed.
func cleanOwned(windows []watch.WindowState) []watch.WindowState {
	cleaned := slices.Clone(windows)
	for i := range cleaned {
		w := &cleaned[i]
		if !w.IsOwnedRun() {
			continue
		}
		switch w.OwnedStatus {
		case "working", "waiting for input", "interrupted", "turn complete",
			"workflow complete", "failed", "escalated", "unknown":
		default:
			w.OwnedStatus = "unknown"
		}
		w.WindowName, w.Agent = cleanToken(w.WindowName), cleanToken(w.Agent)
		w.Workflow, w.Status = cleanToken(w.Workflow), cleanToken(w.Status)
		if w.Model != "" {
			w.Model = modelswitch.SanitizeModel(w.Model)
		}
		// An owned run is local, so a remote address is as invalid as any other.
		if !herdr.ValidAddress(w.HerdrTerminal) {
			w.HerdrTerminal = ""
		}
	}
	return cleaned
}

func ownedRows(windows []watch.WindowState) []watch.WindowState {
	var owned []watch.WindowState
	for _, w := range windows {
		if w.IsOwnedRun() {
			owned = append(owned, w)
		}
	}
	return owned
}

func matchesRoot(w watch.WindowState, a *watch.HerdrAgent) bool {
	if a == nil || w.IsOwnedRun() || w.Session != "" || w.WindowIndex != "" || w.PaneID != "" || w.Association != "" {
		return false
	}
	return herdr.MatchesAgent(w.Agent, a.Agent)
}

// The socket carries only bounded tokens. Recheck them at the renderer so
// command lines, paths, controls and SwiftBar action separators stay out of
// both structured JSON and terminal output.
var herdrToken = regexp.MustCompile(`^[\pL\pN._+#-]{1,96}$`)

func cleanToken(s string) string {
	if !herdrToken.MatchString(s) {
		return "unknown"
	}
	return s
}

func cleanView(v watch.HerdrView) *watch.HerdrView {
	if _, err := time.Parse(time.RFC3339, v.RefreshedAt); err != nil {
		v.RefreshedAt = ""
	}
	if v.Stale {
		v.Total, v.Attention = 0, 0
	}
	machines := make([]watch.HerdrMachine, 0, len(v.Machines))
	for _, m := range v.Machines {
		switch m.State {
		case "connected", "connecting", "unreachable", "needs_login", "needs_update":
		default:
			m.State = "unknown"
		}
		m.Stale = m.Stale || v.Stale || m.State != "connected"
		if m.Stale {
			m.Total, m.Attention = 0, 0
		}
		agents := make([]watch.HerdrAgent, 0, len(m.Agents))
		for _, a := range m.Agents {
			a.ID, a.Agent, a.Name = cleanToken(a.ID), cleanToken(a.Agent), cleanToken(a.Name)
			a.LocalStatus = ""
			a.RepoKey = "" // Only LazyBoards needs this repository hint.
			a.Stale = a.Stale || m.Stale
			if !herdr.ValidLocator(m.Name, m.Local, a.Terminal) {
				a.Terminal, a.Stale = "unknown", true
			}
			switch a.Status {
			case "idle", "working", "blocked", "failed", "done":
			default:
				a.Status = "unknown"
			}
			if a.Stale {
				a.Status = "unknown"
			}
			agents = append(agents, a)
		}
		m.Name = cleanToken(m.Name)
		m.Agents = agents
		machines = append(machines, m)
	}
	v.Machines = machines
	return &v
}

// AdditionalAttention counts local failures, waits and escalations on terminals
// where neither the root nor a helper already contributes to Core's own
// attention count.
func AdditionalAttention(m watch.HerdrMachine) int {
	if !m.Local {
		return 0
	}
	covered := make(map[string]bool)
	for _, a := range m.Agents {
		if a.Status == "blocked" || a.Status == "failed" {
			covered[a.Terminal] = true
		}
	}
	n := 0
	for _, a := range m.Agents {
		if (a.LocalStatus == "need-input" || a.LocalStatus == "escalated" || a.LocalStatus == "failed") && !covered[a.Terminal] {
			n++
			covered[a.Terminal] = true
		}
	}
	// Older partial views may hide a blocked helper behind a quiet root.
	// The same terminal cannot need attention twice.
	return min(n, max(0, m.Total-m.Attention))
}

func widgetStatus(a watch.HerdrAgent) string {
	if a.LocalStatus != "" {
		return a.LocalStatus
	}
	switch a.Status {
	case "blocked":
		return "need-input"
	case "working":
		return "running"
	default:
		return a.Status
	}
}

// HerdrLine keeps the full address at the start for narrow plugin menus
// and the parenthesized status token last for their line parsers.
func HerdrLine(m watch.HerdrMachine, a watch.HerdrAgent) string {
	line := fmt.Sprintf("Herdr %s - %s (%s)", a.Terminal, a.Name, a.Agent)
	if a.Helper {
		line += " helper"
	}
	switch {
	case a.Stale:
		line += staleNote(m.State)
	case a.LocalStatus != "":
		line += " · Core " + a.Status + ", local hook"
	}
	if widgetStatus(a) == "done" {
		line += " · turn complete"
	}
	return line + " (" + widgetStatus(a) + ")"
}

// staleNote marks a stale row, naming the machine state unless it is connected.
func staleNote(state string) string {
	if state == "connected" {
		return " · stale"
	}
	return " · stale, " + strings.ReplaceAll(state, "_", " ")
}

// Shows reports whether a Core row is listed. A stale row an owned run stands
// in for is not.
func (d Display) Shows(m watch.HerdrMachine, a watch.HerdrAgent) bool {
	return !m.Local || !d.replaced[a.Terminal]
}

// Line is the row for one Core terminal: the owned run paired with it, else
// HerdrLine.
func (d Display) Line(m watch.HerdrMachine, a watch.HerdrAgent) string {
	if w, ok := d.pairedRun(m, a); ok {
		if state := withCoreAlert(countedStatus(w), a.Status); state != countedStatus(w) {
			w.OwnedStatus += ", Core " + a.Status
			w.Status = state
		}
		return FormatSessionLine(w, Identity)
	}
	return HerdrLine(m, a)
}

func (d Display) pairedRun(m watch.HerdrMachine, a watch.HerdrAgent) (watch.WindowState, bool) {
	w, ok := d.Hooks[a.Terminal]
	return w, ok && m.Local && !a.Helper && w.IsOwnedRun()
}

func withCoreAlert(state, core string) string {
	if core == "failed" {
		return "failed"
	}
	if core == "blocked" && state != "failed" && state != "escalated" {
		return "need-input"
	}
	return state
}

// Each fresh root supplies its terminal's state. An alert can raise that
// state even on an owned run or a terminal with only helper reports.
func (d Display) terminalStates(m watch.HerdrMachine) map[string]string {
	states := make(map[string]string)
	for _, a := range m.Agents {
		if a.Stale || a.Helper {
			continue
		}
		state := widgetStatus(a)
		if w, ok := d.pairedRun(m, a); ok {
			state = countedStatus(w)
		}
		states[a.Terminal] = state
	}
	for _, a := range m.Agents {
		if a.Stale || !d.Shows(m, a) || (a.Status != "blocked" && a.Status != "failed") {
			continue
		}
		states[a.Terminal] = withCoreAlert(states[a.Terminal], a.Status)
	}
	return states
}

func (d Display) appendHerdr(out *output, cfg Config) {
	v := d.Herdr
	localText, localTooltip := out.Text, out.Tooltip
	out.Herdr, out.LocalText, out.LocalTooltip = v, &localText, &localTooltip
	var core watch.StatusSummary
	unknown := 0
	for _, m := range v.Machines {
		for _, state := range d.terminalStates(m) {
			core.Total++
			if !countStatus(&core, state) {
				unknown++
			}
			if !v.Truncated || state != "done" {
				countStatus(&d.summary, state)
			}
		}
	}
	out.Class = highestClass(d.summary)
	count := len(d.Windows) + core.Total
	switch {
	case v.Stale:
		out.Text = "Herdr offline"
	case v.Truncated:
		// The wire preserves full totals but no per-state breakdown. A
		// hidden alert raises priority without adding a fictitious session.
		count = d.SessionCount()
		out.Text = "Herdr partial"
		switch {
		case core.Failed > 0:
			out.Text += " " + cfg.SymbolFailed
		case core.Escalated > 0:
			out.Text += fmt.Sprintf(" %s %d+", cfg.SymbolEscalated, core.Escalated)
		case core.NeedInput > 0 || v.Attention > 0:
			out.Text += " " + cfg.SymbolNeedInput
			if out.Class != "failed" && out.Class != "escalated" {
				out.Class = "need-input"
			}
		}
	case core.Total == 0:
		out.Text = "Herdr 0"
	default:
		out.Text = cfg.counts(core, unknown)
	}
	out.SessionCount = &count
	if localText != "" {
		if len(d.Windows)+len(d.Alerts) > 0 {
			out.Text += " · Local " + localText
		} else {
			out.Text += "  " + localText // only headroom or dispatch
		}
	}
	out.Tooltip = strings.Trim(localTooltip+"\n"+escapePango(d.herdrDetails()), "\n")
}

func (d Display) herdrDetails() string {
	v := d.Herdr
	var rows []string
	var freshness []string
	if v.Stale {
		freshness = append(freshness, "stale")
	}
	if v.RefreshedAt != "" {
		freshness = append(freshness, "refreshed "+v.RefreshedAt)
	}
	if len(freshness) > 0 {
		rows = append(rows, "Herdr · "+strings.Join(freshness, ", "))
	}
	if v.Truncated {
		attention := v.Attention
		for _, m := range v.Machines {
			attention += AdditionalAttention(m)
		}
		rows = append(rows, fmt.Sprintf("Herdr · truncated, %d needing attention", attention))
	} else if !v.Stale && len(v.Machines) == 0 {
		rows = append(rows, "Herdr · no agents")
	}
	for _, m := range v.Machines {
		if m.Stale {
			rows = append(rows, "Herdr "+m.Name+staleNote(m.State)+" (unknown)")
		} else {
			rows = append(rows, fmt.Sprintf("Herdr %s · %d total, %d needing attention", m.Name, m.Total, m.Attention+AdditionalAttention(m)))
		}
		for _, a := range m.Agents {
			if d.Shows(m, a) {
				rows = append(rows, d.Line(m, a))
			}
		}
	}
	return strings.Join(rows, "\n")
}

// countedStatus is the status a row is counted under. An interrupted owned run
// that may still be at its prompt reads unknown in its row, and still counts as
// stopped, as in the daemon's summary.
func countedStatus(w watch.WindowState) string {
	if w.IsOwnedRun() && w.OwnedStatus == "interrupted" {
		return "stopped"
	}
	return w.Status
}

// countStatus reports whether the display has a counter for this state.
func countStatus(s *watch.StatusSummary, status string) bool {
	switch status {
	case "running":
		s.Running++
	case "need-input":
		s.NeedInput++
	case "failed":
		s.Failed++
	case "escalated":
		s.Escalated++
	case "done":
		s.Done++
	case "idle":
		s.Idle++
	case "stopped":
		s.Stopped++
	default:
		return false
	}
	return true
}
