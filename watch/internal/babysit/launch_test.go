package babysit

// Ticket #975: resolve and persist babysit's launch target at arm time, gate
// every launch() call on the recorded session actually existing, and wire
// the detached supervisor's stdout/stderr into a 0600 per-repo/PR append
// log. These tests pin the Test Strategy table's named behaviors; the
// production symbols they exercise beyond State.LaunchSession/LaunchDir and
// Options.Session/Dir (the currentTmuxSession/tmuxHasSession/startSupervisor
// seams) are declared in tmux.go/babysit.go as unimplemented stubs -- test
// infrastructure only, per the ticket's red phase -- so every test here is
// expected to fail on its behavioral assertions, not to fail to compile.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// expectedLogPath mirrors statePath's own hashing formula
// (crypto/sha256(repo)[:6] hex, joined with "-<pr>") but for the new
// per-repo/PR supervisor log file (auto-adopted answer #6): a self-contained
// helper so these tests do not depend on a not-yet-existing production
// logPath symbol.
func expectedLogPath(dir, repo, pr string) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".log")
}

// launchCallArgs returns the recorded command() call (as captured by
// withCommands' calls slice) that self-execs `cenci run <workflow> ...`,
// alongside whether one was found at all.
func launchCallArgs(calls [][]string, workflow string) ([]string, bool) {
	for _, c := range calls {
		if len(c) > 2 && c[1] == "run" && c[2] == workflow {
			return c, true
		}
	}
	return nil, false
}

// assertFlagValue asserts args carries flag immediately followed by want.
func assertFlagValue(t *testing.T, args []string, flag, want string) {
	t.Helper()
	for i, a := range args {
		if a == flag {
			if i+1 >= len(args) {
				t.Errorf("launch argv %v: %s has no following value", args, flag)
				return
			}
			if args[i+1] != want {
				t.Errorf("launch argv %v: %s = %q, want %q", args, flag, args[i+1], want)
			}
			return
		}
	}
	t.Errorf("launch argv %v: %s not found", args, flag)
}

// assertPinnedUnattendedOnce asserts args ends in `--unattended` (appended
// after any `--dir`, so argv-head assertions stay stable) and carries it
// exactly once (#1497).
func assertPinnedUnattendedOnce(t *testing.T, args []string) {
	t.Helper()
	if len(args) == 0 || args[len(args)-1] != "--unattended" {
		t.Errorf("launch argv %q: last argument is not --unattended", args)
	}
	n := 0
	for _, a := range args {
		if a == "--unattended" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("launch argv %q: carries --unattended %d times, want exactly once", args, n)
	}
}

// installHarmlessSelfExecShim overwrites os.Args[0] (restored via
// t.Cleanup) with a tiny script that exits immediately. Run's detach/arm
// branch still calls cmd.Start() directly against os.Args[0] today (the
// #975 startSupervisor seam these tests stub is not yet wired into Run --
// that is Phase 4's job), and under `go test` os.Args[0] is this very test
// binary -- spawning it unmodified would recursively re-run the whole
// suite. Mirrors internal/dispatch/chainfake_test.go's
// installFakeCenciProcess pattern for the identical os.Args[0]-self-exec
// hazard, scoped to this package's own arm-mode tests. Returns the shim
// path, for building the expected argv.
func installHarmlessSelfExecShim(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "harmless-exec")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := os.Args[0]
	os.Args[0] = path
	t.Cleanup(func() { os.Args[0] = orig })
	return path
}

// -- AC 2: arm-time resolution persisted before the first poll --------------

// TestArmResolvesAndPersistsLaunchTargetBeforeFirstTick extends
// TestRunWritesStateBeforeFirstTick's pattern (babysit_test.go:311): reads
// the state file from inside the stubbed first `gh pr view` call, and
// asserts LaunchSession/LaunchDir were resolved and persisted before tick
// ever ran -- not merely eventually, on some later save.
func TestArmResolvesAndPersistsLaunchTargetBeforeFirstTick(t *testing.T) {
	dir := t.TempDir()
	var atFirstTick *State
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-pane-session", nil }
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			s := load(statePath(dir, "o/r", "42"))
			atFirstTick = &s
			return "", "", errors.New("exit status 1")
		}
		return "", "", nil
	}
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute, Once: true}); err == nil {
		t.Fatal("Run: want the stubbed gh failure to surface")
	}
	if atFirstTick == nil {
		t.Fatal("the first tick never ran")
	}
	if atFirstTick.LaunchSession != "host-pane-session" {
		t.Errorf("state at first tick has LaunchSession %q, want %q", atFirstTick.LaunchSession, "host-pane-session")
	}
	if atFirstTick.LaunchDir != "/repo/root" {
		t.Errorf("state at first tick has LaunchDir %q, want %q", atFirstTick.LaunchDir, "/repo/root")
	}
}

// -- AC 3: every launch() call site passes the recorded target --------------

// TestLaunchPassesRecordedSessionAndDir drives tick() through every
// launch() call site (ci-repair, both babysit-attention sites, merge-repair,
// address-review) with a recorded LaunchSession/LaunchDir on State, and
// asserts the exact --session/--dir values reach the launched `cenci run`
// argv at every site. #1497: it also asserts every site's argv ends in a single
// --unattended, so no real call site can bypass launch()'s pin. The two
// babysit-attention rows share a workflow name and are told apart by their
// launch argument.
func TestLaunchPassesRecordedSessionAndDir(t *testing.T) {
	for _, tc := range []struct {
		name      string
		state     State
		responses []string
		workflow  string
		wantArg   string // checked only when non-empty
	}{
		{
			name: "ci-repair",
			state: State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LaunchSession: "work", LaunchDir: "/repo/root",
			},
			responses: []string{openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`},
			workflow:  "ci-repair",
		},
		{
			name: "babysit-attention",
			state: State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				FixAttempts:   fixCap,
				LaunchSession: "work", LaunchDir: "/repo/root",
			},
			responses: []string{openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`},
			workflow:  "babysit-attention",
			wantArg:   "42 CI retry cap reached",
		},
		{
			name: "merge-repair-cap-attention",
			state: State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LastHeadSHA: "abc", ConflictRepairSHA: "abc", ConflictFixAttempts: fixCap,
				LaunchSession: "work", LaunchDir: "/repo/root",
			},
			responses: []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`},
			workflow:  "babysit-attention",
			wantArg:   "42 merge repair retry cap reached",
		},
		{
			name: "babysit-review",
			state: State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LaunchSession: "work", LaunchDir: "/repo/root",
			},
			responses: []string{openPR(), `[]`, `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`, `[]`, unresolvedThreadFor(7)},
			workflow:  "babysit-review",
		},
		{
			name: "merge-repair-conflict",
			state: State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LastHeadSHA:   "abc",
				LaunchSession: "work", LaunchDir: "/repo/root",
			},
			responses: []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`},
			workflow:  "merge-repair",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			s := tc.state
			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}
			args, found := launchCallArgs(calls, tc.workflow)
			if !found {
				t.Fatalf("%s: no launch call recorded for workflow %q: %#v", tc.name, tc.workflow, calls)
			}
			assertFlagValue(t, args, "--session", "work")
			assertFlagValue(t, args, "--dir", "/repo/root")
			// #2124: every site passes the repository the supervisor was armed for.
			assertFlagValue(t, args, "--repo", "o/r")
			if arg, _ := launchArg(calls, tc.workflow); tc.wantArg != "" && arg != tc.wantArg {
				t.Errorf("launch argument = %q, want %q (the wrong attention site was driven)", arg, tc.wantArg)
			}
			assertPinnedUnattendedOnce(t, args)
		})
	}
}

// -- AC 4: a missing/absent recorded session fails loudly --------------------

// TestLaunchFailsWhenRecordedSessionGone covers the probe-false branch: the
// recorded session no longer exists at launch time. The launch must fail
// with an error naming that session, issue zero `cenci run` calls, and
// persist AutomergeReason == reasonWorkflowLaunchFailed through the
// existing recordUpstreamReadFailure retry path.
func TestLaunchFailsWhenRecordedSessionGone(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, []string{openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(socket, session string) (bool, error) { return false, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		// FixAttempts stays below fixCap, so this drives the ci-repair call
		// site rather than the babysit-attention one -- a cleaner target for
		// the content-specific error-text assertion below.
		LaunchSession: "gone-session", LaunchDir: "/repo/dir",
	}
	_, _, err := tick(&s)
	if err == nil {
		t.Fatal("tick: err = nil, want the missing recorded session to fail the launch")
	}
	if !strings.Contains(err.Error(), "gone-session") {
		t.Fatalf("tick err = %q, want it to name the recorded session %q", err.Error(), "gone-session")
	}
	for _, c := range calls {
		if len(c) > 1 && c[1] == "run" {
			t.Fatalf("no cenci run call must be made when the recorded session is gone: %#v", calls)
		}
	}
	if s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
	}
}

