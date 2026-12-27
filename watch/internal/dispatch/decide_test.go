package dispatch

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// testConfig has generous caps so no gate trips unless a case sets it.
// PipelineStageGate matches DefaultConfig()'s default-on value (#732) so the
// whole existing gate suite runs with the stage gate live; every existing
// test ticket is StageProbeAbsent (the zero value), which always passes the
// gate, so no existing expectation changes. PlanRefined is pinned to false
// (#828), matching DefaultConfig()'s default-deny value, so the whole
// existing gate suite runs with stage-aware pickup off -- every flag-on
// behavior is opted into explicitly per test. DailyQuota is left nil (off, like
// DefaultConfig(), #1566): a test that exercises the quota gate sets the limit
// and the Inputs.DailyQuota state explicitly, so no unrelated test touches the
// quota store.
func testConfig() Config {
	return Config{
		ConcurrencyCap:         10,
		NeedInputThreshold:     100,
		PlanStalenessTolerance: 5,
		DefaultAgent:           "claude",
		PipelineStageGate:      true,
		PlanRefined:            false,
	}
}

// quotaPtr returns a pointer to n, the Config.DailyQuota form of an explicit
// integer limit (#1566).
func quotaPtr(n int) *int { return &n }

// setQuota configures a daily quota of limit with used launches already read
// this pass: the settled state a quota-gate test starts from.
func setQuota(in *Inputs, limit, used int) {
	in.Config.DailyQuota = quotaPtr(limit)
	in.DailyQuota = DailyQuotaState{Read: true, Used: used}
}

// dispatchTestConfig extends testConfig with a single enrolled repo ("o/r")
// carrying a configured session (#927): the per-repo session gate skips every
// ActionDispatch decision for a repo with no configured/live session, so any
// applyDispatch/RunOnce test that expects a real spawn to happen must use
// this fixture instead of the bare testConfig() (which enrolls no repos at
// all). testConfig() itself is intentionally left unchanged -- it is also
// the fixture for the pure-engine suite and RunOnce's empty-pass test, both
// of which must keep exercising zero enrolled repos.
func dispatchTestConfig() Config {
	cfg := testConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Session: "test-session"}}
	return cfg
}

// leanAutonomy builds an Inputs.RepoAutonomy map granting repo the lean
// classification (#851): dispatch.planRefined alone is insufficient to
// authorize unattended planning/re-plan -- every existing PlanRefined: true
// fixture must also carry an explicit lean grant for its own repo to keep
// passing once the autonomy gate exists.
func leanAutonomy(repo string) map[string]RepoAutonomy {
	return map[string]RepoAutonomy{repo: RepoAutonomyLean}
}

func snapshot(running, needInput int, windows ...watch.WindowState) *watch.StateSnapshot {
	return &watch.StateSnapshot{
		Windows: windows,
		Summary: watch.StatusSummary{Running: running, NeedInput: needInput},
	}
}

// testPlanSha is the plan fingerprint in-memory fixture plans carry
// (Plan.Sha256) and authorized() binds its record to, so the pair reads as an
// approved, unchanged plan (#1464).
var testPlanSha = pipeline.PlanFingerprint("fixture plan bytes\n")

// authorized returns t carrying a recorded `lean` authorization bound to
// testPlanSha -- the fixture form of a plan Phase 1 approved unattended. The
// admission hold (#1464) is default-deny, so every in-memory ordinary Planned
// fixture that expects a dispatch below plan_approved needs it, together with
// a plan whose Sha256 is testPlanSha (see authorizedAll).
func authorized(t Ticket) Ticket {
	t.Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationLean, PlanSHA256: testPlanSha}
	t.AuthorizationProbe = AuthorizationProbeRecorded
	return t
}

// authorizedAll applies authorized to every ticket in place and stamps
// testPlanSha on every plan that has none -- for fixtures that build several
// Planned tickets and plans inline.
func authorizedAll(tickets []Ticket, plans []Plan) {
	for i := range tickets {
		tickets[i] = authorized(tickets[i])
	}
	for i := range plans {
		if plans[i].Sha256 == "" {
			plans[i].Sha256 = testPlanSha
		}
	}
}

// baseInputs is the happy path: one Planned ticket #42 with a planned, fresh,
// authorized plan and a reachable, idle daemon.
func baseInputs() Inputs {
	return Inputs{
		Tickets:     []Ticket{authorized(Ticket{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}})},
		Plans:       []Plan{{Repo: "o/r", Path: ".plans/42-x.md", TicketID: 42, Status: "planned", Sha256: testPlanSha}},
		Snapshot:    snapshot(0, 0),
		Budgets:     FloorProvider{},
		Now:         time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC),
		CurrentUser: "octocat",
		Config:      testConfig(),
	}
}

type wantDecision struct {
	number    int
	action    Action
	reason    string
	wantAgent string // asserted only when non-empty
}

func assertDecisions(t *testing.T, got []Decision, want []wantDecision) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d decisions, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Ticket.Number != w.number {
			t.Errorf("[%d] number = %d, want %d", i, g.Ticket.Number, w.number)
		}
		if g.Action != w.action {
			t.Errorf("[%d] #%d action = %q, want %q", i, w.number, g.Action, w.action)
		}
		if g.Reason != w.reason {
			t.Errorf("[%d] #%d reason = %q, want %q", i, w.number, g.Reason, w.reason)
		}
		if w.wantAgent != "" && g.Agent != w.wantAgent {
			t.Errorf("[%d] #%d agent = %q, want %q", i, w.number, g.Agent, w.wantAgent)
		}
		if w.action == ActionDispatch && g.Plan == nil {
			t.Errorf("[%d] #%d dispatch decision has nil Plan", i, w.number)
		}
	}
}

func TestHerdrObservationNeverControlsDispatch(t *testing.T) {
	in := baseInputs()
	in.Config.NeedInputThreshold, in.Config.ConcurrencyCap = 1, 1
	in.Snapshot.Herdr = &watch.HerdrView{Total: 2, Attention: 1, Machines: []watch.HerdrMachine{
		{Local: true, Name: "local", State: "connected", Total: 1, Agents: []watch.HerdrAgent{
			{Terminal: "t3", Name: "42-implement", Status: "working", Agent: "codex"},
		}},
		{Name: "box", State: "connected", Total: 1, Attention: 1, Agents: []watch.HerdrAgent{
			{Terminal: "box/t3", Name: "42-implement", Status: "blocked", Agent: "codex"},
		}},
	}}
	if sessions := sessionsOf(in.Snapshot); len(sessions) != 0 {
		t.Fatalf("unowned agents used worker slots: %+v", sessions)
	}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	in.Tickets[0].Authorization = pipeline.Authorization{}
	in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
	got := Decide(in)
	if len(got) != 1 || got[0].Action != ActionSkip {
		t.Fatalf("observations authorized pickup: %+v", got)
	}
}

func TestDecideGates(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   []wantDecision
	}{
		{
			name: "happy dispatch",
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name:   "not Planned",
			mutate: func(in *Inputs) { in.Tickets[0].Labels = nil },
			want:   []wantDecision{{42, ActionSkip, "not Planned", ""}},
		},
		{
			name:   "already Working",
			mutate: func(in *Inputs) { in.Tickets[0].Labels = []string{"Planned", "Working"} },
			want:   []wantDecision{{42, ActionSkip, "already Working", ""}},
		},
		{
			name:   "Blocked",
			mutate: func(in *Inputs) { in.Tickets[0].Labels = []string{"Planned", "Blocked"} },
			want:   []wantDecision{{42, ActionSkip, "blocked", ""}},
		},
		{
			name:   "open PR",
			mutate: func(in *Inputs) { in.Tickets[0].HasOpenPR = true },
			want:   []wantDecision{{42, ActionSkip, "open PR exists", ""}},
		},
		{
			name:   "unassigned",
			mutate: func(in *Inputs) { in.Tickets[0].Assignees = nil },
			want:   []wantDecision{{42, ActionSkip, "unassigned", ""}},
		},
		{
			name:   "assigned to another user",
			mutate: func(in *Inputs) { in.Tickets[0].Assignees = []string{"hubot"} },
			want:   []wantDecision{{42, ActionSkip, "assigned to @hubot", ""}},
		},
		{
			name:   "multiple assignees",
			mutate: func(in *Inputs) { in.Tickets[0].Assignees = []string{"octocat", "hubot"} },
			want:   []wantDecision{{42, ActionSkip, "multiple assignees", ""}},
		},
		{
			name:   "assignment comparison is case insensitive",
			mutate: func(in *Inputs) { in.Tickets[0].Assignees = []string{"OctoCat"} },
			want:   []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name:   "no plan",
			mutate: func(in *Inputs) { in.Plans = nil },
			want:   []wantDecision{{42, ActionSkip, "no plan file", ""}},
		},
		{
			name:   "plan not ready",
			mutate: func(in *Inputs) { in.Plans[0].Status = "draft" },
			want:   []wantDecision{{42, ActionSkip, "plan not ready", ""}},
		},
		{
			name:   "stale plan",
			mutate: func(in *Inputs) { in.Plans[0].CommitsBehind = 10 },
			want:   []wantDecision{{42, ActionSkip, "plan stale, re-plan", ""}},
		},
		{
			name:   "fresh at tolerance boundary dispatches",
			mutate: func(in *Inputs) { in.Plans[0].CommitsBehind = 5 },
			want:   []wantDecision{{42, ActionDispatch, "dispatch", ""}},
		},
		{
			name:   "daemon unreachable",
			mutate: func(in *Inputs) { in.Snapshot = nil },
			want:   []wantDecision{{42, ActionSkip, "daemon unreachable", ""}},
		},
		{
			name: "need-input pause",
			mutate: func(in *Inputs) {
				in.Config.NeedInputThreshold = 1
				in.Snapshot = snapshot(0, 1)
			},
			want: []wantDecision{{42, ActionSkip, "need-input pause", ""}},
		},
		{
			name: "concurrency cap reached",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
			},
			want: []wantDecision{{42, ActionSkip, "concurrency cap reached", ""}},
		},
		{
			name:   "daily quota reached",
			mutate: func(in *Inputs) { setQuota(in, 1, 1) },
			want:   []wantDecision{{42, ActionSkip, "daily quota reached", ""}},
		},
		{
			name:   "daily quota below the limit dispatches",
			mutate: func(in *Inputs) { setQuota(in, 2, 1) },
			want:   []wantDecision{{42, ActionDispatch, "dispatch", ""}},
		},
		{
			name:   "daily quota of zero pauses every dispatch",
			mutate: func(in *Inputs) { setQuota(in, 0, 0) },
			want:   []wantDecision{{42, ActionSkip, "daily quota reached", ""}},
		},
		{
			name: "daily quota unreadable blocks dispatch with the reason",
			mutate: func(in *Inputs) {
				in.Config.DailyQuota = quotaPtr(5)
				in.DailyQuota = DailyQuotaState{Unreadable: "quota state is corrupt"}
			},
			want: []wantDecision{{42, ActionSkip, "daily quota state unreadable: quota state is corrupt", ""}},
		},
		{
			name:   "daily quota set but never read is denied, not permissive",
			mutate: func(in *Inputs) { in.Config.DailyQuota = quotaPtr(5) },
			want:   []wantDecision{{42, ActionSkip, "daily quota state unreadable: not read this pass", ""}},
		},
		{
			name: "daily quota off ignores any state, even an unreadable one",
			mutate: func(in *Inputs) {
				in.DailyQuota = DailyQuotaState{Unreadable: "quota state is corrupt", Used: 999}
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", ""}},
		},
		{
			name: "quiet hours",
			mutate: func(in *Inputs) {
				in.Config.QuietHours = &QuietHours{StartHour: 22, EndHour: 7}
				in.Now = time.Date(2026, 7, 10, 23, 0, 0, 0, time.UTC)
			},
			want: []wantDecision{{42, ActionSkip, "quiet hours", ""}},
		},
		{
			name:   "budget exhausted",
			mutate: func(in *Inputs) { in.Budgets = FloorProvider{Floors: map[string]float64{"claude": 0}} },
			want:   []wantDecision{{42, ActionSkip, "estimated token budget exhausted", ""}},
		},

		// -- #732: persisted pipeline stage gate --------------------------

		{
			name: "stage gate: finalized + present skips with the reset-to-redispatch reason",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "finalized"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionSkip, "pipeline finalized (reset to re-dispatch)", ""}},
		},
		{
			name: "stage gate: executed + present still dispatches (RecoveryRetry path unchanged)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "executed"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: prepared + present dispatches (not gated)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "prepared"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: waiting_for_input + present dispatches (not gated)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "waiting_for_input"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: waiting_for_plan_approval + present dispatches (not gated)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "waiting_for_plan_approval"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			// #1464: the stage gate still does not gate waiting_for_plan_approval;
			// the authorization hold does, for a plan saved for human review.
			name: "stage gate: waiting_for_plan_approval + held record skips awaiting human plan review",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "waiting_for_plan_approval"
				in.Tickets[0].StageProbe = StageProbePresent
				in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
			},
			want: []wantDecision{{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""}},
		},
		{
			name: "stage gate: plan_approved + present dispatches (not gated)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "plan_approved"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: reviewed + present dispatches (not gated)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "reviewed"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: probe error skips with the unreadable reason",
			mutate: func(in *Inputs) {
				in.Tickets[0].StageProbe = StageProbeError
			},
			want: []wantDecision{{42, ActionSkip, "pipeline state unreadable", ""}},
		},
		{
			name: "stage gate: explicit absent probe dispatches (matches the zero-value/no-state-file behavior)",
			mutate: func(in *Inputs) {
				in.Tickets[0].StageProbe = StageProbeAbsent
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "stage gate: present + unrecognized stage string defensively skips with the unreadable reason (Q3)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "bogus"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: []wantDecision{{42, ActionSkip, "pipeline state unreadable", ""}},
		},
		{
			name: "stage gate: unrecognized StageProbe enum value skips with its own distinct reason",
			mutate: func(in *Inputs) {
				in.Tickets[0].StageProbe = StageProbe("wat")
			},
			want: []wantDecision{{42, ActionSkip, "pipeline stage probe unrecognized", ""}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			if tc.mutate != nil {
				tc.mutate(&in)
			}
			assertDecisions(t, Decide(in), tc.want)
		})
	}
}

func TestDecideAgentRouting(t *testing.T) {
	// agent:<name> label wins.
	in := baseInputs()
	in.Tickets[0].Labels = []string{"Planned"}
	in.Tickets[0].Agent = "codex"
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "codex"}})

	// No label ⇒ config DefaultAgent.
	in = baseInputs()
	in.Config.DefaultAgent = "opencode"
	got := Decide(in)
	if len(got) != 1 || got[0].Action != ActionSkip || !strings.Contains(got[0].Reason, "OpenCode is temporarily disabled") {
		t.Fatalf("expected a pause refusal: %+v", got)
	}
}

func TestDecideAgentFallback(t *testing.T) {
	exhausted := func(agents ...string) BudgetProvider {
		floors := make(map[string]float64, len(agents))
		for _, a := range agents {
			floors[a] = 0
		}
		return FloorProvider{Floors: floors}
	}

	t.Run("primary exhausted falls back to preference list", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = exhausted("claude")
		in.Config.AgentPreference = []string{"claude", "codex"}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "codex"}})
	})

	t.Run("all agents exhausted skips", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = exhausted("claude", "codex")
		in.Config.AgentPreference = []string{"claude", "codex"}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "estimated token budget exhausted", ""}})
	})

	t.Run("ticket label overrides default, falls back through prefs", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].Agent = "codex"
		in.Budgets = exhausted("codex")
		in.Config.AgentPreference = []string{"claude", "codex"}
		// codex exhausted, falls back to claude (next in pref list not yet tried)
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})

	t.Run("no preference list uses default agent only", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = exhausted("claude")
		// No AgentPreference set; default agent exhausted → skip
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "estimated token budget exhausted", ""}})
	})

	t.Run("unlimited agent always passes", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = FloorProvider{} // all unlimited
		in.Config.AgentPreference = []string{"claude", "codex"}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// Disabled clients must not become an unlimited budget fallback.
func TestDecideDisabledOpenCodeCannotBeBudgetFallback(t *testing.T) {
	in := baseInputs()
	in.Budgets = FloorProvider{Floors: map[string]float64{"claude": 0, "codex": 0}}
	in.Config.AgentPreference = []string{"claude", "codex", "opencode"}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "estimated token budget exhausted", ""}})
}

// unsupportedAgentReason is the exact skip reason for an agent with no built-in
// "implement" workflow (#1215). "fakeagent" is a custom name that is neither
// disabled nor in the built-in capability table, so it proves the general gate
// independently of the temporary OpenCode pause.
func unsupportedAgentReason(agent string) string {
	return fmt.Sprintf("agent %q has no built-in %q workflow", agent, "implement")
}

// An unsupported primary agent (label or defaultAgent) skips the ticket with an
// explicit reason and never falls through to a supported agent, even when
// agentPreference lists supported agents with unlimited budget (#1215).
func TestDecideUnsupportedPrimaryAgentSkipsWithoutFallthrough(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   string
	}{
		{
			name: "agent label",
			mutate: func(in *Inputs) {
				in.Tickets[0].Agent = "fakeagent"
			},
			want: unsupportedAgentReason("fakeagent"),
		},
		{
			name: "default agent",
			mutate: func(in *Inputs) {
				in.Config.DefaultAgent = "fakeagent"
			},
			want: unsupportedAgentReason("fakeagent"),
		},
		{
			name: "default agent with surrounding whitespace names the trimmed agent",
			mutate: func(in *Inputs) {
				in.Config.DefaultAgent = " fakeagent "
			},
			want: unsupportedAgentReason("fakeagent"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Budgets = FloorProvider{} // every agent unlimited: only the gate can stop a fallthrough
			in.Config.AgentPreference = []string{"claude", "codex"}
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.want, ""}})
		})
	}
}

// Agent names are trimmed before the capability check, so a padded defaultAgent
// that run.Run and AgentDisabledReason already accept keeps dispatching.
func TestDecidePaddedSupportedDefaultAgentStillDispatches(t *testing.T) {
	in := baseInputs()
	in.Config.DefaultAgent = " claude "
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", " claude "}})
}

// An empty primary agent is not gated: the fallback walk still runs over the
// agentPreference entries (#1215 Assumptions).
func TestDecideEmptyPrimaryAgentIsNotGated(t *testing.T) {
	in := baseInputs()
	in.Config.DefaultAgent = ""
	in.Config.AgentPreference = []string{"codex"}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "codex"}})
}

// During the budget fallback walk an unsupported agentPreference entry is
// passed over silently; when nothing supported remains the reason stays
// "estimated token budget exhausted" (#1215).
func TestDecideUnsupportedAgentIsPassedOverInFallbackWalk(t *testing.T) {
	claudeExhausted := FloorProvider{Floors: map[string]float64{"claude": 0}}

	t.Run("skips unsupported entry and dispatches to the next supported one", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = claudeExhausted
		in.Config.AgentPreference = []string{"fakeagent", "codex"}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "codex"}})
	})

	t.Run("only unsupported entries remaining keeps estimated token budget exhausted", func(t *testing.T) {
		in := baseInputs()
		in.Budgets = claudeExhausted
		in.Config.AgentPreference = []string{"fakeagent"}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "estimated token budget exhausted", ""}})
	})
}

func TestDecideOrderingDeterminism(t *testing.T) {
	in := baseInputs()
	// Supplied out of order; output must be sorted by ticket number.
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 99, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 7, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/99.md", TicketID: 99, Status: "planned"},
		{Repo: "o/r", Path: ".plans/7.md", TicketID: 7, Status: "planned"},
		{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
	}
	got := Decide(in)
	nums := []int{got[0].Ticket.Number, got[1].Ticket.Number, got[2].Ticket.Number}
	want := []int{7, 42, 99}
	for i := range want {
		if nums[i] != want[i] {
			t.Fatalf("order = %v, want %v", nums, want)
		}
	}
}

func TestDecideMultiDispatchRespectsCaps(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 2
	in.Snapshot = snapshot(0, 0)
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 3, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/r", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
		{Repo: "o/r", Path: ".plans/3.md", TicketID: 3, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)
	// Two dispatch (filling the cap of 2), the third is capped.
	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionDispatch, "dispatch", ""},
		{3, ActionSkip, "concurrency cap reached", ""},
	})
}

// siblingWindowTickets is child #42 of parent #40 beside sibling #41, which has
// no label: only a running window can make #41 block it.
func siblingWindowTickets(repo string) ([]Ticket, []Plan) {
	tickets := []Ticket{
		{Repo: repo, Number: 41},
		authorized(Ticket{Repo: repo, Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
	}
	var plans []Plan
	for _, n := range []int{41, 42} {
		plans = append(plans, Plan{Repo: repo, Path: fmt.Sprintf(".plans/%d.md", n), TicketID: n, Status: "planned", IsChild: true, ParentID: 40, Sha256: testPlanSha})
	}
	return tickets, plans
}

// A sibling's window blocks only in its own repository (#2053).
func TestDecideSiblingWindowRepositoryScoped(t *testing.T) {
	tmuxRow := watch.WindowState{WindowName: "41-implement", Status: "running", PaneID: "%1"}
	ownedRow := func(repoKey string) watch.WindowState {
		return watch.WindowState{WindowName: "41-implement-0123abcd", Status: "running", Owned: watch.OwnedHerdr, RepoKey: repoKey}
	}
	for name, tt := range map[string]struct {
		row     watch.WindowState
		repos   map[WindowRef]string
		blocked bool
	}{
		"owned run of another repository": {row: ownedRow(herdr.RepoKey("o/other"))},
		"owned run of this repository":    {row: ownedRow(herdr.RepoKey("o/r")), blocked: true},
		"owned run with no repo key":      {row: ownedRow(""), blocked: true},
		"tmux window of another repo":     {row: tmuxRow, repos: map[WindowRef]string{{PaneID: "%1"}: "o/other"}},
		"tmux window not mapped":          {row: tmuxRow, blocked: true},
	} {
		t.Run(name, func(t *testing.T) {
			in := baseInputs()
			in.Tickets, in.Plans = siblingWindowTickets("o/r")
			in.Snapshot = snapshot(1, 0, tt.row)
			in.WindowRepos = tt.repos
			want := wantDecision{42, ActionDispatch, "dispatch", ""}
			if tt.blocked {
				want = wantDecision{42, ActionSkip, "waiting on sibling #41", ""}
			}
			assertDecisions(t, Decide(in), []wantDecision{{41, ActionSkip, "not Planned", ""}, want})
		})
	}
}

// A real pass reads tmux to scope the sibling's window; a dry run reads nothing
// and keeps counting it (#2053).
func TestApplyDispatchScopesSiblingWindowByRepository(t *testing.T) {
	for name, dryRun := range map[string]bool{"real pass": false, "dry run": true} {
		t.Run(name, func(t *testing.T) {
			useLedger(t)
			spawns := captureSpawns(t)
			other := t.TempDir()
			reads := 0
			useInventoryFn(t, func(string) (tmux.CleanupInventory, error) {
				reads++
				return tmux.CleanupInventory{Windows: []tmux.CleanupWindow{{
					WindowID: "@1", Name: "41-implement", RepoDir: other, Panes: []tmux.CleanupPane{{ID: "%1"}},
				}}}, nil
			})
			cfg := testConfig()
			cfg.Repos = []RepoConfig{{Repo: "o/a", Dir: t.TempDir(), Session: "s"}, {Repo: "o/b", Dir: other, Session: "s"}}
			tickets, plans := siblingWindowTickets("o/a")
			deps := dispatchDeps{
				Tickets: tickets, Plans: plans, Now: time.Now(), CurrentUser: "octocat",
				Snapshot: snapshot(1, 0, watch.WindowState{WindowName: "41-implement", Status: "running", PaneID: "%1"}),
			}
			ctrl := &sessionProbeController{t: t, live: map[string]bool{"s": true}}
			var buf bytes.Buffer
			if _, err := applyDispatch(cfg, deps, ctrl, &fakeMutator{}, dryRun, &buf); err != nil {
				t.Fatalf("applyDispatch: %v\n%s", err, buf.String())
			}
			if dryRun {
				if reads != 0 || !strings.Contains(buf.String(), "waiting on sibling #41") {
					t.Fatalf("dry run: %d tmux reads, log:\n%s", reads, buf.String())
				}
				return
			}
			if got := spawnIdentities(*spawns); !reflect.DeepEqual(got, []string{"42@s"}) {
				t.Fatalf("spawns = %v, want #42:\n%s", got, buf.String())
			}
		})
	}
}

func TestDecideSiblingSerialization(t *testing.T) {
	// Two children of parent #40; #41 already Working ⇒ #42 waits on it.
	t.Run("sibling working blocks child", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: []string{"Working"}},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "not Planned", ""},
			{42, ActionSkip, "waiting on sibling #41", ""},
		})
	})

	// A sibling with a running window (no Working label) also blocks.
	t.Run("sibling running window blocks child", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: nil},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		in.Snapshot = snapshot(1, 0, watch.WindowState{WindowName: "41-foo", Status: "running"})
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "not Planned", ""},
			{42, ActionSkip, "waiting on sibling #41", ""},
		})
	})

	// Both children ready ⇒ only one dispatches per pass; the other waits.
	t.Run("only one sibling dispatched per pass", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		authorizedAll(in.Tickets, in.Plans)
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionDispatch, "dispatch", ""},
			{42, ActionSkip, "waiting on sibling #41", ""},
		})
	})

	// Children of different parents do not block each other.
	t.Run("different parents both dispatch", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 30},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		authorizedAll(in.Tickets, in.Plans)
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionDispatch, "dispatch", ""},
			{42, ActionDispatch, "dispatch", ""},
		})
	})

	// A non-child ticket is never gated by the sibling rule.
	t.Run("non-child never blocked", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: []string{"Working"}},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned"}, // not a child
		}
		authorizedAll(in.Tickets, in.Plans)
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "not Planned", ""},
			{42, ActionDispatch, "dispatch", ""},
		})
	})

	// A sibling plan whose ticket is gone (closed between fetch and Decide) is
	// not active, so the remaining child proceeds.
	t.Run("closed sibling ticket does not block", func(t *testing.T) {
		in := baseInputs()
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40}, // ticket closed/absent
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		authorizedAll(in.Tickets, in.Plans)
		assertDecisions(t, Decide(in), []wantDecision{
			{42, ActionDispatch, "dispatch", ""},
		})
	})
}

