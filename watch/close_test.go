package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc/windowproctest"
)

// -- close subcommand (ticket #314) ------------------------------------------

// emptyStateHome returns an environment whose XDG_STATE_HOME points at an
// empty temp directory. `cenci close` consults `cenci babysit`'s state files
// there before killing a window (#787), so any test asserting a close/skip
// decision must isolate itself from a real supervisor that happens to be
// running on the dev machine — same discipline as the ambient daemon-socket
// isolation in watch/docs/test-isolation.md.
func emptyStateHome(t *testing.T) []string {
	t.Helper()
	return append(os.Environ(), "XDG_STATE_HOME="+t.TempDir())
}

// startCloseIPCServer starts a real ipc.Server on a temp socket and
// broadcasts snapshot to it, giving a `close` test a live daemon socket to
// query without needing a real tmux binary — shared by every test below that
// exercises `close`/`close --dry-run` against a crafted window snapshot.
// Cleanup is registered via t.Cleanup; the two sleeps give the accept
// goroutine and the broadcast time to land before the close subcommand
// connects.
func startCloseIPCServer(t *testing.T, snapshot ipc.StateSnapshot) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "close.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	srv.Broadcast(snapshot)
	time.Sleep(20 * time.Millisecond)
	return socket
}

// installCloseFakes is windowproctest.Install with git, alone, appended to the
// fakes' PATH: `close` asks it for the repository, and fails when it cannot run.
func installCloseFakes(t *testing.T, spec windowproctest.Spec) *windowproctest.Fakes {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	fakes := windowproctest.Install(t, spec)
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+dir)
	return fakes
}

// TestClose_UnreachableDaemon_ErrorsExit1_NoKill locks in the hard fail-safe:
// when the daemon socket cannot be reached, `close` exits 1 and never reports
// a closed window (i.e. it never reached a tmux call).
func TestClose_UnreachableDaemon_ErrorsExit1_NoKill(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "nope.sock")

	cmd := exec.Command(binaryPath, "close", "42", "--socket", socket)
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit code = %d, want 1\n%s", exitErr.ExitCode(), output)
	}
	if strings.Contains(string(output), "closed ") {
		t.Errorf("output must not report any closed window when the daemon is unreachable, got:\n%s", output)
	}
}

func TestClose_MissingArg_Exits2(t *testing.T) {
	cmd := exec.Command(binaryPath, "close")
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
}

func TestClose_TrailingUnexpectedArg_Exits2(t *testing.T) {
	cmd := exec.Command(binaryPath, "close", "42", "unexpected")
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
}

// TestClose_DryRun_PrintsCloseAndSkipDecisions drives `close --dry-run`
// against a real ipc.Server broadcasting a crafted snapshot with one
// non-busy and one busy window sharing the same ticket-number prefix, and
// asserts the decision lines without ever requiring a real tmux binary
// (--dry-run never calls the killer).
func TestClose_DryRun_PrintsCloseAndSkipDecisions(t *testing.T) {
	socket := startCloseIPCServer(t, ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "done", PaneID: "%77"},
			{Session: "sess-a", WindowIndex: "1", WindowName: "77-review", Status: "running", PaneID: "%78"},
		},
	})

	cmd := exec.Command(binaryPath, "close", "77", "--dry-run", "--socket", socket)
	cmd.Env = emptyStateHome(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("close --dry-run: %v\n%s", err, output)
	}

	if !strings.Contains(string(output), "would close 77-implement") {
		t.Errorf("output missing would-close line for done window, got:\n%s", output)
	}
	if !strings.Contains(string(output), "skip 77-review") {
		t.Errorf("output missing skip line for running window, got:\n%s", output)
	}
	if strings.Contains(string(output), "closed 77-implement") {
		t.Errorf("--dry-run must never print an actual 'closed' line, got:\n%s", output)
	}
	// #522: the skip line must communicate that the close will be retried
	// automatically at session end, not just "use --force to close now".
	if !strings.Contains(string(output), "will retry automatically") {
		t.Errorf("skip line should communicate automatic retry at session end, got:\n%s", output)
	}
}

