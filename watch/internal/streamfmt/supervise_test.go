package streamfmt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// Injected durations: short enough to keep the suite fast, long enough that
// the ordering assertions below are not decided by scheduler noise.
const (
	testResultGrace = 300 * time.Millisecond
	testKillGrace   = 400 * time.Millisecond
	testWaitDelay   = 300 * time.Millisecond
	runLimit        = 20 * time.Second
)

const (
	resultOK  = `{"type":"result","subtype":"success","is_error":false}`
	resultErr = `{"type":"result","subtype":"error_during_execution","is_error":true}`
)

// syncBuf is a goroutine-safe buffer: the supervisor and the child's stderr
// copy write concurrently with the test reading.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// harness bundles the Options under test with the recorded seams.
type harness struct {
	t    *testing.T
	dir  string
	opts Options
	out  *syncBuf
	errb *syncBuf
}

// newHarness runs `/bin/sh -c script sh args...` as the agent. Every seam that
// must not fire in the test (pane listing, run record lookup, in-container kill,
// stty) fails it.
func newHarness(t *testing.T, script string, args ...string) *harness {
	t.Helper()
	h := &harness{t: t, dir: t.TempDir(), out: &syncBuf{}, errb: &syncBuf{}}
	h.opts = Options{
		Argv:        append([]string{"/bin/sh", "-c", script, "sh"}, args...),
		Stdout:      h.out,
		Stderr:      h.errb,
		ResultGrace: testResultGrace,
		KillGrace:   testKillGrace,
		WaitDelay:   testWaitDelay,
		Getenv:      func(string) string { return "" },
		ListPanes: func(string, string) ([]tmux.PaneProc, error) {
			t.Errorf("ListPanes called, want no pane read")
			return nil, errors.New("unexpected call")
		},
		LookupLaunch: func(context.Context, string) (string, string, error) {
			t.Errorf("LookupLaunch called, want no run record lookup")
			return "", "", errors.New("unexpected call")
		},
		KillLaunch: func(context.Context, string, string, string, time.Duration, io.Writer, io.Writer) error {
			t.Errorf("KillLaunch called, want no in-container kill")
			return errors.New("unexpected call")
		},
		Stty: func(a ...string) (string, error) {
			t.Errorf("stty %v called, want no stty", a)
			return "", errors.New("unexpected call")
		},
	}
	return h
}

func (h *harness) path(name string) string { return filepath.Join(h.dir, name) }

// run executes Run and fails the test when it does not return in time.
func (h *harness) run() (int, time.Duration) {
	h.t.Helper()
	return h.runCtx(context.Background())
}

func (h *harness) runCtx(ctx context.Context) (int, time.Duration) {
	h.t.Helper()
	done := make(chan int, 1)
	start := time.Now()
	go func() { done <- Run(ctx, h.opts) }()
	select {
	case code := <-done:
		return code, time.Since(start)
	case <-time.After(runLimit):
		h.t.Fatalf("Run did not return within %s\nstdout:\n%s", runLimit, h.out.String())
		return 0, 0
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	waitFor(t, "pid file "+path, func() bool {
		b, err := os.ReadFile(path)
		return err == nil && strings.TrimSpace(string(b)) != ""
	})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("pid file %q: %v", b, err)
	}
	return pid
}

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	waitFor(t, "process "+strconv.Itoa(pid)+" to be gone", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

// killOnCleanup SIGKILLs the fixture grandchild whose pid the script recorded,
// so a failing test never leaks a sleeping process.
func killOnCleanup(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Fatalf("output missing %q:\n%s", needle, haystack)
	}
}

func assertExit(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("exit code = %d, want %d", got, want)
	}
}

// lingerAfter is a child that prints line, records its pid in $1 and then
// replaces itself with a long sleep, so it only ends when it is signaled.
func lingerAfter(line string) string {
	return `echo $$ > "$1"; printf '%s\n' '` + line + `'; exec sleep 30`
}

// ---- result grace, TERM and KILL ------------------------------------------

