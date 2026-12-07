package babysit

import "time"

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
