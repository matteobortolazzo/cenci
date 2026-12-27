package closecmd_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/closecmd"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc/windowproctest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

type fakeKiller struct {
	killed []string
	// sockets holds the socket of each KillWindow call, in parallel with killed.
	sockets []string
	err     error
}

func (f *fakeKiller) KillWindow(socket, target string) error {
	if f.err != nil {
		return f.err
	}
	f.killed = append(f.killed, target)
	f.sockets = append(f.sockets, socket)
	return nil
}

func fakeReadSnapshot(snap *watch.StateSnapshot, err error) func(string) (*watch.StateSnapshot, error) {
	return func(string) (*watch.StateSnapshot, error) {
		return snap, err
	}
}

// fakeRegister is a call-recording pending-close registrar for tests (#522).
// It mirrors fakeKiller above: no real IPC call, just records every window
// Run asked to register as pending-close.
type fakeRegister struct {
	registered []watch.WindowState
	err        error
}

func (f *fakeRegister) Register(w watch.WindowState) error {
	f.registered = append(f.registered, w)
	return f.err
}

func TestRun_NumberMatchesExactAndPrefixNotLongerNumber(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42", Status: "done"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-refine", Status: "done"},
		{Session: "s1", WindowIndex: "2", PaneID: "%2", WindowName: "420-x", Status: "done"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("decisions = %+v, want 2 (42 and 42-refine, not 420-x)", decisions)
	}
	for _, d := range decisions {
		if d.Window.WindowName == "420-x" {
			t.Errorf("420-x must not match target 42 (prefix boundary)")
		}
	}
	if len(killer.killed) != 2 {
		t.Errorf("killed = %v, want 2 targets", killer.killed)
	}
}

func TestRun_ExactNameMatch(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "my-window", Status: "done"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "my-window-2", Status: "done"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "my-window",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Window.WindowName != "my-window" {
		t.Fatalf("decisions = %+v, want exactly [my-window]", decisions)
	}
}

func TestRun_MultiMatchAcrossSessionsClosesAllNonBusy(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "sess-a", WindowIndex: "3", PaneID: "%3", WindowName: "42-implement", Status: "done"},
		{Session: "sess-b", WindowIndex: "1", PaneID: "%1", WindowName: "42-review", Status: "idle"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("decisions = %+v, want 2", decisions)
	}
	wantTargets := map[string]bool{"%3": true, "%1": true}
	for _, target := range killer.killed {
		if !wantTargets[target] {
			t.Errorf("unexpected kill target %q", target)
		}
		delete(wantTargets, target)
	}
	if len(wantTargets) != 0 {
		t.Errorf("missing kill targets: %v", wantTargets)
	}
}

func TestRun_RunningAndNeedInputSkippedWithoutForce(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42-a", Status: "running"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-b", Status: "need-input"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(killer.killed) != 0 {
		t.Errorf("killed = %v, want none (both busy, no --force)", killer.killed)
	}
	for _, d := range decisions {
		if d.Action != closecmd.ActionSkippedBusy {
			t.Errorf("window %s action = %s, want skipped-busy", d.Window.WindowName, d.Action)
		}
	}
}

func TestRun_RunningAndNeedInputClosedWithForce(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42-a", Status: "running"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-b", Status: "need-input"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		Force:        true,
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(killer.killed) != 2 {
		t.Errorf("killed = %v, want both windows killed with --force", killer.killed)
	}
	for _, d := range decisions {
		if d.Action != closecmd.ActionClosed {
			t.Errorf("window %s action = %s, want closed", d.Window.WindowName, d.Action)
		}
	}
}

func TestRun_SnapshotReadErrorReturnsErrorKillerNeverCalled(t *testing.T) {
	killer := &fakeKiller{}
	readErr := errors.New("dial unix: no such file or directory")
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(nil, readErr),
		Killer:       killer,
	})
	if err == nil {
		t.Fatal("Run: want error on snapshot read failure, got nil")
	}
	if len(decisions) != 0 {
		t.Errorf("decisions = %+v, want none", decisions)
	}
	if len(killer.killed) != 0 {
		t.Errorf("killer.killed = %v, want zero tmux calls on daemon read failure", killer.killed)
	}
}

// -- pending-close registration (#522) ---------------------------------------

// TestRun_BusySkipCallsRegisterForEachSkippedWindow covers #522 AC1: a
// matched window skipped as busy (no --force) must be registered with the
// daemon as pending-close, one call per skipped window.
func TestRun_BusySkipCallsRegisterForEachSkippedWindow(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42-a", Status: "running"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-b", Status: "need-input"},
	}}
	killer := &fakeKiller{}
	fr := &fakeRegister{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Register:     fr.Register,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fr.registered) != 2 {
		t.Fatalf("registered = %+v, want 2 (one per busy-skipped window)", fr.registered)
	}
	if len(killer.killed) != 0 {
		t.Errorf("killed = %v, want none for busy-skipped windows", killer.killed)
	}
	for _, d := range decisions {
		if d.Action != closecmd.ActionSkippedBusy {
			t.Errorf("window %s action = %s, want skipped-busy", d.Window.WindowName, d.Action)
		}
	}
}

// TestRun_DryRunNeverCallsRegisterEvenForBusyWindows covers #522 AC
// ("--dry-run never registers a pending-close intent"): a mix of a
// non-busy and a busy match under --dry-run still renders the normal
// would-close/skipped-busy decisions, but must call Register zero times.
func TestRun_DryRunNeverCallsRegisterEvenForBusyWindows(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42-a", Status: "done"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-b", Status: "running"},
	}}
	fr := &fakeRegister{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		DryRun:       true,
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       &fakeKiller{},
		Register:     fr.Register,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fr.registered) != 0 {
		t.Errorf("registered = %+v, want zero Register calls under --dry-run", fr.registered)
	}
	var gotWouldClose, gotSkippedBusy bool
	for _, d := range decisions {
		switch d.Action {
		case closecmd.ActionWouldClose:
			gotWouldClose = true
		case closecmd.ActionSkippedBusy:
			gotSkippedBusy = true
		}
	}
	if !gotWouldClose || !gotSkippedBusy {
		t.Fatalf("decisions = %+v, want both would-close (42-a) and skipped-busy (42-b) present", decisions)
	}
}

// TestRun_ForceClosesImmediatelyNeverRegisters covers #522 AC ("--force
// closes are unaffected ... with no pending-close bookkeeping"): --force
// kills busy windows immediately and never registers them.
func TestRun_ForceClosesImmediatelyNeverRegisters(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "42-a", Status: "running"},
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: "42-b", Status: "need-input"},
	}}
	killer := &fakeKiller{}
	fr := &fakeRegister{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		Force:        true,
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Register:     fr.Register,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(killer.killed) != 2 {
		t.Errorf("killed = %v, want both windows killed immediately with --force", killer.killed)
	}
	if len(fr.registered) != 0 {
		t.Errorf("registered = %+v, want zero Register calls when --force closes immediately", fr.registered)
	}
	for _, d := range decisions {
		if d.Action != closecmd.ActionClosed {
			t.Errorf("window %s action = %s, want closed", d.Window.WindowName, d.Action)
		}
	}
}

