package pipeline

// Integration tests for worktree create + cleanup (ticket #559), against
// REAL temp git repos and actual `git worktree add`/`remove` (no fakes --
// the plan calls for exercising the real git plumbing). Package-boundary
// ("white box") tests, matching store_test.go's own convention.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initGitRepoWithCommit mirrors store_test.go's initGitRepo, plus an
// initial commit -- `git worktree add -b <branch>` needs a HEAD to branch
// from for the "already exists" collision scenarios below to be meaningful
// (an empty repo has no branches to collide with).
func initGitRepoWithCommit(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-q", "-m", "init")
}

func branchExists(t *testing.T, repoRoot, branch string) bool {
	t.Helper()
	out, err := exec.Command("git", "-C", repoRoot, "branch", "--list", branch).Output()
	if err != nil {
		t.Fatalf("git branch --list %s: %v", branch, err)
	}
	return strings.TrimSpace(string(out)) != ""
}

// -- success path: dir + branch created, state updated ---------------------

func TestCreateWorktree_Success_CreatesDirAndBranchAndUpdatesState(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir}

	got, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}

	wantDir := filepath.Join(repoRoot, ".worktrees", "42-add-thing")
	if info, statErr := os.Stat(wantDir); statErr != nil || !info.IsDir() {
		t.Errorf("expected worktree dir at %s, stat err = %v", wantDir, statErr)
	}
	wantBranch := "feature/42-add-thing"
	if !branchExists(t, repoRoot, wantBranch) {
		t.Errorf("expected branch %q to exist after CreateWorktree", wantBranch)
	}
	if got.WorktreePath != wantDir {
		t.Errorf("returned State.WorktreePath = %q, want %q", got.WorktreePath, wantDir)
	}
	if got.Branch != wantBranch {
		t.Errorf("returned State.Branch = %q, want %q", got.Branch, wantBranch)
	}

	// Reload from disk to confirm the artifacts actually persisted, not
	// just present on the in-memory return value.
	reloaded, err := GetArtifacts(ArtifactOpts{ID: "42", StateDir: stateDir})
	if err != nil {
		t.Fatalf("GetArtifacts after CreateWorktree: %v", err)
	}
	if reloaded.WorktreePath != wantDir {
		t.Errorf("persisted State.WorktreePath = %q, want %q", reloaded.WorktreePath, wantDir)
	}
	if reloaded.Branch != wantBranch {
		t.Errorf("persisted State.Branch = %q, want %q", reloaded.Branch, wantBranch)
	}
}

// -- already-exists path: ErrWorktreeExists via errors.Is ------------------

func TestCreateWorktree_AlreadyExists_ReturnsErrWorktreeExists(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()}

	if _, _, err := CreateWorktree(o); err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}

	// A fresh state dir records nothing for the ticket, so the existing
	// worktree is not the one this state created: it must be refused (#1293:
	// only a worktree the state itself records is ever reused).
	o.StateDir = t.TempDir()
	_, _, err := CreateWorktree(o)
	if err == nil {
		t.Fatal("second CreateWorktree for the same id+slug with no recorded state: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeExists) {
		t.Errorf("second CreateWorktree error = %v, want errors.Is(_, ErrWorktreeExists)", err)
	}
}

// -- cleanup removes both tree and branch -----------------------------------

func TestCleanupWorktree_RemovesTreeAndBranch(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir}

	if _, _, err := CreateWorktree(o); err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}

	if err := CleanupWorktree(o); err != nil {
		t.Fatalf("CleanupWorktree: %v", err)
	}

	wantDir := filepath.Join(repoRoot, ".worktrees", "42-add-thing")
	if _, statErr := os.Stat(wantDir); !os.IsNotExist(statErr) {
		t.Errorf("expected worktree dir removed at %s, stat err = %v", wantDir, statErr)
	}
	if branchExists(t, repoRoot, "feature/42-add-thing") {
		t.Error("expected branch feature/42-add-thing removed after CleanupWorktree, but it still exists")
	}
}

// -- cleanup no-ops cleanly when the branch was never created --------------

func TestCleanupWorktree_BranchNeverCreated_NoOp(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "never-created", RepoRoot: repoRoot, StateDir: stateDir}

	// Deliberately never call CreateWorktree: the dir/branch never existed,
	// simulating a rollback triggered before the branch was created.
	if err := CleanupWorktree(o); err != nil {
		t.Fatalf("CleanupWorktree on a never-created worktree/branch: want a successful no-op, got: %v", err)
	}
}

// -- slug validation: path traversal rejected before any git command -------

// recordingCommand installs a fake `command` seam that records every
// invocation and returns success, so a test can assert exactly which (if
// any) git subcommands ran.
func recordingCommand(t *testing.T) *[]ghCall {
	t.Helper()
	var calls []ghCall
	original := command
	command = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, ghCall{name: name, args: args})
		return nil, nil
	}
	t.Cleanup(func() { command = original })
	return &calls
}

func TestCreateWorktree_SlugPathTraversal_RejectedBeforeAnyGitCommand(t *testing.T) {
	calls := recordingCommand(t)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "../99-foo", RepoRoot: t.TempDir(), StateDir: stateDir}

	_, _, err := CreateWorktree(o)
	if err == nil {
		t.Fatal("CreateWorktree with a path-traversal slug: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid worktree slug") {
		t.Errorf("error = %q, want it to name the invalid-slug validation failure", err.Error())
	}
	if len(*calls) != 0 {
		t.Errorf("git/gh calls = %v, want none (the slug gate must fail before any git command runs)", *calls)
	}
}

