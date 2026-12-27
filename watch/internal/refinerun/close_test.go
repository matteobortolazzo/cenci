package refinerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// ---- close the Herdr runs of a number (#1744) ----
//
// Every case runs over a real temp store with newStopFixture's counting seams, so
// no case can reach a real Core, container runtime or process.

const closeRepo = "owner/repo"

// fastProof shortens the exit-proof poll.
func fastProof(t *testing.T, timeout time.Duration) {
	t.Helper()
	wasTimeout, wasInterval := closeProofTimeout, closeProofInterval
	closeProofTimeout, closeProofInterval = timeout, time.Millisecond
	t.Cleanup(func() { closeProofTimeout, closeProofInterval = wasTimeout, wasInterval })
}

// finishedWorld is a run whose program ended and whose terminal Core still lists.
func finishedWorld() world {
	return modified(healthyWorld(), func(w *world) { w.term.State, w.envGone, w.procs = "finished", true, 0 })
}

// endOnKill makes a successful terminal kill end the run as Core does: the
// terminal stays listed as finished and its processes are gone.
func (f *stopFixture) endOnKill() {
	kill := f.s.seams.Kill
	f.s.seams.Kill = func(ctx context.Context, socket, address string) error {
		err := kill(ctx, socket, address)
		if err == nil {
			f.check = finishedWorld()
		}
		return err
	}
}

func closePlan(t *testing.T, s *Store, q CloseQuery) CloseSet {
	t.Helper()
	set, err := s.ClosePlan(context.Background(), q)
	if err != nil {
		t.Fatalf("ClosePlan(%+v): %v", q, err)
	}
	return set
}

func onlyRun(t *testing.T, set CloseSet) CloseRun {
	t.Helper()
	if len(set.Runs) != 1 {
		t.Fatalf("got %d runs (%+v); want 1", len(set.Runs), set.Runs)
	}
	return set.Runs[0]
}

func byNumber() CloseQuery { return CloseQuery{Repo: closeRepo, Number: 42} }

// assertCloseResult fails unless the outcome matches and the reason is a fixed,
// path-free one (equal to reason when that is not empty).
func assertCloseResult(t *testing.T, got CloseResult, outcome CloseOutcome, reason string) {
	t.Helper()
	if got.Outcome != outcome || (reason != "" && got.Reason != reason) {
		t.Errorf("result = %v (%q); want %v (%q)", got.Outcome, got.Reason, outcome, reason)
	}
	assertFixedReason(t, got.Reason)
}

func TestClose_P136_VerifiedRunIsStoppedThroughStopAndItsExitProven(t *testing.T) {
	fastProof(t, 5*time.Second)
	for _, tc := range []struct {
		name      string
		placement Placement
		world     world
	}{
		{"sandbox run", containerPlacement, healthyWorld()},
		{"host run", hostPlacement, hostWorld()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopFixture(t, doneWorld(tc.world), tc.placement)
			f.endOnKill()
			before := imageOf(t, f.dir)

			planned := onlyRun(t, closePlan(t, f.s, CloseQuery{Repo: "Owner/REPO", Number: 42}))

			want := CloseRun{
				Handle: f.handle, Repo: closeRepo, Number: 42, Workflow: WorkflowRefine,
				Subject: SubjectIssue, Name: "42-refine", Address: testAddress,
				CloseResult: CloseResult{Outcome: CloseClosed, Reason: reasonClosePlanned},
			}
			if planned != want {
				t.Fatalf("planned = %+v; want %+v", planned, want)
			}
			f.assertNothingDone(before)

			got := f.s.Close(context.Background(), planned.Handle, allow)

			assertCloseResult(t, got, CloseClosed, reasonCloseStopped)
			if !got.Ended || !got.Listed || got.KeptShell {
				t.Errorf("result = %+v; want ended and listed", got)
			}
			if want := []killCall{{stopSocket, testAddress}}; !slices.Equal(f.log.kills, want) {
				t.Errorf("Kill calls = %v, want exactly %v", f.log.kills, want)
			}
			// Stop re-reads the identity right before the kill, on the kill's socket.
			if len(f.log.terminalSockets) != 2 {
				t.Errorf("Core reads before the kill = %v; want the classifier's and the revalidation", f.log.terminalSockets)
			}
			before.assertSame(t, f.dir)
		})
	}
}

