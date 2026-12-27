package babysit

// #1391: host-only `cenci babysit reset <pr>`. These tests run a real Reset
// against a temp state directory. Gh and git go through the package's stubbed
// execGh and command seams, the detached supervisor start is captured through
// startSupervisor, and the P7/P15/P16 liveness checks use real child processes
// so the real defaultProcessOwned and SIGTERM paths are exercised
// (watch/docs/test-strategy.md). The test process's own PID is never recorded
// in a state file (watch/docs/test-isolation.md).

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

type resetEnv struct {
	dir, path, lock string
	started         [][]string
	onStart         func()
	startErr        error
	// hasSession answers the tmux session probes a reset makes (#1711); the
	// default answers live for every session, so a reset of a state with a
	// recorded target never reaches the real tmux. probes records each one as
	// "<socket>|<session>".
	hasSession func(socket, session string) (bool, error)
	probes     []string
}

// newResetEnv isolates a host-side Reset: the sandbox and supervisor env vars
// are cleared, gh answers the repo lookup and the arm-time pr view,
// startSupervisor records the child argv instead of spawning anything, and
// tmuxHasSession answers through e.hasSession (live by default).
func newResetEnv(t *testing.T) *resetEnv {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	e := &resetEnv{dir: t.TempDir()}
	e.path = statePath(e.dir, "o/r", "42")
	e.lock = e.path + ".lock"
	e.hasSession = func(string, string) (bool, error) { return true, nil }

	originalGh, originalCommand := execGh, command
	originalTmux, originalStart := currentTmuxSession, startSupervisor
	originalHas := tmuxHasSession
	originalWait, originalPoll := resetExitWait, resetPollInterval
	tmuxHasSession = func(socket, session string) (bool, error) {
		e.probes = append(e.probes, socket+"|"+session)
		return e.hasSession(socket, session)
	}
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return openPR(), "", nil
		}
		return "", "", fmt.Errorf("unexpected gh call: %v", args)
	}
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	currentTmuxSession = func() (string, error) { return "ambient-session", nil }
	startSupervisor = func(cmd *exec.Cmd) error {
		e.started = append(e.started, cmd.Args)
		if e.onStart != nil {
			e.onStart()
		}
		return e.startErr
	}
	resetPollInterval = 10 * time.Millisecond
	t.Cleanup(func() {
		execGh, command = originalGh, originalCommand
		currentTmuxSession, startSupervisor = originalTmux, originalStart
		tmuxHasSession = originalHas
		resetExitWait, resetPollInterval = originalWait, originalPoll
	})
	return e
}

// requireNoStart fails the test when Reset armed a supervisor.
func (e *resetEnv) requireNoStart(t *testing.T) {
	t.Helper()
	if len(e.started) != 0 {
		t.Errorf("supervisor starts = %d, want 0", len(e.started))
	}
}

// pausedState is a supervisor paused at both retry caps, with feedback
// bookkeeping a reset must keep.
func pausedState() State {
	return State{
		SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "codex",
		IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA: "sha-x", LastRepairedSHA: "sha-x", FixAttempts: fixCap, RepairPending: true,
		ConflictFixAttempts: fixCap, ConflictNotifiedSHA: "sha-c", ConflictRepairSHA: "sha-r",
		LastCommentAt: "2026-10-01T10:00:00Z",
		AddressedKeys: []string{"comment:1"}, PendingKeys: []string{"comment:2"}, LaunchedKeys: []string{"comment:2"},
		Status: "needs-input", LaunchSession: "work", LaunchDir: "/repo/work",
	}
}

// mustReadState reads the state strictly and pins its identity. load swallows a
// read or decode error into a zero State, which would let a zeros-only budget
// check pass on a missing or corrupt file; a non-empty PR and Repo rules that out.
func mustReadState(t *testing.T, path string) State {
	t.Helper()
	s, err := readStateStrict(path)
	if err != nil {
		t.Fatalf("read state %s: %v", path, err)
	}
	if s.PR == "" || s.Repo == "" {
		t.Fatalf("state %s has no identity (pr %q, repo %q), want a real saved state", path, s.PR, s.Repo)
	}
	return s
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeLock(t *testing.T, path string, pid int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%d\n", pid)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fixtureProc is a real child process in its own process group, reaped by a
// goroutine and killed at test cleanup.
type fixtureProc struct {
	pid  int
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *fixtureProc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func spawnFixture(t *testing.T, cmd *exec.Cmd) *fixtureProc {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &fixtureProc{pid: cmd.Process.Pid, cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
		}
	})
	return p
}

// startOwnedFixture starts a process whose cmdline carries "babysit" and the PR
// "42" as consecutive tokens, so the real defaultProcessOwned accepts it. With ignoreTerm it
// ignores SIGTERM, and the helper waits until the trap is installed so a
// signal can never beat it.
func startOwnedFixture(t *testing.T, ignoreTerm bool) *fixtureProc {
	t.Helper()
	script := `: > "$2"; sleep 30; :`
	if ignoreTerm {
		script = `trap "" TERM; ` + script
	}
	return startScriptFixture(t, script)
}

// startScriptFixture runs script under sh with the same owned cmdline, and
// returns once the script has created its ready file "$2".
func startScriptFixture(t *testing.T, script string) *fixtureProc {
	t.Helper()
	return startScriptFixtureFor(t, "42", script)
}

// startScriptFixtureFor is startScriptFixture with the cmdline naming pr.
func startScriptFixtureFor(t *testing.T, pr, script string) *fixtureProc {
	t.Helper()
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	p := spawnFixture(t, exec.Command("sh", "-c", script, "babysit", pr, ready))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// startUnrelatedFixture starts a process the ownership check must reject.
func startUnrelatedFixture(t *testing.T) *fixtureProc {
	t.Helper()
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	return spawnFixture(t, exec.Command("sleep", "30"))
}

// requireStillRunning fails when p exits shortly after the code under test
// ran: a signalled `sleep` dies within milliseconds, so a plain immediate
// check could race the signal.
func requireStillRunning(t *testing.T, p *fixtureProc) {
	t.Helper()
	select {
	case <-p.done:
		t.Errorf("process %d exited: it was signalled", p.pid)
	case <-time.After(200 * time.Millisecond):
	}
}

// deadPID returns the pid of a real child that was started, killed and reaped
// (#1490). It deliberately does not use spawnFixture: that helper's cleanup
// kills the process group at test end, which could hit a recycled group once
// the pid is gone. It skips unless a signal-0 probe proves the pid is gone, so
// a recycled pid can never turn into a test that signals a stranger.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill fixture child: %v", err)
	}
	_ = cmd.Wait()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Skipf("pid %d is not provably gone after the reap (probe err = %v)", pid, err)
	}
	return pid
}

// captureStderr mirrors captureStdout for os.Stderr. A goroutine drains the
// pipe, so a long multi-tick Run (wake_test.go) can never block on a full pipe.
func captureStderr(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	return func() string {
		os.Stderr = orig
		_ = w.Close()
		out := <-done
		_ = r.Close()
		return out
	}
}

// goneNote is the host-only stderr line printed when a dead recorded pid is
// cleared (#1490).
func goneNote(pid int) string {
	return fmt.Sprintf("cenci babysit: recorded supervisor pid %d for PR #42 is no longer running; cleared its stale state", pid)
}

// refusalText is the live-but-not-ours refusal, pinned byte for byte by
// TestStop_HostOutputAndErrorsUnchanged (#1390 P34).
func refusalText(pid int) string {
	return fmt.Sprintf("refusing to signal pid %d: it is not the recorded cenci babysit process", pid)
}

// resetRefusalText is the same refusal from reset and resolve for PR 42 in o/r.
func resetRefusalText(pid int) string {
	return refusalText(pid) + "; end it if it is the supervisor for PR #42 in o/r, otherwise wait for it to exit, then run this command again"
}

// stopText is a refusal for PR 42 with the next step only stop adds (#2023).
func stopText(base string) string {
	if strings.HasPrefix(base, "refusing to signal") {
		return base + "; end it if it is the supervisor for PR #42 in o/r, otherwise wait for it to exit, then run `cenci babysit stop 42` again"
	}
	return base + "; end any `cenci babysit 42` process for o/r still running, remove the PR's .lock file from the babysit state directory if one remains, then run `cenci babysit stop 42` again"
}

func TestReset_PausedSupervisorZeroesBudgetKeepsFeedbackAndReArms(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	out := done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	wantArgv := []string{os.Args[0], "babysit", "42", "--agent", "codex", "--interval", "5m0s", "--state-dir", e.dir, "--backend", "tmux", "--session", "work", "--dir", "/repo/work"}
	if !reflect.DeepEqual(e.started[0], wantArgv) {
		t.Errorf("supervisor argv = %q, want %q", e.started[0], wantArgv)
	}
	if !strings.Contains(out, "Reset the retry budget for PR #42.") {
		t.Errorf("stdout = %q, want the reset line", out)
	}

	s := mustReadState(t, e.path)
	if s.FixAttempts != 0 || s.ConflictFixAttempts != 0 || s.RepairPending || s.LastRepairedSHA != "" || s.ConflictNotifiedSHA != "" || s.PID != 0 {
		t.Errorf("budget not zeroed: ciFixAttempts=%d conflictFixAttempts=%d ciRepairPending=%v lastRepairedCiHeadSha=%q conflictNotifiedHeadSha=%q pid=%d",
			s.FixAttempts, s.ConflictFixAttempts, s.RepairPending, s.LastRepairedSHA, s.ConflictNotifiedSHA, s.PID)
	}
	if !reflect.DeepEqual(s.AddressedKeys, []string{"comment:1"}) || !reflect.DeepEqual(s.PendingKeys, []string{"comment:2"}) || !reflect.DeepEqual(s.LaunchedKeys, []string{"comment:2"}) || s.LastCommentAt != "2026-10-01T10:00:00Z" {
		t.Errorf("feedback bookkeeping changed: addressed=%v pending=%v launched=%v lastCommentTimestamp=%q", s.AddressedKeys, s.PendingKeys, s.LaunchedKeys, s.LastCommentAt)
	}
	if s.ConflictRepairSHA != "sha-r" {
		t.Errorf("conflictRepairHeadSha = %q, want it kept as sha-r", s.ConflictRepairSHA)
	}
}

