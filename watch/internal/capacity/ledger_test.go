package capacity

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testSocket   = "/run/user/1000/tmux-1000/cenci"
	testLauncher = 4242
	launcherBoot = "100"
)

// testEnv is a real ledger over a temp directory with an injected clock and
// launcher probe.
type testEnv struct {
	t        *testing.T
	dir      string
	ledger   *Ledger
	mu       sync.Mutex
	now      time.Time
	procs    map[int]string // pid -> start time, for live processes
	pid      int            // the process the ledger believes is calling
	machine  int
	repoCaps map[string]int
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	e := &testEnv{
		t:        t,
		dir:      trustedDir(t),
		now:      time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
		procs:    map[int]string{testLauncher: launcherBoot},
		pid:      testLauncher,
		machine:  3,
		repoCaps: map[string]int{},
	}
	e.ledger = e.newLedger(200 * time.Millisecond)
	return e
}

func (e *testEnv) newLedger(lockTimeout time.Duration) *Ledger {
	return NewLedger(e.dir, Options{Now: e.clock, Probe: e.probe, PID: e.callerPid, LockTimeout: lockTimeout})
}

// callerPid is the process the ledger sees as the caller of Wait and Restore.
func (e *testEnv) callerPid() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pid
}

// as runs fn with the ledger's caller switched to pid, then switches it back, so
// a test can play two supervisors against one ledger.
func (e *testEnv) as(pid int, fn func()) {
	e.t.Helper()
	e.mu.Lock()
	prev := e.pid
	e.pid = pid
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.pid = prev
		e.mu.Unlock()
	}()
	fn()
}

func (e *testEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *testEnv) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func (e *testEnv) probe(pid int) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	start, ok := e.procs[pid]
	return start, ok
}

func (e *testEnv) setProc(pid int, start string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.procs[pid] = start
}

func (e *testEnv) killProc(pid int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.procs, pid)
}

func windowName(kind Kind, ticket int) string { return fmt.Sprintf("%d-%s", ticket, kind) }

func repoDir(repo string) string { return "/work/" + repo }

func (e *testEnv) req(kind Kind, repo string, ticket int) Request {
	caps := map[string]int{}
	for k, v := range e.repoCaps {
		caps[k] = v
	}
	return Request{
		Kind:     kind,
		Repo:     repo,
		Ticket:   ticket,
		Socket:   testSocket,
		Window:   windowName(kind, ticket),
		Dir:      repoDir(repo),
		Launcher: testLauncher,
		Limits:   Limits{Machine: e.machine, Repos: caps},
	}
}

func (e *testEnv) admit(req Request) Decision {
	e.t.Helper()
	d, err := e.ledger.Admit(req)
	if err != nil {
		e.t.Fatalf("Admit(%s %s#%d): %v", req.Kind, req.Repo, req.Ticket, err)
	}
	return d
}

func (e *testEnv) mustAdmit(req Request) Permit {
	e.t.Helper()
	d := e.admit(req)
	if !d.Admitted {
		e.t.Fatalf("Admit(%s %s#%d) refused: %q, want admitted", req.Kind, req.Repo, req.Ticket, d.Reason)
	}
	return d.Permit
}

func (e *testEnv) mustRefuse(req Request, reason string) {
	e.t.Helper()
	d := e.admit(req)
	if d.Admitted {
		e.t.Fatalf("Admit(%s %s#%d) admitted, want refusal %q", req.Kind, req.Repo, req.Ticket, reason)
	}
	if d.Reason != reason {
		e.t.Fatalf("Admit(%s %s#%d) reason = %q, want %q", req.Kind, req.Repo, req.Ticket, d.Reason, reason)
	}
}

func (e *testEnv) snapshot() Snapshot {
	e.t.Helper()
	s, err := e.ledger.Peek()
	if err != nil {
		e.t.Fatalf("Peek: %v", err)
	}
	return s
}

func (e *testEnv) held() []Entry { e.t.Helper(); return e.snapshot().Entries }

func (e *testEnv) confirm(p Permit) {
	e.t.Helper()
	err := e.ledger.Confirm(p, Confirmation{Socket: testSocket, Window: windowName(p.Kind, p.Ticket), Dir: repoDir(p.Repo)})
	if err != nil {
		e.t.Fatalf("Confirm: %v", err)
	}
}

// inv is a complete inventory of testSocket read now.
func (e *testEnv) inv(windows ...Window) Inventory {
	return Inventory{testSocket: {Complete: true, ReadAt: e.clock(), Windows: windows}}
}

func live(name, dir string) Window { return Window{Name: name, Dir: dir, PaneIDs: []string{"%1"}} }

func dead(name, dir string) Window {
	return Window{Name: name, Dir: dir, PaneIDs: []string{"%1"}, AllDead: true}
}

func (e *testEnv) reconcile(inv Inventory) []Entry {
	e.t.Helper()
	released, err := e.ledger.Reconcile(inv)
	if err != nil {
		e.t.Fatalf("Reconcile: %v", err)
	}
	return released
}

func (e *testEnv) writeLedger(content string) string {
	e.t.Helper()
	path := filepath.Join(e.dir, "ledger.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *testEnv) readLedger() string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, "ledger.json"))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func assertPathFree(t *testing.T, err error, dir string) {
	t.Helper()
	msg := err.Error()
	if strings.Contains(msg, dir) {
		t.Errorf("error %q leaks the store path", msg)
	}
	for _, banned := range []string{" dispatch ", " skip:"} {
		if strings.Contains(msg, banned) {
			t.Errorf("error %q contains %q", msg, banned)
		}
	}
}

// ---- lifecycle -------------------------------------------------------------

func TestAdmitConfirmExitReconcileLeavesZeroEntries(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))

	if got := e.held(); len(got) != 1 || got[0].State != StateReserved || got[0].Ticket != 1 {
		t.Fatalf("after Admit entries = %+v, want one reserved entry for #1", got)
	}
	e.confirm(p)
	got := e.held()
	if len(got) != 1 || got[0].State != StateConfirmed || got[0].Socket != testSocket || got[0].Window != "1-implement" || got[0].Dir != "/work/o/a" {
		t.Fatalf("after Confirm entries = %+v, want one confirmed entry on %s", got, testSocket)
	}

	if released := e.reconcile(e.inv(live("1-implement", "/work/o/a"))); len(released) != 0 {
		t.Fatalf("a live worker's entry was released: %+v", released)
	}
	if len(e.held()) != 1 {
		t.Fatalf("entries after a live inventory = %d, want 1", len(e.held()))
	}

	if released := e.reconcile(e.inv()); len(released) != 1 || released[0].Ticket != 1 {
		t.Fatalf("released = %+v, want the one exited worker", released)
	}
	if got := e.held(); len(got) != 0 {
		t.Fatalf("entries after the worker exited = %+v, want none", got)
	}
}

func TestReleaseFreesTheSlotAndIsIdempotent(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.mustRefuse(e.req(KindImplement, "o/a", 2), ReasonMachineCap)
	if err := e.ledger.Release(p); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := e.ledger.Release(p); err != nil {
		t.Fatalf("second Release: %v", err)
	}
	e.mustAdmit(e.req(KindImplement, "o/a", 2))
}

func TestConfirmOfAPermitThatIsNoLongerHeldIsAnError(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	if err := e.ledger.Release(p); err != nil {
		t.Fatal(err)
	}
	err := e.ledger.Confirm(p, Confirmation{Socket: testSocket, Window: "1-implement", Dir: "/work/o/a"})
	if !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Confirm = %v, want ErrNotHeld", err)
	}
	if got := e.held(); len(got) != 0 {
		t.Fatalf("Confirm resurrected an entry: %+v", got)
	}
}

func TestReleaseAndConfirmNeverCreateTheLedger(t *testing.T) {
	_, parent, dir := storeDirs(t)
	l := NewLedger(dir, Options{})
	p := Permit{HolderID: "nobody", Kind: KindImplement, Repo: "o/a", Ticket: 1}
	if err := l.Release(p); err != nil {
		t.Fatalf("Release on an absent ledger: %v", err)
	}
	if err := l.Confirm(p, Confirmation{Socket: "s", Window: "w", Dir: "/d"}); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Confirm on an absent ledger = %v, want ErrNotHeld", err)
	}
	if _, err := l.Reconcile(Inventory{}); err != nil {
		t.Fatalf("Reconcile on an absent ledger: %v", err)
	}
	if err := l.DropWait("o/a", 1); err != nil {
		t.Fatalf("DropWait on an absent ledger: %v", err)
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only and cleanup paths created %s (err %v)", parent, err)
	}
}

func TestPeekTakesNoLockAndCreatesNothing(t *testing.T) {
	_, parent, dir := storeDirs(t)
	l := NewLedger(dir, Options{})
	snap, err := l.Peek()
	if err != nil || len(snap.Entries) != 0 || len(snap.Waits) != 0 {
		t.Fatalf("Peek(absent) = %+v, %v; want empty", snap, err)
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Peek created %s (err %v)", parent, err)
	}

	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	release := make(chan struct{})
	holding := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.ledger.store.WithLock(func() error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	start := time.Now()
	got, err := e.ledger.Peek()
	elapsed := time.Since(start)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err != nil || len(got.Entries) != 1 {
		t.Fatalf("Peek under a held lock = %+v, %v; want the entry", got, err)
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("Peek waited %s on the lock", elapsed)
	}
}

func TestEmptyLedgerMarshalsEmptyArraysNotNull(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	if err := e.ledger.Release(p); err != nil {
		t.Fatal(err)
	}
	content := e.readLedger()
	if strings.Contains(content, "null") {
		t.Fatalf("ledger contains null: %s", content)
	}
	if !strings.Contains(content, `"entries":[]`) || !strings.Contains(content, `"waits":[]`) {
		t.Fatalf("ledger = %s, want empty entries and waits arrays", content)
	}
	if got, err := e.ledger.Peek(); err != nil || got.Entries == nil || got.Waits == nil {
		t.Fatalf("Peek = %+v, %v; want non-nil empty slices", got, err)
	}
}

func TestLedgerWiderThanTheDailyQuotaCapRoundTrips(t *testing.T) {
	e := newEnv(t)
	e.machine = 100
	for i := 1; i <= 20; i++ {
		e.mustAdmit(e.req(KindImplement, "o/a", i))
	}
	if info, err := os.Stat(filepath.Join(e.dir, "ledger.json")); err != nil || info.Size() <= 4096 {
		t.Fatalf("ledger size = %v, %v; want > 4096 bytes to exercise the ledger read limit", info, err)
	}
	if got := e.held(); len(got) != 20 {
		t.Fatalf("entries = %d, want 20", len(got))
	}
}

// ---- caps ------------------------------------------------------------------

func TestMachineCapRefusesPastTheCap(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.mustAdmit(e.req(KindPlan, "o/b", 2))
	e.mustRefuse(e.req(KindImplement, "o/c", 3), ReasonMachineCap)
	if got := e.held(); len(got) != 2 {
		t.Fatalf("entries = %d, want 2: a refusal must not write an entry", len(got))
	}
}

func TestMachineCapZeroAdmitsNothing(t *testing.T) {
	e := newEnv(t)
	e.machine = 0
	for _, k := range []Kind{KindImplement, KindCIRepair} {
		e.mustRefuse(e.req(k, "o/a", 1), ReasonMachineCap)
	}
}

func TestRepoCapLimitsOneRepoWhileOthersStillAdmit(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.repoCaps["o/a"] = 1
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.mustRefuse(e.req(KindImplement, "o/a", 2), ReasonRepoCap)
	e.mustRefuse(e.req(KindImplement, "o/a", 3), ReasonRepoCap)
	e.mustAdmit(e.req(KindImplement, "o/b", 4))
	e.mustAdmit(e.req(KindImplement, "o/b", 5))
	e.mustRefuse(e.req(KindImplement, "o/b", 6), ReasonMachineCap)
}

func TestRepoCapZeroAdmitsNothingForThatRepo(t *testing.T) {
	e := newEnv(t)
	e.repoCaps["o/a"] = 0
	e.mustRefuse(e.req(KindImplement, "o/a", 1), ReasonRepoCap)
	e.mustRefuse(e.req(KindCIRepair, "o/a", 2), ReasonRepoCap)
	e.mustAdmit(e.req(KindImplement, "o/b", 3))
}

func TestRepoCapAboveMachineCapIsClampedToTheMachineCap(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.repoCaps["o/a"] = 10
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.mustAdmit(e.req(KindImplement, "o/a", 2))
	e.mustRefuse(e.req(KindImplement, "o/a", 3), ReasonMachineCap)
}

func TestRepoCapCountsRepairWorkersAndMatchesRepoNamesIgnoringCase(t *testing.T) {
	e := newEnv(t)
	e.repoCaps["o/a"] = 1
	e.mustAdmit(e.req(KindCIRepair, "O/A", 1))
	req := e.req(KindImplement, "o/a", 2)
	e.mustRefuse(req, ReasonRepoCap)
}

func TestManualSessionsAndOrphansCountAgainstTheMachineCapOnly(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.repoCaps["o/a"] = 2
	req := e.req(KindImplement, "o/a", 1)
	// One manual session plus two orphans fill the machine cap of 3, although the
	// repo itself runs nothing: the refusal is the machine's, not the repo's.
	req.Obs = Observation{
		Sessions: []Session{{Socket: testSocket, Window: "scratch", Running: true}},
		Orphans:  2,
	}
	e.mustRefuse(req, ReasonMachineCap)

	// Two observed workers leave a slot, and the repo cap (2) ignores them.
	req.Obs = Observation{Orphans: 2}
	e.mustAdmit(req)
	req2 := e.req(KindImplement, "o/a", 2)
	req2.Obs = Observation{Orphans: 1}
	e.mustAdmit(req2)
	req3 := e.req(KindImplement, "o/a", 3)
	req3.Obs = Observation{}
	e.mustRefuse(req3, ReasonRepoCap)
}

func TestLoweringTheCapNeverReleasesAnythingAndBlocksAdmission(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	var permits []Permit
	for i := 1; i <= 3; i++ {
		p := e.mustAdmit(e.req(KindImplement, "o/a", i))
		e.confirm(p)
		permits = append(permits, p)
	}
	e.machine = 1
	e.mustRefuse(e.req(KindImplement, "o/a", 4), ReasonMachineCap)
	if got := e.held(); len(got) != 3 {
		t.Fatalf("entries = %d after lowering the cap, want 3 untouched", len(got))
	}
	// Still blocked until used slots drop below the cap.
	for _, p := range permits[:2] {
		if err := e.ledger.Release(p); err != nil {
			t.Fatal(err)
		}
	}
	e.mustRefuse(e.req(KindImplement, "o/a", 4), ReasonMachineCap)
	if err := e.ledger.Release(permits[2]); err != nil {
		t.Fatal(err)
	}
	e.mustAdmit(e.req(KindImplement, "o/a", 4))
}

// ---- repair reserve (#1714) -------------------------------------------------

// reserveReq is req with Limits.RepairReserve set to reserve.
func (e *testEnv) reserveReq(kind Kind, repo string, ticket, reserve int) Request {
	req := e.req(kind, repo, ticket)
	req.Limits.RepairReserve = reserve
	return req
}

// P25: cap 3, reserve 1, two running implement entries: a third dispatch launch
// is refused with the reserve's own reason and a ci-repair is admitted.
func TestRepairReserveRefusesADispatchLaunchAndAdmitsACIRepair(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 1))
	e.mustAdmit(e.reserveReq(KindImplement, "o/b", 2, 1))

	e.mustRefuse(e.reserveReq(KindImplement, "o/c", 3, 1), "capacity reserved for repairs")
	if got := e.held(); len(got) != 2 {
		t.Fatalf("entries = %d, want 2: a refusal must not write an entry", len(got))
	}
	e.mustAdmit(e.reserveReq(KindCIRepair, "o/c", 4, 1))
	// The reserve is not a second helping: once the repair holds the last slot the
	// machine itself is full, and the reason says so.
	e.mustRefuse(e.reserveReq(KindMergeRepair, "o/d", 5, 1), ReasonMachineCap)
}

// P19: all four dispatch kinds are refused and all three repair kinds admitted
// once the machine has exactly the reserved slot left.
func TestRepairReserveRefusesEveryDispatchKindAndAdmitsEveryRepairKind(t *testing.T) {
	for _, kind := range []Kind{KindImplement, KindPlan, KindReplan, KindResume} {
		t.Run("refuses "+string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.machine = 3
			e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 1))
			e.mustAdmit(e.reserveReq(KindPlan, "o/b", 2, 1))
			e.mustRefuse(e.reserveReq(kind, "o/c", 3, 1), ReasonRepairReserve)
		})
	}
	for _, kind := range []Kind{KindCIRepair, KindMergeRepair, KindBabysitReview} {
		t.Run("admits "+string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.machine = 3
			e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 1))
			e.mustAdmit(e.reserveReq(KindPlan, "o/b", 2, 1))
			e.mustAdmit(e.reserveReq(kind, "o/c", 3, 1))
		})
	}
}

// The same ledger without a reserve admits the third dispatch launch, so the
// refusal above is the reserve's doing and nothing else's.
func TestRepairReserveZeroAdmitsTheLastSlotToADispatchLaunch(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 0))
	e.mustAdmit(e.reserveReq(KindImplement, "o/b", 2, 0))
	e.mustAdmit(e.reserveReq(KindImplement, "o/c", 3, 0))
}

// P40: running repairs count toward machine usage, so with cap 3, reserve 1, one
// ci-repair and one implement running, a dispatch launch is refused.
func TestRepairReserveCountsARunningRepairTowardUsage(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.mustAdmit(e.reserveReq(KindCIRepair, "o/a", 1, 1))
	e.mustAdmit(e.reserveReq(KindImplement, "o/b", 2, 1))
	e.mustRefuse(e.reserveReq(KindImplement, "o/c", 3, 1), ReasonRepairReserve)
	e.mustRefuse(e.reserveReq(KindResume, "o/d", 4, 1), ReasonRepairReserve)
}

// P21: the repo cap is evaluated before the reserve and keeps its own reason,
// both for a dispatch kind and for a repair, while another repo still meets the
// reserve.
func TestRepairReserveIsCheckedAfterTheRepoCap(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.repoCaps["o/a"] = 1
	e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 2)) // usage 0: the one dispatch slot
	// Both the repo cap and the reserve would refuse these; the repo cap speaks first.
	e.mustRefuse(e.reserveReq(KindImplement, "o/a", 2, 2), ReasonRepoCap)
	e.mustRefuse(e.reserveReq(KindCIRepair, "o/a", 3, 2), ReasonRepoCap)
	// Another repo has no repo cap: only the reserve refuses it.
	e.mustRefuse(e.reserveReq(KindImplement, "o/b", 4, 2), ReasonRepairReserve)
	e.mustAdmit(e.reserveReq(KindCIRepair, "o/b", 5, 2))
}

// P22: the live wait records still raise a dispatch launch's need when a reserve
// is set. Cap 4, reserve 1, two entries, one live wait: need 2 against 4-1-2 = 1.
func TestRepairReserveStillCountsLiveWaitsInADispatchLaunchsNeed(t *testing.T) {
	e := newEnv(t)
	e.machine = 4
	e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 1))
	e.mustAdmit(e.reserveReq(KindImplement, "o/b", 2, 1))
	e.wait(KindCIRepair, "o/z", 90, "concurrency cap reached")

	e.mustRefuse(e.reserveReq(KindImplement, "o/c", 3, 1), ReasonRepairReserve)
	// The waiting repair takes its slot.
	e.mustAdmit(e.reserveReq(KindCIRepair, "o/z", 90, 1))
}

