package daemon

// #1835: the forwarded `cenci babysit stop`/`status` are bound to a host-verified
// sandbox launch -- the #1135 pane binding when the request carries a pane, an
// Active refine-run record (refinerun.Store.LookupLaunch, #1834) otherwise --
// and act only on the supervisor of the repository resolved from that launch's
// own container. This file is the two-sandbox identity matrix (P8-P10,
// P18-P25): real babysit seams over a temp XDG_STATE_HOME with throwaway
// `babysit <pr>` child processes as the supervisors, a real refine-run store
// over a temp directory with fake probes, and the pane read and container
// resolution faked per pane and per container.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/hostrepo"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
)

// The launch IDs of the matrix: two pane-bound sandboxes of o/a (A and B), the
// newer launch that reused a pane id, an older launch whose pane was reused, and
// a well-formed ID no launch carries.
const (
	ctlIDA       = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	ctlIDB       = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	ctlIDTitled  = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	ctlIDNewer   = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	ctlIDOlder   = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	ctlIDBadCtr  = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	ctlIDBadRt   = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	ctlIDNowhere = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
)

// The panes the fake pane read answers for, each as the host launcher would
// have tagged it.
const (
	ctlPaneA          = "%1"  // sandbox A of o/a
	ctlPaneB          = "%2"  // sandbox B of o/a
	ctlPaneReused     = "%3"  // its id now belongs to a newer launch
	ctlPaneUntagged   = "%4"  // a host pane: a session, no launch options
	ctlPaneGone       = "%6"  // tmux answers nothing: the launch stopped
	ctlPaneBadCtr     = "%7"  // launch ID set, container option not a sandbox name
	ctlPaneBadRuntime = "%8"  // launch ID set, runtime option not docker/podman
	ctlPaneNamed      = "%9"  // B's pane, in a session whose name names o/b PR 7
	ctlPaneMalformed  = "%10" // an answer that is not four fields
	ctlPaneTitled     = "%11" // a third o/a sandbox whose session, window name and title all name o/a PR 7
)

const (
	ctlContainerA = "claude-cenci-a-1"
	ctlContainerB = "claude-cenci-a-2"
)

// ctlPanes is the pane read: what the launcher recorded on each pane.
var ctlPanes = map[string]armPaneInfo{
	ctlPaneA:          {session: "work", launchID: ctlIDA, container: ctlContainerA, runtime: "docker"},
	ctlPaneB:          {session: "work", launchID: ctlIDB, container: ctlContainerB, runtime: "docker"},
	ctlPaneReused:     {session: "work", launchID: ctlIDNewer, container: "claude-cenci-a-3", runtime: "docker"},
	ctlPaneUntagged:   {session: "work"},
	ctlPaneBadCtr:     {session: "work", launchID: ctlIDBadCtr, container: "postgres", runtime: "docker"},
	ctlPaneBadRuntime: {session: "work", launchID: ctlIDBadRt, container: ctlContainerA, runtime: "lxc"},
	ctlPaneNamed:      {session: "o-b-7 babysit o/b", launchID: ctlIDB, container: ctlContainerB, runtime: "docker"},
	ctlPaneTitled:     {session: ctlTitledSession, launchID: ctlIDTitled, container: "claude-cenci-a-4", runtime: "docker"},
}

// ctlTitledSession is the session ctlPaneTitled sits in; ctlTmuxPanes is the
// daemon's own tmux view of that pane, whose window name and title name the
// requested target (o/a PR 7) too. None of that text is a launch binding.
const ctlTitledSession = "o-a-7 babysit o/a"

var ctlTmuxPanes = []tmux.PaneInfo{{
	SessionName: ctlTitledSession, WindowIndex: "3", WindowName: "o/a#7 babysit", PaneIndex: "0",
	PaneCurrentCmd: "claude", PaneTitle: "babysit o/a PR 7", PaneID: ctlPaneTitled,
}}

func ctlPaneRead(_ context.Context, _, pane string) (armPaneInfo, error) {
	if pane == ctlPaneMalformed {
		return armPaneInfo{}, errArmPaneMalformed
	}
	if info, ok := ctlPanes[pane]; ok {
		return info, nil
	}
	return armPaneInfo{}, errArmPaneGone
}

// ctlContainerOrigin is each container's checkout origin: every sandbox and
// every refine run here is a checkout of o/a.
func ctlContainerOrigin(container string) string {
	if strings.HasPrefix(container, "claude-cenci-") {
		return "o/a"
	}
	return ""
}

// ctlResolve is hostrepo.ResolveContainer's contract: the container's host
// checkout when its origin names the requested repo, else ErrNoMatch.
func ctlResolve(_ context.Context, _, container, repo string) (string, error) {
	if origin := ctlContainerOrigin(container); origin != "" && strings.EqualFold(origin, repo) {
		return "/host/checkouts/" + container, nil
	}
	return "", fmt.Errorf("%s: %w", container, hostrepo.ErrNoMatch)
}

// -- the refine-run record world ----------------------------------------------

// ctlRun is one refine run in the record store: a paneless launch.
type ctlRun struct {
	key                   refinerun.Key
	backend               string
	launchID              string
	window, pane, address string
	container, runtime    string
}

var (
	// ctlActiveRun is Active: its pane carries its launch ID and a process does.
	ctlActiveRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 11, Workflow: refinerun.WorkflowImplement}, backend: refinerun.BackendTmux,
		launchID: "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1", window: "@4", pane: "%41", container: "claude-cenci-r-1", runtime: "docker"}
	// ctlSecondActiveRun is a second Active run of the same repository.
	ctlSecondActiveRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 15, Workflow: refinerun.WorkflowImplement}, backend: refinerun.BackendTmux,
		launchID: "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5", window: "@6", pane: "%61", container: "claude-cenci-r-5", runtime: "docker"}
	// ctlExitedRun stopped: its window is gone and no process carries its ID.
	ctlExitedRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 12, Workflow: refinerun.WorkflowImplement}, backend: refinerun.BackendTmux,
		launchID: "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2", window: "@5", pane: "%51", container: "claude-cenci-r-2", runtime: "docker"}
	// ctlHerdrNoProcRun's Herdr address resolves to the recorded terminal, but no
	// process carries its launch ID: a reused terminal address.
	ctlHerdrNoProcRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 13, Workflow: refinerun.WorkflowRefine}, backend: refinerun.BackendHerdr,
		launchID: "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3", address: "t1a2", container: "claude-cenci-r-3", runtime: "docker"}
	// ctlHerdrUnreachableRun's Herdr Core cannot be reached.
	ctlHerdrUnreachableRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 14, Workflow: refinerun.WorkflowRefine}, backend: refinerun.BackendHerdr,
		launchID: "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4", address: "t3b4", container: "claude-cenci-r-4", runtime: "docker"}

	ctlAllRuns = []ctlRun{ctlActiveRun, ctlSecondActiveRun, ctlExitedRun, ctlHerdrNoProcRun, ctlHerdrUnreachableRun}
)

