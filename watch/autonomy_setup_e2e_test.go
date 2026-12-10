package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

// autonomySetupE2E extends the shared autonomy fixture for black-box
// `cenci autonomy setup` runs: a stateful logging tmux fake (cenciUpFakeTmux), a
// live events listener so no daemon is ever spawned (watch/docs/test-isolation.md),
// a present tmux.conf and a personal-server $TMUX in the environment.
type autonomySetupE2E struct {
	*autonomyE2E
	// cenciSocket is the readiness probe's one allowed socketed target:
	// <resolved TMUX_TMPDIR>/tmux-<uid>/cenci.
	cenciSocket string
}

func newAutonomySetupE2E(t *testing.T) *autonomySetupE2E {
	t.Helper()
	e := newAutonomyE2E(t)

	resolved, err := filepath.EvalSymlinks(e.private)
	if err != nil {
		t.Fatalf("resolve TMUX_TMPDIR: %v", err)
	}
	t.Setenv("TMUX_TMPDIR", resolved)
	trusted := filepath.Join(resolved, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.MkdirAll(trusted, 0o700); err != nil {
		t.Fatal(err)
	}

	// A live events listener keeps daemon.EnsureRunningWithEnv a no-op.
	listener, err := net.Listen("unix", ipc.DefaultEventSocketPath())
	if err != nil {
		t.Fatalf("listen events socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	state := t.TempDir()
	e.fake("tmux", strings.TrimPrefix(fmt.Sprintf(cenciUpFakeTmux, exectest.ShellQuote(state)), "#!/bin/sh\n"))
	e.write(filepath.Join(e.private, "config", "cenci", "tmux.conf"), "# fake tmux config\n", 0o600)

	t.Setenv("TMUX", fmt.Sprintf("/tmp/tmux-%d/default,123,0", os.Getuid()))
	t.Setenv("TMUX_PANE", "%1")
	t.Setenv("CENCI_SANDBOX", "")
	return &autonomySetupE2E{autonomyE2E: e, cenciSocket: filepath.Join(trusted, "cenci")}
}

// setup runs `cenci autonomy setup <args>` in the checkout, bounded at 20s, after
// emptying every fake's log (the fixture's own git calls are logged too).
func (s *autonomySetupE2E) setup(args ...string) (stdout, stderr string, code int) {
	s.t.Helper()
	s.truncateLogs()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, append([]string{"autonomy", "setup"}, args...)...)
	cmd.Dir = s.dir
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		s.t.Fatalf("setup %v: %v\nstderr: %s", args, err, &errOut)
	}
	return out.String(), errOut.String(), code
}

// head is `git rev-parse HEAD`, read through the absolute real git so the logging
// fake never records it.
func (s *autonomySetupE2E) head() string {
	s.t.Helper()
	out, err := exec.Command(s.realGit, "-C", s.dir, "rev-parse", "HEAD").Output()
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func (s *autonomySetupE2E) readFile(path string) string {
	s.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(data)
}

func logLines(log string) []string {
	var lines []string
	for _, line := range strings.Split(log, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// mutatingGhCall reports whether one logged gh argv line writes to GitHub.
func mutatingGhCall(line string) bool {
	fields := strings.Fields(line)
	for i, field := range fields {
		next := ""
		if i+1 < len(fields) {
			next = fields[i+1]
		}
		switch {
		case field == "pr" && (next == "create" || next == "merge"),
			field == "issue" && next == "edit",
			field == "label" && i == 0,
			(field == "-X" || field == "--method") && isWriteMethod(next),
			strings.HasPrefix(field, "-X") && isWriteMethod(strings.TrimPrefix(field, "-X")),
			strings.HasPrefix(field, "--method=") && isWriteMethod(strings.TrimPrefix(field, "--method=")):
			return true
		}
	}
	return false
}

func isWriteMethod(method string) bool {
	switch strings.ToUpper(method) {
	case "POST", "PATCH", "PUT", "DELETE":
		return true
	}
	return false
}

func TestAutonomySetupE2E(t *testing.T) {
	t.Run("pr-only start issues only cenci-server tmux calls and never attaches", func(t *testing.T) {
		s := newAutonomySetupE2E(t)

		stdout, stderr, code := s.setup("--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes")

		if code != 0 {
			t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if !containsLine(strings.Split(stdout, "\n"), "applied: start session and daemon") {
			t.Errorf("session start was not applied:\n%s", stdout)
		}
		probe := fmt.Sprintf("-S %s has-session -t =cenci", s.cenciSocket)
		calls := logLines(s.readLog("tmux"))
		started := false
		for _, call := range calls {
			switch {
			case strings.HasPrefix(call, "-L cenci "):
				started = true
			case call == probe:
			default:
				t.Errorf("tmux call is neither -L cenci nor the readiness probe %q: %s", probe, call)
			}
			for _, field := range strings.Fields(call) {
				if field == "attach-session" || field == "attach" || field == "switch-client" {
					t.Errorf("tmux call attaches or switches a client: %s", call)
				}
			}
		}
		if !started {
			t.Errorf("no -L cenci call: the start wiring never reached tmux\n%v", calls)
		}
	})

	t.Run("eligible-automerge without repo policy names the repo change and mutates nothing", func(t *testing.T) {
		s := newAutonomySetupE2E(t)
		s.writePolicy(`{"planning":{"autonomy":"interactive"}}`)
		s.commit()
		policyPath := filepath.Join(s.policyDir, "config.json")
		policyBefore, headBefore := s.readFile(policyPath), s.head()

		stdout, stderr, code := s.setup("--mode", "eligible-automerge", "--agent", "claude", "--capacity", "1", "--yes")

		var prerequisites []string
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, "prerequisite:") {
				prerequisites = append(prerequisites, line)
			}
		}
		const action = "create a feature worktree, edit .cenci/config.json, then open a PR for review and merge to the default branch"
		want := []string{
			"prerequisite: repo change required (planning.autonomy): " + action,
			"prerequisite: repo change required (automerge): " + action,
		}
		if strings.Join(prerequisites, "\n") != strings.Join(want, "\n") {
			t.Errorf("prerequisite lines = %q, want exactly %q (exit %d)\nstdout: %s\nstderr: %s", prerequisites, want, code, stdout, stderr)
		}
		for _, line := range logLines(s.readLog("gh")) {
			if mutatingGhCall(line) {
				t.Errorf("setup made a mutating gh call: %s", line)
			}
		}
		for _, line := range logLines(s.readLog("git")) {
			for _, field := range strings.Fields(line) {
				switch field {
				case "commit", "push", "merge", "checkout":
					t.Errorf("setup ran a mutating git call: %s", line)
				}
			}
		}
		if got := s.readFile(policyPath); got != policyBefore {
			t.Errorf("committed .cenci/config.json changed:\nbefore %s\nafter  %s", policyBefore, got)
		}
		if got := s.head(); got != headBefore {
			t.Errorf("HEAD moved from %s to %s", headBefore, got)
		}
	})

	t.Run("mutating gh detector flags writes and passes reads", func(t *testing.T) {
		for line, want := range map[string]bool{
			"pr create --title x":                  true,
			"pr merge 3 --squash":                  true,
			"issue edit 4 --add-label y":           true,
			"label create z":                       true,
			"api -X PATCH repos/o/r/issues/1":      true,
			"api --method=DELETE repos/o/r":        true,
			"api -XPUT repos/o/r":                  true,
			"api repos/test/repo":                  false,
			"auth status":                          false,
			"issue list --label Working --json id": false,
			"pr view 3 --json state":               false,
		} {
			if got := mutatingGhCall(line); got != want {
				t.Errorf("mutatingGhCall(%q) = %t, want %t", line, got, want)
			}
		}
	})

	t.Run("unauthenticated gh still writes the local choices and reports the auth hold", func(t *testing.T) {
		s := newAutonomySetupE2E(t)
		s.fake("gh", "case \"$1\" in\n auth) exit 1;;\n *) exit 2;;\nesac")

		stdout, stderr, code := s.setup("--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes")

		if !containsLine(strings.Split(stdout, "\n"), "mode: not ready (gh auth)") {
			t.Errorf("no `mode: not ready (gh auth)` line (exit %d)\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		var cfg struct {
			Dispatch struct {
				Repos []struct{ Repo, Mode string }
			}
		}
		if err := json.Unmarshal([]byte(s.readFile(s.config)), &cfg); err != nil {
			t.Fatalf("user config unreadable after setup: %v", err)
		}
		if len(cfg.Dispatch.Repos) != 1 || cfg.Dispatch.Repos[0].Repo != "test/repo" || cfg.Dispatch.Repos[0].Mode != "pr-only" {
			t.Errorf("dispatch.repos = %+v, want test/repo in pr-only mode", cfg.Dispatch.Repos)
		}
	})
}
