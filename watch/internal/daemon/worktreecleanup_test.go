package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tmuxfe "github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
)

// The worktree-cleanup pass (#1267) removes the finished and stale worktrees of
// every registered repo, irreversibly. Every case below drives the whole pass over
// real git repos and real worktrees on disk: only the GitHub reader, the tmux pane
// list and the sandbox gate are fakes. Each case asserts on what is on disk and in
// the log, and each negative case carries a control (a worktree in the same pass
// that must be removed, or a persisted registry entry) so that "nothing was
// removed" cannot pass because the pass never ran.

// wtOldCommitDate (2020-01-01T00:00:00Z) dates every fixture commit, so commit
// age never decides a verdict; worktree age is set through file mtimes.
const wtOldCommitDate int64 = 1577836800

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// isolateGitEnv keeps the real-git fixtures independent of the developer's git
// configuration and of any ambient repo-location variable.
func isolateGitEnv(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is required for the real-git fixtures: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	for _, k := range []string{
		"GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE", "GIT_OPTIONAL_LOCKS", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE",
	} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

// wtGit runs `git -C dir args...` with both dates pinned to wtOldCommitDate.
func wtGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	stamp := fmt.Sprintf("@%d +0000", wtOldCommitDate)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, stderr.String())
	}
	return strings.TrimRight(string(out), "\n")
}

func wtWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wtRealPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// wtRepo is a real main checkout whose origin names acme/<name> (or has none).
type wtRepo struct {
	t    *testing.T
	Root string
	Repo ticketstate.Repo
}

// wtTree is a real linked worktree of a wtRepo.
type wtTree struct {
	t        *testing.T
	Repo     *wtRepo
	Name     string
	Branch   string
	Path     string
	AdminDir string
}

func (r *wtRepo) addWorktree(name, branch string) *wtTree {
	r.t.Helper()
	path := filepath.Join(r.Root, ".worktrees", name)
	wtGit(r.t, r.Root, "worktree", "add", "-q", "-b", branch, path)
	data, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		r.t.Fatal(err)
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		r.t.Fatalf("%s/.git = %q, want a gitdir: pointer", path, data)
	}
	return &wtTree{t: r.t, Repo: r, Name: name, Branch: branch, Path: path, AdminDir: admin}
}

func (w *wtTree) head() string { return wtGit(w.t, w.Path, "rev-parse", "HEAD") }

// commit writes file and commits it (old commit date).
func (w *wtTree) commit(rel, content string) {
	w.t.Helper()
	wtWriteFile(w.t, filepath.Join(w.Path, rel), content)
	wtGit(w.t, w.Path, "add", rel)
	wtGit(w.t, w.Path, "commit", "-q", "-m", "add "+rel)
}

// age sets the mtime of every file under the worktree and its admin dir to
// now-d. Call it after the last write of a scenario.
func (w *wtTree) age(d time.Duration) {
	w.t.Helper()
	when := time.Now().Add(-d)
	for _, root := range []string{w.Path, w.AdminDir} {
		err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.Type()&os.ModeSymlink != 0 {
				return nil
			}
			return os.Chtimes(p, when, when)
		})
		if err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *wtTree) exists() bool      { _, err := os.Lstat(w.Path); return err == nil }
func (w *wtTree) adminExists() bool { _, err := os.Lstat(w.AdminDir); return err == nil }

func (w *wtTree) branchExists() bool {
	return exec.Command("git", "-C", w.Repo.Root, "show-ref", "--verify", "--quiet", "refs/heads/"+w.Branch).Run() == nil
}

// fakeOutcomeReader is the worktree-cleanup pass's GitHub reader double: it
// answers ReadOutcomes from a script and records every call, so tests can assert
// both the verdict-driven removals and "makes no GitHub reads". An unscripted
// number answers Unknown with an error, as the real reader fails open. Safe for
// concurrent use: the loop tests call it from worker goroutines.
type fakeOutcomeReader struct {
	mu      sync.Mutex
	results map[ticketstate.Repo]map[int]ticketstate.OutcomeResult
	calls   []readCall
	// beforeRead, when set, runs in every ReadOutcomes after the call is recorded
	// and outside the lock, for tests that need a blocking reader.
	beforeRead func(ctx context.Context)
}

var _ outcomeReader = (*fakeOutcomeReader)(nil)

func (f *fakeOutcomeReader) ReadOutcomes(ctx context.Context, repo ticketstate.Repo, nums []int) map[int]ticketstate.OutcomeResult {
	f.mu.Lock()
	f.calls = append(f.calls, readCall{Repo: repo, Nums: slices.Clone(nums)})
	f.mu.Unlock()
	if f.beforeRead != nil {
		f.beforeRead(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[int]ticketstate.OutcomeResult, len(nums))
	for _, n := range nums {
		res, ok := f.results[repo][n]
		if !ok {
			res = ticketstate.OutcomeResult{Err: fmt.Errorf("fakeOutcomeReader: no scripted outcome for %s/%s#%d", repo.Owner, repo.Name, n)}
		}
		out[n] = res
	}
	return out
}

func (f *fakeOutcomeReader) script(repo ticketstate.Repo, n int, res ticketstate.OutcomeResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.results == nil {
		f.results = make(map[ticketstate.Repo]map[int]ticketstate.OutcomeResult)
	}
	if f.results[repo] == nil {
		f.results[repo] = make(map[int]ticketstate.OutcomeResult)
	}
	f.results[repo][n] = res
}

// merged scripts ticket n of r as a merged PR whose head is w's HEAD.
func (f *fakeOutcomeReader) merged(r *wtRepo, n int, w *wtTree) {
	f.script(r.Repo, n, ticketstate.OutcomeResult{Outcome: ticketstate.OutcomePRMerged, Heads: []string{w.head()}})
}

func (f *fakeOutcomeReader) open(r *wtRepo, n int) {
	f.script(r.Repo, n, ticketstate.OutcomeResult{Outcome: ticketstate.OutcomeOpen})
}

func (f *fakeOutcomeReader) recorded() []readCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeOutcomeReader) readsFor(repo ticketstate.Repo) int {
	n := 0
	for _, c := range f.recorded() {
		if c.Repo == repo {
			n++
		}
	}
	return n
}

// paneLister is the worktree pass's tmux pane-list double: it counts reads
// (atomically, for the loop tests) and answers a settable list and error.
type paneLister struct {
	mu    sync.Mutex
	panes []tmux.LivePane
	err   error
	calls atomic.Int64
}

func (l *paneLister) list() ([]tmux.LivePane, error) {
	l.calls.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.panes), l.err
}

func (l *paneLister) set(panes []tmux.LivePane, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.panes, l.err = panes, err
}

// wtFixture is a test daemon wired to the real resolver, the real git-backed
// classification and removal, and the doubles above, over XDG directories private
// to the test.
type wtFixture struct {
	t        *testing.T
	d        *Daemon
	mc       *tmuxtest.MockClient
	tracker  *wcFixture // tracks agent windows the way the window-cleanup suite does
	reader   *fakeOutcomeReader
	panes    *paneLister
	base     string // holds every repo of the fixture, so registry order is controllable
	stateDir string
	cfgDir   string
}

// newWTFixture is a synchronous test daemon (newTestDaemon) wired for the pass.
func newWTFixture(t *testing.T) *wtFixture {
	t.Helper()
	mc := &tmuxtest.MockClient{}
	return newWTFixtureFor(t, newTestDaemon(mc), mc)
}

// newWTFixtureFor wires an already built daemon (for the loop tests, one built
// with newDaemon and the production goroutine runner).
func newWTFixtureFor(t *testing.T, d *Daemon, mc *tmuxtest.MockClient) *wtFixture {
	t.Helper()
	isolateGitEnv(t)
	// The ambient environment must not decide anything: CENCI_SANDBOX=1 is set in
	// the dev container, and the XDG directories are where the registry and the
	// user config live (watch/docs/test-isolation.md).
	t.Setenv("CENCI_SANDBOX", "")
	fx := &wtFixture{
		t: t, d: d, mc: mc,
		tracker:  &wcFixture{t: t, d: d, mc: mc},
		reader:   &fakeOutcomeReader{},
		panes:    &paneLister{},
		base:     wtRealPath(t, t.TempDir()),
		stateDir: wtRealPath(t, t.TempDir()),
		cfgDir:   wtRealPath(t, t.TempDir()),
	}
	t.Setenv("XDG_STATE_HOME", fx.stateDir)
	t.Setenv("XDG_CONFIG_HOME", fx.cfgDir)
	fx.wire(d, mc)
	return fx
}

// wire points d's worktree-cleanup seams at the fixture's doubles and private
// directories.
func (fx *wtFixture) wire(d *Daemon, mc *tmuxtest.MockClient) {
	fx.d, fx.mc = d, mc
	fx.tracker = &wcFixture{t: fx.t, d: d, mc: mc}
	d.closeGuard = nil
	d.worktreeReader = fx.reader
	d.newWorktreeResolver = func() repoResolver { return &ticketstate.Resolver{} }
	d.worktreeListPanes = fx.panes.list
	// The pass reads the owned runs through this seam (#1909) and treats a nil one
	// as unreadable. A daemon with its own store (newOwnedWorld) keeps it.
	if d.owned.list == nil {
		d.owned.list = func(context.Context, func(refinerun.OwnedRun) bool) ([]refinerun.OwnedRun, error) {
			return []refinerun.OwnedRun{}, nil
		}
	}
	if d.owned.legacy == nil {
		d.owned.legacy = func(context.Context) ([]refinerun.OwnedRun, error) { return nil, nil }
	}
	d.worktreeInSandbox = func() bool { return false }
	d.worktreeRegistryPath = filepath.Join(fx.stateDir, "cenci", "worktree-repos.json")
	d.worktreeUserConfigPath = filepath.Join(fx.cfgDir, "cenci", "config.json")
}

// restart is a new daemon over the same state directories, as after a restart:
// no sessions, no windows, only what was persisted.
func (fx *wtFixture) restart() *wtFixture {
	fx.t.Helper()
	mc := &tmuxtest.MockClient{}
	next := *fx
	next.wire(newTestDaemon(mc), mc)
	return &next
}

func (fx *wtFixture) addRepo(name, configJSON string) *wtRepo {
	fx.t.Helper()
	return fx.addRepoWithOrigin(name, configJSON, "https://github.com/acme/"+name+".git")
}