func TestCleanupWorktree_SlugPathTraversal_RejectedBeforeAnyGitCommand(t *testing.T) {
	calls := recordingCommand(t)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "../99-foo", RepoRoot: t.TempDir(), StateDir: stateDir}

	err := CleanupWorktree(o)
	if err == nil {
		t.Fatal("CleanupWorktree with a path-traversal slug: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid worktree slug") {
		t.Errorf("error = %q, want it to name the invalid-slug validation failure", err.Error())
	}
	if len(*calls) != 0 {
		t.Errorf("git worktree-remove/branch-delete calls = %v, want none (the slug gate must fail before any git command runs)", *calls)
	}
}

// -- sentinel identity (#412: a direct unit test at the package boundary) --

func TestErrWorktreeExists_IsDistinctAndDetectableViaErrorsIs(t *testing.T) {
	if ErrWorktreeExists == nil {
		t.Fatal("ErrWorktreeExists must not be nil")
	}
	if !errors.Is(ErrWorktreeExists, ErrWorktreeExists) {
		t.Error("ErrWorktreeExists must satisfy errors.Is against itself")
	}
	if errors.Is(ErrWorktreeExists, ErrLockContention) {
		t.Error("ErrWorktreeExists must be distinct from the unrelated ErrLockContention sentinel")
	}
}

// =====================================================================
// AttachWorktree (ticket #688, closing #718 item 2): `cenci pipeline
// worktree <id> --attach PATH` reuse mode. Real `git worktree add` fixtures
// throughout, matching this file's own no-fakes convention (see file header)
// -- the porcelain membership check is exercised against real `git worktree
// list --porcelain` output, never a scripted/faked one.
//
// RED: AttachWorktree, WorktreeOpts.AttachPath, ErrWorktreeNotFound, and
// ErrWorktreeNotAttachable do not exist yet -- every test below is a compile
// error today (undefined symbols / unknown struct field), which is the
// expected RED signal for a not-yet-created verb (mirrors this ticket's
// adopt_test.go, whose cases instead fail as assertions since Run already
// exists to compile against).
// =====================================================================

// gitWorktreeAdd creates a worktree at dir on a NEW branch (deliberately not
// matching the feature/<id>-<slug> naming CreateWorktree uses -- Item 2's
// "non-standard branch" case is the whole point of --attach), via real `git
// worktree add`.
func gitWorktreeAdd(t *testing.T, repoRoot, dir, branch string) {
	t.Helper()
	cmd := exec.Command("git", "-C", repoRoot, "worktree", "add", "-q", dir, "-b", branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add %s -b %s: %v\n%s", dir, branch, err, out)
	}
}

// gitWorktreeAddDetached creates a worktree at dir checked out at sha with NO
// branch (detached HEAD) -- Item 2's detached-HEAD safety-gate case.
func gitWorktreeAddDetached(t *testing.T, repoRoot, dir, sha string) {
	t.Helper()
	cmd := exec.Command("git", "-C", repoRoot, "worktree", "add", "-q", "--detach", dir, sha)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add --detach %s %s: %v\n%s", dir, sha, err, out)
	}
}

// -- case 14: attach a real non-standard worktree on a non-feature/ branch --

func TestAttachWorktree_NonStandardBranch_ReturnsAndPersistsBranchAndPath(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	worktreeDir := filepath.Join(t.TempDir(), "external-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "custom-work")

	got, warnings, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	if err != nil {
		t.Fatalf("AttachWorktree: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none for a first-time attach", warnings)
	}
	wantPath, evalErr := filepath.EvalSymlinks(worktreeDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(worktreeDir): %v", evalErr)
	}
	if got.WorktreePath != wantPath {
		t.Errorf("State.WorktreePath = %q, want %q", got.WorktreePath, wantPath)
	}
	if got.Branch != "custom-work" {
		t.Errorf("State.Branch = %q, want %q (derived from git, a non-feature/ branch)", got.Branch, "custom-work")
	}

	reloaded, rerr := GetArtifacts(ArtifactOpts{ID: "42", StateDir: stateDir})
	if rerr != nil {
		t.Fatalf("GetArtifacts after AttachWorktree: %v", rerr)
	}
	if reloaded.WorktreePath != wantPath {
		t.Errorf("persisted State.WorktreePath = %q, want %q", reloaded.WorktreePath, wantPath)
	}
	if reloaded.Branch != "custom-work" {
		t.Errorf("persisted State.Branch = %q, want %q", reloaded.Branch, "custom-work")
	}
}

// -- case 15: relative --attach path resolves against the main root --------

func TestAttachWorktree_RelativePath_ResolvesAgainstMainRoot(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	worktreeDir := filepath.Join(repoRoot, "ext", "rel-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "custom-rel")

	got, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: filepath.Join("ext", "rel-worktree")})
	if err != nil {
		t.Fatalf("AttachWorktree (relative path): %v", err)
	}
	wantPath, evalErr := filepath.EvalSymlinks(worktreeDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(worktreeDir): %v", evalErr)
	}
	if got.WorktreePath != wantPath {
		t.Errorf("State.WorktreePath = %q, want %q (relative --attach path resolved against the main checkout root)", got.WorktreePath, wantPath)
	}
}

// -- case 16: plain directory inside the repo -> ErrWorktreeNotFound -------

func TestAttachWorktree_PlainDirectory_ReturnsErrWorktreeNotFound(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	plainDir := filepath.Join(repoRoot, "just-a-dir")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatalf("mkdir plain dir: %v", err)
	}

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: plainDir})
	if err == nil {
		t.Fatal("attach a plain (non-worktree) directory: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotFound) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotFound)", err)
	}
	if !strings.Contains(err.Error(), "is not a registered worktree of") {
		t.Errorf("error = %q, want it to name the specific not-registered failure", err.Error())
	}
}

// -- case 17: non-existent path -> ErrWorktreeNotFound, nothing created ----

