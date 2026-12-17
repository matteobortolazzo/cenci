package daemon

// The babysit recovery scan's daemon caller (#1850, part of #1740). The scheduling
// tests drive the real loop over a fake scan seam; every other test drives the real
// babysit.Recovery.Scan and the real armReservations.admit over an isolated
// XDG_STATE_HOME, with only the host effects (gh, tmux, the supervisor start and its
// confirmation) replaced through babysit.SetRecoveryHostForTest
// (watch/docs/test-isolation.md).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	tmuxfe "github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const (
	recoveryRefusedClass = "supervisor arm refused" // the one fixed text a refused record reports
	recoveryCapReason    = "supervisor cap reached"
	recoveryLogMarker    = "babysit-recovery:"
	recoverySecretPath   = "/home/dev/secret/state"
)

// hostEnvClear points the config at an empty directory and clears the two variables
// the recovery start refuses under (and a developer's session may have set).
func hostEnvClear(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
}

// isolateRecoveryEnv is a fresh XDG_STATE_HOME (isolateArmEnv) on top of hostEnvClear;
// it returns the state home.
func isolateRecoveryEnv(t *testing.T) string {
	t.Helper()
	isolateArmEnv(t)
	hostEnvClear(t)
	return os.Getenv("XDG_STATE_HOME")
}

// recoveryHost counts the host effects of the real scan: gh calls and supervisor
// starts. onGh and onStart run inside the scan, before it goes on, so a test can make
// a forwarded arm land at exactly that moment.
type recoveryHost struct {
	ghCalls, starts atomic.Int32
	onGh, onStart   func()
}

// installRecoveryHost answers `gh pr view` with an open PR, reports every launch
// target live, never starts a process and confirms a claim as this (live) process.
func installRecoveryHost(t *testing.T) *recoveryHost {
	t.Helper()
	h := &recoveryHost{}
	t.Cleanup(babysit.SetRecoveryHostForTest(babysit.RecoveryHost{
		Gh: func(args ...string) (string, string, error) {
			h.ghCalls.Add(1)
			if h.onGh != nil {
				h.onGh()
			}
			if len(args) < 3 || args[0] != "pr" || args[1] != "view" {
				return "", "", fmt.Errorf("unexpected gh call: %v", args)
			}
			return fmt.Sprintf(`{"number":%s,"state":"OPEN","headRefName":"feature","headRefOid":"sha-1","closingIssuesReferences":[]}`, args[2]), "", nil
		},
		HasSession: func(string, string) (bool, error) { return true, nil },
		Start: func(*exec.Cmd) error {
			h.starts.Add(1)
			if h.onStart != nil {
				h.onStart()
			}
			return nil
		},
		Await: func(repo, pr string, gen int64) bool { return babysit.ConfirmSupervisionForTest(repo, pr, gen) == nil },
	}))
	return h
}

// seedLost is a supervisor that died: a confirmed record whose owner is gone, and the
// readable state file it left (claude, a live session to restart into).
func seedLost(t *testing.T, home, repo string, pr int) {
	t.Helper()
	n := strconv.Itoa(pr)
	if err := babysit.SeedLostSupervisionForTest(repo, n); err != nil {
		t.Fatalf("seed the lost supervisor: %v", err)
	}
	body, err := json.Marshal(babysit.State{PR: n, Repo: repo, Agent: "claude", Status: "running", IntervalSeconds: 300,
		LaunchSession: "work", LaunchSocket: "/sock/a", LaunchDir: "/work/" + strings.ReplaceAll(repo, "/", "-")})
	if err != nil {
		t.Fatal(err)
	}
	writeBabysitState(t, home, repo, n, string(body))
}

// seedRefused is a record the arm refused, with a stored reason that carries a path.
func seedRefused(t *testing.T, repo string, pr int) {
	t.Helper()
	arm, err := babysit.RequestForwarded(repo, strconv.Itoa(pr), armTestLaunchID)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if err := babysit.RefuseForwarded(arm, "no slot left in "+recoverySecretPath); err != nil {
		t.Fatalf("refuse: %v", err)
	}
}

// newRecoveryDaemon is a test daemon (synchronous off-loop runner) whose recovery scan is seam.
func newRecoveryDaemon(t *testing.T, seam func(context.Context) (babysit.RecoveryReport, error)) (*Daemon, *syncOffLoop) {
	t.Helper()
	hostEnvClear(t)
	d, runner := newTestDaemonWithRunner(&tmuxtest.MockClient{})
	d.babysitRecover = seam
	return d, runner
}

// realRecoveryDaemon scans for real, admitting through its own armReservations.
func realRecoveryDaemon(t *testing.T) *Daemon {
	t.Helper()
	d, _ := newRecoveryDaemon(t, nil)
	d.babysitRecover = babysit.NewRecovery(d.armReservations.admit).Scan
	return d
}

// scanOnce runs one scan to completion (the runner is synchronous) and reports whether
// one ran at all.
func scanOnce(d *Daemon) bool {
	d.startBabysitRecovery()
	select {
	case res := <-d.babysitRecoverResults:
		d.applyBabysitRecovery(res)
		return true
	default:
		return false
	}
}

func mustScan(t *testing.T, d *Daemon) {
	t.Helper()
	if !scanOnce(d) {
		t.Fatal("no scan ran: the recovery seam is not wired, or a scan is in flight")
	}
}

type wantEntry struct{ repo, pr, outcome, reason string }

// requireSummary checks the snapshot's babysitRecovery object: the counts, the stale
// marker, a non-nil entries array in order, and a next action on every entry.
func requireSummary(t *testing.T, d *Daemon, pending, recovered, blocked int, stale bool, entries ...wantEntry) {
	t.Helper()
	got := d.buildSnapshot().BabysitRecovery
	if got == nil {
		t.Fatalf("the snapshot has no babysitRecovery object, want %d pending, %d recovered, %d blocked (stale %v)", pending, recovered, blocked, stale)
	}
	if got.Pending != pending || got.Recovered != recovered || got.Blocked != blocked || got.Stale != stale ||
		got.Entries == nil || len(got.Entries) != len(entries) {
		t.Fatalf("babysitRecovery = %+v, want %d pending, %d recovered, %d blocked, stale %v and %d entries", got, pending, recovered, blocked, stale, len(entries))
	}
	for i, w := range entries {
		if g := got.Entries[i]; g.Repo != w.repo || g.PR != w.pr || g.Outcome != w.outcome || g.Reason != w.reason || g.NextAction == "" {
			t.Errorf("entry %d = %+v, want %+v and a next action", i, g, w)
		}
	}
}

