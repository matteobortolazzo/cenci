package babysit

// The host supervision record (#1739): one schema 1 file per (repository, PR) in
// <babysit state dir>/supervision/, written before the host `cenci babysit <pr>`
// spawns a supervisor and confirmed by the detached child once it holds the
// lock. A lock file, a pid without its start time or a copied receipt is never an
// owner; only a confirmed record naming a live process is.
//
// The store is a capacity.Store rooted at the subdirectory (so the *.json globs
// of BlocksCloseStrict and LiveSupervisors never see a record), and every
// transition is a read-modify-write under its flock. A record is read only after
// an Lstat shows a regular file owned by the uid with no group or other write bit,
// decodes strictly and matches the key it was filed under; anything else is
// errSupervisionUnreadable and is never rewritten, reset or deleted. A record is
// never deleted at all, so a generation only ever increases. Errors and reasons
// are fixed and path-free and never echo a stored value.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

// Typed, path-free errors. Detect them with errors.Is.
var (
	// errSupervisionUnreadable means the record, its directory or its file is not
	// trusted or does not decode strictly. It is never rewritten.
	errSupervisionUnreadable = errors.New("the supervision record is unreadable or untrusted")
	// errSupervisionStale means a transition named a generation, state or owner
	// the record no longer has (or there is no record to transition).
	errSupervisionStale = errors.New("the supervision record has moved on")
	// errSupervisionBusy means the store lock could not be taken in time, or a
	// lock-free read kept losing to a writer.
	errSupervisionBusy = errors.New("the supervision record is busy")
	// errSupervisionIO means any other read or write failure, or an unresolved
	// state directory.
	errSupervisionIO = errors.New("the supervision record could not be read or written")
	// errSupervisionInvalid means a caller passed a repo, PR, origin, identity or
	// reason that can never be stored.
	errSupervisionInvalid = errors.New("invalid supervision record argument")
)

const (
	supervisionSchema  = 1
	supervisionDirName = "supervision"
	// maxSupervisionBytes is capacity's read cap (its unexported maxFileBytes): a
	// longer record would be refused by every later read, so write refuses it.
	maxSupervisionBytes = 4096
	maxReasonBytes      = 256
	maxStartBytes       = 20
	// maxPR keeps the PR number a short positive int.
	maxPR = 1_000_000_000
)

// The five record states. The set is closed: decoding refuses anything else.
// supStale (below) is not one of them.
const (
	// supRequested: the arming parent wrote its intent; no child owns the PR yet.
	supRequested = "requested"
	// supPending: the parent's bounded wait ended without a confirmation; the
	// child may still confirm the same generation.
	supPending = "pending"
	// supConfirmed: the detached child holds the lock and recorded itself as owner.
	supConfirmed = "confirmed"
	// supRefused: the arm will not start a supervisor; Reason says why.
	supRefused = "refused"
	// supStopped: the supervision ended (stop or a terminal PR); terminal.
	supStopped = "stopped"
)

// supStale is the state status reports for a requested, pending or confirmed record
// whose process is gone or whose arming grace has expired. It is reported only:
// never stored and never decoded, so validSupervision still refuses it.
const supStale = "stale"

// The fixed, path-free reasons status gives a stale record, one per stored state.
const (
	staleConfirmedReason = "owner no longer running"
	staleRequestedReason = "requester gone or arming grace expired"
	stalePendingReason   = "child no longer running"
)

// armVerdict is request's classification of the existing record.
type armVerdict int

const (
	// verdictFresh: request wrote a new requested record; the caller may spawn.
	verdictFresh armVerdict = iota + 1
	// verdictDuplicate: a confirmed, live owner exists; nothing was written.
	verdictDuplicate
	// verdictInFlight: another arm is under way; nothing was written.
	verdictInFlight
	// verdictStopped: the launch record of this child's arm was stopped before the
	// child adopted it (#2023); nothing was written and the child must not start a
	// supervisor.
	verdictStopped
)

