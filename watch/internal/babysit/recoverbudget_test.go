package babysit

// #1848: the recovery attempt store. Each test drives the real store over a
// temporary babysit state directory (armEnv) and reads back what is on disk; the
// one cross-process check re-executes the test binary as a fresh process.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// budgetHelperEnv gates TestRecoveryBudgetHelperProcess and carries the state
// directory the fresh process reads.
const budgetHelperEnv = "CENCI_RECOVERY_BUDGET_HELPER_DIR"

var budgetNext = time.Date(2026, 12, 16, 12, 30, 0, 0, time.UTC)

// validBudgetFile is a well-formed attempt file for o/r PR 42 with one attempt.
const validBudgetFile = `{"schema":1,"repo":"o/r","pr":42,"attempts":1,"nextRetryAt":"2026-12-16T12:30:00Z"}`

// budgetFile is the attempt file of repo and pr under the state directory dir.
func budgetFile(dir, repo, pr string) string {
	return filepath.Join(dir, "supervision-recovery", statePath("", repo, pr))
}

// budgetRec is a supervision record of o/r PR n in state, owned by owner.
func budgetRec(state string, owner procID, repo string, n int) supervisionRecord {
	return supervisionRecord{
		Schema: supervisionSchema, Repo: repo, PR: n, Generation: 1, State: state,
		Origin: originOf("", selfProc()), Requester: selfProc(), Owner: owner, UpdatedAt: time.Now().UTC(),
	}
}

func requireAttempts(t *testing.T, b *recoveryBudgetStore, repo, pr string, want int) recoveryAttempts {
	t.Helper()
	got, err := b.read(repo, pr)
	if err != nil || got.Attempts != want {
		t.Fatalf("read %s#%s = %+v, %v; want %d attempts", repo, pr, got, err, want)
	}
	return got
}

// TestRecoveryBudgetHelperProcess is not a test of its own: it is the fresh process
// TestRecoveryBudgetPersistsForAFreshProcess starts. With no state directory in its
// environment it does nothing; otherwise it opens its own store over that directory
// and prints what it reads for o/r PR 42.
func TestRecoveryBudgetHelperProcess(t *testing.T) {
	dir := os.Getenv(budgetHelperEnv)
	if dir == "" {
		return
	}
	got, err := openRecoveryBudget(dir).read("o/r", "42")
	if err != nil {
		t.Fatalf("helper read: %v", err)
	}
	fmt.Printf("attempts=%d next=%s\n", got.Attempts, got.NextRetryAt.UTC().Format(time.RFC3339))
}

// P3: the attempt count and next-retry time of each (repo, PR) persist in a
// 0600 file under a 0700 supervision-recovery directory, a fresh process reads them
// back, and a PR number shared by two repositories keeps two counts.
func TestRecoveryBudgetPersistsForAFreshProcess(t *testing.T) {
	e := newArmEnv(t)
	e.mkdir()
	b := openRecoveryBudget(e.dir)
	if got, err := b.read("o/r", "42"); err != nil || got != (recoveryAttempts{}) {
		t.Fatalf("read with no file = %+v, %v; want zero attempts and no error", got, err)
	}
	if err := b.record("o/r", "42", budgetNext.Add(-time.Minute)); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := b.record("o/r", "42", budgetNext); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := b.record("x/y", "42", budgetNext); err != nil {
		t.Fatalf("record other repo: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoveryBudgetHelperProcess$")
	cmd.Env = append(os.Environ(), budgetHelperEnv+"="+e.dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh process: %v\n%s", err, out)
	}
	if want := "attempts=2 next=" + budgetNext.Format(time.RFC3339) + "\n"; !strings.Contains(string(out), want) {
		t.Errorf("fresh process read %q, want it to contain %q", out, want)
	}
	requireAttempts(t, b, "x/y", "42", 1)

	path := budgetFile(e.dir, "o/r", "42")
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("attempt file = %v (%v), want mode 0600", info, err)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("attempt directory = %v (%v), want mode 0700", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if got, want := slices.Sorted(maps.Keys(keys)), []string{"attempts", "nextRetryAt", "pr", "repo", "schema"}; !slices.Equal(got, want) || string(keys["schema"]) != "1" {
		t.Errorf("attempt file keys = %v schema %s, want exactly %v and schema 1", got, keys["schema"], want)
	}
}

// P3: the count returns to 0 (and the next-retry time clears) once the supervision
// record is confirmed with a live owner; any other record, or another key's, leaves
// it alone, and settling an absent or already-zero file writes nothing.
func TestRecoveryBudgetSettle(t *testing.T) {
	live := selfProc()
	gone := procID{PID: probeFakePID, Start: "5"}
	cases := []struct {
		name string
		rec  supervisionRecord
		want int
	}{
		{"confirmed with a live owner", budgetRec(supConfirmed, live, "o/r", 42), 0},
		{"confirmed, owner gone", budgetRec(supConfirmed, gone, "o/r", 42), 2},
		{"requested", budgetRec(supRequested, procID{}, "o/r", 42), 2},
		{"pending", budgetRec(supPending, procID{}, "o/r", 42), 2},
		{"another repository's record", budgetRec(supConfirmed, live, "x/y", 42), 2},
		{"another PR's record", budgetRec(supConfirmed, live, "o/r", 43), 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			stubSupervisionProbe(t).set(gone.PID, probeAnswer{})
			b := openRecoveryBudget(e.dir)
			for range 2 {
				if err := b.record("o/r", "42", budgetNext); err != nil {
					t.Fatal(err)
				}
			}

			if err := b.settle("o/r", "42", tc.rec); err != nil {
				t.Fatalf("settle: %v", err)
			}
			got := requireAttempts(t, b, "o/r", "42", tc.want)
			if tc.want == 0 && !got.NextRetryAt.IsZero() {
				t.Errorf("next retry = %v after the reset, want it cleared", got.NextRetryAt)
			}
		})
	}

	t.Run("an absent file stays absent", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		if err := openRecoveryBudget(e.dir).settle("o/r", "42", budgetRec(supConfirmed, live, "o/r", 42)); err != nil {
			t.Fatalf("settle: %v", err)
		}
		if _, err := os.Stat(budgetFile(e.dir, "o/r", "42")); !os.IsNotExist(err) {
			t.Errorf("settle created the attempt file (stat err %v)", err)
		}
	})

	t.Run("an already-zero file is not rewritten", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		b := openRecoveryBudget(e.dir)
		rec := budgetRec(supConfirmed, live, "o/r", 42)
		if err := b.record("o/r", "42", budgetNext); err != nil {
			t.Fatal(err)
		}
		if err := b.settle("o/r", "42", rec); err != nil {
			t.Fatal(err)
		}
		before := readFileBytes(t, budgetFile(e.dir, "o/r", "42"))
		if err := b.settle("o/r", "42", rec); err != nil {
			t.Fatalf("second settle: %v", err)
		}
		if after := readFileBytes(t, budgetFile(e.dir, "o/r", "42")); !bytes.Equal(after, before) {
			t.Errorf("attempt file = %q, want it byte-identical to %q", after, before)
		}
	})
}