// TestClose_BabysitSupervisedWindow_SkippedAndForceable drives the whole
// #787 guard end to end against the real binary: a supervisor state file on
// disk that owns a PR closing ticket 77 with CI not green must make
// `cenci close 77` report a babysit skip instead of killing the window (the
// killer is never reached, so no tmux binary is required), while `--force`
// bypasses the guard.
func TestClose_BabysitSupervisedWindow_SkippedAndForceable(t *testing.T) {
	socket := startCloseIPCServer(t, ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "done", PaneID: "%77"},
		},
	})

	// A supervisor paused for human input records PID 0 but is still working
	// on the PR — that state blocks the close without needing a live process.
	stateHome := t.TempDir()
	stateDir := filepath.Join(stateHome, "cenci", "babysit")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	state := `{"schemaVersion":1,"pr":"790","repo":"o/r","agent":"claude","closingIssues":[77],"ciStatus":"pending","status":"needs-input"}`
	if err := os.WriteFile(filepath.Join(stateDir, "abc123-790.json"), []byte(state), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binaryPath, args...)
		cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+stateHome)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("close %v: %v\n%s", args, err, output)
		}
		return string(output)
	}

	for _, args := range [][]string{
		{"close", "77", "--socket", socket},
		{"close", "77", "--dry-run", "--socket", socket},
	} {
		output := run(args...)
		wantLine := "skip 77-implement (sess-a:0): babysit supervising PR #790, CI not green — will close once CI passes (or use --force now)"
		if !strings.Contains(output, wantLine) {
			t.Errorf("%v: output missing the babysit skip line\n want: %s\n  got:\n%s", args, wantLine, output)
		}
		if strings.Contains(output, "closed 77-implement") || strings.Contains(output, "would close 77-implement") {
			t.Errorf("%v: a babysit-guarded window must never be reported as closed, got:\n%s", args, output)
		}
	}

	// --force bypasses the guard and targets the selected pane throughout
	// shutdown. Install only fake binaries so this cannot touch ambient tmux.
	fakes := installCloseFakes(t, windowproctest.Spec{ListGone: true})
	cmd := exec.Command(binaryPath, "close", "77", "--force", "--socket", socket)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+stateHome)
	forced, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("forced close: %v\n%s", err, forced)
	}
	if strings.Contains(string(forced), "babysit supervising") {
		t.Errorf("--force must bypass the babysit guard, got:\n%s", forced)
	}
	wantCalls := []string{"tmux list-panes -t %77 -F " + windowproctest.OwnedFormatToken, "tmux kill-window -t %77"}
	if got := fakes.Calls(t); !slices.Equal(got, wantCalls) {
		t.Errorf("forced close calls = %v, want %v", got, wantCalls)
	}
}

// A refused state file never clears by itself: its skip line names --force and
// promises no later close (#1985).
func TestClose_RefusedBabysitState_SkipNamesForceAndPromisesNothing(t *testing.T) {
	socket := startCloseIPCServer(t, ipc.StateSnapshot{Windows: []ipc.WindowState{
		{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "done", PaneID: "%77"},
	}})
	stateHome := t.TempDir()
	stateDir := filepath.Join(stateHome, "cenci", "babysit")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(stateHome, filepath.Join(stateDir, "abc123-790.json")); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binaryPath, "close", "77", "--dry-run", "--socket", socket)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+stateHome)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("close: %v\n%s", err, output)
	}
	got := string(output)
	if !strings.Contains(got, "skip 77-implement (sess-a:0): babysit state refused") || !strings.Contains(got, " — use --force to close it now") {
		t.Errorf("output missing the refused-state skip line naming --force, got:\n%s", got)
	}
	if strings.Contains(got, "will close once CI passes") {
		t.Errorf("a refused state file must not promise a later close, got:\n%s", got)
	}
}

// P28 against the real binary (#1430): a window the snapshot records on
// tmux-<uid>/cenci is closed with `-S` to that socket on its pane listing and
// its kill-window, and a window recorded with no socket is closed with no `-S`.
func TestClose_TargetsTheWindowsRecordedSocket(t *testing.T) {
	recorded := fmt.Sprintf("/tmp/tmux-%d/cenci", os.Getuid())
	for _, tc := range []struct {
		name       string
		tmuxSocket string
		wantCalls  []string
	}{
		{
			"recorded socket",
			recorded,
			[]string{
				"tmux -S " + recorded + " list-panes -t %77 -F " + windowproctest.OwnedFormatToken,
				"tmux -S " + recorded + " kill-window -t %77",
			},
		},
		{
			"no recorded socket",
			"",
			[]string{"tmux list-panes -t %77 -F " + windowproctest.OwnedFormatToken, "tmux kill-window -t %77"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startCloseIPCServer(t, ipc.StateSnapshot{
				Windows: []ipc.WindowState{
					{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "done", PaneID: "%77", Socket: tc.tmuxSocket},
				},
			})
			fakes := installCloseFakes(t, windowproctest.Spec{ListGone: true})
			cmd := exec.Command(binaryPath, "close", "77", "--socket", socket)
			cmd.Env = emptyStateHome(t)

			output, err := cmd.CombinedOutput()

			if err != nil {
				t.Fatalf("close: %v\n%s", err, output)
			}
			if got := fakes.Calls(t); !slices.Equal(got, tc.wantCalls) {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.wantCalls, "\n"))
			}
		})
	}
}

