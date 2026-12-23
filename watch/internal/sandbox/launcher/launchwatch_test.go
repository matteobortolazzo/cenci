package launcher

import (
	"context"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc/windowproctest"
)

// #1884: the detached watchdog a Herdr launch starts before its attach. When the
// launcher process (which becomes the runtime client) is gone -- the terminal
// was closed, killed, or the agent exited -- it kills that launch, and only that
// launch, inside the container.

const (
	watchContainer = "claude-cenci-close"
	watchL1        = "dddddddddddddddddddddddddddddddd"
	watchL2        = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// startOwner starts a throwaway host process standing in for the launcher and
// returns it with its pid and recorded start (never the test's own pid,
// watch/docs/test-isolation.md).
func startOwner(t *testing.T) (*exec.Cmd, LaunchWatch) {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start owner: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	start, _ := capacity.ProbeProcess(cmd.Process.Pid)
	return cmd, LaunchWatch{Runtime: "docker", Container: watchContainer, LaunchID: watchL1, PID: cmd.Process.Pid, Start: start}
}

func runWatch(ctx context.Context, w LaunchWatch) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- WatchLaunch(ctx, w, WatchOptions{Interval: 10 * time.Millisecond, Probe: capacity.ProbeProcess}, io.Discard, io.Discard)
	}()
	return done
}

func awaitWatch(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("WatchLaunch did not return")
	}
	return nil
}

func TestWatchLaunch_OwnerGoneKillsOnlyItsLaunch(t *testing.T) {
	t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
	fakes := windowproctest.Install(t, windowproctest.Spec{Launches: map[string][]windowproctest.Proc{
		watchL1: {{PID: "101", Start: "1001", IgnoreTerm: true}, {PID: "102", Start: "1002"}},
		watchL2: {{PID: "201", Start: "2001"}},
	}})
	owner, w := startOwner(t)
	done := runWatch(context.Background(), w)

	// Still running: nothing may be signaled.
	time.Sleep(100 * time.Millisecond)
	if calls := fakes.Calls(t); len(calls) != 0 {
		t.Fatalf("runtime calls while the owner is alive: %q", calls)
	}

	_ = owner.Process.Kill()
	_ = owner.Wait()
	if err := awaitWatch(t, done); err != nil {
		t.Fatalf("WatchLaunch: %v", err)
	}

	calls := fakes.Calls(t)
	probe := "docker exec -u dev " + watchContainer + " sh -c " + windowproctest.LaunchProbeToken + " _ " + watchL1
	for _, want := range []string{probe, "docker exec -u root " + watchContainer + " kill -TERM 101",
		"docker exec -u root " + watchContainer + " kill -TERM 102", "docker exec -u root " + watchContainer + " kill -KILL 101"} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing %q in %q", want, calls)
		}
	}
	for _, c := range calls {
		if strings.Contains(c, watchL2) || strings.HasSuffix(c, " 201") {
			t.Errorf("the other launch in the same container was touched: %q", c)
		}
	}
}

func TestWatchLaunch_StopsWithoutKillingWhenCancelled(t *testing.T) {
	fakes := windowproctest.Install(t, windowproctest.Spec{Launches: map[string][]windowproctest.Proc{watchL1: {{PID: "101", Start: "1"}}}})
	_, w := startOwner(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := runWatch(ctx, w)
	cancel()
	if err := awaitWatch(t, done); err == nil {
		t.Fatal("WatchLaunch = nil after cancel, want the context error")
	}
	if calls := fakes.Calls(t); len(calls) != 0 {
		t.Fatalf("a cancelled watch signaled the launch: %q", calls)
	}
}

func TestWatchLaunch_RefusesInvalidInputBeforeAnyCall(t *testing.T) {
	valid := LaunchWatch{Runtime: "docker", Container: watchContainer, LaunchID: watchL1, PID: 4242, Start: "1"}
	for _, tc := range []struct {
		name string
		edit func(*LaunchWatch)
	}{
		{"runtime", func(w *LaunchWatch) { w.Runtime = "sh" }},
		{"container", func(w *LaunchWatch) { w.Container = "postgres" }},
		{"launch id", func(w *LaunchWatch) { w.LaunchID = "nothex" }},
		{"pid", func(w *LaunchWatch) { w.PID = 1 }},
		{"start", func(w *LaunchWatch) { w.Start = "12 34" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakes := windowproctest.Install(t, windowproctest.Spec{})
			w := valid
			tc.edit(&w)
			if err := WatchLaunch(context.Background(), w, WatchOptions{Probe: func(int) (string, bool) { return "", false }}, io.Discard, io.Discard); err == nil {
				t.Fatal("WatchLaunch accepted invalid input")
			}
			if calls := fakes.Calls(t); len(calls) != 0 {
				t.Fatalf("runtime calls for invalid input: %q", calls)
			}
		})
	}
}

// A reused pid (same pid, another start) counts as the owner being gone.
func TestWatchLaunch_ReusedPidCountsAsGone(t *testing.T) {
	t.Setenv("CENCI_SANDBOX_REAP_GRACE_SECS", "0")
	fakes := windowproctest.Install(t, windowproctest.Spec{Launches: map[string][]windowproctest.Proc{watchL1: {{PID: "101", Start: "1"}}}})
	_, w := startOwner(t)
	w.Start = strconv.Itoa(1) // not the owner's real start
	if err := awaitWatch(t, runWatch(context.Background(), w)); err != nil {
		t.Fatalf("WatchLaunch: %v", err)
	}
	if !slices.Contains(fakes.Calls(t), "docker exec -u root "+watchContainer+" kill -TERM 101") {
		t.Fatalf("calls = %q, want the launch killed", fakes.Calls(t))
	}
}
