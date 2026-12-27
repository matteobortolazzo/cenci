package dispatch

// #2053: dispatch hands off a finished Herdr Core worker once, and stops its
// terminal only when that terminal is the last thing blocking the ticket's next
// launch. These tests drive the real ledger and a real run store over fake
// probes; a stop is observed as a call of the store's Kill seam.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const (
	coreRepo     = "o/r"
	coreTicket   = 42
	coreAddress  = "t7"
	coreInstance = "777:8000@0123abcd-0123-4abc-8def-0123456789ab"
	coreStart    = "9000@0123abcd-0123-4abc-8def-0123456789ab"
	corePid      = 5150

	notFinishedReason = "capacity held: the earlier worker's terminal is not proven finished; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop %s`, otherwise see the logged cause"
	resumedReason     = "capacity held: the earlier worker resumed and is working, or does not report done; held until that run finishes; see `cenci runs ls`, and only to end it on purpose, `cenci runs stop %s`"
	notGoneReason     = "capacity held: the earlier worker's terminal was stopped but is not proven gone; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop %s`, otherwise `cenci sandbox reap-orphans`"
	heldLog           = "dispatch: #42 held for the earlier worker's terminal: "
)

// coreRig is a host with one admission ledger and one run store. The fields are
// what the store's probes answer now.
type coreRig struct {
	t       *testing.T
	ledger  *capacity.Ledger
	runs    string
	store   *refinerun.Store
	cfg     Config
	spawned *[]string
	mut     *fakeMutator

	names            map[string]string // terminal name by address
	byName, terminal herdr.Result
	pid              int
	instance         string
	processGone      bool
	killLeavesRun    bool
	killErr          error
	slowStopCheck    time.Duration
	report           string // Core's status of the terminal
	kills            []string

	fresh    *watch.StateSnapshot // what the close step reads
	freshErr error
}

func newCoreRig(t *testing.T) *coreRig {
	t.Helper()
	ledger, _ := useLedger(t)
	r := &coreRig{
		t: t, ledger: ledger, runs: filepath.Join(t.TempDir(), "cenci", "refine-runs"),
		cfg: capacityConfig(t, 3, capRepo{name: coreRepo}), spawned: recordSpawns(t), mut: &fakeMutator{},
		names: map[string]string{}, terminal: herdr.Present, byName: herdr.Absent, pid: corePid, instance: coreInstance,
		fresh: snapshotOf(doneRow()), report: "done",
	}
	terminalAt := func(address string) (herdr.Terminal, herdr.Result) {
		return herdr.Terminal{Address: address, Name: r.names[address], CreatedMs: 1700000000000, Pid: r.pid, State: "live", Status: r.report}, r.terminal
	}
	r.store = refinerun.New(r.runs, refinerun.Options{Seams: refinerun.Seams{
		Process:  func(int) (string, bool) { return "1000", false },
		Herdr:    func(context.Context, string) herdr.Result { return r.byName },
		Terminal: func(_ context.Context, a string) (herdr.Terminal, herdr.Result) { return terminalAt(a) },
		TerminalAt: func(_ context.Context, _, a string) (herdr.Terminal, herdr.Result) {
			time.Sleep(r.slowStopCheck)
			return terminalAt(a)
		},
		Endpoint: func() string { return "/run/herdr-test/core.sock" },
		Kill: func(_ context.Context, _, address string) error {
			r.kills = append(r.kills, address)
			if r.killErr == nil && !r.killLeavesRun {
				r.terminal, r.processGone = herdr.Absent, true
			}
			return r.killErr
		},
		HostProcess: func(int) refinerun.HostState {
			return refinerun.HostState{Start: coreStart, Instance: r.instance, Gone: r.processGone}
		},
		LaunchEnv: func(int, string, string) (bool, bool) { return !r.processGone, r.processGone },
	}})

	prevRuns, prevSnap, prevInv := coreRunsFn, coreSnapshotFn, coreInventoryFn
	prevBudget, prevWait, prevPoll := coreStopBudget, coreGoneWait, coreGonePoll
	coreRunsFn = func() coreRuns { return r.store }
	coreSnapshotFn = func() (*watch.StateSnapshot, error) { return r.fresh, r.freshErr }
	coreInventoryFn = func(entries []capacity.Entry) (capacity.SocketInventory, error) {
		return r.store.CapacityInventory(context.Background(), entries)
	}
	coreGoneWait, coreGonePoll = 250*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() {
		coreRunsFn, coreSnapshotFn, coreInventoryFn = prevRuns, prevSnap, prevInv
		coreStopBudget, coreGoneWait, coreGonePoll = prevBudget, prevWait, prevPoll
	})
	return r
}

