package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// testBinaryPath is this test binary, captured before any test swaps os.Args[0]
// for a recording shim (installFakeCenciProcess): the capacity helper hook
// re-execs it.
var testBinaryPath = os.Args[0]

// TestMain installs a hermetic default for the container-session probe seam
// (#1218), the memory-headroom probe seam (#1290), the OOM counter probe seam
// and the OOM backoff load seam (#1291) before any test in this package runs.
// Without it, every RunOnce/RunReconcileOnce test (installFakeGHOnPath, the
// chain harness, ...) would run the real probes, which exec `docker`/`podman`
// found on the developer's PATH, and would read the developer's real
// reconcile.json -- ambient, machine-dependent dependencies
// (watch/docs/test-isolation.md). The container-session stub reports "no
// orphans, healthy probe"; the memory stub reports an empty map (every repo
// takes the permissive zero value: no reading, no skip); the OOM probe stub
// reads no counter (every recovery takes the ordinary path); the backoff stub
// reports no OOM retry times. The tests that exercise the real probes restore
// defaultContainerSessionProbe / defaultMemoryProbe themselves, over a PATH
// holding only fakes (useRealContainerSessionProbe in dispatch_run_test.go,
// useRealMemoryProbe in memprobe_test.go), oomprobe_test.go calls
// defaultOOMProbe directly over fakes, and the tests that exercise the wiring
// swap in their own stub (stubContainerSessionProbe, stubMemoryProbe,
// stubOOMProbe).
//
// The admission ledger (#1469), which also holds the daily quota (#2052), is
// isolated, so a test can never read or write the developer's real
// $XDG_STATE_HOME/cenci/capacity. The ledger seam points at a temp directory,
// removed after the run, the tmux inventory seam reports every socket as a
// complete, empty inventory (so an entry a previous test left behind is released
// by the next admission, like a worker that has exited), the limits seam reads
// the limits off the Config a test built when it has no file (a hand-built Config
// has no Path), and XDG_STATE_HOME points at a temp directory too, so the babysit
// code a chain test reaches (whose seams are unexported) writes there instead of
// into the developer's real $XDG_STATE_HOME/cenci/capacity. Tests that assert on
// the ledger use useLedger for a directory of their own.
//
// A re-exec child (capacityHelperEnv set) is the opposite: it is one of the
// processes of a cross-process test and must reach the ledger, the limits and the
// tmux inventory through the environment its parent set, exactly like a real
// process, so none of those seams is installed there.
//
// #1622: the pre-merge recheck of a babysit tick settles the check set over
// several `gh pr checks` reads a wait apart. The chain tests reach babysit.Run,
// and so does the helper child below, so the one-read, zero-wait override is
// installed first, before the helper branches, and a child that skips the
// restore exits anyway.
//
// #2122: before anything else, the helper branches included, the binary drops
// the caller's Core terminal and session variables, pins HC_SOCKET to a missing
// socket and makes the launch seam fail, so a test that forgets stubRunFn
// launches nothing. It also pins CENCI_SOCKET_DIR to the hermetic state directory
// (not in the helper processes, the chain reconcile helper included, which take
// their parent's), so no pass reads a running daemon's snapshot.
func TestMain(m *testing.M) {
	for _, name := range clearedCoreEnv {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintf(os.Stderr, "clearing %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	if err := os.Setenv("HC_SOCKET", missingCoreSocket); err != nil {
		fmt.Fprintf(os.Stderr, "setting HC_SOCKET: %v\n", err)
		os.Exit(1)
	}
	runFn = func(run.Opts, run.Controller) error { return errRunNotStubbed }
	// #2140: the Core launch seam fails the same way; coretarget_test.go installs
	// the real launcher over its own fakes.
	coreRunFn = func(run.Opts, run.Controller) (run.RemoteResult, error) {
		return run.RemoteResult{}, errRunNotStubbed
	}

	restoreCheckSettle := babysit.SetCheckSettleForTest(1, 0)
	containerSessionProbeFn = func() (int, error) { return 0, nil }
	memoryProbeFn = func([]RepoConfig, io.Writer) map[string]RepoMemory { return map[string]RepoMemory{} }
	oomProbeFn = func([]Ticket, []RepoConfig, io.Writer) oomProbeResult { return oomProbeResult{} }
	oomBackoffLoadFn = func() (map[string]time.Time, error) { return nil, nil }
	// #1783: the pre-launch re-read (prelaunch.go) shells out to `gh` and reads the
	// repo's `.plans` unless stubbed. The default is a pass-through: the live issue
	// is the collected one (its labels and assignees, state OPEN) and the live plan
	// fingerprint is the one the decision carries, so no existing test is held by
	// it. The tests that exercise the re-read swap in their own stub
	// (stubPrelaunchIssue, stubPrelaunchPlan) or call readLiveIssue over a fake `gh`
	// (prelaunch_test.go). Installed before the helper branch below, so the
	// cross-process helpers inherit them.
	prelaunchIssueFn = func(t Ticket) (liveIssue, error) {
		return liveIssue{Labels: t.Labels, Assignees: t.Assignees, State: issueStateOpen}, nil
	}
	prelaunchPlanFn = func(string) planFingerprintReader {
		return func(p Plan) (string, error) { return p.Sha256, nil }
	}
	// #1784: the call-count seam is a no-op, so no pass counts anything unless a test
	// installs a recorder (installPassCounter), and newPassObsFn builds the real
	// pass-scoped store; a test that needs the unshared baseline returns nil.
	countPassCallFn = func(passCall, string) {}
	newPassObsFn = newPassObs
	// #1710: the absence classification and the default-server hint exec the
	// real tmux (and read the real TMUX_TMPDIR) unless stubbed. An error answer
	// means "could not classify": the note and the hint are left off and the
	// verdict is unchanged, so every existing session test stays hermetic.
	sessionPresenceFn = func(string, string) (tmux.SessionPresence, error) {
		return 0, errors.New("session presence is not probed in tests")
	}
	defaultTmuxSocketFn = func() (string, error) {
		return "", errors.New("the default tmux socket is not resolved in tests")
	}

	// A `cenci run <workflow> ...` the babysit helper's launch self-execs (os.Args[0]
	// is this binary) is a fake `cenci run`. `go test` itself never has "run" as its
	// first argument, so the argv alone cannot be mistaken for a test run.
	if len(os.Args) > 1 && os.Args[1] == "run" && os.Getenv(capacityRunLogEnv) != "" {
		os.Exit(fakeCenciRun(os.Args[1:]))
	}
	if mode := os.Getenv(capacityHelperEnv); mode != "" {
		// Not inherited by what the helper starts: the fake `gh` shim re-execs this
		// binary too, and must run its own test entry point, not the helper.
		if err := os.Unsetenv(capacityHelperEnv); err != nil {
			fmt.Fprintf(os.Stderr, "clearing %s: %v\n", capacityHelperEnv, err)
			os.Exit(1)
		}
		os.Exit(runCapacityHelper(mode))
	}

	stateDir, err := os.MkdirTemp("", "cenci-state-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating the hermetic state directory: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_STATE_HOME", stateDir); err != nil {
		fmt.Fprintf(os.Stderr, "setting XDG_STATE_HOME: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv(chainReconcileConfigEnv) == "" {
		if err := os.Setenv("CENCI_SOCKET_DIR", stateDir); err != nil {
			fmt.Fprintf(os.Stderr, "setting CENCI_SOCKET_DIR: %v\n", err)
			os.Exit(1)
		}
	}
	capacityLedgerFn = func() capacityLedger {
		return capacity.NewLedger(filepath.Join(stateDir, "ledger"), capacity.Options{})
	}
	capacityInventoryFn = func(string) (tmux.CleanupInventory, error) { return tmux.CleanupInventory{}, tmux.ErrNoServer }
	capacityLimitsFn = limitsOfConfig
	// #2053: no test reaches a real run store, Herdr Core or daemon through the
	// Core release and close seams; core_capacity_test.go installs its own.
	coreRunsFn = func() coreRuns { return unreadCoreRuns{} }
	coreStoreFn = func() run.RunStore { return refinerun.New(filepath.Join(stateDir, "refine-runs"), refinerun.Options{}) }
	coreSnapshotFn = func() (*watch.StateSnapshot, error) { return nil, errCoreNotRead }
	coreInventoryFn = func([]capacity.Entry) (capacity.SocketInventory, error) {
		return capacity.SocketInventory{}, errCoreNotRead
	}
	defaultFleetConfigPathFn = func() string { return filepath.Join(stateDir, "no-config.json") }
	// #1630: the dry-run launch preview runs the real run.Run, over a run config
	// that does not exist, so no dispatch test reads the developer's own run
	// config. The #1630 preview tests exercise the real engine through it.
	previewFn = func(o run.Opts, c run.Controller) error {
		o.ConfigPath = filepath.Join(stateDir, "no-run-config.json")
		return run.Run(o, c)
	}

	code := m.Run()
	restoreCheckSettle()
	_ = os.RemoveAll(stateDir)
	os.Exit(code)
}

// -- isolation from the caller's Core and clients (#2122) ----------------------

// clearedCoreEnv are the variables TestMain unsets so no test reaches the
// caller's own Herdr terminal or session.
var clearedCoreEnv = []string{"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SESSION", "CENCI_HERDR_TERMINAL", "CENCI_HERDR_SCOPE"}

// missingCoreSocket is where TestMain pins HC_SOCKET. It is pinned, not cleared:
// with it and HC_SESSION unset, herdr.Endpoint falls back to the real `default`
// session.
const missingCoreSocket = "/nonexistent/cenci-dispatch-tests/core.sock"

var errRunNotStubbed = errors.New("dispatch tests launch nothing by default: install a launch stub with stubRunFn")

const coreEnvChildEnv = "CENCI_TEST_CORE_ENV_CHILD"

// The test binary re-execs itself with every Core variable set, and the child
// checks what its own TestMain left of them.
func TestMain_IsolatesTheCallersHerdrCore(t *testing.T) {
	if os.Getenv(coreEnvChildEnv) != "" {
		endpoint := herdr.Endpoint()
		if !filepath.IsAbs(endpoint) {
			t.Errorf("Core endpoint = %q, want an absolute path", endpoint)
		}
		if _, err := os.Lstat(endpoint); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Core endpoint %q exists or cannot be checked (%v), want a missing path", endpoint, err)
		}
		if dir := os.Getenv("CENCI_SOCKET_DIR"); dir == "" || dir == "ambient" {
			t.Errorf("CENCI_SOCKET_DIR = %q, want the test binary's own directory", dir)
		}
		for _, name := range clearedCoreEnv {
			if v, set := os.LookupEnv(name); set {
				t.Errorf("%s = %q, want it unset", name, v)
			}
		}
		return
	}
	live := filepath.Join(t.TempDir(), "core.sock")
	if err := os.WriteFile(live, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(testBinaryPath, "-test.run=^TestMain_IsolatesTheCallersHerdrCore$", "-test.v")
	cmd.Env = append(os.Environ(), coreEnvChildEnv+"=1", "HC_SOCKET="+live, "CENCI_SOCKET_DIR=ambient")
	for _, name := range clearedCoreEnv {
		cmd.Env = append(cmd.Env, name+"=ambient")
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestMain_IsolatesTheCallersHerdrCore") {
		t.Errorf("child = %v, want its checks to run and pass:\n%s", err, out)
	}
}

func TestMain_ALaunchWithoutAStubFailsAndCreatesNoWindow(t *testing.T) {
	useLedger(t)
	cfg := testConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "work"}}
	ctrl := &sessionProbeController{t: t, live: map[string]bool{"work": true}}

	_, err := applyDispatch(cfg, dispatchableDeps(time.Now()), ctrl, &fakeMutator{}, false, io.Discard)

	if err == nil || !strings.Contains(err.Error(), "stubRunFn") {
		t.Errorf("applyDispatch error = %v, want one naming the missing stub (stubRunFn)", err)
	}
	if len(ctrl.windowSockets) != 0 {
		t.Errorf("windows created on %q, want none", ctrl.windowSockets)
	}
}

