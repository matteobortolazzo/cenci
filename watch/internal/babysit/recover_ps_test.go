package babysit

// #1936: the bounded `ps` command-line reader. No test runs the host's real `ps`: each one
// points psBinaries at a small POSIX shell script that stands in for it, so the argv, the
// environment, the caps and the timeout are checked the same way on every host. Every
// test that expects an error pairs it with a positive control (the same script shape that
// succeeds), so a script that cannot execute at all never passes for a guard.

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// writePS writes an executable stand-in `ps` with the given shell body into dir and
// returns its path.
func writePS(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "ps")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// useCandidates replaces the candidate `ps` binaries for the test.
func useCandidates(t *testing.T, candidates ...string) {
	t.Helper()
	original := psBinaries
	psBinaries = candidates
	t.Cleanup(func() { psBinaries = original })
}

// fakePS installs a stand-in `ps` with the given shell body as the only candidate binary
// and returns its path.
func fakePS(t *testing.T, body string) string {
	t.Helper()
	path := writePS(t, t.TempDir(), body)
	useCandidates(t, path)
	return path
}

// shortenPSTimeouts bounds the read at d plus d for the test.
func shortenPSTimeouts(t *testing.T, d time.Duration) {
	t.Helper()
	origTimeout, origDelay := psTimeout, psWaitDelay
	psTimeout, psWaitDelay = d, d
	t.Cleanup(func() { psTimeout, psWaitDelay = origTimeout, origDelay })
}

// requireOutput is the positive control: the installed script runs and its stdout is
// returned unchanged.
func requireOutput(t *testing.T, want string) {
	t.Helper()
	out, err := defaultPSCommandLine(4242)
	if err != nil {
		t.Fatalf("positive control: defaultPSCommandLine = %v, want nil (the fake ps must be runnable)", err)
	}
	if string(out) != want {
		t.Fatalf("positive control: output = %q, want %q", out, want)
	}
}

func TestPSCommandLineArgvIsFixed(t *testing.T) {
	got := psCommandLineArgv(4242)

	want := []string{"-o", "command=", "-p", "4242"}
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestPSCommandLineRunsTheFixedArgvAndReturnsStdoutOnly(t *testing.T) {
	fakePS(t, `printf '%s\n' "$@"; echo "LC_ALL=$LC_ALL"; echo noise >&2`)

	out, err := defaultPSCommandLine(4242)

	if err != nil {
		t.Fatalf("defaultPSCommandLine = %v, want nil", err)
	}
	want := "-o\ncommand=\n-p\n4242\nLC_ALL=C\n"
	if string(out) != want {
		t.Errorf("output = %q, want %q (the argv, the locale, and no stderr)", out, want)
	}
}

func TestPSCommandLineRunsNothingForANonPositivePID(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	fakePS(t, `echo ran > "`+marker+`"`)

	for _, pid := range []int{0, -1} {
		if out, err := defaultPSCommandLine(pid); err == nil {
			t.Errorf("defaultPSCommandLine(%d) = %q, want an error", pid, out)
		}
	}

	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run for a non-positive pid")
	}
	// Positive control: the same script does run for a real pid.
	if _, err := defaultPSCommandLine(4242); err != nil {
		t.Fatalf("positive control: defaultPSCommandLine = %v, want nil", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("positive control: the fake ps did not run for pid 4242: %v", err)
	}
}

func TestPSCommandLineFailsWhenPSFails(t *testing.T) {
	fakePS(t, `echo "cenci babysit 42"`)
	requireOutput(t, "cenci babysit 42\n")

	fakePS(t, `echo partial; exit 1`)

	if out, err := defaultPSCommandLine(4242); err == nil {
		t.Errorf("defaultPSCommandLine = %q, want an error for a non-zero exit", out)
	}
}

func TestPSCommandLineCapsTheOutput(t *testing.T) {
	// 11 bytes a line: 1,450 lines are 15,950 bytes, under the 16 KiB cap; 2,000 are over.
	const lines = `i=0; while [ $i -lt %d ]; do printf '0123456789\n'; i=$((i+1)); done`
	fakePS(t, strings.Replace(lines, "%d", "1450", 1))
	requireOutput(t, strings.Repeat("0123456789\n", 1450))

	fakePS(t, strings.Replace(lines, "%d", "2000", 1))

	if out, err := defaultPSCommandLine(4242); err == nil {
		t.Errorf("defaultPSCommandLine returned %d bytes without error, want an error past the cap", len(out))
	}
}

func TestPSCommandLineFailsWhenPSTimesOut(t *testing.T) {
	shortenPSTimeouts(t, 100*time.Millisecond)
	fakePS(t, `echo "cenci babysit 42"`)
	requireOutput(t, "cenci babysit 42\n")

	fakePS(t, `while :; do :; done`)
	start := time.Now()

	out, err := defaultPSCommandLine(4242)

	if err == nil {
		t.Errorf("defaultPSCommandLine = %q, want an error for a timeout", out)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the read took %v, want it bounded by the timeout", elapsed)
	}
}

// A `ps` that exits 0 while a background child keeps its stdout open must not hold the
// scan: only WaitDelay closes the pipe. Without it the read waits for the child (3s), so
// the assertion is the elapsed time, well under that.
func TestPSCommandLineIsBoundedWhenAChildHoldsThePipeOpen(t *testing.T) {
	shortenPSTimeouts(t, 200*time.Millisecond)
	fakePS(t, `echo "cenci babysit 42"`)
	requireOutput(t, "cenci babysit 42\n")

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	fakePS(t, `sleep 3 &
echo $! > "`+pidFile+`"
echo x`)
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	start := time.Now()

	out, err := defaultPSCommandLine(4242)

	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Errorf("the read took %v, want it bounded by WaitDelay (the child holds the pipe for 3s)", elapsed)
	}
	if err == nil {
		t.Errorf("defaultPSCommandLine = %q, want an error when the pipe is still held after WaitDelay", out)
	}
}

