package readiness

import (
	"fmt"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
	"net"
	"strings"
	"testing"
)

func TestSetupRequiresPositiveEvidenceFromAnAlreadyRunningDaemon(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CENCI_SOCKET_DIR", t.TempDir())
	if err := CheckRunnerSupport("o/r"); err != nil {
		t.Fatalf("fresh machine: %v", err)
	}
	for _, tc := range []struct {
		wire string
		want bool
	}{
		{`{"timestamp":"legacy","windows":[],"summary":{}}`, false},
		{`{"localModeSupport":true,"windows":[],"summary":{}}`, true},
		{`{malformed`, false},
	} {
		t.Run(tc.wire, func(t *testing.T) {
			l, err := net.Listen("unix", watch.DefaultSocketPath())
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, err := l.Accept()
				if err == nil {
					_, _ = fmt.Fprintln(c, tc.wire)
					_ = c.Close()
				}
			}()
			err = CheckRunnerSupport("o/r")
			_ = l.Close()
			<-done
			if (err == nil) != tc.want || (strings.Contains(tc.wire, "legacy") && !strings.Contains(err.Error(), "daemon restart")) {
				t.Fatalf("got %v, want support=%v", err, tc.want)
			}
		})
	}
}
