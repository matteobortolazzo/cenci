package dispatch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// -- #1784: the pass-scoped observation store, through the real collect -> decide ->
// dispatch -> reconcile path (runPassHalves) over the combinedWorld fixture. Every
// case runs the whole pass with sharing on and asserts what the counted reads show.

// onePass runs a single pass of kind over cfg from a cleared counter, with a fresh
// reconcile store and stall tracker, and returns both halves' outcomes and the
// mutator the dispatch and reconcile halves wrote through.
func (w *combinedWorld) onePass(cfg Config, kind passKind) (passHalves, *fakeMutator) {
	w.t.Helper()
	w.arrange(kind)
	w.counter.reset()
	return w.runHalves(cfg)
}

// runHalves runs one pass over the world as it is, leaving the counter running.
func (w *combinedWorld) runHalves(cfg Config) (passHalves, *fakeMutator) {
	w.t.Helper()
	mut := &fakeMutator{}
	h := runPassHalves(cfg, fakeController{}, mut, io.Discard, &memStore{}, newStallTracker())
	return h, mut
}

// openPRView is what a reconcile pass saw of one ticket's open-PR inventory.
type openPRView struct {
	HasOpenPR bool
	Probe     OpenPRProbe
}

// captureReconcileTickets records the tickets the reconcile half collected (the
// OOM probe seam is its only consumer of the collected set that a test can see),
// keyed by planKey, and returns them through a pointer filled by each pass.
func captureReconcileTickets(t *testing.T) *map[string]Ticket {
	t.Helper()
	seen := map[string]Ticket{}
	prev := oomProbeFn
	oomProbeFn = func(ts []Ticket, repos []RepoConfig, out io.Writer) oomProbeResult {
		seen = map[string]Ticket{}
		for _, tk := range ts {
			seen[planKey(tk.Repo, tk.Number)] = tk
		}
		return prev(ts, repos, out)
	}
	t.Cleanup(func() { oomProbeFn = prev })
	return &seen
}

