package dispatch

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// -- test helpers --------------------------------------------------------

// genericConfig decodes a config.json file loosely enough to assert both the
// mutated dispatch.repos list and every other key survives round-tripping
// untouched.
type genericConfig struct {
	Agents       map[string]json.RawMessage `json:"agents"`
	DefaultAgent string                     `json:"defaultAgent"`
	Sandbox      *bool                      `json:"sandbox"`
	Dispatch     genericDispatch            `json:"dispatch"`
}

type genericDispatch struct {
	Repos          []RepoConfig `json:"repos"`
	ConcurrencyCap *int         `json:"concurrencyCap"`
}

func mustDecodeConfig(t *testing.T, path string) genericConfig {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var cfg genericConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("decoding %s: %v\ncontent:\n%s", path, err, data)
	}
	return cfg
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func reposContains(repos []RepoConfig, repo, dir string) bool {
	for _, r := range repos {
		if r.Repo == repo && r.Dir == dir {
			return true
		}
	}
	return false
}

// runGit runs `git -C dir <args>`, failing the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// initGitRemote creates a fresh git repo in a temp dir with the given origin
// remote URL and returns the repo directory.
func initGitRemote(t *testing.T, remoteURL string) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "remote", "add", "origin", remoteURL)
	return dir
}

// -- EnrollRepo -----------------------------------------------------------

func TestEnrollRepo_CreatesDispatchBlockInNewFile(t *testing.T) {
	tmpDir := t.TempDir()
	// Nested dir does not exist yet: exercises the MkdirAll(0700) path.
	path := filepath.Join(tmpDir, "nested", "config.json")
	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/path/to/repo"}

	changed, _, err := EnrollRepo(path, identity, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo: want changed=true for a brand-new file")
	}

	dirInfo, err := os.Stat(filepath.Join(tmpDir, "nested"))
	if err != nil {
		t.Fatalf("stat config dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("config dir perm = %o, want 0700", perm)
	}

	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("config file perm = %o, want 0600", perm)
	}

	// No leftover .tmp sibling after the atomic rename.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("reading dir: %v", err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Errorf("leftover tmp file: %s", e.Name())
		}
	}

	cfg := mustDecodeConfig(t, path)
	if !reposContains(cfg.Dispatch.Repos, identity.Repo, identity.Dir) {
		t.Errorf("dispatch.repos = %+v, want to contain %+v", cfg.Dispatch.Repos, identity)
	}
	if len(cfg.Dispatch.Repos) != 1 {
		t.Errorf("dispatch.repos = %+v, want exactly one entry", cfg.Dispatch.Repos)
	}

	// 2-space indent: at depth 1 "dispatch" is the sole top-level key.
	raw, _ := os.ReadFile(path)
	if !bytes.Contains(raw, []byte("\n  \"dispatch\": {\n")) {
		t.Errorf("expected 2-space-indented JSON, got:\n%s", raw)
	}
}

func TestEnrollRepo_PreservesUnknownTopLevelKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{
  "agents": {"claude": {"command": "claude"}},
  "defaultAgent": "claude",
  "sandbox": true,
  "dispatch": {"repos": []}
}`)

	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}
	changed, _, err := EnrollRepo(path, identity, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo: want changed=true")
	}

	cfg := mustDecodeConfig(t, path)
	if cfg.DefaultAgent != "claude" {
		t.Errorf("defaultAgent = %q, want %q", cfg.DefaultAgent, "claude")
	}
	if cfg.Sandbox == nil || !*cfg.Sandbox {
		t.Errorf("sandbox = %v, want true", cfg.Sandbox)
	}
	if _, ok := cfg.Agents["claude"]; !ok {
		t.Errorf("agents = %+v, want key %q preserved", cfg.Agents, "claude")
	}
	if !reposContains(cfg.Dispatch.Repos, identity.Repo, identity.Dir) {
		t.Errorf("dispatch.repos = %+v, want to contain %+v", cfg.Dispatch.Repos, identity)
	}
}

func TestEnrollRepo_PreservesUnknownDispatchKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{
  "dispatch": {
    "repos": [],
    "concurrencyCap": 7
  }
}`)

	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}
	changed, _, err := EnrollRepo(path, identity, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo: want changed=true")
	}

	cfg := mustDecodeConfig(t, path)
	if cfg.Dispatch.ConcurrencyCap == nil || *cfg.Dispatch.ConcurrencyCap != 7 {
		t.Errorf("dispatch.concurrencyCap = %v, want 7", cfg.Dispatch.ConcurrencyCap)
	}
	if !reposContains(cfg.Dispatch.Repos, identity.Repo, identity.Dir) {
		t.Errorf("dispatch.repos = %+v, want to contain %+v", cfg.Dispatch.Repos, identity)
	}
}