// #1934: refund gives back one attempt a start never used. It keeps the next-retry
// time (the retry stays spaced), never goes below 0, touches only its own key and
// creates nothing for a PR that has no file.
func TestRecoveryBudgetRefund(t *testing.T) {
	t.Run("gives one attempt back and keeps the retry time", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		b := openRecoveryBudget(e.dir)
		for range 2 {
			if err := b.record("o/r", "42", budgetNext); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.record("x/y", "42", budgetNext); err != nil {
			t.Fatal(err)
		}

		if err := b.refund("o/r", "42"); err != nil {
			t.Fatalf("refund: %v", err)
		}

		got := requireAttempts(t, b, "o/r", "42", 1)
		if !got.NextRetryAt.Equal(budgetNext) {
			t.Errorf("next retry = %v, want %v kept", got.NextRetryAt, budgetNext)
		}
		requireAttempts(t, b, "x/y", "42", 1)
	})

	t.Run("never goes below 0", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		b := openRecoveryBudget(e.dir)
		if err := b.record("o/r", "42", budgetNext); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := b.refund("o/r", "42"); err != nil {
				t.Fatalf("refund: %v", err)
			}
		}
		requireAttempts(t, b, "o/r", "42", 0)
	})

	t.Run("an absent file stays absent", func(t *testing.T) {
		e := newArmEnv(t)
		e.mkdir()
		if err := openRecoveryBudget(e.dir).refund("o/r", "42"); err != nil {
			t.Fatalf("refund: %v", err)
		}
		if _, err := os.Stat(budgetFile(e.dir, "o/r", "42")); !os.IsNotExist(err) {
			t.Errorf("refund created the attempt file (stat err %v)", err)
		}
	})
}