// P14: a spawn, a claim, a skipped launch, a failed read or a partial read in the
// dispatch half drops that repo's shared observations, so the reconcile half reads
// o/r again; o/s, which the dispatch half did not touch, stays shared.
func TestPassObsDropsRepoOnDispatchHalfActivity(t *testing.T) {
	// reads is how many times the pass read o/r, per kind: the dispatch half's own
	// read plus the reconcile half's re-read.
	type reads struct{ issueList, openPR, stage, plan int }
	cases := []struct {
		name  string
		kind  passKind
		setup func(t *testing.T, w *combinedWorld)
		want  reads
		// claimed and spawned say which dispatch-half action this case exercises, so
		// a case cannot pass because that action silently stopped happening.
		claimed, spawned bool
	}{
		{
			name: "an ordinary spawn claims Working through the mutator",
			kind: passChangedIssue, setup: func(*testing.T, *combinedWorld) {},
			want: reads{issueList: 2, openPR: 2, stage: 4, plan: 2}, claimed: true, spawned: true,
		},
		{
			name: "a spawn that fails before any window exists",
			kind: passChangedIssue,
			setup: func(t *testing.T, _ *combinedWorld) {
				stubRunFn(t, func(run.Opts, run.Controller) error { return errors.New("no window was created") })
			},
			want: reads{issueList: 2, openPR: 2, stage: 4, plan: 2},
		},
		{
			name: "a launch the pre-launch re-read skips",
			kind: passChangedIssue,
			setup: func(t *testing.T, _ *combinedWorld) {
				stubPrelaunchIssue(t, func(Ticket) (liveIssue, error) {
					return liveIssue{Labels: []string{"Planned", "Manual"}, Assignees: []string{"octocat"}, State: issueStateOpen}, nil
				})
			},
			want: reads{issueList: 2, openPR: 2, stage: 4, plan: 2},
		},
		{
			name: "an issue list that fails in the dispatch half only",
			kind: passIdle,
			setup: func(_ *testing.T, w *combinedWorld) {
				w.writeState("failn-r", "1")
			},
			// The failed list ends o/r's collection before its open-PR probe and
			// state reads, so only the reconcile half makes those.
			want: reads{issueList: 2, openPR: 1, stage: 2, plan: 2},
		},
		{
			name: "a partial .plans read in the dispatch half only",
			kind: passIdle,
			setup: func(_ *testing.T, w *combinedWorld) {
				plans := filepath.Join(w.dirR, ".plans")
				held := plans + ".held"
				w.counter.hook = func(kind passCall, repo string, nth int) {
					if kind != passCallPlanScan || repo != "o/r" {
						return
					}
					switch nth {
					case 1: // the dispatch half's scan finds a file where the directory was
						if err := os.Rename(plans, held); err != nil {
							w.t.Error(err)
						}
						if err := os.WriteFile(plans, []byte("not a directory"), 0o600); err != nil {
							w.t.Error(err)
						}
					case 2: // the reconcile half's scan finds the directory back
						if err := os.Remove(plans); err != nil {
							w.t.Error(err)
						}
						if err := os.Rename(held, plans); err != nil {
							w.t.Error(err)
						}
					}
				}
			},
			want: reads{issueList: 2, openPR: 2, stage: 4, plan: 2},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newCombinedWorld(t)
			useSharing(t, true)
			tc.setup(t, w)

			h, mut := w.onePass(w.cfgBoth(), tc.kind)

			c := w.counter
			got := reads{c.of(passCallIssueList, "o/r"), c.of(passCallOpenPRPage, "o/r"), c.of(passCallStageRead, "o/r"), c.of(passCallPlanScan, "o/r")}
			if got != tc.want {
				t.Errorf("o/r reads = %+v, want %+v (the reconcile half must re-read a repo the dispatch half touched)", got, tc.want)
			}
			// o/s was not touched: its dispatch-half reads are the only ones.
			wantS := reads{issueList: 1, openPR: 1, stage: 1, plan: 1}
			gotS := reads{c.of(passCallIssueList, "o/s"), c.of(passCallOpenPRPage, "o/s"), c.of(passCallStageRead, "o/s"), c.of(passCallPlanScan, "o/s")}
			if gotS != wantS {
				t.Errorf("o/s reads = %+v, want %+v (an untouched repo stays shared)", gotS, wantS)
			}
			totals := c.totals()
			if totals[passCallLogin] != 1 {
				t.Errorf("login read %d times, want once: a mutation cannot change the gh identity, so it is never dropped", totals[passCallLogin])
			}
			if totals[passCallSnapshot] != 2 {
				t.Errorf("snapshot read %d times, want twice: any drop discards the global snapshot", totals[passCallSnapshot])
			}

			if claimed := claimedWorking(mut, 42); claimed != tc.claimed {
				t.Errorf("Working claim on #42 reached the mutator = %v, want %v (edits %+v)", claimed, tc.claimed, mut.labelEdits)
			}
			if spawned := containsStr(*w.spawned, "42"); spawned != tc.spawned {
				t.Errorf("#42 spawned = %v, want %v (spawns %v)", spawned, tc.spawned, *w.spawned)
			}
			if tc.name == "a partial .plans read in the dispatch half only" && h.DispatchErr == nil {
				t.Error("the dispatch half read .plans without error, so this case never produced a partial read")
			}
			if tc.name == "an issue list that fails in the dispatch half only" && h.DispatchErr == nil {
				t.Error("the dispatch half listed issues without error, so this case never produced a failed read")
			}
		})
	}
}

func claimedWorking(mut *fakeMutator, number int) bool {
	for _, e := range mut.labelEdits {
		if e.number == number && containsStr(e.add, labelWorking) {
			return true
		}
	}
	return false
}

