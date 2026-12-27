//go:build linux

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

const (
	streamInit   = `printf '%s\n' '{"type":"system","subtype":"init","session_id":"s","model":"m"}'`
	streamResult = `printf '%s\n' '{"type":"result","subtype":"success","is_error":false}'`
	// gatedFixture prints init, waits for $1/gate, then prints a success result.
	gatedFixture = streamInit + `; while [ ! -e "$1/gate" ]; do sleep 0.05; done; ` + streamResult
	// lingeringFixture records its pid in $1/pid, prints init and never ends by itself.
	lingeringFixture = `echo $$ > "$1/pid"; ` + streamInit + `; exec sleep 60`
)

// startFormatStream runs the built `cenci format-stream -- /bin/sh -c script sh dir`
// with the given stdin (nil means /dev/null), a PATH-first stty wrapper that logs
// its arguments to dir/stty.log before running the real stty, and waits for the
// `[start]` line. It returns the process, its stdout reader and dir.
func startFormatStream(t *testing.T, stdin *os.File, script string) (*exec.Cmd, *bufio.Reader, string) {
	t.Helper()
	realStty, err := exec.LookPath("stty")
	if err != nil {
		t.Skipf("stty is not available: %v", err)
	}
	dir := t.TempDir()
	wrapper := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\nexec %q \"$@\"\n", filepath.Join(dir, "stty.log"), realStty)
	if err := os.WriteFile(filepath.Join(dir, "stty"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binaryPath, "format-stream", "--", "/bin/sh", "-c", script, "sh", dir)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if stdin != nil {
		cmd.Stdin = stdin
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out := bufio.NewReader(stdout)
	if line, err := out.ReadString('\n'); err != nil || !strings.HasPrefix(line, "[start]") {
		t.Fatalf("first stdout line = %q (err %v), want the [start] line", line, err)
	}
	return cmd, out, dir
}

// ptyIoctl issues one ioctl on f, skipping the test when the environment refuses.
func ptyIoctl(t *testing.T, f *os.File, req uintptr, arg unsafe.Pointer) {
	t.Helper()
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(arg)); errno != 0 {
		t.Skipf("pty ioctl %#x failed: %v", req, errno)
	}
}

