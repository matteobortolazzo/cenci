package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// RepoIdentity is a resolved (owner/name, absolute dir) pair for a git
// repository, as detected from its "origin" remote.
type RepoIdentity struct {
	Repo string // "owner/name"
	Dir  string // absolute path
}

// RepoEnrollment is the answer to "is this repo enrolled in dispatch, and
// with which dir and session". Session is always empty when Enrolled is
// false (#927): an unenrolled repo has no configured session to report.
type RepoEnrollment struct {
	Repo     string `json:"repo"`
	Dir      string `json:"dir"`
	Enrolled bool   `json:"enrolled"`
	Session  string `json:"session"`
}

// DetectRepoIdentity resolves owner/name from dir's git remote "origin" and
// returns dir as an absolute path.
func DetectRepoIdentity(dir string) (RepoIdentity, error) {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return RepoIdentity{}, fmt.Errorf("%s is not a git repository: no .git directory", dir)
		}
		return RepoIdentity{}, fmt.Errorf("checking for .git in %s: %w", dir, err)
	}

	// Bounded like the resolver's other git calls: the planning policy read
	// runs this inside the pipeline state lock.
	ctx, cancel := context.WithTimeout(context.Background(), sensitiveExemptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "remote", "get-url", "origin")
	cmd.WaitDelay = gitCallWaitDelay
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded || errors.Is(err, exec.ErrWaitDelay) {
			err = errors.Join(err, context.DeadlineExceeded)
		}
		return RepoIdentity{}, fmt.Errorf("getting origin remote url for %s: %w", dir, err)
	}
	url := strings.TrimSpace(string(out))

	owner, name, err := parseRemoteURL(url)
	if err != nil {
		return RepoIdentity{}, fmt.Errorf("parsing origin remote url %q: %w", redactURL(url), err)
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return RepoIdentity{}, fmt.Errorf("resolving absolute path for %s: %w", dir, err)
	}

	return RepoIdentity{Repo: owner + "/" + name, Dir: absDir}, nil
}

// parseRemoteURL extracts owner/name from a git remote URL. It dispatches by
// prefix (ssh://, https:// / http://, else scp-style user@host:path), is
// host-agnostic, and tolerates optional user@ creds, .git suffix, and a
// trailing slash. It strictly requires the last two path segments to form
// owner/name.
func parseRemoteURL(url string) (owner, name string, err error) {
	var path string
	switch {
	case strings.HasPrefix(url, "ssh://"), strings.HasPrefix(url, "https://"), strings.HasPrefix(url, "http://"):
		_, rest, _ := strings.Cut(url, "://")
		_, p, ok := strings.Cut(rest, "/")
		if !ok {
			return "", "", fmt.Errorf("no path in url %q", redactURL(url))
		}
		path = p
	default:
		// scp-style: [user@]host:path
		_, p, ok := strings.Cut(url, ":")
		if !ok {
			return "", "", fmt.Errorf("unrecognized remote url %q", redactURL(url))
		}
		path = p
	}

	path = strings.TrimSuffix(path, "/")
	path = strings.TrimSuffix(path, ".git")
	path = strings.Trim(path, "/")
	if path == "" {
		return "", "", fmt.Errorf("empty path in remote url %q", redactURL(url))
	}

	segments := strings.Split(path, "/")
	if len(segments) < 2 {
		return "", "", fmt.Errorf("remote url %q has fewer than two path segments", redactURL(url))
	}
	owner = segments[len(segments)-2]
	name = segments[len(segments)-1]
	if owner == "" || name == "" {
		return "", "", fmt.Errorf("remote url %q has an empty owner or name segment", redactURL(url))
	}
	return owner, name, nil
}

// redactURL masks embedded userinfo (e.g. a token or password in
// "https://user:pass@host/..." or scp-style "user@host:path") before a
// remote URL is included in error text, so credentials never leak into logs.
func redactURL(url string) string {
	at := strings.Index(url, "@")
	if at == -1 {
		return url
	}
	if start := strings.LastIndexAny(url[:at], "/:"); start != -1 {
		return url[:start+1] + "***" + url[at:]
	}
	return "***" + url[at:]
}

