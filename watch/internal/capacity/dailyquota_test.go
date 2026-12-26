package capacity

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const quotaFile = "daily-quota.json"

var (
	day1Evening = time.Date(2026, 11, 19, 23, 59, 0, 0, time.Local)
	day2Start   = time.Date(2026, 11, 20, 0, 0, 0, 0, time.Local)
	day1Noon    = time.Date(2026, 11, 19, 12, 0, 0, 0, time.Local)
)

func seedQuota(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, quotaFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readQuotaBytes(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, quotaFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustRecord(t *testing.T, q *DailyQuota, now time.Time, times int) {
	t.Helper()
	for i := 0; i < times; i++ {
		if err := q.Record(now); err != nil {
			t.Fatalf("Record #%d: %v", i+1, err)
		}
	}
}

func mustUsed(t *testing.T, q *DailyQuota, now time.Time) int {
	t.Helper()
	n, err := q.Used(now)
	if err != nil {
		t.Fatalf("Used: %v", err)
	}
	return n
}

func mustPeek(t *testing.T, q *DailyQuota, now time.Time) int {
	t.Helper()
	n, err := q.Peek(now)
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	return n
}

func TestDailyQuotaAbsentStoreReadsZeroAndCreatesNothing(t *testing.T) {
	root, parent, dir := storeDirs(t)
	q := NewDailyQuota(dir)

	if n := mustUsed(t, q, day1Noon); n != 0 {
		t.Errorf("Used = %d, want 0", n)
	}
	if n := mustPeek(t, q, day1Noon); n != 0 {
		t.Errorf("Peek = %d, want 0", n)
	}
	if names := listDir(t, root); len(names) != 0 {
		t.Errorf("reads created %v under the state root (parent %s)", names, filepath.Base(parent))
	}
}

func TestDailyQuotaExistingDirWithoutFileReadsZeroAndCreatesNothing(t *testing.T) {
	dir := trustedDir(t)
	q := NewDailyQuota(dir)

	if n := mustUsed(t, q, day1Noon); n != 0 {
		t.Errorf("Used = %d, want 0", n)
	}
	if n := mustPeek(t, q, day1Noon); n != 0 {
		t.Errorf("Peek = %d, want 0", n)
	}
	if names := listDir(t, dir); len(names) != 0 {
		t.Errorf("reads created %v in the store", names)
	}
}

func TestDailyQuotaRecordCountsLaunches(t *testing.T) {
	_, _, dir := storeDirs(t)
	q := NewDailyQuota(dir)

	mustRecord(t, q, day1Noon, 3)

	if n := mustUsed(t, q, day1Noon); n != 3 {
		t.Errorf("Used = %d, want 3", n)
	}
	if n := mustPeek(t, q, day1Noon); n != 3 {
		t.Errorf("Peek = %d, want 3", n)
	}
	want := `{"schema":1,"date":"2026-11-19","used":3}`
	if got := strings.TrimSpace(readQuotaBytes(t, dir)); got != want {
		t.Errorf("persisted file = %s, want %s", got, want)
	}
}

func TestDailyQuotaPersistsAcrossHandles(t *testing.T) {
	_, _, dir := storeDirs(t)
	mustRecord(t, NewDailyQuota(dir), day1Noon, 2)

	restarted := NewDailyQuota(dir)
	if n := mustUsed(t, restarted, day1Noon); n != 2 {
		t.Fatalf("Used after restart = %d, want 2", n)
	}
	mustRecord(t, restarted, day1Noon, 1)
	if n := mustPeek(t, NewDailyQuota(dir), day1Noon); n != 3 {
		t.Fatalf("Peek after restart and one more launch = %d, want 3", n)
	}
}

func TestDailyQuotaRollsOverAtLocalMidnight(t *testing.T) {
	_, _, dir := storeDirs(t)
	q := NewDailyQuota(dir)
	mustRecord(t, q, day1Evening, 2)

	if n := mustUsed(t, q, day1Evening); n != 2 {
		t.Errorf("Used at 23:59 = %d, want 2", n)
	}
	if n := mustUsed(t, q, day2Start); n != 0 {
		t.Errorf("Used at 00:00 next day = %d, want 0", n)
	}
	if n := mustPeek(t, q, day2Start); n != 0 {
		t.Errorf("Peek at 00:00 next day = %d, want 0", n)
	}

	mustRecord(t, q, day2Start, 1)
	if n := mustUsed(t, q, day2Start); n != 1 {
		t.Errorf("Used after first launch of the new day = %d, want 1", n)
	}
	if n := mustUsed(t, q, day1Evening); n != 0 {
		t.Errorf("Used for the earlier day after rollover = %d, want 0 (stored date is no longer that day)", n)
	}
}

func TestDailyQuotaUsesTheLocalCalendarDay(t *testing.T) {
	_, _, dir := storeDirs(t)
	q := NewDailyQuota(dir)
	// Two instants that are the same local day, expressed in different zones.
	morning := time.Date(2026, 11, 19, 0, 30, 0, 0, time.Local)
	night := time.Date(2026, 11, 19, 23, 30, 0, 0, time.Local).UTC()
	mustRecord(t, q, morning.UTC(), 1)

	if n := mustUsed(t, q, night); n != 1 {
		t.Fatalf("Used = %d, want 1 (same local day)", n)
	}
}

func TestDailyQuotaStoredDateOtherThanTodayReadsZero(t *testing.T) {
	for name, date := range map[string]string{
		"earlier date": "2026-11-18",
		"future date":  "2027-01-01",
	} {
		t.Run(name, func(t *testing.T) {
			dir := trustedDir(t)
			seedQuota(t, dir, `{"schema":1,"date":"`+date+`","used":7}`)
			q := NewDailyQuota(dir)

			if n := mustUsed(t, q, day1Noon); n != 0 {
				t.Errorf("Used = %d, want 0", n)
			}
			if n := mustPeek(t, q, day1Noon); n != 0 {
				t.Errorf("Peek = %d, want 0", n)
			}
			mustRecord(t, q, day1Noon, 1)
			if n := mustUsed(t, q, day1Noon); n != 1 {
				t.Errorf("Used after Record = %d, want 1 (the stale count is not carried)", n)
			}
		})
	}
}

func TestDailyQuotaConcurrentHandlesLoseNoLaunch(t *testing.T) {
	_, _, dir := storeDirs(t)
	handles := []*DailyQuota{NewDailyQuota(dir), NewDailyQuota(dir)}

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for _, h := range handles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if err := h.Record(day1Noon); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("Record: %v", err)
	}

	if n := mustPeek(t, NewDailyQuota(dir), day1Noon); n != 20 {
		t.Fatalf("persisted used = %d, want 20", n)
	}
}

func TestDailyQuotaBrokenStateIsAnErrorAndNeverRewritten(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    error
	}{
		{"not json", "garbage", ErrCorrupt},
		{"empty file", "", ErrCorrupt},
		{"unknown field", `{"schema":1,"date":"2026-11-19","used":1,"extra":true}`, ErrCorrupt},
		{"trailing data", `{"schema":1,"date":"2026-11-19","used":1}{"schema":1}`, ErrCorrupt},
		{"missing schema", `{"date":"2026-11-19","used":1}`, ErrCorrupt},
		{"schema of the wrong type", `{"schema":"1","date":"2026-11-19","used":1}`, ErrCorrupt},
		{"malformed date", `{"schema":1,"date":"19/11/2026","used":1}`, ErrCorrupt},
		{"negative used", `{"schema":1,"date":"2026-11-19","used":-1}`, ErrCorrupt},
		{"fractional used", `{"schema":1,"date":"2026-11-19","used":1.5}`, ErrCorrupt},
		{"truncated", `{"schema":1,"date":"2026-11-1`, ErrCorrupt},
		{"null used", `{"schema":1,"date":"2026-11-19","used":null}`, ErrCorrupt},
		{"null date", `{"schema":1,"date":null,"used":1}`, ErrCorrupt},
		{"null schema", `{"schema":null,"date":"2026-11-19","used":1}`, ErrCorrupt},
		{"newer schema", `{"schema":2,"date":"2026-11-19","used":1}`, ErrUnknownSchema},
		{"newer schema with other fields", `{"schema":2,"day":"2026-11-19","count":1}`, ErrUnknownSchema},
		{"schema zero", `{"schema":0,"date":"2026-11-19","used":1}`, ErrUnknownSchema},
		{"oversized", `{"schema":1,"date":"2026-11-19","used":1,"pad":"` + strings.Repeat("x", 4096) + `"}`, ErrNotRegular},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := trustedDir(t)
			seedQuota(t, dir, tc.content)
			q := NewDailyQuota(dir)

			if _, err := q.Used(day1Noon); !errors.Is(err, tc.want) {
				t.Errorf("Used err = %v, want %v", err, tc.want)
			}
			if _, err := q.Peek(day1Noon); !errors.Is(err, tc.want) {
				t.Errorf("Peek err = %v, want %v", err, tc.want)
			}
			if err := q.Record(day1Noon); !errors.Is(err, tc.want) {
				t.Errorf("Record err = %v, want %v", err, tc.want)
			}
			if got := readQuotaBytes(t, dir); got != tc.content {
				t.Errorf("file was rewritten: %q, want %q", got, tc.content)
			}
		})
	}
}

