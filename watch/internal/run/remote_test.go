package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

const (
	rcLaunchID1 = "0123456789abcdef0123456789abcdef"
	rcLaunchID2 = "fedcba9876543210fedcba9876543210"
	rcContainer = "claude-cenci-widgets-1a2b3c4d"
	rcSocket    = "/tmp/tmux-1000/cenci"
	// rcCoreSocket is the Herdr Core endpoint of an rcWorld.
	rcCoreSocket = "/tmp/cenci-core/core.sock"
	rcSession   = "acme/widgets #42"
)

// fakeLedger is the capacity ledger Peek the Remote Control flow reads.
type fakeLedger struct {
	snap  capacity.Snapshot
	err   error
	peeks int
	// later, when set, changes what every Peek after the first returns.
	later func(f *fakeLedger)
}

func (f *fakeLedger) Peek() (capacity.Snapshot, error) {
	f.peeks++
	if f.peeks > 1 && f.later != nil {
		f.later(f)
	}
	return f.snap, f.err
}

// rcWorld is one repository, one tmux server and one refine-run store, shared by
// every call of a test, so a repeat call sees what the first one left behind.
// live says whether the recorded window and the process carrying the launch ID
// still exist; paneOnly says the pane exists but its agent has not started. The
// store's probes answer from them.
type rcWorld struct {
	t        *testing.T
	dir      string
	storeDir string
	store    *refinerun.Store
	ledger   *fakeLedger
	outcome  ticketstate.OutcomeResult
	ctrl     *mockCtrl

	live     bool
	paneOnly bool
	// terminalName is the name Core reports for the Herdr terminal, set to the
	// run's own <ticket>-<workflow> by run.
	terminalName string
	// reusedBy, when set, is the name of another terminal that now holds every
	// recorded Herdr address (Core reuses an address once its terminal is gone).
	reusedBy string
	// finished makes Core keep listing the recorded Herdr terminal in state
	// finished (#2028), hostGone makes its recorded host process read as gone, and
	// coreDown makes Core unreadable. None of them applies to the Confirm of a
	// launch, which would then record no evidence.
	finished, hostGone, coreDown bool

	issued          []string
	placementCalls  int
	placementAgents []string
	outcomeCalls    int
	warn            bytes.Buffer
	out             bytes.Buffer
}

// exitErrorOf runs sh -c script and returns its *exec.ExitError, the error a
// launcher that exited non-zero or was killed by a signal hands back.
func exitErrorOf(t *testing.T, script string, wantCode int) error {
	t.Helper()
	err := exec.Command("sh", "-c", script).Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != wantCode {
		t.Fatalf("%q: err = %v, want an *exec.ExitError with exit code %d", script, err, wantCode)
	}
	return err
}

// failingStore is a refinerun.Store whose Lookup and Reserve fail the way a
// misbehaving store could: with an error AND a result that claims Fresh.
type failingStore struct {
	*refinerun.Store
	lookupErr, reserveErr error
	reserves              int
}

func (f *failingStore) Lookup(ctx context.Context, k refinerun.Key) (refinerun.Result, error) {
	if f.lookupErr != nil {
		return refinerun.Result{State: refinerun.Fresh}, f.lookupErr
	}
	return f.Store.Lookup(ctx, k)
}

func (f *failingStore) Reserve(ctx context.Context, k refinerun.Key, l refinerun.Launch) (refinerun.Result, error) {
	f.reserves++
	if f.reserveErr != nil {
		return refinerun.Result{State: refinerun.Fresh}, f.reserveErr
	}
	return f.Store.Reserve(ctx, k, l)
}

// rcSeams returns Refine seams over a fresh store, an empty ledger and an open
// ticket, for a test that only needs a Remote Control launch to be able to run.
func rcSeams(t *testing.T) RefineSeams { return newRCStateWorld(t).seams() }

// newRCWorld is a world with its own repository, and CENCI_ATTENDED unpinned.
func newRCWorld(t *testing.T) *rcWorld {
	t.Helper()
	unpinAttended(t)
	w := newRCStateWorld(t)
	w.dir = rcRepo(t, "repo", rcWidgetsOrigin)
	return w
}

// newRCStateWorld pins every ambient input a Remote Control launch reads
// (watch/docs/test-isolation.md) and builds the store, ledger and tmux fakes.
func newRCStateWorld(t *testing.T) *rcWorld {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HC_TERMINAL_ID", "")
	// The endpoint a Herdr launch records; the pinned seams below answer for it.
	t.Setenv("HC_SOCKET", rcCoreSocket)
	w := &rcWorld{
		t:       t,
		ledger:  &fakeLedger{},
		outcome: ticketstate.OutcomeResult{Outcome: ticketstate.OutcomeOpen},
		ctrl:    &mockCtrl{session: "work"},
	}
	w.storeDir = filepath.Join(t.TempDir(), "cenci", "refine-runs")
	seams := refinerun.Seams{
		WindowPanes: func(string, string) ([]tmux.PaneProc, error) {
			if !w.live && !w.paneOnly {
				return nil, tmux.ErrWindowGone
			}
			return []tmux.PaneProc{{PaneID: "%1", PanePID: "100", PaneDead: "0", LaunchID: w.current()}}, nil
		},
		Panes: func(string) ([]tmux.PaneInfo, error) {
			return []tmux.PaneInfo{{SessionName: "work", WindowName: "other"}}, nil
		},
		LaunchProcesses: func(_ context.Context, _, _, launchID string) ([]sandbox.ProcTarget, error) {
			if w.live && launchID == w.current() { // paneOnly: no process yet
				return []sandbox.ProcTarget{{PID: "100", Start: "1"}}, nil
			}
			return nil, nil
		},
		RunningContainers: func(context.Context, string) ([]string, error) { return nil, nil },
		// A dead reservation never reads the real process table or runtimes.
		HostLaunch: func(context.Context, string, string) refinerun.HostScan { return refinerun.HostClear },
		Runtimes:   func() []string { return nil },
		Herdr: func(context.Context, string) herdr.Result {
			if w.live || w.paneOnly {
				return herdr.Present
			}
			return herdr.Absent
		},
		// The schema 3 Herdr evidence: one Core get returns the Core-owned identity of
		// a live terminal while the world is live (or only has its pane), and Absent
		// otherwise; the host process reads as one fixed, live process. They are the
		// same readings at Confirm and at every later check, so a Herdr run is
		// confirmed with evidence and a repeat call verifies it with no real Core.
		Terminal: func(_ context.Context, address string) (herdr.Terminal, herdr.Result) {
			// Confirm reads Core right after the launch, while the record is still the
			// reservation: the terminal Core just created is live whatever the world
			// says about a later check.
			confirming := w.hasReservation()
			if w.coreDown && !confirming {
				return herdr.Terminal{}, herdr.Unreachable
			}
			state := "live"
			if w.finished && !confirming {
				state = "finished"
			}
			if w.reusedBy != "" && !confirming {
				return herdr.Terminal{Address: address, Name: w.reusedBy, CreatedMs: rcCreatedMs + 1, Pid: rcTerminalPid + 1, State: state}, herdr.Present
			}
			if !w.live && !w.paneOnly && !w.finished && !confirming {
				return herdr.Terminal{}, herdr.Absent
			}
			return herdr.Terminal{Address: address, Name: w.terminalName, CreatedMs: rcCreatedMs, Pid: rcTerminalPid, State: state}, herdr.Present
		},
		HostProcess: func(int) refinerun.HostState {
			if w.hostGone && !w.hasReservation() {
				return refinerun.HostState{Gone: true}
			}
			return refinerun.HostState{Start: rcTerminalStart, Instance: rcCoreInstance}
		},
	}
	// A record that stores an endpoint is read through the pinned seams, which give
	// the same readings for this world's one Core.
	seams.HerdrAt = func(ctx context.Context, socket, target string) herdr.Result {
		if socket != rcCoreSocket {
			return herdr.Unreachable
		}
		return seams.Herdr(ctx, target)
	}
	seams.TerminalAt = func(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result) {
		if socket != rcCoreSocket {
			return herdr.Terminal{}, herdr.Unreachable
		}
		return seams.Terminal(ctx, address)
	}
	w.store = refinerun.New(w.storeDir, refinerun.Options{Seams: seams})
	return w
}

// hasReservation reports whether a record of the store is still a reservation, the
// state a Herdr launch's Confirm reads Core in.
func (w *rcWorld) hasReservation() bool {
	entries, err := os.ReadDir(w.storeDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if data, err := os.ReadFile(filepath.Join(w.storeDir, e.Name())); err == nil && bytes.Contains(data, []byte(`"status":"reserved"`)) {
			return true
		}
	}
	return false
}

// The fixed evidence of the world's one terminal and its host process.
const (
	rcCreatedMs     = 1700000000000
	rcTerminalPid   = 4321
	rcTerminalStart = "5000@0123abcd-0123-4abc-8def-0123456789ab"
	rcCoreInstance  = "300:4000@0123abcd-0123-4abc-8def-0123456789ab"
)

// current is the launch ID the most recent launch was given.
func (w *rcWorld) current() string {
	if len(w.issued) == 0 {
		return ""
	}
	return w.issued[len(w.issued)-1]
}

func (w *rcWorld) seams() RefineSeams {
	ids := []string{rcLaunchID1, rcLaunchID2}
	return RefineSeams{
		Store:  w.store,
		Ledger: w.ledger,
		Outcomes: func(context.Context, ticketstate.Repo, int) ticketstate.OutcomeResult {
			w.outcomeCalls++
			return w.outcome
		},
		Placement: func(agent, _ string) (string, string, error) {
			w.placementCalls++
			w.placementAgents = append(w.placementAgents, agent)
			return strings.Replace(rcContainer, "claude", agent, 1), "docker", nil
		},
		NewLaunchID: func() (string, error) {
			id := ids[len(w.issued)%len(ids)]
			w.issued = append(w.issued, id)
			return id, nil
		},
	}
}

func (w *rcWorld) opts() Opts {
	opts := noConfigOpts(w.t)
	opts.Workflow, opts.Ticket, opts.Session, opts.Dir, opts.TmuxSocket = "refine", "42", "work", w.dir, rcSocket
	opts.RemoteControl = true
	opts.Out, opts.Warn = &w.out, &w.warn
	opts.Refine = w.seams()
	return opts
}

func (w *rcWorld) run(set func(*Opts)) (RemoteResult, error) {
	w.t.Helper()
	opts := w.opts()
	if set != nil {
		set(&opts)
	}
	// The Herdr terminal Core would report is named like the run's own terminal: the
	// repo-scoped name of a numbered ticket, the bare one of any other (#1800).
	w.terminalName = opts.Ticket + "-" + opts.Workflow
	if issue, err := strconv.Atoi(opts.Ticket); err == nil && opts.Backend == "herdr" {
		w.terminalName = refinerun.Key{Repo: "acme/widgets", Issue: issue, Workflow: opts.Workflow}.TerminalName()
	}
	return RunResult(opts, w.ctrl)
}

// cenciRun turns the launch into what `cenci run refine 42` without a flag
// builds (#1703): body is the host run config, and the Remote Control request
// comes from it. flags then applies the rest of the command line; it may set
// RemoteControl or NoRemoteControl to play a flag.
func (w *rcWorld) cenciRun(body string, flags func(*Opts)) func(*Opts) {
	return func(o *Opts) {
		o.RemoteControl, o.UseConfigRemoteControl = false, true
		o.ConfigPath = writeConfigFile(w.t, body)
		if flags != nil {
			flags(o)
		}
	}
}

func (w *rcWorld) mustRun(set func(*Opts)) RemoteResult {
	w.t.Helper()
	res, err := w.run(set)
	if err != nil {
		w.t.Fatalf("RunResult: %v", err)
	}
	return res
}

func (w *rcWorld) requireWindows(want int) {
	w.t.Helper()
	if got := len(w.ctrl.idsWindows); got != want {
		w.t.Errorf("NewWindowIDs calls = %d, want %d", got, want)
	}
}

func (w *rcWorld) requireNoRecordFile() {
	w.t.Helper()
	if _, err := os.Stat(w.storeDir); !errors.Is(err, os.ErrNotExist) {
		w.t.Errorf("the refine-run store directory exists (stat err = %v), want nothing written", err)
	}
}

func requireState(t *testing.T, res RemoteResult, want RemoteState) {
	t.Helper()
	if res.State != want {
		t.Fatalf("state = %v (%s), want %v", res.State, res.Reason, want)
	}
}

// --- launch, repeat and release -------------------------------------------------

func TestRemoteFirstCallLaunchesAndRecordsTheTerminal(t *testing.T) {
	w := newRCWorld(t)

	res := w.mustRun(nil)

	requireState(t, res, StateLaunched)
	w.requireWindows(1)
	if res.Previous != PreviousNone || res.Runner != RunnerRefine || res.SessionName != rcSession || res.Repo != "acme/widgets" || res.Issue != 42 || res.Workflow != "refine" {
		t.Errorf("identity = %+v, want previous none, runner refine for %s", res, rcSession)
	}
	if res.LaunchID != rcLaunchID1 {
		t.Errorf("launchId = %q, want the ID the run was given", res.LaunchID)
	}
	if res.Terminal.Backend != "tmux" || res.Terminal.WindowID != "@1" || res.Terminal.PaneID != "%1" || res.Terminal.Socket != rcSocket || res.Terminal.Name != "42-refine" {
		t.Errorf("terminal = %+v, want the tmux window and pane tmux printed", res.Terminal)
	}
	got := w.ctrl.idsWindows[0]
	if !strings.Contains(got.cmd, "CENCI_RUN_LAUNCH_ID="+rcLaunchID1+" cenci open --") {
		t.Errorf("window command = %q, want the launch ID assigned right before the agent command", got.cmd)
	}
	if !strings.HasPrefix(got.cmd, "cd "+shellQuote(w.dir)+" && CENCI_RUN_LAUNCH_ID=") {
		t.Errorf("window command = %q, want the launch ID assignment after the cd prefix", got.cmd)
	}
	if res.Reopen == nil || !strings.Contains(*res.Reopen, rcSession) {
		t.Errorf("reopen = %v, want a line naming %s", res.Reopen, rcSession)
	}
}

func TestRemoteRepeatCallWhileActiveMakesNoWindowAndReturnsTheSameRun(t *testing.T) {
	w := newRCWorld(t)
	first := w.mustRun(nil)
	w.live = true

	again := w.mustRun(nil)

	requireState(t, again, StateActive)
	w.requireWindows(1)
	if again.SessionName != first.SessionName || again.LaunchID != first.LaunchID || again.Terminal != first.Terminal {
		t.Errorf("repeat = %+v, want the first run's session name, launch ID and terminal %+v", again, first)
	}
	if again.Previous != PreviousNone || again.Runner != RunnerRefine {
		t.Errorf("previous/runner = %q/%q, want none/refine", again.Previous, again.Runner)
	}
	if again.Reopen == nil {
		t.Fatal("reopen = null, want the app name and the attach command")
	}
	for _, want := range []string{rcSession, "tmux -S " + rcSocket, "attach", "@1"} {
		if !strings.Contains(*again.Reopen, want) {
			t.Errorf("reopen = %q, want it to contain %q", *again.Reopen, want)
		}
	}
}

func TestRemoteRunStillLaunchingIsStartingAndMakesNoSecondWindow(t *testing.T) {
	w := newRCWorld(t)
	w.mustRun(nil)
	w.paneOnly = true // the window exists but no process carries the ID yet

	res := w.mustRun(nil)

	requireState(t, res, StateStarting)
	w.requireWindows(1)
	if res.Terminal.WindowID != "@1" || res.Terminal.PaneID != "%1" || res.LaunchID != rcLaunchID1 {
		t.Errorf("starting result = %+v, want the first run's handle and launch ID", res)
	}
}