// TestDecideMultiRepoNoNumberCollision guards the (repo, ticketId) plan key:
// two repos each have issue #42 with distinct plans, and each must match its own
// plan rather than colliding on the bare number.
func TestDecideMultiRepoNoNumberCollision(t *testing.T) {
	in := baseInputs()
	in.Tickets = []Ticket{
		{Repo: "o/a", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/b", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/42-a.md", TicketID: 42, Status: "planned"},
		{Repo: "o/b", Path: ".plans/42-b.md", TicketID: 42, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)
	got := Decide(in)
	if len(got) != 2 {
		t.Fatalf("got %d decisions, want 2", len(got))
	}
	for _, d := range got {
		if d.Action != ActionDispatch {
			t.Fatalf("#%d in %s: action %q, want dispatch (reason %q)", d.Ticket.Number, d.Ticket.Repo, d.Action, d.Reason)
		}
		if d.Plan == nil || d.Plan.Repo != d.Ticket.Repo {
			t.Errorf("#%d in %s matched wrong plan: %+v", d.Ticket.Number, d.Ticket.Repo, d.Plan)
		}
	}
}

// TestDecideMultiRepoSiblingsIndependent guards that a Working sibling in one
// repo does not block a same-numbered child of a same-numbered parent in another.
func TestDecideMultiRepoSiblingsIndependent(t *testing.T) {
	in := baseInputs()
	in.Tickets = []Ticket{
		{Repo: "o/a", Number: 41, Labels: []string{"Working"}},                                 // active sibling in repo a
		{Repo: "o/b", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}, // child in repo b, parent #40
	}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
		{Repo: "o/b", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
	}
	authorizedAll(in.Tickets, in.Plans)
	assertDecisions(t, Decide(in), []wantDecision{
		{41, ActionSkip, "not Planned", ""},
		{42, ActionDispatch, "dispatch", ""},
	})
}

func TestQuietHoursContains(t *testing.T) {
	wrap := QuietHours{StartHour: 22, EndHour: 7}
	for h, want := range map[int]bool{23: true, 3: true, 6: true, 7: false, 12: false, 22: true, 21: false} {
		now := time.Date(2026, 7, 10, h, 0, 0, 0, time.UTC)
		if got := wrap.Contains(now); got != want {
			t.Errorf("wrap.Contains(hour=%d) = %v, want %v", h, got, want)
		}
	}
	day := QuietHours{StartHour: 9, EndHour: 17}
	for h, want := range map[int]bool{8: false, 9: true, 16: true, 17: false, 20: false} {
		now := time.Date(2026, 7, 10, h, 0, 0, 0, time.UTC)
		if got := day.Contains(now); got != want {
			t.Errorf("day.Contains(hour=%d) = %v, want %v", h, got, want)
		}
	}
	// Disabled window (start == end) never matches.
	off := QuietHours{StartHour: 0, EndHour: 0}
	if off.Contains(time.Date(2026, 7, 10, 3, 0, 0, 0, time.UTC)) {
		t.Error("start==end must disable the window")
	}
}

// -- #732: pipeline stage gate, dedicated tests ------------------------------

// TestTicketStageProbeZeroValueIsAbsent locks in AC1's specific requirement:
// StageProbeAbsent must be the zero value ("") so every pre-#732 Ticket
// construction site (reconcile paths, existing tests) keeps today's
// behavior unchanged without being touched.
func TestTicketStageProbeZeroValueIsAbsent(t *testing.T) {
	var tk Ticket
	if tk.StageProbe != StageProbeAbsent {
		t.Errorf("zero-value Ticket.StageProbe = %q, want StageProbeAbsent", tk.StageProbe)
	}
	if StageProbeAbsent != "" {
		t.Errorf("StageProbeAbsent = %q, want the empty string (the zero value)", string(StageProbeAbsent))
	}
}

// TestDecideStageGateDisabled_KillSwitchDispatchesFinalizedTicket covers the
// AC's kill switch: Config.PipelineStageGate = false must dispatch a
// finalized ticket that would otherwise be gated, without changing any
// other gate's behavior.
func TestDecideStageGateDisabled_KillSwitchDispatchesFinalizedTicket(t *testing.T) {
	in := baseInputs()
	in.Config.PipelineStageGate = false
	in.Tickets[0].Stage = "finalized"
	in.Tickets[0].StageProbe = StageProbePresent

	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideStageGate_OrderingSitsBetweenOpenPRAndAssigneeGates proves the
// stage gate is evaluated after the HasOpenPR check but before the assignee
// gate (AC: "immediately after the HasOpenPR check ... before the assignee
// gate"), so the first-failing-gate skip reason names the real cause in
// both directions.
func TestDecideStageGate_OrderingSitsBetweenOpenPRAndAssigneeGates(t *testing.T) {
	t.Run("finalized ticket with an open PR reports open PR exists first", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].Stage = "finalized"
		in.Tickets[0].StageProbe = StageProbePresent
		in.Tickets[0].HasOpenPR = true

		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "open PR exists", ""}})
	})

	t.Run("finalized unassigned ticket reports the stage-gate reason, not unassigned", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].Stage = "finalized"
		in.Tickets[0].StageProbe = StageProbePresent
		in.Tickets[0].Assignees = nil

		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "pipeline finalized (reset to re-dispatch)", ""}})
	})
}

// TestDecideStageGate_Determinism locks in that Decide stays pure with the
// stage-probe fields on Inputs: identical Inputs, run twice, yield an
// identical ordered []Decision.
func TestDecideStageGate_Determinism(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].Stage = "finalized"
	in.Tickets[0].StageProbe = StageProbePresent

	got1 := Decide(in)
	got2 := Decide(in)
	if len(got1) != len(got2) {
		t.Fatalf("non-deterministic decision count: %d vs %d", len(got1), len(got2))
	}
	for i := range got1 {
		if got1[i].Ticket.Number != got2[i].Ticket.Number || got1[i].Action != got2[i].Action || got1[i].Reason != got2[i].Reason {
			t.Errorf("[%d] non-deterministic: %+v vs %+v", i, got1[i], got2[i])
		}
	}
}

// -- #822: local main sync gate, dedicated tests -----------------------------

// TestDecideMainSyncGate_DivergedRepoSkipsEveryTicket covers plan test 13: a
// diverged repo (o/a) must skip EVERY ticket in it with exactly "local main
// diverged" -- including a ticket that would otherwise report "not Planned",
// which locks in that the main-sync gate is evaluated first in decideTicket's
// chain, before the board-state gates. A synced repo (o/b) dispatches
// normally in the same pass, proving the gate is per-repo, not global.
func TestDecideMainSyncGate_DivergedRepoSkipsEveryTicket(t *testing.T) {
	in := baseInputs()
	in.Tickets = []Ticket{
		{Repo: "o/a", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}, MainSync: MainSyncDiverged},
		{Repo: "o/a", Number: 43, Labels: nil, MainSync: MainSyncDiverged}, // would otherwise report "not Planned"
		{Repo: "o/b", Number: 44, Labels: []string{"Planned"}, Assignees: []string{"octocat"}, MainSync: MainSyncSynced},
	}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/42-x.md", TicketID: 42, Status: "planned"},
		{Repo: "o/b", Path: ".plans/44-x.md", TicketID: 44, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)
	assertDecisions(t, Decide(in), []wantDecision{
		{42, ActionSkip, "local main diverged", ""},
		{43, ActionSkip, "local main diverged", ""},
		{44, ActionDispatch, "dispatch", "claude"},
	})
}

// TestDecideMainSyncGate_FailedSkipsWithDistinctReason covers plan test 14:
// MainSyncFailed skips with exactly "local main sync failed", asserted
// content-specifically as NOT "local main diverged" (watch/docs/error-handling.md
// #446 -- a regression collapsing the two failure classes must be caught).
func TestDecideMainSyncGate_FailedSkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].MainSync = MainSyncFailed

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, "local main sync failed", ""}})
	if got[0].Reason == "local main diverged" {
		t.Fatalf("reason %q must not collapse into the diverged reason", got[0].Reason)
	}
}

// TestDecideMainSyncGate_FetchFailedIsGated covers plan test 15, reversed by
// #1475 (AC 7): a failed fetch (or a remote that lacks its default branch) used
// to be ungated because it self-heals next pass, but it now skips every pickup
// in the repo for the pass with its own distinct, retryable reason.
func TestDecideMainSyncGate_FetchFailedIsGated(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].MainSync = MainSyncFetchFailed
	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, "default branch fetch failed (retryable)", ""}})
}

// TestDecideMainSyncGate_DefaultBranchStatesGateEveryPickupType covers #1475
// AC 7 for the three new statuses and the now-gated fetch_failed: each gates the
// ordinary Planned pickup, a fresh Refined planning candidate and an autonomous
// re-plan candidate with its own distinct reason.
func TestDecideMainSyncGate_DefaultBranchStatesGateEveryPickupType(t *testing.T) {
	tests := []struct {
		name       string
		mainSync   MainSync
		wantReason string
	}{
		{"fetch failed", MainSyncFetchFailed, "default branch fetch failed (retryable)"},
		{"not default", MainSyncNotDefault, "local checkout not on the default branch"},
		{"dirty", MainSyncDirty, "local default branch has conflicting local changes"},
		{"default branch unreadable", MainSyncDefaultBranchUnreadable, "remote default branch unreadable"},
	}
	seen := map[string]string{}
	for _, tc := range tests {
		if prior, ok := seen[tc.wantReason]; ok {
			t.Fatalf("both %q and %q share the reason %q -- must be distinct", prior, tc.name, tc.wantReason)
		}
		seen[tc.wantReason] = tc.name
		t.Run(tc.name+"/ordinary Planned pickup", func(t *testing.T) {
			in := baseInputs()
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
		t.Run(tc.name+"/fresh Refined planning candidate", func(t *testing.T) {
			in := planningCandidateInputs()
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
		t.Run(tc.name+"/autonomous re-plan candidate", func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.Plans[0].CommitsBehind = 10 // stale
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
	}
	for _, existing := range []string{reasonMainDiverged, reasonMainSyncFailed, reasonMainNotMain, reasonMainDetached, reasonMainMissing, reasonMainSyncUnknown} {
		if prior, ok := seen[existing]; ok {
			t.Fatalf("a #1475 reason collapsed into the existing %q (%s)", existing, prior)
		}
	}
}

// TestDecideMainSyncGate_ExplicitSkippedIsUngated covers plan test 16: an
// explicit MainSyncSkipped (feature branch checked out, detached HEAD, empty
// dir, non-main default branch) must dispatch normally.
func TestDecideMainSyncGate_ExplicitSkippedIsUngated(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].MainSync = MainSyncSkipped
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideMainSyncGate_ZeroValueIsUngated covers plan test 17: a Ticket
// literal that never sets MainSync at all (every pre-#822 construction site,
// including the reconciler's nil-sync-map CollectTickets call) must dispatch
// normally -- the zero value is the permissive one.
func TestDecideMainSyncGate_ZeroValueIsUngated(t *testing.T) {
	in := baseInputs() // in.Tickets[0].MainSync left at its zero value
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideMainSyncGate_UnrecognizedValueSkipsWithDistinctReason covers plan
// test 18: an unregistered MainSync value must default-deny with its own
// distinct reason, not silently collapse into either known failure reason
// (watch/docs/go-gotchas.md #598 requires the enum switch's default branch be
// asserted).
func TestDecideMainSyncGate_UnrecognizedValueSkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].MainSync = MainSync("bogus")

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, "local main sync probe unrecognized", ""}})
	if got[0].Reason == "local main diverged" || got[0].Reason == "local main sync failed" {
		t.Fatalf("unrecognized MainSync must not collapse into a known reason, got %q", got[0].Reason)
	}
}

// -- #825: Depends on #N dependency gate -------------------------------------

// TestDecideDependencyGate_SingleClosedDependencyDispatches covers plan test
// 17: a single DependencyStateClosed dependency does not gate dispatch.
func TestDecideDependencyGate_SingleClosedDependencyDispatches(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateClosed}

	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideDependencyGate_SingleOpenDependencySkipsWaiting covers plan test
// 18: a single DependencyStateOpen dependency skips with exactly
// "waiting on dependency #<N>".
func TestDecideDependencyGate_SingleOpenDependencySkipsWaiting(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateOpen}

	want := fmt.Sprintf(reasonDependencyWaitingFmt, 100)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
}

// TestDecideDependencyGate_SingleUnresolvedDependencySkipsDistinctReason
// covers plan test 19: DependencyStateUnresolved skips with exactly
// "dependency #<N> unresolved", content-specifically asserted NOT equal to
// the waiting reason (#446 -- distinct failure classes must never collapse).
func TestDecideDependencyGate_SingleUnresolvedDependencySkipsDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateUnresolved}

	got := Decide(in)
	want := fmt.Sprintf(reasonDependencyUnresolvedFmt, 100)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, want, ""}})
	if got[0].Reason == fmt.Sprintf(reasonDependencyWaitingFmt, 100) {
		t.Fatalf("unresolved reason %q must not collapse into the waiting reason", got[0].Reason)
	}
}

// TestDecideDependencyGate_MapLookupMissSkipsStateUnrecognized covers plan
// test 20 (Q2): a DependsOn entry with no matching key in DependencyStates
// (map lookup miss) skips with exactly "dependency #<N> state unrecognized",
// content-specifically distinct from both other dependency reasons --
// #598's asserted-default-branch requirement, matching reasonStageProbeUnknown
// and reasonMainSyncUnknown's existing convention.
func TestDecideDependencyGate_MapLookupMissSkipsStateUnrecognized(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{} // 100 absent: lookup miss

	got := Decide(in)
	want := fmt.Sprintf(reasonDependencyStateUnknownFmt, 100)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, want, ""}})
	if got[0].Reason == fmt.Sprintf(reasonDependencyWaitingFmt, 100) || got[0].Reason == fmt.Sprintf(reasonDependencyUnresolvedFmt, 100) {
		t.Fatalf("map-lookup-miss reason %q must not collapse into either known dependency reason", got[0].Reason)
	}
}

// TestDecideDependencyGate_LowestNumberedBlockerReported covers plan test 21:
// two open dependencies supplied out of order (DependsOn: [50, 10]) report
// the lowest blocking number (#10), mirroring blockingSibling's existing
// "lowest number reported, for determinism" convention.
func TestDecideDependencyGate_LowestNumberedBlockerReported(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{50, 10}
	in.Tickets[0].DependencyStates = map[int]DependencyState{50: DependencyStateOpen, 10: DependencyStateOpen}

	want := fmt.Sprintf(reasonDependencyWaitingFmt, 10)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
}

// TestDecideDependencyGate_OnlyActuallyBlockingDependencyReported covers plan
// test 22: a lower-numbered CLOSED dependency and a higher-numbered OPEN one
// (DependsOn: [3, 9], #3 closed) report only the actually-blocking #9.
func TestDecideDependencyGate_OnlyActuallyBlockingDependencyReported(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].DependsOn = []int{3, 9}
	in.Tickets[0].DependencyStates = map[int]DependencyState{3: DependencyStateClosed, 9: DependencyStateOpen}

	want := fmt.Sprintf(reasonDependencyWaitingFmt, 9)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
}

// TestDecideDependencyGate_EmptyDependsOnIsUngated covers plan test 23: the
// zero value (nil DependsOn) -- every pre-#825 Ticket literal -- dispatches
// normally, unaffected by the new gate.
func TestDecideDependencyGate_EmptyDependsOnIsUngated(t *testing.T) {
	in := baseInputs() // in.Tickets[0].DependsOn left at its zero value (nil)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideDependencyGate_OrderingAfterPlanFreshness covers plan test 24: a
// ticket with both a stale plan and an open dependency skips with
// "plan stale, re-plan" -- proving Pickup rule 4 (plan freshness) is
// evaluated before the dependency gate, per the plan's placement decision.
func TestDecideDependencyGate_OrderingAfterPlanFreshness(t *testing.T) {
	in := baseInputs()
	in.Plans[0].CommitsBehind = 10 // stale: exceeds testConfig's tolerance of 5
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateOpen}

	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "plan stale, re-plan", ""}})
}

// TestDecideDependencyGate_OrderingBeforeSiblingSerialization covers plan
// test 25: a plan-fresh, dependency-blocked child ticket whose sibling is
// also active skips with the dependency reason, not "waiting on sibling
// #N" -- proving the dependency gate is evaluated before the (renumbered)
// Pickup rule 6 sibling-serialization check.
func TestDecideDependencyGate_OrderingBeforeSiblingSerialization(t *testing.T) {
	in := baseInputs()
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 41, Labels: []string{"Working"}},
		{
			Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"},
			DependsOn:        []int{100},
			DependencyStates: map[int]DependencyState{100: DependencyStateOpen},
		},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
		{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
	}

	want := fmt.Sprintf(reasonDependencyWaitingFmt, 100)
	assertDecisions(t, Decide(in), []wantDecision{
		{41, ActionSkip, "not Planned", ""},
		{42, ActionSkip, want, ""},
	})
}

// -- #826: unattended planner escalation, dispatch regression tests --------

