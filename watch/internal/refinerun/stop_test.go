package refinerun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// ---- stop an owned Herdr run (#1906) ----
//
// Every case here injects fake Endpoint, TerminalAt, Kill and KillLaunch seams,
// points PATH at an empty directory and HC_SOCKET at a temp path, so a seam left
// unset fails closed (LookPath, an unreachable Core) and no case can ever reach a
// real herdr-core, container runtime or process.

// stopSocket is the Core endpoint the fake Endpoint seam resolves.
const stopSocket = "/run/user/1000/herdr-core/stop-test.sock"

type killCall struct{ socket, address string }

type launchKillCall struct{ runtime, container, launchID string }

// stopLog records every external effect Stop reached, in order.
type stopLog struct {
	mu              sync.Mutex
	order           []string
	endpoint        int
	terminalSockets []string
	plainTerminal   int
	kills           []killCall
	launchKills     []launchKillCall
}

func (l *stopLog) note(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.order = append(l.order, event)
}

// stopFixture is a store whose four stop seams are counting fakes over a world.
type stopFixture struct {
	t      *testing.T
	s      *Store
	dir    string
	handle string
	gen    string
	check  world
	log    stopLog
	// endpoint is what the Endpoint seam returns.
	endpoint string
	// killErr and launchKillErr are what the Kill and KillLaunch seams return.
	killErr, launchKillErr error
	// onTerminalAt runs inside the verification read, to change the world while
	// Stop is probing.
	onTerminalAt func()
	// onLaunchScan runs right after the launch-process scan (the container probe
	// of a sandbox run, the terminal process environment of a host run) has
	// answered, to change check while the classifier is still running.
	onLaunchScan func()
	// lockWait is how far the injected clock has moved by its second reading, which
	// is the one Stop takes after the locked re-check returns; its first reading
	// (right before the final Core read) is always stopClock.
	lockWait   time.Duration
	clockReads int
}

// stopClock is the injected clock's first reading.
var stopClock = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// isolateStop makes an unset or real seam fail closed: PATH holds no binary and
// HC_SOCKET names a path nothing listens on.
func isolateStop(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HC_SOCKET", filepath.Join(t.TempDir(), "core.sock"))
}

// attach installs the counting fakes on s. The plain Terminal seam still answers
// from the world (a store operation that is not Stop reads through it) but is
// counted, because Stop must read only through TerminalAt.
func attach(t *testing.T, s *Store, dir, handle, gen string, check world) *stopFixture {
	t.Helper()
	f := &stopFixture{t: t, s: s, dir: dir, handle: handle, gen: gen, check: check, endpoint: stopSocket}
	// Every world read goes through f.check at call time, so a test can change the
	// world while Stop runs.
	seams := func() Seams { return f.check.seams() }
	scanned := func() {
		if f.onLaunchScan != nil {
			f.onLaunchScan()
		}
	}
	s.seams.HostProcess = func(pid int) HostState { return seams().HostProcess(pid) }
	s.seams.LaunchProcesses = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		procs, err := seams().LaunchProcesses(ctx, rt, container, id)
		scanned()
		return procs, err
	}
	s.seams.LaunchEnv = func(pid int, start, launchID string) (bool, bool) {
		carries, gone := seams().LaunchEnv(pid, start, launchID)
		scanned()
		return carries, gone
	}
	s.seams.Now = func() time.Time {
		if f.clockReads++; f.clockReads == 1 {
			return stopClock
		}
		return stopClock.Add(f.lockWait)
	}
	s.seams.Endpoint = func() string {
		f.log.note("Endpoint")
		f.log.endpoint++
		return f.endpoint
	}
	s.seams.TerminalAt = func(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result) {
		f.log.note("TerminalAt")
		f.log.terminalSockets = append(f.log.terminalSockets, socket)
		if f.onTerminalAt != nil {
			f.onTerminalAt()
		}
		if socket != f.endpoint {
			return herdr.Terminal{}, herdr.Unreachable
		}
		return seams().Terminal(ctx, address)
	}
	s.seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		f.log.plainTerminal++
		return seams().Terminal(ctx, address)
	}
	s.seams.Kill = func(_ context.Context, socket, address string) error {
		f.log.note("Kill")
		f.log.kills = append(f.log.kills, killCall{socket, address})
		return f.killErr
	}
	s.seams.KillLaunch = func(_ context.Context, runtime, container, launchID string) error {
		f.log.note("KillLaunch")
		f.log.launchKills = append(f.log.launchKills, launchKillCall{runtime, container, launchID})
		return f.launchKillErr
	}
	return f
}