// launcherTools are the programs a real launch could start or reach.
var launcherTools = []string{"tmux", "herdr-core", "docker", "podman", "claude", "codex", "cenci"}

// emptyPATH replaces PATH with an empty directory, for a test that runs the real
// launcher outside a dry run.
func emptyPATH(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	requireNoLauncherTool(t)
}

// requireNoLauncherTool fails the test when PATH still resolves a launcher tool.
func requireNoLauncherTool(t *testing.T) {
	t.Helper()
	for _, name := range launcherTools {
		if p, err := exec.LookPath(name); err == nil {
			t.Fatalf("%s resolves to %s; the test could start it", name, p)
		}
	}
}

var errCoreNotRead = errors.New("the run store and Herdr Core are not read in tests")

// unreadCoreRuns is the default run store: it proves nothing and stops nothing.
type unreadCoreRuns struct{}

func (unreadCoreRuns) Inspect(context.Context, string) (refinerun.Entry, error) {
	return refinerun.Entry{}, errCoreNotRead
}

func (unreadCoreRuns) StopIdle(context.Context, string) (refinerun.StopResult, error) {
	return refinerun.StopResult{}, errCoreNotRead
}

// limitsOfConfig is the test default for the limits seam: the file at cfg.Path
// when the Config came from LoadConfig, else the limits the test put in the Config
// itself, so Decide's pre-filter and Admit see one set of numbers.
func limitsOfConfig(cfg Config) (capacity.Limits, error) {
	if cfg.Path != "" {
		return capacity.LoadLimits(cfg.Path)
	}
	limits := capacity.Limits{Machine: cfg.ConcurrencyCap, RepairReserve: cfg.RepairReserve, Repos: map[string]int{}}
	for _, rc := range cfg.Repos {
		if rc.ConcurrencyCap != nil {
			limits.Repos[strings.ToLower(rc.Repo)] = *rc.ConcurrencyCap
		}
	}
	return limits, nil
}