func TestDailyQuotaBrokenStateOnAnotherDayIsStillAnError(t *testing.T) {
	// A corrupt file is never auto-reset, even when a new day would otherwise
	// start from zero.
	dir := trustedDir(t)
	seedQuota(t, dir, "garbage")
	q := NewDailyQuota(dir)
	if err := q.Record(day2Start); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Record err = %v, want ErrCorrupt", err)
	}
	if got := readQuotaBytes(t, dir); got != "garbage" {
		t.Fatalf("file was rewritten: %q", got)
	}
}

func TestDailyQuotaSymlinkedDirectoryIsUnreadableAndNothingIsWrittenThrough(t *testing.T) {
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
	q := NewDailyQuota(dir)

	if _, err := q.Used(day1Noon); !errors.Is(err, ErrUntrusted) {
		t.Errorf("Used err = %v, want ErrUntrusted", err)
	}
	if _, err := q.Peek(day1Noon); !errors.Is(err, ErrUntrusted) {
		t.Errorf("Peek err = %v, want ErrUntrusted", err)
	}
	if err := q.Record(day1Noon); !errors.Is(err, ErrUntrusted) {
		t.Errorf("Record err = %v, want ErrUntrusted", err)
	}
	if names := listDir(t, target); len(names) != 0 {
		t.Errorf("files written through the symlinked directory: %v", names)
	}
}

