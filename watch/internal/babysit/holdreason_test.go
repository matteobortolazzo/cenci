package babysit

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// #1713 P3, P4, P30, P41: the supervisor records why it is waiting, in the words it
// already logs, in four display-only fields (waitReason, waitDetail, clearCommand,
// waitReasonSupport). Nothing here may change a gate, a budget or the polling.

const (
	attemptsOne   = "merge-repair attempts: 1/3"
	resetPR42     = "cenci babysit reset 42"
	resolvePrefix = "cenci babysit resolve 42 "
)

// holdTickWithSeams runs one tick of s with whatever seams the test installed
// (withCommands and, optionally, stubPanes) and returns what it printed and the
// tick's error.
func holdTickWithSeams(t *testing.T, s *State) (stdout string, err error) {
	t.Helper()
	done := captureStdout(t)
	_, _, err = tick(s)
	return done(), err
}

func conflictEpisodeState() State {
	return State{
		PR: "42", Repo: "o/r", Agent: "codex", IntervalSeconds: 300, CurrentDelaySeconds: 300,
		LastHeadSHA: "abc", LaunchSession: "work", LaunchDir: "/repo/root",
		ConflictRepairSHA: "abc", ConflictFixAttempts: 1,
	}
}

// AC P3: each of the eight non-launch merge-repair causes records the words its site
// logs, plus the attempts, and the recorded reason is path-free.
func TestHoldReason_EachMergeRepairCauseRecordsItsLoggedWordsAndTheAttempts(t *testing.T) {
	failingInventory := errors.New(`read the pane inventory of tmux session "work": no server running on /tmp/tmux-1000/default`)
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T) (State, []string)
		// seams installs what withCommands would otherwise reset (the pane
		// inventory, the command seam); it runs after withCommands.
		seams      func(t *testing.T)
		wantReason string
		wantDetail string
		// wantLogged is text the tick printed (or recorded as the automerge reason)
		// at the same site: the recorded reason must be what the log says.
		wantLogged string
		wantErr    bool
	}{
		{
			name: "local-mode hold",
			arrange: func(t *testing.T) (State, []string) {
				localModeConfig(t, "off", "claude")
				s := conflictEpisodeState()
				s.Agent = "claude"
				return s, []string{conflictingOpenPR("abc"), ciCapGreen}
			},
			wantReason: "local mode off",
			wantDetail: attemptsOne,
		},
		{
			name: "PR view unreadable",
			arrange: func(t *testing.T) (State, []string) {
				return conflictEpisodeState(), nil
			},
			// The fleet switch is on, so the log names the read failure itself
			// rather than the kill-switch reason that would replace it.
			seams:      func(t *testing.T) { withFleetAutomergeEnabled(t, true) },
			wantReason: "PR view unreadable",
			wantDetail: attemptsOne,
			wantLogged: "automerge PR #42 held: PR view unreadable (",
			wantErr:    true,
		},
		{
			name: "checks unreadable",
			arrange: func(t *testing.T) (State, []string) {
				return conflictEpisodeState(), []string{conflictingOpenPR("abc")}
			},
			seams:      func(t *testing.T) { withFleetAutomergeEnabled(t, true) },
			wantReason: "CI checks unreadable",
			wantDetail: attemptsOne,
			wantLogged: "automerge PR #42 held: CI checks unreadable (",
			wantErr:    true,
		},
		{
			name: "unknown head SHA",
			arrange: func(t *testing.T) (State, []string) {
				s := conflictEpisodeState()
				s.ConflictRepairSHA = ""
				return s, []string{conflictingOpenPR(""), ciCapGreen, `[]`, `[]`}
			},
			wantReason: "has merge conflicts but its head commit SHA is unknown; not opening a new merge-repair window",
			wantDetail: attemptsOne,
			wantLogged: "PR #42 has merge conflicts but its head commit SHA is unknown; not opening a new merge-repair window",
		},
		{
			name: "unreadable pane inventory",
			arrange: func(t *testing.T) (State, []string) {
				return conflictEpisodeState(), []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}
			},
			seams:      func(t *testing.T) { stubPanes(t, func(int) (string, error) { return "", failingInventory }) },
			wantReason: `workflow launch failed (read the pane inventory of tmux session "work")`,
			wantDetail: attemptsOne,
			wantErr:    true,
		},
		{
			name: "live or unknown-owner worker pane",
			arrange: func(t *testing.T) (State, []string) {
				return conflictEpisodeState(), []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}
			},
			seams:      func(t *testing.T) { stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root"))) },
			wantReason: "repair already dispatched or merge-repair window 42-merge-repair is still running, no new window opened",
			wantDetail: attemptsOne,
			wantLogged: "repair already dispatched or merge-repair window 42-merge-repair is still running, no new window opened",
		},
		{
			name: "attempt cap reached",
			arrange: func(t *testing.T) (State, []string) {
				s := conflictEpisodeState()
				s.ConflictFixAttempts = fixCap
				return s, []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}
			},
			wantReason: "merge repair retry cap reached",
			wantDetail: "merge-repair attempts: 3/3",
		},
		{
			name: "launch failure",
			arrange: func(t *testing.T) (State, []string) {
				return conflictEpisodeState(), []string{conflictingOpenPR("def"), ciCapGreen, `[]`, `[]`}
			},
			seams: func(*testing.T) {
				command = func(string, ...string) ([]byte, error) { return []byte("boom"), errors.New("exit status 1") }
			},
			wantReason: "workflow launch failed (launch merge-repair)",
			wantDetail: attemptsOne,
			wantErr:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, responses := tc.arrange(t)
			var calls [][]string
			withCommands(t, responses, &calls)
			if tc.seams != nil {
				tc.seams(t)
			}
			s.WaitReason, s.WaitDetail, s.ClearCommand = "stale reason", "stale detail", "stale command"

			stdout, err := holdTickWithSeams(t, &s)

			if (err != nil) != tc.wantErr {
				t.Fatalf("tick err = %v, want error: %v", err, tc.wantErr)
			}
			if s.WaitReason != tc.wantReason {
				t.Errorf("WaitReason = %q, want %q", s.WaitReason, tc.wantReason)
			}
			if s.WaitDetail != tc.wantDetail {
				t.Errorf("WaitDetail = %q, want %q", s.WaitDetail, tc.wantDetail)
			}
			if tc.wantLogged != "" && !strings.Contains(stdout, tc.wantLogged) {
				t.Errorf("stdout = %q, want the supervisor log to carry %q", stdout, tc.wantLogged)
			}
			for _, field := range []string{s.WaitReason, s.WaitDetail, s.ClearCommand} {
				if strings.Contains(field, "/tmp/") || strings.Contains(field, "/repo/root") {
					t.Errorf("recorded wait field %q names a host path", field)
				}
			}
			if tc.name == "local-mode hold" && s.AutomergeReason != tc.wantReason {
				t.Errorf("AutomergeReason = %q, want the same words %q", s.AutomergeReason, tc.wantReason)
			}
		})
	}
}