func TestRunStopsAChildThatLingersAfterResultAndExitsZero(t *testing.T) {
	h := newHarness(t, lingerAfter(resultOK))
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)

	code, elapsed := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.out.String(), "[result] success")
	if elapsed < testResultGrace-50*time.Millisecond {
		t.Fatalf("stopped the child after %s, before the %s grace", elapsed, testResultGrace)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

func TestRunExitsOneForAnErrorResult(t *testing.T) {
	h := newHarness(t, lingerAfter(resultErr))
	h.opts.Argv = append(h.opts.Argv, h.path("pid"))

	code, _ := h.run()

	assertExit(t, code, 1)
	assertContains(t, h.out.String(), "[result] error_during_execution (error)")
}

func TestRunGivesNoSignalToAChildThatExitsWithinTheGrace(t *testing.T) {
	h := newHarness(t, `trap 'touch "$1"' TERM; printf '%s\n' '`+resultOK+`'; sleep 0.1; exit 5`, "")
	marker := h.path("termed")
	h.opts.Argv[len(h.opts.Argv)-1] = marker
	h.opts.ResultGrace = 5 * time.Second

	code, elapsed := h.run()

	assertExit(t, code, 0) // the result decides, not the child's own status
	if fileExists(marker) {
		t.Fatal("the child was sent SIGTERM although it exited within the grace")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("took %s, want the formatter to exit as soon as the child did", elapsed)
	}
}

func TestRunSendsTermBeforeKillAndKillsAChildThatIgnoresTerm(t *testing.T) {
	// The handler records the TERM but the child keeps running, so only the
	// KILL after the grace can end it.
	script := `trap 'touch "$1"' TERM; echo $$ > "$2"; printf '%s\n' '` + resultOK + `'
while :; do sleep 0.1 >/dev/null 2>&1; done`
	h := newHarness(t, script, "", "")
	marker, pidFile := h.path("termed"), h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-2], h.opts.Argv[len(h.opts.Argv)-1] = marker, pidFile

	code, elapsed := h.run()

	assertExit(t, code, 0)
	if !fileExists(marker) {
		t.Fatal("the child never received SIGTERM before it was killed")
	}
	if want := testResultGrace + testKillGrace - 100*time.Millisecond; elapsed < want {
		t.Fatalf("elapsed %s, want at least result grace + kill grace (%s) before SIGKILL", elapsed, want)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

func TestRunDoesNotWaitForAGrandchildThatKeepsTheOutputOpen(t *testing.T) {
	// The grandchild inherits the stdout and stderr pipes and outlives the
	// child; WaitDelay must bound the wait so the window can still close.
	h := newHarness(t, `sleep 30 & echo $! > "$1"; printf '%s\n' '`+resultOK+`'; exit 0`, "")
	pidFile := h.path("grandchild")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile
	killOnCleanup(t, pidFile)

	code, elapsed := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.out.String(), "[result] success")
	if elapsed > 5*time.Second {
		t.Fatalf("took %s: the grandchild's open pipe held the formatter", elapsed)
	}
}

// A failing read of the agent's output must be told apart from its end: the
// supervisor prints the real cause, while a plain EOF and the intentional close
// of the read end (drain) print nothing.
func TestReadSurfacesAStreamReadFailureAsANote(t *testing.T) {
	readErr := &os.PathError{Op: "read", Path: "|0", Err: syscall.EIO}
	cases := []struct {
		name     string
		tail     error
		wantNote string
	}{
		{"read failure", readErr, "[cenci] stream read failed: read |0: input/output error\n"},
		{"multi-line failure stays one line", errors.New("first\nsecond"), "[cenci] stream read failed: first; second\n"},
		{"EOF", io.EOF, ""},
		{"read end closed on purpose", &os.PathError{Op: "read", Path: "|0", Err: os.ErrClosed}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out syncBuf
			s := &supervisor{
				out:      &lockedWriter{w: &out},
				resultCh: make(chan struct{}, 1),
				readDone: make(chan struct{}),
			}
			stream := io.MultiReader(strings.NewReader("earlier line\n"), failingReader{tc.tail})

			s.read(stream)

			<-s.readDone
			if want := "[raw] earlier line\n" + tc.wantNote; out.String() != want {
				t.Fatalf("output = %q, want %q", out.String(), want)
			}
		})
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestRunLastResultDecidesTheExitCodeAndTheGraceIsNotRestarted(t *testing.T) {
	script := `echo $$ > "$1"; printf '%s\n' '` + resultOK + `'; sleep 1.5; printf '%s\n' '` + resultErr + `'; exec sleep 30`
	h := newHarness(t, script, "")
	pidFile := h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile
	h.opts.ResultGrace = 2 * time.Second

	code, elapsed := h.run()

	assertExit(t, code, 1)
	got := h.out.String()
	assertContains(t, got, "[result] success")
	assertContains(t, got, "[result] error_during_execution (error)")
	// Grace started at the first result: TERM lands at ~2s, leaving 1s of slack
	// for the TERM and reap under -race and parallel load. A restart at the
	// second result (~1.5s) would push the stop to ~3.5s, 0.5s past the bound.
	if elapsed > 3*time.Second {
		t.Fatalf("elapsed %s: the second result restarted the grace", elapsed)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

// ---- stream end without a result ------------------------------------------

func TestRunReportsAStreamThatEndsWithoutAResult(t *testing.T) {
	h := newHarness(t, `echo 'plain progress'; exit 3`)

	code, _ := h.run()

	assertExit(t, code, 1)
	got := h.out.String()
	assertContains(t, got, "[raw] plain progress")
	assertContains(t, got, "[cenci] run ended without a result (exit status 3)")
}

func TestRunStopsAChildThatClosedItsOutputWithoutAResult(t *testing.T) {
	h := newHarness(t, `echo $$ > "$1"; exec >&-; exec sleep 30`, "")
	pidFile := h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile

	code, elapsed := h.run()

	assertExit(t, code, 1)
	assertContains(t, h.out.String(), "[cenci] run ended without a result (signal: terminated)")
	if elapsed < testResultGrace-50*time.Millisecond {
		t.Fatalf("stopped the child after %s, before the %s grace", elapsed, testResultGrace)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

// ---- signals ---------------------------------------------------------------

func TestRunSignalBeforeResultStopsTheChildAndExitsOne(t *testing.T) {
	h := newHarness(t, `echo $$ > "$1"; exec sleep 30`, "")
	pidFile := h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile
	h.opts.ResultGrace = time.Minute // only the signal can end this run quickly
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs

	go func() {
		waitFor(t, "child to start", func() bool { return fileExists(pidFile) })
		sigs <- syscall.SIGHUP
	}()
	code, elapsed := h.run()

	assertExit(t, code, 1)
	assertContains(t, h.out.String(), "[cenci] run ended without a result")
	if elapsed > 10*time.Second {
		t.Fatalf("took %s after the signal", elapsed)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

func TestRunSignalAfterResultStopsAtOnceWithTheResultCode(t *testing.T) {
	h := newHarness(t, lingerAfter(resultOK))
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)
	h.opts.ResultGrace = time.Minute
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs

	go func() {
		waitFor(t, "result to render", func() bool { return strings.Contains(h.out.String(), "[result] success") })
		sigs <- syscall.SIGINT
	}()
	code, elapsed := h.run()

	assertExit(t, code, 0)
	if strings.Contains(h.out.String(), "run ended without a result") {
		t.Fatalf("a signal after the result must not report a missing result:\n%s", h.out.String())
	}
	if elapsed > 10*time.Second {
		t.Fatalf("took %s: the signal did not skip the grace", elapsed)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

// ---- start failure and plumbing -------------------------------------------

func TestRunReportsAChildThatCannotStart(t *testing.T) {
	h := newHarness(t, "")
	h.opts.Argv = []string{"/nonexistent/cenci-test-agent", "--flag"}

	code, _ := h.run()

	assertExit(t, code, 1)
	assertContains(t, h.out.String(), "[cenci] could not start /nonexistent/cenci-test-agent: ")
}

func TestRunKeepsTheChildInTheFormattersProcessGroup(t *testing.T) {
	// The host close path kills the process group of the pane's pid, so a child
	// that moved to a group of its own (Setpgid) would escape that kill.
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("ps is not available to read the child's process group")
	}
	h := newHarness(t, `echo $(ps -o pgid= -p $$) > "$1"; printf '%s\n' '`+resultOK+`'`, "")
	pgidFile := h.path("pgid")
	h.opts.Argv[len(h.opts.Argv)-1] = pgidFile

	code, _ := h.run()

	assertExit(t, code, 0)
	b, err := os.ReadFile(pgidFile)
	if err != nil {
		t.Fatalf("read the child's pgid: %v", err)
	}
	childPgid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("child pgid %q: %v", b, err)
	}
	if want := syscall.Getpgrp(); childPgid != want {
		t.Fatalf("child process group = %d, want the formatter's own group %d", childPgid, want)
	}
}

func TestRunGivesTheChildNoStdin(t *testing.T) {
	h := newHarness(t, `if read -r x; then echo "got input"; else echo "stdin eof"; fi; printf '%s\n' '`+resultOK+`'`)

	code, _ := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.out.String(), "[raw] stdin eof")
}

func TestRunPassesTheChildsStderrStraightThrough(t *testing.T) {
	h := newHarness(t, `echo 'launcher complaint' >&2; printf '%s\n' '`+resultOK+`'`)

	code, _ := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.errb.String(), "launcher complaint")
	if strings.Contains(h.out.String(), "launcher complaint") {
		t.Fatalf("child stderr leaked into the rendered stream:\n%s", h.out.String())
	}
}

func TestRunRendersTheStreamWhileTheChildIsStillRunning(t *testing.T) {
	h := newHarness(t, `echo $$ > "$1"; printf '%s\n' '{"type":"system","subtype":"init","session_id":"s1","model":"m1"}'; sleep 1; printf '%s\n' '`+resultOK+`'`, "")
	h.opts.Argv[len(h.opts.Argv)-1] = h.path("pid")

	done := make(chan int, 1)
	go func() { done <- Run(context.Background(), h.opts) }()
	waitFor(t, "init line before the run ends", func() bool {
		return strings.Contains(h.out.String(), "[start] session s1, model m1")
	})
	select {
	case <-done:
		t.Fatal("Run returned before the child finished; the line was not live")
	default:
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

// ---- terminal echo ---------------------------------------------------------

type sttyRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *sttyRecorder) record(a []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, strings.Join(a, " "))
}

func (r *sttyRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func TestRunOnATerminalDisablesEchoForItsLifetimeAndRestoresTheSavedState(t *testing.T) {
	h := newHarness(t, `if [ -e "$1" ]; then echo echo-was-off; else echo echo-was-on; fi; printf '%s\n' '`+resultOK+`'`, "")
	echoOff := h.path("echo-off")
	h.opts.Argv[len(h.opts.Argv)-1] = echoOff
	h.opts.Terminal = true
	rec := &sttyRecorder{}
	h.opts.Stty = func(a ...string) (string, error) {
		rec.record(a)
		switch strings.Join(a, " ") {
		case "-g":
			return "500:5:bf:8a3b:3", nil
		case "-echo":
			return "", os.WriteFile(echoOff, nil, 0o600)
		}
		return "", nil
	}

	code, _ := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.out.String(), "[raw] echo-was-off")
	want := []string{"-g", "-echo", "500:5:bf:8a3b:3"}
	if got := rec.snapshot(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("stty calls = %q, want %q", got, want)
	}
}

func TestRunRestoresTerminalEchoWhenTheChildCannotStart(t *testing.T) {
	h := newHarness(t, "")
	h.opts.Argv = []string{"/nonexistent/cenci-test-agent"}
	h.opts.Terminal = true
	rec := &sttyRecorder{}
	h.opts.Stty = func(a ...string) (string, error) {
		rec.record(a)
		return "SAVED", nil
	}

	code, _ := h.run()

	assertExit(t, code, 1)
	want := []string{"-g", "-echo", "SAVED"}
	if got := rec.snapshot(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("stty calls = %q, want %q", got, want)
	}
}

func TestRunWithAFailingSttyNotesItAndStillRunsTheChild(t *testing.T) {
	h := newHarness(t, `printf '%s\n' '`+resultOK+`'`)
	h.opts.Terminal = true
	rec := &sttyRecorder{}
	h.opts.Stty = func(a ...string) (string, error) {
		rec.record(a)
		return "", errors.New("stty: not a tty")
	}

	code, _ := h.run()

	assertExit(t, code, 0)
	assertContains(t, h.out.String(), "[cenci] could not disable terminal echo: stty: not a tty")
	if got := rec.snapshot(); len(got) != 1 || got[0] != "-g" {
		t.Fatalf("stty calls = %q, want only the failed -g (nothing to restore)", got)
	}
}

func TestRunWithoutATerminalRunsNoStty(t *testing.T) {
	h := newHarness(t, `printf '%s\n' '`+resultOK+`'`) // the harness's Stty fails the test if called
	h.opts.Terminal = false

	code, _ := h.run()

	assertExit(t, code, 0)
}

// ---- sandbox stop ----------------------------------------------------------

const (
	testSocket    = "/tmp/tmux-1000/default"
	testPane      = "%5"
	testLaunchID  = "0123456789abcdef0123456789abcdef"
	testContainer = "claude-cenci-demo"
)

func tmuxEnv(key string) string {
	switch key {
	case "TMUX":
		return testSocket + ",4242,0"
	case "TMUX_PANE":
		return testPane
	}
	return ""
}

func goodPane() tmux.PaneProc {
	return tmux.PaneProc{PaneID: testPane, PanePID: "4243", PaneDead: "0", LaunchID: testLaunchID, Container: testContainer, Runtime: "docker"}
}

type killCall struct {
	rt, container, id string
	grace             time.Duration
	deadline          time.Duration
	deadlineAt        time.Time
}

type killRecorder struct {
	mu    sync.Mutex
	calls []killCall
	// onCall runs inside KillLaunch, before it returns err.
	onCall func()
	err    error
}

func (k *killRecorder) fn(ctx context.Context, rt, container, id string, grace time.Duration, _, _ io.Writer) error {
	k.mu.Lock()
	c := killCall{rt: rt, container: container, id: id, grace: grace}
	if d, ok := ctx.Deadline(); ok {
		c.deadline, c.deadlineAt = time.Until(d), d
	}
	k.calls = append(k.calls, c)
	hook, err := k.onCall, k.err
	k.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (k *killRecorder) snapshot() []killCall {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]killCall(nil), k.calls...)
}

type paneRecorder struct {
	mu            sync.Mutex
	sockets, tgts []string
}

func sandboxHarness(t *testing.T, script string, args ...string) (*harness, *killRecorder, *paneRecorder) {
	t.Helper()
	h := newHarness(t, script, args...)
	kill, panes := &killRecorder{}, &paneRecorder{}
	h.opts.Sandbox = true
	h.opts.Getenv = tmuxEnv
	h.opts.ListPanes = func(socket, target string) ([]tmux.PaneProc, error) {
		panes.mu.Lock()
		panes.sockets, panes.tgts = append(panes.sockets, socket), append(panes.tgts, target)
		panes.mu.Unlock()
		return []tmux.PaneProc{goodPane()}, nil
	}
	h.opts.KillLaunch = kill.fn
	return h, kill, panes
}

func TestRunSandboxKillsTheLaunchFromThePaneTagsBeforeSignalingTheClient(t *testing.T) {
	script := `trap 'touch "$1"; exit 0' TERM
sleep 30 >/dev/null 2>&1 &
echo $! > "$2"
printf '%s\n' '` + resultOK + `'
wait`
	h, kill, panes := sandboxHarness(t, script, "", "")
	marker, grandchild := h.path("termed"), h.path("grandchild")
	h.opts.Argv[len(h.opts.Argv)-2], h.opts.Argv[len(h.opts.Argv)-1] = marker, grandchild
	killOnCleanup(t, grandchild)
	kill.onCall = func() {
		if fileExists(marker) {
			t.Error("the client was sent SIGTERM before KillLaunch ran")
		}
	}

	code, _ := h.run()

	assertExit(t, code, 0)
	calls := kill.snapshot()
	if len(calls) != 1 {
		t.Fatalf("KillLaunch calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.rt != "docker" || c.container != testContainer || c.id != testLaunchID {
		t.Fatalf("KillLaunch got (%q, %q, %q), want the pane's tags", c.rt, c.container, c.id)
	}
	if c.grace != testKillGrace {
		t.Fatalf("KillLaunch grace = %s, want the injected KillGrace %s", c.grace, testKillGrace)
	}
	if bound := testKillGrace + sandbox.CloseKillMargin; c.deadline <= 0 || c.deadline > bound {
		t.Fatalf("KillLaunch deadline in %s, want within (0, %s] like the close path", c.deadline, bound)
	}
	if !fileExists(marker) {
		t.Fatal("the host client was never sent SIGTERM after KillLaunch")
	}
	if len(panes.sockets) != 1 || panes.sockets[0] != testSocket || panes.tgts[0] != testPane {
		t.Fatalf("ListPanes got socket %q target %q, want the first $TMUX field and $TMUX_PANE", panes.sockets, panes.tgts)
	}
}

func TestRunSandboxSendsNoSignalToAClientThatEndsWhenTheLaunchIsKilled(t *testing.T) {
	// Killing the in-container agent makes `docker exec` return by itself; the
	// formatter must not then signal a client that is already gone.
	h, kill, _ := sandboxHarness(t, `trap 'touch "$1"' TERM; printf '%s\n' '`+resultOK+`'; while [ ! -e "$2" ]; do sleep 0.02; done; exit 0`, "", "")
	marker, release := h.path("termed"), h.path("release")
	h.opts.Argv[len(h.opts.Argv)-2], h.opts.Argv[len(h.opts.Argv)-1] = marker, release
	kill.onCall = func() {
		_ = os.WriteFile(release, nil, 0o600)
		time.Sleep(300 * time.Millisecond) // the real KillLaunch also lingers after the signals: re-list, bounded waits
	}

	code, _ := h.run()

	assertExit(t, code, 0)
	if fileExists(marker) {
		t.Fatal("SIGTERM was sent to a client that had already exited")
	}
}

func TestRunSandboxAcceptsThePaneRowDespitePartialListingErrors(t *testing.T) {
	h, kill, _ := sandboxHarness(t, lingerAfter(resultOK))
	h.opts.Argv = append(h.opts.Argv, h.path("pid"))
	other := goodPane()
	other.PaneID = "%9"
	h.opts.ListPanes = func(string, string) ([]tmux.PaneProc, error) {
		return []tmux.PaneProc{other, goodPane()}, errors.New("tmux list-panes: ignoring a forged row")
	}

	code, _ := h.run()

	assertExit(t, code, 0)
	if calls := kill.snapshot(); len(calls) != 1 || calls[0].id != testLaunchID {
		t.Fatalf("KillLaunch calls = %+v, want one call for the formatter's own pane row", calls)
	}
}

func TestRunSandboxWithoutUsableLaunchTagsNotesItStillStopsTheChildAndKillsNothing(t *testing.T) {
	withPane := func(mut func(*tmux.PaneProc)) func(string, string) ([]tmux.PaneProc, error) {
		return func(string, string) ([]tmux.PaneProc, error) {
			p := goodPane()
			mut(&p)
			return []tmux.PaneProc{p}, nil
		}
	}
	cases := map[string]func(h *harness){
		"outside tmux": func(h *harness) {
			h.opts.Getenv = func(string) string { return "" }
		},
		"malformed pane id": func(h *harness) {
			h.opts.Getenv = func(k string) string {
				if k == "TMUX_PANE" {
					return "5; rm"
				}
				return tmuxEnv(k)
			}
		},
		"relative socket": func(h *harness) {
			h.opts.Getenv = func(k string) string {
				if k == "TMUX" {
					return "relative/socket,1,0"
				}
				return tmuxEnv(k)
			}
		},
		"listing failed": func(h *harness) {
			h.opts.ListPanes = func(string, string) ([]tmux.PaneProc, error) { return nil, errors.New("no server running") }
		},
		"pane not listed": func(h *harness) {
			h.opts.ListPanes = withPane(func(p *tmux.PaneProc) { p.PaneID = "%77" })
		},
		"no launch id": func(h *harness) {
			h.opts.ListPanes = withPane(func(p *tmux.PaneProc) { p.LaunchID = "" })
		},
		"invalid launch id": func(h *harness) {
			h.opts.ListPanes = withPane(func(p *tmux.PaneProc) { p.LaunchID = "not-a-launch-id" })
		},
		"invalid container": func(h *harness) {
			h.opts.ListPanes = withPane(func(p *tmux.PaneProc) { p.Container = "my-own-container" })
		},
		"invalid runtime": func(h *harness) {
			h.opts.ListPanes = withPane(func(p *tmux.PaneProc) { p.Runtime = "rm" })
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h, kill, _ := sandboxHarness(t, lingerAfter(resultOK))
			pidFile := h.path("pid")
			h.opts.Argv = append(h.opts.Argv, pidFile)
			h.opts.ResultGrace = 100 * time.Millisecond
			mutate(h)

			code, _ := h.run()

			assertExit(t, code, 0)
			assertContains(t, h.out.String(), "[cenci] in-container agent not stopped: ")
			if calls := kill.snapshot(); len(calls) != 0 {
				t.Fatalf("KillLaunch called with %+v despite unusable tags", calls)
			}
			assertProcessGone(t, readPID(t, pidFile))
		})
	}
}

func TestRunSandboxKillLaunchFailureIsOneLineAndTheClientIsStillStopped(t *testing.T) {
	h, kill, _ := sandboxHarness(t, lingerAfter(resultOK))
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)
	h.opts.ResultGrace = 100 * time.Millisecond
	kill.err = errors.New("runtime exec failed\npid 7: no such process")

	code, _ := h.run()

	assertExit(t, code, 0)
	got := h.out.String()
	assertContains(t, got, "[cenci] in-container agent stop failed: runtime exec failed; pid 7: no such process")
	assertProcessGone(t, readPID(t, pidFile))
}

func TestRunSandboxSignalBeforeResultKillsTheLaunchToo(t *testing.T) {
	h, kill, _ := sandboxHarness(t, `echo $$ > "$1"; exec sleep 30`, "")
	pidFile := h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile
	h.opts.ResultGrace = time.Minute
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs

	go func() {
		waitFor(t, "child to start", func() bool { return fileExists(pidFile) })
		sigs <- syscall.SIGTERM
	}()
	code, _ := h.run()

	assertExit(t, code, 1)
	assertContains(t, h.out.String(), "[cenci] run ended without a result")
	if calls := kill.snapshot(); len(calls) != 1 {
		t.Fatalf("KillLaunch calls = %d, want 1", len(calls))
	}
	assertProcessGone(t, readPID(t, pidFile))
}

func TestRunWithoutSandboxNeverReadsPanesOrKillsALaunch(t *testing.T) {
	h := newHarness(t, lingerAfter(resultOK)) // the harness's sandbox seams fail the test if called
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)
	h.opts.ResultGrace = 100 * time.Millisecond
	h.opts.Getenv = tmuxEnv // a full set of valid tags is present, and must be ignored

	code, _ := h.run()

	assertExit(t, code, 0)
	assertProcessGone(t, readPID(t, pidFile))
}

// ---- sandbox stop on Herdr Core (#2105) ------------------------------------

// The run record's values differ from the pane tags above, so a kill shows which
// source named it.
const (
	testCoreLaunchID  = "fedcba9876543210fedcba9876543210"
	testCoreContainer = "claude-cenci-corerun"
	testCoreRuntime   = "podman"

	notStoppedNote = "[cenci] in-container agent not stopped: "
	stopFailedNote = "[cenci] in-container agent stop failed: "
)

// envWithLaunchID is env plus the launch ID the launcher exported.
func envWithLaunchID(launchID string, env func(string) string) func(string) string {
	return func(key string) string {
		if key == sandbox.RunLaunchIDEnvName {
			return launchID
		}
		return env(key)
	}
}

// coreEnv is a Core terminal's environment: no tmux variable.
func coreEnv(launchID string) func(string) string {
	return envWithLaunchID(launchID, func(string) string { return "" })
}

type lookupCall struct {
	id         string
	ctxErr     error
	deadline   time.Duration
	deadlineAt time.Time
}

// lookupRecorder answers with rt, container and err together, so a caller that
// uses the values beside an error is caught.
type lookupRecorder struct {
	mu            sync.Mutex
	calls         []lookupCall
	onCall        func()
	rt, container string
	err           error
}

func (l *lookupRecorder) fn(ctx context.Context, launchID string) (string, string, error) {
	l.mu.Lock()
	c := lookupCall{id: launchID, ctxErr: ctx.Err()}
	if d, ok := ctx.Deadline(); ok {
		c.deadline, c.deadlineAt = time.Until(d), d
	}
	l.calls = append(l.calls, c)
	hook := l.onCall
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	return l.rt, l.container, l.err
}

func (l *lookupRecorder) snapshot() []lookupCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]lookupCall(nil), l.calls...)
}