// The contrast for the wait case: with reserve 0 the identical ledger admits the
// dispatch launch (4-2 = 2 free slots against a need of 2), which is the
// existing wait priority and not the reserve's.
func TestRepairReserveZeroKeepsTheWaitPriorityRuleUnchanged(t *testing.T) {
	e := newEnv(t)
	e.machine = 4
	e.mustAdmit(e.reserveReq(KindImplement, "o/a", 1, 0))
	e.mustAdmit(e.reserveReq(KindImplement, "o/b", 2, 0))
	e.wait(KindCIRepair, "o/z", 90, "concurrency cap reached")
	e.mustAdmit(e.reserveReq(KindImplement, "o/c", 3, 0))
	e.mustRefuse(e.reserveReq(KindImplement, "o/d", 4, 0), ReasonMachineCap)
}

// A full machine keeps today's reason whatever the reserve, for a dispatch kind
// and for a repair.
func TestRepairReserveLeavesAFullMachineWithTheMachineCapReason(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	for i := 1; i <= 3; i++ {
		e.mustAdmit(e.reserveReq(KindImplement, "o/a", i, 0))
	}
	e.mustRefuse(e.reserveReq(KindImplement, "o/b", 4, 1), ReasonMachineCap)
	e.mustRefuse(e.reserveReq(KindCIRepair, "o/b", 5, 1), ReasonMachineCap)
}

func TestRepairReserveLeavesAnObservedFullMachineWithTheMachineCapReason(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	req := e.reserveReq(KindImplement, "o/a", 1, 1)
	req.Obs = Observation{
		Sessions: []Session{{Socket: testSocket, Window: "scratch", Running: true}},
		Orphans:  2,
	}
	e.mustRefuse(req, ReasonMachineCap)

	// One observed session short of full: only the reserve refuses a dispatch kind.
	req.Obs = Observation{Orphans: 2}
	e.mustRefuse(req, ReasonRepairReserve)
	repair := e.reserveReq(KindCIRepair, "o/a", 2, 1)
	repair.Obs = Observation{Orphans: 2}
	e.mustAdmit(repair)
}

// P44: raising the reserve while workers are live never preempts them. A dispatch
// launch is refused with the reserve's reason, a repair still gets the free
// slot, and every entry stays held.
func TestRepairReserveRaisedWhileWorkersAreLiveReleasesNothing(t *testing.T) {
	e := newEnv(t)
	e.machine = 4
	for i := 1; i <= 3; i++ {
		e.confirm(e.mustAdmit(e.reserveReq(KindImplement, "o/a", i, 0)))
	}
	before := e.held()

	e.mustRefuse(e.reserveReq(KindImplement, "o/b", 4, 2), ReasonRepairReserve)
	after := e.held()
	if len(after) != len(before) || len(after) != 3 {
		t.Fatalf("entries = %d, want the 3 live workers untouched", len(after))
	}
	for i := range before {
		if after[i].HolderID != before[i].HolderID || after[i].State != StateConfirmed {
			t.Errorf("entry %d = %+v, want %+v untouched and still confirmed", i, after[i], before[i])
		}
	}
	e.mustAdmit(e.reserveReq(KindCIRepair, "o/b", 5, 2))
}

// ---- exclusivity -----------------------------------------------------------

func TestSecondAdmissionOfTheSameTicketIsRefusedAsAlreadyReserved(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 7))
	e.mustRefuse(e.req(KindImplement, "o/a", 7), ReasonWorkerReserved)
	e.mustRefuse(e.req(KindResume, "o/a", 7), ReasonWorkerReserved)
	// Same number in another repo is another ticket.
	e.mustAdmit(e.req(KindImplement, "o/b", 7))
	if got := e.held(); len(got) != 2 {
		t.Fatalf("entries = %d, want 2", len(got))
	}
}

func TestExclusivityIsCheckedBeforeTheCaps(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	e.mustAdmit(e.req(KindImplement, "o/a", 7))
	e.mustRefuse(e.req(KindImplement, "o/a", 7), ReasonWorkerReserved)
}

func TestSimultaneousAdmissionsOfOneTicketLaunchExactlyOne(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	results := make(chan Decision, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := e.newLedger(5 * time.Second).Admit(e.req(KindImplement, "o/a", 42))
			if err != nil {
				t.Error(err)
			}
			results <- d
		}()
	}
	wg.Wait()
	close(results)
	admitted := 0
	for d := range results {
		if d.Admitted {
			admitted++
		} else if d.Reason != ReasonWorkerReserved {
			t.Errorf("refusal reason = %q, want %q", d.Reason, ReasonWorkerReserved)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted = %d, want exactly 1", admitted)
	}
}

func TestSimultaneousAdmissionsForTheFinalSlotLaunchExactlyOne(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	results := make(chan Decision, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			kind := KindImplement
			if i%2 == 1 {
				kind = KindCIRepair
			}
			d, err := e.newLedger(5 * time.Second).Admit(e.req(kind, "o/a", 100+i))
			if err != nil {
				t.Error(err)
			}
			results <- d
		}(i)
	}
	wg.Wait()
	close(results)
	admitted := 0
	for d := range results {
		if d.Admitted {
			admitted++
		} else if d.Reason != ReasonMachineCap {
			t.Errorf("refusal reason = %q, want %q", d.Reason, ReasonMachineCap)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted = %d, want exactly 1 for the final slot", admitted)
	}
}

// ---- branch writer ---------------------------------------------------------

func TestBranchWriterConflictsInBothDirections(t *testing.T) {
	t.Run("dispatch writer blocks babysit", func(t *testing.T) {
		e := newEnv(t)
		dispatch := e.req(KindImplement, "o/a", 1)
		dispatch.Branch = "feat/x"
		e.mustAdmit(dispatch)
		for _, k := range []Kind{KindCIRepair, KindMergeRepair, KindBabysitReview} {
			babysit := e.req(k, "o/a", 90)
			babysit.Branch = "feat/x"
			e.mustRefuse(babysit, ReasonBranchWriter)
		}
	})
	t.Run("babysit writer blocks dispatch", func(t *testing.T) {
		e := newEnv(t)
		babysit := e.req(KindCIRepair, "o/a", 90)
		babysit.Branch = "feat/x"
		e.mustAdmit(babysit)
		for _, k := range []Kind{KindImplement, KindPlan, KindReplan, KindResume} {
			dispatch := e.req(k, "o/a", 1)
			dispatch.Branch = "feat/x"
			e.mustRefuse(dispatch, ReasonBranchWriter)
		}
	})
}

func TestBranchWriterCheckIgnoresOtherBranchesReposAndEmptyBranches(t *testing.T) {
	e := newEnv(t)
	e.machine = 10
	held := e.req(KindCIRepair, "o/a", 90)
	held.Branch = "feat/x"
	e.mustAdmit(held)

	otherBranch := e.req(KindImplement, "o/a", 1)
	otherBranch.Branch = "feat/y"
	e.mustAdmit(otherBranch)

	otherRepo := e.req(KindImplement, "o/b", 2)
	otherRepo.Branch = "feat/x"
	e.mustAdmit(otherRepo)

	freshPickup := e.req(KindImplement, "o/a", 3)
	freshPickup.Branch = ""
	e.mustAdmit(freshPickup)
}

func TestBranchWriterCheckDoesNotApplyWithinOneFamily(t *testing.T) {
	e := newEnv(t)
	first := e.req(KindCIRepair, "o/a", 90)
	first.Branch = "feat/x"
	e.mustAdmit(first)
	second := e.req(KindBabysitReview, "o/a", 91)
	second.Branch = "feat/x"
	e.mustAdmit(second)
}

func TestBranchWriterCheckRunsBeforeTheCaps(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	dispatch := e.req(KindImplement, "o/a", 1)
	dispatch.Branch = "feat/x"
	e.mustAdmit(dispatch)
	babysit := e.req(KindCIRepair, "o/a", 90)
	babysit.Branch = "feat/x"
	e.mustRefuse(babysit, ReasonBranchWriter)
}

// ---- waits and priority ----------------------------------------------------

func (e *testEnv) wait(kind Kind, repo string, ticket int, reason string) {
	e.t.Helper()
	err := e.ledger.Wait(WaitRequest{Kind: kind, Repo: repo, Ticket: ticket, Reason: reason, Interval: 10 * time.Second})
	if err != nil {
		e.t.Fatalf("Wait: %v", err)
	}
}

func TestWaitRecordsNeverOccupyASlot(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")
	e.wait(KindMergeRepair, "o/b", 91, "concurrency cap reached")
	if got := e.held(); len(got) != 0 {
		t.Fatalf("entries = %+v, want none: a wait holds no slot", got)
	}
	// Waiting repairs do not block each other: whichever asks first with a free
	// slot is admitted.
	e.mustAdmit(e.req(KindCIRepair, "o/b", 91))
	e.mustRefuse(e.req(KindCIRepair, "o/a", 90), ReasonMachineCap)
}

func TestDispatchNeedsMoreFreeSlotsThanLiveWaits(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1)) // one slot left
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")

	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap)
	// The waiting repair itself takes the free slot, and its wait is dropped.
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the admitted repair's wait dropped", got)
	}
}

func TestDispatchAdmitsWhenFreeSlotsExceedLiveWaits(t *testing.T) {
	e := newEnv(t)
	e.machine = 3
	e.mustAdmit(e.req(KindImplement, "o/a", 1)) // two slots left
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")
	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	e.mustRefuse(e.req(KindImplement, "o/b", 3), ReasonMachineCap)
}

func TestWaitExpiresAfterThreePollIntervalsWithoutARefresh(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")

	e.advance(29 * time.Second)
	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap)

	e.advance(2 * time.Second) // 31s > 3 x 10s
	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the expired wait pruned", got)
	}
}

func TestWaitRefreshKeepsSinceAndExtendsExpiry(t *testing.T) {
	e := newEnv(t)
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")
	since := e.snapshot().Waits[0].Since
	e.advance(20 * time.Second)
	e.wait(KindCIRepair, "o/a", 90, "capacity observation unavailable: daemon snapshot")

	waits := e.snapshot().Waits
	if len(waits) != 1 {
		t.Fatalf("waits = %+v, want one record per PR", waits)
	}
	w := waits[0]
	if !w.Since.Equal(since) {
		t.Errorf("Since = %s, want the first-wait time %s", w.Since, since)
	}
	if w.Reason != "capacity observation unavailable: daemon snapshot" {
		t.Errorf("Reason = %q, want the refreshed reason", w.Reason)
	}
	if want := e.clock().Add(30 * time.Second); !w.ExpiresAt.Equal(want) {
		t.Errorf("ExpiresAt = %s, want %s", w.ExpiresAt, want)
	}
}

func TestDropWaitRemovesOnlyThatPRsRecord(t *testing.T) {
	e := newEnv(t)
	e.wait(KindCIRepair, "o/a", 90, "x")
	e.wait(KindCIRepair, "o/a", 91, "x")
	if err := e.ledger.DropWait("o/a", 90); err != nil {
		t.Fatal(err)
	}
	waits := e.snapshot().Waits
	if len(waits) != 1 || waits[0].Ticket != 91 {
		t.Fatalf("waits = %+v, want only #91", waits)
	}
	if err := e.ledger.DropWait("o/a", 90); err != nil {
		t.Fatalf("dropping an absent wait: %v", err)
	}
}

func TestSnapshotLiveWaitsIgnoresExpiredRecords(t *testing.T) {
	e := newEnv(t)
	e.wait(KindCIRepair, "o/a", 90, "x")
	snap := e.snapshot()
	if got := snap.LiveWaits(e.clock()); got != 1 {
		t.Fatalf("LiveWaits = %d, want 1", got)
	}
	if got := snap.LiveWaits(e.clock().Add(time.Minute)); got != 0 {
		t.Fatalf("LiveWaits after expiry = %d, want 0", got)
	}
}

// ---- wait ownership (schema 2) ----------------------------------------------

const (
	// waitV1 is a schema 1 wait: seven keys, no owner. It was recorded at 09:00,
	// the test clock's start, and expires at 09:03.
	waitV1 = `{"repo":"o/a","ticket":90,"kind":"ci-repair","reason":"concurrency cap reached","since":"2026-11-20T08:59:00Z","refreshedAt":"2026-11-20T09:00:00Z","expiresAt":"2026-11-20T09:03:00Z"}`
	// entryV1 is a confirmed ci-repair entry, valid under both schemas.
	entryV1 = `{"holderId":"h","kind":"ci-repair","repo":"o/b","ticket":5,"branch":"b","launcherPid":7,"launcherStart":"12","socket":"s","window":"5-ci-repair","dir":"/d","launchId":"L","state":"confirmed","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:01Z"}`
)

// waitV2 is the same wait with an owner: pid and start are raw JSON values.
func waitV2(pid, start string) string {
	return strings.Replace(waitV1, `"expiresAt":"2026-11-20T09:03:00Z"`, `"expiresAt":"2026-11-20T09:03:00Z","ownerPid":`+pid+`,"ownerStart":`+start, 1)
}

func schemaOne(waits string) string { return `{"schema":1,"entries":[],"waits":[` + waits + `]}` }
func schemaTwo(waits string) string { return `{"schema":2,"entries":[],"waits":[` + waits + `]}` }

// waitAs records a wait while the ledger sees pid as its caller.
func (e *testEnv) waitAs(pid int, kind Kind, repo string, ticket int) {
	e.t.Helper()
	e.as(pid, func() { e.wait(kind, repo, ticket, "concurrency cap reached") })
}

// supervisor is a live process other than the dispatch caller: it owns waits.
func (e *testEnv) supervisor(pid int, start string) int {
	e.setProc(pid, start)
	return pid
}

func TestWaitRecordsTheCallingProcessAsItsOwner(t *testing.T) {
	e := newEnv(t)
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")
	w := e.snapshot().Waits[0]
	if w.OwnerPID != testLauncher || w.OwnerStart != launcherBoot {
		t.Fatalf("owner = %d/%q, want the caller %d/%q", w.OwnerPID, w.OwnerStart, testLauncher, launcherBoot)
	}
}

func TestWaitRefreshByADifferentLiveProcessTakesOverOwnership(t *testing.T) {
	e := newEnv(t)
	first := e.supervisor(6001, "50")
	second := e.supervisor(6002, "60")
	e.waitAs(first, KindCIRepair, "o/a", 90)
	since := e.snapshot().Waits[0].Since
	e.advance(5 * time.Second)

	e.waitAs(second, KindCIRepair, "o/a", 90)

	waits := e.snapshot().Waits
	if len(waits) != 1 {
		t.Fatalf("waits = %+v, want one record per PR", waits)
	}
	if w := waits[0]; w.OwnerPID != second || w.OwnerStart != "60" || !w.Since.Equal(since) {
		t.Fatalf("wait = %+v, want owner %d/60 and the first Since %s", w, second, since)
	}
	// The first supervisor's death no longer matters: the wait is the second's.
	e.killProc(first)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap)
}

// The three operations that already drop an expired wait also drop one whose
// owner is gone, so a SIGKILLed supervisor does not hold a slot free for 3 poll
// intervals.
func TestWaitWhoseOwnerIsDeadIsDroppedByAdmitAndTheSlotIsUsable(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1)) // one slot left
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap) // the live wait keeps the last slot free

	e.killProc(owner)

	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the dead owner's wait removed by Admit", got)
	}
}

func TestWaitWhoseOwnerIsDeadIsDroppedByReconcile(t *testing.T) {
	e := newEnv(t)
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	e.killProc(owner)

	e.reconcile(e.inv())

	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the dead owner's wait removed by Reconcile", got)
	}
}

func TestWaitWhoseOwnerIsDeadIsDroppedByAnotherWait(t *testing.T) {
	e := newEnv(t)
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	e.killProc(owner)

	e.wait(KindMergeRepair, "o/b", 91, "concurrency cap reached")

	waits := e.snapshot().Waits
	if len(waits) != 1 || waits[0].Ticket != 91 {
		t.Fatalf("waits = %+v, want only the live caller's wait #91", waits)
	}
}

func TestWaitWhoseOwnerPIDWasReusedIsDropped(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	e.setProc(owner, "999999") // the same pid, another process: a different start time

	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the wait of a reused pid removed", got)
	}
}

func TestWaitOwnerWithoutAStartTimeIsDroppedOnlyWhenItsPIDIsNotAlive(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	owner := e.supervisor(6001, "") // a platform with no start time
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	if w := e.snapshot().Waits[0]; w.OwnerPID != owner || w.OwnerStart != "" {
		t.Fatalf("wait owner = %d/%q, want %d with an empty start", w.OwnerPID, w.OwnerStart, owner)
	}

	// The pid is alive, and a start time that appeared later is no disagreement.
	e.setProc(owner, "70")
	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap)
	if len(e.snapshot().Waits) != 1 {
		t.Fatal("a live owner's wait was dropped")
	}

	e.killProc(owner)
	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the wait of a pid that is gone removed", got)
	}
}

// The #1469 priority rule, unchanged: a wait whose owner is alive makes dispatch
// need more free slots than live waits until the wait expires.
func TestWaitWhoseOwnerIsAliveKeepsThePriorityRuleUntilItExpires(t *testing.T) {
	e := newEnv(t)
	e.machine = 2
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)

	e.advance(29 * time.Second)
	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap)
	e.advance(2 * time.Second) // past the 3 x 10s expiry
	e.mustAdmit(e.req(KindImplement, "o/b", 2))
}

func TestSchemaOneWaitIsKeptWithTimeOnlyExpiryWhateverTheProcessesDo(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	e.writeLedger(schemaOne(waitV1))
	e.killProc(testLauncher) // no process of any pid is alive

	e.mustRefuse(e.req(KindImplement, "o/b", 2), ReasonMachineCap) // the wait still keeps the only slot free
	waits := e.snapshot().Waits
	if len(waits) != 1 || waits[0].OwnerPID != 0 || waits[0].OwnerStart != "" {
		t.Fatalf("waits = %+v, want the schema 1 wait kept with ownerPid 0", waits)
	}
	e.reconcile(e.inv())
	if len(e.snapshot().Waits) != 1 {
		t.Fatal("Reconcile dropped a schema 1 wait before its expiresAt")
	}

	e.advance(3*time.Minute + time.Second) // past 09:03
	e.setProc(testLauncher, launcherBoot)
	e.mustAdmit(e.req(KindImplement, "o/b", 2))
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the schema 1 wait removed at its expiresAt", got)
	}
}

func TestSchemaOneWaitIsRemovedByDropWait(t *testing.T) {
	e := newEnv(t)
	e.writeLedger(schemaOne(waitV1))
	if err := e.ledger.DropWait("o/a", 90); err != nil {
		t.Fatal(err)
	}
	if got := e.snapshot().Waits; len(got) != 0 {
		t.Fatalf("waits = %+v, want the schema 1 wait dropped", got)
	}
}

// Confirm, Release and DropWait are not wait sweeps: a dead owner's record stays
// until Admit, Reconcile or Wait runs, or it expires.
func TestConfirmAndReleaseLeaveADeadOwnersWaitAlone(t *testing.T) {
	e := newEnv(t)
	owner := e.supervisor(6001, "50")
	e.waitAs(owner, KindCIRepair, "o/a", 90)
	held := e.mustAdmit(e.req(KindImplement, "o/b", 1))
	other := e.mustAdmit(e.req(KindImplement, "o/c", 2))
	e.killProc(owner)

	e.confirm(held)
	if err := e.ledger.Release(other); err != nil {
		t.Fatal(err)
	}

	if got := e.snapshot().Waits; len(got) != 1 {
		t.Fatalf("waits = %+v, want the wait untouched by Confirm and Release", got)
	}
}

