package fleet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

func reserveForTest(t *testing.T, ledger *Ledger, j Job, candidates ...Candidate) Assignment {
	t.Helper()
	got, ok, err := ledger.Reserve(j, "", candidates)
	if !ok || err != nil || got.Job != j || got.State != Pending || !validID(got.LaunchID) {
		t.Fatalf("reserve %+v: got %+v, reserved=%t, err=%v", j, got, ok, err)
	}
	return got
}

func TestLedgerKeepsPendingAndActiveTicketsAcrossDisconnects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	ledger := NewLedger(dir)
	box := placementCandidate("box", "a", 1)
	spare := placementCandidate("spare", "b", 9)
	job := placementJob(42)
	a := reserveForTest(t, ledger, job, box)
	ledger = NewLedger(dir)
	if err := ledger.Release(a); err == nil {
		t.Fatal("released unresolved claim")
	}
	for _, state := range []string{Pending, Active} {
		if state == Active {
			if err := ledger.Settle(a, Active, "t3"); err != nil {
				t.Fatal(err)
			}
			a.State, a.Address = Active, "t3"
		}
		got, ok, err := ledger.Reserve(job, "", []Candidate{spare})
		if ok || err != nil || got != a {
			t.Fatalf("retry while %s: got %+v, reserved=%t, err=%v", state, got, ok, err)
		}
		changedAgent, changedWorkflow := job, job
		changedAgent.Agent, changedWorkflow.Workflow = "claude", "implement"
		for _, conflict := range []struct {
			job Job
			on  string
		}{{changedAgent, ""}, {changedWorkflow, ""}, {job, "spare"}} {
			if _, ok, err := ledger.Reserve(conflict.job, conflict.on, []Candidate{spare}); err == nil || ok {
				t.Fatalf("conflicting retry: reserved=%t, err=%v", ok, err)
			}
		}
	}
	if err := ledger.Release(a); err == nil {
		t.Fatal("released active claim")
	}
	if err := ledger.Settle(a, Active, "t3"); err != nil {
		t.Fatalf("matching acknowledgement was not idempotent: %v", err)
	}
	for _, tc := range [][2]string{{Active, "t4"}, {Active, "box/t3"}, {Pending, ""}, {Idle, "t3"}, {"done", ""}} {
		if err := ledger.Settle(a, tc[0], tc[1]); err == nil {
			t.Fatalf("accepted invalid outcome %q", tc)
		}
	}
	if got, err := ledger.List(); err != nil || len(got) != 1 || got[0] != a {
		t.Fatalf("invalid result changed claim: %+v, %v", got, err)
	}
	if err := ledger.Settle(a, Idle, ""); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Settle(a, Active, "t3"); err == nil {
		t.Fatal("late ack reactivated an exited worker")
	}
	if err := ledger.Release(a); err != nil {
		t.Fatal(err)
	}
	if b := reserveForTest(t, ledger, job, spare); b.Worker != "spare" {
		t.Fatalf("release retained a pin: %+v", b)
	}
}

func TestLedgerConcurrentControllersShareOneTicketAndLastSlot(t *testing.T) {
	for _, sameTicket := range []bool{true, false} {
		dir := filepath.Join(t.TempDir(), "cenci", "fleet")
		box := placementCandidate("box", "a", 1)
		if sameTicket {
			box.Worker.Slots = 8
		}
		start := make(chan struct{})
		results := make(chan bool, 8)
		for i := 1; i <= cap(results); i++ {
			go func() {
				job := placementJob(i)
				if sameTicket {
					job.Ticket = 42
				}
				<-start
				a, ok, err := NewLedger(dir).Reserve(job, "", []Candidate{box})
				if sameTicket || ok {
					if err != nil || a.Job != job {
						t.Errorf("same ticket=%t: %+v, %v", sameTicket, a, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "capacity") {
					t.Errorf("final slot refusal=%v", err)
				}
				results <- ok
			}()
		}
		close(start)
		count := 0
		for range cap(results) {
			if <-results {
				count++
			}
		}
		if assignments, err := NewLedger(dir).List(); err != nil || len(assignments) != 1 || count != 1 {
			t.Fatalf("same ticket=%t: %d admissions, %+v, err=%v", sameTicket, count, assignments, err)
		}
	}
}

func TestLedgerListsDistinctRepositoriesInOrderBeyondSmallStoreLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	ledger := NewLedger(dir)
	box := placementCandidate("box", "a", 30)
	var want []Assignment
	for i := 25; i >= 1; i-- {
		want = append(want, reserveForTest(t, ledger, placementJob(i), box))
	}
	other := placementJob(1)
	other.Repo = "acme/api"
	want = append(want, reserveForTest(t, ledger, other, box))
	slices.Reverse(want)
	if got, err := NewLedger(dir).List(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("list=%v, err=%v, want %v", got, err, want)
	}
	fi, err := os.Stat(filepath.Join(dir, "assignments.json"))
	if err != nil || fi.Size() <= 4096 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected private ledger over 4KiB: %v, %v", fi, err)
	}
}

