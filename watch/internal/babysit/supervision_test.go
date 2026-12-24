package babysit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

// armPRView is the arm-time `gh pr view` answer: an open PR closing issue 782.
const armPRView = `{"number":42,"title":"Change","state":"OPEN","headRefName":"feature","headRefOid":"sha-1","url":"https://example/pr/42","closingIssuesReferences":[{"number":782}]}`

// armEnv isolates one host arm of o/r PR 42 (#1739): the sandbox, supervisor,
// launch-ID and handoff env vars are cleared, gh answers the repo lookup and the
// pr view, nothing is spawned (startSupervisor counts) and the confirmation wait
// is TestMain's confirming fake unless a test replaces it.
type armEnv struct {
	t       *testing.T
	dir     string
	started atomic.Int32
}

func newArmEnv(t *testing.T) *armEnv {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	t.Setenv("CENCI_LAUNCH_ID", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(envGeneration, "")
	t.Setenv(envRepo, "")
	e := &armEnv{t: t, dir: filepath.Join(t.TempDir(), "babysit")}

	originalGh, originalCommand, originalTmux := execGh, command, currentTmuxSession
	originalStart, originalAwait, originalWait := startSupervisor, awaitConfirmation, supervisionConfirmWait
	execGh = func(args ...string) (string, string, error) {
		switch {
		case len(args) > 0 && args[0] == "repo":
			return "o/r\n", "", nil
		case len(args) > 1 && args[0] == "pr" && args[1] == "view":
			return armPRView, "", nil
		}
		return "", "", fmt.Errorf("unexpected gh call: %v", args)
	}
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" {
			return []byte("/repo/root\n"), nil
		}
		return []byte(""), nil
	}
	currentTmuxSession = func() (string, error) { return "host-session", nil }
	startSupervisor = func(*exec.Cmd) error { e.started.Add(1); return nil }
	t.Cleanup(func() {
		execGh, command, currentTmuxSession = originalGh, originalCommand, originalTmux
		startSupervisor, awaitConfirmation, supervisionConfirmWait = originalStart, originalAwait, originalWait
	})
	return e
}

func (e *armEnv) opts() Options {
	return Options{PR: "42", Agent: "claude", StateDir: e.dir, Interval: time.Minute}
}

func (e *armEnv) arm() (ArmResult, error) { return Arm(e.opts()) }

func (e *armEnv) sup() *supervisionStore { return openSupervision(e.dir) }

func (e *armEnv) recordPath() string {
	return filepath.Join(e.dir, supervisionDirName, statePath("", "o/r", "42"))
}

// await replaces the confirmation wait with a fixed verdict that touches no record.
func (e *armEnv) await(w waitResult) {
	awaitConfirmation = func(*supervisionStore, string, string, int64, *exec.Cmd) waitResult { return w }
}

// realWait puts the production wait back, with a short bound.
func (e *armEnv) realWait() {
	awaitConfirmation = defaultAwaitConfirmation
	supervisionConfirmWait = 150 * time.Millisecond
}

// mkdir creates the 0700 babysit state directory the record store requires.
func (e *armEnv) mkdir() {
	e.t.Helper()
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		e.t.Fatal(err)
	}
}

// seed writes a fresh requested record owned by this process, optionally confirmed.
func (e *armEnv) seed(confirm bool) {
	e.t.Helper()
	e.mkdir()
	if _, _, err := e.sup().request("o/r", "42", originOf("", selfProc()), selfProc()); err != nil {
		e.t.Fatalf("seed request: %v", err)
	}
	if confirm {
		if err := e.sup().confirm("o/r", "42", 1, selfProc()); err != nil {
			e.t.Fatalf("seed confirm: %v", err)
		}
	}
}

func (e *armEnv) requireRecord(state string, gen int64) supervisionRecord {
	e.t.Helper()
	rec, exists, err := e.sup().read("o/r", "42")
	if err != nil || !exists {
		e.t.Fatalf("record read = (exists %v, err %v), want a record", exists, err)
	}
	if rec.State != state || rec.Generation != gen {
		e.t.Fatalf("record = %s gen %d, want %s gen %d", rec.State, rec.Generation, state, gen)
	}
	return rec
}

