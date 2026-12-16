package babysit

import (
	"path/filepath"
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

// ConfirmSupervisionForTest confirms generation gen of (repo, pr) with this process
// as the owner, as the detached supervisor does once it holds the lock. This
// process is live, so the record then reads as a live confirmed owner.
func ConfirmSupervisionForTest(repo, pr string, gen int64) error {
	dir, err := stateDir("")
	if err != nil {
		return err
	}
	return openSupervision(dir).confirm(repo, pr, gen, selfProc())
}

// StopSupervisionForTest stops generation gen of (repo, pr) as a host stop does
// (no owner required), so the record reads stopped.
func StopSupervisionForTest(repo, pr string, gen int64) error {
	dir, err := stateDir("")
	if err != nil {
		return err
	}
	return openSupervision(dir).stop(repo, pr, gen, nil)
}

// SupervisionRecordPathForTest is where the record of (repo, pr) is filed, so a
// test can corrupt, replace or compare the file. It is "" when the state
// directory cannot be resolved.
func SupervisionRecordPathForTest(repo, pr string) string {
	dir, err := stateDir("")
	if err != nil {
		return ""
	}
	return filepath.Join(dir, supervisionDirName, statePath("", repo, pr))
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
