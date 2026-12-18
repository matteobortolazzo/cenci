package daemon

// The host-private babysit recovery summary file (#1937): the full summary, entries
// included, that the daemon writes for host `cenci status` while every socket subscriber
// gets the counts only. These tests drive the file through the daemon's persist seam and
// read it back through ReadBabysitRecoveryFile, the way `cenci status` does, over an
// isolated XDG_STATE_HOME (watch/docs/test-isolation.md).
//
// The on-disk shape is pinned here once: the file summary.json in BabysitRecoveryDir()
// holding {"schema":1,"summary":<the babysitRecovery object>}. status_babysit_test.go's
// writeRecoveryFile writes the same shape for the binary it runs.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const (
	recoveryFixtureFile = "summary.json"
	recoveryEmptyObject = `{"pending":0,"recovered":0,"blocked":0,"entries":[]}`
)

// recoveryFileHome points XDG_STATE_HOME at a fresh directory and returns it with the
// directory the summary file belongs in.
func recoveryFileHome(t *testing.T) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	return home, filepath.Join(home, "cenci", "babysit-recovery")
}

// writeRecoveryFixture writes raw as the summary file, the way a stray writer would.
func writeRecoveryFixture(t *testing.T, dir, raw string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, recoveryFixtureFile)
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// hostPersistSeam is the persist seam of a daemon wired as in production.
func hostPersistSeam(t *testing.T) func(*watch.BabysitRecovery) error {
	t.Helper()
	hostEnvClear(t)
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.installHostSeams(func(string, string) bool { return true })
	if d.babysitRecoverPersist == nil {
		t.Fatal("installHostSeams did not install the persist seam")
	}
	return d.babysitRecoverPersist
}

func TestBabysitRecoveryFile_DirectorySitsBesideTheCapacityDirectory(t *testing.T) {
	t.Run("a resolved state home", func(t *testing.T) {
		_, want := recoveryFileHome(t)
		if got := BabysitRecoveryDir(); got != want {
			t.Errorf("BabysitRecoveryDir() = %q, want %q", got, want)
		}
		if beside := filepath.Join(filepath.Dir(capacity.Dir()), "babysit-recovery"); BabysitRecoveryDir() != beside {
			t.Errorf("BabysitRecoveryDir() = %q, want the sibling of capacity.Dir() %q", BabysitRecoveryDir(), beside)
		}
	})
	t.Run("an unresolved state home is empty", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("HOME", "")
		if got := BabysitRecoveryDir(); got != "" {
			t.Errorf("BabysitRecoveryDir() = %q with no state home, want \"\"", got)
		}
	})
}

// What the daemon writes, the reader returns whole: counts, the stale marker and every
// entry in order; an empty list comes back as an empty (non-nil) array, and the file is
// readable by its owner alone.
func TestBabysitRecoveryFile_ReadsBackWhatTheDaemonWrites(t *testing.T) {
	full := &watch.BabysitRecovery{Pending: 1, Recovered: 2, Blocked: 1, Stale: true, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "o/r", PR: "41", Outcome: "pending", Reason: "arm in progress", NextAction: "wait"},
		{Repo: "a/z", PR: "7", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 7"},
	}}
	empty := &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{}}
	for name, want := range map[string]*watch.BabysitRecovery{"a full summary": full, "an empty summary": empty} {
		t.Run(name, func(t *testing.T) {
			_, dir := recoveryFileHome(t)
			persist := hostPersistSeam(t)

			if err := persist(want); err != nil {
				t.Fatalf("persist: %v", err)
			}

			got, exists, err := ReadBabysitRecoveryFile(BabysitRecoveryDir())
			if err != nil || !exists {
				t.Fatalf("read = (exists %v, err %v), want the file back", exists, err)
			}
			if !reflect.DeepEqual(got, *want) {
				t.Errorf("read back %+v, want %+v", got, *want)
			}
			if info, err := os.Lstat(filepath.Join(dir, recoveryFixtureFile)); err != nil || info.Mode().Perm()&0o077 != 0 {
				t.Errorf("summary file = %v, %v, want a file only its owner can read or write", info, err)
			}
			if info, err := os.Lstat(dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("summary directory = %v, %v, want 0700", info, err)
			}
		})
	}

	t.Run("a later write replaces the earlier one", func(t *testing.T) {
		recoveryFileHome(t)
		persist := hostPersistSeam(t)
		if err := persist(full); err != nil {
			t.Fatal(err)
		}
		if err := persist(empty); err != nil {
			t.Fatal(err)
		}
		got, exists, err := ReadBabysitRecoveryFile(BabysitRecoveryDir())
		if err != nil || !exists || !reflect.DeepEqual(got, *empty) {
			t.Errorf("read = (%+v, %v, %v), want the later summary %+v", got, exists, err, *empty)
		}
	})
}