func TestClose_P136_IdentityChangedBetweenPreviewAndStopKillsNothing(t *testing.T) {
	fastProof(t, time.Second)
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	planned := onlyRun(t, closePlan(t, f.s, byNumber()))
	assertCloseResult(t, planned.CloseResult, CloseClosed, reasonClosePlanned)
	f.check.term.CreatedMs++
	before := imageOf(t, f.dir)

	got := f.s.ForceClose(context.Background(), planned.Handle)

	assertCloseResult(t, got, CloseUnverified, "")
	f.assertNothingDone(before)
}

func TestClosePlan_P137_EachRunGetsOneOutcomeAndAFixedReason(t *testing.T) {
	cases := []struct {
		name    string
		build   func(t *testing.T) *Store
		outcome CloseOutcome
		reason  string
		ended   bool
		listed  bool
	}{
		{"verified", func(t *testing.T) *Store {
			return newStopFixture(t, healthyWorld(), containerPlacement).s
		}, CloseClosed, reasonClosePlanned, false, false},
		{"still starting", func(t *testing.T) *Store {
			isolateStop(t)
			s, _ := newTestStore(t, world{reserverStart: testStart}.seams())
			setupRecord(t, s, testKey(), BackendHerdr, false)
			return s
		}, CloseRetained, "the reserving launcher is still running", false, false},
		{"dead reserver, terminal may exist", func(t *testing.T) *Store {
			isolateStop(t)
			s, _ := newTestStore(t, world{}.seams())
			setupRecord(t, s, testKey(), BackendHerdr, false)
			return s
		}, CloseUnverified, "the reserving launcher died and a Herdr terminal of this run may exist", false, false},
		{"already ended, still listed", func(t *testing.T) *Store {
			return newStopFixture(t, finishedWorld(), containerPlacement).s
		}, CloseClosed, reasonCloseEnded, true, true},
		{"already ended, terminal gone", func(t *testing.T) *Store {
			gone := modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 })
			return newStopFixture(t, gone, containerPlacement).s
		}, CloseClosed, reasonCloseEnded, true, false},
		{"finished, exit not proven", func(t *testing.T) *Store {
			w := modified(healthyWorld(), func(w *world) { w.term.State = "finished" })
			return newStopFixture(t, w, containerPlacement).s
		}, CloseUnverified, reasonFinishedUnproven, false, false},
		{"legacy, processes gone", func(t *testing.T) *Store {
			isolateStop(t)
			s, _ := rawStore(t, world{}.seams(), testKey(), legacyRecordJSONSchema(t, 2, testKey(), BackendHerdr, true))
			s.seams.LaunchProcesses = world{}.seams().LaunchProcesses
			s.seams.Herdr = func(context.Context, string) herdr.Result { return herdr.Absent }
			return s
		}, CloseClosed, reasonCloseEnded, true, false},
		{"legacy, processes alive", func(t *testing.T) *Store {
			isolateStop(t)
			s, _ := rawStore(t, world{procs: 1}.seams(), testKey(), legacyRecordJSONSchema(t, 1, testKey(), BackendHerdr, true))
			return s
		}, CloseUnverified, reasonCloseLegacy, false, false},
		{"legacy reservation", func(t *testing.T) *Store {
			isolateStop(t)
			s, _ := rawStore(t, world{}.seams(), testKey(), legacyRecordJSONSchema(t, 2, testKey(), BackendHerdr, false))
			return s
		}, CloseUnverified, reasonCloseLegacy, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.build(t)
			before := imageOf(t, s.dir)

			got := onlyRun(t, closePlan(t, s, byNumber()))

			assertCloseResult(t, got.CloseResult, tc.outcome, tc.reason)
			if got.Ended != tc.ended || got.Listed != tc.listed {
				t.Errorf("ended, listed = %v, %v; want %v, %v", got.Ended, got.Listed, tc.ended, tc.listed)
			}
			// A preview never deletes or rewrites a record, an exited one included.
			before.assertSame(t, s.dir)
		})
	}
}

