package ticketstate

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// Identity is a recorded directory resolved to its git toplevel and origin repo.
type Identity struct {
	Toplevel string
	Repo     Repo
}

// Resolver maps a recorded directory to its Identity. Only successes are
// cached, so a failed resolution is retried on the next call. The cache is
// never invalidated: if a repo's origin is repointed later, the cached identity
// goes stale, and a stale Identity.Repo is not guaranteed to fail or come back
// Unknown -- it can name a different repository that has a ticket with the
// same number and so yield a real, wrong verdict. Cross-checking Identity.Repo
// against the repo the ticket actually belongs to is the caller's
// responsibility; the Resolver does not do it.
type Resolver struct {
	mu    sync.Mutex
	cache map[string]Identity
}

// Resolve validates dir, then resolves its git toplevel and origin owner/name.
// dir comes from a tmux window option, so it is trusted only as an absolute
// path to an existing directory; anything else is rejected before git runs.
func (r *Resolver) Resolve(ctx context.Context, dir string) (Identity, error) {
	if err := validateDir(dir); err != nil {
		return Identity{}, err
	}
	key := filepath.Clean(dir)

	r.mu.Lock()
	id, ok := r.cache[key]
	r.mu.Unlock()
	if ok {
		return id, nil
	}

	id, _, err := resolveOrigin(ctx, key, false)
	if err != nil {
		return Identity{}, err
	}
	r.mu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]Identity)
	}
	r.cache[key] = id
	r.mu.Unlock()
	return id, nil
}

// ErrOriginUnreadable marks a resolution failure that does not confirm the absence
// of a usable origin. Only a confirmed absence is a definite answer: git saying "not
// a git repository (or any ..." (exit 128: no repository here or above), git saying
// "No such remote" (exit 2), or an origin that does not parse. Everything else is
// unreadable: a timeout, an over-cap output, a git that cannot be run or was killed
// by a signal, any other exit (dubious ownership, an unreadable config, permission
// denied, a .git file naming a missing directory, which git words differently
// across versions) and, for ResolveLaunch, a location override, several origin
// URLs, a toplevel that is empty, not absolute or ending in whitespace, or a
// directory git was never asked about. A caller that must not guess, such as a
// launch that tracks its run by repository, refuses on this one and only on this
// one.
var ErrOriginUnreadable = errors.New("origin could not be read")

// gitAnswered reports whether err is git's own definite "nothing here" answer: it ran,
// exited with code and, when marker is not empty, said so on stderr. It is an
// allow-list, so a timeout, an over-cap output, a git that cannot be run or died of a
// signal (ExitCode -1) and every other exit all fail closed.
func gitAnswered(err error, code int, stderr, marker string) bool {
	var exitErr *exec.ExitError
	if errors.Is(err, errTimeout) || errors.Is(err, errOutputTruncated) || !errors.As(err, &exitErr) {
		return false
	}
	return exitErr.ExitCode() == code && strings.Contains(stderr, marker)
}

// unreadable is the path-bearing, URL-free error of a read that confirms nothing.
func unreadable(what, where, why string) error {
	return fmt.Errorf("%s of %s: %w: %s", what, where, ErrOriginUnreadable, why)
}

// ResolveLaunch reads the current identity once, without caching. Its second
// result says whether a board can safely match that identity to github.com.
// The identity itself retains Resolve's host-agnostic first fetch URL semantics.
// An error that wraps ErrOriginUnreadable means the absence of a GitHub origin is
// not confirmed: git did not answer, a git location override is set, the origin has
// several URLs, the toplevel is not usable or dir is not an absolute, existing
// directory. Such an error carries no identity.
func ResolveLaunch(ctx context.Context, dir string) (Identity, bool, error) {
	if err := validateDir(dir); err != nil {
		// git is never asked, so nothing is confirmed absent; the path stays out of the error.
		return Identity{}, false, fmt.Errorf("validating the launch directory: %w: it is not an absolute, existing directory", ErrOriginUnreadable)
	}
	return resolveOrigin(ctx, filepath.Clean(dir), true)
}

func resolveOrigin(ctx context.Context, key string, checkGitHub bool) (Identity, bool, error) {
	// Git location overrides can make even "git -C dir" read another checkout, so
	// a launch cannot tell which repository it would be tracking.
	if checkGitHub && (os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" || os.Getenv("GIT_COMMON_DIR") != "") {
		return Identity{}, false, unreadable("resolving git toplevel", key, "a GIT_DIR, GIT_WORK_TREE or GIT_COMMON_DIR override is set")
	}
	stdout, stderr, err := execGit(ctx, key, "rev-parse", "--show-toplevel")
	if err != nil {
		// Only the "(or any ..." spellings mean there is no repository; any other
		// wording is a repository git cannot reach.
		if gitAnswered(err, 128, stderr, "not a git repository (or any ") {
			return Identity{}, false, fmt.Errorf("resolving git toplevel of %s: %w", key, withStderr(err, stderr))
		}
		return Identity{}, false, fmt.Errorf("resolving git toplevel of %s: %w: %w", key, ErrOriginUnreadable, ExplainRootFailure(ctx, key, err, stderr))
	}
	toplevel := strings.TrimSpace(stdout)
	if !filepath.IsAbs(toplevel) {
		if checkGitHub {
			return Identity{}, false, unreadable("resolving git toplevel", key, "git reported no absolute path")
		}
		return Identity{}, false, fmt.Errorf("resolving git toplevel of %s: git reported %q, want an absolute path", key, toplevel)
	}
	// A checkout name can end in whitespace. The legacy trimmed path can
	// name a sibling, so it cannot establish a board match in that case.
	if checkGitHub && toplevel != strings.TrimSuffix(stdout, "\n") {
		return Identity{}, false, unreadable("resolving git toplevel", key, "the toplevel ends in whitespace")
	}

	// The remote URL is never echoed into an error: it may embed credentials.
	args := []string{"remote", "get-url"}
	if checkGitHub {
		args = append(args, "--all")
	}
	stdout, stderr, err = execGit(ctx, toplevel, append(args, "origin")...)
	if err != nil {
		if gitAnswered(err, 2, stderr, "") {
			return Identity{}, false, fmt.Errorf("reading the origin remote of %s: %w", toplevel, err)
		}
		// The cause is looked up from key: the reported toplevel may not exist.
		return Identity{}, false, fmt.Errorf("reading the origin remote of %s: %w: %w", toplevel, ErrOriginUnreadable, explainOriginFailure(ctx, key, err))
	}
	raw := strings.TrimSuffix(stdout, "\n")
	if checkGitHub {
		var multiple bool
		if raw, _, multiple = strings.Cut(raw, "\n"); multiple {
			return Identity{}, false, unreadable("reading the origin remote", toplevel, "the origin has more than one URL")
		}
	}
	owner, name, err := parseRemoteURL(strings.TrimSpace(raw))
	if err != nil {
		return Identity{}, false, fmt.Errorf("parsing the origin remote of %s: %w", toplevel, err)
	}

	id := Identity{Toplevel: toplevel, Repo: Repo{Owner: owner, Name: name}}
	return id, checkGitHub && githubOrigin(raw, id.Repo), nil
}

