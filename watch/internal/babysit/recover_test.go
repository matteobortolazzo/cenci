package babysit

// #1849: the recovery scan. Every test drives the real supervision-record and
// recovery-attempt stores over the standard host state directory (a temporary
// XDG_STATE_HOME) with a fake gh, tmux and process probe, and reads back what the
// scan reports and what is on disk. The scan reads the supervision clock
// (supervisionNow); every test pins it.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// The fixed reasons and next actions the ticket names (P7, P8, P10, P12), spelled
// out so a change to either is a visible change to the contract #1850 relays.
const (
	wantRestarted        = "supervisor restarted"
	wantArmInProgress    = "arm in progress"
	wantRecordUnreadable = "supervision record unreadable"
	wantLivenessUnknown  = "supervisor liveness unknown"
	wantGitHubDown       = "GitHub unavailable"
	wantExhausted        = "recovery attempts exhausted (3/3)"
	wantBudgetUnreadable = "recovery budget unreadable"
	wantTargetMissing    = "launch target missing"
	wantTargetUnknown    = "launch target unknown"
	wantNoAgent          = "no recorded agent"
	wantCapReached       = "supervisor cap reached"
	wantCountUnavailable = "supervisor count unavailable"
	wantUnconfirmed      = "supervisor confirmation pending"
	wantScheduled        = "recovery retry scheduled"
	wantStartFailed      = "supervisor start failed"
	// wantRefused is the one fixed class a refused record reports (#1850 review
	// amendment 6): its stored text is printable and bounded but not path-free, so it
	// never reaches an entry, the snapshot or `cenci status`.
	wantRefused = "supervisor arm refused"
	// wantLivenessUnverified is the reason of a live confirmed owner whose start time
	// the platform cannot read and whose command line does not name the supervisor
	// (#1936), and wantUnverifiedNext its next action: neither `stop` nor a re-arm is
	// safe to suggest there, so the text only asks for a check.
	wantLivenessUnverified = "supervisor liveness unverified"
	wantUnverifiedNext     = "check that the PR's supervisor is still running; the next recovery scan checks again"

	wantReArm = "cenci babysit 42 --agent claude"
	wantReset = "cenci babysit reset 42 --session <name> --tmux-socket <path>"

	ghStderrMarker = "RAW-GH-STDERR-MARKER"
	storedRefusal  = "no free slot in /home/dev/secret/state"

	// fakeSupervisorExe is the cenci binary the scan's resolution answers (#1934): the
	// recovery start must run exactly this path, never os.Args[0].
	fakeSupervisorExe = "/opt/cenci/bin/cenci"
)

var (
	scanBase = time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	absPath  = regexp.MustCompile(`(^|[\s=:'"])/[A-Za-z0-9._-]`)
	longHex  = regexp.MustCompile(`[0-9a-f]{32}`)
)

// recoverEnv is one scan fixture on top of armEnv: its state directory is the
// standard one (stateDir("")), gh answers `pr view` from prStates, tmux from live,
// and a supervisor start is counted and captured, never spawned. Process liveness
// is the probe fake's: every process seed allocates is gone unless a test revives it.
type recoverEnv struct {
	*armEnv
	probe    *probeFake
	now      *time.Time
	rec      *Recovery
	prStates map[string]string // "repo#pr" -> OPEN (default), MERGED, CLOSED or ERROR
	live     map[string]bool   // "socket|session" -> live
	ghErr    error
	tmuxErr  error
	startErr error
	exe      string // what the binary resolution answers, fakeSupervisorExe until a test changes it
	exeErr   error
	onGh     func()
	onTmux   func()
	onAdmit  func()

	admitErr    error
	admitReason string
	admitted    []string
	released    int
	ghCalls     int
	cmds        []*exec.Cmd
	nextPID     int
	owner       procID
}

func newRecoverEnv(t *testing.T) *recoverEnv {
	t.Helper()
	e := newArmEnv(t)
	dir, err := stateDir("")
	if err != nil {
		t.Fatal(err)
	}
	e.dir = dir
	e.mkdir()
	r := &recoverEnv{
		armEnv: e, probe: stubSupervisionProbe(t), now: pinSupervisionNow(t, scanBase),
		prStates: map[string]string{}, live: map[string]bool{"/sock/a|work": true}, nextPID: 4_100_000,
		exe: fakeSupervisorExe,
	}
	r.rec = NewRecovery(r.admit)
	execGh = r.gh
	originalSessions, originalStart, originalExe := tmuxHasSession, startSupervisor, resolveSupervisorExe
	tmuxHasSession = func(socket, session string) (bool, error) {
		if r.onTmux != nil {
			r.onTmux()
		}
		return r.live[socket+"|"+session], r.tmuxErr
	}
	startSupervisor = func(cmd *exec.Cmd) error {
		r.started.Add(1)
		r.cmds = append(r.cmds, cmd)
		return r.startErr
	}
	resolveSupervisorExe = func() (string, error) { return r.exe, r.exeErr }
	t.Cleanup(func() {
		tmuxHasSession, startSupervisor, resolveSupervisorExe = originalSessions, originalStart, originalExe
	})
	return r
}

// gh answers the one call a scan and a recovery start make, `gh pr view`.
func (r *recoverEnv) gh(args ...string) (string, string, error) {
	if len(args) < 5 || args[0] != "pr" || args[1] != "view" {
		return "", "", fmt.Errorf("unexpected gh call: %v", args)
	}
	r.ghCalls++
	if r.onGh != nil {
		r.onGh()
	}
	state := cmp.Or(r.prStates[args[4]+"#"+args[2]], "OPEN")
	if r.ghErr != nil || state == "ERROR" {
		return "", ghStderrMarker + " " + r.dir, cmp.Or(r.ghErr, errors.New("exit status 1"))
	}
	return fmt.Sprintf(`{"number":%s,"state":%q,"headRefName":"feature","headRefOid":"sha-1","closingIssuesReferences":[]}`, args[2], state), "", nil
}

// admit is the daemon's admission hook: it records the call, runs the test's hook
// and answers as the daemon does (a refusal, an error with its own text, or a
// release that gives the reservation back).
func (r *recoverEnv) admit(repo, pr string) (func(), string, error) {
	r.admitted = append(r.admitted, repo+"#"+pr)
	if r.onAdmit != nil {
		r.onAdmit()
	}
	switch {
	case r.admitErr != nil:
		return nil, r.admitReason, r.admitErr
	case r.admitReason != "":
		return nil, r.admitReason, nil
	}
	return func() { r.released++ }, "", nil
}

func (r *recoverEnv) advance(d time.Duration)      { *r.now = r.now.Add(d) }
func (r *recoverEnv) budget() *recoveryBudgetStore { return openRecoveryBudget(r.dir) }

func (r *recoverEnv) recordFile(repo string, pr int) string {
	return filepath.Join(r.dir, supervisionDirName, statePath("", repo, strconv.Itoa(pr)))
}

func (r *recoverEnv) stateFile(repo string, pr int) string {
	return statePath(r.dir, repo, strconv.Itoa(pr))
}

// proc allocates a process identity the probe fake answers for.
func (r *recoverEnv) proc(alive bool) procID {
	p := procID{PID: r.nextPID, Start: "5"}
	r.nextPID++
	r.probe.set(p.PID, probeAnswer{start: p.Start, alive: alive})
	return p
}

func (r *recoverEnv) revive(p procID) { r.probe.set(p.PID, probeAnswer{start: p.Start, alive: true}) }

// confirmAsNewProcess makes every start's child confirm its claim as a fresh live
// process, kept in r.owner; the test kills it by answering gone for its pid.
func (r *recoverEnv) confirmAsNewProcess() {
	awaitConfirmation = func(sup *supervisionStore, repo, pr string, gen int64, _ *exec.Cmd) waitResult {
		r.owner = r.proc(true)
		if err := sup.confirm(repo, pr, gen, r.owner); err != nil {
			r.t.Errorf("confirm: %v", err)
			return waitUnknown
		}
		return waitConfirmed
	}
}

// seedIn writes a generation 1 record of repo#pr in state to sup, naming gone
// processes, and returns the process the state's liveness is judged by (the requester
// of a requested record, the child of a pending one, the owner of a confirmed one).
func (r *recoverEnv) seedIn(sup *supervisionStore, repo string, pr int, state string) procID {
	r.t.Helper()
	n := strconv.Itoa(pr)
	requester := r.proc(false)
	if _, _, err := sup.request(repo, n, originOf("", requester), requester); err != nil {
		r.t.Fatalf("seed request: %v", err)
	}
	judged := requester
	var err error
	switch state {
	case supPending:
		judged = r.proc(false)
		if err = sup.spawned(repo, n, 1, judged); err == nil {
			err = sup.markPending(repo, n, 1)
		}
	case supConfirmed:
		judged = r.proc(false)
		err = sup.confirm(repo, n, 1, judged)
	case supRefused:
		err = sup.refuse(repo, n, 1, storedRefusal)
	case supStopped:
		err = sup.stop(repo, n, 1, nil)
	}
	if err != nil {
		r.t.Fatalf("seed %s: %v", state, err)
	}
	return judged
}

func (r *recoverEnv) seed(repo string, pr int, state string) procID {
	return r.seedIn(r.sup(), repo, pr, state)
}

func writeStateAt(t *testing.T, dir, repo string, pr int, edit ...func(*State)) {
	t.Helper()
	s := State{
		PR: strconv.Itoa(pr), Repo: repo, Agent: "claude", Status: "running", IntervalSeconds: 300,
		LaunchSession: "work", LaunchSocket: "/sock/a", LaunchDir: "/work/" + strings.ReplaceAll(repo, "/", "-"),
	}
	for _, f := range edit {
		f(&s)
	}
	writeStateFile(t, statePath(dir, repo, strconv.Itoa(pr)), s)
}

func (r *recoverEnv) writeState(repo string, pr int, edit ...func(*State)) {
	r.t.Helper()
	writeStateAt(r.t, r.dir, repo, pr, edit...)
}

// lost is a supervisor that died: a record in state naming a gone process and the
// readable state file it left.
func (r *recoverEnv) lost(repo string, pr int, state string, edit ...func(*State)) procID {
	r.t.Helper()
	p := r.seed(repo, pr, state)
	r.writeState(repo, pr, edit...)
	return p
}

// scan runs one Scan and checks the report's own contract: the counts add up to the
// entries, every outcome is in the closed set and Entries is never nil.
func (r *recoverEnv) scan() RecoveryReport {
	r.t.Helper()
	rep, err := r.rec.Scan(context.Background())
	if err != nil {
		r.t.Fatalf("Scan: %v", err)
	}
	if rep.Entries == nil {
		r.t.Error("Entries is nil, want a non-nil empty slice")
	}
	counts := map[RecoveryOutcome]int{}
	for _, e := range rep.Entries {
		counts[e.Outcome]++
	}
	if rep.Pending != counts[RecoveryPending] || rep.Recovered != counts[RecoveryRecovered] ||
		rep.Blocked != counts[RecoveryBlocked] || len(counts) > 3 {
		r.t.Errorf("counts = %d pending, %d recovered, %d blocked, want them to match the entries %+v", rep.Pending, rep.Recovered, rep.Blocked, rep.Entries)
	}
	return rep
}