// An older release's ended run is not stopped or listed by Core's own state, so
// it is silently gone only when Core says its terminal is absent.
func TestClosePlan_P137_AnEndedOlderReleaseRunIsGoneOnlyWithItsTerminalAbsent(t *testing.T) {
	for result, mayBeListed := range map[herdr.Result]bool{herdr.Absent: false, herdr.Present: true, herdr.Unreachable: true} {
		isolateStop(t)
		w := world{herdr: map[string]herdr.Result{testAddress: result}}
		s, _ := rawStore(t, w.seams(), testKey(), legacyRecordJSONSchema(t, 2, testKey(), BackendHerdr, true))

		got := onlyRun(t, closePlan(t, s, byNumber()))

		if !got.Ended || got.Listed || got.Address != testAddress || got.MayBeListed != mayBeListed {
			t.Errorf("Core %v: run = %+v; want ended at its address, may be listed %v", result, got, mayBeListed)
		}
		assertFixedReason(t, got.Reason)
	}
}

// The guard is asked after the classifier's slow probes and before the last
// identity read, and a run it refuses is not killed.
func TestClose_P140_TheGuardRefusesTheKillAfterTheSlowProbes(t *testing.T) {
	fastProof(t, time.Second)
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	busy := false
	f.onLaunchScan = func() { busy = true }
	held := CloseResult{Outcome: CloseRetained, Reason: "the run is working"}
	before := imageOf(t, f.dir)

	got := f.s.Close(context.Background(), f.handle, func() *CloseResult {
		f.log.note("guard")
		if busy {
			return &held
		}
		return nil
	})

	if got != held {
		t.Errorf("result = %+v; want the guard's", got)
	}
	if want := []string{"Endpoint", "TerminalAt", "guard"}; !slices.Equal(f.log.order, want) {
		t.Errorf("order = %v; want %v", f.log.order, want)
	}
	f.assertNoKills()
	before.assertSame(t, f.dir)
}

// reportOf is what Core's get reply parses to when its report is tail, read by the
// real herdr.InspectAt from a fake herdr-core. PATH holds no binary afterwards.
func reportOf(t *testing.T, tail string) herdr.Terminal {
	t.Helper()
	bin := t.TempDir()
	reply := `{"address":"` + testAddress + `","name":"42-refine","pid":1,"created_ms":1,"state":"live",` + tail + `}`
	exectest.WriteExecutable(t, filepath.Join(bin, "herdr-core"), "#!/bin/sh\nprintf '%s' "+exectest.ShellQuote(reply)+"\n")
	t.Setenv("PATH", bin)
	term, res := herdr.InspectAt(context.Background(), stopSocket, testAddress)
	if res != herdr.Present {
		t.Fatalf("the fake get reply %s is %v", tail, res)
	}
	t.Setenv("PATH", t.TempDir())
	return term
}

