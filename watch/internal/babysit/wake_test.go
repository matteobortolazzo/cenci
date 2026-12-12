package babysit

// #1712: the supervisor's wait between ticks. These tests drive the real Run
// loop through ciCapEnv (ci_cap_lifecycle_test.go: a per-tick pr view/checks
// queue, a recording sleep stub) with three more seams: a fake clock that the
// sleep stub advances and waitNow reads (without it the wait loop never ends),
// the host settings Run reads after its lock, and the marker poll interval. The
// PR probe is the one `gh api graphql` call whose query reads
// statusCheckRollup; it is answered from a per-call script. The time between two
// pr views is the wait the supervisor actually did, since no gh call advances
// the clock.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var wakeT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// probeBody renders the probe's GraphQL answer for an open PR.
func probeBody(head, rollup, mergeState string, comments, reviews int) string {
	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":%q,"mergeable":"MERGEABLE","mergeStateStatus":%q,"comments":{"totalCount":%d},"reviews":{"totalCount":%d},"commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":%q}}}]}}}}}`,
		head, mergeState, comments, reviews, rollup)
}

// probeUnchanged is the answer for head-a, green, clean, no comments.
var probeUnchanged = probeBody("head-a", "SUCCESS", "CLEAN", 0, 0)

type wakeEnv struct {
	*ciCapEnv
	now time.Time
	// tickAt[k] is the clock at pr view k+1: the start of tick k+1.
	tickAt []time.Time
	// probeAt[k] is the clock at probe call k+1; probeArgs its argv.
	probeAt   []time.Time
	probeArgs [][]string
	// answer serves probe call n (1-based); nil serves probeUnchanged.
	answer func(n int) (string, error)
	// onSleep runs after every sleep, with the clock already advanced.
	onSleep func()
	// onChecks runs when tick k reads its checks.
	onChecks func(tick int)
}

func newWakeEnv(t *testing.T, settings hostSettings, poll time.Duration, steps ...ciCapStep) *wakeEnv {
	t.Helper()
	e := &wakeEnv{ciCapEnv: newCICapEnv(t, steps...), now: wakeT0}
	inner := execGh
	originalNow, originalSettings, originalPoll, originalOwned := waitNow, loadHostSettings, wakePollInterval, processOwned
	t.Cleanup(func() {
		waitNow, loadHostSettings, wakePollInterval, processOwned = originalNow, originalSettings, originalPoll, originalOwned
	})
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 2 && args[0] == "api" && args[1] == "graphql" && slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "statusCheckRollup") }) {
			e.probeAt = append(e.probeAt, e.now)
			e.probeArgs = append(e.probeArgs, args)
			if e.answer == nil {
				return probeUnchanged, "", nil
			}
			out, err := e.answer(len(e.probeAt))
			if err != nil {
				return out, "gh: probe failed", err
			}
			return out, "", nil
		}
		if len(args) > 1 && args[0] == "pr" && args[1] == "view" {
			e.tickAt = append(e.tickAt, e.now)
		}
		if len(args) > 1 && args[0] == "pr" && args[1] == "checks" && e.onChecks != nil {
			e.onChecks(e.viewN)
		}
		return inner(args...)
	}
	sleep = func(d time.Duration) {
		e.sleeps = append(e.sleeps, d)
		e.now = e.now.Add(d)
		if e.onSleep != nil {
			e.onSleep()
		}
	}
	waitNow = func() time.Time { return e.now }
	loadHostSettings = func(time.Duration) (hostSettings, []string) { return settings, nil }
	wakePollInterval = poll
	processOwned = func(pid int, pr string) bool { return pid == os.Getpid() && pr == "42" }
	return e
}

// waited is the time the supervisor waited after tick k (1-based).
func (e *wakeEnv) waited(k int) time.Duration {
	e.t.Helper()
	if len(e.tickAt) <= k {
		e.t.Fatalf("no tick %d after tick %d: only %d ticks ran", k+1, k, len(e.tickAt))
	}
	return e.tickAt[k].Sub(e.tickAt[k-1])
}