// #1431: the re-armed supervisor gets the recorded launch socket on its argv,
// beside --session, and the saved state keeps it; a state recorded before the
// socket existed re-arms with today's argv (asserted by the tests above).
func TestReset_ReArmsWithTheRecordedLaunchSocket(t *testing.T) {
	e := newResetEnv(t)
	paused := pausedState()
	paused.LaunchSocket = "/s/a"
	writeStateFile(t, e.path, paused)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	argv := e.started[0]
	assertFlagValue(t, argv, "--session", "work")
	assertFlagValue(t, argv, "--tmux-socket", "/s/a")
	assertFlagValue(t, argv, "--dir", "/repo/work")
	if s := mustReadState(t, e.path); s.LaunchSocket != "/s/a" {
		t.Errorf("saved launchSocket = %q, want /s/a kept", s.LaunchSocket)
	}
}

func TestReset_LiveOwnedSupervisorIsTerminatedLockRemovedThenReArmed(t *testing.T) {
	e := newResetEnv(t)
	p := startOwnedFixture(t, false)
	s := pausedState()
	s.PID = p.pid
	s.Status = "running"
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, p.pid)

	var stillOwned, lockGone bool
	var atStart State
	e.onStart = func() {
		stillOwned = processOwned(p.pid, "42")
		_, statErr := os.Stat(e.lock)
		lockGone = os.IsNotExist(statErr)
		atStart = mustReadState(t, e.path)
	}

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	if stillOwned {
		t.Error("the old supervisor was still running when the new one started")
	}
	if !lockGone {
		t.Error("the old supervisor's lock still existed when the new one started")
	}
	if atStart.FixAttempts != 0 || atStart.ConflictFixAttempts != 0 || atStart.PID != 0 {
		t.Errorf("state at re-arm = %+v, want the budget zeroed and pid 0", atStart)
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the old supervisor never exited")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("old supervisor exit = %v, want it ended by SIGTERM", p.cmd.ProcessState)
	}
}

// Q6: the state is re-read strictly after the supervisor has exited and the
// lock is gone. The fixture supervisor, on SIGTERM, overwrites the state file
// with a save that moved the feedback bookkeeping (as a real supervisor's tick
// could while dying) and only then exits. Zeroing the pre-signal read would
// roll that save back; the budget fields still come out zeroed.
func TestReset_SaveMadeWhileSupervisorDiesSurvivesTheReset(t *testing.T) {
	e := newResetEnv(t)
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}

	staged := filepath.Join(t.TempDir(), "dying-save.json")
	ready := filepath.Join(t.TempDir(), "ready")
	script := `trap 'cp "$3" "$4"; exit 0' TERM; : > "$2"; sleep 30 & wait`
	p := spawnFixture(t, exec.Command("sh", "-c", script, "babysit", "42", ready, staged, e.path))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}

	before := pausedState()
	before.PID = p.pid
	before.Status = "running"
	writeStateFile(t, e.path, before)
	writeLock(t, e.lock, p.pid)

	dying := before
	dying.LastCommentAt = "2026-10-02T09:30:00Z"
	dying.AddressedKeys = []string{"comment:1", "comment:3"}
	writeStateFile(t, staged, dying)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	s := mustReadState(t, e.path)
	if s.LastCommentAt != "2026-10-02T09:30:00Z" || !reflect.DeepEqual(s.AddressedKeys, []string{"comment:1", "comment:3"}) {
		t.Errorf("the save made while the supervisor was dying was overwritten: lastCommentTimestamp=%q addressed=%v", s.LastCommentAt, s.AddressedKeys)
	}
	if s.FixAttempts != 0 || s.ConflictFixAttempts != 0 || s.RepairPending || s.LastRepairedSHA != "" || s.ConflictNotifiedSHA != "" || s.PID != 0 {
		t.Errorf("budget not zeroed: %+v", s)
	}
}

// Q7: the budget is saved before the re-arm, so a re-arm that fails leaves the
// zeroed budget on disk and Reset names the failure and the manual re-arm.
func TestReset_ReArmFailureReportsBudgetResetButNotReArmed(t *testing.T) {
	e := newResetEnv(t)
	e.startErr = errors.New("spawn failed")
	writeStateFile(t, e.path, pausedState())

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()

	const want = "budget reset for PR #42 but not re-armed: start supervisor: spawn failed; re-arm with cenci babysit 42 --agent codex"
	if err == nil || err.Error() != want {
		t.Fatalf("Reset err = %v, want exactly %q", err, want)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want the one failed attempt", len(e.started))
	}
	s := mustReadState(t, e.path)
	if s.FixAttempts != 0 || s.ConflictFixAttempts != 0 || s.RepairPending || s.LastRepairedSHA != "" || s.ConflictNotifiedSHA != "" || s.PID != 0 {
		t.Errorf("budget not left zeroed after the failed re-arm: %+v", s)
	}
}

// #1739 P7: the re-arm goes through the supervision record: a confirmed arm
// prints the reset lines and the watched line, and the record is confirmed.
func TestReset_ReArmGoesThroughTheSupervisionRecord(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	out := done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	for _, want := range []string{"Reset the retry budget for PR #42.", "Babysitting PR #42 in the background"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout = %q, want it to contain %q", out, want)
		}
	}
	rec, exists, rerr := openSupervision(e.dir).read("o/r", "42")
	if rerr != nil || !exists || rec.State != supConfirmed || rec.Generation != 1 {
		t.Errorf("record = %+v (exists %v, err %v), want confirmed generation 1", rec, exists, rerr)
	}
}

// #1739 P7: a re-arm the child has not confirmed is reported as not re-armed,
// with the outcome text, instead of being assumed.
func TestReset_ReArmThatIsNotConfirmedIsReportedNotAssumed(t *testing.T) {
	e := newResetEnv(t)
	original := awaitConfirmation
	awaitConfirmation = func(*supervisionStore, string, string, int64, *exec.Cmd) waitResult { return waitTimeout }
	t.Cleanup(func() { awaitConfirmation = original })
	writeStateFile(t, e.path, pausedState())

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	out := done()

	if err == nil || !strings.Contains(err.Error(), "budget reset for PR #42 but not re-armed: arm status unknown") || !strings.Contains(err.Error(), "cenci babysit status 42") {
		t.Fatalf("Reset err = %v, want the not-re-armed error carrying the pending outcome", err)
	}
	if strings.Contains(out, "Babysitting PR") {
		t.Errorf("stdout = %q reports the PR as watched", out)
	}
	if rec, _, _ := openSupervision(e.dir).read("o/r", "42"); rec.State != supPending {
		t.Errorf("record state = %q, want pending", rec.State)
	}
}

// A save that fails after the supervisor was quiesced says it was stopped and not
// re-armed, and how to re-arm; the cause stays matchable. The temp file's path is a
// directory, which fails the write whatever the uid.
func TestReset_FailedSaveAfterTheSupervisorWasStoppedSaysSoAndKeepsTheCause(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())
	if err := os.Mkdir(e.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}

	err := Reset("42", e.dir, nil)

	if err == nil {
		t.Fatal("Reset: err = nil, want the failed save reported")
	}
	for _, want := range []string{"stopped", "retry budget was not reset", "nothing was re-armed", "cenci babysit 42 --agent codex"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Reset err = %q, want it to contain %q", err, want)
		}
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Errorf("Reset err = %v, want the underlying *os.PathError kept for errors.As", err)
	}
	e.requireNoStart(t)
}

func TestReset_MissingStateRefusesAndStartsNothing(t *testing.T) {
	e := newResetEnv(t)

	err := Reset("42", e.dir, nil)

	if err == nil || err.Error() != "no supervisor found for PR #42" {
		t.Fatalf("Reset err = %v, want exactly %q", err, "no supervisor found for PR #42")
	}
	if !errors.Is(err, ErrNoSupervisor) {
		t.Errorf("Reset err = %v, want errors.Is ErrNoSupervisor", err)
	}
	e.requireNoStart(t)
	if _, statErr := os.Stat(e.path); !os.IsNotExist(statErr) {
		t.Errorf("a state file was created (stat err = %v)", statErr)
	}
}

func TestReset_UnreadableStateReturnsStrictReadErrorAndWritesNothing(t *testing.T) {
	t.Run("decode error", func(t *testing.T) {
		e := newResetEnv(t)
		const garbage = "{not json"
		if err := os.WriteFile(e.path, []byte(garbage), 0o600); err != nil {
			t.Fatal(err)
		}

		err := Reset("42", e.dir, nil)

		if err == nil || !strings.Contains(err.Error(), "decode babysit state") {
			t.Fatalf("Reset err = %v, want the strict decode error", err)
		}
		if got := string(readFileBytes(t, e.path)); got != garbage {
			t.Errorf("state file = %q, want it unchanged", got)
		}
		e.requireNoStart(t)
	})

	t.Run("read error", func(t *testing.T) {
		e := newResetEnv(t)
		if err := os.Mkdir(e.path, 0o700); err != nil {
			t.Fatal(err)
		}

		err := Reset("42", e.dir, nil)

		if err == nil || !strings.Contains(err.Error(), "read babysit state") {
			t.Fatalf("Reset err = %v, want the strict read error", err)
		}
		if info, statErr := os.Stat(e.path); statErr != nil || !info.IsDir() {
			t.Errorf("state path was replaced (stat err = %v)", statErr)
		}
		e.requireNoStart(t)
	})
}

func TestReset_UnownedPIDRefusesWithStateAndLockUnchanged(t *testing.T) {
	e := newResetEnv(t)
	p := startUnrelatedFixture(t)
	s := pausedState()
	s.PID = p.pid
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, p.pid)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	err := Reset("42", e.dir, nil)

	want := resetRefusalText(p.pid)
	if err == nil || err.Error() != want {
		t.Fatalf("Reset err = %v, want exactly %q", err, want)
	}
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("Reset err = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	requireStillRunning(t, p)
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed")
	}
	e.requireNoStart(t)
}

// #2061: without procfs a live pid is not enough for reset or resolve to
// signal it; its command line must name this PR's supervisor.
func TestResetAndResolve_AStatePIDWithoutProcfsThatIsNotTheSupervisorIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		newEnv func(t *testing.T) *resetEnv
		state  func(pid int) State
		run    func(dir string) error
	}{
		{
			"reset", newResetEnv,
			func(pid int) State { s := pausedState(); s.PID = pid; return s },
			func(dir string) error { return Reset("42", dir, nil) },
		},
		{
			"resolve", newResolveEnv,
			resolveState,
			func(dir string) error { return Resolve("42", "discussion:11", dir, nil) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.newEnv(t)
			p := startUnrelatedFixture(t)
			writeStateFile(t, e.path, tc.state(p.pid))
			writeLock(t, e.lock, p.pid)
			stubNoProcfsOwnership(t)
			stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

			done := captureStdout(t)
			err := tc.run(e.dir)
			_ = done()

			if want := resetRefusalText(p.pid); err == nil || err.Error() != want {
				t.Errorf("err = %v, want exactly %q", err, want)
			}
			if !errors.Is(err, ErrSupervisorUnverified) {
				t.Errorf("err = %v, want errors.Is ErrSupervisorUnverified", err)
			}
			requireStillRunning(t, p)
			if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
				t.Error("state file or lock changed")
			}
			e.requireNoStart(t)
		})
	}
}

