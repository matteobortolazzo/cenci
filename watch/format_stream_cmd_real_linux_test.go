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
