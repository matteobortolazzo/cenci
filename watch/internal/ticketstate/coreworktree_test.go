package ticketstate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// setSharedConfig sets key in repo's shared config from outside the repository,
// which is the only way once core.worktree stops git from working inside it.
func setSharedConfig(t *testing.T, repo, key, value string) {
	t.Helper()
	runRealGit(t, "/", "config", "--file", filepath.Join(repo, ".git", "config"), key, value)
}

// newLinkedRepo creates a repository named name with one commit and one linked
// worktree, and returns both symlink-resolved paths. A test sets core.worktree
// only afterwards: git cannot work in the main checkout once the key is broken.
func newLinkedRepo(t *testing.T, name string) (repo, linked string) {
	t.Helper()
	isolateGit(t)
	parent := realPath(t, t.TempDir())
	repo, linked = filepath.Join(parent, name), filepath.Join(parent, name+"-linked")
	runRealGit(t, parent, "init", "-q", name)
	runRealGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	runRealGit(t, repo, "remote", "add", "origin", "git@github.com:acme/widgets.git")
	runRealGit(t, repo, "worktree", "add", "-q", "-b", "linked", linked)
	return repo, linked
}

// missingParentPath is a core.worktree value whose parent directory is missing.
func missingParentPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "gone", "worktree")
}

// causeFor is what a root failure in dir with no stderr adds: the cause alone.
func causeFor(dir string) string {
	return FailureDetail(ExplainRootFailure(context.Background(), dir, errors.New("exit status 128"), ""))
}

func unsetCommand(quotedConfig string) string {
	return "git -C / config --file " + quotedConfig + " --unset core.worktree"
}

func showToplevel(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	return strings.TrimSpace(string(out)), err
}

// The printed command runs as pasted and gives the main checkout back, also for
// a path holding a space and a single quote, and from a subdirectory.
func TestCoreWorktreeUnsetCommandRestoresTheMainCheckout(t *testing.T) {
	for _, tc := range []struct{ name, repo, quotedTail, launch string }{
		{"plain path", "widgets", "widgets/.git/config'", ""},
		{"a space and a single quote", "it's a repo", `it'\''s a repo/.git/config'`, ""},
		{"launched from a subdirectory", "widgets", "widgets/.git/config'", "pkg/deep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newLinkedRepo(t, tc.repo)
			launch := filepath.Join(repo, tc.launch)
			if err := os.MkdirAll(launch, 0o755); err != nil {
				t.Fatal(err)
			}
			setSharedConfig(t, repo, "core.worktree", missingParentPath(t))

			_, _, err := ResolveLaunch(context.Background(), launch)

			if !errors.Is(err, ErrOriginUnreadable) {
				t.Fatalf("ResolveLaunch err = %v, want ErrOriginUnreadable", err)
			}
			want := unsetCommand("'" + filepath.Dir(repo) + "/" + tc.quotedTail)
			detail := FailureDetail(err)
			if !strings.Contains(detail, "fatal: ") || !strings.HasSuffix(detail, want) || strings.Contains(detail, "\n") {
				t.Fatalf("detail = %q, want one line with git's fatal text ending in %q", detail, want)
			}
			if !strings.HasSuffix(err.Error(), detail) {
				t.Errorf("err = %q, want it to end with the detail", err)
			}

			if out, err := exec.Command("sh", "-c", detail[strings.LastIndex(detail, "git -C / "):]).CombinedOutput(); err != nil {
				t.Fatalf("the printed command failed: %v\n%s", err, out)
			}
			if got, err := showToplevel(repo); err != nil || got != repo {
				t.Errorf("toplevel after the command = %q, %v; want %q", got, err, repo)
			}
		})
	}
}

func TestCoreWorktreeCauseFollowsASymlinkedLaunchDirectory(t *testing.T) {
	repo, _ := newLinkedRepo(t, "widgets")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	setSharedConfig(t, repo, "core.worktree", missingParentPath(t))

	if want := unsetCommand("'" + repo + "/.git/config'"); !strings.HasSuffix(causeFor(link), want) {
		t.Errorf("cause = %q, want it to end with %q", causeFor(link), want)
	}
}

