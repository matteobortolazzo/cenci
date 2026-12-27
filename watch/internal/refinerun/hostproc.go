package refinerun

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// Host-process evidence (#1799): bounded readers that say whether the process a
// record names is still the same process, and which parent it runs under, and a
// scan for any process carrying a launch ID (#2151). They never decide an exit
// from a read failure: every read error is unknown, and only a positive answer
// (the process is missing, a zombie, or has another start time or boot) is gone.
// Nothing here echoes a probed value into an error.

// procStatus is the closed set of answers to "is the recorded process alive".
// The zero value is procUnknown, so an unset or unreadable status never reads
// as an exit.
type procStatus int

const (
	// procUnknown means the process could not be judged (the zero value): a
	// read failed, or the record carried no usable evidence.
	procUnknown procStatus = iota
	// procAlive means the process exists with the recorded start identity.
	procAlive
	// procGone means the recorded process no longer exists: it is missing, a
	// zombie or dead, or its pid now has another start time or another boot.
	procGone
)

// launchProof is the closed set of answers to "does the recorded process
// carry this launch ID", three-valued so that "could not read it" is never
// mistaken for "does not carry it". The zero value is proofUnproven.
type launchProof int

const (
	// proofUnproven means nothing was proven (the zero value): an unreadable,
	// empty or capped environment, a live process without the entry, or no
	// usable evidence. It must never delete a record or allow a second launch.
	proofUnproven launchProof = iota
	// proofNo means the recorded process is gone, so no process of that launch
	// remains through this evidence. It is the only value that may prove an exit.
	proofNo
	// proofYes means the recorded process is alive with the recorded start and
	// carries the exact launch-ID entry, with the start unchanged after the
	// environment read.
	proofYes
)

// instanceVerdict is the closed set of answers to "is the terminal still under
// the Core instance recorded at Confirm". The zero value is instanceUnknown.
type instanceVerdict int

const (
	// instanceUnknown means the comparison has no evidence on one side (the
	// zero value): nothing was recorded, the terminal has no usable parent
	// (reparented to pid 1) or a read failed. It is neither a match nor a
	// mismatch.
	instanceUnknown instanceVerdict = iota
	// instanceSame means the terminal's parent pid and parent start equal the
	// recorded instance.
	instanceSame
	// instanceDifferent means both sides have evidence and they differ: Core
	// restarted or the terminal now runs under another parent.
	instanceDifferent
)

// HostScan is the closed set of answers to "does a host process of this user
// carry this launch ID". The zero value is HostUnproven.
type HostScan int

const (
	// HostUnproven means nothing was proven (the zero value).
	HostUnproven HostScan = iota
	// HostUnreadable means a process that may be of the launch cannot be read.
	HostUnreadable
	// HostHidden means the process list was read but is incomplete (hidepid).
	HostHidden
	// HostCarries means a process carries the launch ID.
	HostCarries
	// HostClear means no process carries the launch ID.
	HostClear
)

// scanHost is the real Seams.HostLaunch: it looks for the exact entry
// `sandbox.RunLaunchIDEnvName=<launchID>` in the environment of every process of
// this user. A process whose owner cannot be read counts as this user's, and a
// match holds even in a capped read. A failed, empty or capped read without a
// match is HostUnreadable unless the process is then missing, a zombie, a kernel
// thread or started before the launcher, whose start in bare clock ticks is
// launcherStart. A malformed launch ID or a failed listing (always on Darwin) is
// HostUnproven, and a listing without pid 1 is HostHidden. A context that ends
// stops the scan as HostUnproven.
func scanHost(ctx context.Context, launchID, launcherStart string) HostScan {
	if !sandbox.ValidLaunchID(launchID) {
		return HostUnproven
	}
	pids, err := listPids()
	if err != nil {
		return HostUnproven
	}
	// A /proc that hides processes hides this user's non-dumpable ones too.
	if !slices.Contains(pids, 1) {
		return HostHidden
	}
	entry := sandbox.RunLaunchIDEnvName + "=" + launchID
	own := os.Getuid()
	answer := HostClear
	for _, pid := range pids {
		if ctx.Err() != nil {
			return HostUnproven
		}
		uid, err := procOwner(pid)
		if errors.Is(err, errNoProcess) || (err == nil && uid != own) {
			continue
		}
		data, capped, err := readEnv(pid)
		if err == nil && hasEnvEntry(data, entry) {
			return HostCarries
		}
		complete := err == nil && !capped && len(data) > 0
		// Keep scanning past an unreadable process: a later one may carry.
		if !complete && !errors.Is(err, errNoProcess) && mayBeOfLaunch(pid, launcherStart) {
			answer = HostUnreadable
		}
	}
	return answer
}