func TestRemotePreSpawnFailureReleasesTheReservationSoTheNextCallLaunches(t *testing.T) {
	w := newRCWorld(t)
	w.ctrl.newWindowErr = errors.New("tmux: no space for new window")

	_, err := w.run(nil)

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want a plain failure that does not wrap ErrWindowSpawned", err)
	}
	w.ctrl.newWindowErr = nil
	res := w.mustRun(nil)
	requireState(t, res, StateLaunched)
	if res.Previous != PreviousNone {
		t.Errorf("previous = %q, want none: the failed launch left no run behind", res.Previous)
	}
	w.requireWindows(2)
}

func TestRemoteWindowThatMayExistKeepsTheReservation(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unexpected new-window output", fmt.Errorf("tmux new-window: unexpected output: %w", tmux.ErrWindowMayExist)},
		{"timeout", fmt.Errorf("tmux new-window: %w", context.DeadlineExceeded)},
		// A launcher killed by a signal (an OOM kill, a SIGTERM) cannot prove that
		// tmux had not created the window yet.
		{"tmux killed by a signal", fmt.Errorf("tmux new-window: %w: ", exitErrorOf(t, "kill -9 $$", -1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			w.ctrl.newWindowErr = tc.err

			_, err := w.run(nil)

			if err == nil {
				t.Fatal("RunResult err = nil, want the launch failure")
			}
			w.ctrl.newWindowErr = nil
			res := w.mustRun(nil)
			requireState(t, res, StateStarting)
			if res.LaunchID != rcLaunchID1 {
				t.Errorf("launchId = %q, want the first launch's ID: its record was kept", res.LaunchID)
			}
			w.requireWindows(1)
		})
	}
}

func TestRemoteTmuxRefusalWithAnExitCodeStillReleasesTheReservation(t *testing.T) {
	w := newRCWorld(t)
	w.ctrl.newWindowErr = fmt.Errorf("tmux new-window: %w: no space for new window", exitErrorOf(t, "exit 1", 1))

	if _, err := w.run(nil); err == nil {
		t.Fatal("RunResult err = nil, want the launch failure")
	}

	w.ctrl.newWindowErr = nil
	res := w.mustRun(nil)
	requireState(t, res, StateLaunched)
	w.requireWindows(2)
}

func TestRemoteConfirmFailureAfterTheSpawnWrapsErrWindowSpawnedAndKeepsTheRecord(t *testing.T) {
	w := newRCWorld(t)
	w.ctrl.windowID = "not-a-window-id" // tmux printed ids the record cannot hold

	_, err := w.run(nil)

	if !errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want ErrWindowSpawned: the window exists", err)
	}
	w.ctrl.windowID = ""
	res := w.mustRun(nil)
	if res.State != StateStarting && res.State != StateUnknown {
		t.Errorf("state = %v, want starting or unknown, never a second launch", res.State)
	}
	w.requireWindows(1)
}

func TestRemoteAutomaticRenameFailureStillKeepsTheConfirmedRecord(t *testing.T) {
	w := newRCWorld(t)
	w.ctrl.optErrByKey = map[string]error{"automatic-rename": errors.New("tmux refused")}

	_, err := w.run(nil)

	if !errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want ErrWindowSpawned", err)
	}
	w.ctrl.optErrByKey = nil
	w.live = true
	res := w.mustRun(nil)
	requireState(t, res, StateActive)
	w.requireWindows(1)
	if res.Terminal.WindowID != "@1" {
		t.Errorf("terminal = %+v, want the confirmed window", res.Terminal)
	}
}

// --- the implement form (#1704) ----------------------------------------------------

const (
	rcImplementTerminal = "42-implement"
	rcRefineTerminal    = "42-refine"
)

// The names a tracked Herdr launch gives acme/widgets #42's terminal: repo-scoped,
// so the same issue number in two repositories never collides in Core (#1800).
var (
	rcHerdrRefineTerminal    = refinerun.Key{Repo: "acme/widgets", Issue: 42, Workflow: "refine"}.TerminalName()
	rcHerdrImplementTerminal = refinerun.Key{Repo: "acme/widgets", Issue: 42, Workflow: "implement"}.TerminalName()
)

// asImplementRun makes the Remote Control launch an implement of ticket 42.
func asImplementRun(o *Opts) { o.Workflow = "implement" }

// recordFiles counts the record files the world's store holds.
func (w *rcWorld) recordFiles() int {
	w.t.Helper()
	entries, err := os.ReadDir(w.storeDir)
	if err != nil {
		w.t.Fatalf("reading the refine-run store: %v", err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			n++
		}
	}
	return n
}

// P11/P14: an implement launch reports the implement run: workflow and runner
// implement, the implement session and terminal names, the launch ID right before
// the agent command and after the cd, and a reopen line naming the session.
func TestRemoteImplementLaunchReportsTheImplementRun(t *testing.T) {
	w := newRCWorld(t)

	res := w.mustRun(asImplementRun)

	requireState(t, res, StateLaunched)
	if res.Previous != PreviousNone || res.Runner != RunnerImplement || res.Workflow != "implement" || res.SessionName != rcImplementName || res.Repo != "acme/widgets" || res.Issue != 42 {
		t.Errorf("identity = %+v, want previous none, runner and workflow implement for %s", res, rcImplementName)
	}
	if res.Terminal.Backend != "tmux" || res.Terminal.Name != rcImplementTerminal || res.Terminal.WindowID != "@1" || res.Terminal.PaneID != "%1" {
		t.Errorf("terminal = %+v, want the tmux window named %s", res.Terminal, rcImplementTerminal)
	}
	w.requireWindows(1)
	got := w.ctrl.idsWindows[0]
	if got.name != rcImplementTerminal {
		t.Errorf("window name = %q, want %q", got.name, rcImplementTerminal)
	}
	wantPrefix := "cd " + shellQuote(w.dir) + " && CENCI_RUN_LAUNCH_ID=" + rcLaunchID1 + " CENCI_ATTENDED=1 cenci open -- "
	if !strings.HasPrefix(got.cmd, wantPrefix) {
		t.Errorf("window command = %q, want prefix %q (cd, launch ID, then the attended pin)", got.cmd, wantPrefix)
	}
	if res.Reopen == nil || !strings.Contains(*res.Reopen, rcImplementName) {
		t.Errorf("reopen = %v, want a line naming %s", res.Reopen, rcImplementName)
	}
	top, _, text := decodeKeys(t, res)
	if string(top["runner"]) != `"implement"` || string(top["workflow"]) != `"implement"` {
		t.Errorf("runner/workflow = %s/%s, want implement/implement", top["runner"], top["workflow"])
	}
	var note string
	if err := json.Unmarshal(top["nativeUrlNote"], &note); err != nil || !strings.Contains(note, rcImplementName) {
		t.Errorf("nativeUrlNote = %s, want a note naming %q", top["nativeUrlNote"], rcImplementName)
	}
	requireNoURL(t, "result", text)
}

// P14: a second implement launch while the run is active reports the same run and
// starts nothing; a run still starting says so.
func TestRemoteImplementRepeatCallReturnsTheSameRunWithoutASecondWindow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state RemoteState
		arm   func(w *rcWorld)
	}{
		{"active", StateActive, func(w *rcWorld) { w.live = true }},
		{"starting", StateStarting, func(w *rcWorld) { w.paneOnly = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			first := w.mustRun(asImplementRun)
			tc.arm(w)

			again := w.mustRun(asImplementRun)

			requireState(t, again, tc.state)
			w.requireWindows(1)
			if again.SessionName != rcImplementName || again.Runner != RunnerImplement || again.Workflow != "implement" ||
				again.LaunchID != first.LaunchID || again.Terminal != first.Terminal || again.Terminal.Name != rcImplementTerminal {
				t.Errorf("repeat = %+v, want the first run's identity, launch ID and terminal %+v", again, first)
			}
			if again.Reopen == nil || !strings.Contains(*again.Reopen, rcImplementName) || !strings.Contains(*again.Reopen, "attach") {
				t.Errorf("reopen = %v, want the app name and the attach command", again.Reopen)
			}
		})
	}
}

// P14: a dispatch worker holding the issue, and a state that cannot be proven,
// are reported under the implement identity.
func TestRemoteImplementWorkerAndUnknownResultsCarryTheImplementIdentity(t *testing.T) {
	t.Run("worker", func(t *testing.T) {
		w := newRCWorld(t)
		w.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{{Kind: capacity.KindImplement, Repo: "acme/widgets", Ticket: 42}}}

		res := w.mustRun(asImplementRun)

		requireState(t, res, StateActive)
		if res.Runner != RunnerWorker || res.Workflow != "implement" || res.SessionName != rcImplementName || res.Reopen != nil {
			t.Errorf("worker result = %+v, want runner worker, workflow implement, session %q and no reopen", res, rcImplementName)
		}
		w.requireWindows(0)
		w.requireNoRecordFile()
	})
	t.Run("unknown", func(t *testing.T) {
		w := newRCWorld(t)
		w.ledger.err = capacity.ErrCorrupt

		res, err := w.run(asImplementRun)

		if err != nil {
			t.Fatalf("RunResult err = %v, want an unknown result, not an error", err)
		}
		requireState(t, res, StateUnknown)
		if res.Workflow != "implement" || res.SessionName != rcImplementName || res.Terminal.Name != rcImplementTerminal {
			t.Errorf("unknown result = %+v, want the implement identity and terminal name", res)
		}
		if res.Recovery == nil || !strings.Contains(*res.Recovery, `"`+rcImplementTerminal+`"`) {
			t.Errorf("recovery = %v, want it to name the terminal %q", res.Recovery, rcImplementTerminal)
		}
		w.requireWindows(0)
	})
}

// P14: a refine run and an implement run of one ticket use different record files,
// run names and session names. An active run of one never blocks the other, and
// neither launch reports the other run.
func TestRemoteRefineAndImplementRunsOfOneTicketDoNotBlockEachOther(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		first, second            func(*Opts)
		secondSession, secondRun string
		secondRunner             string // the Runner the second launch reports
	}{
		{"refine active, then implement", nil, asImplementRun, rcImplementName, rcImplementTerminal, RunnerImplement},
		{"implement active, then refine", asImplementRun, nil, rcSession, rcRefineTerminal, RunnerRefine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			first := w.mustRun(tc.first)
			requireState(t, first, StateLaunched)
			w.live = true // the first run is up and its agent is running

			second := w.mustRun(tc.second)

			requireState(t, second, StateLaunched)
			if second.Previous != PreviousNone || second.Runner != tc.secondRunner || second.SessionName != tc.secondSession || second.Terminal.Name != tc.secondRun {
				t.Errorf("second launch = %+v, want a fresh %s run named %q in terminal %q", second, tc.secondRunner, tc.secondSession, tc.secondRun)
			}
			if second.LaunchID == first.LaunchID || second.SessionName == first.SessionName || second.Terminal.Name == first.Terminal.Name {
				t.Errorf("second launch %+v shares an identity with the first %+v", second, first)
			}
			w.requireWindows(2)
			if got := w.recordFiles(); got != 2 {
				t.Errorf("record files = %d, want one per workflow", got)
			}
		})
	}
}

// P11 on Herdr: the terminal is named <n>-implement-<repo digest> (--name and
// --label) and the result carries the implement identity and the address.
func TestRemoteHerdrImplementLaunchNamesTheImplementTerminal(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)

	res, err := h.run(asImplementRun)

	if err != nil {
		t.Fatalf("RunResult: %v", err)
	}
	requireState(t, res, StateLaunched)
	if res.Runner != RunnerImplement || res.Workflow != "implement" || res.SessionName != rcImplementName ||
		res.Terminal.Backend != "herdr" || res.Terminal.Address != "t1a2" || res.Terminal.Name != rcHerdrImplementTerminal {
		t.Errorf("result = %+v, want the implement run at address t1a2 named %s", res, rcHerdrImplementTerminal)
	}
	calls := h.calls()
	if len(calls) != 1 {
		t.Fatalf("herdr-core calls = %v, want one run", calls)
	}
	if i := slices.Index(calls[0], "--name"); i < 0 || calls[0][i+1] != rcHerdrImplementTerminal {
		t.Errorf("argv = %v, want --name %s", calls[0], rcHerdrImplementTerminal)
	}
	if !slices.Contains(calls[0], "cenci="+rcHerdrImplementTerminal) {
		t.Errorf("argv = %v, want --label cenci=%s", calls[0], rcHerdrImplementTerminal)
	}
	if !slices.Contains(calls[0], "--remote-control="+rcImplementName) {
		t.Errorf("argv = %v, want the agent argv to carry the implement session name", calls[0])
	}
}

// --- ownership by a dispatch worker ----------------------------------------------

func TestRemoteLedgerEntryForTheSameIssueIsActiveForAWorker(t *testing.T) {
	for _, repo := range []string{"acme/widgets", "ACME/Widgets"} {
		t.Run(repo, func(t *testing.T) {
			w := newRCWorld(t)
			w.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{{Kind: capacity.KindImplement, Repo: repo, Ticket: 42}}}

			res := w.mustRun(nil)

			requireState(t, res, StateActive)
			if res.Runner != RunnerWorker {
				t.Errorf("runner = %q, want worker", res.Runner)
			}
			w.requireWindows(0)
			w.requireNoRecordFile()
			if res.Reopen != nil {
				t.Errorf("reopen = %q, want null: a worker has no terminal cenci can name", *res.Reopen)
			}
			if res.SessionName != rcSession {
				t.Errorf("sessionName = %q, want %q", res.SessionName, rcSession)
			}
		})
	}
	// An ordinary Herdr Core launch goes through the same admit() (#1800).
	t.Run("ordinary herdr", func(t *testing.T) {
		h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
		h.ordinary = true
		h.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{{Kind: capacity.KindImplement, Repo: "acme/widgets", Ticket: 42}}}

		res := h.mustRun()

		requireState(t, res, StateActive)
		if res.Runner != RunnerWorker {
			t.Errorf("runner = %q, want worker", res.Runner)
		}
		if calls := h.calls(); len(calls) != 0 {
			t.Errorf("herdr-core calls = %v, want none: a worker already owns the issue", calls)
		}
		h.requireNoRecordFile()
	})
}

func TestRemoteLedgerEntriesForOtherWorkLaunch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry capacity.Entry
	}{
		{"another issue of the same repository", capacity.Entry{Repo: "acme/widgets", Ticket: 43}},
		{"the same number in another repository", capacity.Entry{Repo: "acme/gadgets", Ticket: 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			tc.entry.Kind = capacity.KindImplement
			w.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{tc.entry}}

			res := w.mustRun(nil)

			requireState(t, res, StateLaunched)
			w.requireWindows(1)
		})
	}
}

func TestRemoteUnreadableLedgerIsUnknownAndLaunchesNothing(t *testing.T) {
	w := newRCWorld(t)
	w.ledger.err = capacity.ErrCorrupt

	res, err := w.run(nil)

	if err != nil {
		t.Fatalf("RunResult err = %v, want an unknown result, not an error", err)
	}
	requireState(t, res, StateUnknown)
	w.requireWindows(0)
	w.requireNoRecordFile()
	if res.Recovery == nil || *res.Recovery == "" {
		t.Error("recovery = null, want the instruction for an unknown run")
	}
	if res.Reason == "" {
		t.Error("reason is empty, want a fixed explanation for the human output")
	}
}

// --- a finished run -------------------------------------------------------------

