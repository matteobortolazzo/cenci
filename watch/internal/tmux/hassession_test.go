package tmux

// Ticket #927: (*ExecClient).HasSession must call `tmux has-session -t
// =<name>` (the exact-match form -- without the `=` prefix tmux
// prefix-matches, so a configured "work" would falsely resolve against an
// unrelated "work-2"), classify a nonzero tmux exit as (false, nil) --
// "absent/unusable", never a probe failure -- and classify a failure to run
// tmux at all as (false, non-nil error). These tests pin the argument shape
// and classification at the tmuxCmd boundary, with no real tmux server
// (per the ticket's explicit "no real-tmux integration test" AC): a
// PATH-shimmed fake `tmux` script, mirroring internal/dispatch/gh_test.go's
// installFakeGHOnPath pattern.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// installFakeTmuxOnPath writes a fake `tmux` shell script to a temp dir and
// prepends it to PATH for the duration of the test.
func installFakeTmuxOnPath(t *testing.T, script string) {
	t.Helper()
	shimDir := t.TempDir()
	full := "#!/bin/sh\n" + script
	if err := os.WriteFile(filepath.Join(shimDir, "tmux"), []byte(full), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestHasSession_ExactMatchArgumentShape pins the ticket's exact-match
// requirement: HasSession must invoke `tmux has-session -t =<name>`.
func TestHasSession_ExactMatchArgumentShape(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	installFakeTmuxOnPath(t, "echo \"$@\" > "+argsFile+"\nexit 0\n")

	client := &ExecClient{}
	if _, err := client.HasSession("", "work"); err != nil {
		t.Fatalf("HasSession returned unexpected error: %v", err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("reading recorded args: %v", err)
	}
	want := "has-session -t =work"
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("tmux invoked with args %q, want %q", strings.TrimSpace(string(got)), want)
	}
}

// TestLaunchOperationsPreserveExactTargets pins the argv boundary after the
// run package has normalized a session. Every command must carry the leading
// exact-match marker through to tmux, including the colon added by NewWindow
// and the independent exact marker for the post-create window name.
func TestLaunchOperationsPreserveExactTargets(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	installFakeTmuxOnPath(t, "printf '%s\\n' \"$#\" \"$@\" >> "+argsFile+"\nif [ \"$1\" = display-message ]; then echo 0; fi\nexit 0\n")

	client := &ExecClient{}
	if _, err := client.IsGroupedSession("", "=work"); err != nil {
		t.Fatalf("IsGroupedSession returned unexpected error: %v", err)
	}
	if err := client.NewWindow("", "=work", "40-implement", "agent command"); err != nil {
		t.Fatalf("NewWindow returned unexpected error: %v", err)
	}
	if err := client.SetWindowOption("", "=work:=40-implement", "automatic-rename", "off"); err != nil {
		t.Fatalf("SetWindowOption returned unexpected error: %v", err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("reading recorded args: %v", err)
	}
	want := strings.Join([]string{
		"5", "display-message", "-t", "=work", "-p", "#{session_grouped}",
		"7", "new-window", "-d", "-t", "=work:", "-n", "40-implement", "agent command",
		"5", "set-window-option", "-t", "=work:=40-implement", "automatic-rename", "off",
	}, "\n")
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("tmux invocations = %q, want %q", strings.TrimSpace(string(got)), want)
	}
}

// TestHasSession_LiveSessionReportsTrue covers the positive classification:
// a zero tmux exit means the session exists.
func TestHasSession_LiveSessionReportsTrue(t *testing.T) {
	installFakeTmuxOnPath(t, "exit 0\n")

	client := &ExecClient{}
	exists, err := client.HasSession("", "work")
	if err != nil {
		t.Fatalf("HasSession returned unexpected error: %v", err)
	}
	if !exists {
		t.Error("HasSession = false, want true for a zero tmux exit")
	}
}

// TestHasSession_ExitErrorClassifiesAsAbsentNotProbeFailure covers the
// ticket's "a nonzero tmux exit (no such session / no server running)
// classifies as (false, nil)" rule: it is a normal negative result, not a
// probe failure that would carry a verbatim error into the skip log.
func TestHasSession_ExitErrorClassifiesAsAbsentNotProbeFailure(t *testing.T) {
	installFakeTmuxOnPath(t, "exit 1\n")

	client := &ExecClient{}
	exists, err := client.HasSession("", "work")
	if err != nil {
		t.Fatalf("HasSession err = %v, want nil (a tmux exit error classifies as absent, not a probe failure)", err)
	}
	if exists {
		t.Error("HasSession = true, want false for a nonzero tmux exit")
	}
}

// probeFixture is a shape-valid socket path under a fresh directory; withFile
// creates a regular file there so an Lstat of the path reports "exists".
func probeFixture(t *testing.T, withFile bool) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "probe.sock")
	if withFile {
		if err := os.WriteFile(socket, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return socket
}

// TestProbeSession_Classification pins ticket #1710's three-way verdict: a zero
// exit is live, tmux's "can't find session" is a running server without the
// session, and "no server running" or a socket file that does not exist is no
// server at all. Everything else, a timeout included, is an error and never one
// of the verdicts.
func TestProbeSession_Classification(t *testing.T) {
	tests := []struct {
		name     string
		script   string
		withFile bool
		want     SessionPresence
		wantErr  bool
	}{
		{"zero exit is live", "exit 0\n", true, SessionLive, false},
		{"can't find session is missing", "echo \"can't find session: work\" >&2\nexit 1\n", true, SessionMissing, false},
		{"no server running is no-server", "echo 'no server running on /tmp/x/probe.sock' >&2\nexit 1\n", true, SessionNoServer, false},
		{"missing socket file is no-server even with unrelated stderr", "echo 'error connecting to /x (No such file or directory)' >&2\nexit 1\n", false, SessionNoServer, false},
		{"unknown stderr with an existing socket is an error", "echo 'protocol version mismatch' >&2\nexit 1\n", true, 0, true},
		{"silent nonzero exit with an existing socket is an error", "exit 1\n", true, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeTmuxOnPath(t, tt.script)

			got, err := ProbeSession(probeFixture(t, tt.withFile), "work")

			if (err != nil) != tt.wantErr {
				t.Fatalf("ProbeSession err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("ProbeSession = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestProbeSession_MissingSocketFileDoesNotMaskALiveServer covers the narrow
// edge of the missing-socket rule: it applies only after tmux itself failed, so
// a socket file that is absent never turns a zero exit into no-server.
func TestProbeSession_MissingSocketFileDoesNotMaskALiveServer(t *testing.T) {
	installFakeTmuxOnPath(t, "exit 0\n")

	got, err := ProbeSession(probeFixture(t, false), "work")

	if err != nil || got != SessionLive {
		t.Errorf("ProbeSession = (%v, %v), want (live, nil)", got, err)
	}
}

// TestProbeSession_TimeoutIsAnErrorNotAVerdict mirrors HasSession's rule: a hung
// server must never read as "no such session" or "no server".
func TestProbeSession_TimeoutIsAnErrorNotAVerdict(t *testing.T) {
	setWindowCmdTimeout(t, 100*time.Millisecond)
	installFakeTmuxOnPath(t, "exec sleep 5\n")

	got, err := ProbeSession(probeFixture(t, false), "work")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ProbeSession err = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if got == SessionMissing || got == SessionNoServer || got == SessionLive {
		t.Errorf("ProbeSession = %v alongside a timeout, want no verdict", got)
	}
}

// TestProbeSession_IssuesHasSessionOnly pins P42: the probe never creates a
// session or starts a server, so its one tmux call is the exact-match
// has-session on the given socket.
func TestProbeSession_IssuesHasSessionOnly(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	installFakeTmuxOnPath(t, "printf '%s\\n' \"$@\" >> "+argsFile+"\nexit 0\n")
	socket := probeFixture(t, true)

	if _, err := ProbeSession(socket, "work"); err != nil {
		t.Fatalf("ProbeSession: %v", err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("reading recorded args: %v", err)
	}
	want := strings.Join([]string{"-S", socket, "has-session", "-t", "=work"}, "\n")
	if strings.TrimSpace(string(got)) != want {
		t.Errorf("tmux invocations = %q, want exactly %q", strings.TrimSpace(string(got)), want)
	}
}

// TestHasSession_RunFailureReturnsError covers the ticket's other
// classification: a failure to run tmux at all (not merely a nonzero exit,
// e.g. the binary isn't resolvable) surfaces as (false, non-nil error) --
// distinct from the exit-error case above, since the underlying probe error
// is worth carrying verbatim into the missing-session skip log.
func TestHasSession_RunFailureReturnsError(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no tmux binary resolvable at all

	client := &ExecClient{}
	exists, err := client.HasSession("", "work")
	if err == nil {
		t.Fatal("HasSession err = nil, want a non-nil error when tmux cannot be run at all")
	}
	if exists {
		t.Error("HasSession = true, want false on a run failure")
	}
}