// addRepoWithOrigin creates a main checkout at <base>/<name> with one commit and a
// remote-tracking ref at HEAD (so a worktree at HEAD counts as pushed). An empty
// origin leaves the repo without an origin remote.
func (fx *wtFixture) addRepoWithOrigin(name, configJSON, origin string) *wtRepo {
	fx.t.Helper()
	root := filepath.Join(fx.base, name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		fx.t.Fatal(err)
	}
	wtGit(fx.t, root, "init", "-q", "-b", "main")
	wtWriteFile(fx.t, filepath.Join(root, "tracked.txt"), "tracked\n")
	wtWriteFile(fx.t, filepath.Join(root, ".gitignore"), ".worktrees/\n.cenci/\n")
	wtGit(fx.t, root, "add", "-A")
	wtGit(fx.t, root, "commit", "-q", "-m", "init")
	wtGit(fx.t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
	if origin != "" {
		wtGit(fx.t, root, "remote", "add", "origin", origin)
	}
	if configJSON != "" {
		wtWriteFile(fx.t, filepath.Join(root, ".cenci", "config.json"), configJSON)
	}
	return &wtRepo{t: fx.t, Root: root, Repo: ticketstate.Repo{Owner: "acme", Name: name}}
}

// mergedWorktree is a clean worktree for ticket n, idle for 2h (beyond the 1h
// grace of a finished worktree, far below the 7d stale default), whose ticket the
// reader reports as a merged PR with the worktree's own HEAD.
func (fx *wtFixture) mergedWorktree(r *wtRepo, ticket int) *wtTree {
	fx.t.Helper()
	w := r.addWorktree(fmt.Sprintf("%d-work", ticket), fmt.Sprintf("branch-%d", ticket))
	w.age(2 * time.Hour)
	fx.reader.merged(r, ticket, w)
	return w
}

// stuckWorktree is a finished worktree (merged PR, idle 2h) that cannot be
// removed: it holds a tracked directory that was made unwritable, so deleting its
// file fails. The test is skipped where permissions do not bind (root).
func (fx *wtFixture) stuckWorktree(r *wtRepo, ticket int) *wtTree {
	fx.t.Helper()
	w := r.addWorktree(fmt.Sprintf("%d-stuck", ticket), fmt.Sprintf("branch-%d", ticket))
	w.commit("locked/file.txt", "tracked\n")
	locked := filepath.Join(w.Path, "locked")
	if err := os.Chmod(locked, 0o555); err != nil {
		fx.t.Fatal(err)
	}
	fx.t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	probe := filepath.Join(locked, "probe")
	if err := os.WriteFile(probe, nil, 0o644); err == nil {
		_ = os.Remove(probe)
		fx.t.Skip("cannot make a directory unwritable here (running as root?)")
	}
	w.age(2 * time.Hour)
	fx.reader.merged(r, ticket, w)
	return w
}

// openWorktree is the same worktree with its ticket still open: always kept.
func (fx *wtFixture) openWorktree(r *wtRepo, ticket int) *wtTree {
	fx.t.Helper()
	w := r.addWorktree(fmt.Sprintf("%d-work", ticket), fmt.Sprintf("branch-%d", ticket))
	w.age(2 * time.Hour)
	fx.reader.open(r, ticket)
	return w
}

// registerViaDispatch writes the user config with the repos as dispatch.repos[].
func (fx *wtFixture) registerViaDispatch(repos ...*wtRepo) {
	fx.t.Helper()
	type entry struct {
		Repo    string `json:"repo"`
		Dir     string `json:"dir"`
		Session string `json:"session"`
	}
	entries := make([]entry, 0, len(repos))
	for _, r := range repos {
		entries = append(entries, entry{Repo: r.Repo.Owner + "/" + r.Repo.Name, Dir: r.Root, Session: "main"})
	}
	body, err := json.Marshal(map[string]any{"dispatch": map[string]any{"repos": entries}})
	if err != nil {
		fx.t.Fatal(err)
	}
	wtWriteFile(fx.t, fx.d.worktreeUserConfigPath, string(body))
}

// seedRegistry writes the registry file directly, as a previous daemon (or a
// hostile process) would have left it.
func (fx *wtFixture) seedRegistry(dirs ...string) {
	fx.t.Helper()
	body, err := json.Marshal(map[string]any{"schemaVersion": 1, "repos": dirs})
	if err != nil {
		fx.t.Fatal(err)
	}
	wtWriteFile(fx.t, fx.d.worktreeRegistryPath, string(body))
}

func (fx *wtFixture) registry() []string {
	fx.t.Helper()
	got, err := worktreeclean.LoadRegistry(fx.d.worktreeRegistryPath)
	if err != nil {
		fx.t.Fatalf("LoadRegistry: %v", err)
	}
	return got
}

// evaluate starts the pass and returns the evaluate step's result. The test
// daemon's runner is synchronous, so the worker has finished when start returns.
func (fx *wtFixture) evaluate() worktreeEvalResult {
	fx.t.Helper()
	fx.d.startWorktreeCleanup()
	select {
	case res := <-fx.d.worktreeEvalResults:
		return res
	default:
		fx.t.Fatal("the pass delivered no evaluate result")
		return worktreeEvalResult{}
	}
}

// finish runs the loop's guard re-check and, when it hands survivors to the
// remove step, the loop's reaction to that step reporting done.
func (fx *wtFixture) finish(res worktreeEvalResult) {
	fx.t.Helper()
	fx.d.applyWorktreeGuards(res)
	select {
	case <-fx.d.worktreeRemoveDone:
		fx.d.finishWorktreeCleanup()
	default:
	}
	if fx.d.worktreeInFlight {
		fx.t.Fatal("a pass is still in flight after its last step")
	}
}

// runPass runs one whole pass: start, evaluate, guard re-check, remove.
func (fx *wtFixture) runPass() { fx.t.Helper(); fx.finish(fx.evaluate()) }

func (fx *wtFixture) requireRemoved(trees ...*wtTree) {
	fx.t.Helper()
	for _, w := range trees {
		if w.exists() {
			fx.t.Errorf("worktree %s is still on disk, want it removed", w.Path)
		}
		if w.adminExists() {
			fx.t.Errorf("admin dir %s of a removed worktree is still on disk", w.AdminDir)
		}
	}
}

func (fx *wtFixture) requireKept(trees ...*wtTree) {
	fx.t.Helper()
	for _, w := range trees {
		if !w.exists() || !w.adminExists() {
			fx.t.Errorf("worktree %s (exists %v, admin dir exists %v) was removed, want it kept", w.Path, w.exists(), w.adminExists())
		}
	}
}

// hasLine reports whether one log line contains every part.
func hasLine(logs string, parts ...string) bool {
	for _, line := range strings.Split(logs, "\n") {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) }) {
			return true
		}
	}
	return false
}

// removedLine finds the removal log line of path with the given reason and
// returns the bytes it reports as freed.
func removedLine(logs, path, reason string) (freed int64, ok bool) {
	re := regexp.MustCompile(`worktree-cleanup: removed ` + regexp.QuoteMeta(strconv.Quote(path)) + `: ` + regexp.QuoteMeta(reason) + `, freed ([0-9]+) bytes`)
	m := re.FindStringSubmatch(logs)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return n, err == nil
}

// ---------------------------------------------------------------------------
// The pass: removals and what is logged
// ---------------------------------------------------------------------------

// AC5 (and the removal-logging AC): a pass over a registered real-git repo with a
// fake reader removes a merged PR's worktree that has been inactive for over 1h,
// and keeps the worktree of a ticket that has a live window. The removal is logged
// with its path, its reason and the bytes freed, without -verbose.
func TestWorktreeCleanup_RemovesAMergedWorktreeAndKeepsOneWithALiveTicketWindow(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	merged := fx.mergedWorktree(r, 782)
	live := fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	fx.tracker.addWindow(783, "")
	if fx.d.cfg.Verbose {
		t.Fatal("fixture premise broken: the removal log must be asserted without -verbose")
	}
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(merged)
	fx.requireKept(live)
	freed, ok := removedLine(logs.String(), merged.Path, "finished")
	if !ok {
		t.Fatalf("log has no removal line for %s with reason finished; log:\n%s", merged.Path, logs)
	}
	if freed <= 0 {
		t.Errorf("removal logged %d bytes freed, want the worktree's size", freed)
	}
	if hasLine(logs.String(), "removed", strconv.Quote(live.Path)) {
		t.Errorf("the kept worktree %s is logged as removed:\n%s", live.Path, logs)
	}
	if merged.branchExists() {
		t.Errorf("branch %s of a finished worktree is still there, want it deleted with the worktree", merged.Branch)
	}
	calls := fx.reader.recorded()
	if len(calls) != 1 || calls[0].Repo != r.Repo || !slices.Equal(sorted(calls[0].Nums), []int{782, 783}) {
		t.Errorf("reader calls = %+v, want one call for %v with tickets [782 783]", calls, r.Repo)
	}
}

func sorted(nums []int) []int {
	out := slices.Clone(nums)
	slices.Sort(out)
	return out
}

// The fixtures encode verdicts every case below relies on (a merged worktree idle
// for 2h is finished, an old ticketless worktree is stale, a worktree of a repo
// without an origin would be stale-removable if it were processed). This pins them
// against the classifier alone, without the daemon, so a fixture that drifts fails
// here by name instead of making a "kept" assertion pass for the wrong reason. It
// passes before the pass exists, by design.
func TestWorktreeCleanupFixtures_ClassifyAsTheCasesAssume(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	merged := fx.mergedWorktree(r, 782)
	open := fx.openWorktree(r, 790)
	stuck := r.addWorktree("781-stuck", "branch-781")
	stuck.commit("locked/file.txt", "tracked\n")
	stuck.age(2 * time.Hour)
	fx.reader.merged(r, 781, stuck)
	idle := r.addWorktree("scratch", "scratch-branch")
	idle.age(30 * 24 * time.Hour)
	twoHours := r.addWorktree("twohours", "twohours-branch")
	twoHours.age(2 * time.Hour)
	recent := r.addWorktree("recent", "recent-branch")
	recent.age(10 * time.Minute)
	noOrigin := fx.addRepoWithOrigin("noorigin", "", "")
	noOriginIdle := noOrigin.addWorktree("scratch", "scratch-branch")
	noOriginIdle.age(30 * 24 * time.Hour)

	classify := func(repo *wtRepo, staleAfter time.Duration) map[string]worktreeclean.Classification {
		t.Helper()
		pass := func(context.Context, worktreeclean.Target) (bool, error) { return false, nil }
		main, entries, err := worktreeclean.Enumerate(context.Background(), repo.Root)
		if err != nil {
			t.Fatalf("Enumerate: %v", err)
		}
		out := make(map[string]worktreeclean.Classification)
		for _, c := range worktreeclean.ClassifyAll(context.Background(), main, entries, worktreeclean.Options{
			StaleAfter: staleAfter, Outcomes: fx.reader.results[repo.Repo], InUse: pass, Babysit: pass,
		}) {
			out[c.Entry.Name] = c
		}
		return out
	}
	const defaultStale = 7 * 24 * time.Hour
	byDefault := classify(r, defaultStale)
	byHour := classify(r, time.Hour)
	for _, tt := range []struct {
		name    string
		got     worktreeclean.Classification
		verdict worktreeclean.Verdict
		reason  worktreeclean.KeepReason
	}{
		{"merged ticket idle 2h", byDefault[merged.Name], worktreeclean.VerdictFinished, ""},
		{"merged ticket with an unpushed commit covered by the PR head", byDefault[stuck.Name], worktreeclean.VerdictFinished, ""},
		{"open ticket", byDefault[open.Name], worktreeclean.VerdictKeep, worktreeclean.KeepActive},
		{"ticketless idle 30d, default staleAfter", byDefault[idle.Name], worktreeclean.VerdictStale, ""},
		{"ticketless idle 2h, default staleAfter", byDefault[twoHours.Name], worktreeclean.VerdictKeep, worktreeclean.KeepActive},
		{"ticketless idle 2h, staleAfter 1h", byHour[twoHours.Name], worktreeclean.VerdictStale, ""},
		{"ticketless idle 10m, staleAfter 1h", byHour[recent.Name], worktreeclean.VerdictKeep, worktreeclean.KeepActive},
		{"idle worktree of a repo without an origin", classify(noOrigin, defaultStale)[noOriginIdle.Name], worktreeclean.VerdictStale, ""},
	} {
		if tt.got.Verdict != tt.verdict || tt.got.Reason != tt.reason {
			t.Errorf("%s: verdict %q reason %q (err %v), want verdict %q reason %q", tt.name, tt.got.Verdict, tt.got.Reason, tt.got.Err, tt.verdict, tt.reason)
		}
	}
}

