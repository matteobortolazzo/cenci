package refinerun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

const (
	testLaunchID  = "0123456789abcdef0123456789abcdef"
	otherLaunchID = "fedcba9876543210fedcba9876543210"
	// testGeneration is a well-formed generation no reservation in these tests
	// is ever minted with (the real mint is random), so it never owns a record.
	testGeneration = "00112233445566778899aabbccddeeff"
	testSocket     = "/tmp/tmux-1000/cenci"
	testSession    = "cenci"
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

// mustReserve reserves k and returns the Fresh result, whose Record carries the
// generation a Confirm or Release of this reservation needs.
func mustReserve(t *testing.T, s *Store, k Key, l Launch) Result {
	t.Helper()
	res, err := s.Reserve(context.Background(), k, l)
	if err != nil || res.State != Fresh {
		t.Fatalf("Reserve = %v, %v; want fresh", res.State, err)
	}
	return res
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
			gen := mustReserve(t, s, k, liveLaunch(t, testLaunchID)).Record.Generation
			path := recordPath(t, dir, k)
			if tc.corrupt {
				if err := os.WriteFile(path, []byte(`{"schema":2,`), 0o600); err != nil {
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
					err = s.Confirm(k, testLaunchID, gen, Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"})
				} else {
					err = s.Release(k, testLaunchID, gen)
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
			err = s.Confirm(k, testLaunchID, testGeneration, Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"})
		} else {
			err = s.Release(k, testLaunchID, testGeneration)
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
	// A valid record for k, and one for another key, taken from real reservations
	// minted with testGeneration so a row can rewrite it.
	valid := func(t *testing.T, key Key) []byte {
		s, dir := newTestStore(t, Seams{NewGeneration: func() (string, error) { return testGeneration, nil }})
		mustReserve(t, s, key, liveLaunch(t, testLaunchID))
		data, err := os.ReadFile(recordPath(t, dir, key))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(`"generation":"`+testGeneration+`"`)) {
			t.Fatalf("the reserved record does not carry the minted generation: %s", data)
		}
		return data
	}
	withGeneration := func(gen string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"generation":"`+testGeneration+`"`), []byte(`"generation":"`+gen+`"`), 1)
		}
	}
	oversize := []byte(`{"schema":2,"pad":"` + strings.Repeat("x", 4100) + `"}`)
	cases := []struct {
		name string
		data func(t *testing.T) []byte
		want error
	}{
		{"corrupt", func(*testing.T) []byte { return []byte(`{"schema":2,`) }, ErrCorrupt},
		{"over-size", func(*testing.T) []byte { return oversize }, ErrNotRegular},
		{"unknown schema", func(*testing.T) []byte { return []byte(`{"schema":4,"entries":[]}`) }, ErrUnknownSchema},
		{"generation equal to the launch id", withGeneration(testLaunchID), ErrCorrupt},
		{"malformed generation", withGeneration("not-a-generation"), ErrCorrupt},
		{"upper-case generation", withGeneration(strings.ToUpper(testGeneration)), ErrCorrupt},
		{"empty generation", withGeneration(""), ErrCorrupt},
		{"schema 2 without a generation", func(t *testing.T) []byte {
			return bytes.Replace(legacyRecordJSON(t, k, BackendTmux, false), []byte(`"schema":1`), []byte(`"schema":2`), 1)
		}, ErrCorrupt},
		{"schema 1 carrying a generation", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"schema":3`), []byte(`"schema":1`), 1)
		}, ErrCorrupt},
		{"schema 2 carrying schema 3 fields", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"schema":3`), []byte(`"schema":2`), 1)
		}, ErrCorrupt},
		{"schema 3 without its subject", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"subject":"issue",`), nil, 1)
		}, ErrCorrupt},
		{"schema 3 with the subject of another workflow", func(t *testing.T) []byte {
			return bytes.Replace(valid(t, k), []byte(`"subject":"issue"`), []byte(`"subject":"pr"`), 1)
		}, ErrCorrupt},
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
	// An issue key and a PR key (a concurrent retry of a ci-repair, merge-repair or
	// babysit-review launch) race the same way.
	for _, k := range []Key{
		testKey(),
		{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowCIRepair},
		{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowMergeRepair},
		{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowBabysitReview},
	} {
		t.Run(k.Workflow, func(t *testing.T) { concurrentReserveGivesOneFresh(t, k) })
	}
}