// The published status can lag Core, so without --force the last read must find
// the terminal reporting done, idle or error with no helper busy. Everything
// else is retained; only ForceClose goes past it.
func TestClose_P140_OnlyATerminalCoreReportsAtRestIsStoppedWithoutForce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tail     string
		closable bool
	}{
		{"done", `"status":{"state":"done"}`, true},
		{"idle with a done helper", `"status":{"state":"idle"},"records":{"a":{"state":"done"}}`, true},
		{"error", `"status":{"state":"error"}`, true},
		{"done with null records", `"status":{"state":"done"},"records":null`, true},
		{"working", `"status":{"state":"working"}`, false},
		{"blocked", `"status":{"state":"blocked"}`, false},
		{"unknown status", `"status":{"state":"resting"}`, false},
		{"absent status", `"title":"no status"`, false},
		{"null status", `"status":null`, false},
		{"empty status state", `"status":{"state":""}`, false},
		{"string-shaped status", `"status":"done"`, false},
		{"done with a working helper", `"status":{"state":"done"},"records":{"a":{"state":"working"}}`, false},
		{"done with unreadable helper records", `"status":{"state":"done"},"records":"unreadable"`, false},
		{"error with a working helper", `"status":{"state":"error"},"records":{"a":{"state":"working"}}`, false},
		{"error with a failed helper", `"status":{"state":"error"},"records":{"a":{"state":"error"}}`, false},
		{"error with unreadable helper records", `"status":{"state":"error"},"records":"unreadable"`, false},
	} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, force=%v", tc.name, force), func(t *testing.T) {
				fastProof(t, 5*time.Second)
				f := newStopFixture(t, healthyWorld(), containerPlacement)
				f.endOnKill()
				report := reportOf(t, tc.tail)
				// Set from inside the guard, as a program that resumes after it.
				resume := func() *CloseResult {
					f.check.term.Status, f.check.term.HelperBusy = report.Status, report.HelperBusy
					return nil
				}
				before := imageOf(t, f.dir)

				var got CloseResult
				if force {
					resume()
					got = f.s.ForceClose(context.Background(), f.handle)
				} else {
					got = f.s.Close(context.Background(), f.handle, resume)
				}

				if !tc.closable && !force {
					assertCloseResult(t, got, CloseRetained, ReasonCloseNotIdle)
					f.assertNothingDone(before)
					return
				}
				assertCloseResult(t, got, CloseClosed, reasonCloseStopped)
			})
		}
	}
}

// Dispatch stops with no person watching, so a terminal whose last turn ended in
// error is not one StopIdle kills, although Close does.
func TestStopIdle_OnlyADoneOrIdleTerminalIsStopped(t *testing.T) {
	for status, stopped := range map[string]bool{"done": true, "idle": true, "error": false, "working": false, "": false} {
		t.Run("status "+status, func(t *testing.T) {
			f := newStopFixture(t, modified(healthyWorld(), func(w *world) { w.term.Status = status }), containerPlacement)
			before := imageOf(t, f.dir)

			got, err := f.s.StopIdle(context.Background(), f.handle)

			if err != nil {
				t.Fatalf("StopIdle: %v", err)
			}
			if stopped {
				if got.Outcome != OutcomeStopped {
					t.Errorf("result = %+v; want stopped", got)
				}
				return
			}
			if want := (StopResult{Outcome: OutcomeUnknown, Reason: ReasonStopNotIdle}); got != want {
				t.Errorf("result = %+v; want %+v", got, want)
			}
			f.assertNothingDone(before)
		})
	}
}

// A caller that forgets the guard never kills: not even an idle run.
func TestClose_P140_ANilGuardStopsNothing(t *testing.T) {
	fastProof(t, time.Second)
	f := newStopFixture(t, doneWorld(healthyWorld()), containerPlacement)
	f.endOnKill()
	before := imageOf(t, f.dir)

	got := f.s.Close(context.Background(), f.handle, nil)

	assertCloseResult(t, got, CloseUnverified, "")
	if got.Ended {
		t.Errorf("result = %+v; want nothing claimed", got)
	}
	f.assertNothingDone(before)
}

// doneWorld is w with a terminal that reports done.
func doneWorld(w world) world {
	return modified(w, func(w *world) { w.term.Status = "done" })
}

// allow is a guard that holds nothing back.
func allow() *CloseResult { return nil }

// An allowing guard is followed by the identity read, then the kill.
func TestClose_P136_AnAllowingGuardRunsBeforeTheLastIdentityRead(t *testing.T) {
	fastProof(t, 5*time.Second)
	f := newStopFixture(t, doneWorld(healthyWorld()), containerPlacement)
	f.endOnKill()

	got := f.s.Close(context.Background(), f.handle, func() *CloseResult { f.log.note("guard"); return nil })

	assertCloseResult(t, got, CloseClosed, reasonCloseStopped)
	if want := []string{"Endpoint", "TerminalAt", "guard", "TerminalAt", "Kill"}; len(f.log.order) < len(want) || !slices.Equal(f.log.order[:len(want)], want) {
		t.Errorf("order = %v; want it to start with %v", f.log.order, want)
	}
}

