package dispatch

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// -- #1616: parent-with-open-sub-issues gate ----------------------------------

// parentGatePaths is the four pickup paths the gate must cover, each as the
// happy-path Inputs that dispatches today. Every path carries a trust entry or
// answer probe, so a parent that still skipped for the wrong reason would be
// visible.
var parentGatePaths = []struct {
	name   string
	inputs func() Inputs
	// dispatchReason is the reason the path dispatches with when the ticket is
	// not a parent.
	dispatchReason string
}{
	{"planning pickup of a Refined ticket", planningCandidateInputs, "plan — Refined, no plan file"},
	{"autonomous re-plan", staleReplanInputs, "re-plan — plan stale"},
	{"ordinary Planned launch", baseInputs, "dispatch"},
	{"Input Needed resume", resumeInputs, "resume — human answered"},
}

// TestDecideParentGate_EveryPickupPath pins the headline contract: a ticket
// with at least one open native sub-issue is skipped with its own reason on the
// planning, re-plan, Planned and resume paths, a ticket whose sub-issues are all
// closed is held with the default-hold reason (#1783, P2), and a ticket with no
// sub-issues decides exactly as today.
func TestDecideParentGate_EveryPickupPath(t *testing.T) {
	for _, p := range parentGatePaths {
		t.Run(p.name, func(t *testing.T) {
			baseline := Decide(p.inputs())
			if len(baseline) != 1 || baseline[0].Action != ActionDispatch || baseline[0].Reason != p.dispatchReason {
				t.Fatalf("baseline decisions = %+v, want one dispatch with reason %q", baseline, p.dispatchReason)
			}

			for _, c := range []struct{ open, total int }{{1, 1}, {1, 3}, {19, 19}} {
				in := p.inputs()
				in.Tickets[0].OpenSubIssues, in.Tickets[0].SubIssueTotal = c.open, c.total
				got := Decide(in)
				if len(got) != 1 || got[0].Action != ActionSkip || got[0].Reason != reasonParentOpenSubIssues {
					t.Errorf("%d open of %d sub-issues: decisions = %+v, want one skip %q", c.open, c.total, got, reasonParentOpenSubIssues)
				}
			}

			// All sub-issues closed (P2): a finished parent is held with its own
			// default-hold reason, distinct from the open-children one.
			for _, total := range []int{1, 6} {
				in := p.inputs()
				in.Tickets[0].OpenSubIssues, in.Tickets[0].SubIssueTotal = 0, total
				got := Decide(in)
				if len(got) != 1 || got[0].Action != ActionSkip || got[0].Reason != "default hold: parent with only closed sub-issues" {
					t.Errorf("%d closed sub-issues: decisions = %+v, want one skip %q", total, got, "default hold: parent with only closed sub-issues")
				}
			}

			// No sub-issues at all collects as total 0: byte-identical to the baseline.
			in := p.inputs()
			in.Tickets[0].OpenSubIssues, in.Tickets[0].SubIssueTotal = 0, 0
			if got := Decide(in); !reflect.DeepEqual(got, baseline) {
				t.Errorf("zero sub-issues decided %+v, want the baseline %+v", got, baseline)
			}
		})
	}
}

// TestDecideParentGate_ClosedChildrenHoldIsNotReleasedByAFilter: unlike a held
// label, the closed-children hold has no positive-filter release.
func TestDecideParentGate_ClosedChildrenHoldIsNotReleasedByAFilter(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].SubIssueTotal = 2
	in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: filterFrom(t, `{"labelsAny": ["Planned", "Manual", "Host", "Followup", "epic"]}`)}}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonParentClosedSubIssues, ""}})
	if reasonParentClosedSubIssues != "default hold: parent with only closed sub-issues" {
		t.Errorf("reasonParentClosedSubIssues = %q, want the documented text", reasonParentClosedSubIssues)
	}
}