// probesDuring counts the probe calls made while waiting after tick k.
func (e *wakeEnv) probesDuring(k int) int {
	n := 0
	for _, at := range e.probeAt {
		if !at.Before(e.tickAt[k-1]) && (len(e.tickAt) <= k || !at.After(e.tickAt[k])) {
			n++
		}
	}
	return n
}

func (e *wakeEnv) markerPath() string { return wakeMarkerPath(e.path) }

var probeOn = hostSettings{ceiling: time.Hour, probe: 2 * time.Minute}

// P11/P17: a change the probe sees during a backed-off sleep ends the sleep and
// the next full tick runs at once. Each probed field wakes the loop: head SHA,
// check rollup, merge state and the comment and review counts. The first probe,
// as the sleep starts, is the baseline; the change shows on the third (at 4m), so
// the 16m wait lasts 4m.
func TestWake_APRChangeDuringBackoffWakesTheLoop(t *testing.T) {
	for _, tc := range []struct{ name, changed string }{
		{"head SHA", probeBody("head-b", "SUCCESS", "CLEAN", 0, 0)},
		{"check rollup", probeBody("head-a", "FAILURE", "CLEAN", 0, 0)},
		{"merge state", probeBody("head-a", "SUCCESS", "BEHIND", 0, 0)},
		{"comment count", probeBody("head-a", "SUCCESS", "CLEAN", 1, 0)},
		{"review count", probeBody("head-a", "SUCCESS", "CLEAN", 0, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWakeEnv(t, probeOn, wakePollPeriod,
				ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), // tick 1: quiet, backs off to 16m
				ciCapMerged(), // tick 2: run by the probe
			)
			e.seed(State{CurrentDelaySeconds: 480, Status: "running", CIStatus: ciStatusGreen})
			e.answer = func(n int) (string, error) {
				if n >= 3 {
					return tc.changed, nil
				}
				return probeUnchanged, nil
			}

			done := captureAllStdout(t)
			err := e.run()
			out := done()
			if err != nil {
				t.Fatalf("Run: %v", err)
			}

			if e.viewN != 2 {
				t.Fatalf("ticks = %d, want 2", e.viewN)
			}
			if got := e.after(1).CurrentDelaySeconds; got != 960 {
				t.Errorf("currentDelaySeconds after tick 1 = %d, want 960 (the quiet doubling)", got)
			}
			if got := e.waited(1); got != 4*time.Minute {
				t.Errorf("waited %s after tick 1, want 4m: the change seen by the probe at 4m must end the 16m sleep", got)
			}
			if got := e.probesDuring(1); got != 3 {
				t.Errorf("probes during the wait = %d, want 3 (baseline at 0, then 2m and 4m)", got)
			}
			if !strings.Contains(out, "PR #42 changed while waiting (head, checks, mergeability or comments); checking now.") {
				t.Errorf("stdout lacks the probe wake line:\n%s", out)
			}
			e.requireStateRemoved()
		})
	}
}

// P11: the probe is one gh call through execGh, a GraphQL query for this PR in
// this repository that reads the fields the fingerprint compares.
func TestWake_ProbeIsOneGraphQLCallForThePR(t *testing.T) {
	e := newWakeEnv(t, probeOn, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 120, Status: "running", CIStatus: ciStatusGreen})
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(e.probeArgs) == 0 {
		t.Fatal("no probe call was made during a 4m wait with a 2m probe")
	}
	args := strings.Join(e.probeArgs[0], " ")
	for _, want := range []string{"owner=o", "name=r", "number=42", "headRefOid", "mergeable", "mergeStateStatus", "comments{totalCount}", "reviews{totalCount}", "statusCheckRollup{state}"} {
		if !strings.Contains(args, want) {
			t.Errorf("probe argv lacks %q: %s", want, args)
		}
	}
}