// A handle is what a caller puts in `cenci runs stop <handle>`, and Stop refuses
// every record of an older release, so such a run carries none.
func TestClosePlan_P137_AnOlderReleaseRunCarriesNoHandle(t *testing.T) {
	for _, tc := range []struct {
		name              string
		schema            int
		confirmed         bool
		world             world
		processesAreAlive bool
	}{
		{"schema 1, processes alive", 1, true, world{procs: 1}, true},
		{"schema 2, processes alive", 2, true, world{procs: 1}, true},
		{"schema 2, processes gone", 2, true, world{}, false},
		{"schema 2 reservation", 2, false, world{reserverStart: testStart}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateStop(t)
			record := legacyRecordJSONSchema(t, tc.schema, testKey(), BackendHerdr, tc.confirmed)
			s, _ := rawStore(t, tc.world.seams(), testKey(), record)

			got := onlyRun(t, closePlan(t, s, byNumber()))

			if got.Handle != "" {
				t.Errorf("handle = %q; want none, because Stop refuses the run", got.Handle)
			}
			if got.Name != "42-refine" || got.Ended == tc.processesAreAlive {
				t.Errorf("run = %+v; want it named, ended only with its processes gone", got)
			}
		})
	}
}

// launchKillFails makes the launch kill fail after the terminal kill, with a
// launch process surviving.
func launchKillFails(f *stopFixture) {
	f.launchKillErr = f.leaky()
	kill := f.s.seams.Kill
	f.s.seams.Kill = func(ctx context.Context, socket, address string) error {
		f.check = modified(healthyWorld(), func(w *world) { w.term.State = "finished" })
		return kill(ctx, socket, address)
	}
}

// The unforced close reports a failed launch kill as ForceClose does.
func TestClose_P137_ALaunchKillFailureWithoutForceIsUnverified(t *testing.T) {
	fastProof(t, 10*time.Second)
	f := newStopFixture(t, doneWorld(healthyWorld()), containerPlacement)
	launchKillFails(f)
	before := imageOf(t, f.dir)

	got := f.s.Close(context.Background(), f.handle, allow)

	assertCloseResult(t, got, CloseUnverified, reasonStopLaunchKillFailed)
	if got.Ended || len(f.log.kills) != 1 {
		t.Errorf("result = %+v, Kill calls = %v; want not ended after one kill", got, f.log.kills)
	}
	before.assertSame(t, f.dir)
}

func TestClose_P137_ClosedOnlyAfterTheExitIsProven(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(f *stopFixture, cancel context.CancelFunc)
		outcome CloseOutcome
		reason  string
		kills   int
	}{
		{"the kill succeeds but the exit is never proven", func(*stopFixture, context.CancelFunc) {},
			CloseUnverified, reasonCloseUnproven, 1},
		{"the exit is proven only after several polls", func(f *stopFixture, _ context.CancelFunc) {
			reads := 0
			terminal := f.s.seams.Terminal
			f.s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
				if reads++; reads == 3 {
					f.check = finishedWorld()
				}
				return terminal(ctx, address)
			}
		}, CloseClosed, reasonCloseStopped, 1},
		{"the caller's context ends during the launch kill", func(f *stopFixture, cancel context.CancelFunc) {
			f.endOnKill()
			f.s.seams.KillLaunch = func(context.Context, string, string, string) error { cancel(); return nil }
			processes := f.s.seams.LaunchProcesses
			f.s.seams.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return processes(ctx, rt, container, id)
			}
		}, CloseClosed, reasonCloseStopped, 1},
		{"the kill fails", func(f *stopFixture, _ context.CancelFunc) {
			f.killErr = f.leaky()
		}, CloseUnverified, reasonStopKillFailed, 1},
		{"the launch kill fails and a launch process survives", func(f *stopFixture, _ context.CancelFunc) {
			launchKillFails(f)
		}, CloseUnverified, reasonStopLaunchKillFailed, 1},
		{"the run ended between preview and stop", func(f *stopFixture, _ context.CancelFunc) {
			f.check = finishedWorld()
		}, CloseClosed, reasonCloseEnded, 0},
		{"the caller's context is already over", func(_ *stopFixture, cancel context.CancelFunc) {
			cancel()
		}, CloseUnverified, "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A proven exit returns at once, so only the never-proven case waits
			// out its deadline; the others get room for a slow machine.
			timeout := 10 * time.Second
			if tc.reason == reasonCloseUnproven {
				timeout = 100 * time.Millisecond
			}
			fastProof(t, timeout)
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.arrange(f, cancel)
			before := imageOf(t, f.dir)

			got := f.s.ForceClose(ctx, f.handle)

			assertCloseResult(t, got, tc.outcome, tc.reason)
			if got.Ended != (tc.outcome == CloseClosed) {
				t.Errorf("ended = %v for %v", got.Ended, got.Outcome)
			}
			if len(f.log.kills) != tc.kills {
				t.Errorf("Kill calls = %v, want %d", f.log.kills, tc.kills)
			}
			before.assertSame(t, f.dir)
		})
	}
}