// TestLaunchFailsForConflictWhenRecordedSessionGone is #995's conflict-path
// analogue of TestLaunchFailsWhenRecordedSessionGone: a DIRTY PR whose
// recorded tmux session no longer exists must fail the merge-repair
// launch loudly, issue zero `cenci run` calls, leave ConflictRepairSHA
// unset (so the next tick retries), and persist
// AutomergeReason == reasonWorkflowLaunchFailed through the existing
// recordUpstreamReadFailure retry path.
func TestLaunchFailsForConflictWhenRecordedSessionGone(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`}, &calls)
	originalTmuxHasSession := tmuxHasSession
	tmuxHasSession = func(socket, session string) (bool, error) { return false, nil }
	t.Cleanup(func() { tmuxHasSession = originalTmuxHasSession })

	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LastHeadSHA:   "abc",
		LaunchSession: "gone-session", LaunchDir: "/repo/dir",
	}
	_, _, err := tick(&s)
	if err == nil {
		t.Fatal("tick: err = nil, want the missing recorded session to fail the conflict-path launch")
	}
	if !strings.Contains(err.Error(), "gone-session") {
		t.Fatalf("tick err = %q, want it to name the recorded session %q", err.Error(), "gone-session")
	}
	for _, c := range calls {
		if len(c) > 1 && c[1] == "run" {
			t.Fatalf("no cenci run call must be made when the recorded session is gone: %#v", calls)
		}
	}
	if s.AutomergeReason != reasonWorkflowLaunchFailed {
		t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
	}
	if s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0 {
		t.Fatalf("a failed launch consumed repair state: %+v", s)
	}
}

// -- #1682: holds instead of launches ----------------------------------------

// coreState is a supervisor armed on Herdr Core.
func coreState() State {
	return State{
		PR: "42", Repo: "o/r", Agent: "codex", Status: "running", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LaunchBackend: refinerun.BackendHerdr, LaunchEndpoint: "/run/core.sock", LaunchDir: "/repo/root",
	}
}

// requireNoRun fails when any `cenci run` was issued.
func requireNoRun(t *testing.T, calls [][]string) {
	t.Helper()
	for _, c := range calls {
		if len(c) > 1 && c[1] == "run" {
			t.Errorf("a held supervisor ran %q", c)
		}
	}
}

// coreSites are the six launch sites of a supervisor, three branch writers and
// three attention notices.
type coreSite struct {
	name, workflow string
	edit           func(*State)
	responses      []string
}

func coreSites() []coreSite {
	green, failing, conflicting := greenResponses(), failingResponses(), conflictingResponses()
	return []coreSite{
		{"ci repair", "ci-repair", func(*State) {}, failing},
		{"merge repair", "merge-repair", func(*State) {}, conflicting},
		{"review", "babysit-review", func(*State) {},
			[]string{openPR(), `[]`, `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`, `[]`, unresolvedThreadFor(7)}},
		{"ci cap attention", "babysit-attention", func(s *State) { s.FixAttempts = fixCap }, failing},
		{"merge repair cap attention", "babysit-attention", func(s *State) { s.ConflictRepairSHA, s.ConflictFixAttempts = "abc", fixCap }, conflicting},
		{"branch update attention", "babysit-attention", func(s *State) {
			s.BranchUpdate = &branchUpdate{Outcome: branchUpdateUnsupported, Reason: unsupportedMergeQueue}
		}, green},
	}
}

// noticeUnsent reports that no held notice or review key was marked as sent.
func noticeUnsent(s State) bool {
	return !s.CICapNotified && s.ConflictNotifiedSHA == "" && len(s.LaunchedKeys) == 0 && (s.BranchUpdate == nil || !s.BranchUpdate.Notified)
}

// P181: with no recorded endpoint all six launch sites start nothing, spend no
// attempt and mark no notice as sent, and the rest of the tick still happens.
func TestCoreArmedSupervisorWithNoEndpointHoldsEveryWorkerLaunch(t *testing.T) {
	for _, tc := range coreSites() {
		t.Run(tc.name, func(t *testing.T) {
			h := newCapHarness(t, 3)
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			reads := stubPanes(t, panesAlways(noWorkerInventory))
			tmuxHasSession = func(string, string) (bool, error) {
				t.Error("a Core target was probed on tmux")
				return false, nil
			}
			previousRun := runCenci
			runCenci = func([]string, string, ...string) (string, string, error) {
				t.Error("a supervisor with no endpoint ran cenci run")
				return "", "", errCenciNotStarted
			}
			t.Cleanup(func() { runCenci = previousRun })
			s := coreState()
			s.LaunchEndpoint = ""
			tc.edit(&s)
			before := s

			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}

			requireNoRun(t, calls)
			if s.CurrentDelaySeconds != s.IntervalSeconds && tc.name == "ci repair" {
				t.Errorf("delay = %d, want the base interval", s.CurrentDelaySeconds)
			}
			if s.FixAttempts != before.FixAttempts || s.ConflictFixAttempts != before.ConflictFixAttempts {
				t.Errorf("attempts = %d/%d, want none spent", s.FixAttempts, s.ConflictFixAttempts)
			}
			if len(h.entries()) != 0 || len(h.waits()) != 0 {
				t.Errorf("ledger = %+v waits %+v, want nothing", h.entries(), h.waits())
			}
			if !slices.ContainsFunc(calls, func(c []string) bool { return strings.Contains(strings.Join(c, " "), "pulls/42/comments") }) {
				t.Errorf("review feedback was not read: %q", calls)
			}
			if s.AutomergeDecision == "" {
				t.Error("no automerge decision recorded")
			}
			if s.HoldReason != noCoreEndpointReason("42") || s.Status != "needs-input" {
				t.Errorf("hold = %q status %q, want the no-endpoint hold and needs-input", s.HoldReason, s.Status)
			}
			if !strings.Contains(s.HoldReason, "cenci babysit reset 42 --backend herdr") || s.ClearCommand != "cenci babysit reset 42 --backend herdr" {
				t.Errorf("hold = %q clear %q, want the --backend herdr reset", s.HoldReason, s.ClearCommand)
			}
			if !strings.Contains(s.HoldDetail, tc.workflow) || strings.Contains(s.HoldDetail, "/") {
				t.Errorf("HoldDetail = %q, want a path-free detail naming %s", s.HoldDetail, tc.workflow)
			}
			if !noticeUnsent(s) {
				t.Errorf("a held notice or key was marked as sent: %+v", s)
			}
			// A used-up CI budget is recorded even though its notice is held, so a
			// restart does not take the notice for sent.
			if s.CIRepairPaused != (tc.name == "ci cap attention") {
				t.Errorf("CIRepairPaused = %v", s.CIRepairPaused)
			}
			if len(*reads) != 0 {
				t.Errorf("pane inventory reads = %v, want none", *reads)
			}
		})
	}
}

// #2125: with an endpoint each attention site on Core opens one session for its
// hold, marks the notice sent and shows the cap or branch-update reason.
func TestCoreArmedAttentionSitesOpenOneSession(t *testing.T) {
	want := map[string]struct{ reason, arg string }{
		"ci cap attention":           {reasonCIRetryCap, "42 CI retry cap reached"},
		"merge repair cap attention": {reasonMergeRepairRetryCap, "42 merge repair retry cap reached"},
		"branch update attention":    {"input needed: branch update unsupported", "42 input needed: branch update unsupported (merge queue)"},
	}
	for _, tc := range coreSites() {
		if tc.workflow != "babysit-attention" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreSupervisor(t)
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			runs := stubCoreRun(t, h, answerLaunched)
			s := coreState()
			tc.edit(&s)

			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}

			requireNoRun(t, calls) // no tmux-path `cenci run`
			if len(*runs) != 1 || (*runs)[0].args[1] != "babysit-attention" || (*runs)[0].args[2] != want[tc.name].arg {
				t.Fatalf("cenci run = %+v, want one babysit-attention with %q", *runs, want[tc.name].arg)
			}
			if len(h.entries()) != 0 || noticeUnsent(s) {
				t.Errorf("entries %+v state %+v, want the notice sent with no slot", h.entries(), s)
			}
			if s.HoldReason != "" || s.Status != "needs-input" || !strings.HasPrefix(s.WaitReason, want[tc.name].reason) {
				t.Errorf("hold %q status %q wait %q, want needs-input with %q", s.HoldReason, s.Status, s.WaitReason, want[tc.name].reason)
			}
			if s.ClearCommand != "cenci babysit reset 42" {
				t.Errorf("ClearCommand = %q, want the reset", s.ClearCommand)
			}
		})
	}
}

// A tmux target keeps launching on tmux with --session and makes no Core entry.
func TestTmuxTargetStillLaunchesOnTmuxWithNoCoreEntry(t *testing.T) {
	h := newCapHarness(t, 3)
	var calls [][]string
	withCommands(t, failingResponses(), &calls)
	s := coreState()
	s.LaunchBackend, s.LaunchEndpoint, s.LaunchSession = refinerun.BackendTmux, "", "work"

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}

	argv, found := launchCallArgs(calls, "ci-repair")
	if !found {
		t.Fatalf("no ci-repair launch: %q", calls)
	}
	assertFlagValue(t, argv, "--session", "work")
	if slices.Contains(argv, "--reservation") || slices.ContainsFunc(h.entries(), capacity.Entry.Core) {
		t.Errorf("argv %q entries %+v, want no Core reservation", argv, h.entries())
	}
}

// P71: a state with no usable target launches nothing and names the reset.
func TestSupervisorWithNoRecordedTargetHoldsNamingTheReset(t *testing.T) {
	for name, edit := range map[string]func(*State){
		"neither session nor backend": func(*State) {},
		"unknown backend":             func(s *State) { s.LaunchBackend, s.LaunchSession = "screen", "work" },
	} {
		t.Run(name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapFailing, `[]`, `[]`}, &calls)
			s := State{PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900}
			edit(&s)

			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}

			requireNoRun(t, calls)
			if !strings.Contains(s.HoldReason, "cenci babysit reset 42 --backend herdr") || s.Status != "needs-input" {
				t.Errorf("hold = %q status %q, want one naming the reset command", s.HoldReason, s.Status)
			}
			if s.ClearCommand != "cenci babysit reset 42 --backend herdr" {
				t.Errorf("ClearCommand = %q, want the command the hold reason names", s.ClearCommand)
			}
		})
	}
}

// A hold left by an earlier target is cleared by the first tick of the new one,
// and a capacity wait inherited from a tmux arm is dropped.
func TestTargetChangeClearsTheEarlierHoldAndCapacityWait(t *testing.T) {
	green := []string{openPR(), ciCapGreen, `[]`, `[]`}
	for _, tc := range []struct {
		name      string
		state     func() State
		responses []string
		wantHold  string
	}{
		{"missing tmux target, re-armed on Core", func() State {
			s := coreState()
			s.HoldReason, s.TargetGoneTicks, s.Status = reasonLaunchTargetMissing, targetGoneCap, "needs-input"
			return s
		}, green, ""},
		{"Core hold, moved back to tmux", func() State {
			s := coreState()
			s.LaunchBackend, s.LaunchSession = refinerun.BackendTmux, "work"
			s.HoldReason, s.Status = reasonCoreOutage, "needs-input"
			return s
		}, green, ""},
		{"inherited capacity wait", func() State {
			s := coreState()
			s.LaunchEndpoint = ""
			s.CapacityWait = &capacityWait{Reason: capacity.ReasonMachineCap}
			return s
		}, []string{openPR(), ciCapFailing, `[]`, `[]`}, noCoreEndpointReason("42")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCapHarness(t, 3)
			if err := h.ledger.Wait(capacity.WaitRequest{Kind: capacity.KindCIRepair, Repo: "o/r", Ticket: 42, Reason: capacity.ReasonMachineCap, Interval: time.Hour}); err != nil {
				t.Fatal(err)
			}
			var calls [][]string
			withCommands(t, tc.responses, &calls)
			s := tc.state()
			hadWait := s.CapacityWait != nil

			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}

			if s.HoldReason != tc.wantHold {
				t.Errorf("HoldReason = %q, want %q", s.HoldReason, tc.wantHold)
			}
			if tc.wantHold == "" && s.Status != "running" {
				t.Errorf("status = %q, want running", s.Status)
			}
			if hadWait && (s.CapacityWait != nil || len(h.waits()) != 0) {
				t.Errorf("wait = %+v ledger %+v, want it dropped", s.CapacityWait, h.waits())
			}
		})
	}
}

// After a move from tmux to Core no pane is read, so a repair entry left in the
// ledger, or a ledger that cannot be read, counts as a live worker.
func TestCoreArmedAutomergeHoldsWhileTheLedgerMayHaveARepairWorker(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seed     func(h *capHarness)
		wantHold bool
	}{
		{"repair entry left by the tmux arm", func(h *capHarness) {
			p := h.permit(&State{PR: "42", Repo: "o/r", LaunchDir: "/repo/root"}, "ci-repair")
			if err := h.ledger.Confirm(*p, capacity.Confirmation{Window: "42-ci-repair", Dir: "/repo/root"}); err != nil {
				h.t.Fatal(err)
			}
			h.addWindow("", "42-ci-repair", "/repo/root", false)
		}, true},
		{"unreadable ledger", func(h *capHarness) {
			if err := os.WriteFile(filepath.Join(h.dir, "ledger.json"), []byte("{"), 0o600); err != nil {
				h.t.Fatal(err)
			}
		}, true},
		{"no entry", func(*capHarness) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			h := newCapHarness(t, 3)
			tc.seed(h)
			script := append(automergeFirstPassScript(), automergeGreenRecheckScript()...)
			script = append(script,
				scriptedCall{out: "Merged pull request #42 (o/r)"},
				scriptedCall{out: strings.Replace(automergeEligiblePR(), `"state":"OPEN"`, `"state":"MERGED"`, 1)},
				scriptedCall{out: "https://example/pr/42#issuecomment-1"},
			)
			var calls [][]string
			withScriptedCommands(t, script, &calls)
			s := targetGoneSeed()
			s.Agent, s.LaunchSession, s.LaunchSocket, s.LaunchBackend = "codex", "", "", refinerun.BackendHerdr

			if _, _, err := tick(&s); err != nil {
				t.Fatalf("tick: %v", err)
			}

			if held := s.AutomergeReason == reasonRepairWorkerLive; held != tc.wantHold {
				t.Errorf("decision = %q (%q), want worker-live hold %v", s.AutomergeDecision, s.AutomergeReason, tc.wantHold)
			}
			if n := mergeCallCount(calls); (n == 0) != tc.wantHold {
				t.Errorf("gh pr merge calls = %d, want hold %v", n, tc.wantHold)
			}
		})
	}
}

// The same ledger rule keeps an outstanding review launch live, so its head
// check waits until the entry is freed.
func TestCoreArmedReviewHeadCheckWaitsForTheLedgerEntry(t *testing.T) {
	h := newCapHarness(t, 3)
	p := h.permit(&State{PR: "42", Repo: "o/r", LaunchDir: "/repo/root"}, "babysit-review")
	if err := h.ledger.Confirm(*p, capacity.Confirmation{Window: "42-babysit-review", Dir: "/repo/root"}); err != nil {
		t.Fatal(err)
	}
	h.addWindow("", "42-babysit-review", "/repo/root", false)
	s := coreState()
	s.ReviewLaunch = &reviewLaunchRecord{Nonce: "n", Keys: []string{"comment:5"}, HeadSHA: "old"}
	var calls [][]string
	withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.ReviewLaunch == nil || s.ReviewLaunch.HeadChecked || s.HeadMoveHold != nil {
		t.Fatalf("launch = %+v hold %+v, want the check still owed while the entry is held", s.ReviewLaunch, s.HeadMoveHold)
	}

	h.removeWindow("", "42-babysit-review")
	withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if s.HeadMoveHold == nil {
		t.Error("the head check did not run once the entry was freed")
	}
}

// -- #1682: the arm rule -----------------------------------------------------

// stubCurrentSession makes the arm's tmux lookup answer session, or fail when it
// is "".
func stubCurrentSession(t *testing.T, session string) {
	t.Helper()
	original := currentTmuxSession
	currentTmuxSession = func() (string, error) {
		if session == "" {
			return "", errors.New("tmux gave no answer")
		}
		return session, nil
	}
	t.Cleanup(func() { currentTmuxSession = original })
}

func TestResolveLaunchTargetArmRule(t *testing.T) {
	const core, sock = "/run/core.sock", "/tmp/tmux-1000/default"
	herdrTarget := launchTarget{backend: refinerun.BackendHerdr, endpoint: core, dir: "/d"}
	tmuxTarget := func(session, socket string) launchTarget {
		return launchTarget{backend: refinerun.BackendTmux, session: session, socket: socket, dir: "/d"}
	}
	for _, tc := range []struct {
		name                string
		o                   Options
		pane, tmuxPane, hc  string
		want                launchTarget
		wantErr, wantStderr string
	}{
		{name: "no tmux", hc: core, want: herdrTarget},
		{name: "a tmux pane", pane: "host", tmuxPane: "%1", hc: core, want: tmuxTarget("host", sock)},
		{name: "session flag", o: Options{Session: "s"}, hc: core, want: tmuxTarget("s", "")},
		{name: "socket flag from a pane", o: Options{TmuxSocket: "/s/x"}, pane: "host", hc: core, want: tmuxTarget("host", "/s/x")},
		{name: "backend herdr from a pane", o: Options{Backend: refinerun.BackendHerdr}, pane: "host", tmuxPane: "%1", hc: core, want: herdrTarget},
		{name: "recorded endpoint", o: Options{CoreEndpoint: core}, hc: "/run/other.sock", want: herdrTarget},
		{name: "silent tmux", tmuxPane: "%1", hc: core, want: herdrTarget, wantStderr: "TMUX_PANE"},
		{name: "unresolved endpoint", hc: "relative.sock", want: launchTarget{backend: refinerun.BackendHerdr, dir: "/d"}, wantStderr: "endpoint"},
		{name: "socket flag with no session", o: Options{TmuxSocket: "/s/x"}, wantErr: "--session"},
		{name: "backend tmux with no session", o: Options{Backend: refinerun.BackendTmux}, wantErr: "--session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubCurrentSession(t, tc.pane)
			t.Setenv("TMUX_PANE", tc.tmuxPane)
			t.Setenv("TMUX", sock+",1,0")
			t.Setenv("HC_SOCKET", tc.hc)
			o := tc.o
			o.Dir = "/d"

			stderr := captureStderr(t)
			got, err := resolveLaunchTarget(o)
			warned := stderr()

			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "tmux gave no answer") {
					t.Fatalf("err = %v, want one naming %s and the tmux cause", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("target = %+v, %v; want %+v", got, err, tc.want)
			}
			if (tc.wantStderr == "") != (warned == "") || !strings.Contains(warned, tc.wantStderr) {
				t.Errorf("stderr = %q, want %q", warned, tc.wantStderr)
			}
		})
	}
}

// The arm writes the target before the child starts and passes only the backend;
// a refusal writes nothing.
func TestArmRecordsTheTargetAndPassesTheBackend(t *testing.T) {
	e := newArmEnv(t)
	stubCurrentSession(t, "")
	t.Setenv("TMUX_PANE", "%1")
	t.Setenv("HC_SOCKET", "relative.sock")
	var argv []string
	startSupervisor = func(cmd *exec.Cmd) error { argv = cmd.Args; return nil }
	awaitConfirmation = confirmingAwait
	path := statePath(e.dir, "o/r", "42")

	stderr := captureStderr(t)
	refused := Run(Options{PR: "42", Agent: "claude", StateDir: e.dir, Interval: time.Minute, TmuxSocket: "/s/x"})
	_ = stderr()
	if refused == nil || !strings.Contains(refused.Error(), "--session") {
		t.Fatalf("Run (socket, no session) = %v, want a refusal naming --session", refused)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || argv != nil {
		t.Fatalf("a refused arm wrote state (%v) or started %q", err, argv)
	}

	done := captureStdout(t)
	stderr = captureStderr(t)
	err := Run(Options{PR: "42", Agent: "claude", StateDir: e.dir, Interval: time.Minute})
	_, _ = done(), stderr()

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	s := mustReadState(t, path)
	if s.LaunchBackend != refinerun.BackendHerdr || s.LaunchEndpoint != "" || s.LaunchSession != "" || s.LaunchDir != "/repo/root" {
		t.Errorf("state = %+v, want Core with no endpoint in /repo/root", s)
	}
	assertFlagValue(t, argv, "--backend", refinerun.BackendHerdr)
	assertFlagValue(t, argv, "--dir", "/repo/root")
	if slices.Contains(argv, "--session") {
		t.Errorf("argv = %q, want no --session", argv)
	}
}

// A re-arm that moves a tmux target to Core says so and how to move back.
func TestCoreArmOverATmuxTargetNamesTheWayBack(t *testing.T) {
	core := launchTarget{backend: refinerun.BackendHerdr, dir: "/d"}
	for _, tc := range []struct {
		name, status string
		target       launchTarget
		want         bool
	}{
		{"running tmux supervisor", "running", core, true},
		{"fresh arm", "", core, false},
		{"stopped state", "stopped", core, false},
		{"tmux re-arm", "running", launchTarget{backend: refinerun.BackendTmux, session: "work", dir: "/d"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGh(t, "", errors.New("exit status 1"))
			path := statePath(t.TempDir(), "owner/repo", "7")
			if tc.status != "" {
				writeStateFile(t, path, State{PR: "7", Repo: "owner/repo", Status: tc.status, LaunchSession: "work", LaunchSocket: "/s"})
			}
			stderr := captureStderr(t)
			_, _, err := writeArmingState(Options{PR: "7", Agent: "claude"}, "owner/repo", path, tc.target)
			warned := stderr()
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(warned, `session "work"`) && strings.Contains(warned, "cenci babysit reset 7 --session <name> --tmux-socket <path>")
			if got != tc.want {
				t.Errorf("stderr = %q, want the way back named: %v", warned, tc.want)
			}
		})
	}
}

// -- AC 5: supervisor log wiring + AC 2's flags on the detached child -------

// TestArmDetachWiresSupervisorLogAndLaunchFlags covers the detached
// supervisor spawn: the startSupervisor seam must capture a *exec.Cmd whose
// Stdout/Stderr are both the per-repo/PR log file, whose env carries
// CENCI_BABYSIT_SUPERVISOR=1, whose SysProcAttr detaches (Setsid), and whose
// argv carries the resolved --session/--dir.
func TestArmDetachWiresSupervisorLogAndLaunchFlags(t *testing.T) {
	installHarmlessSelfExecShim(t)
	dir := t.TempDir()
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	// #1094 isolation fix (watch/docs/test-isolation.md #202): CENCI_SANDBOX=1
	// is ambient in this dev container, and #1094 adds a CENCI_SANDBOX=1
	// forward branch to Run that would otherwise silently divert this
	// non-Once arming path into the container-forward path instead of the
	// detached-supervisor path this test actually exercises.
	t.Setenv("CENCI_SANDBOX", "")

	var captured *exec.Cmd
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		captured = cmd
		return nil
	}
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	t.Cleanup(func() {
		startSupervisor = originalStartSupervisor
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm): %v", err)
	}

	if captured == nil {
		t.Fatal("startSupervisor was never invoked; want the arming path to hand off the supervisor child through the seam")
	}
	wantLog := expectedLogPath(dir, "o/r", "42")
	stdout, ok := captured.Stdout.(*os.File)
	if !ok || stdout.Name() != wantLog {
		t.Errorf("captured.Stdout = %#v, want an *os.File for %q", captured.Stdout, wantLog)
	}
	stderr, ok := captured.Stderr.(*os.File)
	if !ok || stderr.Name() != wantLog {
		t.Errorf("captured.Stderr = %#v, want an *os.File for %q", captured.Stderr, wantLog)
	}
	foundEnv := false
	for _, e := range captured.Env {
		if e == "CENCI_BABYSIT_SUPERVISOR=1" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Errorf("captured.Env = %v, want CENCI_BABYSIT_SUPERVISOR=1", captured.Env)
	}
	if captured.SysProcAttr == nil || !captured.SysProcAttr.Setsid {
		t.Errorf("captured.SysProcAttr = %#v, want Setsid true", captured.SysProcAttr)
	}
	assertFlagValue(t, captured.Args, "--session", "host-session")
	assertFlagValue(t, captured.Args, "--dir", "/repo/root")
}

// TestSupervisorLogFileIs0600Append covers AC 5's file-mode/append
// contract: the log file must end up mode 0600 even when it pre-existed at
// a looser mode, and a second arm must append rather than truncate.
func TestSupervisorLogFileIs0600Append(t *testing.T) {
	installHarmlessSelfExecShim(t)
	dir := t.TempDir()
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	// #1094 isolation fix (watch/docs/test-isolation.md #202): see the
	// identical comment in TestArmDetachWiresSupervisorLogAndLaunchFlags.
	t.Setenv("CENCI_SANDBOX", "")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	wantLog := expectedLogPath(dir, "o/r", "42")
	if err := os.WriteFile(wantLog, []byte("pre-existing\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var captured []*exec.Cmd
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		captured = append(captured, cmd)
		if f, ok := cmd.Stdout.(*os.File); ok {
			_, _ = f.WriteString("run-output\n")
		}
		return nil
	}
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	t.Cleanup(func() {
		startSupervisor = originalStartSupervisor
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm 1): %v", err)
	}
	// The first arm's supervisor now owns the PR; stop it so arm 2 is a fresh arm
	// rather than a duplicate of a live owner (#1739).
	if err := openSupervision(dir).stop("o/r", "42", 1, nil); err != nil {
		t.Fatalf("stop the first arm's record: %v", err)
	}
	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm 2): %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("startSupervisor invocations = %d, want 2", len(captured))
	}

	info, err := os.Stat(wantLog)
	if err != nil {
		t.Fatalf("stat log file: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("log file mode = %o, want 0600 even though it pre-existed at 0644", info.Mode().Perm())
	}
	got, err := os.ReadFile(wantLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "pre-existing") {
		t.Fatalf("log file content = %q, want the pre-existing content preserved (append, not truncate)", got)
	}
	if !strings.Contains(string(got), "run-output") {
		t.Fatalf("log file content = %q, want the new supervisor output appended", got)
	}
}

// -- AC 6: outside-tmux arming still succeeds and records Herdr Core -------

// TestArmOutsideTmuxRecordsHerdrCore covers AC 6 through the --once/foreground
// path (#1682): outside tmux the arm succeeds with no warning and persists a
// Core target with no tmux session.
func TestArmOutsideTmuxRecordsHerdrCore(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_SOCKET", "/run/core.sock")
	dir := t.TempDir()
	var atFirstTick *State
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			s := load(statePath(dir, "o/r", "42"))
			atFirstTick = &s
			return "", "", errors.New("exit status 1")
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "", errors.New("TMUX_PANE is not set; not running inside a tmux pane") }
	t.Cleanup(func() {
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
	})

	stderr := captureStderr(t)
	runErr := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute, Once: true})
	warning := stderr()

	if runErr == nil {
		t.Fatal("Run: want the stubbed gh failure to surface")
	}
	if atFirstTick == nil {
		t.Fatal("the first tick never ran")
	}
	if atFirstTick.LaunchSession != "" || atFirstTick.LaunchBackend != refinerun.BackendHerdr || atFirstTick.LaunchEndpoint != "/run/core.sock" {
		t.Errorf("target = %q %q %q, want Herdr Core with no session", atFirstTick.LaunchBackend, atFirstTick.LaunchSession, atFirstTick.LaunchEndpoint)
	}
	if strings.Contains(warning, "tmux") {
		t.Errorf("stderr = %q, want no tmux warning outside tmux", warning)
	}
}

// -- AC 7: inside-tmux supervision is otherwise unchanged --------------------

// TestArmInsideTmuxSupervisionOtherwiseUnchanged asserts the pre-#975
// detached-spawn invariants (argv shape, env base, Setsid, Stdin) still
// hold exactly, with only the two new --session/--dir flags appended --
// "the only differences are the persisted launch target and the log file"
// (ticket Decision).
func TestArmInsideTmuxSupervisionOtherwiseUnchanged(t *testing.T) {
	shimPath := installHarmlessSelfExecShim(t)
	dir := t.TempDir()
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	// #1094 isolation fix (watch/docs/test-isolation.md #202): see the
	// identical comment in TestArmDetachWiresSupervisorLogAndLaunchFlags.
	t.Setenv("CENCI_SANDBOX", "")
	// #1431: a session resolved from the arming pane records that pane's server
	// from $TMUX; this test pins the argv of an arm with no known server, so
	// the ambient value must not leak in.
	t.Setenv("TMUX", "")

	var captured *exec.Cmd
	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		captured = cmd
		return nil
	}
	originalCommand := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	originalCurrentTmuxSession := currentTmuxSession
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	t.Cleanup(func() {
		startSupervisor = originalStartSupervisor
		command = originalCommand
		execGh = originalExecGh
		currentTmuxSession = originalCurrentTmuxSession
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm): %v", err)
	}
	if captured == nil {
		t.Fatal("startSupervisor was never invoked")
	}

	wantArgs := []string{
		shimPath, "babysit", "42", "--agent", "claude", "--interval", "1m0s", "--state-dir", dir,
		"--backend", "tmux", "--session", "host-session", "--dir", "/repo/root",
	}
	if !reflect.DeepEqual(captured.Args, wantArgs) {
		t.Errorf("captured.Args = %v, want %v", captured.Args, wantArgs)
	}
	if captured.Stdin != nil {
		t.Errorf("captured.Stdin = %v, want nil", captured.Stdin)
	}
	if captured.SysProcAttr == nil || !captured.SysProcAttr.Setsid {
		t.Errorf("captured.SysProcAttr = %#v, want Setsid true", captured.SysProcAttr)
	}
	foundEnv := false
	for _, e := range captured.Env {
		if e == "CENCI_BABYSIT_SUPERVISOR=1" {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Errorf("captured.Env = %v, want CENCI_BABYSIT_SUPERVISOR=1", captured.Env)
	}
	if len(captured.Env) < 2 {
		t.Errorf("captured.Env = %v, want the inherited os.Environ() base plus CENCI_BABYSIT_SUPERVISOR=1", captured.Env)
	}
}

// -- #1237: a refused launch leaves the repair bookkeeping untouched ---------

// repairFields are the five State fields #1237 AC 2 pins: counters advance
// only after a successful launch, so a refused `cenci run` must leave every
// one of them exactly as it was.
type repairFields struct {
	FixAttempts     int
	RepairPending   bool
	LastRepairedSHA string
	PendingKeys     []string
	LaunchedKeys    []string
}

func repairFieldsOf(s State) repairFields {
	return repairFields{
		FixAttempts:     s.FixAttempts,
		RepairPending:   s.RepairPending,
		LastRepairedSHA: s.LastRepairedSHA,
		PendingKeys:     slices.Clone(s.PendingKeys),
		LaunchedKeys:    slices.Clone(s.LaunchedKeys),
	}
}

// TestLaunchRefusalLeavesRepairStateUnchanged drives the ci-repair launch site
// (the one site where all five fields are untouched until launch() returns; the
// address-review site adds to PendingKeys before launching by design, #885)
// with a `cenci run` that refuses with each pre-spawn refusal class. The
// babysit package only ever sees the run subprocess's exit error and output, so
// each class is represented by the text `cenci run` prints for its sentinel
// (internal/run's ErrAgentDisabled, ErrMissingTemplate, ErrAdapterUnavailable;
// the run package imports this one, so the sentinels cannot be imported here).
// ErrMissingTemplate cannot be produced through the cenci binary, because
// `cenci babysit` rejects unknown agents at parse and file config cannot remove
// a built-in template, so this table is where its invariance is pinned.
// The success row is the control: the same fields DO advance when the launch
// succeeds, so the unchanged assertions cannot pass vacuously.
func TestLaunchRefusalLeavesRepairStateUnchanged(t *testing.T) {
	const staleSHA = "old-sha"
	for _, tc := range []struct {
		name string
		// runOutput is the `cenci run` output; empty means the launch succeeds.
		runOutput string
		// wantErr is the marker the refusal text must surface in tick's error.
		wantErr string
	}{
		{
			name:      "agent disabled",
			runOutput: "cenci run: agent disabled: OpenCode is temporarily disabled",
			wantErr:   "agent disabled",
		},
		{
			name:      "missing template",
			runOutput: `cenci run: missing launch template: no workflow "ci-repair" for agent "codex"`,
			wantErr:   "missing launch template",
		},
		{
			name:      "adapter unavailable",
			runOutput: `cenci run: codex adapter unavailable: cenci@cenci is disabled in Codex (workflow "ci-repair"); install or repair it with ` + "`codex plugin add cenci@cenci`",
			wantErr:   "codex adapter unavailable",
		},
		{
			name: "launch succeeds (control)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Automerge on for the refusal rows so the failure is recorded as
			// reasonWorkflowLaunchFailed; off for the control, so its tick does
			// not spend extra scripted gh calls on the automerge chain.
			withFleetAutomergeEnabled(t, tc.runOutput != "")
			var calls [][]string
			withCommands(t, []string{openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
			command = func(name string, args ...string) ([]byte, error) {
				calls = append(calls, append([]string{name}, args...))
				if tc.runOutput != "" {
					return []byte(tc.runOutput), errors.New("exit status 1")
				}
				return nil, nil
			}

			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LaunchSession: "work", LaunchDir: "/repo/root",
				FixAttempts: 1, RepairPending: true, LastRepairedSHA: staleSHA,
			}
			if tc.runOutput != "" {
				// Feedback bookkeeping is only meaningful to preserve on the
				// refusal rows; the control tick would otherwise reconcile it
				// against GitHub, which this scripted gh does not serve.
				s.PendingKeys = []string{"comment:5", "comment:6"}
				s.LaunchedKeys = []string{"comment:5"}
			}
			before := repairFieldsOf(s)

			_, _, err := tick(&s)

			args, found := launchCallArgs(calls, "ci-repair")
			if !found {
				t.Fatalf("no ci-repair launch was attempted: %#v", calls)
			}
			assertFlagValue(t, args, "--agent", "codex")
			after := repairFieldsOf(s)

			if tc.runOutput == "" {
				if err != nil {
					t.Fatalf("tick: %v", err)
				}
				// The control tick reconciles an empty feedback set, which may
				// turn nil key slices into empty ones; only emptiness matters.
				if after.FixAttempts != 2 || !after.RepairPending || after.LastRepairedSHA != "abc" ||
					len(after.PendingKeys) != 0 || len(after.LaunchedKeys) != 0 {
					t.Fatalf("a successful launch must advance the counters to {2 true abc [] []}, got %+v", after)
				}
				return
			}

			if err == nil {
				t.Fatal("tick: err = nil, want the refused launch to fail the tick")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("tick err = %q, want it to carry the refusal %q", err.Error(), tc.wantErr)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused launch changed repair state:\n got %+v\nwant %+v", after, before)
			}
			if s.AutomergeReason != reasonWorkflowLaunchFailed {
				t.Fatalf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
			}
		})
	}
}

// #1455 AC1/AC2: the ci-repair launch argument starts with the PR number, so
// `cenci run` names the window `42-ci-repair`; the prose after it is today's
// diagnostic text byte-for-byte, whatever the branch and check names hold.
func TestLaunchCIRepairArgumentIsNumericFirst(t *testing.T) {
	const branch = "fix/closes-7 it's $HOME `id` (x)"
	pr, err := json.Marshal(map[string]any{
		"number": 42, "title": "Change", "state": "OPEN", "headRefName": branch, "headRefOid": "abc",
		"url": "https://example/pr/42", "closingIssuesReferences": []map[string]any{{"number": 7}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := `[{"bucket":"fail","name":"lint","state":"FAILURE"},{"bucket":"fail","name":"test (3.11)","state":"FAILURE"},{"bucket":"fail","name":"e2e #2","state":"FAILURE"},{"bucket":"pass","name":"py3.11-shard-2","state":"SUCCESS"}]`
	var calls [][]string
	withCommands(t, []string{string(pr), checks, `[]`, `[]`}, &calls)
	s := State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
		LaunchSession: "work", LaunchDir: "/repo/root",
	}

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	got, found := launchCallArgs(calls, "ci-repair")
	if !found {
		t.Fatalf("no ci-repair launch: %#v", calls)
	}
	want := []string{os.Args[0], "run", "ci-repair",
		"42 PR #42 (" + branch + ") has failing CI checks: lint, test (3.11), e2e #2. Diagnose, fix, test, commit, and push without force-pushing.",
		"--agent", "codex", "--session", "work", "--dir", "/repo/root", "--repo", "o/r", "--unattended"}
	if !slices.Equal(got, want) {
		t.Errorf("cenci run argv =\n %q\nwant\n %q", got, want)
	}
}

// #1497: launch() pins every worker it starts as unattended. Called directly,
// one row per workflow (both babysit-attention sites included), the argv is the
// exact `cenci run` line ending in `--dir <d> --repo <o/r> --unattended` (#2124:
// the state's repository, before the pin); merge-repair keeps its forced
// `--agent claude --model opus`. The empty-LaunchDir row proves neither rides on
// the optional `--dir`.
func TestLaunchPinsEveryWorkflowUnattended(t *testing.T) {
	const (
		session = "work"
		dir     = "/repo/root"
	)
	for _, tc := range []struct {
		name, workflow, arg, agent, launchDir string
		enrollment                            string   // dispatch.repos[] entries for o/r; empty means none
		wantTail                              []string // after `run <workflow> <arg>`, without the --repo pair
	}{
		{"babysit-review", "babysit-review", "42 --receipt-nonce " + testReviewNonce, "codex", dir, "",
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		{"ci-repair", "ci-repair", "42 PR #42 (feature) has failing CI checks: test.", "codex", dir, "",
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		{"merge-repair forces claude and opus", "merge-repair", "42", "codex", dir, "",
			[]string{"--agent", "claude", "--session", session, "--model", "opus", "--dir", dir, "--unattended"}},
		{"merge-repair stays claude under a Codex-base enrollment", "merge-repair", "42", "codex", dir,
			`{"repo":"o/r","mode":"pr-only","agent":"codex","planAgent":"codex","implementAgent":"claude"}`,
			[]string{"--agent", "claude", "--session", session, "--model", "opus", "--dir", dir, "--unattended"}},
		{"merge-repair stays claude when the supervisor is armed claude under a Codex enrollment", "merge-repair", "42", "claude", dir, codexBaseEnrollment,
			[]string{"--agent", "claude", "--session", session, "--model", "opus", "--dir", dir, "--unattended"}},
		// #1738: the other workflows keep their routing: the repo agent when set
		// (here codex, whatever the supervisor was armed with), no --model.
		{"ci-repair follows the Codex-base enrollment agent", "ci-repair", "42 PR #42 (feature) has failing CI checks: test.", "claude", dir, codexBaseEnrollment,
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-review follows the Codex-base enrollment agent", "babysit-review", "42 --receipt-nonce " + testReviewNonce, "claude", dir, codexBaseEnrollment,
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-attention follows the Codex-base enrollment agent", "babysit-attention", "42 CI retry cap reached", "claude", dir, codexBaseEnrollment,
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		// With no repo agent (a legacy enrollment) they use the arming agent.
		{"ci-repair uses the arming agent under a legacy enrollment", "ci-repair", "42 PR #42 (feature) has failing CI checks: test.", "claude", dir, `{"repo":"o/r"}`,
			[]string{"--agent", "claude", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-review uses the arming agent under a legacy enrollment", "babysit-review", "42 --receipt-nonce " + testReviewNonce, "claude", dir, `{"repo":"o/r"}`,
			[]string{"--agent", "claude", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-attention uses the arming agent under a legacy enrollment", "babysit-attention", "42 CI retry cap reached", "claude", dir, `{"repo":"o/r"}`,
			[]string{"--agent", "claude", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-attention CI retry cap", "babysit-attention", "42 CI retry cap reached", "codex", dir, "",
			[]string{"--agent", "codex", "--session", session, "--dir", dir, "--unattended"}},
		{"babysit-attention merge repair retry cap", "babysit-attention", "42 merge repair retry cap reached", "claude", dir, "",
			[]string{"--agent", "claude", "--session", session, "--dir", dir, "--unattended"}},
		{"empty LaunchDir still pinned", "babysit-review", "42 --receipt-nonce " + testReviewNonce, "codex", "", "",
			[]string{"--agent", "codex", "--session", session, "--unattended"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, nil, &calls)
			if tc.enrollment != "" {
				withEnrollment(t, tc.enrollment)
			}
			s := State{PR: "42", Repo: "o/r", Agent: tc.agent, LaunchSession: session, LaunchDir: tc.launchDir}

			if err := launch(&s, tc.workflow, tc.arg, grantPermit(t, tc.workflow)); err != nil {
				t.Fatalf("launch: %v", err)
			}
			got, found := launchCallArgs(calls, tc.workflow)
			if !found {
				t.Fatalf("no %s launch recorded: %#v", tc.workflow, calls)
			}
			tail := slices.Insert(slices.Clone(tc.wantTail), len(tc.wantTail)-1, "--repo", "o/r")
			want := append([]string{os.Args[0], "run", tc.workflow, tc.arg}, tail...)
			if !slices.Equal(got, want) {
				t.Errorf("cenci run argv =\n %q\nwant\n %q", got, want)
			}
		})
	}
}

// #2124: a state that names no repository still passes the flag, so `cenci run`
// refuses the empty value instead of reading the checkout's origin.
func TestLaunchPassesAnEmptyRepositoryRatherThanOmittingIt(t *testing.T) {
	var calls [][]string
	withCommands(t, nil, &calls)
	s := State{PR: "42", Agent: "codex", LaunchSession: "work"}

	if err := launch(&s, "babysit-attention", "42 CI retry cap reached", nil); err != nil {
		t.Fatalf("launch: %v", err)
	}
	args, found := launchCallArgs(calls, "babysit-attention")
	if !found {
		t.Fatalf("no launch recorded: %#v", calls)
	}
	assertFlagValue(t, args, "--repo", "")
}

// #1455: `cenci run` exit status 3 (window spawned, post-spawn setup failed)
// wraps errWindowSpawned; any other failure does not.
func TestLaunchExitThreeWrapsErrWindowSpawned(t *testing.T) {
	for _, tc := range []struct {
		code int
		want bool
	}{{3, true}, {1, false}, {2, false}} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			var calls [][]string
			withCommands(t, nil, &calls)
			stubCenciRunExit(t, &calls, tc.code, "cenci run: failed")
			s := State{PR: "42", Agent: "claude", LaunchSession: "work"}

			err := launch(&s, "ci-repair", "42 x", grantPermit(t, "ci-repair"))
			if err == nil {
				t.Fatal("launch: err = nil, want the non-zero cenci run exit")
			}
			if got := errors.Is(err, errWindowSpawned); got != tc.want {
				t.Errorf("errors.Is(%v, errWindowSpawned) = %v, want %v", err, got, tc.want)
			}
			if !strings.Contains(err.Error(), "cenci run: failed") {
				t.Errorf("err = %q, want cenci run's output kept", err)
			}
		})
	}
}

// -- #1431: babysit records and honors the tmux socket of its launch target -----

// armedStateAtFirstTick runs a foreground arm with o, the arming-pane lookup
// answering paneSession ("" fails it), and returns the state the first tick saw:
// the launch target as persisted before any poll.
func armedStateAtFirstTick(t *testing.T, o Options, paneSession string) State {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	dir := t.TempDir()
	o.PR, o.Agent, o.StateDir, o.Interval, o.Once = "42", "claude", dir, time.Minute, true
	var atFirstTick *State
	originalCommand, originalExecGh, originalCurrent := command, execGh, currentTmuxSession
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			s := load(statePath(dir, "o/r", "42"))
			atFirstTick = &s
			return "", "", errors.New("exit status 1")
		}
		return "", "", nil
	}
	currentTmuxSession = func() (string, error) {
		if paneSession == "" {
			return "", errors.New("TMUX_PANE is not set; not running inside a tmux pane")
		}
		return paneSession, nil
	}
	t.Cleanup(func() { command, execGh, currentTmuxSession = originalCommand, originalExecGh, originalCurrent })

	if err := Run(o); err == nil {
		t.Fatal("Run: want the stubbed gh failure to surface")
	}
	if atFirstTick == nil {
		t.Fatal("the first tick never ran")
	}
	return *atFirstTick
}

// Arm time records launchSocket beside launchSession: the --tmux-socket flag
// first; else, for a session resolved from the arming pane, the first field of
// $TMUX (the server that lookup actually queried); an explicit --session without
// the flag stays legacy (no socket, bare tmux).
func TestArmRecordsLaunchSocketBesideLaunchSession(t *testing.T) {
	for _, tc := range []struct {
		name, tmuxEnv, pane string
		opts                Options
		wantSession         string
		wantSocket          string
	}{
		{"flag with an explicit session", "/s/ambient,4242,0", "", Options{Session: "work", TmuxSocket: "/s/flag"}, "work", "/s/flag"},
		{"flag over a pane-resolved session", "/s/ambient,4242,0", "host-pane", Options{TmuxSocket: "/s/flag"}, "host-pane", "/s/flag"},
		{"ambient $TMUX for a pane-resolved session", "/s/ambient,4242,0", "host-pane", Options{}, "host-pane", "/s/ambient"},
		{"explicit session without a flag is legacy bare", "/s/ambient,4242,0", "", Options{Session: "work"}, "work", ""},
		{"no $TMUX records no socket", "", "host-pane", Options{}, "host-pane", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TMUX", tc.tmuxEnv)

			s := armedStateAtFirstTick(t, tc.opts, tc.pane)

			if s.LaunchSession != tc.wantSession || s.LaunchSocket != tc.wantSocket {
				t.Errorf("recorded (session, socket) = (%q, %q), want (%q, %q)", s.LaunchSession, s.LaunchSocket, tc.wantSession, tc.wantSocket)
			}
		})
	}
}

// detachedSupervisorArgv arms with o (the detaching parent) and returns the argv
// of the supervisor child it hands to startSupervisor.
func detachedSupervisorArgv(t *testing.T, o Options, paneSession string) []string {
	t.Helper()
	installHarmlessSelfExecShim(t)
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	t.Setenv("CENCI_SANDBOX", "")
	o.PR, o.Agent, o.StateDir, o.Interval = "42", "claude", t.TempDir(), time.Minute
	var captured *exec.Cmd
	originalStart, originalCommand, originalExecGh, originalCurrent := startSupervisor, command, execGh, currentTmuxSession
	startSupervisor = func(cmd *exec.Cmd) error { captured = cmd; return nil }
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	currentTmuxSession = func() (string, error) { return paneSession, nil }
	t.Cleanup(func() {
		startSupervisor, command, execGh, currentTmuxSession = originalStart, originalCommand, originalExecGh, originalCurrent
	})

	if err := Run(o); err != nil {
		t.Fatalf("Run (arm): %v", err)
	}
	if captured == nil {
		t.Fatal("startSupervisor was never invoked")
	}
	return captured.Args
}

// The detaching parent threads the socket onto the supervisor child's argv, so
// the child records the same launch target; with no known server the argv has no
// --tmux-socket at all.
func TestArmDetachForwardsTheTmuxSocketToTheSupervisor(t *testing.T) {
	for _, tc := range []struct {
		name, tmuxEnv, pane string
		opts                Options
		wantSocket          string // "" means the argv must not carry the flag
	}{
		{"flag", "/s/ambient,4242,0", "", Options{Session: "work", TmuxSocket: "/s/flag"}, "/s/flag"},
		{"ambient $TMUX for a pane-resolved session", "/s/ambient,4242,0", "host-pane", Options{}, "/s/ambient"},
		{"explicit session without a flag", "/s/ambient,4242,0", "", Options{Session: "work"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TMUX", tc.tmuxEnv)

			argv := detachedSupervisorArgv(t, tc.opts, tc.pane)

			if tc.wantSocket != "" {
				assertFlagValue(t, argv, "--tmux-socket", tc.wantSocket)
			} else if slices.Contains(argv, "--tmux-socket") {
				t.Errorf("supervisor argv %q carries --tmux-socket, want none for a legacy arm", argv)
			}
		})
	}
}

// The deferred launch probes has-session on the socket recorded at arm time and
// hands the same socket to `cenci run --tmux-socket`, after --session. A state
// file without launchSocket (legacy) probes bare and passes no flag.
func TestLaunchUsesTheRecordedSocket(t *testing.T) {
	for _, workflow := range []string{"ci-repair", "merge-repair"} {
		for _, tc := range []struct {
			name, socket string
		}{
			{"recorded socket", "/s/a"},
			{"legacy state without a socket", ""},
		} {
			t.Run(workflow+"/"+tc.name, func(t *testing.T) {
				var calls [][]string
				withCommands(t, nil, &calls)
				var probes []string
				tmuxHasSession = func(socket, session string) (bool, error) {
					probes = append(probes, socket+"|"+session)
					return true, nil
				}
				s := State{PR: "42", Repo: "o/r", Agent: "codex", LaunchSession: "work", LaunchSocket: tc.socket, LaunchDir: "/repo/root"}

				if err := launch(&s, workflow, "42 x", grantPermit(t, workflow)); err != nil {
					t.Fatalf("launch: %v", err)
				}

				if want := []string{tc.socket + "|work"}; !slices.Equal(probes, want) {
					t.Errorf("has-session probes = %q, want %q", probes, want)
				}
				argv, found := launchCallArgs(calls, workflow)
				if !found {
					t.Fatalf("no %s launch recorded: %#v", workflow, calls)
				}
				assertFlagValue(t, argv, "--session", "work")
				assertPinnedUnattendedOnce(t, argv)
				at := slices.Index(argv, "--tmux-socket")
				switch {
				case tc.socket == "" && at >= 0:
					t.Errorf("legacy argv %q carries --tmux-socket, want none", argv)
				case tc.socket != "":
					assertFlagValue(t, argv, "--tmux-socket", tc.socket)
					if at < slices.Index(argv, "--session") {
						t.Errorf("argv %q: --tmux-socket must follow --session", argv)
					}
				}
			})
		}
	}
}

// The worker-liveness inventory (#1457: one read per tick for both a live
// <PR>-ci-repair and a live <PR>-merge-repair window) reads the recorded session
// on the recorded socket, so a worker on the arming pane's own server is seen
// and a same-named session elsewhere is not.
func TestTickWorkerProbesReadTheRecordedSocket(t *testing.T) {
	t.Run("ci-repair", func(t *testing.T) {
		var calls [][]string
		withCommands(t, ciRepairTickResponses("sha-new"), &calls)
		reads := stubPanes(t, panesAlways(noWorkerInventory))
		s := ciRepairSeedState()
		s.LaunchSocket = "/s/a"

		if _, _, err := tick(&s); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if want := []string{"/s/a|work"}; !slices.Equal(*reads, want) {
			t.Errorf("inventory reads = %q, want %q", *reads, want)
		}
	})
	t.Run("merge-repair", func(t *testing.T) {
		var calls [][]string
		withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`, `[]`, `[]`}, &calls)
		reads := stubPanes(t, panesAlways(noWorkerInventory))
		s := State{
			PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
			LastHeadSHA: "abc", LaunchSession: "work", LaunchSocket: "/s/a", LaunchDir: "/repo/root",
		}

		if _, _, err := tick(&s); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if want := []string{"/s/a|work"}; !slices.Equal(*reads, want) {
			t.Errorf("inventory reads = %q, want %q", *reads, want)
		}
	})
}