// snapshotTree maps every path under root to its mode and, for a file, its content hash.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		desc := info.Mode().String()
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			desc += fmt.Sprintf(" %x", sha256.Sum256(data))
		}
		snap[rel] = desc
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

// scanTree is the shared runner (P43): it scans and requires that no record, state
// file, lock or attempt file was deleted and, when unchanged, that nothing was
// written, created or modified at all.
func (r *recoverEnv) scanTree(unchanged bool) RecoveryReport {
	r.t.Helper()
	before := snapshotTree(r.t, r.dir)
	rep := r.scan()
	after := snapshotTree(r.t, r.dir)
	for path := range before {
		if _, ok := after[path]; !ok {
			r.t.Errorf("the scan deleted %s", path)
		}
	}
	if unchanged && !maps.Equal(before, after) {
		r.t.Errorf("the scan changed the state tree: before %v, after %v", before, after)
	}
	return rep
}

// requireKept is P43 for a start: the record, the state file and both store locks remain.
func (r *recoverEnv) requireKept(repo string, pr int) {
	r.t.Helper()
	for _, path := range []string{
		r.recordFile(repo, pr), r.stateFile(repo, pr),
		filepath.Join(r.dir, supervisionDirName, ".lock"), filepath.Join(r.dir, recoveryBudgetDirName, ".lock"),
	} {
		if _, err := os.Lstat(path); err != nil {
			r.t.Errorf("after the start: %v", err)
		}
	}
}

func entry42(outcome RecoveryOutcome, reason string) RecoveryEntry {
	return RecoveryEntry{Repo: "o/r", PR: "42", Outcome: outcome, Reason: reason}
}

// requirePathFree is P11: every entry has a closed outcome, a fixed reason and a next
// action, and none of them carries a filesystem path, a launch ID or a raw gh error.
func (r *recoverEnv) requirePathFree(rep RecoveryReport) {
	r.t.Helper()
	for _, e := range rep.Entries {
		if !slices.Contains([]RecoveryOutcome{RecoveryPending, RecoveryRecovered, RecoveryBlocked}, e.Outcome) {
			r.t.Errorf("entry %+v has an outcome outside the closed set", e)
		}
		if e.Reason == "" || e.NextAction == "" {
			r.t.Errorf("entry %+v lacks a reason or a next action", e)
		}
		for _, text := range []string{e.Reason, e.NextAction} {
			for _, bad := range []string{r.dir, "/work", "/sock", "/secret", ghStderrMarker, "exit status", "launch:"} {
				if strings.Contains(text, bad) {
					r.t.Errorf("entry %+v carries %q", e, bad)
				}
			}
			if absPath.MatchString(text) || longHex.MatchString(text) {
				r.t.Errorf("entry %+v carries a path or a launch ID", e)
			}
		}
	}
}

// requireEntries compares the scan's entries, in repo and PR order, with want: the
// repo, PR, outcome and reason exactly, the next action exactly when want names one.
func (r *recoverEnv) requireEntries(rep RecoveryReport, want ...RecoveryEntry) {
	r.t.Helper()
	order := func(a, b RecoveryEntry) int {
		an, _ := strconv.Atoi(a.PR)
		bn, _ := strconv.Atoi(b.PR)
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(an, bn))
	}
	got := slices.SortedFunc(slices.Values(rep.Entries), order)
	want = slices.SortedFunc(slices.Values(want), order)
	if len(got) != len(want) {
		r.t.Fatalf("entries = %+v, want %+v", got, want)
	}
	for i, w := range want {
		g := got[i]
		if g.Repo != w.Repo || g.PR != w.PR || g.Outcome != w.Outcome || g.Reason != w.Reason {
			r.t.Errorf("entry = %+v, want %+v", g, w)
		}
		if w.NextAction != "" && g.NextAction != w.NextAction {
			r.t.Errorf("entry %s#%s next action = %q, want %q", g.Repo, g.PR, g.NextAction, w.NextAction)
		}
	}
	r.requirePathFree(rep)
}

func (r *recoverEnv) requireNoStart() {
	r.t.Helper()
	if n := r.started.Load(); n != 0 || len(r.admitted) != 0 {
		r.t.Errorf("supervisors started = %d, admissions = %v, want none", n, r.admitted)
	}
}

func oneShot(f func()) func() {
	done := false
	return func() {
		if !done {
			done = true
			f()
		}
	}
}

// P6: a stale confirmed record (crash after the first successful tick), a stale
// pending record (crash after start, before the receipt) and a requested record
// whose requester is gone (crash after PR creation) are restarted at the next
// generation; a live owner is skipped; a pending record with a live child, an arm
// in flight and a requested record with a live recorded child are reported pending
// and never claimed. P43: only a start clears the dead supervisor's lock, and the
// record, the state file and both store locks remain.
func TestRecoveryScanClassifiesLostSupervisors(t *testing.T) {
	restarted := []RecoveryEntry{entry42(RecoveryRecovered, wantRestarted)}
	inProgress := []RecoveryEntry{entry42(RecoveryPending, wantArmInProgress)}
	cases := []struct {
		name    string
		prep    func(r *recoverEnv)
		want    []RecoveryEntry
		started bool
	}{
		{"a confirmed record whose owner is gone", func(r *recoverEnv) { r.lost("o/r", 42, supConfirmed) }, restarted, true},
		{"a pending record whose child is gone", func(r *recoverEnv) { r.lost("o/r", 42, supPending) }, restarted, true},
		{"a requested record whose requester is gone", func(r *recoverEnv) { r.lost("o/r", 42, supRequested) }, restarted, true},
		{"a confirmed record with a live owner", func(r *recoverEnv) { r.revive(r.lost("o/r", 42, supConfirmed)) }, nil, false},
		{"a pending record with a live child", func(r *recoverEnv) { r.revive(r.lost("o/r", 42, supPending)) }, inProgress, false},
		{"a requested record with a live requester inside its grace", func(r *recoverEnv) { r.revive(r.lost("o/r", 42, supRequested)) }, inProgress, false},
		{"a requested record whose recorded child is alive", func(r *recoverEnv) {
			r.lost("o/r", 42, supRequested)
			if err := r.sup().spawned("o/r", "42", 1, r.proc(true)); err != nil {
				r.t.Fatal(err)
			}
		}, inProgress, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			tc.prep(r)
			lock := r.stateFile("o/r", 42) + ".lock"
			writeLock(t, lock, probeFakePID)

			// A start clears the dead supervisor's lock (#1848), so only the scans that
			// start nothing may be held to the whole-tree deletion check.
			var rep RecoveryReport
			if tc.started {
				rep = r.scan()
			} else {
				rep = r.scanTree(true)
			}

			r.requireEntries(rep, tc.want...)
			requireAttempts(t, r.budget(), "o/r", "42", map[bool]int{true: 1}[tc.started])
			if !tc.started {
				r.requireNoStart()
				if _, err := os.Stat(lock); err != nil {
					t.Errorf("the dead supervisor's lock = %v, want it left alone by a scan that starts nothing", err)
				}
				return
			}
			if r.started.Load() != 1 || r.released != 0 {
				t.Errorf("supervisors started = %d, released = %d, want one start holding its reservation", r.started.Load(), r.released)
			}
			r.requireRecord(supConfirmed, 2)
			assertFlagValue(t, r.cmds[0].Args, "--state-dir", r.dir)
			if !slices.Contains(r.cmds[0].Env, envGeneration+"=2") || !slices.Contains(r.cmds[0].Env, envRepo+"=o/r") {
				t.Errorf("supervisor env = %v, want the claimed generation 2 and the repo", r.cmds[0].Env)
			}
			if _, err := os.Stat(lock); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the dead supervisor's lock stat = %v, want it cleared by the start", err)
			}
			r.requireKept("o/r", 42)
		})
	}
}

// P7: a stopped record is left alone and uncounted; a refused record is blocked with
// the fixed refused class (never its stored text, amendment 6) and the manual arm as
// next action; the record of a merged or
// closed PR moves to stopped through a generation-checked stop and nothing is deleted.
func TestRecoveryScanStoppedRefusedAndTerminalPR(t *testing.T) {
	cases := []struct {
		name      string
		prep      func(r *recoverEnv)
		want      []RecoveryEntry
		record    string
		unchanged bool
	}{
		{"a stopped record", func(r *recoverEnv) { r.lost("o/r", 42, supStopped) }, nil, supStopped, true},
		{"a refused record", func(r *recoverEnv) { r.lost("o/r", 42, supRefused) },
			[]RecoveryEntry{{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantRefused, NextAction: wantReArm}}, supRefused, true},
		{"a refused record with no state file", func(r *recoverEnv) { r.seed("o/r", 42, supRefused) },
			[]RecoveryEntry{{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantRefused, NextAction: "cenci babysit 42 --agent <agent>"}}, supRefused, true},
		{"a refused record with no state file and a policy agent", func(r *recoverEnv) {
			withEnrollment(r.t, `{"repo":"o/r","mode":"eligible-automerge","agent":"claude"}`)
			r.seed("o/r", 42, supRefused)
		}, []RecoveryEntry{{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantRefused, NextAction: wantReArm}}, supRefused, true},
		{"a merged PR", func(r *recoverEnv) { r.lost("o/r", 42, supConfirmed); r.prStates["o/r#42"] = "MERGED" }, nil, supStopped, false},
		{"a closed PR", func(r *recoverEnv) { r.lost("o/r", 42, supPending); r.prStates["o/r#42"] = "CLOSED" }, nil, supStopped, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			tc.prep(r)

			rep := r.scanTree(tc.unchanged)

			r.requireEntries(rep, tc.want...)
			r.requireRecord(tc.record, 1)
			r.requireNoStart()
			requireAttempts(t, r.budget(), "o/r", "42", 0)
		})
	}
}