func TestDailyQuotaSymlinkedFileIsUnreadableAndNothingIsWrittenThrough(t *testing.T) {
	dir := trustedDir(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	const original = `{"schema":1,"date":"2026-11-19","used":1}`
	if err := os.WriteFile(outside, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, quotaFile)); err != nil {
		t.Fatal(err)
	}
	q := NewDailyQuota(dir)

	if _, err := q.Used(day1Noon); !errors.Is(err, ErrNotRegular) {
		t.Errorf("Used err = %v, want ErrNotRegular", err)
	}
	if _, err := q.Peek(day1Noon); !errors.Is(err, ErrNotRegular) {
		t.Errorf("Peek err = %v, want ErrNotRegular", err)
	}
	if err := q.Record(day1Noon); !errors.Is(err, ErrNotRegular) {
		t.Errorf("Record err = %v, want ErrNotRegular", err)
	}
	if got, _ := os.ReadFile(outside); string(got) != original {
		t.Errorf("symlink target changed to %q", got)
	}
	if info, err := os.Lstat(filepath.Join(dir, quotaFile)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced: %v, %v", info, err)
	}
}

func TestDailyQuotaUnresolvedDirectoryIsAnError(t *testing.T) {
	q := NewDailyQuota("")
	if _, err := q.Used(day1Noon); !errors.Is(err, ErrUnresolved) {
		t.Errorf("Used err = %v, want ErrUnresolved", err)
	}
	if _, err := q.Peek(day1Noon); !errors.Is(err, ErrUnresolved) {
		t.Errorf("Peek err = %v, want ErrUnresolved", err)
	}
	if err := q.Record(day1Noon); !errors.Is(err, ErrUnresolved) {
		t.Errorf("Record err = %v, want ErrUnresolved", err)
	}
}