// A recorded launchSocket that the launch-time re-check rejects (a malformed
// shape, or a path outside the private tmux directory -- the state file and the
// arm request are both attacker-reachable) fails the launch with that error: it
// is never read as "session absent", never falls back to the ambient server, never
// reaches `cenci run`, and spends no repair attempt. The real defaultTmuxHasSession
// runs over a recording fake tmux, so "no tmux call at all" is observed, not assumed.
func TestLaunchRefusesARejectedRecordedSocketAndSpendsNoAttempt(t *testing.T) {
	for _, sc := range []struct {
		name   string
		socket func(t *testing.T) string
		want   error
	}{
		{"relative path", func(t *testing.T) string { return "tmux-1000/sock" }, tmux.ErrMalformedSocket},
		{"contains a tab", func(t *testing.T) string { return filepath.Join(filepath.Dir(trustedTmuxSocket(t)), "a\tb") }, tmux.ErrMalformedSocket},
		{"outside the trusted directory", func(t *testing.T) string {
			trustedTmuxSocket(t)
			return filepath.Join(t.TempDir(), "sock")
		}, tmux.ErrUntrustedSocket},
	} {
		t.Run("ci-repair/"+sc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, []string{openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`, `[]`, `[]`}, &calls)
			tmuxHasSession = defaultTmuxHasSession
			tmuxLog := installRecordingTmux(t, "exit 0\n")
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LaunchSession: "work", LaunchSocket: sc.socket(t), LaunchDir: "/repo/root",
				FixAttempts: 1, RepairPending: true, LastRepairedSHA: "old-sha",
			}
			before := repairFieldsOf(s)

			_, _, err := tick(&s)

			if !errors.Is(err, sc.want) {
				t.Fatalf("tick err = %v, want errors.Is %v", err, sc.want)
			}
			if strings.Contains(err.Error(), "no longer exists") {
				t.Errorf("tick err = %q: a rejected socket must not read as an absent session", err)
			}
			if _, found := launchCallArgs(calls, "ci-repair"); found {
				t.Errorf("cenci run was called for a rejected socket: %#v", calls)
			}
			if got := recordedTmuxCalls(t, tmuxLog); len(got) != 0 {
				t.Errorf("tmux was exec'd %d times (bare fallback?), want 0", len(got))
			}
			if after := repairFieldsOf(s); !reflect.DeepEqual(after, before) {
				t.Errorf("a rejected-socket launch changed repair state:\n got %+v\nwant %+v", after, before)
			}
			if s.AutomergeReason != reasonWorkflowLaunchFailed {
				t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
			}
		})
		t.Run("merge-repair/"+sc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, []string{conflictingOpenPR("abc"), `[{"bucket":"pass","name":"test","state":"SUCCESS"}]`}, &calls)
			tmuxHasSession = defaultTmuxHasSession
			tmuxLog := installRecordingTmux(t, "exit 0\n")
			s := State{
				PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 900,
				LastHeadSHA: "abc", LaunchSession: "work", LaunchSocket: sc.socket(t), LaunchDir: "/repo/root",
			}

			_, _, err := tick(&s)

			if !errors.Is(err, sc.want) {
				t.Fatalf("tick err = %v, want errors.Is %v", err, sc.want)
			}
			if _, found := launchCallArgs(calls, "merge-repair"); found {
				t.Errorf("cenci run was called for a rejected socket: %#v", calls)
			}
			if got := recordedTmuxCalls(t, tmuxLog); len(got) != 0 {
				t.Errorf("tmux was exec'd %d times (bare fallback?), want 0", len(got))
			}
			if s.ConflictRepairSHA != "" || s.ConflictFixAttempts != 0 {
				t.Errorf("a rejected-socket launch consumed repair state: %+v", s)
			}
		})
	}
}

// launchSocket is additive state: it is stored under its own key and omitted
// when empty, so a state file written before this change is byte-compatible. A
// missed omitempty is invisible to the arm tests above, which read it back
// through load(), hence this direct check.
func TestStateLaunchSocketJSONKey(t *testing.T) {
	with, err := json.Marshal(State{PR: "42", LaunchSession: "work", LaunchSocket: "/s/a"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"launchSocket":"/s/a"`) {
		t.Errorf("state JSON %s, want launchSocket recorded", with)
	}
	without, err := json.Marshal(State{PR: "42", LaunchSession: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(without), "launchSocket") {
		t.Errorf("state JSON %s, want no launchSocket key when empty", without)
	}
}

// -- #1711: a missing launch target is bounded, surfaced and recoverable -------
//
// These tests drive the real Run loop (ciCapEnv) and tick over the existing
// seams: tmuxHasSession and tmuxPaneInventory for the target, command for the
// `cenci run` self-exec, localPolicyPath for the enrollment, and TMUX_TMPDIR (via
// trustedTmuxSocket) for the dedicated socket the enrolled session lives on.

// withEnrollment points the localPolicyPath seam at a fleet config whose
// dispatch.repos is entries (raw JSON objects, comma separated).
func withEnrollment(t *testing.T, entries string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"dispatch":{"repos":[`+entries+`]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	original := localPolicyPath
	localPolicyPath = func() string { return path }
	t.Cleanup(func() { localPolicyPath = original })
}

// stubSessions replaces tmuxHasSession (call it after withCommands, which
// installs its own default). live keys are "<socket>|<session>"; every other
// pair is absent. It returns the probes made, in order.
func stubSessions(t *testing.T, live map[string]bool) *[]string {
	t.Helper()
	original := tmuxHasSession
	var probes []string
	tmuxHasSession = func(socket, session string) (bool, error) {
		key := socket + "|" + session
		probes = append(probes, key)
		return live[key], nil
	}
	t.Cleanup(func() { tmuxHasSession = original })
	return &probes
}

// failingTicks scripts n ticks of a failing-CI PR whose launch fails before the
// feedback reads (pr view, checks).
func failingTicks(n int) []string {
	var out []string
	for range n {
		out = append(out, openPR(), `[{"bucket":"fail","name":"test","state":"FAILURE"}]`)
	}
	return out
}

func targetGoneSeed() State {
	return State{
		PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 60, CurrentDelaySeconds: 60,
		LaunchSession: "work", LaunchDir: ownedRepoDir,
	}
}

// P10, P16, P17, P18, P27, P46: a gone target is retried with today's backoff
// twice, held on the third tick at the armed interval with its reason, detail and
// one automerge line per tick, and the supervisor resumes by itself, with the
// counter and the hold cleared, on the first tick that finds the session again.
func TestLaunchTargetGoneIsBoundedThenHeldThenResumesWithoutReset(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	steps := make([]ciCapStep, 0, 6)
	for range 5 {
		steps = append(steps, ciCapTickOf(ciCapOpen("head-a"), ciCapFailing))
	}
	steps = append(steps, ciCapMerged())
	e := newCICapEnv(t, steps...)
	// The recorded session returns during tick 5.
	tmuxHasSession = func(string, string) (bool, error) { return e.viewN >= 5, nil }
	e.seed(State{Status: "running"})

	done := captureAllStdout(t)
	err := e.run()
	out := done()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	for k, want := range []struct {
		status string
		ticks  int
		held   bool
	}{{"retrying", 1, false}, {"retrying", 2, false}, {"needs-input", 3, true}, {"needs-input", 3, true}} {
		s := e.after(k + 1)
		if s.Status != want.status || s.TargetGoneTicks != want.ticks || (s.HoldReason != "") != want.held {
			t.Errorf("after tick %d: status=%q targetGoneTicks=%d holdReason=%q, want %q/%d/held=%v", k+1, s.Status, s.TargetGoneTicks, s.HoldReason, want.status, want.ticks, want.held)
		}
		if s.FixAttempts != 0 || s.LastRepairedSHA != "" {
			t.Errorf("after tick %d: a launch that never ran consumed repair state: attempts=%d lastRepaired=%q", k+1, s.FixAttempts, s.LastRepairedSHA)
		}
	}
	held := e.after(3)
	if held.HoldReason != "launch target missing" || held.AutomergeReason != "launch target missing" {
		t.Errorf("hold reason=%q automerge reason=%q, want both %q", held.HoldReason, held.AutomergeReason, "launch target missing")
	}
	for _, want := range []string{`session "work"`, "cenci babysit reset 42 --session <name> --tmux-socket <path>"} {
		if !strings.Contains(held.HoldDetail, want) {
			t.Errorf("hold detail %q lacks %q", held.HoldDetail, want)
		}
	}

	resumed := e.after(5)
	if resumed.HoldReason != "" || resumed.HoldDetail != "" || resumed.TargetGoneTicks != 0 || resumed.Status != "running" {
		t.Errorf("after the session returned: %+v, want the hold and counter cleared and status running", resumed)
	}
	if resumed.FixAttempts != 1 {
		t.Errorf("ciFixAttempts after the resumed launch = %d, want 1", resumed.FixAttempts)
	}
	if n := e.launches("ci-repair"); n != 1 {
		t.Errorf("ci-repair launches = %d, want exactly the one after the session returned", n)
	}
	if n := e.launches("babysit-attention"); n != 0 {
		t.Errorf("babysit-attention launches = %d, want none: the hold opens no window", n)
	}
	wantSleeps := []time.Duration{120 * time.Second, 240 * time.Second, 60 * time.Second, 60 * time.Second, 60 * time.Second}
	if !slices.Equal(e.sleeps, wantSleeps) {
		t.Errorf("waits = %v, want %v: two doubled retries, then the armed interval while held and after", e.sleeps, wantSleeps)
	}

	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "automerge PR #42") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 5 {
		t.Fatalf("automerge lines = %d, want exactly one per tick (5):\n%s", len(lines), strings.Join(lines, "\n"))
	}
	const recoverSuffix = "; recover: cenci babysit reset 42 --session <name> --tmux-socket <path>"
	for i, l := range lines[:2] {
		if !strings.Contains(l, "held: workflow launch failed") || !strings.HasSuffix(l, recoverSuffix) {
			t.Errorf("tick %d line %q, want a workflow launch failed hold ending %q", i+1, l, recoverSuffix)
		}
	}
	for i, l := range lines[2:4] {
		if !strings.Contains(l, "held: launch target missing") {
			t.Errorf("tick %d line %q, want the launch target missing hold", i+3, l)
		}
	}
	if strings.Contains(lines[4], "recover:") {
		t.Errorf("the resumed tick's line %q carries a recovery command", lines[4])
	}
}

// With the fleet automerge switch off the recorded automerge reason keeps
// reading `automerge disabled`, but the hold itself is still recorded.
func TestLaunchTargetHoldIsRecordedWithTheFleetSwitchOff(t *testing.T) {
	withFleetAutomergeEnabled(t, false)
	var calls [][]string
	withCommands(t, failingTicks(1), &calls)
	stubSessions(t, nil)
	s := targetGoneSeed()
	s.TargetGoneTicks = targetGoneCap - 1

	_, _, err := tick(&s)

	if err == nil {
		t.Fatal("tick: err = nil, want the failed launch")
	}
	if s.HoldReason != "launch target missing" || s.Status != "needs-input" {
		t.Errorf("holdReason=%q status=%q, want the hold and needs-input", s.HoldReason, s.Status)
	}
	if s.AutomergeReason != reasonAutomergeDisabled {
		t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonAutomergeDisabled)
	}
}

// P10: the hold detail names the recorded session, the recorded socket and the
// recovery command, and the hold launches nothing.
func TestLaunchTargetHoldDetailNamesSessionSocketAndRecovery(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, failingTicks(1), &calls)
	stubSessions(t, nil)
	s := targetGoneSeed()
	s.LaunchSocket = "/s/a"
	s.TargetGoneTicks = targetGoneCap - 1

	if _, _, err := tick(&s); err == nil {
		t.Fatal("tick: err = nil, want the failed launch")
	}

	for _, field := range []struct{ name, text string }{{"hold detail", s.HoldDetail}, {"automerge detail", s.AutomergeDetail}} {
		for _, want := range []string{
			`session "work"`, "/s/a", "cenci babysit reset 42 --session <name> --tmux-socket <path>",
			// The generated text, not a fixture: the recorded session and socket, then
			// the promise that recreating the session resumes the supervisor by itself.
			`session "work" on /s/a is gone; recreating it resumes the supervisor by itself`,
		} {
			if !strings.Contains(field.text, want) {
				t.Errorf("%s %q lacks %q", field.name, field.text, want)
			}
		}
	}
	for _, c := range calls {
		if len(c) > 1 && c[1] == "run" {
			t.Errorf("a hold launched %v", c)
		}
	}
}

// P46: a launch that fails for any other reason keeps today's retrying status
// and doubling delay, never counts toward the hold and never holds.
func TestLaunchFailuresThatAreNotTargetGoneNeverHold(t *testing.T) {
	probeErr := errors.New("tmux timed out")
	for _, tc := range []struct {
		name      string
		inventory error
		hasErr    error
		hasLive   bool
		runFails  bool
	}{
		{name: "cenci run fails on a live session", hasLive: true, runFails: true},
		{name: "the has-session probe errors", hasErr: probeErr},
		{name: "the inventory and the probe both fail", inventory: probeErr, hasErr: probeErr},
		{name: "the inventory fails but the session is live", inventory: probeErr, hasLive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, failingTicks(4), &calls)
			tmuxHasSession = func(string, string) (bool, error) { return tc.hasLive, tc.hasErr }
			tmuxPaneInventory = func(string, string) (string, error) {
				if tc.inventory != nil {
					return "", tc.inventory
				}
				return noWorkerInventory, nil
			}
			if tc.runFails {
				command = func(name string, args ...string) ([]byte, error) {
					calls = append(calls, append([]string{name}, args...))
					if len(args) > 0 && args[0] == "run" {
						return []byte("boom"), errors.New("exit status 1")
					}
					return []byte(""), nil
				}
			}
			s := targetGoneSeed()
			for i := 1; i <= 4; i++ {
				if _, _, err := tick(&s); err == nil {
					t.Fatalf("tick %d: err = nil, want the failed launch", i)
				}
				if s.TargetGoneTicks != 0 || s.HoldReason != "" || s.HoldDetail != "" {
					t.Fatalf("tick %d: targetGoneTicks=%d holdReason=%q holdDetail=%q, want none", i, s.TargetGoneTicks, s.HoldReason, s.HoldDetail)
				}
				if s.AutomergeReason != reasonWorkflowLaunchFailed {
					t.Fatalf("tick %d: AutomergeReason = %q, want %q", i, s.AutomergeReason, reasonWorkflowLaunchFailed)
				}
			}
		})
	}
}