// P14 (mutator): a TicketMutator call alone drops the repo it names, whichever of the
// three calls it is. The pass-level cases above cannot separate this drop from the
// pre-launch re-read's, which a spawn reaches first, so the wrapper is exercised on
// its own: a resume claim, a label edit or a comment in the dispatch half reaches the
// store through exactly this wrapper. This is the one store-level case, because no
// integration fixture isolates the wrapper's drop.
func TestPassObsMutatorCallDropsOnlyItsRepo(t *testing.T) {
	calls := map[string]func(m TicketMutator, repo string) error{
		"EditLabels":   func(m TicketMutator, repo string) error { return m.EditLabels(repo, 42, []string{labelWorking}, nil) },
		"Comment":      func(m TicketMutator, repo string) error { return m.Comment(repo, 42, "claimed") },
		"EnsureLabels": func(m TicketMutator, repo string) error { return m.EnsureLabels(repo, []string{labelDispatchFailed}) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			obs := newPassObs()
			inner := &fakeMutator{}
			mut := withPassObs(inner, obs)
			complete := &repoFetch{}
			obs.recordCollection("o/r", complete, nil)
			obs.recordCollection("o/s", complete, nil)
			obs.recordPlans("o/r", PlanScan{}, nil)
			obs.recordSnapshot(&watch.StateSnapshot{}, time.Unix(1, 0))
			obs.recordLogin("octocat")

			if err := call(mut, "o/r"); err != nil {
				t.Fatal(err)
			}

			if _, ok := obs.collection("o/r"); ok {
				t.Error("o/r collection survived a mutator call naming o/r")
			}
			if _, ok := obs.planScan("o/r"); ok {
				t.Error("o/r plan scan survived a mutator call naming o/r")
			}
			if _, ok := obs.collection("o/s"); !ok {
				t.Error("o/s collection was dropped by a mutator call naming o/r")
			}
			if _, _, ok := obs.snapshotRead(); ok {
				t.Error("the snapshot survived a mutation: it may not describe the world the mutation made")
			}
			if login, ok := obs.currentLogin(); !ok || login != "octocat" {
				t.Errorf("login = %q, %v, want octocat kept: a mutation cannot change the gh identity", login, ok)
			}
			obs.recordCollection("o/r", complete, nil)
			if _, ok := obs.collection("o/r"); ok {
				t.Error("o/r was recorded again after its tombstone")
			}
			if len(inner.callOrder) != 1 {
				t.Errorf("inner mutator saw %v, want the one forwarded call", inner.callOrder)
			}
		})
	}
}

// P24: an open-PR inventory the dispatch half could not complete is not shared:
// the reconcile half makes its own GraphQL read and sees the same inventory an
// unshared pass sees. The complete inventory of o/s is still shared.
func TestPassObsIncompleteOpenPRInventoryIsNotShared(t *testing.T) {
	views := map[bool]map[string]openPRView{}
	pages := map[bool][2]int{}
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "unshared", true: "shared"}[shared], func(t *testing.T) {
			w := newCombinedWorld(t)
			useSharing(t, shared)
			seen := captureReconcileTickets(t)
			// The dispatch half's page for o/r reports a PR whose closing-issue list
			// overflowed its bound (a truncated inventory); every later page is the
			// ordinary empty, complete one.
			w.writeState("gql-once-r", combinedTruncatedPRPage)

			w.onePass(w.cfgBoth(), passIdle)

			views[shared] = map[string]openPRView{}
			for key, tk := range *seen {
				views[shared][key] = openPRView{HasOpenPR: tk.HasOpenPR, Probe: tk.OpenPRProbe}
			}
			pages[shared] = [2]int{w.counter.of(passCallOpenPRPage, "o/r"), w.counter.of(passCallOpenPRPage, "o/s")}
		})
	}

	if got := pages[true]; got != [2]int{2, 1} {
		t.Errorf("open-PR pages read (o/r, o/s) = %v, want {2 1}: o/r's incomplete page is re-read by the reconcile half, o/s's complete page is shared", got)
	}
	r42 := views[true]["o/r#42"]
	if r42.Probe != OpenPRProbeComplete || r42.HasOpenPR {
		t.Errorf("reconcile saw o/r#42 as %+v, want its own complete, PR-free read (the dispatch half's truncated page must not leak)", r42)
	}
	if !reflect.DeepEqual(views[true], views[false]) {
		t.Errorf("reconcile open-PR view with sharing = %+v, want the unshared %+v", views[true], views[false])
	}
}

