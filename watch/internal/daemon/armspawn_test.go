package daemon

// hostArmSpawn (#1095) and its launch binding and supervisor caps (#1135):
// the token bucket, the one pane-identity read, the constant-time launch-ID
// match, the bound-container repo resolution, the per-repo/per-host live
// supervisor caps with in-memory reservations, and the detached spawn.
//
// Every harness here isolates XDG_STATE_HOME (the babysit state directory the
// cap counts) to a t.TempDir() and clears CENCI_LAUNCH_ID
// (watch/docs/test-isolation.md), so neither a developer's real supervisors
// nor an ambient sandbox launch can reach an assertion.
//
// Filename note (watch/docs/go-gotchas.md #1094): deliberately NOT
// "armspawn_arm_test.go" or any *_<GOARCH>_test.go-shaped name -- Go's
// build-constraint filename trap would silently exclude it on non-matching
// platforms.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	"unicode/utf8"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/hostrepo"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/selfexe"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
)

// The pane every seamed test binds to by default: tagged by the launch the
// request claims (armTestLaunchID), in a sandbox container under docker.
const (
	armTestSession   = "host-session"
	armTestContainer = "claude-cenci-r-a"
	armTestRuntime   = "docker"

	// armOtherLaunchID is a well-formed launch ID that is not the request's.
	armOtherLaunchID = "fedcba9876543210fedcba9876543210"
)

func boundPane() armPaneInfo {
	return armPaneInfo{session: armTestSession, launchID: armTestLaunchID, container: armTestContainer, runtime: armTestRuntime}
}

type (
	armPaneFn    = func(ctx context.Context, socket, pane string) (armPaneInfo, error)
	armResolveFn = func(ctx context.Context, runtime, container, repo string) (string, error)
)

func fixedPane(p armPaneInfo) armPaneFn {
	return func(context.Context, string, string) (armPaneInfo, error) { return p, nil }
}

func failingPane(err error) armPaneFn {
	return func(context.Context, string, string) (armPaneInfo, error) { return armPaneInfo{}, err }
}

func fixedRepoDir(dir string) armResolveFn {
	return func(context.Context, string, string, string) (string, error) { return dir, nil }
}

func failingResolve(err error) armResolveFn {
	return func(context.Context, string, string, string) (string, error) { return "", err }
}

// okStart is the start fake of a supervisor that starts and confirms ownership at
// once: it confirms the requested record hostArmSpawn wrote before starting it
// (#1786), as the detached child does once it holds the lock, so a request that
// reaches it is answered confirmed. silentStart is the one that never confirms.
func okStart() func(*exec.Cmd) error { return confirmAnd(nil) }

// silentStart starts nothing and confirms nothing: the supervisor is slow or hung,
// so the daemon's bounded wait ends and it answers pending.
func silentStart() func(*exec.Cmd) error {
	return func(*exec.Cmd) error { return nil }
}

// confirmAnd confirms the arm's requested record and then runs next (when set), so
// a fake that really starts a process still leaves a confirmed record behind.
func confirmAnd(next func(*exec.Cmd) error) func(*exec.Cmd) error {
	return func(cmd *exec.Cmd) error {
		if err := confirmRequestedRecords(cmd.Args[2]); err != nil {
			return err
		}
		if next != nil {
			return next(cmd)
		}
		return nil
	}
}

