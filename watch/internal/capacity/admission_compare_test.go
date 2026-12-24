// Comparison of three stores for dispatch's admission state (#2050). The same
// two-process races, failure scenarios and single-process writes pass run over
//
//	current      the shipped Ledger plus the DailyQuota file, in dispatch's order
//	file-atomic  one file holding entries, waits and quota, written once per change
//	sqlite       the same state as SQLite rows, changed in one immediate transaction
//
// file-atomic and sqlite share the admission rules (sharedStore), so only the
// transaction mechanism differs. Only chosenCandidate's results can fail the
// test; the other candidates' results are logged. Timings are logged, never
// asserted.
//
// Run it with TMPDIR on the filesystem to be measured (the stores live in
// t.TempDir(), which GOTMPDIR overrides when set):
//
//	go test -tags cenci_testhooks ./internal/capacity -run '^TestAdmissionCompare' -v -count=1
//
// The SQLite driver is a test-only dependency and is imported only here.
package capacity

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	candidateCurrent    = "current"
	candidateFileAtomic = "file-atomic"
	candidateSQLite     = "sqlite"
	// chosenCandidate is the one whose correctness results are asserted.
	chosenCandidate = candidateFileAtomic
)

var admissionCandidates = []string{candidateCurrent, candidateFileAtomic, candidateSQLite}

// The ways a quota charge is made to fail, and those each candidate runs.
const (
	faultWrite   = "the write fails"
	faultCorrupt = "unreadable quota"
	faultNull    = "null quota"
	faultRefused = "the write is refused"
)

var chargeFaults = map[string][]string{
	candidateCurrent:    {faultCorrupt},
	candidateFileAtomic: {faultWrite, faultCorrupt, faultNull},
	candidateSQLite:     {faultRefused},
}

var errInjectedWrite = errors.New("injected write failure")

const (
	compareRepo    = "owner/name"
	compareSocket  = "sock"
	compareRepoDir = "/repo"
	compareCap     = 3
	compareLimit   = 5
	raceRounds     = 20
	racers         = 2

	reasonCompareQuota = "daily quota reached"

	admissionHelperEnv = "CENCI_ADMISSION_HELPER"
	helperLinePrefix   = "@@ "
	helperTimeout      = 2 * time.Minute
	goListTimeout      = 2 * time.Minute
	processWaitDelay   = 5 * time.Second
)

// compareNow is the clock of every operation, so no run depends on the real
// date.
var compareNow = time.Date(2026, 6, 15, 12, 0, 0, 0, time.Local)

// writesDefinition is logged with the results, so the three write counts are
// read for what they are.
const writesDefinition = "one write = one crash-durable commit of admission state asked of the store: " +
	"current = one ledger.json or daily-quota.json replacement (temp file, fsync, rename); " +
	"file-atomic = one replacement of the single state file; " +
	"sqlite = one committed transaction that changed at least one row. " +
	"Reads and refusals that change nothing are 0. Not comparable by this number: bytes written, " +
	"fsyncs and syscalls inside a commit, SQLite checkpoints, lock files and first-time creation"

// ---- the adapters ----------------------------------------------------------

// launchRequest is one admission as every candidate receives it.
type launchRequest struct {
	Kind   Kind
	Ticket int
	// Limit is the daily quota; 0 is off.
	Limit int
	Now   time.Time
	// Launcher is the launching process; 0 means the calling process.
	Launcher int
}

func (r launchRequest) window() string { return strconv.Itoa(r.Ticket) + "-" + string(r.Kind) }

// charged reports whether the launch takes a daily quota unit: babysit repairs
// never do, and neither does anything while the quota is off.
func (r launchRequest) charged() bool { return r.Limit > 0 && !r.Kind.Repair() }

func (r launchRequest) ledgerRequest() Request {
	return Request{
		Kind: r.Kind, Repo: compareRepo, Ticket: r.Ticket, Socket: compareSocket, Window: r.window(),
		Dir: compareRepoDir, Launcher: r.Launcher, Limits: Limits{Machine: compareCap},
	}
}

func (r launchRequest) confirmation() Confirmation {
	return Confirmation{Socket: compareSocket, Window: r.window(), Dir: compareRepoDir}
}

// launched is the outcome of one admission, handed back to confirm.
type launched struct {
	Admitted bool
	Reason   string
	permit   Permit
	req      launchRequest
}

// admissionStore is one candidate.
type admissionStore interface {
	// admit decides whether the launch may spawn.
	admit(launchRequest) (launched, error)
	// confirm settles an admitted launch after its spawn succeeded.
	confirm(launched) error
	// recover releases what inv proves gone.
	recover(now time.Time, inv Inventory) error
	// counts reports the held slots and the units used on now's local day.
	counts(now time.Time) (slots, units int, err error)
	// setUnits seeds the units used on now's local day.
	setUnits(now time.Time, used int) error
	// breakCharge makes the next quota charge fail in the way fault names. The
	// failure must say want; verify reports an error when the store no longer
	// holds what it held when the charge was broken.
	breakCharge(fault string) (want string, verify func() error, err error)
	// writes counts the commits so far (see writesDefinition).
	writes() int
	close() error
}

func openAdmissionStore(candidate, dir string) (admissionStore, error) {
	var backend admissionBackend
	var err error
	switch candidate {
	case candidateCurrent:
		return openCurrentStore(dir), nil
	case candidateFileAtomic:
		backend = openFileBackend(dir)
	case candidateSQLite:
		backend, err = openSQLiteBackend(dir)
	default:
		return nil, fmt.Errorf("unknown candidate %q", candidate)
	}
	if err != nil {
		return nil, err
	}
	return &sharedStore{admissionBackend: backend, rules: NewLedger(dir, Options{})}, nil
}

// ---- candidate 1: the shipped ledger and quota file ------------------------

// currentStore drives the shipped types in dispatch's order: read the count,
// Admit, spawn, Confirm, Record. The order is deliberately not improved. It
// does not model dispatch's in-process retry of a failed Record (the pending
// launch flush of internal/dispatch), which needs a later pass of the same
// process.
type currentStore struct {
	dir     string
	clock   time.Time
	ledger  *Ledger
	quota   *DailyQuota
	broken  bool
	commits int
}

const corruptQuota = "corrupt quota data\n"

func openCurrentStore(dir string) *currentStore {
	s := &currentStore{dir: dir, quota: NewDailyQuota(dir)}
	s.ledger = NewLedger(dir, Options{Now: func() time.Time { return s.clock }})
	return s
}