// -- babysit close guard (#787) ----------------------------------------------

// fakeGuard is a call-recording babysit close guard for tests (#787). It
// records every ticket Run asked about and blocks the ones in blocked.
type fakeGuard struct {
	asked   []string
	blocked map[string]string
}

func (f *fakeGuard) Guard(ticket string) (bool, string) {
	f.asked = append(f.asked, ticket)
	if reason, ok := f.blocked[ticket]; ok {
		return true, reason
	}
	return false, ""
}

// TestRun_BabysitGuardSkipsWithoutKillOrRegistration covers #787 AC1: an idle
// window whose ticket is still owned by a live babysit supervisor with CI not
// green is skipped rather than killed — and, unlike a busy skip, it is *not*
// registered as pending-close, because the guard is not tied to the session's
// lifetime.
func TestRun_BabysitGuardSkipsWithoutKillOrRegistration(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "done"},
	}}
	killer := &fakeKiller{}
	fr := &fakeRegister{}
	fg := &fakeGuard{blocked: map[string]string{"782": "babysit supervising PR #790, CI not green"}}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Register:     fr.Register,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionSkippedBabysit {
		t.Fatalf("decisions = %+v, want exactly one skipped-babysit", decisions)
	}
	if decisions[0].Reason != "babysit supervising PR #790, CI not green" {
		t.Errorf("reason = %q, want the guard's reason carried into the decision", decisions[0].Reason)
	}
	if len(killer.killed) != 0 {
		t.Errorf("killed = %v, want none while a supervisor still owns the ticket", killer.killed)
	}
	if len(fr.registered) != 0 {
		t.Errorf("registered = %+v, want zero pending-close registrations for a babysit skip", fr.registered)
	}
	if len(fg.asked) != 1 || fg.asked[0] != "782" {
		t.Errorf("guard asked about %v, want the ticket number extracted from the window name", fg.asked)
	}
}

// TestRun_BabysitGuardAllowsWhenNotBlocking asserts a non-blocking guard is
// fully transparent: the window closes exactly as it does today.
func TestRun_BabysitGuardAllowsWhenNotBlocking(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "done"},
	}}
	killer := &fakeKiller{}
	fg := &fakeGuard{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionClosed {
		t.Fatalf("decisions = %+v, want the window closed when the guard does not block", decisions)
	}
	if len(killer.killed) != 1 {
		t.Errorf("killed = %v, want the window killed", killer.killed)
	}
}

// TestRun_NilGuardPreservesExistingBehavior pins the "machines that never use
// babysit are unaffected" contract (#787): with no guard wired, an idle
// window closes and no guard-shaped decision is ever produced.
func TestRun_NilGuardPreservesExistingBehavior(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "done"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionClosed {
		t.Fatalf("decisions = %+v, want the window closed with no guard wired", decisions)
	}
	if len(killer.killed) != 1 {
		t.Errorf("killed = %v, want the window killed", killer.killed)
	}
}

// TestRun_ForceBypassesBabysitGuard covers #787 AC2: --force closes a
// guard-blocked window exactly as it bypasses the busy skip, and never even
// consults the guard.
func TestRun_ForceBypassesBabysitGuard(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "done"},
	}}
	killer := &fakeKiller{}
	fg := &fakeGuard{blocked: map[string]string{"782": "babysit supervising PR #790, CI not green"}}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		Force:        true,
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(killer.killed) != 1 {
		t.Fatalf("killed = %v, want the window killed with --force despite the guard", killer.killed)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionClosed {
		t.Errorf("decisions = %+v, want closed", decisions)
	}
	if len(fg.asked) != 0 {
		t.Errorf("guard asked about %v, want --force to skip the guard entirely", fg.asked)
	}
}

// TestRun_DryRunReportsBabysitSkipWithoutSideEffects covers #787 AC3: a dry
// run reports the guard's skip and performs no kill and no registration.
func TestRun_DryRunReportsBabysitSkipWithoutSideEffects(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "done"},
	}}
	killer := &fakeKiller{}
	fr := &fakeRegister{}
	fg := &fakeGuard{blocked: map[string]string{"782": "babysit supervising PR #790, CI not green"}}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		DryRun:       true,
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Register:     fr.Register,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionSkippedBabysit {
		t.Fatalf("decisions = %+v, want skipped-babysit under --dry-run", decisions)
	}
	if len(killer.killed) != 0 || len(fr.registered) != 0 {
		t.Errorf("killed = %v, registered = %+v, want no side effects under --dry-run", killer.killed, fr.registered)
	}
}

// TestRun_BusySkipTakesPrecedenceOverBabysitGuard pins the branch order: a
// busy window is still reported (and registered) as a busy skip, so the
// daemon's own deferred close — which re-checks the guard itself — stays in
// charge of that window.
func TestRun_BusySkipTakesPrecedenceOverBabysitGuard(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "782-implement", Status: "running"},
	}}
	fr := &fakeRegister{}
	fg := &fakeGuard{blocked: map[string]string{"782": "babysit supervising PR #790, CI not green"}}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "782",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       &fakeKiller{},
		Register:     fr.Register,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionSkippedBusy {
		t.Fatalf("decisions = %+v, want skipped-busy to win for a running window", decisions)
	}
	if len(fr.registered) != 1 {
		t.Errorf("registered = %+v, want the busy window still registered as pending-close", fr.registered)
	}
}

// TestRun_GuardNotConsultedForSlugWindows asserts the guard is only asked
// about windows that carry a ticket number: a free-text window name has no
// ticket to join a supervisor on, so it closes as before (fail open).
func TestRun_GuardNotConsultedForSlugWindows(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "add-dark-mode", Status: "done"},
	}}
	killer := &fakeKiller{}
	fg := &fakeGuard{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "add-dark-mode",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		Guard:        fg.Guard,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(fg.asked) != 0 {
		t.Errorf("guard asked about %v, want no guard call for a window with no ticket number", fg.asked)
	}
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionClosed || len(killer.killed) != 1 {
		t.Errorf("decisions = %+v, killed = %v, want the slug window closed", decisions, killer.killed)
	}
}

func TestRun_NoMatchesNoKillsNoError(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "0", PaneID: "%0", WindowName: "99-other", Status: "done"},
	}}
	killer := &fakeKiller{}
	decisions, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(decisions) != 0 {
		t.Errorf("decisions = %+v, want none", decisions)
	}
	if len(killer.killed) != 0 {
		t.Errorf("killer.killed = %v, want none", killer.killed)
	}
}

// -- process-tree kill before kill-window (#1253) ----------------------------
//
// These run closecmd.Run with the real windowproc.Killer, the real
// tmux.ExecClient and fake tmux/docker/podman binaries alone on PATH
// (windowproctest, whose Install verifies the fakes are what PATH resolves
// to). The grace window is 0 unless a test says otherwise.

const (
	ccLaunchID = "0123456789abcdef0123456789abcdef"
	ccTarget   = "%1"
	ccWindow   = "42-implement"
)

