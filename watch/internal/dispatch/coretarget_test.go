package dispatch

// #2140: dispatch starts a worker on Herdr Core under the slot and quota unit it
// reserved, and settles both for every launch result. These tests run the real
// run.RunResult, ledger and run store over a fake `herdr-core` on a restricted
// PATH.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

const (
	coreReceipt = `printf '{"address":"t9"}'`

	recoveryLine = "dispatch: #42 the Herdr Core launch result is unknown, so its slot is kept. Cause: %s. Find the terminal %q by name in `herdr-core ls`; once it has finished, run `herdr-core rm <address>`; then restart the process that launched it (`cenci daemon restart` for the daemon). If no terminal is listed, first check that no process of the run is alive, then restart."
)

// launchRig is a coreRig whose launches are real: run.RunResult over a fake
// `herdr-core` that appends its argv to calls.
type launchRig struct {
	*coreRig
	calls     string
	runConfig string // a host launch's run config
	launches  []run.Opts
}

func newLaunchRig(t *testing.T, body string) *launchRig {
	t.Helper()
	r := &launchRig{coreRig: newCoreRig(t), calls: filepath.Join(t.TempDir(), "calls")}
	r.process = capacity.ProbeProcess

	bin := t.TempDir()
	r.script(bin, "herdr-core", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+r.calls+"\n"+body+"\n")
	r.script(bin, "claude", "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", bin)
	r.runConfig = filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(r.runConfig, []byte(`{"sandbox":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	prevSwitch, prevRun, prevStore := coreDispatch, coreRunFn, coreStoreFn
	coreDispatch = true
	coreStoreFn = func() run.RunStore { return r.store }
	coreRunFn = func(o run.Opts, c run.Controller) (run.RemoteResult, error) {
		r.launches = append(r.launches, o)
		o.ConfigPath, o.EnsureDaemon = r.runConfig, func() {}
		return run.RunResult(o, c)
	}
	t.Cleanup(func() { coreDispatch, coreRunFn, coreStoreFn = prevSwitch, prevRun, prevStore })
	return r
}

func (r *launchRig) script(dir, name, body string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		r.t.Fatal(err)
	}
}

// tryPass is pass that returns the pass's error.
func (r *launchRig) tryPass(cfg Config, deps dispatchDeps) (string, error) {
	r.t.Helper()
	var buf bytes.Buffer
	_, err := applyDispatch(cfg, deps, fakeController{}, r.mut, false, &buf)
	return buf.String(), err
}

// unknownPass runs one quota pass that must end in an unknown launch.
func (r *launchRig) unknownPass(deps dispatchDeps) string {
	r.t.Helper()
	log, err := r.tryPass(withQuota(r.cfg), deps)
	if !errors.Is(err, errCoreLaunchUnknown) || !isLoopContinuable(err) {
		r.t.Fatalf("pass error = %v, want the continuable unknown-launch error\n%s", err, log)
	}
	return log
}

// records are the run records the store holds.
func (r *launchRig) records() []refinerun.Entry {
	r.t.Helper()
	entries, err := r.store.List(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return entries
}

func (r *launchRig) coreCalls() string {
	r.t.Helper()
	data, err := os.ReadFile(r.calls)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	return string(data)
}

func (r *launchRig) used() int {
	r.t.Helper()
	return quotaUsed(r.t, r.ledger, time.Now())
}

// assertKept is the state an unknown launch leaves: the entry confirmed with no
// handle, its unit charged and the run record still reserved.
func (r *launchRig) assertKept(log string) {
	r.t.Helper()
	entries := r.snapshot().Entries
	if len(entries) != 1 || entries[0].State != capacity.StateConfirmed || !entries[0].Core() || entries[0].RunHandle != "" || entries[0].UnitDay == "" {
		r.t.Fatalf("ledger = %+v, want one confirmed Core entry with a unit and no handle\n%s", entries, log)
	}
	if used := r.used(); used != 1 {
		r.t.Errorf("daily quota used = %d, want 1", used)
	}
	records := r.records()
	if len(records) != 1 || records[0].Result.Record.Status != refinerun.StatusReserved {
		r.t.Errorf("run records = %+v, want one still reserved", records)
	}
}

// assertCause checks the unknown-launch log line: its fixed cause, the recovery,
// and no store path.
func (r *launchRig) assertCause(log, cause string) {
	r.t.Helper()
	want := fmt.Sprintf(recoveryLine, cause, implementKey(coreRepo).TerminalName())
	if !hasLine(log, want) {
		r.t.Errorf("log has no line %q:\n%s", want, log)
	}
	if strings.Contains(log, r.runs) {
		r.t.Errorf("log holds the run store path:\n%s", log)
	}
}

// assertReturned is the state a launch that spawned nothing leaves.
func (r *launchRig) assertReturned(log, reason string, records int) {
	r.t.Helper()
	if entries := r.snapshot().Entries; len(entries) != 0 {
		r.t.Errorf("ledger = %+v, want the slot returned\n%s", entries, log)
	}
	if used := r.used(); used != 0 {
		r.t.Errorf("daily quota used = %d, want the unit returned", used)
	}
	if got := r.records(); len(got) != records {
		r.t.Errorf("run records = %+v, want %d", got, records)
	}
	if want := "dispatch: #42 not launched on Herdr Core: " + reason + "; its slot is returned"; !hasLine(log, want) {
		r.t.Errorf("log has no line %q:\n%s", want, log)
	}
}

// assertEdits checks every label edit the passes made, in order.
func (r *launchRig) assertEdits(want ...labelEdit) {
	r.t.Helper()
	equal := func(a, b labelEdit) bool {
		return a.repo == b.repo && a.number == b.number && slices.Equal(a.add, b.add) && slices.Equal(a.remove, b.remove)
	}
	if !slices.EqualFunc(r.mut.labelEdits, want, equal) {
		r.t.Errorf("label edits = %+v, want %+v", r.mut.labelEdits, want)
	}
}

// assertResume checks the label edits of a resume pass: the claim, and the
// rollback when rolledBack.
func (r *launchRig) assertResume(rolledBack bool) {
	r.t.Helper()
	want := []labelEdit{{repo: coreRepo, number: coreTicket, add: []string{labelWorking}, remove: []string{labelInputNeeded}}}
	if rolledBack {
		want = append(want, labelEdit{repo: coreRepo, number: coreTicket, add: []string{labelInputNeeded}, remove: []string{labelWorking}})
	}
	r.assertEdits(want...)
}

func TestCoreLaunch_PassLaunchesOnCoreAndClaimsWorking(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	t.Setenv("HC_TERMINAL_ID", "t1")
	// A missing socket whose path is not clean: both sides store it cleaned.
	t.Setenv("HC_SOCKET", "/nonexistent-cenci-test/x/..//core.sock")

	log, err := r.tryPass(withQuota(r.cfg), plannedDeps())

	if err != nil {
		t.Fatalf("applyDispatch: %v\n%s", err, log)
	}
	if len(r.launches) != 1 {
		t.Fatalf("Core launches = %d, want one (tmux launches %v)\n%s", len(r.launches), *r.spawned, log)
	}
	o := r.launches[0]
	if o.Backend != "herdr" || o.Repo != coreRepo || o.Reservation == "" || !o.Unattended {
		t.Errorf("launch options = backend %q, repo %q, reservation %q, unattended %v", o.Backend, o.Repo, o.Reservation, o.Unattended)
	}
	entries, records := r.snapshot().Entries, r.records()
	if len(entries) != 1 || len(records) != 1 {
		t.Fatalf("ledger = %+v, records = %+v, want one of each\n%s", entries, records, log)
	}
	e, rec := entries[0], records[0]
	if e.State != capacity.StateConfirmed || e.HolderID != o.Reservation || e.Window != implementKey(coreRepo).TerminalName() ||
		e.LaunchID == "" || e.LaunchID != rec.Result.Record.LaunchID || e.RunHandle != rec.Handle || len(e.RunHandle) != 16 || e.UnitDay == "" {
		t.Errorf("entry = %+v, want it confirmed with the scoped name, the launch ID %q and the handle %q", e, rec.Result.Record.LaunchID, rec.Handle)
	}
	// #2130: the entry names the Core of its launch's run record.
	if want := "/nonexistent-cenci-test/core.sock"; e.CoreEndpoint != want || rec.Result.Record.Socket != want {
		t.Errorf("entry coreEndpoint = %q, record socket = %q; want both %q", e.CoreEndpoint, rec.Result.Record.Socket, want)
	}
	if calls := r.coreCalls(); strings.Count(calls, "\n") != 1 || !strings.Contains(calls, "run --bg") {
		t.Errorf("herdr-core calls = %q, want the one launch and no app-space read", calls)
	}
	if len(*r.spawned) != 0 {
		t.Errorf("tmux launches = %v, want none", *r.spawned)
	}
	r.assertEdits(labelEdit{repo: coreRepo, number: coreTicket, add: []string{labelWorking}})
}

// #2130: an endpoint that does not resolve is not guessed.
func TestCoreLaunch_AnUnresolvedEndpointIsAdmittedWithNone(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	t.Setenv("HC_SOCKET", "relative/core.sock")

	log, err := r.tryPass(withQuota(r.cfg), plannedDeps())

	if err != nil {
		t.Fatalf("applyDispatch: %v\n%s", err, log)
	}
	entries := r.snapshot().Entries
	if len(r.launches) != 1 || len(entries) != 1 || entries[0].State != capacity.StateConfirmed || entries[0].CoreEndpoint != "" {
		t.Errorf("launches = %d, entries = %+v; want one confirmed entry that names no Core\n%s", len(r.launches), entries, log)
	}
}

// launchOne admits and launches one decision directly, so every ledger kind is
// covered without each one's pickup gates.
func (r *launchRig) launchOne(d Decision) (coreOutcome, string) {
	r.t.Helper()
	var buf bytes.Buffer
	a := newAdmitter(r.cfg, plannedDeps(), localmode.Index{}, map[string]string{}, map[string]string{}, &buf)
	permit, reason := a.admit(d)
	if permit == nil {
		r.t.Fatalf("admit: %s", reason)
	}
	got := a.launchCore(run.Opts{Workflow: "implement", Ticket: "42", Agent: "claude", Unattended: true}, d, permit, fakeController{})
	return got, buf.String()
}

func TestCoreLaunch_EveryLedgerKindConfirmsWithItsHandle(t *testing.T) {
	ticket := Ticket{Repo: coreRepo, Number: coreTicket}
	for _, tc := range []struct {
		kind capacity.Kind
		d    Decision
	}{
		{capacity.KindImplement, Decision{Ticket: ticket}},
		{capacity.KindPlan, Decision{Ticket: ticket, Planning: true}},
		{capacity.KindReplan, Decision{Ticket: ticket, Planning: true, Replan: true}},
		{capacity.KindResume, Decision{Ticket: ticket, Resume: true}},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := newLaunchRig(t, coreReceipt)
			// A later step of the launch failing does not undo a confirmed run.
			launch := coreRunFn
			coreRunFn = func(o run.Opts, c run.Controller) (run.RemoteResult, error) {
				res, err := launch(o, c)
				return res, errors.Join(err, errors.New("a later step"))
			}

			got, log := r.launchOne(tc.d)

			entries, records := r.snapshot().Entries, r.records()
			if got != coreStarted || len(entries) != 1 || len(records) != 1 {
				t.Fatalf("outcome %v, ledger %+v, records %+v\n%s", got, entries, records, log)
			}
			e := entries[0]
			if e.Kind != tc.kind || e.State != capacity.StateConfirmed || e.RunHandle != records[0].Handle || e.LaunchID != records[0].Result.Record.LaunchID {
				t.Errorf("entry = %+v, want kind %s confirmed with handle %q", e, tc.kind, records[0].Handle)
			}
		})
	}
}

// run reads an empty reservation as none, so a launch with no holder ID would be
// accounted to no ledger entry: dispatch refuses it itself.
func TestCoreLaunch_EmptyHolderIDLaunchesNothing(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	var buf bytes.Buffer
	a := newAdmitter(r.cfg, plannedDeps(), localmode.Index{}, map[string]string{}, map[string]string{}, &buf)

	got := a.launchCore(run.Opts{Workflow: "implement", Ticket: "42", Agent: "claude"},
		Decision{Ticket: Ticket{Repo: coreRepo, Number: coreTicket}}, &capacity.Permit{}, fakeController{})

	if got != coreReturned || len(r.launches) != 0 || r.coreCalls() != "" {
		t.Errorf("outcome %v, %d launches, calls %q; want none\n%s", got, len(r.launches), r.coreCalls(), buf.String())
	}
}

// A nil error with an untracked result means something launched that no record
// describes, so the slot is kept.
func TestCoreLaunch_UntrackedResultKeepsSlot(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	coreRunFn = func(run.Opts, run.Controller) (run.RemoteResult, error) { return run.RemoteResult{}, nil }

	log := r.unknownPass(plannedDeps())

	entries := r.snapshot().Entries
	if len(entries) != 1 || entries[0].State != capacity.StateConfirmed || entries[0].RunHandle != "" || r.used() != 1 {
		t.Errorf("ledger = %+v, used %d, want the slot and unit kept\n%s", entries, r.used(), log)
	}
	r.assertCause(log, "the launch receipt was invalid or unrecognized")
}

// An untracked launch has no mark yet. When writing it fails, the entry cannot be
// confirmed, and a later pass must not settle it as never launched.
func TestCoreLaunch_UntrackedResultWithFailedMarkKeepsReservation(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	setLedgerSeam(t, func() capacityLedger { return failingMarkLedger{r.ledger} })
	coreRunFn = func(o run.Opts, _ run.Controller) (run.RemoteResult, error) {
		r.launches = append(r.launches, o)
		return run.RemoteResult{}, nil
	}

	log := r.unknownPass(plannedDeps())
	next := r.pass(plannedDeps())

	entries := r.snapshot().Entries
	if len(entries) != 1 || entries[0].State != capacity.StateReserved || r.used() != 1 {
		t.Errorf("ledger = %+v, used %d, want the slot and unit kept\n%s%s", entries, r.used(), log, next)
	}
	assertSkipped(t, next, coreRepo, coreTicket, capacity.ReasonWorkerReserved)
	if len(r.launches) != 1 {
		t.Errorf("launches = %d, want one", len(r.launches))
	}
}

func TestCoreLaunch_TimedOutLaunchIsKeptAndNotRepeated(t *testing.T) {
	t.Cleanup(run.SetHerdrLaunchTimeoutForTest(300 * time.Millisecond))
	r := newLaunchRig(t, "exec /bin/sleep 10")

	log := r.unknownPass(plannedDeps())

	r.assertKept(log)
	r.assertCause(log, "herdr-core timed out or was ended by a signal")
	for _, secret := range []string{r.runs, r.records()[0].Result.Record.LaunchID, r.launches[0].Reservation} {
		if strings.Contains(log, secret) {
			t.Errorf("log holds %q:\n%s", secret, log)
		}
	}

	next := r.pass(plannedDeps())

	assertSkipped(t, next, coreRepo, coreTicket, capacity.ReasonWorkerReserved)
	if len(r.launches) != 1 {
		t.Errorf("launches = %d, want the one unknown launch", len(r.launches))
	}
	r.assertKept(next)
}

// failingMarkLedger fails every launch mark.
type failingMarkLedger struct{ *capacity.Ledger }

func (failingMarkLedger) MarkLaunch(capacity.Permit) error { return errors.New("mark refused") }

func TestCoreLaunch_FailedMarkStartsNothing(t *testing.T) {
	for name, quota := range map[string]bool{"quota on": true, "quota off": false} {
		t.Run(name, func(t *testing.T) {
			r := newLaunchRig(t, coreReceipt)
			setLedgerSeam(t, func() capacityLedger { return failingMarkLedger{r.ledger} })
			cfg := r.cfg
			if quota {
				cfg = withQuota(cfg)
			}

			log, err := r.tryPass(cfg, resumeDispatchDeps(capacityNow))

			if err != nil {
				t.Fatalf("applyDispatch: %v, want no pass error\n%s", err, log)
			}
			if calls := r.coreCalls(); calls != "" {
				t.Errorf("herdr-core calls = %q, want none", calls)
			}
			r.assertReturned(log, "the launch mark could not be written", 0)
			r.assertResume(true)
		})
	}
}

// releasingLedger takes the entry away once its launch is marked, so the launch
// finds its reservation gone and refuses before it starts anything.
type releasingLedger struct{ *capacity.Ledger }

func (l releasingLedger) MarkLaunch(p capacity.Permit) error {
	return errors.Join(l.Ledger.MarkLaunch(p), l.Release(p))
}

func TestCoreLaunch_NothingSpawnedReturnsSlotAndResumeClaim(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		records      int
		arrange      func(r *launchRig)
	}{
		{"another run of the ticket", "another run of this ticket is already active", 1, func(r *launchRig) {
			r.run(implementKey(coreRepo), coreAddress, strings.Repeat("a", 32))
		}},
		{"herdr-core cannot start", "herdr-core could not be started", 0, func(r *launchRig) {
			dir := r.t.TempDir()
			r.script(dir, "herdr-core", "#!/nonexistent/interpreter\n")
			r.script(dir, "claude", "#!/bin/sh\nexit 0\n")
			r.t.Setenv("PATH", dir)
		}},
		{"herdr-core missing", "herdr-core is not on PATH", 0, func(r *launchRig) {
			dir := r.t.TempDir()
			r.script(dir, "claude", "#!/bin/sh\nexit 0\n")
			r.t.Setenv("PATH", dir)
		}},
		{"the agent is missing", "the launch failed before herdr-core was started", 0, func(r *launchRig) {
			dir := r.t.TempDir()
			r.script(dir, "herdr-core", "#!/bin/sh\nexit 0\n")
			r.t.Setenv("PATH", dir)
		}},
		{"the reservation was taken away before the spawn", "the capacity reservation given to this launch is not this run's open Herdr Core reservation", 0, func(r *launchRig) {
			setLedgerSeam(r.t, func() capacityLedger { return releasingLedger{r.ledger} })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLaunchRig(t, coreReceipt)
			tc.arrange(r)

			log, err := r.tryPass(withQuota(r.cfg), resumeDispatchDeps(capacityNow))

			if err != nil {
				t.Fatalf("applyDispatch: %v, want no pass error\n%s", err, log)
			}
			if calls := r.coreCalls(); strings.Contains(calls, "run --bg") {
				t.Errorf("herdr-core calls = %q, want no launch", calls)
			}
			r.assertReturned(log, tc.reason, tc.records)
			r.assertResume(true)
		})
	}
}

// refusingConfirm refuses every confirm, as a replaced reservation does.
type refusingConfirm struct{ run.RunStore }

func (refusingConfirm) Confirm(refinerun.Key, string, string, refinerun.Placement) error {
	return refinerun.ErrNotOwned
}

func TestCoreLaunch_RefusedConfirmKeepsSlot(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	coreStoreFn = func() run.RunStore { return refusingConfirm{r.store} }

	log := r.unknownPass(plannedDeps())

	r.assertKept(log)
	r.assertCause(log, "this run's reservation was no longer held when its launch was confirmed")
	if len(r.mut.labelEdits) != 0 {
		t.Errorf("label edits = %+v, want no claim", r.mut.labelEdits)
	}
}

// failingConfirm fails every confirm, as an unwritable store does.
type failingConfirm struct{ run.RunStore }

func (failingConfirm) Confirm(refinerun.Key, string, string, refinerun.Placement) error {
	return refinerun.ErrIO
}

func TestCoreLaunch_UnconfirmedRunRecordKeepsSlot(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	coreStoreFn = func() run.RunStore { return failingConfirm{r.store} }

	log := r.unknownPass(plannedDeps())

	r.assertKept(log)
	r.assertCause(log, "the run record could not be confirmed")
}

func TestCoreLaunch_UnknownResumeKeepsWorking(t *testing.T) {
	r := newLaunchRig(t, `printf 'not a receipt'`)

	log := r.unknownPass(resumeDispatchDeps(capacityNow))

	r.assertKept(log)
	r.assertResume(false)
	r.assertCause(log, "the launch receipt was invalid or unrecognized")
}

// A non-zero herdr-core exit does not prove that nothing runs: Core's programs
// survive a killed server (TestHerdrCoreOnlyServerKilledLeavesTheProgramRunning).
func TestCoreLaunch_ServerKilledMidLaunchKeepsSlotAndRecord(t *testing.T) {
	for name, tc := range map[string]struct{ body, cause string }{
		"non-zero exit": {"exit 1", "herdr-core exited with status 1"},
		// The launch's own name probe then reports a live terminal, and the error
		// no longer carries the status.
		"non-zero exit, name listed": {`if [ "$1" = get ]; then printf '{"address":"t1"}'; exit 0; fi
exit 1`, "herdr-core exited with a non-zero status"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLaunchRig(t, tc.body)

			log := r.unknownPass(resumeDispatchDeps(capacityNow))

			r.assertKept(log)
			r.assertResume(false)
			r.assertCause(log, tc.cause)

			// Past the launch grace, with Core reporting the name absent.
			r.skew, r.byName = 2*refinerun.CoreLaunchGrace, herdr.Absent
			next := r.pass(plannedDeps())

			assertSkipped(t, next, coreRepo, coreTicket, capacity.ReasonWorkerReserved)
			if len(r.launches) != 1 {
				t.Errorf("launches = %d, want one", len(r.launches))
			}
			r.assertKept(next)
		})
	}
}

func TestCoreLaunch_DaemonRestartDoesNotLaunchTwice(t *testing.T) {
	r := newLaunchRig(t, "exit 1")
	r.assertKept(r.unknownPass(plannedDeps()))

	// The launching process is gone, Core still lists the terminal and the launch
	// grace is over.
	r.process = func(int) (string, bool) { return "", false }
	r.byName, r.skew = herdr.Present, 2*refinerun.CoreLaunchGrace
	next := r.pass(plannedDeps())

	assertSkipped(t, next, coreRepo, coreTicket, capacity.ReasonWorkerReserved)
	if len(r.launches) != 1 {
		t.Errorf("launches = %d, want one", len(r.launches))
	}
	r.assertKept(next)
}

// failingConfirmLedger fails every ledger confirmation.
type failingConfirmLedger struct{ *capacity.Ledger }

func (failingConfirmLedger) Confirm(capacity.Permit, capacity.Confirmation) error {
	return errors.New("confirm refused")
}

func TestCoreLaunch_FailedLedgerConfirmStaysReservedAndIsNotRepeated(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	setLedgerSeam(t, func() capacityLedger { return failingConfirmLedger{r.ledger} })

	log, err := r.tryPass(withQuota(r.cfg), plannedDeps())
	if err != nil {
		t.Fatalf("applyDispatch: %v\n%s", err, log)
	}
	next := r.pass(plannedDeps())

	entries := r.snapshot().Entries
	if len(entries) != 1 || entries[0].State != capacity.StateReserved || r.used() != 1 {
		t.Errorf("ledger = %+v, used %d, want the entry still reserved\n%s", entries, r.used(), next)
	}
	assertSkipped(t, next, coreRepo, coreTicket, capacity.ReasonWorkerReserved)
	if len(r.launches) != 1 {
		t.Errorf("launches = %d, want one", len(r.launches))
	}
}

func TestCoreLaunch_SwitchOffLaunchesOnTmux(t *testing.T) {
	r := newLaunchRig(t, coreReceipt)
	coreDispatch = false
	var backend *string
	stubRunFn(t, func(o run.Opts, c run.Controller) error {
		backend = &o.Backend
		o.ConfigPath, o.EnsureDaemon, o.Out, o.Warn = r.runConfig, func() {}, io.Discard, io.Discard
		return run.Run(o, c)
	})
	ctrl := &sessionProbeController{t: t, live: map[string]bool{"test-session": true}}
	var buf bytes.Buffer

	_, err := applyDispatch(r.cfg, plannedDeps(), ctrl, r.mut, false, &buf)

	if err != nil || len(ctrl.windowSockets) != 1 || backend == nil || *backend != "" {
		t.Errorf("error %v, tmux windows %d, want one tmux launch\n%s", err, len(ctrl.windowSockets), buf.String())
	}
	if calls := r.coreCalls(); calls != "" || len(r.launches) != 0 {
		t.Errorf("herdr-core calls = %q, Core launches = %d, want none", calls, len(r.launches))
	}
}

// The switch is for tests only: no shipped code assigns it or takes its
// address, which would let it be set elsewhere (flag.BoolVar).
func TestCoreLaunch_NoShippedCodeTurnsTheSwitchOn(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range s.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "coreDispatch" {
						t.Errorf("%s assigns coreDispatch", name)
					}
				}
			case *ast.UnaryExpr:
				if id, ok := ast.Unparen(s.X).(*ast.Ident); ok && s.Op == token.AND && id.Name == "coreDispatch" {
					t.Errorf("%s takes the address of coreDispatch", name)
				}
			case *ast.ValueSpec:
				for _, id := range s.Names {
					if id.Name == "coreDispatch" && len(s.Values) > 0 {
						t.Errorf("%s initializes coreDispatch", name)
					}
				}
			}
			return true
		})
	}
}