func implementKey(repo string) refinerun.Key {
	return refinerun.Key{Repo: repo, Issue: coreTicket, Workflow: refinerun.WorkflowImplement}
}

// run writes the confirmed run record `cenci run` would and returns its handle.
func (r *coreRig) run(k refinerun.Key, address, launchID string) string {
	r.t.Helper()
	r.names[address] = k.TerminalName()
	res, err := r.store.Reserve(context.Background(), k, refinerun.Launch{
		LauncherPID: 4242, LauncherStart: "1000", Backend: refinerun.BackendHerdr, LaunchID: launchID, Name: k.TerminalName(),
	})
	if err != nil || res.State != refinerun.Fresh {
		r.t.Fatalf("Reserve = %v, %v", res.State, err)
	}
	if err := r.store.Confirm(k, launchID, res.Record.Generation, refinerun.Placement{Address: address}); err != nil {
		r.t.Fatal(err)
	}
	entries, err := r.store.List(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range entries {
		if e.Result.Record.LaunchID == launchID {
			return e.Handle
		}
	}
	r.t.Fatalf("no handle for launch %s in %+v", launchID, entries)
	return ""
}

// worker is dispatch's own confirmed Core worker: a run and its ledger entry.
func (r *coreRig) worker(repo string, kind capacity.Kind, address, launchID string) (string, capacity.Permit) {
	r.t.Helper()
	handle := r.run(implementKey(repo), address, launchID)
	name := implementKey(repo).TerminalName()
	d, err := r.ledger.Admit(capacity.Request{
		Kind: kind, Repo: repo, Ticket: coreTicket, Socket: capacity.CoreSocket, Window: name, Dir: "/repo", LaunchID: launchID,
		Limits: capacity.Limits{Machine: 99},
	})
	if err != nil || !d.Admitted {
		r.t.Fatalf("Admit: %+v, %v", d, err)
	}
	if err := r.ledger.Confirm(d.Permit, capacity.Confirmation{Socket: capacity.CoreSocket, Window: name, LaunchID: launchID, RunHandle: handle}); err != nil {
		r.t.Fatal(err)
	}
	return handle, d.Permit
}

// marked is a finished worker already handed off: no slot, one mark.
func (r *coreRig) marked(repo, address, launchID string) string {
	r.t.Helper()
	handle, permit := r.worker(repo, capacity.KindImplement, address, launchID)
	moved, err := r.ledger.HandOff(permit.HolderID, time.Now().Add(time.Minute))
	if err != nil || !moved {
		r.t.Fatalf("HandOff = %v, %v", moved, err)
	}
	return handle
}

func (r *coreRig) snapshot() capacity.Snapshot {
	r.t.Helper()
	snap, err := r.ledger.Peek()
	if err != nil {
		r.t.Fatal(err)
	}
	return snap
}

// pass runs one real dispatch pass with a daily quota, over deps' tickets.
func (r *coreRig) pass(deps dispatchDeps) string {
	r.t.Helper()
	var buf bytes.Buffer
	if _, err := applyDispatch(withQuota(r.cfg), deps, fakeController{}, r.mut, false, &buf); err != nil {
		r.t.Fatalf("applyDispatch: %v\n%s", err, buf.String())
	}
	return buf.String()
}

func plannedDeps() dispatchDeps {
	return capacityDeps(ticketRef{repo: coreRepo, number: coreTicket})
}

// assertLaunched: wantKills stops, one launch and no mark left.
func (r *coreRig) assertLaunched(wantKills int, log string) {
	r.t.Helper()
	if len(r.kills) != wantKills {
		r.t.Errorf("kills = %v, want %d\n%s", r.kills, wantKills, log)
	}
	if !slices.Equal(*r.spawned, []string{"42"}) {
		r.t.Errorf("spawned = %v, want ticket 42\n%s", *r.spawned, log)
	}
	if got := r.snapshot().Handoffs; len(got) != 0 {
		r.t.Errorf("marks = %+v, want none\n%s", got, log)
	}
}

// assertHeld: nothing launched, no label edited, the mark kept, and the slot and
// the quota unit returned.
func (r *coreRig) assertHeld(log, reason string) {
	r.t.Helper()
	if !strings.Contains(log, reason) {
		r.t.Errorf("log lacks the hold reason %q:\n%s", reason, log)
	}
	if len(*r.spawned) != 0 || len(r.mut.labelEdits) != 0 {
		r.t.Errorf("spawned = %v, label edits = %+v, want neither", *r.spawned, r.mut.labelEdits)
	}
	snap := r.snapshot()
	if len(snap.Entries) != 0 || len(snap.Handoffs) != 1 {
		r.t.Errorf("entries = %+v, marks = %+v; want no slot held and the mark kept", snap.Entries, snap.Handoffs)
	}
	used, err := r.ledger.DailyUsed(time.Now())
	if err != nil || used != 0 {
		r.t.Errorf("daily quota used = %d, %v; want the unit returned", used, err)
	}
}

func doneRow() watch.WindowState {
	return watch.WindowState{
		WindowName: implementKey(coreRepo).TerminalName(), Status: "done", HerdrTerminal: coreAddress,
		Owned: watch.OwnedHerdr, OwnedStatus: "turn complete", Workflow: refinerun.WorkflowImplement, RepoKey: herdr.RepoKey(coreRepo),
	}
}

func rowWith(mutate func(*watch.WindowState)) watch.WindowState {
	row := doneRow()
	mutate(&row)
	return row
}

func snapshotOf(rows ...watch.WindowState) *watch.StateSnapshot { return snapshot(0, 0, rows...) }

// release runs the finished-worker release over a ticket with labels.
func (r *coreRig) release(snap *watch.StateSnapshot, labels ...string) string {
	r.t.Helper()
	var buf bytes.Buffer
	releaseFinishedWorkers(r.ledger, []Ticket{{Repo: coreRepo, Number: coreTicket, Labels: labels}}, snap, time.Now().Add(time.Millisecond), "dispatch", &buf)
	return buf.String()
}

func (r *coreRig) assertHandedOff(handle, log string) {
	r.t.Helper()
	snap := r.snapshot()
	if len(snap.Entries) != 0 || len(snap.Handoffs) != 1 || snap.Handoffs[0].RunHandle != handle {
		r.t.Errorf("entries = %+v, marks = %+v; want the slot freed with a mark\n%s", snap.Entries, snap.Handoffs, log)
	}
	if len(r.kills) != 0 {
		r.t.Errorf("kills = %v, a release never stops a terminal", r.kills)
	}
}

// -- release (P120, P122) -----------------------------------------------------

func TestCoreHandOff_WorkflowCompleteReleasesTheSlot(t *testing.T) {
	r := newCoreRig(t)
	handle, _ := r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	row := rowWith(func(w *watch.WindowState) { w.OwnedStatus = "workflow complete" })
	r.assertHandedOff(handle, r.release(snapshotOf(row)))
}

func TestCoreHandOff_PlannedLabelReleasesTheSlot(t *testing.T) {
	r := newCoreRig(t)
	handle, _ := r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	r.assertHandedOff(handle, r.release(snapshotOf(doneRow()), "Planned"))
}

func TestCoreHandOff_InputNeededLabelReleasesTheSlot(t *testing.T) {
	r := newCoreRig(t)
	handle, _ := r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	r.assertHandedOff(handle, r.release(snapshotOf(doneRow()), "Input Needed"))
}

func TestCoreHandOff_InReviewLabelReleasesTheSlotOnce(t *testing.T) {
	r := newCoreRig(t)
	handle, _ := r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	log := r.release(snapshotOf(doneRow()), "In Review")
	log += r.release(snapshotOf(doneRow()), "In Review")
	if n := strings.Count(log, "handed off"); n != 1 {
		t.Errorf("handed off %d times, want once:\n%s", n, log)
	}
	r.assertHandedOff(handle, log)
}

func TestCoreReconcile_AProvenExitReleasesTheSlot(t *testing.T) {
	r := newCoreRig(t)
	r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	r.terminal, r.processGone = herdr.Absent, true
	var buf bytes.Buffer
	reconcileCapacity(&buf)
	reconcileCapacity(&buf)
	if snap := r.snapshot(); len(snap.Entries) != 0 || len(snap.Handoffs) != 0 {
		t.Errorf("entries = %+v, marks = %+v; want the slot freed with no mark\n%s", snap.Entries, snap.Handoffs, buf.String())
	}
	if n := strings.Count(buf.String(), "released the implement reservation"); n != 1 {
		t.Errorf("released %d times, want once:\n%s", n, buf.String())
	}
}

func TestCoreHandOff_AnythingUnfinishedOrUnprovenKeepsTheSlot(t *testing.T) {
	status := func(s string) *watch.StateSnapshot {
		return snapshotOf(rowWith(func(w *watch.WindowState) { w.Status = s }))
	}
	cases := []struct {
		name   string
		snap   *watch.StateSnapshot
		labels []string
		setup  func(r *coreRig)
	}{
		{"an idle session", status("idle"), []string{"Planned"}, nil},
		{"a run still working behind a closed viewer", status("running"), []string{"Planned"}, nil},
		{"a session waiting for input", status("need-input"), []string{"Input Needed"}, nil},
		{"an unreachable Core", snapshotOf(doneRow()), []string{"Planned"}, func(r *coreRig) { r.terminal = herdr.Unreachable }},
		{"a missing terminal with a live process", snapshotOf(doneRow()), []string{"Planned"}, func(r *coreRig) { r.terminal = herdr.Absent }},
		{"another Core instance", snapshotOf(doneRow()), []string{"Planned"}, func(r *coreRig) { r.instance = "1:2@other" }},
		{"no label", snapshotOf(doneRow()), nil, nil},
		{"still Working", snapshotOf(doneRow()), []string{"Planned", "Working"}, nil},
		{"no row", snapshotOf(), []string{"Planned"}, nil},
		{"two rows of the name", snapshotOf(doneRow(), doneRow()), []string{"Planned"}, nil},
		{"a row of another repository", snapshotOf(rowWith(func(w *watch.WindowState) { w.RepoKey = herdr.RepoKey("o/other") })), []string{"Planned"}, nil},
		{"a row at another address", snapshotOf(rowWith(func(w *watch.WindowState) { w.HerdrTerminal = "t9" })), []string{"Planned"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreRig(t)
			r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
			if tc.setup != nil {
				tc.setup(r)
			}
			log := r.release(tc.snap, tc.labels...)
			if snap := r.snapshot(); len(snap.Entries) != 1 || len(snap.Handoffs) != 0 {
				t.Errorf("entries = %+v, marks = %+v; want the slot kept\n%s", snap.Entries, snap.Handoffs, log)
			}
		})
	}
}

func TestCoreHandOff_AnExpectedHandoffThatFailsVerificationSaysSo(t *testing.T) {
	r := newCoreRig(t)
	handle, _ := r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	r.terminal = herdr.Unreachable
	log := r.release(snapshotOf(doneRow()), "Planned")
	for _, want := range []string{"o/r#42", handle, "keeps its slot"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
}

// -- close (P121, P123) -------------------------------------------------------

func TestCoreClose_APlannedTicketsFinishedTerminalIsStoppedOnceAndLaunches(t *testing.T) {
	r := newCoreRig(t)
	r.worker(coreRepo, capacity.KindImplement, coreAddress, coreLaunch)
	deps := plannedDeps()
	deps.Snapshot, deps.SnapshotReadAt = snapshotOf(doneRow()), time.Now().Add(time.Millisecond)
	log := r.pass(deps)
	r.assertLaunched(1, log)
}

func TestCoreClose_AnInputNeededResumeStopsOnceAndLaunches(t *testing.T) {
	r := newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	log := r.pass(resumeDispatchDeps(capacityNow))
	r.assertLaunched(1, log)
}

func TestCoreClose_ATerminalTypedIntoBeforeTheCloseIsNotStopped(t *testing.T) {
	r := newCoreRig(t)
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	r.fresh = snapshotOf(rowWith(func(w *watch.WindowState) { w.Status, w.OwnedStatus = "running", "working" }))
	deps := plannedDeps()
	deps.Snapshot = snapshotOf(doneRow())
	log := r.pass(deps)
	if len(r.kills) != 0 {
		t.Errorf("kills = %v, want none", r.kills)
	}
	r.assertHeld(log, fmt.Sprintf(resumedReason, handle))
}

// freshIssue answers the pre-launch re-read with the collected ticket and every
// later read, the close step's, with mutate applied.
func freshIssue(t *testing.T, mutate func(*liveIssue) error) {
	t.Helper()
	calls := 0
	stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) {
		live := liveIssue{Labels: slices.Clone(tk.Labels), Assignees: tk.Assignees, State: issueStateOpen}
		calls++
		if calls == 1 {
			return live, nil
		}
		err := mutate(&live)
		return live, err
	})
}