// TestDecideEscalatedCounterNeverTripsNeedInputPause is the plan's
// Implementation Order step 6 / Test Strategy table regression: Decide's
// fleet-wide "need-input pause" gate reads only Snapshot.Summary.NeedInput
// (decide.go's `in.Snapshot.Summary.NeedInput >= in.Config.NeedInputThreshold`
// check) -- the new Escalated counter must never feed it, so a fleet with
// several escalated (Input Needed) tickets and zero live need-input sessions
// must still dispatch an unrelated, otherwise-eligible ticket normally. This
// is the epic's core acceptance criterion: "one escalation must never freeze
// the whole fleet."
func TestDecideEscalatedCounterNeverTripsNeedInputPause(t *testing.T) {
	in := baseInputs()
	in.Config.NeedInputThreshold = 1
	in.Snapshot = &watch.StateSnapshot{
		Summary: watch.StatusSummary{Running: 0, NeedInput: 0, Escalated: 5},
	}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// A pane-mode planning session (#1630) that waits on AskUserQuestion shows up
// in the daemon snapshot as a `need-input` window, so it counts toward
// Summary.NeedInput. At the shipped default dispatch.needInputThreshold of 1
// that pauses every pickup fleet-wide until the question is answered, the
// ticket is closed, or the threshold is raised.
func TestDecidePaneSessionWaitingForInput_PausesEveryPickupAtTheDefaultThreshold(t *testing.T) {
	if got := DefaultConfig().NeedInputThreshold; got != 1 {
		t.Fatalf("DefaultConfig().NeedInputThreshold = %d, want 1: the pause-everything claim rests on it", got)
	}
	// The waiting pane session's window: ticket #42's planning session,
	// reported by the daemon as need-input. It is not a Running session.
	waiting := watch.WindowState{WindowName: "42-plan", Status: "need-input"}
	build := func(snap *watch.StateSnapshot) Inputs {
		in := baseInputs()
		in.Config = DefaultConfig()
		in.Tickets = []Ticket{
			authorized(Ticket{Repo: "o/r", Number: 43, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
			authorized(Ticket{Repo: "o/r", Number: 44, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/43-x.md", TicketID: 43, Status: "planned", Sha256: testPlanSha},
			{Repo: "o/r", Path: ".plans/44-x.md", TicketID: 44, Status: "planned", Sha256: testPlanSha},
		}
		in.Snapshot = snap
		return in
	}

	t.Run("a waiting session pauses both pickups", func(t *testing.T) {
		assertDecisions(t, Decide(build(snapshot(0, 1, waiting))), []wantDecision{
			{43, ActionSkip, "need-input pause", ""},
			{44, ActionSkip, "need-input pause", ""},
		})
	})
	t.Run("control: with no waiting session the same pickups dispatch", func(t *testing.T) {
		assertDecisions(t, Decide(build(snapshot(0, 0))), []wantDecision{
			{43, ActionDispatch, "dispatch", ""},
			{44, ActionDispatch, "dispatch", ""},
		})
	})
	t.Run("raising dispatch.needInputThreshold past the waiting count lifts the pause", func(t *testing.T) {
		in := build(snapshot(0, 1, waiting))
		in.Config.NeedInputThreshold = 2
		assertDecisions(t, Decide(in), []wantDecision{
			{43, ActionDispatch, "dispatch", ""},
			{44, ActionDispatch, "dispatch", ""},
		})
	})
}

// An owned Herdr run waiting for input takes no worker slot but does count
// toward the attention threshold (#1907).
func TestDecideOwnedRunWaitingForInput_TripsTheAttentionThreshold(t *testing.T) {
	in := baseInputs()
	in.Config.NeedInputThreshold = 1
	in.Snapshot = snapshot(0, 1, watch.WindowState{
		WindowName: "43-refine-0123abcd", Status: "need-input",
		Owned: watch.OwnedHerdr, OwnedStatus: "waiting for input", Workflow: "refine",
	})
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "need-input pause", ""}})
}

// -- #827: dispatch auto-resume of Input Needed tickets ----------------------

// resumeInputs is the resume happy path (#827): one Input Needed ticket #42
// with an awaiting-input draft and an Answered probe -- every gate passes.
func resumeInputs() Inputs {
	return Inputs{
		Tickets:     []Ticket{{Repo: "o/r", Number: 42, Labels: []string{"Input Needed"}, Assignees: []string{"octocat"}}},
		Plans:       []Plan{{Repo: "o/r", Path: ".plans/42-x.md", TicketID: 42, Status: "awaiting-input"}},
		Snapshot:    snapshot(0, 0),
		Budgets:     FloorProvider{},
		Now:         time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC),
		CurrentUser: "octocat",
		Config:      testConfig(),
		Answers:     map[string]AnswerProbe{"o/r#42": AnswerProbeAnswered},
		// #910: the probed answering comment's ID, carried into the resume
		// Decision as a launch-argument pointer.
		AnswerCommentIDs: map[string]int64{"o/r#42": 12},
	}
}

// TestDecideResumeGate covers the resume variant of the gate chain: the
// happy resume, each AnswerProbe class's own distinct skip reason (including
// the switch-default/map-miss case), the plan-status swap, and every
// non-board/non-plan gate (Blocked, open PR, Working-drift, multiple
// assignees, dependency, nil snapshot, concurrency cap, quiet hours, budget)
// still gating a resume identically to the ordinary path. A stale draft
// still resumes because freshness (rule 4) is deliberately skipped when
// resuming.
func TestDecideResumeGate(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(in *Inputs)
		wantAction Action
		wantReason string
		wantResume bool
		// wantAnswerID is Decision.AnswerCommentID (#910): the probed ID on a
		// resume dispatch, 0 on every skip.
		wantAnswerID int64
	}{
		{
			name:         "happy resume",
			wantAction:   ActionDispatch,
			wantReason:   "resume — human answered",
			wantResume:   true,
			wantAnswerID: 12,
		},
		{
			// #910: an Answered probe with no ID entry at all fails closed --
			// the resume launch could not name the one authorized comment.
			name:       "answered probe with a missing answer comment ID skips (#910)",
			mutate:     func(in *Inputs) { delete(in.AnswerCommentIDs, "o/r#42") },
			wantAction: ActionSkip,
			wantReason: reasonAnswerCommentIDMissing,
		},
		{
			name:       "answered probe with a nil answer comment ID map skips (#910)",
			mutate:     func(in *Inputs) { in.AnswerCommentIDs = nil },
			wantAction: ActionSkip,
			wantReason: reasonAnswerCommentIDMissing,
		},
		{
			name:       "answered probe with answer comment ID 0 skips (#910)",
			mutate:     func(in *Inputs) { in.AnswerCommentIDs["o/r#42"] = 0 },
			wantAction: ActionSkip,
			wantReason: reasonAnswerCommentIDMissing,
		},
		{
			name:       "answered probe with answer comment ID -1 skips (#910)",
			mutate:     func(in *Inputs) { in.AnswerCommentIDs["o/r#42"] = -1 },
			wantAction: ActionSkip,
			wantReason: reasonAnswerCommentIDMissing,
		},
		{
			// #910: the ID gate sits AFTER resumeGateSkip, so a non-answered
			// probe keeps its own reason even when the ID is also missing.
			name: "a waiting probe keeps its own reason when the ID is also missing (#910)",
			mutate: func(in *Inputs) {
				in.Answers["o/r#42"] = AnswerProbeWaiting
				delete(in.AnswerCommentIDs, "o/r#42")
			},
			wantAction: ActionSkip,
			wantReason: reasonAnswerWaiting,
		},
		{
			name:       "probe waiting skips with its own distinct reason",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeWaiting },
			wantAction: ActionSkip,
			wantReason: reasonAnswerWaiting,
		},
		{
			name:       "probe unresolved skips with its own distinct reason",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeUnresolved },
			wantAction: ActionSkip,
			wantReason: reasonAnswerUnresolved,
		},
		{
			name:       "probe map miss falls into the switch default, distinct from every known reason",
			mutate:     func(in *Inputs) { delete(in.Answers, "o/r#42") },
			wantAction: ActionSkip,
			wantReason: reasonAnswerProbeUnknown,
		},
		{
			// #849: resumeGateSkip has a dedicated case for
			// AnswerProbeAnchorUnset, distinct from the shared switch
			// default's reasonAnswerProbeUnknown.
			name:       "probe anchor_unset skips with its own distinct reason (#849)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeAnchorUnset },
			wantAction: ActionSkip,
			wantReason: reasonAnswerAnchorUnset,
		},
		{
			// #849: resumeGateSkip has a dedicated case for
			// AnswerProbeAnchorMismatch, distinct from the shared switch
			// default's reasonAnswerProbeUnknown.
			name:       "probe anchor_mismatch skips with its own distinct reason (#849)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeAnchorMismatch },
			wantAction: ActionSkip,
			wantReason: reasonAnswerAnchorMismatch,
		},
		{
			name:       "unrecognized AnswerProbe enum value hits the same switch default",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbe("bogus") },
			wantAction: ActionSkip,
			wantReason: reasonAnswerProbeUnknown,
		},
		{
			// #882: the replying login was positively denied current
			// repository write permission (read/triage/none) -- distinct
			// from every anchor/probe-unresolved reason above.
			name:       "probe unauthorized (positively denied write permission) skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeUnauthorized },
			wantAction: ActionSkip,
			wantReason: reasonAnswerUnauthorized,
		},
		{
			name:       "probe permission login_invalid skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbeLoginInvalid },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionLoginInvalid,
		},
		{
			name:       "probe permission_api_error skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionAPIError },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionAPIError,
		},
		{
			name:       "probe permission_timeout skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionTimeout },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionTimeout,
		},
		{
			name:       "probe permission_truncated skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionTruncated },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionTruncated,
		},
		{
			name:       "probe permission_malformed skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionMalformed },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionMalformed,
		},
		{
			name:       "probe permission_missing_field skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionMissingField },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionMissingField,
		},
		{
			name:       "probe permission_unknown_value skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionUnknownValue },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionUnknownValue,
		},
		{
			name:       "probe permission_cap_exhausted skips with its own distinct reason (#882)",
			mutate:     func(in *Inputs) { in.Answers["o/r#42"] = AnswerProbePermissionCapExhausted },
			wantAction: ActionSkip,
			wantReason: reasonAnswerPermissionCapExhausted,
		},
		{
			name:       "draft already status: planned (not awaiting-input) skips with a distinct reason",
			mutate:     func(in *Inputs) { in.Plans[0].Status = "planned" },
			wantAction: ActionSkip,
			wantReason: reasonDraftNotAwaitingInput,
		},
		{
			name:       "no plan file still gates a resume",
			mutate:     func(in *Inputs) { in.Plans = nil },
			wantAction: ActionSkip,
			wantReason: "no plan file",
		},
		{
			name:       "Blocked still gates a resume",
			mutate:     func(in *Inputs) { in.Tickets[0].Labels = []string{"Input Needed", "Blocked"} },
			wantAction: ActionSkip,
			wantReason: "blocked",
		},
		{
			name:       "open PR still gates a resume",
			mutate:     func(in *Inputs) { in.Tickets[0].HasOpenPR = true },
			wantAction: ActionSkip,
			wantReason: "open PR exists",
		},
		{
			name:       "Working-drift still gates a resume",
			mutate:     func(in *Inputs) { in.Tickets[0].Labels = []string{"Input Needed", "Working"} },
			wantAction: ActionSkip,
			wantReason: "already Working",
		},
		{
			name:       "multiple assignees still gates a resume",
			mutate:     func(in *Inputs) { in.Tickets[0].Assignees = []string{"octocat", "hubot"} },
			wantAction: ActionSkip,
			wantReason: "multiple assignees",
		},
		{
			name: "an open dependency still gates a resume",
			mutate: func(in *Inputs) {
				in.Tickets[0].DependsOn = []int{100}
				in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateOpen}
			},
			wantAction: ActionSkip,
			wantReason: fmt.Sprintf(reasonDependencyWaitingFmt, 100),
		},
		{
			name:       "nil snapshot still gates a resume",
			mutate:     func(in *Inputs) { in.Snapshot = nil },
			wantAction: ActionSkip,
			wantReason: "daemon unreachable",
		},
		{
			name: "concurrency cap still gates a resume",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
			},
			wantAction: ActionSkip,
			wantReason: "concurrency cap reached",
		},
		{
			name: "quiet hours still gates a resume",
			mutate: func(in *Inputs) {
				in.Config.QuietHours = &QuietHours{StartHour: 22, EndHour: 7}
				in.Now = time.Date(2026, 7, 10, 23, 0, 0, 0, time.UTC)
			},
			wantAction: ActionSkip,
			wantReason: "quiet hours",
		},
		{
			name:       "budget exhausted still gates a resume",
			mutate:     func(in *Inputs) { in.Budgets = FloorProvider{Floors: map[string]float64{"claude": 0}} },
			wantAction: ActionSkip,
			wantReason: "estimated token budget exhausted",
		},
		{
			name:         "a stale draft still resumes (freshness deliberately skipped)",
			mutate:       func(in *Inputs) { in.Plans[0].CommitsBehind = 999 },
			wantAction:   ActionDispatch,
			wantReason:   "resume — human answered",
			wantResume:   true,
			wantAnswerID: 12,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := resumeInputs()
			if tc.mutate != nil {
				tc.mutate(&in)
			}
			got := Decide(in)
			if len(got) != 1 {
				t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
			}
			d := got[0]
			if d.Action != tc.wantAction {
				t.Errorf("action = %q, want %q (reason %q)", d.Action, tc.wantAction, d.Reason)
			}
			if d.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", d.Reason, tc.wantReason)
			}
			if d.Resume != tc.wantResume {
				t.Errorf("Resume = %v, want %v", d.Resume, tc.wantResume)
			}
			if d.AnswerCommentID != tc.wantAnswerID {
				t.Errorf("AnswerCommentID = %d, want %d", d.AnswerCommentID, tc.wantAnswerID)
			}
		})
	}
}

// TestDecideResumeGate_AnchorReasonsAreContentDistinct pins rule #446/#598
// for the two #849 anchor skip reasons: reasonAnswerAnchorUnset and
// reasonAnswerAnchorMismatch must never collapse into each other or into any
// pre-#849 resume-gate reason.
func TestDecideResumeGate_AnchorReasonsAreContentDistinct(t *testing.T) {
	in := resumeInputs()
	in.Answers["o/r#42"] = AnswerProbeAnchorUnset
	gotUnset := Decide(in)[0].Reason

	in2 := resumeInputs()
	in2.Answers["o/r#42"] = AnswerProbeAnchorMismatch
	gotMismatch := Decide(in2)[0].Reason

	if gotUnset == gotMismatch {
		t.Fatalf("AnswerProbeAnchorUnset and AnswerProbeAnchorMismatch produced the identical reason %q, want distinct reasons (#446)", gotUnset)
	}
	if gotUnset != reasonAnswerAnchorUnset {
		t.Errorf("AnswerProbeAnchorUnset reason = %q, want %q", gotUnset, reasonAnswerAnchorUnset)
	}
	if gotMismatch != reasonAnswerAnchorMismatch {
		t.Errorf("AnswerProbeAnchorMismatch reason = %q, want %q", gotMismatch, reasonAnswerAnchorMismatch)
	}
}

// TestDecideResumeGate_PermissionReasonsAreAllPairwiseDistinct pins #446/#598
// for #882's nine new permission-failure skip reasons: every value must
// resolve to its own exact reason string, never collapsing into a sibling
// permission-failure reason, an anchor reason, or the shared switch-default
// reasonAnswerProbeUnknown.
func TestDecideResumeGate_PermissionReasonsAreAllPairwiseDistinct(t *testing.T) {
	probes := []AnswerProbe{
		AnswerProbeWaiting,
		AnswerProbeUnresolved,
		AnswerProbeAnchorUnset,
		AnswerProbeAnchorMismatch,
		AnswerProbeUnauthorized,
		AnswerProbeLoginInvalid,
		AnswerProbePermissionAPIError,
		AnswerProbePermissionTimeout,
		AnswerProbePermissionTruncated,
		AnswerProbePermissionMalformed,
		AnswerProbePermissionMissingField,
		AnswerProbePermissionUnknownValue,
		AnswerProbePermissionCapExhausted,
		AnswerProbeGateStopped,
		AnswerProbe("bogus-unrecognized-value"),
	}

	seen := make(map[string]AnswerProbe, len(probes))
	for _, p := range probes {
		in := resumeInputs()
		in.Answers["o/r#42"] = p
		reason, gated := resumeGateSkip(in.Tickets[0], p)
		if !gated {
			t.Fatalf("resumeGateSkip(%q) = (%q, %v), want gated=true for a non-answered probe", p, reason, gated)
		}
		if prior, ok := seen[reason]; ok {
			t.Fatalf("AnswerProbe values %q and %q both produced the identical reason %q, want pairwise-distinct reasons (#446/#598)", prior, p, reason)
		}
		seen[reason] = p
	}

	// #910: the missing-answer-comment-ID reason is not produced by
	// resumeGateSkip (the closed-set switch is untouched), so it is checked
	// against the same reason set separately -- plus the draft-status reason
	// that also sits in the resume block.
	if reasonAnswerCommentIDMissing != "escalation answer comment id missing" {
		t.Errorf("reasonAnswerCommentIDMissing = %q, want the exact documented text", reasonAnswerCommentIDMissing)
	}
	if prior, ok := seen[reasonAnswerCommentIDMissing]; ok {
		t.Errorf("reasonAnswerCommentIDMissing collides with the reason for AnswerProbe %q, want a distinct reason (#446/#598)", prior)
	}
	if reasonAnswerCommentIDMissing == reasonDraftNotAwaitingInput {
		t.Errorf("reasonAnswerCommentIDMissing collides with reasonDraftNotAwaitingInput %q", reasonDraftNotAwaitingInput)
	}
}

// TestDecideResumeCountsIntoDispatchedThisPass covers the Test Strategy
// table's "a resume counts into dispatchedThisPass" case: a resumed ticket
// fills the concurrency cap exactly like an ordinary dispatch, so a second,
// otherwise-eligible ordinary Planned ticket in the same pass is capped.
func TestDecideResumeCountsIntoDispatchedThisPass(t *testing.T) {
	in := resumeInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = append(in.Tickets, authorized(Ticket{Repo: "o/r", Number: 43, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}))
	in.Plans = append(in.Plans, Plan{Repo: "o/r", Path: ".plans/43-x.md", TicketID: 43, Status: "planned", Sha256: testPlanSha})

	got := Decide(in)
	if len(got) != 2 {
		t.Fatalf("got %d decisions, want 2: %+v", len(got), got)
	}
	if got[0].Ticket.Number != 42 || got[0].Action != ActionDispatch || !got[0].Resume {
		t.Fatalf("#42 = %+v, want a resumed dispatch", got[0])
	}
	if got[1].Ticket.Number != 43 || got[1].Action != ActionSkip || got[1].Reason != "concurrency cap reached" {
		t.Fatalf("#43 = %+v, want a concurrency-cap skip (proves the resume filled the cap)", got[1])
	}
}

// TestDecideNonInputNeededTicketIgnoresAnswersMap covers the Test Strategy
// table's non-regression case: a ticket that never carried Input Needed
// dispatches byte-identically to the pre-#827 behavior, Resume=false, even
// when Inputs.Answers happens to hold an entry keyed to it.
func TestDecideNonInputNeededTicketIgnoresAnswersMap(t *testing.T) {
	in := baseInputs()
	in.Answers = map[string]AnswerProbe{planKey("o/r", 42): AnswerProbeAnswered}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	if got[0].Resume {
		t.Error("a non-Input-Needed ticket must never resume, regardless of a populated Answers map")
	}
}

// -- #828: stage-aware Refined pickup and autonomous re-plan ----------------

// planningCandidateInputs is the planning-pickup happy path: one Refined
// ticket #42 with no plan file and dispatch.planRefined enabled.
func planningCandidateInputs() Inputs {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Tickets[0].Labels = []string{"Refined"}
	in.Plans = nil
	return in
}

// trustedPlanning builds an Inputs.PlanningTrust map marking every key
// trusted (#847). The trust gate is default-deny on a map miss, so every
// planning or re-plan fixture that expects to reach a later gate carries an
// explicit trusted entry for its own ticket, mirroring leanAutonomy.
func trustedPlanning(keys ...string) map[string]PlanningTrustProbe {
	m := make(map[string]PlanningTrustProbe, len(keys))
	for _, k := range keys {
		m[k] = PlanningTrustProbe{Class: PlanningTrustTrusted}
	}
	return m
}

// -- #847: planning trust gate ------------------------------------------------

// planningTrustReasonCases is every trust-map entry shape and the exact
// fresh-pickup reason it must produce.
var planningTrustReasonCases = []struct {
	name     string
	entry    *PlanningTrustProbe // nil is a map miss
	reason   string
	dispatch bool
}{
	{"trusted", &PlanningTrustProbe{Class: PlanningTrustTrusted}, "plan — Refined, no plan file", true},
	{"author denied", &PlanningTrustProbe{Class: PlanningTrustAuthorDenied}, "planning held: ticket author lacks write permission", false},
	{"comment denied", &PlanningTrustProbe{Class: PlanningTrustCommentDenied, CommentID: 1234567}, "planning held: comment 1234567 author not trusted", false},
	{"trust unresolved", &PlanningTrustProbe{Class: PlanningTrustUnresolved}, "planning held: ticket trust unresolved", false},
	{"permission unresolved", &PlanningTrustProbe{Class: PlanningTrustPermissionUnresolved}, "planning held: ticket trust permission unresolved", false},
	{"map miss", nil, "planning held: ticket trust probe unrecognized", false},
	{"zero-value class", &PlanningTrustProbe{}, "planning held: ticket trust probe unrecognized", false},
	{"unknown class", &PlanningTrustProbe{Class: PlanningTrust("bogus")}, "planning held: ticket trust probe unrecognized", false},
	{"comment denied with zero id", &PlanningTrustProbe{Class: PlanningTrustCommentDenied}, "planning held: ticket trust probe unrecognized", false},
	{"comment denied with negative id", &PlanningTrustProbe{Class: PlanningTrustCommentDenied, CommentID: -3}, "planning held: ticket trust probe unrecognized", false},
	{"trusted class carrying an id stays trusted", &PlanningTrustProbe{Class: PlanningTrustTrusted, CommentID: 5}, "plan — Refined, no plan file", true},
}

// TestDecidePlanningTrust_FreshPickupReasons covers AC1-AC5 and AC7 on the
// fresh Refined pickup: each trust class maps to its exact, content-distinct
// reason, and only a trusted entry dispatches.
func TestDecidePlanningTrust_FreshPickupReasons(t *testing.T) {
	for _, c := range planningTrustReasonCases {
		t.Run(c.name, func(t *testing.T) {
			in := planningCandidateInputs()
			in.PlanningTrust = map[string]PlanningTrustProbe{}
			if c.entry != nil {
				in.PlanningTrust["o/r#42"] = *c.entry
			}
			got := Decide(in)
			if len(got) != 1 {
				t.Fatalf("got %d decisions, want 1", len(got))
			}
			d := got[0]
			if d.Reason != c.reason {
				t.Errorf("reason = %q, want %q", d.Reason, c.reason)
			}
			if c.dispatch != (d.Action == ActionDispatch) {
				t.Errorf("action = %q, want dispatch=%v", d.Action, c.dispatch)
			}
			if c.dispatch && !d.Planning {
				t.Error("a trusted pickup must still dispatch with Planning: true")
			}
		})
	}
}

// TestDecidePlanningTrust_NilMapHoldsFreshPickup: a nil trust map (a pass that
// never probed) is a map miss and fails closed.
func TestDecidePlanningTrust_NilMapHoldsFreshPickup(t *testing.T) {
	in := planningCandidateInputs()
	in.PlanningTrust = nil
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "planning held: ticket trust probe unrecognized", ""}})
}

// TestDecidePlanningTrust_ReplanReasons covers AC8 (and AC7 on the re-plan
// path): a stale Planned ticket that fails the trust gate composes the trust
// reason with the existing "plan stale, re-plan blocked: " prefix.
func TestDecidePlanningTrust_ReplanReasons(t *testing.T) {
	for _, c := range planningTrustReasonCases {
		t.Run(c.name, func(t *testing.T) {
			in := staleReplanInputs()
			in.PlanningTrust = map[string]PlanningTrustProbe{}
			if c.entry != nil {
				in.PlanningTrust["o/r#42"] = *c.entry
			}
			want := "plan stale, re-plan blocked: " + c.reason
			if c.dispatch {
				want = "re-plan — plan stale"
			}
			got := Decide(in)
			if len(got) != 1 {
				t.Fatalf("got %d decisions, want 1", len(got))
			}
			if got[0].Reason != want {
				t.Errorf("reason = %q, want %q", got[0].Reason, want)
			}
			if c.dispatch != (got[0].Action == ActionDispatch) {
				t.Errorf("action = %q, want dispatch=%v", got[0].Action, c.dispatch)
			}
			if c.dispatch && (!got[0].Planning || !got[0].Replan) {
				t.Error("a trusted re-plan must still dispatch with Planning and Replan set")
			}
		})
	}
}

// TestDecidePlanningTrust_NonCandidatesKeepTheirReasons: a ticket the
// candidate predicate rejects never consults the trust map, so an empty map
// leaves today's reasons byte-identical.
func TestDecidePlanningTrust_NonCandidatesKeepTheirReasons(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(in *Inputs)
		reason string
	}{
		{"assigned to someone else", func(in *Inputs) { in.Tickets[0].Assignees = []string{"someone"} }, "assigned to @someone"},
		{"multiple assignees", func(in *Inputs) { in.Tickets[0].Assignees = []string{"octocat", "someone"} }, "multiple assignees"},
		{"unassigned", func(in *Inputs) { in.Tickets[0].Assignees = nil }, "unassigned"},
		{"already Working", func(in *Inputs) { in.Tickets[0].Labels = []string{"Refined", "Working"} }, "already Working"},
		{"Blocked", func(in *Inputs) { in.Tickets[0].Labels = []string{"Refined", "Blocked"} }, "blocked"},
		{"repo not lean", func(in *Inputs) { in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyInteractive} }, "repo autonomy not lean"},
		{"attended-narrowed repo", func(in *Inputs) { in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyAttended} }, reasonAutonomyAttended},
		{"planRefined off", func(in *Inputs) { in.Config.PlanRefined = false }, "not Planned"},
		{"main sync diverged", func(in *Inputs) { in.Tickets[0].MainSync = MainSyncDiverged }, "local main diverged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := planningCandidateInputs()
			in.PlanningTrust = nil
			c.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, c.reason, ""}})
		})
	}
}

// TestDecidePlanningTrust_CaseInsensitiveSoleAssigneeIsACandidate: the
// predicate compares the assignee with CurrentUser case-insensitively, like
// rule 2, so a differently-cased sole assignee is still gated.
func TestDecidePlanningTrust_CaseInsensitiveSoleAssigneeIsACandidate(t *testing.T) {
	in := planningCandidateInputs()
	in.Tickets[0].Assignees = []string{"OctoCat"}
	in.PlanningTrust = nil
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "planning held: ticket trust probe unrecognized", ""}})
}

// TestDecidePlanningTrust_HeldPickupTakesNoSlot: a held planning candidate
// never counts against the concurrency cap, so a later trusted candidate in
// the same pass still dispatches at cap 1.
func TestDecidePlanningTrust_HeldPickupTakesNoSlot(t *testing.T) {
	in := planningCandidateInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 41, Labels: []string{"Refined"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 42, Labels: []string{"Refined"}, Assignees: []string{"octocat"}},
	}
	in.PlanningTrust = map[string]PlanningTrustProbe{
		"o/r#41": {Class: PlanningTrustCommentDenied, CommentID: 77},
		"o/r#42": {Class: PlanningTrustTrusted},
	}
	got := Decide(in)
	if len(got) != 2 || got[0].Reason != "planning held: comment 77 author not trusted" || got[1].Action != ActionDispatch {
		t.Fatalf("decisions = %+v, want #41 held and #42 dispatched", got)
	}
}

// TestDecidePlanningTrust_OrdinaryPlannedAndResumeIgnoreTrust covers AC13:
// ordinary Planned dispatch and an answered Input Needed resume never consult
// the trust map, whatever it holds.
func TestDecidePlanningTrust_OrdinaryPlannedAndResumeIgnoreTrust(t *testing.T) {
	denied := map[string]PlanningTrustProbe{"o/r#42": {Class: PlanningTrustAuthorDenied}}

	t.Run("ordinary Planned", func(t *testing.T) {
		for _, trust := range []map[string]PlanningTrustProbe{nil, denied} {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.PlanningTrust = trust
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
		}
	})
	t.Run("resume", func(t *testing.T) {
		for _, trust := range []map[string]PlanningTrustProbe{nil, denied} {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.Tickets[0].Labels = []string{"Input Needed"}
			in.Plans[0].Status = "awaiting-input"
			in.Answers = map[string]AnswerProbe{"o/r#42": AnswerProbeAnswered}
			in.AnswerCommentIDs = map[string]int64{"o/r#42": 12}
			in.PlanningTrust = trust
			got := Decide(in)
			if len(got) != 1 || got[0].Action != ActionDispatch || !got[0].Resume || got[0].Reason != "resume — human answered" {
				t.Errorf("decisions = %+v, want an unchanged resume dispatch", got)
			}
		}
	})
}

// TestDecidePlanRefinedFlagOff_RefinedNoPlanSkipsNotPlanned locks in the
// flag-off regression: a Refined ticket with no plan must skip with exactly
// "not Planned", byte-identical to pre-#828 behavior, even though it would be
// a planning candidate if the flag were on.
func TestDecidePlanRefinedFlagOff_RefinedNoPlanSkipsNotPlanned(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].Labels = []string{"Refined"}
	in.Plans = nil
	// PlanRefined stays false via testConfig()'s pinned default.
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "not Planned", ""}})
}

// TestDecidePlanRefinedFlagOff_StalePlanSkipsPlanStaleRePlan locks in the
// flag-off regression: a stale plan must still terminally skip with exactly
// "plan stale, re-plan", byte-identical to pre-#828 behavior.
func TestDecidePlanRefinedFlagOff_StalePlanSkipsPlanStaleRePlan(t *testing.T) {
	in := baseInputs()
	in.Plans[0].CommitsBehind = 10
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "plan stale, re-plan", ""}})
}

// TestDecidePlanningPickup_RefinedNoPlanDispatches covers the flag-on
// planning-pickup happy path: Refined + no plan -> ActionDispatch,
// Planning: true, Replan: false, Plan == nil, reason
// "plan — Refined, no plan file".
func TestDecidePlanningPickup_RefinedNoPlanDispatches(t *testing.T) {
	in := planningCandidateInputs()

	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	d := got[0]
	if d.Action != ActionDispatch {
		t.Fatalf("action = %q, want %q (reason %q)", d.Action, ActionDispatch, d.Reason)
	}
	if !d.Planning {
		t.Error("Planning = false, want true")
	}
	if d.Replan {
		t.Error("Replan = true, want false")
	}
	if d.Plan != nil {
		t.Errorf("Plan = %+v, want nil", d.Plan)
	}
	if want := "plan — Refined, no plan file"; d.Reason != want {
		t.Errorf("reason = %q, want %q", d.Reason, want)
	}
}

