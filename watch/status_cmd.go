package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/daemon"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/status"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/measurement"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/modelswitch"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// runWidgetJSON implements the hidden plumbing subcommand `widget-json`
// (alias `waybar`): prints a single line of Waybar custom-module JSON and
// exits. This is the exact behavior the old `cenci status` had before
// `status` became the human-readable overview below — every widget frontend
// (noctalia, dms, gnome, plasma, macOS/SwiftBar) and any real Waybar config
// should invoke this subcommand, not `status`.
func runWidgetJSON(args []string) {
	fs := flag.NewFlagSet("widget-json", flag.ExitOnError)
	defaults := config.Default()
	wcfg := status.Config{
		SymbolIdle:            defaults.SymbolIdle,
		SymbolRunning:         defaults.SymbolRunning,
		SymbolDone:            defaults.SymbolDone,
		SymbolNeedInput:       defaults.SymbolNeedInput,
		SymbolStopped:         defaults.SymbolStopped,
		SymbolFailed:          defaults.SymbolFailed,
		SymbolEscalated:       defaults.SymbolEscalated,
		SymbolDispatch:        status.DefaultSymbolDispatch,
		SymbolDispatchRunning: status.DefaultSymbolDispatchRunning,
	}
	fs.StringVar(&wcfg.SocketPath, "socket", ipc.DefaultSocketPath(), "IPC socket path")
	fs.StringVar(&wcfg.SymbolIdle, "symbol-idle", wcfg.SymbolIdle, "symbol for idle state")
	fs.StringVar(&wcfg.SymbolRunning, "symbol-running", wcfg.SymbolRunning, "symbol for running state")
	fs.StringVar(&wcfg.SymbolDone, "symbol-done", wcfg.SymbolDone, "symbol for done state")
	fs.StringVar(&wcfg.SymbolNeedInput, "symbol-input", wcfg.SymbolNeedInput, "symbol for need-input state")
	fs.StringVar(&wcfg.SymbolStopped, "symbol-stopped", wcfg.SymbolStopped, "symbol for stopped (interrupted) state")
	fs.StringVar(&wcfg.SymbolFailed, "symbol-failed", wcfg.SymbolFailed, "symbol for dispatch-failed state")
	fs.StringVar(&wcfg.SymbolEscalated, "symbol-escalated", wcfg.SymbolEscalated, "symbol for a planner-escalated (Input Needed) ticket")
	fs.StringVar(&wcfg.SymbolDispatch, "symbol-dispatch", wcfg.SymbolDispatch, "symbol for the fleet dispatch loop indicator")
	fs.StringVar(&wcfg.SymbolDispatchRunning, "symbol-dispatch-running", wcfg.SymbolDispatchRunning, "symbol for a fleet dispatch pass actively running")
	_ = fs.Parse(args)
	wcfg.BabysitNeedsInput = babysitNeedsInput

	if err := status.Run(wcfg); err != nil {
		if errors.Is(err, status.ErrNoOutput) {
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cenci widget-json: %v\n", err)
		os.Exit(1)
	}
}

// runStatus implements the human-readable `cenci status` overview:
// daemon running/pid, active sessions (read from the same broadcast state
// snapshot widget-json reads), and the embedded fleet dispatch loop's state
// (reusing renderDispatchState, the same renderer `dispatch loop status`
// uses). It degrades gracefully when the daemon is down — it still prints a
// report and always exits 0 (unlike `daemon status`, which exits 1 when not
// running; see the exit-code note in README.md). `--json` prints the daemon,
// session and Herdr parts as one object, under the same exit rule.
func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	socketPath := fs.String("socket", ipc.DefaultSocketPath(), "IPC broadcast socket path")
	eventSocketPath := fs.String("event-socket", ipc.DefaultEventSocketPath(), "event socket path")
	asJSON := fs.Bool("json", false, "print daemon, session and Herdr state as one JSON object")
	_ = fs.Parse(args)
	rejectExtra("cenci status", fs.Args())

	info := daemon.Status(*eventSocketPath, ipc.DefaultPIDPath())
	if !*asJSON {
		fmt.Print(renderHumanStatus(info, *socketPath))
		return
	}
	if err := json.NewEncoder(os.Stdout).Encode(buildStatusReport(info, *socketPath)); err != nil {
		fmt.Fprintf(os.Stderr, "cenci status: %v\n", err)
		os.Exit(1)
	}
}