func TestEnrollRepo_IdempotentSameRepoDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}

	if changed, _, err := EnrollRepo(path, identity, ""); err != nil || !changed {
		t.Fatalf("first EnrollRepo: changed=%v err=%v", changed, err)
	}

	bytesBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}

	changed, _, err := EnrollRepo(path, identity, "")
	if err != nil {
		t.Fatalf("second EnrollRepo: %v", err)
	}
	if changed {
		t.Errorf("second EnrollRepo: want changed=false for identical repo+dir")
	}

	bytesAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}

	if !bytes.Equal(bytesBefore, bytesAfter) {
		t.Errorf("file bytes changed on a no-op enroll")
	}
	if !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Errorf("mtime changed on a no-op enroll: before=%v after=%v", statBefore.ModTime(), statAfter.ModTime())
	}
}

func TestEnrollRepo_UpdatesDirInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	repo := "owner/name"

	if changed, _, err := EnrollRepo(path, RepoIdentity{Repo: repo, Dir: "/dir/a"}, ""); err != nil || !changed {
		t.Fatalf("first EnrollRepo: changed=%v err=%v", changed, err)
	}

	changed, _, err := EnrollRepo(path, RepoIdentity{Repo: repo, Dir: "/dir/b"}, "")
	if err != nil {
		t.Fatalf("second EnrollRepo: %v", err)
	}
	if !changed {
		t.Errorf("second EnrollRepo: want changed=true when the dir differs")
	}

	cfg := mustDecodeConfig(t, path)
	if len(cfg.Dispatch.Repos) != 1 {
		t.Fatalf("dispatch.repos = %+v, want exactly one entry (updated in place)", cfg.Dispatch.Repos)
	}
	if cfg.Dispatch.Repos[0].Dir != "/dir/b" {
		t.Errorf("dispatch.repos[0].Dir = %q, want %q", cfg.Dispatch.Repos[0].Dir, "/dir/b")
	}
}

// -- EnrollRepo session (#933) --------------------------------------------

// TestEnrollRepo_NewEntryWithSession_SetsSessionAndReturnsEffective covers a
// brand-new entry enrolled with a non-empty --session: the entry round-trips
// with that session, and effective reports it.
func TestEnrollRepo_NewEntryWithSession_SetsSessionAndReturnsEffective(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}

	changed, effective, err := EnrollRepo(path, identity, "a-work")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo: want changed=true for a brand-new entry")
	}
	if effective != "a-work" {
		t.Errorf("effective = %q, want %q", effective, "a-work")
	}

	cfg := mustDecodeConfig(t, path)
	if len(cfg.Dispatch.Repos) != 1 {
		t.Fatalf("dispatch.repos = %+v, want exactly one entry", cfg.Dispatch.Repos)
	}
	if cfg.Dispatch.Repos[0].Repo != identity.Repo || cfg.Dispatch.Repos[0].Dir != identity.Dir {
		t.Errorf("dispatch.repos[0] = %+v, want repo=%q dir=%q", cfg.Dispatch.Repos[0], identity.Repo, identity.Dir)
	}
	if cfg.Dispatch.Repos[0].Session != "a-work" {
		t.Errorf("dispatch.repos[0].Session = %q, want %q", cfg.Dispatch.Repos[0].Session, "a-work")
	}
}

