package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc/windowproctest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// fakeMutator records every gh mutation the runner would apply, including the
// relative order the mutator's methods were called in (callOrder), so tests
// can assert ensure-then-add sequencing without depending on internals.
type fakeMutator struct {
	labelEdits  []labelEdit
	comments    []commentCall
	ensureCalls []ensureCall
	callOrder   []string // "ensure", "edit", "comment" in call order
}

type labelEdit struct {
	repo   string
	number int
	add    []string
	remove []string
}

type commentCall struct {
	repo   string
	number int
	body   string
}

type ensureCall struct {
	repo  string
	names []string
}

func (m *fakeMutator) EnsureLabels(repo string, names []string) error {
	m.ensureCalls = append(m.ensureCalls, ensureCall{repo, names})
	m.callOrder = append(m.callOrder, "ensure")
	return nil
}

func (m *fakeMutator) EditLabels(repo string, number int, add, remove []string) error {
	m.labelEdits = append(m.labelEdits, labelEdit{repo, number, add, remove})
	m.callOrder = append(m.callOrder, "edit")
	return nil
}

func (m *fakeMutator) Comment(repo string, number int, body string) error {
	m.comments = append(m.comments, commentCall{repo, number, body})
	m.callOrder = append(m.callOrder, "comment")
	return nil
}

// escalatingMutator fails every EditLabels call except the escalation
// mutation (adding reconcile-stuck), simulating a ticket whose ordinary
// recovery keeps failing to apply until the reconciler escalates it.
type escalatingMutator struct {
	labelEdits  []labelEdit
	comments    []commentCall
	ensureCalls []ensureCall
}

func (m *escalatingMutator) EnsureLabels(repo string, names []string) error {
	m.ensureCalls = append(m.ensureCalls, ensureCall{repo, names})
	return nil
}

func (m *escalatingMutator) Comment(repo string, number int, body string) error {
	m.comments = append(m.comments, commentCall{repo, number, body})
	return nil
}

func (m *escalatingMutator) EditLabels(repo string, number int, add, remove []string) error {
	m.labelEdits = append(m.labelEdits, labelEdit{repo, number, add, remove})
	if containsStr(add, labelReconcileStuck) {
		return nil
	}
	return errors.New("apply failed")
}

// memStore is an in-memory ReconcileStore for the runner tests.
type memStore struct {
	state ReconcileState
}

func (s *memStore) Load() (ReconcileState, error) {
	out := emptyReconcileState()
	for k, v := range s.state.Observations {
		out.Observations[k] = v
	}
	for k, v := range s.state.ApplyFailures {
		out.ApplyFailures[k] = v
	}
	for k, v := range s.state.OOMLastSeen {
		out.OOMLastSeen[k] = v
	}
	for k, v := range s.state.OOMBaselines {
		out.OOMBaselines[k] = v
	}
	for k, v := range s.state.OOMRetryAt {
		out.OOMRetryAt[k] = v
	}
	return out, nil
}

func (s *memStore) Save(state ReconcileState) error {
	s.state = state
	return nil
}

// livenessPass is one dry RunReconcileOnce over o/a's Working #42, past grace,
// with o/b enrolled beside it and extra repos appended to the config.
type livenessPass struct {
	own, other string
	extra      []RepoConfig
}

func newLivenessPass(t *testing.T) livenessPass {
	t.Helper()
	return livenessPass{own: t.TempDir(), other: t.TempDir()}
}

func (p livenessPass) run(t *testing.T, snap watch.StateSnapshot) (ReconcileResult, string) {
	t.Helper()
	serveChainSnapshot(t, snap)
	installFakeGHOnPath(t, `
case "$1 $2" in
  "issue list")
    case "$*" in
      *o/a*) printf '[{"number":42,"title":"T","labels":[{"name":"Working"}],"assignees":[{"login":"octocat"}]}]' ;;
      *) printf '[]' ;;
    esac
    ;;
  "issue view") printf '{"comments":[]}' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  "api user") printf 'octocat\n' ;;
  *) exit 1 ;;
esac
`)
	cfg := reconcileConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/a", Dir: p.own}}
	if p.other != "" {
		cfg.Repos = append(cfg.Repos, RepoConfig{Repo: "o/b", Dir: p.other})
	}
	cfg.Repos = append(cfg.Repos, p.extra...)
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/a#42": time.Now().Add(-time.Hour)}}}
	var buf bytes.Buffer
	res, err := RunReconcileOnce(cfg, &fakeMutator{}, true, &buf, store)
	if err != nil {
		t.Fatalf("RunReconcileOnce: %v\n%s", err, buf.String())
	}
	return res, buf.String()
}

// tmuxRows is a snapshot of running tmux rows of ticket 42, on panes %1, %2, ...
func tmuxRows(names ...string) watch.StateSnapshot {
	var snap watch.StateSnapshot
	for i, name := range names {
		snap.Windows = append(snap.Windows, watch.WindowState{WindowName: name, Status: "running", PaneID: fmt.Sprintf("%%%d", i+1)})
	}
	return snap
}

func windowInventory(name, dir string) (tmux.CleanupInventory, error) {
	return tmux.CleanupInventory{Windows: []tmux.CleanupWindow{{
		WindowID: "@1", Name: name, RepoDir: dir, Panes: []tmux.CleanupPane{{ID: "%1"}},
	}}}, nil
}

// A tmux window is excluded only when its recorded directory is exactly another
// enrolled repository's, and the tmux inventory can be read (#2053).
func TestRunReconcileWindowRepositoryScope(t *testing.T) {
	const name = "42-implement"
	for label, tt := range map[string]struct {
		inventory func(p livenessPass) (tmux.CleanupInventory, error)
		extra     func(p livenessPass) []RepoConfig
		recovers  bool
	}{
		"another repository's directory": {inventory: func(p livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, p.other) }, recovers: true},
		"its own directory":              {inventory: func(p livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, p.own) }},
		"a subdirectory of the other's": {inventory: func(p livenessPass) (tmux.CleanupInventory, error) {
			return windowInventory(name, filepath.Join(p.other, "sub"))
		}},
		"a worktree of the other's": {inventory: func(p livenessPass) (tmux.CleanupInventory, error) {
			return windowInventory(name, filepath.Join(p.other, ".worktrees", "42-x"))
		}},
		"a second checkout beside it": {inventory: func(p livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, p.other+"-2") }},
		"no recorded directory":       {inventory: func(livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, "") }},
		"the pane holds another window": {inventory: func(p livenessPass) (tmux.CleanupInventory, error) {
			return windowInventory("7-implement", p.other)
		}},
		"unreadable inventory": {inventory: func(livenessPass) (tmux.CleanupInventory, error) {
			return tmux.CleanupInventory{}, errors.New("tmux: lost server")
		}},
		"directory shared with its own repository": {
			inventory: func(p livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, p.own) },
			extra:     func(p livenessPass) []RepoConfig { return []RepoConfig{{Repo: "o/c", Dir: p.own}} },
		},
		"directory shared by two other repositories": {
			inventory: func(p livenessPass) (tmux.CleanupInventory, error) { return windowInventory(name, p.other) },
			extra:     func(p livenessPass) []RepoConfig { return []RepoConfig{{Repo: "o/c", Dir: p.other}} },
		},
	} {
		t.Run(label, func(t *testing.T) {
			p := newLivenessPass(t)
			if tt.extra != nil {
				p.extra = tt.extra(p)
			}
			useInventoryFn(t, func(string) (tmux.CleanupInventory, error) { return tt.inventory(p) })
			res, log := p.run(t, tmuxRows(name))
			if got := len(res.Recoveries) == 1; got != tt.recovers {
				t.Fatalf("recoveries = %+v, want recovered=%v\n%s", res.Recoveries, tt.recovers, log)
			}
		})
	}
}

// tmux is read once per socket, and not at all with fewer than two enrolled
// directories.
func TestRunReconcileWindowInventoryReads(t *testing.T) {
	for label, tt := range map[string]struct {
		oneDir bool
		reads  int
	}{"two directories": {reads: 1}, "one directory": {oneDir: true}} {
		t.Run(label, func(t *testing.T) {
			p := newLivenessPass(t)
			if tt.oneDir {
				p.other = ""
			}
			reads := 0
			useInventoryFn(t, func(string) (tmux.CleanupInventory, error) {
				reads++
				return windowInventory("42-implement", p.own)
			})
			p.run(t, tmuxRows("42-implement", "42-x"))
			if reads != tt.reads {
				t.Errorf("tmux reads = %d, want %d", reads, tt.reads)
			}
		})
	}
}

// peekLedger answers only Peek, the one read a dry pass makes.
type peekLedger struct {
	capacityLedger
	snap capacity.Snapshot
	err  error
}

func (l peekLedger) Peek() (capacity.Snapshot, error) { return l.snap, l.err }
func (peekLedger) Path() string                       { return "/ledger" }

// The runner reads which tickets the ledger holds on Herdr Core, and says in
// one line which recoveries it deferred (#2053).
func TestRunReconcileUnseenCoreWorker(t *testing.T) {
	entry := func(socket, repo string) capacity.Snapshot {
		return capacity.Snapshot{Entries: []capacity.Entry{{Socket: socket, Repo: repo, Ticket: 42}}}
	}
	const deferred = "reconcile: recovery deferred for o/a#42: no live window, but a Herdr Core worker may still be running"
	for label, tt := range map[string]struct {
		ledger     peekLedger
		incomplete bool
		recovers   bool
		log        string
	}{
		"Core entry":        {ledger: peekLedger{snap: entry(capacity.CoreSocket, "O/A")}, log: deferred},
		"handoff mark":      {ledger: peekLedger{snap: capacity.Snapshot{Handoffs: []capacity.Handoff{{Repo: "o/a", Ticket: 42}}}}, log: deferred},
		"incomplete owned":  {incomplete: true, log: deferred},
		"tmux entry":        {ledger: peekLedger{snap: entry("/s", "o/a")}, recovers: true},
		"another repo's":    {ledger: peekLedger{snap: entry(capacity.CoreSocket, "o/b")}, recovers: true},
		"unreadable ledger": {ledger: peekLedger{err: errors.New("boom")}, recovers: true, log: "capacity ledger unreadable: /ledger: boom; recovery does not wait for Herdr Core workers this pass"},
		"nothing holds it":  {recovers: true},
	} {
		t.Run(label, func(t *testing.T) {
			setLedgerSeam(t, func() capacityLedger { return tt.ledger })
			res, log := newLivenessPass(t).run(t, watch.StateSnapshot{OwnedIncomplete: tt.incomplete})
			if got := len(res.Recoveries) == 1; got != tt.recovers {
				t.Errorf("recoveries = %+v, want recovered=%v", res.Recoveries, tt.recovers)
			}
			if !strings.Contains(log, tt.log) {
				t.Errorf("log missing %q:\n%s", tt.log, log)
			}
			if tt.log != deferred && strings.Contains(log, "recovery deferred") {
				t.Errorf("unexpected deferral line:\n%s", log)
			}
		})
	}
}

func deadWorkingDeps(now time.Time) reconcileDeps {
	return reconcileDeps{
		Tickets:  []Ticket{{Repo: "o/r", Number: 42, Title: "Fix thing", Labels: []string{"Working"}}},
		Plans:    []Plan{{Repo: "o/r", Path: ".plans/42-x.md", TicketID: 42, Status: "planned"}},
		Snapshot: &watch.StateSnapshot{},
		Attempts: map[string]int{},
		Now:      now,
	}
}

func TestRunReconcileRetryAppliesLabelAndComment(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}

	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}
	cfg := reconcileConfig()

	var buf bytes.Buffer
	if _, err := applyReconcile(cfg, deps, mut, false, &buf, store); err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %d", len(mut.labelEdits))
	}
	e := mut.labelEdits[0]
	if e.number != 42 || !containsStr(e.add, labelPlanned) || !containsStr(e.remove, labelWorking) {
		t.Errorf("unexpected label edit: %+v", e)
	}
	if len(mut.comments) != 1 || mut.comments[0].number != 42 {
		t.Fatalf("expected 1 comment on #42, got %+v", mut.comments)
	}
	if !bytes.Contains([]byte(mut.comments[0].body), []byte(attemptMarker)) {
		t.Error("retry comment must carry the attempt marker for durable counting")
	}
}

func TestRunReconcileDryRunAppliesNothing(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}

	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	if _, err := applyReconcile(reconcileConfig(), deps, mut, true, nil, store); err != nil {
		t.Fatalf("dry-run returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
		t.Errorf("dry-run must not mutate: %d edits, %d comments", len(mut.labelEdits), len(mut.comments))
	}
}

func TestRunReconcileObservationPersistsThenActs(t *testing.T) {
	cfg := reconcileConfig()
	store := &memStore{}
	mut := &fakeMutator{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)

	// Pass 1: signal just observed, grace not elapsed → no mutation, observation persisted.
	if _, err := applyReconcile(cfg, deadWorkingDeps(start), mut, false, nil, store); err != nil {
		t.Fatalf("first reconciliation returned unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 0 {
		t.Fatalf("pass 1 must not mutate, got %+v", mut.labelEdits)
	}
	if _, ok := store.state.Observations["o/r#42"]; !ok {
		t.Fatal("pass 1 must persist the observation")
	}

	// Pass 2: 10m later, grace elapsed → retry mutation fires off the persisted observation.
	if _, err := applyReconcile(cfg, deadWorkingDeps(start.Add(10*time.Minute)), mut, false, nil, store); err != nil {
		t.Fatalf("second reconciliation returned unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 1 {
		t.Fatalf("pass 2 must apply the recovery, got %d edits", len(mut.labelEdits))
	}
}

func TestRunReconcileObservationResetsWhenHealthy(t *testing.T) {
	cfg := reconcileConfig()
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	// A pending observation exists, but the window is now live again.
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": start.Add(-2 * time.Minute)}}}
	mut := &fakeMutator{}

	deps := deadWorkingDeps(start)
	deps.Snapshot = &watch.StateSnapshot{Windows: []watch.WindowState{{WindowName: "42-x", Status: "running"}}}
	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 0 {
		t.Errorf("a healthy window must not mutate, got %+v", mut.labelEdits)
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("a healthy window must reset the persisted observation")
	}
}

func TestRunReconcileAttemptCountDrivesFailTransition(t *testing.T) {
	cfg := reconcileConfig()
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}
	mut := &fakeMutator{}

	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 2} // budget reached → fail, not retry

	res, err := applyReconcile(cfg, deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %d", len(mut.labelEdits))
	}
	e := mut.labelEdits[0]
	if !containsStr(e.add, labelDispatchFailed) || !containsStr(e.remove, labelWorking) {
		t.Errorf("expected Working→dispatch-failed, got %+v", e)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("failed ticket must be present in the result's Failed list")
	}
}

// -- #853: interrupted-resume recovery applies through applyReconcile -------

// resumeAwaitingInputDeps mirrors deadWorkingDeps(now) but with the matched
// plan at status: awaiting-input rather than planned -- the runner-level
// twin of reconcile_test.go's resumeAwaitingInputInputs().
func resumeAwaitingInputDeps(now time.Time) reconcileDeps {
	deps := deadWorkingDeps(now)
	deps.Plans = awaitingInputPlans()
	return deps
}

// TestRunReconcileResumeInterruptedAppliesLabelAndComment covers the applied
// side effects: the +Input Needed -Working swap lands via EditLabels, and
// the posted comment carries attemptMarker for durable shared counting
// (mirrors TestRunReconcileRetryAppliesLabelAndComment's pattern for the new
// kind).
func TestRunReconcileResumeInterruptedAppliesLabelAndComment(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := resumeAwaitingInputDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}

	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}
	cfg := reconcileConfig()

	var buf bytes.Buffer
	if _, err := applyReconcile(cfg, deps, mut, false, &buf, store); err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %d", len(mut.labelEdits))
	}
	e := mut.labelEdits[0]
	if e.number != 42 || !containsStr(e.add, labelInputNeeded) || !containsStr(e.remove, labelWorking) {
		t.Errorf("unexpected label edit: %+v, want add=[%s] remove=[%s]", e, labelInputNeeded, labelWorking)
	}
	if len(mut.comments) != 1 || mut.comments[0].number != 42 {
		t.Fatalf("expected 1 comment on #42, got %+v", mut.comments)
	}
	if !strings.Contains(mut.comments[0].body, attemptMarker) {
		t.Error("resume-interrupted comment must carry the attempt marker for durable shared counting")
	}
}