func TestRemoteFinishedRunIsRelaunchedWithThePreviousOutcome(t *testing.T) {
	for _, tc := range []struct {
		outcome ticketstate.Outcome
		want    string
	}{
		{ticketstate.OutcomeOpen, "open"},
		{ticketstate.OutcomeIssueClosed, "closed"},
		{ticketstate.OutcomePRMerged, "closed"},
		{ticketstate.OutcomePRClosedUnmerged, "closed"},
	} {
		t.Run(tc.outcome.String(), func(t *testing.T) {
			w := newRCWorld(t)
			w.mustRun(nil)
			w.live = false // the window and every process of the first run are gone
			w.outcome = ticketstate.OutcomeResult{Outcome: tc.outcome}

			res := w.mustRun(nil)

			requireState(t, res, StateLaunched)
			if res.Previous != PreviousFinished {
				t.Errorf("previous = %q, want finished", res.Previous)
			}
			if res.TicketState == nil || *res.TicketState != tc.want {
				t.Errorf("ticketState = %v, want %q", res.TicketState, tc.want)
			}
			if res.LaunchID != rcLaunchID2 {
				t.Errorf("launchId = %q, want a new launch ID", res.LaunchID)
			}
			w.requireWindows(2)
			if w.outcomeCalls != 1 {
				t.Errorf("outcome reads = %d, want one after the confirmed exit", w.outcomeCalls)
			}
		})
	}
}

func TestRemoteFirstLaunchNeverReadsTheTicketState(t *testing.T) {
	w := newRCWorld(t)

	res := w.mustRun(nil)

	if w.outcomeCalls != 0 || res.TicketState != nil {
		t.Errorf("outcome reads = %d, ticketState = %v, want no read and null for a first launch", w.outcomeCalls, res.TicketState)
	}
}

func TestRemoteUnreadableOutcomeAfterAConfirmedExitIsUnknownAndLaunchesNothing(t *testing.T) {
	w := newRCWorld(t)
	w.mustRun(nil)
	w.live = false
	w.outcome = ticketstate.OutcomeResult{Err: errors.New("gh: timeout")}

	res, err := w.run(nil)

	if err != nil {
		t.Fatalf("RunResult err = %v, want an unknown result, not an error", err)
	}
	requireState(t, res, StateUnknown)
	w.requireWindows(1)
	if res.Recovery == nil {
		t.Error("recovery = null, want the instruction for an unknown run")
	}
	if strings.Contains(res.Reason, "timeout") {
		t.Errorf("reason = %q, want a fixed reason that never echoes the probe's error", res.Reason)
	}
}

// --- what a run without the opt-in or a dry run never does ----------------------

func TestRemoteDryRunWritesNoRecordAndCallsNothing(t *testing.T) {
	w := newRCWorld(t)

	res, err := w.run(func(o *Opts) { o.DryRun = true })

	if err != nil {
		t.Fatalf("RunResult: %v", err)
	}
	if res.State != StateUnknown || res.SessionName != "" {
		t.Errorf("result = %+v, want the zero result: a dry run has no state", res)
	}
	w.requireWindows(0)
	w.requireNoRecordFile()
	if w.ledger.peeks != 0 || w.placementCalls != 0 || len(w.issued) != 0 {
		t.Errorf("ledger peeks = %d, placement calls = %d, launch IDs = %d, want none", w.ledger.peeks, w.placementCalls, len(w.issued))
	}
	if !strings.Contains(w.out.String(), "window:  42-refine") || !strings.Contains(w.out.String(), "remote-control: requested") {
		t.Errorf("dry-run output = %q, want the #1645 resolution lines", w.out.String())
	}
	if strings.Contains(w.out.String(), "CENCI_RUN_LAUNCH_ID") {
		t.Errorf("dry-run output = %q, want no launch ID: nothing is reserved", w.out.String())
	}
}

func TestRemoteRunWithoutRemoteControlNeverTouchesTheStoreOrNewWindowIDs(t *testing.T) {
	w := newRCWorld(t)
	w.mustRun(nil) // a refine run exists and is recorded
	w.live = true

	res, err := w.run(func(o *Opts) { o.RemoteControl = false })

	if err != nil {
		t.Fatalf("RunResult: %v", err)
	}
	if res.State != StateUnknown || res.SessionName != "" {
		t.Errorf("result = %+v, want the zero result for a run without Remote Control", res)
	}
	w.requireWindows(1) // only the Remote Control launch used NewWindowIDs
	if len(w.ctrl.windows) != 2 {
		t.Errorf("windows = %+v, want the plain run launched beside the recorded one", w.ctrl.windows)
	}
	if strings.Contains(w.ctrl.windows[1].cmd, "CENCI_RUN_LAUNCH_ID") {
		t.Errorf("plain command = %q, want no launch ID", w.ctrl.windows[1].cmd)
	}
	if w.ledger.peeks != 1 {
		t.Errorf("ledger peeks = %d, want only the Remote Control run's", w.ledger.peeks)
	}
}

func TestRemoteRunWithoutRemoteControlLeavesTheStateDirectoryAlone(t *testing.T) {
	unpinAttended(t)
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	dir := rcRepo(t, "repo", rcWidgetsOrigin)
	ctrl := &mockCtrl{session: "work"}
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Session, opts.Dir = "refine", "42", "work", dir

	if err := Run(opts, ctrl); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(ctrl.idsWindows) != 0 || len(ctrl.windows) != 1 {
		t.Errorf("windows = %+v (ids: %+v), want one plain NewWindow", ctrl.windows, ctrl.idsWindows)
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 0 {
		t.Errorf("state directory = %v (err %v), want it untouched", entries, err)
	}
}

func TestRemoteMissingPlacementResolverIsAPlainPreSpawnFailure(t *testing.T) {
	w := newRCWorld(t)

	_, err := w.run(func(o *Opts) { o.Refine.Placement = nil })

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want a plain failure before anything is reserved", err)
	}
	w.requireWindows(0)
	w.requireNoRecordFile()
}

func TestRemoteInvalidPlacementIsAPlainPreSpawnFailureAndReservesNothing(t *testing.T) {
	for _, tc := range []struct{ name, container, runtime string }{
		{"container name", "not a sandbox container", "docker"},
		{"empty container name", "", "docker"},
		{"runtime", rcContainer, "lxc"},
		{"empty runtime", rcContainer, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)

			_, err := w.run(func(o *Opts) {
				o.Refine.Placement = func(string, string) (string, string, error) { return tc.container, tc.runtime, nil }
			})

			if err == nil || errors.Is(err, ErrWindowSpawned) {
				t.Fatalf("RunResult err = %v, want a plain failure: Confirm would refuse the placement after the window exists", err)
			}
			if tc.container != "" && strings.Contains(err.Error(), tc.container) || tc.runtime != "" && strings.Contains(err.Error(), tc.runtime) {
				t.Errorf("RunResult err = %q, want it to echo neither the container nor the runtime", err)
			}
			w.requireWindows(0)
			w.requireNoRecordFile()
			if len(w.issued) != 0 {
				t.Errorf("launch IDs issued = %d, want none: nothing is reserved", len(w.issued))
			}
		})
	}
}

func TestRemoteStoreErrorIsUnknownEvenWhenTheResultClaimsFresh(t *testing.T) {
	for _, tc := range []struct {
		name         string
		lookupErr    error
		reserveErr   error
		wantReserves int
	}{
		{"lookup", errors.New("store: lookup failed"), nil, 0},
		{"reserve", nil, errors.New("store: reserve failed"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)
			store := &failingStore{Store: w.store, lookupErr: tc.lookupErr, reserveErr: tc.reserveErr}

			res, err := w.run(func(o *Opts) { o.Refine.Store = store })

			if err != nil {
				t.Fatalf("RunResult err = %v, want an unknown result, not an error", err)
			}
			requireState(t, res, StateUnknown)
			w.requireWindows(0)
			if store.reserves != tc.wantReserves {
				t.Errorf("Reserve calls = %d, want %d", store.reserves, tc.wantReserves)
			}
			if res.Recovery == nil || res.Reason == "" {
				t.Errorf("recovery = %v, reason = %q, want the recovery instruction and a fixed reason", res.Recovery, res.Reason)
			}
			if strings.Contains(res.Reason, "failed") {
				t.Errorf("reason = %q, want a fixed reason that never echoes the store's error", res.Reason)
			}
		})
	}
}

func TestRemotePlacementFailureReservesNothing(t *testing.T) {
	w := newRCWorld(t)

	_, err := w.run(func(o *Opts) {
		o.Refine.Placement = func(string, string) (string, string, error) { return "", "", errors.New("podman: not found") }
	})

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want a plain failure", err)
	}
	w.requireWindows(0)
	w.requireNoRecordFile()
}

// --- the JSON shape ------------------------------------------------------------

var rcTopLevelKeys = []string{
	"state", "previous", "runner", "repo", "issue", "workflow", "sessionName", "terminal",
	"ticketState", "reopen", "recovery", "nativeUrl", "nativeUrlNote", "launchId", "requestedBy", "verdict",
}

var rcTerminalKeys = []string{"backend", "name", "socket", "session", "windowId", "paneId", "address"}

func decodeKeys(t *testing.T, res RemoteResult) (map[string]json.RawMessage, map[string]json.RawMessage, string) {
	t.Helper()
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var terminal map[string]json.RawMessage
	if err := json.Unmarshal(top["terminal"], &terminal); err != nil {
		t.Fatalf("unmarshal terminal: %v", err)
	}
	return top, terminal, string(data)
}

func keysOf(m map[string]json.RawMessage) []string { return slices.Sorted(maps.Keys(m)) }

// rcStateCase is one of the five results a Remote Control launch returns; setup
// reaches it by calling w.run with set as the launch's flags and config.
type rcStateCase struct {
	name  string
	state RemoteState
	setup func(w *rcWorld, set func(*Opts)) RemoteResult
}

func rcStateCases() []rcStateCase {
	return []rcStateCase{
		{"launched", StateLaunched, func(w *rcWorld, set func(*Opts)) RemoteResult { return w.mustRun(set) }},
		{"active", StateActive, func(w *rcWorld, set func(*Opts)) RemoteResult {
			w.mustRun(set)
			w.live = true
			return w.mustRun(set)
		}},
		{"starting", StateStarting, func(w *rcWorld, set func(*Opts)) RemoteResult {
			w.mustRun(set)
			w.paneOnly = true // the pane exists, nothing carries the launch ID yet
			return w.mustRun(set)
		}},
		{"worker", StateActive, func(w *rcWorld, set func(*Opts)) RemoteResult {
			w.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{{Kind: capacity.KindImplement, Repo: "acme/widgets", Ticket: 42}}}
			return w.mustRun(set)
		}},
		{"unknown", StateUnknown, func(w *rcWorld, set func(*Opts)) RemoteResult {
			w.ledger.err = capacity.ErrCorrupt
			res, _ := w.run(set)
			return res
		}},
	}
}

// #1703 P7: requestedBy names who asked for Remote Control in every state: flag
// for --remote-control, config for a request taken from remoteControl.refine.
func TestRemoteResultRequestedByNamesTheRequesterInEveryState(t *testing.T) {
	for _, via := range []struct {
		name string
		want string
		set  func(w *rcWorld) func(*Opts)
	}{
		{"flag", RequestedByFlag, func(*rcWorld) func(*Opts) { return nil }},
		{"config", RequestedByConfig, func(w *rcWorld) func(*Opts) {
			return w.cenciRun(`{"remoteControl":{"refine":true}}`, nil)
		}},
	} {
		for _, tc := range rcStateCases() {
			t.Run(via.name+"/"+tc.name, func(t *testing.T) {
				w := newRCWorld(t)
				set := via.set(w)

				res := tc.setup(w, set)

				requireState(t, res, tc.state)
				if res.RequestedBy != via.want {
					t.Errorf("requestedBy = %q, want %q", res.RequestedBy, via.want)
				}
				top, _, _ := decodeKeys(t, res)
				if got := string(top["requestedBy"]); got != `"`+via.want+`"` {
					t.Errorf("requestedBy key = %s, want %q", got, via.want)
				}
			})
		}
	}
}

func TestRemoteResultJSONHasTheExactKeySetAndNoURLInEveryState(t *testing.T) {
	wantTop := slices.Sorted(slices.Values(rcTopLevelKeys))
	wantTerminal := slices.Sorted(slices.Values(rcTerminalKeys))
	for _, tc := range rcStateCases() {
		t.Run(tc.name, func(t *testing.T) {
			w := newRCWorld(t)

			res := tc.setup(w, nil)

			requireState(t, res, tc.state)
			top, terminal, text := decodeKeys(t, res)
			if got := keysOf(top); !slices.Equal(got, wantTop) {
				t.Errorf("keys = %v, want %v", got, wantTop)
			}
			if got := keysOf(terminal); !slices.Equal(got, wantTerminal) {
				t.Errorf("terminal keys = %v, want %v", got, wantTerminal)
			}
			if string(top["nativeUrl"]) != "null" {
				t.Errorf("nativeUrl = %s, want null", top["nativeUrl"])
			}
			var note string
			if err := json.Unmarshal(top["nativeUrlNote"], &note); err != nil || !strings.Contains(note, rcSession) {
				t.Errorf("nativeUrlNote = %s, want a note naming %q", top["nativeUrlNote"], rcSession)
			}
			if strings.Contains(text, "https://") || strings.Contains(text, "http://") {
				t.Errorf("result %s carries a URL", text)
			}
			if tc.state == StateUnknown {
				if string(top["recovery"]) == "null" {
					t.Error("recovery = null for an unknown result")
				}
			} else if string(top["recovery"]) != "null" {
				t.Errorf("recovery = %s, want null for %s", top["recovery"], tc.name)
			}
			if tc.name == "worker" || tc.name == "unknown" {
				if string(top["reopen"]) != "null" {
					t.Errorf("reopen = %s, want null", top["reopen"])
				}
			}
			if string(top["ticketState"]) != "null" {
				t.Errorf("ticketState = %s, want null: nothing was re-read", top["ticketState"])
			}
		})
	}
}

func TestRemoteStateNamesAreTheDocumentedFour(t *testing.T) {
	for state, want := range map[RemoteState]string{
		StateLaunched: "launched", StateActive: "active", StateStarting: "starting", StateUnknown: "unknown",
	} {
		if got := state.String(); got != want {
			t.Errorf("%d renders %q, want %q", int(state), got, want)
		}
	}
	var zero RemoteState
	if zero != StateUnknown {
		t.Errorf("the zero state = %v, want unknown so an unset result fails closed", zero)
	}
}

// --- Herdr ---------------------------------------------------------------------

// herdrWorld puts a fake `herdr-core` and a fake `cenci` first on PATH. The fake
// herdr-core logs its argv (one argument per line, calls separated by "---") and
// answers `run` with the receipt, exit code and output the test chose.
type herdrWorld struct {
	*rcWorld
	log string
	// bin holds the fake executables on PATH.
	bin string
	// ordinary makes every run a plain `cenci run` launch, with no Remote Control
	// request, instead of the default Remote Control one.
	ordinary bool
}

func newHerdrWorld(t *testing.T, receipt string, exitCode int) *herdrWorld {
	t.Helper()
	return newHerdrWorldScript(t, fmt.Sprintf("printf '%%s' %q\nexit %d\n", receipt, exitCode))
}

// newHerdrWorldScript is a world whose fake herdr-core runs tail (shell) after
// logging its argv.
func newHerdrWorldScript(t *testing.T, tail string) *herdrWorld {
	t.Helper()
	w := newRCWorld(t)
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "herdr-calls.log")
	script := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do printf '%%s\\n' \"$a\" >> %q; done\nprintf -- '---\\n' >> %q\n%s",
		log, log, tail)
	for name, body := range map[string]string{"herdr-core": script, "cenci": "#!/bin/sh\nexit 0\n", "claude": "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &herdrWorld{rcWorld: w, log: log, bin: bin}
}