// coreHarness is a sandboxed worker outside tmux with a verified run record. Its
// ListPanes still fails the test.
func coreHarness(t *testing.T, script string, args ...string) (*harness, *killRecorder, *lookupRecorder) {
	t.Helper()
	h := newHarness(t, script, args...)
	kill := &killRecorder{}
	lookup := &lookupRecorder{rt: testCoreRuntime, container: testCoreContainer}
	h.opts.Sandbox = true
	h.opts.Getenv = coreEnv(testCoreLaunchID)
	h.opts.LookupLaunch = lookup.fn
	h.opts.KillLaunch = kill.fn
	return h, kill, lookup
}

func TestRunSandboxOnCoreKillsTheVerifiedRunsLaunchBeforeSignalingTheClient(t *testing.T) {
	cases := []struct {
		name string
		// result is printed by the child; without one only trigger ends the run.
		result string
		// trigger runs once the child's TERM trap is installed.
		trigger func(sigs chan<- os.Signal, cancel context.CancelFunc)
		code    int
	}{
		{name: "past its result", result: resultOK, code: 0},
		{name: "signal before the result", code: 1,
			trigger: func(sigs chan<- os.Signal, _ context.CancelFunc) { sigs <- syscall.SIGINT }},
		{name: "cancelled context", code: 1,
			trigger: func(_ chan<- os.Signal, cancel context.CancelFunc) { cancel() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := `trap 'touch "$1"; exit 0' TERM
sleep 30 >/dev/null 2>&1 &
echo $! > "$2"
`
			if tc.result != "" {
				script += `printf '%s\n' '` + tc.result + `'
`
			}
			script += `wait`
			h, kill, lookup := coreHarness(t, script, "", "")
			marker, grandchild := h.path("termed"), h.path("grandchild")
			h.opts.Argv[len(h.opts.Argv)-2], h.opts.Argv[len(h.opts.Argv)-1] = marker, grandchild
			killOnCleanup(t, grandchild)
			notYetSignaled := func(seam string) func() {
				return func() {
					if fileExists(marker) {
						t.Errorf("the client was sent SIGTERM before %s ran", seam)
					}
				}
			}
			lookup.onCall, kill.onCall = notYetSignaled("LookupLaunch"), notYetSignaled("KillLaunch")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.trigger != nil {
				h.opts.ResultGrace = time.Minute
				sigs := make(chan os.Signal, 1)
				h.opts.Signals = sigs
				go func() {
					waitFor(t, "child to start", func() bool { return fileExists(grandchild) })
					tc.trigger(sigs, cancel)
				}()
			}

			code, _ := h.runCtx(ctx)

			assertExit(t, code, tc.code)
			looked, killed := lookup.snapshot(), kill.snapshot()
			if len(looked) != 1 || looked[0].id != testCoreLaunchID {
				t.Fatalf("LookupLaunch calls = %+v, want one for the environment's launch ID\noutput:\n%s", looked, h.out.String())
			}
			if len(killed) != 1 {
				t.Fatalf("KillLaunch calls = %d, want 1\noutput:\n%s", len(killed), h.out.String())
			}
			c := killed[0]
			if c.rt != testCoreRuntime || c.container != testCoreContainer || c.id != testCoreLaunchID || c.grace != testKillGrace {
				t.Fatalf("KillLaunch got (%q, %q, %q, %s), want the record's runtime and container, the environment's ID and KillGrace",
					c.rt, c.container, c.id, c.grace)
			}
			if bound := testKillGrace + sandbox.CloseKillMargin; looked[0].ctxErr != nil || looked[0].deadline <= 0 || looked[0].deadline > bound {
				t.Fatalf("LookupLaunch context: err %v, deadline in %s; want a live context bounded by %s", looked[0].ctxErr, looked[0].deadline, bound)
			}
			if !c.deadlineAt.Equal(looked[0].deadlineAt) {
				t.Fatalf("KillLaunch deadline %s differs from the lookup's %s, want one shared bound", c.deadlineAt, looked[0].deadlineAt)
			}
			if !fileExists(marker) {
				t.Fatal("the host client was never sent SIGTERM after KillLaunch")
			}
			got := h.out.String()
			if strings.Contains(got, "[cenci] in-container agent") || strings.Contains(got, testCoreLaunchID) {
				t.Fatalf("output = %q, want no stop note and no launch ID", got)
			}
		})
	}
}

