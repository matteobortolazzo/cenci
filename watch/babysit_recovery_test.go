package main_test

// The end-to-end proof of babysit supervision recovery (#1851, part of #1740).
//
// Every scenario drives the real babysit.Recovery.Scan over a temporary state directory;
// only the host effects are replaced (cenci_testhooks seams): gh, the tmux probe, the
// supervisor start (a real child of this test binary running the argv the production arm
// built) and the clock. The production confirmation wait is never replaced, so a rejected
// supervisor exits on its own, asserted before any cleanup. The test binary is also the
// helper (init): a fresh daemon, the supervisor, an idle pid holder or the scripted gh,
// each running only after e2eGuard proves the parent test set it up.
//
// A signal is sent only by e2eKillOwned, to a child started through the handle held, while
// the pid still has the start time read at the start; a pid from a record or state file is
// never signalled and an unknown fails the test.
//
// "Owner checks" counts every owner-versus-uid comparison (a state file read checks its
// path and the opened file, so it counts twice); "state-file reads" the state files
// opened; "record reads" the record and attempt files read. The confirmation wait's
// polling is counted apart and never asserted.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

const (
	e2eRepo    = "o/r"
	e2ePR      = "42"
	e2eStateGh = "pr view 42 --repo o/r --json state"
	e2eRepoGh  = "repo view --json nameWithOwner --jq .nameWithOwner"
	// e2eArmGh is the one read the supervisor start itself makes: the PR as the arm pins it.
	e2eArmGh  = "pr view 42 --repo o/r --json number,title,state,headRefName,headRefOid,mergedAt,closingIssuesReferences,url,baseRefName,mergeable,mergeStateStatus,isDraft,changedFiles,additions,deletions,files,isCrossRepository,baseRefOid"
	e2ePRJSON = `{"number":42,"title":"t","state":"OPEN","headRefName":"feature","headRefOid":"sha-1","baseRefName":"main","url":"https://example.invalid/o/r/pull/42","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","isDraft":false,"isCrossRepository":false,"closingIssuesReferences":[{"number":7}],"files":[]}`

	e2eRoleEnv    = "CENCI_E2E_RECOVERY_ROLE"
	e2eOutEnv     = "CENCI_E2E_RECOVERY_OUT"
	e2eGhDirEnv   = "CENCI_E2E_GH_DIR"
	e2eTokenEnv   = "CENCI_E2E_RECOVERY_TOKEN"
	e2eRootEnv    = "CENCI_E2E_RECOVERY_ROOT"
	e2eSocketsEnv = "CENCI_E2E_RECOVERY_SOCKETS"
	e2eTokenFile  = ".e2e-recovery-token"

	e2eWallMax     = 20 * time.Second // the counts are exact; wall time is only bounded
	e2eExitWait    = 20 * time.Second
	e2eBarrierWait = 10 * time.Second
	e2eHelperMax   = 2 * time.Minute // a detached helper nobody reaped still ends
)

// -- helper processes ---------------------------------------------------------

// init runs before TestMain, so a helper never builds the cenci binary or runs a test.
func init() {
	if filepath.Base(os.Args[0]) == "gh" {
		e2eGuard(os.Getenv(e2eGhDirEnv))
		e2eGhMain() // the scripted gh of a merge-gate world: a symlink to this binary
	}
	switch os.Getenv(e2eRoleEnv) {
	case "":
		return
	case "idle":
		e2eGuard()
		time.Sleep(e2eHelperMax)
		os.Exit(0)
	case "supervisor":
		e2eGuard(e2eArg(os.Args, "--state-dir"))
		e2eSupervisorMain()
	case "daemon":
		e2eGuard(os.Getenv(e2eOutEnv))
		e2eDaemonMain()
	}
	os.Exit(2)
}

// e2eAllowedEnv is every variable of a guarded family a helper may see with a value: the
// ones the parent sets on purpose and the three gh adds to its own environment (execGh).
var e2eAllowedEnv = map[string]bool{
	e2eRoleEnv: true, e2eOutEnv: true, e2eGhDirEnv: true, e2eTokenEnv: true, e2eRootEnv: true, e2eSocketsEnv: true,
	"CENCI_SOCKET_DIR": true, "CENCI_BABYSIT_SUPERVISOR": true, "CENCI_BABYSIT_GENERATION": true, "CENCI_BABYSIT_REPO": true,
	"XDG_STATE_HOME": true, "XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "GH_CONFIG_DIR": true,
	"GH_PROMPT_DISABLED": true, "GH_NO_UPDATE_NOTIFIER": true, "GH_PAGER": true,
}

var e2eGuardedPrefixes = []string{"CENCI_", "XDG_", "TMUX", "GH_", "GITHUB_"}

// e2eResolve is p with symlinks resolved (a path that does not exist yet through its
// directory), or false for a relative or empty path.
func e2eResolve(p string) (string, bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r, true
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	return filepath.Join(dir, filepath.Base(p)), err == nil
}

func e2eInside(p, root string) bool {
	r, ok := e2eResolve(p)
	return ok && strings.HasPrefix(r, root+string(filepath.Separator))
}

// e2eVerifiedRoot is dir, resolved, when it holds the token file the parent wrote and
// the token in the environment is that file's content.
func e2eVerifiedRoot(dir string) (string, bool) {
	root, ok := e2eResolve(dir)
	body, err := os.ReadFile(filepath.Join(root, e2eTokenFile))
	token := os.Getenv(e2eTokenEnv)
	return root, ok && err == nil && token != "" && string(body) == token
}

// e2eGuard exits 2 unless the parent test set this helper up: the token files in its
// root and socket directory, every directory variable inside them, no ambient variable of
// a guarded family the parent did not set, and every extra path (which must be non-empty)
// inside the root.
func e2eGuard(paths ...string) {
	refuse := func(why string) {
		fmt.Fprintln(os.Stderr, "recovery e2e helper refused to run:", why)
		os.Exit(2)
	}
	root, ok := e2eVerifiedRoot(os.Getenv(e2eRootEnv))
	if !ok {
		refuse("no parent token")
	}
	sockets, ok := e2eVerifiedRoot(os.Getenv(e2eSocketsEnv))
	if !ok {
		refuse("no parent token for the socket directory")
	}
	for _, env := range os.Environ() {
		k, v, _ := strings.Cut(env, "=")
		if v != "" && !e2eAllowedEnv[k] && slices.ContainsFunc(e2eGuardedPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			refuse("ambient variable " + k)
		}
	}
	for _, k := range []string{"HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "GH_CONFIG_DIR", "PATH"} {
		if !e2eInside(os.Getenv(k), root) {
			refuse(k + " is not inside the parent's temporary root")
		}
	}
	if dir, ok := e2eResolve(os.Getenv("CENCI_SOCKET_DIR")); !ok || dir != sockets {
		refuse("CENCI_SOCKET_DIR is not the parent's socket root")
	}
	for _, k := range []string{"TMUX", "TMUX_PANE", "CENCI_SANDBOX", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST"} {
		if os.Getenv(k) != "" {
			refuse(k + " is set")
		}
	}
	for _, p := range paths {
		if !e2eInside(p, root) {
			refuse("a required path is empty or not inside the parent's temporary root")
		}
	}
}

func e2eArg(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// e2eGhMain is the scripted `gh`: it logs the call to calls.log and answers from
// answers.json (an exact call, else the longest key ending in `*` that prefixes it), and
// fails any other call.
func e2eGhMain() {
	dir := os.Getenv(e2eGhDirEnv)
	line := strings.Join(os.Args[1:], " ")
	if f, err := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = fmt.Fprintln(f, line)
		_ = f.Close()
	}
	var answers map[string]string
	if raw, err := os.ReadFile(filepath.Join(dir, "answers.json")); err == nil {
		_ = json.Unmarshal(raw, &answers)
	}
	best := ""
	for k := range answers {
		if prefix, ok := strings.CutSuffix(k, "*"); ok && strings.HasPrefix(line, prefix) && len(k) > len(best) {
			best = k
		}
	}
	if _, exact := answers[line]; exact {
		best = line
	}
	if best == "" {
		fmt.Fprintln(os.Stderr, "fake gh: no answer for this call")
		os.Exit(1)
	}
	fmt.Print(answers[best])
	os.Exit(0)
}

