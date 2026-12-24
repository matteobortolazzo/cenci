package refinerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// ---- the owned-run adapter over the inventory (#1683) ----

func onlyOwned(t *testing.T, runs []OwnedRun) OwnedRun {
	t.Helper()
	if len(runs) != 1 {
		t.Fatalf("got %d owned runs; want 1", len(runs))
	}
	return runs[0]
}

// assertNoHostPath fails when anything a row holds names the store directory or
// the private generation.
func assertNoHostPath(t *testing.T, run OwnedRun, dir, gen string) {
	t.Helper()
	text := fmt.Sprintf("%+v", run)
	if strings.Contains(text, dir) {
		t.Error("the owned run names the store directory")
	}
	if gen != "" && strings.Contains(text, gen) {
		t.Error("the owned run carries the generation")
	}
}

func TestOwned_ReturnsOnlyCurrentSchemaHerdrRunsAndLeavesTheStoreByteIdentical(t *testing.T) {
	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	at := func(n int) Key { return Key{Repo: "Owner/Repo", Issue: n, Workflow: WorkflowRefine} }
	setupRecord(t, s, at(43), BackendTmux, true)
	writeRecordFile(t, dir, at(44), legacyRecordJSONSchema(t, 2, at(44), BackendHerdr, true))
	writeRecordFile(t, dir, at(45), legacyRecordJSONSchema(t, 1, at(45), BackendHerdr, true))
	ageAll(t, dir)
	img := imageOf(t, dir)

	runs, err := s.Owned(context.Background())

	if err != nil {
		t.Fatalf("Owned: %v", err)
	}
	if run := onlyOwned(t, runs); run.Issue != 42 || run.Repository != "owner/repo" {
		t.Errorf("owned run = %s#%d; want only the schema 3 Herdr run owner/repo#42", run.Repository, run.Issue)
	}
	img.assertSame(t, dir)
}

func TestOwned_AStoreWithNoRunsIsAnEmptyList(t *testing.T) {
	s, _ := newTestStore(t, healthyWorld().seams())

	runs, err := s.Owned(context.Background())

	if err != nil || runs == nil || len(runs) != 0 {
		t.Errorf("Owned = %d runs (nil: %v), %v; want an empty, non-nil list", len(runs), runs == nil, err)
	}
}

// The type is the whole contract with later slices: an added field (a socket, a
// session, a launcher, a generation, a path) has to be decided here.
func TestOwnedRun_CarriesTheRecordedEvidenceAndNoHostPath(t *testing.T) {
	var fields []string
	for _, f := range reflect.VisibleFields(reflect.TypeOf(OwnedRun{})) {
		if f.IsExported() {
			fields = append(fields, f.Name)
		}
	}
	want := []string{"Handle", "LaunchID", "Repository", "Issue", "Workflow", "TerminalName", "Address",
		"CreatedMs", "Pid", "StartIdentity", "Receipt", "Lifecycle", "Verdict", "Reason", "WorkflowComplete"}
	if !slices.Equal(fields, want) {
		t.Errorf("exported fields = %v; want %v", fields, want)
	}

	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	gen := generationOf(t, recordPath(t, dir, testKey()))

	runs, err := s.Owned(context.Background())
	if err != nil {
		t.Fatalf("Owned: %v", err)
	}
	run := onlyOwned(t, runs)

	got := run
	got.Reason, got.instance = "", ""
	wantRun := OwnedRun{
		Handle: wantHandle(gen), LaunchID: testLaunchID, Repository: "owner/repo", Issue: 42,
		Workflow: WorkflowRefine, TerminalName: "42-refine", Address: testAddress,
		CreatedMs: testCreatedMs, Pid: testTermPid, StartIdentity: testTermStart,
		Receipt: containerPlacement, Lifecycle: herdr.LifecycleLive, Verdict: VerdictVerified,
	}
	if got != wantRun {
		t.Errorf("owned run differs from the record:\n got %+v\nwant %+v", got, wantRun)
	}
	wantIdentity := herdr.Identity{Address: testAddress, Name: "42-refine", CreatedMs: testCreatedMs, Pid: testTermPid, Instance: testInstance}
	if id := run.Identity(); id != wantIdentity {
		t.Errorf("Identity() = %+v; want %+v", id, wantIdentity)
	}
	assertFixedReason(t, run.Reason)
	assertNoHostPath(t, run, dir, gen)
}