// P14 (fail closed): two more reads the dispatch half cannot trust are never shared,
// whichever half sees them: an issue whose pipeline state file is unreadable
// (StageProbeError) and a plan whose staleness could not be determined
// (PlanProbeStalenessError). Each drops its repo, so the reconcile half reads o/r
// again, o/s stays shared and the pass's outcome equals the unshared run's.
func TestPassObsUncertainReadsAreNotShared(t *testing.T) {
	cases := []struct {
		name  string
		setup func(w *combinedWorld)
	}{
		{
			name: "an issue read as StageProbeError",
			setup: func(w *combinedWorld) {
				// #43's state file names a stage the pipeline does not know, so
				// probeStageState reads it as StageProbeError.
				dir := filepath.Join(w.dirR, ".cenci", "pipeline")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					w.t.Fatal(err)
				}
				state := `{"schemaVersion":2,"id":"43","stage":"bogus"}`
				if err := os.WriteFile(filepath.Join(dir, "43.json"), []byte(state), 0o600); err != nil {
					w.t.Fatal(err)
				}
			},
		},
		{
			name: "a plan scan with a PlanProbeStalenessError probe",
			setup: func(w *combinedWorld) {
				// A well-formed sha that names no commit: the staleness `rev-list`
				// fails, so ReadPlans classifies the plan as PlanProbeStalenessError.
				unknown := strings.Repeat("a", 40)
				writePlan(w.t, w.dirR, "45-x.md", "---\nticketId: 45\nstatus: planned\nplanCommitSha: "+unknown+"\n---\nbody\n")
			},
		},
	}
	assertUncertainReadsAreNotShared(t, cases)
}

// P14 (fail closed): a plan file that could not be read (PlanProbeReadError, an
// unreadable file) or parsed (PlanProbeParseError, an unterminated front-matter
// fence) may be a transient failure, so it is never shared either: the reconcile
// half scans o/r itself, o/s stays shared and the outcome equals the unshared run's.
// PlanProbeAmbiguous, PlanProbeIDMismatch and PlanProbePathAnomaly describe the
// layout itself and stay shareable.
func TestPassObsPlanFileReadAndParseFailuresAreNotShared(t *testing.T) {
	cases := []struct {
		name  string
		setup func(w *combinedWorld)
	}{
		{
			name: "a plan file that cannot be read",
			setup: func(w *combinedWorld) {
				if os.Geteuid() == 0 {
					w.t.Skip("root reads a mode 000 file, so no unreadable plan file can be built")
				}
				writePlan(w.t, w.dirR, "45-x.md", "---\nticketId: 45\nstatus: planned\n---\nbody\n")
				if err := os.Chmod(filepath.Join(w.dirR, ".plans", "45-x.md"), 0); err != nil {
					w.t.Fatal(err)
				}
			},
		},
		{
			name: "a plan file with an unterminated front-matter fence",
			setup: func(w *combinedWorld) {
				writePlan(w.t, w.dirR, "45-x.md", "---\nticketId: 45\nstatus: planned\n")
			},
		},
	}
	assertUncertainReadsAreNotShared(t, cases)
}

// assertUncertainReadsAreNotShared runs one idle pass per case with sharing off and
// on over a world that setup made uncertain in o/r, and asserts the reconcile half
// read o/r itself, o/s stayed shared and the outcomes are equal.
func assertUncertainReadsAreNotShared(t *testing.T, cases []struct {
	name  string
	setup func(w *combinedWorld)
}) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcomes := map[bool]passOutcome{}
			for _, shared := range []bool{false, true} {
				w := newCombinedWorld(t)
				useSharing(t, shared)
				tc.setup(w)

				h, mut := w.onePass(w.cfgBoth(), passIdle)
				outcomes[shared] = outcomeOf(h, mut, *w.spawned)

				if !shared {
					continue
				}
				c := w.counter
				if got, want := c.of(passCallIssueList, "o/r"), 2; got != want {
					t.Errorf("o/r issue lists = %d, want %d: the reconcile half must read the repo itself", got, want)
				}
				if got, want := c.of(passCallOpenPRPage, "o/r"), 2; got != want {
					t.Errorf("o/r open-PR pages = %d, want %d", got, want)
				}
				if got, want := c.of(passCallStageRead, "o/r"), 4; got != want {
					t.Errorf("o/r stage reads = %d, want %d", got, want)
				}
				if got, want := c.of(passCallPlanScan, "o/r"), 2; got != want {
					t.Errorf("o/r plan scans = %d, want %d", got, want)
				}
				for _, kind := range []passCall{passCallIssueList, passCallOpenPRPage, passCallStageRead, passCallPlanScan} {
					if got := c.of(kind, "o/s"); got != 1 {
						t.Errorf("o/s %s reads = %d, want 1: an untouched repo stays shared", kind, got)
					}
				}
			}
			if !reflect.DeepEqual(outcomes[true], outcomes[false]) {
				t.Errorf("outcome with sharing = %+v, want the unshared %+v", outcomes[true], outcomes[false])
			}
		})
	}
}

