package babysit

// #1936: the bounded `ps` command-line reader. These reader tests point psBinaries at a
// small POSIX shell script that stands in for `ps`, so the argv, the environment, the caps
// and the timeout are checked the same way on every host. Every test that expects an error
// pairs it with a positive control (the same script shape that succeeds), so a script that
// cannot execute at all never passes for a guard. The exception (#2070) is the tests that run
// the installed `ps` and skip where there is none: the one here that calls requireInstalledPS,
// and those beside stop, reset and resolve that call useRealPS.

import (
	"errors"
	"os"
	"os/exec"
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

// requireInstalledPS skips the test on a host with no `ps` at the fixed places.
func requireInstalledPS(t *testing.T) {
	t.Helper()
	if _, ok := psBinary(); !ok {
		t.Skipf("no ps binary at %v: the installed-ps behaviour cannot be exercised on this host", psBinaries)
	}
}

// useRealPS models a host with no procfs whose command lines and start times come from the
// installed `ps` (#2070): processOwned is liveness only, the procfs command-line read
// fails, the base probe reads no start, and neither `ps` reader is stubbed. Call it before
// seeding a state or a record, so both starts come from `ps`.
func useRealPS(t *testing.T) {
	t.Helper()
	requireInstalledPS(t)
	stubNoProcfsOwnership(t)
	original := procCommandLine
	procCommandLine = func(int) ([]byte, error) { return nil, os.ErrNotExist }
	t.Cleanup(func() { procCommandLine = original })
	useRealSupervisionProbe(t, func(pid int) (string, bool) { return "", syscall.Kill(pid, 0) == nil })
	// The production 1s bound would turn a loaded runner into a failure.
	shortenPSTimeouts(t, 10*time.Second)
}

// The installed `ps` returns the whole command line of a live process whose `babysit 42`
// tokens start past column 200 (#2070: -ww, never cut to a display width), and a numeric
// start time for the same pid.
func TestInstalledPSReadsTheWholeCommandLineAndAStartTime(t *testing.T) {
	requireInstalledPS(t)
	shortenPSTimeouts(t, 10*time.Second)
	p := startScriptFixture(t, `: > "$2"; : `+strings.Repeat("x", 250)+`; sleep 30; :`)

	out, err := defaultPSCommandLine(p.pid)

	if err != nil {
		t.Fatalf("defaultPSCommandLine(%d) = %v, want the command line", p.pid, err)
	}
	if at := strings.Index(string(out), "babysit 42"); at <= 200 {
		t.Errorf("`babysit 42` starts at column %d of %q, want past column 200", at, out)
	}
	proc, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p.pid), "cmdline"))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(strings.TrimRight(string(proc), "\x00"), "\x00", " "); strings.TrimRight(string(out), " \n") != want {
		t.Errorf("command line = %q, want the whole of %q", out, want)
	}
	start := defaultPSStartTime(p.pid)
	if n, err := strconv.ParseInt(start, 10, 64); err != nil || n <= 0 {
		t.Errorf("defaultPSStartTime(%d) = %q, want positive Unix seconds", p.pid, start)
	}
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

	// -ww: the command line decides whether a pid is signalled, so it is never cut to a width.
	want := []string{"-ww", "-o", "command=", "-p", "4242"}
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
	want := "-ww\n-o\ncommand=\n-p\n4242\nLC_ALL=C\n"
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

// #1987: the bounded `ps -o lstart=` start-time reader that gives a macOS supervision owner
// a start identity. Like the command-line reader above, no test runs the host's real `ps`:
// a shell script stands in for it, and every failure case is paired with a positive control.

const lstartOutput = "Fri Dec 18 10:23:45 2026"

// lstartUnix is lstartOutput as the decimal Unix seconds the start identity carries.
var lstartUnix = strconv.FormatInt(time.Date(2026, time.December, 18, 10, 23, 45, 0, time.UTC).Unix(), 10)

// lstartMarkerScript is a stand-in `ps` that records that it ran and prints a valid date.
func lstartMarkerScript(marker string) string {
	return `echo ran > "` + marker + `"; echo "` + lstartOutput + `"`
}

// requireStartSeconds is the positive control: the installed script runs, prints a valid
// date and the reader returns it as Unix seconds.
func requireStartSeconds(t *testing.T, want string) {
	t.Helper()
	if got := defaultPSStartTime(4242); got != want {
		t.Fatalf("positive control: defaultPSStartTime = %q, want %q (the fake ps must be runnable and its date parsed)", got, want)
	}
}