// e2eSupervisorMain is the detached supervisor: the real babysit.Run over the argv the
// recovery start built, whose handoff environment makes it confirm exactly the claimed
// generation, or exit when that confirmation is rejected.
func e2eSupervisorMain() {
	time.AfterFunc(e2eHelperMax, func() { os.Exit(3) })
	args := os.Args[1:]
	if len(args) < 2 || args[0] != "babysit" {
		fmt.Fprintln(os.Stderr, "supervisor helper: unexpected argv")
		os.Exit(2)
	}
	interval, err := time.ParseDuration(e2eArg(args, "--interval"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "supervisor helper:", err)
		os.Exit(2)
	}
	err = babysit.Run(babysit.Options{PR: args[1], Agent: e2eArg(args, "--agent"), Interval: interval, StateDir: e2eArg(args, "--state-dir"),
		Session: e2eArg(args, "--session"), Dir: e2eArg(args, "--dir"), TmuxSocket: e2eArg(args, "--tmux-socket")})
	if err != nil {
		fmt.Fprintln(os.Stderr, "cenci babysit:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

type e2eProc struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

func e2eAlive(p e2eProc) bool { return !capacity.ProcessGone(capacity.ProbeProcess, p.PID, p.Start) }

func e2eWaitGone(p e2eProc, d time.Duration) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline) && e2eAlive(p); {
		time.Sleep(10 * time.Millisecond)
	}
	return !e2eAlive(p)
}

// e2eOwned is a process this code started itself: the handle it started it with and the
// start time read right after. It is the only thing a signal is ever sent to.
type e2eOwned struct {
	e2eProc
	cmd *exec.Cmd
}

// e2eKillOwned is the one place a fixture process is signalled. The process must have
// been started through o.cmd and its pid must still have the start time recorded at the
// start; anything else is refused and nothing is signalled. The signal goes through the
// *os.Process handle, never a bare pid.
func e2eKillOwned(o e2eOwned) error {
	if o.cmd == nil || o.cmd.Process == nil || o.cmd.Process.Pid != o.PID || o.Start == "" {
		return fmt.Errorf("pid %d is not a process this test started with a known start time: not signalled", o.PID)
	}
	start, alive := capacity.ProbeProcess(o.PID)
	if !alive {
		return nil
	}
	if start != o.Start {
		return fmt.Errorf("pid %d now has start time %q, not the recorded %q: not signalled", o.PID, start, o.Start)
	}
	if err := o.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// e2eInPoll reports whether the caller is inside the production confirmation wait, whose
// poll count depends on how fast the child starts.
func e2eInPoll() bool {
	pcs := make([]uintptr, 24)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for f, more := frames.Next(); ; f, more = frames.Next() {
		if strings.HasSuffix(f.Function, ".defaultAwaitConfirmation") {
			return true
		}
		if !more {
			return false
		}
	}
}

// e2eStart starts cmd and reads its start time. A child whose start time cannot be read
// is killed and waited through the original handle at once and reported as an error: it
// is never tracked.
func e2eStart(cmd *exec.Cmd) (e2eOwned, error) {
	if err := cmd.Start(); err != nil {
		return e2eOwned{}, err
	}
	start, _ := capacity.ProbeProcess(cmd.Process.Pid)
	if start == "" {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return e2eOwned{}, fmt.Errorf("pid %d has no readable start time: killed and not tracked", cmd.Process.Pid)
	}
	return e2eOwned{e2eProc: e2eProc{PID: cmd.Process.Pid, Start: start}, cmd: cmd}, nil
}

// e2eSpawn runs cmd, the supervisor command the production arm built, as a helper of
// this test binary with the given role: same argv, scrubbed environment, log and session.
func e2eSpawn(cmd *exec.Cmd, role string) (e2eOwned, error) {
	exe, err := os.Executable()
	if err != nil {
		return e2eOwned{}, err
	}
	cmd.Path, cmd.Err = exe, nil
	cmd.Args = append([]string{exe}, cmd.Args[min(1, len(cmd.Args)):]...)
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, e2eRoleEnv+"="+role)
	return e2eStart(cmd)
}

// e2eChildReport is what the fresh daemon helper wrote.
type e2eChildReport struct {
	PID         int                    `json:"pid"`
	Report      babysit.RecoveryReport `json:"report"`
	Err         string                 `json:"err"`
	Launches    int                    `json:"launches"`
	Admits      int                    `json:"admits"`
	Gh          []string               `json:"gh"`
	Probes      int                    `json:"probes"`
	OwnerChecks babysit.OwnerChecks    `json:"ownerChecks"`
	ElapsedMs   int64                  `json:"elapsedMs"`
	Spawned     []e2eProc              `json:"spawned"`
}

func (c e2eChildReport) counts() e2eCounts {
	return e2eCounts{Launches: c.Launches, GhCalls: len(c.Gh), Probes: c.Probes, Checks: c.OwnerChecks, Wall: time.Duration(c.ElapsedMs) * time.Millisecond}
}

// e2eDaemonMain is a fresh daemon process: no retry memo, no reservation, no state of the
// daemon that died. It runs one real recovery scan over the state directory its
// environment names, with the same host seams and its own counters, writes its report
// and waits on stdin. The supervisors it started are its children: when stdin closes (or
// the parent dies) it ends them through its own handles and exits.
func e2eDaemonMain() {
	var (
		mu       sync.Mutex
		gh       []string
		launches int
		admits   int
		spawned  []e2eOwned
		probes   atomic.Int32
	)
	read, _ := babysit.CountOwnerChecksForTest()
	babysit.SetSupervisionProbeForTest(func(pid int) (string, bool) {
		if !e2eInPoll() {
			probes.Add(1)
		}
		return capacity.ProbeProcess(pid)
	})
	babysit.SetRecoveryHostForTest(babysit.RecoveryHost{
		Gh: func(args ...string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			line := strings.Join(args, " ")
			gh = append(gh, line)
			switch line {
			case e2eStateGh:
				return `{"state":"OPEN"}`, "", nil
			case e2eArmGh:
				return e2ePRJSON, "", nil
			}
			return "", "unexpected gh call", fmt.Errorf("unexpected gh call: %s", line)
		},
		HasSession: func(string, string) (bool, error) { return true, nil },
		Start: func(cmd *exec.Cmd) error {
			mu.Lock()
			defer mu.Unlock()
			launches++
			p, err := e2eSpawn(cmd, "supervisor")
			if err == nil {
				spawned = append(spawned, p)
			}
			return err
		},
	})
	rec := babysit.NewRecovery(func(string, string) (func(), string, error) {
		mu.Lock()
		defer mu.Unlock()
		admits++
		return func() {}, "", nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	began := time.Now()
	rep, err := rec.Scan(ctx)
	out := e2eChildReport{PID: os.Getpid(), Report: rep, Launches: launches, Admits: admits, Gh: gh,
		Probes: int(probes.Load()), OwnerChecks: read(), ElapsedMs: time.Since(began).Milliseconds()}
	for _, o := range spawned {
		out.Spawned = append(out.Spawned, o.e2eProc)
	}
	if err != nil {
		out.Err = err.Error()
	}
	// Every exit path ends the children this helper started first, through their handles
	// (os.Exit skips defers, so it is called explicitly before each one).
	exit := func(code int) {
		mu.Lock()
		defer mu.Unlock()
		for _, o := range spawned {
			if err := e2eKillOwned(o); err != nil {
				fmt.Fprintln(os.Stderr, "daemon helper:", err)
				code = 1
			}
		}
		// The production confirmation wait already owns cmd.Wait on these handles, so a
		// second Wait here would race it: the exit is observed through the retained identity.
		for _, o := range spawned {
			if !e2eWaitGone(o.e2eProc, 5*time.Second) {
				fmt.Fprintf(os.Stderr, "daemon helper: pid %d did not exit\n", o.PID)
				code = 1
			}
		}
		os.Exit(code)
	}
	body, merr := json.Marshal(out)
	dest := os.Getenv(e2eOutEnv) // validated non-empty and inside the root by e2eGuard
	if merr != nil || os.WriteFile(dest+".tmp", body, 0o600) != nil || os.Rename(dest+".tmp", dest) != nil {
		exit(1)
	}
	_, _ = io.Copy(io.Discard, os.Stdin) // the parent closes stdin, or dies, when the supervisors may end
	exit(0)
}

// e2eHelper is a fresh daemon helper this test started; closing its stdin is how the
// test tells it to end its supervisors and exit.
type e2eHelper struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan error
	log   *bytes.Buffer
	shut  bool
}

// shutdown closes the helper's stdin and requires it to exit on its own; only a helper
// that does not is killed (through its own handle, then waited), and the test fails.
func (h *e2eHelper) shutdown(t *testing.T) {
	t.Helper()
	if h.shut {
		return
	}
	h.shut = true
	_ = h.stdin.Close()
	select {
	case err := <-h.done:
		if err != nil {
			t.Errorf("a fresh daemon helper exited with %v\n%s", err, h.log.String())
		}
	case <-time.After(e2eExitWait):
		_ = h.cmd.Process.Kill()
		t.Errorf("a fresh daemon helper did not exit on its own after its stdin closed (killed: %v)\n%s", <-h.done, h.log.String())
	}
}

// -- the world ----------------------------------------------------------------

// e2eWorld is one scenario's isolated host: temporary directories and environment, fake
// gh and tmux shims, and the recovery seams with their counters.
type e2eWorld struct {
	t      *testing.T
	root   string // every helper path is inside it
	state  string // XDG_STATE_HOME
	config string // XDG_CONFIG_HOME
	shims  string
	ticks  bool // a scripted gh answers a supervisor's ticks; the fake tmux may then be asked

	ciAttempts, conflictAttempts int  // repair budgets already spent, seeded into the state file
	ciPaused                     bool // a CI-repair pause already notified, seeded into the state file

	mu       sync.Mutex
	calls    []string // what the in-process gh hook saw
	childGh  []string // what the fresh daemon helpers' gh hooks saw
	down     bool
	sessions map[string]bool
	spawned  []e2eOwned // supervisors the in-process start launched: signalled only through their handles
	observed []e2eProc  // supervisors a fresh daemon helper launched: never signalled by the test
	idles    []e2eOwned
	helpers  []*e2eHelper
	argvs    [][]string
	// beforeStart runs inside the supervisor start, after the claim was written and before the child exists.
	beforeStart func()

	launches atomic.Int32
	probes   atomic.Int32
	clock    atomic.Int64 // unix nanoseconds; 0 reads the real clock
	checks   func() babysit.OwnerChecks
}

// e2eScrubEnv clears every ambient variable of the families that decide where cenci
// reads, writes and signals, and the helper sentinels; the world then sets its own.
func e2eScrubEnv(t *testing.T) {
	t.Helper()
	for _, env := range os.Environ() {
		k, _, _ := strings.Cut(env, "=")
		if slices.ContainsFunc(e2eGuardedPrefixes, func(p string) bool { return strings.HasPrefix(k, p) }) {
			t.Setenv(k, "")
		}
	}
}

func newE2EWorld(t *testing.T) *e2eWorld {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("process start times are read through /proc, which only Linux has")
	}
	root := t.TempDir()
	w := &e2eWorld{t: t, root: root, state: filepath.Join(root, "state"), config: filepath.Join(root, "config"),
		shims: filepath.Join(root, "shims"), sessions: map[string]bool{"work": true}}
	sockets, err := os.MkdirTemp("", "cenci") // short: the tier-1 socket override is used verbatim
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	var tokenBytes [16]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		t.Fatal(err)
	}
	token := hex.EncodeToString(tokenBytes[:])
	for _, d := range []string{filepath.Join(root, "home"), w.state, w.config, w.shims, filepath.Join(root, "ghconfig"), sockets} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{root, sockets} {
		if err := os.WriteFile(filepath.Join(d, e2eTokenFile), []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"gh", "tmux"} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> \"" + filepath.Join(w.shims, name+".log") + "\"\necho \"fake " + name + ": not available in this test\" >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(w.shims, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e2eScrubEnv(t)
	for k, v := range map[string]string{
		e2eTokenEnv: token, e2eRootEnv: root, e2eSocketsEnv: sockets, "HOME": filepath.Join(root, "home"),
		"XDG_STATE_HOME": w.state, "XDG_CONFIG_HOME": w.config, "XDG_CACHE_HOME": filepath.Join(root, "cache"),
		"CENCI_SOCKET_DIR": sockets, "GH_CONFIG_DIR": filepath.Join(root, "ghconfig"), "PATH": w.shims,
	} {
		t.Setenv(k, v)
	}

	t.Cleanup(w.reap) // runs last: a safety net after every assertion
	var restoreChecks func()
	w.checks, restoreChecks = babysit.CountOwnerChecksForTest()
	t.Cleanup(restoreChecks)
	t.Cleanup(babysit.SetSupervisionClockForTest(func() time.Time {
		if ns := w.clock.Load(); ns != 0 {
			return time.Unix(0, ns)
		}
		return time.Now()
	}))
	t.Cleanup(babysit.SetSupervisionProbeForTest(func(pid int) (string, bool) {
		if !e2eInPoll() { // the confirmation wait's probes depend on how fast the child starts
			w.probes.Add(1)
		}
		return capacity.ProbeProcess(pid)
	}))
	t.Cleanup(babysit.SetRecoveryHostForTest(babysit.RecoveryHost{Gh: w.gh, HasSession: w.hasSession, Start: w.start}))
	return w
}

// reap is the safety net, run after every assertion. It signals only processes this test
// started itself, through their handles and only while the pid still has the recorded
// start time (e2eKillOwned); the fresh daemon helpers end their own supervisors when
// their stdin closes. A pid read from a record or state file is never signalled: if one
// is alive and neither owned nor observed, the test fails instead.
func (w *e2eWorld) reap() {
	w.mu.Lock()
	owned := append(slices.Clone(w.spawned), w.idles...)
	helpers := slices.Clone(w.helpers)
	observed := slices.Clone(w.observed)
	w.mu.Unlock()
	for _, h := range helpers {
		h.shutdown(w.t)
	}
	for _, o := range owned {
		if err := e2eKillOwned(o); err != nil {
			w.t.Errorf("cleanup: %v", err)
		}
	}
	for _, o := range owned {
		if !e2eWaitGone(o.e2eProc, 5*time.Second) {
			w.t.Errorf("cleanup: pid %d is still alive after its handle was killed", o.PID)
		}
	}
	for _, p := range observed {
		if !e2eWaitGone(p, 5*time.Second) {
			w.t.Errorf("cleanup: pid %d, a supervisor a fresh daemon helper started, is still alive; this test does not own it and did not signal it", p.PID)
		}
	}
	var r e2eRecord
	if raw, err := os.ReadFile(babysit.SupervisionRecordPathForTest(e2eRepo, e2ePR)); err == nil && json.Unmarshal(raw, &r) == nil && r.Owner.PID > 0 && e2eAlive(r.Owner) {
		known := slices.ContainsFunc(owned, func(o e2eOwned) bool { return o.e2eProc == r.Owner }) || slices.Contains(observed, r.Owner)
		if !known {
			w.t.Errorf("cleanup: the record's owner pid %d is alive and is not a process this test started; not signalled", r.Owner.PID)
		}
	}
}

// gh answers the recovery's reads: the scan's `pr view .. --json state`, the arm's own PR
// read, and a stop's `repo view`. Anything else is an error that names the call.
func (w *e2eWorld) gh(args ...string) (string, string, error) {
	line := strings.Join(args, " ")
	w.mu.Lock()
	w.calls = append(w.calls, line)
	down := w.down
	w.mu.Unlock()
	switch {
	case down:
		return "", "HTTP 502", fmt.Errorf("gh: HTTP 502")
	case line == e2eStateGh:
		return `{"state":"OPEN"}`, "", nil
	case line == e2eArmGh:
		return e2ePRJSON, "", nil
	case line == e2eRepoGh:
		return e2eRepo + "\n", "", nil
	}
	return "", "unexpected gh call", fmt.Errorf("unexpected gh call: %s", line)
}

func (w *e2eWorld) hasSession(_, session string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sessions[session], nil
}

func (w *e2eWorld) track(o e2eOwned) {
	w.mu.Lock()
	w.spawned = append(w.spawned, o)
	w.mu.Unlock()
}

// start is the supervisor start: a helper of this test binary running the argv the
// production arm built.
func (w *e2eWorld) start(cmd *exec.Cmd) error {
	w.launches.Add(1)
	if w.beforeStart != nil {
		w.beforeStart()
	}
	argv := slices.Clone(cmd.Args)
	p, err := e2eSpawn(cmd, "supervisor")
	if err != nil {
		return err
	}
	w.track(p)
	w.mu.Lock()
	w.argvs = append(w.argvs, argv)
	w.mu.Unlock()
	return nil
}

func (w *e2eWorld) setDown(down bool) {
	w.mu.Lock()
	w.down = down
	w.mu.Unlock()
}

func (w *e2eWorld) at(t time.Time) { w.clock.Store(t.UnixNano()) }

// -- the files ----------------------------------------------------------------

type e2eRecord struct {
	Generation int64   `json:"generation"`
	State      string  `json:"state"`
	Owner      e2eProc `json:"owner"`
}

func (w *e2eWorld) recordPath() string {
	p := babysit.SupervisionRecordPathForTest(e2eRepo, e2ePR)
	if p == "" {
		w.t.Fatal("the supervision record path does not resolve")
	}
	return p
}

func (w *e2eWorld) recordBytes() []byte {
	w.t.Helper()
	raw, err := os.ReadFile(w.recordPath())
	if err != nil {
		w.t.Fatal(err)
	}
	return raw
}

func (w *e2eWorld) record() e2eRecord {
	w.t.Helper()
	var r e2eRecord
	if err := json.Unmarshal(w.recordBytes(), &r); err != nil {
		w.t.Fatal(err)
	}
	return r
}

// statePath is the supervisor's state file, beside the supervision directory.
func (w *e2eWorld) statePath() string {
	rec := w.recordPath()
	return filepath.Join(filepath.Dir(filepath.Dir(rec)), filepath.Base(rec))
}

// awaitStatePID waits for the pid Stop signals: a supervisor saves it only after it confirms.
func (w *e2eWorld) awaitStatePID(pid int) {
	w.t.Helper()
	for deadline := time.Now().Add(e2eExitWait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var s babysit.State
		if raw, err := os.ReadFile(w.statePath()); err == nil && json.Unmarshal(raw, &s) == nil && s.PID == pid {
			return
		}
	}
	w.t.Fatalf("the state file never recorded supervisor pid %d", pid)
}

// writeState is the readable state file a supervisor that died leaves: no pid, so
// `cenci babysit stop` signals nothing, and a live session to restart into.
func (w *e2eWorld) writeState() {
	w.t.Helper()
	socket := "/sock/a"
	if w.ticks {
		socket = "" // a tick reads the panes, and only the ambient socket is trusted here
	}
	body, err := json.Marshal(babysit.State{PR: e2ePR, Repo: e2eRepo, Agent: "claude", Status: "running", IntervalSeconds: 300,
		LaunchSession: "work", LaunchSocket: socket, LaunchDir: "/work/o-r",
		FixAttempts: w.ciAttempts, ConflictFixAttempts: w.conflictAttempts,
		CIRepairPaused: w.ciPaused, CICapNotified: w.ciPaused})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(w.statePath(), body, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// seedStale is a supervisor that died: a confirmed record whose owner is gone, and its state file.
func (w *e2eWorld) seedStale() {
	w.t.Helper()
	if err := babysit.SeedLostSupervisionForTest(e2eRepo, e2ePR); err != nil {
		w.t.Fatal(err)
	}
	w.writeState()
}

// seedOwnedBy is a confirmed record that names pid with start as its owner.
func (w *e2eWorld) seedOwnedBy(pid int, start string) {
	w.t.Helper()
	if err := babysit.SeedConfirmedSupervisionForTest(e2eRepo, e2ePR, pid, start); err != nil {
		w.t.Fatal(err)
	}
	w.writeState()
}

func (w *e2eWorld) attemptFiles() int {
	entries, _ := os.ReadDir(filepath.Join(w.state, "cenci", "babysit", "supervision-recovery"))
	n := 0
	for _, e := range entries {
		if !strings.Contains(e.Name(), "lock") {
			n++
		}
	}
	return n
}

// e2eIdle is a throwaway process that holds a pid, owned and reaped by the test.
type e2eIdle struct {
	e2eOwned
	done chan struct{}
}

func (w *e2eWorld) idle() *e2eIdle {
	w.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), e2eRoleEnv+"=idle")
	o, err := e2eStart(cmd)
	if err != nil {
		w.t.Fatal(err)
	}
	i := &e2eIdle{e2eOwned: o, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(i.done) }()
	w.mu.Lock()
	w.idles = append(w.idles, o)
	w.mu.Unlock()
	return i
}

func (i *e2eIdle) kill(t *testing.T) {
	t.Helper()
	if err := e2eKillOwned(i.e2eOwned); err != nil {
		t.Fatal(err)
	}
	select {
	case <-i.done:
	case <-time.After(5 * time.Second):
		t.Fatal("an idle helper did not die")
	}
}

// -- the scans and what they cost ----------------------------------------------

type e2eMark struct {
	launches, calls, probes int32
	checks                  babysit.OwnerChecks
	at                      time.Time
}

type e2eCounts struct {
	Launches, GhCalls, Probes int
	Checks                    babysit.OwnerChecks
	Wall                      time.Duration
}

func (w *e2eWorld) mark() e2eMark {
	w.mu.Lock()
	defer w.mu.Unlock()
	return e2eMark{launches: w.launches.Load(), calls: int32(len(w.calls)), probes: w.probes.Load(), checks: w.checks(), at: time.Now()}
}

func (w *e2eWorld) since(m e2eMark) e2eCounts {
	now := w.checks()
	w.mu.Lock()
	defer w.mu.Unlock()
	return e2eCounts{
		Launches: int(w.launches.Load() - m.launches), GhCalls: len(w.calls) - int(m.calls), Probes: int(w.probes.Load() - m.probes),
		Checks: babysit.OwnerChecks{Total: now.Total - m.checks.Total, StateFiles: now.StateFiles - m.checks.StateFiles,
			Records: now.Records - m.checks.Records, Polling: now.Polling - m.checks.Polling},
		Wall: time.Since(m.at),
	}
}

// scan runs one real scan with r and what it cost.
func (w *e2eWorld) scan(r *babysit.Recovery) (babysit.RecoveryReport, e2eCounts) {
	w.t.Helper()
	m := w.mark()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	rep, err := r.Scan(ctx)
	if err != nil {
		w.t.Fatalf("scan: %v", err)
	}
	return rep, w.since(m)
}

func (w *e2eWorld) newRecovery() *babysit.Recovery {
	return babysit.NewRecovery(func(string, string) (func(), string, error) { return func() {}, "", nil })
}

type e2eEntry struct {
	outcome babysit.RecoveryOutcome
	reason  string
}

var e2eRecovered = e2eEntry{babysit.RecoveryRecovered, "supervisor restarted"}

func requireEntries(t *testing.T, rep babysit.RecoveryReport, want ...e2eEntry) {
	t.Helper()
	got := make([]e2eEntry, 0, len(rep.Entries))
	for _, e := range rep.Entries {
		if e.Repo != e2eRepo || e.PR != e2ePR || e.NextAction == "" {
			t.Errorf("entry %+v, want %s#%s with a next action", e, e2eRepo, e2ePR)
		}
		got = append(got, e2eEntry{e.Outcome, e.Reason})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries = %+v, want %+v", got, want)
	}
	if rep.Pending+rep.Recovered+rep.Blocked != len(want) {
		t.Errorf("report counts %d/%d/%d do not add up to %d entries", rep.Pending, rep.Recovered, rep.Blocked, len(want))
	}
}

// The counts one scan costs, as recorded in watch/docs/babysit.md. The confirmation
// wait's own polling is not in them. A recovering scan reads the PR twice (the
// classifier's state read and the arm's pin); a scan over a live owner reads the record
// and the attempt file, probes the owner and starts nothing.
var (
	e2eRecoveryCounts = e2eCounts{Launches: 1, GhCalls: 2, Probes: 9,
		Checks: babysit.OwnerChecks{Total: 10, StateFiles: 2, Records: 6}}
	e2eSteadyCounts = e2eCounts{Probes: 3,
		Checks: babysit.OwnerChecks{Total: 2, StateFiles: 0, Records: 2}}
)

// requireCounts is the exact count of one scenario, and its wall time under the bound.
// Every row is logged, which is how the table in watch/docs/babysit.md is read.
func requireCounts(t *testing.T, name string, got, want e2eCounts) {
	t.Helper()
	t.Logf("MEASURE %-34s wall=%-6dms launches=%d gh=%d probes=%d ownerChecks=%d stateFileReads=%d recordReads=%d (confirmation polling, not asserted: %d checks)",
		name, got.Wall.Milliseconds(), got.Launches, got.GhCalls, got.Probes, got.Checks.Total, got.Checks.StateFiles, got.Checks.Records, got.Checks.Polling)
	wall := got.Wall
	got.Wall, want.Wall = 0, 0
	got.Checks.Polling, want.Checks.Polling = 0, 0
	if got != want {
		t.Errorf("%s: counts = %+v, want %+v", name, got, want)
	}
	if wall > e2eWallMax {
		t.Errorf("%s: took %v, want under %v", name, wall, e2eWallMax)
	}
}

// e2eIsGhWrite reports whether a gh call changes anything on GitHub: a merge, a comment,
// an edit, a label, a close or review of a PR or issue, a non-GET api call or a mutation.
func e2eIsGhWrite(line string) bool {
	f := strings.Fields(line)
	if len(f) < 2 {
		return false
	}
	verbs := map[string][]string{
		"pr":    {"merge", "comment", "edit", "close", "review", "ready", "reopen", "create"},
		"issue": {"comment", "edit", "close", "reopen", "create", "delete", "transfer"},
	}
	// On api an explicit method or a mutation is a write, as is a field flag (gh then POSTs) outside graphql.
	posts := f[0] == "api" && f[1] != "graphql" && slices.ContainsFunc(f, func(a string) bool {
		return slices.ContainsFunc([]string{"-f", "-F", "--field", "--raw-field", "--input"}, func(p string) bool { return strings.HasPrefix(a, p) })
	})
	return posts || f[0] == "label" || slices.Contains(verbs[f[0]], f[1]) ||
		(f[0] == "api" && (slices.Contains(f, "-X") || slices.Contains(f, "--method") || strings.Contains(line, "mutation")))
}

// pathGhCalls is every call that reached a `gh` found through PATH, from any process:
// the failing shim's log and the scripted gh's log.
func (w *e2eWorld) pathGhCalls() []string {
	var calls []string
	if raw, err := os.ReadFile(filepath.Join(w.shims, "gh.log")); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			calls = append(calls, strings.TrimPrefix(l, "gh "))
		}
	}
	return append(calls, w.scriptedGhCalls()...)
}