// P1: the record exists, hardened, with its fields before the supervisor starts,
// and the child is handed its generation and repo.
func TestArmWritesRequestedRecordBeforeStartingSupervisor(t *testing.T) {
	e := newArmEnv(t)
	const launchID = "bearer-launch-id-value"
	t.Setenv("CENCI_LAUNCH_ID", launchID)

	var seen supervisionRecord
	var dirMode, fileMode os.FileMode
	var env []string
	startSupervisor = func(cmd *exec.Cmd) error {
		e.started.Add(1)
		rec, exists, err := e.sup().read("o/r", "42")
		if err != nil || !exists {
			t.Errorf("record at spawn = (exists %v, err %v), want it written first", exists, err)
		}
		seen, env = rec, cmd.Env
		if info, err := os.Stat(filepath.Join(e.dir, supervisionDirName)); err == nil {
			dirMode = info.Mode().Perm()
		}
		if info, err := os.Stat(e.recordPath()); err == nil {
			fileMode = info.Mode().Perm()
		}
		return nil
	}

	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v; want confirmed", res, err)
	}
	if seen.State != supRequested || seen.Generation != 1 || seen.Repo != "o/r" || seen.PR != 42 {
		t.Errorf("record at spawn = %+v, want requested generation 1 for o/r#42", seen)
	}
	if want := originOf(launchID, selfProc()); seen.Origin != want {
		t.Errorf("origin = %q, want %q", seen.Origin, want)
	}
	if seen.Requester != selfProc() {
		t.Errorf("requester = %+v, want this process %+v", seen.Requester, selfProc())
	}
	if dirMode != 0o700 || fileMode != 0o600 {
		t.Errorf("modes = dir %o file %o, want 0700 and 0600", dirMode, fileMode)
	}
	for _, want := range []string{envGeneration + "=1", envRepo + "=o/r", "CENCI_BABYSIT_SUPERVISOR=1"} {
		if !slices.Contains(env, want) {
			t.Errorf("child env lacks %q", want)
		}
	}
	// #1934: the shared scrub applies to every spawn, the arm included.
	if slices.Contains(env, "CENCI_LAUNCH_ID="+launchID) {
		t.Error("child env carries the arming process's launch ID")
	}
	raw, err := os.ReadFile(e.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(launchID)) {
		t.Error("the record stores the launch ID; only its SHA-256 fingerprint may be kept")
	}
	if matches, _ := filepath.Glob(filepath.Join(e.dir, supervisionDirName, "*.tmp*")); len(matches) != 0 {
		t.Errorf("temp files left behind: %v", matches)
	}
}

// P1: with no launch ID the originating run is this process's pid and start time.
func TestArmOriginIsTheInvokingProcessWithoutALaunchID(t *testing.T) {
	e := newArmEnv(t)
	if res, err := e.arm(); err != nil || res.Outcome != OutcomeConfirmed {
		t.Fatalf("Arm = %+v, %v", res, err)
	}
	want := fmt.Sprintf("process:%d:%s", os.Getpid(), selfProc().Start)
	if rec := e.requireRecord(supConfirmed, 1); rec.Origin != want {
		t.Errorf("origin = %q, want %q", rec.Origin, want)
	}
}

// P2: a stale generation, another owner or a stopped record never moves a newer
// owner or revives a stopped supervision.
func TestSupervisionTransitionsRejectStaleReceipts(t *testing.T) {
	e := newArmEnv(t)
	e.seed(false)
	sup := e.sup()
	ownerA := selfProc()
	ownerB := procID{PID: os.Getpid() + 1, Start: "7"}

	if err := sup.confirm("o/r", "42", 2, ownerA); err == nil {
		t.Error("confirm at generation 2 over generation 1 was accepted")
	}
	if err := sup.confirm("o/r", "42", 1, ownerA); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if err := sup.confirm("o/r", "42", 1, ownerB); err == nil {
		t.Error("another owner replaced the confirmed owner")
	}
	if err := sup.stop("o/r", "42", 1, &ownerB); err == nil {
		t.Error("a stop naming another owner was accepted")
	}
	if err := sup.stop("o/r", "42", 1, &ownerA); err != nil {
		t.Fatalf("owner stop: %v", err)
	}
	if err := sup.confirm("o/r", "42", 1, ownerA); err == nil {
		t.Error("a stopped record became confirmed again")
	}
	if verdict, rec, err := sup.request("o/r", "42", originOf("", selfProc()), selfProc()); err != nil || verdict != verdictFresh || rec.Generation != 2 {
		t.Fatalf("request after stop = %v gen %d err %v, want fresh generation 2", verdict, rec.Generation, err)
	}
	if err := sup.confirm("o/r", "42", 1, ownerA); err == nil {
		t.Error("a receipt for generation 1 confirmed generation 2")
	}
	e.requireRecord(supRequested, 2)
}