// stubbornProcs are two processes that ignore SIGTERM, so a close has to
// escalate to SIGKILL.
func stubbornProcs() []windowproctest.Proc {
	return []windowproctest.Proc{
		{PID: "101", Start: "5001", IgnoreTerm: true},
		{PID: "102", Start: "5002", IgnoreTerm: true},
	}
}

func realProcessKiller() func(socket, target string) error {
	k := windowproc.New(io.Discard)
	return func(socket, target string) error {
		return k.KillWindowProcesses(context.Background(), socket, target)
	}
}

func closeSnapshot(status string) *watch.StateSnapshot {
	return closeSnapshotOn(status, "")
}

// closeSnapshotOn is closeSnapshot for a window recorded on the tmux server at
// socket (empty: no recorded socket).
func closeSnapshotOn(status, socket string) *watch.StateSnapshot {
	return &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "1", PaneID: "%1", WindowName: ccWindow, Status: status, Socket: socket},
	}}
}

func realCloseOpts(snap *watch.StateSnapshot) closecmd.Opts {
	return closecmd.Opts{
		Target:        "42",
		ReadSnapshot:  fakeReadSnapshot(snap, nil),
		Killer:        &tmux.ExecClient{},
		KillProcesses: realProcessKiller(),
	}
}

func requireClosedOnce(t *testing.T, decisions []closecmd.Decision) {
	t.Helper()
	if len(decisions) != 1 || decisions[0].Action != closecmd.ActionClosed {
		t.Fatalf("decisions = %+v, want exactly one closed window", decisions)
	}
}

// AC10 + AC15: closing a sandbox window TERMs, then KILLs, every process of the
// pane's launch -- through the runtime the pane recorded, for Claude and Codex
// containers -- and only then kills the window. The whole call log is asserted
// line by line: the listing with the exact format, the -u dev probe with the ID
// as argv, -u root signals, the liveness checks, the bounded re-list, and
// kill-window last.
func TestRun_SandboxWindowLaunchProcessesAreTermedThenKilledBeforeKillWindow(t *testing.T) {
	for _, f := range windowproctest.Flavors {
		t.Run(f.Name, func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			fakes := windowproctest.Install(t, f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...))

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			requireClosedOnce(t, decisions)
			want := windowproctest.SandboxCloseCalls(f.Runtime, f.Container, ccLaunchID, ccTarget, "101", "102")
			if got := fakes.Calls(t); !slices.Equal(got, want) {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// AC12: a host pane's process group is TERMed before kill-window, a member of
// that group dies with it, and a process under Setsid (the babysit supervisor
// shape) survives. The fake kill-window records whether the group's processes
// were already gone when it ran.
func TestRun_HostWindowProcessGroupIsTermedBeforeKillWindowAndSetsidProcessSurvives(t *testing.T) {
	leader, member, survivor := windowproctest.StartCooperativeGroup(t)
	t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "5")
	fakes := windowproctest.Install(t, windowproctest.Spec{
		Panes:                 []windowproctest.Pane{{ID: "%1", PanePID: fmt.Sprint(leader.PID)}},
		ProbePIDsAtKillWindow: []string{fmt.Sprint(leader.PID), fmt.Sprint(member.PID)},
	})

	decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireClosedOnce(t, decisions)
	leader.RequireDeathBy(t, "group leader", syscall.SIGTERM)
	member.RequireDeathBy(t, "group member", syscall.SIGTERM)
	survivor.RequireAlive(t, "Setsid process")
	want := append(windowproctest.ListCalls(ccTarget), []string{
		"tmux kill-window -t " + ccTarget,
		fmt.Sprintf("tmux kill-window-check %d gone", leader.PID),
		fmt.Sprintf("tmux kill-window-check %d gone", member.PID),
	}...)
	if got := fakes.Calls(t); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// AC12: a group that ignores SIGTERM is KILLed, and the window is still closed.
func TestRun_HostWindowProcessGroupIgnoringTermIsKilledThenWindowClosed(t *testing.T) {
	leader, member := windowproctest.StartTermIgnoringGroup(t)
	t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
	fakes := windowproctest.Install(t, windowproctest.Spec{
		Panes: []windowproctest.Pane{{ID: "%1", PanePID: fmt.Sprint(leader.PID)}},
	})

	decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	requireClosedOnce(t, decisions)
	leader.RequireDeathBy(t, "TERM-ignoring group leader", syscall.SIGKILL)
	member.RequireDeathBy(t, "group member", syscall.SIGTERM, syscall.SIGKILL)
	want := append(windowproctest.ListCalls(ccTarget), []string{
		"tmux kill-window -t " + ccTarget,
	}...)
	if got := fakes.Calls(t); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// AC13: a failed process kill (the container is gone) never strands the window:
// kill-window still runs and the window counts as closed, but Run returns the
// failure -- naming the window and carrying the runtime's own message -- so
// `cenci close` exits non-zero.
func TestRun_FailedProcessKillStillClosesWindowAndReportsTheError(t *testing.T) {
	for _, f := range windowproctest.Flavors {
		t.Run(f.Name, func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			spec := f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...)
			spec.ProbeFails = true
			fakes := windowproctest.Install(t, spec)

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

			if err == nil {
				t.Fatal("Run err = nil, want the failed process kill reported")
			}
			for _, want := range []string{"killing processes of " + ccWindow + " (" + ccTarget + ")", windowproctest.TransportMarker} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Run err = %q, want it to contain %q", err, want)
				}
			}
			requireClosedOnce(t, decisions)
			calls := fakes.Calls(t)
			if len(calls) == 0 || calls[len(calls)-1] != "tmux kill-window -t "+ccTarget {
				t.Errorf("calls:\n%s\nwant kill-window to still run last", strings.Join(calls, "\n"))
			}
			if slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "kill -") }) {
				t.Errorf("a signal was sent although the probe failed; calls:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// AC13: a process-kill failure of any kind lets kill-window run. Recorded in
// one shared log so the order is part of the assertion.
func TestRun_KillProcessesErrorDoesNotSkipKillWindow(t *testing.T) {
	var log []string
	opts := closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(closeSnapshot("done"), nil),
		Killer:       &logKiller{log: &log},
		KillProcesses: func(_, target string) error {
			log = append(log, "kill-processes "+target)
			return errors.New("exec transport broke")
		},
	}

	decisions, err := closecmd.Run(opts)

	if err == nil || !strings.Contains(err.Error(), "exec transport broke") {
		t.Fatalf("Run err = %v, want the process-kill error", err)
	}
	requireClosedOnce(t, decisions)
	want := []string{"kill-processes " + ccTarget, "kill-window " + ccTarget}
	if !slices.Equal(log, want) {
		t.Errorf("order = %v, want %v", log, want)
	}
}

// logKiller records kill-window calls into a log shared with other fakes.
type logKiller struct {
	log *[]string
	err error
}

func (k *logKiller) KillWindow(_, target string) error {
	*k.log = append(*k.log, "kill-window "+target)
	return k.err
}

// AC13: if kill-window fails because the window already closed itself after its
// agent exited, that counts as closed -- no error -- whether the window was
// already gone at the pane listing or vanished between the listing and the kill.
func TestRun_WindowAlreadyGoneCountsAsClosedNotAnError(t *testing.T) {
	for _, f := range windowproctest.Flavors {
		t.Run(f.Name+"/vanished before kill-window", func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			spec := f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...)
			spec.KillWindowGone = true
			windowproctest.Install(t, spec)

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

			if err != nil {
				t.Fatalf("Run err = %v, want nil for a window that already closed itself", err)
			}
			requireClosedOnce(t, decisions)
		})
		t.Run(f.Name+"/gone at the pane listing", func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			spec := f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...)
			spec.ListGone = true
			spec.KillWindowGone = true
			fakes := windowproctest.Install(t, spec)

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

			if err != nil {
				t.Fatalf("Run err = %v, want nil for a window that is already gone", err)
			}
			requireClosedOnce(t, decisions)
			if calls := fakes.Calls(t); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, " exec ") }) {
				t.Errorf("a runtime exec was issued for a gone window; calls:\n%s", strings.Join(calls, "\n"))
			}
		})
	}
}