func recoveryLogLines(buf *bytes.Buffer) int {
	n := 0
	for _, line := range logLines(buf) {
		if strings.Contains(line, recoveryLogMarker) {
			n++
		}
	}
	return n
}

// recordBytes is the supervision record file of (repo, pr).
func recordBytes(t *testing.T, repo, pr string) []byte {
	t.Helper()
	raw, err := os.ReadFile(babysit.SupervisionRecordPathForTest(repo, pr))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// requireNoClaimNoAttempt is the "before any claim or attempt" contract: the record is
// byte-identical and no attempt store exists.
func requireNoClaimNoAttempt(t *testing.T, home string, recordBefore []byte) {
	t.Helper()
	if after := recordBytes(t, "o/r", "42"); !bytes.Equal(after, recordBefore) {
		t.Errorf("the record changed: a claim was written\nbefore: %s\nafter:  %s", recordBefore, after)
	}
	if _, err := os.Lstat(filepath.Join(home, "cenci", "babysit", "supervision-recovery")); err == nil {
		t.Error("an attempt store exists: an attempt was recorded")
	}
}

// -- P15: the report becomes the snapshot's summary --------------------------

func TestBabysitRecovery_ReportBecomesTheSnapshotSummary(t *testing.T) {
	entry := func(pr string, outcome babysit.RecoveryOutcome, reason, next string) babysit.RecoveryEntry {
		return babysit.RecoveryEntry{Repo: "o/r", PR: pr, Outcome: outcome, Reason: reason, NextAction: next}
	}
	pending := entry("41", babysit.RecoveryPending, "arm in progress", "wait")
	recovered := entry("42", babysit.RecoveryRecovered, "supervisor restarted", "none")
	blocked := entry("43", babysit.RecoveryBlocked, "launch target missing", "cenci babysit reset 43")
	const empty = `{"pending":0,"recovered":0,"blocked":0,"entries":[]}`
	cases := []struct {
		name    string
		reports []babysit.RecoveryReport
		want    string
	}{
		{"no supervisors is an empty array", []babysit.RecoveryReport{{Entries: []babysit.RecoveryEntry{}}}, empty},
		{"a report with nil entries is still an empty array", []babysit.RecoveryReport{{}}, empty},
		{"recovered entries are counted but not listed", []babysit.RecoveryReport{{Pending: 1, Recovered: 1, Blocked: 1,
			Entries: []babysit.RecoveryEntry{pending, recovered, blocked}}},
			`{"pending":1,"recovered":1,"blocked":1,"entries":[` +
				`{"repo":"o/r","pr":"41","outcome":"pending","reason":"arm in progress","nextAction":"wait"},` +
				`{"repo":"o/r","pr":"43","outcome":"blocked","reason":"launch target missing","nextAction":"cenci babysit reset 43"}]}`},
		{"the latest scan replaces the one before", []babysit.RecoveryReport{
			{Recovered: 1, Entries: []babysit.RecoveryEntry{recovered}}, {Entries: []babysit.RecoveryEntry{}}}, empty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next := 0
			d, _ := newRecoveryDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
				next++
				return tc.reports[next-1], nil
			})
			if d.buildSnapshot().BabysitRecovery != nil {
				t.Fatal("the snapshot carries a summary before the first scan completed")
			}
			for range tc.reports {
				mustScan(t, d)
			}
			got, err := json.Marshal(d.buildSnapshot().BabysitRecovery)
			if err != nil {
				t.Fatal(err)
			}
			var gotV, wantV any
			if err := json.Unmarshal(got, &gotV); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wantV); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotV, wantV) {
				t.Errorf("babysitRecovery = %s, want %s", got, tc.want)
			}
		})
	}
}

// -- P13: when the scan runs -------------------------------------------------

// setRecoverTimings shortens the cadence and the bound for one test.
func setRecoverTimings(t *testing.T, interval, timeout time.Duration) {
	t.Helper()
	oi, ot := babysitRecoverInterval, babysitRecoverTimeout
	babysitRecoverInterval, babysitRecoverTimeout = interval, timeout
	t.Cleanup(func() { babysitRecoverInterval, babysitRecoverTimeout = oi, ot })
}

// The production cadence is one scan every 60 seconds (P13). Every cadence test
// overrides the variable through setRecoverTimings, which restores it on cleanup, so
// this reads the real default.
func TestBabysitRecovery_DefaultIntervalIsSixtySeconds(t *testing.T) {
	if babysitRecoverInterval != 60*time.Second {
		t.Errorf("babysitRecoverInterval = %v, want 60 seconds", babysitRecoverInterval)
	}
}

// newLoopDaemon is a newDaemon-built daemon, as Run builds it: the production
// off-loop runner and no seam installed.
func newLoopDaemon(t *testing.T) *Daemon {
	t.Helper()
	hostEnvClear(t)
	cfg := testConfig()
	return newDaemon(cfg, tmuxfe.New(cfg, &tmuxtest.MockClient{}), make(chan ipc.HookEvent, 1), &mockReaper{})
}

// A daemon built by newDaemon alone never scans, even over a lost supervisor. The
// control runs the same loop with the real scan wired and sees the supervisor started,
// so the silence is the seam's doing and not a fixture that cannot produce a start.
func TestBabysitRecovery_NewDaemonNeverScans(t *testing.T) {
	home := isolateRecoveryEnv(t)
	host := installRecoveryHost(t)
	seedLost(t, home, "o/r", 42)
	setRecoverTimings(t, 10*time.Millisecond, time.Minute)

	inert := newLoopDaemon(t)
	runLoop(t, inert, nil, 200*time.Millisecond)
	if host.ghCalls.Load() != 0 || host.starts.Load() != 0 || inert.buildSnapshot().BabysitRecovery != nil {
		t.Fatalf("gh calls = %d, starts = %d, summary = %+v, want an inert daemon", host.ghCalls.Load(), host.starts.Load(), inert.buildSnapshot().BabysitRecovery)
	}

	// Only the startup scan, so nothing is still running when the host seams are restored.
	babysitRecoverInterval = time.Hour
	wired := newLoopDaemon(t)
	realScan := babysit.NewRecovery(wired.armReservations.admit).Scan
	var finished atomic.Int32
	wired.babysitRecover = func(ctx context.Context) (babysit.RecoveryReport, error) {
		defer finished.Add(1)
		return realScan(ctx)
	}
	runLoop(t, wired, func() bool { return finished.Load() >= 1 }, 5*time.Second)
	if host.starts.Load() != 1 {
		t.Fatalf("starts = %d with the scan wired, want the lost supervisor restarted once", host.starts.Load())
	}
}

