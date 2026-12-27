package refinerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

func TestInventoryEmptyStoreCreatesNothing(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	if row, err := s.InspectKey(t.Context(), testKey()); err != nil || row.State != Fresh || row.Record != (Record{}) {
		t.Fatalf("inspect absent store: %v, %v", row.State, err)
	}
	if rows, err := s.Inventory(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("absent store: %d rows, %v", len(rows), err)
	}
	if _, err := os.Lstat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent parent changed: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	before := imageOf(t, dir)
	if rows, err := s.Inventory(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("empty store: %d rows, %v", len(rows), err)
	}
	before.assertSame(t, dir)
}

func TestInventoryClassifiesAllWithoutRemovingExitsOrReturningGenerations(t *testing.T) {
	s, dir := newTestStore(t, threeRunsSeams())
	seedThreeRuns(t, s)
	before := imageOf(t, dir)
	rows, err := s.Inventory(t.Context())
	if err != nil || len(rows) != 3 {
		t.Fatalf("got %d rows, %v", len(rows), err)
	}
	want := map[string]Verdict{
		testLaunchID:  VerdictUnknown, // tmux active lacks Herdr evidence
		otherLaunchID: VerdictExited,
		thirdLaunchID: VerdictVerified,
	}
	for _, row := range rows {
		v, ok := want[row.Record.LaunchID]
		if !ok || row.Verdict != v || row.Record.Generation != "" {
			t.Fatalf("unexpected or unredacted verdict %v for #%d", row.Verdict, row.Record.Issue)
		}
		delete(want, row.Record.LaunchID)
	}
	before.assertSame(t, dir)
}

func TestInventoryDistinguishesUnreachablePendingAndProvenExit(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), world{}, containerPlacement)
	l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID}
	mustReserve(t, s, exitedRunKey, l)
	before := imageOf(t, dir)
	for _, tc := range []struct {
		core herdr.Result
		want Verdict
	}{
		{herdr.Unreachable, VerdictUnknown},
		{herdr.Absent, VerdictExited},
	} {
		s.seams = world{core: tc.core, reserverStart: testStart}.seams().withDefaults()
		rows, err := s.Inventory(t.Context())
		if err != nil || len(rows) != 2 {
			t.Fatalf("got %d rows, %v", len(rows), err)
		}
		got := make(map[string]Verdict)
		for _, row := range rows {
			got[row.Record.LaunchID] = row.Verdict
			if row.Record.Generation != "" {
				t.Fatal("returned a private generation")
			}
		}
		if len(got) != 2 || got[testLaunchID] != tc.want || got[otherLaunchID] != VerdictPending {
			t.Errorf("Core %v: expected %v and pending", tc.core, tc.want)
		}
		before.assertSame(t, dir)
	}
}

func TestTicketClaimFindsUnreadableLaunchButNotProvenExit(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), world{}, containerPlacement)
	key := testKey()
	broken := key
	broken.Workflow = WorkflowMergeRepair
	name, err := broken.fileName()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := imageOf(t, dir)
	if _, err := s.Inventory(t.Context()); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected broken inventory: %v", err)
	}
	s.seams = world{core: herdr.Unreachable}.seams().withDefaults()
	if workflow, err := s.TicketClaim(t.Context(), key.Repo, key.Issue); err != nil || workflow != key.Workflow {
		t.Fatalf("lost the requested ticket with a retained run: %q, %v", workflow, err)
	}
	if workflow, err := s.TicketClaim(t.Context(), key.Repo, key.Issue+1); err != nil || workflow != "" {
		t.Fatalf("unrelated ticket: %q, %v", workflow, err)
	}
	s.seams = world{core: herdr.Absent}.seams().withDefaults()
	if workflow, err := s.TicketClaim(t.Context(), key.Repo, key.Issue); !errors.Is(err, ErrCorrupt) || workflow != "" {
		t.Fatalf("expected the corrupt key after a proven exit: %q, %v", workflow, err)
	}
	before.assertSame(t, dir)
}