// The lifecycle is only what the store has proved: a verified run is live and
// everything else is unknown. That includes the kept shell: a sandboxed run that
// is still starting reads the same way, because its agent gets the launch ID only
// at exec and its container may not be running yet.
func TestOwned_MapsEachVerdictToTheProvenLifecycle(t *testing.T) {
	ran := func(check world) func(t *testing.T) (*Store, string) {
		return func(t *testing.T) (*Store, string) {
			return herdrRun(t, healthyWorld(), check, containerPlacement)
		}
	}
	cases := []struct {
		name      string
		build     func(t *testing.T) (*Store, string)
		verdict   Verdict
		lifecycle herdr.Lifecycle
	}{
		{"verified", ran(healthyWorld()), VerdictVerified, herdr.LifecycleLive},
		{"kept shell, indistinguishable from a launching sandbox run", ran(modified(healthyWorld(), func(w *world) { w.procs = 0 })), VerdictUnknown, herdr.LifecycleUnknown},
		{"reserved, launcher alive", func(t *testing.T) (*Store, string) {
			s, dir := newTestStore(t, world{reserverStart: testStart}.seams())
			setupRecord(t, s, testKey(), BackendHerdr, false)
			return s, dir
		}, VerdictPending, herdr.LifecycleUnknown},
		{"exited", ran(modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 })), VerdictExited, herdr.LifecycleUnknown},
		{"Core unreachable", ran(world{procs: 1}), VerdictUnknown, herdr.LifecycleUnknown},
		{"launch processes unreadable", ran(modified(healthyWorld(), func(w *world) {
			w.procsErr, w.running = errUnreadable, []string{testContainer}
		})), VerdictUnknown, herdr.LifecycleUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := tc.build(t)
			img := imageOf(t, dir)

			runs, err := s.Owned(context.Background())

			if err != nil {
				t.Fatalf("Owned: %v", err)
			}
			run := onlyOwned(t, runs)
			if run.Verdict != tc.verdict || run.Lifecycle != tc.lifecycle {
				t.Errorf("verdict %v, lifecycle %v (%q); want %v, %v", run.Verdict, run.Lifecycle, run.Reason, tc.verdict, tc.lifecycle)
			}
			assertFixedReason(t, run.Reason)
			img.assertSame(t, dir)
		})
	}
}

// A confirmed run whose Confirm read no evidence is still the store's run, but it
// can never be verified.
func TestOwned_AConfirmedRunWithNoEvidenceIsUnknown(t *testing.T) {
	s, dir := herdrRun(t, world{}, healthyWorld(), containerPlacement)

	runs, err := s.Owned(context.Background())

	if err != nil {
		t.Fatalf("Owned: %v", err)
	}
	run := onlyOwned(t, runs)
	if run.Verdict != VerdictUnknown || run.Lifecycle != herdr.LifecycleUnknown {
		t.Errorf("verdict %v, lifecycle %v; want unknown, unknown", run.Verdict, run.Lifecycle)
	}
	if run.Issue != 42 || run.CreatedMs != 0 || run.Pid != 0 || run.StartIdentity != "" {
		t.Errorf("the row for #%d carries evidence the record does not hold", run.Issue)
	}
	assertFixedReason(t, run.Reason)
	assertNoHostPath(t, run, dir, generationOf(t, recordPath(t, dir, testKey())))
}

// A record that cannot be read cannot be proven to be a tmux or legacy run, so
// it is one unknown row, never dropped.
func TestOwned_ARecordThatCannotBeReadIsOneUnknownRow(t *testing.T) {
	// partial is the healthy record with one piece of its evidence blanked.
	partial := func(t *testing.T) (*Store, string) {
		s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		rewriteRecord(t, recordPath(t, dir, testKey()), map[string]any{"terminalStart": ""})
		return s, dir
	}
	raw := func(data string) func(t *testing.T) (*Store, string) {
		return func(t *testing.T) (*Store, string) {
			return rawStore(t, healthyWorld().seams(), testKey(), []byte(data))
		}
	}
	// changed removes the record while it is being probed.
	changed := func(t *testing.T) (*Store, string) {
		s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		path := recordPath(t, dir, testKey())
		get := s.seams.Terminal
		s.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
			return get(ctx, target)
		}
		return s, dir
	}
	cases := []struct {
		name  string
		build func(t *testing.T) (*Store, string)
		err   error
	}{
		{"partial evidence", partial, ErrCorrupt},
		{"not JSON", raw("not json"), ErrCorrupt},
		{"truncated JSON", raw(`{"schema":3,`), ErrCorrupt},
		{"changed while checked", changed, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := tc.build(t)

			runs, err := s.Owned(context.Background())

			if !errors.Is(err, tc.err) {
				t.Errorf("Owned error = %v; want %v", err, tc.err)
			}
			run := onlyOwned(t, runs)
			want := OwnedRun{Lifecycle: herdr.LifecycleUnknown, Verdict: VerdictUnknown, Reason: reasonOwnedUnproven}
			if run != want {
				t.Errorf("owned run = %+v; want an unknown row with no record fields", run)
			}
			assertFixedReason(t, run.Reason)
			assertNoHostPath(t, run, dir, "")
		})
	}
}