// P17/P11: an unchanged PR sleeps the full delay, probing once per interval: the
// baseline as the sleep starts, then at 2m, 4m and 6m of an 8m wait.
func TestWake_UnchangedPRSleepsTheFullDelay(t *testing.T) {
	e := newWakeEnv(t, probeOn, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := e.waited(1); got != 8*time.Minute {
		t.Errorf("waited %s, want the full 8m", got)
	}
	if got := e.probesDuring(1); got != 4 {
		t.Errorf("probes = %d, want 4 (0, 2m, 4m, 6m)", got)
	}
	for _, d := range e.sleeps {
		if d > wakePollPeriod {
			t.Errorf("one sleep step lasted %s, longer than the %s marker poll", d, wakePollPeriod)
		}
	}
}

// P12: with the probe off the supervisor makes no probe call and sleeps the full
// delay, still polling for a wake marker.
func TestWake_ProbeOffMakesNoProbeCall(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(e.probeAt) != 0 {
		t.Errorf("probe calls = %d, want 0 with babysit.probeInterval off", len(e.probeAt))
	}
	if got := e.waited(1); got != 8*time.Minute {
		t.Errorf("waited %s, want the full 8m", got)
	}
}

// With the probe off and no marker polling (TestMain's pin), a wait is exactly
// one sleep of the delay: the existing fixtures' sleep counts stay valid.
func TestWake_NoPollAndNoProbeIsOneSleep(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, 0,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(e.sleeps, []time.Duration{8 * time.Minute}) {
		t.Errorf("sleeps = %v, want exactly [8m]", e.sleeps)
	}
}

// P13: a failed probe never ends the sleep and never changes
// currentDelaySeconds, and the log gets one line per run of consecutive
// failures. Probes 1-2 fail (one run), 3 succeeds and becomes the baseline
// (the baseline probe failed, so it does not wake), 4-5 fail (a second run; one
// a GraphQL null pull request), 6 succeeds unchanged.
func TestWake_FailingProbeDoesNotWake(t *testing.T) {
	e := newWakeEnv(t, probeOn, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 360, Status: "running", CIStatus: ciStatusGreen})
	e.answer = func(n int) (string, error) {
		switch n {
		case 1, 2, 4:
			return "", errors.New("exit status 1")
		case 5:
			return `{"data":{"repository":{"pullRequest":null}}}`, nil
		}
		return probeBody("head-b", "SUCCESS", "CLEAN", 0, 0), nil
	}

	done := captureStderr(t)
	err := e.run()
	errOut := done()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := e.waited(1); got != 12*time.Minute {
		t.Errorf("waited %s, want the full 12m: no failed probe may end the sleep", got)
	}
	if got := e.probesDuring(1); got != 6 {
		t.Errorf("probes = %d, want 6", got)
	}
	if got := e.after(1).CurrentDelaySeconds; got != 720 {
		t.Errorf("currentDelaySeconds = %d, want 720: a failed probe changes no delay", got)
	}
	var failLines []string
	for _, line := range strings.Split(errOut, "\n") {
		if strings.Contains(line, "PR probe failed") {
			failLines = append(failLines, line)
		}
	}
	if len(failLines) != 2 {
		t.Fatalf("probe failure lines = %d, want 2 (one per failure run):\n%s", len(failLines), errOut)
	}
	if !strings.HasPrefix(failLines[0], "babysit: PR #42: PR probe failed (class=command): ") ||
		!strings.HasSuffix(failLines[0], "; the wait continues to the scheduled check (logged once until a probe succeeds)") {
		t.Errorf("failure line = %q", failLines[0])
	}
}

// P14/P17: `cenci babysit wake` during a sleep ends it within one marker poll
// and a full tick runs. The marker is written through Wake itself, 61s into an
// 8m wait, so the tick starts at the next 5s poll; the marker is consumed.
func TestWake_MarkerWakesTheLoopWithinOnePoll(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	var wokeAt time.Time
	e.onSleep = func() {
		if wokeAt.IsZero() && len(e.tickAt) == 1 && e.now.Sub(e.tickAt[0]) >= 61*time.Second {
			wokeAt = e.now
			if err := Wake("42", e.dir); err != nil {
				t.Errorf("Wake during the sleep: %v", err)
			}
		}
	}

	done := captureAllStdout(t)
	err := e.run()
	out := done()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if wokeAt.IsZero() {
		t.Fatal("the fixture never called Wake")
	}
	if e.viewN != 2 {
		t.Fatalf("ticks = %d, want 2", e.viewN)
	}
	if lag := e.tickAt[1].Sub(wokeAt); lag > wakePollPeriod {
		t.Errorf("tick 2 started %s after the wake, want at most one %s poll (P14 bounds it at 10s)", lag, wakePollPeriod)
	}
	if e.waited(1) >= 8*time.Minute {
		t.Errorf("waited %s: the wake did not end the sleep", e.waited(1))
	}
	if _, err := os.Lstat(e.markerPath()); !os.IsNotExist(err) {
		t.Errorf("wake marker still present after the woken tick (lstat err = %v)", err)
	}
	if !strings.Contains(out, "PR #42: woken by cenci babysit wake; checking now.") {
		t.Errorf("stdout lacks the wake line:\n%s", out)
	}
}

