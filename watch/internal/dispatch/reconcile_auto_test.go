package dispatch

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"
)

// A freshly started daemon can read GitHub and serve a snapshot before its
// tmux server exists. Even a zero grace period must not turn that into evidence
// of a missing plan, dead worker, or interrupted handoff.
func TestCombinedReconcileSessionIsolation(t *testing.T) {
	w := newCombinedWorld(t)
	cfg := w.cfgBoth()
	cfg.GracePeriod, cfg.RetryBudget, cfg.SessionMissingPasses = 0, 2, 3
	cfg.Repos[1].Session = "other"
	w.setIssues("o/r",
		combinedIssue(42, "Input Needed"), // local planned file would heal the escalation
		combinedIssue(43, "Working"),      // still in the snapshot
		combinedIssue(44, "Planned"),      // no local file
		combinedIssue(45, "Working", "Refined"),
		combinedIssue(46, "plan-invalid"),
		combinedIssue(47, "Working", "Input Needed"))
	w.setIssues("o/s", combinedIssue(7, "Planned", "Manual"), combinedIssue(44, "Planned"))
	ctrl := &sessionProbeController{t: t, live: map[string]bool{"other": true}}
	store, tracker := &memStore{}, newStallTracker()
	for pass := 1; pass <= 3; pass++ {
		mut := &fakeMutator{}
		h := runPassHalves(cfg, ctrl, mut, io.Discard, store, tracker)
		if h.DispatchErr != nil || h.ReconcileErr != nil {
			t.Fatalf("pass %d: dispatch %v, reconcile %v", pass, h.DispatchErr, h.ReconcileErr)
		}
		want := []labelEdit{{"o/s", 44, []string{"plan-invalid"}, []string{"Planned"}}}
		if !reflect.DeepEqual(mut.labelEdits, want) || len(mut.ensureCalls) != 1 || mut.ensureCalls[0].repo != "o/s" ||
			len(mut.comments) != 1 || mut.comments[0].repo != "o/s" || mut.comments[0].number != 44 {
			t.Fatalf("pass %d: only the live repo should have changed, got %+v", pass, mut)
		}
		if got := ticketKeys(h.Result.Failed); !slices.Equal(got, []string{"o/r#46", "o/s#44"}) {
			t.Errorf("pass %d: failures = %v, want the existing label and the live repo's new failure", pass, got)
		}
		if got := ticketKeys(h.Result.Escalated); !slices.Equal(got, []string{"o/r#42", "o/r#47"}) {
			t.Errorf("pass %d: escalations = %v, want both existing escalations", pass, got)
		}
		if got := tracker.records(); (pass < 3 && len(got) != 0) || (pass == 3 && (len(got) != 1 || got[0].Repo != "o/r")) {
			t.Errorf("pass %d: unexpected stall notices %+v", pass, got)
		}
	}
}

func TestCombinedReconcileMissingSessionPreservesRetryState(t *testing.T) {
	w := newCombinedWorld(t)
	cfg := w.cfgR
	cfg.GracePeriod, cfg.RetryBudget = time.Minute, 2
	w.setIssues("o/r", combinedIssue(44, "Working"), combinedIssue(45, "Working"))
	firstSeen := time.Now().Add(-time.Hour)
	store := &memStore{state: ReconcileState{
		Observations:  map[string]time.Time{"o/r#45": firstSeen},
		ApplyFailures: map[string]int{"o/r#44": 1, "o/r#45": 2},
		OOMBaselines:  map[string]map[string]int64{"o/r#45": {"docker/worker": 4}},
	}}
	ctrl := &sessionProbeController{t: t, live: map[string]bool{}}
	mut := &fakeMutator{}
	h := runPassHalves(cfg, ctrl, mut, io.Discard, store, nil)
	if h.ReconcileErr != nil || len(mut.callOrder) != 0 {
		t.Fatalf("missing session: error %v, mutations %+v", h.ReconcileErr, mut)
	}
	s := store.state
	if len(s.Observations) != 1 || !s.Observations["o/r#45"].Equal(firstSeen) ||
		s.ApplyFailures["o/r#44"] != 1 || s.ApplyFailures["o/r#45"] != 2 || s.OOMBaselines["o/r#45"]["docker/worker"] != 4 {
		t.Fatalf("a held pass must preserve pending state without starting a new observation: %+v", s)
	}

	// No Planned, Refined or Input Needed ticket would trigger a pickup probe.
	// A Working-only repository must still recover once its session returns.
	ctrl.live["test-session"] = true
	h = runPassHalves(cfg, ctrl, mut, io.Discard, store, nil)
	if h.ReconcileErr != nil || len(mut.labelEdits) != 1 || mut.labelEdits[0].number != 45 ||
		!slices.Equal(mut.labelEdits[0].remove, []string{"Working"}) || len(mut.comments) != 1 ||
		len(store.state.Observations) != 1 || store.state.Observations["o/r#44"].IsZero() {
		t.Fatalf("restored session: want #45 retried and #44 entering grace, got %+v, %+v, %v", mut, store.state, h.ReconcileErr)
	}
}