// No file is not an error: `cenci status` says "missing", not "unreadable", and nothing
// is created by looking.
func TestBabysitRecoveryFile_AnAbsentFileIsNotAnError(t *testing.T) {
	_, dir := recoveryFileHome(t)
	for name, prepare := range map[string]func(){
		"no directory":       func() {},
		"an empty directory": func() { _ = os.MkdirAll(dir, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			prepare()
			got, exists, err := ReadBabysitRecoveryFile(dir)
			if exists || err != nil || !reflect.DeepEqual(got, watch.BabysitRecovery{}) {
				t.Errorf("read = (%+v, %v, %v), want the zero summary, no file and no error", got, exists, err)
			}
		})
	}
	if _, err := os.Lstat(dir); err == nil {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("reading created %d entries in the directory", len(entries))
		}
	}
}

// A file the reader cannot vouch for is an error with no summary, never a partial one,
// and the error never carries a path. The first row is the control: the same shape, valid.
func TestBabysitRecoveryFile_RefusesWhatItCannotVouchFor(t *testing.T) {
	entry := `{"repo":"o/r","pr":"42","outcome":"blocked","reason":"launch target missing","nextAction":"cenci babysit reset 42"}`
	summary := `{"pending":0,"recovered":0,"blocked":1,"entries":[` + entry + `]}`
	cases := []struct {
		name, raw string
		ok        bool
	}{
		{"a valid file", `{"schema":1,"summary":` + summary + `}`, true},
		{"not json", `{not json`, false},
		{"an empty file", ``, false},
		{"data after the object", `{"schema":1,"summary":` + summary + `} {}`, false},
		{"an unknown schema", `{"schema":2,"summary":` + summary + `}`, false},
		{"no schema", `{"summary":` + summary + `}`, false},
		{"an unknown top-level field", `{"schema":1,"extra":true,"summary":` + summary + `}`, false},
		{"an unknown summary field", `{"schema":1,"summary":{"pending":0,"recovered":0,"blocked":0,"surprise":1,"entries":[]}}`, false},
		{"an unknown entry field", `{"schema":1,"summary":{"pending":0,"recovered":0,"blocked":1,"entries":[{"repo":"o/r","pr":"1","outcome":"blocked","reason":"x","nextAction":"y","path":"/home/dev"}]}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := recoveryFileHome(t)
			writeRecoveryFixture(t, dir, tc.raw)

			got, _, err := ReadBabysitRecoveryFile(dir)

			if tc.ok {
				if err != nil || got.Blocked != 1 || len(got.Entries) != 1 || got.Entries[0].PR != "42" {
					t.Errorf("read = (%+v, %v), want the one blocked entry", got, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("read of %q returned no error", tc.raw)
			}
			if !reflect.DeepEqual(got, watch.BabysitRecovery{}) {
				t.Errorf("read returned %+v with its error, want the zero summary", got)
			}
			if strings.Contains(err.Error(), home) || strings.Contains(err.Error(), recoveryFixtureFile) {
				t.Errorf("error %q names the path", err)
			}
		})
	}
}

// A symlink at the file's name is refused, whatever it points at: the daemon's own
// writer never leaves one, and following it would read whatever the link names.
func TestBabysitRecoveryFile_ASymlinkedFileIsRefused(t *testing.T) {
	home, dir := recoveryFileHome(t)
	target := filepath.Join(home, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"schema":1,"summary":`+recoveryEmptyObject+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, recoveryFixtureFile)); err != nil {
		t.Fatal(err)
	}

	got, _, err := ReadBabysitRecoveryFile(dir)

	if err == nil {
		t.Fatalf("read through a symlink returned %+v and no error", got)
	}
	if !reflect.DeepEqual(got, watch.BabysitRecovery{}) {
		t.Errorf("read returned %+v with its error, want the zero summary", got)
	}
	if strings.Contains(err.Error(), home) {
		t.Errorf("error %q names the path", err)
	}
}

// An unresolved directory ("") is an error, not an absent file: status must say
// "unreadable" there, not "missing".
func TestBabysitRecoveryFile_AnUnresolvedDirectoryIsAnError(t *testing.T) {
	got, exists, err := ReadBabysitRecoveryFile("")
	if err == nil || exists || !reflect.DeepEqual(got, watch.BabysitRecovery{}) {
		t.Errorf("read of no directory = (%+v, %v, %v), want an error and nothing else", got, exists, err)
	}
}