func (w *e2eWorld) scriptedGhCalls() []string {
	raw, err := os.ReadFile(filepath.Join(w.root, "ghscript", "calls.log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// requireInvariants is what holds after every scenario (P19). The recovery itself (the
// in-process hook and every fresh daemon helper's hook) made no gh call but the PR state
// read, the arm's PR read and a stop's repository lookup; no gh call from any process
// that reached a `gh` on PATH was a write (no label, comment or merge); tmux never ran
// (unless a scripted supervisor tick may ask it); and at most one supervisor is alive.
func (w *e2eWorld) requireInvariants() {
	w.t.Helper()
	w.mu.Lock()
	recovery := append(slices.Clone(w.calls), w.childGh...)
	spawned, observed := slices.Clone(w.spawned), slices.Clone(w.observed)
	w.mu.Unlock()
	for _, c := range recovery {
		if c != e2eStateGh && c != e2eArmGh && c != e2eRepoGh {
			w.t.Errorf("recovery gh call %q: it may only read the PR (state, the arm's pin) and the repository", c)
		}
	}
	for _, c := range append(recovery, w.pathGhCalls()...) {
		if e2eIsGhWrite(c) {
			w.t.Errorf("a gh write was made: %q", c)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(w.shims, "tmux.log")); err == nil && !w.ticks {
		w.t.Errorf("the fake tmux ran: %s", raw)
	}
	live := 0
	for _, o := range spawned {
		if e2eAlive(o.e2eProc) {
			live++
		}
	}
	for _, p := range observed {
		if e2eAlive(p) {
			live++
		}
	}
	if live > 1 {
		w.t.Errorf("%d supervisors of %s#%s are alive, want at most 1", live, e2eRepo, e2ePR)
	}
}

// requireNoClaimNoAttempt: nothing was claimed and no attempt was spent.
func (w *e2eWorld) requireNoClaimNoAttempt(before []byte) {
	w.t.Helper()
	if after := w.recordBytes(); !bytes.Equal(after, before) {
		w.t.Errorf("the record changed: a claim was written\nbefore: %s\nafter:  %s", before, after)
	}
	if n := w.attemptFiles(); n != 0 {
		w.t.Errorf("%d attempt files exist, want none", n)
	}
}

// freshDaemon is a restart: a new process that scans once over the persisted state
// directory, writes its report (under the world's root) and waits on its stdin so the
// supervisors it started stay alive for the assertions. Any failure to get a report ends
// the helper through its own handle before the test fails.
func (w *e2eWorld) freshDaemon() e2eChildReport {
	w.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	outDir := filepath.Join(w.root, "reports")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	out := filepath.Join(outDir, "report-"+strconv.Itoa(len(w.helpers))+".json")
	w.mu.Unlock()
	h := &e2eHelper{log: &bytes.Buffer{}, done: make(chan error, 1)}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), e2eRoleEnv+"=daemon", e2eOutEnv+"="+out)
	cmd.Stdout, cmd.Stderr = h.log, h.log
	if h.stdin, err = cmd.StdinPipe(); err != nil {
		w.t.Fatal(err)
	}
	if _, err := e2eStart(cmd); err != nil {
		w.t.Fatal(err)
	}
	h.cmd = cmd
	go func() { h.done <- cmd.Wait() }()
	w.mu.Lock()
	w.helpers = append(w.helpers, h)
	w.mu.Unlock()
	fail := func(format string, args ...any) {
		h.shutdown(w.t)
		w.t.Fatalf(format+"\n%s", append(args, h.log.String())...)
	}

	var raw []byte
	for deadline := time.Now().Add(e2eExitWait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if raw, err = os.ReadFile(out); err == nil {
			break
		}
	}
	if err != nil {
		fail("the fresh daemon wrote no readable report: %v", err)
	}
	var rep e2eChildReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		fail("the fresh daemon's report is malformed: %v", err)
	}
	if rep.Err != "" {
		fail("the fresh daemon's scan failed: %s", rep.Err)
	}
	w.mu.Lock()
	w.observed = append(w.observed, rep.Spawned...)
	w.childGh = append(w.childGh, rep.Gh...)
	w.mu.Unlock()
	return rep
}

// -- P17: restart, PID reuse, two daemons, repeated scans -----------------------

// A fresh daemon process over a stale confirmed record and its state file confirms
// exactly one supervisor at the next generation; a second fresh process over the live
// supervisor starts nothing.
func TestBabysitRecoveryE2E_RestartInAFreshProcess(t *testing.T) {
	w := newE2EWorld(t)
	w.seedStale()
	seeded := w.record()
	if seeded.State != "confirmed" || seeded.Generation != 1 {
		t.Fatalf("seeded record = %+v, want confirmed at generation 1", seeded)
	}

	first := w.freshDaemon()

	requireEntries(t, first.Report, e2eRecovered)
	if !slices.Equal(first.Gh, []string{e2eStateGh, e2eArmGh}) || first.Admits != 1 {
		t.Errorf("gh calls = %v, admissions = %d, want the PR state read, the arm's PR read and one admission", first.Gh, first.Admits)
	}
	rec := w.record()
	if rec.State != "confirmed" || rec.Generation != seeded.Generation+1 {
		t.Fatalf("record after the restart = %+v, want confirmed at generation %d", rec, seeded.Generation+1)
	}
	if len(first.Spawned) != 1 || first.Spawned[0].PID != rec.Owner.PID {
		t.Fatalf("spawned = %+v, record owner = %+v, want the one spawned process to own the record", first.Spawned, rec.Owner)
	}
	if rec.Owner.PID == os.Getpid() || rec.Owner.PID == first.PID || !e2eAlive(rec.Owner) {
		t.Errorf("owner = %+v (test pid %d, daemon pid %d), want a live supervisor of its own", rec.Owner, os.Getpid(), first.PID)
	}
	requireCounts(t, "reboot: fresh process, stale record", first.counts(), e2eRecoveryCounts)

	before := w.recordBytes()
	second := w.freshDaemon() // restarted again over the live supervisor
	requireEntries(t, second.Report)
	if !bytes.Equal(w.recordBytes(), before) {
		t.Error("a fresh process over a live supervisor rewrote the record")
	}
	requireCounts(t, "steady state: fresh process, live owner", second.counts(), e2eSteadyCounts)
	w.requireInvariants()
}

// A recorded owner pid that a live process holds with another start time is not the
// supervisor: the PR is recovered and the process holding the pid is left alone; with the
// right start time the same record is a live owner that starts nothing.
func TestBabysitRecoveryE2E_AReusedOwnerPidIsRecovered(t *testing.T) {
	t.Run("a different start time is recovered", func(t *testing.T) {
		w := newE2EWorld(t)
		holder := w.idle()
		w.seedOwnedBy(holder.PID, holder.Start+"0")

		rep, counts := w.scan(w.newRecovery())

		requireEntries(t, rep, e2eRecovered)
		if rec := w.record(); counts.Launches != 1 || rec.Generation != 2 || rec.State != "confirmed" || rec.Owner.PID == holder.PID {
			t.Errorf("launches = %d, record = %+v, want one new supervisor owning generation 2, not pid %d", counts.Launches, rec, holder.PID)
		}
		if !e2eAlive(holder.e2eProc) {
			t.Error("the process that held the reused pid was signalled")
		}
		w.requireInvariants()
	})
	t.Run("the right start time is a live owner", func(t *testing.T) {
		w := newE2EWorld(t)
		holder := w.idle()
		w.seedOwnedBy(holder.PID, holder.Start)
		before := w.recordBytes()

		rep, counts := w.scan(w.newRecovery())

		requireEntries(t, rep)
		if counts.Launches != 0 || counts.GhCalls != 0 || !bytes.Equal(w.recordBytes(), before) {
			t.Errorf("counts = %+v, want a live owner to start nothing and leave the record alone", counts)
		}
		w.requireInvariants()
	})
}

// e2eBarrier holds both daemons at their admission until each has arrived (bounded, so a
// daemon that never reaches it cannot hang the test).
type e2eBarrier struct {
	arrived, timedOut atomic.Int32
	released          chan struct{}
}

func (b *e2eBarrier) wait() {
	if b.arrived.Add(1) == 2 {
		close(b.released)
	}
	select {
	case <-b.released:
	case <-time.After(e2eBarrierWait):
		b.timedOut.Add(1)
	}
}

// Two daemons that scan one state directory at once both read the stale record and reach
// their admission before either claims: exactly one claim wins and one supervisor starts,
// and the loser gives its reservation back.
func TestBabysitRecoveryE2E_TwoDaemonsStartExactlyOneSupervisor(t *testing.T) {
	w := newE2EWorld(t)
	w.seedStale()
	bar := &e2eBarrier{released: make(chan struct{})}
	var admits, releases atomic.Int32
	daemon := func() *babysit.Recovery {
		return babysit.NewRecovery(func(string, string) (func(), string, error) {
			admits.Add(1)
			bar.wait()
			return func() { releases.Add(1) }, "", nil
		})
	}
	reports := make([]babysit.RecoveryReport, 2)
	m := w.mark()
	var wg sync.WaitGroup
	for i, d := range []*babysit.Recovery{daemon(), daemon()} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			rep, err := d.Scan(ctx)
			if err != nil {
				t.Errorf("daemon %d scan: %v", i, err)
			}
			reports[i] = rep
		}()
	}
	wg.Wait()
	counts := w.since(m)

	if bar.timedOut.Load() != 0 || admits.Load() != 2 {
		t.Fatalf("admissions = %d (barrier timeouts: %d), want both daemons at their admission before either claimed", admits.Load(), bar.timedOut.Load())
	}
	recovered := 0
	for _, r := range reports {
		recovered += r.Recovered
		if len(r.Entries) > 1 || r.Pending != 0 || r.Blocked != 0 {
			t.Errorf("report = %+v, want a recovery or nothing", r)
		}
	}
	if recovered != 1 || counts.Launches != 1 || releases.Load() != 1 {
		t.Errorf("recovered = %d, launches = %d, released = %d, want exactly one recovery and launch and the loser's one release", recovered, counts.Launches, releases.Load())
	}
	if rec := w.record(); rec.Generation != 2 || rec.State != "confirmed" {
		t.Errorf("record = %+v, want confirmed at generation 2", rec)
	}
	if counts.GhCalls != 3 {
		t.Errorf("gh calls = %d, want each daemon's own PR state read and the winner's one arm read", counts.GhCalls)
	}
	w.requireInvariants()
}