// AC13 guard: only a missing-window message counts as closed. Any other
// kill-window failure is still a reported error, with no closed decision.
func TestRun_KillWindowFailureOtherThanGoneIsStillAnError(t *testing.T) {
	t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
	spec := windowproctest.Flavors[0].SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...)
	spec.KillWindowFails = true
	fakes := windowproctest.Install(t, spec)

	decisions, err := closecmd.Run(realCloseOpts(closeSnapshot("done")))

	if err == nil || !strings.Contains(err.Error(), windowproctest.TmuxUnrelatedErrorText) {
		t.Fatalf("Run err = %v, want the tmux failure %q", err, windowproctest.TmuxUnrelatedErrorText)
	}
	if len(decisions) != 0 {
		t.Errorf("decisions = %+v, want none for a window that could not be killed", decisions)
	}
	// The processes were still killed first; only the window kill failed.
	want := windowproctest.SandboxCloseCalls(windowproctest.Flavors[0].Runtime, windowproctest.Flavors[0].Container, ccLaunchID, ccTarget, "101", "102")
	if got := fakes.Calls(t); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// AC14: --dry-run, a busy skip and a babysit skip send no signal and read no
// pane at all -- not a single tmux or runtime call -- and their decisions are
// exactly what they were before the process kill existed.
func TestRun_DryRunAndSkippedWindowsNeverTouchProcesses(t *testing.T) {
	const guardReason = "babysit supervising PR #790, CI not green"
	tests := []struct {
		name   string
		status string
		mutate func(*closecmd.Opts)
		want   closecmd.Decision
	}{
		{"dry run", "done", func(o *closecmd.Opts) { o.DryRun = true }, closecmd.Decision{Action: closecmd.ActionWouldClose}},
		{"busy window", "running", func(o *closecmd.Opts) {}, closecmd.Decision{Action: closecmd.ActionSkippedBusy}},
		{"dry run of a busy window", "need-input", func(o *closecmd.Opts) { o.DryRun = true }, closecmd.Decision{Action: closecmd.ActionSkippedBusy}},
		{"babysit guard", "done", func(o *closecmd.Opts) {
			fg := &fakeGuard{blocked: map[string]string{"42": guardReason}}
			o.Guard = fg.Guard
		}, closecmd.Decision{Action: closecmd.ActionSkippedBabysit, Reason: guardReason}},
	}
	for _, f := range windowproctest.Flavors[:1] {
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
				fakes := windowproctest.Install(t, f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...))
				snap := closeSnapshot(tt.status)
				var killProcessCalls []string
				real := realProcessKiller()
				opts := realCloseOpts(snap)
				opts.KillProcesses = func(socket, target string) error {
					killProcessCalls = append(killProcessCalls, target)
					return real(socket, target)
				}
				tt.mutate(&opts)

				decisions, err := closecmd.Run(opts)

				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				want := tt.want
				want.Window = snap.Windows[0]
				if len(decisions) != 1 || !reflect.DeepEqual(decisions[0], want) {
					t.Errorf("decisions = %+v, want [%+v]", decisions, want)
				}
				if len(killProcessCalls) != 0 {
					t.Errorf("KillProcesses called for %v, want no call", killProcessCalls)
				}
				if calls := fakes.Calls(t); len(calls) != 0 {
					t.Errorf("calls:\n%s\nwant no tmux or runtime call at all", strings.Join(calls, "\n"))
				}

				// Control: the same wiring does read the window's panes on a real
				// close, so the empty log above cannot be an unwired call log.
				if _, err := closecmd.Run(realCloseOpts(closeSnapshot("done"))); err != nil {
					t.Fatalf("control close: %v", err)
				}
				control := fakes.Calls(t)
				if len(control) == 0 || !strings.HasPrefix(control[0], "tmux list-panes -t "+ccTarget) {
					t.Errorf("control close calls = %q, want it to start with the pane listing", control)
				}
			})
		}
	}
}

// -- recorded tmux socket (#1430) ---------------------------------------------

// P28: a window recorded on tmux-<uid>/cenci is closed with `-S` to that
// socket on both pane listings and on kill-window; a window recorded with no
// socket is closed with no `-S` at all. The real ExecClient and the real
// windowproc run over the fakes, and the whole ordered call log is asserted.
func TestRun_CloseTargetsTheWindowsRecordedSocket(t *testing.T) {
	recorded := fmt.Sprintf("/tmp/tmux-%d/cenci", os.Getuid())
	tests := []struct {
		name   string
		socket string
	}{
		{"recorded socket gets -S on both listings and on kill-window", recorded},
		{"no recorded socket gets no -S", ""},
	}
	f := windowproctest.Flavors[0]
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			fakes := windowproctest.Install(t, f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...))

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshotOn("done", tt.socket)))

			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			requireClosedOnce(t, decisions)
			want := windowproctest.SandboxCloseCallsOn(f.Runtime, f.Container, ccLaunchID, tt.socket, ccTarget, "101", "102")
			if got := fakes.Calls(t); !slices.Equal(got, want) {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if tt.socket == "" {
				for _, c := range fakes.Calls(t) {
					if strings.Contains(c, " -S ") {
						t.Errorf("call %q carries -S for a window with no recorded socket", c)
					}
				}
			}
		})
	}
}

// A malformed recorded socket fails closed: the error is collected, no tmux
// runs at all (so nothing reaches the ambient server, where a same-numbered
// pane could live), and the window is not reported closed.
func TestRun_MalformedRecordedSocketIsAnErrorWithZeroTmuxCalls(t *testing.T) {
	for _, socket := range []string{"relative/sock", "tmux-1000/cenci", "/tmp/tmux-1000/bad\tsock"} {
		t.Run(fmt.Sprintf("%q", socket), func(t *testing.T) {
			t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
			f := windowproctest.Flavors[0]
			fakes := windowproctest.Install(t, f.SandboxSpec(ccLaunchID, windowproctest.HarmlessPanePID(t), stubbornProcs()...))

			decisions, err := closecmd.Run(realCloseOpts(closeSnapshotOn("done", socket)))

			if !errors.Is(err, tmux.ErrMalformedSocket) {
				t.Fatalf("Run err = %v, want one wrapping tmux.ErrMalformedSocket", err)
			}
			if len(decisions) != 0 {
				t.Errorf("decisions = %+v, want none for a window that could not be killed", decisions)
			}
			if calls := fakes.Calls(t); len(calls) != 0 {
				t.Errorf("calls:\n%s\nwant no tmux or runtime call for a malformed socket", strings.Join(calls, "\n"))
			}
		})
	}
}