// calls returns the argv of each herdr-core invocation, in order.
func (h *herdrWorld) calls() [][]string {
	h.t.Helper()
	data, err := os.ReadFile(h.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	var calls [][]string
	for _, chunk := range strings.Split(strings.TrimRight(string(data), "\n"), "---\n") {
		if chunk = strings.TrimRight(chunk, "\n"); chunk != "" {
			calls = append(calls, strings.Split(chunk, "\n"))
		}
	}
	return calls
}

func (h *herdrWorld) run(set func(*Opts)) (RemoteResult, error) {
	return h.rcWorld.run(func(o *Opts) {
		o.Backend, o.Session, o.TmuxSocket = "herdr", "", ""
		o.RemoteControl = !h.ordinary
		if set != nil {
			set(o)
		}
	})
}

func (h *herdrWorld) mustRun() RemoteResult {
	h.t.Helper()
	res, err := h.run(nil)
	if err != nil {
		h.t.Fatalf("RunResult: %v", err)
	}
	return res
}

func TestRemoteHerdrLaunchNamesTheTerminalPassesTheLaunchIDAndConfirmsTheAddress(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)

	res := h.mustRun()

	requireState(t, res, StateLaunched)
	if res.Terminal.Backend != "herdr" || res.Terminal.Address != "t1a2" || res.Terminal.WindowID != "" || res.Terminal.PaneID != "" {
		t.Errorf("terminal = %+v, want the Herdr address only", res.Terminal)
	}
	calls := h.calls()
	if len(calls) != 1 {
		t.Fatalf("herdr-core calls = %v, want one run", calls)
	}
	argv := calls[0]
	if i := slices.Index(argv, "--name"); i < 0 || argv[i+1] != rcHerdrRefineTerminal {
		t.Errorf("argv = %v, want --name %s so a dead reserver's terminal can be found", argv, rcHerdrRefineTerminal)
	}
	if !slices.Contains(argv, "cenci="+rcHerdrRefineTerminal) {
		t.Errorf("argv = %v, want --label cenci=%s, the same repo-scoped name", argv, rcHerdrRefineTerminal)
	}
	if i := slices.Index(argv, "cenci-run"); i < 0 || argv[i+3] != rcLaunchID1 {
		t.Errorf("argv = %v, want the launch ID as the third positional after cenci-run", argv)
	}
	if got := h.out.String(); got != "t1a2\n" {
		t.Errorf("stdout = %q, want the address printed once, after the confirm", got)
	}
}

func TestRemoteHerdrRepeatCallReturnsTheSameAddressWithoutASecondRun(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	first := h.mustRun()
	h.live = true

	again := h.mustRun()

	requireState(t, again, StateActive)
	if again.Terminal != first.Terminal || again.LaunchID != first.LaunchID {
		t.Errorf("repeat = %+v, want the first run's terminal and launch ID %+v", again, first)
	}
	if len(h.calls()) != 1 {
		t.Errorf("herdr-core calls = %v, want exactly one run", h.calls())
	}
	if again.Reopen == nil || !strings.Contains(*again.Reopen, "herdr-core attach t1a2") {
		t.Errorf("reopen = %v, want the herdr-core attach command", again.Reopen)
	}
}

func TestRemoteHerdrNonZeroExitReleasesTheReservation(t *testing.T) {
	h := newHerdrWorld(t, ``, 1)

	_, err := h.run(nil)

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want a plain launch failure", err)
	}
	_, err = h.run(nil)
	if err == nil {
		t.Fatal("second RunResult err = nil, want the same launch failure")
	}
	if got := h.runCalls(); got != 2 {
		t.Errorf("herdr-core run calls = %d, want 2: the released reservation lets the next call launch", got)
	}
}

// runCalls counts the herdr-core invocations that launch a terminal. A refused
// launch is followed by a read (get) that finds out why, so a test of the
// reservation counts only the launches.
func (h *herdrWorld) runCalls() int {
	h.t.Helper()
	n := 0
	for _, c := range h.calls() {
		if len(c) > 1 && c[0] == "--json" && c[1] == "run" {
			n++
		}
	}
	return n
}

// newHerdrRefusingWorld is a world whose herdr-core refuses every `run` with exit 1
// and the stderr line herdrRefusalStderr, and answers `get` with getTail (shell).
func newHerdrRefusingWorld(t *testing.T, getTail string) *herdrWorld {
	t.Helper()
	return newHerdrWorldScript(t, "case \"$1\" in\nget)\n"+getTail+"\n;;\nesac\necho '"+herdrRefusalStderr+"' >&2\nexit 1\n")
}

const (
	herdrRefusalStderr = "herdr-core: refused the launch"
	herdrGetPresent    = `printf '{"address":"t9"}\n'; exit 0`
)

var (
	herdrNamedRefusal = fmt.Sprintf(`the Herdr terminal name %q is already used by a live Herdr Core terminal; close that terminal, or rerun with --backend tmux`, rcHerdrRefineTerminal)
	herdrLaunchFailed = fmt.Sprintf(`launching Herdr terminal %q:`, rcHerdrRefineTerminal)
)

// #1669: when herdr-core refuses the launch and a live terminal holds the name,
// the failure names the cause and the fix, Core's own stderr is not also printed
// (the command prints one line), and the reservation is released.
func TestRemoteHerdrRefusalOfALiveTerminalNameIsNamedAndReleasesTheReservation(t *testing.T) {
	h := newHerdrRefusingWorld(t, herdrGetPresent)

	_, err := h.run(nil)

	if err == nil || err.Error() != herdrNamedRefusal {
		t.Fatalf("RunResult err = %v, want %q", err, herdrNamedRefusal)
	}
	if errors.Is(err, ErrWindowSpawned) {
		t.Errorf("RunResult err = %v, want a plain refusal: no terminal was created", err)
	}
	if h.warn.Len() != 0 {
		t.Errorf("warn = %q, want none: Core's stderr is dropped for the proven duplicate", h.warn.String())
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout = %q, want no address for a refused launch", h.out.String())
	}
	_, err = h.run(nil)
	if err == nil || err.Error() != herdrNamedRefusal {
		t.Errorf("second RunResult err = %v, want the same refusal", err)
	}
	if got := h.runCalls(); got != 2 {
		t.Errorf("herdr-core run calls = %d, want 2: the released reservation lets the next call launch", got)
	}
}

// A refusal is named only when Core proves a live terminal holds the name: an
// absent terminal or an unreadable Core keeps the launch error, Core's stderr and
// the release exactly as before.
func TestRemoteHerdrRefusalWithoutAProvenLiveTerminalKeepsTheLaunchError(t *testing.T) {
	for name, get := range map[string]string{
		"absent":      "exit 3",
		"unreachable": "exit 9",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHerdrRefusingWorld(t, get)

			_, err := h.run(nil)

			if err == nil || !strings.HasPrefix(err.Error(), herdrLaunchFailed) {
				t.Fatalf("RunResult err = %v, want the launch error", err)
			}
			if strings.Contains(err.Error(), "already used") {
				t.Errorf("RunResult err = %v, want no duplicate-name claim without proof", err)
			}
			if !strings.Contains(h.warn.String(), herdrRefusalStderr) {
				t.Errorf("warn = %q, want Core's stderr %q kept", h.warn.String(), herdrRefusalStderr)
			}
			if _, err := h.run(nil); err == nil {
				t.Error("second RunResult err = nil, want the launch error again")
			}
			if got := h.runCalls(); got != 2 {
				t.Errorf("herdr-core run calls = %d, want 2: the released reservation lets the next call launch", got)
			}
		})
	}
}

// Core's stderr is held only up to a cap; past it the text streams, so a launch
// that writes a lot is never withheld.
func TestRemoteHerdrCoreStderrPastTheHoldCapIsStreamed(t *testing.T) {
	const written = 100_000
	h := newHerdrWorldScript(t, fmt.Sprintf("case \"$1\" in\nget) exit 3 ;;\nesac\nhead -c %d /dev/zero | tr '\\000' x >&2\nexit 1\n", written))

	_, err := h.run(nil)

	if err == nil || !strings.HasPrefix(err.Error(), herdrLaunchFailed) {
		t.Fatalf("RunResult err = %v, want the launch error", err)
	}
	if got := h.warn.Len(); got != written {
		t.Errorf("warn holds %d bytes, want all %d of Core's stderr", got, written)
	}
}

// A plain launch (no reservation, so no Remote Control) never probes and keeps
// streaming Core's stderr: the duplicate-name refusal is Remote Control only.
func TestRemoteHerdrPlainLaunchNeverProbesAndStreamsCoreStderr(t *testing.T) {
	h := newHerdrRefusingWorld(t, herdrGetPresent)
	opts := h.opts()
	opts.Backend = "herdr"

	err := launchHerdr(opts, "42-refine", []string{"cenci", "open"}, "", "built-in", remoteRequest{}, "42", "claude", &h.out, func() {}, nil)

	if err == nil || !strings.HasPrefix(err.Error(), `launching Herdr terminal "42-refine":`) {
		t.Fatalf("launchHerdr err = %v, want the launch error", err)
	}
	if !strings.Contains(h.warn.String(), herdrRefusalStderr) {
		t.Errorf("warn = %q, want Core's stderr streamed", h.warn.String())
	}
	for _, c := range h.calls() {
		if len(c) > 0 && c[0] == "get" {
			t.Errorf("herdr-core call %v: a plain launch must not probe", c)
		}
	}
}

func TestRemoteHerdrLauncherThatCannotStartReleasesTheReservation(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	path, err := exec.LookPath("herdr-core")
	if err != nil {
		t.Fatal(err)
	}
	// An interpreter that does not exist: LookPath finds the file, exec fails, so
	// herdr-core never ran and no terminal was created.
	if err := os.WriteFile(path, []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err = h.run(nil)

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want a plain launch failure", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' '{\"address\":\"t1a2\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := h.mustRun()
	requireState(t, res, StateLaunched)
	if res.Terminal.Address != "t1a2" {
		t.Errorf("terminal = %+v, want the terminal of the second launch: the first reservation was released", res.Terminal)
	}
}

// requireHerdrUnknownStatusKeepsTheRecord is the shared assertion for a launch
// whose herdr-core outcome is unknowable: a terminal may exist, so the call fails
// with wantErr without releasing, prints no address, and the next call neither
// launches nor reports the run as released.
func requireHerdrUnknownStatusKeepsTheRecord(t *testing.T, h *herdrWorld, wantErr string) {
	t.Helper()

	res, err := h.run(nil)

	if err == nil || errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want the unknown-launch-status failure", err)
	}
	if !strings.Contains(err.Error(), wantErr) {
		t.Errorf("RunResult err = %v, want %q", err, wantErr)
	}
	if res.State == StateLaunched {
		t.Errorf("state = %v, want no launched result for an unconfirmed launch", res.State)
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout = %q, want no address before the run is confirmed", h.out.String())
	}
	entries, readErr := os.ReadDir(h.storeDir)
	if readErr != nil || len(entries) == 0 {
		t.Fatalf("store directory entries = %v (err %v), want the kept record", entries, readErr)
	}
	again := h.mustRun()
	if again.State != StateStarting && again.State != StateUnknown {
		t.Errorf("next call state = %v, want starting or unknown", again.State)
	}
	if got := len(h.calls()); got != 1 {
		t.Errorf("herdr-core calls = %d, want 1: a terminal may exist, so nothing launches again", got)
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout = %q, want still no address", h.out.String())
	}
}

// Every Core launch keeps its record when Confirm fails after the terminal exists
// (#1800), Remote Control or not.
func TestRemoteHerdrOrdinaryConfirmFailureKeepsTheRecord(t *testing.T) {
	for _, ordinary := range []bool{false, true} {
		t.Run(fmt.Sprintf("ordinary=%v", ordinary), func(t *testing.T) {
			// herdr-core succeeds and prints a valid receipt, but leaves the reserved
			// record group- and other-writable, which the store refuses to read: Confirm
			// fails after the terminal exists.
			h := newHerdrWorldScript(t, "chmod 666 \"$RC_STORE_DIR\"/*.json\nprintf '%s' '{\"address\":\"t1a2\"}'\nexit 0\n")
			h.ordinary = ordinary
			t.Setenv("RC_STORE_DIR", h.storeDir)

			_, err := h.run(nil)

			if !errors.Is(err, ErrWindowSpawned) {
				t.Fatalf("RunResult err = %v, want ErrWindowSpawned: the terminal exists", err)
			}
			if h.out.Len() != 0 {
				t.Errorf("stdout = %q, want no address: it is printed only after Confirm succeeds", h.out.String())
			}
			entries, readErr := os.ReadDir(h.storeDir)
			if readErr != nil || !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasSuffix(e.Name(), ".json") }) {
				t.Fatalf("store directory entries = %v (err %v), want the kept record", entries, readErr)
			}
			again := h.mustRun()
			if again.State != StateStarting && again.State != StateUnknown {
				t.Errorf("next call state = %v, want starting or unknown, never a second launch", again.State)
			}
			if got := len(h.calls()); got != 1 {
				t.Errorf("herdr-core calls = %d, want 1: a terminal exists, so nothing launches again", got)
			}
			if h.out.Len() != 0 {
				t.Errorf("stdout = %q, want still no address", h.out.String())
			}
		})
	}
}

// A launch whose herdr-core outcome is unknowable keeps its reservation: a timeout,
// a WaitDelay kill, a signal-killed launcher and an unreadable receipt, for a Remote
// Control launch and an ordinary one alike (#1800).
func TestRemoteHerdrOrdinaryLaunchUnknownStatusKeepsTheReservation(t *testing.T) {
	const unknownStatus, invalidReceipt = "unknown Herdr Core launch status", "invalid Herdr Core launch receipt"
	for _, tc := range []struct {
		name, script, wantErr string
		timeout, waitDelay    bool
	}{
		{"timeout", "exec sleep 30\n", unknownStatus, true, false},
		// A valid receipt and a clean exit, but a background child keeps stdout open
		// past the WaitDelay: the receipt cannot be trusted as complete.
		{"wait delay", "sleep 3 &\nprintf '%s' '{\"address\":\"t1a2\"}'\nexit 0\n", unknownStatus, false, true},
		// herdr-core is killed after it was asked to create the terminal: it may have.
		{"launcher killed by a signal", "kill -9 $$\n", unknownStatus, false, false},
		{"invalid receipt", rcInvalidReceipt, invalidReceipt, false, false},
	} {
		for _, ordinary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ordinary=%v", tc.name, ordinary), func(t *testing.T) {
				if tc.timeout {
					setVar(t, &herdrLaunchTimeout, 200*time.Millisecond)
				}
				if tc.waitDelay {
					setVar(t, &herdrLaunchWaitDelay, 200*time.Millisecond)
				}
				h := newHerdrWorldScript(t, tc.script)
				h.ordinary = ordinary

				requireHerdrUnknownStatusKeepsTheRecord(t, h, tc.wantErr)
			})
		}
	}
}

// setVar overrides *p for the test and restores it afterwards.
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// --- the host-private generation (#1678) ------------------------------------------

const (
	// rcStaleGeneration is what the stale wrapper writes over a record's generation:
	// valid 32-hex, so the record still decodes and only its owner differs.
	rcStaleGeneration = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

	// The fixed, path-free text of a launch whose Confirm the store refused. It
	// names only the run's terminal.
	rcStaleReason = "this run's reservation was no longer held when its launch was confirmed"
	// rcStaleUntrackedFormat is the clause a post-spawn failure carries when the confirm
	// was refused, so exit 3 still tells the operator the terminal is untracked.
	rcStaleUntrackedFormat = "the reservation was no longer held when the launch was confirmed, so the terminal named %q is still running but no record tracks it: close that terminal, then run this command again"
	rcStaleRecoveryFormat  = "the launch was refused after its terminal opened, so the terminal named %q (the tmux window or the Herdr terminal) is still running but no record tracks it: close that terminal, then run this command again"
)

var rcGenerationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// genCall is the owner a Confirm or Release presented to the store.
type genCall struct{ launchID, generation string }

// genStore is the real store seen through a recorder: the generation Reserve
// returned and the owner each Confirm and Release presented. With
// replaceOnConfirm it also plays another launch that replaced the reservation
// between Reserve and Confirm, by rewriting the record file's generation just
// before the real Confirm runs.
type genStore struct {
	*refinerun.Store
	t                *testing.T
	storeDir         string
	replaceOnConfirm bool

	reserved  string
	confirmed []genCall
	released  []genCall
}

func (g *genStore) Reserve(ctx context.Context, k refinerun.Key, l refinerun.Launch) (refinerun.Result, error) {
	res, err := g.Store.Reserve(ctx, k, l)
	if res.State == refinerun.Fresh {
		g.reserved = res.Record.Generation
	}
	return res, err
}

func (g *genStore) Confirm(k refinerun.Key, launchID, generation string, p refinerun.Placement) error {
	g.confirmed = append(g.confirmed, genCall{launchID, generation})
	if g.replaceOnConfirm {
		g.replaceGeneration(generation)
	}
	return g.Store.Confirm(k, launchID, generation, p)
}

func (g *genStore) Release(k refinerun.Key, launchID, generation string) error {
	g.released = append(g.released, genCall{launchID, generation})
	return g.Store.Release(k, launchID, generation)
}

// replaceGeneration rewrites the one record's generation in place, keeping its mode.
func (g *genStore) replaceGeneration(generation string) {
	g.t.Helper()
	entries, err := os.ReadDir(g.storeDir)
	if err != nil {
		g.t.Fatal(err)
	}
	changed := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(g.storeDir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			g.t.Fatal(err)
		}
		next := bytes.ReplaceAll(data, []byte(`"generation":"`+generation+`"`), []byte(`"generation":"`+rcStaleGeneration+`"`))
		if bytes.Equal(next, data) {
			continue
		}
		if err := os.WriteFile(path, next, 0o600); err != nil {
			g.t.Fatal(err)
		}
		changed++
	}
	if changed != 1 {
		g.t.Fatalf("rewrote the generation in %d record files, want exactly 1", changed)
	}
}