// P22: an unreadable or untrusted attempt file blocks that PR with the fixed
// `recovery budget unreadable` on every method, is never reset or rewritten (bytes
// and mode unchanged), and does not affect another PR in the same directory.
func TestRecoveryBudgetRefusesAnUntrustedFileForThatPRAlone(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		mode       os.FileMode // 0 keeps 0600
		symlink    bool
		foreignUID bool
	}{
		{name: "owned by another uid", content: validBudgetFile, foreignUID: true},
		{name: "group-writable", content: validBudgetFile, mode: 0o620},
		{name: "other-writable", content: validBudgetFile, mode: 0o602},
		{name: "a symlink", content: validBudgetFile, symlink: true},
		{name: "not JSON", content: "{not json"},
		{name: "an unknown key", content: strings.Replace(validBudgetFile, `"attempts":1`, `"attempts":1,"extra":true`, 1)},
		{name: "an unknown schema", content: strings.Replace(validBudgetFile, `"schema":1`, `"schema":2`, 1)},
		{name: "filed under another key", content: strings.Replace(validBudgetFile, `"pr":42`, `"pr":43`, 1)},
		{name: "oversized", content: validBudgetFile + strings.Repeat(" ", 5000)},
		{name: "a null count", content: strings.Replace(validBudgetFile, `"attempts":1`, `"attempts":null`, 1)},
		{name: "a negative count", content: strings.Replace(validBudgetFile, `"attempts":1`, `"attempts":-1`, 1)},
		{name: "an unbounded count", content: strings.Replace(validBudgetFile, `"attempts":1`, `"attempts":1000000000`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newArmEnv(t)
			e.mkdir()
			path := budgetFile(e.dir, "o/r", "42")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.symlink {
				target := filepath.Join(e.dir, "elsewhere.json")
				if err := os.WriteFile(target, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.mode != 0 {
					if err := os.Chmod(path, tc.mode); err != nil {
						t.Fatal(err)
					}
				}
			}
			snapshot := func() string {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				link, _ := os.Readlink(path)
				return fmt.Sprintf("%v|%q|%q", info.Mode(), readFileBytes(t, path), link)
			}
			before := snapshot()
			if tc.foreignUID {
				original := supervisionUID
				supervisionUID = func() int { return os.Getuid() + 1 }
				t.Cleanup(func() { supervisionUID = original })
			}

			b := openRecoveryBudget(e.dir)
			calls := []struct {
				method string
				call   func() error
			}{
				{"read", func() error { _, err := b.read("o/r", "42"); return err }},
				{"record", func() error { return b.record("o/r", "42", budgetNext) }},
				{"settle", func() error { return b.settle("o/r", "42", budgetRec(supConfirmed, selfProc(), "o/r", 42)) }},
				{"refund", func() error { return b.refund("o/r", "42") }},
			}
			for _, c := range calls {
				if err := c.call(); !errors.Is(err, errRecoveryBudgetUnreadable) || err.Error() != "recovery budget unreadable" {
					t.Errorf("%s = %v, want exactly the sentinel `recovery budget unreadable`", c.method, err)
				}
			}
			if after := snapshot(); after != before {
				t.Errorf("attempt file = %s, want it untouched (was %s)", after, before)
			}

			if tc.foreignUID {
				supervisionUID = os.Getuid
			}
			if err := b.record("o/r", "43", budgetNext); err != nil {
				t.Fatalf("record of another PR in the same directory: %v", err)
			}
			requireAttempts(t, b, "o/r", "43", 1)
		})
	}
}

// Backward compatibility: the supervision-recovery directory is a subdirectory of
// the babysit state directory, so the readers an older binary also runs over it
// (List, LiveSupervisors, BlocksCloseStrict, TargetHolds) give the same answers, with
// no error and nothing unreadable, once it holds budget files.
func TestRecoveryBudgetDirectoryIsInvisibleToTheStateDirectoryReaders(t *testing.T) {
	stubLivePID(t)
	stubProcessOwned(t, true)
	stubProcessGone(t, false)
	dir := t.TempDir()
	writeLiveState(t, dir, listFixture("o/r", "790", func(s *State) {
		s.RepoRoot, s.ClosingIssues, s.CIStatus = "/repo/root", []int{782}, "failing"
	}))
	readers := func() string {
		rows, unreadable, err := List(dir)
		live, lerr := LiveSupervisors(dir)
		blocked, reason, berr := BlocksCloseStrict("782", "/repo/root", dir)
		holds, hunreadable, herr := TargetHolds(dir)
		if err != nil || lerr != nil || berr != nil || herr != nil || len(unreadable) != 0 || len(hunreadable) != 0 || !blocked {
			t.Fatalf("readers = %v %v %v %v unreadable %v %v blocked %v, want no error and the state read", err, lerr, berr, herr, unreadable, hunreadable, blocked)
		}
		return fmt.Sprintf("%+v|%+v|%v %q|%+v", rows, live, blocked, reason, holds)
	}
	without := readers()

	b := openRecoveryBudget(dir)
	for _, pr := range []string{"790", "791"} {
		if err := b.record("o/r", pr, budgetNext); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, recoveryBudgetDirName, "stray.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if with := readers(); with != without {
		t.Errorf("readers with a populated %s = %s, want the same as without it: %s", recoveryBudgetDirName, with, without)
	}
}

// P22 assumption: a store directory anyone else can write blocks every PR, because
// no file in it can be trusted.
func TestRecoveryBudgetUntrustedDirectoryBlocksEveryPR(t *testing.T) {
	e := newArmEnv(t)
	e.mkdir()
	b := openRecoveryBudget(e.dir)
	if err := b.record("o/r", "42", budgetNext); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(budgetFile(e.dir, "o/r", "42")), 0o770); err != nil {
		t.Fatal(err)
	}
	for _, pr := range []string{"42", "43"} {
		if _, err := b.read("o/r", pr); !errors.Is(err, errRecoveryBudgetUnreadable) {
			t.Errorf("read of PR %s under a group-writable directory = %v, want errRecoveryBudgetUnreadable", pr, err)
		}
		if err := b.record("o/r", pr, budgetNext); !errors.Is(err, errRecoveryBudgetUnreadable) {
			t.Errorf("record of PR %s under a group-writable directory = %v, want errRecoveryBudgetUnreadable", pr, err)
		}
	}
}
