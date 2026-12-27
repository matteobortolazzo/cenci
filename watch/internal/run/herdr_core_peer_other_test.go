//go:build !linux

package run

import "testing"

// peerPid is Linux only, like every real-Core test (startIsolatedCore).
func peerPid(t *testing.T, _ string) int {
	t.Helper()
	t.Fatal("reading a socket's peer requires Linux")
	return 0
}