// newStopFixture is a confirmed schema 3 Herdr run for testKey() whose world is
// check, placed as placement.
func newStopFixture(t *testing.T, check world, placement Placement) *stopFixture {
	t.Helper()
	isolateStop(t)
	s, dir := herdrRun(t, healthyWorld(), check, placement)
	gen := generationOf(t, recordPath(t, dir, testKey()))
	return attach(t, s, dir, wantHandle(gen), gen, check)
}

func (f *stopFixture) stop() (StopResult, error) {
	f.t.Helper()
	return f.s.Stop(context.Background(), f.handle)
}

// assertStop fails unless Stop returned no error and the given outcome, and the
// given reason when it is not empty.
func assertStop(t *testing.T, res StopResult, err error, outcome Outcome, reason string) {
	t.Helper()
	if err != nil || res.Outcome != outcome || (reason != "" && res.Reason != reason) {
		t.Fatalf("Stop = %v (%q), %v; want %v (%q)", res.Outcome, res.Reason, err, outcome, reason)
	}
}

// assertNoKills fails when Stop signalled anything.
func (f *stopFixture) assertNoKills() {
	f.t.Helper()
	if len(f.log.kills) != 0 || len(f.log.launchKills) != 0 {
		f.t.Errorf("Kill calls = %v, KillLaunch calls = %v; want none", f.log.kills, f.log.launchKills)
	}
}

// assertNothingDone fails when Stop signalled anything or touched the store.
func (f *stopFixture) assertNothingDone(before storeImage) {
	f.t.Helper()
	f.assertNoKills()
	before.assertSame(f.t, f.dir)
}

// assertNotProbed fails when Core was read at all or the Endpoint seam ran other
// than endpoints times.
func (f *stopFixture) assertNotProbed(endpoints int) {
	f.t.Helper()
	if f.log.endpoint != endpoints || len(f.log.terminalSockets) != 0 || f.log.plainTerminal != 0 {
		f.t.Errorf("probed: Endpoint %d (want %d), TerminalAt %v, Terminal %d", f.log.endpoint, endpoints, f.log.terminalSockets, f.log.plainTerminal)
	}
}

// replaceDuringProbe runs swap once, inside the classifier's Core read, so the
// record changes while Stop is probing.
func (f *stopFixture) replaceDuringProbe(swap func() error) func() storeImage {
	return f.replaceDuringRead(1, swap)
}

// replaceDuringRead runs swap once, inside the nth Core read (1 is the
// classifier's, 2 the final revalidation read). The returned func, called after
// Stop, fails the test unless swap ran cleanly and returns the store image it left.
func (f *stopFixture) replaceDuringRead(nth int, swap func() error) func() storeImage {
	var (
		after   storeImage
		swapErr error
		reads   int
	)
	f.onTerminalAt = func() {
		if reads++; reads == nth {
			if swapErr = swap(); swapErr == nil {
				after = imageOf(f.t, f.dir)
			}
		}
	}
	return func() storeImage {
		f.t.Helper()
		if swapErr != nil || after.names == nil {
			f.t.Fatalf("the record was not replaced during the probe: %v", swapErr)
		}
		return after
	}
}

// assertNoLeak fails when the outcome's reason or the error names a secret.
func (f *stopFixture) assertNoLeak(res StopResult, err error) {
	f.t.Helper()
	secrets := append(secretsOf(f.dir, f.gen), stopSocket, testAddress, testBootID, testInstance, testTermStart, "42-refine", f.handle)
	texts := []string{res.Reason, res.Outcome.String()}
	if err != nil {
		texts = append(texts, err.Error())
	}
	for _, text := range texts {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(text, secret) {
				f.t.Errorf("%q names %q", text, secret)
			}
		}
	}
	if res.Reason == "" {
		f.t.Error("the outcome has no reason")
	}
}

// leaky is an error that names everything a result must never show.
func (f *stopFixture) leaky() error {
	return errors.New("exit status 1 for launch " + testLaunchID + " in " + testContainer + " on " + f.endpoint + " in " + f.dir + " generation " + f.gen)
}

func hostWorld() world { return modified(healthyWorld(), func(w *world) { w.envCarries = true }) }

// ---- a verified run is stopped ----