// openPty allocates a pty from /dev/ptmx and returns the master and the slave.
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("cannot allocate a pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	var unlock int32
	var num uint32
	ptyIoctl(t, master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock))
	ptyIoctl(t, master, syscall.TIOCGPTN, unsafe.Pointer(&num))
	slave, err = os.OpenFile("/dev/pts/"+strconv.FormatUint(uint64(num), 10), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("cannot open the pty slave: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}

// echoOn reads the pty's termios and reports whether ECHO is set.
func echoOn(t *testing.T, master *os.File) bool {
	t.Helper()
	var tio syscall.Termios
	ptyIoctl(t, master, syscall.TCGETS, unsafe.Pointer(&tio))
	return tio.Lflag&syscall.ECHO != 0
}

// finishRun releases the gated fixture and returns the formatter's stdout after
// exit and its exit error.
func finishRun(t *testing.T, cmd *exec.Cmd, out *bufio.Reader, dir string) (string, error) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(out)
	return string(rest), cmd.Wait()
}

func TestFormatStreamTerminalStdinHasEchoOffDuringTheRunAndRestoredAfter(t *testing.T) {
	master, slave := openPty(t)
	if !echoOn(t, master) {
		t.Skip("a fresh pty does not start with ECHO set")
	}
	cmd, out, dir := startFormatStream(t, slave, gatedFixture)

	if echoOn(t, master) {
		t.Error("ECHO is still set on the formatter's terminal while the run is in progress")
	}
	rest, err := finishRun(t, cmd, out, dir)
	if err != nil {
		t.Fatalf("format-stream exit error = %v, want exit 0 (stdout %q)", err, rest)
	}
	if !echoOn(t, master) {
		t.Error("ECHO was not restored on the formatter's terminal after exit")
	}
}

func TestFormatStreamRunsNoSttyWithoutATerminalStdin(t *testing.T) {
	cmd, out, dir := startFormatStream(t, nil, gatedFixture)
	if rest, err := finishRun(t, cmd, out, dir); err != nil {
		t.Fatalf("format-stream exit error = %v, want exit 0 (stdout %q)", err, rest)
	}
	if log, err := os.ReadFile(filepath.Join(dir, "stty.log")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stty was invoked for a non-terminal stdin: %q (read error %v)", log, err)
	}
}

// The command reports to Herdr Core only when its stdout is a terminal and it
// runs in a Core terminal (#2100). A tmux pane inherits Core's terminal ID and
// gets nothing; TERM_PROGRAM is empty so cenci keeps the TMUX it was given.
// The reports name the client whose stream --agent selects (#2101).
func TestFormatStreamReportsStatusOnlyOnACoreTerminal(t *testing.T) {
	const codexResult = `printf '%s\n' '{"type":"turn.completed"}'`
	cases := []struct {
		name       string
		pty        bool
		terminalID string
		tmux       string
		agent      string // empty means no --agent flag
		want       bool
	}{
		{name: "Core terminal", pty: true, terminalID: "t1", want: true},
		{name: "Codex on a Core terminal", pty: true, terminalID: "t1", agent: "codex", want: true},
		{name: "piped stdout in a Core terminal", terminalID: "t1"},
		{name: "tmux inside a Core terminal", pty: true, terminalID: "t1", tmux: "/tmp/cenci-test-no-tmux,1,0"},
		{name: "terminal outside Core", pty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			args, fixture, rendered, app := []string{"format-stream"}, streamResult, "[result] success", "claude-code"
			if tc.agent == "codex" {
				args, fixture, rendered, app = append(args, "--agent", tc.agent), codexResult, "[result] completed", "codex"
			}
			working := "\x1b]7501;state=working:app=" + app + "\x07"
			done := "\x1b]7501;state=done:app=" + app + "\x07"
			cmd := exec.CommandContext(ctx, binaryPath, append(args, "--", "/bin/sh", "-c", fixture)...)
			cmd.Env = append(os.Environ(), "HC_TERMINAL_ID="+tc.terminalID, "HC_TERMINAL_SOCKET=",
				"TERM_PROGRAM=", "TMUX="+tc.tmux, "TMUX_PANE=")

			var out string
			if tc.pty {
				master, slave := openPty(t)
				cmd.Stdout = slave
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				// With the test's copy closed, the read ends once the formatter exits.
				if err := slave.Close(); err != nil {
					t.Fatal(err)
				}
				raw, readErr := io.ReadAll(master)
				if readErr != nil && !errors.Is(readErr, syscall.EIO) {
					t.Fatalf("read the pty: %v", readErr)
				}
				out = string(raw)
				if err := cmd.Wait(); err != nil {
					t.Fatalf("format-stream exit error = %v, want exit 0 (stdout %q)", err, out)
				}
			} else {
				raw, err := cmd.Output()
				if err != nil {
					t.Fatalf("format-stream exit error = %v, want exit 0 (stdout %q)", err, raw)
				}
				out = string(raw)
			}

			if !strings.Contains(out, rendered) {
				t.Fatalf("stdout = %q, want the rendered result", out)
			}
			if !tc.want {
				if strings.Contains(out, "\x1b]7501;") {
					t.Fatalf("stdout = %q, want no status report", out)
				}
				return
			}
			first, last := strings.Index(out, working), strings.Index(out, done)
			if first < 0 || last < first || strings.Count(out, "\x1b]7501;") != 2 {
				t.Fatalf("stdout = %q, want the working report and then the completed turn report", out)
			}
		})
	}
}

// The real signal.Notify subscription, not an injected channel: a signal that
// arrives before any result stops the child and ends the run with exit 1.
func TestFormatStreamSignalBeforeResultStopsTheChildAndExitsOne(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd, out, dir := startFormatStream(t, nil, lingeringFixture)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(out)
			rest := string(raw)
			var exitErr *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("format-stream exit error = %v, want exit code 1 (stdout %q)", err, rest)
			}
			if !strings.Contains(rest, "[cenci] run ended without a result") {
				t.Errorf("stdout = %q, want the run-ended-without-a-result line", rest)
			}
			pidText, err := os.ReadFile(filepath.Join(dir, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(pidText)))
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Errorf("child %d still exists after the formatter exited (kill -0: %v)", pid, err)
			}
		})
	}
}

// ---- a print worker on Herdr Core (#2105) ----------------------------------

const (
	coreWorkerContainer = "claude-cenci-printworker"
	coreWorkerAddress   = "t1a"
	coreWorkerCreatedMs = 1700000000000
	coreWorkerRepo      = "acme/widgets"
	// coreWorkerMarker is the environment variable only this test's own
	// fixture processes carry; the fake docker's kill requires it.
	coreWorkerMarker = "CENCI_TEST_FIXTURE"
)