var (
	// supervisionProbe is the process probe behind every liveness decision
	// (probeSupervision in production): start time and aliveness. It is
	// capacity.ProbeProcess, plus a bounded `ps` start read on a host with no procfs
	// (macOS), where the base probe reads no start (#1987).
	supervisionProbe = probeSupervision
	// supervisionBaseProbe is the probe probeSupervision wraps (#1987). The wrapper lives in
	// this package, not in capacity: the launch watchdog polls capacity.ProbeProcess twice a
	// second and must never run `ps`.
	supervisionBaseProbe = capacity.ProbeProcess
	// supervisionUID is the uid a record file must be owned by; tests replace it
	// to make a record foreign-owned without a chown.
	supervisionUID = os.Getuid
	// supervisionNow is the clock for UpdatedAt and the in-flight grace window.
	supervisionNow = time.Now

	repoKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,39}/[A-Za-z0-9_.-]{1,100}$`)
	startPattern   = regexp.MustCompile(`^[0-9]*$`)
	originPattern  = regexp.MustCompile(`^(launch:[0-9a-f]{64}|process:[0-9]+:[0-9]*)$`)

	supervisionKeys = []string{
		"schema", "repo", "pr", "generation", "state", "origin",
		"requester", "child", "owner", "reason", "updatedAt",
	}
	procKeys = []string{"pid", "start"}
)

// probeSupervision is the Darwin start-identity wrapper over supervisionBaseProbe (#1987).
// Its answer is the base probe's unchanged unless the pid is alive, the base read no start
// and procfs is unavailable; only then is the start read from one bounded `ps` as Unix
// seconds. A failed read leaves the start empty and the pid alive, so liveness falls back to
// the pid alone. A gone pid and a host where procfs is readable never run `ps`.
func probeSupervision(pid int) (string, bool) {
	start, alive := supervisionBaseProbe(pid)
	if !alive || start != "" || procfsAvailable() {
		return start, alive
	}
	return psStartTime(pid), alive
}

// procID names a process by pid and /proc start time, so a reused pid is not the
// process that was recorded. The zero value is "no process".
type procID struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// supervisionRecord is the schema 1 record file. Requester is the arming parent,
// Child the process it spawned and Owner the process that confirmed; Origin is
// the originating run (originOf).
type supervisionRecord struct {
	Schema     int       `json:"schema"`
	Repo       string    `json:"repo"`
	PR         int       `json:"pr"`
	Generation int64     `json:"generation"`
	State      string    `json:"state"`
	Origin     string    `json:"origin"`
	Requester  procID    `json:"requester"`
	Child      procID    `json:"child"`
	Owner      procID    `json:"owner"`
	Reason     string    `json:"reason"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// supervisionStore is the <state dir>/supervision directory.
type supervisionStore struct {
	dir   string
	store *capacity.Store
	// armed is the generation the daemon marked this arming child with (#2023),
	// 0 for every other caller.
	armed int64
}

// openSupervision returns the store under stateDir. An empty stateDir makes every
// operation fail with errSupervisionIO.
func openSupervision(stateDir string) *supervisionStore {
	dir := ""
	if stateDir != "" {
		dir = filepath.Join(stateDir, supervisionDirName)
	}
	return &supervisionStore{dir: dir, store: capacity.NewStore(dir)}
}

// originOf is the originating run: the SHA-256 of the launch ID when there is
// one, else the invoking process's pid and start time. The launch ID itself is a
// bearer value and is never stored.
func originOf(launchID string, self procID) string {
	if launchID != "" {
		sum := sha256.Sum256([]byte(launchID))
		return "launch:" + hex.EncodeToString(sum[:])
	}
	return "process:" + strconv.Itoa(self.PID) + ":" + self.Start
}

// liveOwner reports whether rec names a live supervisor: confirmed, and its owner
// process is neither gone nor reused by an unrelated process. A lock file, a
// pending or requested record or a pid with a different start time is never one.
func liveOwner(rec supervisionRecord) bool {
	return rec.State == supConfirmed && !capacity.ProcessGone(supervisionProbe, rec.Owner.PID, rec.Owner.Start)
}

// inFlight reports whether another arm is under way: requested with a live
// requester inside armingLivenessGrace, or pending with a live child. Every other
// record that is not a live owner is superseded.
func inFlight(rec supervisionRecord) bool {
	switch rec.State {
	case supRequested:
		return supervisionNow().Sub(rec.UpdatedAt) < armingLivenessGrace &&
			!capacity.ProcessGone(supervisionProbe, rec.Requester.PID, rec.Requester.Start)
	case supPending:
		return !capacity.ProcessGone(supervisionProbe, rec.Child.PID, rec.Child.Start)
	}
	return false
}

// reportedSupervision is the state and reason status reports for rec, applying the
// liveness rules Arm uses: a confirmed record that is not a live owner, and a
// requested or pending one that is not in flight, read supStale with a fixed
// reason and stale true. Every other record, refused, stopped included, is
// reported as stored and is never probed. It reads the record and writes nothing.
func reportedSupervision(rec supervisionRecord) (state, reason string, stale bool) {
	switch {
	case rec.State == supConfirmed && !liveOwner(rec):
		return supStale, staleConfirmedReason, true
	case rec.State == supRequested && !inFlight(rec):
		return supStale, staleRequestedReason, true
	case rec.State == supPending && !inFlight(rec):
		return supStale, stalePendingReason, true
	}
	return rec.State, rec.Reason, false
}