// Whatever tmux shows to be in use is kept: a window named for the ticket, a pane
// whose directory is the worktree or inside it. A sibling that merely shares the
// path prefix and another ticket's window do not block it. The control worktree is
// removed in every row.
func TestWorktreeCleanup_KeepsWhatTmuxShowsInUse(t *testing.T) {
	tests := []struct {
		name       string
		windowName string
		cwd        string // "{wt}" is the target worktree's path
		wantKept   bool
	}{
		{"window named for the ticket", "784-implement", "/home/dev", true},
		{"pane in the worktree", "sh", "{wt}", true},
		{"pane in a subdirectory of the worktree", "sh", "{wt}/pkg/sub", true},
		{"pane in a sibling sharing the path prefix", "sh", "{wt}-other/sub", false},
		{"window of another ticket sharing the digits", "7840-implement", "/home/dev", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newWTFixture(t)
			r := fx.addRepo("alpha", "")
			target := fx.mergedWorktree(r, 784)
			control := fx.mergedWorktree(r, 785)
			fx.registerViaDispatch(r)
			fx.panes.set([]tmux.LivePane{{PaneID: "%1", WindowName: tt.windowName, CurrentPath: strings.ReplaceAll(tt.cwd, "{wt}", target.Path)}}, nil)

			fx.runPass()

			fx.requireRemoved(control)
			if tt.wantKept {
				fx.requireKept(target)
			} else {
				fx.requireRemoved(target)
			}
		})
	}
}

// A worktree idle past staleAfter is removed as stale (reason logged, branch kept
// so the work can be restored); one inside the window is left alone.
func TestWorktreeCleanup_StaleWorktreeIsRemovedLoggedAndKeepsItsBranch(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", `{"worktreeCleanup":{"staleAfter":"1h"}}`)
	idle := r.addWorktree("scratch", "scratch-branch")
	idle.age(2 * time.Hour)
	recent := r.addWorktree("recent", "recent-branch")
	recent.age(10 * time.Minute)
	fx.registerViaDispatch(r)
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(idle)
	fx.requireKept(recent)
	if freed, ok := removedLine(logs.String(), idle.Path, "stale"); !ok || freed <= 0 {
		t.Errorf("removal line for %s with reason stale and a positive size = (%d, %v); log:\n%s", idle.Path, freed, ok, logs)
	}
	if !idle.branchExists() {
		t.Errorf("branch %s of a stale worktree was deleted, want it kept so the work can be restored", idle.Branch)
	}
}

// Removals are always logged; kept worktrees only with -verbose.
func TestWorktreeCleanup_KeptWorktreesAreLoggedOnlyWithVerbose(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			fx := newWTFixture(t)
			fx.d.cfg.Verbose = verbose
			r := fx.addRepo("alpha", "")
			removed := fx.mergedWorktree(r, 782)
			kept := fx.openWorktree(r, 790)
			fx.registerViaDispatch(r)
			logs := captureLog(t)

			fx.runPass()

			fx.requireRemoved(removed)
			fx.requireKept(kept)
			if _, ok := removedLine(logs.String(), removed.Path, "finished"); !ok {
				t.Errorf("the removal is not logged (verbose=%v); log:\n%s", verbose, logs)
			}
			keptLogged := hasLine(logs.String(), "worktree-cleanup:", strconv.Quote(kept.Path))
			if keptLogged != verbose {
				t.Errorf("kept worktree logged = %v with verbose=%v, want %v; log:\n%s", keptLogged, verbose, verbose, logs)
			}
		})
	}
}

// A keep that carries an error (here an unreadable pipeline state file) is a read
// failure and is always logged with its quoted worktree path, redacted; a plain
// policy keep (an open ticket) stays verbose-only.
func TestWorktreeCleanup_KeptWorktreeWithAReadFailureIsLoggedWithoutVerbose(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	unreadable := fx.mergedWorktree(r, 782)
	policy := fx.openWorktree(r, 790)
	wtWriteFile(t, filepath.Join(r.Root, ".cenci", "pipeline", "782.json"), "not json at all")
	fx.registerViaDispatch(r)
	logs := captureLog(t)

	fx.runPass()

	fx.requireKept(unreadable, policy)
	if !hasLine(logs.String(), "worktree-cleanup:", "kept", strconv.Quote(unreadable.Path), "decode") {
		t.Errorf("the read failure is not logged without -verbose; log:\n%s", logs)
	}
	if hasLine(logs.String(), "worktree-cleanup:", strconv.Quote(policy.Path)) {
		t.Errorf("a plain policy keep is logged without -verbose; log:\n%s", logs)
	}
}

// ---------------------------------------------------------------------------
// Per-repo configuration
// ---------------------------------------------------------------------------

// worktreeCleanup.enabled: false means no GitHub reads and no removals for that
// repo (the control repo next to it is cleaned); the skip is logged only with
// -verbose.
func TestWorktreeCleanup_OptedOutRepoMakesNoReadsAndRemovesNothing(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			fx := newWTFixture(t)
			fx.d.cfg.Verbose = verbose
			optedOut := fx.addRepo("alpha", `{"worktreeCleanup":{"enabled":false}}`)
			optedOutWT := fx.mergedWorktree(optedOut, 782)
			optedOutStale := optedOut.addWorktree("scratch", "scratch-branch")
			optedOutStale.age(30 * 24 * time.Hour)
			control := fx.addRepo("beta", "")
			controlWT := fx.mergedWorktree(control, 783)
			fx.registerViaDispatch(optedOut, control)
			logs := captureLog(t)

			fx.runPass()

			fx.requireRemoved(controlWT)
			fx.requireKept(optedOutWT, optedOutStale)
			if n := fx.reader.readsFor(optedOut.Repo); n != 0 {
				t.Errorf("reader called %d times for the opted-out repo, want none", n)
			}
			logged := strings.Contains(logs.String(), optedOut.Root)
			if logged != verbose {
				t.Errorf("opted-out repo mentioned in the log = %v with verbose=%v, want %v; log:\n%s", logged, verbose, verbose, logs)
			}
		})
	}
}

