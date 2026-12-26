package ticketstate

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

const leakToken = "s3cr3tTOKEN"

// isolateGit keeps real-git fixtures independent of the developer's gitconfig.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func runRealGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

// newGitRepo creates a real repository in a temp dir, with an origin remote
// when origin is non-empty, and returns its (not symlink-resolved) path.
func newGitRepo(t *testing.T, origin string) string {
	t.Helper()
	isolateGit(t)
	dir := t.TempDir()
	runRealGit(t, dir, "init", "-q")
	if origin != "" {
		runRealGit(t, dir, "remote", "add", "origin", origin)
	}
	return dir
}

func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// installRecordingGit puts a git shim first on PATH that logs each call's argv
// and then execs the real git, and returns a func reporting the call count.
func installRecordingGit(t *testing.T) (calls func() int) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required for the repo-resolver tests: %v", err)
	}
	dir := installShim(t, "git", `dir=$(dirname "$0")
printf '%s\n' "$*" >> "$dir/calls.log"
exec `+exectest.ShellQuote(realGit)+` "$@"`)
	return func() int {
		data, err := os.ReadFile(filepath.Join(dir, "calls.log"))
		if errors.Is(err, fs.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "\n")
	}
}

func TestResolveMapsSubdirectoryToToplevelAndOriginRepo(t *testing.T) {
	top := newGitRepo(t, "https://github.com/acme/widgets.git")
	sub := filepath.Join(top, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := (&Resolver{}).Resolve(context.Background(), sub)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := Identity{Toplevel: realPath(t, top), Repo: Repo{Owner: "acme", Name: "widgets"}}
	if got != want {
		t.Errorf("Resolve = %+v, want %+v", got, want)
	}
}

func TestResolveOriginShapes(t *testing.T) {
	cases := []struct {
		name   string
		origin string
	}{
		{"https with .git", "https://github.com/acme/widgets.git"},
		{"https without .git", "https://github.com/acme/widgets"},
		{"https with trailing slash", "https://github.com/acme/widgets/"},
		{"https with embedded credentials", "https://user:" + leakToken + "@github.com/acme/widgets.git"},
		{"ssh url", "ssh://git@github.com/acme/widgets.git"},
		{"scp style", "git@github.com:acme/widgets.git"},
		{"scp style via an SSH host alias", "git@github-work:acme/widgets.git"},
		{"other host (host-agnostic)", "https://git.example.org/acme/widgets.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			top := newGitRepo(t, tc.origin)
			got, err := (&Resolver{}).Resolve(context.Background(), top)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if want := (Repo{Owner: "acme", Name: "widgets"}); got.Repo != want {
				t.Errorf("Repo = %+v, want %+v", got.Repo, want)
			}
			if got.Toplevel != realPath(t, top) {
				t.Errorf("Toplevel = %q, want %q", got.Toplevel, realPath(t, top))
			}
		})
	}
}

// A host-agnostic identity remains usable by existing callers. Only an
// unambiguous github.com origin can identify the ticket on an external board.
func TestResolveLaunchSeparatesGitHubOrigins(t *testing.T) {
	for _, tc := range []struct {
		origin string
		github bool
	}{
		{"https://user:" + leakToken + "@GitHub.com/acme/widgets.git/", true},
		{"ssh://git@github.com:22/acme/widgets.git", true},
		{"git@github.com:acme/widgets.git", true},
		{"github.com:acme/widgets", true},
		{"git@github.com.example.net:acme/widgets.git", false},
		{"ssh://git@github-work/acme/widgets.git", false},
		{"https://github.com@other.example/acme/widgets", false},
		{"https://github.com/group/acme/widgets", false},
		{"file:///github.com/acme/widgets", false},
	} {
		top := newGitRepo(t, tc.origin)
		got, github, err := ResolveLaunch(context.Background(), top)
		if err != nil || got.Repo != (Repo{Owner: "acme", Name: "widgets"}) || github != tc.github {
			t.Errorf("ResolveLaunch(%q) = %+v, %v, %v; want acme/widgets, github=%v", redactURL(tc.origin), got, github, err, tc.github)
		}
	}
}

