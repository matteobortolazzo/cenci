package capacity

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// storeDirs returns a state root, the capacity parent and the capacity
// directory under it. Nothing is created.
func storeDirs(t *testing.T) (root, parent, dir string) {
	t.Helper()
	root = t.TempDir()
	parent = filepath.Join(root, "cenci")
	return root, parent, filepath.Join(parent, "capacity")
}

// trustedDir creates the capacity directory and its parent at 0700.
func trustedDir(t *testing.T) string {
	t.Helper()
	_, parent, dir := storeDirs(t)
	for _, p := range []string{parent, dir} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestStoreReadLedgerFileUsesLedgerBound(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	data := strings.Repeat("x", LedgerFileLimit)
	if err := s.WriteFile("state", []byte(data)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadFile("state"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("ordinary read: %v, want the smaller cap", err)
	}
	if got, ok, err := s.ReadLedgerFile("state"); err != nil || !ok || string(got) != data {
		t.Fatalf("ledger read: %d bytes, exists=%t, err=%v", len(got), ok, err)
	}
	if err := s.WriteFile("state", []byte(data+"x")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadLedgerFile("state"); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("oversize ledger: %v, want ErrNotRegular", err)
	}
}

func TestStoreReadLedgerFileChecksOpenedFilePermissions(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	if err := s.WriteFile("state", []byte("safe")); err != nil {
		t.Fatal(err)
	}
	afterReadLstat = func() {
		if err := os.Chmod(filepath.Join(dir, "state"), 0o622); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { afterReadLstat = nil })
	if data, _, err := s.ReadLedgerFile("state"); !errors.Is(err, ErrUntrusted) || data != nil {
		t.Fatalf("read a writable ledger: %q, err=%v", data, err)
	}
}

func TestStoreWithReadLockCreatesNothingAndDetectsFirstWriter(t *testing.T) {
	_, parent, dir := storeDirs(t)
	s := NewStore(dir)
	called := false
	read := func() error { called = true; return nil }
	if err := s.WithReadLock(read); err != nil || called {
		t.Fatalf("absent store: called=%t, err=%v", called, err)
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created a directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.WithReadLock(read); err != nil || !called || len(listDir(t, dir)) != 0 {
		t.Fatalf("store with no lock: called=%t, err=%v", called, err)
	}
	writer := NewStore(dir)
	if err := s.WithReadLock(func() error {
		return writer.WithLock(func() error { return writer.WriteFile("record", []byte("first")) })
	}); !errors.Is(err, ErrRaced) {
		t.Fatalf("concurrent first write: %v, want ErrRaced", err)
	}
	writer.lockTimeout = time.Millisecond
	if err := s.WithReadLock(func() error {
		return writer.WithLock(func() error { return nil })
	}); !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("concurrent second write: %v, want ErrLockUnavailable", err)
	}
}

func TestDir(t *testing.T) {
	t.Run("absolute XDG_STATE_HOME wins", func(t *testing.T) {
		state := t.TempDir()
		t.Setenv("XDG_STATE_HOME", state)
		t.Setenv("HOME", t.TempDir())
		if got, want := Dir(), filepath.Join(state, "cenci", "capacity"); got != want {
			t.Fatalf("Dir() = %q, want %q", got, want)
		}
	})
	t.Run("relative XDG_STATE_HOME falls back to HOME", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("XDG_STATE_HOME", "relative/state")
		t.Setenv("HOME", home)
		if got, want := Dir(), filepath.Join(home, ".local", "state", "cenci", "capacity"); got != want {
			t.Fatalf("Dir() = %q, want %q", got, want)
		}
	})
	t.Run("nothing resolves", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("HOME", "")
		if got := Dir(); got != "" {
			t.Fatalf("Dir() = %q, want empty", got)
		}
	})
}

func TestStoreWriteFileCreatesHardenedDirectoryAndFile(t *testing.T) {
	_, parent, dir := storeDirs(t)
	s := NewStore(dir)

	if err := s.WriteFile("state.json", []byte("payload")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	for _, p := range []string{parent, dir} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s mode = %o, want 0700", filepath.Base(p), perm)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want 0600", perm)
	}
	got, exists, err := s.ReadFile("state.json")
	if err != nil || !exists || string(got) != "payload" {
		t.Fatalf("ReadFile = %q, %v, %v", got, exists, err)
	}
	for _, name := range listDir(t, dir) {
		if strings.HasSuffix(name, ".tmp") {
			t.Errorf("temp file %q left behind", name)
		}
	}
}

