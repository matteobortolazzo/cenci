package readiness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

func TestEffectiveModeAndRequiredHolds(t *testing.T) {
	for _, tc := range []struct {
		name, mode   string
		merge, fleet bool
		hold, want   string
	}{
		{"PR-only ignores merge switches", "pr-only", false, false, "", "PR-only"},
		{"eligible requires both", "eligible-automerge", true, true, "", "eligible-automerge"},
		{"legacy absent policy downgrades", "legacy", false, true, "", "PR-only"},
		{"fleet off downgrades", "eligible-automerge", true, false, "", "PR-only"},
		{"legacy permits existing combination", "legacy", true, true, "", "eligible-automerge"},
		{"explicit off", "off", true, true, "local mode off", "not ready (local mode off)"},
		{"other runner", "pr-only", false, false, "another runner appears active", "not ready (another runner appears active)"},
		{"unreadable fleet", "eligible-automerge", true, false, "fleet automerge state unreadable", "not ready (fleet automerge state unreadable)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{LocalMode: tc.mode}
			if tc.hold != "" {
				r.check("prerequisite", "failed", "test", tc.hold, true, false)
			}
			r.finish(tc.merge, tc.fleet)
			if r.Mode != tc.want {
				t.Errorf("mode %q, want %q", r.Mode, tc.want)
			}
		})
	}
}

// TestMergePolicyStatusHoldsExplicitEligibleAutomerge pins the merge policy
// check and the mode it yields once finish runs. The probe ordering in resolve
// cannot isolate this check's blocking and probe-error flags, so it is driven
// directly: only explicit eligible-automerge with a successful policy read and
// no automerge block holds the runner; pr-only and legacy keep their downgrade
// and an unreadable policy stays unverified and non-blocking.
func TestMergePolicyStatusHoldsExplicitEligibleAutomerge(t *testing.T) {
	const (
		held       = "policy not on default branch"
		configured = "per-ticket automerge:ok and PR-specific CI, feedback and policy checks required"
		// capsReason is babysit's own rejection text, which the probe copies into
		// Policy.MergeReason for a merged block it will not enforce.
		capsReason = "automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)"
	)
	for _, tc := range []struct {
		name, mode, priorHold string
		policy                Policy
		fleet                 bool
		wantState, wantDetail string
		wantMode              string
	}{
		{"eligible confirmed policy without automerge holds", "eligible-automerge", "", Policy{Lean: true}, true, "failed", held, "not ready (policy not on default branch)"},
		{"eligible with fleet off still holds", "eligible-automerge", "", Policy{Lean: true}, false, "failed", held, "not ready (policy not on default branch)"},
		{"eligible with unreadable policy stays unverified", "eligible-automerge", "", Policy{Error: "default branch unreadable"}, true, "unverified", held, "PR-only"},
		{"pr-only keeps the unverified downgrade", "pr-only", "", Policy{Lean: true}, true, "unverified", held, "PR-only"},
		{"legacy keeps the unverified downgrade", "legacy", "", Policy{Lean: true}, true, "unverified", held, "PR-only"},
		{"eligible with merge policy is configured", "eligible-automerge", "", Policy{Lean: true, Merge: true}, true, "configured", configured, "eligible-automerge"},
		{"earlier hold keeps the first blocking detail", "eligible-automerge", "gh auth", Policy{Lean: true}, true, "failed", held, "not ready (gh auth)"},
		{"eligible with a rejected merged block reports babysit's reason", "eligible-automerge", "", Policy{Lean: true, MergeReason: capsReason}, true, "failed", capsReason, "not ready (" + capsReason + ")"},
		{"earlier hold wins over merge reason", "eligible-automerge", "gh auth", Policy{Lean: true, MergeReason: capsReason}, true, "failed", capsReason, "not ready (gh auth)"},
		{"merge true ignores reason", "eligible-automerge", "", Policy{Lean: true, Merge: true, MergeReason: capsReason}, true, "configured", configured, "eligible-automerge"},
		{"pr-only with a rejected merged block reports the reason without blocking", "pr-only", "", Policy{Lean: true, MergeReason: capsReason}, true, "unverified", capsReason, "PR-only"},
		{"legacy with a rejected merged block reports the reason without blocking", "legacy", "", Policy{Lean: true, MergeReason: capsReason}, true, "unverified", capsReason, "PR-only"},
		{"a probe error ignores any merge reason", "eligible-automerge", "", Policy{Error: "default branch unreadable", MergeReason: capsReason}, true, "unverified", held, "PR-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{LocalMode: tc.mode}
			if tc.priorHold != "" {
				r.check("authentication", "failed", "test", tc.priorHold, true, false)
			}
			before := len(r.Checks)
			r.mergePolicyStatus(tc.policy)
			if got := len(r.Checks) - before; got != 1 {
				t.Fatalf("recorded %d checks, want exactly one", got)
			}
			c := r.Checks[len(r.Checks)-1]
			if c.Name != "merge policy" || c.Source != "confirmed default branch" || c.State != tc.wantState || c.Detail != tc.wantDetail {
				t.Errorf("check %+v, want merge policy/confirmed default branch/%s/%q", c, tc.wantState, tc.wantDetail)
			}
			r.finish(tc.policy.Merge, tc.fleet)
			if r.Mode != tc.wantMode {
				t.Errorf("mode %q, want %q", r.Mode, tc.wantMode)
			}
			if r.ProbeError {
				t.Error("a successful negative merge-policy probe must keep exit 0")
			}
		})
	}
}