func TestCoreClose_NothingIsStoppedWhenAnyConditionFails(t *testing.T) {
	issue := func(mutate func(*liveIssue)) func(*testing.T, *coreRig) {
		return func(t *testing.T, _ *coreRig) {
			freshIssue(t, func(l *liveIssue) error { mutate(l); return nil })
		}
	}
	rig := func(mutate func(*coreRig)) func(*testing.T, *coreRig) {
		return func(_ *testing.T, r *coreRig) { mutate(r) }
	}
	row := func(mutate func(*watch.WindowState)) func(*testing.T, *coreRig) {
		return rig(func(r *coreRig) { r.fresh = snapshotOf(rowWith(mutate)) })
	}
	cases := map[string]func(*testing.T, *coreRig){
		"a wrong label":  issue(func(l *liveIssue) { l.Labels = []string{"In Review"} }),
		"Working":        issue(func(l *liveIssue) { l.Labels = append(l.Labels, "Working") }),
		"Manual":         issue(func(l *liveIssue) { l.Labels = append(l.Labels, "Manual") }),
		"reassigned":     issue(func(l *liveIssue) { l.Assignees = []string{"someone-else"} }),
		"a closed issue": issue(func(l *liveIssue) { l.State = issueStateClosed }),
		"a resume's label for an ordinary dispatch": issue(func(l *liveIssue) { l.Labels = []string{"Input Needed"} }),
		"an unreadable issue": func(t *testing.T, _ *coreRig) {
			freshIssue(t, func(*liveIssue) error { return errors.New("gh: boom") })
		},
		"not done":               row(func(w *watch.WindowState) { w.Status = "idle" }),
		"a reused address":       row(func(w *watch.WindowState) { w.HerdrTerminal = "t9" }),
		"ownedIncomplete":        rig(func(r *coreRig) { r.fresh.OwnedIncomplete = true }),
		"an unreadable snapshot": rig(func(r *coreRig) { r.freshErr = errors.New("dial: no daemon") }),
		"another Core instance":  rig(func(r *coreRig) { r.instance = "1:2@other" }),
		"a reused terminal":      rig(func(r *coreRig) { r.names[coreAddress] = "shell" }),
		"an unreachable Core":    rig(func(r *coreRig) { r.terminal = herdr.Unreachable }),
		"a working terminal":     rig(func(r *coreRig) { r.report = "working" }),
		"a blocked terminal":     rig(func(r *coreRig) { r.report = "blocked" }),
		"a kept shell": rig(func(r *coreRig) {
			r.pid, r.fresh = corePid+1, snapshotOf()
		}),
		"an unreadable record": func(t *testing.T, r *coreRig) {
			if err := os.WriteFile(filepath.Join(r.runs, strings.Repeat("a", 64)+".json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newCoreRig(t)
			handle := r.marked(coreRepo, coreAddress, coreLaunch)
			setup(t, r)
			log := r.pass(plannedDeps())
			if len(r.kills) != 0 {
				t.Errorf("kills = %v, want none", r.kills)
			}
			want := notFinishedReason
			if name == "not done" || name == "a working terminal" || name == "a blocked terminal" {
				want = resumedReason
			}
			r.assertHeld(log, fmt.Sprintf(want, handle))
			if !strings.Contains(log, heldLog) {
				t.Errorf("log lacks the failed condition:\n%s", log)
			}
		})
	}
}

func TestCoreClose_AHoldAppearingDuringTheCloseStopsTheLaunch(t *testing.T) {
	r := newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) {
		live := liveIssue{Labels: slices.Clone(tk.Labels), Assignees: tk.Assignees, State: issueStateOpen}
		if len(r.kills) > 0 {
			live.Labels = append(live.Labels, "Manual")
		}
		return live, nil
	})
	log := r.pass(plannedDeps())
	if len(r.kills) != 1 || len(*r.spawned) != 0 || len(r.mut.labelEdits) != 0 {
		t.Errorf("kills = %v, spawned = %v; want one stop and no launch\n%s", r.kills, *r.spawned, log)
	}
	if snap := r.snapshot(); len(snap.Entries) != 0 || len(snap.Handoffs) != 0 {
		t.Errorf("ledger = %+v; want no slot and no mark\n%s", snap, log)
	}
	if used, err := r.ledger.DailyUsed(time.Now()); err != nil || used != 0 {
		t.Errorf("daily quota used = %d, %v; want the unit returned", used, err)
	}
	if !strings.Contains(log, "dispatch: #42 pre-launch: ") {
		t.Errorf("log lacks the pre-launch skip:\n%s", log)
	}
}