func TestAttachWorktree_NonExistentPath_ReturnsErrWorktreeNotFoundAndCreatesNothing(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	missing := filepath.Join(repoRoot, "does-not-exist")

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: missing})
	if err == nil {
		t.Fatal("attach a non-existent path: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotFound) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotFound)", err)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Errorf("expected nothing created at %s, stat err = %v", missing, statErr)
	}
}

// -- case 18: main checkout -> ErrWorktreeNotAttachable ---------------------

func TestAttachWorktree_MainCheckout_ReturnsErrWorktreeNotAttachable(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: repoRoot})
	if err == nil {
		t.Fatal("attach the main checkout: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotAttachable) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotAttachable)", err)
	}
	if !strings.Contains(err.Error(), "main checkout") {
		t.Errorf("error = %q, want it to name the main checkout", err.Error())
	}
}

// -- case 19: detached-HEAD worktree -> ErrWorktreeNotAttachable -----------

func TestAttachWorktree_DetachedHead_ReturnsErrWorktreeNotAttachable(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	sha := gitHeadSha(t, repoRoot)
	worktreeDir := filepath.Join(t.TempDir(), "detached-worktree")
	gitWorktreeAddDetached(t, repoRoot, worktreeDir, sha)

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	if err == nil {
		t.Fatal("attach a detached-HEAD worktree: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotAttachable) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotAttachable)", err)
	}
	if !strings.Contains(err.Error(), "detached HEAD") {
		t.Errorf("error = %q, want it to name detached HEAD", err.Error())
	}
}

// -- case 20: a worktree registered in a different repo -> ErrWorktreeNotFound

func TestAttachWorktree_WorktreeOfDifferentRepo_ReturnsErrWorktreeNotFound(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()

	foreignRepo := t.TempDir()
	initGitRepoWithCommit(t, foreignRepo)
	foreignWorktree := filepath.Join(t.TempDir(), "foreign-worktree")
	gitWorktreeAdd(t, foreignRepo, foreignWorktree, "foreign-branch")

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: foreignWorktree})
	if err == nil {
		t.Fatal("attach a worktree registered in a different repo: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotFound) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotFound) (membership check against THIS repo's porcelain list, not a path-shape heuristic)", err)
	}
}

// -- case 21: attaching over a different recorded worktree -> succeeds with
// the replacement warning ----------------------------------------------

func TestAttachWorktree_ReplacesDifferentRecordedWorktree_WithWarning(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()

	firstDir := filepath.Join(t.TempDir(), "first-worktree")
	gitWorktreeAdd(t, repoRoot, firstDir, "first-branch")
	if _, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: firstDir}); err != nil {
		t.Fatalf("first AttachWorktree: %v", err)
	}
	firstResolved, evalErr := filepath.EvalSymlinks(firstDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(firstDir): %v", evalErr)
	}

	secondDir := filepath.Join(t.TempDir(), "second-worktree")
	gitWorktreeAdd(t, repoRoot, secondDir, "second-branch")

	got, warnings, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: secondDir})
	if err != nil {
		t.Fatalf("second AttachWorktree: %v", err)
	}
	secondResolved, evalErr := filepath.EvalSymlinks(secondDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(secondDir): %v", evalErr)
	}
	if got.WorktreePath != secondResolved {
		t.Errorf("State.WorktreePath = %q, want %q", got.WorktreePath, secondResolved)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one replacement warning", warnings)
	}
	if !strings.Contains(warnings[0], firstResolved) || !strings.Contains(warnings[0], secondResolved) {
		t.Errorf("warnings[0] = %q, want it to name both the old (%q) and new (%q) worktree", warnings[0], firstResolved, secondResolved)
	}
}

// -- case 22: attaching the same path twice -> idempotent, no replacement
// warning -------------------------------------------------------------

func TestAttachWorktree_SamePathTwice_IdempotentNoReplacementWarning(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	worktreeDir := filepath.Join(t.TempDir(), "idempotent-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "idempotent-branch")

	if _, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir}); err != nil {
		t.Fatalf("first AttachWorktree: %v", err)
	}
	got, warnings, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	if err != nil {
		t.Fatalf("second (idempotent) AttachWorktree: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none for re-attaching the same path (idempotent success)", warnings)
	}
	wantPath, evalErr := filepath.EvalSymlinks(worktreeDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(worktreeDir): %v", evalErr)
	}
	if got.WorktreePath != wantPath || got.Branch != "idempotent-branch" {
		t.Errorf("State after idempotent re-attach = %+v, want WorktreePath=%q Branch=%q", got, wantPath, "idempotent-branch")
	}
}

// -- security fix-up (review of ticket #688): --repo cannot disguise the
// real main checkout as an attachable target --------------------------------

// TestAttachWorktree_MainCheckoutDisguisedByRepoFlag_StillReturnsErrWorktreeNotAttachable
// covers the security-review finding that the "never attach the main
// checkout" guard was bypassable: resolveMainRoot returns o.RepoRoot
// VERBATIM when the --repo test hook is set, so pointing --repo at a
// DIFFERENT, linked worktree while still targeting the true main checkout
// via --attach must not slip past the guard. `git worktree list
// --porcelain` is repo-wide regardless of which worktree it's invoked
// against, so records[0].Path (the main worktree itself, per git's own
// documented ordering) must still be the identity this comparison trusts.
func TestAttachWorktree_MainCheckoutDisguisedByRepoFlag_StillReturnsErrWorktreeNotAttachable(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()

	disguiseWorktree := filepath.Join(t.TempDir(), "disguise-worktree")
	gitWorktreeAdd(t, repoRoot, disguiseWorktree, "disguise-branch")

	// --repo points at the linked worktree (a DIFFERENT path than the real
	// main checkout), while --attach targets the TRUE main checkout itself.
	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: disguiseWorktree, StateDir: stateDir, AttachPath: repoRoot})
	if err == nil {
		t.Fatal("attach the true main checkout while --repo disguises it via a different linked worktree: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotAttachable) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotAttachable) (the main-checkout guard must not be bypassable via --repo)", err)
	}
	if !strings.Contains(err.Error(), "main checkout") {
		t.Errorf("error = %q, want it to name the main checkout", err.Error())
	}
}