func TestStop_VerifiedHostRunGetsExactlyOneKillOnTheVerifiedSocket(t *testing.T) {
	f := newStopFixture(t, hostWorld(), hostPlacement)
	before := imageOf(t, f.dir)

	res, err := f.stop()

	assertStop(t, res, err, OutcomeStopped, reasonStopKilled)
	if want := []killCall{{stopSocket, testAddress}}; !slices.Equal(f.log.kills, want) {
		t.Fatalf("Kill calls = %v, want exactly %v", f.log.kills, want)
	}
	if len(f.log.launchKills) != 0 {
		t.Errorf("a host launch got KillLaunch calls %v", f.log.launchKills)
	}
	if f.log.endpoint != 1 {
		t.Errorf("Endpoint called %d times, want once", f.log.endpoint)
	}
	f.assertPinnedReads(2)
	before.assertSame(t, f.dir)
	f.assertNoLeak(res, err)
}

// assertPinnedReads fails unless Core was read exactly reads times (the
// classifier's get and the revalidation read), every read on the one socket the
// Endpoint seam returned and none through the unpinned Terminal seam.
func (f *stopFixture) assertPinnedReads(reads int) {
	f.t.Helper()
	if len(f.log.terminalSockets) != reads {
		f.t.Errorf("TerminalAt called %d times (%v), want %d", len(f.log.terminalSockets), f.log.terminalSockets, reads)
	}
	for _, socket := range f.log.terminalSockets {
		if socket != stopSocket {
			f.t.Errorf("Core read on %q, want the socket the kill uses (%q)", socket, stopSocket)
		}
	}
	if f.log.plainTerminal != 0 {
		f.t.Errorf("Stop read Core through the unpinned Terminal seam %d times", f.log.plainTerminal)
	}
	if f.log.endpoint != 1 {
		f.t.Errorf("Endpoint called %d times, want once", f.log.endpoint)
	}
}

func TestStop_VerifiedSandboxRunKillsTheTerminalThenItsLaunch(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	before := imageOf(t, f.dir)

	res, err := f.stop()

	assertStop(t, res, err, OutcomeStopped, reasonStopKilled)
	if want := []killCall{{stopSocket, testAddress}}; !slices.Equal(f.log.kills, want) {
		t.Fatalf("Kill calls = %v, want exactly %v", f.log.kills, want)
	}
	if want := []launchKillCall{{testRuntime, testContainer, testLaunchID}}; !slices.Equal(f.log.launchKills, want) {
		t.Fatalf("KillLaunch calls = %v, want exactly %v", f.log.launchKills, want)
	}
	last := f.log.order[len(f.log.order)-2:]
	if !slices.Equal(last, []string{"Kill", "KillLaunch"}) {
		t.Errorf("last effects = %v, want the terminal kill before the launch kill", last)
	}
	// The classifier's get, then the revalidation read, then the kill.
	if want := []string{"Endpoint", "TerminalAt", "TerminalAt", "Kill", "KillLaunch"}; !slices.Equal(f.log.order, want) {
		t.Errorf("effects = %v, want %v", f.log.order, want)
	}
	f.assertPinnedReads(2)
	before.assertSame(t, f.dir)
	f.assertNoLeak(res, err)
}

// The record is never deleted by a stop: the next Lookup deletes it only once the
// exit is proven.
func TestStop_TheRecordIsLeftForTheNextLookupToDeleteOnAProvenExit(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	res, err := f.stop()
	assertStop(t, res, err, OutcomeStopped, "")
	path := recordPath(t, f.dir, testKey())
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the record is gone after a stop: %v", err)
	}

	gone := modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 })
	f.s.seams = gone.seams().withDefaults()
	looked, err := f.s.Lookup(context.Background(), testKey())

	if err != nil || looked.State != Exited {
		t.Fatalf("Lookup after the terminal is gone = %v (%q), %v; want exited", looked.State, looked.Reason, err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record survived a proven exit: %v", err)
	}
}

// ---- refusals: nothing is signalled and the store is byte-identical ----