// P3 for the capacity site: a full host records the refusal as logged, with the
// merge-repair attempts only for the merge-repair kind.
func TestHoldReason_CapacityRefusedRecordsTheLoggedRefusalAndTheKind(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantReason string
		wantDetail string
	}{
		{"merge-repair", "concurrency cap reached; merge-repair waits for capacity", "merge-repair attempts: 0/3"},
		{"ci-repair", "concurrency cap reached; ci-repair waits for capacity", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := repairCaseByName(t, tc.name)
			h := newCapHarness(t, 1)
			h.seedImplement(1)
			s := c.state
			s.WaitReason, s.WaitDetail = "stale reason", "stale detail"

			_, out := h.tick(&s, c.responses)

			if s.WaitReason != tc.wantReason {
				t.Errorf("WaitReason = %q, want %q", s.WaitReason, tc.wantReason)
			}
			if s.WaitDetail != tc.wantDetail {
				t.Errorf("WaitDetail = %q, want %q", s.WaitDetail, tc.wantDetail)
			}
			if s.ClearCommand != "" {
				t.Errorf("ClearCommand = %q, want none: a capacity wait clears itself", s.ClearCommand)
			}
			if !strings.Contains(out, "concurrency cap reached; "+tc.name+" waits for capacity") {
				t.Errorf("stdout = %q, want the log line the recorded reason repeats", out)
			}
		})
	}
}