// resultJSON is the `--json` object of res, the form a script reads.
func resultJSON(t *testing.T, res RemoteResult) string {
	t.Helper()
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// herdrArgv is every argument of every herdr-core call, one per line.
func (h *herdrWorld) herdrArgv() string {
	h.t.Helper()
	var all []string
	for _, c := range h.calls() {
		all = append(all, c...)
	}
	return strings.Join(all, "\n")
}

// requireGenerationStaysOnTheHost asserts the generation appears in none of the
// places a launch can export or print a value: the result, the window command or
// herdr-core argv, stdout and stderr.
func requireGenerationStaysOnTheHost(t *testing.T, generation string, places map[string]string) {
	t.Helper()
	if !rcGenerationPattern.MatchString(generation) {
		t.Fatalf("generation = %q, want 32 lowercase hex characters", generation)
	}
	for place, text := range places {
		for _, secret := range []string{generation, rcStaleGeneration} {
			if strings.Contains(text, secret) {
				t.Errorf("%s carries the host-private generation %q: %q", place, secret, text)
			}
		}
	}
}

// requireConfirmedWithTheReservedGeneration asserts the launch confirmed exactly
// once, with the launch ID it ran under and the generation Reserve returned (a
// 32-hex token that is not the launch ID, which is exported), and never released.
func requireConfirmedWithTheReservedGeneration(t *testing.T, g *genStore) {
	t.Helper()
	if !rcGenerationPattern.MatchString(g.reserved) || g.reserved == rcLaunchID1 {
		t.Fatalf("Reserve returned generation %q, want 32 hex characters that differ from the launch ID", g.reserved)
	}
	if want := []genCall{{rcLaunchID1, g.reserved}}; !slices.Equal(g.confirmed, want) {
		t.Errorf("Confirm calls = %+v, want exactly %+v", g.confirmed, want)
	}
	if len(g.released) != 0 {
		t.Errorf("Release calls = %+v, want none for a launch that confirmed", g.released)
	}
}

func TestRemoteLaunchConfirmsWithTheGenerationReserveReturned(t *testing.T) {
	t.Run("tmux", func(t *testing.T) {
		w := newRCWorld(t)
		g := &genStore{Store: w.store, t: t, storeDir: w.storeDir}

		res := w.mustRun(func(o *Opts) { o.Refine.Store = g })

		requireState(t, res, StateLaunched)
		requireConfirmedWithTheReservedGeneration(t, g)
		requireGenerationStaysOnTheHost(t, g.reserved, map[string]string{
			"the result": resultJSON(t, res), "the window command": w.ctrl.idsWindows[0].cmd,
			"stdout": w.out.String(), "stderr": w.warn.String(),
		})
	})
	t.Run("herdr", func(t *testing.T) {
		h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
		g := &genStore{Store: h.store, t: t, storeDir: h.storeDir}

		res, err := h.run(func(o *Opts) { o.Refine.Store = g })

		if err != nil {
			t.Fatalf("RunResult: %v", err)
		}
		requireState(t, res, StateLaunched)
		requireConfirmedWithTheReservedGeneration(t, g)
		requireGenerationStaysOnTheHost(t, g.reserved, map[string]string{
			"the result": resultJSON(t, res), "the herdr-core argv": h.herdrArgv(),
			"stdout": h.out.String(), "stderr": h.warn.String(),
		})
	})
}

func TestRemoteReleaseUsesTheGenerationReserveReturned(t *testing.T) {
	w := newRCWorld(t)
	g := &genStore{Store: w.store, t: t, storeDir: w.storeDir}
	w.ctrl.newWindowErr = errors.New("tmux: no space for new window")

	if _, err := w.run(func(o *Opts) { o.Refine.Store = g }); err == nil {
		t.Fatal("RunResult err = nil, want the launch failure")
	}

	if !rcGenerationPattern.MatchString(g.reserved) || g.reserved == rcLaunchID1 {
		t.Fatalf("Reserve returned generation %q, want 32 hex characters that differ from the launch ID", g.reserved)
	}
	if want := []genCall{{rcLaunchID1, g.reserved}}; !slices.Equal(g.released, want) {
		t.Errorf("Release calls = %+v, want exactly %+v", g.released, want)
	}
	if len(g.confirmed) != 0 {
		t.Errorf("Confirm calls = %+v, want none: no window was created", g.confirmed)
	}
	if n := w.recordFiles(); n != 0 {
		t.Errorf("record files = %d, want 0: the owned release deletes the reservation", n)
	}
}

// requireStaleConfirmIsUnknown asserts what a launch whose Confirm the store
// refused for a stale generation reports: state unknown with a nil error (so the
// caller exits 1), no printed address, a terminal handle without an address, window
// or pane id, fixed path-free text that names only the run's terminal, and the
// record kept as the other launch left it. backend is the launching backend.
func requireStaleConfirmIsUnknown(t *testing.T, w *rcWorld, g *genStore, res RemoteResult, err error, backend string) {
	t.Helper()
	if err != nil {
		t.Fatalf("RunResult err = %v, want nil: a stale confirm is an unprovable state, not a launch failure", err)
	}
	requireState(t, res, StateUnknown)
	if w.out.Len() != 0 {
		t.Errorf("stdout = %q, want no printed address", w.out.String())
	}
	terminal := rcRefineTerminal
	if backend == "herdr" {
		terminal = rcHerdrRefineTerminal
	}
	if want := (RemoteTerminal{Backend: backend, Name: terminal}); res.Terminal != want {
		t.Errorf("terminal = %+v, want %+v: no address, no window or pane id", res.Terminal, want)
	}
	if res.LaunchID != "" {
		t.Errorf("launchId = %q, want none: no record tracks this run", res.LaunchID)
	}
	if res.Reason != rcStaleReason {
		t.Errorf("reason = %q, want %q", res.Reason, rcStaleReason)
	}
	wantRecovery := fmt.Sprintf(rcStaleRecoveryFormat, terminal)
	if res.Recovery == nil || *res.Recovery != wantRecovery {
		t.Errorf("recovery = %v, want %q", res.Recovery, wantRecovery)
	}
	if !strings.Contains(w.warn.String(), remoteControlLine(rcSession)) {
		t.Errorf("stderr = %q, want the remote-control note: the terminal exists", w.warn.String())
	}
	places := map[string]string{"the result": resultJSON(t, res), "reason": res.Reason, "stdout": w.out.String(), "stderr": w.warn.String()}
	if res.Recovery != nil {
		places["recovery"] = *res.Recovery
	}
	requireGenerationStaysOnTheHost(t, g.reserved, places)
	for _, text := range []string{res.Reason, wantRecovery} {
		for _, path := range []string{w.storeDir, w.dir, "/"} {
			if strings.Contains(text, path) {
				t.Errorf("%q names the path %q, want fixed path-free text", text, path)
			}
		}
	}
	if want := []genCall{{rcLaunchID1, g.reserved}}; !slices.Equal(g.confirmed, want) {
		t.Errorf("Confirm calls = %+v, want exactly the one the store refused, %+v", g.confirmed, want)
	}
	if len(g.released) != 0 {
		t.Errorf("Release calls = %+v, want none: the terminal exists", g.released)
	}
	// The record is kept exactly as the other launch left it: still reserved, with the
	// generation that launch wrote, and nothing from the refused placement.
	entries, readErr := os.ReadDir(w.storeDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	files := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		files++
		data, err := os.ReadFile(filepath.Join(w.storeDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"generation":"` + rcStaleGeneration + `"`, `"status":"reserved"`} {
			if !strings.Contains(string(data), want) {
				t.Errorf("record = %s, want it kept with %s", data, want)
			}
		}
		if strings.Contains(string(data), `"container":"`+rcContainer+`"`) {
			t.Errorf("record = %s, want the refused placement not recorded", data)
		}
	}
	if files != 1 {
		t.Errorf("record files = %d, want the 1 kept record", files)
	}
}

func TestRemoteStaleConfirmOnTmuxIsUnknownWithNoAddressAndStillFinishesTheWindow(t *testing.T) {
	w := newRCWorld(t)
	g := &genStore{Store: w.store, t: t, storeDir: w.storeDir, replaceOnConfirm: true}

	res, err := w.run(func(o *Opts) { o.Refine.Store = g })

	requireStaleConfirmIsUnknown(t, w, g, res, err, "tmux")
	w.requireWindows(1)
	// The window exists, so the steps after the confirm still ran.
	var keys []string
	for _, o := range w.ctrl.options {
		keys = append(keys, o.key)
	}
	if want := []string{"automatic-rename", frontend.RepoDirOption}; !slices.Equal(keys, want) {
		t.Errorf("window options set = %v, want %v after the refused confirm", keys, want)
	}
}

func TestRemoteStaleConfirmThenFailingWindowOptionStillTellsTheOperatorTheTerminalIsUntracked(t *testing.T) {
	w := newRCWorld(t)
	g := &genStore{Store: w.store, t: t, storeDir: w.storeDir, replaceOnConfirm: true}
	w.ctrl.optErrByKey = map[string]error{"automatic-rename": errors.New("tmux refused")}

	_, err := w.run(func(o *Opts) { o.Refine.Store = g })

	if !errors.Is(err, ErrWindowSpawned) {
		t.Fatalf("RunResult err = %v, want it to keep wrapping ErrWindowSpawned (exit 3)", err)
	}
	wantClause := fmt.Sprintf(rcStaleUntrackedFormat, rcRefineTerminal)
	if !strings.Contains(err.Error(), wantClause) {
		t.Errorf("RunResult err = %q, want the fixed clause %q: the terminal is untracked", err, wantClause)
	}
	for _, secret := range []string{g.reserved, rcStaleGeneration, w.storeDir, w.dir} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("RunResult err = %q, want no generation or path (%q)", err, secret)
		}
	}
	w.requireWindows(1)
}

func TestRemoteStaleConfirmOnHerdrIsUnknownWithNoAddressButKeepsTheNote(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	g := &genStore{Store: h.store, t: t, storeDir: h.storeDir, replaceOnConfirm: true}

	res, err := h.run(func(o *Opts) { o.Refine.Store = g })

	requireStaleConfirmIsUnknown(t, h.rcWorld, g, res, err, "herdr")
	if strings.Contains(resultJSON(t, res), "t1a2") {
		t.Errorf("result = %s, want the terminal's address kept out of it", resultJSON(t, res))
	}
	if got := len(h.calls()); got != 1 {
		t.Errorf("herdr-core calls = %d, want the one launch", got)
	}
}

// --- every trackable Core launch reserves its run (#1800) ------------------------

// rcSaved is what a record file holds of the run's name, placement and requester.
type rcSaved struct{ Name, Backend, Status, Address, Container, Runtime, RequestedBy string }

// savedRecords decodes the store's record files as written. Unlike Lookup it never
// classifies, so it cannot delete a record whose terminal the world reports gone.
func (w *rcWorld) savedRecords() []rcSaved {
	w.t.Helper()
	entries, err := os.ReadDir(w.storeDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	var saved []rcSaved
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(w.storeDir, e.Name()))
		if err != nil {
			w.t.Fatal(err)
		}
		var rec rcSaved
		if err := json.Unmarshal(data, &rec); err != nil {
			w.t.Fatal(err)
		}
		saved = append(saved, rec)
	}
	return saved
}

// An ordinary launch (no Remote Control request) reserves, spawns and confirms with
// the generation Reserve returned, and its repeat finds the run instead of
// launching a second terminal.
func TestRemoteOrdinaryCoreLaunchReservesAndConfirmsWithItsGeneration(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true
	g := &genStore{Store: h.store, t: t, storeDir: h.storeDir}
	useStore := func(o *Opts) { o.Refine.Store = g }

	res, err := h.run(useStore)

	if err != nil {
		t.Fatalf("RunResult: %v", err)
	}
	requireState(t, res, StateLaunched)
	requireConfirmedWithTheReservedGeneration(t, g)
	requireGenerationStaysOnTheHost(t, g.reserved, map[string]string{
		"the result": resultJSON(t, res), "the herdr-core argv": h.herdrArgv(), "stdout": h.out.String(), "stderr": h.warn.String(),
	})
	if res.SessionName != "" || res.NativeURLNote != "" || res.RequestedBy != RequestedByNone || h.warn.Len() != 0 {
		t.Errorf("result = %+v, stderr = %q, want no Remote Control session or note and requestedBy none", res, h.warn.String())
	}
	if res.Terminal.Address != "t1a2" || res.Terminal.Name != rcHerdrRefineTerminal {
		t.Errorf("terminal = %+v, want address t1a2 named %s", res.Terminal, rcHerdrRefineTerminal)
	}
	argv := h.calls()[0]
	if i := slices.Index(argv, "--name"); i < 0 || argv[i+1] != rcHerdrRefineTerminal || !slices.Contains(argv, "cenci="+rcHerdrRefineTerminal) {
		t.Errorf("argv = %v, want --name and the cenci label both %s", argv, rcHerdrRefineTerminal)
	}
	if i := slices.Index(argv, "cenci-run"); i < 0 || argv[i+3] != rcLaunchID1 {
		t.Errorf("argv = %v, want the reserved launch ID as the third positional after cenci-run", argv)
	}
	if got := h.out.String(); got != "t1a2\n" {
		t.Errorf("stdout = %q, want the address printed once, after the confirm", got)
	}

	h.live = true
	again, err := h.run(useStore)

	if err != nil {
		t.Fatalf("second RunResult: %v", err)
	}
	if again.State != StateActive && again.State != StateStarting {
		t.Fatalf("second state = %v (%s), want active or starting", again.State, again.Reason)
	}
	if again.LaunchID != res.LaunchID || again.Reopen == nil || !strings.Contains(*again.Reopen, "herdr-core attach t1a2") || strings.Contains(*again.Reopen, "Claude app") {
		t.Errorf("second result = %+v, reopen = %v, want the first run's launch ID and an attach line with no Claude app clause", again, again.Reopen)
	}
	if n := h.runCalls(); n != 1 {
		t.Errorf("herdr-core run calls = %d, want exactly one: the repeat launches nothing", n)
	}
}

// releaseFails is a run store that cannot give a reservation back.
type releaseFails struct{ RunStore }

func (releaseFails) Release(refinerun.Key, string, string) error {
	return errors.New("the store is busy")
}

func TestRemoteHerdrReservationLostBeforeTheSpawnLaunchesNothing(t *testing.T) {
	gone := func(f *fakeLedger) { f.snap.Entries = nil }
	for name, tc := range map[string]struct {
		later      func(*fakeLedger)
		stuck      bool
		wantReason string
	}{
		"still held":          {},
		"gone":                {later: gone, wantReason: reservationReason},
		"confirmed":           {later: func(f *fakeLedger) { f.snap.Entries[0].State = capacity.StateConfirmed }, wantReason: reservationReason},
		"relaunched":          {later: func(f *fakeLedger) { f.snap.Entries[0].LaunchID = strings.Repeat("b", 32) }, wantReason: reservationReason},
		"unreadable":          {later: func(f *fakeLedger) { f.err = errors.New("ledger failure") }, wantReason: ledgerUnreadableReason},
		"gone, release fails": {later: gone, stuck: true, wantReason: reservationReason + ", and the run reservation could not be released: the store is busy"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			h.ledger.snap.Entries = []capacity.Entry{rcReservedEntry(capacity.KindCIRepair, "acme/widgets", 42, "ci-repair")}
			h.ledger.later = tc.later

			res, err := h.run(h.cenciRun(`{}`, func(o *Opts) {
				o.Workflow, o.Reservation = "ci-repair", rcHolder
				if tc.stuck {
					o.Refine.Store = releaseFails{h.store}
				}
			}))

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			if tc.later == nil {
				requireState(t, res, StateLaunched)
				if res.LaunchID != strings.Repeat("a", 32) || len(h.issued) != 0 {
					t.Errorf("launch ID = %q, minted %d; want the reservation's", res.LaunchID, len(h.issued))
				}
				return
			}
			requireState(t, res, StateUnknown)
			if res.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", res.Reason, tc.wantReason)
			}
			if name == "unreadable" && (res.Recovery == nil || *res.Recovery != ledgerRecovery) {
				t.Errorf("recovery = %v, want the ledger's", res.Recovery)
			}
			if calls := h.calls(); len(calls) != 0 {
				t.Errorf("herdr-core calls = %v, want none", calls)
			}
			// The run was reserved first, then released where the store can.
			records, err := filepath.Glob(filepath.Join(h.storeDir, "*.json"))
			if err != nil || (len(records) != 0) != tc.stuck || len(h.issued) != 0 {
				t.Errorf("run records = %v, %v; want kept %v", records, err, tc.stuck)
			}
		})
	}
}

// -- #2122: a dispatch reservation runs the implement workflow ------------------

var rcDispatchKinds = []capacity.Kind{capacity.KindImplement, capacity.KindPlan, capacity.KindReplan, capacity.KindResume}

const rcHolder = "0123456789abcdef01234567"

// rcReservedEntry is an open Core reservation of repo#ticket under the terminal
// name of workflow.
func rcReservedEntry(kind capacity.Kind, repo string, ticket int, workflow string) capacity.Entry {
	key := refinerun.Key{Repo: repo, Issue: ticket, Workflow: workflow}
	return capacity.Entry{
		HolderID: rcHolder, Kind: kind, Repo: repo, Ticket: ticket, Window: key.TerminalName(),
		Socket: capacity.CoreSocket, LaunchID: strings.Repeat("a", 32), State: capacity.StateReserved,
	}
}

func (h *herdrWorld) runReserved(workflow, ticket string) (RemoteResult, error) {
	return h.run(h.cenciRun(`{}`, func(o *Opts) { o.Workflow, o.Ticket, o.Reservation = workflow, ticket, rcHolder }))
}

func TestRemoteHerdrDispatchReservationLaunchesImplement(t *testing.T) {
	for _, kind := range rcDispatchKinds {
		t.Run(string(kind), func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			h.ledger.snap.Entries = []capacity.Entry{rcReservedEntry(kind, "acme/widgets", 42, "implement")}
			wantID := strings.Repeat("a", 32)

			res, err := h.runReserved("implement", "42")

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			requireState(t, res, StateLaunched)
			if res.LaunchID != wantID || len(h.issued) != 0 {
				t.Errorf("launch ID = %q, minted %d; want the reservation's and none minted", res.LaunchID, len(h.issued))
			}
			calls := h.calls()
			if len(calls) != 1 || !slices.Contains(calls[0], wantID) {
				t.Errorf("herdr-core calls = %v, want one run carrying the reservation's launch ID", calls)
			}
		})
	}
}

// A dispatch reservation is for one repository's implement run of one issue. Each
// case gets the other fields right, so only the named one can refuse it.
func TestRemoteHerdrDispatchReservationForAnotherRunLaunchesNothing(t *testing.T) {
	for _, kind := range rcDispatchKinds {
		for _, tc := range []struct {
			name, workflow, ticket string
			entry                  capacity.Entry
		}{
			{"another workflow", "ci-repair", "42", rcReservedEntry(kind, "acme/widgets", 42, "ci-repair")},
			{"another issue", "implement", "43", func() capacity.Entry {
				e := rcReservedEntry(kind, "acme/widgets", 43, "implement")
				e.Ticket = 42
				return e
			}()},
			{"another repository", "implement", "42", func() capacity.Entry {
				e := rcReservedEntry(kind, "acme/widgets", 42, "implement")
				e.Repo = "acme/other"
				return e
			}()},
		} {
			t.Run(string(kind)+"/"+tc.name, func(t *testing.T) {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				h.ordinary = true
				h.ledger.snap.Entries = []capacity.Entry{tc.entry}

				res, err := h.runReserved(tc.workflow, tc.ticket)

				if err != nil {
					t.Fatalf("RunResult: %v", err)
				}
				requireState(t, res, StateUnknown)
				if res.Reason != reservationReason {
					t.Errorf("reason = %q, want %q", res.Reason, reservationReason)
				}
				if calls := h.calls(); len(calls) != 0 || len(h.issued) != 0 {
					t.Errorf("herdr-core calls = %v, minted %d; want nothing", calls, len(h.issued))
				}
				h.requireNoRecordFile()
			})
		}
	}
}

// #2130: the reservation names the Core its slot is judged by, so a launch on
// another one, or on one that did not resolve, is refused before the spawn.
func TestRemoteHerdrReservationChecksTheCoreTheEntryNames(t *testing.T) {
	const otherSocket = "/run/user/1000/herdr-core/other.sock"
	for _, tc := range []struct {
		name, hcSocket, entry string
		launched              bool
	}{
		{"the entry names the launch's Core", rcCoreSocket, rcCoreSocket, true},
		{"the entry names none", rcCoreSocket, "", true},
		{"the entry names none and the launch resolves none", "relative.sock", "", true},
		{"the entry names another Core", rcCoreSocket, otherSocket, false},
		{"the launch resolves no endpoint", "relative.sock", rcCoreSocket, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			t.Setenv("HC_SOCKET", tc.hcSocket)
			entry := rcReservedEntry(capacity.KindCIRepair, "acme/widgets", 42, "ci-repair")
			entry.CoreEndpoint = tc.entry
			h.ledger.snap.Entries = []capacity.Entry{entry}

			res, err := h.runReserved("ci-repair", "42")

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			if tc.launched {
				requireState(t, res, StateLaunched)
				if calls := h.calls(); len(calls) != 1 {
					t.Errorf("herdr-core calls = %v, want the one run", calls)
				}
				return
			}
			requireState(t, res, StateUnknown)
			if res.Reason != reservationReason {
				t.Errorf("reason = %q, want %q", res.Reason, reservationReason)
			}
			if calls := h.calls(); len(calls) != 0 || len(h.issued) != 0 {
				t.Errorf("herdr-core calls = %v, minted %d; want nothing", calls, len(h.issued))
			}
			h.requireNoRecordFile()
		})
	}
}

// The classes of launch that are tracked, each under the repo-scoped name and with
// the placement of the agent it runs: a host launch has no container (schema 3 allows
// an empty one), a sandbox launch has its own agent's container.
func TestRemoteHerdrTrackedIdentityClasses(t *testing.T) {
	for _, tc := range []struct {
		name                string
		set                 func(*Opts)
		workflow            string
		container, runtime  string
		wantPlacementAgents []string
	}{
		{"TestRemoteHerdrHostLaunchIsTrackedWithoutAContainer", func(o *Opts) { o.SandboxSet, o.Sandbox = true, false }, "refine", "", "", nil},
		{"TestRemoteHerdrClaudeSandboxLaunchTracksItsContainer", nil, "refine", rcContainer, "docker", []string{"claude"}},
		{"TestRemoteHerdrCodexSandboxLaunchTracksItsOwnContainer", func(o *Opts) { o.Agent = "codex" }, "refine", "codex-cenci-widgets-1a2b3c4d", "docker", []string{"codex"}},
		{"pull request workflow", nil, "ci-repair", rcContainer, "docker", []string{"claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			wantName := refinerun.Key{Repo: "acme/widgets", Issue: 42, Workflow: tc.workflow}.TerminalName()

			res, err := h.run(func(o *Opts) {
				o.Workflow = tc.workflow
				if tc.set != nil {
					tc.set(o)
				}
			})

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			requireState(t, res, StateLaunched)
			if res.Terminal.Name != wantName || res.Terminal.Address != "t1a2" {
				t.Errorf("terminal = %+v, want address t1a2 named %s", res.Terminal, wantName)
			}
			calls := h.calls()
			if len(calls) != 1 {
				t.Fatalf("herdr-core calls = %v, want one run", calls)
			}
			if i := slices.Index(calls[0], "--name"); i < 0 || calls[0][i+1] != wantName || !slices.Contains(calls[0], "cenci="+wantName) {
				t.Errorf("argv = %v, want --name and the cenci label both %s", calls[0], wantName)
			}
			if !slices.Equal(h.placementAgents, tc.wantPlacementAgents) {
				t.Errorf("placement resolved for agents %v, want %v", h.placementAgents, tc.wantPlacementAgents)
			}
			want := rcSaved{Name: wantName, Backend: "herdr", Status: "confirmed", Address: "t1a2", Container: tc.container, Runtime: tc.runtime, RequestedBy: RequestedByNone}
			if got := h.savedRecords(); !slices.Equal(got, []rcSaved{want}) {
				t.Errorf("records = %+v, want exactly %+v", got, want)
			}
		})
	}
}

// A launch that cannot be keyed to a run keeps today's plain launch: it still
// happens, with no --name, no placement, no ledger read and no record.
func TestRemoteHerdrUntrackedLaunchWritesNoRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, o *Opts)
	}{
		{"free text", func(_ *testing.T, o *Opts) { o.Ticket = "tidy the readme" }},
		{"address-review workflow", func(_ *testing.T, o *Opts) { o.Workflow = "address-review" }},
		{"review workflow", func(_ *testing.T, o *Opts) { o.Workflow, o.Agent = "review", "codex" }},
		{"configure workflow", func(_ *testing.T, o *Opts) { o.Workflow, o.Agent = "configure", "codex" }},
		{"no origin remote", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "") }},
		{"origin not on GitHub", func(t *testing.T, o *Opts) { o.Dir = rcRepo(t, "repo", "https://example.com/acme/widgets.git") }},
		{"not a git repository", func(t *testing.T, o *Opts) { o.Dir = t.TempDir() }},
		{"custom sandbox command", func(t *testing.T, o *Opts) {
			o.ConfigPath = writeConfigFile(t, `{"agents":{"claude":{"sandboxCommand":"cenci open --extra"}}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true

			res, err := h.run(func(o *Opts) { tc.set(t, o) })

			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			if resultJSON(t, res) != resultJSON(t, RemoteResult{}) {
				t.Errorf("result = %+v, want the zero result: nothing was tracked", res)
			}
			calls := h.calls()
			if len(calls) != 1 || slices.Contains(calls[0], "--name") {
				t.Errorf("herdr-core calls = %v, want one run without --name", calls)
			}
			if got := h.out.String(); got != "t1a2\n" {
				t.Errorf("stdout = %q, want the launched terminal's address", got)
			}
			h.requireNoRecordFile()
			if h.placementCalls != 0 || h.ledger.peeks != 0 || len(h.issued) != 0 {
				t.Errorf("placement calls = %d, ledger peeks = %d, launch IDs = %d, want none: nothing is reserved", h.placementCalls, h.ledger.peeks, len(h.issued))
			}
		})
	}
}

// git that cannot answer proves nothing about the origin, so a launch that would
// be tracked by repository refuses, in a dry run too, before it reserves or spawns.
func TestRemoteHerdrUnreadableOriginRefusesBeforeSpawning(t *testing.T) {
	// onlyGit makes PATH hold nothing but h.bin, with a git shim running script when
	// script is not empty (no script: no git at all).
	onlyGit := func(script string) func(t *testing.T, h *herdrWorld) {
		return func(t *testing.T, h *herdrWorld) {
			if script != "" {
				if err := os.WriteFile(filepath.Join(h.bin, "git"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", h.bin)
		}
	}
	// realGit marks a detail that is whatever the git in use prints: its wording
	// differs between versions.
	const realGit = "<real git>"
	for _, tc := range []struct {
		name        string
		breakOrigin func(t *testing.T, h *herdrWorld)
		// detail is what follows the fixed message: git's root-lookup stderr only,
		// unmodified, so it may name the checkout ("<dir>").
		detail string
	}{
		{"git directory missing", func(t *testing.T, h *herdrWorld) {
			dotGit := filepath.Join(h.dir, ".git")
			if err := os.RemoveAll(dotGit); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dotGit, []byte("gitdir: /nonexistent-cenci-gitdir\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, realGit},
		{"git directory missing, older wording", onlyGit("#!/bin/sh\necho 'fatal: not a git repository: /nonexistent-cenci-gitdir' >&2\nexit 128\n"),
			": fatal: not a git repository: /nonexistent-cenci-gitdir"},
		// $2 is the directory of "git -C <dir>".
		{"git directory missing, newer wording", onlyGit("#!/bin/sh\necho \"fatal: gitfile does not point to a valid repository: $2/.git\" >&2\nexit 128\n"),
			": fatal: gitfile does not point to a valid repository: <dir>/.git"},
		{"git cannot start", onlyGit("#!/nonexistent/interpreter\n"), ""},
		{"git not installed", onlyGit(""), ""},
		{"git killed by a signal", onlyGit("#!/bin/sh\nkill -9 $$\n"), ""},
		{"dubious ownership", onlyGit("#!/bin/sh\necho 'fatal: detected dubious ownership' >&2\nexit 128\n"), ": fatal: detected dubious ownership"},
		{"GIT_DIR set", func(t *testing.T, h *herdrWorld) { t.Setenv("GIT_DIR", filepath.Join(h.dir, ".git")) }, ""},
		{"origin with more than one URL", func(t *testing.T, h *herdrWorld) {
			rcGit(t, h.dir, "remote", "set-url", "--add", "origin", "https://github.com/team/other.git")
		}, ""},
	} {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dryRun=%v", tc.name, dryRun), func(t *testing.T) {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				h.ordinary = true
				tc.breakOrigin(t, h)
				detail := strings.ReplaceAll(tc.detail, "<dir>", h.dir)
				if detail == realGit {
					cmd := exec.Command("git", "-C", h.dir, "rev-parse", "--show-toplevel")
					cmd.Env = append(os.Environ(), "LC_ALL=C")
					var stderr strings.Builder
					cmd.Stderr = &stderr
					if err := cmd.Run(); err == nil || stderr.Len() == 0 {
						t.Fatalf("fixture: git = %v, stderr %q, want a failure with a diagnostic", err, stderr.String())
					}
					detail = ": " + strings.Join(strings.Fields(stderr.String()), " ")
				}

				_, err := h.run(func(o *Opts) { o.DryRun = dryRun })

				if !errors.Is(err, errTrackingOrigin) || errors.Is(err, ErrWindowSpawned) || strings.Contains(errTrackingOrigin.Error(), h.dir) {
					t.Fatalf("RunResult err = %v, want the fixed, path-free pre-spawn failure %q", err, errTrackingOrigin)
				}
				// Only git's own line may name the checkout.
				if !strings.Contains(detail, h.dir) && strings.Contains(err.Error(), h.dir) {
					t.Errorf("RunResult err = %q names the checkout", err)
				}
				if want := errTrackingOrigin.Error() + detail; err.Error() != want {
					t.Errorf("RunResult err = %q, want exactly %q", err, want)
				}
				if calls := h.calls(); len(calls) != 0 || h.out.Len() != 0 {
					t.Errorf("herdr-core calls = %v, stdout = %q, want nothing launched or printed", calls, h.out.String())
				}
				h.requireNoRecordFile()
				if h.placementCalls != 0 || h.ledger.peeks != 0 || len(h.issued) != 0 {
					t.Errorf("placement calls = %d, ledger peeks = %d, launch IDs = %d, want none", h.placementCalls, h.ledger.peeks, len(h.issued))
				}
			})
		}
	}
}

// A leftover core.worktree refuses a strict --remote-control launch on both
// backends before anything is spawned, and says how to remove the key.
func TestRemoteStrictLaunchNamesALeftoverCoreWorktree(t *testing.T) {
	for _, backend := range []string{"tmux", "herdr"} {
		t.Run(backend, func(t *testing.T) {
			var w *rcWorld
			var launch func() error
			var spawns func() int
			if backend == "herdr" {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				w, spawns = h.rcWorld, func() int { return len(h.calls()) }
				launch = func() error { _, err := h.run(nil); return err }
			} else {
				w = newRCWorld(t)
				spawns = func() int { return len(w.ctrl.windows) }
				launch = func() error { _, err := w.run(nil); return err }
			}
			dir, err := filepath.EvalSymlinks(w.dir)
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(dir, ".git", "config")
			rcGit(t, "/", "config", "--file", config, "core.worktree", filepath.Join(t.TempDir(), "gone", "worktree"))

			err = launch()

			if !errors.Is(err, errRemoteControlOrigin) || errors.Is(err, ErrWindowSpawned) {
				t.Fatalf("launch err = %v, want the pre-spawn refusal %q", err, errRemoteControlOrigin)
			}
			for _, want := range []string{"fatal: ", "core.worktree", "git -C / config --file '" + config + "' --unset core.worktree"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to contain %q", err, want)
				}
			}
			if n := spawns(); n != 0 || w.out.Len() != 0 {
				t.Errorf("spawns = %d, stdout = %q, want nothing launched or printed", n, w.out.String())
			}
			w.requireNoRecordFile()
		})
	}
}

// Core can hand a gone terminal's address to another terminal. A recorded address
// is evidence only while it still names the run's own terminal: when it names
// another one and the run's process is gone, the run is over and relaunches; while
// the process is alive the state is unknown and nothing launches or attaches.
func TestRemoteHerdrReusedAddressNeverAttachesToAnotherTerminal(t *testing.T) {
	for _, ordinary := range []bool{false, true} {
		for _, tc := range []struct {
			name         string
			processAlive bool
			want         RemoteState
			wantRuns     int
		}{
			{"process gone relaunches", false, StateLaunched, 2},
			{"process alive is unknown", true, StateUnknown, 1},
		} {
			t.Run(fmt.Sprintf("%s/ordinary=%v", tc.name, ordinary), func(t *testing.T) {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				h.ordinary = ordinary
				h.mustRun()
				h.reusedBy, h.live = "9-refine-0badc0de", tc.processAlive
				h.out.Reset()

				res, err := h.run(nil)

				if err != nil {
					t.Fatalf("second RunResult: %v", err)
				}
				requireState(t, res, tc.want)
				if got := h.runCalls(); got != tc.wantRuns {
					t.Errorf("herdr-core run calls = %d, want %d", got, tc.wantRuns)
				}
				if tc.processAlive && (res.Reopen != nil || h.out.Len() != 0) {
					t.Errorf("reopen = %v, stdout = %q, want no attach line and no address for an unproven run", res.Reopen, h.out.String())
				}
				if !tc.processAlive && res.Previous != PreviousFinished {
					t.Errorf("previous = %q, want %q: the first run was proven gone", res.Previous, PreviousFinished)
				}
			})
		}
	}
}

// --- #2028: a finished terminal Core still lists --------------------------------

// rcFinishedRecovery is the recovery line of a finished terminal whose run is not
// proven over, the only line that names `herdr-core rm`. The last verb is
// rcOnLaunchCore for a record that stores its Core endpoint, else empty.
const rcFinishedRecovery = "the terminal named %q has finished but its run is not proven over: run this command again, and if it is still unknown remove the finished terminal with herdr-core rm %s%s, then run this command again"

// rcOnLaunchCore is the clause an address needs, being unique per Core only
// (#2124). It names no path.
const rcOnLaunchCore = " against the Core the run was launched on (set HC_SOCKET to it first)"

// A tracked launch whose endpoint does not resolve says so once, and its record
// has no Core to name. An untracked launch records nothing and says nothing.
func TestRemoteHerdrUnresolvedEndpointWarnsForTrackedLaunchesOnly(t *testing.T) {
	const warning = "warning: the Herdr Core endpoint did not resolve; this run is read through each reader's own Core\n"
	for _, tc := range []struct{ ticket, want string }{{"42", warning}, {"tidy", ""}} {
		t.Run(tc.ticket, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			t.Setenv("HC_SOCKET", "relative.sock")
			set := func(o *Opts) { o.Ticket = tc.ticket }

			if _, err := h.run(set); err != nil {
				t.Fatalf("RunResult: %v", err)
			}

			if got := h.warn.String(); got != tc.want {
				t.Errorf("stderr = %q, want %q", got, tc.want)
			}
			if tc.want == "" {
				return
			}
			h.finished = true
			res, err := h.run(set)
			if err != nil {
				t.Fatalf("RunResult: %v", err)
			}
			want := fmt.Sprintf(rcFinishedRecovery, rcHerdrRefineTerminal, "t1a2", "")
			if res.Recovery == nil || *res.Recovery != want {
				t.Errorf("recovery = %v, want %q", res.Recovery, want)
			}
		})
	}
}

// lookupFreshStore is the real store whose Lookup sees no record, so admission
// reaches the record through Reserve.
type lookupFreshStore struct{ *refinerun.Store }

func (lookupFreshStore) Lookup(context.Context, refinerun.Key) (refinerun.Result, error) {
	return refinerun.Result{State: refinerun.Fresh}, nil
}

func TestRemoteHerdrFinishedTerminalWithAProvenExitRelaunches(t *testing.T) {
	for _, ordinary := range []bool{false, true} {
		t.Run(fmt.Sprintf("ordinary=%v", ordinary), func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = ordinary
			first := h.mustRun()
			h.finished, h.hostGone = true, true

			res := h.mustRun()

			requireState(t, res, StateLaunched)
			if res.Previous != PreviousFinished || res.LaunchID == first.LaunchID || res.Recovery != nil {
				t.Errorf("relaunch = %+v, want previous finished, a new launch ID and no recovery line", res)
			}
			if got := h.runCalls(); got != 2 {
				t.Errorf("herdr-core run calls = %d, want 2", got)
			}
		})
	}
}

// Both unproven finished terminals name `herdr-core rm <address>`, whether the
// record is classified by admission's Lookup or by its Reserve.
func TestRemoteHerdrUnprovenFinishedTerminalRecoveryNamesTheRemoveCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		arm  func(h *herdrWorld)
	}{
		{"host process not proven gone", func(h *herdrWorld) { h.finished = true }},
		{"launch processes remain", func(h *herdrWorld) { h.finished, h.hostGone, h.live = true, true, true }},
	} {
		for _, via := range []string{"lookup", "reserve"} {
			t.Run(tc.name+"/"+via, func(t *testing.T) {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				h.ordinary = true
				h.mustRun()
				tc.arm(h)

				res, err := h.run(func(o *Opts) {
					if via == "reserve" {
						o.Refine.Store = lookupFreshStore{h.store}
						// Reserve gets the repeat's launch ID before it classifies the
						// record. Not issuing it through the world keeps the fake's
						// processes on the first run's ID.
						o.Refine.NewLaunchID = func() (string, error) { return rcLaunchID2, nil }
					}
				})

				if err != nil {
					t.Fatalf("RunResult: %v", err)
				}
				requireState(t, res, StateUnknown)
				want := fmt.Sprintf(rcFinishedRecovery, rcHerdrRefineTerminal, "t1a2", rcOnLaunchCore)
				if res.Recovery == nil || *res.Recovery != want {
					got := "null"
					if res.Recovery != nil {
						got = *res.Recovery
					}
					t.Errorf("recovery = %q, want %q", got, want)
				}
				if got := h.runCalls(); got != 1 {
					t.Errorf("herdr-core run calls = %d, want 1: nothing launches on unknown", got)
				}
			})
		}
	}
}