// A launch that tracks its run by repository refuses only when git did not
// answer. A git that answered "no origin", an origin that does not parse, no
// repository at all are definite answers, never ErrOriginUnreadable; a git that
// hangs, cannot start or is not installed is not an answer, so it fails closed.
func TestResolveLaunchSeparatesAnUnreadableOriginFromAnAbsentOne(t *testing.T) {
	absent := map[string]func(t *testing.T) string{
		"no origin remote":  func(t *testing.T) string { return newGitRepo(t, "") },
		"unparsable origin": func(t *testing.T) string { return newGitRepo(t, "https://github.com/onlyone") },
		"another host":      func(t *testing.T) string { return newGitRepo(t, "https://example.com/acme/widgets.git") },
	}
	for name, dir := range absent {
		t.Run(name, func(t *testing.T) {
			_, _, err := ResolveLaunch(context.Background(), dir(t))
			if errors.Is(err, ErrOriginUnreadable) {
				t.Errorf("ResolveLaunch err = %v, want a definite answer, not an unreadable origin", err)
			}
		})
	}
	// "No repository here or above" has two spellings, the second for a directory on its own mount.
	noRepository := map[string]func(t *testing.T) string{
		"not a repository": func(t *testing.T) string { isolateGit(t); return t.TempDir() },
		"not a repository up to a mount point": func(t *testing.T) string {
			installShim(t, "git", `echo 'fatal: not a git repository (or any parent up to mount point /mnt)' >&2
echo 'Stopping at filesystem boundary (GIT_DISCOVERY_ACROSS_FILESYSTEM not set).' >&2
exit 128`)
			return t.TempDir()
		},
	}
	for name, dir := range noRepository {
		t.Run(name, func(t *testing.T) {
			_, _, err := ResolveLaunch(context.Background(), dir(t))
			if err == nil || errors.Is(err, ErrOriginUnreadable) {
				t.Errorf("ResolveLaunch err = %v, want an error that confirms the absence", err)
			}
		})
	}
	// Anything short of a confirmed absence is unreadable: the launch must refuse.
	// failGitFor makes git exit with a fixed diagnostic for one subcommand.
	failGitFor := func(sub, script string) func(t *testing.T, top string) {
		return func(t *testing.T, top string) {
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			installShim(t, "git", `[ "$3" = `+sub+` ] && { `+script+`; }
exec `+exectest.ShellQuote(realGit)+` "$@"`)
		}
	}
	unreadable := map[string]func(t *testing.T, top string){
		"a git that hangs": func(t *testing.T, _ string) {
			installShim(t, "git", "exec sleep 30")
			setVar(t, &gitTimeout, 200*time.Millisecond)
			setVar(t, &waitDelay, 200*time.Millisecond)
		},
		"git not installed": func(t *testing.T, _ string) {
			t.Setenv("PATH", t.TempDir())
		},
		"a git that cannot start": func(t *testing.T, _ string) {
			bin := t.TempDir()
			exectest.WriteExecutable(t, filepath.Join(bin, "git"), "#!/nonexistent/interpreter\n")
			t.Setenv("PATH", bin)
		},
		"a git killed by a signal":          func(t *testing.T, _ string) { installShim(t, "git", "kill -9 $$") },
		"dubious ownership (exit 128)":      failGitFor("rev-parse", "echo 'fatal: detected dubious ownership in repository' >&2; exit 128"),
		"an unreadable config (exit 128)":   failGitFor("rev-parse", "echo 'fatal: bad config line 1' >&2; exit 128"),
		"an origin read that exits 128":     failGitFor("remote", "echo 'fatal: bad config line 1' >&2; exit 128"),
		"an origin read killed by a signal": failGitFor("remote", "kill -9 $$"),
		"a toplevel that is not absolute":   failGitFor("rev-parse", "echo relative/top; exit 0"),
		"an empty toplevel":                 failGitFor("rev-parse", "exit 0"),
		"an origin with more than one URL": func(t *testing.T, top string) {
			runRealGit(t, top, "remote", "set-url", "--add", "origin", "git@github.com:team/other.git")
		},
	}
	for _, env := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		unreadable["inherited "+env] = func(t *testing.T, top string) { t.Setenv(env, filepath.Join(top, ".git")) }
	}
	for name, breakGit := range unreadable {
		t.Run(name, func(t *testing.T) {
			top := newGitRepo(t, "git@github.com:acme/widgets.git")
			breakGit(t, top)

			got, github, err := ResolveLaunch(context.Background(), top)

			if !errors.Is(err, ErrOriginUnreadable) || github || got != (Identity{}) {
				t.Errorf("ResolveLaunch = %+v, %v, %v; want ErrOriginUnreadable and no identity: absence is not confirmed", got, github, err)
			}
		})
	}
	// A directory git is never asked about proves nothing either, and its path stays out of the error.
	for name, dir := range map[string]string{
		"a directory holding a newline": filepath.Join(t.TempDir(), "a\nb"),
		"a missing directory":           filepath.Join(t.TempDir(), "gone"),
		"a relative directory":          "some/relative/dir",
		"an empty directory":            "",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := ResolveLaunch(context.Background(), dir)
			if !errors.Is(err, ErrOriginUnreadable) || (dir != "" && strings.Contains(err.Error(), dir)) {
				t.Errorf("ResolveLaunch err = %v, want a path-free ErrOriginUnreadable", err)
			}
		})
	}
}