// TestEnrollRepo_ExistingEntryDifferentSession_UpdatesAndPreservesOtherKeys
// covers re-enrolling an existing entry with a different --session: the
// entry's session updates, effective reports the new value, and every other
// key -- the entry's repo/dir, the dispatch block's other keys
// (concurrencyCap), and unknown top-level keys -- survives (mirrors
// TestEnrollRepo_PreservesUnknownDispatchKeys / PreservesUnknownTopLevelKeys).
func TestEnrollRepo_ExistingEntryDifferentSession_UpdatesAndPreservesOtherKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{
  "agents": {"claude": {"command": "claude"}},
  "defaultAgent": "claude",
  "sandbox": true,
  "dispatch": {
    "repos": [{"repo": "owner/name", "dir": "/abs/dir", "session": "old-session"}],
    "concurrencyCap": 7
  }
}`)

	changed, effective, err := EnrollRepo(path, RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}, "new-session")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Errorf("changed = false, want true (session differs)")
	}
	if effective != "new-session" {
		t.Errorf("effective = %q, want %q", effective, "new-session")
	}

	cfg := mustDecodeConfig(t, path)
	if cfg.DefaultAgent != "claude" {
		t.Errorf("defaultAgent = %q, want %q", cfg.DefaultAgent, "claude")
	}
	if cfg.Sandbox == nil || !*cfg.Sandbox {
		t.Errorf("sandbox = %v, want true", cfg.Sandbox)
	}
	if _, ok := cfg.Agents["claude"]; !ok {
		t.Errorf("agents = %+v, want key %q preserved", cfg.Agents, "claude")
	}
	if cfg.Dispatch.ConcurrencyCap == nil || *cfg.Dispatch.ConcurrencyCap != 7 {
		t.Errorf("dispatch.concurrencyCap = %v, want 7", cfg.Dispatch.ConcurrencyCap)
	}
	if len(cfg.Dispatch.Repos) != 1 {
		t.Fatalf("dispatch.repos = %+v, want exactly one entry", cfg.Dispatch.Repos)
	}
	if cfg.Dispatch.Repos[0].Repo != "owner/name" || cfg.Dispatch.Repos[0].Dir != "/abs/dir" {
		t.Errorf("dispatch.repos[0] = %+v, want repo=%q dir=%q preserved", cfg.Dispatch.Repos[0], "owner/name", "/abs/dir")
	}
	if cfg.Dispatch.Repos[0].Session != "new-session" {
		t.Errorf("dispatch.repos[0].Session = %q, want %q", cfg.Dispatch.Repos[0].Session, "new-session")
	}
}

// TestEnrollRepo_EmptySessionPreservesExistingValue covers the "not
// provided; leave any existing value alone" contract: passing "" against an
// entry that already has a session must not change it, and must never write
// the file (an empty session always means "not provided", never "clear it").
func TestEnrollRepo_EmptySessionPreservesExistingValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"dispatch": {"repos": [{"repo": "owner/name", "dir": "/abs/dir", "session": "existing-session"}]}}`)

	bytesBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}

	changed, effective, err := EnrollRepo(path, RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if changed {
		t.Errorf("changed = true, want false (session not provided, dir unchanged)")
	}
	if effective != "existing-session" {
		t.Errorf("effective = %q, want %q (the preserved existing session)", effective, "existing-session")
	}

	bytesAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if !bytes.Equal(bytesBefore, bytesAfter) {
		t.Errorf("file bytes changed on an empty-session no-op enroll")
	}
	if !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Errorf("mtime changed on an empty-session no-op enroll: before=%v after=%v", statBefore.ModTime(), statAfter.ModTime())
	}
}

// TestEnrollRepo_SameSessionReenrolled_IsNoop covers re-passing the exact
// same session value already configured: no write, changed=false, effective
// reports that (unchanged) session.
func TestEnrollRepo_SameSessionReenrolled_IsNoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"dispatch": {"repos": [{"repo": "owner/name", "dir": "/abs/dir", "session": "same-session"}]}}`)

	bytesBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statBefore, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}

	changed, effective, err := EnrollRepo(path, RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}, "same-session")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if changed {
		t.Errorf("changed = true, want false (session re-passed is identical to the existing value)")
	}
	if effective != "same-session" {
		t.Errorf("effective = %q, want %q", effective, "same-session")
	}

	bytesAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading config: %v", err)
	}
	statAfter, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if !bytes.Equal(bytesBefore, bytesAfter) {
		t.Errorf("file bytes changed on a same-session no-op enroll")
	}
	if !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Errorf("mtime changed on a same-session no-op enroll: before=%v after=%v", statBefore.ModTime(), statAfter.ModTime())
	}
}

// TestEnrollRepo_SessionlessEntry_EmptySessionReturnsEmptyEffective covers
// the "must still warn even though nothing changed" AC's library-layer half:
// re-enrolling an entry that has no session configured, with no --session
// passed, must report effective=="" (that warning itself is a CLI-layer
// concern, tested in dispatch_test.go).
func TestEnrollRepo_SessionlessEntry_EmptySessionReturnsEmptyEffective(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"dispatch": {"repos": [{"repo": "owner/name", "dir": "/abs/dir"}]}}`)

	changed, effective, err := EnrollRepo(path, RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if changed {
		t.Errorf("changed = true, want false (dir unchanged, no session provided)")
	}
	if effective != "" {
		t.Errorf("effective = %q, want %q (no session configured, none provided)", effective, "")
	}
}