// P8: a work hold, an unreadable record or state file, a liveness probe error and a
// failed PR read each report blocked with a fixed reason, start nothing, spend no
// attempt and leave every file byte-identical.
func TestRecoveryScanFailsClosed(t *testing.T) {
	cases := []struct {
		name      string
		enroll    string
		rawPolicy string
		prep      func(r *recoverEnv)
		repo      string
		reasons   []string
	}{
		{name: "a work hold", enroll: `{"repo":"o/r","mode":"off"}`, reasons: []string{"local mode off"}},
		{name: "an unverified codex handoff", enroll: `{"repo":"o/r","mode":"eligible-automerge","agent":"codex"}`,
			reasons: []string{"codex unattended handoff unverified"}},
		{name: "an invalid mode", enroll: `{"repo":"o/r","mode":"bogus"}`, reasons: []string{"invalid local mode"}},
		{name: "an unreadable policy", rawPolicy: `{"dispatch":`, reasons: []string{"local mode config unreadable"}},
		{name: "a hold text outside the known set", enroll: `{"repo":"o/r","mode":"eligible-automerge","planAgent":"/secret"}`,
			reasons: []string{"local policy hold"}},
		{name: "an unreadable record", repo: "?", reasons: []string{wantRecordUnreadable}, prep: func(r *recoverEnv) {
			if err := os.WriteFile(r.recordFile("o/r", 42), []byte(`{"schema":1,`), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "an unreadable state file", reasons: []string{wantRecordUnreadable}, prep: func(r *recoverEnv) {
			if err := os.WriteFile(r.stateFile("o/r", 42), []byte("{broken"), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "a liveness probe error", reasons: []string{wantLivenessUnknown}, prep: func(r *recoverEnv) {
			// Alive, but its start time cannot be read while the record has one.
			r.probe.set(r.owner.PID, probeAnswer{start: "", alive: true})
		}},
		{name: "a failed PR read", reasons: []string{wantGitHubDown}, prep: func(r *recoverEnv) { r.ghErr = errors.New("exit status 1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.owner = r.lost("o/r", 42, supConfirmed)
			switch {
			case tc.enroll != "":
				withEnrollment(t, tc.enroll)
			case tc.rawPolicy != "":
				path := filepath.Join(t.TempDir(), "config.json")
				if err := os.WriteFile(path, []byte(tc.rawPolicy), 0o600); err != nil {
					t.Fatal(err)
				}
				original := localPolicyPath
				localPolicyPath = func() string { return path }
				t.Cleanup(func() { localPolicyPath = original })
			}
			if tc.prep != nil {
				tc.prep(r)
			}

			rep := r.scanTree(true)

			if len(rep.Entries) != 1 {
				t.Fatalf("entries = %+v, want one blocked entry", rep.Entries)
			}
			got := rep.Entries[0]
			if got.Repo != cmp.Or(tc.repo, "o/r") || got.PR != "42" || got.Outcome != RecoveryBlocked || !slices.Contains(tc.reasons, got.Reason) {
				t.Errorf("entry = %+v, want blocked o/r#42 with one of %q", got, tc.reasons)
			}
			r.requirePathFree(rep)
			r.requireNoStart()
			requireAttempts(t, r.budget(), "o/r", "42", 0)
			if hold := tc.enroll != "" || tc.rawPolicy != ""; hold && r.ghCalls != 0 {
				t.Errorf("gh was called %d times, want a work hold evaluated before the PR read", r.ghCalls)
			}
		})
	}
}

// P9: before a claim the scan has re-read the repository's enrollment, the PR and the
// launch target, each with neither the supervision nor the attempt store lock held,
// and the record is still the one it classified when the restart is admitted.
func TestRecoveryScanRereadsWithoutLocks(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	if err := r.budget().store.WithLock(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	var events []string
	observe := func(name string) {
		for _, store := range []string{supervisionDirName, recoveryBudgetDirName} {
			f, err := os.OpenFile(filepath.Join(r.dir, store, ".lock"), os.O_RDWR, 0)
			if err != nil {
				t.Errorf("%s: open the %s lock: %v", name, store, err)
				continue
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Errorf("%s: the %s store lock is held: %v", name, store, err)
			}
			_ = f.Close()
		}
		events = append(events, name)
	}
	original := localPolicyPath
	localPolicyPath = func() string { observe("policy"); return original() }
	t.Cleanup(func() { localPolicyPath = original })
	r.onGh = func() { observe("gh") }
	r.onTmux = func() { observe("tmux") }
	r.onAdmit = func() {
		observe("admit")
		r.requireRecord(supConfirmed, 1)
	}

	r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))

	admitAt := slices.Index(events, "admit")
	for _, name := range []string{"policy", "gh", "tmux"} {
		if at := slices.Index(events, name); at < 0 || at > admitAt {
			t.Errorf("events = %v, want %s read before the restart was admitted", events, name)
		}
	}
	r.requireRecord(supConfirmed, 2)
}

// P10: the retry delay of a PR starts at 60 seconds and doubles to the 60-minute
// ceiling; 3 launches with no confirmed live owner end blocked with the exhausted
// reason; a GitHub or supervisor-cap failure delays the retry and spends no attempt.
func TestRecoveryScanBackoffAndBudget(t *testing.T) {
	unconfirmed := entry42(RecoveryPending, wantUnconfirmed)
	exhausted := RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantExhausted, NextAction: wantReArm}

	t.Run("launches back off and end exhausted", func(t *testing.T) {
		r := newRecoverEnv(t)
		r.lost("o/r", 42, supConfirmed)
		r.await(waitTimeout)
		for i, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
			launchedAt := *r.now
			r.requireEntries(r.scan(), unconfirmed)
			got := requireAttempts(t, r.budget(), "o/r", "42", i+1)
			if !got.NextRetryAt.Equal(launchedAt.Add(delay)) {
				t.Errorf("launch %d: next retry = %s, want %s after the launch", i+1, got.NextRetryAt, delay)
			}
			if r.started.Load() != int32(i+1) || r.released != i+1 {
				t.Errorf("launch %d: started %d, released %d, want an unconfirmed start to give its reservation back", i+1, r.started.Load(), r.released)
			}
			r.advance(delay - time.Second)
			calls := r.ghCalls
			r.requireEntries(r.scan(), unconfirmed)
			if r.started.Load() != int32(i+1) || r.ghCalls != calls {
				t.Errorf("launch %d: a scan before the retry time started a supervisor or called gh", i+1)
			}
			r.advance(2 * time.Second)
		}
		r.requireEntries(r.scan(), exhausted)
		requireAttempts(t, r.budget(), "o/r", "42", 3)
		if r.started.Load() != 3 {
			t.Errorf("supervisors started = %d, want 3 and no fourth", r.started.Load())
		}
	})

	kinds := []struct {
		name  string
		fail  func(r *recoverEnv)
		heal  func(r *recoverEnv)
		want  RecoveryEntry
		calls func(r *recoverEnv) int
	}{
		{"a GitHub failure", func(r *recoverEnv) { r.ghErr = errors.New("exit status 1") }, func(r *recoverEnv) { r.ghErr = nil },
			entry42(RecoveryBlocked, wantGitHubDown), func(r *recoverEnv) int { return r.ghCalls }},
		{"a supervisor cap refusal", func(r *recoverEnv) { r.admitReason = "daemon text" }, func(r *recoverEnv) { r.admitReason = "" },
			entry42(RecoveryPending, wantCapReached), func(r *recoverEnv) int { return len(r.admitted) }},
		{"a launch target failure", func(r *recoverEnv) { r.live = map[string]bool{} }, func(r *recoverEnv) { r.live["/sock/a|work"] = true },
			entry42(RecoveryBlocked, wantTargetMissing), func(r *recoverEnv) int { return r.ghCalls }},
	}
	for _, k := range kinds {
		t.Run(k.name+" backs off to the ceiling and spends no attempt", func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			k.fail(r)
			steps := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, defaultMaxInterval, defaultMaxInterval}
			for i, delay := range steps {
				r.requireEntries(r.scan(), k.want)
				calls := k.calls(r)
				r.advance(delay - time.Second)
				r.requireEntries(r.scan(), k.want)
				if k.calls(r) != calls {
					t.Errorf("failure %d: a scan %s early retried instead of waiting", i+1, time.Second)
				}
				r.advance(2 * time.Second)
			}
			// The cap case is asked for a slot on every due scan, so only the starts count.
			if r.started.Load() != 0 {
				t.Errorf("supervisors started = %d, want none", r.started.Load())
			}
			requireAttempts(t, r.budget(), "o/r", "42", 0)

			k.heal(r)
			r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
			requireAttempts(t, r.budget(), "o/r", "42", 1)
		})
	}

	t.Run("a liveness failure doubles its delay and spends no attempt", func(t *testing.T) {
		r := newRecoverEnv(t)
		owner := r.lost("o/r", 42, supConfirmed)
		unknown := entry42(RecoveryBlocked, wantLivenessUnknown)
		r.probe.set(owner.PID, probeAnswer{start: "", alive: true})
		r.requireEntries(r.scan(), unknown)
		r.advance(time.Minute + time.Second)
		r.requireEntries(r.scan(), unknown)
		r.probe.set(owner.PID, probeAnswer{start: owner.Start, alive: false}) // the process is gone: stale

		r.advance(2*time.Minute - time.Second)
		r.requireEntries(r.scan(), unknown)
		r.requireNoStart()
		requireAttempts(t, r.budget(), "o/r", "42", 0)

		r.advance(2 * time.Second)
		r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
		requireAttempts(t, r.budget(), "o/r", "42", 1)
	})

	t.Run("the delay step is the persisted attempts plus the consecutive failures and a live owner resets both", func(t *testing.T) {
		r := newRecoverEnv(t)
		owner := r.lost("o/r", 42, supConfirmed)
		if err := r.budget().record("o/r", "42", scanBase); err != nil {
			t.Fatal(err)
		}
		r.ghErr = errors.New("exit status 1")
		down := entry42(RecoveryBlocked, wantGitHubDown)
		retries := func(wait time.Duration) bool {
			r.advance(wait)
			calls := r.ghCalls
			r.requireEntries(r.scan(), down)
			return r.ghCalls != calls
		}
		r.requireEntries(r.scan(), down) // one persisted attempt: a 2 minute delay, not 1
		for _, delay := range []time.Duration{2 * time.Minute, 4 * time.Minute} {
			if retries(delay - time.Second) {
				t.Errorf("a scan %s early retried gh, want the %s delay", time.Second, delay)
			}
			if !retries(2 * time.Second) {
				t.Errorf("a scan %s late did not retry gh, want the %s delay over", time.Second, delay)
			}
		}

		r.advance(2 * defaultMaxInterval) // far past the healthy window (#1850 amendment 2)
		r.revive(owner)
		r.requireEntries(r.scan())
		requireAttempts(t, r.budget(), "o/r", "42", 0)
		r.probe.set(owner.PID, probeAnswer{start: owner.Start, alive: false})
		r.requireEntries(r.scan(), down) // both counts are 0 again: a 1 minute delay
		if retries(time.Minute-time.Second) || !retries(2*time.Second) {
			t.Error("after a live owner the delay did not restart at 1 minute")
		}
	})

	t.Run("a restart keeps the persisted retry time", func(t *testing.T) {
		r := newRecoverEnv(t)
		r.lost("o/r", 42, supConfirmed)
		r.await(waitTimeout)
		r.requireEntries(r.scan(), unconfirmed)
		r.rec = NewRecovery(r.admit)
		r.advance(30 * time.Second)
		calls := r.ghCalls

		r.requireEntries(r.scan(), entry42(RecoveryPending, wantScheduled))

		if r.started.Load() != 1 || r.ghCalls != calls {
			t.Errorf("started = %d, gh calls %d -> %d, want a restarted daemon to wait for the persisted retry time", r.started.Load(), calls, r.ghCalls)
		}
		requireAttempts(t, r.budget(), "o/r", "42", 1)
	})

	for name, tc := range map[string]struct {
		prep func(r *recoverEnv)
		want RecoveryEntry
	}{
		"an exhausted PR whose launch target is missing": {func(r *recoverEnv) {
			for range maxRecoveryLaunches {
				if err := r.budget().record("o/r", "42", scanBase); err != nil {
					r.t.Fatal(err)
				}
			}
		}, exhausted},
		"a PR read failure whose launch target is missing": {func(r *recoverEnv) { r.ghErr = errors.New("x") }, entry42(RecoveryBlocked, wantGitHubDown)},
	} {
		t.Run(name+" reports the earlier reason (Q&A 10)", func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			r.live = map[string]bool{}
			tc.prep(r)
			r.requireEntries(r.scan(), tc.want)
			r.requireNoStart()
		})
	}

	t.Run("an exhausted PR still stops once it merges", func(t *testing.T) {
		r := newRecoverEnv(t)
		r.lost("o/r", 42, supConfirmed)
		r.await(waitTimeout)
		for range maxRecoveryLaunches {
			r.requireEntries(r.scan(), unconfirmed)
			r.advance(5 * time.Minute)
		}
		r.requireEntries(r.scan(), exhausted)
		r.prStates["o/r#42"] = "MERGED"
		r.advance(defaultMaxInterval + time.Second)

		r.requireEntries(r.scan())

		r.requireRecord(supStopped, 4) // the seed is generation 1, each of the three launches claimed one more
		requireAttempts(t, r.budget(), "o/r", "42", 3)
		r.requireKept("o/r", 42)
	})
}