// Scans after the confirmation start nothing and ask GitHub nothing, with the instance
// that recovered the PR and with new ones.
func TestBabysitRecoveryE2E_RepeatedScansAfterConfirmationStartNothing(t *testing.T) {
	w := newE2EWorld(t)
	w.seedStale()
	r := w.newRecovery()
	rep, counts := w.scan(r)
	requireEntries(t, rep, e2eRecovered)
	requireCounts(t, "reboot: in-process scan, stale record", counts, e2eRecoveryCounts)
	confirmed := w.recordBytes()

	for i, scanner := range []*babysit.Recovery{r, r, w.newRecovery(), w.newRecovery()} {
		rep, counts := w.scan(scanner)
		requireEntries(t, rep)
		if i == 0 {
			requireCounts(t, "steady state: in-process scan, live owner", counts, e2eSteadyCounts)
		}
		if counts.Launches != 0 || counts.GhCalls != 0 {
			t.Errorf("scan %d: counts = %+v, want zero launches and zero gh calls over a live owner", i, counts)
		}
	}
	if !bytes.Equal(w.recordBytes(), confirmed) {
		t.Error("a scan over a live owner rewrote the record")
	}
	w.requireInvariants()
}

// -- P18: outage, stop before a reboot, a gone launch target --------------------