// P46 through the real loop: the retry status and doubling delay are unchanged.
func TestLaunchFailureThatIsNotTargetGoneKeepsRetryingWithDoublingDelay(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	e := newCICapEnv(t,
		ciCapTickOf(ciCapOpen("head-a"), ciCapFailing),
		ciCapTickOf(ciCapOpen("head-a"), ciCapFailing),
		ciCapTickOf(ciCapOpen("head-a"), ciCapFailing),
		ciCapMerged(),
	)
	command = func(name string, args ...string) ([]byte, error) {
		e.calls = append(e.calls, append([]string{name}, args...))
		if len(args) > 0 && args[0] == "run" {
			return []byte("boom"), errors.New("exit status 1")
		}
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	e.seed(State{Status: "running"})

	done := captureAllStdout(t)
	err := e.run()
	done()

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for k := 1; k <= 3; k++ {
		if s := e.after(k); s.Status != "retrying" || s.HoldReason != "" || s.TargetGoneTicks != 0 {
			t.Errorf("after tick %d: status=%q holdReason=%q targetGoneTicks=%d, want retrying with no hold", k, s.Status, s.HoldReason, s.TargetGoneTicks)
		}
	}
	if want := []time.Duration{120 * time.Second, 240 * time.Second, 480 * time.Second}; !slices.Equal(e.sleeps, want) {
		t.Errorf("waits = %v, want %v", e.sleeps, want)
	}
}

// P10 narrowing: only has-session answering (false, nil) after an unreadable
// pane inventory is a gone target. A probe error or a live session keeps the
// original inventory failure as an ordinary retry.
func TestUnreadableInventoryCountsAsTargetGoneOnlyWhenTheSessionIsAbsent(t *testing.T) {
	inventoryErr := errors.New("read the pane inventory: no server running")
	for _, tc := range []struct {
		name      string
		live      bool
		probeErr  error
		wantGone  bool
		wantTicks int
	}{
		{name: "session absent", wantGone: true, wantTicks: 1},
		{name: "probe errors", probeErr: errors.New("tmux timed out")},
		{name: "session live", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withFleetAutomergeEnabled(t, true)
			var calls [][]string
			withCommands(t, failingTicks(1), &calls)
			probes := 0
			tmuxHasSession = func(string, string) (bool, error) { probes++; return tc.live, tc.probeErr }
			tmuxPaneInventory = func(string, string) (string, error) { return "", inventoryErr }
			s := targetGoneSeed()

			_, _, err := tick(&s)

			if err == nil {
				t.Fatal("tick: err = nil, want the unreadable inventory to fail the tick")
			}
			if got := errors.Is(err, errLaunchTargetGone); got != tc.wantGone {
				t.Errorf("errors.Is(err, errLaunchTargetGone) = %v, want %v (err %v)", got, tc.wantGone, err)
			}
			if s.TargetGoneTicks != tc.wantTicks {
				t.Errorf("TargetGoneTicks = %d, want %d", s.TargetGoneTicks, tc.wantTicks)
			}
			if probes != 1 {
				t.Errorf("has-session probes = %d, want exactly one after the failed inventory", probes)
			}
			if s.AutomergeReason != reasonWorkflowLaunchFailed {
				t.Errorf("AutomergeReason = %q, want %q", s.AutomergeReason, reasonWorkflowLaunchFailed)
			}
			if _, found := launchCallArgs(calls, "ci-repair"); found {
				t.Errorf("cenci run was called after an unreadable inventory: %#v", calls)
			}
		})
	}
}