// One scan at loop start, before any tick, and then one per interval.
func TestBabysitRecovery_ScansAtLoopStartThenEveryInterval(t *testing.T) {
	counting := func(scans *atomic.Int32) func(context.Context) (babysit.RecoveryReport, error) {
		return func(context.Context) (babysit.RecoveryReport, error) {
			scans.Add(1)
			return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
		}
	}
	t.Run("the startup scan comes before the first tick", func(t *testing.T) {
		setRecoverTimings(t, time.Hour, time.Minute)
		var scans atomic.Int32
		d := newLoopDaemon(t)
		d.babysitRecover = counting(&scans)
		runLoop(t, d, func() bool { return scans.Load() >= 1 }, 3*time.Second)
		if scans.Load() != 1 {
			t.Fatalf("scans = %d, want exactly the startup scan", scans.Load())
		}
	})
	t.Run("then one per interval", func(t *testing.T) {
		setRecoverTimings(t, 10*time.Millisecond, time.Minute)
		var scans atomic.Int32
		d := newLoopDaemon(t)
		d.babysitRecover = counting(&scans)
		runLoop(t, d, func() bool { return scans.Load() >= 3 }, 5*time.Second)
		if scans.Load() < 3 {
			t.Fatalf("scans = %d, want the startup scan and at least two interval ticks", scans.Load())
		}
	})
}

// blockingScan is a scan seam whose first call waits for the gate and ignores its
// context, as a hung gh call does; every later call returns at once.
type blockingScan struct {
	calls atomic.Int32
	gate  chan struct{}
	once  sync.Once
}

func newBlockingScan(t *testing.T) *blockingScan {
	b := &blockingScan{gate: make(chan struct{})}
	t.Cleanup(b.open)
	return b
}

func (b *blockingScan) open() { b.once.Do(func() { close(b.gate) }) }

func (b *blockingScan) scan(context.Context) (babysit.RecoveryReport, error) {
	if b.calls.Add(1) == 1 {
		<-b.gate
	}
	return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
}

// At most one scan is in flight: ticks that arrive while one runs start nothing.
func TestBabysitRecovery_TicksNeverDoubleAScanInFlight(t *testing.T) {
	setRecoverTimings(t, 10*time.Millisecond, time.Minute)
	b := newBlockingScan(t)
	d := newLoopDaemon(t)
	d.babysitRecover = b.scan

	runLoop(t, d, nil, 250*time.Millisecond)

	if b.calls.Load() != 1 {
		t.Fatalf("scans = %d after about 25 ticks with the first still running, want 1", b.calls.Load())
	}
}

// P28: wakes that arrive while a scan is in flight coalesce into exactly one follow-up
// scan, and a wake never blocks its sender.
func TestBabysitRecovery_WakesDuringAScanGiveExactlyOneFollowUp(t *testing.T) {
	setRecoverTimings(t, time.Hour, time.Minute)
	b := newBlockingScan(t)
	d := newLoopDaemon(t)
	d.babysitRecover = b.scan

	phase, mark := 0, time.Now()
	until := func() bool {
		switch phase {
		case 0: // the startup scan is running: burst, without ever blocking
			if b.calls.Load() == 1 {
				burst := make(chan struct{})
				go func() {
					defer close(burst)
					for range 50 {
						d.wakeBabysitRecovery()
					}
				}()
				select {
				case <-burst:
				case <-time.After(2 * time.Second):
					t.Error("wakeBabysitRecovery blocked its sender")
				}
				phase, mark = 1, time.Now()
			}
		case 1: // let the loop take the wakes, then finish the first scan
			if time.Since(mark) > 100*time.Millisecond {
				b.open()
				phase = 2
			}
		case 2: // the follow-up has run: nothing more may follow
			if b.calls.Load() >= 2 {
				phase, mark = 3, time.Now()
			}
		case 3:
			return time.Since(mark) > 250*time.Millisecond
		}
		return false
	}
	runLoop(t, d, until, 5*time.Second)

	if got := b.calls.Load(); got != 2 {
		t.Fatalf("scans = %d, want the startup scan plus exactly one follow-up for the 50 wakes", got)
	}
}

// -- Amendment 1: the summary never goes stale silently ------------------------

