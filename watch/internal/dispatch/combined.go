package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// loopCheckInterval bounds configuration latency without changing dispatch
// cadence. The supervisor polls at least this often and runs passes only at
// their configured deadlines. It is a var only as a test seam, like the package's
// other seams: a test that drives RunCombinedLoop shortens it and must restore it
// with t.Cleanup.
var loopCheckInterval = 60 * time.Second

type combinedScheduler struct {
	enabled       bool
	lastCompleted time.Time
	next          time.Time
}

func effectiveInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return loopCheckInterval
	}
	return d
}

// plan applies the current configuration and reports whether a pass is due.
// An enable transition always runs immediately; interval edits move the next
// deadline relative to the previous completion without inventing a pass.
func (s *combinedScheduler) plan(now time.Time, cfg Config) (run bool, wait time.Duration) {
	if !cfg.LoopEnabled {
		s.enabled = false
		s.lastCompleted = time.Time{}
		s.next = time.Time{}
		return false, loopCheckInterval
	}
	if !s.enabled {
		s.enabled = true
		s.next = now
	}
	if !s.lastCompleted.IsZero() {
		s.next = s.lastCompleted.Add(effectiveInterval(cfg.DaemonInterval))
	}
	if !now.Before(s.next) {
		return true, 0
	}
	return false, minDuration(loopCheckInterval, s.next.Sub(now))
}

func (s *combinedScheduler) complete(now time.Time, cfg Config) {
	s.lastCompleted = now
	s.next = now.Add(effectiveInterval(cfg.DaemonInterval))
}

func minDuration(a, b time.Duration) time.Duration {
	if b < a {
		return b
	}
	return a
}

// RunCombinedLoop is the daemon-owned supervisor. It reloads configuration
// every minute (or sooner when a pass is due), while dispatching only at the
// configured cadence. Individual pass failures are published and logged but
// do not stop the daemon.
func RunCombinedLoop(ctx context.Context, configPath string, ctrl run.Controller, mut TicketMutator, out io.Writer, attention chan<- watch.AttentionUpdate) {
	if out == nil {
		out = os.Stdout
	}
	store := NewStateStore("")
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64
	var scheduler combinedScheduler
	stall := newStallTracker()

	for {
		cfg, ok := reloadConfig(configPath, out)
		if !ok {
			if !waitContext(ctx, loopCheckInterval) {
				return
			}
			continue
		}
		state.Interval = stateInterval(cfg.DaemonInterval)
		runPass, wait := scheduler.plan(time.Now(), cfg)
		if !cfg.LoopEnabled {
			state.Enabled = false
			state.PassRunning = false
			state.LastError = ""
			state.Stalled = nil
			windows = nil
			headroom = nil
			stall.reset()
			publish(ctx, attention, &state, nil, nil)
		} else if runPass {
			runCombinedPass(ctx, cfg, ctrl, mut, out, store, attention, &state, &windows, &headroom, stall)
			scheduler.complete(time.Now(), cfg)
			wait = minDuration(loopCheckInterval, effectiveInterval(cfg.DaemonInterval))
		}
		if !waitContext(ctx, wait) {
			return
		}
	}
}

func waitContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func stateInterval(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return formatInterval(d)
}

// combinedTick remains a deterministic single-pass helper for direct tests.
// Scheduling is deliberately owned by combinedScheduler above.
func combinedTick(ctx context.Context, configPath string, ctrl run.Controller, mut TicketMutator, out io.Writer, store ReconcileStore, attention chan<- watch.AttentionUpdate, state *watch.DispatchState, windows *[]watch.WindowState, headroom *map[string]float64) time.Duration {
	cfg, ok := reloadConfig(configPath, out)
	if !ok {
		return loopCheckInterval
	}
	state.Interval = stateInterval(cfg.DaemonInterval)
	if !cfg.LoopEnabled {
		state.Enabled = false
		state.PassRunning = false
		state.LastError = ""
		state.Stalled = nil
		*windows = nil
		*headroom = nil
		publish(ctx, attention, state, nil, nil)
		return loopCheckInterval
	}
	runCombinedPass(ctx, cfg, ctrl, mut, out, store, attention, state, windows, headroom, nil)
	return effectiveInterval(cfg.DaemonInterval)
}