// daemonRecord reports whether rec is the record the daemon wrote for a forwarded
// arm and parent is the daemon that wrote it (#1786): requested, requested by that
// very process (pid and start time, so a reused pid is not it), from a launch origin
// (a host arm's process origin is never the daemon's) and still inside the arming
// grace. A zero parent (no pid) matches nothing. Where procfs is unavailable (macOS) the
// start is the bounded `ps` start time (probeSupervision), so both sides carry the same
// start; where that read fails both carry an empty start and the pid alone identifies the
// parent, as capacity.ProcessGone judges liveness. A start time on one side only never
// matches, so a daemon's record is never taken by a child that read none.
// The caller holds the store lock.
func daemonRecord(rec supervisionRecord, parent procID) bool {
	return parent.PID > 0 &&
		rec.State == supRequested && rec.Requester == parent &&
		strings.HasPrefix(rec.Origin, "launch:") &&
		supervisionNow().Sub(rec.UpdatedAt) < armingLivenessGrace
}

// awaitingDaemonChild reports whether rec is the parent's daemon record and the
// daemon has not recorded the child it started yet (#1888): the one state in which
// the arming child re-reads for adoptionChildWait. A record that names any child,
// this process or another, is never waited on.
func awaitingDaemonChild(rec supervisionRecord, parent procID) bool {
	return daemonRecord(rec, parent) && rec.Child == procID{}
}

// adoptable reports whether rec is the daemon's forwarded-arm record and self, the
// adopting process, is the child the daemon started (#1888): the daemon's record
// (daemonRecord) whose child is self, pid and start time. A record that names no
// child, another process, or this pid with a start time on one side only is never
// adopted, so the daemon never answers confirmed for a supervisor it did not start
// for that request. The caller holds the store lock.
func adoptable(rec supervisionRecord, parent, self procID) bool {
	return self.PID > 0 && daemonRecord(rec, parent) && rec.Child == self
}

// request is requestAdopting for a caller whose parent is never the daemon: the
// host arm and every classification that must not adopt.
func (s *supervisionStore) request(repo, pr, origin string, requester procID) (armVerdict, supervisionRecord, error) {
	return s.requestAdopting(repo, pr, origin, requester, procID{})
}

// requestAdopting classifies the key's record under the store lock. With no
// record, or a record that is neither a live owner nor an arm in flight, it writes
// a new requested record (generation 1, or the old generation plus one) naming
// requester and returns verdictFresh; only then may the caller spawn. A live
// confirmed owner is verdictDuplicate and an arm in flight is verdictInFlight;
// both write nothing and return the record read. An unreadable record is
// errSupervisionUnreadable and is left untouched.
//
// A record the daemon wrote for a forwarded arm is taken over by the child it
// started instead of being written again (#1786, #1888): when adoptable holds, it
// keeps its generation and origin and names requester, the arming child, as its
// requester, and the verdict is verdictFresh. The record must name requester as its
// child, which the daemon wrote right after it started the process, so only the
// child the daemon started can take it over; a record that names no child yet or
// another process is verdictInFlight, like any other arm in flight. parent is the
// child's own parent process, never a value read from the environment, and the
// adoption happens only once: after it the requester is the child, not parent.
//
// A record `cenci babysit stop` ended (#2023) is verdictStopped with no write, so
// the stopped arm never starts a supervisor, when it is stopped at or past the
// generation the daemon marked this child with (armed), whatever it names, or has
// a launch origin and is still requested by parent or names requester as its
// child. The daemon may not have recorded the child yet, and the child may have
// been reparented or be unable to read its parent's start. A host arm has no
// marker, and a new forwarded arm is written by the daemon itself, so neither is
// blocked.
func (s *supervisionStore) requestAdopting(repo, pr, origin string, requester, parent procID) (armVerdict, supervisionRecord, error) {
	name, n, err := supervisionKey(repo, pr)
	if err != nil || !originPattern.MatchString(origin) || !validProc(requester) || requester.PID <= 0 {
		return 0, supervisionRecord{}, errSupervisionInvalid
	}
	var (
		verdict armVerdict
		out     supervisionRecord
	)
	err = s.store.WithLock(func() error {
		rec, exists, err := s.readRecord(name, repo, n)
		if err != nil {
			return err
		}
		gen := int64(1)
		if exists {
			switch {
			case liveOwner(rec):
				verdict, out = verdictDuplicate, rec
				return nil
			case adoptable(rec, parent, requester):
				rec.Requester, rec.UpdatedAt = requester, supervisionNow().UTC()
				if err := s.write(name, rec); err != nil {
					return err
				}
				verdict, out = verdictFresh, rec
				return nil
			case inFlight(rec):
				verdict, out = verdictInFlight, rec
				return nil
			case rec.State == supStopped && ((s.armed > 0 && rec.Generation >= s.armed) ||
				(strings.HasPrefix(rec.Origin, "launch:") &&
					((parent.PID > 0 && rec.Requester == parent) || rec.Child == requester))):
				verdict, out = verdictStopped, rec
				return nil
			}
			gen = rec.Generation + 1
		}
		next := supervisionRecord{
			Schema: supervisionSchema, Repo: repo, PR: n, Generation: gen, State: supRequested,
			Origin: origin, Requester: requester, UpdatedAt: supervisionNow().UTC(),
		}
		if err := s.write(name, next); err != nil {
			return err
		}
		verdict, out = verdictFresh, next
		return nil
	})
	if err != nil {
		return 0, supervisionRecord{}, mapSupervisionErr(err)
	}
	return verdict, out, nil
}

