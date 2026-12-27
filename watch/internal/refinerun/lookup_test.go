package refinerun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

const (
	testPID       = 4242
	testStart     = "1000"
	testContainer = "claude-cenci-repo"
	testRuntime   = "docker"
	testWindow    = "@4"
	testPane      = "%9"
	testAddress   = "t1a2"

	// The evidence of a healthy Herdr terminal: Core's own created_ms and pid, the
	// terminal process's start identity and the derived Core instance.
	testTermPid   = 5150
	testCreatedMs = 1700000000000
	testBootID    = "0123abcd-0123-4abc-8def-0123456789ab"
	testTermStart = "9000@" + testBootID
	testInstance  = "777:8000@" + testBootID
)

var errUnreadable = errors.New("unreadable")

// world is what the fake probes see. Each probe answers only for the recorded
// target; any other argument is an error, which can never read as proof.
type world struct {
	reserverStart string // the reserver's current start time; "" = gone
	panes         []tmux.PaneProc
	panesErr      error
	named         []tmux.PaneInfo
	namedErr      error
	procs         int
	procsErr      error
	running       []string
	runningErr    error
	herdr         map[string]herdr.Result
	// core is Core's answer for testAddress through the Terminal seam (the zero
	// value is Unreachable) and term the terminal it reports when it is Present.
	core herdr.Result
	term herdr.Terminal
	// host is what the terminal process (testTermPid) reads as, and envCarries and
	// envGone what its environment says of the launch ID (both false: unproven).
	// envGone also means the process is gone, so HostProcess then reports
	// HostState{Gone: true} whatever host holds, as the real reader does.
	host                HostState
	envCarries, envGone bool
	// hostScan is what the host scan finds for the recorded launch; nil is a
	// clean host. runtimes are the installed runtimes; nil is none.
	hostScan *HostScan
	runtimes []string
}

func scanning(s HostScan) *HostScan { return &s }

// liveTerminal is the terminal Core reports for a healthy run named name.
func liveTerminal(name string) herdr.Terminal {
	return herdr.Terminal{Address: testAddress, Name: name, CreatedMs: testCreatedMs, Pid: testTermPid, State: "live"}
}

// healthyWorld is a Herdr run whose Core terminal, host process and launch
// process all match what Confirm records.
func healthyWorld() world {
	return world{
		core: herdr.Present, term: liveTerminal("42-refine"),
		host:  HostState{Start: testTermStart, Instance: testInstance},
		procs: 1,
	}
}

func (w world) seams() Seams {
	return Seams{
		Process: func(pid int) (string, bool) {
			return w.reserverStart, pid == testPID && w.reserverStart != ""
		},
		WindowPanes: func(socket, window string) ([]tmux.PaneProc, error) {
			if socket != testSocket || window != testWindow {
				return nil, errors.New("unexpected target")
			}
			return w.panes, w.panesErr
		},
		Panes: func(socket string) ([]tmux.PaneInfo, error) {
			if socket != testSocket {
				return nil, errors.New("unexpected socket")
			}
			return w.named, w.namedErr
		},
		LaunchProcesses: func(_ context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
			if rt != testRuntime || container != testContainer || id != testLaunchID {
				return nil, errors.New("unexpected launch")
			}
			procs := make([]sandbox.ProcTarget, w.procs)
			return procs, w.procsErr
		},
		RunningContainers: func(_ context.Context, rt string) ([]string, error) {
			if rt != testRuntime {
				return nil, errors.New("unexpected runtime")
			}
			return w.running, w.runningErr
		},
		Herdr: func(_ context.Context, target string) herdr.Result { return w.herdr[target] },
		Terminal: func(_ context.Context, target string) (herdr.Terminal, herdr.Result) {
			if target != testAddress || w.core != herdr.Present {
				return herdr.Terminal{}, w.core
			}
			return w.term, herdr.Present
		},
		HostProcess: func(pid int) HostState {
			if pid != testTermPid {
				return HostState{}
			}
			// A gone process reads like the real reader reports it: Gone, with no
			// start and no Core instance.
			if w.envGone {
				return HostState{Gone: true}
			}
			return w.host
		},
		LaunchEnv: func(pid int, start, launchID string) (bool, bool) {
			if pid != testTermPid || start != testTermStart || launchID != testLaunchID {
				return false, false
			}
			return w.envCarries, w.envGone
		},
		Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		HostLaunch: func(_ context.Context, launchID, launcherStart string) HostScan {
			switch {
			case launchID != testLaunchID || launcherStart != testStart:
				return HostUnproven
			case w.hostScan != nil:
				return *w.hostScan
			}
			return HostClear
		},
		Runtimes: func() []string { return w.runtimes },
	}
}

func pane(launchID, dead string) tmux.PaneProc {
	return tmux.PaneProc{PaneID: testPane, PanePID: "77", PaneDead: dead, LaunchID: launchID, Container: testContainer, Runtime: testRuntime}
}

func named(session, name string) []tmux.PaneInfo {
	return []tmux.PaneInfo{{SessionName: session, WindowIndex: "3", WindowName: name, PaneIndex: "0", PaneID: "%12"}}
}

func TestLookup_ClassifiesByLaunchIDEvidence(t *testing.T) {
	gone := fmt.Errorf("tmux list-panes: exit status 1: %w: can't find window", tmux.ErrWindowGone)
	noServer := fmt.Errorf("tmux list-panes: exit status 1: %w: no server running", tmux.ErrNoServer)
	cases := []struct {
		name      string
		backend   string
		confirmed bool
		w         world
		want      State
	}{
		// Reserved, nothing placed yet (P18).
		{"reserver alive", BackendTmux, false, world{reserverStart: testStart}, Starting},
		{"dead reserver, named window present", BackendTmux, false, world{named: named(testSession, "42-refine")}, Unknown},
		{"reused reserver pid, named window present", BackendTmux, false, world{reserverStart: "2000", named: named(testSession, "42-refine")}, Unknown},
		{"dead reserver, named window absent", BackendTmux, false, world{named: named(testSession, "41-refine")}, Exited},
		{"dead reserver, name only in another session", BackendTmux, false, world{named: named("other", "42-refine")}, Exited},
		{"dead reserver, windows unreadable", BackendTmux, false, world{namedErr: errUnreadable}, Unknown},
		{"dead reserver, empty successful listing", BackendTmux, false, world{named: []tmux.PaneInfo{}}, Unknown},
		{"dead reserver, Herdr terminal present", BackendHerdr, false, world{herdr: map[string]herdr.Result{"42-refine": herdr.Present}}, Unknown},
		{"dead reserver, Herdr terminal absent", BackendHerdr, false, world{herdr: map[string]herdr.Result{"42-refine": herdr.Absent}}, Exited},
		{"dead reserver, Herdr unreachable", BackendHerdr, false, world{}, Unknown},
		// Confirmed tmux runs (P2, P13, P14).
		{"active on tmux", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, procs: 1}, Active},
		{"untagged pane, no process", BackendTmux, true, world{panes: []tmux.PaneProc{pane("", "0")}}, Starting},
		{"tagged pane, no process yet", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}}, Starting},
		{"reused pane id with another ID, process alive", BackendTmux, true, world{panes: []tmux.PaneProc{pane(otherLaunchID, "0")}, procs: 1}, Unknown},
		{"reused pane id with another ID, no process", BackendTmux, true, world{panes: []tmux.PaneProc{pane(otherLaunchID, "0")}}, Exited},
		{"dead pane, process alive", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "1")}, procs: 1}, Unknown},
		{"window gone, no process", BackendTmux, true, world{panesErr: gone}, Exited},
		{"no server, no process", BackendTmux, true, world{panesErr: noServer}, Exited},
		{"pane gone from its window, no process", BackendTmux, true, world{panes: []tmux.PaneProc{{PaneID: "%10", PanePID: "78", PaneDead: "0"}}}, Exited},
		{"empty successful listing, no process", BackendTmux, true, world{panes: []tmux.PaneProc{}}, Unknown},
		{"empty successful listing, process alive", BackendTmux, true, world{panes: []tmux.PaneProc{}, procs: 1}, Unknown},
		{"window gone, process alive", BackendTmux, true, world{panesErr: gone, procs: 1}, Unknown},
		{"tmux unreadable", BackendTmux, true, world{panesErr: errUnreadable}, Unknown},
		{"tmux partly unreadable beside a match", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, panesErr: errUnreadable, procs: 1}, Unknown},
		{"some processes unreadable", BackendTmux, true, world{panesErr: gone, procsErr: sandbox.ErrUnreadableProcesses}, Unknown},
		{"probe failed, containers unlisted", BackendTmux, true, world{panesErr: gone, procsErr: errUnreadable, runningErr: errUnreadable}, Unknown},
		{"probe failed, container running", BackendTmux, true, world{panesErr: gone, procsErr: errUnreadable, running: []string{testContainer}}, Unknown},
		{"probe failed, container stopped", BackendTmux, true, world{panesErr: gone, procsErr: errUnreadable, running: []string{"claude-cenci-else"}}, Exited},
		// Confirmed schema 3 Herdr runs are judged on evidence: see
		// TestLookup_VerifiedHerdrEvidenceMatrix. Legacy Herdr records keep the
		// address probe rule: TestLookup_LegacyHerdrRecordsKeepTheAddressProbeRule.
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, tc.w.seams())
			k := testKey()
			setupRecord(t, s, k, tc.backend, tc.confirmed)
			res, err := s.Lookup(context.Background(), k)
			if err != nil || res.State != tc.want {
				t.Fatalf("Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
			}
			if tc.want != Fresh && res.Reason == "" {
				t.Errorf("no reason for %v", res.State)
			}
			_, statErr := os.Lstat(recordPath(t, dir, k))
			if deleted := errors.Is(statErr, os.ErrNotExist); deleted != (tc.want == Exited) {
				t.Errorf("record deleted = %v (%v); want deleted only on exited", deleted, statErr)
			}
		})
	}
}

// An implement run's dead reserver is released only when no window or terminal
// named <n>-implement exists (P28): a <n>-refine window of the same ticket is
// another run and proves nothing about this one.
func TestLookup_ImplementRunDeadReserverIsReleasedOnlyWithoutItsOwnWindow(t *testing.T) {
	cases := []struct {
		name    string
		backend string
		w       world
		want    State
	}{
		{"tmux, 42-implement window present", BackendTmux, world{named: named(testSession, "42-implement")}, Unknown},
		{"tmux, only a 42-refine window", BackendTmux, world{named: named(testSession, "42-refine")}, Exited},
		{"tmux, 42-implement window in another session", BackendTmux, world{named: named("other", "42-implement")}, Exited},
		{"Herdr, 42-implement terminal present", BackendHerdr, world{herdr: map[string]herdr.Result{"42-implement": herdr.Present}}, Unknown},
		{"Herdr, 42-implement terminal absent", BackendHerdr, world{herdr: map[string]herdr.Result{"42-implement": herdr.Absent}}, Exited},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, tc.w.seams())
			k := Key{Repo: testKey().Repo, Issue: 42, Workflow: WorkflowImplement}
			setupRecord(t, s, k, tc.backend, false)
			res, err := s.Lookup(context.Background(), k)
			if err != nil || res.State != tc.want {
				t.Fatalf("Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
			}
			_, statErr := os.Lstat(recordPath(t, dir, k))
			if deleted := errors.Is(statErr, os.ErrNotExist); deleted != (tc.want == Exited) {
				t.Errorf("record deleted = %v (%v); want deleted only on exited", deleted, statErr)
			}
		})
	}
}

// setupRecord reserves k as the fake reserver and, when confirmed, places it.
// It returns the reservation's generation.
func setupRecord(t *testing.T, s *Store, k Key, backend string, confirmed bool) string {
	t.Helper()
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: backend, LaunchID: testLaunchID}
	if backend == BackendTmux {
		l.Socket, l.Session = testSocket, testSession
	}
	gen := mustReserve(t, s, k, l).Record.Generation
	if !confirmed {
		return gen
	}
	p := Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}
	if backend == BackendHerdr {
		p = Placement{Address: testAddress, Container: testContainer, Runtime: testRuntime}
	}
	if err := s.Confirm(k, testLaunchID, gen, p); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	return gen
}