// The tmux server the tmux runs were launched on, and the Herdr terminal
// evidence Confirm records (formats from internal/refinerun's own fixtures).
const (
	ctlRecordSocket  = "/tmp/tmux-1000/cenci"
	ctlRecordSession = "cenci"
	ctlTermPid       = 5150
	ctlCreatedMs     = 1700000000000
	ctlBootID        = "0123abcd-0123-4abc-8def-0123456789ab"
	ctlTermStart     = "9000@" + ctlBootID
	ctlInstance      = "777:8000@" + ctlBootID
)

// ctlRecordWorld is a refine-run store directory and the fake probes its
// classifier sees. slow makes the launch-process probe wait out the caller's
// deadline.
type ctlRecordWorld struct {
	dir   string
	seams refinerun.Seams
	slow  atomic.Bool
}

func newCtlRecordWorld(t *testing.T, dir string) *ctlRecordWorld {
	t.Helper()
	w := &ctlRecordWorld{dir: dir}
	runs := map[string]ctlRun{}
	for _, r := range ctlAllRuns {
		runs[r.launchID] = r
	}
	w.seams = refinerun.Seams{
		Process: func(int) (string, bool) { return "", false },
		WindowPanes: func(socket, window string) ([]tmux.PaneProc, error) {
			if socket != ctlRecordSocket {
				return nil, errors.New("unexpected socket")
			}
			for _, r := range []ctlRun{ctlActiveRun, ctlSecondActiveRun} {
				if window == r.window {
					return []tmux.PaneProc{{PaneID: r.pane, PanePID: "77", PaneDead: "0", LaunchID: r.launchID, Container: r.container, Runtime: r.runtime}}, nil
				}
			}
			if window == ctlExitedRun.window {
				return nil, fmt.Errorf("list-panes: %w", tmux.ErrWindowGone)
			}
			return nil, errors.New("unexpected window")
		},
		Panes: func(string) ([]tmux.PaneInfo, error) { return nil, errors.New("not listed") },
		LaunchProcesses: func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
			if w.slow.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			r, ok := runs[id]
			if !ok || r.container != container || r.runtime != rt {
				return nil, errors.New("unexpected launch")
			}
			if r.launchID == ctlActiveRun.launchID || r.launchID == ctlSecondActiveRun.launchID {
				return make([]sandbox.ProcTarget, 1), nil
			}
			return nil, nil
		},
		RunningContainers: func(context.Context, string) ([]string, error) { return nil, errors.New("not listed") },
		Herdr:             func(context.Context, string) herdr.Result { return herdr.Unreachable },
		Terminal: func(_ context.Context, target string) (herdr.Terminal, herdr.Result) {
			if target != ctlHerdrNoProcRun.address {
				return herdr.Terminal{}, herdr.Unreachable
			}
			return herdr.Terminal{Address: target, Name: "13-refine", CreatedMs: ctlCreatedMs, Pid: ctlTermPid, State: "live"}, herdr.Present
		},
		HostProcess: func(pid int) refinerun.HostState {
			if pid != ctlTermPid {
				return refinerun.HostState{}
			}
			return refinerun.HostState{Start: ctlTermStart, Instance: ctlInstance}
		},
		LaunchEnv: func(int, string, string) (bool, bool) { return false, false },
		Now:       func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) },
	}
	return w
}

// place reserves and confirms r in the world's store, as `cenci run` would.
func (w *ctlRecordWorld) place(t *testing.T, r ctlRun) {
	t.Helper()
	s := refinerun.New(w.dir, refinerun.Options{Seams: w.seams})
	l := refinerun.Launch{LauncherPID: 4242, LauncherStart: "1000", Backend: r.backend, LaunchID: r.launchID}
	p := refinerun.Placement{Address: r.address, Container: r.container, Runtime: r.runtime}
	if r.backend == refinerun.BackendTmux {
		l.Socket, l.Session = ctlRecordSocket, ctlRecordSession
		p.WindowID, p.PaneID = r.window, r.pane
	}
	res, err := s.Reserve(t.Context(), r.key, l)
	if err != nil || res.State != refinerun.Fresh {
		t.Fatalf("Reserve %v: %+v, %v", r.key, res, err)
	}
	if err := s.Confirm(r.key, r.launchID, res.Record.Generation, p); err != nil {
		t.Fatalf("Confirm %v: %v", r.key, err)
	}
}

// -- the harness ----------------------------------------------------------------

// ctlSupervisor is a real `babysit <pr>` stand-in with its host state file,
// lock and confirmed supervision record.
type ctlSupervisor struct {
	pid                 int
	done                chan struct{}
	state, lock, record string
	repo, pr            string
}

// ctlHarness is a daemon with the real forwarded babysit seams over a temp
// state home, the matrix's pane read and container resolution, and a real
// refine-run store holding every ctlAllRuns run. Every request goes through
// send, which also checks the P9 rule on its reply and the verbose log.
type ctlHarness struct {
	d         *Daemon
	tmux      *tmuxtest.MockClient // the daemon's own tmux view (ctlTmuxPanes)
	stateHome string
	calls     *armSeamCalls
	records   *ctlRecordWorld
	logBuf    *bytes.Buffer
	advance   func(time.Duration)

	stopSeam, statusSeam atomic.Int32
	lookups              atomic.Int32

	// forbidden is every value no reply or log line may carry.
	forbidden []string
}