// spawned records the child the requester started. The record stays requested;
// the child may have confirmed before this write, which is a no-op for the same
// process.
func (s *supervisionStore) spawned(repo, pr string, gen int64, child procID) error {
	if !validProc(child) {
		return errSupervisionInvalid
	}
	return s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		switch {
		case rec.State == supRequested:
			rec.Child = child
			return true, nil
		case rec.State == supConfirmed && rec.Owner == child:
			return false, nil
		}
		return false, errSupervisionStale
	})
}

// confirm records owner, the process that now holds the lock, as the supervisor.
// It moves a requested or pending record of generation gen to confirmed; the same
// owner confirming again is a no-op. A refused or stopped record, another owner
// or another generation is errSupervisionStale: a stale receipt never replaces a
// newer owner and a stopped record never becomes confirmed again.
func (s *supervisionStore) confirm(repo, pr string, gen int64, owner procID) error {
	if !validProc(owner) || owner.PID <= 0 {
		return errSupervisionInvalid
	}
	return s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		switch {
		case rec.State == supRequested || rec.State == supPending:
			rec.State, rec.Owner = supConfirmed, owner
			return true, nil
		case rec.State == supConfirmed && rec.Owner == owner:
			return false, nil
		}
		return false, errSupervisionStale
	})
}

// markPending records that the parent's bounded wait ended without a
// confirmation. Only a requested record becomes pending (pending again is a
// no-op); a record the child confirmed meanwhile is errSupervisionStale and the
// caller re-reads it.
func (s *supervisionStore) markPending(repo, pr string, gen int64) error {
	return s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		switch rec.State {
		case supRequested:
			rec.State = supPending
			return true, nil
		case supPending:
			return false, nil
		}
		return false, errSupervisionStale
	})
}

// refuse records that the arm will not start a supervisor. Only a requested or
// pending record can be refused; reason must be fixed and path-free.
func (s *supervisionStore) refuse(repo, pr string, gen int64, reason string) error {
	if !validReason(reason) || reason == "" {
		return errSupervisionInvalid
	}
	return s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		if rec.State != supRequested && rec.State != supPending {
			return false, errSupervisionStale
		}
		rec.State, rec.Reason = supRefused, reason
		return true, nil
	})
}

// stop ends the supervision of one named generation. With owner nil (recovery's
// merged or closed PR) any requested, pending or confirmed record of generation
// gen becomes stopped; with owner set (the child on a terminal PR) the record must
// be confirmed to that very owner. A stopped record stays stopped (no-op) and a
// refused one is errSupervisionStale. `cenci babysit stop` uses stopCurrent.
func (s *supervisionStore) stop(repo, pr string, gen int64, owner *procID) error {
	if owner != nil && (!validProc(*owner) || owner.PID <= 0) {
		return errSupervisionInvalid
	}
	return s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		if rec.State == supStopped {
			return false, nil
		}
		if rec.State == supRefused {
			return false, errSupervisionStale
		}
		if owner != nil && (rec.State != supConfirmed || rec.Owner != *owner) {
			return false, errSupervisionStale
		}
		rec.State = supStopped
		return true, nil
	})
}

// stopCurrent is the host stop's one locked step (#2023): it reads whatever
// generation is current, lets check refuse, and marks a requested, pending or
// confirmed record stopped, returning it with the owner recorded at that instant.
// A stopped or refused record is returned unwritten. With no record it returns
// exists false and creates nothing; an unreadable one is errSupervisionUnreadable
// and is left untouched. An error from check is returned as it is, with nothing
// written; after any other error the record returned proves nothing.
func (s *supervisionStore) stopCurrent(repo, pr string, check func(supervisionRecord) error) (supervisionRecord, bool, error) {
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return supervisionRecord{}, false, err
	}
	// Lock-free first: taking the lock creates the store, and reading does not.
	if _, exists, err := s.readRecord(name, repo, n); err != nil || !exists {
		return supervisionRecord{}, false, mapSupervisionErr(err)
	}
	var (
		rec      supervisionRecord
		exists   bool
		checkErr error
	)
	err = s.store.WithLock(func() error {
		var err error
		rec, exists, err = s.readRecord(name, repo, n)
		if err != nil || !exists {
			return err
		}
		if check != nil {
			if checkErr = check(rec); checkErr != nil {
				return nil
			}
		}
		if rec.State != supRequested && rec.State != supPending && rec.State != supConfirmed {
			return nil
		}
		rec.State, rec.UpdatedAt = supStopped, supervisionNow().UTC()
		return s.write(name, rec)
	})
	if checkErr != nil {
		return rec, exists, checkErr
	}
	return rec, exists, mapSupervisionErr(err)
}