func TestRunSandboxOnCoreWithoutAVerifiedLaunchNotesItOnceAndKillsNothing(t *testing.T) {
	const unverified = "the run's Herdr terminal cannot be read"
	cases := []struct {
		name    string
		mutate  func(h *harness, l *lookupRecorder)
		lookups int
		// wantNote must be in the output, wantAbsent must not.
		wantNote, wantAbsent string
	}{
		{name: "missing launch ID", mutate: func(h *harness, _ *lookupRecorder) { h.opts.Getenv = coreEnv("") }},
		{name: "malformed launch ID", wantAbsent: "not-a-launch-id",
			mutate: func(h *harness, _ *lookupRecorder) { h.opts.Getenv = coreEnv("not-a-launch-id") }},
		{name: "unverified launch ID", lookups: 1, wantNote: unverified,
			mutate: func(_ *harness, l *lookupRecorder) { l.err = errors.New(unverified) }},
		{name: "invalid container returned", lookups: 1,
			mutate: func(_ *harness, l *lookupRecorder) { l.container = "my-own-container" }},
		{name: "invalid runtime returned", lookups: 1,
			mutate: func(_ *harness, l *lookupRecorder) { l.rt = "rm" }},
		{name: "no lookup wired", mutate: func(h *harness, _ *lookupRecorder) { h.opts.LookupLaunch = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, kill, lookup := coreHarness(t, lingerAfter(resultOK))
			pidFile := h.path("pid")
			h.opts.Argv = append(h.opts.Argv, pidFile)
			h.opts.ResultGrace = 100 * time.Millisecond
			tc.mutate(h, lookup)

			code, _ := h.run()

			assertExit(t, code, 0)
			got := h.out.String()
			if n := strings.Count(got, notStoppedNote); n != 1 || strings.Contains(got, stopFailedNote) {
				t.Fatalf("output has %d %q lines, want exactly one and no stop failure:\n%s", n, notStoppedNote, got)
			}
			assertContains(t, got, tc.wantNote)
			if strings.Contains(got, testCoreLaunchID) || (tc.wantAbsent != "" && strings.Contains(got, tc.wantAbsent)) {
				t.Fatalf("output renders the launch ID:\n%s", got)
			}
			if looked := lookup.snapshot(); len(looked) != tc.lookups {
				t.Fatalf("LookupLaunch calls = %+v, want %d", looked, tc.lookups)
			}
			if calls := kill.snapshot(); len(calls) != 0 {
				t.Fatalf("KillLaunch called with %+v without a verified launch", calls)
			}
			assertProcessGone(t, readPID(t, pidFile))
		})
	}
}

