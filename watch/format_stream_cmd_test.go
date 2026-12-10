package main

import (
	"bytes"
	"strings"
	"testing"
)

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
			if !strings.Contains(hint, "usage: cenci format-stream [--sandbox] -- <command>") {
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
			if !strings.Contains(stdout.String(), "usage: cenci format-stream [--sandbox] -- <command>") {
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