func TestPSCommandLineNeedsAnAbsoluteExistingBinary(t *testing.T) {
	t.Run("none of the candidates exists", func(t *testing.T) {
		useCandidates(t, filepath.Join(t.TempDir(), "missing"))

		if out, err := defaultPSCommandLine(4242); err == nil {
			t.Errorf("defaultPSCommandLine = %q, want an error", out)
		}
	})

	t.Run("no candidate", func(t *testing.T) {
		useCandidates(t)

		if out, err := defaultPSCommandLine(4242); err == nil {
			t.Errorf("defaultPSCommandLine = %q, want an error", out)
		}
	})

	// The script sits both in the working directory (so "./ps" and a stat of "ps" succeed)
	// and first on PATH (so a bare "ps" would be resolved and run): either way it writes
	// the marker, which must stay absent.
	for _, candidate := range []string{"ps", "./ps"} {
		t.Run("the relative candidate "+candidate+" is never run, though it is executable here", func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(t.TempDir(), "ran")
			writePS(t, dir, `echo ran > "`+marker+`"; echo "cenci babysit 42"`)
			t.Chdir(dir)
			t.Setenv("PATH", dir)
			useCandidates(t, candidate)

			out, err := defaultPSCommandLine(4242)

			if err == nil {
				t.Errorf("defaultPSCommandLine = %q, want an error for a relative candidate", out)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Error("a relative ps candidate was run")
			}
			// Positive control: the same script by its absolute path runs.
			useCandidates(t, filepath.Join(dir, "ps"))
			requireOutput(t, "cenci babysit 42\n")
			if _, statErr := os.Stat(marker); statErr != nil {
				t.Errorf("positive control: the script did not run by its absolute path: %v", statErr)
			}
		})
	}

	t.Run("a directory candidate is rejected", func(t *testing.T) {
		useCandidates(t, t.TempDir())

		if out, err := defaultPSCommandLine(4242); err == nil {
			t.Errorf("defaultPSCommandLine = %q, want an error for a directory", out)
		}
	})

	t.Run("a missing first candidate falls through to a valid absolute second one", func(t *testing.T) {
		valid := writePS(t, t.TempDir(), `echo "cenci babysit 42"`)
		useCandidates(t, filepath.Join(t.TempDir(), "missing"), valid)

		requireOutput(t, "cenci babysit 42\n")
	})
}

// #1936: the real command-line seam over the real `ps` reader, with only procfs reported
// unavailable and the `ps` binary replaced by a script. The pid has no /proc entry, so the
// /proc read fails and the answer comes from the script's output alone.
func TestDefaultSupervisorCommandLineReadsPSWhereProcfsIsUnavailable(t *testing.T) {
	const pid = 4_100_000
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"the PR's supervisor", `echo "/home/dev/.local/bin/cenci babysit 42 --agent claude"`, true},
		{"another process", `echo "/usr/sbin/sshd -D"`, false},
		{"another PR's supervisor", `echo "/usr/bin/cenci babysit 7 --agent claude"`, false},
		{"no output", `exit 0`, false},
		{"a failing ps", `echo "cenci babysit 42"; exit 1`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubProcfsAvailable(t, false)
			fakePS(t, tc.body)

			if got := defaultSupervisorCommandLine(pid, "42"); got != tc.want {
				t.Errorf("defaultSupervisorCommandLine(%d, 42) = %v, want %v", pid, got, tc.want)
			}
		})
	}
}

// Where procfs is readable the same script is never run.
func TestDefaultSupervisorCommandLineNeverRunsPSWhereProcfsIsReadable(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	stubProcfsAvailable(t, true)
	fakePS(t, `echo ran > "`+marker+`"; echo "cenci babysit 42"`)

	if got := defaultSupervisorCommandLine(4_100_000, "42"); got {
		t.Error("defaultSupervisorCommandLine = true, want false for an unreadable command line")
	}

	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run on a host where procfs is readable")
	}
}