// -- security fix-up (review of ticket #688): unsafe branch names rejected --

// TestAttachWorktree_UnsafeBranchName_ReturnsErrWorktreeNotAttachable covers
// the security-review finding that match.Branch (parsed straight from `git
// worktree list --porcelain` output) was never validated before being
// recorded/returned, even though flow/skills/implement/phases/phase-9-pr.md
// later interpolates it, unquoted, into `git -C <path> push -u origin
// <branch>`. Git permits a semicolon in a real branch name (verified
// against real git while writing this test), so a worktree genuinely
// checked out on such a branch must be rejected here rather than silently
// passed through.
func TestAttachWorktree_UnsafeBranchName_ReturnsErrWorktreeNotAttachable(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	worktreeDir := filepath.Join(t.TempDir(), "unsafe-branch-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "weird;rm-rf")

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	if err == nil {
		t.Fatal("attach a worktree checked out on an unsafe branch name: want an error, got nil")
	}
	if !errors.Is(err, ErrWorktreeNotAttachable) {
		t.Errorf("error = %v, want errors.Is(_, ErrWorktreeNotAttachable)", err)
	}
	if !strings.Contains(err.Error(), "not a safe name") {
		t.Errorf("error = %q, want it to name the unsafe-branch-name rejection", err.Error())
	}
}

// TestValidateBranchName_LeadingDash_Rejected is a direct unit test at the
// package boundary for a branch shape real git itself refuses to let any
// fixture actually check out (`git branch -- -foo` fails with "'-foo' is
// not a valid branch name", verified while writing this test) -- so the
// only way to exercise this specific rejection is to call the validation
// helper directly, per the defensive-validation fallback this finding calls
// for when a real git-legal fixture isn't obtainable for every unsafe case.
func TestValidateBranchName_LeadingDash_Rejected(t *testing.T) {
	if err := validateBranchName("-foo"); err == nil {
		t.Error("validateBranchName(\"-foo\"): want an error for a leading-dash branch name, got nil")
	}
}

// -- silent-failure fix-up (review of ticket #688): a corrupted prior state
// file surfaces an advisory warning instead of being silently swallowed ----

// TestAttachWorktree_CorruptedPriorState_SucceedsWithAdvisoryWarning covers
// the silent-failure finding that GetArtifacts' error was discarded before
// deciding whether to emit the "replaced tracked worktree" warning:
// loadState returns (State{Stage: StageNew}, nil) -- no error -- for the
// normal "no state file yet" case, so a non-nil error here means something
// genuinely went wrong (e.g. a corrupted/unreadable state file), which must
// not be silently treated the same as "nothing was there."
//
// GetArtifacts' own doc comment calls it "a point-in-time read" -- unlike
// SetArtifacts, it does not hold the per-ticket lock -- so it can genuinely
// observe a transient state a lock-protected reader moments later would not
// (e.g. a concurrent, legitimate writer repairing/replacing the file in
// between). This test reproduces exactly that window deterministically,
// without any wall-clock timing (matching lock_test.go's own injected-seam
// convention, "asserts on outcome... via the injected clock rather than
// wall-clock timing"): AttachWorktree's GetArtifacts call runs first and
// unconditionally observes the corrupted seed below; only THEN, inside the
// flockFn hook -- which fires when SetArtifacts (moments later, holding the
// lock) makes its own read -- do we repair the file, so SetArtifacts' own
// read succeeds against valid content. This proves the advisory-warning
// branch this fix adds is not just theoretical: it fires, and the overall
// operation still succeeds, exactly as the finding requires.
func TestAttachWorktree_CorruptedPriorState_SucceedsWithAdvisoryWarning(t *testing.T) {
	// An unattended session refuses an unreadable state file (#2056).
	setAttended(t)
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	worktreeDir := filepath.Join(t.TempDir(), "corrupted-state-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "corrupted-state-branch")

	statePath := filepath.Join(stateDir, "42.json")
	if err := os.WriteFile(statePath, []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("seed corrupted state file at %s: %v", statePath, err)
	}

	originalFlockFn := flockFn
	defer func() { flockFn = originalFlockFn }()
	flockFn = func(fd int, how int) error {
		// Runs synchronously inside SetArtifacts' withLock, strictly AFTER
		// AttachWorktree's earlier, unlocked GetArtifacts call above has
		// already run (Go executes both sequentially in the same
		// goroutine) -- so GetArtifacts is guaranteed to have already
		// observed the corrupted seed by the time this repair happens.
		if err := os.WriteFile(statePath, []byte(`{"schemaVersion":2,"id":"42","stage":"new"}`), 0o644); err != nil {
			t.Fatalf("repair state file: %v", err)
		}
		return originalFlockFn(fd, how)
	}

	got, warnings, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	if err != nil {
		t.Fatalf("AttachWorktree with a corrupted prior state file: want success, got: %v", err)
	}
	wantPath, evalErr := filepath.EvalSymlinks(worktreeDir)
	if evalErr != nil {
		t.Fatalf("EvalSymlinks(worktreeDir): %v", evalErr)
	}
	if got.WorktreePath != wantPath {
		t.Errorf("State.WorktreePath = %q, want %q (the new artifacts must still be recorded)", got.WorktreePath, wantPath)
	}

	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one advisory warning", warnings)
	}
	if !strings.Contains(warnings[0], "could not read prior pipeline state") {
		t.Errorf("warnings[0] = %q, want it to name the unreadable prior state, not silently proceed with no warning", warnings[0])
	}
	if strings.Contains(warnings[0], "replaced tracked worktree") {
		t.Errorf("warnings[0] = %q, must not also emit the (untrustworthy) replacement warning off of a corrupted read", warnings[0])
	}
}

// -- case 23: sentinel identity/distinctness --------------------------------

func TestErrWorktreeNotFoundAndNotAttachable_AreDistinctAndDetectableViaErrorsIs(t *testing.T) {
	if ErrWorktreeNotFound == nil {
		t.Fatal("ErrWorktreeNotFound must not be nil")
	}
	if ErrWorktreeNotAttachable == nil {
		t.Fatal("ErrWorktreeNotAttachable must not be nil")
	}
	if !errors.Is(ErrWorktreeNotFound, ErrWorktreeNotFound) {
		t.Error("ErrWorktreeNotFound must satisfy errors.Is against itself")
	}
	if !errors.Is(ErrWorktreeNotAttachable, ErrWorktreeNotAttachable) {
		t.Error("ErrWorktreeNotAttachable must satisfy errors.Is against itself")
	}
	if errors.Is(ErrWorktreeNotFound, ErrWorktreeNotAttachable) {
		t.Error("ErrWorktreeNotFound must be distinct from ErrWorktreeNotAttachable")
	}
	if errors.Is(ErrWorktreeNotFound, ErrWorktreeExists) {
		t.Error("ErrWorktreeNotFound must be distinct from the unrelated ErrWorktreeExists sentinel")
	}
	if errors.Is(ErrWorktreeNotAttachable, ErrWorktreeExists) {
		t.Error("ErrWorktreeNotAttachable must be distinct from the unrelated ErrWorktreeExists sentinel")
	}
}

// =====================================================================
// Stage-aware resume (ticket #1293): `isWorktreeRegistered` (the
// worktreeRegistered rule behind plan-check's `pipeline` object) and the
// idempotent `CreateWorktree` (`--slug` reuses the exact worktree the state
// recorded). Real git fixtures throughout, like the attach tests above.
// =====================================================================

// recordingRealCommand wraps the real `command` seam: every invocation is
// recorded and then actually run, so a test can both exercise real git and
// assert which git subcommands did (not) run.
func recordingRealCommand(t *testing.T) *[]ghCall {
	t.Helper()
	var calls []ghCall
	original := command
	command = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, ghCall{name: name, args: args})
		return original(name, args...)
	}
	t.Cleanup(func() { command = original })
	return &calls
}