// P32: a marker left before a tick, and one written while a tick runs, are
// removed by that tick's start and the sleep's start: neither causes a second,
// immediate tick, so the wait lasts the full delay.
func TestWake_MarkerWrittenDuringATickCausesNoSecondTick(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	if err := os.WriteFile(e.markerPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var leftAtTickStart bool
	e.onChecks = func(tick int) {
		if tick != 1 {
			return
		}
		_, err := os.Lstat(e.markerPath())
		leftAtTickStart = err == nil
		if err := os.WriteFile(e.markerPath(), nil, 0o600); err != nil {
			t.Errorf("write marker mid-tick: %v", err)
		}
	}
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if leftAtTickStart {
		t.Error("the marker left before tick 1 was still there mid-tick: the tick start must remove it")
	}
	if e.viewN != 2 {
		t.Fatalf("ticks = %d, want 2", e.viewN)
	}
	if got := e.waited(1); got != 8*time.Minute {
		t.Errorf("waited %s, want the full 8m: a marker served by a tick must not wake the next wait", got)
	}
}

// P36: a sleep no longer than the probe interval runs no probe (a 2m wait with
// a 2m probe), and `--once` never probes and records no next check or probe
// interval, though it records wakeSupport after its lock.
func TestWake_ShortSleepAndOnceRunNoProbe(t *testing.T) {
	t.Run("sleep equal to the probe interval", func(t *testing.T) {
		e := newWakeEnv(t, probeOn, wakePollPeriod,
			ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
			ciCapMerged(),
		)
		e.seed(State{CurrentDelaySeconds: 60, Status: "running", CIStatus: ciStatusGreen})
		if err := e.run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := e.waited(1); got != 2*time.Minute {
			t.Errorf("waited %s, want 2m", got)
		}
		if len(e.probeAt) != 0 {
			t.Errorf("probe calls = %d, want 0 for a sleep no longer than the probe interval", len(e.probeAt))
		}
	})
	t.Run("--once", func(t *testing.T) {
		e := newWakeEnv(t, probeOn, wakePollPeriod,
			ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		)
		e.seed(State{CurrentDelaySeconds: 1200, Status: "running", CIStatus: ciStatusGreen, NextCheckAt: wakeT0.Add(-time.Hour), ProbeIntervalSeconds: 300})
		if err := Run(e.opts(true)); err != nil {
			t.Fatalf("Run --once: %v", err)
		}
		if len(e.probeAt) != 0 || len(e.sleeps) != 0 {
			t.Errorf("probes = %d sleeps = %d, want 0 and 0 for --once", len(e.probeAt), len(e.sleeps))
		}
		s, err := readStateStrict(e.path)
		if err != nil {
			t.Fatal(err)
		}
		if !s.NextCheckAt.IsZero() || s.ProbeIntervalSeconds != 0 {
			t.Errorf("--once recorded nextCheckAt=%v probeIntervalSeconds=%d, want neither", s.NextCheckAt, s.ProbeIntervalSeconds)
		}
		if !s.WakeSupport {
			t.Error("--once did not record wakeSupport after its lock")
		}
	})
}

// P37: a tick the probe started that finds nothing actionable follows the quiet
// rule unchanged: the delay doubles from where it was.
func TestWake_ProbeTriggeredQuietTickDoublesTheDelay(t *testing.T) {
	e := newWakeEnv(t, probeOn, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), // tick 1: quiet, 8m
		ciCapTickOf(ciCapOpen("head-b"), ciCapGreen), // tick 2: run by the probe, quiet again
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 240, Status: "running", CIStatus: ciStatusGreen})
	e.answer = func(n int) (string, error) {
		if n >= 2 {
			return probeBody("head-b", "SUCCESS", "CLEAN", 0, 0), nil
		}
		return probeUnchanged, nil
	}
	if err := e.run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := e.waited(1); got != 2*time.Minute {
		t.Fatalf("waited %s after tick 1, want 2m (woken by the probe)", got)
	}
	if got := e.after(2).CurrentDelaySeconds; got != 960 {
		t.Errorf("currentDelaySeconds after the probe-started quiet tick = %d, want 960 (480 doubled)", got)
	}
	if got := e.waited(2); got != 16*time.Minute {
		t.Errorf("waited %s after tick 2, want the full 16m", got)
	}
}