func TestCombinedReconcileDistinguishesFinishedFromUnreadable(t *testing.T) {
	w := newCombinedWorld(t)
	w.setIssues("o/s", combinedIssue(44, "In Review"))
	w.writeState("failn-r", "2") // neither half can list o/r
	stamp := time.Now().Add(-time.Hour)
	store := &memStore{state: ReconcileState{
		Observations:  map[string]time.Time{"o/r#44": stamp, "o/s#44": stamp},
		ApplyFailures: map[string]int{"o/r#44": 2, "o/r#45": 1, "o/s#44": 2},
		OOMBaselines:  map[string]map[string]int64{"o/r#44": {"docker/r": 4}, "o/s#44": {"docker/s": 2}},
	}}
	mut := &fakeMutator{}
	h := runPassHalves(w.cfgBoth(), &sessionProbeController{t: t}, mut, io.Discard, store, nil)
	if h.DispatchErr == nil || h.ReconcileErr == nil || len(mut.callOrder) != 0 {
		t.Fatalf("want collection failures without edits, got %+v", outcomeOf(h, mut, *w.spawned))
	}
	s := store.state
	if len(s.Observations) != 1 || !s.Observations["o/r#44"].Equal(stamp) || len(s.OOMBaselines) != 1 ||
		s.OOMBaselines["o/r#44"]["docker/r"] != 4 || !reflect.DeepEqual(s.ApplyFailures, map[string]int{"o/r#44": 2, "o/r#45": 1}) {
		t.Fatalf("want unreadable o/r retained and healthy o/s cleared: %+v", s)
	}
}

func TestCombinedReconcileRechecksBeforeEditing(t *testing.T) {
	w := newCombinedWorld(t)
	w.setIssues("o/r",
		combinedIssue(43, "Working"), // already live
		combinedIssue(44, "Working"), combinedIssue(45, "Planned"),
		combinedIssue(46, "Working"), combinedIssue(47, "Planned"),
		combinedIssue(48, "Planned", "bug"))
	asked := stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) {
		live := liveIssue{Labels: tk.Labels, Assignees: tk.Assignees, State: issueStateOpen}
		switch tk.Number {
		case 44:
			live.Assignees = []string{"teammate"}
		case 45:
			live.State = issueStateClosed
		case 46:
			live.Labels = []string{"In Review"}
		case 47:
			return liveIssue{}, errors.New("github unavailable")
		case 48:
			live.Labels = []string{"bug", "Planned"} // order is immaterial
		}
		return live, nil
	})
	stamp := time.Now().Add(-time.Hour)
	store := &memStore{state: ReconcileState{
		Observations:  map[string]time.Time{"o/r#44": stamp},
		ApplyFailures: map[string]int{"o/r#47": 1},
	}}
	mut := &fakeMutator{}
	h := runPassHalves(w.cfgR, fakeController{}, mut, io.Discard, store, nil)
	if !slices.Equal(*asked, []int{44, 45, 46, 47, 48}) || len(mut.labelEdits) != 1 || mut.labelEdits[0].number != 48 ||
		len(mut.comments) != 1 || mut.comments[0].number != 48 || !slices.Equal(ticketKeys(h.Result.Failed), []string{"o/r#48"}) ||
		len(h.Result.Recoveries) != 2 || h.Result.Recoveries[0].Ticket.Number != 48 || h.Result.Recoveries[1].Kind != RecoveryOrphanPlan ||
		!store.state.Observations["o/r#44"].Equal(stamp) || store.state.ApplyFailures["o/r#47"] != 1 {
		t.Fatalf("only unchanged #48 should be repaired: reads %v, state %+v, outcome %+v", *asked, store.state, outcomeOf(h, mut, *w.spawned))
	}
}

