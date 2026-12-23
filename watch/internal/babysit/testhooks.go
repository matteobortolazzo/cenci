//go:build cenci_testhooks

package babysit

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// SetCheckSettleForTest sets the pre-merge recheck's settle read count and the
// interval between reads (#1622) and returns a function that restores the
// previous values. It exists only so tests in other packages
// (internal/dispatch, whose chain tests reach babysit.Run) can skip the
// production 3 reads 20s apart; production code must not call it.
func SetCheckSettleForTest(reads int, interval time.Duration) (restore func()) {
	originalReads, originalInterval := checkSettleReads, checkSettleInterval
	checkSettleReads, checkSettleInterval = reads, interval
	return func() { checkSettleReads, checkSettleInterval = originalReads, originalInterval }
}

// The next four hooks (#1786) exist only so tests in other packages
// (internal/daemon, whose forwarded-arm tests drive the real record) can play the
// detached supervisor and read the record without exporting the store.
// Production code must not call them. All of them act on the state directory the
// forwarded API uses (stateDir with no override), so a test isolates
// XDG_STATE_HOME first.

// hostSupervision opens the supervision store under the host state directory
// (stateDir with no override), as the forwarded API does.
func hostSupervision() (*supervisionStore, error) {
	dir, err := stateDir("")
	if err != nil {
		return nil, err
	}
	return openSupervision(dir), nil
}

// ConfirmSupervisionForTest confirms generation gen of (repo, pr) with this process
// as the owner, as the detached supervisor does once it holds the lock. This
// process is live, so the record then reads as a live confirmed owner.
func ConfirmSupervisionForTest(repo, pr string, gen int64) error {
	sup, err := hostSupervision()
	if err != nil {
		return err
	}
	return sup.confirm(repo, pr, gen, selfProc())
}

// StopSupervisionForTest stops generation gen of (repo, pr) as a host stop does
// (no owner required), so the record reads stopped.
func StopSupervisionForTest(repo, pr string, gen int64) error {
	sup, err := hostSupervision()
	if err != nil {
		return err
	}
	return sup.stop(repo, pr, gen, nil)
}

// SupervisionRecordPathForTest is where the record of (repo, pr) is filed, so a
// test can corrupt, replace or compare the file. It is "" when the state
// directory cannot be resolved.
func SupervisionRecordPathForTest(repo, pr string) string {
	sup, err := hostSupervision()
	if err != nil {
		return ""
	}
	return filepath.Join(sup.dir, statePath("", repo, pr))
}

// SetSupervisionProbeForTest replaces the process probe behind every liveness
// decision on the record (start time and aliveness per pid) and returns a function
// that restores the previous one. A test counts probes or declares a process gone
// through it.
func SetSupervisionProbeForTest(probe func(pid int) (start string, alive bool)) (restore func()) {
	original := supervisionProbe
	supervisionProbe = probe
	return func() { supervisionProbe = original }
}

// RecoveryHost is the host side of a recovery start (#1850): what the daemon's
// tests replace so the real Recovery.Scan runs without gh, tmux or a process.
// A nil field leaves the real behavior in place.
type RecoveryHost struct {
	// Gh answers every `gh` call of the scan and of the start.
	Gh func(args ...string) (stdout, stderr string, err error)
	// HasSession answers the launch-target probe.
	HasSession func(socket, session string) (bool, error)
	// Start stands in for the detached supervisor's process start.
	Start func(cmd *exec.Cmd) error
	// Await stands in for the bounded wait on the child's confirmation: true reports
	// the claim confirmed, false that the wait ran out. It confirms through
	// ConfirmSupervisionForTest when the test wants a live owner.
	Await func(repo, pr string, gen int64) (confirmed bool)
}

// SetRecoveryHostForTest installs h and returns a function that restores the
// previous seams (#1850, plan Q10). Like the other hooks it exists only so tests in
// other packages can drive the real Recovery.Scan; production code must not call it.
func SetRecoveryHostForTest(h RecoveryHost) (restore func()) {
	originalGh, originalSession, originalStart, originalAwait := execGh, tmuxHasSession, startSupervisor, awaitConfirmation
	if h.Gh != nil {
		execGh = h.Gh
	}
	if h.HasSession != nil {
		tmuxHasSession = h.HasSession
	}
	if h.Start != nil {
		startSupervisor = h.Start
	}
	if h.Await != nil {
		awaitConfirmation = func(_ *supervisionStore, repo, pr string, gen int64, _ *exec.Cmd) waitResult {
			if h.Await(repo, pr, gen) {
				return waitConfirmed
			}
			return waitTimeout
		}
	}
	return func() {
		execGh, tmuxHasSession, startSupervisor, awaitConfirmation = originalGh, originalSession, originalStart, originalAwait
	}
}