// anyCallContains reports whether any recorded call's command line contains
// fragment.
func anyCallContains(calls []ghCall, fragment string) bool {
	for _, c := range calls {
		if strings.Contains(c.String(), fragment) {
			return true
		}
	}
	return false
}

// gitCurrentBranch returns the short name of repoRoot's checked-out branch.
func gitCurrentBranch(t *testing.T, repoRoot string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repoRoot, "branch", "--show-current").Output()
	if err != nil {
		t.Fatalf("git branch --show-current: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestIsWorktreeRegistered(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	mainBranch := gitCurrentBranch(t, repoRoot)

	registeredDir := filepath.Join(t.TempDir(), "registered")
	gitWorktreeAdd(t, repoRoot, registeredDir, "feature/registered")
	detachedDir := filepath.Join(t.TempDir(), "detached")
	gitWorktreeAddDetached(t, repoRoot, detachedDir, gitHeadSha(t, repoRoot))
	plainDir := t.TempDir()
	linkToRegistered := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(registeredDir, linkToRegistered); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	cases := []struct {
		name   string
		path   string
		branch string
		want   bool
	}{
		{"registered on the recorded branch", registeredDir, "feature/registered", true},
		{"registered path reached through a symlink", linkToRegistered, "feature/registered", true},
		{"not listed: plain directory", plainDir, "feature/registered", false},
		{"not listed: path does not exist", filepath.Join(plainDir, "missing"), "feature/registered", false},
		{"main checkout is never registered", repoRoot, mainBranch, false},
		{"detached HEAD", detachedDir, "feature/registered", false},
		{"registered on a different branch", registeredDir, "feature/other", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := isWorktreeRegistered(repoRoot, tc.path, tc.branch)
			if err != nil {
				t.Fatalf("isWorktreeRegistered: %v", err)
			}
			if got != tc.want {
				t.Errorf("isWorktreeRegistered(%s, %q) = %v, want %v", tc.path, tc.branch, got, tc.want)
			}
		})
	}
}

func TestIsWorktreeRegistered_GitListFailure_ReturnsFalseAndError(t *testing.T) {
	original := command
	command = func(name string, args ...string) ([]byte, error) {
		return []byte("fatal: not a git repository"), errors.New("exit status 128")
	}
	t.Cleanup(func() { command = original })

	got, err := isWorktreeRegistered(t.TempDir(), "/some/worktree", "feature/x")
	if err == nil {
		t.Fatal("want the git worktree list failure surfaced as an error, got nil")
	}
	if !strings.Contains(err.Error(), "git worktree list --porcelain") {
		t.Errorf("error = %q, want it to name the failing git command", err)
	}
	if got {
		t.Error("registered = true on a git failure, want false (default-deny)")
	}
}

// exitErrorWithCode returns a real *exec.ExitError carrying code, the error
// shape the production `command` seam yields when git exits non-zero.
func exitErrorWithCode(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != code {
		t.Fatalf("could not build an exit-%d error, got %v", code, err)
	}
	return err
}