func TestRunSandboxOnCoreKillFailureIsOneLineWithoutTheLaunchID(t *testing.T) {
	h, kill, _ := coreHarness(t, lingerAfter(resultOK))
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)
	h.opts.ResultGrace = 100 * time.Millisecond
	kill.err = errors.New("process(es) 7 of launch " + testCoreLaunchID + " survived SIGKILL\nre-listing launch " + testCoreLaunchID + ": runtime exec failed")

	code, _ := h.run()

	assertExit(t, code, 0)
	got := h.out.String()
	if n := strings.Count(got, stopFailedNote); n != 1 || strings.Contains(got, notStoppedNote) {
		t.Fatalf("output has %d %q lines, want exactly one:\n%s", n, stopFailedNote, got)
	}
	assertContains(t, got, "survived SIGKILL; re-listing launch ")
	assertContains(t, got, "runtime exec failed\n")
	if strings.Contains(got, testCoreLaunchID) {
		t.Fatalf("output renders the launch ID:\n%s", got)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

// A worker inside tmux keeps using its pane tags, whatever launch ID it was
// given: the harness's LookupLaunch fails the test if called.
func TestRunSandboxInsideTmuxUsesThePaneTagsNotTheRunRecord(t *testing.T) {
	h, kill, _ := sandboxHarness(t, lingerAfter(resultOK))
	pidFile := h.path("pid")
	h.opts.Argv = append(h.opts.Argv, pidFile)
	h.opts.ResultGrace = 100 * time.Millisecond
	h.opts.Getenv = envWithLaunchID(testCoreLaunchID, tmuxEnv)

	code, _ := h.run()

	assertExit(t, code, 0)
	calls := kill.snapshot()
	if len(calls) != 1 || calls[0].rt != "docker" || calls[0].container != testContainer || calls[0].id != testLaunchID {
		t.Fatalf("KillLaunch calls = %+v, want one call from the pane's tags", calls)
	}
	assertProcessGone(t, readPID(t, pidFile))
}

// Either tmux variable selects the pane tags, and a failed tag read never falls
// back to the run record.
func TestRunSandboxWithATmuxVariableNeverFallsBackToTheRunRecord(t *testing.T) {
	only := func(name string) func(h *harness) {
		return func(h *harness) {
			h.opts.Getenv = func(k string) string {
				if k == name {
					return tmuxEnv(k)
				}
				return ""
			}
		}
	}
	cases := map[string]func(h *harness){
		"only TMUX":      only("TMUX"),
		"only TMUX_PANE": only("TMUX_PANE"),
		"listing failed": func(h *harness) {
			h.opts.ListPanes = func(string, string) ([]tmux.PaneProc, error) { return nil, errors.New("no server running") }
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h, kill, _ := sandboxHarness(t, lingerAfter(resultOK))
			pidFile := h.path("pid")
			h.opts.Argv = append(h.opts.Argv, pidFile)
			h.opts.ResultGrace = 100 * time.Millisecond
			mutate(h)
			h.opts.Getenv = envWithLaunchID(testCoreLaunchID, h.opts.Getenv)

			code, _ := h.run()

			assertExit(t, code, 0)
			if n := strings.Count(h.out.String(), notStoppedNote); n != 1 {
				t.Fatalf("output has %d %q lines, want one:\n%s", n, notStoppedNote, h.out.String())
			}
			if calls := kill.snapshot(); len(calls) != 0 {
				t.Fatalf("KillLaunch called with %+v", calls)
			}
			assertProcessGone(t, readPID(t, pidFile))
		})
	}
}

