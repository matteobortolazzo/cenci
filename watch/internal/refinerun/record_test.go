package refinerun

import (
	"bytes"
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

const (
	testLaunchID  = "0123456789abcdef0123456789abcdef"
	otherLaunchID = "fedcba9876543210fedcba9876543210"
	testSocket    = "/tmp/tmux-1000/cenci"
	testSession   = "cenci"
)

func testKey() Key { return Key{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowRefine} }

// liveLaunch is a reservation held by this test process, so the real process
// probe reads its launcher as alive.
func liveLaunch(t *testing.T, id string) Launch {
	t.Helper()
	start, alive := capacity.ProbeProcess(os.Getpid())
	if !alive {
		t.Fatal("the test process does not probe as alive")
	}
	return Launch{LauncherPID: os.Getpid(), LauncherStart: start, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: id}
}

func newTestStore(t *testing.T, seams Seams) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "cenci", "refine-runs")
	return New(dir, Options{Seams: seams}), dir
}

func recordPath(t *testing.T, dir string, k Key) string {
	t.Helper()
	name, err := k.fileName()
	if err != nil {
		t.Fatalf("fileName: %v", err)
	}
	return filepath.Join(dir, name)
}

func mustReserve(t *testing.T, s *Store, k Key, l Launch) {
	t.Helper()
	res, err := s.Reserve(context.Background(), k, l)
	if err != nil || res.State != Fresh {
		t.Fatalf("Reserve = %v, %v; want fresh", res.State, err)
	}
}

// fileState is what "left unchanged" means: the Lstat mode, size and mtime, and
// the bytes (through a symlink, when the record is one).
type fileState struct {
	mode  os.FileMode
	size  int64
	mtime time.Time
	data  []byte
}

func snapshot(t *testing.T, path string) fileState {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat record: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	return fileState{info.Mode(), info.Size(), info.ModTime(), data}
}

func assertUnchanged(t *testing.T, path string, before fileState) {
	t.Helper()
	after := snapshot(t, path)
	if after.mode != before.mode || after.size != before.size || !after.mtime.Equal(before.mtime) || !bytes.Equal(after.data, before.data) {
		t.Fatalf("record changed: before mode %v size %d mtime %v, after mode %v size %d mtime %v", before.mode, before.size, before.mtime, after.mode, after.size, after.mtime)
	}
}

// agePath sets path's mtime well into the past, so a rewrite is detectable.
func agePath(t *testing.T, path string) {
	t.Helper()
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
}

// assertUnknownBoth checks that Lookup and Reserve both classify the record at
// path as unknown with want, and leave it unchanged.
func assertUnknownBoth(t *testing.T, s *Store, k Key, path string, want error) {
	t.Helper()
	before := snapshot(t, path)
	for _, op := range []string{"Lookup", "Reserve"} {
		var res Result
		var err error
		if op == "Lookup" {
			res, err = s.Lookup(context.Background(), k)
		} else {
			res, err = s.Reserve(context.Background(), k, liveLaunch(t, otherLaunchID))
		}
		if res.State != Unknown || !errors.Is(err, want) {
			t.Errorf("%s = %v, %v; want unknown, %v", op, res.State, err, want)
		}
		if res.Reason == "" || strings.Contains(res.Reason, string(os.PathSeparator)+"refine-runs") {
			t.Errorf("%s reason %q: want a non-empty, path-free reason", op, res.Reason)
		}
		assertUnchanged(t, path, before)
	}
}

func TestReserve_CreatesOwnerOnlyStoreAndRecord(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	k := testKey()
	res, err := s.Reserve(context.Background(), k, liveLaunch(t, testLaunchID))
	if err != nil || res.State != Fresh {
		t.Fatalf("Reserve = %v, %v; want fresh", res.State, err)
	}
	if res.Record.Repo != "owner/repo" || res.Record.Status != StatusReserved || res.Record.LaunchID != testLaunchID || res.Record.Name != "42-refine" {
		t.Errorf("reserved record = %+v", res.Record)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0o700 || int(st.Uid) != os.Getuid() {
		t.Errorf("store dir mode %v uid %d; want a 0700 directory owned by %d", info.Mode(), st.Uid, os.Getuid())
	}
	finfo, err := os.Lstat(recordPath(t, dir, k))
	if err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("record file: %v, %v; want mode 0600", finfo, err)
	}
	// A live reserver is starting, and a second reservation is refused.
	if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Starting {
		t.Errorf("Lookup = %v, %v; want starting", res.State, err)
	}
}