// failShowRefWith makes the `git show-ref` call fail with err while every
// other git call still runs for real.
func failShowRefWith(t *testing.T, err error) {
	t.Helper()
	original := command
	command = func(name string, args ...string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "show-ref") {
			return []byte("fatal: boom"), err
		}
		return original(name, args...)
	}
	t.Cleanup(func() { command = original })
}

func TestIsWorktreeRegistered_ShowRefFailure_OnlyExit1MeansRefAbsent(t *testing.T) {
	cases := []struct {
		name    string
		err     func(t *testing.T) error
		wantErr bool
	}{
		{"exit 1: ref absent", func(t *testing.T) error { return exitErrorWithCode(t, 1) }, false},
		{"exit 128: git could not check", func(t *testing.T) error { return exitErrorWithCode(t, 128) }, true},
		{"exec failure", func(t *testing.T) error { return errors.New("fork/exec git: resource temporarily unavailable") }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			dir := filepath.Join(t.TempDir(), "registered")
			gitWorktreeAdd(t, repoRoot, dir, "feature/registered")
			failShowRefWith(t, tc.err(t))

			got, err := isWorktreeRegistered(repoRoot, dir, "feature/registered")
			if got {
				t.Error("registered = true although show-ref failed, want false (default-deny)")
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, want error: %v", err, tc.wantErr)
			}
		})
	}
}

// -- CreateWorktree reuse (AC4) ----------------------------------------------

func TestCreateWorktree_RecordedAndRegistered_ReusesWithoutCreatingAnything(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir}
	first, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}

	calls := recordingRealCommand(t)
	got, warnings, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("second CreateWorktree for the recorded, registered worktree: want reuse, got: %v", err)
	}
	if len(warnings) == 0 || warnings[0] != "reusing existing worktree" {
		t.Errorf("warnings = %v, want the first entry to be %q", warnings, "reusing existing worktree")
	}
	if got.WorktreePath != first.WorktreePath || got.Branch != first.Branch {
		t.Errorf("reuse result = (%s, %s), want the recorded (%s, %s)", got.WorktreePath, got.Branch, first.WorktreePath, first.Branch)
	}
	if anyCallContains(*calls, "worktree add") {
		t.Errorf("git calls = %v, want no `git worktree add` on reuse", *calls)
	}
	if anyCallContains(*calls, " -b ") || anyCallContains(*calls, "branch -") {
		t.Errorf("git calls = %v, want no branch creation on reuse", *calls)
	}
}

func TestCreateWorktree_RecordedWorktreeViaSymlinkedRepoRoot_StillReuses(t *testing.T) {
	realRoot := t.TempDir()
	initGitRepoWithCommit(t, realRoot)
	link := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: link, StateDir: t.TempDir()}
	if _, _, err := CreateWorktree(o); err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}

	_, warnings, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("second CreateWorktree through a symlinked repo root: want reuse, got: %v", err)
	}
	if len(warnings) == 0 || warnings[0] != "reusing existing worktree" {
		t.Errorf("warnings = %v, want the first entry to be %q", warnings, "reusing existing worktree")
	}
}

// -- CreateWorktree foreign / unprovable (AC5) --------------------------------

func TestCreateWorktree_DirExistsButNothingRecorded_KeepsTodaysErrorText(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	dir := filepath.Join(repoRoot, ".worktrees", "42-add-thing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	calls := recordingRealCommand(t)

	_, warnings, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()})
	if !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists)", err)
	}
	if want := "worktree dir " + dir + " already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
		t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v, want none on a refusal", warnings)
	}
	if anyCallContains(*calls, "worktree add") {
		t.Errorf("git calls = %v, want no `git worktree add`", *calls)
	}
}

func TestCreateWorktree_DirExistsAndStateRecordsAnotherWorktree_KeepsTodaysErrorText(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	// The state records a real, registered worktree -- but a different one
	// than the computed .worktrees/42-add-thing, which is a foreign directory.
	other := WorktreeOpts{ID: "42", Slug: "other-thing", RepoRoot: repoRoot, StateDir: stateDir}
	if _, _, err := CreateWorktree(other); err != nil {
		t.Fatalf("CreateWorktree other-thing: %v", err)
	}
	dir := filepath.Join(repoRoot, ".worktrees", "42-add-thing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	_, _, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir})
	if !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists)", err)
	}
	if want := "worktree dir " + dir + " already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
		t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
	}
}

func TestCreateWorktree_RecordedWorktreeOnDifferentBranch_KeepsTodaysErrorText(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()}
	first, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}
	if out, cerr := exec.Command("git", "-C", first.WorktreePath, "checkout", "-q", "-b", "somewhere-else").CombinedOutput(); cerr != nil {
		t.Fatalf("git checkout -b: %v\n%s", cerr, out)
	}

	_, _, err = CreateWorktree(o)
	if !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists) (recorded but not registered on the recorded branch)", err)
	}
	if want := "worktree dir " + first.WorktreePath + " already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
		t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
	}
}

func TestCreateWorktree_RecordedDirWithPrunedRegistration_KeepsTodaysErrorText(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()}
	first, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}
	// Drop git's registration of the worktree but leave the directory and
	// branch in place.
	if rmErr := os.RemoveAll(filepath.Join(repoRoot, ".git", "worktrees", "42-add-thing")); rmErr != nil {
		t.Fatalf("remove worktree registration: %v", rmErr)
	}

	_, _, err = CreateWorktree(o)
	if !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists) (directory present but no longer registered)", err)
	}
	if want := "worktree dir " + first.WorktreePath + " already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
		t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
	}
}