// TestRunReconcileResumeInterrupted_BudgetExhausted_EscalatesToDispatchFailed
// is the runner-level twin of the pure-engine budget-exhaustion test:
// applied through applyReconcile, a budget-exhausted interrupted resume must
// land the ordinary Working→dispatch-failed swap, never another Input
// Needed restore.
func TestRunReconcileResumeInterrupted_BudgetExhausted_EscalatesToDispatchFailed(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := resumeAwaitingInputDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 2} // budget reached

	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}
	cfg := reconcileConfig()

	res, err := applyReconcile(cfg, deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %d", len(mut.labelEdits))
	}
	e := mut.labelEdits[0]
	if !containsStr(e.add, labelDispatchFailed) || !containsStr(e.remove, labelWorking) {
		t.Errorf("expected Working→dispatch-failed once the shared attempt budget is exhausted, got %+v", e)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("a budget-exhausted interrupted resume must appear in Failed")
	}
}

// -- #926: plan-driven heal applies through applyReconcile -------------------

// planHealDeps is the runner-level twin of reconcile_test.go's
// planHealRefinedInputs()/planHealInputNeededInputs(): #42 carries the given
// labels and a matched status: planned plan, window gone, no open PR.
func planHealDeps(now time.Time, labels ...string) reconcileDeps {
	deps := deadWorkingDeps(now)
	deps.Tickets = []Ticket{{Repo: "o/r", Number: 42, Title: "Fix thing", Labels: labels}}
	return deps
}

// TestRunReconcilePlanHealRefined_AppliesAddOnlyEditAndMarkedComment covers
// heal A end to end: exactly one label edit adding Planned and removing
// nothing, one comment carrying planHealMarker (never attemptMarker), and no
// EnsureLabels call (Planned is not a cenci-managed label).
func TestRunReconcilePlanHealRefined_AppliesAddOnlyEditAndMarkedComment(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := planHealDeps(now, "Refined")
	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	res, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %+v", mut.labelEdits)
	}
	e := mut.labelEdits[0]
	if e.number != 42 || !slices.Equal(e.add, []string{labelPlanned}) || len(e.remove) != 0 {
		t.Errorf("label edit = %+v, want add=[%s] remove=[]", e, labelPlanned)
	}
	if len(mut.comments) != 1 || mut.comments[0].number != 42 {
		t.Fatalf("expected 1 comment on #42, got %+v", mut.comments)
	}
	if !strings.Contains(mut.comments[0].body, planHealMarker) || strings.Contains(mut.comments[0].body, attemptMarker) {
		t.Errorf("heal comment must carry %q and not %q, got %q", planHealMarker, attemptMarker, mut.comments[0].body)
	}
	if len(mut.ensureCalls) != 0 {
		t.Errorf("Planned is not a managed label; expected zero EnsureLabels calls, got %+v", mut.ensureCalls)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("a healed ticket must not be surfaced in Failed")
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("the grace observation must be cleared once the heal lands")
	}
}

// TestRunReconcilePlanHealInputNeeded_EditRemovesBothLabels covers heal B end
// to end: one edit adds Planned and removes both Working and Input Needed, with
// the marked comment, and the ticket is still reported as Escalated.
func TestRunReconcilePlanHealInputNeeded_EditRemovesBothLabels(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := planHealDeps(now, "Refined", "Input Needed")
	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	res, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %+v", mut.labelEdits)
	}
	e := mut.labelEdits[0]
	if !slices.Equal(e.add, []string{labelPlanned}) || !slices.Equal(e.remove, []string{labelWorking, labelInputNeeded}) {
		t.Errorf("label edit = %+v, want add=[%s] remove=[%s %s]", e, labelPlanned, labelWorking, labelInputNeeded)
	}
	if len(mut.comments) != 1 || !strings.Contains(mut.comments[0].body, planHealMarker) {
		t.Errorf("expected 1 comment carrying %q, got %+v", planHealMarker, mut.comments)
	}
	if len(mut.ensureCalls) != 0 {
		t.Errorf("expected zero EnsureLabels calls, got %+v", mut.ensureCalls)
	}
	if !hasEscalated(res, "o/r", 42) {
		t.Error("an Input Needed ticket must be reported in Escalated on the pass the heal fires")
	}
}

// TestRunReconcilePlanHealInputNeeded_GateStopAtPlanApprovedIsUntouched covers
// the #2044 AC end to end: an applied pass over an unattended gate stop (stage
// plan_approved, stopped window, elapsed grace) makes no label edit and posts
// no comment, and still reports the ticket as Escalated.
func TestRunReconcilePlanHealInputNeeded_GateStopAtPlanApprovedIsUntouched(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := planHealDeps(now, "Refined", "Input Needed")
	deps.Tickets[0].StageProbe = StageProbePresent
	deps.Tickets[0].Stage = string(pipeline.StagePlanApproved)
	deps.Snapshot = &watch.StateSnapshot{Windows: []watch.WindowState{{WindowName: "42-x", Status: "stopped"}}}
	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	res, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 0 {
		t.Errorf("expected zero label edits, got %+v", mut.labelEdits)
	}
	if len(mut.comments) != 0 {
		t.Errorf("expected zero comments, got %+v", mut.comments)
	}
	if len(mut.ensureCalls) != 0 {
		t.Errorf("expected zero EnsureLabels calls, got %+v", mut.ensureCalls)
	}
	if !hasEscalated(res, "o/r", 42) {
		t.Error("a gate-stopped ticket must still be reported in Escalated")
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("an escalated ticket must never leak into Failed")
	}
}

// TestRunReconcilePlanHealInputNeeded_ApprovedStopIsUntouched (#2081): the same
// applied pass over an approved plan that stopped before `cenci pipeline plan`
// ran (stage prepared, a human record for the plan bytes) edits no label and
// posts no comment.
func TestRunReconcilePlanHealInputNeeded_ApprovedStopIsUntouched(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := planHealDeps(now, "Refined", "Input Needed")
	deps.Tickets[0].StageProbe = StageProbePresent
	deps.Tickets[0].Stage = string(pipeline.StagePrepared)
	deps.Tickets[0].Authorization = pipeline.Authorization{Kind: pipeline.AuthorizationHuman, PlanSHA256: testPlanSha, Source: pipeline.AuthorizationSourceCLI}
	deps.Tickets[0].AuthorizationProbe = AuthorizationProbeRecorded
	deps.Plans[0].Sha256 = testPlanSha
	deps.Snapshot = &watch.StateSnapshot{Windows: []watch.WindowState{{WindowName: "42-x", Status: "stopped"}}}
	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	res, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
		t.Errorf("label edits = %+v comments = %+v, want none", mut.labelEdits, mut.comments)
	}
	if !hasEscalated(res, "o/r", 42) || hasFailed(res, "o/r", 42) {
		t.Error("the ticket must stay Escalated and out of Failed")
	}
}

// TestRunReconcilePlanHealPlanned_AppliesAddInputNeededEditAndMarkedComment
// covers heal C end to end: a Planned ticket whose plan reads awaiting-input
// gets exactly one label edit adding Input Needed and removing nothing,
// followed by one comment carrying planHealMarker (never attemptMarker). The
// call order is exactly edit then comment, which also proves zero EnsureLabels
// calls (Input Needed is not a cenci-managed label).
func TestRunReconcilePlanHealPlanned_AppliesAddInputNeededEditAndMarkedComment(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := planHealDeps(now, "bug", "Refined", "Planned")
	deps.Plans = awaitingInputPlans()
	mut := &fakeMutator{}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	res, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected 1 label edit, got %+v", mut.labelEdits)
	}
	e := mut.labelEdits[0]
	if e.number != 42 || !slices.Equal(e.add, []string{labelInputNeeded}) || len(e.remove) != 0 {
		t.Errorf("label edit = %+v, want add=[%s] remove=[]", e, labelInputNeeded)
	}
	if len(mut.comments) != 1 || mut.comments[0].number != 42 {
		t.Fatalf("expected 1 comment on #42, got %+v", mut.comments)
	}
	if !strings.Contains(mut.comments[0].body, planHealMarker) || strings.Contains(mut.comments[0].body, attemptMarker) {
		t.Errorf("heal comment must carry %q and not %q, got %q", planHealMarker, attemptMarker, mut.comments[0].body)
	}
	if want := []string{"edit", "comment"}; !slices.Equal(mut.callOrder, want) {
		t.Errorf("call order = %v, want exactly %v (label edit, then the marked comment, no EnsureLabels)", mut.callOrder, want)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("a healed ticket must not be surfaced in Failed")
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("the grace observation must be cleared once the heal lands")
	}
}

// driveHealToEscalation runs the plan heal for #42 (carrying labels) through
// escalatingMutator until the apply-retry budget is spent, and returns the
// reconcile-stuck label edit it produced (fatal if none), the last pass's
// result and error, and the store.
func driveHealToEscalation(t *testing.T, labels ...string) (labelEdit, ReconcileResult, *memStore, error) {
	t.Helper()
	return driveHealToEscalationWithPlans(t, nil, labels...)
}

// driveHealToEscalationWithPlans is driveHealToEscalation with the deps' plans
// overridden (nil keeps planHealDeps' status: planned plan), so a heal keyed on
// another plan status -- heal C's awaiting-input -- can be driven the same way.
func driveHealToEscalationWithPlans(t *testing.T, plans []Plan, labels ...string) (labelEdit, ReconcileResult, *memStore, error) {
	t.Helper()
	cfg := reconcileConfig()
	cfg.ApplyRetryBudget = 3
	mut := &escalatingMutator{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": start.Add(-10 * time.Minute)}}}
	deps := planHealDeps(start, labels...)
	if plans != nil {
		deps.Plans = plans
	}

	var res ReconcileResult
	var lastErr error
	for i := 0; i < cfg.ApplyRetryBudget; i++ {
		deps.Now = start.Add(time.Duration(i) * time.Minute)
		res, lastErr = applyReconcile(cfg, deps, mut, false, nil, store)
	}

	for _, e := range mut.labelEdits {
		if containsStr(e.add, labelReconcileStuck) {
			return e, res, store, lastErr
		}
	}
	t.Fatalf("expected an EditLabels call adding %q after %d failed passes, got %+v", labelReconcileStuck, cfg.ApplyRetryBudget, mut.labelEdits)
	return labelEdit{}, res, store, lastErr
}

// TestApplyReconcilePlanHealRefined_EscalatesToReconcileStuckWithEmptyRemove
// drives heal A through escalatingMutator until the apply-retry budget is
// spent. Heal A removes nothing, so the escalation (which reuses
// rec.RemoveLabels) must add reconcile-stuck with an empty remove set.
func TestApplyReconcilePlanHealRefined_EscalatesToReconcileStuckWithEmptyRemove(t *testing.T) {
	escalation, res, store, lastErr := driveHealToEscalation(t, "Refined")

	if lastErr != nil {
		t.Errorf("the escalating pass must not surface an error once reconcile-stuck is applied: %v", lastErr)
	}
	if !slices.Equal(escalation.add, []string{labelReconcileStuck}) || len(escalation.remove) != 0 {
		t.Errorf("escalation edit = %+v, want add=[%s] remove=[]", escalation, labelReconcileStuck)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("an escalated ticket must be surfaced in Failed")
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("the grace observation must be dropped once escalation succeeds")
	}
}

// TestApplyReconcilePlanHealPlanned_EscalatesToReconcileStuckWithEmptyRemove
// drives heal C through escalatingMutator until the apply-retry budget is
// spent. Heal C removes nothing, so the escalation (which reuses
// rec.RemoveLabels) must add reconcile-stuck with an empty remove set -- the
// ticket keeps Planned and becomes terminal.
func TestApplyReconcilePlanHealPlanned_EscalatesToReconcileStuckWithEmptyRemove(t *testing.T) {
	escalation, res, store, lastErr := driveHealToEscalationWithPlans(t, awaitingInputPlans(), "bug", "Refined", "Planned")

	if lastErr != nil {
		t.Errorf("the escalating pass must not surface an error once reconcile-stuck is applied: %v", lastErr)
	}
	if !slices.Equal(escalation.add, []string{labelReconcileStuck}) || len(escalation.remove) != 0 {
		t.Errorf("escalation edit = %+v, want add=[%s] remove=[]", escalation, labelReconcileStuck)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("an escalated ticket must be surfaced in Failed")
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("the grace observation must be dropped once escalation succeeds")
	}
}

// TestApplyReconcilePlanHealInputNeeded_EscalationRemovesBothLabels pins the
// Q1 pass-through: heal B removes Working and Input Needed, so when its apply
// keeps failing the terminal reconcile-stuck escalation removes the same two
// labels (the ticket is then shown under Failed).
func TestApplyReconcilePlanHealInputNeeded_EscalationRemovesBothLabels(t *testing.T) {
	escalation, res, _, _ := driveHealToEscalation(t, "Refined", "Input Needed")

	if !slices.Equal(escalation.remove, []string{labelWorking, labelInputNeeded}) {
		t.Errorf("escalation remove = %v, want [%s %s]", escalation.remove, labelWorking, labelInputNeeded)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("an escalated ticket must be surfaced in Failed")
	}
}

// loadFailingStore is a bare (non-sentinel) failing ReconcileStore: it
// stands in for a third-party ReconcileStore implementation that returns an
// ordinary error rather than a *StateLoadError. loadCalls/saveCalls let
// tests assert exactly how many times each method was invoked -- in
// particular, that Save is never reached on an aborted pass (AC #3).
type loadFailingStore struct {
	err                  error
	loadCalls, saveCalls int
}

func (s *loadFailingStore) Load() (ReconcileState, error) {
	s.loadCalls++
	return ReconcileState{}, s.err
}

func (s *loadFailingStore) Save(ReconcileState) error {
	s.saveCalls++
	return nil
}

// sentinelLoadFailingStore always fails Load with a *StateLoadError wrapping
// ErrReconcileStateUnreadable (the corruption-hold sentinel), so tests can
// assert the abort-before-mutation contract distinctly from a bare
// third-party load error (loadFailingStore above).
type sentinelLoadFailingStore struct {
	loadCalls, saveCalls int
}

func (s *sentinelLoadFailingStore) Load() (ReconcileState, error) {
	s.loadCalls++
	return ReconcileState{}, &StateLoadError{
		Probe: StateProbeDecodeError,
		Path:  "reconcile.json",
		Err:   errors.New("decode failed"),
	}
}

func (s *sentinelLoadFailingStore) Save(ReconcileState) error {
	s.saveCalls++
	return nil
}

// saveFailingStore loads a preset state cleanly but always fails Save, so
// tests can isolate persistence-error propagation from load-error handling
// (a successful mutation must not swallow a later Save failure).
type saveFailingStore struct {
	state     ReconcileState
	saveErr   error
	saveCalls int
}

func (s *saveFailingStore) Load() (ReconcileState, error) {
	return s.state, nil
}

func (s *saveFailingStore) Save(ReconcileState) error {
	s.saveCalls++
	return s.saveErr
}

// onceThenSentinelStore's first Load call succeeds (as the RunReconcileOnce
// pre-collection hold probe's call would), but every subsequent call fails
// with the sentinel -- simulating the state file being corrupted between the
// early probe and applyReconcile's own authoritative Load. This is the only
// way to actually exercise RunReconcileOnce's firstNonNil masking-bug guard
// with a real, non-nil collectErr in the same pass: a store that fails
// immediately would trip the pre-collection probe first and never reach
// CollectTickets at all.
type onceThenSentinelStore struct {
	loadCalls int
}

func (s *onceThenSentinelStore) Load() (ReconcileState, error) {
	s.loadCalls++
	if s.loadCalls == 1 {
		return emptyReconcileState(), nil
	}
	return ReconcileState{}, &StateLoadError{
		Probe: StateProbeDecodeError,
		Path:  "reconcile.json",
		Err:   errors.New("decode failed"),
	}
}

func (s *onceThenSentinelStore) Save(ReconcileState) error { return nil }

// TestApplyReconcileAbortsOnAnyLoadError is the default-deny regression test
// for a bare, non-sentinel load error (standing in for a third-party
// ReconcileStore implementation, per the ticket's assumption that
// applyReconcile aborts on ANY non-nil Load error, not only the sentinel):
// the pass still aborts before Reconcile()/any mutation, and Save is never
// reached in the same pass (AC #3).
func TestApplyReconcileAbortsOnAnyLoadError(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	// The grace observation must already have elapsed for a recovery mutation.
	deps.Now = now.Add(10 * time.Minute)
	store := &loadFailingStore{err: errors.New("load failed")}
	mut := &fakeMutator{}

	_, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err == nil || !strings.Contains(err.Error(), "load failed") {
		t.Fatalf("applyReconcile err = %v, want an error wrapping %q", err, "load failed")
	}
	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 || len(mut.ensureCalls) != 0 {
		t.Errorf("a bare non-sentinel load error must still default-deny (zero mutations), got labelEdits=%+v comments=%+v ensure=%+v",
			mut.labelEdits, mut.comments, mut.ensureCalls)
	}
	if store.saveCalls != 0 {
		t.Errorf("a load failure must never be overwritten by Save in the same pass (AC #3), got %d save calls", store.saveCalls)
	}
}

// TestApplyReconcilePropagatesMutationAndPersistenceErrors isolates the
// persistence-error propagation half of the original combined coverage
// (Load succeeds cleanly, the mutation applies successfully, but Save
// fails): the Save failure must still surface as the returned error rather
// than being swallowed because the pass otherwise "succeeded".
func TestApplyReconcilePropagatesMutationAndPersistenceErrors(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	deps.Now = now.Add(10 * time.Minute)
	store := &saveFailingStore{
		state:   ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}},
		saveErr: errors.New("save failed"),
	}
	mut := &fakeMutator{}

	_, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if err == nil || err.Error() != "save failed" {
		t.Fatalf("applyReconcile err = %v, want save failed (a successful mutation must not swallow a persistence failure)", err)
	}
	if len(mut.labelEdits) != 1 {
		t.Fatalf("expected the mutation to still apply despite the later Save failure, got %+v", mut.labelEdits)
	}
	if store.saveCalls != 1 {
		t.Errorf("expected exactly one Save call, got %d", store.saveCalls)
	}
}

