package babysit

// #2046: a Core-armed supervisor launches its branch writers through `cenci run`
// on Herdr Core. These tests drive real ticks over a real ledger and a real run
// store whose Core and process probes are fakes (coreHost), with runCenci
// answering as `cenci run` would.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// coreRun is one `cenci run` the fake received, with the ledger entry its
// --reservation named at that moment.
type coreRun struct {
	env, args []string
	entry     capacity.Entry
}

func (r coreRun) flag(name string) string {
	if i := slices.Index(r.args, name); i >= 0 && i+1 < len(r.args) {
		return r.args[i+1]
	}
	return ""
}

type coreAnswer func(h *coreHost, r coreRun) (stdout, stderr string, err error)

// stubCoreRun replaces the runCenci seam with answer and returns what it got.
func stubCoreRun(t *testing.T, h *coreHost, answer coreAnswer) *[]coreRun {
	t.Helper()
	var runs []coreRun
	previous := runCenci
	runCenci = func(env []string, _ string, args ...string) (string, string, error) {
		r := coreRun{env: env, args: slices.Clone(args)}
		for _, e := range h.entries() {
			if e.HolderID == r.flag("--reservation") {
				r.entry = e
			}
		}
		runs = append(runs, r)
		return answer(h, r)
	}
	t.Cleanup(func() { runCenci = previous })
	return &runs
}

const otherLaunch = "fedcba9876543210fedcba9876543210"

// startRun writes the confirmed run record `cenci run` would write for r under
// launchID, so the store reads that worker from the fake Core.
func (h *coreHost) startRun(r coreRun, launchID string, confirm bool) {
	h.t.Helper()
	h.key = refinerun.Key{Repo: capRepo, Issue: 42, Workflow: r.args[1]}
	res, err := h.store.Reserve(context.Background(), h.key, refinerun.Launch{
		LauncherPID: 4242, LauncherStart: "1000", Backend: refinerun.BackendHerdr, Socket: coreSocketPath, LaunchID: launchID,
	})
	if err != nil || res.State != refinerun.Fresh {
		h.t.Fatalf("Reserve = %v, %v", res.State, err)
	}
	if !confirm {
		return
	}
	if err := h.store.Confirm(h.key, launchID, res.Record.Generation, refinerun.Placement{Address: coreAddress}); err != nil {
		h.t.Fatal(err)
	}
}

// coreJSON is what launchCore reads of `cenci run --json`: an unknown run explains
// itself in recovery only, which is null for the others.
func coreJSON(state string) string {
	recovery := "null"
	if state == "unknown" {
		// As long as the real recovery of a finished, unproven terminal.
		recovery = `"the terminal named \"42-ci-repair-0123abcd\" has finished but its run is not proven over: run this command again, and if it is still unknown remove the finished terminal with herdr-core rm t1 against the Core the run was launched on (set HC_SOCKET to it first), then run this command again"`
	}
	return `{"state":"` + state + `","recovery":` + recovery + "}\n"
}

func shellErr(script string) error { return exec.Command("sh", "-c", script).Run() }

func answerLaunched(h *coreHost, r coreRun) (string, string, error) {
	// An attention launch is untracked: no record, and only the address printed.
	if r.args[1] == "babysit-attention" {
		return coreAddress + "\n", "", nil
	}
	h.startRun(r, r.entry.LaunchID, true)
	return coreJSON("launched"), "", nil
}

// newCoreSupervisor is coreHost with a Core-armed state.
func newCoreSupervisor(t *testing.T) *coreHost {
	t.Helper()
	h := newCoreHost(t)
	h.state = coreState()
	return h
}

// coreTick runs one tick over the gh script and returns the calls, the output and
// the tick's error.
func coreTick(t *testing.T, s *State, responses []string) (calls [][]string, stdout string, err error) {
	t.Helper()
	withCommands(t, responses, &calls)
	done := captureStdout(t)
	_, _, err = tick(s)
	return calls, done(), err
}

func failingResponses() []string { return []string{openPR(), ciCapFailing, `[]`, `[]`} }

func greenResponses() []string { return []string{openPR(), ciCapGreen, `[]`, `[]`} }

func conflictingResponses() []string {
	return []string{conflictingOpenPR("abc"), ciCapGreen, `[]`, `[]`}
}

const newComment = `[{"id":7,"updated_at":"2026-01-02T00:00:00Z","user":{"login":"reviewer"}}]`