// A tmux record without its socket or its session names no server to ask, so it
// is never classified against the ambient one: Unknown, the record kept and no
// tmux seam called, whether the run was confirmed or still a dead reservation.
func TestLookup_TmuxRecordWithoutSocketOrSessionIsUnknownAndNeverProbesTmux(t *testing.T) {
	for _, missing := range []string{"socket", "session"} {
		for _, confirmed := range []bool{true, false} {
			t.Run(fmt.Sprintf("empty %s, confirmed %v", missing, confirmed), func(t *testing.T) {
				var tmuxCalls int
				// A dead reserver and no window or process anywhere: every probe that
				// could run would read as proof of absence.
				w := world{}
				seams := w.seams()
				seams.WindowPanes = func(string, string) ([]tmux.PaneProc, error) {
					tmuxCalls++
					return nil, fmt.Errorf("%w", tmux.ErrWindowGone)
				}
				seams.Panes = func(string) ([]tmux.PaneInfo, error) {
					tmuxCalls++
					return nil, nil
				}
				s, dir := newTestStore(t, seams)
				k := testKey()
				l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: testLaunchID}
				if missing == "socket" {
					l.Socket = ""
				} else {
					l.Session = ""
				}
				gen := mustReserve(t, s, k, l).Record.Generation
				if confirmed {
					p := Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}
					if err := s.Confirm(k, testLaunchID, gen, p); err != nil {
						t.Fatalf("Confirm: %v", err)
					}
				}

				res, err := s.Lookup(context.Background(), k)

				if err != nil || res.State != Unknown || res.Reason == "" {
					t.Fatalf("Lookup = %v (%q), %v; want unknown with a reason", res.State, res.Reason, err)
				}
				if tmuxCalls != 0 {
					t.Errorf("tmux was probed %d times for a record with an empty %s", tmuxCalls, missing)
				}
				if _, statErr := os.Lstat(recordPath(t, dir, k)); statErr != nil {
					t.Errorf("record was not kept: %v", statErr)
				}
			})
		}
	}
}

func TestReserve_ReusesAKeyWhoseRunExited(t *testing.T) {
	w := world{panesErr: fmt.Errorf("%w", tmux.ErrWindowGone)}
	s, _ := newTestStore(t, w.seams())
	k := testKey()
	setupRecord(t, s, k, BackendTmux, true)
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: otherLaunchID}
	res, err := s.Reserve(context.Background(), k, l)
	if err != nil || res.State != Fresh || res.Record.LaunchID != otherLaunchID || res.Record.Status != StatusReserved {
		t.Fatalf("Reserve over an exited run = %v %+v, %v; want a fresh reservation for the new launch", res.State, res.Record, err)
	}
}

// gate holds a probe until the test opens it. open is idempotent and is also
// registered with t.Cleanup, so a failing test never leaves a probe blocked.
type gate struct {
	entered, release chan struct{}
	enterOnce, once  sync.Once
}

func newGate() *gate {
	return &gate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gate) wait() {
	g.enterOnce.Do(func() { close(g.entered) })
	<-g.release
}

func (g *gate) open() { g.once.Do(func() { close(g.release) }) }

// A probe of one run can take seconds (a Herdr probe is bounded at 5s), so it
// runs with the store lock released: while it is held for key A, a Reserve of
// another key from another launcher answers at once.
func TestReserve_UnrelatedKeyAnswersWhileAnotherKeysProbeIsBlocked(t *testing.T) {
	cases := []struct {
		name      string
		backend   string
		confirmed bool
		block     func(s *Seams, g *gate)
	}{
		{"reserver probe", BackendTmux, false, func(s *Seams, g *gate) {
			s.Process = func(int) (string, bool) { g.wait(); return "", false }
		}},
		{"Herdr Core get", BackendHerdr, true, func(s *Seams, g *gate) {
			s.Terminal = func(context.Context, string) (herdr.Terminal, herdr.Result) {
				g.wait()
				return herdr.Terminal{}, herdr.Unreachable
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGate()
			s, dir := newTestStore(t, world{reserverStart: testStart, procs: 1}.seams())
			a := testKey()
			setupRecord(t, s, a, tc.backend, tc.confirmed)
			// Block only after the setup: Confirm of a Herdr run reads Core too.
			tc.block(&s.seams, g)

			var wg sync.WaitGroup
			// Runs before the temp dir is removed: release the probe, then wait for
			// every call of this test to finish.
			t.Cleanup(func() { g.open(); wg.Wait() })
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = s.Lookup(context.Background(), a)
			}()
			select {
			case <-g.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the probe of key A never ran")
			}

			b := Key{Repo: "owner/other", Issue: 7, Workflow: WorkflowRefine}
			type outcome struct {
				res Result
				err error
			}
			done := make(chan outcome, 1)
			l := liveLaunch(t, otherLaunchID)
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := New(dir, Options{}).Reserve(context.Background(), b, l)
				done <- outcome{res, err}
			}()
			select {
			case o := <-done:
				if o.err != nil || o.res.State != Fresh {
					t.Fatalf("Reserve of key B = %v (%q), %v; want fresh", o.res.State, o.res.Reason, o.err)
				}
			case <-time.After(time.Second):
				t.Fatal("Reserve of key B waited on key A's probe for over a second")
			}
		})
	}
}

// The lock is released while a probe runs, so another launcher can replace the
// record meanwhile. The verdict was reached about the old record, so the apply
// step must not act on the new one: here the old run is proven exited, which
// would delete (or, for Reserve, overwrite) the replacement. It is kept
// byte-identical and the call is Unknown.
func TestLookupAndReserve_RecordReplacedDuringTheProbeIsKeptAndUnknown(t *testing.T) {
	replacements := []struct {
		name     string
		launchID string
	}{
		{"by another launch", otherLaunchID},
		// Only the generation tells this one apart from the record that was probed.
		{"by the same launch ID with a new generation", testLaunchID},
	}
	for _, op := range []string{"Lookup", "Reserve"} {
		for _, rep := range replacements {
			t.Run(op+", "+rep.name, func(t *testing.T) {
				k := testKey()
				// A dead reserver and no window of this run: the probed record exits.
				seams := world{named: named(testSession, "41-refine")}.seams()
				var (
					dir, path, gen string
					replaced       fileState
					replaceErr     error
					once           sync.Once
				)
				probe := seams.Process
				seams.Process = func(pid int) (string, bool) {
					once.Do(func() {
						other := New(dir, Options{})
						if replaceErr = other.Release(k, testLaunchID, gen); replaceErr != nil {
							return
						}
						l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: rep.launchID}
						res, err := other.Reserve(context.Background(), k, l)
						if err != nil || res.State != Fresh {
							replaceErr = fmt.Errorf("replacing Reserve = %v, %v", res.State, err)
							return
						}
						agePath(t, path)
						replaced = snapshot(t, path)
					})
					return probe(pid)
				}
				s, d := newTestStore(t, seams)
				dir, path = d, recordPath(t, d, k)
				gen = setupRecord(t, s, k, BackendTmux, false)

				var res Result
				var err error
				if op == "Lookup" {
					res, err = s.Lookup(context.Background(), k)
				} else {
					res, err = s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: otherLaunchID})
				}
				if replaceErr != nil {
					t.Fatalf("replacing the record during the probe: %v", replaceErr)
				}
				if err != nil || res.State != Unknown {
					t.Fatalf("%s = %v (%q), %v; want unknown", op, res.State, res.Reason, err)
				}
				if res.Reason != "the run's record changed while it was being checked" {
					t.Errorf("reason = %q; want the fixed record-changed reason", res.Reason)
				}
				if res.Record.Generation != "" {
					t.Errorf("an unknown result carries a generation")
				}
				assertUnchanged(t, path, replaced)
			})
		}
	}
}

// probeCase is a verdict reached on a record, with the one probe it is reached
// through wrapped so a test can act while that probe runs (the store lock is
// released then). The hook runs synchronously on the probing goroutine, so there
// is no blocked seam to release.
type probeCase struct {
	name      string
	confirmed bool
	w         world
	want      State // the verdict when nothing interferes
	wrap      func(s *Seams, during func())
}

func duringProcess(s *Seams, during func()) {
	probe := s.Process
	s.Process = func(pid int) (string, bool) { during(); return probe(pid) }
}

func duringLaunchProcesses(s *Seams, during func()) {
	probe := s.LaunchProcesses
	s.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		during()
		return probe(ctx, rt, container, id)
	}
}

// nonExitedCases are verdicts that keep the record: Starting and Active.
func nonExitedCases() []probeCase {
	return []probeCase{
		{"starting, live reserver", false, world{reserverStart: testStart}, Starting, duringProcess},
		{"active on tmux", true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, procs: 1}, Active, duringLaunchProcesses},
	}
}

func lookupOrReserve(s *Store, op string, k Key) (Result, error) {
	if op == "Lookup" {
		return s.Lookup(context.Background(), k)
	}
	return s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: otherLaunchID})
}

func assertChangedUnknown(t *testing.T, op string, res Result, err error) {
	t.Helper()
	if err != nil || res.State != Unknown {
		t.Fatalf("%s = %v (%q), %v; want unknown", op, res.State, res.Reason, err)
	}
	if res.Reason != "the run's record changed while it was being checked" {
		t.Errorf("reason = %q; want the fixed record-changed reason", res.Reason)
	}
	if res.Record.LaunchID != "" || res.Record.Generation != "" {
		t.Errorf("a changed-record result carries a record: %+v", res.Record)
	}
}

// The re-check under the lock is for every verdict, not only the one that
// deletes. A run judged Starting or Active whose record another launcher
// replaced meanwhile must not be reported as the old run: the replacement is
// kept byte-identical and the call is Unknown, never the old verdict.
func TestLookupAndReserve_RecordReplacedDuringTheProbeIsUnknownForEveryVerdict(t *testing.T) {
	replacements := []struct {
		name     string
		launchID string
	}{
		{"by another launch", otherLaunchID},
		// Only the generation tells this one apart from the record that was probed.
		{"by the same launch ID with a new generation", testLaunchID},
	}
	for _, tc := range nonExitedCases() {
		t.Run(tc.name+", control", func(t *testing.T) {
			s, _ := newTestStore(t, tc.w.seams())
			k := testKey()
			setupRecord(t, s, k, BackendTmux, tc.confirmed)
			if res, err := s.Lookup(context.Background(), k); err != nil || res.State != tc.want {
				t.Fatalf("uninterfered Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
			}
		})
		for _, op := range []string{"Lookup", "Reserve"} {
			for _, rep := range replacements {
				t.Run(tc.name+", "+op+", "+rep.name, func(t *testing.T) {
					k := testKey()
					seams := tc.w.seams()
					var (
						dir, path  string
						replaced   fileState
						replaceErr error
						once       sync.Once
					)
					tc.wrap(&seams, func() {
						once.Do(func() {
							if replaceErr = os.Remove(path); replaceErr != nil {
								return
							}
							l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: rep.launchID}
							res, err := New(dir, Options{}).Reserve(context.Background(), k, l)
							if err != nil || res.State != Fresh {
								replaceErr = fmt.Errorf("replacing Reserve = %v, %v", res.State, err)
								return
							}
							agePath(t, path)
							replaced = snapshot(t, path)
						})
					})
					s, d := newTestStore(t, seams)
					dir, path = d, recordPath(t, d, k)
					setupRecord(t, s, k, BackendTmux, tc.confirmed)

					res, err := lookupOrReserve(s, op, k)

					if replaceErr != nil {
						t.Fatalf("replacing the record during the probe: %v", replaceErr)
					}
					assertChangedUnknown(t, op, res, err)
					assertUnchanged(t, path, replaced)
				})
			}
		}
	}
}

// A record that disappears while its probe runs (another process released or
// removed it) is gone, not the old run: whatever the verdict, the call is
// Unknown, nothing is written (no record is resurrected) and Reserve does not
// hand out a Fresh reservation on the strength of a stale snapshot.
func TestLookupAndReserve_RecordRemovedDuringTheProbeIsUnknownAndNothingIsWritten(t *testing.T) {
	cases := append(nonExitedCases(),
		// The one verdict that would otherwise delete and, for Reserve, write.
		probeCase{"exited, dead reserver", false, world{named: named(testSession, "41-refine")}, Exited, duringProcess})
	for _, tc := range cases {
		for _, op := range []string{"Lookup", "Reserve"} {
			t.Run(tc.name+", "+op, func(t *testing.T) {
				k := testKey()
				seams := tc.w.seams()
				var (
					path      string
					removeErr error
					once      sync.Once
				)
				tc.wrap(&seams, func() { once.Do(func() { removeErr = os.Remove(path) }) })
				s, dir := newTestStore(t, seams)
				path = recordPath(t, dir, k)
				setupRecord(t, s, k, BackendTmux, tc.confirmed)

				res, err := lookupOrReserve(s, op, k)

				if removeErr != nil {
					t.Fatalf("removing the record during the probe: %v", removeErr)
				}
				assertChangedUnknown(t, op, res, err)
				if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("a record exists after the removed one was checked: %v", statErr)
				}
			})
		}
	}
}

var (
	containerPlacement = Placement{Address: testAddress, Container: testContainer, Runtime: testRuntime}
	hostPlacement      = Placement{Address: testAddress}
)

