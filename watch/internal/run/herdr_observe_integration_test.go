package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Two disposable Core sessions use the real machine protocol over local pipes.
// No SSH, tmux, cenci hooks or real accounts are involved.
func TestHerdrCoreObservations(t *testing.T) {
	t.Setenv("HC_SOCKET", "")
	c := startIsolatedCore(t)
	t.Cleanup(func() {
		c.run("machine", "rm", "box")
		t.Setenv("HC_SESSION", "peer")
		c.run("server", "stop")
	})
	c.mustRun("machine", "add", "--name", "box", "--session", "peer", "--via", "sh -c")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := herdr.Observe(ctx)
	wait := func(label string, ready func(herdr.Observation) bool) herdr.Observation {
		t.Helper()
		timer := time.NewTimer(12 * time.Second)
		defer timer.Stop()
		var last herdr.Observation
		for {
			select {
			case <-timer.C:
				t.Fatalf("waiting for %s: stale=%t, machines=%d, terminals=%v", label, last.Stale, len(last.Machines), last.Terminals)
			case v, ok := <-stream:
				if !ok {
					t.Fatalf("observer stopped waiting for %s", label)
				}
				last = v
				if !v.Stale && ready(v) {
					return v
				}
			}
		}
	}
	wait("empty combined snapshot", func(v herdr.Observation) bool {
		return len(v.Terminals) == 0 && v.Machines["box"].State == "connected"
	})
	const reporter = `printf '\033]7501;state=working:app=codex\007'
while [ ! -e "$1" ]; do sleep 0.05; done
printf '\033]7501;state=blocked:kind=question:app=codex\007'
exec sleep 120`
	gate := filepath.Join(c.dir, "ready")
	c.mustRun("run", "--bg", "--no-parent", "--", "/bin/sh", "-c", reporter, "test", gate)
	c.mustRun("run", "--on", "box", "--bg", "--no-parent", "--", "/bin/sh", "-c", reporter, "test", gate)
	c.mustRun("run", "--bg", "--no-parent", "--", "sleep", "120")
	both := func(v herdr.Observation, word string) bool {
		a, b := v.Terminals["t1"], v.Terminals["box/t1"]
		return a.Status != nil && b.Status != nil && a.Status.State == word && b.Status.State == word && a.Status.App == "codex" && b.Status.App == "codex"
	}
	started := wait("two working agents and one silent program", func(v herdr.Observation) bool {
		quiet := v.Terminals["t2"]
		return both(v, "working") && quiet.State == "live" && quiet.Status == nil && !quiet.Reported
	})
	if started.Machines[""].ID == "" || started.Machines["box"].ID == "" || started.Machines[""].ID == started.Machines["box"].ID {
		t.Fatal("expected distinct local and remote Core identities")
	}
	// Compare repeated existence checks against the same immutable view.
	// The diagnostic probe is local-only, so use the same local address.
	at := time.Now()
	for range 10 {
		if got := herdr.Probe(t.Context(), "t1"); got != herdr.Present {
			t.Fatalf("local probe = %v", got)
		}
	}
	t.Logf("10 local CLI probes (10 processes): %s", time.Since(at))
	at = time.Now()
	for range 10 {
		if started.Terminals["t1"].State != "live" {
			t.Fatal("snapshot lost its live terminal")
		}
	}
	t.Logf("10 local snapshot reads (no process or request): %s", time.Since(at))
	at = time.Now()
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wait("two blocked agents", func(v herdr.Observation) bool {
		return both(v, "blocked") && v.Terminals["t1"].Turn == 1 && v.Terminals["box/t1"].Turn == 1
	})
	t.Logf("two-machine working to blocked convergence including reporter delay: %s", time.Since(at))
	at = time.Now()
	c.mustRun("server", "restart")
	c.mustRun("run", "--bg", "--no-parent", "--", "sleep", "90")
	wait("reconnect after restart", func(v herdr.Observation) bool {
		return v.Terminals["t3"].State == "live" && both(v, "blocked") && v.Machines["box"].State == "connected" && v.Machines[""].ID == started.Machines[""].ID
	})
	t.Logf("restart to reconciled multi-machine view: %s", time.Since(at))
	c.mustRun("machine", "rm", "box")
	wait("forgotten peer", func(v herdr.Observation) bool {
		_, machine := v.Machines["box"]
		_, terminal := v.Terminals["box/t1"]
		return !machine && !terminal && v.Terminals["t1"].Status != nil
	})
	cancel()
	// A coalesced view may already be buffered when cancellation wins.
	drain := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-stream:
		case <-drain:
			t.Fatal("observer did not stop")
		}
	}
	if got := herdr.Probe(t.Context(), "t1"); got != herdr.Present {
		t.Fatalf("disconnect affected reporting program: %v", got)
	}
}
