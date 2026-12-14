package refinerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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
}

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