func TestStoreWriteFileReplacesExistingContent(t *testing.T) {
	s := NewStore(trustedDir(t))
	for _, content := range []string{"first", "second"} {
		if err := s.WriteFile("state.json", []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := s.ReadFile("state.json")
	if err != nil || string(got) != "second" {
		t.Fatalf("ReadFile = %q, %v; want second", got, err)
	}
}

func TestStoreReadFileAbsentIsNotAnError(t *testing.T) {
	s := NewStore(trustedDir(t))
	got, exists, err := s.ReadFile("missing.json")
	if err != nil || exists || got != nil {
		t.Fatalf("ReadFile = %q, %v, %v; want nil, false, nil", got, exists, err)
	}
}

func TestStoreRejectsUntrustedDirectories(t *testing.T) {
	cases := map[string]func(t *testing.T) string{
		"symlinked capacity directory": func(t *testing.T) string {
			_, parent, dir := storeDirs(t)
			target := filepath.Join(t.TempDir(), "elsewhere")
			for _, p := range []string{parent, target} {
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"symlinked parent directory": func(t *testing.T) string {
			_, parent, dir := storeDirs(t)
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.MkdirAll(filepath.Join(target, "capacity"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, parent); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"group-writable capacity directory": func(t *testing.T) string {
			dir := trustedDir(t)
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"world-writable capacity directory": func(t *testing.T) string {
			dir := trustedDir(t)
			if err := os.Chmod(dir, 0o707); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"capacity path is a regular file": func(t *testing.T) string {
			_, parent, dir := storeDirs(t)
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dir
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			s := NewStore(dir)

			if err := s.WriteFile("state.json", []byte("payload")); !errors.Is(err, ErrUntrusted) {
				t.Errorf("WriteFile err = %v, want ErrUntrusted", err)
			}
			if _, _, err := s.ReadFile("state.json"); !errors.Is(err, ErrUntrusted) {
				t.Errorf("ReadFile err = %v, want ErrUntrusted", err)
			}
			if err := s.WithLock(func() error { return nil }); !errors.Is(err, ErrUntrusted) {
				t.Errorf("WithLock err = %v, want ErrUntrusted", err)
			}
			// Whatever the path resolves to must hold nothing we wrote.
			resolved, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(resolved); err == nil && info.IsDir() {
				if names := listDir(t, resolved); len(names) != 0 {
					t.Errorf("files written through the untrusted path: %v", names)
				}
			}
		})
	}
}

// An unprivileged test cannot chown a directory, so it runs the store as a uid
// that is not the directory's owner: to the store the 0700, otherwise valid
// directory is then foreign-owned. The same store under the real uid works, so
// the uid is what flips the outcome.
func TestStoreRefusesForeignOwnedDirectoryWithoutTouchingIt(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	if err := s.WriteFile("state.json", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	namesBefore := listDir(t, dir)

	s.uid = func() int { return os.Getuid() + 1 }

	if err := s.WriteFile("state.json", []byte("replacement")); !errors.Is(err, ErrUntrusted) {
		t.Errorf("WriteFile err = %v, want ErrUntrusted", err)
	}
	if data, _, err := s.ReadFile("state.json"); !errors.Is(err, ErrUntrusted) || data != nil {
		t.Errorf("ReadFile = %q, %v; want nil and ErrUntrusted", data, err)
	}
	ran := false
	lockErr := s.WithLock(func() error { ran = true; return nil })
	if !errors.Is(lockErr, ErrUntrusted) || ran {
		t.Errorf("WithLock err = %v (ran %v), want ErrUntrusted without running", lockErr, ran)
	}
	if lockErr != nil {
		assertPathFree(t, lockErr, dir)
	}

	after, err := os.Lstat(path)
	if err != nil || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Errorf("the file in the foreign-owned directory changed: %v, %v", after, err)
	}
	if got := listDir(t, dir); strings.Join(got, ",") != strings.Join(namesBefore, ",") {
		t.Errorf("directory entries = %v, want %v: nothing may be created in it", got, namesBefore)
	}

	s.uid = os.Getuid
	got, exists, err := s.ReadFile("state.json")
	if err != nil || !exists || string(got) != "payload" {
		t.Fatalf("ReadFile under the real uid = %q, %v, %v; want the original payload", got, exists, err)
	}
}

func TestStoreUnresolvedDirectory(t *testing.T) {
	s := NewStore("")
	if err := s.WriteFile("state.json", []byte("x")); !errors.Is(err, ErrUnresolved) {
		t.Errorf("WriteFile err = %v, want ErrUnresolved", err)
	}
	if _, _, err := s.ReadFile("state.json"); !errors.Is(err, ErrUnresolved) {
		t.Errorf("ReadFile err = %v, want ErrUnresolved", err)
	}
	if err := s.WithLock(func() error { return nil }); !errors.Is(err, ErrUnresolved) {
		t.Errorf("WithLock err = %v, want ErrUnresolved", err)
	}
}

func TestStoreReadFileRejectsSymlinkedFile(t *testing.T) {
	dir := trustedDir(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}

	_, exists, err := NewStore(dir).ReadFile("state.json")
	if !errors.Is(err, ErrNotRegular) || !exists {
		t.Fatalf("ReadFile = exists %v, err %v; want exists and ErrNotRegular", exists, err)
	}
}

func TestStoreWriteFileNeverWritesThroughSymlinkedFile(t *testing.T) {
	dir := trustedDir(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "state.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if err := NewStore(dir).WriteFile("state.json", []byte("replacement")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := os.ReadFile(outside)
	if err != nil || string(got) != "original" {
		t.Fatalf("symlink target = %q, %v; want untouched", got, err)
	}
}

func TestStoreReadFileRejectsOversizedAndNonRegularFiles(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)

	if err := os.WriteFile(filepath.Join(dir, "big.json"), make([]byte, 4097), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadFile("big.json"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("oversized: err = %v, want ErrNotRegular", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "exact.json"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadFile("exact.json"); err != nil {
		t.Errorf("4 KiB file: err = %v, want nil", err)
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadFile("fifo.json"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("fifo: err = %v, want ErrNotRegular", err)
	}

	if err := os.Mkdir(filepath.Join(dir, "subdir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReadFile("subdir.json"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("directory: err = %v, want ErrNotRegular", err)
	}
}

func TestStoreWithLockSerializesHolders(t *testing.T) {
	dir := trustedDir(t)
	holder, waiter := NewStore(dir), NewStore(dir)
	waiter.lockTimeout = 100 * time.Millisecond

	ran := false
	err := holder.WithLock(func() error {
		return waiter.WithLock(func() error {
			ran = true
			return nil
		})
	})
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("contended WithLock err = %v, want ErrLockUnavailable", err)
	}
	if ran {
		t.Fatal("the contended callback ran without the lock")
	}

	if err := waiter.WithLock(func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("released WithLock = %v (ran %v); want nil and ran", err, ran)
	}
}

func TestStoreWithLockPropagatesCallbackError(t *testing.T) {
	s := NewStore(trustedDir(t))
	sentinel := errors.New("callback failed")
	if err := s.WithLock(func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("WithLock err = %v, want the callback error", err)
	}
}

func TestStoreWithLockRefusesSymlinkedLockFile(t *testing.T) {
	dir := trustedDir(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, ".lock")); err != nil {
		t.Fatal(err)
	}

	err := NewStore(dir).WithLock(func() error { return nil })
	if !errors.Is(err, ErrLockUnavailable) {
		t.Fatalf("WithLock err = %v, want ErrLockUnavailable", err)
	}
}

// A lock-free read races a writer's rename: the file Lstat saw can be replaced
// before it is opened, which reads as a different file. That is a retry, not a
// refusal.
func TestStoreReadFileRetriesWhenAWriterRenamesBetweenLstatAndOpen(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	if err := s.WriteFile("state.json", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	afterReadLstat = func() {
		calls++
		if calls == 1 {
			if err := s.WriteFile("state.json", []byte("v2")); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { afterReadLstat = nil })

	data, exists, err := s.ReadFile("state.json")

	if err != nil || !exists || string(data) != "v2" {
		t.Fatalf("ReadFile = %q, exists %v, err %v; want the replaced file read on the retry", data, exists, err)
	}
}

// The retry is bounded: a file that keeps being replaced still ends in an
// answer, and the one real non-regular case, a symlink, is never retried into
// success.
func TestStoreReadFileGivesUpOnAFileThatKeepsChanging(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	if err := s.WriteFile("state.json", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	afterReadLstat = func() {
		calls++
		if err := s.WriteFile("state.json", []byte("again")); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterReadLstat = nil })

	_, exists, err := s.ReadFile("state.json")

	if !errors.Is(err, ErrRaced) || errors.Is(err, ErrNotRegular) || !exists {
		t.Fatalf("ReadFile = exists %v, err %v; want ErrRaced (not ErrNotRegular) once the retries are spent", exists, err)
	}
	if calls != readAttempts {
		t.Errorf("attempts = %d, want exactly %d", calls, readAttempts)
	}
	assertPathFree(t, err, dir)
}

// A symlink is a hostile path, not a busy writer: it is refused on the first
// attempt as ErrNotRegular, never retried and never reported as a race.
func TestStoreReadFileRefusesASymlinkOnTheFirstAttempt(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	calls := 0
	afterReadLstat = func() { calls++ }
	t.Cleanup(func() { afterReadLstat = nil })

	data, exists, err := s.ReadFile("state.json")

	if !errors.Is(err, ErrNotRegular) || errors.Is(err, ErrRaced) || !exists || string(data) == "secret" {
		t.Fatalf("ReadFile = %q, exists %v, err %v; want ErrNotRegular", data, exists, err)
	}
	if calls != 1 {
		t.Errorf("attempts = %d, want 1: a symlink is not retried", calls)
	}
}

func TestStoreReadFileStillRefusesASymlinkSwappedInBetweenLstatAndOpen(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	if err := s.WriteFile("state.json", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	afterReadLstat = func() {
		path := filepath.Join(dir, "state.json")
		_ = os.Remove(path)
		if err := os.Symlink(outside, path); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterReadLstat = nil })

	data, _, err := s.ReadFile("state.json")

	if !errors.Is(err, ErrNotRegular) || string(data) == "secret" {
		t.Fatalf("ReadFile = %q, %v; want ErrNotRegular and never the symlink target", data, err)
	}
}

// -- synced writes (#2051) ----------------------------------------------------

// recordSyncs replaces the directory sync, noting each synced directory and what
// the data file held at that moment, so the order after the rename is visible.
func recordSyncs(s *Store, name string, fail error) *[]string {
	calls := &[]string{}
	s.syncDir = func(dir string) error {
		data, _ := os.ReadFile(filepath.Join(s.dir, name))
		*calls = append(*calls, dir+"="+string(data))
		return fail
	}
	return calls
}

// The first write of a file also syncs the parent, before the write, which makes
// a just-created capacity directory durable. The capacity directory is synced
// after each rename.
func TestStoreWriteFileSyncedSyncsTheDirectoryAfterTheRename(t *testing.T) {
	_, parent, dir := storeDirs(t)
	s := NewStore(dir)
	calls := recordSyncs(s, "state.json", nil)
	for _, data := range []string{"one", "two"} {
		if err := s.writeFileSynced("state.json", []byte(data)); err != nil {
			t.Fatalf("writeFileSynced: %v", err)
		}
	}
	want := []string{parent + "=", dir + "=one", dir + "=two"}
	if !slices.Equal(*calls, want) {
		t.Errorf("syncs = %q, want %q", *calls, want)
	}
}

// eioOn is the error a failed sync of dir returns: it names the path.
func eioOn(dir string) error {
	return &fs.PathError{Op: "sync", Path: dir, Err: syscall.EIO}
}

func wantSyncError(t *testing.T, err error, path string, replaced bool) {
	t.Helper()
	if !errors.Is(err, ErrIO) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("writeFileSynced = %v, want ErrIO wrapping EIO", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "directory sync failed") || !strings.Contains(msg, syscall.EIO.Error()) || strings.Contains(msg, path) {
		t.Errorf("message = %q, want the failed sync and its cause with no path", msg)
	}
	if strings.Contains(msg, "replaced") != replaced {
		t.Errorf("message = %q, want it to say the file was replaced: %v", msg, replaced)
	}
}

func TestStoreWriteFileSyncedRetriesAFailedParentSync(t *testing.T) {
	root, parent, dir := storeDirs(t)
	s := NewStore(dir)
	calls := recordSyncs(s, "state.json", eioOn(parent))
	wantSyncError(t, s.writeFileSynced("state.json", []byte("one")), root, false)
	if _, err := os.Lstat(filepath.Join(dir, "state.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat = %v, want no file", err)
	}
	if want := []string{parent + "="}; !slices.Equal(*calls, want) {
		t.Errorf("syncs = %q, want %q", *calls, want)
	}

	calls = recordSyncs(s, "state.json", nil)
	if err := s.writeFileSynced("state.json", []byte("one")); err != nil {
		t.Fatalf("writeFileSynced: %v", err)
	}
	if want := []string{parent + "=", dir + "=one"}; !slices.Equal(*calls, want) {
		t.Errorf("syncs = %q, want %q", *calls, want)
	}
}

func TestStoreWriteFileDoesNotSyncTheDirectory(t *testing.T) {
	s := NewStore(trustedDir(t))
	calls := recordSyncs(s, "state.json", nil)
	if err := s.WriteFile("state.json", []byte("one")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("syncs = %q, want none", *calls)
	}
}

func TestStoreWriteFileSyncedReportsAFailedDirectorySync(t *testing.T) {
	dir := trustedDir(t)
	s := NewStore(dir)
	recordSyncs(s, "state.json", nil)
	if err := s.writeFileSynced("state.json", []byte("one")); err != nil {
		t.Fatalf("writeFileSynced: %v", err)
	}
	recordSyncs(s, "state.json", eioOn(dir))
	wantSyncError(t, s.writeFileSynced("state.json", []byte("two")), dir, true)
	if data, _, err := s.ReadFile("state.json"); err != nil || string(data) != "two" {
		t.Errorf("file = %q, %v; want the replaced content", data, err)
	}
}

func TestSyncDirectorySyncsARealDirectoryAndRefusesAMissingOne(t *testing.T) {
	if err := syncDirectory(t.TempDir()); err != nil {
		t.Errorf("syncDirectory: %v", err)
	}
	if err := syncDirectory(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("syncDirectory of a missing directory succeeded")
	}
}