// EnrollRepo idempotently adds (or updates the dir and/or session of)
// identity in dispatch.repos, preserving every other key verbatim. An empty
// path resolves run.DefaultConfigPath().
//
// session, when non-empty, sets or updates the entry's tmux session (#933);
// an empty session means "not provided; leave any existing value alone" --
// the CLI layer rejects empty/whitespace --session before ever calling in,
// so an empty string here can never mean "clear it". effective reports the
// entry's resulting session value (computed before the idempotent-no-write
// early return, so it is accurate even when nothing changed and the caller
// still needs it to decide whether to warn).
func EnrollRepo(path string, identity RepoIdentity, session string) (changed bool, effective string, err error) {
	session = strings.TrimSpace(session)
	path, err = resolveConfigPath(path)
	if err != nil {
		return false, "", err
	}

	top, before, err := editRawConfig(path)
	if err != nil {
		return false, "", err
	}
	dispatchRaw, repos, err := loadRepos(top)
	if err != nil {
		return false, "", err
	}

	entries, err := rawRepos(dispatchRaw)
	if err != nil {
		return false, "", err
	}
	found := false
	for i, r := range repos {
		if r.Repo != identity.Repo {
			continue
		}
		found = true
		entry := map[string]json.RawMessage{}
		if err := json.Unmarshal(entries[i], &entry); err != nil {
			return false, "", err
		}
		if r.Dir != identity.Dir {
			entry["dir"], _ = json.Marshal(identity.Dir)
			changed = true
		}
		effective = strings.TrimSpace(r.Session)
		if session != "" && session != r.Session {
			entry["session"], _ = json.Marshal(session)
			effective = session
			changed = true
		}
		if changed {
			entries[i], _ = json.Marshal(entry)
		}
		break
	}
	if !found {
		entry := map[string]json.RawMessage{}
		entry["repo"], _ = json.Marshal(identity.Repo)
		entry["dir"], _ = json.Marshal(identity.Dir)
		entry["session"], _ = json.Marshal(session)
		raw, _ := json.Marshal(entry)
		entries = append(entries, raw)
		effective = session
		changed = true
	}
	if !changed {
		return false, effective, nil
	}

	if err := storeRepos(dispatchRaw, entries, top); err != nil {
		return false, "", err
	}
	if err := commitConfig(path, top, before, true); err != nil {
		return false, "", err
	}
	return true, effective, nil
}

// UnenrollRepo idempotently removes repo from dispatch.repos. An empty path
// resolves run.DefaultConfigPath().
func UnenrollRepo(path string, repo string) (changed bool, err error) {
	path, err = resolveConfigPath(path)
	if err != nil {
		return false, err
	}

	top, before, err := editRawConfig(path)
	if err != nil {
		return false, err
	}
	dispatchRaw, repos, err := loadRepos(top)
	if err != nil {
		return false, err
	}

	entries, err := rawRepos(dispatchRaw)
	if err != nil {
		return false, err
	}
	newRepos := entries[:0]
	for i, r := range repos {
		if r.Repo == repo {
			changed = true
			continue
		}
		newRepos = append(newRepos, entries[i])
	}
	if !changed {
		return false, nil
	}

	if err := storeRepos(dispatchRaw, newRepos, top); err != nil {
		return false, err
	}
	if err := commitConfig(path, top, before, true); err != nil {
		return false, err
	}
	return true, nil
}

// QueryEnrollment reports whether repo is enrolled in dispatch.repos and, if
// so, its configured dir and session. An empty path resolves
// run.DefaultConfigPath().
func QueryEnrollment(path string, repo string) (RepoEnrollment, error) {
	path, err := resolveConfigPath(path)
	if err != nil {
		return RepoEnrollment{}, err
	}

	top, err := readRawConfig(path)
	if err != nil {
		return RepoEnrollment{}, err
	}
	_, repos, err := loadRepos(top)
	if err != nil {
		return RepoEnrollment{}, err
	}

	for _, r := range repos {
		if r.Repo == repo {
			return RepoEnrollment{Repo: r.Repo, Dir: r.Dir, Enrolled: true, Session: strings.TrimSpace(r.Session)}, nil
		}
	}
	return RepoEnrollment{Repo: repo, Enrolled: false}, nil
}

// ResolveConfigPath is resolveConfigPath's exported wrapper (#927), so a CLI
// caller (dispatch_cmd.go's combined "no tmux session set" warning) can name
// the exact config path EnrollRepo/LoadConfig resolved and wrote to, rather
// than re-deriving the XDG default itself and risking it diverging from
// --config.
func ResolveConfigPath(path string) (string, error) {
	return resolveConfigPath(path)
}

