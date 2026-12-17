package babysit

// The bounded `ps` command-line read the recovery scan uses on a host with no procfs at
// all (macOS, #1936), where /proc/<pid>/cmdline never exists. It follows the subprocess
// conventions of internal/refinerun's Darwin hostproc and internal/procancestry: a fixed
// argv with no shell, a context timeout plus WaitDelay, a capped stdout and a discarded
// stderr. Unlike them it passes no inherited environment, only LC_ALL=C, because the answer
// decides whether a pid is the supervisor. Neither package can be imported here (refinerun's reader is unexported and
// procancestry's reads the whole process table), so the convention is repeated.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// psMaxOutput caps the `ps` output: one command line fits in far less.
	psMaxOutput = 16 * 1024
)

var (
	// psTimeout bounds the whole read; psWaitDelay bounds how long the read waits for `ps`
	// to release its output after the context ends, so a stuck process cannot hold the
	// scan (watch/docs/go-gotchas.md). Variables so a test can shorten them.
	psTimeout   = time.Second
	psWaitDelay = 500 * time.Millisecond

	// psBinaries are the fixed absolute places `ps` lives on macOS and Linux. A fixed list
	// instead of a PATH lookup keeps the long-lived daemon's inherited PATH from choosing
	// the binary whose output decides whether a pid is the supervisor.
	psBinaries = []string{"/bin/ps", "/usr/bin/ps"}

	// procfsAvailable and psCommandLine are test seams used only by supervisorCommandLine.
	procfsAvailable = procfsReadable
	psCommandLine   = defaultPSCommandLine
)

var errPSCommandLine = errors.New("ps could not read the command line")

// psCommandLineArgv is the one argv: the command line of exactly pid, with no header.
func psCommandLineArgv(pid int) []string {
	return []string{"-o", "command=", "-p", strconv.Itoa(pid)}
}

// psBinary returns the first candidate that is an absolute path to a regular file.
func psBinary() (string, bool) {
	for _, p := range psBinaries {
		if !filepath.IsAbs(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

// defaultPSCommandLine reads pid's command line with `ps -o command= -p <pid>` under
// `LC_ALL=C`. Any failure (no pid, no binary, a non-zero exit, a timeout, output past the
// cap) is an error, and `ps` exits 1 with no output for a missing pid, which is an error
// here as well. A `ps` that exits 0 and prints nothing returns (empty, nil): that is not an
// error, and the caller still takes it as "not confirmed" because cmdlineIsSupervisor
// finds no `babysit` in it.
func defaultPSCommandLine(pid int) ([]byte, error) {
	if pid <= 0 {
		return nil, errPSCommandLine
	}
	bin, ok := psBinary()
	if !ok {
		return nil, errPSCommandLine
	}
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, psCommandLineArgv(pid)...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = psWaitDelay
	out := &psCapWriter{limit: psMaxOutput}
	cmd.Stdout = out
	err := cmd.Run()
	// ctx.Err() is read before the deferred cancel: a deadline kill otherwise surfaces as
	// a bare "signal: killed".
	if err != nil || out.over || ctx.Err() != nil {
		return nil, errPSCommandLine
	}
	return out.buf.Bytes(), nil
}

// psCapWriter buffers up to limit bytes; a write past the cap fails, which stops the copy
// from `ps`, and over reports it.
type psCapWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (w *psCapWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		w.over = true
		return 0, errPSCommandLine
	}
	return w.buf.Write(p)
}
