package status

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// Display separates ordinary sessions, alerts and the read-only Core view. Hook
// details such as native measurements stay attached to their local terminal.
// The daemon's actual Windows and Summary always remain untouched.
type Display struct {
	Windows []watch.WindowState
	Alerts  []watch.WindowState
	Herdr   *watch.HerdrView
	Hooks   map[string]watch.WindowState
	summary watch.StatusSummary
}

// ForDisplay keeps operational alerts visible without counting them as agents.
// Split after matching so the summary keeps the alerts' priority, including
// when a duplicate local hook was removed from the Core view.
func ForDisplay(snap *watch.StateSnapshot) Display {
	d := matchHerdr(snap)
	var sessions []watch.WindowState
	for _, w := range d.Windows {
		if (w.Status == "failed" || w.Status == "escalated") &&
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

// matchHerdr pairs a paneless hook only with the same agent on a fresh local
// root terminal. Remote aliases, helpers and ticket names never match hooks.
func matchHerdr(snap *watch.StateSnapshot) Display {
	d := Display{Windows: snap.Windows, summary: snap.Summary}
	if snap.Herdr == nil {
		return d
	}
	d.Herdr = cleanView(*snap.Herdr)
	roots := make(map[string]*watch.HerdrAgent)
	for _, m := range d.Herdr.Machines {
		for i := range m.Agents {
			a := &m.Agents[i]
			if m.Local && !a.Helper && !a.Stale && herdr.ValidAddress(a.Terminal) {
				roots[a.Terminal] = a
			}
		}
	}
	// Shared clients can report one terminal for multiple sessions. Such
	// hints are ambiguous. Leave all those sessions visible.
	matches := make(map[string]int)
	for _, w := range snap.Windows {
		if matchesRoot(w, roots[w.HerdrTerminal]) {
			matches[w.HerdrTerminal]++
		}
	}
	if len(matches) == 0 {
		return d
	}
	d.Windows = make([]watch.WindowState, 0, len(snap.Windows))
	d.Hooks = make(map[string]watch.WindowState)
	d.summary = watch.StatusSummary{}
	for _, w := range snap.Windows {
		a := roots[w.HerdrTerminal]
		if matches[w.HerdrTerminal] != 1 || !matchesRoot(w, a) {
			d.Windows = append(d.Windows, w)
			countStatus(&d.summary, w.Status)
			continue
		}
		d.Hooks[a.Terminal] = w
		// A wrapper's initial idle may be the only report from an older client.
		// Keep stronger hook signals visible, separately from Core's words.
		switch w.Status {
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

func matchesRoot(w watch.WindowState, a *watch.HerdrAgent) bool {
	if a == nil || w.Session != "" || w.WindowIndex != "" || w.PaneID != "" || w.Association != "" {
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

// AdditionalAttention counts local hook alerts on terminals where neither the
// root nor a helper already contributes to Core's own attention count.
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
		if a.LocalStatus == "need-input" && !covered[a.Terminal] {
			n++
		}
	}
	return n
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
		line += " · stale"
		if m.State != "connected" {
			line += ", " + strings.ReplaceAll(m.State, "_", " ")
		}
	case a.LocalStatus != "":
		line += " · Core " + a.Status + ", local hook"
	case a.Status == "done":
		line += " · turn"
	}
	return line + " (" + widgetStatus(a) + ")"
}

func (d Display) appendHerdr(out *output, cfg Config) {
	v := d.Herdr
	count := len(d.Windows) + v.Total
	out.SessionCount = &count
	localText, localTooltip := out.Text, out.Tooltip
	out.Herdr, out.LocalText, out.LocalTooltip = v, &localText, &localTooltip

	var rows []string
	degraded := v.Stale || v.Truncated
	attention := v.Attention
	for _, m := range v.Machines {
		attention += AdditionalAttention(m)
		degraded = degraded || m.Stale
		if len(m.Agents) == 0 && m.Stale {
			rows = append(rows, "Herdr "+m.Name+" · stale, "+strings.ReplaceAll(m.State, "_", " ")+" (unknown)")
		}
		for _, a := range m.Agents {
			rows = append(rows, HerdrLine(m, a))
			degraded = degraded || a.Stale
			if !a.Helper || a.Status == "blocked" || a.Status == "failed" {
				countStatus(&d.summary, widgetStatus(a))
			}
		}
	}
	if len(rows) == 0 && v.Stale {
		rows = append(rows, "Herdr · stale (unknown)")
	}
	if v.Truncated {
		rows = append(rows, "Herdr · truncated (unknown)")
	}
	if len(rows) == 0 {
		rows = append(rows, "Herdr · no agents")
	}
	text := fmt.Sprintf("Herdr %d", v.Total)
	if attention > 0 {
		text += fmt.Sprintf(" %s %d", cfg.SymbolNeedInput, attention)
		d.summary.NeedInput++ // Truncation can hide the row that needs attention.
	}
	if degraded {
		text += " ?"
	}
	out.Text = strings.TrimSpace(localText + "  " + text)
	out.Tooltip = strings.TrimPrefix(localTooltip+"\n"+escapePango(strings.Join(rows, "\n")), "\n")
	out.Class = highestClass(d.summary)
}

// Only the display copy feeds the widget's color and local counts.
func countStatus(s *watch.StatusSummary, status string) {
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
	}
}