// TestDecidePlanningPickup_RefinedWithExistingPlanUnchanged covers the Test
// Strategy table's "Refined + an existing plan -> unchanged behavior" case:
// a Refined ticket that lacks the Planned label is never a planning
// candidate once a plan already exists (planning requires Plan == nil), so
// it still skips "not Planned" exactly as before #828.
func TestDecidePlanningPickup_RefinedWithExistingPlanUnchanged(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.Tickets[0].Labels = []string{"Refined"} // no Planned label; a plan file exists
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "not Planned", ""}})
}

// TestDecidePlanningPickup_RefinedPlannedNoPlanStillNoPlanFile covers the
// Test Strategy table's "Refined + Planned + no plan -> still 'no plan
// file'" case: the planning-candidate predicate explicitly excludes tickets
// that already carry Planned (the Assumptions section's race-avoidance
// rule), so this stays the reconciler's plan-invalid territory, not a
// planning dispatch.
func TestDecidePlanningPickup_RefinedPlannedNoPlanStillNoPlanFile(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.Tickets[0].Labels = []string{"Refined", "Planned"}
	in.Plans = nil
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "no plan file", ""}})
}

// TestDecidePlanningPickup_StillGatedByEarlierBoardStateChecks covers the
// Test Strategy table's "planning candidate still skipped by each earlier
// gate" requirement: main-sync, Working, Blocked, open PR, the stage gate,
// and the assignee gate all still gate a planning candidate with their
// today's reasons.
func TestDecidePlanningPickup_StillGatedByEarlierBoardStateChecks(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			name:   "main sync diverged",
			mutate: func(in *Inputs) { in.Tickets[0].MainSync = MainSyncDiverged },
			want:   wantDecision{42, ActionSkip, "local main diverged", ""},
		},
		{
			name:   "already Working",
			mutate: func(in *Inputs) { in.Tickets[0].Labels = []string{"Refined", "Working"} },
			want:   wantDecision{42, ActionSkip, "already Working", ""},
		},
		{
			name:   "Blocked",
			mutate: func(in *Inputs) { in.Tickets[0].Labels = []string{"Refined", "Blocked"} },
			want:   wantDecision{42, ActionSkip, "blocked", ""},
		},
		{
			name:   "open PR",
			mutate: func(in *Inputs) { in.Tickets[0].HasOpenPR = true },
			want:   wantDecision{42, ActionSkip, "open PR exists", ""},
		},
		{
			name: "stage gate finalized",
			mutate: func(in *Inputs) {
				in.Tickets[0].Stage = "finalized"
				in.Tickets[0].StageProbe = StageProbePresent
			},
			want: wantDecision{42, ActionSkip, "pipeline finalized (reset to re-dispatch)", ""},
		},
		{
			name:   "unassigned",
			mutate: func(in *Inputs) { in.Tickets[0].Assignees = nil },
			want:   wantDecision{42, ActionSkip, "unassigned", ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := planningCandidateInputs()
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// TestDecidePlanningPickup_StillGatedByLaterGates covers the Test Strategy
// table's "planning candidate still skipped by each later gate" requirement:
// the dependency gate, daemon-unreachable, need-input pause, concurrency
// cap, daily quota, quiet hours, and budget gates all still gate a planning
// candidate with their today's reasons.
func TestDecidePlanningPickup_StillGatedByLaterGates(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			name: "dependency gate",
			mutate: func(in *Inputs) {
				in.Tickets[0].DependsOn = []int{100}
				in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateOpen}
			},
			want: wantDecision{42, ActionSkip, fmt.Sprintf(reasonDependencyWaitingFmt, 100), ""},
		},
		{
			name:   "daemon unreachable",
			mutate: func(in *Inputs) { in.Snapshot = nil },
			want:   wantDecision{42, ActionSkip, "daemon unreachable", ""},
		},
		{
			name: "need-input pause",
			mutate: func(in *Inputs) {
				in.Config.NeedInputThreshold = 1
				in.Snapshot = snapshot(0, 1)
			},
			want: wantDecision{42, ActionSkip, "need-input pause", ""},
		},
		{
			name: "concurrency cap reached",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached", ""},
		},
		{
			name: "daily quota reached",
			mutate: func(in *Inputs) {
				in.Config.DailyQuota = quotaPtr(1)
				in.DailyQuota = DailyQuotaState{Read: true, Used: 1}
			},
			want: wantDecision{42, ActionSkip, "daily quota reached", ""},
		},
		{
			name: "quiet hours",
			mutate: func(in *Inputs) {
				in.Config.QuietHours = &QuietHours{StartHour: 22, EndHour: 7}
				in.Now = time.Date(2026, 7, 10, 23, 0, 0, 0, time.UTC)
			},
			want: wantDecision{42, ActionSkip, "quiet hours", ""},
		},
		{
			name:   "budget exhausted",
			mutate: func(in *Inputs) { in.Budgets = FloorProvider{Floors: map[string]float64{"claude": 0}} },
			want:   wantDecision{42, ActionSkip, "estimated token budget exhausted", ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := planningCandidateInputs()
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// TestDecidePlanningPickup_CountsIntoDispatchedThisPass covers the Test
// Strategy table's "a planning dispatch counts into dispatchedThisPass
// (multi-ticket cap test)" requirement: a planning dispatch fills the
// concurrency cap exactly like an ordinary dispatch.
func TestDecidePlanningPickup_CountsIntoDispatchedThisPass(t *testing.T) {
	in := planningCandidateInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = append(in.Tickets, Ticket{Repo: "o/r", Number: 43, Labels: []string{"Refined"}, Assignees: []string{"octocat"}})
	in.PlanningTrust = trustedPlanning("o/r#42", "o/r#43")

	got := Decide(in)
	if len(got) != 2 {
		t.Fatalf("got %d decisions, want 2: %+v", len(got), got)
	}
	if got[0].Ticket.Number != 42 || got[0].Action != ActionDispatch || !got[0].Planning {
		t.Fatalf("#42 = %+v, want a planning dispatch", got[0])
	}
	if got[1].Ticket.Number != 43 || got[1].Action != ActionSkip || got[1].Reason != "concurrency cap reached" {
		t.Fatalf("#43 = %+v, want a concurrency-cap skip (proves the planning dispatch filled the cap)", got[1])
	}
}

// TestDecideReplan_StalePlanFlagOnDispatches covers the flag-on autonomous
// re-plan happy path: a stale plan with PlanRefined on -> ActionDispatch,
// Planning: true, Replan: true, Plan != nil, reason "re-plan — plan stale".
func TestDecideReplan_StalePlanFlagOnDispatches(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Plans[0].CommitsBehind = 10 // stale: exceeds testConfig's tolerance of 5

	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	d := got[0]
	if d.Action != ActionDispatch {
		t.Fatalf("action = %q, want %q (reason %q)", d.Action, ActionDispatch, d.Reason)
	}
	if !d.Planning || !d.Replan {
		t.Errorf("Planning = %v, Replan = %v, want both true", d.Planning, d.Replan)
	}
	if d.Plan == nil {
		t.Error("Plan = nil, want non-nil (the stale plan itself)")
	}
	if want := "re-plan — plan stale"; d.Reason != want {
		t.Errorf("reason = %q, want %q", d.Reason, want)
	}
}

// TestDecideReplan_StillBlockedByDependencyGate covers the Test Strategy
// table's "a re-plan is still blocked by the dependency gate" ordering
// assertion, mirroring TestDecideDependencyGate_OrderingAfterPlanFreshness:
// with the flag ON, a stale-plan-plus-open-dependency ticket now falls
// through rule 4 (replanning, not skipping) and is skipped by the dependency
// gate instead, reporting the dependency reason rather than
// "plan stale, re-plan".
func TestDecideReplan_StillBlockedByDependencyGate(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Plans[0].CommitsBehind = 10 // stale
	in.Tickets[0].DependsOn = []int{100}
	in.Tickets[0].DependencyStates = map[int]DependencyState{100: DependencyStateOpen}

	want := fmt.Sprintf(reasonDependencyWaitingFmt, 100)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
}

// TestDecideReplan_StillBlockedBySiblingSerialization covers the Test
// Strategy table's "a re-plan is still blocked by ... sibling serialization"
// requirement: a stale, plan-fresh-gate-passing child ticket whose sibling
// is active still waits on it.
func TestDecideReplan_StillBlockedBySiblingSerialization(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 41, Labels: []string{"Working"}},
		authorized(Ticket{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
		{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40, CommitsBehind: 10, Sha256: testPlanSha},
	}
	assertDecisions(t, Decide(in), []wantDecision{
		{41, ActionSkip, "not Planned", ""},
		{42, ActionSkip, "waiting on sibling #41", ""},
	})

	// Positive control: with the sibling idle the same fixture re-plans, so the
	// authorization hold is not what skipped it above.
	in.Tickets[0].Labels = nil
	assertDecisions(t, Decide(in), []wantDecision{
		{41, ActionSkip, "not Planned", ""},
		{42, ActionDispatch, "re-plan — plan stale", "claude"},
	})
}

// TestDecideReplan_StillBlockedByCapacityAndBudgetGates covers the Test
// Strategy table's "a re-plan is still blocked by ... capacity/budget gates"
// requirement.
func TestDecideReplan_StillBlockedByCapacityAndBudgetGates(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			name: "concurrency cap reached",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached", ""},
		},
		{
			name: "daily quota reached",
			mutate: func(in *Inputs) {
				in.Config.DailyQuota = quotaPtr(1)
				in.DailyQuota = DailyQuotaState{Read: true, Used: 1}
			},
			want: wantDecision{42, ActionSkip, "daily quota reached", ""},
		},
		{
			name:   "budget exhausted",
			mutate: func(in *Inputs) { in.Budgets = FloorProvider{Floors: map[string]float64{"claude": 0}} },
			want:   wantDecision{42, ActionSkip, "estimated token budget exhausted", ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.PlanningTrust = trustedPlanning("o/r#42")
			in.Plans[0].CommitsBehind = 10
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// -- #851: gated checkout states (NotMain/Detached/Missing) gate every
// pickup type; per-repository lean-authorization gate -------------------
//
// Design note (Phase 3/red): decide.go does not define reason constants for
// these new gates yet (that is Phase 4's job), so the exact skip-reason
// strings below are literal, chosen here as the contract Phase 4 must
// satisfy, mirroring the existing reasonMainDiverged/reasonMainSyncFailed
// convention:
//   - MainSyncNotMain  -> "local main not on main"
//   - MainSyncDetached -> "local main detached"
//   - MainSyncMissing  -> "local main missing"
//   - RepoAutonomyInteractive -> "repo autonomy not lean"
//   - RepoAutonomyMissing    -> "repo config missing"
//   - RepoAutonomyMalformed  -> "repo config malformed"
//   - RepoAutonomyUnreadable -> "repo config unreadable"
//   - unrecognized/nil-map-miss/zero-value RepoAutonomy -> "repo autonomy probe unrecognized"
//   - the composed stale/re-plan-denied-by-autonomy reason is
//     fmt.Sprintf("plan stale, re-plan blocked: %s", <the autonomy reason above>)

// TestDecideMainSyncGate_NewCheckoutStatesGateEveryPickupType covers the
// plan's Q&A 1 resolution: each of the three new gated checkout states
// (NotMain, Detached, Missing) must gate ALL pickup types for that repo --
// an ordinary already-Planned dispatch, a fresh Refined planning candidate,
// and an autonomous re-plan candidate alike -- not only planning/re-plan,
// exactly like the existing MainSyncDiverged/MainSyncFailed gates.
func TestDecideMainSyncGate_NewCheckoutStatesGateEveryPickupType(t *testing.T) {
	tests := []struct {
		name       string
		mainSync   MainSync
		wantReason string
	}{
		{"not main", MainSyncNotMain, "local main not on main"},
		{"detached", MainSyncDetached, "local main detached"},
		{"missing", MainSyncMissing, "local main missing"},
	}
	for _, tc := range tests {
		t.Run(tc.name+"/ordinary Planned pickup", func(t *testing.T) {
			in := baseInputs()
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
		t.Run(tc.name+"/fresh Refined planning candidate", func(t *testing.T) {
			in := planningCandidateInputs()
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
		t.Run(tc.name+"/autonomous re-plan candidate", func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.Plans[0].CommitsBehind = 10 // stale
			in.Tickets[0].MainSync = tc.mainSync
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
	}

	// Content-specific cross-checks (#446/#598): the three new reasons must
	// never collapse into each other or into the pre-existing
	// diverged/failed reasons.
	reasons := map[string]string{
		"not main": "local main not on main",
		"detached": "local main detached",
		"missing":  "local main missing",
	}
	seen := map[string]string{}
	for name, r := range reasons {
		if prior, ok := seen[r]; ok {
			t.Fatalf("both %q and %q share the reason %q -- must be distinct", prior, name, r)
		}
		seen[r] = name
		if r == reasonMainDiverged || r == reasonMainSyncFailed {
			t.Fatalf("%q must not collapse into an existing mainsync reason (%q or %q)", r, reasonMainDiverged, reasonMainSyncFailed)
		}
	}
}

// TestDecideMainSyncGate_SyncedIsUngated covers the plan's requirement that
// MainSyncSynced (unlike the three new checkout states above) stays ungated,
// unchanged by #851.
func TestDecideMainSyncGate_SyncedIsUngated(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].MainSync = MainSyncSynced
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideAutonomyGate_Matrix covers the full RepoAutonomy config-state
// matrix for a fresh Refined planning candidate: lean allows the planning
// dispatch through; every other classification denies with its own distinct
// reason (default-deny).
func TestDecideAutonomyGate_Matrix(t *testing.T) {
	tests := []struct {
		name       string
		autonomy   RepoAutonomy
		wantAction Action
		wantReason string
	}{
		{"lean dispatches", RepoAutonomyLean, ActionDispatch, "plan — Refined, no plan file"},
		{"interactive denies", RepoAutonomyInteractive, ActionSkip, "repo autonomy not lean"},
		{"missing config denies", RepoAutonomyMissing, ActionSkip, "repo config missing"},
		{"malformed config denies", RepoAutonomyMalformed, ActionSkip, "repo config malformed"},
		{"unreadable config denies", RepoAutonomyUnreadable, ActionSkip, "repo config unreadable"},
		// #877: a repo this pass never confirmed a successful `git fetch
		// origin` for denies with its own distinct, explicitly retryable
		// reason -- never silently falls back to a prior pass's verdict.
		{"fetch unconfirmed denies", RepoAutonomyFetchUnconfirmed, ActionSkip, reasonAutonomyFetchUnconfirmed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := planningCandidateInputs()
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": tc.autonomy}
			got := Decide(in)
			if len(got) != 1 {
				t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
			}
			if got[0].Action != tc.wantAction {
				t.Errorf("action = %q, want %q (reason %q)", got[0].Action, tc.wantAction, got[0].Reason)
			}
			if got[0].Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", got[0].Reason, tc.wantReason)
			}
		})
	}
}

// TestDecideAutonomyGate_NilMapDefaultDenies covers the "no permissive zero
// value" contract (mirroring DependencyState/AnswerProbe): a nil
// Inputs.RepoAutonomy map (no probe result at all for this repo) must
// default-deny with its own distinct reason, not silently permit.
func TestDecideAutonomyGate_NilMapDefaultDenies(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = nil
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "repo autonomy probe unrecognized", ""}})
}

// TestDecideAutonomyGate_ZeroValueDefaultDenies covers the same "no
// permissive zero value" contract for an explicit zero-value RepoAutonomy(""
// ) entry (a map lookup hit on an unset value), which must land in the same
// default-deny branch as the nil-map case above, not its own separate
// silent pass-through.
func TestDecideAutonomyGate_ZeroValueDefaultDenies(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomy("")}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "repo autonomy probe unrecognized", ""}})
}

// TestDecideAutonomyGate_UnrecognizedValueDefaultDenies covers an
// unregistered RepoAutonomy value (a future/garbled probe result) hitting
// the same default-deny branch, per #598's asserted-default-branch
// requirement.
func TestDecideAutonomyGate_UnrecognizedValueDefaultDenies(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomy("bogus")}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "repo autonomy probe unrecognized", ""}})
}

// TestDecideAutonomyGate_UnrecognizedValueDoesNotCollapseIntoFetchUnconfirmed
// guards against a regression that maps every unrecognized/default case onto
// the new #877 reasonAutonomyFetchUnconfirmed reason: an unregistered
// RepoAutonomy value must still resolve the pre-existing
// reasonAutonomyUnknown, distinct from the new fetch-specific reason
// (#446/#598 content-specific default-branch assertion).
func TestDecideAutonomyGate_UnrecognizedValueDoesNotCollapseIntoFetchUnconfirmed(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomy("bogus")}
	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	if got[0].Reason != reasonAutonomyUnknown {
		t.Errorf("reason = %q, want %q", got[0].Reason, reasonAutonomyUnknown)
	}
	if got[0].Reason == reasonAutonomyFetchUnconfirmed {
		t.Fatalf("an unrecognized RepoAutonomy value must not collapse into reasonAutonomyFetchUnconfirmed, got %q", got[0].Reason)
	}
}

// TestDecideAutonomyGate_FetchUnconfirmed_HoldsFreshPlanningPickup covers the
// #877 fetch-gating requirement directly at the planning-pickup site: a repo
// whose fetch did not succeed this pass (RepoAutonomyFetchUnconfirmed) must
// hold a fresh Refined planning candidate with its own distinct, explicitly
// retryable reason.
func TestDecideAutonomyGate_FetchUnconfirmed_HoldsFreshPlanningPickup(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyFetchUnconfirmed}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonAutonomyFetchUnconfirmed, ""}})
}

// TestDecideAutonomyGate_PlanRefinedFalseIgnoresAutonomyEntirely is the
// plan's Assumptions-section regression: autonomy is only ever consulted
// when Config.PlanRefined is true, so every PlanRefined: false decision must
// stay byte-identical to today (the happy-path "dispatch" reason) no matter
// what RepoAutonomy says -- the fleet-wide kill switch off means the new
// gate is never even reached.
func TestDecideAutonomyGate_PlanRefinedFalseIgnoresAutonomyEntirely(t *testing.T) {
	autonomies := []RepoAutonomy{
		RepoAutonomyLean, RepoAutonomyInteractive, RepoAutonomyMissing,
		RepoAutonomyMalformed, RepoAutonomyUnreadable, RepoAutonomy("bogus"), RepoAutonomy(""),
	}
	for _, a := range autonomies {
		t.Run(string(a), func(t *testing.T) {
			in := baseInputs() // PlanRefined stays false via testConfig()'s pinned default
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": a}
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
		})
	}
}

// TestDecideAutonomyGate_OrdinaryPlannedPickupUnaffectedByAutonomy covers
// the plan's explicit "ordinary Planned pickup on a lean-gated repo is
// unaffected by autonomy (only by checkout state)" requirement: with
// PlanRefined true (the fleet kill switch on) but a ticket that is already
// Planned with a fresh (non-stale) plan -- never a planning or re-plan
// candidate -- every RepoAutonomy value, including the denying ones, must
// leave the ordinary dispatch untouched.
func TestDecideAutonomyGate_OrdinaryPlannedPickupUnaffectedByAutonomy(t *testing.T) {
	autonomies := []RepoAutonomy{
		RepoAutonomyLean, RepoAutonomyInteractive, RepoAutonomyMissing,
		RepoAutonomyMalformed, RepoAutonomyUnreadable,
		// #877: a fetch outage must never hold ordinary already-Planned
		// implementation work -- only freshness-dependent planning/re-plan.
		RepoAutonomyFetchUnconfirmed,
	}
	for _, a := range autonomies {
		t.Run(string(a), func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": a}
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
		})
	}
}

// TestDecideAutonomyGate_ReplanDeniedComposesStaleAndAutonomyReason covers
// the plan's "composed reason string on the stale/re-plan path" requirement:
// a stale plan with PlanRefined on but a denying RepoAutonomy must not
// terminate with the flag-off literal "plan stale, re-plan" (which would
// misleadingly imply the flag itself is off) nor with the bare autonomy
// reason alone (which would lose the staleness context) -- it composes both
// facts into one reason.
func TestDecideAutonomyGate_ReplanDeniedComposesStaleAndAutonomyReason(t *testing.T) {
	tests := []struct {
		name       string
		autonomy   RepoAutonomy
		wantReason string
	}{
		{"interactive", RepoAutonomyInteractive, "plan stale, re-plan blocked: repo autonomy not lean"},
		{"missing config", RepoAutonomyMissing, "plan stale, re-plan blocked: repo config missing"},
		{"malformed config", RepoAutonomyMalformed, "plan stale, re-plan blocked: repo config malformed"},
		{"unreadable config", RepoAutonomyUnreadable, "plan stale, re-plan blocked: repo config unreadable"},
		// #877: an autonomous re-plan on a fetch outage composes the same
		// staleness-plus-autonomy shape, naming the fetch-specific reason.
		{"fetch unconfirmed", RepoAutonomyFetchUnconfirmed, "plan stale, re-plan blocked: " + reasonAutonomyFetchUnconfirmed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": tc.autonomy}
			in.Plans[0].CommitsBehind = 10 // stale
			got := Decide(in)
			assertDecisions(t, got, []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
			if got[0].Reason == "plan stale, re-plan" {
				t.Fatalf("a denied re-plan must not collapse into the flag-off literal %q", "plan stale, re-plan")
			}
		})
	}
}

// TestDecideAutonomyGate_ReplanLeanDispatches is the replan-side positive
// counterpart: a stale plan with PlanRefined on and a lean RepoAutonomy
// dispatches as an autonomous re-plan exactly as before #851 (the existing
// TestDecideReplan_StalePlanFlagOnDispatches, now updated to grant lean
// explicitly, covers the full assertion shape; this pins the matrix
// membership alongside the denied cases above for a single readable table).
func TestDecideAutonomyGate_ReplanLeanDispatches(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Plans[0].CommitsBehind = 10 // stale
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "re-plan — plan stale", "claude"}})
}

// -- planning.attended fleet switch (#1086) ----------------------------------
//
// RepoAutonomyAttended is produced only by RunOnce's narrowing step (never by
// the probe), mapping RepoAutonomyLean -> RepoAutonomyAttended when the fleet
// planning.attended switch is on. Decide/autonomyGateSkip need no notion of
// "attended is on" -- they only need a case for the new closed-set value,
// exactly like every other RepoAutonomy denial class.

// TestAutonomyGateSkip_AttendedDenies pins the direct unit-level mapping:
// autonomyGateSkip denies RepoAutonomyAttended with its own distinct reason,
// reasonAutonomyAttended, naming attended mode as the cause rather than
// falling through to the misleading "repo autonomy not lean"
// (reasonAutonomyInteractive) message the ticket forbids.
func TestAutonomyGateSkip_AttendedDenies(t *testing.T) {
	reason, gated := autonomyGateSkip(RepoAutonomyAttended)
	if !gated {
		t.Fatal("autonomyGateSkip(RepoAutonomyAttended) = (_, false), want gated")
	}
	if reason != reasonAutonomyAttended {
		t.Errorf("reason = %q, want %q", reason, reasonAutonomyAttended)
	}
	if reason == reasonAutonomyInteractive {
		t.Fatal("attended must not reuse reasonAutonomyInteractive (misleading: the repo IS lean)")
	}
}

// TestDecideAutonomyGate_AttendedDeniesFreshPlanningPickup covers the AC: a
// fresh Refined planning candidate whose repo autonomy has been narrowed to
// RepoAutonomyAttended (attended mode on, lean -> attended) is denied with
// the attended-specific reason, not the generic "repo autonomy not lean".
func TestDecideAutonomyGate_AttendedDeniesFreshPlanningPickup(t *testing.T) {
	in := planningCandidateInputs()
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyAttended}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonAutonomyAttended, ""}})
}

// TestDecideAutonomyGate_ReplanDeniedComposesStaleAndAttendedReason covers
// the AC: an autonomous re-plan candidate stale beyond tolerance in an
// attended-narrowed repo composes the staleness fact with the attended
// reason ("plan stale, re-plan blocked: <attended reason>"), mirroring every
// other denying RepoAutonomy class, rather than either the flag-off literal
// "plan stale, re-plan" or the bare attended reason alone.
func TestDecideAutonomyGate_ReplanDeniedComposesStaleAndAttendedReason(t *testing.T) {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyAttended}
	in.Plans[0].CommitsBehind = 10 // stale
	want := "plan stale, re-plan blocked: " + reasonAutonomyAttended
	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, want, ""}})
	if got[0].Reason == "plan stale, re-plan" {
		t.Fatalf("a denied re-plan must not collapse into the flag-off literal %q", "plan stale, re-plan")
	}
}