// -- UnenrollRepo -----------------------------------------------------------

func TestUnenrollRepo_RemovesMatchingEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "owner/a", Dir: "/dir/a"}, ""); err != nil {
		t.Fatalf("EnrollRepo a: %v", err)
	}
	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "owner/b", Dir: "/dir/b"}, ""); err != nil {
		t.Fatalf("EnrollRepo b: %v", err)
	}

	changed, err := UnenrollRepo(path, "owner/a")
	if err != nil {
		t.Fatalf("UnenrollRepo: %v", err)
	}
	if !changed {
		t.Errorf("UnenrollRepo: want changed=true")
	}

	cfg := mustDecodeConfig(t, path)
	if len(cfg.Dispatch.Repos) != 1 || cfg.Dispatch.Repos[0].Repo != "owner/b" {
		t.Errorf("dispatch.repos = %+v, want only owner/b left", cfg.Dispatch.Repos)
	}
}

func TestUnenrollRepo_NotEnrolledIsNoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "owner/a", Dir: "/dir/a"}, ""); err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}

	bytesBefore, _ := os.ReadFile(path)
	statBefore, _ := os.Stat(path)

	changed, err := UnenrollRepo(path, "owner/never-enrolled")
	if err != nil {
		t.Fatalf("UnenrollRepo: %v", err)
	}
	if changed {
		t.Errorf("UnenrollRepo: want changed=false for a repo that was never enrolled")
	}

	bytesAfter, _ := os.ReadFile(path)
	statAfter, _ := os.Stat(path)
	if !bytes.Equal(bytesBefore, bytesAfter) {
		t.Errorf("file bytes changed on a no-op unenroll")
	}
	if !statBefore.ModTime().Equal(statAfter.ModTime()) {
		t.Errorf("mtime changed on a no-op unenroll")
	}
}

func TestUnenrollRepo_MissingConfigFileIsNoop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")

	changed, err := UnenrollRepo(path, "owner/name")
	if err != nil {
		t.Fatalf("UnenrollRepo: want no error for a missing config file, got %v", err)
	}
	if changed {
		t.Errorf("UnenrollRepo: want changed=false for a missing config file")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("UnenrollRepo must not create a config file when none exists")
	}
}

// -- QueryEnrollment ----------------------------------------------------

func TestQueryEnrollment_Enrolled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}
	if _, _, err := EnrollRepo(path, identity, ""); err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}

	got, err := QueryEnrollment(path, identity.Repo)
	if err != nil {
		t.Fatalf("QueryEnrollment: %v", err)
	}
	want := RepoEnrollment{Repo: identity.Repo, Dir: identity.Dir, Enrolled: true}
	if got != want {
		t.Errorf("QueryEnrollment = %+v, want %+v", got, want)
	}
}

func TestQueryEnrollment_NotEnrolled(t *testing.T) {
	t.Run("file exists but repo absent", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "owner/other", Dir: "/dir/other"}, ""); err != nil {
			t.Fatalf("EnrollRepo: %v", err)
		}

		got, err := QueryEnrollment(path, "owner/name")
		if err != nil {
			t.Fatalf("QueryEnrollment: %v", err)
		}
		if got.Enrolled {
			t.Errorf("QueryEnrollment = %+v, want Enrolled=false", got)
		}
	})

	t.Run("missing config file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")

		got, err := QueryEnrollment(path, "owner/name")
		if err != nil {
			t.Fatalf("QueryEnrollment: want no error for a missing config file, got %v", err)
		}
		if got.Enrolled {
			t.Errorf("QueryEnrollment = %+v, want Enrolled=false for a missing config file", got)
		}
	})
}

// -- DetectRepoIdentity ---------------------------------------------------