func behindFailingPR() string {
	return `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"abc","baseRefOid":"base",` +
		`"mergeable":"MERGEABLE","mergeStateStatus":"BEHIND","url":"https://example/pr/42","closingIssuesReferences":[]}`
}

// AC: one launch identity for each branch writer, in the ledger entry and in the
// `cenci run` it is handed to.
func TestCoreLaunch_EveryBranchWriterCarriesOneLaunchIdentity(t *testing.T) {
	launchID := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for _, tc := range []struct {
		workflow  string
		responses []string
	}{
		{"ci-repair", failingResponses()},
		{"merge-repair", conflictingResponses()},
		{"babysit-review", []string{openPR(), `[]`, newComment, `[]`, unresolvedThreadFor(7)}},
	} {
		t.Run(tc.workflow, func(t *testing.T) {
			h := newCoreSupervisor(t)
			runs := stubCoreRun(t, h, answerLaunched)
			t.Setenv("HC_SOCKET", "/run/other.sock")

			if _, out, err := coreTick(t, &h.state, tc.responses); err != nil {
				t.Fatalf("tick: %v\n%s", err, out)
			}

			if len(*runs) != 1 {
				t.Fatalf("cenci run calls = %d, want 1", len(*runs))
			}
			r := (*runs)[0]
			key := refinerun.Key{Repo: capRepo, Issue: 42, Workflow: tc.workflow}
			e := r.entry
			if e.Socket != capacity.CoreSocket || e.Window != key.TerminalName() || !launchID.MatchString(e.LaunchID) || string(e.Kind) != tc.workflow {
				t.Errorf("entry = %+v, want a Core entry named %s with a 32-hex launch ID", e, key.TerminalName())
			}
			if !e.LaunchMarked || e.UnitDay != "" {
				t.Errorf("entry = %+v, want it launch-marked with no quota unit", e)
			}
			// #2130: the entry names the recorded endpoint, not this process's Core.
			if e.CoreEndpoint != coreSocketPath {
				t.Errorf("entry coreEndpoint = %q, want the recorded %q", e.CoreEndpoint, coreSocketPath)
			}
			agent := "codex"
			if tc.workflow == "merge-repair" {
				agent = "claude"
			}
			for flag, want := range map[string]string{
				"--agent": agent, "--backend": "herdr", "--dir": capRepoDir, "--repo": capRepo, "--reservation": e.HolderID,
			} {
				if got := r.flag(flag); got != want || e.HolderID == "" {
					t.Errorf("%s = %q, want %q (args %q)", flag, got, want, r.args)
				}
			}
			if r.args[0] != "run" || r.args[1] != tc.workflow || !strings.HasPrefix(r.args[2], "42") {
				t.Errorf("args = %q, want run %s 42...", r.args, tc.workflow)
			}
			if !slices.Contains(r.args, "--json") || r.args[len(r.args)-1] != "--unattended" {
				t.Errorf("args = %q, want --json and a final --unattended", r.args)
			}
			if got := r.flag("--model"); (got == "opus") != (tc.workflow == "merge-repair") {
				t.Errorf("--model = %q for %s", got, tc.workflow)
			}
			if slices.Contains(r.args, "--session") || slices.Contains(r.args, "--tmux-socket") {
				t.Errorf("args = %q, want no tmux flag", r.args)
			}
			var sockets []string
			for _, kv := range r.env {
				if strings.HasPrefix(kv, "HC_SOCKET=") {
					sockets = append(sockets, kv)
				}
			}
			if !slices.Equal(sockets, []string{"HC_SOCKET=" + coreSocketPath}) {
				t.Errorf("HC_SOCKET entries = %q, want only the recorded endpoint", sockets)
			}
		})
	}
}

// #2130: the ledger takes only a clean path, so a recorded endpoint that is
// absolute but not clean is stored cleaned.
func TestCoreLaunch_AnUncleanRecordedEndpointIsStoredClean(t *testing.T) {
	h := newCoreSupervisor(t)
	h.state.LaunchEndpoint = "/run/x/..//core.sock"
	runs := stubCoreRun(t, h, answerLaunched)

	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil {
		t.Fatalf("tick: %v\n%s", err, out)
	}

	if len(*runs) != 1 {
		t.Fatalf("cenci run calls = %d, want 1", len(*runs))
	}
	if got := (*runs)[0].entry.CoreEndpoint; got != coreSocketPath {
		t.Errorf("entry coreEndpoint = %q, want %q", got, coreSocketPath)
	}
}

