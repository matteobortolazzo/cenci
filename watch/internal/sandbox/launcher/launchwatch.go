package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// LaunchWatch is one sandbox launch the detached launch watchdog guards
// (#1884): when the process PID (with start time Start) is gone, every process
// of LaunchID in Container is killed. PID is the launcher's own process, which
// syscall.Exec turns into the runtime client attached to the agent, so it ends
// exactly when the Herdr terminal's program does: the terminal was closed or
// killed (Core hangs it up, then SIGKILLs it within about a second, too soon for
// the launcher itself to clean up), the client was killed, or the agent exited.
type LaunchWatch struct {
	Runtime, Container, LaunchID string
	PID                          int
	// Start is the PID's start time as capacity.ProbeProcess reports it (clock
	// ticks on Linux, empty where unavailable), so a reused pid counts as gone.
	Start string
}

// errWatchUsage marks an argument WatchLaunch refused before any call.
var errWatchUsage = errors.New("invalid watch-launch argument")

// IsWatchUsageError reports whether err is WatchLaunch refusing its input.
func IsWatchUsageError(err error) bool { return errors.Is(err, errWatchUsage) }

// startPattern is the shape of a recorded start time: digits, or empty.
var startPattern = regexp.MustCompile(`^[0-9]*$`)

// validate refuses anything that could aim the kill at the wrong target: a
// runtime outside docker/podman, a non-sandbox container, a malformed launch
// ID, pid 1 or below, or a start time that is not digits.
func (w LaunchWatch) validate() error {
	switch {
	case !sandbox.ValidLaunchRuntime(w.Runtime):
		return errors.New("invalid runtime")
	case !sandbox.ValidSandboxContainerName(w.Container):
		return errors.New("invalid sandbox container name")
	case !sandbox.ValidLaunchID(w.LaunchID):
		return errors.New("invalid launch ID")
	case w.PID <= 1:
		return errors.New("invalid pid")
	case !startPattern.MatchString(w.Start):
		return errors.New("invalid start time")
	}
	return nil
}

// WatchOptions are WatchLaunch's seams. A zero Interval is
// defaultWatchInterval, a nil Probe is capacity.ProbeProcess, a nil Kill is
// sandbox.KillLaunch and a nil Sleep waits on a timer (returning early when
// ctx ends).
type WatchOptions struct {
	Interval time.Duration
	Probe    func(pid int) (start string, alive bool)
	Kill     func(ctx context.Context, rt, container, id string, grace time.Duration, stdout, stderr io.Writer) error
	Sleep    func(ctx context.Context, d time.Duration)
}

const (
	// defaultWatchInterval is how often the watchdog checks the launcher process.
	defaultWatchInterval = 500 * time.Millisecond
	// watchAttempts bounds the kill attempts; watchBackoff is the wait before
	// the second one, doubled before each later one (2s, 4s).
	watchAttempts = 3
	watchBackoff  = 2 * time.Second
)

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// WatchLaunch polls w.PID until it is gone (capacity.ProcessGone: not alive, a
// zombie, or another start time), then kills w.LaunchID in w.Container with
// sandbox.KillLaunch: SIGTERM, SIGKILL after sandbox.GraceFromEnv, one re-list,
// each attempt bounded by the grace plus sandbox.CloseKillMargin. A failed
// attempt is retried up to watchAttempts times with backoff; an attempt in
// progress always finishes, but no new one starts once ctx has ended. Other
// launches in the same container are never touched. Invalid input is refused
// before any call, and a ctx that ends while the owner is alive returns its
// error without killing anything.
func WatchLaunch(ctx context.Context, w LaunchWatch, o WatchOptions, stdout, stderr io.Writer) error {
	if err := w.validate(); err != nil {
		return fmt.Errorf("%w: %w", errWatchUsage, err)
	}
	if o.Interval <= 0 {
		o.Interval = defaultWatchInterval
	}
	if o.Probe == nil {
		o.Probe = capacity.ProbeProcess
	}
	if o.Kill == nil {
		o.Kill = sandbox.KillLaunch
	}
	if o.Sleep == nil {
		o.Sleep = sleepCtx
	}
	ticker := time.NewTicker(o.Interval)
	defer ticker.Stop()
	for !capacity.ProcessGone(o.Probe, w.PID, w.Start) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	grace := sandbox.GraceFromEnv()
	var err error
	for attempt := 1; attempt <= watchAttempts; attempt++ {
		if attempt > 1 {
			_, _ = fmt.Fprintf(stderr, "Error: attempt %d to stop launch %s failed: %v\n", attempt-1, w.LaunchID, err)
			if ctx.Err() != nil {
				break
			}
			o.Sleep(ctx, watchBackoff<<(attempt-2))
		}
		kctx, cancel := context.WithTimeout(context.Background(), grace+sandbox.CloseKillMargin)
		err = o.Kill(kctx, w.Runtime, w.Container, w.LaunchID, grace, stdout, stderr)
		cancel()
		if err == nil {
			return nil
		}
	}
	return fmt.Errorf("killing launch %s in %s: %w", w.LaunchID, w.Container, err)
}

// launchWatchVerb is the hidden `cenci sandbox` verb that runs WatchLaunch.
const launchWatchVerb = "watch-launch"

// LaunchWatchArgs returns the `cenci sandbox watch-launch` arguments for w.
func LaunchWatchArgs(w LaunchWatch) []string {
	return []string{"sandbox", launchWatchVerb,
		"--runtime", w.Runtime, "--container", w.Container, "--launch-id", w.LaunchID,
		"--pid", strconv.Itoa(w.PID), "--start", w.Start}
}

// startLaunchWatch starts the detached watchdog for w: this binary running
// `sandbox watch-launch`, in its own session (setsid) with no terminal and
// stdio on the null device, so neither the terminal's hangup nor Core's kill of
// the terminal's program reaches it. It is not waited for. A package var so
// launcher tests never spawn a real process.
var startLaunchWatch = func(w LaunchWatch) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, LaunchWatchArgs(w)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