func TestNewLedgerWritesSchemaFourWithItsExactKeys(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.wait(KindCIRepair, "o/a", 90, "concurrency cap reached")

	var file struct {
		Schema  int                          `json:"schema"`
		Entries []map[string]json.RawMessage `json:"entries"`
		Waits   []map[string]json.RawMessage `json:"waits"`
	}
	if err := json.Unmarshal([]byte(e.readLedger()), &file); err != nil {
		t.Fatal(err)
	}
	if file.Schema != 4 {
		t.Errorf("schema = %d, want 4", file.Schema)
	}
	if !strings.Contains(e.readLedger(), `"quota":{"imported":false,"day":"","used":0},"handoffs":[]`) {
		t.Errorf("ledger = %s, want a quota not imported and no handoffs", e.readLedger())
	}
	wantWait := []string{"repo", "ticket", "kind", "reason", "since", "refreshedAt", "expiresAt", "ownerPid", "ownerStart"}
	if len(file.Waits) != 1 || len(file.Waits[0]) != len(wantWait) {
		t.Fatalf("waits = %v, want one wait with exactly the keys %v", file.Waits, wantWait)
	}
	for _, k := range wantWait {
		if _, ok := file.Waits[0][k]; !ok {
			t.Errorf("wait has no %q key", k)
		}
	}
	if string(file.Waits[0]["ownerPid"]) != strconv.Itoa(testLauncher) || string(file.Waits[0]["ownerStart"]) != `"`+launcherBoot+`"` {
		t.Errorf("owner keys = %s/%s, want %d/%q", file.Waits[0]["ownerPid"], file.Waits[0]["ownerStart"], testLauncher, launcherBoot)
	}
	wantEntry := []string{"holderId", "kind", "repo", "ticket", "branch", "launcherPid", "launcherStart", "socket", "window", "dir",
		"launchId", "state", "createdAt", "updatedAt", "unitDay", "launchMarked", "runHandle", "coreEndpoint"}
	if len(file.Entries) != 1 || len(file.Entries[0]) != len(wantEntry) {
		t.Fatalf("entries = %v, want one entry with exactly its %d keys", file.Entries, len(wantEntry))
	}
	for _, k := range wantEntry {
		if _, ok := file.Entries[0][k]; !ok {
			t.Errorf("entry has no %q key", k)
		}
	}
}

func TestSchemaOneLedgerIsReadAsIsAndUpgradedByTheNextWrite(t *testing.T) {
	e := newEnv(t)
	original := `{"schema":1,"entries":[` + entryV1 + `],"waits":[` + waitV1 + `]}`
	path := e.writeLedger(original)

	snap := e.snapshot()
	if len(snap.Entries) != 1 || snap.Entries[0].HolderID != "h" || snap.Entries[0].LauncherPID != 7 || snap.Entries[0].LauncherStart != "12" ||
		snap.Entries[0].State != StateConfirmed || snap.Entries[0].Window != "5-ci-repair" || snap.Entries[0].LaunchID != "L" {
		t.Fatalf("entries = %+v, want the schema 1 entry read unchanged", snap.Entries)
	}
	if len(snap.Waits) != 1 || snap.Waits[0].OwnerPID != 0 || snap.Waits[0].OwnerStart != "" || snap.Waits[0].Reason != "concurrency cap reached" {
		t.Fatalf("waits = %+v, want the schema 1 wait read with no owner", snap.Waits)
	}
	if data, _ := os.ReadFile(path); string(data) != original {
		t.Fatalf("a read rewrote the schema 1 file: %s", data)
	}

	e.mustAdmit(e.req(KindImplement, "o/c", 1)) // the next write

	upgraded := e.readLedger()
	if !strings.HasPrefix(upgraded, `{"schema":4,`) {
		t.Fatalf("ledger after the write = %s, want schema 4", upgraded)
	}
	after := e.snapshot()
	if len(after.Entries) != 2 || after.Entries[0] != snap.Entries[0] {
		t.Fatalf("entries = %+v, want the schema 1 entry kept unchanged beside the new one", after.Entries)
	}
	if len(after.Waits) != 1 || after.Waits[0] != snap.Waits[0] {
		t.Fatalf("waits = %+v, want the schema 1 wait kept (ownerPid 0)", after.Waits)
	}
	if !strings.Contains(upgraded, `"ownerPid":0,"ownerStart":""`) {
		t.Fatalf("ledger = %s, want the upgraded wait to carry ownerPid 0 and an empty ownerStart", upgraded)
	}
}

func TestSchemaTwoLedgerKeepsEveryTmuxEntryAndIsStoredAsSchemaFour(t *testing.T) {
	e := newEnv(t)
	second := strings.Replace(entryV1, `"holderId":"h"`, `"holderId":"i"`, 1)
	original := `{"schema":2,"entries":[` + entryV1 + `,` + second + `],"waits":[]}`
	path := e.writeLedger(original)
	before := e.held()
	if data, _ := os.ReadFile(path); len(before) != 2 || string(data) != original {
		t.Fatalf("read = %+v, file %s; want both entries and an untouched file", before, data)
	}

	e.mustAdmit(e.req(KindImplement, "o/c", 1))

	after := e.snapshot()
	if len(after.Entries) != 3 || !slices.Equal(after.Entries[:2], before) {
		t.Fatalf("entries = %+v, want both schema 2 entries kept", after.Entries)
	}
	if after.Quota != (LedgerQuota{}) || !strings.HasPrefix(e.readLedger(), `{"schema":4,`) {
		t.Fatalf("ledger = %s, want schema 4 with the quota not imported", e.readLedger())
	}
}

func TestSchemaTwoLedgerWithAnOwnedWaitReadsBack(t *testing.T) {
	e := newEnv(t)
	e.writeLedger(schemaTwo(waitV2("4242", `"100"`)))
	w := e.snapshot().Waits
	if len(w) != 1 || w[0].OwnerPID != 4242 || w[0].OwnerStart != "100" {
		t.Fatalf("waits = %+v, want the owner read back", w)
	}
}

// ---- release rules ---------------------------------------------------------

func TestReservedEntryWithLiveLauncherIsKeptEvenWhenNoWindowExists(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	if released := e.reconcile(e.inv()); len(released) != 0 {
		t.Fatalf("released = %+v: a missing window while the launcher is live is not proof of death", released)
	}
	if len(e.held()) != 1 {
		t.Fatal("the reservation was lost")
	}
}

func TestReservedEntryIsReleasedOnceTheLauncherIsDeadAndAnInventoryShowsNoWindow(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.killProc(testLauncher)
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the crashed launcher's reservation", released)
	}
	if got := e.held(); len(got) != 0 {
		t.Fatalf("entries = %+v, want none", got)
	}
}

func TestReservedEntryWithADeadLauncherKeepsHoldingWhileItsWindowIsAlive(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.killProc(testLauncher)
	if released := e.reconcile(e.inv(live("1-implement", "/work/o/a"))); len(released) != 0 {
		t.Fatalf("released = %+v: the spawn may have succeeded, the window is live", released)
	}
}

func TestLauncherPIDReusedByAnotherProcessCountsAsDead(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.setProc(testLauncher, "999999") // same pid, different start time
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the entry released: a reused pid is a dead launcher", released)
	}
}

func TestLauncherWithoutAStartTimeFallsBackToLiveness(t *testing.T) {
	e := newEnv(t)
	e.setProc(testLauncher, "") // a platform with no start time
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	if got := e.held()[0].LauncherStart; got != "" {
		t.Fatalf("LauncherStart = %q, want empty", got)
	}
	if released := e.reconcile(e.inv()); len(released) != 0 {
		t.Fatalf("released = %+v: a live launcher with no start time is alive", released)
	}
	e.killProc(testLauncher)
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the dead launcher's entry released", released)
	}
}

func TestConfirmedEntryIsReleasedWithoutLookingAtTheLauncher(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	// The launcher is alive (a long-lived daemon), but the worker is gone.
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the confirmed entry released by the inventory alone", released)
	}
}

func TestConfirmedEntryWithAliveWindowIsKeptEvenWhenTheLauncherIsDead(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	e.killProc(testLauncher)
	if released := e.reconcile(e.inv(live("1-implement", "/work/o/a"))); len(released) != 0 {
		t.Fatalf("released = %+v, want the live worker held", released)
	}
}

func TestDeadWorkerPaneReleasesOnTheNextCompleteInventory(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	if released := e.reconcile(e.inv(dead("1-implement", "/work/o/a"))); len(released) != 1 {
		t.Fatalf("released = %+v, want the dead-pane worker released", released)
	}
}

func TestWindowMatchingUsesTheRepoDirectory(t *testing.T) {
	e := newEnv(t)
	e.machine = 10
	a := e.mustAdmit(e.req(KindImplement, "o/a", 42))
	b := e.mustAdmit(e.req(KindImplement, "o/b", 42))
	e.confirm(a)
	e.confirm(b)

	// Both repos own ticket 42: only repo b's window exists.
	released := e.reconcile(e.inv(live("42-implement", "/work/o/b")))
	if len(released) != 1 || released[0].Repo != "o/a" {
		t.Fatalf("released = %+v, want only repo a's entry", released)
	}
	if got := e.held(); len(got) != 1 || got[0].Repo != "o/b" {
		t.Fatalf("entries = %+v, want repo b's entry kept", got)
	}
}

func TestWindowWithoutARepoDirMatchesConservatively(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	if released := e.reconcile(e.inv(live("1-implement", ""))); len(released) != 0 {
		t.Fatalf("released = %+v: a live window with no recorded dir may be ours", released)
	}
	// Cleaned paths are compared.
	if released := e.reconcile(e.inv(live("1-implement", "/work//o/a/"))); len(released) != 0 {
		t.Fatalf("released = %+v: a cleaned-equal dir is the same window", released)
	}
}

func TestIncompleteInventoryAndUnreadSocketsKeepEveryEntry(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)

	incomplete := Inventory{testSocket: {Complete: false, ReadAt: e.clock()}}
	if released := e.reconcile(incomplete); len(released) != 0 {
		t.Fatalf("released = %+v on an incomplete inventory (dropped rows, timeout or malformed listing)", released)
	}
	if released := e.reconcile(Inventory{}); len(released) != 0 {
		t.Fatalf("released = %+v for a socket that was not read", released)
	}
	other := Inventory{"/another/socket": {Complete: true, ReadAt: e.clock()}}
	if released := e.reconcile(other); len(released) != 0 {
		t.Fatalf("released = %+v: another socket's inventory proves nothing", released)
	}
	if len(e.held()) != 1 {
		t.Fatal("an entry was lost")
	}
}

func TestInventoryReadBeforeTheEntryLastChangedProvesNothing(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.advance(time.Second)
	e.confirm(p)

	stale := Inventory{testSocket: {Complete: true, ReadAt: e.clock().Add(-500 * time.Millisecond)}}
	if released := e.reconcile(stale); len(released) != 0 {
		t.Fatalf("released = %+v: the listing predates the Confirm, the window may not have been visible yet", released)
	}
	zero := Inventory{testSocket: {Complete: true}}
	if released := e.reconcile(zero); len(released) != 0 {
		t.Fatalf("released = %+v: an inventory with no read time proves nothing", released)
	}
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want release on a fresh complete inventory", released)
	}
}

func TestAdmitAppliesTheReleaseRulesToTheCallersInventoryFirst(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	e.mustRefuse(e.req(KindImplement, "o/a", 2), ReasonMachineCap)

	req := e.req(KindImplement, "o/a", 2)
	req.Obs.Inventory = e.inv() // the worker is gone
	e.mustAdmit(req)
	if got := e.held(); len(got) != 1 || got[0].Ticket != 2 {
		t.Fatalf("entries = %+v, want only the new admission", got)
	}
}

func TestAdmitKeepsEntriesWhenTheCallersInventoryIsIncomplete(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.confirm(p)
	req := e.req(KindImplement, "o/a", 2)
	req.Obs.Inventory = Inventory{testSocket: {Complete: false, ReadAt: e.clock()}}
	e.mustRefuse(req, ReasonMachineCap)
}

func TestSnapshotSocketsListsEachEntrySocketOnce(t *testing.T) {
	e := newEnv(t)
	e.machine = 10
	for i := 1; i <= 3; i++ {
		e.confirm(e.mustAdmit(e.req(KindImplement, "o/a", i)))
	}
	other := e.req(KindImplement, "o/b", 9)
	other.Socket = "/other/socket"
	p := e.mustAdmit(other)
	if err := e.ledger.Confirm(p, Confirmation{Socket: "/other/socket", Window: "9-implement", Dir: "/work/o/b"}); err != nil {
		t.Fatal(err)
	}
	got := e.snapshot().Sockets()
	if len(got) != 2 || got[0] != "/other/socket" || got[1] != testSocket {
		t.Fatalf("Sockets = %v, want [/other/socket %s]", got, testSocket)
	}
}

// ---- adoption --------------------------------------------------------------

func TestRestartedSupervisorAdoptsItsOwnHeldEntry(t *testing.T) {
	e := newEnv(t)
	first := e.req(KindCIRepair, "o/a", 90)
	p := e.mustAdmit(first)
	e.killProc(testLauncher) // the supervisor died after Admit

	const restarted = 5151
	e.setProc(restarted, "777")
	again := e.req(KindCIRepair, "o/a", 90)
	again.Launcher = restarted
	again.Adopt = true
	d := e.admit(again)
	if !d.Admitted || !d.Permit.Adopted || d.Permit.HolderID != p.HolderID {
		t.Fatalf("Admit = %+v, want the original entry adopted", d)
	}
	got := e.held()
	if len(got) != 1 || got[0].LauncherPID != restarted || got[0].LauncherStart != "777" {
		t.Fatalf("entries = %+v, want one entry now owned by the restarted launcher", got)
	}
}

func TestAdoptionNeedsANonAdoptingCallerToBeRefused(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	e.killProc(testLauncher)
	again := e.req(KindCIRepair, "o/a", 90)
	again.Launcher = 5151
	e.setProc(5151, "777")
	e.mustRefuse(again, ReasonWorkerReserved)
}

func TestAdoptionNeverStealsFromALiveForeignLauncher(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	other := e.req(KindCIRepair, "o/a", 90)
	other.Launcher = 5151
	other.Adopt = true
	e.setProc(5151, "777")
	e.mustRefuse(other, ReasonWorkerReserved)
}

func TestAdoptionRequiresTheSameKind(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	e.killProc(testLauncher)
	other := e.req(KindMergeRepair, "o/a", 90)
	other.Launcher = 5151
	other.Adopt = true
	e.setProc(5151, "777")
	e.mustRefuse(other, ReasonWorkerReserved)
}

func TestAdoptionDoesNotNeedAFreeSlot(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	p := e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	e.killProc(testLauncher)
	e.setProc(5151, "777")
	again := e.req(KindCIRepair, "o/a", 90)
	again.Launcher = 5151
	again.Adopt = true
	d := e.admit(again)
	if !d.Admitted || d.Permit.HolderID != p.HolderID {
		t.Fatalf("Admit = %+v, want the entry that already holds the only slot adopted", d)
	}
}

// ---- restoring an adopted entry ---------------------------------------------

const adopter = 5151

// adopt has a supervisor that died after Admit replaced by a restarted one
// (adopter, start time 777), and returns the adopter's permit. The predecessor
// was launched by testLauncher (start time launcherBoot).
func (e *testEnv) adopt(kind Kind, repo string, ticket int) Permit {
	e.t.Helper()
	e.killProc(testLauncher)
	e.setProc(adopter, "777")
	req := e.req(kind, repo, ticket)
	req.Launcher, req.Adopt = adopter, true
	d := e.admit(req)
	if !d.Admitted || !d.Permit.Adopted {
		e.t.Fatalf("Admit = %+v, want the predecessor's entry adopted", d)
	}
	return d.Permit
}

func (e *testEnv) restore(pid int, p Permit) error {
	e.t.Helper()
	var err error
	e.as(pid, func() { err = e.ledger.Restore(p) })
	return err
}

func TestAdoptedPermitCarriesThePredecessorsLauncherInMemory(t *testing.T) {
	e := newEnv(t)
	first := e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	if first.PrevLauncherPID != 0 || first.PrevLauncherStart != "" {
		t.Fatalf("a fresh permit = %+v, want no pre-adoption launcher", first)
	}
	adopted := e.adopt(KindCIRepair, "o/a", 90)
	if adopted.PrevLauncherPID != testLauncher || adopted.PrevLauncherStart != launcherBoot {
		t.Fatalf("permit = %+v, want the pre-adoption launcher %d/%q", adopted, testLauncher, launcherBoot)
	}
	if got := e.held()[0]; got.LauncherPID != adopter || got.LauncherStart != "777" {
		t.Fatalf("entry = %+v, want the adopter as its launcher", got)
	}
}

func TestRestoreReturnsAConfirmedPredecessorToItsPreAdoptionState(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	e.confirm(p)
	before := e.held()[0]
	e.advance(time.Minute)
	permit := e.adopt(KindCIRepair, "o/a", 90)
	if permit.State != StateConfirmed {
		t.Fatalf("Permit.State = %q, want confirmed", permit.State)
	}
	e.advance(time.Minute)
	staleRead := e.inv() // read before the restore, shows no window
	e.advance(time.Second)

	if err := e.restore(adopter, permit); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	got := e.held()
	if len(got) != 1 {
		t.Fatalf("entries = %+v, want the entry kept", got)
	}
	g := got[0]
	if g.State != StateConfirmed || g.LauncherPID != testLauncher || g.LauncherStart != launcherBoot {
		t.Errorf("entry = %+v, want confirmed under the predecessor's launcher %d/%q", g, testLauncher, launcherBoot)
	}
	if g.HolderID != before.HolderID || g.Socket != before.Socket || g.Window != before.Window || g.Dir != before.Dir ||
		g.LaunchID != before.LaunchID || g.Branch != before.Branch || g.Kind != before.Kind || !g.CreatedAt.Equal(before.CreatedAt) {
		t.Errorf("entry = %+v, want every other field as it was: %+v", g, before)
	}
	if !g.UpdatedAt.Equal(e.clock()) {
		t.Errorf("UpdatedAt = %s, want the restore time %s", g.UpdatedAt, e.clock())
	}
	// The restore voids an inventory read before it: it cannot release the worker.
	if released := e.reconcile(staleRead); len(released) != 0 {
		t.Fatalf("an inventory read before the restore released %+v", released)
	}
	// A complete inventory read after it frees the entry, the confirmed rule.
	e.advance(time.Second)
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the restored confirmed entry freed by a later complete inventory", released)
	}
}

func TestRestoreReturnsAReservedPredecessorToItsDeadLauncher(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	permit := e.adopt(KindCIRepair, "o/a", 90)
	if permit.State != StateReserved {
		t.Fatalf("Permit.State = %q, want reserved", permit.State)
	}
	e.advance(time.Minute)

	if err := e.restore(adopter, permit); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	g := e.held()[0]
	if g.State != StateReserved || g.LauncherPID != testLauncher || g.LauncherStart != launcherBoot {
		t.Fatalf("entry = %+v, want reserved under the predecessor's launcher %d/%q", g, testLauncher, launcherBoot)
	}
	// Its launcher is dead and no window exists: the existing release rules free it.
	e.advance(time.Second)
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released = %+v, want the restored reserved entry freed (dead launcher, no window)", released)
	}
}