// AC: what the `cenci run` result and the run evidence decide: the attempt, the
// slot and whether the next writer is blocked.
func TestCoreLaunch_ResultDecidesAttemptSlotAndNextWriter(t *testing.T) {
	exitThree, exitOne, killed := shellErr("exit 3"), shellErr("exit 1"), shellErr("kill -9 $$")
	for _, tc := range []struct {
		name            string
		answer          coreAnswer
		attempts        int
		kept, wantErr   bool
		nextTickBlocked bool
	}{
		{"launched", answerLaunched, 1, true, false, true},
		{"exit 3", func(h *coreHost, _ coreRun) (string, string, error) {
			h.byName = herdr.Present
			return "", "post-spawn setup failed", exitThree
		}, 1, true, false, true},
		{"active", func(*coreHost, coreRun) (string, string, error) { return coreJSON("active"), "", nil }, 0, false, false, false},
		{"starting", func(*coreHost, coreRun) (string, string, error) { return coreJSON("starting"), "", nil }, 0, false, false, false},
		{"unknown with a row for the launch ID", func(h *coreHost, r coreRun) (string, string, error) {
			h.startRun(r, r.entry.LaunchID, true)
			return coreJSON("unknown"), "", exitOne
		}, 1, true, false, true},
		{"unknown with no row", func(*coreHost, coreRun) (string, string, error) {
			return coreJSON("unknown"), "", exitOne
		}, 0, false, true, false},
		{"unknown with a row for another launch ID only", func(h *coreHost, r coreRun) (string, string, error) {
			// The other launch's record is written once; it holds the name from then on.
			if _, err := os.Stat(h.runs); errors.Is(err, os.ErrNotExist) {
				h.startRun(r, otherLaunch, true)
			}
			return coreJSON("unknown"), "", exitOne
		}, 0, false, true, false},
		{"unreadable output with no row", func(*coreHost, coreRun) (string, string, error) {
			return "boom", "usage", exitOne
		}, 0, false, true, false},
		{"killed", func(h *coreHost, _ coreRun) (string, string, error) {
			h.byName = herdr.Present
			return "", "", killed
		}, 1, true, false, true},
		{"never started", func(*coreHost, coreRun) (string, string, error) {
			return "", "", errCenciNotStarted
		}, 0, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreSupervisor(t)
			runs := stubCoreRun(t, h, tc.answer)

			calls, out, err := coreTick(t, &h.state, []string{behindFailingPR(), ciCapFailing, newComment, `[]`, unresolvedThreadFor(7)})

			if (err != nil) != tc.wantErr {
				t.Fatalf("tick err = %v, want error %v\n%s", err, tc.wantErr, out)
			}
			// The output alone: the error is cut short of the command where it is kept.
			if strings.HasPrefix(tc.name, "unknown") && (!strings.Contains(out, "herdr-core rm t1") || tc.wantErr && !strings.Contains(h.state.WaitDetail, "herdr-core rm t1")) {
				t.Errorf("stdout = %q WaitDetail = %q, want the recovery line", out, h.state.WaitDetail)
			}
			if h.state.FixAttempts != tc.attempts {
				t.Errorf("FixAttempts = %d, want %d\n%s", h.state.FixAttempts, tc.attempts, out)
			}
			if got := h.entries(); (len(got) == 1) != tc.kept || len(got) > 1 {
				t.Errorf("entries = %+v, want the slot kept %v\n%s", got, tc.kept, out)
			}
			if len(*runs) != 1 {
				t.Errorf("cenci run calls this tick = %d, want 1\n%s", len(*runs), out)
			}
			if slices.ContainsFunc(calls, func(c []string) bool { return strings.Contains(strings.Join(c, " "), "isInMergeQueue") }) {
				t.Errorf("a branch update started on the tick of a repair: %q", calls)
			}
			if !tc.wantErr && h.state.ReviewLaunch != nil {
				t.Errorf("ReviewLaunch = %+v, want no review worker on this tick", h.state.ReviewLaunch)
			}

			h.advance(refinerun.CoreLaunchGrace)
			before := len(*runs)
			_, out, _ = coreTick(t, &h.state, []string{openPR(), ciCapFailing, `[]`, `[]`, unresolvedThreadFor(7)})
			if blocked := len(*runs) == before; blocked != tc.nextTickBlocked {
				t.Errorf("next writer blocked = %v, want %v\n%s", blocked, tc.nextTickBlocked, out)
			}
		})
	}
}