func TestCoreClose_ARefusedAdmissionStopsNothing(t *testing.T) {
	r := newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	r.cfg = capacityConfig(t, 0, capRepo{name: coreRepo})
	log := r.pass(plannedDeps())
	if len(r.kills) != 0 || len(*r.spawned) != 0 {
		t.Errorf("kills = %v, spawned = %v, want none\n%s", r.kills, *r.spawned, log)
	}
}

func TestCoreClose_AStoppedRunNotProvenGoneHoldsWithItsOwnReason(t *testing.T) {
	r := newCoreRig(t)
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	r.killLeavesRun = true
	log := r.pass(plannedDeps())
	if len(r.kills) != 1 {
		t.Errorf("kills = %v, want one", r.kills)
	}
	r.assertHeld(log, fmt.Sprintf(notGoneReason, handle))
	if !strings.Contains(log, "not proven gone within") {
		t.Errorf("log lacks the last probe answer:\n%s", log)
	}
}

func TestCoreClose_AFailedKillHolds(t *testing.T) {
	r := newCoreRig(t)
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	r.killErr = errors.New("herdr-core: boom")
	log := r.pass(plannedDeps())
	r.assertHeld(log, fmt.Sprintf(notFinishedReason, handle))
	if !strings.Contains(log, "stop of the earlier worker's terminal did not complete") {
		t.Errorf("log lacks the failed stop:\n%s", log)
	}
}