func newCtlHarness(t *testing.T) *ctlHarness {
	t.Helper()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Skipf("the supervisor ownership check needs a readable procfs: %v", err)
	}
	h := &ctlHarness{}
	h.calls = installArmSeams(t, ctlPaneRead, ctlResolve, okStart())
	h.stateHome = isolateCtlEnv(t)
	h.advance = freezeArmClock(t)

	h.records = newCtlRecordWorld(t, filepath.Join(t.TempDir(), "cenci", "refine-runs"))
	for _, r := range ctlAllRuns {
		h.records.place(t, r)
	}
	store := refinerun.New(h.records.dir, refinerun.Options{Seams: h.records.seams})

	h.tmux = &tmuxtest.MockClient{Panes: slices.Clone(ctlTmuxPanes)}
	h.d = newTestDaemon(h.tmux)
	h.d.cfg.Verbose = true
	h.d.babysitStop = func(repo string, pr int) error {
		h.stopSeam.Add(1)
		return hostBabysitStop(repo, pr)
	}
	h.d.babysitStatus = func(repo string, pr int) (ipc.BabysitStatus, error) {
		h.statusSeam.Add(1)
		return hostBabysitStatus(repo, pr)
	}
	h.d.babysitLaunchLookup = func(ctx context.Context, id string) (refinerun.LaunchMatch, error) {
		h.lookups.Add(1)
		return store.LookupLaunch(ctx, id)
	}

	h.logBuf = captureLog(t)
	flags := log.Flags()
	log.SetFlags(0) // no timestamp digits a PID could collide with
	t.Cleanup(func() { log.SetFlags(flags) })

	h.forbidden = []string{h.stateHome, h.records.dir, "/host/checkouts", ctlRecordSocket,
		ctlIDA, ctlIDB, ctlIDTitled, ctlIDNewer, ctlIDOlder, ctlIDBadCtr, ctlIDBadRt, ctlIDNowhere}
	for _, r := range ctlAllRuns {
		h.forbidden = append(h.forbidden, r.launchID)
	}
	return h
}

// supervise starts a throwaway process whose command line names babysit and
// the PR (what the real ownership check reads; never this test binary, see
// watch/docs/test-isolation.md) and records it as repo's supervisor of pr: a
// running state file, the lock naming its pid and a confirmed supervision
// record, so a request that wrongly got through would signal it and rewrite all
// three.
func (h *ctlHarness) supervise(t *testing.T, repo, pr string) *ctlSupervisor {
	t.Helper()
	// The identity is the supervisor's own argv head, `babysit <pr>`: the PR must be
	// the token right after `babysit` (#1987). sleep adds the trailing 30 to the
	// PR as seconds, which the cleanup below cuts short.
	identity := "babysit\x00" + pr + "\x00"
	// A shell can exec its last command and lose the babysit identity
	// between status and stop. Give the long-lived process its own name.
	cmd := exec.Command("sleep", "30")
	cmd.Args = []string{"babysit", pr, "30"}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start supervisor stand-in: %v", err)
	}
	s := &ctlSupervisor{pid: cmd.Process.Pid, done: make(chan struct{}), repo: repo, pr: pr}
	go func() {
		_ = cmd.Wait()
		close(s.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
	})
	// Just after Start, Linux can still show an empty cmdline or this test
	// binary's own argv. Publish the supervisor only once its identity is
	// readable by the real check.
	path := filepath.Join("/proc", strconv.Itoa(s.pid), "cmdline")
	read := func() ([]byte, error) { return os.ReadFile(path) }
	if err := waitSupervisorIdentity(read, identity, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	h.forbidden = append(h.forbidden, strconv.Itoa(s.pid))

	s.state = writeBabysitState(t, h.stateHome, repo, pr,
		fmt.Sprintf(`{"schemaVersion":2,"pr":%q,"repo":%q,"pid":%d,"status":"running"}`, pr, repo, s.pid))
	s.lock = s.state + ".lock"
	if err := os.WriteFile(s.lock, fmt.Appendf(nil, "%d\n", s.pid), 0o600); err != nil {
		t.Fatal(err)
	}
	supDir := filepath.Join(filepath.Dir(s.state), "supervision")
	if err := os.MkdirAll(supDir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.record = filepath.Join(supDir, filepath.Base(s.state))
	rec := fmt.Sprintf(`{"schema":1,"repo":%q,"pr":%s,"generation":1,"state":"confirmed","origin":"process:1:1",`+
		`"requester":{"pid":%d,"start":""},"child":{"pid":%d,"start":""},"owner":{"pid":%d,"start":""},`+
		`"reason":"","updatedAt":"2026-12-14T12:00:00Z"}`, repo, pr, s.pid, s.pid, s.pid)
	if err := os.WriteFile(s.record, []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// waitSupervisorIdentity polls read, a stand-in's command line, until it starts
// with identity. Any other command line, empty or not, is read again until limit
// has passed; a read error fails at once.
func waitSupervisorIdentity(read func() ([]byte, error), identity string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		raw, err := read()
		if err != nil {
			return fmt.Errorf("read supervisor stand-in identity: %w", err)
		}
		if strings.HasPrefix(string(raw), identity) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("supervisor stand-in argv = %q after %v, want it to start with %q", raw, limit, identity)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestBabysitControlIdentity_SupervisorIdentityWait is the stand-in's start-up
// wait (#2118) with an injected read, because the race cannot be forced through
// a real process. Each row lists what successive reads return, the last one
// repeating.
func TestBabysitControlIdentity_SupervisorIdentityWait(t *testing.T) {
	const (
		identity = "babysit\x007\x00"
		standIn  = identity + "30\x00"
		testArgv = "daemon.test\x00-test.testlogfile=/tmp/testlog.txt\x00"
	)
	// A success returns at the first matching read, so its limit is the
	// stand-in's own. A deadline row waits its whole limit, so that one is short.
	const long, short = 2 * time.Second, 50 * time.Millisecond
	gone := fmt.Errorf("open /proc/1/cmdline: %w", os.ErrNotExist)

	type reply struct {
		argv string
		err  error
	}
	for _, tc := range []struct {
		name    string
		replies []reply
		limit   time.Duration
		// Exactly one of the three outcomes.
		succeeds, timesOut, readFails bool
	}{
		{name: "the test binary's argv, then the identity", replies: []reply{{argv: testArgv}, {argv: standIn}}, limit: long, succeeds: true},
		{name: "an empty command line, then the identity", replies: []reply{{argv: ""}, {argv: standIn}}, limit: long, succeeds: true},
		{name: "never the identity: the last argv read is reported", replies: []reply{{argv: "sh\x00-c\x00"}, {argv: testArgv}}, limit: short, timesOut: true},
		{name: "empty until the deadline", replies: []reply{{argv: ""}}, limit: short, timesOut: true},
		{name: "a stand-in for PR 77 is not PR 7", replies: []reply{{argv: "babysit\x0077\x0030\x00"}}, limit: short, timesOut: true},
		{name: "a read error fails at once", replies: []reply{{err: gone}}, limit: long, readFails: true},
		{name: "a read error after a mismatched argv fails at once", replies: []reply{{argv: testArgv}, {err: gone}}, limit: long, readFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, last := 0, ""
			read := func() ([]byte, error) {
				r := tc.replies[min(reads, len(tc.replies)-1)]
				reads++
				last = r.argv
				return []byte(r.argv), r.err
			}

			start := time.Now()
			err := waitSupervisorIdentity(read, identity, tc.limit)
			elapsed := time.Since(start)

			switch {
			case tc.succeeds:
				if err != nil {
					t.Fatalf("wait = %v, want success", err)
				}
				if reads != len(tc.replies) {
					t.Errorf("reads = %d, want %d: the wait ends at the first matching read", reads, len(tc.replies))
				}
			case tc.readFails:
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wait = %v, want the read error %v", err, gone)
				}
				if reads != len(tc.replies) {
					t.Errorf("reads = %d, want %d: a read error is not retried", reads, len(tc.replies))
				}
			case tc.timesOut:
				if err == nil {
					t.Fatal("wait succeeded, want a failure at the deadline")
				}
				if elapsed < tc.limit {
					t.Errorf("failed after %v, want the wait to last its %v limit", elapsed, tc.limit)
				}
				for _, want := range []string{fmt.Sprintf("%q", last), fmt.Sprintf("%q", identity)} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("failure %q does not carry %s", err, want)
					}
				}
			}
		})
	}
}