// TestDecideParentGate_UnreadableStateHoldsEveryPickupPath pins the fail-closed
// outcome for a sub-issue read the collector could not interpret (mirroring the
// native blockedBy anomaly): the ticket is held with its own reason, distinct
// from the open-sub-issue one, on every path.
func TestDecideParentGate_UnreadableStateHoldsEveryPickupPath(t *testing.T) {
	for _, p := range parentGatePaths {
		t.Run(p.name, func(t *testing.T) {
			// P20: unreadable outranks both the open-children and the
			// closed-children holds, whatever counts the ticket carries.
			for _, c := range []struct{ open, total int }{{0, 0}, {0, 4}, {3, 5}} {
				in := p.inputs()
				in.Tickets[0].SubIssueStateUnreadable = true
				in.Tickets[0].OpenSubIssues, in.Tickets[0].SubIssueTotal = c.open, c.total
				assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonSubIssueStateUnreadable, ""}})
			}
		})
	}
	if reasonSubIssueStateUnreadable == reasonParentOpenSubIssues {
		t.Fatal("the unreadable reason must be distinct from the open-sub-issue reason")
	}
	if reasonParentOpenSubIssues != "parent with open sub-issues" {
		t.Errorf("reasonParentOpenSubIssues = %q, want the documented text", reasonParentOpenSubIssues)
	}
}

// TestDecideParentGate_OnlyPickupCandidatesReportIt: a parent that is not a
// pickup candidate keeps the reason it has today, because the gate sits after
// the board-state, ownership and plan-status gates.
func TestDecideParentGate_OnlyPickupCandidatesReportIt(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *Inputs)
		reason string
	}{
		{"not Planned", func(in *Inputs) { in.Tickets[0].Labels = nil }, "not Planned"},
		{"already Working", func(in *Inputs) { in.Tickets[0].Labels = []string{"Planned", "Working"} }, "already Working"},
		{"Blocked", func(in *Inputs) { in.Tickets[0].Labels = []string{"Planned", "Blocked"} }, "blocked"},
		{"open PR", func(in *Inputs) { in.Tickets[0].HasOpenPR = true }, "open PR exists"},
		{"unassigned", func(in *Inputs) { in.Tickets[0].Assignees = nil }, "unassigned"},
		{"assigned to someone else", func(in *Inputs) { in.Tickets[0].Assignees = []string{"hubot"} }, "assigned to @hubot"},
		{"no plan file", func(in *Inputs) { in.Plans = nil }, "no plan file"},
		{"plan not ready", func(in *Inputs) { in.Plans[0].Status = "draft" }, "plan not ready"},
		{"main sync diverged", func(in *Inputs) { in.Tickets[0].MainSync = MainSyncDiverged }, "local main diverged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := baseInputs()
			in.Tickets[0].OpenSubIssues = 3
			in.Tickets[0].SubIssueTotal = 5
			in.Tickets[0].SubIssueStateUnreadable = true
			c.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, c.reason, ""}})
		})
	}
}

// TestDecideParentGate_ParentTakesNoSlotAndNoTrustEntry: a skipped parent never
// counts against the concurrency cap (a later ticket still dispatches at cap 1)
// and, on the planning path, is skipped for being a parent even with an empty
// trust map rather than as an unprobed trust candidate.
func TestDecideParentGate_ParentTakesNoSlotAndNoTrustEntry(t *testing.T) {
	in := planningCandidateInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 41, Labels: []string{"Refined"}, Assignees: []string{"octocat"}, OpenSubIssues: 2},
		{Repo: "o/r", Number: 42, Labels: []string{"Refined"}, Assignees: []string{"octocat"}},
	}
	in.PlanningTrust = trustedPlanning("o/r#42")
	got := Decide(in)
	if len(got) != 2 || got[0].Reason != reasonParentOpenSubIssues || got[1].Action != ActionDispatch {
		t.Fatalf("decisions = %+v, want #41 skipped as a parent and #42 dispatched", got)
	}
}

// TestResolvePlanningTrust_ParentIsNotProbed: a parent is not a planning trust
// candidate, so the probe spends no comment read or permission lookup on it,
// on either the fresh-pickup or the re-plan path.
func TestResolvePlanningTrust_ParentIsNotProbed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *Inputs)
	}{
		{"fresh planning pickup", func(in *Inputs) {}},
		{"stale re-plan", func(in *Inputs) {
			in.Tickets[0].Labels = []string{"Planned"}
			in.Plans = []Plan{{Repo: "o/r", TicketID: 42, Status: "planned", CommitsBehind: 10}}
		}},
	}
	parents := []struct {
		name        string
		open, total int
	}{
		{"open sub-issues", 1, 1},
		{"only closed sub-issues (#1783)", 0, 2},
	}
	for _, c := range cases {
		for _, parent := range parents {
			t.Run(c.name+"/"+parent.name, func(t *testing.T) {
				f := installTrustFakeGH(t)
				tk := trustCandidate(42)
				tk.OpenSubIssues, tk.SubIssueTotal = parent.open, parent.total
				in := trustInputs(tk)
				c.mutate(&in)
				got := resolvePlanningTrust(in, &bytes.Buffer{})
				if calls := f.calls(t); len(calls) != 0 {
					t.Errorf("made gh calls %q, want zero for a parent", calls)
				}
				if _, ok := got["o/r#42"]; ok {
					t.Errorf("o/r#42 got a trust entry %+v, want none for a parent", got["o/r#42"])
				}
			})
		}
	}
}