func TestDailyQuotaPeekTakesNoLock(t *testing.T) {
	dir := trustedDir(t)
	q := NewDailyQuota(dir)
	mustRecord(t, q, day1Noon, 2)
	q.store.lockTimeout = 100 * time.Millisecond

	var peeked int
	var peekErr error
	err := NewStore(dir).WithLock(func() error {
		peeked, peekErr = q.Peek(day1Noon)
		return nil
	})
	if err != nil {
		t.Fatalf("WithLock: %v", err)
	}
	if peekErr != nil || peeked != 2 {
		t.Fatalf("Peek under a held lock = %d, %v; want 2, nil", peeked, peekErr)
	}
}

func TestDailyQuotaUsedAndRecordWaitForTheLock(t *testing.T) {
	dir := trustedDir(t)
	q := NewDailyQuota(dir)
	mustRecord(t, q, day1Noon, 1)
	q.store.lockTimeout = 100 * time.Millisecond

	var usedErr, recordErr error
	err := NewStore(dir).WithLock(func() error {
		_, usedErr = q.Used(day1Noon)
		recordErr = q.Record(day1Noon)
		return nil
	})
	if err != nil {
		t.Fatalf("WithLock: %v", err)
	}
	if !errors.Is(usedErr, ErrLockUnavailable) {
		t.Errorf("Used under a held lock err = %v, want ErrLockUnavailable", usedErr)
	}
	if !errors.Is(recordErr, ErrLockUnavailable) {
		t.Errorf("Record under a held lock err = %v, want ErrLockUnavailable", recordErr)
	}
	if n := mustPeek(t, q, day1Noon); n != 1 {
		t.Errorf("count after the refused Record = %d, want 1", n)
	}
}

