package fleet

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func placementCandidate(name, id string, slots int) Candidate {
	return Candidate{Worker: Worker{
		Name: name, ID: strings.Repeat(id, 32), Slots: slots, Agents: []string{"claude", "codex"},
		Repos: map[string]string{"acme/app": "/srv/app", "acme/api": "/src/api"},
	}}
}

func placementJob(ticket int) Job {
	return Job{Repo: "acme/app", Ticket: ticket, Agent: "codex", Workflow: "refine"}
}

func TestPlacementDryRunPicksMostFreeEligibleWorker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	ledger := NewLedger(dir)
	alpha := placementCandidate("alpha", "a", 3)
	beta := placementCandidate("beta", "b", 6)
	gamma := placementCandidate("gamma", "c", 2)
	otherRepo := placementCandidate("build", "d", 8)
	delete(otherRepo.Worker.Repos, "acme/app")
	otherAgent := placementCandidate("test", "e", 8)
	otherAgent.Worker.Agents = []string{"claude"}
	beta.Other = 2
	beta.Busy = []string{strings.Repeat("f", 32)}
	for _, tc := range []struct {
		on, want string
	}{
		{"", "alpha"}, // beta has equal free slots, but comes first in the inventory
		{"gamma", "gamma"},
		{"build", ""},
		{"test", ""},
		{"missing", ""},
	} {
		candidates := []Candidate{otherRepo, otherAgent, beta, gamma, alpha}
		got, ok, err := Preview(placementJob(3), tc.on, candidates, nil)
		if tc.want == "" {
			if err == nil || ok {
				t.Errorf("ineligible pin %q: reserved=%t, err=%v", tc.on, ok, err)
			}
		} else if err != nil || !ok || got.Worker != tc.want || got.Dir != "/srv/app" || got.State != Pending {
			t.Errorf("pin %q: got %+v, reserved=%t, err=%v, want %q", tc.on, got, ok, err, tc.want)
		}
	}
	beta.Other--
	if got, ok, err := Preview(placementJob(3), "", []Candidate{alpha, beta}, nil); err != nil || !ok || got.Worker != "beta" {
		t.Errorf("most free: got %+v, reserved=%t, err=%v", got, ok, err)
	}
	if got, err := ledger.List(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("dry run wrote assignments: %v, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run or list touched the state directory: %v", err)
	}
}

func TestPlacementCountsBusyAndUnconfirmedLaunchesOnce(t *testing.T) {
	ledger := NewLedger(filepath.Join(t.TempDir(), "cenci", "fleet"))
	box := placementCandidate("box", "a", 4)
	a := reserveForTest(t, ledger, placementJob(1), box)
	if err := ledger.Settle(a, Active, "t2"); err != nil {
		t.Fatal(err)
	}
	pending := reserveForTest(t, ledger, placementJob(2), box)
	other := reserveForTest(t, ledger, placementJob(3), placementCandidate("other", "b", 1))
	box.Busy = []string{a.LaunchID, strings.Repeat("d", 32)}
	box.Other = 1
	if got := box.Used([]Assignment{a, pending, other}); got != 4 {
		t.Fatalf("used=%d, want one launch, one pending, one external and one other", got)
	}
	if _, ok, err := ledger.Reserve(placementJob(4), "", []Candidate{box}); ok || err == nil {
		t.Fatalf("full worker: reserved=%t err=%v", ok, err)
	}
	if err := ledger.Settle(pending, Idle, ""); err != nil {
		t.Fatal(err)
	}
	reserveForTest(t, ledger, placementJob(4), box)
}

func TestPlacementPinsIdleTicketAcrossWorkflowChanges(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "fleet")
	box := placementCandidate("box", "a", 1)
	spare := placementCandidate("spare", "b", 10)
	ledger := NewLedger(dir)
	job := placementJob(42)
	a := reserveForTest(t, ledger, job, box)
	if err := ledger.Settle(a, Idle, ""); err != nil {
		t.Fatal(err)
	}
	ledger = NewLedger(dir)
	job.Workflow, job.Agent = "implement", "claude"
	wrongDir := placementCandidate("box", "a", 1)
	wrongDir.Worker.Repos[job.Repo] = "/another/checkout"
	for _, replacement := range []Candidate{
		placementCandidate("box", "c", 1), placementCandidate("renamed", "a", 1),
		wrongDir, {Worker: box.Worker, Other: 1},
	} {
		if _, ok, err := ledger.Reserve(job, "", []Candidate{spare, replacement}); err == nil || ok {
			t.Fatalf("lost pin for %+v: reserved=%t, err=%v", replacement, ok, err)
		}
	}
	if _, ok, err := ledger.Reserve(job, "spare", []Candidate{box, spare}); err == nil || ok {
		t.Fatalf("overrode pin: reserved=%t, err=%v", ok, err)
	}
	b := reserveForTest(t, ledger, job, box, spare)
	if b.Worker != "box" || b.LaunchID == a.LaunchID || b.Job != job {
		t.Fatalf("pinned workflow got %+v after %+v", b, a)
	}
	if err := ledger.Settle(a, Idle, ""); err == nil {
		t.Fatal("late exit affected the replacement")
	}
	if err := ledger.Release(a); err == nil {
		t.Fatal("stale generation released the replacement")
	}
	if got, err := ledger.List(); err != nil || len(got) != 1 || got[0] != b {
		t.Fatalf("replacement lost: %+v, %v", got, err)
	}
}

func TestPlacementPreviewUsesProjectedExitsWithoutMutatingSnapshot(t *testing.T) {
	ledger := NewLedger(filepath.Join(t.TempDir(), "cenci", "fleet"))
	box := placementCandidate("box", "a", 1)
	a := reserveForTest(t, ledger, placementJob(42), box)
	idle := a
	idle.State = Idle
	snapshot := []Assignment{idle}
	job := placementJob(42)
	job.Workflow = "implement"
	b, ok, err := Preview(job, "", []Candidate{box, placementCandidate("spare", "b", 9)}, snapshot)
	if !ok || err != nil || b.Worker != "box" || b.LaunchID == a.LaunchID || b.Job != job {
		t.Fatalf("projected placement: %+v, reserved=%t, err=%v", b, ok, err)
	}
	if got, err := ledger.List(); err != nil || len(got) != 1 || got[0] != a || snapshot[0] != idle {
		t.Fatalf("preview changed state: disk=%v, snapshot=%v, err=%v", got, snapshot, err)
	}
}
