//go:build cenci_testhooks

package run

import "time"

// SetHerdrLaunchTimeoutForTest sets both bounds of a `herdr-core run` call, the
// launch timeout and the wait delay, to d and returns a function that restores
// the previous values. It exists only so tests in other packages
// (internal/dispatch) can get a real launch timeout without waiting 30s;
// production code must not call it.
func SetHerdrLaunchTimeoutForTest(d time.Duration) (restore func()) {
	timeout, waitDelay := herdrLaunchTimeout, herdrLaunchWaitDelay
	herdrLaunchTimeout, herdrLaunchWaitDelay = d, d
	return func() { herdrLaunchTimeout, herdrLaunchWaitDelay = timeout, waitDelay }
}