// P4: every needs-input cause records the command that clears it, and the order of
// causes is fixed: launch target, head move, untrusted, actor-held, branch update,
// CI cap, merge cap, needs-human keys. With no known cause the PR is merged by hand.
func TestHoldReason_NeedsInputRecordsItsClearCommand(t *testing.T) {
	head := &headMoveHold{HeadSHA: "def", Nonce: "n", RaisedAt: time.Now()}
	for _, tc := range []struct {
		name        string
		state       State
		wantReason  string // exact, or a prefix when wantPrefix is set
		wantPrefix  bool
		wantDetail  string
		wantCommand string
	}{
		{
			name:        "launch target missing",
			state:       State{PR: "42", Status: "needs-input", HoldReason: reasonLaunchTargetMissing, HoldDetail: "session gone", HeadMoveHold: head},
			wantReason:  "launch target missing",
			wantDetail:  "",
			wantCommand: "cenci babysit reset 42 --session <name> --tmux-socket <path>",
		},
		{
			name: "Core outage",
			state: State{PR: "42", Status: "needs-input", HoldReason: reasonCoreOutage, LaunchBackend: refinerun.BackendHerdr,
				HoldDetail: "ci-repair was not started: no Herdr Core is running; next: herdr-core server start"},
			wantReason:  "Herdr Core is not available",
			wantCommand: "herdr-core server start",
		},
		{
			name:        "no Core endpoint",
			state:       State{PR: "42", Status: "needs-input", HoldReason: noCoreEndpointReason("42"), LaunchBackend: refinerun.BackendHerdr},
			wantReason:  "no Herdr Core endpoint recorded; run cenci babysit reset 42 --backend herdr",
			wantCommand: "cenci babysit reset 42 --backend herdr",
		},
		{
			name:        "no launch target recorded",
			state:       State{PR: "42", Status: "needs-input", HoldReason: noLaunchTargetReason("42")},
			wantReason:  "no launch target recorded; run cenci babysit reset 42 --backend herdr",
			wantCommand: "cenci babysit reset 42 --backend herdr",
		},
		{
			name:        "head moved during untrusted review",
			state:       State{PR: "42", Status: "needs-input", HeadMoveHold: head, HeldUntrustedKeys: []string{"discussion:9"}},
			wantReason:  "head moved during untrusted review launch: the PR head is now def; review every change up to def, then run `cenci babysit resolve 42 head:def`",
			wantCommand: resolvePrefix + "head:def",
		},
		{
			name:        "untrusted keys held",
			state:       State{PR: "42", Status: "needs-input", HeldUntrustedKeys: []string{"discussion:9", "discussion:10"}, ActorHeldKeys: map[string]string{"comment:1": "bot"}},
			wantReason:  "untrusted feedback held for a write-access human",
			wantPrefix:  true,
			wantCommand: resolvePrefix + "discussion:9",
		},
		{
			name:        "resolution held for an unauthorized actor",
			state:       State{PR: "42", Status: "needs-input", ActorHeldKeys: map[string]string{"comment:5": "bot", "comment:2": ""}, CIRepairPaused: true},
			wantReason:  "resolution held for an unauthorized actor",
			wantPrefix:  true,
			wantCommand: resolvePrefix + "comment:2",
		},
		{
			name:        "branch update unsupported",
			state:       State{PR: "42", Status: "needs-input", BranchUpdate: &branchUpdate{Outcome: branchUpdateUnsupported, Reason: "fork"}, CIRepairPaused: true},
			wantReason:  "input needed: branch update unsupported (fork); update the PR branch yourself, then cenci babysit reset 42 re-arms the branch update",
			wantCommand: resetPR42,
		},
		{
			name:        "CI retry cap",
			state:       State{PR: "42", Status: "needs-input", CIRepairPaused: true, FixAttempts: 3, ConflictNotifiedSHA: "abc"},
			wantReason:  "CI retry cap reached",
			wantDetail:  "ci-repair attempts: 3/3",
			wantCommand: resetPR42,
		},
		{
			name:        "merge repair retry cap",
			state:       State{PR: "42", Status: "needs-input", ConflictNotifiedSHA: "abc", ConflictFixAttempts: 3},
			wantReason:  "merge repair retry cap reached",
			wantDetail:  "merge-repair attempts: 3/3",
			wantCommand: resetPR42,
		},
		{
			name:        "no known cause",
			state:       State{PR: "42", Status: "needs-input"},
			wantReason:  "needs-input",
			wantCommand: "merge by hand",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.state
			s.WaitReason, s.WaitDetail, s.ClearCommand = "stale reason", "stale detail", "stale command"

			recordNeedsInput(&s)

			if tc.wantPrefix {
				if !strings.HasPrefix(s.WaitReason, tc.wantReason) {
					t.Errorf("WaitReason = %q, want prefix %q", s.WaitReason, tc.wantReason)
				}
			} else if s.WaitReason != tc.wantReason {
				t.Errorf("WaitReason = %q, want %q", s.WaitReason, tc.wantReason)
			}
			if s.WaitDetail != tc.wantDetail {
				t.Errorf("WaitDetail = %q, want %q", s.WaitDetail, tc.wantDetail)
			}
			if s.ClearCommand != tc.wantCommand {
				t.Errorf("ClearCommand = %q, want %q", s.ClearCommand, tc.wantCommand)
			}
		})
	}
}

// The launch-target hold's detail names the host tmux socket. WaitDetail is a field
// the daemon relays into a sandbox as it is, so recordNeedsInput never copies the
// detail into it: shownHold keeps showing the hold's own HoldDetail to a host reader.
func TestHoldReason_TheLaunchTargetDetailNeverReachesWaitDetail(t *testing.T) {
	const socket = "/run/user/1000/tmux-1000/cenci"
	s := State{PR: "42", Status: "needs-input", HoldReason: reasonLaunchTargetMissing, HoldDetail: `tmux session "cenci" on ` + socket + " is gone"}

	recordNeedsInput(&s)

	if s.WaitReason != reasonLaunchTargetMissing || s.ClearCommand != "cenci babysit reset 42 --session <name> --tmux-socket <path>" {
		t.Errorf("wait = {%q, %q}, want the launch-target reason and its recovery", s.WaitReason, s.ClearCommand)
	}
	if strings.Contains(s.WaitDetail, socket) || s.WaitDetail != "" {
		t.Errorf("WaitDetail = %q, want it empty: it must never carry the host socket", s.WaitDetail)
	}
	reason, detail := shownHold(&s)
	if reason != reasonLaunchTargetMissing || !strings.Contains(detail, socket) {
		t.Errorf("shownHold = {%q, %q}, want the hold's own reason and detail for a host reader", reason, detail)
	}
}