// Review amendment 3 (#1849) and review amendment 2 (#1850): the count settles only once
// the owner has stayed live for a healthy window clearly longer than any retry delay,
// so a supervisor that confirms and dies keeps spending attempts and ends exhausted at
// 3, while one that stays confirmed that long returns the count to 0.
func TestRecoveryScanConfirmThenDieExhaustsBudget(t *testing.T) {
	t.Run("a supervisor that confirms and dies", func(t *testing.T) {
		r := newRecoverEnv(t)
		r.lost("o/r", 42, supConfirmed)
		r.confirmAsNewProcess()
		for launch := 1; launch <= maxRecoveryLaunches; launch++ {
			r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
			requireAttempts(t, r.budget(), "o/r", "42", launch)
			r.probe.set(r.owner.PID, probeAnswer{})
			r.advance(5 * time.Minute)
		}

		r.requireEntries(r.scan(), RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantExhausted, NextAction: wantReArm})

		if r.started.Load() != maxRecoveryLaunches {
			t.Errorf("supervisors started = %d, want %d and no more", r.started.Load(), maxRecoveryLaunches)
		}
	})

	t.Run("a supervisor that stays confirmed", func(t *testing.T) {
		r := newRecoverEnv(t)
		r.lost("o/r", 42, supConfirmed)
		r.confirmAsNewProcess()
		r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
		next := requireAttempts(t, r.budget(), "o/r", "42", 1).NextRetryAt

		r.advance(next.Sub(*r.now) - time.Second)
		r.requireEntries(r.scan())
		requireAttempts(t, r.budget(), "o/r", "42", 1)

		// The retry time alone no longer settles: a live owner at that moment may be one
		// that dies a minute later.
		r.advance(2 * time.Second)
		r.requireEntries(r.scan())
		requireAttempts(t, r.budget(), "o/r", "42", 1)

		r.advance(2 * defaultMaxInterval)
		r.requireEntries(r.scan())
		requireAttempts(t, r.budget(), "o/r", "42", 0)
	})
}

// Review amendment 2 (#1850): the daemon's 60 second timer is the first production
// caller of the scan, so a supervisor that is restarted, stays up for two minutes (past
// every retry delay of the first launches) and dies must not get its budget back each
// time: the loop exhausts at 3 launches and the PR is reported blocked.
func TestRecoveryScanSupervisorThatDiesAfterTwoMinutesExhaustsTheBudgetAt3(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	r.confirmAsNewProcess()
	for launch := 1; launch <= maxRecoveryLaunches; launch++ {
		r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
		next := requireAttempts(t, r.budget(), "o/r", "42", launch).NextRetryAt
		for range 4 { // the owner is live for two minutes, scanned every 30 seconds
			r.advance(30 * time.Second)
			r.requireEntries(r.scan())
		}
		r.probe.set(r.owner.PID, probeAnswer{}) // and then dies
		if r.now.Before(next) {
			r.advance(next.Sub(*r.now) + time.Second)
		}
	}

	r.requireEntries(r.scan(), RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantExhausted, NextAction: wantReArm})

	if r.started.Load() != maxRecoveryLaunches {
		t.Errorf("supervisors started = %d, want %d and no more", r.started.Load(), maxRecoveryLaunches)
	}
	requireAttempts(t, r.budget(), "o/r", "42", maxRecoveryLaunches)
}

// Review amendment 5 (#1850): the per-PR state file is read without the record's trust
// checks, and a FIFO named like one would hang a reader that opens it blocking (inside
// the daemon's reservation mutex, for the cap count). Anything that is not a regular
// file is refused before it is read, and the scan reports the PR blocked and returns.
func TestRecoveryScanRefusesAFIFOStateFileWithoutBlocking(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  RecoveryEntry
	}{
		{"a lost supervisor", supConfirmed, entry42(RecoveryBlocked, wantRecordUnreadable)},
		{"a refused record", supRefused, RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantRefused, NextAction: "cenci babysit 42 --agent <agent>"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.seed("o/r", 42, tc.state)
			exectest.MakeFIFO(t, r.stateFile("o/r", 42))

			rep, err := scanWithin(r.rec, 5*time.Second)
			if err != nil {
				t.Fatalf("Scan: %v", err)
			}

			r.requireEntries(rep, tc.want)
			r.requireNoStart()
		})
	}
}

// Review amendment 5 (#1850): the same FIFO in the state directory must not hang the
// live-supervisor count the daemon's admission takes under its mutex; an unreadable
// state counts toward the host total, as every other unreadable file does.
func TestLiveSupervisorsRefusesAFIFOStateFileWithoutBlocking(t *testing.T) {
	r := newRecoverEnv(t)
	exectest.MakeFIFO(t, filepath.Join(r.dir, "0123456789ab-7.json"))

	type result struct {
		counts LiveCounts
		err    error
	}
	done := make(chan result, 1)
	go func() {
		counts, err := LiveSupervisors("")
		done <- result{counts, err}
	}()
	select {
	case got := <-done:
		if got.err != nil || got.counts.Total != 1 {
			t.Errorf("LiveSupervisors = %+v, %v, want the FIFO counted as one unreadable state", got.counts, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LiveSupervisors blocked on a FIFO named like a state file")
	}
}

// scanWithin runs one Scan and gives up after d, so a scan that blocks fails the test
// instead of hanging it.
func scanWithin(rec *Recovery, d time.Duration) (RecoveryReport, error) {
	type result struct {
		rep RecoveryReport
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := rec.Scan(context.Background())
		done <- result{rep, err}
	}()
	select {
	case got := <-done:
		return got.rep, got.err
	case <-time.After(d):
		return RecoveryReport{}, fmt.Errorf("the scan did not return within %s", d)
	}
}

// A start that fails to spawn anything gives its attempt back (#1934): the record stays
// claimable (pending, never refused or stopped), the entry stays visible with the cause
// kept out of it, and no run of failed starts can exhaust the budget. The persisted
// retry time and the memo still space the retries, so the failure is never a tight loop.
func TestRecoveryScanFailedStartGivesTheAttemptBack(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	r.startErr = errors.New("exec failed: /usr/bin/secret")

	r.requireEntries(r.scan(), entry42(RecoveryPending, wantStartFailed))

	r.requireRecord(supPending, 2)
	requireAttempts(t, r.budget(), "o/r", "42", 0)
	if r.released != 1 {
		t.Errorf("released = %d, want the failed start to give its reservation back", r.released)
	}

	// A second scan before the delay repeats the entry and starts nothing.
	r.advance(time.Second)
	r.requireEntries(r.scan(), entry42(RecoveryPending, wantStartFailed))
	if n := r.started.Load(); n != 1 {
		t.Errorf("supervisors started = %d, want 1: a failed start is retried only after its delay", n)
	}

	// Start failing again and again never exhausts the budget, and every scan says so.
	for range 2 * maxRecoveryLaunches {
		r.advance(defaultMaxInterval + time.Minute)
		r.requireEntries(r.scan(), entry42(RecoveryPending, wantStartFailed))
		requireAttempts(t, r.budget(), "o/r", "42", 0)
	}
	if n := r.started.Load(); n != int32(1+2*maxRecoveryLaunches) {
		t.Errorf("supervisors started = %d, want one per elapsed delay", n)
	}

	// Once the binary starts the PR is recovered and that launch is the one spent.
	r.startErr = nil
	r.advance(defaultMaxInterval + time.Minute)
	r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
	requireAttempts(t, r.budget(), "o/r", "42", 1)
}

// A refund that cannot be written keeps the attempt spent and says so on stderr (the
// entry is the same visible start failure); the unreadable file is never rewritten.
func TestRecoveryScanFailedStartKeepsTheAttemptWhenTheRefundFails(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	broken := []byte("{broken")
	realStart := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		if err := os.WriteFile(budgetFile(r.dir, "o/r", "42"), broken, 0o600); err != nil {
			r.t.Fatal(err)
		}
		_ = realStart(cmd)
		return errors.New("exec failed")
	}
	stderr := captureStderr(t)

	rep := r.scan()
	logged := stderr()

	r.requireEntries(rep, entry42(RecoveryPending, wantStartFailed))
	if got, err := os.ReadFile(budgetFile(r.dir, "o/r", "42")); err != nil || !slices.Equal(got, broken) {
		t.Errorf("attempt file = %q, %v, want the unreadable file left as it was", got, err)
	}
	if !strings.Contains(logged, "refund") {
		t.Errorf("stderr = %q, want the failed refund named", logged)
	}
}

// Only a start that spawned nothing gives its attempt back: a child that was started and
// is not confirmed (or died unconfirmed) may be running or may be a crash loop, so the
// attempt it spent stays spent and the budget still bounds it.
func TestRecoveryScanStartedChildKeepsItsAttempt(t *testing.T) {
	cases := []struct {
		name string
		wait waitResult
		want string
	}{
		{"the confirmation wait runs out", waitTimeout, wantUnconfirmed},
		{"the confirmation record cannot be read", waitUnknown, wantUnconfirmed},
		{"the child exits unconfirmed", waitChildExited, wantStartFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			r.await(tc.wait)

			r.requireEntries(r.scan(), entry42(RecoveryPending, tc.want))

			requireAttempts(t, r.budget(), "o/r", "42", 1)
			if n := r.started.Load(); n != 1 {
				t.Errorf("supervisors started = %d, want 1", n)
			}
		})
	}
}

// #1934 P1: the binary is resolved before anything is claimed, admitted or recorded, so
// a plugin refresh that removed it costs no attempt, leaves the record, the state file
// and the stores alone and is reported every scan as the visible start failure, with the
// cause on stderr only. Once it resolves again the PR starts, through that exact path.
func TestRecoveryScanMissingBinarySpendsNoAttempt(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	r.exeErr = errors.New("resolve /home/dev/.cache/secret/cenci: no such file or directory")
	stderr := captureStderr(t)

	rep := r.scanTree(true)
	logged := stderr()

	r.requireEntries(rep, entry42(RecoveryPending, wantStartFailed))
	r.requireNoStart()
	requireAttempts(t, r.budget(), "o/r", "42", 0)
	r.requireRecord(supConfirmed, 1)
	if r.released != 0 {
		t.Errorf("released = %d, want no reservation taken", r.released)
	}
	if !strings.Contains(logged, "no such file or directory") {
		t.Errorf("stderr = %q, want the resolution cause on the host", logged)
	}

	// Scanned again before the delay it is the same entry, still nothing started.
	r.advance(time.Second)
	r.requireEntries(r.scanTree(true), entry42(RecoveryPending, wantStartFailed))
	r.requireNoStart()

	// The binary is back: the PR starts, spending its first attempt, through that path.
	r.exeErr = nil
	r.advance(defaultMaxInterval + time.Minute)
	r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))
	requireAttempts(t, r.budget(), "o/r", "42", 1)
	if len(r.cmds) != 1 || r.cmds[0].Path != fakeSupervisorExe || r.cmds[0].Args[0] != fakeSupervisorExe {
		t.Fatalf("supervisor command = %+v, want it run as %s", r.cmds, fakeSupervisorExe)
	}
}