// statusReport is the `cenci status --json` object.
type statusReport struct {
	Daemon statusDaemon `json:"daemon"`
	// SessionsError is fixed text: a raw error can name the socket path.
	SessionsError   string            `json:"sessions_error,omitempty"`
	SessionCount    int               `json:"session_count"`
	Sessions        []statusSession   `json:"sessions"`
	Alerts          []statusSession   `json:"alerts"`
	OwnedRuns       []status.OwnedRun `json:"owned_runs"`
	Herdr           *watch.HerdrView  `json:"herdr,omitempty"`
	OwnedIncomplete bool              `json:"owned_incomplete,omitempty"`
}

type statusDaemon struct {
	Running bool `json:"running"`
	PID     int  `json:"pid,omitempty"`
}

// statusSession is the part of a window that is printed. A whole WindowState
// would add host paths and session ids.
type statusSession struct {
	Session     string `json:"session"`
	WindowIndex string `json:"window_index"`
	Name        string `json:"name"`
	Agent       string `json:"agent"`
	Status      string `json:"status"`
}

// statusSessions lists the rows that are not owned runs, which have their own
// list. It is never nil. The values come from a socket and JSON encoding keeps
// DEL, C1 and bidi characters, so each goes through oneLine.
func statusSessions(windows []watch.WindowState) []statusSession {
	sessions := make([]statusSession, 0, len(windows))
	for _, w := range windows {
		if w.IsOwnedRun() {
			continue
		}
		sessions = append(sessions, statusSession{
			Session: oneLine(w.Session), WindowIndex: w.WindowIndex,
			Name: oneLine(status.SessionName(w)), Agent: oneLine(w.Agent), Status: oneLine(w.Status),
		})
	}
	return sessions
}

func buildStatusReport(info daemon.StatusInfo, socketPath string) statusReport {
	report := statusReport{
		Daemon:    statusDaemon{Running: info.Running, PID: info.PID},
		Sessions:  []statusSession{},
		Alerts:    []statusSession{},
		OwnedRuns: []status.OwnedRun{},
	}
	snap, err := dispatch.ReadSnapshot(socketPath)
	switch {
	case errors.Is(err, watch.ErrDaemonUnreachable), err == nil && snap == nil:
		report.SessionsError = "daemon not reachable"
	case err != nil:
		report.SessionsError = "error reading snapshot"
	default:
		display := status.ForDisplay(snap)
		report.SessionCount = display.SessionCount()
		report.Sessions = statusSessions(display.Windows)
		report.Alerts = statusSessions(display.Alerts)
		report.OwnedRuns = display.OwnedRuns()
		report.Herdr = display.Herdr
		report.OwnedIncomplete = snap.OwnedIncomplete
	}
	return report
}

