package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// The launch watchdog (#1884) runs detached with stdio on the null device, so
// its Notes and Errors go to a bounded per-launch log under the user state
// directory, and a final failure leaves a marker that `cenci sandbox
// reap-orphans` reports. The directory follows internal/hookhealth's rules: a
// leaf created 0700, trusted only when it is not a symlink, is a directory,
// is owned by this uid and is not group/other writable; anything else is
// never written.

const (
	// maxWatchLogBytes caps one launch's log.
	maxWatchLogBytes = 16 << 10
	// watchRecordTTL is how long a failure marker and its log are kept.
	watchRecordTTL = 7 * 24 * time.Hour
)

// watchStateDir is $XDG_STATE_HOME/cenci/launch-watch (or
// $HOME/.local/state/...), "" when neither resolves to an absolute path.
func watchStateDir() string {
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home := os.Getenv("HOME")
		if !filepath.IsAbs(home) {
			return ""
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "cenci", "launch-watch")
}

// trustedDir reports whether path is a directory the store may write to.
func trustedDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// ensureWatchDir creates the store (parent 0755, leaf 0700) when absent and
// returns it only when it is trusted.
func ensureWatchDir() string {
	dir := watchStateDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if os.MkdirAll(filepath.Dir(dir), 0o755) != nil {
			return ""
		}
		_ = os.Mkdir(dir, 0o700)
	}
	if !trustedDir(dir) {
		return ""
	}
	return dir
}

// boundedLog appends to one launch's log and silently drops everything past
// maxWatchLogBytes. Write never fails its caller.
type boundedLog struct {
	f    *os.File
	left int64
}

func (l *boundedLog) Write(p []byte) (int, error) {
	if l == nil || l.f == nil || l.left <= 0 {
		return len(p), nil
	}
	chunk := p
	if int64(len(chunk)) > l.left {
		chunk = chunk[:l.left]
	}
	n, _ := l.f.Write(chunk)
	l.left -= int64(n)
	return len(p), nil
}

// openWatchLog opens dir/<id>.log for appending (0600, never through a
// symlink, only a regular file). A nil log discards.
func openWatchLog(dir, id string) *boundedLog {
	if dir == "" {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil
	}
	return &boundedLog{f: f, left: maxWatchLogBytes - info.Size()}
}

// markWatchFailure atomically writes dir/<id>.failed with one line.
func markWatchFailure(dir, id string, now time.Time, cause error) {
	if dir == "" {
		return
	}
	f, err := os.CreateTemp(dir, "."+id+".*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	msg := cause.Error()
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	_, werr := fmt.Fprintf(f, "%d %q\n", now.Unix(), msg)
	if cerr := f.Close(); werr != nil || cerr != nil || os.Chmod(tmp, 0o600) != nil ||
		os.Rename(tmp, filepath.Join(dir, id+".failed")) != nil {
		_ = os.Remove(tmp)
	}
}

// RunWatchLaunch is the `cenci sandbox watch-launch` body: WatchLaunch with
// its output in the launch's log. A clean run removes the log; a failed kill
// keeps it and leaves a failure marker. A ctx that ended while the owner was
// still alive (SIGTERM before the launch ended) is logged without a marker:
// the orphan reaper covers that launch.
func RunWatchLaunch(ctx context.Context, w LaunchWatch, o WatchOptions) error {
	dir := ""
	if sandbox.ValidLaunchID(w.LaunchID) {
		dir = ensureWatchDir()
	}
	log := openWatchLog(dir, w.LaunchID)
	err := WatchLaunch(ctx, w, o, log, log)
	switch {
	case err == nil:
		if log != nil {
			_ = log.f.Close()
			_ = os.Remove(filepath.Join(dir, w.LaunchID+".log"))
		}
		return nil
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || IsWatchUsageError(err):
		_, _ = fmt.Fprintf(log, "Note: the watchdog stopped before launch %s ended: %v\n", w.LaunchID, err)
	default:
		_, _ = fmt.Fprintf(log, "Error: %v\n", err)
		markWatchFailure(dir, w.LaunchID, time.Now(), err)
	}
	if log != nil {
		_ = log.f.Close()
	}
	return err
}

// ReportWatchFailures prints one Note per launch whose watchdog could not stop
// it, naming its log, and removes markers and logs older than watchRecordTTL.
// It reads only a trusted store and never fails.
func ReportWatchFailures(stdout io.Writer, now time.Time) {
	dir := watchStateDir()
	if dir == "" || !trustedDir(dir) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var failed []string
	for _, e := range entries {
		id, kind, ok := strings.Cut(e.Name(), ".")
		if !ok || !sandbox.ValidLaunchID(id) || (kind != "failed" && kind != "log") || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > watchRecordTTL {
			_ = os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		if kind == "failed" {
			failed = append(failed, id)
		}
	}
	sort.Strings(failed)
	for _, id := range failed {
		_, _ = fmt.Fprintf(stdout, "Note: the launch watchdog could not stop launch %s after its Herdr terminal ended; see %s. The orphan reaper still checks it.\n", id, filepath.Join(dir, id+".log"))
	}
}