// A checkout whose name ends in whitespace cannot be told from its trimmed sibling,
// so the launch is unreadable rather than labelled with the sibling's repository.
func TestResolveLaunchRefusesATrimmedSibling(t *testing.T) {
	isolateGit(t)
	parent := t.TempDir()
	for _, name := range []string{"repo", "repo "} {
		runRealGit(t, parent, "init", "-q", name)
	}
	runRealGit(t, filepath.Join(parent, "repo"), "remote", "add", "origin", "git@github.com:acme/widgets.git")
	if _, github, err := ResolveLaunch(context.Background(), filepath.Join(parent, "repo ")); github || !errors.Is(err, ErrOriginUnreadable) {
		t.Fatalf("ResolveLaunch = github %v, %v; want ErrOriginUnreadable and no label", github, err)
	}
}

// With only the last directory of core.worktree missing, git reports the missing
// path as the root, so the origin read is what fails. The cause is still named.
func TestResolveLaunchNamesCoreWorktreeWhenOnlyTheLastDirectoryIsMissing(t *testing.T) {
	repo, _ := newLinkedRepo(t, "widgets")
	missing := filepath.Join(t.TempDir(), "gone")
	setSharedConfig(t, repo, "core.worktree", missing)
	if got, err := showToplevel(repo); err != nil || got != missing {
		t.Fatalf("fixture: toplevel = %q, %v; want git to report the missing %q", got, err, missing)
	}

	got, _, err := ResolveLaunch(context.Background(), repo)

	if !errors.Is(err, ErrOriginUnreadable) || got != (Identity{}) {
		t.Fatalf("ResolveLaunch = %+v, %v; want ErrOriginUnreadable and no identity", got, err)
	}
	detail := FailureDetail(err)
	want := unsetCommand("'" + repo + "/.git/config'")
	if !strings.HasPrefix(detail, "exit status 128: ") || !strings.Contains(detail, "core.worktree") || !strings.HasSuffix(detail, want) {
		t.Errorf("detail = %q, want the exit status and the cause ending in %q", detail, want)
	}
	if !strings.Contains(err.Error(), "core.worktree") || strings.Count(err.Error(), "exit status 128") != 1 {
		t.Errorf("err = %q, want the cause and the exit status once", err)
	}
}

// A .git file naming a missing directory, as a worktree created in the other
// environment has, is a broken repository and not a confirmed absence.
func TestResolveLaunchRefusesAWorktreeWhoseGitDirectoryIsMissing(t *testing.T) {
	_, linked := newLinkedRepo(t, "widgets")
	pointer := "gitdir: " + filepath.Join(t.TempDir(), "gone") + "\n"
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte(pointer), 0o644); err != nil {
		t.Fatal(err)
	}

	got, github, err := ResolveLaunch(context.Background(), linked)

	if !errors.Is(err, ErrOriginUnreadable) || github || got != (Identity{}) {
		t.Fatalf("ResolveLaunch = %+v, %v, %v; want ErrOriginUnreadable and no identity", got, github, err)
	}
	// Git's wording differs between versions, so ask the git in use.
	cmd := exec.Command("git", "-C", linked, "rev-parse", "--show-toplevel")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("fixture: git resolved the broken worktree")
	}
	want := strings.Join(strings.Fields(stderr.String()), " ")
	if detail := FailureDetail(err); want == "" || detail != want {
		t.Errorf("detail = %q, want git's own line %q", detail, want)
	}
}