// A scan that hangs (it ignores its context) never clears the loop's in-flight flag:
// the loop notices it has overrun the scan bound, logs one line however many ticks
// follow, and marks the previous summary stale so `cenci status` says so.
func TestBabysitRecovery_AnOverrunningScanIsLoggedOnceAndMarksTheSummaryStale(t *testing.T) {
	buf := captureLog(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hung := make(chan struct{}, 1)
	var calls atomic.Int32
	d := newLoopDaemon(t)
	d.babysitRecover = func(context.Context) (babysit.RecoveryReport, error) {
		if calls.Add(1) == 1 {
			return babysit.RecoveryReport{Pending: 1, Entries: []babysit.RecoveryEntry{
				{Repo: "o/r", PR: "41", Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"}}}, nil
		}
		hung <- struct{}{}
		<-release
		return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
	}
	// The loop's steps are driven by hand over an injected clock, so no wall-clock
	// timing decides whether a scan counts as an overrun.
	d.runOffLoop = func(_ time.Duration, fn func(context.Context)) { go fn(context.Background()) }
	now := time.Now()
	d.now = func() time.Time { return now }

	d.startBabysitRecovery()
	select {
	case res := <-d.babysitRecoverResults:
		d.applyBabysitRecovery(res)
	case <-time.After(5 * time.Second):
		t.Fatal("the first scan never reported")
	}
	requireSummary(t, d, 1, 0, 0, false, wantEntry{"o/r", "41", "pending", "arm in progress"})

	d.tickBabysitRecovery() // starts the second scan, which hangs
	select {
	case <-hung:
	case <-time.After(5 * time.Second):
		t.Fatal("the second scan never started")
	}
	now = now.Add(babysitRecoverTimeout)
	d.tickBabysitRecovery() // exactly at the bound: not yet an overrun
	requireSummary(t, d, 1, 0, 0, false, wantEntry{"o/r", "41", "pending", "arm in progress"})
	now = now.Add(time.Second)
	for range 5 {
		d.tickBabysitRecovery()
	}

	if calls.Load() != 2 {
		t.Errorf("scans = %d, want the good one and the hung one, and none started on top of it", calls.Load())
	}
	requireSummary(t, d, 1, 0, 0, true, wantEntry{"o/r", "41", "pending", "arm in progress"})
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d after many ticks with the scan still hung, want exactly 1\n%s", n, buf.String())
	}
}

// lockedLog is a log sink the test goroutine can read while the loop writes to it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) overruns() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), recoveryLogMarker)
}

// The real loop's interval tick must reach the overrun check: a tick wired to
// startBabysitRecovery alone returns early while a scan is in flight, so a hung scan
// would never be logged or mark the summary stale.
func TestBabysitRecovery_TheLoopTickReachesTheOverrunCheck(t *testing.T) {
	setRecoverTimings(t, 5*time.Millisecond, 50*time.Millisecond)
	sink := &lockedLog{}
	captureLog(t) // restores the logger's output on cleanup
	log.SetOutput(sink)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var calls atomic.Int32
	d := newLoopDaemon(t)
	d.babysitRecover = func(context.Context) (babysit.RecoveryReport, error) {
		if calls.Add(1) == 1 {
			return babysit.RecoveryReport{Pending: 1, Entries: []babysit.RecoveryEntry{
				{Repo: "o/r", PR: "41", Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"}}}, nil
		}
		<-release
		return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
	}

	var seen time.Time // when the overrun line first appeared, then a grace for any extra ticks
	runLoop(t, d, func() bool {
		if seen.IsZero() && sink.overruns() >= 1 {
			seen = time.Now()
		}
		return !seen.IsZero() && time.Since(seen) > 100*time.Millisecond
	}, 5*time.Second)

	requireSummary(t, d, 1, 0, 0, true, wantEntry{"o/r", "41", "pending", "arm in progress"})
	if n := sink.overruns(); n != 1 {
		t.Errorf("log lines = %d, want exactly 1 for the hung scan however many ticks followed", n)
	}
	if calls.Load() != 2 {
		t.Errorf("scans = %d, want the good one and the hung one", calls.Load())
	}
}

// The timeout path: a scan runs under babysitRecoverTimeout (five minutes: a start
// waits for a confirmation and every stale PR costs a gh call, so not the attention
// scan's 30 seconds), and one that comes back timed out or cancelled is a failure: the
// previous summary stays, marked stale, with one log line, and the next scan runs and
// clears the marker.
func TestBabysitRecovery_TimedOutScanKeepsTheSummaryAndMarksItStale(t *testing.T) {
	buf := captureLog(t)
	calls := 0
	d, runner := newRecoveryDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		switch calls {
		case 1:
			return babysit.RecoveryReport{Pending: 1, Entries: []babysit.RecoveryEntry{
				{Repo: "o/r", PR: "41", Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"}}}, nil
		case 2:
			return babysit.RecoveryReport{}, context.DeadlineExceeded
		}
		return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
	})
	pending := wantEntry{"o/r", "41", "pending", "arm in progress"}

	mustScan(t, d)
	requireSummary(t, d, 1, 0, 0, false, pending)
	mustScan(t, d)
	requireSummary(t, d, 1, 0, 0, true, pending)
	mustScan(t, d)
	requireSummary(t, d, 0, 0, 0, false)

	if babysitRecoverTimeout != 5*time.Minute {
		t.Errorf("babysitRecoverTimeout = %v, want 5 minutes", babysitRecoverTimeout)
	}
	for i, got := range runner.timeouts {
		if got != babysitRecoverTimeout {
			t.Errorf("scan %d ran under %v, want babysitRecoverTimeout", i+1, got)
		}
	}
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d, want 1 for the timed-out scan\n%s", n, buf.String())
	}
}

// -- A panicking scan is a failed scan (#1939) --------------------------------

const recoveryPanicValue = "corrupt record"

// A scan that panics must not take the daemon down: the production runner (a goroutine)
// would crash the process, and systemd would restart it into the same crash. The loop
// recovers it into a failed result, so the in-flight flag clears (the scans go on), the
// failure is logged once with the panic value however many scans panic, and no summary
// is invented.
func TestBabysitRecovery_APanickingScanLeavesTheLoopRunning(t *testing.T) {
	setRecoverTimings(t, 10*time.Millisecond, time.Minute)
	buf := captureLog(t)
	var calls atomic.Int32
	d := newLoopDaemon(t)
	d.babysitRecover = func(context.Context) (babysit.RecoveryReport, error) {
		calls.Add(1)
		panic(recoveryPanicValue)
	}

	runLoop(t, d, func() bool { return calls.Load() >= 3 }, 5*time.Second)

	if calls.Load() < 3 {
		t.Fatalf("scans = %d, want the loop to scan again after each panic", calls.Load())
	}
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d after repeated panics, want exactly 1\n%s", n, buf.String())
	}
	if want := "panic: " + recoveryPanicValue; !strings.Contains(buf.String(), want) {
		t.Errorf("log = %q, want the panic value reported as %q", buf.String(), want)
	}
	if got := d.buildSnapshot().BabysitRecovery; got != nil {
		t.Errorf("a panicking scan published %+v, want no summary", got)
	}
}

// A panic after a good scan is a failure like any other: the previous summary stays,
// marked stale, and never an empty "good" one that would clear what the daemon knew.
func TestBabysitRecovery_APanickingScanKeepsThePreviousSummaryMarkedStale(t *testing.T) {
	buf := captureLog(t)
	pending := wantEntry{"o/r", "41", "pending", "arm in progress"}
	calls := 0
	d, _ := newRecoveryDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		if calls == 2 {
			panic(recoveryPanicValue)
		}
		return babysit.RecoveryReport{Pending: 1, Entries: []babysit.RecoveryEntry{
			{Repo: "o/r", PR: "41", Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"}}}, nil
	})

	mustScan(t, d)
	requireSummary(t, d, 1, 0, 0, false, pending)
	mustScan(t, d)
	requireSummary(t, d, 1, 0, 0, true, pending)
	if n := recoveryLogLines(buf); n != 1 || !strings.Contains(buf.String(), "panic: "+recoveryPanicValue) {
		t.Errorf("log lines = %d, want 1 naming the panic\n%s", n, buf.String())
	}

	mustScan(t, d)
	requireSummary(t, d, 1, 0, 0, false, pending)
}

// -- P29: a listing error keeps the summary and logs once --------------------

// The supervision directory is replaced by a file, so the real scan cannot list it. The
// previous summary stays (marked stale), the failure is logged once however many scans
// fail, and again only after a good scan; the stored text of a refused record in that
// summary is a fixed class and never reaches the snapshot (amendment 6).
func TestBabysitRecovery_ListingErrorKeepsTheSummaryAndLogsOnce(t *testing.T) {
	buf := captureLog(t)
	home := isolateRecoveryEnv(t)
	seedRefused(t, "o/r", 42)
	d := realRecoveryDaemon(t)
	blocked := wantEntry{"o/r", "42", "blocked", recoveryRefusedClass}

	mustScan(t, d)
	requireSummary(t, d, 0, 0, 1, false, blocked)
	if raw, _ := json.Marshal(d.buildSnapshot()); strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "/home") {
		t.Errorf("the snapshot carries the refused record's stored text: %s", raw)
	}

	dir := filepath.Dir(babysit.SupervisionRecordPathForTest("o/r", "42"))
	breakDir := func() {
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mendDir := func() {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir+".moved", dir); err != nil {
			t.Fatal(err)
		}
	}

	breakDir()
	for range 3 {
		mustScan(t, d)
	}
	requireSummary(t, d, 0, 0, 1, true, blocked)
	if n := recoveryLogLines(buf); n != 1 {
		t.Fatalf("log lines = %d after 3 failing scans, want exactly 1\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), home) {
		t.Errorf("the log line carries a path: %s", buf.String())
	}

	mendDir()
	mustScan(t, d)
	requireSummary(t, d, 0, 0, 1, false, blocked)
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d after a good scan, want still 1", n)
	}

	breakDir()
	mustScan(t, d)
	mustScan(t, d)
	if n := recoveryLogLines(buf); n != 2 {
		t.Errorf("log lines = %d after the directory broke again, want 2\n%s", n, buf.String())
	}
}

// -- Amendment 3: the sandbox and supervisor gates ---------------------------

// The scan is skipped entirely, before any claim or attempt, in a sandbox and under a
// supervisor's environment (a daemon autostarted by a supervisor's `cenci run` inherits
// CENCI_BABYSIT_SUPERVISOR, and a start refuses under it only after its claim and
// attempt were written, which would burn all 3 attempts of every lost PR). The control
// is the same fixture on a plain host, which restarts the supervisor.
func TestBabysitRecovery_SkipsTheScanInASandboxAndUnderASupervisor(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		skip   bool
		reason string // what the one "disabled" log line names; empty when the scan is wired
	}{
		{"the sandbox gate", map[string]string{"CENCI_SANDBOX": "1"}, true, "sandbox"},
		{"the supervisor environment gate", map[string]string{"CENCI_BABYSIT_SUPERVISOR": "1"}, true, "CENCI_BABYSIT_SUPERVISOR"},
		{"a plain host restarts the supervisor", nil, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateRecoveryEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			buf := captureLog(t)
			host := installRecoveryHost(t)
			seedLost(t, home, "o/r", 42)
			before := recordBytes(t, "o/r", "42")
			d := newTestDaemon(&tmuxtest.MockClient{})
			d.installHostSeams(func(string, string) bool { return true })

			scanOnce(d)

			disabled := 0
			for _, line := range logLines(buf) {
				if strings.Contains(line, recoveryLogMarker+" disabled") {
					disabled++
					if !strings.Contains(line, tc.reason) {
						t.Errorf("the disabled line = %q, want it to name %q", line, tc.reason)
					}
				}
			}
			wantDisabled := 0
			if tc.skip {
				wantDisabled = 1
			}
			if disabled != wantDisabled {
				t.Errorf("%q lines = %d, want %d\n%s", recoveryLogMarker+" disabled", disabled, wantDisabled, buf.String())
			}

			// The persist seam follows the scan's gate (#1937): wired on a plain host,
			// nil in a sandbox and under a supervisor, which then write no file.
			if wired := d.babysitRecoverPersist != nil; wired == tc.skip {
				t.Errorf("persist seam installed = %v, want %v", wired, !tc.skip)
			}

			if tc.skip {
				if host.starts.Load() != 0 || host.ghCalls.Load() != 0 {
					t.Errorf("starts = %d, gh calls = %d, want the scan skipped", host.starts.Load(), host.ghCalls.Load())
				}
				requireNoClaimNoAttempt(t, home, before)
				requireNoRecoveryFile(t, home)
				if got := d.buildSnapshot().BabysitRecovery; got != nil {
					t.Errorf("a skipped scan published %+v, want no summary", got)
				}
				return
			}
			if host.starts.Load() != 1 {
				t.Fatalf("starts = %d on a plain host, want the lost supervisor restarted", host.starts.Load())
			}
			requireSummary(t, d, 0, 1, 0, false)
			requireRecoveryFile(t, 0, 1, 0, false)
		})
	}
}

// installHostSeams wires the real scan: the production daemon restarts a lost supervisor
// and reports a refused record by its fixed class, without any test seam in the daemon.
// It wires the persist seam the same way (#1937), so the host file carries that report.
func TestInstallHostSeams_InstallsTheRealBabysitRecoveryScan(t *testing.T) {
	isolateRecoveryEnv(t)
	seedRefused(t, "o/r", 42)
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.installHostSeams(func(string, string) bool { return true })

	mustScan(t, d)

	requireSummary(t, d, 0, 0, 1, false, wantEntry{"o/r", "42", "blocked", recoveryRefusedClass})
	if d.babysitRecoverPersist == nil {
		t.Error("installHostSeams did not install the persist seam")
	}
	requireRecoveryFile(t, 0, 0, 1, false, wantEntry{"o/r", "42", "blocked", recoveryRefusedClass})
}

// -- P14: admission through the arm caps -------------------------------------

// Every recovery start is admitted through armReservations.admit under the per-repo cap
// of 8 and the per-host cap of 24: a refusal reports the PR pending with the cap reason
// and writes no claim and no attempt; one slot below either cap admits the restart.
func TestBabysitRecovery_AdmitsRestartsThroughTheArmCaps(t *testing.T) {
	type live struct {
		repo string
		n    int
	}
	cases := []struct {
		name    string
		live    []live
		refused bool
	}{
		{"8 live supervisors of the repo refuse it", []live{{"o/r", 8}}, true},
		{"7 live supervisors of the repo admit it", []live{{"o/r", 7}}, false},
		{"24 live supervisors on the host refuse it", []live{{"a/a", 8}, {"b/b", 8}, {"c/c", 8}}, true},
		{"23 live supervisors on the host admit it", []live{{"a/a", 8}, {"b/b", 8}, {"c/c", 7}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateRecoveryEnv(t)
			host := installRecoveryHost(t)
			seedLost(t, home, "o/r", 42)
			before := recordBytes(t, "o/r", "42")
			first := 100
			for _, l := range tc.live {
				writeLiveStates(t, filepath.Join(home, "cenci", "babysit"), l.repo, prRange(first, l.n)...)
				first += 100
			}
			d := realRecoveryDaemon(t)

			mustScan(t, d)

			if tc.refused {
				requireSummary(t, d, 1, 0, 0, false, wantEntry{"o/r", "42", "pending", recoveryCapReason})
				if host.starts.Load() != 0 {
					t.Errorf("starts = %d, want a cap refusal to start nothing", host.starts.Load())
				}
				requireNoClaimNoAttempt(t, home, before)
				return
			}
			requireSummary(t, d, 0, 1, 0, false)
			if host.starts.Load() != 1 {
				t.Errorf("starts = %d, want the admitted restart started once", host.starts.Load())
			}
		})
	}
}

// A forwarded arm and a recovery start for the same repository and PR at the same
// moment start exactly one child, in both orders: the arm lands between the scan's read
// and its claim (the claim's generation check fails, the arm's child is the one), or
// during the recovery's own start (the arm finds the claim in flight and starts nothing).
func TestBabysitRecovery_ForwardedArmAndRecoveryStartExactlyOneChild(t *testing.T) {
	cases := []struct {
		name         string
		inGh         bool // the arm lands in the scan's gh read; otherwise in the recovery start
		armStarts    int32
		recoverStart int32
		recovered    int
	}{
		{"the arm lands before the claim", true, 1, 0, 0},
		{"the arm lands after the claim", false, 0, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), silentStart())
			hostEnvClear(t)
			host := installRecoveryHost(t)
			seedLost(t, os.Getenv("XDG_STATE_HOME"), "o/r", 42)
			d := realRecoveryDaemon(t)
			var resp ipc.ArmResponse
			var once sync.Once
			arm := func() { once.Do(func() { resp = d.hostArmSpawn(validArmRequest()) }) }
			if tc.inGh {
				host.onGh = arm
			} else {
				host.onStart = arm
			}

			mustScan(t, d)

			if calls.start.Load() != tc.armStarts || host.starts.Load() != tc.recoverStart {
				t.Errorf("arm starts = %d, recovery starts = %d, want %d and %d (exactly one child in all)",
					calls.start.Load(), host.starts.Load(), tc.armStarts, tc.recoverStart)
			}
			if resp.OK || resp.Outcome != ipc.ArmOutcomePending {
				t.Errorf("arm reply = %+v, want pending: the child is not confirmed, and no second one was started", resp)
			}
			requireSummary(t, d, 0, tc.recovered, 0, false)
		})
	}
}