// With GitHub unavailable a scan starts nothing, spends no attempt and reports `blocked`
// with `GitHub unavailable`; the in-memory delay (60 seconds after the first failure,
// doubling after each) keeps scans inside the window from calling gh; and the first
// eligible scan after GitHub returns recovers the PR.
func TestBabysitRecoveryE2E_AGitHubOutageSpendsNothingAndTheFirstEligibleRetryRecovers(t *testing.T) {
	t0 := time.Now().Truncate(time.Second)
	outage := e2eEntry{babysit.RecoveryBlocked, "GitHub unavailable"}
	at := func(w *e2eWorld, d time.Duration) { w.at(t0.Add(d)) }

	t.Run("GitHub returns when the first retry is due", func(t *testing.T) {
		w := newE2EWorld(t)
		w.seedStale()
		before := w.recordBytes()
		r := w.newRecovery()
		w.setDown(true)

		at(w, 0)
		rep, first := w.scan(r)
		requireEntries(t, rep, outage)
		w.requireNoClaimNoAttempt(before)

		at(w, 30*time.Second)
		rep, inside := w.scan(r)
		requireEntries(t, rep, outage) // the entry the scan before it reported, repeated
		w.requireNoClaimNoAttempt(before)
		at(w, 59*time.Second)
		_, edge := w.scan(r)
		if inside.GhCalls != 0 || edge.GhCalls != 0 {
			t.Errorf("scans inside the retry window made %d and %d gh calls, want none", inside.GhCalls, edge.GhCalls)
		}

		w.setDown(false) // GitHub is back; the retry is due at exactly +60s
		at(w, 60*time.Second)
		rep, recovered := w.scan(r)
		requireEntries(t, rep, e2eRecovered)
		if rec := w.record(); rec.Generation != 2 || rec.State != "confirmed" || w.attemptFiles() != 1 {
			t.Errorf("record = %+v, attempt files = %d, want confirmed at generation 2 and the one attempt the recovery spent", rec, w.attemptFiles())
		}
		requireCounts(t, "outage: first scan, GitHub down", first, e2eCounts{GhCalls: 1, Probes: 2, Checks: babysit.OwnerChecks{Total: 1, Records: 1}})
		requireCounts(t, "outage: first eligible retry", recovered, e2eRecoveryCounts)
		w.requireInvariants()
	})

	t.Run("a retry that finds GitHub still down doubles the delay", func(t *testing.T) {
		w := newE2EWorld(t)
		w.seedStale()
		before := w.recordBytes()
		r := w.newRecovery()
		w.setDown(true)

		at(w, 0)
		w.scan(r)
		at(w, 60*time.Second)
		rep, retry := w.scan(r)
		requireEntries(t, rep, outage)
		at(w, 60*time.Second+119*time.Second)
		_, held := w.scan(r)
		if retry.GhCalls != 1 || held.GhCalls != 0 {
			t.Errorf("the first eligible retry made %d gh calls and a scan inside the doubled delay %d, want 1 and 0", retry.GhCalls, held.GhCalls)
		}
		w.requireNoClaimNoAttempt(before)

		w.setDown(false)
		at(w, 60*time.Second+120*time.Second)
		rep, _ = w.scan(r)
		requireEntries(t, rep, e2eRecovered)
		w.requireInvariants()
	})
}