// renderHumanStatus renders the report body for runStatus. Split out for
// unit testing without a subprocess.
func renderHumanStatus(info daemon.StatusInfo, socketPath string) string {
	var b strings.Builder

	if info.Running {
		if info.PID > 0 {
			fmt.Fprintf(&b, "daemon: running (pid %d)\n", info.PID)
		} else {
			fmt.Fprintf(&b, "daemon: running (pid unknown)\n")
		}
	} else {
		fmt.Fprintf(&b, "daemon: not running\n")
	}

	snap, err := dispatch.ReadSnapshot(socketPath)
	now := time.Now()
	switch {
	case errors.Is(err, watch.ErrDaemonUnreachable):
		fmt.Fprintf(&b, "sessions: unavailable (daemon not reachable)\n")
	case err != nil:
		fmt.Fprintf(&b, "sessions: unavailable (error reading snapshot: %v)\n", err)
	case snap == nil:
		fmt.Fprintf(&b, "sessions: unavailable (daemon not reachable)\n")
	default:
		display := status.ForDisplay(snap)
		if len(display.Windows) != 0 {
			fmt.Fprintf(&b, "sessions (%d):\n", len(display.Windows))
		} else if display.Herdr == nil && !snap.OwnedIncomplete {
			b.WriteString("sessions: none\n")
		}
		unprovenCodex := false
		for _, w := range display.Windows {
			fmt.Fprintf(&b, "  %s\n", status.FormatSessionLine(w, status.Identity))
			if w.Association == watch.AssociationUnproven {
				fmt.Fprintf(&b, "    %s\n", bindHint(w.SessionID))
				if w.Agent == "codex" {
					unprovenCodex = true
				}
			}
			renderSessionDetails(&b, w, now)
		}
		if unprovenCodex && runtime.GOOS == "linux" {
			b.WriteString("For automatic pane detection in a new tmux session, launch 'codex --no-daemon'.\n")
		}
		if snap.OwnedIncomplete {
			b.WriteString("owned Herdr runs: some may be missing (launch records could not be read)\n")
		}
		if display.Herdr != nil {
			renderHerdr(&b, display, now)
		}
		if len(display.Alerts) > 0 {
			fmt.Fprintf(&b, "alerts (%d):\n", len(display.Alerts))
			for _, w := range display.Alerts {
				fmt.Fprintf(&b, "  %s\n", status.FormatAlertLine(w, status.Identity))
			}
		}
	}

	// The configured estimate is the dispatch input; it is printed on its own
	// line and never mixed into the native lines above.
	if err == nil && snap != nil && len(snap.Headroom) > 0 {
		b.WriteString(renderBudgetHeadroom(snap.Headroom))
	}

	dstate := dispatch.ResolveDispatchState("", socketPath, io.Discard)
	b.WriteString(renderDispatchState(dstate))
	b.WriteString(renderBabysitRecovery(snap, err))
	b.WriteString(renderBabysitSection())

	return b.String()
}

func renderSessionDetails(b *strings.Builder, w watch.WindowState, now time.Time) {
	for _, sw := range w.ModelSwitches {
		// The snapshot comes from a socket, so the values are
		// sanitized again before they reach the terminal.
		fmt.Fprintf(b, "    %s\n", modelswitch.FormatLine(
			modelswitch.SanitizeModel(sw.FromModel), modelswitch.SanitizeModel(sw.ToModel),
			sw.Subagent, modelswitch.SanitizeAgentType(sw.AgentType), sw.Fallback))
	}
	if w.ModelSwitchesMore > 0 {
		fmt.Fprintf(b, "    %s\n", modelswitch.FormatMore(w.ModelSwitchesMore))
	}
	if w.NativeMeasurement != nil {
		renderNativeLines(b, w.NativeMeasurement, now)
	}
}

func renderHerdr(b *strings.Builder, d status.Display, now time.Time) {
	v := d.Herdr
	attention := v.Attention
	for _, m := range v.Machines {
		attention += status.AdditionalAttention(m)
	}
	fmt.Fprintf(b, "Herdr (read-only, %d total, %d needing attention)", v.Total, attention)
	if v.RefreshedAt != "" {
		fmt.Fprintf(b, " · refreshed %s", v.RefreshedAt)
	}
	if v.Stale {
		b.WriteString(" · stale")
	}
	if v.Truncated {
		b.WriteString(" · truncated")
	}
	b.WriteByte('\n')
	for _, m := range v.Machines {
		state := strings.ReplaceAll(m.State, "_", " ")
		if m.Stale {
			state += ", stale"
		}
		fmt.Fprintf(b, "  %s (%s, %d total, %d needing attention)\n", m.Name, state, m.Total, m.Attention+status.AdditionalAttention(m))
		for _, a := range m.Agents {
			if !d.Shows(m, a) {
				continue
			}
			fmt.Fprintf(b, "    %s\n", d.Line(m, a))
			if w, ok := d.Hooks[a.Terminal]; ok && m.Local && !a.Helper {
				renderSessionDetails(b, w, now)
			}
		}
	}
}