// P14 (fail closed): a repo configured twice (LoadConfig accepts it, with different
// dirs) is never shared. The store is keyed by repo, so the second row's record would
// overwrite the first's and the reconcile half would serve one dir's reads for both
// rows. The repo is dropped instead: every row's collection and `.plans` scan is read
// again by the reconcile half, and the outcome equals the unshared run's.
func TestPassObsNeverSharesARepoConfiguredTwice(t *testing.T) {
	outcomes := map[bool]passOutcome{}
	reads := map[bool][2]int{}
	for _, shared := range []bool{false, true} {
		w := newCombinedWorld(t)
		useSharing(t, shared)
		cfg := w.cfgR
		cfg.Repos = []RepoConfig{
			{Repo: "o/r", Dir: w.dirR, Session: "test-session"},
			{Repo: "o/r", Dir: w.dirS, Session: "test-session"},
		}

		h, mut := w.onePass(cfg, passIdle)

		outcomes[shared] = outcomeOf(h, mut, *w.spawned)
		reads[shared] = [2]int{w.counter.of(passCallIssueList, "o/r"), w.counter.of(passCallPlanScan, "o/r")}
	}

	if got := reads[true]; got != [2]int{4, 4} {
		t.Errorf("o/r issue lists and plan scans with sharing = %v, want {4 4}: two rows x two halves, none served from the store", got)
	}
	if reads[true] != reads[false] {
		t.Errorf("reads with sharing = %v, want the unshared %v", reads[true], reads[false])
	}
	if !reflect.DeepEqual(outcomes[true], outcomes[false]) {
		t.Errorf("outcome with sharing = %+v, want the unshared %+v", outcomes[true], outcomes[false])
	}
}

// P14 (fail closed): the two global reads. A daemon snapshot or gh login the dispatch
// half could not read is never shared: the reconcile half makes its own read (so the
// kind's count is 2, not 1) and the pass's outcome equals the unshared run's. The hook
// fails the dispatch half's read (the first of its kind) and heals the world before the
// reconcile half's (the second), so both runs see the same failure and the same recovery.
func TestPassObsUnreadableSnapshotOrLoginIsNotShared(t *testing.T) {
	cases := []struct {
		name string
		kind passCall
		// fail breaks the read the dispatch half is about to make; heal restores it.
		fail, heal func(w *combinedWorld)
		// dispatchErr is what the dispatch half must report, "" for no error.
		dispatchErr string
	}{
		{
			name: "a daemon snapshot read that fails",
			kind: passCallSnapshot,
			fail: func(w *combinedWorld) {
				sock := watch.DefaultSocketPath()
				if err := os.Rename(sock, sock+".away"); err != nil {
					w.t.Error(err)
				}
				// An aborted assertion must not leave the served socket renamed: the
				// restore is idempotent with the normal heal below.
				w.t.Cleanup(func() { restoreSocket(sock) })
			},
			heal: func(w *combinedWorld) {
				sock := watch.DefaultSocketPath()
				if err := os.Rename(sock+".away", sock); err != nil {
					w.t.Error(err)
				}
			},
		},
		{
			name: "a gh login read that fails",
			kind: passCallLogin,
			fail: func(w *combinedWorld) { w.writeState("user-fail", "1") },
			heal: func(w *combinedWorld) {
				if err := os.Remove(filepath.Join(w.state, "user-fail")); err != nil {
					w.t.Error(err)
				}
			},
			dispatchErr: "detecting current GitHub user",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcomes := map[bool]passOutcome{}
			for _, shared := range []bool{false, true} {
				w := newCombinedWorld(t)
				useSharing(t, shared)
				failed := 0
				w.counter.hook = func(kind passCall, _ string, nth int) {
					if kind != tc.kind {
						return
					}
					switch nth {
					case 1:
						failed++
						tc.fail(w)
					case 2:
						tc.heal(w)
					}
				}

				h, mut := w.onePass(w.cfgBoth(), passIdle)
				outcomes[shared] = outcomeOf(h, mut, *w.spawned)

				if failed != 1 {
					t.Fatalf("shared=%v: the dispatch half's %s read was failed %d times, want once", shared, tc.kind, failed)
				}
				if tc.dispatchErr != "" && (h.DispatchErr == nil || !strings.Contains(h.DispatchErr.Error(), tc.dispatchErr)) {
					t.Fatalf("shared=%v: dispatch error = %v, want one containing %q", shared, h.DispatchErr, tc.dispatchErr)
				}
				if tc.dispatchErr == "" && h.DispatchErr != nil {
					t.Fatalf("shared=%v: dispatch error = %v, want none", shared, h.DispatchErr)
				}
				if shared {
					if got, want := w.counter.of(tc.kind, ""), 2; got != want {
						t.Errorf("%s reads = %d, want %d: the reconcile half must make its own read of what the dispatch half could not read", tc.kind, got, want)
					}
				}
			}
			if !reflect.DeepEqual(outcomes[true], outcomes[false]) {
				t.Errorf("outcome with sharing = %+v, want the unshared %+v", outcomes[true], outcomes[false])
			}
		})
	}
}