// TestApplyReconcileAbortsOnSentinelLoadErrorZeroMutatorCalls is the direct
// regression test for the corruption-hold contract: on a sentinel load
// error, applyReconcile must return before Reconcile() ever runs, applying
// zero GitHub mutations, even though the deps would otherwise produce a
// past-grace retry mutation.
func TestApplyReconcileAbortsOnSentinelLoadErrorZeroMutatorCalls(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	deps.Now = now.Add(10 * time.Minute)
	store := &sentinelLoadFailingStore{}
	mut := &fakeMutator{}

	_, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store)
	if !errors.Is(err, ErrReconcileStateUnreadable) {
		t.Fatalf("applyReconcile err = %v, want errors.Is(err, ErrReconcileStateUnreadable)", err)
	}
	if len(mut.labelEdits) != 0 {
		t.Errorf("expected zero EditLabels calls on a corruption-held pass, got %+v", mut.labelEdits)
	}
	if len(mut.comments) != 0 {
		t.Errorf("expected zero Comment calls on a corruption-held pass, got %+v", mut.comments)
	}
	if len(mut.ensureCalls) != 0 {
		t.Errorf("expected zero EnsureLabels calls on a corruption-held pass, got %+v", mut.ensureCalls)
	}
}

// TestApplyReconcileAbortsOnSentinelLoadErrorZeroSaveCalls is AC #3's direct
// regression test: a load failure must never be overwritten by a later Save
// in the same pass.
func TestApplyReconcileAbortsOnSentinelLoadErrorZeroSaveCalls(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	deps.Now = now.Add(10 * time.Minute)
	store := &sentinelLoadFailingStore{}

	_, err := applyReconcile(reconcileConfig(), deps, &fakeMutator{}, false, nil, store)
	if !errors.Is(err, ErrReconcileStateUnreadable) {
		t.Fatalf("applyReconcile err = %v, want errors.Is(err, ErrReconcileStateUnreadable)", err)
	}
	if store.saveCalls != 0 {
		t.Errorf("expected zero Save calls (a load failure is never overwritten in the same pass, AC #3), got %d", store.saveCalls)
	}
}

// TestApplyReconcileAbortsOnSentinelLoadErrorInDryRun locks in the ticket's
// explicit decision: dry-run may only report prospective decisions when it
// can read authoritative prior state -- corruption remains a hold even in
// dry-run, not merely "reported without applying".
func TestApplyReconcileAbortsOnSentinelLoadErrorInDryRun(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	deps.Now = now.Add(10 * time.Minute)
	store := &sentinelLoadFailingStore{}
	mut := &fakeMutator{}

	_, err := applyReconcile(reconcileConfig(), deps, mut, true, nil, store)
	if !errors.Is(err, ErrReconcileStateUnreadable) {
		t.Fatalf("dry-run applyReconcile err = %v, want errors.Is(err, ErrReconcileStateUnreadable) (corruption remains a hold in dry-run)", err)
	}
	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 || len(mut.ensureCalls) != 0 {
		t.Errorf("dry-run must still apply zero mutations on a corruption hold, got labelEdits=%+v comments=%+v ensure=%+v",
			mut.labelEdits, mut.comments, mut.ensureCalls)
	}
	if store.saveCalls != 0 {
		t.Errorf("dry-run must never save on a corruption hold, got %d save calls", store.saveCalls)
	}
}

// TestRunReconcileOnceSentinelOutranksCollectionError is the direct
// regression test for the firstNonNil masking bug: RunReconcileOnce's
// return statement must not let a same-pass collection error mask the
// corruption sentinel. onceThenSentinelStore lets the pre-collection hold
// probe pass (so CollectTickets actually runs and fails, producing a real
// collectErr) while applyReconcile's own authoritative second Load then
// fails with the sentinel.
func TestRunReconcileOnceSentinelOutranksCollectionError(t *testing.T) {
	installFakeGH(t, "exit 1\n") // every gh call fails -> CollectTickets returns a non-nil collectErr
	cfg := reconcileConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir()}}
	store := &onceThenSentinelStore{}
	var buf bytes.Buffer

	_, err := RunReconcileOnce(cfg, &fakeMutator{}, false, &buf, store)
	if !errors.Is(err, ErrReconcileStateUnreadable) {
		t.Fatalf("RunReconcileOnce err = %v, want errors.Is(err, ErrReconcileStateUnreadable): a same-pass collection error must not mask the corruption sentinel", err)
	}
}

// TestRunReconcileOnce_PathUnresolvedHoldsWithZeroMutations (#903): a store
// built by NewStateStore("") under an unresolvable XDG_STATE_HOME/HOME must
// hold the pass with the corruption sentinel instead of silently resetting
// the safety state, mutate nothing, and write nothing into the working
// directory.
func TestRunReconcileOnce_PathUnresolvedHoldsWithZeroMutations(t *testing.T) {
	cwd := unresolvableStateEnv(t)
	cfg := reconcileConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir()}}
	mut := &fakeMutator{}
	var buf bytes.Buffer

	_, err := RunReconcileOnce(cfg, mut, false, &buf, NewStateStore(""))
	if !errors.Is(err, ErrReconcileStateUnreadable) {
		t.Fatalf("RunReconcileOnce err = %v, want errors.Is(err, ErrReconcileStateUnreadable)", err)
	}
	if probe := probeOf(t, err); probe != StateProbePathUnresolved {
		t.Errorf("probe = %q, want %q", probe, StateProbePathUnresolved)
	}
	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 || len(mut.ensureCalls) != 0 {
		t.Errorf("a held pass must record zero mutator calls, got labelEdits=%+v comments=%+v ensure=%+v",
			mut.labelEdits, mut.comments, mut.ensureCalls)
	}
	assertDirEmpty(t, cwd)
}

// TestApplyReconcileMissingStateFileStillReconcilesAndMutates is the
// regression guard that the hold must not catch first runs: a genuinely
// missing state file (StateProbeAbsent) is valid empty initial state, not
// corruption, so a past-grace ticket must still be mutated normally.
func TestApplyReconcileMissingStateFileStillReconcilesAndMutates(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	store := &stateStore{path: filepath.Join(t.TempDir(), "does-not-exist", "reconcile.json")}
	mut := &fakeMutator{}

	// Pass 1: the state file is absent (StateProbeAbsent, valid empty initial
	// state) -- Load must not error, and since this is the ticket's very
	// first observation the pure engine only records it (firstSeen == Now on
	// a first sighting, so grace is trivially not elapsed yet); no mutation
	// is possible on a single first-ever pass regardless of Now, mirroring
	// every other "pass 1 observes, pass 2 acts" test in this file (e.g.
	// TestRunReconcileObservationPersistsThenActs).
	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 0}
	if _, err := applyReconcile(reconcileConfig(), deps, mut, false, nil, store); err != nil {
		t.Fatalf("pass 1: a missing state file must not be treated as corruption, got err: %v", err)
	}
	if len(mut.labelEdits) != 0 {
		t.Fatalf("pass 1 must only observe (no prior state to act on), got %+v", mut.labelEdits)
	}

	// Pass 2: grace has now elapsed on the persisted observation from pass 1
	// -- the hold must not have caught the first run, so reconciliation
	// mutates normally here.
	deps2 := deadWorkingDeps(now.Add(10 * time.Minute))
	deps2.Attempts = map[string]int{"o/r#42": 0}
	res, err := applyReconcile(reconcileConfig(), deps2, mut, false, nil, store)
	if err != nil {
		t.Fatalf("pass 2: unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 1 || !containsStr(mut.labelEdits[0].add, labelPlanned) {
		t.Fatalf("expected the retry mutation to apply once grace elapses from a first run with no prior state, got %+v", mut.labelEdits)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("a first run must not be terminal")
	}
}

func TestApplyRecoveryPropagatesCommentFailure(t *testing.T) {
	mut := commentFailingMutator{}
	mutated, err := applyRecovery(mut, Recovery{
		Ticket:       Ticket{Repo: "o/r", Number: 42},
		AddLabels:    []string{labelPlanned},
		RemoveLabels: []string{labelWorking},
		Comment:      "retry",
	}, nil)
	if err == nil || err.Error() != "comment failed" {
		t.Fatalf("comment error = %v, want comment failed", err)
	}
	if !mutated {
		t.Error("a comment-only failure must still report mutated=true: the label swap landed on GitHub")
	}
}

func TestApplyRecoveryPropagatesLabelFailure(t *testing.T) {
	mutated, err := applyRecovery(failingMutator{}, Recovery{
		Ticket:       Ticket{Repo: "o/r", Number: 42},
		AddLabels:    []string{labelPlanned},
		RemoveLabels: []string{labelWorking},
	}, nil)
	if err == nil || err.Error() != "gh label edit failed" {
		t.Fatalf("label error = %v, want gh label edit failed", err)
	}
	if mutated {
		t.Error("a failed label edit must report mutated=false")
	}
}

type commentFailingMutator struct{}

func (commentFailingMutator) EditLabels(string, int, []string, []string) error { return nil }
func (commentFailingMutator) Comment(string, int, string) error                { return errors.New("comment failed") }
func (commentFailingMutator) EnsureLabels(string, []string) error              { return nil }

// TestApplyReconcilePreservesGraceOnFailedApply is the direct regression test
// for AC #3/#7: when applyRecovery's gh mutation fails, the original
// first-seen grace timestamp must survive into the next pass (not be dropped
// and restarted from Now), and the apply-failure counter must climb — this is
// the concrete bug behind the reported reconcile_pass_failed loop.
func TestApplyReconcilePreservesGraceOnFailedApply(t *testing.T) {
	cfg := reconcileConfig()
	mut := failingMutator{} // fails every EditLabels call
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute) // already past grace
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}}

	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}

	for i := 0; i < 2; i++ {
		deps.Now = start.Add(time.Duration(i) * time.Minute)
		if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err == nil {
			t.Errorf("pass %d: expected the failed apply to surface an error", i+1)
		}
	}

	ts, ok := store.state.Observations["o/r#42"]
	if !ok || !ts.Equal(firstSeen) {
		t.Errorf("the grace clock must survive a failed apply with its original first-seen time preserved, got %v (present=%v), want %v", ts, ok, firstSeen)
	}
	if got := store.state.ApplyFailures["o/r#42"]; got < 2 {
		t.Errorf("ApplyFailures must climb across repeated failed applies, got %d, want >= 2", got)
	}
}

// TestApplyReconcileEscalatesToReconcileStuckAfterApplyRetryBudget is the
// direct regression test for AC #4/#5: once a ticket's apply keeps failing
// for cfg.ApplyRetryBudget consecutive passes, the reconciler must escalate
// it to the reconcile-stuck terminal label (distinct from dispatch-failed)
// instead of looping reconcile_pass_failed forever.
func TestApplyReconcileEscalatesToReconcileStuckAfterApplyRetryBudget(t *testing.T) {
	cfg := reconcileConfig()
	cfg.ApplyRetryBudget = 3
	mut := &escalatingMutator{}
	store := &memStore{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute)
	store.state = ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}

	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}

	// Passes below the budget are expected to surface an apply error each time
	// (TestApplyReconcilePreservesGraceOnFailedApply is the direct regression
	// test for that bounded-but-present error, AC #3/#7) — this test's own
	// contract (AC #4/#5) is that the pass which reaches the budget resolves
	// the ticket to reconcile-stuck and stops erroring, so only the final
	// pass's error is asserted here.
	var res ReconcileResult
	var lastErr error
	for i := 0; i < cfg.ApplyRetryBudget; i++ {
		deps.Now = start.Add(time.Duration(i) * time.Minute)
		res, lastErr = applyReconcile(cfg, deps, mut, false, nil, store)
	}
	if lastErr != nil {
		t.Errorf("the escalating pass must not surface an error once reconcile-stuck is successfully applied: %v", lastErr)
	}

	foundEscalation := false
	for _, e := range mut.labelEdits {
		if containsStr(e.add, labelReconcileStuck) && containsStr(e.remove, labelWorking) {
			foundEscalation = true
		}
	}
	if !foundEscalation {
		t.Errorf("expected an EditLabels call adding %q and removing %q after %d failed apply passes, got %+v",
			labelReconcileStuck, labelWorking, cfg.ApplyRetryBudget, mut.labelEdits)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("an escalated ticket must be surfaced in Failed for immediate badging")
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("the grace observation must be dropped once escalation succeeds")
	}
	if _, ok := store.state.ApplyFailures["o/r#42"]; ok {
		t.Error("the apply-failure counter must be dropped once escalation succeeds")
	}
}

// TestApplyReconcileEscalationDoesNotDuplicateFailedEntry is the direct
// regression test for code-review finding #1: unlike
// TestApplyReconcileEscalatesToReconcileStuckAfterApplyRetryBudget (which
// drives a RecoveryRetry apply failure — a kind the pure engine never adds to
// result.Failed on its own), this drives a RecoveryFailed apply failure
// (attempts already at RetryBudget). The pure engine unconditionally appends
// that ticket to result.Failed before applyReconcile ever attempts to apply
// it, so once the apply-retry budget is exhausted and escalation to
// reconcile-stuck succeeds, the ticket must appear exactly once in
// result.Failed — not twice.
func TestApplyReconcileEscalationDoesNotDuplicateFailedEntry(t *testing.T) {
	cfg := reconcileConfig()
	cfg.ApplyRetryBudget = 3
	mut := &escalatingMutator{}
	store := &memStore{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute)
	store.state = ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}

	deps := deadWorkingDeps(start)
	// Attempts already at RetryBudget (2) → RecoveryFailed (Working→
	// dispatch-failed), which the pure engine appends to Failed unconditionally.
	deps.Attempts = map[string]int{"o/r#42": 2}

	var res ReconcileResult
	for i := 0; i < cfg.ApplyRetryBudget; i++ {
		deps.Now = start.Add(time.Duration(i) * time.Minute)
		res, _ = applyReconcile(cfg, deps, mut, false, nil, store)
	}

	count := 0
	for _, f := range res.Failed {
		if f.Repo == "o/r" && f.Number == 42 {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 Failed entry for #42 after escalation succeeds, got %d: %+v", count, res.Failed)
	}
}

// TestApplyReconcileClearsStaleApplyFailuresWhenTicketBecomesHealthy is the
// direct regression test for code-review finding #2: applyFailures must be
// cleared for a ticket that produces no recovery at all this pass (healthy
// again), mirroring how the pure engine already drops Observations for a
// healthy ticket — otherwise a later, unrelated stranding episode for the same
// ticket would inherit the stale counter and escalate prematurely.
func TestApplyReconcileClearsStaleApplyFailuresWhenTicketBecomesHealthy(t *testing.T) {
	cfg := reconcileConfig()
	mut := failingMutator{} // fails every EditLabels call
	store := &memStore{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute)
	store.state = ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}

	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}

	// Pass 1: apply fails, applyFailures climbs.
	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err == nil {
		t.Fatal("expected pass 1's failed apply to surface an error")
	}
	if store.state.ApplyFailures["o/r#42"] == 0 {
		t.Fatalf("expected applyFailures to climb after a failed apply, got %+v", store.state.ApplyFailures)
	}

	// Pass 2: the window is live again → the ticket is healthy, no recovery at
	// all is produced for it this pass.
	deps2 := deadWorkingDeps(start.Add(time.Minute))
	deps2.Snapshot = &watch.StateSnapshot{Windows: []watch.WindowState{{WindowName: "42-x", Status: "running"}}}
	if _, err := applyReconcile(cfg, deps2, &fakeMutator{}, false, nil, store); err != nil {
		t.Fatalf("pass 2 returned unexpected error: %v", err)
	}

	if _, ok := store.state.ApplyFailures["o/r#42"]; ok {
		t.Errorf("a healthy ticket must clear its stale apply-failure counter, got %+v", store.state.ApplyFailures)
	}
}

