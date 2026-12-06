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
		{"absent policy downgrades", "eligible-automerge", false, true, "", "PR-only"},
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
