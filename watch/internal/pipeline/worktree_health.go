package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// These variables can redirect even git -C. Refuse before creating a
// branch or assigning a checkout that workers would see differently.
func checkWorktreeEnvironment() error {
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		if _, ok := os.LookupEnv(key); ok {
			return fmt.Errorf("%w: unset %s before verifying the checkout", ErrWorktreeNotAttachable, key)
		}
	}
	return nil
}

// The main checkout's worktree list can outlive a mount or a .git link.
// Ask Git from inside the proposed checkout as well. A missing .git could
// otherwise resolve to a parent repository and a stale link to a sibling.
func verifyCheckout(mainRoot, dir, branch string, newlyCreated bool) error {
	fail := func(reason string) error {
		return fmt.Errorf("%w: cannot verify checkout %s (%s). Check the worktree links and mounts in this environment", ErrWorktreeNotAttachable, dir, reason)
	}
	link := filepath.Join(dir, ".git")
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		return fail("missing or invalid .git file")
	}
	common, err := command("git", "-C", mainRoot, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return fail("cannot resolve the repository")
	}
	out, err := command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--git-dir")
	fields := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if err != nil || len(fields) != 3 || !samePath(fields[0], dir) ||
		!samePath(fields[1], strings.TrimSuffix(string(common), "\n")) {
		return fail("unexpected root or repository")
	}
	// Git can create an unborn branch in a repository with no commits.
	// An existing checkout must also have a resolvable local branch ref.
	headArgs := []string{"rev-parse", "--symbolic-full-name", "--verify", "HEAD"}
	if newlyCreated {
		headArgs = []string{"symbolic-ref", "--quiet", "HEAD"}
	}
	head, err := command("git", append([]string{"-C", dir}, headArgs...)...)
	if err != nil || strings.TrimSuffix(string(head), "\n") != "refs/heads/"+branch {
		return fail("unexpected or missing branch")
	}
	// Two worktrees can even share a branch. Check the reverse link to
	// distinguish their indexes, including Git's relative worktree paths.
	admin := fields[2]
	if !samePath(filepath.Dir(admin), filepath.Join(fields[1], "worktrees")) {
		return fail("invalid worktree metadata directory")
	}
	backlink := filepath.Join(admin, "gitdir")
	if info, err := os.Lstat(backlink); err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		return fail("invalid gitdir link")
	}
	raw, err := os.ReadFile(backlink)
	if err != nil {
		return fail("unreadable gitdir link")
	}
	back := strings.TrimSuffix(string(raw), "\n")
	if !filepath.IsAbs(back) {
		back = filepath.Join(admin, back)
	}
	if !samePath(back, link) {
		return fail("gitdir points to a different checkout")
	}
	return nil
}