// P2: the state set is closed: a record carrying any other state is unreadable.
func TestSupervisionRecordWithUnknownStateIsUnreadable(t *testing.T) {
	e := newArmEnv(t)
	e.seed(false)
	raw, err := os.ReadFile(e.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	// "stale" is reported by status only (#1798); a stored one is as unreadable as
	// any other state outside the five.
	for _, state := range []string{"owned", wantStale} {
		forged := bytes.Replace(raw, []byte(`"state":"requested"`), []byte(`"state":"`+state+`"`), 1)
		if bytes.Equal(forged, raw) {
			t.Fatal("fixture did not change the state")
		}
		if err := os.WriteFile(e.recordPath(), forged, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := e.sup().read("o/r", "42"); err == nil {
			t.Errorf("a record with state %q was read", state)
		}
	}
}

// P17: an unreadable or undecodable record refuses the arm with a path-free
// reason, leaves the file byte-identical and starts nothing.
func TestArmRefusesUnreadableRecordAndTouchesNothing(t *testing.T) {
	for name, content := range map[string]string{
		"not json":    "{not json",
		"unknown key": `{"schema":1,"extra":true}`,
		"empty":       "",
	} {
		t.Run(name, func(t *testing.T) {
			e := newArmEnv(t)
			e.seed(false)
			if err := os.WriteFile(e.recordPath(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := e.arm()
			requireRefusedUntouched(t, e, res, err, content)
		})
	}
}

func requireRefusedUntouched(t *testing.T, e *armEnv, res ArmResult, err error, want string) {
	t.Helper()
	if res.Outcome != OutcomeRefused || err == nil || !strings.Contains(err.Error(), "not armed") {
		t.Fatalf("Arm = %+v, %v; want refused and a \"not armed\" error", res, err)
	}
	if res.Reason == "" || strings.Contains(res.Reason, e.dir) || strings.Contains(err.Error(), e.dir) {
		t.Errorf("reason %q / error %q must be non-empty and path-free", res.Reason, err)
	}
	if got, rerr := os.ReadFile(e.recordPath()); rerr != nil || string(got) != want {
		t.Errorf("record = %q (%v), want it byte-identical", got, rerr)
	}
	if e.started.Load() != 0 {
		t.Error("a supervisor was started")
	}
	if _, serr := os.Stat(statePath(e.dir, "o/r", "42")); !os.IsNotExist(serr) {
		t.Errorf("a state file was written (stat err %v)", serr)
	}
}

// P18: a recorded pid held by an unrelated process (its start time differs) is not
// a live owner, so the arm proceeds with the next generation.
func TestArmIgnoresRecordedPidWhoseStartTimeDiffers(t *testing.T) {
	e := newArmEnv(t)
	e.seed(false)
	reused := procID{PID: os.Getpid(), Start: "1"}
	if selfProc().Start == reused.Start {
		t.Skip("this process really started at tick 1")
	}
	if err := e.sup().confirm("o/r", "42", 1, reused); err != nil {
		t.Fatal(err)
	}
	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 {
		t.Fatalf("Arm = %+v, %v; want confirmed generation 2 over the reused pid", res, err)
	}
	if e.started.Load() != 1 {
		t.Errorf("supervisors started = %d, want 1", e.started.Load())
	}
}

// P20: a forged record (key mismatch, foreign uid, group- or other-writable file)
// grants no control: the arm is refused as unreadable even though it names a live
// owner.
func TestForgedRecordsGrantNoControl(t *testing.T) {
	forge := map[string]func(t *testing.T, e *armEnv){
		"repo does not match its file key": func(t *testing.T, e *armEnv) {
			other := openSupervision(e.dir)
			if _, _, err := other.request("x/y", "42", originOf("", selfProc()), selfProc()); err != nil {
				t.Fatal(err)
			}
			if err := other.confirm("x/y", "42", 1, selfProc()); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(e.dir, supervisionDirName, statePath("", "x/y", "42")), e.recordPath()); err != nil {
				t.Fatal(err)
			}
		},
		"file owned by another uid": func(t *testing.T, e *armEnv) {
			e.seed(true)
			original := supervisionUID
			supervisionUID = func() int { return os.Getuid() + 1 }
			t.Cleanup(func() { supervisionUID = original })
		},
		"group-writable file": func(t *testing.T, e *armEnv) {
			e.seed(true)
			if err := os.Chmod(e.recordPath(), 0o660); err != nil {
				t.Fatal(err)
			}
		},
		"other-writable file": func(t *testing.T, e *armEnv) {
			e.seed(true)
			if err := os.Chmod(e.recordPath(), 0o602); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range forge {
		t.Run(name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			setup(t, e)
			before, err := os.ReadFile(e.recordPath())
			if err != nil {
				t.Fatal(err)
			}
			if _, _, rerr := e.sup().read("o/r", "42"); !errors.Is(rerr, errSupervisionUnreadable) {
				t.Errorf("read of the forged record = %v, want errSupervisionUnreadable", rerr)
			}
			res, aerr := e.arm()
			requireRefusedUntouched(t, e, res, aerr, string(before))
		})
	}
}

// The reported-only state and the three fixed reasons (#1798), spelled out so a
// change to either is a visible change to the status contract.
const (
	wantStale            = "stale"
	wantStaleOwner       = "owner no longer running"
	wantStaleRequester   = "requester gone or arming grace expired"
	wantStaleChild       = "child no longer running"
	probeFakePID         = 4_000_001
	probeFakeRequesterID = 4_000_010
)

// probeAnswer is a supervisionProbe fake's answer for one pid: its start time and
// whether it is alive.
type probeAnswer struct {
	start string
	alive bool
}

// probeFake is a counting supervisionProbe: pids it was given an answer for get
// that answer, every other pid goes to the real capacity.ProbeProcess.
type probeFake struct {
	mu      sync.Mutex
	calls   int
	answers map[int]probeAnswer
}

func (p *probeFake) probe(pid int) (string, bool) {
	p.mu.Lock()
	p.calls++
	answer, ok := p.answers[pid]
	p.mu.Unlock()
	if ok {
		return answer.start, answer.alive
	}
	return capacity.ProbeProcess(pid)
}

func (p *probeFake) set(pid int, answer probeAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers[pid] = answer
}

func (p *probeFake) resetCalls() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = 0
}

func (p *probeFake) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// stubSupervisionProbe installs a probeFake for the test.
func stubSupervisionProbe(t *testing.T) *probeFake {
	t.Helper()
	fake := &probeFake{answers: map[int]probeAnswer{}}
	original := supervisionProbe
	supervisionProbe = fake.probe
	t.Cleanup(func() { supervisionProbe = original })
	return fake
}

// pinSupervisionNow fixes the supervision clock at at and returns the pointer the
// test moves to advance it.
func pinSupervisionNow(t *testing.T, at time.Time) *time.Time {
	t.Helper()
	now := at
	original := supervisionNow
	supervisionNow = func() time.Time { return now }
	t.Cleanup(func() { supervisionNow = original })
	return &now
}

// seedRecordFor writes the o/r PR 42 record in state naming proc as the process
// that state judges by: the requester for requested, the child for pending and
// the owner for confirmed. A requested record's requester is proc; the other two
// states use a fixed requester so proc alone decides liveness.
func seedRecordFor(t *testing.T, e *armEnv, state string, proc procID) {
	t.Helper()
	e.mkdir()
	requester := procID{PID: probeFakeRequesterID, Start: "1"}
	if state == supRequested {
		requester = proc
	}
	sup := e.sup()
	if _, _, err := sup.request("o/r", "42", originOf("", requester), requester); err != nil {
		t.Fatalf("seed request: %v", err)
	}
	switch state {
	case supPending:
		if err := sup.spawned("o/r", "42", 1, proc); err != nil {
			t.Fatalf("seed spawned: %v", err)
		}
		if err := sup.markPending("o/r", "42", 1); err != nil {
			t.Fatalf("seed markPending: %v", err)
		}
	case supConfirmed:
		if err := sup.confirm("o/r", "42", 1, proc); err != nil {
			t.Fatalf("seed confirm: %v", err)
		}
	}
}

// writeRunningState gives o/r PR 42 a readable supervisor state file.
func writeRunningState(t *testing.T, e *armEnv) {
	t.Helper()
	if err := save(statePath(e.dir, "o/r", "42"), State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running"}); err != nil {
		t.Fatal(err)
	}
}

func requireSupervisionReport(t *testing.T, st ipc.BabysitStatus, state, reason string, gen int64) {
	t.Helper()
	if st.Supervision == nil {
		t.Fatalf("status = %+v, want a supervision key", st)
	}
	if st.Supervision.State != state || st.Supervision.Reason != reason || st.Supervision.Generation != gen {
		t.Errorf("supervision = %+v, want state %q reason %q generation %d", st.Supervision, state, reason, gen)
	}
}

// #1798 AC1-5, Edge 5: a record whose owner, requester or child is gone (or whose
// arming grace ran out) is reported as stale with the fixed reason and its
// generation, status never rewrites it, and a stale requested or pending arm with
// no state file reads stopped rather than arming.
func TestStatusReportsDeadOrExpiredSupervisionAsStale(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	proc := procID{PID: probeFakePID, Start: "5"}
	cases := []struct {
		name       string
		state      string
		answer     probeAnswer
		elapsed    time.Duration
		wantReason string
	}{
		{"confirmed owner gone", supConfirmed, probeAnswer{}, 0, wantStaleOwner},
		{"confirmed owner pid reused by another process", supConfirmed, probeAnswer{start: "99", alive: true}, 0, wantStaleOwner},
		{"pending child gone", supPending, probeAnswer{}, 0, wantStaleChild},
		{"requested requester gone", supRequested, probeAnswer{}, time.Second, wantStaleRequester},
		{"requested live requester past the arming grace", supRequested, probeAnswer{start: "5", alive: true}, armingLivenessGrace + time.Second, wantStaleRequester},
		// A live requester, so only the strict < of the grace comparison can make it stale.
		{"requested live requester exactly at the arming grace", supRequested, probeAnswer{start: "5", alive: true}, armingLivenessGrace, wantStaleRequester},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			fake := stubSupervisionProbe(t)
			now := pinSupervisionNow(t, base)
			fake.set(proc.PID, tc.answer)
			seedRecordFor(t, e, tc.state, proc)
			beside := tc.state == supConfirmed
			if beside {
				// Also exercise stale detection beside an existing state file.
				writeRunningState(t, e)
			}
			before, err := os.ReadFile(e.recordPath())
			if err != nil {
				t.Fatal(err)
			}
			*now = base.Add(tc.elapsed)

			st, err := StatusRepo("o/r", "42", e.dir)
			if err != nil {
				t.Fatalf("StatusRepo: %v", err)
			}
			requireSupervisionReport(t, st, wantStale, tc.wantReason, 1)
			if beside {
				if st.Status != "running" {
					t.Errorf("status = %q beside a state file, want the state file's running", st.Status)
				}
			} else if st.Status != "stopped" || st.SupervisorLive {
				t.Errorf("status = %q live %v with no state file, want stopped and not live", st.Status, st.SupervisorLive)
			}
			if raw, _ := json.Marshal(st); !bytes.Contains(raw, []byte(`"supervision"`)) {
				t.Errorf("status JSON %s lacks the supervision key", raw)
			}
			after, err := os.ReadFile(e.recordPath())
			if err != nil || !bytes.Equal(after, before) {
				t.Errorf("record changed by status (read err %v)", err)
			}
		})
	}
}

// #1798 AC7: a live owner, a live child and a live requester inside the grace keep
// today's reading, and with no state file an arm in flight reads arming.
func TestStatusKeepsLivenessControlsAtTheirStoredState(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	proc := procID{PID: probeFakePID, Start: "5"}
	alive := probeAnswer{start: "5", alive: true}
	cases := []struct {
		name       string
		state      string
		elapsed    time.Duration
		wantStatus string
		stateFile  bool
	}{
		{"confirmed live owner", supConfirmed, 0, "running", true},
		{"pending live child", supPending, 0, "arming", false},
		{"requested live requester inside the grace", supRequested, armingLivenessGrace - time.Second, "arming", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			fake := stubSupervisionProbe(t)
			now := pinSupervisionNow(t, base)
			fake.set(proc.PID, alive)
			seedRecordFor(t, e, tc.state, proc)
			if tc.stateFile {
				writeRunningState(t, e)
			}
			*now = base.Add(tc.elapsed)

			st, err := StatusRepo("o/r", "42", e.dir)
			if err != nil {
				t.Fatalf("StatusRepo: %v", err)
			}
			requireSupervisionReport(t, st, tc.state, "", 1)
			if st.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", st.Status, tc.wantStatus)
			}
		})
	}
}