// babysitNeedsInput is the widget's babysit_needs_input source (#1713): how many
// supervisors wait for a human, or nil, which omits the key, inside a sandbox
// (the supervisors' state is not there), when the state directory cannot be
// listed, or when any state file is unreadable (an unreadable file may be a
// needs-input supervisor, so a count could under-count). status.Run calls it only
// after it read a snapshot.
func babysitNeedsInput() *int {
	if inSandbox() {
		return nil
	}
	rows, unreadable, err := babysit.List("")
	if err != nil || len(unreadable) > 0 {
		return nil
	}
	n := babysit.NeedsInputCount(rows)
	return &n
}

// renderBabysitRecovery is the `babysit recovery:` part of `cenci status` (#1850),
// printed right before the `babysit:` section: the latest recovery scan's counts
// (`(stale)` when that scan failed, timed out or is overdue) and one line per blocked
// PR with its reason and next action. snap and err are the snapshot read the report
// already made: no daemon is `unknown (daemon not running)`, a read that failed any other
// way `unknown (snapshot unreadable)` and a snapshot without the object (no scan has
// finished, or an older daemon) `unknown (not reported)`. Inside a sandbox it prints
// nothing: the scan runs on the host.
//
// The counts come from the snapshot; the socket carries no entries (#1937), so the blocked
// lines come from the host-private summary file, and only when its counts and stale flag
// equal the snapshot's and it lists as many blocked entries as those counts claim.
// Otherwise one note line follows the counts and no PR line is printed:
// `  host summary: unavailable (missing)`, `(unreadable)` or `(out of date)`. The file
// values are sanitized and bounded again, as a stray writer could have changed it.
func renderBabysitRecovery(snap *watch.StateSnapshot, err error) string {
	switch {
	case inSandbox():
		return ""
	case errors.Is(err, watch.ErrDaemonUnreachable), err == nil && snap == nil:
		return "babysit recovery: unknown (daemon not running)\n"
	case err != nil:
		return "babysit recovery: unknown (snapshot unreadable)\n"
	case snap.BabysitRecovery == nil:
		return "babysit recovery: unknown (not reported)\n"
	}
	r := snap.BabysitRecovery
	var b strings.Builder
	fmt.Fprintf(&b, "babysit recovery: %d pending, %d recovered, %d blocked", r.Pending, r.Recovered, r.Blocked)
	if r.Stale {
		b.WriteString(" (stale)")
	}
	b.WriteByte('\n')
	file, exists, ferr := daemon.ReadBabysitRecoveryFile(daemon.BabysitRecoveryDir())
	blockedListed := 0
	for _, e := range file.Entries {
		if e.Outcome == "blocked" {
			blockedListed++
		}
	}
	var note string
	switch {
	case ferr != nil:
		note = "unreadable"
	case !exists:
		note = "missing"
	case file.Pending != r.Pending || file.Recovered != r.Recovered || file.Blocked != r.Blocked || file.Stale != r.Stale,
		blockedListed != r.Blocked:
		note = "out of date"
	}
	if note != "" {
		fmt.Fprintf(&b, "  host summary: unavailable (%s)\n", note)
		return b.String()
	}
	for _, e := range file.Entries {
		if e.Outcome != "blocked" {
			continue
		}
		fmt.Fprintf(&b, "  %s#%s blocked: %s; next: %s\n",
			recoveryText(e.Repo, 100), recoveryText(e.PR, 20), recoveryText(e.Reason, 200), recoveryText(e.NextAction, 300))
	}
	return b.String()
}

// recoveryText is a socket-sourced value made safe for one terminal line (oneLine: a
// newline, an escape and the bidi controls become spaces) and cut at limit runes.
func recoveryText(s string, limit int) string {
	s = oneLine(s)
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return s
}