func TestPSStartArgvIsFixed(t *testing.T) {
	got := psStartArgv(4242)

	want := []string{"-o", "lstart=", "-p", "4242"}
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestPSStartEnvIsExactlyTheLocaleAndUTC(t *testing.T) {
	t.Setenv("CENCI_PS_LEAK_MARKER", "leaked")

	got := psStartEnv()

	want := []string{"LC_ALL=C", "TZ=UTC"}
	if !slices.Equal(got, want) {
		t.Errorf("environment = %q, want exactly %q (nothing inherited)", got, want)
	}
}

// P7: the read runs the fixed argv under exactly LC_ALL=C and TZ=UTC with nothing inherited,
// returns the start as Unix seconds and never reads stderr.
func TestPSStartTimeRunsTheFixedArgvAndEnvironment(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("CENCI_PS_LEAK_MARKER", "leaked")
	fakePS(t, `{ printf '%s\n' "$@"; echo "LC_ALL=$LC_ALL"; echo "TZ=$TZ"; echo "LEAK=${CENCI_PS_LEAK_MARKER-absent}"; } > "`+seen+`"
echo noise >&2
echo "`+lstartOutput+`"`)

	got := defaultPSStartTime(4242)

	if got != lstartUnix {
		t.Errorf("defaultPSStartTime = %q, want %q (the date as Unix seconds, stderr ignored)", got, lstartUnix)
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("the fake ps did not run: %v", err)
	}
	const want = "-o\nlstart=\n-p\n4242\nLC_ALL=C\nTZ=UTC\nLEAK=absent\n"
	if string(data) != want {
		t.Errorf("ps saw %q, want %q (the argv, the exact environment and no inherited variable)", data, want)
	}
}

// P23: a read that fails, times out, passes the cap, prints nothing or prints an
// unparsable date leaves the start empty, so liveness falls back to the pid alone.
func TestPSStartTimeIsEmptyWhenTheReadFails(t *testing.T) {
	const good = `echo "` + lstartOutput + `"`
	// Whitespace-only lines add bytes without adding fields: 11 bytes a line, so 1,450
	// lines are 15,950 bytes (under the 16 KiB cap) and 2,000 are over.
	padded := func(lines string) string {
		return good + `; i=0; while [ $i -lt ` + lines + ` ]; do printf '          \n'; i=$((i+1)); done`
	}
	cases := []struct {
		name    string
		healthy string
		failing string
		setup   func(t *testing.T)
	}{
		{name: "ps exits non-zero", healthy: good, failing: good + `; exit 1`},
		{name: "ps times out", healthy: good, failing: `while :; do :; done`, setup: func(t *testing.T) { shortenPSTimeouts(t, 100*time.Millisecond) }},
		{name: "the output passes the cap", healthy: padded("1450"), failing: padded("2000")},
		{name: "ps prints nothing", healthy: good, failing: `exit 0`},
		{name: "the date is unparsable", healthy: good, failing: `echo "not a date"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t)
			}
			fakePS(t, tc.healthy)
			requireStartSeconds(t, lstartUnix)

			fakePS(t, tc.failing)
			started := time.Now()

			if got := defaultPSStartTime(4242); got != "" {
				t.Errorf("defaultPSStartTime = %q, want an empty start", got)
			}
			if elapsed := time.Since(started); elapsed > 5*time.Second {
				t.Errorf("the read took %v, want it bounded by the timeout", elapsed)
			}
		})
	}
}

func TestPSStartTimeNeedsAPositivePIDAndAnExistingBinary(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	fakePS(t, lstartMarkerScript(marker))

	for _, pid := range []int{0, -1} {
		if got := defaultPSStartTime(pid); got != "" {
			t.Errorf("defaultPSStartTime(%d) = %q, want an empty start", pid, got)
		}
	}

	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run for a non-positive pid")
	}
	// Positive control: the same script does run for a real pid.
	requireStartSeconds(t, lstartUnix)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("positive control: the fake ps did not run for pid 4242: %v", err)
	}

	useCandidates(t, filepath.Join(t.TempDir(), "missing"))

	if got := defaultPSStartTime(4242); got != "" {
		t.Errorf("defaultPSStartTime = %q, want an empty start when no ps binary exists", got)
	}
}

func TestParseLstartSeconds(t *testing.T) {
	unix := func(year int, month time.Month, day, hour, min, sec int) string {
		return strconv.FormatInt(time.Date(year, month, day, hour, min, sec, 0, time.UTC).Unix(), 10)
	}
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{name: "a two digit day", in: "Fri Dec 18 10:23:45 2026\n", want: unix(2026, time.December, 18, 10, 23, 45), ok: true},
		{name: "a day padded with a second space", in: "Fri Dec  4 10:23:45 2026\n", want: unix(2026, time.December, 4, 10, 23, 45), ok: true},
		{name: "an unpadded day", in: "Fri Dec 4 10:23:45 2026", want: unix(2026, time.December, 4, 10, 23, 45), ok: true},
		{name: "surrounding white space", in: "  Fri Dec 18 10:23:45 2026  \n\n", want: unix(2026, time.December, 18, 10, 23, 45), ok: true},
		{name: "nothing"},
		{name: "only white space", in: "  \n"},
		{name: "four fields", in: "Fri Dec 18 10:23:45\n"},
		{name: "six fields", in: "Fri Dec 18 10:23:45 2026 extra\n"},
		{name: "two lines", in: "Fri Dec 18 10:23:45 2026\nFri Dec 18 10:23:45 2026\n"},
		{name: "five fields that are not a date", in: "Foo Bar 18 10:23:45 2026\n"},
		{name: "garbage", in: "not a date at all\n"},
		{name: "the epoch itself", in: "Thu Jan  1 00:00:00 1970\n"},
		{name: "a time before the epoch", in: "Wed Dec 31 23:59:59 1969\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseLstartSeconds([]byte(tc.in))

			if got != tc.want || ok != tc.ok {
				t.Errorf("parseLstartSeconds(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// P22: where procfs is readable the supervision probe never runs `ps`.
func TestSupervisionProbeNeverRunsPSWhereProcfsIsReadable(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	stubProcfsAvailable(t, true)
	useRealSupervisionProbe(t, func(int) (string, bool) { return "", true })
	fakePS(t, lstartMarkerScript(marker))

	start, alive := probeSupervision(4_100_000)

	if !alive || start != "" {
		t.Errorf("probeSupervision = (%q, %v), want the base answer (empty start, alive)", start, alive)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run on a host where procfs is readable")
	}
	// Positive control: the same script and base answer run `ps` once procfs is unavailable.
	stubProcfsAvailable(t, false)
	probeSupervision(4_100_000)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("positive control: the fake ps did not run where procfs is unavailable: %v", err)
	}
}

// P25: a pid the liveness probe reports gone runs no `ps`.
func TestSupervisionProbeRunsNoPSForAGonePID(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	alive := false
	stubProcfsAvailable(t, false)
	useRealSupervisionProbe(t, func(int) (string, bool) { return "", alive })
	fakePS(t, lstartMarkerScript(marker))

	start, got := probeSupervision(4_100_000)

	if got || start != "" {
		t.Errorf("probeSupervision = (%q, %v), want (empty start, gone)", start, got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run for a pid the probe reports gone")
	}
	// Positive control: the same script runs once the base probe reports the pid alive.
	alive = true
	probeSupervision(4_100_000)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("positive control: the fake ps did not run for a live pid: %v", err)
	}
}

// P7 through the probe: with no procfs, a live pid whose base probe read no start gets the
// one `ps` printed, as Unix seconds.
func TestSupervisionProbeFillsTheStartFromPSWhereProcfsIsUnavailable(t *testing.T) {
	stubProcfsAvailable(t, false)
	useRealSupervisionProbe(t, func(int) (string, bool) { return "", true })
	fakePS(t, `echo "`+lstartOutput+`"`)

	start, alive := probeSupervision(4_100_000)

	if !alive || start != lstartUnix {
		t.Errorf("probeSupervision = (%q, %v), want (%q, alive)", start, alive, lstartUnix)
	}
}

// A start the base probe already read is passed through, and `ps` is not run for it.
func TestSupervisionProbeKeepsABaseStartAndRunsNoPS(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	stubProcfsAvailable(t, false)
	useRealSupervisionProbe(t, func(int) (string, bool) { return "123456", true })
	fakePS(t, lstartMarkerScript(marker))

	start, alive := probeSupervision(4_100_000)

	if !alive || start != "123456" {
		t.Errorf("probeSupervision = (%q, %v), want (\"123456\", alive)", start, alive)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("ps was run for a pid whose start the base probe already read")
	}
}

// P23 through the probe: a failed read leaves the start empty and the pid still alive, so
// liveness falls back to the pid alone.
func TestSupervisionProbeFallsBackToPIDLivenessWhenPSFails(t *testing.T) {
	stubProcfsAvailable(t, false)
	useRealSupervisionProbe(t, func(int) (string, bool) { return "", true })
	fakePS(t, `echo "`+lstartOutput+`"`)
	if start, _ := probeSupervision(4_100_000); start != lstartUnix {
		t.Fatalf("positive control: probeSupervision start = %q, want %q", start, lstartUnix)
	}

	fakePS(t, `echo "`+lstartOutput+`"; exit 1`)

	start, alive := probeSupervision(4_100_000)

	if !alive || start != "" {
		t.Errorf("probeSupervision = (%q, %v), want (empty start, alive)", start, alive)
	}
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

// #1987 P9, P26: a command line is the PR's supervisor only when the token right after
// `babysit` is the PR number (tokens split on NUL and white space), so PR 142's supervisor
// never passes for PR 42 and `cenci babysit stop 42` is not a supervisor at all.
func TestCmdlineIsSupervisorRequiresThePRRightAfterBabysit(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		pr   string
		want bool
	}{
		{"the PR right after babysit", "cenci babysit 42 --agent claude", "42", true},
		{"the PR right after babysit, last token", "/home/dev/.local/bin/cenci babysit 42", "42", true},
		{"a longer PR that contains the number", "cenci babysit 142 --agent claude", "42", false},
		{"a longer PR as the last token", "cenci babysit 420", "42", false},
		{"the PR with its leading hash, as a foreground --once run keeps it", "cenci babysit #42 --once", "42", true},
		{"a longer PR with a leading hash", "cenci babysit #142 --once", "42", false},
		{"the NUL separated hash form", "cenci\x00babysit\x00#42\x00--once\x00", "42", true},
		{"a bare hash with an empty PR", "cenci babysit # --once", "", false},
		{"babysit glued to the number", "cenci babysit-42", "42", false},
		{"another babysit verb before the PR", "cenci babysit stop 42", "42", false},
		{"the PR later in the line", "cenci babysit 7 --agent claude --note 42", "42", false},
		{"the PR before babysit", "cenci 42 babysit", "42", false},
		{"an empty command line", "", "42", false},
		{"an empty PR", "cenci babysit 42 --agent claude", "", false},
		{"the NUL separated procfs form", "cenci\x00babysit\x0042\x00--agent\x00claude\x00", "42", true},
		{"the NUL separated form of a longer PR", "cenci\x00babysit\x00142\x00--agent\x00claude\x00", "42", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cmdlineIsSupervisor([]byte(tc.raw), tc.pr); got != tc.want {
				t.Errorf("cmdlineIsSupervisor(%q, %q) = %v, want %v", tc.raw, tc.pr, got, tc.want)
			}
		})
	}
}

// #1987: a foreground `cenci babysit #42 --once` run keeps its hash in argv (the command
// strips it only in memory) while it holds the lock, so a concurrent arm for PR 42 must
// still find a live supervisor in clearStaleLock and keep the lock. The control is the same
// process asked about PR 142, which it is not: its lock is stale and removed.
func TestClearStaleLockKeepsTheLockOfAForegroundOnceRunWithAHash(t *testing.T) {
	if !procfsReadable() {
		t.Skip("real ownership check needs a readable procfs")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	p := spawnFixture(t, exec.Command("sh", "-c", `: > "$2"; sleep 30; :`, "babysit", "#42", ready, "--once"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture process never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}

	lock := filepath.Join(t.TempDir(), "o_r_42.lock")
	writeLock(t, lock, p.pid)
	err := clearStaleLock(lock, "42")
	if !errors.Is(err, ErrSupervisorUnverified) {
		t.Fatalf("clearStaleLock(lock, 42) = %v, want ErrSupervisorUnverified (supervisor already running)", err)
	}
	if _, statErr := os.Stat(lock); statErr != nil {
		t.Errorf("the live supervisor's lock was removed: %v", statErr)
	}

	if err := clearStaleLock(lock, "142"); err != nil {
		t.Fatalf("clearStaleLock(lock, 142) = %v, want the lock cleared as another PR's", err)
	}
	if _, statErr := os.Stat(lock); !os.IsNotExist(statErr) {
		t.Errorf("a lock whose process is not PR 142's supervisor survived: %v", statErr)
	}
}