// claimRecovery is the recovery claim (#1848): when the key's record still carries
// generation gen, it writes a requested record at gen+1 with a process origin naming
// requester, the claiming process, and returns it; only then may the caller start a
// supervisor. A stopped or refused record, a live owner, an arm in flight, a moved-on
// generation or no record is errSupervisionStale and writes nothing, so an explicit
// stop always beats a claim.
func (s *supervisionStore) claimRecovery(repo, pr string, gen int64, requester procID) (supervisionRecord, error) {
	if !validProc(requester) || requester.PID <= 0 {
		return supervisionRecord{}, errSupervisionInvalid
	}
	var claimed supervisionRecord
	err := s.transition(repo, pr, gen, func(rec *supervisionRecord) (bool, error) {
		if rec.State == supStopped || rec.State == supRefused || liveOwner(*rec) || inFlight(*rec) {
			return false, errSupervisionStale
		}
		rec.Generation++
		rec.State, rec.Origin, rec.Requester = supRequested, originOf("", requester), requester
		rec.Child, rec.Owner, rec.Reason = procID{}, procID{}, ""
		rec.UpdatedAt = supervisionNow().UTC()
		claimed = *rec
		return true, nil
	})
	if err != nil {
		return supervisionRecord{}, err
	}
	return claimed, nil
}

// read returns the key's record without taking the lock or creating anything:
// (zero, false, nil) when there is none.
func (s *supervisionStore) read(repo, pr string) (supervisionRecord, bool, error) {
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return supervisionRecord{}, false, err
	}
	rec, exists, err := s.readRecord(name, repo, n)
	if err != nil {
		return supervisionRecord{}, false, mapSupervisionErr(err)
	}
	return rec, exists, nil
}

// transition runs fn on the key's record under the store lock when its
// generation is gen. fn reports whether the (mutated) record must be written;
// the write refreshes UpdatedAt. No record, another generation or a rejected
// state or owner is errSupervisionStale and writes nothing.
func (s *supervisionStore) transition(repo, pr string, gen int64, fn func(rec *supervisionRecord) (write bool, err error)) error {
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return err
	}
	return mapSupervisionErr(s.store.WithLock(func() error {
		rec, exists, err := s.readRecord(name, repo, n)
		if err != nil {
			return err
		}
		if !exists || rec.Generation != gen {
			return errSupervisionStale
		}
		write, err := fn(&rec)
		if err != nil || !write {
			return err
		}
		rec.UpdatedAt = supervisionNow().UTC()
		return s.write(name, rec)
	}))
}

// readRecord returns the key's record. The file must be a regular file owned by
// the uid with no group or other write bit before it is opened, must decode
// strictly and must carry the repo and PR it is filed under; anything else is
// errSupervisionUnreadable. An absent store or file is (zero, false, nil).
func (s *supervisionStore) readRecord(name, repo string, pr int) (supervisionRecord, bool, error) {
	return s.readRecordWith(name, repo, pr, decodeSupervision)
}

// readRecordWith keeps the file trust and identity checks common to normal
// reads and the stricter decoder used for an idle handoff.
func (s *supervisionStore) readRecordWith(name, repo string, pr int, decode func([]byte) (supervisionRecord, error)) (supervisionRecord, bool, error) {
	if s.dir == "" {
		return supervisionRecord{}, false, errSupervisionIO
	}
	if !trustedFile(filepath.Join(s.dir, name)) {
		return supervisionRecord{}, false, errSupervisionUnreadable
	}
	data, exists, err := s.store.ReadFile(name)
	if err != nil {
		return supervisionRecord{}, false, err
	}
	if !exists {
		return supervisionRecord{}, false, nil
	}
	rec, err := decode(data)
	if err != nil {
		return supervisionRecord{}, false, err
	}
	if rec.Repo != repo || rec.PR != pr {
		return supervisionRecord{}, false, errSupervisionUnreadable
	}
	return rec, true, nil
}

// trustedFile reports whether path is absent or a regular file owned by the uid with
// no group or other write bit: the check made before a supervision record or a
// recovery attempt file is opened.
func trustedFile(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode().IsRegular() && ok && int(st.Uid) == supervisionUID() && info.Mode().Perm()&0o022 == 0
}