// runCombinedPass runs one dispatch pass and one reconcile pass and publishes the
// result. stall (#1710) is the loop-owned absence tracker, nil for the test-only
// combinedTick: only a pass given one asks dispatch for its session report, feeds
// the tracker with it and publishes the stalled repos. The stall entries and the
// reconcile badges (*windows) are separate lists merged only at publish, so the
// badge retention below can never keep, duplicate or drop a stall entry, and the
// start-of-pass publish carries the stalls the previous pass raised instead of
// flickering them off for the length of the pass.
func runCombinedPass(ctx context.Context, cfg Config, ctrl run.Controller, mut TicketMutator, out io.Writer, store ReconcileStore, attention chan<- watch.AttentionUpdate, state *watch.DispatchState, windows *[]watch.WindowState, headroom *map[string]float64, stall *stallTracker) {
	state.Enabled = true
	state.Interval = stateInterval(cfg.DaemonInterval)
	state.PassRunning = true
	state.Stalled = stall.records()
	publish(ctx, attention, state, withStallWindows(*windows, stall), *headroom)

	halves := runPassHalves(cfg, ctrl, mut, out, store, stall)
	decisions, dispatchErr := halves.Decisions, halves.DispatchErr
	result, reconcileErr := halves.Result, halves.ReconcileErr

	state.PassRunning = false
	state.LastRunAt = time.Now().UTC().Format(time.RFC3339)
	state.LastDispatched = countSpawned(decisions)
	state.LastSkipped = countSkipped(decisions)
	state.LastError = sanitizeLastError(passError(dispatchErr, reconcileErr))
	if errors.Is(reconcileErr, ErrReconcileStateUnreadable) {
		// #883: a corruption-held pass produced no verdict -- result.Failed
		// and result.Escalated are empty because the pass never ran, not
		// because the tickets recovered. Rebuilding the badge list from them
		// would clear every failed/escalated badge the last *successful*
		// pass raised, rendering a held reconciler as "all healthy" in
		// tmux/waybar -- the exact opposite of the hold's intent. Retain the
		// previous pass's badges verbatim until a reconcile pass actually
		// completes. Scoped to the sentinel only: a generic
		// reconcile_pass_failed (collection error, gh outage) keeps today's
		// rebuild-from-result behavior.
		logf(out, "reconcile: state unreadable, retaining %d badge(s) from the last successful pass\n", len(*windows))
	} else {
		*windows = append(failedWindows(result.Failed), escalatedWindows(result.Escalated)...)
	}
	*headroom = computeHeadroom(cfg)
	state.Stalled = stall.records()
	publish(ctx, attention, state, withStallWindows(*windows, stall), *headroom)
}

// passHalves is what the two halves of one combined pass produced: the dispatch
// half's decisions and error and the reconcile half's result and error.
type passHalves struct {
	Decisions    []Decision
	DispatchErr  error
	Result       ReconcileResult
	ReconcileErr error
}

// runPassHalves runs the dispatch half and then the reconcile half of one combined
// pass (#1784) and returns both halves' outcomes unpublished, so the parity tests
// can compare a shared pass with an unshared one without reading log lines.
// stall is the loop's absence tracker, nil when the caller keeps none; only a pass
// given one asks dispatch for its session report. The pass-scoped observation
// store is built here, once per call, through newPassObsFn: a pass never inherits
// one from the pass before it.
func runPassHalves(cfg Config, ctrl run.Controller, mut TicketMutator, out io.Writer, store ReconcileStore, stall *stallTracker) passHalves {
	obs := newPassObsFn()
	var report *sessionReport
	if stall != nil {
		report = &sessionReport{}
	}
	decisions, dispatchErr := runOnce(cfg, ctrl, withPassObs(mut, obs), false, out, report, obs)
	stall.observe(cfg, report, out)
	result, reconcileErr := runReconcileOnce(cfg, mut, false, out, store, obs)
	return passHalves{Decisions: decisions, DispatchErr: dispatchErr, Result: result, ReconcileErr: reconcileErr}
}