func TestLookup_UntrustedStoreOrRecordIsUnknownAndUntouched(t *testing.T) {
	k := testKey()
	cases := []struct {
		name  string
		setup func(t *testing.T, dir, path string) string // returns the path to snapshot
		want  error
	}{
		{"group-writable directory", func(t *testing.T, dir, path string) string {
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return path
		}, ErrUntrustedStore},
		{"symlinked directory", func(t *testing.T, dir, path string) string {
			real := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(dir, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, dir); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(real, filepath.Base(path))
		}, ErrUntrustedStore},
		{"symlinked record", func(t *testing.T, dir, path string) string {
			target := filepath.Join(t.TempDir(), "record.json")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return path
		}, ErrUntrustedRecord},
		{"group-writable record", func(t *testing.T, dir, path string) string {
			if err := os.Chmod(path, 0o620); err != nil {
				t.Fatal(err)
			}
			return path
		}, ErrUntrustedRecord},
		{"other-writable record", func(t *testing.T, dir, path string) string {
			if err := os.Chmod(path, 0o602); err != nil {
				t.Fatal(err)
			}
			return path
		}, ErrUntrustedRecord},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, Seams{})
			mustReserve(t, s, k, liveLaunch(t, testLaunchID))
			path := recordPath(t, dir, k)
			agePath(t, path)
			checked := tc.setup(t, dir, path)
			// Without the trust checks the record would read as a live
			// reservation (starting), so unknown proves it was refused.
			assertUnknownBoth(t, s, k, checked, tc.want)
		})
	}
}

// An unprivileged test cannot chown a record, so it runs the store as a uid that
// is not the file's owner: to the store the owner-only, otherwise valid record is
// then foreign-owned.
func TestLookup_ForeignOwnedRecordIsUnknownWithoutBeingRead(t *testing.T) {
	k := testKey()
	foreignUID := func() int { return os.Getuid() + 1 }
	cases := []struct {
		name string
		// corrupt replaces the record's bytes, so a read would be ErrCorrupt, not
		// ErrUntrustedRecord.
		corrupt bool
	}{
		{"valid record", false},
		{"record a read would find corrupt", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, Seams{})
			mustReserve(t, s, k, liveLaunch(t, testLaunchID))
			path := recordPath(t, dir, k)
			if tc.corrupt {
				if err := os.WriteFile(path, []byte(`{"schema":1,`), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Starting {
				// The same file under its real owner is an ordinary live reservation.
				t.Fatalf("Lookup as the owner = %v, %v; want starting", res.State, err)
			}
			agePath(t, path)
			s.uid = foreignUID
			assertUnknownBoth(t, s, k, path, ErrUntrustedRecord)
			for _, op := range []string{"Confirm", "Release"} {
				var err error
				if op == "Confirm" {
					err = s.Confirm(k, testLaunchID, Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"})
				} else {
					err = s.Release(k, testLaunchID)
				}
				if !errors.Is(err, ErrUntrustedRecord) {
					t.Errorf("%s of a foreign-owned record = %v; want ErrUntrustedRecord", op, err)
				}
			}
		})
	}
}

// foreignOwnedTrustedLookingDir returns a real directory owned by another user
// that is neither a symlink nor group or other writable, so ownership alone makes
// it untrusted. It skips when the test runs as that owner (root).
func foreignOwnedTrustedLookingDir(t *testing.T) string {
	t.Helper()
	for _, p := range []string{"/usr", "/etc", "/opt", "/var"} {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			return p
		}
	}
	t.Skip("no foreign-owned, non-writable directory to use as an untrusted store parent (running as its owner?)")
	return ""
}

