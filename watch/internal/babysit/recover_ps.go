package babysit

// The bounded `ps` reads the babysit supervision checks use on a host with no procfs at
// all (macOS), where /proc/<pid>/cmdline and /proc/<pid>/stat never exist: the command line
// (`ps -ww -o command=`, the recovery scan, #1936, and the check before stop, reset or resolve
// signals a pid, #2061) and the start time (`ps -o lstart=`, the
// supervision probe, #1987). They follow the subprocess conventions of internal/refinerun's
// Darwin hostproc and internal/procancestry: a fixed argv with no shell, a context timeout
// plus WaitDelay, a capped stdout and a discarded stderr. Unlike them they pass no inherited
// environment, only LC_ALL=C (plus TZ=UTC for the start time), because the answer decides
// whether a pid is the supervisor. Neither package can be imported here (refinerun's reader
// is unexported and procancestry's reads the whole process table), so the convention is
// repeated, once, in runPS.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

	// procfsAvailable and psCommandLine are test seams: procfsAvailable gates both `ps` reads
	// (supervisorCommandLine and probeSupervision) and tells statePIDVerified whether the
	// command line is needed (#2061), psCommandLine is used only by supervisorCommandLine and
	// psStartTime only by probeSupervision (#1987).
	procfsAvailable = procfsReadable
	psCommandLine   = defaultPSCommandLine
	psStartTime     = defaultPSStartTime
)

var errPSCommandLine = errors.New("ps could not read the command line")

// lstartFields is the field count of one `ps -o lstart=` date under LC_ALL=C:
// `Fri Dec 18 10:23:45 2026`.
const lstartFields = 5

// psStartArgv is the one argv of the start-time read: the start of exactly pid, with no header.
func psStartArgv(pid int) []string {
	return []string{"-o", "lstart=", "-p", strconv.Itoa(pid)}
}

// psStartEnv is the whole environment of the start-time read: the C locale, so the date is
// the English `Mon Jan 2 15:04:05 2006` form, and UTC, so it carries no zone offset. Nothing
// is inherited.
func psStartEnv() []string { return []string{"LC_ALL=C", "TZ=UTC"} }

// psCommandLineArgv is the one argv: the command line of exactly pid, with no header and,
// through -ww, never cut to a display width.
func psCommandLineArgv(pid int) []string {
	return []string{"-ww", "-o", "command=", "-p", strconv.Itoa(pid)}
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

// defaultPSCommandLine reads pid's command line with `ps -ww -o command= -p <pid>` under
// `LC_ALL=C`. Any failure (no pid, no binary, a non-zero exit, a timeout, output past the
// cap) is an error, and `ps` exits 1 with no output for a missing pid, which is an error
// here as well. A `ps` that exits 0 and prints nothing returns (empty, nil): that is not an
// error, and the caller still takes it as "not confirmed" because cmdlineIsSupervisor
// finds no `babysit` in it.
func defaultPSCommandLine(pid int) ([]byte, error) {
	return runPS(pid, psCommandLineArgv(pid), []string{"LC_ALL=C"})
}

// defaultPSStartTime reads pid's start with `ps -o lstart= -p <pid>` under exactly
// `LC_ALL=C` and `TZ=UTC` and returns it as decimal Unix seconds (#1987). Any failure (no
// pid, no binary, a non-zero exit, a timeout, output past the cap, an output that is not one
// date) is an empty start, which leaves the caller on pid liveness alone.
func defaultPSStartTime(pid int) string {
	out, err := runPS(pid, psStartArgv(pid), psStartEnv())
	if err != nil {
		return ""
	}
	start, _ := parseLstartSeconds(out) // an unparsable date is the empty start
	return start
}

// parseLstartSeconds turns the `ps -o lstart=` output into decimal Unix seconds, modeled on
// internal/refinerun's parseLstart: the whole output split on white space must be exactly the
// five fields of one date, so trailing blank lines are fine and a second line that carries
// fields is not. A date at or before the Unix epoch is unparsable.
func parseLstartSeconds(out []byte) (string, bool) {
	fields := strings.Fields(string(out))
	if len(fields) != lstartFields {
		return "", false
	}
	t, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(fields, " "))
	if err != nil || t.Unix() <= 0 {
		return "", false
	}
	return strconv.FormatInt(t.Unix(), 10), true
}

// runPS runs `ps` with argv and exactly env for pid and returns its stdout. It is the one
// bounded runner of both reads, so the timeout, WaitDelay, output cap and discarded stderr
// stay in one place. A non-positive pid, a missing binary, a non-zero exit, a timeout or
// output past the cap is an error.
func runPS(pid int, argv, env []string) ([]byte, error) {
	if pid <= 0 {
		return nil, errPSCommandLine
	}
	bin, ok := psBinary()
	if !ok {
		return nil, errPSCommandLine
	}
	ctx, cancel := context.WithTimeout(context.Background(), psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Env = env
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