// herdrRun reserves testKey() on Herdr and confirms placement while Core and the
// host answer confirmAs, then hands the store to the probes of check: the world a
// later Lookup sees. It returns the store and its directory.
func herdrRun(t *testing.T, confirmAs, check world, placement Placement) (*Store, string) {
	t.Helper()
	s, dir := newTestStore(t, confirmAs.seams())
	k := testKey()
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}
	gen := mustReserve(t, s, k, l).Record.Generation
	if err := s.Confirm(k, testLaunchID, gen, placement); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	s.seams = check.seams().withDefaults()
	return s, dir
}

// countCoreGets wraps the store's Terminal seam and returns the call counter.
func countCoreGets(s *Store) *int {
	calls := 0
	get := s.seams.Terminal
	s.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
		calls++
		return get(ctx, target)
	}
	return &calls
}

// assertFixedReason fails when a reason is empty or echoes a probed or recorded
// value (reasons are fixed strings).
func assertFixedReason(t *testing.T, reason string) {
	t.Helper()
	if reason == "" {
		t.Error("the result has no reason")
	}
	for _, leaked := range []string{testBootID, testInstance, testTermStart, testLaunchID, otherLaunchID, testAddress, "42-refine", string(os.PathSeparator)} {
		if strings.Contains(reason, leaked) {
			t.Errorf("reason %q echoes %q", reason, leaked)
		}
	}
}

// A schema 3 Herdr run is Active, and verified, only when Core's terminal (address,
// name, created_ms, pid, state live), the terminal process's start, the derived Core
// instance and a process carrying the launch ID all match what Confirm recorded.
// Exited needs the terminal proven gone or replaced and every process of the launch
// proven gone; anything else, an unreadable probe included, is Unknown and keeps the
// record byte-identical. One Core get per classification, for Lookup and Reserve.
func TestLookup_VerifiedHerdrEvidenceMatrix(t *testing.T) {
	with := func(f func(*world)) world {
		w := healthyWorld()
		f(&w)
		return w
	}
	hostWith := func(f func(*world)) world {
		return with(func(w *world) { w.envCarries = true; f(w) })
	}
	otherInstance := "778:8000@" + testBootID
	// finished is a run whose program ended and whose terminal Core still lists
	// (#2028): the recorded host process and the launch processes are gone, then f
	// perturbs one piece of that proof.
	finished := func(f func(*world)) world {
		return with(func(w *world) {
			w.term.State, w.envGone, w.procs = "finished", true, 0
			f(w)
		})
	}
	reusedPID := func(w *world) { w.envGone, w.host.Start = false, "9001@"+testBootID }
	cases := []struct {
		name  string
		host  bool // a host launch: no container, the launch ID is read from the terminal process
		check world
		want  State
		// wantVerdict is asserted explicitly, never derived from want.
		wantVerdict Verdict
	}{
		{"everything matches and a process carries the launch ID", false, healthyWorld(), Active, VerdictVerified},
		{"match, no process carries the launch ID", false, with(func(w *world) { w.procs = 0 }), Unknown, VerdictUnknown},
		{"match, some processes unreadable and none match", false, with(func(w *world) { w.procs = 0; w.procsErr = sandbox.ErrUnreadableProcesses }), Unknown, VerdictUnknown},
		{"match, process probe failed and the container is still listed", false, with(func(w *world) { w.procs = 0; w.procsErr = errUnreadable; w.running = []string{testContainer} }), Unknown, VerdictUnknown},
		{"Core unreachable, process alive", false, with(func(w *world) { w.core = herdr.Unreachable }), Unknown, VerdictUnknown},
		{"Core unreachable, no process", false, with(func(w *world) { w.core = herdr.Unreachable; w.procs = 0 }), Unknown, VerdictUnknown},
		{"terminal absent, no process", false, with(func(w *world) { w.core = herdr.Absent; w.procs = 0 }), Exited, VerdictExited},
		{"terminal absent, process alive", false, with(func(w *world) { w.core = herdr.Absent }), Unknown, VerdictUnknown},
		{"terminal absent, processes unreadable", false, with(func(w *world) { w.core = herdr.Absent; w.procs = 0; w.procsErr = sandbox.ErrUnreadableProcesses }), Unknown, VerdictUnknown},
		// A host or Core restart can hand the recorded address to another terminal.
		{"address reused by another terminal name, no process", false, with(func(w *world) { w.term.Name = "7-refine"; w.procs = 0 }), Exited, VerdictExited},
		{"address reused by another terminal name, process alive", false, with(func(w *world) { w.term.Name = "7-refine" }), Unknown, VerdictUnknown},
		{"address reused with another created_ms, no process", false, with(func(w *world) { w.term.CreatedMs++; w.procs = 0 }), Exited, VerdictExited},
		{"address reused with another created_ms, process alive", false, with(func(w *world) { w.term.CreatedMs++ }), Unknown, VerdictUnknown},
		// The Core instance (the terminal's parent) differs: a restarted Core, or a
		// reparented terminal. Same incarnation, so never Exited either.
		{"Core instance differs, process alive", false, with(func(w *world) { w.host.Instance = otherInstance }), Unknown, VerdictUnknown},
		{"Core instance differs, no process", false, with(func(w *world) { w.host.Instance = otherInstance; w.procs = 0 }), Unknown, VerdictUnknown},
		{"Core instance unreadable", false, with(func(w *world) { w.host.Instance = "" }), Unknown, VerdictUnknown},
		// A recycled pid alone neither verifies nor revokes.
		{"terminal pid reused: another start, process alive", false, with(func(w *world) { w.host.Start = "9001@" + testBootID }), Unknown, VerdictUnknown},
		{"terminal pid reused: another start, no process", false, with(func(w *world) { w.host.Start = "9000@ffff0000-0000-4000-8000-000000000000"; w.procs = 0 }), Unknown, VerdictUnknown},
		{"terminal process unreadable", false, with(func(w *world) { w.host = HostState{} }), Unknown, VerdictUnknown},
		{"terminal process gone while Core still lists it", false, with(func(w *world) { w.host = HostState{Gone: true} }), Unknown, VerdictUnknown},
		{"Core reports another pid", false, with(func(w *world) { w.term.Pid++ }), Unknown, VerdictUnknown},
		{"Core reports another address", false, with(func(w *world) { w.term.Address = "t9" }), Unknown, VerdictUnknown},
		{"same identity, Core state not live", false, with(func(w *world) { w.term.State = "exited" }), Unknown, VerdictUnknown},
		{"same identity, Core state empty", false, with(func(w *world) { w.term.State = "" }), Unknown, VerdictUnknown},
		// Host launches (no container): the launch ID is read from the recorded
		// terminal process, three-valued. Only "gone" proves an exit.
		{"host launch: the terminal process carries the launch ID", true, hostWith(func(*world) {}), Active, VerdictVerified},
		{"host launch: the environment cannot prove it (unreadable, capped or Darwin)", true, with(func(*world) {}), Unknown, VerdictUnknown},
		{"host launch: terminal absent and the recorded process gone (host restart, new boot)", true, with(func(w *world) { w.core = herdr.Absent; w.envGone = true }), Exited, VerdictExited},
		{"host launch: terminal absent, the recorded process still carries the launch ID", true, hostWith(func(w *world) { w.core = herdr.Absent }), Unknown, VerdictUnknown},
		{"host launch: terminal absent, the recorded process unreadable", true, with(func(w *world) { w.core = herdr.Absent }), Unknown, VerdictUnknown},
		{"host launch: address reused by another terminal, the recorded process gone", true, with(func(w *world) { w.term.Name = "7-refine"; w.envGone = true }), Exited, VerdictExited},
		{"host launch: address reused, the recorded process unreadable", true, with(func(w *world) { w.term.Name = "7-refine" }), Unknown, VerdictUnknown},
		{"host launch: terminal pid reused, Core present", true, hostWith(func(w *world) { w.host.Start = "9001@" + testBootID }), Unknown, VerdictUnknown},
		// The real reader reports a gone or reparented terminal process with no Core
		// instance, so "another incarnation of the address" is decided from Core's own
		// name and created_ms alone, never from the host read.
		{"address reused by another name, terminal process gone, no process", false, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{Gone: true}; w.procs = 0 }), Exited, VerdictExited},
		{"address reused with another created_ms, terminal process gone, no process", false, with(func(w *world) { w.term.CreatedMs++; w.host = HostState{Gone: true}; w.procs = 0 }), Exited, VerdictExited},
		{"address reused by another name, terminal process reparented (empty instance), no process", false, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{}; w.procs = 0 }), Exited, VerdictExited},
		{"address reused by another name, terminal process gone, a process still carries the launch ID", false, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{Gone: true} }), Unknown, VerdictUnknown},
		{"same name and created_ms, terminal process gone, no process", false, with(func(w *world) { w.host = HostState{Gone: true}; w.procs = 0 }), Unknown, VerdictUnknown},
		{"same name and created_ms, empty instance, no process", false, with(func(w *world) { w.host = HostState{}; w.procs = 0 }), Unknown, VerdictUnknown},
		{"host launch: address reused by another name, terminal process gone, the environment proves it", true, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{Gone: true}; w.envGone = true }), Exited, VerdictExited},
		{"host launch: address reused by another name, empty instance, the environment proves it gone", true, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{}; w.envGone = true }), Exited, VerdictExited},
		{"host launch: address reused by another name, terminal process gone, the environment unproven", true, with(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{Gone: true} }), Unknown, VerdictUnknown},
		{"host launch: address reused by another name, the recorded process still carries the launch ID", true, hostWith(func(w *world) { w.term.Name = "7-refine"; w.host = HostState{Gone: true} }), Unknown, VerdictUnknown},
		{"host launch: same name and created_ms, terminal process gone, the environment proves it", true, with(func(w *world) { w.envGone = true }), Unknown, VerdictUnknown},
		// A retained finished terminal (#2028): the state alone proves nothing, the
		// recorded host process and every launch process must be proven gone.
		{"finished terminal, host process and launch processes gone", false, finished(func(*world) {}), Exited, VerdictExited},
		{"finished terminal, a process still carries the launch ID", false, finished(func(w *world) { w.procs = 1 }), Unknown, VerdictUnknown},
		{"finished terminal, launch processes unreadable", false, finished(func(w *world) { w.procsErr = sandbox.ErrUnreadableProcesses }), Unknown, VerdictUnknown},
		{"finished terminal, process probe failed and the container is still listed", false, finished(func(w *world) { w.procsErr = errUnreadable; w.running = []string{testContainer} }), Unknown, VerdictUnknown},
		{"finished terminal, host process alive", false, finished(func(w *world) { w.envGone = false }), Unknown, VerdictUnknown},
		{"finished terminal, host process unreadable", false, finished(func(w *world) { w.envGone, w.host = false, HostState{} }), Unknown, VerdictUnknown},
		{"finished terminal, host pid reused", false, finished(reusedPID), Unknown, VerdictUnknown},
		{"live terminal, everything gone", false, finished(func(w *world) { w.term.State = "live" }), Unknown, VerdictUnknown},
		{"lost terminal, everything gone", false, finished(func(w *world) { w.term.State = "lost" }), Unknown, VerdictUnknown},
		{"host launch: finished terminal, the recorded process proven gone", true, finished(func(*world) {}), Exited, VerdictExited},
		{"host launch: finished terminal, the recorded process alive", true, finished(func(w *world) { w.envGone, w.envCarries = false, true }), Unknown, VerdictUnknown},
		{"host launch: finished terminal, the recorded process unreadable", true, finished(func(w *world) { w.envGone, w.host = false, HostState{} }), Unknown, VerdictUnknown},
		{"host launch: finished terminal, the recorded pid reused", true, finished(reusedPID), Unknown, VerdictUnknown},
		{"host launch: live terminal, everything gone", true, finished(func(w *world) { w.term.State = "live" }), Unknown, VerdictUnknown},
		{"host launch: lost terminal, everything gone", true, finished(func(w *world) { w.term.State = "lost" }), Unknown, VerdictUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			placement := containerPlacement
			if tc.host {
				placement = hostPlacement
			}
			s, dir := herdrRun(t, healthyWorld(), tc.check, placement)
			k := testKey()
			path := recordPath(t, dir, k)
			before := snapshot(t, path)
			if rec, err := decodeRecord(before.data); err != nil || rec.TerminalPid != testTermPid || rec.TerminalStart != testTermStart || rec.CoreInstance != testInstance || rec.TerminalCreatedMs != testCreatedMs {
				t.Fatalf("the confirmed record lacks the evidence the matrix verifies against: %+v, %v", rec, err)
			}
			gets := countCoreGets(s)

			res, err := s.Lookup(context.Background(), k)

			if err != nil || res.State != tc.want || res.Verdict != tc.wantVerdict {
				t.Fatalf("Lookup = %v/%v (%q), %v; want %v/%v", res.State, res.Verdict, res.Reason, err, tc.want, tc.wantVerdict)
			}
			assertFixedReason(t, res.Reason)
			if *gets != 1 {
				t.Errorf("Lookup made %d Core gets; want exactly 1", *gets)
			}
			if tc.want == Exited {
				if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("a proven-exited run's record was not deleted: %v", statErr)
				}
				return
			}
			assertUnchanged(t, path, before)
			// A run that is not proven gone is never replaced: Reserve reports the same
			// classification, launches nothing and writes nothing.
			*gets = 0
			again, err := s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID})
			if err != nil || again.State != tc.want || again.State == Fresh || again.Verdict != tc.wantVerdict {
				t.Errorf("Reserve = %v/%v, %v; want %v/%v and no new reservation", again.State, again.Verdict, err, tc.want, tc.wantVerdict)
			}
			if *gets != 1 {
				t.Errorf("Reserve made %d Core gets; want exactly 1", *gets)
			}
			assertUnchanged(t, path, before)
		})
	}
}