// -- the cross-process helper hook ---------------------------------------------

// The helper hook turns this test binary into one process of a cross-process
// capacity test. A parent starts it through capacityHelperCmd with
// CENCI_CAPACITY_HELPER set, and the child runs one pass and exits:
//
//   - `dispatch` runs one real RunOnce pass over the config at
//     CENCI_CAPACITY_CONFIG, with a fake `gh` (the parent's PATH shim and world),
//     the daemon snapshot at CENCI_SOCKET_DIR, and a spawn stub that asks the
//     controller for the window: every window appends `launch <ticket>` to
//     CENCI_CAPACITY_LAUNCH_LOG. The decision lines go to stdout, one per ticket,
//     so a refused pass shows `skip: concurrency cap reached` there. Exit 0, or 1
//     with the reason on stderr. CENCI_CAPACITY_HOLD makes it block for the parent
//     to kill it, after creating CENCI_CAPACITY_READY: `before-window` before it
//     asks for the window, `in-window` inside that call once the line is written.
//
//   - `reconcile` runs reconcileCapacity once against the real environment.
//
//   - `babysit` runs babysit.Run(Once) for PR CENCI_CAPACITY_PR (default 103) with
//     state in CENCI_CAPACITY_STATE_DIR, from the git checkout CENCI_CAPACITY_CHDIR,
//     against the parent's fakes (chain gh, fake tmux, the daemon snapshot).
//     babysit self-execs os.Args[0] as `cenci run <workflow> ...`, which is this
//     binary again with a `run` argv: with CENCI_CAPACITY_RUN_LOG set, that
//     grandchild is a fake `cenci run`, which appends its argv to that file and
//     exits CENCI_CAPACITY_RUN_EXIT (default 0; 3 is "window spawned, setup
//     failed").
//
//   - `wait` records a babysit-style wait (a ci-repair of PR CENCI_CAPACITY_PR on
//     repo CENCI_CAPACITY_REPO, 1h poll interval) on the ledger at capacity.Dir(),
//     creates the file CENCI_CAPACITY_READY and then blocks until it is killed. The
//     parent SIGKILLs it, so the wait is left behind by a dead owner.
//
// A helper clears CENCI_CAPACITY_HELPER from its own environment, so the processes
// it starts (the fake `gh` shim re-execs this binary as its own test entry point)
// are not helpers themselves.
//
// Both read the ledger at capacity.Dir() (XDG_STATE_HOME) and the limits at the
// config the pass itself resolves, so two helpers contend on one real ledger.
// CENCI_CAPACITY_BARRIER, when set, is a file the child waits for (up to 30s)
// before it starts its pass, so a parent can release two children together.
const (
	capacityHelperEnv     = "CENCI_CAPACITY_HELPER"
	capacityConfigEnv     = "CENCI_CAPACITY_CONFIG"
	capacityLaunchLogEnv  = "CENCI_CAPACITY_LAUNCH_LOG"
	capacityRunLogEnv     = "CENCI_CAPACITY_RUN_LOG"
	capacityRunExitEnv    = "CENCI_CAPACITY_RUN_EXIT"
	capacityPREnv         = "CENCI_CAPACITY_PR"
	capacityStateDirEnv   = "CENCI_CAPACITY_STATE_DIR"
	capacityChdirEnv      = "CENCI_CAPACITY_CHDIR"
	capacityBarrierEnv    = "CENCI_CAPACITY_BARRIER"
	capacitySessionEnv    = "CENCI_CAPACITY_SESSION"
	capacityRepoEnv       = "CENCI_CAPACITY_REPO"
	capacityReadyEnv      = "CENCI_CAPACITY_READY"
	capacityHoldEnv       = "CENCI_CAPACITY_HOLD"
	holdBeforeWindow      = "before-window"
	holdInWindow          = "in-window"
	capacityBarrierBudget = 30 * time.Second
	// capacityWaitInterval is the poll interval the `wait` helper records: far
	// longer than any test, so only the owner check can drop its wait early.
	capacityWaitInterval = time.Hour
)