// ledgerOp runs a ledger call and counts a write when the persisted ledger
// differs afterwards: the ledger saves exactly when it changed something. The
// count is only meaningful without a concurrent writer, so only the
// single-process pass reads it.
func (s *currentStore) ledgerOp(op func() error) error {
	before, err := s.ledger.Peek()
	if err != nil {
		return err
	}
	if err := op(); err != nil {
		return err
	}
	after, err := s.ledger.Peek()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, after) {
		s.commits++
	}
	return nil
}

func (s *currentStore) admit(r launchRequest) (launched, error) {
	s.clock = r.Now
	if r.charged() {
		used, err := s.quota.Used(r.Now)
		if err != nil {
			return launched{req: r}, err
		}
		if used >= r.Limit {
			return launched{Reason: reasonCompareQuota, req: r}, nil
		}
	}
	var dec Decision
	err := s.ledgerOp(func() (err error) {
		dec, err = s.ledger.Admit(r.ledgerRequest())
		return err
	})
	return launched{Admitted: dec.Admitted, Reason: dec.Reason, permit: dec.Permit, req: r}, err
}

func (s *currentStore) confirm(l launched) error {
	s.clock = l.req.Now
	err := s.ledgerOp(func() error { return s.ledger.Confirm(l.permit, l.req.confirmation()) })
	if !l.req.charged() {
		return err
	}
	if s.broken {
		if werr := os.WriteFile(filepath.Join(s.dir, quotaFileName), []byte(corruptQuota), 0o600); werr != nil {
			return errors.Join(err, werr)
		}
	}
	// Dispatch records after the spawn whether or not Confirm succeeded.
	if qerr := s.quota.Record(l.req.Now); qerr != nil {
		return errors.Join(err, qerr)
	}
	s.commits++
	return err
}

func (s *currentStore) recover(now time.Time, inv Inventory) error {
	s.clock = now
	return s.ledgerOp(func() error {
		_, err := s.ledger.Reconcile(inv)
		return err
	})
}

func (s *currentStore) counts(now time.Time) (int, int, error) {
	snap, err := s.ledger.Peek()
	if err != nil {
		return 0, 0, err
	}
	units, err := s.quota.Peek(now)
	return len(snap.Entries), units, err
}

func (s *currentStore) setUnits(now time.Time, used int) error {
	return s.quota.RecordN(now, used)
}

// breakCharge arms the corruption; confirm applies it just before Record, which
// is where this candidate charges (the read before Admit must still succeed).
func (s *currentStore) breakCharge(string) (string, func() error, error) {
	s.broken = true
	verify := keptFile(filepath.Join(s.dir, quotaFileName), []byte(corruptQuota), "the unreadable quota file was overwritten")
	return ErrCorrupt.Error(), verify, nil
}

// keptFile is a verify function: it reports problem when path no longer holds want.
func keptFile(path string, want []byte, problem string) func() error {
	return func() error {
		got, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return errors.New(problem)
		}
		return nil
	}
}

func (s *currentStore) writes() int  { return s.commits }
func (s *currentStore) close() error { return nil }

// ---- candidates 2 and 3: shared rules --------------------------------------

// admissionState is everything candidates 2 and 3 persist.
type admissionState struct {
	Ledger ledgerState `json:"ledger"`
	Quota  quotaState  `json:"quota"`
	// Units is the local day of the unit each entry was charged, by holder id.
	Units map[string]string `json:"units"`
}

func newAdmissionState() *admissionState {
	return &admissionState{
		Ledger: ledgerState{Schema: ledgerSchema, Entries: []Entry{}, Waits: []Wait{}},
		Quota:  quotaState{Schema: quotaSchema},
		Units:  map[string]string{},
	}
}

// returnUnits gives back the units of released entries that never got past
// reserved, and only while their day is still the stored day.
func (st *admissionState) returnUnits(released []Entry) {
	for _, e := range released {
		unitDay, charged := st.Units[e.HolderID]
		delete(st.Units, e.HolderID)
		if charged && e.State == StateReserved && st.Quota.Date == unitDay && st.Quota.Used > 0 {
			st.Quota.Used--
		}
	}
}

// admissionBackend is the only part candidates 2 and 3 do differently.
type admissionBackend interface {
	// transact runs fn on the current state under the store's exclusion and
	// commits the result atomically when fn reports a change and no error.
	transact(fn func(*admissionState) (changed bool, err error)) error
	breakCharge(fault string) (want string, verify func() error, err error)
	writes() int
	close() error
}

type sharedStore struct {
	admissionBackend
	// rules supplies the ledger's release and admission rules and its launcher
	// probe; it never reads or writes a file here.
	rules *Ledger
}

func (s *sharedStore) release(st *admissionState, now time.Time, inv Inventory) bool {
	changed := s.rules.pruneWaits(&st.Ledger, now)
	released := s.rules.releaseGone(&st.Ledger, inv)
	st.returnUnits(released)
	return changed || len(released) > 0
}

func (s *sharedStore) admit(r launchRequest) (launched, error) {
	req := r.ledgerRequest()
	if err := req.validate(); err != nil {
		return launched{req: r}, err
	}
	launcher := req.Launcher
	if launcher == 0 {
		launcher = s.rules.pid()
	}
	start, _ := s.rules.probe(launcher)
	out := launched{req: r}
	err := s.transact(func(st *admissionState) (bool, error) {
		now := r.Now.UTC()
		changed := s.release(st, now, req.Obs.Inventory)
		today := day(r.Now)
		if r.charged() && usedOn(st.Quota, today) >= r.Limit {
			out.Reason = reasonCompareQuota
			return changed, nil
		}
		dec, mutated, err := s.rules.evaluate(&st.Ledger, req, launcher, start, now)
		if err != nil {
			return false, err
		}
		if dec.Admitted && r.charged() {
			st.Quota = quotaState{Schema: quotaSchema, Date: today, Used: usedOn(st.Quota, today) + 1}
			st.Units[dec.Permit.HolderID] = today
		}
		out.Admitted, out.Reason, out.permit = dec.Admitted, dec.Reason, dec.Permit
		return changed || mutated, nil
	})
	if err != nil {
		return launched{req: r}, err
	}
	return out, nil
}

func (s *sharedStore) confirm(l launched) error {
	return s.transact(func(st *admissionState) (bool, error) {
		i := st.Ledger.indexOf(l.permit.HolderID)
		if i < 0 {
			return false, ErrNotHeld
		}
		c := l.req.confirmation()
		e := &st.Ledger.Entries[i]
		e.Socket, e.Window, e.Dir, e.State, e.UpdatedAt = c.Socket, c.Window, c.Dir, StateConfirmed, l.req.Now.UTC()
		return true, nil
	})
}