// mayBeOfLaunch reports whether pid, whose environment could not be read, may
// belong to a launch of the launcher that started at launcherStart. It reads the
// process after that failed read.
func mayBeOfLaunch(pid int, launcherStart string) bool {
	info, err := readProc(pid)
	switch {
	case errors.Is(err, errNoProcess):
		return false
	case err != nil:
		return true
	}
	return !deadState(info.state) && !info.kernel && !startedBefore(info.start, launcherStart)
}

// startedBefore compares the clock ticks of a start identity with a launcher's
// bare ticks. The launcher's own tick is not before, and neither is anything
// when either side does not parse.
func startedBefore(start, launcherStart string) bool {
	ticks, _, _ := strings.Cut(start, "@")
	started, err := strconv.ParseUint(ticks, 10, 64)
	if err != nil {
		return false
	}
	launcher, err := strconv.ParseUint(launcherStart, 10, 64)
	return err == nil && started < launcher
}

const (
	// maxEnvironBytes bounds a /proc/<pid>/environ read (256 KiB). A read that
	// reaches it is capped and proves nothing: the entry may lie beyond the cap,
	// and a truncated last entry may be a prefix of a longer value
	// (watch/docs/error-handling.md, truncation rule).
	maxEnvironBytes = 256 * 1024
	// maxStatBytes bounds a /proc/<pid>/stat read; a real line is far shorter.
	maxStatBytes = 8 * 1024
	// maxStatusBytes bounds a /proc/<pid>/status read; the Uid line is near the
	// top, so a longer file still yields it.
	maxStatusBytes = 8 * 1024
	// pfKthread is the kernel's PF_KTHREAD flag in a stat line's flags.
	pfKthread = 0x00200000
	// maxBootIDBytes bounds the /proc/sys/kernel/random/boot_id read.
	maxBootIDBytes = 128
	// maxBootIDLen is the longest accepted boot id (a UUID is 36 bytes).
	maxBootIDLen = 64
)

var (
	// errNoProcess is the reader's one "the process does not exist" answer:
	// ENOENT/ESRCH on Linux, or the Darwin ps classification. Anything else a
	// reader returns is a failed read, which is unknown, never gone.
	errNoProcess = errors.New("no such process")
	// errProcUnreadable is a reader failure with no more specific fixed reason.
	errProcUnreadable = errors.New("host process read failed")
	// errProcMalformed is a read whose content could not be parsed.
	errProcMalformed = errors.New("host process output is malformed")
)

// procInfo is what a platform reader learns about one process.
type procInfo struct {
	// ppid is the parent pid.
	ppid int
	// state is the first character of the process state (`Z` is a zombie).
	state byte
	// start is the start identity: `<starttime ticks>@<boot_id>` on Linux, or
	// the UTC lstart in RFC 3339 on Darwin. Two reads of one process agree;
	// a reused pid or another boot differs.
	start string
	// kernel is true for a Linux kernel thread.
	kernel bool
}

// The platform seams. hostproc_linux.go and hostproc_darwin.go provide the
// defaults; tests replace them, so a read failure is injected without file
// modes (a root test runner bypasses those).
var (
	// readProc reads one process. It returns errNoProcess only for a process
	// that is positively missing.
	readProc = osReadProc
	// readEnv reads at most maxEnvironBytes of a process's environment and
	// reports whether the read reached that cap.
	readEnv = osReadEnv
	// readProcFile reads at most limit bytes of a /proc file and reports
	// whether the file held more. It is the seam under the Linux reader.
	readProcFile = readBounded
	// listPids lists the process IDs of the host.
	listPids = osListPids
	// procOwner reads a process's real uid.
	procOwner = osProcOwner
)

// checkProcess reports whether the process recorded as pid with start identity
// recordedStart is still that process. A missing process, a zombie or dead
// process (state Z or X), a different start time and a different boot ID are
// gone; any other read error is unknown, never gone. A host launch with empty
// evidence (pid <= 0, an empty or malformed recordedStart) has nothing to
// compare and is always unknown: it can never prove an exit.
func checkProcess(pid int, recordedStart string) procStatus {
	if pid <= 0 || !wellFormedStart(recordedStart) {
		return procUnknown
	}
	info, err := readProc(pid)
	if err != nil {
		if errors.Is(err, errNoProcess) {
			return procGone
		}
		return procUnknown
	}
	if deadState(info.state) || info.start != recordedStart {
		return procGone
	}
	return procAlive
}