func TestDetectRepoIdentity_URLForms(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"scp-style ssh with .git", "git@github.com:owner/name.git"},
		{"scp-style ssh without .git", "git@gitlab.example.com:owner/name"},
		{"https with .git", "https://github.com/owner/name.git"},
		{"https without .git", "https://gitlab.example.com/owner/name"},
		{"https with trailing slash", "https://github.com/owner/name/"},
		{"https with .git and trailing slash", "https://github.com/owner/name.git/"},
		{"https with user creds and .git", "https://user@github.com/owner/name.git"},
		{"https with user creds without .git", "https://user@gitlab.example.com/owner/name"},
		{"ssh:// scheme with .git", "ssh://git@github.com/owner/name.git"},
		{"ssh:// scheme without .git", "ssh://git@gitlab.example.com/owner/name"},
		{"ssh:// scheme with trailing slash", "ssh://git@github.com/owner/name/"},
		{"nested group path uses last two segments", "https://gitlab.example.com/group/subgroup/owner/name.git"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := initGitRemote(t, tt.url)

			id, err := DetectRepoIdentity(dir)
			if err != nil {
				t.Fatalf("DetectRepoIdentity(%q) [remote %q]: %v", dir, tt.url, err)
			}
			if id.Repo != "owner/name" {
				t.Errorf("Repo = %q, want %q", id.Repo, "owner/name")
			}

			wantDir, err := filepath.Abs(dir)
			if err != nil {
				t.Fatalf("filepath.Abs: %v", err)
			}
			if id.Dir != wantDir {
				t.Errorf("Dir = %q, want %q", id.Dir, wantDir)
			}
			if !filepath.IsAbs(id.Dir) {
				t.Errorf("Dir = %q, want an absolute path", id.Dir)
			}
		})
	}
}

func TestDetectRepoIdentity_Errors(t *testing.T) {
	t.Run("no .git dir", func(t *testing.T) {
		dir := t.TempDir() // no git init at all

		if _, err := DetectRepoIdentity(dir); err == nil {
			t.Errorf("DetectRepoIdentity: want error for a dir with no .git")
		}
	})

	t.Run("no origin remote", func(t *testing.T) {
		dir := t.TempDir()
		runGit(t, dir, "init")

		if _, err := DetectRepoIdentity(dir); err == nil {
			t.Errorf("DetectRepoIdentity: want error when no origin remote is configured")
		}
	})

	t.Run("unparseable remote", func(t *testing.T) {
		dir := initGitRemote(t, "not-a-valid-remote-url")

		if _, err := DetectRepoIdentity(dir); err == nil {
			t.Errorf("DetectRepoIdentity: want error for an unparseable remote URL")
		}
	})

	t.Run("remote with a single path segment", func(t *testing.T) {
		dir := initGitRemote(t, "https://github.com/justonesegment")

		if _, err := DetectRepoIdentity(dir); err == nil {
			t.Errorf("DetectRepoIdentity: want error when the remote has fewer than two path segments")
		}
	})
}

// -- writeRawConfig symlink-follow hardening -------------------------------

// TestEnrollRepo_DoesNotFollowPreplantedTmpSymlink guards against a
// symlink-follow attack on writeRawConfig's temp-file write: if an attacker
// (or another process) can write to the config directory, they could
// pre-plant a symlink at the historically predictable "config.json.tmp" path
// pointing at a sentinel file elsewhere. A vulnerable writeRawConfig that does
// os.WriteFile(path+".tmp", ...) would follow that symlink and clobber the
// sentinel. writeRawConfig must instead use a randomized temp name (e.g. via
// os.CreateTemp), so the pre-planted symlink is never touched and the real
// config write still lands at path.
func TestEnrollRepo_DoesNotFollowPreplantedTmpSymlink(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "cfg")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("mkdir configDir: %v", err)
	}

	sentinel := filepath.Join(base, "sentinel.txt")
	const sentinelContent = "do not touch me\n"
	if err := os.WriteFile(sentinel, []byte(sentinelContent), 0o600); err != nil {
		t.Fatalf("writing sentinel: %v", err)
	}

	path := filepath.Join(configDir, "config.json")
	// Pre-plant a symlink at the old, predictable ".tmp" path, pointing
	// outside the config directory at the sentinel file.
	if err := os.Symlink(sentinel, path+".tmp"); err != nil {
		t.Fatalf("symlinking predictable tmp path to sentinel: %v", err)
	}

	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}
	changed, _, err := EnrollRepo(path, identity, "")
	if err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo: want changed=true")
	}

	sentinelAfter, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatalf("reading sentinel after EnrollRepo: %v", err)
	}
	if string(sentinelAfter) != sentinelContent {
		t.Fatalf("sentinel content changed: want %q, got %q (writeRawConfig followed the pre-planted symlink)", sentinelContent, sentinelAfter)
	}

	cfg := mustDecodeConfig(t, path)
	if !reposContains(cfg.Dispatch.Repos, identity.Repo, identity.Dir) {
		t.Errorf("dispatch.repos = %+v, want to contain %+v", cfg.Dispatch.Repos, identity)
	}
}