// P14 and P38 against the real binary (#1433): one snapshot holds windows on the
// cenci server and on the user's default server, so `cenci close <number>`
// resolves each on the server it is recorded on. 40-implement (cenci) and
// 40-refine (default) share the number, and each is listed and killed with `-S`
// to its own socket; 400-implement shares only the digits' prefix and is never
// touched.
func TestClose_ResolvesWindowsOnEachRecordedServer(t *testing.T) {
	cenciSocket := fmt.Sprintf("/tmp/tmux-%d/cenci", os.Getuid())
	defaultSocket := fmt.Sprintf("/tmp/tmux-%d/default", os.Getuid())
	socket := startCloseIPCServer(t, ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "cenci", WindowIndex: "1", WindowName: "40-implement", Status: "done", PaneID: "%40", Socket: cenciSocket},
			{Session: "main", WindowIndex: "2", WindowName: "40-refine", Status: "done", PaneID: "%41", Socket: defaultSocket},
			{Session: "cenci", WindowIndex: "3", WindowName: "400-implement", Status: "done", PaneID: "%42", Socket: cenciSocket},
		},
	})
	fakes := installCloseFakes(t, windowproctest.Spec{ListGone: true})
	cmd := exec.Command(binaryPath, "close", "40", "--socket", socket)
	cmd.Env = emptyStateHome(t)

	output, err := cmd.CombinedOutput()

	if err != nil {
		t.Fatalf("close: %v\n%s", err, output)
	}
	wantCalls := []string{
		"tmux -S " + cenciSocket + " list-panes -t %40 -F " + windowproctest.OwnedFormatToken,
		"tmux -S " + cenciSocket + " kill-window -t %40",
		"tmux -S " + defaultSocket + " list-panes -t %41 -F " + windowproctest.OwnedFormatToken,
		"tmux -S " + defaultSocket + " kill-window -t %41",
	}
	if got := fakes.Calls(t); !slices.Equal(got, wantCalls) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantCalls, "\n"))
	}
	for _, line := range []string{"closed 40-implement (cenci:1)", "closed 40-refine (main:2)"} {
		if !strings.Contains(string(output), line) {
			t.Errorf("output missing %q, got:\n%s", line, output)
		}
	}
	if strings.Contains(string(output), "400-implement") {
		t.Errorf("close 40 must not match 400-implement, got:\n%s", output)
	}
}

// TestClose_ArmingZeroChecksWindow_GraceBounded covers two #924 additions at
// once against the real binary: a supervisor recorded as "arming" (PID 0, no
// process to check) now counts as live, and an "unknown" CI verdict blocks
// only inside the settle grace -- a fresh checksAbsentSince still blocks the
// close, while one already past checksSettleGrace (10m) allows it.
func TestClose_ArmingZeroChecksWindow_GraceBounded(t *testing.T) {
	for _, tc := range []struct {
		name              string
		checksAbsentSince time.Time
		wantBlocks        bool
	}{
		{"fresh clock blocks", time.Now().UTC().Add(-2 * time.Minute), true},
		{"past-grace clock allows", time.Now().UTC().Add(-11 * time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startCloseIPCServer(t, ipc.StateSnapshot{
				Windows: []ipc.WindowState{
					{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "done", PaneID: "%77"},
				},
			})

			stateHome := t.TempDir()
			stateDir := filepath.Join(stateHome, "cenci", "babysit")
			if err := os.MkdirAll(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			state := `{"schemaVersion":2,"pr":"790","repo":"o/r","agent":"claude","closingIssues":[77],"ciStatus":"unknown","status":"arming","pid":0,"updatedAt":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","checksAbsentSince":"` + tc.checksAbsentSince.Format(time.RFC3339Nano) + `"}`
			if err := os.WriteFile(filepath.Join(stateDir, "abc123-790.json"), []byte(state), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(binaryPath, "close", "77", "--dry-run", "--socket", socket)
			cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+stateHome)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("close --dry-run: %v\n%s", err, output)
			}

			if tc.wantBlocks {
				wantLine := "skip 77-implement (sess-a:0): babysit supervising PR #790, CI not green — will close once CI passes (or use --force now)"
				if !strings.Contains(string(output), wantLine) {
					t.Errorf("output missing the babysit skip line for an arming PID-0 supervisor within the settle grace\n want: %s\n  got:\n%s", wantLine, output)
				}
			} else {
				if !strings.Contains(string(output), "would close 77-implement") {
					t.Errorf("output missing the would-close line once the settle grace has elapsed, got:\n%s", output)
				}
				if strings.Contains(string(output), "babysit supervising") {
					t.Errorf("a checksAbsentSince past the settle grace must not block, got:\n%s", output)
				}
			}
		})
	}
}