// #1798 Edge 1: a stale record beside a readable state file keeps the state
// file's status, liveness and hold; only supervision.state and reason change.
func TestStatusStaleSupervisionBesideAStateFileChangesOnlyTheSupervisionKey(t *testing.T) {
	e := newArmEnv(t)
	stubProcessOwned(t, true)
	fake := stubSupervisionProbe(t)
	owner := procID{PID: probeFakePID, Start: "5"}
	fake.set(owner.PID, probeAnswer{start: "5", alive: true})
	seedRecordFor(t, e, supConfirmed, owner)
	held := State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running", PID: 4242, FixAttempts: 2}
	recordWait(&held, "waiting for checks", "two checks pending", "")
	if err := save(statePath(e.dir, "o/r", "42"), held); err != nil {
		t.Fatal(err)
	}

	live, err := StatusRepo("o/r", "42", e.dir)
	if err != nil {
		t.Fatalf("StatusRepo (live owner): %v", err)
	}
	requireSupervisionReport(t, live, supConfirmed, "", 1)
	if live.Status != "running" || !live.SupervisorLive || live.HoldReason != "waiting for checks" || live.CIFixAttempts != 2 {
		t.Fatalf("live reading = %+v, want a live running supervisor holding on its wait with 2 fix attempts", live)
	}

	fake.set(owner.PID, probeAnswer{})
	stale, err := StatusRepo("o/r", "42", e.dir)
	if err != nil {
		t.Fatalf("StatusRepo (gone owner): %v", err)
	}
	requireSupervisionReport(t, stale, wantStale, wantStaleOwner, 1)
	if stale.Status != live.Status || stale.SupervisorLive != live.SupervisorLive ||
		stale.HoldReason != live.HoldReason || stale.HoldDetail != live.HoldDetail ||
		stale.CIFixAttempts != live.CIFixAttempts || stale.FixCap != live.FixCap {
		t.Errorf("stale reading = %+v, live reading = %+v; only supervision may differ", stale, live)
	}
}