// TestSummarySetupDefaultDecisions pins readiness's actual decision for an
// omitted agent, an explicit `off` and a legacy enrollment with no mode, all
// resolved from the shared setupdefaults values.
func TestSummarySetupDefaultDecisions(t *testing.T) {
	// Summary reads the capacity ledger through Peek, so keep it off the real one.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const repo = "o/r"
	for _, tc := range []struct {
		name, dispatchBlock string
		want                Report
		wantMode            string
	}{
		{
			name:          "omitted agent with pr-only takes the default client for every stage",
			dispatchBlock: `"repos":[{"repo":"o/r","dir":"/x","session":"s","mode":"` + setupdefaults.ModePROnly + `"}]`,
			want: Report{
				LocalMode: setupdefaults.ModePROnly, ModeSource: "dispatch.repos[].mode",
				Agent: setupdefaults.DefaultAgent, PlanAgent: setupdefaults.DefaultAgent, ImplementAgent: setupdefaults.DefaultAgent,
			},
			wantMode: "not checked (" + setupdefaults.ModePROnly + " configured; run cenci autonomy status)",
		},
		{
			name:          "explicit off holds the repository",
			dispatchBlock: `"repos":[{"repo":"o/r","dir":"/x","session":"s","mode":"` + setupdefaults.ModeOff + `"}]`,
			want: Report{
				LocalMode: setupdefaults.ModeOff, ModeSource: "dispatch.repos[].mode",
				Agent: setupdefaults.DefaultAgent, PlanAgent: setupdefaults.DefaultAgent, ImplementAgent: setupdefaults.DefaultAgent,
			},
			wantMode: "not ready (local mode off)",
		},
		{
			name:          "legacy enrollment with no mode follows dispatch.defaultAgent",
			dispatchBlock: `"defaultAgent":"` + setupdefaults.AgentCodex + `","repos":[{"repo":"o/r","dir":"/x","session":"s"}]`,
			want: Report{
				LocalMode: setupdefaults.UnsetEnrollmentMode, ModeSource: "legacy (no local mode)",
				Agent: setupdefaults.AgentCodex, PlanAgent: setupdefaults.AgentCodex, ImplementAgent: setupdefaults.AgentCodex,
			},
			wantMode: "not checked (" + setupdefaults.ModeLegacy + " configured; run cenci autonomy status)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"dispatch":{`+tc.dispatchBlock+`}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			got := Summary(path, dispatch.RepoIdentity{Repo: repo, Dir: "/x"})
			if got.LocalMode != tc.want.LocalMode || got.ModeSource != tc.want.ModeSource ||
				got.Agent != tc.want.Agent || got.PlanAgent != tc.want.PlanAgent || got.ImplementAgent != tc.want.ImplementAgent {
				t.Errorf("report = {mode %q source %q agent %q plan %q implement %q}, want {%q %q %q %q %q}",
					got.LocalMode, got.ModeSource, got.Agent, got.PlanAgent, got.ImplementAgent,
					tc.want.LocalMode, tc.want.ModeSource, tc.want.Agent, tc.want.PlanAgent, tc.want.ImplementAgent)
			}
			if got.Mode != tc.wantMode {
				t.Errorf("Mode = %q, want %q", got.Mode, tc.wantMode)
			}
		})
	}
}

// TestRuntimeSandboxDecision pins the runtime probe's sandbox decision: an unset
// host `sandbox` key launches in the sandbox, and an explicit value is kept.
func TestRuntimeSandboxDecision(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct {
		name string
		host *bool
		want bool
	}{
		{"unset key uses the sandbox", nil, true},
		{"explicit false uses the host", &no, false},
		{"explicit true uses the sandbox", &yes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchesInSandbox(tc.host); got != tc.want {
				t.Errorf("launchesInSandbox = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnconfiguredStatusRemainsReadableForConfigure(t *testing.T) {
	r := Report{Repo: "test/repo", Checks: []Check{}}
	r.check("authentication", "failed", "gh", "gh auth", true, false)
	r.finish(false, false)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"enrolled":false`, `"onboarding":""`, `"session":""`, `"name":"authentication"`, `"state":"failed"`, `"source":"gh"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("missing %s in %s", key, b)
		}
	}
	if r.ProbeError {
		t.Error("successful negative probe must keep exit 0")
	}
}