// Every unreadable-state error becomes part of a skip or log line, so none may
// carry a path or the words the lazyboards contract matches on.
func TestDailyQuotaErrorMessagesArePathFreeAndContractSafe(t *testing.T) {
	_, parent, symlinked := storeDirs(t)
	target := filepath.Join(t.TempDir(), "elsewhere")
	for _, p := range []string{parent, target} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, symlinked); err != nil {
		t.Fatal(err)
	}

	corrupt := trustedDir(t)
	seedQuota(t, corrupt, "garbage")
	newer := trustedDir(t)
	seedQuota(t, newer, `{"schema":2}`)
	oversized := trustedDir(t)
	seedQuota(t, oversized, strings.Repeat("x", 5000))
	locked := trustedDir(t)
	lockedQuota := NewDailyQuota(locked)
	lockedQuota.store.lockTimeout = 50 * time.Millisecond

	var lockErr error
	if err := NewStore(locked).WithLock(func() error {
		lockErr = lockedQuota.Record(day1Noon)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	errs := map[string]struct {
		err  error
		dirs []string
	}{
		"unresolved":     {func() error { _, e := NewDailyQuota("").Used(day1Noon); return e }(), nil},
		"untrusted":      {func() error { _, e := NewDailyQuota(symlinked).Used(day1Noon); return e }(), []string{symlinked, target}},
		"corrupt":        {func() error { _, e := NewDailyQuota(corrupt).Used(day1Noon); return e }(), []string{corrupt}},
		"unknown schema": {func() error { _, e := NewDailyQuota(newer).Used(day1Noon); return e }(), []string{newer}},
		"not regular":    {func() error { _, e := NewDailyQuota(oversized).Used(day1Noon); return e }(), []string{oversized}},
		"lock":           {lockErr, []string{locked}},
	}
	for name, tc := range errs {
		t.Run(name, func(t *testing.T) {
			if tc.err == nil {
				t.Fatal("expected an error")
			}
			msg := tc.err.Error()
			for _, banned := range []string{" dispatch ", " skip:"} {
				if strings.Contains(msg, banned) {
					t.Errorf("message %q contains %q", msg, banned)
				}
			}
			for _, leak := range append([]string{os.TempDir(), quotaFile}, tc.dirs...) {
				if strings.Contains(msg, leak) {
					t.Errorf("message %q carries a path (%s)", msg, leak)
				}
			}
		})
	}

	// Each failure class reads differently, so a log line says which one it was.
	seen := map[string]string{}
	for name, tc := range errs {
		if prev, dup := seen[tc.err.Error()]; dup {
			t.Errorf("%q and %q share the message %q", name, prev, tc.err.Error())
		}
		seen[tc.err.Error()] = name
	}
}

// -- import into the capacity ledger (#2051) ----------------------------------

// todayQuotaFile is a daily-quota.json that counts used launches on the env's
// today.
func (e *testEnv) todayQuotaFile(used int) string {
	return fmt.Sprintf(`{"schema":1,"date":%q,"used":%d}`, day(e.clock()), used)
}

// The file changes after the first charging admission, so a second import would
// show in the count.
func TestFirstChargingAdmissionImportsTodaysCountOnce(t *testing.T) {
	e := newEnv(t)
	seedQuota(t, e.dir, e.todayQuotaFile(4))
	e.mustAdmit(e.req(KindImplement, "o/a", 1)) // asks for no unit
	if q := e.snapshot().Quota; q.Imported {
		t.Fatalf("quota = %+v, want no import before a unit is asked for", q)
	}

	e.mustAdmit(e.charged(KindImplement, "o/a", 2))
	e.wantCounts(2, 5)
	seedQuota(t, e.dir, e.todayQuotaFile(40))
	e.mustAdmit(e.charged(KindImplement, "o/a", 3))
	e.wantCounts(3, 6)
}

func TestImportOfAnAbsentOrOtherDayQuotaFileIsZero(t *testing.T) {
	for name, content := range map[string]string{
		"absent":    "",
		"other day": `{"schema":1,"date":"2020-01-01","used":7}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			if content != "" {
				seedQuota(t, e.dir, content)
			}
			e.mustAdmit(e.charged(KindImplement, "o/a", 1))
			e.wantCounts(1, 1)
			if !e.snapshot().Quota.Imported {
				t.Error("quota not marked as imported")
			}
		})
	}
}

func TestBadQuotaFileAtImportRefusesTheAdmission(t *testing.T) {
	cases := []struct {
		name, content string
		mode          os.FileMode
		want          error
	}{
		{"corrupt", "garbage", 0o600, ErrCorrupt},
		{"unknown schema", `{"schema":2}`, 0o600, ErrUnknownSchema},
		{"group writable", `{"schema":1,"date":"2026-11-20","used":1}`, 0o620, ErrUntrusted},
		{"world writable", `{"schema":1,"date":"2026-11-20","used":1}`, 0o602, ErrUntrusted},
		{"over the size cap", strings.Repeat("x", 5000), 0o600, ErrNotRegular},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			seedQuota(t, e.dir, tc.content)
			if err := os.Chmod(filepath.Join(e.dir, quotaFile), tc.mode); err != nil {
				t.Fatal(err)
			}
			d, err := e.ledger.Admit(e.charged(KindImplement, "o/a", 1))
			if !errors.Is(err, tc.want) || d.Admitted {
				t.Fatalf("Admit = %+v, %v; want %v", d, err, tc.want)
			}
			assertPathFree(t, err, e.dir)
			if !strings.HasPrefix(err.Error(), "daily quota: ") {
				t.Errorf("error = %q, want it to name the daily quota", err)
			}
			if got := readQuotaBytes(t, e.dir); got != tc.content {
				t.Errorf("quota file rewritten: %q", got)
			}
			if _, err := os.Stat(filepath.Join(e.dir, ledgerFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("ledger written by a refused admission: %v", err)
			}
		})
	}
}

func TestDailyQuotaRefusesOnceTheLedgerHasImportedIt(t *testing.T) {
	ops := map[string]func(*DailyQuota, time.Time) error{
		"Used":    func(q *DailyQuota, now time.Time) error { _, err := q.Used(now); return err },
		"Peek":    func(q *DailyQuota, now time.Time) error { _, err := q.Peek(now); return err },
		"Record":  func(q *DailyQuota, now time.Time) error { return q.Record(now) },
		"RecordN": func(q *DailyQuota, now time.Time) error { return q.RecordN(now, 3) },
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			content := e.todayQuotaFile(2)
			seedQuota(t, e.dir, content)
			q := NewDailyQuota(e.dir)
			if err := op(q, e.clock()); err != nil {
				t.Fatalf("before the import: %v", err)
			}
			seedQuota(t, e.dir, content)
			e.mustAdmit(e.charged(KindImplement, "o/a", 1))

			err := op(q, e.clock())
			if !errors.Is(err, ErrQuotaImported) {
				t.Fatalf("err = %v, want ErrQuotaImported", err)
			}
			assertPathFree(t, err, e.dir)
			if got := readQuotaBytes(t, e.dir); got != content {
				t.Errorf("quota file = %q, want %q", got, content)
			}
		})
	}
}

// Admission already refuses an unreadable ledger and reports its own reason, so
// the old counter keeps its own result.
func TestUnreadableLedgerLeavesTheDailyQuotaResultUnchanged(t *testing.T) {
	for name, content := range map[string]string{"corrupt": "garbage", "newer schema": `{"schema":9}`} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			seedQuota(t, e.dir, e.todayQuotaFile(2))
			e.writeLedger(content)
			q := NewDailyQuota(e.dir)
			mustRecord(t, q, e.clock(), 1)
			if used, peeked := mustUsed(t, q, e.clock()), mustPeek(t, q, e.clock()); used != 3 || peeked != 3 {
				t.Errorf("Used = %d, Peek = %d, want 3", used, peeked)
			}
		})
	}
}

// DailyUsed is the count the next charging Admit will use (#2052): the file's
// before the import and the ledger's after it, whatever the file says then. It
// writes nothing, not even the import.
func TestLedgerDailyUsedReadsTheCountAdmitWillUse(t *testing.T) {
	e := newEnv(t)
	used := func(now time.Time) int {
		t.Helper()
		got, err := e.ledger.DailyUsed(now)
		if err != nil {
			t.Fatalf("DailyUsed: %v", err)
		}
		return got
	}
	tomorrow := e.clock().Add(24 * time.Hour)
	if got := used(e.clock()); got != 0 {
		t.Errorf("an empty store: used = %d, want 0", got)
	}

	seedQuota(t, e.dir, e.todayQuotaFile(4))
	if before, other := used(e.clock()), used(tomorrow); before != 4 || other != 0 {
		t.Errorf("before the import: used = %d and %d on another day, want 4 and 0", before, other)
	}
	if _, err := os.Stat(filepath.Join(e.dir, ledgerFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("DailyUsed wrote the ledger: %v", err)
	}

	e.mustAdmit(e.charged(KindImplement, "o/a", 1))
	seedQuota(t, e.dir, e.todayQuotaFile(40))
	if after, other := used(e.clock()), used(tomorrow); after != 5 || other != 0 {
		t.Errorf("after the import: used = %d and %d on another day, want the ledger's 5 and 0", after, other)
	}
}

func TestLedgerDailyUsedUnreadableAndAbsentStore(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for name, file := range map[string]string{"daily-quota.json": quotaFile, "ledger.json": ledgerFile} {
		t.Run("corrupt "+name, func(t *testing.T) {
			dir := trustedDir(t)
			if err := os.WriteFile(filepath.Join(dir, file), []byte("garbage"), 0o600); err != nil {
				t.Fatal(err)
			}
			used, err := NewLedger(dir, Options{}).DailyUsed(now)
			if !errors.Is(err, ErrCorrupt) || used != 0 {
				t.Fatalf("DailyUsed = %d, %v; want 0, ErrCorrupt", used, err)
			}
			assertPathFree(t, err, dir)
		})
	}
	t.Run("an absent store stays absent", func(t *testing.T) {
		dir := filepath.Join(trustedDir(t), "capacity")
		used, err := NewLedger(dir, Options{}).DailyUsed(now)
		if err != nil || used != 0 {
			t.Fatalf("DailyUsed = %d, %v; want 0, nil", used, err)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("DailyUsed created the store: %v", err)
		}
	})
}

// -- RecordN (#1572): a batch of launches in one locked read-modify-write -------

func TestDailyQuotaRecordNAddsToTodaysCountInOneWrite(t *testing.T) {
	for _, n := range []int{1, 2, 7} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			dir := trustedDir(t)
			seedQuota(t, dir, `{"schema":1,"date":"2026-11-19","used":1}`)
			q := NewDailyQuota(dir)

			if err := q.RecordN(day1Noon, n); err != nil {
				t.Fatalf("RecordN: %v", err)
			}

			if got := mustUsed(t, q, day1Noon); got != 1+n {
				t.Errorf("Used = %d, want %d (1 stored + %d)", got, 1+n, n)
			}
			want := fmt.Sprintf(`{"schema":1,"date":"2026-11-19","used":%d}`, 1+n)
			if got := strings.TrimSpace(readQuotaBytes(t, dir)); got != want {
				t.Errorf("persisted file = %s, want %s", got, want)
			}
		})
	}
}

func TestDailyQuotaRecordNOnAnotherDateCountsFromZeroOnToday(t *testing.T) {
	for name, date := range map[string]string{
		"earlier date": "2026-11-18",
		"future date":  "2027-01-01",
	} {
		t.Run(name, func(t *testing.T) {
			dir := trustedDir(t)
			seedQuota(t, dir, `{"schema":1,"date":"`+date+`","used":7}`)
			q := NewDailyQuota(dir)

			if err := q.RecordN(day1Noon, 3); err != nil {
				t.Fatalf("RecordN: %v", err)
			}

			want := `{"schema":1,"date":"2026-11-19","used":3}`
			if got := strings.TrimSpace(readQuotaBytes(t, dir)); got != want {
				t.Errorf("persisted file = %s, want %s (the other day's count is not carried)", got, want)
			}
		})
	}
}

func TestDailyQuotaRecordNOnAnAbsentStoreCreatesItAndCounts(t *testing.T) {
	_, _, dir := storeDirs(t)
	q := NewDailyQuota(dir)

	if err := q.RecordN(day1Noon, 4); err != nil {
		t.Fatalf("RecordN: %v", err)
	}
	if got := mustUsed(t, q, day1Noon); got != 4 {
		t.Errorf("Used = %d, want 4", got)
	}
}

func TestDailyQuotaRecordNSaturatesAtTheStoredBound(t *testing.T) {
	cases := []struct {
		name string
		used int
		n    int
	}{
		{"one below the bound plus five", maxUsed - 1, 5},
		{"at the bound plus one", maxUsed, 1},
		{"a huge n cannot overflow the sum", 1, math.MaxInt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := trustedDir(t)
			seedQuota(t, dir, fmt.Sprintf(`{"schema":1,"date":"2026-11-19","used":%d}`, tc.used))
			q := NewDailyQuota(dir)

			if err := q.RecordN(day1Noon, tc.n); err != nil {
				t.Fatalf("RecordN: %v", err)
			}
			if got := mustUsed(t, q, day1Noon); got != maxUsed {
				t.Errorf("Used = %d, want the bound %d", got, maxUsed)
			}
		})
	}
}

// A batch of fewer than one launch is not an error and not a write: the store
// is not even created, so no file, no lock file and no directory appears.
func TestDailyQuotaRecordNBelowOneIsANoOpThatCreatesNothing(t *testing.T) {
	for _, n := range []int{0, -1} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			root, _, dir := storeDirs(t)
			q := NewDailyQuota(dir)

			if err := q.RecordN(day1Noon, n); err != nil {
				t.Fatalf("RecordN(%d) = %v, want nil", n, err)
			}
			if names := listDir(t, root); len(names) != 0 {
				t.Errorf("RecordN(%d) created %v under the state root", n, names)
			}
		})
	}
}

// RecordN reports the store's own typed error for each unreadable state and,
// like Record, never rewrites or writes through it.
func TestDailyQuotaRecordNOnBrokenStateIsTheTypedErrorAndNeverRewritten(t *testing.T) {
	t.Run("corrupt file", func(t *testing.T) {
		dir := trustedDir(t)
		seedQuota(t, dir, "garbage")

		if err := NewDailyQuota(dir).RecordN(day1Noon, 3); !errors.Is(err, ErrCorrupt) {
			t.Errorf("RecordN err = %v, want ErrCorrupt", err)
		}
		if got := readQuotaBytes(t, dir); got != "garbage" {
			t.Errorf("file was rewritten: %q", got)
		}
	})

	t.Run("unknown schema", func(t *testing.T) {
		dir := trustedDir(t)
		const content = `{"schema":2,"date":"2026-11-19","used":1}`
		seedQuota(t, dir, content)

		if err := NewDailyQuota(dir).RecordN(day1Noon, 3); !errors.Is(err, ErrUnknownSchema) {
			t.Errorf("RecordN err = %v, want ErrUnknownSchema", err)
		}
		if got := readQuotaBytes(t, dir); got != content {
			t.Errorf("file was rewritten: %q, want %q", got, content)
		}
	})

	t.Run("symlinked file", func(t *testing.T) {
		dir := trustedDir(t)
		outside := filepath.Join(t.TempDir(), "outside.json")
		const original = `{"schema":1,"date":"2026-11-19","used":1}`
		if err := os.WriteFile(outside, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, quotaFile)); err != nil {
			t.Fatal(err)
		}

		if err := NewDailyQuota(dir).RecordN(day1Noon, 3); !errors.Is(err, ErrNotRegular) {
			t.Errorf("RecordN err = %v, want ErrNotRegular", err)
		}
		if got, _ := os.ReadFile(outside); string(got) != original {
			t.Errorf("symlink target changed to %q", got)
		}
		if info, err := os.Lstat(filepath.Join(dir, quotaFile)); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the symlink was replaced: %v, %v", info, err)
		}
	})

	t.Run("symlinked directory", func(t *testing.T) {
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

		if err := NewDailyQuota(dir).RecordN(day1Noon, 3); !errors.Is(err, ErrUntrusted) {
			t.Errorf("RecordN err = %v, want ErrUntrusted", err)
		}
		if names := listDir(t, target); len(names) != 0 {
			t.Errorf("files written through the symlinked directory: %v", names)
		}
	})
}

func TestDailyQuotaRecordNWaitsForTheLock(t *testing.T) {
	dir := trustedDir(t)
	q := NewDailyQuota(dir)
	mustRecord(t, q, day1Noon, 1)
	q.store.lockTimeout = 100 * time.Millisecond

	var recordErr error
	if err := NewStore(dir).WithLock(func() error {
		recordErr = q.RecordN(day1Noon, 2)
		return nil
	}); err != nil {
		t.Fatalf("WithLock: %v", err)
	}
	if !errors.Is(recordErr, ErrLockUnavailable) {
		t.Errorf("RecordN under a held lock err = %v, want ErrLockUnavailable", recordErr)
	}
	if n := mustPeek(t, q, day1Noon); n != 1 {
		t.Errorf("count after the refused RecordN = %d, want 1", n)
	}
}