// resolveConfigPath resolves an empty path via run.DefaultConfigPath(),
// erroring out rather than falling back to a bare relative path when no
// default can be resolved either.
func resolveConfigPath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	path = run.DefaultConfigPath()
	if path == "" {
		return "", fmt.Errorf("no config path given and no default config path could be resolved")
	}
	return path, nil
}

// readRawConfig reads path into a top-level map[string]json.RawMessage, so
// that keys this package doesn't understand are preserved verbatim on
// write-back. A missing file yields an empty map, not an error.
func readRawConfig(path string) (map[string]json.RawMessage, error) {
	data, err := config.ReadFleet(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]json.RawMessage{}, nil
		}
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	top := map[string]json.RawMessage{}
	// A zero-byte file is an empty config, as before the fleet read bound.
	// Whitespace-only content stays a parse error, as it always was.
	if len(data) == 0 {
		return top, nil
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if top == nil {
		return nil, fmt.Errorf("config must be an object")
	}
	return top, nil
}

// writeRawConfig writes top to path atomically: a randomized-name temp file
// is written at 0600 in the same directory then renamed over the final path;
// the randomized name (via os.CreateTemp) prevents a pre-planted symlink at a
// predictable path from being followed. Missing parent directories are
// created at 0700.
func writeRawConfig(path string, top map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	// Never publish a profile that the dispatch or babysit reader will deny.
	if len(data) > config.MaxFleetBytes {
		return errors.New("updated config exceeds the fleet config size bound")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config dir %s: %w", dir, err)
	}

	base := filepath.Base(path)
	tmp, err := os.CreateTemp(dir, base+".*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp config in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing temp config %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temp config %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming temp config %s to %s: %w", tmpPath, path, err)
	}
	return nil
}

// loadRepos decodes the "dispatch" block of top (if present) into a raw map
// so unknown dispatch keys survive round-tripping, plus the typed
// dispatch.repos list.
func loadRepos(top map[string]json.RawMessage) (dispatchRaw map[string]json.RawMessage, repos []RepoConfig, err error) {
	dispatchRaw = map[string]json.RawMessage{}
	if raw, ok := top["dispatch"]; ok {
		if err := json.Unmarshal(raw, &dispatchRaw); err != nil {
			return nil, nil, fmt.Errorf("parsing dispatch block: %w", err)
		}
	}
	if raw, ok := dispatchRaw["repos"]; ok {
		if err := json.Unmarshal(raw, &repos); err != nil {
			return nil, nil, fmt.Errorf("parsing dispatch.repos: %w", err)
		}
	}
	return dispatchRaw, repos, nil
}

// storeRepos re-marshals repos into dispatchRaw["repos"] and dispatchRaw back
// into top["dispatch"], leaving every other key in both maps untouched.
func storeRepos(dispatchRaw map[string]json.RawMessage, repos []json.RawMessage, top map[string]json.RawMessage) error {
	reposRaw, err := json.Marshal(repos)
	if err != nil {
		return fmt.Errorf("marshaling repos: %w", err)
	}
	if dispatchRaw == nil {
		dispatchRaw = map[string]json.RawMessage{}
	}
	dispatchRaw["repos"] = reposRaw

	dispatchBlockRaw, err := json.Marshal(dispatchRaw)
	if err != nil {
		return fmt.Errorf("marshaling dispatch block: %w", err)
	}
	top["dispatch"] = dispatchBlockRaw
	return nil
}

func rawRepos(block map[string]json.RawMessage) ([]json.RawMessage, error) {
	var entries []json.RawMessage
	if raw, ok := block["repos"]; ok {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if len(entry) == 0 || entry[0] != '{' {
				return nil, fmt.Errorf("repo entry must be an object")
			}
		}
	}
	return entries, nil
}

// editRawConfig snapshots the input for an optimistic read-modify-write.
func editRawConfig(path string) (map[string]json.RawMessage, []byte, error) {
	top, err := readRawConfig(path)
	if err != nil {
		return nil, nil, err
	}
	before, err := json.Marshal(top)
	return top, before, err
}

// All dispatch CLI writers take the same short-lived directory lock for
// compare-and-publish. A stale writer must retry with the user's new state.
func commitConfig(path string, top map[string]json.RawMessage, before []byte, changed bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("config is busy; rerun the command: %w", err)
	}
	_, current, err := editRawConfig(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, before) {
		return errors.New("config changed since preview or read; rerun the command")
	}
	if !changed {
		return nil
	}
	return writeRawConfig(path, top)
}