// stateTree is every regular file under the babysit state directory (state
// files, locks, supervision records) as path -> bytes.
func (h *ctlHarness) stateTree(t *testing.T) map[string]string {
	t.Helper()
	tree := map[string]string{}
	root := filepath.Join(h.stateHome, "cenci", "babysit")
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			tree[path] = string(b)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return tree
}

// ctlReply is one handler reply: ack, reason, and the status object a status
// ack carries (nil for a stop and for every nack).
type ctlReply struct {
	ok     bool
	reason string
	status *ipc.BabysitStatus
}

// send runs one stop or status request on a fresh control token and checks P9:
// neither the reply nor any verbose log line it produced carries a launch ID, a
// host path or a supervisor PID.
func (h *ctlHarness) send(t *testing.T, kind string, req ctlRequest) ctlReply {
	t.Helper()
	h.advance(armBucketRefill) // a fresh token: the matrix is not about the rate
	h.logBuf.Reset()
	var r ctlReply
	if kind == "stop" {
		resp := h.d.handleBabysitStop(req)
		r = ctlReply{ok: resp.OK, reason: resp.Reason}
	} else {
		resp := h.d.handleBabysitStatus(ipc.BabysitStatusRequest(req))
		r = ctlReply{ok: resp.OK, reason: resp.Reason, status: resp.Status}
	}
	logged := h.logBuf.String()
	if !r.ok && logged == "" {
		t.Errorf("%s %+v: a nack wrote no verbose log line (the P9 check would be vacuous)", kind, req)
	}
	for _, leak := range h.forbidden {
		if strings.Contains(r.reason, leak) {
			t.Errorf("%s reply %q carries %q", kind, r.reason, leak)
		}
		if strings.Contains(logged, leak) {
			t.Errorf("%s log %q carries %q", kind, logged, leak)
		}
	}
	if r.status != nil {
		raw := fmt.Sprintf("%+v", *r.status)
		for _, leak := range h.forbidden {
			if strings.Contains(raw, leak) {
				t.Errorf("status ack %s carries %q", raw, leak)
			}
		}
	}
	return r
}

