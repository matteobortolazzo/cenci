package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

// Only a Herdr run's match names a sandbox a print worker outside tmux may stop:
// a tmux Active has no verified verdict (watch/docs/herdr-run-identity.md).
func TestFormatStreamLaunchTargetAcceptsOnlyAHerdrMatch(t *testing.T) {
	match := func(backend string) refinerun.LaunchMatch {
		return refinerun.LaunchMatch{Matched: true, Repo: "acme/widgets", Container: "claude-cenci-demo", Runtime: "podman", Backend: backend}
	}
	const (
		noRecord   = "no record carries the launch ID"
		unreadable = "a record in the store could not be read"
	)
	cases := []struct {
		name  string
		match refinerun.LaunchMatch
		err   error
		ok    bool
		// reason is the store's fixed reason the error must carry.
		reason string
	}{
		{name: "Herdr match", match: match(refinerun.BackendHerdr), ok: true},
		{name: "tmux match", match: match(refinerun.BackendTmux)},
		{name: "no match", match: refinerun.LaunchMatch{Reason: noRecord}, reason: noRecord},
		// The match beside the error must not be used.
		{name: "store error", match: match(refinerun.BackendHerdr), err: errors.New(unreadable), reason: unreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, container, err := sandboxLaunchTarget(tc.match, tc.err)

			if tc.ok {
				if err != nil || rt != "podman" || container != "claude-cenci-demo" {
					t.Fatalf("sandboxLaunchTarget = (%q, %q, %v), want the match's runtime and container", rt, container, err)
				}
				return
			}
			if err == nil || rt != "" || container != "" {
				t.Fatalf("sandboxLaunchTarget = (%q, %q, %v), want an error and no target", rt, container, err)
			}
			if !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error = %q, want the store's reason %q", err, tc.reason)
			}
		})
	}
}

// formatStreamUsageErrors are the invocations `cenci format-stream` refuses with
// one stderr hint and exit 2 (docs/cli-conventions.md).
var formatStreamUsageErrors = []struct {
	name string
	args []string
}{
	{"no arguments", nil},
	{"no argv after the separator", []string{"--"}},
	{"flag only, no argv after the separator", []string{"--sandbox", "--"}},
	{"missing separator", []string{"claude", "--print"}},
	{"missing separator after a flag", []string{"--sandbox", "claude"}},
	{"unknown flag", []string{"--bogus", "--", "claude"}},
	{"unknown flag without separator", []string{"--bogus"}},
	{"positional before the separator", []string{"claude", "--", "claude"}},
	{"unknown agent", []string{"--agent", "gemini", "--", "claude"}},
	{"empty agent", []string{"--agent=", "--", "claude"}},
	{"agent without a value", []string{"--agent", "--", "claude"}},
}

func TestFormatStreamUsageErrorsExitTwoWithOneLineHint(t *testing.T) {
	for _, tc := range formatStreamUsageErrors {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := formatStream(tc.args, &stdout, &stderr); code != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr %q)", code, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			hint := stderr.String()
			if !strings.HasPrefix(hint, "cenci format-stream: ") || strings.Count(hint, "\n") != 1 || !strings.HasSuffix(hint, "\n") {
				t.Errorf("stderr = %q, want exactly one line starting with %q", hint, "cenci format-stream: ")
			}
			if !strings.Contains(hint, "usage: cenci format-stream [--sandbox] [--agent claude|codex] -- <command>") {
				t.Errorf("stderr = %q, want the usage line", hint)
			}
		})
	}
}

func TestFormatStreamHelpPrintsToStdoutAndExitsZero(t *testing.T) {
	for _, flagName := range []string{"-h", "--help"} {
		t.Run(flagName, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := formatStream([]string{flagName}, &stdout, &stderr); code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
			if !strings.Contains(stdout.String(), "usage: cenci format-stream [--sandbox] [--agent claude|codex] -- <command>") {
				t.Errorf("stdout = %q, want the help text", stdout.String())
			}
		})
	}
}

// Flags are read only before the first `--`: a `-h` or `--sandbox` after it
// belongs to the agent's argv.
func TestFormatStreamFlagsAfterSeparatorBelongToTheAgent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := formatStream([]string{"--", "sh", "-c", `printf '%s\n' '{"type":"result","subtype":"success","is_error":false}'`, "--help", "--sandbox"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout %q, stderr %q)", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "[result] success") {
		t.Errorf("stdout = %q, want the rendered result line, not help", stdout.String())
	}
	if strings.Contains(stdout.String(), "usage:") {
		t.Errorf("stdout = %q, must not print help for a flag after the separator", stdout.String())
	}
}

func TestFormatStreamAgentCodexReadsCodexEvents(t *testing.T) {
	const events = `printf '%s\n' '{"type":"thread.started","thread_id":"t-1"}' '{"type":"turn.completed"}'`
	var stdout, stderr bytes.Buffer
	code := formatStream([]string{"--agent", "codex", "--", "sh", "-c", events}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout %q, stderr %q)", code, stdout.String(), stderr.String())
	}
	if want := "[start] session t-1\n[result] completed\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestFormatStreamReportsAgentThatCannotStart(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := formatStream([]string{"--", "/nonexistent/cenci-format-stream-agent"}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stdout.String(), "[cenci] could not start /nonexistent/cenci-format-stream-agent") {
		t.Errorf("stdout = %q, want the could-not-start note", stdout.String())
	}
}