// TestDecideAutonomyGate_OtherClassesUnmaskedByAttended pins the
// narrowing-only invariant's decide.go half: adding RepoAutonomyAttended to
// autonomyGateSkip's switch must never collapse any pre-existing denying
// class's reason into reasonAutonomyAttended -- interactive/missing/
// malformed/unreadable/fetch_unconfirmed each keep their own byte-for-byte
// reason.
func TestDecideAutonomyGate_OtherClassesUnmaskedByAttended(t *testing.T) {
	tests := []struct {
		autonomy   RepoAutonomy
		wantReason string
	}{
		{RepoAutonomyInteractive, reasonAutonomyInteractive},
		{RepoAutonomyMissing, reasonAutonomyMissing},
		{RepoAutonomyMalformed, reasonAutonomyMalformed},
		{RepoAutonomyUnreadable, reasonAutonomyUnreadable},
		{RepoAutonomyFetchUnconfirmed, reasonAutonomyFetchUnconfirmed},
	}
	for _, tc := range tests {
		t.Run(string(tc.autonomy), func(t *testing.T) {
			in := planningCandidateInputs()
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": tc.autonomy}
			got := Decide(in)
			if len(got) != 1 {
				t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
			}
			if got[0].Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", got[0].Reason, tc.wantReason)
			}
			if got[0].Reason == reasonAutonomyAttended {
				t.Fatalf("must not collapse into reasonAutonomyAttended, got %q", got[0].Reason)
			}
		})
	}
}

// -- #852 AC2: mixed valid and malformed dependency lines --------------------

// TestDecideDependencyGate_MixedValidAndMalformedDependency_HeldWithTruncatedToken
// covers AC2: a body containing both a valid, already-closed dependency
// (#10) and a malformed/overflowing token holds the ticket, naming the
// malformed token in the skip reason, and that token is truncated to
// maxDependencyTokenBytes so a hostile digit run can never flood the log
// line.
func TestDecideDependencyGate_MixedValidAndMalformedDependency_HeldWithTruncatedToken(t *testing.T) {
	hugeDigits := strings.Repeat("9", maxDependencyTokenBytes*2)
	body := "Depends on #10\nDepends on #" + hugeDigits

	nums, anomalies := parseDependsOn(body)
	if !equalInts(nums, []int{10}) {
		t.Fatalf("nums = %v, want [10] (the huge digit run must never resolve to a valid dependency)", nums)
	}
	if len(anomalies) != 1 {
		t.Fatalf("anomalies = %v, want exactly one anomaly for the huge digit run", anomalies)
	}
	if len(anomalies[0]) > maxDependencyTokenBytes {
		t.Fatalf("anomaly token length = %d bytes, want truncated to at most maxDependencyTokenBytes (%d)", len(anomalies[0]), maxDependencyTokenBytes)
	}

	in := baseInputs()
	in.Tickets[0].DependsOn = nums
	in.Tickets[0].DependencyStates = map[int]DependencyState{10: DependencyStateClosed}
	in.Tickets[0].DependencyAnomalies = anomalies

	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	d := got[0]
	if d.Action != ActionSkip {
		t.Fatalf("action = %q, want %q (a malformed dependency token must hold the ticket)", d.Action, ActionSkip)
	}
	if !strings.Contains(d.Reason, anomalies[0]) {
		t.Errorf("reason %q does not name the malformed token %q", d.Reason, anomalies[0])
	}
}

// -- #852 AC3: verified plan absence vs. plan-probe errors -------------------

// TestDecidePlanProbeGate_VerifiedAbsence_SkipsNoPlanFile covers AC3's
// "missing" half: a ticket with no PlanProbes entry at all (verified
// absence, the zero value) skips with the existing "no plan file" text --
// proving the new plan-probe gate does not disturb pre-#852 behavior for a
// genuinely absent plan.
func TestDecidePlanProbeGate_VerifiedAbsence_SkipsNoPlanFile(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "no plan file", ""}})
}

// TestDecidePlanProbeGate_UnreadablePlan_SkipsWithDistinctReason covers
// AC3's "unreadable" half: a plan file that exists but could not be read
// (PlanProbeReadError) must skip with a reason distinct from "no plan
// file" -- proving "missing" and "unreadable" produce different decisions
// rather than collapsing into the same skip.
func TestDecidePlanProbeGate_UnreadablePlan_SkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeReadError}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeUnreadable, ""}})
	if got[0].Reason == "no plan file" {
		t.Fatalf("an unreadable plan must not collapse into the verified-absence reason, got %q", got[0].Reason)
	}
}

// -- #852 AC4: a mid-write/malformed plan never launches fresh planning -----

// TestDecidePlanProbeGate_MidWriteMalformedPlan_NeverLaunchesFreshPlanning
// covers AC4, the ticket's headline regression: a Refined ticket (not
// Planned) whose .plans/<id>-*.md exists but is mid-write (truncated front
// matter) must classify PlanProbeParseError and skip -- never fall through
// to the stage-aware planning-pickup gate and launch a fresh, duplicate
// planning session just because ReadPlans produced no matched Plan for it.
func TestDecidePlanProbeGate_MidWriteMalformedPlan_NeverLaunchesFreshPlanning(t *testing.T) {
	in := planningCandidateInputs() // Refined, PlanRefined on, Plans == nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeParseError}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeMalformed, ""}})
	if got[0].Planning {
		t.Fatal("Planning = true, want false -- a plan-probe error must never become a fresh planning candidate")
	}
	if got[0].Action == ActionDispatch {
		t.Fatal("a plan-probe error must never dispatch")
	}
}

// -- #852 AC5: staleness-calculation errors ----------------------------------

// TestDecidePlanProbeGate_StalenessError_SkipsRatherThanTreatingAsFresh
// covers AC5: a plan whose CommitsBehind could not be computed
// (PlanProbeStalenessError) must skip dispatch rather than be silently
// treated as 0-commits-behind (unknown-fresh).
func TestDecidePlanProbeGate_StalenessError_SkipsRatherThanTreatingAsFresh(t *testing.T) {
	in := baseInputs() // Plans[0].CommitsBehind left at its zero value (0)
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeStalenessError}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeStale, ""}})
}

// TestDecidePlanProbeGate_StalenessError_NeverGatesAResumingTicket covers
// AC5's resume-path counter-test: an Input Needed + awaiting-input plan
// with a staleness-probe error still resumes -- staleness is never gated on
// the resume path (rule 4's freshness check is already deliberately skipped
// there).
func TestDecidePlanProbeGate_StalenessError_NeverGatesAResumingTicket(t *testing.T) {
	in := resumeInputs()
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeStalenessError}

	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	if got[0].Action != ActionDispatch || !got[0].Resume {
		t.Fatalf("decision = %+v, want a resumed dispatch (staleness must never gate the resume path)", got[0])
	}
}

// -- #852: default-branch coverage (watch/docs/go-gotchas.md #598) ----------

// TestDecidePlanProbeGate_UnregisteredValueSkipsWithDistinctReason covers
// the Test Strategy's default-branch-coverage requirement: an unregistered
// PlanProbe value must default-deny with its own distinct
// reasonPlanProbeUnknown, not silently collapse into any known reason.
func TestDecidePlanProbeGate_UnregisteredValueSkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbe("bogus")}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeUnknown, ""}})
	for _, r := range []string{"no plan file", reasonPlanProbeUnreadable, reasonPlanProbeMalformed, reasonPlanProbeStale} {
		if got[0].Reason == r {
			t.Fatalf("unrecognized PlanProbe must not collapse into %q", r)
		}
	}
}

// -- #884 AC2-AC4: the new PlanProbe classes (ambiguous, identity mismatch,
// path anomaly) ---------------------------------------------------------

// TestDecidePlanProbeGate_Ambiguous_SkipsWithDistinctReason covers AC3: two
// or more claims on one ticket key must skip with reasonPlanProbeAmbiguous,
// distinct from every other plan-probe reason.
func TestDecidePlanProbeGate_Ambiguous_SkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeAmbiguous}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeAmbiguous, ""}})
}

// TestDecidePlanProbeGate_IdentityMismatch_SkipsWithDistinctReason covers
// AC2/Q2: a filename/front-matter identity mismatch must skip with
// reasonPlanProbeIdentityMismatch, distinct from every other plan-probe
// reason.
func TestDecidePlanProbeGate_IdentityMismatch_SkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeIDMismatch}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbeIdentityMismatch, ""}})
}

// TestDecidePlanProbeGate_PathAnomaly_SkipsWithDistinctReason covers AC6: a
// symlink/directory entry attributable to this ticket must skip with
// reasonPlanProbePathAnomaly, distinct from every other plan-probe reason.
func TestDecidePlanProbeGate_PathAnomaly_SkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Plans = nil
	in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbePathAnomaly}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanProbePathAnomaly, ""}})
}

// -- #884 Q5: the plan-inventory gate (rule 0.5) -----------------------------

// TestDecidePlanInventoryGate_Verified_ZeroValuePermissive covers the
// permissive-zero-value contract: an Inputs.PlanInventories map miss (or a
// nil map, baseInputs' own default) never gates -- the happy path dispatches
// exactly as it did before #884.
func TestDecidePlanInventoryGate_Verified_ZeroValuePermissive(t *testing.T) {
	in := baseInputs()
	if in.PlanInventories != nil {
		t.Fatal("test assumption broken: baseInputs must leave PlanInventories nil")
	}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecidePlanInventoryGate_Unreadable_HoldsOrdinaryResumeAndPlanningAlike
// covers Q5's headline guarantee: an unreadable `.plans` directory holds
// EVERY ticket in the repo -- ordinary Planned dispatch, resume (Input
// Needed), and planning pickup (Refined) alike -- each with the same
// reasonPlanInventoryUnreadable reason, since a partial/unreadable
// enumeration can never prove no second file claims any given ticket.
func TestDecidePlanInventoryGate_Unreadable_HoldsOrdinaryResumeAndPlanningAlike(t *testing.T) {
	inventories := map[string]PlanInventory{"o/r": PlanInventoryUnreadable}

	ordinary := baseInputs()
	ordinary.PlanInventories = inventories
	assertDecisions(t, Decide(ordinary), []wantDecision{{42, ActionSkip, reasonPlanInventoryUnreadable, ""}})

	resume := resumeInputs()
	resume.PlanInventories = inventories
	assertDecisions(t, Decide(resume), []wantDecision{{42, ActionSkip, reasonPlanInventoryUnreadable, ""}})

	planning := planningCandidateInputs()
	planning.PlanInventories = inventories
	got := Decide(planning)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanInventoryUnreadable, ""}})
	if got[0].Planning {
		t.Fatal("Planning = true, want false -- an unreadable inventory must never launch a fresh planning pickup")
	}
}

// TestDecidePlanInventoryGate_Partial_HoldsWithDistinctReason covers the
// Partial half of Q5: a mid-enumeration-partial read holds with its own
// distinct reason, not collapsed into the unreadable reason.
func TestDecidePlanInventoryGate_Partial_HoldsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.PlanInventories = map[string]PlanInventory{"o/r": PlanInventoryPartial}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanInventoryPartial, ""}})
	if got[0].Reason == reasonPlanInventoryUnreadable {
		t.Fatal("a partial read must not collapse into the unreadable reason")
	}
}

// TestDecidePlanInventoryGate_UnregisteredValueSkipsWithDistinctReason
// covers the Test Strategy's default-branch-coverage requirement
// (watch/docs/go-gotchas.md #598): an unregistered PlanInventory value must
// default-deny with its own distinct reasonPlanInventoryUnknown, not
// silently collapse into any known reason or (worse) the permissive zero
// value.
func TestDecidePlanInventoryGate_UnregisteredValueSkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.PlanInventories = map[string]PlanInventory{"o/r": PlanInventory("bogus")}

	got := Decide(in)
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, reasonPlanInventoryUnknown, ""}})
	for _, r := range []string{reasonPlanInventoryUnreadable, reasonPlanInventoryPartial} {
		if got[0].Reason == r {
			t.Fatalf("unrecognized PlanInventory must not collapse into %q", r)
		}
	}
}

// -- #881: open-PR inventory completeness gate (openPRGateSkip) -------------
//
// Design note (Phase 3/red): decide.go does not define reason constants or
// openPRGateSkip yet (that is Phase 4's job), so the exact skip-reason
// strings below are literal, chosen here as the observable contract Phase 4
// must satisfy -- mirroring the #851 section's own precedent above (hardcode
// the literal string, not a not-yet-existing decide.go symbol, since the
// rendered string is the real downstream/log-facing behavior, independent of
// whatever Go identifier Phase 4 picks for it):
//   - OpenPRProbeCapExhausted -> "open PR state incomplete: pagination cap exhausted"
//   - OpenPRProbeTruncated    -> "open PR state incomplete: closing-issue references truncated"
//   - OpenPRProbeMalformed    -> "open PR state unreadable: malformed page"
//   - OpenPRProbeTimeout      -> "open PR state unreadable: probe timed out"
//   - OpenPRProbeUnreadable   -> "open PR state unreadable: pagination failed"
//   - unrecognized/default    -> "open PR probe unrecognized"
//
// The OpenPRProbe enum constants themselves (types.go, unlike decide.go's
// reasons) are referenced symbolically below, exactly as openpr_test.go
// already must: both files need the same not-yet-existing type either way,
// so there is no decoupling benefit to hardcoding the enum's underlying
// string the way there is for decide.go's reason text.
//
// openPRGateSkip is called in decideTicket immediately BEFORE the existing
// `if t.HasOpenPR` check (Files to Modify), so an affected repo reports one
// uniform reason across all its tickets rather than falling through to the
// ordinary "open PR exists" check on a probe that could not actually prove
// there is no open PR.

// TestTicketOpenPRProbeZeroValueIsComplete locks in Q2's resolution:
// OpenPRProbeComplete must be the zero value ("") so every pre-#881 Ticket
// construction site (reconcile paths, the ~100 existing test literals across
// this package) keeps today's behavior unchanged without being touched.
func TestTicketOpenPRProbeZeroValueIsComplete(t *testing.T) {
	var tk Ticket
	if tk.OpenPRProbe != OpenPRProbeComplete {
		t.Errorf("zero-value Ticket.OpenPRProbe = %q, want OpenPRProbeComplete", tk.OpenPRProbe)
	}
	if OpenPRProbeComplete != "" {
		t.Errorf("OpenPRProbeComplete = %q, want the empty string (the zero value)", string(OpenPRProbeComplete))
	}
}

// TestDecideOpenPRGate_EachFailureClassSkipsWithDistinctReason covers AC2:
// every non-complete OpenPRProbe classification gates dispatch with its own
// content-specific reason (#446/#598) -- never a bare non-empty check, and
// never collapsing into any other class's reason.
func TestDecideOpenPRGate_EachFailureClassSkipsWithDistinctReason(t *testing.T) {
	tests := []struct {
		name       string
		probe      OpenPRProbe
		wantReason string
	}{
		{"cap exhausted", OpenPRProbeCapExhausted, "open PR state incomplete: pagination cap exhausted"},
		{"truncated", OpenPRProbeTruncated, "open PR state incomplete: closing-issue references truncated"},
		{"malformed", OpenPRProbeMalformed, "open PR state unreadable: malformed page"},
		{"timeout", OpenPRProbeTimeout, "open PR state unreadable: probe timed out"},
		{"unreadable", OpenPRProbeUnreadable, "open PR state unreadable: pagination failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Tickets[0].OpenPRProbe = tc.probe
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.wantReason, ""}})
		})
	}

	seen := map[string]string{}
	for _, tc := range tests {
		if prior, ok := seen[tc.wantReason]; ok {
			t.Fatalf("both %q and %q share the reason %q -- must be distinct", prior, tc.name, tc.wantReason)
		}
		seen[tc.wantReason] = tc.name
	}
}

// TestDecideOpenPRGate_UnrecognizedProbeValueSkipsWithDistinctReason covers
// openPRGateSkip's `default:` branch -- an unregistered OpenPRProbe value
// must default-deny with its own distinct reason, not silently collapse
// into any of the five known classes above, per #598's asserted-default-
// branch requirement.
func TestDecideOpenPRGate_UnrecognizedProbeValueSkipsWithDistinctReason(t *testing.T) {
	in := baseInputs()
	in.Tickets[0].OpenPRProbe = OpenPRProbe("bogus")

	got := Decide(in)
	want := "open PR probe unrecognized"
	assertDecisions(t, got, []wantDecision{{42, ActionSkip, want, ""}})
	for _, r := range []string{
		"open PR state incomplete: pagination cap exhausted",
		"open PR state incomplete: closing-issue references truncated",
		"open PR state unreadable: malformed page",
		"open PR state unreadable: probe timed out",
		"open PR state unreadable: pagination failed",
	} {
		if got[0].Reason == r {
			t.Fatalf("unrecognized OpenPRProbe must not collapse into %q", r)
		}
	}
}

// TestDecidePlanInventoryGate_OtherRepoUnaffected covers the per-repo
// scoping half of Q5: an unreadable inventory in one repo must never gate a
// ticket in a different repo.
func TestDecidePlanInventoryGate_OtherRepoUnaffected(t *testing.T) {
	in := baseInputs()
	in.PlanInventories = map[string]PlanInventory{"other/repo": PlanInventoryUnreadable}

	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideOpenPRGate_OrderingSitsImmediatelyBeforeHasOpenPRCheck proves the
// gate's placement (Files to Modify: "immediately before the existing `if
// t.HasOpenPR` check"): a non-complete probe reports its own reason even
// when HasOpenPR also happens to be true (the probe could not actually prove
// there is no open PR, so its own incompleteness reason must win), while a
// complete probe with HasOpenPR true falls through unchanged to today's
// "open PR exists" skip -- a pure regression guard that the new gate never
// perturbs the existing check for a healthy probe.
func TestDecideOpenPRGate_OrderingSitsImmediatelyBeforeHasOpenPRCheck(t *testing.T) {
	t.Run("non-complete probe reports its own reason even when HasOpenPR is also true", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].OpenPRProbe = OpenPRProbeUnreadable
		in.Tickets[0].HasOpenPR = true
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "open PR state unreadable: pagination failed", ""}})
	})

	t.Run("complete probe with HasOpenPR true falls through to the ordinary open-PR-exists check unchanged", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].OpenPRProbe = OpenPRProbeComplete
		in.Tickets[0].HasOpenPR = true
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "open PR exists", ""}})
	})
}

// TestDecideOpenPRGate_ZeroValueIsUngated covers Q2's permissive-zero
// contract end-to-end: a Ticket literal that never sets OpenPRProbe at all
// (every pre-#881 construction site) dispatches normally, unaffected by the
// new gate.
func TestDecideOpenPRGate_ZeroValueIsUngated(t *testing.T) {
	in := baseInputs() // in.Tickets[0].OpenPRProbe left at its zero value
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
}

// TestDecideOpenPRGate_GatesEveryPickupType covers AC6's explicit
// requirement to cover both an ordinary Planned pickup and a Refined
// planning pickup, plus the autonomous re-plan pickup for completeness,
// mirroring TestDecideMainSyncGate_NewCheckoutStatesGateEveryPickupType
// (#851)'s "gates ALL pickup types" pattern: an incomplete open-PR inventory
// must hold every kind of dispatch for the affected ticket, not only the
// ordinary already-Planned path.
func TestDecideOpenPRGate_GatesEveryPickupType(t *testing.T) {
	const wantReason = "open PR state unreadable: pagination failed"

	t.Run("ordinary Planned pickup", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].OpenPRProbe = OpenPRProbeUnreadable
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, wantReason, ""}})
	})
	t.Run("fresh Refined planning candidate", func(t *testing.T) {
		in := planningCandidateInputs()
		in.Tickets[0].OpenPRProbe = OpenPRProbeUnreadable
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, wantReason, ""}})
	})
	t.Run("autonomous re-plan candidate", func(t *testing.T) {
		in := baseInputs()
		in.Config.PlanRefined = true
		in.RepoAutonomy = leanAutonomy("o/r")
		in.Plans[0].CommitsBehind = 10 // stale
		in.Tickets[0].OpenPRProbe = OpenPRProbeUnreadable
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, wantReason, ""}})
	})
}

// -- #1218: orphaned container sessions count against the capacity gate -------
//
// Decide is the pure contract for the capacity gate, so its precedence and
// exact reason strings are pinned here as a table (a RunOnce integration test
// cannot enumerate them cheaply); the RunOnce wiring is covered separately in
// dispatch_run_test.go.

const (
	reasonProbeFailedWant  = "container session probe failed"
	reasonProbeUnknownWant = "container session probe unrecognized"
	reasonCapWant          = "concurrency cap reached"
)

// TestContainerSessionProbeZeroValueIsOK locks in the permissive zero value:
// an Inputs literal that never sets ContainerSessionProbe (every pre-#1218
// construction site) keeps today's ungated behavior.
func TestContainerSessionProbeZeroValueIsOK(t *testing.T) {
	var in Inputs
	if in.ContainerSessionProbe != ContainerSessionProbeOK {
		t.Errorf("zero-value Inputs.ContainerSessionProbe = %q, want ContainerSessionProbeOK", in.ContainerSessionProbe)
	}
	if ContainerSessionProbeOK != "" {
		t.Errorf("ContainerSessionProbeOK = %q, want the empty string (the zero value)", string(ContainerSessionProbeOK))
	}
	if ContainerSessionProbeFailed == ContainerSessionProbeOK {
		t.Error("ContainerSessionProbeFailed must be distinct from ContainerSessionProbeOK")
	}
}

func TestDecideContainerSessionCapGate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			// Running 1 + orphans 1 = 2 >= cap 2 skips. Taking the larger of
			// the two counts (max(1,1) = 1 < 2) would wrongly dispatch.
			name: "sum not max: running plus orphans reach the cap",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 2
				in.Snapshot = snapshot(1, 0)
				in.OrphanedContainerSessions = 1
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached (1 orphaned container sessions)", ""},
		},
		{
			name: "orphans leave headroom: running plus orphans below the cap dispatches",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Snapshot = snapshot(1, 0)
				in.OrphanedContainerSessions = 1
			},
			want: wantDecision{42, ActionDispatch, "dispatch", "claude"},
		},
		{
			name: "orphans alone reach the cap",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 2
				in.Snapshot = snapshot(0, 0)
				in.OrphanedContainerSessions = 2
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached (2 orphaned container sessions)", ""},
		},
		{
			// Q1: the suffix appears whenever the cap check fails and
			// orphans > 0, even when Running >= cap on its own.
			name: "suffix even when running alone already meets the cap",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 2
				in.Snapshot = snapshot(2, 0)
				in.OrphanedContainerSessions = 1
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached (1 orphaned container sessions)", ""},
		},
		{
			name: "no orphans keeps the plain reason",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
				in.OrphanedContainerSessions = 0
			},
			want: wantDecision{42, ActionSkip, reasonCapWant, ""},
		},
		{
			name:   "zero orphans and zero value probe dispatch exactly as before",
			mutate: func(in *Inputs) {},
			want:   wantDecision{42, ActionDispatch, "dispatch", "claude"},
		},
		{
			name: "probe failed skips even with plenty of headroom",
			mutate: func(in *Inputs) {
				in.ContainerSessionProbe = ContainerSessionProbeFailed
			},
			want: wantDecision{42, ActionSkip, reasonProbeFailedWant, ""},
		},
		{
			// A failed probe has no trustworthy count; the failure reason wins
			// over the cap reason (and carries no orphan suffix).
			name: "probe failed outranks the cap check",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
				in.OrphanedContainerSessions = 3
				in.ContainerSessionProbe = ContainerSessionProbeFailed
			},
			want: wantDecision{42, ActionSkip, reasonProbeFailedWant, ""},
		},
		{
			name: "probe failed outranks the daily quota gate",
			mutate: func(in *Inputs) {
				in.Config.DailyQuota = quotaPtr(1)
				in.DailyQuota = DailyQuotaState{Read: true, Used: 1}
				in.ContainerSessionProbe = ContainerSessionProbeFailed
			},
			want: wantDecision{42, ActionSkip, reasonProbeFailedWant, ""},
		},
		{
			name: "daemon unreachable is reported before a probe failure",
			mutate: func(in *Inputs) {
				in.Snapshot = nil
				in.ContainerSessionProbe = ContainerSessionProbeFailed
			},
			want: wantDecision{42, ActionSkip, "daemon unreachable", ""},
		},
		{
			name: "need-input pause is reported before a probe failure",
			mutate: func(in *Inputs) {
				in.Config.NeedInputThreshold = 1
				in.Snapshot = snapshot(0, 1)
				in.ContainerSessionProbe = ContainerSessionProbeFailed
			},
			want: wantDecision{42, ActionSkip, "need-input pause", ""},
		},
		{
			// Default-deny with its own reason, per #446/#598: an unrecognized
			// value must not collapse into the failed-probe reason.
			name: "unrecognized probe value default-denies with a distinct reason",
			mutate: func(in *Inputs) {
				in.ContainerSessionProbe = ContainerSessionProbe("bogus")
			},
			want: wantDecision{42, ActionSkip, reasonProbeUnknownWant, ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}

	if reasonProbeFailedWant == reasonProbeUnknownWant {
		t.Fatal("the failed and unrecognized probe reasons must be distinct")
	}
}

