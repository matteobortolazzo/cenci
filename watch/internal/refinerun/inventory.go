package refinerun

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

// The read-only inventory of the store (#1801): List, Inspect and Probe classify
// the records the store holds and never change it. Ownership comes only from the
// host records here; a Core terminal, label, title or status with no record is
// never a run. Nothing here calls apply, remove or write, so even a run that
// classifies Exited keeps its record and `cenci run`'s next Lookup is unchanged.
//
// The one thing a verb may create is a `.lock` that was deleted (capacity's
// WithLock recreates it, empty and 0600, as LookupLaunch does), and a concurrent
// Reserve or Confirm waits briefly on that lock. No record is ever modified.

// Typed, path-free errors of the inventory. Neither echoes a handle.
var (
	// ErrNoRun: no record holds the handle (or the store is absent).
	ErrNoRun = errors.New("no refine-run record holds the handle")
	// ErrAmbiguousHandle: more than one record holds the handle. Nothing is probed.
	ErrAmbiguousHandle = errors.New("more than one refine-run record holds the handle")
)

// Fixed reasons of the inventory itself; the classifier's own reasons are used as
// they are for everything it judges.
const (
	reasonLegacyReadOnly   = "the run was recorded by an older release and is listed read-only, never probed"
	reasonUnverifiedActive = "the run looks active but no verified evidence exists for it"
)

// handleDomain separates a handle from every other hash of a generation.
const handleDomain = "cenci refine-run handle v1\x00"

var handlePattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidHandle reports whether handle is exactly 16 lowercase hex characters, the
// only form Inspect and Probe resolve (no prefix, no case folding).
func ValidHandle(handle string) bool { return handlePattern.MatchString(handle) }

// handleOf is a run's handle: the first 16 hex of SHA-256(handleDomain,
// generation), derived from nothing else. It is opaque, never reveals the
// generation and changes with every new reservation of the key. A schema 1 record
// has no generation and so no handle ("").
func handleOf(generation string) string {
	if generation == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(handleDomain + generation))
	return hex.EncodeToString(sum[:8])
}

// Entry is one run as the inventory shows it: its handle ("" for a schema 1
// record, which has none, and for a record that could not be read or changed
// while it was checked) and its classification. Result.Record never carries the
// generation, and is empty for a record that could not be read or changed.
type Entry struct {
	Handle string
	Result Result
}

// Display is the closed rendering of an entry: starting, active, exited or
// unknown, from the verdict (pending, verified, exited, unknown), and the reason
// to show. A tmux or legacy run that classifies Active has no verified evidence,
// so it renders unknown with a fixed reason, never active. The zero Entry is
// unknown.
func (e Entry) Display() (state, reason string) {
	switch e.Result.Verdict {
	case VerdictPending:
		return "starting", e.Result.Reason
	case VerdictVerified:
		return "active", e.Result.Reason
	case VerdictExited:
		return "exited", e.Result.Reason
	}
	if e.Result.State == Active {
		return "unknown", reasonUnverifiedActive
	}
	return "unknown", e.Result.Reason
}

// errorEntry is the entry for a record or store that could not be read: unknown,
// with the typed error's fixed text and nothing else.
func errorEntry(err error) Entry {
	return Entry{Result: result(Unknown, err.Error(), Record{})}
}

// errAbsentStore is scanStore's internal "there is no store directory yet"; it is
// never returned to a caller.
var errAbsentStore = errors.New("the refine-run store is absent")

// scanStore lists the store under its lock: every readable record and one error
// per record file that could not be read. It creates nothing: an absent store is
// errAbsentStore, an empty path ErrUnresolved, and an Lstat that fails for any
// other reason (a parent that cannot be searched, a parent that is not a
// directory) cannot prove the store empty and is ErrUntrustedStore, before any
// lock. A store that exists is left to the store's own checks (a symlink, a wrong
// owner).
func (s *Store) scanStore() ([]namedRecord, []error, error) {
	if s.dir == "" {
		return nil, nil, ErrUnresolved
	}
	if _, err := os.Lstat(s.dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, errAbsentStore
		}
		return nil, nil, ErrUntrustedStore
	}
	var (
		recs       []namedRecord
		unreadable []error
	)
	err := s.store.WithLock(func() error {
		var err error
		recs, unreadable, err = s.scan()
		return err
	})
	if err != nil {
		return nil, nil, mapErr(err)
	}
	return recs, unreadable, nil
}