// armRecord is the part of a supervision record file the tests assert on.
type armRecord struct {
	Repo       string `json:"repo"`
	PR         int    `json:"pr"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	Origin     string `json:"origin"`
	Reason     string `json:"reason"`
	// Child is the process the daemon recorded as the one it started (#1888).
	Child struct {
		PID   int    `json:"pid"`
		Start string `json:"start"`
	} `json:"child"`
}

// decodeArmRecord decodes the record file bytes.
func decodeArmRecord(t *testing.T, raw []byte) armRecord {
	t.Helper()
	var rec armRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("supervision record %q does not decode: %v", raw, err)
	}
	return rec
}

// armRecordBytes is the raw record file of (repo, pr) in the isolated state directory.
func armRecordBytes(t *testing.T, repo, pr string) []byte {
	t.Helper()
	raw, err := os.ReadFile(babysit.SupervisionRecordPathForTest(repo, pr))
	if err != nil {
		t.Fatalf("reading the supervision record of %s#%s: %v", repo, pr, err)
	}
	return raw
}

// armRecordOf is the decoded record of (repo, pr).
func armRecordOf(t *testing.T, repo, pr string) armRecord {
	t.Helper()
	return decodeArmRecord(t, armRecordBytes(t, repo, pr))
}

// confirmRequestedRecords confirms, as this live process, every requested or pending
// record of pr in the isolated state directory (the arm's repo is not in the spawned
// argv, so the records are found by their PR). It fails when none was confirmed.
func confirmRequestedRecords(pr string) error {
	dir := filepath.Dir(babysit.SupervisionRecordPathForTest("o/r", pr))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	confirmed := 0
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "-"+pr+".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		var rec armRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.State != "requested" && rec.State != "pending" {
			continue
		}
		if err := babysit.ConfirmSupervisionForTest(rec.Repo, pr, rec.Generation); err != nil {
			return err
		}
		confirmed++
	}
	if confirmed == 0 {
		return fmt.Errorf("no requested record of PR %s to confirm", pr)
	}
	return nil
}

// nack is the exact reply of a refusal that is not tied to a supervision record:
// ok false, outcome refused (#1786) and the fixed reason.
func nack(reason string) ipc.ArmResponse {
	return ipc.ArmResponse{OK: false, Reason: reason, Outcome: ipc.ArmOutcomeRefused}
}

// nackGen is nack for a refusal tied to the supervision record generation gen.
func nackGen(reason string, gen int64) ipc.ArmResponse {
	resp := nack(reason)
	resp.Generation = gen
	return resp
}

// testArmConfirmWait is the short wait installArmSeams gives every test, so an
// arm whose supervisor never confirms is answered pending without a 4s sleep.
const testArmConfirmWait = 150 * time.Millisecond

// armPaneRead and armResolveCall are the recorded arguments of one pane read
// and one bound-container resolution.
type armPaneRead struct{ socket, pane string }
type armResolveCall struct{ runtime, container, repo string }

// armSeamCalls records every hostArmSpawn seam call: atomic counters so the
// concurrent tests stay -race clean, plus mutex-guarded argument logs and the
// last captured *exec.Cmd for the argv/Dir/Env/Setsid assertions.
type armSeamCalls struct {
	pane    atomic.Int32
	resolve atomic.Int32
	start   atomic.Int32

	// stateDir is the isolated babysit state directory the cap counts.
	stateDir string

	mu        sync.Mutex
	lastCmd   *exec.Cmd
	paneReads []armPaneRead
	resolves  []armResolveCall
}

func (c *armSeamCalls) recordCmd(cmd *exec.Cmd) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastCmd = cmd
}

func (c *armSeamCalls) capturedCmd() *exec.Cmd {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastCmd
}

func (c *armSeamCalls) recordPaneRead(socket, pane string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paneReads = append(c.paneReads, armPaneRead{socket, pane})
}

func (c *armSeamCalls) recordResolve(rt, container, repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resolves = append(c.resolves, armResolveCall{rt, container, repo})
}

func (c *armSeamCalls) recordedPaneReads() []armPaneRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.paneReads)
}

func (c *armSeamCalls) recordedResolves() []armResolveCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.resolves)
}

// isolateArmEnv points XDG_STATE_HOME and XDG_CONFIG_HOME at fresh temp
// directories and clears CENCI_LAUNCH_ID, returning the babysit state directory
// under the first (not yet created: a missing directory counts as zero live
// supervisors). The config home holds no host config, so nothing is enrolled
// until a test writes one (writeHostConfig), and a developer's real enrollment
// is never read (#2112).
func isolateArmEnv(t *testing.T) string {
	t.Helper()
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(sandbox.LaunchIDEnvName, "")
	return filepath.Join(stateHome, "cenci", "babysit")
}

// installArmSeams isolates the environment (isolateArmEnv), swaps the pane,
// resolve and start seams for recording fakes and restores them via
// t.Cleanup. armLiveSupervisors stays the real babysit.LiveSupervisors over the
// isolated state directory, so cap tests drive it with real state files.
//
// It also stubs armResolveSelfExe with fakeSelfExe (#1372) so the suite never
// reads the developer's ~/.local/bin/cenci, PATH or own executable
// (watch/docs/test-isolation.md); tests that exercise the resolver replace it
// afterwards through installSelfExe.
func installArmSeams(t *testing.T, pane armPaneFn, resolve armResolveFn, start func(*exec.Cmd) error) *armSeamCalls {
	t.Helper()
	calls := &armSeamCalls{stateDir: isolateArmEnv(t)}
	installSelfExe(t, func() (string, error) { return fakeSelfExe, nil })
	origPane, origResolve, origStart, origLive, origWait := armPaneIdentity, armResolveContainerRepo, armStartBabysit, armLiveSupervisors, armConfirmWait
	origRecordChild, origCanonical := armRecordChild, armCanonicalRepo
	// GitHub agrees with the request's spelling unless a test says otherwise.
	armCanonicalRepo = func(_ context.Context, repo string) (string, error) { return repo, nil }
	armConfirmWait = testArmConfirmWait
	armPaneIdentity = func(ctx context.Context, socket, p string) (armPaneInfo, error) {
		calls.pane.Add(1)
		calls.recordPaneRead(socket, p)
		return pane(ctx, socket, p)
	}
	armResolveContainerRepo = func(ctx context.Context, rt, container, repo string) (string, error) {
		calls.resolve.Add(1)
		calls.recordResolve(rt, container, repo)
		return resolve(ctx, rt, container, repo)
	}
	armStartBabysit = func(cmd *exec.Cmd) error {
		calls.start.Add(1)
		calls.recordCmd(cmd)
		return start(cmd)
	}
	t.Cleanup(func() {
		armPaneIdentity, armResolveContainerRepo, armStartBabysit, armLiveSupervisors, armConfirmWait = origPane, origResolve, origStart, origLive, origWait
		armRecordChild, armCanonicalRepo = origRecordChild, origCanonical
	})
	return calls
}

// fakeSelfExe is the fixed absolute path the default test resolver returns.
const fakeSelfExe = "/opt/cenci-test/bin/cenci"

// installSelfExe swaps the armResolveSelfExe seam for resolve, restoring the
// previous value via t.Cleanup.
func installSelfExe(t *testing.T, resolve func() (string, error)) {
	t.Helper()
	orig := armResolveSelfExe
	armResolveSelfExe = resolve
	t.Cleanup(func() { armResolveSelfExe = orig })
}

// freezeArmClock pins armNow so the token bucket never refills mid-test, and
// returns a func that advances the pinned clock.
func freezeArmClock(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	orig := armNow
	var mu sync.Mutex
	fixed := time.Now()
	armNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return fixed
	}
	t.Cleanup(func() { armNow = orig })
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		fixed = fixed.Add(d)
	}
}

// realStart starts a harmless real `true` in place of the supervisor (argv is
// untouched), so the reaper goroutine's Wait ends silently instead of logging a
// "not started" failure that would race a log assertion.
func realStart(t *testing.T) func(*exec.Cmd) error {
	t.Helper()
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("needs a `true` binary to stand in for the supervisor process")
	}
	return func(cmd *exec.Cmd) error {
		cmd.Path, cmd.Dir = truePath, ""
		return cmd.Start()
	}
}

// logLines splits captured log output into its non-empty lines.
func logLines(buf *bytes.Buffer) []string {
	var lines []string
	for _, line := range strings.Split(buf.String(), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// newArmSpawnTestDaemon returns a fresh daemon for hostArmSpawn tests --
// d.armLimiter's zero value is a full bucket on first use and
// d.armReservations' zero value holds no reservation.
func newArmSpawnTestDaemon() *Daemon {
	return newTestDaemon(&tmuxtest.MockClient{})
}

// armReqFor is validArmRequest for another (repo, PR).
func armReqFor(repo string, pr int) ipc.ArmRequest {
	req := validArmRequest()
	req.Repo, req.PR = repo, strconv.Itoa(pr)
	return req
}

// writeLiveStates writes one real babysit.State per PR into stateDir with
// status needs-input, which supervisorLive counts as live whatever the PID.
func writeLiveStates(t *testing.T, stateDir, repo string, prs ...int) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, pr := range prs {
		b, err := json.Marshal(babysit.State{PR: strconv.Itoa(pr), Repo: repo, Status: "needs-input", UpdatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		name := strings.ReplaceAll(repo, "/", "_") + "-" + strconv.Itoa(pr) + ".json"
		if err := os.WriteFile(filepath.Join(stateDir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// prRange returns n consecutive PR numbers starting at from.
func prRange(from, n int) []int {
	prs := make([]int, n)
	for i := range prs {
		prs[i] = from + i
	}
	return prs
}

// -- nack-per-failure-mode matrix ---------------------------------------

// A pane read that fails (tmux error) nacks ReasonArmPaneUnresolvable and stops
// before the bound-container resolution and the spawn.
func TestHostArmSpawn_PaneUnresolvable_NacksAndStopsBeforeRepoResolution(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, failingPane(errors.New("tmux: no such pane")), fixedRepoDir("/repo"), okStart())

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nack(ReasonArmPaneUnresolvable)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmPaneUnresolvable)
	}
	if got := calls.resolve.Load(); got != 0 {
		t.Errorf("armResolveContainerRepo calls = %d, want 0 -- the pane is read before the repo is resolved", got)
	}
	if got := calls.start.Load(); got != 0 {
		t.Errorf("armStartBabysit calls = %d, want 0", got)
	}
}

// A gone pane (empty display-message output, errArmPaneGone) and a pane read
// whose session field is empty both nack ReasonArmPaneUnresolvable.
func TestHostArmSpawn_GonePane_NacksPaneUnresolvable(t *testing.T) {
	emptySession := boundPane()
	emptySession.session = ""
	for name, pane := range map[string]armPaneFn{
		"gone pane":     failingPane(errArmPaneGone),
		"empty session": fixedPane(emptySession),
	} {
		t.Run(name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, pane, fixedRepoDir("/repo"), okStart())

			resp := d.hostArmSpawn(validArmRequest())

			if resp != (nack(ReasonArmPaneUnresolvable)) {
				t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmPaneUnresolvable)
			}
			if r, s := calls.resolve.Load(), calls.start.Load(); r != 0 || s != 0 {
				t.Errorf("resolve calls = %d, start calls = %d, want 0 and 0", r, s)
			}
		})
	}
}

// A pane read failing with context.DeadlineExceeded nacks
// ReasonArmResolutionTimedOut, distinct from a plain ReasonArmPaneUnresolvable.
func TestHostArmSpawn_PaneResolutionTimedOut_NacksDistinctReason(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, failingPane(errors.Join(errors.New("tmux display-message"), context.DeadlineExceeded)), fixedRepoDir("/repo"), okStart())

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nack(ReasonArmResolutionTimedOut)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmResolutionTimedOut)
	}
}

// -- #1135: the launch binding -----------------------------------------------

// Every identity failure past the request's own shape check -- a pane tagged by
// another launch, an untagged pane, a pane whose own ID is malformed, a
// malformed pane read, a missing or non-sandbox container, an unsupported
// runtime -- nacks the one ReasonArmLaunchUnverified and records zero resolve
// and zero spawn calls (so no inspect, and no command named after the runtime
// value, ever runs).
func TestHostArmSpawn_LaunchIdentityFailures_NackLaunchUnverifiedBeforeResolve(t *testing.T) {
	with := func(edit func(*armPaneInfo)) armPaneFn {
		p := boundPane()
		edit(&p)
		return fixedPane(p)
	}
	cases := map[string]armPaneFn{
		"launch ID mismatch":     with(func(p *armPaneInfo) { p.launchID = armOtherLaunchID }),
		"untagged pane":          with(func(p *armPaneInfo) { p.launchID, p.container, p.runtime = "", "", "" }),
		"pane ID is a prefix":    with(func(p *armPaneInfo) { p.launchID = armTestLaunchID[:31] }),
		"pane ID upper case":     with(func(p *armPaneInfo) { p.launchID = strings.ToUpper(armTestLaunchID) }),
		"malformed pane read":    failingPane(errArmPaneMalformed),
		"empty container":        with(func(p *armPaneInfo) { p.container = "" }),
		"non-sandbox container":  with(func(p *armPaneInfo) { p.container = "postgres" }),
		"runtime is a shell":     with(func(p *armPaneInfo) { p.runtime = "sh" }),
		"empty runtime":          with(func(p *armPaneInfo) { p.runtime = "" }),
		"runtime is a full path": with(func(p *armPaneInfo) { p.runtime = "/usr/bin/docker" }),
	}
	for name, pane := range cases {
		t.Run(name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, pane, fixedRepoDir("/repo"), okStart())

			resp := d.hostArmSpawn(validArmRequest())

			if resp != (nack(ReasonArmLaunchUnverified)) {
				t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmLaunchUnverified)
			}
			if got := calls.resolve.Load(); got != 0 {
				t.Errorf("armResolveContainerRepo calls = %d, want 0 -- an unverified launch must never reach the container runtime", got)
			}
			if got := calls.start.Load(); got != 0 {
				t.Errorf("armStartBabysit calls = %d, want 0", got)
			}
		})
	}
}

// One pane read per admitted request, on the request's own socket and pane,
// and the repo resolved from exactly the pane's recorded runtime and container.
func TestHostArmSpawn_OnePaneReadPerAdmittedRequest(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	reqs := []ipc.ArmRequest{validArmRequest(), validArmRequest(), validArmRequest()}
	reqs[0].TmuxSocket, reqs[0].TmuxPane = "/run/tmux/a", "%7"
	reqs[1].TmuxSocket, reqs[1].TmuxPane = "", "%8"
	reqs[2].TmuxSocket, reqs[2].TmuxPane, reqs[2].PR = "/run/tmux/b", "%9", "43"
	var want []armPaneRead
	for i, req := range reqs {
		if resp := d.hostArmSpawn(req); !resp.OK {
			t.Fatalf("request %d: nack %q, want an ack", i, resp.Reason)
		}
		want = append(want, armPaneRead{req.TmuxSocket, req.TmuxPane})
	}

	if got := calls.recordedPaneReads(); !reflect.DeepEqual(got, want) {
		t.Errorf("pane reads = %+v, want exactly one per request with its own socket and pane: %+v", got, want)
	}
	for _, got := range calls.recordedResolves() {
		if want := (armResolveCall{armTestRuntime, armTestContainer, "o/r"}); got != want {
			t.Errorf("resolve call = %+v, want the pane's runtime and container with the request's repo: %+v", got, want)
		}
	}
}

// -- bound-container resolution failures -----------------------------------

// ResolveContainer's failure classes map onto the existing host-repo reasons:
// ErrNoMatch (not running, no /workspace mount, origin mismatch) is not found,
// a wrapped ErrMalformedInspect is probe failed (fail closed), and a deadline is
// a timeout. None of them reaches the spawn.
func TestHostArmSpawn_BoundResolveFailures_Nack(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"no match", hostrepo.ErrNoMatch, ReasonArmHostRepoNotFound},
		{"malformed inspect", fmt.Errorf("hostrepo: docker inspect: %w", hostrepo.ErrMalformedInspect), ReasonArmHostRepoProbeFailed},
		{"other probe error", errors.New("hostrepo: docker inspect: permission denied"), ReasonArmHostRepoProbeFailed},
		{"deadline", errors.Join(errors.New("hostrepo: docker inspect"), context.DeadlineExceeded), ReasonArmResolutionTimedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), failingResolve(tc.err), okStart())

			resp := d.hostArmSpawn(validArmRequest())

			if resp != (nack(tc.want)) {
				t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, tc.want)
			}
			if got := calls.start.Load(); got != 0 {
				t.Errorf("armStartBabysit calls = %d, want 0", got)
			}
		})
	}
}

// TestHostArmSpawn_SpawnFailed_Nacks covers the final stage: a fully
// resolved request whose armStartBabysit seam fails to start the process
// nacks ReasonArmSpawnFailed rather than reporting success.
func TestHostArmSpawn_SpawnFailed_Nacks(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"),
		func(*exec.Cmd) error { return errors.New("fork/exec: resource temporarily unavailable") })
	captureLog(t)

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nackGen(ReasonArmSpawnFailed, 1)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmSpawnFailed)
	}
}

// -- success path: argv/Dir/env/Setsid contract ---------------------------

// A fully resolved, valid request acks OK, and the captured *exec.Cmd carries
// the pane's --session, the bound container's /workspace source as --dir and
// cmd.Dir, the request's --agent/--interval, no --state-dir, neither
// CENCI_SANDBOX nor CENCI_BABYSIT_SUPERVISOR (#1095 auto-adopted answer #8:
// an inherited value would loop arm->spawn->arm or keep the child in the
// foreground), no launch ID in argv or env (#1135), and Setsid.
func TestHostArmSpawn_SuccessPath_CapturesCmdArgvDirEnvSetsid(t *testing.T) {
	const boundSource = "/resolved/host/repo"

	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir(boundSource), okStart())
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "1")

	req := validArmRequest()
	resp := d.hostArmSpawn(req)

	if !resp.OK {
		t.Fatalf("resp.OK = false (reason %q), want an ack for a fully resolved request", resp.Reason)
	}
	if got := calls.start.Load(); got != 1 {
		t.Fatalf("armStartBabysit calls = %d, want exactly 1", got)
	}

	cmd := calls.capturedCmd()
	if cmd == nil {
		t.Fatal("armStartBabysit was invoked but captured no *exec.Cmd")
	}

	assertArgAfter(t, cmd.Args, "--agent", req.Agent)
	assertArgAfter(t, cmd.Args, "--interval", req.Interval.String())
	assertArgAfter(t, cmd.Args, "--session", armTestSession)
	assertArgAfter(t, cmd.Args, "--dir", boundSource)
	if slices.Contains(cmd.Args, "--state-dir") {
		t.Errorf("cmd.Args = %v, want no --state-dir (the daemon-spawned child resolves the host default)", cmd.Args)
	}
	if !slices.Contains(cmd.Args, req.PR) {
		t.Errorf("cmd.Args = %v, want the PR %q present", cmd.Args, req.PR)
	}
	if cmd.Path != fakeSelfExe {
		t.Errorf("cmd.Path = %q, want the resolved self-exec binary %q", cmd.Path, fakeSelfExe)
	}
	if cmd.Dir != boundSource {
		t.Errorf("cmd.Dir = %q, want the bound container's source %q", cmd.Dir, boundSource)
	}

	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "CENCI_SANDBOX=") || strings.HasPrefix(e, "CENCI_BABYSIT_SUPERVISOR=") {
			t.Errorf("cmd.Env carries %q, want CENCI_SANDBOX and CENCI_BABYSIT_SUPERVISOR stripped", e)
		}
		if strings.Contains(e, armTestLaunchID) {
			t.Errorf("cmd.Env carries the launch ID in %q", e)
		}
	}
	for _, a := range cmd.Args {
		if strings.Contains(a, armTestLaunchID) {
			t.Errorf("cmd.Args = %v carries the launch ID", cmd.Args)
		}
	}

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid {
		t.Errorf("cmd.SysProcAttr = %#v, want Setsid true (the spawned supervisor must detach)", cmd.SysProcAttr)
	}
}

func assertArgAfter(t *testing.T, args []string, flag, want string) {
	t.Helper()
	for i, a := range args {
		if a == flag {
			if i+1 >= len(args) {
				t.Errorf("cmd.Args %v: %s has no following value", args, flag)
				return
			}
			if args[i+1] != want {
				t.Errorf("cmd.Args %v: %s = %q, want %q", args, flag, args[i+1], want)
			}
			return
		}
	}
	t.Errorf("cmd.Args %v: %s not found", args, flag)
}

// -- #1135: two sandboxes of one repo, real ResolveContainer -----------------

// newOriginCheckout creates a real git checkout whose origin is url.
func newOriginCheckout(t *testing.T, url string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", url}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

// writeFakeRuntime writes a fake container runtime named bin into shimDir that
// logs its argv to logPath, lists every container on `ps`, and answers
// `inspect` (with or without --type/--format) per container name with its
// /workspace record; an unknown name fails like a real "no such container".
func writeFakeRuntime(t *testing.T, shimDir, bin, logPath string, sources map[string]string) {
	t.Helper()
	var names, arms strings.Builder
	for name, src := range sources {
		names.WriteString(exectest.ShellQuote(name) + " ")
		fmt.Fprintf(&arms, "    %s) printf '%%s::/workspace::true\\n---\\n' %s; shift ;;\n", exectest.ShellQuote(name), exectest.ShellQuote(src))
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> " + exectest.ShellQuote(logPath) + "\n" +
		"case \"$1\" in\n" +
		"ps) printf '%s\\n' " + names.String() + ";;\n" +
		"inspect)\n" +
		"  shift\n" +
		"  while [ $# -gt 0 ]; do\n" +
		"    case \"$1\" in\n" +
		"    --type|--format) shift 2 ;;\n" +
		arms.String() +
		"    *) printf 'Error: No such container: %s\\n' \"$1\" >&2; exit 1 ;;\n" +
		"    esac\n" +
		"  done\n" +
		"  ;;\n" +
		"*) exit 2 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(shimDir, bin), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// readCallLog returns the logged argv lines (a missing log is no calls).
func readCallLog(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// The regression test for #1135 item 2: two running sandboxes whose origins
// both normalize to the request's repo. The old scan-every-container resolve is
// ambiguous over this fixture (the positive control), yet an arm bound to
// container A spawns in A's source and one bound to B in B's, each through
// exactly one `docker inspect` of the bound container and no `ps`, and never
// touching the other runtime.
func TestHostArmSpawn_TwoSandboxesOfOneRepo_BoundContainerWins(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs a real git for the origin read")
	}
	const containerA, containerB = "claude-cenci-r-a", "codex-cenci-r-b"
	srcA := newOriginCheckout(t, "https://github.com/o/r.git")
	srcB := newOriginCheckout(t, "git@github.com:o/r.git")
	sources := map[string]string{containerA: srcA, containerB: srcB}

	shimDir := t.TempDir()
	dockerLog, podmanLog := filepath.Join(t.TempDir(), "docker.log"), filepath.Join(t.TempDir(), "podman.log")
	writeFakeRuntime(t, shimDir, "docker", dockerLog, sources)
	writeFakeRuntime(t, shimDir, "podman", podmanLog, sources)

	var bound atomic.Value
	bound.Store(containerA)
	pane := func(context.Context, string, string) (armPaneInfo, error) {
		p := boundPane()
		p.container = bound.Load().(string)
		return p, nil
	}
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, pane, nil, okStart())
	armResolveContainerRepo = hostrepo.ResolveContainer // the real resolver; installArmSeams' cleanup restores it
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Positive control: the fixture really is ambiguous for the old resolver.
	if _, err := hostrepo.Resolve(context.Background(), "o/r"); !errors.Is(err, hostrepo.ErrAmbiguous) {
		t.Fatalf("hostrepo.Resolve over the fixture = %v, want ErrAmbiguous (the fixture must hold two matching sandboxes)", err)
	}
	for _, p := range []string{dockerLog, podmanLog} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}

	for i, tc := range []struct{ container, wantDir string }{{containerA, srcA}, {containerB, srcB}} {
		bound.Store(tc.container)
		// One PR each: a repeat of a confirmed PR is a duplicate and spawns nothing.
		resp := d.hostArmSpawn(armReqFor("o/r", 42+i))
		if resp.Reason == ReasonArmHostRepoAmbiguous {
			t.Fatalf("bound to %s: nack %q -- another sandbox's origin must never block a bound arm", tc.container, resp.Reason)
		}
		if !resp.OK {
			t.Fatalf("bound to %s: nack %q, want an ack", tc.container, resp.Reason)
		}
		cmd := calls.capturedCmd()
		assertArgAfter(t, cmd.Args, "--dir", tc.wantDir)
		if cmd.Dir != tc.wantDir {
			t.Errorf("bound to %s: cmd.Dir = %q, want %q", tc.container, cmd.Dir, tc.wantDir)
		}

		lines := readCallLog(t, dockerLog)
		if len(lines) != 1 || !strings.HasPrefix(lines[0], "inspect --type container ") || !strings.HasSuffix(lines[0], " "+tc.container) {
			t.Errorf("bound to %s: docker calls = %q, want exactly one `inspect --type container ... %s` and no ps", tc.container, lines, tc.container)
		}
		if err := os.Remove(dockerLog); err != nil {
			t.Fatal(err)
		}
	}
	if got := readCallLog(t, podmanLog); got != nil {
		t.Errorf("podman calls = %q, want none: the pane recorded docker", got)
	}
}

// -- #1135: live-supervisor caps ---------------------------------------------

// assertCapNack asserts a ReasonArmSupervisorCapReached nack and no new spawn.
func assertCapNack(t *testing.T, resp ipc.ArmResponse, calls *armSeamCalls, startsBefore int32) {
	t.Helper()
	if resp != (nack(ReasonArmSupervisorCapReached)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmSupervisorCapReached)
	}
	if got := calls.start.Load(); got != startsBefore {
		t.Errorf("armStartBabysit calls = %d, want unchanged at %d", got, startsBefore)
	}
}

// 8 live supervisors for a repo (counted case-insensitively) refuse a new PR of
// that repo, while the same request for a repo with fewer is admitted.
func TestHostArmSpawn_RepoCap_RefusesNinthSupervisor(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap/2)...)
	writeLiveStates(t, calls.stateDir, "O/R", prRange(200, armRepoSupervisorCap-armRepoSupervisorCap/2)...)
	writeLiveStates(t, calls.stateDir, "o/other", prRange(300, armRepoSupervisorCap-1)...)

	assertCapNack(t, d.hostArmSpawn(armReqFor("o/r", 42)), calls, 0)

	if resp := d.hostArmSpawn(armReqFor("o/other", 42)); !resp.OK {
		t.Errorf("o/other at %d live: nack %q, want an ack", armRepoSupervisorCap-1, resp.Reason)
	}
}

// A refused (group-writable) state file named for the repo may be a live
// supervisor, so it counts toward that repo's cap (#1985): 7 live supervisors
// plus one refused file refuse the o/r arm, while the same file hashed from
// another repo leaves it admitted.
func TestHostArmSpawn_RepoCap_CountsARefusedStateFileOfTheRepo(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fileRepo  string
		wantAdmit bool
	}{
		{"refused file of the repo", "o/r", false},
		{"refused file of another repo", "o/other", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
			writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap-1)...)

			sum := sha256.Sum256([]byte(tc.fileRepo))
			refused := filepath.Join(calls.stateDir, hex.EncodeToString(sum[:6])+"-99.json")
			if err := os.WriteFile(refused, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(refused, 0o620); err != nil {
				t.Fatal(err)
			}

			resp := d.hostArmSpawn(armReqFor("o/r", 42))

			if tc.wantAdmit {
				if !resp.OK {
					t.Errorf("nack %q, want an ack: the refused file is another repo's", resp.Reason)
				}
				return
			}
			assertCapNack(t, resp, calls, 0)
		})
	}
}

// 24 live supervisors across the host refuse a new (repo, PR) even for a repo
// below its own cap; 23 admit it (the boundary).
func TestHostArmSpawn_HostCap_RefusesAtTwentyFour(t *testing.T) {
	perRepo := armHostSupervisorCap / 4
	if perRepo >= armRepoSupervisorCap {
		t.Fatalf("fixture needs per-repo counts below the repo cap: %d", perRepo)
	}
	for _, tc := range []struct {
		live  int
		admit bool
	}{{armHostSupervisorCap, false}, {armHostSupervisorCap - 1, true}} {
		t.Run(fmt.Sprintf("%d live", tc.live), func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
			remaining := tc.live
			for i := 0; remaining > 0; i++ {
				n := min(perRepo, remaining)
				writeLiveStates(t, calls.stateDir, fmt.Sprintf("o/repo%d", i), prRange(100, n)...)
				remaining -= n
			}

			resp := d.hostArmSpawn(armReqFor("o/new", 1))

			if tc.admit {
				if !resp.OK {
					t.Errorf("nack %q, want an ack below the host cap", resp.Reason)
				}
				return
			}
			assertCapNack(t, resp, calls, 0)
		})
	}
}

// A re-arm of a (repo, PR) that already has a live supervisor is spawned at the
// repo cap: the child's own .lock refuses the duplicate with the clearer
// "supervisor already running".
func TestHostArmSpawn_RearmOfLiveSupervisor_SkipsCap(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	writeLiveStates(t, calls.stateDir, "o/r", append(prRange(100, armRepoSupervisorCap-1), 42)...)

	if resp := d.hostArmSpawn(armReqFor("o/r", 42)); !resp.OK {
		t.Fatalf("re-arm of a live PR at the cap: nack %q, want an ack", resp.Reason)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want 1", got)
	}
}

// Five concurrent admitted arms for distinct PRs of a repo holding 7 live
// supervisors: arms that are spawning but not yet visible count toward the cap,
// so exactly one spawns and four are refused.
func TestHostArmSpawn_ConcurrentArmsAtSevenLive_OneSpawnFourCapNacks(t *testing.T) {
	freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap-1)...)

	const arms = armBucketBurst
	var ok, capped atomic.Int32
	var other sync.Map
	var wg sync.WaitGroup
	wg.Add(arms)
	for i := 0; i < arms; i++ {
		go func(pr int) {
			defer wg.Done()
			switch resp := d.hostArmSpawn(armReqFor("o/r", pr)); {
			case resp.OK:
				ok.Add(1)
			case resp.Reason == ReasonArmSupervisorCapReached:
				capped.Add(1)
			default:
				other.Store(pr, resp.Reason)
			}
		}(1 + i)
	}
	wg.Wait()

	other.Range(func(pr, reason any) bool {
		t.Errorf("PR %v: nack %q, want an ack or the cap reason", pr, reason)
		return true
	})
	if ok.Load() != 1 || capped.Load() != arms-1 {
		t.Errorf("acks = %d, cap nacks = %d, want 1 and %d", ok.Load(), capped.Load(), arms-1)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want exactly 1", got)
	}
}

// A reservation is released at once when the spawn fails, so the next arm at 7
// live is admitted; a held reservation expires after babysit.ArmingLivenessGrace.
func TestHostArmSpawn_Reservations_ReleasedOnFailureAndExpire(t *testing.T) {
	advance := freezeArmClock(t)
	var failStart atomic.Bool
	start := func(cmd *exec.Cmd) error {
		if failStart.Load() {
			return errors.New("fork/exec: start refused")
		}
		return okStart()(cmd)
	}
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
	writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap-1)...)
	captureLog(t)

	failStart.Store(true)
	if resp := d.hostArmSpawn(armReqFor("o/r", 1)); resp.Reason != ReasonArmSpawnFailed {
		t.Fatalf("failed start: resp = %+v, want reason %q", resp, ReasonArmSpawnFailed)
	}
	failStart.Store(false)
	if resp := d.hostArmSpawn(armReqFor("o/r", 2)); !resp.OK {
		t.Fatalf("after a failed start: nack %q, want an ack -- the failed arm's reservation must be released", resp.Reason)
	}
	startsBefore := calls.start.Load()
	assertCapNack(t, d.hostArmSpawn(armReqFor("o/r", 3)), calls, startsBefore)

	advance(babysit.ArmingLivenessGrace)
	if resp := d.hostArmSpawn(armReqFor("o/r", 3)); !resp.OK {
		t.Errorf("after the grace: nack %q, want an ack -- an expired reservation no longer counts", resp.Reason)
	}
}

// A reservation whose supervisor became visible in the state directory is
// dropped rather than counted twice, and a re-arm of a reserved key skips the
// cap.
func TestHostArmSpawn_Reservations_DroppedOnceLiveAndReservedKeySkipsCap(t *testing.T) {
	freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap-2)...)

	if resp := d.hostArmSpawn(armReqFor("o/r", 1)); !resp.OK {
		t.Fatalf("PR 1: nack %q, want an ack", resp.Reason)
	}
	if resp := d.hostArmSpawn(armReqFor("o/r", 2)); !resp.OK {
		t.Fatalf("PR 2: nack %q, want an ack (live + reserved = %d)", resp.Reason, armRepoSupervisorCap-1)
	}
	// Disk + reservations is now at the cap; a re-arm of reserved PR 1 skips it.
	if resp := d.hostArmSpawn(armReqFor("o/r", 1)); !resp.OK {
		t.Fatalf("re-arm of reserved PR 1: nack %q, want an ack", resp.Reason)
	}

	// PR 1's supervisor becomes visible: its reservation must not count twice.
	// The five arms here use exactly the frozen bucket's armBucketBurst tokens.
	writeLiveStates(t, calls.stateDir, "o/r", 1)
	assertCapNack(t, d.hostArmSpawn(armReqFor("o/r", 3)), calls, calls.start.Load())
	if err := os.Remove(filepath.Join(calls.stateDir, "o_r-100.json")); err != nil {
		t.Fatal(err)
	}
	if resp := d.hostArmSpawn(armReqFor("o/r", 3)); !resp.OK {
		t.Errorf("PR 3 at %d live + PR 2 reserved: nack %q, want an ack -- PR 1 must count once", armRepoSupervisorCap-2, resp.Reason)
	}
}

// The count source failing refuses the arm with
// ReasonArmSupervisorCountUnavailable before any spawn. Through the seam this
// runs on every runner, root included.
func TestHostArmSpawn_SupervisorCountUnavailable_ViaSeam(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	armLiveSupervisors = func(string) (babysit.LiveCounts, error) {
		return babysit.LiveCounts{}, errors.New("list babysit state directory: permission denied")
	}

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nack(ReasonArmSupervisorCountUnavailable)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmSupervisorCountUnavailable)
	}
	if got := calls.start.Load(); got != 0 {
		t.Errorf("armStartBabysit calls = %d, want 0", got)
	}
}

// A count failure is a host fault (a bad state directory nacks every arm until
// fixed), not something a container can trigger, so it is logged without
// cfg.Verbose, like a spawn failure (#1372). The line names the wrapped
// state-directory error and never the launch ID.
func TestHostArmSpawn_SupervisorCountUnavailable_LogsWithoutVerbose(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	const stateErr = "list babysit state directory: permission denied"
	armLiveSupervisors = func(string) (babysit.LiveCounts, error) {
		return babysit.LiveCounts{}, errors.New(stateErr)
	}
	buf := captureLog(t)

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nack(ReasonArmSupervisorCountUnavailable)) {
		t.Fatalf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmSupervisorCountUnavailable)
	}
	if !strings.Contains(buf.String(), stateErr) {
		t.Errorf("log = %q, want a line carrying the state-directory error without cfg.Verbose", buf.String())
	}
	for _, id := range []string{armTestLaunchID, armOtherLaunchID} {
		if strings.Contains(buf.String(), id) {
			t.Errorf("log %q carries a launch ID", buf.String())
		}
	}
}

// An unreadable state directory (permission denied, real chmod 000) refuses the
// arm with ReasonArmSupervisorCountUnavailable. The positive control fails the
// test when the directory is still readable (a root runner), so it can never
// pass without exercising the branch (watch/docs/test-strategy.md). A missing
// directory counts as zero and is admitted.
func TestHostArmSpawn_SupervisorCountUnavailable_UnreadableStateDir(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	if resp := d.hostArmSpawn(armReqFor("o/r", 1)); !resp.OK {
		t.Fatalf("missing state directory: nack %q, want an ack (zero live)", resp.Reason)
	}

	writeLiveStates(t, calls.stateDir, "o/r", 100)
	if err := os.Chmod(calls.stateDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(calls.stateDir, 0o700) })
	if _, err := os.ReadDir(calls.stateDir); err == nil {
		t.Fatalf("positive control: %s is still readable after chmod 000 (root runner?); the permission-denied branch would not run", calls.stateDir)
	}

	resp := d.hostArmSpawn(armReqFor("o/r", 2))

	if resp != (nack(ReasonArmSupervisorCountUnavailable)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmSupervisorCountUnavailable)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want 1 (only the missing-directory arm)", got)
	}
}

// One state file that fails to decode counts as a live supervisor toward the
// host total only: it does not fill a repo's quota, but it does reach the host
// cap.
func TestHostArmSpawn_CorruptStateFile_CountsTowardHostTotalOnly(t *testing.T) {
	writeCorrupt := func(t *testing.T, stateDir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(stateDir, "corrupt-1.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("not toward the repo", func(t *testing.T) {
		d := newArmSpawnTestDaemon()
		calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
		writeLiveStates(t, calls.stateDir, "o/r", prRange(100, armRepoSupervisorCap-1)...)
		writeCorrupt(t, calls.stateDir)

		if resp := d.hostArmSpawn(armReqFor("o/r", 42)); !resp.OK {
			t.Errorf("nack %q, want an ack: a corrupt file must not count toward o/r", resp.Reason)
		}
	})

	t.Run("toward the host", func(t *testing.T) {
		d := newArmSpawnTestDaemon()
		calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
		perRepo := armRepoSupervisorCap - 1
		for i, remaining := 0, armHostSupervisorCap-1; remaining > 0; i++ {
			n := min(perRepo, remaining)
			writeLiveStates(t, calls.stateDir, fmt.Sprintf("o/repo%d", i), prRange(100, n)...)
			remaining -= n
		}
		writeCorrupt(t, calls.stateDir)

		assertCapNack(t, d.hostArmSpawn(armReqFor("o/new", 1)), calls, 0)
	})
}

// -- no launch ID in replies or logs ----------------------------------------

// With Verbose on, no reply and no host log line on the arm path carries the
// request's launch ID or the pane's, and neither does the supervision record
// (#1786): a mismatch, a spawn failure, a success, a pending arm and a child that
// exits unconfirmed (through handleArmRequest, so the validation and
// socket-rejection logs are covered too). The always-on outcome lines of the
// forwarded acknowledgement are inside that check.
func TestArmRequest_LaunchIDNeverInRepliesOrLogs(t *testing.T) {
	mismatch := boundPane()
	mismatch.launchID = armOtherLaunchID
	for _, tc := range []struct {
		name    string
		pane    armPaneFn
		start   func(t *testing.T) func(*exec.Cmd) error
		wantOK  bool
		wantRec bool // a record was written for the arm
	}{
		{"mismatch", fixedPane(mismatch), func(*testing.T) func(*exec.Cmd) error { return okStart() }, false, false},
		{"spawn failure", fixedPane(boundPane()), func(*testing.T) func(*exec.Cmd) error {
			return func(*exec.Cmd) error { return errors.New("fork/exec: start refused") }
		}, false, true},
		{"success", fixedPane(boundPane()), func(*testing.T) func(*exec.Cmd) error { return okStart() }, true, true},
		{"pending", fixedPane(boundPane()), func(*testing.T) func(*exec.Cmd) error { return silentStart() }, false, true},
		{"child exited unconfirmed", fixedPane(boundPane()), realStart, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			d.armSpawn = d.hostArmSpawn
			d.cfg.Verbose = true
			installArmSeams(t, tc.pane, fixedRepoDir(t.TempDir()), tc.start(t))
			armConfirmWait = 3 * time.Second // the `true` child's refusal always lands first
			buf := captureLog(t)

			req := validArmRequest()
			req.TmuxSocket = filepath.Join(t.TempDir(), "untrusted") // logged and dropped under Verbose
			resp := d.handleArmRequest(req)

			if resp.OK != tc.wantOK {
				t.Fatalf("resp = %+v, want OK=%v", resp, tc.wantOK)
			}
			if buf.Len() == 0 {
				t.Fatal("verbose log is empty, want the arm path to log (or the assertion below is vacuous)")
			}
			var record []byte
			if tc.wantRec {
				record = armRecordBytes(t, "o/r", "42")
			}
			for _, id := range []string{armTestLaunchID, armOtherLaunchID} {
				if strings.Contains(resp.Reason, id) {
					t.Errorf("reply %+v carries a launch ID", resp)
				}
				if strings.Contains(buf.String(), id) {
					t.Errorf("log %q carries a launch ID", buf.String())
				}
				if strings.Contains(string(record), id) {
					t.Errorf("supervision record %q carries a launch ID", record)
				}
			}
		})
	}
}

// -- verbose-gated reject logging ------------------------------------------

// TestHostArmSpawn_RejectLogsUnderVerbose covers the reject-branch logging
// rule (watch/docs/hook-events.md rule 2) across the reject modes: each must
// log under cfg.Verbose and stay silent when it's off.
func TestHostArmSpawn_RejectLogsUnderVerbose(t *testing.T) {
	mismatch := boundPane()
	mismatch.launchID = armOtherLaunchID
	cases := []struct {
		name     string
		pane     armPaneFn
		resolve  armResolveFn
		liveRepo int // live supervisors of o/r to seed
	}{
		{"pane unresolvable", failingPane(errors.New("no pane")), fixedRepoDir("/repo"), 0},
		{"launch unverified", fixedPane(mismatch), fixedRepoDir("/repo"), 0},
		{"host repo not found", fixedPane(boundPane()), failingResolve(hostrepo.ErrNoMatch), 0},
		{"supervisor cap reached", fixedPane(boundPane()), fixedRepoDir("/repo"), armRepoSupervisorCap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, tc.pane, tc.resolve, okStart())
			writeLiveStates(t, calls.stateDir, "o/r", prRange(100, tc.liveRepo)...)

			buf := captureLog(t)
			d.cfg.Verbose = false
			if resp := d.hostArmSpawn(validArmRequest()); resp.OK {
				t.Fatal("resp.OK = true, want a reject")
			}
			if buf.Len() != 0 {
				t.Errorf("log output with cfg.Verbose=false: %q, want no output", buf.String())
			}

			buf.Reset()
			d.cfg.Verbose = true
			d.hostArmSpawn(validArmRequest())
			if buf.Len() == 0 {
				t.Error("log output with cfg.Verbose=true: empty, want the reject branch to log")
			}
		})
	}

	// The rate-limited branch needs a primed bucket, so it cannot share the
	// table's single fresh-daemon shape. The clock is frozen so no token
	// refills between the primed requests and the asserted ones. The priming
	// requests are admitted (the token is taken first) and then fail at the
	// start seam: a successful start would spawn a reapArmSpawn goroutine that
	// reads d.cfg.Verbose while this test flips it.
	t.Run("rate limited", func(t *testing.T) {
		freezeArmClock(t)
		d := newArmSpawnTestDaemon()
		installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), func(*exec.Cmd) error { return errors.New("start refused") })
		buf := captureLog(t)
		for i := 0; i < armBucketBurst; i++ {
			if resp := d.hostArmSpawn(validArmRequest()); resp.Reason != ReasonArmSpawnFailed {
				t.Fatalf("priming request %d: resp.Reason = %q, want %q (admitted, then start refused)", i, resp.Reason, ReasonArmSpawnFailed)
			}
		}

		buf.Reset()
		d.cfg.Verbose = false
		if resp := d.hostArmSpawn(validArmRequest()); resp.Reason != ReasonArmRateLimited {
			t.Fatalf("resp.Reason = %q, want %q", resp.Reason, ReasonArmRateLimited)
		}
		if buf.Len() != 0 {
			t.Errorf("log output with cfg.Verbose=false: %q, want no output", buf.String())
		}

		buf.Reset()
		d.cfg.Verbose = true
		if resp := d.hostArmSpawn(validArmRequest()); resp.Reason != ReasonArmRateLimited {
			t.Fatalf("resp.Reason = %q, want %q", resp.Reason, ReasonArmRateLimited)
		}
		if buf.Len() == 0 {
			t.Error("log output with cfg.Verbose=true: empty, want the rate-limited reject to log")
		}
	})
}

// -- #1372: self-exec binary resolution and spawn-failure visibility ---------

// writeExecutableFixture creates an executable regular file in a fresh temp
// dir and returns its path.
func writeExecutableFixture(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// deletedExecutablePath returns a path that existed and was then removed --
// what os.Executable() reports for a daemon whose plugin cache was refreshed.
func deletedExecutablePath(t *testing.T) string {
	t.Helper()
	path := writeExecutableFixture(t, "cenci-deleted")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestHostArmSpawn_DeletedExecutable_SpawnsInstallLink is the #1372 repro: the
// daemon's own binary was deleted by a plugin refresh, yet the install link
// under HOME still points at a working binary. The spawned child must come
// from that link, through the real selfexe resolver.
func TestHostArmSpawn_DeletedExecutable_SpawnsInstallLink(t *testing.T) {
	home := t.TempDir()
	fixture := writeExecutableFixture(t, "cenci-installed")
	link := filepath.Join(home, ".local", "bin", "cenci")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixture, link); err != nil {
		t.Fatal(err)
	}
	deleted := deletedExecutablePath(t)

	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir(t.TempDir()), okStart())
	resolver := selfexe.Resolver{
		HomeDir:    func() string { return home },
		LookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
		Executable: func() (string, error) { return deleted, nil },
		GOOS:       runtime.GOOS,
	}
	installSelfExe(t, resolver.Resolve)

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}) {
		t.Fatalf("resp = %+v, want a confirmed ack despite the deleted daemon executable", resp)
	}
	cmd := calls.capturedCmd()
	if cmd == nil {
		t.Fatal("armStartBabysit was invoked but captured no *exec.Cmd")
	}
	if cmd.Path != link {
		t.Errorf("cmd.Path = %q, want the install link %q, not the deleted executable %q", cmd.Path, link, deleted)
	}
}

// TestHostArmSpawn_SpawnFailure_AlwaysLogsAndNacksBareReason covers both
// spawn-failure branches (resolver error, start error): with cfg.Verbose off
// there is still exactly one host log line naming the attempted path (or the
// no-usable-binary sentinel), the error and a restart hint, while the nack
// carries only the bare constant -- no host path, no error text.
func TestHostArmSpawn_SpawnFailure_AlwaysLogsAndNacksBareReason(t *testing.T) {
	resolveErr := fmt.Errorf("%w: tried link, PATH and os.Executable (resolver-detail)", selfexe.ErrNoUsableBinary)
	startErr := errors.New("fork/exec: start-detail")

	cases := []struct {
		name       string
		resolve    func() (string, error)
		start      func(*exec.Cmd) error
		wantInLog  []string
		hostDetail []string
	}{
		{
			name:       "resolver error",
			resolve:    func() (string, error) { return "", resolveErr },
			start:      okStart(),
			wantInLog:  []string{"no usable cenci binary", resolveErr.Error(), "restart"},
			hostDetail: []string{"no usable cenci binary", "resolver-detail"},
		},
		{
			name:       "start error",
			resolve:    func() (string, error) { return fakeSelfExe, nil },
			start:      func(*exec.Cmd) error { return startErr },
			wantInLog:  []string{fakeSelfExe, startErr.Error(), "restart"},
			hostDetail: []string{fakeSelfExe, "start-detail"},
		},
	}
	for _, tc := range cases {
		for _, verbose := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s verbose=%v", tc.name, verbose), func(t *testing.T) {
				d := newArmSpawnTestDaemon()
				d.cfg.Verbose = verbose
				installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), tc.start)
				installSelfExe(t, tc.resolve)
				buf := captureLog(t)

				resp := d.hostArmSpawn(validArmRequest())

				if resp != (nackGen(ReasonArmSpawnFailed, 1)) {
					t.Errorf("resp = %+v, want exactly {OK:false Reason:%q}", resp, ReasonArmSpawnFailed)
				}
				for _, detail := range tc.hostDetail {
					if strings.Contains(resp.Reason, detail) {
						t.Errorf("resp.Reason = %q leaks host detail %q", resp.Reason, detail)
					}
				}
				lines := logLines(buf)
				if len(lines) != 1 {
					t.Fatalf("log lines = %d (%q), want exactly one line per failed admitted request", len(lines), buf.String())
				}
				for _, want := range tc.wantInLog {
					if !strings.Contains(lines[0], want) {
						t.Errorf("log line %q does not contain %q", lines[0], want)
					}
				}
			})
		}
	}
}

// TestHostArmSpawn_BinaryDeletedBeforeStart_NacksAndLogsPath covers the race
// between resolution and start: the resolved binary vanishes, the real
// cmd.Start() fails, and the nack is the bare reason while the always-on log
// line names the vanished path and the start error.
func TestHostArmSpawn_BinaryDeletedBeforeStart_NacksAndLogsPath(t *testing.T) {
	gone := deletedExecutablePath(t)
	var startErr error
	start := func(cmd *exec.Cmd) error {
		startErr = cmd.Start()
		return startErr
	}

	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir(t.TempDir()), start)
	installSelfExe(t, func() (string, error) { return gone, nil })
	buf := captureLog(t)

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nackGen(ReasonArmSpawnFailed, 1)) {
		t.Errorf("resp = %+v, want exactly {OK:false Reason:%q}", resp, ReasonArmSpawnFailed)
	}
	if startErr == nil {
		t.Fatal("the real cmd.Start() succeeded for a deleted binary, want a start error")
	}
	lines := logLines(buf)
	if len(lines) != 1 {
		t.Fatalf("log lines = %d (%q), want exactly one", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], gone) {
		t.Errorf("log line %q does not name the deleted path %q", lines[0], gone)
	}
	if !strings.Contains(lines[0], startErr.Error()) {
		t.Errorf("log line %q does not contain the start error %q", lines[0], startErr)
	}
}

// TestHostArmSpawn_ProcSelfExe_ArgvKeepsBabysitAndPR covers the last-resort
// candidate: when the child is spawned through /proc/self/exe its argv must
// still carry `babysit` and the PR, because internal/babysit's
// /proc/<pid>/cmdline ownership check matches on argv, not on the binary path.
func TestHostArmSpawn_ProcSelfExe_ArgvKeepsBabysitAndPR(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc/self/exe is only a spawn candidate on Linux")
	}
	if _, err := os.Lstat("/proc/self/exe"); err != nil {
		t.Skipf("procfs unavailable: %v", err)
	}
	resolver := selfexe.Resolver{
		HomeDir:    func() string { return "" },
		LookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
		Executable: func() (string, error) { return deletedExecutablePath(t), nil },
		GOOS:       "linux",
	}

	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir(t.TempDir()), okStart())
	installSelfExe(t, resolver.Resolve)

	req := validArmRequest()
	resp := d.hostArmSpawn(req)

	if !resp.OK {
		t.Fatalf("resp = %+v, want an ack through /proc/self/exe", resp)
	}
	cmd := calls.capturedCmd()
	if cmd == nil {
		t.Fatal("armStartBabysit was invoked but captured no *exec.Cmd")
	}
	if cmd.Path != "/proc/self/exe" {
		t.Errorf("cmd.Path = %q, want /proc/self/exe", cmd.Path)
	}
	var hasBabysit, hasPR bool
	for _, a := range cmd.Args[1:] {
		hasBabysit = hasBabysit || a == "babysit"
		hasPR = hasPR || a == req.PR
	}
	if !hasBabysit || !hasPR {
		t.Errorf("cmd.Args = %v, want both %q and the PR %q so babysit's cmdline ownership check still matches", cmd.Args, "babysit", req.PR)
	}
}

// TestHostArmSpawn_RepeatedSpawnFailures_OneLogLinePerAdmittedRequest bounds
// the always-on log volume: requests past the token bucket are rejected before
// resolution and stay verbose-only, so 2*armBucketBurst failing requests with
// verbose off write exactly armBucketBurst lines.
func TestHostArmSpawn_RepeatedSpawnFailures_OneLogLinePerAdmittedRequest(t *testing.T) {
	freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	installSelfExe(t, func() (string, error) { return "", selfexe.ErrNoUsableBinary })
	buf := captureLog(t)

	var spawnFailed, rateLimited int
	for i := 0; i < 2*armBucketBurst; i++ {
		switch resp := d.hostArmSpawn(validArmRequest()); resp.Reason {
		case ReasonArmSpawnFailed:
			spawnFailed++
		case ReasonArmRateLimited:
			rateLimited++
		default:
			t.Fatalf("request %d: resp = %+v, want a spawn-failed or rate-limited nack", i, resp)
		}
	}

	if spawnFailed != armBucketBurst || rateLimited != armBucketBurst {
		t.Fatalf("spawn-failed nacks = %d, rate-limited nacks = %d, want %d of each", spawnFailed, rateLimited, armBucketBurst)
	}
	if got := len(logLines(buf)); got != armBucketBurst {
		t.Errorf("log lines = %d (%q), want %d: one per admitted request, none for over-rate ones", got, buf.String(), armBucketBurst)
	}
}

// -- rate limiting ----------------------------------------------------------

// TestHostArmSpawn_BurstUpToCapacityAdmitted covers the token bucket's
// burst allowance: armBucketBurst consecutive requests on a fresh daemon
// (zero-value armLimiter = full bucket on first use) must all be admitted
// through to a successful spawn.
func TestHostArmSpawn_BurstUpToCapacityAdmitted(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	// One PR each: an arm of a PR whose supervisor already confirmed is a duplicate
	// (#1786) and spawns nothing, which would not exercise the spawn this test counts.
	for i := 0; i < armBucketBurst; i++ {
		resp := d.hostArmSpawn(armReqFor("o/r", i+1))
		if !resp.OK {
			t.Fatalf("request %d/%d: resp.OK = false (reason %q), want every request up to burst capacity (%d) admitted", i+1, armBucketBurst, resp.Reason, armBucketBurst)
		}
	}
}

// The request after burst capacity is exhausted nacks ReasonArmRateLimited
// before any pane read, bound-container resolution or fork (#1095 Decisions:
// "gate the whole arm path, not just the spawn"; #1135 keeps the order).
func TestHostArmSpawn_OverCapacity_NacksRateLimited_SeamsNeverInvoked(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	for i := 0; i < armBucketBurst; i++ {
		if resp := d.hostArmSpawn(armReqFor("o/r", i+1)); !resp.OK {
			t.Fatalf("priming request %d: resp.OK = false (reason %q), want admitted", i, resp.Reason)
		}
	}
	paneBefore, resolveBefore, startBefore := calls.pane.Load(), calls.resolve.Load(), calls.start.Load()

	resp := d.hostArmSpawn(validArmRequest())

	if resp != (nack(ReasonArmRateLimited)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmRateLimited)
	}
	if got := calls.pane.Load(); got != paneBefore {
		t.Errorf("armPaneIdentity calls = %d, want unchanged at %d -- the rate gate must run before any pane read", got, paneBefore)
	}
	if got := calls.resolve.Load(); got != resolveBefore {
		t.Errorf("armResolveContainerRepo calls = %d, want unchanged at %d", got, resolveBefore)
	}
	if got := calls.start.Load(); got != startBefore {
		t.Errorf("armStartBabysit calls = %d, want unchanged at %d", got, startBefore)
	}
}

// TestHostArmSpawn_RateLimitReplenishesAfterRefillInterval covers the
// bucket's refill side: once capacity is exhausted, advancing armNow past
// armBucketRefill must admit exactly one more request.
func TestHostArmSpawn_RateLimitReplenishesAfterRefillInterval(t *testing.T) {
	advance := freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	for i := 0; i < armBucketBurst; i++ {
		if resp := d.hostArmSpawn(armReqFor("o/r", i+1)); !resp.OK {
			t.Fatalf("priming request %d: resp.OK = false (reason %q), want admitted", i, resp.Reason)
		}
	}
	if resp := d.hostArmSpawn(validArmRequest()); resp.OK || resp.Reason != ReasonArmRateLimited {
		t.Fatalf("resp = %+v, want a rate-limited nack once capacity is exhausted", resp)
	}

	advance(armBucketRefill)
	resp := d.hostArmSpawn(validArmRequest())
	if !resp.OK {
		t.Errorf("resp.OK = false (reason %q), want admitted once armNow advances past the refill interval", resp.Reason)
	}
}

// TestHostArmSpawn_RateLimiterRaceClean covers the mutex-guarding
// requirement: hostArmSpawn executes on the ipc.EventReceiver's connection
// goroutine, so concurrent callers must never race on d.armLimiter or
// d.armReservations. Run with -race; at most armBucketBurst calls out of a
// larger concurrent burst may be admitted.
func TestHostArmSpawn_RateLimiterRaceClean(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	const concurrentRequests = armBucketBurst * 4
	var admitted atomic.Int32
	var wg sync.WaitGroup
	wg.Add(concurrentRequests)
	for i := 0; i < concurrentRequests; i++ {
		go func(pr int) {
			defer wg.Done()
			// One PR each, so every admitted arm spawns and confirms (a repeat of a
			// confirmed PR would be a duplicate: ok too, but spawning nothing).
			if resp := d.hostArmSpawn(armReqFor("o/r", pr)); resp.OK {
				admitted.Add(1)
			}
		}(i + 1)
	}
	wg.Wait()

	if got := admitted.Load(); got != armBucketBurst {
		t.Errorf("admitted = %d, want exactly %d (burst capacity) out of %d concurrent requests", got, armBucketBurst, concurrentRequests)
	}
}

// -- #1095 review fix: a real subprocess deadline kill must actually
// classify as ReasonArmResolutionTimedOut -----------------------------------
//
// These let a real *exec.Cmd get killed by armSpawnBudget's context deadline
// and assert the resulting error, once it reaches hostArmSpawn through the
// real (non-seamed) pane read or bound-container resolution, produces
// ReasonArmResolutionTimedOut -- the seam-level timeout tests above fabricate
// the joined error and would stay green even if execArmTmux/runRuntime never
// wrapped context.DeadlineExceeded on a mid-call kill.

// A fake `tmux` on PATH sleeps well past armSpawnBudget with the real
// defaultArmPaneIdentity in place.
func TestHostArmSpawn_PaneResolutionRealDeadlineExceeded_NacksResolutionTimedOut(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, nil, fixedRepoDir("/repo"), okStart())
	armPaneIdentity = defaultArmPaneIdentity // the real reader; installArmSeams' cleanup restores the seam

	shimDir := t.TempDir()
	// "exec sleep N" (never a bare "sleep N" line) is load-bearing: it replaces
	// the shell's own image with sleep, so the CommandContext kill reaches the
	// sleeping process instead of orphaning a grandchild holding the pipe.
	if err := os.WriteFile(filepath.Join(shimDir, "tmux"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now()
	resp := d.hostArmSpawn(validArmRequest())
	elapsed := time.Since(start)

	if resp != (nack(ReasonArmResolutionTimedOut)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmResolutionTimedOut)
	}
	if r, s := calls.resolve.Load(), calls.start.Load(); r != 0 || s != 0 {
		t.Errorf("resolve calls = %d, start calls = %d, want 0 and 0", r, s)
	}
	if elapsed >= 9*time.Second {
		t.Fatalf("hostArmSpawn took %v, want it bounded by armSpawnBudget (%v), not the full 10s sleep", elapsed, armSpawnBudget)
	}
}

// A fake `docker` on PATH sleeps well past armSpawnBudget when the real
// hostrepo.ResolveContainer inspects the bound container.
func TestHostArmSpawn_HostRepoResolutionRealDeadlineExceeded_NacksResolutionTimedOut(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), nil, okStart())
	armResolveContainerRepo = hostrepo.ResolveContainer // the real resolver

	shimDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(shimDir, "docker"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now()
	resp := d.hostArmSpawn(validArmRequest())
	elapsed := time.Since(start)

	if resp != (nack(ReasonArmResolutionTimedOut)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmResolutionTimedOut)
	}
	if got := calls.start.Load(); got != 0 {
		t.Errorf("armStartBabysit calls = %d, want 0", got)
	}
	if elapsed >= 9*time.Second {
		t.Fatalf("hostArmSpawn took %v, want it bounded by armSpawnBudget (%v), not the full 10s sleep", elapsed, armSpawnBudget)
	}
}

// -- #1431 (P29) + #1135: the real pane-identity read ------------------------
//
// These drive handleArmRequest -> hostArmSpawn with the REAL pane reader
// (defaultArmPaneIdentity) over a fake `tmux` that answers per `-S <socket>`
// and per pane, so what reaches tmux, how its 4-field answer parses, and the
// spawned supervisor's argv are what is asserted.

// armWorld is a daemon wired to the real pane reader, with the repo and
// process-start seams faked and a trusted tmux socket directory.
type armWorld struct {
	d         *Daemon
	socketDir string // the trusted directory handleArmRequest checks sockets against
	tmuxLog   string
	calls     *armSeamCalls
}

const armWorldRepoDir = "/resolved/host/repo"

// The panes the armWorld fake tmux answers specially.
const (
	armWorldGonePane      = "%90" // empty output: tmux's answer for a pane that does not exist
	armWorldUntaggedPane  = "%91" // a session, no launch options: a host pane
	armWorldThreeFields   = "%92"
	armWorldFiveFields    = "%93"
	armWorldEmptySession  = "%94" // four empty fields
	armWorldUntaggedReply = "untagged-session\t\t\t\n"
)

// newArmWorld installs a fake tmux that logs every call (argv, one line per
// call) and answers `display-message` with a 4-field pane identity: by pane for
// the armWorld* panes, otherwise by socket -- session-a/claude-cenci-a on
// <trusted>/a, session-b/claude-cenci-b on <trusted>/b, ambient-session/
// claude-cenci-ambient when no -S leads -- every one tagged with the request's
// launch ID under docker. The log path is baked into the script: a socket
// call's child env is only PATH/HOME/TERM/LANG.
func newArmWorld(t *testing.T) *armWorld {
	t.Helper()
	d := newArmSpawnTestDaemon()
	d.armSpawn = d.hostArmSpawn
	w := &armWorld{d: d, socketDir: trustedSocketDir(t, d)}
	// A start that confirms and starts nothing: with no process there is no reaper
	// goroutine left to write the record after the test has returned.
	w.calls = installArmSeams(t, nil, fixedRepoDir(armWorldRepoDir), okStart())
	armPaneIdentity = defaultArmPaneIdentity // the real reader; installArmSeams' cleanup restores the seam

	shimDir := t.TempDir()
	w.tmuxLog = filepath.Join(t.TempDir(), "tmux.log")
	id := armTestLaunchID
	script := "#!/bin/sh\n" +
		`printf '%s\n' "$*" >> '` + w.tmuxLog + "'\n" +
		"sock=\n" +
		`if [ "$1" = -S ]; then sock=$2; shift 2; fi` + "\n" +
		`case "$3" in` + "\n" +
		"  " + armWorldGonePane + ") exit 0 ;;\n" +
		"  " + armWorldUntaggedPane + `) printf 'untagged-session\t\t\t\n'; exit 0 ;;` + "\n" +
		"  " + armWorldThreeFields + `) printf 's\t` + id + `\tclaude-cenci-a\n'; exit 0 ;;` + "\n" +
		"  " + armWorldFiveFields + `) printf 's\t` + id + `\tclaude-cenci-a\tdocker\textra\n'; exit 0 ;;` + "\n" +
		"  " + armWorldEmptySession + `) printf '\t\t\t\n'; exit 0 ;;` + "\n" +
		"esac\n" +
		`case "$sock" in` + "\n" +
		`  */a) printf 'session-a\t` + id + `\tclaude-cenci-a\tdocker\n' ;;` + "\n" +
		`  */b) printf 'session-b\t` + id + `\tclaude-cenci-b\tdocker\n' ;;` + "\n" +
		`  *) printf 'ambient-session\t` + id + `\tclaude-cenci-ambient\tdocker\n' ;;` + "\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(shimDir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return w
}