// -- Empty-path parity ----------------------------------------------------

func TestEmptyPath_ResolvesDefaultConfigPath(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	wantPath := run.DefaultConfigPath()
	if wantPath == "" {
		t.Fatal("run.DefaultConfigPath() returned empty path with XDG_CONFIG_HOME set")
	}

	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/dir"}

	changed, _, err := EnrollRepo("", identity, "")
	if err != nil {
		t.Fatalf("EnrollRepo(\"\", ...): %v", err)
	}
	if !changed {
		t.Fatalf("EnrollRepo(\"\", ...): want changed=true")
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("EnrollRepo(\"\", ...) did not write to run.DefaultConfigPath() (%s): %v", wantPath, err)
	}

	got, err := QueryEnrollment("", identity.Repo)
	if err != nil {
		t.Fatalf("QueryEnrollment(\"\", ...): %v", err)
	}
	if !got.Enrolled {
		t.Errorf("QueryEnrollment(\"\", ...) = %+v, want Enrolled=true", got)
	}

	changed, err = UnenrollRepo("", identity.Repo)
	if err != nil {
		t.Fatalf("UnenrollRepo(\"\", ...): %v", err)
	}
	if !changed {
		t.Errorf("UnenrollRepo(\"\", ...): want changed=true")
	}
}

// -- #1385: per-repo filters survive every config write ----------------------------

// filterSeeds are the filters objects the persistence tests seed. The label with
// `&` pins the canonical form: cenci's own writer escapes it as \u0026 on the
// first write and keeps it stable on every later one.
var filterSeeds = map[string]string{
	"o/A": `{"milestones":[3,7],"labelsAll":["area:watch"],"labelsAny":["bug","enhancement"],"labelsNone":["manual-only","R&D"]}`,
	"o/B": `{"labelsAny":["docs"]}`,
}

// seedFilteredConfig writes a config in cenci's canonical written form: the
// repos are enrolled through EnrollRepo, then each entry's filters are added
// through a raw-map write (the way an operator's edit lands) and the file is
// rewritten by writeRawConfig, so the filters carry the exact bytes cenci's own
// writer produces. It returns the path and o/A's directory.
func seedFilteredConfig(t *testing.T) (path, dirA string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "config.json")
	dirA = t.TempDir()
	for _, id := range []RepoIdentity{{Repo: "o/A", Dir: dirA}, {Repo: "o/B", Dir: t.TempDir()}} {
		if _, _, err := EnrollRepo(path, id, "work"); err != nil {
			t.Fatalf("enrolling %s: %v", id.Repo, err)
		}
	}

	top, err := readRawConfig(path)
	if err != nil {
		t.Fatalf("reading seed config: %v", err)
	}
	dispatchRaw := map[string]json.RawMessage{}
	if err := json.Unmarshal(top["dispatch"], &dispatchRaw); err != nil {
		t.Fatalf("decoding dispatch block: %v", err)
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(dispatchRaw["repos"], &entries); err != nil {
		t.Fatalf("decoding repos: %v", err)
	}
	for _, entry := range entries {
		var repo string
		if err := json.Unmarshal(entry["repo"], &repo); err != nil {
			t.Fatalf("decoding repo name: %v", err)
		}
		entry["filters"] = json.RawMessage(filterSeeds[repo])
	}
	if dispatchRaw["repos"], err = json.Marshal(entries); err != nil {
		t.Fatal(err)
	}
	if top["dispatch"], err = json.Marshal(dispatchRaw); err != nil {
		t.Fatal(err)
	}
	if err := writeRawConfig(path, top); err != nil {
		t.Fatalf("writing seed config: %v", err)
	}
	return path, dirA
}

// filterBytesByRepo re-reads path and returns each enrolled repo's raw filters
// bytes exactly as stored in the file.
func filterBytesByRepo(t *testing.T, path string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, r := range mustDecodeConfig(t, path).Dispatch.Repos {
		got[r.Repo] = string(r.Filters)
	}
	return got
}