// renderBabysitSection is the `babysit:` part of `cenci status` (#1713): one
// compact line per supervisor state file, `babysit: none` when nothing is armed,
// `babysit: unavailable (<reason>)` when the directory cannot be listed and
// `babysit: host only` inside a sandbox. It reads the state files and nothing
// else, and never fails the report: an unreadable file is a `state unreadable` line.
func renderBabysitSection() string {
	if inSandbox() {
		return "babysit: host only\n"
	}
	rows, _, err := babysit.List("")
	if err != nil {
		return fmt.Sprintf("babysit: unavailable (%s)\n", strings.Join(strings.Fields(err.Error()), " "))
	}
	if len(rows) == 0 {
		return "babysit: none\n"
	}
	var b strings.Builder
	b.WriteString("babysit:\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "  %s\n", r.StatusLine())
	}
	return b.String()
}

// bindHint is the line under an unproven Codex session (#1529): its hooks
// arrive, but no tmux pane could be proven, so the user binds it by hand. The
// id came from a socket, so it is printed only when it matches the session-id
// pattern `cenci bind` accepts; anything else becomes a placeholder.
func bindHint(sessionID string) string {
	if !measurement.ValidSessionID(sessionID) {
		sessionID = "<session-id>"
	}
	return "hint: hooks were delivered but no tmux association is proven; run 'cenci bind " + sessionID + "' in the session's tmux pane"
}

const (
	nativeNotReported = "unknown (not reported)"
	nativeInvalid     = "unknown (invalid)"
	nativeExpired     = "expired (reset passed)"
	nativeStale       = "stale"
)

// renderNativeLines writes the two native-measurement lines under a session.
// The sample came from a socket, so every value is checked again here instead of
// trusting what the daemon stored: a nil value is never shown as zero, a value
// out of range is "unknown (invalid)", and free text goes through
// measurement.SanitizeKind. The quota line is labelled session-scoped plan
// quota and the context line carries no quota wording, so one is never read as
// the other.
func renderNativeLines(b *strings.Builder, m *watch.NativeMeasurement, now time.Time) {
	suffix := nativeSuffix(m, now)
	fmt.Fprintf(b, "    context: %s — %s\n", nativeContextText(m), suffix)
	fmt.Fprintf(b, "    plan quota (native, session-scoped): %s — %s\n", nativeQuotaText(m, now), suffix)
}

// nativeSuffix is the source and age tail of both native lines. The source is
// always claude: the measurement mode accepts only `-agent claude`. A measured_at
// that does not parse, or is past measurement.FutureTolerance ahead of now (the
// cap the parser applies), is "unknown (invalid)", never a fresh age.
func nativeSuffix(m *watch.NativeMeasurement, now time.Time) string {
	source := "source: claude " + measurement.SanitizeKind(m.Source)
	measuredAt, err := time.Parse(time.RFC3339, m.MeasuredAt)
	if err != nil || measuredAt.After(now.Add(measurement.FutureTolerance)) {
		return source + ", measured " + nativeInvalid
	}
	suffix := fmt.Sprintf("%s, measured %s ago", source, nativeAge(now.Sub(measuredAt)))
	if measurement.Freshness(measuredAt, now) == nativeStale {
		suffix += " (stale)"
	}
	return suffix
}

// nativeAge renders d in one compact unit, rounded down: s, m, h, then d from
// 48h. A negative d (a sample slightly ahead of this clock) is 0s.
func nativeAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d/time.Second), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// nativeMissingText is the placeholder for a field the sample has no value for:
// "unknown (invalid)" when the daemon rejected it, "unknown (not reported)" when
// it was never sent.
func nativeMissingText(m *watch.NativeMeasurement, path string) string {
	if slices.Contains(m.Invalid, path) {
		return nativeInvalid
	}
	return nativeNotReported
}

// nativePercent renders v as a percentage with at most one decimal (a trailing
// ".0" is dropped, so a real 0.4 never reads as 0), or the placeholder for a
// nil value or one outside [0, upper].
func nativePercent(m *watch.NativeMeasurement, v *float64, upper float64, path string) string {
	switch {
	case v == nil:
		return nativeMissingText(m, path)
	case math.IsNaN(*v) || *v < 0 || *v > upper:
		return nativeInvalid
	default:
		return strings.TrimSuffix(strconv.FormatFloat(*v, 'f', 1, 64), ".0") + "%"
	}
}