func TestCreateWorktree_DirGoneButBranchExists_KeepsTodaysErrorTextWithoutProbingRegistration(t *testing.T) {
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()}
	first, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}
	if out, rmErr := exec.Command("git", "-C", repoRoot, "worktree", "remove", "--force", first.WorktreePath).CombinedOutput(); rmErr != nil {
		t.Fatalf("git worktree remove: %v\n%s", rmErr, out)
	}
	calls := recordingRealCommand(t)

	_, _, err = CreateWorktree(o)
	if !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists)", err)
	}
	if want := "branch feature/42-add-thing already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
		t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
	}
	if anyCallContains(*calls, "worktree list") || anyCallContains(*calls, "worktree add") {
		t.Errorf("git calls = %v, want only the branch probe (reuse is evaluated on the dir-exists branch only)", *calls)
	}
}

// -- recorded branch deleted while the worktree directory stays (edge case 16) --

// deleteRecordedBranchKeepingDir removes the recorded branch's ref while the
// worktree directory stays, using real git. `git branch -D` refuses a branch
// checked out in a worktree, so the worktree is detached first ("detach") or
// the ref is dropped directly with `git update-ref -d` ("update-ref").
func deleteRecordedBranchKeepingDir(t *testing.T, how, repoRoot, worktreePath, branch string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	switch how {
	case "detach":
		run("-C", worktreePath, "checkout", "-q", "--detach")
		run("-C", repoRoot, "branch", "-D", branch)
	case "update-ref":
		run("-C", repoRoot, "update-ref", "-d", "refs/heads/"+branch)
	default:
		t.Fatalf("unknown branch deletion sequence %q", how)
	}
	if gitBranchExists(repoRoot, branch) {
		t.Fatalf("setup: branch %s still exists after %s", branch, how)
	}
}

func TestCreateWorktree_RecordedBranchDeletedButDirStays_NotRegisteredAndKeepsTodaysErrorText(t *testing.T) {
	for _, how := range []string{"detach", "update-ref"} {
		t.Run(how, func(t *testing.T) {
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: t.TempDir()}
			first, _, err := CreateWorktree(o)
			if err != nil {
				t.Fatalf("first CreateWorktree: %v", err)
			}
			deleteRecordedBranchKeepingDir(t, how, repoRoot, first.WorktreePath, first.Branch)

			registered, err := isWorktreeRegistered(repoRoot, first.WorktreePath, first.Branch)
			if err != nil {
				t.Fatalf("isWorktreeRegistered: %v", err)
			}
			if registered {
				t.Error("isWorktreeRegistered = true for a recorded branch that no longer exists, want false (default-deny)")
			}

			_, warnings, err := CreateWorktree(o)
			if !errors.Is(err, ErrWorktreeExists) {
				t.Fatalf("error = %v, want errors.Is(_, ErrWorktreeExists)", err)
			}
			if want := "worktree dir " + first.WorktreePath + " already exists: " + ErrWorktreeExists.Error(); err.Error() != want {
				t.Errorf("error text = %q, want byte-identical %q", err.Error(), want)
			}
			if len(warnings) != 0 {
				t.Errorf("warnings = %v, want none on a refusal", warnings)
			}
			if _, statErr := os.Stat(first.WorktreePath); statErr != nil {
				t.Errorf("worktree directory %s: %v, want it left in place", first.WorktreePath, statErr)
			}
		})
	}
}

// =====================================================================
// Plan authorization at use (#2056): an unattended `worktree` refuses a
// held or unreadable record before any git write.
// =====================================================================

const (
	heldRecord       = `{"kind":"held","planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z"}`
	leanRecord       = `{"kind":"lean","planSha256":"` + otherHash + `","recordedAt":"2026-01-02T03:04:05Z"}`
	unreadableRecord = `{"kind":"bogus"}`
)

var refusedRecords = []struct {
	name, record string
	sentinel     error
}{
	{"held", heldRecord, ErrAuthorizationHeld},
	{"unreadable", unreadableRecord, ErrAuthorizationUnreadable},
}

// worktreeStatePath is ticket 42's state file under stateDir.
func worktreeStatePath(stateDir string) string { return filepath.Join(stateDir, "42.json") }

// seedWorktreeState writes ticket 42 at plan_approved with record ("" is none).
func seedWorktreeState(t *testing.T, stateDir, record string) {
	t.Helper()
	s := State{ID: "42", SchemaVersion: CurrentSchemaVersion, Stage: StagePlanApproved, Authorization: []byte(record)}
	if err := saveState(worktreeStatePath(stateDir), s); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func readStateText(t *testing.T, stateDir string) string {
	t.Helper()
	b, err := os.ReadFile(worktreeStatePath(stateDir))
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	return string(b)
}

// assertUseRefused pins the sentinel and the release command: the sentinel alone
// does not tell the refusal apart from ErrWorktreeExists by text.
func assertUseRefused(t *testing.T, err, sentinel error) {
	t.Helper()
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, sentinel)
	}
	assertNamesRelease(t, err)
}

func TestCreateWorktree_UnattendedHeldOrUnreadable_IsRefusedBeforeAnyGitWrite(t *testing.T) {
	setUnattended(t)
	for _, tc := range refusedRecords {
		t.Run(tc.name, func(t *testing.T) {
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			stateDir := t.TempDir()
			seedWorktreeState(t, stateDir, tc.record)
			before := readStateText(t, stateDir)
			calls := recordingRealCommand(t)

			_, _, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir})
			assertUseRefused(t, err, tc.sentinel)
			if _, statErr := os.Stat(filepath.Join(repoRoot, ".worktrees")); !os.IsNotExist(statErr) {
				t.Errorf(".worktrees stat = %v, want no directory", statErr)
			}
			if branchExists(t, repoRoot, "feature/42-add-thing") {
				t.Error("a branch was created by a refused call")
			}
			if len(*calls) != 0 {
				t.Errorf("git calls = %v, want none", *calls)
			}
			if after := readStateText(t, stateDir); after != before {
				t.Errorf("state changed: %s", after)
			}
		})
	}
}