// The store directory check lives in capacity (its own test pins the uid rule
// with an injected uid); this proves it holds through refinerun with a real
// foreign-owned directory: both entry points are unknown with the typed error
// and nothing is created in it.
func TestLookupAndReserve_ForeignOwnedStoreDirectoryIsUnknownAndUntouched(t *testing.T) {
	k := testKey()
	foreign := foreignOwnedTrustedLookingDir(t)
	dir := filepath.Join(foreign, "refine-runs")
	if _, err := os.Lstat(dir); err == nil {
		t.Skipf("%s already exists", dir)
	}
	entriesBefore, err := os.ReadDir(foreign)
	if err != nil {
		t.Fatal(err)
	}
	s := New(dir, Options{})

	res, err := s.Lookup(context.Background(), k)
	if res.State != Unknown || !errors.Is(err, ErrUntrustedStore) {
		t.Errorf("Lookup = %v, %v; want unknown, ErrUntrustedStore", res.State, err)
	}
	if res.Reason == "" || strings.Contains(res.Reason, foreign) {
		t.Errorf("Lookup reason %q: want a non-empty, path-free reason", res.Reason)
	}
	res, err = s.Reserve(context.Background(), k, liveLaunch(t, testLaunchID))
	if res.State != Unknown || !errors.Is(err, ErrUntrustedStore) {
		t.Errorf("Reserve = %v, %v; want unknown, ErrUntrustedStore", res.State, err)
	}
	if res.Reason == "" || strings.Contains(res.Reason, foreign) {
		t.Errorf("Reserve reason %q: want a non-empty, path-free reason", res.Reason)
	}
	for _, op := range []string{"Confirm", "Release"} {
		if op == "Confirm" {
			err = s.Confirm(k, testLaunchID, Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"})
		} else {
			err = s.Release(k, testLaunchID)
		}
		if !errors.Is(err, ErrUntrustedStore) {
			t.Errorf("%s in a foreign-owned directory = %v; want ErrUntrustedStore", op, err)
		}
	}

	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the store directory was created in a foreign-owned parent: %v", err)
	}
	entriesAfter, err := os.ReadDir(foreign)
	if err != nil || len(entriesAfter) != len(entriesBefore) {
		t.Errorf("entries of the foreign-owned directory changed: %d before, %d after (%v)", len(entriesBefore), len(entriesAfter), err)
	}

	// The same operations in a directory this user owns succeed, so ownership is
	// what refused the foreign one.
	own, _ := newTestStore(t, Seams{})
	mustReserve(t, own, k, liveLaunch(t, testLaunchID))
}