func (w *armWorld) socket(name string) string { return filepath.Join(w.socketDir, name) }

// arm sends a valid request for pane on socket through handleArmRequest.
func (w *armWorld) arm(pane, socket string) ipc.ArmResponse {
	return w.armPR(pane, socket, validArmRequest().PR)
}

// armPR is arm for another PR: an arm of a PR whose supervisor already confirmed
// is a duplicate (#1786) and spawns nothing.
func (w *armWorld) armPR(pane, socket, pr string) ipc.ArmResponse {
	req := validArmRequest()
	req.TmuxPane, req.TmuxSocket, req.PR = pane, socket, pr
	return w.d.handleArmRequest(req)
}

// tmuxCalls returns the logged tmux argv lines (a missing log is no calls).
func (w *armWorld) tmuxCalls(t *testing.T) []string {
	t.Helper()
	return readCallLog(t, w.tmuxLog)
}

// supervisorArgs returns the argv of the supervisor the last ack spawned.
func (w *armWorld) supervisorArgs(t *testing.T) []string {
	t.Helper()
	cmd := w.calls.capturedCmd()
	if cmd == nil {
		t.Fatal("no supervisor was spawned")
	}
	return cmd.Args
}

// paneReadArgv is the logged argv of one pane-identity read of pane.
func paneReadArgv(pane string) string {
	return "display-message -t " + pane + " -p " + armPaneIdentityFormat
}