func TestRestoreOfAnEntryThatIsGoneIsNotHeldAndCreatesNothing(t *testing.T) {
	e := newEnv(t)
	err := e.restore(testLauncher, Permit{HolderID: "gone", Kind: KindCIRepair, Repo: "o/a", Ticket: 90, Adopted: true, State: StateConfirmed, PrevLauncherPID: 7, PrevLauncherStart: "12"})
	if !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Restore = %v, want ErrNotHeld", err)
	}
	if _, serr := os.Stat(filepath.Join(e.dir, "ledger.json")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("Restore created the ledger: %v", serr)
	}

	// With the ledger present, a holder that is not in it is the same answer and
	// adds no entry.
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	if err := e.restore(testLauncher, Permit{HolderID: "gone", Adopted: true, State: StateReserved, PrevLauncherPID: 7}); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Restore = %v, want ErrNotHeld", err)
	}
	if got := e.held(); len(got) != 1 {
		t.Fatalf("entries = %+v, want only the original entry", got)
	}
}

func TestRestoreByAProcessThatDidNotLaunchTheEntryChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	permit := e.adopt(KindCIRepair, "o/a", 90)
	before := e.held()[0]
	e.setProc(7777, "5")
	e.advance(time.Minute)

	if err := e.restore(7777, permit); err != nil {
		t.Fatalf("Restore by another process = %v, want nil and no change", err)
	}
	if got := e.held()[0]; got != before {
		t.Fatalf("entry = %+v, want it untouched: %+v", got, before)
	}
	// A reused pid is not the launcher either.
	e.setProc(adopter, "888888")
	if err := e.restore(adopter, permit); err != nil {
		t.Fatalf("Restore by a reused pid = %v, want nil and no change", err)
	}
	if got := e.held()[0]; got != before {
		t.Fatalf("entry = %+v, want it untouched by a reused pid: %+v", got, before)
	}
}

func TestRestoreLeavesAnEntryTheAdopterAlreadyConfirmed(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	permit := e.adopt(KindCIRepair, "o/a", 90)
	e.advance(time.Second)
	if err := e.ledger.Confirm(permit, Confirmation{Socket: testSocket, Window: windowName(KindCIRepair, 90), Dir: repoDir("o/a")}); err != nil {
		t.Fatal(err)
	}
	before := e.held()[0]
	e.advance(time.Second)

	if err := e.restore(adopter, permit); err != nil {
		t.Fatalf("Restore = %v, want nil and no change: the entry is no longer reserved", err)
	}
	if got := e.held()[0]; got != before {
		t.Fatalf("entry = %+v, want the confirmed entry untouched: %+v", got, before)
	}
}

func TestRestoreRefusesAPermitThatWasNotAdopted(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	before := e.held()[0]

	if err := e.restore(testLauncher, p); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Restore of a fresh permit = %v, want ErrInvalidRequest", err)
	}
	// An adopted permit that cannot name a readable pre-adoption state would write
	// an entry the ledger could not read back.
	adopted := Permit{HolderID: p.HolderID, Adopted: true, State: StateReserved, PrevLauncherPID: 7}
	for name, bad := range map[string]Permit{
		"no launcher pid":       {HolderID: p.HolderID, Adopted: true, State: StateReserved},
		"launcher pid past int": {HolderID: p.HolderID, Adopted: true, State: StateReserved, PrevLauncherPID: math.MaxInt32 + 1},
		"unknown state":         {HolderID: p.HolderID, Adopted: true, State: "limbo", PrevLauncherPID: 7},
		"unclean start":         {HolderID: p.HolderID, Adopted: true, State: StateReserved, PrevLauncherPID: 7, PrevLauncherStart: "1\n2"},
	} {
		if err := e.restore(testLauncher, bad); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Restore(%s) = %v, want ErrInvalidRequest", name, err)
		}
	}
	if got := e.held()[0]; got != before {
		t.Fatalf("entry = %+v, want it untouched: %+v", got, before)
	}
	if err := e.restore(testLauncher, adopted); err != nil {
		t.Fatalf("Restore of a well-formed adopted permit = %v", err)
	}
}

// ---- failure modes ---------------------------------------------------------

func TestUnreadableLedgerAdmitsNothingAndIsNeverReset(t *testing.T) {
	good := `{"schema":1,"entries":[],"waits":[]}`
	entry := `{"holderId":"h","kind":"implement","repo":"o/a","ticket":1,"branch":"","launcherPid":1,"launcherStart":"","socket":"","window":"","dir":"","launchId":"","state":"reserved","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:00Z"}`
	withEntry := func(e string) string { return `{"schema":1,"entries":[` + e + `],"waits":[]}` }
	const noQuota = `{"imported":false,"day":"","used":0}`
	v3 := func(entries, quota, handoffs string) string {
		return `{"schema":3,"entries":[` + entries + `],"waits":[],"quota":` + quota + `,"handoffs":` + handoffs + `}`
	}
	quota := func(q string) string { return v3("", q, "[]") }
	// entry3 is the schema 3 form of entry, with edits applied as old/new pairs.
	entry3 := func(edits ...string) string {
		e3 := strings.TrimSuffix(entry, "}") + `,"unitDay":"","launchMarked":false,"runHandle":""}`
		return v3(strings.NewReplacer(edits...).Replace(e3), noQuota, "[]")
	}
	handle := []string{`"runHandle":""`, `"runHandle":"0123456789abcdef"`}
	confirmed := []string{`"reserved"`, `"confirmed"`, `"window":""`, `"window":"w"`}
	core := []string{`"socket":""`, `"socket":"herdr-core"`, `"launchId":""`, `"launchId":"` + coreLaunch + `"`}
	mark := `{"repo":"o/a","ticket":1,"kind":"implement","runHandle":"0123456789abcdef","handedOffAt":"2026-11-20T09:00:00Z"}`
	cases := map[string]struct {
		content string
		want    error
	}{
		"not json":                  {`not json`, ErrCorrupt},
		"empty file":                {``, ErrCorrupt},
		"json null":                 {`null`, ErrCorrupt},
		"trailing data":             {good + `{}`, ErrCorrupt},
		"missing schema":            {`{"entries":[],"waits":[]}`, ErrCorrupt},
		"null schema":               {`{"schema":null,"entries":[],"waits":[]}`, ErrCorrupt},
		"string schema":             {`{"schema":"1","entries":[],"waits":[]}`, ErrCorrupt},
		"unknown schema":            {`{"schema":5,"entries":[],"waits":[]}`, ErrUnknownSchema},
		"schema zero":               {`{"schema":0,"entries":[],"waits":[]}`, ErrUnknownSchema},
		"negative schema":           {`{"schema":-1,"entries":[],"waits":[]}`, ErrUnknownSchema},
		"unknown schema other keys": {`{"schema":9,"slots":[]}`, ErrUnknownSchema},
		"missing entries":           {`{"schema":1,"waits":[]}`, ErrCorrupt},
		"null entries":              {`{"schema":1,"entries":null,"waits":[]}`, ErrCorrupt},
		"missing waits":             {`{"schema":1,"entries":[]}`, ErrCorrupt},
		"null waits":                {`{"schema":1,"entries":[],"waits":null}`, ErrCorrupt},
		"extra top-level key":       {`{"schema":1,"entries":[],"waits":[],"x":1}`, ErrCorrupt},
		"entry extra key":           {withEntry(strings.Replace(entry, `"repo"`, `"extra":1,"repo"`, 1)), ErrCorrupt},
		"entry missing key":         {withEntry(strings.Replace(entry, `"branch":"",`, ``, 1)), ErrCorrupt},
		"entry null field":          {withEntry(strings.Replace(entry, `"branch":""`, `"branch":null`, 1)), ErrCorrupt},
		"entry bad kind":            {withEntry(strings.Replace(entry, `"implement"`, `"bogus"`, 1)), ErrCorrupt},
		"entry bad state":           {withEntry(strings.Replace(entry, `"reserved"`, `"limbo"`, 1)), ErrCorrupt},
		"entry zero ticket":         {withEntry(strings.Replace(entry, `"ticket":1`, `"ticket":0`, 1)), ErrCorrupt},
		"entry empty repo":          {withEntry(strings.Replace(entry, `"o/a"`, `""`, 1)), ErrCorrupt},
		"entry empty holder":        {withEntry(strings.Replace(entry, `"holderId":"h"`, `"holderId":""`, 1)), ErrCorrupt},
		"entry bad time":            {withEntry(strings.Replace(entry, `"createdAt":"2026-11-20T09:00:00Z"`, `"createdAt":"soon"`, 1)), ErrCorrupt},
		"duplicate holder":          {withEntry(entry + `,` + entry), ErrCorrupt},
		"confirmed without window":  {withEntry(strings.Replace(entry, `"reserved"`, `"confirmed"`, 1)), ErrCorrupt},
		"wait missing key":          {`{"schema":1,"entries":[],"waits":[{"repo":"o/a"}]}`, ErrCorrupt},
		// Schema 2 waits carry exactly nine keys, schema 1 waits exactly seven.
		"schema 2 wait with the 7 schema 1 keys": {schemaTwo(waitV1), ErrCorrupt},
		"schema 1 wait with the 9 schema 2 keys": {schemaOne(waitV2("4242", `"100"`)), ErrCorrupt},
		"schema 2 wait missing ownerStart":       {schemaTwo(strings.Replace(waitV2("4242", `"100"`), `,"ownerStart":"100"`, ``, 1)), ErrCorrupt},
		"schema 2 negative ownerPid":             {schemaTwo(waitV2("-4", `"100"`)), ErrCorrupt},
		"schema 2 ownerPid past int32":           {schemaTwo(waitV2("2147483648", `"100"`)), ErrCorrupt},
		"schema 2 fractional ownerPid":           {schemaTwo(waitV2("4.5", `"100"`)), ErrCorrupt},
		"schema 2 string ownerPid":               {schemaTwo(waitV2(`"4242"`, `"100"`)), ErrCorrupt},
		"schema 2 null ownerPid":                 {schemaTwo(waitV2("null", `"100"`)), ErrCorrupt},
		"schema 2 numeric ownerStart":            {schemaTwo(waitV2("4242", `100`)), ErrCorrupt},
		"schema 2 null ownerStart":               {schemaTwo(waitV2("4242", `null`)), ErrCorrupt},
		"schema 2 ownerStart with a newline":     {schemaTwo(waitV2("4242", `"1\n0"`)), ErrCorrupt},
		"schema 2 over-long ownerStart":          {schemaTwo(waitV2("4242", `"`+strings.Repeat("9", 600)+`"`)), ErrCorrupt},
		// Strings the ledger writes back into log and status lines.
		"entry newline in repo":         {withEntry(strings.Replace(entry, `"o/a"`, `"o/a\nreconcile: forged"`, 1)), ErrCorrupt},
		"entry control char in repo":    {withEntry(strings.Replace(entry, `"o/a"`, `"o/a\u001b[2J"`, 1)), ErrCorrupt},
		"entry newline in branch":       {withEntry(strings.Replace(entry, `"branch":""`, `"branch":"b\nx"`, 1)), ErrCorrupt},
		"entry control char in window":  {withEntry(strings.Replace(entry, `"window":""`, `"window":"7-ci\u0007"`, 1)), ErrCorrupt},
		"entry newline in socket":       {withEntry(strings.Replace(entry, `"socket":""`, `"socket":"/s\n/t"`, 1)), ErrCorrupt},
		"entry newline in dir":          {withEntry(strings.Replace(entry, `"dir":""`, `"dir":"/d\n/e"`, 1)), ErrCorrupt},
		"entry over-long repo":          {withEntry(strings.Replace(entry, `"o/a"`, `"o/`+strings.Repeat("a", 600)+`"`, 1)), ErrCorrupt},
		"entry over-long branch":        {withEntry(strings.Replace(entry, `"branch":""`, `"branch":"`+strings.Repeat("b", 600)+`"`, 1)), ErrCorrupt},
		"entry zero launcher pid":       {withEntry(strings.Replace(entry, `"launcherPid":1`, `"launcherPid":0`, 1)), ErrCorrupt},
		"entry negative launcher pid":   {withEntry(strings.Replace(entry, `"launcherPid":1`, `"launcherPid":-3`, 1)), ErrCorrupt},
		"entry launcher pid past int32": {withEntry(strings.Replace(entry, `"launcherPid":1`, `"launcherPid":2147483648`, 1)), ErrCorrupt},
		// Schema 3: the quota, the handoffs and the three new entry keys.
		"schema 3 with the schema 2 keys":   {`{"schema":3,"entries":[],"waits":[]}`, ErrCorrupt},
		"schema 2 with a quota":             {`{"schema":2,"entries":[],"waits":[],"quota":` + noQuota + `}`, ErrCorrupt},
		"schema 2 entry with schema 3 keys": {strings.Replace(withEntry(strings.TrimSuffix(entry, "}")+`,"unitDay":""}`), `"schema":1`, `"schema":2`, 1), ErrCorrupt},
		"missing quota":                     {`{"schema":3,"entries":[],"waits":[],"handoffs":[],"x":1}`, ErrCorrupt},
		"null quota":                        {quota(`null`), ErrCorrupt},
		"quota missing imported":            {quota(`{"day":"","used":0}`), ErrCorrupt},
		"null imported":                     {quota(`{"imported":null,"day":"","used":0}`), ErrCorrupt},
		"quota extra key":                   {quota(`{"imported":false,"day":"","used":0,"x":1}`), ErrCorrupt},
		"count without import":              {quota(`{"imported":false,"day":"","used":1}`), ErrCorrupt},
		"day without import":                {quota(`{"imported":false,"day":"2026-11-20","used":0}`), ErrCorrupt},
		"imported without a day":            {quota(`{"imported":true,"day":"","used":0}`), ErrCorrupt},
		"imported with a bad day":           {quota(`{"imported":true,"day":"2026-13-01","used":0}`), ErrCorrupt},
		"negative used":                     {quota(`{"imported":true,"day":"2026-11-20","used":-1}`), ErrCorrupt},
		"used past the bound":               {quota(`{"imported":true,"day":"2026-11-20","used":1000000001}`), ErrCorrupt},
		"missing handoffs":                  {`{"schema":3,"entries":[],"waits":[],"quota":` + noQuota + `,"x":1}`, ErrCorrupt},
		"null handoffs":                     {v3("", noQuota, `null`), ErrCorrupt},
		"handoff missing key":               {v3("", noQuota, `[{"repo":"o/a"}]`), ErrCorrupt},
		"handoff bad handle":                {v3("", noQuota, "["+strings.Replace(mark, "abcdef", "ABCDEF", 1)+"]"), ErrCorrupt},
		"handoff zero ticket":               {v3("", noQuota, "["+strings.Replace(mark, `"ticket":1`, `"ticket":0`, 1)+"]"), ErrCorrupt},
		"handoff control char in repo":      {v3("", noQuota, "["+strings.Replace(mark, `o/a`, `o/a\n`, 1)+"]"), ErrCorrupt},
		"entry without unitDay":             {v3(entry, noQuota, "[]"), ErrCorrupt},
		"entry bad unitDay":                 {entry3(`"unitDay":""`, `"unitDay":"soon"`), ErrCorrupt},
		"entry null launchMarked":           {entry3(`"launchMarked":false`, `"launchMarked":null`), ErrCorrupt},
		"handle on a tmux entry":            {entry3(append(handle, confirmed...)...), ErrCorrupt},
		"handle on a reserved Core entry":   {entry3(append(handle, core...)...), ErrCorrupt},
		"malformed handle on a Core entry":  {entry3(append(append([]string{`"runHandle":""`, `"runHandle":"abc"`}, core...), confirmed...)...), ErrCorrupt},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			path := e.writeLedger(tc.content)
			_, err := e.ledger.Admit(e.req(KindImplement, "o/a", 1))
			if !errors.Is(err, tc.want) {
				t.Fatalf("Admit error = %v, want %v", err, tc.want)
			}
			assertPathFree(t, err, e.dir)
			if _, err := e.ledger.Peek(); !errors.Is(err, tc.want) {
				t.Errorf("Peek error = %v, want %v", err, tc.want)
			}
			if err := e.ledger.Wait(WaitRequest{Kind: KindCIRepair, Repo: "o/a", Ticket: 9, Reason: "x", Interval: time.Second}); !errors.Is(err, tc.want) {
				t.Errorf("Wait error = %v, want %v", err, tc.want)
			}
			if _, err := e.ledger.Reconcile(e.inv()); !errors.Is(err, tc.want) {
				t.Errorf("Reconcile error = %v, want %v", err, tc.want)
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil || string(data) != tc.content {
				t.Fatalf("the unreadable ledger was rewritten: %q (%v), want it untouched", data, rerr)
			}
		})
	}
}

func TestValidSchemaOneEntryDecodes(t *testing.T) {
	e := newEnv(t)
	e.writeLedger(`{"schema":1,"entries":[{"holderId":"h","kind":"ci-repair","repo":"o/a","ticket":5,"branch":"b","launcherPid":7,"launcherStart":"12","socket":"s","window":"5-ci-repair","dir":"/d","launchId":"L","state":"confirmed","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:01Z"}],"waits":[]}`)
	got := e.held()
	want := Entry{HolderID: "h", Kind: KindCIRepair, Repo: "o/a", Ticket: 5, Branch: "b", LauncherPID: 7, LauncherStart: "12", Socket: "s", Window: "5-ci-repair", Dir: "/d", LaunchID: "L", State: StateConfirmed}
	if len(got) != 1 {
		t.Fatalf("entries = %+v", got)
	}
	g := got[0]
	g.CreatedAt, g.UpdatedAt = time.Time{}, time.Time{}
	if g != want {
		t.Fatalf("entry = %+v, want %+v", g, want)
	}
}

