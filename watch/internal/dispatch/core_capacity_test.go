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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const (
	coreRepo     = "o/r"
	coreTicket   = 42
	coreAddress  = "t7"
	coreInstance = "777:8000@0123abcd-0123-4abc-8def-0123456789ab"
	coreStart    = "9000@0123abcd-0123-4abc-8def-0123456789ab"
	corePid      = 5150

	// coreContainer is the sandbox of a run placed in one.
	coreContainer = "claude-cenci-r-1a2b3c4d"

	notFinishedReason = "capacity held: the earlier worker's terminal is not proven finished; see the logged cause and check `cenci runs ls`: if it still lists the run as active and its terminal is not working, `cenci runs stop %s`"
	resumedReason     = "capacity held: the earlier worker resumed and is working, or does not report done; held until that run finishes; see `cenci runs ls`, and only to end it on purpose, `cenci runs stop %s`"
	notGoneReason     = "capacity held: the earlier worker's terminal was stopped but is not proven gone; check `cenci runs ls`: if it still lists the run as active, `cenci runs stop %s`, otherwise `cenci sandbox reap-orphans`"
	heldLog           = "dispatch: #42 held for the earlier worker's terminal: "
)

// coreRig is a host with one admission ledger and one run store. The fields are
// what the store's probes answer now. A stop ends only the terminal it names:
// each terminal has its own pid and each launch its own processes.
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

	// endpoint is the Core the next admitted entries name; empty names none. A
	// name probe pinned to it answers named, and one pinned elsewhere byName.
	endpoint string
	named    herdr.Result

	pidOffsets map[string]int  // terminal pid, as an offset from pid, by address
	stopped    map[string]bool // addresses a kill ended

	// container, when set, places the runs written next in a sandbox, whose
	// launch processes end only when launchKillErr lets the launch kill through.
	container     string
	launchKillErr error
	launchKills   []string
	launchDead    map[string]bool // launch IDs a launch kill ended

	fresh    *watch.StateSnapshot // what the close step reads
	freshErr error

	process func(pid int) (string, bool) // the store's launcher probe; nil: every launcher is dead
	skew    time.Duration                // how far the store's clock runs ahead
}