// Both wordings git has for a .git file naming a missing directory, whichever git
// runs these tests.
func TestResolveLaunchRefusesBothMissingGitDirectoryWordings(t *testing.T) {
	for name, line := range map[string]string{
		"older git": "fatal: not a git repository: /nonexistent-cenci-gitdir",
		"newer git": "fatal: gitfile does not point to a valid repository: /nonexistent-cenci-checkout/.git",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			installShim(t, "git", "echo "+exectest.ShellQuote(line)+" >&2\nexit 128")

			got, github, err := ResolveLaunch(context.Background(), dir)

			if !errors.Is(err, ErrOriginUnreadable) || github || got != (Identity{}) {
				t.Fatalf("ResolveLaunch = %+v, %v, %v; want ErrOriginUnreadable and no identity", got, github, err)
			}
			if detail := FailureDetail(err); detail != line {
				t.Errorf("detail = %q, want git's line unmodified %q", detail, line)
			}
		})
	}
}

// The origin read's stderr can carry the remote URL, so neither is ever shown.
func TestResolveLaunchOriginFailureHidesStderrAndURL(t *testing.T) {
	top := newGitRepo(t, "git@github.com:acme/widgets.git")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	installShim(t, "git", `[ "$3" = remote ] && { echo 'fatal: stderr-marker https://`+leakToken+`@github.com/acme/widgets' >&2; exit 128; }
exec `+exectest.ShellQuote(realGit)+` "$@"`)

	_, _, err = ResolveLaunch(context.Background(), top)

	if !errors.Is(err, ErrOriginUnreadable) || FailureDetail(err) != "exit status 128" {
		t.Fatalf("ResolveLaunch err = %v, detail %q; want ErrOriginUnreadable with the exit status only", err, FailureDetail(err))
	}
	for _, hidden := range []string{"stderr-marker", leakToken, "github.com"} {
		if strings.Contains(err.Error(), hidden) {
			t.Errorf("err = %q shows %q", err, hidden)
		}
	}
}

// TestResolveRejectsInvalidDirWithoutAnyGitCall: the recorded dir is trusted
// only as an absolute, existing directory. Every other shape is rejected
// before git ever runs.
func TestResolveRejectsInvalidDirWithoutAnyGitCall(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	cases := []struct {
		name  string
		dir   string
		check func(t *testing.T, err error)
	}{
		{"empty", "", nil},
		{"relative", "some/relative/dir", func(t *testing.T, err error) {
			if !strings.Contains(err.Error(), "absolute") {
				t.Errorf("err = %q, want it to say the path must be absolute", err)
			}
		}},
		{"dot", ".", nil},
		{"missing", missing, func(t *testing.T, err error) {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("err = %v, want errors.Is(_, fs.ErrNotExist)", err)
			}
		}},
		{"a file, not a directory", file, func(t *testing.T, err error) {
			if !strings.Contains(err.Error(), "directory") {
				t.Errorf("err = %q, want it to say the path is not a directory", err)
			}
		}},
		{"embedded newline", t.TempDir() + "\n/etc", nil},
		{"embedded NUL", t.TempDir() + "\x00/etc", nil},
		{"leading dash", "-C", nil},
	}
	calls := installRecordingGit(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&Resolver{}).Resolve(context.Background(), tc.dir)
			if err == nil {
				t.Fatalf("Resolve(%q) = %+v, nil; want an error", tc.dir, got)
			}
			if got != (Identity{}) {
				t.Errorf("Resolve returned a non-zero Identity %+v alongside an error", got)
			}
			if tc.check != nil {
				tc.check(t, err)
			}
			if n := calls(); n != 0 {
				t.Errorf("git was invoked %d time(s) for an invalid dir", n)
			}
		})
	}
}

func TestResolveNoOriginIsAnError(t *testing.T) {
	top := newGitRepo(t, "")

	got, err := (&Resolver{}).Resolve(context.Background(), top)
	if err == nil {
		t.Fatalf("Resolve = %+v, nil; want an error for a repo without origin", got)
	}
	if !strings.Contains(err.Error(), "origin") {
		t.Errorf("err = %q, want it to name the missing origin remote", err)
	}
}

func TestResolveUnparseableOriginIsAnError(t *testing.T) {
	top := newGitRepo(t, "https://github.com/onlyone")

	got, err := (&Resolver{}).Resolve(context.Background(), top)
	if err == nil {
		t.Fatalf("Resolve = %+v, nil; want an error for an origin without owner/name", got)
	}
	if !strings.Contains(err.Error(), "origin") {
		t.Errorf("err = %q, want it to name the origin remote", err)
	}
}

func TestResolveNonRepositoryIsAnError(t *testing.T) {
	isolateGit(t)
	got, err := (&Resolver{}).Resolve(context.Background(), t.TempDir())
	if err == nil {
		t.Fatalf("Resolve = %+v, nil; want an error outside any repository", got)
	}
}