func TestLedgerOverTheSizeBoundIsRefusedNeverTruncated(t *testing.T) {
	e := newEnv(t)
	e.machine = 100000
	now := e.clock()
	state := ledgerState{Schema: ledgerSchema, Waits: []Wait{}, Handoffs: []Handoff{}}
	for i := 1; i <= maxEntries; i++ {
		state.Entries = append(state.Entries, Entry{
			HolderID: fmt.Sprintf("h%d", i), Kind: KindImplement, Repo: "o/a", Ticket: i, LauncherPID: 1,
			State: StateReserved, CreatedAt: now, UpdatedAt: now,
		})
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	path := e.writeLedger(string(data))

	if _, err := e.ledger.Admit(e.req(KindImplement, "o/a", maxEntries+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Admit at the bound = %v, want ErrTooLarge", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(data) {
		t.Fatal("the ledger at its bound was modified")
	}

	state.Entries = append(state.Entries, Entry{
		HolderID: "extra", Kind: KindImplement, Repo: "o/a", Ticket: maxEntries + 1, LauncherPID: 1,
		State: StateReserved, CreatedAt: now, UpdatedAt: now,
	})
	over, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	e.writeLedger(string(over))
	if _, err := e.ledger.Peek(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Peek of %d entries = %v, want ErrTooLarge", maxEntries+1, err)
	}
}

func TestLedgerFileOverTheReadLimitIsNotRegularBounded(t *testing.T) {
	e := newEnv(t)
	e.writeLedger(strings.Repeat("x", 300<<10))
	if _, err := e.ledger.Peek(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("Peek = %v, want ErrNotRegular", err)
	}
	_, err := e.ledger.Admit(e.req(KindImplement, "o/a", 1))
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("Admit = %v, want ErrNotRegular", err)
	}
}

func TestSymlinkedLedgerFileIsRefusedAndNothingIsWrittenThrough(t *testing.T) {
	e := newEnv(t)
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	const content = `{"schema":1,"entries":[],"waits":[]}`
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.dir, "ledger.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err := e.ledger.Admit(e.req(KindImplement, "o/a", 1))
	if !errors.Is(err, ErrNotRegular) {
		t.Fatalf("Admit = %v, want ErrNotRegular", err)
	}
	assertPathFree(t, err, e.dir)
	if data, _ := os.ReadFile(target); string(data) != content {
		t.Fatalf("the symlink target was written through: %q", data)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced (%v, %v)", info, err)
	}
}

func TestSymlinkedCapacityDirectoryIsRefusedAndNothingIsWrittenThrough(t *testing.T) {
	_, parent, dir := storeDirs(t)
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	realDir := t.TempDir()
	if err := os.Symlink(realDir, dir); err != nil {
		t.Fatal(err)
	}
	l := NewLedger(dir, Options{LockTimeout: 100 * time.Millisecond})
	req := Request{Kind: KindImplement, Repo: "o/a", Ticket: 1, Launcher: 1, Limits: Limits{Machine: 3}}
	_, err := l.Admit(req)
	if !errors.Is(err, ErrUntrusted) {
		t.Fatalf("Admit = %v, want ErrUntrusted", err)
	}
	assertPathFree(t, err, dir)
	if _, err := l.Peek(); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("Peek = %v, want ErrUntrusted", err)
	}
	if entries, _ := os.ReadDir(realDir); len(entries) != 0 {
		t.Fatalf("files were written through the symlinked directory: %v", entries)
	}
}

func TestLockTimeoutRefusesAdmissionAndLeavesTheLedgerUntouched(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	before := e.readLedger()

	release := make(chan struct{})
	holding := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.ledger.store.WithLock(func() error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	start := time.Now()
	_, err := e.ledger.Admit(e.req(KindImplement, "o/b", 2))
	elapsed := time.Since(start)
	close(release)
	if herr := <-done; herr != nil {
		t.Fatal(herr)
	}
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("Admit = %v, want ErrLockUnavailable", err)
	}
	assertPathFree(t, err, e.dir)
	if elapsed < 150*time.Millisecond || elapsed > 2*time.Second {
		t.Errorf("lock wait = %s, want about the 200ms test timeout", elapsed)
	}
	if after := e.readLedger(); after != before {
		t.Fatal("the ledger changed while the lock was unavailable")
	}
}

// ---- review round 1 ----------------------------------------------------------

// A ledger that exists is never modified unlocked: with `.lock` gone, the cleanup
// operations take the lock (recreating the file) instead of racing an admission.
// With no ledger there is nothing to protect and nothing is created.
func TestCleanupOperationsStillLockWhenTheLockFileIsGoneButTheLedgerExists(t *testing.T) {
	ops := map[string]func(e *testEnv, p Permit) error{
		"Reconcile": func(e *testEnv, _ Permit) error { _, err := e.ledger.Reconcile(e.inv()); return err },
		"Release":   func(e *testEnv, p Permit) error { return e.ledger.Release(p) },
		"DropWait":  func(e *testEnv, _ Permit) error { return e.ledger.DropWait("o/a", 1) },
		"Confirm": func(e *testEnv, p Permit) error {
			return e.ledger.Confirm(p, Confirmation{Socket: testSocket, Window: windowName(p.Kind, p.Ticket), Dir: repoDir(p.Repo)})
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
			lock := filepath.Join(e.dir, ".lock")
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}

			if err := op(e, p); err != nil {
				t.Fatalf("%s: %v", name, err)
			}

			if _, err := os.Lstat(lock); err != nil {
				t.Fatalf("%s ran without taking the lock: %v", name, err)
			}
		})
	}

	t.Run("serializes with a concurrent holder once the lock file is back", func(t *testing.T) {
		e := newEnv(t)
		e.mustAdmit(e.req(KindImplement, "o/a", 1))
		if err := os.Remove(filepath.Join(e.dir, ".lock")); err != nil {
			t.Fatal(err)
		}
		release, holding, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- e.ledger.store.WithLock(func() error {
				close(holding)
				<-release
				return nil
			})
		}()
		<-holding
		_, err := e.ledger.Reconcile(e.inv())
		close(release)
		if herr := <-done; herr != nil {
			t.Fatal(herr)
		}
		if !errors.Is(err, ErrLockUnavailable) {
			t.Fatalf("Reconcile beside a lock holder = %v, want ErrLockUnavailable", err)
		}
	})

	t.Run("no ledger means no lock file and no ledger", func(t *testing.T) {
		e := newEnv(t)
		if _, err := e.ledger.Reconcile(e.inv()); err != nil {
			t.Fatal(err)
		}
		if err := e.ledger.DropWait("o/a", 1); err != nil {
			t.Fatal(err)
		}
		if got := listDir(t, e.dir); len(got) != 0 {
			t.Fatalf("cleanup paths created %v in an empty store", got)
		}
	})
}

// A request whose strings could never be read back is refused up front, so an
// admission cannot make the ledger unreadable for everyone else.
func TestAdmitRefusesRequestStringsTheLedgerCouldNotReadBack(t *testing.T) {
	for name, mutate := range map[string]func(r *Request){
		"newline in repo":     func(r *Request) { r.Repo = "o/a\nforged" },
		"control char branch": func(r *Request) { r.Branch = "b\x07" },
		"newline in window":   func(r *Request) { r.Window = "1-implement\nx" },
		"newline in socket":   func(r *Request) { r.Socket = "/s\n/t" },
		"newline in dir":      func(r *Request) { r.Dir = "/d\n/e" },
		"over-long branch":    func(r *Request) { r.Branch = strings.Repeat("b", 600) },
		"over-long repo":      func(r *Request) { r.Repo = "o/" + strings.Repeat("a", 600) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			req := e.req(KindImplement, "o/a", 1)
			mutate(&req)
			if _, err := e.ledger.Admit(req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Admit = %v, want ErrInvalidRequest", err)
			}
			if got := listDir(t, e.dir); len(got) != 0 {
				t.Fatalf("a refused request created %v", got)
			}
		})
	}

	t.Run("confirm", func(t *testing.T) {
		e := newEnv(t)
		p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
		err := e.ledger.Confirm(p, Confirmation{Socket: testSocket, Window: "1-implement\nx", Dir: "/d"})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("Confirm = %v, want ErrInvalidRequest", err)
		}
		if got := e.held(); len(got) != 1 || got[0].State != StateReserved {
			t.Fatalf("entries = %+v, want the reservation untouched", got)
		}
	})
}

// Adopting an entry makes the adopter the launcher of a launch in flight: the
// entry is reserved again (so only a dead launcher plus a complete inventory
// frees it) and an inventory read before the adoption proves nothing. Until the
// adopter confirms, another process's inventory cannot release the slot out from
// under the worker being started.
func TestAdoptedConfirmedEntryIsProtectedUntilTheAdopterConfirms(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindCIRepair, "o/a", 90))
	e.confirm(p)
	e.killProc(testLauncher) // the supervisor died; its worker's window is gone
	e.setProc(5151, "777")
	e.advance(time.Minute)
	staleRead := e.inv() // read before the adoption

	e.advance(time.Second)
	again := e.req(KindCIRepair, "o/a", 90)
	again.Launcher, again.Adopt = 5151, true
	d := e.admit(again)
	if !d.Admitted || !d.Permit.Adopted || d.Permit.HolderID != p.HolderID {
		t.Fatalf("Admit = %+v, want the original entry adopted", d)
	}
	if d.Permit.State != StateConfirmed {
		t.Errorf("Permit.State = %q, want it to report how far the original launch got (confirmed)", d.Permit.State)
	}
	if got := e.held(); len(got) != 1 || got[0].State != StateReserved {
		t.Fatalf("entries = %+v, want the adopted entry reserved while the launch is in flight", got)
	}

	if released := e.reconcile(staleRead); len(released) != 0 {
		t.Fatalf("an inventory read before the adoption released %+v", released)
	}
	e.advance(time.Second)
	if released := e.reconcile(e.inv()); len(released) != 0 {
		t.Fatalf("an inventory with no window yet released %+v while the adopter is alive and launching", released)
	}

	e.advance(time.Second)
	if err := e.ledger.Confirm(d.Permit, Confirmation{Socket: testSocket, Window: windowName(KindCIRepair, 90), Dir: repoDir("o/a")}); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Second)
	if released := e.reconcile(e.inv()); len(released) != 1 {
		t.Fatalf("released %+v, want the confirmed entry freed once its window is gone", released)
	}
}

func TestLedgerUsesAFiveSecondLockTimeoutWhileTheQuotaKeepsThree(t *testing.T) {
	dir := trustedDir(t)
	if got := NewLedger(dir, Options{}).store.lockTimeout; got != 5*time.Second {
		t.Errorf("ledger lock timeout = %s, want 5s", got)
	}
	if got := NewDailyQuota(dir).store.lockTimeout; got != 3*time.Second {
		t.Errorf("daily quota lock timeout = %s, want 3s", got)
	}
}

func TestAdmitRejectsAnInvalidRequest(t *testing.T) {
	e := newEnv(t)
	for name, mutate := range map[string]func(*Request){
		"unknown kind": func(r *Request) { r.Kind = "bogus" },
		"empty kind":   func(r *Request) { r.Kind = "" },
		"empty repo":   func(r *Request) { r.Repo = "" },
		"zero ticket":  func(r *Request) { r.Ticket = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			req := e.req(KindImplement, "o/a", 1)
			mutate(&req)
			if _, err := e.ledger.Admit(req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Admit = %v, want ErrInvalidRequest", err)
			}
		})
	}
	if _, err := os.Lstat(filepath.Join(e.dir, "ledger.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an invalid request created the ledger")
	}
}

func TestAdmittedEntryRecordsTheDecisionsFields(t *testing.T) {
	e := newEnv(t)
	req := e.req(KindMergeRepair, "o/a", 90)
	req.Branch = "feat/x"
	req.LaunchID = "launch-1"
	d := e.admit(req)
	if !d.Admitted || d.Permit.Kind != KindMergeRepair || d.Permit.Repo != "o/a" || d.Permit.Ticket != 90 || d.Permit.HolderID == "" || d.Permit.Adopted {
		t.Fatalf("decision = %+v", d)
	}
	got := e.held()
	if len(got) != 1 {
		t.Fatalf("entries = %+v", got)
	}
	g := got[0]
	if g.HolderID != d.Permit.HolderID || g.Kind != KindMergeRepair || g.Repo != "o/a" || g.Ticket != 90 || g.Branch != "feat/x" ||
		g.LauncherPID != testLauncher || g.LauncherStart != launcherBoot || g.Socket != testSocket || g.Window != "90-merge-repair" ||
		g.LaunchID != "launch-1" || g.State != StateReserved || !g.CreatedAt.Equal(e.clock()) {
		t.Fatalf("entry = %+v", g)
	}
}

// ---- launcher probe --------------------------------------------------------

func TestParseProcStatStartTimeSurvivesAnAwkwardCommandName(t *testing.T) {
	stat := "4242 (my (weird) cmd) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 987654 1000 100 18446744073709551615"
	start, state, err := parseProcStat([]byte(stat))
	if err != nil || start != "987654" || state != 'S' {
		t.Fatalf("parseProcStat = %q, %q, %v; want start 987654 state S", start, string(state), err)
	}
	for _, bad := range []string{"", "no parens at all", "1 (x)", "1 (x) S 1 2"} {
		if _, _, err := parseProcStat([]byte(bad)); err == nil {
			t.Errorf("parseProcStat(%q) = nil error, want malformed", bad)
		}
	}
}

func TestDefaultProbeSeesOwnProcessAndAFinishedChild(t *testing.T) {
	start, alive := defaultProbe(os.Getpid())
	if !alive {
		t.Fatal("the test process reads as dead")
	}
	if runtime.GOOS == "linux" && start == "" {
		t.Fatal("no start time for the live test process on linux")
	}
	again, _ := defaultProbe(os.Getpid())
	if again != start {
		t.Fatalf("start time changed between reads: %q vs %q", start, again)
	}

	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("no true binary: %v", err)
	}
	if _, alive := defaultProbe(cmd.Process.Pid); alive {
		t.Fatal("a reaped child reads as alive")
	}
	if _, alive := defaultProbe(0); alive {
		t.Fatal("pid 0 reads as alive")
	}
	if _, alive := defaultProbe(-5); alive {
		t.Fatal("a negative pid reads as alive")
	}
}

func TestAdmitDefaultsTheLauncherToTheCallingProcess(t *testing.T) {
	dir := trustedDir(t)
	l := NewLedger(dir, Options{})
	req := Request{Kind: KindImplement, Repo: "o/a", Ticket: 1, Limits: Limits{Machine: 1}}
	d, err := l.Admit(req)
	if err != nil || !d.Admitted {
		t.Fatalf("Admit = %+v, %v", d, err)
	}
	snap, err := l.Peek()
	if err != nil || len(snap.Entries) != 1 || snap.Entries[0].LauncherPID != os.Getpid() {
		t.Fatalf("entries = %+v, %v; want the calling pid %d", snap.Entries, err, os.Getpid())
	}
}

// ---- review round 2 ------------------------------------------------------------

func TestIsTransientIsTrueOnlyForABusyOrBrieflyUnreadableStore(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{ErrLockUnavailable, true},
		{ErrIO, true},
		{fmt.Errorf("wrapped: %w", ErrIO), true},
		{ErrInvalidRequest, false},
		{ErrCorrupt, false},
		{ErrUnknownSchema, false},
		{ErrTooLarge, false},
		{ErrNotHeld, false},
		{ErrNotRegular, false},
		{ErrRaced, false},
		{ErrUntrusted, false},
		{nil, false},
		{errors.New("something else"), false},
	} {
		if got := IsTransient(tc.err); got != tc.want {
			t.Errorf("IsTransient(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestRetryTransientRunsAFailedOperationOnceMoreOnlyForATransientError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		errs      []error // the error of each successive call
		wantCalls int
		wantErr   error
	}{
		{"success is not repeated", []error{nil}, 1, nil},
		{"a transient failure is retried and the retry's success wins", []error{ErrIO, nil}, 2, nil},
		{"a transient failure that persists is retried exactly once", []error{ErrLockUnavailable, ErrLockUnavailable, nil}, 2, ErrLockUnavailable},
		{"ErrNotHeld is never retried", []error{ErrNotHeld, nil}, 1, ErrNotHeld},
		{"ErrInvalidRequest is never retried", []error{ErrInvalidRequest, nil}, 1, ErrInvalidRequest},
		{"ErrCorrupt is never retried", []error{ErrCorrupt, nil}, 1, ErrCorrupt},
		{"ErrUnknownSchema is never retried", []error{ErrUnknownSchema, nil}, 1, ErrUnknownSchema},
		{"ErrTooLarge is never retried", []error{ErrTooLarge, nil}, 1, ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := RetryTransient(0, func() error {
				calls++
				return tc.errs[min(calls, len(tc.errs))-1]
			})
			if calls != tc.wantCalls || !errors.Is(err, tc.wantErr) && err != tc.wantErr {
				t.Errorf("calls = %d, err = %v; want %d calls and %v", calls, err, tc.wantCalls, tc.wantErr)
			}
		})
	}
}

func TestRetryTransientWaitsThePauseBeforeTheRetryOnly(t *testing.T) {
	const pause = 60 * time.Millisecond
	var slept []time.Duration
	prev := retrySleep
	retrySleep = func(d time.Duration) { slept = append(slept, d) }
	t.Cleanup(func() { retrySleep = prev })

	_ = RetryTransient(pause, func() error { return nil })
	if len(slept) != 0 {
		t.Errorf("a first-try success waited the retry pause: %v", slept)
	}
	_ = RetryTransient(pause, func() error { return ErrNotHeld })
	if len(slept) != 0 {
		t.Errorf("a permanent failure waited the retry pause: %v", slept)
	}
	calls := 0
	_ = RetryTransient(pause, func() error {
		if calls == 1 && len(slept) == 0 {
			t.Error("the retry ran before the pause")
		}
		calls++
		return ErrIO
	})
	if calls != 2 || len(slept) != 1 || slept[0] != pause {
		t.Errorf("calls = %d, pauses = %v; want 2 calls with one %s pause between them", calls, slept, pause)
	}
	slept = nil
	_ = RetryTransient(0, func() error { return ErrIO })
	if len(slept) != 0 {
		t.Errorf("a zero pause slept: %v", slept)
	}
}

// A corrupt entry or wait is reported with its position and the name of the check
// that failed, never a value from the file, so an operator can find it and the
// text stays safe for a log. errors.Is(ErrCorrupt) still holds.
func TestCorruptEntryErrorNamesTheEntryAndTheCheckButNoValue(t *testing.T) {
	entry := func(holder string, edit func(string) string) string {
		base := `{"holderId":"` + holder + `","kind":"implement","repo":"o/a","ticket":1,"branch":"","launcherPid":1,"launcherStart":"","socket":"","window":"","dir":"","launchId":"","state":"reserved","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:00Z"}`
		if edit != nil {
			base = edit(base)
		}
		return base
	}
	third := func(edit func(string) string) string {
		return `{"schema":1,"entries":[` + entry("h1", nil) + `,` + entry("h2", nil) + `,` + entry("h3", edit) + `],"waits":[]}`
	}
	replace := func(old, repl string) func(string) string {
		return func(s string) string { return strings.Replace(s, old, repl, 1) }
	}
	wait := `{"repo":"o/a","ticket":0,"kind":"ci-repair","reason":"x","since":"2026-11-20T09:00:00Z","refreshedAt":"2026-11-20T09:00:00Z","expiresAt":"2026-11-20T09:03:00Z"}`
	cases := []struct {
		name, content, want, secret string
	}{
		{"window empty on a confirmed entry", third(replace(`"reserved"`, `"confirmed"`)), "entry 3: confirmed entry has no window", ""},
		{"launcher pid out of range", third(replace(`"launcherPid":1`, `"launcherPid":2147483648`)), "entry 3: launcher pid out of range", "2147483648"},
		{"repo holds a control character", third(replace(`"o/a"`, `"o/a\nreconcile: forged"`)), "entry 3: repo invalid", "forged"},
		{"dir holds a control character", third(replace(`"dir":""`, `"dir":"/d\u001b[2J"`)), "entry 3: dir invalid", "[2J"},
		{"unknown kind", third(replace(`"implement"`, `"bogus-kind"`)), "entry 3: kind unknown", "bogus-kind"},
		{"unknown state", third(replace(`"reserved"`, `"limbo-state"`)), "entry 3: state unknown", "limbo-state"},
		{"ticket out of range", third(replace(`"ticket":1`, `"ticket":0`)), "entry 3: ticket out of range", ""},
		{"empty holder id", third(replace(`"holderId":"h3"`, `"holderId":""`)), "entry 3: holder id empty", ""},
		{"duplicate holder", third(replace(`"holderId":"h3"`, `"holderId":"h1"`)), "entry 3: duplicate holder", "h1"},
		{"missing key", third(replace(`"branch":"",`, ``)), "entry 3: keys missing or unknown", ""},
		{"null field", third(replace(`"branch":""`, `"branch":null`)), "entry 3: keys missing or unknown", ""},
		{"wrong field type", third(replace(`"ticket":1`, `"ticket":"one"`)), "entry 3: field type invalid", ""},
		{"wait with no ticket", `{"schema":1,"entries":[],"waits":[` + wait + `]}`, "wait 1: ticket out of range", ""},
		{"wait with a negative owner pid", schemaTwo(waitV2("-4", `"100"`)), "wait 1: owner pid out of range", ""},
		{"wait with an owner pid past int32", schemaTwo(waitV2("2147483648", `"100"`)), "wait 1: owner pid out of range", "2147483648"},
		{"wait with a non-string owner start", schemaTwo(waitV2("4242", `100`)), "wait 1: field type invalid", ""},
		{"wait with an unclean owner start", schemaTwo(waitV2("4242", `"1\u001b[2J"`)), "wait 1: ownerStart invalid", "[2J"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			path := e.writeLedger(tc.content)

			_, err := e.ledger.Admit(e.req(KindImplement, "o/b", 9))

			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Admit error = %v, want it to wrap ErrCorrupt", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Admit error = %q, want it to name %q", err, tc.want)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error %q carries the file's value %q", err, tc.secret)
			}
			assertPathFree(t, err, e.dir)
			if _, perr := e.ledger.Peek(); !errors.Is(perr, ErrCorrupt) || !strings.Contains(perr.Error(), tc.want) {
				t.Errorf("Peek error = %v, want ErrCorrupt naming %q", perr, tc.want)
			}
			if data, rerr := os.ReadFile(path); rerr != nil || string(data) != tc.content {
				t.Fatalf("the unreadable ledger was rewritten: %q (%v), want it untouched", data, rerr)
			}
		})
	}
}

