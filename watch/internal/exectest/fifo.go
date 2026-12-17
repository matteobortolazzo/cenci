package exectest

import (
	"os"
	"syscall"
	"testing"
)

// MakeFIFO creates a FIFO with no writer at path. Its cleanup opens the FIFO
// write-only and non-blocking and closes it at once: that open counts as a
// writer, so it releases a reader stuck in a blocking open of the path (and
// fails with ENXIO, ignored, when no reader is waiting, so it never blocks). A
// red run therefore cannot leak a goroutine that holds the test binary open.
func MakeFIFO(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	t.Cleanup(func() {
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	})
}