// #1934 P2: the recovered child carries none of the launch IDs or handoff values the
// daemon inherited, and exactly the handoff recovery itself appends.
func TestRecoveryScanChildEnvCarriesNoLaunchIDs(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	t.Setenv("CENCI_LAUNCH_ID", "daemon-inherited-launch-id")
	t.Setenv("CENCI_RUN_LAUNCH_ID", "daemon-inherited-run-launch-id")
	t.Setenv("CENCI_BABYSIT_GENERATION", "99")
	t.Setenv("CENCI_BABYSIT_REPO", "x/y")

	r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))

	if len(r.cmds) != 1 {
		t.Fatalf("supervisors started = %d, want 1", len(r.cmds))
	}
	counts := map[string]int{}
	for _, kv := range r.cmds[0].Env {
		counts[kv]++
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "CENCI_LAUNCH_ID", "CENCI_RUN_LAUNCH_ID":
			t.Errorf("child environment carries %q", kv)
		case "CENCI_BABYSIT_GENERATION", "CENCI_BABYSIT_REPO":
			if kv != "CENCI_BABYSIT_GENERATION=2" && kv != "CENCI_BABYSIT_REPO=o/r" {
				t.Errorf("child environment carries the inherited %q", kv)
			}
		}
	}
	for _, want := range []string{"CENCI_BABYSIT_SUPERVISOR=1", "CENCI_BABYSIT_GENERATION=2", "CENCI_BABYSIT_REPO=o/r"} {
		if counts[want] != 1 {
			t.Errorf("child environment has %q %d times, want exactly once", want, counts[want])
		}
	}
}

// #1934 P3: a state file that is oversized, a symlink or group- or other-writable is
// refused by the scan like any unreadable state: the PR is reported blocked, nothing is
// started or spent, and no file is changed (a refusal never rewrites or removes).
func TestRecoveryScanRefusesUntrustedStateFile(t *testing.T) {
	cases := []struct {
		name  string
		plant func(t *testing.T, r *recoverEnv)
	}{
		{"oversized", func(t *testing.T, r *recoverEnv) {
			big := make([]byte, maxStateBytes+1)
			for i := range big {
				big[i] = ' '
			}
			if err := os.WriteFile(r.stateFile("o/r", 42), append([]byte(`{"pr":"42"}`), big...), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a symlink to a valid state", func(t *testing.T, r *recoverEnv) {
			target := filepath.Join(t.TempDir(), "real.json")
			writeStateFile(t, target, State{PR: "42", Repo: "o/r", Agent: "claude", Status: "running", LaunchSession: "work", LaunchSocket: "/sock/a", LaunchDir: "/work/o-r"})
			if err := os.Symlink(target, r.stateFile("o/r", 42)); err != nil {
				t.Fatal(err)
			}
		}},
		{"group-writable", func(t *testing.T, r *recoverEnv) { chmodState(t, r, 0o620) }},
		{"other-writable", func(t *testing.T, r *recoverEnv) { chmodState(t, r, 0o602) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.seed("o/r", 42, supConfirmed)
			tc.plant(t, r)

			rep := r.scanTree(true)

			r.requireEntries(rep, entry42(RecoveryBlocked, wantRecordUnreadable))
			r.requireNoStart()
			requireAttempts(t, r.budget(), "o/r", "42", 0)
		})
	}
}

// chmodState writes the default state file of o/r PR 42 with mode.
func chmodState(t *testing.T, r *recoverEnv, mode os.FileMode) {
	t.Helper()
	r.writeState("o/r", 42)
	if err := os.Chmod(r.stateFile("o/r", 42), mode); err != nil {
		t.Fatal(err)
	}
}

// Review amendment 2: an attempt that cannot be recorded after a successful claim (the
// attempt file turns unreadable between the read and the record) starts nothing, gives
// the reservation back and reports the PR blocked.
func TestRecoveryScanRecordFailureAfterClaimStartsNothing(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	r.onAdmit = oneShot(func() {
		file := budgetFile(r.dir, "o/r", "42")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("{broken"), 0o600); err != nil {
			r.t.Fatal(err)
		}
	})

	r.requireEntries(r.scan(), entry42(RecoveryBlocked, wantBudgetUnreadable))

	if r.started.Load() != 0 || r.released != 1 {
		t.Errorf("supervisors started = %d, released = %d, want none started and the reservation given back", r.started.Load(), r.released)
	}
}

// P11: a scan that recovers, blocks and holds PRs for many different reasons reports
// entries that carry no path, launch ID or raw gh error.
func TestRecoveryScanEntriesArePathFree(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 1, supConfirmed)
	r.lost("o/r", 2, supRefused)
	r.lost("o/r", 3, supConfirmed)
	if err := os.WriteFile(r.recordFile("o/r", 3), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.lost("o/r", 4, supConfirmed, func(s *State) { s.LaunchSession = "gone" })
	r.lost("o/r", 5, supConfirmed)
	r.prStates["o/r#5"] = "ERROR"
	r.revive(r.lost("o/r", 6, supPending))
	requester := r.proc(false)
	if _, _, err := r.sup().request("o/r", "7", originOf("bearer-launch-id", requester), requester); err != nil {
		t.Fatal(err)
	}
	r.writeState("o/r", 7)

	rep := r.scan()

	want := map[string]RecoveryOutcome{
		"1": RecoveryRecovered, "2": RecoveryBlocked, "3": RecoveryBlocked, "4": RecoveryBlocked,
		"5": RecoveryBlocked, "6": RecoveryPending, "7": RecoveryRecovered,
	}
	got := map[string]RecoveryOutcome{}
	for _, e := range rep.Entries {
		got[e.PR] = e.Outcome
	}
	if !maps.Equal(got, want) {
		t.Errorf("outcomes by PR = %v, want %v", got, want)
	}
	r.requirePathFree(rep)
}

// P12: a start uses the recorded launch target when it is live, else the live enrolled
// session, else reports blocked; an empty recorded session or directory is a gone
// target, never the ambient tmux session; a requested record with no state file uses
// the policy's agent, the enrolled session and directory and the default interval.
func TestRecoveryScanLaunchTargetAndNoStateFile(t *testing.T) {
	cenciSock := filepath.Join(filepath.Dir(trustedTmuxSocket(t)), "cenci")
	const (
		enrolled      = `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main","dir":"/work/enrolled"}`
		enrolledNoDir = `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main"}`
		legacy        = `{"repo":"o/r","session":"main","dir":"/work/enrolled"}`
	)
	mainLive := []string{cenciSock + "|main"}
	missing := RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantTargetMissing, NextAction: wantReset}
	cases := []struct {
		name    string
		enroll  string
		noState bool
		edit    func(*State)
		live    []string
		tmuxErr error
		blocked *RecoveryEntry
		want    Options
	}{
		{name: "the recorded target is live", live: []string{"/sock/a|work"},
			want: Options{Agent: "claude", Interval: 5 * time.Minute, Session: "work", TmuxSocket: "/sock/a", Dir: "/work/o-r"}},
		{name: "the recorded target is gone and the enrolled session is live", enroll: enrolledNoDir, live: mainLive,
			want: Options{Agent: "claude", Interval: 5 * time.Minute, Session: "main", TmuxSocket: cenciSock, Dir: "/work/o-r"}},
		{name: "the recorded target is gone and nothing is enrolled", blocked: &missing},
		{name: "the recorded target is gone and the enrolled session is not live", enroll: enrolled, blocked: &missing},
		{name: "the recorded target probe fails", live: []string{"/sock/a|work"}, tmuxErr: errors.New("tmux timed out"),
			blocked: &RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantTargetUnknown}},
		// An unknown target still wins over a missing directory: a failed probe reports the
		// target unknown, never the empty or relative recorded directory as missing.
		{name: "the recorded target probe fails and the recorded directory is empty", edit: func(s *State) { s.LaunchDir = "" },
			live: []string{"/sock/a|work"}, tmuxErr: errors.New("tmux timed out"),
			blocked: &RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantTargetUnknown}},
		{name: "the recorded target probe fails and the recorded directory is relative", edit: func(s *State) { s.LaunchDir = "work/o-r" },
			live: []string{"/sock/a|work"}, tmuxErr: errors.New("tmux timed out"),
			blocked: &RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantTargetUnknown}},
		{name: "the recorded session is empty", edit: func(s *State) { s.LaunchSession = "" }, blocked: &missing},
		{name: "the recorded directory is empty", edit: func(s *State) { s.LaunchDir = "" }, live: []string{"/sock/a|work"}, blocked: &missing},
		// #1934: a recorded directory that is not absolute is as gone as an empty one.
		{name: "the recorded directory is relative", edit: func(s *State) { s.LaunchDir = "work/o-r" }, live: []string{"/sock/a|work"}, blocked: &missing},
		{name: "the recorded directory is relative and a directory is enrolled", enroll: enrolled,
			edit: func(s *State) { s.LaunchDir = "work/o-r" }, live: []string{"/sock/a|work"},
			want: Options{Agent: "claude", Interval: 5 * time.Minute, Session: "work", TmuxSocket: "/sock/a", Dir: "/work/enrolled"}},
		{name: "no state file and an enrolled repository", enroll: enrolled, noState: true, live: mainLive,
			want: Options{Agent: "claude", Interval: defaultResetInterval, Session: "main", TmuxSocket: cenciSock, Dir: "/work/enrolled"}},
		{name: "no state file and a policy with no agent", enroll: legacy, noState: true, live: mainLive,
			blocked: &RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantNoAgent}},
		{name: "no state file and an enrollment with no directory", enroll: enrolledNoDir, noState: true, live: mainLive, blocked: &missing},
		{name: "no state file and an enrolled session that is not live", enroll: enrolled, noState: true, blocked: &missing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			if tc.enroll != "" {
				withEnrollment(t, tc.enroll)
			}
			r.live = map[string]bool{}
			for _, key := range tc.live {
				r.live[key] = true
			}
			r.tmuxErr = tc.tmuxErr
			if tc.noState {
				r.seed("o/r", 42, supRequested)
			} else {
				r.lost("o/r", 42, supConfirmed, func(s *State) {
					if tc.edit != nil {
						tc.edit(s)
					}
				})
			}

			rep := r.scanTree(tc.blocked != nil)

			if tc.blocked != nil {
				r.requireEntries(rep, *tc.blocked)
				r.requireNoStart()
				requireAttempts(t, r.budget(), "o/r", "42", 0)
				return
			}
			r.requireEntries(rep, entry42(RecoveryRecovered, wantRestarted))
			if r.started.Load() != 1 {
				t.Fatalf("supervisors started = %d, want 1", r.started.Load())
			}
			got := argvOptions(t, r.cmds[0].Args)
			if got.Agent != tc.want.Agent || got.Interval != tc.want.Interval || got.Session != tc.want.Session ||
				got.TmuxSocket != tc.want.TmuxSocket || got.Dir != tc.want.Dir {
				t.Errorf("supervisor argv options = %+v, want agent, interval, session, socket and dir of %+v", got, tc.want)
			}
		})
	}
}