func TestCoreClose_AStopCheckSlowerThanTheDeadlineKillsNothing(t *testing.T) {
	r := newCoreRig(t)
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	coreStopBudget, r.slowStopCheck = 20*time.Millisecond, 60*time.Millisecond
	log := r.pass(plannedDeps())
	if len(r.kills) != 0 {
		t.Errorf("kills = %v, want none after the deadline", r.kills)
	}
	r.assertHeld(log, fmt.Sprintf(notFinishedReason, handle))
}

func TestCoreClose_TheStopDeadlineCountsFromTheFreshSnapshotRead(t *testing.T) {
	r := newCoreRig(t)
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	coreStopBudget = 20 * time.Millisecond
	coreSnapshotFn = func() (*watch.StateSnapshot, error) {
		time.Sleep(60 * time.Millisecond)
		return r.fresh, nil
	}
	log := r.pass(plannedDeps())
	if len(r.kills) != 0 {
		t.Errorf("kills = %v, want none: the snapshot read used up the deadline", r.kills)
	}
	r.assertHeld(log, fmt.Sprintf(notFinishedReason, handle))
}

func TestCoreClose_AnAlreadyExitedRunLaunchesWithoutAStop(t *testing.T) {
	r := newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	r.terminal, r.processGone = herdr.Absent, true
	log := r.pass(plannedDeps())
	r.assertLaunched(0, log)
}