// A request that names a value the ledger could not store and read back, or one
// the read side would refuse (which would make the whole ledger unreadable), is
// refused up front: nothing is written.
func TestRequestWithAnUnstorableFieldIsRefusedAndNothingIsWritten(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *Request)
	}{
		{"a directory that is not valid UTF-8", func(r *Request) { r.Dir = "/work/\xffdir" }},
		{"a socket that is not valid UTF-8", func(r *Request) { r.Socket = "/run/\xc3(sock" }},
		{"a window that is not valid UTF-8", func(r *Request) { r.Window = "7-\xff" }},
		{"a negative launcher", func(r *Request) { r.Launcher = -1 }},
		{"a launcher past int32", func(r *Request) { r.Launcher = math.MaxInt32 + 1 }},
		{"a launch id with a control character", func(r *Request) { r.LaunchID = "abc\ndef" }},
		{"a launch id that is not valid UTF-8", func(r *Request) { r.LaunchID = "ab\xff" }},
		{"an over-long launch id", func(r *Request) { r.LaunchID = strings.Repeat("a", maxFieldBytes+1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			req := e.req(KindImplement, "o/a", 1)
			tc.edit(&req)

			_, err := e.ledger.Admit(req)

			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Admit error = %v, want ErrInvalidRequest", err)
			}
			assertPathFree(t, err, e.dir)
			if _, statErr := os.Stat(filepath.Join(e.dir, ledgerFile)); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("a refused request wrote the ledger (stat err %v)", statErr)
			}
		})
	}
}

func TestRequestAtTheLauncherAndLaunchIDBoundsIsAdmittedAndReadsBack(t *testing.T) {
	e := newEnv(t)
	req := e.req(KindImplement, "o/a", 1)
	req.Launcher = math.MaxInt32
	e.setProc(math.MaxInt32, "5")
	req.LaunchID = strings.Repeat("a", maxFieldBytes)

	e.mustAdmit(req)

	if got := e.held(); len(got) != 1 || got[0].LauncherPID != math.MaxInt32 || len(got[0].LaunchID) != maxFieldBytes {
		t.Fatalf("entries = %+v, want the boundary values stored and readable", got)
	}
}

func TestConfirmWithAnUnstorableFieldIsRefusedAndTheReservationStays(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Confirmation
	}{
		{"a directory that is not valid UTF-8", Confirmation{Socket: testSocket, Window: "1-implement", Dir: "/work/\xffdir"}},
		{"a socket that is not valid UTF-8", Confirmation{Socket: "/run/\xff", Window: "1-implement"}},
		{"a launch id with a control character", Confirmation{Socket: testSocket, Window: "1-implement", LaunchID: "a\tb"}},
		{"a launch id that is not valid UTF-8", Confirmation{Socket: testSocket, Window: "1-implement", LaunchID: "\xff"}},
		{"an over-long launch id", Confirmation{Socket: testSocket, Window: "1-implement", LaunchID: strings.Repeat("a", maxFieldBytes+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
			before := e.readLedger()

			err := e.ledger.Confirm(p, tc.c)

			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Confirm error = %v, want ErrInvalidRequest", err)
			}
			if after := e.readLedger(); after != before {
				t.Error("a refused confirmation changed the ledger")
			}
			if got := e.held(); len(got) != 1 || got[0].State != StateReserved {
				t.Errorf("entries = %+v, want the reservation kept as it was", got)
			}
		})
	}
}

// A lock-free read that keeps losing its race with a writer's rename is its own
// error, so a log can tell a busy writer from a symlink or special file; it still
// fails closed: Peek reads nothing and Admit admits nothing.
func TestALedgerThatKeepsBeingReplacedIsRacedNotNotRegularAndAdmitsNothing(t *testing.T) {
	e := newEnv(t)
	const content = `{"schema":1,"entries":[],"waits":[]}`
	e.writeLedger(content)
	afterReadLstat = func() {
		if err := e.ledger.store.WriteFile(ledgerFile, []byte(content)); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterReadLstat = nil })

	_, peekErr := e.ledger.Peek()
	_, admitErr := e.ledger.Admit(e.req(KindImplement, "o/a", 1))

	for name, err := range map[string]error{"Peek": peekErr, "Admit": admitErr} {
		if !errors.Is(err, ErrRaced) || errors.Is(err, ErrNotRegular) {
			t.Errorf("%s error = %v, want ErrRaced", name, err)
		}
	}
	afterReadLstat = nil
	if got := e.held(); len(got) != 0 {
		t.Errorf("entries = %+v, want none admitted", got)
	}
}

func TestWorkerInSaysWhetherAnInventoryShowsTheEntrysWorker(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindCIRepair, "o/a", 7))
	entry := e.held()[0]
	name, dir := entry.Window, entry.Dir
	complete := func(readAt time.Time, windows ...Window) Inventory {
		return Inventory{testSocket: {Complete: true, ReadAt: readAt, Windows: windows}}
	}
	later := entry.UpdatedAt.Add(time.Second)
	before := entry.UpdatedAt.Add(-time.Second)
	for _, tc := range []struct {
		name string
		inv  Inventory
		want WorkerState
	}{
		{"a live window of the entry", complete(later, live(name, dir)), WorkerAlive},
		{"a live window read before the entry last changed still shows a worker", complete(before, live(name, dir)), WorkerAlive},
		{"a complete inventory with no window", complete(later), WorkerAbsent},
		{"only a window of another name", complete(later, live("8-ci-repair", dir)), WorkerAbsent},
		{"only a dead pane", complete(later, dead(name, dir)), WorkerAbsent},
		{"a window in another directory", complete(later, live(name, "/elsewhere")), WorkerAbsent},
		{"no window in an inventory read before the entry last changed", complete(before), WorkerUnknown},
		{"an incomplete inventory", Inventory{testSocket: {Complete: false, ReadAt: later}}, WorkerUnknown},
		{"an unset read time", Inventory{testSocket: {Complete: true}}, WorkerUnknown},
		{"a socket that was not read", Inventory{"/other": {Complete: true, ReadAt: later}}, WorkerUnknown},
		{"no inventory", nil, WorkerUnknown},
	} {
		if got := entry.WorkerIn(tc.inv); got != tc.want {
			t.Errorf("%s: WorkerIn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// ---- finished-worker release ------------------------------------------------

// confirmed admits and confirms one worker, then moves the clock on so the
// entry's UpdatedAt is behind the returned cutoff (the pre-snapshot time a
// caller would pass).
func (e *testEnv) confirmed(kind Kind, repo string, ticket int) (Entry, time.Time) {
	e.t.Helper()
	e.machine = 10
	e.confirm(e.mustAdmit(e.req(kind, repo, ticket)))
	e.advance(time.Minute)
	for _, h := range e.held() {
		if h.Kind == kind && h.Repo == repo && h.Ticket == ticket {
			return h, e.clock()
		}
	}
	e.t.Fatalf("no held entry for %s %s#%d", kind, repo, ticket)
	return Entry{}, time.Time{}
}

func (e *testEnv) releaseFinished(holders []string, before time.Time) []Entry {
	e.t.Helper()
	released, err := e.ledger.ReleaseFinished(holders, before)
	if err != nil {
		e.t.Fatalf("ReleaseFinished: %v", err)
	}
	return released
}

func TestReleaseFinishedFreesANamedConfirmedDispatchEntryAndReturnsIt(t *testing.T) {
	for _, kind := range []Kind{KindImplement, KindPlan, KindReplan, KindResume} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			entry, cutoff := e.confirmed(kind, "o/a", 7)
			other, _ := e.confirmed(KindImplement, "o/a", 8)

			released := e.releaseFinished([]string{entry.HolderID}, cutoff)

			if len(released) != 1 || released[0] != entry {
				t.Fatalf("released = %+v, want exactly %+v", released, entry)
			}
			got := e.held()
			if len(got) != 1 || got[0] != other {
				t.Fatalf("held after release = %+v, want only the unnamed entry %+v", got, other)
			}
		})
	}
}

func TestReleaseFinishedFreesTheSlotForAnAdmissionTheCapRefused(t *testing.T) {
	e := newEnv(t)
	entry, cutoff := e.confirmed(KindImplement, "o/a", 7)
	e.machine = 1
	e.mustRefuse(e.req(KindImplement, "o/a", 8), ReasonMachineCap)

	e.releaseFinished([]string{entry.HolderID}, cutoff)

	e.mustAdmit(e.req(KindImplement, "o/a", 8))
}

func TestReleaseFinishedReleasesOnlyTheEligibleEntriesOfAMixedHolderSet(t *testing.T) {
	e := newEnv(t)
	e.machine = 10
	reserved := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	eligible, _ := e.confirmed(KindResume, "o/a", 2)
	ci, _ := e.confirmed(KindCIRepair, "o/a", 3)
	unnamed, cutoff := e.confirmed(KindImplement, "o/a", 4)

	released := e.releaseFinished([]string{reserved.HolderID, eligible.HolderID, ci.HolderID}, cutoff)

	if len(released) != 1 || released[0] != eligible {
		t.Fatalf("released = %+v, want only the confirmed resume entry %+v", released, eligible)
	}
	var left []int
	for _, h := range e.held() {
		left = append(left, h.Ticket)
	}
	if want := []int{reserved.Ticket, ci.Ticket, unnamed.Ticket}; fmt.Sprint(left) != fmt.Sprint(want) {
		t.Fatalf("held tickets = %v, want %v", left, want)
	}
}

func TestReleaseFinishedKeepsAReservedEntryWhoseCutoffIsPast(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.req(KindImplement, "o/a", 1))
	e.advance(time.Minute)

	if released := e.releaseFinished([]string{p.HolderID}, e.clock()); len(released) != 0 {
		t.Fatalf("released = %+v, want the reserved entry kept", released)
	}
	if got := e.held(); len(got) != 1 || got[0].State != StateReserved {
		t.Fatalf("held = %+v, want the one reserved entry", got)
	}
}

func TestReleaseFinishedKeepsAnEntryUpdatedAtOrAfterTheCutoff(t *testing.T) {
	e := newEnv(t)
	entry, _ := e.confirmed(KindImplement, "o/a", 7)

	for name, cutoff := range map[string]time.Time{
		"at the cutoff":     entry.UpdatedAt,
		"before the cutoff": entry.UpdatedAt.Add(-time.Second),
	} {
		if released := e.releaseFinished([]string{entry.HolderID}, cutoff); len(released) != 0 {
			t.Fatalf("%s: released = %+v, want the entry kept", name, released)
		}
		if got := e.held(); len(got) != 1 || got[0] != entry {
			t.Fatalf("%s: held = %+v, want %+v untouched", name, got, entry)
		}
	}
}

func TestReleaseFinishedKeepsEveryRepairKindEvenWhenNamed(t *testing.T) {
	for _, kind := range []Kind{KindCIRepair, KindMergeRepair, KindBabysitReview} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			entry, cutoff := e.confirmed(kind, "o/a", 7)

			if released := e.releaseFinished([]string{entry.HolderID}, cutoff); len(released) != 0 {
				t.Fatalf("released = %+v, want the %s entry kept", released, kind)
			}
			if got := e.held(); len(got) != 1 || got[0] != entry {
				t.Fatalf("held = %+v, want %+v untouched", got, entry)
			}
		})
	}
}

func TestReleaseFinishedWithAnUnknownHolderChangesNothing(t *testing.T) {
	e := newEnv(t)
	entry, cutoff := e.confirmed(KindImplement, "o/a", 7)
	before := e.readLedger()

	if released := e.releaseFinished([]string{"no-such-holder"}, cutoff); len(released) != 0 {
		t.Fatalf("released = %+v, want nothing for an unknown holder", released)
	}
	if got := e.readLedger(); got != before {
		t.Fatalf("ledger changed:\n%s\nwant it byte-identical to:\n%s", got, before)
	}
	if got := e.held(); len(got) != 1 || got[0] != entry {
		t.Fatalf("held = %+v, want %+v", got, entry)
	}
}

func TestReleaseFinishedWithNoHoldersTakesNoLockAndReadsNothing(t *testing.T) {
	e := newEnv(t)
	path := e.writeLedger(`not json`)

	for name, holders := range map[string][]string{"nil": nil, "empty": {}} {
		released, err := e.ledger.ReleaseFinished(holders, e.clock())
		if err != nil || len(released) != 0 {
			t.Fatalf("%s holders: released = %+v, err = %v, want a no-op even on an unreadable ledger", name, released, err)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != `not json` {
		t.Fatalf("ledger = %q (%v), want it untouched", data, err)
	}
}

func TestReleaseFinishedOnAnUnreadableLedgerReturnsTheErrorAndWritesNothing(t *testing.T) {
	e := newEnv(t)
	path := e.writeLedger(`{"schema":9,"entries":[],"waits":[]}`)
	want := `{"schema":9,"entries":[],"waits":[]}`

	released, err := e.ledger.ReleaseFinished([]string{"h"}, e.clock())

	if !errors.Is(err, ErrUnknownSchema) {
		t.Fatalf("ReleaseFinished error = %v, want ErrUnknownSchema", err)
	}
	assertPathFree(t, err, e.dir)
	if len(released) != 0 {
		t.Fatalf("released = %+v, want nothing on an error", released)
	}
	if data, rerr := os.ReadFile(path); rerr != nil || string(data) != want {
		t.Fatalf("the unreadable ledger was rewritten: %q (%v), want it untouched", data, rerr)
	}
}

func TestReleaseFinishedNeverCreatesTheLedger(t *testing.T) {
	e := newEnv(t)

	released, err := e.ledger.ReleaseFinished([]string{"h"}, e.clock())

	if err != nil || len(released) != 0 {
		t.Fatalf("released = %+v, err = %v, want a clean no-op", released, err)
	}
	if _, serr := os.Stat(filepath.Join(e.dir, "ledger.json")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("ledger.json stat error = %v, want it absent", serr)
	}
}

func TestEntryJoinedByMatchesTheSessionTheCountingRuleJoins(t *testing.T) {
	e := newEnv(t)
	entry, _ := e.confirmed(KindImplement, "o/a", 7)
	inv := e.inv(live(entry.Window, entry.Dir))
	paneInv := Inventory{testSocket: {Complete: true, ReadAt: e.clock(), Windows: []Window{{Name: entry.Window, Dir: entry.Dir, PaneIDs: []string{"%9"}}}}}

	for _, tc := range []struct {
		name string
		s    Session
		inv  Inventory
		want bool
	}{
		{"the same window name on the same socket", Session{Socket: testSocket, Window: entry.Window}, nil, true},
		{"a pane the inventory places in the entry's window", Session{Socket: testSocket, PaneID: "%9"}, paneInv, true},
		{"a pane the inventory does not place in the window", Session{Socket: testSocket, PaneID: "%9"}, inv, false},
		{"another socket", Session{Socket: "/other", Window: entry.Window}, nil, false},
		{"another window name", Session{Socket: testSocket, Window: "8-implement"}, nil, false},
		{"a done session joins like a running one", Session{Socket: testSocket, Window: entry.Window, Done: true}, nil, true},
	} {
		if got := entry.JoinedBy(tc.s, tc.inv); got != tc.want {
			t.Errorf("%s: JoinedBy = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// -- Herdr Core entries (#2045) ------------------------------------------------

func coreRequest(e *testEnv, ticket int, launchID string) Request {
	r := e.req(KindCIRepair, "o/a", ticket)
	r.Socket, r.LaunchID = CoreSocket, launchID
	r.Window = coreWindow(r)
	return r
}

// A Core request, confirmation and stored entry need a 32-hex launch ID, and a
// Core entry never turns into a tmux one.
func TestCoreEntryNeedsALaunchIDAndStaysCore(t *testing.T) {
	e := newEnv(t)
	bare := coreRequest(e, 1, coreLaunch)
	bare.Window = "1-ci-repair" // no probe can resolve it, so its slot would leak
	for _, r := range []Request{coreRequest(e, 1, ""), coreRequest(e, 1, "abc"), coreRequest(e, 1, strings.Repeat("G", 32)), bare} {
		if _, err := e.ledger.Admit(r); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Admit with launch ID %q, window %q = %v, want ErrInvalidRequest", r.LaunchID, r.Window, err)
		}
	}
	d, err := e.ledger.Admit(coreRequest(e, 1, coreLaunch))
	if err != nil || !d.Admitted || !ValidHolderID(d.Permit.HolderID) {
		t.Fatalf("Admit = %+v, %v; want a permit with a valid holder ID", d, err)
	}
	refused := []Confirmation{
		{Socket: CoreSocket, Window: "w"},
		{Socket: CoreSocket, Window: "w", LaunchID: "abc"},
		{Socket: testSocket, Window: "w", LaunchID: coreLaunch},
	}
	for _, c := range refused {
		if err := e.ledger.Confirm(d.Permit, c); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Confirm(%+v) = %v, want ErrInvalidRequest", c, err)
		}
	}
	if err := e.ledger.Confirm(d.Permit, Confirmation{Socket: CoreSocket, Window: "w", LaunchID: coreLaunch}); err != nil {
		t.Fatal(err)
	}
	snap, err := e.ledger.Peek()
	if err != nil || len(snap.Entries) != 1 || !snap.Entries[0].Core() {
		t.Fatalf("Peek = %+v, %v; want the one Core entry", snap.Entries, err)
	}
	if got := snap.Sockets(); len(got) != 0 {
		t.Errorf("Sockets() = %q; a Core entry names no tmux socket", got)
	}

	path := filepath.Join(e.dir, "ledger.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), coreLaunch, "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ledger.Peek(); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a stored Core entry without a launch ID reads as %v, want ErrCorrupt", err)
	}
}

// Adoption resets an entry to reserved, which is safe only for a worker seen
// dead, so a Core entry and a Core request never adopt.
func TestCoreEntryIsNeverAdopted(t *testing.T) {
	cases := []struct {
		name                  string
		heldSocket, newSocket string
	}{
		{"held on Core, tmux request", CoreSocket, testSocket},
		{"held on Core, Core request", CoreSocket, CoreSocket},
		{"held on tmux, Core request", testSocket, CoreSocket},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			held := coreRequest(e, 1, coreLaunch)
			held.Socket = tc.heldSocket
			if d, err := e.ledger.Admit(held); err != nil || !d.Admitted {
				t.Fatalf("seed: %+v, %v", d, err)
			}
			next := coreRequest(e, 1, coreLaunch)
			next.Socket, next.Adopt = tc.newSocket, true
			if d, err := e.ledger.Admit(next); err != nil || d.Admitted || d.Reason != ReasonWorkerReserved {
				t.Errorf("Admit = %+v, %v; want refused %q", d, err, ReasonWorkerReserved)
			}
		})
	}
}

// A finished-worker hint is unverified, so it never frees a Core slot.
func TestReleaseFinishedKeepsACoreEntry(t *testing.T) {
	e := newEnv(t)
	req := coreRequest(e, 1, coreLaunch)
	req.Kind = KindImplement
	req.Window = coreWindow(req)
	d, err := e.ledger.Admit(req)
	if err != nil || !d.Admitted {
		t.Fatalf("Admit = %+v, %v", d, err)
	}
	if err := e.ledger.Confirm(d.Permit, Confirmation{Socket: CoreSocket, Window: "w", LaunchID: coreLaunch}); err != nil {
		t.Fatal(err)
	}
	released, err := e.ledger.ReleaseFinished([]string{d.Permit.HolderID}, time.Now().Add(24*365*time.Hour))
	snap, perr := e.ledger.Peek()
	if err != nil || perr != nil || len(released) != 0 || len(snap.Entries) != 1 {
		t.Errorf("released %+v, entries %+v, %v, %v; want the Core entry kept", released, snap.Entries, err, perr)
	}
}

// -- Core terminal names by kind (#2122) --------------------------------------

// coreTerminal is the repository-scoped Core terminal name of a workflow, built
// here and not through coreWindow, which would make these tests circular.
func coreTerminal(repo string, ticket int, workflow string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo)))
	return fmt.Sprintf("%d-%s-%x", ticket, workflow, sum[:4])
}