func TestRunWithEmptyArgvExitsTwo(t *testing.T) {
	h := newHarness(t, "")
	h.opts.Argv = nil

	code, _ := h.run()

	assertExit(t, code, 2)
}

// ---- Herdr Core status reports (#2100) ------------------------------------

// The whole report: a state and the client name, nothing else.
const (
	reportPrefix  = "\x1b]7501;"
	reportWorking = reportPrefix + "state=working:app=claude-code\x07"
	reportDone    = reportPrefix + "state=done:app=claude-code\x07"
	reportFailed  = reportPrefix + "state=error:app=claude-code\x07"

	testReportHold = 100 * time.Millisecond
	// wantDefaultHold is the hold a zero ReportHold means.
	wantDefaultHold = 500 * time.Millisecond
)

var reportSequence = regexp.MustCompile(`\x1b\]7501;[^\x07]*\x07`)

// reportsIn returns every report in out, in order, and fails on one that is not
// terminated.
func reportsIn(t *testing.T, out string) []string {
	t.Helper()
	found := reportSequence.FindAllString(out, -1)
	if n := strings.Count(out, reportPrefix); n != len(found) {
		t.Fatalf("%d report introducers but %d whole reports in %q", n, len(found), out)
	}
	return found
}

func assertReports(t *testing.T, out string, want ...string) {
	t.Helper()
	if got := reportsIn(t, out); !slices.Equal(got, want) {
		t.Fatalf("reports = %q, want %q\noutput:\n%q", got, want, out)
	}
}

