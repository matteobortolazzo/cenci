package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func TestFailedWindowsMapping(t *testing.T) {
	got := failedWindows([]Ticket{
		{Repo: "o/r", Number: 42, Title: "Fix the thing!"},
		{Repo: "o/r", Number: 7, Title: ""},
	})
	if len(got) != 2 {
		t.Fatalf("got %d windows, want 2", len(got))
	}
	// Dispatch always runs the implement workflow, so the synthetic failed
	// entry carries the `<number>-implement` join shape regardless of title.
	if got[0].WindowName != "42-implement" || got[0].Status != "failed" {
		t.Errorf("window[0] = %+v, want 42-implement/failed", got[0])
	}
	if got[1].WindowName != "7-implement" || got[1].Status != "failed" {
		t.Errorf("window[1] = %+v, want 7-implement/failed", got[1])
	}
}

// TestEscalatedWindowsMapping mirrors TestFailedWindowsMapping (#826): the
// synthetic entry reuses the same `<number>-implement` name helper as
// failedWindows, but with status "escalated" -- distinct from "failed" so
// the daemon can count it separately (never through Summary.Failed).
func TestEscalatedWindowsMapping(t *testing.T) {
	got := escalatedWindows([]Ticket{
		{Repo: "o/r", Number: 42, Title: "Fix the thing!"},
		{Repo: "o/r", Number: 7, Title: ""},
	})
	if len(got) != 2 {
		t.Fatalf("got %d windows, want 2", len(got))
	}
	if got[0].WindowName != "42-implement" || got[0].Status != "escalated" {
		t.Errorf("window[0] = %+v, want 42-implement/escalated", got[0])
	}
	if got[1].WindowName != "7-implement" || got[1].Status != "escalated" {
		t.Errorf("window[1] = %+v, want 7-implement/escalated", got[1])
	}
}

// AC10 (#1291): an OOM-exhausted ticket is an ordinary dispatch-failed ticket
// to the daemon: it appears in ReconcileResult.Failed exactly once and becomes
// exactly one synthetic failed window -- also when its failed label edit kept
// failing until the apply-retry escalation landed.
func TestOOMExhaustedTicketCountsOnceAsFailedWindow(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name          string
		mut           TicketMutator
		applyFailures int
	}{
		{"failed label edit lands", &fakeMutator{}, 0},
		{"failed label edit escalates to reconcile-stuck", &escalatingMutator{}, reconcileConfig().ApplyRetryBudget - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps, store := oomRetryApplyFixture(now)
			deps.OOMRetries = map[string]int{"o/r#42": 3}
			store.state.ApplyFailures = map[string]int{"o/r#42": tc.applyFailures}

			res, _ := applyReconcile(oomRunnerConfig(), deps, tc.mut, false, io.Discard, store)

			if rec := res.Recoveries[0]; rec.Kind != RecoveryFailed || firstLine(rec.Comment) != failedMarker {
				t.Fatalf("recovery = %q %q, want RecoveryFailed with failedMarker", rec.Kind, firstLine(rec.Comment))
			}
			want := []watch.WindowState{{WindowName: "42-implement", Status: "failed"}}
			if got := failedWindows(res.Failed); !reflect.DeepEqual(got, want) {
				t.Errorf("failed windows = %+v, want exactly %+v", got, want)
			}
		})
	}
}

// After a combined (daemon) pass that spawns two workers, DispatchState reports
// LastDispatched 2 (#1566): the count comes from the pass's own decisions, not
// from an in-memory quota tally. A pass that spawns nothing reports 0.
func TestCombinedTickLastDispatchedCountsSpawnedWorkers(t *testing.T) {
	loop := newFilterLoop(t, watch.StateSnapshot{},
		filterPassIssue{number: 42, milestone: 3}, filterPassIssue{number: 43, milestone: 3})
	spawned := recordSpawns(t)
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer

	loop.write(t, "")
	combinedTick(context.Background(), loop.path, fakeController{}, &fakeMutator{}, &buf, &memStore{}, attention, &state, &windows, &headroom)

	if !reflect.DeepEqual(*spawned, []string{"42", "43"}) {
		t.Fatalf("spawned %v, want tickets 42 and 43\n%s", *spawned, buf.String())
	}
	if state.LastDispatched != 2 {
		t.Errorf("LastDispatched = %d, want 2", state.LastDispatched)
	}

	// Nothing eligible the next pass (a milestone filter excludes both): 0, not
	// the running total.
	drainAttention(attention)
	loop.write(t, filterMilestone7)
	combinedTick(context.Background(), loop.path, fakeController{}, &fakeMutator{}, &buf, &memStore{}, attention, &state, &windows, &headroom)
	if state.LastDispatched != 0 {
		t.Errorf("LastDispatched = %d after a pass that spawned nothing, want 0", state.LastDispatched)
	}
}

// --- combinedTick headroom wiring (#169) ---
//
// combinedTick computes per-agent-type headroom from the same UsageProvider
// machinery Budget() uses, on its existing interval, and delivers it into the
// pushed watch.AttentionUpdate alongside the existing failed-window overlay.

// writeDispatchConfig writes a raw "dispatch" block to configPath, giving
// tests full control over fields (agentLimits, claudeSessionDir) that
// seedDispatchConfig's EnrollRepo-only helper does not expose.
func writeDispatchConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing dispatch config %s: %v", path, err)
	}
}