func TestStop_RefusesARunWhoseEvidenceNoLongerMatches(t *testing.T) {
	otherInstance := "778:8000@" + testBootID
	cases := []struct {
		name       string
		check      world
		wantResult Outcome
		wantReason string // "" = any fixed reason
	}{
		{"terminal replaced: another name", modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine" }), OutcomeUnknown, ""},
		{"terminal replaced: another created_ms", modified(healthyWorld(), func(w *world) { w.term.CreatedMs++ }), OutcomeUnknown, ""},
		{"changed terminal pid", modified(healthyWorld(), func(w *world) { w.term.Pid++ }), OutcomeUnknown, reasonUnverified},
		{"changed process start time", modified(healthyWorld(), func(w *world) { w.host.Start = "9001@" + testBootID }), OutcomeUnknown, reasonProcessChanged},
		{"another Core instance", modified(healthyWorld(), func(w *world) { w.host.Instance = otherInstance }), OutcomeUnknown, reasonUnverified},
		{"finished terminal, exit not proven", modified(healthyWorld(), func(w *world) { w.term.State = "finished" }), OutcomeUnknown, "the run's Herdr terminal finished but its exit cannot be proven"},
		{"exited: terminal finished, no process left", modified(healthyWorld(), func(w *world) { w.term.State, w.envGone, w.procs = "finished", true, 0 }), OutcomeRefused, ""},
		{"Core unreachable", modified(healthyWorld(), func(w *world) { w.core = herdr.Unreachable }), OutcomeUnknown, reasonTerminalUnreadable},
		{"no process carries the launch ID", modified(healthyWorld(), func(w *world) { w.procs = 0 }), OutcomeUnknown, ""},
		{"launch processes unreadable", modified(healthyWorld(), func(w *world) { w.procs = 0; w.procsErr = errUnreadable; w.running = []string{testContainer} }), OutcomeUnknown, ""},
		{"exited: terminal gone, no process", modified(healthyWorld(), func(w *world) { w.core = herdr.Absent; w.procs = 0 }), OutcomeRefused, ""},
		{"exited: terminal replaced, no process", modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine"; w.procs = 0 }), OutcomeRefused, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopFixture(t, tc.check, containerPlacement)
			before := imageOf(t, f.dir)

			res, err := f.stop()

			assertStop(t, res, err, tc.wantResult, tc.wantReason)
			f.assertNothingDone(before)
			f.assertNoLeak(res, err)
		})
	}
}

// The gates refuse before any endpoint is resolved or any probe is run.
func TestStop_RefusesARunItCannotStopWithoutProbingAnything(t *testing.T) {
	k := testKey()
	cases := []struct {
		name       string
		build      func(t *testing.T) (*Store, string, string) // store, dir, generation
		wantReason string
	}{
		{"tmux record", func(t *testing.T) (*Store, string, string) {
			s, dir := newTestStore(t, activeWorld().seams())
			return s, dir, setupRecord(t, s, k, BackendTmux, true)
		}, reasonStopNotHerdr},
		{"reserved Herdr record, launcher alive", func(t *testing.T) (*Store, string, string) {
			s, dir := newTestStore(t, world{reserverStart: testStart}.seams())
			return s, dir, setupRecord(t, s, k, BackendHerdr, false)
		}, reasonStopNotConfirmed},
		{"legacy schema 2 record", func(t *testing.T) (*Store, string, string) {
			s, dir := rawStore(t, world{}.seams(), k, legacyRecordJSONSchema(t, 2, k, BackendHerdr, true))
			return s, dir, testGeneration
		}, reasonStopLegacy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateStop(t)
			s, dir, gen := tc.build(t)
			f := attach(t, s, dir, wantHandle(gen), gen, healthyWorld())
			before := imageOf(t, dir)

			res, err := f.stop()

			assertStop(t, res, err, OutcomeRefused, tc.wantReason)
			f.assertNotProbed(0)
			f.assertNothingDone(before)
			f.assertNoLeak(res, err)
		})
	}
}

// An endpoint that cannot be resolved means the run could not be verified, so it
// may still be running: unknown, not refused.
func TestStop_AnUnresolvableEndpointIsUnknownBeforeAnyProbe(t *testing.T) {
	for _, endpoint := range []string{"", "core.sock", "/run/../core.sock"} {
		t.Run("endpoint "+endpoint, func(t *testing.T) {
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			f.endpoint = endpoint
			before := imageOf(t, f.dir)

			res, err := f.stop()

			assertStop(t, res, err, OutcomeUnknown, reasonStopNoEndpoint)
			f.assertNotProbed(1)
			f.assertNothingDone(before)
		})
	}
}

