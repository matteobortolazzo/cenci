package refinerun

import (
	"context"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

const (
	hostTestID    = "0123456789abcdef0123456789abcdef"
	hostTestOther = "fedcba9876543210fedcba9876543210"
	hostTestBoot  = "6f1c2d3e-0000-4000-8000-000000000001"
	hostTestStart = "4242@" + hostTestBoot
	// hostTestEnvCap is the documented 256 KiB environ read cap, spelled out
	// here so a change of the production constant fails a test.
	hostTestEnvCap = 256 * 1024
)

// fakeHostProc installs fakes for the two platform seams for one test.
func fakeHostProc(t *testing.T, proc func(pid int) (procInfo, error), env func(pid int) ([]byte, bool, error)) {
	t.Helper()
	origProc, origEnv := readProc, readEnv
	t.Cleanup(func() { readProc, readEnv = origProc, origEnv })
	if proc != nil {
		readProc = proc
	}
	if env != nil {
		readEnv = env
	}
}

// onlyProc is a readProc fake serving one fixed answer for every pid.
func onlyProc(info procInfo, err error) func(int) (procInfo, error) {
	return func(int) (procInfo, error) { return info, err }
}

// environ builds a /proc/<pid>/environ image: NUL-terminated entries.
func environ(entries ...string) []byte {
	var b []byte
	for _, e := range entries {
		b = append(b, e...)
		b = append(b, 0)
	}
	return b
}

func launchEntry(id string) string { return sandbox.RunLaunchIDEnvName + "=" + id }

func TestHostProcCheckProcess(t *testing.T) {
	alive := procInfo{ppid: 7, state: 'S', start: hostTestStart}
	tests := []struct {
		name  string
		pid   int
		start string
		info  procInfo
		err   error
		want  procStatus
	}{
		{"same start is alive", 4242, hostTestStart, alive, nil, procAlive},
		{"a recorded pid whose current start differs is gone (reused pid)", 4242, hostTestStart,
			procInfo{ppid: 7, state: 'S', start: "4243@" + hostTestBoot}, nil, procGone},
		{"a different boot id is gone even with the same ticks", 4242, hostTestStart,
			procInfo{ppid: 7, state: 'S', start: "4242@6f1c2d3e-0000-4000-8000-0000000000ff"}, nil, procGone},
		{"a missing process is gone", 4242, hostTestStart, procInfo{}, errNoProcess, procGone},
		{"a zombie is gone", 4242, hostTestStart, procInfo{state: 'Z', start: hostTestStart}, nil, procGone},
		{"a dead process (X) is gone", 4242, hostTestStart, procInfo{state: 'X', start: hostTestStart}, nil, procGone},
		{"a permission error is unknown, never gone", 4242, hostTestStart, procInfo{}, syscall.EACCES, procUnknown},
		{"an I/O error is unknown, never gone", 4242, hostTestStart, procInfo{}, syscall.EIO, procUnknown},
		{"an opaque error is unknown, never gone", 4242, hostTestStart, procInfo{}, errors.New("boom"), procUnknown},
		{"an empty recorded start is unknown", 4242, "", alive, nil, procUnknown},
		{"a malformed recorded start is unknown", 4242, "not a start", alive, nil, procUnknown},
		{"pid zero is unknown", 0, hostTestStart, alive, nil, procUnknown},
		{"a negative pid is unknown", -5, hostTestStart, alive, nil, procUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeHostProc(t, onlyProc(tc.info, tc.err), nil)
			if got := checkProcess(tc.pid, tc.start); got != tc.want {
				t.Fatalf("checkProcess = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHostProcStatusZeroValuesAreUnknown(t *testing.T) {
	var s procStatus
	if s != procUnknown {
		t.Fatalf("zero procStatus = %d, want procUnknown", s)
	}
	var p launchProof
	if p != proofUnproven {
		t.Fatalf("zero launchProof = %d, want proofUnproven", p)
	}
	var i instanceVerdict
	if i != instanceUnknown {
		t.Fatalf("zero instanceVerdict = %d, want instanceUnknown", i)
	}
}

func TestHostProcEmptyEvidenceNeverProvesExit(t *testing.T) {
	// A host launch with no recorded pid or start has nothing to compare: it
	// must read unknown / unproven, never gone / No, whatever the process table
	// says (here: every pid is missing).
	fakeHostProc(t, onlyProc(procInfo{}, errNoProcess), func(int) ([]byte, bool, error) {
		return nil, false, errNoProcess
	})
	if got := checkProcess(0, ""); got != procUnknown {
		t.Fatalf("checkProcess(0, \"\") = %d, want unknown", got)
	}
	if got := checkProcess(4242, ""); got != procUnknown {
		t.Fatalf("checkProcess(pid, \"\") = %d, want unknown", got)
	}
	if got := checkProcess(0, hostTestStart); got != procUnknown {
		t.Fatalf("checkProcess(0, start) = %d, want unknown", got)
	}
	if got := launchEnvMatches(0, "", hostTestID); got != proofUnproven {
		t.Fatalf("launchEnvMatches(0, \"\") = %d, want unproven", got)
	}
	if got := launchEnvMatches(4242, "", hostTestID); got != proofUnproven {
		t.Fatalf("launchEnvMatches(pid, \"\") = %d, want unproven", got)
	}
	if got := launchEnvMatches(0, hostTestStart, hostTestID); got != proofUnproven {
		t.Fatalf("launchEnvMatches(0, start) = %d, want unproven", got)
	}
}

func TestHostProcLaunchEnvMatches(t *testing.T) {
	alive := procInfo{ppid: 7, state: 'S', start: hostTestStart}
	tests := []struct {
		name string
		proc func(pid int) (procInfo, error)
		env  func(pid int) ([]byte, bool, error)
		id   string
		want launchProof
	}{
		{"a gone process proves no", onlyProc(procInfo{}, errNoProcess), nil, hostTestID, proofNo},
		{"a zombie proves no", onlyProc(procInfo{state: 'Z', start: hostTestStart}, nil), nil, hostTestID, proofNo},
		{"a reused pid (different start) proves no", onlyProc(procInfo{state: 'S', start: "9@" + hostTestBoot}, nil), nil, hostTestID, proofNo},
		{"alive, entry present and start stable proves yes", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ("PATH=/bin", launchEntry(hostTestID), "HOME=/x"), false, nil
		}, hostTestID, proofYes},
		{"alive without the entry is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ("PATH=/bin", "HOME=/x"), false, nil
		}, hostTestID, proofUnproven},
		{"another launch id is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestOther)), false, nil
		}, hostTestID, proofUnproven},
		{"a longer value with the id as prefix is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestID) + "0"), false, nil
		}, hostTestID, proofUnproven},
		{"a longer name ending in the variable is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ("X_" + launchEntry(hostTestID)), false, nil
		}, hostTestID, proofUnproven},
		{"the entry embedded in another value is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ("NOTE=" + launchEntry(hostTestID)), false, nil
		}, hostTestID, proofUnproven},
		{"a capped read is unproven even with the entry in the prefix", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestID)), true, nil
		}, hostTestID, proofUnproven},
		{"a capped read whose entry lies beyond the cap is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ("PAD=" + strings.Repeat("x", 1024)), true, nil
		}, hostTestID, proofUnproven},
		{"an empty environ is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return nil, false, nil
		}, hostTestID, proofUnproven},
		{"an unreadable environ (permission) is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return nil, false, syscall.EACCES
		}, hostTestID, proofUnproven},
		{"an environ read that finds no process is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return nil, false, errNoProcess
		}, hostTestID, proofUnproven},
		{"an unreadable process is unproven", onlyProc(procInfo{}, syscall.EACCES), func(int) ([]byte, bool, error) {
			t.Error("environ read for a process whose start could not be read")
			return nil, false, nil
		}, hostTestID, proofUnproven},
		{"a malformed launch id is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ(launchEntry("short")), false, nil
		}, "short", proofUnproven},
		{"an empty launch id is unproven", onlyProc(alive, nil), func(int) ([]byte, bool, error) {
			return environ(sandbox.RunLaunchIDEnvName + "="), false, nil
		}, "", proofUnproven},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeHostProc(t, tc.proc, tc.env)
			if got := launchEnvMatches(4242, hostTestStart, tc.id); got != tc.want {
				t.Fatalf("launchEnvMatches = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHostProcLaunchEnvMatchesRereadsStartAfterEnviron(t *testing.T) {
	// The start time is read before and after the environ read. A start that
	// changed in between means the recorded process is gone (and the environ
	// read may have been another process's): never yes.
	t.Run("start changed between the reads is no, never yes", func(t *testing.T) {
		calls := 0
		fakeHostProc(t, func(int) (procInfo, error) {
			calls++
			if calls == 1 {
				return procInfo{state: 'S', start: hostTestStart}, nil
			}
			return procInfo{state: 'S', start: "9999@" + hostTestBoot}, nil
		}, func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestID)), false, nil
		})
		if got := launchEnvMatches(4242, hostTestStart, hostTestID); got != proofNo {
			t.Fatalf("launchEnvMatches = %d, want proofNo", got)
		}
		if calls != 2 {
			t.Fatalf("start was read %d times, want 2 (before and after the environ read)", calls)
		}
	})
	t.Run("the process vanishing after the environ read is no", func(t *testing.T) {
		calls := 0
		fakeHostProc(t, func(int) (procInfo, error) {
			calls++
			if calls == 1 {
				return procInfo{state: 'S', start: hostTestStart}, nil
			}
			return procInfo{}, errNoProcess
		}, func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestID)), false, nil
		})
		if got := launchEnvMatches(4242, hostTestStart, hostTestID); got != proofNo {
			t.Fatalf("launchEnvMatches = %d, want proofNo", got)
		}
	})
	t.Run("an unreadable second start read is unproven, never yes", func(t *testing.T) {
		calls := 0
		fakeHostProc(t, func(int) (procInfo, error) {
			calls++
			if calls == 1 {
				return procInfo{state: 'S', start: hostTestStart}, nil
			}
			return procInfo{}, syscall.EIO
		}, func(int) ([]byte, bool, error) {
			return environ(launchEntry(hostTestID)), false, nil
		})
		if got := launchEnvMatches(4242, hostTestStart, hostTestID); got != proofUnproven {
			t.Fatalf("launchEnvMatches = %d, want proofUnproven", got)
		}
	})
}