// P27: a successful launch resets the counter, through tick and through launch.
func TestSuccessfulLaunchResetsTheTargetGoneCounter(t *testing.T) {
	t.Run("tick", func(t *testing.T) {
		var calls [][]string
		withCommands(t, ciRepairTickResponses("sha-new"), &calls)
		stubSessions(t, map[string]bool{"|work": true})
		s := targetGoneSeed()
		s.TargetGoneTicks = targetGoneCap - 1

		if _, _, err := tick(&s); err != nil {
			t.Fatalf("tick: %v", err)
		}

		if _, found := launchCallArgs(calls, "ci-repair"); !found {
			t.Fatalf("no ci-repair launch recorded: %#v", calls)
		}
		if s.TargetGoneTicks != 0 {
			t.Errorf("TargetGoneTicks = %d, want 0 after a successful launch", s.TargetGoneTicks)
		}
	})
	t.Run("launch", func(t *testing.T) {
		var calls [][]string
		withCommands(t, nil, &calls)
		s := targetGoneSeed()
		s.TargetGoneTicks = targetGoneCap - 1

		if err := launch(&s, "babysit-attention", "42 x", nil); err != nil {
			t.Fatalf("launch: %v", err)
		}

		if s.TargetGoneTicks != 0 {
			t.Errorf("TargetGoneTicks = %d, want 0 after a successful launch", s.TargetGoneTicks)
		}
	})
}