// The merge-repair and review sites count a started worker and no blocked one.
func TestCoreLaunch_EverySiteCountsAStartedWorkerAndNoBlockedOne(t *testing.T) {
	for _, state := range []string{"launched", "active", "unknown"} {
		started := state == "launched"
		answer := func(h *coreHost, r coreRun) (string, string, error) {
			if started {
				return answerLaunched(h, r)
			}
			return coreJSON(state), "", map[string]error{"unknown": shellErr("exit 1")}[state]
		}
		t.Run("merge-repair "+state, func(t *testing.T) {
			h := newCoreSupervisor(t)
			stubCoreRun(t, h, answer)
			if _, out, err := coreTick(t, &h.state, conflictingResponses()); (err != nil) != (state == "unknown") {
				t.Fatalf("tick: %v\n%s", err, out)
			}
			if got := h.state.ConflictFixAttempts; (got == 1) != started {
				t.Errorf("ConflictFixAttempts = %d, want counted %v", got, started)
			}
			if got := h.entries(); (len(got) == 1) != started {
				t.Errorf("entries = %+v, want kept %v", got, started)
			}
			if got := h.state.WaitReason; state == "active" && got != "another run holds this PR on Herdr Core; no new worker was started" {
				t.Errorf("WaitReason = %q, want the other run named", got)
			}
			if state == "unknown" {
				refused := h.state.WaitDetail
				stubCoreRun(t, h, answerLaunched)
				_, _, err := coreTick(t, &h.state, conflictingResponses())
				if err != nil || !strings.Contains(refused, "herdr-core rm t1") || h.state.WaitDetail != "" {
					t.Errorf("err %v, recovery %q then %q, want it recorded and cleared by the launch", err, refused, h.state.WaitDetail)
				}
			}
		})
		t.Run("babysit-review "+state, func(t *testing.T) {
			h := newCoreSupervisor(t)
			stubCoreRun(t, h, answer)
			if _, out, err := coreTick(t, &h.state, []string{openPR(), `[]`, newComment, `[]`, unresolvedThreadFor(7)}); (err != nil) != (state == "unknown") {
				t.Fatalf("tick: %v\n%s", err, out)
			}
			if got := h.state.WaitDetail; strings.Contains(got, "herdr-core rm t1") != (state == "unknown") {
				t.Errorf("WaitDetail = %q, want the recovery only for a refused launch", got)
			}
			if got := h.state.LaunchedKeys; (len(got) == 1) != started || (h.state.ReviewLaunch != nil) != started {
				t.Errorf("LaunchedKeys = %q ReviewLaunch = %+v, want recorded %v", got, h.state.ReviewLaunch, started)
			}
		})
	}
}

// stubReadiness answers the Core check and returns the sockets it was asked for.
func stubReadiness(t *testing.T, answer herdr.CoreReadiness) *[]string {
	t.Helper()
	var asked []string
	previous := coreReadiness
	coreReadiness = func(_ context.Context, socket string) herdr.CoreReadiness {
		asked = append(asked, socket)
		return answer
	}
	t.Cleanup(func() { coreReadiness = previous })
	return &asked
}

var coreDown = herdr.CoreReadiness{State: herdr.CoreUnavailable, Reason: "no Herdr Core is running", Next: "herdr-core server start"}

