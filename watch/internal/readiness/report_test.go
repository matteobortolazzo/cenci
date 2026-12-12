package readiness

import (
	"encoding/json"
	"strings"
	"testing"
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
