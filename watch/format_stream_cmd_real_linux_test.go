//go:build linux

package main_test

import (
	"bufio"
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
