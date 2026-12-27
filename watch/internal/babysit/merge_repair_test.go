package babysit

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

func TestConflictRepairAlwaysUsesOpusWithoutChangingSupervisorAgent(t *testing.T) {
	for _, agent := range []string{"codex", "claude", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
			s := State{PR: "42", Repo: "o/r", Agent: agent, LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300}
			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}
			args, ok := launchCallArgs(calls, "merge-repair")
			if !ok {
				t.Fatalf("missing merge-repair launch: %v", calls)
			}
			assertFlagValue(t, args, "--agent", "claude")
			assertFlagValue(t, args, "--model", "opus")
			// #1497: forcing claude/opus must not drop the unattended pin.
			assertPinnedUnattendedOnce(t, args)
			assertFlagValue(t, args, "--session", "work")
			assertFlagValue(t, args, "--dir", "/repo/root")
			if s.Agent != agent || s.Status != "running" || s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 1 {
				t.Fatalf("unexpected repair state: %+v", s)
			}
		})
	}
}

func TestLegacyConflictNotificationDoesNotSuppressRepair(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := State{SchemaVersion: stateSchemaVersion, PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", ConflictNotifiedSHA: "abc", Status: "needs-input"}
	if err := save(path, legacy); err != nil {
		t.Fatal(err)
	}
	s := load(path)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if countWorkflowLaunches(calls, "merge-repair") != 1 || s.Status != "running" || s.ConflictRepairSHA != "abc" {
		t.Fatalf("legacy notification blocked automatic repair: state=%+v, calls=%v", s, calls)
	}
	if err := save(path, s); err != nil {
		t.Fatal(err)
	}
	s = load(path)
	if s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 1 || s.ConflictNotifiedSHA != "abc" {
		t.Fatalf("repair state failed round trip: %+v", s)
	}
}

func TestKnownConflictResolutionResetsBudgetBeforeCIRetryCap(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{cleanOpenPR("abc"), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", ConflictRepairSHA: "previous", ConflictFixAttempts: 3, FixAttempts: fixCap}
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("CI retry cap error = %v, want nil: the cap pauses CI repair without stopping the tick", err)
	}
	if s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0 || s.Status != "needs-input" || !s.CIRepairPaused {
		t.Fatalf("CI retry cap retained stale conflict episode or lost the pause: %+v", s)
	}
}

func TestConflictRepairBudgetSurvivesUnknownAndResetsOnlyWhenClear(t *testing.T) {
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", IntervalSeconds: 300}
	for _, head := range []string{"a", "b", "c"} {
		var calls [][]string
		withCommands(t, []string{conflictingOpenPR(head), `[]`, `[]`, `[]`}, &calls)
		if _, _, err := tick(&s); err != nil {
			t.Fatal(err)
		}
		if countWorkflowLaunches(calls, "merge-repair") != 1 {
			t.Fatalf("missing repair for %s: %v", head, calls)
		}
	}
	var calls [][]string
	unknown := `{"state":"OPEN","headRefOid":"d","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN"}`
	withCommands(t, []string{unknown, `[]`, `[]`, `[]`}, &calls)
	if _, delay, err := tick(&s); err != nil || delay != 300*time.Second {
		t.Fatalf("unknown conflict episode tick delay=%v, err=%v", delay, err)
	}
	if s.ConflictFixAttempts != 3 || s.ConflictRepairSHA != "c" {
		t.Fatalf("unknown mergeability erased budget: %+v", s)
	}
	withCommands(t, []string{conflictingOpenPR("d"), `[]`, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("cap must keep polling: %v", err)
	}
	if countWorkflowLaunches(calls, "babysit-attention") != 1 || s.Status != "needs-input" || s.ConflictFixAttempts != 3 {
		t.Fatalf("cap failed: state=%+v, calls=%v", s, calls)
	}
	calls = nil
	withCommands(t, []string{conflictingOpenPR("d"), `[]`, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if countWorkflowLaunches(calls, "babysit-attention") != 0 || countWorkflowLaunches(calls, "merge-repair") != 0 || s.Status != "needs-input" {
		t.Fatalf("capped same-head observation dispatched again: state=%+v, calls=%v", s, calls)
	}
	withCommands(t, []string{cleanOpenPR("d"), `[]`, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.ConflictFixAttempts != 0 || s.ConflictRepairSHA != "" || s.ConflictNotifiedSHA != "" || s.Status != "running" {
		t.Fatalf("clear conflict did not reset budget: %+v", s)
	}
	withCommands(t, []string{conflictingOpenPR("e"), `[]`, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.ConflictFixAttempts != 1 || s.ConflictRepairSHA != "e" {
		t.Fatalf("new episode failed to repair: %+v", s)
	}
}

func TestConflictDefersCIRepairWithoutConsumingSameHeadDispatch(t *testing.T) {
	var calls [][]string
	failing := `[{"bucket":"fail","name":"test","state":"FAILURE"}]`
	withCommands(t, []string{conflictingOpenPR("abc"), failing, `[]`, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.FixAttempts != 0 || s.LastRepairedSHA != "" || s.RepairPending || countWorkflowLaunches(calls, "ci-repair") != 0 {
		t.Fatalf("conflict consumed CI dispatch: state=%+v, calls=%v", s, calls)
	}
	calls = nil
	withCommands(t, []string{cleanOpenPR("abc"), failing, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	args, ok := launchCallArgs(calls, "ci-repair")
	if !ok || s.FixAttempts != 1 || s.LastRepairedSHA != "abc" {
		t.Fatalf("same-head CI repair stranded: state=%+v, calls=%v", s, calls)
	}
	assertFlagValue(t, args, "--agent", "codex")
}

func TestConflictDefersFeedbackUntilClear(t *testing.T) {
	var calls [][]string
	comments := `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, comments, `[]`}, &calls)
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work"}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.PendingKeys, []string{"comment:7"}) || len(s.LaunchedKeys) != 0 || countAddressReviewLaunches(calls) != 0 {
		t.Fatalf("feedback was lost or dispatched concurrently: state=%+v, calls=%v", s, calls)
	}
	calls = nil
	unknown := `{"state":"OPEN","headRefOid":"abc","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN"}`
	withCommands(t, []string{unknown, `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, comments, `[]`, unresolvedThreadFor(7)}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if countAddressReviewLaunches(calls) != 0 || countWorkflowLaunches(calls, "ci-repair") != 0 || len(s.LaunchedKeys) != 0 || s.LastRepairedSHA != "" || s.FixAttempts != 0 {
		t.Fatalf("unknown mergeability released a concurrent writer: state=%+v, calls=%v", s, calls)
	}
	calls = nil
	withCommands(t, []string{cleanOpenPR("abc"), `[]`, comments, `[]`, unresolvedThreadFor(7)}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	args, ok := launchCallArgs(calls, "babysit-review")
	if !ok || !slices.Equal(s.LaunchedKeys, []string{"comment:7"}) {
		t.Fatalf("deferred feedback did not launch: state=%+v, calls=%v", s, calls)
	}
	assertFlagValue(t, args, "--agent", "codex")
}

func TestConflictRepairLifecycleRecoversEndedWorkersAtSameHead(t *testing.T) {
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300}
	for _, step := range []struct {
		name, head string
		active     bool
		wantRepair bool
		wantCap    bool
		attempts   int
	}{
		{"initial launch", "abc", false, true, false, 1},
		{"same head live", "abc", true, false, false, 1},
		{"changed head live", "def", true, false, false, 1},
		{"same head ended retries", "abc", false, true, false, 2},
		{"changed head ended retries", "def", false, true, false, 3},
		{"third attempt still live", "def", true, false, false, 3},
		{"third attempt ended reaches cap", "def", false, false, true, 3},
		{"cap deduplicates attention", "def", false, false, false, 3},
	} {
		t.Run(step.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR(step.head), `[]`, `[]`, `[]`}, &calls)
			reads := stubPanes(t, panesAlways(paneRowOf("42-merge-repair", !step.active, "/repo/root")))
			terminal, delay, err := tick(&s)
			if terminal || err != nil || delay != 300*time.Second {
				t.Fatalf("tick terminal=%v, delay=%v, err=%v", terminal, delay, err)
			}
			if !slices.Equal(*reads, []string{"|work"}) {
				t.Fatalf("inventory reads = %v, want one of the recorded session", *reads)
			}
			if (countWorkflowLaunches(calls, "merge-repair") == 1) != step.wantRepair || (countWorkflowLaunches(calls, "babysit-attention") == 1) != step.wantCap || s.ConflictFixAttempts != step.attempts {
				t.Fatalf("wrong lifecycle dispatch: state=%+v calls=%v", s, calls)
			}
		})
	}
}

func TestConflictRepairProbeFailureDoesNotLaunchDuplicate(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`}, &calls)
	stubPanes(t, func(int) (string, error) { return "", errors.New("tmux unavailable") })
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", ConflictRepairSHA: "abc", ConflictFixAttempts: 1}
	if _, _, err := tick(&s); err == nil || !strings.Contains(err.Error(), "tmux unavailable") {
		t.Fatalf("probe failure not surfaced: %v", err)
	}
	if countWorkflowLaunches(calls, "merge-repair") != 0 || s.ConflictFixAttempts != 1 || s.ConflictRepairSHA != "abc" || s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Fatalf("probe failure consumed repair state: state=%+v calls=%v", s, calls)
	}
}

func TestConflictRepairDefersToManuallyStartedWorker(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root")))
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300}
	if _, delay, err := tick(&s); err != nil || delay != 300*time.Second {
		t.Fatalf("manual worker tick delay=%v err=%v", delay, err)
	}
	if countWorkflowLaunches(calls, "merge-repair") != 0 || s.ConflictFixAttempts != 0 || s.ConflictRepairSHA != "abc" || s.Status != "running" {
		t.Fatalf("manual worker duplicated or consumed budget: state=%+v calls=%v", s, calls)
	}
}

// #1457 (plan Q&A 5): the merge-repair cap attention also waits for no live
// writer. At the cap, a live CI worker (any live writer counts) opens no
// attention and records no notification; once it ends, the next tick opens
// exactly one attention and records it.
func TestConflictCapAttentionWaitsForLiveWriter(t *testing.T) {
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300,
		ConflictRepairSHA: "abc", ConflictFixAttempts: fixCap}

	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-ci-repair", false, "/repo/root")))
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick with a live writer at the cap: %v", err)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 0 || s.ConflictNotifiedSHA != "" {
		t.Fatalf("cap attention opened beside a live writer: launches=%d notified=%q", n, s.ConflictNotifiedSHA)
	}

	calls = nil
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-ci-repair", true, "/repo/root")))
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick after the writer ended: %v", err)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 1 || s.ConflictNotifiedSHA != "abc" {
		t.Fatalf("cap attention after the writer ended: launches=%d notified=%q, want 1 and abc", n, s.ConflictNotifiedSHA)
	}
	if n := countWorkflowLaunches(calls, "merge-repair"); n != 0 || s.ConflictFixAttempts != fixCap {
		t.Fatalf("merge-repair launched at the cap: launches=%d attempts=%d", n, s.ConflictFixAttempts)
	}
}

// #1457: GitHub reporting the PR clear while this PR's merge-repair worker is
// still live keeps the conflict episode, launches no ci-repair and keeps review
// deferred. The first clear tick after the pane ends releases the episode, and
// failing CI is then eligible on that same tick.
func TestConflictReleaseWaitsForTheMergeWorker(t *testing.T) {
	failing := `[{"bucket":"fail","name":"test","state":"FAILURE"}]`
	comments := `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300,
		ConflictRepairSHA: "abc", ConflictFixAttempts: 1}

	var calls [][]string
	withCommands(t, []string{cleanOpenPR("abc"), failing, comments, `[]`, unresolvedThreadFor(7)}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root")))
	if _, delay, err := tick(&s); err != nil || delay != 300*time.Second {
		t.Fatalf("clear tick with a live merge worker: delay=%v err=%v", delay, err)
	}
	if s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 1 {
		t.Fatalf("the episode was released while the merge worker was live: %+v", s)
	}
	if n := countWorkflowLaunches(calls, "ci-repair") + countAddressReviewLaunches(calls); n != 0 || s.FixAttempts != 0 {
		t.Fatalf("a second writer launched beside the live merge worker: launches=%d FixAttempts=%d calls=%v", n, s.FixAttempts, calls)
	}
	if !slices.Equal(s.PendingKeys, []string{"comment:7"}) || len(s.LaunchedKeys) != 0 {
		t.Fatalf("review feedback pending=%v launched=%v, want [comment:7] pending and unlaunched", s.PendingKeys, s.LaunchedKeys)
	}

	calls = nil
	withCommands(t, []string{cleanOpenPR("abc"), failing, comments, `[]`, unresolvedThreadFor(7)}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", true, "/repo/root")))
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("clear tick after the merge worker ended: %v", err)
	}
	if s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0 {
		t.Fatalf("the episode was not released once the merge worker ended: %+v", s)
	}
	if n := countWorkflowLaunches(calls, "ci-repair"); n != 1 || s.FixAttempts != 1 {
		t.Fatalf("failing CI after the release: ci-repair launches=%d FixAttempts=%d, want 1/1", n, s.FixAttempts)
	}
	if n := countAddressReviewLaunches(calls); n != 0 || len(s.LaunchedKeys) != 0 {
		t.Fatalf("address-review launched on the ci-repair tick: launches=%d launched=%v", n, s.LaunchedKeys)
	}
}

// #1457: a live `42-merge-repair` window whose repository has a different git
// common dir belongs to another repository's PR 42: it neither defers this
// PR's merge repair nor blocks its CI repair.
func TestForeignMergeRepairWindowDoesNotBlock(t *testing.T) {
	stubGitCommonDir(t, map[string]string{"/repo/root": "/repo/root/.git", "/elsewhere/repo": "/elsewhere/repo/.git"})
	foreign := paneRowOf("42-merge-repair", false, "/elsewhere/repo")

	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(foreign))
	s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300}
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if countWorkflowLaunches(calls, "merge-repair") != 1 || s.ConflictFixAttempts != 1 {
		t.Fatalf("a foreign merge-repair window deferred this PR's merge repair: state=%+v calls=%v", s, calls)
	}

	calls = nil
	withCommands(t, []string{cleanOpenPR("def"), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(foreign))
	ci := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300}
	if _, _, err := tick(&ci); err != nil {
		t.Fatal(err)
	}
	if countWorkflowLaunches(calls, "ci-repair") != 1 || ci.FixAttempts != 1 {
		t.Fatalf("a foreign merge-repair window blocked this PR's CI repair: state=%+v calls=%v", ci, calls)
	}
}

// -- #1738: merge-repair is pinned to Claude whatever the repo enrollment says --

const (
	// codexBaseEnrollment is the #1738 reproduction: a Codex base with a Codex
	// planning stage and a Claude implementation stage, which lets WorkHold pass.
	codexBaseEnrollment = `{"repo":"o/r","mode":"pr-only","agent":"codex","planAgent":"codex","implementAgent":"claude"}`
	// mergeRepairRecovery is the fragment every missing-Claude detail carries: the
	// recovery the operator needs.
	mergeRepairRecovery = "update cenci"
)

// withMergeRepairCapability installs a capability seam that reports every
// (agent, workflow) pair present except, when claudeMissing, (claude,
// merge-repair). It restores the previous seam on cleanup.
func withMergeRepairCapability(t *testing.T, claudeMissing bool) {
	t.Helper()
	var denied [][2]string
	if claudeMissing {
		denied = append(denied, [2]string{"claude", "merge-repair"})
	}
	t.Cleanup(SetWorkflowCapability(hasAllExcept(denied...)))
}

// conflictState is a supervisor armed with agent on PR 42 with no repair history.
func conflictState(agent string) State {
	return State{PR: "42", Repo: "o/r", Agent: agent, LaunchSession: "work", LaunchDir: "/repo/root", IntervalSeconds: 300, CurrentDelaySeconds: 900}
}

// requireClaudeOpusRepair asserts calls hold exactly one merge-repair launch with
// `--agent claude --model opus` and no other `cenci run`.
func requireClaudeOpusRepair(t *testing.T, calls [][]string) []string {
	t.Helper()
	if runs := runOrder(calls); len(runs) != 1 {
		t.Fatalf("cenci run calls = %v, want exactly one merge-repair", runs)
	}
	args, ok := launchCallArgs(calls, "merge-repair")
	if !ok {
		t.Fatalf("missing merge-repair launch: %v", calls)
	}
	assertFlagValue(t, args, "--agent", "claude")
	assertFlagValue(t, args, "--model", "opus")
	return args
}

// The reproduction through tick: a Codex-base enrollment with stage overrides
// must not reach merge-repair's argv.
func TestConflictRepairStaysClaudeUnderCodexBaseEnrollment(t *testing.T) {
	withEnrollment(t, codexBaseEnrollment)
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	s := conflictState("codex")

	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}

	requireClaudeOpusRepair(t, calls)
	if s.ConflictFixAttempts != 1 || s.ConflictRepairSHA != "abc" || s.Status != "running" {
		t.Fatalf("unexpected repair state: %+v", s)
	}
}

// A repo that selects no agent of its own, or selects Claude, launches
// merge-repair the same way: `--agent claude --model opus`.
func TestConflictRepairClaudeControlAndInheritedAgents(t *testing.T) {
	for _, tc := range []struct{ name, enrollment, armed string }{
		{"control: enrollment agent claude, supervisor armed claude", `{"repo":"o/r","mode":"pr-only","agent":"claude"}`, "claude"},
		{"legacy enrollment with no mode or agent under a codex supervisor", `{"repo":"o/r"}`, "codex"},
		{"pr-only enrollment with no agent field (defaults to claude)", `{"repo":"o/r","mode":"pr-only"}`, "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withEnrollment(t, tc.enrollment)
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
			s := conflictState(tc.armed)

			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}

			requireClaudeOpusRepair(t, calls)
			if s.ConflictFixAttempts != 1 {
				t.Fatalf("ConflictFixAttempts = %d, want 1", s.ConflictFixAttempts)
			}
		})
	}
}

// The recorded worker target and permit kind survive the pin: --session, the
// --tmux-socket only when recorded, --dir, --unattended last, and a
// merge-repair permit in the ledger.
func TestConflictRepairKeepsTargetUnattendedAndPermitKind(t *testing.T) {
	for _, tc := range []struct{ name, socket string }{
		{"recorded socket", "/run/tmux/work.sock"},
		{"no recorded socket", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCapHarness(t, 3)
			withEnrollment(t, codexBaseEnrollment)
			s := conflictState("codex")
			s.LaunchSocket = tc.socket

			calls, _ := h.tick(&s, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`})

			args := requireClaudeOpusRepair(t, calls)
			assertFlagValue(t, args, "--session", "work")
			assertFlagValue(t, args, "--dir", "/repo/root")
			assertPinnedUnattendedOnce(t, args)
			if tc.socket != "" {
				assertFlagValue(t, args, "--tmux-socket", tc.socket)
			} else if slices.Contains(args, "--tmux-socket") {
				t.Fatalf("argv %v carries --tmux-socket with no recorded socket", args)
			}
			entries := h.entries()
			if len(entries) != 1 || entries[0].Kind != capacity.KindMergeRepair {
				t.Fatalf("ledger entries = %+v, want one %s permit", entries, capacity.KindMergeRepair)
			}
		})
	}
}

// After fixCap merge-repair launches in one conflict episode, the next
// conflicting tick opens babysit-attention instead of a fourth merge-repair,
// still under the Codex-base enrollment.
func TestConflictRepairRetryCapOpensAttentionUnderCodexBaseEnrollment(t *testing.T) {
	withEnrollment(t, codexBaseEnrollment)
	s := conflictState("codex")
	for attempt := 1; attempt <= fixCap; attempt++ {
		var calls [][]string
		withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
		if _, _, err := tick(&s); err != nil {
			t.Fatal(err)
		}
		requireClaudeOpusRepair(t, calls)
		if s.ConflictFixAttempts != attempt {
			t.Fatalf("attempt %d: ConflictFixAttempts = %d", attempt, s.ConflictFixAttempts)
		}
	}

	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}

	if n := countWorkflowLaunches(calls, "merge-repair"); n != 0 || s.ConflictFixAttempts != fixCap {
		t.Fatalf("a merge-repair launched past the cap: launches=%d attempts=%d", n, s.ConflictFixAttempts)
	}
	args, ok := launchCallArgs(calls, "babysit-attention")
	if !ok || args[3] != "42 merge repair retry cap reached" {
		t.Fatalf("missing merge repair retry cap attention: %v", calls)
	}
	assertFlagValue(t, args, "--agent", "codex")
}

// cappedCore is a Core-armed supervisor whose merge-repair budget is used up.
// saved is the conflict notice marker the checkpoint last persisted, and atLaunch
// records it at every attention launch.
type cappedCore struct {
	State
	saved    string
	atLaunch []string
}

func newCappedCore(t *testing.T) *cappedCore {
	t.Helper()
	c := &cappedCore{State: coreState()}
	c.ConflictRepairSHA, c.ConflictFixAttempts = "abc", fixCap
	stubCoreRun(t, newCoreSupervisor(t), func(h *coreHost, r coreRun) (string, string, error) {
		if r.args[1] != "babysit-attention" || r.args[2] != "42 merge repair retry cap reached" {
			t.Errorf("cenci run %q, want only the merge-cap attention", r.args)
		}
		c.atLaunch = append(c.atLaunch, c.saved)
		return answerLaunched(h, r)
	})
	return c
}

func (c *cappedCore) tick(t *testing.T, view string) {
	t.Helper()
	var calls [][]string
	withCommands(t, []string{view, `[]`, `[]`, `[]`}, &calls)
	checkpoint := func() error { c.saved = c.ConflictNotifiedSHA; return nil }
	if _, _, err := tickWith(&c.State, checkpoint); err != nil {
		t.Fatalf("tick: %v", err)
	}
	requireNoRun(t, calls) // no tmux-path `cenci run`
}

// P84: one Core attention session per merge-repair hold episode, its marker saved
// before the launch.
func TestConflictRepairCapOpensOneCoreAttentionPerEpisode(t *testing.T) {
	s := newCappedCore(t)

	s.tick(t, conflictingOpenPR("abc"))
	s.tick(t, conflictingOpenPR("abc"))
	s.tick(t, `{"state":"OPEN","headRefOid":"abc","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN"}`)
	s.tick(t, conflictingOpenPR("abc"))

	if !slices.Equal(s.atLaunch, []string{"abc"}) {
		t.Fatalf("saved marker at each launch = %q, want one launch with abc saved", s.atLaunch)
	}
	if s.ConflictNotifiedSHA != "abc" || s.Status != "needs-input" || !strings.HasPrefix(s.WaitReason, reasonMergeRepairRetryCap) {
		t.Errorf("state = notified %q status %q wait %q", s.ConflictNotifiedSHA, s.Status, s.WaitReason)
	}

	// The conflict clears, so the episode ends; the next used-up budget is a new one.
	s.tick(t, cleanOpenPR("abc"))
	if s.ConflictNotifiedSHA != "" {
		t.Fatalf("ConflictNotifiedSHA = %q after the conflict cleared", s.ConflictNotifiedSHA)
	}
	s.ConflictRepairSHA, s.ConflictFixAttempts = "def", fixCap
	s.tick(t, conflictingOpenPR("def"))
	if len(s.atLaunch) != 2 {
		t.Errorf("attention launches = %d, want 2 (one per episode)", len(s.atLaunch))
	}
}

// A new head during the hold is the same episode on Core. tmux keeps its launch
// per head.
func TestConflictRepairCapNewHeadOpensNoSecondCoreSession(t *testing.T) {
	s := newCappedCore(t)

	s.tick(t, conflictingOpenPR("abc"))
	s.tick(t, conflictingOpenPR("def"))

	if len(s.atLaunch) != 1 || s.ConflictNotifiedSHA != "abc" {
		t.Errorf("attention launches %d, notified %q; want 1 and abc", len(s.atLaunch), s.ConflictNotifiedSHA)
	}

	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("def"), `[]`, `[]`, `[]`}, &calls)
	tmux := conflictState("codex")
	tmux.ConflictRepairSHA, tmux.ConflictFixAttempts, tmux.ConflictNotifiedSHA = "abc", fixCap, "abc"
	if _, _, err := tick(&tmux); err != nil {
		t.Fatal(err)
	}
	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 1 || tmux.ConflictNotifiedSHA != "def" {
		t.Errorf("tmux attention launches %d, notified %q; want 1 and def", n, tmux.ConflictNotifiedSHA)
	}
}

// A work hold gates merge-repair before anything else: no `cenci run`, and the
// hold's own reason is recorded, not the missing-Claude one.
func TestConflictRepairWorkHoldsStillGateMergeRepair(t *testing.T) {
	for _, tc := range []struct{ name, enrollment, want string }{
		{"mode off", `{"repo":"o/r","mode":"off","agent":"codex"}`, "local mode off"},
		{"codex-only handoff unverified", `{"repo":"o/r","mode":"eligible-automerge","agent":"codex"}`, "codex unattended handoff unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withEnrollment(t, tc.enrollment)
			withMergeRepairCapability(t, true)
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
			s := conflictState("codex")

			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}

			if runs := runOrder(calls); len(runs) != 0 {
				t.Fatalf("cenci run called under a work hold: %v", runs)
			}
			if !strings.Contains(s.AutomergeReason, tc.want) || s.ConflictFixAttempts != 0 {
				t.Fatalf("AutomergeReason = %q attempts=%d, want %q and no attempt", s.AutomergeReason, s.ConflictFixAttempts, tc.want)
			}
		})
	}
}

// Claude missing (a denying seam or no seam at all) holds the conflicting PR
// before admission: no `cenci run`, no capacity permit, no attempt, no repair
// SHA, and the reason is recorded.
func TestConflictRepairHoldsBeforeAdmissionWhenClaudeIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name string
		has  func(agent, workflow string) bool
	}{
		{"seam denies claude merge-repair", hasAllExcept([2]string{"claude", "merge-repair"})},
		{"no seam installed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(SetWorkflowCapability(tc.has))
			h := newCapHarness(t, 3)
			counting := &countingLedger{ledgerHandle: h.handle}
			capacityLedgerFn = func() ledgerHandle { return counting }
			withEnrollment(t, codexBaseEnrollment)
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
			s := conflictState("codex")

			terminal, delay, err := tick(&s)

			if err != nil || terminal || delay != 300*time.Second {
				t.Fatalf("tick terminal=%v delay=%v err=%v, want a non-terminal tick at the base interval", terminal, delay, err)
			}
			if runs := runOrder(calls); len(runs) != 0 {
				t.Fatalf("cenci run called while Claude is missing: %v", runs)
			}
			if counting.admits != 0 || len(h.entries()) != 0 || len(h.waits()) != 0 {
				t.Fatalf("capacity touched: admits=%d entries=%v waits=%v", counting.admits, h.entries(), h.waits())
			}
			if s.ConflictFixAttempts != 0 || s.ConflictRepairSHA != "" || s.ConflictNotifiedSHA != "" {
				t.Fatalf("hold changed the conflict episode: %+v", s)
			}
			if s.AutomergeReason != reasonMergeRepairClaudeMissing || s.AutomergeDecision != "held" || !strings.Contains(s.AutomergeDetail, mergeRepairRecovery) {
				t.Fatalf("hold = decision %q reason %q detail %q, want held %q naming the recovery", s.AutomergeDecision, s.AutomergeReason, s.AutomergeDetail, reasonMergeRepairClaudeMissing)
			}
			if s.Status != "needs-input" || s.HoldReason != "" {
				t.Fatalf("Status=%q HoldReason=%q, want needs-input with HoldReason left to launch target missing", s.Status, s.HoldReason)
			}
		})
	}
}

// The hold is rechecked every tick: the first tick with Claude present launches
// merge-repair with --agent claude --model opus and the reason is gone.
func TestConflictRepairHoldLiftsWhenClaudeReturns(t *testing.T) {
	withEnrollment(t, codexBaseEnrollment)
	withMergeRepairCapability(t, true)
	s := conflictState("codex")

	var held [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &held)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}
	if s.AutomergeReason != reasonMergeRepairClaudeMissing || len(runOrder(held)) != 0 {
		t.Fatalf("first tick: reason %q runs %v, want the hold and no launch", s.AutomergeReason, runOrder(held))
	}

	withMergeRepairCapability(t, false)
	var recovered [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &recovered)
	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}

	requireClaudeOpusRepair(t, recovered)
	if s.AutomergeReason == reasonMergeRepairClaudeMissing || s.ConflictFixAttempts != 1 || s.ConflictRepairSHA != "abc" || s.Status != "running" {
		t.Fatalf("after recovery: reason %q, state %+v", s.AutomergeReason, s)
	}
}

// A live repair window while Claude is missing: the existing "repair already
// dispatched" path wins, so there is no second writer and no hold record.
func TestConflictRepairLiveWriterWinsOverTheMissingClaudeHold(t *testing.T) {
	for _, window := range []string{"42-merge-repair", "42-ci-repair"} {
		t.Run(window, func(t *testing.T) {
			withMergeRepairCapability(t, true)
			h := newCapHarness(t, 3)
			counting := &countingLedger{ledgerHandle: h.handle}
			capacityLedgerFn = func() ledgerHandle { return counting }
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
			stubPanes(t, panesAlways(paneRowOf(window, false, "/repo/root")))
			s := conflictState("codex")

			if _, _, err := tick(&s); err != nil {
				t.Fatal(err)
			}

			if runs := runOrder(calls); len(runs) != 0 || counting.admits != 0 {
				t.Fatalf("a second writer was started beside %s: runs=%v admits=%d", window, runs, counting.admits)
			}
			if s.AutomergeReason == reasonMergeRepairClaudeMissing || s.ConflictRepairSHA != "abc" || s.ConflictFixAttempts != 0 || s.Status != "running" {
				t.Fatalf("live writer path not taken: reason %q state %+v", s.AutomergeReason, s)
			}
		})
	}
}

// The retry cap keeps priority over the capability check: at the cap the
// attention opens even with Claude missing, since the cap needs no merge-repair.
func TestConflictRepairRetryCapKeepsPriorityOverTheMissingClaudeHold(t *testing.T) {
	withMergeRepairCapability(t, true)
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[]`, `[]`, `[]`}, &calls)
	s := conflictState("codex")
	s.ConflictRepairSHA, s.ConflictFixAttempts = "abc", fixCap

	if _, _, err := tick(&s); err != nil {
		t.Fatal(err)
	}

	if n := countWorkflowLaunches(calls, "babysit-attention"); n != 1 || s.ConflictNotifiedSHA != "abc" {
		t.Fatalf("cap attention launches=%d notified=%q, want 1 and abc", n, s.ConflictNotifiedSHA)
	}
	if s.AutomergeReason == reasonMergeRepairClaudeMissing {
		t.Fatalf("the missing-Claude hold masked the retry cap")
	}
}