// requireUntouched is P25: the rejected request left every state file, lock and
// supervision record byte-identical (and created none), signalled no
// supervisor and returned no status object.
func (h *ctlHarness) requireUntouched(t *testing.T, before map[string]string, r ctlReply, sups ...*ctlSupervisor) {
	t.Helper()
	if r.status != nil {
		t.Errorf("a rejected request returned the status object %+v", *r.status)
	}
	if after := h.stateTree(t); !reflect.DeepEqual(before, after) {
		t.Errorf("babysit state changed by a rejected request:\nbefore %v\nafter  %v", before, after)
	}
	for _, s := range sups {
		select {
		case <-s.done:
			t.Errorf("supervisor %s#%s exited: a rejected request signalled it", s.repo, s.pr)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

var ctlKindNames = []string{"stop", "status"}

// -- P8, P19, P20, P21, P23, P24, P25: every identity failure ---------------------

// TestBabysitControlIdentity_EveryIdentityFailureNacksTheOneReason is P8 with
// P19 (a stopped launch), P20 (a reused terminal address), P21 (an unreachable
// Herdr Core), P23 (a legacy client), P24 (target text that does not bind) and
// P25: o/a's PR 7 has a live supervisor, each request asks to stop or read it,
// and every one nacks with the one launch-unverified reason, leaves the state
// byte-identical, signals nothing and never reaches the stop/status seam.
func TestBabysitControlIdentity_EveryIdentityFailureNacksTheOneReason(t *testing.T) {
	paneRow := func(pane, id string) ctlRequest {
		return ctlRequest{PR: "7", Repo: "o/a", TmuxPane: pane, LaunchID: id}
	}
	record := func(id string) ctlRequest { return ctlRequest{PR: "7", Repo: "o/a", TmuxPane: "", LaunchID: id} }
	rows := []struct {
		name string
		req  ctlRequest
	}{
		// The pane binding.
		{"P23 legacy client with a pane and no launch_id", paneRow(ctlPaneA, "")},
		{"malformed launch ID", paneRow(ctlPaneA, strings.ToUpper(ctlIDA))},
		{"launch ID one character short", paneRow(ctlPaneA, ctlIDA[1:])},
		{"P18 sandbox A's launch ID with sandbox B's pane", paneRow(ctlPaneB, ctlIDA)},
		{"P20 stale launch ID on a pane id reused by a newer launch", paneRow(ctlPaneReused, ctlIDOlder)},
		{"P19 the launch's pane is gone", paneRow(ctlPaneGone, ctlIDA)},
		{"untagged host pane", paneRow(ctlPaneUntagged, ctlIDA)},
		{"malformed pane read", paneRow(ctlPaneMalformed, ctlIDA)},
		{"malformed tmux_pane", paneRow("5", ctlIDA)},
		{"tmux_pane with a trailing command", paneRow(ctlPaneA+";kill", ctlIDA)},
		{"pane container option is not a sandbox", paneRow(ctlPaneBadCtr, ctlIDBadCtr)},
		{"pane runtime option is not docker or podman", paneRow(ctlPaneBadRuntime, ctlIDBadRt)},
		{"P24 session named for the target, launch ID not the pane's", ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneNamed, LaunchID: ctlIDA}},
		{"P24 window name and title name the target, launch ID not the pane's", paneRow(ctlPaneTitled, ctlIDA)},
		{"a failed pane check never falls back to an Active record", paneRow(ctlPaneGone, ctlActiveRun.launchID)},
		// The refine-run record.
		{"P23 legacy client with neither pane nor launch_id", record("")},
		{"paneless malformed launch ID", record("not-a-launch-id")},
		{"no record carries the launch ID", record(ctlIDNowhere)},
		{"P19 the run's record is Exited", record(ctlExitedRun.launchID)},
		{"P20 Herdr address resolves, no process carries the launch ID", record(ctlHerdrNoProcRun.launchID)},
		{"P21 Herdr Core unreachable", record(ctlHerdrUnreachableRun.launchID)},
		{"a pane-bound sandbox's launch ID has no record", record(ctlIDA)},
	}
	// The P24 window-name row is only meaningful while its pane's session,
	// window name and title really name the requested target.
	if tp := ctlTmuxPanes[0]; tp.PaneID != ctlPaneTitled ||
		!strings.Contains(tp.WindowName, "o/a") || !strings.Contains(tp.PaneTitle, "o/a") ||
		!strings.Contains(ctlPanes[ctlPaneTitled].session, "o/a") || ctlPanes[ctlPaneTitled].launchID == ctlIDA {
		t.Fatalf("P24 fixture %+v / %+v no longer names o/a with another launch's ID", tp, ctlPanes[ctlPaneTitled])
	}
	for _, kind := range ctlKindNames {
		for _, row := range rows {
			t.Run(kind+"/"+row.name, func(t *testing.T) {
				h := newCtlHarness(t)
				sup := h.supervise(t, "o/a", "7")
				before := h.stateTree(t)
				inspects := h.calls.resolve.Load()
				tmuxLists, tmuxCalls := h.tmux.ListCalls, len(h.tmux.Sockets)

				r := h.send(t, kind, row.req)

				if r.ok || r.reason != ReasonBabysitControlLaunchUnverified {
					t.Fatalf("ok=%v reason=%q, want a %q nack", r.ok, r.reason, ReasonBabysitControlLaunchUnverified)
				}
				h.requireUntouched(t, before, r, sup)
				if s, st := h.stopSeam.Load(), h.statusSeam.Load(); s != 0 || st != 0 {
					t.Errorf("stop/status seam calls = %d/%d, want none before a verified launch", s, st)
				}
				if got := h.calls.resolve.Load(); got != inspects {
					t.Errorf("container inspects grew from %d to %d: an unverified launch must not be inspected", inspects, got)
				}
				if row.req.TmuxPane != "" && h.lookups.Load() != 0 {
					t.Errorf("record lookups = %d for a request with a pane, want 0: no fallback", h.lookups.Load())
				}
				if h.tmux.ListCalls != tmuxLists || len(h.tmux.Sockets) != tmuxCalls {
					t.Errorf("the daemon's tmux view was consulted (lists %d->%d, calls %d->%d): window names and titles are never identity",
						tmuxLists, h.tmux.ListCalls, tmuxCalls, len(h.tmux.Sockets))
				}
			})
		}
	}
}

// TestBabysitControlIdentity_MalformedPaneIsNeverRead is Q&A 5: a non-empty
// tmux_pane that is not a tmux pane id is an identity failure on its own -- the
// one fixed reason with no pane read and no record fallback, so a hostile value
// never reaches a tmux argv.
func TestBabysitControlIdentity_MalformedPaneIsNeverRead(t *testing.T) {
	for _, kind := range ctlKindNames {
		for _, pane := range []string{"5", "%", "%-1", "%1 ", ctlPaneA + ";kill", "-t%1", "%1\n%2"} {
			t.Run(fmt.Sprintf("%s/%q", kind, pane), func(t *testing.T) {
				h := newCtlHarness(t)
				sup := h.supervise(t, "o/a", "7")
				before := h.stateTree(t)

				r := h.send(t, kind, ctlRequest{PR: "7", Repo: "o/a", TmuxPane: pane, LaunchID: ctlIDA})

				if r.ok || r.reason != ReasonBabysitControlLaunchUnverified {
					t.Fatalf("ok=%v reason=%q, want a %q nack", r.ok, r.reason, ReasonBabysitControlLaunchUnverified)
				}
				if got := h.calls.recordedPaneReads(); len(got) != 0 {
					t.Errorf("pane reads = %+v for a malformed tmux_pane, want none", got)
				}
				if n := h.lookups.Load(); n != 0 {
					t.Errorf("record lookups = %d for a malformed tmux_pane, want 0: no fallback", n)
				}
				if n := h.calls.resolve.Load(); n != 0 {
					t.Errorf("container inspects = %d for a malformed tmux_pane, want 0", n)
				}
				if s, st := h.stopSeam.Load(), h.statusSeam.Load(); s != 0 || st != 0 {
					t.Errorf("stop/status seam calls = %d/%d, want none", s, st)
				}
				h.requireUntouched(t, before, r, sup)
			})
		}
	}
}

// TestBabysitControlIdentity_SocketGoesThroughSanitizeTmuxSocket is the
// received-socket boundary, with arm's semantics
// (TestArmRequest_UntrustedSocketSendsNoDashS): a tmux_socket that
// Daemon.sanitizeTmuxSocket accepts is the one socket the pane read uses; one it
// rejects (shape, unprintable, or outside the trusted directory) is dropped to
// the daemon's ambient server ("") -- never read, never a nack by itself, and
// never echoed into a log line -- so the pane must still carry the request's
// launch ID on that server.
func TestBabysitControlIdentity_SocketGoesThroughSanitizeTmuxSocket(t *testing.T) {
	loose := t.TempDir() // 0755: not the trusted directory
	for _, kind := range ctlKindNames {
		for _, tc := range []struct {
			name       string
			socket     func(trusted string) string
			wantSocket func(trusted string) string // the socket the one pane read must use
		}{
			{"accepted: inside the trusted directory", func(d string) string { return filepath.Join(d, "a") }, func(d string) string { return filepath.Join(d, "a") }},
			{"rejected: outside the trusted directory", func(string) string { return filepath.Join(loose, "a") }, func(string) string { return "" }},
			{"rejected: nested below the trusted directory", func(d string) string { return filepath.Join(d, "sub", "a") }, func(string) string { return "" }},
			{"rejected: relative path", func(string) string { return "relative/a" }, func(string) string { return "" }},
			{"rejected: unprintable character", func(d string) string { return filepath.Join(d, "evil\x1b[31mred") }, func(string) string { return "" }},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				h := newCtlHarness(t)
				trusted := trustedSocketDir(t, h.d)
				socket := tc.socket(trusted)
				if tc.wantSocket(trusted) == "" {
					h.forbidden = append(h.forbidden, socket, "evil", "\x1b")
				}
				h.supervise(t, "o/a", "7")

				r := h.send(t, kind, ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, TmuxSocket: socket, LaunchID: ctlIDA})

				if !r.ok {
					t.Fatalf("nack %q: the pane carries the request's launch ID on the socket the daemon reads, want an ack", r.reason)
				}
				want := []armPaneRead{{tc.wantSocket(trusted), ctlPaneA}}
				if got := h.calls.recordedPaneReads(); !reflect.DeepEqual(got, want) {
					t.Errorf("pane reads = %+v, want exactly %+v: the received socket must go through sanitizeTmuxSocket", got, want)
				}
			})
		}
	}
}