// A store-wide failure is List's error beside an empty list, so a caller that
// reads only the length would take it for no runs.
func TestOwned_AStoreWideFailureIsAnErrorWithAnEmptyList(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(t *testing.T, dir string)
		err   error
	}{
		{"untrusted store", func(t *testing.T, dir string) {
			chmodUntilCleanup(t, dir, 0o770)
		}, ErrUntrustedStore},
		{"lock held elsewhere", func(t *testing.T, dir string) {
			f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.Close() })
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
		}, ErrLockUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			tc.spoil(t, dir)

			runs, err := s.Owned(context.Background())

			if !errors.Is(err, tc.err) {
				t.Errorf("Owned error = %v; want %v", err, tc.err)
			}
			if runs == nil || len(runs) != 0 {
				t.Errorf("Owned = %d runs (nil: %v); want an empty, non-nil list", len(runs), runs == nil)
			}
		})
	}
}

// A Herdr record of an older release may still be live, so it holds its worktree
// until its launch processes are proven gone; an unreadable listing proves
// nothing. A reservation recorded no container, so nothing can prove it.
func TestLegacyHolds_ReleasesOnlyALegacyHerdrRunProvenGone(t *testing.T) {
	cases := []struct {
		name      string
		confirmed bool
		w         world
		held      bool
	}{
		{"alive", true, world{procs: 1}, true},
		{"not alive", true, world{}, false},
		{"container stopped", true, world{procsErr: errUnreadable, running: []string{"claude-cenci-else"}}, false},
		{"some processes unreadable", true, world{procsErr: sandbox.ErrUnreadableProcesses}, true},
		{"probe failed, container running", true, world{procsErr: errUnreadable, running: []string{testContainer}}, true},
		{"probe failed, containers unlisted", true, world{procsErr: errUnreadable, runningErr: errUnreadable}, true},
		{"reserved, no container to probe", false, world{}, true},
	}
	for _, schema := range []int{1, 2} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("schema %d, %s", schema, tc.name), func(t *testing.T) {
				s, dir := rawStore(t, tc.w.seams(), testKey(), legacyRecordJSONSchema(t, schema, testKey(), BackendHerdr, tc.confirmed))
				// A tmux record is covered by the window checks, a current one by Owned.
				other := Key{Repo: testKey().Repo, Issue: 43, Workflow: WorkflowRefine}
				writeRecordFile(t, dir, other, legacyRecordJSONSchema(t, schema, other, BackendTmux, true))
				setupRecord(t, s, Key{Repo: testKey().Repo, Issue: 44, Workflow: WorkflowRefine}, BackendHerdr, false)
				img := imageOf(t, dir)

				runs, err := s.LegacyHolds(context.Background())

				if err != nil || runs == nil {
					t.Fatalf("LegacyHolds = %v (nil: %v); want a non-nil list", err, runs == nil)
				}
				if !tc.held {
					if len(runs) != 0 {
						t.Errorf("held = %+v; want the run proven gone to hold nothing", runs)
					}
				} else if run := onlyOwned(t, runs); run.Issue != 42 || run.Workflow != WorkflowRefine || run.Verdict != VerdictUnknown {
					t.Errorf("held = %+v; want an unknown refine run on 42", run)
				}
				img.assertSame(t, dir)
			})
		}
	}
}