// P10/P17: babysit.maxInterval replaces the 3,600-second ceiling at both backoff
// sites: the quiet tick and the failed tick. 2h lets the delay reach 7,200
// seconds; 30m caps it at 1,800.
func TestWake_MaxIntervalCapsBothBackoffSites(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ceiling time.Duration
		seed    int64
		step    ciCapStep
		want    int64
	}{
		{"quiet tick, 2h", 2 * time.Hour, 3600, ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), 7200},
		{"quiet tick, 30m", 30 * time.Minute, 1200, ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), 1800},
		{"failed tick, 2h", 2 * time.Hour, 3600, ciCapStep{view: ciCapOpen("head-a"), checksErr: errors.New("exit status 1")}, 7200},
		{"failed tick, 30m", 30 * time.Minute, 1200, ciCapStep{view: ciCapOpen("head-a"), checksErr: errors.New("exit status 1")}, 1800},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWakeEnv(t, hostSettings{ceiling: tc.ceiling}, 0, tc.step, ciCapMerged())
			e.seed(State{CurrentDelaySeconds: tc.seed, Status: "running", CIStatus: ciStatusGreen})
			if err := e.run(); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got := e.after(1).CurrentDelaySeconds; got != tc.want {
				t.Errorf("currentDelaySeconds = %d, want %d", got, tc.want)
			}
			if got := e.waited(1); got != time.Duration(tc.want)*time.Second {
				t.Errorf("waited %s, want %ds", got, tc.want)
			}
		})
	}
}

// P16: before every sleep the supervisor records nextCheckAt (when the
// scheduled tick runs) and probeIntervalSeconds, and after its lock
// wakeSupport: true, under those JSON names. With the probe off the interval is
// 0 and the key is absent.
func TestWake_StateRecordsNextCheckProbeIntervalAndWakeSupport(t *testing.T) {
	t.Run("probe on", func(t *testing.T) {
		e := newWakeEnv(t, probeOn, 0,
			ciCapStep{view: ciCapOpen("head-a"), checksErr: errors.New("exit status 1")}, // tick 1 fails: the error-branch sleep
			ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),                                // tick 2 quiet
			ciCapMerged(),
		)
		e.seed(State{CurrentDelaySeconds: 120, Status: "running", CIStatus: ciStatusGreen})
		if err := e.run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !e.after(0).WakeSupport {
			t.Error("the eager save after the lock lacks wakeSupport")
		}
		for k, delay := range map[int]time.Duration{1: 240 * time.Second, 2: 480 * time.Second} {
			s := e.after(k)
			if want := e.tickAt[k-1].Add(delay); !s.NextCheckAt.Equal(want) {
				t.Errorf("after tick %d: nextCheckAt = %v, want %v", k, s.NextCheckAt, want)
			}
			if s.ProbeIntervalSeconds != 120 || !s.WakeSupport {
				t.Errorf("after tick %d: probeIntervalSeconds=%d wakeSupport=%v, want 120 and true", k, s.ProbeIntervalSeconds, s.WakeSupport)
			}
		}
	})
	t.Run("JSON names, probe off", func(t *testing.T) {
		e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, 0,
			ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
			ciCapMerged(),
		)
		e.seed(State{CurrentDelaySeconds: 120, Status: "running", CIStatus: ciStatusGreen})
		var raw map[string]json.RawMessage
		e.onSleep = func() {
			b, err := os.ReadFile(e.path)
			if err != nil {
				t.Errorf("read state during the sleep: %v", err)
				return
			}
			if err := json.Unmarshal(b, &raw); err != nil {
				t.Errorf("decode state: %v", err)
			}
		}
		if err := e.run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if string(raw["wakeSupport"]) != "true" {
			t.Errorf("wakeSupport = %s, want true", raw["wakeSupport"])
		}
		var next time.Time
		if err := json.Unmarshal(raw["nextCheckAt"], &next); err != nil || !next.Equal(wakeT0.Add(4*time.Minute)) {
			t.Errorf("nextCheckAt = %s (err %v), want %v", raw["nextCheckAt"], err, wakeT0.Add(4*time.Minute))
		}
		if v, ok := raw["probeIntervalSeconds"]; ok {
			t.Errorf("probeIntervalSeconds = %s, want the key absent when the probe is off", v)
		}
	})
	t.Run("absent until set", func(t *testing.T) {
		b, err := json.Marshal(State{})
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"nextCheckAt", "probeIntervalSeconds", "wakeSupport"} {
			if strings.Contains(string(b), `"`+key+`"`) {
				t.Errorf("a zero State serializes %q: the new fields must be additive", key)
			}
		}
	})
}