// The same pane id exists on two servers. Each request's pane is read on its
// own socket in one 4-field call, the repo is resolved from that server's
// pane's container, and the supervisor is told which server its session lives
// on.
func TestArmRequest_PaneResolvesOnTheRequestsOwnSocket(t *testing.T) {
	w := newArmWorld(t)
	captureLog(t)

	for i, tc := range []struct{ name, wantSession string }{{"a", "session-a"}, {"b", "session-b"}} {
		sock := w.socket(tc.name)
		if resp := w.armPR("%5", sock, strconv.Itoa(42+i)); !resp.OK {
			t.Fatalf("arm on %s: nack %q, want an ack", sock, resp.Reason)
		}
		args := w.supervisorArgs(t)
		assertArgAfter(t, args, "--session", tc.wantSession)
		if n := len(args); n < 2 || args[n-2] != "--tmux-socket" || args[n-1] != sock {
			t.Errorf("supervisor argv = %q, want it to end with --tmux-socket %s", args, sock)
		}
	}
	wantCalls := []string{
		"-S " + w.socket("a") + " " + paneReadArgv("%5"),
		"-S " + w.socket("b") + " " + paneReadArgv("%5"),
	}
	if got := w.tmuxCalls(t); !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("tmux calls = %q, want %q", got, wantCalls)
	}
	wantResolves := []armResolveCall{{"docker", "claude-cenci-a", "o/r"}, {"docker", "claude-cenci-b", "o/r"}}
	if got := w.calls.recordedResolves(); !reflect.DeepEqual(got, wantResolves) {
		t.Errorf("resolves = %+v, want %+v", got, wantResolves)
	}
}

// A socket that fails the shape or trusted-directory check is dropped to the
// ambient default (never a nack): no -S reaches tmux, the supervisor gets no
// --tmux-socket, the rejection is logged only under Verbose, and a malformed value
// is never echoed into that log.
func TestArmRequest_UntrustedSocketSendsNoDashS(t *testing.T) {
	loose := t.TempDir() // 0755: not the trusted directory
	for _, tc := range []struct {
		name   string
		socket func(w *armWorld) string
	}{
		{"outside the trusted directory", func(w *armWorld) string { return filepath.Join(loose, "a") }},
		{"nested below the trusted directory", func(w *armWorld) string { return w.socket("sub/a") }},
		{"relative path", func(w *armWorld) string { return "relative/a" }},
		{"unprintable character", func(w *armWorld) string { return w.socket("evil\x1b[31mred") }},
		{"tab", func(w *armWorld) string { return w.socket("a\tb") }},
	} {
		for _, verbose := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/verbose=%v", tc.name, verbose), func(t *testing.T) {
				w := newArmWorld(t)
				w.d.cfg.Verbose = verbose
				buf := captureLog(t)

				resp := w.arm("%5", tc.socket(w))

				if !resp.OK {
					t.Fatalf("nack %q: a rejected socket falls back to the default server, it is not a nack", resp.Reason)
				}
				calls := w.tmuxCalls(t)
				if len(calls) != 1 || strings.HasPrefix(calls[0], "-S") {
					t.Errorf("tmux calls = %q, want exactly one with no -S", calls)
				}
				args := w.supervisorArgs(t)
				if slices.Contains(args, "--tmux-socket") {
					t.Errorf("supervisor argv = %q, want no --tmux-socket for a rejected socket", args)
				}
				assertArgAfter(t, args, "--session", "ambient-session")
				out := buf.String()
				if verbose && !strings.Contains(out, "socket") {
					t.Errorf("verbose log = %q, want a line naming the rejected socket", out)
				}
				// Without Verbose only the arm's own always-on outcome line (#1786)
				// is written; the socket rejection stays verbose-only.
				if !verbose {
					for _, line := range logLines(buf) {
						if !strings.Contains(line, "forwarded arm outcome=") {
							t.Errorf("log line %q without Verbose, want only the forwarded-arm outcome line", line)
						}
					}
				}
				if strings.Contains(out, "evil") || strings.Contains(out, "\x1b") || strings.Contains(out, "\t") {
					t.Errorf("log = %q echoes a malformed socket value", out)
				}
			})
		}
	}
}

// An empty socket keeps today's exact supervisor argv -- no --tmux-socket --
// and a bare tmux call.
func TestArmRequest_EmptySocketKeepsTodaysArgv(t *testing.T) {
	w := newArmWorld(t)
	captureLog(t)
	req := validArmRequest()

	if resp := w.d.handleArmRequest(req); !resp.OK {
		t.Fatalf("nack %q, want an ack", resp.Reason)
	}

	want := []string{fakeSelfExe, "babysit", req.PR, "--agent", req.Agent, "--interval", req.Interval.String(), "--backend", "tmux", "--session", "ambient-session", "--dir", armWorldRepoDir}
	if got := w.supervisorArgs(t); !slices.Equal(got, want) {
		t.Errorf("supervisor argv = %q, want %q", got, want)
	}
	if got, want := w.tmuxCalls(t), []string{paneReadArgv("%3")}; !slices.Equal(got, want) {
		t.Errorf("tmux calls = %q, want %q", got, want)
	}
}

// The real reader's answer shapes, on both the ambient server and a request
// socket: a gone pane (empty output) or a four-empty-field answer is
// ReasonArmPaneUnresolvable; an untagged pane, a 3-field and a 5-field answer
// are ReasonArmLaunchUnverified. None reaches the bound-container resolution.
func TestArmRequest_RealPaneReadShapes(t *testing.T) {
	for _, tc := range []struct {
		name, pane, want string
	}{
		{"gone pane", armWorldGonePane, ReasonArmPaneUnresolvable},
		{"empty session", armWorldEmptySession, ReasonArmPaneUnresolvable},
		{"untagged pane", armWorldUntaggedPane, ReasonArmLaunchUnverified},
		{"three fields", armWorldThreeFields, ReasonArmLaunchUnverified},
		{"five fields", armWorldFiveFields, ReasonArmLaunchUnverified},
	} {
		for _, onSocket := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/socket=%v", tc.name, onSocket), func(t *testing.T) {
				w := newArmWorld(t)
				captureLog(t)
				sock := ""
				if onSocket {
					sock = w.socket("a")
				}

				resp := w.arm(tc.pane, sock)

				if resp != (nack(tc.want)) {
					t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, tc.want)
				}
				if r, s := w.calls.resolve.Load(), w.calls.start.Load(); r != 0 || s != 0 {
					t.Errorf("resolve calls = %d, start calls = %d, want 0 and 0", r, s)
				}
			})
		}
	}
}

// The reader keeps empty trailing fields: an untagged pane's answer
// ("session\t\t\t\n") parses as a session with no launch options rather than as
// a malformed read, on both the ambient server and a socket -- which is only
// possible when the tmux stdout is not whitespace-trimmed.
func TestDefaultArmPaneIdentity_UntaggedPaneKeepsEmptyTrailingFields(t *testing.T) {
	w := newArmWorld(t)
	for _, sock := range []string{"", w.socket("a")} {
		got, err := defaultArmPaneIdentity(context.Background(), sock, armWorldUntaggedPane)
		if err != nil {
			t.Fatalf("socket %q: err = %v, want the untagged pane read without error (%q)", sock, err, armWorldUntaggedReply)
		}
		if want := (armPaneInfo{session: "untagged-session"}); got != want {
			t.Errorf("socket %q: pane = %+v, want %+v", sock, got, want)
		}
	}
	got, err := defaultArmPaneIdentity(context.Background(), "", "%5")
	if err != nil {
		t.Fatal(err)
	}
	if want := (armPaneInfo{session: "ambient-session", launchID: armTestLaunchID, container: "claude-cenci-ambient", runtime: "docker"}); got != want {
		t.Errorf("tagged pane = %+v, want %+v", got, want)
	}
}