func TestTicketClaimRetainsChangingRunWithCorruptNeighbor(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	writeRecordFile(t, dir, exitedRunKey, []byte("{"))
	key := testKey()
	probe := s.seams.Terminal
	changed := false
	s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		rewriteRecord(t, recordPath(t, dir, key), map[string]any{"generation": testGeneration})
		changed = true
		return probe(ctx, address)
	}
	if workflow, err := s.TicketClaim(t.Context(), key.Repo, key.Issue); err != nil || workflow != key.Workflow || !changed {
		t.Fatalf("lost the ticket claim while its run was being replaced: %q, %v", workflow, err)
	}
}

func TestInventoryDeadReservationIsNotAnExit(t *testing.T) {
	s, dir := newTestStore(t, Seams{
		Process:    func(int) (string, bool) { return "", false },
		Herdr:      func(context.Context, string) herdr.Result { return herdr.Absent },
		HostLaunch: func(context.Context, string, string) HostScan { return HostClear },
		Runtimes:   func() []string { return nil },
	})
	mustReserve(t, s, testKey(), Launch{LauncherPID: testPID, Backend: BackendHerdr, LaunchID: testLaunchID})
	before := imageOf(t, dir)
	rows, err := s.Inventory(t.Context())
	if err != nil || len(rows) != 1 || rows[0].State != Unknown || rows[0].Verdict != VerdictUnknown {
		t.Fatalf("dead launcher with no named terminal must retain its slot: %v, %v", rows, err)
	}
	if row, err := s.InspectKey(t.Context(), testKey()); err != nil || row.State != Unknown || row.Record.Generation != "" {
		t.Fatalf("dead launcher inspect: %v, %v", row.State, err)
	}
	before.assertSame(t, dir)
	fleet := NewForFleet(dir, Options{Seams: s.seams})
	if row, err := fleet.Lookup(t.Context(), testKey()); err != nil || row.State != Unknown {
		t.Fatalf("admission released a dead launcher while its child may still start: %+v, %v", row, err)
	}
	before.assertSame(t, dir)
}

func TestFleetRetainedTerminalNeedsFinishedIdentityAndBothProcessChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*world)
		want   Verdict
	}{
		{"finished", func(*world) {}, VerdictExited},
		{"live", func(w *world) { w.term.State = "live" }, VerdictUnknown},
		{"lost", func(w *world) { w.term.State = "lost" }, VerdictUnknown},
		{"different pid", func(w *world) { w.term.Pid++ }, VerdictUnknown},
		{"different address", func(w *world) { w.term.Address = "t3" }, VerdictUnknown},
		{"host still present", func(w *world) { w.envGone = false }, VerdictUnknown},
		{"host unreadable", func(w *world) { w.envGone = false; w.host = HostState{} }, VerdictUnknown},
		{"sandbox still running", func(w *world) { w.procs = 1 }, VerdictUnknown},
		{"sandbox unreadable", func(w *world) { w.procsErr = sandbox.ErrUnreadableProcesses }, VerdictUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := healthyWorld()
			w.term.State, w.envGone, w.procs = "finished", true, 0
			tc.change(&w)
			// The ordinary and the fleet store judge a retained terminal alike
			// (#2028). Each gets its own record: a proven Lookup deletes it.
			for _, kind := range []string{"ordinary", "fleet"} {
				s, dir := herdrRun(t, healthyWorld(), w, containerPlacement)
				if kind == "fleet" {
					s = NewForFleet(dir, Options{Seams: w.seams()})
				}
				before := imageOf(t, dir)
				if row, err := s.InspectKey(t.Context(), testKey()); err != nil || row.Verdict != tc.want {
					t.Errorf("%s inspection = %v, %v; want %v", kind, row.Verdict, err, tc.want)
				}
				if rows, err := s.Inventory(t.Context()); err != nil || len(rows) != 1 || rows[0].Verdict != tc.want {
					t.Errorf("%s inventory = %+v, %v; want %v", kind, rows, err, tc.want)
				}
				before.assertSame(t, dir)
				if row, err := s.Lookup(t.Context(), testKey()); err != nil || row.Verdict != tc.want {
					t.Errorf("%s admission = %v, %v; want %v", kind, row.Verdict, err, tc.want)
				}
			}
		})
	}
}