// P182: no hold, detail or clear command of a Core-armed supervisor suggests a
// tmux reset, whichever hold it is in.
func TestHoldReason_NoCoreHoldSuggestsATmuxReset(t *testing.T) {
	head := &headMoveHold{HeadSHA: "def", Nonce: "n", RaisedAt: time.Now()}
	failing, green, conflicting := failingResponses(), greenResponses(), conflictingResponses()
	blockedReceipt := func(h *coreHost) {
		s := outstandingReviewState()
		s.LaunchBackend, s.LaunchSession, s.LaunchSocket = refinerun.BackendHerdr, "", ""
		s.LaunchEndpoint, s.LaunchDir = coreSocketPath, capRepoDir
		h.state = s
	}
	for _, tc := range []struct {
		name      string
		edit      func(h *coreHost)
		responses []string
		down      bool
		full      bool
		// receipt serves a blocked review receipt over two ticks.
		receipt bool
		// want is the prefix of the WaitReason that proves the case's hold was entered.
		want string
	}{
		{name: "outage", edit: func(*coreHost) {}, responses: failing, down: true, want: reasonCoreOutage},
		{name: "no endpoint", edit: func(h *coreHost) { h.state.LaunchEndpoint = "" }, responses: failing, want: noCoreEndpointReason("42")},
		{name: "ci retry cap", edit: func(h *coreHost) { h.state.FixAttempts = fixCap }, responses: failing, want: reasonCIRetryCap},
		{name: "merge retry cap", edit: func(h *coreHost) { h.state.ConflictRepairSHA, h.state.ConflictFixAttempts = "abc", fixCap }, responses: conflicting, want: reasonMergeRepairRetryCap},
		{name: "branch update", edit: func(h *coreHost) {
			h.state.BranchUpdate = &branchUpdate{Outcome: branchUpdateUnsupported, Reason: unsupportedFork}
		}, responses: green, want: "input needed: branch update unsupported"},
		{name: "head move", edit: func(h *coreHost) { h.state.HeadMoveHold = head }, responses: green, want: "head moved during untrusted review launch"},
		{name: "untrusted keys", edit: func(h *coreHost) {
			h.state.PendingKeys, h.state.HeldUntrustedKeys = []string{"comment:5"}, []string{"comment:5"}
		}, responses: []string{openPR(), ciCapGreen, `[]`, `[]`, unresolvedThreadFor(5)}, want: "untrusted feedback held"},
		{name: "actor-held keys", edit: func(h *coreHost) {
			h.state.PendingKeys, h.state.ActorHeldKeys = []string{"comment:5"}, map[string]string{"comment:5": defaultAutomationLogin}
		}, responses: []string{openPR(), ciCapGreen, `[]`, `[]`, resolvedThreadBy(5, defaultAutomationLogin, "reviewer")}, want: "resolution held for an unauthorized actor"},
		{name: "blocked review receipt", edit: blockedReceipt, responses: append(automergeOnResponses(), automergeOnResponses()...), receipt: true, want: "the review worker reported blocked or failed"},
		{name: "capacity wait", edit: func(*coreHost) {}, responses: failing, full: true, want: "concurrency cap reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreSupervisor(t)
			stubCoreRun(t, h, answerLaunched)
			if tc.down {
				stubReadiness(t, coreDown)
			}
			if tc.full {
				h.setConfig(`{"dispatch":{"concurrencyCap":1}}`)
				h.seedImplement(1)
			}
			tc.edit(h)

			if tc.receipt {
				withFleetAutomergeEnabled(t, true)
				var calls [][]string
				withCommands(t, tc.responses, &calls)
				serveReceipt(t, "blocked")
				done := captureStdout(t)
				tickOK(t, &h.state)
				tickOK(t, &h.state)
				done()
			} else if _, out, err := coreTick(t, &h.state, tc.responses); err != nil {
				t.Fatalf("tick: %v\n%s", err, out)
			}

			s := h.state
			if !strings.HasPrefix(s.WaitReason, tc.want) {
				t.Fatalf("WaitReason = %q, want the %s hold %q", s.WaitReason, tc.name, tc.want)
			}
			for field, value := range map[string]string{
				"HoldReason": s.HoldReason, "HoldDetail": s.HoldDetail, "WaitReason": s.WaitReason,
				"WaitDetail": s.WaitDetail, "ClearCommand": s.ClearCommand,
			} {
				if strings.Contains(value, "--session") || strings.Contains(value, "--tmux-socket") {
					t.Errorf("%s = %q suggests a tmux reset", field, value)
				}
			}
		})
	}
}