func TestCoreClose_AnotherRepositorysMarkWithTheSameNumberIsLeftAlone(t *testing.T) {
	r := newCoreRig(t)
	other := r.marked("o/other", "t8", strings.Repeat("b", 32))
	log := r.pass(plannedDeps())
	if len(r.kills) != 0 || !slices.Equal(*r.spawned, []string{"42"}) {
		t.Errorf("kills = %v, spawned = %v; want a launch and no stop\n%s", r.kills, *r.spawned, log)
	}
	if got := r.snapshot().Handoffs; len(got) != 1 || got[0].RunHandle != other {
		t.Errorf("marks = %+v, want the other repository's kept", got)
	}
}

func TestCoreClose_APersonsFinishedRunIsNeverStopped(t *testing.T) {
	r := newCoreRig(t)
	r.run(implementKey(coreRepo), coreAddress, coreLaunch)
	deps := plannedDeps()
	deps.Snapshot, deps.SnapshotReadAt = snapshotOf(doneRow()), time.Now().Add(time.Millisecond)
	log := r.pass(deps)
	r.assertLaunched(0, log)
}

func TestCoreClose_AFinishedBabysitWorkerIsNeverHandedOffOrStopped(t *testing.T) {
	r := newCoreRig(t)
	k := refinerun.Key{Repo: coreRepo, Issue: coreTicket, Workflow: refinerun.WorkflowCIRepair}
	handle := r.run(k, coreAddress, coreLaunch)
	d, err := r.ledger.Admit(capacity.Request{
		Kind: capacity.KindCIRepair, Repo: coreRepo, Ticket: coreTicket, Branch: "feature", Socket: capacity.CoreSocket,
		Window: k.TerminalName(), LaunchID: coreLaunch, Limits: capacity.Limits{Machine: 99},
	})
	if err != nil || !d.Admitted {
		t.Fatalf("Admit: %+v, %v", d, err)
	}
	if err := r.ledger.Confirm(d.Permit, capacity.Confirmation{Socket: capacity.CoreSocket, Window: k.TerminalName(), LaunchID: coreLaunch, RunHandle: handle}); err != nil {
		t.Fatal(err)
	}
	row := rowWith(func(w *watch.WindowState) {
		w.WindowName, w.Workflow, w.OwnedStatus = k.TerminalName(), refinerun.WorkflowCIRepair, "workflow complete"
	})
	r.fresh = snapshotOf(row)
	deps := plannedDeps()
	deps.Snapshot, deps.SnapshotReadAt = snapshotOf(row), time.Now().Add(time.Millisecond)
	log := r.pass(deps)
	if snap := r.snapshot(); len(r.kills) != 0 || len(snap.Handoffs) != 0 || len(snap.Entries) != 1 {
		t.Errorf("kills = %v, ledger = %+v; want the repair untouched\n%s", r.kills, snap, log)
	}
}