func TestClose_P137_StillStartingRunIsRetained(t *testing.T) {
	isolateStop(t)
	s, dir := newTestStore(t, world{reserverStart: testStart}.seams())
	gen := setupRecord(t, s, testKey(), BackendHerdr, false)
	f := attach(t, s, dir, wantHandle(gen), gen, world{reserverStart: testStart})

	got := f.s.ForceClose(context.Background(), f.handle)

	assertCloseResult(t, got, CloseRetained, "the reserving launcher is still running")
	f.assertNoKills()
}

func TestCloseOutcome_P137_ZeroValueClaimsNothing(t *testing.T) {
	var zero CloseResult
	if zero.Outcome != CloseUnverified {
		t.Errorf("zero outcome = %v; want unverified", zero.Outcome)
	}
	for outcome, want := range map[CloseOutcome]string{
		CloseUnverified: "unverified", CloseClosed: "closed", CloseRetained: "retained", CloseOutcome(99): "unverified",
	} {
		if got := outcome.String(); got != want {
			t.Errorf("CloseOutcome(%d) = %q; want %q", outcome, got, want)
		}
	}
}

// otherRepoRun adds a confirmed run of the same number and workflow in another
// repository, at its own address.
func otherRepoRun(t *testing.T, s *Store) Key {
	t.Helper()
	k := Key{Repo: "owner/other", Issue: 42, Workflow: WorkflowRefine}
	placeRecord(t, s, k, BackendHerdr, otherLaunchID, Placement{Address: "t9", Container: testContainer, Runtime: testRuntime})
	return k
}

func TestClosePlan_P141_OnlyTheCurrentRepositorysRunMatches(t *testing.T) {
	for _, q := range []CloseQuery{byNumber(), {Repo: closeRepo, Name: "42-refine"}} {
		f := newStopFixture(t, healthyWorld(), containerPlacement)
		other := recordPath(t, f.dir, otherRepoRun(t, f.s))
		before := snapshot(t, other)
		var probed []string
		terminal := f.s.seams.Terminal
		f.s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
			probed = append(probed, address)
			return terminal(ctx, address)
		}

		got := onlyRun(t, closePlan(t, f.s, q))

		if got.Repo != closeRepo || got.Address != testAddress {
			t.Errorf("%+v matched %+v; want the run of %s", q, got, closeRepo)
		}
		if !slices.Equal(probed, []string{testAddress}) {
			t.Errorf("%+v probed %v; want only the current repository's terminal", q, probed)
		}
		assertUnchanged(t, other, before)
	}
}

func TestClosePlan_P141_OutsideARepositoryEveryRepositoryMatches(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	otherRepoRun(t, f.s)

	set := closePlan(t, f.s, CloseQuery{Number: 42})

	repos := []string{}
	for _, run := range set.Runs {
		repos = append(repos, run.Repo)
	}
	slices.Sort(repos)
	if !slices.Equal(repos, []string{"owner/other", closeRepo}) {
		t.Errorf("repositories = %v; want both", repos)
	}
}