// coreNamed is a Core request of kind for o/a#1 under window.
func (e *testEnv) coreNamed(kind Kind, window string) Request {
	r := e.req(kind, "o/a", 1)
	r.Socket, r.LaunchID, r.Window = CoreSocket, coreLaunch, window
	return r
}

func (e *testEnv) mustBeInvalid(req Request) {
	e.t.Helper()
	if d, err := e.ledger.Admit(req); !errors.Is(err, ErrInvalidRequest) {
		e.t.Errorf("Admit(%s, window %q) = %+v, %v; want ErrInvalidRequest", req.Kind, req.Window, d, err)
	}
	if held := e.held(); len(held) != 0 {
		e.t.Errorf("entries = %+v, want none", held)
	}
}

var dispatchKinds = []Kind{KindImplement, KindPlan, KindReplan, KindResume}

// Every dispatch kind runs the implement workflow, so its worker holds the slot
// under the implement terminal name.
func TestCoreDispatchKindsHoldTheImplementTerminalName(t *testing.T) {
	for _, kind := range dispatchKinds {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.mustAdmit(e.coreNamed(kind, coreTerminal("o/a", 1, "implement")))
		})
	}
}

func TestCoreDispatchKindsAreRefusedUnderTheirOwnName(t *testing.T) {
	for _, kind := range []Kind{KindPlan, KindReplan, KindResume} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.mustBeInvalid(e.coreNamed(kind, coreTerminal("o/a", 1, string(kind))))
		})
	}
}

// A repair runs its own workflow, under that name only.
func TestCoreRepairKindsKeepTheirOwnTerminalName(t *testing.T) {
	for _, kind := range []Kind{KindCIRepair, KindMergeRepair, KindBabysitReview} {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.mustBeInvalid(e.coreNamed(kind, coreTerminal("o/a", 1, "implement")))
			e.mustAdmit(e.coreNamed(kind, coreTerminal("o/a", 1, string(kind))))
		})
	}
}

// An unknown kind must not read as implement: a caller comparing workflows would
// accept it.
func TestKindWorkflowOfAnUnknownKindIsEmpty(t *testing.T) {
	for _, kind := range []Kind{"", "refine", "bogus"} {
		if got := kind.Workflow(); got != "" {
			t.Errorf("Kind(%q).Workflow() = %q, want empty", kind, got)
		}
	}
}

func TestCoreRefusesAnotherRepositorysImplementName(t *testing.T) {
	for _, kind := range dispatchKinds {
		t.Run(string(kind), func(t *testing.T) {
			e := newEnv(t)
			e.mustBeInvalid(e.coreNamed(kind, coreTerminal("o/b", 1, "implement")))
		})
	}
}

// -- daily quota, launch mark, run handles and handoff marks (#2051) ----------

const testHandle = "0123456789abcdef"

func dailyLimit(n int) *int { return &n }

// charged is a request that asks for a daily-quota unit.
func (e *testEnv) charged(kind Kind, repo string, ticket int) Request {
	r := e.req(kind, repo, ticket)
	r.DailyLimit = dailyLimit(10)
	return r
}

func (e *testEnv) wantCounts(slots, units int) {
	e.t.Helper()
	s := e.snapshot()
	if len(s.Entries) != slots || s.Quota.Used != units {
		e.t.Fatalf("slots = %d, units = %d; want %d and %d", len(s.Entries), s.Quota.Used, slots, units)
	}
}

func (e *testEnv) mark(p Permit) {
	e.t.Helper()
	if err := e.ledger.MarkLaunch(p); err != nil {
		e.t.Fatalf("MarkLaunch: %v", err)
	}
}

func (e *testEnv) release(p Permit) {
	e.t.Helper()
	if err := e.ledger.Release(p); err != nil {
		e.t.Fatalf("Release: %v", err)
	}
}

func (e *testEnv) setNow(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = now
}

// failSync makes every directory sync fail until the returned func is called.
func (e *testEnv) failSync() (restore func()) {
	prev := e.ledger.store.syncDir
	e.ledger.store.syncDir = func(string) error { return errors.New("sync failed") }
	return func() { e.ledger.store.syncDir = prev }
}

// coreWorker reserves and marks a charged Core dispatch worker.
func (e *testEnv) coreWorker(ticket int) Permit {
	e.t.Helper()
	r := coreRequest(e, ticket, coreLaunch)
	r.Kind = KindImplement
	r.Window, r.DailyLimit = coreWindow(r), dailyLimit(10)
	p := e.mustAdmit(r)
	e.mark(p)
	return p
}

func (e *testEnv) confirmHandle(p Permit, handle string) error {
	return e.ledger.Confirm(p, Confirmation{Socket: CoreSocket, Window: p.Window, LaunchID: coreLaunch, RunHandle: handle})
}

// confirmedCoreWorker is coreWorker 1, confirmed with testHandle.
func (e *testEnv) confirmedCoreWorker() Permit {
	e.t.Helper()
	p := e.coreWorker(1)
	if err := e.confirmHandle(p, testHandle); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func TestOneWriteReservesTheSlotAndTheUnit(t *testing.T) {
	e := newEnv(t)
	seedQuota(t, e.dir, e.todayQuotaFile(0))
	e.mustAdmit(e.req(KindCIRepair, "o/a", 9)) // the ledger exists
	writes := 0
	e.ledger.store.syncDir = func(string) error { writes++; return nil }

	e.mustAdmit(e.charged(KindImplement, "o/a", 1))

	s := e.snapshot()
	today := day(e.clock())
	if writes != 1 || s.Quota != (LedgerQuota{Imported: true, Day: today, Used: 1}) || s.Quota.UsedOn(e.clock()) != 1 {
		t.Fatalf("writes = %d, quota = %+v; want one write charging one unit", writes, s.Quota)
	}
	if got := s.Entries[1]; got.UnitDay != today || got.LaunchMarked || got.State != StateReserved {
		t.Fatalf("entry = %+v, want a reserved, unmarked entry holding today's unit", got)
	}
}

func TestUnitStaysChargedWhenTheLauncherDiesAfterTheSpawn(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	e.mark(p)
	e.killProc(testLauncher) // after the spawn, before Confirm

	e.reconcile(e.inv(live("1-implement", "/work/o/a")))
	e.wantCounts(1, 1)

	e.reconcile(e.inv())
	e.wantCounts(0, 1)
}

// The first recovery that sees neither launcher nor window keeps the unit only
// when the launch mark was written, whether it runs in Reconcile or in Admit.
func TestRecoveryOfADeadLauncherKeepsOnlyAMarkedUnit(t *testing.T) {
	cases := []struct {
		name             string
		marked, viaAdmit bool
		units            int
	}{
		{"dies before the launch mark", false, false, 0},
		{"dies before the launch mark, recovered by Admit", false, true, 0},
		{"dies between the mark and the spawn", true, false, 1},
		{"worker exits before any recovery saw it", true, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			if tc.marked {
				e.mark(p)
			}
			e.killProc(testLauncher)

			if !tc.viaAdmit {
				e.reconcile(e.inv())
				e.wantCounts(0, tc.units)
				return
			}
			e.setProc(7, "1")
			next := e.req(KindCIRepair, "o/b", 9)
			next.Launcher, next.Obs.Inventory = 7, e.inv()
			e.mustAdmit(next)
			e.wantCounts(1, tc.units)
		})
	}
}

func TestReleaseOfAReservedEntryReturnsTheUnitMarkedOrNot(t *testing.T) {
	for name, marked := range map[string]bool{"unmarked": false, "marked": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.mustAdmit(e.charged(KindImplement, "o/a", 2))
			p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			if marked {
				e.mark(p)
			}
			e.release(p)
			e.wantCounts(1, 1)
			e.release(p)
			e.wantCounts(1, 1)
		})
	}
}

// Confirmed means the launch happened, so Release frees the slot alone, and
// repeating either operation changes no count.
func TestRepeatedConfirmAndReleaseChangeNoCount(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	e.mark(p)
	for range 2 {
		e.confirm(p)
		e.wantCounts(1, 1)
	}
	for range 2 {
		e.release(p)
		e.wantCounts(0, 1)
	}
}

func TestConfirmedEntryKeepsItsUnitWhenReconcileOrReleaseFinishedFreesIt(t *testing.T) {
	free := map[string]func(*testEnv, Permit){
		"Reconcile": func(e *testEnv, _ Permit) { e.reconcile(e.inv()) },
		"ReleaseFinished": func(e *testEnv, p Permit) {
			e.releaseFinished([]string{p.HolderID}, e.clock())
		},
	}
	for name, op := range free {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			e.mark(p)
			e.confirm(p)
			e.advance(time.Second)
			op(e, p)
			e.wantCounts(0, 1)
		})
	}
}

func TestReleaseAbsent(t *testing.T) {
	marked := func(e *testEnv, p Permit) Inventory { e.mark(p); return e.inv() }
	cases := []struct {
		name         string
		arrange      func(*testEnv, Permit) Inventory
		freed        bool
		slots, units int
	}{
		{"unmarked", func(e *testEnv, _ Permit) Inventory { return e.inv() }, true, 0, 0},
		{"marked", marked, true, 0, 1},
		{"live window", func(e *testEnv, p Permit) Inventory {
			e.mark(p)
			return e.inv(live("1-implement", "/work/o/a"))
		}, false, 1, 1},
		{"inventory read before the mark", func(e *testEnv, p Permit) Inventory {
			inv := e.inv()
			e.advance(time.Second)
			e.mark(p)
			return inv
		}, false, 1, 1},
		{"incomplete inventory", func(e *testEnv, _ Permit) Inventory {
			return Inventory{testSocket: {ReadAt: e.clock()}}
		}, false, 1, 1},
		{"another process's entry", func(e *testEnv, p Permit) Inventory {
			e.pid = 999
			return e.inv()
		}, false, 1, 1},
		{"confirmed entry", func(e *testEnv, p Permit) Inventory {
			e.mark(p)
			e.confirm(p)
			return e.inv()
		}, false, 1, 1},
		{"entry already gone", func(e *testEnv, p Permit) Inventory { e.release(p); return e.inv() }, false, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			freed, err := e.ledger.ReleaseAbsent(p, tc.arrange(e, p))
			if err != nil || freed != tc.freed {
				t.Fatalf("ReleaseAbsent = %v, %v; want %v", freed, err, tc.freed)
			}
			e.wantCounts(tc.slots, tc.units)
		})
	}
}

func TestConfirmNeedsTheLaunchMarkOfAnEntryHoldingAUnit(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	before := e.readLedger()

	err := e.ledger.Confirm(p, Confirmation{Socket: testSocket, Window: "1-implement", Dir: "/work/o/a"})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Confirm = %v, want ErrInvalidRequest", err)
	}
	if got := e.held(); got[0].State != StateReserved || e.readLedger() != before {
		t.Fatalf("entry = %+v, want it left reserved", got[0])
	}
}

func TestMarkLaunch(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	e.advance(time.Second)
	e.mark(p)
	e.mark(p) // a retry after a failed sync writes again
	if got := e.held()[0]; !got.LaunchMarked || !got.UpdatedAt.Equal(e.clock()) {
		t.Fatalf("entry = %+v, want marked and updated now", got)
	}
	e.confirm(p)

	refused := map[string]struct {
		permit Permit
		want   error
	}{
		"confirmed entry":        {p, ErrInvalidRequest},
		"entry no longer stored": {Permit{HolderID: "gone"}, ErrNotHeld},
	}
	before := e.readLedger()
	for name, tc := range refused {
		if err := e.ledger.MarkLaunch(tc.permit); !errors.Is(err, tc.want) {
			t.Errorf("%s: MarkLaunch = %v, want %v", name, err, tc.want)
		}
		if e.readLedger() != before {
			t.Errorf("%s: the ledger was written", name)
		}
	}

	_, _, dir := storeDirs(t)
	if err := NewLedger(dir, Options{}).MarkLaunch(p); !errors.Is(err, ErrNotHeld) {
		t.Errorf("MarkLaunch on an absent ledger = %v, want ErrNotHeld", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("MarkLaunch created the store: %v", err)
	}
}

func TestRemovingAnEntryWithoutAUnitNeverLowersTheCount(t *testing.T) {
	for name, req := range map[string]func(*testEnv) Request{
		"repair":    func(e *testEnv) Request { return e.charged(KindCIRepair, "o/a", 2) },
		"quota off": func(e *testEnv) Request { return e.req(KindImplement, "o/a", 2) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			p := e.mustAdmit(req(e))
			if got := e.held()[1]; got.UnitDay != "" {
				t.Fatalf("entry = %+v, want no unit", got)
			}
			e.release(p)
			e.wantCounts(1, 1)
		})
	}
	for _, schema := range []string{"1", "2"} {
		t.Run("schema "+schema+" entry", func(t *testing.T) {
			e := newEnv(t)
			old := strings.Replace(entryV1, `"confirmed"`, `"reserved"`, 1)
			e.writeLedger(`{"schema":` + schema + `,"entries":[` + old + `],"waits":[]}`)
			e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			e.release(Permit{HolderID: "h"})
			e.wantCounts(1, 1)
		})
	}
}

func TestAUnitBelongsToTheDayItWasReservedOn(t *testing.T) {
	for name, days := range map[string][2]time.Time{
		"midnight passes": {day1Evening, day2Start},
		"clock set back":  {day2Start, day1Evening},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.setNow(days[0])
			first := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			e.setNow(days[1])
			if got := e.snapshot().Quota.UsedOn(e.clock()); got != 0 {
				t.Fatalf("UsedOn the other day = %d, want 0", got)
			}
			second := e.mustAdmit(e.charged(KindImplement, "o/a", 2))
			e.wantCounts(2, 1)

			e.release(first)
			e.wantCounts(1, 1)
			e.release(second)
			e.wantCounts(0, 0)
		})
	}
}

func TestARefusalWritesNeitherSlotNorUnit(t *testing.T) {
	cases := []struct {
		reason string
		edit   func(*testEnv, *Request)
	}{
		{ReasonWorkerReserved, func(_ *testEnv, r *Request) { r.Ticket = 1; r.Repo = "o/a" }},
		{ReasonBranchWriter, func(_ *testEnv, r *Request) { r.Repo, r.Branch = "o/a", "b" }},
		{ReasonRepoCap, func(_ *testEnv, r *Request) { r.Repo = "o/a"; r.Limits.Repos = map[string]int{"o/a": 2} }},
		{ReasonMachineCap, func(_ *testEnv, r *Request) { r.Limits.Machine = 2 }},
		{ReasonRepairReserve, func(_ *testEnv, r *Request) { r.Limits.RepairReserve = 1 }},
		{ReasonDailyQuota, func(_ *testEnv, r *Request) { r.DailyLimit = dailyLimit(1) }},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			e := newEnv(t)
			e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			repair := e.req(KindCIRepair, "o/a", 2)
			repair.Branch = "b"
			e.mustAdmit(repair)
			before := e.readLedger()

			r := e.charged(KindImplement, "o/z", 3)
			tc.edit(e, &r)
			e.mustRefuse(r, tc.reason)

			if after := e.readLedger(); after != before {
				t.Fatalf("a refusal changed the ledger:\n%s\n%s", before, after)
			}
		})
	}
}

// Admit also saves when it only released an entry; the import must not ride on
// that write.
func TestARefusalThatReleasesAnEntryDoesNotPersistTheImport(t *testing.T) {
	e := newEnv(t)
	e.mustAdmit(e.req(KindImplement, "o/a", 1))
	seedQuota(t, e.dir, e.todayQuotaFile(5))
	e.killProc(testLauncher)
	r := e.charged(KindImplement, "o/a", 2)
	r.DailyLimit, r.Launcher, r.Obs.Inventory = dailyLimit(5), 7, e.inv()

	e.mustRefuse(r, ReasonDailyQuota)

	if s := e.snapshot(); len(s.Entries) != 0 || s.Quota != (LedgerQuota{}) {
		t.Fatalf("ledger = %+v, want the dead entry released and nothing imported", s)
	}
}

func TestDailyLimit(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []Kind{KindImplement, KindPlan, KindReplan, KindResume} {
		r := e.req(kind, "o/a", 1)
		r.DailyLimit = dailyLimit(0)
		e.mustRefuse(r, ReasonDailyQuota)

		r.Limits.Machine = 0
		e.mustRefuse(r, ReasonMachineCap) // a cap wins over the quota
		r.Limits.Machine, r.Limits.Repos = 3, map[string]int{"o/a": 0}
		e.mustRefuse(r, ReasonRepoCap)
	}
	repair := e.req(KindCIRepair, "o/a", 2)
	repair.DailyLimit = dailyLimit(0)
	e.mustAdmit(repair)
	e.mustAdmit(e.req(KindImplement, "o/a", 3)) // unset: off
	if s := e.snapshot(); s.Quota != (LedgerQuota{}) || s.Entries[0].UnitDay != "" || s.Entries[1].UnitDay != "" {
		t.Fatalf("ledger = %+v, want no unit taken", s)
	}

	negative := e.req(KindImplement, "o/a", 4)
	negative.DailyLimit = dailyLimit(-1)
	if _, err := e.ledger.Admit(negative); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("Admit with a negative limit = %v, want ErrInvalidRequest", err)
	}
}

