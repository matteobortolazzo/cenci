package babysit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func localModeConfig(t *testing.T, mode, agent string) func(string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	old := localPolicyPath
	localPolicyPath = func() string { return path }
	t.Cleanup(func() { localPolicyPath = old })
	write := func(mode, agent string) {
		t.Helper()
		body := fmt.Sprintf(`{"dispatch":{"repos":[{"repo":"o/other","mode":"eligible-automerge"},{"repo":"O/R","mode":%q,"agent":%q}]}}`, mode, agent)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(mode, agent)
	return write
}

func TestLocalModeOffKeepsArmedMonitorAndHoldsEveryWriter(t *testing.T) {
	for _, tc := range []struct{ name, pr, checks string }{
		{"conflict", strings.Replace(automergeEligiblePR(), `"MERGEABLE"`, `"CONFLICTING"`, 1), ciCapGreen},
		{"ci", automergeEligiblePR(), `[{"bucket":"fail","name":"lint","state":"FAILURE"}]`},
		{"behind", strings.Replace(automergeEligiblePR(), `"mergeable"`, `"mergeStateStatus":"BEHIND","mergeable"`, 1), ciCapGreen},
		{"feedback", automergeEligiblePR(), ciCapGreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localModeConfig(t, "off", "claude")
			var calls [][]string
			script := []scriptedCall{{out: tc.pr}, {out: tc.checks}}
			withScriptedCommands(t, script, &calls)
			s := State{Repo: "o/r", PR: "42", Agent: "claude", LaunchSession: "repair", PendingKeys: []string{"discussion:1"}, IntervalSeconds: 60}
			terminal, delay, err := tick(&s)
			if err != nil || terminal || delay <= 0 || s.AutomergeReason != "local mode off" || len(s.PendingKeys) != 1 {
				t.Fatalf("tick terminal=%v delay=%v err=%v reason=%q pending=%v", terminal, delay, err, s.AutomergeReason, s.PendingKeys)
			}
			for _, c := range calls {
				if c[0] != "gh" || (c[1] != "pr" || c[2] != "view" && c[2] != "checks") {
					t.Fatalf("unexpected call %v", c)
				}
			}
		})
	}
}

func TestLocalModePreventsMergeWithAllOtherPermissions(t *testing.T) {
	for _, tc := range []struct{ mode, agent, want string }{
		{"pr-only", "claude", "local mode: pr-only"},
		{"eligible-automerge", "codex", "codex unattended"},
		{"eligible-automerge", "claude", "local mode changed"},
	} {
		t.Run(tc.mode+tc.agent, func(t *testing.T) {
			write := localModeConfig(t, tc.mode, tc.agent)
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			script := append(automergeFirstPassScript(), automergeGreenRecheckScript()...)
			withScriptedCommands(t, script, &calls)
			orig := execGh
			queueReads := 0
			execGh = func(args ...string) (string, string, error) {
				if hasArg(args, "query="+mergeQueueQuery) {
					queueReads++
					if queueReads == 2 {
						write("off", "claude")
					}
				}
				return orig(args...)
			}
			s := State{Repo: "o/r", PR: "42", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
			terminal, _, err := tick(&s)
			if err != nil || terminal || !strings.Contains(s.AutomergeReason, tc.want) {
				t.Fatalf("tick terminal=%v err=%v reason=%q, want %q", terminal, err, s.AutomergeReason, tc.want)
			}
			for _, c := range calls {
				if len(c) > 2 && c[1] == "pr" && c[2] == "merge" {
					t.Fatalf("merged under local hold %v", c)
				}
			}
		})
	}
}
func TestConfiguredReposOnOneHostKeepIndependentMergePermission(t *testing.T) {
	localModeConfig(t, "pr-only", "claude")
	withFleetAutomergeEnabled(t, true)
	for _, repo := range []string{"o/r", "o/other"} {
		t.Run(repo, func(t *testing.T) {
			var calls [][]string
			script := append(automergeFirstPassScript(), automergeGreenRecheckScript()...)
			script = append(script, scriptedCall{out: "merged"}, scriptedCall{out: strings.Replace(automergeEligiblePR(), `"OPEN"`, `"MERGED"`, 1)}, scriptedCall{out: "attributed"})
			withScriptedCommands(t, script, &calls)
			state := State{Repo: repo, PR: "42", Agent: "claude", IntervalSeconds: 60}
			if _, _, err := tick(&state); err != nil {
				t.Fatal(err)
			}
			merges := 0
			for _, c := range calls {
				if len(c) > 2 && c[1] == "pr" && c[2] == "merge" {
					merges++
					if target, _ := argValue(c, "--repo"); target != repo {
						t.Errorf("merge targets %q instead of %s", target, repo)
					}
				}
			}
			if repo == "o/r" && (merges != 0 || state.AutomergeReason != "local mode: pr-only") || repo == "o/other" && (merges != 1 || state.AutomergeDecision != "merge") {
				t.Errorf("%s: %d merge calls, decision=%q reason=%q", repo, merges, state.AutomergeDecision, state.AutomergeReason)
			}
		})
	}
}

func TestUnreadableLocalSelectionHoldsSupervisorWrites(t *testing.T) {
	for _, body := range []string{"null", "{", `{"dispatch":null}`, `{"dispatch":{"repos":null}}`, `{"dispatch":{"repos":[null]}}`} {
		t.Run(body, func(t *testing.T) {
			localModeConfig(t, "eligible-automerge", "claude")
			if err := os.WriteFile(localPolicyPath(), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			var calls [][]string
			withScriptedCommands(t, []scriptedCall{{out: automergeEligiblePR()}, {out: ciCapGreen}}, &calls)
			s := State{Repo: "o/r", PR: "42", IntervalSeconds: 60}
			if _, _, err := tick(&s); err != nil || s.AutomergeReason != "local mode config unreadable" {
				t.Fatalf("err=%v reason=%q", err, s.AutomergeReason)
			}
		})
	}
}
