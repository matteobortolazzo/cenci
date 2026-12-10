package run

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var tmuxWindowID = regexp.MustCompile(`^@[0-9]+$`)

// requireRealTmux skips when tmux is not on PATH, and fails instead when
// CENCI_TEST_REQUIRE_TMUX=1, so CI cannot pass through a silent skip.
func requireRealTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		if os.Getenv("CENCI_TEST_REQUIRE_TMUX") == "1" {
			t.Fatal("tmux not on PATH, but CENCI_TEST_REQUIRE_TMUX=1 requires it")
		}
		t.Skip("tmux not on PATH")
	}
}

// scratchTmux is one real tmux server on its own socket. Every call passes an
// explicit -S (watch/docs/tmux.md) and a config file that fixes the options the
// test depends on, so the user's own tmux.conf never applies.
type scratchTmux struct {
	t      *testing.T
	socket string
	config string
}

// run issues one tmux command against this server and returns its stdout.
func (s *scratchTmux) run(args ...string) (string, error) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-f", s.config, "-S", s.socket}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return stdout.String(), &tmuxCallError{args: args, err: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.String(), nil
}

// mustRun is run, failing the test on error.
func (s *scratchTmux) mustRun(args ...string) string {
	s.t.Helper()
	out, err := s.run(args...)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

type tmuxCallError struct {
	args   []string
	err    error
	stderr string
}

func (e *tmuxCallError) Error() string {
	return "tmux " + strings.Join(e.args, " ") + ": " + e.err.Error() + ": " + e.stderr
}

// startScratchTmux returns a scratch server handle on a socket under dir. The
// server itself starts with the first new-session. Its kill-server cleanup is
// registered here, so it runs before the caller's directory removal.
func startScratchTmux(t *testing.T, dir, name string) *scratchTmux {
	t.Helper()
	config := filepath.Join(dir, name+".conf")
	// default-terminal screen: a pane's TERM must name a terminfo entry the
	// attached client can use. remain-on-exit keeps a failed attach's output.
	conf := "set -g default-terminal screen\nset -g remain-on-exit on\n"
	if err := os.WriteFile(config, []byte(conf), 0o600); err != nil {
		t.Fatalf("write %s: %v", config, err)
	}
	s := &scratchTmux{t: t, socket: filepath.Join(dir, name+".sock"), config: config}
	t.Cleanup(func() { _, _ = s.run("kill-server") })
	return s
}

// TestReopenLineAttachesOnRealTmux runs the exact attach command reopen() prints
// against real tmux: an inner scratch server holds session S and a second window
// @N that is not current; the printed `tmux -S ... attach -t ...` part runs through
// /bin/sh -c inside a pane of a separate outer scratch server (a client needs a
// terminal), and the inner server must then list exactly one client, on S, with
// @N as its current window. A session name with a space covers the shell-quoted
// target.
func TestReopenLineAttachesOnRealTmux(t *testing.T) {
	requireRealTmux(t)
	version, err := exec.Command("tmux", "-V").Output()
	if err != nil {
		t.Fatalf("tmux -V: %v", err)
	}
	t.Logf("tmux version: %s", strings.TrimSpace(string(version)))

	for _, session := range []string{"work", "refine work"} {
		t.Run(session, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "cenci-rt-") // not t.TempDir(): the Unix-socket path limit
			if err != nil {
				t.Fatalf("MkdirTemp: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })

			inner := startScratchTmux(t, dir, "inner")
			inner.mustRun("new-session", "-d", "-s", session)
			windowID := strings.TrimSpace(inner.mustRun("new-window", "-d", "-t", "="+session+":", "-P", "-F", "#{window_id}"))
			if !tmuxWindowID.MatchString(windowID) {
				t.Fatalf("new-window printed %q, want a window id", windowID)
			}
			// The attach must be what makes @N current, so it must not be current yet.
			windows := inner.mustRun("list-windows", "-t", "="+session, "-F", "#{window_id} #{window_active}")
			if !strings.Contains("\n"+windows, "\n"+windowID+" 0\n") {
				t.Fatalf("setup: window listing = %q, want a line %q (the target window must start inactive)", windows, windowID+" 0")
			}

			line := (&remoteRun{id: remoteIdentity{Name: "refine " + session}}).reopen(RemoteTerminal{
				Backend: "tmux", Socket: inner.socket, Session: session, WindowID: windowID,
			})
			_, attach, ok := strings.Cut(*line, "attach the terminal: ")
			if !ok || !strings.HasPrefix(attach, "tmux -S ") {
				t.Fatalf("reopen line %q has no `attach the terminal: tmux -S ...` part", *line)
			}
			t.Logf("running: %s", attach)

			// TMUX and TMUX_PANE are cleared: the real use is a terminal outside tmux,
			// and the outer pane would otherwise look like a nested attach.
			outer := startScratchTmux(t, dir, "outer")
			outer.mustRun("new-session", "-d", "-x", "120", "-y", "40", "-s", "outer",
				"/bin/sh", "-c", "unset TMUX TMUX_PANE; "+attach)

			const format = "#{client_session} #{window_id}"
			want := session + " " + windowID
			var last string
			deadline := time.Now().Add(10 * time.Second)
			for {
				out, err := inner.run("list-clients", "-F", format)
				last = strings.TrimRight(out, "\n")
				if err != nil {
					last = err.Error()
				}
				if err == nil && last == want {
					return
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			pane, _ := outer.run("capture-pane", "-p", "-t", "outer")
			t.Fatalf("inner list-clients -F %q = %q, want exactly one client %q\nouter pane:\n%s", format, last, want, pane)
		})
	}
}