func TestAttachWorktree_UnattendedHeldOrUnreadable_IsRefusedAndRecordsNothing(t *testing.T) {
	setUnattended(t)
	for _, tc := range refusedRecords {
		t.Run(tc.name, func(t *testing.T) {
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			worktreeDir := filepath.Join(t.TempDir(), "external-worktree")
			gitWorktreeAdd(t, repoRoot, worktreeDir, "custom-work")
			stateDir := t.TempDir()
			seedWorktreeState(t, stateDir, tc.record)
			before := readStateText(t, stateDir)

			_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
			assertUseRefused(t, err, tc.sentinel)
			if after := readStateText(t, stateDir); after != before {
				t.Errorf("state changed, want no branch or path recorded: %s", after)
			}
		})
	}
}

func TestCreateWorktree_UnattendedHeldOverARecordedWorktree_RefusesAndLeavesIt(t *testing.T) {
	setUnattended(t)
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	stateDir := t.TempDir()
	o := WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir}
	first, _, err := CreateWorktree(o)
	if err != nil {
		t.Fatalf("first CreateWorktree: %v", err)
	}
	s, err := loadState(worktreeStatePath(stateDir))
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	s.Authorization = []byte(heldRecord)
	if err := saveState(worktreeStatePath(stateDir), s); err != nil {
		t.Fatalf("seed held record: %v", err)
	}

	_, _, err = CreateWorktree(o)
	assertUseRefused(t, err, ErrAuthorizationHeld)
	if _, statErr := os.Stat(first.WorktreePath); statErr != nil {
		t.Errorf("recorded worktree: %v, want it left in place", statErr)
	}
	if !branchExists(t, repoRoot, first.Branch) {
		t.Errorf("branch %s is gone, want it left in place", first.Branch)
	}
}

// No record is a legacy in-flight run; a lean record at plan_approved is the
// Codex call order, `worktree` before `execute`.
func TestCreateWorktree_UnattendedAbsentOrLeanRecord_Creates(t *testing.T) {
	setUnattended(t)
	for name, record := range map[string]string{"no record": "", "lean at plan_approved": leanRecord} {
		t.Run(name, func(t *testing.T) {
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			stateDir := t.TempDir()
			seedWorktreeState(t, stateDir, record)

			got, _, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir})
			if err != nil {
				t.Fatalf("CreateWorktree: %v", err)
			}
			if got.Branch != "feature/42-add-thing" || got.Stage != StagePlanApproved {
				t.Errorf("state = branch %q stage %q, want the new branch before execute", got.Branch, got.Stage)
			}
		})
	}
}

func TestAttachWorktree_UnattendedUnreadableStateFile_IsRefused(t *testing.T) {
	setUnattended(t)
	repoRoot := t.TempDir()
	initGitRepoWithCommit(t, repoRoot)
	worktreeDir := filepath.Join(t.TempDir(), "external-worktree")
	gitWorktreeAdd(t, repoRoot, worktreeDir, "custom-work")
	stateDir := t.TempDir()
	if err := os.WriteFile(worktreeStatePath(stateDir), []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("seed corrupted state: %v", err)
	}

	_, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: worktreeDir})
	assertUseRefused(t, err, ErrAuthorizationUnreadable)
	if !strings.Contains(err.Error(), "decode state file") {
		t.Errorf("error = %q, want the read failure as its cause", err)
	}
	if after := readStateText(t, stateDir); after != "{not valid json" {
		t.Errorf("state changed: %s", after)
	}
}

// A repo root that cannot be resolved is reported as that, not as the unreadable
// plan authorization the state read would fail with for the same reason.
func TestWorktree_UnattendedOutsideARepo_ReportsTheRootFailure(t *testing.T) {
	setUnattended(t)
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	t.Chdir(dir)

	calls := map[string]func() error{
		"create": func() error {
			_, _, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing"})
			return err
		},
		"attach": func() error {
			_, _, err := AttachWorktree(WorktreeOpts{ID: "42", AttachPath: dir})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil || !strings.Contains(err.Error(), "resolve main checkout root") {
				t.Fatalf("error = %v, want the repo root failure", err)
			}
			if errors.Is(err, ErrAuthorizationUnreadable) {
				t.Errorf("error = %q, want no plan authorization refusal", err)
			}
		})
	}
}

func TestWorktree_AttendedSessions_RunOverAHeldRecordAndLeaveIt(t *testing.T) {
	for name, env := range map[string][2]string{"attended": {"1", ""}, "host-config": {"0", AttendedOriginHostConfig}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(AttendedEnv, env[0])
			t.Setenv(AttendedOriginEnv, env[1])
			repoRoot := t.TempDir()
			initGitRepoWithCommit(t, repoRoot)
			stateDir := t.TempDir()
			seedWorktreeState(t, stateDir, heldRecord)

			created, _, err := CreateWorktree(WorktreeOpts{ID: "42", Slug: "add-thing", RepoRoot: repoRoot, StateDir: stateDir})
			if err != nil {
				t.Fatalf("CreateWorktree: %v", err)
			}
			attached, _, err := AttachWorktree(WorktreeOpts{ID: "42", RepoRoot: repoRoot, StateDir: stateDir, AttachPath: created.WorktreePath})
			if err != nil {
				t.Fatalf("AttachWorktree: %v", err)
			}
			if rec, class := ParseAuthorization(attached.Authorization); class != AuthorizationRecorded || rec.Kind != AuthorizationHeld || rec.PlanSHA256 != otherHash {
				t.Errorf("record = %+v (%s), want it left as stored", rec, class)
			}
		})
	}
}