// guardedDockerScript replaces only the container transport: the real probe,
// liveness and signal commands run against real host processes. So every command
// that can signal is refused (and logged) unless it is a single TERM or KILL of
// one process carrying this fixture's marker.
const guardedDockerScript = `refused=@REFUSED@
kills=@KILLS@
refuse() { printf 'refused: %s\n' "$1" >> "$refused"; exit 91; }
running() { st=$(cat "/proc/$1/stat" 2>/dev/null); st=${st##*) }; case "$st" in ''|Z*|X*) return 1 ;; esac; }
[ "$1 $2" = "exec -u" ] || refuse "not an exec"
case "$3" in dev|root) ;; *) refuse "exec user" ;; esac
[ "$4" = @CONTAINER@ ] || refuse "container"
shift 4
case "$1" in
kill)
  [ "$#" -eq 3 ] || refuse "kill arguments"
  case "$2" in -TERM|-KILL) ;; *) refuse "kill signal" ;; esac
  case "$3" in ''|0*|1|*[!0-9]*) refuse "kill pid" ;; esac
  # A zombie or a missing process: nothing to signal, answer as kill would.
  if ! running "$3"; then [ -e "/proc/$3" ] && exit 0; exit 1; fi
  if ! grep --null-data --text --quiet --line-regexp --fixed-strings -e @MARKER@ "/proc/$3/environ" 2>/dev/null; then
    running "$3" && refuse "kill of unmarked pid $3"
    exit 1
  fi
  printf '%s %s\n' "$2" "$3" >> "$kills"
  kill "$2" "$3"
  ;;
sh)
  [ "$2" = -c ] || refuse "shell arguments"
  case "$3" in *kill*) refuse "shell script that signals" ;; esac
  exec "$@"
  ;;
*) refuse "command" ;;
esac`

// ownedProcess is a process the test started in its own process group and reaps.
type ownedProcess struct {
	pid  int
	done chan struct{}
}

// startOwned starts argv with only PATH and env. Cleanup kills its whole group,
// a child it forked included, unless the process was already reaped: the kernel
// may have reused the number by then.
func startOwned(t *testing.T, env []string, argv ...string) ownedProcess {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := ownedProcess{pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
			<-p.done
		}
	})
	return p
}

// processRunning reports whether pid is a live process; a zombie is not.
func processRunning(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data)[strings.LastIndexByte(string(data), ')')+1:])
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