// #1798 Edge 3: a refused, stopped or unreadable record is reported as stored and
// is never liveness-probed.
func TestStatusNeverProbesRefusedStoppedOrUnreadableSupervision(t *testing.T) {
	cases := []struct {
		name      string
		prepare   func(t *testing.T, e *armEnv)
		wantState string
	}{
		{"refused", func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supRequested, procID{PID: probeFakePID, Start: "5"})
			if err := e.sup().refuse("o/r", "42", 1, "no free slot"); err != nil {
				t.Fatal(err)
			}
		}, supRefused},
		{"stopped", func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supConfirmed, procID{PID: probeFakePID, Start: "5"})
			if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
				t.Fatal(err)
			}
			// A stopped record with no state file is ErrNoSupervisor.
			writeRunningState(t, e)
		}, supStopped},
		{"unreadable", func(t *testing.T, e *armEnv) {
			seedRecordFor(t, e, supRequested, procID{PID: probeFakePID, Start: "5"})
			if err := os.WriteFile(e.recordPath(), []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeRunningState(t, e)
		}, "unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			fake := stubSupervisionProbe(t)
			tc.prepare(t, e)
			// seed and procOf probe during setup; only status is under test.
			fake.resetCalls()

			st, err := StatusRepo("o/r", "42", e.dir)
			if err != nil {
				t.Fatalf("StatusRepo: %v", err)
			}
			if st.Supervision == nil || st.Supervision.State != tc.wantState {
				t.Errorf("supervision = %+v, want state %q as stored", st.Supervision, tc.wantState)
			}
			if got := fake.callCount(); got != 0 {
				t.Errorf("supervisionProbe was called %d times, want 0", got)
			}
		})
	}
}