// restoreSocket puts a socket renamed to sock+".away" back, and does nothing when it
// was already healed.
func restoreSocket(sock string) {
	if _, err := os.Lstat(sock + ".away"); err == nil {
		_ = os.Rename(sock+".away", sock)
	}
}

// P14 (fail closed): a plan scan taken against a ref other than HEAD (the dry-run
// fast-forward-pending case) is a different context from the reconcile half's, so
// it is never recorded and the reconcile half scans the repo itself. A scan of the
// same pass against HEAD is recorded, so o/s stays shared. This is a store-level
// case: a real pass never has a FreshRef other than HEAD (only a dry run does).
func TestPassObsNeverRecordsPlanScanOfAnotherRef(t *testing.T) {
	w := newCombinedWorld(t)
	obs := newPassObs()
	repos := w.cfgBoth().Repos
	syncs := map[string]mainSyncResult{
		"o/r": {FreshRef: "refs/remotes/origin/main"},
		"o/s": {FreshRef: "HEAD"},
	}

	_, _, _, err := readPlansForRepos(repos, syncs, io.Discard, obs)
	if err != nil {
		t.Fatalf("readPlansForRepos: %v", err)
	}

	if _, ok := obs.planScan("o/r"); ok {
		t.Error("a plan scan against refs/remotes/origin/main was recorded: it is not the reconcile half's context")
	}
	if _, ok := obs.planScan("o/s"); !ok {
		t.Error("o/s's scan against HEAD was not recorded")
	}

	if _, err := runReconcileOnce(w.cfgBoth(), &fakeMutator{}, false, io.Discard, &memStore{}, obs, &sessionReport{}); err != nil {
		t.Fatalf("runReconcileOnce: %v", err)
	}
	c := w.counter
	if got := c.of(passCallPlanScan, "o/r"); got != 2 {
		t.Errorf("o/r plan scans = %d, want 2: the reconcile half scans it itself", got)
	}
	if got := c.of(passCallPlanScan, "o/s"); got != 1 {
		t.Errorf("o/s plan scans = %d, want 1: its HEAD scan is shared", got)
	}
}

// P27: the store lives inside one pass. A second pass does its own dispatch-half
// reads (the counts double), and a world change between passes is seen by it.
func TestPassObsLivesForOnePassOnly(t *testing.T) {
	t.Run("the next pass performs its own reads", func(t *testing.T) {
		w := newCombinedWorld(t)
		useSharing(t, true)
		cfg := w.cfgBoth()

		w.onePass(cfg, passIdle)
		first := w.counter.totals()
		w.runHalves(cfg)
		both := w.counter.totals()

		for kind, n := range first {
			if both[kind] != 2*n {
				t.Errorf("%s read %d times over two idle passes, want 2 x %d: the second pass must not reuse the first pass's reads", kind, both[kind], n)
			}
		}
	})

	t.Run("a world change between passes reaches the next pass", func(t *testing.T) {
		w := newCombinedWorld(t)
		useSharing(t, true)
		seen := captureReconcileTickets(t)
		cfg := w.cfgR

		w.onePass(cfg, passIdle)
		if len(*w.spawned) != 0 {
			t.Fatalf("the idle pass spawned %v, want nothing", *w.spawned)
		}
		w.onePass(cfg, passChangedIssue)

		if !reflect.DeepEqual(*w.spawned, []string{"42"}) {
			t.Errorf("second pass spawned %v, want #42: it lost its Manual label between the passes", *w.spawned)
		}
		if got := (*seen)["o/r#42"].Labels; containsStr(got, "Manual") {
			t.Errorf("the second pass's reconcile half saw #42 labels %v, want the label gone", got)
		}
	})
}