// P82: an outage spends nothing, says how to recover and retries with the capped
// doubling delay, while the rest of the tick still runs.
func TestCoreOutage_SpendsNothingShowsTheReasonAndBacksOff(t *testing.T) {
	h := newCoreSupervisor(t)
	runs := stubCoreRun(t, h, answerLaunched)
	asked := stubReadiness(t, coreDown)

	for _, want := range []int64{1800, 3600, 3600} {
		h.state.FixAttempts = 1
		calls, out, err := coreTick(t, &h.state, []string{openPR(), ciCapFailing, newComment, `[]`, unresolvedThreadFor(7)})
		if err != nil {
			t.Fatalf("tick: %v\n%s", err, out)
		}
		if h.state.CurrentDelaySeconds != want {
			t.Errorf("delay = %ds, want %ds", h.state.CurrentDelaySeconds, want)
		}
		if !slices.ContainsFunc(calls, func(c []string) bool { return strings.Contains(strings.Join(c, " "), "pulls/42/comments") }) {
			t.Errorf("review feedback was not read: %q", calls)
		}
		if !strings.Contains(out, "backing off") {
			t.Errorf("stdout = %q, want the outage backoff line", out)
		}
	}

	s := h.state
	if len(*runs) != 0 || s.FixAttempts != 1 || len(h.entries()) != 0 || len(h.waits()) != 0 {
		t.Errorf("runs %d attempts %d entries %+v waits %+v, want nothing spent", len(*runs), s.FixAttempts, h.entries(), h.waits())
	}
	if s.HoldReason != "Herdr Core is not available" || s.Status != "needs-input" || s.WaitReason != s.HoldReason {
		t.Errorf("hold = %q wait = %q status %q, want the outage hold", s.HoldReason, s.WaitReason, s.Status)
	}
	if !strings.HasSuffix(s.HoldDetail, "no Herdr Core is running; next: herdr-core server start") || s.ClearCommand != "herdr-core server start" {
		t.Errorf("detail = %q clear = %q, want the readiness step", s.HoldDetail, s.ClearCommand)
	}
	if s.AutomergeDecision == "" {
		t.Error("no automerge decision recorded")
	}
	// Once per tick, whatever the number of workers wanted, on the recorded socket.
	if !slices.Equal(*asked, []string{coreSocketPath, coreSocketPath, coreSocketPath}) {
		t.Errorf("readiness asked %q, want the recorded endpoint once per tick", *asked)
	}

	// Core is back: the hold is gone and the repair launches.
	stubReadiness(t, herdr.CoreReadiness{State: herdr.CoreReady, Allows: true})
	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil {
		t.Fatalf("tick: %v\n%s", err, out)
	}
	if h.state.HoldReason != "" || h.state.FixAttempts != 2 || h.state.CurrentDelaySeconds != h.state.IntervalSeconds {
		t.Errorf("after recovery: hold %q attempts %d delay %d", h.state.HoldReason, h.state.FixAttempts, h.state.CurrentDelaySeconds)
	}
}

// liveRun launches one ci-repair and returns the host with the worker running.
func liveRun(t *testing.T) (*coreHost, *[]coreRun) {
	t.Helper()
	h := newCoreSupervisor(t)
	runs := stubCoreRun(t, h, answerLaunched)
	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil || len(*runs) != 1 {
		t.Fatalf("first tick: %v, %d runs\n%s", err, len(*runs), out)
	}
	h.advance(refinerun.CoreLaunchGrace)
	return h, runs
}

// P81, P186: no second writer while the run is active or unknown, and a status of
// done proves nothing.
func TestCoreWorker_ALiveRunBlocksTheNextWriter(t *testing.T) {
	for name, change := range map[string]func(h *coreHost){
		"active":                          func(*coreHost) {},
		"unknown: Core silent":            func(h *coreHost) { h.terminal = herdr.Unreachable },
		"done status with a live process": func(h *coreHost) { h.status = "done" },
	} {
		t.Run(name, func(t *testing.T) {
			h, runs := liveRun(t)
			change(h)

			_, out, err := coreTick(t, &h.state, conflictingResponses())

			if err != nil || len(*runs) != 1 || h.state.ConflictFixAttempts != 0 {
				t.Errorf("err %v, runs %d, conflict attempts %d; want no second writer\n%s", err, len(*runs), h.state.ConflictFixAttempts, out)
			}
			if !strings.Contains(out, "ci-repair") || !strings.Contains(out, "capacity ledger") {
				t.Errorf("stdout = %q, want the held writer named", out)
			}
			if !h.state.RepairWorkerLive {
				t.Error("RepairWorkerLive = false with the worker held")
			}
		})
	}
}

// P81: a launch that is still starting blocks the next writer.
func TestCoreWorker_AStartingRunBlocksTheNextWriter(t *testing.T) {
	h := newCoreSupervisor(t)
	h.running = true
	exitOne := shellErr("exit 1")
	runs := stubCoreRun(t, h, func(h *coreHost, r coreRun) (string, string, error) {
		h.startRun(r, r.entry.LaunchID, false)
		return coreJSON("unknown"), "", exitOne
	})
	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil {
		t.Fatalf("first tick: %v\n%s", err, out)
	}
	h.advance(refinerun.CoreLaunchGrace)
	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil || len(*runs) != 1 {
		t.Errorf("err %v, runs %d; want no second writer while starting\n%s", err, len(*runs), out)
	}
}