func newCoreRig(t *testing.T) *coreRig {
	t.Helper()
	ledger, _ := useLedger(t)
	r := &coreRig{
		t: t, ledger: ledger, runs: filepath.Join(t.TempDir(), "cenci", "refine-runs"),
		cfg: capacityConfig(t, 3, capRepo{name: coreRepo}), spawned: recordSpawns(t), mut: &fakeMutator{},
		names: map[string]string{}, terminal: herdr.Present, byName: herdr.Absent, pid: corePid, instance: coreInstance,
		fresh: snapshotOf(doneRow()), report: "done",
		pidOffsets: map[string]int{}, stopped: map[string]bool{}, launchDead: map[string]bool{},
	}
	terminalAt := func(address string) (herdr.Terminal, herdr.Result) {
		result := r.terminal
		if r.stopped[address] {
			result = herdr.Absent
		}
		return herdr.Terminal{Address: address, Name: r.names[address], CreatedMs: 1700000000000, Pid: r.pid + r.pidOffsets[address], State: "live", Status: r.report}, result
	}
	gone := func(pid int) bool {
		for address, offset := range r.pidOffsets {
			if r.pid+offset == pid && r.stopped[address] {
				return true
			}
		}
		return r.processGone
	}
	r.store = refinerun.New(r.runs, refinerun.Options{Seams: refinerun.Seams{
		Process: func(pid int) (string, bool) {
			if r.process != nil {
				return r.process(pid)
			}
			return "1000", false
		},
		Now:   func() time.Time { return time.Now().Add(r.skew) },
		Herdr: func(context.Context, string) herdr.Result { return r.byName },
		HerdrAt: func(_ context.Context, socket, _ string) herdr.Result {
			if r.endpoint != "" && socket == r.endpoint {
				return r.named
			}
			return r.byName
		},
		Terminal: func(_ context.Context, a string) (herdr.Terminal, herdr.Result) { return terminalAt(a) },
		TerminalAt: func(_ context.Context, _, a string) (herdr.Terminal, herdr.Result) {
			time.Sleep(r.slowStopCheck)
			return terminalAt(a)
		},
		Endpoint: func() string { return "/run/herdr-test/core.sock" },
		Kill: func(_ context.Context, _, address string) error {
			r.kills = append(r.kills, address)
			if r.killErr == nil && !r.killLeavesRun {
				r.stopped[address] = true
			}
			return r.killErr
		},
		HostProcess: func(pid int) refinerun.HostState {
			return refinerun.HostState{Start: coreStart, Instance: r.instance, Gone: gone(pid)}
		},
		LaunchEnv: func(pid int, _, _ string) (bool, bool) { return !gone(pid), gone(pid) },
		// The three sandbox seams, so a run placed in a container never reads a real
		// runtime, container or process.
		LaunchProcesses: func(_ context.Context, _, _, launchID string) ([]sandbox.ProcTarget, error) {
			if r.processGone || r.launchDead[launchID] {
				return nil, nil
			}
			return []sandbox.ProcTarget{{}}, nil
		},
		RunningContainers: func(context.Context, string) ([]string, error) { return []string{coreContainer}, nil },
		// A dead reservation finds no process on the host or in a sandbox, and
		// never reads the real process table or runtimes.
		HostLaunch: func(context.Context, string, string) refinerun.HostScan { return refinerun.HostClear },
		Runtimes:   func() []string { return nil },
		KillLaunch: func(_ context.Context, _, _, launchID string) error {
			r.launchKills = append(r.launchKills, launchID)
			if r.launchKillErr == nil {
				r.launchDead[launchID] = true
			}
			return r.launchKillErr
		},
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

func implementKey(repo string) refinerun.Key { return implementKeyOf(repo, coreTicket) }

func implementKeyOf(repo string, ticket int) refinerun.Key {
	return refinerun.Key{Repo: repo, Issue: ticket, Workflow: refinerun.WorkflowImplement}
}

// run writes the confirmed run record `cenci run` would and returns its handle.
func (r *coreRig) run(k refinerun.Key, address, launchID string) string {
	r.t.Helper()
	r.names[address] = k.TerminalName()
	if _, known := r.pidOffsets[address]; !known {
		r.pidOffsets[address] = len(r.pidOffsets)
	}
	placement := refinerun.Placement{Address: address}
	if r.container != "" {
		placement.Container, placement.Runtime = r.container, "docker"
	}
	res, err := r.store.Reserve(context.Background(), k, refinerun.Launch{
		LauncherPID: 4242, LauncherStart: "1000", Backend: refinerun.BackendHerdr, LaunchID: launchID, Name: k.TerminalName(),
	})
	if err != nil || res.State != refinerun.Fresh {
		r.t.Fatalf("Reserve = %v, %v", res.State, err)
	}
	if err := r.store.Confirm(k, launchID, res.Record.Generation, placement); err != nil {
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
	return r.workerFor(repo, coreTicket, kind, address, launchID)
}

func (r *coreRig) workerFor(repo string, ticket int, kind capacity.Kind, address, launchID string) (string, capacity.Permit) {
	r.t.Helper()
	handle := r.run(implementKeyOf(repo, ticket), address, launchID)
	name := implementKeyOf(repo, ticket).TerminalName()
	d, err := r.ledger.Admit(capacity.Request{
		Kind: kind, Repo: repo, Ticket: ticket, Socket: capacity.CoreSocket, Window: name, Dir: "/repo", LaunchID: launchID,
		CoreEndpoint: r.endpoint, Limits: capacity.Limits{Machine: 99},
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
	return r.markedFor(repo, coreTicket, address, launchID)
}

func (r *coreRig) markedFor(repo string, ticket int, address, launchID string) string {
	r.t.Helper()
	handle, permit := r.workerFor(repo, ticket, capacity.KindImplement, address, launchID)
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

func doneRowFor(ticket int, address string) watch.WindowState {
	return rowWith(func(w *watch.WindowState) {
		w.WindowName, w.HerdrTerminal = implementKeyOf(coreRepo, ticket).TerminalName(), address
	})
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

// A run of another launch than the reservation's proves nothing about it (#2122).
func TestCoreHandOff_AnotherLaunchIDKeepsTheSlot(t *testing.T) {
	r := newCoreRig(t)
	handle := r.run(implementKey(coreRepo), coreAddress, coreLaunch)
	name := implementKey(coreRepo).TerminalName()
	d, err := r.ledger.Admit(capacity.Request{
		Kind: capacity.KindImplement, Repo: coreRepo, Ticket: coreTicket, Socket: capacity.CoreSocket, Window: name,
		LaunchID: otherLaunch, Limits: capacity.Limits{Machine: 99},
	})
	if err != nil || !d.Admitted {
		t.Fatalf("Admit: %+v, %v", d, err)
	}
	if err := r.ledger.Confirm(d.Permit, capacity.Confirmation{Socket: capacity.CoreSocket, Window: name, LaunchID: otherLaunch, RunHandle: handle}); err != nil {
		t.Fatal(err)
	}

	log := r.release(snapshotOf(doneRow()), "Planned")

	if snap := r.snapshot(); len(snap.Entries) != 1 || len(snap.Handoffs) != 0 {
		t.Errorf("entries = %+v, marks = %+v; want the slot kept and no mark\n%s", snap.Entries, snap.Handoffs, log)
	}
	if !strings.Contains(log, "the run is not this reservation's launch") {
		t.Errorf("log lacks the mismatch:\n%s", log)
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

// The daemon shows no running session, so Decide passes the ticket, and the
// ledger refuses it: another launcher's live worker holds the one slot.
func TestCoreClose_ARefusedAdmissionStopsNothing(t *testing.T) {
	r := newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	r.cfg = capacityConfig(t, 1, capRepo{name: coreRepo})
	useLiveWindows(t, "7-implement")
	d, err := r.ledger.Admit(capacity.Request{
		Kind: capacity.KindImplement, Repo: "o/other", Ticket: 7, Socket: "/s/other", Window: "7-implement", Limits: capacity.Limits{Machine: 99},
	})
	if err != nil || !d.Admitted {
		t.Fatalf("Admit: %+v, %v", d, err)
	}
	if err := r.ledger.Confirm(d.Permit, capacity.Confirmation{Socket: "/s/other", Window: "7-implement"}); err != nil {
		t.Fatal(err)
	}
	asked := stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) { return echoIssue(tk, nil) })

	log := r.pass(plannedDeps())

	if !slices.Equal(*asked, []int{coreTicket}) {
		t.Errorf("issue reads = %v, want the one pre-launch read: Decide passed the ticket", *asked)
	}
	r.assertSoleSkip(log, coreTicket, capacity.ReasonMachineCap)
	if len(r.kills) != 0 || len(*r.spawned) != 0 {
		t.Errorf("kills = %v, spawned = %v, want none\n%s", r.kills, *r.spawned, log)
	}
	if snap := r.snapshot(); len(snap.Handoffs) != 1 || len(snap.Entries) != 1 {
		t.Errorf("ledger = %+v; want the mark and the other worker's slot kept", snap)
	}
}

// -- the re-check after a stop (#2122) ----------------------------------------

var otherLaunch = strings.Repeat("b", 32)

// coreDeps is plannedDeps over several tickets of coreRepo.
func coreDeps(numbers ...int) dispatchDeps {
	refs := make([]ticketRef, 0, len(numbers))
	for _, n := range numbers {
		refs = append(refs, ticketRef{repo: coreRepo, number: n})
	}
	return capacityDeps(refs...)
}

// issueAfterStop answers every issue read with the collected ticket, with mutate
// applied to the reads made once a terminal has been stopped.
func (r *coreRig) issueAfterStop(mutate func(Ticket, *liveIssue) error) {
	r.t.Helper()
	stubPrelaunchIssue(r.t, func(tk Ticket) (liveIssue, error) {
		live, err := echoIssue(tk, nil)
		if err == nil && len(r.kills) > 0 {
			err = mutate(tk, &live)
		}
		return live, err
	})
}

// addManual holds the numbered tickets with Manual.
func addManual(numbers ...int) func(Ticket, *liveIssue) error {
	return func(tk Ticket, l *liveIssue) error {
		if slices.Contains(numbers, tk.Number) {
			l.Labels = append(l.Labels, "Manual")
		}
		return nil
	}
}

// assertSoleSkip: the ticket's one decision line is a skip with reason.
func (r *coreRig) assertSoleSkip(log string, number int, reason string) {
	r.t.Helper()
	want := skipLine(coreRepo, number, reason)
	if lines := logLinesWith(log, fmt.Sprintf("%s#%d ", coreRepo, number)); len(lines) != 1 || lines[0] != want {
		r.t.Errorf("decision lines of #%d = %q, want exactly [%q]\n%s", number, lines, want, log)
	}
}

// assertOnlyLaunched: exactly these tickets spawned and hold a slot and a quota
// unit, and no other ticket got a label edit.
func (r *coreRig) assertOnlyLaunched(log string, numbers ...int) {
	r.t.Helper()
	want := make([]string, 0, len(numbers))
	for _, n := range numbers {
		want = append(want, fmt.Sprintf("%d", n))
	}
	if got := slices.Sorted(slices.Values(*r.spawned)); !slices.Equal(got, want) {
		r.t.Errorf("spawned = %v, want %v\n%s", got, want, log)
	}
	var held []int
	for _, e := range r.snapshot().Entries {
		held = append(held, e.Ticket)
	}
	slices.Sort(held)
	if !slices.Equal(held, numbers) {
		r.t.Errorf("slots held by %v, want %v\n%s", held, numbers, log)
	}
	if used, err := r.ledger.DailyUsed(time.Now()); err != nil || used != len(numbers) {
		r.t.Errorf("daily quota used = %d, %v; want %d", used, err, len(numbers))
	}
	for _, edit := range r.mut.labelEdits {
		if !slices.Contains(numbers, edit.number) {
			r.t.Errorf("label edit %+v of a ticket that did not launch", edit)
		}
	}
}

// 40 and 41 are admitted before the closing ticket 42, 43 and 44 after it.
func TestCoreClose_ATicketThatChangedDuringTheCloseIsSkipped(t *testing.T) {
	r := newCoreRig(t)
	r.cfg = capacityConfig(t, 5, capRepo{name: coreRepo})
	r.marked(coreRepo, coreAddress, coreLaunch)
	r.issueAfterStop(addManual(41, 43))

	log := r.pass(coreDeps(40, 41, 42, 43, 44))

	if len(r.kills) != 1 {
		t.Errorf("kills = %v, want one\n%s", r.kills, log)
	}
	r.assertOnlyLaunched(log, 40, 42, 44)
	r.assertSoleSkip(log, 41, `pre-launch: default hold: label "Manual"`)
	r.assertSoleSkip(log, 43, `pre-launch: default hold: label "Manual"`)
}

func TestCoreClose_APassWithNoStopReadsEachIssueOnce(t *testing.T) {
	cases := map[string]func(*coreRig){
		"no mark": func(*coreRig) {},
		"an already exited run": func(r *coreRig) {
			r.marked(coreRepo, coreAddress, coreLaunch)
			r.terminal, r.processGone = herdr.Absent, true
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newCoreRig(t)
			setup(r)
			asked := stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) { return echoIssue(tk, nil) })

			log := r.pass(coreDeps(41, 42, 43))

			if got := slices.Sorted(slices.Values(*asked)); !slices.Equal(got, []int{41, 42, 43}) {
				t.Errorf("issue reads = %v, want each ticket once\n%s", got, log)
			}
			if len(r.kills) != 0 {
				t.Errorf("kills = %v, want none", r.kills)
			}
			r.assertOnlyLaunched(log, 41, 42, 43)
		})
	}
}

// Each ticket is read before admission, each closing ticket once more before its
// own stop, and every held ticket exactly once after the last admission, when
// both terminals are stopped and all five slots are reserved.
func TestCoreClose_TwoClosesReReadEveryHeldTicketOnceAfterTheLastAdmission(t *testing.T) {
	r := newCoreRig(t)
	r.cfg = capacityConfig(t, 5, capRepo{name: coreRepo})
	r.markedFor(coreRepo, 41, coreAddress, coreLaunch)
	r.markedFor(coreRepo, 43, "t8", otherLaunch)
	r.fresh = snapshotOf(doneRowFor(41, coreAddress), doneRowFor(43, "t8"))
	reads := map[int]int{}
	var last []int
	stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) {
		reads[tk.Number]++
		if len(r.kills) == 2 {
			if n := len(r.snapshot().Entries); n != 5 {
				t.Errorf("#%d was re-read with %d slots reserved, want all 5", tk.Number, n)
			}
			last = append(last, tk.Number)
		}
		return echoIssue(tk, nil)
	})

	log := r.pass(coreDeps(40, 41, 42, 43, 44))

	if got := slices.Sorted(slices.Values(r.kills)); !slices.Equal(got, []string{coreAddress, "t8"}) {
		t.Errorf("kills = %v, want both terminals\n%s", got, log)
	}
	if got := slices.Sorted(slices.Values(last)); !slices.Equal(got, []int{40, 41, 42, 43, 44}) {
		t.Errorf("reads after both stops = %v, want each held ticket once\n%s", got, log)
	}
	if want := map[int]int{40: 2, 41: 3, 42: 2, 43: 3, 44: 2}; !maps.Equal(reads, want) {
		t.Errorf("issue reads = %v, want %v", reads, want)
	}
	r.assertOnlyLaunched(log, 40, 41, 42, 43, 44)
}

// The terminal was killed and its sandbox launch kill failed: the stop's outcome
// is unknown, but it was attempted, so the other tickets are checked again.
func TestCoreClose_AFailedLaunchKillHoldsAndStillReChecksTheOthers(t *testing.T) {
	r := newCoreRig(t)
	r.container, r.launchKillErr = coreContainer, errors.New("docker: boom")
	handle := r.marked(coreRepo, coreAddress, coreLaunch)
	r.issueAfterStop(addManual(41))

	log := r.pass(coreDeps(41, 42, 43))

	if len(r.kills) != 1 || !slices.Equal(r.launchKills, []string{coreLaunch}) {
		t.Errorf("kills = %v, launch kills = %v; want one of each\n%s", r.kills, r.launchKills, log)
	}
	r.assertSoleSkip(log, 41, `pre-launch: default hold: label "Manual"`)
	r.assertSoleSkip(log, coreTicket, fmt.Sprintf(notFinishedReason, handle))
	r.assertOnlyLaunched(log, 43)
	if got := r.snapshot().Handoffs; len(got) != 1 || got[0].RunHandle != handle {
		t.Errorf("marks = %+v, want the held ticket's kept", got)
	}
}

func TestCoreClose_AFailedReCheckSkipsOnlyThatTicket(t *testing.T) {
	cases := map[string]struct {
		reason string
		setup  func(t *testing.T, r *coreRig)
	}{
		"the issue re-read fails": {"pre-launch: issue re-read failed", func(_ *testing.T, r *coreRig) {
			r.issueAfterStop(func(tk Ticket, _ *liveIssue) error {
				if tk.Number == 41 {
					return errors.New("gh: boom")
				}
				return nil
			})
		}},
		"the plan changes": {"pre-launch: plan changed", func(t *testing.T, r *coreRig) {
			stubPrelaunchPlan(t, func(p Plan) (string, error) {
				if p.TicketID == 41 && len(r.kills) > 0 {
					return changedPlanFingerprint, nil
				}
				return p.Sha256, nil
			})
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newCoreRig(t)
			r.marked(coreRepo, coreAddress, coreLaunch)
			tc.setup(t, r)

			log := r.pass(coreDeps(41, 42, 43))

			r.assertSoleSkip(log, 41, tc.reason)
			r.assertOnlyLaunched(log, 42, 43)
		})
	}
}

// A planning or resume worker runs under the implement terminal name, so it is
// handed off and stopped like an implement one.
func TestCoreClose_APlanOrResumeWorkerIsHandedOffAndStopped(t *testing.T) {
	for _, kind := range []capacity.Kind{capacity.KindPlan, capacity.KindResume} {
		t.Run(string(kind), func(t *testing.T) {
			r := newCoreRig(t)
			r.worker(coreRepo, kind, coreAddress, coreLaunch)
			deps := plannedDeps()
			deps.Snapshot, deps.SnapshotReadAt = snapshotOf(doneRow()), time.Now().Add(time.Millisecond)
			log := r.pass(deps)
			r.assertLaunched(1, log)
		})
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

// removeRecords drops the one run record, so its mark has none.
func removeRecords(t *testing.T, r *coreRig) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(r.runs, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("records = %v, %v; want one", files, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
}

// #2130: a mark with no run record is judged by the Core it names, not by the
// reader's own, and no log line holds that endpoint. The recovery line of a kept
// mark says which Core to ask only when the mark names one.
func TestCoreReconcile_AMarkWithNoRecordIsJudgedByTheCoreItNames(t *testing.T) {
	const onLaunchCore = "against the Core the run was launched on (set HC_SOCKET to it first; the path is the coreEndpoint field in ledger.json)"
	r := newCoreRig(t)
	r.endpoint = "/run/herdr-test/core-a.sock"
	r.marked(coreRepo, coreAddress, coreLaunch)
	removeRecords(t, r)
	reconcile := func(named, own herdr.Result) string {
		r.named, r.byName = named, own
		var buf bytes.Buffer
		reconcileCapacity(&buf)
		if strings.Contains(buf.String(), r.endpoint) {
			t.Errorf("log holds the endpoint:\n%s", buf.String())
		}
		return buf.String()
	}

	log := reconcile(herdr.Present, herdr.Absent)
	if got := r.snapshot().Handoffs; len(got) != 1 || !strings.Contains(log, "keeps its mark") {
		t.Fatalf("marks = %+v, want the mark kept while its Core has the terminal\n%s", got, log)
	}
	if !strings.Contains(log, onLaunchCore) {
		t.Errorf("log = %q, want the recovery line to say %q", log, onLaunchCore)
	}

	log = reconcile(herdr.Absent, herdr.Present)
	if got := r.snapshot().Handoffs; len(got) != 0 || !strings.Contains(log, "dropped the handoff mark") {
		t.Errorf("marks = %+v, want the mark dropped once its Core says absent\n%s", got, log)
	}

	r = newCoreRig(t)
	r.marked(coreRepo, coreAddress, coreLaunch)
	removeRecords(t, r)
	r.byName = herdr.Present
	var buf bytes.Buffer
	reconcileCapacity(&buf)
	if log := buf.String(); !strings.Contains(log, "herdr-core rm <address>") || strings.Contains(log, "HC_SOCKET") {
		t.Errorf("log = %q, want the recovery line with no Core named", log)
	}
}

func TestCoreReconcile_AMarkIsDroppedOnlyForAGoneRun(t *testing.T) {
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