func TestReset_AConfirmedStatePIDWithoutProcfsIsEndedAndReArmedOnce(t *testing.T) {
	e := newResetEnv(t)
	p := startOwnedFixture(t, false)
	s := pausedState()
	s.PID = p.pid
	s.Status = "running"
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, p.pid)
	stubNoProcfsOwnership(t)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	requireExited(t, p)
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
}

func TestReset_SupervisorThatIgnoresTermTimesOutWithNothingChanged(t *testing.T) {
	e := newResetEnv(t)
	resetExitWait = 300 * time.Millisecond
	p := startOwnedFixture(t, true)
	s := pausedState()
	s.PID = p.pid
	s.Status = "running"
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, p.pid)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	err := Reset("42", e.dir, nil)

	if err == nil || !strings.Contains(err.Error(), "supervisor for PR #42 did not exit") {
		t.Fatalf("Reset err = %v, want the did-not-exit timeout", err)
	}
	if !p.alive() {
		t.Error("the TERM-ignoring supervisor should still be running")
	}
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed after the timeout")
	}
	e.requireNoStart(t)
}

func TestReset_LockWithoutPIDRefusesAndChangesNothing(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())
	writeLock(t, e.lock, 99999)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	err := Reset("42", e.dir, nil)

	if err == nil || !strings.Contains(err.Error(), "supervisor already running for PR #42") {
		t.Fatalf("Reset err = %v, want the already-running refusal", err)
	}
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed")
	}
	e.requireNoStart(t)
}

// -- #2070: the recorded start, the second check and the lock text -------------

// seedPID records p as the supervisor in s, the state file and the lock; a non-empty
// start is recorded beside the pid.
func (e *resetEnv) seedPID(t *testing.T, s State, p *fixtureProc, start string) {
	t.Helper()
	writeStateWithStart(t, e.path, s, start)
	writeLock(t, e.lock, p.pid)
}

// requireUnverified pins a refused reset or resolve of p: the class, the exact text, the
// process left running, the state and lock bytes unchanged and nothing started.
func (e *resetEnv) requireUnverified(t *testing.T, err error, p *fixtureProc, stateBefore, lockBefore []byte) {
	t.Helper()
	if want := resetRefusalText(p.pid); err == nil || err.Error() != want {
		t.Errorf("err = %v, want exactly %q", err, want)
	}
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("err = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	requireStillRunning(t, p)
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed")
	}
	e.requireNoStart(t)
}

// runningPaused is pausedState as a live supervisor's state records it.
func runningPaused(pid int) State {
	s := pausedState()
	s.PID, s.Status = pid, "running"
	return s
}

func TestReset_AStatePIDIsSignalledOnlyWhenItsRecordedStartMatches(t *testing.T) {
	t.Run("a matching start is terminated", func(t *testing.T) {
		e := newResetEnv(t)
		p := startOwnedFixture(t, false)
		e.seedPID(t, runningPaused(p.pid), p, procOf(p.pid).Start)

		done := captureStdout(t)
		err := Reset("42", e.dir, nil)
		_ = done()

		if err != nil {
			t.Fatalf("Reset: %v", err)
		}
		requireExited(t, p)
		if len(e.started) != 1 {
			t.Errorf("supervisor starts = %d, want 1", len(e.started))
		}
	})

	t.Run("a differing start is refused", func(t *testing.T) {
		e := newResetEnv(t)
		p := startOwnedFixture(t, false)
		e.seedPID(t, runningPaused(p.pid), p, otherStart(p))
		stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

		done := captureStdout(t)
		err := Reset("42", e.dir, nil)
		_ = done()

		e.requireUnverified(t, err, p, stateBefore, lockBefore)
	})
}

// The reset's own write records neither pid nor start. The re-arm is refused before it
// writes anything (an unreadable record), so the file is the one the reset saved.
func TestReset_LeavesNoRecordedStartBehind(t *testing.T) {
	e := newResetEnv(t)
	writeStateWithStart(t, e.path, runningPaused(deadPID(t)), "123")
	writeUnreadableRecord(t, &armEnv{t: t, dir: e.dir})

	doneErr := captureStderr(t)
	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_, _ = done(), doneErr()

	if err == nil || !strings.Contains(err.Error(), "not re-armed") {
		t.Fatalf("Reset err = %v, want the re-arm refused", err)
	}
	requireNoRecordedPID(t, e.path)
}

// The pid is verified again just before the signal: a check that passes and then fails on
// a live process signals nothing.
func TestReset_ASecondCheckThatFailsOnALiveSupervisorSignalsNothing(t *testing.T) {
	e := newResetEnv(t)
	p := startOwnedFixture(t, false)
	e.seedPID(t, runningPaused(p.pid), p, procOf(p.pid).Start)
	checks := 0
	stubSupervisorCommandLine(t, func(int, string) bool {
		checks++
		return checks == 1
	})
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()

	e.requireUnverified(t, err, p, stateBefore, lockBefore)
	if checks != 2 {
		t.Errorf("command line checks = %d, want one before and one just before the signal", checks)
	}
}

func TestReset_AStatePIDConfirmedOnlyByLivenessIsRefused(t *testing.T) {
	e := newResetEnv(t)
	p := startUnrelatedFixture(t)
	writeStateFile(t, e.path, runningPaused(p.pid))
	writeLock(t, e.lock, p.pid)
	stubNoProcfsOwnership(t)
	stubProcfsAvailable(t, true)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()

	e.requireUnverified(t, err, p, stateBefore, lockBefore)
}

func TestReset_WithoutProcfsTheInstalledPSDecidesWhichStatePIDIsSignalled(t *testing.T) {
	t.Run("a supervisor is terminated", func(t *testing.T) {
		e := newResetEnv(t)
		p := startOwnedFixture(t, false)
		useRealPS(t)
		e.seedPID(t, runningPaused(p.pid), p, procOf(p.pid).Start)

		done := captureStdout(t)
		err := Reset("42", e.dir, nil)
		_ = done()

		if err != nil {
			t.Fatalf("Reset: %v", err)
		}
		requireExited(t, p)
		if len(e.started) != 1 {
			t.Errorf("supervisor starts = %d, want 1", len(e.started))
		}
	})

	t.Run("an unrelated process is refused", func(t *testing.T) {
		e := newResetEnv(t)
		p := startUnrelatedFixture(t)
		useRealPS(t)
		e.seedPID(t, runningPaused(p.pid), p, procOf(p.pid).Start)
		stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

		done := captureStdout(t)
		err := Reset("42", e.dir, nil)
		_ = done()

		e.requireUnverified(t, err, p, stateBefore, lockBefore)
	})
}

// With no state pid a lock still refuses, and the refusal says who holds it or why that
// cannot be said.
func TestReset_WithNoStatePIDTheLockRefusalSaysWhy(t *testing.T) {
	for _, tc := range []struct{ name, contents, want string }{
		{"an empty lock", "", "the lock file is empty"},
		{"a lock of white space", " \n\t\n", "the lock file is empty"},
		{"an unparseable lock", "garbage\n", "garbage"},
		{"a lock naming a pid", "99999\n", "99999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			writeStateFile(t, e.path, pausedState())
			if err := os.WriteFile(e.lock, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			stateBefore := readFileBytes(t, e.path)

			err := Reset("42", e.dir, nil)

			if want := "supervisor already running for PR #42 (" + tc.want + ")"; err == nil || err.Error() != want {
				t.Fatalf("Reset err = %v, want exactly %q", err, want)
			}
			if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || string(readFileBytes(t, e.lock)) != tc.contents {
				t.Error("state file or lock changed")
			}
			e.requireNoStart(t)
		})
	}

	t.Run("an unreadable lock keeps the read error", func(t *testing.T) {
		e := newResetEnv(t)
		writeStateFile(t, e.path, pausedState())
		// A directory fails the read whatever the uid.
		if err := os.Mkdir(e.lock, 0o700); err != nil {
			t.Fatal(err)
		}
		_, readErr := os.ReadFile(e.lock)
		stateBefore := readFileBytes(t, e.path)

		err := Reset("42", e.dir, nil)

		want := fmt.Sprintf("supervisor already running for PR #42 (the lock file could not be read: %v)", readErr)
		if err == nil || err.Error() != want {
			t.Fatalf("Reset err = %v, want exactly %q", err, want)
		}
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("Reset err = %v, want errors.Is the OS error", err)
		}
		if !bytes.Equal(readFileBytes(t, e.path), stateBefore) {
			t.Error("state file changed")
		}
		e.requireNoStart(t)
	})
}

func TestReset_WithNoStatePIDAndNoLockReArms(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())
	requireMissing(t, e.lock, "lock file")

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()

	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
}

func TestReset_ZeroIntervalReArmsWithFifteenMinuteDefault(t *testing.T) {
	e := newResetEnv(t)
	s := pausedState()
	s.IntervalSeconds = 0
	writeStateFile(t, e.path, s)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	argv := e.started[0]
	idx := -1
	for i, a := range argv {
		if a == "--interval" {
			idx = i
		}
	}
	if idx < 0 || idx+1 >= len(argv) || argv[idx+1] != "15m0s" {
		t.Errorf("argv = %q, want --interval 15m0s", argv)
	}
}

func TestReset_AgentRefusalPrecedesAnyWriteOrSignal(t *testing.T) {
	e := newResetEnv(t)
	p := startOwnedFixture(t, false)
	s := pausedState()
	s.PID = p.pid
	s.Status = "running"
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, p.pid)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	const reason = "agent codex may not be re-armed here"
	var asked string
	err := Reset("42", e.dir, func(agent string) string {
		asked = agent
		return reason
	})

	if !errors.Is(err, ErrAgentRefused) || err.Error() != reason {
		t.Fatalf("Reset err = %v, want ErrAgentRefused carrying %q", err, reason)
	}
	if asked != "codex" {
		t.Errorf("refusal consulted for agent %q, want the recorded agent codex", asked)
	}
	if !p.alive() {
		t.Error("the live supervisor was signalled before the refusal")
	}
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed")
	}
	e.requireNoStart(t)
}

// The re-arm goes through Run's arming branch, which is skipped when
// CENCI_BABYSIT_SUPERVISOR is set; Reset must fail closed instead of zeroing
// a budget it cannot re-arm.
func TestReset_InsideSupervisorEnvRefuses(t *testing.T) {
	e := newResetEnv(t)
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")
	p := startOwnedFixture(t, false)
	s := pausedState()
	s.PID = p.pid
	s.Status = "running"
	writeStateFile(t, e.path, s)
	stateBefore := readFileBytes(t, e.path)

	err := Reset("42", e.dir, nil)

	if err == nil {
		t.Fatal("Reset err = nil, want a refusal inside the supervisor")
	}
	if !p.alive() {
		t.Error("the live supervisor was signalled")
	}
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) {
		t.Error("state file changed")
	}
	e.requireNoStart(t)
}

