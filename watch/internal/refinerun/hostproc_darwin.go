package refinerun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"time"
)

const (
	// psTimeout bounds the whole `ps` read, as procancestry's ReadTimeout does.
	// refinerun may not import that package, so the convention is repeated.
	psTimeout = time.Second
	// psWaitDelay bounds how long the read waits for `ps` to release its output
	// after the context ends, so a stuck process cannot hold the caller
	// (watch/docs/go-gotchas.md).
	psWaitDelay = 500 * time.Millisecond
	// psMaxOutput caps the `ps` output: two short rows fit in far less.
	psMaxOutput = 16 * 1024
)

// errEnvUnreadable is the Darwin environment read: there is none, so a Darwin
// host launch is never verified through its environment.
var errEnvUnreadable = errors.New("host process environment is not readable on this platform")

// osReadProc reads one process with a bounded
// `ps -o pid= -o ppid= -o stat= -o lstart= -p <pid>,<own pid>` under `LC_ALL=C`
// and `TZ=UTC`. The caller's own pid rides in the same list: `ps` exits 1 with
// no output both when the target is missing and when `ps` itself is denied, so
// the target is missing only when the caller's own row is listed and the
// target's is not (classifyPS). Stderr is discarded.
func osReadProc(pid int) (procInfo, error) {
	own := os.Getpid()
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "pid=", "-o", "ppid=", "-o", "stat=", "-o", "lstart=",
		"-p", strconv.Itoa(pid)+","+strconv.Itoa(own))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	cmd.WaitDelay = psWaitDelay
	out := &psCapWriter{limit: psMaxOutput}
	cmd.Stdout = out
	err := cmd.Run()
	// ctx.Err() is read before the deferred cancel: a deadline kill otherwise
	// surfaces as a bare "signal: killed".
	if out.over || ctx.Err() != nil {
		return procInfo{}, errProcUnreadable
	}
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return procInfo{}, errProcUnreadable
		}
		code = exitErr.ExitCode()
	}
	return classifyPS(code, out.buf.Bytes(), pid, own)
}

// osReadEnv always reports the environment unreadable on Darwin: parsing
// `ps -E` is ambiguous to tokenize, so a Darwin host launch is never verified.
func osReadEnv(int) ([]byte, bool, error) {
	return nil, false, errEnvUnreadable
}

// osListPids always fails on Darwin: with no readable environment the host scan
// can never prove a launch gone.
func osListPids() ([]int, error) {
	return nil, errProcUnreadable
}

// osProcOwner is never reached on Darwin, where the listing fails.
func osProcOwner(int) (int, error) {
	return 0, errProcUnreadable
}

// psCapWriter buffers up to limit bytes; a write past the cap fails, which stops
// the copy from `ps`, and over reports it.
type psCapWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (w *psCapWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		w.over = true
		return 0, errProcUnreadable
	}
	return w.buf.Write(p)
}