// TestClose_NoMatches_EmptyStdoutExit0 locks in the quieted no-op output
// (#522): a target that matches zero windows must produce no stdout and
// exit 0 -- replacing the old `no matching windows for %q` line, which
// lazyboards surfaced as a spurious "warning" for a legitimate no-op (there
// is nothing actionable to report).
func TestClose_NoMatches_EmptyStdoutExit0(t *testing.T) {
	socket := startCloseIPCServer(t, ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{Session: "sess-a", WindowIndex: "0", WindowName: "99-other", Status: "done", PaneID: "%99"},
		},
	})

	cmd := exec.Command(binaryPath, "close", "42", "--socket", socket)
	cmd.Env = emptyStateHome(t)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("close with zero matches: unexpected error/exit code: %v\n%s", err, output)
	}
	if len(output) != 0 {
		t.Errorf("expected empty stdout for zero matches, got:\n%s", output)
	}
}

// -- Herdr runs (#1744) --------------------------------------------------------

const (
	herdrKillCall = " kill " + runsAddress
	stoppedLine   = "closed 42-refine (t1a): the run's terminal was stopped and its exit is proven; still listed, remove it with herdr-core rm t1a\n"
	oneLeftOpen   = "cenci close: 1 Herdr run left open\n"
)

// herdrClose is a runsFixture whose seeded Herdr run (acme/widgets refine #42 at
// t1a) can be closed: a checkout to run in and a Core stub whose kill ends the
// terminal process and reports the terminal finished afterwards.
// The file at report, when it exists, holds the state the terminal reports.
type herdrClose struct {
	*runsFixture
	repo, ended, report, id string
}

func newHerdrClose(t *testing.T) *herdrClose {
	t.Helper()
	f := newRunsFixture(t, true)
	c := &herdrClose{runsFixture: f, repo: initGitRemote(t, "https://github.com/acme/widgets.git"), ended: filepath.Join(t.TempDir(), "ended"), report: filepath.Join(t.TempDir(), "report"), id: f.handle()}
	f.core(fmt.Sprintf(`case "$1" in
get) state=live; [ -f %[1]s ] && state=finished
	report=done; [ -f %[4]s ] && read -r report < %[4]s
	printf '{"address":"t1a","name":"42-refine","pid":%[2]d,"created_ms":%[3]d,"state":"%%s","status":{"state":"%%s"}}' "$state" "$report";;
kill) kill %[2]d; : > %[1]s;;
*) exit 1;;
esac`, exectest.ShellQuote(c.ended), f.helperPid, int64(runsCreatedMs), exectest.ShellQuote(c.report)))
	return c
}

// herdrRow is the daemon's published row of the seeded run.
func herdrRow(status string) ipc.WindowState {
	return ipc.WindowState{WindowName: "42-refine", HerdrTerminal: runsAddress, Owned: "herdr", OwnedStatus: status, RepoKey: herdr.RepoKey("acme/widgets")}
}

// closeIn runs `cenci close` with args in dir against a daemon publishing rows.
func (c *herdrClose) closeIn(dir string, rows []ipc.WindowState, args ...string) cliResult {
	c.t.Helper()
	return c.closeOn(dir, startCloseIPCServer(c.t, ipc.StateSnapshot{Windows: rows}), args...)
}

func (c *herdrClose) closeOn(dir, socket string, args ...string) cliResult {
	c.t.Helper()
	cmd := c.command(nil, append(append([]string{"close"}, args...), "--socket", socket)...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(cmd.Env, func(e string) bool { return strings.HasPrefix(e, "GIT_") })
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "CENCI_SOCKET_DIR="+filepath.Join(c.state, "sock"))
	return c.result(cmd)
}