// P16: a held tick with nothing to launch stays needs-input and keeps its hold,
// polls at the armed interval without backing off, and clears both on the first
// tick that finds the target live.
func TestHeldTickKeepsNeedsInputAtTheArmedIntervalUntilTheTargetReturns(t *testing.T) {
	for _, tc := range []struct {
		name       string
		live       bool
		wantHold   bool
		wantStatus string
	}{
		{"target still gone", false, true, "needs-input"},
		{"target back", true, false, "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
			stubSessions(t, map[string]bool{"|work": tc.live})
			s := targetGoneSeed()
			s.Status, s.CurrentDelaySeconds = "needs-input", 240
			s.TargetGoneTicks, s.HoldReason, s.HoldDetail = targetGoneCap, reasonLaunchTargetMissing, "session \"work\" is gone"

			_, delay, err := tick(&s)

			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			if s.Status != tc.wantStatus || (s.HoldReason != "") != tc.wantHold {
				t.Errorf("status=%q holdReason=%q, want status %q and hold=%v", s.Status, s.HoldReason, tc.wantStatus, tc.wantHold)
			}
			if tc.wantHold && delay != 60*time.Second {
				t.Errorf("delay = %v, want the armed interval 1m0s with no backoff", delay)
			}
			if !tc.wantHold && (s.TargetGoneTicks != 0 || s.HoldDetail != "") {
				t.Errorf("targetGoneTicks=%d holdDetail=%q, want both cleared", s.TargetGoneTicks, s.HoldDetail)
			}
		})
	}
}

// The counter is for consecutive failures: a tick that finds the session again
// before the cap starts the count over.
func TestTargetGoneCounterRestartsWhenTheTargetIsSeenLive(t *testing.T) {
	var calls [][]string
	withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
	stubSessions(t, map[string]bool{"|work": true})
	s := targetGoneSeed()
	s.TargetGoneTicks = targetGoneCap - 1

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}

	if s.TargetGoneTicks != 0 {
		t.Errorf("TargetGoneTicks = %d, want 0: the live probe ends the run of failures", s.TargetGoneTicks)
	}
}

// A supervisor restarted over a held state stays needs-input until its first
// tick, rather than briefly reading as running.
func TestRunKeepsNeedsInputOverAHeldStateUntilTheFirstTick(t *testing.T) {
	e := newCICapEnv(t, ciCapMerged())
	e.seed(State{Status: "needs-input", TargetGoneTicks: targetGoneCap, HoldReason: reasonLaunchTargetMissing, HoldDetail: "gone"})

	done := captureAllStdout(t)
	err := e.run()
	done()

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if s := e.after(0); s.Status != "needs-input" || s.HoldReason != reasonLaunchTargetMissing {
		t.Errorf("state saved before the first tick: status=%q holdReason=%q, want needs-input and the hold kept", s.Status, s.HoldReason)
	}
}

// P15: with the recorded target gone, a repo enrolled in a configured mode and
// its enrolled session live on the dedicated socket, the supervisor persists
// that target, logs the switch and launches there.
func TestSupervisorSwitchesToTheLiveEnrolledSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*State)
	}{
		{"counting toward the cap", func(s *State) { s.TargetGoneTicks = 1 }},
		{"already held", func(s *State) {
			s.Status, s.TargetGoneTicks = "needs-input", targetGoneCap
			s.HoldReason, s.HoldDetail = reasonLaunchTargetMissing, "gone"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := trustedTmuxSocket(t)
			cenciSock := filepath.Join(filepath.Dir(sock), "cenci")
			withEnrollment(t, `{"repo":"O/R","mode":"eligible-automerge","agent":"claude","session":"main"}`)
			var calls [][]string
			withCommands(t, ciRepairTickResponses("sha-new"), &calls)
			stubSessions(t, map[string]bool{cenciSock + "|main": true})
			s := targetGoneSeed()
			s.LaunchSession, s.LaunchSocket = "old", "/s/old"
			tc.mod(&s)

			done := captureAllStdout(t)
			_, _, err := tick(&s)
			out := done()

			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			wantLine := `babysit: PR #42 launch target switched from session "old" on /s/old to session "main" on ` + cenciSock
			if !strings.Contains(out, wantLine) {
				t.Errorf("stdout lacks %q:\n%s", wantLine, out)
			}
			if s.LaunchSession != "main" || s.LaunchSocket != cenciSock {
				t.Errorf("recorded target = %q on %q, want main on %q", s.LaunchSession, s.LaunchSocket, cenciSock)
			}
			if s.TargetGoneTicks != 0 || s.HoldReason != "" || s.HoldDetail != "" || s.Status == "needs-input" {
				t.Errorf("after the switch: ticks=%d holdReason=%q holdDetail=%q status=%q, want the hold cleared", s.TargetGoneTicks, s.HoldReason, s.HoldDetail, s.Status)
			}
			argv, found := launchCallArgs(calls, "ci-repair")
			if !found {
				t.Fatalf("no ci-repair launch recorded: %#v", calls)
			}
			assertFlagValue(t, argv, "--session", "main")
			assertFlagValue(t, argv, "--tmux-socket", cenciSock)
		})
	}
}

// P28: no automatic switch for a legacy-mode repo, an off-mode repo, an
// enrolled session identical to the recorded target, or an enrolled session that
// is not live on the dedicated socket. The recorded target is left as it was.
func TestSupervisorDoesNotSwitchUnlessEveryConditionHolds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enrollment string
		recorded   func(cenciSock string) (session, socket string)
		live       func(cenciSock string) map[string]bool
		// firstProbeOnlyGone makes every probe after the first answer live, so an
		// identical enrolled target would be caught switching to itself.
		firstProbeOnlyGone bool
	}{
		{
			name:       "legacy mode",
			enrollment: `{"repo":"o/r","session":"main"}`,
			recorded:   func(string) (string, string) { return "old", "/s/old" },
			live:       func(cenci string) map[string]bool { return map[string]bool{cenci + "|main": true} },
		},
		{
			name:       "mode off",
			enrollment: `{"repo":"o/r","mode":"off","session":"main"}`,
			recorded:   func(string) (string, string) { return "old", "/s/old" },
			live:       func(cenci string) map[string]bool { return map[string]bool{cenci + "|main": true} },
		},
		{
			name:       "enrolled session not live",
			enrollment: `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`,
			recorded:   func(string) (string, string) { return "old", "/s/old" },
			live:       func(string) map[string]bool { return nil },
		},
		{
			name:       "enrolled session only live on another socket",
			enrollment: `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`,
			recorded:   func(string) (string, string) { return "old", "/s/old" },
			live:       func(string) map[string]bool { return map[string]bool{"/s/other|main": true} },
		},
		{
			name:               "enrolled session identical to the recorded target",
			enrollment:         `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`,
			recorded:           func(cenci string) (string, string) { return "main", cenci },
			firstProbeOnlyGone: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := trustedTmuxSocket(t)
			cenciSock := filepath.Join(filepath.Dir(sock), "cenci")
			withEnrollment(t, tc.enrollment)
			var calls [][]string
			withCommands(t, failingTicks(1), &calls)
			if tc.firstProbeOnlyGone {
				n := 0
				tmuxHasSession = func(string, string) (bool, error) { n++; return n > 1, nil }
			} else {
				stubSessions(t, tc.live(cenciSock))
			}
			s := targetGoneSeed()
			s.LaunchSession, s.LaunchSocket = tc.recorded(cenciSock)
			recordedSession, recordedSocket := s.LaunchSession, s.LaunchSocket
			s.TargetGoneTicks = 1

			done := captureAllStdout(t)
			_, _, _ = tick(&s)
			out := done()

			if strings.Contains(out, "launch target switched") {
				t.Errorf("a switch was logged:\n%s", out)
			}
			if s.LaunchSession != recordedSession || s.LaunchSocket != recordedSocket {
				t.Errorf("recorded target = %q on %q, want it unchanged (%q on %q)", s.LaunchSession, s.LaunchSocket, recordedSession, recordedSocket)
			}
		})
	}
}

// P30: two supervisors of one repo with different recorded sockets are counted
// and held independently, and TargetHolds lists exactly the held ones; a state it
// cannot read is reported, not listed.
func TestLaunchTargetHoldsAreIndependentPerSupervisor(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	dir := t.TempDir()
	var calls [][]string
	withCommands(t, slices.Concat(failingTicks(3), ciRepairTickResponses("sha-new")), &calls)
	stubSessions(t, map[string]bool{"/s/b|work": true})

	a := targetGoneSeed()
	a.LaunchSocket = "/s/a"
	b := targetGoneSeed()
	b.PR, b.LaunchSocket = "43", "/s/b"
	for i := 0; i < targetGoneCap; i++ {
		if _, _, err := tick(&a); err == nil {
			t.Fatalf("tick %d of the supervisor on /s/a: err = nil, want the failed launch", i+1)
		}
	}
	if _, _, err := tick(&b); err != nil {
		t.Fatalf("tick of the supervisor on /s/b: %v", err)
	}

	if a.HoldReason != reasonLaunchTargetMissing || a.TargetGoneTicks != targetGoneCap {
		t.Errorf("/s/a: holdReason=%q ticks=%d, want the hold at the cap", a.HoldReason, a.TargetGoneTicks)
	}
	if b.HoldReason != "" || b.TargetGoneTicks != 0 {
		t.Errorf("/s/b: holdReason=%q ticks=%d, want it unaffected by the other supervisor", b.HoldReason, b.TargetGoneTicks)
	}

	writeStateFile(t, statePath(dir, "o/r", "42"), a)
	writeStateFile(t, statePath(dir, "o/r", "43"), b)
	held := targetGoneSeed()
	held.PR, held.LaunchSocket = "44", "/s/c"
	held.Status, held.HoldReason, held.HoldDetail, held.TargetGoneTicks = "needs-input", reasonLaunchTargetMissing, "gone", targetGoneCap
	writeStateFile(t, statePath(dir, "o/r", "44"), held)
	if err := os.WriteFile(statePath(dir, "o/r", "45"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "supervisor.log"), []byte("noise"), 0o600); err != nil {
		t.Fatal(err)
	}

	holds, unreadable, err := TargetHolds(dir)

	if err != nil {
		t.Fatalf("TargetHolds: %v", err)
	}
	want := []TargetHold{
		{Repo: "o/r", PR: "42"},
		{Repo: "o/r", PR: "44"},
	}
	if !reflect.DeepEqual(holds, want) {
		t.Errorf("holds = %+v, want %+v", holds, want)
	}
	if wantPath := statePath(dir, "o/r", "45"); !slices.Equal(unreadable, []string{wantPath}) {
		t.Errorf("unreadable = %v, want [%s]", unreadable, wantPath)
	}
}