// A handle that does not name exactly one readable run is an error, never an
// outcome that acts: nothing is probed and the store is not touched.
func TestStop_HandleErrorsActOnNothing(t *testing.T) {
	remoteAddress := func(t *testing.T) *stopFixture {
		f := newStopFixture(t, healthyWorld(), containerPlacement)
		path := recordPath(t, f.dir, testKey())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(data), `"address":"`+testAddress+`"`, `"address":"box/t3"`, 1)
		if edited == string(data) {
			t.Fatal("the record holds no address to replace")
		}
		writeRecordFile(t, f.dir, testKey(), []byte(edited))
		return f
	}
	healthy := func(t *testing.T) *stopFixture { return newStopFixture(t, healthyWorld(), containerPlacement) }
	cases := []struct {
		name  string
		build func(t *testing.T) *stopFixture
		// handle overrides the fixture's own when set.
		handle  string
		wantErr error
		wantOut Outcome
	}{
		{"stale handle", healthy, wantHandle(genB), ErrNoRun, OutcomeRefused},
		{"malformed handle", healthy, "XYZ", ErrInvalid, OutcomeRefused},
		{"upper-case handle", healthy, strings.ToUpper(wantHandle(genA)), ErrInvalid, OutcomeRefused},
		{"absent store", func(t *testing.T) *stopFixture {
			isolateStop(t)
			s, dir := newTestStore(t, healthyWorld().seams())
			return attach(t, s, dir, wantHandle(genA), genA, healthyWorld())
		}, "", ErrNoRun, OutcomeRefused},
		{"ambiguous handle", func(t *testing.T) *stopFixture {
			isolateStop(t)
			seams := healthyWorld().seams()
			seams.NewGeneration = sequence(genA)
			s, dir := newTestStore(t, seams)
			mustReserve(t, s, testKey(), Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID})
			mustReserve(t, s, Key{Repo: testKey().Repo, Issue: 43, Workflow: WorkflowRefine},
				Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID})
			return attach(t, s, dir, wantHandle(genA), genA, healthyWorld())
		}, "", ErrAmbiguousHandle, OutcomeRefused},
		// A record naming a remote locator cannot be read as a run at all, so the
		// store refuses it before any terminal is considered.
		{"record naming a remote address", remoteAddress, "", ErrCorrupt, OutcomeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.build(t)
			if tc.handle != "" {
				f.handle = tc.handle
			}
			var before storeImage
			if _, err := os.Lstat(f.dir); err == nil {
				before = imageOf(t, f.dir)
			}

			res, err := f.stop()

			if !errors.Is(err, tc.wantErr) || res.Outcome != tc.wantOut {
				t.Fatalf("Stop = %v (%q), %v; want %v and %v", res.Outcome, res.Reason, err, tc.wantOut, tc.wantErr)
			}
			if res.Reason != tc.wantErr.Error() {
				t.Errorf("reason = %q, want the error's fixed text %q", res.Reason, tc.wantErr.Error())
			}
			f.assertNotProbed(0)
			if before.names != nil {
				f.assertNothingDone(before)
			}
			f.assertNoLeak(res, err)
		})
	}
}

// ---- the record changing between the evidence reads and the kill ----

func TestStop_ARecordReplacedDuringTheProbeIsNeverKilled(t *testing.T) {
	replacements := []struct{ name, launchID string }{
		{"another launch", otherLaunchID},
		// Only the generation tells this record apart from the one that was probed.
		{"the same launch ID with a new generation", testLaunchID},
	}
	for _, rep := range replacements {
		t.Run(rep.name, func(t *testing.T) {
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			path := recordPath(t, f.dir, testKey())
			replaced := f.replaceDuringProbe(func() error {
				if err := os.Remove(path); err != nil {
					return err
				}
				l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: rep.launchID}
				if res, err := New(f.dir, Options{}).Reserve(context.Background(), testKey(), l); err != nil || res.State != Fresh {
					return errors.New("the replacing Reserve was not fresh")
				}
				agePath(t, path)
				return nil
			})

			res, err := f.stop()

			after := replaced()
			assertStop(t, res, err, OutcomeUnknown, reasonChanged)
			f.assertNothingDone(after)
			f.assertNoLeak(res, err)
		})
	}
}