// TestDecideContainerSessionProbeFailed_SkipsEveryCandidate proves the failure
// holds the whole pass, not just the first ticket.
func TestDecideContainerSessionProbeFailed_SkipsEveryCandidate(t *testing.T) {
	in := baseInputs()
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/other", Number: 3, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/r", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
		{Repo: "o/other", Path: ".plans/3.md", TicketID: 3, Status: "planned"},
	}
	in.ContainerSessionProbe = ContainerSessionProbeFailed

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionSkip, reasonProbeFailedWant, ""},
		{2, ActionSkip, reasonProbeFailedWant, ""},
		{3, ActionSkip, reasonProbeFailedWant, ""},
	})
}

// TestDecideContainerSessionOrphans_CountWithDispatchedThisPass proves orphans
// and in-pass dispatches fill the cap together: with cap 2 and one orphan, the
// first ticket dispatches (0 + 1 + 0 < 2) and the second is held
// (0 + 1 + 1 >= 2).
func TestDecideContainerSessionOrphans_CountWithDispatchedThisPass(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 2
	in.OrphanedContainerSessions = 1
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/r", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionSkip, "concurrency cap reached (1 orphaned container sessions)", ""},
	})
}

// TestDecideContainerSessionGate_AppliesToEveryPickupType proves the orphan
// count and the probe failure gate resume and planning pickups through the
// same capacity chain as an ordinary Planned dispatch.
func TestDecideContainerSessionGate_AppliesToEveryPickupType(t *testing.T) {
	pickups := []struct {
		name   string
		inputs func() Inputs
	}{
		{"resume", resumeInputs},
		{"fresh Refined planning candidate", planningCandidateInputs},
	}
	for _, p := range pickups {
		t.Run(p.name+" held by orphans at the cap", func(t *testing.T) {
			in := p.inputs()
			in.Config.ConcurrencyCap = 1
			in.OrphanedContainerSessions = 1
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "concurrency cap reached (1 orphaned container sessions)", ""}})
		})
		t.Run(p.name+" held by a probe failure", func(t *testing.T) {
			in := p.inputs()
			in.ContainerSessionProbe = ContainerSessionProbeFailed
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonProbeFailedWant, ""}})
		})
	}
}

// -- #1714: dispatch.repairReserve pre-filter in the cap gate ------------------
//
// Decide keeps Config.RepairReserve machine slots free for babysit repairs: a
// dispatch is skipped with `capacity reserved for repairs` once the machine count
// (Running + orphans + dispatches this pass) leaves no more than the reserve
// free. A count at the cap itself keeps today's reasons, so a full machine never
// reads as a reserve skip, and a reserve of 0 changes nothing.

func TestDecideRepairReserveCapGate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			name: "cap 3, reserve 1, two running: the last slot is the repairs'",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(2, 0)
			},
			want: wantDecision{42, ActionSkip, wantRepairReserveSkip, ""},
		},
		{
			name: "cap 3, reserve 1, one running: a slot above the reserve is free",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(1, 0)
			},
			want: wantDecision{42, ActionDispatch, "dispatch", "claude"},
		},
		{
			name: "cap 4, reserve 2, two running",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 4
				in.Config.RepairReserve = 2
				in.Snapshot = snapshot(2, 0)
			},
			want: wantDecision{42, ActionSkip, wantRepairReserveSkip, ""},
		},
		{
			name: "cap 4, reserve 2, one running",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 4
				in.Config.RepairReserve = 2
				in.Snapshot = snapshot(1, 0)
			},
			want: wantDecision{42, ActionDispatch, "dispatch", "claude"},
		},
		{
			name: "a full machine keeps concurrency cap reached",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(3, 0)
			},
			want: wantDecision{42, ActionSkip, reasonCapWant, ""},
		},
		{
			name: "a full machine with orphans keeps the orphan variant",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(2, 0)
				in.OrphanedContainerSessions = 1
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached (1 orphaned container sessions)", ""},
		},
		{
			name: "running above the cap with orphans keeps the orphan variant",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(3, 0)
				in.OrphanedContainerSessions = 2
			},
			want: wantDecision{42, ActionSkip, "concurrency cap reached (2 orphaned container sessions)", ""},
		},
		{
			name: "orphans count toward the reserve check",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(1, 0)
				in.OrphanedContainerSessions = 1
			},
			want: wantDecision{42, ActionSkip, wantRepairReserveSkip, ""},
		},
		{
			name: "reserve 0 is unchanged: the last slot dispatches",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 0
				in.Snapshot = snapshot(2, 0)
			},
			want: wantDecision{42, ActionDispatch, "dispatch", "claude"},
		},
		{
			name: "reserve 0 is unchanged: a full machine reads concurrency cap reached",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 0
				in.Snapshot = snapshot(3, 0)
			},
			want: wantDecision{42, ActionSkip, reasonCapWant, ""},
		},
		{
			name: "the reserve is checked before the daily quota",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 3
				in.Config.RepairReserve = 1
				in.Snapshot = snapshot(2, 0)
				setQuota(in, 1, 1)
			},
			want: wantDecision{42, ActionSkip, wantRepairReserveSkip, ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// The reserve gates every pickup type that launches a worker, through the same
// cap gate as an ordinary Planned dispatch.
func TestDecideRepairReserveAppliesToEveryPickupType(t *testing.T) {
	pickups := []struct {
		name   string
		inputs func() Inputs
	}{
		{"resume", resumeInputs},
		{"fresh Refined planning candidate", planningCandidateInputs},
	}
	for _, p := range pickups {
		t.Run(p.name, func(t *testing.T) {
			in := p.inputs()
			in.Config.ConcurrencyCap = 2
			in.Config.RepairReserve = 1
			in.Snapshot = snapshot(1, 0)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, wantRepairReserveSkip, ""}})
		})
	}
}

// The count includes this pass's own dispatches: with cap 3, reserve 1 and one
// worker running, the first ticket takes the last non-reserved slot and the
// second is skipped with the reserve's reason.
func TestDecideRepairReserveCountsDispatchesWithinOnePass(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 3
	in.Config.RepairReserve = 1
	in.Snapshot = snapshot(1, 0)
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/r", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionSkip, wantRepairReserveSkip, ""},
	})
}

// With nothing running, cap 3 and reserve 1 admit two dispatches in a pass and
// skip the third; with cap 2 and reserve 1 the second is already the reserve's.
func TestDecideRepairReserveFillsOnlyTheNonReservedSlotsAcrossAPass(t *testing.T) {
	build := func(machineCap, tickets int) Inputs {
		in := baseInputs()
		in.Config.ConcurrencyCap = machineCap
		in.Config.RepairReserve = 1
		in.Tickets, in.Plans = nil, nil
		for n := 1; n <= tickets; n++ {
			in.Tickets = append(in.Tickets, Ticket{Repo: "o/r", Number: n, Labels: []string{"Planned"}, Assignees: []string{"octocat"}})
			in.Plans = append(in.Plans, Plan{Repo: "o/r", Path: fmt.Sprintf(".plans/%d.md", n), TicketID: n, Status: "planned"})
		}
		authorizedAll(in.Tickets, in.Plans)
		return in
	}
	assertDecisions(t, Decide(build(3, 3)), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionDispatch, "dispatch", ""},
		{3, ActionSkip, wantRepairReserveSkip, ""},
	})
	assertDecisions(t, Decide(build(2, 2)), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionSkip, wantRepairReserveSkip, ""},
	})
}

// P21: a repo's own ceiling is evaluated before the reserve and keeps its reason.
// With cap 3, reserve 2 and repo o/r capped at 1, the second o/r ticket reads
// `repo concurrency cap reached` although the reserve would also refuse it, while
// a ticket in an uncapped repo meets the reserve.
func TestDecideRepairReserveIsCheckedAfterTheRepoCap(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 3
	in.Config.RepairReserve = 2
	in.Config.Repos = []RepoConfig{{Repo: "o/r", ConcurrencyCap: intp(1)}}
	in.Tickets = []Ticket{
		{Repo: "o/r", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/r", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/s", Number: 3, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/r", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/r", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
		{Repo: "o/s", Path: ".plans/3.md", TicketID: 3, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionDispatch, "dispatch", ""},
		{2, ActionSkip, "repo concurrency cap reached", ""},
		{3, ActionSkip, wantRepairReserveSkip, ""},
	})
}

// -- #1290: memory-headroom gate in the capacity block ------------------------
//
// Decide is the pure contract for the gate: its exact reason strings, ordering
// and boundary/default-deny matrices are pinned here (a RunOnce integration
// test cannot enumerate them cheaply); the RunOnce wiring against fake
// container runtimes is covered in memprobe_test.go. Reasons are spelled out
// literally so the tests encode the ticket's requirements, not the constants.

// memoryInputs is the happy-path Inputs with the memory gate configured at
// headroom and repo "o/r" carrying mem.
func memoryInputs(headroom int, mem RepoMemory) Inputs {
	in := baseInputs()
	in.Config.MemoryHeadroom = headroom
	in.RepoMemory = map[string]RepoMemory{"o/r": mem}
	return in
}

// limitedMemory is a healthy reading of a container capped at max bytes.
func limitedMemory(current, max int64) RepoMemory {
	return RepoMemory{Limited: true, Current: current, Max: max}
}

