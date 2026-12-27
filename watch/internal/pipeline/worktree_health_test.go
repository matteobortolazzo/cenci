package pipeline

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The main checkout's registration survives a broken or replaced .git file.
// A plain rev-parse in a directory with no .git even succeeds in the parent.
func TestWorktreeRequiresUsableCheckout(t *testing.T) {
	for _, fault := range []string{"missing", "foreign-path", "other-repo", "sibling", "duplicate-branch"} {
		t.Run(fault, func(t *testing.T) {
			root := t.TempDir()
			initGitRepoWithCommit(t, root)
			opts := WorktreeOpts{ID: "42", Slug: "work", RepoRoot: root, StateDir: t.TempDir()}
			state, _, err := CreateWorktree(opts)
			if err != nil {
				t.Fatal(err)
			}
			dir := state.WorktreePath
			marker := filepath.Join(dir, "pending.txt")
			if err := os.WriteFile(marker, []byte("keep me"), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, ".git")
			var replacement []byte
			switch fault {
			case "missing":
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			case "foreign-path":
				replacement = []byte("gitdir: " + filepath.Join(t.TempDir(), "host-only") + "\n")
			case "other-repo", "sibling", "duplicate-branch":
				other, branch := root, "other-branch"
				if fault == "other-repo" {
					other, branch = t.TempDir(), state.Branch
					initGitRepoWithCommit(t, other)
				}
				sibling := filepath.Join(other, ".worktrees", "second")
				gitWorktreeAdd(t, other, sibling, branch)
				if fault == "duplicate-branch" {
					// Git can have two checkouts of the same branch. The
					// admin link still has to point back to this checkout.
					if err := exec.Command("git", "-C", sibling, "symbolic-ref", "HEAD", "refs/heads/"+state.Branch).Run(); err != nil {
						t.Fatal(err)
					}
				}
				replacement, err = os.ReadFile(filepath.Join(sibling, ".git"))
				if err != nil {
					t.Fatal(err)
				}
			}
			if replacement != nil {
				if err := os.WriteFile(link, replacement, 0600); err != nil {
					t.Fatal(err)
				}
			}
			list, err := exec.Command("git", "-C", root, "worktree", "list", "--porcelain").Output()
			if err != nil || !strings.Contains(string(list), "branch refs/heads/"+state.Branch+"\n") {
				t.Fatalf("fixture lost registration: %v, %s", err, list)
			}
			_, plan, err := CheckPlan(PlanCheckOpts{ID: opts.ID, RepoRoot: root, StateDir: opts.StateDir})
			// A ticket without a plan still returns the registration report.
			if !errors.Is(err, ErrPlanNotFound) || plan.Pipeline.WorktreeRegistered || len(plan.PipelineWarnings) != 1 ||
				!strings.Contains(plan.PipelineWarnings[0], "checkout") {
				t.Errorf("broken checkout should warn and be ineligible for resume: %+v, %v", plan, err)
			}
			if _, _, err := CreateWorktree(opts); !errors.Is(err, ErrWorktreeExists) {
				t.Errorf("broken recorded checkout must not be reused: %v", err)
			}
			_, _, err = AttachWorktree(WorktreeOpts{ID: "43", RepoRoot: root, AttachPath: dir, StateDir: opts.StateDir})
			if !errors.Is(err, ErrWorktreeNotAttachable) || !strings.Contains(err.Error(), "checkout") {
				t.Errorf("attach must explain the unusable checkout: %v", err)
			}
			if _, err := os.Stat(filepath.Join(opts.StateDir, "43.json")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("unexpected assignment: %v", err)
			}
			if got, err := os.ReadFile(marker); err != nil || string(got) != "keep me" {
				t.Errorf("worktree data changed: %q, %v", got, err)
			}
		})
	}
}

func TestWorktreeCreateRejectsGitLocationOverrides(t *testing.T) {
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		t.Run(key, func(t *testing.T) {
			root := t.TempDir()
			initGitRepoWithCommit(t, root)
			opts := WorktreeOpts{ID: "42", Slug: "work", RepoRoot: root, StateDir: t.TempDir()}
			t.Setenv(key, t.TempDir())
			calls := 0
			original := command
			t.Cleanup(func() { command = original })
			command = func(name string, args ...string) ([]byte, error) {
				calls++
				return nil, errors.New("unexpected command")
			}
			_, _, err := CreateWorktree(opts)
			if !errors.Is(err, ErrWorktreeNotAttachable) || calls != 0 || !strings.Contains(err.Error(), key) {
				t.Fatalf("want refusal before git commands, got %d calls and %v", calls, err)
			}
		})
	}
}

func TestWorktreeDoesNotCreateThroughBrokenLink(t *testing.T) {
	root := t.TempDir()
	initGitRepoWithCommit(t, root)
	opts := WorktreeOpts{ID: "42", Slug: "work", RepoRoot: root, StateDir: t.TempDir()}
	if err := os.Mkdir(filepath.Join(root, ".worktrees"), 0700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "missing")
	link := filepath.Join(root, ".worktrees", "42-work")
	if err := os.Symlink(dest, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateWorktree(opts); !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("expected collision, got %v", err)
	}
	if got, err := os.Readlink(link); err != nil || got != dest {
		t.Fatalf("link changed: %q, %v", got, err)
	}
}

func TestNewWorktreeCheckedBeforeRecording(t *testing.T) {
	root := t.TempDir()
	initGitRepoWithCommit(t, root)
	opts := WorktreeOpts{ID: "42", Slug: "work", RepoRoot: root, StateDir: t.TempDir()}
	dir := filepath.Join(root, ".worktrees", "42-work")
	// Simulate a mount disappearing after git reports success.
	original := command
	t.Cleanup(func() { command = original })
	command = func(name string, args ...string) ([]byte, error) {
		out, err := original(name, args...)
		if err == nil && name == "git" && len(args) > 4 && args[2] == "worktree" && args[3] == "add" {
			if err := os.Remove(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
		}
		return out, err
	}
	if _, _, err := CreateWorktree(opts); !errors.Is(err, ErrWorktreeNotAttachable) {
		t.Fatalf("unexpected result for broken new checkout: %v", err)
	}
	if _, err := os.Stat(worktreeStatePath(opts.StateDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("broken new checkout must not be published: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("checkout of uncertain identity was removed: %v", err)
	}
}
