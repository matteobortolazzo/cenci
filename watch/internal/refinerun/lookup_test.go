package refinerun

import (
	"context"
	"errors"
	"fmt"
	"os"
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
		Now:   func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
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
		// Confirmed Herdr runs (P2, P15).
		{"active on Herdr", BackendHerdr, true, world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1}, Active},
		// #1778: an app tab turns on Core's keep, so after the agent is lost the same
		// address stays live as a host shell. It carries no container launch-ID
		// process, so it is Unknown (never Active) until the tab is closed.
		{"Herdr address present, no process (a kept shell after the agent exited)", BackendHerdr, true, world{herdr: map[string]herdr.Result{testAddress: herdr.Present}}, Unknown},
		{"Herdr address absent, no process", BackendHerdr, true, world{herdr: map[string]herdr.Result{testAddress: herdr.Absent}}, Exited},
		{"Herdr address absent, process alive", BackendHerdr, true, world{herdr: map[string]herdr.Result{testAddress: herdr.Absent}, procs: 1}, Unknown},
		{"Herdr unreachable, process alive", BackendHerdr, true, world{procs: 1}, Unknown},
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
func setupRecord(t *testing.T, s *Store, k Key, backend string, confirmed bool) {
	t.Helper()
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: backend, LaunchID: testLaunchID}
	if backend == BackendTmux {
		l.Socket, l.Session = testSocket, testSession
	}
	mustReserve(t, s, k, l)
	if !confirmed {
		return
	}
	p := Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}
	if backend == BackendHerdr {
		p = Placement{Address: testAddress, Container: testContainer, Runtime: testRuntime}
	}
	if err := s.Confirm(k, testLaunchID, p); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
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
				mustReserve(t, s, k, l)
				if confirmed {
					p := Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}
					if err := s.Confirm(k, testLaunchID, p); err != nil {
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
