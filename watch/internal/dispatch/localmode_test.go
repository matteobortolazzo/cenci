package dispatch

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

func TestLocalModeBindsEveryDispatchToTheSelectedClient(t *testing.T) {
	for _, tc := range []struct{ fields, wantAgent, wantHold string }{
		{`"mode":"off"`, "", "local mode off"},
		{`"mode":"auto"`, "", "invalid local mode"},
		{`"mode":null`, "", "invalid local mode"},
		{`"mode":""`, "", "invalid local mode"},
		{`"mode":"pr-only","agent":"codex"`, "", "codex unattended"},
		{`"mode":"eligible-automerge","agent":"opencode"`, "", "invalid local agent"},
		{`"mode":"pr-only","agent":"claude"`, "claude", ""},
		{`"mode":"eligible-automerge","agent":"claude"`, "claude", ""},
		{`"mode":"pr-only","agent":"claude","implementAgent":"codex"`, "codex", ""},
		{`"mode":"pr-only","agent":"codex","implementAgent":"codex"`, "codex", ""},
		{`"mode":"off","agent":"codex","implementAgent":"codex"`, "", "local mode off"},
		{`"mode":"pr-only","planAgent":"codex","implementAgent":"claude"`, "claude", ""},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			body := fmt.Sprintf(`{"dispatch":{"repos":[{"repo":"o/r","dir":"/repo","session":"test-session",%s}]}}`, tc.fields)
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			deps := dispatchableDeps(time.Now())
			deps.Tickets[0].Agent = "codex"
			spawned := ""
			stubRunFn(t, func(o run.Opts, _ run.Controller) error { spawned = o.Agent; return nil })
			decisions, err := applyDispatch(cfg, deps, fakeController{}, &fakeMutator{}, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(decisions) != 1 || spawned != tc.wantAgent || !strings.Contains(decisions[0].Reason, tc.wantHold) {
				t.Fatalf("spawned %q, decisions %+v; want agent %q, reason %q", spawned, decisions, tc.wantAgent, tc.wantHold)
			}
		})
	}
}