// P30: two supervisors of one repo with different recorded sockets are switched
// independently. Only the one whose recorded target is gone moves to the live
// enrolled session; the other, whose own target is live, keeps it untouched.
func TestSupervisorsOfOneRepoSwitchIndependently(t *testing.T) {
	sock := trustedTmuxSocket(t)
	cenciSock := filepath.Join(filepath.Dir(sock), "cenci")
	withEnrollment(t, `{"repo":"O/R","mode":"eligible-automerge","agent":"claude","session":"main"}`)
	var calls [][]string
	withCommands(t, slices.Concat(ciRepairTickResponses("sha-a"), ciRepairTickResponses("sha-b")), &calls)
	stubSessions(t, map[string]bool{cenciSock + "|main": true, "/s/b|work": true})

	gone := targetGoneSeed()
	gone.LaunchSession, gone.LaunchSocket = "old", "/s/old"
	gone.Status, gone.TargetGoneTicks = "needs-input", targetGoneCap
	gone.HoldReason, gone.HoldDetail = reasonLaunchTargetMissing, "gone"
	live := targetGoneSeed()
	live.PR, live.LaunchSession, live.LaunchSocket, live.TargetGoneTicks = "43", "work", "/s/b", 1

	for _, s := range []*State{&gone, &live} {
		if _, _, err := tick(s); err != nil {
			t.Fatalf("tick of PR %s: %v", s.PR, err)
		}
	}

	if gone.LaunchSession != "main" || gone.LaunchSocket != cenciSock || gone.HoldReason != "" {
		t.Errorf("PR 42: target %q on %q holdReason=%q, want the switch to main on %q with the hold cleared", gone.LaunchSession, gone.LaunchSocket, gone.HoldReason, cenciSock)
	}
	if live.LaunchSession != "work" || live.LaunchSocket != "/s/b" {
		t.Errorf("PR 43: target %q on %q, want its own live target work on /s/b untouched", live.LaunchSession, live.LaunchSocket)
	}
	if live.TargetGoneTicks != 0 {
		t.Errorf("PR 43: TargetGoneTicks = %d, want 0: its live target ends the count", live.TargetGoneTicks)
	}
	var launches [][]string
	for _, c := range calls {
		if len(c) > 2 && c[1] == "run" && c[2] == "ci-repair" {
			launches = append(launches, c)
		}
	}
	if len(launches) != 2 {
		t.Fatalf("ci-repair launches = %d, want one per supervisor: %#v", len(launches), calls)
	}
	assertFlagValue(t, launches[0], "--session", "main")
	assertFlagValue(t, launches[0], "--tmux-socket", cenciSock)
	assertFlagValue(t, launches[1], "--session", "work")
	assertFlagValue(t, launches[1], "--tmux-socket", "/s/b")
}

// The hold does not block automerge: merging needs no tmux, so a held supervisor
// whose PR is mergeable still merges, with its target gone and nothing launched.
func TestHeldSupervisorStillMergesAMergeablePR(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	mergedPR := strings.Replace(automergeEligiblePR(), `"state":"OPEN"`, `"state":"MERGED"`, 1)
	script := automergeFirstPassScript()
	script = append(script, automergeGreenRecheckScript()...)
	script = append(script,
		scriptedCall{out: "Merged pull request #42 (o/r)"},
		scriptedCall{out: mergedPR},                               // the post-merge refetch
		scriptedCall{out: "https://example/pr/42#issuecomment-1"}, // the attribution comment
	)
	withScriptedCommands(t, script, &calls)
	stubSessions(t, nil)
	s := targetGoneSeed()
	s.Agent = "codex"
	s.Status, s.TargetGoneTicks = "needs-input", targetGoneCap
	s.HoldReason, s.HoldDetail = reasonLaunchTargetMissing, "gone"

	if _, _, err := tick(&s); err != nil {
		t.Fatalf("tick: %v", err)
	}

	if s.AutomergeDecision != "merge" {
		t.Errorf("AutomergeDecision = %q (%q), want a merge: the hold must not block automerge", s.AutomergeDecision, s.AutomergeReason)
	}
	if n := mergeCallCount(calls); n != 1 {
		t.Errorf("gh pr merge calls = %d, want 1: %#v", n, calls)
	}
	for _, c := range calls {
		if len(c) > 1 && c[1] == "run" {
			t.Errorf("a held supervisor launched %v, want no tmux launch", c)
		}
	}
}

// A state directory that does not exist means nothing is held; one that cannot
// be listed is an error, never "none".
func TestTargetHoldsStateDirectoryEdges(t *testing.T) {
	holds, unreadable, err := TargetHolds(filepath.Join(t.TempDir(), "absent"))
	if err != nil || len(holds) != 0 || len(unreadable) != 0 {
		t.Errorf("missing dir: holds=%v unreadable=%v err=%v, want none", holds, unreadable, err)
	}
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := TargetHolds(file); err == nil {
		t.Error("a state path that is not a directory: err = nil, want the listing failure")
	}
}

// #1802: an armed supervisor with a tmux target may still launch work for a
// pull request or for an issue it closes, so `cenci run` reads it read-only.
func TestArmedTmuxSupervisor(t *testing.T) {
	stubProcessOwned(t, false)
	armed := State{
		Repo: "Owner/Repo", PR: "7", Status: "arming", UpdatedAt: time.Now(),
		LaunchSession: "cenci", LaunchSocket: "/s/cenci", ClosingIssues: []int{42},
	}
	with := func(change func(*State)) State {
		s := armed
		change(&s)
		return s
	}
	for _, tc := range []struct {
		name   string
		state  State
		repo   string
		number int
		byPR   bool
		want   TmuxClaim
	}{
		{"supervised PR", armed, "owner/repo", 7, true, TmuxClaim{PR: "7"}},
		{"closing issue", armed, "owner/repo", 42, false, TmuxClaim{PR: "7"}},
		{"paused supervisor", with(func(s *State) { s.Status = "needs-input" }), "owner/repo", 7, true, TmuxClaim{PR: "7"}},
		{"another PR", armed, "owner/repo", 8, true, TmuxClaim{}},
		{"closing issue is not the PR", armed, "owner/repo", 42, true, TmuxClaim{}},
		{"PR number is not a closing issue", armed, "owner/repo", 7, false, TmuxClaim{}},
		{"another repository", armed, "owner/other", 7, true, TmuxClaim{}},
		{"orphaned arm", with(func(s *State) { s.UpdatedAt = time.Now().Add(-time.Hour) }), "owner/repo", 7, true, TmuxClaim{}},
		{"dead supervisor", with(func(s *State) { s.Status, s.PID = "running", 2147483000 }), "owner/repo", 7, true, TmuxClaim{}},
		{"no tmux target", with(func(s *State) { s.Status, s.LaunchSession = "needs-input", "" }), "owner/repo", 7, true, TmuxClaim{}},
		{"PR never read", with(func(s *State) { s.Status, s.ClosingIssues = "needs-input", nil }), "owner/repo", 42, false, TmuxClaim{PR: "7"}},
		{"PR read, closes nothing", with(func(s *State) { s.ClosingIssues, s.AutomergePin = nil, &automergePin{} }), "owner/repo", 42, false, TmuxClaim{}},
		{"re-arm with a failed read keeps the pin", with(func(s *State) { s.ClosingIssues, s.AutomergePin = nil, &automergePin{ClosingIssues: []int{42}} }), "owner/repo", 42, false, TmuxClaim{PR: "7"}},
		{"PR never read, orphaned arm", with(func(s *State) { s.ClosingIssues, s.UpdatedAt = nil, time.Now().Add(-time.Hour) }), "owner/repo", 42, false, TmuxClaim{}},
		{"PR never read, another repository", with(func(s *State) { s.ClosingIssues = nil }), "owner/other", 42, false, TmuxClaim{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := statePath(dir, tc.state.Repo, tc.state.PR)
			writeStateFile(t, path, tc.state)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			got, err := ArmedTmuxSupervisor(dir, tc.repo, tc.number, tc.byPR)

			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Errorf("state file = %q, %v; want it unchanged", after, err)
			}
		})
	}
}