// P85: a finished terminal Core still lists no longer blocks once its exit is
// proven.
func TestCoreWorker_AProvenFinishedTerminalDoesNotBlock(t *testing.T) {
	h, runs := liveRun(t)
	h.finished, h.termState = true, "finished"
	stubCoreRun(t, h, func(h *coreHost, r coreRun) (string, string, error) {
		*runs = append(*runs, r)
		// The exited run's record is cleared, as the next reservation would, so the
		// new run is read as a live one.
		if err := os.RemoveAll(h.runs); err != nil {
			h.t.Fatal(err)
		}
		h.finished, h.termState = false, ""
		return answerLaunched(h, r)
	})

	if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil {
		t.Fatalf("tick: %v\n%s", err, out)
	}

	if len(*runs) != 2 || h.state.FixAttempts != 2 {
		t.Errorf("runs %d attempts %d, want the next repair launched", len(*runs), h.state.FixAttempts)
	}
}

// P86: a terminal that opened without a confirmable run record counts as started
// and stays blocking past the launch grace.
func TestCoreWorker_AnUnconfirmedTerminalCountsAsStartedAndBlocks(t *testing.T) {
	h := newCoreSupervisor(t)
	exitThree := shellErr("exit 3")
	runs := stubCoreRun(t, h, func(h *coreHost, _ coreRun) (string, string, error) {
		h.byName = herdr.Present
		return "", "", exitThree
	})
	for range 3 {
		if _, out, err := coreTick(t, &h.state, failingResponses()); err != nil {
			t.Fatalf("tick: %v\n%s", err, out)
		}
		h.advance(refinerun.CoreLaunchGrace)
	}
	if len(*runs) != 1 || h.state.FixAttempts != 1 || len(h.entries()) != 1 {
		t.Errorf("runs %d attempts %d entries %+v, want one started worker", len(*runs), h.state.FixAttempts, h.entries())
	}
}

// P87: a tmux writer left from before the move to Core blocks a Core launch.
func TestCoreWorker_ALiveTmuxWriterFromBeforeTheMoveBlocks(t *testing.T) {
	h := newCoreSupervisor(t)
	runs := stubCoreRun(t, h, answerLaunched)
	p := h.permit(&State{PR: "42", Repo: capRepo, LaunchDir: capRepoDir}, "merge-repair")
	if err := h.ledger.Confirm(*p, capacity.Confirmation{Window: "42-merge-repair", Dir: capRepoDir}); err != nil {
		t.Fatal(err)
	}
	h.addWindow("", "42-merge-repair", capRepoDir, false)

	_, out, err := coreTick(t, &h.state, failingResponses())

	if err != nil || len(*runs) != 0 || h.state.FixAttempts != 0 {
		t.Errorf("err %v, runs %d, attempts %d; want the tmux writer to block\n%s", err, len(*runs), h.state.FixAttempts, out)
	}
}

// AC: a restarted supervisor over a running Core worker starts no second one.
func TestCoreWorker_ARestartStartsNoSecondWriter(t *testing.T) {
	h := newCoreSupervisor(t)
	runs := stubCoreRun(t, h, answerLaunched)
	key := refinerun.Key{Repo: capRepo, Issue: 42, Workflow: refinerun.WorkflowCIRepair}
	p := h.admitAs(capDeadLauncher, capacity.Request{
		Kind: capacity.KindCIRepair, Repo: capRepo, Ticket: 42, Branch: "feature",
		Socket: capacity.CoreSocket, Window: key.TerminalName(), Dir: capRepoDir, LaunchID: coreLaunch,
	})
	if err := h.ledger.Confirm(p, capacity.Confirmation{Socket: capacity.CoreSocket, Window: key.TerminalName(), LaunchID: coreLaunch}); err != nil {
		t.Fatal(err)
	}
	h.startRun(coreRun{args: []string{"run", "ci-repair"}}, coreLaunch, true)
	h.advance(refinerun.CoreLaunchGrace)

	_, out, err := coreTick(t, &h.state, failingResponses())

	if err != nil || len(*runs) != 0 || h.state.FixAttempts != 0 || len(h.entries()) != 1 || !strings.Contains(h.state.WaitReason, "capacity ledger") {
		t.Errorf("err %v, runs %d, attempts %d, entries %+v wait %q\n%s", err, len(*runs), h.state.FixAttempts, h.entries(), h.state.WaitReason, out)
	}
}