// The socket-carrying pane read stays bounded by armSpawnBudget: a tmux that
// never answers on the request's socket is a resolution timeout, classified like
// the bare call (the real subprocess is killed, not just a fabricated error).
func TestArmRequest_SocketResolutionRealDeadlineNacksResolutionTimedOut(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.armSpawn = d.hostArmSpawn
	sockDir := trustedSocketDir(t, d)
	calls := installArmSeams(t, nil, fixedRepoDir("/repo"), okStart())
	armPaneIdentity = defaultArmPaneIdentity
	shimDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(shimDir, "tmux"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	req := validArmRequest()
	req.TmuxSocket = filepath.Join(sockDir, "a")

	start := time.Now()
	resp := d.handleArmRequest(req)
	elapsed := time.Since(start)

	if resp != (nack(ReasonArmResolutionTimedOut)) {
		t.Errorf("resp = %+v, want {OK:false Reason:%q}", resp, ReasonArmResolutionTimedOut)
	}
	if r, s := calls.resolve.Load(), calls.start.Load(); r != 0 || s != 0 {
		t.Errorf("resolve calls = %d, start calls = %d, want 0 and 0", r, s)
	}
	if elapsed >= 9*time.Second {
		t.Errorf("handleArmRequest took %v, want it bounded by armSpawnBudget (%v)", elapsed, armSpawnBudget)
	}
}

// -- #1095 review fix: reapArmSpawn's non-zero-exit logging path -----------

// TestReapArmSpawn_LogsUnderVerbose covers reapArmSpawn directly: a real
// short-lived failing child's non-zero exit must log under cfg.Verbose and
// stay silent when it's off -- reapArmSpawn is the only place a spawned
// supervisor's own failure (as opposed to a rejected arm request) ever becomes
// visible.
func TestReapArmSpawn_LogsUnderVerbose(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			d.cfg.Verbose = verbose

			// A record the reaper has nothing to refuse (it is already refused), so
			// the only output is the verbose non-zero-exit line.
			isolateArmEnv(t)
			arm, err := babysit.RequestForwarded("o/r", "42", armTestLaunchID)
			if err != nil {
				t.Fatal(err)
			}
			if err := babysit.RefuseForwarded(arm, ReasonArmSpawnFailed); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("sh", "-c", "exit 1")
			if err := cmd.Start(); err != nil {
				t.Fatalf("starting real failing child: %v", err)
			}

			buf := captureLog(t)
			exited := make(chan struct{})
			d.reapArmSpawn(cmd, arm, exited)
			select {
			case <-exited:
			default:
				t.Error("exited is still open after reapArmSpawn returned, want it closed once the child was reaped")
			}

			switch {
			case verbose && buf.Len() == 0:
				t.Error("log output with cfg.Verbose=true: empty, want the spawned child's non-zero exit logged")
			case !verbose && buf.Len() != 0:
				t.Errorf("log output with cfg.Verbose=false: %q, want no output", buf.String())
			}
		})
	}
}

// -- #1786: the forwarded acknowledgement ----------------------------------------
//
// hostArmSpawn writes the requested supervision record before it starts anything,
// waits for the spawned supervisor to confirm inside armSpawnBudget and answers
// confirmed, duplicate, pending or refused with the record's generation. Every
// test here drives the real record (a real XDG_STATE_HOME under t.TempDir()) and
// plays the detached supervisor through the babysit test hooks.

// armClientDeadline is ipc's armResponseDeadline (unexported there): the time a
// sandbox client waits for the reply before it concludes "unknown".
const armClientDeadline = 5 * time.Second

func fingerprintOf(launchID string) string {
	sum := sha256.Sum256([]byte(launchID))
	return "launch:" + hex.EncodeToString(sum[:])
}

// lookupSleep is the real `sleep` that stands in for a supervisor that is hung
// (a hung `gh pr view` in the arming child): a process that never confirms.
func lookupSleep(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("needs a `sleep` binary to stand in for a hung supervisor process")
	}
	return path
}

// hangingChildren starts a real `sleep 60` in place of each spawned supervisor.
// Its cleanup kills the children and waits for each record to read refused, so the
// reaper has finished writing before t.TempDir() is removed.
type hangingChildren struct {
	sleepPath string
	repo      string

	mu   sync.Mutex
	cmds []*exec.Cmd
	prs  []string
}

func newHangingChildren(t *testing.T, repo string) *hangingChildren {
	t.Helper()
	return &hangingChildren{sleepPath: lookupSleep(t), repo: repo}
}

// reapOnCleanup registers the kill-and-wait cleanup. It must run after
// installArmSeams (which isolates XDG_STATE_HOME): cleanups run last-in first, so
// the records are still readable from the isolated state directory when it runs.
func (h *hangingChildren) reapOnCleanup(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { h.killAll(t) })
}

func (h *hangingChildren) start(cmd *exec.Cmd) error {
	pr := cmd.Args[2]
	cmd.Path, cmd.Args, cmd.Dir = h.sleepPath, []string{"sleep", "60"}, ""
	if err := cmd.Start(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cmds, h.prs = append(h.cmds, cmd), append(h.prs, pr)
	return nil
}

func (h *hangingChildren) killAll(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	cmds, prs := slices.Clone(h.cmds), slices.Clone(h.prs)
	h.mu.Unlock()
	for i, cmd := range cmds {
		_ = cmd.Process.Kill()
		awaitRecordState(t, h.repo, prs[i], "refused", 5*time.Second)
	}
}

// awaitRecordState polls the record of (repo, pr) until it reads state, and fails
// after limit. It returns the record.
func awaitRecordState(t *testing.T, repo, pr, state string, limit time.Duration) armRecord {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		raw, err := os.ReadFile(babysit.SupervisionRecordPathForTest(repo, pr))
		if err == nil {
			if rec := decodeArmRecord(t, raw); rec.State == state {
				return rec
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the record of %s#%s did not reach %q within %v (last read: %q, err %v)", repo, pr, state, limit, raw, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// serveArmDaemon serves d's arm and status handlers on a real event socket (a short
// CENCI_SOCKET_DIR) and returns the socket path and the receiver's hook events.
func serveArmDaemon(t *testing.T, d *Daemon) (socket string, events <-chan ipc.HookEvent) {
	t.Helper()
	shortSocketDir(t)
	socket = ipc.DefaultEventSocketPath()
	recv, err := ipc.NewEventReceiver(socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = recv.Close() })
	recv.SetArmHandler(d.handleArmRequest)
	recv.SetBabysitStatusHandler(d.handleBabysitStatus)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go recv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)
	return socket, recv.Events()
}

// #1601: an old client's raw line, with no launch_id key at all, is refused with
// the missing-identity reason before any pane read, container lookup, record or
// process, and the same PR can still be armed by a bound request afterwards.
func TestForwardedArm_OldClientLineRefusedThenBoundArmConfirms(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.armSpawn = d.hostArmSpawn
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	socket, _ := serveArmDaemon(t, d)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	line := `{"kind":"babysit-arm","pr":"42","repo":"o/r","agent":"claude","interval":900000000000,"tmux_pane":"%3"}` + "\n"
	if _, err := conn.Write([]byte(line)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read to EOF: %v (read %q)", err, raw)
	}
	if strings.Count(string(raw), "\n") != 1 || !strings.HasSuffix(string(raw), "\n") {
		t.Fatalf("reply = %q, want exactly one line", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("reply %q is not one JSON object: %v", raw, err)
	}
	want := map[string]any{
		"ok":      false,
		"outcome": ipc.ArmOutcomeRefused,
		"reason":  ReasonArmLaunchIdentityMissing,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reply = %v, want exactly %v", got, want)
	}

	if p, r, s := calls.pane.Load(), calls.resolve.Load(), calls.start.Load(); p != 0 || r != 0 || s != 0 {
		t.Errorf("pane reads = %d, resolves = %d, starts = %d, want 0, 0 and 0", p, r, s)
	}
	record := babysit.SupervisionRecordPathForTest("o/r", "42")
	if record == "" {
		t.Fatal("no supervision record path, so its absence cannot be checked")
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the supervision record = %v, want it not to exist", err)
	}

	resp, err := ipc.SendArmRequest(socket, validArmRequest())
	if err != nil {
		t.Fatalf("SendArmRequest: %v", err)
	}
	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Errorf("bound arm resp = %+v, want %+v", resp, want)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want exactly 1", got)
	}
}

// P8: the requested record exists, at generation 1 with the launch's fingerprint
// as origin, when the supervisor is started; a supervisor that confirms is answered
// confirmed with that generation, and the record ends confirmed.
func TestForwardedArm_WritesRequestedRecordBeforeStartAndAnswersConfirmed(t *testing.T) {
	d := newArmSpawnTestDaemon()
	var atStart armRecord
	start := func(cmd *exec.Cmd) error {
		atStart = armRecordOf(t, "o/r", "42")
		return confirmAnd(nil)(cmd)
	}
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)

	resp := d.hostArmSpawn(validArmRequest())

	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	if got := calls.start.Load(); got != 1 {
		t.Fatalf("armStartBabysit calls = %d, want 1", got)
	}
	if atStart.State != "requested" || atStart.Generation != 1 || atStart.Origin != fingerprintOf(armTestLaunchID) {
		t.Errorf("the record when the supervisor was started = %+v, want requested, generation 1, origin %q", atStart, fingerprintOf(armTestLaunchID))
	}
	if end := armRecordOf(t, "o/r", "42"); end.State != "confirmed" || end.Generation != 1 {
		t.Errorf("the record after the reply = %+v, want confirmed at generation 1", end)
	}
}

// P8: a supervisor that never confirms is answered pending with the generation
// inside the client's 5s response deadline, through the real receiver and the real
// client, at the real armSpawnBudget wait. This is the one real-time test (~4s).
func TestForwardedArm_UnconfirmedChildAnsweredPendingWithinResponseDeadline(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.armSpawn = d.hostArmSpawn
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), silentStart())
	armConfirmWait = armSpawnBudget // the production wait, not the shortened test one
	socket, _ := serveArmDaemon(t, d)

	began := time.Now()
	resp, err := ipc.SendArmRequest(socket, validArmRequest())
	elapsed := time.Since(began)

	if err != nil {
		t.Fatalf("SendArmRequest: %v (elapsed %v), want a reply inside the client's %v deadline", err, elapsed, armClientDeadline)
	}
	if want := (ipc.ArmResponse{OK: false, Reason: ReasonArmUnconfirmed, Outcome: ipc.ArmOutcomePending, Generation: 1}); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	if elapsed >= armClientDeadline {
		t.Errorf("the reply took %v, want it inside %v", elapsed, armClientDeadline)
	}
	if elapsed < armSpawnBudget-500*time.Millisecond {
		t.Errorf("the reply took only %v, want the wait to use the armSpawnBudget (%v)", elapsed, armSpawnBudget)
	}
	if rec := armRecordOf(t, "o/r", "42"); rec.State != "requested" {
		t.Errorf("the record after a pending reply = %q, want it left requested (the daemon never marks it)", rec.State)
	}
}

// P9: a spawned process that exits before confirming is answered refused, never
// confirmed, and the record is refused for `cenci babysit status`.
func TestForwardedArm_ChildExitBeforeConfirmIsRefused(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), realStart(t)) // a `true` child
	armConfirmWait = armSpawnBudget                                                 // the production wait: the refusal must not wait for it

	began := time.Now()
	resp := d.hostArmSpawn(validArmRequest())

	if want := nackGen(ReasonArmNotAdopted, 1); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	// A bound with real margin under load or -race, yet a second under the 4s wait
	// the refusal would take if it came from the wait's end, not the child's exit.
	if elapsed := time.Since(began); elapsed >= 3*time.Second {
		t.Errorf("the refusal took %v, want it as soon as the child exited, not at the end of the %v wait", elapsed, armSpawnBudget)
	}
	if rec := armRecordOf(t, "o/r", "42"); rec.State != "refused" || rec.Reason != ReasonArmNotAdopted {
		t.Errorf("record = %+v, want refused with %q", rec, ReasonArmNotAdopted)
	}
}

// P9: an exit observed after the pending reply leaves the record refused, and
// `cenci babysit status` reports it so, never as confirmed.
func TestForwardedArm_ChildExitAfterPendingReplyLeavesRecordRefused(t *testing.T) {
	d := newArmSpawnTestDaemon()
	children := newHangingChildren(t, "o/r")
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), children.start)
	children.reapOnCleanup(t)

	resp := d.hostArmSpawn(validArmRequest())

	if want := (ipc.ArmResponse{OK: false, Reason: ReasonArmUnconfirmed, Outcome: ipc.ArmOutcomePending, Generation: 1}); resp != want {
		t.Fatalf("resp = %+v, want %+v", resp, want)
	}
	st, err := babysit.StatusRepo("o/r", "42", "")
	if err != nil || st.Supervision == nil || st.Supervision.State != "requested" {
		t.Fatalf("status while the child lives = %+v (err %v), want supervision requested", st, err)
	}

	if err := calls.capturedCmd().Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitRecordState(t, "o/r", "42", "refused", 5*time.Second)

	st, err = babysit.StatusRepo("o/r", "42", "")
	if err != nil || st.Supervision == nil {
		t.Fatalf("status after the exit = %+v (err %v), want a supervision key", st, err)
	}
	if got := *st.Supervision; got != (ipc.BabysitSupervision{State: "refused", Generation: 1, Reason: ReasonArmNotAdopted}) {
		t.Errorf("supervision after the exit = %+v, want refused at generation 1 with %q", got, ReasonArmNotAdopted)
	}
}

// Constraint 5: the time from a spawned child's exit to a refused record is the
// reaper's own, not a wait for a budget or a grace window.
func TestForwardedArm_RecoveryTimeFromChildExitToRefusedRecord(t *testing.T) {
	d := newArmSpawnTestDaemon()
	children := newHangingChildren(t, "o/r")
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), children.start)
	children.reapOnCleanup(t)
	if resp := d.hostArmSpawn(validArmRequest()); resp.Outcome != ipc.ArmOutcomePending {
		t.Fatalf("resp = %+v, want pending", resp)
	}

	killed := time.Now()
	if err := calls.capturedCmd().Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitRecordState(t, "o/r", "42", "refused", 5*time.Second)
	recovery := time.Since(killed)

	t.Logf("recovery time from the child's exit to a refused record: %v", recovery)
	// Generous for a loaded or -race run; the contrast is the 4s armSpawnBudget and the
	// arming grace a refusal that waited for either would take.
	if recovery >= 3*time.Second {
		t.Errorf("recovery took %v, want under 3s", recovery)
	}
}

// P12: while one forwarded arm waits for a hung supervisor, another arm, a status
// request and a hook event on the same socket are all answered inside their
// deadlines: the wait holds one connection goroutine, never d.loop or the socket.
func TestForwardedArm_OtherRequestsAnsweredWhileOneArmWaits(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.armSpawn = d.hostArmSpawn
	d.babysitStatus = hostBabysitStatus
	children := newHangingChildren(t, "o/r")
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), children.start)
	children.reapOnCleanup(t)
	const wait = 2 * time.Second
	armConfirmWait = wait
	socket, events := serveArmDaemon(t, d)

	type result struct {
		resp    ipc.ArmResponse
		err     error
		elapsed time.Duration
	}
	first := make(chan result, 1)
	go func() {
		began := time.Now()
		resp, err := ipc.SendArmRequest(socket, armReqFor("o/r", 42))
		first <- result{resp, err, time.Since(began)}
	}()
	for deadline := time.Now().Add(time.Second); calls.start.Load() < 1; {
		if time.Now().After(deadline) {
			t.Fatal("the first arm never started its supervisor")
		}
		time.Sleep(5 * time.Millisecond)
	}

	began := time.Now()
	status, err := ipc.SendBabysitStatus(socket, ipc.BabysitStatusRequest(paneRequest("42", "o/r")))
	if err != nil || !status.OK || status.Status == nil || status.Status.Supervision == nil || status.Status.Supervision.State != "requested" {
		t.Fatalf("status during the wait = %+v (err %v), want an ack reporting the requested record", status, err)
	}
	if elapsed := time.Since(began); elapsed >= wait/2 {
		t.Errorf("the status request took %v while an arm waited %v, want it answered at once", elapsed, wait)
	}

	if err := ipc.SendEvent(socket, ipc.HookEvent{EventType: "Stop", SessionID: "sess-p12", TmuxPane: "%5"}); err != nil {
		t.Fatalf("SendEvent during the wait: %v", err)
	}
	select {
	case ev := <-events:
		if ev.SessionID != "sess-p12" {
			t.Errorf("hook event = %+v, want the one just sent", ev)
		}
	case <-time.After(wait / 2):
		t.Error("the hook event was not delivered while an arm waited")
	}

	other, err := ipc.SendArmRequest(socket, armReqFor("o/r", 43))
	if err != nil || other.Outcome != ipc.ArmOutcomePending {
		t.Errorf("second arm during the wait = %+v (err %v), want pending inside its own deadline", other, err)
	}

	got := <-first
	if got.err != nil || got.resp.Outcome != ipc.ArmOutcomePending || got.resp.Generation != 1 {
		t.Errorf("first arm = %+v (err %v), want pending at generation 1", got.resp, got.err)
	}
	if got.elapsed >= armClientDeadline {
		t.Errorf("first arm took %v, want it inside %v", got.elapsed, armClientDeadline)
	}
}

// P23: a confirmation that arrives after the pending reply moves the record to
// confirmed for its generation, and one that carries an older generation is ignored.
func TestForwardedArm_LateConfirmationAfterPendingIsConfirmedAndOlderGenerationIgnored(t *testing.T) {
	d := newArmSpawnTestDaemon()
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), silentStart())

	if resp := d.hostArmSpawn(validArmRequest()); resp.Outcome != ipc.ArmOutcomePending || resp.Generation != 1 {
		t.Fatalf("first arm = %+v, want pending at generation 1", resp)
	}
	if err := babysit.StopSupervisionForTest("o/r", "42", 1); err != nil {
		t.Fatalf("stopping generation 1: %v", err)
	}
	if resp := d.hostArmSpawn(validArmRequest()); resp.Outcome != ipc.ArmOutcomePending || resp.Generation != 2 {
		t.Fatalf("re-arm of the stopped PR = %+v, want pending at generation 2", resp)
	}

	if err := babysit.ConfirmSupervisionForTest("o/r", "42", 1); err == nil {
		t.Error("a confirmation of generation 1 was accepted while generation 2 is the record, want it ignored")
	}
	if rec := armRecordOf(t, "o/r", "42"); rec.State != "requested" || rec.Generation != 2 {
		t.Fatalf("record after the stale confirmation = %+v, want generation 2 still requested", rec)
	}

	if err := babysit.ConfirmSupervisionForTest("o/r", "42", 2); err != nil {
		t.Fatalf("the late confirmation of generation 2: %v", err)
	}
	if rec := armRecordOf(t, "o/r", "42"); rec.State != "confirmed" || rec.Generation != 2 {
		t.Errorf("record after the late confirmation = %+v, want confirmed at generation 2", rec)
	}
}

// P24: a second delivery of the same arm while the first is pending spawns no
// second child and is answered pending (in flight) with the same generation; once
// the supervisor confirmed, a further delivery is a duplicate and spawns nothing.
func TestForwardedArm_DuplicateDeliveryWhilePendingSpawnsNoSecondChild(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), silentStart())

	first := d.hostArmSpawn(validArmRequest())
	second := d.hostArmSpawn(validArmRequest())

	if first.Outcome != ipc.ArmOutcomePending || first.Generation != 1 {
		t.Fatalf("first delivery = %+v, want pending at generation 1", first)
	}
	if want := (ipc.ArmResponse{OK: false, Reason: ReasonArmInFlight, Outcome: ipc.ArmOutcomePending, Generation: 1}); second != want {
		t.Errorf("second delivery = %+v, want %+v", second, want)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want 1: the second delivery spawns nothing", got)
	}

	if err := babysit.ConfirmSupervisionForTest("o/r", "42", 1); err != nil {
		t.Fatal(err)
	}
	third := d.hostArmSpawn(validArmRequest())
	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeDuplicate, Generation: 1}); third != want {
		t.Errorf("delivery after the confirmation = %+v, want %+v", third, want)
	}
	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d after the duplicate, want still 1", got)
	}
}