// assertClose fails unless the result is exactly this, the Core got kills kill
// calls, never an rm, and no record changed.
func (c *herdrClose) assertClose(got, want cliResult, kills int, records map[string]string) {
	c.t.Helper()
	if got != want {
		c.t.Errorf("close = %+v\nwant    %+v", got, want)
	}
	if calls := c.logLines(herdrKillCall); len(calls) != kills {
		c.t.Errorf("kill calls = %q, want %d", calls, kills)
	}
	if calls := c.logLines(" rm "); len(calls) != 0 {
		c.t.Errorf("a terminal was removed: %q", calls)
	}
	if after := c.records(); !reflect.DeepEqual(after, records) {
		c.t.Errorf("the records changed:\n%v\nwant\n%v", after, records)
	}
}

// endProcess kills the terminal process and waits until it reads as gone.
func (c *herdrClose) endProcess() {
	c.t.Helper()
	if err := syscall.Kill(c.helperPid, syscall.SIGKILL); err != nil {
		c.t.Fatal(err)
	}
	for range 200 {
		if _, alive := capacity.ProbeProcess(c.helperPid); !alive {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.t.Fatal("the terminal process did not end")
}

func TestClose_HerdrClosed(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42")

	c.assertClose(got, cliResult{stdout: stoppedLine}, 1, before)
}

func TestClose_HerdrRetained(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()
	rows := []ipc.WindowState{herdrRow("working")}

	got := c.closeIn(c.repo, rows, "42")

	c.assertClose(got, cliResult{
		stdout: "retained 42-refine (t1a): the run is working or has background tasks running — cenci runs stop " + c.id + ", or use --force\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
	c.assertClose(c.closeIn(c.repo, rows, "42", "--force"), cliResult{stdout: stoppedLine}, 1, before)
}

// reportsAt sets the state the Core stub reports for the terminal.
func (c *herdrClose) reportsAt(state string) {
	c.t.Helper()
	if err := os.WriteFile(c.report, []byte(state+"\n"), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// The published statuses that may be closed are turn complete, workflow
// complete, interrupted and failed (Core reports error for that one). Every
// other status, and no row at all, keeps the run, whatever Core reports.
func TestClose_HerdrOwnedStatus(t *testing.T) {
	// Short names: the fixture's socket path holds the test's name.
	for _, tc := range []struct {
		name, status, report string
		noRow, closed        bool
	}{
		{name: "turn", status: "turn complete", report: "done", closed: true},
		{name: "workflow", status: "workflow complete", report: "done", closed: true},
		{name: "interrupted", status: "interrupted", report: "idle", closed: true},
		{name: "failed", status: "failed", report: "error", closed: true},
		{name: "working", status: "working", report: "done"},
		{name: "waiting", status: "waiting for input", report: "done"},
		{name: "escalated", status: "escalated", report: "done"},
		{name: "unknown", status: "unknown", report: "done"},
		{name: "empty", status: "", report: "done"},
		{name: "resting", status: "resting", report: "done"},
		{name: "no row", noRow: true, report: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newHerdrClose(t)
			c.reportsAt(tc.report)
			before := c.records()
			var rows []ipc.WindowState
			if !tc.noRow {
				rows = []ipc.WindowState{herdrRow(tc.status)}
			}

			got := c.closeIn(c.repo, rows, "42")

			if tc.closed {
				c.assertClose(got, cliResult{stdout: stoppedLine}, 1, before)
				return
			}
			if !strings.HasPrefix(got.stdout, "retained 42-refine (t1a): ") {
				t.Errorf("stdout = %q, want the retained line", got.stdout)
			}
			c.assertClose(got, cliResult{stdout: got.stdout, stderr: oneLeftOpen, code: 1}, 0, before)
		})
	}
}

// The daemon still publishes a finished turn of a run that has resumed, while
// Core does not report the terminal done, idle or error.
func TestClose_HerdrNotIdle(t *testing.T) {
	for _, report := range []string{"working", "blocked", ""} {
		t.Run(report, func(t *testing.T) {
			c := newHerdrClose(t)
			c.reportsAt(report)
			before := c.records()
			rows := []ipc.WindowState{herdrRow("turn complete")}

			got := c.closeIn(c.repo, rows, "42")

			c.assertClose(got, cliResult{
				stdout: "retained 42-refine (t1a): the run's Herdr terminal does not report done, idle or error, so nothing was stopped — cenci runs stop " + c.id + ", or use --force\n",
				stderr: oneLeftOpen, code: 1,
			}, 0, before)
			c.assertClose(c.closeIn(c.repo, rows, "42", "--force"), cliResult{stdout: stoppedLine}, 1, before)
		})
	}
}

func TestClose_HerdrUnverified(t *testing.T) {
	c := newHerdrClose(t)
	c.core("exit 1")
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42", "--force")

	if !strings.HasPrefix(got.stdout, "unverified 42-refine (t1a): ") || !strings.HasSuffix(got.stdout, " — cenci runs stop "+c.id+"\n") {
		t.Errorf("stdout = %q, want the unverified line naming the handle and no --force", got.stdout)
	}
	c.assertClose(got, cliResult{stdout: got.stdout, stderr: oneLeftOpen, code: 1}, 0, before)
}

// breakStore adds a record that cannot be read.
func (c *herdrClose) breakStore() {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, strings.Repeat("a", 64)+".json"), []byte("{not json"), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// `cenci runs stop` refuses every handle while any record is unreadable, so the
// line of a run names it together with that condition.
func TestClose_HerdrUnreadableStoreNamesStopWithItsCondition(t *testing.T) {
	c := newHerdrClose(t)
	c.breakStore()
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42", "--force")

	c.assertClose(got, cliResult{
		stdout: "unverified 42-refine (t1a): a record in the store cannot be read, so no run can be stopped — cenci runs stop " + c.id + " once the unreadable record is repaired or removed\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
	// An unreadable record of another key is not a run of this repository.
	c.assertClose(c.closeIn(c.repo, nil, "99"), cliResult{}, 0, before)
}

// A run still starting has a handle and no confirmed terminal, which `cenci runs
// stop` needs.
func TestClose_HerdrStillStarting(t *testing.T) {
	c := newHerdrClose(t)
	start, _ := capacity.ProbeProcess(os.Getpid())
	res, err := refinerun.New(c.dir, refinerun.Options{}).Reserve(context.Background(),
		refinerun.Key{Repo: "acme/widgets", Issue: 44, Workflow: "refine"},
		refinerun.Launch{Backend: refinerun.BackendHerdr, LaunchID: strings.Repeat("4", 32), LauncherPID: os.Getpid(), LauncherStart: start})
	if err != nil || res.State != refinerun.Fresh {
		t.Fatalf("Reserve: %v %v", res.State, err)
	}
	var handle string
	for _, row := range decodeRows(t, c.runs("ls", "--json").stdout) {
		if row.Number == 44 && row.Handle != nil {
			handle = *row.Handle
		}
	}
	if handle == "" {
		t.Fatal("the reservation has no handle")
	}
	before := c.records()
	stop := " — cenci runs stop " + handle + " once the run has a confirmed terminal\n"

	c.assertClose(c.closeIn(c.repo, nil, "44", "--force"), cliResult{
		stdout: "retained 44-refine: the reserving launcher is still running" + stop,
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
	c.assertClose(c.closeIn(t.TempDir(), nil, "44"), cliResult{
		stdout: "retained 44-refine: not run inside a GitHub repository, so the run is not stopped" + stop,
		stderr: oneLeftOpen, code: 1,
	}, 0, before)

	c.breakStore()
	c.assertClose(c.closeIn(c.repo, nil, "44"), cliResult{
		stdout: "retained 44-refine: the reserving launcher is still running — cenci runs stop " + handle + " once the unreadable record is repaired or removed and the run has a confirmed terminal\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, c.records())
}

// Outside a repository an unreadable record may be the run asked for, so it is
// reported even when no run matches.
func TestClose_HerdrUnreadableStoreOutsideARepository(t *testing.T) {
	c := newHerdrClose(t)
	c.breakStore()
	before := c.records()
	dir := t.TempDir()
	const unknown = "unverified unknown run: not run inside a GitHub repository and a record in the store cannot be read, so a run may be open — cenci runs ls\n"

	c.assertClose(c.closeIn(dir, nil, "99"), cliResult{stdout: unknown, stderr: oneLeftOpen, code: 1}, 0, before)
	c.assertClose(c.closeIn(dir, nil, "99", "--dry-run"), cliResult{stdout: "would be " + unknown}, 0, before)
	c.assertClose(c.closeIn(dir, nil, "42"), cliResult{
		stdout: "retained 42-refine (t1a): not run inside a GitHub repository, so the run is not stopped — cenci runs stop " + c.id + " once the unreadable record is repaired or removed\n" + unknown,
		stderr: "cenci close: 2 Herdr runs left open\n", code: 1,
	}, 0, before)
}

func TestClose_HerdrDryRun(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42", "--dry-run")
	c.assertClose(got, cliResult{stdout: "would be closed 42-refine (t1a): the run's terminal is verified and can be stopped\n"}, 0, before)

	got = c.closeIn(c.repo, []ipc.WindowState{herdrRow("waiting for input")}, "42", "--dry-run")
	c.assertClose(got, cliResult{stdout: "would be retained 42-refine (t1a): the run is waiting for input — cenci runs stop " + c.id + ", or use --force\n"}, 0, before)
}

func TestClose_HerdrEndedStillListed(t *testing.T) {
	c := newHerdrClose(t)
	c.endProcess()
	if err := os.WriteFile(c.ended, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := c.records()

	got := c.closeIn(c.repo, nil, "42")

	c.assertClose(got, cliResult{stdout: "closed 42-refine (t1a): the run had already ended; still listed, remove it with herdr-core rm t1a\n"}, 0, before)
}

// No matching window or run, an ended run whose terminal is gone and another
// repository's run of the same number are all silent no-ops.
func TestClose_HerdrNothingToClose(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	c.assertClose(c.closeIn(c.repo, nil, "99"), cliResult{}, 0, before)
	other := initGitRemote(t, "https://github.com/acme/gadgets.git")
	c.assertClose(c.closeIn(other, []ipc.WindowState{herdrRow("turn complete")}, "42", "--force"), cliResult{}, 0, before)

	c.endProcess()
	c.core("exit 3")
	c.assertClose(c.closeIn(c.repo, nil, "42"), cliResult{}, 0, before)
}

func TestClose_HerdrOutsideARepository(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	got := c.closeIn(t.TempDir(), []ipc.WindowState{herdrRow("turn complete")}, "42", "--force")

	c.assertClose(got, cliResult{
		stdout: "retained 42-refine (t1a): not run inside a GitHub repository, so the run is not stopped — cenci runs stop " + c.id + "\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)

	// A kept shell (another process at the run's address) still names the handle,
	// but not `cenci runs stop`, which refuses it.
	c.core(fmt.Sprintf(`printf '{"address":"t1a","name":"42-refine","pid":%d,"created_ms":%d,"state":"live"}'`, c.helperPid+1, int64(runsCreatedMs)))
	c.assertClose(c.closeIn(t.TempDir(), nil, "42", "--force"), cliResult{
		stdout: "retained 42-refine (t1a): not run inside a GitHub repository, so the run is not stopped — it is not the recorded run, so end it by hand (handle " + c.id + ")\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
}

// A sandboxed run with no launch process may still be starting, so its line does
// not say it is another run to kill.
func TestClose_HerdrNoAgentProcessFound(t *testing.T) {
	c := newHerdrClose(t)
	c.script("docker", "exit 0")
	for name, body := range c.records() {
		if !strings.Contains(body, runsAddress) {
			continue
		}
		var rec map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &rec); err != nil {
			t.Fatal(err)
		}
		rec["container"], rec["runtime"] = json.RawMessage(`"`+runsContainer+`"`), json.RawMessage(`"docker"`)
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42", "--force")

	c.assertClose(got, cliResult{
		stdout: "retained 42-refine (t1a): the run's Herdr terminal matches but no process carries its launch ID" +
			" — no agent process was found and it may still be starting, so run this again; end it by hand only if it stays this way (handle " + c.id + ")\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
}

// unreadableCheckout is a directory whose origin git cannot read.
func unreadableCheckout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+filepath.Join(dir, "missing")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A checkout git cannot read stops nothing: each matching run is listed with its
// handle, beside git's failure.
func TestClose_HerdrUnreadableOrigin(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()
	dir := unreadableCheckout(t)
	rows := []ipc.WindowState{herdrRow("turn complete")}
	const failure = "cenci close: the GitHub origin of this checkout cannot be read, so no Herdr run is stopped: "
	line := "retained 42-refine (t1a): not run inside a GitHub repository, so the run is not stopped — cenci runs stop " + c.id + "\n"

	got := c.closeIn(dir, rows, "42", "--force")
	if got.code != 1 || got.stdout != line || !strings.HasPrefix(got.stderr, failure) || !strings.HasSuffix(got.stderr, oneLeftOpen) {
		t.Errorf("close = %+v, want exit 1 with the run's line and the origin failure", got)
	}
	c.assertClose(got, got, 0, before)

	got = c.closeIn(dir, rows, "42", "--dry-run")
	if got.code != 0 || got.stdout != "would be "+line || !strings.HasPrefix(got.stderr, failure) || strings.Contains(got.stderr, "left open") {
		t.Errorf("close --dry-run = %+v, want exit 0 with the planned line and the origin failure", got)
	}
	c.assertClose(got, got, 0, before)

	// An ended run leaves nothing open, so it exits 0; git's failure still comes
	// with its line.
	c.endProcess()
	if err := os.WriteFile(c.ended, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got = c.closeIn(dir, nil, "42")
	if got.code != 0 || !strings.HasPrefix(got.stdout, "closed 42-refine (t1a): the run had already ended; ") || !strings.HasPrefix(got.stderr, failure) || strings.Contains(got.stderr, "left open") {
		t.Errorf("close of an ended run = %+v, want exit 0 with its line and the origin failure", got)
	}
	c.assertClose(got, got, 0, before)
}

// With no matching window or run, an unreadable origin is silent too.
func TestClose_HerdrUnreadableOriginNothingToClose(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	c.assertClose(c.closeIn(unreadableCheckout(t), []ipc.WindowState{herdrRow("turn complete")}, "99"), cliResult{}, 0, before)
}

// A pipeline state file is the repository's to write, so it proves nothing (P146).
func TestClose_HerdrPipelineStateNeverAllowsAClose(t *testing.T) {
	c := newHerdrClose(t)
	dir := filepath.Join(c.repo, ".cenci", "pipeline")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "42.json"), []byte(`{"schemaVersion":2,"ticketId":"42","stage":"finalize"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := c.records()

	got := c.closeIn(c.repo, nil, "42")

	c.assertClose(got, cliResult{
		stdout: "retained 42-refine (t1a): the daemon publishes no status for the run — cenci runs stop " + c.id + ", or use --force\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
}

func TestClose_HerdrBabysitSupervised(t *testing.T) {
	c := newHerdrClose(t)
	dir := filepath.Join(c.state, "cenci", "babysit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"schemaVersion":1,"pr":"790","repo":"o/r","agent":"claude","closingIssues":[42],"ciStatus":"pending","status":"needs-input"}`
	if err := os.WriteFile(filepath.Join(dir, "abc123-790.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{herdrRow("turn complete")}, "42")

	c.assertClose(got, cliResult{
		stdout: "retained 42-refine (t1a): babysit supervising PR #790, CI not green — cenci runs stop " + c.id + ", or use --force\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
}

// A published run of this repository with no record is named, not refused with
// advice to restart the daemon.
func TestClose_HerdrPublishedRunWithoutRecord(t *testing.T) {
	c := newHerdrClose(t)
	row := herdrRow("turn complete")
	row.WindowName, row.HerdrTerminal = "99-refine", "t7"
	before := c.records()

	got := c.closeIn(c.repo, []ipc.WindowState{row}, "99")

	c.assertClose(got, cliResult{
		stdout: "unverified 99-refine (t7): the daemon publishes this run but no readable record holds it — cenci runs ls\n",
		stderr: oneLeftOpen, code: 1,
	}, 0, before)
}

func TestClose_HerdrUnreachableDaemonStopsNothing(t *testing.T) {
	c := newHerdrClose(t)
	before := c.records()

	got := c.closeOn(c.repo, filepath.Join(t.TempDir(), "nope.sock"), "42", "--force")

	if got.code != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, "cenci close: reading cenci snapshot: ") {
		t.Errorf("close = %+v, want exit 1 with the snapshot error alone", got)
	}
	c.assertClose(got, got, 0, before)
}

func TestClose_LegacySnapshotWithoutPaneIdentity_RejectsBeforeTmux(t *testing.T) {
	socket := startCloseIPCServer(t, ipc.StateSnapshot{
		Windows: []ipc.WindowState{{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "running"}},
	})
	fakes := windowproctest.Install(t, windowproctest.Spec{})
	for _, flags := range [][]string{nil, {"--force"}, {"--dry-run"}, {"--force", "--dry-run"}} {
		args := append([]string{"close", "77", "--socket", socket}, flags...)
		cmd := exec.Command(binaryPath, args...)
		cmd.Env = emptyStateHome(t)
		output, err := cmd.CombinedOutput()
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != 1 {
			t.Fatalf("%v: expected exit 1, got %v\n%s", flags, err, output)
		}
		for _, want := range []string{"missing or invalid stable pane identity", "restart the daemon", "fresh snapshot"} {
			if !strings.Contains(string(output), want) {
				t.Errorf("%v: missing recovery diagnostic %q: %s", flags, want, output)
			}
		}
		if got := fakes.Calls(t); len(got) != 0 {
			t.Fatalf("%v: legacy snapshot reached tmux/runtime: %v", flags, got)
		}
	}
}