// #1682: a recovery start keeps the recorded target. A Core target is restarted
// with no tmux probe and on its recorded endpoint, as is the child it starts; a
// tmux session recorded with no backend stays tmux.
func TestRecoveryRestartsASupervisorOnItsRecordedBackend(t *testing.T) {
	for _, tc := range []struct {
		name, backend, endpoint, session string
		edit                             func(*State)
	}{
		{"Herdr Core", refinerun.BackendHerdr, "/run/core.sock", "", func(s *State) {
			s.LaunchBackend, s.LaunchEndpoint = refinerun.BackendHerdr, "/run/core.sock"
			s.LaunchSession, s.LaunchSocket = "", ""
		}},
		{"tmux session with no backend", refinerun.BackendTmux, "", "work", func(*State) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			t.Setenv("HC_SOCKET", "/run/other.sock")
			if tc.backend == refinerun.BackendHerdr {
				r.live = map[string]bool{}
				r.onTmux = func() { t.Error("a Core target was probed on tmux") }
			}
			r.lost("o/r", 42, supConfirmed, tc.edit)

			r.requireEntries(r.scanTree(false), entry42(RecoveryRecovered, wantRestarted))

			if r.started.Load() != 1 {
				t.Fatalf("supervisors started = %d, want 1", r.started.Load())
			}
			child := argvOptions(t, r.cmds[0].Args)
			if child.Backend != tc.backend || child.Session != tc.session || child.Dir != "/work/o-r" {
				t.Errorf("argv = %+v, want backend %s session %q in /work/o-r", child, tc.backend, tc.session)
			}
			check := func(when string) {
				s := mustReadState(t, r.stateFile("o/r", 42))
				if s.LaunchBackend != tc.backend || s.LaunchEndpoint != tc.endpoint || s.LaunchSession != tc.session || s.LaunchDir != "/work/o-r" {
					t.Errorf("%s state = %q %q %q %q, want %q %q %q", when, s.LaunchBackend, s.LaunchEndpoint, s.LaunchSession, s.LaunchDir, tc.backend, tc.endpoint, tc.session)
				}
			}
			check("arming")
			// The child, run as one foreground step: its gh reads past the PR fail.
			child.Once = true
			done := captureStdout(t)
			_, err := runWith(child, armStart{repo: "o/r"})
			_ = done()
			if err == nil {
				t.Fatal("want the stubbed gh failure of the child's tick")
			}
			check("restarted")
		})
	}
}

// Review amendment 1: a stopped or unreadable state file never restarts a PR, whatever
// the record says (`stop` that signalled the state's own supervisor only warns when it
// cannot mark the record, and then writes the stopped state file), and both files stay
// byte-identical.
func TestRecoveryScanStoppedStateFileNeverRestarts(t *testing.T) {
	files := map[string]func(r *recoverEnv){
		"a stopped state file": func(r *recoverEnv) {
			writeStateFile(r.t, r.stateFile("o/r", 42), State{PR: "42", Repo: "o/r", Status: "stopped"})
		},
		"an unreadable state file": func(r *recoverEnv) {
			if err := os.WriteFile(r.stateFile("o/r", 42), []byte("{broken"), 0o600); err != nil {
				r.t.Fatal(err)
			}
		},
	}
	for name, write := range files {
		for _, state := range []string{supConfirmed, supPending, supRequested} {
			t.Run(name+" under a "+state+" record", func(t *testing.T) {
				r := newRecoverEnv(t)
				r.seed("o/r", 42, state)
				write(r)

				rep := r.scanTree(true)

				r.requireEntries(rep, entry42(RecoveryBlocked, wantRecordUnreadable))
				r.requireNoStart()
				requireAttempts(t, r.budget(), "o/r", "42", 0)
			})
		}
	}
}

// Review amendment 1: only a requested record starts with no state file; a confirmed or
// pending one with none is blocked and starts nothing.
func TestRecoveryScanMissingStateFileOnlyRequested(t *testing.T) {
	cenciSock := filepath.Join(filepath.Dir(trustedTmuxSocket(t)), "cenci")
	for state, starts := range map[string]int32{supConfirmed: 0, supPending: 0, supRequested: 1} {
		t.Run(state, func(t *testing.T) {
			r := newRecoverEnv(t)
			withEnrollment(t, `{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"main","dir":"/work/enrolled"}`)
			r.live = map[string]bool{cenciSock + "|main": true}
			r.seed("o/r", 42, state)

			rep := r.scanTree(starts == 0)

			if r.started.Load() != starts {
				t.Errorf("supervisors started = %d, want %d", r.started.Load(), starts)
			}
			if starts == 1 {
				r.requireEntries(rep, entry42(RecoveryRecovered, wantRestarted))
				return
			}
			if len(rep.Entries) != 1 || rep.Entries[0].Outcome != RecoveryBlocked || rep.Entries[0].Reason == "" {
				t.Errorf("entries = %+v, want one blocked entry with a reason", rep.Entries)
			}
			r.requirePathFree(rep)
			requireAttempts(t, r.budget(), "o/r", "42", 0)
		})
	}
}