func concurrentReserveGivesOneFresh(t *testing.T, k Key) {
	t.Helper()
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
			res, err := New(dir, Options{}).Reserve(context.Background(), k, l)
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
	res, err := New(dir, Options{}).Lookup(context.Background(), k)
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
	// An implement run for the same ticket has its own record: schema 3, under the
	// unchanged refine-runs directory, named <issue>-implement (P36).
	if filepath.Base(dir) != "refine-runs" {
		t.Errorf("store directory = %q; want it named refine-runs", dir)
	}
	implementRecord, err := s.Lookup(context.Background(), implementKey)
	if err != nil || implementRecord.State != Starting {
		t.Fatalf("Lookup of the implement run = %v, %v; want starting", implementRecord.State, err)
	}
	if rec := implementRecord.Record; rec.Schema != 3 || rec.Workflow != WorkflowImplement || rec.Name != "42-implement" || rec.Subject != SubjectIssue {
		t.Errorf("implement record = schema %d workflow %q name %q subject %q; want schema 3, implement, 42-implement, issue", rec.Schema, rec.Workflow, rec.Name, rec.Subject)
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
		{Repo: "owner/a", Issue: 42, Workflow: "ci_repair"},
		{Repo: "owner/a", Issue: 42, Workflow: "Ci-Repair"},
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
	first := mustReserve(t, s, k, liveLaunch(t, testLaunchID))
	base := snapshot(t, recordPath(t, dir, k)).size
	if err := s.Release(k, testLaunchID, first.Record.Generation); err != nil {
		t.Fatal(err)
	}
	extra := int(4096 - 10 - base)
	l := liveLaunch(t, testLaunchID)
	l.Socket = testSocket + strings.Repeat("<", extra/6) + strings.Repeat("a", extra%6)
	gen := mustReserve(t, s, k, l).Record.Generation
	path := recordPath(t, dir, k)
	before := snapshot(t, path)
	if before.size > 4096 || before.size < 4096-27 {
		t.Fatalf("reserved record is %d bytes; want within 27 bytes under 4096 so the placement overflows it", before.size)
	}
	agePath(t, path)
	before = snapshot(t, path)

	err := s.Confirm(k, testLaunchID, gen, place)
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

	if err := s.Confirm(k, testLaunchID, testGeneration, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm with no record = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, testLaunchID, testGeneration); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release with no record = %v; want ErrNotOwned", err)
	}
	gen := mustReserve(t, s, k, liveLaunch(t, testLaunchID)).Record.Generation
	if err := s.Confirm(k, otherLaunchID, gen, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm by another launch = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, otherLaunchID, gen); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release by another launch = %v; want ErrNotOwned", err)
	}
	if err := s.Confirm(k, testLaunchID, gen, Placement{Address: "t1", Container: "claude-cenci-repo", Runtime: "docker"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Confirm with a Herdr placement on a tmux record = %v; want ErrInvalid", err)
	}
	if data, _ := os.ReadFile(path); !bytes.Contains(data, []byte(`"status":"reserved"`)) {
		t.Fatalf("a refused confirm changed the record: %s", data)
	}
	if err := s.Confirm(k, testLaunchID, gen, place); err != nil {
		t.Fatalf("Confirm by the owner = %v", err)
	}
	data, _ := os.ReadFile(path)
	for _, want := range []string{`"status":"confirmed"`, `"windowId":"@4"`, `"paneId":"%9"`, `"container":"claude-cenci-repo"`, `"runtime":"docker"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("confirmed record lacks %s: %s", want, data)
		}
	}
	// A confirmed run is no longer a pre-spawn reservation.
	if err := s.Confirm(k, testLaunchID, gen, place); !errors.Is(err, ErrNotOwned) {
		t.Errorf("second Confirm = %v; want ErrNotOwned", err)
	}
	if err := s.Release(k, testLaunchID, gen); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Release of a confirmed run = %v; want ErrNotOwned", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("refused release removed the record: %v", err)
	}

	other := Key{Repo: "owner/repo", Issue: 7, Workflow: WorkflowRefine}
	otherGen := mustReserve(t, s, other, liveLaunch(t, testLaunchID)).Record.Generation
	if err := s.Release(other, testLaunchID, otherGen); err != nil {
		t.Fatalf("Release by the owner = %v", err)
	}
	if _, err := os.Lstat(recordPath(t, dir, other)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("released record still present: %v", err)
	}
}

var generationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// readRecordKeys decodes a record file into its raw keys, so a test checks what
// Reserve wrote without going through the package's own decoder.
func readRecordKeys(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	return raw
}

// The generation is the host-private token that authorizes Confirm and Release.
// The launch ID is exported into the agent's environment, so the two must
// differ, and only the Fresh result of the Reserve that wrote it carries it.
func TestReserve_WritesASchema3RecordWithAPrivateGenerationBeforeFresh(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	k := testKey()
	res := mustReserve(t, s, k, liveLaunch(t, testLaunchID))

	// The record is already on disk when Reserve returns Fresh.
	raw := readRecordKeys(t, recordPath(t, dir, k))
	if raw["schema"] != float64(3) {
		t.Errorf("record schema = %v; want 3", raw["schema"])
	}
	gen, _ := raw["generation"].(string)
	if !generationPattern.MatchString(gen) {
		t.Fatalf("record generation is not 32 lower-case hex characters (%d bytes)", len(gen))
	}
	if gen == testLaunchID || gen == raw["launchId"] {
		t.Errorf("the record's generation equals its launch ID")
	}
	if res.Record.Schema != 3 || res.Record.Generation != gen {
		t.Errorf("Fresh result = schema %d, generation matches the file %v; want schema 3 and the file's generation", res.Record.Schema, res.Record.Generation == gen)
	}

	// Another reservation gets its own generation, even for the same launch ID.
	other := mustReserve(t, s, Key{Repo: "owner/repo", Issue: 43, Workflow: WorkflowRefine}, liveLaunch(t, testLaunchID))
	if other.Record.Generation == gen {
		t.Errorf("two reservations share a generation")
	}

	// No other result carries it.
	look, err := s.Lookup(context.Background(), k)
	if err != nil || look.State != Starting || look.Record.LaunchID != testLaunchID {
		t.Fatalf("Lookup = %v launch %q, %v; want the reservation starting", look.State, look.Record.LaunchID, err)
	}
	again, err := s.Reserve(context.Background(), k, liveLaunch(t, otherLaunchID))
	if err != nil || again.State != Starting {
		t.Fatalf("second Reserve = %v, %v; want starting", again.State, err)
	}
	for name, r := range map[string]Result{"Lookup": look, "second Reserve": again} {
		if r.Record.Generation != "" {
			t.Errorf("%s result carries the generation; only the Fresh result may", name)
		}
		if strings.Contains(r.Reason, gen) {
			t.Errorf("%s reason echoes the generation", name)
		}
	}
}

func TestConfirmAndRelease_MismatchedGenerationIsNotOwnedAndByteIdentical(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	k := testKey()
	gen := mustReserve(t, s, k, liveLaunch(t, testLaunchID)).Record.Generation
	path := recordPath(t, dir, k)
	agePath(t, path)
	before := snapshot(t, path)
	place := Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"}

	for _, wrong := range []struct{ name, gen string }{
		{"another generation", testGeneration},
		{"no generation", ""},
		{"the launch ID", testLaunchID},
		{"the generation upper-cased", strings.ToUpper(gen)},
	} {
		if err := s.Confirm(k, testLaunchID, wrong.gen, place); !errors.Is(err, ErrNotOwned) {
			t.Errorf("Confirm with %s = %v; want ErrNotOwned", wrong.name, err)
		}
		assertUnchanged(t, path, before)
		if err := s.Release(k, testLaunchID, wrong.gen); !errors.Is(err, ErrNotOwned) {
			t.Errorf("Release with %s = %v; want ErrNotOwned", wrong.name, err)
		}
		assertUnchanged(t, path, before)
	}

	// The reservation is intact: its holder still confirms it.
	if err := s.Confirm(k, testLaunchID, gen, place); err != nil {
		t.Fatalf("Confirm by the holder = %v", err)
	}
}

// Reserve mints the generation before it deletes or writes anything: a mint
// that fails, or yields a value that cannot be a private generation, reports
// Unknown and leaves the store exactly as it was, including a proven-exited
// record it would otherwise have replaced.
func TestReserve_GenerationThatCannotBeMintedFailsClosedAndWritesNothing(t *testing.T) {
	gone := fmt.Errorf("%w", tmux.ErrWindowGone)
	mints := []struct {
		name  string
		mint  func() (string, error)
		value string // a minted value that must never be echoed
	}{
		{"mint error", func() (string, error) { return "", errors.New("entropy unavailable") }, ""},
		{"generation equal to the launch ID", func() (string, error) { return otherLaunchID, nil }, otherLaunchID},
		{"malformed generation", func() (string, error) { return "not-a-generation", nil }, "not-a-generation"},
	}
	newLaunch := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: otherLaunchID}
	checkRefused := func(t *testing.T, res Result, value string) {
		t.Helper()
		if res.State != Unknown {
			t.Fatalf("Reserve = %v; want unknown", res.State)
		}
		if res.Reason == "" || strings.Contains(res.Reason, string(os.PathSeparator)) || (value != "" && strings.Contains(res.Reason, value)) {
			t.Errorf("reason %q: want a fixed, path-free reason that echoes no minted value", res.Reason)
		}
		if res.Record.Generation != "" {
			t.Errorf("an unknown result carries a generation")
		}
	}
	for _, m := range mints {
		t.Run(m.name+", no record", func(t *testing.T) {
			s, dir := newTestStore(t, Seams{NewGeneration: m.mint})
			k := testKey()
			res, _ := s.Reserve(context.Background(), k, newLaunch)
			checkRefused(t, res, m.value)
			if _, err := os.Lstat(recordPath(t, dir, k)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a record was written without a generation: %v", err)
			}
		})
		t.Run(m.name+", proven-exited record", func(t *testing.T) {
			mint := sandbox.NewLaunchID
			seams := world{panesErr: gone}.seams()
			seams.NewGeneration = func() (string, error) { return mint() }
			s, dir := newTestStore(t, seams)
			k := testKey()
			setupRecord(t, s, k, BackendTmux, true)
			path := recordPath(t, dir, k)
			agePath(t, path)
			before := snapshot(t, path)

			mint = m.mint
			res, _ := s.Reserve(context.Background(), k, newLaunch)
			checkRefused(t, res, m.value)
			assertUnchanged(t, path, before)

			// The kept record is the exited one: with a working mint the same
			// Reserve replaces it, so the refusal above was the mint's.
			mint = sandbox.NewLaunchID
			res, err := s.Reserve(context.Background(), k, newLaunch)
			if err != nil || res.State != Fresh || res.Record.LaunchID != otherLaunchID {
				t.Fatalf("Reserve with a working mint = %v launch %q, %v; want a fresh reservation for the new launch", res.State, res.Record.LaunchID, err)
			}
		})
	}
}

// legacyRecordJSON is a schema 1 record as the previous release wrote it: the
// schema 1 key set, with no generation.
func legacyRecordJSON(t *testing.T, k Key, backend string, confirmed bool) []byte {
	t.Helper()
	return legacyRecordJSONSchema(t, 1, k, backend, confirmed)
}

// legacyRecordJSONSchema is a schema 1 record as the first release wrote it
// (schema 1), or a schema 2 record as #1678 wrote it (schema 1's keys plus a
// generation): neither has a subject or evidence.
func legacyRecordJSONSchema(t *testing.T, schema int, k Key, backend string, confirmed bool) []byte {
	t.Helper()
	data := schema1RecordJSON(t, k, backend, confirmed)
	if schema == 1 {
		return data
	}
	data = bytes.Replace(data, []byte(`"schema":1`), []byte(`"schema":2`), 1)
	return append(bytes.TrimSuffix(data, []byte("}")), []byte(`,"generation":"`+testGeneration+`"}`)...)
}

func schema1RecordJSON(t *testing.T, k Key, backend string, confirmed bool) []byte {
	t.Helper()
	k, err := k.normalize()
	if err != nil {
		t.Fatal(err)
	}
	socket, session := testSocket, testSession
	if backend == BackendHerdr {
		socket, session = "", ""
	}
	status, confirmedAt := StatusReserved, "0001-01-01T00:00:00Z"
	var window, paneID, address, container, runtime string
	if confirmed {
		status, confirmedAt = StatusConfirmed, "2026-12-01T10:05:00Z"
		container, runtime = testContainer, testRuntime
		if backend == BackendHerdr {
			address = testAddress
		} else {
			window, paneID = testWindow, testPane
		}
	}
	return []byte(fmt.Sprintf(`{"schema":1,"repo":%q,"issue":%d,"workflow":%q,"launcherPid":%d,"launcherStart":%q,"backend":%q,"socket":%q,"session":%q,"windowId":%q,"paneId":%q,"address":%q,"launchId":%q,"container":%q,"runtime":%q,"name":%q,"status":%q,"reservedAt":"2026-12-01T10:00:00Z","confirmedAt":%q}`,
		k.Repo, k.Issue, k.Workflow, testPID, testStart, backend, socket, session, window, paneID, address, testLaunchID, container, runtime, k.runName(), status, confirmedAt))
}

// writeRecordFile writes data as k's record in a trusted store directory.
func writeRecordFile(t *testing.T, dir string, k Key, data []byte) string {
	t.Helper()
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
	return path
}

// A schema 1 or 2 record, written by an older release, is classified by the same
// rule as before and is read-only: it is never confirmed, released or rewritten,
// not even by Lookup that finds it Active or a Reserve that is refused, and it
// leaves the store only through a proven exit. Its verdict is never verified.
func TestLegacyRecords_ClassifiedReadOnlyAndDeletedOnlyOnAProvenExit(t *testing.T) {
	gone := fmt.Errorf("%w", tmux.ErrWindowGone)
	cases := []struct {
		name      string
		backend   string
		confirmed bool
		w         world
		want      State
	}{
		{"live reserver", BackendTmux, false, world{reserverStart: testStart}, Starting},
		{"live Herdr reserver", BackendHerdr, false, world{reserverStart: testStart}, Starting},
		{"dead reserver, named window present", BackendTmux, false, world{named: named(testSession, "42-refine")}, Unknown},
		{"active on tmux", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, procs: 1}, Active},
		{"active on Herdr", BackendHerdr, true, world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1}, Active},
		{"tmux window gone, no process", BackendTmux, true, world{panesErr: gone}, Exited},
		{"dead reserver, Herdr terminal absent", BackendHerdr, false, world{herdr: map[string]herdr.Result{"42-refine": herdr.Absent}}, Exited},
	}
	k := testKey()
	place := map[string]Placement{
		BackendTmux:  {WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime},
		BackendHerdr: {Address: testAddress, Container: testContainer, Runtime: testRuntime},
	}
	for _, schema := range []int{1, 2} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("schema %d, %s", schema, tc.name), func(t *testing.T) {
				s, dir := newTestStore(t, tc.w.seams())
				path := writeRecordFile(t, dir, k, legacyRecordJSONSchema(t, schema, k, tc.backend, tc.confirmed))
				agePath(t, path)
				before := snapshot(t, path)

				res, err := s.Lookup(context.Background(), k)
				if err != nil || res.State != tc.want {
					t.Fatalf("Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
				}
				if res.Record.Schema != schema || res.Record.LaunchID != testLaunchID {
					t.Errorf("Lookup record = schema %d launch %q; want the schema %d record", res.Record.Schema, res.Record.LaunchID, schema)
				}
				if res.Verdict == VerdictVerified {
					t.Errorf("a legacy record's verdict is verified; no evidence exists for it")
				}
				if tc.want == Exited {
					// Deleted, not re-encoded: no record of this key is left.
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("a proven-exited schema %d record was not deleted: %v", schema, err)
					}
					return
				}
				assertUnchanged(t, path, before)

				again, err := s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: tc.backend, LaunchID: otherLaunchID})
				if err != nil || again.State != tc.want {
					t.Errorf("Reserve = %v (%q), %v; want %v and no new reservation", again.State, again.Reason, err, tc.want)
				}
				assertUnchanged(t, path, before)

				// A schema 1 record has no generation, and a schema 2 record is
				// read-only: an empty generation, any other and even its own launch ID
				// and generation own nothing.
				gens := []string{"", testGeneration}
				for _, gen := range gens {
					if err := s.Confirm(k, testLaunchID, gen, place[tc.backend]); !errors.Is(err, ErrNotOwned) {
						t.Errorf("Confirm(generation %q) of a schema %d record = %v; want ErrNotOwned", gen, schema, err)
					}
					assertUnchanged(t, path, before)
					if err := s.Release(k, testLaunchID, gen); !errors.Is(err, ErrNotOwned) {
						t.Errorf("Release(generation %q) of a schema %d record = %v; want ErrNotOwned", gen, schema, err)
					}
					assertUnchanged(t, path, before)
				}
			})
		}
	}
}

// decodeRecordPreviousRelease models the previous release's reader (#1678): a
// faithful copy of its decodeRecord schema and key-set checks (schema 1 or 2, then
// exactly that schema's keys, none null; any other schema is unknown). Its strict
// struct decode and field validation ran only after these, so they could only
// refuse more.
func decodeRecordPreviousRelease(data []byte) error {
	var probe struct {
		Schema *int `json:"schema"`
	}
	if json.Unmarshal(data, &probe) != nil || probe.Schema == nil {
		return ErrCorrupt
	}
	if *probe.Schema != 1 && *probe.Schema != 2 {
		return ErrUnknownSchema
	}
	keys := []string{
		"schema", "repo", "issue", "workflow", "launcherPid", "launcherStart", "backend",
		"socket", "session", "windowId", "paneId", "address", "launchId", "container",
		"runtime", "name", "status", "reservedAt", "confirmedAt",
	}
	if *probe.Schema == 2 {
		keys = append(keys, "generation")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || len(raw) != len(keys) {
		return ErrCorrupt
	}
	for _, key := range keys {
		if v, ok := raw[key]; !ok || string(v) == "null" {
			return ErrCorrupt
		}
	}
	return nil
}

// An older cenci turns a record it cannot decode into Unknown (its unknown(err)),
// so it never launches over, confirms, releases or deletes a schema 3 record.
func TestOlderBinaryReadsASchema3RecordAsUnknown(t *testing.T) {
	k := testKey()
	// The model accepts what the previous release itself wrote.
	for _, schema := range []int{1, 2} {
		if err := decodeRecordPreviousRelease(legacyRecordJSONSchema(t, schema, k, BackendTmux, true)); err != nil {
			t.Fatalf("the previous release's reader refuses a schema %d record: %v", schema, err)
		}
	}

	s, dir := newTestStore(t, Seams{})
	gen := mustReserve(t, s, k, liveLaunch(t, testLaunchID)).Record.Generation
	path := recordPath(t, dir, k)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeRecordPreviousRelease(data); !errors.Is(err, ErrUnknownSchema) {
		t.Errorf("previous release reading the reserved record = %v; want ErrUnknownSchema (unknown)", err)
	}
	if res, err := s.Lookup(context.Background(), k); err != nil || res.State != Starting {
		t.Errorf("this release reading the reserved record = %v (%q), %v; want starting", res.State, res.Reason, err)
	}

	if err := s.Confirm(k, testLaunchID, gen, Placement{WindowID: "@4", PaneID: "%9", Container: "claude-cenci-repo", Runtime: "docker"}); err != nil {
		t.Fatalf("Confirm by the holder = %v", err)
	}
	// A Lookup here would run the real tmux and container probes, so the
	// confirmed record is checked at the decoder: this release still reads it.
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeRecordPreviousRelease(data); !errors.Is(err, ErrUnknownSchema) {
		t.Errorf("previous release reading the confirmed record = %v; want ErrUnknownSchema (unknown)", err)
	}
	if rec, err := decodeRecord(data); err != nil || rec.Schema != 3 || rec.Status != StatusConfirmed {
		t.Errorf("this release decoding the confirmed record = schema %d status %q, %v; want schema 3 confirmed", rec.Schema, rec.Status, err)
	}
}

// A release from before the requester was stored accepts a schema 3 record with
// exactly recordKeys[3], which does not name requestedBy. That key count is what
// refuses a new record there; a refused record takes the corrupt-record path,
// which never rewrites the file (assertUnknownBoth covers that path).
func TestSchema3ReaderWithoutTheRequesterKeyRefusesANewRecord(t *testing.T) {
	k := testKey()
	s, dir := newTestStore(t, Seams{})
	mustReserve(t, s, k, liveLaunch(t, testLaunchID))
	data, err := os.ReadFile(recordPath(t, dir, k))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}

	if len(raw) == len(recordKeys[schemaVersion]) {
		t.Fatalf("a new record has %d keys, the count an earlier release accepts", len(raw))
	}
	delete(raw, "requestedBy")
	if len(raw) != len(recordKeys[schemaVersion]) {
		t.Errorf("without requestedBy a new record has %d keys; want the earlier release's %d", len(raw), len(recordKeys[schemaVersion]))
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

// herdrLaunch is a Herdr reservation by this test process, to be confirmed.
func herdrLaunch(t *testing.T, id, name string) Launch {
	t.Helper()
	l := liveLaunch(t, id)
	l.Backend, l.Socket, l.Session, l.Name = BackendHerdr, "", "", name
	return l
}

// sha8 is the first 8 hex digits of the SHA-256 of s, computed here and not by the
// code under test.
func sha8(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

// The same number is an issue (refine) and a PR (ci-repair) in two repositories:
// four distinct record files and four distinct terminal names, and the names that
// are RECORDED in the files are the repo-scoped ones herdr.ValidTarget accepts.
func TestReserve_SameNumberAsIssueAndPRKeyInTwoReposGivesFourFilesAndFourTerminalNames(t *testing.T) {
	s, dir := newTestStore(t, Seams{})
	var keys []Key
	for _, repo := range []string{"owner/a", "owner/b"} {
		for _, workflow := range []string{WorkflowRefine, WorkflowCIRepair} {
			keys = append(keys, Key{Repo: repo, Issue: 42, Workflow: workflow})
		}
	}
	files, names := map[string]bool{}, map[string]bool{}
	for _, k := range keys {
		want := fmt.Sprintf("42-%s-%s", k.Workflow, sha8(k.Repo))
		if got := k.TerminalName(); got != want {
			t.Errorf("%+v TerminalName() = %q; want %q", k, got, want)
		}
		mustReserve(t, s, k, herdrLaunch(t, testLaunchID, k.TerminalName()))

		// Read back what the file holds, not what the helper returned.
		raw := readRecordKeys(t, recordPath(t, dir, k))
		name, _ := raw["name"].(string)
		if name != want || !herdr.ValidTarget(name) {
			t.Errorf("%+v recorded name %q; want the valid repo-scoped %q", k, name, want)
		}
		wantSubject := SubjectIssue
		if k.Workflow == WorkflowCIRepair {
			wantSubject = SubjectPR
		}
		if raw["subject"] != wantSubject || raw["workflow"] != k.Workflow || raw["schema"] != float64(3) {
			t.Errorf("%+v recorded subject %v workflow %v schema %v; want %s %s 3", k, raw["subject"], raw["workflow"], raw["schema"], wantSubject, k.Workflow)
		}
		files[filepath.Base(recordPath(t, dir, k))], names[name] = true, true
	}
	if len(files) != 4 || len(names) != 4 {
		t.Errorf("%d record files and %d terminal names for four keys; want 4 and 4 (%v)", len(files), len(names), names)
	}
	for _, name := range dirEntryNames(t, dir) {
		if name != ".lock" && !files[name] {
			t.Errorf("unexpected store entry %q", name)
		}
	}
	// A differently cased repository is the same key and the same name.
	if got, want := (Key{Repo: "OWNER/A", Issue: 42, Workflow: WorkflowRefine}).TerminalName(), keys[0].TerminalName(); got != want {
		t.Errorf("TerminalName is case-sensitive: %q != %q", got, want)
	}
}

// The name a record carries is the bare <n>-<workflow> or the repo-scoped
// TerminalName and nothing else; empty means the default.
func TestReserve_LaunchNameIsTheBareOrRepoScopedNameOnly(t *testing.T) {
	refine := testKey()
	ci := Key{Repo: "Owner/Repo", Issue: 42, Workflow: WorkflowCIRepair}
	cases := []struct {
		name    string
		key     Key
		backend string
		given   string
		want    string // the recorded name; "" = refused
	}{
		{"tmux default is the bare name", refine, BackendTmux, "", "42-refine"},
		{"Herdr refine default is the bare name", refine, BackendHerdr, "", "42-refine"},
		{"Herdr PR default is the repo-scoped name", ci, BackendHerdr, "", ci.TerminalName()},
		{"tmux PR default is the bare name", ci, BackendTmux, "", "42-ci-repair"},
		{"explicit bare name", refine, BackendHerdr, "42-refine", "42-refine"},
		{"explicit repo-scoped name", refine, BackendHerdr, refine.TerminalName(), refine.TerminalName()},
		{"explicit repo-scoped name on tmux", refine, BackendTmux, refine.TerminalName(), refine.TerminalName()},
		{"another number", refine, BackendHerdr, "43-refine", ""},
		{"another workflow", refine, BackendHerdr, "42-implement", ""},
		{"another repository's scoped name", refine, BackendHerdr, Key{Repo: "owner/other", Issue: 42, Workflow: WorkflowRefine}.TerminalName(), ""},
		{"scoped name with upper-case hex", refine, BackendHerdr, strings.ToUpper(refine.TerminalName()), ""},
		{"scoped name with a 9th hex digit", refine, BackendHerdr, refine.TerminalName() + "0", ""},
		{"a free-form name", refine, BackendHerdr, "my terminal", ""},
		{"a Herdr PR has no bare form", ci, BackendHerdr, "42-ci-repair", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, Seams{})
			l := liveLaunch(t, testLaunchID)
			l.Backend, l.Name = tc.backend, tc.given
			if tc.backend == BackendHerdr {
				l.Socket, l.Session = "", ""
			}
			res, err := s.Reserve(context.Background(), tc.key, l)
			if tc.want == "" {
				if res.State != Unknown || !errors.Is(err, ErrInvalid) {
					t.Fatalf("Reserve = %v, %v; want unknown, ErrInvalid", res.State, err)
				}
				if res.Reason == "" || strings.Contains(res.Reason, tc.given) {
					t.Errorf("reason %q: want a fixed reason that echoes no name", res.Reason)
				}
				if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) != 0 {
					t.Errorf("a refused Reserve left %d entries", len(entries))
				}
				return
			}
			if err != nil || res.State != Fresh {
				t.Fatalf("Reserve = %v, %v; want fresh", res.State, err)
			}
			if got := readRecordKeys(t, recordPath(t, dir, tc.key))["name"]; got != tc.want {
				t.Errorf("recorded name = %v; want %q", got, tc.want)
			}
		})
	}
	t.Run("a record carrying any other name is corrupt", func(t *testing.T) {
		for _, name := range []string{"43-refine", "42-implement", "other", "42-refine-0123abcd", strings.ToUpper(refine.TerminalName())} {
			s, dir := newTestStore(t, Seams{})
			mustReserve(t, s, refine, liveLaunch(t, testLaunchID))
			path := recordPath(t, dir, refine)
			rewriteRecord(t, path, map[string]any{"name": name})
			agePath(t, path)
			assertUnknownBoth(t, s, refine, path, ErrCorrupt)
		}
	})
}

// rewriteRecord sets raw keys of the record file at path, keeping the rest.
func rewriteRecord(t *testing.T, path string, set map[string]any) {
	t.Helper()
	raw := readRecordKeys(t, path)
	for key, value := range set {
		raw[key] = value
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The verdict is the closed set pending|verified|exited|unknown and is derived in
// one place: pending for Starting and for Reserve's own Fresh, verified only for a
// schema 3 Herdr Active, exited for Exited and unknown for everything else, Lookup's
// "no record" Fresh and a tmux or legacy Active included.
func TestResult_VerdictIsTheClosedSetDerivedFromTheStateAndRecord(t *testing.T) {
	gone := fmt.Errorf("%w", tmux.ErrWindowGone)
	t.Run("zero value claims nothing", func(t *testing.T) {
		if (Result{}).Verdict != VerdictUnknown || VerdictUnknown.String() != "unknown" || Verdict(99).String() != "unknown" {
			t.Errorf("the zero or an out-of-range verdict does not read as unknown")
		}
		for v, want := range map[Verdict]string{VerdictPending: "pending", VerdictVerified: "verified", VerdictExited: "exited"} {
			if v.String() != want {
				t.Errorf("%d reads as %q; want %q", v, v.String(), want)
			}
		}
	})
	t.Run("Reserve's Fresh is pending, with and without an exited record to replace", func(t *testing.T) {
		s, _ := newTestStore(t, world{panesErr: gone}.seams())
		k := testKey()
		res := mustReserve(t, s, k, liveLaunch(t, testLaunchID))
		if res.Verdict != VerdictPending {
			t.Errorf("Reserve over no record: verdict %v; want pending", res.Verdict)
		}
		// Confirm it, let it exit, then Reserve over the exited record.
		if err := s.Confirm(k, testLaunchID, res.Record.Generation, Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}); err != nil {
			t.Fatal(err)
		}
		over, err := s.Reserve(context.Background(), k, liveLaunch(t, otherLaunchID))
		if err != nil || over.State != Fresh || over.Verdict != VerdictPending {
			t.Errorf("Reserve over an exited record = %v/%v, %v; want fresh/pending", over.State, over.Verdict, err)
		}
	})
	t.Run("Lookup of no record is fresh and unknown", func(t *testing.T) {
		s, _ := newTestStore(t, Seams{})
		res, err := s.Lookup(context.Background(), testKey())
		if err != nil || res.State != Fresh || res.Verdict != VerdictUnknown {
			t.Errorf("Lookup = %v/%v, %v; want fresh/unknown", res.State, res.Verdict, err)
		}
	})
	t.Run("an error and a mint failure are unknown", func(t *testing.T) {
		s, _ := newTestStore(t, Seams{NewGeneration: func() (string, error) { return "", errors.New("no entropy") }})
		if res, _ := s.Reserve(context.Background(), testKey(), liveLaunch(t, testLaunchID)); res.State != Unknown || res.Verdict != VerdictUnknown {
			t.Errorf("Reserve with no generation = %v/%v; want unknown/unknown", res.State, res.Verdict)
		}
		if res, err := s.Lookup(context.Background(), Key{}); res.State != Unknown || res.Verdict != VerdictUnknown || !errors.Is(err, ErrInvalid) {
			t.Errorf("Lookup of an invalid key = %v/%v, %v; want unknown/unknown", res.State, res.Verdict, err)
		}
	})
	cases := []struct {
		name      string
		backend   string
		confirmed bool
		w         world
		state     State
		verdict   Verdict
	}{
		{"Starting", BackendTmux, false, world{reserverStart: testStart}, Starting, VerdictPending},
		{"Exited", BackendTmux, true, world{panesErr: gone}, Exited, VerdictExited},
		{"Active on tmux is never verified", BackendTmux, true, world{panes: []tmux.PaneProc{pane(testLaunchID, "0")}, procs: 1}, Active, VerdictUnknown},
		{"Unknown", BackendTmux, true, world{panesErr: errUnreadable}, Unknown, VerdictUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestStore(t, tc.w.seams())
			k := testKey()
			setupRecord(t, s, k, tc.backend, tc.confirmed)
			res, err := s.Lookup(context.Background(), k)
			if err != nil || res.State != tc.state || res.Verdict != tc.verdict {
				t.Errorf("Lookup = %v/%v, %v; want %v/%v", res.State, res.Verdict, err, tc.state, tc.verdict)
			}
		})
	}
	t.Run("Active on a schema 3 Herdr run is verified, on a legacy Herdr run is not", func(t *testing.T) {
		s, _ := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		if res, err := s.Lookup(context.Background(), testKey()); err != nil || res.State != Active || res.Verdict != VerdictVerified {
			t.Errorf("schema 3 Herdr = %v/%v, %v; want active/verified", res.State, res.Verdict, err)
		}
		legacy, dir := newTestStore(t, world{herdr: map[string]herdr.Result{testAddress: herdr.Present}, procs: 1}.seams())
		writeRecordFile(t, dir, testKey(), legacyRecordJSONSchema(t, 2, testKey(), BackendHerdr, true))
		if res, err := legacy.Lookup(context.Background(), testKey()); err != nil || res.State != Active || res.Verdict != VerdictUnknown {
			t.Errorf("schema 2 Herdr = %v/%v, %v; want active/unknown", res.State, res.Verdict, err)
		}
	})
}

// Every Result is built by the one constructor, so no result can carry a verdict
// that verdictOf did not derive: no other function has a Result literal.
func TestResult_IsOnlyBuiltByTheVerdictConstructor(t *testing.T) {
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
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "result" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.CompositeLit); ok {
					if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "Result" {
						t.Errorf("%s: %s builds a Result literal; use result() so the verdict is derived", name, fn.Name.Name)
					}
				}
				return true
			})
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("found no non-test source file to check")
	}
}

// Confirm of a Herdr run binds the Core-owned identity and the host evidence it
// read; a tmux run records none.
func TestConfirm_HerdrRecordsTheEvidenceItReadAndTmuxRecordsNone(t *testing.T) {
	t.Run("Herdr", func(t *testing.T) {
		coreGets, hostReads := 0, 0
		w := healthyWorld()
		seams := w.seams()
		core, host := seams.Terminal, seams.HostProcess
		seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
			coreGets++
			return core(ctx, target)
		}
		seams.HostProcess = func(pid int) HostState { hostReads++; return host(pid) }
		s, dir := newTestStore(t, seams)
		k := testKey()
		gen := mustReserve(t, s, k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}).Record.Generation

		if err := s.Confirm(k, testLaunchID, gen, containerPlacement); err != nil {
			t.Fatalf("Confirm = %v", err)
		}

		raw := readRecordKeys(t, recordPath(t, dir, k))
		want := map[string]any{
			"terminalPid": float64(testTermPid), "terminalStart": testTermStart,
			"terminalCreatedMs": float64(testCreatedMs), "coreInstance": testInstance,
			"address": testAddress, "name": "42-refine", "status": StatusConfirmed, "subject": SubjectIssue,
		}
		for key, v := range want {
			if raw[key] != v {
				t.Errorf("record %s = %v; want %v", key, raw[key], v)
			}
		}
		if coreGets != 1 || hostReads != 1 {
			t.Errorf("Confirm made %d Core gets and %d host reads; want 1 and 1", coreGets, hostReads)
		}
	})
	t.Run("tmux", func(t *testing.T) {
		calls := 0
		seams := Seams{
			Terminal: func(context.Context, string) (herdr.Terminal, herdr.Result) {
				calls++
				return herdr.Terminal{}, herdr.Unreachable
			},
			HostProcess: func(int) HostState { calls++; return HostState{} },
		}
		s, dir := newTestStore(t, seams)
		k := testKey()
		gen := mustReserve(t, s, k, liveLaunch(t, testLaunchID)).Record.Generation
		if err := s.Confirm(k, testLaunchID, gen, Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}); err != nil {
			t.Fatal(err)
		}
		raw := readRecordKeys(t, recordPath(t, dir, k))
		if raw["terminalPid"] != float64(0) || raw["terminalStart"] != "" || raw["terminalCreatedMs"] != float64(0) || raw["coreInstance"] != "" || calls != 0 {
			t.Errorf("a tmux run recorded Herdr evidence or read Core: %v, %d calls", raw, calls)
		}
	})
}

// Each probe of Confirm's attest failing, or not describing this run's terminal,
// confirms the placement with every evidence field empty, never partial; such a
// run is never verified, even when Core later matches the terminal exactly.
func TestConfirm_EveryAttestFailureConfirmsWithEmptyEvidenceAndIsNeverVerified(t *testing.T) {
	otherBoot := "ffff0000-0000-4000-8000-000000000000"
	cases := []struct {
		name string
		at   world
	}{
		{"Core unreachable", modified(healthyWorld(), func(w *world) { w.core = herdr.Unreachable })},
		{"Core reports the terminal absent", modified(healthyWorld(), func(w *world) { w.core = herdr.Absent })},
		{"host process unreadable", modified(healthyWorld(), func(w *world) { w.host = HostState{} })},
		{"host process gone", modified(healthyWorld(), func(w *world) { w.host = HostState{Gone: true} })},
		{"no Core instance evidence (terminal has no usable parent)", modified(healthyWorld(), func(w *world) { w.host.Instance = "" })},
		{"no start identity", modified(healthyWorld(), func(w *world) { w.host.Start = "" })},
		{"malformed start identity", modified(healthyWorld(), func(w *world) { w.host.Start = "not a start" })},
		{"malformed Core instance", modified(healthyWorld(), func(w *world) { w.host.Instance = "777-" + otherBoot })},
		{"Core instance of a parent that is pid 1", modified(healthyWorld(), func(w *world) { w.host.Instance = "1:8000@" + testBootID })},
		{"Core reports another name", modified(healthyWorld(), func(w *world) { w.term.Name = "7-refine" })},
		{"Core reports another address", modified(healthyWorld(), func(w *world) { w.term.Address = "t9" })},
		{"Core state not live", modified(healthyWorld(), func(w *world) { w.term.State = "exited" })},
		{"Core reports no created_ms", modified(healthyWorld(), func(w *world) { w.term.CreatedMs = 0 })},
		{"Core reports pid 1", modified(healthyWorld(), func(w *world) { w.term.Pid = 1 })},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := herdrRun(t, tc.at, healthyWorld(), containerPlacement)
			k := testKey()
			path := recordPath(t, dir, k)
			raw := readRecordKeys(t, path)
			if raw["status"] != StatusConfirmed || raw["address"] != testAddress || raw["terminalPid"] != float64(0) || raw["terminalStart"] != "" || raw["terminalCreatedMs"] != float64(0) || raw["coreInstance"] != "" {
				t.Fatalf("a failed attest left the record %v; want confirmed with all four evidence fields empty", raw)
			}
			before := snapshot(t, path)

			// Core and the host now match perfectly, and a process carries the ID.
			res, err := s.Lookup(context.Background(), k)

			if err != nil || res.State != Unknown || res.Verdict != VerdictUnknown {
				t.Errorf("Lookup = %v/%v (%q), %v; want unknown/unknown: a run with no evidence is never verified", res.State, res.Verdict, res.Reason, err)
			}
			assertUnchanged(t, path, before)
		})
	}
}

// Evidence is all or nothing, and every part must be well formed: a record with
// some of it, or malformed values, is corrupt (kept, Unknown for Lookup and
// Reserve), never half evidence. A reserved or tmux record carries none.
func TestRecord_PartialOrMalformedEvidenceIsCorruptAndKept(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]any
	}{
		{"no terminal pid", map[string]any{"terminalPid": 0}},
		{"terminal pid 1", map[string]any{"terminalPid": 1}},
		{"negative terminal pid", map[string]any{"terminalPid": -5}},
		{"no start identity", map[string]any{"terminalStart": ""}},
		{"malformed start identity", map[string]any{"terminalStart": "9000"}},
		{"start identity with a bad boot id", map[string]any{"terminalStart": "9000@zz"}},
		{"no created_ms", map[string]any{"terminalCreatedMs": 0}},
		{"negative created_ms", map[string]any{"terminalCreatedMs": -1}},
		{"no Core instance", map[string]any{"coreInstance": ""}},
		{"Core instance without a parent", map[string]any{"coreInstance": "8000@" + testBootID}},
		{"Core instance of parent pid 1", map[string]any{"coreInstance": "1:8000@" + testBootID}},
		{"Core instance of parent pid 0", map[string]any{"coreInstance": "0:8000@" + testBootID}},
		{"Core instance with a malformed parent start", map[string]any{"coreInstance": "777:soon"}},
		{"Core instance with a non-numeric parent", map[string]any{"coreInstance": "abc:8000@" + testBootID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			k := testKey()
			path := recordPath(t, dir, k)
			rewriteRecord(t, path, tc.set)
			agePath(t, path)
			assertUnknownBoth(t, s, k, path, ErrCorrupt)
		})
	}
	t.Run("a well-formed rewrite is the control", func(t *testing.T) {
		s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		rewriteRecord(t, recordPath(t, dir, testKey()), map[string]any{"terminalPid": 5150, "coreInstance": "778:8000@" + testBootID})
		if res, err := s.Lookup(context.Background(), testKey()); err != nil || res.State == Unknown && res.Reason == ErrCorrupt.Error() {
			t.Fatalf("a well-formed record was refused: %v, %v", res.Reason, err)
		}
	})
	t.Run("a reserved record with evidence", func(t *testing.T) {
		s, dir := newTestStore(t, Seams{})
		mustReserve(t, s, testKey(), liveLaunch(t, testLaunchID))
		path := recordPath(t, dir, testKey())
		rewriteRecord(t, path, map[string]any{"terminalPid": testTermPid, "terminalStart": testTermStart, "terminalCreatedMs": testCreatedMs, "coreInstance": testInstance})
		agePath(t, path)
		assertUnknownBoth(t, s, testKey(), path, ErrCorrupt)
	})
	t.Run("a confirmed tmux record with evidence", func(t *testing.T) {
		s, dir := newTestStore(t, Seams{})
		setupRecord(t, s, testKey(), BackendTmux, true)
		path := recordPath(t, dir, testKey())
		rewriteRecord(t, path, map[string]any{"terminalPid": testTermPid, "terminalStart": testTermStart, "terminalCreatedMs": testCreatedMs, "coreInstance": testInstance})
		agePath(t, path)
		assertUnknownBoth(t, s, testKey(), path, ErrCorrupt)
	})
}

// A container-less Herdr placement (a host launch) is valid in schema 3 only; tmux
// always needs its container, and half a placement is refused.
func TestConfirm_ContainerlessPlacementIsValidForSchema3HerdrOnly(t *testing.T) {
	t.Run("Herdr host launch", func(t *testing.T) {
		s, dir := herdrRun(t, healthyWorld(), healthyWorld(), hostPlacement)
		raw := readRecordKeys(t, recordPath(t, dir, testKey()))
		if raw["container"] != "" || raw["runtime"] != "" || raw["terminalPid"] != float64(testTermPid) || raw["status"] != StatusConfirmed {
			t.Errorf("host launch record = %v; want confirmed, no container, evidence recorded", raw)
		}
		if _, err := s.Lookup(context.Background(), testKey()); err != nil {
			t.Errorf("a host launch record is refused: %v", err)
		}
	})
	t.Run("refused placements leave the reservation untouched", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			backend string
			p       Placement
		}{
			{"tmux without a container", BackendTmux, Placement{WindowID: testWindow, PaneID: testPane}},
			{"Herdr with a container but no runtime", BackendHerdr, Placement{Address: testAddress, Container: testContainer}},
			{"Herdr with a runtime but no container", BackendHerdr, Placement{Address: testAddress, Runtime: testRuntime}},
		} {
			s, dir := newTestStore(t, healthyWorld().seams())
			k := testKey()
			l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: tc.backend, LaunchID: testLaunchID}
			if tc.backend == BackendTmux {
				l.Socket, l.Session = testSocket, testSession
			}
			gen := mustReserve(t, s, k, l).Record.Generation
			path := recordPath(t, dir, k)
			agePath(t, path)
			before := snapshot(t, path)
			if err := s.Confirm(k, testLaunchID, gen, tc.p); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s: Confirm = %v; want ErrInvalid", tc.name, err)
			}
			assertUnchanged(t, path, before)
		}
	})
	t.Run("a schema 2 Herdr record without a container is corrupt", func(t *testing.T) {
		s, dir := newTestStore(t, Seams{})
		k := testKey()
		data := bytes.Replace(legacyRecordJSONSchema(t, 2, k, BackendHerdr, true), []byte(`"container":"`+testContainer+`"`), []byte(`"container":""`), 1)
		data = bytes.Replace(data, []byte(`"runtime":"`+testRuntime+`"`), []byte(`"runtime":""`), 1)
		path := writeRecordFile(t, dir, k, data)
		agePath(t, path)
		assertUnknownBoth(t, s, k, path, ErrCorrupt)
	})
}

// A forged or copied record is never verified, and a read never rewrites it. The
// store is host-private, but a record copied from another run or key, or edited to
// claim evidence the live terminal does not have, must not read as that terminal.
func TestLookup_ForgedOrCopiedRecordIsNeverVerifiedAndTheFileIsUnchanged(t *testing.T) {
	t.Run("a record copied from another key", func(t *testing.T) {
		for _, other := range []Key{
			{Repo: "owner/other", Issue: 42, Workflow: WorkflowRefine},
			{Repo: "owner/repo", Issue: 42, Workflow: WorkflowCIRepair},
			{Repo: "owner/repo", Issue: 43, Workflow: WorkflowRefine},
		} {
			s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
			k := testKey()
			// Another key's valid confirmed record, byte for byte, in this key's file.
			donor, donorDir := newTestStore(t, healthyWorld().seams())
			gen := mustReserve(t, donor, other, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}).Record.Generation
			if err := donor.Confirm(other, testLaunchID, gen, containerPlacement); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(recordPath(t, donorDir, other))
			if err != nil {
				t.Fatal(err)
			}
			path := recordPath(t, dir, k)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			agePath(t, path)
			assertUnknownBoth(t, s, k, path, ErrKeyMismatch)
		}
	})
	t.Run("a record claiming evidence the live terminal does not have", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			set  map[string]any
		}{
			{"another terminal process start (a pid the forger does not control)", map[string]any{"terminalStart": "9001@" + testBootID}},
			{"another Core instance", map[string]any{"coreInstance": "778:8000@" + testBootID}},
			{"another created_ms (another incarnation of the address)", map[string]any{"terminalCreatedMs": testCreatedMs + 1}},
			{"another terminal pid", map[string]any{"terminalPid": testTermPid + 1}},
			{"a checkpoint of another launch (its ID is carried by no process)", map[string]any{"launchId": otherLaunchID}},
			{"a checkpoint of another terminal name", map[string]any{"name": "42-refine-" + sha8("owner/repo")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
				k := testKey()
				path := recordPath(t, dir, k)
				rewriteRecord(t, path, tc.set)
				agePath(t, path)
				before := snapshot(t, path)

				res, err := s.Lookup(context.Background(), k)

				if err != nil || res.State == Active || res.Verdict == VerdictVerified {
					t.Fatalf("Lookup = %v/%v (%q), %v; want never active or verified", res.State, res.Verdict, res.Reason, err)
				}
				if res.State != Unknown {
					t.Errorf("Lookup = %v; want unknown with a live process and a live terminal", res.State)
				}
				assertUnchanged(t, path, before)
				if again, err := s.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: otherLaunchID}); err != nil || again.State == Fresh || again.Verdict == VerdictVerified {
					t.Errorf("Reserve over a forged record = %v/%v, %v; want no new reservation and never verified", again.State, again.Verdict, err)
				}
				assertUnchanged(t, path, before)
			})
		}
	})
	t.Run("a downgrade to schema 2 that keeps the evidence keys", func(t *testing.T) {
		s, dir := herdrRun(t, healthyWorld(), healthyWorld(), containerPlacement)
		path := recordPath(t, dir, testKey())
		rewriteRecord(t, path, map[string]any{"schema": 2})
		agePath(t, path)
		assertUnknownBoth(t, s, testKey(), path, ErrCorrupt)
	})
}

// The lock is released while Confirm reads Core, so a late Confirm can find its
// reservation replaced meanwhile: it is ErrNotOwned, and the replacement stays
// byte-identical, never overwritten with the late launch's placement or evidence.
func TestConfirm_LateConfirmAfterReplacementDuringTheAttestIsNotOwned(t *testing.T) {
	replacements := []struct {
		name     string
		launchID string
	}{
		{"by another launch", otherLaunchID},
		{"by the same launch ID with a new generation", testLaunchID},
	}
	for _, rep := range replacements {
		t.Run(rep.name, func(t *testing.T) {
			var (
				dir, path  string
				replaced   fileState
				replaceErr error
			)
			k := testKey()
			s, d := newTestStore(t, healthyWorld().seams())
			dir, path = d, recordPath(t, d, k)
			gen := mustReserve(t, s, k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}).Record.Generation
			core := s.seams.Terminal
			once := false
			s.seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
				if !once {
					once = true
					other := New(dir, Options{})
					if replaceErr = other.Release(k, testLaunchID, gen); replaceErr == nil {
						res, err := other.Reserve(context.Background(), k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: rep.launchID})
						if err != nil || res.State != Fresh {
							replaceErr = fmt.Errorf("replacing Reserve = %v, %v", res.State, err)
						} else {
							agePath(t, path)
							replaced = snapshot(t, path)
						}
					}
				}
				return core(ctx, target)
			}

			err := s.Confirm(k, testLaunchID, gen, containerPlacement)

			if replaceErr != nil {
				t.Fatalf("replacing the reservation during the attest: %v", replaceErr)
			}
			if !errors.Is(err, ErrNotOwned) {
				t.Fatalf("late Confirm = %v; want ErrNotOwned", err)
			}
			assertUnchanged(t, path, replaced)
		})
	}
}

// A reservation that is already refused (not owned, a bad placement) reads no Core
// and no host process: the attest runs only for the owner.
func TestConfirm_NotOwnedOrInvalidReadsNoCore(t *testing.T) {
	calls := 0
	seams := healthyWorld().seams()
	core := seams.Terminal
	seams.Terminal = func(ctx context.Context, target string) (herdr.Terminal, herdr.Result) {
		calls++
		return core(ctx, target)
	}
	s, _ := newTestStore(t, seams)
	k := testKey()
	gen := mustReserve(t, s, k, Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID}).Record.Generation
	if err := s.Confirm(k, otherLaunchID, gen, containerPlacement); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm by another launch = %v; want ErrNotOwned", err)
	}
	if err := s.Confirm(k, testLaunchID, testGeneration, containerPlacement); !errors.Is(err, ErrNotOwned) {
		t.Errorf("Confirm with another generation = %v; want ErrNotOwned", err)
	}
	if err := s.Confirm(k, testLaunchID, gen, Placement{WindowID: testWindow, PaneID: testPane, Container: testContainer, Runtime: testRuntime}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Confirm with a tmux placement on a Herdr record = %v; want ErrInvalid", err)
	}
	if calls != 0 {
		t.Errorf("a refused Confirm made %d Core gets; want none", calls)
	}
}

// --- #1901: the recorded Remote Control requester --------------------------------

// herdrRequesterLaunch is a Herdr reservation, confirmable with
// containerPlacement, made for requester.
func herdrRequesterLaunch(requester string) Launch {
	return Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, LaunchID: testLaunchID, RequestedBy: requester}
}

// deleteRecordKey removes a key the record file at path must hold, so the file
// reads like one an earlier release wrote.
func deleteRecordKey(t *testing.T, path, key string) {
	t.Helper()
	raw := readRecordKeys(t, path)
	if _, ok := raw[key]; !ok {
		t.Fatalf("the record has no %s key to remove: %v", key, raw)
	}
	delete(raw, key)
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReserve_StoresTheRequesterThroughConfirmAndLookup(t *testing.T) {
	for _, tc := range []struct{ given, want string }{
		{RequestedByFlag, "flag"},
		{RequestedByConfig, "config"},
		{RequestedByNone, "none"},
		{"", "none"},
	} {
		t.Run("requester "+strconv.Quote(tc.given), func(t *testing.T) {
			s, dir := newTestStore(t, healthyWorld().seams())
			k := testKey()
			res := mustReserve(t, s, k, herdrRequesterLaunch(tc.given))
			path := recordPath(t, dir, k)
			if got := readRecordKeys(t, path)["requestedBy"]; got != tc.want || res.Record.RequestedBy != tc.want {
				t.Errorf("after Reserve: file requestedBy = %v, result = %q; want %q", got, res.Record.RequestedBy, tc.want)
			}

			if err := s.Confirm(k, testLaunchID, res.Record.Generation, containerPlacement); err != nil {
				t.Fatalf("Confirm: %v", err)
			}
			if got := readRecordKeys(t, path)["requestedBy"]; got != tc.want {
				t.Errorf("after Confirm: file requestedBy = %v; want %q", got, tc.want)
			}

			look, err := s.Lookup(context.Background(), k)
			if err != nil || look.State != Active || look.Record.RequestedBy != tc.want {
				t.Errorf("Lookup = %v requestedBy %q, %v; want active, %q", look.State, look.Record.RequestedBy, err, tc.want)
			}
		})
	}
}

func TestReserve_RequesterOutsideTheSetIsRefusedAndNothingIsWritten(t *testing.T) {
	bad := []string{"cli-request", "Flag", "NONE", "flag ", "null"}
	for _, requester := range bad {
		t.Run("no record/"+strconv.Quote(requester), func(t *testing.T) {
			s, dir := newTestStore(t, Seams{})
			l := liveLaunch(t, testLaunchID)
			l.RequestedBy = requester

			res, err := s.Reserve(context.Background(), testKey(), l)

			if res.State != Unknown || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Reserve = %v, %v; want unknown, ErrInvalid", res.State, err)
			}
			if res.Reason == "" || strings.Contains(res.Reason, requester) {
				t.Errorf("reason %q: want a fixed reason that echoes no requester", res.Reason)
			}
			if _, err := os.Lstat(recordPath(t, dir, testKey())); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused Reserve wrote a record: %v", err)
			}
		})
	}
	t.Run("proven-exited record stays in place", func(t *testing.T) {
		s, dir := newTestStore(t, world{panesErr: fmt.Errorf("%w", tmux.ErrWindowGone)}.seams())
		k := testKey()
		setupRecord(t, s, k, BackendTmux, true)
		path := recordPath(t, dir, k)
		agePath(t, path)
		before := snapshot(t, path)
		l := Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendTmux, Socket: testSocket, Session: testSession, LaunchID: otherLaunchID, RequestedBy: "cli-request"}

		res, err := s.Reserve(context.Background(), k, l)

		if res.State != Unknown || !errors.Is(err, ErrInvalid) {
			t.Fatalf("Reserve = %v, %v; want unknown, ErrInvalid", res.State, err)
		}
		assertUnchanged(t, path, before)
		// The kept record is the exited one: a valid requester replaces it.
		l.RequestedBy = RequestedByFlag
		if res, err := s.Reserve(context.Background(), k, l); err != nil || res.State != Fresh {
			t.Fatalf("Reserve with a valid requester = %v, %v; want fresh", res.State, err)
		}
	})
}

// A record an earlier release wrote has no requestedBy key: it is still read and
// confirmed, and Confirm does not add the key.
func TestRecord_WithoutARequesterStillReadsAndConfirms(t *testing.T) {
	w := healthyWorld()
	w.reserverStart = testStart // the reserver is alive, so the reservation is starting
	s, dir := newTestStore(t, w.seams())
	k := testKey()
	gen := mustReserve(t, s, k, herdrRequesterLaunch(RequestedByFlag)).Record.Generation
	path := recordPath(t, dir, k)
	deleteRecordKey(t, path, "requestedBy")

	look, err := s.Lookup(context.Background(), k)

	if err != nil || look.State != Starting || look.Record.RequestedBy != "" {
		t.Fatalf("Lookup = %v (%q) requestedBy %q, %v; want starting with no requester", look.State, look.Reason, look.Record.RequestedBy, err)
	}
	if err := s.Confirm(k, testLaunchID, gen, containerPlacement); err != nil {
		t.Fatalf("Confirm of a record with no requester: %v", err)
	}
	if raw := readRecordKeys(t, path); raw["status"] != StatusConfirmed {
		t.Errorf("record status = %v; want confirmed", raw["status"])
	} else if _, ok := raw["requestedBy"]; ok {
		t.Errorf("Confirm added a requestedBy key: %v", raw["requestedBy"])
	}
	if look, err := s.Lookup(context.Background(), k); err != nil || look.State != Active {
		t.Errorf("Lookup after Confirm = %v (%q), %v; want active", look.State, look.Reason, err)
	}
}

func TestRecord_InvalidStoredRequesterIsCorruptAndKept(t *testing.T) {
	k := testKey()
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"null", nil},
		{"empty string", ""},
		{"outside the set", "cli-request"},
		{"wrong case", "Flag"},
		{"a number", 1},
		{"a boolean", true},
		{"an object", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, dir := newTestStore(t, Seams{})
			mustReserve(t, s, k, liveLaunch(t, testLaunchID))
			path := recordPath(t, dir, k)
			rewriteRecord(t, path, map[string]any{"requestedBy": tc.value})
			agePath(t, path)
			assertUnknownBoth(t, s, k, path, ErrCorrupt)
		})
	}
	t.Run("a value of the set is the control", func(t *testing.T) {
		s, dir := newTestStore(t, Seams{})
		mustReserve(t, s, k, liveLaunch(t, testLaunchID))
		rewriteRecord(t, recordPath(t, dir, k), map[string]any{"requestedBy": "config"})
		res, err := s.Lookup(context.Background(), k)
		if err != nil || res.State != Starting || res.Record.RequestedBy != "config" {
			t.Fatalf("Lookup = %v (%q) requestedBy %q, %v; want starting, config", res.State, res.Reason, res.Record.RequestedBy, err)
		}
	})
}

// Schemas 1 and 2 never carried the key: a record that does is corrupt.
func TestLegacyRecords_CarryingARequesterAreCorrupt(t *testing.T) {
	k := testKey()
	for _, schema := range []int{1, 2} {
		for _, requester := range []string{"flag", "none", ""} {
			t.Run(fmt.Sprintf("schema %d, %q", schema, requester), func(t *testing.T) {
				s, dir := newTestStore(t, Seams{})
				data := legacyRecordJSONSchema(t, schema, k, BackendTmux, true)
				data = append(bytes.TrimSuffix(data, []byte("}")), []byte(`,"requestedBy":"`+requester+`"}`)...)
				path := writeRecordFile(t, dir, k, data)
				agePath(t, path)
				assertUnknownBoth(t, s, k, path, ErrCorrupt)
			})
		}
	}
}

// ---- the run's recorded Core endpoint (#2124) ----

const (
	// storedSocket is the Core endpoint a launch records; ambientSocket is the one
	// a later reader's own environment names.
	storedSocket  = "/run/user/1000/herdr-core/stored.sock"
	ambientSocket = "/run/user/1000/herdr-core/ambient.sock"
)

// coreCalls records which Core each read reached.
type coreCalls struct {
	pinned  []string // the socket of each pinned read
	ambient int
}

// twoCores are the seams of a host with two Cores: the pinned seams answer from
// stored, and only for storedSocket, and the ambient ones from ambient.
// Everything that is not a Core read (processes, clock) reads from stored.
func twoCores(stored, ambient world) (Seams, *coreCalls) {
	calls := &coreCalls{}
	seams, there, here := stored.seams(), stored.seams(), ambient.seams()
	seams.Terminal = func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
		calls.ambient++
		return here.Terminal(ctx, address)
	}
	seams.Herdr = func(ctx context.Context, target string) herdr.Result {
		calls.ambient++
		return here.Herdr(ctx, target)
	}
	seams.TerminalAt = func(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result) {
		calls.pinned = append(calls.pinned, socket)
		if socket != storedSocket {
			return herdr.Terminal{}, herdr.Unreachable
		}
		return there.Terminal(ctx, address)
	}
	seams.HerdrAt = func(ctx context.Context, socket, target string) herdr.Result {
		calls.pinned = append(calls.pinned, socket)
		if socket != storedSocket {
			return herdr.Unreachable
		}
		return there.Herdr(ctx, target)
	}
	return seams, calls
}

// assertReadCore fails unless every Core read went to the endpoint the record
// holds: the pinned seams for socket, or the ambient ones when it is empty.
func assertReadCore(t *testing.T, calls *coreCalls, socket string) {
	t.Helper()
	if socket == "" {
		if calls.ambient == 0 || len(calls.pinned) != 0 {
			t.Errorf("ambient reads %d, pinned reads %q; want only ambient reads", calls.ambient, calls.pinned)
		}
		return
	}
	if calls.ambient != 0 || len(calls.pinned) == 0 || slices.ContainsFunc(calls.pinned, func(s string) bool { return s != socket }) {
		t.Errorf("ambient reads %d, pinned reads %q; want only reads of %q", calls.ambient, calls.pinned, socket)
	}
}

func coreLaunch(socket string) Launch {
	return Launch{LauncherPID: testPID, LauncherStart: testStart, Backend: BackendHerdr, Socket: socket, LaunchID: testLaunchID}
}

// coreRun reserves testKey() with socket and confirms it while both Cores and the
// host are healthy. It returns the store and its directory.
func coreRun(t *testing.T, socket string) (*Store, string) {
	t.Helper()
	seams, _ := twoCores(healthyWorld(), healthyWorld())
	s, dir := newTestStore(t, seams)
	k := testKey()
	gen := mustReserve(t, s, k, coreLaunch(socket)).Record.Generation
	if err := s.Confirm(k, testLaunchID, gen, containerPlacement); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	return s, dir
}

func TestReserve_RefusesAnUncleanCoreSocketAndWritesNothing(t *testing.T) {
	for _, socket := range []string{"/run/user/../core.sock", "/run//core.sock", "/run/./core.sock", "/run/core.sock/", "core.sock"} {
		t.Run(socket, func(t *testing.T) {
			s, dir := newTestStore(t, healthyWorld().seams())

			res, err := s.Reserve(context.Background(), testKey(), coreLaunch(socket))

			if res.State != Unknown || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Reserve = %v, %v; want unknown, ErrInvalid", res.State, err)
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Errorf("Reserve wrote to the store: %v", err)
			}
		})
	}
	t.Run("a clean Core socket is recorded", func(t *testing.T) {
		s, dir := newTestStore(t, healthyWorld().seams())
		mustReserve(t, s, testKey(), coreLaunch(storedSocket))
		if raw := readRecordKeys(t, recordPath(t, dir, testKey())); raw["socket"] != storedSocket {
			t.Errorf("record socket = %v; want %q", raw["socket"], storedSocket)
		}
	})
	t.Run("a tmux socket keeps its own rule", func(t *testing.T) {
		s, _ := newTestStore(t, healthyWorld().seams())
		l := coreLaunch("/run//tmux.sock")
		l.Backend, l.Session = BackendTmux, testSession
		mustReserve(t, s, testKey(), l)
	})
}

func TestConfirm_ReadsTheTerminalThroughTheStoredEndpoint(t *testing.T) {
	// The other Core holds a different terminal at the same address, which must
	// never be the evidence.
	other := modified(healthyWorld(), func(w *world) { w.term.CreatedMs++ })
	for _, tc := range []struct {
		name, socket    string
		stored, ambient world
	}{
		{"stored endpoint", storedSocket, healthyWorld(), other},
		{"an empty stored value is the ambient Core", "", other, healthyWorld()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seams, calls := twoCores(tc.stored, tc.ambient)
			s, dir := newTestStore(t, seams)
			k := testKey()
			gen := mustReserve(t, s, k, coreLaunch(tc.socket)).Record.Generation

			if err := s.Confirm(k, testLaunchID, gen, containerPlacement); err != nil {
				t.Fatalf("Confirm: %v", err)
			}

			raw := readRecordKeys(t, recordPath(t, dir, k))
			if raw["terminalCreatedMs"] != float64(testCreatedMs) || raw["socket"] != tc.socket {
				t.Errorf("record createdMs %v socket %v; want %d, %q", raw["terminalCreatedMs"], raw["socket"], int64(testCreatedMs), tc.socket)
			}
			assertReadCore(t, calls, tc.socket)
		})
	}
}

func TestLookup_ReadsARunThroughItsStoredEndpoint(t *testing.T) {
	name := "42-refine"
	gone := modified(healthyWorld(), func(w *world) { w.core, w.procs = herdr.Absent, 0 })
	silent := modified(healthyWorld(), func(w *world) { w.core, w.procs = herdr.Unreachable, 0 })
	probe := func(r herdr.Result) world { return world{herdr: map[string]herdr.Result{name: r}} }
	cases := []struct {
		name            string
		socket          string
		confirmed       bool
		stored, ambient world
		want            State
	}{
		{"confirmed run, another ambient Core", storedSocket, true, healthyWorld(), gone, Active},
		{"confirmed run, no stored endpoint", "", true, modified(healthyWorld(), func(w *world) { w.core = herdr.Absent }), healthyWorld(), Active},
		{"confirmed run, stored Core says gone", storedSocket, true, gone, healthyWorld(), Exited},
		{"confirmed run, stored Core unreachable, ambient says absent", storedSocket, true, silent, gone, Unknown},
		{"dead reserver, stored Core says absent", storedSocket, false, probe(herdr.Absent), probe(herdr.Present), Exited},
		{"dead reserver, no stored endpoint", "", false, probe(herdr.Present), probe(herdr.Absent), Exited},
		{"dead reserver, stored Core unreachable, ambient says absent", storedSocket, false, probe(herdr.Unreachable), probe(herdr.Absent), Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				s   *Store
				dir string
			)
			if tc.confirmed {
				s, dir = coreRun(t, tc.socket)
			} else {
				s, dir = newTestStore(t, Seams{})
				mustReserve(t, s, testKey(), coreLaunch(tc.socket))
			}
			seams, calls := twoCores(tc.stored, tc.ambient)
			s.seams = seams.withDefaults()

			res, err := s.Lookup(context.Background(), testKey())

			if err != nil || res.State != tc.want {
				t.Fatalf("Lookup = %v (%q), %v; want %v", res.State, res.Reason, err, tc.want)
			}
			assertReadCore(t, calls, tc.socket)
			_, statErr := os.Lstat(recordPath(t, dir, testKey()))
			if kept := statErr == nil; kept != (tc.want != Exited) {
				t.Errorf("record kept = %v after %v", kept, tc.want)
			}
		})
	}
}

func TestStop_ActsOnTheRunsStoredEndpoint(t *testing.T) {
	for _, tc := range []struct{ name, socket, want string }{
		{"stored endpoint, another ambient Core", storedSocket, storedSocket},
		{"an empty stored value is the ambient Core", "", stopSocket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateStop(t)
			s, dir := coreRun(t, tc.socket)
			gen := generationOf(t, recordPath(t, dir, testKey()))
			f := attach(t, s, dir, wantHandle(gen), gen, healthyWorld())
			if tc.socket != "" {
				// The fake Core answers only at the stored endpoint, and the reader's
				// environment names another.
				f.endpoint = tc.socket
				s.seams.Endpoint = func() string { return ambientSocket }
			}

			res, err := f.stop()

			assertStop(t, res, err, OutcomeStopped, "")
			if want := []killCall{{tc.want, testAddress}}; !slices.Equal(f.log.kills, want) {
				t.Errorf("kills = %v; want %v", f.log.kills, want)
			}
			if len(f.log.terminalSockets) == 0 || f.log.plainTerminal != 0 ||
				slices.ContainsFunc(f.log.terminalSockets, func(s string) bool { return s != tc.want }) {
				t.Errorf("pinned reads %q, ambient reads %d; want only reads of %q", f.log.terminalSockets, f.log.plainTerminal, tc.want)
			}
		})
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