// P21 (#1798): a crash between the requested write and the spawn leaves a record
// status reports as stale (and the PR as stopped, not arming forever); the next
// arm supersedes it with a higher generation.
func TestCrashAfterRequestedIsReportedAndSupersededByTheNextArm(t *testing.T) {
	e := newArmEnv(t)
	fake := stubSupervisionProbe(t)
	crashed := procID{PID: probeFakePID, Start: "5"}
	fake.set(crashed.PID, probeAnswer{})
	e.mkdir()
	if _, _, err := e.sup().request("o/r", "42", originOf("", crashed), crashed); err != nil {
		t.Fatal(err)
	}

	st, err := StatusRepo("o/r", "42", e.dir)
	if err != nil {
		t.Fatalf("StatusRepo: %v", err)
	}
	requireSupervisionReport(t, st, wantStale, wantStaleRequester, 1)
	if st.Status != "stopped" || st.SupervisorLive {
		t.Errorf("status = %q live %v, want a stopped status that is not live", st.Status, st.SupervisorLive)
	}

	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 {
		t.Fatalf("next Arm = %+v, %v; want confirmed generation 2", res, err)
	}
	e.requireRecord(supConfirmed, 2)
}

// #1848 P1, P2, P41: a recovery claim writes `requested` at the next generation, as
// the claimer with a process origin, only when the record still carries the
// generation the scan read and is neither a live owner, an arm in flight, stopped
// nor refused. Every other row returns its sentinel and leaves the file
// byte-identical; the written record keeps schema 1 and exactly supervisionKeys.
func TestClaimRecovery(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	proc := procID{PID: probeFakePID, Start: "5"}
	live, gone, reused := probeAnswer{start: "5", alive: true}, probeAnswer{}, probeAnswer{start: "99", alive: true}
	cases := []struct {
		name    string
		state   string // "" seeds no record
		answer  probeAnswer
		elapsed time.Duration
		prep    func(t *testing.T, e *armEnv)
		want    error // nil: claimed
	}{
		{"requested, requester gone", supRequested, gone, time.Second, nil, nil},
		{"requested, live requester past the arming grace", supRequested, live, armingLivenessGrace + time.Second, nil, nil},
		{"pending, child gone", supPending, gone, 0, nil, nil},
		{"confirmed, owner gone", supConfirmed, gone, 0, nil, nil},
		{"confirmed, owner pid reused by another process", supConfirmed, reused, 0, nil, nil},

		{"confirmed, live owner", supConfirmed, live, 0, nil, errSupervisionStale},
		{"requested, live requester inside the arming grace", supRequested, live, armingLivenessGrace - time.Second, nil, errSupervisionStale},
		{"pending, live child", supPending, live, 0, nil, errSupervisionStale},
		{"generation moved on since the scan", supRequested, gone, time.Second, func(t *testing.T, e *armEnv) {
			if _, _, err := e.sup().request("o/r", "42", originOf("", proc), proc); err != nil {
				t.Fatal(err)
			}
		}, errSupervisionStale},
		{"stopped, owner gone", supConfirmed, gone, 0, func(t *testing.T, e *armEnv) {
			if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
				t.Fatal(err)
			}
		}, errSupervisionStale},
		{"refused, requester gone", supRequested, gone, time.Second, func(t *testing.T, e *armEnv) {
			if err := e.sup().refuse("o/r", "42", 1, "no free slot"); err != nil {
				t.Fatal(err)
			}
		}, errSupervisionStale},
		{"no record", "", gone, 0, nil, errSupervisionStale},
		{"unreadable record", supRequested, gone, time.Second, func(t *testing.T, e *armEnv) {
			if err := os.WriteFile(e.recordPath(), []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, errSupervisionUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			fake := stubSupervisionProbe(t)
			now := pinSupervisionNow(t, base)
			fake.set(proc.PID, tc.answer)
			if tc.state == "" {
				e.mkdir()
			} else {
				seedRecordFor(t, e, tc.state, proc)
			}
			if tc.prep != nil {
				tc.prep(t, e)
			}
			*now = base.Add(tc.elapsed)
			before, _ := os.ReadFile(e.recordPath())
			claimer := selfProc()

			got, err := e.sup().claimRecovery("o/r", "42", 1, claimer)

			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("claimRecovery = %v, want %v", err, tc.want)
				}
				if after, _ := os.ReadFile(e.recordPath()); !bytes.Equal(after, before) {
					t.Errorf("record = %q, want it byte-identical to %q", after, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("claimRecovery: %v", err)
			}
			rec := e.requireRecord(supRequested, 2)
			if got.State != rec.State || got.Generation != rec.Generation || got.Requester != rec.Requester || got.Origin != rec.Origin {
				t.Errorf("returned record %+v differs from the stored one %+v", got, rec)
			}
			if rec.Requester != claimer || rec.Origin != originOf("", claimer) || !strings.HasPrefix(rec.Origin, "process:") {
				t.Errorf("requester %+v origin %q, want the claimer %+v and its process origin", rec.Requester, rec.Origin, claimer)
			}
			if rec.Child != (procID{}) || rec.Owner != (procID{}) || rec.Reason != "" || !rec.UpdatedAt.Equal(*now) {
				t.Errorf("record = %+v, want no child, owner or reason and updatedAt now", rec)
			}
			raw, err := os.ReadFile(e.recordPath())
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			if gotKeys, wantKeys := slices.Sorted(maps.Keys(keys)), slices.Sorted(slices.Values(supervisionKeys)); !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("record keys = %v, want exactly %v", gotKeys, wantKeys)
			}
			if string(keys["schema"]) != "1" {
				t.Errorf("schema = %s, want 1", keys["schema"])
			}
		})
	}
}