// A malformed repo config skips that repo for the pass and is logged (without
// -verbose); the other repo is still cleaned. A malformed staleAfter must not be
// swapped for the default.
func TestWorktreeCleanup_MalformedRepoConfigSkipsThatRepoAndLogsIt(t *testing.T) {
	tests := []struct{ name, config string }{
		{"not JSON", `{"worktreeCleanup":`},
		{"enabled is not a boolean", `{"worktreeCleanup":{"enabled":"yes"}}`},
		{"staleAfter is not positive", `{"worktreeCleanup":{"staleAfter":"-1h"}}`},
		{"the block is not an object", `{"worktreeCleanup":[]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newWTFixture(t)
			broken := fx.addRepo("alpha", tt.config)
			brokenWT := fx.mergedWorktree(broken, 782)
			control := fx.addRepo("beta", "")
			controlWT := fx.mergedWorktree(control, 783)
			fx.registerViaDispatch(broken, control)
			logs := captureLog(t)

			fx.runPass()

			fx.requireRemoved(controlWT)
			fx.requireKept(brokenWT)
			if n := fx.reader.readsFor(broken.Repo); n != 0 {
				t.Errorf("reader called %d times for the repo with a malformed config, want none", n)
			}
			if !hasLine(logs.String(), "worktree-cleanup:", broken.Root) {
				t.Errorf("no log line names the skipped repo %s; log:\n%s", broken.Root, logs)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// The registry
// ---------------------------------------------------------------------------

// dispatch.repos[].dir from the user config is registered without any window, and
// persisted.
func TestWorktreeCleanup_DispatchConfigReposAreRegisteredPersistedAndProcessed(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	if _, err := os.Stat(fx.d.worktreeRegistryPath); !os.IsNotExist(err) {
		t.Fatalf("fixture premise broken: the registry exists before the first pass (err %v)", err)
	}

	fx.runPass()

	fx.requireRemoved(w)
	if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
		t.Errorf("persisted registry = %v, want [%s]", got, r.Root)
	}
}

// A repo registered through a window's @cenci-repo-dir stays registered after the
// window closes and after a daemon restart. The window was launched inside a
// worktree of the repo, so what is registered must be the main checkout (the
// worktree itself is about to be reclaimed).
func TestWorktreeCleanup_RepoFromAWindowStaysRegisteredAfterTheWindowClosesAndTheDaemonRestarts(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	first := fx.openWorktree(r, 782)
	second := fx.openWorktree(r, 783)
	window := fx.tracker.addNamedWindow("999-implement", first.Path)

	fx.runPass()

	fx.requireKept(first, second)
	if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
		t.Fatalf("persisted registry = %v, want the main checkout [%s], not the worktree the window ran in", got, r.Root)
	}

	// The window closes: no session, no repo dir left anywhere but the registry.
	fx.tracker.event(window, "SessionEnd")
	if len(fx.d.sessions) != 0 {
		t.Fatalf("fixture premise broken: %d sessions left after SessionEnd", len(fx.d.sessions))
	}
	fx.reader.merged(r, 782, first)
	fx.runPass()
	fx.requireRemoved(first)
	fx.requireKept(second)

	// The daemon restarts: a new daemon with no window reads the registry file.
	fx.reader.merged(r, 783, second)
	restarted := fx.restart()
	restarted.runPass()
	restarted.requireRemoved(second)
}

// Entries whose directory no longer exists are dropped from the persisted
// registry; the other repo is still processed.
func TestWorktreeCleanup_RegistryDropsReposWhoseDirectoryIsGone(t *testing.T) {
	fx := newWTFixture(t)
	gone := fx.addRepo("alpha", "")
	keep := fx.addRepo("beta", "")
	fx.openWorktree(keep, 783)
	fx.registerViaDispatch(gone, keep)
	fx.runPass()
	if got := fx.registry(); !slices.Equal(got, []string{gone.Root, keep.Root}) {
		t.Fatalf("fixture premise broken: registry = %v, want both repos", got)
	}
	if err := os.RemoveAll(gone.Root); err != nil {
		t.Fatal(err)
	}
	merged := fx.mergedWorktree(keep, 784)

	fx.runPass()

	fx.requireRemoved(merged)
	if got := fx.registry(); !slices.Equal(got, []string{keep.Root}) {
		t.Errorf("persisted registry = %v, want only [%s]", got, keep.Root)
	}
}

// A toplevel from @cenci-repo-dir is registered only after it passes validation:
// a directory that is not a git repo, a relative path and a path with a newline
// are never registered. The control repo's window registers and is cleaned.
// Failing values are logged only with -verbose, always quoted.
func TestWorktreeCleanup_WindowDirsThatFailValidationAreNeverRegistered(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			fx := newWTFixture(t)
			fx.d.cfg.Verbose = verbose
			r := fx.addRepo("alpha", "")
			w := fx.mergedWorktree(r, 782)
			notGit := wtRealPath(t, t.TempDir())
			const relative, forged = "relative/path", "/abs/new\nline"
			fx.tracker.addNamedWindow("901-implement", notGit)
			fx.tracker.addNamedWindow("902-implement", relative)
			fx.tracker.addNamedWindow("903-implement", forged)
			fx.tracker.addNamedWindow("904-implement", r.Root)
			logs := captureLog(t)

			fx.runPass()

			fx.requireRemoved(w)
			if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
				t.Errorf("persisted registry = %v, want only the valid [%s]", got, r.Root)
			}
			if strings.Contains(logs.String(), forged) {
				t.Errorf("the raw newline-bearing value forged log lines:\n%q", logs)
			}
			if logged := strings.Contains(logs.String(), notGit); logged != verbose {
				t.Errorf("rejected window dir mentioned in the log = %v with verbose=%v, want %v; log:\n%s", logged, verbose, verbose, logs)
			}
		})
	}
}

// Registry entries read back from disk are validated again before use: a plain
// directory, a relative path and a repo whose origin cannot be parsed are never
// processed (the latter skipped entirely, stale cleanup included), while an
// identical repo with a parseable origin is.
func TestWorktreeCleanup_RegistryEntriesAreRevalidatedBeforeUse(t *testing.T) {
	fx := newWTFixture(t)
	good := fx.addRepo("alpha", "")
	goodWT := fx.mergedWorktree(good, 782)
	staleControl := fx.addRepo("control", "")
	staleControlWT := staleControl.addWorktree("scratch", "scratch-branch")
	staleControlWT.age(30 * 24 * time.Hour)
	noOrigin := fx.addRepoWithOrigin("noorigin", "", "")
	noOriginWT := noOrigin.addWorktree("scratch", "scratch-branch")
	noOriginWT.age(30 * 24 * time.Hour)
	plain := wtRealPath(t, t.TempDir())
	fx.seedRegistry(good.Root, plain, "relative/repo", noOrigin.Root, staleControl.Root)

	fx.runPass()

	fx.requireRemoved(goodWT, staleControlWT)
	fx.requireKept(noOriginWT)
	for _, c := range fx.reader.recorded() {
		if c.Repo != good.Repo {
			t.Errorf("reader called for %v, want only the valid repo %v", c.Repo, good.Repo)
		}
	}
}

// Two entries that resolve to the same repo (the main checkout and a
// subdirectory of it) are processed once.
func TestWorktreeCleanup_EntriesOfOneRepoAreProcessedOnce(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	sub := filepath.Join(r.Root, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.seedRegistry(r.Root, sub)
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(w)
	if n := fx.reader.readsFor(r.Repo); n != 1 {
		t.Errorf("reader called %d times for one repo registered twice, want 1", n)
	}
	if n := strings.Count(logs.String(), "removed "+strconv.Quote(w.Path)); n != 1 {
		t.Errorf("removal logged %d times, want once; log:\n%s", n, logs)
	}
}

// A user config that cannot be read is logged and contributes nothing; the repos
// already registered are still processed.
func TestWorktreeCleanup_UnreadableDispatchConfigKeepsTheRegisteredRepos(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.seedRegistry(r.Root)
	wtWriteFile(t, fx.d.worktreeUserConfigPath, `{"dispatch":`)
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(w)
	if !hasLine(logs.String(), "worktree-cleanup:", fx.d.worktreeUserConfigPath) {
		t.Errorf("no log line names the unreadable config %s; log:\n%s", fx.d.worktreeUserConfigPath, logs)
	}
	if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
		t.Errorf("persisted registry = %v, want the existing entry kept: [%s]", got, r.Root)
	}
}

// A corrupt registry file is logged and rebuilt from this pass's candidates.
func TestWorktreeCleanup_CorruptRegistryIsLoggedAndRebuilt(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	wtWriteFile(t, fx.d.worktreeRegistryPath, "{corrupt")
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(w)
	if !hasLine(logs.String(), "worktree-cleanup:", fx.d.worktreeRegistryPath) {
		t.Errorf("no log line names the corrupt registry %s; log:\n%s", fx.d.worktreeRegistryPath, logs)
	}
	if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
		t.Errorf("persisted registry = %v, want it rebuilt as [%s]", got, r.Root)
	}
}

// ---------------------------------------------------------------------------
// Failing closed: unreadable live state
// ---------------------------------------------------------------------------

// Any tmux error other than "no server running", and running inside the sandbox,
// leave every worktree in place with the reason logged: no enumeration, no GitHub
// read, no removal. The registry is still updated (the control that the pass ran).
func TestWorktreeCleanup_UnreadableTmuxRemovesNothingAndSaysWhy(t *testing.T) {
	tests := []struct {
		name          string
		tmuxErr       error
		sandbox       bool
		wantTmuxReads bool
	}{
		{"tmux error", errors.New("error connecting to /tmp/tmux-1000/default (No such file or directory)"), false, true},
		{"tmux binary missing", fmt.Errorf("list-panes: %w", os.ErrNotExist), false, true},
		{"inside the sandbox", nil, true, false},
		{"sandbox beats a benign no-server answer", tmux.ErrNoServer, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newWTFixture(t)
			r := fx.addRepo("alpha", "")
			w := fx.mergedWorktree(r, 782)
			fx.registerViaDispatch(r)
			fx.panes.set(nil, tt.tmuxErr)
			fx.d.worktreeInSandbox = func() bool { return tt.sandbox }
			logs := captureLog(t)

			fx.runPass()

			fx.requireKept(w)
			if calls := fx.reader.recorded(); len(calls) != 0 {
				t.Errorf("reader calls = %+v, want none: nothing may be read from GitHub when in-use status is unknown", calls)
			}
			if !hasLine(logs.String(), "worktree-cleanup:", "in-use status unknown") {
				t.Errorf("no log line says in-use status is unknown; log:\n%s", logs)
			}
			if got := fx.registry(); !slices.Equal(got, []string{r.Root}) {
				t.Errorf("persisted registry = %v, want [%s]: the registry update still happens", got, r.Root)
			}
			if reads := fx.panes.calls.Load() > 0; reads != tt.wantTmuxReads {
				t.Errorf("tmux read = %v, want %v", reads, tt.wantTmuxReads)
			}
		})
	}
}

// "No server running" is an answer (no windows), not a failure: the narrow match
// must not turn it into "unreadable" (watch/AGENTS.md match-miss rule).
func TestWorktreeCleanup_NoTmuxServerIsNotAFailure(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	fx.panes.set(nil, fmt.Errorf("list-panes: %w", tmux.ErrNoServer))
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(w)
	if strings.Contains(logs.String(), "in-use status unknown") {
		t.Errorf("log reports unknown in-use status for a benign no-server answer:\n%s", logs)
	}
}

// The tmux list is read again right before the removals: it turning unreadable
// after the evaluation removes nothing.
func TestWorktreeCleanup_TmuxTurningUnreadableBeforeRemovalKeepsEverything(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	first, second := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	res := fx.evaluate()
	if n := fx.reader.readsFor(r.Repo); n != 1 {
		t.Fatalf("fixture premise broken: the evaluate step made %d reads, want 1", n)
	}
	fx.panes.set(nil, errors.New("error connecting to /tmp/tmux-1000/default"))
	logs := captureLog(t)

	fx.finish(res)

	fx.requireKept(first, second)
	if !hasLine(logs.String(), "worktree-cleanup:", "in-use status unknown") {
		t.Errorf("no log line says in-use status is unknown; log:\n%s", logs)
	}
}

// The tmux list is read again before EACH removal, not once per step: a shell
// opened inside the second worktree while the first is being removed keeps the
// second. The pane appears only once the first worktree is gone from disk.
func TestWorktreeCleanup_ShellOpenedMidRemovalStepKeepsTheLaterWorktree(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	first, second := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	res := fx.evaluate()
	fx.d.worktreeListPanes = func() ([]tmux.LivePane, error) {
		if first.exists() {
			return nil, nil
		}
		return []tmux.LivePane{{PaneID: "%7", WindowName: "sh", CurrentPath: second.Path}}, nil
	}

	fx.finish(res)

	fx.requireRemoved(first)
	fx.requireKept(second)
}

// Likewise tmux turning unreadable between two removals stops the step: the
// second worktree is kept and the unknown in-use status is logged.
func TestWorktreeCleanup_TmuxTurningUnreadableMidRemovalStepKeepsTheLaterWorktree(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	first, second := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	res := fx.evaluate()
	fx.d.worktreeListPanes = func() ([]tmux.LivePane, error) {
		if first.exists() {
			return nil, nil
		}
		return nil, errors.New("error connecting to /tmp/tmux-1000/default")
	}
	logs := captureLog(t)

	fx.finish(res)

	fx.requireRemoved(first)
	fx.requireKept(second)
	if !hasLine(logs.String(), "worktree-cleanup:", "in-use status unknown") {
		t.Errorf("no log line says in-use status is unknown; log:\n%s", logs)
	}
}

// A shell opened inside a worktree after it was evaluated keeps it: the pane
// directories are read again in the remove step. The other worktree goes.
func TestWorktreeCleanup_ShellOpenedInAWorktreeAfterEvaluationKeepsIt(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	entered, control := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	res := fx.evaluate()
	fx.panes.set([]tmux.LivePane{{PaneID: "%7", WindowName: "sh", CurrentPath: entered.Path + "/pkg"}}, nil)

	fx.finish(res)

	fx.requireKept(entered)
	fx.requireRemoved(control)
}

// ---------------------------------------------------------------------------
// Re-checks between the steps
// ---------------------------------------------------------------------------

// A window or busy session for the ticket that appears after the evaluation, on
// the loop, keeps the worktree; the control worktree goes.
func TestWorktreeCleanup_WindowOrBusySessionAppearingAfterEvaluationKeepsTheWorktree(t *testing.T) {
	tests := []struct{ name, eventType string }{
		{"a done window", ""},
		{"a running session", "UserPromptSubmit"},
		{"a session needing input", "PermissionRequest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := newWTFixture(t)
			r := fx.addRepo("alpha", "")
			target, control := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
			fx.registerViaDispatch(r)
			res := fx.evaluate()
			w := fx.tracker.addWindow(782, "")
			if tt.eventType != "" {
				fx.tracker.event(w, tt.eventType)
			}

			fx.finish(res)

			fx.requireKept(target)
			fx.requireRemoved(control)
		})
	}
}

// The babysit guard is consulted for the ticket in both the evaluate step and the
// loop re-check: a supervisor armed before the pass or after the evaluation keeps
// the worktree.
func TestWorktreeCleanup_BabysitSupervisorKeepsTheWorktreeWhenArmedBeforeOrAfterEvaluation(t *testing.T) {
	for _, armedBeforeEvaluation := range []bool{true, false} {
		t.Run(fmt.Sprintf("armed before evaluation=%v", armedBeforeEvaluation), func(t *testing.T) {
			fx := newWTFixture(t)
			r := fx.addRepo("alpha", "")
			target, control := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
			fx.registerViaDispatch(r)
			var armed atomic.Bool
			var mu sync.Mutex
			var asked []string
			fx.d.worktreeBabysit = func(ticket string) (bool, string, error) {
				mu.Lock()
				asked = append(asked, ticket)
				mu.Unlock()
				return ticket == "782" && armed.Load(), "babysit supervising PR #790, CI not green", nil
			}
			armed.Store(armedBeforeEvaluation)
			res := fx.evaluate()
			armed.Store(true)

			fx.finish(res)

			fx.requireKept(target)
			fx.requireRemoved(control)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(asked, "782") {
				t.Errorf("babysit guard asked about %v, want it consulted with ticket 782", asked)
			}
		})
	}
}

// scratchWorktree is an old worktree with no ticket: stale, removable on its own
// facts, and never asked about babysit. It is the control of the babysit-unknown
// cases below, where every ticketed worktree must be kept.
func (fx *wtFixture) scratchWorktree(r *wtRepo) *wtTree {
	fx.t.Helper()
	w := r.addWorktree("scratch", "scratch-branch")
	w.age(30 * 24 * time.Hour)
	return w
}

// #1300: the pass reads babysit through the strict variant. A corrupt state file
// means no ticketed worktree can be tied to a supervisor, so it is kept, and the
// cause is logged without -verbose (a persistent corrupt file would otherwise
// silently disable the cleanup). The control is the ticketless worktree, which is
// never asked and goes. This runs through the daemon's default babysit seam over
// the fixture's private XDG state directory.
func TestWorktreeCleanup_CorruptBabysitStateKeepsTheTicketedWorktreeAndLogsTheCause(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	target := fx.mergedWorktree(r, 782)
	control := fx.scratchWorktree(r)
	fx.registerViaDispatch(r)
	corrupt := filepath.Join(fx.stateDir, "cenci", "babysit", "corrupt.json")
	wtWriteFile(t, corrupt, "{not json")
	if fx.d.cfg.Verbose {
		t.Fatal("fixture premise broken: the cause must be logged without -verbose")
	}
	logs := captureLog(t)

	fx.runPass()

	fx.requireKept(target)
	fx.requireRemoved(control)
	if !hasLine(logs.String(), "worktree-cleanup:", "kept", strconv.Quote(target.Path), string(worktreeclean.KeepBabysitUnknown), corrupt) {
		t.Errorf("no log line says the worktree was kept as babysit-unknown and names %s; log:\n%s", corrupt, logs)
	}
}

// #1300: the loop's re-check holds a worktree whose babysit lookup fails after the
// evaluation (the state turned unreadable in between), and logs the cause without
// -verbose. The ticketless control goes.
func TestWorktreeCleanup_BabysitLookupFailingInTheLoopRecheckKeepsTheWorktree(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	target := fx.mergedWorktree(r, 782)
	control := fx.scratchWorktree(r)
	fx.registerViaDispatch(r)
	fx.d.worktreeBabysit = func(string) (bool, string, error) { return false, "", nil }
	res := fx.evaluate()
	if len(res.removable) != 2 {
		t.Fatalf("fixture premise broken: the evaluate step judged %d worktrees removable, want 2", len(res.removable))
	}
	fx.d.worktreeBabysit = func(string) (bool, string, error) {
		return false, "", errors.New("read babysit state: permission denied")
	}
	logs := captureLog(t)

	fx.finish(res)

	fx.requireKept(target)
	fx.requireRemoved(control)
	if !hasLine(logs.String(), "worktree-cleanup:", strconv.Quote(target.Path), "permission denied") {
		t.Errorf("no log line names %s with the cause of the failed lookup; log:\n%s", target.Path, logs)
	}
}

// #1300: any unknown in-use source short-circuits the pass, not only an unreadable
// window list. A daemon snapshot that is missing (not the benign "daemon not
// running") is such a source: the evaluate step reads nothing from GitHub, removes
// nothing and says once that every worktree is kept; the remove step does the same
// without judging each survivor on its own.
func TestWorktreeCleanup_AnUnknownDaemonSnapshotShortCircuitsBothWorkerSteps(t *testing.T) {
	const shortCircuit = "keeping every worktree this pass"
	t.Run("evaluate step", func(t *testing.T) {
		fx := newWTFixture(t)
		r := fx.addRepo("alpha", "")
		first, second := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
		fx.registerViaDispatch(r)
		logs := captureLog(t)

		res := evaluateWorktreeCleanup(context.Background(), fx.d.worktreeSeams(nil))

		if len(res.removable) != 0 {
			t.Errorf("removable = %d worktrees, want none", len(res.removable))
		}
		fx.requireKept(first, second)
		if n := fx.reader.readsFor(r.Repo); n != 0 {
			t.Errorf("the pass made %d GitHub reads, want none once the in-use status is unknown", n)
		}
		if n := strings.Count(logs.String(), shortCircuit); n != 1 {
			t.Errorf("the short-circuit is logged %d times, want once; log:\n%s", n, logs)
		}
	})
	t.Run("remove step", func(t *testing.T) {
		fx := newWTFixture(t)
		r := fx.addRepo("alpha", "")
		first, second := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
		fx.registerViaDispatch(r)
		res := fx.evaluate()
		if len(res.removable) != 2 {
			t.Fatalf("fixture premise broken: the evaluate step judged %d worktrees removable, want 2", len(res.removable))
		}
		logs := captureLog(t)

		removeWorktrees(context.Background(), fx.d.worktreeSeams(nil), res.removable)

		fx.requireKept(first, second)
		if n := strings.Count(logs.String(), shortCircuit); n != 1 {
			t.Errorf("the short-circuit is logged %d times, want once; log:\n%s", n, logs)
		}
	})
}

// The git checks are re-run in the remove step: a worktree that gained unsaved
// work after the evaluation is kept.
func TestWorktreeCleanup_WorktreeChangedAfterEvaluationIsKept(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	changed, control := fx.mergedWorktree(r, 782), fx.mergedWorktree(r, 783)
	fx.registerViaDispatch(r)
	res := fx.evaluate()
	wtWriteFile(t, filepath.Join(changed.Path, "notes.txt"), "unsaved agent work\n")

	fx.finish(res)

	fx.requireKept(changed)
	fx.requireRemoved(control)
	if _, err := os.Stat(filepath.Join(changed.Path, "notes.txt")); err != nil {
		t.Errorf("the unsaved file is gone: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Failures
// ---------------------------------------------------------------------------

// Fixture premise for the test below, against worktreeclean alone: the stuck
// worktree is classified finished and its removal really fails and leaves the
// directory behind. It passes before the pass exists, by design.
func TestWorktreeCleanupFixtures_AStuckWorktreeFailsToRemove(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	stuck := fx.stuckWorktree(r, 781)
	pass := func(context.Context, worktreeclean.Target) (bool, error) { return false, nil }
	o := worktreeclean.Options{StaleAfter: 7 * 24 * time.Hour, Outcomes: fx.reader.results[r.Repo], InUse: pass, Babysit: pass}
	main, entries, err := worktreeclean.Enumerate(context.Background(), r.Root)
	if err != nil {
		t.Fatal(err)
	}
	cs := worktreeclean.ClassifyAll(context.Background(), main, entries, o)
	if len(cs) != 1 || cs[0].Verdict != worktreeclean.VerdictFinished {
		t.Fatalf("classifications = %+v, want the stuck worktree finished", cs)
	}

	rem := worktreeclean.Remove(context.Background(), main, cs[0], o)

	if rem.Err == nil || !stuck.exists() {
		t.Errorf("Remove = %+v (worktree on disk: %v), want an error and the worktree left behind", rem, stuck.exists())
	}
}

// A failure while removing one worktree is logged, and the pass continues with the
// remaining worktrees of the repo and with the remaining repos. The failing
// worktree (a tracked directory that cannot be emptied) is in the first repo and
// sorts first.
func TestWorktreeCleanup_RemovalFailureIsLoggedAndThePassContinues(t *testing.T) {
	fx := newWTFixture(t)
	first := fx.addRepo("alpha", "")
	second := fx.addRepo("beta", "")
	stuck := fx.stuckWorktree(first, 781)
	sameRepo := fx.mergedWorktree(first, 783)
	otherRepo := fx.mergedWorktree(second, 790)
	fx.registerViaDispatch(first, second)
	logs := captureLog(t)

	fx.runPass()

	fx.requireRemoved(sameRepo, otherRepo)
	if !stuck.exists() {
		t.Fatal("fixture premise broken: the stuck worktree was removed, so no failure was exercised")
	}
	if !hasLine(logs.String(), "worktree-cleanup:", strconv.Quote(stuck.Path)) {
		t.Errorf("no log line names the failed worktree %s; log:\n%s", stuck.Path, logs)
	}
	if hasLine(logs.String(), strconv.Quote(stuck.Path), "freed") {
		t.Errorf("the failed removal is logged as freeing space; log:\n%s", logs)
	}
	if _, ok := removedLine(logs.String(), sameRepo.Path, "finished"); !ok {
		t.Errorf("the later worktree's removal is not logged; log:\n%s", logs)
	}
}

// Daemon logs never include remote URLs or the credentials in them, whether the
// repo's identity, a failed GitHub read or a repo that fails to resolve is being
// logged. A failed read is visible (owner/name) and leaves the worktree alone.
func TestWorktreeCleanup_LogsNeverContainRemoteURLs(t *testing.T) {
	const (
		secretURL = "https://user:SECRET@github.com/acme/widgets.git"
		brokenURL = "https://user:SECRET@github.com/broken"
	)
	for _, verbose := range []bool{false, true} {
		t.Run(fmt.Sprintf("verbose=%v", verbose), func(t *testing.T) {
			fx := newWTFixture(t)
			fx.d.cfg.Verbose = verbose
			widgets := fx.addRepoWithOrigin("widgets", "", secretURL)
			unread := widgets.addWorktree("782-work", "branch-782")
			unread.age(2 * time.Hour)
			fx.reader.script(widgets.Repo, 782, ticketstate.OutcomeResult{Err: errors.New("gh api graphql " + secretURL + ": HTTP 502")})
			broken := fx.addRepoWithOrigin("broken", "", brokenURL)
			brokenStale := broken.addWorktree("scratch", "scratch-branch")
			brokenStale.age(30 * 24 * time.Hour)
			fx.registerViaDispatch(widgets, broken)
			fx.tracker.addNamedWindow("905-implement", broken.Root)
			logs := captureLog(t)

			fx.runPass()

			fx.requireKept(unread, brokenStale)
			for _, forbidden := range []string{"SECRET", "user:", "://", "github.com/", secretURL, brokenURL} {
				if strings.Contains(logs.String(), forbidden) {
					t.Errorf("log contains %q:\n%s", forbidden, logs)
				}
			}
			if !hasLine(logs.String(), "worktree-cleanup:", "acme/widgets") {
				t.Errorf("the failed read is not logged with the repo's owner/name; log:\n%s", logs)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Concurrency: the loop, the workers, and what each may do
// ---------------------------------------------------------------------------

// A worker ctx that is already done (the step's timeout expired) skips the rest and
// is logged; the in-flight flag still clears, so the next pass runs.
func TestWorktreeCleanup_AnExpiredWorkerStepIsSkippedAndDoesNotBlockTheNextPass(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	normal := fx.d.runOffLoop
	fx.d.runOffLoop = func(_ time.Duration, fn func(ctx context.Context)) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fn(ctx)
	}
	logs := captureLog(t)

	fx.runPass()

	fx.requireKept(w)
	if !strings.Contains(logs.String(), "worktree-cleanup:") {
		t.Errorf("the skipped step is not logged; log:\n%s", logs)
	}

	fx.d.runOffLoop = normal
	fx.runPass()
	fx.requireRemoved(w)
}

// Each worker step is bounded: the evaluate step and the remove step get 5
// minutes each.
func TestWorktreeCleanup_EachWorkerStepIsBoundedByFiveMinutes(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	var timeouts []time.Duration
	inner := fx.d.runOffLoop
	fx.d.runOffLoop = func(timeout time.Duration, fn func(ctx context.Context)) {
		timeouts = append(timeouts, timeout)
		inner(timeout, fn)
	}

	fx.runPass()

	fx.requireRemoved(w)
	if want := []time.Duration{5 * time.Minute, 5 * time.Minute}; !slices.Equal(timeouts, want) {
		t.Errorf("worker timeouts = %v, want %v (evaluate, then remove)", timeouts, want)
	}
}

// No git, GitHub or tmux work runs on the loop, removals run in a worker, and at
// most one pass is in flight: with the runner deferred, starting a pass (twice)
// only queues the evaluate step.
func TestWorktreeCleanup_GitGithubTmuxAndRemovalsRunOffTheLoopAndOnePassAtATime(t *testing.T) {
	fx := newWTFixture(t)
	runner := &deferredRunner{}
	fx.d.runOffLoop = runner.run
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)

	fx.d.startWorktreeCleanup()
	fx.d.startWorktreeCleanup() // the next tick, while the first pass is in flight

	if len(runner.fns) != 1 {
		t.Fatalf("%d worker steps queued after two starts, want exactly 1 (one pass in flight)", len(runner.fns))
	}
	if calls := fx.reader.recorded(); len(calls) != 0 {
		t.Errorf("reader called on the loop: %+v", calls)
	}
	if n := fx.panes.calls.Load(); n != 0 {
		t.Errorf("tmux read %d times on the loop, want 0", n)
	}
	if _, err := os.Stat(fx.d.worktreeRegistryPath); !os.IsNotExist(err) {
		t.Errorf("registry written on the loop (stat err %v)", err)
	}
	if !fx.d.worktreeInFlight {
		t.Error("worktreeInFlight = false while the evaluate step is queued")
	}

	runner.drain() // the evaluate worker runs
	var res worktreeEvalResult
	select {
	case res = <-fx.d.worktreeEvalResults:
	default:
		t.Fatal("the evaluate worker delivered no result")
	}
	if n := fx.reader.readsFor(r.Repo); n != 1 {
		t.Errorf("reader called %d times by the evaluate worker, want 1", n)
	}
	fx.requireKept(w) // evaluation removes nothing

	fx.d.applyWorktreeGuards(res)
	if len(runner.fns) != 1 {
		t.Fatalf("%d worker steps queued after the guard re-check, want the remove step", len(runner.fns))
	}
	fx.requireKept(w) // the remove step has not run: removal is not done on the loop

	runner.drain() // the remove worker runs
	fx.requireRemoved(w)
	select {
	case <-fx.d.worktreeRemoveDone:
		fx.d.finishWorktreeCleanup()
	default:
		t.Fatal("the remove worker did not report done")
	}

	// The next tick starts a new pass.
	fx.d.startWorktreeCleanup()
	if len(runner.fns) != 1 {
		t.Errorf("%d worker steps queued by the tick after a finished pass, want a new evaluate step", len(runner.fns))
	}
}

// A daemon without the reader (newDaemon's default) does nothing: no tmux read, no
// registry, no pass in flight. With the reader wired the same fixture does run.
func TestWorktreeCleanup_DoesNothingWithoutAReader(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	fx.d.worktreeReader = nil

	fx.d.startWorktreeCleanup()

	if fx.d.worktreeInFlight || fx.panes.calls.Load() != 0 {
		t.Errorf("in flight = %v, tmux reads = %d; want an inert pass", fx.d.worktreeInFlight, fx.panes.calls.Load())
	}
	if _, err := os.Stat(fx.d.worktreeRegistryPath); !os.IsNotExist(err) {
		t.Errorf("registry written by an inert pass (stat err %v)", err)
	}
	fx.requireKept(w)

	fx.d.worktreeReader = fx.reader
	fx.runPass()
	fx.requireRemoved(w)
}

// A panic in the evaluate step is recovered into a zero result that removes
// nothing, is logged through logText (no forged second line, no URL), and still
// reaches finishWorktreeCleanup, so the next pass runs and removes the worktree.
func TestWorktreeCleanup_PanickingEvaluationIsLoggedRemovesNothingAndLetsTheNextPassRun(t *testing.T) {
	fx := newWTFixture(t)
	r := fx.addRepo("alpha", "")
	w := fx.mergedWorktree(r, 782)
	fx.registerViaDispatch(r)
	fx.d.worktreeListPanes = func() ([]tmux.LivePane, error) {
		panic("boom\nforged: line https://user:secret@example.com/x")
	}
	logs := captureLog(t)

	res := fx.evaluate()

	if len(res.removable) != 0 {
		t.Errorf("a panicking evaluation returned %d removable worktrees, want a zero result", len(res.removable))
	}
	if !fx.d.worktreeInFlight {
		t.Fatal("the pass is not in flight before the loop applies its result")
	}
	fx.finish(res) // reaches finishWorktreeCleanup: fails if the flag stays set
	fx.requireKept(w)
	const want = "worktree-cleanup: evaluation failed: panic: boom forged: line <url>"
	if !hasLine(logs.String(), want) {
		t.Errorf("log has no sanitized %q line; log:\n%s", want, logs)
	}
	if strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), "\nforged") {
		t.Errorf("the panic text reached the log unsanitized:\n%s", logs)
	}

	fx.d.worktreeListPanes = fx.panes.list
	fx.runPass()
	fx.requireRemoved(w)
}

// ---------------------------------------------------------------------------
// The loop
// ---------------------------------------------------------------------------

// The pass runs on its own interval only: a positive interval fires it (the
// control row), while a zero or negative interval, or a 1h interval under a 10ms
// sweep tick, never does -- no tmux read, no GitHub read, nothing removed. The
// loop runs until it has really completed many sweep ticks (bounded by a
// deadline, not a fixed sleep), which proves the negative rows ran.
func TestLoop_WorktreeCleanupRunsOnlyOnItsOwnPositiveInterval(t *testing.T) {
	const wantSweeps = 20
	for _, tc := range []struct {
		name     string
		interval time.Duration
		wantRun  bool
	}{
		{"a 20ms interval fires the pass", 20 * time.Millisecond, true},
		{"zero interval disables the pass", 0, false},
		{"negative interval disables the pass", -time.Second, false},
		{"sweep ticks alone do not run a 1h-interval pass", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.WorktreeCleanupInterval = tc.interval
			cfg.WindowCleanupInterval = 0
			mc := &tmuxtest.MockClient{}
			counter := &listCounter{MockClient: mc}
			d := newDaemon(cfg, tmuxfe.New(cfg, counter), make(chan ipc.HookEvent, 16), &mockReaper{})
			fx := newWTFixtureFor(t, d, mc)
			r := fx.addRepo("alpha", "")
			w := fx.mergedWorktree(r, 782)
			fx.registerViaDispatch(r)
			// A tracked window makes every sweep tick list the panes, which is what
			// the sweep counter below observes.
			fx.tracker.addWindow(999, "")
			listsBefore := counter.lists.Load()

			// Count the off-loop workers in flight: the loop's context bounds every worker,
			// so stopping the loop cancels a step that is still running.
			var workers atomic.Int32
			startWorker := d.runOffLoop
			d.runOffLoop = func(timeout time.Duration, fn func(ctx context.Context)) {
				workers.Add(1)
				startWorker(timeout, func(ctx context.Context) {
					defer workers.Add(-1)
					fn(ctx)
				})
			}

			until := func() bool { return counter.lists.Load()-listsBefore >= wantSweeps }
			if tc.wantRun {
				// Done only once the remove step has finished, not when the directory
				// disappears: the step is still deleting the admin dir and the branch
				// then, and cancelling the loop would cancel it half way. A worker
				// counted before the loop runs it makes the check race-free.
				until = func() bool { return !w.exists() && workers.Load() == 0 }
			}
			runLoop(t, d, until, 10*time.Second)

			if tc.wantRun {
				// A pass started between the removal and the loop's stop is cancelled with
				// it; let it return before asserting and before the test's TempDir is
				// cleaned up under it.
				for deadline := time.Now().Add(5 * time.Second); workers.Load() != 0; {
					if time.Now().After(deadline) {
						t.Fatal("a worker step was still running after the loop stopped")
					}
					time.Sleep(5 * time.Millisecond)
				}
				fx.requireRemoved(w)
				return
			}
			if sweeps := counter.lists.Load() - listsBefore; sweeps < wantSweeps {
				t.Fatalf("only %d sweep ticks ran, want the loop to have run %d 10ms sweeps", sweeps, wantSweeps)
			}
			fx.requireKept(w)
			if calls := fx.reader.recorded(); len(calls) != 0 {
				t.Errorf("reader calls = %+v, want none", calls)
			}
			if n := fx.panes.calls.Load(); n != 0 {
				t.Errorf("tmux read %d times, want none", n)
			}
		})
	}
}

// At most one pass is in flight: with the production goroutine runner and a reader
// that blocks, further ticks make no second read and remove nothing. Releasing the
// reader lets the first pass complete (the worktree goes) and later ticks start new
// passes, proving the in-flight flag was cleared by the worker's result.
func TestLoop_WorktreeCleanupBlockedWorkerStartsNoSecondPassAndTheFirstLaterCompletes(t *testing.T) {
	const wait = 5 * time.Second
	cfg := testConfig()
	cfg.WorktreeCleanupInterval = 10 * time.Millisecond
	cfg.WindowCleanupInterval = 0
	mc := &tmuxtest.MockClient{}
	d := newDaemon(cfg, tmuxfe.New(cfg, mc), make(chan ipc.HookEvent, 16), &mockReaper{})
	fx := newWTFixtureFor(t, d, mc)
	r := fx.addRepo("alpha", "")
	merged := fx.mergedWorktree(r, 782)
	open := fx.openWorktree(r, 790) // keeps later passes reading ticket state
	fx.registerViaDispatch(r)
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	fx.reader.beforeRead = func(ctx context.Context) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.loop(ctx, make(chan ipc.AttentionUpdate))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.Now().Add(wait)
	for len(fx.reader.recorded()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first pass never read the ticket state")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // ~20 more ticks while the read is blocked
	if calls := fx.reader.recorded(); len(calls) != 1 {
		t.Fatalf("reader calls while the first read is blocked = %+v, want exactly 1 (one pass in flight)", calls)
	}
	fx.requireKept(merged, open)

	release()
	deadline = time.Now().Add(wait)
	for merged.exists() || len(fx.reader.recorded()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("after release: merged worktree still on disk = %v, reader calls = %d; want it removed and a second pass started",
				merged.exists(), len(fx.reader.recorded()))
		}
		time.Sleep(5 * time.Millisecond)
	}
	fx.requireKept(open)
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

// newDaemon leaves the pass inert -- no reader, so newDaemon-based tests never
// shell out to gh, git or tmux -- but owns the result channels, each with room for
// the worker's report so it can finish without the loop receiving.
func TestNewDaemon_LeavesTheWorktreeCleanupInertButOwnsItsResultChannels(t *testing.T) {
	d := newTestDaemon(&tmuxtest.MockClient{})

	if d.worktreeReader != nil {
		t.Errorf("worktreeReader = %T, want nil so tests never shell out to gh", d.worktreeReader)
	}
	if d.worktreeEvalResults == nil || cap(d.worktreeEvalResults) != 1 {
		t.Errorf("worktreeEvalResults = %v (cap %d), want a channel of capacity 1", d.worktreeEvalResults, cap(d.worktreeEvalResults))
	}
	if d.worktreeRemoveDone == nil || cap(d.worktreeRemoveDone) != 1 {
		t.Errorf("worktreeRemoveDone = %v (cap %d), want a channel of capacity 1", d.worktreeRemoveDone, cap(d.worktreeRemoveDone))
	}
}

// Run's installHostSeams must install the real GitHub reader, a fresh resolver per
// pass, the real tmux pane lister, the env-based sandbox gate and the default
// registry and user-config paths, or the production pass would silently do nothing
// (or read the wrong files).
func TestInstallHostSeams_InstallsTheRealWorktreeCleanupSeams(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d := newTestDaemon(&tmuxtest.MockClient{})

	d.installHostSeams(func(agent, workflow string) bool { return true })

	reader, ok := d.worktreeReader.(*ticketstate.Reader)
	if !ok || reader == nil {
		t.Fatalf("worktreeReader = %T, want a non-nil *ticketstate.Reader", d.worktreeReader)
	}
	if d.newWorktreeResolver == nil {
		t.Fatal("newWorktreeResolver = nil, want the real resolver factory installed")
	}
	first, ok := d.newWorktreeResolver().(*ticketstate.Resolver)
	if !ok || first == nil {
		t.Fatalf("newWorktreeResolver() = %T, want a non-nil *ticketstate.Resolver", d.newWorktreeResolver())
	}
	if second := d.newWorktreeResolver(); second == repoResolver(first) {
		t.Error("newWorktreeResolver returned the same Resolver twice, want a fresh one per pass (a long-lived one can cache a stale origin)")
	}
	if d.worktreeListPanes == nil || reflect.ValueOf(d.worktreeListPanes).Pointer() != reflect.ValueOf(tmux.ListLivePanes).Pointer() {
		t.Error("worktreeListPanes is not tmux.ListLivePanes")
	}
	if d.worktreeInSandbox == nil {
		t.Fatal("worktreeInSandbox = nil, want the CENCI_SANDBOX gate installed")
	}
	t.Setenv("CENCI_SANDBOX", "1")
	if !d.worktreeInSandbox() {
		t.Error("worktreeInSandbox() = false with CENCI_SANDBOX=1, want true")
	}
	t.Setenv("CENCI_SANDBOX", "")
	if d.worktreeInSandbox() {
		t.Error("worktreeInSandbox() = true with CENCI_SANDBOX unset, want false")
	}
	if want := worktreeclean.DefaultRegistryPath(); want == "" || d.worktreeRegistryPath != want {
		t.Errorf("worktreeRegistryPath = %q, want the default %q", d.worktreeRegistryPath, want)
	}
	if want := worktreeclean.DefaultUserConfigPath(); want == "" || d.worktreeUserConfigPath != want {
		t.Errorf("worktreeUserConfigPath = %q, want the default %q", d.worktreeUserConfigPath, want)
	}
}

// ---------------------------------------------------------------------------
// Owned Herdr runs (#1909)
// ---------------------------------------------------------------------------

// ownedWT is the worktree pass over the owned world's real record store: a
// registered repo whose finished worktrees are removed unless a run holds them.
type ownedWT struct {
	*wtFixture
	w    *ownedWorld
	repo *wtRepo
}

func newOwnedWT(t *testing.T) ownedWT {
	t.Helper()
	w := newOwnedWorld(t)
	fx := newWTFixtureFor(t, w.d, &tmuxtest.MockClient{})
	r := fx.addRepo("alpha", "")
	fx.registerViaDispatch(r)
	return ownedWT{wtFixture: fx, w: w, repo: r}
}

// exitedRun is ticket n's run proven exited: its terminal and every process of
// its launch are gone. It holds nothing, so its worktree is the control.
func (w *ownedWorld) exitedRun(n int) {
	w.t.Helper()
	l := w.launch(n, refinerun.WorkflowRefine)
	w.mu.Lock()
	delete(w.core, l.address)
	w.dead[l.launchID] = true
	w.mu.Unlock()
	delete(w.view.Terminals, l.address)
}

// storeVerdict is what the store says about the run on number n.
func (w *ownedWorld) storeVerdict(n int) refinerun.Verdict {
	w.t.Helper()
	runs, err := w.store.Owned(w.t.Context())
	if err != nil {
		w.t.Fatalf("Owned: %v", err)
	}
	for _, run := range runs {
		if run.Issue == n {
			return run.Verdict
		}
	}
	w.t.Fatalf("the store owns no run on %d", n)
	return refinerun.VerdictUnknown
}

// binding is how the daemon's view binds l's run now.
func (w *ownedWorld) binding(l ownedLaunch) herdr.Binding {
	w.t.Helper()
	e := w.entry(l)
	return herdr.Bind(w.d.owned.view, e.run.Address, e.run.Identity(), e.epoch)
}

func (w *ownedWorld) wantNoOwnedRow() {
	w.t.Helper()
	if rows := w.ownedRows(); len(rows) != 0 {
		w.t.Fatalf("owned rows = %+v, want none", rows)
	}
}

// P12: only a proven exit frees a worktree. Run 43 is exited, so its worktree
// goes in the same pass.
func TestWorktreeCleanup_OwnedRunNotProvenExitedKeepsItsWorktree(t *testing.T) {
	finishedTurn := func(w *ownedWorld, l ownedLaunch) {
		w.observe()
		w.report(l.address, program("done"))
		w.want("finished turn", "turn complete", "done", oneDone)
	}
	for _, tt := range []struct {
		name string
		// arrange brings run 42 into the named state and asserts it is in it.
		arrange func(*ownedWorld, ownedLaunch)
		verdict refinerun.Verdict
	}{
		{"live, before the daemon observed it", func(w *ownedWorld, _ ownedLaunch) { w.wantNoOwnedRow() }, refinerun.VerdictVerified},
		{"live", func(w *ownedWorld, _ ownedLaunch) {
			w.observe()
			w.want("live", "working", "running", oneRunning)
		}, refinerun.VerdictVerified},
		{"unknown", func(w *ownedWorld, l ownedLaunch) {
			w.unreachable = l.address
			w.observe()
			w.wantNoOwnedRow()
		}, refinerun.VerdictUnknown},
		{"reverify", func(w *ownedWorld, l ownedLaunch) {
			w.observe()
			w.view.Stale = true
			w.d.applyHerdr(w.snapshotOf())
			w.view.Stale = false
			w.view.Epoch++
			w.d.applyHerdr(w.snapshotOf()) // Its verification is not applied.
			if v := w.binding(l).Verdict; v != herdr.Reverify {
				w.t.Fatalf("binding = %v, want reverify", v)
			}
			w.wantNoOwnedRow()
		}, refinerun.VerdictVerified},
		{"degraded", func(w *ownedWorld, l ownedLaunch) {
			w.observe()
			w.view.Stale = true
			w.d.applyHerdr(w.snapshotOf())
			if v := w.binding(l).Verdict; v != herdr.Degraded {
				w.t.Fatalf("binding = %v, want degraded", v)
			}
			w.wantNoOwnedRow()
		}, refinerun.VerdictVerified},
		{"lost to Core", func(w *ownedWorld, l ownedLaunch) {
			term := w.core[l.address]
			term.State = "lost"
			w.core[l.address] = term
			w.report(l.address, func(t *herdr.ObservedTerminal) { t.State, t.PID, t.Status = "lost", 0, nil })
			if lc := w.binding(l).Lifecycle; lc != herdr.LifecycleLost {
				w.t.Fatalf("lifecycle = %v, want lost", lc)
			}
			w.wantNoOwnedRow()
		}, refinerun.VerdictUnknown},
		{"idle kept shell with a surviving launch process", func(w *ownedWorld, l ownedLaunch) {
			w.observe()
			term := w.core[l.address]
			term.Pid++
			w.core[l.address] = term
			w.report(l.address, func(t *herdr.ObservedTerminal) { t.PID++ })
			if !w.entry(l).keptShell || w.dead[l.launchID] {
				w.t.Fatal("want a kept shell whose launch process survives")
			}
			w.wantNoOwnedRow()
		}, refinerun.VerdictUnknown},
		{"finished turn with a live process", finishedTurn, refinerun.VerdictVerified},
		// Completion is not an exit: it never relaxes the guard.
		{"completed workflow with a live process", func(w *ownedWorld, l ownedLaunch) {
			finishedTurn(w, l)
			w.entry(l).run.WorkflowComplete = true
			w.want("completed", "workflow complete", "done", oneDone)
		}, refinerun.VerdictVerified},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			held, control := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
			fx.w.exitedRun(43)
			l := fx.w.launch(42, refinerun.WorkflowRefine)
			tt.arrange(fx.w, l)
			if got, exited := fx.w.storeVerdict(42), fx.w.storeVerdict(43); got != tt.verdict || exited != refinerun.VerdictExited {
				t.Fatalf("store verdicts = %v for 42 and %v for 43, want %v and exited", got, exited, tt.verdict)
			}

			fx.runPass()

			fx.requireKept(held)
			fx.requireRemoved(control)
		})
	}
}

// The strict read right before each removal is the authority: a run, or a record
// that cannot be read, that appears after the evaluation still keeps.
func TestWorktreeCleanup_OwnedRunAppearingAfterEvaluationKeepsTheWorktree(t *testing.T) {
	for _, tt := range []struct {
		name        string
		appear      func(*testing.T, ownedWT)
		keepControl bool
	}{
		{"a run of the ticket", func(_ *testing.T, fx ownedWT) { fx.w.launch(42, refinerun.WorkflowRefine) }, false},
		{"an unreadable record", func(t *testing.T, fx ownedWT) { writeCorruptRecord(t, fx.w.dir) }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			held, control := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
			res := fx.evaluate()
			if len(res.removable) != 2 {
				t.Fatalf("removable = %d worktrees, want both before the run appears", len(res.removable))
			}
			tt.appear(t, fx)

			fx.finish(res)

			fx.requireKept(held)
			if tt.keepControl {
				fx.requireKept(control)
			} else {
				fx.requireRemoved(control)
			}
		})
	}
}

// writeCorruptRecord puts a record the store cannot read into dir and returns it.
func writeCorruptRecord(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.Repeat("a", 64)+".json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Unknown owned runs keep every worktree, and say why. The control is the next
// pass, once they can be read again.
func TestWorktreeCleanup_UnknownOwnedRunsRemoveNothing(t *testing.T) {
	for _, tt := range []struct {
		name string
		// spoil makes the owned runs unknown and returns the repair.
		spoil func(*testing.T, ownedWT) func()
	}{
		{"a corrupt record", func(t *testing.T, fx ownedWT) func() {
			path := writeCorruptRecord(t, fx.w.dir)
			return func() {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"a failed listing with no rows", func(_ *testing.T, fx ownedWT) func() {
			fx.w.storeErr, fx.w.dropRows = errors.New("lock unavailable"), true
			return func() { fx.w.storeErr, fx.w.dropRows = nil, false }
		}},
		{"a record that changed while it was checked", func(_ *testing.T, fx ownedWT) func() {
			list := fx.d.owned.list
			fx.d.owned.list = func(context.Context, func(refinerun.OwnedRun) bool) ([]refinerun.OwnedRun, error) {
				return []refinerun.OwnedRun{{Verdict: refinerun.VerdictUnknown}}, nil
			}
			return func() { fx.d.owned.list = list }
		}},
		{"no source", func(_ *testing.T, fx ownedWT) func() {
			list := fx.d.owned.list
			fx.d.owned.list = nil
			return func() { fx.d.owned.list = list }
		}},
		{"no legacy source", func(_ *testing.T, fx ownedWT) func() {
			legacy := fx.d.owned.legacy
			fx.d.owned.legacy = nil
			return func() { fx.d.owned.legacy = legacy }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			first, second := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
			repair := tt.spoil(t, fx)
			logs := captureLog(t)

			fx.runPass()

			fx.requireKept(first, second)
			if !hasLine(logs.String(), "worktree-cleanup:", "in-use status unknown") {
				t.Errorf("log does not say the in-use status is unknown:\n%s", logs)
			}
			repair()
			fx.runPass()
			fx.requireRemoved(first, second)
		})
	}
}

// writeLegacyRecord writes a confirmed schema 2 Herdr refine record of ticket n,
// as an older release left it, and returns its launch ID.
func writeLegacyRecord(t *testing.T, dir string, n int) string {
	t.Helper()
	launchID := fmt.Sprintf("%032x", 0xabc000+n)
	repo := strings.ToLower(ownedRepo)
	sum := sha256.Sum256([]byte(repo + "\x00" + strconv.Itoa(n) + "\x00refine"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wtWriteFile(t, filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), fmt.Sprintf(
		`{"schema":2,"repo":%q,"issue":%d,"workflow":"refine","launcherPid":1,"launcherStart":"1","backend":"herdr","socket":"","session":"","windowId":"","paneId":"","address":"t%d","launchId":%q,"container":"claude-cenci-r-1","runtime":"docker","name":"%d-refine","status":"confirmed","reservedAt":"2026-12-01T10:00:00Z","confirmedAt":"2026-12-01T10:05:00Z","generation":"%032x"}`,
		repo, n, n, launchID, n, 0xfee000+n))
	return launchID
}

// A record of an older release holds its worktree until its launch processes are
// proven gone, and is never published as an owned run.
func TestWorktreeCleanup_LegacyHerdrRunHoldsItsWorktreeAndIsNeverPublished(t *testing.T) {
	fx := newOwnedWT(t)
	held, control := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
	writeLegacyRecord(t, fx.w.dir, 42)
	fx.w.dead[writeLegacyRecord(t, fx.w.dir, 43)] = true
	fx.w.observe()
	fx.w.wantNoOwnedRow()
	logs := captureLog(t)

	fx.runPass()

	fx.requireKept(held)
	fx.requireRemoved(control)
	if !hasLine(logs.String(), "worktree-cleanup:", "in use (refine run on #42; see cenci runs ls)") {
		t.Errorf("log does not name the run holding the worktree:\n%s", logs)
	}
}

// The run behind a keep is logged without -verbose, once while it holds.
func TestWorktreeCleanup_RunHoldIsLoggedOnceWithoutVerbose(t *testing.T) {
	fx := newOwnedWT(t)
	held := fx.mergedWorktree(fx.repo, 42)
	fx.w.launch(90, refinerun.WorkflowCIRepair)
	logs := captureLog(t)

	fx.runPass()
	fx.runPass()

	fx.requireKept(held)
	const why = "in use (ci-repair run on PR #90; see cenci runs ls)"
	if got := strings.Count(logs.String(), why); got != 1 {
		t.Errorf("%q logged %d times, want once:\n%s", why, got, logs)
	}
}

// listedExitedRun is ticket n's run that ended with program state, proven exited,
// while Core still lists its finished terminal and the daemon still publishes the
// row (#2103).
func (w *ownedWorld) listedExitedRun(n int, state, window string) {
	w.t.Helper()
	l := w.launch(n, refinerun.WorkflowRefine)
	w.observe()
	w.report(l.address, program(state))
	w.mu.Lock()
	term := w.core[l.address]
	term.State = "finished"
	w.core[l.address] = term
	w.gone[l.pid], w.dead[l.launchID] = true, true
	w.mu.Unlock()
	w.report(l.address, func(t *herdr.ObservedTerminal) { t.State, t.PID, t.Status = "finished", 0, nil })
	rows := w.ownedRows()
	if len(rows) != 1 || rows[0].Status != window {
		w.t.Fatalf("owned rows = %+v, want one %q row", rows, window)
	}
	if v := w.storeVerdict(n); v != refinerun.VerdictExited {
		w.t.Fatalf("store verdict = %v, want exited", v)
	}
}

// P147: the listed row of a proven exit no longer holds the worktree.
func TestWorktreeCleanup_OwnedListedExitedRunIsRemoved(t *testing.T) {
	for _, tt := range []struct{ name, program, window string }{
		{"a finished turn", "done", "done"},
		{"a failed run", "failed", "failed"},
		{"an interrupted run", "working", "stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			w := fx.mergedWorktree(fx.repo, 42)
			fx.w.listedExitedRun(42, tt.program, tt.window)

			fx.runPass()

			fx.requireRemoved(w)
			if len(fx.w.ownedRows()) != 1 {
				t.Errorf("owned rows = %+v, want the ended run still published", fx.w.ownedRows())
			}
		})
	}
}

// P151: a proven exit releases only the run's hold. Every other guard still keeps.
func TestWorktreeCleanup_OwnedListedExitedRunStillKeepsUnsafeWorktrees(t *testing.T) {
	for _, tt := range []struct {
		name string
		hold func(*testing.T, ownedWT, *wtTree)
	}{
		{"locked", func(_ *testing.T, fx ownedWT, w *wtTree) {
			wtGit(fx.t, fx.repo.Root, "worktree", "lock", w.Path)
		}},
		{"dirty", func(t *testing.T, _ ownedWT, w *wtTree) {
			wtWriteFile(t, filepath.Join(w.Path, "tracked.txt"), "changed\n")
			w.age(2 * time.Hour)
		}},
		{"unpublished", func(_ *testing.T, _ ownedWT, w *wtTree) {
			w.commit("new.txt", "not pushed\n")
			w.age(2 * time.Hour)
		}},
		{"under a babysit supervisor", func(t *testing.T, fx ownedWT, _ *wtTree) {
			wtWriteFile(t, filepath.Join(fx.stateDir, "cenci", "babysit", "abc123-790.json"), fmt.Sprintf(
				`{"schemaVersion":2,"pr":"790","repo":"acme/alpha","agent":"claude","closingIssues":[42],"ciStatus":"pending","status":"arming","pid":0,"updatedAt":%q}`,
				time.Now().UTC().Format(time.RFC3339Nano)))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			held, control := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
			fx.w.listedExitedRun(42, "done", "done")
			tt.hold(t, fx, held)
			logs := captureLog(t)

			fx.runPass()

			fx.requireKept(held)
			fx.requireRemoved(control)
			if strings.Contains(logs.String(), "in use (") {
				t.Errorf("the ended run is named as a hold:\n%s", logs)
			}
		})
	}
}

// P150: a newer run of the ticket keeps the worktree the evaluation released,
// whether the daemon has published its row or only the store knows it yet.
func TestWorktreeCleanup_OwnedNewerRunAfterEvaluationKeepsAndIsNamed(t *testing.T) {
	const why = "in use (implement run on #42; see cenci runs ls)"
	for _, tt := range []struct {
		name    string
		publish bool
	}{
		{"published by the daemon", true},
		{"only in the store", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			held := fx.mergedWorktree(fx.repo, 42)
			fx.w.listedExitedRun(42, "done", "done")
			res := fx.evaluate()
			if len(res.removable) != 1 {
				t.Fatalf("removable = %d worktrees, want the ended run's before the newer run appears", len(res.removable))
			}
			_, confirm := fx.w.reserveAt(42, refinerun.WorkflowImplement, "t77", 5077, 0xe2e2e2e2e2e2)
			confirm()
			if tt.publish {
				fx.w.observe()
				if rows := fx.w.ownedRows(); len(rows) != 2 {
					t.Fatalf("owned rows = %+v, want both runs published", rows)
				}
			}
			logs := captureLog(t)

			fx.finish(res)

			fx.requireKept(held)
			want := 0
			if tt.publish {
				want = 1 // Without a row the next pass names it.
			}
			if got := strings.Count(logs.String(), why); got != want {
				t.Fatalf("%q logged %d times in the first pass, want %d:\n%s", why, got, want, logs)
			}
			fx.runPass()
			fx.requireKept(held)
			if got := strings.Count(logs.String(), why); got != 1 {
				t.Errorf("%q logged %d times, want once:\n%s", why, got, logs)
			}
		})
	}
}

// P148: an unchanged hold is logged once, also across a pass that could not tell,
// and a new holder is logged again.
func TestWorktreeCleanup_RunHoldIsLoggedAgainOnlyWhenTheHolderChanges(t *testing.T) {
	const first, second = "in use (refine run on #42; see cenci runs ls)", "in use (implement run on #42; see cenci runs ls)"
	fx := newOwnedWT(t)
	held := fx.mergedWorktree(fx.repo, 42)
	refine := fx.w.launch(42, refinerun.WorkflowRefine)
	logs := captureLog(t)
	count := func(step string, wantFirst, wantSecond int) {
		t.Helper()
		if a, b := strings.Count(logs.String(), first), strings.Count(logs.String(), second); a != wantFirst || b != wantSecond {
			t.Fatalf("%s: refine logged %d times and implement %d, want %d and %d:\n%s", step, a, b, wantFirst, wantSecond, logs)
		}
	}

	fx.runPass()
	fx.runPass()
	count("unchanged", 1, 0)

	record := writeCorruptRecord(t, fx.w.dir)
	fx.runPass()
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	fx.runPass()
	count("after an unknown pass", 1, 0)

	fx.w.mu.Lock()
	delete(fx.w.core, refine.address)
	fx.w.dead[refine.launchID] = true
	fx.w.mu.Unlock()
	_, confirm := fx.w.reserveAt(42, refinerun.WorkflowImplement, "t77", 5077, 0xe2e2e2e2e2e2)
	confirm()
	fx.runPass()
	fx.runPass()

	fx.requireKept(held)
	count("a new holder", 1, 1)
}

// A run on a pull request keeps the tickets that pull request may close, and
// every ticket while no babysit state says which.
func TestWorktreeCleanup_PullRequestRunKeepsTheTicketsItsPullRequestMayClose(t *testing.T) {
	for _, tt := range []struct {
		name  string
		state bool // a babysit state says PR 90 closes issue 42 only
	}{
		{"the state names the issue", true},
		{"no state", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newOwnedWT(t)
			closed, other := fx.mergedWorktree(fx.repo, 42), fx.mergedWorktree(fx.repo, 43)
			scratch := fx.repo.addWorktree("scratch", "scratch-branch")
			scratch.age(30 * 24 * time.Hour)
			fx.w.launch(90, refinerun.WorkflowCIRepair)
			if v := fx.w.storeVerdict(90); v != refinerun.VerdictVerified {
				t.Fatalf("store verdict = %v, want verified", v)
			}
			if tt.state {
				wtWriteFile(t, filepath.Join(fx.stateDir, "cenci", "babysit", "abc123-90.json"), fmt.Sprintf(
					`{"schemaVersion":2,"pr":"90","repo":"acme/widget","agent":"claude","closingIssues":[42],"ciStatus":"green","status":"arming","pid":0,"updatedAt":%q}`,
					time.Now().UTC().Format(time.RFC3339Nano)))
			}

			fx.runPass()

			fx.requireKept(closed)
			fx.requireRemoved(scratch) // A ticketless worktree is never matched.
			if tt.state {
				fx.requireRemoved(other)
			} else {
				fx.requireKept(other)
			}
		})
	}
}