func tickScriptFor(pr string, checks string) []string {
	return []string{pr, checks, `[]`, `[]`}
}

// P22, #1457: a legacy state (lastRepairedCiHeadSha equal to the still-failing
// head, written before the ciRepairTracked marker existed) keeps the same-head
// hold and reports the recovery instruction, so tick stays quiet until the
// reset clears it. The control tick on the pre-reset state proves the cleared
// field is what changes the outcome; the budget is below the cap so the control
// cannot pass through the cap branch instead.
func TestReset_ThenTickDispatchesCIRepairAtUnchangedFailingHead(t *testing.T) {
	e := newResetEnv(t)
	paused := pausedState()
	paused.ConflictFixAttempts, paused.ConflictNotifiedSHA, paused.ConflictRepairSHA = 0, "", ""
	paused.FixAttempts = 1
	writeStateFile(t, e.path, paused)
	failing := `[{"bucket":"fail","name":"test","state":"FAILURE"}]`

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	var controlCalls [][]string
	withCommands(t, tickScriptFor(cleanOpenPR("sha-x"), failing), &controlCalls)
	control := paused
	if _, _, err := tick(&control); err != nil {
		t.Fatalf("control tick: %v", err)
	}
	if n := countWorkflowLaunches(controlCalls, "ci-repair"); n != 0 {
		t.Fatalf("control: ci-repair launches before the reset = %d, want 0 (the head was already repaired)", n)
	}
	if n := countWorkflowLaunches(controlCalls, "babysit-attention"); n != 0 || control.FixAttempts != 1 {
		t.Fatalf("control: attention launches=%d FixAttempts=%d, want 0/1", n, control.FixAttempts)
	}
	if !strings.Contains(control.AutomergeDetail, "cenci babysit reset 42") || !strings.Contains(control.AutomergeDetail, "work") {
		t.Errorf("control: AutomergeDetail = %q, want the legacy recovery instruction naming the session and the reset", control.AutomergeDetail)
	}

	var calls [][]string
	withCommands(t, tickScriptFor(cleanOpenPR("sha-x"), failing), &calls)
	s := mustReadState(t, e.path)
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick after reset: %v", err)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 {
		t.Fatalf("ci-repair launches after the reset = %d, want 1: %#v", n, calls)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 0 {
		t.Errorf("babysit-attention launches = %d, want 0", n)
	}
	if s.FixAttempts != 1 || s.LastRepairedSHA != "sha-x" || !s.CIRepairTracked {
		t.Errorf("after the dispatch FixAttempts=%d LastRepairedSHA=%q ciRepairTracked=%v, want 1, sha-x and true", s.FixAttempts, s.LastRepairedSHA, s.CIRepairTracked)
	}
}

