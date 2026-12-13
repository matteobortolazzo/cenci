package run

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// A Herdr launch reads the calling terminal's space through $HC_TERMINAL_ID
	// (#1778). Developers run this suite from real Core terminals, so no test may
	// inherit it: each one that wants a calling terminal sets its own.
	if err := os.Unsetenv("HC_TERMINAL_ID"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