// TestBabysitControlIdentity_ResolutionOverrunTimesOut is P8's timeout row: a
// pane read or a record lookup that runs past armSpawnBudget nacks with the
// timeout reason, not the identity reason, and touches nothing.
func TestBabysitControlIdentity_ResolutionOverrunTimesOut(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		req  ctlRequest
		slow func(h *ctlHarness)
	}{
		{"pane read", "stop", ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDA}, func(*ctlHarness) {
			armPaneIdentity = func(ctx context.Context, _, _ string) (armPaneInfo, error) {
				<-ctx.Done()
				return armPaneInfo{}, fmt.Errorf("tmux display-message: %w", ctx.Err())
			}
		}},
		{"record lookup", "status", ctlRequest{PR: "7", Repo: "o/a", LaunchID: ctlActiveRun.launchID}, func(h *ctlHarness) {
			h.records.slow.Store(true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCtlHarness(t)
			sup := h.supervise(t, "o/a", "7")
			before := h.stateTree(t)
			tc.slow(h)

			start := time.Now()
			r := h.send(t, tc.kind, tc.req)
			elapsed := time.Since(start)

			if r.ok || r.reason != ReasonArmResolutionTimedOut {
				t.Fatalf("ok=%v reason=%q, want a %q nack", r.ok, r.reason, ReasonArmResolutionTimedOut)
			}
			if elapsed < armSpawnBudget || elapsed > armSpawnBudget+3*time.Second {
				t.Errorf("took %v, want the request bounded by armSpawnBudget (%v)", elapsed, armSpawnBudget)
			}
			h.requireUntouched(t, before, r, sup)
			if got := h.calls.resolve.Load(); got != 0 {
				t.Errorf("container inspects = %d after an overrun, want 0", got)
			}
		})
	}
}

// -- P10: a verified launch acts on its own repository's supervisor ---------------

// TestBabysitControlIdentity_VerifiedLaunchActsOnItsOwnSupervisor is P10 on both
// identity sources: the status ack carries o/a PR 7's status object, and the stop
// ends that supervisor, leaves the stopped state and marks the supervision record
// stopped.
func TestBabysitControlIdentity_VerifiedLaunchActsOnItsOwnSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name          string
		req           ctlRequest
		wantContainer string
	}{
		{"pane binding", ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDA}, ctlContainerA},
		{"Active refine-run record", ctlRequest{PR: "7", Repo: "o/a", LaunchID: ctlActiveRun.launchID}, ctlActiveRun.container},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCtlHarness(t)
			sup := h.supervise(t, "o/a", "7")

			st := h.send(t, "status", tc.req)
			if !st.ok || st.status == nil {
				t.Fatalf("status: ok=%v reason=%q status=%v, want an ack with a status object", st.ok, st.reason, st.status)
			}
			if st.status.PR != 7 || st.status.Repo != "o/a" || st.status.Status != "running" || !st.status.SupervisorLive {
				t.Errorf("status = %+v, want o/a PR 7, running, supervisor live", *st.status)
			}

			stop := h.send(t, "stop", tc.req)
			if !stop.ok {
				t.Fatalf("stop: nacked %q, want an ack", stop.reason)
			}
			select {
			case <-sup.done:
			case <-time.After(5 * time.Second):
				t.Fatal("the verified stop did not end the supervisor")
			}
			state, err := os.ReadFile(sup.state)
			if err != nil || !strings.Contains(string(state), `"status": "stopped"`) {
				t.Errorf("state after the stop = %q (err %v), want the stopped state kept", state, err)
			}
			if _, err := os.Stat(sup.lock); !os.IsNotExist(err) {
				t.Errorf("lock after the stop: stat err = %v, want it removed", err)
			}
			rec, err := os.ReadFile(sup.record)
			if err != nil || !strings.Contains(string(rec), `"state":"stopped"`) {
				t.Errorf("supervision record after the stop = %q (err %v), want it marked stopped", rec, err)
			}

			want := []armResolveCall{{"docker", tc.wantContainer, "o/a"}, {"docker", tc.wantContainer, "o/a"}}
			if got := h.calls.recordedResolves(); !reflect.DeepEqual(got, want) {
				t.Errorf("container resolutions = %+v, want only the launch's own container %+v", got, want)
			}
		})
	}
}

// -- P18: two running sandboxes of one repository -------------------------------