// FinishedUnproven is how cenci run picks the recovery line that names
// `herdr-core rm` (#2028): true only for an Unknown about the run's own finished
// terminal, never for another terminal or any other unknown.
func TestResult_FinishedUnprovenOnlyForTheRunsOwnFinishedTerminal(t *testing.T) {
	const (
		unprovenExit = "the run's Herdr terminal finished but its exit cannot be proven"
		procsRemain  = "the terminal finished but launch processes may remain"
	)
	finished := modified(healthyWorld(), func(w *world) { w.term.State = "finished" })
	gone := func(w *world) { w.term.State, w.envGone, w.procs = "finished", true, 0 }
	cases := []struct {
		name  string
		atRun world // what Confirm sees; the zero world records no evidence
		check world
		want  string // the reason of a true result; "" for a false one
	}{
		{"finished, host process alive", healthyWorld(), finished, unprovenExit},
		{"finished, another pid", healthyWorld(), modified(healthyWorld(), func(w *world) { gone(w); w.term.Pid++ }), unprovenExit},
		{"finished, no recorded evidence", world{}, finished, unprovenExit},
		{"finished, launch processes remain", healthyWorld(), modified(healthyWorld(), func(w *world) { gone(w); w.procs = 1 }), procsRemain},
		{"finished, no recorded evidence, another name", world{}, modified(finished, func(w *world) { w.term.Name = "7-refine" }), ""},
		{"finished, another name, processes alive", healthyWorld(), modified(finished, func(w *world) { w.term.Name = "7-refine" }), ""},
		{"finished, another created_ms, processes alive", healthyWorld(), modified(finished, func(w *world) { w.term.CreatedMs++ }), ""},
		{"finished and proven exited", healthyWorld(), modified(healthyWorld(), gone), ""},
		{"live terminal, no process", healthyWorld(), modified(healthyWorld(), func(w *world) { w.procs = 0 }), ""},
		{"Core unreachable", healthyWorld(), modified(finished, func(w *world) { w.core = herdr.Unreachable }), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := herdrRun(t, tc.atRun, tc.check, containerPlacement)

			res, err := s.Lookup(context.Background(), testKey())

			if err != nil || res.FinishedUnproven() != (tc.want != "") {
				t.Fatalf("Lookup = %v (%q), %v; FinishedUnproven = %v, want %v", res.State, res.Reason, err, res.FinishedUnproven(), tc.want != "")
			}
			if tc.want != "" && (res.State != Unknown || res.Reason != tc.want) {
				t.Errorf("Lookup = %v (%q); want unknown (%q)", res.State, res.Reason, tc.want)
			}
		})
	}
}

// KeptShell and EndedListed are how a close tells a kept shell, and an ended run
// whose terminal Core still lists, from every other verdict (#1744).
func TestResult_KeptShellAndEndedListed(t *testing.T) {
	finished := finishedWorld()
	cases := []struct {
		name              string
		atRun             world // what Confirm sees; the zero world records no evidence
		check             world
		keptShell, listed bool
	}{
		{"matching terminal, no launch process", healthyWorld(), modified(healthyWorld(), func(w *world) { w.procs = 0 }), true, false},
		{"live terminal, another pid", healthyWorld(), modified(healthyWorld(), func(w *world) { w.term.Pid++ }), true, false},
		{"live terminal with no pid", healthyWorld(), modified(healthyWorld(), func(w *world) { w.term.Pid = 0 }), false, false},
		{"live terminal, another address and pid", healthyWorld(), modified(healthyWorld(), func(w *world) { w.term.Address, w.term.Pid = "t9", w.term.Pid+1 }), false, false},
		{"another terminal name, processes alive", healthyWorld(), modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine"; w.term.Pid++ }), false, false},
		{"no recorded evidence", world{}, healthyWorld(), false, false},
		{"recorded process start changed", healthyWorld(), modified(healthyWorld(), func(w *world) { w.host.Start = "9001@" + testBootID }), false, false},
		{"verified", healthyWorld(), healthyWorld(), false, false},
		{"finished and proven exited", healthyWorld(), finished, false, true},
		{"gone and proven exited", healthyWorld(), modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 }), false, false},
		{"finished, processes alive", healthyWorld(), modified(finished, func(w *world) { w.procs = 1 }), false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := herdrRun(t, tc.atRun, tc.check, containerPlacement)

			res, err := s.Lookup(context.Background(), testKey())

			if err != nil || res.KeptShell() != tc.keptShell || res.EndedListed() != tc.listed {
				t.Fatalf("Lookup = %v (%q), %v; KeptShell, EndedListed = %v, %v; want %v, %v",
					res.State, res.Reason, err, res.KeptShell(), res.EndedListed(), tc.keptShell, tc.listed)
			}
		})
	}
}

// confirmCase is a reservation whose record moves on while its Process probe
// runs: interfere acts through a second store, as another cenci run would.
type confirmCase struct {
	name      string
	w         world
	want      State // the verdict when nothing interferes
	mint      func() (string, error)
	setup     func(t *testing.T, s *Store, dir string, k Key) (gen string)
	interfere func(t *testing.T, other *Store, path string, k Key, gen string) error
}

var testPlacement = Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}

func tmuxLaunch(id string) Launch {
	return Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: id}
}

func reservedTmux(t *testing.T, s *Store, _ string, k Key) string {
	return setupRecord(t, s, k, BackendTmux, false)
}

func confirmOwn(t *testing.T, other *Store, _ string, k Key, gen string) error {
	return other.Confirm(k, testLaunchID, gen, testPlacement)
}

// reReserveAndConfirm releases the reservation and confirms a new one for id
// (a new generation, unless the case fixes the mint).
func reReserveAndConfirm(id string) func(*testing.T, *Store, string, Key, string) error {
	return func(t *testing.T, other *Store, _ string, k Key, gen string) error {
		if err := other.Release(k, testLaunchID, gen); err != nil {
			return err
		}
		res, err := other.Reserve(context.Background(), k, tmuxLaunch(id))
		if err != nil || res.State != Fresh {
			return fmt.Errorf("re-Reserve = %v, %v", res.State, err)
		}
		return other.Confirm(k, id, res.Record.Generation, testPlacement)
	}
}

// interfered is what one Lookup or Reserve returned while tc's interference ran
// inside its probe, with the record file as the interference left it.
type interfered struct {
	res       Result
	err       error
	path      string
	confirmed fileState
}

func runInterfered(t *testing.T, op string, tc confirmCase) interfered {
	t.Helper()
	k := testKey()
	seams := tc.w.seams()
	if tc.mint != nil {
		seams.NewGeneration = tc.mint
	}
	var (
		out     interfered
		dir     string
		gen     string
		hookErr error
		ran     bool
		once    sync.Once
	)
	duringProcess(&seams, func() {
		once.Do(func() {
			ran = true
			if hookErr = tc.interfere(t, New(dir, Options{Seams: Seams{NewGeneration: tc.mint}}), out.path, k, gen); hookErr == nil {
				agePath(t, out.path)
				out.confirmed = snapshot(t, out.path)
			}
		})
	})
	s, d := newTestStore(t, seams)
	dir, out.path = d, recordPath(t, d, k)
	gen = tc.setup(t, s, dir, k)

	out.res, out.err = lookupOrReserve(s, op, k)

	if !ran || hookErr != nil {
		t.Fatalf("interfering during the probe: ran %v, %v", ran, hookErr)
	}
	return out
}

// A reservation its own launch confirms while a caller probes it is the winning
// launch making progress, not a replacement: the caller keeps the Starting
// verdict it reached on the reservation, and nothing is written, so a Reserve
// never lays its own reservation over the confirmed record.
func TestLookupAndReserve_ReservationConfirmedByItsOwnLaunchDuringTheProbeStaysStarting(t *testing.T) {
	tc := confirmCase{"live reserver", world{reserverStart: testStart}, Starting, nil, reservedTmux, confirmOwn}
	t.Run("control", func(t *testing.T) {
		s, _ := newTestStore(t, tc.w.seams())
		tc.setup(t, s, "", testKey())
		if res, err := s.Lookup(context.Background(), testKey()); err != nil || res.State != Starting {
			t.Fatalf("uninterfered Lookup = %v (%q), %v; want starting", res.State, res.Reason, err)
		}
	})
	for _, op := range []string{"Lookup", "Reserve"} {
		t.Run(op, func(t *testing.T) {
			got := runInterfered(t, op, tc)
			rec := got.res.Record
			if got.err != nil || got.res.State != Starting {
				t.Fatalf("%s = %v (%q), %v; want starting", op, got.res.State, got.res.Reason, got.err)
			}
			// The snapshot's reservation, not the re-read confirmed record.
			if rec.LaunchID != testLaunchID || rec.Generation != "" || rec.Status != StatusReserved ||
				rec.WindowID != "" || rec.PaneID != "" || rec.Address != "" {
				t.Errorf("record = %+v; want the reserved record, launch ID set, generation and placement empty", rec)
			}
			assertUnchanged(t, got.path, got.confirmed)
		})
	}
}

// A run whose Confirm could not read its evidence is confirmed with every evidence
// field empty and is never verified: a matching Core terminal is Unknown, never
// Active. Such a run is Exited only when its container proves the launch dead; a
// host launch with empty evidence has nothing to read and can never prove an exit.
func TestLookup_RunWithoutEvidenceIsNeverVerifiedAndAHostLaunchNeverExits(t *testing.T) {
	noEvidence := world{} // Core unreachable at Confirm
	cases := []struct {
		name      string
		placement Placement
		check     world
		want      State
	}{
		{"container launch, Core matches and a process carries the ID", containerPlacement, healthyWorld(), Unknown},
		{"container launch, terminal absent, no process", containerPlacement, modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 }), Exited},
		{"container launch, terminal absent, process alive", containerPlacement, modified(healthyWorld(), func(w *world) { w.core = herdr.Absent }), Unknown},
		{"container launch, address reused by another terminal, no process", containerPlacement, modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine"; w.procs = 0 }), Unknown},
		// Amendment: empty evidence on a host launch can never prove an exit, even
		// with Core Absent and an environment reader that says the process is gone.
		{"host launch, terminal absent, environment reader says gone", hostPlacement, modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.envGone = true }), Unknown},
		{"host launch, terminal absent, environment unreadable", hostPlacement, modified(healthyWorld(), func(w *world) { w.core = herdr.Absent }), Unknown},
		{"host launch, Core matches, environment carries the ID", hostPlacement, modified(healthyWorld(), func(w *world) { w.envCarries = true }), Unknown},
		// #2028: a finished terminal proves nothing for a run with no evidence.
		{"container launch, finished terminal, no process", containerPlacement, modified(healthyWorld(), func(w *world) { w.term.State, w.envGone, w.procs = "finished", true, 0 }), Unknown},
		{"host launch, finished terminal, environment reader says gone", hostPlacement, modified(healthyWorld(), func(w *world) { w.term.State, w.envGone = "finished", true }), Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := herdrRun(t, noEvidence, tc.check, tc.placement)
			k := testKey()
			path := recordPath(t, dir, k)
			before := snapshot(t, path)
			raw := readRecordKeys(t, path)
			if raw["terminalPid"] != float64(0) || raw["terminalStart"] != "" || raw["terminalCreatedMs"] != float64(0) || raw["coreInstance"] != "" || raw["status"] != StatusConfirmed {
				t.Fatalf("a run confirmed without evidence carries some: %v", raw)
			}
			envCalls := 0
			read := s.seams.LaunchEnv
			s.seams.LaunchEnv = func(pid int, start, id string) (bool, bool) {
				envCalls++
				return read(pid, start, id)
			}

			res, err := s.Lookup(context.Background(), k)

			if err != nil || res.State != tc.want || res.Verdict == VerdictVerified {
				t.Fatalf("Lookup = %v/%v (%q), %v; want %v and never verified", res.State, res.Verdict, res.Reason, err, tc.want)
			}
			assertFixedReason(t, res.Reason)
			if tc.check.term.State == "finished" && res.Reason != "the run's Herdr terminal finished but its exit cannot be proven" {
				t.Errorf("reason = %q; want the unproven finished terminal's own", res.Reason)
			}
			if tc.placement.Container == "" && envCalls != 0 {
				t.Errorf("the environment of a host launch with no recorded process was read %d times", envCalls)
			}
			if tc.want == Exited {
				if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("a proven-exited run's record was not deleted: %v", statErr)
				}
				return
			}
			assertUnchanged(t, path, before)
		})
	}
}