// P23: a merge-cap pause (cap reached, attention already raised for the head)
// on a still-conflicting PR launches merge-repair on the next tick once the
// reset has cleared the counter and the notified head.
func TestReset_ThenTickLaunchesMergeRepairForStillConflictingPR(t *testing.T) {
	e := newResetEnv(t)
	paused := pausedState()
	paused.FixAttempts, paused.RepairPending, paused.LastRepairedSHA = 0, false, ""
	paused.LastHeadSHA = "def"
	paused.ConflictRepairSHA, paused.ConflictNotifiedSHA = "def", "def"
	writeStateFile(t, e.path, paused)
	passing := `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	var controlCalls [][]string
	withCommands(t, tickScriptFor(conflictingOpenPR("def"), passing), &controlCalls)
	control := paused
	if _, _, err := tick(&control); err != nil {
		t.Fatalf("control tick: %v", err)
	}
	if n := countWorkflowLaunches(controlCalls, "merge-repair"); n != 0 {
		t.Fatalf("control: merge-repair launches before the reset = %d, want 0 (cap reached)", n)
	}

	var calls [][]string
	withCommands(t, tickScriptFor(conflictingOpenPR("def"), passing), &calls)
	s := mustReadState(t, e.path)
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick after reset: %v", err)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 1 {
		t.Fatalf("merge-repair launches after the reset = %d, want 1: %#v", n, calls)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 0 {
		t.Errorf("babysit-attention launches = %d, want 0", n)
	}
	if s.ConflictFixAttempts != 1 {
		t.Errorf("ConflictFixAttempts = %d, want 1 after the dispatch", s.ConflictFixAttempts)
	}
}

// P32: the budget reset is host-only, so neither the event-socket protocol nor
// the daemon may carry a reset kind or handler. The scan finds the stop kind
// first, so a wrong path or an emptied file set cannot pass vacuously.
func TestBudgetReset_HasNoEventSocketKindOrDaemonHandler(t *testing.T) {
	var all strings.Builder
	for _, pattern := range []string{"../ipc/*.go", "../daemon/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("glob %s: %v (%d files)", pattern, err, len(files))
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			all.Write(b)
		}
	}
	text := strings.ToLower(all.String())
	if !strings.Contains(text, "babysitstop") {
		t.Fatal("scan control: the forwarded stop kind was not found, so the scan reads the wrong files")
	}
	for _, needle := range []string{"babysit-reset", "babysitreset", "babysit_reset"} {
		if strings.Contains(text, needle) {
			t.Errorf("ipc or daemon sources contain %q; the budget reset must stay host-only", needle)
		}
	}
}

// ciPausedLiveState is a CI-paused supervisor whose process is alive: it keeps
// its pid while paused (#1456), so reset and stop reach it through the
// verified-pid path.
func ciPausedLiveState(pid int) State {
	s := pausedState()
	s.PID = pid
	s.CIRepairPaused, s.CICapNotified, s.CIRepairTracked = true, true, true
	return s
}

// #1456 AC 8: a reset of a CI-paused state with a live verified supervisor
// stops that process and clears the five budget fields plus both cap markers;
// #1457 adds the ci-repair tracking marker as the eighth.
func TestReset_CIPausedLiveSupervisorClearsAllEightFields(t *testing.T) {
	e := newResetEnv(t)
	p := startOwnedFixture(t, false)
	writeStateFile(t, e.path, ciPausedLiveState(p.pid))
	writeLock(t, e.lock, p.pid)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the paused supervisor never exited")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("paused supervisor exit = %v, want it ended by SIGTERM", p.cmd.ProcessState)
	}
	requireEightFieldsCleared(t, mustReadState(t, e.path))
	raw := string(readFileBytes(t, e.path))
	if strings.Contains(raw, "ciRepairTracked") {
		t.Errorf("state file %s still carries ciRepairTracked after the reset", raw)
	}
}

// #1475: a reset also clears the branch-update record, so an exhausted or
// unsupported hold is re-armed; feedback bookkeeping is kept.
func TestReset_ClearsTheBranchUpdateRecordAndKeepsTheFeedback(t *testing.T) {
	for _, outcome := range []string{"exhausted", "unsupported"} {
		t.Run(outcome, func(t *testing.T) {
			e := newResetEnv(t)
			s := pausedState()
			s.BranchUpdate = &branchUpdate{HeadSHA: "head-1", BaseSHA: "base-1", Outcome: "failed", FailedAttempts: 3, Reason: "boom", Notified: true}
			if outcome == "unsupported" {
				s.BranchUpdate = &branchUpdate{HeadSHA: "head-1", BaseSHA: "base-1", Outcome: "unsupported", Reason: "merge queue", Notified: true}
			}
			writeStateFile(t, e.path, s)

			done := captureStdout(t)
			err := Reset("42", e.dir, nil)
			_ = done()
			if err != nil {
				t.Fatalf("Reset: %v", err)
			}

			got := mustReadState(t, e.path)
			if got.BranchUpdate != nil {
				t.Errorf("branchUpdate after reset = %+v, want it cleared", got.BranchUpdate)
			}
			if raw := string(readFileBytes(t, e.path)); strings.Contains(raw, "branchUpdate") {
				t.Errorf("state file still carries branchUpdate after the reset: %s", raw)
			}
			if !reflect.DeepEqual(got.PendingKeys, []string{"comment:2"}) || got.ConflictRepairSHA != "sha-r" {
				t.Errorf("reset changed what it must keep: pending=%v conflictRepairSha=%q", got.PendingKeys, got.ConflictRepairSHA)
			}
			if len(e.started) != 1 {
				t.Errorf("supervisor starts = %d, want 1", len(e.started))
			}
		})
	}
}

// #1456 AC 8: stop against the live PID of a CI-paused supervisor signals that
// process and removes the state.
func TestStop_CIPausedLiveSupervisorIsSignalledAndStateRemoved(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	p := startOwnedFixture(t, false)
	writeStateFile(t, path, ciPausedLiveState(p.pid))

	done := captureStdout(t)
	err := Stop("42", dir)
	out := done()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if out != "Stopped babysitting PR #42.\n" {
		t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42.\n")
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the paused supervisor never exited")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("paused supervisor exit = %v, want it ended by SIGTERM", p.cmd.ProcessState)
	}
	requireStoppedState(t, path)
}

// requireStoppedState pins what `stop` leaves behind (#1472): a state with status
// stopped, no pid and no retry budget, rather than a removed file.
func requireStoppedState(t *testing.T, path string) State {
	t.Helper()
	got := mustReadState(t, path)
	if got.Status != "stopped" || got.PID != 0 || got.FixAttempts != 0 || got.CIRepairPaused || got.Agent != "" {
		t.Errorf("state after stop = status %q pid %d fixAttempts %d paused %v agent %q, want a stopped, budget-free state", got.Status, got.PID, got.FixAttempts, got.CIRepairPaused, got.Agent)
	}
	return got
}

// P35: a reset lifts the cap's counters, never the cap itself.
func TestFixCapStaysThree(t *testing.T) {
	if fixCap != 3 {
		t.Fatalf("fixCap = %d, want 3", fixCap)
	}
}

// -- #1490: a recorded supervisor pid that has died -------------------------

// requireEightFieldsCleared pins the reset's eight cleared fields and pid 0.
func requireEightFieldsCleared(t *testing.T, s State) {
	t.Helper()
	if s.FixAttempts != 0 || s.ConflictFixAttempts != 0 || s.RepairPending || s.LastRepairedSHA != "" || s.ConflictNotifiedSHA != "" || s.CIRepairPaused || s.CICapNotified || s.CIRepairTracked || s.PID != 0 {
		t.Errorf("reset fields not cleared: ciFixAttempts=%d conflictFixAttempts=%d ciRepairPending=%v lastRepairedCiHeadSha=%q conflictNotifiedHeadSha=%q ciRepairPaused=%v ciCapNotified=%v ciRepairTracked=%v pid=%d",
			s.FixAttempts, s.ConflictFixAttempts, s.RepairPending, s.LastRepairedSHA, s.ConflictNotifiedSHA, s.CIRepairPaused, s.CICapNotified, s.CIRepairTracked, s.PID)
	}
}

func requireMissing(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s still exists (stat err = %v)", what, err)
	}
}

// AC1: a CI-paused supervisor that died (a reboot) leaves its state and lock.
// Reset treats the proven-gone pid as already stopped, clears the lock before
// the re-arm starts, zeroes all eight fields and re-arms exactly once.
func TestReset_DeadPIDClearsStaleLockZeroesBudgetAndReArms(t *testing.T) {
	e := newResetEnv(t)
	dead := deadPID(t)
	s := ciPausedLiveState(dead)
	s.FixAttempts = 3
	writeStateFile(t, e.path, s)
	writeLock(t, e.lock, dead)

	var lockGone bool
	var atStart State
	e.onStart = func() {
		_, statErr := os.Stat(e.lock)
		lockGone = os.IsNotExist(statErr)
		atStart = mustReadState(t, e.path)
	}

	doneErr := captureStderr(t)
	doneOut := captureStdout(t)
	err := Reset("42", e.dir, nil)
	out, errOut := doneOut(), doneErr()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	wantArgv := []string{os.Args[0], "babysit", "42", "--agent", "codex", "--interval", "5m0s", "--state-dir", e.dir, "--backend", "tmux", "--session", "work", "--dir", "/repo/work"}
	if !reflect.DeepEqual(e.started[0], wantArgv) {
		t.Errorf("supervisor argv = %q, want %q", e.started[0], wantArgv)
	}
	if !lockGone {
		t.Error("the dead supervisor's lock still existed when the new one started")
	}
	requireEightFieldsCleared(t, atStart)
	requireEightFieldsCleared(t, mustReadState(t, e.path))
	if !strings.Contains(out, "Reset the retry budget for PR #42.") {
		t.Errorf("stdout = %q, want the reset line", out)
	}
	if !strings.Contains(errOut, goneNote(dead)) {
		t.Errorf("stderr = %q, want it to contain %q", errOut, goneNote(dead))
	}
}

// AC2: stop on a state that records a dead pid removes the state and the stale
// lock and reports the usual stdout line; the gone note goes to stderr only.
func TestStop_DeadPIDRemovesStateAndLock(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	lock := path + ".lock"
	dead := deadPID(t)
	writeStateFile(t, path, ciPausedLiveState(dead))
	writeLock(t, lock, dead)

	doneErr := captureStderr(t)
	doneOut := captureStdout(t)
	err := Stop("42", dir)
	out, errOut := doneOut(), doneErr()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if out != "Stopped babysitting PR #42.\n" {
		t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42.\n")
	}
	requireStoppedState(t, path)
	requireMissing(t, lock, "lock file")
	if !strings.Contains(errOut, goneNote(dead)) {
		t.Errorf("stderr = %q, want it to contain %q", errOut, goneNote(dead))
	}
}

// "Sends no signal": a dead pid cannot observably receive one, so the gone
// branch is proven over a live unrelated process with the seam stubbed to
// gone. The process must survive, and Go's pidfd-backed Signal on a dead pid
// returns ErrProcessDone, so a nil return alone would prove nothing.
func TestReset_GonePIDIsNeverSignalled(t *testing.T) {
	e := newResetEnv(t)
	p := startUnrelatedFixture(t)
	stubProcessGone(t, true)
	writeStateFile(t, e.path, ciPausedLiveState(p.pid))

	doneErr := captureStderr(t)
	doneOut := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_, errOut := doneOut(), doneErr()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	requireStillRunning(t, p)
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
	if !strings.Contains(errOut, goneNote(p.pid)) {
		t.Errorf("stderr = %q, want the gone note, which proves the gone branch ran", errOut)
	}
}

func TestStop_GonePIDIsNeverSignalled(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	p := startUnrelatedFixture(t)
	stubProcessGone(t, true)
	writeStateFile(t, path, ciPausedLiveState(p.pid))

	doneErr := captureStderr(t)
	doneOut := captureStdout(t)
	err := Stop("42", dir)
	out, errOut := doneOut(), doneErr()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}

	requireStillRunning(t, p)
	if out != "Stopped babysitting PR #42.\n" {
		t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42.\n")
	}
	requireStoppedState(t, path)
	if !strings.Contains(errOut, goneNote(p.pid)) {
		t.Errorf("stderr = %q, want the gone note, which proves the gone branch ran", errOut)
	}
}

// AC4: a recorded pid that is a live process not owned by this PR keeps the
// exact refusal text and class, and nothing on disk changes. The Reset twin is
// TestReset_UnownedPIDRefusesWithStateAndLockUnchanged.
func TestStop_LiveUnrelatedPIDRefusesWithStateAndLockUnchanged(t *testing.T) {
	dir, path := hostStopFixture(t, "o/r", "42")
	lock := path + ".lock"
	p := startUnrelatedFixture(t)
	writeStateFile(t, path, ciPausedLiveState(p.pid))
	writeLock(t, lock, p.pid)
	stateBefore, lockBefore := readFileBytes(t, path), readFileBytes(t, lock)

	doneOut := captureStdout(t)
	err := Stop("42", dir)
	out := doneOut()

	if want := stopText(refusalText(p.pid)); err == nil || err.Error() != want {
		t.Fatalf("Stop err = %v, want exactly %q", err, want)
	}
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("Stop err = %v, want errors.Is ErrSupervisorUnverified", err)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing on a refused stop", out)
	}
	requireStillRunning(t, p)
	if !bytes.Equal(readFileBytes(t, path), stateBefore) || !bytes.Equal(readFileBytes(t, lock), lockBefore) {
		t.Error("state file or lock changed")
	}
}

// The seam's probe matrix. Only a proven ESRCH is gone; every other result,
// including a pid the caller may not signal, is not gone (default-deny,
// watch/docs/error-handling.md).
func TestDefaultProcessGone(t *testing.T) {
	dead := deadPID(t)
	live := spawnFixture(t, exec.Command("sleep", "30"))
	if os.Geteuid() == 0 {
		t.Log("running as root: kill(1, 0) succeeds, so the EPERM result is not exercised for pid 1")
	}
	for _, tc := range []struct {
		name string
		pid  int
		want bool
	}{
		{"a reaped child (ESRCH) is gone", dead, true},
		{"a live child is not gone", live.pid, false},
		{"pid 1 (EPERM unprivileged, alive as root) is not gone", 1, false},
		{"pid 0 is not gone", 0, false},
		{"pid -1 is not gone", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultProcessGone(tc.pid); got != tc.want {
				t.Errorf("defaultProcessGone(%d) = %v, want %v", tc.pid, got, tc.want)
			}
		})
	}
}

// goneHarness runs Reset or Stop against a state recording a dead pid, so the
// lock variants and edge cases below hold for both commands.
type goneHarness struct {
	command             string
	statePath, lockPath string
	run                 func() error
	starts              func() int
	stderr              string
}

// newGoneHarness writes s (with its pid set to a freshly dead one unless the
// caller already set one) and returns the harness plus the recorded pid.
func newGoneHarness(t *testing.T, command string, s State) (*goneHarness, int) {
	t.Helper()
	h := &goneHarness{command: command}
	if s.PID == 0 {
		s.PID = deadPID(t)
	}
	switch command {
	case "reset":
		e := newResetEnv(t)
		h.statePath, h.lockPath = e.path, e.lock
		h.starts = func() int { return len(e.started) }
		h.run = func() error { return Reset("42", e.dir, nil) }
	case "stop":
		dir, path := hostStopFixture(t, "o/r", "42")
		h.statePath, h.lockPath = path, path+".lock"
		h.starts = func() int { return 0 }
		h.run = func() error { return Stop("42", dir) }
	default:
		t.Fatalf("unknown command %q", command)
	}
	writeStateFile(t, h.statePath, s)
	inner := h.run
	h.run = func() error {
		doneErr := captureStderr(t)
		doneOut := captureStdout(t)
		err := inner()
		doneOut()
		h.stderr = doneErr()
		return err
	}
	return h, s.PID
}

// requireCleared asserts the command succeeded and cleared everything.
func (h *goneHarness) requireCleared(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", h.command, err)
	}
	requireMissing(t, h.lockPath, "lock file")
	switch h.command {
	case "reset":
		if h.starts() != 1 {
			t.Errorf("supervisor starts = %d, want 1", h.starts())
		}
		requireEightFieldsCleared(t, mustReadState(t, h.statePath))
	case "stop":
		requireStoppedState(t, h.statePath)
	}
}

// requireRefused asserts a refusal that left state and lock byte-identical and
// started nothing. stateBefore and lockBefore are the file contents captured
// before the command ran.
func (h *goneHarness) requireRefused(t *testing.T, err error, wantText string, stateBefore, lockBefore []byte) {
	t.Helper()
	if h.command == "stop" {
		wantText = stopText(wantText)
	}
	if err == nil || err.Error() != wantText {
		t.Fatalf("%s err = %v, want exactly %q", h.command, err, wantText)
	}
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Errorf("%s err = %v, want errors.Is ErrSupervisorUnverified", h.command, err)
	}
	if !bytes.Equal(readFileBytes(t, h.statePath), stateBefore) {
		t.Error("state file changed")
	}
	if !bytes.Equal(readFileBytes(t, h.lockPath), lockBefore) {
		t.Error("lock file changed")
	}
	if h.starts() != 0 {
		t.Errorf("supervisor starts = %d, want 0", h.starts())
	}
}

var goneCommands = []string{"reset", "stop"}

// Lock variants for a dead recorded pid. The lock is cleared unless it names a
// live supervisor for this PR or cannot be read as a pid: removing a live
// supervisor's lock would allow two supervisors, and an empty lock most likely
// means an arm is mid-flight (Run writes the pid right after its O_EXCL create).
func TestResetAndStop_DeadPIDLockVariants(t *testing.T) {
	for _, command := range goneCommands {
		t.Run(command+"/no lock", func(t *testing.T) {
			h, _ := newGoneHarness(t, command, ciPausedLiveState(0))
			h.requireCleared(t, h.run())
		})

		t.Run(command+"/lock naming a dead pid is stale and removed", func(t *testing.T) {
			h, _ := newGoneHarness(t, command, ciPausedLiveState(0))
			writeLock(t, h.lockPath, deadPID(t))
			h.requireCleared(t, h.run())
		})

		t.Run(command+"/lock naming a live unrelated process is stale and removed", func(t *testing.T) {
			h, _ := newGoneHarness(t, command, ciPausedLiveState(0))
			other := startUnrelatedFixture(t)
			writeLock(t, h.lockPath, other.pid)
			h.requireCleared(t, h.run())
			requireStillRunning(t, other)
		})

		t.Run(command+"/lock naming a live supervisor for this PR is refused", func(t *testing.T) {
			h, _ := newGoneHarness(t, command, ciPausedLiveState(0))
			owner := startOwnedFixture(t, false)
			writeLock(t, h.lockPath, owner.pid)
			stateBefore, lockBefore := readFileBytes(t, h.statePath), readFileBytes(t, h.lockPath)

			err := h.run()

			h.requireRefused(t, err, fmt.Sprintf("supervisor already running for PR #42 (%d)", owner.pid), stateBefore, lockBefore)
			requireStillRunning(t, owner)
		})

		for _, tc := range []struct{ name, contents, wantText string }{
			{"empty", "", "supervisor already running for PR #42 (the lock file is empty)"},
			{"unparseable", "garbage\n", "supervisor already running for PR #42 (garbage)"},
		} {
			t.Run(command+"/"+tc.name+" lock is refused", func(t *testing.T) {
				h, _ := newGoneHarness(t, command, ciPausedLiveState(0))
				if err := os.WriteFile(h.lockPath, []byte(tc.contents), 0o600); err != nil {
					t.Fatal(err)
				}
				stateBefore, lockBefore := readFileBytes(t, h.statePath), readFileBytes(t, h.lockPath)

				err := h.run()

				h.requireRefused(t, err, tc.wantText, stateBefore, lockBefore)
			})
		}
	}
}

// Edge cases on a dead recorded pid.
func TestResetAndStop_DeadPIDEdgeCases(t *testing.T) {
	for _, command := range goneCommands {
		t.Run(command+"/a running status takes the same gone path as needs-input", func(t *testing.T) {
			s := pausedState()
			s.Status = "running"
			h, dead := newGoneHarness(t, command, s)
			writeLock(t, h.lockPath, dead)

			h.requireCleared(t, h.run())

			if !strings.Contains(h.stderr, goneNote(dead)) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr, goneNote(dead))
			}
		})

		// Only a proven ESRCH is gone: when the probe is not conclusive (here
		// stubbed to "not gone", as EPERM would give) the unchanged refusal
		// applies, even though the pid is in fact dead.
		t.Run(command+"/a probe that does not prove the pid gone keeps the refusal", func(t *testing.T) {
			h, dead := newGoneHarness(t, command, ciPausedLiveState(0))
			writeLock(t, h.lockPath, dead)
			stubProcessGone(t, false)
			stateBefore, lockBefore := readFileBytes(t, h.statePath), readFileBytes(t, h.lockPath)

			err := h.run()

			want := refusalText(dead)
			if command != "stop" { // requireRefused adds stop's own next step
				want = resetRefusalText(dead)
			}
			h.requireRefused(t, err, want, stateBefore, lockBefore)
		})
	}
}

// The agent check runs before anything is removed or written, gone pid or not.
func TestReset_DeadPIDAgentRefusalPrecedesLockRemovalAndStateWrite(t *testing.T) {
	e := newResetEnv(t)
	dead := deadPID(t)
	writeStateFile(t, e.path, ciPausedLiveState(dead))
	writeLock(t, e.lock, dead)
	stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

	const reason = "agent codex may not be re-armed here"
	err := Reset("42", e.dir, func(string) string { return reason })

	if !errors.Is(err, ErrAgentRefused) || err.Error() != reason {
		t.Fatalf("Reset err = %v, want ErrAgentRefused carrying %q", err, reason)
	}
	if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
		t.Error("state file or lock changed")
	}
	e.requireNoStart(t)
}

// The host-only guards keep their existing messages and change nothing, even
// when the recorded pid is dead.
func TestReset_DeadPIDHostOnlyGuardsKeepTheirMessages(t *testing.T) {
	for _, tc := range []struct{ name, env, want string }{
		{
			"inside a sandbox", "CENCI_SANDBOX",
			"not reset: the babysit supervisor runs on the host and its retry budget can only be reset there; run `cenci babysit reset 42` from a host tmux pane",
		},
		{
			"inside a supervisor", "CENCI_BABYSIT_SUPERVISOR",
			"not reset: cannot re-arm from inside a babysit supervisor; run `cenci babysit reset` from a host tmux pane",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			t.Setenv(tc.env, "1")
			dead := deadPID(t)
			writeStateFile(t, e.path, ciPausedLiveState(dead))
			writeLock(t, e.lock, dead)
			stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

			err := Reset("42", e.dir, nil)

			if err == nil || err.Error() != tc.want {
				t.Fatalf("Reset err = %v, want exactly %q", err, tc.want)
			}
			if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
				t.Error("state file or lock changed")
			}
			e.requireNoStart(t)
		})
	}
}

// -- #1472: stop keeps the feedback bookkeeping; arm is strict ----------------

// feedbackRichState is a CI-paused supervisor whose feedback bookkeeping (every
// key list, the watermarks, the discussion fields) a stop must keep, and whose
// budgets, agent and CI verdict it must clear.
func feedbackRichState(pid int) State {
	s := ciPausedLiveState(pid)
	s.CIStatus, s.ClosingIssues, s.RepoRoot = ciStatusFailing, []int{9}, "/repo/root"
	s.PendingCommentAt, s.PendingHeadSHA = "2026-10-02T10:00:00Z", "sha-p"
	s.PendingKeys = []string{"comment:2", "discussion:11"}
	s.LaunchedKeys = []string{"comment:2", "discussion:11"}
	s.AddressedKeys = []string{"comment:1", "discussion:9"}
	s.DiscussionRevisions = map[string]string{"discussion:11": strings.Repeat("b", 64), "discussion:9": strings.Repeat("a", 64)}
	s.DiscussionReceipts = map[string]discussionReceipt{"discussion:9": {CommentID: 9, Revision: strings.Repeat("a", 64), Outcome: "addressed", ReceiptCommentID: 8, Source: receiptSourceReceipt}}
	s.ReviewLaunch = &reviewLaunchRecord{Nonce: testReviewNonce, LaunchedAt: testLaunchAt, Keys: []string{"comment:2", "discussion:11"}}
	s.ConsumedReviewNonces = map[string]int64{testWrongNonce: 8}
	// #870: the automerge grant pin is a security record, kept by stop.
	s.AutomergePin = grantPinOf("main", 9)
	return s
}

// Q&A 1 (P2): stop SIGTERMs the verified supervisor, waits for it to exit,
// removes the lock and rewrites the state keeping only the feedback bookkeeping,
// with status `stopped` and no pid.
func TestStopKeepsOnlyTheFeedbackBookkeepingAfterTheSupervisorExits(t *testing.T) {
	e := newResetEnv(t)
	owner := startOwnedFixture(t, false)
	writeStateFile(t, e.path, feedbackRichState(owner.pid))
	writeLock(t, e.lock, owner.pid)

	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	select {
	case <-owner.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor was not terminated")
	}
	requireMissing(t, e.lock, "supervisor lock")
	want := feedbackRichState(0)
	got := mustReadState(t, e.path)
	for name, pair := range map[string][2]any{
		"pending":   {got.PendingKeys, want.PendingKeys},
		"launched":  {got.LaunchedKeys, want.LaunchedKeys},
		"addressed": {got.AddressedKeys, want.AddressedKeys},
		"revisions": {got.DiscussionRevisions, want.DiscussionRevisions},
		"receipts":  {got.DiscussionReceipts, want.DiscussionReceipts},
		"launch":    {got.ReviewLaunch, want.ReviewLaunch},
		"consumed":  {got.ConsumedReviewNonces, want.ConsumedReviewNonces},
		"pendingAt": {got.PendingCommentAt, want.PendingCommentAt},
		"pendingHd": {got.PendingHeadSHA, want.PendingHeadSHA},
		"lastAt":    {got.LastCommentAt, want.LastCommentAt},
	} {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			t.Errorf("%s = %v, want %v kept across stop", name, pair[0], pair[1])
		}
	}
	if got.Status != "stopped" || got.PID != 0 || got.Repo != "o/r" || got.PR != "42" {
		t.Errorf("status/pid/repo/pr = %q/%d/%q/%q, want stopped/0/o/r/42", got.Status, got.PID, got.Repo, got.PR)
	}
	if got.Agent != "" || got.FixAttempts != 0 || got.ConflictFixAttempts != 0 || got.RepairPending || got.CIRepairPaused || got.CICapNotified ||
		got.CIStatus != "" || len(got.ClosingIssues) != 0 || got.LastRepairedSHA != "" || got.ConflictNotifiedSHA != "" {
		t.Errorf("agent, budgets, CI status and closing issues must be cleared by stop, got %+v", got)
	}
	// #870: stoppedState copies the pin, so a stop (which the sandbox can forward)
	// never gives the next arm a chance to pin a widened grant.
	requirePin(t, "stopped state", got.AutomergePin, "main", 9)
	if !got.AutomergePin.PinnedAt.Equal(want.AutomergePin.PinnedAt) {
		t.Errorf("stopped pinnedAt = %v, want %v", got.AutomergePin.PinnedAt, want.AutomergePin.PinnedAt)
	}
	if !bytes.Contains(readFileBytes(t, e.path), []byte(`"automergePin"`)) {
		t.Error("the stopped state file lacks automergePin")
	}
}

// P2: a re-arm over a stopped state adopts a fresh agent, keeps the pending keys
// and so keeps the review-stage hold, and never starts from empty PendingKeys.
func TestArmOverAStoppedStateAdoptsANewAgentAndKeepsTheFeedback(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, feedbackRichState(0))
	if err := StopRepo("o/r", "42", e.dir); err != nil {
		t.Fatalf("StopRepo: %v", err)
	}

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: e.dir, Interval: time.Minute, Session: "work", Dir: "/repo/root"}); err != nil {
		t.Fatalf("Run (re-arm): %v", err)
	}

	got := mustReadState(t, e.path)
	if got.Agent != "claude" || got.Status != "arming" || !reflect.DeepEqual(got.PendingKeys, []string{"comment:2", "discussion:11"}) {
		t.Errorf("agent/status/pending = %q/%q/%v, want claude/arming/the kept pending keys", got.Agent, got.Status, got.PendingKeys)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
	// #870: the re-arm read the PR (no closing issues, no base) and still did not
	// re-pin over the kept pin.
	requirePin(t, "re-armed state", got.AutomergePin, "main", 9)
}

// #870: `cenci babysit reset <pr>` re-arms through the arming branch of Run and
// leaves the automerge pin unchanged, even though the PR it re-reads reports no
// closing issues and no base ref: a reset zeroes the retry budget, it never
// clears a security record.
func TestReset_KeepsTheAutomergePin(t *testing.T) {
	e := newResetEnv(t)
	seeded := pausedState()
	seeded.AutomergePin = grantPinOf("main", 9, 12)
	writeStateFile(t, e.path, seeded)

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1 (the reset re-armed)", len(e.started))
	}
	s := mustReadState(t, e.path)
	requirePin(t, "after reset", s.AutomergePin, "main", 9, 12)
	if !s.AutomergePin.PinnedAt.Equal(seeded.AutomergePin.PinnedAt) {
		t.Errorf("pinnedAt = %v, want the seeded %v", s.AutomergePin.PinnedAt, seeded.AutomergePin.PinnedAt)
	}
	if s.FixAttempts != 0 {
		t.Errorf("ciFixAttempts = %d, want the budget reset to zero (the reset itself ran)", s.FixAttempts)
	}
	if !bytes.Contains(readFileBytes(t, e.path), []byte(`"automergePin"`)) {
		t.Error("the state file lacks automergePin after the reset")
	}
}

// P3 / AC: an unreadable or undecodable state at arm exits with the named reason
// and the path, never overwrites the file, never starts a supervisor and never
// starts from empty PendingKeys; the same holds in the supervisor child.
func TestArmRefusesAnUnreadableStateAndLeavesItByteIdentical(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		child   bool
	}{
		{"truncated JSON at arm", `{"schemaVersion":2,"pr":"42","repo":"o/r","pendingCommentKeys":["discussion:1"`, false},
		{"empty file at arm", "", false},
		{"truncated JSON in the supervisor child", `{"schemaVersion":2,"pr":"42","repo":"o/r","pendingCommentKeys":[`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			if tc.child {
				t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")
			}
			if err := os.WriteFile(e.path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}

			err := Run(Options{PR: "42", Agent: "claude", StateDir: e.dir, Interval: time.Minute, Once: tc.child, Session: "work", Dir: "/repo/root"})

			if err == nil || !strings.Contains(err.Error(), reasonStateUnreadable) || !strings.Contains(err.Error(), e.path) {
				t.Fatalf("Run err = %v, want %q naming %s", err, reasonStateUnreadable, e.path)
			}
			if !bytes.Equal(readFileBytes(t, e.path), []byte(tc.content)) {
				t.Error("the unreadable state file was overwritten")
			}
			e.requireNoStart(t)
			requireMissing(t, e.lock, "supervisor lock")
		})
	}
}

// AC: the host `status` of an unreadable state names the path and the cause and
// fails; the daemon-relayed class stays path-free; a stopped state reports
// `stopped`.
func TestStatusNamesTheUnreadablePathOnTheHostAndReportsStopped(t *testing.T) {
	t.Run("unreadable state", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := Status("42", dir)
		if err == nil || !strings.HasPrefix(err.Error(), reasonStateUnreadable+": "+path+": ") {
			t.Fatalf("Status err = %v, want %q followed by the path and the cause", err, reasonStateUnreadable+": "+path+": ")
		}
		if _, relayed := StatusRepo("o/r", "42", dir); strings.Contains(relayed.Error(), path) {
			t.Errorf("StatusRepo error %q names the state path", relayed)
		}
	})
	t.Run("stopped state", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "stopped"})
		done := captureStdout(t)
		err := Status("42", dir)
		out := done()
		if err != nil || !strings.Contains(out, `"status":"stopped"`) {
			t.Errorf("Status = %v, stdout %q, want a stopped report", err, out)
		}
	})
}

// -- #1711: reset takes or re-resolves a launch target ------------------------

// heldPausedState is a paused supervisor in the launch-target hold, recorded on
// work / /s/a.
func heldPausedState() State {
	s := pausedState()
	s.LaunchSocket = "/s/a"
	s.TargetGoneTicks = targetGoneCap
	s.HoldReason, s.HoldDetail = reasonLaunchTargetMissing, `session "work" on /s/a is gone`
	return s
}

// requireHoldCleared fails when the saved state still records any hold field,
// in the decoded state and in the file itself (a missed omitempty).
func requireHoldCleared(t *testing.T, e *resetEnv) {
	t.Helper()
	s := mustReadState(t, e.path)
	if s.TargetGoneTicks != 0 || s.HoldReason != "" || s.HoldDetail != "" {
		t.Errorf("hold fields after the reset: ticks=%d reason=%q detail=%q, want none", s.TargetGoneTicks, s.HoldReason, s.HoldDetail)
	}
	raw := string(readFileBytes(t, e.path))
	for _, key := range []string{"targetGoneTicks", "holdReason", "holdDetail"} {
		if strings.Contains(raw, key) {
			t.Errorf("state file still carries %s after the reset: %s", key, raw)
		}
	}
}

// P13: a target given through flags is taken as is, unprobed. Either flag may be
// given alone, and the other keeps its recorded value. The reset clears the hold
// and re-arms the supervisor on the target, whose source it prints.
func TestResetTo_FlagsTakeTheTargetUnprobedAndPrintItsSource(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		target                  ResetTarget
		wantSession, wantSocket string
		wantLine                string
	}{
		{"both flags", ResetTarget{Session: "new", TmuxSocket: "/s/n"}, "new", "/s/n", `launch target: session "new" on /s/n (from flags)`},
		{"session alone keeps the recorded socket", ResetTarget{Session: "new"}, "new", "/s/a", `launch target: session "new" on /s/a (from flags)`},
		{"socket alone keeps the recorded session", ResetTarget{TmuxSocket: "/s/n"}, "work", "/s/n", `launch target: session "work" on /s/n (from flags)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			e.hasSession = func(string, string) (bool, error) {
				t.Error("a target given through flags was probed")
				return false, nil
			}
			writeStateFile(t, e.path, heldPausedState())

			done := captureStdout(t)
			err := ResetTo("42", e.dir, tc.target, nil)
			out := done()

			if err != nil {
				t.Fatalf("ResetTo: %v", err)
			}
			if !strings.Contains(out, tc.wantLine) {
				t.Errorf("stdout = %q, want it to contain %q", out, tc.wantLine)
			}
			if len(e.started) != 1 {
				t.Fatalf("supervisor starts = %d, want 1", len(e.started))
			}
			assertFlagValue(t, e.started[0], "--session", tc.wantSession)
			assertFlagValue(t, e.started[0], "--tmux-socket", tc.wantSocket)
			s := mustReadState(t, e.path)
			if s.LaunchSession != tc.wantSession || s.LaunchSocket != tc.wantSocket {
				t.Errorf("saved target = %q on %q, want %q on %q", s.LaunchSession, s.LaunchSocket, tc.wantSession, tc.wantSocket)
			}
			requireHoldCleared(t, e)
			if len(e.probes) != 0 {
				t.Errorf("probes = %v, want none", e.probes)
			}
		})
	}
}

// P14: with no target flags a live recorded target is reused as is.
func TestResetTo_ReusesALiveRecordedTarget(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, heldPausedState())

	done := captureStdout(t)
	err := ResetTo("42", e.dir, ResetTarget{}, nil)
	out := done()

	if err != nil {
		t.Fatalf("ResetTo: %v", err)
	}
	if want := `launch target: session "work" on /s/a (recorded)`; !strings.Contains(out, want) {
		t.Errorf("stdout = %q, want it to contain %q", out, want)
	}
	if want := []string{"/s/a|work"}; !reflect.DeepEqual(e.probes, want) {
		t.Errorf("probes = %q, want %q", e.probes, want)
	}
	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	assertFlagValue(t, e.started[0], "--session", "work")
	assertFlagValue(t, e.started[0], "--tmux-socket", "/s/a")
	requireHoldCleared(t, e)
}

