package babysit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// intervalArg is the value after --interval in the supervisor argv an arm started.
func intervalArg(t *testing.T, argv []string) string {
	t.Helper()
	for i, a := range argv {
		if a == "--interval" && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	t.Fatalf("supervisor argv has no --interval value: %q", argv)
	return ""
}

// The interval is clamped to [1m, 1h] before anything uses it, so the supervisor
// the arm starts is handed the clamped value, not the one the caller passed.
func TestArmHandsTheSupervisorTheClampedInterval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		want     string
	}{
		{"below the floor", 30 * time.Second, "1m0s"},
		{"above the ceiling", 2 * time.Hour, "1h0m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			var argv []string
			startSupervisor = func(cmd *exec.Cmd) error {
				e.started.Add(1)
				argv = cmd.Args
				return nil
			}
			o := e.opts()
			o.Interval = tc.interval

			if res, err := Arm(o); err != nil || res.Outcome != OutcomeConfirmed {
				t.Fatalf("Arm = %+v, %v; want confirmed", res, err)
			}
			if got := intervalArg(t, argv); got != tc.want {
				t.Errorf("supervisor --interval = %q, want %q", got, tc.want)
			}
		})
	}
}

// An unsupported agent and a non-numeric PR are refused before the repository is
// looked up, the state directory is created or a supervisor is started.
func TestRunRefusesBeforeAnySideEffect(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts func(o Options) Options
		want string
	}{
		{"disabled agent", func(o Options) Options { o.Agent = "opencode"; return o }, sandbox.AgentDisabledReason("opencode")},
		{"non-numeric PR", func(o Options) Options { o.PR = "abc"; return o }, "PR must be a number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			ghCalls := 0
			inner := execGh
			execGh = func(args ...string) (string, string, error) {
				ghCalls++
				return inner(args...)
			}

			err := Run(tc.opts(e.opts()))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Run error = %v, want exactly %q", err, tc.want)
			}
			if ghCalls != 0 {
				t.Errorf("gh was called %d times before the refusal, want none", ghCalls)
			}
			if _, statErr := os.Stat(e.dir); !os.IsNotExist(statErr) {
				t.Errorf("state directory after the refusal: stat err = %v, want it not created", statErr)
			}
			if n := e.started.Load(); n != 0 {
				t.Errorf("supervisors started = %d, want 0", n)
			}
		})
	}
}

// --once never uses the arm record: it takes the PR's lock exclusively, refuses
// when the lock is already held, and gives the lock back when it fails after
// taking it.
func TestOnceLockScope(t *testing.T) {
	once := func(e *armEnv) Options {
		o := e.opts()
		o.Once = true
		return o
	}
	lockOf := func(e *armEnv) string { return statePath(e.dir, "o/r", "42") + ".lock" }

	t.Run("a held lock refuses and is left alone", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		held := []byte("424242\n")
		if err := os.WriteFile(lockOf(e), held, 0o600); err != nil {
			t.Fatal(err)
		}

		err := Run(once(e))
		if want := "supervisor already owns PR #42; stop it before using --once"; err == nil || err.Error() != want {
			t.Fatalf("Run error = %v, want %q", err, want)
		}
		got, readErr := os.ReadFile(lockOf(e))
		if readErr != nil || !bytes.Equal(got, held) {
			t.Errorf("lock after the refusal = %q, %v; want %q untouched", got, readErr, held)
		}
		if _, statErr := os.Stat(statePath(e.dir, "o/r", "42")); !os.IsNotExist(statErr) {
			t.Errorf("state file after the refusal: stat err = %v, want none written", statErr)
		}
	})

	t.Run("a failure after taking the lock removes it", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		path := statePath(e.dir, "o/r", "42")
		corrupt := []byte("{not a state file")
		if err := os.WriteFile(path, corrupt, 0o600); err != nil {
			t.Fatal(err)
		}

		err := Run(once(e))
		if err == nil || !strings.Contains(err.Error(), reasonStateUnreadable) || !strings.Contains(err.Error(), filepath.Base(path)) {
			t.Fatalf("Run error = %v, want the unreadable-state refusal naming the file", err)
		}
		if _, statErr := os.Stat(lockOf(e)); !os.IsNotExist(statErr) {
			t.Errorf("lock after the failed --once: stat err = %v, want it removed", statErr)
		}
		if got, readErr := os.ReadFile(path); readErr != nil || !bytes.Equal(got, corrupt) {
			t.Errorf("state file after the refusal = %q, %v; want it untouched", got, readErr)
		}
	})
}