func TestEnrollRepoFilterBytesSurviveConfigOperations(t *testing.T) {
	ops := []struct {
		name    string
		do      func(t *testing.T, path, dirA string)
		removed string // repo the operation drops, if any
		verify  func(t *testing.T, path string)
	}{
		{
			name: "enroll a new repo",
			do: func(t *testing.T, path, _ string) {
				if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "o/C", Dir: t.TempDir()}, ""); err != nil {
					t.Fatalf("EnrollRepo: %v", err)
				}
			},
			verify: func(t *testing.T, path string) {
				if got, err := QueryEnrollment(path, "o/C"); err != nil || !got.Enrolled {
					t.Errorf("o/C enrollment = %+v, %v, want enrolled", got, err)
				}
			},
		},
		{
			name: "change dir and session of a filtered repo",
			do: func(t *testing.T, path, _ string) {
				if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "o/A", Dir: "/moved/repo"}, "other"); err != nil {
					t.Fatalf("EnrollRepo: %v", err)
				}
			},
			verify: func(t *testing.T, path string) {
				got, err := QueryEnrollment(path, "o/A")
				if err != nil || got.Dir != "/moved/repo" || got.Session != "other" {
					t.Errorf("o/A enrollment = %+v, %v, want the new dir and session", got, err)
				}
			},
		},
		{
			name:    "unenroll another repo",
			removed: "o/B",
			do: func(t *testing.T, path, _ string) {
				if changed, err := UnenrollRepo(path, "o/B"); err != nil || !changed {
					t.Fatalf("UnenrollRepo = %v, %v, want a change", changed, err)
				}
			},
		},
		{
			name: "loop toggle",
			do: func(t *testing.T, path, _ string) {
				if err := SetLoopEnabled(path, true); err != nil {
					t.Fatalf("SetLoopEnabled: %v", err)
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"loopEnabled": true`) },
		},
		{
			name: "plan-refined toggle",
			do: func(t *testing.T, path, _ string) {
				if err := SetPlanRefined(path, true); err != nil {
					t.Fatalf("SetPlanRefined: %v", err)
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"planRefined": true`) },
		},
		{
			name: "automerge toggle",
			do: func(t *testing.T, path, _ string) {
				if err := SetAutomergeEnabled(path, true); err != nil {
					t.Fatalf("SetAutomergeEnabled: %v", err)
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"enabled": true`) },
		},
		{
			name: "loop toggle off",
			do: func(t *testing.T, path, _ string) {
				for _, enabled := range []bool{true, false} {
					if err := SetLoopEnabled(path, enabled); err != nil {
						t.Fatalf("SetLoopEnabled(%v): %v", enabled, err)
					}
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"loopEnabled": false`) },
		},
		{
			name: "plan-refined toggle off",
			do: func(t *testing.T, path, _ string) {
				for _, enabled := range []bool{true, false} {
					if err := SetPlanRefined(path, enabled); err != nil {
						t.Fatalf("SetPlanRefined(%v): %v", enabled, err)
					}
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"planRefined": false`) },
		},
		{
			name: "automerge toggle off",
			do: func(t *testing.T, path, _ string) {
				for _, enabled := range []bool{true, false} {
					if err := SetAutomergeEnabled(path, enabled); err != nil {
						t.Fatalf("SetAutomergeEnabled(%v): %v", enabled, err)
					}
				}
			},
			verify: func(t *testing.T, path string) { requireFileContains(t, path, `"enabled": false`) },
		},
	}

	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			path, dirA := seedFilteredConfig(t)
			before := filterBytesByRepo(t, path)
			for repo := range filterSeeds {
				if before[repo] == "" {
					t.Fatalf("seed has no filters for %s: %v", repo, before)
				}
			}
			delete(before, op.removed)

			op.do(t, path, dirA)
			if op.verify != nil {
				op.verify(t, path)
			}

			after := filterBytesByRepo(t, path)
			for repo, want := range before {
				if after[repo] != want {
					t.Errorf("%s filters changed:\n before %s\n after  %s", repo, want, after[repo])
				}
			}
			if op.removed != "" {
				if _, still := after[op.removed]; still {
					t.Errorf("%s is still enrolled", op.removed)
				}
			}

			// The documented on-disk form: `&` in a label is stored escaped.
			requireFileContains(t, path, "R"+`\`+"u0026D")

			// The preserved bytes still load as the same restriction.
			cfg, err := LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig after %s: %v", op.name, err)
			}
			want := []int{3, 7}
			if got := FilterForRepo(cfg.Repos, "o/A").Milestones; !reflect.DeepEqual(got, want) {
				t.Errorf("o/A milestones after %s = %v, want %v", op.name, got, want)
			}
		})
	}
}

// TestEnrollRepo_KeepsOtherReposStopQuestions covers #1630's write-back
// round-trip: enrolling a second repo rewrites the dispatch block through
// RepoConfig, and the first repo's `stopQuestions` bytes must survive it, while
// a repo that never set the key gains none.
func TestEnrollRepo_KeepsOtherReposStopQuestions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"dispatch":{"repos":[{"repo":"o/A","dir":"/a","session":"work","stopQuestions":"pane"},{"repo":"o/B","dir":"/b","session":"work"}]}}`)

	if _, _, err := EnrollRepo(path, RepoIdentity{Repo: "o/C", Dir: t.TempDir()}, "work"); err != nil {
		t.Fatalf("EnrollRepo: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top struct {
		Dispatch struct {
			Repos []map[string]json.RawMessage `json:"repos"`
		} `json:"dispatch"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("decoding %s: %v\n%s", path, err, data)
	}
	got := map[string]string{}
	for _, entry := range top.Dispatch.Repos {
		var repo string
		if err := json.Unmarshal(entry["repo"], &repo); err != nil {
			t.Fatalf("decoding repo name: %v", err)
		}
		got[repo] = string(entry["stopQuestions"])
	}
	want := map[string]string{"o/A": `"pane"`, "o/B": "", "o/C": ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stopQuestions bytes by repo after enrolling o/C = %v, want %v", got, want)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig after enroll: %v", err)
	}
	if got := cfg.Repos[0].StopQuestions; got != "pane" {
		t.Errorf("o/A StopQuestions after enroll = %q, want pane", got)
	}
}

func requireFileContains(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(want)) {
		t.Errorf("%s lacks %q:\n%s", path, want, data)
	}
}

// -- zero-byte config -----------------------------------------------------

// A zero-byte config.json (for example a truncated write or `touch`) is an
// empty config, not a parse error: every raw-config writer and reader treats
// it like a missing file and rewrites it into valid JSON.
func TestRawConfigTreatsZeroByteFileAsEmpty(t *testing.T) {
	identity := RepoIdentity{Repo: "owner/name", Dir: "/abs/repo"}
	writers := map[string]func(path string) error{
		"EnrollRepo": func(path string) error {
			_, _, err := EnrollRepo(path, identity, "work")
			return err
		},
		"SetLoopEnabled":      func(path string) error { return SetLoopEnabled(path, true) },
		"SetPlanRefined":      func(path string) error { return SetPlanRefined(path, true) },
		"SetAutomergeEnabled": func(path string) error { return SetAutomergeEnabled(path, true) },
		"PreviewSetup+Apply": func(path string) error {
			plan, err := PreviewSetup(path, SetupChoices{Identity: identity, Decline: true})
			if err != nil {
				return err
			}
			return plan.Apply()
		},
	}
	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, path, "")
			if err := write(path); err != nil {
				t.Fatalf("%s over a zero-byte config: %v", name, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(data, &top); err != nil {
				t.Fatalf("config is not valid JSON after %s: %v\n%s", name, err, data)
			}
		})
	}

	// Nothing is enrolled, so UnenrollRepo is a no-op rather than a rewrite.
	readers := map[string]func(path string) error{
		"UnenrollRepo":          func(path string) error { _, err := UnenrollRepo(path, "owner/name"); return err },
		"QueryEnrollment":       func(path string) error { _, err := QueryEnrollment(path, "owner/name"); return err },
		"QueryPlanRefined":      func(path string) error { _, err := QueryPlanRefined(path); return err },
		"QueryAutomergeEnabled": func(path string) error { _, err := QueryAutomergeEnabled(path); return err },
		"Onboarding":            func(path string) error { _, err := Onboarding(path, "owner/name"); return err },
	}
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, path, "")
			if err := read(path); err != nil {
				t.Fatalf("%s over a zero-byte config: %v", name, err)
			}
		})
	}
}

func TestEnrollRepo_OverZeroByteConfigEnrolls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, "")
	changed, _, err := EnrollRepo(path, RepoIdentity{Repo: "owner/name", Dir: "/abs/repo"}, "work")
	if err != nil || !changed {
		t.Fatalf("EnrollRepo = %v, %v", changed, err)
	}
	if cfg := mustDecodeConfig(t, path); !reposContains(cfg.Dispatch.Repos, "owner/name", "/abs/repo") {
		t.Fatalf("repo not enrolled: %+v", cfg.Dispatch.Repos)
	}
}
