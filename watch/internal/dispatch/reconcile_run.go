package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// TicketMutator applies the reconciler's gh side effects. The seam keeps
// RunReconcileOnce testable without shelling out.
type TicketMutator interface {
	EditLabels(repo string, number int, add, remove []string) error
	Comment(repo string, number int, body string) error
	// EnsureLabels (#265) creates any of the named managed labels that don't
	// already exist in repo, so a first-time `--add-label` never hard-fails
	// against a repo that never had the label created.
	EnsureLabels(repo string, names []string) error
}

// ReconcileState is the schema persisted between passes: the grace-observation
// map (ticketKey → first-seen-failing) plus the apply-retry-failure counters
// (ticketKey → consecutive failed-apply-mutation count). Splitting the counter
// out from Observations (#265) lets a failed gh mutation preserve the grace
// clock while still bounding how many passes will keep retrying the apply.
//
// The OOM sections (#1291) are enhancement state: losing them only sends the
// next recovery down the ordinary budgeted path. OOMLastSeen maps a
// "<runtime>/<container>" key to the oom_kill counter last read from it;
// OOMBaselines maps ticketKey to the per-container last-seen values loaded at
// the start of the pass that created the ticket's grace observation; OOMRetryAt
// maps ticketKey to when an OOM retry's label edit landed (the dispatch-side
// backoff clock). OOMDropped is never persisted: Load sets it when the file's
// OOM sections were invalid and were replaced by empty ones.
type ReconcileState struct {
	Observations  map[string]time.Time
	ApplyFailures map[string]int
	OOMLastSeen   map[string]int64
	OOMBaselines  map[string]map[string]int64
	OOMRetryAt    map[string]time.Time
	OOMDropped    error
}

// ReconcileStore persists ReconcileState between passes so grace and the
// apply-retry budget survive cron invocations and daemon restarts.
type ReconcileStore interface {
	Load() (ReconcileState, error)
	Save(ReconcileState) error
}

// GHMutator is the real TicketMutator; it shells out to gh, mirroring collect.go.
//
// EnsureLabels caches every (repo, name) it has already confirmed to exist
// (created, or "already exists") in confirmed, guarded by mu, so a later pass
// never re-shells `gh label create` for the same key (#274). createLabel is
// the seam tests inject in place of the real `gh label create` exec call; a
// nil createLabel falls back to createLabelViaGH.
type GHMutator struct {
	mu          sync.Mutex
	confirmed   map[string]struct{}
	createLabel func(repo, name, color, description string) error
}

// EditLabels adds and removes labels on an issue. A no-op call (no labels) does
// not invoke gh.
func (m *GHMutator) EditLabels(repo string, number int, add, remove []string) error {
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	args := []string{"issue", "edit", strconv.Itoa(number), "--repo", repo}
	for _, l := range add {
		args = append(args, "--add-label", l)
	}
	for _, l := range remove {
		args = append(args, "--remove-label", l)
	}
	stdout, stderr, err := execGh(args...)
	if err != nil {
		return fmt.Errorf("gh issue edit #%d in %s: %w: %s", number, repo, err, collapseLines(stdout+stderr))
	}
	return nil
}

// managedLabelSpec is one cenci-owned terminal label's color/description,
// used by EnsureLabels to create the label on first use (#265). No ensure-label
// pattern existed in Go before this; cenci's Go path assumed labels
// pre-exist, which is why dispatch-failed/plan-invalid never got created.
type managedLabelSpec struct {
	color string
	desc  string
}

// managedLabelSpecs are the only labels EnsureLabels knows how to create:
// the reconciler's own terminal labels. Every other label (Working, Planned,
// Refined, ...) is owned and pre-created by cenci's skills.
var managedLabelSpecs = map[string]managedLabelSpec{
	labelDispatchFailed: {
		color: "b60205",
		desc:  "cenci: dispatched work failed after exhausting its retry budget",
	},
	labelPlanInvalid: {
		color: "d93f0b",
		desc:  "cenci: ticket is Planned but has no parseable plan file",
	},
	labelReconcileStuck: {
		color: "5319e7",
		desc:  "cenci: reconciliation itself is stuck (apply-retry budget exhausted)",
	},
}