// TestResolveCacheHitMakesNoSecondGitCall: a success is cached by the cleaned
// dir, so a repeat lookup (even spelled with a trailing slash) is served
// without touching git -- and survives the repo vanishing.
func TestResolveCacheHitMakesNoSecondGitCall(t *testing.T) {
	top := newGitRepo(t, "git@github.com:acme/widgets.git")
	calls := installRecordingGit(t)
	r := &Resolver{}

	first, err := r.Resolve(context.Background(), top)
	if err != nil {
		t.Fatalf("first Resolve: %v", err)
	}
	afterFirst := calls()
	if afterFirst == 0 {
		t.Fatal("the first Resolve made no git call; the shim is not in use")
	}

	second, err := r.Resolve(context.Background(), top)
	if err != nil {
		t.Fatalf("second Resolve: %v", err)
	}
	spelled, err := r.Resolve(context.Background(), top+"/")
	if err != nil {
		t.Fatalf("Resolve with trailing slash: %v", err)
	}
	if second != first || spelled != first {
		t.Errorf("cached results %+v / %+v differ from the first %+v", second, spelled, first)
	}
	if n := calls(); n != afterFirst {
		t.Errorf("git calls = %d after cache hits, want still %d", n, afterFirst)
	}

	if err := os.RemoveAll(filepath.Join(top, ".git")); err != nil {
		t.Fatal(err)
	}
	if again, err := r.Resolve(context.Background(), top); err != nil || again != first {
		t.Errorf("Resolve after removing .git = %+v, %v; want the cached %+v", again, err, first)
	}
}

// TestResolveFailureIsNotCached: a failed resolution is retried on the next
// call and succeeds once the cause is fixed.
func TestResolveFailureIsNotCached(t *testing.T) {
	top := newGitRepo(t, "")
	calls := installRecordingGit(t)
	r := &Resolver{}

	if got, err := r.Resolve(context.Background(), top); err == nil {
		t.Fatalf("first Resolve = %+v, nil; want an error (no origin yet)", got)
	}
	afterFailure := calls()

	runRealGit(t, top, "remote", "add", "origin", "https://github.com/acme/widgets.git")
	got, err := r.Resolve(context.Background(), top)
	if err != nil {
		t.Fatalf("retry Resolve: %v (a failure must not be cached)", err)
	}
	if want := (Repo{Owner: "acme", Name: "widgets"}); got.Repo != want {
		t.Errorf("retry Repo = %+v, want %+v", got.Repo, want)
	}
	if n := calls(); n <= afterFailure {
		t.Errorf("git calls = %d, want more than %d: the retry must re-run git", n, afterFailure)
	}
}

// TestResolveNeverEchoesCredentialsInErrors: an https origin may carry a
// token; no error may contain it.
func TestResolveNeverEchoesCredentialsInErrors(t *testing.T) {
	cases := []struct {
		name   string
		origin string
	}{
		{"https user:token, no owner/name", "https://user:" + leakToken + "@github.com/onlyone"},
		{"https token-only userinfo", "https://" + leakToken + "@github.com/onlyone"},
		{"scp style token user", leakToken + "@github.com:onlyone"},
		// These once parsed "successfully" into a garbage owner/name that
		// carried the secret into Identity (and any error built from it).
		{"https query-string token", "https://github.com/acme/widgets.git?access_token=" + leakToken},
		{"https fragment token", "https://github.com/acme/widgets.git#" + leakToken},
		{"https userinfo plus query-string token", "https://user@github.com/acme/widgets?token=" + leakToken},
		{"scp style user:password", "user:" + leakToken + "@github.com:acme/widgets"},
		{"scp style user:password, no owner/name", "user:" + leakToken + "@github.com:onlyone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			top := newGitRepo(t, tc.origin)
			got, err := (&Resolver{}).Resolve(context.Background(), top)
			if err == nil {
				t.Fatalf("Resolve = %+v, nil; want an error", got)
			}
			if strings.Contains(err.Error(), leakToken) {
				t.Errorf("err = %q leaks the credential", err)
			}
			if !strings.Contains(err.Error(), "origin") {
				t.Errorf("err = %q, want it to name the origin remote", err)
			}
		})
	}
}