// TestApplyReconcileDoesNotClearStaleApplyFailuresWhenTicketIsMerelyDeferred
// is the direct regression test for the follow-up fix to code-review finding
// #2: "no recovery this pass" is not by itself proof the ticket is healthy
// again. When the pure engine defers a verdict (here: a nil Snapshot, i.e.
// the daemon is unreachable) it deliberately carries the grace clock forward
// into NextObservations rather than dropping it — unlike a genuinely healthy
// ticket, which drops the observation entirely. The stale-clear loop must
// distinguish the two: it must not clear applyFailures for a merely-deferred
// ticket, or a ticket whose apply keeps failing could take far longer than
// cfg.ApplyRetryBudget passes to escalate (or never escalate) while outages
// and partial recoveries interleave.
func TestApplyReconcileDoesNotClearStaleApplyFailuresWhenTicketIsMerelyDeferred(t *testing.T) {
	cfg := reconcileConfig()
	mut := failingMutator{} // fails every EditLabels call
	store := &memStore{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute)
	store.state = ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}

	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}

	// Pass 1: apply fails, applyFailures climbs (same as the healthy-ticket
	// test's pass 1) — Working label is never actually removed since the
	// label edit failed, so the ticket is still Working going into pass 2.
	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err == nil {
		t.Fatal("expected pass 1's failed apply to surface an error")
	}
	if store.state.ApplyFailures["o/r#42"] == 0 {
		t.Fatalf("expected applyFailures to climb after a failed apply, got %+v", store.state.ApplyFailures)
	}

	// Pass 2: the daemon is unreachable (Snapshot == nil) — Reconcile defers
	// rather than deciding health, and produces no Recovery for the ticket at
	// all (indistinguishable, by recovery count alone, from "healthy").
	deps2 := deadWorkingDeps(start.Add(time.Minute))
	deps2.Snapshot = nil
	if _, err := applyReconcile(cfg, deps2, &fakeMutator{}, false, nil, store); err != nil {
		t.Fatalf("pass 2 returned unexpected error: %v", err)
	}

	if _, ok := store.state.ApplyFailures["o/r#42"]; !ok {
		t.Error("a merely-deferred ticket (daemon unreachable) must NOT clear its stale apply-failure counter")
	}
	if _, ok := store.state.Observations["o/r#42"]; !ok {
		t.Error("a merely-deferred ticket must carry its grace observation forward, not drop it")
	}
}

// TestApplyReconcileCommentOnlyFailureDoesNotBumpApplyFailuresOrReinjectGrace
// is the direct regression test for silent-failure-hunter finding #3: when
// only the trailing comment fails (the label mutation itself landed on
// GitHub), applyReconcile must not treat it as an unresolved apply failure —
// applyFailures must not climb and the grace observation must not be
// re-injected — even though the error still surfaces for that pass.
func TestApplyReconcileCommentOnlyFailureDoesNotBumpApplyFailuresOrReinjectGrace(t *testing.T) {
	cfg := reconcileConfig()
	mut := commentFailingMutator{} // EditLabels/EnsureLabels succeed, Comment fails
	store := &memStore{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	firstSeen := start.Add(-10 * time.Minute)
	store.state = ReconcileState{Observations: map[string]time.Time{"o/r#42": firstSeen}}

	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}

	_, err := applyReconcile(cfg, deps, mut, false, nil, store)
	if err == nil {
		t.Fatal("a comment-only failure must still surface via the returned error")
	}

	if _, ok := store.state.ApplyFailures["o/r#42"]; ok {
		t.Errorf("a comment-only failure must not bump applyFailures (the label mutation succeeded), got %+v", store.state.ApplyFailures)
	}
	if _, ok := store.state.Observations["o/r#42"]; ok {
		t.Error("a comment-only failure must not re-inject the grace observation: the label mutation already landed and the ticket left Working")
	}
}

// TestApplyReconcileTerminalReconcileStuckProducesNoErrorOrMutation is the
// runner-level half of AC #6: a ticket already carrying reconcile-stuck must
// stop causing reconcile_pass_failed to resurface — no recovery, no gh call,
// no error.
func TestApplyReconcileTerminalReconcileStuckProducesNoErrorOrMutation(t *testing.T) {
	cfg := reconcileConfig()
	mut := &fakeMutator{}
	store := &memStore{}
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := reconcileDeps{
		Tickets:  []Ticket{{Repo: "o/r", Number: 42, Labels: []string{labelReconcileStuck}}},
		Snapshot: &watch.StateSnapshot{},
		Attempts: map[string]int{},
		Now:      now,
	}

	res, err := applyReconcile(cfg, deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("a terminal reconcile-stuck ticket must not resurface reconcile_pass_failed, got %v", err)
	}
	if len(res.Recoveries) != 0 {
		t.Errorf("a terminal ticket must produce no recovery, got %+v", res.Recoveries)
	}
	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
		t.Errorf("a terminal ticket must never be mutated again, got edits=%+v comments=%+v", mut.labelEdits, mut.comments)
	}
}

// TestApplyReconcileEnsuresLabelsBeforeEditingOnFirstFailure is the direct
// regression test for AC #2: the first time a ticket needs a managed
// terminal label (e.g. dispatch-failed), the reconciler must ensure the
// label exists before attempting to add it, so a repo that never had the
// label pre-created doesn't hard-fail the gh mutation.
func TestApplyReconcileEnsuresLabelsBeforeEditingOnFirstFailure(t *testing.T) {
	cfg := reconcileConfig()
	mut := &fakeMutator{}
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)}}}

	deps := deadWorkingDeps(now)
	deps.Attempts = map[string]int{"o/r#42": 2} // at budget → dispatch-failed, a label that may not yet exist

	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err != nil {
		t.Fatalf("applyReconcile returned unexpected error: %v", err)
	}

	if len(mut.ensureCalls) == 0 {
		t.Fatalf("expected EnsureLabels to be called before the first dispatch-failed label edit, got none (edits=%+v)", mut.labelEdits)
	}
	if len(mut.callOrder) == 0 || mut.callOrder[0] != "ensure" {
		t.Errorf("EnsureLabels must be called before EditLabels, got call order %v", mut.callOrder)
	}
	if !containsStr(mut.ensureCalls[0].names, labelDispatchFailed) {
		t.Errorf("expected %q among the ensured labels, got %v", labelDispatchFailed, mut.ensureCalls[0].names)
	}
}

// TestApplyReconcileSessionlessReachesDispatchFailedWithoutLooping is the
// runner-level regression test for AC #5: a ticket dispatched to a window
// that has since disappeared (no pane, no session) must reach dispatch-failed
// within a bounded number of passes when the mutator succeeds, never
// resurfacing reconcile_pass_failed along the way.
func TestApplyReconcileSessionlessReachesDispatchFailedWithoutLooping(t *testing.T) {
	cfg := reconcileConfig() // GracePeriod 5m, RetryBudget 2
	store := &memStore{}
	mut := &fakeMutator{}
	start := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)

	// Pass 1: signal just observed, grace not elapsed → no mutation.
	deps := deadWorkingDeps(start)
	deps.Attempts = map[string]int{"o/r#42": 0}
	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err != nil {
		t.Fatalf("pass 1: unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 0 {
		t.Fatalf("pass 1 must wait out grace, got %+v", mut.labelEdits)
	}

	// Pass 2: grace elapsed, 0 durable attempts so far → retry (Working→Planned).
	deps = deadWorkingDeps(start.Add(10 * time.Minute))
	deps.Attempts = map[string]int{"o/r#42": 0}
	res, err := applyReconcile(cfg, deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("pass 2: unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 1 || !containsStr(mut.labelEdits[0].add, labelPlanned) {
		t.Fatalf("pass 2 must retry, got %+v", mut.labelEdits)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("pass 2 must not yet be terminal")
	}

	// Pass 3: the retry resolved the prior observation (pure-engine behavior:
	// the recovered ticket is assumed to have left Working), so the grace
	// clock legitimately restarts here — this harness re-presents the same
	// still-"Working" fixture ticket (no real dispatcher re-dispatches it),
	// so this pass is the fresh observation, not yet elapsed.
	deps = deadWorkingDeps(start.Add(10 * time.Minute))
	deps.Attempts = map[string]int{"o/r#42": 0}
	if _, err := applyReconcile(cfg, deps, mut, false, nil, store); err != nil {
		t.Fatalf("pass 3: unexpected error: %v", err)
	}
	if len(mut.labelEdits) != 1 {
		t.Fatalf("pass 3 must wait out the restarted grace, got %+v", mut.labelEdits)
	}

	// Pass 4: grace has elapsed again and the durable attempt count now
	// reflects the failed retry (2, at budget) → dispatch-failed, terminal,
	// no error — reached within a bounded number of passes, never looping.
	deps = deadWorkingDeps(start.Add(15 * time.Minute))
	deps.Attempts = map[string]int{"o/r#42": 2}
	res, err = applyReconcile(cfg, deps, mut, false, nil, store)
	if err != nil {
		t.Fatalf("pass 4: unexpected error (must not resurface reconcile_pass_failed): %v", err)
	}
	if len(mut.labelEdits) != 2 || !containsStr(mut.labelEdits[1].add, labelDispatchFailed) {
		t.Fatalf("pass 4 must reach dispatch-failed, got %+v", mut.labelEdits)
	}
	if !hasFailed(res, "o/r", 42) {
		t.Error("ticket must be terminal (Failed) by pass 4, within a bounded number of passes")
	}
}

// TestLabelAlreadyExistsClassifiesGHOutput is the unit test for the
// lessons-learned-mandated classification: "already exists" in gh's output is
// success, everything else (auth/network failure) must surface as an error —
// never inferred from a blanket exec error.
// TestGHMutatorEnsureLabelsCachesConfirmed verifies GHMutator.EnsureLabels
// caches a (repo, name) once it's confirmed to exist (created, or already
// existed), so a later pass never re-shells `gh label create` for the same
// key — but a genuine create failure is never cached and is retried on the
// next call.
func TestGHMutatorEnsureLabelsCachesConfirmed(t *testing.T) {
	var calls []string
	fail := map[string]bool{}
	m := &GHMutator{
		createLabel: func(repo, name, color, description string) error {
			calls = append(calls, repo+"/"+name)
			if fail[repo+"/"+name] {
				return errors.New("gh: authentication required. run `gh auth login`")
			}
			return nil
		},
	}

	// First call confirms dispatch-failed in o/r: create is invoked.
	if err := m.EnsureLabels("o/r", []string{labelDispatchFailed}); err != nil {
		t.Fatalf("EnsureLabels: %v", err)
	}
	// Second call for the same (repo, name): cache hit, no additional call.
	if err := m.EnsureLabels("o/r", []string{labelDispatchFailed}); err != nil {
		t.Fatalf("EnsureLabels: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 create call for o/r/%s, got %d: %v", labelDispatchFailed, len(calls), calls)
	}

	// A different, not-yet-confirmed label triggers its own create call.
	if err := m.EnsureLabels("o/r", []string{labelPlanInvalid}); err != nil {
		t.Fatalf("EnsureLabels: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 create calls after a new label, got %d: %v", len(calls), calls)
	}

	// A genuine failure must surface and must NOT be cached: a subsequent
	// call for the same key must retry (invoke create again).
	fail["o2/r2/"+labelReconcileStuck] = true
	if err := m.EnsureLabels("o2/r2", []string{labelReconcileStuck}); err == nil {
		t.Fatal("expected EnsureLabels to return the genuine create failure")
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 create calls after the failing call, got %d: %v", len(calls), calls)
	}
	if err := m.EnsureLabels("o2/r2", []string{labelReconcileStuck}); err == nil {
		t.Fatal("expected the retried EnsureLabels call to still fail (not cached)")
	}
	if len(calls) != 4 {
		t.Fatalf("expected the failed key to be retried (4 total create calls), got %d: %v", len(calls), calls)
	}
}

func TestLabelAlreadyExistsClassifiesGHOutput(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   bool
	}{
		{"already exists is success", "GraphQL: label already exists (createLabel)", true},
		{"auth failure is a genuine error", "gh: authentication required. run `gh auth login`", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := labelAlreadyExists(tc.output); got != tc.want {
				t.Errorf("labelAlreadyExists(%q) = %v, want %v", tc.output, got, tc.want)
			}
		})
	}
}

// -- #1292: the launch-ID probe (resolveLaunchVerdicts) -----------------------

// probeCall is one launchProbeFn invocation.
type probeCall struct{ rt, container, id string }

// launchSeams records every call into the two probe seams and answers them from
// the supplied funcs. A nil list func makes any listing call a test failure.
type launchSeams struct {
	probeCalls []probeCall
	listCalls  []string // the runtime of each running-container listing
}

func stubLaunchSeams(t *testing.T, probe func(ctx context.Context, c probeCall) ([]sandbox.ProcTarget, error), list func(ctx context.Context, rt string) ([]string, error)) *launchSeams {
	t.Helper()
	s := &launchSeams{}
	restoreProbe, restoreList := launchProbeFn, runningContainersFn
	launchProbeFn = func(ctx context.Context, rt, container, id string) ([]sandbox.ProcTarget, error) {
		c := probeCall{rt, container, id}
		s.probeCalls = append(s.probeCalls, c)
		return probe(ctx, c)
	}
	runningContainersFn = func(ctx context.Context, rt string) ([]string, error) {
		s.listCalls = append(s.listCalls, rt)
		if list == nil {
			t.Errorf("unexpected running-container listing on %s", rt)
			return nil, errors.New("unexpected listing")
		}
		return list(ctx, rt)
	}
	t.Cleanup(func() { launchProbeFn, runningContainersFn = restoreProbe, restoreList })
	return s
}

// launchTicket is an eligible ticket: Working, recorded launch, complete
// open-PR probe, no open PR.
func launchTicket(number int, launch RecordedLaunch) Ticket {
	return Ticket{Repo: "o/r", Number: number, Labels: []string{"Working", "Planned"}, Launch: launch}
}

func emptySnapshot() *watch.StateSnapshot { return &watch.StateSnapshot{} }

// TestResolveLaunchVerdicts_ProbeOutcomes is the verdict matrix, including the
// edge cases: unreadable processes with a match are live and without one defer,
// a container missing from a successful running listing is dead (stopped
// containers included), a failed listing defers, and a container that is still
// running while the probe keeps failing is not proven dead.
func TestResolveLaunchVerdicts_ProbeOutcomes(t *testing.T) {
	procs := []sandbox.ProcTarget{{PID: "7", Start: "100"}}
	unreadable := fmt.Errorf("1 process(es) unreadable: %w", sandbox.ErrUnreadableProcesses)
	probeFailed := errors.New("docker exec launch probe: exit status 1")
	tests := []struct {
		name          string
		probeProcs    []sandbox.ProcTarget
		probeErr      error
		running       []string
		listErr       error
		want          LaunchVerdict
		wantListCalls int
	}{
		{name: "a matching process is live", probeProcs: procs, want: LaunchVerdictLive},
		{name: "no matching process is dead", want: LaunchVerdictDead},
		{name: "unreadable processes beside a match are live", probeProcs: procs, probeErr: unreadable, want: LaunchVerdictLive},
		{name: "unreadable processes and no match cannot prove death", probeErr: unreadable, want: LaunchVerdictUnknown},
		{name: "probe error, container absent from the listing is dead", probeErr: probeFailed, running: []string{"claude-cenci-other"}, want: LaunchVerdictDead, wantListCalls: 1},
		{name: "probe error, stopped container (empty listing) is dead", probeErr: probeFailed, running: nil, want: LaunchVerdictDead, wantListCalls: 1},
		{name: "probe error, container still running is not proven dead", probeErr: probeFailed, running: []string{testLaunchContainer}, want: LaunchVerdictUnknown, wantListCalls: 1},
		{name: "probe error and failed listing is unknown", probeErr: probeFailed, listErr: errors.New("docker ps: exit status 1"), want: LaunchVerdictUnknown, wantListCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return tt.probeProcs, tt.probeErr },
				func(context.Context, string) ([]string, error) { return tt.running, tt.listErr })

			got := resolveLaunchVerdicts([]Ticket{launchTicket(42, testLaunch)}, emptySnapshot(), io.Discard)

			if got["o/r#42"] != tt.want {
				t.Errorf("verdict = %q, want %q", got["o/r#42"], tt.want)
			}
			want := []probeCall{{testLaunchRuntime, testLaunchContainer, testLaunchID}}
			if !reflect.DeepEqual(s.probeCalls, want) {
				t.Errorf("probe calls = %+v, want exactly %+v (the recorded triple, once)", s.probeCalls, want)
			}
			if len(s.listCalls) != tt.wantListCalls {
				t.Errorf("listing calls = %v, want %d", s.listCalls, tt.wantListCalls)
			}
		})
	}
}