// A `cenci babysit stop` issued before a simulated reboot leaves the PR unrecovered after
// the restart, which is a fresh process with no memory of the stop. The control is the
// same reboot without the stop, which recovers.
func TestBabysitRecoveryE2E_AStopBeforeARebootIsNeverRecovered(t *testing.T) {
	t.Run("a reboot without a stop recovers the PR", func(t *testing.T) {
		w := newE2EWorld(t)
		owner := w.idle()
		w.seedOwnedBy(owner.PID, owner.Start)
		owner.kill(t) // the reboot

		requireEntries(t, w.freshDaemon().Report, e2eRecovered)
		w.requireInvariants()
	})
	t.Run("a stop leaves the PR unrecovered", func(t *testing.T) {
		w := newE2EWorld(t)
		w.seedStale()
		if rep, _ := w.scan(w.newRecovery()); rep.Recovered != 1 {
			t.Fatalf("report = %+v, want the supervisor recovered", rep)
		}
		supervisor := w.record().Owner
		w.awaitStatePID(supervisor.PID)
		if err := babysit.Stop(e2ePR, ""); err != nil { // the real stop signals the verified supervisor it recorded
			t.Fatalf("stop: %v", err)
		}
		if !e2eWaitGone(supervisor, e2eExitWait) {
			t.Fatal("the supervisor is still alive after the stop")
		}
		stopped := w.recordBytes()
		if rec := w.record(); rec.State != "stopped" || rec.Generation != 2 {
			t.Fatalf("record after the stop = %+v, want stopped at generation 2", rec)
		}
		launches := w.launches.Load()

		got := w.freshDaemon() // the reboot: a fresh process over the stopped record

		requireEntries(t, got.Report)
		if got.OwnerChecks.Records == 0 || got.Launches != 0 || len(got.Gh) != 0 || w.launches.Load() != launches || !bytes.Equal(w.recordBytes(), stopped) {
			t.Errorf("the restart read %d records, launched %d, asked GitHub %d times or rewrote the stopped one; want a read and nothing else", got.OwnerChecks.Records, got.Launches, len(got.Gh))
		}
		w.requireInvariants()
	})
}