// Review amendment 2: an attempt file that does not decode or is writable by others
// blocks that PR alone, an untrusted attempt directory blocks every PR, nothing starts
// for a blocked PR and no unreadable file is rewritten.
func TestRecoveryScanRecoveryBudgetUnreadable(t *testing.T) {
	cases := []struct {
		name     string
		corrupt  func(t *testing.T, r *recoverEnv)
		othersOK bool
	}{
		{"an attempt file that does not decode", func(t *testing.T, r *recoverEnv) {
			if err := os.MkdirAll(filepath.Dir(budgetFile(r.dir, "o/r", "42")), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(budgetFile(r.dir, "o/r", "42"), []byte("{broken"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"an attempt file anyone can write", func(t *testing.T, r *recoverEnv) {
			if err := os.MkdirAll(filepath.Dir(budgetFile(r.dir, "o/r", "42")), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(budgetFile(r.dir, "o/r", "42"), []byte(validBudgetFile), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(budgetFile(r.dir, "o/r", "42"), 0o666); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"an untrusted attempt directory", func(t *testing.T, r *recoverEnv) {
			if err := r.budget().store.WithLock(func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(r.dir, recoveryBudgetDirName), 0o777); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			r.lost("o/r", 43, supConfirmed)
			tc.corrupt(t, r)
			before, readErr := os.ReadFile(budgetFile(r.dir, "o/r", "42"))

			rep := r.scan()

			want := []RecoveryEntry{entry42(RecoveryBlocked, wantBudgetUnreadable), {Repo: "o/r", PR: "43", Outcome: RecoveryBlocked, Reason: wantBudgetUnreadable}}
			wantStarts := int32(0)
			if tc.othersOK {
				want[1], wantStarts = RecoveryEntry{Repo: "o/r", PR: "43", Outcome: RecoveryRecovered, Reason: wantRestarted}, 1
			}
			r.requireEntries(rep, want...)
			if r.started.Load() != wantStarts {
				t.Errorf("supervisors started = %d, want %d", r.started.Load(), wantStarts)
			}
			if after, err := os.ReadFile(budgetFile(r.dir, "o/r", "42")); readErr == nil && (err != nil || string(after) != string(before)) {
				t.Errorf("the unreadable attempt file = %q (%v), want it left as %q", after, err, before)
			}
		})
	}
}

// P23 and P26: a `cenci babysit stop` or a late confirmation that lands between the
// scan's classification and its claim, observed in the gh read or in the admission
// (after the pre-claim re-read, so the claim itself must fail), leaves the record
// stopped or confirmed at its generation, starts nothing and spends no attempt.
func TestRecoveryScanClaimRaces(t *testing.T) {
	hooks := []struct {
		name   string
		run    func(r *recoverEnv)
		record string
	}{
		{"stop", func(r *recoverEnv) {
			if err := r.sup().stop("o/r", "42", 1, nil); err != nil {
				r.t.Errorf("stop: %v", err)
			}
		}, supStopped},
		{"late confirmation", func(r *recoverEnv) {
			if err := r.sup().confirm("o/r", "42", 1, r.proc(true)); err != nil {
				r.t.Errorf("confirm: %v", err)
			}
		}, supConfirmed},
	}
	for _, hook := range hooks {
		for _, at := range []string{"gh", "admit"} {
			t.Run(hook.name+" in "+at, func(t *testing.T) {
				r := newRecoverEnv(t)
				r.lost("o/r", 42, supPending)
				run := oneShot(func() { hook.run(r) })
				if at == "gh" {
					r.onGh = run
				} else {
					r.onAdmit = run
				}

				r.requireEntries(r.scan())

				r.requireRecord(hook.record, 1)
				if r.started.Load() != 0 {
					t.Errorf("supervisors started = %d, want none", r.started.Load())
				}
				requireAttempts(t, r.budget(), "o/r", "42", 0)
				wantAdmitted, wantReleased := 0, 0
				if at == "admit" {
					wantAdmitted, wantReleased = 1, 1
				}
				if len(r.admitted) != wantAdmitted || r.released != wantReleased {
					t.Errorf("admissions = %v, released = %d, want %d and %d (a stale claim gives its reservation back)", r.admitted, r.released, wantAdmitted, wantReleased)
				}
			})
		}
	}
}

// P24 and P25: a record under a repository's .cenci/pipeline directory, in a copied
// state directory or in a custom --state-dir is never read: no entry, no gh call, no
// start, and nothing under it is created, modified or removed.
func TestRecoveryScanOnlyStandardDirectory(t *testing.T) {
	dirs := map[string]string{
		"a repository's .cenci/pipeline directory": filepath.Join("repo", ".cenci", "pipeline"),
		"a copied state directory":                 "copy",
		"a custom --state-dir":                     "custom",
	}
	for name, rel := range dirs {
		t.Run(name, func(t *testing.T) {
			r := newRecoverEnv(t)
			other := filepath.Join(t.TempDir(), rel)
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			r.seedIn(openSupervision(other), "o/r", 42, supConfirmed)
			writeStateAt(t, other, "o/r", 42)
			before := snapshotTree(t, other)
			r.lost("o/r", 7, supConfirmed) // the control: a lost supervisor in the standard directory is recovered

			rep := r.scanTree(false)

			r.requireEntries(rep, RecoveryEntry{Repo: "o/r", PR: "7", Outcome: RecoveryRecovered, Reason: wantRestarted})
			if r.started.Load() != 1 || argvOptions(t, r.cmds[0].Args).PR != "7" {
				t.Errorf("supervisors started = %d, want only the standard directory's PR 7", r.started.Load())
			}
			if after := snapshotTree(t, other); !maps.Equal(before, after) {
				t.Errorf("the scan changed %s: before %v, after %v", name, before, after)
			}
		})
	}
}

// P24: a record file in the host state directory that another uid owns, or that group
// or others can write, is reported unreadable and left byte-identical.
func TestRecoveryScanUntrustedRecordFile(t *testing.T) {
	cases := map[string]func(t *testing.T, r *recoverEnv){
		"owned by another uid": func(t *testing.T, _ *recoverEnv) {
			original := supervisionUID
			supervisionUID = func() int { return os.Getuid() + 1 }
			t.Cleanup(func() { supervisionUID = original })
		},
		"writable by the group": func(t *testing.T, r *recoverEnv) {
			if err := os.Chmod(r.recordFile("o/r", 42), 0o660); err != nil {
				t.Fatal(err)
			}
		},
		"writable by others": func(t *testing.T, r *recoverEnv) {
			if err := os.Chmod(r.recordFile("o/r", 42), 0o606); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, untrust := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			untrust(t, r)

			rep := r.scanTree(true)

			r.requireEntries(rep, RecoveryEntry{Repo: "?", PR: "42", Outcome: RecoveryBlocked, Reason: wantRecordUnreadable})
			r.requireNoStart()
		})
	}
}

// P27: a repository in legacy mode (no local mode configured) whose state file records
// an agent is recovered, and another repository's work hold never reaches it.
func TestRecoveryScanRecoversLegacyModeRepository(t *testing.T) {
	r := newRecoverEnv(t)
	withEnrollment(t, `{"repo":"x/y","mode":"off"}`)
	r.lost("o/r", 42, supConfirmed)
	r.lost("x/y", 7, supConfirmed)

	r.requireEntries(r.scan(),
		entry42(RecoveryRecovered, wantRestarted),
		RecoveryEntry{Repo: "x/y", PR: "7", Outcome: RecoveryBlocked, Reason: "local mode off"})

	if r.started.Load() != 1 {
		t.Fatalf("supervisors started = %d, want only the legacy repository's", r.started.Load())
	}
	if got := argvOptions(t, r.cmds[0].Args); got.PR != "42" || got.Agent != "claude" {
		t.Errorf("started supervisor = %+v, want PR 42 with the state file's agent", got)
	}
}

// P42: a state file with no supervision record (a crash before the record existed
// belongs to #1764) gives no entry, with or without a supervision directory.
func TestRecoveryScanIgnoresAStateFileWithNoRecord(t *testing.T) {
	r := newRecoverEnv(t)
	r.writeState("o/r", 42)
	r.lost("o/r", 43, supConfirmed) // the control: the same state file with a record is recovered

	r.requireEntries(r.scanTree(false), RecoveryEntry{Repo: "o/r", PR: "43", Outcome: RecoveryRecovered, Reason: wantRestarted})

	if r.started.Load() != 1 || argvOptions(t, r.cmds[0].Args).PR != "43" {
		t.Errorf("supervisors started = %d, want only PR 43's", r.started.Load())
	}
}

// With no supervision directory the scan is an empty report and no error, and creates nothing.
func TestRecoveryScanNoSupervisionDirectory(t *testing.T) {
	r := newRecoverEnv(t)
	r.writeState("o/r", 42)
	if _, err := os.Lstat(filepath.Join(r.dir, supervisionDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the supervision directory stat = %v, want it absent", err)
	}

	rep := r.scanTree(true)

	if len(rep.Entries) != 0 || rep.Pending != 0 || rep.Recovered != 0 || rep.Blocked != 0 {
		t.Errorf("report = %+v, want it empty", rep)
	}
	r.requireNoStart()
}

// A record filed under a name that does not match its repo and PR is unreadable and untouched.
func TestRecoveryScanRecordUnderAnotherName(t *testing.T) {
	r := newRecoverEnv(t)
	r.lost("o/r", 42, supConfirmed)
	if err := os.Rename(r.recordFile("o/r", 42), r.recordFile("o/r", 43)); err != nil {
		t.Fatal(err)
	}

	rep := r.scanTree(true)

	r.requireEntries(rep, RecoveryEntry{Repo: "?", PR: "43", Outcome: RecoveryBlocked, Reason: wantRecordUnreadable})
	r.requireNoStart()
}

// The admission fails closed: a nil hook, a hook that errors and a refusal each report
// pending with a fixed reason, claim nothing and start nothing, whatever text the
// daemon gave.
func TestRecoveryScanAdmitFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *recoverEnv)
		want  string
	}{
		{"a nil admit", func(r *recoverEnv) { r.rec = NewRecovery(nil) }, wantCountUnavailable},
		{"an admit error", func(r *recoverEnv) {
			r.admitErr, r.admitReason = errors.New("count failed at /secret"), "daemon text /secret"
		}, wantCountUnavailable},
		{"a refused admission", func(r *recoverEnv) { r.admitReason = "daemon text /secret" }, wantCapReached},
		// #2111: not a count failure, so the entry says what actually refused it.
		{"another spelling", func(r *recoverEnv) {
			r.admitErr, r.admitReason = fmt.Errorf("admit: %w", ErrArmOtherSpelling), "daemon text /secret"
		}, "PR is supervised under another spelling of the repository"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.lost("o/r", 42, supConfirmed)
			tc.setup(r)

			rep := r.scanTree(true)

			r.requireEntries(rep, entry42(RecoveryPending, tc.want))
			if r.started.Load() != 0 {
				t.Errorf("supervisors started = %d, want none", r.started.Load())
			}
			requireAttempts(t, r.budget(), "o/r", "42", 0)
		})
	}
}

// A state directory whose supervision directory cannot be listed is an error with no
// path in it, never an empty report, and starts nothing.
func TestRecoveryScanUnlistableDirectoryIsAnError(t *testing.T) {
	r := newRecoverEnv(t)
	if err := os.WriteFile(filepath.Join(r.dir, supervisionDirName), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := r.rec.Scan(context.Background())

	if err == nil {
		t.Fatalf("Scan = %+v, want an error", rep)
	}
	if strings.Contains(err.Error(), r.dir) {
		t.Errorf("error %q names the state directory", err)
	}
	r.requireNoStart()
	if _, statErr := os.Stat(filepath.Join(r.dir, supervisionDirName)); statErr != nil {
		t.Errorf("the supervision path = %v, want it left alone", statErr)
	}
}

// stubSupervisorCommandLine replaces the owner command-line seam for the test (#1936).
func stubSupervisorCommandLine(t *testing.T, f func(pid int, pr string) bool) {
	t.Helper()
	original := supervisorCommandLine
	supervisorCommandLine = f
	t.Cleanup(func() { supervisorCommandLine = original })
}

// stubProcfsAvailable replaces the "is procfs readable at all" check for the test, so one
// Linux host models both a host with procfs and one without (#1936).
func stubProcfsAvailable(t *testing.T, available bool) {
	t.Helper()
	original := procfsAvailable
	procfsAvailable = func() bool { return available }
	t.Cleanup(func() { procfsAvailable = original })
}

// stubPSCommandLine replaces the bounded `ps` command-line reader for the test (#1936).
func stubPSCommandLine(t *testing.T, f func(pid int) ([]byte, error)) {
	t.Helper()
	original := psCommandLine
	psCommandLine = f
	t.Cleanup(func() { psCommandLine = original })
}

// stubPSStartTime replaces the bounded `ps` start-time reader for the test (#1987).
func stubPSStartTime(t *testing.T, f func(pid int) string) {
	t.Helper()
	original := psStartTime
	psStartTime = f
	t.Cleanup(func() { psStartTime = original })
}

// useRealSupervisionProbe installs the production probeSupervision wrapper over base for the
// test, instead of the whole-probe fake: the Darwin start read is then the real code, driven
// by the stubbed procfsAvailable and psStartTime seams (#1987).
func useRealSupervisionProbe(t *testing.T, base func(pid int) (string, bool)) {
	t.Helper()
	originalProbe, originalBase := supervisionProbe, supervisionBaseProbe
	supervisionBaseProbe, supervisionProbe = base, probeSupervision
	t.Cleanup(func() { supervisionProbe, supervisionBaseProbe = originalProbe, originalBase })
}

// forbidPSCommandLine makes any `ps` read fail the test: Linux never runs `ps`.
func forbidPSCommandLine(t *testing.T) {
	t.Helper()
	stubPSCommandLine(t, func(pid int) ([]byte, error) {
		t.Fatalf("ps was run for pid %d on a host where the command line is read another way", pid)
		return nil, nil
	})
}

// confirmedOwner seeds generation 1 of repo#pr as confirmed with an owner recorded with
// start and probed as answer, plus the state file a recovery would read.
func (r *recoverEnv) confirmedOwner(repo string, pr int, start string, answer probeAnswer) procID {
	r.t.Helper()
	n := strconv.Itoa(pr)
	requester := r.proc(false)
	sup := r.sup()
	if _, _, err := sup.request(repo, n, originOf("", requester), requester); err != nil {
		r.t.Fatalf("seed request: %v", err)
	}
	owner := procID{PID: r.nextPID, Start: start}
	r.nextPID++
	r.probe.set(owner.PID, answer)
	if err := sup.confirm(repo, n, 1, owner); err != nil {
		r.t.Fatalf("seed confirm: %v", err)
	}
	r.writeState(repo, pr)
	return owner
}

// unverifiedOwner is o/r PR 42 on a host that cannot read process start times: the owner
// was recorded with none and the probe answers live with none.
func (r *recoverEnv) unverifiedOwner() procID {
	r.t.Helper()
	return r.confirmedOwner("o/r", 42, "", probeAnswer{alive: true})
}

func wantUnverifiedEntry() RecoveryEntry {
	return RecoveryEntry{Repo: "o/r", PR: "42", Outcome: RecoveryBlocked, Reason: wantLivenessUnverified, NextAction: wantUnverifiedNext}
}

// #1936 (ticket AC): a live owner whose start time cannot be read and whose command line
// is not the PR's supervisor may be a reused pid. The scan reports it blocked with the
// fixed reason and next action, on every scan, and starts, spends and changes nothing.
func TestRecoveryScanUnverifiedLivenessIsAVisibleBlockedEntry(t *testing.T) {
	r := newRecoverEnv(t)
	owner := r.unverifiedOwner()
	stubSupervisorCommandLine(t, func(pid int, pr string) bool {
		if pid != owner.PID || pr != "42" {
			t.Errorf("command line checked for pid %d, PR %q, want the owner %d and PR 42", pid, pr, owner.PID)
		}
		return false
	})

	for range 3 {
		rep := r.scanTree(true)

		r.requireEntries(rep, wantUnverifiedEntry())
		r.requireNoStart()
		requireAttempts(t, r.budget(), "o/r", "42", 0)
		r.requireRecord(supConfirmed, 1)
		r.advance(time.Minute)
	}
}

// #1936: the same with the real command-line check. It cannot read the pid's command line
// (procfs is readable here, the fake pid has no entry), which is "not confirmed", so the
// entry is still reported.
func TestRecoveryScanUnverifiedLivenessUnreadableCommandLineIsReported(t *testing.T) {
	r := newRecoverEnv(t)
	stubProcfsAvailable(t, true)
	forbidPSCommandLine(t)
	r.unverifiedOwner() // the real supervisorCommandLine: the fake pid has no /proc entry

	rep := r.scanTree(true)

	r.requireEntries(rep, wantUnverifiedEntry())
	r.requireNoStart()
	requireAttempts(t, r.budget(), "o/r", "42", 0)
}

// #1936: an owner whose command line names the PR's supervisor is accepted as live and
// reports nothing, and its attempt count settles after the healthy window as before.
func TestRecoveryScanUnverifiedLivenessVerifiedSupervisorSettlesTheBudget(t *testing.T) {
	r := newRecoverEnv(t)
	r.unverifiedOwner()
	stubSupervisorCommandLine(t, func(_ int, pr string) bool { return pr == "42" })
	if err := r.budget().record("o/r", "42", scanBase.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	r.requireEntries(r.scan())
	requireAttempts(t, r.budget(), "o/r", "42", 1)

	r.advance(2 * defaultMaxInterval)
	r.requireEntries(r.scan())

	requireAttempts(t, r.budget(), "o/r", "42", 0)
	r.requireNoStart()
}

// #1936: an unverified owner never settles the budget, however long it has been live,
// so a lost supervisor behind a reused pid keeps its spent attempts.
func TestRecoveryScanUnverifiedLivenessDoesNotSettleTheBudget(t *testing.T) {
	r := newRecoverEnv(t)
	r.unverifiedOwner()
	stubSupervisorCommandLine(t, func(int, string) bool { return false })
	if err := r.budget().record("o/r", "42", scanBase.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	r.advance(2 * defaultMaxInterval)

	rep := r.scan()

	requireAttempts(t, r.budget(), "o/r", "42", 1)
	r.requireEntries(rep, wantUnverifiedEntry())
	r.requireNoStart()
}

// #1936: Linux does not change. An owner whose start time the probe can read is judged
// by the start time alone, and its command line is never consulted: a recorded and a
// probed start time that agree are live, report nothing and settle the budget. A record
// with no recorded start time is not this case: it still reads its command line (#1987).
func TestRecoveryScanUnverifiedLivenessLeavesReadableStartTimesAlone(t *testing.T) {
	cases := []struct {
		name     string
		recorded string
		probed   probeAnswer
	}{
		{"a recorded start time that matches the probed one", "5", probeAnswer{start: "5", alive: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.confirmedOwner("o/r", 42, tc.recorded, tc.probed)
			stubSupervisorCommandLine(t, func(pid int, pr string) bool {
				t.Fatalf("the command line of pid %d (PR %s) was read although its start time is readable", pid, pr)
				return false
			})
			if err := r.budget().record("o/r", "42", scanBase.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}

			r.requireEntries(r.scan())

			requireAttempts(t, r.budget(), "o/r", "42", 0)
			r.requireNoStart()
		})
	}
}

// #1987 P24: a record written before the upgrade has an empty owner start. Its owner now
// probes with a start, but the command line is still read (the #1936 check): a command line
// that is not the PR's supervisor is the visible `supervisor liveness unverified` entry, and
// the PR's own supervisor reports nothing.
func TestRecoveryScanUnverifiedLivenessEmptyRecordedStartStillReadsTheCommandLine(t *testing.T) {
	cases := []struct {
		name       string
		supervisor bool
		want       []RecoveryEntry
	}{
		{"a command line that is not the supervisor's", false, []RecoveryEntry{wantUnverifiedEntry()}},
		{"the PR's own supervisor command line", true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			owner := r.confirmedOwner("o/r", 42, "", probeAnswer{start: "7", alive: true})
			read := false
			stubSupervisorCommandLine(t, func(pid int, pr string) bool {
				read = true
				if pid != owner.PID || pr != "42" {
					t.Errorf("command line checked for pid %d, PR %q, want the owner %d and PR 42", pid, pr, owner.PID)
				}
				return tc.supervisor
			})

			rep := r.scan()

			if !read {
				t.Error("the command line was never read although the record has no owner start time")
			}
			r.requireEntries(rep, tc.want...)
			r.requireNoStart()
		})
	}
}

// #1936: the unverified scans leave no backoff behind. When the owner then dies the
// record is stale and the very next scan recovers it, with no retry delay carried over.
func TestRecoveryScanUnverifiedLivenessCarriesNoBackoffIntoRecovery(t *testing.T) {
	r := newRecoverEnv(t)
	owner := r.unverifiedOwner()
	stubSupervisorCommandLine(t, func(int, string) bool { return false })
	r.confirmAsNewProcess()
	for range 4 {
		r.requireEntries(r.scan(), wantUnverifiedEntry())
		r.advance(time.Minute)
	}
	r.probe.set(owner.PID, probeAnswer{}) // the supervisor dies

	r.requireEntries(r.scan(), entry42(RecoveryRecovered, wantRestarted))

	if r.started.Load() != 1 {
		t.Errorf("supervisors started = %d, want 1 on the scan after the owner died", r.started.Load())
	}
	requireAttempts(t, r.budget(), "o/r", "42", 1)
}

// #1936: on a host without procfs the command line is read with a bounded `ps`. A healthy
// supervisor is confirmed by it: no entry, and the attempt count settles after the
// healthy window as it does on Linux.
func TestRecoveryScanUnverifiedLivenessWithoutProcfsPSConfirmsTheSupervisor(t *testing.T) {
	r := newRecoverEnv(t)
	owner := r.unverifiedOwner() // the real supervisorCommandLine: the fake pid has no /proc entry
	stubProcfsAvailable(t, false)
	stubPSCommandLine(t, func(pid int) ([]byte, error) {
		if pid != owner.PID {
			t.Errorf("ps read pid %d, want the owner %d", pid, owner.PID)
		}
		return []byte("/home/dev/.local/bin/cenci babysit 42 --agent claude\n"), nil
	})
	if err := r.budget().record("o/r", "42", scanBase.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	r.requireEntries(r.scan())
	requireAttempts(t, r.budget(), "o/r", "42", 1)

	r.advance(2 * defaultMaxInterval)
	r.requireEntries(r.scan())

	requireAttempts(t, r.budget(), "o/r", "42", 0)
	r.requireNoStart()
}

// #1987 P8: on a host without procfs the supervision probe gives the owner a start identity
// read through `ps`. A confirmed record whose owner start was recorded that way and whose pid
// now probes a different start is a reused pid: the record is stale and recovered. With the
// same start it is the live owner and nothing happens. The real probeSupervision runs over
// the stubbed procfs and `ps` start-time seams.
func TestRecoveryScanDarwinStartMismatchIsStaleAndRecovered(t *testing.T) {
	const recordedStart = "1781000000"
	cases := []struct {
		name      string
		probed    string
		want      []RecoveryEntry
		wantStart int32
	}{
		{"the pid now probes the same start", recordedStart, nil, 0},
		{"the pid now probes a different start", "1781000999", []RecoveryEntry{entry42(RecoveryRecovered, wantRestarted)}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			stubProcfsAvailable(t, false)
			useRealSupervisionProbe(t, r.probe.probe)
			stubSupervisorCommandLine(t, func(pid int, pr string) bool {
				t.Fatalf("the command line of pid %d (PR %s) was read although both start times are readable", pid, pr)
				return false
			})
			pidStart := recordedStart
			stubPSStartTime(t, func(int) string { return pidStart })
			requester := r.proc(false)
			sup := r.sup()
			if _, _, err := sup.request("o/r", "42", originOf("", requester), requester); err != nil {
				t.Fatalf("seed request: %v", err)
			}
			pid := r.nextPID
			r.nextPID++
			r.probe.set(pid, probeAnswer{alive: true}) // the base probe: alive, no readable start

			owner := procOf(pid)

			if owner.Start == "" {
				t.Fatal("the owner was recorded with no start time, want one read through ps")
			}
			if err := sup.confirm("o/r", "42", 1, owner); err != nil {
				t.Fatalf("seed confirm: %v", err)
			}
			r.writeState("o/r", 42)
			pidStart = tc.probed

			r.requireEntries(r.scan(), tc.want...)

			if n := r.started.Load(); n != tc.wantStart {
				t.Errorf("supervisors started = %d, want %d", n, tc.wantStart)
			}
		})
	}
}

// #1936: on a host without procfs every other `ps` outcome is "not confirmed": another
// process holding the pid, a PR number that is not this one's, a `ps` that fails or times
// out, and one that prints nothing. Each reports the visible entry and keeps the budget.
func TestRecoveryScanUnverifiedLivenessWithoutProcfsPSDoesNotConfirm(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		err  error
	}{
		{name: "another process holds the pid", out: []byte("/usr/sbin/sshd -D\n")},
		{name: "a supervisor of another PR", out: []byte("/usr/bin/cenci babysit 7 --agent claude\n")},
		{name: "ps fails", err: errors.New("ps exited 1")},
		{name: "ps times out", err: context.DeadlineExceeded},
		{name: "ps prints nothing"},
		{name: "ps prints only white space", out: []byte("  \n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecoverEnv(t)
			r.unverifiedOwner()
			stubProcfsAvailable(t, false)
			stubPSCommandLine(t, func(int) ([]byte, error) { return tc.out, tc.err })
			if err := r.budget().record("o/r", "42", scanBase.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			r.advance(2 * defaultMaxInterval)

			rep := r.scan()

			r.requireEntries(rep, wantUnverifiedEntry())
			requireAttempts(t, r.budget(), "o/r", "42", 1)
			r.requireNoStart()
		})
	}
}

// #1936: Linux never runs `ps`. Where procfs is readable, a command line that cannot be
// read (a hidden or reused pid) is "not confirmed" on its own.
func TestRecoveryScanUnverifiedLivenessWithProcfsNeverRunsPS(t *testing.T) {
	r := newRecoverEnv(t)
	r.unverifiedOwner() // no /proc entry for the fake pid
	stubProcfsAvailable(t, true)
	forbidPSCommandLine(t)

	rep := r.scan()

	r.requireEntries(rep, wantUnverifiedEntry())
	r.requireNoStart()
	requireAttempts(t, r.budget(), "o/r", "42", 0)
}

// #1936: an owner whose start time is readable is judged by it alone: neither the command
// line nor `ps` is consulted, on a host with procfs or without.
func TestRecoveryScanReadableStartTimeNeverConsultsTheCommandLineOrPS(t *testing.T) {
	for _, procfs := range []bool{true, false} {
		t.Run(fmt.Sprintf("procfs available %v", procfs), func(t *testing.T) {
			r := newRecoverEnv(t)
			r.confirmedOwner("o/r", 42, "5", probeAnswer{start: "5", alive: true})
			stubProcfsAvailable(t, procfs)
			forbidPSCommandLine(t)
			stubSupervisorCommandLine(t, func(pid int, pr string) bool {
				t.Fatalf("the command line of pid %d (PR %s) was read although its start time is readable", pid, pr)
				return false
			})
			if err := r.budget().record("o/r", "42", scanBase.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}

			r.requireEntries(r.scan())

			requireAttempts(t, r.budget(), "o/r", "42", 0)
			r.requireNoStart()
		})
	}
}

// #1936: a record that was stale when the scan classified it but is an unverified live
// owner by the lock-free re-read is not claimed over.
func TestRecoveryScanUnverifiedLivenessIsNotClaimedAtTheReread(t *testing.T) {
	r := newRecoverEnv(t)
	owner := r.confirmedOwner("o/r", 42, "", probeAnswer{}) // gone when classified
	stubSupervisorCommandLine(t, func(int, string) bool { return false })
	r.onGh = oneShot(func() { r.probe.set(owner.PID, probeAnswer{alive: true}) })

	rep := r.scan()

	if r.ghCalls == 0 {
		t.Fatal("the scan never read the PR, so it never reached the re-read")
	}
	r.requireEntries(rep)
	r.requireNoStart()
	requireAttempts(t, r.budget(), "o/r", "42", 0)
	r.requireRecord(supConfirmed, 1)
}