func modified(w world, f func(*world)) world {
	f(&w)
	return w
}

// Legacy (schema 1 and 2) Herdr records keep the address probe rule: a resolving
// address with a process is Active (never verified), and they leave the store only
// through a proven exit. A schema 2 record is classified exactly like schema 1.
func TestLookup_LegacyHerdrRecordsKeepTheAddressProbeRule(t *testing.T) {
	cases := []struct {
		name string
		w    world
		want State
	}{
		{"active", world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1}, Active},
		// #1778: an app tab turns on Core's keep, so after the agent is lost the same
		// address stays live as a host shell. It carries no container launch-ID
		// process, so it is Unknown (never Active) until the tab is closed.
		{"address present, no process (a kept shell after the agent exited)", world{herdr: map[string]herdr.Result{testAddress: herdr.Present}}, Unknown},
		{"address absent, no process", world{herdr: map[string]herdr.Result{testAddress: herdr.Absent}}, Exited},
		{"address absent, process alive", world{herdr: map[string]herdr.Result{testAddress: herdr.Absent}, procs: 1}, Unknown},
		{"unreachable, process alive", world{procs: 1}, Unknown},
	}
	for _, schema := range []int{1, 2} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("schema %d, %s", schema, tc.name), func(t *testing.T) {
				s, dir := newTestStore(t, tc.w.seams())
				k := testKey()
				path := writeRecordFile(t, dir, k, legacyRecordJSONSchema(t, schema, k, BackendHerdr, true))
				before := snapshot(t, path)
				gets := countCoreGets(s)

				res, err := s.Lookup(context.Background(), k)

				if err != nil || res.State != tc.want {
					t.Fatalf("Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
				}
				wantVerdict := VerdictUnknown
				if tc.want == Exited {
					wantVerdict = VerdictExited
				}
				if res.Verdict != wantVerdict {
					t.Errorf("verdict = %v; want %v (a legacy run is never verified)", res.Verdict, wantVerdict)
				}
				if *gets != 0 {
					t.Errorf("a legacy record was judged through the schema 3 Core read %d times", *gets)
				}
				if tc.want == Exited {
					if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
						t.Errorf("a proven-exited legacy record was not deleted: %v", statErr)
					}
					return
				}
				assertUnchanged(t, path, before)
			})
		}
	}
}

// Only the exact move the fix exempts keeps its verdict: a same-run reserved to
// confirmed move whose verdict was Starting. Every other change the probe sees
// is still Unknown with the record kept byte-identical, including the verdicts
// the exemption must not cover and each identity term of its guard.
func TestLookupAndReserve_RecordConfirmedDuringTheProbeIsKeptAndUnknownUnlessTheLiveReservationIsStarting(t *testing.T) {
	live := world{reserverStart: testStart}
	fixedGen := func() (string, error) { return testGeneration, nil }
	cases := []confirmCase{
		{"dead reserver, exited", world{named: named(testSession, "41-refine")}, Exited, nil, reservedTmux, confirmOwn},
		{"dead reserver with its own window, unknown", world{named: named(testSession, "42-refine")}, Unknown, nil, reservedTmux, confirmOwn},
		{"same launch ID, new generation", live, Starting, nil, reservedTmux, reReserveAndConfirm(testLaunchID)},
		{"another launch ID, same generation", live, Starting, fixedGen, reservedTmux, reReserveAndConfirm(otherLaunchID)},
		{"schema 1 record", live, Starting, nil,
			func(t *testing.T, _ *Store, dir string, k Key) string {
				writeRecordFile(t, dir, k, legacyRecordJSON(t, k, BackendTmux, false))
				return ""
			},
			func(t *testing.T, _ *Store, path string, k Key, _ string) error {
				return os.WriteFile(path, legacyRecordJSON(t, k, BackendTmux, true), 0o600)
			}},
		// Schema 2 is legacy since #1799. Its fixture carries the same generation
		// reserved and confirmed, so only the guard's schema term refuses it.
		{"schema 2 record", live, Starting, nil,
			func(t *testing.T, _ *Store, dir string, k Key) string {
				writeRecordFile(t, dir, k, legacyRecordJSONSchema(t, 2, k, BackendTmux, false))
				return ""
			},
			func(t *testing.T, _ *Store, path string, k Key, _ string) error {
				return os.WriteFile(path, legacyRecordJSONSchema(t, 2, k, BackendTmux, true), 0o600)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name+", control", func(t *testing.T) {
			s, dir := newTestStore(t, tc.w.seams())
			tc.setup(t, s, dir, testKey())
			if res, err := s.Lookup(context.Background(), testKey()); err != nil || res.State != tc.want {
				t.Fatalf("uninterfered Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
			}
		})
		for _, op := range []string{"Lookup", "Reserve"} {
			t.Run(tc.name+", "+op, func(t *testing.T) {
				got := runInterfered(t, op, tc)
				assertChangedUnknown(t, op, got.res, got.err)
				assertUnchanged(t, got.path, got.confirmed)
			})
		}
	}
}

func TestLookup_SpentContextIsUnknown(t *testing.T) {
	w := world{panesErr: fmt.Errorf("%w", tmux.ErrWindowGone)}
	s, _ := newTestStore(t, w.seams())
	k := testKey()
	setupRecord(t, s, k, BackendTmux, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := s.Lookup(ctx, k); err != nil || res.State != Unknown {
		t.Fatalf("Lookup with a spent context = %v, %v; want unknown", res.State, err)
	}
}

// ---- LookupLaunch (#1834): the read-only lookup of an Active run by launch ID ----

const (
	thirdLaunchID   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	exitedContainer = "claude-cenci-exited"
	herdrContainer  = "codex-cenci-herdr"
	herdrRuntime    = "podman"
	herdrAddress    = "t3c3"
	// reasonRecordChanged is the fixed reason for a record that changed or
	// vanished while it was being probed (the same text Lookup reports).
	reasonRecordChanged = "the run's record changed while it was being checked"
)

var (
	activeRunKey = Key{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowRefine}
	exitedRunKey = Key{Repo: "Owner/Repo", Issue: 43, Workflow: WorkflowRefine}
	herdrRunKey  = Key{Repo: "Owner/Other", Issue: 42, Workflow: WorkflowImplement}
)

// probeLog records every probe a store runs, so a test can name exactly which
// ones ran.
type probeLog struct{ calls []string }

func (l *probeLog) note(format string, args ...any) {
	l.calls = append(l.calls, fmt.Sprintf(format, args...))
}

func (l *probeLog) reset() { l.calls = nil }

// wrap counts every probe seam s sets; a nil seam stays nil.
func (l *probeLog) wrap(s Seams) Seams {
	if p := s.Process; p != nil {
		s.Process = func(pid int) (string, bool) { l.note("Process %d", pid); return p(pid) }
	}
	if p := s.WindowPanes; p != nil {
		s.WindowPanes = func(socket, window string) ([]tmux.PaneProc, error) {
			l.note("WindowPanes %s", window)
			return p(socket, window)
		}
	}
	if p := s.Panes; p != nil {
		s.Panes = func(socket string) ([]tmux.PaneInfo, error) { l.note("Panes"); return p(socket) }
	}
	if p := s.LaunchProcesses; p != nil {
		s.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
			l.note("LaunchProcesses %s", id)
			return p(ctx, rt, container, id)
		}
	}
	if p := s.RunningContainers; p != nil {
		s.RunningContainers = func(ctx context.Context, rt string) ([]string, error) {
			l.note("RunningContainers")
			return p(ctx, rt)
		}
	}
	if p := s.Herdr; p != nil {
		s.Herdr = func(ctx context.Context, target string) herdr.Result {
			l.note("Herdr %s", target)
			return p(ctx, target)
		}
	}
	if p := s.Terminal; p != nil {
		s.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
			l.note("Terminal %s", target)
			return p(ctx, target)
		}
	}
	if p := s.HostProcess; p != nil {
		s.HostProcess = func(pid int) HostState { l.note("HostProcess %d", pid); return p(pid) }
	}
	if p := s.LaunchEnv; p != nil {
		s.LaunchEnv = func(pid int, start, launchID string) (bool, bool) {
			l.note("LaunchEnv %d", pid)
			return p(pid, start, launchID)
		}
	}
	if p := s.HostLaunch; p != nil {
		s.HostLaunch = func(ctx context.Context, launchID, launcherStart string) HostScan {
			l.note("HostLaunch")
			return p(ctx, launchID, launcherStart)
		}
	}
	if p := s.Runtimes; p != nil {
		s.Runtimes = func() []string { l.note("Runtimes"); return p() }
	}
	return s
}

// sandboxes fakes the container half of a dead reservation: per runtime the
// successive running listings (the last repeats; a nil one fails) and per
// "runtime/container" the probe's answer. Probing anything else fails the test.
type sandboxes struct {
	listings map[string][][]string
	probes   map[string]probeAnswer
}

type probeAnswer struct {
	procs int
	err   error
}

func (f sandboxes) install(t *testing.T, s *Seams) {
	s.Runtimes = func() []string { return slices.Sorted(maps.Keys(f.listings)) }
	listed := map[string]int{}
	s.RunningContainers = func(_ context.Context, rt string) ([]string, error) {
		seq := f.listings[rt]
		if len(seq) == 0 {
			return nil, errUnreadable
		}
		names := seq[min(listed[rt], len(seq)-1)]
		listed[rt]++
		if names == nil {
			return nil, errUnreadable
		}
		return names, nil
	}
	s.LaunchProcesses = func(_ context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		a, ok := f.probes[rt+"/"+container]
		if !ok || id != testLaunchID {
			t.Errorf("unexpected probe of %s/%s", rt, container)
			return nil, errUnreadable
		}
		return make([]sandbox.ProcTarget, a.procs), a.err
	}
}

// A Herdr reservation whose launcher is gone, with its terminal name absent, is
// exited only when the host scan and every running sandbox container prove no
// process of the launch remains.
func TestLookup_DeadHerdrReservationNeedsEveryProcessProof(t *testing.T) {
	const other = "codex-cenci-repo"
	absent := map[string]herdr.Result{"42-refine": herdr.Absent}
	listing := func(names ...string) [][]string { return [][]string{names} }
	// boxes is one running container per runtime, each answering its probe.
	boxes := func(docker, podman probeAnswer) sandboxes {
		return sandboxes{
			listings: map[string][][]string{"docker": listing(testContainer), "podman": listing(other)},
			probes:   map[string]probeAnswer{"docker/" + testContainer: docker, "podman/" + other: podman},
		}
	}
	clean := probeAnswer{}
	found := probeAnswer{procs: 1}
	failed := probeAnswer{err: errUnreadable}
	cases := []struct {
		name  string
		herdr map[string]herdr.Result
		scan  HostScan
		boxes sandboxes
		// reason is the held reason; "" is an exit.
		reason string
		// scanned and listed say whether the host scan and the runtime list ran.
		scanned, listed bool
	}{
		{"the terminal name is present", map[string]herdr.Result{"42-refine": herdr.Present}, HostClear, boxes(clean, clean),
			"the reserving launcher died and a Herdr terminal of this run may exist", false, false},
		{"a host carrier", absent, HostCarries, boxes(clean, clean), reasonHeldCarrier, true, false},
		{"an unproven host scan", absent, HostUnproven, boxes(clean, clean), reasonHeldHostUnproven, true, false},
		{"an unreadable newer host process", absent, HostUnreadable, boxes(clean, clean), reasonHeldHostUnreadable, true, false},
		{"a hidden process table", absent, HostHidden, boxes(clean, clean), reasonHeldHostHidden, true, false},
		{"nothing anywhere", absent, HostClear, boxes(clean, clean), "", true, true},
		{"no runtime", absent, HostClear, sandboxes{}, "", true, true},
		{"a carrier on docker", absent, HostClear, boxes(found, clean), reasonHeldCarrier, true, true},
		{"a carrier on podman", absent, HostClear, boxes(clean, found), reasonHeldCarrier, true, true},
		{"a failed listing beside a working runtime", absent, HostClear, sandboxes{
			listings: map[string][][]string{"docker": listing(testContainer), "podman": {nil}},
			probes:   map[string]probeAnswer{"docker/" + testContainer: clean},
		}, reasonHeldUnlisted, true, true},
		{"a failed probe of a running container", absent, HostClear, boxes(failed, clean), reasonHeldSandboxUnreadable, true, true},
		{"unreadable processes and no match", absent, HostClear, boxes(probeAnswer{err: sandbox.ErrUnreadableProcesses}, clean), reasonHeldSandboxUnreadable, true, true},
		{"a container that stopped before its probe", absent, HostClear, sandboxes{
			listings: map[string][][]string{"docker": {{testContainer}, {}}},
			probes:   map[string]probeAnswer{"docker/" + testContainer: failed},
		}, "", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seams := world{herdr: tc.herdr, hostScan: scanning(tc.scan)}.seams()
			tc.boxes.install(t, &seams)
			s, dir, log := newCountingStore(t, seams)
			k := testKey()
			setupRecord(t, s, k, BackendHerdr, false)
			log.reset()

			res, err := s.Lookup(context.Background(), k)

			assertReserved(t, dir, k, res, err, tc.reason)
			if got := slices.Contains(log.calls, "HostLaunch"); got != tc.scanned {
				t.Errorf("host scan ran = %v, want %v (probes %v)", got, tc.scanned, log.calls)
			}
			if got := slices.Contains(log.calls, "Runtimes"); got != tc.listed {
				t.Errorf("runtimes listed = %v, want %v (probes %v)", got, tc.listed, log.calls)
			}
		})
	}
}

