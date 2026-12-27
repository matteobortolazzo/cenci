package refinerun

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// bootIDPath is the kernel's per-boot random id. Clock ticks restart at every
// boot, so a start time is only comparable together with it.
const bootIDPath = "/proc/sys/kernel/random/boot_id"

// osReadProc reads one process from /proc. The start identity is
// `<starttime ticks>@<boot_id>`. The boot id is read first: when it is
// unreadable /proc is not usable (not mounted, or hidden), and every pid would
// look missing, so no read of that kind may report a process gone. A missing
// stat file (ENOENT, or ESRCH from a process that exits mid-read) is
// errNoProcess; every other failure is an unreadable process.
func osReadProc(pid int) (procInfo, error) {
	boot, err := readBootID()
	if err != nil {
		return procInfo{}, err
	}
	data, capped, err := readProcFile("/proc/"+strconv.Itoa(pid)+"/stat", maxStatBytes)
	if err != nil {
		return procInfo{}, classifyProcErr(err)
	}
	if capped {
		return procInfo{}, errProcMalformed
	}
	st, err := parseProcStat(data)
	if err != nil {
		return procInfo{}, err
	}
	return procInfo{ppid: st.ppid, state: st.state, start: st.ticks + "@" + boot, kernel: st.kernel}, nil
}

// osReadEnv reads at most maxEnvironBytes of /proc/<pid>/environ. capped
// reports that the file held more.
func osReadEnv(pid int) ([]byte, bool, error) {
	data, capped, err := readProcFile("/proc/"+strconv.Itoa(pid)+"/environ", maxEnvironBytes)
	if err != nil {
		return nil, false, classifyProcErr(err)
	}
	return data, capped, nil
}

// osListPids lists the process IDs under /proc.
func osListPids() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, errProcUnreadable
	}
	var pids []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// osProcOwner reads a process's real uid from its status file. The owner of the
// /proc files will not do: those of a non-dumpable process belong to root.
func osProcOwner(pid int) (int, error) {
	data, _, err := readProcFile("/proc/"+strconv.Itoa(pid)+"/status", maxStatusBytes)
	if err != nil {
		return 0, classifyProcErr(err)
	}
	return parseStatusUID(data)
}

// readBootID reads and validates the kernel boot id.
func readBootID() (string, error) {
	data, capped, err := readProcFile(bootIDPath, maxBootIDBytes)
	if err != nil || capped {
		return "", errProcUnreadable
	}
	boot := strings.TrimSpace(string(data))
	if !validBootID(boot) {
		return "", errProcMalformed
	}
	return boot, nil
}

// classifyProcErr maps a /proc read error: a missing file or ESRCH is the
// process being gone, anything else is an unreadable process.
func classifyProcErr(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return errNoProcess
	}
	return errProcUnreadable
}