// TestBabysitControlIdentity_TwoSandboxesOfOneRepo is P18: with two sandboxes of
// o/a running (two panes, and two Active refine runs), a request carrying one
// sandbox's launch ID with the other's pane nacks, and each verified request
// resolves only its own container.
func TestBabysitControlIdentity_TwoSandboxesOfOneRepo(t *testing.T) {
	h := newCtlHarness(t)
	sup := h.supervise(t, "o/a", "7")
	before := h.stateTree(t)

	for _, req := range []ctlRequest{
		{PR: "7", Repo: "o/a", TmuxPane: ctlPaneB, LaunchID: ctlIDA},
		{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDB},
	} {
		for _, kind := range ctlKindNames {
			r := h.send(t, kind, req)
			if r.ok || r.reason != ReasonBabysitControlLaunchUnverified {
				t.Errorf("%s with pane %s and the other sandbox's launch ID: ok=%v reason=%q, want %q", kind, req.TmuxPane, r.ok, r.reason, ReasonBabysitControlLaunchUnverified)
			}
			h.requireUntouched(t, before, r, sup)
		}
	}
	if got := h.calls.recordedResolves(); len(got) != 0 {
		t.Fatalf("container resolutions = %+v after the crossed requests, want none", got)
	}

	for _, tc := range []struct {
		req       ctlRequest
		container string
	}{
		{ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDA}, ctlContainerA},
		{ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneB, LaunchID: ctlIDB}, ctlContainerB},
		{ctlRequest{PR: "7", Repo: "o/a", LaunchID: ctlActiveRun.launchID}, ctlActiveRun.container},
		{ctlRequest{PR: "7", Repo: "o/a", LaunchID: ctlSecondActiveRun.launchID}, ctlSecondActiveRun.container},
	} {
		n := len(h.calls.recordedResolves())
		r := h.send(t, "status", tc.req)
		if !r.ok || r.status == nil || r.status.Repo != "o/a" || r.status.PR != 7 {
			t.Errorf("verified status (pane %q): ok=%v reason=%q status=%v, want o/a PR 7's status", tc.req.TmuxPane, r.ok, r.reason, r.status)
		}
		want := []armResolveCall{{"docker", tc.container, "o/a"}}
		if got := h.calls.recordedResolves()[n:]; !reflect.DeepEqual(got, want) {
			t.Errorf("verified request (pane %q) resolved %+v, want only its own container %+v", tc.req.TmuxPane, got, want)
		}
	}
}

// -- P22: another repository with the same PR number ----------------------------

// TestBabysitControlIdentity_AnotherRepoWithTheSamePRNumber is P22 (and P25): a
// verified sandbox of o/a asking to stop or read o/b's PR 7 nacks, and o/b's
// PR 7 state file, lock and supervision record stay byte-identical with its
// supervisor still running. On the pane path the launch's own container does not
// resolve to o/b; on the record path the record's own repository is not o/b, so
// nothing is inspected. A state file at o/a's own path whose recorded Repo is
// o/b is refused by the forwarded seam as no supervisor of o/a.
func TestBabysitControlIdentity_AnotherRepoWithTheSamePRNumber(t *testing.T) {
	for _, kind := range ctlKindNames {
		t.Run(kind, func(t *testing.T) {
			h := newCtlHarness(t)
			own := h.supervise(t, "o/a", "7")
			other := h.supervise(t, "o/b", "7")
			before := h.stateTree(t)

			for _, tc := range []struct {
				name         string
				req          ctlRequest
				wantInspects int
			}{
				{"pane-bound sandbox of o/a", ctlRequest{PR: "7", Repo: "o/b", TmuxPane: ctlPaneA, LaunchID: ctlIDA}, 1},
				// B's own launch, in a session named for o/b PR 7: the name
				// redirects nothing, only the container's origin counts.
				{"pane session names o/b", ctlRequest{PR: "7", Repo: "o/b", TmuxPane: ctlPaneNamed, LaunchID: ctlIDB}, 1},
				{"Active refine run of o/a", ctlRequest{PR: "7", Repo: "o/b", LaunchID: ctlActiveRun.launchID}, 0},
				{"Active refine run of o/a, repo in another case", ctlRequest{PR: "7", Repo: "O/B", LaunchID: ctlActiveRun.launchID}, 0},
			} {
				n := len(h.calls.recordedResolves())
				r := h.send(t, kind, tc.req)
				if r.ok || r.reason != ReasonArmHostRepoNotFound {
					t.Errorf("%s: ok=%v reason=%q, want a %q nack", tc.name, r.ok, r.reason, ReasonArmHostRepoNotFound)
				}
				if got := len(h.calls.recordedResolves()) - n; got != tc.wantInspects {
					t.Errorf("%s: container inspects = %d, want %d", tc.name, got, tc.wantInspects)
				}
				h.requireUntouched(t, before, r, own, other)
			}
			if s, st := h.stopSeam.Load(), h.statusSeam.Load(); s != 0 || st != 0 {
				t.Errorf("stop/status seam calls = %d/%d, want none for another repository", s, st)
			}

			// o/a's own state path records o/b: the verified request reaches the
			// forwarded seam, which refuses it before any side effect.
			path := hostStateFile(h.stateHome, "o/a", "8")
			body := fmt.Sprintf(`{"schemaVersion":2,"pr":"8","repo":"o/b","pid":%d,"status":"running"}`, other.pid)
			writeBabysitState(t, h.stateHome, "o/a", "8", body)
			if err := os.WriteFile(path+".lock", fmt.Appendf(nil, "%d\n", other.pid), 0o600); err != nil {
				t.Fatal(err)
			}
			before = h.stateTree(t)
			r := h.send(t, kind, ctlRequest{PR: "8", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDA})
			if r.ok || r.reason != "no supervisor found for PR #8" {
				t.Errorf("state recorded for o/b at o/a's path: ok=%v reason=%q, want %q", r.ok, r.reason, "no supervisor found for PR #8")
			}
			h.requireUntouched(t, before, r, own, other)
		})
	}
}

// -- P9: a verified request's seam failure logs no host detail -------------------

// TestBabysitControlIdentity_SeamFailureLogsNoHostDetail is P9 past admission:
// the real stop seam's error for an unverifiable recorded process names its PID
// and the unreadable state's names its path, yet neither the reply nor the
// verbose log line carries either (send checks both).
func TestBabysitControlIdentity_SeamFailureLogsNoHostDetail(t *testing.T) {
	h := newCtlHarness(t)
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	t.Cleanup(func() {
		_ = sleeper.Process.Kill()
		_ = sleeper.Wait()
	})
	h.forbidden = append(h.forbidden, strconv.Itoa(sleeper.Process.Pid))
	writeBabysitState(t, h.stateHome, "o/a", "7",
		fmt.Sprintf(`{"schemaVersion":2,"pr":"7","repo":"o/a","pid":%d,"status":"running"}`, sleeper.Process.Pid))
	writeBabysitState(t, h.stateHome, "o/a", "9", "{not json")
	req := ctlRequest{PR: "7", Repo: "o/a", TmuxPane: ctlPaneA, LaunchID: ctlIDA}

	if r := h.send(t, "stop", req); r.ok || r.reason != ReasonBabysitStopUnverified {
		t.Errorf("stop of an unverifiable process: ok=%v reason=%q, want %q", r.ok, r.reason, ReasonBabysitStopUnverified)
	}
	req.PR = "9"
	for _, kind := range ctlKindNames {
		if r := h.send(t, kind, req); r.ok || r.reason != fmt.Sprintf(ReasonBabysitStateUnreadableFmt, 9) {
			t.Errorf("%s of an unreadable state: ok=%v reason=%q", kind, r.ok, r.reason)
		}
	}
}