// P14: when the recorded target is gone and the enrolled configured-mode session
// is live on the dedicated socket, the enrolled session is taken.
func TestResetTo_TakesTheLiveEnrolledSessionWhenTheRecordedTargetIsGone(t *testing.T) {
	sock := trustedTmuxSocket(t)
	cenciSock := filepath.Join(filepath.Dir(sock), "cenci")
	withEnrollment(t, `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`)
	e := newResetEnv(t)
	e.hasSession = func(socket, session string) (bool, error) { return socket == cenciSock && session == "main", nil }
	writeStateFile(t, e.path, heldPausedState())

	done := captureStdout(t)
	err := ResetTo("42", e.dir, ResetTarget{}, nil)
	out := done()

	if err != nil {
		t.Fatalf("ResetTo: %v", err)
	}
	if want := `launch target: session "main" on ` + cenciSock + ` (from enrollment)`; !strings.Contains(out, want) {
		t.Errorf("stdout = %q, want it to contain %q", out, want)
	}
	if len(e.started) != 1 {
		t.Fatalf("supervisor starts = %d, want 1", len(e.started))
	}
	assertFlagValue(t, e.started[0], "--session", "main")
	assertFlagValue(t, e.started[0], "--tmux-socket", cenciSock)
	if s := mustReadState(t, e.path); s.LaunchSession != "main" || s.LaunchSocket != cenciSock {
		t.Errorf("saved target = %q on %q, want main on %q", s.LaunchSession, s.LaunchSocket, cenciSock)
	}
	requireHoldCleared(t, e)
}