// githubOrigin requires the actual host and exactly the validated owner/name
// path. A host alias, an extra path prefix or github.com in userinfo cannot
// establish a match. The URL and any credentials stay local to the reader.
func githubOrigin(raw string, repo Repo) bool {
	if strings.ContainsAny(raw, "?#") || repo.Owner == "." || repo.Owner == ".." || repo.Name == "." || repo.Name == ".." {
		return false
	}
	var path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return false
		}
		switch u.Scheme + "://" + strings.ToLower(u.Host) {
		case "https://github.com", "https://github.com:443", "ssh://github.com", "ssh://github.com:22", "ssh://ssh.github.com:443":
		default:
			return false
		}
		path = strings.TrimPrefix(u.EscapedPath(), "/")
	} else {
		host, p, ok := strings.Cut(raw, ":")
		if !ok || (!strings.EqualFold(host, "git@github.com") && !strings.EqualFold(host, "github.com")) {
			return false
		}
		path = p
	}
	return strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git") == repo.Owner+"/"+repo.Name
}

// validateDir accepts only a non-empty absolute path, free of NUL and newline,
// that names an existing directory.
func validateDir(dir string) error {
	switch {
	case dir == "":
		return fmt.Errorf("repo dir is empty")
	case strings.ContainsAny(dir, "\x00\n"):
		return fmt.Errorf("repo dir %q contains a NUL or newline", dir)
	case !filepath.IsAbs(dir):
		return fmt.Errorf("repo dir %q must be an absolute path", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("repo dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("repo dir %s is not a directory", dir)
	}
	return nil
}

// parseRemoteURL extracts owner/name from a git remote URL. It dispatches by
// prefix (ssh://, https://, http://, else scp-style [user@]host:path), is
// host-agnostic, tolerates userinfo, a .git suffix and a trailing slash, and
// takes the last two path segments as owner/name, each of which must pass
// validRepoPart. Errors carry only a redacted form of the URL.
func parseRemoteURL(url string) (owner, name string, err error) {
	var path string
	switch {
	case strings.HasPrefix(url, "ssh://"), strings.HasPrefix(url, "https://"), strings.HasPrefix(url, "http://"):
		_, rest, _ := strings.Cut(url, "://")
		_, p, ok := strings.Cut(rest, "/")
		if !ok {
			return "", "", fmt.Errorf("no path in remote url %q", redactURL(url))
		}
		path = p
	default:
		_, p, ok := strings.Cut(url, ":")
		if !ok {
			return "", "", fmt.Errorf("unrecognized remote url %q", redactURL(url))
		}
		path = p
	}

	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.Trim(path, "/")
	segments := strings.Split(path, "/")
	if len(segments) < 2 {
		return "", "", fmt.Errorf("remote url %q has no owner/name path", redactURL(url))
	}
	owner, name = segments[len(segments)-2], segments[len(segments)-1]
	if owner == "" || name == "" {
		return "", "", fmt.Errorf("remote url %q has an empty owner or name", redactURL(url))
	}
	// A query string, fragment, stray userinfo or whitespace left in a segment
	// is not part of a repo name; rejecting it here keeps a secret that rode in
	// on such text out of every Identity (and the error says nothing of it).
	if !validRepoPart(owner) || !validRepoPart(name) {
		return "", "", fmt.Errorf("remote url %q has an invalid owner or name", redactURL(url))
	}
	return owner, name, nil
}

// redactURL masks credentials before a remote URL appears in error text:
// userinfo is everything before the last "@" of the authority (the text after
// an optional "://" up to the first "/", "?" or "#"; for scp-style
// "user:pass@host:path" the same rule applies), and a query string or fragment
// is masked wholesale. An "@" later in the path is not userinfo.
func redactURL(url string) string {
	scheme, rest := "", url
	if i := strings.Index(url, "://"); i != -1 {
		scheme, rest = url[:i+3], url[i+3:]
	}
	authEnd := strings.IndexAny(rest, "/?#")
	if authEnd == -1 {
		authEnd = len(rest)
	}
	if at := strings.LastIndex(rest[:authEnd], "@"); at != -1 {
		rest = "***" + rest[at:]
	}
	if i := strings.IndexAny(rest, "?#"); i != -1 {
		rest = rest[:i+1] + "***"
	}
	return scheme + rest
}