// -- Amendment 5: a FIFO never holds the reservation mutex -------------------

// A FIFO named like a state file sits in the state directory the cap count lists under
// armReservations.mu: the count refuses it without opening it blocking, so neither the
// recovery's admission nor a forwarded arm's waits on it.
func TestBabysitRecovery_AFIFOStateFileNeverHoldsTheReservationMutex(t *testing.T) {
	home := isolateRecoveryEnv(t)
	host := installRecoveryHost(t)
	seedLost(t, home, "o/r", 42)
	fifo := filepath.Join(home, "cenci", "babysit", "0123456789ab-7.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // releases a reader stuck opening it, so a red run cannot leak it
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
	})
	d := realRecoveryDaemon(t)

	ran := make(chan bool, 1)
	go func() { ran <- scanOnce(d) }()
	select {
	case ok := <-ran:
		if !ok {
			t.Fatal("no scan ran")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the scan blocked reading a FIFO state file")
	}

	free := make(chan struct{})
	go func() {
		_, _, _ = d.armReservations.admit("o/r", "43")
		close(free)
	}()
	select {
	case <-free:
	case <-time.After(5 * time.Second):
		t.Fatal("a forwarded arm's admission blocks on the reservation mutex")
	}
	if host.starts.Load() != 1 {
		t.Errorf("starts = %d, want the FIFO counted as one unreadable state and the restart admitted", host.starts.Load())
	}
}