// P25: two simultaneous arms of one repo and PR spawn exactly one child; the other
// is answered duplicate or pending, never confirmed by a second spawn.
func TestForwardedArm_SimultaneousArmsSpawnExactlyOneChild(t *testing.T) {
	d := newArmSpawnTestDaemon()
	slowConfirm := func(cmd *exec.Cmd) error {
		time.Sleep(100 * time.Millisecond) // the other arm meets the record in flight
		return confirmAnd(nil)(cmd)
	}
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), slowConfirm)
	armConfirmWait = 2 * time.Second

	gate := make(chan struct{})
	var wg sync.WaitGroup
	resps := make([]ipc.ArmResponse, 2)
	for i := range resps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			resps[i] = d.hostArmSpawn(validArmRequest())
		}()
	}
	close(gate)
	wg.Wait()

	if got := calls.start.Load(); got != 1 {
		t.Fatalf("armStartBabysit calls = %d, want exactly 1 for two simultaneous arms of one PR", got)
	}
	var confirmed int
	for _, resp := range resps {
		switch resp.Outcome {
		case ipc.ArmOutcomeConfirmed:
			confirmed++
		case ipc.ArmOutcomePending, ipc.ArmOutcomeDuplicate:
		default:
			t.Errorf("reply %+v, want confirmed, duplicate or pending", resp)
		}
		if resp.Generation != 1 {
			t.Errorf("reply %+v, want generation 1: both arms share one record", resp)
		}
	}
	if confirmed != 1 {
		t.Errorf("confirmed replies = %d (%+v), want exactly the spawning arm's", confirmed, resps)
	}
}

// P27: a stale lock (a lock file naming a dead pid) with no confirmed record is not
// a duplicate: the arm spawns a child.
func TestForwardedArm_StaleLockWithoutConfirmedRecordSpawnsChild(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())

	gone := exec.Command("sleep", "30")
	if err := gone.Start(); err != nil {
		t.Skipf("no throwaway child to take a dead pid from: %v", err)
	}
	dead := gone.Process.Pid
	_ = gone.Process.Kill()
	_ = gone.Wait()
	stateHome := filepath.Dir(filepath.Dir(calls.stateDir))
	lock := hostStateFile(stateHome, "o/r", "42") + ".lock"
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(dead)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resp := d.hostArmSpawn(validArmRequest())

	if got := calls.start.Load(); got != 1 {
		t.Errorf("armStartBabysit calls = %d, want 1: a stale lock is not a duplicate", got)
	}
	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
}