// P182: a Core arm drops the hold a missing tmux target left, so its tmux command
// never shows on it.
func TestHoldReason_ACoreArmDropsTheLeftoverTmuxHold(t *testing.T) {
	s := State{
		PR: "42", Status: "needs-input", LaunchBackend: refinerun.BackendTmux, LaunchSession: "work",
		HoldReason: reasonLaunchTargetMissing, HoldDetail: "gone; run " + recoverCommand("42"), TargetGoneTicks: targetGoneCap,
	}
	recordNeedsInput(&s)

	launchTarget{backend: refinerun.BackendHerdr, endpoint: coreSocketPath}.record(&s)

	for field, value := range map[string]string{
		"HoldReason": s.HoldReason, "HoldDetail": s.HoldDetail, "WaitReason": s.WaitReason, "ClearCommand": s.ClearCommand,
	} {
		if strings.Contains(value, "--session") || value == reasonLaunchTargetMissing {
			t.Errorf("%s = %q, want the tmux hold dropped", field, value)
		}
	}
	if s.TargetGoneTicks != 0 {
		t.Errorf("TargetGoneTicks = %d, want 0", s.TargetGoneTicks)
	}
}

// A status that is not needs-input keeps what the tick's own site recorded.
func TestHoldReason_RecordNeedsInputLeavesAnotherStatusAlone(t *testing.T) {
	s := State{PR: "42", Status: "running", CIRepairPaused: true, WaitReason: "local mode off", WaitDetail: attemptsOne}

	recordNeedsInput(&s)

	if s.WaitReason != "local mode off" || s.WaitDetail != attemptsOne || s.ClearCommand != "" {
		t.Errorf("wait = {%q, %q, %q}, want the site's record untouched", s.WaitReason, s.WaitDetail, s.ClearCommand)
	}
}

// P4 end to end: a worker that reported blocked leaves the key pending and the
// status needs-input, and the recompute at the end of the tick records the way out.
func TestHoldReason_BlockedReviewReceiptRecordsTheResolveCommand(t *testing.T) {
	withFleetAutomergeEnabled(t, true)
	var calls [][]string
	withCommands(t, append(automergeOnResponses(), automergeOnResponses()...), &calls)
	serveReceipt(t, "blocked")
	s := outstandingReviewState()

	tickOK(t, &s)
	tickOK(t, &s)

	if s.Status != "needs-input" {
		t.Fatalf("Status = %q, want needs-input", s.Status)
	}
	if !strings.HasPrefix(s.WaitReason, "the review worker reported blocked or failed") {
		t.Errorf("WaitReason = %q, want the review worker's blocked note", s.WaitReason)
	}
	if s.ClearCommand != resolvePrefix+"discussion:11" {
		t.Errorf("ClearCommand = %q, want %q", s.ClearCommand, resolvePrefix+"discussion:11")
	}
}

// P4 end to end: an exhausted merge-repair budget is needs-input after the tick and
// names the reset command whichever site recorded first.
func TestHoldReason_MergeRepairCapTickEndsWithTheResetCommand(t *testing.T) {
	s := conflictEpisodeState()
	s.ConflictFixAttempts = fixCap
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}, &calls)

	if _, err := holdTickWithSeams(t, &s); err != nil {
		t.Fatalf("tick: %v", err)
	}

	if s.Status != "needs-input" || s.WaitReason != "merge repair retry cap reached" || s.WaitDetail != "merge-repair attempts: 3/3" || s.ClearCommand != resetPR42 {
		t.Errorf("status %q wait {%q, %q, %q}, want needs-input with the merge cap and the reset command", s.Status, s.WaitReason, s.WaitDetail, s.ClearCommand)
	}
}

// P30: a tick that ends with no hold clears the recorded reason, whether the hold
// came from an earlier tick of this supervisor or from an older supervisor.
func TestHoldReason_AHoldFreeTickClearsTheRecordedWait(t *testing.T) {
	s := conflictEpisodeState()
	var calls [][]string
	withCommands(t, []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}, &calls)
	stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root")))

	if _, err := holdTickWithSeams(t, &s); err != nil {
		t.Fatalf("held tick: %v", err)
	}
	if s.WaitReason == "" || s.WaitDetail == "" {
		t.Fatalf("held tick recorded wait {%q, %q}, want a reason and the attempts", s.WaitReason, s.WaitDetail)
	}

	// The conflict is gone and the worker has ended: nothing holds the PR.
	s.ClearCommand = "stale command"
	var calls2 [][]string
	withCommands(t, quietResponses(), &calls2)
	if _, err := holdTickWithSeams(t, &s); err != nil {
		t.Fatalf("hold-free tick: %v", err)
	}

	if s.WaitReason != "" || s.WaitDetail != "" || s.ClearCommand != "" {
		t.Errorf("wait after a hold-free tick = {%q, %q, %q}, want all three cleared", s.WaitReason, s.WaitDetail, s.ClearCommand)
	}
}