// P89: a green read and a cleared conflict keep the retry episodes until the
// worker's entry is gone.
func TestCoreWorker_RetryEpisodesResetOnlyAfterTheEntryIsGone(t *testing.T) {
	t.Run("green", func(t *testing.T) {
		h, _ := liveRun(t)
		if _, _, err := coreTick(t, &h.state, greenResponses()); err != nil {
			t.Fatal(err)
		}
		if h.state.FixAttempts != 1 || !h.state.RepairPending {
			t.Fatalf("attempts %d pending %v, want the episode kept", h.state.FixAttempts, h.state.RepairPending)
		}
		h.finished, h.termState = true, "finished"
		if _, _, err := coreTick(t, &h.state, greenResponses()); err != nil {
			t.Fatal(err)
		}
		if h.state.FixAttempts != 0 || h.state.RepairPending {
			t.Errorf("attempts %d pending %v, want the episode reset", h.state.FixAttempts, h.state.RepairPending)
		}
	})
	t.Run("conflict cleared", func(t *testing.T) {
		h := newCoreSupervisor(t)
		stubCoreRun(t, h, answerLaunched)
		if _, _, err := coreTick(t, &h.state, conflictingResponses()); err != nil {
			t.Fatal(err)
		}
		h.advance(refinerun.CoreLaunchGrace)
		cleared := []string{cleanOpenPR("def"), ciCapGreen, `[]`, `[]`}
		if _, _, err := coreTick(t, &h.state, cleared); err != nil {
			t.Fatal(err)
		}
		if h.state.ConflictFixAttempts != 1 {
			t.Fatalf("conflict attempts %d, want the episode kept", h.state.ConflictFixAttempts)
		}
		h.finished, h.termState = true, "finished"
		if _, _, err := coreTick(t, &h.state, cleared); err != nil {
			t.Fatal(err)
		}
		if h.state.ConflictFixAttempts != 0 {
			t.Errorf("conflict attempts %d, want the episode reset", h.state.ConflictFixAttempts)
		}
	})
}

// An unreadable ledger is an unknown writer: nothing launches and the recorded
// liveness stays what it was.
func TestCoreWorker_AnUnreadableLedgerKeepsTheRecordedLiveness(t *testing.T) {
	for _, live := range []bool{true, false} {
		h := newCoreSupervisor(t)
		runs := stubCoreRun(t, h, answerLaunched)
		h.state.RepairWorkerLive = live
		if err := os.WriteFile(filepath.Join(h.dir, "ledger.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, out, err := coreTick(t, &h.state, failingResponses())

		if err != nil || len(*runs) != 0 || h.state.RepairWorkerLive != live {
			t.Errorf("err %v, runs %d, live %v want %v\n%s", err, len(*runs), h.state.RepairWorkerLive, live, out)
		}
		if !strings.Contains(out, "cannot be read") || !strings.Contains(h.state.WaitReason, "cannot be read") {
			t.Errorf("stdout = %q wait = %q, want the unknown writer named", out, h.state.WaitReason)
		}
	}
}

// #2125: an attention launch takes no slot and writes no record, so the exit
// status of `cenci run` alone says whether a session opened.
func TestCoreAttention_ExitStatusDecidesTheNotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		sent bool
	}{
		{"exit 0", nil, true},
		{"exit 3", shellErr("exit 3"), true},
		{"killed", shellErr("kill -9 $$"), true},
		{"refused, exit 1", shellErr("exit 1"), false},
		{"usage error, exit 2", shellErr("exit 2"), false},
		{"never started", errCenciNotStarted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreSupervisor(t)
			h.state.Agent, h.state.FixAttempts = "codex", fixCap
			runs := stubCoreRun(t, h, func(*coreHost, coreRun) (string, string, error) { return "", "core said no", tc.err })
			t.Setenv("HC_SOCKET", "/run/other.sock")

			_, out, err := coreTick(t, &h.state, failingResponses())

			if (err != nil) == tc.sent {
				t.Errorf("tick err = %v, want an error only when nothing was opened\n%s", err, out)
			}
			if h.state.CICapNotified != tc.sent {
				t.Errorf("CICapNotified = %v, want %v", h.state.CICapNotified, tc.sent)
			}
			if len(*runs) != 1 || len(h.entries()) != 0 || len(h.waits()) != 0 {
				t.Fatalf("runs %d entries %+v waits %+v, want one run that takes no slot", len(*runs), h.entries(), h.waits())
			}
			r := (*runs)[0]
			want := []string{"run", "babysit-attention", "42 CI retry cap reached", "--agent", "codex", "--backend", "herdr",
				"--dir", capRepoDir, "--repo", capRepo, "--unattended"}
			if !slices.Equal(r.args, want) {
				t.Errorf("args = %q, want %q (an untracked launch takes no --reservation and no --json)", r.args, want)
			}
			if got := slices.DeleteFunc(slices.Clone(r.env), func(kv string) bool { return !strings.HasPrefix(kv, "HC_SOCKET=") }); !slices.Equal(got, []string{"HC_SOCKET=" + coreSocketPath}) {
				t.Errorf("HC_SOCKET entries = %q, want only the recorded endpoint", got)
			}
		})
	}
}