// entryOf classifies one scanned record read-only. A schema 1 or 2 record is
// legacy: unknown with a fixed reason, never probed. A schema 3 record is
// classified with the lock released, then re-checked under it (recheck, never
// apply): one that changed or vanished meanwhile is Unknown with reasonChanged
// and no handle or record, and a reservation its own launch confirmed meanwhile
// keeps its Starting verdict, built from the snapshot. The Record returned never
// carries the generation. A recheck that fails is an error entry and the error.
func (s *Store) entryOf(ctx context.Context, nr namedRecord) (Entry, error) {
	rec := nr.rec
	public := rec
	public.Generation = ""
	handle := handleOf(rec.Generation)
	if rec.Schema != schemaVersion {
		return Entry{Handle: handle, Result: result(Unknown, reasonLegacyReadOnly, public)}, nil
	}
	state, reason := s.classify(ctx, rec)
	var still, ownConfirmed bool
	err := s.store.WithLock(func() error {
		var err error
		still, ownConfirmed, err = s.recheck(nr.name, Key{Repo: rec.Repo, Issue: rec.Issue, Workflow: rec.Workflow}, rec, state)
		return err
	})
	if err != nil {
		err = mapErr(err)
		return errorEntry(err), err
	}
	if !still && !ownConfirmed {
		return Entry{Result: result(Unknown, reasonChanged, Record{})}, nil
	}
	return Entry{Handle: handle, Result: result(state, reason, public)}, nil
}

// resolveHandle finds the one record holding handle, with its file name and the
// generation intact: the caller needs both to re-check the run under the lock and
// zeroes the generation itself before anything is returned. It is the one
// handle-to-record resolver, shared by Inspect and Probe (and, later, by any verb
// that acts on a run).
//
// A malformed handle is ErrInvalid before anything is read. Handles are compared
// in constant time over every record, never stopping early; no record is ErrNoRun
// and two are ErrAmbiguousHandle. Like LookupLaunch, any record file that cannot
// be read with certainty stops the resolution with its typed error, because it
// could be a broken second claim on the handle.
func (s *Store) resolveHandle(handle string) (namedRecord, error) {
	if !ValidHandle(handle) {
		return namedRecord{}, ErrInvalid
	}
	recs, unreadable, err := s.scanStore()
	switch {
	case errors.Is(err, errAbsentStore):
		return namedRecord{}, ErrNoRun
	case err != nil:
		return namedRecord{}, err
	case len(unreadable) > 0:
		return namedRecord{}, mapErr(unreadable[0])
	}
	var found []namedRecord
	for _, nr := range recs {
		if subtle.ConstantTimeCompare([]byte(handleOf(nr.rec.Generation)), []byte(handle)) == 1 {
			found = append(found, nr)
		}
	}
	switch len(found) {
	case 0:
		return namedRecord{}, ErrNoRun
	case 1:
		return found[0], nil
	}
	return namedRecord{}, ErrAmbiguousHandle
}

// LegacyClaim reports the key's tmux record when its run may still be live
// (#1802), for any schema: a confirmed run until its launch processes are proven
// gone, a reservation until its launcher is. The returned record carries no
// generation. It calls no tmux seam and, like List, never deletes or rewrites a
// record. A Herdr record, a missing record and an absent store are no claim; a
// record that cannot be read is the error, with no claim.
func (s *Store) LegacyClaim(ctx context.Context, key Key) (Record, bool, error) {
	k, name, err := s.prepare(key)
	if err != nil {
		return Record{}, false, err
	}
	var rec Record
	err = s.store.WithReadLock(func() error {
		r, _, err := s.read(name, k)
		rec = r
		return err
	})
	if err != nil {
		return Record{}, false, mapErr(err)
	}
	// The zero Record of a missing one has no backend.
	if rec.Backend != BackendTmux || !s.tmuxMayBeLive(ctx, rec) {
		return Record{}, false, nil
	}
	rec.Generation = ""
	return rec, true, nil
}