// Every other unknown keeps the generic line: `herdr-core rm` there could remove
// another run's terminal, or has nothing to remove.
func TestRemoteUnknownWithoutAFinishedTerminalOfTheRunNeverNamesTheRemoveCommand(t *testing.T) {
	herdrAfterLaunch := func(arm func(h *herdrWorld)) func(t *testing.T) RemoteResult {
		return func(t *testing.T) RemoteResult {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			h.mustRun()
			arm(h)
			return h.mustRun()
		}
	}
	for _, tc := range []struct {
		name   string
		repeat func(t *testing.T) RemoteResult
	}{
		{"address names another terminal", herdrAfterLaunch(func(h *herdrWorld) {
			h.reusedBy, h.live, h.finished, h.hostGone = "9-refine-0badc0de", true, true, true
		})},
		{"same name with another created_ms", herdrAfterLaunch(func(h *herdrWorld) {
			h.reusedBy, h.live, h.finished, h.hostGone = rcHerdrRefineTerminal, true, true, true
		})},
		{"Core unreachable", herdrAfterLaunch(func(h *herdrWorld) { h.coreDown, h.finished = true, true })},
		{"live terminal", herdrAfterLaunch(func(h *herdrWorld) { h.paneOnly = true })},
		{"tmux run", func(t *testing.T) RemoteResult {
			w := newRCWorld(t)
			w.mustRun(nil)
			// The same record, read by a store whose tmux cannot answer.
			w.store = refinerun.New(w.storeDir, refinerun.Options{Seams: refinerun.Seams{
				WindowPanes:     func(string, string) ([]tmux.PaneProc, error) { return nil, errors.New("tmux refused") },
				LaunchProcesses: func(context.Context, string, string, string) ([]sandbox.ProcTarget, error) { return nil, nil },
			}})
			return w.mustRun(nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.repeat(t)

			requireState(t, res, StateUnknown)
			if res.Recovery == nil || !strings.HasPrefix(*res.Recovery, "close the terminal named") || strings.Contains(*res.Recovery, "herdr-core rm") {
				t.Errorf("recovery = %v (reason %q), want the generic line without herdr-core rm", res.Recovery, res.Reason)
			}
		})
	}
}

// A reservation held because its program may still run cannot be cleared by
// closing a terminal: the recovery line names the manual step instead. A hold a
// later run may clear by itself says to retry before it says to delete.
func TestRemoteHeldReservationNamesTheManualRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		scan      refinerun.HostScan
		listing   error
		retryable bool
	}{
		{"a host carrier", refinerun.HostCarries, nil, false},
		{"a runtime that does not answer", refinerun.HostClear, errors.New("no answer"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.store = refinerun.New(h.storeDir, refinerun.Options{Seams: refinerun.Seams{
				Process:    func(int) (string, bool) { return "", false },
				HerdrAt:    func(context.Context, string, string) herdr.Result { return herdr.Absent },
				HostLaunch: func(context.Context, string, string) refinerun.HostScan { return tc.scan },
				Runtimes:   func() []string { return []string{"docker"} },
				RunningContainers: func(context.Context, string) ([]string, error) {
					return nil, tc.listing
				},
			}})
			key := refinerun.Key{Repo: "acme/widgets", Issue: 42, Workflow: "refine"}
			if _, err := h.store.Reserve(context.Background(), key, refinerun.Launch{
				LauncherPID: 4242, LauncherStart: "1000", Backend: refinerun.BackendHerdr, Socket: rcCoreSocket, LaunchID: rcLaunchID1,
			}); err != nil {
				t.Fatal(err)
			}

			res := h.mustRun()

			requireState(t, res, StateUnknown)
			if res.Recovery == nil {
				t.Fatalf("no recovery line (reason %q)", res.Reason)
			}
			for _, want := range []string{"confirm that no terminal or process", "sandbox", "delete its record file", "sha256sum on Linux", "shasum -a 256 on macOS", "watch/docs/herdr-run-identity.md", "run this command again"} {
				if !strings.Contains(*res.Recovery, want) {
					t.Errorf("recovery = %q, want it to say %q", *res.Recovery, want)
				}
			}
			for _, never := range []string{"close the terminal named", rcLaunchID1, h.storeDir} {
				if strings.Contains(*res.Recovery, never) {
					t.Errorf("recovery = %q, must not say %q", *res.Recovery, never)
				}
			}
			before, _, _ := strings.Cut(*res.Recovery, "delete its record file")
			if got := strings.Contains(before, "start the container runtime"); got != tc.retryable {
				t.Errorf("recovery = %q, retry before delete = %v, want %v", *res.Recovery, got, tc.retryable)
			}
			if calls := h.calls(); len(calls) != 0 {
				t.Errorf("herdr-core calls = %v, want none: nothing launches", calls)
			}
		})
	}
}

// --- #1743: verdict, requestedBy none, the Herdr Mobile reopen clause, free reopens ---

// requireJSONValue asserts one top-level key of the result's JSON object.
func requireJSONValue(t *testing.T, res RemoteResult, key, want string) {
	t.Helper()
	top, _, _ := decodeKeys(t, res)
	if got := string(top[key]); got != want {
		t.Errorf("%s = %s, want %s (state %v: %s)", key, got, want, res.State, res.Reason)
	}
}

// The verdict is derived from the store's result when the result is built: pending
// for a launch and a reservation still starting, unknown for a worker, an unknown
// state and an active tmux run (only a Herdr run is ever verified).
func TestRemoteResultVerdictFollowsTheTmuxState(t *testing.T) {
	want := map[string]string{"launched": "pending", "active": "unknown", "starting": "pending", "worker": "unknown", "unknown": "unknown"}
	for _, tc := range rcStateCases() {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.setup(newRCWorld(t), nil)

			requireState(t, res, tc.state)
			requireJSONValue(t, res, "verdict", `"`+want[tc.name]+`"`)
		})
	}
}