// With injected seams, Run hands the window's recorded socket to both the
// process kill and the window kill, in that order, for every matched window --
// two windows on two servers each reach their own.
func TestRun_ThreadsEachWindowsSocketToProcessKillAndWindowKill(t *testing.T) {
	snap := &watch.StateSnapshot{Windows: []watch.WindowState{
		{Session: "s1", WindowIndex: "1", PaneID: "%5", WindowName: "42-implement", Status: "done", Socket: "/tmp/tmux-1000/a"},
		{Session: "s2", WindowIndex: "1", PaneID: "%5", WindowName: "42-review", Status: "done", Socket: "/tmp/tmux-1000/b"},
		{Session: "s3", WindowIndex: "1", PaneID: "%5", WindowName: "42-refine", Status: "done"},
	}}
	var log []string
	killer := &socketLogKiller{log: &log}

	_, err := closecmd.Run(closecmd.Opts{
		Target:       "42",
		ReadSnapshot: fakeReadSnapshot(snap, nil),
		Killer:       killer,
		KillProcesses: func(socket, target string) error {
			log = append(log, fmt.Sprintf("kill-processes socket=%q target=%s", socket, target))
			return nil
		},
	})

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{
		`kill-processes socket="/tmp/tmux-1000/a" target=%5`, `kill-window socket="/tmp/tmux-1000/a" target=%5`,
		`kill-processes socket="/tmp/tmux-1000/b" target=%5`, `kill-window socket="/tmp/tmux-1000/b" target=%5`,
		`kill-processes socket="" target=%5`, `kill-window socket="" target=%5`,
	}
	if !slices.Equal(log, want) {
		t.Errorf("order:\n%s\nwant:\n%s", strings.Join(log, "\n"), strings.Join(want, "\n"))
	}
}

// socketLogKiller records kill-window calls, socket included, into a log shared
// with the process-kill fake.
type socketLogKiller struct{ log *[]string }

func (k *socketLogKiller) KillWindow(socket, target string) error {
	*k.log = append(*k.log, fmt.Sprintf("kill-window socket=%q target=%s", socket, target))
	return nil
}

// -- Herdr runs (#1744) --------------------------------------------------------

const (
	herdrRepo   = "acme/widgets"
	herdrName   = "42-refine"
	herdrHandle = "0123456789abcdef"
)

// fakeRunStore records what CloseRuns asked of the run store.
type fakeRunStore struct {
	set     refinerun.CloseSet
	planErr error
	queries []refinerun.CloseQuery
	// closed holds every stopped handle, forced those stopped by ForceClose.
	closed []string
	forced []string
	// bounded says the last stop got a context with a deadline.
	bounded bool
}

func (f *fakeRunStore) ClosePlan(_ context.Context, q refinerun.CloseQuery) (refinerun.CloseSet, error) {
	f.queries = append(f.queries, q)
	return f.set, f.planErr
}

// Close asks the guard as the store does, and stops nothing without one, so
// closed records only runs that are stopped.
func (f *fakeRunStore) Close(ctx context.Context, handle string, guard refinerun.Guard) refinerun.CloseResult {
	if guard == nil {
		return refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: "no guard"}
	}
	if held := guard(); held != nil {
		return *held
	}
	return f.stop(ctx, handle)
}

func (f *fakeRunStore) ForceClose(ctx context.Context, handle string) refinerun.CloseResult {
	f.forced = append(f.forced, handle)
	return f.stop(ctx, handle)
}

func (f *fakeRunStore) stop(ctx context.Context, handle string) refinerun.CloseResult {
	f.closed = append(f.closed, handle)
	_, f.bounded = ctx.Deadline()
	return refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "stopped", Ended: true, Listed: true}
}

func plannedRun(name, address, handle string, res refinerun.CloseResult) refinerun.CloseRun {
	return refinerun.CloseRun{Handle: handle, Repo: herdrRepo, Number: 42, Workflow: "refine", Subject: refinerun.SubjectIssue,
		Name: name, Address: address, CloseResult: res}
}

func verifiedRun() refinerun.CloseRun {
	return plannedRun(herdrName, "t1a", herdrHandle, refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "verified"})
}

func storeWith(runs ...refinerun.CloseRun) *fakeRunStore {
	return &fakeRunStore{set: refinerun.CloseSet{Runs: runs}}
}

func ownedRow(name, address, status string) watch.WindowState {
	return watch.WindowState{WindowName: name, HerdrTerminal: address, Owned: watch.OwnedHerdr, OwnedStatus: status, RepoKey: herdr.RepoKey(herdrRepo)}
}

func runOpts(store *fakeRunStore, rows ...watch.WindowState) closecmd.RunOpts {
	return closecmd.RunOpts{
		Target:       "42",
		Repo:         herdrRepo,
		ReadSnapshot: fakeReadSnapshot(&watch.StateSnapshot{Windows: rows}, nil),
		Store:        store,
		Babysit:      func(refinerun.CloseRun) (bool, string, error) { return false, "", nil },
	}
}

func closeRuns(t *testing.T, opts closecmd.RunOpts) []closecmd.RunDecision {
	t.Helper()
	got, err := closecmd.CloseRuns(context.Background(), opts)
	if err != nil {
		t.Fatalf("CloseRuns: %v", err)
	}
	return got
}

func requireOne(t *testing.T, got []closecmd.RunDecision, outcome refinerun.CloseOutcome, forceable bool) closecmd.RunDecision {
	t.Helper()
	if len(got) != 1 || got[0].Outcome != outcome || got[0].Forceable != forceable || got[0].Reason == "" {
		t.Fatalf("decisions = %+v, want one %s with a reason, forceable %v", got, outcome, forceable)
	}
	return got[0]
}

// Every owned status is kept or closed without --force, and every one is closed
// with it (P140).
func TestCloseRuns_OwnedStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		noRow  bool
		closed bool
	}{
		{name: "turn complete is closed", status: "turn complete", closed: true},
		{name: "workflow complete is closed", status: "workflow complete", closed: true},
		{name: "interrupted is closed", status: "interrupted", closed: true},
		{name: "failed is closed", status: "failed", closed: true},
		{name: "working, background tasks included, is kept", status: "working"},
		{name: "waiting for input is kept", status: "waiting for input"},
		{name: "escalated is kept", status: "escalated"},
		{name: "unknown is kept", status: "unknown"},
		{name: "an empty status is kept", status: ""},
		{name: "an unrecognized status is kept", status: "resting"},
		{name: "a run with no published row is kept", noRow: true},
	} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, force=%v", tc.name, force), func(t *testing.T) {
				store := storeWith(verifiedRun())
				var rows []watch.WindowState
				if !tc.noRow {
					rows = append(rows, ownedRow(herdrName, "t1a", tc.status))
				}
				opts := runOpts(store, rows...)
				opts.Force = force

				got := closeRuns(t, opts)

				if tc.closed || force {
					requireOne(t, got, refinerun.CloseClosed, false)
					if !slices.Equal(store.closed, []string{herdrHandle}) {
						t.Errorf("stopped = %v, want the run's handle", store.closed)
					}
					// Only --force goes through ForceClose.
					if (len(store.forced) == 1) != force {
						t.Errorf("forced = %v with force=%v", store.forced, force)
					}
					return
				}
				requireOne(t, got, refinerun.CloseRetained, true)
				if len(store.closed) != 0 {
					t.Errorf("Close calls = %v, want none", store.closed)
				}
			})
		}
	}
}