func TestTheUnitCountSaturatesAtTheStoredBound(t *testing.T) {
	e := newEnv(t)
	e.writeLedger(fmt.Sprintf(`{"schema":3,"entries":[],"waits":[],"quota":{"imported":true,"day":%q,"used":%d},"handoffs":[]}`, day(e.clock()), maxUsed))
	r := e.charged(KindImplement, "o/a", 1)
	r.DailyLimit = dailyLimit(math.MaxInt)
	e.mustAdmit(r)
	e.wantCounts(1, maxUsed)
}

func TestGroupOrWorldWritableLedgerAdmitsNothing(t *testing.T) {
	for _, mode := range []os.FileMode{0o620, 0o602} {
		t.Run(mode.String(), func(t *testing.T) {
			e := newEnv(t)
			const content = `{"schema":2,"entries":[],"waits":[]}`
			path := e.writeLedger(content)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := e.ledger.Admit(e.charged(KindImplement, "o/a", 1)); !errors.Is(err, ErrUntrusted) {
				t.Fatalf("Admit = %v, want ErrUntrusted", err)
			}
			if _, err := e.ledger.Peek(); !errors.Is(err, ErrUntrusted) {
				t.Errorf("Peek = %v, want ErrUntrusted", err)
			}
			if got := e.readLedger(); got != content {
				t.Errorf("ledger rewritten: %q", got)
			}
		})
	}
}

func TestMalformedRunHandleIsRefusedAndTheEntryStaysReserved(t *testing.T) {
	e := newEnv(t)
	p := e.coreWorker(1)
	for _, handle := range []string{"abc", testHandle[1:], testHandle + "0", "0123456789ABCDEF", strings.Repeat("g", 16)} {
		if err := e.confirmHandle(p, handle); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Confirm(%q) = %v, want ErrInvalidRequest", handle, err)
		}
	}
	err := e.ledger.Confirm(e.mustAdmit(e.req(KindImplement, "o/a", 2)), Confirmation{Socket: testSocket, Window: "w", RunHandle: testHandle})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("Confirm of a tmux entry with a handle = %v, want ErrInvalidRequest", err)
	}
	for _, got := range e.held() {
		if got.State != StateReserved || got.RunHandle != "" {
			t.Errorf("entry = %+v, want reserved with no handle", got)
		}
	}
}

func TestEntryWithARunHandleStoresItAndKeepsItsSlot(t *testing.T) {
	e := newEnv(t)
	p := e.coreWorker(1)
	for _, handle := range []string{testHandle, ""} { // an empty one keeps the stored one
		if err := e.confirmHandle(p, handle); err != nil {
			t.Fatalf("Confirm(%q): %v", handle, err)
		}
	}
	if got := e.held()[0]; got.RunHandle != testHandle || got.Confirmation().RunHandle != testHandle {
		t.Fatalf("entry = %+v, want the handle stored and carried", got)
	}
	e.advance(time.Second)

	e.reconcile(e.inv()) // a complete tmux inventory shows no window for it
	e.releaseFinished([]string{p.HolderID}, e.clock())
	if err := e.ledger.Release(p); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Release = %v, want ErrInvalidRequest", err)
	}
	e.wantCounts(1, 1)
}

// A stored run handle belongs to its launch: a confirmation for another launch
// must bring its own.
func TestConfirmForAnotherLaunchNeedsItsOwnRunHandle(t *testing.T) {
	e := newEnv(t)
	p := e.confirmedCoreWorker()
	before := e.readLedger()
	c := Confirmation{Socket: CoreSocket, Window: p.Window, LaunchID: strings.Repeat("b", 32)}
	if err := e.ledger.Confirm(p, c); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Confirm = %v, want ErrInvalidRequest", err)
	}
	if e.readLedger() != before {
		t.Fatal("a refused confirmation changed the ledger")
	}
	c.RunHandle = strings.Repeat("e", 16)
	if err := e.ledger.Confirm(p, c); err != nil {
		t.Fatalf("Confirm with its handle: %v", err)
	}
	if got := e.held()[0]; got.LaunchID != c.LaunchID || got.RunHandle != c.RunHandle {
		t.Errorf("entry = %+v, want the new launch and its handle", got)
	}
}

func TestHandOffOnlyMovesAFinishedDispatchWorkerWithAHandle(t *testing.T) {
	cases := map[string]func(*testEnv) (holder string, before time.Time){
		"unknown holder": func(e *testEnv) (string, time.Time) { return "nobody", e.clock() },
		"reserved entry": func(e *testEnv) (string, time.Time) { return e.coreWorker(1).HolderID, e.clock().Add(time.Hour) },
		"no handle": func(e *testEnv) (string, time.Time) {
			entry, _ := e.confirmed(KindImplement, "o/a", 1)
			return entry.HolderID, e.clock().Add(time.Hour)
		},
		"repair": func(e *testEnv) (string, time.Time) {
			p := e.mustAdmit(coreRequest(e, 1, coreLaunch))
			if err := e.confirmHandle(p, testHandle); err != nil {
				e.t.Fatal(err)
			}
			return p.HolderID, e.clock().Add(time.Hour)
		},
		"updated at the cutoff": func(e *testEnv) (string, time.Time) {
			return e.confirmedCoreWorker().HolderID, e.clock()
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.mustAdmit(e.req(KindImplement, "o/b", 9))
			holder, cutoff := arrange(e)
			before := e.readLedger()
			moved, err := e.ledger.HandOff(holder, cutoff)
			if err != nil || moved || e.readLedger() != before {
				t.Fatalf("HandOff = %v, %v; want nothing moved or written", moved, err)
			}
		})
	}
}

func TestHandoffMarkHoldsNoSlotAndIsRemovedWhenItsRunIsGone(t *testing.T) {
	e := newEnv(t)
	e.machine = 1
	p := e.confirmedCoreWorker()
	e.advance(time.Second)

	for i, want := range []bool{true, false} {
		moved, err := e.ledger.HandOff(p.HolderID, e.clock())
		if err != nil || moved != want {
			t.Fatalf("HandOff #%d = %v, %v; want %v", i+1, moved, err, want)
		}
	}
	e.wantCounts(0, 1)
	want := Handoff{Repo: "o/a", Ticket: 1, Kind: KindImplement, RunHandle: testHandle, HandedOffAt: e.clock()}
	if got := e.snapshot().Handoffs; len(got) != 1 || got[0] != want {
		t.Fatalf("handoffs = %+v, want %+v", got, want)
	}

	q := e.coreWorker(2)
	other := Handoff{Repo: "o/a", Ticket: 2, Kind: KindImplement, RunHandle: strings.Repeat("e", 16)}
	if err := e.confirmHandle(q, other.RunHandle); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Second)
	other.HandedOffAt = e.clock()
	if moved, err := e.ledger.HandOff(q.HolderID, e.clock()); err != nil || !moved {
		t.Fatalf("HandOff of the second worker = %v, %v; want moved", moved, err)
	}
	e.mustAdmit(e.req(KindImplement, "o/a", 1)) // the same ticket, on a one-slot host

	for range 2 {
		if err := e.ledger.DropHandoff(testHandle); err != nil {
			t.Fatalf("DropHandoff: %v", err)
		}
		if got := e.snapshot().Handoffs; len(got) != 1 || got[0] != other {
			t.Fatalf("handoffs = %+v, want only %+v", got, other)
		}
	}
}

func TestHandOffRefusesAFullMarkListAndKeepsTheSlot(t *testing.T) {
	e := newEnv(t)
	p := e.confirmedCoreWorker()
	snap := e.snapshot()
	mark := Handoff{Repo: "o/a", Ticket: 2, Kind: KindImplement, RunHandle: testHandle, HandedOffAt: e.clock()}
	seed := func(marks int) string {
		data, err := json.Marshal(ledgerState{Schema: ledgerSchema, Entries: snap.Entries, Waits: []Wait{},
			Quota: snap.Quota, Handoffs: slices.Repeat([]Handoff{mark}, marks)})
		if err != nil {
			t.Fatal(err)
		}
		e.writeLedger(string(data))
		return string(data)
	}
	full := seed(maxHandoffs)
	e.advance(time.Second)

	if moved, err := e.ledger.HandOff(p.HolderID, e.clock()); !errors.Is(err, ErrTooLarge) || moved {
		t.Fatalf("HandOff = %v, %v; want ErrTooLarge", moved, err)
	}
	if e.readLedger() != full {
		t.Fatal("a refused handoff changed the ledger")
	}
	seed(maxHandoffs + 1)
	if _, err := e.ledger.Peek(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Peek = %v, want ErrTooLarge", err)
	}
}

// The reservation is written but reported as failed: no permit, and recovery
// after the launcher died returns the unit because nothing was marked.
func TestFailedDirectorySyncOnAdmit(t *testing.T) {
	e := newEnv(t)
	// The ledger exists, so the failing sync is the one after the rename.
	e.release(e.mustAdmit(e.req(KindImplement, "o/b", 9)))
	restore := e.failSync()
	d, err := e.ledger.Admit(e.charged(KindImplement, "o/a", 1))
	if !errors.Is(err, ErrIO) || d != (Decision{}) {
		t.Fatalf("Admit = %+v, %v; want ErrIO and no permit", d, err)
	}
	restore()

	e.reconcile(e.inv())
	e.wantCounts(1, 1) // the launcher lives
	e.killProc(testLauncher)
	e.reconcile(e.inv())
	e.wantCounts(0, 0)
}

func TestReleaseAfterAFailedSyncOfTheLaunchMarkReturnsTheUnit(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	restore := e.failSync()
	if err := e.ledger.MarkLaunch(p); !errors.Is(err, ErrIO) {
		t.Fatalf("MarkLaunch = %v, want ErrIO", err)
	}
	restore()
	if !e.held()[0].LaunchMarked {
		t.Fatal("the mark was not applied")
	}
	e.release(p)
	e.wantCounts(0, 0)
}

// -- the Core an entry names (#2130) -----------------------------------------

// testEndpoint is the Core a test worker runs on. It holds "secret" so a test can
// tell that no error repeats it.
const testEndpoint = "/run/secret/herdr-a.sock"

// endpointRequest is a Core dispatch request that names its Core.
func endpointRequest(e *testEnv, ticket int, endpoint string) Request {
	r := coreRequest(e, ticket, coreLaunch)
	r.Kind = KindImplement
	r.Window, r.CoreEndpoint = coreWindow(r), endpoint
	return r
}

func TestCoreEndpointIsStoredAndSurvivesMarkLaunchAndConfirm(t *testing.T) {
	e := newEnv(t)
	req := endpointRequest(e, 1, testEndpoint)
	req.DailyLimit = dailyLimit(10)
	p := e.mustAdmit(req)

	check := func(step string) {
		t.Helper()
		if got := e.held()[0].CoreEndpoint; got != testEndpoint {
			t.Fatalf("after %s: coreEndpoint = %q, want %q", step, got, testEndpoint)
		}
	}
	check("Admit")
	e.mark(p)
	check("MarkLaunch")
	e.advance(time.Second)
	if err := e.confirmHandle(p, testHandle); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	check("Confirm")
}

func TestCoreEndpointAtTheByteBoundIsStored(t *testing.T) {
	e := newEnv(t)
	endpoint := "/" + strings.Repeat("a", 511)
	e.mustAdmit(endpointRequest(e, 1, endpoint))
	if got := e.held()[0].CoreEndpoint; got != endpoint {
		t.Fatalf("coreEndpoint = %d bytes, want the %d byte endpoint read back", len(got), len(endpoint))
	}
}

func TestAdmitRefusesACoreEndpointTheLedgerCouldNotTrust(t *testing.T) {
	cases := map[string]func(e *testEnv) Request{
		"relative":           func(e *testEnv) Request { return endpointRequest(e, 1, "secret/herdr.sock") },
		"doubled separator":  func(e *testEnv) Request { return endpointRequest(e, 1, "/run//secret.sock") },
		"parent element":     func(e *testEnv) Request { return endpointRequest(e, 1, "/run/x/../secret.sock") },
		"trailing separator": func(e *testEnv) Request { return endpointRequest(e, 1, "/run/secret.sock/") },
		"over 512 bytes":     func(e *testEnv) Request { return endpointRequest(e, 1, "/secret/"+strings.Repeat("a", 505)) },
		"control character":  func(e *testEnv) Request { return endpointRequest(e, 1, "/run/secret\n.sock") },
		"given for a tmux worker": func(e *testEnv) Request {
			r := e.req(KindImplement, "o/a", 1)
			r.CoreEndpoint = testEndpoint
			return r
		},
	}
	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			_, err := e.ledger.Admit(request(e))
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Admit = %v, want ErrInvalidRequest", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error %q repeats the endpoint", err)
			}
			if got := listDir(t, e.dir); len(got) != 0 {
				t.Fatalf("a refused request created %v", got)
			}
		})
	}
}

func TestSchemaThreeLedgerKeepsItsEntryMarkAndQuota(t *testing.T) {
	e := newEnv(t)
	const entry = `{"holderId":"h","kind":"implement","repo":"o/b","ticket":5,"branch":"","launcherPid":7,"launcherStart":"12","socket":"herdr-core","window":"w","dir":"/d","launchId":"` + coreLaunch + `","state":"confirmed","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:01Z","unitDay":"2026-11-20","launchMarked":true,"runHandle":"` + testHandle + `"}`
	const mark = `{"repo":"o/a","ticket":8,"kind":"implement","runHandle":"` + testHandle + `","handedOffAt":"2026-11-20T09:00:00Z"}`
	original := `{"schema":3,"entries":[` + entry + `],"waits":[],"quota":{"imported":true,"day":"2026-11-20","used":2},"handoffs":[` + mark + `]}`
	path := e.writeLedger(original)

	before := e.snapshot()
	if len(before.Entries) != 1 || before.Entries[0].CoreEndpoint != "" || len(before.Handoffs) != 1 || before.Handoffs[0].CoreEndpoint != "" {
		t.Fatalf("read = %+v, want one entry and one mark, both naming no Core", before)
	}
	if data, _ := os.ReadFile(path); string(data) != original {
		t.Fatalf("a read rewrote the schema 3 file: %s", data)
	}

	e.mustAdmit(e.req(KindImplement, "o/c", 1)) // the next write

	upgraded := e.readLedger()
	if !strings.HasPrefix(upgraded, `{"schema":4,`) {
		t.Fatalf("ledger after the write = %s, want schema 4", upgraded)
	}
	after := e.snapshot()
	if len(after.Entries) != 2 || after.Entries[0] != before.Entries[0] {
		t.Errorf("entries = %+v, want the schema 3 entry kept unchanged beside the new one", after.Entries)
	}
	if !slices.Equal(after.Handoffs, before.Handoffs) {
		t.Errorf("handoffs = %+v, want %+v kept", after.Handoffs, before.Handoffs)
	}
	if want := (LedgerQuota{Imported: true, Day: "2026-11-20", Used: 2}); after.Quota != want {
		t.Errorf("quota = %+v, want %+v kept", after.Quota, want)
	}
	if got := strings.Count(upgraded, `"coreEndpoint":""`); got != 3 {
		t.Errorf("ledger = %s, want an empty coreEndpoint on both entries and the mark", upgraded)
	}
}

func TestHandOffCopiesTheCoreEndpointToTheMark(t *testing.T) {
	e := newEnv(t)
	p := e.mustAdmit(endpointRequest(e, 1, testEndpoint))
	if err := e.confirmHandle(p, testHandle); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	e.advance(time.Second)

	if moved, err := e.ledger.HandOff(p.HolderID, e.clock()); err != nil || !moved {
		t.Fatalf("HandOff = %v, %v; want moved", moved, err)
	}
	want := Handoff{Repo: "o/a", Ticket: 1, Kind: KindImplement, RunHandle: testHandle, HandedOffAt: e.clock(), CoreEndpoint: testEndpoint}
	if got := e.snapshot().Handoffs; len(got) != 1 || got[0] != want {
		t.Fatalf("handoffs = %+v, want %+v", got, want)
	}
}

func TestMalformedCoreEndpointMakesTheLedgerCorrupt(t *testing.T) {
	const key = `,"coreEndpoint":"` + testEndpoint + `"`
	const entry = `{"holderId":"h","kind":"implement","repo":"o/b","ticket":5,"branch":"","launcherPid":7,"launcherStart":"12","socket":"herdr-core","window":"w","dir":"/d","launchId":"` + coreLaunch + `","state":"confirmed","createdAt":"2026-11-20T09:00:00Z","updatedAt":"2026-11-20T09:00:01Z","unitDay":"","launchMarked":false,"runHandle":""` + key + `}`
	const mark = `{"repo":"o/a","ticket":8,"kind":"implement","runHandle":"` + testHandle + `","handedOffAt":"2026-11-20T09:00:00Z"` + key + `}`
	file := func(schema int, entries, marks string) string {
		return fmt.Sprintf(`{"schema":%d,"entries":[%s],"waits":[],"quota":{"imported":false,"day":"","used":0},"handoffs":[%s]}`, schema, entries, marks)
	}
	// The unedited file is valid, so each case below fails for its own edit.
	t.Run("control", func(t *testing.T) {
		e := newEnv(t)
		e.writeLedger(file(4, entry, mark))
		snap := e.snapshot()
		if len(snap.Entries) != 1 || snap.Entries[0].CoreEndpoint != testEndpoint || len(snap.Handoffs) != 1 || snap.Handoffs[0].CoreEndpoint != testEndpoint {
			t.Fatalf("read = %+v, want the entry and the mark naming %q", snap, testEndpoint)
		}
	})

	edits := map[string]string{
		"missing":           ``,
		"null":              `,"coreEndpoint":null`,
		"a number":          `,"coreEndpoint":7`,
		"relative":          `,"coreEndpoint":"secret/herdr.sock"`,
		"doubled separator": `,"coreEndpoint":"/run//secret.sock"`,
		"parent element":    `,"coreEndpoint":"/run/x/../secret.sock"`,
		"over 512 bytes":    `,"coreEndpoint":"/secret/` + strings.Repeat("a", 505) + `"`,
		"control character": `,"coreEndpoint":"/run/secret\n.sock"`,
	}
	cases := map[string]string{
		"tmux entry with an endpoint":      file(4, strings.Replace(entry, `"socket":"herdr-core"`, `"socket":"s"`, 1), ""),
		"schema 3 entry with the endpoint": file(3, entry, ""),
		"schema 3 mark with the endpoint":  file(3, "", mark),
	}
	for name, edit := range edits {
		cases["entry: "+name] = file(4, strings.Replace(entry, key, edit, 1), "")
		cases["mark: "+name] = file(4, "", strings.Replace(mark, key, edit, 1))
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			path := e.writeLedger(content)
			_, err := e.ledger.Admit(e.req(KindImplement, "o/a", 1))
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Admit error = %v, want ErrCorrupt", err)
			}
			assertPathFree(t, err, e.dir)
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error %q repeats the endpoint", err)
			}
			if _, err := e.ledger.Peek(); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Peek error = %v, want ErrCorrupt", err)
			}
			if data, rerr := os.ReadFile(path); rerr != nil || string(data) != content {
				t.Fatalf("the unreadable ledger was rewritten: %q (%v), want it untouched", data, rerr)
			}
		})
	}
}

func TestValidHolderID(t *testing.T) {
	cases := map[string]bool{
		strings.Repeat("a1", 12): true,
		"":                       false,
		strings.Repeat("a", 23):  false,
		strings.Repeat("a", 25):  false,
		strings.Repeat("A", 24):  false,
		strings.Repeat("g", 24):  false,
	}
	for id, want := range cases {
		if got := ValidHolderID(id); got != want {
			t.Errorf("ValidHolderID(%q) = %v, want %v", id, got, want)
		}
	}
}