// #1848: a claimer that is not a real process (no pid, a negative pid, a start time
// without a pid or a malformed start time) is errSupervisionInvalid even when the
// record is otherwise claimable, and nothing is written.
func TestClaimRecoveryRejectsAnInvalidRequester(t *testing.T) {
	cases := []struct {
		name      string
		requester procID
	}{
		{"zero value", procID{}},
		{"negative pid", procID{PID: -1, Start: "5"}},
		{"start time without a pid", procID{Start: "5"}},
		{"non-numeric start time", procID{PID: probeFakePID, Start: "x"}},
		{"start time too long", procID{PID: probeFakePID, Start: strings.Repeat("1", maxStartBytes+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			fake := stubSupervisionProbe(t)
			owner := procID{PID: probeFakePID, Start: "5"}
			fake.set(owner.PID, probeAnswer{})
			seedRecordFor(t, e, supConfirmed, owner)
			before, err := os.ReadFile(e.recordPath())
			if err != nil {
				t.Fatal(err)
			}

			if _, err := e.sup().claimRecovery("o/r", "42", 1, tc.requester); !errors.Is(err, errSupervisionInvalid) {
				t.Fatalf("claimRecovery(%+v) = %v, want errSupervisionInvalid", tc.requester, err)
			}
			if after, _ := os.ReadFile(e.recordPath()); !bytes.Equal(after, before) {
				t.Errorf("record = %q, want it byte-identical to %q", after, before)
			}
		})
	}
}

// #2023: the host stop marks whatever generation is current, not the one an
// earlier read saw, and returns the owner recorded at that instant.
func TestStopCurrentMarksTheGenerationThatMovedOnAfterARead(t *testing.T) {
	e := newArmEnv(t)
	fake := stubSupervisionProbe(t)
	ownerA := procID{PID: probeFakePID, Start: "5"}
	ownerB := procID{PID: probeFakePID + 1, Start: "6"}
	fake.set(ownerA.PID, probeAnswer{})
	seedRecordFor(t, e, supConfirmed, ownerA)
	sup := e.sup()
	read, _, err := sup.read("o/r", "42")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sup.claimRecovery("o/r", "42", read.Generation, selfProc()); err != nil {
		t.Fatalf("claimRecovery: %v", err)
	}
	if err := sup.confirm("o/r", "42", 2, ownerB); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	rec, exists, err := sup.stopCurrent("o/r", "42", nil)

	if err != nil || !exists || rec.Generation != 2 || rec.State != supStopped || rec.Owner != ownerB {
		t.Fatalf("stopCurrent = %+v, %v, %v; want generation 2 stopped with the new owner", rec, exists, err)
	}
	e.requireRecord(supStopped, 2)
}

// #2023: requested, pending and confirmed records become stopped; stopped and
// refused ones are returned unwritten.
func TestStopCurrentByRecordState(t *testing.T) {
	for _, state := range []string{supRequested, supPending, supConfirmed, supStopped, supRefused} {
		t.Run(state, func(t *testing.T) {
			e := newArmEnv(t)
			switch state {
			case supStopped:
				seedRecordFor(t, e, supConfirmed, selfProc())
				if err := e.sup().stop("o/r", "42", 1, nil); err != nil {
					t.Fatal(err)
				}
			case supRefused:
				seedRecordFor(t, e, supRequested, selfProc())
				if err := e.sup().refuse("o/r", "42", 1, "no free slot"); err != nil {
					t.Fatal(err)
				}
			default:
				seedRecordFor(t, e, state, selfProc())
			}
			before := readFileBytes(t, e.recordPath())

			rec, exists, err := e.sup().stopCurrent("o/r", "42", nil)

			if err != nil || !exists {
				t.Fatalf("stopCurrent = %v, %v", exists, err)
			}
			if state == supStopped || state == supRefused {
				if rec.State != state || !bytes.Equal(readFileBytes(t, e.recordPath()), before) {
					t.Errorf("record = %+v, want the %s record unwritten", rec, state)
				}
				return
			}
			if rec.State != supStopped {
				t.Errorf("returned state = %s, want stopped", rec.State)
			}
			e.requireRecord(supStopped, 1)
		})
	}
}

func TestStopCurrentRefusals(t *testing.T) {
	t.Run("an absent record creates nothing", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		rec, exists, err := e.sup().stopCurrent("o/r", "42", func(supervisionRecord) error {
			t.Error("check ran with no record")
			return nil
		})
		if err != nil || exists || rec != (supervisionRecord{}) {
			t.Errorf("stopCurrent = %+v, %v, %v; want no record", rec, exists, err)
		}
		requireMissing(t, filepath.Join(e.dir, supervisionDirName), "supervision store")
	})

	t.Run("an error from check keeps its class and writes nothing", func(t *testing.T) {
		e := newArmEnv(t)
		seedRecordFor(t, e, supConfirmed, selfProc())
		before := readFileBytes(t, e.recordPath())
		refusal := &classifiedError{class: ErrSupervisorUnverified, msg: "no"}

		_, _, err := e.sup().stopCurrent("o/r", "42", func(supervisionRecord) error { return refusal })

		if !errors.Is(err, ErrSupervisorUnverified) || err.Error() != "no" {
			t.Errorf("stopCurrent = %v, want the check's own error", err)
		}
		if !bytes.Equal(readFileBytes(t, e.recordPath()), before) {
			t.Error("the record was written after a refusal")
		}
	})

	t.Run("an unreadable record is left untouched", func(t *testing.T) {
		e := newArmEnv(t)
		writeUnreadableRecord(t, e)

		_, _, err := e.sup().stopCurrent("o/r", "42", nil)

		if !errors.Is(err, errSupervisionUnreadable) {
			t.Errorf("stopCurrent = %v, want errSupervisionUnreadable", err)
		}
		if got := string(readFileBytes(t, e.recordPath())); got != "{broken" {
			t.Errorf("record = %q, want it untouched", got)
		}
	})
}