// The replacement here is the same confirmed record in every byte but its
// generation (same launch ID, schema, status, placement and evidence), so only
// the generation comparison of the locked re-check can tell it from the run that
// was probed. The Reserve replacements above also flip the status. The swap
// happens in the classifier's read (1) or in the final revalidation read (2): the
// latter is caught only because the locked re-check runs after that read.
func TestStop_AGenerationOnlyReplacementDuringAnyCoreReadIsNeverKilled(t *testing.T) {
	for _, read := range []struct {
		name string
		nth  int
	}{{"the classifier's read", 1}, {"the final revalidation read", 2}} {
		t.Run(read.name, func(t *testing.T) {
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			path := recordPath(t, f.dir, testKey())
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var swapped []byte
			replaced := f.replaceDuringRead(read.nth, func() error {
				swapped = []byte(strings.Replace(string(original), `"generation":"`+f.gen+`"`, `"generation":"`+genB+`"`, 1))
				if err := os.WriteFile(path, swapped, 0o600); err != nil {
					return err
				}
				agePath(t, path)
				return nil
			})

			res, err := f.stop()

			after := replaced()
			was, errWas := decodeRecord(original)
			now, errNow := decodeRecord(swapped)
			if errWas != nil || errNow != nil {
				t.Fatalf("the records do not decode: %v, %v", errWas, errNow)
			}
			if now.Status != StatusConfirmed || now.Generation != genB || now.LaunchID != was.LaunchID {
				t.Fatalf("the replacement is not a confirmed record of the same launch with the new generation: %+v", now)
			}
			now.Generation = was.Generation
			if now != was {
				t.Fatalf("the replacement differs in more than its generation: %+v vs %+v", now, was)
			}
			assertStop(t, res, err, OutcomeUnknown, reasonChanged)
			f.assertNothingDone(after)
			f.assertPinnedReads(2)
			f.assertNoLeak(res, err)
		})
	}
}

// The store-lock wait sits between the final Core read and the kill. When the
// clock shows the final observation older than maxObservationAge once the locked
// re-check returned, nothing is signaled; exactly at the bound still proceeds.
func TestStop_AFinalObservationOlderThanTheBoundAfterTheLockedRecheckIsNeverKilled(t *testing.T) {
	cases := []struct {
		name    string
		wait    time.Duration
		outcome Outcome
		reason  string
	}{
		{"exactly at the bound", maxObservationAge, OutcomeStopped, reasonStopKilled},
		{"one tick over the bound", maxObservationAge + 1, OutcomeUnknown, reasonStopStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			f.lockWait = tc.wait
			before := imageOf(t, f.dir)

			res, err := f.stop()

			assertStop(t, res, err, tc.outcome, tc.reason)
			f.assertPinnedReads(2)
			if tc.outcome == OutcomeStopped {
				before.assertSame(t, f.dir)
			} else {
				f.assertNothingDone(before)
			}
			f.assertNoLeak(res, err)
		})
	}
}

// The bound covers the final Core read itself: a read that answers and then takes
// longer than the bound to return is as old as a long lock wait, so nothing is
// signaled.
func TestStop_AFinalCoreReadSlowerThanTheBoundIsNeverKilled(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	now, reads := stopClock, 0
	f.s.seams.Now = func() time.Time { return now }
	f.onTerminalAt = func() {
		if reads++; reads == 2 {
			now = now.Add(maxObservationAge + 1)
		}
	}
	before := imageOf(t, f.dir)

	res, err := f.stop()

	assertStop(t, res, err, OutcomeUnknown, reasonStopStale)
	f.assertPinnedReads(2)
	f.assertNothingDone(before)
	f.assertNoLeak(res, err)
}

func TestStop_ARecordRemovedDuringTheProbeIsNeverKilled(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	path := recordPath(t, f.dir, testKey())
	f.onTerminalAt = func() { _ = os.Remove(path) }

	res, err := f.stop()

	assertStop(t, res, err, OutcomeUnknown, reasonChanged)
	f.assertNoKills()
	if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a record exists after the removed one was checked: %v", statErr)
	}
}