func TestInspectIsBoundedToOneUnchangedRecord(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	writeRecordFile(t, dir, exitedRunKey, []byte("{"))
	before := imageOf(t, dir)
	for _, tc := range []struct {
		world world
		want  Verdict
	}{{healthyWorld(), VerdictVerified}, {world{core: herdr.Absent}, VerdictExited}} {
		s.seams = tc.world.seams().withDefaults()
		got, err := s.InspectKey(t.Context(), testKey())
		if err != nil || got.Verdict != tc.want || got.Record.Generation != "" || got.Record.LaunchID != testLaunchID {
			t.Fatalf("inspect with damaged neighbor: %v, %v", got.Verdict, err)
		}
	}
	if got, err := s.InspectKey(t.Context(), exitedRunKey); err == nil || got.State != Unknown {
		t.Fatalf("inspected corrupt record: %v, %v", got.State, err)
	}
	before.assertSame(t, dir)
	s.seams = healthyWorld().seams().withDefaults()
	probe := s.seams.Terminal
	s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		rewriteRecord(t, recordPath(t, dir, testKey()), map[string]any{"generation": testGeneration})
		return probe(ctx, address)
	}
	got, err := s.InspectKey(t.Context(), testKey())
	if err == nil || got.State != Unknown || got.Record != (Record{}) {
		t.Fatalf("exposed a replaced record: %v, %v", got.State, err)
	}
}

func TestInventoryAtLimitAndInspectBeyondLimit(t *testing.T) {
	s, dir := newTestStore(t, world{reserverStart: testStart}.seams())
	key := testKey()
	reserve := func() {
		mustReserve(t, s, key, Launch{
			LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr,
			LaunchID: fmt.Sprintf("%032x", key.Issue),
		})
		key.Issue++
	}
	for range InventoryLimit {
		reserve()
	}
	if err := os.WriteFile(filepath.Join(dir, "temp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.Inventory(t.Context()); err != nil || len(rows) != InventoryLimit {
		t.Fatalf("inventory at the limit: %d rows, %v", len(rows), err)
	}
	reserve() // A non-fleet writer can still create an unrelated record.
	if rows, err := s.Inventory(t.Context()); err == nil || len(rows) != 0 {
		t.Fatalf("oversized inventory: %d rows, %v", len(rows), err)
	}
	if row, err := s.InspectKey(t.Context(), testKey()); err != nil || row.Verdict != VerdictPending {
		t.Fatalf("cannot inspect an existing assignment: %v, %v", row.Verdict, err)
	}
}

func TestInventoryDiscardsIncompleteResults(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*testing.T, *Store, string)
	}{
		{"duplicate launch", func(t *testing.T, s *Store, _ string) {
			setupRecord(t, s, exitedRunKey, BackendHerdr, false)
		}},
		{"corrupt record", func(t *testing.T, _ *Store, dir string) {
			writeRecordFile(t, dir, exitedRunKey, []byte("{"))
		}},
		{"untrusted record", func(t *testing.T, _ *Store, dir string) {
			if err := os.Symlink(recordPath(t, dir, testKey()), recordPath(t, dir, exitedRunKey)); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversized directory", func(t *testing.T, _ *Store, dir string) {
			for i := range 1025 {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("temp-%d", i)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			tc.set(t, s, dir)
			before := imageOf(t, dir)
			if rows, err := s.Inventory(t.Context()); err == nil || len(rows) != 0 {
				t.Fatalf("wanted no inventory, got %d rows, %v", len(rows), err)
			}
			before.assertSame(t, dir)
		})
	}
}

func TestInventoryFailsClosedOnConcurrentChangesAndCancellation(t *testing.T) {
	for _, change := range []string{"addition", "replacement", "cancel"} {
		t.Run(change, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			probe := s.seams.Terminal
			called := false
			s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
				called = true
				switch change {
				case "addition":
					// Taking the same store lock succeeds only if probing runs unlocked.
					other := New(dir, Options{Seams: healthyWorld().seams()})
					mustReserve(t, other, exitedRunKey, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID})
				case "replacement":
					rewriteRecord(t, recordPath(t, dir, testKey()), map[string]any{"generation": testGeneration})
				case "cancel":
					cancel()
				}
				return probe(ctx, address)
			}
			if rows, err := s.Inventory(ctx); !called || err == nil || len(rows) != 0 {
				t.Fatalf("probe called %t, got %d rows, %v", called, len(rows), err)
			}
		})
	}
}