// Constraint 3: whatever happens to the record while the daemon waits, the reply is
// a refusal with a fixed reason, never confirmed, and the daemon writes nothing to
// the record (the file is byte-identical after the reply).
func TestForwardedArm_MidWaitAnomaliesAreRefusedNeverConfirmed(t *testing.T) {
	const hostText = "/home/dev/.local/state/cenci/secret refused it"
	refusedWith := func(reason string) func(t *testing.T, path string) {
		return func(t *testing.T, path string) {
			t.Helper()
			var rec map[string]any
			if err := json.Unmarshal(armRecordBytes(t, "o/r", "42"), &rec); err != nil {
				t.Fatal(err)
			}
			rec["state"], rec["reason"] = "refused", reason
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	stop := func(t *testing.T, _ string) {
		t.Helper()
		if err := babysit.StopSupervisionForTest("o/r", "42", 1); err != nil {
			t.Fatal(err)
		}
	}
	confirm := func(t *testing.T, _ string) {
		t.Helper()
		if err := confirmRequestedRecords("42"); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name       string
		mutate     func(t *testing.T, path string)
		wantReason string
		wantGen    int64
	}{
		{"corrupted record", func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ReasonArmRecordUnreadable, 1},
		{"newer generation", func(t *testing.T, _ string) {
			t.Helper()
			stop(t, "")
			if _, err := babysit.RequestForwarded("o/r", "42", armTestLaunchID); err != nil {
				t.Fatal(err)
			}
		}, ReasonArmRecordMoved, 1},
		{"record removed", func(t *testing.T, path string) {
			t.Helper()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, ReasonArmRecordMoved, 1},
		{"stopped after confirming", func(t *testing.T, path string) {
			t.Helper()
			confirm(t, path)
			stop(t, path)
		}, ReasonArmSupervisionStopped, 1},
		{"stopped before confirming", stop, ReasonArmSupervisionStopped, 1},
		{"owner no longer running", func(t *testing.T, path string) {
			t.Helper()
			confirm(t, path)
			restore := babysit.SetSupervisionProbeForTest(func(pid int) (string, bool) {
				if pid == os.Getpid() {
					return "", false
				}
				return capacity.ProbeProcess(pid)
			})
			t.Cleanup(restore)
		}, ReasonArmOwnerNotLive, 1},
		{"refused with a known reason", refusedWith(ReasonArmChildExited), ReasonArmChildExited, 1},
		{"refused with text the daemon did not write", refusedWith(hostText), ReasonArmChildExited, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			var afterMutation []byte
			start := func(*exec.Cmd) error {
				path := babysit.SupervisionRecordPathForTest("o/r", "42")
				tc.mutate(t, path)
				afterMutation, _ = os.ReadFile(path)
				return nil
			}
			installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)

			resp := d.hostArmSpawn(validArmRequest())

			if want := nackGen(tc.wantReason, tc.wantGen); resp != want {
				t.Errorf("resp = %+v, want %+v", resp, want)
			}
			if resp.OK || resp.Outcome == ipc.ArmOutcomeConfirmed {
				t.Errorf("resp = %+v: a record anomaly must never be answered confirmed", resp)
			}
			if strings.Contains(resp.Reason, "/") || strings.Contains(resp.Reason, "secret") {
				t.Errorf("reason %q carries host text", resp.Reason)
			}
			after, _ := os.ReadFile(babysit.SupervisionRecordPathForTest("o/r", "42"))
			if !bytes.Equal(after, afterMutation) {
				t.Errorf("the daemon rewrote the record while answering: %q before, %q after", afterMutation, after)
			}
		})
	}
}

// F3 (#1786): a stored refusal text the daemon did not write is never relayed (the
// reply is the exit text), but the one always-on outcome line shows it, so the host
// log keeps the real reason. A text the daemon wrote itself adds nothing to the line.
func TestForwardedArm_OutcomeLineCarriesTheStoredRefusalText(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stored     string
		wantStored string // the quoted text the line must carry; "" means no stored= field
	}{
		{name: "a text of the daemon's own", stored: ReasonArmChildExited},
		{name: "foreign text", stored: "the child said no", wantStored: `"the child said no"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			d.cfg.Verbose = false
			start := func(*exec.Cmd) error {
				var rec map[string]any
				if err := json.Unmarshal(armRecordBytes(t, "o/r", "42"), &rec); err != nil {
					t.Fatal(err)
				}
				rec["state"], rec["reason"] = "refused", tc.stored
				raw, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				return os.WriteFile(babysit.SupervisionRecordPathForTest("o/r", "42"), raw, 0o600)
			}
			installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
			buf := captureLog(t)

			resp := d.hostArmSpawn(validArmRequest())

			want := tc.stored
			if tc.wantStored != "" {
				want = ReasonArmChildExited // the reply never relays a foreign text
			}
			if resp.Reason != want || resp.Outcome != ipc.ArmOutcomeRefused {
				t.Errorf("resp = %+v, want refused with %q", resp, want)
			}
			lines := logLines(buf)
			if len(lines) != 1 {
				t.Fatalf("log lines = %d (%q), want the one outcome line", len(lines), buf.String())
			}
			_, after, found := strings.Cut(lines[0], " stored=")
			switch {
			case tc.wantStored == "" && found:
				t.Errorf("line = %q, want no stored= field for the daemon's own text", lines[0])
			case tc.wantStored != "" && (!found || after != tc.wantStored):
				t.Errorf("line = %q, want it to end with stored=%s", lines[0], tc.wantStored)
			}
		})
	}
}

// armLogText is the last guard on a stored text before it is logged. The record
// decoder already refuses a reason that is over 256 bytes or holds a control
// character, so no record reaches it with either; it is the one unit test here
// because only a direct call can show the guard, which an integration test cannot.
func TestArmLogText_StripsControlCharactersAndCutsOnARuneBoundary(t *testing.T) {
	if got, want := armLogText("line one\nline\x1b[31m two\x00\u0085"), "line oneline[31m two"; got != want {
		t.Errorf("armLogText = %q, want %q", got, want)
	}
	got := armLogText(strings.Repeat("é", 200)) // 400 bytes, two per rune
	if want := strings.Repeat("é", armLogTextMax/2); got != want {
		t.Errorf("armLogText of 400 bytes = %d bytes, want %d bytes cut on a rune boundary", len(got), len(want))
	}
	// One leading byte puts every rune start on an odd offset, so byte 256 is the second
	// byte of a rune and the cut has to back off one byte to 255.
	got = armLogText("x" + strings.Repeat("é", 200))
	if len(got) != armLogTextMax-1 || !utf8.ValidString(got) {
		t.Errorf("armLogText with byte %d inside a rune = %d bytes, valid=%t, want %d valid bytes", armLogTextMax, len(got), utf8.ValidString(got), armLogTextMax-1)
	}
	if got := armLogText(strings.Repeat("é", 100) + "x"); len(got) != 201 {
		t.Errorf("armLogText of a text under the cap = %d bytes, want it unchanged at 201", len(got))
	}
}

// Constraint 5: a forwarded arm whose record is unreadable is refused with no
// process started and the file's bytes untouched.
func TestForwardedArm_UnreadableRecordRefusedWithNoProcessStarted(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	path := babysit.SupervisionRecordPathForTest("o/r", "42")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const garbage = "{not json, and not a record the daemon may rewrite"
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := captureLog(t)

	resp := d.hostArmSpawn(validArmRequest())

	if resp != nack(ReasonArmRecordUnreadable) {
		t.Errorf("resp = %+v, want %+v", resp, nack(ReasonArmRecordUnreadable))
	}
	if got := calls.start.Load(); got != 0 {
		t.Errorf("armStartBabysit calls = %d, want 0: no process for an unreadable record", got)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != garbage {
		t.Errorf("record = %q (err %v), want its bytes unchanged", after, err)
	}
	if lines := logLines(buf); len(lines) != 1 {
		t.Errorf("log lines = %d (%q), want exactly one always-on line for the host fault", len(lines), buf.String())
	}
}

// P39: the launch ID never reaches the spawned child's argv or environment, and the
// record holds only its SHA-256 fingerprint, whatever the daemon's own environment
// carries (the names the child would read as a handoff are stripped too).
func TestForwardedArm_LaunchIDNeverInChildArgvEnvOrRecord(t *testing.T) {
	d := newArmSpawnTestDaemon()
	var args, env []string
	var record []byte
	start := func(cmd *exec.Cmd) error {
		args, env = slices.Clone(cmd.Args), slices.Clone(cmd.Env)
		record = armRecordBytes(t, "o/r", "42")
		return confirmAnd(nil)(cmd)
	}
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
	ambient := map[string]string{
		"CENCI_LAUNCH_ID":          armTestLaunchID,
		"CENCI_RUN_LAUNCH_ID":      armOtherLaunchID,
		"CENCI_BABYSIT_GENERATION": "7",
		"CENCI_BABYSIT_REPO":       "o/other",
		"CENCI_SANDBOX":            "1",
		"CENCI_BABYSIT_SUPERVISOR": "1",
	}
	for k, v := range ambient {
		t.Setenv(k, v)
	}

	if resp := d.hostArmSpawn(validArmRequest()); !resp.OK {
		t.Fatalf("resp = %+v, want an ack", resp)
	}

	for _, e := range env {
		for k := range ambient {
			if strings.HasPrefix(e, k+"=") {
				t.Errorf("the child's environment carries %q, want %s stripped", e, k)
			}
		}
		for _, id := range []string{armTestLaunchID, armOtherLaunchID} {
			if strings.Contains(e, id) {
				t.Errorf("the child's environment carries a launch ID in %q", e)
			}
		}
	}
	for _, a := range args {
		if strings.Contains(a, armTestLaunchID) {
			t.Errorf("the child's argv %q carries the launch ID", args)
		}
	}
	if strings.Contains(string(record), armTestLaunchID) {
		t.Errorf("record %q carries the launch ID", record)
	}
	if rec := decodeArmRecord(t, record); rec.Origin != fingerprintOf(armTestLaunchID) {
		t.Errorf("record origin = %q, want the fingerprint %q only", rec.Origin, fingerprintOf(armTestLaunchID))
	}
}

// The daemon hands its child the generation of the record it wrote (#2023),
// replacing any value it inherited.
func TestHostArmSpawn_MarksTheChildWithTheRecordGeneration(t *testing.T) {
	const marker = "CENCI_BABYSIT_ARM_GENERATION="
	for _, failed := range []int{0, 2} {
		t.Run(fmt.Sprintf("after %d failed spawns", failed), func(t *testing.T) {
			d := newArmSpawnTestDaemon()
			left := failed
			var got []string
			installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), func(cmd *exec.Cmd) error {
				if left > 0 {
					left--
					return errors.New("start failed")
				}
				for _, kv := range cmd.Env {
					if strings.HasPrefix(kv, marker) {
						got = append(got, kv)
					}
				}
				return confirmAnd(nil)(cmd)
			})
			captureLog(t)
			t.Setenv("CENCI_BABYSIT_ARM_GENERATION", "9")

			for range failed + 1 {
				d.hostArmSpawn(validArmRequest())
			}

			if want := []string{marker + strconv.Itoa(failed+1)}; !slices.Equal(got, want) {
				t.Errorf("the child's markers = %q, want %q", got, want)
			}
		})
	}
}

// The daemon hands its child the repository it verified (#2111), for a pane-bound
// and for a paneless arm, as exactly one entry, replacing any value it inherited.
func TestHostArmSpawn_HandsTheChildTheVerifiedRepository(t *testing.T) {
	const name = "CENCI_BABYSIT_ARM_REPO="
	for _, tc := range []struct {
		kind, want string
		arm        func(t *testing.T, start func(*exec.Cmd) error) ipc.ArmResponse
	}{
		{"pane-bound", "o/r", func(t *testing.T, start func(*exec.Cmd) error) ipc.ArmResponse {
			d := newArmSpawnTestDaemon()
			installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
			return d.hostArmSpawn(validArmRequest())
		}},
		{"paneless", "o/a", func(t *testing.T, start func(*exec.Cmd) error) ipc.ArmResponse {
			return newPaneless(t, start).request()
		}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Setenv("CENCI_BABYSIT_ARM_REPO", "o/inherited")
			captureLog(t)
			var got []string
			resp := tc.arm(t, func(cmd *exec.Cmd) error {
				for _, kv := range cmd.Env {
					if strings.HasPrefix(kv, name) {
						got = append(got, kv)
					}
				}
				return confirmAnd(nil)(cmd)
			})

			if !resp.OK {
				t.Fatalf("resp = %+v, want an ack", resp)
			}
			if want := []string{name + tc.want}; !slices.Equal(got, want) {
				t.Errorf("the child's repository entries = %q, want %q", got, want)
			}
		})
	}
}

// The child no longer looks the repository up, so GitHub's spelling is not restored
// there, and a state file and its lock are named by the exact spelling (#2111). A
// (repo, PR) with a live supervisor under another letter case is therefore refused
// before anything is written or started; the recorded spelling is still admitted.
func TestHostArmSpawn_RefusesALivePullRequestSpelledAnotherWay(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), okStart())
	writeLiveStates(t, calls.stateDir, "O/R", 42)
	captureLog(t)

	resp := d.hostArmSpawn(armReqFor("o/r", 42))

	if resp != nack(ReasonArmHostRepoNotFound) {
		t.Errorf("resp = %+v, want %+v", resp, nack(ReasonArmHostRepoNotFound))
	}
	if got := calls.start.Load(); got != 0 {
		t.Errorf("starts = %d, want 0", got)
	}
	if _, err := os.Stat(babysit.SupervisionRecordPathForTest("o/r", "42")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the supervision record = %v, want it not to exist", err)
	}

	if resp := d.hostArmSpawn(armReqFor("O/R", 42)); !resp.OK {
		t.Errorf("the recorded spelling: nack %q, want an ack", resp.Reason)
	}
}

// The same refusal holds while the first spelling is only reserved: its supervisor
// is not visible in the state directory yet (#2111).
func TestHostArmSpawn_RefusesAReservedPullRequestSpelledAnotherWay(t *testing.T) {
	freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), silentStart())
	captureLog(t)

	if resp := d.hostArmSpawn(armReqFor("o/r", 42)); resp.Outcome != ipc.ArmOutcomePending {
		t.Fatalf("first arm = %+v, want pending, so its reservation is held", resp)
	}
	refused := func() {
		t.Helper()
		if resp := d.hostArmSpawn(armReqFor("O/R", 42)); resp != nack(ReasonArmHostRepoNotFound) {
			t.Errorf("another spelling = %+v, want %+v", resp, nack(ReasonArmHostRepoNotFound))
		}
	}
	refused()
	if resp := d.hostArmSpawn(armReqFor("o/r", 42)); resp.Reason != ReasonArmInFlight {
		t.Errorf("the reserved spelling = %+v, want it admitted and answered %q", resp, ReasonArmInFlight)
	}
	refused() // the admitted repeat above must not have dropped the reservation

	if got := calls.start.Load(); got != 1 {
		t.Errorf("starts = %d, want 1", got)
	}
	if _, err := os.Stat(babysit.SupervisionRecordPathForTest("O/R", "42")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the other spelling's record = %v, want it not to exist", err)
	}
}

// Constraint 4: the always-on outcome lines (confirmed, duplicate, pending,
// refused) are written only for requests that took a token, one each, so a
// container that floods the daemon cannot grow the log past the bucket; requests
// the bucket refuses stay verbose-only. Verbose is off and the clock frozen.
func TestForwardedArm_AlwaysOnLinesBoundedByTokenBucket(t *testing.T) {
	freezeArmClock(t)
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	start := func(cmd *exec.Cmd) error {
		if cmd.Args[2] == "4" {
			return nil // never confirms: pending
		}
		return confirmAnd(nil)(cmd)
	}
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
	buf := captureLog(t)

	// confirmed, confirmed, duplicate, pending, pending (the second arm of PR 4
	// meets its unconfirmed record: in flight), then five over the bucket.
	prs := []int{1, 2, 1, 4, 4}
	want := []string{ipc.ArmOutcomeConfirmed, ipc.ArmOutcomeConfirmed, ipc.ArmOutcomeDuplicate, ipc.ArmOutcomePending, ipc.ArmOutcomePending}
	for i, pr := range prs {
		if got := d.hostArmSpawn(armReqFor("o/r", pr)); got.Outcome != want[i] {
			t.Fatalf("request %d (PR %d) = %+v, want outcome %q", i, pr, got, want[i])
		}
	}
	for i := 0; i < armBucketBurst; i++ {
		if got := d.hostArmSpawn(armReqFor("o/r", 10+i)); got.Reason != ReasonArmRateLimited {
			t.Fatalf("over-rate request %d = %+v, want the rate-limited nack", i, got)
		}
	}

	lines := logLines(buf)
	if len(lines) != armBucketBurst {
		t.Fatalf("log lines = %d (%q), want exactly %d: one per admitted request, none for the rate-limited ones", len(lines), buf.String(), armBucketBurst)
	}
	for i, line := range lines {
		for _, must := range []string{`pr="` + strconv.Itoa(prs[i]) + `"`, `repo="o/r"`, "outcome=" + want[i], "generation="} {
			if !strings.Contains(line, must) {
				t.Errorf("line %d = %q, want it to contain %q", i, line, must)
			}
		}
		if strings.Contains(line, armTestLaunchID) || strings.Contains(line, fingerprintOf(armTestLaunchID)) {
			t.Errorf("line %d = %q carries the launch ID or its fingerprint", i, line)
		}
	}
}

// The reaper's one write is the exit refusal, and its always-on line is bounded the
// same way: one line per refusal it wrote, children being spawned only for
// admitted requests. A child that leaves a confirmed record is not refused and
// writes no line.
func TestForwardedArm_ReaperLogsOnlyTheRefusalItWrote(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), realStart(t))
	armConfirmWait = 3 * time.Second
	buf := captureLog(t)

	resp := d.hostArmSpawn(validArmRequest())

	if resp.Reason != ReasonArmNotAdopted {
		t.Fatalf("resp = %+v, want refused as not adopted", resp)
	}
	lines := logLines(buf)
	if len(lines) != 2 {
		t.Fatalf("log lines = %d (%q), want the outcome line plus the reaper's refusal line", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], "refused") || !strings.Contains(lines[1], "refused") {
		t.Errorf("lines = %q, want both to name the refusal", lines)
	}

	// A confirmed record is left alone by the reaper: no refusal, no extra line. The
	// supervisor confirms after the daemon recorded the child it started (#1888), as in
	// production, so the confirmation is made inside the record-child seam, after the
	// real record: confirming in the start fake would make the record refuse the child
	// and log its own line.
	buf.Reset()
	armStartBabysit = func(cmd *exec.Cmd) error {
		calls.start.Add(1)
		return realStart(t)(cmd)
	}
	armRecordChild = func(arm babysit.ForwardedArm, pid int) error {
		if err := babysit.ForwardedSpawned(arm, pid); err != nil {
			return err
		}
		return confirmRequestedRecords(arm.PR)
	}
	resp = d.hostArmSpawn(armReqFor("o/r", 43))
	if resp.Outcome != ipc.ArmOutcomeConfirmed {
		t.Fatalf("resp = %+v, want confirmed", resp)
	}
	// An absence cannot be awaited: give the reaper, which sees the `true` child
	// exit at once, ample time to have refused (it must not) before the check, and
	// to be done with the state directory before the test's cleanup removes it.
	time.Sleep(300 * time.Millisecond)
	if lines := logLines(buf); len(lines) != 1 {
		t.Errorf("log lines = %d (%q), want only the confirmed outcome line", len(lines), buf.String())
	}
}

// F2 (#1786): a refusal the reaper could not write is not silent. The record is
// unreadable when the child exits, so nothing can be refused; the reaper writes one
// always-on line that says so (path-free, the record untouched), still closes the
// channel the wait watches and does not panic.
func TestForwardedArm_ReaperLogsARefusalItCouldNotWrite(t *testing.T) {
	d := newArmSpawnTestDaemon()
	d.cfg.Verbose = false
	isolateArmEnv(t)
	arm, err := babysit.RequestForwarded("o/r", "42", armTestLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	path := babysit.SupervisionRecordPathForTest("o/r", "42")
	const garbage = `{"schema":1,"repo":`
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the child: %v", err)
	}
	buf := captureLog(t)
	exited := make(chan struct{})

	d.reapArmSpawn(cmd, arm, exited)

	select {
	case <-exited:
	default:
		t.Error("exited is still open after reapArmSpawn returned, want it closed whatever the write did")
	}
	lines := logLines(buf)
	if len(lines) != 1 {
		t.Fatalf("log lines = %d (%q), want the one line that says the refusal was not written", len(lines), buf.String())
	}
	for _, must := range []string{"could not refuse", `pr="42"`, `repo="o/r"`, "generation=1", babysit.ErrSupervisionUnreadable.Error()} {
		if !strings.Contains(lines[0], must) {
			t.Errorf("line = %q, want it to contain %q", lines[0], must)
		}
	}
	for _, mustNot := range []string{path, filepath.Dir(path), armTestLaunchID} {
		if strings.Contains(lines[0], mustNot) {
			t.Errorf("line = %q carries %q", lines[0], mustNot)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != garbage {
		t.Errorf("record = %q, want it byte-identical", got)
	}
}

// #1888: adoption is bound to the child the daemon started, so the daemon records
// that child (pid and start time) in the record's child field right after it started
// it and before the supervisor can confirm. The seam wrapper plays the production
// order: the real record, then a look at the record file, then the supervisor's
// confirmation. The child is a real process.
func TestForwardedArm_RecordsTheStartedChildBeforeItConfirms(t *testing.T) {
	d := newArmSpawnTestDaemon()
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), realStart(t))
	var (
		attempts    atomic.Int32
		recordedPID int
		atRecord    armRecord
	)
	armRecordChild = func(arm babysit.ForwardedArm, pid int) error {
		attempts.Add(1)
		recordedPID = pid
		if err := babysit.ForwardedSpawned(arm, pid); err != nil {
			return err
		}
		atRecord = armRecordOf(t, "o/r", "42")
		return confirmRequestedRecords(arm.PR)
	}

	resp := d.hostArmSpawn(validArmRequest())

	if got := attempts.Load(); got != 1 {
		t.Fatalf("armRecordChild calls = %d, want 1 for the one child that was started (reply %+v)", got, resp)
	}
	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	started := calls.capturedCmd()
	if started == nil || started.Process == nil || started.Process.Pid != recordedPID || recordedPID == os.Getpid() {
		t.Fatalf("the seam was given pid %d, want the pid of the process that was started (%+v)", recordedPID, started)
	}
	if atRecord.State != "requested" || atRecord.Generation != 1 || atRecord.Child.PID != recordedPID {
		t.Errorf("record when the child was recorded = %+v, want it still requested with child.pid %d: the supervisor had not confirmed yet", atRecord, recordedPID)
	}
	if runtime.GOOS == "linux" && atRecord.Child.Start == "" {
		t.Errorf("record child = %+v, want the start time /proc reports for the child", atRecord.Child)
	}
	if end := armRecordOf(t, "o/r", "42"); end.State != "confirmed" || end.Child.PID != recordedPID {
		t.Errorf("record after the reply = %+v, want it confirmed with the recorded child kept", end)
	}
	// The reaper sees the `true` child exit at once and leaves the confirmed record
	// alone; give it time to be done with the state directory before cleanup.
	time.Sleep(300 * time.Millisecond)
}

// #1888: when the daemon cannot record the child it fails closed. It writes one
// always-on line (the PR, the repo, the generation and the package's path-free error,
// never a launch ID), does not kill the child, still starts the reaper and waits, and
// never answers confirmed, because nothing can adopt a record that names no child.
// After the child exits the reaper refuses the record as not adopted. The failure is
// the real ForwardedSpawned's own, for an invalid pid.
func TestForwardedArm_ChildRecordFailureIsLoggedAndNeverConfirmed(t *testing.T) {
	failRecord := func(attempts *atomic.Int32, got *error) {
		armRecordChild = func(arm babysit.ForwardedArm, _ int) error {
			attempts.Add(1)
			*got = babysit.ForwardedSpawned(arm, 0)
			return *got
		}
	}
	requireOneFailureLine := func(t *testing.T, lines []string, recordErr error) {
		t.Helper()
		var failure []string
		for _, line := range lines {
			if strings.Contains(line, recordErr.Error()) {
				failure = append(failure, line)
			}
			if strings.Contains(line, armTestLaunchID) || strings.Contains(line, fingerprintOf(armTestLaunchID)) {
				t.Errorf("line %q carries the launch ID or its fingerprint", line)
			}
		}
		if len(failure) != 1 {
			t.Fatalf("lines naming the record failure %q = %d (all lines %q), want exactly 1", recordErr, len(failure), lines)
		}
		for _, must := range []string{`pr="42"`, `repo="o/r"`, "generation=1", "; the record cannot be adopted by the started child"} {
			if !strings.Contains(failure[0], must) {
				t.Errorf("failure line = %q, want it to contain %q", failure[0], must)
			}
		}
		if strings.Contains(failure[0], "refused") {
			t.Errorf("failure line = %q promises a refusal, which a stopped or moved record never gets", failure[0])
		}
		if stateHome := os.Getenv("XDG_STATE_HOME"); strings.Contains(failure[0], stateHome) {
			t.Errorf("failure line = %q names the state directory, want the path-free error", failure[0])
		}
	}

	t.Run("a child that hangs", func(t *testing.T) {
		d := newArmSpawnTestDaemon()
		d.cfg.Verbose = false
		children := newHangingChildren(t, "o/r")
		calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), children.start)
		children.reapOnCleanup(t)
		var attempts atomic.Int32
		var recordErr error
		failRecord(&attempts, &recordErr)
		buf := captureLog(t)

		resp := d.hostArmSpawn(validArmRequest())
		lines := logLines(buf) // before the child is killed: the reaper's line comes later

		if attempts.Load() != 1 || recordErr == nil {
			t.Fatalf("armRecordChild calls = %d, error %v; want 1 call that failed (reply %+v)", attempts.Load(), recordErr, resp)
		}
		if resp.OK || resp.Outcome == ipc.ArmOutcomeConfirmed || (resp.Outcome != ipc.ArmOutcomePending && resp.Outcome != ipc.ArmOutcomeRefused) || resp.Generation != 1 {
			t.Errorf("resp = %+v, want pending or refused at generation 1, never confirmed", resp)
		}
		requireOneFailureLine(t, lines, recordErr)
		child := calls.capturedCmd().Process
		if err := child.Signal(syscall.Signal(0)); err != nil {
			t.Errorf("the child is gone after the failed record (%v), want it left running", err)
		}

		if err := child.Kill(); err != nil {
			t.Fatal(err)
		}
		if rec := awaitRecordState(t, "o/r", "42", "refused", 5*time.Second); rec.Reason != ReasonArmNotAdopted || rec.Child.PID != 0 {
			t.Errorf("record after the child exited = %+v, want refused as %q with no child", rec, ReasonArmNotAdopted)
		}
	})

	t.Run("a child that exits", func(t *testing.T) {
		d := newArmSpawnTestDaemon()
		d.cfg.Verbose = false
		calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), realStart(t))
		armConfirmWait = 3 * time.Second // the reply waits for the reaper's refusal, as in production
		var attempts atomic.Int32
		var recordErr error
		failRecord(&attempts, &recordErr)
		buf := captureLog(t)

		resp := d.hostArmSpawn(validArmRequest())

		if attempts.Load() != 1 || recordErr == nil {
			t.Fatalf("armRecordChild calls = %d, error %v; want 1 call that failed (reply %+v)", attempts.Load(), recordErr, resp)
		}
		if want := nackGen(ReasonArmNotAdopted, 1); resp != want {
			t.Errorf("resp = %+v, want %+v", resp, want)
		}
		if calls.start.Load() != 1 {
			t.Errorf("starts = %d, want the one child", calls.start.Load())
		}
		requireOneFailureLine(t, logLines(buf), recordErr)
		if rec := armRecordOf(t, "o/r", "42"); rec.State != "refused" || rec.Reason != ReasonArmNotAdopted || rec.Child.PID != 0 {
			t.Errorf("record = %+v, want refused as %q with no child", rec, ReasonArmNotAdopted)
		}
	})
}

// #1888 (a spawned child that exits before it is recorded): the record is still
// requested by the daemon, so the reaper refuses it as not adopted and the reply is
// that refusal, never confirmed. The start fake returns only once the probe reports the
// child gone (a zombie, still unreaped, keeps its start time), so the child is dead
// before the daemon records it, and the record then names that process.
func TestForwardedArm_ChildExitedBeforeItWasRecordedIsRefusedNotAdopted(t *testing.T) {
	d := newArmSpawnTestDaemon()
	inner := realStart(t)
	var startedPID int
	start := func(cmd *exec.Cmd) error {
		if err := inner(cmd); err != nil {
			return err
		}
		startedPID = cmd.Process.Pid
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, alive := capacity.ProbeProcess(startedPID); !alive {
				return nil
			}
			if time.Now().After(deadline) {
				return errors.New("the stand-in child did not exit")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), start)
	armConfirmWait = 3 * time.Second

	resp := d.hostArmSpawn(validArmRequest())

	if want := nackGen(ReasonArmNotAdopted, 1); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	rec := armRecordOf(t, "o/r", "42")
	if rec.State != "refused" || rec.Reason != ReasonArmNotAdopted {
		t.Errorf("record = %+v, want refused as %q", rec, ReasonArmNotAdopted)
	}
	if startedPID == 0 || rec.Child.PID != startedPID {
		t.Errorf("record child = %+v, want the process that was started (%d), recorded although it had already exited", rec.Child, startedPID)
	}
}

// installCountingGh puts a `gh` first on PATH that logs each call, answers `repo
// view <repo>` with that same spelling and fails every other call: the daemon's
// arm path makes exactly that one (#2111), and the arming child's `gh pr view` is
// its own. It returns the call-log path.
func installCountingGh(t *testing.T) string {
	t.Helper()
	shim := t.TempDir()
	log := filepath.Join(t.TempDir(), "gh.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\n" +
		"[ \"$1 $2\" = 'repo view' ] || exit 1\nprintf '{\"nameWithOwner\":\"%s\"}\\n' \"$3\"\n"
	if err := os.WriteFile(filepath.Join(shim, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST"} {
		t.Setenv(k, "")
	}
	t.Setenv("GH_CONFIG_DIR", t.TempDir())
	return log
}

// P33: the seam counts the docs compare with the prior flow, for one forwarded arm
// whose supervisor confirms at once: process starts, supervision-record process
// probes, `gh` calls and wall time. The prior flow did 1 start, no record read, no
// probe and no `gh` call, and acknowledged straight after the start; the numbers
// below are what the acknowledgement and the canonical-name check (#2111) cost now.
func TestForwardedArm_SeamCounts(t *testing.T) {
	const (
		wantStarts = 1
		// wantProbes counts the daemon's own supervision-record probes for the
		// arm: its identity when it writes the record, the started child's start
		// time when it records the child (#1888), and the owner's liveness when the
		// wait reads the confirmed record. The count is exact by design, not by
		// timing: the supervisor's confirmation is made inside the record-child seam,
		// after the child record and before the reaper exists, so the wait's first poll
		// sees the confirmed record and reads the owner once, and the reaper, which
		// starts after the confirmation, leaves a confirmed record alone and probes
		// nothing.
		wantProbes = 3
	)
	d := newArmSpawnTestDaemon()
	var probes, fakeProbes atomic.Int32
	// The child is a real process (the child record is made only for a started one),
	// which confirms nothing itself.
	calls := installArmSeams(t, fixedPane(boundPane()), fixedRepoDir("/repo"), realStart(t))
	armRecordChild = func(arm babysit.ForwardedArm, pid int) error {
		if err := babysit.ForwardedSpawned(arm, pid); err != nil {
			return err
		}
		before := probes.Load()
		err := confirmRequestedRecords(arm.PR) // the supervisor's own confirmation, not the daemon's
		fakeProbes.Store(probes.Load() - before)
		return err
	}
	restore := babysit.SetSupervisionProbeForTest(func(pid int) (string, bool) {
		probes.Add(1)
		return capacity.ProbeProcess(pid)
	})
	t.Cleanup(restore)
	ghLog := installCountingGh(t)
	armCanonicalRepo = ghCanonicalRepo // the real call, counted by the shim

	began := time.Now()
	resp := d.hostArmSpawn(validArmRequest())
	elapsed := time.Since(began)

	if resp.Outcome != ipc.ArmOutcomeConfirmed {
		t.Fatalf("resp = %+v, want confirmed", resp)
	}
	daemonProbes := int(probes.Load() - fakeProbes.Load())
	// The reaper sees the `true` child exit at once and leaves the confirmed record
	// alone. An absence cannot be awaited: give it time to be done with the state
	// directory before the test's cleanup removes it.
	time.Sleep(300 * time.Millisecond)
	t.Logf("seam counts for one confirmed forwarded arm: starts=%d probes=%d gh calls=%d pane reads=%d resolves=%d wall time=%v",
		calls.start.Load(), daemonProbes, len(readCallLog(t, ghLog)), calls.pane.Load(), calls.resolve.Load(), elapsed)
	if got := calls.start.Load(); got != wantStarts {
		t.Errorf("process starts = %d, want %d", got, wantStarts)
	}
	if daemonProbes != wantProbes {
		t.Errorf("supervision-record process probes = %d, want %d", daemonProbes, wantProbes)
	}
	if got, want := readCallLog(t, ghLog), []string{"repo view o/r --json nameWithOwner"}; !slices.Equal(got, want) {
		t.Errorf("gh calls by the daemon = %q, want %q", got, want)
	}
	// The start fake confirms synchronously, so this is the daemon's own floor, never
	// a real supervisor's. Generous for a loaded or -race run, and still under the
	// 4s budget a wait that ran to its end would take.
	if elapsed >= 3*time.Second {
		t.Errorf("wall time to a confirmed reply = %v, want well under the %v budget", elapsed, armSpawnBudget)
	}
}

// -- #1682: the paneless forwarded arm ------------------------------------------
//
// An empty pane is admitted through the Active refine-run record that carries the
// request's launch ID. These tests use a real record store with fake probes.

// armCoreRun is an Active Herdr Core run of o/a carrying the request's launch ID.
var armCoreRun = ctlRun{key: refinerun.Key{Repo: "o/a", Issue: 21, Workflow: refinerun.WorkflowRefine}, backend: refinerun.BackendHerdr,
	launchID: armTestLaunchID, address: "t5c6", container: "claude-cenci-r-6", runtime: "docker"}

// placeCoreRun is placeRun of armCoreRun.
func placeCoreRun(t *testing.T, w *ctlRecordWorld, gone *atomic.Bool) func(context.Context, string) (refinerun.LaunchMatch, error) {
	t.Helper()
	return placeRun(t, w, gone, armCoreRun)
}

// placeRun places run, a Core run with armCoreRun's issue, workflow and address,
// in w, whose probes then answer for it as a live terminal, and returns a launch
// lookup over the store. gone, once set, makes the launch read as ended.
func placeRun(t *testing.T, w *ctlRecordWorld, gone *atomic.Bool, run ctlRun) func(context.Context, string) (refinerun.LaunchMatch, error) {
	t.Helper()
	terminal, processes := w.seams.Terminal, w.seams.LaunchProcesses
	w.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
		if target != run.address || gone.Load() {
			return terminal(ctx, target)
		}
		return herdr.Terminal{Address: target, Name: "21-refine", CreatedMs: ctlCreatedMs, Pid: ctlTermPid, State: "live"}, herdr.Present
	}
	w.seams.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		if id != run.launchID || gone.Load() {
			return processes(ctx, rt, container, id)
		}
		return make([]sandbox.ProcTarget, 1), nil
	}
	w.place(t, run)
	return refinerun.New(w.dir, refinerun.Options{Seams: w.seams}).LookupLaunch
}

// paneless is a daemon wired for paneless arms over a store holding armCoreRun.
type paneless struct {
	d       *Daemon
	calls   *armSeamCalls
	records *ctlRecordWorld
	lookups atomic.Int32
	gone    atomic.Bool
}

func newPaneless(t *testing.T, start func(*exec.Cmd) error) *paneless {
	t.Helper()
	return newPanelessRun(t, armCoreRun, start)
}

// newPanelessRun is newPaneless over a store holding run instead (placeRun).
func newPanelessRun(t *testing.T, run ctlRun, start func(*exec.Cmd) error) *paneless {
	t.Helper()
	p := &paneless{d: newArmSpawnTestDaemon()}
	p.d.armSpawn = p.d.hostArmSpawn
	p.calls = installArmSeams(t, failingPane(errArmPaneGone), fixedRepoDir("/repo"), start)
	p.records = newCtlRecordWorld(t, filepath.Join(t.TempDir(), "cenci", "refine-runs"))
	lookup := placeRun(t, p.records, &p.gone, run)
	p.d.babysitLaunchLookup = func(ctx context.Context, id string) (refinerun.LaunchMatch, error) {
		p.lookups.Add(1)
		return lookup(ctx, id)
	}
	return p
}

// request is a paneless arm of o/a PR 42 carrying armCoreRun's launch ID.
func (p *paneless) request(edit ...func(*ipc.ArmRequest)) ipc.ArmResponse {
	req := armReqFor("o/a", 42)
	req.TmuxPane = ""
	for _, f := range edit {
		f(&req)
	}
	return p.d.handleArmRequest(req)
}

// requireNothingStarted checks that a refused arm left no trace.
func (p *paneless) requireNothingStarted(t *testing.T) {
	t.Helper()
	if s := p.calls.start.Load(); s != 0 {
		t.Errorf("starts = %d, want 0", s)
	}
	if _, err := os.Stat(babysit.SupervisionRecordPathForTest("o/a", "42")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat of the supervision record = %v, want it not to exist", err)
	}
	if n := len(p.d.armReservations.pending); n != 0 {
		t.Errorf("supervisor-cap reservations = %d, want 0", n)
	}
}

// P59 and the daemon TMUX_PANE edge case: one supervisor, confirmed, started on
// Core with no tmux flag, even with a pane in the daemon's own environment and a
// socket in the request. No pane is read.
func TestForwardedArm_PanelessStartsOneCoreSupervisor(t *testing.T) {
	p := newPaneless(t, okStart())
	t.Setenv("TMUX_PANE", "%9")
	socketDir := trustedSocketDir(t, p.d)
	captureLog(t)

	resp := p.request(func(r *ipc.ArmRequest) { r.TmuxSocket = filepath.Join(socketDir, "a") })

	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Fatalf("resp = %+v, want %+v", resp, want)
	}
	if s, r := p.calls.start.Load(), p.calls.pane.Load(); s != 1 || r != 0 {
		t.Fatalf("starts = %d, pane reads = %d, want 1 and 0", s, r)
	}
	req := armReqFor("o/a", 42)
	want := []string{fakeSelfExe, "babysit", "42", "--agent", req.Agent, "--interval", req.Interval.String(), "--backend", "herdr", "--dir", "/repo"}
	if got := p.calls.capturedCmd().Args; !slices.Equal(got, want) {
		t.Errorf("supervisor argv = %q, want %q", got, want)
	}
	if got, want := p.calls.recordedResolves(), []armResolveCall{{armCoreRun.runtime, armCoreRun.container, "o/a"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("resolves = %+v, want the record's own container %+v", got, want)
	}
}

// P60: a supervisor that has not confirmed is pending, one that cannot start is
// refused with a fixed reason.
func TestForwardedArm_PanelessPendingAndSpawnFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*exec.Cmd) error
		want  ipc.ArmResponse
	}{
		{"not confirmed in time", silentStart(), ipc.ArmResponse{Reason: ReasonArmUnconfirmed, Outcome: ipc.ArmOutcomePending, Generation: 1}},
		{"fails to start", func(*exec.Cmd) error { return errors.New("fork/exec: refused") }, nackGen(ReasonArmSpawnFailed, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPaneless(t, tc.start)
			captureLog(t)

			if resp := p.request(); resp != tc.want {
				t.Errorf("resp = %+v, want %+v", resp, tc.want)
			}
		})
	}
}

// P66 and P67: a launch ID no Active record carries, and a record of another
// repository, are refused before any inspect and start nothing.
func TestForwardedArm_PanelessRecordRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*ipc.ArmRequest)
		ended bool
		want  string
	}{
		{"no record carries the ID", func(r *ipc.ArmRequest) { r.LaunchID = armOtherLaunchID }, false, ReasonArmLaunchUnverified},
		{"the run has ended", func(*ipc.ArmRequest) {}, true, ReasonArmLaunchUnverified},
		{"record of another repository", func(r *ipc.ArmRequest) { r.Repo = "o/b" }, false, ReasonArmHostRepoNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPaneless(t, okStart())
			p.gone.Store(tc.ended)

			if resp := p.request(tc.edit); resp != nack(tc.want) {
				t.Errorf("resp = %+v, want %+v", resp, nack(tc.want))
			}
			if n := p.calls.resolve.Load(); n != 0 {
				t.Errorf("container inspects = %d, want 0", n)
			}
			p.requireNothingStarted(t)
		})
	}
}

