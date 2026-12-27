package babysit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// launchClock is a test seam over the clock a babysit-review launch is stamped
// with: the receipt's created_at must be strictly later than this.
var launchClock = func() time.Time { return time.Now().UTC() }

// sleep is a test seam over time.Sleep for Run's poll and retry waits, and for
// the pre-merge recheck's settle waits (#1622: settleChecks sleeps
// checkSettleInterval between its reads), mirroring the
// command/processOwned/startSupervisor seams (a var pointing at a default func,
// restorable via t.Cleanup), so multi-tick Run fixtures finish instantly and can
// record every wait.
var sleep = time.Sleep

var command = func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() }

// runCenci is the test seam over the `cenci run` of a Herdr Core worker. Unlike
// command it keeps stdout, which carries the JSON result, apart from stderr,
// takes the child's environment and is bounded.
var runCenci = defaultRunCenci

// errCenciNotStarted marks a `cenci run` that never became a process, so it
// cannot have opened a terminal.
var errCenciNotStarted = errors.New("cenci run could not be started")

// coreRunTimeout bounds one `cenci run` of a Core worker, above that command's
// own admission and spawn bounds, and coreRunWaitDelay how long a lingering
// grandchild can hold its pipes. Variables so a test can shorten them.
var (
	coreRunTimeout   = 3 * time.Minute
	coreRunWaitDelay = 5 * time.Second
)

// defaultRunCenci runs name with env and no stdin, mirroring gh.go's
// defaultExecGh. A process killed by the bound has no exit status; one that
// exited cleanly but left its pipes open counts as exit status 0. Truncated
// stdout is returned empty, so it is never read as a result.
func defaultRunCenci(env []string, name string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), coreRunTimeout)
	defer cancel()
	var outBuf, errBuf boundedWriter
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.WaitDelay = coreRunWaitDelay
	cmd.Stdin = nil
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return "", "", fmt.Errorf("%w: %w", errCenciNotStarted, err)
	}
	err = cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if err != nil && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	if outBuf.truncated {
		return "", errBuf.String(), err
	}
	return outBuf.String(), errBuf.String(), err
}

// coreReadiness is the test seam over the read-only Core check, pinned to the
// endpoint recorded at arm time.
var coreReadiness = herdr.CheckCoreAt

// startSupervisor is a test seam over the detached supervisor child's
// process start (#975), mirroring the package's existing command/
// processOwned seam shape (a var pointing at a default func, restorable via
// t.Cleanup).
var startSupervisor = defaultStartSupervisor

// awaitConfirmation is a test seam over defaultAwaitConfirmation, like
// startSupervisor.
var awaitConfirmation = defaultAwaitConfirmation

// supervisionParent is this process's parent (pid and start time), the only
// process whose requested record request may adopt (#1786): the daemon, for an
// arming child it spawned. Adoption also needs the record to name this process as
// the child the daemon started (#1888), so a sibling child of the same daemon cannot
// take it. It is read from the process table, never from the environment, so
// nothing a caller exports lets a `cenci babysit` skip the request or take over a
// record. A test seam, like startSupervisor.
var supervisionParent = func() procID { return procOf(os.Getppid()) }