// TestResolveLaunchVerdicts_InferredDeadFromFailedProbeIsLogged: a dead verdict
// inferred from a failed probe plus a container absent from a successful listing
// is a judgement call, so it leaves exactly one log line naming the ticket and
// the bounded error, never a recorded launch ID, container or runtime value. A
// dead verdict from an authoritative empty probe stays silent.
func TestResolveLaunchVerdicts_InferredDeadFromFailedProbeIsLogged(t *testing.T) {
	probeFailed := errors.New("exec launch probe: exit status 1")
	tests := []struct {
		name     string
		probeErr error
		wantLog  string
	}{
		{
			name:     "failed probe, container absent from the listing",
			probeErr: probeFailed,
			wantLog:  "reconcile: #42 launch probe failed (exec launch probe: exit status 1), container absent from running list, treating as dead\n",
		},
		{name: "authoritative empty probe is silent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return nil, tt.probeErr },
				func(context.Context, string) ([]string, error) { return []string{"claude-cenci-other"}, nil })
			var buf bytes.Buffer

			got := resolveLaunchVerdicts([]Ticket{launchTicket(42, testLaunch)}, emptySnapshot(), &buf)

			if got["o/r#42"] != LaunchVerdictDead {
				t.Fatalf("verdict = %q, want dead", got["o/r#42"])
			}
			if buf.String() != tt.wantLog {
				t.Errorf("log = %q, want %q", buf.String(), tt.wantLog)
			}
			for _, secret := range []string{testLaunchID, testLaunchContainer, testLaunchRuntime} {
				if strings.Contains(buf.String(), secret) {
					t.Errorf("log %q echoes the recorded value %q", buf.String(), secret)
				}
			}
		})
	}
}

// TestResolveLaunchVerdicts_Eligibility covers AC7: the probe seam is called at
// most once per ticket, and not at all for a ticket that lacks Working, has no
// recorded launch, has a nil snapshot, an incomplete open-PR probe or an open
// PR, or already carries a terminal label. An ineligible ticket gets no verdict
// and costs no log line, even when its recorded values are junk.
func TestResolveLaunchVerdicts_Eligibility(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*Ticket)
		nilSnap   bool
		wantCalls int
	}{
		{name: "eligible", mutate: func(*Ticket) {}, wantCalls: 1},
		{name: "no Working label", mutate: func(tk *Ticket) { tk.Labels = []string{"Planned"} }},
		{name: "no recorded launch", mutate: func(tk *Ticket) { tk.Launch = RecordedLaunch{} }},
		{name: "nil snapshot", mutate: func(*Ticket) {}, nilSnap: true},
		{name: "open-PR probe truncated", mutate: func(tk *Ticket) { tk.OpenPRProbe = OpenPRProbeTruncated }},
		{name: "open-PR probe timed out", mutate: func(tk *Ticket) { tk.OpenPRProbe = OpenPRProbeTimeout }},
		{name: "has an open PR", mutate: func(tk *Ticket) { tk.HasOpenPR = true }},
		{name: "dispatch-failed", mutate: func(tk *Ticket) { tk.Labels = append(tk.Labels, labelDispatchFailed) }},
		{name: "plan-invalid", mutate: func(tk *Ticket) { tk.Labels = append(tk.Labels, labelPlanInvalid) }},
		{name: "reconcile-stuck", mutate: func(tk *Ticket) { tk.Labels = append(tk.Labels, labelReconcileStuck) }},
		{name: "ineligible with a junk triple stays silent", mutate: func(tk *Ticket) {
			tk.Labels = []string{"Planned"}
			tk.Launch = RecordedLaunch{ID: "junk", Container: "; rm -rf /", Runtime: "sh"}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) {
					return []sandbox.ProcTarget{{PID: "7"}}, nil
				},
				nil)
			tk := launchTicket(42, testLaunch)
			tt.mutate(&tk)
			snap := emptySnapshot()
			if tt.nilSnap {
				snap = nil
			}
			var buf bytes.Buffer

			got := resolveLaunchVerdicts([]Ticket{tk}, snap, &buf)

			if len(s.probeCalls) != tt.wantCalls {
				t.Errorf("probe calls = %d, want %d", len(s.probeCalls), tt.wantCalls)
			}
			if _, ok := got["o/r#42"]; ok != (tt.wantCalls == 1) {
				t.Errorf("verdict present = %v, want %v", ok, tt.wantCalls == 1)
			}
			if tt.wantCalls == 0 && buf.Len() != 0 {
				t.Errorf("an ineligible ticket must log nothing, got %q", buf.String())
			}
		})
	}
}

// TestResolveLaunchVerdicts_ProbesEachTicketOncePerPass: several eligible
// tickets, each probed exactly once, each under its own key even when two
// repos reuse a number.
func TestResolveLaunchVerdicts_ProbesEachTicketOncePerPass(t *testing.T) {
	s := stubLaunchSeams(t,
		func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return nil, nil },
		nil)
	other := testLaunch
	other.ID = "fedcba9876543210fedcba9876543210"
	a := launchTicket(42, testLaunch)
	b := launchTicket(43, other)
	c := launchTicket(42, other)
	c.Repo = "o/s"

	got := resolveLaunchVerdicts([]Ticket{a, b, c}, emptySnapshot(), io.Discard)

	if len(s.probeCalls) != 3 {
		t.Errorf("probe calls = %+v, want 3 (one per ticket)", s.probeCalls)
	}
	for _, key := range []string{"o/r#42", "o/r#43", "o/s#42"} {
		if got[key] != LaunchVerdictDead {
			t.Errorf("verdict[%s] = %q, want dead", key, got[key])
		}
	}
}

// TestResolveLaunchVerdicts_InvalidRecordedTripleNeverReachesExec covers AC12:
// a recorded triple that fails any re-validation, or is incomplete, is never
// handed to either seam (so never to an exec argv), earns no verdict (the ticket
// falls back to the window-name rule) and costs exactly one log line that names
// the ticket and echoes no recorded value.
func TestResolveLaunchVerdicts_InvalidRecordedTripleNeverReachesExec(t *testing.T) {
	tests := []struct {
		name   string
		launch RecordedLaunch
		leak   string // a fragment of the junk that must not reach the log
	}{
		{"uppercase launch ID", RecordedLaunch{ID: "0123456789ABCDEF0123456789ABCDEF", Container: testLaunchContainer, Runtime: testLaunchRuntime}, "0123456789ABCDEF"},
		{"31-character launch ID", RecordedLaunch{ID: testLaunchID[:31], Container: testLaunchContainer, Runtime: testLaunchRuntime}, testLaunchID[:31]},
		{"hostile container name", RecordedLaunch{ID: testLaunchID, Container: "claude-cenci-x; touch /tmp/pwn", Runtime: testLaunchRuntime}, "touch /tmp/pwn"},
		{"foreign container name", RecordedLaunch{ID: testLaunchID, Container: "nginx", Runtime: testLaunchRuntime}, "nginx"},
		{"unsupported runtime", RecordedLaunch{ID: testLaunchID, Container: testLaunchContainer, Runtime: "sh"}, "sh"},
		{"missing launch ID", RecordedLaunch{Container: testLaunchContainer, Runtime: testLaunchRuntime}, ""},
		{"missing container", RecordedLaunch{ID: testLaunchID, Runtime: testLaunchRuntime}, ""},
		{"missing runtime", RecordedLaunch{ID: testLaunchID, Container: testLaunchContainer}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return nil, nil },
				nil)
			var buf bytes.Buffer

			got := resolveLaunchVerdicts([]Ticket{launchTicket(42, tt.launch)}, emptySnapshot(), &buf)

			if len(s.probeCalls) != 0 || len(s.listCalls) != 0 {
				t.Errorf("seams called (probe %+v, listing %v), want neither", s.probeCalls, s.listCalls)
			}
			if v, ok := got["o/r#42"]; ok {
				t.Errorf("verdict = %q, want none (window-name rule)", v)
			}
			if lines := strings.Count(buf.String(), "\n"); lines != 1 || !strings.Contains(buf.String(), "#42") {
				t.Errorf("log = %q, want exactly one line naming #42", buf.String())
			}
			if tt.leak != "" && strings.Contains(buf.String(), tt.leak) {
				t.Errorf("log %q echoes the recorded value %q", buf.String(), tt.leak)
			}
		})
	}
}

// TestResolveLaunchVerdicts_ListsRunningContainersOncePerRuntime: after probe
// errors, one listing per runtime per pass answers every ticket on that
// runtime, success or failure alike.
func TestResolveLaunchVerdicts_ListsRunningContainersOncePerRuntime(t *testing.T) {
	tests := []struct {
		name      string
		running   []string
		listErr   error
		wantA     LaunchVerdict // the ticket whose container is in `running`
		wantB     LaunchVerdict // a docker ticket whose container is not
		wantPodm  LaunchVerdict // the podman ticket (its listing is a separate call)
		wantCalls []string
	}{
		{"successful listing", []string{"claude-cenci-a"}, nil, LaunchVerdictUnknown, LaunchVerdictDead, LaunchVerdictUnknown, []string{"docker", "podman"}},
		{"failed listing defers every ticket on that runtime", nil, errors.New("docker ps: boom"), LaunchVerdictUnknown, LaunchVerdictUnknown, LaunchVerdictUnknown, []string{"docker", "podman"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return nil, errors.New("probe failed") },
				func(_ context.Context, rt string) ([]string, error) {
					if rt == "podman" {
						return []string{"claude-cenci-c"}, nil
					}
					return tt.running, tt.listErr
				})
			launchOn := func(container, rt string) RecordedLaunch {
				return RecordedLaunch{ID: testLaunchID, Container: container, Runtime: rt}
			}

			got := resolveLaunchVerdicts([]Ticket{
				launchTicket(1, launchOn("claude-cenci-a", "docker")),
				launchTicket(2, launchOn("claude-cenci-b", "docker")),
				launchTicket(3, launchOn("claude-cenci-c", "podman")),
			}, emptySnapshot(), io.Discard)

			if !reflect.DeepEqual(s.listCalls, tt.wantCalls) {
				t.Errorf("listing calls = %v, want %v (one per runtime)", s.listCalls, tt.wantCalls)
			}
			for key, want := range map[string]LaunchVerdict{"o/r#1": tt.wantA, "o/r#2": tt.wantB, "o/r#3": tt.wantPodm} {
				if got[key] != want {
					t.Errorf("verdict[%s] = %q, want %q", key, got[key], want)
				}
			}
		})
	}
}

// TestResolveLaunchVerdicts_DeadlineHitDefers covers AC9 through the seam: a
// probe that blocks past the pass budget yields the unknown verdict, the ticket
// behind it is not probed at all once the budget is spent, and no listing is
// consulted on an expired context.
func TestResolveLaunchVerdicts_DeadlineHitDefers(t *testing.T) {
	restore := launchProbePassTimeout
	launchProbePassTimeout = 50 * time.Millisecond
	t.Cleanup(func() { launchProbePassTimeout = restore })
	s := stubLaunchSeams(t,
		func(ctx context.Context, _ probeCall) ([]sandbox.ProcTarget, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		nil)

	got := resolveLaunchVerdicts([]Ticket{launchTicket(42, testLaunch), launchTicket(43, testLaunch)}, emptySnapshot(), io.Discard)

	for _, key := range []string{"o/r#42", "o/r#43"} {
		if got[key] != LaunchVerdictUnknown {
			t.Errorf("verdict[%s] = %q, want unknown", key, got[key])
		}
	}
	if len(s.probeCalls) != 1 {
		t.Errorf("probe calls = %+v, want only the first (the budget was spent)", s.probeCalls)
	}
}

// writeFakeRuntime installs a docker and a podman that run body, as the only
// PATH entries.
func writeFakeRuntime(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"docker", "podman"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// TestResolveLaunchVerdicts_HungRuntimeBinaryIsCutOff covers AC9 end to end:
// with the real default seams, a runtime binary that never answers is killed at
// the pass budget and the ticket defers.
func TestResolveLaunchVerdicts_HungRuntimeBinaryIsCutOff(t *testing.T) {
	restore := launchProbePassTimeout
	launchProbePassTimeout = 200 * time.Millisecond
	t.Cleanup(func() { launchProbePassTimeout = restore })
	writeFakeRuntime(t, `while :; do :; done`) // a builtin loop: no grandchild keeps the pipes open

	start := time.Now()
	got := resolveLaunchVerdicts([]Ticket{launchTicket(42, testLaunch)}, emptySnapshot(), io.Discard)

	if got["o/r#42"] != LaunchVerdictUnknown {
		t.Errorf("verdict = %q, want unknown", got["o/r#42"])
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("resolve took %v, want it bounded by the pass budget", elapsed)
	}
}

// TestResolveLaunchVerdicts_FakeRuntimeBinary drives the real default seams
// against windowproctest's fake docker/podman: the exact argv a probe sends
// (AC9: the existing ListLaunchProcesses, no second environ scan), the one
// running-container listing after a failed probe, nothing at all for an invalid
// triple, and never a kill-window or a kill/signal (AC8).
func TestResolveLaunchVerdicts_FakeRuntimeBinary(t *testing.T) {
	probeLine := func(f windowproctest.Flavor) string {
		return f.Runtime + " exec -u dev " + f.Container + " sh -c " + windowproctest.LaunchProbeToken + " _ " + testLaunchID
	}
	tests := []struct {
		name      string
		spec      func(f windowproctest.Flavor) windowproctest.Spec
		launch    func(f windowproctest.Flavor) RecordedLaunch
		want      LaunchVerdict
		wantCalls func(f windowproctest.Flavor) []string
	}{
		{
			name: "a process carrying the ID is live",
			spec: func(f windowproctest.Flavor) windowproctest.Spec {
				return f.SandboxSpec(testLaunchID, "1", windowproctest.Proc{PID: "700", Start: "5"})
			},
			want:      LaunchVerdictLive,
			wantCalls: func(f windowproctest.Flavor) []string { return []string{probeLine(f)} },
		},
		{
			name:      "no process carrying the ID is dead",
			spec:      func(f windowproctest.Flavor) windowproctest.Spec { return f.SandboxSpec(testLaunchID, "1") },
			want:      LaunchVerdictDead,
			wantCalls: func(f windowproctest.Flavor) []string { return []string{probeLine(f)} },
		},
		{
			name: "unreadable processes beside a match are live",
			spec: func(f windowproctest.Flavor) windowproctest.Spec {
				s := f.SandboxSpec(testLaunchID, "1", windowproctest.Proc{PID: "700", Start: "5"})
				s.Unreadable = map[string][]string{testLaunchID: {"800"}}
				return s
			},
			want:      LaunchVerdictLive,
			wantCalls: func(f windowproctest.Flavor) []string { return []string{probeLine(f)} },
		},
		{
			name: "unreadable processes alone defer",
			spec: func(f windowproctest.Flavor) windowproctest.Spec {
				s := f.SandboxSpec(testLaunchID, "1")
				s.Unreadable = map[string][]string{testLaunchID: {"800"}}
				return s
			},
			want:      LaunchVerdictUnknown,
			wantCalls: func(f windowproctest.Flavor) []string { return []string{probeLine(f)} },
		},
		{
			name: "a failed exec and an empty running listing is a gone container, dead",
			spec: func(f windowproctest.Flavor) windowproctest.Spec {
				s := f.SandboxSpec(testLaunchID, "1")
				s.ProbeFails = true
				return s
			},
			want: LaunchVerdictDead,
			wantCalls: func(f windowproctest.Flavor) []string {
				return []string{probeLine(f), f.Runtime + " ps --format {{.Names}}"}
			},
		},
		{
			name: "an invalid recorded triple reaches no binary at all",
			spec: func(f windowproctest.Flavor) windowproctest.Spec { return f.SandboxSpec(testLaunchID, "1") },
			launch: func(f windowproctest.Flavor) RecordedLaunch {
				return RecordedLaunch{ID: testLaunchID, Container: f.Container + "; reboot", Runtime: f.Runtime}
			},
			want:      LaunchVerdictNone,
			wantCalls: func(windowproctest.Flavor) []string { return nil },
		},
	}
	for _, tt := range tests {
		for _, f := range windowproctest.Flavors {
			t.Run(tt.name+"/"+f.Name, func(t *testing.T) {
				fakes := windowproctest.Install(t, tt.spec(f))
				launch := RecordedLaunch{ID: testLaunchID, Container: f.Container, Runtime: f.Runtime}
				if tt.launch != nil {
					launch = tt.launch(f)
				}

				got := resolveLaunchVerdicts([]Ticket{launchTicket(42, launch)}, emptySnapshot(), io.Discard)

				if got["o/r#42"] != tt.want {
					t.Errorf("verdict = %q, want %q", got["o/r#42"], tt.want)
				}
				calls := fakes.Calls(t)
				if want := tt.wantCalls(f); !slices.Equal(calls, want) {
					t.Errorf("call log = %q, want %q", calls, want)
				}
				for _, c := range calls {
					if strings.Contains(c, "kill") {
						t.Errorf("call %q signals or kills; the reconciler must never do either", c)
					}
				}
			})
		}
	}
}

// -- #1292: RunReconcileOnce wiring -------------------------------------------

// TestRunReconcileOnce_LaunchProbeWiring runs a whole pass over a real state
// file: the collector reads the recorded triple, the probe judges it, and the
// verdict decides the recovery. Through the two Working-gated branches the
// window name stops mattering for a ticket with a recorded launch (dead beside a
// running window recovers with the dead-in-pane comment; live with no window is
// left alone; a failed probe defers with its grace observation intact), and an
// unreadable state file falls back to the window-name rule with one log line
// and never defers on its own.
func TestRunReconcileOnce_LaunchProbeWiring(t *testing.T) {
	stateWithLaunch := `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"runId":"r1","launchId":"` + testLaunchID + `","container":"` + testLaunchContainer + `","runtime":"` + testLaunchRuntime + `"}}`
	probeFailed := errors.New("docker exec launch probe: exit status 1")
	tests := []struct {
		name          string
		state         string
		windows       []watch.WindowState
		probeProcs    []sandbox.ProcTarget
		probeErr      error
		wantProbes    int
		wantRecovery  bool
		wantComment   []string
		wantObsKept   bool
		wantStateLogs int // lines about an unreadable state file
	}{
		{name: "dead beside a running window recovers", state: stateWithLaunch, windows: []watch.WindowState{runningImplementWindow},
			wantProbes: 1, wantRecovery: true, wantComment: []string{"`42-implement`", "agent process was gone", attemptMarker}},
		{name: "live with no window is left alone", state: stateWithLaunch,
			probeProcs: []sandbox.ProcTarget{{PID: "7", Start: "1"}}, wantProbes: 1},
		{name: "failed probe and failed listing defers", state: stateWithLaunch, windows: []watch.WindowState{runningImplementWindow},
			probeErr: probeFailed, wantProbes: 1, wantObsKept: true},
		{name: "no state file keeps the window-name rule", state: "", windows: []watch.WindowState{runningImplementWindow}},
		{name: "unreadable state file, live window name: left alone, logged once", state: `{not json`, windows: []watch.WindowState{runningImplementWindow},
			wantStateLogs: 1},
		{name: "unreadable state file, no window: still recovers, never defers on that alone", state: `{not json`,
			wantRecovery: true, wantComment: []string{"window `42` is gone"}, wantStateLogs: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[]}]' ;;
  "issue view") printf '{"comments":[]}' ;;
  "api user") printf 'octocat\n' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)
			serveChainSnapshot(t, watch.StateSnapshot{Windows: tt.windows})
			dir := t.TempDir()
			if tt.state != "" {
				writeStateFile(t, dir, 42, tt.state)
			}
			s := stubLaunchSeams(t,
				func(context.Context, probeCall) ([]sandbox.ProcTarget, error) { return tt.probeProcs, tt.probeErr },
				func(context.Context, string) ([]string, error) { return nil, errors.New("docker ps: exit status 1") })
			cfg := reconcileConfig()
			cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: dir, Session: "test-session"}}
			seed := time.Now().Add(-10 * time.Minute)
			store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": seed}}}
			mut := &fakeMutator{}
			var buf bytes.Buffer

			_, _ = RunReconcileOnce(cfg, mut, false, &buf, store)

			if len(s.probeCalls) != tt.wantProbes {
				t.Errorf("probe calls = %+v, want %d", s.probeCalls, tt.wantProbes)
			}
			if len(s.probeCalls) > 0 && s.probeCalls[0] != (probeCall{testLaunchRuntime, testLaunchContainer, testLaunchID}) {
				t.Errorf("probe call = %+v, want the triple recorded in the state file", s.probeCalls[0])
			}
			if tt.wantRecovery {
				if len(mut.labelEdits) != 1 || !containsStr(mut.labelEdits[0].add, labelPlanned) || !containsStr(mut.labelEdits[0].remove, labelWorking) {
					t.Fatalf("label edits = %+v, want one Working->Planned recovery", mut.labelEdits)
				}
				if len(mut.comments) != 1 {
					t.Fatalf("comments = %+v, want exactly one", mut.comments)
				}
				for _, want := range tt.wantComment {
					if !strings.Contains(mut.comments[0].body, want) {
						t.Errorf("comment %q does not contain %q", mut.comments[0].body, want)
					}
				}
			} else if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
				t.Errorf("want no mutation, got edits %+v comments %+v", mut.labelEdits, mut.comments)
			}
			ts, kept := store.state.Observations["o/r#42"]
			if tt.wantObsKept && (!kept || !ts.Equal(seed)) {
				t.Errorf("persisted observation = %v (present=%v), want the seeded %v preserved", ts, kept, seed)
			}
			if got := strings.Count(buf.String(), "#42 pipeline state unreadable"); got != tt.wantStateLogs {
				t.Errorf("unreadable-state log lines = %d, want %d; log:\n%s", got, tt.wantStateLogs, buf.String())
			}
		})
	}
}