func TestClosePlan_P141_OtherNumbersNamesAndTmuxRecordsDoNotMatch(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	setupRecord(t, f.s, Key{Repo: closeRepo, Issue: 7, Workflow: WorkflowRefine}, BackendTmux, false)

	for _, q := range []CloseQuery{
		{Repo: closeRepo, Number: 4},
		{Repo: closeRepo, Number: 7},
		{Repo: closeRepo, Name: "42"},
		{Repo: closeRepo, Name: "7-refine"},
		{Repo: "owner/absent", Number: 42},
	} {
		if set := closePlan(t, f.s, q); len(set.Runs) != 0 || set.Unreadable {
			t.Errorf("ClosePlan(%+v) = %+v; want nothing", q, set)
		}
	}
}

func TestClosePlan_P141_AnAbsentStoreIsEmptyAndAnInvalidQueryOrStoreIsAnError(t *testing.T) {
	isolateStop(t)
	s, dir := newTestStore(t, Seams{})
	if set := closePlan(t, s, byNumber()); len(set.Runs) != 0 || set.Unreadable {
		t.Errorf("absent store = %+v; want nothing", set)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a preview created the store: %v", err)
	}
	for _, q := range []CloseQuery{{Repo: closeRepo}, {Repo: closeRepo, Number: -1}} {
		if _, err := s.ClosePlan(context.Background(), q); !errors.Is(err, ErrInvalid) {
			t.Errorf("ClosePlan(%+v) error = %v; want ErrInvalid", q, err)
		}
	}
	if _, err := New("", Options{}).ClosePlan(context.Background(), byNumber()); !errors.Is(err, ErrUnresolved) {
		t.Errorf("unresolved store error = %v; want ErrUnresolved", err)
	}
}

func TestClose_P142_UnprovenIdentityIsUnverifiedAndNeverKilled(t *testing.T) {
	cases := []struct {
		name  string
		check world
	}{
		{"Core unreachable", modified(healthyWorld(), func(w *world) { w.core = herdr.Unreachable })},
		{"reused address, a launch process survives", modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine" })},
		{"terminal gone, a launch process survives", modified(healthyWorld(), func(w *world) { w.core = herdr.Absent })},
		{"reused address, launch processes unreadable", modified(healthyWorld(), func(w *world) {
			w.term.CreatedMs++
			w.procs, w.procsErr, w.running = 0, errUnreadable, []string{testContainer}
		})},
		{"another Core instance", modified(healthyWorld(), func(w *world) { w.host.Instance = "778:8000@" + testBootID })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fastProof(t, time.Second)
			f := newStopFixture(t, tc.check, containerPlacement)
			before := imageOf(t, f.dir)

			planned := onlyRun(t, closePlan(t, f.s, byNumber()))
			got := f.s.ForceClose(context.Background(), planned.Handle)

			assertCloseResult(t, planned.CloseResult, CloseUnverified, "")
			assertCloseResult(t, got, CloseUnverified, "")
			f.assertNothingDone(before)
		})
	}
}

func TestClose_P142_AnUnreadableRecordOfTheRunsOwnKeyIsUnverified(t *testing.T) {
	implement := Key{Repo: closeRepo, Issue: 42, Workflow: WorkflowImplement}
	for _, q := range []CloseQuery{byNumber(), {Repo: closeRepo, Name: "42-implement"}} {
		isolateStop(t)
		s, _ := rawStore(t, world{}.seams(), implement, []byte(`{"schema":3,`))

		set := closePlan(t, s, q)

		got := onlyRun(t, set)
		want := CloseRun{
			Repo: closeRepo, Number: 42, Workflow: WorkflowImplement, Subject: SubjectIssue, Name: "42-implement",
			CloseResult: CloseResult{Outcome: CloseUnverified, Reason: ErrCorrupt.Error()},
		}
		if got != want || !set.Unreadable {
			t.Errorf("ClosePlan(%+v) = %+v; want %+v with the store unreadable", q, set, want)
		}
	}
}