// assertReserved checks a verdict on testKey()'s reservation: reason "" is an
// exit that deletes the record, the terminal-name reason an ordinary Unknown and
// any other a held reservation.
func assertReserved(t *testing.T, dir string, k Key, res Result, err error, reason string) {
	t.Helper()
	want := Unknown
	if reason == "" {
		want = Exited
	}
	if err != nil || res.State != want || (reason != "" && res.Reason != reason) {
		t.Fatalf("Lookup = %v (%q), %v; want %v (%q)", res.State, res.Reason, err, want, reason)
	}
	held := reason != "" && !strings.Contains(reason, "Herdr terminal")
	if res.HeldReservation() != held {
		t.Errorf("HeldReservation = %v, want %v (%q)", res.HeldReservation(), held, res.Reason)
	}
	_, statErr := os.Lstat(recordPath(t, dir, k))
	if deleted := errors.Is(statErr, os.ErrNotExist); deleted != (want == Exited) {
		t.Errorf("record deleted = %v (%v); want deleted only on exited", deleted, statErr)
	}
}

// A context that ends during a probe proves nothing, even when that probe found
// nothing.
func TestLookup_DeadHerdrReservationOutOfTimeIsHeld(t *testing.T) {
	cases := []struct {
		name string
		// during ends the context inside one probe of s.
		during func(s *Seams, cancel context.CancelFunc)
	}{
		{"in the host scan", func(s *Seams, cancel context.CancelFunc) {
			s.HostLaunch = func(context.Context, string, string) HostScan { cancel(); return HostClear }
		}},
		{"in a container probe that fails", func(s *Seams, cancel context.CancelFunc) {
			s.LaunchProcesses = func(context.Context, string, string, string) ([]sandbox.ProcTarget, error) {
				cancel()
				return nil, context.Canceled
			}
		}},
		{"in a container probe that finds nothing", func(s *Seams, cancel context.CancelFunc) {
			s.LaunchProcesses = func(context.Context, string, string, string) ([]sandbox.ProcTarget, error) {
				cancel()
				return nil, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			seams := world{herdr: map[string]herdr.Result{"42-refine": herdr.Absent}, runtimes: []string{testRuntime}, running: []string{testContainer}}.seams()
			tc.during(&seams, cancel)
			s, dir := newTestStore(t, seams)
			k := testKey()
			setupRecord(t, s, k, BackendHerdr, false)

			res, err := s.Lookup(ctx, k)

			assertReserved(t, dir, k, res, err, reasonHeldTimeout)
		})
	}
}

func TestLookup_DeadTmuxReservationNeverScansHostOrContainers(t *testing.T) {
	w := world{named: named(testSession, "41-refine"), hostScan: scanning(HostCarries), runtimes: []string{testRuntime}}
	s, dir, log := newCountingStore(t, w.seams())
	k := testKey()
	setupRecord(t, s, k, BackendTmux, false)
	log.reset()

	res, err := s.Lookup(context.Background(), k)

	assertReserved(t, dir, k, res, err, "")
	log.assert(t, "Process 4242", "Panes")
}

func TestLookup_DeadLegacyHerdrReservationFollowsTheSameRule(t *testing.T) {
	w := world{herdr: map[string]herdr.Result{"42-refine": herdr.Absent}, hostScan: scanning(HostCarries)}
	s, dir := newTestStore(t, w.seams())
	k := testKey()
	writeRecordFile(t, dir, k, legacyRecordJSON(t, k, BackendHerdr, false))

	res, err := s.Lookup(context.Background(), k)

	assertReserved(t, dir, k, res, err, reasonHeldCarrier)
}

// The real runtime defaults over a fake docker: only sandbox containers are
// probed, and a host with no runtime has no container to hold the slot.
func TestLookup_DeadHerdrReservationProbesTheInstalledRuntimes(t *testing.T) {
	cases := []struct {
		name   string
		docker bool
		// exec is the fake probe's shell output.
		exec   string
		reason string
		probed string
	}{
		{"a sandbox with no carrier", true, "", "", testContainer + "\n"},
		{"a sandbox with a carrier", true, "printf '123\\t456\\n'", reasonHeldCarrier, testContainer + "\n"},
		{"neither docker nor podman", false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			log := filepath.Join(t.TempDir(), "probed.log")
			if tc.docker {
				exectest.WriteExecutable(t, filepath.Join(bin, "docker"),
					"#!/bin/sh\nif [ \"$1\" = ps ]; then printf '%s\\n' "+testContainer+" foreign-db; exit 0; fi\n"+
						"echo \"$4\" >> "+exectest.ShellQuote(log)+"\n"+tc.exec+"\n")
			}
			seams := world{herdr: map[string]herdr.Result{"42-refine": herdr.Absent}}.seams()
			seams.Runtimes, seams.RunningContainers, seams.LaunchProcesses = nil, nil, nil
			s, dir := newTestStore(t, seams)
			k := testKey()
			setupRecord(t, s, k, BackendHerdr, false)
			t.Setenv("PATH", bin)

			res, err := s.Lookup(context.Background(), k)

			assertReserved(t, dir, k, res, err, tc.reason)
			if got, _ := os.ReadFile(log); string(got) != tc.probed {
				t.Errorf("probed containers = %q, want %q", got, tc.probed)
			}
		})
	}
}

func (l *probeLog) assert(t *testing.T, want ...string) {
	t.Helper()
	got := slices.Clone(l.calls)
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("probes run = %v; want %v", got, want)
	}
}

func newCountingStore(t *testing.T, seams Seams) (*Store, string, *probeLog) {
	t.Helper()
	log := &probeLog{}
	s, dir := newTestStore(t, log.wrap(seams))
	return s, dir, log
}

// storeImage is the store's directory listing and every record file's mode,
// size, mtime and bytes: what "left unchanged" means for a read-only lookup.
type storeImage struct {
	names []string
	files map[string]fileState
}

func imageOf(t *testing.T, dir string) storeImage {
	t.Helper()
	img := storeImage{names: dirEntryNames(t, dir), files: map[string]fileState{}}
	for _, name := range img.names {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() && strings.HasSuffix(name, ".json") {
			img.files[name] = snapshot(t, path)
		}
	}
	return img
}

func (img storeImage) assertSame(t *testing.T, dir string) {
	t.Helper()
	if after := dirEntryNames(t, dir); !slices.Equal(after, img.names) {
		t.Fatalf("store entries changed: before %v, after %v", img.names, after)
	}
	for name, before := range img.files {
		assertUnchanged(t, filepath.Join(dir, name), before)
	}
}

// assertNoLaunchMatch checks a no-match answer: no field set, a fixed reason and
// neither it nor the error naming the store path or the looked-up ID.
func assertNoLaunchMatch(t *testing.T, dir string, m LaunchMatch, err error) {
	t.Helper()
	if m.Matched || m.Repo != "" || m.Container != "" || m.Runtime != "" || m.Backend != "" {
		t.Errorf("LookupLaunch = %+v; want no match and no repository, container, runtime or backend", m)
	}
	if m.Reason == "" {
		t.Errorf("a no-match has no reason")
	}
	for _, leaked := range []string{dir, testLaunchID, otherLaunchID, thirdLaunchID} {
		if leaked == "" {
			continue
		}
		if strings.Contains(m.Reason, leaked) || (err != nil && strings.Contains(err.Error(), leaked)) {
			t.Errorf("reason %q / error %v name %q", m.Reason, err, leaked)
		}
	}
}

func assertLaunchMatch(t *testing.T, m LaunchMatch, err error, repo, container, runtime string) {
	t.Helper()
	if err != nil || !m.Matched {
		t.Fatalf("LookupLaunch = %+v, %v; want a match", m, err)
	}
	if m.Repo != repo || m.Container != container || m.Runtime != runtime {
		t.Errorf("match = repo %q container %q runtime %q; want %q %q %q", m.Repo, m.Container, m.Runtime, repo, container, runtime)
	}
	if m.Reason != "" {
		t.Errorf("a match carries the reason %q", m.Reason)
	}
}

// placeRecord reserves k with launchID and confirms it at p, so several runs can
// share one store.
func placeRecord(t *testing.T, s *Store, k Key, backend, launchID string, p Placement) {
	t.Helper()
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: backend, LaunchID: launchID}
	if backend == BackendTmux {
		l.Socket, l.Session = testSocket, testSession
	}
	gen := mustReserve(t, s, k, l).Record.Generation
	if err := s.Confirm(k, launchID, gen, p); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
}

// threeRunsSeams answers for three runs and nothing else: an active tmux run
// (testLaunchID, window @4), a tmux run whose window is gone and has no process
// (otherLaunchID, window @5: Exited) and an active Herdr run (thirdLaunchID).
// Anything else a probe is asked is an error, which can never read as proof.
func threeRunsSeams() Seams {
	return Seams{
		Process: func(int) (string, bool) { return "", false },
		WindowPanes: func(socket, window string) ([]tmux.PaneProc, error) {
			switch {
			case socket != testSocket:
				return nil, errors.New("unexpected socket")
			case window == testWindow:
				return []tmux.PaneProc{pane(testLaunchID, "0")}, nil
			case window == "@5":
				return nil, fmt.Errorf("%w", tmux.ErrWindowGone)
			}
			return nil, errors.New("unexpected window")
		},
		Panes: func(string) ([]tmux.PaneInfo, error) { return nil, errUnreadable },
		LaunchProcesses: func(_ context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
			switch {
			case id == testLaunchID && container == testContainer && rt == testRuntime,
				id == thirdLaunchID && container == herdrContainer && rt == herdrRuntime:
				return make([]sandbox.ProcTarget, 1), nil
			case id == otherLaunchID && container == exitedContainer && rt == testRuntime:
				return nil, nil
			}
			return nil, errors.New("unexpected launch")
		},
		RunningContainers: func(context.Context, string) ([]string, error) { return nil, errUnreadable },
		Herdr: func(_ context.Context, target string) herdr.Result {
			if target == herdrAddress {
				return herdr.Present
			}
			return herdr.Unreachable
		},
		// The Herdr run is a schema 3 run: Core, its terminal process and the
		// launch process all match what Confirm recorded.
		Terminal: func(_ context.Context, target string) (herdr.Terminal, herdr.Result) {
			if target != herdrAddress {
				return herdr.Terminal{}, herdr.Unreachable
			}
			return herdr.Terminal{Address: herdrAddress, Name: "42-implement", CreatedMs: testCreatedMs, Pid: testTermPid, State: "live"}, herdr.Present
		},
		HostProcess: func(pid int) HostState {
			if pid != testTermPid {
				return HostState{}
			}
			return HostState{Start: testTermStart, Instance: testInstance}
		},
		LaunchEnv: func(int, string, string) (bool, bool) { return false, false },
		Now:       func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
	}
}

func seedThreeRuns(t *testing.T, s *Store) {
	t.Helper()
	placeRecord(t, s, activeRunKey, BackendTmux, testLaunchID, Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime})
	placeRecord(t, s, exitedRunKey, BackendTmux, otherLaunchID, Placement{WindowID: "@5", PaneID: "%10", Container: exitedContainer, Runtime: testRuntime})
	placeRecord(t, s, herdrRunKey, BackendHerdr, thirdLaunchID, Placement{Address: herdrAddress, Container: herdrContainer, Runtime: herdrRuntime})
}

// activeWorld is a world in which the tmux run of setupRecord classifies Active.
func activeWorld() world {
	return world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, procs: 1}
}