// -- #1937: subscribers get the counts only, the host file keeps the entries ------
//
// The broadcast socket directory is mounted into every sandbox and the server cannot
// tell a sandbox subscriber from a host one, so every subscriber gets the same counts-only
// summary. The full summary goes to a host-private file that host `cenci status` reads.

const (
	hiddenRepo = "hidden-owner/hidden-repo"
	hiddenPR   = "90417"
	hiddenNext = "cenci babysit reset 90417"
	otherRepo  = "other-org/other-repo"
	otherPR    = "90418"
)

// hiddenReport is a scan with one pending and one blocked PR, in repos no sandbox
// subscriber may learn.
func hiddenReport() babysit.RecoveryReport {
	return babysit.RecoveryReport{Pending: 1, Blocked: 1, Entries: []babysit.RecoveryEntry{
		{Repo: otherRepo, PR: otherPR, Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"},
		{Repo: hiddenRepo, PR: hiddenPR, Outcome: babysit.RecoveryBlocked, Reason: "launch target missing", NextAction: hiddenNext},
	}}
}

var hiddenEntries = []wantEntry{
	{otherRepo, otherPR, "pending", "arm in progress"},
	{hiddenRepo, hiddenPR, "blocked", "launch target missing"},
}

// newPersistingDaemon is a test daemon wired as production wires it (installHostSeams, so
// the persist seam writes the real host file over an isolated XDG_STATE_HOME), with its
// scan replaced by seam. It returns the state home.
func newPersistingDaemon(t *testing.T, seam func(context.Context) (babysit.RecoveryReport, error)) (*Daemon, string) {
	t.Helper()
	home := isolateRecoveryEnv(t)
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.installHostSeams(func(string, string) bool { return true })
	d.babysitRecover = seam
	return d, home
}

// serveRecovery puts a real broadcast server on a socket in a short temp directory and
// installs it as d's, the socket every sandbox mounts. It returns the socket path.
func serveRecovery(t *testing.T, d *Daemon) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cenci")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "b.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Accept(ctx)
	d.ipc = srv
	return socket
}

// rawSubscriber reads the broadcast lines exactly as a sandbox's process sees them.
type rawSubscriber struct {
	conn net.Conn
	r    *bufio.Reader
}

func subscribeRaw(t *testing.T, socket string) *rawSubscriber {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rawSubscriber{conn: conn, r: bufio.NewReader(conn)}
}