// P14: a gone recorded target with no live enrolled session to take refuses
// before signalling or writing anything, and names both flags.
func TestResetTo_RefusesWithNothingSignalledOrWrittenWhenNoTargetIsLive(t *testing.T) {
	probeErr := errors.New("tmux timed out")
	none := func(string) func(string, string) (bool, error) {
		return func(string, string) (bool, error) { return false, nil }
	}
	// enrolledLive answers live for the enrolled session on the dedicated socket
	// only, so a reset that wrongly took it would not be refused.
	enrolledLive := func(cenciSock string) func(string, string) (bool, error) {
		return func(socket, session string) (bool, error) { return socket == cenciSock && session == "main", nil }
	}
	// The refusal sentences are user-visible and pinned whole: the recorded
	// target (heldPausedState) is named, never the enrolled one.
	const (
		choose = "pass --session <name> --tmux-socket <path> to choose the target"
		gone   = `the recorded launch target (session "work" on /s/a) is gone and no enrolled session is live on the dedicated tmux socket; ` + choose
		unsure = `cannot tell whether the recorded launch target (session "work" on /s/a) is live: tmux timed out; ` + choose
	)
	for _, tc := range []struct {
		name       string
		enrollment string
		probe      func(cenciSock string) func(socket, session string) (bool, error)
		want       string
		wantIs     error
	}{
		{"no enrollment", ``, none, gone, nil},
		{"legacy-mode enrollment", `{"repo":"o/r","session":"main"}`, enrolledLive, gone, nil},
		{"mode-off enrollment", `{"repo":"o/r","mode":"off","session":"main"}`, enrolledLive, gone, nil},
		{"enrolled session not live", `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`, none, gone, nil},
		{"recorded probe errors", `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`, func(string) func(string, string) (bool, error) {
			return func(string, string) (bool, error) { return false, probeErr }
		}, unsure, probeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := trustedTmuxSocket(t)
			withEnrollment(t, tc.enrollment)
			e := newResetEnv(t)
			e.hasSession = tc.probe(filepath.Join(filepath.Dir(sock), "cenci"))
			p := startOwnedFixture(t, false)
			s := heldPausedState()
			s.PID, s.Status = p.pid, "running"
			writeStateFile(t, e.path, s)
			writeLock(t, e.lock, p.pid)
			stateBefore, lockBefore := readFileBytes(t, e.path), readFileBytes(t, e.lock)

			done := captureStdout(t)
			err := ResetTo("42", e.dir, ResetTarget{}, nil)
			out := done()

			if err == nil {
				t.Fatal("ResetTo: err = nil, want a refusal")
			}
			for _, want := range []string{"--session", "--tmux-socket"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %s", err, want)
				}
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal = %q, want it to contain %q", err, tc.want)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Errorf("refusal %q does not wrap %v", err, tc.wantIs)
			}
			requireStillRunning(t, p)
			if !bytes.Equal(readFileBytes(t, e.path), stateBefore) || !bytes.Equal(readFileBytes(t, e.lock), lockBefore) {
				t.Error("state file or lock changed")
			}
			if out != "" {
				t.Errorf("stdout = %q, want nothing before a refusal", out)
			}
			e.requireNoStart(t)
		})
	}
}