// #2111: a paneless arm needs an Active Herdr Core run. A tracked tmux run that
// omits its pane is refused with the generic reason, before the repository
// comparison and any inspect, and starts nothing.
func TestForwardedArm_PanelessTmuxRunIsRefused(t *testing.T) {
	for _, repo := range []string{"o/a", "o/b"} {
		t.Run(repo, func(t *testing.T) {
			p := newPaneless(t, okStart())
			p.records.place(t, ctlActiveRun)
			m, err := p.d.babysitLaunchLookup(t.Context(), ctlActiveRun.launchID)
			if err != nil || !m.Matched || m.Backend != refinerun.BackendTmux {
				t.Fatalf("lookup = %+v, %v; the fixture must be an Active tmux run", m, err)
			}
			p.d.cfg.Verbose = true
			buf := captureLog(t)

			resp := p.request(func(r *ipc.ArmRequest) { r.LaunchID, r.Repo = ctlActiveRun.launchID, repo })

			if resp != nack(ReasonArmLaunchUnverified) {
				t.Errorf("resp = %+v, want %+v", resp, nack(ReasonArmLaunchUnverified))
			}
			if n := p.calls.resolve.Load(); n != 0 {
				t.Errorf("container inspects = %d, want 0", n)
			}
			if !strings.Contains(buf.String(), "launch record backend") {
				t.Errorf("log = %q, want the backend check's own step", buf.String())
			}
			p.requireNothingStarted(t)
		})
	}
}

// P69: the launch is verified once. Ending between that and the spawn does not
// stop the supervisor from confirming.
func TestForwardedArm_LaunchEndingAfterVerificationStillConfirms(t *testing.T) {
	p := newPaneless(t, confirmAnd(nil))
	armResolveContainerRepo = func(context.Context, string, string, string) (string, error) {
		p.gone.Store(true) // installArmSeams' cleanup restores the seam
		return "/repo", nil
	}
	captureLog(t)

	resp := p.request()

	if want := (ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}); resp != want {
		t.Errorf("resp = %+v, want %+v", resp, want)
	}
	if n := p.lookups.Load(); n != 1 || !p.gone.Load() {
		t.Errorf("lookups = %d, ended = %v, want one lookup before the launch ended", n, p.gone.Load())
	}
}

// An unreachable Herdr Core is no match, or the timeout reason when the lookup
// outlasts the budget. Neither inspects, records, reserves or starts anything.
func TestForwardedArm_CoreUnreachableIsRefusedAndStartsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		slow bool
		want string
	}{
		{"unreachable", false, ReasonArmLaunchUnverified},
		{"lookup outlasts the budget", true, ReasonArmResolutionTimedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPaneless(t, okStart())
			p.records.place(t, ctlHerdrUnreachableRun)
			if tc.slow {
				p.records.seams.Terminal = func(ctx context.Context, _ string) (herdr.Terminal, herdr.Result) {
					<-ctx.Done()
					return herdr.Terminal{}, herdr.Unreachable
				}
			}
			p.d.babysitLaunchLookup = refinerun.New(p.records.dir, refinerun.Options{Seams: p.records.seams}).LookupLaunch

			resp := p.request(func(r *ipc.ArmRequest) { r.LaunchID = ctlHerdrUnreachableRun.launchID })

			if resp != nack(tc.want) {
				t.Errorf("resp = %+v, want %+v", resp, nack(tc.want))
			}
			if n := p.calls.resolve.Load(); n != 0 {
				t.Errorf("container inspects = %d, want 0", n)
			}
			p.requireNothingStarted(t)
		})
	}
}

// -- #2112: the host enrollment -------------------------------------------------
//
// The host config maps a checkout to its repository, and a sandbox cannot write
// it. These tests run the real container resolver over real git checkouts, so
// whatever the checkout's git config claims passes the origin check.

// writeHostConfig writes body as the host config under the XDG_CONFIG_HOME
// isolateArmEnv pinned and returns its path. Call it after the harness is built.
func writeHostConfig(t *testing.T, body string) string {
	t.Helper()
	path := hostConfigPath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hostConfigPath(t *testing.T) string {
	t.Helper()
	home := os.Getenv("XDG_CONFIG_HOME")
	if home == "" {
		t.Fatal("XDG_CONFIG_HOME is not pinned: isolateArmEnv must run first")
	}
	return filepath.Join(home, "cenci", "config.json")
}

type hostEnrollment struct {
	Repo string `json:"repo"`
	Dir  string `json:"dir"`
}

// enrollRepos writes a host config holding exactly these enrollments.
func enrollRepos(t *testing.T, repos ...hostEnrollment) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"dispatch": map[string]any{"repos": repos}})
	if err != nil {
		t.Fatal(err)
	}
	return writeHostConfig(t, string(body))
}

// useRealResolver resolves through the real hostrepo.ResolveContainer over a fake
// docker reporting checkout as container's /workspace source. installArmSeams'
// cleanup restores the seam.
func useRealResolver(t *testing.T, container, checkout string) {
	t.Helper()
	shimDir := t.TempDir()
	writeFakeRuntime(t, shimDir, "docker", filepath.Join(t.TempDir(), "docker.log"), map[string]string{container: checkout})
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	armResolveContainerRepo = hostrepo.ResolveContainer
}

// linkedWorktreePath is what a sandbox in an unenrolled checkout can make of one
// of its worktrees: a path under it that is a link into target.
func linkedWorktreePath(t *testing.T, target string) string {
	t.Helper()
	worktrees := filepath.Join(t.TempDir(), ".worktrees")
	if err := os.MkdirAll(worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(worktrees, "y")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// addWorktree gives primary a first commit and a linked worktree at path. The
// commit identity comes from isolateGitEnv.
func addWorktree(t *testing.T, primary, path string) {
	t.Helper()
	wtGit(t, primary, "commit", "-q", "--allow-empty", "-m", "init")
	wtGit(t, primary, "worktree", "add", "-q", path)
}

// countCanonical counts the daemon's gh calls. installArmSeams' cleanup restores
// the seam.
func countCanonical() *atomic.Int32 {
	n := &atomic.Int32{}
	armCanonicalRepo = func(_ context.Context, repo string) (string, error) {
		n.Add(1)
		return repo, nil
	}
	return n
}

// requireRefusedBeforeAnything is a refused arm of (repo, 42) that also made no
// gh call.
func requireRefusedBeforeAnything(t *testing.T, d *Daemon, calls *armSeamCalls, ghCalls *atomic.Int32, resp ipc.ArmResponse, reason, repo string) {
	t.Helper()
	if resp != nack(reason) {
		t.Errorf("resp = %+v, want %+v", resp, nack(reason))
	}
	if n := ghCalls.Load(); n != 0 {
		t.Errorf("gh calls = %d, want 0", n)
	}
	requireArmLeftNoTrace(t, d, calls, repo)
}

// Each row builds a sandbox's checkout and the host enrollment, then arms repo
// from that checkout with a bound pane. Every row's origin check passes.
func TestHostArmSpawn_Enrollment_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		repo string
		// setup returns the container's checkout and writes the host config.
		setup func(t *testing.T) string
		want  string
	}{
		{"rewritten origin in an enrolled checkout", "o/b", func(t *testing.T) string {
			dir := newOriginCheckout(t, "https://github.com/o/b.git")
			enrollRepos(t, hostEnrollment{"o/a", dir})
			return dir
		}, ReasonArmHostRepoNotFound},
		{"url insteadOf in an enrolled checkout", "o/b", func(t *testing.T) string {
			dir := newOriginCheckout(t, "https://github.com/o/a.git")
			wtGit(t, dir, "config", "url.https://github.com/o/b.insteadOf", "https://github.com/o/a")
			if got := wtGit(t, dir, "remote", "get-url", "origin"); got != "https://github.com/o/b.git" {
				t.Fatalf("get-url = %q, want the rewrite to apply", got)
			}
			enrollRepos(t, hostEnrollment{"o/a", dir})
			return dir
		}, ReasonArmHostRepoNotFound},
		{"unenrolled checkout, repository enrolled elsewhere", "o/b", func(t *testing.T) string {
			enrollRepos(t, hostEnrollment{"o/b", t.TempDir()})
			return newOriginCheckout(t, "https://github.com/o/b.git")
		}, ReasonArmHostRepoNotFound},
		{"unenrolled worktree path linking into an enrolled directory", "o/b", func(t *testing.T) string {
			enrolledDir := newOriginCheckout(t, "https://github.com/o/b.git")
			enrollRepos(t, hostEnrollment{"o/b", enrolledDir})
			return linkedWorktreePath(t, enrolledDir)
		}, ReasonArmHostRepoNotFound},
		{"linked worktree outside the enrolled directory", "o/a", func(t *testing.T) string {
			primary := newOriginCheckout(t, "https://github.com/o/a.git")
			outside := filepath.Join(t.TempDir(), "outside")
			addWorktree(t, primary, outside)
			enrollRepos(t, hostEnrollment{"o/a", primary})
			return outside
		}, ReasonArmHostRepoNotFound},
		{"two repositories at one directory", "o/a", func(t *testing.T) string {
			dir := newOriginCheckout(t, "https://github.com/o/a.git")
			enrollRepos(t, hostEnrollment{"o/a", dir}, hostEnrollment{"o/b", dir})
			return dir
		}, ReasonArmHostRepoProbeFailed},
		// o/b's directory under an unenrolled parent is swapped for a link to a
		// worktree of o/a, whose origin is rewritten to o/b.
		{"another repository's link into a recorded directory", "o/b", func(t *testing.T) string {
			primary := newOriginCheckout(t, "https://github.com/o/b.git")
			worktree := filepath.Join(primary, ".worktrees", "slug")
			addWorktree(t, primary, worktree)
			inner := filepath.Join(t.TempDir(), "inner")
			if err := os.Symlink(worktree, inner); err != nil {
				t.Fatal(err)
			}
			enrollRepos(t, hostEnrollment{"o/a", primary}, hostEnrollment{"o/b", inner})
			return worktree
		}, ReasonArmHostRepoProbeFailed},
		{"config that is not JSON", "o/a", func(t *testing.T) string {
			writeHostConfig(t, `{"dispatch":`)
			return newOriginCheckout(t, "https://github.com/o/a.git")
		}, ReasonArmHostRepoProbeFailed},
		{"config that cannot be read", "o/a", func(t *testing.T) string {
			if err := os.MkdirAll(hostConfigPath(t), 0o700); err != nil {
				t.Fatal(err)
			}
			return newOriginCheckout(t, "https://github.com/o/a.git")
		}, ReasonArmHostRepoProbeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGitEnv(t)
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), nil, okStart())
			checkout := tc.setup(t)
			useRealResolver(t, armTestContainer, checkout)
			// Positive control: without the enrollment check, the checkout passes.
			if _, err := hostrepo.ResolveContainer(t.Context(), armTestRuntime, armTestContainer, tc.repo); err != nil {
				t.Fatalf("ResolveContainer = %v, want the fixture to pass the origin check", err)
			}
			ghCalls := countCanonical()

			resp := d.hostArmSpawn(armReqFor(tc.repo, 42))

			requireRefusedBeforeAnything(t, d, calls, ghCalls, resp, tc.want, tc.repo)
		})
	}
}

// An admitted arm starts its supervisor in the container's own checkout, not in
// the enrolled directory.
func TestHostArmSpawn_Enrollment_Admitted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{"the enrolled directory", func(t *testing.T) string {
			dir := newOriginCheckout(t, "https://github.com/o/a.git")
			enrollRepos(t, hostEnrollment{"o/a", dir})
			return dir
		}},
		{"a linked worktree under the enrolled directory", func(t *testing.T) string {
			primary := newOriginCheckout(t, "https://github.com/o/a.git")
			worktree := filepath.Join(primary, ".worktrees", "slug")
			addWorktree(t, primary, worktree)
			enrollRepos(t, hostEnrollment{"o/a", primary})
			return worktree
		}},
		{"unenrolled checkout, repository enrolled nowhere", func(t *testing.T) string {
			enrollRepos(t, hostEnrollment{"o/other", t.TempDir()})
			return newOriginCheckout(t, "https://github.com/o/a.git")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGitEnv(t)
			d := newArmSpawnTestDaemon()
			calls := installArmSeams(t, fixedPane(boundPane()), nil, okStart())
			checkout := tc.setup(t)
			useRealResolver(t, armTestContainer, checkout)

			resp := d.hostArmSpawn(armReqFor("o/a", 42))

			if !resp.OK {
				t.Fatalf("nack %q, want an ack", resp.Reason)
			}
			cmd := calls.capturedCmd()
			assertArgAfter(t, cmd.Args, "--dir", checkout)
			if cmd.Dir != checkout {
				t.Errorf("cmd.Dir = %q, want the container's own checkout %q", cmd.Dir, checkout)
			}
		})
	}
}

// A paneless arm's run record names o/b, which the checkout's rewritten origin
// agrees with, but the checkout is enrolled as o/a.
func TestForwardedArm_PanelessRecordOfAnotherThanTheEnrolledRepoIsRefused(t *testing.T) {
	isolateGitEnv(t)
	run := armCoreRun
	run.key.Repo = "o/b"
	p := newPanelessRun(t, run, okStart())
	checkout := newOriginCheckout(t, "https://github.com/o/b.git")
	useRealResolver(t, run.container, checkout)
	enrollRepos(t, hostEnrollment{"o/a", checkout})
	ghCalls := countCanonical()
	captureLog(t)

	resp := p.request(func(r *ipc.ArmRequest) { r.Repo = "o/b" })

	if n := p.lookups.Load(); n != 1 {
		t.Errorf("record lookups = %d, want 1", n)
	}
	requireRefusedBeforeAnything(t, p.d, p.calls, ghCalls, resp, ReasonArmHostRepoNotFound, "o/b")
}