// next is the next broadcast line, raw.
func (s *rawSubscriber) next(t *testing.T) string {
	t.Helper()
	if err := s.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := s.r.ReadString('\n')
	if err != nil {
		t.Fatalf("no broadcast line: %v", err)
	}
	return line
}

// requireCountsOnly checks one raw broadcast line: the counts and stale marker are there,
// the entries are the empty array, and nothing a sandbox must not learn is anywhere in it.
func requireCountsOnly(t *testing.T, line string, pending, recovered, blocked int, stale bool) {
	t.Helper()
	var snap ipc.StateSnapshot
	if err := json.Unmarshal([]byte(line), &snap); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	got := snap.BabysitRecovery
	if got == nil {
		t.Fatalf("the broadcast has no babysitRecovery object: %s", line)
	}
	if got.Pending != pending || got.Recovered != recovered || got.Blocked != blocked || got.Stale != stale {
		t.Errorf("babysitRecovery = %+v, want %d pending, %d recovered, %d blocked, stale %v", got, pending, recovered, blocked, stale)
	}
	if got.Entries == nil || len(got.Entries) != 0 || !strings.Contains(line, `"entries":[]`) {
		t.Errorf("entries = %#v, want the empty array on the socket\n%s", got.Entries, line)
	}
	for _, hidden := range []string{hiddenRepo, otherRepo, "hidden-owner", "other-org", hiddenPR, otherPR, hiddenNext} {
		if strings.Contains(line, hidden) {
			t.Errorf("the broadcast carries %q, which only the host may see:\n%s", hidden, line)
		}
	}
}

// readRecoveryFile is the host summary file as `cenci status` reads it.
func readRecoveryFile(t *testing.T) watch.BabysitRecovery {
	t.Helper()
	got, exists, err := ReadBabysitRecoveryFile(BabysitRecoveryDir())
	if err != nil || !exists {
		t.Fatalf("host summary file: exists %v, err %v, want the summary", exists, err)
	}
	return got
}

// requireRecoveryFile is requireSummary for the host file: the counts, the stale marker,
// a non-nil entries array in order and a next action on every entry.
func requireRecoveryFile(t *testing.T, pending, recovered, blocked int, stale bool, entries ...wantEntry) {
	t.Helper()
	got := readRecoveryFile(t)
	if got.Pending != pending || got.Recovered != recovered || got.Blocked != blocked || got.Stale != stale ||
		got.Entries == nil || len(got.Entries) != len(entries) {
		t.Fatalf("host summary file = %+v, want %d pending, %d recovered, %d blocked, stale %v and %d entries", got, pending, recovered, blocked, stale, len(entries))
	}
	for i, w := range entries {
		if g := got.Entries[i]; g.Repo != w.repo || g.PR != w.pr || g.Outcome != w.outcome || g.Reason != w.reason || g.NextAction == "" {
			t.Errorf("file entry %d = %+v, want %+v and a next action", i, g, w)
		}
	}
}

// requireNoRecoveryFile: nothing was written, not even the directory.
func requireNoRecoveryFile(t *testing.T, home string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(home, "cenci", "babysit-recovery")); err == nil {
		t.Error("a host summary directory exists, want none written")
	}
}

// The ticket's test: a subscriber (a sandbox's process, over the real socket) is sent the
// counts and an empty entries array, never another repo's name or PR number, for a report
// and for the stale marking that follows a failed scan. A subscriber that connected before
// the report and one that connected after it both see only that. The daemon itself keeps
// the entries (the host file is written from them).
func TestBabysitRecovery_SubscribersGetTheCountsAndNeverTheEntries(t *testing.T) {
	calls := 0
	d, _ := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		if calls == 2 {
			return babysit.RecoveryReport{}, context.DeadlineExceeded
		}
		return hiddenReport(), nil
	})
	socket := serveRecovery(t, d)
	early := subscribeRaw(t, socket)

	mustScan(t, d)
	late := subscribeRaw(t, socket)

	requireCountsOnly(t, early.next(t), 1, 0, 1, false)
	requireCountsOnly(t, late.next(t), 1, 0, 1, false)

	mustScan(t, d) // the scan fails: the summary is marked stale and broadcast again
	requireCountsOnly(t, early.next(t), 1, 0, 1, true)
	requireCountsOnly(t, late.next(t), 1, 0, 1, true)

	requireSummary(t, d, 1, 0, 1, true, hiddenEntries...)
	requireRecoveryFile(t, 1, 0, 1, true, hiddenEntries...)
}

// The full summary is written when it changes and when it is marked stale, and read back
// whole: the file is what host `cenci status` prints its blocked lines from.
func TestBabysitRecovery_PersistsTheFullSummaryOnChangeAndOnStale(t *testing.T) {
	calls := 0
	d, _ := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		switch calls {
		case 1, 2:
			return hiddenReport(), nil
		case 3:
			return babysit.RecoveryReport{}, context.DeadlineExceeded
		}
		return babysit.RecoveryReport{Entries: []babysit.RecoveryEntry{}}, nil
	})

	mustScan(t, d)
	requireRecoveryFile(t, 1, 0, 1, false, hiddenEntries...)
	if got := readRecoveryFile(t); !reflect.DeepEqual(got, *d.babysitRecovery) {
		t.Errorf("host summary file = %+v, want the daemon's own summary %+v", got, *d.babysitRecovery)
	}

	mustScan(t, d) // the same report again: nothing changed
	requireRecoveryFile(t, 1, 0, 1, false, hiddenEntries...)

	mustScan(t, d) // a failed scan marks the summary stale, entries kept
	requireRecoveryFile(t, 1, 0, 1, true, hiddenEntries...)

	mustScan(t, d) // a good scan replaces it
	requireRecoveryFile(t, 0, 0, 0, false)
}