// AC1: with the key unset (DefaultConfig's value), 24% free skips with the
// exact reason, 26% free is not skipped, and exactly 25% free (the boundary)
// is not skipped either: the check is strictly "less than".
func TestDecideMemoryHeadroom_DefaultThresholdBoundary(t *testing.T) {
	headroom := DefaultConfig().MemoryHeadroom

	t.Run("24 percent free is skipped with the exact reason", func(t *testing.T) {
		in := memoryInputs(headroom, limitedMemory(76, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory headroom below 25% (o/r container at 76%)", ""}})
	})
	t.Run("exactly 25 percent free is not skipped", func(t *testing.T) {
		in := memoryInputs(headroom, limitedMemory(75, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("26 percent free is not skipped", func(t *testing.T) {
		in := memoryInputs(headroom, limitedMemory(74, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// The used percent in the reason is integer division (current*100/max), and
// byte-scale values (tens of GiB) are compared exactly at the boundary.
func TestDecideMemoryHeadroom_ByteScaleBoundaryIsExact(t *testing.T) {
	const max = int64(64) << 30 // a 64 GiB container
	freeQuarter := max / 4

	t.Run("exactly 25 percent free passes", func(t *testing.T) {
		in := memoryInputs(25, limitedMemory(max-freeQuarter, max))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("one byte under 25 percent free is skipped, used percent truncated", func(t *testing.T) {
		in := memoryInputs(25, limitedMemory(max-freeQuarter+1, max))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory headroom below 25% (o/r container at 75%)", ""}})
	})
}

// AC2: a configured threshold replaces the default.
func TestDecideMemoryHeadroom_Threshold40(t *testing.T) {
	t.Run("41 percent free passes", func(t *testing.T) {
		assertDecisions(t, Decide(memoryInputs(40, limitedMemory(59, 100))), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("exactly 40 percent free passes", func(t *testing.T) {
		assertDecisions(t, Decide(memoryInputs(40, limitedMemory(60, 100))), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("39 percent free is skipped and the reason names 40", func(t *testing.T) {
		assertDecisions(t, Decide(memoryInputs(40, limitedMemory(61, 100))), []wantDecision{{42, ActionSkip, "memory headroom below 40% (o/r container at 61%)", ""}})
	})
	t.Run("a reading that fails the default 25 but meets 10 passes", func(t *testing.T) {
		assertDecisions(t, Decide(memoryInputs(10, limitedMemory(76, 100))), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// AC2: 0 disables the gate -- nothing is skipped by it, including a full
// container and a failed probe.
func TestDecideMemoryHeadroom_ZeroDisablesEvenOnProbeFailure(t *testing.T) {
	t.Run("probe failure", func(t *testing.T) {
		in := memoryInputs(0, RepoMemory{Probe: MemoryProbeFailed})
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("container at 99 percent", func(t *testing.T) {
		in := memoryInputs(0, limitedMemory(99, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("container over its limit", func(t *testing.T) {
		in := memoryInputs(0, limitedMemory(120, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// AC3: the gate sits after the container-session probe skip and before the
// concurrency cap check, and after the earlier capacity gates.
func TestDecideMemoryHeadroom_GateOrderInCapacityBlock(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{
			name: "over cap and below headroom reports the memory reason",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
				in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			},
			want: wantDecision{42, ActionSkip, "memory headroom below 25% (o/r container at 90%)", ""},
		},
		{
			name: "over cap and memory probe failed reports the probe failure",
			mutate: func(in *Inputs) {
				in.Config.ConcurrencyCap = 1
				in.Snapshot = snapshot(1, 0)
				in.RepoMemory = map[string]RepoMemory{"o/r": {Probe: MemoryProbeFailed}}
			},
			want: wantDecision{42, ActionSkip, "memory probe failed", ""},
		},
		{
			name: "container session probe failure outranks low memory",
			mutate: func(in *Inputs) {
				in.ContainerSessionProbe = ContainerSessionProbeFailed
				in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			},
			want: wantDecision{42, ActionSkip, "container session probe failed", ""},
		},
		{
			name: "container session probe failure outranks a memory probe failure",
			mutate: func(in *Inputs) {
				in.ContainerSessionProbe = ContainerSessionProbeFailed
				in.RepoMemory = map[string]RepoMemory{"o/r": {Probe: MemoryProbeFailed}}
			},
			want: wantDecision{42, ActionSkip, "container session probe failed", ""},
		},
		{
			name: "daemon unreachable is reported before low memory",
			mutate: func(in *Inputs) {
				in.Snapshot = nil
				in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			},
			want: wantDecision{42, ActionSkip, "daemon unreachable", ""},
		},
		{
			name: "need-input pause is reported before low memory",
			mutate: func(in *Inputs) {
				in.Config.NeedInputThreshold = 1
				in.Snapshot = snapshot(0, 1)
				in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			},
			want: wantDecision{42, ActionSkip, "need-input pause", ""},
		},
		{
			name: "low memory is reported before the daily quota",
			mutate: func(in *Inputs) {
				in.Config.DailyQuota = quotaPtr(1)
				in.DailyQuota = DailyQuotaState{Read: true, Used: 1}
				in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			},
			want: wantDecision{42, ActionSkip, "memory headroom below 25% (o/r container at 90%)", ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Config.MemoryHeadroom = 25
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// AC6: a failed probe in one repo holds only that repo; another repo with a
// healthy reading is decided normally.
func TestDecideMemoryHeadroom_PerRepoFailureIsolated(t *testing.T) {
	in := baseInputs()
	in.Config.MemoryHeadroom = 25
	in.Tickets = []Ticket{
		{Repo: "o/a", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/b", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/c", Number: 3, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/b", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
		{Repo: "o/c", Path: ".plans/3.md", TicketID: 3, Status: "planned"},
	}
	in.RepoMemory = map[string]RepoMemory{
		"o/a": {Probe: MemoryProbeFailed},
		"o/b": limitedMemory(10, 100),
		// o/c has no entry: the permissive zero value.
	}
	authorizedAll(in.Tickets, in.Plans)

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionSkip, "memory probe failed", ""},
		{2, ActionDispatch, "dispatch", "claude"},
		{3, ActionDispatch, "dispatch", "claude"},
	})
}

// The reading is per repo, not global: a full container in one repo does not
// hold another repo's candidates, and every candidate of the full repo is held.
func TestDecideMemoryHeadroom_ReadingIsPerRepo(t *testing.T) {
	in := baseInputs()
	in.Config.MemoryHeadroom = 25
	in.Tickets = []Ticket{
		{Repo: "o/a", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/a", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
		{Repo: "o/b", Number: 3, Labels: []string{"Planned"}, Assignees: []string{"octocat"}},
	}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/1.md", TicketID: 1, Status: "planned"},
		{Repo: "o/a", Path: ".plans/2.md", TicketID: 2, Status: "planned"},
		{Repo: "o/b", Path: ".plans/3.md", TicketID: 3, Status: "planned"},
	}
	in.RepoMemory = map[string]RepoMemory{
		"o/a": limitedMemory(80, 100),
		"o/b": limitedMemory(20, 100),
	}
	authorizedAll(in.Tickets, in.Plans)

	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionSkip, "memory headroom below 25% (o/a container at 80%)", ""},
		{2, ActionSkip, "memory headroom below 25% (o/a container at 80%)", ""},
		{3, ActionDispatch, "dispatch", "claude"},
	})
}

// Edge: a transient overshoot (current above max) skips when headroom > 0 and
// reports the computed percent, not a value clamped to 100.
func TestDecideMemoryHeadroom_OvershootNotClamped(t *testing.T) {
	in := memoryInputs(25, limitedMemory(102, 100))
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory headroom below 25% (o/r container at 102%)", ""}})
}

// Edge: headroom 100 skips whenever the container holds any memory at all, and
// passes only a completely idle one.
func TestDecideMemoryHeadroom_Headroom100(t *testing.T) {
	t.Run("current above zero is skipped", func(t *testing.T) {
		in := memoryInputs(100, limitedMemory(1, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory headroom below 100% (o/r container at 1%)", ""}})
	})
	t.Run("current of zero passes", func(t *testing.T) {
		in := memoryInputs(100, limitedMemory(0, 100))
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// Edge: an unrecognized probe status, and a "limited" reading that could make
// the gate divide by zero, default-deny with their own distinct reason (not the
// failed-probe reason), per #446/#598.
func TestDecideMemoryHeadroom_UnrecognizedProbeDefaultDenies(t *testing.T) {
	t.Run("unrecognized probe status", func(t *testing.T) {
		in := memoryInputs(25, RepoMemory{Probe: MemoryProbe("bogus")})
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe unrecognized", ""}})
	})
	t.Run("unrecognized status outranks an otherwise healthy reading", func(t *testing.T) {
		in := memoryInputs(25, RepoMemory{Probe: MemoryProbe("bogus"), Limited: true, Current: 1, Max: 100})
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe unrecognized", ""}})
	})
	t.Run("limited reading with a zero max never divides by zero", func(t *testing.T) {
		in := memoryInputs(25, RepoMemory{Limited: true, Current: 10, Max: 0})
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe unrecognized", ""}})
	})
	t.Run("limited reading with a negative max", func(t *testing.T) {
		in := memoryInputs(25, RepoMemory{Limited: true, Current: 10, Max: -5})
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe unrecognized", ""}})
	})
	t.Run("the failed and unrecognized reasons are distinct", func(t *testing.T) {
		failed := Decide(memoryInputs(25, RepoMemory{Probe: MemoryProbeFailed}))
		unknown := Decide(memoryInputs(25, RepoMemory{Probe: MemoryProbe("bogus")}))
		if len(failed) != 1 || len(unknown) != 1 || failed[0].Reason == unknown[0].Reason {
			t.Errorf("failed = %+v, unknown = %+v, want two different skip reasons", failed, unknown)
		}
	})
}

// Edge: the zero value is permissive, so every pre-#1290 Inputs construction
// site (a nil map, a missing repo entry, an empty reading) keeps today's
// ungated behavior even with the gate on. An unlimited or absent container
// (Limited=false) never gates.
func TestDecideMemoryHeadroom_ZeroValueIsPermissive(t *testing.T) {
	if MemoryProbeOK != "" {
		t.Errorf("MemoryProbeOK = %q, want the empty string (the zero value)", string(MemoryProbeOK))
	}
	if MemoryProbeFailed == MemoryProbeOK {
		t.Error("MemoryProbeFailed must be distinct from MemoryProbeOK")
	}

	t.Run("nil RepoMemory map", func(t *testing.T) {
		in := baseInputs()
		in.Config.MemoryHeadroom = 25
		in.RepoMemory = nil
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("no entry for the ticket's repo", func(t *testing.T) {
		in := baseInputs()
		in.Config.MemoryHeadroom = 25
		in.RepoMemory = map[string]RepoMemory{"o/other": limitedMemory(99, 100)}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
	t.Run("zero-value reading (no limited container)", func(t *testing.T) {
		assertDecisions(t, Decide(memoryInputs(25, RepoMemory{})), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
	})
}

// The gate applies to every pickup type through the shared capacity block: a
// resume and a fresh planning pickup are held by low memory and by a failed
// probe exactly like an ordinary Planned dispatch.
func TestDecideMemoryHeadroom_AppliesToEveryPickupType(t *testing.T) {
	pickups := []struct {
		name   string
		inputs func() Inputs
	}{
		{"resume", resumeInputs},
		{"fresh Refined planning candidate", planningCandidateInputs},
	}
	for _, p := range pickups {
		t.Run(p.name+" held by low memory", func(t *testing.T) {
			in := p.inputs()
			in.Config.MemoryHeadroom = 25
			in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory headroom below 25% (o/r container at 90%)", ""}})
		})
		t.Run(p.name+" held by a probe failure", func(t *testing.T) {
			in := p.inputs()
			in.Config.MemoryHeadroom = 25
			in.RepoMemory = map[string]RepoMemory{"o/r": {Probe: MemoryProbeFailed}}
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe failed", ""}})
		})
	}
}

// -- #1291: OOM backoff gate (pickup rule 6.5) --------------------------------
//
// Decide is the pure contract for the gate: the reason string, the ceil-to-
// whole-minutes rounding, the future-dated cap and the ordering are pinned
// here; the RunOnce wiring of the persisted map is covered in
// dispatch_run_test.go. Reasons are spelled out literally so the tests encode
// the ticket's requirements, not the constant.

const oomBackoffTestWindow = 10 * time.Minute

// oomBackoffInputs is the happy-path Inputs with the backoff configured at
// backoff and ticket o/r#42 recorded as OOM-retried elapsed ago (negative
// elapsed is a future-dated entry).
func oomBackoffInputs(backoff, elapsed time.Duration) Inputs {
	in := baseInputs()
	in.Config.OOMBackoff = backoff
	in.OOMBackoffSince = map[string]time.Time{"o/r#42": in.Now.Add(-elapsed)}
	return in
}

// AC7: the reason carries the remaining time rounded UP to whole minutes
// (minimum 1), and once the backoff has elapsed the ticket dispatches with the
// ordinary reason.
func TestDecideOOMBackoff_RemainingMinutesAndExpiry(t *testing.T) {
	tests := []struct {
		name    string
		elapsed time.Duration
		want    wantDecision
	}{
		{"3m elapsed of 10m has 7m left", 3 * time.Minute, wantDecision{42, ActionSkip, "oom backoff (7m left)", ""}},
		{"just recorded has the whole backoff left", 0, wantDecision{42, ActionSkip, "oom backoff (10m left)", ""}},
		{"3m30s elapsed rounds 6m30s up to 7m", 3*time.Minute + 30*time.Second, wantDecision{42, ActionSkip, "oom backoff (7m left)", ""}},
		{"9m30s elapsed rounds 30s up to 1m", 9*time.Minute + 30*time.Second, wantDecision{42, ActionSkip, "oom backoff (1m left)", ""}},
		{"one nanosecond left is still 1m", oomBackoffTestWindow - time.Nanosecond, wantDecision{42, ActionSkip, "oom backoff (1m left)", ""}},
		{"exactly the backoff elapsed dispatches", oomBackoffTestWindow, wantDecision{42, ActionDispatch, "dispatch", "claude"}},
		{"long past the backoff dispatches", time.Hour, wantDecision{42, ActionDispatch, "dispatch", "claude"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertDecisions(t, Decide(oomBackoffInputs(oomBackoffTestWindow, tc.elapsed)), []wantDecision{tc.want})
		})
	}
}

// AC7: the clock moved back (an entry dated in the future) is capped, so the
// remaining time never exceeds the configured backoff.
func TestDecideOOMBackoff_FutureDatedEntryIsCappedAtBackoff(t *testing.T) {
	for _, ahead := range []time.Duration{time.Minute, time.Hour, 365 * 24 * time.Hour} {
		t.Run(ahead.String()+" ahead", func(t *testing.T) {
			assertDecisions(t, Decide(oomBackoffInputs(oomBackoffTestWindow, -ahead)),
				[]wantDecision{{42, ActionSkip, "oom backoff (10m left)", ""}})
		})
	}
}

// AC7: a ticket without an entry (an ordinary retry, or a nil/empty map) is
// never gated, and an entry for another ticket or another repo's same number
// does not leak.
func TestDecideOOMBackoff_NoEntryNoGate(t *testing.T) {
	tests := []struct {
		name  string
		since map[string]time.Time
	}{
		{"nil map", nil},
		{"empty map", map[string]time.Time{}},
		{"another ticket in the repo", map[string]time.Time{"o/r#43": time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)}},
		{"the same number in another repo", map[string]time.Time{"x/y#42": time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Config.OOMBackoff = oomBackoffTestWindow
			in.OOMBackoffSince = tc.since
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
		})
	}
}

// AC8 edge: oomBackoff 0 (and any non-positive value) never skips, even for a
// fresh entry.
func TestDecideOOMBackoff_NonPositiveBackoffNeverSkips(t *testing.T) {
	for _, backoff := range []time.Duration{0, -time.Minute} {
		t.Run(backoff.String(), func(t *testing.T) {
			assertDecisions(t, Decide(oomBackoffInputs(backoff, 0)), []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
		})
	}
}

// The gate applies to the fresh Refined planning pickup too, and a lapsed
// backoff lets it through as a planning dispatch.
func TestDecideOOMBackoff_AppliesToPlanningPickup(t *testing.T) {
	t.Run("held while the backoff runs", func(t *testing.T) {
		in := planningCandidateInputs()
		in.Config.OOMBackoff = oomBackoffTestWindow
		in.OOMBackoffSince = map[string]time.Time{"o/r#42": in.Now.Add(-3 * time.Minute)}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "oom backoff (7m left)", ""}})
	})
	t.Run("dispatched once it lapses", func(t *testing.T) {
		in := planningCandidateInputs()
		in.Config.OOMBackoff = oomBackoffTestWindow
		in.OOMBackoffSince = map[string]time.Time{"o/r#42": in.Now.Add(-oomBackoffTestWindow)}
		got := Decide(in)
		if len(got) != 1 || got[0].Action != ActionDispatch || !got[0].Planning || got[0].Reason != "plan — Refined, no plan file" {
			t.Errorf("decisions = %+v, want one planning dispatch", got)
		}
	})
}

// Ordering: the gate runs ahead of every fleet-wide capacity gate (including
// "daemon unreachable"), but behind the board-state gates before it.
func TestDecideOOMBackoff_Ordering(t *testing.T) {
	t.Run("ahead of daemon unreachable", func(t *testing.T) {
		in := oomBackoffInputs(oomBackoffTestWindow, 3*time.Minute)
		in.Snapshot = nil
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "oom backoff (7m left)", ""}})
	})
	t.Run("a ticket without an entry still reports daemon unreachable", func(t *testing.T) {
		in := baseInputs()
		in.Config.OOMBackoff = oomBackoffTestWindow
		in.Snapshot = nil
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "daemon unreachable", ""}})
	})
	t.Run("ahead of the memory headroom gate", func(t *testing.T) {
		in := oomBackoffInputs(oomBackoffTestWindow, 3*time.Minute)
		in.Config.MemoryHeadroom = 25
		in.RepoMemory = map[string]RepoMemory{"o/r": limitedMemory(90, 100)}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "oom backoff (7m left)", ""}})
	})
	t.Run("behind the board-state gate", func(t *testing.T) {
		in := oomBackoffInputs(oomBackoffTestWindow, 3*time.Minute)
		in.Tickets[0].Labels = []string{"Refined"}
		in.Plans = nil
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "not Planned", ""}})
	})
}

// -- #1385: machine-local pickup filter gate ---------------------------------

// withFilter returns in with every ticket stamped as carrying the given
// repo-local milestone number (MilestoneProbePresent), and the single repo
// "o/r" enrolled with the given filter -- Decide reads the filter from
// Inputs.Config.Repos, never from a per-ticket field.
func withFilter(in Inputs, filter RepoFilter, milestone int) Inputs {
	for i := range in.Tickets {
		in.Tickets[i].Milestone = milestone
		in.Tickets[i].MilestoneProbe = MilestoneProbePresent
	}
	in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: filter}}
	return in
}

func decideSingle(t *testing.T, in Inputs) Decision {
	t.Helper()
	got := Decide(in)
	if len(got) != 1 {
		t.Fatalf("got %d decisions, want 1: %+v", len(got), got)
	}
	return got[0]
}

// staleReplanInputs is the autonomous stale-plan re-plan happy path: a stale
// plan with dispatch.planRefined on and a lean repo.
func staleReplanInputs() Inputs {
	in := baseInputs()
	in.Config.PlanRefined = true
	in.RepoAutonomy = leanAutonomy("o/r")
	in.PlanningTrust = trustedPlanning("o/r#42")
	in.Plans[0].CommitsBehind = 10
	return in
}

// TestDecideFilter_EveryPickupPath pins the filtered and the matching case on
// each of the four pickup paths (#1385 AC "pickup paths"): one gate covers the
// ordinary Planned dispatch, a Refined planning pickup, an autonomous
// stale-plan re-plan and an answered Input Needed resume.
func TestDecideFilter_EveryPickupPath(t *testing.T) {
	paths := []struct {
		name       string
		inputs     func() Inputs
		wantReason string
		check      func(t *testing.T, d Decision)
	}{
		{"Planned implementation", baseInputs, "dispatch", func(t *testing.T, d Decision) {
			if d.Planning || d.Resume || d.Plan == nil {
				t.Errorf("want an ordinary dispatch with a plan, got %+v", d)
			}
		}},
		{"Refined planning pickup", planningCandidateInputs, "plan — Refined, no plan file", func(t *testing.T, d Decision) {
			if !d.Planning || d.Replan || d.Plan != nil {
				t.Errorf("want a fresh planning pickup, got %+v", d)
			}
		}},
		{"stale-plan re-plan", staleReplanInputs, "re-plan — plan stale", func(t *testing.T, d Decision) {
			if !d.Planning || !d.Replan {
				t.Errorf("want a re-plan, got %+v", d)
			}
		}},
		{"answered Input Needed resume", resumeInputs, "resume — human answered", func(t *testing.T, d Decision) {
			if !d.Resume {
				t.Errorf("want a resume, got %+v", d)
			}
		}},
	}

	for _, p := range paths {
		t.Run(p.name+" filtered out", func(t *testing.T) {
			d := decideSingle(t, withFilter(p.inputs(), RepoFilter{Milestones: []int{3}}, 7))
			if d.Action != ActionSkip || d.Reason != "filter: milestone 7 not in [3]" {
				t.Fatalf("action %q reason %q, want skip %q", d.Action, d.Reason, "filter: milestone 7 not in [3]")
			}
		})
		t.Run(p.name+" matching", func(t *testing.T) {
			d := decideSingle(t, withFilter(p.inputs(), RepoFilter{Milestones: []int{3, 7}}, 7))
			if d.Action != ActionDispatch || d.Reason != p.wantReason {
				t.Fatalf("action %q reason %q, want dispatch %q", d.Action, d.Reason, p.wantReason)
			}
			p.check(t, d)
		})
	}
}

// TestDecideFilter_LabelDimensionsAndReasons pins each dimension's reason
// through Decide, including the fixed check order (milestones first).
func TestDecideFilter_LabelDimensionsAndReasons(t *testing.T) {
	tests := []struct {
		name       string
		filter     RepoFilter
		labels     []string
		milestone  int
		probe      MilestoneProbe
		wantAction Action
		wantReason string
	}{
		{"no milestone under a milestone constraint", RepoFilter{Milestones: []int{3}}, []string{"Planned"}, 0, MilestoneProbeNone,
			ActionSkip, "filter: no milestone assigned (milestones [3])"},
		{"labelsAll missing", RepoFilter{LabelsAll: []string{"area:watch"}}, []string{"Planned"}, 0, MilestoneProbeNone,
			ActionSkip, `filter: required label "area:watch" missing`},
		{"labelsAny none matched", RepoFilter{LabelsAny: []string{"bug", "enhancement"}}, []string{"Planned", "docs"}, 0, MilestoneProbeNone,
			ActionSkip, `filter: no labelsAny match among ["bug" "enhancement"]`},
		{"labelsNone present", RepoFilter{LabelsNone: []string{"manual-only"}}, []string{"Planned", "manual-only"}, 0, MilestoneProbeNone,
			ActionSkip, `filter: excluded label "manual-only" present`},
		{"milestone failure outranks label failure", RepoFilter{Milestones: []int{3}, LabelsAll: []string{"area:watch"}}, []string{"Planned"}, 7, MilestoneProbePresent,
			ActionSkip, "filter: milestone 7 not in [3]"},
		{"label match is case and whitespace insensitive", RepoFilter{LabelsAll: []string{"Area:Watch"}}, []string{"Planned", "area:watch"}, 0, MilestoneProbeNone,
			ActionDispatch, "dispatch"},
		{"dimensions combine with AND", RepoFilter{Milestones: []int{3}, LabelsAll: []string{"area:watch"}, LabelsAny: []string{"bug"}, LabelsNone: []string{"manual-only"}},
			[]string{"Planned", "area:watch", "bug"}, 3, MilestoneProbePresent, ActionDispatch, "dispatch"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Tickets[0].Labels = tc.labels
			in.Tickets[0].Milestone = tc.milestone
			in.Tickets[0].MilestoneProbe = tc.probe
			in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: tc.filter}}
			d := decideSingle(t, in)
			if d.Action != tc.wantAction || d.Reason != tc.wantReason {
				t.Fatalf("action %q reason %q, want %q %q", d.Action, d.Reason, tc.wantAction, tc.wantReason)
			}
		})
	}
}

// TestDecideFilter_EmptyFilterDecidesLikeNoFilter: a repo enrolled with an
// unrestricted filter (omitted, {} or empty lists all resolve to the zero
// RepoFilter) yields decisions identical to a config with no filter at all.
func TestDecideFilter_EmptyFilterDecidesLikeNoFilter(t *testing.T) {
	build := func() Inputs {
		in := baseInputs()
		in.Tickets = append(in.Tickets,
			Ticket{Repo: "o/r", Number: 43, Labels: []string{"Refined"}, Assignees: []string{"octocat"}},
			Ticket{Repo: "o/r", Number: 44, Labels: []string{"Planned", "Blocked"}, Assignees: []string{"octocat"}})
		for i := range in.Tickets {
			in.Tickets[i].Milestone = 5
			in.Tickets[i].MilestoneProbe = MilestoneProbePresent
		}
		return in
	}

	unfiltered := build()
	unfiltered.Config.Repos = []RepoConfig{{Repo: "o/r"}}
	want := Decide(unfiltered)

	for name, f := range map[string]RepoFilter{
		"zero value":  {},
		"empty lists": {Milestones: []int{}, LabelsAll: []string{}, LabelsAny: []string{}, LabelsNone: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			in := build()
			in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: f}}
			if got := Decide(in); !reflect.DeepEqual(got, want) {
				t.Fatalf("decisions differ from the unfiltered config:\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

// TestDecideFilter_RunsAfterMainSyncAndPlanInventory: the earlier gates keep
// precedence over the filter, and the filter outranks every later gate.
func TestDecideFilter_RunsAfterMainSyncAndPlanInventory(t *testing.T) {
	excluded := RepoFilter{Milestones: []int{3}}

	t.Run("main sync keeps its reason on an excluded ticket", func(t *testing.T) {
		in := withFilter(baseInputs(), excluded, 7)
		in.Tickets[0].MainSync = MainSyncDiverged
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonMainDiverged, ""}})
	})
	t.Run("plan inventory keeps its reason on an excluded ticket", func(t *testing.T) {
		in := withFilter(baseInputs(), excluded, 7)
		in.PlanInventories = map[string]PlanInventory{"o/r": PlanInventoryUnreadable}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonPlanInventoryUnreadable, ""}})
	})
	t.Run("filter outranks the plan-probe gate", func(t *testing.T) {
		in := withFilter(baseInputs(), excluded, 7)
		in.PlanProbes = map[string]PlanProbe{"o/r#42": PlanProbeParseError}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "filter: milestone 7 not in [3]", ""}})
	})
	t.Run("filter outranks the board-state gates", func(t *testing.T) {
		for name, labels := range map[string][]string{
			"not Planned":     nil,
			"already Working": {"Planned", "Working"},
			"Blocked":         {"Planned", "Blocked"},
			"Refined only":    {"Refined"},
		} {
			t.Run(name, func(t *testing.T) {
				in := withFilter(baseInputs(), excluded, 7)
				in.Tickets[0].Labels = labels
				assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "filter: milestone 7 not in [3]", ""}})
			})
		}
	})
	t.Run("a passing filter leaves the later gate reasons untouched", func(t *testing.T) {
		in := withFilter(baseInputs(), RepoFilter{Milestones: []int{7}}, 7)
		in.Tickets[0].Labels = nil
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "not Planned", ""}})
	})
}

// TestDecideFilter_MatchingTicketStillMeetsEverySafetyGate: a filter match only
// makes a ticket a candidate -- each existing gate keeps its own reason.
func TestDecideFilter_MatchingTicketStillMeetsEverySafetyGate(t *testing.T) {
	matching := RepoFilter{Milestones: []int{7}, LabelsAll: []string{"area:watch"}}
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   string
	}{
		{"Blocked", func(in *Inputs) { in.Tickets[0].Labels = []string{"Planned", "area:watch", "Blocked"} }, "blocked"},
		{"open native dependency", func(in *Inputs) {
			in.Tickets[0].DependsOn = []int{9}
			in.Tickets[0].DependencyStates = map[int]DependencyState{9: DependencyStateOpen}
		}, "waiting on dependency #9"},
		{"open legacy dependency", func(in *Inputs) {
			in.Tickets[0].DependsOn = []int{11}
			in.Tickets[0].DependencyStates = map[int]DependencyState{11: DependencyStateOpen}
		}, "waiting on dependency #11"},
		{"unresolved dependency", func(in *Inputs) {
			in.Tickets[0].DependsOn = []int{9}
			in.Tickets[0].DependencyStates = map[int]DependencyState{9: DependencyStateUnresolved}
		}, "dependency #9 unresolved"},
		{"unassigned", func(in *Inputs) { in.Tickets[0].Assignees = nil }, "unassigned"},
		{"another login", func(in *Inputs) { in.Tickets[0].Assignees = []string{"hubot"} }, "assigned to @hubot"},
		{"multiple assignees", func(in *Inputs) { in.Tickets[0].Assignees = []string{"octocat", "hubot"} }, "multiple assignees"},
		{"denied lean authorization", func(in *Inputs) {
			in.Config.PlanRefined = true
			in.RepoAutonomy = map[string]RepoAutonomy{"o/r": RepoAutonomyInteractive}
			in.Tickets[0].Labels = []string{"Refined", "area:watch"}
			in.Plans = nil
		}, reasonAutonomyInteractive},
		{"concurrency cap", func(in *Inputs) {
			in.Config.ConcurrencyCap = 1
			in.Snapshot = snapshot(1, 0)
		}, reasonConcurrencyCap},
		{"daily quota", func(in *Inputs) {
			in.Config.DailyQuota = quotaPtr(1)
			in.DailyQuota = DailyQuotaState{Read: true, Used: 1}
		}, "daily quota reached"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := withFilter(baseInputs(), matching, 7)
			in.Tickets[0].Labels = []string{"Planned", "area:watch"}
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.want, ""}})
		})
	}
}

// TestDecideFilter_ExcludedTicketsKeepInventoryIntegrity: filters decide launch
// eligibility only. An excluded ticket still blocks an included dependent and
// still serializes an included sibling child.
func TestDecideFilter_ExcludedTicketsKeepInventoryIntegrity(t *testing.T) {
	only3 := RepoFilter{Milestones: []int{3}}
	milestoned := func(number, milestone int, labels ...string) Ticket {
		return Ticket{Repo: "o/r", Number: number, Labels: labels, Assignees: []string{"octocat"},
			Milestone: milestone, MilestoneProbe: MilestoneProbePresent}
	}

	t.Run("included ticket waits on an excluded open native blocker", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: only3}}
		included := milestoned(42, 3, "Planned")
		included.DependsOn = []int{41}
		included.DependencyStates = map[int]DependencyState{41: DependencyStateOpen}
		in.Tickets = []Ticket{milestoned(41, 7, "Planned"), included}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned"},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
		}
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "filter: milestone 7 not in [3]", ""},
			{42, ActionSkip, "waiting on dependency #41", ""},
		})
	})

	t.Run("included ticket waits on an excluded legacy Depends on dependency", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: only3}}
		included := milestoned(42, 3, "Planned")
		included.DependsOn = []int{41}
		included.DependencyStates = map[int]DependencyState{41: DependencyStateOpen}
		excluded := milestoned(41, 0, "Planned")
		excluded.MilestoneProbe = MilestoneProbeNone
		in.Tickets = []Ticket{excluded, included}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned"},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
		}
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "filter: no milestone assigned (milestones [3])", ""},
			{42, ActionSkip, "waiting on dependency #41", ""},
		})
	})

	t.Run("excluded Working sibling still serializes an included child", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: only3}}
		in.Tickets = []Ticket{milestoned(41, 7, "Working"), milestoned(42, 3, "Planned")}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "filter: milestone 7 not in [3]", ""},
			{42, ActionSkip, "waiting on sibling #41", ""},
		})
	})

	t.Run("excluded sibling with a running window still serializes an included child", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: only3}}
		in.Tickets = []Ticket{milestoned(41, 7, "Planned"), milestoned(42, 3, "Planned")}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		in.Snapshot = snapshot(1, 0, watch.WindowState{WindowName: "41-foo", Status: "running"})
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "filter: milestone 7 not in [3]", ""},
			{42, ActionSkip, "waiting on sibling #41", ""},
		})
	})

	t.Run("an excluded sibling that is idle does not block an included child", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: only3}}
		in.Tickets = []Ticket{milestoned(41, 7, "Planned"), milestoned(42, 3, "Planned")}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned", IsChild: true, ParentID: 40},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned", IsChild: true, ParentID: 40},
		}
		authorizedAll(in.Tickets, in.Plans)
		assertDecisions(t, Decide(in), []wantDecision{
			{41, ActionSkip, "filter: milestone 7 not in [3]", ""},
			{42, ActionDispatch, "dispatch", ""},
		})
	})
}

// TestDecideFilter_UnknownMilestoneMetadata: under a milestone constraint,
// missing or malformed milestone metadata holds the ticket; without one it is
// never consulted.
func TestDecideFilter_UnknownMilestoneMetadata(t *testing.T) {
	t.Run("held under a milestone constraint", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: []int{3}}}}
		in.Tickets[0].MilestoneProbe = MilestoneProbeUnknown
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "filter: milestone metadata unavailable", ""}})
	})
	t.Run("an unstamped ticket is unknown too", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: []int{3}}}}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "filter: milestone metadata unavailable", ""}})
	})
	t.Run("an unrecognized probe value is held, never a match", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: []int{3}}}}
		in.Tickets[0].MilestoneProbe = MilestoneProbe("wat")
		in.Tickets[0].Milestone = 3
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "filter: milestone metadata unavailable", ""}})
	})
	t.Run("ignored without a milestone constraint", func(t *testing.T) {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{LabelsAll: []string{"Planned"}}}}
		in.Tickets[0].MilestoneProbe = MilestoneProbeUnknown
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", ""}})
	})
	t.Run("ignored with no filter at all", func(t *testing.T) {
		in := baseInputs()
		in.Tickets[0].MilestoneProbe = MilestoneProbeUnknown
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", ""}})
	})
}

// TestDecideFilter_ExcludedTicketsConsumeNoSlotOrQuota: with the cap or the
// daily quota at one, an excluded ticket numbered first does not take the slot
// from the included one behind it.
func TestDecideFilter_ExcludedTicketsConsumeNoSlotOrQuota(t *testing.T) {
	build := func() Inputs {
		in := baseInputs()
		in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{Milestones: []int{3}}}}
		in.Tickets = []Ticket{
			{Repo: "o/r", Number: 41, Labels: []string{"Planned"}, Assignees: []string{"octocat"}, Milestone: 7, MilestoneProbe: MilestoneProbePresent},
			{Repo: "o/r", Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}, Milestone: 3, MilestoneProbe: MilestoneProbePresent},
		}
		in.Plans = []Plan{
			{Repo: "o/r", Path: ".plans/41.md", TicketID: 41, Status: "planned"},
			{Repo: "o/r", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
		}
		authorizedAll(in.Tickets, in.Plans)
		return in
	}
	want := []wantDecision{
		{41, ActionSkip, "filter: milestone 7 not in [3]", ""},
		{42, ActionDispatch, "dispatch", ""},
	}

	t.Run("concurrency cap of one", func(t *testing.T) {
		in := build()
		in.Config.ConcurrencyCap = 1
		assertDecisions(t, Decide(in), want)
	})
	t.Run("daily quota of one", func(t *testing.T) {
		in := build()
		in.Config.DailyQuota = quotaPtr(1)
		in.DailyQuota = DailyQuotaState{Read: true}
		assertDecisions(t, Decide(in), want)
	})
}