func TestHostProcCoreInstance(t *testing.T) {
	procs := map[int]procInfo{
		100: {ppid: 50, state: 'S', start: "1000@" + hostTestBoot},
		50:  {ppid: 1, state: 'S', start: "7@" + hostTestBoot},
	}
	read := func(pid int) (procInfo, error) {
		if info, ok := procs[pid]; ok {
			return info, nil
		}
		return procInfo{}, errNoProcess
	}
	t.Run("the instance is the parent pid and the parent start", func(t *testing.T) {
		fakeHostProc(t, read, nil)
		if got, want := coreInstance(100), "50:7@"+hostTestBoot; got != want {
			t.Fatalf("coreInstance = %q, want %q", got, want)
		}
	})
	noEvidence := []struct {
		name  string
		procs map[int]procInfo
		err   error
	}{
		{"a terminal reparented to pid 1", map[int]procInfo{100: {ppid: 1, state: 'S', start: "1000@" + hostTestBoot}, 1: {ppid: 0, state: 'S', start: "1@" + hostTestBoot}}, nil},
		{"a terminal with parent pid 0", map[int]procInfo{100: {ppid: 0, state: 'S', start: "1000@" + hostTestBoot}}, nil},
		{"a terminal with a negative parent pid", map[int]procInfo{100: {ppid: -3, state: 'S', start: "1000@" + hostTestBoot}}, nil},
		{"a missing parent", map[int]procInfo{100: {ppid: 50, state: 'S', start: "1000@" + hostTestBoot}}, nil},
		{"a zombie parent", map[int]procInfo{100: {ppid: 50, state: 'S', start: "1000@" + hostTestBoot}, 50: {ppid: 1, state: 'Z', start: "7@" + hostTestBoot}}, nil},
		{"a parent with an empty start", map[int]procInfo{100: {ppid: 50, state: 'S', start: "1000@" + hostTestBoot}, 50: {ppid: 1, state: 'S'}}, nil},
		{"a missing terminal", map[int]procInfo{}, nil},
		{"an unreadable terminal", nil, syscall.EACCES},
	}
	for _, tc := range noEvidence {
		t.Run(tc.name+" yields an empty instance", func(t *testing.T) {
			fakeHostProc(t, func(pid int) (procInfo, error) {
				if tc.err != nil {
					return procInfo{}, tc.err
				}
				if info, ok := tc.procs[pid]; ok {
					return info, nil
				}
				return procInfo{}, errNoProcess
			}, nil)
			if got := coreInstance(100); got != "" {
				t.Fatalf("coreInstance = %q, want empty (no evidence)", got)
			}
		})
	}
}

