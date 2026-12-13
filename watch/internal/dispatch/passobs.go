package dispatch

import (
	"sync"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// passCall names one kind of counted read a combined pass performs (#1784). The
// set is closed: the count seam below only ever receives one of these, so the
// per-kind tallies in combined_test.go and watch/docs/dispatch-reconcile.md
// cannot drift into free-form strings.
type passCall string

const (
	// passCallIssueList is one `gh issue list` of a repo's open issues.
	passCallIssueList passCall = "issue-list"
	// passCallOpenPRPage is one open-PR inventory GraphQL page (openpr.go).
	passCallOpenPRPage passCall = "open-pr-page"
	// passCallStageRead is one per-issue pipeline state-file read (probeStageState).
	passCallStageRead passCall = "stage-read"
	// passCallPlanScan is one `.plans` directory scan (ReadPlans).
	passCallPlanScan passCall = "plan-scan"
	// passCallLogin is one currentGitHubLogin call.
	passCallLogin passCall = "login"
	// passCallSnapshot is one daemon snapshot read (ReadSnapshot).
	passCallSnapshot passCall = "snapshot"
	// passCallGit is one git subprocess started through execGit or
	// execGitSeparateRaw (mainsync.go), plus each plan-staleness `rev-list` that
	// ReadPlans starts for a valid plan commit sha. run.Run internals and the
	// CLI-only ResolveSensitiveExemptions are not counted.
	passCallGit passCall = "git"
)

// countPassCallFn is the call-count seam (#1784). Every counted read reports its
// kind and repo here ("" for a read no repo owns: login, snapshot). Production
// leaves it a no-op, TestMain installs the same no-op, and a test that measures a
// pass installs a recorder with t.Cleanup. It only observes: it never changes what
// a read does.
var countPassCallFn = func(passCall, string) {}

// newPassObsFn builds the observation store one combined pass uses. Production
// builds a real store; a test that needs the unshared baseline returns nil,
// which makes every read in both halves happen exactly as it did before #1784.
var newPassObsFn = newPassObs

// passObs is the pass-scoped store of read-only observations (#1784). It lives
// for one runPassHalves call, holds no settings, does no I/O and is never
// persisted: the next pass builds a fresh one (or none) and performs its own reads.
//
// The dispatch half only records into it and the reconcile half only reads from it,
// so dispatch inputs are exactly what an unshared pass reads. It keeps four kinds:
// each repo's collection (the issue list, its open-PR inventory and the per-issue
// state reads, kept as one unit), each repo's `.plans` scan, the daemon snapshot with
// the time it was read, and the gh login.
//
// A record is kept only when the read behind it is complete and certain. Anything
// that can make a repo's observations stale, or that shows a read was not trusted,
// drops the repo: its collection and plan scan are discarded, the global snapshot
// goes with them, and a tombstone refuses every later record for it, so the
// reconcile half reads it itself. A login is never dropped: no ticket mutation can
// change the gh identity.
//
// Every method is safe on a nil store, which is the unshared pass: records and
// drops do nothing and reads find nothing. The pre-launch re-read (prelaunch.go),
// the per-pass LoadConfig read and the planning-trust permission reads (permission.go,
// planningtrust.go) never consult it.
type passObs struct {
	mu sync.Mutex
	// dropped is the per-repo tombstone set. snapshotDropped is the same for the
	// one global snapshot: any drop sets it.
	dropped         map[string]bool
	snapshotDropped bool

	collections    map[string]*repoFetch
	plans          map[string]PlanScan
	snapshot       *watch.StateSnapshot
	snapshotReadAt time.Time
	login          string
}

func newPassObs() *passObs {
	return &passObs{
		dropped:     map[string]bool{},
		collections: map[string]*repoFetch{},
		plans:       map[string]PlanScan{},
	}
}

// drop tombstones repo: whatever the store holds for it is discarded, so is the
// global snapshot, and later records for them are refused, so the reconcile half
// re-reads. The login stays.
func (o *passObs) drop(repo string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropLocked(repo)
}

// dropLocked is drop with o.mu already held.
func (o *passObs) dropLocked(repo string) {
	o.dropped[repo] = true
	delete(o.collections, repo)
	delete(o.plans, repo)
	o.snapshotDropped = true
	o.snapshot = nil
	o.snapshotReadAt = time.Time{}
}

// recordCollection keeps repo's collection read, unless it failed (err) or is not
// fully trusted (an incomplete open-PR inventory, an unreadable state file), in
// which case it drops the repo.
func (o *passObs) recordCollection(repo string, f *repoFetch, err error) {
	if o == nil {
		return
	}
	if err != nil || !f.shareable() {
		o.drop(repo)
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.dropped[repo] {
		return
	}
	if _, held := o.collections[repo]; held {
		// A second record for one repo in a pass: it was configured twice, possibly
		// with different dirs, and the store is keyed by repo. Neither row's read may
		// stand in for the other's, so each row's reconcile read is its own.
		o.dropLocked(repo)
		return
	}
	o.collections[repo] = f
}

// collection is repo's recorded collection read, if one is held.
func (o *passObs) collection(repo string) (*repoFetch, bool) {
	if o == nil {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	f, ok := o.collections[repo]
	return f, ok
}

// recordPlans keeps repo's `.plans` scan, unless the scan failed (err), could not
// verify the whole directory, or left a plan whose staleness could not be
// determined or whose file could not be read or parsed, in which case it drops the
// repo.
func (o *passObs) recordPlans(repo string, scan PlanScan, err error) {
	if o == nil {
		return
	}
	if err != nil || scan.Inventory != PlanInventoryVerified || hasUncertainProbe(scan) {
		o.drop(repo)
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.dropped[repo] {
		return
	}
	if _, held := o.plans[repo]; held {
		// A second scan for one repo in a pass: see recordCollection.
		o.dropLocked(repo)
		return
	}
	o.plans[repo] = scan
}

// hasUncertainProbe reports whether a plan could not be trusted: its staleness could
// not be determined, or the file could not be read or parsed, which may be transient.
// Ambiguous, ID-mismatch and path-anomaly probes describe the directory layout, so
// the scan stays shareable.
func hasUncertainProbe(scan PlanScan) bool {
	for _, p := range scan.Probes {
		switch p {
		case PlanProbeStalenessError, PlanProbeReadError, PlanProbeParseError:
			return true
		}
	}
	return false
}

// planScan is repo's recorded `.plans` scan, if one is held.
func (o *passObs) planScan(repo string) (PlanScan, bool) {
	if o == nil {
		return PlanScan{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	scan, ok := o.plans[repo]
	return scan, ok
}

// recordSnapshot keeps a daemon snapshot with the time taken just before it was
// read. A nil snapshot is not kept, and nothing is kept once any repo was dropped.
func (o *passObs) recordSnapshot(snap *watch.StateSnapshot, readAt time.Time) {
	if o == nil || snap == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.snapshotDropped {
		o.snapshot, o.snapshotReadAt = snap, readAt
	}
}

// snapshotRead is the recorded snapshot and its read time, if one is held.
func (o *passObs) snapshotRead() (*watch.StateSnapshot, time.Time, bool) {
	if o == nil {
		return nil, time.Time{}, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snapshot, o.snapshotReadAt, o.snapshot != nil
}

// recordLogin keeps a successfully detected gh login.
func (o *passObs) recordLogin(login string) {
	if o == nil || login == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.login = login
}

// currentLogin is the recorded gh login, if one is held.
func (o *passObs) currentLogin() (string, bool) {
	if o == nil {
		return "", false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.login, o.login != ""
}

// dropMutator is the TicketMutator the dispatch half runs with while a store is
// present (#1784): every mutation names a repo, and a mutation of a repo makes the
// observations of that repo stale, so the call drops it before it is forwarded.
type dropMutator struct {
	inner TicketMutator
	obs   *passObs
}

// withPassObs wraps mut so its calls drop their repo from obs. A nil store returns
// mut unchanged: the unshared pass keeps its caller's mutator.
func withPassObs(mut TicketMutator, obs *passObs) TicketMutator {
	if obs == nil {
		return mut
	}
	return &dropMutator{inner: mut, obs: obs}
}

func (m *dropMutator) EditLabels(repo string, number int, add, remove []string) error {
	m.obs.drop(repo)
	return m.inner.EditLabels(repo, number, add, remove)
}

func (m *dropMutator) Comment(repo string, number int, body string) error {
	m.obs.drop(repo)
	return m.inner.Comment(repo, number, body)
}

func (m *dropMutator) EnsureLabels(repo string, names []string) error {
	m.obs.drop(repo)
	return m.inner.EnsureLabels(repo, names)
}