// #1848 P2: a `stopped` written by `cenci babysit stop` after the scan read the
// generation and before the claim is never superseded.
func TestClaimRecoveryNeverBeatsAStopWrittenAfterTheScan(t *testing.T) {
	e := newArmEnv(t)
	fake := stubSupervisionProbe(t)
	owner := procID{PID: probeFakePID, Start: "5"}
	fake.set(owner.PID, probeAnswer{})
	seedRecordFor(t, e, supConfirmed, owner)

	scanned, _, err := e.sup().read("o/r", "42")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.sup().stopCurrent("o/r", "42", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := e.sup().claimRecovery("o/r", "42", scanned.Generation, selfProc()); !errors.Is(err, errSupervisionStale) {
		t.Fatalf("claimRecovery after the stop = %v, want errSupervisionStale", err)
	}
	e.requireRecord(supStopped, scanned.Generation)
}

// #1848 P21: a confirmation or stop from the pre-crash child, carrying the old
// generation and arriving after recovery claimed the next one, leaves the record at
// the new generation and owner.
func TestOldGenerationReceiptsNeverMoveARecoveryClaim(t *testing.T) {
	e := newArmEnv(t)
	fake := stubSupervisionProbe(t)
	ownerA := procID{PID: probeFakePID, Start: "5"}
	ownerB := procID{PID: probeFakePID + 1, Start: "6"}
	fake.set(ownerA.PID, probeAnswer{})
	seedRecordFor(t, e, supConfirmed, ownerA)
	sup := e.sup()

	if _, err := sup.claimRecovery("o/r", "42", 1, selfProc()); err != nil {
		t.Fatalf("claimRecovery: %v", err)
	}
	if err := sup.confirm("o/r", "42", 2, ownerB); err != nil {
		t.Fatalf("new owner confirm: %v", err)
	}
	before, err := os.ReadFile(e.recordPath())
	if err != nil {
		t.Fatal(err)
	}

	if err := sup.confirm("o/r", "42", 1, ownerA); !errors.Is(err, errSupervisionStale) {
		t.Errorf("old owner confirm(1) = %v, want errSupervisionStale", err)
	}
	if err := sup.stop("o/r", "42", 1, &ownerA); !errors.Is(err, errSupervisionStale) {
		t.Errorf("old owner stop(1) = %v, want errSupervisionStale", err)
	}
	if after, err := os.ReadFile(e.recordPath()); err != nil || !bytes.Equal(after, before) {
		t.Errorf("record changed by the old generation's receipts (read err %v)", err)
	}
	if rec := e.requireRecord(supConfirmed, 2); rec.Owner != ownerB {
		t.Errorf("owner = %+v, want the new owner %+v", rec.Owner, ownerB)
	}
}

// #1848 P41: recovery adds no record state, key or origin prefix; the contract an
// older binary's strict decodeSupervision reads is pinned by value.
func TestSupervisionRecordContractIsUnchangedByRecovery(t *testing.T) {
	if supervisionSchema != 1 {
		t.Errorf("supervisionSchema = %d, want 1", supervisionSchema)
	}
	if got, want := []string{supRequested, supPending, supConfirmed, supRefused, supStopped}, []string{"requested", "pending", "confirmed", "refused", "stopped"}; !slices.Equal(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	wantKeys := []string{"schema", "repo", "pr", "generation", "state", "origin", "requester", "child", "owner", "reason", "updatedAt"}
	if !slices.Equal(supervisionKeys, wantKeys) {
		t.Errorf("supervisionKeys = %v, want %v", supervisionKeys, wantKeys)
	}
	if got, want := originPattern.String(), `^(launch:[0-9a-f]{64}|process:[0-9]+:[0-9]*)$`; got != want {
		t.Errorf("originPattern = %s, want %s", got, want)
	}
	rec := supervisionRecord{
		Schema: supervisionSchema, Repo: "o/r", PR: 42, Generation: 1, State: supRequested,
		Origin: originOf("", selfProc()), Requester: selfProc(), UpdatedAt: time.Now(),
	}
	if !validSupervision(rec) {
		t.Fatal("the baseline record is invalid")
	}
	rec.State = "recovering"
	if validSupervision(rec) {
		t.Error("a sixth state, recovering, is a valid record")
	}
}