// A fresh arm records no launch session: the detached supervisor does that later.
// The state writeArmingState publishes is a claim all the same, and after a failed
// gh read what the PR closes is unknown, so it is a claim for every issue.
func TestArmedTmuxSupervisorFreshArm(t *testing.T) {
	const (
		closes42      = `{"state":"OPEN","headRefOid":"abc","baseRefName":"main","closingIssuesReferences":[{"number":42}]}`
		closesNothing = `{"state":"OPEN","headRefOid":"abc","baseRefName":"main","closingIssuesReferences":[]}`
	)
	failed := errors.New("exit status 1")
	claim := TmuxClaim{PR: "7"}
	for _, tc := range []struct {
		name   string
		view   string
		ghErr  error
		number int
		byPR   bool
		want   TmuxClaim
	}{
		{"supervised PR", closes42, nil, 7, true, claim},
		{"closing issue", closes42, nil, 42, false, claim},
		{"another issue", closes42, nil, 43, false, TmuxClaim{}},
		{"closes nothing", closesNothing, nil, 42, false, TmuxClaim{}},
		{"failed read, supervised PR", "", failed, 7, true, claim},
		{"failed read, any issue", "", failed, 42, false, claim},
		{"failed read, another PR", "", failed, 8, true, TmuxClaim{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubGh(t, tc.view, tc.ghErr)
			dir := t.TempDir()
			target := launchTarget{backend: refinerun.BackendTmux, session: "cenci", dir: "/d"}
			_, s, err := writeArmingState(Options{PR: "7", Agent: "claude"}, "owner/repo", statePath(dir, "owner/repo", "7"), target)
			if err != nil || s.Status != "arming" || s.LaunchSession != "cenci" || s.LaunchBackend != refinerun.BackendTmux {
				t.Fatalf("arming state = %q, session %q, %v; want arming with the tmux target", s.Status, s.LaunchSession, err)
			}

			got, err := ArmedTmuxSupervisor(dir, "owner/repo", tc.number, tc.byPR)

			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// #1682: a fresh Core arm is no tmux claim, whatever the PR closes.
func TestArmedTmuxSupervisorSkipsACoreArm(t *testing.T) {
	stubGh(t, "", errors.New("exit status 1"))
	dir := t.TempDir()
	target := launchTarget{backend: refinerun.BackendHerdr, endpoint: "/run/core.sock", dir: "/d"}
	_, s, err := writeArmingState(Options{PR: "7", Agent: "claude"}, "owner/repo", statePath(dir, "owner/repo", "7"), target)
	if err != nil || s.Status != "arming" || s.LaunchBackend != refinerun.BackendHerdr {
		t.Fatalf("arming state = %q backend %q, %v; want an arming Core state", s.Status, s.LaunchBackend, err)
	}
	for _, byPR := range []bool{true, false} {
		got, err := ArmedTmuxSupervisor(dir, "owner/repo", 7, byPR)
		if err != nil || got != (TmuxClaim{}) {
			t.Errorf("byPR=%v claim = %+v, %v; want none", byPR, got, err)
		}
	}
}

// The claim's PR goes into a `cenci babysit stop` command, so a state whose PR is
// not a number counts as unreadable, named by its file.
func TestArmedTmuxSupervisorNonNumericPR(t *testing.T) {
	stubProcessOwned(t, false)
	dir := t.TempDir()
	writeStateFile(t, statePath(dir, "owner/repo", "7"), State{
		Repo: "owner/repo", PR: "7; true", Status: "needs-input",
		LaunchSession: "cenci", ClosingIssues: []int{42},
	})
	claim := TmuxClaim{PR: "7", Unreadable: true}
	for _, tc := range []struct {
		number int
		byPR   bool
		want   TmuxClaim
	}{
		{7, true, claim},
		{42, false, claim},
		{8, true, TmuxClaim{}},
	} {
		got, err := ArmedTmuxSupervisor(dir, "owner/repo", tc.number, tc.byPR)
		if err != nil || got != tc.want {
			t.Errorf("number %d, byPR %v: claim = %+v, %v; want %+v", tc.number, tc.byPR, got, err, tc.want)
		}
	}
}

// A state file that cannot be read may be an armed supervisor. It counts when its
// name belongs to this repository and, for a PR workflow, to this PR.
func TestArmedTmuxSupervisorUnreadableState(t *testing.T) {
	name := func(repo, pr string) string { return filepath.Base(statePath("", repo, pr)) }
	claim := TmuxClaim{PR: "7", Unreadable: true}
	for _, tc := range []struct {
		name   string
		file   string
		repo   string
		number int
		byPR   bool
		want   TmuxClaim
	}{
		{"this PR", name("owner/repo", "7"), "owner/repo", 7, true, claim},
		{"name hashed from the lower-cased repository", name("owner/repo", "7"), "Owner/Repo", 7, true, claim},
		{"any PR of the repository for an issue", name("owner/repo", "7"), "owner/repo", 42, false, claim},
		{"another PR", name("owner/repo", "7"), "owner/repo", 8, true, TmuxClaim{}},
		{"another repository", name("owner/other", "7"), "owner/repo", 7, true, TmuxClaim{}},
		{"not a state file name", "notes.json", "owner/repo", 42, false, TmuxClaim{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := ArmedTmuxSupervisor(dir, tc.repo, tc.number, tc.byPR)
			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// A repair worker outlives its supervisor. It holds the issues its PR closes,
// and every issue when the states cannot say which those are.
func TestArmedTmuxSupervisorRepairWorker(t *testing.T) {
	stubProcessOwned(t, false)
	stopped := func(closing []int, pin *automergePin) State {
		return State{Repo: "owner/repo", PR: "7", Status: "stopped", ClosingIssues: closing, AutomergePin: pin}
	}
	held := TmuxClaim{PR: "7", Worker: true}
	for _, tc := range []struct {
		name  string
		state any // a State, raw file content, or nil for no file
		want  TmuxClaim
	}{
		{"no state file", nil, held},
		{"unreadable state", "{", held},
		{"PR never read", stopped(nil, nil), held},
		{"pinned closing issue", stopped(nil, &automergePin{ClosingIssues: []int{42}}), held},
		{"latest closing issue", stopped([]int{42}, &automergePin{}), held},
		{"closes another issue", stopped(nil, &automergePin{ClosingIssues: []int{43}}), TmuxClaim{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := statePath(dir, "owner/repo", "7")
			switch s := tc.state.(type) {
			case State:
				writeStateFile(t, path, s)
			case string:
				writeStrictFile(t, dir, filepath.Base(path), s, 0o600)
			}
			got, err := ArmedTmuxSupervisor(dir, "owner/repo", 42, false, 7)
			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// closingIssuesCall is the one read made for a repair PR of owner/repo that no
// state file describes (#2060).
func closingIssuesCall(pr string) []string {
	return []string{"pr", "view", pr, "--repo", "owner/repo", "--json", "closingIssuesReferences"}
}

// With the opt-in, a repair PR with no state holds the issue unless a complete
// GitHub reply proves that the PR does not close it.
func TestArmedTmuxSupervisorWithGitHubNoState(t *testing.T) {
	const closes43 = `{"closingIssuesReferences":[{"number":43}]}`
	held := TmuxClaim{PR: "7", Worker: true}
	for _, tc := range []struct {
		name  string
		reply string
		ghErr error
		want  TmuxClaim
	}{
		{"closes the issue", `{"closingIssuesReferences":[{"number":42}]}`, nil, held},
		{"closes only another issue", closes43, nil, TmuxClaim{}},
		{"closes nothing", `{"closingIssuesReferences":[]}`, nil, TmuxClaim{}},
		{"gh fails after a non-matching reply", closes43, errors.New("exit status 1"), held},
		{"no list", `{}`, nil, held},
		{"null list", `{"closingIssuesReferences":null}`, nil, held},
		{"invalid JSON", `{"closingIssuesReferences":[`, nil, held},
		{"reference without a number", `{"closingIssuesReferences":[{}]}`, nil, held},
		{"null reference", `{"closingIssuesReferences":[null]}`, nil, held},
		{"unnumbered reference beside another issue", `{"closingIssuesReferences":[{"number":43},{}]}`, nil, held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubGh(t, tc.reply, tc.ghErr)

			got, err := ArmedTmuxSupervisorWithGitHub(t.TempDir(), "owner/repo", 42, false, 7)

			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
			if want := [][]string{closingIssuesCall("7")}; !reflect.DeepEqual(*calls, want) {
				t.Errorf("gh calls = %v, want %v", *calls, want)
			}
		})
	}
}

// A state file of the PR, readable or not, decides alone: the opt-in asks GitHub
// nothing.
func TestArmedTmuxSupervisorWithGitHubKnownState(t *testing.T) {
	stubProcessOwned(t, false)
	stopped := func(closing []int, pin *automergePin) State {
		return State{Repo: "owner/repo", PR: "7", Status: "stopped", ClosingIssues: closing, AutomergePin: pin}
	}
	held := TmuxClaim{PR: "7", Worker: true}
	for _, tc := range []struct {
		name  string
		state any // a State or raw file content
		want  TmuxClaim
	}{
		{"unreadable state", "{", held},
		{"PR never read", stopped(nil, nil), held},
		{"closes the issue", stopped([]int{42}, &automergePin{}), held},
		{"closes another issue", stopped(nil, &automergePin{ClosingIssues: []int{43}}), TmuxClaim{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubGh(t, `{"closingIssuesReferences":[]}`, nil)
			dir := t.TempDir()
			path := statePath(dir, "owner/repo", "7")
			switch s := tc.state.(type) {
			case State:
				writeStateFile(t, path, s)
			case string:
				writeStrictFile(t, dir, filepath.Base(path), s, 0o600)
			}

			got, err := ArmedTmuxSupervisorWithGitHub(dir, "owner/repo", 42, false, 7)

			if err != nil || got != tc.want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, tc.want)
			}
			if len(*calls) != 0 {
				t.Errorf("gh calls = %v, want none", *calls)
			}
		})
	}
}

// Worktree reclaim calls without the opt-in and must never reach GitHub.
func TestArmedTmuxSupervisorWithoutOptInNeverAsksGitHub(t *testing.T) {
	calls := stubGh(t, `{"closingIssuesReferences":[]}`, nil)

	got, err := ArmedTmuxSupervisor(t.TempDir(), "owner/repo", 42, false, 7)

	if want := (TmuxClaim{PR: "7", Worker: true}); err != nil || got != want {
		t.Errorf("claim = %+v, %v; want %+v", got, err, want)
	}
	if len(*calls) != 0 {
		t.Errorf("gh calls = %v, want none", *calls)
	}
}

// Leftover PRs are read in ledger order until one holds the issue.
func TestArmedTmuxSupervisorWithGitHubSeveralRepairPRs(t *testing.T) {
	replies := map[string]string{
		"7": `{"closingIssuesReferences":[{"number":43}]}`,
		"9": `{"closingIssuesReferences":[{"number":42}]}`,
	}
	for _, tc := range []struct {
		name      string
		repairPRs []int
		calls     [][]string
	}{
		{"the second PR closes the issue", []int{7, 9}, [][]string{closingIssuesCall("7"), closingIssuesCall("9")}},
		{"the first hold ends the reads", []int{9, 7}, [][]string{closingIssuesCall("9")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			original := execGh
			execGh = func(args ...string) (string, string, error) {
				calls = append(calls, args)
				return replies[args[2]], "", nil
			}
			t.Cleanup(func() { execGh = original })

			got, err := ArmedTmuxSupervisorWithGitHub(t.TempDir(), "owner/repo", 42, false, tc.repairPRs...)

			if want := (TmuxClaim{PR: "9", Worker: true}); err != nil || got != want {
				t.Errorf("claim = %+v, %v; want %+v", got, err, want)
			}
			if !reflect.DeepEqual(calls, tc.calls) {
				t.Errorf("gh calls = %v, want %v", calls, tc.calls)
			}
		})
	}
}

// A leftover entry that does not match does not hide an armed supervisor whose
// PR closes the issue.
func TestArmedTmuxSupervisorWithGitHubKeepsSupervisorClaim(t *testing.T) {
	stubProcessOwned(t, false)
	calls := stubGh(t, `{"closingIssuesReferences":[{"number":43}]}`, nil)
	dir := t.TempDir()
	writeStateFile(t, statePath(dir, "owner/repo", "8"), State{
		Repo: "owner/repo", PR: "8", Status: "arming", UpdatedAt: time.Now(),
		LaunchSession: "cenci", LaunchSocket: "/s/cenci", ClosingIssues: []int{42},
	})

	got, err := ArmedTmuxSupervisorWithGitHub(dir, "owner/repo", 42, false, 7)

	if want := (TmuxClaim{PR: "8"}); err != nil || got != want {
		t.Errorf("claim = %+v, %v; want %+v", got, err, want)
	}
	if want := [][]string{closingIssuesCall("7")}; !reflect.DeepEqual(*calls, want) {
		t.Errorf("gh calls = %v, want %v", *calls, want)
	}
}

// An arm with a --state-dir of its own is recorded under the default directory,
// so the reader that only knows the default one finds it.
func TestArmedTmuxSupervisorRecordedStateDir(t *testing.T) {
	e := newArmEnv(t)
	if _, err := e.arm(); err != nil {
		t.Fatal(err)
	}
	def, err := stateDir("")
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, want TmuxClaim, wantErr bool) {
		t.Helper()
		got, err := ArmedTmuxSupervisor("", "o/r", 42, true)
		if got != want || (err != nil) != wantErr {
			t.Errorf("%s: claim = %+v, %v; want %+v, error %v", what, got, err, want, wantErr)
		}
	}
	check("recorded", TmuxClaim{PR: "42", CustomDir: true}, false)

	moved := e.dir + ".moved"
	if err := os.Rename(e.dir, moved); err != nil {
		t.Fatal(err)
	}
	check("a recorded directory that is gone", TmuxClaim{}, false)
	if err := os.WriteFile(e.dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("a recorded directory that cannot be listed", TmuxClaim{}, true)

	records, err := filepath.Glob(filepath.Join(def, stateDirsName, "*"))
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %v, %v; want one", records, err)
	}
	if err := os.WriteFile(records[0], []byte("relative"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("a record that is not an absolute path", TmuxClaim{}, true)
}

// A state directory that does not exist holds nothing; one that cannot be listed
// is an error, never "none".
func TestArmedTmuxSupervisorStateDirectoryEdges(t *testing.T) {
	got, err := ArmedTmuxSupervisor(filepath.Join(t.TempDir(), "absent"), "owner/repo", 7, true)
	if err != nil || got != (TmuxClaim{}) {
		t.Errorf("missing dir: claim = %+v, %v; want none", got, err)
	}
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ArmedTmuxSupervisor(file, "owner/repo", 7, true); err == nil {
		t.Error("a state path that is not a directory: err = nil, want the listing failure")
	}
}

// The pre-step is for ticks that are counting target-gone failures or held: a
// healthy tick (no count, no hold) makes no has-session probe and never switches,
// even with the recorded target gone and the enrolled session live. The twin
// differs only in TargetGoneTicks, so the guard is the one thing under test.
func TestHealthyTickMakesNoLaunchTargetProbeAndNeverSwitches(t *testing.T) {
	for _, tc := range []struct {
		name       string
		goneTicks  int
		wantSwitch bool
	}{
		{"healthy tick", 0, false},
		{"counting tick", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := trustedTmuxSocket(t)
			cenciSock := filepath.Join(filepath.Dir(sock), "cenci")
			withEnrollment(t, `{"repo":"O/R","mode":"eligible-automerge","agent":"claude","session":"main"}`)
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
			probes := stubSessions(t, map[string]bool{cenciSock + "|main": true})
			s := targetGoneSeed()
			s.LaunchSession, s.LaunchSocket = "old", "/s/old"
			s.TargetGoneTicks, s.HoldReason = tc.goneTicks, ""

			done := captureAllStdout(t)
			_, _, err := tick(&s)
			out := done()

			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			switched := strings.Contains(out, "launch target switched")
			if switched != tc.wantSwitch {
				t.Errorf("switch logged = %v, want %v:\n%s", switched, tc.wantSwitch, out)
			}
			if tc.wantSwitch {
				if s.LaunchSession != "main" || s.LaunchSocket != cenciSock {
					t.Errorf("recorded target = %q on %q, want main on %q", s.LaunchSession, s.LaunchSocket, cenciSock)
				}
				return
			}
			if len(*probes) != 0 {
				t.Errorf("has-session probes = %v, want none on a healthy tick", *probes)
			}
			if s.LaunchSession != "old" || s.LaunchSocket != "/s/old" {
				t.Errorf("recorded target = %q on %q, want it unchanged (old on /s/old)", s.LaunchSession, s.LaunchSocket)
			}
		})
	}
}

// A held supervisor whose tick fails for a reason that is not the target (here a
// gh outage) is still held and still needs-input, but it backs off like any
// failing tick instead of re-polling at the armed interval, and the launch-target
// counters do not move. A tick that fails because the target is gone keeps the
// armed interval (P16, TestLaunchTargetGoneIsBoundedThenHeldThenResumesWithoutReset).
func TestHeldTickThatFailsForAnotherReasonBacksOff(t *testing.T) {
	e := newCICapEnv(t, ciCapMerged())
	viewFails := 1
	serve := execGh
	execGh = func(args ...string) (string, string, error) {
		if viewFails > 0 && len(args) > 1 && args[0] == "pr" && args[1] == "view" {
			viewFails--
			return "", "gh: outage", errors.New("exit status 1")
		}
		return serve(args...)
	}
	e.seed(State{
		Status: "needs-input", TargetGoneTicks: targetGoneCap,
		HoldReason: reasonLaunchTargetMissing, HoldDetail: "gone",
	})

	done := captureAllStdout(t)
	err := e.run()
	done()

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	failed := e.after(0)
	if failed.Status != "needs-input" || failed.HoldReason != reasonLaunchTargetMissing || failed.HoldDetail != "gone" || failed.TargetGoneTicks != targetGoneCap {
		t.Errorf("after the failed tick: status=%q holdReason=%q holdDetail=%q targetGoneTicks=%d, want the hold kept and needs-input",
			failed.Status, failed.HoldReason, failed.HoldDetail, failed.TargetGoneTicks)
	}
	if want := []time.Duration{120 * time.Second}; !slices.Equal(e.sleeps, want) {
		t.Errorf("waits = %v, want %v: the armed interval doubled, not re-polled", e.sleeps, want)
	}
	if e.attempts != 0 {
		t.Errorf("has-session probes = %d, want none: the tick failed before the launch target pre-step", e.attempts)
	}
}

// A probe error on a held tick decides nothing about the target, so the hold
// stays, but it is no longer invisible: one stderr line per tick. The counting
// phase stays quiet.
func TestLaunchTargetProbeErrorWhileHeldIsReported(t *testing.T) {
	for _, tc := range []struct {
		name     string
		held     bool
		wantLine bool
	}{
		{"held", true, true},
		{"counting", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			withCommands(t, []string{openPR(), ciCapGreen, `[]`, `[]`}, &calls)
			tmuxHasSession = func(string, string) (bool, error) { return false, errors.New("tmux timed out") }
			s := targetGoneSeed()
			s.TargetGoneTicks = 1
			if tc.held {
				s.Status, s.TargetGoneTicks = "needs-input", targetGoneCap
				s.HoldReason, s.HoldDetail = reasonLaunchTargetMissing, "gone"
			}

			done := captureStderr(t)
			_, _, err := tick(&s)
			out := done()

			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			const want = "babysit: PR #42 launch target probe failed, keeping the hold: tmux timed out\n"
			if got := strings.Count(out, want); tc.wantLine && got != 1 || !tc.wantLine && strings.Contains(out, "launch target probe failed") {
				t.Errorf("stderr %q: probe-failure lines = %d, want present=%v exactly once", out, got, tc.wantLine)
			}
			if tc.held && (s.HoldReason != reasonLaunchTargetMissing || s.TargetGoneTicks != targetGoneCap) {
				t.Errorf("holdReason=%q targetGoneTicks=%d, want the hold kept: a probe error decides nothing", s.HoldReason, s.TargetGoneTicks)
			}
		})
	}
}

// P12: the hold reaches the status summary.
func TestStatusRepoReportsTheHold(t *testing.T) {
	dir := t.TempDir()
	stubProcessOwned(t, false)
	s := State{PR: "42", Status: "needs-input", HoldReason: reasonLaunchTargetMissing, HoldDetail: `session "work" on /s/a is gone`}
	writeStateFile(t, statePath(dir, "o/r", "42"), s)

	got, err := StatusRepo("o/r", "42", dir)

	if err != nil {
		t.Fatalf("StatusRepo: %v", err)
	}
	if got.HoldReason != "launch target missing" || got.HoldDetail != `session "work" on /s/a is gone` {
		t.Errorf("StatusRepo hold = %q / %q, want the state's reason and detail", got.HoldReason, got.HoldDetail)
	}
}