// capacityHelperCmd returns the command that re-execs this test binary as a helper
// of the given mode, with env appended to the current environment.
func capacityHelperCmd(mode string, env ...string) *exec.Cmd {
	cmd := exec.Command(testBinaryPath)
	cmd.Env = append(append(os.Environ(), capacityHelperEnv+"="+mode), env...)
	return cmd
}

func runCapacityHelper(mode string) int {
	switch mode {
	case "dispatch":
		return dispatchHelper()
	case "babysit":
		return babysitHelper()
	case "wait":
		return waitHelper()
	case "reconcile":
		reconcileCapacity(os.Stdout)
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown %s mode %q\n", capacityHelperEnv, mode)
	return 2
}

func waitForBarrier() {
	path := os.Getenv(capacityBarrierEnv)
	if path == "" {
		return
	}
	deadline := time.Now().Add(capacityBarrierBudget)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintln(f, line)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

func dispatchHelper() int {
	cfg, err := LoadConfig(os.Getenv(capacityConfigEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	runFn = func(o run.Opts, c run.Controller) error {
		if os.Getenv(capacityHoldEnv) == holdBeforeWindow {
			return blockUntilKilled()
		}
		return openWindow(o, c)
	}
	waitForBarrier()
	ctrl := loggingController{logPath: os.Getenv(capacityLaunchLogEnv)}
	if _, err := RunOnce(cfg, ctrl, &GHMutator{}, false, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// loggingController is the dispatch helper's tmux: a window it creates is one
// `launch <ticket>` line.
type loggingController struct {
	fakeController
	logPath string
}

func (c loggingController) NewWindow(_, _, name, _ string) error {
	if err := appendLine(c.logPath, "launch "+strings.TrimSuffix(name, "-implement")); err != nil {
		return err
	}
	if os.Getenv(capacityHoldEnv) == holdInWindow {
		return blockUntilKilled()
	}
	return nil
}

// blockUntilKilled tells the parent the helper is at its hold point and blocks.
// The parent SIGKILLs it, so it returns only when the signal file fails.
func blockUntilKilled() error {
	if err := os.WriteFile(os.Getenv(capacityReadyEnv), nil, 0o600); err != nil {
		return err
	}
	time.Sleep(capacityWaitInterval)
	return errors.New("the parent never killed the held helper")
}

func babysitHelper() int {
	if dir := os.Getenv(capacityChdirEnv); dir != "" {
		if err := os.Chdir(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	pr := os.Getenv(capacityPREnv)
	if pr == "" {
		pr = "103"
	}
	session := os.Getenv(capacitySessionEnv)
	if session == "" {
		session = chainFakeTmuxSession
	}
	waitForBarrier()
	err := babysit.Run(babysit.Options{PR: pr, Agent: "claude", StateDir: os.Getenv(capacityStateDirEnv), Once: true, Session: session})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// waitHelper records one wait on the shared ledger, signals that it is on disk and
// blocks until the parent kills it.
func waitHelper() int {
	pr, err := strconv.Atoi(os.Getenv(capacityPREnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", capacityPREnv, err)
		return 1
	}
	ledger := capacity.NewLedger(capacity.Dir(), capacity.Options{})
	err = ledger.Wait(capacity.WaitRequest{
		Kind: capacity.KindCIRepair, Repo: os.Getenv(capacityRepoEnv), Ticket: pr,
		Reason: capacity.ReasonMachineCap, Interval: capacityWaitInterval,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(os.Stderr, blockUntilKilled())
	return 1
}

// fakeCenciRun is the `cenci run <workflow> ...` the babysit helper's launch
// self-execs: it records its argv and exits with the status the parent chose.
func fakeCenciRun(args []string) int {
	if path := os.Getenv(capacityRunLogEnv); path != "" {
		if err := appendLine(path, strings.Join(args, " ")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	code := 0
	if v := os.Getenv(capacityRunExitEnv); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &code); err != nil {
			return 1
		}
	}
	return code
}