// Stop refuses every handle while any record file is unreadable, so a verified
// run is previewed as unverified, keeping the handle that works once that record
// is repaired, and closing it kills nothing.
func TestClose_P142_AnyUnreadableRecordHoldsAVerifiedRun(t *testing.T) {
	fastProof(t, time.Second)
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	writeRecordFile(t, f.dir, Key{Repo: closeRepo, Issue: 7, Workflow: WorkflowRefine}, []byte(`{"schema":3,`))
	before := imageOf(t, f.dir)

	set := closePlan(t, f.s, byNumber())
	got := f.s.ForceClose(context.Background(), f.handle)

	planned := onlyRun(t, set)
	assertCloseResult(t, planned.CloseResult, CloseUnverified, reasonCloseStoreUnreadable)
	if planned.Handle != f.handle || !set.Unreadable {
		t.Errorf("set = %+v; want the run's handle and the store unreadable", set)
	}
	assertCloseResult(t, got, CloseUnverified, ErrCorrupt.Error())
	f.assertNothingDone(before)
}

// Another key's unreadable record is not a run of this number, and outside a
// repository no key can be named.
func TestClosePlan_P142_AnUnreadableRecordOfAnotherKeyAddsNoRun(t *testing.T) {
	isolateStop(t)
	s, _ := rawStore(t, world{}.seams(), testKey(), []byte(`{"schema":3,`))

	for _, q := range []CloseQuery{
		{Repo: closeRepo, Number: 7},
		{Repo: "owner/other", Number: 42},
		{Repo: closeRepo, Name: "42-implement"},
		{Repo: closeRepo, Name: "plain"},
		{Number: 42},
	} {
		if set := closePlan(t, s, q); len(set.Runs) != 0 || !set.Unreadable {
			t.Errorf("ClosePlan(%+v) = %+v; want no run and the store unreadable", q, set)
		}
	}
}

func TestClosePlan_P142_ARecordChangedDuringTheProbeIsUnverifiedWithNoHandle(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	path := recordPath(t, f.dir, testKey())
	terminal := f.s.seams.Terminal
	f.s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		_ = os.Remove(path)
		return terminal(ctx, address)
	}

	got := onlyRun(t, closePlan(t, f.s, byNumber()))

	assertCloseResult(t, got.CloseResult, CloseUnverified, reasonChanged)
	if got.Handle != "" || got.Name != "42-refine" || got.Address != testAddress {
		t.Errorf("run = %+v; want the snapshot's name and address and no handle", got)
	}
}

func TestClose_P143_AKeptShellIsRetainedAndNeverKilled(t *testing.T) {
	cases := []struct {
		name   string
		check  world
		reason string
	}{
		{"a different live pid", modified(healthyWorld(), func(w *world) { w.term.Pid++; w.procs = 0 }), reasonOtherProcess},
		{"a different live pid after a Core restart", modified(healthyWorld(), func(w *world) {
			w.term.Pid++
			w.procs, w.host = 0, HostState{Gone: true}
		}), reasonOtherProcess},
		{"a matching terminal with no launch process", modified(healthyWorld(), func(w *world) { w.procs = 0 }), reasonKeptShell},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fastProof(t, time.Second)
			f := newStopFixture(t, tc.check, containerPlacement)
			before := imageOf(t, f.dir)

			planned := onlyRun(t, closePlan(t, f.s, byNumber()))
			got := f.s.ForceClose(context.Background(), planned.Handle)

			for _, result := range []CloseResult{planned.CloseResult, got} {
				assertCloseResult(t, result, CloseRetained, tc.reason)
				if !result.KeptShell || result.Ended || result.OtherProcess != (tc.reason == reasonOtherProcess) {
					t.Errorf("result = %+v; want a kept shell that has not ended", result)
				}
			}
			if planned.Address != testAddress {
				t.Errorf("address = %q; want the kept terminal's", planned.Address)
			}
			f.assertNothingDone(before)
		})
	}
}

// Reasons never name the run's terminal, launch or store.
func TestClosePlan_P137_RunsCarryNoGenerationOrLaunchValues(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)

	got := onlyRun(t, closePlan(t, f.s, byNumber()))

	for _, text := range []string{got.Handle, got.Repo, got.Name, got.Address, got.Reason} {
		for _, secret := range secretsOf(f.dir, f.gen) {
			if strings.Contains(text, secret) {
				t.Errorf("%q names %q", text, secret)
			}
		}
	}
}