func TestSetupModesSurviveReloadAndUseDedicatedSessionForDispatch(t *testing.T) {
	t.Setenv("TMUX", "/personal,42,0")
	socketDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", socketDir)
	wantSocket := filepath.Join(socketDir, fmt.Sprintf("tmux-%d", os.Getuid()), "cenci")
	path := filepath.Join(t.TempDir(), "config.json")
	repoDir := t.TempDir()
	for _, mode := range []string{"off", "pr-only", "eligible-automerge", "off"} {
		reconcileCapacity(io.Discard)
		plan, err := PreviewSetup(path, SetupChoices{Identity: RepoIdentity{Repo: "o/r", Dir: repoDir}, Mode: mode, Agent: "claude", Capacity: 3, Session: "work", PlanRefined: true, Automerge: mode == "eligible-automerge"})
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.Apply(); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		spawns := spawnThroughRealRun(t)
		controller := &sessionProbeController{t: t, live: map[string]bool{"work": true}}
		decisions, err := applyDispatch(cfg, dispatchableDeps(time.Now()), controller, &fakeMutator{}, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "off" {
			if decisions[0].Reason != "local mode off" || len(*spawns) != 0 {
				t.Fatalf("off dispatched %+v", decisions)
			}
			continue
		}
		if len(*spawns) != 1 || (*spawns)[0].TmuxSocket != wantSocket || len(controller.windowSockets) != 1 || controller.windowSockets[0] != wantSocket || len(controller.hasSessionSockets) != 1 || controller.hasSessionSockets[0] != wantSocket {
			t.Fatalf("%s: launches=%+v window=%v probes=%v; want dedicated server %s", mode, *spawns, controller.windowSockets, controller.hasSessionSockets, wantSocket)
		}
	}
}

// Fresh processes use the same local setup file, just as a restarted daemon
// and detached supervisor do. Their workers share one real admission ledger.
func TestLocalSetupAcrossDispatchAndBabysitRestarts(t *testing.T) {
	w := newCrossWorld(t, 3)
	h := w.h
	setup := func(mode string, cap int) {
		t.Helper()
		plan, err := PreviewSetup(w.fleet, SetupChoices{Identity: RepoIdentity{Repo: h.repo, Dir: h.local}, Agent: "claude", Mode: mode, Capacity: cap, Session: chainFakeTmuxSession, PlanRefined: true, Automerge: mode == "eligible-automerge"})
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	assertCounts := func(workers, repairs int) {
		t.Helper()
		d, b := w.launched(t)
		if len(d) != workers || len(b) != repairs {
			t.Fatalf("dispatch=%v repairs=%v; want %d/%d", d, b, workers, repairs)
		}
	}
	setup("off", 3)
	// --config can select filters and caps independently. A second config
	// with a legacy repo entry must still honor this machine's revocation.
	if out := w.dispatchProc(t, w.dispatchConfig(t, 3, "alpha")).wait(t); !strings.Contains(out, "skip: local mode off") {
		t.Fatalf("alternate config: %s", out)
	}
	if out := w.dispatchProc(t, w.fleet).wait(t); !strings.Contains(out, "skip: local mode off") {
		t.Fatal(out)
	}
	if out := w.babysitProc(t).wait(t); !strings.Contains(out, "held: local mode off") {
		t.Fatal(out)
	}
	assertCounts(0, 0)
	setup("pr-only", 3)
	h.seedChecks(crossProcessPR, ghCheck{Bucket: "pass", Name: "build", State: "SUCCESS"})
	if out := w.babysitProc(t).wait(t); !strings.Contains(out, "held: local mode: pr-only") {
		t.Fatal(out)
	}
	w.dispatchProc(t, w.fleet).wait(t)
	h.seedChecks(crossProcessPR, ghCheck{Bucket: "fail", Name: "build", State: "FAILURE"})
	w.babysitProc(t).wait(t)
	assertCounts(1, 1)
	if n := len(w.entries(t)); n != 2 {
		t.Fatalf("expected 2 active workers before cap decrease, got %d", n)
	}
	setup("eligible-automerge", 1)
	h.seedIssue(202, "Beta", "", []string{"Refined", "beta"}, []string{"octocat"})
	out := w.dispatchProc(t, w.fleet).wait(t)
	if !strings.Contains(out, "repo concurrency cap reached") {
		t.Fatalf("lower cap: %s", out)
	}
	assertCounts(1, 1)
	if n := len(w.entries(t)); n != 2 {
		t.Fatalf("lowering the cap removed active workers: %d", n)
	}
	// A second clean PR on another branch has no live writer. Its otherwise
	// eligible merge verifies that the local opt-in reaches the mutation.
	h.seedIssue(300, "Granted second PR", chainSizedBody, []string{"In Review", "automerge:ok"}, []string{"octocat"})
	gitTest(t, h.local, "checkout", "-b", "other-branch")
	commitFile(t, h.local, "feature.txt", "fixture change")
	gitTest(t, h.local, "push", "origin", "other-branch")
	head := gitTest(t, h.local, "rev-parse", "HEAD")
	gitTest(t, h.local, "checkout", "main")
	h.seedPR(ghPR{Number: 301, HeadRefName: "other-branch", HeadRefOID: head, BaseRefName: "main", ClosingIssues: []int{300}, Mergeable: "MERGEABLE", ChangedFiles: 1, Files: []string{"feature.txt"}})
	h.seedChecks(301, ghCheck{Bucket: "pass", Name: "build", State: "SUCCESS"})
	if out := w.babysitProc(t, capacityPREnv+"=301").wait(t); !strings.Contains(out, "PR #301 merged") {
		t.Fatal(out)
	}
	setup("off", 1)
	if out := w.dispatchProc(t, w.fleet).wait(t); !strings.Contains(out, "skip: local mode off") {
		t.Fatal(out)
	}
	if out := w.babysitProc(t).wait(t); !strings.Contains(out, "held: local mode off") {
		t.Fatal(out)
	}
	assertCounts(1, 1)
}

func TestRevokedModeAfterDispatchCollectionPreventsAdmissionAndClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	configure := func(mode string) {
		t.Helper()
		body := fmt.Sprintf(`{"dispatch":{"repos":[{"repo":"o/r","mode":%q,"agent":"claude","session":"work"}]}}`, mode)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	configure("eligible-automerge")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	configure("off")
	failOnSpawn(t)
	mut := &fakeMutator{}
	decisions, err := applyDispatch(cfg, dispatchableDeps(time.Now()), fakeController{}, mut, false, io.Discard)
	if err != nil || len(decisions) != 1 || decisions[0].Reason != "local mode off" || len(mut.labelEdits) != 0 {
		t.Fatalf("err=%v decisions=%+v edits=%v", err, decisions, mut.labelEdits)
	}
}

func TestEligibleLocalModeStillRequiresIndependentGrants(t *testing.T) {
	for _, tc := range []struct {
		name, policy string
		grant        bool
		launch, hold string
	}{
		{"no committed lean planning", `{"planning":{"autonomy":"interactive"}}`, true, "dispatch", reasonAutonomyInteractive},
		{"no committed merge policy", `{"planning":{"autonomy":"lean"}}`, true, "babysit", "automerge policy absent"},
		{"no per-ticket grant", chainRepoConfigLean, false, "babysit", "ticket lacks automerge:ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCrossWorld(t, 3)
			if tc.policy != chainRepoConfigLean {
				w.h.commitAndPushConfig(tc.policy)
			}
			labels := []string{"In Review"}
			if tc.grant {
				labels = append(labels, "automerge:ok")
			}
			w.h.seedIssue(101, "PR ticket", "", labels, []string{"octocat"})
			w.h.seedChecks(crossProcessPR, ghCheck{Bucket: "pass", Name: "build", State: "SUCCESS"})
			plan, err := PreviewSetup(w.fleet, SetupChoices{Identity: RepoIdentity{Repo: w.h.repo, Dir: w.h.local}, Mode: "eligible-automerge", Agent: "claude", Capacity: 3, Session: chainFakeTmuxSession, PlanRefined: true, Automerge: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := plan.Apply(); err != nil {
				t.Fatal(err)
			}
			var output string
			if tc.launch == "dispatch" {
				output = w.dispatchProc(t, w.fleet).wait(t)
			} else {
				output = w.babysitProc(t).wait(t)
			}
			if !strings.Contains(output, tc.hold) {
				t.Fatalf("expected %q in %s", tc.hold, output)
			}
			dispatched, repairs := w.launched(t)
			if len(dispatched) != 0 || len(repairs) != 0 || w.h.world().PRs[crossProcessPR].State == "MERGED" {
				t.Fatalf("unexpected launch or merge; dispatched=%v repairs=%v", dispatched, repairs)
			}
		})
	}
}
