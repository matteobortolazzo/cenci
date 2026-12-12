package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
)

// repoSessionAt's unresolvable-directory notes (#1710), driven directly because the
// black-box harness cannot make the process's own working directory unreadable.
// A note is printed only for an eligible repo (a session other than `cenci`, a
// mode that is not legacy, no work hold) with a recorded dir.
func TestRepoSessionAtNotesUnresolvableDirectories(t *testing.T) {
	prOnly := json.RawMessage(`"pr-only"`)
	off := json.RawMessage(`"off"`)
	const noteStart = "cenci up: note: cannot resolve the checkout directory for "

	t.Run("the working directory cannot be resolved", func(t *testing.T) {
		cwd := filepath.Join(t.TempDir(), "gone")
		dir := t.TempDir()
		tests := []struct {
			name  string
			repos []dispatch.RepoConfig
			want  []string // the repo list each note names, one entry per expected line
		}{
			{"one eligible repo", []dispatch.RepoConfig{{Repo: "o/a", Dir: dir, Session: "work", Mode: prOnly}}, []string{"o/a"}},
			{"two eligible repos share one note", []dispatch.RepoConfig{
				{Repo: "o/a", Dir: dir, Session: "work", Mode: prOnly},
				{Repo: "o/b", Dir: dir, Session: "other", Mode: prOnly},
			}, []string{"o/a, o/b"}},
			{"only ineligible repos", []dispatch.RepoConfig{
				{Repo: "o/legacy", Dir: dir, Session: "work"},
				{Repo: "o/off", Dir: dir, Session: "work", Mode: off},
				{Repo: "o/blank", Dir: dir, Session: " ", Mode: prOnly},
				{Repo: "o/cenci", Dir: dir, Session: "cenci", Mode: prOnly},
			}, nil},
			{"an eligible repo with no dir", []dispatch.RepoConfig{{Repo: "o/a", Session: "work", Mode: prOnly}}, nil},
			{"an ineligible repo does not join an eligible one's note", []dispatch.RepoConfig{
				{Repo: "o/legacy", Dir: dir, Session: "work"},
				{Repo: "o/a", Dir: dir, Session: "work", Mode: prOnly},
			}, []string{"o/a"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var buf bytes.Buffer

				repo, session := repoSessionAt(dispatch.Config{Repos: tt.repos}, cwd, &buf)

				if repo != "" || session != "" {
					t.Errorf("repoSessionAt = (%q, %q), want no session for an unresolvable cwd", repo, session)
				}
				assertNotes(t, buf.String(), noteStart, tt.want)
			})
		}
	})

	t.Run("a recorded checkout directory cannot be resolved", func(t *testing.T) {
		cwd := t.TempDir()
		gone := func(name string) string { return filepath.Join(t.TempDir(), name) }
		tests := []struct {
			name  string
			repos []dispatch.RepoConfig
			want  []string
		}{
			{"one eligible repo", []dispatch.RepoConfig{{Repo: "o/a", Dir: gone("a"), Session: "work", Mode: prOnly}}, []string{"o/a"}},
			{"two eligible repos note once each", []dispatch.RepoConfig{
				{Repo: "o/a", Dir: gone("a"), Session: "work", Mode: prOnly},
				{Repo: "o/b", Dir: gone("b"), Session: "other", Mode: prOnly},
			}, []string{"o/a", "o/b"}},
			{"ineligible repos stay silent", []dispatch.RepoConfig{
				{Repo: "o/legacy", Dir: gone("legacy"), Session: "work"},
				{Repo: "o/off", Dir: gone("off"), Session: "work", Mode: off},
				{Repo: "o/cenci", Dir: gone("cenci"), Session: "cenci", Mode: prOnly},
			}, nil},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var buf bytes.Buffer

				repo, session := repoSessionAt(dispatch.Config{Repos: tt.repos}, cwd, &buf)

				if repo != "" || session != "" {
					t.Errorf("repoSessionAt = (%q, %q), want no session: the cwd is in no resolvable checkout", repo, session)
				}
				assertNotes(t, buf.String(), noteStart, tt.want)
			})
		}
	})
}

// assertNotes checks that out holds exactly one note line per entry of want, in
// order, each naming that repo list and carrying a non-empty error.
func assertNotes(t *testing.T, out, noteStart string, want []string) {
	t.Helper()
	if len(want) == 0 {
		if out != "" {
			t.Errorf("stderr = %q, want silence", out)
		}
		return
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("stderr has %d lines, want %d:\n%s", len(lines), len(want), out)
	}
	for i, repos := range want {
		prefix := noteStart + repos + ": "
		if !strings.HasPrefix(lines[i], prefix) || len(lines[i]) == len(prefix) {
			t.Errorf("line %d = %q, want a note starting %q followed by the error", i+1, lines[i], prefix)
		}
	}
}