// -- mark drop ----------------------------------------------------------------

func TestCoreReconcile_AMarkIsDroppedOnlyForAGoneRun(t *testing.T) {
	removeRecords := func(t *testing.T, r *coreRig) {
		t.Helper()
		files, err := filepath.Glob(filepath.Join(r.runs, "*.json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("records = %v, %v; want one", files, err)
		}
		if err := os.Remove(files[0]); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		setup   func(t *testing.T, r *coreRig)
		dropped bool
		says    string // empty for a kept mark means a quiet pass
	}{
		{"exited", func(_ *testing.T, r *coreRig) { r.terminal, r.processGone = herdr.Absent, true }, true, ""},
		{"a live own record", func(*testing.T, *coreRig) {}, false, ""},
		{"a silent Core", func(_ *testing.T, r *coreRig) { r.terminal = herdr.Unreachable }, false, "keeps its mark"},
		{"no record and no terminal of the name", removeRecords, true, ""},
		{"no record but a terminal of the name", func(t *testing.T, r *coreRig) { removeRecords(t, r); r.byName = herdr.Present }, false, "herdr-core rm <address>"},
		{"no record and a silent Core", func(t *testing.T, r *coreRig) { removeRecords(t, r); r.byName = herdr.Unreachable }, false, implementKey(coreRepo).TerminalName()},
		{"no record, the name held by another launch's record", func(t *testing.T, r *coreRig) {
			removeRecords(t, r)
			r.run(implementKey(coreRepo), "t8", strings.Repeat("b", 32))
			r.byName = herdr.Present
		}, true, ""},
		{"an untrusted run store", func(t *testing.T, r *coreRig) {
			if err := os.Chmod(r.runs, 0o777); err != nil {
				t.Fatal(err)
			}
		}, false, "keeps its mark"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newCoreRig(t)
			r.marked(coreRepo, coreAddress, coreLaunch)
			tc.setup(t, r)
			var buf bytes.Buffer
			reconcileCapacity(&buf)
			if !strings.Contains(buf.String(), tc.says) || (!tc.dropped && tc.says == "" && buf.Len() != 0) {
				t.Errorf("log = %q, want %q", buf.String(), tc.says)
			}
			if got := r.snapshot().Handoffs; (len(got) == 0) != tc.dropped {
				t.Errorf("marks = %+v, want dropped = %v", got, tc.dropped)
			}
			if len(r.kills) != 0 {
				t.Errorf("kills = %v, a mark drop never stops a terminal", r.kills)
			}
		})
	}
}