// P41: the fields are display-only. tickWithSettings clears them before it reads
// anything, so a preset-versus-unset comparison could never differ; instead each
// scenario pins what the tick decides (status, delay, automerge decision and reason,
// attempts) as literals, so a gate or budget that started to depend on the recorded
// wait, or a change to what the tick decides, fails here by value. Source-level,
// TestHoldReason_DisplayOnlyFieldsAreReadOnlyByTheirOwners pins who may read them.
func TestHoldReason_TheRecordedWaitNeverChangesWhatATickDecides(t *testing.T) {
	type decided struct {
		terminal            bool
		delay               time.Duration
		status              string
		currentDelaySeconds int64
		decision, reason    string
		attempts            int
	}
	noop := func(*testing.T) {}
	liveWorker := func(t *testing.T) { stubPanes(t, panesAlways(paneRowOf("42-merge-repair", false, "/repo/root"))) }
	paused := quietState()
	paused.CIRepairPaused, paused.Status, paused.FixAttempts = true, "needs-input", fixCap
	atCap := conflictEpisodeState()
	atCap.ConflictFixAttempts = fixCap
	conflictResponses := []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}
	for _, tc := range []struct {
		name      string
		base      State
		responses []string
		arrange   func(*testing.T)
		want      decided
	}{
		{"quiet green tick", quietState(), quietResponses(), noop,
			decided{false, 2 * time.Minute, "running", 120, "held", "automerge disabled (fleet config)", 0}},
		{"conflict with a live worker", conflictEpisodeState(), conflictResponses, liveWorker,
			decided{false, 5 * time.Minute, "running", 300, "held", "automerge disabled (fleet config)", 1}},
		{"conflict at the attempt cap", atCap, conflictResponses, noop,
			decided{false, 5 * time.Minute, "needs-input", 300, "held", "automerge disabled (fleet config)", fixCap}},
		{"CI repair paused and CI now green", paused, quietResponses(), noop,
			decided{false, 2 * time.Minute, "running", 120, "held", "automerge disabled (fleet config)", 0}},
	} {
		for _, preset := range []bool{false, true} {
			name := tc.name
			if preset {
				name += " with a stale wait recorded"
			}
			t.Run(name, func(t *testing.T) {
				s := tc.base
				if preset {
					s.WaitReason, s.WaitDetail, s.ClearCommand = "local mode off", "merge-repair attempts: 3/3", "cenci babysit reset 42"
					s.WaitReasonSupport = true
				}
				var calls [][]string
				withCommands(t, tc.responses, &calls)
				tc.arrange(t)
				done := captureStdout(t)
				terminal, delay, err := tick(&s)
				_ = done()
				if err != nil {
					t.Fatalf("tick: %v", err)
				}
				got := decided{terminal, delay, s.Status, s.CurrentDelaySeconds, s.AutomergeDecision, s.AutomergeReason, s.ConflictFixAttempts}
				if got != tc.want {
					t.Errorf("tick decided %+v, want %+v", got, tc.want)
				}
			})
		}
	}
}

// P41, source level: only the owners of the display-only fields read them. The
// readers are shownHold and the list row (waitreason.go, list.go); babysit.go only
// writes them (clearWait, recordWait and the Run loop's own record). A gate or
// budget that read WaitReason, WaitDetail or ClearCommand would show up here as a
// read in another file. Selector writes (`.WaitReason = ...`) and the State field
// declarations are not reads.
func TestHoldReason_DisplayOnlyFieldsAreReadOnlyByTheirOwners(t *testing.T) {
	owners := map[string]bool{"waitreason.go": true, "list.go": true}
	field := regexp.MustCompile(`\.(WaitReason|WaitDetail|ClearCommand)\b(\s*=[^=]|\s*,[^=]*=[^=])?`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || owners[name] {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "//") {
				continue
			}
			for _, m := range field.FindAllStringSubmatch(line, -1) {
				if m[2] == "" {
					t.Errorf("%s:%d reads .%s outside waitreason.go and list.go: %s", name, i+1, m[1], strings.TrimSpace(line))
				}
			}
		}
	}
}

// The supervisor publishes WaitReasonSupport like WakeSupport: the running one sets
// it, so a reader tells "no hold" from "a supervisor that predates hold reasons".
// Startup also records the needs-input cause a restarted supervisor already holds,
// replacing a stale record, and a failed tick records the failing read.
func TestHoldReason_RunPublishesSupportAndRecordsTheStartupHold(t *testing.T) {
	dir := t.TempDir()
	seed := State{
		PR: "42", Repo: "o/r", Agent: "claude", CIStatus: "failing",
		CIRepairPaused: true, FixAttempts: fixCap, CICapNotified: true, Status: "needs-input",
		WaitReason: "local mode off", WaitDetail: "stale", ClearCommand: "stale",
	}
	if err := save(statePath(dir, "o/r", "42"), seed); err != nil {
		t.Fatal(err)
	}
	var atFirstTick *State
	originalCommand, originalExecGh := command, execGh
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
	t.Cleanup(func() { command, execGh = originalCommand, originalExecGh })

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute, Once: true}); err == nil {
		t.Fatal("Run: want the stubbed gh failure to surface")
	}

	if atFirstTick == nil {
		t.Fatal("the first tick never ran")
	}
	if !atFirstTick.WaitReasonSupport {
		t.Error("state at the first tick lacks WaitReasonSupport, want the running supervisor to publish it")
	}
	if atFirstTick.WaitReason != "CI retry cap reached" || atFirstTick.ClearCommand != resetPR42 {
		t.Errorf("startup wait = {%q, %q}, want the CI cap and its reset command (the stale record is replaced)", atFirstTick.WaitReason, atFirstTick.ClearCommand)
	}
	// A failed tick backs off (status retrying, unchanged by #1713), so the row
	// says what failed rather than the cap it also holds.
	final := load(statePath(dir, "o/r", "42"))
	if final.Status != "retrying" || final.WaitReason != "PR view unreadable" || final.WaitDetail != "" || final.ClearCommand != "" {
		t.Errorf("after the failed tick status %q wait {%q, %q, %q}, want retrying with the failing read", final.Status, final.WaitReason, final.WaitDetail, final.ClearCommand)
	}
}