// TestDecideFilter_FiltersAreScopedPerRepo: the same milestone number is
// matched within each repo's own filter only, and a repo with no filter is
// unaffected by another repo's.
func TestDecideFilter_FiltersAreScopedPerRepo(t *testing.T) {
	in := baseInputs()
	in.Config.Repos = []RepoConfig{
		{Repo: "o/a", Filter: RepoFilter{Milestones: []int{3}}},
		{Repo: "o/b", Filter: RepoFilter{Milestones: []int{7}}},
		{Repo: "o/c"},
	}
	ticket := func(repo string) Ticket {
		return Ticket{Repo: repo, Number: 42, Labels: []string{"Planned"}, Assignees: []string{"octocat"}, Milestone: 3, MilestoneProbe: MilestoneProbePresent}
	}
	in.Tickets = []Ticket{ticket("o/a"), ticket("o/b"), ticket("o/c")}
	in.Plans = []Plan{
		{Repo: "o/a", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
		{Repo: "o/b", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
		{Repo: "o/c", Path: ".plans/42.md", TicketID: 42, Status: "planned"},
	}
	authorizedAll(in.Tickets, in.Plans)

	byRepo := map[string]Decision{}
	for _, d := range Decide(in) {
		byRepo[d.Ticket.Repo] = d
	}
	if d := byRepo["o/a"]; d.Action != ActionDispatch {
		t.Errorf("o/a (milestones [3]) = %q %q, want dispatch", d.Action, d.Reason)
	}
	if d := byRepo["o/b"]; d.Action != ActionSkip || d.Reason != "filter: milestone 3 not in [7]" {
		t.Errorf("o/b (milestones [7]) = %q %q, want the filter skip", d.Action, d.Reason)
	}
	if d := byRepo["o/c"]; d.Action != ActionDispatch {
		t.Errorf("o/c (no filter) = %q %q, want dispatch", d.Action, d.Reason)
	}
}

// TestDecideFilter_HostileLabelsAreQuotedAndBounded: configured names appear in
// a skip reason only in quoted, single-line, bounded form.
func TestDecideFilter_HostileLabelsAreQuotedAndBounded(t *testing.T) {
	in := baseInputs()
	hostile := "$(rm -rf)\nline2 " + strings.Repeat("x", 600)
	in.Config.Repos = []RepoConfig{{Repo: "o/r", Filter: RepoFilter{LabelsAll: []string{hostile}}}}
	d := decideSingle(t, in)
	if d.Action != ActionSkip || !strings.HasPrefix(d.Reason, `filter: required label "$(rm -rf)`) {
		t.Fatalf("reason = %q, want a quoted filter: required-label skip", d.Reason)
	}
	if strings.ContainsAny(d.Reason, "\n\r") {
		t.Errorf("reason spans lines: %q", d.Reason)
	}
	if len(d.Reason) > maxProbeLogDetailBytes+64 {
		t.Errorf("reason is %d bytes, want it bounded near %d", len(d.Reason), maxProbeLogDetailBytes)
	}
}

// -- #1464: plan-authorization hold -------------------------------------------

// otherPlanSha is a well-formed fingerprint of different plan bytes: a record
// bound to it no longer matches the fixture plan.
var otherPlanSha = pipeline.PlanFingerprint("edited plan bytes\n")

// withStage sets the persisted stage of ticket i as a readable state file.
func withStage(in *Inputs, i int, stage pipeline.Stage) {
	in.Tickets[i].Stage = string(stage)
	in.Tickets[i].StageProbe = StageProbePresent
}

// TestDecideAuthorizationHold covers the admission hold below plan_approved:
// each record class and kind gets its own case and its own exact reason.
func TestDecideAuthorizationHold(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   []wantDecision
	}{
		{
			name:   "held record skips awaiting human plan review",
			mutate: func(in *Inputs) { in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld },
			want:   []wantDecision{{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""}},
		},
		{
			name: "held record skips even with the pipelineStageGate kill switch off",
			mutate: func(in *Inputs) {
				in.Config.PipelineStageGate = false
				in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
			},
			want: []wantDecision{{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""}},
		},
		{
			name: "human record for the current plan bytes dispatches",
			mutate: func(in *Inputs) {
				in.Tickets[0].Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationHuman, PlanSHA256: testPlanSha, Source: pipeline.AuthorizationSourceCLI}
			},
			want: []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		},
		{
			name: "human record for other plan bytes skips plan changed since approval",
			mutate: func(in *Inputs) {
				in.Tickets[0].Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationHuman, PlanSHA256: otherPlanSha, Source: pipeline.AuthorizationSourceCLI}
			},
			want: []wantDecision{{42, ActionSkip, "plan changed since approval", ""}},
		},
		{
			name:   "lean record for other plan bytes skips plan changed since approval",
			mutate: func(in *Inputs) { in.Tickets[0].Authorization.PlanSHA256 = otherPlanSha },
			want:   []wantDecision{{42, ActionSkip, "plan changed since approval", ""}},
		},
		{
			name:   "plan with no fingerprint never matches a record",
			mutate: func(in *Inputs) { in.Plans[0].Sha256 = "" },
			want:   []wantDecision{{42, ActionSkip, "plan changed since approval", ""}},
		},
		{
			name: "no record and no state file skips unrecorded (legacy plan)",
			mutate: func(in *Inputs) {
				in.Tickets[0].Authorization = pipeline.Authorization{}
				in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
			},
			want: []wantDecision{{42, ActionSkip, "plan authorization unrecorded (legacy plan; run cenci dispatch approve)", ""}},
		},
		{
			name: "no record at waiting_for_plan_approval skips unrecorded (legacy plan)",
			mutate: func(in *Inputs) {
				withStage(in, 0, pipeline.StageWaitingForPlanApproval)
				in.Tickets[0].Authorization = pipeline.Authorization{}
				in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
			},
			want: []wantDecision{{42, ActionSkip, "plan authorization unrecorded (legacy plan; run cenci dispatch approve)", ""}},
		},
		{
			name:   "unreadable record skips plan authorization unreadable",
			mutate: func(in *Inputs) { in.Tickets[0].AuthorizationProbe = AuthorizationProbeUnreadable },
			want:   []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}},
		},
		{
			name:   "unrecognized probe value skips plan authorization unreadable",
			mutate: func(in *Inputs) { in.Tickets[0].AuthorizationProbe = AuthorizationProbe("wat") },
			want:   []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}},
		},
		{
			name:   "recorded record of an unknown kind skips plan authorization unreadable",
			mutate: func(in *Inputs) { in.Tickets[0].Authorization.Kind = pipeline.AuthorizationKind("root") },
			want:   []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}},
		},
		{
			name:   "recorded record with a malformed hash skips plan authorization unreadable",
			mutate: func(in *Inputs) { in.Tickets[0].Authorization.PlanSHA256 = "abc" },
			want:   []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}},
		},
		{
			name: "unreadable state with the kill switch off skips plan authorization unreadable",
			mutate: func(in *Inputs) {
				in.Config.PipelineStageGate = false
				in.Tickets[0].StageProbe = StageProbeError
			},
			want: []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}},
		},
		{
			name:   "unreadable state with the stage gate on keeps the stage gate's reason",
			mutate: func(in *Inputs) { in.Tickets[0].StageProbe = StageProbeError },
			want:   []wantDecision{{42, ActionSkip, "pipeline state unreadable", ""}},
		},
	}
	for _, kind := range []pipeline.AuthorizationKind{pipeline.AuthorizationLean, pipeline.AuthorizationTrivial, pipeline.AuthorizationLeanResumed, pipeline.AuthorizationLeanDecided} {
		tests = append(tests, struct {
			name   string
			mutate func(in *Inputs)
			want   []wantDecision
		}{
			name:   "autonomous " + string(kind) + " record for the current plan bytes dispatches",
			mutate: func(in *Inputs) { in.Tickets[0].Authorization.Kind = kind },
			want:   []wantDecision{{42, ActionDispatch, "dispatch", "claude"}},
		})
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			tc.mutate(&in)
			got := Decide(in)
			assertDecisions(t, got, tc.want)
			if got[0].Note != "" {
				t.Errorf("Note = %q, want none below plan_approved", got[0].Note)
			}
		})
	}
}

// TestDecideAuthorizationPastApproval: an interrupted execution at or past
// plan_approved is admitted with any non-held record and no hash re-check; with
// no record it is admitted with the legacy note; a held record still holds.
func TestDecideAuthorizationPastApproval(t *testing.T) {
	for _, stage := range []pipeline.Stage{pipeline.StagePlanApproved, pipeline.StageExecuted, pipeline.StageReviewed} {
		t.Run(string(stage)+" non-held record dispatches without a hash re-check", func(t *testing.T) {
			in := baseInputs()
			withStage(&in, 0, stage)
			in.Tickets[0].Authorization.PlanSHA256 = otherPlanSha
			got := Decide(in)
			assertDecisions(t, got, []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
			if got[0].Note != "" {
				t.Errorf("Note = %q, want none for a recorded authorization", got[0].Note)
			}
		})
		t.Run(string(stage)+" no record dispatches with the legacy note", func(t *testing.T) {
			in := baseInputs()
			withStage(&in, 0, stage)
			in.Tickets[0].Authorization = pipeline.Authorization{}
			in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
			got := Decide(in)
			assertDecisions(t, got, []wantDecision{{42, ActionDispatch, "dispatch", "claude"}})
			if want := "legacy approval (unrecorded provenance)"; got[0].Note != want {
				t.Errorf("Note = %q, want %q", got[0].Note, want)
			}
		})
		t.Run(string(stage)+" held record still skips", func(t *testing.T) {
			in := baseInputs()
			withStage(&in, 0, stage)
			in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""}})
		})
		t.Run(string(stage)+" unreadable record still skips", func(t *testing.T) {
			in := baseInputs()
			withStage(&in, 0, stage)
			in.Tickets[0].AuthorizationProbe = AuthorizationProbeUnreadable
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "plan authorization unreadable", ""}})
		})
	}
}

// TestDecideAuthorizationHold_NotAppliedToResumeOrPlanning: the hold does not
// govern a resume or a fresh planning pickup. An answered Input Needed draft
// carries no record (await-input records none), and neither does a fresh
// planning pickup.
func TestDecideAuthorizationHold_NotAppliedToResumeOrPlanning(t *testing.T) {
	t.Run("Input Needed + answered + no record resumes", func(t *testing.T) {
		in := resumeInputs()
		got := Decide(in)
		if len(got) != 1 || got[0].Action != ActionDispatch || !got[0].Resume {
			t.Fatalf("got %+v, want one ActionDispatch with Resume: true", got)
		}
	})
	t.Run("Input Needed + answered + held record resumes", func(t *testing.T) {
		in := resumeInputs()
		in.Tickets[0].Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationHeld, PlanSHA256: testPlanSha}
		in.Tickets[0].AuthorizationProbe = AuthorizationProbeRecorded
		got := Decide(in)
		if len(got) != 1 || got[0].Action != ActionDispatch || !got[0].Resume {
			t.Fatalf("got %+v, want one ActionDispatch with Resume: true", got)
		}
	})
	t.Run("Refined planning pickup with no record dispatches", func(t *testing.T) {
		in := planningCandidateInputs()
		in.Tickets[0].Authorization = pipeline.Authorization{}
		in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
		got := Decide(in)
		if len(got) != 1 || got[0].Action != ActionDispatch || !got[0].Planning {
			t.Fatalf("got %+v, want one planning ActionDispatch", got)
		}
	})
}

// TestDecideReplan_AuthorizationHold (#2081): with no split clients, a stale
// plan is re-planned only when dispatch would also launch it. The lean record
// matching the plan bytes is the positive control.
func TestDecideReplan_AuthorizationHold(t *testing.T) {
	const blocked = "plan stale, re-plan blocked: "
	const unrecorded = blocked + "plan authorization unrecorded (legacy plan; run cenci dispatch approve)"
	unrecord := func(in *Inputs) {
		in.Tickets[0].Authorization = pipeline.Authorization{}
		in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
	}
	skipped := func(reason string) wantDecision { return wantDecision{42, ActionSkip, reason, ""} }
	replanned := wantDecision{42, ActionDispatch, "re-plan — plan stale", "claude"}

	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   wantDecision
	}{
		{"matching lean record re-plans", func(*Inputs) {}, replanned},
		{"held record", func(in *Inputs) { in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld },
			skipped(blocked + "awaiting human plan review (reason unrecorded)")},
		{"no record below plan_approved", unrecord, skipped(unrecorded)},
		{"plan changed since approval", func(in *Inputs) { in.Tickets[0].Authorization.PlanSHA256 = otherPlanSha },
			skipped(blocked + "plan changed since approval")},
		{"unreadable record", func(in *Inputs) { in.Tickets[0].AuthorizationProbe = AuthorizationProbeUnreadable },
			skipped(blocked + "plan authorization unreadable")},
		{"crashed re-plan: prepared after pipeline reset, no record", func(in *Inputs) {
			withStage(in, 0, pipeline.StagePrepared)
			unrecord(in)
		}, skipped(unrecorded)},
		{"legacy rule: no record at plan_approved re-plans", func(in *Inputs) {
			withStage(in, 0, pipeline.StagePlanApproved)
			unrecord(in)
		}, replanned},
		{"legacy rule: no record at reviewed re-plans", func(in *Inputs) {
			withStage(in, 0, pipeline.StageReviewed)
			unrecord(in)
		}, replanned},
		{"the split-client pipeline guard does not apply", func(in *Inputs) {
			in.Tickets[0].DispatchReplanHold = "worktree recorded"
		}, replanned},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.Config.PlanRefined = true
			in.RepoAutonomy = leanAutonomy("o/r")
			in.PlanningTrust = trustedPlanning("o/r#42")
			in.Plans[0].CommitsBehind = 10
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// TestDecideResume_ApprovedPlanAtInputNeeded (#2081): a plan dispatch would
// launch, on a ticket still at Input Needed, has its own skip reason. Every other
// ready-plan case keeps "draft not awaiting input".
func TestDecideResume_ApprovedPlanAtInputNeeded(t *testing.T) {
	const stopped = "plan ready but stopped at Input Needed; re-run /cenci:implement attended"
	const draft = "draft not awaiting input"
	human := pipeline.Authorization{Kind: pipeline.AuthorizationHuman, PlanSHA256: testPlanSha, Source: pipeline.AuthorizationSourceCLI}
	recorded := func(a pipeline.Authorization) func(in *Inputs) {
		return func(in *Inputs) {
			in.Tickets[0].Authorization = a
			in.Tickets[0].AuthorizationProbe = AuthorizationProbeRecorded
		}
	}

	tests := []struct {
		name   string
		mutate func(in *Inputs)
		want   string
	}{
		{"human approval of the plan bytes", recorded(human), stopped},
		{"no record at plan_approved (legacy rule)", func(in *Inputs) { withStage(in, 0, pipeline.StagePlanApproved) }, stopped},
		{"held record", recorded(pipeline.Authorization{Kind: pipeline.AuthorizationHeld, PlanSHA256: testPlanSha}), draft},
		{"no record below plan_approved", func(*Inputs) {}, draft},
		{"record for other plan bytes", recorded(pipeline.Authorization{Kind: pipeline.AuthorizationLean, PlanSHA256: otherPlanSha}), draft},
		{"plan status neither planned nor awaiting-input", func(in *Inputs) {
			recorded(human)(in)
			in.Plans[0].Status = "bogus"
		}, draft},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := resumeInputs()
			in.Plans[0].Status = "planned"
			in.Plans[0].Sha256 = testPlanSha
			tc.mutate(&in)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, tc.want, ""}})
		})
	}
}

// TestDecideResumeGate_GateStoppedSkipsWithOwnReason (#2081).
func TestDecideResumeGate_GateStoppedSkipsWithOwnReason(t *testing.T) {
	in := resumeInputs()
	in.Answers["o/r#42"] = AnswerProbeGateStopped
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "escalation resume ended by a gate stop", ""}})
}

// TestDecideAuthorizationHold_TakesNoCapacity: a held ticket is skipped before
// the cap check, so at cap 1 the next authorized ticket still dispatches.
func TestDecideAuthorizationHold_TakesNoCapacity(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = append(in.Tickets, authorized(Ticket{Repo: "o/r", Number: 43, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}))
	in.Plans = append(in.Plans, Plan{Repo: "o/r", Path: ".plans/43-y.md", TicketID: 43, Status: "planned", Sha256: testPlanSha})
	in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
	assertDecisions(t, Decide(in), []wantDecision{
		{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""},
		{43, ActionDispatch, "dispatch", "claude"},
	})
}

// holdFor sets ticket 0's authorization to a held record carrying reason.
func holdFor(in *Inputs, reason pipeline.HoldReason) {
	in.Tickets[0].Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationHeld, PlanSHA256: testPlanSha, Reason: reason}
}

// TestDecideAuthorizationHold_ReasonSummary (#1695): the skip line of a held
// plan names why it was held: the codes in stored order, at most three matches
// in total, then `+<n> more`. A held record with no reason reads `reason
// unrecorded`, and a reason that fails validation is an unreadable record, never
// printed.
func TestDecideAuthorizationHold_ReasonSummary(t *testing.T) {
	const prefix = "awaiting human plan review ("
	m := func(i int) pipeline.HoldMatch {
		return pipeline.HoldMatch{Pattern: "*auth*", Location: fmt.Sprintf("src/auth/f%02d.go", i)}
	}
	var twenty []pipeline.HoldMatch
	for i := 0; i < 20; i++ {
		twenty = append(twenty, m(i))
	}
	tests := []struct {
		name   string
		reason pipeline.HoldReason
		want   string
	}{
		{"no reason is unrecorded", nil, prefix + "reason unrecorded)"},
		{"empty reason is unrecorded", pipeline.HoldReason{}, prefix + "reason unrecorded)"},
		{"one code", pipeline.HoldReason{{Code: pipeline.HoldOpenQuestion}}, prefix + "open-question)"},
		{"codes in stored order", pipeline.HoldReason{{Code: pipeline.HoldEscalated}, {Code: pipeline.HoldInconclusive}, {Code: pipeline.HoldSize}}, prefix + "escalated, inconclusive, size)"},
		{"one match", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{m(0)}}}, prefix + "sensitive-path: src/auth/f00.go [*auth*])"},
		{"three matches show no more", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{m(0), m(1), m(2)}}},
			prefix + "sensitive-path: src/auth/f00.go [*auth*], src/auth/f01.go [*auth*], src/auth/f02.go [*auth*])"},
		{"four matches truncate to three and +1 more", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{m(0), m(1), m(2), m(3)}}},
			prefix + "sensitive-path: src/auth/f00.go [*auth*], src/auth/f01.go [*auth*], src/auth/f02.go [*auth*], +1 more)"},
		{"25 matching paths store 20 plus 5 omitted and show +22 more", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: twenty, Omitted: 5}},
			prefix + "sensitive-path: src/auth/f00.go [*auth*], src/auth/f01.go [*auth*], src/auth/f02.go [*auth*], +22 more)"},
		{"both a path and an open question", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{m(0)}}, {Code: pipeline.HoldOpenQuestion}},
			prefix + "sensitive-path, open-question: src/auth/f00.go [*auth*])"},
		{"destructive-signal pseudo-pattern under a heading", pipeline.HoldReason{{Code: pipeline.HoldDestructiveSignal, Matches: []pipeline.HoldMatch{{Pattern: "missing heading", Location: "### Risks"}}}},
			prefix + "destructive-signal: ### Risks [missing heading])"},

		// Default-deny: a reason that fails the write-time rules is an unreadable
		// record, and its text never reaches the log.
		{"ESC in a location is unreadable", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{{Pattern: "*auth*", Location: "src/\x1b[31mauth.go"}}}}, "plan authorization unreadable"},
		{"C1 control in a location is unreadable", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{{Pattern: "*auth*", Location: "src/\u0085auth.go"}}}}, "plan authorization unreadable"},
		{"newline in a location is unreadable", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{{Pattern: "*auth*", Location: "a\nskip: forged"}}}}, "plan authorization unreadable"},
		{"unknown code is unreadable", pipeline.HoldReason{{Code: pipeline.HoldCode("bogus")}}, "plan authorization unreadable"},
		{"duplicate code is unreadable", pipeline.HoldReason{{Code: pipeline.HoldSize}, {Code: pipeline.HoldSize}}, "plan authorization unreadable"},
		{"glob pattern is unreadable", pipeline.HoldReason{{Code: pipeline.HoldSensitivePath, Matches: []pipeline.HoldMatch{{Pattern: "internal/*custom*", Location: "src/x.go"}}}}, "plan authorization unreadable"},
		{"matches on a non-pattern code are unreadable", pipeline.HoldReason{{Code: pipeline.HoldSize, Matches: []pipeline.HoldMatch{m(0)}}}, "plan authorization unreadable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			holdFor(&in, tc.reason)
			got := Decide(in)
			assertDecisions(t, got, []wantDecision{{42, ActionSkip, tc.want, ""}})
			if strings.ContainsAny(got[0].Reason, "\x1b\n\u0085") {
				t.Errorf("reason %q carries a control character", got[0].Reason)
			}
		})
	}
}

// A reasoned hold is still a hold at every stage and with the stage gate off,
// and still takes no capacity.
func TestDecideAuthorizationHold_ReasonedHoldKeepsEveryHoldProperty(t *testing.T) {
	reason := pipeline.HoldReason{{Code: pipeline.HoldAttended}}
	const want = "awaiting human plan review (attended)"
	t.Run("stage gate off", func(t *testing.T) {
		in := baseInputs()
		in.Config.PipelineStageGate = false
		holdFor(&in, reason)
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
	})
	for _, stage := range []pipeline.Stage{pipeline.StageWaitingForPlanApproval, pipeline.StagePlanApproved, pipeline.StageExecuted} {
		t.Run(string(stage), func(t *testing.T) {
			in := baseInputs()
			withStage(&in, 0, stage)
			holdFor(&in, reason)
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, want, ""}})
		})
	}
	t.Run("takes no capacity", func(t *testing.T) {
		in := baseInputs()
		in.Config.ConcurrencyCap = 1
		in.Tickets = append(in.Tickets, authorized(Ticket{Repo: "o/r", Number: 43, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}))
		in.Plans = append(in.Plans, Plan{Repo: "o/r", Path: ".plans/43-y.md", TicketID: 43, Status: "planned", Sha256: testPlanSha})
		holdFor(&in, reason)
		assertDecisions(t, Decide(in), []wantDecision{
			{42, ActionSkip, want, ""},
			{43, ActionDispatch, "dispatch", "claude"},
		})
	})
}

// -- #1464: session eligibility before capacity ------------------------------

// TestDecideSessionEligibility covers the gate's closed set, the permissive map
// miss and the default-denied unrecognized value.
func TestDecideSessionEligibility(t *testing.T) {
	tests := []struct {
		name string
		elig map[string]SessionEligibility
		want wantDecision
	}{
		{"eligible dispatches", map[string]SessionEligibility{"o/r": SessionEligible}, wantDecision{42, ActionDispatch, "dispatch", "claude"}},
		{"missing map entry is permissive", map[string]SessionEligibility{"o/other": SessionAbsent}, wantDecision{42, ActionDispatch, "dispatch", "claude"}},
		{"nil map is permissive", nil, wantDecision{42, ActionDispatch, "dispatch", "claude"}},
		{"unconfigured skips", map[string]SessionEligibility{"o/r": SessionUnconfigured}, wantDecision{42, ActionSkip, "session unconfigured", ""}},
		{"absent skips", map[string]SessionEligibility{"o/r": SessionAbsent}, wantDecision{42, ActionSkip, "session absent", ""}},
		{"probe failed skips", map[string]SessionEligibility{"o/r": SessionProbeFailed}, wantDecision{42, ActionSkip, "session probe failed", ""}},
		{"explicit zero value skips unrecognized", map[string]SessionEligibility{"o/r": ""}, wantDecision{42, ActionSkip, "session eligibility unrecognized", ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInputs()
			in.SessionEligibility = tc.elig
			assertDecisions(t, Decide(in), []wantDecision{tc.want})
		})
	}
}

// TestDecideSessionEligibility_AppliesToEveryPickupType: resume and planning
// pickups need a launchable session too.
func TestDecideSessionEligibility_AppliesToEveryPickupType(t *testing.T) {
	for name, in := range map[string]Inputs{"resume": resumeInputs(), "planning": planningCandidateInputs()} {
		t.Run(name, func(t *testing.T) {
			in.SessionEligibility = map[string]SessionEligibility{"o/r": SessionAbsent}
			assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "session absent", ""}})
		})
	}
}

// TestDecideSessionEligibility_GateOrder pins the order right after the memory
// headroom gate: memory headroom, session eligibility, authorization, cap.
func TestDecideSessionEligibility_GateOrder(t *testing.T) {
	t.Run("memory headroom outranks session eligibility", func(t *testing.T) {
		in := baseInputs()
		in.Config.MemoryHeadroom = 10
		in.RepoMemory = map[string]RepoMemory{"o/r": {Probe: MemoryProbeFailed}}
		in.SessionEligibility = map[string]SessionEligibility{"o/r": SessionAbsent}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "memory probe failed", ""}})
	})
	t.Run("session eligibility outranks authorization", func(t *testing.T) {
		in := baseInputs()
		in.SessionEligibility = map[string]SessionEligibility{"o/r": SessionAbsent}
		in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "session absent", ""}})
	})
	t.Run("authorization outranks the cap check", func(t *testing.T) {
		in := baseInputs()
		in.Config.ConcurrencyCap = 1
		in.Snapshot = snapshot(1, 0)
		in.Tickets[0].Authorization.Kind = pipeline.AuthorizationHeld
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "awaiting human plan review (reason unrecorded)", ""}})
	})
	t.Run("session eligibility outranks the cap check", func(t *testing.T) {
		in := baseInputs()
		in.Config.ConcurrencyCap = 1
		in.Snapshot = snapshot(1, 0)
		in.SessionEligibility = map[string]SessionEligibility{"o/r": SessionProbeFailed}
		assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, "session probe failed", ""}})
	})
}

// TestDecideSessionEligibility_IneligibleRepoTakesNoSlot: at cap 1 the bad
// repo's lower-numbered ticket is skipped for its session and the healthy
// repo's ticket takes the only slot.
func TestDecideSessionEligibility_IneligibleRepoTakesNoSlot(t *testing.T) {
	in := baseInputs()
	in.Config.ConcurrencyCap = 1
	in.Tickets = []Ticket{
		authorized(Ticket{Repo: "o/bad", Number: 1, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
		authorized(Ticket{Repo: "o/good", Number: 2, Labels: []string{"Planned"}, Assignees: []string{"octocat"}}),
	}
	in.Plans = []Plan{
		{Repo: "o/bad", Path: ".plans/1-a.md", TicketID: 1, Status: "planned", Sha256: testPlanSha},
		{Repo: "o/good", Path: ".plans/2-b.md", TicketID: 2, Status: "planned", Sha256: testPlanSha},
	}
	in.SessionEligibility = map[string]SessionEligibility{"o/bad": SessionUnconfigured, "o/good": SessionEligible}
	assertDecisions(t, Decide(in), []wantDecision{
		{1, ActionSkip, "session unconfigured", ""},
		{2, ActionDispatch, "dispatch", "claude"},
	})
}

// TestDecideDailyQuota_ReasonsKeepTheDecisionLineContract: formatDecision output is
// matched by lazyboards on the " dispatch " and " skip:" substrings, so no quota
// skip reason may carry either, whatever the reason text says (#1566).
func TestDecideDailyQuota_ReasonsKeepTheDecisionLineContract(t *testing.T) {
	cases := map[string]func(in *Inputs){
		"reached":  func(in *Inputs) { setQuota(in, 1, 1) },
		"paused":   func(in *Inputs) { setQuota(in, 0, 0) },
		"not read": func(in *Inputs) { in.Config.DailyQuota = quotaPtr(1) },
		"unreadable": func(in *Inputs) {
			in.Config.DailyQuota = quotaPtr(1)
			in.DailyQuota = DailyQuotaState{Unreadable: "quota state is corrupt"}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := baseInputs()
			mutate(&in)
			got := Decide(in)
			if len(got) != 1 || got[0].Action != ActionSkip {
				t.Fatalf("got %+v, want one skip", got)
			}
			line := formatDecision(got[0], nil)
			if !strings.HasPrefix(line, "o/r#42 skip: ") {
				t.Errorf("decision line %q lost the skip shape", line)
			}
			if strings.Count(line, " skip:") != 1 || strings.Contains(line, " dispatch ") {
				t.Errorf("decision line %q carries a second \" skip:\" or a \" dispatch \" substring", line)
			}
		})
	}
}