// P15: the quiet line says what ends the wait early: the probe interval and
// `cenci babysit wake <pr>` with the probe on, probe off and the command with
// it off.
func TestWake_QuietLineNamesWhatEndsTheWait(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings hostSettings
		want     string
	}{
		{"probe on", probeOn, "PR #42 quiet — no new actionable work. Next check in ~2m (backing off); a PR change ends the wait early (probe every 2m), or run cenci babysit wake 42.\n"},
		{"probe off", hostSettings{ceiling: time.Hour}, "PR #42 quiet — no new actionable work. Next check in ~2m (backing off; probe off) — run cenci babysit wake 42 to check now.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWakeEnv(t, tc.settings, 0,
				ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
				ciCapMerged(),
			)
			e.seed(State{CurrentDelaySeconds: 60, Status: "running", CIStatus: ciStatusGreen})
			done := captureAllStdout(t)
			err := e.run()
			out := done()
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("stdout lacks %q:\n%s", tc.want, out)
			}
		})
	}
}

// Run prints each host-settings fallback line once, prefixed with the PR, to
// the supervisor log (stderr).
func TestWake_RunLogsHostSettingsFallbackLines(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, 0,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen),
		ciCapMerged(),
	)
	loadHostSettings = func(time.Duration) (hostSettings, []string) {
		return hostSettings{ceiling: time.Hour}, []string{"line one", "line two"}
	}
	e.seed(State{CurrentDelaySeconds: 60, Status: "running", CIStatus: ciStatusGreen})
	done := captureStderr(t)
	err := e.run()
	errOut := done()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{"babysit: PR #42: line one\n", "babysit: PR #42: line two\n"} {
		if strings.Count(errOut, want) != 1 {
			t.Errorf("stderr has %q %d times, want once:\n%s", want, strings.Count(errOut, want), errOut)
		}
	}
}