// A tick that fails at a site that records no wait of its own (here the unreadable
// review comments) still leaves the row a reason instead of `retrying | hold: -`:
// Run records the status word `retrying`, no invented prose and no error text. The
// next tick that ends with no hold clears it again (P30).
func TestHoldReason_AFailedTickAtAnUnwiredSiteStillRecordsAReason(t *testing.T) {
	dir := t.TempDir()
	seed := State{PR: "42", Repo: "o/r", Agent: "claude", IntervalSeconds: 300, CurrentDelaySeconds: 300, WaitReason: "local mode off", WaitDetail: "stale", ClearCommand: "stale"}
	if err := save(statePath(dir, "o/r", "42"), seed); err != nil {
		t.Fatal(err)
	}
	commentsFail := true
	originalCommand, originalExecGh := command, execGh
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
			return openPR(), "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "checks":
			return ciCapGreen, "", nil
		case len(args) > 1 && args[0] == "api" && strings.Contains(args[1], "/pulls/42/comments"):
			if commentsFail {
				return "", "gh: HTTP 502 for /home/dev/secret/path", errors.New("exit status 1")
			}
			return `[]`, "", nil
		case len(args) > 1 && args[0] == "api":
			return `[]`, "", nil
		}
		return "", "", nil
	}
	t.Cleanup(func() { command, execGh = originalCommand, originalExecGh })
	opts := Options{PR: "42", Agent: "claude", StateDir: dir, Interval: 5 * time.Minute, Once: true}

	if err := Run(opts); err == nil {
		t.Fatal("Run: want the unreadable comments to fail the tick")
	}

	failed := load(statePath(dir, "o/r", "42"))
	if failed.Status != "retrying" {
		t.Fatalf("Status = %q, want retrying", failed.Status)
	}
	if failed.WaitReason != "retrying" || failed.WaitDetail != "" || failed.ClearCommand != "" {
		t.Errorf("wait after the failed tick = {%q, %q, %q}, want the fixed status word and nothing else", failed.WaitReason, failed.WaitDetail, failed.ClearCommand)
	}

	commentsFail = false
	if err := Run(opts); err != nil {
		t.Fatalf("Run after the comments came back: %v", err)
	}
	healthy := load(statePath(dir, "o/r", "42"))
	if healthy.Status == "retrying" || healthy.WaitReason != "" || healthy.WaitDetail != "" || healthy.ClearCommand != "" {
		t.Errorf("after a hold-free tick status %q wait {%q, %q, %q}, want the record cleared", healthy.Status, healthy.WaitReason, healthy.WaitDetail, healthy.ClearCommand)
	}
}

// -- StatusRepo (P7): the recorded hold and the next check reach `babysit status` --

func TestStatusRepo_ProjectsTheRecordedWaitAndTheNextCheckWhileLive(t *testing.T) {
	const repo = "o/r"
	next := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		state      State
		owned      bool
		wantReason string
		wantDetail string
		wantNext   time.Time
	}{
		{
			name:       "a recorded wait is the hold reason and detail",
			state:      State{PR: "42", PID: 4242, Status: "running", WaitReason: "local mode off", WaitDetail: attemptsOne, NextCheckAt: next},
			owned:      true,
			wantReason: "local mode off", wantDetail: attemptsOne, wantNext: next,
		},
		{
			name:       "the launch-target hold keeps its own reason and detail",
			state:      State{PR: "42", PID: 4242, Status: "needs-input", HoldReason: reasonLaunchTargetMissing, HoldDetail: "session gone", WaitReason: "other", NextCheckAt: next},
			owned:      true,
			wantReason: "launch target missing", wantDetail: "session gone", wantNext: next,
		},
		{
			name:       "a supervisor that is not live reports no next check",
			state:      State{PR: "42", PID: 4242, Status: "running", WaitReason: "local mode off", NextCheckAt: next},
			owned:      false,
			wantReason: "local mode off",
		},
		{
			name:  "no hold and no next check stay out of the status",
			state: State{PR: "42", PID: 4242, Status: "running"},
			owned: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stubProcessOwned(t, tc.owned)
			writeStateFile(t, statePath(dir, repo, "42"), tc.state)

			got, err := StatusRepo(repo, "42", dir)
			if err != nil {
				t.Fatalf("StatusRepo: %v", err)
			}
			if got.HoldReason != tc.wantReason || got.HoldDetail != tc.wantDetail {
				t.Errorf("hold = {%q, %q}, want {%q, %q}", got.HoldReason, got.HoldDetail, tc.wantReason, tc.wantDetail)
			}
			if !got.NextCheckAt.Equal(tc.wantNext) {
				t.Errorf("NextCheckAt = %v, want %v", got.NextCheckAt, tc.wantNext)
			}
		})
	}
}