// The new-target flags are validated before anything is signalled or written, and
// a socket alone needs a recorded session to pair with.
func TestResetTo_RefusesAnUnusableFlagTargetBeforeAnyChange(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   func() State
		target  ResetTarget
		wantErr string
	}{
		{"relative socket", heldPausedState, ResetTarget{TmuxSocket: "tmux-1000/sock"}, "--tmux-socket"},
		{"socket alone without a recorded session", func() State { s := heldPausedState(); s.LaunchSession = ""; return s }, ResetTarget{TmuxSocket: "/s/n"}, "--session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			writeStateFile(t, e.path, tc.state())
			stateBefore := readFileBytes(t, e.path)

			err := ResetTo("42", e.dir, tc.target, nil)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ResetTo err = %v, want a refusal naming %s", err, tc.wantErr)
			}
			if !bytes.Equal(readFileBytes(t, e.path), stateBefore) {
				t.Error("state file changed")
			}
			e.requireNoStart(t)
		})
	}
}

// A state that never recorded a session (armed outside tmux) with no target flags
// takes today's re-arm path: no probe, no refusal, no target line.
func TestResetTo_WithNoRecordedSessionAndNoFlagsTakesTodaysPath(t *testing.T) {
	e := newResetEnv(t)
	e.hasSession = func(string, string) (bool, error) {
		t.Error("a state with no recorded session was probed")
		return false, nil
	}
	s := pausedState()
	s.LaunchSession = ""
	writeStateFile(t, e.path, s)

	done := captureStdout(t)
	err := ResetTo("42", e.dir, ResetTarget{}, nil)
	out := done()

	if err != nil {
		t.Fatalf("ResetTo: %v", err)
	}
	if strings.Contains(out, "launch target:") {
		t.Errorf("stdout = %q, want no target line", out)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
	if len(e.probes) != 0 {
		t.Errorf("probes = %v, want none", e.probes)
	}
}

// P18: a reset with a new target resumes the supervisor: its next tick launches
// on that target, with no hold left to clear.
func TestResetTo_ANewTargetResumesTheSupervisorsLaunches(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, heldPausedState())

	done := captureStdout(t)
	err := ResetTo("42", e.dir, ResetTarget{Session: "new", TmuxSocket: "/s/n"}, nil)
	_ = done()
	if err != nil {
		t.Fatalf("ResetTo: %v", err)
	}
	s := mustReadState(t, e.path)
	var calls [][]string
	withCommands(t, ciRepairTickResponses("sha-new"), &calls)
	stubSessions(t, map[string]bool{"/s/n|new": true})

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}

	argv, found := launchCallArgs(calls, "ci-repair")
	if !found {
		t.Fatalf("no ci-repair launch recorded: %#v", calls)
	}
	assertFlagValue(t, argv, "--session", "new")
	assertFlagValue(t, argv, "--tmux-socket", "/s/n")
	if s.HoldReason != "" || s.TargetGoneTicks != 0 {
		t.Errorf("after the resumed tick: holdReason=%q ticks=%d, want none", s.HoldReason, s.TargetGoneTicks)
	}
}

// -- #1682: Herdr Core targets ----------------------------------------------

// coreResetState is a held supervisor armed on Herdr Core.
func coreResetState() State {
	s := heldPausedState()
	s.LaunchSession, s.LaunchSocket = "", ""
	s.LaunchBackend, s.LaunchEndpoint = refinerun.BackendHerdr, "/run/core.sock"
	s.HoldReason = reasonCoreOutage
	return s
}

// A state that recorded no endpoint records one after --backend herdr.
func TestResetTo_BackendHerdrRecordsAMissingEndpoint(t *testing.T) {
	t.Setenv("HC_SOCKET", "/run/new.sock")
	t.Setenv("TMUX", "")
	e := newResetEnv(t)
	s := coreResetState()
	s.LaunchEndpoint, s.HoldReason = "", noCoreEndpointReason("42")
	writeStateFile(t, e.path, s)

	done := captureStdout(t)
	err := ResetTo("42", e.dir, ResetTarget{Backend: refinerun.BackendHerdr}, nil)
	done()

	if err != nil {
		t.Fatalf("ResetTo: %v", err)
	}
	if got := mustReadState(t, e.path); got.LaunchEndpoint != "/run/new.sock" || got.LaunchBackend != refinerun.BackendHerdr {
		t.Errorf("target = %q %q, want the resolved endpoint recorded", got.LaunchBackend, got.LaunchEndpoint)
	}
	requireHoldCleared(t, e)
}

// A reset keeps a recorded Core target without a tmux probe, an explicit
// --backend herdr resolves the endpoint again and a tmux flag moves back.
func TestResetTo_HerdrCoreTargets(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		state                                   func() State
		target                                  ResetTarget
		wantLine                                string
		wantBackend, wantSession, wantEndpoints string
	}{
		{"recorded Core", coreResetState, ResetTarget{}, "launch target: Herdr Core (recorded)",
			refinerun.BackendHerdr, "", "/run/core.sock"},
		{"--backend herdr from tmux", heldPausedState, ResetTarget{Backend: refinerun.BackendHerdr}, "launch target: Herdr Core (from flags)",
			refinerun.BackendHerdr, "", "/run/new.sock"},
		{"--backend herdr on Core", coreResetState, ResetTarget{Backend: refinerun.BackendHerdr}, "launch target: Herdr Core (from flags)",
			refinerun.BackendHerdr, "", "/run/new.sock"},
		{"tmux flags from Core", coreResetState, ResetTarget{Session: "new", TmuxSocket: "/s/n"}, `launch target: session "new" on /s/n (from flags)`,
			refinerun.BackendTmux, "new", ""},
		{"--backend tmux from a pane", coreResetState, ResetTarget{Backend: refinerun.BackendTmux}, `launch target: session "ambient-session"`,
			refinerun.BackendTmux, "ambient-session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HC_SOCKET", "/run/new.sock")
			t.Setenv("TMUX", "")
			e := newResetEnv(t)
			writeStateFile(t, e.path, tc.state())

			done := captureStdout(t)
			err := ResetTo("42", e.dir, tc.target, nil)
			out := done()

			if err != nil {
				t.Fatalf("ResetTo: %v", err)
			}
			if !strings.Contains(out, tc.wantLine) {
				t.Errorf("stdout = %q, want %q", out, tc.wantLine)
			}
			if len(e.started) != 1 {
				t.Fatalf("supervisor starts = %d, want 1", len(e.started))
			}
			assertFlagValue(t, e.started[0], "--backend", tc.wantBackend)
			s := mustReadState(t, e.path)
			if s.LaunchBackend != tc.wantBackend || s.LaunchSession != tc.wantSession || s.LaunchEndpoint != tc.wantEndpoints {
				t.Errorf("saved target = %q %q %q, want %q %q %q", s.LaunchBackend, s.LaunchSession, s.LaunchEndpoint, tc.wantBackend, tc.wantSession, tc.wantEndpoints)
			}
			requireHoldCleared(t, e)
			if len(e.probes) != 0 {
				t.Errorf("probes = %v, want none", e.probes)
			}
		})
	}
}

// --backend tmux with no session to record, and any reset inside a sandbox,
// change nothing.
func TestResetTo_RefusesACoreStateWithNothingChanged(t *testing.T) {
	for _, tc := range []struct {
		name, sandbox, want string
		target              ResetTarget
	}{
		{"--backend tmux outside tmux", "", "--session", ResetTarget{Backend: refinerun.BackendTmux}},
		{"inside a sandbox", "1", "runs on the host", ResetTarget{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newResetEnv(t)
			t.Setenv("CENCI_SANDBOX", tc.sandbox)
			currentTmuxSession = func() (string, error) { return "", errors.New("no pane") }
			writeStateFile(t, e.path, coreResetState())
			before := readFileBytes(t, e.path)

			err := ResetTo("42", e.dir, tc.target, nil)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ResetTo err = %v, want %q", err, tc.want)
			}
			if !bytes.Equal(readFileBytes(t, e.path), before) {
				t.Error("state file changed")
			}
			e.requireNoStart(t)
		})
	}
}

// #1848: the re-arm takes the repository the reset already resolved, so a reset
// makes exactly one `gh repo view`, and still starts the supervisor it always did.
func TestReset_ReArmMakesExactlyOneRepoLookup(t *testing.T) {
	e := newResetEnv(t)
	writeStateFile(t, e.path, pausedState())
	base := execGh
	repoLookups := 0
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			repoLookups++
		}
		return base(args...)
	}

	done := captureStdout(t)
	err := Reset("42", e.dir, nil)
	_ = done()
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}

	if repoLookups != 1 {
		t.Errorf("gh repo lookups = %d, want 1", repoLookups)
	}
	if len(e.started) != 1 {
		t.Errorf("supervisor starts = %d, want 1", len(e.started))
	}
}