func TestLedgerRejectsCorruptStateWithoutOverwriting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	ledger := NewLedger(dir)
	box := placementCandidate("box", "a", 3)
	a := reserveForTest(t, ledger, placementJob(4), box)
	dupTicket, dupLaunch, invalid, badAddress := a, a, a, a
	dupTicket.LaunchID = strings.Repeat("b", 32)
	dupLaunch.Ticket++
	invalid.ID = "bad-id"
	badAddress.State = Active
	marshal := func(assignments ...Assignment) []byte {
		data, err := json.Marshal(map[string]any{"schema": 1, "assignments": assignments})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	path := filepath.Join(dir, "assignments.json")
	for _, raw := range [][]byte{
		[]byte("{"), []byte(`{"schema":1,"assignments":null}`),
		[]byte(`{"schema":1,"assignments":[],"assignments":[]}`),
		[]byte(`{"schema":2,"assignments":[]}`), []byte(`{"schema":1,"assignments":[],"extra":false}`),
		marshal(a, dupTicket), marshal(a, dupLaunch), marshal(invalid), marshal(badAddress),
	} {
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ledger.Reserve(placementJob(2), "", []Candidate{box}); ok ||
			(!errors.Is(err, capacity.ErrCorrupt) && !errors.Is(err, capacity.ErrUnknownSchema)) {
			t.Fatalf("invalid state %s: reserved=%t, err=%v", raw, ok, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, raw) {
			t.Fatalf("invalid state overwritten: %q, err=%v", after, err)
		}
	}
}

func TestLedgerRejectsUnresolvedOrRedirectedState(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := NewLedger("fleet").List(); !errors.Is(err, capacity.ErrUnresolved) {
		t.Fatalf("relative path: %v, want ErrUnresolved", err)
	}
	path := filepath.Join(dir, "fleet")
	target := t.TempDir()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	box := placementCandidate("box", "a", 1)
	if _, ok, err := NewLedger(path).Reserve(placementJob(1), "", []Candidate{box}); ok || !errors.Is(err, capacity.ErrUntrusted) {
		t.Fatalf("symlinked state: reserved=%t, err=%v", ok, err)
	}
	if files, err := os.ReadDir(target); err != nil || len(files) != 0 {
		t.Fatalf("symlink target changed: %v, %v", files, err)
	}
}

func TestLedgerRefusesPlacementThatCannotRecordReceipt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	ledger := NewLedger(dir)
	box := placementCandidate("box", "a", 3)
	// Fill the file up to the exact size of a pending placement. Its
	// acknowledgement would add a terminal address beyond the read limit.
	snapshot := make([]Assignment, 65)
	for i := range snapshot {
		snapshot[i] = Assignment{Job: placementJob(i + 1), Worker: "box", ID: box.Worker.ID,
			Dir: "/srv/app", LaunchID: fmt.Sprintf("%032x", i+1), State: Idle}
	}
	snapshot[0].State = Pending
	data, err := json.Marshal(ledgerState{Schema: 1, Assignments: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	remaining := capacity.LedgerFileLimit - len(data)
	for i := 1; i < len(snapshot); i++ {
		pad := min(remaining, 4096-len(snapshot[i].Dir))
		snapshot[i].Dir += strings.Repeat("x", pad)
		remaining -= pad
	}
	if remaining != 0 {
		t.Fatal("fixture did not reach the read limit")
	}
	snapshot = snapshot[1:]
	data, err = json.Marshal(ledgerState{Schema: 1, Assignments: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if err := capacity.NewStore(dir).WriteFile("assignments.json", data); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Preview(placementJob(1), "", []Candidate{box}, snapshot); ok || !errors.Is(err, capacity.ErrTooLarge) {
		t.Errorf("unsettleable preview: reserved=%t, err=%v", ok, err)
	}
	if _, ok, err := ledger.Reserve(placementJob(1), "", []Candidate{box}); ok || !errors.Is(err, capacity.ErrTooLarge) {
		t.Errorf("unsettleable reservation: reserved=%t, err=%v", ok, err)
	}
}