// The filter is offered only schema 3 Herdr records, unverified, and a record it
// refuses is neither probed nor returned.
func TestOwnedAt_ProbesAndReturnsOnlyTheRunsTheFilterAccepts(t *testing.T) {
	for name, accept := range map[string]bool{"accepted": true, "refused": false} {
		t.Run(name, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			at := func(n int) Key { return Key{Repo: "Owner/Repo", Issue: n, Workflow: WorkflowRefine} }
			setupRecord(t, s, at(43), BackendTmux, true)
			writeRecordFile(t, dir, at(44), legacyRecordJSONSchema(t, 2, at(44), BackendHerdr, true))
			calls := countCoreGets(s)
			ageAll(t, dir)
			img := imageOf(t, dir)

			var offered []OwnedRun
			runs, err := s.OwnedAt(context.Background(), func(r OwnedRun) bool {
				offered = append(offered, r)
				return accept
			})

			if err != nil {
				t.Fatalf("OwnedAt: %v", err)
			}
			row := onlyOwned(t, offered)
			wantIdentity := herdr.Identity{Address: testAddress, Name: "42-refine", CreatedMs: testCreatedMs, Pid: testTermPid, Instance: testInstance}
			if row.Issue != 42 || row.Handle == "" || row.Identity() != wantIdentity {
				t.Errorf("offered #%d with identity %+v; want #42 with %+v", row.Issue, row.Identity(), wantIdentity)
			}
			if row.Verdict != VerdictUnknown || row.Lifecycle != herdr.LifecycleUnknown {
				t.Errorf("offered verdict %v, lifecycle %v; want an unverified row", row.Verdict, row.Lifecycle)
			}
			assertNoHostPath(t, row, dir, generationOf(t, recordPath(t, dir, testKey())))
			if !accept {
				if len(runs) != 0 || *calls != 0 {
					t.Errorf("refused record: %d rows, %d Core gets; want none of either", len(runs), *calls)
				}
			} else if run := onlyOwned(t, runs); run.Verdict != VerdictVerified || *calls != 1 {
				t.Errorf("accepted record: verdict %v, %d Core gets; want verified after one", run.Verdict, *calls)
			}
			img.assertSame(t, dir)
		})
	}
}

// A record that cannot be read is never offered to the filter, so refusing
// everything cannot hide that the set is incomplete.
func TestOwnedAt_AnUnreadableRecordIsStillReportedWhenTheFilterRefusesEverything(t *testing.T) {
	s, _ := rawStore(t, healthyWorld().seams(), testKey(), []byte("not json"))

	runs, err := s.OwnedAt(context.Background(), func(OwnedRun) bool { return false })

	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("OwnedAt error = %v; want %v", err, ErrCorrupt)
	}
	if run := onlyOwned(t, runs); run.Verdict != VerdictUnknown || run.Handle != "" {
		t.Errorf("owned run = %+v; want an unknown row", run)
	}
}

func TestSameProcess_HoldsOnlyWhileThePidStillHasTheRecordedStart(t *testing.T) {
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stop := func() { once.Do(func() { _ = child.Process.Kill(); _ = child.Wait() }) }
	t.Cleanup(stop)
	pid := child.Process.Pid
	start := readHostState(pid).Start
	if start == "" {
		t.Fatal("fixture premise broken: the child's start identity cannot be read")
	}

	if !SameProcess(pid, start) {
		t.Error("SameProcess = false for the live child and its own start")
	}
	if SameProcess(pid, testTermStart) {
		t.Error("SameProcess = true for another start identity")
	}
	if SameProcess(pid, "") {
		t.Error("SameProcess = true with no recorded start")
	}
	stop()
	if SameProcess(pid, start) {
		t.Error("SameProcess = true for a process that is gone")
	}
}

// The classifier never says verified without evidence; the adapter does not rely
// on that.
func TestOwnedRunOf_AVerifiedEntryWithoutCompleteEvidenceIsUnknown(t *testing.T) {
	rec := Record{Schema: schemaVersion, Backend: BackendHerdr, Repo: "owner/repo", Issue: 42, TerminalPid: testTermPid}

	run, ok := ownedRunOf(Entry{Result: result(Active, "claimed", rec)})

	if !ok {
		t.Fatal("a schema 3 Herdr entry is an owned run")
	}
	if run.Verdict != VerdictUnknown || run.Lifecycle != herdr.LifecycleUnknown || run.Reason != reasonUnverifiedActive {
		t.Errorf("verdict %v, lifecycle %v, reason %q; want unknown, unknown, %q", run.Verdict, run.Lifecycle, run.Reason, reasonUnverifiedActive)
	}
}
