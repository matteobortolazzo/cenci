package babysit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// ActiveLocalModeRepos includes armed monitors outside dispatch enrollment.
// A fleet-wide merge switch affects their PRs as well.
func ActiveLocalModeRepos() ([]string, error) {
	active, err := modeSupervisorInventory()
	if err != nil {
		return nil, err
	}
	repos := map[string]bool{}
	for _, s := range active {
		repos[strings.ToLower(s.Repo)] = true
	}
	return slices.Sorted(maps.Keys(repos)), nil
}

// CheckLocalModeSupport requires positive evidence from every live supervisor
// of repo, or every supervisor when enabling a fleet-wide control (repo == "").
func CheckLocalModeSupport(repo string) error {
	active, err := modeSupervisorInventory()
	if err != nil {
		return err
	}
	var old []string
	for _, s := range active {
		if (repo == "" || strings.EqualFold(s.Repo, repo)) && !s.LocalModeSupport {
			old = append(old, s.Repo+"#"+s.PR)
		}
	}
	if len(old) > 0 {
		return fmt.Errorf("local mode enforcement unverified for %s; update cenci, stop and re-arm those babysit supervisors", strings.Join(old, ", "))
	}
	return nil
}

// An existing state carries evidence only for its owner. A lock with no
// matching live state is a worker in an unknown or transitional state.
func modeSupervisorInventory() ([]State, error) {
	dir, err := stateDir("")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("babysit inventory unreadable: %w", err)
	}
	active := []State{}
	owners := map[string]int{}
	var locks []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".json.lock") {
			locks = append(locks, name)
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := readModeRecord(path, 16<<20)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var s State
		if err != nil || json.Unmarshal(data, &s) != nil || s.Repo == "" || s.PR == "" || path != statePath(dir, s.Repo, s.PR) {
			return nil, fmt.Errorf("babysit inventory unreadable: verify supervisor state %q before setup", name)
		}
		owners[name] = s.PID
		alive := s.PID > 0 && !processGone(s.PID)
		switch {
		case alive && processOwned(s.PID, s.PR):
		case alive && !processForeign(s.PID, s.PR):
			// A hidden PID could still be the supervisor, so it stays active,
			// but it is no evidence that the supervisor understands this
			// capability.
			s.LocalModeSupport = false
		case !supervisorLive(s):
			// Gone, or a live PID that is definitely another process (recycled
			// after a reboot): no supervisor, the same verdict supervisorLive
			// gives everywhere else.
			continue
		}
		active = append(active, s)
	}
	for _, name := range locks {
		data, err := readModeRecord(filepath.Join(dir, name), 128)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || parseErr != nil || pid <= 0 || (!processGone(pid) && owners[strings.TrimSuffix(name, ".lock")] != pid) {
			return nil, fmt.Errorf("babysit ownership unverified: check %q and retry once arming finishes", name)
		}
	}
	return active, nil
}

// A diagnostics probe must not block on a FIFO or allocate unbounded input.
func readModeRecord(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("expected a regular supervisor record")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("supervisor record exceeds size limit")
	}
	return data, err
}