// withStallWindows is the attention list to publish: the reconcile badges plus
// the tracker's stall entries, as a fresh slice so the published update never
// aliases either source. With no stall entry it is the badges themselves.
func withStallWindows(badges []watch.WindowState, stall *stallTracker) []watch.WindowState {
	stalls := stall.windows()
	if len(stalls) == 0 {
		return badges
	}
	merged := make([]watch.WindowState, 0, len(badges)+len(stalls))
	merged = append(merged, badges...)
	return append(merged, stalls...)
}

// sanitizeLastError normalizes a pass error for safe inclusion in the
// status JSON's pipe-delimited/menu frontends: it replaces the field
// delimiter and line breaks with spaces, then collapses whitespace runs.
func sanitizeLastError(s string) string {
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("|", " ", "\n", " ", "\r", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func passError(dispatchErr, reconcileErr error) string {
	// #883: the corruption sentinel outranks a simultaneous dispatchErr --
	// unlike a transient dispatch failure, it is the only reason that
	// persists until a human acts, so it must never be masked by a same-pass
	// dispatch hiccup.
	if errors.Is(reconcileErr, ErrReconcileStateUnreadable) {
		return "reconcile_state_unreadable"
	}
	// #927: the per-repo session gate's sentinels outrank the generic
	// dispatch_pass_failed token (but never reconcile_state_unreadable
	// above), so a permanent per-repo misconfiguration is distinguishable
	// from a transient dispatch failure. Unconfigured outranks missing when
	// both occurred this pass (an arbitrary but stable tie-break -- either
	// token already tells the operator "go look at the dispatch log").
	if errors.Is(dispatchErr, ErrSessionUnconfigured) {
		return "dispatch_session_unconfigured"
	}
	if errors.Is(dispatchErr, ErrSessionMissing) {
		return "dispatch_session_missing"
	}
	// #1464: a session that could not be probed ranks after missing -- an
	// absent session is a definite misconfiguration, a probe error may be a
	// transient tmux outage.
	if errors.Is(dispatchErr, ErrSessionProbeFailed) {
		return "dispatch_session_probe_failed"
	}
	if dispatchErr != nil {
		return "dispatch_pass_failed"
	}
	if reconcileErr != nil {
		return "reconcile_pass_failed"
	}
	return ""
}

func publish(ctx context.Context, attention chan<- watch.AttentionUpdate, state *watch.DispatchState, windows []watch.WindowState, headroom map[string]float64) {
	if attention == nil {
		return
	}
	s := *state
	u := watch.AttentionUpdate{Dispatch: &s, Windows: windows, Headroom: headroom}
	select {
	case attention <- u:
	case <-ctx.Done():
	}
}

// countSpawned counts the decisions whose spawn succeeded (#1566): the launches
// of one pass, which DispatchState.LastDispatched reports.
func countSpawned(decisions []Decision) int {
	n := 0
	for _, d := range decisions {
		if d.Spawned {
			n++
		}
	}
	return n
}

func countSkipped(decisions []Decision) int {
	n := 0
	for _, d := range decisions {
		if d.Action == ActionSkip {
			n++
		}
	}
	return n
}

func computeHeadroom(cfg Config) map[string]float64 {
	up, ok := buildBudgetProvider(cfg, time.Now()).(*UsageProvider)
	if !ok {
		return map[string]float64{}
	}
	return up.Headroom()
}

func failedWindows(failed []Ticket) []watch.WindowState {
	out := make([]watch.WindowState, 0, len(failed))
	for _, t := range failed {
		out = append(out, watch.WindowState{WindowName: failedWindowName(t), Status: "failed"})
	}
	return out
}

func failedWindowName(t Ticket) string { return fmt.Sprintf("%d-implement", t.Number) }

// escalatedWindows mirrors failedWindows (#826): the reconciler's Escalated
// list (tickets labeled Input Needed) becomes synthetic attention windows
// with status "escalated", reusing the same `<number>-implement` join-key
// name helper. Kept as its own status (never "failed") so the daemon can
// count it into Summary.Escalated instead of Summary.Failed.
func escalatedWindows(escalated []Ticket) []watch.WindowState {
	out := make([]watch.WindowState, 0, len(escalated))
	for _, t := range escalated {
		out = append(out, watch.WindowState{WindowName: failedWindowName(t), Status: "escalated"})
	}
	return out
}