// P1: only a record the classifier calls Active is a match.
func TestLookupLaunch_MatchesOnlyARecordThatClassifiesActive(t *testing.T) {
	gone := fmt.Errorf("tmux list-panes: exit status 1: %w: can't find window", tmux.ErrWindowGone)
	cases := []struct {
		name      string
		backend   string
		confirmed bool
		w         world
		id        string // the launch ID looked up; "" is testLaunchID
		matched   bool
		// wantReason is the exact no-match reason: the lookup's own for an ID no
		// record carries, else the classifier's fixed reason for that verdict.
		wantReason string
	}{
		{"active on tmux", BackendTmux, true, activeWorld(), "", true, ""},
		{"active on Herdr", BackendHerdr, true, healthyWorld(), "", true, ""},
		{"unknown launch ID", BackendTmux, true, activeWorld(), otherLaunchID, false, reasonNoLaunch},
		{"starting: tagged pane, no process", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}}, "", false, "the run's pane is live and its agent is not running yet"},
		{"starting: live reserver", BackendTmux, false, world{reserverStart: testStart}, "", false, "the reserving launcher is still running"},
		{"exited: Herdr terminal gone, no process", BackendHerdr, true, world{core: herdr.Absent}, "", false, "the run's Herdr terminal is gone or replaced and no process carries its launch ID"},
		{"exited: tmux window gone, no process", BackendTmux, true, world{panesErr: gone}, "", false, "the run's pane is gone or reused and no process carries its launch ID"},
		{"unknown: dead pane, process alive", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "1")}, procs: 1}, "", false, "the run's pane is not running"},
		{"unknown: reused pane id with another launch ID, process alive", BackendTmux, true, world{panes: []tmux.PaneProc{pane(otherLaunchID, "0")}, procs: 1}, "", false, "a process carries the run's launch ID but its pane is gone or reused"},
		{"unreachable Herdr Core, process alive", BackendHerdr, true, world{procs: 1}, "", false, reasonTerminalUnreadable},
		{"Herdr terminal matches, no process carries the launch ID", BackendHerdr, true, world{core: herdr.Present, term: liveTerminal("42-refine"), host: HostState{Start: testTermStart, Instance: testInstance}}, "", false, "the run's Herdr terminal matches but no process carries its launch ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, log := newCountingStore(t, tc.w.seams())
			setupRecord(t, s, testKey(), tc.backend, tc.confirmed)
			img := imageOf(t, dir)
			log.reset()
			id := tc.id
			if id == "" {
				id = testLaunchID
			}

			m, err := s.LookupLaunch(context.Background(), id)

			if tc.matched {
				assertLaunchMatch(t, m, err, "owner/repo", testContainer, testRuntime)
				if m.Backend != tc.backend {
					t.Errorf("Backend = %q; want the matched record's %q", m.Backend, tc.backend)
				}
			} else {
				if err != nil {
					t.Errorf("LookupLaunch error = %v; want none for a classifier no-match", err)
				}
				assertNoLaunchMatch(t, dir, m, err)
				if m.Reason != tc.wantReason {
					t.Errorf("reason = %q; want %q", m.Reason, tc.wantReason)
				}
				// An ID no record carries never reaches the classifier; every other
				// no-match is the classifier's verdict on the one matching record.
				if consulted := len(log.calls) > 0; consulted != (tc.wantReason != reasonNoLaunch) {
					t.Errorf("classifier consulted = %v (probes %v); want %v", consulted, log.calls, tc.wantReason != reasonNoLaunch)
				}
			}
			img.assertSame(t, dir)
		})
	}
}

// recordJSONAsSchema is the confirmed tmux record of k carrying schema and that
// schema's key set. A new schema needs its own fixture rules here: a fixture the
// decoder refuses would make the test below pass without reaching the gate.
func recordJSONAsSchema(t *testing.T, k Key, schema int) []byte {
	t.Helper()
	// Schemas 1 and 2 are the legacy schemas: the first release's record and
	// #1678's (schema 1's keys plus a generation). A later schema needs its own
	// fixture rule here rather than a patched legacy record.
	if schema != 1 && schema != 2 {
		t.Fatalf("no fixture for schema %d; extend recordJSONAsSchema for it", schema)
	}
	data := legacyRecordJSONSchema(t, schema, k, BackendTmux, true)
	if _, err := decodeRecord(data); err != nil {
		t.Fatalf("the schema %d fixture does not decode (%v); extend recordJSONAsSchema for it", schema, err)
	}
	return data
}

// P1 (schema): a record of any schema but the current one is refused before any
// probe runs, even though the classifier would call it Active.
func TestLookupLaunch_RecordOfAnotherSchemaIsNoMatchAndNeverProbed(t *testing.T) {
	k := testKey()
	t.Run("control: the current schema in the same world is a match", func(t *testing.T) {
		s, _, _ := newCountingStore(t, activeWorld().seams())
		setupRecord(t, s, k, BackendTmux, true)
		m, err := s.LookupLaunch(context.Background(), testLaunchID)
		assertLaunchMatch(t, m, err, "owner/repo", testContainer, testRuntime)
	})
	covered := map[int]bool{}
	for schema := range recordKeys {
		if schema == schemaVersion {
			continue
		}
		covered[schema] = true
		t.Run(fmt.Sprintf("schema %d", schema), func(t *testing.T) {
			s, dir, log := newCountingStore(t, activeWorld().seams())
			writeRecordFile(t, dir, k, recordJSONAsSchema(t, k, schema))
			// The classifier alone calls this record Active, so a no-match below is
			// the schema gate and not the world.
			if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Active {
				t.Fatalf("Lookup of the schema %d record = %v, %v; want active", schema, res.State, err)
			}
			img := imageOf(t, dir)
			log.reset()

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if err != nil {
				t.Errorf("LookupLaunch error = %v; want none", err)
			}
			assertNoLaunchMatch(t, dir, m, err)
			log.assert(t)
			img.assertSame(t, dir)
		})
	}
	// Both legacy schemas must be refused: schema 2 was the current schema until
	// #1799, so a lookup that still admitted it would match a record that carries
	// no Core, terminal or process evidence.
	if schemaVersion != 3 || !covered[1] || !covered[2] {
		t.Fatalf("legacy schemas covered = %v under current schema %d; want schemas 1 and 2 under schema 3", covered, schemaVersion)
	}
}

// A schema 3 Herdr host launch (no container, no runtime) can classify Active, on
// the recorded terminal process's environment, yet it names no container to
// attach to: LookupLaunch refuses it with the fixed reason and writes nothing.
func TestLookupLaunch_ActiveHostLaunchWithNoContainerOrRuntimeIsNoMatch(t *testing.T) {
	w := healthyWorld()
	w.procs = 0
	w.envCarries = true
	s, dir, _ := newCountingStore(t, w.seams())
	k := testKey()
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}
	gen := mustReserve(t, s, k, l).Record.Generation
	if err := s.Confirm(k, testLaunchID, gen, Placement{Address: testAddress}); err != nil {
		t.Fatalf("Confirm of a host launch: %v", err)
	}
	if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Active || res.Verdict != VerdictVerified {
		t.Fatalf("Lookup of the host launch = %v verdict %v, %v; want an active, verified run", res.State, res.Verdict, err)
	}
	img := imageOf(t, dir)

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	if err != nil {
		t.Errorf("LookupLaunch error = %v; want none", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	if m.Reason != reasonNoLaunchTarget {
		t.Errorf("reason = %q; want %q", m.Reason, reasonNoLaunchTarget)
	}
	img.assertSame(t, dir)
}

// Counting seams: with several runs on disk only the run carrying the launch ID
// is probed, and an unknown ID, or one that differs from a record's by a
// character, probes nothing.
func TestLookupLaunch_ProbesOnlyTheRecordCarryingTheLaunchID(t *testing.T) {
	s, dir, log := newCountingStore(t, threeRunsSeams())
	seedThreeRuns(t, s)
	img := imageOf(t, dir)
	nearFirst := "1" + testLaunchID[1:]
	nearLast := testLaunchID[:31] + "0"
	cases := []struct {
		name                     string
		id                       string
		matched                  bool
		repo, container, runtime string
		probes                   []string
	}{
		{"active tmux run", testLaunchID, true, "owner/repo", testContainer, testRuntime,
			[]string{"WindowPanes " + testWindow, "LaunchProcesses " + testLaunchID}},
		{"active Herdr run", thirdLaunchID, true, "owner/other", herdrContainer, herdrRuntime,
			[]string{"Terminal " + herdrAddress, fmt.Sprintf("HostProcess %d", testTermPid), "LaunchProcesses " + thirdLaunchID}},
		{"exited tmux run is no match", otherLaunchID, false, "", "", "",
			[]string{"WindowPanes @5", "LaunchProcesses " + otherLaunchID}},
		{"unknown launch ID", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", false, "", "", "", nil},
		{"differs in the first character", nearFirst, false, "", "", "", nil},
		{"differs in the last character", nearLast, false, "", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			log.reset()
			m, err := s.LookupLaunch(context.Background(), tc.id)
			if tc.matched {
				assertLaunchMatch(t, m, err, tc.repo, tc.container, tc.runtime)
			} else {
				if err != nil {
					t.Errorf("LookupLaunch error = %v; want none", err)
				}
				assertNoLaunchMatch(t, dir, m, err)
			}
			log.assert(t, tc.probes...)
			img.assertSame(t, dir)
		})
	}
}

// P2: no lookup deletes, rewrites or creates anything, an Exited record's file
// included (Store.Lookup would delete it).
func TestLookupLaunch_LeavesEveryRecordFileByteIdenticalIncludingAnExitedOne(t *testing.T) {
	s, dir, _ := newCountingStore(t, threeRunsSeams())
	seedThreeRuns(t, s)
	for _, k := range []Key{activeRunKey, exitedRunKey, herdrRunKey} {
		agePath(t, recordPath(t, dir, k))
	}
	img := imageOf(t, dir)

	for _, id := range []string{testLaunchID, otherLaunchID, thirdLaunchID, otherLaunchID} {
		if _, err := s.LookupLaunch(context.Background(), id); err != nil {
			t.Fatalf("LookupLaunch(%s) = %v", id, err)
		}
	}

	img.assertSame(t, dir)
	if len(img.files) != 3 {
		t.Fatalf("the fixture holds %d record files; want 3", len(img.files))
	}
	// The same run is proven exited by Lookup, which deletes it: so the files
	// above were kept by the lookup, not by a world that proves nothing.
	if res, err := s.Lookup(context.Background(), exitedRunKey); err != nil || res.State != Exited {
		t.Fatalf("Lookup of the exited run = %v, %v; want exited", res.State, err)
	}
	if _, err := os.Lstat(recordPath(t, dir, exitedRunKey)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Lookup did not delete the exited record: %v", err)
	}
}

// Two records carrying one launch ID are an ambiguity hold, not a first match.
func TestLookupLaunch_TwoRecordsWithTheSameLaunchIDAreNoMatchAndNeverProbed(t *testing.T) {
	s, dir, log := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	setupRecord(t, s, exitedRunKey, BackendTmux, true)
	img := imageOf(t, dir)
	unknown, err := s.LookupLaunch(context.Background(), otherLaunchID)
	if err != nil || unknown.Matched {
		t.Fatalf("lookup of an unknown ID = %+v, %v; want a plain no-match", unknown, err)
	}
	log.reset()

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	if err != nil {
		t.Errorf("LookupLaunch error = %v; want none", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	if m.Reason == unknown.Reason {
		t.Errorf("an ambiguous ID reads as an unknown one: %q", m.Reason)
	}
	log.assert(t)
	img.assertSame(t, dir)
}

// A file the lookup cannot read with certainty could be a broken second claim on
// the launch ID, so any one of them stops every match, and nothing is probed.
func TestLookupLaunch_AnUnreadableOrUntrustedSiblingFileIsNoMatchAndNeverProbed(t *testing.T) {
	sibling := Key{Repo: "Owner/Repo", Issue: 43, Workflow: WorkflowRefine}
	unknownSchema := 1
	for schema := range recordKeys {
		unknownSchema = max(unknownSchema, schema+1)
	}
	write := func(data []byte) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	otherKeysRecord := Key{Repo: "Owner/Repo", Issue: 44, Workflow: WorkflowRefine}
	cases := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  error
	}{
		{"corrupt file", write([]byte(`{"schema":2,`)), ErrCorrupt},
		{"over-size file", write([]byte(`{"schema":2,"pad":"` + strings.Repeat("x", 4100) + `"}`)), ErrNotRegular},
		{"unknown-schema record carrying the launch ID", func(t *testing.T, path string) {
			write([]byte(strings.Replace(string(legacyRecordJSON(t, sibling, BackendTmux, true)), `"schema":1`, fmt.Sprintf(`"schema":%d`, unknownSchema), 1)))(t, path)
		}, ErrUnknownSchema},
		{"record of another key under this key's file name", func(t *testing.T, path string) {
			write(legacyRecordJSON(t, otherKeysRecord, BackendTmux, true))(t, path)
		}, ErrKeyMismatch},
		{"group-writable record", func(t *testing.T, path string) {
			write(legacyRecordJSON(t, sibling, BackendTmux, true))(t, path)
			if err := os.Chmod(path, 0o620); err != nil {
				t.Fatal(err)
			}
		}, ErrUntrustedRecord},
		{"symlinked record", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "record.json")
			write(legacyRecordJSON(t, sibling, BackendTmux, true))(t, target)
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, ErrUntrustedRecord},
		{"directory with a record's file name", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, ErrUntrustedRecord},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, log := newCountingStore(t, activeWorld().seams())
			setupRecord(t, s, testKey(), BackendTmux, true)
			// Without the sibling the same lookup is a match, so the refusal below
			// is the sibling's.
			if m, err := s.LookupLaunch(context.Background(), testLaunchID); !m.Matched || err != nil {
				t.Fatalf("control lookup = %+v, %v; want a match", m, err)
			}
			tc.setup(t, recordPath(t, dir, sibling))
			img := imageOf(t, dir)
			log.reset()

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if !errors.Is(err, tc.want) {
				t.Errorf("LookupLaunch error = %v; want %v", err, tc.want)
			}
			assertNoLaunchMatch(t, dir, m, err)
			log.assert(t)
			img.assertSame(t, dir)
		})
	}
}