// nativeCount renders a whole-number context field, or the placeholder.
func nativeCount(m *watch.NativeMeasurement, v *int64, lowest int64, path string) string {
	switch {
	case v == nil:
		return nativeMissingText(m, path)
	case *v < lowest:
		return nativeInvalid
	default:
		return strconv.FormatInt(*v, 10)
	}
}

func nativeContextText(m *watch.NativeMeasurement) string {
	c := m.Context
	if c == nil {
		return nativeMissingText(m, "context")
	}
	percent := nativePercent(m, c.Percent, math.Inf(1), "context.percent")
	// Over-window is worked out from the percentage, not from the stored flag.
	if c.Percent != nil && *c.Percent > 100 {
		percent += " (over window)"
	}
	return fmt.Sprintf("percent %s, tokens %s, window %s", percent,
		nativeCount(m, c.Tokens, 0, "context.tokens"), nativeCount(m, c.Window, 1, "context.window"))
}

func nativeQuotaText(m *watch.NativeMeasurement, now time.Time) string {
	if m.Quota == nil {
		return nativeMissingText(m, "rate_limits")
	}
	if len(m.Quota) == 0 {
		return "none reported"
	}
	// rate_limits[<i>] paths index the input array, but Quota skips every entry
	// that was rejected as a non-object, so walk past those input indexes.
	windows := make([]string, 0, len(m.Quota))
	input := 0
	for _, w := range m.Quota {
		for slices.Contains(m.Invalid, rateLimitPath(input)) {
			input++
		}
		windows = append(windows, nativeWindowText(m, w, rateLimitPath(input), now))
		input++
	}
	return strings.Join(windows, ", ")
}

func rateLimitPath(i int) string {
	return "rate_limits[" + strconv.Itoa(i) + "]"
}

// nativeWindowText renders one quota window: `<kind> <p>% used, resets in <age>`,
// or `<kind> expired (reset passed)` with no percentage once the reset passed.
func nativeWindowText(m *watch.NativeMeasurement, w watch.NativeQuotaWindow, path string, now time.Time) string {
	kind := nativeKind(w.Kind)

	resets := "resets " + nativeMissingText(m, path+".resets_at")
	if w.ResetsAt != "" {
		resetsAt, err := time.Parse(time.RFC3339, w.ResetsAt)
		switch {
		case err != nil:
			resets = "resets " + nativeInvalid
		case measurement.QuotaState(resetsAt, now) == nativeExpired:
			return kind + " " + nativeExpired
		default:
			resets = "resets in " + nativeAge(resetsAt.Sub(now))
		}
	}

	used := nativePercent(m, w.PercentUsed, 100, path+".percent_used")
	if w.PercentUsed != nil && used != nativeInvalid {
		used += " used"
	} else {
		used = "used " + used
	}
	return kind + " " + used + ", " + resets
}

// nativeKind passes the two closed window labels through and reduces every
// other value to "unknown:" plus a sanitized label.
func nativeKind(kind string) string {
	if kind == "five_hour" || kind == "weekly" {
		return kind
	}
	return "unknown:" + measurement.SanitizeKind(strings.TrimPrefix(kind, "unknown:"))
}

// renderBudgetHeadroom renders the configured budget estimate (the dispatch
// input) as one separately labelled line: `<agent> <p>%` pairs in key order.
// Keys and values come from a socket, so keys are sanitized and a value outside
// [0, 1] is "unknown (invalid)".
func renderBudgetHeadroom(headroom map[string]float64) string {
	parts := make([]string, 0, len(headroom))
	for _, k := range slices.Sorted(maps.Keys(headroom)) {
		value := nativeInvalid
		if v := headroom[k]; !math.IsNaN(v) && v >= 0 && v <= 1 {
			value = fmt.Sprintf("%d%%", int(math.Floor(v*100+0.5)))
		}
		parts = append(parts, measurement.SanitizeKind(k)+" "+value)
	}
	return "budget headroom (configured estimate): " + strings.Join(parts, "  ") + "\n"
}