// TestRunReconcileOnce_DeadVerdictBesideSurvivingWindowNeverKills covers AC8
// end to end: a whole RunReconcileOnce pass over the real default probe seams
// and windowproctest's fake tmux/docker/podman, where the fake runtime reports
// no process carrying the recorded launch ID (a dead verdict) while the snapshot
// still holds the ticket's running `42-implement` window. The reconcile apply
// recovers the ticket with the dead-in-pane comment (window name, "agent process
// was gone", attemptMarker), and the shared call log of every fake records the
// single probe exec and nothing that kills a window or signals a process.
func TestRunReconcileOnce_DeadVerdictBesideSurvivingWindowNeverKills(t *testing.T) {
	for _, f := range windowproctest.Flavors {
		t.Run(f.Name, func(t *testing.T) {
			fakes := windowproctest.Install(t, f.SandboxSpec(testLaunchID, "1"))
			// windowproctest.Install makes its directory the only PATH entry, so the
			// fake gh lives beside the fake tmux/docker/podman.
			ghScript := `#!/bin/sh
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[]}]' ;;
  "issue view") printf '{"comments":[]}' ;;
  "api user") printf 'octocat\n' ;;
  "api graphql") printf '` + emptyOpenPRPageJSON + `' ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(filepath.Join(fakes.Dir, "gh"), []byte(ghScript), 0o755); err != nil {
				t.Fatal(err)
			}
			serveChainSnapshot(t, watch.StateSnapshot{Windows: []watch.WindowState{runningImplementWindow}})
			dir := t.TempDir()
			writeStateFile(t, dir, 42, `{"schemaVersion":2,"id":"42","stage":"plan_approved","session":{"runId":"r1","launchId":"`+testLaunchID+`","container":"`+f.Container+`","runtime":"`+f.Runtime+`"}}`)
			cfg := reconcileConfig()
			cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: dir, Session: "test-session"}}
			store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)}}}
			mut := &fakeMutator{}

			_, _ = RunReconcileOnce(cfg, mut, false, io.Discard, store)

			if len(mut.labelEdits) != 1 || !containsStr(mut.labelEdits[0].add, labelPlanned) || !containsStr(mut.labelEdits[0].remove, labelWorking) {
				t.Fatalf("label edits = %+v, want one Working->Planned recovery", mut.labelEdits)
			}
			if len(mut.comments) != 1 {
				t.Fatalf("comments = %+v, want exactly one", mut.comments)
			}
			for _, want := range []string{"`42-implement`", "agent process was gone", attemptMarker} {
				if !strings.Contains(mut.comments[0].body, want) {
					t.Errorf("comment %q does not contain %q", mut.comments[0].body, want)
				}
			}

			calls := fakes.Calls(t)
			wantProbe := f.Runtime + " exec -u dev " + f.Container + " sh -c " + windowproctest.LaunchProbeToken + " _ " + testLaunchID
			if want := []string{wantProbe}; !slices.Equal(calls, want) {
				t.Errorf("call log = %q, want only the launch probe %q", calls, want)
			}
			for _, c := range calls {
				if strings.Contains(c, "kill") {
					t.Errorf("call %q kills a window or signals a process; the reconciler must never do either", c)
				}
			}
		})
	}
}

// -- #1291: OOM classification through the runner ----------------------------

// oomStub is a stubbed oomProbeFn: every call returns result and is counted.
type oomStub struct {
	result oomProbeResult
	calls  int
}

func stubOOMProbe(t *testing.T) *oomStub {
	t.Helper()
	s := &oomStub{}
	restore := oomProbeFn
	oomProbeFn = func([]Ticket, []RepoConfig, io.Writer) oomProbeResult {
		s.calls++
		return s.result
	}
	t.Cleanup(func() { oomProbeFn = restore })
	return s
}

// useRealOOMProbe restores the production probe over main_test.go's hermetic
// stub; callers must also restrict PATH to fakes first.
func useRealOOMProbe(t *testing.T) {
	t.Helper()
	restore := oomProbeFn
	oomProbeFn = defaultOOMProbe
	t.Cleanup(func() { oomProbeFn = restore })
}

// oomReading is a probe result in which #42's single candidate reads n.
func oomReading(n int64) oomProbeResult {
	return oomProbeResult{
		Counters:   map[string]int64{oomTestContainer: n},
		Candidates: map[string][]string{"o/r#42": {oomTestContainer}},
	}
}

// oomRunnerConfig is reconcileConfig() with the default OOM budget and backoff.
func oomRunnerConfig() Config {
	cfg := reconcileConfig()
	cfg.OOMRetryBudget = 3
	cfg.OOMBackoff = 10 * time.Minute
	return cfg
}

// installWorkingTicketGH installs a fake gh serving one Working ticket #42
// with no comments and no open PR.
func installWorkingTicketGH(t *testing.T, onPath bool) {
	t.Helper()
	script := `
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[]}]' ;;
  "issue view") printf '{"comments":[]}' ;;
  "api user") printf 'octocat\n' ;;
  "api graphql") printf '` + emptyOpenPRPageJSON + `' ;;
  *) exit 1 ;;