func (s *sharedStore) recover(now time.Time, inv Inventory) error {
	return s.transact(func(st *admissionState) (bool, error) {
		return s.release(st, now.UTC(), inv), nil
	})
}

func (s *sharedStore) counts(now time.Time) (slots, units int, err error) {
	err = s.transact(func(st *admissionState) (bool, error) {
		slots, units = len(st.Ledger.Entries), usedOn(st.Quota, day(now))
		return false, nil
	})
	return slots, units, err
}

func (s *sharedStore) setUnits(now time.Time, used int) error {
	return s.transact(func(st *admissionState) (bool, error) {
		st.Quota = quotaState{Schema: quotaSchema, Date: day(now), Used: used}
		return true, nil
	})
}

// ---- candidate 2 backend: one atomic file ----------------------------------

const admissionFileName = "admission.json"

// fileBackend keeps the whole state in one file: read, decide and replace it
// under the store's lock, through the store's own temp-file-and-rename write.
type fileBackend struct {
	dir   string
	store *Store
	// write is store.WriteFile; a failed-charge case swaps in one that fails.
	write   func(name string, data []byte) error
	commits int
}

func openFileBackend(dir string) admissionBackend {
	store := NewStore(dir)
	store.lockTimeout = ledgerLockTimeout
	return &fileBackend{dir: dir, store: store, write: store.WriteFile}
}

// load decodes the state file. An absent file is the empty state; anything that
// cannot be read with certainty is an error and is never reset.
func (b *fileBackend) load() (*admissionState, error) {
	data, exists, err := b.store.ReadLedgerFile(admissionFileName)
	if err != nil {
		return nil, err
	}
	if !exists {
		return newAdmissionState(), nil
	}
	// A zero value, so that a missing or null part cannot pass as an empty one.
	st := &admissionState{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(st); err != nil {
		return nil, ErrCorrupt
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrCorrupt
	}
	switch {
	case st.Units == nil || st.Ledger.Entries == nil || st.Ledger.Waits == nil || st.Ledger.Schema == 0 || st.Quota.Schema == 0:
		return nil, ErrCorrupt
	case st.Ledger.Schema != ledgerSchema || st.Quota.Schema != quotaSchema:
		return nil, ErrUnknownSchema
	}
	return st, nil
}

func (b *fileBackend) transact(fn func(*admissionState) (bool, error)) error {
	return b.store.WithLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		changed, err := fn(st)
		if err != nil || !changed {
			return err
		}
		data, err := json.Marshal(st)
		if err != nil {
			return ErrIO
		}
		data = append(data, '\n')
		if len(data) > LedgerFileLimit {
			return ErrTooLarge
		}
		if err := b.write(admissionFileName, data); err != nil {
			return err
		}
		b.commits++
		return nil
	})
}

