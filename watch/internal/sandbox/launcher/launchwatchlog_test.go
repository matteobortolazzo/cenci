package launcher

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #1884 fix round: the detached watchdog has no terminal, so its Notes and
// Errors go to a bounded per-launch log under the user state directory, a
// failed kill is retried with backoff, and a final failure leaves a marker that
// `cenci sandbox reap-orphans` reports.

func goneOwner(w LaunchWatch) LaunchWatch {
	w.Start = "1" // never the real start: the owner counts as gone at once
	return w
}

func watchTestLaunch() LaunchWatch {
	return LaunchWatch{Runtime: "docker", Container: watchContainer, LaunchID: watchL1, PID: os.Getpid(), Start: "1"}
}

func TestRunWatchLaunch_RetriesThenRecordsTheOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failures   int // kill attempts that fail before one succeeds
		wantCalls  int
		wantMarker bool
	}{
		{"first attempt succeeds", 0, 1, false},
		{"a transient failure is retried", 1, 2, false},
		{"every attempt fails", 99, watchAttempts, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			calls := 0
			var slept []time.Duration
			opts := WatchOptions{
				Probe: func(int) (string, bool) { return "", false },
				Kill: func(_ context.Context, _, _, _ string, _ time.Duration, stdout, _ io.Writer) error {
					calls++
					_, _ = io.WriteString(stdout, "Note: attempt\n")
					if calls <= tc.failures {
						return errors.New("runtime unavailable")
					}
					return nil
				},
				Sleep: func(_ context.Context, d time.Duration) { slept = append(slept, d) },
			}

			err := RunWatchLaunch(context.Background(), goneOwner(watchTestLaunch()), opts)

			if (err != nil) != tc.wantMarker {
				t.Fatalf("RunWatchLaunch err = %v", err)
			}
			if calls != tc.wantCalls || len(slept) != tc.wantCalls-1 {
				t.Fatalf("kill attempts = %d with %d backoffs, want %d", calls, len(slept), tc.wantCalls)
			}
			dir := filepath.Join(state, "cenci", "launch-watch")
			_, markErr := os.Stat(filepath.Join(dir, watchL1+".failed"))
			if (markErr == nil) != tc.wantMarker {
				t.Fatalf("failure marker present = %v, want %v", markErr == nil, tc.wantMarker)
			}
			logPath := filepath.Join(dir, watchL1+".log")
			info, logErr := os.Stat(logPath)
			if (logErr == nil) != tc.wantMarker {
				t.Fatalf("log kept = %v, want %v (a clean run removes its log)", logErr == nil, tc.wantMarker)
			}
			if tc.wantMarker {
				if info.Mode().Perm() != 0o600 {
					t.Errorf("log mode = %v, want 0600", info.Mode().Perm())
				}
				data, _ := os.ReadFile(logPath)
				if !strings.Contains(string(data), "runtime unavailable") || !strings.Contains(string(data), "Note: attempt") {
					t.Errorf("log = %q, want the kill's Notes and the error", data)
				}
				var out bytes.Buffer
				ReportWatchFailures(&out, time.Now())
				if !strings.Contains(out.String(), "Note: the launch watchdog could not stop launch "+watchL1) {
					t.Errorf("reap report = %q", out.String())
				}
			}
		})
	}
}

// The log never grows past its cap, whatever the kill writes.
func TestRunWatchLaunch_LogIsBounded(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	opts := WatchOptions{
		Probe: func(int) (string, bool) { return "", false },
		Kill: func(_ context.Context, _, _, _ string, _ time.Duration, stdout, _ io.Writer) error {
			_, _ = io.WriteString(stdout, strings.Repeat("x", 3*maxWatchLogBytes))
			return errors.New("boom")
		},
		Sleep: func(context.Context, time.Duration) {},
	}
	_ = RunWatchLaunch(context.Background(), goneOwner(watchTestLaunch()), opts)
	info, err := os.Stat(filepath.Join(state, "cenci", "launch-watch", watchL1+".log"))
	if err != nil || info.Size() > maxWatchLogBytes {
		t.Fatalf("log size = %v (err %v), want at most %d", info, err, maxWatchLogBytes)
	}
}

// An untrusted state directory gets nothing written, and the kill still runs.
func TestRunWatchLaunch_UntrustedStateDirIsNotWritten(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if err := os.MkdirAll(filepath.Join(state, "cenci"), 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(state, "cenci", "launch-watch")); err != nil {
		t.Fatal(err)
	}
	killed := false
	opts := WatchOptions{
		Probe: func(int) (string, bool) { return "", false },
		Kill: func(context.Context, string, string, string, time.Duration, io.Writer, io.Writer) error {
			killed = true
			return errors.New("boom")
		},
		Sleep: func(context.Context, time.Duration) {},
	}
	_ = RunWatchLaunch(context.Background(), goneOwner(watchTestLaunch()), opts)
	if !killed {
		t.Fatal("the kill did not run")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote through a symlinked state dir: %v", entries)
	}
}

// Stopped before the launch ended (SIGTERM while waiting): no kill, no marker.
func TestRunWatchLaunch_CancelledWhileWaitingLeavesNoMarker(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opts := WatchOptions{
		Probe: func(int) (string, bool) { return "1", true },
		Kill: func(context.Context, string, string, string, time.Duration, io.Writer, io.Writer) error {
			t.Fatal("killed after a cancel")
			return nil
		},
	}
	_ = RunWatchLaunch(ctx, watchTestLaunch(), opts)
	if _, err := os.Stat(filepath.Join(state, "cenci", "launch-watch", watchL1+".failed")); err == nil {
		t.Fatal("a cancelled watch left a failure marker")
	}
}

// Markers older than a week are pruned with their logs, and not reported.
func TestReportWatchFailures_PrunesOldMarkers(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	dir := filepath.Join(state, "cenci", "launch-watch")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{watchL1 + ".failed", watchL1 + ".log"} {
		path := filepath.Join(dir, f)
		if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-8 * 24 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	ReportWatchFailures(&out, time.Now())
	if out.Len() != 0 {
		t.Errorf("reported a pruned marker: %q", out.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("old files kept: %v", entries)
	}
}