// The lock file and a writer's leftover temp file are not records: they never
// block a match.
func TestLookupLaunch_LockAndStrayFilesDoNotBlockAMatch(t *testing.T) {
	s, dir, _ := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	name, err := testKey().fileName()
	if err != nil {
		t.Fatal(err)
	}
	for _, stray := range []string{"." + name + ".123456.tmp", "notes.txt", strings.ToUpper(name)} {
		if err := os.WriteFile(filepath.Join(dir, stray), []byte("not a record"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".lock")); err != nil {
		t.Fatalf("the fixture has no .lock: %v", err)
	}
	img := imageOf(t, dir)

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	assertLaunchMatch(t, m, err, "owner/repo", testContainer, testRuntime)
	img.assertSame(t, dir)
}

// A directory listing can fail part way and return only some names: the missing
// ones could hold a second claim on the ID, so it is no match, nothing probed.
func TestLookupLaunch_DirectoryThatCannotBeListedIsNoMatchAndNeverProbed(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can list any directory")
	}
	s, dir, log := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	log.reset()

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	if !errors.Is(err, ErrIO) {
		t.Errorf("LookupLaunch error = %v; want ErrIO", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	log.assert(t)
}

// The lookup must not create the store: an absent store is simply no record.
func TestLookupLaunch_AbsentStoreIsNoMatchAndCreatesNothing(t *testing.T) {
	for _, parentExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent directory exists %v", parentExists), func(t *testing.T) {
			s, dir, log := newCountingStore(t, activeWorld().seams())
			root := filepath.Dir(filepath.Dir(dir))
			if parentExists {
				if err := os.Mkdir(filepath.Dir(dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			before := dirEntryNames(t, root)
			parentBefore := []string{}
			if parentExists {
				parentBefore = dirEntryNames(t, filepath.Dir(dir))
			}

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if err != nil {
				t.Errorf("LookupLaunch error = %v; want none for an absent store", err)
			}
			assertNoLaunchMatch(t, dir, m, err)
			log.assert(t)
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the store directory was created: %v", err)
			}
			if after := dirEntryNames(t, root); !slices.Equal(after, before) {
				t.Errorf("the state root changed: %v before, %v after", before, after)
			}
			if parentExists {
				if after := dirEntryNames(t, filepath.Dir(dir)); !slices.Equal(after, parentBefore) {
					t.Errorf("the store's parent changed: %v before, %v after", parentBefore, after)
				}
			}
		})
	}
}

// An Lstat of the store directory that fails for any reason but its absence says
// nothing about whether the store holds the ID, and the lock it would otherwise
// take creates the store: it is a no-match with an error, nothing probed or made.
func TestLookupLaunch_StoreDirectoryThatCannotBeStatedIsNoMatchAndCreatesNothing(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, parent string)
		skip  func() bool
	}{
		{"a parent that is not a directory", func(t *testing.T, parent string) {
			if err := os.WriteFile(parent, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, func() bool { return false }},
		{"a parent that cannot be searched", func(t *testing.T, parent string) {
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
		}, func() bool { return os.Getuid() == 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip() {
				t.Skip("root can search any directory")
			}
			s, dir, log := newCountingStore(t, activeWorld().seams())
			parent := filepath.Dir(dir)
			tc.setup(t, parent)

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if !errors.Is(err, ErrUntrustedStore) {
				t.Errorf("LookupLaunch error = %v; want ErrUntrustedStore", err)
			}
			assertNoLaunchMatch(t, dir, m, err)
			log.assert(t)
			if err := os.Chmod(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Lstat(parent); err != nil {
				t.Fatal(err)
			} else if info.IsDir() {
				if names := dirEntryNames(t, parent); len(names) != 0 {
					t.Errorf("the store's parent gained %v", names)
				}
			}
		})
	}
}

func TestLookupLaunch_UntrustedStoreDirectoryIsNoMatchAndNeverProbed(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string) string // returns the directory holding the records
	}{
		{"symlinked directory", func(t *testing.T, dir string) string {
			real := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(dir, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, dir); err != nil {
				t.Fatal(err)
			}
			return real
		}},
		{"group-writable directory", func(t *testing.T, dir string) string {
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return dir
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, log := newCountingStore(t, activeWorld().seams())
			setupRecord(t, s, testKey(), BackendTmux, true)
			records := tc.setup(t, dir)
			img := imageOf(t, records)
			log.reset()

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if !errors.Is(err, ErrUntrustedStore) {
				t.Errorf("LookupLaunch error = %v; want ErrUntrustedStore", err)
			}
			assertNoLaunchMatch(t, dir, m, err)
			log.assert(t)
			img.assertSame(t, records)
		})
	}
}

func TestLookupLaunch_StoreWithoutADirectoryIsNoMatch(t *testing.T) {
	s := New("", Options{Seams: activeWorld().seams()})
	m, err := s.LookupLaunch(context.Background(), testLaunchID)
	if !errors.Is(err, ErrUnresolved) {
		t.Errorf("LookupLaunch error = %v; want ErrUnresolved", err)
	}
	assertNoLaunchMatch(t, "", m, err)
}

// The record's owner is checked before it is opened. The uid is store-wide, so
// this makes the matching record itself foreign-owned.
func TestLookupLaunch_ForeignOwnedRecordIsNoMatchAndNeverProbed(t *testing.T) {
	s, dir, log := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	if m, err := s.LookupLaunch(context.Background(), testLaunchID); !m.Matched || err != nil {
		t.Fatalf("lookup as the owner = %+v, %v; want a match", m, err)
	}
	s.uid = func() int { return os.Getuid() + 1 }
	img := imageOf(t, dir)
	log.reset()

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	if !errors.Is(err, ErrUntrustedRecord) {
		t.Errorf("LookupLaunch error = %v; want ErrUntrustedRecord", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	log.assert(t)
	img.assertSame(t, dir)
}

func TestLookupLaunch_LockHeldElsewhereIsNoMatchAndNeverProbed(t *testing.T) {
	s, dir, log := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	img := imageOf(t, dir)

	m, err := s.LookupLaunch(context.Background(), testLaunchID)

	if !errors.Is(err, ErrLockUnavailable) {
		t.Errorf("LookupLaunch error = %v; want ErrLockUnavailable", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	log.assert(t)
	img.assertSame(t, dir)
}

// A malformed ID is refused before anything is scanned, and it is never echoed.
func TestLookupLaunch_MalformedLaunchIDIsInvalidAndNeverProbed(t *testing.T) {
	for _, id := range []string{
		"", "0123", strings.ToUpper(testLaunchID), testLaunchID + "0", testLaunchID + "\n",
		"../" + testLaunchID[:29], "0123456789abcdef0123456789abcdeé",
	} {
		t.Run(fmt.Sprintf("%q", id), func(t *testing.T) {
			s, dir, log := newCountingStore(t, activeWorld().seams())
			setupRecord(t, s, testKey(), BackendTmux, true)
			img := imageOf(t, dir)
			log.reset()

			m, err := s.LookupLaunch(context.Background(), id)

			if !errors.Is(err, ErrInvalid) {
				t.Errorf("LookupLaunch error = %v; want ErrInvalid", err)
			}
			assertNoLaunchMatch(t, dir, m, err)
			if id != "" && (strings.Contains(m.Reason, id) || (err != nil && strings.Contains(err.Error(), id))) {
				t.Errorf("reason %q / error %v echo the malformed ID", m.Reason, err)
			}
			log.assert(t)
			img.assertSame(t, dir)
		})
	}
}

func TestLookupLaunch_SpentContextIsNoMatchAndNeverProbed(t *testing.T) {
	s, dir, log := newCountingStore(t, activeWorld().seams())
	setupRecord(t, s, testKey(), BackendTmux, true)
	img := imageOf(t, dir)
	log.reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	m, err := s.LookupLaunch(ctx, testLaunchID)

	if err != nil {
		t.Errorf("LookupLaunch error = %v; want none for a classifier no-match", err)
	}
	assertNoLaunchMatch(t, dir, m, err)
	if want := "the lookup ran out of time"; m.Reason != want {
		t.Errorf("reason = %q; want %q", m.Reason, want)
	}
	log.assert(t)
	img.assertSame(t, dir)
}

// The lock is released while the run is probed. A record that vanished, was
// replaced or stopped being trustworthy meanwhile is re-read under the lock
// before any match, so the Active verdict about the old file is never reported.
func TestLookupLaunch_RecordChangedDuringTheProbeIsNoMatch(t *testing.T) {
	replace := func(launchID string) func(t *testing.T, dir, path string) {
		return func(t *testing.T, dir, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: launchID}
			if res, err := New(dir, Options{}).Reserve(context.Background(), testKey(), l); err != nil || res.State != Fresh {
				t.Fatalf("replacing Reserve = %v, %v", res.State, err)
			}
			agePath(t, path)
		}
	}
	cases := []struct {
		name       string
		mutate     func(t *testing.T, dir, path string)
		wantReason string // "" = the error's own text
		wantErr    error
	}{
		{"removed", func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, reasonRecordChanged, nil},
		{"replaced by another launch", replace(otherLaunchID), reasonRecordChanged, nil},
		{"replaced by the same launch ID with a new generation", replace(testLaunchID), reasonRecordChanged, nil},
		{"made group-writable", func(t *testing.T, _, path string) {
			if err := os.Chmod(path, 0o620); err != nil {
				t.Fatal(err)
			}
		}, "", ErrUntrustedRecord},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seams := activeWorld().seams()
			var (
				dir, path string
				after     storeImage
				once      sync.Once
			)
			duringLaunchProcesses(&seams, func() {
				once.Do(func() {
					tc.mutate(t, dir, path)
					after = imageOf(t, dir)
				})
			})
			s, d := newTestStore(t, seams)
			dir, path = d, recordPath(t, d, testKey())
			setupRecord(t, s, testKey(), BackendTmux, true)

			m, err := s.LookupLaunch(context.Background(), testLaunchID)

			if after.names == nil {
				t.Fatal("the record was not changed during the probe")
			}
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Errorf("LookupLaunch error = %v; want %v", err, tc.wantErr)
			}
			assertNoLaunchMatch(t, dir, m, err)
			if tc.wantReason != "" && m.Reason != tc.wantReason {
				t.Errorf("reason = %q; want %q", m.Reason, tc.wantReason)
			}
			after.assertSame(t, dir)
		})
	}
}

// A match is only ever built from a record that names a repository, a container
// and a runtime: the lookup never answers with a half-empty target. The classifier
// cannot call a record without them Active, so this checks the gate directly.
func TestActiveMatch_RefusesARecordWithoutRepoContainerOrRuntime(t *testing.T) {
	full := Record{Repo: "owner/repo", Container: testContainer, Runtime: testRuntime}
	cases := []struct {
		name   string
		mutate func(r *Record)
		want   bool
	}{
		{"complete record", func(*Record) {}, true},
		{"empty repository", func(r *Record) { r.Repo = "" }, false},
		{"empty container", func(r *Record) { r.Container = "" }, false},
		{"empty runtime", func(r *Record) { r.Runtime = "" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := full
			tc.mutate(&rec)
			m := activeMatch(rec)
			if m.Matched != tc.want {
				t.Fatalf("activeMatch(%+v) = %+v; want matched %v", rec, m, tc.want)
			}
			if tc.want {
				assertLaunchMatch(t, m, nil, full.Repo, full.Container, full.Runtime)
				return
			}
			assertNoLaunchMatch(t, "", m, nil)
		})
	}
}