// On Herdr Core, Remote Control or not: a verified active run is verified, and an
// ordinary run says requestedBy none with an empty session name and note in every
// state.
func TestRemoteHerdrResultVerdictAndRequestedByInEveryState(t *testing.T) {
	for _, ordinary := range []bool{false, true} {
		for _, tc := range []struct {
			name, verdict string
			state         RemoteState
			setup         func(h *herdrWorld) RemoteResult
		}{
			{"launched", "pending", StateLaunched, func(h *herdrWorld) RemoteResult { return h.mustRun() }},
			{"active", "verified", StateActive, func(h *herdrWorld) RemoteResult { h.mustRun(); h.live = true; return h.mustRun() }},
			{"worker", "unknown", StateActive, func(h *herdrWorld) RemoteResult {
				h.ledger.snap = capacity.Snapshot{Entries: []capacity.Entry{{Kind: capacity.KindImplement, Repo: "acme/widgets", Ticket: 42}}}
				return h.mustRun()
			}},
			{"unknown", "unknown", StateUnknown, func(h *herdrWorld) RemoteResult {
				h.ledger.err = capacity.ErrCorrupt
				res, _ := h.run(nil)
				return res
			}},
		} {
			t.Run(fmt.Sprintf("%s/ordinary=%v", tc.name, ordinary), func(t *testing.T) {
				h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
				h.ordinary = ordinary

				res := tc.setup(h)

				requireState(t, res, tc.state)
				requireJSONValue(t, res, "verdict", `"`+tc.verdict+`"`)
				if !ordinary {
					requireJSONValue(t, res, "requestedBy", `"flag"`)
					return
				}
				requireJSONValue(t, res, "requestedBy", `"none"`)
				requireJSONValue(t, res, "sessionName", `""`)
				requireJSONValue(t, res, "nativeUrlNote", `""`)
			})
		}
	}
}

// The reopen line of a Herdr run names the Core terminal (and its address once
// recorded) to open in Herdr Mobile, before the host attach command; it names a
// Claude app session only for a Remote Control run, and a run still starting with no
// address gets the terminal name alone.
func TestRemoteHerdrReopenNamesTheMobileTerminalBeforeTheAttachCommand(t *testing.T) {
	mobile := `open the terminal "` + rcHerdrRefineTerminal + `"`
	const attach = ", or attach the terminal: herdr-core attach t1a2"
	app := `open "` + rcSession + `" in the Claude app, or `
	for _, tc := range []struct {
		name, session, address, want string
	}{
		{"ordinary with an address", "", "t1a2", mobile + " at t1a2 in Herdr Mobile (Inbox or Search)" + attach},
		{"ordinary with no address", "", "", mobile + " in Herdr Mobile (Inbox or Search)"},
		{"remote control with an address", rcSession, "t1a2", app + mobile + " at t1a2 in Herdr Mobile (Inbox or Search)" + attach},
		{"remote control with no address", rcSession, "", app + mobile + " in Herdr Mobile (Inbox or Search)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &remoteRun{id: remoteIdentity{Name: tc.session}}
			got := r.reopen(RemoteTerminal{Backend: "herdr", Name: rcHerdrRefineTerminal, Address: tc.address})
			if got == nil || *got != tc.want {
				t.Fatalf("reopen = %v, want %q", got, tc.want)
			}
			if tc.address == "" {
				return
			}
			// The same line through a real repeat call against an active run.
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = tc.session == ""
			h.mustRun()
			h.live = true
			res := h.mustRun()
			requireState(t, res, StateActive)
			if res.Reopen == nil || *res.Reopen != tc.want {
				t.Errorf("active reopen = %v, want %q", res.Reopen, tc.want)
			}
		})
	}
}

// A reopen costs nothing: a repeat call against an active run makes no spawn call
// and reads no ticket outcome, while the first launch makes exactly one spawn call.
func TestRemoteReopenOfAnActiveRunSpawnsNothingAndReadsNoOutcome(t *testing.T) {
	for _, tc := range []struct {
		name  string
		world func(t *testing.T) (*rcWorld, func() RemoteResult, func() int)
	}{
		{"tmux remote control", func(t *testing.T) (*rcWorld, func() RemoteResult, func() int) {
			w := newRCWorld(t)
			return w, func() RemoteResult { return w.mustRun(nil) }, func() int { return len(w.ctrl.idsWindows) }
		}},
		{"herdr remote control", func(t *testing.T) (*rcWorld, func() RemoteResult, func() int) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			return h.rcWorld, h.mustRun, h.runCalls
		}},
		{"herdr ordinary", func(t *testing.T) (*rcWorld, func() RemoteResult, func() int) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = true
			return h.rcWorld, h.mustRun, h.runCalls
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, launch, spawns := tc.world(t)

			requireState(t, launch(), StateLaunched)
			if n := spawns(); n != 1 || w.outcomeCalls != 0 {
				t.Fatalf("first launch: spawn calls = %d, outcome reads = %d; want 1 and 0", n, w.outcomeCalls)
			}
			w.live = true

			requireState(t, launch(), StateActive)
			if n := spawns(); n != 1 || w.outcomeCalls != 0 {
				t.Errorf("reopen: spawn calls = %d, outcome reads = %d; want still 1 and 0", n, w.outcomeCalls)
			}
		})
	}
}

// --- #1901: a found run is described by the request recorded for it --------------

// rcInvalidReceipt is a herdr-core `run` whose receipt cannot be read: the launch
// fails and its record stays reserved, which a repeat call finds starting.
const rcInvalidReceipt = "printf '%s' '{\"address\":\"not valid\"}'\nexit 0\n"

// deleteRequester removes requestedBy from the one record file, which must hold
// it, so the file reads like one an earlier release wrote.
func (w *rcWorld) deleteRequester() {
	w.t.Helper()
	paths, err := filepath.Glob(filepath.Join(w.storeDir, "*.json"))
	if err != nil || len(paths) != 1 {
		w.t.Fatalf("record files = %v (err %v), want exactly one", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		w.t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		w.t.Fatal(err)
	}
	if _, ok := raw["requestedBy"]; !ok {
		w.t.Fatalf("record = %s, want a requestedBy key to remove", data)
	}
	delete(raw, "requestedBy")
	if data, err = json.Marshal(raw); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], data, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// rcDescription is what a result says about the run's Remote Control session; a
// run without one has an empty session.
type rcDescription struct{ requestedBy, session string }

// requireDescribes asserts the requester, the session name, the native URL note
// and the Claude app clause of the reopen line all describe the same run.
func requireDescribes(t *testing.T, res RemoteResult, want rcDescription) {
	t.Helper()
	if res.RequestedBy != want.requestedBy || res.SessionName != want.session {
		t.Errorf("requestedBy = %q, sessionName = %q; want %q, %q", res.RequestedBy, res.SessionName, want.requestedBy, want.session)
	}
	if res.Reopen == nil {
		t.Fatal("reopen = null, want a line naming the Herdr terminal")
	}
	if !strings.Contains(*res.Reopen, `open the terminal "`+res.Terminal.Name+`"`) {
		t.Errorf("reopen = %q, want it to name the Herdr terminal %q", *res.Reopen, res.Terminal.Name)
	}
	if want.session == "" {
		if res.NativeURLNote != "" || strings.Contains(*res.Reopen, "Claude app") {
			t.Errorf("nativeUrlNote = %q, reopen = %q; want no note and no Claude app clause", res.NativeURLNote, *res.Reopen)
		}
		return
	}
	if !strings.Contains(res.NativeURLNote, want.session) {
		t.Errorf("nativeUrlNote = %q, want a note naming %q", res.NativeURLNote, want.session)
	}
	if clause := `open "` + want.session + `" in the Claude app, or `; !strings.HasPrefix(*res.Reopen, clause) {
		t.Errorf("reopen = %q, want it to start with %q", *res.Reopen, clause)
	}
}

// An active or starting run is described by the call that launched it, not by the
// call that found it, for both orders and both workflows.
func TestRemoteHerdrFoundRunIsDescribedByItsRecordedRequest(t *testing.T) {
	for _, workflow := range []struct{ name, session string }{
		{"refine", rcSession},
		{"implement", rcImplementName},
	} {
		for _, order := range []struct {
			name          string
			firstOrdinary bool
			want          rcDescription
		}{
			{"ordinary then remote control", true, rcDescription{requestedBy: "none"}},
			{"remote control then ordinary", false, rcDescription{requestedBy: "flag", session: workflow.session}},
		} {
			for _, state := range []RemoteState{StateActive, StateStarting} {
				t.Run(fmt.Sprintf("%s/%s/%s", workflow.name, order.name, state), func(t *testing.T) {
					set := func(o *Opts) { o.Workflow = workflow.name }
					var h *herdrWorld
					if state == StateStarting {
						h = newHerdrWorldScript(t, rcInvalidReceipt)
						h.ordinary = order.firstOrdinary
						if _, err := h.run(set); err == nil {
							t.Fatal("first RunResult err = nil, want the invalid receipt")
						}
					} else {
						h = newHerdrWorld(t, `{"address":"t1a2"}`, 0)
						h.ordinary = order.firstOrdinary
						if _, err := h.run(set); err != nil {
							t.Fatalf("first RunResult: %v", err)
						}
						h.live = true
					}
					h.ordinary = !order.firstOrdinary

					res, err := h.run(set)

					if err != nil {
						t.Fatalf("second RunResult: %v", err)
					}
					requireState(t, res, state)
					requireDescribes(t, res, order.want)
					if n := h.runCalls(); n != 1 {
						t.Errorf("herdr-core run calls = %d, want exactly one", n)
					}
				})
			}
		}
	}
}

// A run requested through remoteControl.refine stays a config request when a
// --remote-control call finds it.
func TestRemoteHerdrConfigRunFoundByAFlagCallReportsConfig(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	first, err := h.run(h.cenciRun(`{"remoteControl":{"refine":true}}`, nil))
	if err != nil {
		t.Fatalf("first RunResult: %v", err)
	}
	requireState(t, first, StateLaunched)
	h.live = true

	res := h.mustRun()

	requireState(t, res, StateActive)
	requireDescribes(t, res, rcDescription{requestedBy: "config", session: rcSession})
}

// A ticket typed as 042 names its Claude app session by the issue number, at
// launch and on every later call, so no result names a session the app does not
// show.
func TestRemoteHerdrFoundRemoteControlRunSessionName(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	typed := func(o *Opts) { o.Ticket = "042" }
	first, err := h.run(typed)
	if err != nil {
		t.Fatalf("first RunResult: %v", err)
	}
	requireDescribes(t, first, rcDescription{requestedBy: "flag", session: "acme/widgets #42"})
	h.live = true

	again, err := h.run(typed)

	if err != nil {
		t.Fatalf("second RunResult: %v", err)
	}
	requireState(t, again, StateActive)
	requireDescribes(t, again, rcDescription{requestedBy: "flag", session: "acme/widgets #42"})

	h.ordinary = true
	ordinary, err := h.run(typed)

	if err != nil {
		t.Fatalf("third RunResult: %v", err)
	}
	requireState(t, ordinary, StateActive)
	requireDescribes(t, ordinary, rcDescription{requestedBy: "flag", session: rcSession})
}

// An unknown result that read an ordinary run's record describes that run, even
// when the call passed --remote-control.
func TestRemoteHerdrUnknownWithARecordDescribesTheRecordedRequest(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true
	h.mustRun()
	h.ordinary, h.coreDown = false, true

	res := h.mustRun()

	requireState(t, res, StateUnknown)
	if res.RequestedBy != "none" || res.SessionName != "" || res.NativeURLNote != "" {
		t.Errorf("requestedBy = %q, sessionName = %q, nativeUrlNote = %q; want none and both empty", res.RequestedBy, res.SessionName, res.NativeURLNote)
	}
}

// The legacy tmux refusal reads a record too, so it describes that run.
func TestRemoteHerdrLegacyRecordRefusalDescribesTheRecordedRequest(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	requireState(t, h.rcWorld.mustRun(nil), StateLaunched) // a tmux Remote Control run
	h.live, h.ordinary = true, true

	res, err := h.run(func(o *Opts) {
		o.DeclineLegacy = func(string, int, bool, ...int) (LegacySupervisor, error) { return LegacySupervisor{}, nil }
	})

	if err != nil {
		t.Fatalf("RunResult: %v", err)
	}
	requireState(t, res, StateUnknown)
	if res.Terminal.Backend != "tmux" || res.RequestedBy != "flag" || res.SessionName != rcSession || !strings.Contains(res.NativeURLNote, rcSession) {
		t.Errorf("result = %+v, want the tmux run's requestedBy flag, session %q and note", res, rcSession)
	}
	if calls := h.calls(); len(calls) != 0 {
		t.Errorf("herdr-core calls = %v, want none", calls)
	}
}

// With no record read (an unreadable capacity ledger) the result describes this
// call's own request, whatever an earlier run asked for.
func TestRemoteHerdrUnknownWithoutARecordDescribesThisCall(t *testing.T) {
	for _, tc := range []struct {
		name          string
		firstOrdinary bool
		requestedBy   string
		session       string
	}{
		{"ordinary then remote control", true, "flag", rcSession},
		{"remote control then ordinary", false, "none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = tc.firstOrdinary
			h.mustRun()
			h.ordinary, h.ledger.err = !tc.firstOrdinary, capacity.ErrCorrupt

			res := h.mustRun()

			requireState(t, res, StateUnknown)
			if res.RequestedBy != tc.requestedBy || res.SessionName != tc.session || (res.NativeURLNote == "") != (tc.session == "") {
				t.Errorf("requestedBy = %q, sessionName = %q, nativeUrlNote = %q; want this call's %q, %q", res.RequestedBy, res.SessionName, res.NativeURLNote, tc.requestedBy, tc.session)
			}
		})
	}
}

// A record an earlier release wrote names no requester, so the result describes
// this call's request.
func TestRemoteHerdrRecordWithoutARequesterDescribesThisCall(t *testing.T) {
	for _, tc := range []struct {
		name          string
		firstOrdinary bool
		want          rcDescription
	}{
		{"ordinary then remote control", true, rcDescription{requestedBy: "flag", session: rcSession}},
		{"remote control then ordinary", false, rcDescription{requestedBy: "none"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
			h.ordinary = tc.firstOrdinary
			h.mustRun()
			h.deleteRequester()
			h.ordinary, h.live = !tc.firstOrdinary, true

			res := h.mustRun()

			requireState(t, res, StateActive)
			requireDescribes(t, res, tc.want)
		})
	}
}

// After an ordinary run has provably exited, a --remote-control call launches a
// new run and records its own request.
func TestRemoteHerdrRelaunchAfterAnOrdinaryRunRecordsTheNewRequest(t *testing.T) {
	h := newHerdrWorld(t, `{"address":"t1a2"}`, 0)
	h.ordinary = true
	h.mustRun()
	h.finished, h.hostGone, h.ordinary = true, true, false

	res := h.mustRun()

	requireState(t, res, StateLaunched)
	if res.Previous != PreviousFinished || res.RequestedBy != "flag" || res.SessionName != rcSession {
		t.Errorf("relaunch = %+v, want previous finished, requestedBy flag, session %q", res, rcSession)
	}
	if saved := h.savedRecords(); len(saved) != 1 || saved[0].RequestedBy != "flag" {
		t.Errorf("records = %+v, want the one new record holding requestedBy flag", saved)
	}
}