// Only an absent marker means "no wake". A marker the poll cannot remove for any
// other reason (here a non-empty directory at the marker path, which os.Remove
// refuses with ENOTEMPTY for every user, root included) is not a wake: both
// waits run their full length, and the supervisor log gets exactly one line for
// the whole Run, however many 5s polls hit the failure, naming neither the state
// directory nor the marker path.
func TestWake_UnremovableMarkerIsNotAWakeAndLogsOnce(t *testing.T) {
	e := newWakeEnv(t, hostSettings{ceiling: time.Hour}, wakePollPeriod,
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), // tick 1: quiet, 4m
		ciCapTickOf(ciCapOpen("head-a"), ciCapGreen), // tick 2: quiet, 8m
		ciCapMerged(),
	)
	e.seed(State{CurrentDelaySeconds: 120, Status: "running", CIStatus: ciStatusGreen})
	if err := os.MkdirAll(filepath.Join(e.markerPath(), "occupied"), 0o700); err != nil {
		t.Fatal(err)
	}

	doneErr := captureStderr(t)
	doneOut := captureAllStdout(t)
	err := e.run()
	out := doneOut()
	errOut := doneErr()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if e.viewN != 3 {
		t.Fatalf("ticks = %d, want 3", e.viewN)
	}
	if got := e.waited(1); got != 4*time.Minute {
		t.Errorf("waited %s after tick 1, want the full 4m: a marker that cannot be removed is not a wake", got)
	}
	if got := e.waited(2); got != 8*time.Minute {
		t.Errorf("waited %s after tick 2, want the full 8m", got)
	}
	if strings.Contains(out, "woken by cenci babysit wake") {
		t.Errorf("stdout reports a wake for a marker that was never removed:\n%s", out)
	}
	var lines []string
	for _, line := range strings.Split(errOut, "\n") {
		if strings.Contains(line, "cannot remove wake marker") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("cannot-remove lines = %d, want exactly 1 for the whole Run:\n%s", len(lines), errOut)
	}
	const prefix = "babysit: PR #42: cannot remove wake marker: "
	if !strings.HasPrefix(lines[0], prefix) || len(lines[0]) == len(prefix) {
		t.Errorf("line = %q, want %q followed by the reason", lines[0], prefix+"<reason>")
	}
	if strings.Contains(lines[0], e.dir) || strings.Contains(lines[0], ".json.wake") {
		t.Errorf("line names the state path: %q", lines[0])
	}
}

// -- Wake ---------------------------------------------------------------------

type wakeCase struct {
	t    *testing.T
	dir  string
	path string
}

func newWakeCase(t *testing.T, owned bool) *wakeCase {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "")
	c := &wakeCase{t: t, dir: t.TempDir()}
	c.path = statePath(c.dir, "o/r", "42")
	originalGh, originalOwned := execGh, processOwned
	t.Cleanup(func() { execGh, processOwned = originalGh, originalOwned })
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		t.Errorf("unexpected gh call: %v", args)
		return "", "", errors.New("unexpected gh call")
	}
	processOwned = func(int, string) bool { return owned }
	return c
}

func (c *wakeCase) seed(s State) []byte {
	c.t.Helper()
	s.SchemaVersion, s.PR, s.Repo, s.Agent = stateSchemaVersion, "42", "o/r", "claude"
	if err := save(c.path, s); err != nil {
		c.t.Fatal(err)
	}
	b, err := os.ReadFile(c.path)
	if err != nil {
		c.t.Fatal(err)
	}
	return b
}

func (c *wakeCase) requireNoMarker() {
	c.t.Helper()
	if _, err := os.Lstat(wakeMarkerPath(c.path)); !os.IsNotExist(err) {
		c.t.Errorf("a refused wake left a marker (lstat err = %v)", err)
	}
}