esac
`
	if onPath {
		installFakeGHOnPath(t, script)
		return
	}
	installFakeGH(t, script)
}

// AC1 and AC9 end to end over a real state file: a pass sees the session
// alive (last-seen 2), the next sees it dead after the kill raised the counter
// to 3 (observation plus baseline 2), and once grace elapses the third
// recovers it as an OOM retry: +Planned -Working, one OOM-marked comment, the
// backoff time recorded, the baseline dropped with the observation, and
// countAttempts over the posted comment still 0.
func TestRunReconcileOnce_OOMRetryAcrossPassesOverRealStateFile(t *testing.T) {
	installWorkingTicketGH(t, true) // the closing countAttempts fixture needs the real cat
	probe := stubOOMProbe(t)
	cfg := oomRunnerConfig()
	cfg.GracePeriod = time.Nanosecond // the observing pass defers, the next one acts
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
	statePath := filepath.Join(t.TempDir(), "reconcile.json")
	store := NewStateStore(statePath)

	pass := func(windows []watch.WindowState, counter int64) (*fakeMutator, string, ReconcileState) {
		t.Helper()
		serveChainSnapshot(t, watch.StateSnapshot{Windows: windows})
		probe.result = oomReading(counter)
		mut := &fakeMutator{}
		var buf bytes.Buffer
		if _, err := RunReconcileOnce(cfg, mut, false, &buf, store); err != nil {
			t.Fatalf("RunReconcileOnce: %v\n%s", err, buf.String())
		}
		st, err := NewStateStore(statePath).Load()
		if err != nil {
			t.Fatalf("reloading state: %v", err)
		}
		return mut, buf.String(), st
	}

	mut, _, st := pass([]watch.WindowState{runningImplementWindow}, 2)
	if len(mut.labelEdits) != 0 || st.OOMLastSeen[oomTestContainer] != 2 || len(st.Observations) != 0 {
		t.Fatalf("alive pass: edits %+v, state %+v; want no edit, last-seen 2, no observation", mut.labelEdits, st)
	}

	mut, _, st = pass(nil, 3)
	if len(mut.labelEdits) != 0 {
		t.Fatalf("observing pass must defer, got %+v", mut.labelEdits)
	}
	if _, ok := st.Observations["o/r#42"]; !ok {
		t.Fatalf("observing pass must persist the observation, state %+v", st)
	}
	if b := st.OOMBaselines["o/r#42"]; !mapsEqual(b, map[string]int64{oomTestContainer: 2}) || st.OOMLastSeen[oomTestContainer] != 3 {
		t.Fatalf("observing pass state: baseline %v last-seen %v, want baseline 2 and last-seen 3", b, st.OOMLastSeen)
	}

	before := time.Now()
	mut, log, st := pass(nil, 3)
	after := time.Now()
	if len(mut.labelEdits) != 1 || !slices.Equal(mut.labelEdits[0].add, []string{labelPlanned}) || !slices.Equal(mut.labelEdits[0].remove, []string{labelWorking}) {
		t.Fatalf("label edits = %+v, want one +Planned -Working", mut.labelEdits)
	}
	if len(mut.comments) != 1 || firstLine(mut.comments[0].body) != oomRetryMarker {
		t.Fatalf("comments = %+v, want one whose first line is %q", mut.comments, oomRetryMarker)
	}
	if !strings.Contains(log, "#42 oom-retry: ") {
		t.Errorf("log has no \"#42 oom-retry: \" recovery line:\n%s", log)
	}
	if at := st.OOMRetryAt["o/r#42"]; at.Before(before.Truncate(time.Second)) || at.After(after) {
		t.Errorf("OOM retry time = %v, want within [%v, %v]", at, before, after)
	}
	if _, ok := st.OOMBaselines["o/r#42"]; ok {
		t.Errorf("baseline %v survived the recovery", st.OOMBaselines)
	}
	if _, ok := st.Observations["o/r#42"]; ok {
		t.Error("observation survived the recovery")
	}

	installFakeGHComments(t, mut.comments[0].body)
	attempts, ooms, err := countAttempts("o/r", 42, fakeViewer)
	if err != nil || attempts != 0 || ooms != 1 {
		t.Errorf("countAttempts = (%d, %d, %v), want (0, 1, nil): an OOM retry is never a dispatch attempt", attempts, ooms, err)
	}
}

// AC9: invalid OOM sections never hold the pass: one "reconcile: " line, the
// observation still drives its recovery, and the next save writes clean state.
func TestRunReconcileOnce_InvalidOOMSectionsLogOnceAndStillReconcile(t *testing.T) {
	installWorkingTicketGH(t, false)
	serveChainSnapshot(t, watch.StateSnapshot{})
	stubOOMProbe(t)
	cfg := oomRunnerConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
	statePath := filepath.Join(t.TempDir(), "reconcile.json")
	seen := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	body := `{"schemaVersion":1,"observations":{"o/r#42":"` + seen + `"},"applyFailures":{},"oomLastSeen":{"":1}}`
	if err := os.WriteFile(statePath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	mut := &fakeMutator{}
	var buf bytes.Buffer

	if _, err := RunReconcileOnce(cfg, mut, false, &buf, NewStateStore(statePath)); err != nil {
		t.Fatalf("RunReconcileOnce = %v, want no error: invalid OOM sections are not a hold", err)
	}

	if lines := logLinesWith(buf.String(), "reconcile: ", "OOM state"); len(lines) != 1 || !strings.HasPrefix(lines[0], "reconcile: ") {
		t.Errorf("OOM state log lines = %q, want exactly one starting \"reconcile: \"", lines)
	}
	if len(mut.labelEdits) != 1 {
		t.Errorf("label edits = %+v, want the observation's recovery", mut.labelEdits)
	}
	st, err := NewStateStore(statePath).Load()
	if err != nil || st.OOMDropped != nil {
		t.Errorf("reloaded state err=%v dropped=%v, want clean state saved", err, st.OOMDropped)
	}
}

// AC6 end to end through the real probe over a fake docker: an unreadable
// counter never defers -- today's ordinary retry fires with today's comment --
// and the pass logs exactly one unavailable line for the container.
func TestRunReconcileOnce_UnreadableCounterTakesOrdinaryRetry(t *testing.T) {
	installWorkingTicketGH(t, true)
	installMemFakes(t, map[string]memRuntime{"docker": {
		ps: []string{memClaudeLocal}, containers: map[string]memContainer{memClaudeLocal: {stdout: "oom 1\n"}},
	}})
	useRealOOMProbe(t)
	serveChainSnapshot(t, watch.StateSnapshot{})
	cfg := oomRunnerConfig()
	repo := oomRepo(t)
	repo.Session = "test-session"
	cfg.Repos = []RepoConfig{repo}
	store := &memStore{state: ReconcileState{
		Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)},
		OOMLastSeen:  map[string]int64{oomClaudeLocal: 0},
		OOMBaselines: map[string]map[string]int64{"o/r#42": {oomClaudeLocal: 0}},
	}}
	mut := &fakeMutator{}
	var buf bytes.Buffer

	if _, err := RunReconcileOnce(cfg, mut, false, &buf, store); err != nil {
		t.Fatalf("RunReconcileOnce: %v", err)
	}

	if len(mut.labelEdits) != 1 || len(mut.comments) != 1 || mut.comments[0].body != retryComment(1, "42", "gone") {
		t.Fatalf("edits %+v comments %+v, want today's ordinary retry", mut.labelEdits, mut.comments)
	}
	if lines := unavailableLines(t, buf.String()); len(lines) != 1 {
		t.Errorf("unavailable lines = %q, want exactly one for the container", lines)
	}
}

// oomRetryApplyFixture is an applyReconcile fixture in which #42 died of an
// OOM kill (baseline 2, counter 3) with grace elapsed.
func oomRetryApplyFixture(now time.Time) (reconcileDeps, *memStore) {
	deps := deadWorkingDeps(now)
	deps.OOMProbe = oomReading(3)
	store := &memStore{state: ReconcileState{
		Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)},
		OOMLastSeen:  map[string]int64{oomTestContainer: 3},
		OOMBaselines: map[string]map[string]int64{"o/r#42": {oomTestContainer: 2}},
	}}
	return deps, store
}

// The backoff time is recorded only when the OOM retry's label edit landed
// (a failed comment after it still records it); a failed label edit records
// nothing and re-injects both the observation and the baseline, so the next
// pass still sees the delta.
func TestApplyReconcile_OOMRetryBackoffRecording(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name         string
		mut          TicketMutator
		wantRecorded bool
	}{
		{"label edit lands", &fakeMutator{}, true},
		{"comment fails after the label edit landed", commentFailingMutator{}, true},
		{"label edit fails", &escalatingMutator{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps, store := oomRetryApplyFixture(now)

			res, _ := applyReconcile(oomRunnerConfig(), deps, tc.mut, false, io.Discard, store)

			if rec := onlyRecovery(t, res); rec.Kind != RecoveryRetryOOM {
				t.Fatalf("kind = %q, want %q", rec.Kind, RecoveryRetryOOM)
			}
			at, recorded := store.state.OOMRetryAt["o/r#42"]
			if recorded != tc.wantRecorded || (recorded && !at.Equal(now)) {
				t.Errorf("OOM retry time = %v (recorded=%v), want recorded=%v at %v", at, recorded, tc.wantRecorded, now)
			}
			_, obsKept := store.state.Observations["o/r#42"]
			baseline, baseKept := store.state.OOMBaselines["o/r#42"]
			if tc.wantRecorded && (obsKept || baseKept) {
				t.Errorf("a landed recovery must drop observation and baseline, got obs=%v baseline=%v", obsKept, baseline)
			}
			if !tc.wantRecorded && (!obsKept || !mapsEqual(baseline, map[string]int64{oomTestContainer: 2})) {
				t.Errorf("a failed label edit must re-inject observation and baseline, got obs=%v baseline=%v", obsKept, baseline)
			}
		})
	}
}

// OOM retry times older than oomBackoff are pruned on save; younger ones are
// kept, and a landed ordinary retry clears the ticket's entry (AC7: its latest
// landed recovery was not an OOM retry).
func TestApplyReconcile_OOMRetryTimesPrunedAndClearedByOrdinaryRetry(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	store := &memStore{state: ReconcileState{
		Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)},
		OOMRetryAt: map[string]time.Time{
			"o/r#7":  now.Add(-11 * time.Minute),
			"o/r#8":  now.Add(-9 * time.Minute),
			"o/r#42": now.Add(-time.Minute),
		},
	}}

	if _, err := applyReconcile(oomRunnerConfig(), deadWorkingDeps(now), &fakeMutator{}, false, io.Discard, store); err != nil {
		t.Fatalf("applyReconcile: %v", err)
	}

	want := map[string]time.Time{"o/r#8": now.Add(-9 * time.Minute)}
	if !mapsEqual(store.state.OOMRetryAt, want) {
		t.Errorf("OOM retry times = %v, want only the young #8 entry %v", store.state.OOMRetryAt, want)
	}
}

// A landed plan heal on the now-Planned ticket is not an ordinary retry: it
// must leave the OOM backoff entry intact (the episode is not over), while the
// ordinary retry in the sibling test above still clears it.
func TestApplyReconcile_OOMRetryTimeSurvivesLandedHeal(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	retryAt := now.Add(-time.Minute)
	deps := deadWorkingDeps(now)
	deps.Tickets = []Ticket{{Repo: "o/r", Number: 42, Title: "Fix thing", Labels: []string{"bug", "Refined", "Planned"}}}
	deps.Plans = awaitingInputPlans()
	store := &memStore{state: ReconcileState{
		Observations: map[string]time.Time{"o/r#42": now.Add(-10 * time.Minute)},
		OOMRetryAt:   map[string]time.Time{"o/r#42": retryAt},
	}}
	mut := &fakeMutator{}

	res, err := applyReconcile(oomRunnerConfig(), deps, mut, false, io.Discard, store)
	if err != nil {
		t.Fatalf("applyReconcile: %v", err)
	}

	if rec := onlyRecovery(t, res); !strings.HasPrefix(rec.Detail, "plan heal (Planned):") || len(mut.labelEdits) != 1 {
		t.Fatalf("recovery %+v edits %+v, want the landed Planned plan heal", rec, mut.labelEdits)
	}
	want := map[string]time.Time{"o/r#42": retryAt}
	if !mapsEqual(store.state.OOMRetryAt, want) {
		t.Errorf("OOM retry times = %v, want the backoff entry kept %v", store.state.OOMRetryAt, want)
	}
}

// A dry run classifies and logs the OOM retry but persists nothing.
func TestApplyReconcile_OOMRetryDryRunRecordsNothing(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	deps, store := oomRetryApplyFixture(now)
	var buf bytes.Buffer

	if _, err := applyReconcile(oomRunnerConfig(), deps, &fakeMutator{}, true, &buf, store); err != nil {
		t.Fatalf("applyReconcile: %v", err)
	}

	if !strings.Contains(buf.String(), "#42 oom-retry: ") {
		t.Errorf("dry run log has no OOM retry line:\n%s", buf.String())
	}
	if len(store.state.OOMRetryAt) != 0 {
		t.Errorf("dry run recorded %v", store.state.OOMRetryAt)
	}
}

// -- #1385: the machine-local pickup filter never touches reconciliation -------

// A Working ticket outside this machine's filter whose session died is
// recovered by RunReconcileOnce exactly as an unfiltered one (same label edit,
// same attempt comment, same persisted retry state); the next dispatch pass
// then skips the recovered ticket on the filter.
func TestRunReconcileOnce_FilterExcludedStrandedWorkingTicketIsRecoveredThenStaysFiltered(t *testing.T) {
	installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[{"login":"octocat"}],"milestone":{"number":7,"title":"v7"}}]' ;;
  "issue view") printf '{"comments":[]}' ;;
  "api user") printf 'octocat\n' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)
	serveChainSnapshot(t, watch.StateSnapshot{})
	stubOOMProbe(t)

	recoverWith := func(filter RepoFilter) (*fakeMutator, ReconcileState, string) {
		t.Helper()
		cfg := reconcileConfig()
		cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session", Filter: filter}}
		store := &memStore{state: ReconcileState{
			Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)},
		}}
		mut := &fakeMutator{}
		var buf bytes.Buffer
		if _, err := RunReconcileOnce(cfg, mut, false, &buf, store); err != nil {
			t.Fatalf("RunReconcileOnce under filter %+v: %v\n%s", filter, err, buf.String())
		}
		return mut, store.state, buf.String()
	}

	filter := RepoFilter{Milestones: []int{3}}
	filteredMut, filteredState, filteredLog := recoverWith(filter)
	plainMut, plainState, plainLog := recoverWith(RepoFilter{})

	if len(filteredMut.labelEdits) != 1 ||
		!slices.Equal(filteredMut.labelEdits[0].add, []string{labelPlanned}) ||
		!slices.Equal(filteredMut.labelEdits[0].remove, []string{labelWorking}) {
		t.Fatalf("label edits = %+v, want one +Planned -Working recovery of the excluded ticket", filteredMut.labelEdits)
	}
	if len(filteredMut.comments) != 1 || filteredMut.comments[0].body != retryComment(1, "42", "gone") {
		t.Fatalf("comments = %+v, want the first-attempt retry comment", filteredMut.comments)
	}
	if !reflect.DeepEqual(filteredMut.labelEdits, plainMut.labelEdits) || !reflect.DeepEqual(filteredMut.comments, plainMut.comments) {
		t.Errorf("recovery under a filter differs from the unfiltered one:\n filtered %+v %+v\n plain    %+v %+v",
			filteredMut.labelEdits, filteredMut.comments, plainMut.labelEdits, plainMut.comments)
	}
	if !reflect.DeepEqual(filteredState, plainState) {
		t.Errorf("persisted retry state under a filter = %+v, want it identical to the unfiltered %+v", filteredState, plainState)
	}
	if strings.Contains(filteredLog, "filter:") || strings.Contains(plainLog, "filter:") {
		t.Errorf("the reconciler must never mention the pickup filter:\n%s", filteredLog)
	}

	// The recovered ticket (labels after applying the recorded edit) is not
	// picked up again by this machine.
	recovered := Ticket{Repo: "o/r", Number: 42, Title: "Fix thing", Labels: []string{labelPlanned},
		Assignees: []string{"octocat"}, Milestone: 7, MilestoneProbe: MilestoneProbePresent}
	cfg := dispatchTestConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Session: "test-session", Filter: filter}}
	failOnSpawn(t)
	mut := &fakeMutator{}
	decisions, err := applyDispatch(cfg, dispatchDeps{
		Tickets:     []Ticket{recovered},
		Plans:       []Plan{{Repo: "o/r", Path: ".plans/42-x.md", TicketID: 42, Status: "planned"}},
		Snapshot:    &watch.StateSnapshot{},
		Now:         reconcileNow,
		CurrentUser: "octocat",
	}, fakeController{}, mut, false, io.Discard)
	if err != nil {
		t.Fatalf("applyDispatch: %v", err)
	}
	assertDecisions(t, decisions, []wantDecision{{42, ActionSkip, "filter: milestone 7 not in [3]", ""}})
	if len(mut.labelEdits) != 0 || countSpawned(decisions) != 0 {
		t.Errorf("the recovered ticket must not be claimed: edits %+v decisions %+v", mut.labelEdits, decisions)
	}
}

// -- #1783: the default hold never touches reconciliation ---------------------

// A Working ticket that gains a default-held label while its worker runs is
// neither failed nor relabeled by RunReconcileOnce: no label edit, no comment, no
// persisted retry or failure state, and no kill (the reconciler holds no window
// controller at all). One whose worker is gone is recovered exactly like a
// Working ticket without the label, so the hold changes nothing about
// reconciliation either way.
func TestRunReconcileOnce_WorkingTicketGainingHeldLabelIsReconciledAsBefore(t *testing.T) {
	issues := func(labels string) string {
		return `[{"number":42,"title":"Fix thing","labels":[` + labels + `],"assignees":[{"login":"octocat"}]}]`
	}
	run := func(t *testing.T, labels string, windows []watch.WindowState) (*fakeMutator, ReconcileState, string) {
		t.Helper()
		installFakeGH(t, `
case "$1 $2" in
  "issue list") printf '`+issues(labels)+`' ;;
  "issue view") printf '{"comments":[]}' ;;
  "api user") printf 'octocat\n' ;;
  "api graphql") printf '`+emptyOpenPRPageJSON+`' ;;
  *) exit 1 ;;
esac
`)
		serveChainSnapshot(t, watch.StateSnapshot{Windows: windows})
		stubOOMProbe(t)
		cfg := reconcileConfig()
		cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
		store := &memStore{state: ReconcileState{
			Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)},
		}}
		mut := &fakeMutator{}
		var buf bytes.Buffer
		if _, err := RunReconcileOnce(cfg, mut, false, &buf, store); err != nil {
			t.Fatalf("RunReconcileOnce: %v\n%s", err, buf.String())
		}
		return mut, store.state, buf.String()
	}

	for _, label := range defaultHeldLabelsWant {
		held := `{"name":"Working"},{"name":"` + label + `"}`
		t.Run(label+" with a live worker", func(t *testing.T) {
			mut, state, log := run(t, held, []watch.WindowState{runningImplementWindow})
			if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
				t.Errorf("a live Working ticket gaining %s was mutated: edits %+v comments %+v", label, mut.labelEdits, mut.comments)
			}
			if _, ok := state.Observations["o/r#42"]; ok {
				t.Errorf("a healthy worker must reset its observation, got %v", state.Observations)
			}
			if strings.Contains(log, "default hold") {
				t.Errorf("the reconciler must never mention the default hold:\n%s", log)
			}
		})
		t.Run(label+" with a gone worker recovers like an unlabeled ticket", func(t *testing.T) {
			heldMut, heldState, _ := run(t, held, nil)
			plainMut, plainState, _ := run(t, `{"name":"Working"}`, nil)
			if len(heldMut.labelEdits) != 1 ||
				!slices.Equal(heldMut.labelEdits[0].add, []string{labelPlanned}) ||
				!slices.Equal(heldMut.labelEdits[0].remove, []string{labelWorking}) {
				t.Fatalf("label edits = %+v, want one +Planned -Working recovery (never a failure)", heldMut.labelEdits)
			}
			if !reflect.DeepEqual(heldMut.labelEdits, plainMut.labelEdits) || !reflect.DeepEqual(heldMut.comments, plainMut.comments) {
				t.Errorf("recovery with %s differs from the unlabeled one:\n held  %+v %+v\n plain %+v %+v",
					label, heldMut.labelEdits, heldMut.comments, plainMut.labelEdits, plainMut.comments)
			}
			if !reflect.DeepEqual(heldState, plainState) {
				t.Errorf("persisted state with %s = %+v, want it identical to the unlabeled %+v", label, heldState, plainState)
			}
		})
	}
}

// -- #868: attempt counting trusts only the operator's own markers -----------

// Issue-list payloads for the #868 run-level tests.
const (
	workingTicket42JSON    = `[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[]}]`
	workingTickets4243JSON = `[{"number":42,"title":"Fix thing","labels":[{"name":"Working"}],"assignees":[]},` +
		`{"number":43,"title":"Fix other","labels":[{"name":"Working"}],"assignees":[]}]`
	plannedTicket42JSON = `[{"number":42,"title":"Fix thing","labels":[{"name":"Planned"}],"assignees":[]}]`
)

// installLoggingReconcileGH installs a fake gh (on PATH, for the real cat)
// that appends every invocation's argv to a call log and answers `issue list`
// with issuesJSON, every `issue view` with the comments fixture, `api user`
// with the apiUser shell snippet, and `api graphql` with an empty open-PR page.
// It returns the call log's path.
func installLoggingReconcileGH(t *testing.T, issuesJSON, commentsFixture, apiUser string) string {
	t.Helper()
	callLog := filepath.Join(t.TempDir(), "gh-calls.log")
	installFakeGHOnPath(t, fmt.Sprintf(`printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "issue list") printf '%%s' '%s' ;;
  "issue view") cat %q ;;
  "api user") %s ;;
  "api graphql") printf '%s' ;;
  *) exit 1 ;;