// A write that fails (here the summary directory's place is taken by a file) is logged once
// however many changes follow, without a path, and again only after a write succeeded; the
// broadcast and the daemon's own summary are unaffected.
func TestBabysitRecovery_APersistFailureIsLoggedOnceAndTheBroadcastStillGoes(t *testing.T) {
	buf := captureLog(t)
	scans := 0
	d, home := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		scans++ // each report differs by its pending count, so each one is a change
		return babysit.RecoveryReport{Pending: scans, Entries: []babysit.RecoveryEntry{
			{Repo: hiddenRepo, PR: hiddenPR, Outcome: babysit.RecoveryPending, Reason: "arm in progress", NextAction: "wait"}}}, nil
	})
	sub := subscribeRaw(t, serveRecovery(t, d))
	dir := filepath.Join(home, "cenci", "babysit-recovery")
	breakDir := func() {
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	breakDir()
	mustScan(t, d)
	requireCountsOnly(t, sub.next(t), 1, 0, 0, false)
	requireSummary(t, d, 1, 0, 0, false, wantEntry{hiddenRepo, hiddenPR, "pending", "arm in progress"})
	mustScan(t, d)
	mustScan(t, d)
	if n := recoveryLogLines(buf); n != 1 {
		t.Fatalf("log lines = %d after 3 failing writes, want exactly 1\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), home) {
		t.Errorf("the log line carries a path: %s", buf.String())
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	mustScan(t, d)
	if got := readRecoveryFile(t); got.Pending != 4 {
		t.Errorf("host summary file pending = %d after the directory was mended, want 4", got.Pending)
	}
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d after a good write, want still 1", n)
	}

	breakDir()
	mustScan(t, d)
	mustScan(t, d)
	if n := recoveryLogLines(buf); n != 2 {
		t.Errorf("log lines = %d after the write broke again, want 2\n%s", n, buf.String())
	}
}

// breakRecoveryDir takes the host summary directory's place with a file, so every write
// fails, and returns the function that mends it: the file goes and the directory that stood
// there (and the summary file in it) comes back.
func breakRecoveryDir(t *testing.T, home string) (mend func()) {
	t.Helper()
	dir := filepath.Join(home, "cenci", "babysit-recovery")
	moved := dir + ".moved"
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	_, statErr := os.Lstat(dir)
	hadDir := statErr == nil
	if hadDir {
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if hadDir {
			if err := os.Rename(moved, dir); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A write that failed is retried by the next scan even though the report did not change:
// the file stays missing otherwise, and `cenci status` would say so for as long as the
// report stays the same. The retry is quiet while it keeps failing and forgets the error
// once it succeeds.
func TestBabysitRecovery_AFailedPersistIsRetriedWhileTheReportStaysTheSame(t *testing.T) {
	buf := captureLog(t)
	d, home := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) { return hiddenReport(), nil })
	mend := breakRecoveryDir(t, home)

	mustScan(t, d) // the first report: the write fails
	mustScan(t, d) // the same report: nothing changed, the write is tried again and fails again
	mustScan(t, d)
	if n := recoveryLogLines(buf); n != 1 {
		t.Fatalf("log lines = %d after 3 failing writes of one report, want exactly 1\n%s", n, buf.String())
	}

	mend()
	mustScan(t, d) // still the same report
	requireRecoveryFile(t, 1, 0, 1, false, hiddenEntries...)
	if n := recoveryLogLines(buf); n != 1 {
		t.Errorf("log lines = %d after the write succeeded, want still 1", n)
	}
}

// The same holds once the summary is stale: scans that keep failing mark nothing new, and
// the stale summary is still written when the write that marked it failed.
func TestBabysitRecovery_AFailedStalePersistIsRetriedOnTheNextFailedScan(t *testing.T) {
	buf := captureLog(t)
	calls := 0
	d, home := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		if calls == 1 {
			return hiddenReport(), nil
		}
		return babysit.RecoveryReport{}, context.DeadlineExceeded
	})
	mustScan(t, d)
	requireRecoveryFile(t, 1, 0, 1, false, hiddenEntries...)
	mend := breakRecoveryDir(t, home)

	mustScan(t, d) // marks the summary stale: the write fails
	mustScan(t, d) // already stale: nothing to mark, the write is tried again and fails again
	mustScan(t, d)
	if n := recoveryLogLines(buf); n != 2 { // the failed scan's own line, then the write's
		t.Fatalf("log lines = %d, want 2 (the scan failure and the write failure, each once)\n%s", n, buf.String())
	}

	mend()
	mustScan(t, d)
	requireRecoveryFile(t, 1, 0, 1, true, hiddenEntries...)
}

// A file written by an earlier summary with the same counts but other entries is replaced
// once the directory is mended, even though the report no longer changes.
func TestBabysitRecovery_ARetriedPersistReplacesAnEarlierFileWithTheSameCounts(t *testing.T) {
	calls := 0
	d, home := newPersistingDaemon(t, func(context.Context) (babysit.RecoveryReport, error) {
		calls++
		repo := hiddenRepo
		if calls == 1 {
			repo = otherRepo
		}
		return babysit.RecoveryReport{Blocked: 1, Entries: []babysit.RecoveryEntry{
			{Repo: repo, PR: hiddenPR, Outcome: babysit.RecoveryBlocked, Reason: "launch target missing", NextAction: hiddenNext}}}, nil
	})
	mustScan(t, d)
	requireRecoveryFile(t, 0, 0, 1, false, wantEntry{otherRepo, hiddenPR, "blocked", "launch target missing"})
	mend := breakRecoveryDir(t, home)

	mustScan(t, d) // other entries, the same counts: the write fails and the old file stays on disk
	mustScan(t, d) // the same report again
	mend()
	if got := readRecoveryFile(t); got.Entries[0].Repo != otherRepo {
		t.Fatalf("the earlier file = %+v, want it back as it was before the failed write", got)
	}

	mustScan(t, d)

	requireRecoveryFile(t, 0, 0, 1, false, wantEntry{hiddenRepo, hiddenPR, "blocked", "launch target missing"})
}

// Only the host-wired daemon writes the file: a daemon built by newDaemon alone has no
// persist seam and creates nothing, so no test or sandbox daemon touches the state home.
// The control is the same report through a daemon wired by installHostSeams.
func TestBabysitRecovery_OnlyAHostWiredDaemonWritesTheFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		wired bool
	}{
		{"newDaemon alone never writes", false},
		{"installHostSeams writes the file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateRecoveryEnv(t)
			d := newTestDaemon(&tmuxtest.MockClient{})
			if tc.wired {
				d.installHostSeams(func(string, string) bool { return true })
			}
			d.babysitRecover = func(context.Context) (babysit.RecoveryReport, error) { return hiddenReport(), nil }

			mustScan(t, d)

			if (d.babysitRecoverPersist != nil) != tc.wired {
				t.Errorf("persist seam installed = %v, want %v", d.babysitRecoverPersist != nil, tc.wired)
			}
			if !tc.wired {
				requireNoRecoveryFile(t, home)
				return
			}
			requireRecoveryFile(t, 1, 0, 1, false, hiddenEntries...)
		})
	}
}