// Only a real .git directory holds the shared config. A linked worktree and a
// submodule have a .git file, and a submodule sets core.worktree legitimately.
func TestCoreWorktreeCauseIsAbsentBelowAGitFile(t *testing.T) {
	repo, linked := newLinkedRepo(t, "widgets")
	module := filepath.Join(repo, "vendor", "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, ".git"), []byte("gitdir: ../../.git/modules/module\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	setSharedConfig(t, repo, "core.worktree", missingParentPath(t))

	for _, dir := range []string{linked, module} {
		if got := causeFor(dir); got != "" {
			t.Errorf("cause for %s = %q, want none below a .git file", dir, got)
		}
	}
}

func TestCoreWorktreeCauseNeedsANonBareRepositoryWithTheKey(t *testing.T) {
	for name, set := range map[string]map[string]string{
		"core.bare is true": {"core.bare": "true", "core.worktree": "/gone/worktree"},
		"core.bare is bad":  {"core.bare": "perhaps", "core.worktree": "/gone/worktree"},
		"no core.worktree":  {},
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := newLinkedRepo(t, "widgets")
			for key, value := range set {
				setSharedConfig(t, repo, key, value)
			}
			if got := causeFor(repo); got != "" {
				t.Errorf("cause = %q, want none", got)
			}
		})
	}
	t.Run("not a repository", func(t *testing.T) {
		if got := causeFor(t.TempDir()); got != "" {
			t.Errorf("cause = %q, want none", got)
		}
	})
}

// A sandboxed agent can write the config value, so it is printed escaped.
func TestCoreWorktreeCauseEscapesTheConfigValue(t *testing.T) {
	repo, _ := newLinkedRepo(t, "widgets")
	setSharedConfig(t, repo, "core.worktree", "/gone/\x1b[31m\u202eevil")

	got := causeFor(repo)

	if !strings.Contains(got, `\x1b[31m\u202eevil"`) || strings.ContainsAny(got, "\x1b\u202e\n") {
		t.Errorf("cause = %q, want the value escaped", got)
	}
}

func TestCoreWorktreeCauseIsAbsentForAPathThatCannotBePrinted(t *testing.T) {
	repo, _ := newLinkedRepo(t, "wid\x1bgets")
	setSharedConfig(t, repo, "core.worktree", "/gone/worktree")

	if got := causeFor(repo); got != "" {
		t.Errorf("cause = %q, want none: the command could not be printed as it must be pasted", got)
	}
}

// Root-lookup stderr is shown on one line, with control characters replaced and
// URL userinfo masked, including a URL that the length cap would cut.
func TestExplainRootFailureShowsSafeStderr(t *testing.T) {
	cause := errors.New("exit status 128")
	dir := t.TempDir()

	err := ExplainRootFailure(context.Background(), dir, cause,
		"fatal: detected dubious\x1b ownership\nhint: see 'https://user:"+leakToken+"@github.com/acme/w.git/'\n")

	want := "fatal: detected dubious? ownership hint: see 'https://***@github.com/acme/w.git/'"
	if got := FailureDetail(err); got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
	if !errors.Is(err, cause) || err.Error() != "exit status 128: "+want {
		t.Errorf("err = %q, want the original error followed by the detail", err)
	}

	long := strings.Repeat("x", maxErrTextBytes-20) + " https://" + leakToken + "@github.com/acme/w"
	if got := FailureDetail(ExplainRootFailure(context.Background(), dir, cause, long)); strings.Contains(got, leakToken[:6]) {
		t.Errorf("detail = %q leaks part of the credential at the length cap", got)
	}
}

func TestExplainRootFailureAddsNothingWithoutStderrOrCause(t *testing.T) {
	cause := errors.New("signal: killed")

	err := ExplainRootFailure(context.Background(), t.TempDir(), cause, "")

	if err.Error() != cause.Error() || FailureDetail(err) != "" || FailureDetail(cause) != "" {
		t.Errorf("err = %q, detail = %q; want the original error and no detail", err, FailureDetail(err))
	}
}
