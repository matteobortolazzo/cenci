package babysit

// The recovery attempt store (#1848): one schema 1 file per (repository, PR) in
// <babysit state dir>/supervision-recovery/ holding the launches recovery has
// consumed and the earliest time the next may start. It survives a daemon restart,
// so a PR whose supervisor keeps dying is bounded rather than retried forever.
//
// The store is a capacity.Store rooted at the subdirectory (so the *.json globs of
// BlocksCloseStrict and LiveSupervisors never see a file) and follows the
// supervision record's trust rules: a file is read only after an Lstat shows a
// regular file owned by the uid with no group or other write bit, decodes strictly
// and matches the key it was filed under. Anything else is
// errRecoveryBudgetUnreadable, is never rewritten, reset or deleted, and blocks only
// that PR. A count is reset to 0, never deleted. Errors are fixed and path-free.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
)

var (
	// errRecoveryBudgetUnreadable means a budget file or its directory is not
	// trusted or does not decode strictly. It is never rewritten.
	errRecoveryBudgetUnreadable = errors.New("recovery budget unreadable")
	// errRecoveryBudgetBusy means the store lock could not be taken in time, or a
	// lock-free read kept losing to a writer.
	errRecoveryBudgetBusy = errors.New("recovery budget busy")
	// errRecoveryBudgetIO means any other read or write failure.
	errRecoveryBudgetIO = errors.New("recovery budget could not be read or written")
	// errRecoveryBudgetExhausted means the PR has already spent its launches; record
	// writes nothing, so a caller that records before it starts never starts again.
	errRecoveryBudgetExhausted = errors.New("recovery attempts exhausted")
)

const (
	recoveryBudgetSchema  = 1
	recoveryBudgetDirName = "supervision-recovery"
	// maxRecoveryLaunches is how many launches recovery may start for one PR (#1740,
	// #1849 P10) before record refuses.
	maxRecoveryLaunches = 3
	// maxRecoveryAttempts bounds a stored count a reader accepts.
	maxRecoveryAttempts = 1000
)

var recoveryBudgetKeys = []string{"schema", "repo", "pr", "attempts", "nextRetryAt"}

// recoveryAttempts is one PR's persisted recovery attempts: the launches consumed and
// the earliest time the next one may start.
type recoveryAttempts struct {
	Attempts    int
	NextRetryAt time.Time
}

// recoveryBudgetFile is the schema 1 attempt file.
type recoveryBudgetFile struct {
	Schema      int       `json:"schema"`
	Repo        string    `json:"repo"`
	PR          int       `json:"pr"`
	Attempts    int       `json:"attempts"`
	NextRetryAt time.Time `json:"nextRetryAt"`
}

// recoveryBudgetStore is the <state dir>/supervision-recovery directory.
type recoveryBudgetStore struct {
	dir   string
	store *capacity.Store
}

// openRecoveryBudget returns the store under stateDir. An empty stateDir makes every
// operation fail with errRecoveryBudgetIO.
func openRecoveryBudget(stateDir string) *recoveryBudgetStore {
	dir := ""
	if stateDir != "" {
		dir = filepath.Join(stateDir, recoveryBudgetDirName)
	}
	return &recoveryBudgetStore{dir: dir, store: capacity.NewStore(dir)}
}

// read returns the key's attempts without taking the lock or creating anything: the
// zero value when the PR has none.
func (b *recoveryBudgetStore) read(repo, pr string) (recoveryAttempts, error) {
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return recoveryAttempts{}, err
	}
	a, err := b.load(name, repo, n)
	return a, mapRecoveryBudgetErr(err)
}

// record consumes one launch and stores next as the earliest time of the next one. Once
// maxRecoveryLaunches are spent it returns errRecoveryBudgetExhausted and writes
// nothing; read still reports the persisted count. A start that then spawns nothing
// gives the launch back with refund.
func (b *recoveryBudgetStore) record(repo, pr string, next time.Time) error {
	exhausted := false
	err := b.update(repo, pr, func(a recoveryAttempts) (recoveryAttempts, bool) {
		if a.Attempts >= maxRecoveryLaunches {
			exhausted = true
			return a, false
		}
		return recoveryAttempts{Attempts: a.Attempts + 1, NextRetryAt: next.UTC()}, true
	})
	if err == nil && exhausted {
		return errRecoveryBudgetExhausted
	}
	return err
}