func TestLookup_UnreadableRecordIsUnknownAndByteIdentical(t *testing.T) {
	k := testKey()
	// A valid record for k, and one for another key, taken from real reservations.
	valid := func(t *testing.T, key Key) []byte {
		s, dir := newTestStore(t, Seams{})
		mustReserve(t, s, key, liveLaunch(t, testLaunchID))
		data, err := os.ReadFile(recordPath(t, dir, key))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	oversize := []byte(`{"schema":1,"pad":"` + strings.Repeat("x", 4100) + `"}`)
	cases := []struct {
		name string
		data func(t *testing.T) []byte
		want error
	}{
		{"corrupt", func(*testing.T) []byte { return []byte(`{"schema":1,`) }, ErrCorrupt},
		{"over-size", func(*testing.T) []byte { return oversize }, ErrNotRegular},
		{"unknown schema", func(*testing.T) []byte { return []byte(`{"schema":2,"entries":[]}`) }, ErrUnknownSchema},
		{"missing schema", func(*testing.T) []byte { return []byte(`{"repo":"owner/repo"}`) }, ErrCorrupt},
		{"null field", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"session":"cenci"`), []byte(`"session":null`), 1)
		}, ErrCorrupt},
		{"unknown field", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`{`), []byte(`{"extra":1,`), 1)
		}, ErrCorrupt},
		{"invalid launch id", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(testLaunchID), []byte("not-a-launch-id"), 1)
		}, ErrCorrupt},
		{"key mismatch", func(t *testing.T) []byte {
			return valid(t, Key{Repo: "owner/other", Issue: 42, Workflow: WorkflowRefine})
		}, ErrKeyMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.data(t)
			s, dir := newTestStore(t, Seams{})
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			path := recordPath(t, dir, k)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			agePath(t, path)
			assertUnknownBoth(t, s, k, path, tc.want)
		})
	}
}

func TestReserve_ConcurrentSameKeyExactlyOneFresh(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cenci", "refine-runs")
	const contenders = 8
	var wg sync.WaitGroup
	states := make([]State, contenders)
	errs := make([]error, contenders)
	ids := make([]string, contenders)
	for i := range contenders {
		id, err := sandbox.NewLaunchID()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
		l := liveLaunch(t, id)
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each contender has its own Store, so each takes the flock on its
			// own file descriptor.
			res, err := New(dir, Options{}).Reserve(context.Background(), testKey(), l)
			states[i], errs[i] = res.State, err
		}()
	}
	wg.Wait()
	fresh, winner := 0, -1
	for i, st := range states {
		switch {
		case errs[i] != nil:
			t.Errorf("contender %d: %v", i, errs[i])
		case st == Fresh:
			fresh++
			winner = i
		case st != Starting:
			t.Errorf("contender %d = %v; want fresh or starting", i, st)
		}
	}
	if fresh != 1 {
		t.Fatalf("%d contenders got fresh; want exactly 1", fresh)
	}
	// A loser must not have overwritten the winner's reservation.
	res, err := New(dir, Options{}).Lookup(context.Background(), testKey())
	if err != nil || res.State != Starting || res.Record.LaunchID != ids[winner] {
		t.Fatalf("stored record after the race = %v launch %q, %v; want the fresh contender's launch %q", res.State, res.Record.LaunchID, err, ids[winner])
	}
}

func TestReserve_KeysAreDistinctPerRepoIssueAndWorkflow(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	implementKey := Key{Repo: "owner/a", Issue: 42, Workflow: WorkflowImplement}
	for _, k := range []Key{
		{Repo: "owner/a", Issue: 42, Workflow: WorkflowRefine},
		{Repo: "owner/b", Issue: 42, Workflow: WorkflowRefine},
		{Repo: "owner/a", Issue: 43, Workflow: WorkflowRefine},
		implementKey,
	} {
		mustReserve(t, s, k, liveLaunch(t, testLaunchID))
		if _, err := os.Lstat(recordPath(t, dir, k)); err != nil {
			t.Errorf("%+v: no record file: %v", k, err)
		}
	}
	// An implement run for the same ticket has its own record: schema 1, under the
	// unchanged refine-runs directory, named <issue>-implement (P36).
	if filepath.Base(dir) != "refine-runs" {
		t.Errorf("store directory = %q; want it named refine-runs", dir)
	}
	implementRecord, err := s.Lookup(context.Background(), implementKey)
	if err != nil || implementRecord.State != Starting {
		t.Fatalf("Lookup of the implement run = %v, %v; want starting", implementRecord.State, err)
	}
	if rec := implementRecord.Record; rec.Schema != 1 || rec.Workflow != WorkflowImplement || rec.Name != "42-implement" {
		t.Errorf("implement record = schema %d workflow %q name %q; want schema 1, implement, 42-implement", rec.Schema, rec.Workflow, rec.Name)
	}
	if implementPath, refinePath := recordPath(t, dir, implementKey), recordPath(t, dir, Key{Repo: "owner/a", Issue: 42, Workflow: WorkflowRefine}); implementPath == refinePath {
		t.Errorf("refine and implement runs of one ticket share the record file %q", implementPath)
	}
	// The repository is case-insensitive: the same key is held.
	res, err := s.Reserve(context.Background(), Key{Repo: "OWNER/A", Issue: 42, Workflow: WorkflowRefine}, liveLaunch(t, otherLaunchID))
	if err != nil || res.State != Starting {
		t.Errorf("Reserve of a differently cased repo = %v, %v; want starting", res.State, err)
	}
	// The held reservation is the first one, unchanged by the second reserve.
	held, err := s.Lookup(context.Background(), Key{Repo: "owner/a", Issue: 42, Workflow: WorkflowRefine})
	if err != nil || held.Record.LaunchID != testLaunchID {
		t.Errorf("record after the second reserve = launch %q, %v; want the original launch %q", held.Record.LaunchID, err, testLaunchID)
	}
	for _, bad := range []Key{
		{Repo: "owner/a", Issue: 42, Workflow: "review"},
		{Repo: "owner/a", Issue: 42, Workflow: ""},
		{Repo: "owner/a", Issue: 42, Workflow: "Implement"},
		{Repo: "owner", Issue: 42, Workflow: WorkflowRefine},
		{Repo: "owner/a/b", Issue: 42, Workflow: WorkflowRefine},
		{Repo: "owner/a", Issue: 0, Workflow: WorkflowRefine},
	} {
		if res, err := s.Lookup(context.Background(), bad); res.State != Unknown || !errors.Is(err, ErrInvalid) {
			t.Errorf("Lookup(%+v) = %v, %v; want unknown, ErrInvalid", bad, res.State, err)
		}
	}
	badLaunch := liveLaunch(t, "ABC")
	if res, err := s.Reserve(context.Background(), Key{Repo: "owner/c", Issue: 1, Workflow: WorkflowRefine}, badLaunch); res.State != Unknown || !errors.Is(err, ErrInvalid) {
		t.Errorf("Reserve with a malformed launch ID = %v, %v; want unknown, ErrInvalid", res.State, err)
	}
}

// A record bigger than the store's 4096-byte read cap would be refused by every
// later read and could never be deleted, so Reserve bounds the repository to
// GitHub's limits (owner 39 characters, name 100) and writes nothing past them.
func TestReserve_RepoLengthIsBoundedToGitHubsMaximum(t *testing.T) {
	owner, name := strings.Repeat("o", 39), strings.Repeat("n", 100)
	t.Run("over-long owner or name is refused and nothing is written", func(t *testing.T) {
		for _, repo := range []string{strings.Repeat("o", 40) + "/" + name, owner + "/" + strings.Repeat("n", 101)} {
			s, dir := newTestStore(t, Seams{})
			res, err := s.Reserve(context.Background(), Key{Repo: repo, Issue: 42, Workflow: WorkflowRefine}, liveLaunch(t, testLaunchID))
			if res.State != Unknown || !errors.Is(err, ErrInvalid) {
				t.Errorf("Reserve(owner %d, name %d chars) = %v, %v; want unknown, ErrInvalid", strings.Index(repo, "/"), len(repo)-strings.Index(repo, "/")-1, res.State, err)
			}
			if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) != 0 {
				t.Errorf("the store dir holds %d entries after a refused reserve; want none", len(entries))
			}
		}
	})
	t.Run("maximal repo reserves and reads back under the cap", func(t *testing.T) {
		s, dir := newTestStore(t, Seams{})
		k := Key{Repo: owner + "/" + name, Issue: 42, Workflow: WorkflowRefine}
		mustReserve(t, s, k, liveLaunch(t, testLaunchID))
		info, err := os.Lstat(recordPath(t, dir, k))
		if err != nil || info.Size() >= 4096 {
			t.Fatalf("record: %v, %v; want a record under 4096 bytes", info, err)
		}
		if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Starting {
			t.Errorf("Lookup of the maximal repo = %v, %v; want starting", res.State, err)
		}
	})
}

// Launch.Session is the bare tmux session name: the caller adds '=' only when it
// builds a tmux target. A recorded "=cenci" would pass a pattern that only looks
// at the characters, yet list-panes reports "cenci", so the reserved-path
// comparison would never match and a dead reserver's record would be judged
// exited and deleted. It is refused like any other malformed launch.
func TestReserve_SessionMustBeTheBareName(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	l := liveLaunch(t, testLaunchID)
	l.Session = "=" + testSession
	res, err := s.Reserve(context.Background(), testKey(), l)
	if res.State != Unknown || !errors.Is(err, ErrInvalid) {
		t.Fatalf("Reserve with an '='-prefixed session = %v, %v; want unknown, ErrInvalid", res.State, err)
	}
	if strings.Contains(res.Reason, testSession) {
		t.Errorf("reason %q echoes the session", res.Reason)
	}
	if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) != 0 {
		t.Errorf("the store dir holds %d entries after a refused reserve; want none", len(entries))
	}
	mustReserve(t, s, testKey(), liveLaunch(t, testLaunchID))
}

// dirEntryNames lists the names in dir, to prove a refused write left the
// directory as it was.
func dirEntryNames(t *testing.T, dir string) []string {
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

// The store reads at most 4096 bytes, so a record past that would be refused by
// every later read and could never be released: the write refuses it instead.
// json.Marshal writes '<', '>' and '&' as 6-byte escapes, so a socket and a
// session of them can expand past the cap even though both pass their patterns.
func TestReserve_RecordPastTheReadCapIsRefusedAndNothingIsWritten(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	mustReserve(t, s, Key{Repo: "owner/other", Issue: 1, Workflow: WorkflowRefine}, liveLaunch(t, testLaunchID))
	before := dirEntryNames(t, dir)

	l := liveLaunch(t, otherLaunchID)
	l.Socket = "/" + strings.Repeat("<", 1000) // the longest tmux.ValidSocket allows: 1001 bytes
	l.Session = strings.Repeat(">", 256)       // the longest sessionPattern allows
	res, err := s.Reserve(context.Background(), testKey(), l)

	if res.State != Unknown || !errors.Is(err, ErrInvalid) {
		t.Fatalf("Reserve of an over-cap record = %v, %v; want unknown, ErrInvalid", res.State, err)
	}
	if after := dirEntryNames(t, dir); !slices.Equal(before, after) {
		t.Errorf("store dir entries = %v after a refused reserve; want %v", after, before)
	}
	if res, err := s.Lookup(context.Background(), testKey()); err != nil || res.State != Fresh {
		t.Errorf("Lookup after the refused reserve = %v, %v; want fresh (no record)", res.State, err)
	}
}

// Confirm adds a placement to an existing record. One that fits under the cap
// when reserved can pass it when confirmed; the refused Confirm leaves the
// reservation byte-identical and readable.
func TestConfirm_RecordPastTheReadCapIsRefusedAndTheReservationIsUnchanged(t *testing.T) {
	fixed := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	s, dir := newTestStore(t, Seams{Now: func() time.Time { return fixed }})
	k := testKey()
	place := Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"}

	// Measure a plain reservation, then pad the socket (with escape-expanding
	// '<' plus a few plain characters) so the reserved record is 10 bytes under
	// the cap: the placement adds more than that.
	mustReserve(t, s, k, liveLaunch(t, testLaunchID))
	base := snapshot(t, recordPath(t, dir, k)).size
	if err := s.Release(k, testLaunchID); err != nil {
		t.Fatal(err)
	}
	extra := int(4096 - 10 - base)
	l := liveLaunch(t, testLaunchID)
	l.Socket = testSocket + strings.Repeat("<", extra/6) + strings.Repeat("a", extra%6)
	mustReserve(t, s, k, l)
	path := recordPath(t, dir, k)
	before := snapshot(t, path)
	if before.size > 4096 || before.size < 4096-27 {
		t.Fatalf("reserved record is %d bytes; want within 27 bytes under 4096 so the placement overflows it", before.size)
	}
	agePath(t, path)
	before = snapshot(t, path)

	err := s.Confirm(k, testLaunchID, place)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Confirm that overflows the cap = %v; want ErrInvalid", err)
	}
	assertUnchanged(t, path, before)
	if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Starting {
		t.Errorf("Lookup after the refused Confirm = %v, %v; want the reservation still starting", res.State, err)
	}
}

func TestConfirmAndRelease_OnlyTheOwningReservation(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	k := testKey()
	path := recordPath(t, dir, k)
	place := Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"}

	if err := s.Confirm(k, testLaunchID, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm with no record = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, testLaunchID); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release with no record = %v; want ErrNotOwned", err)
	}
	mustReserve(t, s, k, liveLaunch(t, testLaunchID))
	if err := s.Confirm(k, otherLaunchID, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm by another launch = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, otherLaunchID); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release by another launch = %v; want ErrNotOwned", err)
	}
	if err := s.Confirm(k, testLaunchID, Placement{Address: "t1", Container: "claude-cenci-repo", Runtime: "docker"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Confirm with a Herdr placement on a tmux record = %v; want ErrInvalid", err)
	}
	if data, _ := os.ReadFile(path); !bytes.Contains(data, []byte(`"status":"reserved"`)) {
		t.Fatalf("a refused confirm changed the record: %s", data)
	}
	if err := s.Confirm(k, testLaunchID, place); err != nil {
		t.Fatalf("Confirm by the owner = %v", err)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{`"status":"confirmed"`, `"windowId":"@4"`, `"paneId":"%9"`, `"container":"claude-cenci-repo"`, `"runtime":"docker"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("confirmed record lacks %s: %s", want, data)
		}
	}
	// A confirmed run is no longer a pre-spawn reservation.
	if err := s.Confirm(k, testLaunchID, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("second Confirm = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, testLaunchID); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release of a confirmed run = %v; want ErrNotOwned", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("refused release removed the record: %v", err)
	}

	other := Key{Repo: "owner/repo", Issue: 7, Workflow: WorkflowRefine}
	mustReserve(t, s, other, liveLaunch(t, testLaunchID))
	if err := s.Release(other, testLaunchID); err != nil {
		t.Fatalf("Release by the owner = %v", err)
	}
	if _, err := os.Lstat(recordPath(t, dir, other)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("released record still present: %v", err)
	}
}

func TestDir_ReserveLeavesTheCapacityLedgerUntouched(t *testing.T) {
	for _, withLedger := range []bool{true, false} {
		t.Run("ledger present "+strconv.FormatBool(withLedger), func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("XDG_STATE_HOME", root)
			if got, want := Dir(), filepath.Join(root, "cenci", "refine-runs"); got != want {
				t.Fatalf("Dir() = %q; want %q", got, want)
			}
			ledger := filepath.Join(capacity.Dir(), "ledger.json")
			var before fileState
			if withLedger {
				if err := os.MkdirAll(capacity.Dir(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(ledger, []byte(`{"schema":2,"entries":[],"waits":[]}`), 0o600); err != nil {
					t.Fatal(err)
				}
				agePath(t, ledger)
				before = snapshot(t, ledger)
			}
			mustReserve(t, New(Dir(), Options{}), testKey(), liveLaunch(t, testLaunchID))
			if withLedger {
				assertUnchanged(t, ledger, before)
			} else if _, err := os.Lstat(ledger); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Reserve created ledger.json: %v", err)
			}
		})
	}
	t.Run("unresolved", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("HOME", "")
		if Dir() != "" {
			t.Fatalf("Dir() = %q; want empty", Dir())
		}
		if res, err := New(Dir(), Options{}).Lookup(context.Background(), testKey()); res.State != Unknown || !errors.Is(err, ErrUnresolved) {
			t.Errorf("Lookup = %v, %v; want unknown, ErrUnresolved", res.State, err)
		}
	})
}

func TestLookup_LockHeldElsewhereIsUnknown(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	k := testKey()
	mustReserve(t, s, k, liveLaunch(t, testLaunchID))
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Lookup(context.Background(), k); res.State != Unknown || !errors.Is(err, ErrLockUnavailable) {
		t.Errorf("Lookup under a held lock = %v, %v; want unknown, ErrLockUnavailable", res.State, err)
	}
}

// TestPackageImportsOnlyAllowedPackages keeps refinerun a leaf: the stdlib plus
// the four packages it builds on, never internal/run, internal/dispatch,
// internal/daemon or internal/ipc (import cycles, and no daemon snapshot field).
func TestPackageImportsOnlyAllowedPackages(t *testing.T) {
	const module = "github.com/matteobortolazzo/cenci/watch/v2/"
	allowed := map[string]bool{
		module + "internal/capacity": true, module + "internal/sandbox": true,
		module + "internal/tmux": true, module + "internal/herdr": true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(path, "/")
			if !allowed[path] && strings.Contains(first, ".") {
				t.Errorf("%s imports %q; internal/refinerun may import only the stdlib, internal/capacity, internal/sandbox, internal/tmux and internal/herdr", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no non-test source file to check")
	}
}