// P14: a wake of a live supervisor that supports it writes only the marker, a
// 0600 regular file beside the state, and leaves the state byte-identical.
func TestWakeWritesOnlyTheMarker(t *testing.T) {
	c := newWakeCase(t, true)
	before := c.seed(State{PID: 4242, Status: "running", WakeSupport: true, CurrentDelaySeconds: 1920})
	done := captureAllStdout(t)
	err := Wake("#42", c.dir)
	out := done()
	if err != nil {
		t.Fatalf("Wake: %v", err)
	}
	info, err := os.Lstat(wakeMarkerPath(c.path))
	if err != nil {
		t.Fatalf("no marker after Wake: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Errorf("marker mode = %v, want a 0600 regular file", info.Mode())
	}
	after, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("Wake changed the state file:\nbefore %s\nafter  %s", before, after)
	}
	if !strings.HasSuffix(wakeMarkerPath(c.path), ".json.wake") {
		t.Errorf("marker path %q must not end in .json (state-dir scanners filter on it)", wakeMarkerPath(c.path))
	}
	if want := "Wake requested for PR #42: the supervisor ends its wait within 5s and runs a full check; a check already running counts.\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

// P14/P33: every refusal exits with an error and writes no marker. The order is
// sandbox, PR, no state, not running, no wakeSupport.
func TestWakeRefusals(t *testing.T) {
	t.Run("inside a sandbox", func(t *testing.T) {
		c := newWakeCase(t, true)
		c.seed(State{PID: 4242, Status: "running", WakeSupport: true})
		t.Setenv("CENCI_SANDBOX", "1")
		err := Wake("42", c.dir)
		if err == nil || !strings.Contains(err.Error(), "cenci babysit wake <pr> is host-only") {
			t.Errorf("err = %v, want the host-only refusal naming cenci babysit wake <pr>", err)
		}
		c.requireNoMarker()
	})
	t.Run("bad PR", func(t *testing.T) {
		c := newWakeCase(t, true)
		if err := Wake("0", c.dir); err == nil || !strings.Contains(err.Error(), "PR must be a positive integer") {
			t.Errorf("err = %v, want the PR refusal", err)
		}
	})
	t.Run("no state", func(t *testing.T) {
		c := newWakeCase(t, true)
		err := Wake("42", c.dir)
		if !errors.Is(err, ErrNoSupervisor) || err.Error() != "no supervisor found for PR #42" {
			t.Errorf("err = %v, want ErrNoSupervisor: no supervisor found for PR #42", err)
		}
		c.requireNoMarker()
	})
	t.Run("unreadable state", func(t *testing.T) {
		c := newWakeCase(t, true)
		if err := os.WriteFile(c.path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Wake("42", c.dir); !errors.Is(err, ErrStateUnreadable) {
			t.Errorf("err = %v, want ErrStateUnreadable", err)
		}
		c.requireNoMarker()
	})
	// Liveness is checked before wakeSupport (Q5): a stopped supervisor that also
	// lacks wakeSupport gets the not-running refusal, not the predates-wake one.
	for _, tc := range []struct {
		name        string
		pid         int
		owned       bool
		wakeSupport bool
	}{
		{"pid 0", 0, true, true},
		{"pid not owned", 4242, false, true},
		{"pid 0, no wakeSupport", 0, true, false},
		{"pid not owned, no wakeSupport", 4242, false, false},
	} {
		t.Run("not running, "+tc.name, func(t *testing.T) {
			c := newWakeCase(t, tc.owned)
			c.seed(State{PID: tc.pid, Status: "stopped", WakeSupport: tc.wakeSupport})
			want := "not woken: the supervisor for PR #42 is not running; nothing to wake (re-arm it with cenci babysit 42 --agent <claude|codex>)"
			if err := Wake("42", c.dir); err == nil || err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
			c.requireNoMarker()
		})
	}
	t.Run("supervisor predates wake", func(t *testing.T) {
		c := newWakeCase(t, true)
		c.seed(State{PID: 4242, Status: "running"})
		want := "not woken: the supervisor for PR #42 predates cenci babysit wake; it checks at its next scheduled tick"
		if err := Wake("42", c.dir); err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
		c.requireNoMarker()
	})
	t.Run("a symlink at the marker path is not followed", func(t *testing.T) {
		c := newWakeCase(t, true)
		c.seed(State{PID: 4242, Status: "running", WakeSupport: true})
		target := c.path + ".target"
		if err := os.Symlink(target, wakeMarkerPath(c.path)); err != nil {
			t.Fatal(err)
		}
		if err := Wake("42", c.dir); err == nil {
			t.Error("Wake followed a symlink at the marker path")
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Errorf("Wake created the symlink's target (lstat err = %v)", err)
		}
	})
	// O_NOFOLLOW does not catch a hard link: it is a regular file. The refusal
	// must come before any write, truncate or chmod, so the file it links to
	// keeps both its content and its mode.
	t.Run("a hard link at the marker path is refused and its target is untouched", func(t *testing.T) {
		c := newWakeCase(t, true)
		c.seed(State{PID: 4242, Status: "running", WakeSupport: true})
		victim := filepath.Join(c.dir, "victim")
		const content = "not a wake marker"
		const mode = os.FileMode(0o640)
		if err := os.WriteFile(victim, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(victim, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(victim, wakeMarkerPath(c.path)); err != nil {
			t.Fatal(err)
		}
		if err := Wake("42", c.dir); err == nil {
			t.Error("Wake wrote through a hard link at the marker path")
		}
		got, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != content {
			t.Errorf("victim content = %q, want %q: the marker write truncated the linked file", got, content)
		}
		info, err := os.Stat(victim)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("victim mode = %v, want %v: the marker write changed the linked file's mode", info.Mode().Perm(), mode)
		}
	})
}