// A row for another terminal says nothing about the run.
func TestCloseRuns_RowOfAnotherTerminalIsNoRow(t *testing.T) {
	for _, row := range []watch.WindowState{
		ownedRow(herdrName, "t2b", "turn complete"),
		ownedRow("42-implement", "t1a", "turn complete"),
		{WindowName: herdrName, HerdrTerminal: "t1a", Owned: "other", OwnedStatus: "turn complete"},
	} {
		store := storeWith(verifiedRun())
		got := closeRuns(t, runOpts(store, row))
		if len(store.closed) != 0 || len(got) == 0 || got[0].Outcome != refinerun.CloseRetained {
			t.Errorf("row %+v: decisions = %+v, Close calls = %v, want the run retained", row, got, store.closed)
		}
	}
}

func TestCloseRuns_SnapshotFailureStopsNothing(t *testing.T) {
	for _, force := range []bool{false, true} {
		store := storeWith(verifiedRun())
		opts := runOpts(store)
		opts.Force = force
		opts.ReadSnapshot = fakeReadSnapshot(nil, errors.New("dial failed"))

		got, err := closecmd.CloseRuns(context.Background(), opts)

		if !errors.Is(err, closecmd.ErrNoSnapshot) || len(got) != 0 || len(store.closed) != 0 {
			t.Errorf("force=%v: decisions = %+v, err = %v, Close calls = %v, want ErrNoSnapshot and nothing", force, got, err, store.closed)
		}
	}
}

// reads returns one snapshot per call, then fails.
func reads(snaps ...*watch.StateSnapshot) func(string) (*watch.StateSnapshot, error) {
	return func(string) (*watch.StateSnapshot, error) {
		if len(snaps) == 0 {
			return nil, errors.New("dial failed")
		}
		s := snaps[0]
		snaps = snaps[1:]
		return s, nil
	}
}

// The status is read again before each stop, and once more by the store's
// pre-kill guard, after its slow probes.
func TestCloseRuns_RunThatTurnsBusyBetweenTwoSnapshotsIsKept(t *testing.T) {
	second := plannedRun("42-implement", "t2b", "fedcba9876543210", verifiedRun().CloseResult)
	store := storeWith(verifiedRun(), second)
	snap := func(status string) *watch.StateSnapshot {
		return &watch.StateSnapshot{Windows: []watch.WindowState{ownedRow(herdrName, "t1a", "turn complete"), ownedRow("42-implement", "t2b", status)}}
	}
	opts := runOpts(store)
	opts.ReadSnapshot = reads(snap("turn complete"), snap("turn complete"), snap("turn complete"), snap("working"))

	got := closeRuns(t, opts)

	if len(got) != 2 || got[0].Outcome != refinerun.CloseClosed || got[1].Outcome != refinerun.CloseRetained {
		t.Errorf("decisions = %+v, want closed then retained", got)
	}
	if !slices.Equal(store.closed, []string{herdrHandle}) {
		t.Errorf("Close calls = %v, want only the first run", store.closed)
	}
}

func TestCloseRuns_GuardDuringTheStoresProbesKeepsTheRun(t *testing.T) {
	snap := func(status string) *watch.StateSnapshot {
		return &watch.StateSnapshot{Windows: []watch.WindowState{ownedRow(herdrName, "t1a", status)}}
	}
	for _, tc := range []struct {
		name      string
		last      []*watch.StateSnapshot
		supervise bool
		outcome   refinerun.CloseOutcome
		forceable bool
	}{
		{"the run turns busy", []*watch.StateSnapshot{snap("working")}, false, refinerun.CloseRetained, true},
		{"a supervisor arms", []*watch.StateSnapshot{snap("turn complete")}, true, refinerun.CloseRetained, true},
		{"the daemon cannot be read", nil, false, refinerun.CloseUnverified, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storeWith(verifiedRun())
			opts := runOpts(store)
			opts.ReadSnapshot = reads(append([]*watch.StateSnapshot{snap("turn complete"), snap("turn complete")}, tc.last...)...)
			calls := 0
			opts.Babysit = func(refinerun.CloseRun) (bool, string, error) {
				calls++
				return tc.supervise && calls > 1, "babysit supervising PR #790, CI not green", nil
			}

			got, _ := closecmd.CloseRuns(context.Background(), opts)

			requireOne(t, got, tc.outcome, tc.forceable)
			if len(store.closed) != 0 {
				t.Errorf("stopped = %v, want none", store.closed)
			}
		})
	}
}

func TestCloseRuns_SnapshotFailureRightBeforeAStopKeepsTheRun(t *testing.T) {
	store := storeWith(verifiedRun())
	opts := runOpts(store)
	opts.Force = true
	opts.ReadSnapshot = reads(&watch.StateSnapshot{})

	got, err := closecmd.CloseRuns(context.Background(), opts)

	requireOne(t, got, refinerun.CloseUnverified, false)
	if err == nil || !strings.Contains(err.Error(), "dial failed") || strings.Contains(got[0].Reason, "dial failed") {
		t.Errorf("err = %v, reason = %q, want the cause in the error alone", err, got[0].Reason)
	}
	if len(store.closed) != 0 {
		t.Errorf("Close calls = %v, want none", store.closed)
	}
}

func TestCloseRuns_BabysitGuard(t *testing.T) {
	const reason = "babysit supervising PR #790, CI not green"
	for _, tc := range []struct {
		name    string
		blocked bool
		err     error
		outcome refinerun.CloseOutcome
	}{
		{"a supervisor keeps the run", true, nil, refinerun.CloseRetained},
		{"an unreadable state is unverified", false, errors.New("reading /home/x/state: denied"), refinerun.CloseUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, force := range []bool{false, true} {
				store := storeWith(verifiedRun())
				opts := runOpts(store, ownedRow(herdrName, "t1a", "turn complete"))
				opts.Force = force
				opts.Babysit = func(refinerun.CloseRun) (bool, string, error) {
					if tc.blocked {
						return true, reason, tc.err
					}
					return false, "", tc.err
				}

				got := closeRuns(t, opts)

				if force {
					requireOne(t, got, refinerun.CloseClosed, false)
					continue
				}
				d := requireOne(t, got, tc.outcome, true)
				if strings.Contains(d.Reason, "/") {
					t.Errorf("reason %q carries a path", d.Reason)
				}
				if tc.err != nil && !strings.Contains(d.Reason, "cenci babysit list") {
					t.Errorf("reason %q does not name the command that shows the state", d.Reason)
				}
				if len(store.closed) != 0 {
					t.Errorf("Close calls = %v, want none", store.closed)
				}
			}
		})
	}
}

