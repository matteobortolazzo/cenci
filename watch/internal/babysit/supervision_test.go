package babysit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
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
	forged := bytes.Replace(raw, []byte(`"state":"requested"`), []byte(`"state":"owned"`), 1)
	if bytes.Equal(forged, raw) {
		t.Fatal("fixture did not change the state")
	}
	if err := os.WriteFile(e.recordPath(), forged, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.sup().read("o/r", "42"); err == nil {
		t.Error("a record with state \"owned\" was read")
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

// P21: a crash between the requested write and the spawn leaves a record status
// reports as requested; the next arm supersedes it with a higher generation.
func TestCrashAfterRequestedIsReportedAndSupersededByTheNextArm(t *testing.T) {
	e := newArmEnv(t)
	const deadPID = 4_000_001
	probe := supervisionProbe
	supervisionProbe = func(pid int) (string, bool) {
		if pid == deadPID {
			return "", false
		}
		return capacity.ProbeProcess(pid)
	}
	t.Cleanup(func() { supervisionProbe = probe })
	e.mkdir()
	crashed := procID{PID: deadPID, Start: "5"}
	if _, _, err := e.sup().request("o/r", "42", originOf("", crashed), crashed); err != nil {
		t.Fatal(err)
	}

	st, err := StatusRepo("o/r", "42", e.dir)
	if err != nil {
		t.Fatalf("StatusRepo: %v", err)
	}
	if st.Supervision == nil || st.Supervision.State != supRequested || st.Supervision.Generation != 1 || st.Status != "arming" || st.SupervisorLive {
		t.Errorf("status = %+v (supervision %+v), want an arming status reporting requested generation 1", st, st.Supervision)
	}

	res, err := e.arm()
	if err != nil || res.Outcome != OutcomeConfirmed || res.Generation != 2 {
		t.Fatalf("next Arm = %+v, %v; want confirmed generation 2", res, err)
	}
	e.requireRecord(supConfirmed, 2)
}