func TestHostProcCheckCoreInstance(t *testing.T) {
	terminal := procInfo{ppid: 50, state: 'S', start: "1000@" + hostTestBoot}
	parent := procInfo{ppid: 1, state: 'S', start: "7@" + hostTestBoot}
	recorded := "50:7@" + hostTestBoot
	with := func(term, par procInfo) func(int) (procInfo, error) {
		return func(pid int) (procInfo, error) {
			switch pid {
			case 100:
				return term, nil
			case term.ppid:
				return par, nil
			}
			return procInfo{}, errNoProcess
		}
	}
	tests := []struct {
		name     string
		recorded string
		read     func(int) (procInfo, error)
		want     instanceVerdict
	}{
		{"the same parent and start match", recorded, with(terminal, parent), instanceSame},
		{"a parent restarted under the same pid is different", recorded,
			with(terminal, procInfo{ppid: 1, state: 'S', start: "8@" + hostTestBoot}), instanceDifferent},
		{"a terminal under another parent is different", recorded,
			with(procInfo{ppid: 51, state: 'S', start: terminal.start}, procInfo{ppid: 1, state: 'S', start: "7@" + hostTestBoot}), instanceDifferent},
		{"a terminal now reparented to pid 1 is unknown, never a match or different", recorded,
			with(procInfo{ppid: 1, state: 'S', start: terminal.start}, parent), instanceUnknown},
		{"an empty recorded instance is unknown even when one can be built", "", with(terminal, parent), instanceUnknown},
		{"an unreadable parent is unknown", recorded, func(pid int) (procInfo, error) {
			if pid == 100 {
				return terminal, nil
			}
			return procInfo{}, syscall.EACCES
		}, instanceUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeHostProc(t, tc.read, nil)
			if got := checkCoreInstance(100, tc.recorded); got != tc.want {
				t.Fatalf("checkCoreInstance = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHostProcTerminalReparentedToInitNeverProducesOrMatchesAnInstance(t *testing.T) {
	// A terminal whose parent is already pid 1 at Confirm has no Core-instance
	// evidence: no instance is produced, and a later check against any recorded
	// instance (including one a different, healthy terminal produced) is
	// unknown, so it can never read as verified.
	reparented := func(pid int) (procInfo, error) {
		if pid == 100 {
			return procInfo{ppid: 1, state: 'S', start: "1000@" + hostTestBoot}, nil
		}
		return procInfo{ppid: 0, state: 'S', start: "1@" + hostTestBoot}, nil
	}
	fakeHostProc(t, reparented, nil)
	if got := coreInstance(100); got != "" {
		t.Fatalf("coreInstance = %q, want empty", got)
	}
	for _, recorded := range []string{"", "1:1@" + hostTestBoot, "50:7@" + hostTestBoot} {
		if got := checkCoreInstance(100, recorded); got != instanceUnknown {
			t.Fatalf("checkCoreInstance(%q) = %d, want unknown", recorded, got)
		}
	}
}

func TestHostProcParseProcStat(t *testing.T) {
	line := func(comm string, state byte, ppid int, start string) string {
		return fmt.Sprintf("4242 (%s) %c %d", comm, state, ppid) + strings.Repeat(" 0", 17) + " " + start + " 0 0 0\n"
	}
	tests := []struct {
		name  string
		data  string
		want  procStat
		wantE bool
	}{
		{"a plain line", line("sleep", 'S', 7, "987654"), procStat{ppid: 7, state: 'S', ticks: "987654"}, false},
		{"a command with spaces and parentheses", line("my (weird) cmd", 'R', 12, "5"), procStat{ppid: 12, state: 'R', ticks: "5"}, false},
		{"a zombie", line("x", 'Z', 1, "5"), procStat{ppid: 1, state: 'Z', ticks: "5"}, false},
		{"no parenthesis", "4242 sleep S 1 0", procStat{}, true},
		{"too few fields", "4242 (sleep) S 1 0 0", procStat{}, true},
		{"a non-numeric start", line("x", 'S', 1, "soon"), procStat{}, true},
		{"a non-numeric ppid", "4242 (x) S one" + strings.Repeat(" 0", 17) + " 5 0\n", procStat{}, true},
		{"empty", "", procStat{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseProcStat([]byte(tc.data))
			if (err != nil) != tc.wantE {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantE)
			}
			if got != tc.want {
				t.Fatalf("parseProcStat = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestHostProcParseLstart(t *testing.T) {
	tests := []struct {
		in   string
		want string
		bad  bool
	}{
		{"Mon Jan  2 15:04:05 2006", "2006-01-02T15:04:05Z", false},
		{"Tue Nov 17 08:30:00 2026", "2026-11-17T08:30:00Z", false},
		{"Mon Jan 2 15:04:05", "", true},
		{"Mon Jan  2 15:04:05 2006 extra", "", true},
		{"not a date at all really", "", true},
		{"", "", true},
	}
	for _, tc := range tests {
		got, err := parseLstart(strings.Fields(tc.in))
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("parseLstart(%q) = (%q, %v), want (%q, bad=%v)", tc.in, got, err, tc.want, tc.bad)
		}
	}
}

func TestHostProcClassifyPS(t *testing.T) {
	const target, own = 500, 600
	row := func(pid, ppid int, stat, lstart string) string {
		return fmt.Sprintf("%5d %5d %-3s %s\n", pid, ppid, stat, lstart)
	}
	const lstart = "Mon Jan  2 15:04:05 2006"
	const wantStart = "2006-01-02T15:04:05Z"
	tests := []struct {
		name string
		code int
		out  string
		want procInfo
		gone bool // want errNoProcess
		fail bool // want a non-gone error
	}{
		{name: "the target row present", code: 0, out: row(target, 77, "Ss", lstart) + row(own, 5, "S+", lstart),
			want: procInfo{ppid: 77, state: 'S', start: wantStart}},
		{name: "the target row present with exit 1", code: 1, out: row(target, 77, "R", lstart),
			want: procInfo{ppid: 77, state: 'R', start: wantStart}},
		{name: "a zombie row is reported with its state", code: 0, out: row(target, 77, "Z", lstart) + row(own, 5, "S", lstart),
			want: procInfo{ppid: 77, state: 'Z', start: wantStart}},
		{name: "own row present and target absent is gone", code: 1, out: row(own, 5, "S+", lstart), gone: true},
		{name: "both rows absent (ps may be denied) is unknown", code: 1, out: "", fail: true},
		{name: "both rows absent with exit 0 is unknown", code: 0, out: "", fail: true},
		{name: "a non-1 exit with only the own row is unknown", code: 2, out: row(own, 5, "S", lstart), fail: true},
		{name: "exit 0 with only the own row is unknown", code: 0, out: row(own, 5, "S", lstart), fail: true},
		{name: "a non-1 exit even with the target row is unknown", code: 2, out: row(target, 77, "S", lstart), fail: true},
		{name: "a signal-style exit is unknown", code: -1, out: row(own, 5, "S", lstart), fail: true},
		{name: "a malformed row is unknown", code: 1, out: "garbage\n", fail: true},
		{name: "a non-numeric pid is unknown", code: 0, out: "abc 1 S " + lstart + "\n", fail: true},
		{name: "a bad lstart is unknown", code: 0, out: row(target, 77, "S", "yesterday afternoon at noon ok"), fail: true},
		{name: "an unexpected pid row is unknown", code: 0, out: row(target, 77, "S", lstart) + row(999, 1, "S", lstart), fail: true},
		{name: "a duplicated target row is unknown", code: 0, out: row(target, 77, "S", lstart) + row(target, 77, "S", lstart), fail: true},
		{name: "a malformed own row never proves gone", code: 1, out: "600 x S " + lstart + "\n", fail: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := classifyPS(tc.code, []byte(tc.out), target, own)
			switch {
			case tc.gone:
				if !errors.Is(err, errNoProcess) {
					t.Fatalf("err = %v, want errNoProcess", err)
				}
			case tc.fail:
				if err == nil || errors.Is(err, errNoProcess) {
					t.Fatalf("err = %v, want a non-gone error", err)
				}
			default:
				if err != nil || got != tc.want {
					t.Fatalf("classifyPS = (%+v, %v), want (%+v, nil)", got, err, tc.want)
				}
			}
		})
	}
	t.Run("the caller's own pid as target is found from its own row", func(t *testing.T) {
		got, err := classifyPS(0, []byte(row(own, 5, "S+", lstart)), own, own)
		if err != nil || got.ppid != 5 {
			t.Fatalf("classifyPS = (%+v, %v)", got, err)
		}
	})
	t.Run("errors never echo probed values", func(t *testing.T) {
		_, err := classifyPS(0, []byte("secret-token 1 S "+lstart+"\n"), target, own)
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("err = %v, want a fixed reason", err)
		}
	})
}

func TestHostProcLinuxReader(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the /proc reader is Linux only")
	}
	stat := fmt.Sprintf("4242 (a (b) c) S 7%s 987654 0 0 0\n", strings.Repeat(" 0", 17))
	files := func(over map[string]error) func(string, int) ([]byte, bool, error) {
		return func(path string, limit int) ([]byte, bool, error) {
			if err, ok := over[path]; ok {
				return nil, false, err
			}
			switch path {
			case "/proc/4242/stat":
				return []byte(stat), false, nil
			case "/proc/sys/kernel/random/boot_id":
				return []byte(hostTestBoot + "\n"), false, nil
			}
			return nil, false, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
		}
	}
	install := func(t *testing.T, fn func(string, int) ([]byte, bool, error)) {
		t.Helper()
		orig := readProcFile
		t.Cleanup(func() { readProcFile = orig })
		readProcFile = fn
	}
	t.Run("the start identity is ticks at boot id", func(t *testing.T) {
		install(t, files(nil))
		info, err := osReadProc(4242)
		if err != nil {
			t.Fatal(err)
		}
		if want := (procInfo{ppid: 7, state: 'S', start: "987654@" + hostTestBoot}); info != want {
			t.Fatalf("osReadProc = %+v, want %+v", info, want)
		}
	})
	t.Run("a boot id change makes the same ticks gone", func(t *testing.T) {
		install(t, files(nil))
		if got := checkProcess(4242, "987654@"+hostTestBoot); got != procAlive {
			t.Fatalf("same boot = %d, want alive", got)
		}
		if got := checkProcess(4242, "987654@6f1c2d3e-0000-4000-8000-0000000000aa"); got != procGone {
			t.Fatalf("other boot = %d, want gone", got)
		}
	})
	t.Run("a missing stat file is a missing process", func(t *testing.T) {
		install(t, files(map[string]error{"/proc/4242/stat": &os.PathError{Op: "open", Err: syscall.ENOENT}}))
		if _, err := osReadProc(4242); !errors.Is(err, errNoProcess) {
			t.Fatalf("err = %v, want errNoProcess", err)
		}
		if got := checkProcess(4242, "987654@"+hostTestBoot); got != procGone {
			t.Fatalf("checkProcess = %d, want gone", got)
		}
	})
	t.Run("ESRCH mid-read is a missing process", func(t *testing.T) {
		install(t, files(map[string]error{"/proc/4242/stat": &os.PathError{Op: "read", Err: syscall.ESRCH}}))
		if _, err := osReadProc(4242); !errors.Is(err, errNoProcess) {
			t.Fatalf("err = %v, want errNoProcess", err)
		}
	})
	for name, e := range map[string]error{"EACCES": syscall.EACCES, "EIO": syscall.EIO, "EMFILE": syscall.EMFILE} {
		t.Run(name+" on stat is unknown, never gone", func(t *testing.T) {
			install(t, files(map[string]error{"/proc/4242/stat": &os.PathError{Op: "open", Err: e}}))
			if _, err := osReadProc(4242); err == nil || errors.Is(err, errNoProcess) {
				t.Fatalf("err = %v, want a non-gone error", err)
			}
			if got := checkProcess(4242, "987654@"+hostTestBoot); got != procUnknown {
				t.Fatalf("checkProcess = %d, want unknown", got)
			}
		})
	}
	t.Run("an unreadable boot id is unknown even when the stat file is missing", func(t *testing.T) {
		// Without /proc mounted every pid is "missing": a read that cannot even
		// see boot_id must never prove a process gone.
		install(t, files(map[string]error{
			"/proc/4242/stat":                &os.PathError{Op: "open", Err: syscall.ENOENT},
			"/proc/sys/kernel/random/boot_id": &os.PathError{Op: "open", Err: syscall.ENOENT},
		}))
		if got := checkProcess(4242, "987654@"+hostTestBoot); got != procUnknown {
			t.Fatalf("checkProcess = %d, want unknown", got)
		}
	})
	t.Run("a malformed boot id is unknown", func(t *testing.T) {
		install(t, func(path string, limit int) ([]byte, bool, error) {
			if strings.HasSuffix(path, "boot_id") {
				return []byte("not a boot id!\n"), false, nil
			}
			return files(nil)(path, limit)
		})
		if got := checkProcess(4242, "987654@"+hostTestBoot); got != procUnknown {
			t.Fatalf("checkProcess = %d, want unknown", got)
		}
	})
	t.Run("a capped stat read is unknown", func(t *testing.T) {
		install(t, func(path string, limit int) ([]byte, bool, error) {
			if strings.HasSuffix(path, "/stat") {
				return []byte(stat), true, nil
			}
			return files(nil)(path, limit)
		})
		if got := checkProcess(4242, "987654@"+hostTestBoot); got != procUnknown {
			t.Fatalf("checkProcess = %d, want unknown", got)
		}
	})
	t.Run("the environ read is bounded at 256 KiB", func(t *testing.T) {
		var gotPath string
		var gotLimit int
		install(t, func(path string, limit int) ([]byte, bool, error) {
			gotPath, gotLimit = path, limit
			return environ("A=b"), false, nil
		})
		if _, _, err := osReadEnv(4242); err != nil {
			t.Fatal(err)
		}
		if gotPath != "/proc/4242/environ" || gotLimit != hostTestEnvCap {
			t.Fatalf("environ read = (%q, %d), want (/proc/4242/environ, %d)", gotPath, gotLimit, hostTestEnvCap)
		}
	})
	t.Run("the owner is the real uid of the status file", func(t *testing.T) {
		install(t, func(path string, _ int) ([]byte, bool, error) {
			if path != "/proc/4242/status" {
				return nil, false, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
			}
			return []byte("Name:\tx\nUid:\t1000\t1001\t1002\t1003\nGid:\t5\t5\t5\t5\n"), false, nil
		})
		if uid, err := osProcOwner(4242); err != nil || uid != 1000 {
			t.Fatalf("osProcOwner = %d, %v; want 1000", uid, err)
		}
		if _, err := osProcOwner(4243); !errors.Is(err, errNoProcess) {
			t.Fatalf("missing status err = %v, want errNoProcess", err)
		}
	})
	t.Run("a status file without a uid line is an error", func(t *testing.T) {
		install(t, func(string, int) ([]byte, bool, error) { return []byte("Name:\tx\n"), false, nil })
		if _, err := osProcOwner(4242); err == nil || errors.Is(err, errNoProcess) {
			t.Fatalf("err = %v, want a non-gone error", err)
		}
	})
	t.Run("the listing holds pid 1 and this process", func(t *testing.T) {
		pids, err := osListPids()
		if err != nil || !slices.Contains(pids, 1) || !slices.Contains(pids, os.Getpid()) {
			t.Fatalf("osListPids = %d pids, %v; want 1 and %d among them", len(pids), err, os.Getpid())
		}
	})
	t.Run("the kernel thread flag marks a kernel thread", func(t *testing.T) {
		// Field 9 is the flags; 0x00200000 is PF_KTHREAD.
		kthread := "4242 (kworker/0:0) I 2 0 0 0 -1 2097216" + strings.Repeat(" 0", 12) + " 987654 0 0 0\n"
		install(t, func(path string, limit int) ([]byte, bool, error) {
			if strings.HasSuffix(path, "/stat") {
				return []byte(kthread), false, nil
			}
			return files(nil)(path, limit)
		})
		if info, err := osReadProc(4242); err != nil || !info.kernel {
			t.Fatalf("osReadProc = %+v, %v; want a kernel thread", info, err)
		}
	})
	t.Run("a missing environ file is a missing process and EACCES is not", func(t *testing.T) {
		install(t, files(nil)) // no environ file served: ENOENT
		if _, _, err := osReadEnv(4242); !errors.Is(err, errNoProcess) {
			t.Fatalf("err = %v, want errNoProcess", err)
		}
		install(t, func(path string, limit int) ([]byte, bool, error) {
			return nil, false, &os.PathError{Op: "open", Err: syscall.EACCES}
		})
		if _, _, err := osReadEnv(4242); err == nil || errors.Is(err, errNoProcess) {
			t.Fatalf("err = %v, want a non-gone error", err)
		}
	})
}

func TestHostProcReadBoundedStopsAtTheCap(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small")
	if err := os.WriteFile(small, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, capped, err := readBounded(small, 16)
	if err != nil || capped || string(data) != "abc" {
		t.Fatalf("small = (%q, %v, %v)", data, capped, err)
	}
	exact := filepath.Join(dir, "exact")
	if err := os.WriteFile(exact, []byte(strings.Repeat("e", 16)), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, capped, err = readBounded(exact, 16); err != nil || capped || len(data) != 16 {
		t.Fatalf("exact = (%d bytes, %v, %v), want 16 bytes, not capped", len(data), capped, err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, capped, err = readBounded(big, 16); err != nil || !capped || len(data) != 16 {
		t.Fatalf("big = (%d bytes, %v, %v), want 16 bytes, capped", len(data), capped, err)
	}
	if _, _, err = readBounded(filepath.Join(dir, "missing"), 16); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing err = %v, want ErrNotExist", err)
	}
}

// scanProc is one process of the host scan's fake table.
type scanProc struct {
	uid      int
	uidErr   error
	env      []byte
	capped   bool
	envErr   error
	state    byte // 0 is 'S'
	ticks    string
	kernel   bool
	statFail error
}

// fakeHostTable installs a process table. Pid 1 belongs to another user unless
// the table names it.
func fakeHostTable(t *testing.T, table map[int]scanProc) {
	t.Helper()
	me := os.Getuid()
	if _, ok := table[1]; !ok {
		table[1] = scanProc{uid: me + 1, envErr: syscall.EACCES, ticks: "1"}
	}
	fakeScanSeams(t, func() ([]int, error) { return slices.Sorted(maps.Keys(table)), nil })
	procOwner = func(pid int) (int, error) { return table[pid].uid, table[pid].uidErr }
	fakeHostProc(t, func(pid int) (procInfo, error) {
		p := table[pid]
		return procInfo{state: cmp.Or(p.state, 'S'), start: p.ticks + "@" + hostTestBoot, kernel: p.kernel}, p.statFail
	}, func(pid int) ([]byte, bool, error) {
		p := table[pid]
		return p.env, p.capped, p.envErr
	})
}

// fakeScanSeams replaces the listing and restores it and the owner seam.
func fakeScanSeams(t *testing.T, list func() ([]int, error)) {
	t.Helper()
	origList, origOwner := listPids, procOwner
	t.Cleanup(func() { listPids, procOwner = origList, origOwner })
	listPids = list
}

func TestHostScan(t *testing.T) {
	const launcher = "4242"
	me := os.Getuid()
	// "999" is before "4242" as a number and after it as a string.
	const before, at, after = "999", "4242", "5000"
	carrier := scanProc{uid: me, env: environ("A=b", launchEntry(hostTestID)), ticks: after}
	denied := func(ticks string) scanProc { return scanProc{uid: me, envErr: syscall.EACCES, ticks: ticks} }
	gone := scanProc{uid: me, envErr: errNoProcess, statFail: errNoProcess}
	cases := []struct {
		name     string
		launcher string
		table    map[int]scanProc
		want     HostScan
	}{
		{"no process of this user", launcher, map[int]scanProc{}, HostClear},
		{"another launch ID", launcher, map[int]scanProc{10: {uid: me, env: environ(launchEntry(hostTestOther)), ticks: after}}, HostClear},
		{"a carrier", launcher, map[int]scanProc{10: carrier}, HostCarries},
		{"a carrier after an unreadable process", launcher, map[int]scanProc{10: denied(after), 11: carrier}, HostCarries},
		{"a match inside a capped read", launcher, map[int]scanProc{10: {uid: me, env: carrier.env, capped: true, ticks: after}}, HostCarries},
		{"unreadable, started before the launcher", launcher, map[int]scanProc{10: denied(before)}, HostClear},
		{"unreadable, started at the launcher's tick", launcher, map[int]scanProc{10: denied(at)}, HostUnreadable},
		{"unreadable, started after", launcher, map[int]scanProc{10: denied(after)}, HostUnreadable},
		{"empty launcher start", "", map[int]scanProc{10: denied(before)}, HostUnreadable},
		{"unparsable launcher start", "soon", map[int]scanProc{10: denied(before)}, HostUnreadable},
		{"empty environment", launcher, map[int]scanProc{10: {uid: me, ticks: after}}, HostUnreadable},
		{"capped read without a match", launcher, map[int]scanProc{10: {uid: me, env: environ("PAD=x"), capped: true, ticks: after}}, HostUnreadable},
		{"unreadable start", launcher, map[int]scanProc{10: {uid: me, envErr: syscall.EACCES, statFail: syscall.EIO}}, HostUnreadable},
		{"another user's process", launcher, map[int]scanProc{10: {uid: me + 1, env: carrier.env, ticks: after}}, HostClear},
		{"an unreadable owner of a carrier", launcher, map[int]scanProc{10: {uidErr: syscall.EACCES, env: carrier.env, ticks: after}}, HostCarries},
		{"an unreadable owner and environment", launcher, map[int]scanProc{10: {uidErr: syscall.EACCES, envErr: syscall.EACCES, ticks: after}}, HostUnreadable},
		{"missing at the owner read", launcher, map[int]scanProc{10: {uidErr: errNoProcess, envErr: errNoProcess, statFail: errNoProcess}}, HostClear},
		{"missing at the environment read", launcher, map[int]scanProc{10: gone}, HostClear},
		{"missing at the stat read", launcher, map[int]scanProc{10: {uid: me, envErr: syscall.EACCES, statFail: errNoProcess}}, HostClear},
		{"a zombie", launcher, map[int]scanProc{10: {uid: me, state: 'Z', ticks: after}}, HostClear},
		// A root-run cenci owns the kernel threads, which read an empty environment.
		{"a kernel thread of this user", launcher, map[int]scanProc{10: {uid: me, kernel: true, ticks: after}}, HostClear},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeHostTable(t, tc.table)
			if got := scanHost(context.Background(), hostTestID, tc.launcher); got != tc.want {
				t.Fatalf("scanHost = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHostScanUnprovenListing(t *testing.T) {
	cases := []struct {
		name string
		id   string
		pids []int
		err  error
		want HostScan
	}{
		{"a listing that fails", hostTestID, nil, syscall.EACCES, HostUnproven},
		{"a listing without pid 1", hostTestID, []int{10}, nil, HostHidden},
		{"a malformed launch ID", "short", []int{1}, nil, HostUnproven},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeScanSeams(t, func() ([]int, error) { return tc.pids, tc.err })
			procOwner = func(int) (int, error) { return os.Getuid() + 1, nil }
			if got := scanHost(context.Background(), tc.id, "4242"); got != tc.want {
				t.Fatalf("scanHost = %d, want %d", got, tc.want)
			}
		})
	}
}

// The time bound stops the scan: a context that ended proves nothing, and no
// further process is read.
func TestHostScanStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fakeScanSeams(t, func() ([]int, error) { return []int{1, 10, 11}, nil })
	reads := 0
	procOwner = func(int) (int, error) {
		reads++
		cancel()
		return os.Getuid() + 1, nil
	}

	if got := scanHost(ctx, hostTestID, "4242"); got != HostUnproven {
		t.Errorf("scanHost = %d, want HostUnproven", got)
	}
	if reads != 1 {
		t.Errorf("owner reads = %d, want 1: the scan stops with the context", reads)
	}
}

// The real scan against a real child. The launch ID is random because other test
// packages run in parallel and reuse the fixed ones.
func TestHostScanRealProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		if got := scanHost(context.Background(), hostTestID, ""); got != HostUnproven {
			t.Fatalf("scanHost = %d, want HostUnproven where no environment is readable", got)
		}
		return
	}
	id, err := sandbox.NewLaunchID()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), launchEntry(id))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	// A process just after Start can show an empty environment (waitLaunchEnv).
	deadline := time.Now().Add(2 * time.Second)
	got := scanHost(context.Background(), id, "")
	for got != HostCarries && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		got = scanHost(context.Background(), id, "")
	}
	if got != HostCarries {
		t.Fatalf("scanHost = %d, want the live child found", got)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	// Not HostClear: an unrelated unreadable process may make the answer unproven.
	if got := scanHost(context.Background(), id, ""); got == HostCarries {
		t.Fatal("scanHost still finds the exited child")
	}
}

// shiftStart returns a well-formed start identity that differs from s.
func shiftStart(t *testing.T, s string) string {
	t.Helper()
	if ticks, boot, ok := strings.Cut(s, "@"); ok {
		n, err := strconv.ParseUint(ticks, 10, 64)
		if err != nil {
			t.Fatalf("start %q: %v", s, err)
		}
		return strconv.FormatUint(n+1, 10) + "@" + boot
	}
	return "1999-01-01T00:00:00Z"
}

// waitLaunchEnv returns the last launch proof read for the process. It never
// fails the test itself, so a caller can assert every result.
//
// A process read just after Start can show an empty, unreadable or parent
// environment, so an unproven result is read again until limit passes. Yes and
// no are final.
func waitLaunchEnv(pid int, start, id string, limit time.Duration) launchProof {
	deadline := time.Now().Add(limit)
	for {
		proof := launchEnvMatches(pid, start, id)
		if proof != proofUnproven || !time.Now().Before(deadline) {
			return proof
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHostProcWaitLaunchEnv(t *testing.T) {
	alive := procInfo{ppid: 7, state: 'S', start: hostTestStart}
	type envRead struct {
		data []byte
		err  error
	}
	empty := envRead{}
	noEntry := envRead{data: environ("PATH=/bin", "HOME=/x")}
	denied := envRead{err: syscall.EACCES}
	entry := envRead{data: environ("PATH=/bin", launchEntry(hostTestID))}

	// long is never reached by a correct wait: those cases end on a proof.
	// short is what the case whose entry never appears waits out.
	const long, short = 2 * time.Second, 100 * time.Millisecond
	const alwaysAlive, moreThanOne = -1, -1
	tests := []struct {
		name  string
		reads []envRead // one per environment read; the last one repeats
		// aliveProcReads is how many process reads find the process before it
		// is gone. An attempt whose environment read is empty or fails takes
		// one; one that reads an environment takes two, before and after it.
		aliveProcReads int
		limit          time.Duration
		want           launchProof
		wantEnvReads   int
	}{
		{"an empty environ then the entry proves yes", []envRead{empty, entry}, alwaysAlive, long, proofYes, 2},
		{"an environ without the entry then the entry proves yes", []envRead{noEntry, entry}, alwaysAlive, long, proofYes, 2},
		{"a permission error then the entry proves yes", []envRead{denied, entry}, alwaysAlive, long, proofYes, 2},
		{"an entry that never appears is unproven after retries", []envRead{noEntry}, alwaysAlive, short, proofUnproven, moreThanOne},
		{"an already gone process proves no on the first attempt", []envRead{noEntry}, 0, long, proofNo, 0},
		{"a process gone after unproven reads proves no at the next attempt", []envRead{empty, denied, entry}, 2, long, proofNo, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			procReads, envReads := 0, 0
			fakeHostProc(t, func(int) (procInfo, error) {
				procReads++
				if tc.aliveProcReads != alwaysAlive && procReads > tc.aliveProcReads {
					return procInfo{}, errNoProcess
				}
				return alive, nil
			}, func(int) ([]byte, bool, error) {
				read := tc.reads[min(envReads, len(tc.reads)-1)]
				envReads++
				return read.data, false, read.err
			})

			if got := waitLaunchEnv(4242, hostTestStart, hostTestID, tc.limit); got != tc.want {
				t.Errorf("waitLaunchEnv = %d, want %d", got, tc.want)
			}
			switch {
			case tc.wantEnvReads == moreThanOne && envReads <= 1:
				t.Errorf("environment reads = %d, want more than 1", envReads)
			case tc.wantEnvReads != moreThanOne && envReads != tc.wantEnvReads:
				t.Errorf("environment reads = %d, want %d", envReads, tc.wantEnvReads)
			}
			// The first read that finds no process ends the wait.
			if tc.aliveProcReads != alwaysAlive && procReads != tc.aliveProcReads+1 {
				t.Errorf("process reads = %d, want %d", procReads, tc.aliveProcReads+1)
			}
		})
	}
}

func TestHostProcRealProcessLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no host process reader on this platform")
	}
	cmd := exec.Command("sleep", "60")
	cmd.Env = append(os.Environ(), launchEntry(hostTestID))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid

	info, err := readProc(pid)
	if err != nil {
		t.Fatalf("readProc(%d): %v", pid, err)
	}
	if info.start == "" || !wellFormedStart(info.start) {
		t.Fatalf("start identity %q is not well formed", info.start)
	}
	if info.ppid != os.Getpid() {
		t.Fatalf("ppid = %d, want %d", info.ppid, os.Getpid())
	}
	if got := checkProcess(pid, info.start); got != procAlive {
		t.Fatalf("live process = %d, want alive", got)
	}
	if got := checkProcess(pid, shiftStart(t, info.start)); got != procGone {
		t.Fatalf("pid with another start (reused pid) = %d, want gone", got)
	}
	if want := strconv.Itoa(os.Getpid()) + ":"; !strings.HasPrefix(coreInstance(pid), want) {
		t.Fatalf("coreInstance = %q, want prefix %q", coreInstance(pid), want)
	}
	if got := checkCoreInstance(pid, coreInstance(pid)); got != instanceSame {
		t.Fatalf("checkCoreInstance = %d, want same", got)
	}

	if runtime.GOOS == "linux" {
		const limit = 2 * time.Second
		if proof := waitLaunchEnv(pid, info.start, hostTestID, limit); proof != proofYes {
			t.Fatalf("waitLaunchEnv = %d after a limit of %v, want yes", proof, limit)
		}
	} else if proof := launchEnvMatches(pid, info.start, hostTestID); proof != proofUnproven {
		t.Fatalf("Darwin launchEnvMatches = %d, want unproven (never verified)", proof)
	}
	// Only after the launch ID was proven on Linux: before that, another ID
	// reads unproven whatever the check does.
	if wrong := launchEnvMatches(pid, info.start, hostTestOther); wrong != proofUnproven {
		t.Fatalf("another launch id = %d, want unproven", wrong)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := checkProcess(pid, info.start); got != procGone {
		t.Fatalf("exited process = %d, want gone", got)
	}
	if got := launchEnvMatches(pid, info.start, hostTestID); got != proofNo {
		t.Fatalf("exited process launchEnvMatches = %d, want no", got)
	}
}

func TestHostProcRealEnvironCapNeverProvesTheEntryBeyondIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the environ reader is Linux only")
	}
	start, err := readProc(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(t *testing.T, content []byte) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "environ")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		orig := readProcFile
		t.Cleanup(func() { readProcFile = orig })
		readProcFile = func(p string, limit int) ([]byte, bool, error) {
			if strings.HasSuffix(p, "/environ") {
				return readBounded(path, limit)
			}
			return orig(p, limit)
		}
	}
	t.Run("an entry beyond the cap is unproven", func(t *testing.T) {
		serve(t, append(environ("PAD="+strings.Repeat("x", hostTestEnvCap)), environ(launchEntry(hostTestID))...))
		if got := launchEnvMatches(os.Getpid(), start.start, hostTestID); got != proofUnproven {
			t.Fatalf("launchEnvMatches = %d, want unproven", got)
		}
	})
	t.Run("an entry within a small environ is proven", func(t *testing.T) {
		serve(t, environ("A=b", launchEntry(hostTestID)))
		if got := launchEnvMatches(os.Getpid(), start.start, hostTestID); got != proofYes {
			t.Fatalf("launchEnvMatches = %d, want yes", got)
		}
	})
	t.Run("an empty environ file is unproven", func(t *testing.T) {
		serve(t, nil)
		if got := launchEnvMatches(os.Getpid(), start.start, hostTestID); got != proofUnproven {
			t.Fatalf("launchEnvMatches = %d, want unproven", got)
		}
	})
}