// P7 on the host path, through the encoder `cenci babysit status` really prints with:
// for a live supervisor with a wait recorded the one JSON object carries the
// holdReason, holdDetail and nextCheckAt keys.
func TestStatusWith_HostJSONCarriesHoldReasonHoldDetailAndNextCheckAt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	stubProcessOwned(t, true)
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) { return "o/r\n", "", nil }
	t.Cleanup(func() { execGh = originalExecGh })
	next := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	writeStateFile(t, statePath(dir, "o/r", "42"), State{
		PR: "42", PID: 4242, Status: "running",
		WaitReason: "local mode off", WaitDetail: attemptsOne, NextCheckAt: next,
	})

	done := captureStdout(t)
	err := StatusWith("42", dir, true)
	out := done()

	if err != nil {
		t.Fatalf("StatusWith: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout %q is not one JSON object: %v", out, err)
	}
	for key, want := range map[string]string{
		"holdReason":  "local mode off",
		"holdDetail":  attemptsOne,
		"nextCheckAt": "2026-12-12T10:30:00Z",
	} {
		if got[key] != want {
			t.Errorf("%s = %v in %q, want %q", key, got[key], out, want)
		}
	}
}

// A status with no hold and no next check is byte-identical to what it was before
// these keys existed (P7, P41).
func TestStatusRepo_ANoHoldStatusIsByteIdentical(t *testing.T) {
	dir := t.TempDir()
	stubProcessOwned(t, true)
	writeStateFile(t, statePath(dir, "o/r", "42"), State{PR: "42", PID: 4242, Status: "running", FixAttempts: 1})

	st, err := StatusRepo("o/r", "42", dir)
	if err != nil {
		t.Fatalf("StatusRepo: %v", err)
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}

	const want = `{"pr":42,"repo":"o/r","status":"running","ciFixAttempts":1,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":true,"activity":"monitoring"}`
	if string(b) != want {
		t.Errorf("status JSON = %s, want %s", b, want)
	}
}

// The state file is the only place the fields live: a state written before them
// decodes to zero values (no reason, no support), which is how a reader tells an old
// supervisor from one that recorded no hold.
func TestHoldReason_AStateWithoutTheFieldsDecodesToNone(t *testing.T) {
	var s State
	if err := json.Unmarshal([]byte(`{"pr":"42","status":"running"}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.WaitReason != "" || s.WaitDetail != "" || s.ClearCommand != "" || s.WaitReasonSupport {
		t.Errorf("wait fields of an old state = {%q, %q, %q, %v}, want zero values", s.WaitReason, s.WaitDetail, s.ClearCommand, s.WaitReasonSupport)
	}
	b, err := json.Marshal(State{PR: "42"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"waitReason", "waitDetail", "clearCommand", "waitReasonSupport"} {
		if strings.Contains(string(b), key) {
			t.Errorf("empty state JSON %s carries %q, want the additive field omitted", b, key)
		}
	}
}

// The arming parent's record does not attest to its child, so it clears the support
// flag next to WakeSupport.
func TestHoldReason_TheArmingParentDoesNotPublishSupport(t *testing.T) {
	dir := t.TempDir()
	seed := State{PR: "42", Repo: "o/r", Agent: "claude", WaitReasonSupport: true, WakeSupport: true}
	if err := save(statePath(dir, "o/r", "42"), seed); err != nil {
		t.Fatal(err)
	}
	var atStart *State
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	t.Setenv("CENCI_SANDBOX", "")
	originalCommand, originalExecGh := command, execGh
	originalSession, originalStart := currentTmuxSession, startSupervisor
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
		return openPR(), "", nil
	}
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	startSupervisor = func(*exec.Cmd) error {
		s := load(statePath(dir, "o/r", "42"))
		atStart = &s
		return nil
	}
	t.Cleanup(func() {
		command, execGh, currentTmuxSession, startSupervisor = originalCommand, originalExecGh, originalSession, originalStart
	})

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: time.Minute}); err != nil {
		t.Fatalf("Run (arm): %v", err)
	}

	if atStart == nil {
		t.Fatal("the arming parent never reached startSupervisor")
	}
	if atStart.WaitReasonSupport || atStart.WakeSupport {
		t.Errorf("parent record support = {wait %v, wake %v}, want both cleared", atStart.WaitReasonSupport, atStart.WakeSupport)
	}
}