func TestCombinedReconcileRechecksEachEditAndEscalation(t *testing.T) {
	w := newCombinedWorld(t)
	w.cfgR.ApplyRetryBudget = 1
	w.setIssues("o/r", combinedIssue(44, "Planned"), combinedIssue(45, "Planned"))
	mut := &escalatingMutator{}
	asked := stubPrelaunchIssue(t, func(tk Ticket) (liveIssue, error) {
		live := liveIssue{Labels: tk.Labels, Assignees: tk.Assignees, State: issueStateOpen}
		// During the first failed edit a teammate takes both tickets.
		if len(mut.labelEdits) > 0 {
			live.Assignees = []string{"teammate"}
		}
		return live, nil
	})
	store := &memStore{}
	h := runPassHalves(w.cfgR, fakeController{}, mut, io.Discard, store, nil)
	if h.ReconcileErr == nil || !slices.Equal(*asked, []int{44, 44, 45}) || len(mut.labelEdits) != 1 ||
		mut.labelEdits[0].number != 44 || len(mut.comments) != 0 || len(h.Result.Failed) != 0 ||
		!reflect.DeepEqual(store.state.ApplyFailures, map[string]int{"o/r#44": 1}) {
		t.Fatalf("want only the original failed edit, no escalation: reads %v, edits %+v, failures %+v, state %+v, err %v",
			*asked, mut.labelEdits, h.Result.Failed, store.state, h.ReconcileErr)
	}
}

func TestCombinedReconcileNeedsPositiveSessionVerdict(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*combinedWorld, *sessionProbeController)
	}{
		{"unconfigured", func(w *combinedWorld, _ *sessionProbeController) { w.cfgR.Repos[0].Session = " " }},
		{"probe failed", func(_ *combinedWorld, c *sessionProbeController) {
			c.probeErrs = map[string]error{"test-session": errors.New("tmux timeout")}
		}},
		{"mode off", func(w *combinedWorld, _ *sessionProbeController) { w.cfgR.Repos[0].Mode = json.RawMessage(`"off"`) }},
		{"only reconcile could list issues", func(w *combinedWorld, _ *sessionProbeController) { w.writeState("failn-r", "1") }},
		{"dispatch stopped before probing", func(w *combinedWorld, _ *sessionProbeController) { w.writeState("user-fail", "1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCombinedWorld(t)
			w.setIssues("o/r", combinedIssue(44, "Planned"), combinedIssue(46, "dispatch-failed"))
			ctrl := &sessionProbeController{t: t, live: map[string]bool{"test-session": true}}
			tc.edit(w, ctrl)
			mut := &fakeMutator{}
			h := runPassHalves(w.cfgR, ctrl, mut, io.Discard, &memStore{}, newStallTracker())
			if len(mut.callOrder) != 0 || !slices.Equal(ticketKeys(h.Result.Failed), []string{"o/r#46"}) {
				t.Fatalf("only the existing failure should be visible: %+v", outcomeOf(h, mut, *w.spawned))
			}
		})
	}
}

func TestCombinedReconcileRequiresExclusiveAssignee(t *testing.T) {
	w := newCombinedWorld(t)
	w.setIssues("o/r",
		`{"number":44,"labels":[{"name":"Working"}],"assignees":[{"login":"teammate"}]}`,
		`{"number":45,"labels":[{"name":"Planned"}],"assignees":[]}`,
		`{"number":46,"labels":[{"name":"Working"}],"assignees":[{"login":"octocat"},{"login":"teammate"}]}`,
		`{"number":47,"labels":[{"name":"Planned"}],"assignees":[{"login":"OctoCat"}]}`)
	h, mut := w.runHalves(w.cfgR)
	if h.DispatchErr != nil || h.ReconcileErr != nil || len(mut.labelEdits) != 1 || mut.labelEdits[0].number != 47 ||
		len(mut.comments) != 1 || mut.comments[0].number != 47 || !slices.Equal(ticketKeys(h.Result.Failed), []string{"o/r#47"}) {
		t.Fatalf("only the current user's own ticket should be reconciled: %+v", outcomeOf(h, mut, *w.spawned))
	}
}