// emit is a child that prints each line and exits. No line holds a single quote.
func emit(lines ...string) string {
	return `printf '%s\n' '` + strings.Join(lines, `' '`) + `'`
}

func reportHarness(t *testing.T, script string, args ...string) *harness {
	t.Helper()
	h := newHarness(t, script, args...)
	h.opts.Report = true
	h.opts.ReportHold = testReportHold
	return h
}

// reportCases are the ways a run can end, shared by the tests that need each.
var reportCases = []struct {
	name string
	argv []string // replaces the script when set
	// script is the agent, run by /bin/sh.
	script string
	code   int
	want   []string
}{
	{name: "success result", script: emit(resultOK), code: 0, want: []string{reportWorking, reportDone}},
	{name: "error result", script: emit(resultErr), code: 1, want: []string{reportWorking, reportFailed}},
	{name: "success then error result", script: emit(resultOK, resultErr), code: 1, want: []string{reportWorking, reportDone, reportFailed}},
	{name: "repeated success result", script: emit(resultOK, resultOK), code: 0, want: []string{reportWorking, reportDone}},
	{name: "stream ends without a result", script: `echo 'plain progress'; exit 3`, code: 1, want: []string{reportWorking, reportFailed}},
	{name: "output closed without a result", script: `exec >&-; exec sleep 30`, code: 1, want: []string{reportWorking, reportFailed}},
	{name: "agent cannot start", argv: []string{"/nonexistent/cenci-test-agent"}, code: 1, want: []string{reportFailed}},
}

func TestRunReportsWorkingThenEachChangedOutcome(t *testing.T) {
	for _, tc := range reportCases {
		t.Run(tc.name, func(t *testing.T) {
			h := reportHarness(t, tc.script)
			if tc.argv != nil {
				h.opts.Argv = tc.argv
			}

			code, _ := h.run()

			assertExit(t, code, tc.code)
			assertReports(t, h.out.String(), tc.want...)
		})
	}
}

// working is reported while the agent runs, ahead of anything it prints, and
// the outcome when the result arrives rather than when the run ends. A signal
// after a success result keeps the completed turn.
func TestRunReportsAtStartAndAtTheResultWhileTheAgentStillRuns(t *testing.T) {
	const initLine = `{"type":"system","subtype":"init","session_id":"s1","model":"m1"}`
	h := reportHarness(t, `echo $$ > "$1"; printf '%s\n' '`+initLine+`'; while [ ! -e "$2" ]; do sleep 0.02; done; printf '%s\n' '`+resultOK+`'; exec sleep 30`, "", "")
	pidFile, gate := h.path("pid"), h.path("gate")
	h.opts.Argv[len(h.opts.Argv)-2], h.opts.Argv[len(h.opts.Argv)-1] = pidFile, gate
	h.opts.ResultGrace = time.Minute
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs
	killOnCleanup(t, pidFile)

	done := make(chan int, 1)
	go func() { done <- Run(context.Background(), h.opts) }()

	waitFor(t, "the rendered init line", func() bool { return strings.Contains(h.out.String(), "[start] session s1") })
	assertReports(t, h.out.String(), reportWorking)
	if got := h.out.String(); !strings.HasPrefix(got, reportWorking) {
		t.Fatalf("output = %q, want the working report ahead of the agent's output", got)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the completed turn report", func() bool { return strings.Contains(h.out.String(), reportDone) })
	select {
	case code := <-done:
		t.Fatalf("Run returned %d, want the outcome reported while the agent still runs", code)
	default:
	}
	if got := h.out.String(); strings.Index(got, "[result] success") > strings.Index(got, reportDone) {
		t.Fatalf("output = %q, want the outcome after the rendered result", got)
	}

	sigs <- syscall.SIGINT
	select {
	case code := <-done:
		assertExit(t, code, 0)
	case <-time.After(runLimit):
		t.Fatalf("Run did not return within %s after the signal", runLimit)
	}
	assertReports(t, h.out.String(), reportWorking, reportDone)
}

func TestRunReportsAFailureAndNoCompletedTurnForASignalBeforeAResult(t *testing.T) {
	h := reportHarness(t, `echo $$ > "$1"; exec sleep 30`, "")
	pidFile := h.path("pid")
	h.opts.Argv[len(h.opts.Argv)-1] = pidFile
	h.opts.ResultGrace = time.Minute
	sigs := make(chan os.Signal, 1)
	h.opts.Signals = sigs

	go func() {
		waitFor(t, "child to start", func() bool { return fileExists(pidFile) })
		sigs <- syscall.SIGHUP
	}()
	code, _ := h.run()

	assertExit(t, code, 1)
	assertReports(t, h.out.String(), reportWorking, reportFailed)
}

// Report is off when the formatter's output is not a Core terminal.
func TestRunWritesNoReportWithReportingOff(t *testing.T) {
	for _, tc := range reportCases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.script)
			if tc.argv != nil {
				h.opts.Argv = tc.argv
			}

			code, _ := h.run()

			assertExit(t, code, tc.code)
			for stream, got := range map[string]string{"stdout": h.out.String(), "stderr": h.errb.String()} {
				if strings.Contains(got, reportPrefix) {
					t.Fatalf("%s = %q, want no status report", stream, got)
				}
			}
		})
	}
}