func newTestLaunchID(t *testing.T) string {
	t.Helper()
	id, err := sandbox.NewLaunchID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type guardedDocker struct{ marker, kills, refused string }

// installGuardedDocker installs the fake docker and proves its guard before
// returning, so nothing under test reaches a guard that lets a signal through.
// The proof only ever names processes this test owns.
func installGuardedDocker(t *testing.T, f *runsFixture) guardedDocker {
	t.Helper()
	root := filepath.Dir(f.log)
	d := guardedDocker{
		marker:  coreWorkerMarker + "=" + newTestLaunchID(t),
		kills:   filepath.Join(root, "kills.log"),
		refused: filepath.Join(root, "refused.log"),
	}
	f.script("docker", strings.NewReplacer(
		"@REFUSED@", exectest.ShellQuote(d.refused),
		"@KILLS@", exectest.ShellQuote(d.kills),
		"@CONTAINER@", exectest.ShellQuote(coreWorkerContainer),
		"@MARKER@", exectest.ShellQuote(d.marker),
	).Replace(guardedDockerScript))

	run := func(args ...string) int {
		cmd := exec.Command(filepath.Join(f.bin, "docker"), append([]string{"exec", "-u", "root", coreWorkerContainer}, args...)...)
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	}
	unmarked := startOwned(t, nil, "sleep", "300")
	pid := strconv.Itoa(unmarked.pid)
	for _, args := range [][]string{{"kill", "-TERM", pid}, {"kill", "-KILL", pid}, {"sh", "-c", "kill -TERM " + pid, "_"}} {
		if code := run(args...); code != 91 || !processRunning(unmarked.pid) {
			t.Fatalf("the kill guard let %q through (exit %d)", args, code)
		}
	}
	marked := startOwned(t, []string{d.marker}, "sleep", "300")
	if code := run("kill", "-TERM", strconv.Itoa(marked.pid)); code != 0 {
		t.Fatalf("the kill guard refused a fixture process (exit %d)", code)
	}
	waitFor(t, "the fixture process to take the signal", func() bool { return !processRunning(marked.pid) })
	for _, p := range []string{d.kills, d.refused} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// logText is a guard log's content, empty when nothing was logged.
func logText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

// coreWorker is a running `cenci format-stream --sandbox` on Herdr Core with a
// verified run record: the formatter is the recorded terminal process, agent is
// the launch in the container and other is another launch there.
type coreWorker struct {
	f                          *runsFixture
	docker                     guardedDocker
	id, terminalSock, lateFile string
	agent, other               ownedProcess
	cmd                        *exec.Cmd
	watchdog                   *time.Timer // kills cmd's group; stopped once reaped
	out                        *bufio.Reader
	errb                       *bytes.Buffer
}

func startCoreWorker(t *testing.T) *coreWorker {
	t.Helper()
	f := newRunsFixture(t, false)
	root := filepath.Dir(f.log)
	w := &coreWorker{
		f: f, docker: installGuardedDocker(t, f), id: newTestLaunchID(t),
		terminalSock: filepath.Join(root, "terminal.sock"), lateFile: filepath.Join(root, "late.pid"),
		errb: &bytes.Buffer{},
	}

	// On SIGTERM the agent starts one more process of its launch, then exits.
	ready := filepath.Join(root, "agent.ready")
	w.agent = startOwned(t, []string{sandbox.LaunchIDEnvName + "=" + w.id, w.docker.marker}, "/bin/sh", "-c",
		`trap 'sleep 30 & echo $! > "$1"; exit 0' TERM; : > "$2"; while :; do sleep 30 & wait $!; done`,
		"sh", w.lateFile, ready)
	waitFor(t, "the agent's TERM trap", func() bool { _, err := os.Stat(ready); return err == nil })
	w.other = startOwned(t, []string{sandbox.LaunchIDEnvName + "=" + newTestLaunchID(t), w.docker.marker}, "sleep", "300")

	key := refinerun.Key{Repo: coreWorkerRepo, Issue: 42, Workflow: "ci-repair"}
	var pid int
	store := refinerun.New(f.dir, refinerun.Options{Seams: refinerun.Seams{
		Terminal: func(_ context.Context, addr string) (herdr.Terminal, herdr.Result) {
			return herdr.Terminal{Address: addr, Name: key.TerminalName(), CreatedMs: coreWorkerCreatedMs, Pid: pid, State: "live"}, herdr.Present
		},
	}})
	start, _ := capacity.ProbeProcess(os.Getpid())
	res, err := store.Reserve(t.Context(), key, refinerun.Launch{
		Backend: refinerun.BackendHerdr, LaunchID: w.id, Name: key.TerminalName(),
		LauncherPID: os.Getpid(), LauncherStart: start,
	})
	if err != nil || res.State != refinerun.Fresh {
		t.Fatalf("Reserve: %+v %v", res, err)
	}

	w.cmd = f.command([]string{
		sandbox.RunLaunchIDEnvName + "=" + w.id, sandbox.LaunchIDEnvName + "=",
		"HC_TERMINAL_ID=" + coreWorkerAddress, "HC_TERMINAL_SOCKET=" + w.terminalSock,
		"TMUX=", "TMUX_PANE=", "TERM_PROGRAM=", "CENCI_SANDBOX_REAP_GRACE_SECS=",
	}, "format-stream", "--sandbox", "--", "/bin/sh", "-c", streamInit+`; exec sleep 60`)
	// Its own group, so cleanup also ends the host client after a failure.
	w.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	w.cmd.Stderr = w.errb
	w.cmd.WaitDelay = 5 * time.Second
	stdout, err := w.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid = w.cmd.Process.Pid
	w.watchdog = time.AfterFunc(90*time.Second, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	t.Cleanup(func() {
		w.watchdog.Stop()
		if w.cmd.ProcessState == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = w.cmd.Wait()
		}
	})
	w.out = bufio.NewReader(stdout)
	if line, err := w.out.ReadString('\n'); err != nil || !strings.HasPrefix(line, "[start]") {
		t.Fatalf("first stdout line = %q (err %v), want the [start] line", line, err)
	}

	// Core now reports the formatter itself, and Confirm reads its evidence.
	f.core(fmt.Sprintf(`[ "$1" = get ] || exit 1
printf '%%s' '{"address":%q,"name":%q,"pid":%d,"created_ms":%d,"state":"live"}'`,
		coreWorkerAddress, key.TerminalName(), pid, coreWorkerCreatedMs))
	if err := store.Confirm(key, w.id, res.Record.Generation,
		refinerun.Placement{Address: coreWorkerAddress, Container: coreWorkerContainer, Runtime: "docker"}); err != nil {
		t.Fatalf("Confirm: %v", err)
	}

	// The fixture must verify on its own, or neither case below means anything.
	t.Setenv("PATH", f.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	match, err := refinerun.New(f.dir, refinerun.Options{}).LookupLaunch(t.Context(), w.id)
	if err != nil || !match.Matched || match.Backend != refinerun.BackendHerdr || match.Container != coreWorkerContainer {
		t.Fatalf("the fixture run does not verify: %+v %v (guard refusals %q)", match, err, logText(t, w.docker.refused))
	}
	if err := os.Remove(f.log); err != nil {
		t.Fatal(err)
	}
	return w
}

// interrupt sends the worker SIGINT before any result and returns its remaining
// stdout once it has exited 1.
func (w *coreWorker) interrupt(t *testing.T) string {
	t.Helper()
	if err := w.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(w.out)
	var exit *exec.ExitError
	err := w.cmd.Wait()
	w.watchdog.Stop()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("format-stream exit error = %v, want exit code 1 (stdout %q)", err, raw)
	}
	out := string(raw)
	if strings.Contains(out, w.id) || strings.Contains(w.errb.String(), w.id) {
		t.Errorf("the output renders the launch ID:\nstdout %q\nstderr %q", out, w.errb.String())
	}
	return out
}

// assertAskedItsOwnCore fails unless every Core read since the fixture was built
// went to the terminal's socket, not the ambient HC_SOCKET, and there was one.
func (w *coreWorker) assertAskedItsOwnCore(t *testing.T) {
	t.Helper()
	gets := w.f.logLines(" get ")
	if len(gets) == 0 {
		t.Error("Core was never asked about the worker's terminal")
	}
	for _, g := range gets {
		if !strings.HasPrefix(g, "HC_SOCKET="+w.terminalSock+" get "+coreWorkerAddress+" ") {
			t.Errorf("Core read %q did not go to the terminal's own socket", g)
		}
	}
}

// From the signal to the stopped process, with no tmux pane: only the launch of
// the worker's verified run is stopped, a late child included.
func TestFormatStreamSandboxOnCoreStopsOnlyTheVerifiedLaunch(t *testing.T) {
	const note = "[cenci] in-container agent not stopped: "

	t.Run("verified run", func(t *testing.T) {
		w := startCoreWorker(t)

		out := w.interrupt(t)

		if strings.Contains(out, note) {
			t.Errorf("stdout = %q, want the launch stopped", out)
		}
		w.assertAskedItsOwnCore(t)
		if got := logText(t, w.docker.refused); got != "" {
			t.Errorf("the kill guard refused: %q", got)
		}
		if !processRunning(w.other.pid) {
			t.Error("the process of another launch in the same container was stopped")
		}
		if processRunning(w.agent.pid) {
			t.Error("the launch's agent is still running")
		}
		text, err := os.ReadFile(w.lateFile)
		if err != nil {
			t.Fatalf("the agent never started its late child: %v", err)
		}
		late, err := strconv.Atoi(strings.TrimSpace(string(text)))
		if err != nil {
			t.Fatalf("late child pid %q: %v", text, err)
		}
		waitFor(t, "the late child to be gone", func() bool { return !processRunning(late) })
	})

	t.Run("unverified run", func(t *testing.T) {
		w := startCoreWorker(t)
		w.f.core("exit 3") // Core no longer lists the terminal

		out := w.interrupt(t)

		if n := strings.Count(out, note); n != 1 {
			t.Errorf("stdout has %d %q lines, want one: %q", n, note, out)
		}
		w.assertAskedItsOwnCore(t)
		if kills, refused := logText(t, w.docker.kills), logText(t, w.docker.refused); kills != "" || refused != "" {
			t.Errorf("signals were sent %q or refused %q for an unverified run", kills, refused)
		}
		if !processRunning(w.agent.pid) || !processRunning(w.other.pid) {
			t.Error("a process of an unverified run's container was stopped")
		}
		if _, err := os.Stat(w.lateFile); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the agent received SIGTERM (stat of its late child file: %v)", err)
		}
	})
}