// The launch-process scan (a container probe that can take long) is the last
// thing the classifier reads. When Core's answer changes during it, the verdict
// is stale, so Stop reads the terminal and its process again on the same endpoint
// and kills nothing when they no longer match.
func TestStop_ACoreChangeDuringTheLaunchProcessScanIsNeverKilled(t *testing.T) {
	cases := []struct {
		name      string
		placement Placement
		world     world
		change    func(w *world)
		// reason is the expected one; empty means reasonStopRunChanged.
		reason string
	}{
		{"terminal replaced: another name", containerPlacement, healthyWorld(), func(w *world) { w.term.Name = "7-refine" }, ""},
		{"terminal replaced: another created_ms", containerPlacement, healthyWorld(), func(w *world) { w.term.CreatedMs++ }, ""},
		{"terminal pid changed", containerPlacement, healthyWorld(), func(w *world) { w.term.Pid++ }, ""},
		{"terminal no longer live", containerPlacement, healthyWorld(), func(w *world) { w.term.State = "finished" }, ""},
		{"Core instance changed", containerPlacement, healthyWorld(), func(w *world) { w.host.Instance = "778:8000@" + testBootID }, ""},
		{"terminal process start changed", containerPlacement, healthyWorld(), func(w *world) { w.host.Start = "9001@" + testBootID }, ""},
		{"terminal process gone", containerPlacement, healthyWorld(), func(w *world) { w.envGone = true }, ""},
		{"terminal absent", containerPlacement, healthyWorld(), func(w *world) { w.core = herdr.Absent }, ""},
		{"Core unreachable", containerPlacement, healthyWorld(), func(w *world) { w.core = herdr.Unreachable }, reasonTerminalUnreadable},
		{"host run: terminal replaced", hostPlacement, hostWorld(), func(w *world) { w.term.CreatedMs++ }, ""},
		{"host run: Core unreachable", hostPlacement, hostWorld(), func(w *world) { w.core = herdr.Unreachable }, reasonTerminalUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopFixture(t, tc.world, tc.placement)
			scans := 0
			f.onLaunchScan = func() {
				if scans++; scans == 1 {
					tc.change(&f.check)
				}
			}
			before := imageOf(t, f.dir)

			res, err := f.stop()

			if scans == 0 {
				t.Fatal("the launch-process scan never ran")
			}
			want := tc.reason
			if want == "" {
				want = reasonStopRunChanged
			}
			assertStop(t, res, err, OutcomeUnknown, want)
			f.assertNothingDone(before)
			f.assertPinnedReads(2)
			f.assertNoLeak(res, err)
		})
	}
}

func TestStop_ACancelledContextAfterTheRecheckKillsNothing(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	before := imageOf(t, f.dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onTerminalAt = cancel

	res, err := f.s.Stop(ctx, f.handle)

	assertStop(t, res, err, OutcomeUnknown, reasonStopCancelled)
	f.assertNothingDone(before)
}

// ---- partial failures: the record is kept and nothing is claimed ----

func TestStop_AFailedKillIsUnknownAndNeverReachesTheLaunchKill(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	f.killErr = f.leaky()
	before := imageOf(t, f.dir)

	res, err := f.stop()

	assertStop(t, res, err, OutcomeUnknown, reasonStopKillFailed)
	if len(f.log.kills) != 1 {
		t.Errorf("Kill calls = %v, want exactly one", f.log.kills)
	}
	if len(f.log.launchKills) != 0 {
		t.Errorf("KillLaunch ran after a failed terminal kill: %v", f.log.launchKills)
	}
	before.assertSame(t, f.dir)
	f.assertNoLeak(res, err)
}

func TestStop_ALaunchKillFailureAfterTheTerminalKillIsUnknownWithAFixedBackstopReason(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	f.launchKillErr = f.leaky()
	before := imageOf(t, f.dir)

	res, err := f.stop()

	assertStop(t, res, err, OutcomeUnknown, reasonStopLaunchKillFailed)
	for _, backstop := range []string{"watchdog", "reap-orphans"} {
		if !strings.Contains(res.Reason, backstop) {
			t.Errorf("reason %q does not name the %s backstop", res.Reason, backstop)
		}
	}
	if len(f.log.kills) != 1 || len(f.log.launchKills) != 1 {
		t.Errorf("Kill calls = %v, KillLaunch calls = %v; want one of each", f.log.kills, f.log.launchKills)
	}
	before.assertSame(t, f.dir)
	f.assertNoLeak(res, err)
}

// The real killLaunch wrapper runs against a stub container runtime first on PATH
// (a temp directory; nothing real is reached) that logs the first four arguments
// of each call and answers with an empty process listing. A launch the watchdog
// already cleaned up has no process left, so the stop is complete, and nothing is
// signaled; a runtime that fails the probe leaves the launch unproven.
func TestStop_TheRealLaunchKillOnALaunchTheWatchdogAlreadyCleanedUp(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		outcome Outcome
		reason  string
	}{
		{"empty process listing", "exit 0", OutcomeStopped, reasonStopKilled},
		{"the runtime exits non-zero", "exit 1", OutcomeUnknown, reasonStopLaunchKillFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopFixture(t, healthyWorld(), containerPlacement)
			f.s.seams.KillLaunch = killLaunch
			bin, logPath := t.TempDir(), filepath.Join(t.TempDir(), "runtime.log")
			exectest.WriteExecutable(t, filepath.Join(bin, testRuntime),
				"#!/bin/sh\necho \"$1 $2 $3 $4\" >> "+exectest.ShellQuote(logPath)+"\n"+tc.body+"\n")
			t.Setenv("PATH", bin)
			before := imageOf(t, f.dir)

			res, err := f.stop()

			assertStop(t, res, err, tc.outcome, tc.reason)
			logged, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatalf("the stub runtime never ran: %v", readErr)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
				if line != "exec -u dev "+testContainer {
					t.Errorf("runtime call %q is not the launch probe: something was signaled", line)
				}
			}
			if len(f.log.kills) != 1 {
				t.Errorf("Kill calls = %v, want exactly one", f.log.kills)
			}
			before.assertSame(t, f.dir)
			f.assertNoLeak(res, err)
		})
	}
}