// hasEnvEntry reports whether entry is a whole NUL-separated entry of an
// environment read.
func hasEnvEntry(data []byte, entry string) bool {
	return slices.Contains(strings.Split(string(data), "\x00"), entry)
}

// launchEnvMatches reports whether the process recorded as pid with start
// identity startIdentity carries the launch ID id in its environment, as the
// exact entry `sandbox.RunLaunchIDEnvName=<id>` (the whole NUL-separated entry
// must match).
//
//   - proofNo only when the recorded process is gone (checkProcess is
//     procGone), including a start identity that changed between the two reads
//     around the environment read.
//   - proofYes only when the process is alive with the recorded start, the entry
//     is present and the start, re-read after the environment, still equals the
//     recorded one.
//   - proofUnproven for everything else: an alive process without the entry, a
//     capped (256 KiB) read even when the entry shows in its prefix, an empty
//     or unreadable environment, a failed start read and every Darwin host
//     launch. It must never delete a record or allow a duplicate launch.
//
// Empty evidence (pid <= 0, an empty start or a launch ID that is not 32
// lowercase hex) is always proofUnproven, never proofNo.
func launchEnvMatches(pid int, startIdentity, id string) launchProof {
	if !sandbox.ValidLaunchID(id) {
		return proofUnproven
	}
	switch checkProcess(pid, startIdentity) {
	case procGone:
		return proofNo
	case procAlive:
	default:
		return proofUnproven
	}
	data, capped, err := readEnv(pid)
	if err != nil || capped || len(data) == 0 {
		return proofUnproven
	}
	found := hasEnvEntry(data, sandbox.RunLaunchIDEnvName+"="+id)
	// The environment belongs to the recorded process only if its start did not
	// change while it was read.
	switch checkProcess(pid, startIdentity) {
	case procGone:
		return proofNo
	case procAlive:
		if found {
			return proofYes
		}
	}
	return proofUnproven
}

// coreInstance derives the Core instance of the terminal process pid: the
// terminal's parent pid and that parent's start identity, as
// `<ppid>:<ppid start>`. It is read once at Confirm and again at each check, so
// a reparented terminal never matches. A killed Core server is not such a case:
// the launched program keeps its pid and start time after the server is killed
// and restarted.
//
// A parent pid of 1 or lower is no evidence (an orphan reparented to init, or
// no parent at all): the result is empty, and checkCoreInstance reports unknown
// for it. An unreadable or exited terminal or parent is empty too.
//
// Known gap: Herdr Core 0.1.23 reports no instance id, and the terminal's
// parent is not the server. So the instance proves only that this parent is
// unchanged, not that the server is: the program keeps its pid and start time
// after the server is killed and restarted
// (TestHerdrCoreOnlyServerKilledLeavesTheProgramRunning). The two reads are not
// atomic: a parent pid reused between them is the accepted residual.
func coreInstance(pid int) string {
	if pid <= 0 {
		return ""
	}
	term, err := readProc(pid)
	if err != nil || deadState(term.state) || term.ppid <= 1 {
		return ""
	}
	parent, err := readProc(term.ppid)
	if err != nil || deadState(parent.state) || parent.start == "" {
		return ""
	}
	return strconv.Itoa(term.ppid) + ":" + parent.start
}

// checkCoreInstance compares the terminal pid's current Core instance with the
// recorded one. An empty recorded instance, a terminal with no usable parent
// now (reparented to pid 1) and any read failure are instanceUnknown, never a
// match and never a mismatch.
func checkCoreInstance(pid int, recorded string) instanceVerdict {
	if recorded == "" {
		return instanceUnknown
	}
	current := coreInstance(pid)
	switch current {
	case "":
		return instanceUnknown
	case recorded:
		return instanceSame
	default:
		return instanceDifferent
	}
}

// deadState reports a /proc or ps state letter that is an exited process: a
// zombie (Z) or dead (X, x).
func deadState(state byte) bool {
	return state == 'Z' || state == 'X' || state == 'x'
}

// wellFormedStart reports whether s is a start identity this package writes:
// `<digits>@<boot id>` or an RFC 3339 time. A record whose start is neither is
// not evidence, and judging it would read a corrupt record as an exit.
func wellFormedStart(s string) bool {
	if _, err := time.Parse(time.RFC3339, s); err == nil {
		return true
	}
	ticks, boot, ok := strings.Cut(s, "@")
	if !ok || ticks == "" || !validBootID(boot) {
		return false
	}
	_, err := strconv.ParseUint(ticks, 10, 64)
	return err == nil
}