// breakCharge either fails the write while reads still succeed, or replaces the
// quota part of the file and leaves the rest as it was.
func (b *fileBackend) breakCharge(fault string) (string, func() error, error) {
	path := filepath.Join(b.dir, admissionFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	if fault == faultWrite {
		b.write = func(string, []byte) error { return errInjectedWrite }
		return errInjectedWrite.Error(), keptFile(path, data, "the failed write changed the state file"), nil
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(data, &parts); err != nil {
		return "", nil, err
	}
	parts["quota"] = json.RawMessage(`"corrupt quota data"`)
	if fault == faultNull {
		parts["quota"] = json.RawMessage(`null`)
	}
	broken, err := json.Marshal(parts)
	if err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		return "", nil, err
	}
	return ErrCorrupt.Error(), keptFile(path, broken, "the unreadable state file was overwritten"), nil
}

func (b *fileBackend) writes() int  { return b.commits }
func (b *fileBackend) close() error { return nil }

// ---- candidate 3 backend: SQLite -------------------------------------------

// sqliteParams takes the write lock at BEGIN, waits for it, and syncs every
// commit (fullfsync makes macOS match Go's File.Sync).
const sqliteParams = "?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL&_pragma=fullfsync(1)"

const sqliteVersion = 1

var sqliteSchema = []string{
	`CREATE TABLE entries (holder TEXT PRIMARY KEY, record TEXT NOT NULL, unit_day TEXT NOT NULL)`,
	`CREATE TABLE waits (position INTEGER PRIMARY KEY, record TEXT NOT NULL)`,
	`CREATE TABLE quota (id INTEGER PRIMARY KEY CHECK (id = 1), day TEXT NOT NULL, used INTEGER NOT NULL)`,
	fmt.Sprintf(`PRAGMA user_version = %d`, sqliteVersion),
}

type sqliteBackend struct {
	db      *sql.DB
	commits int
	// rows is the rows changed by the counted commits, as SQLite reports them.
	rows int
}

func openSQLiteBackend(dir string) (*sqliteBackend, error) {
	path := filepath.Join(dir, "admission.db")
	// Created here so that it is private; SQLite gives the WAL and shared-memory
	// files the database's mode, and left to the driver it follows the umask.
	f, err := os.OpenFile(path, os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+sqliteParams)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	b := &sqliteBackend{db: db}
	if err := b.migrate(); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return b, nil
}

func (b *sqliteBackend) migrate() error {
	tx, err := b.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	switch version {
	case sqliteVersion:
		return nil
	case 0:
	default:
		return ErrUnknownSchema
	}
	for _, statement := range sqliteSchema {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func loadSQLiteState(tx *sql.Tx) (*admissionState, error) {
	st := newAdmissionState()
	err := eachRow(tx, `SELECT record, unit_day FROM entries ORDER BY rowid`, func(scan func(...any) error) error {
		var record, unitDay string
		if err := scan(&record, &unitDay); err != nil {
			return err
		}
		var e Entry
		if err := json.Unmarshal([]byte(record), &e); err != nil {
			return ErrCorrupt
		}
		st.Ledger.Entries = append(st.Ledger.Entries, e)
		if unitDay != "" {
			st.Units[e.HolderID] = unitDay
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachRow(tx, `SELECT record FROM waits ORDER BY position`, func(scan func(...any) error) error {
		var record string
		if err := scan(&record); err != nil {
			return err
		}
		var w Wait
		if err := json.Unmarshal([]byte(record), &w); err != nil {
			return ErrCorrupt
		}
		st.Ledger.Waits = append(st.Ledger.Waits, w)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = tx.QueryRow(`SELECT day, used FROM quota WHERE id = 1`).Scan(&st.Quota.Date, &st.Quota.Used)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return st, nil
}

func eachRow(tx *sql.Tx, query string, fn func(scan func(...any) error) error) error {
	rows, err := tx.Query(query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fn(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// saveSQLiteState writes only the rows that differ. The quota goes last, so a
// refused charge has an entry row already written to roll back.
func saveSQLiteState(tx *sql.Tx, before, after *admissionState) error {
	old := map[string]Entry{}
	for _, e := range before.Ledger.Entries {
		old[e.HolderID] = e
	}
	for _, e := range after.Ledger.Entries {
		prev, ok := old[e.HolderID]
		delete(old, e.HolderID)
		if ok && reflect.DeepEqual(prev, e) && before.Units[e.HolderID] == after.Units[e.HolderID] {
			continue
		}
		record, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO entries (holder, record, unit_day) VALUES (?, ?, ?)
			ON CONFLICT (holder) DO UPDATE SET record = excluded.record, unit_day = excluded.unit_day`,
			e.HolderID, string(record), after.Units[e.HolderID]); err != nil {
			return err
		}
	}
	for holder := range old {
		if _, err := tx.Exec(`DELETE FROM entries WHERE holder = ?`, holder); err != nil {
			return err
		}
	}
	if !reflect.DeepEqual(before.Ledger.Waits, after.Ledger.Waits) {
		if _, err := tx.Exec(`DELETE FROM waits`); err != nil {
			return err
		}
		for i, w := range after.Ledger.Waits {
			record, err := json.Marshal(w)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO waits (position, record) VALUES (?, ?)`, i, string(record)); err != nil {
				return err
			}
		}
	}
	if before.Quota != after.Quota {
		if _, err := tx.Exec(`INSERT INTO quota (id, day, used) VALUES (1, ?, ?)
			ON CONFLICT (id) DO UPDATE SET day = excluded.day, used = excluded.used`,
			after.Quota.Date, after.Quota.Used); err != nil {
			return err
		}
	}
	return nil
}

func (b *sqliteBackend) transact(fn func(*admissionState) (bool, error)) error {
	tx, err := b.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changesBefore, err := totalChanges(tx)
	if err != nil {
		return err
	}
	// Loaded twice, so that fn changes its own copy.
	before, err := loadSQLiteState(tx)
	if err != nil {
		return err
	}
	after, err := loadSQLiteState(tx)
	if err != nil {
		return err
	}
	changed, err := fn(after)
	if err != nil || !changed {
		return err
	}
	if err := saveSQLiteState(tx, before, after); err != nil {
		return err
	}
	changesAfter, err := totalChanges(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changesAfter > changesBefore {
		b.commits++
		b.rows += changesAfter - changesBefore
	}
	return nil
}

// totalChanges is the rows the transaction's connection has changed so far.
func totalChanges(tx *sql.Tx) (n int, err error) {
	err = tx.QueryRow(`SELECT total_changes()`).Scan(&n)
	return n, err
}

// breakCharge adds triggers that abort any change to the quota row.
func (b *sqliteBackend) breakCharge(string) (string, func() error, error) {
	const refusal = "charge refused"
	for _, event := range []string{"INSERT", "UPDATE"} {
		if _, err := b.db.Exec(`CREATE TRIGGER refuse_charge_` + event + ` BEFORE ` + event +
			` ON quota BEGIN SELECT RAISE(ABORT, '` + refusal + `'); END`); err != nil {
			return "", nil, err
		}
	}
	read := func() (state []byte, err error) {
		err = b.transact(func(st *admissionState) (bool, error) {
			state, err = json.Marshal(st)
			return false, err
		})
		return state, err
	}
	held, err := read()
	if err != nil {
		return "", nil, err
	}
	return refusal, func() error {
		got, err := read()
		if err != nil {
			return err
		}
		if !bytes.Equal(got, held) {
			return fmt.Errorf("the refused charge left a changed state: %s", got)
		}
		return nil
	}, nil
}

func (b *sqliteBackend) writes() int  { return b.commits }
func (b *sqliteBackend) close() error { return b.db.Close() }

// ---- helper process --------------------------------------------------------

// helperCommand is one line from the parent to a helper.
type helperCommand struct {
	Candidate string
	Dir       string
	Request   launchRequest
	// AfterSpawn makes a crash helper "spawn" its window before the crash point.
	AfterSpawn bool
	// Checks are the stores a restart helper reopens.
	Checks []helperCommand
}

// helperResult is what one admission attempt, or one reopened store, reported.
type helperResult struct {
	Admitted     bool
	Reason       string
	Err          string
	AdmitNanos   int64
	SettledNanos int64
	Slots, Units int
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// attempt admits and, when admitted, settles the launch (the spawn itself is a
// no-op). decided, when set, runs between the two and is in neither timing.
func attempt(s admissionStore, req launchRequest, decided func(admitted bool) error) helperResult {
	start := time.Now()
	l, err := s.admit(req)
	admitTook := time.Since(start)
	if decided != nil {
		err = errors.Join(err, decided(l.Admitted))
	}
	start = time.Now()
	if err == nil && l.Admitted {
		err = s.confirm(l)
	}
	res := helperResult{AdmitNanos: int64(admitTook), SettledNanos: int64(admitTook + time.Since(start))}
	res.Admitted, res.Reason, res.Err = l.Admitted, l.Reason, errText(err)
	return res
}

// TestAdmissionHelperProcess is one process of a cross-process case. It does
// nothing unless a parent set the helper environment variable.
func TestAdmissionHelperProcess(t *testing.T) {
	mode := os.Getenv(admissionHelperEnv)
	if mode == "" {
		return
	}
	if err := runAdmissionHelper(mode, bufio.NewScanner(os.Stdin)); err != nil {
		helperSay("error", err.Error())
		os.Exit(1)
	}
	os.Exit(0)
}

func helperSay(kind, payload string) { fmt.Println(helperLinePrefix + kind + " " + payload) }

func helperReport(res helperResult) error {
	data, err := json.Marshal(res)
	if err != nil {
		return err
	}
	helperSay("result", string(data))
	return nil
}

func readHelperCommand(in *bufio.Scanner) (cmd helperCommand, ok bool, err error) {
	if !in.Scan() {
		return cmd, false, in.Err()
	}
	return cmd, true, json.Unmarshal(in.Bytes(), &cmd)
}

func runAdmissionHelper(mode string, in *bufio.Scanner) error {
	switch mode {
	case "exit":
		return nil
	case "race":
		return raceHelper(in)
	case "restart":
		return restartHelper(in)
	case "crash":
		return crashHelper(in)
	}
	return fmt.Errorf("unknown helper mode %q", mode)
}

// raceHelper serves rounds until stdin closes: open the store, report ready,
// wait for the go line, admit, report the decision, wait for the settle line and
// settle. The parent sends it only when both processes have decided, so both
// always overlap between the check and the spawn.
func raceHelper(in *bufio.Scanner) error {
	for {
		cmd, ok, err := readHelperCommand(in)
		if err != nil || !ok {
			return err
		}
		s, err := openAdmissionStore(cmd.Candidate, cmd.Dir)
		if err != nil {
			return err
		}
		helperSay("ready", "")
		if !in.Scan() {
			return errors.Join(in.Err(), s.close())
		}
		res := attempt(s, cmd.Request, func(admitted bool) error {
			helperSay("decided", strconv.FormatBool(admitted))
			if !in.Scan() {
				return errors.Join(in.Err(), errors.New("no settle line"))
			}
			return nil
		})
		if err := errors.Join(s.close(), helperReport(res)); err != nil {
			return err
		}
	}
}

// restartHelper reopens each store in this new process, reads it and tries one
// more launch.
func restartHelper(in *bufio.Scanner) error {
	cmd, ok, err := readHelperCommand(in)
	if err != nil || !ok {
		return err
	}
	for _, check := range cmd.Checks {
		s, err := openAdmissionStore(check.Candidate, check.Dir)
		if err != nil {
			return err
		}
		slots, units, cerr := s.counts(check.Request.Now)
		res := attempt(s, check.Request, nil)
		res.Slots, res.Units = slots, units
		if problem := errors.Join(cerr, s.close()); problem != nil {
			res.Err = strings.TrimPrefix(res.Err+"; "+problem.Error(), "; ")
		}
		if err := helperReport(res); err != nil {
			return err
		}
	}
	return nil
}

// crashHelper admits one launch, reports the crash point and waits to be
// killed. It returns only if the parent goes away.
func crashHelper(in *bufio.Scanner) error {
	cmd, ok, err := readHelperCommand(in)
	if err != nil || !ok {
		return err
	}
	s, err := openAdmissionStore(cmd.Candidate, cmd.Dir)
	if err != nil {
		return err
	}
	l, err := s.admit(cmd.Request)
	if err != nil || !l.Admitted {
		return errors.Join(s.close(), helperReport(helperResult{Admitted: l.Admitted, Reason: l.Reason, Err: errText(err)}))
	}
	window := ""
	if cmd.AfterSpawn {
		window = cmd.Request.window()
	}
	helperSay("crashpoint", window)
	for in.Scan() {
	}
	return in.Err()
}

// helperProc is the parent's handle on one helper.
type helperProc struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Scanner
	stderr bytes.Buffer
	waited bool
}

// startHelper starts one bounded helper; it is killed and reaped at cleanup.
func startHelper(t *testing.T, mode string) *helperProc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	h := &helperProc{t: t, cmd: exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAdmissionHelperProcess$")}
	h.cmd.Env = append(os.Environ(), admissionHelperEnv+"="+mode)
	h.cmd.WaitDelay = processWaitDelay
	h.cmd.Stderr = &h.stderr
	stdin, err := h.cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := h.cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	h.stdin, h.stdout = stdin, bufio.NewScanner(stdout)
	if err := h.cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start %s helper: %v", mode, err)
	}
	t.Cleanup(func() {
		h.kill()
		cancel()
	})
	return h
}

func (h *helperProc) send(cmd helperCommand) {
	h.t.Helper()
	data, err := json.Marshal(cmd)
	if err != nil {
		h.t.Fatal(err)
	}
	h.line(string(data))
}

func (h *helperProc) line(s string) {
	h.t.Helper()
	if _, err := io.WriteString(h.stdin, s+"\n"); err != nil {
		h.t.Fatalf("write to helper: %v", err)
	}
}

// next returns the helper's next protocol line, skipping anything else.
func (h *helperProc) next() (kind, payload string) {
	h.t.Helper()
	for h.stdout.Scan() {
		if rest, ok := strings.CutPrefix(h.stdout.Text(), helperLinePrefix); ok {
			kind, payload, _ = strings.Cut(rest, " ")
			if kind == "error" {
				h.t.Fatalf("helper failed: %s", payload)
			}
			return kind, payload
		}
	}
	err := h.wait()
	h.t.Fatalf("helper ended early: scan=%v wait=%v stderr=%s", h.stdout.Err(), err, h.stderr.String())
	return "", ""
}

func (h *helperProc) expect(want string) string {
	h.t.Helper()
	kind, payload := h.next()
	if kind != want {
		h.t.Fatalf("helper said %q %q, want %q", kind, payload, want)
	}
	return payload
}

func (h *helperProc) decodeResult(payload string) helperResult {
	h.t.Helper()
	var res helperResult
	if err := json.Unmarshal([]byte(payload), &res); err != nil {
		h.t.Fatalf("decode helper result %q: %v", payload, err)
	}
	return res
}

func (h *helperProc) wait() error {
	h.waited = true
	return h.cmd.Wait()
}

// kill SIGKILLs the helper and reaps it, so a later launcher probe sees it gone.
func (h *helperProc) kill() {
	if h.waited {
		return
	}
	_ = h.cmd.Process.Kill()
	_ = h.wait() // "signal: killed" is the expected outcome
}

// finish closes stdin and requires a clean exit.
func (h *helperProc) finish() {
	h.t.Helper()
	if err := h.stdin.Close(); err != nil {
		h.t.Fatal(err)
	}
	for h.stdout.Scan() {
	}
	if err := h.wait(); err != nil {
		h.t.Fatalf("helper exit: %v, stderr=%s", err, h.stderr.String())
	}
}

// deadPID is the pid of a helper that has already exited and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	h := startHelper(t, "exit")
	h.finish()
	return h.cmd.Process.Pid
}

// ---- report ----------------------------------------------------------------

// report collects one candidate's result block.
type report struct {
	t         *testing.T
	candidate string
	lines     []string
}

func (r *report) logf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

// check records a correctness result; only the chosen candidate's can fail the
// test.
func (r *report) check(name string, ok bool, detail string) {
	r.t.Helper()
	if ok {
		r.logf("%s: correct (%s)", name, detail)
		return
	}
	r.logf("%s: WRONG (%s)", name, detail)
	if r.candidate == chosenCandidate {
		r.t.Errorf("%s: %s: %s", r.candidate, name, detail)
	}
}

// setupFailed reports a case that could not run. It fails the test for every
// candidate: a comparison with a missing case is not a result.
func (r *report) setupFailed(name string, err error) {
	r.t.Helper()
	r.logf("%s: NOT RUN (%v)", name, err)
	r.t.Errorf("%s: %s: setup: %v", r.candidate, name, err)
}

func (r *report) block() string {
	role := "recorded only"
	if r.candidate == chosenCandidate {
		role = "chosen, asserted"
	}
	return fmt.Sprintf("candidate %s (%s)\n  %s", r.candidate, role, strings.Join(r.lines, "\n  "))
}

// percentile is the nearest-rank percentile of samples.
func percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(samples))
	return sorted[max(int(math.Ceil(p*float64(len(sorted))))-1, 0)].Round(time.Microsecond)
}

// ---- races and restart -----------------------------------------------------

type raceSpec struct {
	name                  string
	held, limit, used     int
	wantSlots, wantUnits  int
	refusalAfterTheWinner string
}

var raceSpecs = []raceSpec{
	{name: "free-slot race", held: 2, wantSlots: 3, refusalAfterTheWinner: ReasonMachineCap},
	{name: "last-quota-unit race", held: 1, limit: compareLimit, used: 4, wantSlots: 2, wantUnits: 5, refusalAfterTheWinner: reasonCompareQuota},
}

func seedRace(candidate, dir string, spec raceSpec) (err error) {
	s, err := openAdmissionStore(candidate, dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.close()) }()
	for i := range spec.held {
		l, err := s.admit(launchRequest{Kind: KindImplement, Ticket: 1 + i, Now: compareNow})
		if err != nil {
			return err
		}
		if !l.Admitted {
			return fmt.Errorf("seed launch refused: %s", l.Reason)
		}
		if err := s.confirm(l); err != nil {
			return err
		}
	}
	if spec.used > 0 {
		if err := s.setUnits(compareNow, spec.used); err != nil {
			return err
		}
	}
	slots, units, err := s.counts(compareNow)
	if err == nil && (slots != spec.held || units != spec.used) {
		err = fmt.Errorf("seeded %d slots and %d units, want %d and %d", slots, units, spec.held, spec.used)
	}
	return err
}

func storeCounts(candidate, dir string, now time.Time) (slots, units int, err error) {
	s, err := openAdmissionStore(candidate, dir)
	if err != nil {
		return 0, 0, err
	}
	defer func() { err = errors.Join(err, s.close()) }()
	return s.counts(now)
}

// race runs raceRounds rounds, each on a fresh seeded store, with two processes
// launching different tickets, then reopens every store in a new process.
func (r *report) race(spec raceSpec) {
	r.t.Helper()
	var children [racers]*helperProc
	for i := range children {
		children[i] = startHelper(r.t, "race")
	}
	var admits, settles []time.Duration
	var wall time.Duration
	var checks []helperCommand
	outcomes := map[string]int{}
	correct, firstWrong := 0, ""
	for round := range raceRounds {
		dir := trustedDir(r.t)
		if err := seedRace(r.candidate, dir, spec); err != nil {
			r.setupFailed(spec.name, err)
			return
		}
		request := func(ticket int) launchRequest {
			return launchRequest{Kind: KindImplement, Ticket: ticket, Limit: spec.limit, Now: compareNow}
		}
		for i, child := range children {
			child.send(helperCommand{Candidate: r.candidate, Dir: dir, Request: request(100 + i)})
		}
		for _, child := range children {
			child.expect("ready")
		}
		start := time.Now()
		for _, child := range children {
			child.line("go")
		}
		for _, child := range children {
			child.expect("decided")
		}
		for _, child := range children {
			child.line("settle")
		}
		var results []helperResult
		for _, child := range children {
			results = append(results, child.decodeResult(child.expect("result")))
		}
		wall += time.Since(start)

		admitted, problems := 0, []string{}
		for _, res := range results {
			admits = append(admits, time.Duration(res.AdmitNanos))
			settles = append(settles, time.Duration(res.SettledNanos))
			if res.Admitted {
				admitted++
			}
			if res.Err != "" {
				problems = append(problems, res.Err)
			}
		}
		slots, units, err := storeCounts(r.candidate, dir, compareNow)
		if err != nil {
			problems = append(problems, err.Error())
		}
		outcome := fmt.Sprintf("admitted=%d slots=%d units=%d errors=%d", admitted, slots, units, len(problems))
		outcomes[outcome]++
		if admitted == 1 && slots == spec.wantSlots && units == spec.wantUnits && len(problems) == 0 {
			correct++
		} else if firstWrong == "" {
			firstWrong = fmt.Sprintf("; first wrong round %d: %s %s", round+1, outcome, strings.Join(problems, "; "))
		}
		checks = append(checks, helperCommand{Candidate: r.candidate, Dir: dir, Request: request(200)})
	}
	for _, child := range children {
		child.finish()
	}
	r.check(spec.name, correct == raceRounds, fmt.Sprintf("%d/%d rounds correct, want admitted=1 slots=%d units=%d; rounds by outcome %v%s",
		correct, raceRounds, spec.wantSlots, spec.wantUnits, outcomes, firstWrong))
	r.logf("%s latency (%d samples): admit p50=%v p95=%v; admit+settle p50=%v p95=%v; wall %v over %d rounds", spec.name, len(admits),
		percentile(admits, 0.5), percentile(admits, 0.95), percentile(settles, 0.5), percentile(settles, 0.95), wall.Round(time.Microsecond), raceRounds)
	r.restart(spec, checks)
}

// restart has one new process reopen every round's store: it must still hold
// the winner and refuse another launch.
func (r *report) restart(spec raceSpec, checks []helperCommand) {
	r.t.Helper()
	child := startHelper(r.t, "restart")
	child.send(helperCommand{Checks: checks})
	correct, firstWrong := 0, ""
	for round := range checks {
		res := child.decodeResult(child.expect("result"))
		if res.Err == "" && !res.Admitted && res.Reason == spec.refusalAfterTheWinner && res.Slots == spec.wantSlots && res.Units == spec.wantUnits {
			correct++
		} else if firstWrong == "" {
			firstWrong = fmt.Sprintf("; first wrong store %d: slots=%d units=%d admitted=%t reason=%q err=%q",
				round+1, res.Slots, res.Units, res.Admitted, res.Reason, res.Err)
		}
	}
	child.finish()
	r.check(spec.name+" restart", correct == len(checks), fmt.Sprintf("%d/%d stores reopened in a new process with slots=%d units=%d and refused another launch%s",
		correct, len(checks), spec.wantSlots, spec.wantUnits, firstWrong))
}

// ---- failure scenarios -----------------------------------------------------

// scenario runs fn on a fresh store. fn returns the verdict, or an error when
// the case could not be set up.
func (r *report) scenario(name string, fn func(dir string, s admissionStore) (ok bool, detail string, setup error)) {
	r.t.Helper()
	dir := trustedDir(r.t)
	s, err := openAdmissionStore(r.candidate, dir)
	if err != nil {
		r.setupFailed(name, err)
		return
	}
	defer func() {
		if err := s.close(); err != nil {
			r.t.Errorf("%s: %s: close: %v", r.candidate, name, err)
		}
	}()
	ok, detail, err := fn(dir, s)
	if err != nil {
		r.setupFailed(name, err)
		return
	}
	r.check(name, ok, detail)
}

func (r *report) quotaOff(_ string, s admissionStore) (bool, string, error) {
	l, err := s.admit(launchRequest{Kind: KindImplement, Ticket: 1, Now: compareNow})
	slots, units, cerr := s.counts(compareNow)
	err = errors.Join(err, cerr)
	return err == nil && l.Admitted && slots == 1 && units == 0,
		fmt.Sprintf("admitted=%t slots=%d units=%d err=%v, want admitted and no unit", l.Admitted, slots, units, err), nil
}

func (r *report) repairAtTheLimit(_ string, s admissionStore) (bool, string, error) {
	if err := s.setUnits(compareNow, compareLimit); err != nil {
		return false, "", err
	}
	l, err := s.admit(launchRequest{Kind: KindCIRepair, Ticket: 2, Limit: compareLimit, Now: compareNow})
	if err == nil && l.Admitted {
		err = s.confirm(l)
	}
	slots, units, cerr := s.counts(compareNow)
	err = errors.Join(err, cerr)
	return err == nil && l.Admitted && slots == 1 && units == compareLimit,
		fmt.Sprintf("admitted=%t slots=%d units=%d err=%v, want admitted with the units still %d", l.Admitted, slots, units, err, compareLimit), nil
}

// midnight reserves two launches on day D, one launches on D+1, then the first
// D launch settles and recovery releases the other, whose launcher died before
// spawning. Neither may touch D+1's count.
func (r *report) midnight(_ string, s admissionStore) (bool, string, error) {
	dayD := time.Date(2026, 6, 15, 23, 59, 0, 0, time.Local)
	dayNext := dayD.Add(2 * time.Minute)
	later := dayNext.Add(time.Minute)
	request := func(ticket int, now time.Time) launchRequest {
		return launchRequest{Kind: KindImplement, Ticket: ticket, Limit: compareLimit, Now: now}
	}
	dead := deadPID(r.t)
	first, err := s.admit(request(10, dayD))
	abandonedReq := request(11, dayD)
	abandonedReq.Launcher = dead
	abandoned, aerr := s.admit(abandonedReq)
	next, nerr := s.admit(request(12, dayNext))
	if err := errors.Join(err, aerr, nerr); err != nil {
		return false, fmt.Sprintf("admission: %v", err), nil
	}
	if !first.Admitted || !abandoned.Admitted || !next.Admitted {
		return false, fmt.Sprintf("refused: %q %q %q", first.Reason, abandoned.Reason, next.Reason), nil
	}
	if err := s.confirm(next); err != nil {
		return false, fmt.Sprintf("settle D+1: %v", err), nil
	}
	_, before, err := s.counts(dayNext)
	serr := s.confirm(first)
	rerr := s.recover(later, Inventory{compareSocket: {Complete: true, ReadAt: later}})
	slots, after, cerr := s.counts(dayNext)
	err = errors.Join(err, serr, rerr, cerr)
	return err == nil && before == 1 && after == 1 && slots == 0,
		fmt.Sprintf("D+1 units before=%d after=%d slots=%d err=%v, want 1, 1 and 0", before, after, slots, err), nil
}

// failedCharge breaks the quota charge: no launch may go ahead, the failure
// must be the one injected, and the store must not be changed or reset.
func (r *report) failedCharge(fault string) func(string, admissionStore) (bool, string, error) {
	return func(_ string, s admissionStore) (bool, string, error) {
		if err := s.setUnits(compareNow, 1); err != nil {
			return false, "", err
		}
		want, verify, err := s.breakCharge(fault)
		if err != nil {
			return false, "", err
		}
		l, err := s.admit(launchRequest{Kind: KindImplement, Ticket: 3, Limit: compareLimit, Now: compareNow})
		if err == nil && l.Admitted {
			err = s.confirm(l)
		}
		kept := verify()
		return !l.Admitted && kept == nil && strings.Contains(errText(err), want),
			fmt.Sprintf("launch went ahead=%t store kept=%t (%v) error=%v, want refused with %q", l.Admitted, kept == nil, kept, err, want), nil
	}
}

// crash SIGKILLs a launcher on one side of the spawn, then recovers.
func (r *report) crash(afterSpawn bool) func(string, admissionStore) (bool, string, error) {
	return func(dir string, s admissionStore) (bool, string, error) {
		child := startHelper(r.t, "crash")
		child.send(helperCommand{
			Candidate: r.candidate, Dir: dir, AfterSpawn: afterSpawn,
			Request: launchRequest{Kind: KindImplement, Ticket: 20, Limit: compareLimit, Now: compareNow},
		})
		kind, payload := child.next()
		if kind == "result" {
			res := child.decodeResult(payload)
			child.finish()
			return false, fmt.Sprintf("no launch to crash: admitted=%t reason=%q err=%q", res.Admitted, res.Reason, res.Err), nil
		}
		if kind != "crashpoint" {
			return false, "", fmt.Errorf("helper said %q %q", kind, payload)
		}
		child.kill()

		// The killed launcher must have left something to recover.
		charged := 1
		if r.candidate == candidateCurrent {
			charged = 0 // it records after the spawn
		}
		slots, units, err := s.counts(compareNow)
		if err != nil || slots != 1 || units != charged {
			return false, fmt.Sprintf("before recovery slots=%d units=%d err=%v, want 1 and %d", slots, units, err, charged), nil
		}

		later := compareNow.Add(time.Minute)
		si := SocketInventory{Complete: true, ReadAt: later}
		if payload != "" {
			si.Windows = []Window{{Name: payload, Dir: compareRepoDir, PaneIDs: []string{"%1"}}}
		}
		err = s.recover(later, Inventory{compareSocket: si})
		slots, units, cerr := s.counts(compareNow)
		err = errors.Join(err, cerr)
		want := 0
		if afterSpawn {
			want = 1
		}
		ok := err == nil && slots == want && units == want
		detail := fmt.Sprintf("after recovery slots=%d units=%d err=%v, want %d and %d", slots, units, err, want, want)
		if afterSpawn {
			// Logged, never asserted: the entry is still reserved, so the shared
			// rules cannot tell this from a launch that never happened.
			exited := later.Add(time.Minute)
			err := s.recover(exited, Inventory{compareSocket: {Complete: true, ReadAt: exited}})
			slots, units, cerr := s.counts(compareNow)
			r.logf("killed after the spawn, then the worker exited (logged only): slots=%d units=%d err=%v", slots, units, errors.Join(err, cerr))
		}
		return ok, detail, nil
	}
}

func (r *report) scenarios() {
	r.t.Helper()
	r.scenario("quota off", r.quotaOff)
	r.scenario("repair with the quota used up", r.repairAtTheLimit)
	r.scenario("midnight rollover", r.midnight)
	for _, fault := range chargeFaults[r.candidate] {
		r.scenario("failed charge, "+fault, r.failedCharge(fault))
	}
	r.scenario("killed before the spawn", r.crash(false))
	r.scenario("killed after the spawn", r.crash(true))
}

// ---- single-process writes pass --------------------------------------------

// storeFiles lists the store's permissions and each file's, and requires every
// file, SQLite's WAL and shared memory included, to be private.
func storeFiles(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	out := []string{fmt.Sprintf("dir %04o", info.Mode().Perm())}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode().Perm() != 0o600 {
			return "", fmt.Errorf("%s has mode %04o, want 0600", e.Name(), info.Mode().Perm())
		}
		out = append(out, fmt.Sprintf("%s %04o", e.Name(), info.Mode().Perm()))
	}
	return strings.Join(out, ", "), nil
}

// writesPass runs one launch lifecycle with no concurrency and logs the writes
// of each step.
func (r *report) writesPass(dir string, s admissionStore) (bool, string, error) {
	var first, repair launched
	admit := func(into *launched, req launchRequest, want bool) func() error {
		return func() error {
			l, err := s.admit(req)
			if err == nil && l.Admitted != want {
				err = fmt.Errorf("admitted=%t (%s), want %t", l.Admitted, l.Reason, want)
			}
			if into != nil {
				*into = l
			}
			return err
		}
	}
	later := compareNow.Add(time.Minute)
	gone := Inventory{compareSocket: {Complete: true, ReadAt: later}}
	implement := launchRequest{Kind: KindImplement, Ticket: 30, Limit: compareLimit, Now: compareNow}
	steps := []struct {
		name string
		run  func() error
	}{
		{"admit a dispatch launch", admit(&first, implement, true)},
		{"settle it after the spawn", func() error { return s.confirm(first) }},
		{"refused launch of the same ticket", admit(nil, implement, false)},
		{"admit a repair", admit(&repair, launchRequest{Kind: KindCIRepair, Ticket: 31, Limit: compareLimit, Now: compareNow}, true)},
		{"settle the repair", func() error { return s.confirm(repair) }},
		{"recovery releasing both", func() error { return s.recover(later, gone) }},
		{"recovery with nothing to release", func() error { return s.recover(later, gone) }},
	}
	var counted []string
	start := s.writes()
	for _, step := range steps {
		before := s.writes()
		if err := step.run(); err != nil {
			return false, fmt.Sprintf("%s: %v", step.name, err), nil
		}
		counted = append(counted, fmt.Sprintf("%s=%d", step.name, s.writes()-before))
	}
	r.logf("writes: %s; total=%d", strings.Join(counted, ", "), s.writes()-start)
	if shared, ok := s.(*sharedStore); ok {
		if db, ok := shared.admissionBackend.(*sqliteBackend); ok {
			r.logf("sqlite rows changed by those commits: %d", db.rows)
		}
	}
	files, err := storeFiles(dir)
	if err != nil {
		return false, "", err
	}
	r.logf("files while open: %s", files)
	slots, units, err := s.counts(compareNow)
	return err == nil && slots == 0 && units == 1,
		fmt.Sprintf("slots=%d units=%d err=%v after one dispatch launch, one repair and recovery, want 0 and 1", slots, units, err), nil
}

// ---- tests -----------------------------------------------------------------

func TestAdmissionCompare(t *testing.T) {
	t.Logf("environment: GOOS=%s GOARCH=%s %s GOMAXPROCS=%d", runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.GOMAXPROCS(0))
	t.Logf("store path (stores are created like this one): %s", trustedDir(t))
	t.Logf("writes: %s", writesDefinition)
	for _, candidate := range admissionCandidates {
		t.Run(candidate, func(t *testing.T) {
			r := &report{t: t, candidate: candidate}
			// Logged at cleanup so a case that stops the subtest still reports the
			// results before it.
			t.Cleanup(func() { t.Log(r.block()) })
			for _, spec := range raceSpecs {
				r.race(spec)
			}
			r.scenarios()
			r.scenario("single-process writes pass", r.writesPass)
		})
	}
}

// goList runs `go list` for one platform as a release build does (cgo off, no
// tags), from the module root.
func goList(t *testing.T, goos, goarch string, args ...string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), goListTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append([]string{"list", "-tags="}, args...)...)
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
	cmd.WaitDelay = processWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v (%s/%s): %v (%v): %s", args, goos, goarch, err, ctx.Err(), stderr.String())
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

// The SQLite driver is a test dependency of this package only: it must not
// reach the cenci binary of any shipped platform.
func TestAdmissionCompareKeepsSQLiteOutOfTheProductionBuild(t *testing.T) {
	const self = "github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	for _, platform := range []struct{ goos, goarch string }{
		{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"},
	} {
		deps := goList(t, platform.goos, platform.goarch, "-deps", ".")
		if !slices.Contains(deps, self) {
			t.Fatalf("%s/%s: the dependency list does not hold %s, so it proves nothing: %d packages", platform.goos, platform.goarch, self, len(deps))
		}
		for _, dep := range deps {
			if strings.Contains(dep, "sqlite") {
				t.Errorf("%s/%s: the production build depends on %s", platform.goos, platform.goarch, dep)
			}
		}
		// Positive control: the same query does see the driver where it is used.
		if tests := goList(t, platform.goos, platform.goarch, "-deps", "-test", "./internal/capacity"); !slices.Contains(tests, "modernc.org/sqlite") {
			t.Errorf("%s/%s: the test dependency list does not hold modernc.org/sqlite, so the guard cannot see it", platform.goos, platform.goarch)
		}
	}
}