// A launch target that is gone with no live enrolled session is reported blocked with
// `launch target missing` and its reset command, before any claim, admission or attempt.
// The control with a live enrolled session recovers into it.
func TestBabysitRecoveryE2E_AGoneLaunchTargetIsReportedMissing(t *testing.T) {
	prepare := func(t *testing.T, enrolled string) *e2eWorld {
		w := newE2EWorld(t)
		w.seedStale()
		w.sessions["work"] = false // the recorded session is gone
		if enrolled != "" {
			body := `{"dispatch":{"repos":[{"repo":"o/r","mode":"eligible-automerge","agent":"claude","session":"` + enrolled + `","dir":"/work/enrolled"}]}}`
			if err := os.MkdirAll(filepath.Join(w.config, "cenci"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(w.config, "cenci", "config.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return w
	}
	requireMissing := func(t *testing.T, w *e2eWorld) {
		t.Helper()
		before := w.recordBytes()
		var admits atomic.Int32
		rep, counts := w.scan(babysit.NewRecovery(func(string, string) (func(), string, error) { admits.Add(1); return func() {}, "", nil }))
		requireEntries(t, rep, e2eEntry{babysit.RecoveryBlocked, "launch target missing"})
		if next := rep.Entries[0].NextAction; !strings.HasPrefix(next, "cenci babysit reset "+e2ePR) {
			t.Errorf("next action = %q, want the reset command", next)
		}
		if counts.Launches != 0 || admits.Load() != 0 {
			t.Errorf("launches = %d, admissions = %d, want a missing target to claim and admit nothing", counts.Launches, admits.Load())
		}
		w.requireNoClaimNoAttempt(before)
		w.requireInvariants()
	}

	t.Run("no enrolled session", func(t *testing.T) { requireMissing(t, prepare(t, "")) })
	t.Run("a dead enrolled session", func(t *testing.T) {
		w := prepare(t, "main")
		w.sessions["main"] = false
		requireMissing(t, w)
	})
	t.Run("a live enrolled session is the target", func(t *testing.T) {
		w := prepare(t, "main")
		w.sessions["main"] = true

		rep, counts := w.scan(w.newRecovery())

		requireEntries(t, rep, e2eRecovered)
		w.mu.Lock()
		argv := slices.Clone(w.argvs)
		w.mu.Unlock()
		if counts.Launches != 1 || len(argv) != 1 || !slices.Contains(argv[0], "main") {
			t.Errorf("launches = %d, argv = %v, want one supervisor started on the enrolled session main", counts.Launches, argv)
		}
		w.requireInvariants()
	})
}

// -- P30: a stop between the claim and the child's confirmation -----------------

// A `cenci babysit stop` issued after the recovery claim and before the recovered child
// confirms ends with the record stopped and no live supervisor: the child's own
// confirmation is rejected and it exits by itself (asserted before any cleanup), the scan
// does not report the PR recovered, and a later scan starts nothing.
func TestBabysitRecoveryE2E_AStopAfterTheClaimLeavesTheRecordStopped(t *testing.T) {
	w := newE2EWorld(t)
	w.seedStale()
	var stopErr error
	w.beforeStart = func() {
		if rec := w.record(); rec.State != "requested" || rec.Generation != 2 {
			t.Errorf("record at the start = %+v, want the claim: requested at generation 2", rec)
		}
		stopErr = babysit.Stop(e2ePR, "")
	}

	rep, counts := w.scan(w.newRecovery())

	if stopErr != nil || counts.Launches != 1 {
		t.Fatalf("stop error = %v, launches = %d, want a clean stop and the one start the claim paid for", stopErr, counts.Launches)
	}
	for _, e := range rep.Entries {
		if e.Outcome == babysit.RecoveryRecovered {
			t.Fatalf("entries = %+v, want a stopped PR never reported recovered", rep.Entries)
		}
	}
	if rec := w.record(); rec.State != "stopped" || rec.Generation != 2 || rec.Owner.PID != 0 {
		t.Fatalf("record = %+v, want stopped at the claim's generation with no owner", rec)
	}
	w.mu.Lock()
	child := w.spawned[0].e2eProc
	w.mu.Unlock()
	// The assertion that matters: the child exited by itself, with no cleanup yet.
	if !e2eWaitGone(child, e2eExitWait) {
		t.Fatal("the recovered child is still alive: a rejected supervisor must exit on its own")
	}
	logs, _ := filepath.Glob(filepath.Join(w.state, "cenci", "babysit", "*.log"))
	if len(logs) != 1 {
		t.Fatalf("supervisor logs = %v, want the one child's", logs)
	}
	if body, err := os.ReadFile(logs[0]); err != nil || !strings.Contains(string(body), "supervision handoff rejected") {
		t.Errorf("supervisor log = %q (%v), want the child to say its confirmation was rejected", body, err)
	}
	if n := w.attemptFiles(); n != 1 {
		t.Errorf("attempt files = %d, want the claim's attempt kept: a child was spawned", n)
	}

	stopped := w.recordBytes()
	next, again := w.scan(w.newRecovery())
	requireEntries(t, next)
	if again.Checks.Records == 0 || again.Launches != 0 || again.GhCalls != 0 || !bytes.Equal(w.recordBytes(), stopped) {
		t.Errorf("a scan after the stop: counts = %+v, want the record read, nothing started, no gh call, no rewrite", again)
	}
	w.requireInvariants()
}

// -- P19: a recovered supervisor makes no merge call without the label ---------

// scriptGh makes the `gh` on PATH a functioning read-only stub (a symlink to this binary,
// answering from answers.json and logging every call), so a supervisor's ticks reach the
// merge gate through real answers and any merge call is on the record.
func (w *e2eWorld) scriptGh(answers map[string]string) {
	w.t.Helper()
	dir := filepath.Join(w.root, "ghscript")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	body, err := json.Marshal(answers)
	if err != nil {
		w.t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	shim := filepath.Join(w.shims, "gh")
	if err := os.WriteFile(filepath.Join(dir, "answers.json"), body, 0o600); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Remove(shim); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Symlink(exe, shim); err != nil {
		w.t.Fatal(err)
	}
	w.t.Setenv(e2eGhDirEnv, dir)
	// A tick takes a pane inventory before its merge gate: one shell pane, so no worker.
	if err := os.WriteFile(filepath.Join(w.shims, "tmux"), []byte("#!/bin/sh\nprintf 'shell\\t0\\t\\n'\n"), 0o700); err != nil {
		w.t.Fatal(err)
	}
	w.ticks = true
}

// armUninterrupted is the same supervisor started at arm time and never lost: a
// requested record and the handoff of its generation.
func (w *e2eWorld) armUninterrupted() {
	w.t.Helper()
	arm, err := babysit.RequestForwarded(e2eRepo, e2ePR, "0123456789abcdef0123456789abcdef")
	if err != nil {
		w.t.Fatal(err)
	}
	w.writeState()
	logFile, err := os.Create(filepath.Join(w.root, "uninterrupted.log"))
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = logFile.Close() })
	cmd := exec.Command("babysit", e2ePR, "--agent", "claude", "--interval", "5m0s", "--state-dir", filepath.Join(w.state, "cenci", "babysit"),
		"--session", "work", "--dir", "/work/o-r")
	cmd.Args = append([]string{"cenci"}, cmd.Args...)
	cmd.Env = append(babysit.ScrubSupervisorEnv(os.Environ()), "CENCI_BABYSIT_SUPERVISOR=1",
		"CENCI_BABYSIT_GENERATION="+strconv.FormatInt(arm.Generation, 10), "CENCI_BABYSIT_REPO="+e2eRepo)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	o, err := e2eSpawn(cmd, "supervisor")
	if err != nil {
		w.t.Fatal(err)
	}
	w.track(o)
	go func() { _ = cmd.Wait() }()
}

// decision waits for the supervisor's first tick to record its automerge decision and
// returns the state fields that must not depend on how the supervisor came to run.
func (w *e2eWorld) decision() map[string]any {
	w.t.Helper()
	for deadline := time.Now().Add(e2eExitWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var state map[string]any // fresh per read: decoding into a used map keeps keys the file dropped
		raw, err := os.ReadFile(w.statePath())
		if err == nil && json.Unmarshal(raw, &state) == nil && state["automergeReason"] != nil {
			out := map[string]any{}
			for _, k := range []string{"status", "automergeReason", "holdReason", "ciStatus", "closingIssues", "ciFixAttempts", "conflictFixAttempts", "ciRepairPaused"} {
				out[k] = state[k]
			}
			return out
		}
	}
	w.t.Fatalf("no automerge decision in the state file; the scripted gh saw:\n%s", strings.Join(w.scriptedGhCalls(), "\n"))
	return nil
}

// A recovered supervisor whose closing issue lacks automerge:ok makes no merge call, and
// its PR state, holds and budgets equal those of the same fixture run without
// interruption. The scripted gh answers every read the tick needs, so the zero merge
// calls are not a stub that failed early: the tick is proven to have reached the label
// read of the closing issue and decided `ticket lacks automerge:ok`. GitHub has not yet
// cleared an earlier conflict episode, so the green CI read does not reset the spent repair
// budgets or lift the CI-repair pause: both runs must carry them through the tick unchanged.
func TestBabysitRecoveryE2E_ARecoveredSupervisorNeverMergesWithoutTheLabel(t *testing.T) {
	pr := strings.Replace(e2ePRJSON, `"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"`, `"mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN"`, 1)
	answers := map[string]string{
		e2eStateGh: `{"state":"OPEN"}`, e2eArmGh: pr, "pr view 42 --repo o/r --json *": pr,
		"pr checks 42 --repo o/r --json bucket,name,state": `[{"bucket":"pass","name":"build","state":"SUCCESS"}]`,
		"issue view 7 --repo o/r --json labels,body":       `{"labels":[{"name":"Refined"}],"body":""}`,
		"api repos/o/r/*": `[]`,
		"api graphql*":    `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`,
	}
	run := func(t *testing.T, recovered bool) map[string]any {
		w := newE2EWorld(t)
		w.scriptGh(answers)
		w.ciAttempts, w.conflictAttempts, w.ciPaused = 2, 1, true
		if err := os.MkdirAll(filepath.Join(w.config, "cenci"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.config, "cenci", "config.json"), []byte(`{"automerge":{"enabled":true}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if recovered {
			w.seedStale()
			rep, _ := w.scan(w.newRecovery())
			requireEntries(t, rep, e2eRecovered)
		} else {
			w.armUninterrupted()
		}
		got := w.decision()
		for _, k := range []string{"status", "ciStatus", "closingIssues"} {
			if got[k] == nil {
				t.Errorf("the state file has no %s, so comparing the two runs proves nothing about it", k)
			}
		}
		if got["automergeReason"] != "ticket lacks automerge:ok" {
			t.Errorf("automerge reason = %v, want ticket lacks automerge:ok", got["automergeReason"])
		}
		if got["ciFixAttempts"] != 2.0 || got["conflictFixAttempts"] != 1.0 {
			t.Errorf("repair budgets = %v/%v, want the seeded 2/1", got["ciFixAttempts"], got["conflictFixAttempts"])
		}
		if got["ciRepairPaused"] != true || got["status"] != "needs-input" {
			t.Errorf("CI-repair hold = %v with status %v, want the seeded pause still in force", got["ciRepairPaused"], got["status"])
		}
		if !slices.ContainsFunc(w.scriptedGhCalls(), func(c string) bool { return strings.HasPrefix(c, "issue view 7 ") }) {
			t.Errorf("the tick never read the closing issue's labels: %v", w.scriptedGhCalls())
		}
		for _, c := range w.scriptedGhCalls() {
			if strings.HasPrefix(c, "pr merge") {
				t.Errorf("a merge call was made: %q", c)
			}
		}
		w.requireInvariants()
		return got
	}
	uninterrupted := run(t, false)
	recovered := run(t, true)
	if !reflect.DeepEqual(uninterrupted, recovered) {
		t.Errorf("state after recovery = %v, want the uninterrupted run's %v", recovered, uninterrupted)
	}
}