// babysitState writes one supervisor state file into a fresh state directory.
func babysitState(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "abc123-42.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// armed is a supervisor that is live without a process: arming, just written.
func armed(repo, pr string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"pr":%q,"repo":%q,"status":"arming","pid":0,"updatedAt":%q}`, pr, repo, time.Now().UTC().Format(time.RFC3339Nano))
}

func TestBabysitHold(t *testing.T) {
	prRun := verifiedRun()
	prRun.Workflow, prRun.Subject = "ci-repair", refinerun.SubjectPR
	for _, tc := range []struct {
		name    string
		run     refinerun.CloseRun
		state   string
		blocked bool
		wantErr bool
	}{
		{name: "a pull request run under its own supervisor", run: prRun, state: armed("Acme/Widgets", "42"), blocked: true},
		{name: "a supervisor of another repository", run: prRun, state: armed("acme/gadgets", "42")},
		{name: "a supervisor of another pull request", run: prRun, state: armed(herdrRepo, "43")},
		{name: "a stopped supervisor", run: prRun, state: `{"pr":"42","repo":"acme/widgets","status":"stopped"}`},
		{name: "an unreadable state", run: prRun, state: `{`, wantErr: true},
		{name: "an issue run a supervised pull request closes", run: verifiedRun(), blocked: true,
			state: `{"schemaVersion":1,"pr":"790","repo":"o/r","closingIssues":[42],"ciStatus":"pending","status":"needs-input"}`},
		{name: "an issue run no pull request closes", run: verifiedRun(), state: armed(herdrRepo, "42")},
		{name: "an issue run with an unreadable state", run: verifiedRun(), state: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocked, reason, err := closecmd.BabysitHold(babysitState(t, tc.state))(tc.run)
			if blocked != tc.blocked || (err != nil) != tc.wantErr || (blocked && reason == "") {
				t.Errorf("= %v, %q, %v; want blocked %v, error %v", blocked, reason, err, tc.blocked, tc.wantErr)
			}
		})
	}
}

// Outside a repository nothing is stopped, not even with --force, and the handle
// is kept for the report.
func TestCloseRuns_OutsideARepositoryStopsNothing(t *testing.T) {
	gone := plannedRun("42-implement", "t2b", "fedcba9876543210", refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "ended", Ended: true})
	unverified := plannedRun("42-ci-repair", "t3c", "1111111111111111", refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: "unreachable"})
	store := storeWith(verifiedRun(), gone, unverified)
	opts := runOpts(store, ownedRow("42-babysit-review", "t9", "turn complete"))
	opts.Repo, opts.Force = "", true

	got := closeRuns(t, opts)

	if len(got) != 3 || len(store.closed) != 0 {
		t.Fatalf("decisions = %+v, Close calls = %v, want two runs, one unrecorded row and no stop", got, store.closed)
	}
	if d := got[2]; d.Outcome != refinerun.CloseUnverified || d.Name != "42-babysit-review" || d.Address != "t9" || d.Handle != "" {
		t.Errorf("unrecorded row = %+v, want it unverified with no handle", d)
	}
	for _, d := range got[:2] {
		if d.Outcome != refinerun.CloseRetained || d.Forceable || d.Handle == "" {
			t.Errorf("decision = %+v, want retained with its handle and no --force", d)
		}
	}
	if want := []refinerun.CloseQuery{{Number: 42}}; !slices.Equal(store.queries, want) {
		t.Errorf("queries = %+v, want %+v", store.queries, want)
	}
}

// Outside a repository no key can be named, so an unreadable record may be the
// run asked for: it is reported as unverified, beside any run that does match.
// Every decision says the store is unreadable, because no handle can be stopped.
func TestCloseRuns_OutsideARepositoryReportsAnUnreadableStore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		target  string
		runs    []refinerun.CloseRun
		unknown int
	}{
		{"no run matches", "42", nil, 1},
		{"a run matches", "42", []refinerun.CloseRun{verifiedRun()}, 1},
		{"a terminal name", herdrName, nil, 1},
		{"a target no run name can be", "add-dark-mode", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storeWith(tc.runs...)
			store.set.Unreadable = true
			opts := runOpts(store)
			opts.Repo, opts.Force, opts.Target = "", true, tc.target

			got := closeRuns(t, opts)

			if len(got) != len(tc.runs)+tc.unknown || len(store.closed) != 0 {
				t.Fatalf("decisions = %+v, Close calls = %v, want every run and the unreadable record, and no stop", got, store.closed)
			}
			for _, d := range got {
				if !d.StoreUnreadable {
					t.Errorf("decision = %+v, want the store marked unreadable", d)
				}
			}
			if tc.unknown == 0 {
				return
			}
			d := got[len(got)-1]
			if d.Outcome != refinerun.CloseUnverified || d.Forceable || d.Name != "" || d.Handle != "" || d.Reason == "" || strings.Contains(d.Reason, "/") {
				t.Errorf("decision = %+v, want an unverified one with no identity and a path-free reason", d)
			}
		})
	}
}

func TestCloseRuns_EndedRuns(t *testing.T) {
	listed := plannedRun(herdrName, "t1a", herdrHandle, refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "had ended", Ended: true, Listed: true})
	gone := plannedRun("42-implement", "t2b", "fedcba9876543210", refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "had ended", Ended: true})
	for _, repo := range []string{herdrRepo, ""} {
		legacy := plannedRun("42-ci-repair", "t3c", "", refinerun.CloseResult{Outcome: refinerun.CloseClosed, Reason: "had ended", Ended: true, MayBeListed: true})
		store := storeWith(listed, gone, legacy)
		opts := runOpts(store)
		opts.Repo = repo

		got := closeRuns(t, opts)

		if len(got) != 2 || got[0].CloseRun != listed || got[1].CloseRun != legacy || len(store.closed) != 0 {
			t.Errorf("repo %q: decisions = %+v, Close calls = %v, want the listed and may-be-listed runs and no stop", repo, got, store.closed)
		}
	}
}

// The store's own refusals are not something --force overrides.
func TestCloseRuns_ForceNeverStopsAnUnverifiedOrRetainedRun(t *testing.T) {
	shell := plannedRun(herdrName, "t1a", herdrHandle, refinerun.CloseResult{Outcome: refinerun.CloseRetained, Reason: "kept shell", KeptShell: true})
	unverified := plannedRun("42-implement", "t2b", "fedcba9876543210", refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: "unreachable"})
	store := storeWith(shell, unverified)
	opts := runOpts(store)
	opts.Force = true

	got := closeRuns(t, opts)

	want := []closecmd.RunDecision{{CloseRun: shell}, {CloseRun: unverified}}
	if !slices.Equal(got, want) || len(store.closed) != 0 {
		t.Errorf("decisions = %+v, Close calls = %v, want the plan as it is", got, store.closed)
	}
}

func TestCloseRuns_DryRunAppliesTheGuardsAndStopsNothing(t *testing.T) {
	busy := plannedRun("42-implement", "t2b", "fedcba9876543210", verifiedRun().CloseResult)
	store := storeWith(verifiedRun(), busy)
	opts := runOpts(store, ownedRow(herdrName, "t1a", "turn complete"), ownedRow("42-implement", "t2b", "working"))
	opts.DryRun = true

	got := closeRuns(t, opts)

	if len(got) != 2 || got[0].Outcome != refinerun.CloseClosed || got[1].Outcome != refinerun.CloseRetained || len(store.closed) != 0 {
		t.Errorf("decisions = %+v, Close calls = %v, want closed and retained and no stop", got, store.closed)
	}
}

func TestCloseRuns_EachStopIsBounded(t *testing.T) {
	store := storeWith(verifiedRun())
	opts := runOpts(store, ownedRow(herdrName, "t1a", "turn complete"))
	opts.Timeout = time.Minute

	closeRuns(t, opts)

	if !store.bounded {
		t.Error("Close got a context with no deadline")
	}
}

// A published owned run of this repository with no record is reported. Only a row
// an unreadable record of the target may hold is left to that record's line.
func TestCloseRuns_PublishedRowWithNoRecord(t *testing.T) {
	row := ownedRow(herdrName, "t9", "turn complete")
	otherRepo := ownedRow("42-implement", "t3", "turn complete")
	otherRepo.RepoKey = herdr.RepoKey("acme/gadgets")
	rows := []watch.WindowState{row, otherRepo, ownedRow("420-refine", "t4", "turn complete"),
		{WindowName: "42-refine", PaneID: "%1", Status: "done"}}

	t.Run("reported as unverified with no handle", func(t *testing.T) {
		store := storeWith()
		opts := runOpts(store, rows...)
		opts.Force = true
		d := requireOne(t, closeRuns(t, opts), refinerun.CloseUnverified, false)
		if d.Name != herdrName || d.Address != "t9" || d.Handle != "" || len(store.closed) != 0 {
			t.Errorf("decision = %+v, Close calls = %v", d, store.closed)
		}
	})
	t.Run("matched by exact name", func(t *testing.T) {
		opts := runOpts(storeWith(), rows...)
		opts.Target = herdrName
		requireOne(t, closeRuns(t, opts), refinerun.CloseUnverified, false)
		if want := []refinerun.CloseQuery{{Repo: herdrRepo, Name: herdrName}}; !slices.Equal(opts.Store.(*fakeRunStore).queries, want) {
			t.Errorf("queries = %+v, want %+v", opts.Store.(*fakeRunStore).queries, want)
		}
	})
	t.Run("reported beside an unreadable record of another key", func(t *testing.T) {
		store := storeWith()
		store.set.Unreadable = true
		requireOne(t, closeRuns(t, runOpts(store, rows...)), refinerun.CloseUnverified, false)
	})
	t.Run("left to the unreadable record that may hold it", func(t *testing.T) {
		unread := plannedRun(herdrName, "", "", refinerun.CloseResult{Outcome: refinerun.CloseUnverified, Reason: "corrupt"})
		store := storeWith(unread)
		store.set.Unreadable = true
		covered := []watch.WindowState{row, ownedRow(herdrName+"-1a2b3c4d", "t8", "turn complete"), ownedRow("42-implement", "t2b", "turn complete")}

		got := closeRuns(t, runOpts(store, covered...))

		if len(got) != 2 || got[0].CloseRun != unread || got[1].Name != "42-implement" {
			t.Errorf("decisions = %+v, want the unreadable record and the other key's row", got)
		}
	})
}

func TestCloseRuns_NoTargetAsksNothing(t *testing.T) {
	store := storeWith(verifiedRun())
	opts := runOpts(store)
	opts.Target = ""
	if got := closeRuns(t, opts); len(got) != 0 || len(store.queries) != 0 {
		t.Errorf("decisions = %+v, queries = %+v, want none", got, store.queries)
	}
}

func TestCloseRuns_StoreErrorIsReturned(t *testing.T) {
	store := storeWith()
	store.planErr = refinerun.ErrUntrustedStore
	if _, err := closecmd.CloseRuns(context.Background(), runOpts(store)); !errors.Is(err, refinerun.ErrUntrustedStore) {
		t.Errorf("err = %v, want the store's typed error", err)
	}
}

// A caller that leaves a guard out stops nothing. --force needs no babysit
// guard, but every call needs a way to read the daemon.
func TestCloseRuns_AMissingGuardStopsNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		unset func(*closecmd.RunOpts)
	}{
		{"no babysit guard", func(o *closecmd.RunOpts) { o.Babysit = nil }},
		{"no babysit guard, dry run", func(o *closecmd.RunOpts) { o.Babysit, o.DryRun = nil, true }},
		{"no snapshot reader", func(o *closecmd.RunOpts) { o.ReadSnapshot = nil }},
		{"no snapshot reader, forced", func(o *closecmd.RunOpts) { o.ReadSnapshot, o.Force = nil, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storeWith(verifiedRun())
			opts := runOpts(store, ownedRow(herdrName, "t1a", "turn complete"))
			tc.unset(&opts)

			got, err := closecmd.CloseRuns(context.Background(), opts)

			if !errors.Is(err, closecmd.ErrNoGuard) || len(got) != 0 || len(store.closed) != 0 {
				t.Errorf("decisions = %+v, err = %v, stopped = %v, want ErrNoGuard and nothing", got, err, store.closed)
			}
		})
	}
	t.Run("no babysit guard under --force", func(t *testing.T) {
		store := storeWith(verifiedRun())
		opts := runOpts(store)
		opts.Babysit, opts.Force = nil, true

		requireOne(t, closeRuns(t, opts), refinerun.CloseClosed, false)
	})
}

// A published owned run has no pane: it is CloseRuns' to report, not a window.
// Only the exact owned value is left out, so any other row without a pane still
// gets the diagnostic.
func TestRun_LeavesOnlyOwnedHerdrRowsToCloseRuns(t *testing.T) {
	for _, tc := range []struct {
		owned   string
		wantErr bool
	}{{watch.OwnedHerdr, false}, {"other", true}, {"", true}} {
		snap := &watch.StateSnapshot{Windows: []watch.WindowState{{WindowName: herdrName, Owned: tc.owned, HerdrTerminal: "t1a"}}}
		killer := &fakeKiller{}

		got, err := closecmd.Run(closecmd.Opts{Target: "42", Force: true, ReadSnapshot: fakeReadSnapshot(snap, nil), Killer: killer})

		if (err != nil) != tc.wantErr || len(got) != 0 || len(killer.killed) != 0 {
			t.Errorf("owned %q: decisions = %+v, err = %v, killed = %v", tc.owned, got, err, killer.killed)
		}
	}
}

func TestRun_SnapshotFailureIsErrNoSnapshot(t *testing.T) {
	_, err := closecmd.Run(closecmd.Opts{Target: "42", ReadSnapshot: fakeReadSnapshot(nil, errors.New("dial failed")), Killer: &fakeKiller{}})
	if !errors.Is(err, closecmd.ErrNoSnapshot) {
		t.Errorf("err = %v, want ErrNoSnapshot", err)
	}
}