func TestRunReportCarriesOnlyTheStateAndTheClientName(t *testing.T) {
	h := reportHarness(t, emit(
		// Agent text that spells a report: the renderer strips ESC and BEL.
		`{"type":"assistant","message":{"content":[{"type":"text","text":"secret-assistant \u001b]7501;state=done:app=claude-code\u0007"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"secret-tool-command"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"secret-tool-error"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"secret-success-result"}`,
		`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"secret-error-result"}`,
	))

	code, _ := h.run()

	assertExit(t, code, 1)
	got := h.out.String()
	// The distinctive text did reach the output, so the check below can fail.
	for _, text := range []string{"secret-assistant", "secret-tool-command", "secret-tool-error", "secret-error-result"} {
		assertContains(t, got, text)
	}
	assertReports(t, got, reportWorking, reportDone, reportFailed)
}

// rejectReports is a Stdout whose report writes, and only those, fail.
type rejectReports struct {
	out      syncBuf
	mu       sync.Mutex
	rejected []string
}

func (w *rejectReports) Write(p []byte) (int, error) {
	if !strings.Contains(string(p), reportPrefix) {
		return w.out.Write(p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rejected = append(w.rejected, string(p))
	return 0, errors.New("report write failed")
}

func TestRunAFailedReportWriteChangesNeitherTheExitCodeNorTheOutput(t *testing.T) {
	for _, tc := range reportCases {
		t.Run(tc.name, func(t *testing.T) {
			plain := newHarness(t, tc.script)
			failing := reportHarness(t, tc.script)
			if tc.argv != nil {
				plain.opts.Argv, failing.opts.Argv = tc.argv, tc.argv
			}
			w := &rejectReports{}
			failing.opts.Stdout = w

			wantCode, _ := plain.run()
			code, _ := failing.run()

			assertExit(t, code, wantCode)
			if got, want := w.out.String(), plain.out.String(); got != want {
				t.Fatalf("output with failing report writes = %q, want %q", got, want)
			}
			if got, want := failing.errb.String(), plain.errb.String(); got != want {
				t.Fatalf("stderr with failing report writes = %q, want %q", got, want)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			// Each report is one write of exactly the sequence.
			if !slices.Equal(w.rejected, tc.want) {
				t.Fatalf("report writes = %q, want %q", w.rejected, tc.want)
			}
		})
	}
}

// reportClock is a Stdout that remembers when the last report was written.
type reportClock struct {
	out  syncBuf
	mu   sync.Mutex
	last time.Time
}

func (w *reportClock) Write(p []byte) (int, error) {
	if strings.Contains(string(p), reportPrefix) {
		w.mu.Lock()
		w.last = time.Now()
		w.mu.Unlock()
	}
	return w.out.Write(p)
}

func (w *reportClock) lastReport() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

// Core clears the status when the program exits, so the last report has to be
// readable for a while first.
func TestRunReturnsNoSoonerThanTheHoldAfterItsLastReport(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		hold time.Duration
		want time.Duration
	}{
		{name: "after a result", hold: 700 * time.Millisecond, want: 700 * time.Millisecond},
		{name: "after a start failure", argv: []string{"/nonexistent/cenci-test-agent"}, hold: 700 * time.Millisecond, want: 700 * time.Millisecond},
		{name: "zero means the default", hold: 0, want: wantDefaultHold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := reportHarness(t, emit(resultOK))
			if tc.argv != nil {
				h.opts.Argv = tc.argv
			}
			h.opts.ReportHold = tc.hold
			w := &reportClock{}
			h.opts.Stdout = w

			h.run()
			returned := time.Now()

			last := w.lastReport()
			if last.IsZero() {
				t.Fatalf("no report was written: %q", w.out.String())
			}
			if age := returned.Sub(last); age < tc.want || age > tc.want+time.Second {
				t.Fatalf("Run returned %s after its last report, want %s to %s", age, tc.want, tc.want+time.Second)
			}
		})
	}
}

// The hold is the age of the last report, not a sleep added to every run.
func TestRunAddsNoHoldWhenTheAgentOutlastsIt(t *testing.T) {
	h := reportHarness(t, emit(resultOK)+`; exec sleep 1.5`)
	h.opts.ResultGrace = time.Minute
	h.opts.ReportHold = 1200 * time.Millisecond

	code, elapsed := h.run()

	assertExit(t, code, 0)
	assertReports(t, h.out.String(), reportWorking, reportDone)
	if elapsed > 2400*time.Millisecond {
		t.Fatalf("took %s for a 1.5s agent: the hold was added after the agent exited", elapsed)
	}
}

func TestRunAddsNoWaitWithReportingOff(t *testing.T) {
	h := newHarness(t, emit(resultOK))
	h.opts.ReportHold = 10 * time.Second

	code, elapsed := h.run()

	assertExit(t, code, 0)
	if elapsed > 5*time.Second {
		t.Fatalf("took %s with reporting off, want no hold", elapsed)
	}
}