// lostSupervisorPID is a pid no process is expected to hold: a record naming it
// reads as a supervisor that died.
const lostSupervisorPID = 4_100_000

// SeedLostSupervisionForTest writes a confirmed supervision record of (repo, pr)
// whose owner is gone, as a supervisor that died leaves it (#1850), in the state
// directory the forwarded API uses.
func SeedLostSupervisionForTest(repo, pr string) error {
	return SeedConfirmedSupervisionForTest(repo, pr, lostSupervisorPID, "5")
}

// SeedConfirmedSupervisionForTest writes a confirmed supervision record of (repo, pr)
// whose owner is pid with start as its recorded start time (#1851): a pid and start
// that no process holds seeds a supervisor that died, a live process's pid with
// another start time seeds a reused pid, and its own start time a live owner. The
// requester is the owner itself, never this process. It writes in the state
// directory the forwarded API uses.
func SeedConfirmedSupervisionForTest(repo, pr string, pid int, start string) error {
	dir, err := stateDir("")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	owner := procID{PID: pid, Start: start}
	sup := openSupervision(dir)
	_, rec, err := sup.request(repo, pr, originOf("", owner), owner)
	if err != nil {
		return err
	}
	return sup.confirm(repo, pr, rec.Generation, owner)
}

// SetSupervisionClockForTest replaces the clock behind every record write, the arming
// grace and the recovery's retry delays (#1851) and returns a function that restores
// the previous one, so a test steps through a retry delay without waiting for it.
func SetSupervisionClockForTest(now func() time.Time) (restore func()) {
	original := supervisionNow
	supervisionNow = now
	return func() { supervisionNow = original }
}

// OwnerChecks is what CountOwnerChecksForTest counted since it was installed.
type OwnerChecks struct {
	// Total is every comparison of a file's owner with the uid. A read of a babysit
	// state file makes two (the path, then the opened file), a read of a supervision
	// record or a recovery attempt file one (the path).
	Total int
	// StateFiles is the babysit state files actually opened and read: each is counted
	// once, at the check of its opened file.
	StateFiles int
	// Records is the supervision record and attempt files read, each counted at the
	// check of its path. A file that does not exist is checked by nothing.
	Records int
	// Polling is the owner checks made inside the confirmation wait, whose poll loop
	// runs as often as the child's start time allows. They are counted here and in none
	// of the three fields above, which stay deterministic.
	Polling int
}

// CountOwnerChecksForTest counts the owner checks behind every read of the babysit
// state directory (#1851) without changing any answer, and returns the counts so far
// and a function that restores the previous check. The refinements classify each
// check by the function that made it (trustedFile for a path check, readStateBytesStrict
// for the opened-file check of a state file, defaultAwaitConfirmation anywhere up the
// stack for the poll), so a rename makes the refined counts read zero and an exact-count
// test fail rather than pass.
func CountOwnerChecksForTest() (read func() OwnerChecks, restore func()) {
	original := supervisionUID
	var total, states, records, polling atomic.Int64
	supervisionUID = func() int {
		pcs := make([]uintptr, 24)
		n := runtime.Callers(2, pcs)
		var stack []string
		frames := runtime.CallersFrames(pcs[:n])
		for {
			f, more := frames.Next()
			stack = append(stack, f.Function)
			if !more {
				break
			}
		}
		switch {
		case slices.ContainsFunc(stack, func(fn string) bool { return strings.HasSuffix(fn, ".defaultAwaitConfirmation") }):
			polling.Add(1)
		case strings.HasSuffix(stack[0], ".readStateBytesStrict"):
			total.Add(1)
			states.Add(1)
		case strings.HasSuffix(stack[0], ".trustedFile"):
			total.Add(1)
			if len(stack) < 2 || !strings.HasSuffix(stack[1], ".readStateBytesStrict") {
				records.Add(1)
			}
		default:
			total.Add(1)
		}
		return original()
	}
	read = func() OwnerChecks {
		return OwnerChecks{Total: int(total.Load()), StateFiles: int(states.Load()), Records: int(records.Load()), Polling: int(polling.Load())}
	}
	return read, func() { supervisionUID = original }
}