// validBootID reports whether s looks like a kernel boot id: 1..64 hex digits
// and dashes.
func validBootID(s string) bool {
	if s == "" || len(s) > maxBootIDLen {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') && r != '-' {
			return false
		}
	}
	return true
}

// procStat is the part of a /proc/<pid>/stat line the readers use.
type procStat struct {
	// ppid is field 4.
	ppid int
	// state is the first byte of field 3.
	state byte
	// ticks is field 22, the start time in clock ticks since boot.
	ticks string
	// kernel is the PF_KTHREAD bit of field 9.
	kernel bool
}

// parseProcStat reads the parent pid (field 4), state (field 3), flags (field 9)
// and start time (field 22) of a /proc/<pid>/stat line. The command name is
// field 2 and may hold spaces and parentheses, so the fields are counted from the
// last ')'. It mirrors capacity's parser, which is deliberately not shared or
// modified.
func parseProcStat(data []byte) (procStat, error) {
	s := string(data)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || !strings.Contains(s[:end], "(") {
		return procStat{}, errProcMalformed
	}
	fields := strings.Fields(s[end+1:])
	// fields[0] is field 3, so field 4 is fields[1] and field 22 is fields[19].
	if len(fields) < 20 || fields[0] == "" {
		return procStat{}, errProcMalformed
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return procStat{}, errProcMalformed
	}
	// The kernel prints the flags unsigned.
	flags, err := strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		return procStat{}, errProcMalformed
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return procStat{}, errProcMalformed
	}
	return procStat{ppid: ppid, state: fields[0][0], ticks: fields[19], kernel: flags&pfKthread != 0}, nil
}

// parseStatusUID reads the real uid, the first id of the Uid line, of a
// /proc/<pid>/status file.
func parseStatusUID(data []byte) (int, error) {
	for line := range strings.SplitSeq(string(data), "\n") {
		ids, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		fields := strings.Fields(ids)
		if len(fields) != 4 {
			break
		}
		uid, err := strconv.Atoi(fields[0])
		if err != nil {
			break
		}
		return uid, nil
	}
	return 0, errProcMalformed
}

// readBounded reads at most limit bytes of path and reports whether the file
// held more than limit (the returned data is then exactly limit bytes).
func readBounded(path string, limit int) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

// lstartFields is the field count of an lstart value: `Mon Jan  2 15:04:05 2006`.
const lstartFields = 5

// parseLstart converts the fields of an `lstart` column (C locale, UTC) to an
// RFC 3339 UTC start identity. Its resolution is one second.
func parseLstart(fields []string) (string, error) {
	if len(fields) != lstartFields {
		return "", errProcMalformed
	}
	t, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(fields, " "))
	if err != nil {
		return "", errProcMalformed
	}
	return t.UTC().Format(time.RFC3339), nil
}

// parsePSRows parses the Darwin ps output into rows. Any malformed or
// duplicated row fails the whole read: a half-understood listing proves nothing.
func parsePSRows(out []byte) (map[int]procInfo, error) {
	rows := make(map[int]procInfo)
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		// pid ppid stat lstart(5 fields)
		if len(fields) != 3+lstartFields {
			return nil, errProcMalformed
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			return nil, errProcMalformed
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil || ppid < 0 {
			return nil, errProcMalformed
		}
		start, err := parseLstart(fields[3:])
		if err != nil {
			return nil, err
		}
		if _, dup := rows[pid]; dup {
			return nil, errProcMalformed
		}
		rows[pid] = procInfo{ppid: ppid, state: fields[2][0], start: start}
	}
	return rows, nil
}

// classifyPS turns a Darwin `ps -p <target>,<own>` result into the target's
// process. `ps` exits 1 with an empty listing when no pid matches, which is
// also what a ps that is itself denied looks like, so the target is reported
// missing (errNoProcess) only when the caller's own pid is in the same listing
// and the target's is not, with exit code 1. Every other outcome that is not a
// target row (both rows absent, any other exit code, a malformed or unexpected
// row) is a failed read, never gone.
func classifyPS(exitCode int, stdout []byte, target, own int) (procInfo, error) {
	rows, err := parsePSRows(stdout)
	if err != nil {
		return procInfo{}, err
	}
	for pid := range rows {
		if pid != target && pid != own {
			return procInfo{}, errProcMalformed
		}
	}
	if exitCode != 0 && exitCode != 1 {
		return procInfo{}, errProcUnreadable
	}
	if info, ok := rows[target]; ok {
		return info, nil
	}
	if _, ok := rows[own]; ok && exitCode == 1 {
		return procInfo{}, errNoProcess
	}
	return procInfo{}, errProcUnreadable
}
