package babysit

import (
	"errors"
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

// failingCITick runs one tick of an armed o/r#42 supervisor whose CI is red, so
// an unheld tick launches ci-repair, against a fleet config with this body.
func failingCITick(t *testing.T, body string) (State, [][]string, error) {
	t.Helper()
	localModeConfig(t, "eligible-automerge", "claude")
	if err := os.WriteFile(localPolicyPath(), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	withScriptedCommands(t, failingCIScript(), &calls)
	stubPanes(t, panesAlways(noWorkerInventory))
	original := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = original })
	s := State{Repo: "o/r", PR: "42", Agent: "claude", LaunchSession: "work", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	_, _, err := tick(&s)
	return s, calls, err
}

func failingCIScript() []scriptedCall {
	return []scriptedCall{
		{out: automergeEligiblePR()},
		{out: `[{"bucket":"fail","name":"lint","state":"FAILURE"}]`, err: &ghExitError{code: 1, err: errors.New("exit status 1")}, stderr: "1 of 1 checks failing"},
		{out: `[]`},
		{out: `[]`},
	}
}

// A fleet config the dispatch loader tolerates, with nothing in it about this
// repo, must not stop a legacy supervisor's CI repair.
func TestFleetConfigContentAboutOtherReposDoesNotHoldLegacySupervisor(t *testing.T) {
	for name, body := range map[string]string{
		"top-level null":    `null`,
		"dispatch null":     `{"dispatch":null}`,
		"repos null":        `{"dispatch":{"repos":null}}`,
		"null entry":        `{"dispatch":{"repos":[null]}}`,
		"blank repo entry":  `{"dispatch":{"repos":[{"repo":"","dir":"/x"},{"repo":"o/other","mode":"pr-only"}]}}`,
		"other repo is bad": `{"dispatch":{"repos":[{"repo":"o/other","mode":"bogus"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, calls, err := failingCITick(t, body)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(s.AutomergeReason, "local mode") {
				t.Fatalf("held by another repo's config: %q", s.AutomergeReason)
			}
			if _, found := launchCallArgs(calls, "ci-repair"); !found {
				t.Fatalf("ci-repair not launched: %#v", calls)
			}
		})
	}
}

// A file that cannot be read or parsed leaves this repo's mode unknowable: no
// worker starts and no merge happens, the recorded reason names the cause, and
// the hold lifts on the next tick once the file reads again.
func TestUnreadableFleetConfigHoldsWithASpecificReasonUntilItReadsAgain(t *testing.T) {
	for _, tc := range []struct{ name, body, cause string }{
		{"invalid JSON", `{`, "not valid JSON"},
		{"dispatch not an object", `{"dispatch":"x"}`, "dispatch is not an object"},
		{"repos not an array", `{"dispatch":{"repos":"x"}}`, "dispatch.repos is not an array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, calls, err := failingCITick(t, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			want := "local mode config unreadable: "
			if !strings.HasPrefix(s.AutomergeReason, want) || !strings.Contains(s.AutomergeReason, tc.cause) {
				t.Fatalf("reason = %q, want %q... naming %q", s.AutomergeReason, want, tc.cause)
			}
			if _, found := launchCallArgs(calls, "ci-repair"); found {
				t.Fatalf("a worker launched under an unreadable mode config: %#v", calls)
			}
			// Readable again: the next tick carries on and launches the repair.
			if err := os.WriteFile(localPolicyPath(), []byte(`{"dispatch":{"repos":[{"repo":"","dir":"/x"}]}}`), 0600); err != nil {
				t.Fatal(err)
			}
			calls = nil
			withScriptedCommands(t, failingCIScript(), &calls)
			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(s.AutomergeReason, "local mode") {
				t.Fatalf("hold did not lift: %q", s.AutomergeReason)
			}
			if _, found := launchCallArgs(calls, "ci-repair"); !found {
				t.Fatalf("ci-repair not launched after the config read again: %#v", calls)
			}
		})
	}
}

// Merge stays default-denied for an unparseable config even with the fleet
// switch on and a fully eligible PR.
func TestUnreadableFleetConfigDeniesMerge(t *testing.T) {
	localModeConfig(t, "eligible-automerge", "claude")
	if err := os.WriteFile(localPolicyPath(), []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	script := append(automergeFirstPassScript(), automergeGreenRecheckScript()...)
	withScriptedCommands(t, script, &calls)
	s := State{Repo: "o/r", PR: "42", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60}
	if _, _, err := tick(&s); err != nil || !strings.HasPrefix(s.AutomergeReason, "local mode config unreadable: ") {
		t.Fatalf("err=%v reason=%q", err, s.AutomergeReason)
	}
	for _, c := range calls {
		if len(c) > 2 && c[1] == "pr" && c[2] == "merge" {
			t.Fatalf("merged with an unreadable mode config: %v", c)
		}
	}
}

// runWorkflow is the last gate before `cenci run`: it re-reads the config.
func TestRunWorkflowRereadsTheFleetConfig(t *testing.T) {
	original := tmuxHasSession
	tmuxHasSession = func(string, string) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxHasSession = original })
	for _, tc := range []struct {
		name, body, wantErr string
	}{
		{"unparseable", `{`, "launch ci-repair held: local mode config unreadable: "},
		{"other repo's blank entry", `{"dispatch":{"repos":[{"repo":"","dir":"/x"}]}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localModeConfig(t, "eligible-automerge", "claude")
			if err := os.WriteFile(localPolicyPath(), []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			var calls [][]string
			withScriptedCommands(t, nil, &calls)
			s := State{Repo: "o/r", PR: "42", Agent: "claude", LaunchSession: "work"}
			ran, err := runWorkflow(&s, "ci-repair", "42")
			switch {
			case tc.wantErr == "" && (err != nil || !ran):
				t.Fatalf("ran=%v err=%v", ran, err)
			case tc.wantErr != "" && (ran || err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("ran=%v err=%v, want %q", ran, err, tc.wantErr)
			}
		})
	}
}