esac
`, callLog, issuesJSON, commentsFixture, apiUser, emptyOpenPRPageJSON))
	return callLog
}

// ghCallsWithPrefix returns the logged gh invocations starting with prefix,
// reading the log through collect_test.go's readGHCalls (every pass here
// lists issues first, so the log always exists).
func ghCallsWithPrefix(t *testing.T, callLog, prefix string) []string {
	t.Helper()
	var out []string
	for _, line := range readGHCalls(t, callLog) {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

// AC5 (#868): a pass resolves the active gh login at most once, however many
// Working tickets it counts, and never when it has no Working ticket.
func TestRunReconcileOnce_ResolvesViewerOncePerPassOnlyWithWorkingTicket(t *testing.T) {
	cases := []struct {
		name          string
		issues        string
		wantUserCalls int
	}{
		{"two Working tickets", workingTickets4243JSON, 1},
		{"no Working ticket", plannedTicket42JSON, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			callLog := installLoggingReconcileGH(t, tc.issues, writeAuthoredCommentsFixture(t), `printf 'octocat\n'`)
			serveChainSnapshot(t, watch.StateSnapshot{})
			stubOOMProbe(t)
			cfg := reconcileConfig()
			cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}

			_, _ = RunReconcileOnce(cfg, &fakeMutator{}, false, io.Discard, &memStore{})

			if got := ghCallsWithPrefix(t, callLog, "api user"); len(got) != tc.wantUserCalls {
				t.Errorf("gh api user calls = %q, want %d", got, tc.wantUserCalls)
			}
		})
	}
}

// AC6 (#868): when the active login cannot be resolved in a pass with Working
// tickets, every Working ticket defers (observation kept, no label edit, no
// comment, no comment-thread read) and the pass returns an error. The control
// case runs the same fixture with a resolvable login and must recover both
// tickets, so the deferral is never vacuous.
func TestRunReconcileOnce_UnresolvedViewerDefersEveryWorkingTicket(t *testing.T) {
	cases := []struct {
		name      string
		apiUser   string
		wantDefer bool
	}{
		{"gh api user fails", "exit 1", true},
		{"gh api user returns an empty login", "exit 0", true},
		{"control: resolved login recovers both", `printf 'octocat\n'`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			callLog := installLoggingReconcileGH(t, workingTickets4243JSON, writeAuthoredCommentsFixture(t), tc.apiUser)
			serveChainSnapshot(t, watch.StateSnapshot{})
			stubOOMProbe(t)
			cfg := reconcileConfig()
			cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
			seed := time.Now().Add(-10 * time.Minute)
			store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": seed, "o/r#43": seed}}}
			mut := &fakeMutator{}
			var buf bytes.Buffer

			_, err := RunReconcileOnce(cfg, mut, false, &buf, store)

			if !tc.wantDefer {
				if err != nil {
					t.Fatalf("control pass: RunReconcileOnce = %v, want nil\n%s", err, buf.String())
				}
				if len(mut.labelEdits) != 2 || len(mut.comments) != 2 {
					t.Fatalf("control pass: edits %+v comments %+v, want both tickets recovered", mut.labelEdits, mut.comments)
				}
				return
			}
			if err == nil {
				t.Error("RunReconcileOnce returned nil error, want the login failure surfaced")
			}
			if !strings.Contains(buf.String(), "reconcile: detecting current GitHub user: ") {
				t.Errorf("log has no \"reconcile: detecting current GitHub user: \" line:\n%s", buf.String())
			}
			if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
				t.Errorf("edits %+v comments %+v, want none: an unresolved login must defer every Working ticket", mut.labelEdits, mut.comments)
			}
			for _, key := range []string{"o/r#42", "o/r#43"} {
				if ts, ok := store.state.Observations[key]; !ok || !ts.Equal(seed) {
					t.Errorf("observation %s = %v (present=%v), want the seeded %v kept", key, ts, ok, seed)
				}
			}
			if views := ghCallsWithPrefix(t, callLog, "issue view"); len(views) != 0 {
				t.Errorf("issue view calls = %q, want none: no thread is counted without a login", views)
			}
		})
	}
}

// AC7 (#868): an interrupted resume whose thread holds RetryBudget-1 genuine
// attempt comments plus foreign-authored attemptMarker comments still gets
// its +Input Needed -Working restore and the next attempt's comment; the
// forged markers never exhaust the budget into dispatch-failed.
func TestRunReconcileOnce_ForeignAttemptMarkersNeverExhaustInterruptedResume(t *testing.T) {
	cfg := reconcileConfig()
	var comments []fakeAuthoredComment
	for i := 1; i < cfg.RetryBudget; i++ {
		comments = append(comments, commentBy(fakeViewer, resumeInterruptedComment(i, "42", "gone")))
	}
	comments = append(comments,
		commentBy("mallory", resumeInterruptedComment(1, "42", "gone")),
		commentBy("mallory", retryComment(1, "42", "gone")),
		commentBy("mallory", attemptMarker),
	)
	installLoggingReconcileGH(t, workingTicket42JSON, writeAuthoredCommentsFixture(t, comments...), `printf 'octocat\n'`)
	serveChainSnapshot(t, watch.StateSnapshot{})
	stubOOMProbe(t)
	dir := t.TempDir()
	writePlan(t, dir, "42-x.md", "---\nticketId: 42\nstatus: awaiting-input\n---\nbody\n")
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: dir, Session: "test-session"}}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)}}}
	mut := &fakeMutator{}
	var buf bytes.Buffer

	res, err := RunReconcileOnce(cfg, mut, false, &buf, store)
	if err != nil {
		t.Fatalf("RunReconcileOnce: %v\n%s", err, buf.String())
	}

	if len(mut.labelEdits) != 1 ||
		!slices.Equal(mut.labelEdits[0].add, []string{labelInputNeeded}) ||
		!slices.Equal(mut.labelEdits[0].remove, []string{labelWorking}) {
		t.Fatalf("label edits = %+v, want one +%s -%s restore", mut.labelEdits, labelInputNeeded, labelWorking)
	}
	if want := resumeInterruptedComment(cfg.RetryBudget, "42", "gone"); len(mut.comments) != 1 || mut.comments[0].body != want {
		t.Fatalf("comments = %+v, want exactly %q", mut.comments, want)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("forged attempt markers drove the ticket to dispatch-failed")
	}
}

// Edge case 2 (#868), run level: after the operator switches gh accounts, a
// full RetryBudget of attempt comments posted under the old account no longer
// counts, so the ticket gets its first retry under the new account rather
// than dispatch-failed, and the pass raises no error.
func TestRunReconcileOnce_OldAccountAttemptsDoNotCountAfterAccountSwitch(t *testing.T) {
	cfg := reconcileConfig()
	var comments []fakeAuthoredComment
	for i := 1; i <= cfg.RetryBudget; i++ {
		comments = append(comments, commentBy("old-acct", retryComment(i, "42", "gone")))
	}
	installLoggingReconcileGH(t, workingTicket42JSON, writeAuthoredCommentsFixture(t, comments...), `printf 'octocat\n'`)
	serveChainSnapshot(t, watch.StateSnapshot{})
	stubOOMProbe(t)
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
	store := &memStore{state: ReconcileState{Observations: map[string]time.Time{"o/r#42": time.Now().Add(-10 * time.Minute)}}}
	mut := &fakeMutator{}
	var buf bytes.Buffer

	res, err := RunReconcileOnce(cfg, mut, false, &buf, store)
	if err != nil {
		t.Fatalf("RunReconcileOnce: %v\n%s", err, buf.String())
	}

	if len(mut.labelEdits) != 1 ||
		!slices.Equal(mut.labelEdits[0].add, []string{labelPlanned}) ||
		!slices.Equal(mut.labelEdits[0].remove, []string{labelWorking}) {
		t.Fatalf("label edits = %+v, want one +%s -%s retry", mut.labelEdits, labelPlanned, labelWorking)
	}
	if want := retryComment(1, "42", "gone"); len(mut.comments) != 1 || mut.comments[0].body != want {
		t.Fatalf("comments = %+v, want exactly %q", mut.comments, want)
	}
	if hasFailed(res, "o/r", 42) {
		t.Error("old-account attempt comments drove the ticket to dispatch-failed")
	}
}

// -- the reconciler releases ledger entries a complete inventory proves gone (#1469)

// seedLedgerAt admits (and, with confirm, confirms to the request's window) one
// entry in the ledger at dir as of at, the way a launcher that ran then left it.
func seedLedgerAt(t *testing.T, dir string, at time.Time, req capacity.Request, confirm bool) {
	t.Helper()
	old := capacity.NewLedger(dir, capacity.Options{Now: func() time.Time { return at }})
	req.Limits = capacity.Limits{Machine: 99}
	d, err := old.Admit(req)
	if err != nil || !d.Admitted {
		t.Fatalf("seeding the ledger: admitted=%v err=%v reason=%q", d.Admitted, err, d.Reason)
	}
	if confirm {
		if err := old.Confirm(d.Permit, capacity.Confirmation{Socket: req.Socket, Window: req.Window}); err != nil {
			t.Fatalf("confirming the seeded entry: %v", err)
		}
	}
}

// exitedPID is the pid of a process that has run and exited: a dead launcher.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("running a short-lived process: %v", err)
	}
	return cmd.Process.Pid
}

func isolateSocketDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CENCI_SOCKET_DIR", dir)
}

func reconcileCapacityPass(t *testing.T, dryRun bool) (string, error) {
	t.Helper()
	isolateSocketDir(t)
	var buf bytes.Buffer
	_, err := RunReconcileOnce(reconcileConfig(), &fakeMutator{}, dryRun, &buf, &memStore{})
	return buf.String(), err
}

func heldWindows(t *testing.T, l *capacity.Ledger) []string {
	t.Helper()
	var out []string
	for _, e := range heldEntries(t, l) {
		out = append(out, e.Window)
	}
	return out
}

// After a restart the entries a launcher left still count while their worker is
// there, however old; the first complete inventory that shows no worker frees
// the rest.
func TestRunReconcileOnceKeepsLiveWorkersAndReleasesProvenGone(t *testing.T) {
	l, dir := useLedger(t)
	old := time.Now().Add(-3 * time.Hour)
	seedLedgerAt(t, dir, old, capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 1, Socket: "sock", Window: "1-implement"}, true)
	seedLedgerAt(t, dir, old, capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 2, Socket: "sock", Window: "2-implement"}, true)
	useLiveWindows(t, "1-implement")

	log, err := reconcileCapacityPass(t, false)

	if err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
	}
	if got := heldWindows(t, l); len(got) != 1 || got[0] != "1-implement" {
		t.Errorf("held windows = %v, want only 1-implement (2-implement has no window)", got)
	}
}

// ErrNoServer is a complete, empty inventory: nothing is running.
func TestRunReconcileOnceTreatsNoTmuxServerAsAnEmptyInventory(t *testing.T) {
	l, dir := useLedger(t)
	seedLedgerAt(t, dir, time.Now().Add(-time.Hour), capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 1, Socket: "sock", Window: "1-implement"}, true)
	useInventoryFn(t, func(string) (tmux.CleanupInventory, error) { return tmux.CleanupInventory{}, tmux.ErrNoServer })

	if log, err := reconcileCapacityPass(t, false); err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
	}

	if got := heldWindows(t, l); len(got) != 0 {
		t.Errorf("held windows = %v, want none", got)
	}
}

// (P7) A failed or malformed inventory retains every reservation and reports why.
func TestRunReconcileOnceKeepsReservationsOnAnUnreadableInventory(t *testing.T) {
	tests := []struct {
		name    string
		inv     func(string) (tmux.CleanupInventory, error)
		wantLog string
	}{
		{"a failed listing", func(string) (tmux.CleanupInventory, error) {
			return tmux.CleanupInventory{}, errors.New("tmux list-panes: timed out")
		}, "tmux list-panes: timed out"},
		{"a malformed row", func(string) (tmux.CleanupInventory, error) {
			return tmux.CleanupInventory{Dropped: []string{`window "@3": pane_dead "x" is not 0 or 1`}}, nil
		}, `window "@3": pane_dead "x" is not 0 or 1`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, dir := useLedger(t)
			seedLedgerAt(t, dir, time.Now().Add(-time.Hour), capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 1, Socket: "sock", Window: "1-implement"}, true)
			useInventoryFn(t, tt.inv)

			log, err := reconcileCapacityPass(t, false)

			if err != nil {
				t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
			}
			if got := heldWindows(t, l); len(got) != 1 {
				t.Errorf("held windows = %v, want the reservation kept", got)
			}
			if !strings.Contains(log, tt.wantLog) {
				t.Errorf("log does not report the inventory problem %q:\n%s", tt.wantLog, log)
			}
		})
	}
}

// (P20) A launcher confirmed dead that crashed before creating its worker is
// released on the first complete inventory showing no worker; a missing window
// while the launcher is still live proves nothing.
func TestRunReconcileOnceReleasesAReservationOnlyOnceItsLauncherIsDead(t *testing.T) {
	l, dir := useLedger(t)
	old := time.Now().Add(-3 * time.Hour)
	seedLedgerAt(t, dir, old, capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 1, Socket: "sock", Window: "1-implement", Launcher: os.Getpid()}, false)
	seedLedgerAt(t, dir, old, capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 2, Socket: "sock", Window: "2-implement", Launcher: exitedPID(t)}, false)
	useLiveWindows(t)

	if log, err := reconcileCapacityPass(t, false); err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
	}

	entries := heldEntries(t, l)
	if len(entries) != 1 || entries[0].Ticket != 1 {
		t.Errorf("held entries = %+v, want only #1 (its launcher is this live process; #2's launcher is dead)", entries)
	}
}

// A dry run releases nothing and reads nothing it does not need.
func TestRunReconcileOnceDryRunLeavesTheLedgerAlone(t *testing.T) {
	l, dir := useLedger(t)
	seedLedgerAt(t, dir, time.Now().Add(-time.Hour), capacity.Request{Kind: capacity.KindImplement, Repo: "o/r", Ticket: 1, Socket: "sock", Window: "1-implement"}, true)
	useLiveWindows(t)

	if log, err := reconcileCapacityPass(t, true); err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
	}

	if got := heldWindows(t, l); len(got) != 1 {
		t.Errorf("held windows = %v after a dry run, want the entry untouched", got)
	}
}

// An unreadable ledger is reported and never reset, and the pass carries on.
func TestRunReconcileOnceReportsAnUnreadableLedgerAndKeepsIt(t *testing.T) {
	l, dir := useLedger(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.json")
	if err := os.WriteFile(path, []byte("{definitely not a ledger"), 0o600); err != nil {
		t.Fatal(err)
	}

	log, err := reconcileCapacityPass(t, false)

	if err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, log)
	}
	if want := "capacity ledger unreadable: " + l.Path() + ": " + capacity.ErrCorrupt.Error(); !strings.Contains(log, want) {
		t.Errorf("log does not say %q:\n%s", want, log)
	}
	if got, _ := os.ReadFile(path); string(got) != "{definitely not a ledger" {
		t.Errorf("the corrupt ledger was rewritten: %q", got)
	}
}

// -- the reconcile pass releases a finished worker's slot (#1637) -----------------

const inReviewTicket7JSON = `[{"number":7,"title":"Ship it","labels":[{"name":"In Review"}],"assignees":[]}]`

// finishedWorkerWorld is an In Review ticket o/r#7 whose confirmed worker entry is
// an hour old, whose window is live in tmux and whose daemon session is done, with
// the gh and daemon doubles a RunReconcileOnce pass reads them through.
func finishedWorkerWorld(t *testing.T) (*capacity.Ledger, Config) {
	t.Helper()
	l, dir := useLedger(t)
	seedFinishable(t, dir, capacity.KindImplement, 7)
	useLiveWindows(t, "7-implement")
	installLoggingReconcileGH(t, inReviewTicket7JSON, writeAuthoredCommentsFixture(t), `printf 'octocat\n'`)
	serveChainSnapshot(t, watch.StateSnapshot{Windows: []watch.WindowState{windowAt("7-implement", "done")}})
	stubOOMProbe(t)
	cfg := reconcileConfig()
	cfg.Repos = []RepoConfig{{Repo: "o/r", Dir: t.TempDir(), Session: "test-session"}}
	return l, cfg
}

func TestRunReconcileOnceReleasesAFinishedInReviewWorkersSlot(t *testing.T) {
	l, cfg := finishedWorkerWorld(t)
	var buf bytes.Buffer

	if _, err := RunReconcileOnce(cfg, &fakeMutator{}, false, &buf, &memStore{}); err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, buf.String())
	}

	want := `reconcile: capacity: released the implement reservation of "o/r#7" (finished at In Review; window "7-implement" stays open)`
	if !hasLine(buf.String(), want) {
		t.Errorf("log has no line %q:\n%s", want, buf.String())
	}
	if got := heldWindows(t, l); len(got) != 0 {
		t.Errorf("held windows = %v, want none", got)
	}
}

func TestRunReconcileOnceDryRunLeavesAFinishedWorkersEntryByteIdentical(t *testing.T) {
	l, cfg := finishedWorkerWorld(t)
	before, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer

	if _, err := RunReconcileOnce(cfg, &fakeMutator{}, true, &buf, &memStore{}); err != nil {
		t.Fatalf("RunReconcileOnce: %v\nlog:\n%s", err, buf.String())
	}

	after, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("a dry run changed ledger.json:\nbefore: %s\nafter:  %s", before, after)
	}
	if strings.Contains(buf.String(), "released the") {
		t.Errorf("a dry run reports a release:\n%s", buf.String())
	}

	// Control: the same world is released by a real pass, so the entry survived
	// the dry run because it was a dry run and not because nothing qualified.
	var realPass bytes.Buffer
	if _, err := RunReconcileOnce(cfg, &fakeMutator{}, false, &realPass, &memStore{}); err != nil {
		t.Fatalf("control pass: %v\nlog:\n%s", err, realPass.String())
	}
	if got := heldWindows(t, l); len(got) != 0 {
		t.Errorf("control: held windows = %v after a real pass, want none\nlog:\n%s", got, realPass.String())
	}
}