func TestCombinedTickPushesHeadroomWhenAgentLimitsConfigured(t *testing.T) {
	dir := t.TempDir()
	sessionDir := filepath.Join(dir, "claude-sessions")
	project := filepath.Join(sessionDir, "project-a")
	writeFixtureJSONL(t, project, "s1.jsonl", fmt.Sprintf(
		`{"type":"assistant","timestamp":%q,"message":{"usage":{"output_tokens":1000}}}
`, time.Now().UTC().Format(time.RFC3339Nano)))

	configPath := filepath.Join(dir, "config.json")
	writeDispatchConfig(t, configPath, fmt.Sprintf(
		`{"dispatch":{"loopEnabled":true,"repos":[],"agentLimits":{"claude":{"fiveHourTokens":10000,"weeklyTokens":100000}},"claudeSessionDir":%q}}`,
		sessionDir))
	mut := &fakeMutator{}
	store := &memStore{}
	// Capacity 2: an enabled tick sends a start-of-tick and an end-of-tick
	// update synchronously, and nothing drains between the two sends.
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer
	ctx := context.Background()
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64

	combinedTick(ctx, configPath, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	<-attention // start-of-tick: headroom is computed only in the end-of-tick publish.

	select {
	case update := <-attention: // end-of-tick
		h, ok := update.Headroom["claude"]
		if !ok {
			t.Fatalf("expected claude to be present in headroom map, got %v", update.Headroom)
		}
		if h <= 0 || h >= 1 {
			t.Errorf("claude headroom = %v, want strictly between 0 and 1 (partial usage recorded)", h)
		}
	default:
		t.Fatal("expected an end-of-tick attention push on a successful tick")
	}
}

// TestCombinedTickStartOfTickReusesPreviousEndOfTickHeadroom locks in that the
// start-of-tick publish carries the previous tick's end-of-tick Headroom
// forward (per the approved plan's "previous run's fields otherwise
// unchanged") instead of publishing nil, which would blank the headroom
// overlay in tmux/waybar for the whole duration of the dispatch+reconcile
// pass on every tick.
func TestCombinedTickStartOfTickReusesPreviousEndOfTickHeadroom(t *testing.T) {
	dir := t.TempDir()
	sessionDir := filepath.Join(dir, "claude-sessions")
	project := filepath.Join(sessionDir, "project-a")
	writeFixtureJSONL(t, project, "s1.jsonl", fmt.Sprintf(
		`{"type":"assistant","timestamp":%q,"message":{"usage":{"output_tokens":1000}}}
`, time.Now().UTC().Format(time.RFC3339Nano)))

	configPath := filepath.Join(dir, "config.json")
	writeDispatchConfig(t, configPath, fmt.Sprintf(
		`{"dispatch":{"loopEnabled":true,"repos":[],"agentLimits":{"claude":{"fiveHourTokens":10000,"weeklyTokens":100000}},"claudeSessionDir":%q}}`,
		sessionDir))
	mut := &fakeMutator{}
	store := &memStore{}
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer
	ctx := context.Background()
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64

	combinedTick(ctx, configPath, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	<-attention // tick 1 start-of-tick: nothing published yet, headroom still nil.
	tick1End := <-attention
	if len(tick1End.Headroom) == 0 {
		t.Fatalf("expected tick 1 end-of-tick to carry a non-empty headroom map, got %v", tick1End.Headroom)
	}

	combinedTick(ctx, configPath, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	tick2Start := <-attention
	if !reflect.DeepEqual(tick2Start.Headroom, tick1End.Headroom) {
		t.Errorf("tick 2 start-of-tick Headroom = %v, want tick 1's end-of-tick Headroom %v carried forward", tick2Start.Headroom, tick1End.Headroom)
	}
	<-attention // drain tick 2 end-of-tick
}

func TestCombinedTickHeadroomEmptyWhenNoAgentLimitsConfigured(t *testing.T) {
	dir := t.TempDir()
	path := seedDispatchConfig(t, dir, "o/A")
	mut := &fakeMutator{}
	store := &memStore{}
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer
	ctx := context.Background()
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64

	combinedTick(ctx, path, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	<-attention // start-of-tick: headroom is computed only in the end-of-tick publish.

	select {
	case update := <-attention: // end-of-tick
		if len(update.Headroom) != 0 {
			t.Errorf("expected empty headroom map with no agentLimits configured, got %v", update.Headroom)
		}
	default:
		t.Fatal("expected an end-of-tick attention push on a successful tick")
	}
}

// TestSanitizeLastError locks in sanitizeLastError's contract: it replaces
// the status JSON's field delimiter (`|`) and line breaks (`\n`, `\r`) with
// spaces, then collapses runs of whitespace into one space, trimmed. This
// guarantees passError's current enum-literal outputs pass through
// unchanged (the key behavior-preservation assertion) while defending the
// future case where passError is enriched with real error text.
func TestSanitizeLastError(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty passthrough", input: "", want: ""},
		{name: "current enum literal unchanged", input: "dispatch_pass_failed", want: "dispatch_pass_failed"},
		{name: "reconcile_state_unreadable token unchanged (#883)", input: "reconcile_state_unreadable", want: "reconcile_state_unreadable"},
		{name: "pipe", input: "boom | bang", want: "boom bang"},
		{name: "newline", input: "line1\nline2", want: "line1 line2"},
		{name: "CRLF collapses to one space", input: "a\r\nb", want: "a b"},
		{name: "mixed delimiters and repeated whitespace", input: "err|\n\r  detail", want: "err detail"},
		{name: "trim and internal collapse", input: "  leading and trailing  ", want: "leading and trailing"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitizeLastError(tt.input)
			if got != tt.want {
				t.Errorf("sanitizeLastError(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// -- #883: badge retention on a corruption-held reconcile pass (Q2) --

// TestCombinedTickRetainsPriorBadgesWhenReconcileStateUnreadable is the
// direct regression test for Q2: when reconciliation aborts on the
// corruption sentinel, result.Failed/result.Escalated are empty because the
// pass never ran (not because the tickets recovered). runCombinedPass must
// retain the caller-owned windows slice verbatim rather than rebuilding it
// from the (empty) result, which would otherwise render a held reconciler as
// "all healthy" in tmux/waybar.
func TestCombinedTickRetainsPriorBadgesWhenReconcileStateUnreadable(t *testing.T) {
	dir := t.TempDir()
	path := seedDispatchConfig(t, dir, "o/A")
	mut := &fakeMutator{}
	store := &sentinelLoadFailingStore{}
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer
	ctx := context.Background()
	state := watch.DispatchState{DaemonRunning: true}
	windows := []watch.WindowState{
		{WindowName: "1-implement", Status: "failed"},
		{WindowName: "2-implement", Status: "escalated"},
	}
	var headroom map[string]float64

	combinedTick(ctx, path, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	<-attention // start-of-tick
	<-attention // end-of-tick

	if len(windows) != 2 {
		t.Fatalf("expected the prior badges to be retained on a corruption-held pass, got %+v", windows)
	}
	var foundFailed, foundEscalated bool
	for _, w := range windows {
		if w.WindowName == "1-implement" && w.Status == "failed" {
			foundFailed = true
		}
		if w.WindowName == "2-implement" && w.Status == "escalated" {
			foundEscalated = true
		}
	}
	if !foundFailed || !foundEscalated {
		t.Errorf("expected both the previous failed and escalated badges to survive unchanged, got %+v", windows)
	}
	if state.LastError != "reconcile_state_unreadable" {
		t.Errorf("state.LastError = %q, want reconcile_state_unreadable", state.LastError)
	}
}

// TestCombinedTickClearsPriorBadgesWhenReconcileSucceeds is the anti-catch-all
// companion to the retention test above: badge retention must be scoped to
// the corruption sentinel only. A healthy pass (no repos configured, so
// reconciliation trivially succeeds) must still clear stale badges from a
// prior pass, exactly like today's behavior.
func TestCombinedTickClearsPriorBadgesWhenReconcileSucceeds(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeDispatchConfig(t, configPath, `{"dispatch":{"loopEnabled":true,"repos":[]}}`)
	mut := &fakeMutator{}
	store := &memStore{}
	attention := make(chan watch.AttentionUpdate, 2)
	var buf bytes.Buffer
	ctx := context.Background()
	state := watch.DispatchState{DaemonRunning: true}
	windows := []watch.WindowState{
		{WindowName: "1-implement", Status: "failed"},
		{WindowName: "2-implement", Status: "escalated"},
	}
	var headroom map[string]float64

	combinedTick(ctx, configPath, fakeController{}, mut, &buf, store, attention, &state, &windows, &headroom)

	<-attention // start-of-tick
	<-attention // end-of-tick

	if len(windows) != 0 {
		t.Errorf("expected prior badges to be cleared once reconciliation actually completes, got %+v", windows)
	}
}

// TestPassError is the direct precedence table for passError: the
// corruption sentinel must outrank a simultaneous dispatchErr (it is the
// only reason that persists until a human acts, so a same-pass transient
// dispatch error must never mask it), matching today's existing precedence
// for every other combination.
func TestPassError(t *testing.T) {
	sentinelErr := &StateLoadError{Probe: StateProbeDecodeError, Path: "reconcile.json", Err: errors.New("decode failed")}
	pathUnresolvedErr := &StateLoadError{Probe: StateProbePathUnresolved, Err: errors.New("neither XDG_STATE_HOME nor HOME is an absolute path")}
	genericReconcileErr := errors.New("some reconcile failure")
	dispatchErr := errors.New("some dispatch failure")
	unconfiguredErr := fmt.Errorf("dispatch: no target tmux session for o/r: %w", ErrSessionUnconfigured)
	missingErr := fmt.Errorf("dispatch: configured session %q not found in tmux for o/r: %w", "ghost", ErrSessionMissing)
	bothSentinelsErr := errors.Join(ErrSessionUnconfigured, ErrSessionMissing)
	probeFailedErr := fmt.Errorf("dispatch: probing session %q for o/r: %w", "ghost", ErrSessionProbeFailed)

	tests := []struct {
		name         string
		dispatchErr  error
		reconcileErr error
		want         string
	}{
		{name: "sentinel outranks a simultaneous dispatch error", dispatchErr: dispatchErr, reconcileErr: sentinelErr, want: "reconcile_state_unreadable"},
		{name: "dispatch error outranks a generic reconcile error", dispatchErr: dispatchErr, reconcileErr: genericReconcileErr, want: "dispatch_pass_failed"},
		{name: "generic reconcile error alone", dispatchErr: nil, reconcileErr: genericReconcileErr, want: "reconcile_pass_failed"},
		{name: "both nil", dispatchErr: nil, reconcileErr: nil, want: ""},

		// -- #903: an unresolvable default state path is the same hold --
		{name: "path-unresolved state error alone (#903)", dispatchErr: nil, reconcileErr: pathUnresolvedErr, want: "reconcile_state_unreadable"},
		{name: "path-unresolved state error outranks a dispatch error (#903)", dispatchErr: dispatchErr, reconcileErr: pathUnresolvedErr, want: "reconcile_state_unreadable"},

		// -- #927: dispatch_session_unconfigured / dispatch_session_missing --
		{name: "session-unconfigured dispatch error", dispatchErr: unconfiguredErr, reconcileErr: nil, want: "dispatch_session_unconfigured"},
		{name: "session-missing dispatch error", dispatchErr: missingErr, reconcileErr: nil, want: "dispatch_session_missing"},
		{name: "both session sentinels wrapped together prefers unconfigured", dispatchErr: bothSentinelsErr, reconcileErr: nil, want: "dispatch_session_unconfigured"},
		{name: "reconcile_state_unreadable outranks session-unconfigured dispatch error (#883)", dispatchErr: unconfiguredErr, reconcileErr: sentinelErr, want: "reconcile_state_unreadable"},
		{name: "reconcile_state_unreadable outranks session-missing dispatch error (#883)", dispatchErr: missingErr, reconcileErr: sentinelErr, want: "reconcile_state_unreadable"},
		{name: "session-unconfigured outranks a generic reconcile error", dispatchErr: unconfiguredErr, reconcileErr: genericReconcileErr, want: "dispatch_session_unconfigured"},
		{name: "session-missing outranks a generic reconcile error", dispatchErr: missingErr, reconcileErr: genericReconcileErr, want: "dispatch_session_missing"},

		// -- #1464: dispatch_session_probe_failed, ranked after missing --
		{name: "session-probe-failed dispatch error", dispatchErr: probeFailedErr, reconcileErr: nil, want: "dispatch_session_probe_failed"},
		{name: "session-missing outranks session-probe-failed", dispatchErr: errors.Join(probeFailedErr, missingErr), reconcileErr: nil, want: "dispatch_session_missing"},
		{name: "session-probe-failed outranks a generic dispatch error", dispatchErr: errors.Join(dispatchErr, probeFailedErr), reconcileErr: nil, want: "dispatch_session_probe_failed"},
		{name: "reconcile_state_unreadable outranks session-probe-failed", dispatchErr: probeFailedErr, reconcileErr: sentinelErr, want: "reconcile_state_unreadable"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := passError(tt.dispatchErr, tt.reconcileErr)
			if got != tt.want {
				t.Errorf("passError(%v, %v) = %q, want %q", tt.dispatchErr, tt.reconcileErr, got, tt.want)
			}
		})
	}
}

// -- #1710: the stall tracker and its wiring into the combined pass ------------

// The tracker's edge matrix (hold, clear, restart, prune) is unit-tested on
// observe because each case needs a run of passes, and a full fake-gh pass per
// step would add nothing: the wiring test below covers one end-to-end run.

const (
	stallSocket  = "/s/cenci"
	stallSession = "work"
)

func stallConfig(passes int, repos ...string) Config {
	cfg := testConfig()
	cfg.SessionMissingPasses = passes
	for _, repo := range repos {
		cfg.Repos = append(cfg.Repos, RepoConfig{Repo: repo, Session: stallSession})
	}
	return cfg
}

func absentOutcome() sessionOutcome {
	return sessionOutcome{Verdict: SessionAbsent, Session: stallSession, Socket: stallSocket, Recover: "cd /src && cenci up"}
}

func eligibleOutcome() sessionOutcome {
	return sessionOutcome{Verdict: SessionEligible, Session: stallSession, Socket: stallSocket}
}

func probeFailedOutcome() sessionOutcome {
	return sessionOutcome{Verdict: SessionProbeFailed, Session: stallSession, Socket: stallSocket}
}

// passReport is the report of one probed pass: the outcome per repo.
func passReport(outcomes map[string]sessionOutcome) *sessionReport {
	return &sessionReport{Outcomes: outcomes}
}

func stalledRepos(tr *stallTracker) []string {
	var repos []string
	for _, r := range tr.records() {
		repos = append(repos, r.Repo)
	}
	return repos
}

// P1, P2: N consecutive probed absent passes raise one entry, one record and one
// `loop stalled` line; later passes add nothing; the first probed pass that
// finds the session removes the entry and the record, and the count starts over.
func TestStallTracker_RaisesOnceAfterNAbsentPassesAndClearsOnRecovery(t *testing.T) {
	cfg := stallConfig(3, "o/r")
	tr := newStallTracker()
	var log bytes.Buffer
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})

	for pass := 1; pass <= 2; pass++ {
		tr.observe(cfg, absent, &log)
		if len(tr.windows()) != 0 || len(tr.records()) != 0 {
			t.Fatalf("pass %d raised a stall before %d absent passes: %v", pass, cfg.SessionMissingPasses, tr.records())
		}
	}
	tr.observe(cfg, absent, &log)

	wantWindows := []watch.WindowState{{WindowName: "o/r dispatch stalled", Status: "failed"}}
	if got := tr.windows(); !reflect.DeepEqual(got, wantWindows) {
		t.Errorf("windows after pass 3 = %+v, want %+v", got, wantWindows)
	}
	wantRecords := []watch.DispatchStall{{Repo: "o/r", Session: stallSession, Socket: stallSocket, Recover: "cd /src && cenci up"}}
	if got := tr.records(); !reflect.DeepEqual(got, wantRecords) {
		t.Errorf("records after pass 3 = %+v, want %+v", got, wantRecords)
	}
	wantLine := `dispatch: loop stalled for o/r: session "work" missing on /s/cenci; recover: cd /src && cenci up` + "\n"
	if log.String() != wantLine {
		t.Errorf("log = %q, want exactly %q", log.String(), wantLine)
	}

	for range 3 {
		tr.observe(cfg, absent, &log)
	}
	if got := tr.windows(); !reflect.DeepEqual(got, wantWindows) {
		t.Errorf("windows while the condition holds = %+v, want the same single entry", got)
	}
	if n := strings.Count(log.String(), "loop stalled"); n != 1 {
		t.Errorf("`loop stalled` logged %d times while the condition held, want once:\n%s", n, log.String())
	}

	tr.observe(cfg, passReport(map[string]sessionOutcome{"o/r": eligibleOutcome()}), &log)
	if len(tr.windows()) != 0 || len(tr.records()) != 0 {
		t.Errorf("recovery left windows %+v and records %+v, want both gone", tr.windows(), tr.records())
	}

	// The count starts over: two more absent passes are still below N.
	tr.observe(cfg, absent, &log)
	tr.observe(cfg, absent, &log)
	if len(tr.windows()) != 0 {
		t.Errorf("a stall re-raised after only 2 absent passes since recovery: %+v", tr.windows())
	}
	tr.observe(cfg, absent, &log)
	if n := strings.Count(log.String(), "loop stalled"); n != 2 {
		t.Errorf("`loop stalled` logged %d times across stall, recovery and a second stall, want 2", n)
	}
}

// P19, P20: a pass that did not probe the repo (no candidate ticket, no outcome)
// and a probe-failed verdict neither increment nor clear the counter, and
// neither lifts a stall already raised.
func TestStallTracker_UnprobedAndProbeFailedPassesHold(t *testing.T) {
	cfg := stallConfig(3, "o/r")
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	unprobed := passReport(map[string]sessionOutcome{})
	failed := passReport(map[string]sessionOutcome{"o/r": probeFailedOutcome()})
	unconfigured := passReport(map[string]sessionOutcome{"o/r": {Verdict: SessionUnconfigured}})

	for name, hold := range map[string]*sessionReport{"not probed": unprobed, "probe failed": failed, "unconfigured": unconfigured, "no report at all": nil} {
		t.Run(name+" holds the count", func(t *testing.T) {
			tr := newStallTracker()
			tr.observe(cfg, absent, io.Discard)
			tr.observe(cfg, absent, io.Discard)
			tr.observe(cfg, hold, io.Discard)
			if len(tr.windows()) != 0 {
				t.Fatalf("a holding pass counted as absent: stalled with %v", tr.records())
			}
			tr.observe(cfg, absent, io.Discard)
			if !reflect.DeepEqual(stalledRepos(tr), []string{"o/r"}) {
				t.Errorf("stalled = %v, want o/r: the held count of 2 plus one more absent pass is 3", stalledRepos(tr))
			}
		})
		t.Run(name+" keeps a stall", func(t *testing.T) {
			tr := newStallTracker()
			for range 3 {
				tr.observe(cfg, absent, io.Discard)
			}
			tr.observe(cfg, hold, io.Discard)
			if !reflect.DeepEqual(stalledRepos(tr), []string{"o/r"}) || len(tr.windows()) != 1 {
				t.Errorf("a holding pass lifted the stall: records %v, windows %v", tr.records(), tr.windows())
			}
		})
	}
}

// P21: the counter lives in memory, so a fresh tracker (a restarted daemon)
// needs N probed passes again before it raises the entry for a still-missing
// session.
func TestStallTracker_FreshTrackerStartsAtZero(t *testing.T) {
	cfg := stallConfig(2, "o/r")
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	first := newStallTracker()
	first.observe(cfg, absent, io.Discard)
	first.observe(cfg, absent, io.Discard)
	if len(first.windows()) != 1 {
		t.Fatalf("setup: the first tracker did not stall after 2 passes")
	}

	restarted := newStallTracker()
	restarted.observe(cfg, absent, io.Discard)
	if len(restarted.windows()) != 0 {
		t.Fatalf("a restarted tracker stalled after 1 pass: counter did not start at 0")
	}
	restarted.observe(cfg, absent, io.Discard)
	if len(restarted.windows()) != 1 {
		t.Errorf("a restarted tracker did not raise the entry again after N more probed passes")
	}
}

// P23: two repos configured with the same session name each get their own
// entry and record, in config order, and recover independently.
func TestStallTracker_SameSessionNameStallsEachRepoSeparately(t *testing.T) {
	cfg := stallConfig(1, "o/b", "o/a")
	tr := newStallTracker()

	tr.observe(cfg, passReport(map[string]sessionOutcome{"o/a": absentOutcome(), "o/b": absentOutcome()}), io.Discard)

	wantWindows := []watch.WindowState{{WindowName: "o/b dispatch stalled", Status: "failed"}, {WindowName: "o/a dispatch stalled", Status: "failed"}}
	if got := tr.windows(); !reflect.DeepEqual(got, wantWindows) {
		t.Errorf("windows = %+v, want one per repo in config order %+v", got, wantWindows)
	}
	if got := stalledRepos(tr); !reflect.DeepEqual(got, []string{"o/b", "o/a"}) {
		t.Errorf("records = %v, want one per repo in config order", got)
	}

	tr.observe(cfg, passReport(map[string]sessionOutcome{"o/a": eligibleOutcome(), "o/b": absentOutcome()}), io.Discard)
	if got := stalledRepos(tr); !reflect.DeepEqual(got, []string{"o/b"}) {
		t.Errorf("after o/a recovered, records = %v, want only o/b", got)
	}
}

// A repo that leaves the enrolled set, or whose trimmed session or probed socket
// changes, is dropped: its count and its stall go, because they described
// another target.
func TestStallTracker_PrunesUnenrolledAndRetargetedRepos(t *testing.T) {
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	otherSocket := absentOutcome()
	otherSocket.Socket = "/s/other"
	renamed := stallConfig(2, "o/r")
	renamed.Repos[0].Session = "  renamed  "

	tests := []struct {
		name      string
		cfg       Config
		report    *sessionReport
		wantStall bool // stalled after the changing pass (the counter was at N-1 before it)
	}{
		{"unchanged keeps counting", stallConfig(2, "o/r"), absent, true},
		{"unenrolled", stallConfig(2), absent, false},
		{"session renamed", renamed, passReport(map[string]sessionOutcome{"o/r": {Verdict: SessionAbsent, Session: "renamed", Socket: stallSocket, Recover: "x"}}), false},
		{"socket changed", stallConfig(2, "o/r"), passReport(map[string]sessionOutcome{"o/r": otherSocket}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name+" before a count", func(t *testing.T) {
			tr := newStallTracker()
			tr.observe(stallConfig(2, "o/r"), absent, io.Discard)
			tr.observe(tt.cfg, tt.report, io.Discard)
			if got := len(tr.windows()) == 1; got != tt.wantStall {
				t.Errorf("stalled = %v, want %v", got, tt.wantStall)
			}
		})
	}

	t.Run("an unenrolled repo's stall is dropped at once", func(t *testing.T) {
		tr := newStallTracker()
		tr.observe(stallConfig(1, "o/r"), absent, io.Discard)
		tr.observe(stallConfig(1), passReport(nil), io.Discard)
		if len(tr.windows()) != 0 || len(tr.records()) != 0 {
			t.Errorf("an unenrolled repo kept windows %+v and records %+v", tr.windows(), tr.records())
		}
	})
	t.Run("a renamed session drops the stall even on an unprobed pass", func(t *testing.T) {
		tr := newStallTracker()
		tr.observe(stallConfig(1, "o/r"), absent, io.Discard)
		tr.observe(renamed, passReport(nil), io.Discard)
		if len(tr.windows()) != 0 {
			t.Errorf("a stall for the old session name survived the rename: %+v", tr.windows())
		}
	})
}

// A zero or negative threshold (a hand-built Config; LoadConfig rejects it) is
// read as the default, never as "stall on the first pass".
func TestStallTracker_NonPositiveThresholdFallsBackToTheDefault(t *testing.T) {
	cfg := stallConfig(0, "o/r")
	tr := newStallTracker()
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	tr.observe(cfg, absent, io.Discard)
	tr.observe(cfg, absent, io.Discard)
	if len(tr.windows()) != 0 {
		t.Fatalf("stalled after 2 passes with an unset threshold, want the default of 3")
	}
	tr.observe(cfg, absent, io.Discard)
	if len(tr.windows()) != 1 {
		t.Errorf("did not stall after the default 3 passes")
	}
}

// reset (the loop turned off) forgets every count and stall; the slices handed
// out are fresh each call and nil when empty, so a published snapshot never
// aliases the tracker and an empty stall list omits its JSON key.
func TestStallTracker_ResetAndFreshSlices(t *testing.T) {
	cfg := stallConfig(1, "o/r")
	tr := newStallTracker()
	if tr.windows() != nil || tr.records() != nil {
		t.Errorf("an empty tracker returned non-nil slices: %#v %#v", tr.windows(), tr.records())
	}
	tr.observe(cfg, passReport(map[string]sessionOutcome{"o/r": absentOutcome()}), io.Discard)

	published, win := tr.records(), tr.windows()
	if len(published) != 1 || len(win) != 1 {
		t.Fatalf("setup: records %+v and windows %+v, want one of each", published, win)
	}
	published[0].Repo = "mutated"
	if got := tr.records()[0].Repo; got != "o/r" {
		t.Errorf("a published record aliases the tracker: repo became %q", got)
	}
	win[0].Status = "mutated"
	if got := tr.windows()[0].Status; got != "failed" {
		t.Errorf("a published window aliases the tracker: status became %q", got)
	}

	tr.reset()
	if tr.windows() != nil || tr.records() != nil {
		t.Errorf("reset left %+v and %+v", tr.windows(), tr.records())
	}
}

// heldReport is a pass that did not probe o/r because a work hold excludes it.
func heldReport() *sessionReport {
	return &sessionReport{Outcomes: map[string]sessionOutcome{}, Excluded: map[string]string{"o/r": "local mode off"}}
}

// A repo a work hold keeps from launching (its mode turned off, say) is not
// "idle": the pass deliberately excluded it, so its count and its stall go at
// once instead of surviving until a daemon restart. An idle pass (no candidate
// ticket, so no outcome and no exclusion) still holds both.
func TestStallTracker_WorkHeldRepoDropsItsCountAndStall(t *testing.T) {
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	idle := passReport(map[string]sessionOutcome{})

	t.Run("a stalled repo that becomes work-held is cleared and logged once", func(t *testing.T) {
		cfg := stallConfig(2, "o/r")
		tr := newStallTracker()
		var log bytes.Buffer
		tr.observe(cfg, absent, &log)
		tr.observe(cfg, absent, &log)
		if len(tr.windows()) != 1 {
			t.Fatalf("setup: not stalled after 2 absent passes")
		}
		log.Reset()

		tr.observe(cfg, heldReport(), &log)

		if len(tr.windows()) != 0 || len(tr.records()) != 0 {
			t.Errorf("a work-held repo kept windows %+v and records %+v", tr.windows(), tr.records())
		}
		if n := strings.Count(log.String(), "dispatch: loop stall cleared for o/r: "); n != 1 || strings.Count(log.String(), "\n") != 1 {
			t.Errorf("want exactly one `loop stall cleared for o/r` line, got:\n%s", log.String())
		}
		if strings.Contains(log.String(), "loop stalled") {
			t.Errorf("a clear must not read as a raise:\n%s", log.String())
		}
		if !strings.Contains(log.String(), "(local mode off)") {
			t.Errorf("the clear line must carry the hold reason:\n%s", log.String())
		}
		tr.observe(cfg, heldReport(), &log)
		if strings.Count(log.String(), "\n") != 1 {
			t.Errorf("a second held pass logged again:\n%s", log.String())
		}
	})
	t.Run("the count is dropped too", func(t *testing.T) {
		cfg := stallConfig(3, "o/r")
		tr := newStallTracker()
		tr.observe(cfg, absent, io.Discard)
		tr.observe(cfg, absent, io.Discard)
		tr.observe(cfg, heldReport(), io.Discard)
		tr.observe(cfg, absent, io.Discard)
		if len(tr.windows()) != 0 {
			t.Errorf("the count survived the work hold: stalled after 1 absent pass since it")
		}
	})
	t.Run("an idle pass keeps the stall and logs nothing", func(t *testing.T) {
		cfg := stallConfig(1, "o/r")
		tr := newStallTracker()
		tr.observe(cfg, absent, io.Discard)
		var log bytes.Buffer

		tr.observe(cfg, idle, &log)

		if !reflect.DeepEqual(stalledRepos(tr), []string{"o/r"}) || log.Len() != 0 {
			t.Errorf("an idle pass lifted the stall or logged: stalled %v, log %q", stalledRepos(tr), log.String())
		}
	})
	t.Run("a work hold on another repo does not touch this one", func(t *testing.T) {
		cfg := stallConfig(1, "o/r", "o/other")
		tr := newStallTracker()
		tr.observe(cfg, absent, io.Discard)
		tr.observe(cfg, &sessionReport{Excluded: map[string]string{"o/other": "local mode off"}}, io.Discard)
		if !reflect.DeepEqual(stalledRepos(tr), []string{"o/r"}) {
			t.Errorf("stalled = %v, want o/r kept", stalledRepos(tr))
		}
	})
}

// Every clear of a stall that had been raised logs one line (a raise is logged,
// so a silent clear left the operator guessing), `loop recovered` when the
// session is found again and `loop stall cleared` for the rest. A repo that had
// not reached the stalled state never logs. Neither line reads `loop stalled`,
// which P2 counts.
func TestStallTracker_LogsOneLineWhenAStalledRepoClears(t *testing.T) {
	absent := passReport(map[string]sessionOutcome{"o/r": absentOutcome()})
	renamed := stallConfig(1, "o/r")
	renamed.Repos[0].Session = "renamed"
	otherSocket := absentOutcome()
	otherSocket.Socket = "/s/other"

	tests := []struct {
		name   string
		cfg    Config
		report *sessionReport
		want   string // the single expected log line, without the newline
	}{
		{"session found", stallConfig(1, "o/r"), passReport(map[string]sessionOutcome{"o/r": eligibleOutcome()}),
			`dispatch: loop recovered for o/r: session "work" found on /s/cenci`},
		{"unenrolled", stallConfig(1), passReport(nil), "dispatch: loop stall cleared for o/r: "},
		{"session renamed", renamed, passReport(nil), "dispatch: loop stall cleared for o/r: "},
		{"socket changed", stallConfig(1, "o/r"), passReport(map[string]sessionOutcome{"o/r": otherSocket}), "dispatch: loop stall cleared for o/r: "},
		{"work hold", stallConfig(1, "o/r"), heldReport(), "dispatch: loop stall cleared for o/r: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newStallTracker()
			tr.observe(stallConfig(1, "o/r"), absent, io.Discard)
			var log bytes.Buffer

			tr.observe(tt.cfg, tt.report, &log)

			lines := strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n")
			if tt.name == "socket changed" {
				// The retargeted repo restarts at one absent pass and, at N=1, stalls again:
				// the clear line comes first, then the raise.
				lines = lines[:1]
			}
			if len(lines) != 1 || !strings.HasPrefix(lines[0], tt.want) || (strings.HasSuffix(tt.want, ": ") && len(lines[0]) == len(tt.want)) {
				t.Errorf("log = %q, want one line starting %q (with a reason after it for a clear)", log.String(), tt.want)
			}
			if strings.Contains(lines[0], "loop stalled") {
				t.Errorf("a clear line contains `loop stalled`: %q", lines[0])
			}
		})
	}

	t.Run("a repo that never stalled logs nothing when it clears", func(t *testing.T) {
		cfg := stallConfig(3, "o/r")
		tr := newStallTracker()
		tr.observe(cfg, absent, io.Discard)
		var log bytes.Buffer
		tr.observe(cfg, passReport(map[string]sessionOutcome{"o/r": eligibleOutcome()}), &log)
		tr.observe(stallConfig(3), passReport(nil), &log)
		tr.observe(cfg, heldReport(), &log)
		if log.Len() != 0 {
			t.Errorf("a count that never reached the stall logged:\n%s", log.String())
		}

		// The session-changed and socket-changed clears of a count below N.
		retargeted := stallConfig(3, "o/r")
		retargeted.Repos[0].Session = "renamed"
		otherSocket := absentOutcome()
		otherSocket.Socket = "/s/other"
		for name, step := range map[string]func(*stallTracker){
			"session changed": func(tr *stallTracker) { tr.observe(retargeted, passReport(nil), &log) },
			"socket changed":  func(tr *stallTracker) { tr.observe(cfg, passReport(map[string]sessionOutcome{"o/r": otherSocket}), &log) },
		} {
			tr := newStallTracker()
			tr.observe(cfg, absent, io.Discard)
			step(tr)
			if log.Len() != 0 {
				t.Errorf("%s: a count that never reached the stall logged:\n%s", name, log.String())
			}
		}
	})
}

// Turning the loop off resets the tracker without a log line: the reset is a
// documented silent clear, and the published stall goes with the state.
func TestStallTracker_ResetIsSilent(t *testing.T) {
	cfg := stallConfig(1, "o/r")
	tr := newStallTracker()
	var log bytes.Buffer
	tr.observe(cfg, passReport(map[string]sessionOutcome{"o/r": absentOutcome()}), &log)
	if len(tr.windows()) != 1 {
		t.Fatalf("setup: not stalled")
	}
	before := log.String()

	tr.reset()

	if log.String() != before {
		t.Errorf("reset logged: %q", strings.TrimPrefix(log.String(), before))
	}
	if len(tr.windows()) != 0 || len(tr.records()) != 0 {
		t.Errorf("reset left windows %+v and records %+v", tr.windows(), tr.records())
	}
}

// Several repos unenrolled on one pass log their clear lines in sorted order, not
// map-iteration order.
func TestStallTracker_UnenrolledClearsAreLoggedInSortedOrder(t *testing.T) {
	repos := []string{"o/d", "o/b", "o/e", "o/a", "o/c"}
	cfg := stallConfig(1, repos...)
	outcomes := map[string]sessionOutcome{}
	for _, r := range repos {
		outcomes[r] = absentOutcome()
	}
	tr := newStallTracker()
	tr.observe(cfg, passReport(outcomes), io.Discard)
	var log bytes.Buffer

	tr.observe(stallConfig(1), passReport(nil), &log)

	var got []string
	for _, line := range strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n") {
		got = append(got, strings.Fields(line)[5])
	}
	if want := []string{"o/a:", "o/b:", "o/c:", "o/d:", "o/e:"}; !reflect.DeepEqual(got, want) {
		t.Errorf("clear order = %v, want %v\n%s", got, want, log.String())
	}
}

// stallLoop is the wiring fixture: a real-git, fake-gh pass for o/r whose
// configured session test-session the controller reports absent until the test
// flips it live, driven through runCombinedPass with one tracker like the
// daemon's RunCombinedLoop.
type stallLoop struct {
	t         *testing.T
	cfg       Config
	ctrl      *sessionProbeController
	tracker   *stallTracker
	attention chan watch.AttentionUpdate
	state     watch.DispatchState
	windows   []watch.WindowState
	headroom  map[string]float64
	log       bytes.Buffer
}

func newStallLoop(t *testing.T, passes int) *stallLoop {
	t.Helper()
	loop := newFilterLoop(t, watch.StateSnapshot{}, filterPassIssue{number: 42, milestone: 3})
	loop.write(t, "")
	cfg, err := LoadConfig(loop.path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg.SessionMissingPasses = passes
	recordSpawns(t)
	return &stallLoop{
		t: t, cfg: cfg,
		ctrl:      &sessionProbeController{t: t, live: map[string]bool{}},
		tracker:   newStallTracker(),
		attention: make(chan watch.AttentionUpdate, 2),
		state:     watch.DispatchState{DaemonRunning: true},
	}
}

// pass runs one combined pass and returns the start-of-pass and end-of-pass
// updates it published.
func (l *stallLoop) pass(store ReconcileStore) (start, end watch.AttentionUpdate) {
	l.t.Helper()
	runCombinedPass(context.Background(), l.cfg, l.ctrl, &fakeMutator{}, &l.log, store, l.attention, &l.state, &l.windows, &l.headroom, l.tracker)
	return <-l.attention, <-l.attention
}

func stallEntries(u watch.AttentionUpdate) []watch.WindowState {
	var out []watch.WindowState
	for _, w := range u.Windows {
		if strings.HasSuffix(w.WindowName, " dispatch stalled") {
			out = append(out, w)
		}
	}
	return out
}

func stalledOf(u watch.AttentionUpdate) []watch.DispatchStall {
	if u.Dispatch == nil {
		return nil
	}
	return u.Dispatch.Stalled
}

// P1, P2, P3, P9 end to end through the real collect -> decide -> dispatch path:
// N absent passes publish one `o/r dispatch stalled`/`failed` entry and one
// stalled record and log one `loop stalled` line; the pass after keeps them in
// both of its publishes without a second line; a recovered session clears both.
func TestRunCombinedPass_PublishesOneStallAfterNAbsentPassesAndClearsOnRecovery(t *testing.T) {
	l := newStallLoop(t, 2)

	_, end := l.pass(&memStore{})
	if len(stallEntries(end)) != 0 || len(stalledOf(end)) != 0 {
		t.Fatalf("pass 1 published a stall: %+v %+v", end.Windows, stalledOf(end))
	}

	_, end = l.pass(&memStore{})
	wantEntry := []watch.WindowState{{WindowName: "o/r dispatch stalled", Status: "failed"}}
	if got := stallEntries(end); !reflect.DeepEqual(got, wantEntry) {
		t.Fatalf("pass 2 stall windows = %+v, want %+v", got, wantEntry)
	}
	stalled := stalledOf(end)
	if len(stalled) != 1 || stalled[0].Repo != "o/r" || stalled[0].Session != "test-session" || stalled[0].Socket == "" || stalled[0].Recover == "" {
		t.Fatalf("pass 2 stalled records = %+v, want one complete record for o/r", stalled)
	}
	if n := strings.Count(l.log.String(), "dispatch: loop stalled for o/r: session \"test-session\" missing on "); n != 1 {
		t.Fatalf("`loop stalled` logged %d times on the raising pass, want once:\n%s", n, l.log.String())
	}

	start, end := l.pass(&memStore{})
	for name, u := range map[string]watch.AttentionUpdate{"start of pass": start, "end of pass": end} {
		if got := stallEntries(u); !reflect.DeepEqual(got, wantEntry) || len(stalledOf(u)) != 1 {
			t.Errorf("pass 3 %s published stall windows %+v / records %+v, want the one entry without flicker", name, got, stalledOf(u))
		}
	}
	if n := strings.Count(l.log.String(), "loop stalled"); n != 1 {
		t.Errorf("`loop stalled` logged %d times by pass 3, want still once", n)
	}

	l.ctrl.live["test-session"] = true
	_, end = l.pass(&memStore{})
	if len(stallEntries(end)) != 0 || len(stalledOf(end)) != 0 || l.state.Stalled != nil {
		t.Errorf("a recovered session left windows %+v and records %+v", stallEntries(end), stalledOf(end))
	}
}

// Turning a stalled repo's mode off is a work hold: passSessions leaves the repo
// out of the probe on purpose, and the stall entry and record go with it on that
// very pass (and log the clear), instead of lingering until a daemon restart.
func TestRunCombinedPass_WorkHoldClearsAPublishedStall(t *testing.T) {
	l := newStallLoop(t, 1)
	if _, end := l.pass(&memStore{}); len(stallEntries(end)) != 1 {
		t.Fatalf("setup: pass 1 did not stall: %+v", end.Windows)
	}

	l.cfg.Repos[0].Mode = json.RawMessage(`"off"`)
	start, end := l.pass(&memStore{})

	if len(stallEntries(start)) != 1 {
		t.Errorf("the start-of-pass publish should still carry the previous stall, got %+v", start.Windows)
	}
	if len(stallEntries(end)) != 0 || len(stalledOf(end)) != 0 || l.state.Stalled != nil {
		t.Errorf("a work-held repo kept windows %+v and records %+v", stallEntries(end), stalledOf(end))
	}
	if n := strings.Count(l.log.String(), "dispatch: loop stall cleared for o/r: the repo is on a work hold (local mode off)"); n != 1 {
		t.Errorf("`loop stall cleared ... (local mode off)` logged %d times, want once:\n%s", n, l.log.String())
	}
}

// A hold that comes from a configuration problem, not a decision, is transient:
// the repo's mode cannot be known while the machine profile is unreadable or a
// value is mistyped. Such a pass holds the stall like an unprobed one, instead of
// clearing it and re-raising a fresh `loop stalled` line once the config is back.
func TestRunCombinedPass_ConfigProblemHoldKeepsAPublishedStall(t *testing.T) {
	unreadableProfile := func(t *testing.T, _ *stallLoop) {
		bad := filepath.Join(t.TempDir(), "config.json")
		writeDispatchConfig(t, bad, "{not json")
		prev := defaultFleetConfigPathFn
		t.Cleanup(func() { defaultFleetConfigPathFn = prev })
		defaultFleetConfigPathFn = func() string { return bad }
	}
	invalidMode := func(_ *testing.T, l *stallLoop) { l.cfg.Repos[0].Mode = json.RawMessage(`"auto"`) }

	for name, introduce := range map[string]func(*testing.T, *stallLoop){"unreadable machine profile": unreadableProfile, "invalid mode value": invalidMode} {
		t.Run(name, func(t *testing.T) {
			l := newStallLoop(t, 1)
			if _, end := l.pass(&memStore{}); len(stallEntries(end)) != 1 {
				t.Fatalf("setup: pass 1 did not stall: %+v", end.Windows)
			}
			raised := l.log.Len()

			introduce(t, l)
			start, end := l.pass(&memStore{})

			for label, u := range map[string]watch.AttentionUpdate{"start of pass": start, "end of pass": end} {
				if len(stallEntries(u)) != 1 || len(stalledOf(u)) != 1 {
					t.Errorf("%s dropped the stall during a config-problem hold: windows %+v, records %+v", label, stallEntries(u), stalledOf(u))
				}
			}
			if added := l.log.String()[raised:]; strings.Contains(added, "loop stall cleared") || strings.Contains(added, "loop stalled") {
				t.Errorf("a config-problem hold logged a stall line:\n%s", added)
			}
		})
	}
}

// The stall entries and the reconcile badges are separate lists merged only at
// publish: a corruption-held reconcile pass retains the badges verbatim and
// must not retain, duplicate or drop the stall entry.
func TestRunCombinedPass_StallEntryIsNotPartOfTheRetainedBadges(t *testing.T) {
	l := newStallLoop(t, 1)
	l.windows = []watch.WindowState{{WindowName: "7-implement", Status: "failed"}}

	_, end := l.pass(&sentinelLoadFailingStore{})

	if want := []watch.WindowState{{WindowName: "7-implement", Status: "failed"}, {WindowName: "o/r dispatch stalled", Status: "failed"}}; !reflect.DeepEqual(end.Windows, want) {
		t.Errorf("published windows = %+v, want the retained badge plus exactly one stall entry %+v", end.Windows, want)
	}
	if !reflect.DeepEqual(l.windows, []watch.WindowState{{WindowName: "7-implement", Status: "failed"}}) {
		t.Errorf("the retained badge list = %+v, want it untouched by the stall entry", l.windows)
	}
}

// P22: a one-shot pass (RunOnce, real or dry-run) and the test-only single-pass
// helper never track absence, so none raises a stall however many times it runs.
func TestStallIsNeverRaisedByOneShotPasses(t *testing.T) {
	l := newStallLoop(t, 1)

	for range 3 {
		if _, err := RunOnce(l.cfg, l.ctrl, &fakeMutator{}, false, &l.log); !errors.Is(err, ErrSessionMissing) {
			t.Fatalf("RunOnce err = %v, want ErrSessionMissing", err)
		}
		if _, err := RunOnce(l.cfg, l.ctrl, &fakeMutator{}, true, &l.log); err != nil {
			t.Fatalf("dry-run RunOnce: %v", err)
		}
		combinedTick(context.Background(), l.writeConfig(), l.ctrl, &fakeMutator{}, &l.log, &memStore{}, l.attention, &l.state, &l.windows, &l.headroom)
		drainAttention(l.attention)
	}

	if strings.Contains(l.log.String(), "loop stalled") {
		t.Errorf("a one-shot pass logged `loop stalled`:\n%s", l.log.String())
	}
	if l.state.Stalled != nil || len(stallEntries(watch.AttentionUpdate{Windows: l.windows})) != 0 {
		t.Errorf("a one-shot pass raised a stall: %+v %+v", l.state.Stalled, l.windows)
	}
}

// writeConfig writes the loop's config with the threshold at 1, the strictest
// case for "never stalls", and returns its path.
func (l *stallLoop) writeConfig() string {
	l.t.Helper()
	path := filepath.Join(l.t.TempDir(), "config.json")
	body := fmt.Sprintf(`{"dispatch":{"loopEnabled":true,"sessionMissingPasses":1,"repos":[{"repo":"o/r","dir":%q,"session":"test-session"}]}}`, l.cfg.Repos[0].Dir)
	writeDispatchConfig(l.t, path, body)
	return path
}

// Q8: turning the loop off resets the tracker, so a loop turned off and back on
// counts absent passes from 0 again and publishes no stall while it is off.
// This drives the real RunCombinedLoop (its loop-off branch is not reachable any
// other way) with the 60s check interval shortened, rewriting the config between
// phases. The attention channel is unbuffered, so every publish rendezvouses with
// this test: the loop cannot reload the config until the update it is blocked
// publishing is received, which makes the turn-off below land before the reload
// that follows the pass in flight. The turn-back-on after the disabled publish
// races the loop's next 20ms check, and the phase-3 loop tolerates losing it (a
// further disabled update is skipped). It is not parallel: it writes the package
// var loopCheckInterval.
func TestRunCombinedLoop_TurningTheLoopOffDiscardsTheAbsenceCount(t *testing.T) {
	const passes = 3
	l := newStallLoop(t, passes)
	l.attention = make(chan watch.AttentionUpdate)

	original := loopCheckInterval
	loopCheckInterval = 20 * time.Millisecond
	t.Cleanup(func() { loopCheckInterval = original })

	configPath := filepath.Join(t.TempDir(), "config.json")
	setLoop := func(enabled bool) {
		t.Helper()
		body := fmt.Sprintf(`{"dispatch":{"loopEnabled":%t,"sessionMissingPasses":%d,"repos":[{"repo":"o/r","dir":%q,"session":"test-session"}]}}`, enabled, passes, l.cfg.Repos[0].Dir)
		tmp := configPath + ".tmp"
		if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
			t.Fatalf("writing the config: %v", err)
		}
		if err := os.Rename(tmp, configPath); err != nil {
			t.Fatalf("replacing the config: %v", err)
		}
	}
	setLoop(true)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunCombinedLoop(ctx, configPath, l.ctrl, &fakeMutator{}, &l.log, l.attention)
	}()
	stop := func() {
		t.Helper()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("RunCombinedLoop did not exit after its context was cancelled")
		}
	}
	t.Cleanup(stop)

	next := func() watch.AttentionUpdate {
		t.Helper()
		select {
		case u := <-l.attention:
			if u.Dispatch == nil {
				t.Fatalf("an update without a dispatch state: %+v", u)
			}
			return u
		case <-time.After(5 * time.Second):
			t.Fatal("the loop published no update within 5s")
		}
		return watch.AttentionUpdate{}
	}
	assertNoStall := func(phase string, u watch.AttentionUpdate) {
		t.Helper()
		if got := stalledOf(u); len(got) != 0 {
			t.Fatalf("%s: published stalled records %+v, want none", phase, got)
		}
		if got := stallEntries(u); len(got) != 0 {
			t.Fatalf("%s: published stall windows %+v, want none", phase, got)
		}
	}

	// Phase 1: passes-1 probed absent passes, none of which may stall. The loop is
	// blocked inside the last of them when the config is turned off, and reloads it
	// only after that pass's end-of-pass update is received.
	for started, ended := 0, 0; ended < passes-1; {
		u := next()
		if !u.Dispatch.Enabled {
			t.Fatalf("the loop published a disabled state before it was turned off: %+v", u.Dispatch)
		}
		assertNoStall("before turning the loop off", u)
		if u.Dispatch.PassRunning {
			if started++; started == passes-1 {
				setLoop(false)
			}
			continue
		}
		ended++
	}

	// Phase 2: the first publish of the disabled loop carries no stalled record
	// and no stall window. Turn the loop back on right after it.
	off := next()
	if off.Dispatch.Enabled || off.Dispatch.PassRunning {
		t.Fatalf("the update after turning the loop off = %+v, want a disabled, idle state", off.Dispatch)
	}
	assertNoStall("while the loop is off", off)
	setLoop(true)

	// Phase 3: the count restarted at 0, so it takes the full passes absent passes
	// to raise the stall, and not one pass earlier. Disabled updates the loop
	// published before it noticed the config are skipped.
	for ended := 0; ended < passes; {
		u := next()
		if !u.Dispatch.Enabled {
			assertNoStall("while the loop is off", u)
			continue
		}
		if u.Dispatch.PassRunning {
			assertNoStall(fmt.Sprintf("start of absent pass %d after turning the loop back on", ended+1), u)
			continue
		}
		if ended++; ended < passes {
			assertNoStall(fmt.Sprintf("end of absent pass %d after turning the loop back on", ended), u)
			continue
		}
		wantEntry := []watch.WindowState{{WindowName: "o/r dispatch stalled", Status: "failed"}}
		if got := stallEntries(u); !reflect.DeepEqual(got, wantEntry) {
			t.Errorf("end of absent pass %d: stall windows = %+v, want %+v", ended, got, wantEntry)
		}
		if got := stalledOf(u); len(got) != 1 || got[0].Repo != "o/r" || got[0].Session != "test-session" {
			t.Errorf("end of absent pass %d: stalled records = %+v, want one for o/r", ended, got)
		}
	}

	stop()
	if n := strings.Count(l.log.String(), "loop stalled"); n != 1 {
		t.Errorf("`loop stalled` logged %d times across the whole run, want once:\n%s", n, l.log.String())
	}
}