// P28 (a): the pre-launch re-read is never served from the store. The collected
// issue is not held, the live one is, and the decision becomes the pre-launch skip.
func TestPassObsNeverServesThePrelaunchReread(t *testing.T) {
	w := newCombinedWorld(t)
	useSharing(t, true)
	asked := stubPrelaunchIssue(t, func(Ticket) (liveIssue, error) {
		return liveIssue{Labels: []string{"Planned", "Manual"}, Assignees: []string{"octocat"}, State: issueStateOpen}, nil
	})

	h, _ := w.onePass(w.cfgR, passChangedIssue)

	held, _ := defaultHoldSkip(RepoFilter{}, Ticket{Labels: []string{"Manual"}})
	var got *Decision
	for i := range h.Decisions {
		if h.Decisions[i].Ticket.Number == 42 {
			got = &h.Decisions[i]
		}
	}
	if got == nil || got.Action != ActionSkip || got.Reason != prelaunchHoldPrefix+held {
		t.Errorf("#42 decision = %+v, want a skip with reason %q", got, prelaunchHoldPrefix+held)
	}
	if !reflect.DeepEqual(*asked, []int{42}) {
		t.Errorf("pre-launch re-read asked about %v, want #42 read live once", *asked)
	}
	if len(*w.spawned) != 0 {
		t.Errorf("spawned %v, want nothing for a ticket the re-read held", *w.spawned)
	}
}

// P28 (b): the gh permission calls of the planning trust gate are the same with
// sharing on and off, and the gate makes some: they are never served from the store.
func TestPassObsNeverSharesPlanningTrustPermissionReads(t *testing.T) {
	permissionCalls := map[bool]int{}
	commentReads := map[bool]int{}
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "unshared", true: "shared"}[shared], func(t *testing.T) {
			w := newCombinedWorld(t, combinedWorldOpts{planRefined: true})
			useSharing(t, shared)

			w.onePass(w.cfgR, passIdle)

			if !containsStr(*w.spawned, "44") {
				t.Fatalf("spawned %v, want the planning pickup of #44, which is what the trust gate probes", *w.spawned)
			}
			permissionCalls[shared] = w.ghCalls("/permission")
			commentReads[shared] = w.ghCalls("/comments?per_page=100")
		})
	}

	if permissionCalls[false] == 0 || commentReads[false] == 0 {
		t.Fatalf("the unshared pass made %d permission and %d comment reads, want both non-zero", permissionCalls[false], commentReads[false])
	}
	if permissionCalls[true] != permissionCalls[false] || commentReads[true] != commentReads[false] {
		t.Errorf("with sharing: %d permission and %d comment reads, want the unshared %d and %d",
			permissionCalls[true], commentReads[true], permissionCalls[false], commentReads[false])
	}
}

// P28 (c): the per-pass configuration read is never served from the store. A config
// edit between two combinedTick passes takes effect on the second.
func TestPassObsNeverServesTheConfigRead(t *testing.T) {
	loop := newFilterLoop(t, watch.StateSnapshot{}, filterPassIssue{number: 42, milestone: 3})
	useSharing(t, true)
	spawned := recordSpawns(t)
	state := watch.DispatchState{DaemonRunning: true}
	var windows []watch.WindowState
	var headroom map[string]float64
	attention := make(chan watch.AttentionUpdate, 4)
	var buf bytes.Buffer

	loop.write(t, filterMilestone3)
	combinedTick(context.Background(), loop.path, fakeController{}, &fakeMutator{}, &buf, &memStore{}, attention, &state, &windows, &headroom)
	assertFilterDispatched(t, buf.String(), 42)

	drainAttention(attention)
	buf.Reset()
	loop.write(t, filterMilestone7)
	combinedTick(context.Background(), loop.path, fakeController{}, &fakeMutator{}, &buf, &memStore{}, attention, &state, &windows, &headroom)

	assertFilterSkipped(t, buf.String(), "filter: milestone 3 not in [7]")
	if !reflect.DeepEqual(*spawned, []string{"42"}) {
		t.Errorf("spawned %v across both passes, want #42 once, from the first", *spawned)
	}
}