// #2125: Core down holds an unsent notice with the outage reason. A sent one asks
// Core nothing.
func TestCoreAttention_OutageHoldsOnlyAnUnsentNotice(t *testing.T) {
	sent := map[string]func(*State){
		"ci cap attention":           func(s *State) { s.CICapNotified = true },
		"merge repair cap attention": func(s *State) { s.ConflictNotifiedSHA = "abc" },
		"branch update attention":    func(s *State) { s.BranchUpdate.Notified = true },
	}
	for _, tc := range coreSites() {
		if tc.workflow != "babysit-attention" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreSupervisor(t)
			runs := stubCoreRun(t, h, answerLaunched)
			asked := stubReadiness(t, coreDown)
			s := coreState()
			tc.edit(&s)

			if _, out, err := coreTick(t, &s, tc.responses); err != nil {
				t.Fatalf("tick: %v\n%s", err, out)
			}
			if len(*runs) != 0 || !noticeUnsent(s) || s.HoldReason != reasonCoreOutage || s.Status != "needs-input" {
				t.Errorf("runs %d hold %q status %q state %+v, want the outage hold and an unsent notice", len(*runs), s.HoldReason, s.Status, s)
			}

			*asked = nil
			sent[tc.name](&s)
			if _, out, err := coreTick(t, &s, tc.responses); err != nil {
				t.Fatalf("tick: %v\n%s", err, out)
			}
			if len(*runs) != 0 || len(*asked) != 0 || s.HoldReason != "" {
				t.Errorf("runs %d readiness asked %q hold %q, want a sent notice to ask nothing", len(*runs), *asked, s.HoldReason)
			}
		})
	}
}

// The real seam keeps the streams apart, passes the environment, tells a binary
// that never ran from a failed run and bounds a hung one.
func TestDefaultRunCenci_KeepsStreamsApartAndBoundsTheRun(t *testing.T) {
	stdout, stderr, err := defaultRunCenci([]string{"X=1"}, "/bin/sh", "-c", `echo "{\"x\":$X}"; echo oops >&2`)
	var out struct{ X int }
	if err != nil || json.Unmarshal([]byte(stdout), &out) != nil || out.X != 1 || stderr != "oops\n" {
		t.Errorf("defaultRunCenci = %q, %q, %v", stdout, stderr, err)
	}
	if _, _, err := defaultRunCenci(nil, filepath.Join(t.TempDir(), "absent")); !errors.Is(err, errCenciNotStarted) {
		t.Errorf("missing binary err = %v, want errCenciNotStarted", err)
	}
	if _, _, err := defaultRunCenci(nil, "/bin/sh", "-c", "exit 3"); errors.Is(err, errCenciNotStarted) || !endedWithExitStatus(err) {
		t.Errorf("exit 3 err = %v, want an exit status", err)
	}
	previous, previousDelay := coreRunTimeout, coreRunWaitDelay
	coreRunTimeout, coreRunWaitDelay = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { coreRunTimeout, coreRunWaitDelay = previous, previousDelay })
	if _, _, err := defaultRunCenci(nil, "/bin/sh", "-c", "exec sleep 30"); err == nil || endedWithExitStatus(err) {
		t.Errorf("hung run err = %v, want one with no exit status", err)
	}
}
