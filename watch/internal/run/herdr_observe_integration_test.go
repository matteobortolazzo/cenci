package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// Two disposable Core sessions use the real machine protocol over local pipes.
// No SSH, tmux, cenci hooks or real accounts are involved.
func TestHerdrCoreObservations(t *testing.T) {
	// The shared setup must override an explicit socket as well as HC_SESSION.
	t.Setenv("HC_SOCKET", filepath.Join(t.TempDir(), "inherited.sock"))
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
	var latest herdr.Observation
	await := func(label string, ready func(herdr.Observation) bool) herdr.Observation {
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
				last, latest = v, v
				if ready(v) {
					return v
				}
			}
		}
	}
	wait := func(label string, ready func(herdr.Observation) bool) herdr.Observation {
		t.Helper()
		return await(label, func(v herdr.Observation) bool { return !v.Stale && ready(v) })
	}
	// refresh returns the newest published view without waiting for one.
	refresh := func() herdr.Observation {
		for {
			select {
			case v, ok := <-stream:
				if !ok {
					return latest
				}
				latest = v
			default:
				return latest
			}
		}
	}
	// verify follows the stamp-then-read rule: the epoch is stamped first and
	// the terminal read afterwards, so a reconnect in between can only leave the
	// stamp older than the read, which Bind answers with reverify.
	verify := func(address string) (herdr.Identity, uint64) {
		t.Helper()
		epoch := refresh().Epoch
		term, res := herdr.Inspect(t.Context(), address)
		if res != herdr.Present {
			t.Fatalf("Inspect(%s) = %v, want present", address, res)
		}
		return herdr.Identity{Address: term.Address, Name: term.Name, CreatedMs: term.CreatedMs, Pid: term.Pid}, epoch
	}
	// bind verifies and judges against the newest view. The periodic resync and
	// a peer-set change also advance the epoch, so a reverify is retried, each
	// attempt stamping again before it reads.
	bind := func(address string) (herdr.Identity, uint64, herdr.Binding) {
		t.Helper()
		var (
			id    herdr.Identity
			epoch uint64
			b     herdr.Binding
		)
		for range 3 {
			id, epoch = verify(address)
			if b = herdr.Bind(refresh(), address, id, epoch); b.Verdict != herdr.Reverify {
				break
			}
		}
		return id, epoch, b
	}
	wait("empty combined snapshot", func(v herdr.Observation) bool {
		return len(v.Terminals) == 0 && v.Machines["box"].State == "connected"
	})
	const reporter = `printf '\033]7501;state=working:app=codex\007'
while [ ! -e "$1" ]; do sleep 0.05; done
printf '\033]7501;state=blocked:kind=question:app=codex\007'
exec sleep 120`
	gate := filepath.Join(c.dir, "ready")
	c.mustRun("run", "--bg", "--no-parent", "--name", "obs-reporter", "--", "/bin/sh", "-c", reporter, "test", gate)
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
	// The reporter's identity is read from Core, not from a label or a report,
	// and binds without any hook event.
	id, stamp, b := bind("t1")
	if b.Verdict != herdr.Bound || b.Lifecycle != herdr.LifecycleLive {
		t.Fatalf("reporter t1 after verification at epoch %d = %+v, want bound and live", stamp, b)
	}
	// Compare repeated existence checks against the same immutable view.
	// The diagnostic probe is local-only, so use the same local address.
	before := refresh().Stats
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
	t.Logf("stream stats around both loops: before %+v, after %+v", before, refresh().Stats)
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
	restarted := wait("reconnect after restart", func(v herdr.Observation) bool {
		return v.Epoch > stamp && v.Terminals["t3"].State == "live" && both(v, "blocked") && v.Machines["box"].State == "connected" && v.Machines[""].ID == started.Machines[""].ID
	})
	t.Logf("restart to reconciled multi-machine view: %s, Stats.Converge %s, stats %+v", time.Since(at), restarted.Stats.Converge, restarted.Stats)
	// The verification predates the new subscription, so it must be repeated.
	// This is asserted once, never retried into a pass.
	if got := herdr.Bind(restarted, "t1", id, stamp); got.Verdict != herdr.Reverify {
		t.Fatalf("old verification at epoch %d against epoch %d = %+v, want reverify", stamp, restarted.Epoch, got)
	}
	oldStamp := stamp
	if _, stamp, b = bind("t1"); b.Verdict != herdr.Bound || stamp <= oldStamp {
		t.Fatalf("fresh verification at epoch %d (old %d) = %+v, want bound", stamp, oldStamp, b)
	}
	c.mustRun("machine", "rm", "box")
	wait("forgotten peer", func(v herdr.Observation) bool {
		_, machine := v.Machines["box"]
		_, terminal := v.Terminals["box/t1"]
		return !machine && !terminal && v.Terminals["t1"].Status != nil
	})
	// A program that exits 0 reports finished or removed, never a refusal.
	start := func(name string, argv ...string) string {
		t.Helper()
		out := c.mustRun(append([]string{"--json", "run", "--bg", "--no-parent", "--name", name, "--"}, argv...)...)
		var receipt struct {
			Address string `json:"address"`
		}
		if err := json.Unmarshal([]byte(out), &receipt); err != nil || !herdrLocalAddress.MatchString(receipt.Address) {
			t.Fatalf("%s receipt = %q, want a JSON object with a terminal address", name, out)
		}
		return receipt.Address
	}
	exitGate := filepath.Join(c.dir, "exit")
	exiter := start("obs-exiter", "/bin/sh", "-c", `while [ ! -e "$1" ]; do sleep 0.05; done; exit 0`, "test", exitGate)
	wait("exiting program live", func(v herdr.Observation) bool { return v.Terminals[exiter].State == "live" })
	exID, exStamp, b := bind(exiter)
	if b.Verdict != herdr.Bound {
		t.Fatalf("exiting program %s before exit = %+v, want bound", exiter, b)
	}
	if err := os.WriteFile(exitGate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gone := wait("exited program", func(v herdr.Observation) bool {
		l := herdr.Bind(v, exiter, exID, exStamp).Lifecycle
		return l == herdr.LifecycleFinished || l == herdr.LifecycleRemoved
	})
	switch b = herdr.Bind(gone, exiter, exID, exStamp); {
	case b.Verdict == herdr.Refused:
		t.Errorf("exited program %s = %+v, want it never refused", exiter, b)
	case b.Lifecycle == herdr.LifecycleFinished && b.Program != herdr.ProgramNone:
		t.Errorf("finished program %s = %+v, want program none", exiter, b)
	case b.Lifecycle == herdr.LifecycleRemoved && b.Verdict == herdr.Bound:
		t.Errorf("removed program %s = %+v, want it not bound", exiter, b)
	}
	// Whatever address Core gives a new terminal, the earlier identity never
	// binds to it. At its own address it can only be the finished launch.
	successor := start("obs-successor", "sleep", "120")
	view := wait("new terminal", func(v herdr.Observation) bool { return v.Terminals[successor].State == "live" })
	if got := herdr.Bind(view, successor, exID, exStamp); got.Verdict == herdr.Bound {
		t.Errorf("earlier identity at the new terminal %s = %+v, want it never bound", successor, got)
	}
	if got := herdr.Bind(view, exiter, exID, exStamp); got.Verdict == herdr.Bound && got.Lifecycle != herdr.LifecycleFinished {
		t.Errorf("earlier identity at its own address %s = %+v, want bound only while finished", exiter, got)
	}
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
	// Last, because stopping Core may end its terminals: a second stream sees
	// Core go away as stale, then converges on a fresh view once it answers.
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	stream, latest = herdr.Observe(ctx2), herdr.Observation{}
	first := wait("second stream snapshot", func(herdr.Observation) bool { return true })
	c.mustRun("server", "stop")
	down := await("stale while Core is unreachable", func(v herdr.Observation) bool { return v.Stale })
	at = time.Now()
	c.mustRun("server", "start")
	back := wait("fresh view once Core answers", func(v herdr.Observation) bool { return v.Epoch > down.Epoch })
	t.Logf("failed connection to fresh view: %s, Stats.Converge %s, stats %+v", time.Since(at), back.Stats.Converge, back.Stats)
	if back.Stats.Reconnects <= first.Stats.Reconnects {
		t.Errorf("Reconnects = %d after Core returned, want more than %d", back.Stats.Reconnects, first.Stats.Reconnects)
	}
}
