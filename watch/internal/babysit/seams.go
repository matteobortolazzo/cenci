package babysit

import (
	"os"
	"os/exec"
	"time"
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