// -- collector ----------------------------------------------------------------

// TestCollectRepoTickets_SubIssuesSummaryShapes covers every shape of the
// `subIssuesSummary` key gh >= 2.94 emits on `gh issue list`, including the
// real {completed,percentCompleted,total} object observed from gh 2.106: open =
// total - completed, a missing key is "no sub-issues" (the blockedBy precedent:
// a gh that knows the field always sends it), and a null, non-object or
// inconsistent value is unreadable for that one ticket only, never a failure of
// the repo's collection.
func TestCollectRepoTickets_SubIssuesSummaryShapes(t *testing.T) {
	cases := []struct {
		number         int
		name           string
		summary        string // "" omits the key
		wantOpen       int
		wantTotal      int
		wantUnreadable bool
	}{
		{1, "open and closed children", `{"completed":1,"percentCompleted":50,"total":2}`, 1, 2, false},
		{2, "all children closed", `{"completed":6,"percentCompleted":100,"total":6}`, 0, 6, false},
		{3, "no children", `{"completed":0,"percentCompleted":0,"total":0}`, 0, 0, false},
		{4, "many open children", `{"completed":0,"percentCompleted":0,"total":19}`, 19, 19, false},
		{5, "key missing", ``, 0, 0, false},
		{6, "explicit null", `null`, 0, 0, true},
		{7, "string instead of object", `"oops"`, 0, 0, true},
		{8, "array instead of object", `[]`, 0, 0, true},
		{9, "completed above total", `{"completed":3,"total":2}`, 0, 0, true},
		{10, "negative total", `{"completed":0,"total":-1}`, 0, 0, true},
		{11, "negative completed", `{"completed":-1,"total":2}`, 0, 0, true},
		{12, "fractional total", `{"completed":0,"total":1.5}`, 0, 0, true},
		{13, "total missing", `{"completed":0}`, 0, 0, true},
		{14, "string total", `{"completed":0,"total":"2"}`, 0, 0, true},
	}
	issues := make([]string, 0, len(cases))
	for _, c := range cases {
		extra := ""
		if c.summary != "" {
			extra = `,"subIssuesSummary":` + c.summary
		}
		issues = append(issues, fmt.Sprintf(`{"number":%d,"title":"T%d","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}]%s}`, c.number, c.number, extra))
	}
	callLog := installMilestoneFakeGH(t, "["+strings.Join(issues, ",")+"]")

	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets returned %v; a malformed subIssuesSummary must never fail the repo's collection", err)
	}
	if len(tickets) != len(cases) {
		t.Fatalf("got %d tickets, want %d (a malformed summary must not drop its ticket)", len(tickets), len(cases))
	}
	byNumber := map[int]Ticket{}
	for _, tk := range tickets {
		byNumber[tk.Number] = tk
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tk, ok := byNumber[c.number]
			if !ok {
				t.Fatalf("ticket #%d missing", c.number)
			}
			if tk.OpenSubIssues != c.wantOpen || tk.SubIssueTotal != c.wantTotal || tk.SubIssueStateUnreadable != c.wantUnreadable {
				t.Errorf("OpenSubIssues=%d SubIssueTotal=%d SubIssueStateUnreadable=%v, want %d/%d/%v",
					tk.OpenSubIssues, tk.SubIssueTotal, tk.SubIssueStateUnreadable, c.wantOpen, c.wantTotal, c.wantUnreadable)
			}
			if !equalStrings(tk.Labels, []string{"Planned"}) || !equalStrings(tk.Assignees, []string{"octocat"}) {
				t.Errorf("a summary shape must not disturb the other fields: %+v", tk)
			}
		})
	}

	// One list call per repo carries the data: no per-ticket sub-issue lookup.
	var issueLists int
	for _, call := range readGHCalls(t, callLog) {
		switch {
		case strings.HasPrefix(call, "issue list "):
			issueLists++
			if !strings.Contains(call, ",subIssuesSummary ") {
				t.Errorf("issue list argv = %q, want subIssuesSummary in the --json fields", call)
			}
		case strings.HasPrefix(call, "api graphql"):
			// the open-PR inventory probe, unrelated to sub-issues
		default:
			t.Errorf("unexpected gh call %q: no per-ticket sub-issue lookup may be issued", call)
		}
	}
	if issueLists != 1 {
		t.Errorf("issue list ran %d times, want exactly one per repo", issueLists)
	}
}