// managedLabelsAmong returns the subset of names that are cenci-managed
// (and therefore need EnsureLabels), preserving names' order.
func managedLabelsAmong(names []string) []string {
	var out []string
	for _, n := range names {
		if _, ok := managedLabelSpecs[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

// EnsureLabels creates each named managed label in repo if it doesn't already
// exist, so the first `--add-label` for a terminal label never hard-fails
// against a repo that never had it pre-created. "already exists" in gh's
// output is treated as success; any other failure (auth, network, ...) is a
// genuine error and surfaces (lessons-learned.md: never infer resource state
// from a blanket exec error, never swallow with a catch-all).
//
// Once a (repo, name) is confirmed (created, or already existed), it is
// cached in m.confirmed (#274) so a later call for the same key skips the
// create call entirely. The create call itself runs without m.mu held, so
// concurrent EnsureLabels calls for different labels don't serialize behind
// a network/exec call; the cache is only touched under the lock. A genuine
// failure is never cached, so the next call retries it.
func (m *GHMutator) EnsureLabels(repo string, names []string) error {
	for _, name := range names {
		spec, ok := managedLabelSpecs[name]
		if !ok {
			continue
		}
		key := repo + "/" + name

		m.mu.Lock()
		if m.confirmed == nil {
			m.confirmed = map[string]struct{}{}
		}
		_, already := m.confirmed[key]
		m.mu.Unlock()
		if already {
			continue
		}

		create := m.createLabel
		if create == nil {
			create = m.createLabelViaGH
		}
		if err := create(repo, name, spec.color, spec.desc); err != nil {
			return err
		}

		m.mu.Lock()
		m.confirmed[key] = struct{}{}
		m.mu.Unlock()
	}
	return nil
}

// createLabelViaGH is the default createLabel implementation: it shells out
// to `gh label create`, classifying "already exists" output as success
// (lessons-learned.md: never infer resource state from a blanket exec error).
//
// labelAlreadyExists is checked against stdout+stderr combined (#852): `gh
// label create` writes its "already exists" diagnostic to stderr, not
// stdout, so checking stdout alone (a mechanical but incorrect port of the
// separate-stream execGh convention) would misclassify every already-exists
// case as a genuine failure and hard-fail every managed-label create on a
// repo where the label already exists.
func (m *GHMutator) createLabelViaGH(repo, name, color, description string) error {
	stdout, stderr, err := execGh("label", "create", name,
		"--repo", repo, "--color", color, "--description", description)
	if err != nil && !labelAlreadyExists(stdout+stderr) {
		return fmt.Errorf("gh label create %s in %s: %w: %s", name, repo, err, collapseLines(stdout+stderr))
	}
	return nil
}

// labelAlreadyExists classifies gh label create's combined output: an
// "already exists" message is success, everything else (auth/network
// failure) must surface as a genuine error — never inferred from a blanket
// exec error (lessons-learned.md).
func labelAlreadyExists(output string) bool {
	return strings.Contains(strings.ToLower(output), "already exists")
}

// Comment posts a comment on an issue. The body is passed as an argv element (no
// shell), so newlines and markup need no escaping.
func (m *GHMutator) Comment(repo string, number int, body string) error {
	stdout, stderr, err := execGh("issue", "comment", strconv.Itoa(number),
		"--repo", repo, "--body", body)
	if err != nil {
		return fmt.Errorf("gh issue comment #%d in %s: %w: %s", number, repo, err, collapseLines(stdout+stderr))
	}
	return nil
}

// countAttempts tallies durable attempt markers on a ticket's comment thread,
// and, from the same single read, the OOM retry markers (#1291) that
// OOMRetryBudget bounds separately. It is called only for Working candidate
// tickets (few at a time), so the extra gh call per candidate is cheap. An
// error is returned rather than swallowed to 0: the caller must not confuse
// "no attempts yet" with "could not read", since the counts gate the
// retry-vs-fail decision.
//
// Only cenci's own markers count (#868): a comment is tallied only when its
// author.login equals viewer (the active gh login, compared ignoring case --
// cenci posts under the operator's own identity), and only for a marker
// outside `>`-blockquoted lines (stripBlockquoteLines, the isCenciAuthored
// rule). A foreign-authored, quote-replied or ghost-authored (empty login)
// marker therefore never spends RetryBudget or OOMRetryBudget. An empty
// viewer is an error, never a login to compare against.
func countAttempts(repo string, number int, viewer string) (attempts, ooms int, err error) {
	if viewer == "" {
		return 0, 0, fmt.Errorf("counting attempts for #%d in %s: no active GitHub login to trust", number, repo)
	}
	stdout, stderr, err := execGh("issue", "view", strconv.Itoa(number),
		"--repo", repo, "--json", "comments")
	if err != nil {
		// Detail is truncated to maxProbeLogDetailBytes (#852 review finding
		// #3): `--json comments` stdout can be an entire (attacker-authored,
		// on a public repo) comment thread, and a ghTimeout kill mid-stream
		// can leave a large partial JSON payload in stdout -- both would
		// otherwise flood this error string unbounded.
		return 0, 0, fmt.Errorf("gh issue view #%d in %s: %w: %s", number, repo, err, truncateDetail(collapseLines(stdout+stderr), maxProbeLogDetailBytes))
	}
	// A null author (a deleted user) decodes to the zero Login, like an
	// empty one, and is skipped below.
	var v struct {
		Comments []struct {
			Author struct {
				Login string `json:"login"`
			} `json:"author"`
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(stdout), &v); err != nil {
		return 0, 0, fmt.Errorf("parsing comments for #%d in %s: %w", number, repo, err)
	}
	for _, c := range v.Comments {
		if c.Author.Login == "" || !strings.EqualFold(c.Author.Login, viewer) {
			continue
		}
		body := stripBlockquoteLines(c.Body)
		if strings.Contains(body, attemptMarker) {
			attempts++
		}
		if strings.Contains(body, oomRetryMarker) {
			ooms++
		}
	}
	return attempts, ooms, nil
}

// reconcileDeps are the collected, impure inputs to a reconcile pass. Separating
// them from RunReconcileOnce lets applyReconcile be exercised without gh.
type reconcileDeps struct {
	Tickets         []Ticket
	SessionReport   *sessionReport // nil for an explicit --reconcile
	UnreadRepos     map[string]bool
	Plans           []Plan
	Snapshot        *watch.StateSnapshot
	Attempts        map[string]int
	AttemptsUnknown map[string]bool
	Now             time.Time
	// PlanProbes maps planKey(repo, ticketId) -> the resolved PlanProbe for
	// every plan file ReadPlans encountered this pass (#852), merged across
	// every repo's ReadPlans call, mirroring dispatchDeps.PlanProbes
	// (dispatch.go). Threaded straight through to ReconcileInputs.PlanProbes.
	PlanProbes map[string]PlanProbe

	// PlanInventories maps repo -> the resolved PlanInventory for that
	// repo's `.plans` directory read this pass (#884), populated from the
	// same ReadPlans call, mirroring dispatchDeps.PlanInventories
	// (dispatch.go). Threaded straight through to
	// ReconcileInputs.PlanInventories.
	PlanInventories map[string]PlanInventory

	// LaunchVerdicts maps planKey(repo, ticketId) -> the launch-ID liveness
	// verdict resolveLaunchVerdicts computed this pass (#1292). Threaded
	// straight through to ReconcileInputs.LaunchVerdicts.
	LaunchVerdicts map[string]LaunchVerdict

	// OOMProbe is this pass's OOM counter reading (#1291, oomProbeFn), and
	// OOMRetries the durable OOM-marker comment count per ticket, read by the
	// same countAttempts call as Attempts. Threaded into ReconcileInputs.
	OOMProbe   oomProbeResult
	OOMRetries map[string]int

	// WindowRepos and CoreHeld are threaded into the ReconcileInputs fields of
	// the same names.
	WindowRepos map[WindowRef]string
	CoreHeld    map[string]bool
}

// resolveWindowRepos places the snapshot's tmux windows that are numbered like a
// collected ticket: a window is another repository's only when the directory
// recorded on it is exactly that repository's enrolled one. A subdirectory, a
// worktree, a second checkout, a directory two repositories share and a socket
// whose inventory cannot be read place nothing, so those windows count in every
// repository. Each socket is read once, and none with fewer than two enrolled
// directories.
func resolveWindowRepos(repos []RepoConfig, tickets []Ticket, snap *watch.StateSnapshot, prefix string, out io.Writer) map[WindowRef]string {
	byDir := map[string]string{} // "" marks a directory two repositories share
	for _, rc := range repos {
		if strings.TrimSpace(rc.Dir) == "" {
			continue
		}
		dir, err := launchDir(rc.Dir)
		if err != nil {
			logf(out, "%s: resolving the directory of %s: %v; its windows count in every repository\n", prefix, rc.Repo, err)
			continue
		}
		if other, seen := byDir[dir]; seen && !strings.EqualFold(other, rc.Repo) {
			byDir[dir] = ""
			continue
		}
		byDir[dir] = rc.Repo
	}
	if snap == nil || len(byDir) < 2 {
		return nil
	}

	bySocket := map[string][]watch.WindowState{}
	for _, w := range snap.Windows {
		numbered := func(t Ticket) bool { return numberedWindow(t.Number, w.WindowName) }
		if !w.IsOwnedRun() && w.PaneID != "" && slices.ContainsFunc(tickets, numbered) {
			bySocket[w.Socket] = append(bySocket[w.Socket], w)
		}
	}
	placed := map[WindowRef]string{}
	for socket, rows := range bySocket {
		listing, err := capacityInventoryFn(socket)
		if errors.Is(err, tmux.ErrNoServer) {
			continue
		}
		if err != nil {
			logf(out, "%s: the tmux inventory of socket %q is unreadable (%v); its windows count in every repository\n", prefix, socket, err)
			continue
		}
		for _, row := range rows {
			// The name must match too: the pane id alone could name a pane of
			// another tmux server than the daemon's.
			i := slices.IndexFunc(listing.Windows, func(w tmux.CleanupWindow) bool {
				return w.Name == row.WindowName && slices.ContainsFunc(w.Panes, func(p tmux.CleanupPane) bool { return p.ID == row.PaneID })
			})
			if i < 0 {
				continue
			}
			if repo := byDir[listing.Windows[i].RepoDir]; repo != "" {
				placed[WindowRef{Socket: socket, PaneID: row.PaneID}] = repo
			}
		}
	}
	return placed
}

// coreHeldTickets marks the tickets the ledger still holds a Herdr Core entry or
// handoff mark for. An unreadable ledger marks none, and says so: recovery only
// edits labels, and that ledger admits no launch.
func coreHeldTickets(tickets []Ticket, out io.Writer) map[string]bool {
	ledger := capacityLedgerFn()
	snap, err := ledger.Peek()
	if err != nil {
		logf(out, "reconcile: %s; recovery does not wait for Herdr Core workers this pass\n", unreadableLedger(ledger, err))
		return nil
	}
	held := map[string]bool{}
	for _, t := range tickets {
		same := func(repo string, number int) bool { return number == t.Number && strings.EqualFold(repo, t.Repo) }
		if slices.ContainsFunc(snap.Entries, func(e capacity.Entry) bool { return e.Core() && same(e.Repo, e.Ticket) }) ||
			slices.ContainsFunc(snap.Handoffs, func(h capacity.Handoff) bool { return same(h.Repo, h.Ticket) }) {
			held[planKey(t.Repo, t.Number)] = true
		}
	}
	return held
}

// RunReconcileOnce collects tickets, plans, the daemon snapshot, and durable
// attempt counts, runs the pure Reconcile engine, logs every recovery, applies
// the gh mutations (unless dryRun), and persists the grace map. The daemon
// consumes result.Failed to badge the snapshot. It also returns the first of
// the collection/plan/login/attempt errors encountered during the pass, if any —
// all existing logging is unchanged, this only additionally surfaces the
// error to the caller instead of swallowing it.
//
// Outside a dry run it also does the ledger housekeeping of the shared admission
// ledger: reconcileCapacity at the start (entries a complete tmux inventory proves
// gone) and, once the daemon snapshot is read, the finished-worker release
// (releaseFinishedWorkers, #1637: entries of workers whose ticket is In Review or
// Input Needed and whose every session is done). Neither closes a window.
func RunReconcileOnce(cfg Config, mut TicketMutator, dryRun bool, out io.Writer, store ReconcileStore) (ReconcileResult, error) {
	return runReconcileOnce(cfg, mut, dryRun, out, store, nil, nil)
}

// Only an explicit --reconcile runs without a dispatch report. In the daemon,
// require a live target on this pass and check the owner on the ticket as
// collected for recovery, which may have changed since the pickup decision.
func (deps reconcileDeps) reconciliationHolds(state ReconcileState) map[string]bool {
	r := deps.SessionReport
	if r == nil {
		return nil
	}
	held := make(map[string]bool)
	for _, t := range deps.Tickets {
		if hasTerminalLabel(t.Labels) || (!t.pickupCandidate() && !hasLabel(t.Labels, labelWorking)) {
			continue
		}
		if r.Outcomes[t.Repo].Verdict != SessionEligible || !solelyAssignedTo(t.Assignees, r.CurrentUser) {
			held[planKey(t.Repo, t.Number)] = true
		}
	}
	// A failed list is no evidence that the tickets closed. Keep only the
	// affected repos' state, including counters with no grace observation.
	if len(deps.UnreadRepos) > 0 {
		keep := func(key string) {
			if repo, _, ok := strings.Cut(key, "#"); ok && deps.UnreadRepos[repo] {
				held[key] = true
			}
		}
		for key := range state.Observations {
			keep(key)
		}
		for key := range state.ApplyFailures {
			keep(key)
		}
	}
	return held
}

// An issue from the shared collection may have changed during dispatch or
// while other tickets were being repaired. Check each automatic edit,
// including a second edit to escalate an ambiguous first failure.
func (r *sessionReport) confirmRecovery(t Ticket, out io.Writer) bool {
	if r == nil {
		return true
	}
	live, err := prelaunchIssueFn(t)
	if err != nil {
		logf(out, "reconcile: %s deferred, issue re-read failed: %s\n", planKey(t.Repo, t.Number), truncateDetail(collapseLines(err.Error()), maxProbeLogDetailBytes))
		return false
	}
	if live.State != issueStateOpen || !solelyAssignedTo(live.Assignees, r.CurrentUser) ||
		!maps.Equal(labelKeySet(t.Labels), labelKeySet(live.Labels)) {
		logf(out, "reconcile: %s deferred, issue changed since collection\n", planKey(t.Repo, t.Number))
		return false
	}
	return true
}

// runReconcileOnce is RunReconcileOnce with the combined pass's observation store
// (#1784). A non-nil obs lets this half reuse, per read and only when the dispatch
// half recorded it and nothing dropped it, each repo's collection, each repo's
// `.plans` scan, the daemon snapshot with its read time and the gh login; every
// other read, and every read obs does not hold, is made here exactly as in an
// unshared pass. It never records into obs.
func runReconcileOnce(cfg Config, mut TicketMutator, dryRun bool, out io.Writer, store ReconcileStore, obs *passObs, report *sessionReport) (ReconcileResult, error) {
	if out == nil {
		out = os.Stdout
	}

	// Capacity ledger housekeeping (#1469): let the ledger release the entries a
	// complete tmux inventory proves gone, so whichever launcher admits next sees
	// the freed slots. It is not a ticket mutation, so it runs ahead of the
	// pre-collection hold below and a held state file does not stop it. A dry run
	// writes nothing.
	if !dryRun {
		reconcileCapacity(out)
	}

	// Pre-collection hold probe (#883): reuses the same Load classification
	// applyReconcile's own authoritative load will use later in this same
	// pass, so a held pass (unreadable/corrupt/schema-mismatched/invalid
	// state) burns zero gh issue list/view budget on collection before
	// applyReconcile inevitably aborts anyway. The loaded state itself is
	// discarded here -- applyReconcile always reloads it fresh -- so this
	// probe can never diverge from the abort contract's real coverage.
	if _, err := store.Load(); err != nil {
		logf(out, "reconcile: state unreadable, holding pass (no mutations, state not overwritten): %v\n", err)
		return ReconcileResult{}, err
	}

	// The reconciler deliberately never runs the local-main sync (#822):
	// RunOnce owns it exclusively, once per combined pass (combined.go runs
	// RunOnce then RunReconcileOnce in the same pass) -- passing nil here
	// leaves every collected ticket at the ungated zero value. It also
	// deliberately never resolves dependencies (#825 review fix #1): the
	// reconciler never reads Ticket.DependsOn/DependencyStates, and
	// resolving them here would burn this call's own
	// maxDependencyResolutions gh issue view budget per repo on a result
	// that's immediately discarded, doubling the API-rate-limit exposure of
	// a combined pass for no benefit.
	unread := map[string]bool{}
	fetch := reusingFetch(obs)
	tickets, err := collectTickets(cfg.Repos, nil, false, out, func(rc RepoConfig, out io.Writer) (*repoFetch, error) {
		f, err := fetch(rc, out)
		if err != nil {
			unread[rc.Repo] = true
		}
		return f, err
	})
	if err != nil {
		logf(out, "reconcile: collecting tickets: %v\n", err)
	}
	collectErr := err

	var plans []Plan
	planProbes := map[string]PlanProbe{}
	planInventories := map[string]PlanInventory{}
	for _, rc := range cfg.Repos {
		scan, shared := obs.planScan(rc.Repo)
		var err error
		if !shared {
			scan, err = ReadPlans(rc.Repo, rc.Dir, nil, out)
		}
		planInventories[rc.Repo] = scan.Inventory
		if err != nil {
			logf(out, "reconcile: reading plans in %s: %v\n", rc.Dir, err)
			if collectErr == nil {
				collectErr = err
			}
			continue
		}
		plans = append(plans, scan.Plans...)
		for k, v := range scan.Probes {
			planProbes[k] = v
		}
	}

	// A snapshot the dispatch half read is reused with its own read time, which is
	// never later than a read made here would be: the finished-worker release keeps
	// every ledger entry that changed at or after it, so an earlier stamp only keeps more.
	snap, snapshotReadAt, shared := obs.snapshotRead()
	if !shared {
		snapshotReadAt = capacityClock()
		snap, _ = ReadSnapshot(watch.DefaultSocketPath()) // nil on error ⇒ Reconcile never reconciles blind
	}

	// Finished-worker release (#1637): free the ledger slot of every worker whose
	// ticket carries In Review or Input Needed (not Working) and whose every
	// session in this snapshot is done, so a pass with nothing to admit still
	// frees it. It runs after reconcileCapacity (a crashed worker is the gone
	// rule's) and past the held-state check above, and a dry run writes nothing.
	if !dryRun {
		releaseFinishedWorkers(capacityLedgerFn(), tickets, snap, snapshotReadAt, "reconcile", out)
	}

	// Launch-ID liveness (#1292): a Working ticket whose pipeline state could
	// not be read has no usable recorded launch, so it is judged by the
	// window-name rule -- logged once, never deferred on that alone (the stage
	// probe error is already a hold for dispatch; the reconciler must still be
	// able to recover a genuinely dead ticket).
	for _, t := range tickets {
		if t.StageProbe == StageProbeError && hasLabel(t.Labels, labelWorking) {
			logf(out, "reconcile: #%d pipeline state unreadable, judging liveness by window name\n", t.Number)
		}
	}
	launchVerdicts := resolveLaunchVerdicts(tickets, snap, out)

	// OOM counters (#1291): read once per pass for repos with a non-terminal
	// Working ticket. Its failures are logged inside the probe and never fail
	// the pass -- an unreadable counter only means the ordinary retry runs.
	oomProbe := oomProbeFn(tickets, cfg.Repos, out)

	// Count durable attempts only for Working candidate tickets — the only ones
	// the failure path can act on. A gh read error marks the ticket unknown so
	// Reconcile defers rather than acting on an assumed-zero count.
	attempts := make(map[string]int)
	oomRetries := make(map[string]int)
	attemptsUnknown := make(map[string]bool)

	// The tally trusts only the active gh login's own markers (#868), so the
	// login is resolved once per pass -- and, like dispatch.go's "empty passes
	// need no identity", only when a Working ticket will be counted. An
	// unresolved login fails closed: every Working ticket is marked unknown
	// (Reconcile defers it, no retry/interrupted-resume/failed mutation), no
	// thread is read, and the pass reports the error. Never an assumed zero.
	var working []Ticket
	for _, t := range tickets {
		if hasLabel(t.Labels, labelWorking) {
			working = append(working, t)
		}
	}
	viewer := ""
	if len(working) > 0 {
		login, shared := obs.currentLogin()
		var err error
		if !shared {
			login, err = currentGitHubLogin()
		}
		if err != nil {
			logf(out, "reconcile: detecting current GitHub user: %v\n", err)
			if collectErr == nil {
				collectErr = fmt.Errorf("detecting current GitHub user: %w", err)
			}
			for _, t := range working {
				attemptsUnknown[planKey(t.Repo, t.Number)] = true
			}
		}
		viewer = login
	}

	for _, t := range working {
		if attemptsUnknown[planKey(t.Repo, t.Number)] {
			continue
		}
		n, ooms, err := countAttempts(t.Repo, t.Number, viewer)
		if err != nil {
			logf(out, "reconcile: #%d counting attempts: %v\n", t.Number, err)
			attemptsUnknown[planKey(t.Repo, t.Number)] = true
			if collectErr == nil {
				collectErr = err
			}
			continue
		}
		attempts[planKey(t.Repo, t.Number)] = n
		oomRetries[planKey(t.Repo, t.Number)] = ooms
	}

	result, applyErr := applyReconcile(cfg, reconcileDeps{
		Tickets:         tickets,
		SessionReport:   report,
		UnreadRepos:     unread,
		Plans:           plans,
		Snapshot:        snap,
		Attempts:        attempts,
		AttemptsUnknown: attemptsUnknown,
		Now:             time.Now(),
		PlanProbes:      planProbes,
		PlanInventories: planInventories,
		LaunchVerdicts:  launchVerdicts,
		OOMProbe:        oomProbe,
		OOMRetries:      oomRetries,
		WindowRepos:     resolveWindowRepos(cfg.Repos, tickets, snap, "reconcile", out),
		CoreHeld:        coreHeldTickets(tickets, out),
	}, mut, dryRun, out, store)
	// #883: firstNonNil would let a same-pass collectErr mask the corruption
	// sentinel whenever collection also failed (a likely co-occurrence, e.g.
	// both driven by a wider outage) -- the sentinel must win so a held pass
	// is never misreported as an ordinary reconcile_pass_failed.
	if errors.Is(applyErr, ErrReconcileStateUnreadable) {
		return result, applyErr
	}
	return result, firstNonNil(collectErr, applyErr)
}

// applyReconcile runs the pure engine over already-collected deps, logs, applies
// (unless dryRun), and persists the next grace map. It is the testable core of
// RunReconcileOnce.
func applyReconcile(cfg Config, deps reconcileDeps, mut TicketMutator, dryRun bool, out io.Writer, store ReconcileStore) (ReconcileResult, error) {
	if out == nil {
		out = os.Stdout
	}

	state, err := store.Load()
	if err != nil {
		// #883: any non-nil Load error aborts the mutating pass before
		// Reconcile() ever runs and before the dryRun return below --
		// default-deny for a third-party ReconcileStore, not only the
		// sentinel. State is never overwritten (store.Save is unreachable
		// past this point in the same pass, AC #3), and the corrupt file
		// survives untouched for manual inspection.
		logf(out, "reconcile: state unreadable, holding pass (no mutations, state not overwritten): %v\n", err)
		return ReconcileResult{}, err
	}
	var firstErr error
	obs := state.Observations
	if obs == nil {
		obs = map[string]time.Time{}
	}
	applyFailures := state.ApplyFailures
	if applyFailures == nil {
		applyFailures = map[string]int{}
	}
	// Invalid OOM sections (#1291) were already replaced by empty ones in Load:
	// enhancement state, never a hold. Say so once per pass (dry run included).
	if state.OOMDropped != nil {
		logf(out, "reconcile: OOM state in the state file is invalid, starting OOM classification fresh: %v\n", state.OOMDropped)
	}
	oomRetryAt := make(map[string]time.Time, len(state.OOMRetryAt))
	maps.Copy(oomRetryAt, state.OOMRetryAt)
	held := deps.reconciliationHolds(state)
	result := Reconcile(ReconcileInputs{
		Tickets:         deps.Tickets,
		HeldTickets:     held,
		Plans:           deps.Plans,
		Snapshot:        deps.Snapshot,
		Now:             deps.Now,
		Observations:    obs,
		Attempts:        deps.Attempts,
		AttemptsUnknown: deps.AttemptsUnknown,
		Config:          cfg,
		PlanProbes:      deps.PlanProbes,
		PlanInventories: deps.PlanInventories,
		LaunchVerdicts:  deps.LaunchVerdicts,
		OOMCounters:     deps.OOMProbe.Counters,
		OOMCandidates:   deps.OOMProbe.Candidates,
		OOMLastSeen:     state.OOMLastSeen,
		OOMBaselines:    state.OOMBaselines,
		OOMRetries:      deps.OOMRetries,
		WindowRepos:     deps.WindowRepos,
		CoreHeld:        deps.CoreHeld,
	})
	if len(result.Unseen) > 0 {
		keys := make([]string, 0, len(result.Unseen))
		for _, t := range result.Unseen {
			keys = append(keys, planKey(t.Repo, t.Number))
		}
		logf(out, "reconcile: recovery deferred for %s: no live window, but a Herdr Core worker may still be running (a capacity ledger entry or handoff mark, or incomplete owned runs, which one unreadable run record can cause)\n", strings.Join(keys, ", "))
	}
	if dryRun {
		for _, rec := range result.Recoveries {
			logf(out, "%s\n", formatRecovery(rec))
		}
		return result, firstErr
	}

	// #265 (code-review finding #1): the pure engine already appends
	// RecoveryFailed/RecoveryPlanInvalid tickets to result.Failed unconditionally,
	// before any apply is attempted. If that recovery's apply then exhausts the
	// budget and escalates successfully below, appending rec.Ticket to
	// result.Failed a second time would duplicate the entry (combined.go's
	// failedWindows() would then emit two identical WindowState entries for one
	// ticket). Track which keys are already present so the escalation append is
	// idempotent regardless of which recovery kind produced it.
	failedKeys := make(map[string]bool, len(result.Failed))
	for _, t := range result.Failed {
		failedKeys[planKey(t.Repo, t.Number)] = true
	}

	// recoveredKeys collects every ticket key that produced a mutating
	// recovery this pass. #265 (code-review finding #2): a ticket that
	// accumulated applyFailures in a prior pass but produces no recovery at
	// all this pass is healthy again (mirrors how the pure engine already
	// drops Observations for a healthy ticket) — its stale counter must be
	// cleared too, or a later, unrelated stranding episode would inherit it
	// and escalate prematurely.
	//
	// "No recovery this pass" is NOT by itself proof of health, though: the
	// pure engine also produces no Recovery when it *defers* a verdict — a
	// nil Snapshot (daemon unreachable, reconcile.go's Snapshot==nil guards)
	// or an unread durable attempt count (AttemptsUnknown) — and in both
	// deferral cases it deliberately carries the grace clock forward into
	// result.NextObservations[key] rather than dropping it. A genuinely
	// healthy ticket has no observation at all (dropped, not carried). So the
	// stale-clear loop below must only clear a key that is absent from BOTH
	// recoveredKeys AND result.NextObservations — clearing on "absent from
	// recoveredKeys" alone would zero the apply-retry counter mid-outage and
	// let a ticket whose apply keeps failing take far longer than
	// cfg.ApplyRetryBudget passes to escalate (or never escalate) while
	// outages and partial recoveries interleave.
	recoveredKeys := make(map[string]bool, len(result.Recoveries))
	deferredEdits := map[string]bool{}
	restoreObservation := func(key string) {
		deferObservation(obs, result.NextObservations, key)
		// The OOM baseline follows the observation back in so a later
		// attempt can still measure the same delta (#1291).
		if base, ok := state.OOMBaselines[key]; ok {
			result.NextOOMBaselines[key] = base
		}
	}

	for _, rec := range result.Recoveries {
		if len(rec.AddLabels) == 0 && len(rec.RemoveLabels) == 0 {
			// Report-only (orphan-plan): nothing to apply, nothing to track.
			logf(out, "%s\n", formatRecovery(rec))
			continue
		}
		key := planKey(rec.Ticket.Repo, rec.Ticket.Number)
		if !deps.SessionReport.confirmRecovery(rec.Ticket, out) {
			deferredEdits[key] = true
			restoreObservation(key)
			continue
		}
		logf(out, "%s\n", formatRecovery(rec))
		recoveredKeys[key] = true
		mutated, err := applyRecovery(mut, rec, out)
		if mutated {
			// The label mutation (the state-changing half) landed on GitHub —
			// the ticket is resolved for this pass regardless of whether the
			// trailing comment also succeeded (#265 silent-failure-hunter
			// finding #3). Any prior apply-failure streak is over. A
			// comment-only failure still surfaces via firstErr/logging but
			// must not bump the counter or re-inject the grace clock, since
			// nothing about GitHub's label state actually failed.
			delete(applyFailures, key)
			// The dispatch-side backoff clock (#1291) starts when an OOM
			// retry's label edit lands, even if its comment then failed. A
			// landed ordinary retry, failure or stuck escalation ends the
			// ticket's OOM episode, so no backoff applies. The plan heals
			// (#926, #1241) share RecoveryRetry but remove no Working label
			// (heal B aside, which needs Input Needed): one landing on the
			// now-Planned ticket during the backoff window is unrelated and
			// must not erase the clock.
			switch {
			case rec.Kind == RecoveryRetryOOM:
				oomRetryAt[key] = deps.Now
			case endsOOMEpisode(rec):
				delete(oomRetryAt, key)
			}
			if err != nil {
				firstErr = firstNonNil(firstErr, err)
			}
			continue
		}

		// Label mutation failed (#265 AC #3/#4): the pure engine assumed this
		// ticket's observation would clear because the mutation would land —
		// it didn't, so re-inject the original first-seen time (loaded from
		// the store, before Reconcile ran) rather than let the grace clock
		// silently restart next pass. Bump the bounded apply-retry counter
		// separately from the dispatch-attempt RetryBudget.
		restoreObservation(key)
		applyFailures[key]++
		if applyFailures[key] < cfg.ApplyRetryBudget {
			firstErr = firstNonNil(firstErr, err)
			continue
		}

		// Apply-retry budget exhausted: escalate to reconcile-stuck so this
		// ticket stops resurfacing reconcile_pass_failed forever (#265 AC
		// #4/#6), removing the source label the failed recovery intended to
		// remove (Working or Planned).
		escRec := Recovery{
			Ticket:    rec.Ticket,
			Kind:      RecoveryReconcileStuck,
			AddLabels: []string{labelReconcileStuck},
			// Reuses rec.RemoveLabels as-is: the retry/failed/plan-invalid/
			// resume-interrupted (#853) kinds each remove exactly the one
			// source label (Working/Planned) the escalation must also
			// remove. The plan heals (#926, #1241) pass through intentionally
			// too, with a different set: heal A removes nothing (Working is
			// provably absent), so the escalation is +reconcile-stuck with
			// an empty remove; heal C removes nothing either, so Planned
			// stays and the ticket becomes terminal reconcile-stuck; heal B
			// removes Working and Input Needed, so the escalated ticket drops
			// Input Needed and becomes terminal reconcile-stuck (shown under
			// Failed, since the terminal short-circuit runs first on later
			// passes). Revisit this passthrough if a future recovery kind
			// needs a different escalation removal set.
			RemoveLabels: rec.RemoveLabels,
			Comment:      reconcileStuckComment(),
			Detail:       fmt.Sprintf("apply-retry budget (%d) exhausted: %s", cfg.ApplyRetryBudget, rec.Detail),
		}
		if !deps.SessionReport.confirmRecovery(rec.Ticket, out) {
			deferredEdits[key] = true
			firstErr = firstNonNil(firstErr, err)
			continue
		}
		logf(out, "%s\n", formatRecovery(escRec))
		escMutated, escErr := applyRecovery(mut, escRec, out)
		if !escMutated {
			// gh is still unreachable/failing: keep the counter and the
			// observation and retry escalation next pass — best-effort, only
			// blocked while gh is fully down.
			firstErr = firstNonNil(firstErr, escErr)
			continue
		}
		if escErr != nil {
			// Escalation's label swap landed but its trailing comment failed
			// (same partial-success shape as the ordinary case above) — the
			// ticket is still terminal, so fold into the same success path
			// rather than leaving a second divergent partial-success branch.
			firstErr = firstNonNil(firstErr, escErr)
		}
		delete(applyFailures, key)
		delete(result.NextObservations, key)
		delete(result.NextOOMBaselines, key)
		delete(oomRetryAt, key)
		if !failedKeys[key] {
			result.Failed = append(result.Failed, rec.Ticket)
			failedKeys[key] = true
		}
	}

	// The engine projected these edits and their failure badges before the
	// live re-read. Publish neither for an issue we could no longer verify.
	if len(deferredEdits) > 0 {
		deferred := func(t Ticket) bool { return deferredEdits[planKey(t.Repo, t.Number)] }
		result.Failed = slices.DeleteFunc(result.Failed, deferred)
		result.Recoveries = slices.DeleteFunc(result.Recoveries, func(r Recovery) bool { return deferred(r.Ticket) })
	}
	for key := range applyFailures {
		// With zero grace a failed edit can have a counter but no observation.
		// A held ticket has no new evidence that would clear that counter.
		if recoveredKeys[key] || held[key] || deferredEdits[key] {
			continue
		}
		if _, deferred := result.NextObservations[key]; deferred {
			// Reconcile deferred a verdict for this key (daemon-unreachable or
			// attempts-unknown) rather than finding it healthy — the grace
			// clock was carried forward, so the apply-retry counter must
			// survive too.
			continue
		}
		delete(applyFailures, key)
	}

	// A backoff time older than oomBackoff no longer gates anything; prune it
	// so the file does not grow with every OOM retry ever made.
	for key, at := range oomRetryAt {
		if deps.Now.Sub(at) > cfg.OOMBackoff {
			delete(oomRetryAt, key)
		}
	}

	if err := store.Save(ReconcileState{
		Observations:  result.NextObservations,
		ApplyFailures: applyFailures,
		OOMLastSeen:   result.NextOOMLastSeen,
		OOMBaselines:  result.NextOOMBaselines,
		OOMRetryAt:    oomRetryAt,
	}); err != nil {
		lost := ""
		if len(result.NextOOMLastSeen)+len(result.NextOOMBaselines)+len(oomRetryAt) > 0 {
			lost = " (OOM backoff times and baselines for this pass were not persisted)"
		}
		logf(out, "reconcile: saving state: %v%s\n", err, lost)
		firstErr = firstNonNil(firstErr, err)
	}
	return result, firstErr
}

// endsOOMEpisode reports whether a landed non-OOM recovery ends the ticket's
// OOM episode: an ordinary retry, a failure or a stuck escalation that took
// the ticket off Working. Heals and report-only kinds do not.
func endsOOMEpisode(rec Recovery) bool {
	switch rec.Kind {
	case RecoveryRetry, RecoveryFailed, RecoveryReconcileStuck:
		return containsStr(rec.RemoveLabels, labelWorking)
	}
	return false
}

// applyRecovery applies one recovery's gh side effects. Report-only kinds
// (orphan-plan) do nothing and report mutated=true (nothing to track). If the
// label swap (EnsureLabels+EditLabels — the state-changing half of the
// recovery) fails, the comment is skipped so a ticket is never annotated
// without the state change that explains it, and mutated is false.
//
// mutated reports whether that state-changing half landed on GitHub,
// independent of whether the trailing comment also succeeded. #265
// (silent-failure-hunter finding #3): a comment-only failure must not be
// treated the same as a failed label mutation — GitHub's label state already
// transitioned, so the caller must not bump the apply-retry counter or
// re-inject the grace observation for it. err is still returned whenever
// either half fails, so a comment-only failure is never silently dropped —
// callers must keep surfacing it (log/firstErr), just without touching the
// apply-retry bookkeeping.
func applyRecovery(mut TicketMutator, rec Recovery, out io.Writer) (mutated bool, err error) {
	if out == nil {
		out = os.Stdout
	}
	if len(rec.AddLabels) == 0 && len(rec.RemoveLabels) == 0 {
		return true, nil
	}
	// Ensure any managed terminal labels among AddLabels exist before adding
	// them (#265 AC #2), so a repo that never had e.g. dispatch-failed
	// pre-created doesn't hard-fail the label edit below.
	if managed := managedLabelsAmong(rec.AddLabels); len(managed) > 0 {
		if err := mut.EnsureLabels(rec.Ticket.Repo, managed); err != nil {
			logf(out, "reconcile: #%d ensure labels: %v\n", rec.Ticket.Number, err)
			return false, err
		}
	}
	if err := mut.EditLabels(rec.Ticket.Repo, rec.Ticket.Number, rec.AddLabels, rec.RemoveLabels); err != nil {
		logf(out, "reconcile: #%d edit labels: %v\n", rec.Ticket.Number, err)
		return false, err
	}
	if rec.Comment != "" {
		if err := mut.Comment(rec.Ticket.Repo, rec.Ticket.Number, rec.Comment); err != nil {
			logf(out, "reconcile: #%d comment: %v\n", rec.Ticket.Number, err)
			return true, err
		}
	}
	return true, nil
}

// formatRecovery renders one recovery as a single log line.
func formatRecovery(rec Recovery) string {
	switch rec.Kind {
	case RecoveryRetry:
		return fmt.Sprintf("#%d retry: %s", rec.Ticket.Number, rec.Detail)
	case RecoveryFailed:
		return fmt.Sprintf("#%d dispatch-failed: %s", rec.Ticket.Number, rec.Detail)
	case RecoveryPlanInvalid:
		return fmt.Sprintf("#%d plan-invalid: %s", rec.Ticket.Number, rec.Detail)
	case RecoveryOrphanPlan:
		return fmt.Sprintf("#%d orphan-plan (report only): %s", rec.Ticket.Number, rec.Detail)
	case RecoveryReconcileStuck:
		return fmt.Sprintf("#%d reconcile-stuck: %s", rec.Ticket.Number, rec.Detail)
	case RecoveryResumeInterrupted:
		return fmt.Sprintf("#%d resume-interrupted: %s", rec.Ticket.Number, rec.Detail)
	case RecoveryRetryOOM:
		return fmt.Sprintf("#%d oom-retry: %s", rec.Ticket.Number, rec.Detail)
	default:
		return fmt.Sprintf("#%d %s: %s", rec.Ticket.Number, rec.Kind, rec.Detail)
	}
}