// ---- unset seams fail closed ----

// A store whose stop seams were never set gets the real ones. With PATH empty and
// HC_SOCKET on a path nothing serves, the real verification read cannot reach a
// Core, so the run is Unknown and nothing is signalled. Only the read seams are
// exercised here: the real kill seams are never reached (the real launch kill is
// covered above, the real terminal kill by the herdr package's own tests).
func TestStop_DefaultSeamsFailClosedWithoutAReachableCore(t *testing.T) {
	isolateStop(t)
	s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
	// herdrRun keeps the world's own fake seams for everything but the four stop
	// seams, which stay at their defaults (withDefaults), so Stop reads and kills
	// through the real herdr package.
	before := imageOf(t, dir)
	handle := wantHandle(generationOf(t, recordPath(t, dir, testKey())))

	res, err := s.Stop(context.Background(), handle)

	assertStop(t, res, err, OutcomeUnknown, reasonTerminalUnreadable)
	before.assertSame(t, dir)
}

// ---- a live confirmed run cannot be replaced through the store ----

// With the world still showing the run live, the store's own operations cannot
// take its key: Reserve and Lookup write nothing and are not Fresh, Confirm and
// Release are ErrNotOwned, and the record file and its generation are unchanged.
// A stop never needs to hold the lock across its kill because of this.
func TestStop_ALiveConfirmedRunCannotBeReplacedThroughTheStoreOperations(t *testing.T) {
	f := newStopFixture(t, healthyWorld(), containerPlacement)
	k := testKey()
	path := recordPath(t, f.dir, k)
	before := imageOf(t, f.dir)
	ctx := context.Background()

	reserved, err := f.s.Reserve(ctx, k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID})
	if err != nil || reserved.State == Fresh || reserved.State != Active || reserved.Record.Generation != "" {
		t.Errorf("Reserve over a live run = %v (generation %q), %v; want active, not fresh, with no generation", reserved.State, reserved.Record.Generation, err)
	}
	looked, err := f.s.Lookup(ctx, k)
	if err != nil || looked.State != Active || looked.Verdict != VerdictVerified || looked.Record.Generation != "" {
		t.Errorf("Lookup of a live run = %v/%v, %v; want active and verified with no generation", looked.State, looked.Verdict, err)
	}
	for _, id := range []string{testLaunchID, otherLaunchID} {
		for _, gen := range []string{f.gen, testGeneration} {
			if err := f.s.Confirm(k, id, gen, containerPlacement); !errors.Is(err, ErrNotOwned) {
				t.Errorf("Confirm(launch %q) = %v, want ErrNotOwned", id, err)
			}
			if err := f.s.Release(k, id, gen); !errors.Is(err, ErrNotOwned) {
				t.Errorf("Release(launch %q) = %v, want ErrNotOwned", id, err)
			}
		}
	}

	before.assertSame(t, f.dir)
	if got := generationOf(t, path); got != f.gen {
		t.Errorf("the record's generation changed to %q", got)
	}
	if len(f.log.kills) != 0 || len(f.log.launchKills) != 0 {
		t.Errorf("a store operation signalled something: Kill %v, KillLaunch %v", f.log.kills, f.log.launchKills)
	}
}