// -- #2112: the host enrollment -------------------------------------------------

// enrolledCheckout gives container a real checkout with originRepo as its origin,
// resolved by the real hostrepo.ResolveContainer, and supervises o/b's PR 7: the
// supervisor a redirected request would act on.
func (h *ctlHarness) enrolledCheckout(t *testing.T, container, originRepo string) (string, *ctlSupervisor) {
	t.Helper()
	isolateGitEnv(t)
	checkout := newOriginCheckout(t, "https://github.com/"+originRepo+".git")
	useRealResolver(t, container, checkout)
	h.forbidden = append(h.forbidden, checkout, hostConfigPath(t))
	return checkout, h.supervise(t, "o/b", "7")
}

// requireEnrollmentRefusal sends req before the host config exists, which must be
// acked (the positive control: nothing but the enrollment refuses it), then
// writes the config and requires both kinds to be refused with want, leaving
// o/b's supervisor and its files as they were.
func (h *ctlHarness) requireEnrollmentRefusal(t *testing.T, req ctlRequest, enroll func(), want string, sup *ctlSupervisor) {
	t.Helper()
	if r := h.send(t, "status", req); !r.ok {
		t.Fatalf("status with nothing enrolled: nack %q, want an ack", r.reason)
	}
	enroll()
	before := h.stateTree(t)
	stops, statuses := h.stopSeam.Load(), h.statusSeam.Load()

	for _, kind := range ctlKindNames {
		r := h.send(t, kind, req)
		if r.ok || r.reason != want {
			t.Errorf("%s: ok=%v reason=%q, want a %q nack", kind, r.ok, r.reason, want)
		}
		h.requireUntouched(t, before, r, sup)
	}
	if s, st := h.stopSeam.Load(), h.statusSeam.Load(); s != stops || st != statuses {
		t.Errorf("stop/status seam calls grew by %d/%d, want none", s-stops, st-statuses)
	}
}

// TestBabysitControlEnrollment_PaneBoundRefusals is a pane-bound stop and status
// of o/b from a checkout whose origin names o/b. Every reply and log line is also
// free of the config path, the checkout and enrolled directories, the enrolled
// repository's name and the config's content (send).
func TestBabysitControlEnrollment_PaneBoundRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enroll func(t *testing.T, checkout, elsewhere string)
		want   string
	}{
		{"rewritten origin in a checkout enrolled as o/a", func(t *testing.T, checkout, _ string) {
			enrollRepos(t, hostEnrollment{"o/a", checkout})
		}, ReasonArmHostRepoNotFound},
		{"unenrolled checkout, repository enrolled elsewhere", func(t *testing.T, _, elsewhere string) {
			enrollRepos(t, hostEnrollment{"o/b", elsewhere})
		}, ReasonArmHostRepoNotFound},
		{"two repositories at one directory", func(t *testing.T, checkout, _ string) {
			enrollRepos(t, hostEnrollment{"o/a", checkout}, hostEnrollment{"o/b", checkout})
		}, ReasonArmHostRepoProbeFailed},
		{"config that is not JSON", func(t *testing.T, _, _ string) {
			writeHostConfig(t, `{"dispatch": "SECRET-CONFIG-CONTENT`)
		}, ReasonArmHostRepoProbeFailed},
		{"config that cannot be read", func(t *testing.T, _, _ string) {
			if err := os.MkdirAll(hostConfigPath(t), 0o700); err != nil {
				t.Fatal(err)
			}
		}, ReasonArmHostRepoProbeFailed},
		{"config with a relative dir", func(t *testing.T, _, _ string) {
			enrollRepos(t, hostEnrollment{"o/a", "SECRET-relative-dir"})
		}, ReasonArmHostRepoProbeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCtlHarness(t)
			checkout, sup := h.enrolledCheckout(t, ctlContainerA, "o/b")
			elsewhere := t.TempDir()
			h.forbidden = append(h.forbidden, elsewhere, "o/a", "SECRET")
			req := ctlRequest{PR: "7", Repo: "o/b", TmuxPane: ctlPaneA, LaunchID: ctlIDA}

			h.requireEnrollmentRefusal(t, req, func() { tc.enroll(t, checkout, elsewhere) }, tc.want, sup)
		})
	}
}

// TestBabysitControlEnrollment_LinkIntoAnEnrolledDirectory is a stop and status
// from an unenrolled worktree path that links into o/b's enrolled directory: the
// link is not an enrollment.
func TestBabysitControlEnrollment_LinkIntoAnEnrolledDirectory(t *testing.T) {
	h := newCtlHarness(t)
	enrolledDir, sup := h.enrolledCheckout(t, ctlContainerA, "o/b")
	link := linkedWorktreePath(t, enrolledDir)
	useRealResolver(t, ctlContainerA, link)
	h.forbidden = append(h.forbidden, link)
	req := ctlRequest{PR: "7", Repo: "o/b", TmuxPane: ctlPaneA, LaunchID: ctlIDA}

	h.requireEnrollmentRefusal(t, req, func() { enrollRepos(t, hostEnrollment{"o/b", enrolledDir}) }, ReasonArmHostRepoNotFound, sup)
}

// TestBabysitControlEnrollment_PanelessRecordOfAnotherRepository is the same for
// a paneless request whose Active run record names o/b.
func TestBabysitControlEnrollment_PanelessRecordOfAnotherRepository(t *testing.T) {
	h := newCtlHarness(t)
	run := armCoreRun
	run.key.Repo = "o/b"
	var gone atomic.Bool
	h.d.babysitLaunchLookup = placeRun(t, h.records, &gone, run)
	checkout, sup := h.enrolledCheckout(t, run.container, "o/b")
	h.forbidden = append(h.forbidden, "o/a")
	req := ctlRequest{PR: "7", Repo: "o/b", LaunchID: run.launchID}

	h.requireEnrollmentRefusal(t, req, func() { enrollRepos(t, hostEnrollment{"o/a", checkout}) }, ReasonArmHostRepoNotFound, sup)
}