// write validates rec and replaces the key's file with it.
func (s *supervisionStore) write(name string, rec supervisionRecord) error {
	if !validSupervision(rec) {
		return errSupervisionInvalid
	}
	data, err := json.Marshal(rec)
	if err != nil || len(data) > maxSupervisionBytes {
		return errSupervisionIO
	}
	return s.store.WriteFile(name, data)
}

// decodeSupervision reads schema first, then requires exactly the
// supervisionKeys key set (and procKeys inside each process) with no null, a
// DisallowUnknownFields decode and a valid record. The key sets are checked on
// the key set, not on occurrences: a repeated key collapses in that set and
// encoding/json keeps the last value, so the full record is validated afterwards
// as well.
func decodeSupervision(data []byte) (supervisionRecord, error) {
	var probe struct {
		Schema *int `json:"schema"`
	}
	if json.Unmarshal(data, &probe) != nil || probe.Schema == nil || *probe.Schema != supervisionSchema {
		return supervisionRecord{}, errSupervisionUnreadable
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || !hasExactKeys(raw, supervisionKeys) {
		return supervisionRecord{}, errSupervisionUnreadable
	}
	for _, key := range []string{"requester", "child", "owner"} {
		var inner map[string]json.RawMessage
		if json.Unmarshal(raw[key], &inner) != nil || !hasExactKeys(inner, procKeys) {
			return supervisionRecord{}, errSupervisionUnreadable
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec supervisionRecord
	if dec.Decode(&rec) != nil || dec.Decode(&struct{}{}) != io.EOF || !validSupervision(rec) {
		return supervisionRecord{}, errSupervisionUnreadable
	}
	return rec, nil
}

// hasExactKeys reports whether raw holds exactly keys, none of them null.
func hasExactKeys(raw map[string]json.RawMessage, keys []string) bool {
	if len(raw) != len(keys) {
		return false
	}
	for _, key := range keys {
		if v, ok := raw[key]; !ok || string(v) == "null" {
			return false
		}
	}
	return true
}

// validSupervision is the closed-set and per-state check run on every read and
// before every write. The state set is closed: any other state is invalid.
func validSupervision(r supervisionRecord) bool {
	if r.Schema != supervisionSchema || !repoKeyPattern.MatchString(r.Repo) || r.PR <= 0 || r.PR >= maxPR ||
		r.Generation < 1 || !originPattern.MatchString(r.Origin) || r.UpdatedAt.IsZero() ||
		!validProc(r.Requester) || r.Requester.PID <= 0 || !validProc(r.Child) || !validProc(r.Owner) ||
		!validReason(r.Reason) {
		return false
	}
	switch r.State {
	case supRequested, supPending:
		return r.Owner == procID{} && r.Reason == ""
	case supConfirmed:
		return r.Owner.PID > 0 && r.Reason == ""
	case supRefused:
		return r.Owner == procID{} && r.Reason != ""
	case supStopped:
		return r.Reason == ""
	}
	return false
}

// validProc accepts the zero value (no process) or a pid with a bounded decimal
// start time.
func validProc(p procID) bool {
	return p.PID >= 0 && len(p.Start) <= maxStartBytes && startPattern.MatchString(p.Start) && (p.PID > 0 || p.Start == "")
}

// validReason accepts the empty string or a bounded text with no control or
// non-graphic character, so a reason can never shift a log or status line.
func validReason(reason string) bool {
	if len(reason) > maxReasonBytes {
		return false
	}
	for _, r := range reason {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// supervisionKey validates repo and pr and returns the file name, which mirrors
// statePath (<sha256(repo)[:6]>-<pr>.json), and the PR number.
func supervisionKey(repo, pr string) (name string, n int, err error) {
	n, convErr := strconv.Atoi(pr)
	if convErr != nil || n <= 0 || n >= maxPR || strconv.Itoa(n) != pr || !repoKeyPattern.MatchString(repo) {
		return "", 0, errSupervisionInvalid
	}
	return statePath("", repo, pr), n, nil
}

// ErrSupervisionUnreadable is what RequestForwarded returns for a record that is
// not trusted or does not decode: the daemon refuses the arm, starts no process and
// never rewrites the file. Detect it with errors.Is.
var ErrSupervisionUnreadable = errSupervisionUnreadable

// ForwardedVerdict is what RequestForwarded found for a forwarded arm.
type ForwardedVerdict int

const (
	// ForwardedFresh: a new requested record was written; the daemon may spawn.
	ForwardedFresh ForwardedVerdict = iota + 1
	// ForwardedDuplicate: a live confirmed owner already supervises the PR.
	ForwardedDuplicate
	// ForwardedInFlight: another arm of the PR is under way; nothing was written.
	ForwardedInFlight
)

// ForwardedArm names the supervision record generation a forwarded arm owns
// (#1786). The daemon makes it with RequestForwarded and hands it to the other
// forwarded calls; it carries no path and no launch ID.
type ForwardedArm struct {
	Repo       string
	PR         string
	Generation int64
	Verdict    ForwardedVerdict

	dir       string
	requester procID
}

// RequestForwarded writes the requested record of a forwarded arm before any
// process is started, as the daemon: requester is this process and there is no
// parent to adopt through. launchID is the request's bearer launch ID; only its
// SHA-256 fingerprint is stored. The state directory is created and hardened as
// the host arm does. A duplicate or an arm in flight writes nothing and is reported
// through the verdict; an unreadable record is ErrSupervisionUnreadable, any other
// failure a path-free error, and none of them starts or implies a process.
func RequestForwarded(repo, pr, launchID string) (ForwardedArm, error) {
	if _, _, err := supervisionKey(repo, pr); err != nil || launchID == "" {
		return ForwardedArm{}, errSupervisionInvalid
	}
	dir, err := stateDir("")
	if err != nil {
		return ForwardedArm{}, errSupervisionIO
	}
	if os.MkdirAll(dir, 0o700) != nil || os.Chmod(dir, 0o700) != nil {
		return ForwardedArm{}, errSupervisionIO
	}
	self := selfProc()
	verdict, rec, err := openSupervision(dir).request(repo, pr, originOf(launchID, self), self)
	if err != nil {
		return ForwardedArm{}, err
	}
	arm := ForwardedArm{Repo: repo, PR: pr, Generation: rec.Generation, dir: dir, requester: self}
	switch verdict {
	case verdictFresh:
		arm.Verdict = ForwardedFresh
	case verdictDuplicate:
		arm.Verdict = ForwardedDuplicate
	case verdictInFlight:
		arm.Verdict = ForwardedInFlight
	default:
		return ForwardedArm{}, errSupervisionInvalid
	}
	return arm, nil
}

// ChildEnv is the environment entries the daemon adds to the arming child it starts
// for arm: the generation, so a stop of it is final for that child (#2023), and the
// repository the daemon verified, which the child uses without looking one up
// (#2111).
func (arm ForwardedArm) ChildEnv() []string {
	return []string{
		envArmGeneration + "=" + strconv.FormatInt(arm.Generation, 10),
		envArmRepo + "=" + arm.Repo,
	}
}

// ForwardedWait is AwaitForwarded's verdict. The set is closed, and only
// ForwardedConfirmed is a success: every record anomaly is its own refusal-class
// value, never confirmed.
type ForwardedWait int

const (
	// ForwardedConfirmed: the record shows a live owner at this generation.
	ForwardedConfirmed ForwardedWait = iota + 1
	// ForwardedPending: the budget (or the child's life) ended with the record
	// still requested or pending; the child may yet confirm the same generation.
	ForwardedPending
	// ForwardedRefused: the record is refused; the stored reason is returned.
	ForwardedRefused
	// ForwardedUnreadable: the record is not trusted or does not decode.
	ForwardedUnreadable
	// ForwardedUnavailable: the record could not be read for any other reason.
	ForwardedUnavailable
	// ForwardedMoved: the record is gone or is another generation.
	ForwardedMoved
	// ForwardedStopped: the record is stopped, with or without an owner.
	ForwardedStopped
	// ForwardedOwnerNotLive: the record is confirmed but its owner is gone.
	ForwardedOwnerNotLive
)

// AwaitForwarded polls the arm's record lock-free, every supervisionPoll, until it
// settles, ctx ends or exited closes (the daemon closes it after the reaper's
// RefuseForwardedOnExit, so the poll after it sees any refusal). A busy store keeps
// the poll going. Only a confirmed record with a live owner is ForwardedConfirmed;
// a stopped record is never confirmed, even one that was. The second result is the
// stored reason, set for ForwardedRefused only. It never writes the record, and
// when ctx or exited ends the wait the last poll still decides the answer.
func AwaitForwarded(ctx context.Context, arm ForwardedArm, exited <-chan struct{}) (ForwardedWait, string) {
	sup := openSupervision(arm.dir)
	poll := func() (ForwardedWait, string, bool) {
		rec, exists, err := sup.read(arm.Repo, arm.PR)
		switch {
		case errors.Is(err, errSupervisionBusy):
			return 0, "", false
		case errors.Is(err, errSupervisionUnreadable):
			return ForwardedUnreadable, "", true
		case err != nil:
			return ForwardedUnavailable, "", true
		case !exists || rec.Generation != arm.Generation:
			return ForwardedMoved, "", true
		}
		switch rec.State {
		case supStopped:
			return ForwardedStopped, "", true
		case supRefused:
			return ForwardedRefused, rec.Reason, true
		case supConfirmed:
			if liveOwner(rec) {
				return ForwardedConfirmed, "", true
			}
			return ForwardedOwnerNotLive, "", true
		}
		return 0, "", false
	}
	ticker := time.NewTicker(supervisionPoll)
	defer ticker.Stop()
	for {
		if w, reason, done := poll(); done {
			return w, reason
		}
		select {
		case <-exited:
		case <-ctx.Done():
		case <-ticker.C:
			continue
		}
		if w, reason, done := poll(); done {
			return w, reason
		}
		return ForwardedPending, ""
	}
}

// ForwardedSpawned records the child the daemon started for the arm (#1888): pid and
// the start time the supervision probe reads for it, written into the record's child
// once, right after the start and before the daemon waits. Only a requested record
// of the arm's own generation takes it, and adoptable then accepts that child alone.
// Any other state (a confirmed record included, unlike spawned) or another generation
// is errSupervisionStale and writes nothing, a pid that is not positive is
// errSupervisionInvalid, and every error is this package's own path-free sentinel.
// A child that already exited is recorded as the probe reads it (an empty start when
// the pid is gone) and the record stays requested by the daemon, so the reaper still
// refuses it as not adopted.
func ForwardedSpawned(arm ForwardedArm, pid int) error {
	if pid <= 0 {
		return errSupervisionInvalid
	}
	child := procOf(pid)
	return openSupervision(arm.dir).transition(arm.Repo, arm.PR, arm.Generation, func(rec *supervisionRecord) (bool, error) {
		if rec.State != supRequested {
			return false, errSupervisionStale
		}
		rec.Child = child
		return true, nil
	})
}

// RefuseForwarded refuses the arm's record with reason (a fixed, path-free text)
// after the daemon failed to start the child, so the record never reads as an arm in
// flight. Only a requested or pending record of the arm's own generation is
// refused; anything else is an error and leaves the record as it was.
func RefuseForwarded(arm ForwardedArm, reason string) error {
	return openSupervision(arm.dir).refuse(arm.Repo, arm.PR, arm.Generation, reason)
}

// RefuseForwardedOnExit is the reaper's one write after the spawned child exited
// (#1786), and reports whether it refused. Under the store lock, for the arm's own
// generation only, it refuses:
//   - a requested record still requested by the daemon (the child never adopted it),
//     with notAdopted: this includes one that names the child the daemon started
//     (ForwardedSpawned) when that child exited without taking it over;
//   - a requested record whose adopted requester and recorded child are both gone,
//     with exited (an adopted record always names the adopting child, so its gone
//     requester is normally that child itself);
//   - a pending record whose child is gone (or never recorded), with exited.
//
// Every other record (confirmed, refused, stopped, a live requester or child) is
// left exactly as it was, and a record that is gone or is another generation has
// nothing to refuse: both are (false, nil). A refusal that could not be written (the
// record is unreadable, the store is busy or an I/O error) is (false, err) with the
// record untouched, err being this package's own path-free error, so the caller can
// say the arm will sit requested until its grace ends. Both reasons must be fixed,
// non-empty, path-free texts; otherwise nothing is written and err is
// errSupervisionInvalid.
func RefuseForwardedOnExit(arm ForwardedArm, notAdopted, exited string) (bool, error) {
	if notAdopted == "" || exited == "" || !validReason(notAdopted) || !validReason(exited) {
		return false, errSupervisionInvalid
	}
	gone := func(p procID) bool { return capacity.ProcessGone(supervisionProbe, p.PID, p.Start) }
	refused := false
	err := openSupervision(arm.dir).transition(arm.Repo, arm.PR, arm.Generation, func(rec *supervisionRecord) (bool, error) {
		reason := ""
		switch {
		case rec.State == supRequested && rec.Requester == arm.requester:
			reason = notAdopted
		case rec.State == supRequested && gone(rec.Requester) && gone(rec.Child):
			reason = exited
		case rec.State == supPending && gone(rec.Child):
			reason = exited
		default:
			return false, nil
		}
		rec.State, rec.Reason = supRefused, reason
		refused = true
		return true, nil
	})
	switch {
	case errors.Is(err, errSupervisionStale):
		return false, nil
	case err != nil:
		return false, err
	}
	return refused, nil
}

// mapSupervisionErr turns a capacity store error into this package's path-free
// error; this package's own errors pass through.
func mapSupervisionErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, capacity.ErrUntrusted), errors.Is(err, capacity.ErrNotRegular),
		errors.Is(err, capacity.ErrCorrupt), errors.Is(err, capacity.ErrUnknownSchema):
		return errSupervisionUnreadable
	case errors.Is(err, capacity.ErrLockUnavailable), errors.Is(err, capacity.ErrRaced):
		return errSupervisionBusy
	}
	for _, own := range []error{errSupervisionUnreadable, errSupervisionStale, errSupervisionBusy, errSupervisionInvalid} {
		if errors.Is(err, own) {
			return own
		}
	}
	return errSupervisionIO
}
