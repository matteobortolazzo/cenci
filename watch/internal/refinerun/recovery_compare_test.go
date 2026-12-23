package refinerun

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// probeCounts is every probe one classification made, through counting seams.
// coreGets are Terminal calls (the verified path) and legacyGets herdr.Probe calls
// (the schema 1 and 2 path); both are Core gets and are counted together.
type probeCounts struct {
	coreGets, legacyGets, container, host, env int
}

func (c probeCounts) core() int { return c.coreGets + c.legacyGets }

// counting wraps every Core, container and host probe of s and returns the counters.
func counting(s *Store) *probeCounts {
	c := &probeCounts{}
	terminal, legacy, procs, host, env := s.seams.Terminal, s.seams.Herdr, s.seams.LaunchProcesses, s.seams.HostProcess, s.seams.LaunchEnv
	s.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
		c.coreGets++
		return terminal(ctx, target)
	}
	s.seams.Herdr = func(ctx context.Context, target string) herdr.Result {
		c.legacyGets++
		return legacy(ctx, target)
	}
	s.seams.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		c.container++
		return procs(ctx, rt, container, id)
	}
	s.seams.HostProcess = func(pid int) HostState {
		c.host++
		return host(pid)
	}
	s.seams.LaunchEnv = func(pid int, start, id string) (bool, bool) {
		c.env++
		return env(pid, start, id)
	}
	return c
}

// The verified path must recover no slower in probe count than the schema 1 path
// where it matters to Core: at most one Core get per classification, for Lookup and
// for Reserve alike, counting the Terminal read and a legacy Herdr probe together.
// It logs the time to recover and the probe counts of both paths (run with -v); the
// failure condition is the count, never the wall time.
func TestRecoveryCompare_VerifiedPathIssuesAtMostOneCoreGetPerClassification(t *testing.T) {
	absent := modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 })
	legacyActive := world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1}
	legacyExited := world{herdr: map[string]herdr.Result{testAddress: herdr.Absent}}

	paths := []struct {
		name  string
		setup func(t *testing.T) (*Store, string) // the store and its record directory
		want  map[string]State
	}{
		{"schema 1, active", func(t *testing.T) (*Store, string) { return legacyStore(t, 1, legacyActive) }, map[string]State{"Lookup": Active, "Reserve": Active}},
		{"schema 1, exited", func(t *testing.T) (*Store, string) { return legacyStore(t, 1, legacyExited) }, map[string]State{"Lookup": Exited, "Reserve": Fresh}},
		{"schema 3, active and verified", func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		}, map[string]State{"Lookup": Active, "Reserve": Active}},
		{"schema 3, exited", func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), absent, containerPlacement)
		}, map[string]State{"Lookup": Exited, "Reserve": Fresh}},
		{"schema 3 host launch, active and verified", func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), modified(healthyWorld(), func(w *world) { w.envCarries = true }), hostPlacement)
		}, map[string]State{"Lookup": Active, "Reserve": Active}},
		{"schema 3 host launch, exited", func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.envGone = true }), hostPlacement)
		}, map[string]State{"Lookup": Exited, "Reserve": Fresh}},
	}
	for _, p := range paths {
		for _, op := range []string{"Lookup", "Reserve"} {
			t.Run(p.name+", "+op, func(t *testing.T) {
				s, _ := p.setup(t)
				counts := counting(s)
				k := testKey()

				start := time.Now()
				var res Result
				var err error
				if op == "Lookup" {
					res, err = s.Lookup(context.Background(), k)
				} else {
					res, err = s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID})
				}
				took := time.Since(start)

				t.Logf("%s %s: %v in %v; Core gets %d (Terminal %d + legacy Probe %d), host reads %d, launch-env reads %d, container probes %d",
					p.name, op, res.State, took, counts.core(), counts.coreGets, counts.legacyGets, counts.host, counts.env, counts.container)
				if err != nil || res.State != p.want[op] {
					t.Fatalf("%s = %v (%q), %v; want %v", op, res.State, res.Reason, err, p.want[op])
				}
				if counts.core() > 1 {
					t.Errorf("%s made %d Core gets (Terminal %d + legacy Probe %d); want at most 1 per classification", op, counts.core(), counts.coreGets, counts.legacyGets)
				}
				if counts.core() != 1 {
					t.Errorf("%s made %d Core gets; the classification must read Core exactly once", op, counts.core())
				}
			})
		}
	}
}

// The schema 1 path judges through the legacy Probe only and the verified path
// through the Terminal read only, so the combined count above cannot hide one path
// doing the other's work.
func TestRecoveryCompare_EachPathUsesItsOwnCoreRead(t *testing.T) {
	legacy, _ := legacyStore(t, 1, world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1})
	c := counting(legacy)
	if _, err := legacy.Lookup(context.Background(), testKey()); err != nil || c.legacyGets != 1 || c.coreGets != 0 || c.host != 0 {
		t.Errorf("schema 1: legacy Probe %d, Terminal %d, host reads %d, %v; want 1, 0, 0", c.legacyGets, c.coreGets, c.host, err)
	}
	verified, _ := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	c = counting(verified)
	if _, err := verified.Lookup(context.Background(), testKey()); err != nil || c.legacyGets != 0 || c.coreGets != 1 || c.host != 1 {
		t.Errorf("schema 3: legacy Probe %d, Terminal %d, host reads %d, %v; want 0, 1, 1", c.legacyGets, c.coreGets, c.host, err)
	}
}

// legacyStore is a store holding a confirmed Herdr record of schema (1 or 2) that
// the probes of w judge.
func legacyStore(t *testing.T, schema int, w world) (*Store, string) {
	t.Helper()
	s, dir := newTestStore(t, w.seams())
	path := writeRecordFile(t, dir, testKey(), legacyRecordJSONSchema(t, schema, testKey(), BackendHerdr, true))
	if _, err := os.Lstat(path); err != nil {
		t.Fatal(err)
	}
	return s, dir
}