// TestCollectRepoTickets_SubIssuesAreCollectedWithoutResolveDeps: the
// sub-issue read is not part of the dependency input resolveDeps switches off,
// and costs no call, so it is stamped on every collection.
func TestCollectRepoTickets_SubIssuesAreCollectedWithoutResolveDeps(t *testing.T) {
	installMilestoneFakeGH(t, `[{"number":5,"title":"T","body":"","subIssuesSummary":{"completed":0,"percentCompleted":0,"total":2}}]`)
	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, false, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	if len(tickets) != 1 || tickets[0].OpenSubIssues != 2 || tickets[0].SubIssueTotal != 2 {
		t.Fatalf("tickets = %+v, want one ticket with 2 open of 2 sub-issues", tickets)
	}
}

// TestCollectRepoTickets_SubIssuesAllClosedParentIsHeldByDecide is the collector
// to gate path end to end for a Planned ticket whose native sub-issues are all
// closed (#1783, P2): it is held with the closed-children default-hold reason,
// while a ticket with no sub-issues dispatches.
func TestCollectRepoTickets_SubIssuesAllClosedParentIsHeldByDecide(t *testing.T) {
	installMilestoneFakeGH(t, `[{"number":42,"title":"T","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}],"milestone":null,"subIssuesSummary":{"completed":2,"percentCompleted":100,"total":2}},`+
		`{"number":43,"title":"T","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}],"milestone":null,"subIssuesSummary":{"completed":0,"percentCompleted":0,"total":0}}]`)
	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	in := baseInputs()
	in.Tickets = tickets
	in.Plans = append(in.Plans, Plan{Repo: "o/r", Path: ".plans/43-x.md", TicketID: 43, Status: "planned", Sha256: testPlanSha})
	for i := range in.Tickets {
		in.Tickets[i] = authorized(in.Tickets[i])
	}
	assertDecisions(t, Decide(in), []wantDecision{
		{42, ActionSkip, "default hold: parent with only closed sub-issues", ""},
		{43, ActionDispatch, "dispatch", ""},
	})
}

// TestCollectRepoTickets_CollectedParentIsSkippedByDecide is the collector to
// gate path end to end for a Planned ticket with a planned plan: it dispatches
// without the sub-issue summary and is skipped as a parent with it.
func TestCollectRepoTickets_CollectedParentIsSkippedByDecide(t *testing.T) {
	installMilestoneFakeGH(t, `[{"number":42,"title":"T","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"octocat"}],"milestone":null,"subIssuesSummary":{"completed":1,"percentCompleted":50,"total":2}}]`)
	tickets, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err != nil {
		t.Fatalf("collectRepoTickets: %v", err)
	}
	in := baseInputs()
	in.Tickets = tickets
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonParentOpenSubIssues, ""}})
}

// TestCollectRepoTickets_OldGhRejectingSubIssuesFieldNamesTheUpgrade: a gh that
// rejects the sub-issues field fails the repo's collection with the same named,
// actionable error blockedBy produces (both fields arrived in gh 2.94.0), never
// a silent retry without the field that would dispatch parents.
func TestCollectRepoTickets_OldGhRejectingSubIssuesFieldNamesTheUpgrade(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf 'Unknown JSON field: "subIssuesSummary"\nAvailable fields:\n  assignees\n' >&2; exit 1 ;;
  *) exit 1 ;;
esac
`)
	_, err := collectRepoTickets(RepoConfig{Repo: "o/r"}, MainSyncSkipped, true, io.Discard, fetchRepo)
	if err == nil {
		t.Fatal("expected an error when gh does not know the sub-issues field")
	}
	for _, want := range []string{minGhVersionNativeDeps, "sub-issues"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must mention %q", err, want)
		}
	}
}