// TestRedactURL pins what survives redaction: userinfo is the text before the
// last `@` of the authority only (an `@` later in the path is not userinfo),
// and a query string or fragment is masked wholesale.
func TestRedactURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://user:" + leakToken + "@github.com/acme/w", "https://***@github.com/acme/w"},
		{"https://" + leakToken + "@github.com/acme/w", "https://***@github.com/acme/w"},
		{"https://user:p@ss" + leakToken + "@host/x", "https://***@host/x"},
		{"https://github.com/acme/w@x", "https://github.com/acme/w@x"},
		{"ssh://git@github.com/acme/w.git", "ssh://***@github.com/acme/w.git"},
		{"user:" + leakToken + "@host:acme/w", "***@host:acme/w"},
		{"git@github.com:acme/w.git", "***@github.com:acme/w.git"},
		{"github.com:acme/w.git", "github.com:acme/w.git"},
		{"https://github.com/a?access_token=" + leakToken, "https://github.com/a?***"},
		{"https://github.com/a#" + leakToken, "https://github.com/a#***"},
		{"https://u:" + leakToken + "@github.com/a?x@y", "https://***@github.com/a?***"},
	}
	for _, tc := range cases {
		if got := redactURL(tc.in); got != tc.want {
			t.Errorf("redactURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// parseRemoteURL is the one pure unit under test (plan Test Strategy): a table
// over URL shapes and credential redaction that no integration path can
// enumerate cheaply.
func TestParseRemoteURL(t *testing.T) {
	good := []struct {
		url, owner, name string
	}{
		{"https://github.com/acme/widgets.git", "acme", "widgets"},
		{"https://github.com/acme/widgets", "acme", "widgets"},
		{"https://github.com/acme/widgets/", "acme", "widgets"},
		{"http://github.com/acme/widgets.git", "acme", "widgets"},
		{"https://user:" + leakToken + "@github.com/acme/widgets.git", "acme", "widgets"},
		{"https://ghe.corp.example/acme/widgets.git", "acme", "widgets"},
		{"https://host.example/group/acme/widgets.git", "acme", "widgets"},
		{"ssh://git@github.com/acme/widgets.git", "acme", "widgets"},
		{"ssh://git@github.com:22/acme/widgets.git", "acme", "widgets"},
		{"git@github.com:acme/widgets.git", "acme", "widgets"},
		{"git@github.com:acme/widgets", "acme", "widgets"},
		{"git@github-work:acme/widgets.git", "acme", "widgets"},
		{"github.com:acme/widgets.git", "acme", "widgets"},
		{"https://github.com/acme/my.repo-name_2.git", "acme", "my.repo-name_2"},
	}
	for _, tc := range good {
		t.Run("ok/"+strings.ReplaceAll(tc.url, leakToken, "TOKEN"), func(t *testing.T) {
			owner, name, err := parseRemoteURL(tc.url)
			if err != nil {
				t.Fatalf("parseRemoteURL(%q): %v", tc.url, err)
			}
			if owner != tc.owner || name != tc.name {
				t.Errorf("parseRemoteURL(%q) = %q/%q, want %q/%q", tc.url, owner, name, tc.owner, tc.name)
			}
		})
	}

	bad := []string{
		"",
		"not a url",
		"https://github.com",
		"https://github.com/",
		"https://github.com/onlyone",
		"https://github.com//widgets",
		"git@github.com:onlyone",
		"git@github.com:",
		"https://user:" + leakToken + "@github.com/onlyone",
		leakToken + "@github.com:onlyone",
		// Owner and name must pass the same validator as the reader's repo check.
		"https://github.com/acme/widgets.git?access_token=" + leakToken,
		"https://github.com/acme/widgets.git#" + leakToken,
		"https://github.com/acme/widgets?x=1",
		"user:" + leakToken + "@github.com:acme/widgets",
		"https://github.com/-evil/widgets",
		"https://github.com/acme/-widgets",
		"git@github.com:acme/wid gets",
		"https://github.com/ac me/widgets",
	}
	for _, url := range bad {
		t.Run("err/"+strings.ReplaceAll(url, leakToken, "TOKEN"), func(t *testing.T) {
			owner, name, err := parseRemoteURL(url)
			if err == nil {
				t.Fatalf("parseRemoteURL(%q) = %q/%q, nil; want an error", url, owner, name)
			}
			if strings.Contains(err.Error(), leakToken) {
				t.Errorf("err = %q leaks the credential", err)
			}
			if owner != "" || name != "" {
				t.Errorf("parseRemoteURL(%q) returned %q/%q alongside an error", url, owner, name)
			}
		})
	}
}