// settle returns the key's attempts to 0, and clears the next-retry time, once rec,
// the key's supervision record, shows a live confirmed owner. Any other record, or
// another key's, and a file that is absent or already 0, change nothing.
func (b *recoveryBudgetStore) settle(repo, pr string, rec supervisionRecord) error {
	_, n, err := supervisionKey(repo, pr)
	if err != nil {
		return err
	}
	if rec.Repo != repo || rec.PR != n || !liveOwner(rec) {
		return nil
	}
	// A lock-free look first, so settling an absent file creates nothing.
	if a, err := b.read(repo, pr); err != nil || a.zero() {
		return err
	}
	return b.update(repo, pr, func(a recoveryAttempts) (recoveryAttempts, bool) {
		return recoveryAttempts{}, !a.zero()
	})
}

// refund gives back one attempt record consumed for a start that spawned nothing
// (#1934), never going below 0. The next-retry time record stored stays, so the retry
// is still spaced. A file that is absent or already at 0 is not touched (nothing is
// created), and an unreadable one is never rewritten.
func (b *recoveryBudgetStore) refund(repo, pr string) error {
	// A lock-free look first, so refunding an absent file creates nothing.
	if a, err := b.read(repo, pr); err != nil || a.Attempts == 0 {
		return err
	}
	return b.update(repo, pr, func(a recoveryAttempts) (recoveryAttempts, bool) {
		if a.Attempts == 0 {
			return a, false
		}
		return recoveryAttempts{Attempts: a.Attempts - 1, NextRetryAt: a.NextRetryAt}, true
	})
}

// zero reports whether a holds no attempt and no next-retry time.
func (a recoveryAttempts) zero() bool { return a.Attempts == 0 && a.NextRetryAt.IsZero() }

// update is one read-modify-write of the key's file under the store lock; fn reports
// whether its result must be written. An unreadable file is never written.
func (b *recoveryBudgetStore) update(repo, pr string, fn func(recoveryAttempts) (recoveryAttempts, bool)) error {
	name, n, err := supervisionKey(repo, pr)
	if err != nil {
		return err
	}
	return mapRecoveryBudgetErr(b.store.WithLock(func() error {
		a, err := b.load(name, repo, n)
		if err != nil {
			return err
		}
		next, write := fn(a)
		if !write {
			return nil
		}
		data, err := json.Marshal(recoveryBudgetFile{
			Schema: recoveryBudgetSchema, Repo: repo, PR: n, Attempts: next.Attempts, NextRetryAt: next.NextRetryAt,
		})
		if err != nil {
			return errRecoveryBudgetIO
		}
		return b.store.WriteFile(name, data)
	}))
}

// load returns the key's attempts: the Lstat trust check, then a bounded read and a
// strict decode. An absent store or file is the zero value.
func (b *recoveryBudgetStore) load(name, repo string, pr int) (recoveryAttempts, error) {
	if b.dir == "" {
		return recoveryAttempts{}, errRecoveryBudgetIO
	}
	if !trustedFile(filepath.Join(b.dir, name)) {
		return recoveryAttempts{}, errRecoveryBudgetUnreadable
	}
	data, exists, err := b.store.ReadFile(name)
	if err != nil || !exists {
		return recoveryAttempts{}, err
	}
	return decodeRecoveryBudget(data, repo, pr)
}

// decodeRecoveryBudget requires exactly the recoveryBudgetKeys key set with no null,
// a DisallowUnknownFields decode, schema 1, a bounded count and the repo and PR the
// file is filed under.
func decodeRecoveryBudget(data []byte, repo string, pr int) (recoveryAttempts, error) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || !hasExactKeys(raw, recoveryBudgetKeys) {
		return recoveryAttempts{}, errRecoveryBudgetUnreadable
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f recoveryBudgetFile
	if dec.Decode(&f) != nil || dec.Decode(&struct{}{}) != io.EOF ||
		f.Schema != recoveryBudgetSchema || f.Repo != repo || f.PR != pr ||
		f.Attempts < 0 || f.Attempts > maxRecoveryAttempts {
		return recoveryAttempts{}, errRecoveryBudgetUnreadable
	}
	return recoveryAttempts{Attempts: f.Attempts, NextRetryAt: f.NextRetryAt}, nil
}

// mapRecoveryBudgetErr turns a capacity store error into this package's path-free
// error; this package's own errors pass through.
func mapRecoveryBudgetErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, capacity.ErrUntrusted), errors.Is(err, capacity.ErrNotRegular),
		errors.Is(err, capacity.ErrCorrupt), errors.Is(err, capacity.ErrUnknownSchema):
		return errRecoveryBudgetUnreadable
	case errors.Is(err, capacity.ErrLockUnavailable), errors.Is(err, capacity.ErrRaced):
		return errRecoveryBudgetBusy
	}
	for _, own := range []error{errRecoveryBudgetUnreadable, errRecoveryBudgetBusy, errSupervisionInvalid} {
		if errors.Is(err, own) {
			return own
		}
	}
	return errRecoveryBudgetIO
}