// tmuxMayBeLive is the liveness rule of a tmux record: a reservation may be live
// until its launcher is proven gone, a confirmed run until its launch processes
// are. It calls no tmux seam.
func (s *Store) tmuxMayBeLive(ctx context.Context, rec Record) bool {
	if rec.Status == StatusReserved {
		return !capacity.ProcessGone(s.seams.Process, rec.LauncherPID, rec.LauncherStart)
	}
	return s.launchAlive(ctx, rec) != no
}

// LegacyRuns counts the tmux records of repo (matched without case) whose run may
// still be live, by LegacyClaim's rule (#1745). It is read-only: it creates
// nothing, not even a lock, and probes with the lock released. An absent store is
// zero. A record that cannot be read, a store that cannot be trusted and an ended
// context are errors, never a lower count.
func (s *Store) LegacyRuns(ctx context.Context, repo string) (int, error) {
	if !repoPattern.MatchString(strings.ToLower(repo)) {
		return 0, ErrInvalid
	}
	var (
		recs       []namedRecord
		unreadable []error
	)
	err := s.store.WithReadLock(func() error {
		var err error
		recs, unreadable, err = s.scan()
		return err
	})
	if err != nil {
		return 0, mapErr(err)
	}
	if len(unreadable) > 0 {
		return 0, mapErr(unreadable[0])
	}
	count := 0
	for _, nr := range recs {
		if nr.rec.Backend == BackendTmux && strings.EqualFold(nr.rec.Repo, repo) && s.tmuxMayBeLive(ctx, nr.rec) {
			count++
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return count, nil
}

// List classifies every record file in the store, read-only: schema 3 Herdr and
// tmux runs, and schemas 1 and 2, which are listed unknown and never probed. The
// store is the only source of ownership, so a Core terminal with no record never
// appears. A record file that cannot be read is one unknown entry with empty
// fields, never skipped, and the first such error is returned beside the entries
// (the others are still listed). An absent store is an empty list. The list is
// never nil, and on a store failure (ErrUnresolved, ErrUntrustedStore,
// ErrLockUnavailable, ErrIO) it is empty with that error. Entries are in
// directory order, readable records first.
func (s *Store) List(ctx context.Context) ([]Entry, error) {
	return s.list(ctx, nil)
}

// list is List over the readable records keep accepts (nil accepts all). A
// refused record is neither classified nor listed. An unreadable record file is
// never offered to keep and always listed.
func (s *Store) list(ctx context.Context, keep func(Record) bool) ([]Entry, error) {
	entries := []Entry{}
	recs, unreadable, err := s.scanStore()
	if errors.Is(err, errAbsentStore) {
		return entries, nil
	}
	if err != nil {
		return entries, err
	}
	var first error
	for _, nr := range recs {
		if keep != nil && !keep(nr.rec) {
			continue
		}
		e, err := s.entryOf(ctx, nr)
		if first == nil {
			first = err
		}
		entries = append(entries, e)
	}
	for _, err := range unreadable {
		err = mapErr(err)
		if first == nil {
			first = err
		}
		entries = append(entries, errorEntry(err))
	}
	return entries, first
}

// Inspect resolves handle to one run and returns the entry List would show for
// it, classified read-only. A malformed handle is ErrInvalid, one no record holds
// ErrNoRun (a schema 1 record has no handle and is never found), one that two
// records hold ErrAmbiguousHandle, and a store failure its typed error; each comes
// with an unknown entry carrying only that error's fixed text, and nothing is
// probed.
func (s *Store) Inspect(ctx context.Context, handle string) (Entry, error) {
	nr, err := s.resolveHandle(handle)
	if err != nil {
		return errorEntry(err), err
	}
	return s.entryOf(ctx, nr)
}

// Probe re-classifies the run a handle names, exactly as Inspect does: the same
// entry, so a caller that renders only its handle, state and reason (and treats
// unknown as a failure) reads the same answer an inspection shows.
func (s *Store) Probe(ctx context.Context, handle string) (Entry, error) {
	return s.Inspect(ctx, handle)
}
