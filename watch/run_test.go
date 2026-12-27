package main_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

// fakeGitScript is the body of a fake `git` that answers every call the same way.
type fakeGitScript string

const (
	// gitNotARepo answers as outside a repository (exit 128): a definite "no GitHub
	// origin", so a numbered built-in launch stays untracked and unchanged.
	gitNotARepo fakeGitScript = "echo 'fatal: not a git repository (or any of the parent directories): .git' >&2\nexit 128"
	// gitKilled dies of a signal: git gave no answer, an unreadable origin, which
	// refuses a numbered built-in launch before it spawns (#1800).
	gitKilled fakeGitScript = "kill -9 $$"
)

// writeFakeGit puts a `git` running script into dir. Tests that narrow PATH to a
// directory of fakes need one, since a git that cannot be run is an unreadable
// origin too.
func writeFakeGit(t *testing.T, dir string, script fakeGitScript) {
	t.Helper()
	exectest.WriteExecutable(t, filepath.Join(dir, "git"), "#!/bin/sh\n"+string(script)+"\n")
}

// writeRunConfig writes a `cenci run --config` file and returns its path.
func writeRunConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runDryRun runs `cenci run <args> --dry-run` and returns stdout, stderr and
// the process exit code (0 on success). --dry-run lands before a `--`
// terminator in args, since everything after it is a positional.
func runDryRun(t *testing.T, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	at := slices.Index(args, "--")
	if at < 0 {
		at = len(args)
	}
	cmd := exec.Command(binaryPath, append([]string{"run"}, slices.Insert(slices.Clone(args), at, "--dry-run")...)...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		exitCode = exitErr.ExitCode()
	default:
		t.Fatalf("running %s: %v", binaryPath, err)
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func TestRunSubcommandRoutes(t *testing.T) {
	// `run` with no workflow is a usage error (exit 2) — but must never be
	// mistaken for an unknown subcommand.
	cmd := exec.Command(binaryPath, "run")
	output, _ := cmd.CombinedOutput()
	if strings.Contains(string(output), "unknown subcommand") {
		t.Errorf("run must route to the launcher, got:\n%s", output)
	}
}

func TestRunDryRunPrintsCommandAndWindowName(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	// --slug is ignored for a numeric ticket: the window is `<number>-<skill>`.
	cmd := exec.Command(binaryPath, "run", "implement", "40",
		"--slug", "cenci-run", "--session", "demo", "--config", noCfg, "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry-run failed: %v\n%s", err, output)
	}
	s := string(output)
	if !strings.Contains(s, "40-implement") {
		t.Errorf("expected window name 40-implement, got:\n%s", s)
	}
	// No flag and no config default → the sandbox launcher (#98).
	if !strings.Contains(s, "cenci open") || !strings.Contains(s, "/cenci:implement 40") {
		t.Errorf("expected a cenci open command with the cenci skill, got:\n%s", s)
	}
}

func TestRunDryRunNoSandboxUsesHostCommand(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "implement", "40",
		"--slug", "cenci-run", "--session", "demo", "--config", noCfg, "--no-sandbox", "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("no-sandbox dry-run failed: %v\n%s", err, output)
	}
	s := string(output)
	if strings.Contains(s, "cenci open") {
		t.Errorf("--no-sandbox must not use the sandbox launcher, got:\n%s", s)
	}
	if !strings.Contains(s, "claude") || !strings.Contains(s, "/cenci:implement 40") {
		t.Errorf("expected host claude command with the cenci skill, got:\n%s", s)
	}
}

// #1497 AC1: `--unattended` pins CENCI_ATTENDED=0 as a shell assignment scoped
// to the agent command, right before the launcher/agent argv, and only once.
func TestRunDryRunUnattendedPinsAttendedZero(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	stdout, stderr, code := runDryRun(t, "implement", "40", "--unattended", "--session", "demo", "--config", noCfg)
	if code != 0 {
		t.Fatalf("--unattended dry-run exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	const pin = "CENCI_ATTENDED=0 "
	line := exectest.DryRunCommand(t, stdout)
	if !strings.HasPrefix(line, pin+"cenci open ") {
		t.Errorf("command = %q, want the %q assignment right before `cenci open `", line, pin)
	}
	if n := strings.Count(line, pin); n != 1 {
		t.Errorf("command carries %d %q assignments, want exactly 1: %q", n, pin, line)
	}
}

// #1497 AC2 + edge: without `--unattended` (or with `--unattended=false`, the
// stdlib bool form, placed after the positionals) the interactive path stays
// unpinned: no CENCI_ATTENDED anywhere in the output.
func TestRunDryRunWithoutUnattendedLeavesAttendedUnset(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"flag absent", nil},
		{"--unattended=false", []string{"--unattended=false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noCfg := filepath.Join(t.TempDir(), "none.json")
			args := append([]string{"implement", "40"}, tc.flags...)
			args = append(args, "--session", "demo", "--config", noCfg)
			stdout, stderr, code := runDryRun(t, args...)
			if code != 0 {
				t.Fatalf("dry-run exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if strings.Contains(stdout, "CENCI_ATTENDED") {
				t.Errorf("an unpinned dry-run must not mention CENCI_ATTENDED, got:\n%s", stdout)
			}
		})
	}
}

// #1497 edge: the assignment sits on the agent argv, not on the `cd` the
// `--dir` prefix adds. shellQuote leaves a plain path bare and quotes one with
// a space.
func TestRunDryRunUnattendedPinFollowsDir(t *testing.T) {
	for _, tc := range []struct {
		name, dir, wantPrefix string
	}{
		{"plain path stays unquoted", "/tmp/x", "cd /tmp/x && CENCI_ATTENDED=0 cenci open "},
		{"spaced path is quoted", "/tmp/my x", "cd '/tmp/my x' && CENCI_ATTENDED=0 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noCfg := filepath.Join(t.TempDir(), "none.json")
			stdout, stderr, code := runDryRun(t, "implement", "40", "--unattended", "--dir", tc.dir,
				"--session", "demo", "--config", noCfg)
			if code != 0 {
				t.Fatalf("dry-run exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if line := exectest.DryRunCommand(t, stdout); !strings.HasPrefix(line, tc.wantPrefix) {
				t.Errorf("command = %q, want prefix %q", line, tc.wantPrefix)
			}
		})
	}
}

func TestRunForwardsUnquotedCustomText(t *testing.T) {
	// Unquoted multi-word context (id + additional context) must all reach the
	// skill argument, not just the first token — even though the numeric window
	// name is skill-only and the context never appears in it.
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "implement", "99999999", "focus", "on", "the", "API", "layer",
		"--session", "demo", "--config", noCfg, "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("custom-text dry-run failed: %v\n%s", err, output)
	}
	s := string(output)
	if !strings.Contains(s, "/cenci:implement 99999999 focus on the API layer") {
		t.Errorf("expected full argument forwarded, got:\n%s", s)
	}
	if !strings.Contains(s, "99999999-implement") {
		t.Errorf("expected window name 99999999-implement, got:\n%s", s)
	}
}

func TestRunDryRunSandboxUsesSandboxCommand(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "refine", "40",
		"--slug", "demo", "--session", "demo", "--config", noCfg, "--sandbox", "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sandbox dry-run failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "cenci open") {
		t.Errorf("expected a cenci open command, got:\n%s", output)
	}
}

// TestRunImplementSandboxDryRunStillResolvesSandbox pins the ordinary
// sandbox-resolution path: `--sandbox` on a normal workflow resolves `cenci
// open`.
func TestRunImplementSandboxDryRunStillResolvesSandbox(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "implement", "42",
		"--session", "demo", "--config", noCfg, "--sandbox", "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("implement sandbox dry-run failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "cenci open") {
		t.Errorf("implement --sandbox must still resolve cenci open, got:\n%s", output)
	}
}

// TestRunDirDryRunShowsResolvedDirectory is ticket #975's AC 1: `cenci run
// --dir <path>` must be accepted, and --dry-run must show the resolved
// directory via the existing `command:` line's `cd '<dir>' && ` prefix (no
// new `dir:` output line — auto-adopted answer #1: the prefix already
// carries the resolved directory verbatim and shell-quoted). The path
// contains a space so shellQuote's own contract (single-quote only when a
// word isn't already shell-safe, matching internal/run's shellQuote/isShellSafe
// and TestRunPrependsDir's identical path choice) is what triggers quoting
// here, rather than hard-coding quotes production wouldn't actually emit for
// an all-safe-character path.
func TestRunDirDryRunShowsResolvedDirectory(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "implement", "40",
		"--slug", "cenci-run", "--session", "demo", "--config", noCfg, "--dir", "/repo/my project", "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--dir dry-run failed: %v\n%s", err, output)
	}
	s := string(output)
	if !strings.Contains(s, "cd '/repo/my project' && ") {
		t.Errorf("expected the command: line's cd prefix to carry the resolved directory, got:\n%s", s)
	}
}

func TestRunCodexUsesBuiltinWorkflowTemplate(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cmd := exec.Command(binaryPath, "run", "implement", "40",
		"--agent", "codex", "--session", "demo", "--config", noCfg, "--dry-run")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("codex dry-run failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "cenci open") || !strings.Contains(string(output), "$cenci:implement 40") {
		t.Errorf("expected built-in Codex skill invocation, got:\n%s", output)
	}
}

// #1214: dry run labels where the resolved template came from.
func TestRunDryRunLabelsTemplateProvenance(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	override := writeRunConfig(t, `{"agents":{"claude":{"workflows":{"implement":{"args":["--","/overridden {ticket}"]},"file-added":{"args":["--","/added {ticket}"]}}},"acme":{"command":"acme","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`)

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"built-in", []string{"implement", "40", "--session", "demo", "--config", noCfg}, "template: built-in"},
		{"args-only override stays built-in", []string{"implement", "40", "--session", "demo", "--config", override}, "template: built-in"},
		{"file-added workflow", []string{"file-added", "40", "--session", "demo", "--config", override}, "template: user-defined (" + override + ")"},
		{"custom agent", []string{"refine", "40", "--agent", "acme", "--no-sandbox", "--session", "demo", "--config", override}, "template: user-defined (" + override + ")"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runDryRun(t, tc.args...)
			if code != 0 {
				t.Fatalf("dry-run exited %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			found := false
			for _, line := range strings.Split(stdout, "\n") {
				if strings.TrimSpace(line) == tc.want {
					found = true
				}
			}
			if !found {
				t.Errorf("dry-run output missing line %q:\n%s", tc.want, stdout)
			}
		})
	}
}

// #1214 AC 3: a sandbox request (default, flag, or config) the agent cannot
// satisfy fails the dry run too, with exit 1 and no resolved command.
func TestRunDryRunUnsatisfiedSandboxFailsClosed(t *testing.T) {
	acme := `"agents":{"acme":{"command":"acme","workflows":{"refine":{"args":["--task","{ticket}"]}}}}`
	cases := []struct {
		name   string
		config string
		flags  []string
	}{
		{"default", `{` + acme + `}`, nil},
		{"--sandbox flag", `{` + acme + `}`, []string{"--sandbox"}},
		{"config sandbox true", `{"sandbox":true,` + acme + `}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := writeRunConfig(t, tc.config)
			args := append([]string{"refine", "40", "--agent", "acme", "--session", "demo", "--config", cfg}, tc.flags...)
			stdout, stderr, code := runDryRun(t, args...)
			if code != 1 {
				t.Errorf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if strings.Contains(stdout, "command:") {
				t.Errorf("a failed dry run must not print a resolved command:\n%s", stdout)
			}
			for _, want := range []string{"acme", "sandboxCommand", "--no-sandbox", `"sandbox": false`} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, stderr)
				}
			}
		})
	}
}

// #1214 AC 2: a custom agent without the requested workflow fails the dry run
// naming agent, workflow and remedy.
func TestRunDryRunMissingTemplateFails(t *testing.T) {
	cfg := writeRunConfig(t, `{"agents":{"acme":{"command":"acme","workflows":{"refine":{"args":["--task","{ticket}"]}}}}}`)
	stdout, stderr, code := runDryRun(t, "implement", "40", "--agent", "acme", "--no-sandbox", "--session", "demo", "--config", cfg)
	if code != 1 {
		t.Errorf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "command:") {
		t.Errorf("a failed dry run must not print a resolved command:\n%s", stdout)
	}
	for _, want := range []string{"acme", "implement", "agents.acme.workflows.implement"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
}

// #1214 AC 5/7: OpenCode stays disabled at the binary boundary -- by flag, by
// config defaultAgent, and even when a config override supplies workflows and a
// sandboxCommand -- and never suggests a config override can bypass it.
func TestRunDryRunDisabledOpenCodeFails(t *testing.T) {
	override := `{"agents":{"opencode":{"command":"opencode","sandboxCommand":"cenci open","workflows":{"implement":{"args":["--auto","--prompt","/cenci:implement {ticket}"]}}}}}`
	noCfg := filepath.Join(t.TempDir(), "none.json")
	cases := []struct {
		name string
		args []string
	}{
		{"--agent opencode", []string{"--agent", "opencode", "--config", noCfg}},
		{"config defaultAgent", []string{"--config", writeRunConfig(t, `{"defaultAgent":"opencode"}`)}},
		{"config override", []string{"--agent", "opencode", "--config", writeRunConfig(t, override)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"implement", "40", "--session", "demo"}, tc.args...)
			stdout, stderr, code := runDryRun(t, args...)
			if code != 1 {
				t.Errorf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if strings.Contains(stdout, "command:") {
				t.Errorf("a failed dry run must not print a resolved command:\n%s", stdout)
			}
			if !strings.Contains(stderr, "temporarily disabled") {
				t.Errorf("stderr missing \"temporarily disabled\":\n%s", stderr)
			}
			for _, banned := range []string{"config.json", "add one"} {
				if strings.Contains(stderr, banned) {
					t.Errorf("stderr must not suggest a config override (%q):\n%s", banned, stderr)
				}
			}
		})
	}
}

// runSpawn runs a real (non-dry-run) `cenci run ci-repair` against the fake
// tmux of writeCIRepairFakeTmux, with ctlFile created to steer it, and returns
// stdout followed by stderr, the exit code and the recorded tmux calls.
func runSpawn(t *testing.T, ctlFile string) (string, int, [][]string) {
	t.Helper()
	return runSpawnWith(t, ctlFile, nil, "--session", "work")
}

// runSpawnWith is runSpawn with the launch flags (after --no-sandbox, before
// --dir) and extra environment entries chosen by the caller; an empty ctlFile
// steers the fake tmux with nothing. The recorded calls are raw: each leads with
// the `-S <socket>` pair `cenci run` passes (#1431).
func runSpawnWith(t *testing.T, ctlFile string, extraEnv []string, flags ...string) (string, int, [][]string) {
	t.Helper()
	root := t.TempDir()
	binDir, ctlDir, workDir := filepath.Join(root, "bin"), filepath.Join(root, "ctl"), filepath.Join(root, "work")
	for _, d := range []string{binDir, ctlDir, workDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmuxLog := filepath.Join(root, "tmux.log")
	writeCIRepairFakeTmux(t, binDir, ctlDir, tmuxLog)
	if ctlFile != "" {
		if err := os.WriteFile(filepath.Join(ctlDir, ctlFile), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// openTestEnv supplies the isolated HOME/XDG_CONFIG_HOME and a live event
	// socket, so this launch never spawns a daemon. It also pins
	// TMUX=/tmp/tmux-1000/cenci,12345,0 (the invoking pane's server).
	env, _, _ := openTestEnv(t, binDir, writeAssetFixture(t))
	env = append(env, extraEnv...)
	args := append([]string{"run", "ci-repair", "42 PR #42 (b) has failing CI checks: lint.", "--agent", "claude", "--no-sandbox"}, flags...)
	stdout, stderr, code := runBabysitCLI(t, env, append(args, "--dir", workDir)...)
	return stdout + stderr, code, adapterLaunchCalls(t, tmuxLog)
}

// #1455: a failure after the window was spawned (automatic-rename) exits 3, a
// status distinct from the pre-spawn refusals' 1 and the usage errors' 2.
func TestRunPostSpawnFailureExitsThree(t *testing.T) {
	out, code, calls := runSpawn(t, "fail-automatic-rename")
	if code != 3 {
		t.Fatalf("cenci run exit = %d, want 3; output:\n%s", code, out)
	}
	if !strings.Contains(out, "automatic-rename") {
		t.Errorf("output %q does not name the failed post-spawn step", out)
	}
	if !slices.ContainsFunc(calls, func(c []string) bool { c = withoutTmuxSocket(c); return len(c) > 0 && c[0] == "new-window" }) {
		t.Errorf("tmux calls %q, want the window spawned before the failure", calls)
	}
}

// #1455/#1250: a @cenci-repo-dir write failure only warns; `cenci run` exits 0.
func TestRunRepoDirFailureWarnsAndExitsZero(t *testing.T) {
	out, code, _ := runSpawn(t, "fail-@cenci-repo-dir")
	if code != 0 {
		t.Fatalf("cenci run exit = %d, want 0; output:\n%s", code, out)
	}
	if !strings.Contains(out, "warning: could not record the launch directory") {
		t.Errorf("output %q, want the launch-directory warning", out)
	}
}

// socketOf returns the socket a raw fake-tmux call was made on ("" when it
// carried no leading `-S <socket>`).
func socketOf(call []string) string {
	if len(call) >= 2 && call[0] == "-S" {
		return call[1]
	}
	return ""
}

// requireAllCallsOn asserts there is at least one recorded call and that every
// one carried -S want, with a new-window among them.
func requireAllCallsOn(t *testing.T, calls [][]string, want string) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("no tmux calls were recorded")
	}
	for _, c := range calls {
		if got := socketOf(c); got != want {
			t.Errorf("tmux call %q on socket %q, want %q", c, got, want)
		}
	}
	if !slices.ContainsFunc(calls, func(c []string) bool { c = withoutTmuxSocket(c); return len(c) > 0 && c[0] == "new-window" }) {
		t.Errorf("tmux calls %q, want a new-window", calls)
	}
}

// requireOneLineUsageError asserts a refused `cenci run`: exit 2, a single
// non-empty stderr line naming wantHint, and no tmux call at all.
func requireOneLineUsageError(t *testing.T, out string, code int, calls [][]string, wantHint string) {
	t.Helper()
	if code != 2 {
		t.Errorf("cenci run exit = %d, want 2; output:\n%s", code, out)
	}
	line := strings.TrimSuffix(out, "\n")
	if line == "" || strings.Contains(line, "\n") {
		t.Errorf("output = %q, want exactly one line", out)
	}
	if !strings.Contains(line, wantHint) {
		t.Errorf("output = %q, want a hint naming %q", line, wantHint)
	}
	if len(calls) != 0 {
		t.Errorf("tmux calls = %q, want none: a refused run creates no window", calls)
	}
}

// P11: without --tmux-socket, `cenci run` targets the first field of $TMUX (the
// invoking pane's server) on every tmux call, through the real binary.
func TestRunDefaultsToTheInvokingPanesSocket(t *testing.T) {
	out, code, calls := runSpawnWith(t, "", nil, "--session", "work")
	if code != 0 {
		t.Fatalf("cenci run exit = %d, want 0; output:\n%s", code, out)
	}
	requireAllCallsOn(t, calls, "/tmp/tmux-1000/cenci")
}

// `cenci run --tmux-socket <path>` creates the window on <path>, whatever $TMUX
// says.
func TestRunTmuxSocketFlagCreatesTheWindowOnThatSocket(t *testing.T) {
	const sock = "/tmp/tmux-1000/other"
	out, code, calls := runSpawnWith(t, "", nil, "--session", "work", "--tmux-socket", sock)
	if code != 0 {
		t.Fatalf("cenci run exit = %d, want 0; output:\n%s", code, out)
	}
	requireAllCallsOn(t, calls, sock)
}

// A --tmux-socket value that fails the shape check (relative, TAB or newline)
// is a usage error: exit 2, one stderr line, no window.
func TestRunTmuxSocketFlagMalformedExitsTwoWithNoWindow(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"relative path", "relative/tmux.sock"},
		{"contains a tab", "/tmp/tmux-1000/a\tb"},
		{"contains a newline", "/tmp/tmux-1000/a\nb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, code, calls := runSpawnWith(t, "", nil, "--session", "work", "--tmux-socket", tc.value)
			requireOneLineUsageError(t, out, code, calls, "--tmux-socket")
		})
	}
}

// An explicit socket that is not the invoking pane's server, with no --session,
// would resolve $TMUX_PANE (a %N that belongs to the other server) on the wrong
// server: a usage error pointing at --session. The control with the pane's own
// socket proves the refusal is about the mismatch, not the flag.
func TestRunTmuxSocketForeignWithoutSessionExitsTwo(t *testing.T) {
	out, code, calls := runSpawnWith(t, "", nil, "--tmux-socket", "/tmp/tmux-1000/other")
	requireOneLineUsageError(t, out, code, calls, "--session")

	out, code, calls = runSpawnWith(t, "", nil, "--tmux-socket", "/tmp/tmux-1000/cenci")
	if code != 0 {
		t.Fatalf("control: cenci run with the pane's own socket exit = %d, want 0; output:\n%s", code, out)
	}
	requireAllCallsOn(t, calls, "/tmp/tmux-1000/cenci")
}

// dryRunArgv resolves `cenci run <workflow> <flags> [target]` to the argv the
// shell would hand the launcher program: the dry-run `command:` line run
// through /bin/sh against a recording fake, so element boundaries are exact. A
// target with a leading hyphen rides behind the `--` terminator.
func dryRunArgv(t *testing.T, workflow, target string, flags ...string) []string {
	t.Helper()
	args := []string{workflow}
	var tail []string
	if strings.HasPrefix(target, "-") {
		tail = []string{"--", target}
	} else {
		args = append(args, target)
	}
	args = append(append(args, "--session", "demo"), flags...)
	stdout, stderr, code := runDryRun(t, append(args, tail...)...)
	if code != 0 {
		t.Fatalf("dry-run exited %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	line := exectest.DryRunCommand(t, stdout)
	program, _, _ := strings.Cut(line, " ")
	return exectest.ShellArgv(t, line, program)
}

// #1232 A1/A2: every built-in Codex workflow launched in the sandbox reaches
// `cenci open [--model m] --agent codex -- <prompt>`, the prompt exactly one
// verbatim argv element whatever the target holds.
func TestRunDryRunCodexSandboxRoutesPromptAfterAgentFlag(t *testing.T) {
	noCfg := filepath.Join(t.TempDir(), "none.json")
	targets := []string{"42", "two words\tand a tab", `it's`, `say "hi"`, "$HOME", "42 --force", "-x"}
	codexWorkflows := 0
	for _, c := range run.BuiltinCapabilities() {
		if c.Agent != "codex" {
			continue
		}
		codexWorkflows++
		for _, target := range targets {
			skill := c.Workflow
			if skill == "babysit-review" {
				// #1472: the key names the window; the skill stays address-review.
				skill = "address-review"
			}
			prompt := "$cenci:" + skill + " " + target
			for _, model := range []string{"", "m"} {
				flags := []string{"--agent", "codex", "--sandbox", "--config", noCfg}
				finite := c.Workflow == "ci-repair" || c.Workflow == "babysit-review"
				var want []string
				if finite {
					// #2101: the finite Codex templates run under the formatter.
					want = []string{"cenci", "format-stream", "--agent", "codex", "--sandbox", "--"}
				}
				want = append(want, "cenci", "open")
				if model != "" {
					flags = append(flags, "--model", model)
					want = append(want, "--model", model)
				}
				want = append(want, "--agent", "codex", "--")
				if finite {
					// #1455, #1472: the finite Codex templates run `codex exec`.
					want = append(want, "exec", "--json")
				}
				want = append(want, prompt)
				t.Run(c.Workflow+"/"+target+"/model="+model, func(t *testing.T) {
					if got := dryRunArgv(t, c.Workflow, target, flags...); !slices.Equal(got, want) {
						t.Errorf("argv = %q, want %q", got, want)
					}
				})
			}
		}
	}
	if codexWorkflows == 0 {
		t.Fatal("no built-in Codex workflows: the table would pass vacuously")
	}
}

// #1232 A5: user-owned Codex templates keep their documented behavior. A
// file-defined workflow without sandboxArgs gets no injected agent routing,
// and a partial override changes only the field it names (per-field merge).
func TestRunDryRunCodexUserTemplatesKeepDocumentedBehavior(t *testing.T) {
	const builtinPrompt = "$cenci:implement 42"
	builtinSandbox := []string{"cenci", "open", "--agent", "codex", "--", builtinPrompt}
	for _, tc := range []struct {
		name, config, workflow, mode string
		want                         []string
	}{
		{"file workflow without sandboxArgs", `{"args":["exec","do {ticket}"]}`, "custom", "--sandbox",
			[]string{"cenci", "open", "exec", "do 42"}},
		{"args-only override, host", `{"args":["exec","x {ticket}"]}`, "implement", "--no-sandbox",
			[]string{"codex", "exec", "x 42"}},
		{"args-only override, sandbox keeps built-in sandboxArgs", `{"args":["exec","x {ticket}"]}`, "implement", "--sandbox",
			builtinSandbox},
		{"sandboxArgs-only override, sandbox", `{"sandboxArgs":["--agent","codex","--","mine {ticket}"]}`, "implement", "--sandbox",
			[]string{"cenci", "open", "--agent", "codex", "--", "mine 42"}},
		{"sandboxArgs-only override, host keeps built-in args", `{"sandboxArgs":["--agent","codex","--","mine {ticket}"]}`, "implement", "--no-sandbox",
			[]string{"codex", builtinPrompt}},
		// #1234 Q10: `{codex_stage}` was removed, not kept as a no-op, so a user
		// template that still carries it passes the token through verbatim (no
		// substitution, no `/plan\n` prefix) while `{ticket}` still expands.
		{"removed {codex_stage} token passes through literally", `{"args":["exec","{codex_stage}do {ticket}"]}`, "implement", "--no-sandbox",
			[]string{"codex", "exec", "{codex_stage}do 42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := writeRunConfig(t, `{"agents":{"codex":{"workflows":{"`+tc.workflow+`":`+tc.config+`}}}}`)
			if got := dryRunArgv(t, tc.workflow, "42", "--agent", "codex", tc.mode, "--config", cfg); !slices.Equal(got, tc.want) {
				t.Errorf("argv = %q, want %q", got, tc.want)
			}
		})
	}
}

// --- #1645: `cenci run refine <n> --remote-control` ---

const (
	remoteControlOrigin = "https://github.com/acme/widgets.git"
	remoteControlNote   = `remote-control: requested as "acme/widgets #42" (not a confirmed mobile connection)`
)

// remoteControlAgentArgv is the sandbox launcher argv every backend runs for the
// widgets repo's ticket 42.
var remoteControlAgentArgv = []string{"cenci", "open", "--", "--remote-control=acme/widgets #42", "/cenci:refine 42"}

// remoteControlRepo creates a git repository named name with the given origin
// (none when empty) and returns its absolute path.
func remoteControlRepo(t *testing.T, name, origin string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	if origin != "" {
		runGit(t, dir, "remote", "add", "origin", origin)
	}
	return dir
}

// remoteControlSpawn runs a real (non-dry-run) `cenci run <args> --dir <repo>`
// against a fresh refineWorld's fakes (its own XDG_STATE_HOME, no ambient TMUX,
// CENCI_ATTENDED or HC_TERMINAL_ID), and returns stdout, stderr, the exit code
// and the recorded tmux calls.
func remoteControlSpawn(t *testing.T, repo string, extraEnv []string, args ...string) (stdout, stderr string, code int, calls [][]string) {
	t.Helper()
	w := newRefineWorld(t, "tmux")
	res := execCenci(t, append(slices.Clone(w.env), extraEnv...), append(append([]string{"run"}, args...), "--dir", repo)...)
	return res.stdout, res.stderr, res.code, adapterLaunchCalls(t, w.tmuxLog)
}

// isolateRemoteControlDryRun keeps a dry run's child from reading the developer's
// real refine-run state directory or tmux pane (watch/docs/test-isolation.md). A
// dry run never touches the store; the pin is what proves a regression would not
// reach the real one.
func isolateRemoteControlDryRun(t *testing.T) {
	t.Helper()
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("TMUX", "/tmp/tmux-1000/cenci,12345,0")
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("CENCI_ATTENDED", "")
	t.Setenv("HC_TERMINAL_ID", "")
}

// remoteControlTmuxArgv resolves `cenci run refine 42 --remote-control --dir
// <repo> --backend tmux` to the agent argv the shell hands the launcher program:
// the dry-run `command:` line without its `cd <dir> && ` prefix, run through
// /bin/sh against a recording fake. The caller must have emptied HC_TERMINAL_ID.
func remoteControlTmuxArgv(t *testing.T, repo, cfg string) []string {
	t.Helper()
	stdout, stderr, code := runDryRun(t, "refine", "42", "--remote-control", "--backend", "tmux", "--session", "demo", "--dir", repo, "--config", cfg)
	if code != 0 {
		t.Fatalf("tmux dry-run exited %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	_, agent, ok := strings.Cut(exectest.DryRunCommand(t, stdout), " && ")
	if !ok {
		t.Fatalf("no cd prefix in the dry-run command of:\n%s", stdout)
	}
	return exectest.ShellArgv(t, agent, "cenci")
}

// AC1: the dry-run prints the sandbox launch with the named element before the
// prompt, the `remote-control:` line, and no URL anywhere.
func TestRunRemoteControlDryRunPrintsNamedLaunch(t *testing.T) {
	isolateRemoteControlDryRun(t)
	repo := remoteControlRepo(t, "repo", remoteControlOrigin)
	noCfg := filepath.Join(t.TempDir(), "none.json")

	stdout, stderr, code := runDryRun(t, "refine", "42", "--remote-control", "--session", "demo", "--dir", repo, "--config", noCfg)

	if code != 0 || stderr != "" {
		t.Fatalf("dry-run = %d, stderr %q, stdout:\n%s", code, stderr, stdout)
	}
	line := exectest.DryRunCommand(t, stdout)
	wantLine := "cd " + repo + " && cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42'"
	if line != wantLine {
		t.Errorf("command = %q, want %q", line, wantLine)
	}
	if !slices.Contains(strings.Split(stdout, "\n"), remoteControlNote) {
		t.Errorf("stdout lacks the line %q:\n%s", remoteControlNote, stdout)
	}
	if strings.Contains(stdout+stderr, "http") {
		t.Errorf("output leaks a URL:\n%s%s", stdout, stderr)
	}
	// Element boundaries: the name and the prompt are one argument each.
	if got := exectest.ShellArgv(t, line, "cenci"); !slices.Equal(got, remoteControlAgentArgv) {
		t.Errorf("argv = %q, want %q", got, remoteControlAgentArgv)
	}
}

// AC2 and the spaced-directory edge: exactly one new-window named 42-refine
// runs the sandbox argv after a quoted `cd`, with no attended pin, and the
// requested note lands on stderr only. #1659: the call is the id-returning
// `new-window -P -F` form and carries the run's launch ID as an assignment after
// the `cd` prefix (so it reaches `cenci open`, not the `cd`); that ID is the one
// the record store keeps.
func TestRunRemoteControlSpawnsOneNamedWindow(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("my repo", "acme/widgets")

	res := w.refine(repo, "42")

	if res.code != 0 {
		t.Fatalf("exit = %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	newWindows := w.newWindowCalls()
	if len(newWindows) != 1 {
		t.Fatalf("new-window calls = %q, want exactly one", newWindows)
	}
	wantHead := []string{"new-window", "-d", "-P", "-F", "#{window_id} #{pane_id}", "-t", "=work:", "-n", "42-refine"}
	call := newWindows[0]
	if len(call) != len(wantHead)+1 || !slices.Equal(call[:len(wantHead)], wantHead) {
		t.Fatalf("new-window call = %q, want %q then the command", call, wantHead)
	}
	wantCmd := regexp.MustCompile("^" + regexp.QuoteMeta("cd '"+repo+"' && CENCI_RUN_LAUNCH_ID=") + "([0-9a-f]{32})" +
		regexp.QuoteMeta(" cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42'") + "$")
	m := wantCmd.FindStringSubmatch(call[len(wantHead)])
	if m == nil {
		t.Fatalf("new-window command = %q, want the quoted cd, the launch-ID assignment, then the sandbox argv", call[len(wantHead)])
	}
	if !strings.Contains(w.recordsText(), m[1]) {
		t.Errorf("the launch ID %s the window carries is not in the refine-run record", m[1])
	}
	if strings.Contains(strings.Join(call, " "), "CENCI_ATTENDED") {
		t.Errorf("the launch pins CENCI_ATTENDED: %q", call)
	}
	if res.stdout != "" {
		t.Errorf("stdout = %q, want nothing", res.stdout)
	}
	if res.stderr != remoteControlNote+"\n" {
		t.Errorf("stderr = %q, want the requested note %q", res.stderr, remoteControlNote)
	}
	if strings.Contains(res.stdout+res.stderr, "http") {
		t.Errorf("output leaks a URL: %q %q", res.stdout, res.stderr)
	}
}

// AC5: each unsupported combination exits 2 with one stderr line naming the part
// and creates no window; a refused ticket is never echoed.
func TestRunRemoteControlRejectsUnsupportedCombinations(t *testing.T) {
	repo := remoteControlRepo(t, "repo", remoteControlOrigin)
	launch := []string{"refine", "42", "--remote-control", "--session", "work"}
	with := func(extra ...string) []string { return append(slices.Clone(launch), extra...) }
	for _, tc := range []struct {
		name, hint string
		args       []string
		env        []string
	}{
		{"unattended", "--unattended", with("--unattended"), nil},
		{"--no-sandbox", "--no-sandbox", with("--no-sandbox"), nil},
		{"sandbox false in config", `"sandbox": false`, with("--config", writeRunConfig(t, `{"sandbox":false}`)), nil},
		{"--agent codex", "codex", with("--agent", "codex"), nil},
		{"defaultAgent codex", "codex", with("--config", writeRunConfig(t, `{"defaultAgent":"codex"}`)), nil},
		{"workflow review", "review", []string{"review", "42", "--remote-control", "--session", "work"}, nil},
		// P12/P32: the implement form has refine's refusals; --unattended exits 2.
		{"implement unattended", "--unattended", []string{"implement", "42", "--remote-control", "--session", "work", "--unattended"}, nil},
		{"implement --no-sandbox", "--no-sandbox", []string{"implement", "42", "--remote-control", "--session", "work", "--no-sandbox"}, nil},
		{"implement --agent codex", "codex", []string{"implement", "42", "--remote-control", "--session", "work", "--agent", "codex"}, nil},
		{"implement non-numeric ticket", "ticket", []string{"implement", "fix-login", "--remote-control", "--session", "work"}, nil},
		{"implement file overrides implement args", "agents.claude.workflows.implement",
			[]string{"implement", "42", "--remote-control", "--session", "work", "--config", writeRunConfig(t, `{"agents":{"claude":{"workflows":{"implement":{"args":["--","/mine {ticket}"]}}}}}`)}, nil},
		{"implement inherited CENCI_ATTENDED=0", "CENCI_ATTENDED", []string{"implement", "42", "--remote-control", "--session", "work"}, []string{"CENCI_ATTENDED=0"}},
		{"no ticket", "ticket", []string{"refine", "--remote-control", "--session", "work"}, nil},
		{"non-numeric ticket", "ticket", []string{"refine", "fix-login", "--remote-control", "--session", "work"}, nil},
		{"file overrides refine args", "agents.claude.workflows.refine",
			with("--config", writeRunConfig(t, `{"agents":{"claude":{"workflows":{"refine":{"args":["--","/mine {ticket}"]}}}}}`)), nil},
		{"file overrides sandboxCommand", "agents.claude.sandboxCommand",
			with("--config", writeRunConfig(t, `{"agents":{"claude":{"sandboxCommand":"my open"}}}`)), nil},
		{"inherited CENCI_ATTENDED=0", "CENCI_ATTENDED", launch, []string{"CENCI_ATTENDED=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code, calls := remoteControlSpawn(t, repo, tc.env, tc.args...)
			requireOneLineUsageError(t, stderr, code, calls, tc.hint)
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if strings.Contains(stderr, "fix-login") {
				t.Errorf("stderr %q echoes the ticket text", stderr)
			}
		})
	}
}

// AC6/AC10: no GitHub origin exits 1 with the fixed message, spawns nothing, and
// does the same under --dry-run; the message carries no URL.
func TestRunRemoteControlNeedsAGitHubOrigin(t *testing.T) {
	const want = "cenci run: --remote-control needs the repository's GitHub origin remote (owner/repo) to name the session\n"
	for _, tc := range []struct{ name, origin string }{
		{"no origin", ""},
		{"unparsable origin", "https://user:secret@example.com/onlyone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := remoteControlRepo(t, "repo", tc.origin)
			stdout, stderr, code, calls := remoteControlSpawn(t, repo, nil, "refine", "42", "--remote-control", "--session", "work")
			if code != 1 || stderr != want || stdout != "" || len(calls) != 0 {
				t.Errorf("launch = exit %d, stdout %q, stderr %q, tmux calls %q", code, stdout, stderr, calls)
			}

			isolateRemoteControlDryRun(t)
			stdout, stderr, code = runDryRun(t, "refine", "42", "--remote-control", "--session", "demo", "--dir", repo,
				"--config", filepath.Join(t.TempDir(), "none.json"))
			if code != 1 || stderr != want || stdout != "" {
				t.Errorf("dry-run = exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

// Without the flag, the same repo and ticket launch exactly as before.
func TestRunWithoutRemoteControlKeepsThePlainLaunch(t *testing.T) {
	repo := remoteControlRepo(t, "repo", remoteControlOrigin)

	stdout, stderr, code, calls := remoteControlSpawn(t, repo, nil, "refine", "42", "--session", "work")

	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("launch = exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	wantCmd := "cd " + repo + " && cenci open -- '/cenci:refine 42'"
	found := slices.ContainsFunc(calls, func(c []string) bool {
		return slices.Equal(withoutTmuxSocket(c), []string{"new-window", "-d", "-t", "=work:", "-n", "42-refine", wantCmd})
	})
	if !found {
		t.Errorf("tmux calls = %q, want a new-window running %q", calls, wantCmd)
	}
}

// --- #1659: reopen an existing refine run from `cenci run --remote-control` ---

const (
	// refineSocket is the tmux server openTestEnv's $TMUX names; refineSession is
	// the session every tmux call of these tests targets.
	refineSocket    = "/tmp/tmux-1000/cenci"
	refineSession   = "work"
	refineURLScheme = "https://"
)

// The fakes keep their state in files named in the script, never in the
// environment: `tmux -S` runs with a minimal environment (watch/docs/test-isolation.md).
// A tmux window or Herdr terminal remembers the launch ID the real command line
// handed `cenci open` (CENCI_RUN_LAUNCH_ID=<id>), which is what the record store
// probes through list-panes (@cenci-launch-id) or the container (procs/<id>).
// Control files in ctl/ steer them: hold-launch (block the create call until it is
// removed), delay-agent (the agent has not started), tmux-down, core-down,
// probe-fails, fail-<option>, bad-receipt, issue-state.
const refineFakeTmux = `#!/bin/sh
printf '%s\000' "$#" "$@" >> @LOG@
if [ "$1" = -S ]; then shift 2; fi
S=@FAKE@; C=@CTL@
case "$1" in
has-session) exit 0 ;;
display-message) echo 0; exit 0 ;;
new-window)
  shift; print=; name=; session=
  while [ "$#" -gt 1 ]; do
    case "$1" in
      -P) print=1; shift ;;
      -F) shift 2 ;;
      -t) session=$2; shift 2 ;;
      -n) name=$2; shift 2 ;;
      *) shift ;;
    esac
  done
  cmd=$1
  : > "$C/launch-entered"
  while [ -e "$C/hold-launch" ]; do sleep 0.02; done
  n=1; while ! mkdir "$S/win.$n" 2>/dev/null; do n=$((n+1)); done
  id=
  case "$cmd" in *CENCI_RUN_LAUNCH_ID=*) rest=${cmd#*CENCI_RUN_LAUNCH_ID=}; id=${rest%% *} ;; esac
  session=${session#=}; session=${session%:}
  printf '%s' "$name" > "$S/win.$n/name"
  printf '%s' "$id" > "$S/win.$n/launch"
  printf '%s' "$session" > "$S/win.$n/session"
  if [ -n "$id" ] && [ ! -e "$C/delay-agent" ]; then printf '%s\t77\n' "$((4000+n))" > "$S/procs/$id"; fi
  if [ -n "$print" ]; then echo "@$n %$n"; fi
  exit 0 ;;
list-panes)
  if [ -e "$C/tmux-down" ]; then echo 'protocol version mismatch (client 8, server 7)' >&2; exit 1; fi
  if [ "$2" = -a ]; then
    for d in "$S"/win.*; do
      [ -d "$d" ] || continue
      [ -e "$d/gone" ] && continue
      n=${d##*.}
      printf '%s\t%s\t%s\t0\tsh\t\t%%%s\t1\t%s\n' "$(cat "$d/session")" "$n" "$(cat "$d/name")" "$n" "$((4000+n))"
    done
    exit 0
  fi
  d="$S/win.${3#@}"
  if [ ! -d "$d" ] || [ -e "$d/gone" ]; then echo "can't find window: $3" >&2; exit 1; fi
  n=${d##*.}
  case "$5" in
    *pane_dead*) printf '%%%s\t%s\t0\n' "$n" "$((4000+n))" ;;
    *) printf '%%%s\t%s\t%s\t\t\n' "$n" "$((4000+n))" "$(cat "$d/launch")" ;;
  esac
  exit 0 ;;
set-window-option)
  if [ -e "$C/fail-$4" ]; then echo "fake tmux: refused $4" >&2; exit 1; fi
  exit 0 ;;
esac
exit 0
`

// refineFakeRuntime is docker and podman: `ps` lists the running containers
// (ctl/containers) and the launch-ID probe prints the process a launch carries
// (procs/<id>), so a test decides whether the agent is running.
const refineFakeRuntime = `#!/bin/sh
S=@FAKE@; C=@CTL@
case "$1" in
ps)
  if [ -e "$C/runtime-down" ]; then echo 'Cannot connect to the container daemon' >&2; exit 1; fi
  cat "$C/containers" 2>/dev/null
  exit 0 ;;
exec)
  if [ -e "$C/probe-fails" ]; then echo 'Error response from daemon: No such container' >&2; exit 1; fi
  if [ -f "$S/procs/$9" ]; then cat "$S/procs/$9"; fi
  exit 0 ;;
esac
exit 0
`

// refineFakeGh answers the ReadOutcomes query for issue 42 with ctl/issue-state
// (OPEN or CLOSED) and fails when there is none.
const refineFakeGh = `#!/bin/sh
printf '%s\000' "$#" "$@" >> @LOG@
st=$(cat @CTL@/issue-state 2>/dev/null) || { echo 'gh: not authenticated' >&2; exit 1; }
printf '{"data":{"repository":{"defaultBranchRef":{"name":"main"},"n42":{"__typename":"Issue","state":"%s","timelineItems":{"nodes":[]},"closedByPullRequestsReferences":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}\n' "$st"
`

// refineFakeHerdrCore is herdr-core: `run` creates a terminal that remembers its
// --name and the launch-ID positional of the launcher script, and refuses (exit 1,
// nothing created) a non-empty --name a live terminal already holds, as Core's
// documented "unique among live terminals" rule says (#1669); a terminal marked
// gone no longer holds its name. A terminal marked finished is still listed, in
// state finished, but no longer holds its name either (#2028); gone wins over
// finished. `get` resolves an address or a terminal name
// (Present, Absent as exit 3, Unreachable as exit 9). The calling app terminal
// (#1778, address tcaller) answers with the verbatim reply in ctl/caller-reply.
// ctl/terminal-pid replaces the pid every terminal reports (#1743).
const refineFakeHerdrCore = `#!/bin/sh
printf '%s\000' "$#" "$@" >> @LOG@
S=@FAKE@; C=@CTL@
# emit prints the Core-owned fields of a terminal (#1799): its address, name,
# pid (the test process, from $FAKE_TERMINAL_PID, so the host evidence reads a real
# live process, unless ctl/terminal-pid names another), created_ms (n*1000) and
# state (finished when the terminal directory holds a finished file, else live).
emit() {
  pid=$FAKE_TERMINAL_PID
  if [ -e "$C/terminal-pid" ]; then pid=$(cat "$C/terminal-pid"); fi
  state=live
  if [ -e "$1/finished" ]; then state=finished; fi
  printf '{"address":"t%s","name":"%s","pid":%s,"created_ms":%s,"state":"%s"}\n' "$2" "$(cat "$1/name")" "$pid" "$(($2*1000))" "$state"
}
case "$1" in
get)
  if [ -e "$C/core-down" ]; then echo 'core server unavailable' >&2; exit 9; fi
  if [ -e "$C/caller-reply" ] && [ "$2" = tcaller ]; then cat "$C/caller-reply"; exit 0; fi
  case "$2" in
    t*)
      d="$S/term.${2#t}"
      if [ -d "$d" ] && [ ! -e "$d/gone" ]; then emit "$d" "${2#t}"; exit 0; fi
      exit 3 ;;
    *)
      for d in "$S"/term.*; do
        [ -d "$d" ] || continue
        [ -e "$d/gone" ] && continue
        if [ "$(cat "$d/name")" = "$2" ]; then emit "$d" "${d##*.}"; exit 0; fi
      done
      exit 3 ;;
  esac ;;
--json)
  name=; launch=; st=0
  for a in "$@"; do
    case $st in
      0) case "$a" in --name) st=1 ;; cenci-run) st=3 ;; esac ;;
      1) name=$a; st=0 ;;
      3) st=4 ;;
      4) st=5 ;;
      5) launch=$a; st=9 ;;
    esac
  done
  : > "$C/launch-entered"
  while [ -e "$C/hold-launch" ]; do sleep 0.02; done
  if [ -n "$name" ]; then
    for d in "$S"/term.*; do
      [ -d "$d" ] || continue
      [ -e "$d/gone" ] && continue
      [ -e "$d/finished" ] && continue
      if [ "$(cat "$d/name")" = "$name" ]; then echo "herdr-core: terminal name already in use: $name" >&2; exit 1; fi
    done
  fi
  n=1; while ! mkdir "$S/term.$n" 2>/dev/null; do n=$((n+1)); done
  printf '%s' "$name" > "$S/term.$n/name"
  printf '%s' "$launch" > "$S/term.$n/launch"
  if [ -n "$name" ] && [ ! -e "$C/delay-agent" ]; then printf '%s\t77\n' "$((5000+n))" > "$S/procs/$launch"; fi
  if [ -e "$C/bad-receipt" ]; then echo 'no-json'; exit 0; fi
  printf '{"address":"t%s","state":"live"}\n' "$n"
  exit 0 ;;
esac
exit 0
`

// refineWorld is one test's isolated fake host: a fake tmux, herdr-core, container
// runtime and gh on PATH, a live events socket (so no daemon is spawned) and a
// private XDG_STATE_HOME the refine-run records land in.
type refineWorld struct {
	t                       *testing.T
	backend                 string // "tmux" or "herdr"
	binDir, ctlDir, fakeDir string
	stateHome, socketDir    string
	home                    string
	env                     []string
	tmuxLog, coreLog, ghLog string
	cenciBin                string // the fake `cenci` a Herdr launch resolves
	containers              []string
	// workflow is the workflow the world's helpers launch: refine, or implement
	// (#1704). The helpers' names say refine for history.
	workflow string
	// form is how the world's helpers ask for the run: --remote-control (the zero
	// value) or an ordinary launch (#1743).
	form launchForm
}

// launchForm is how a shared scenario's calls ask for their run (#1743): with
// --remote-control, or as an ordinary launch with no Remote Control request, which
// only Herdr Core tracks.
type launchForm int

const (
	formRemoteControl launchForm = iota
	formOrdinary
)

// newFormWorld is newRefineWorld whose calls use form. An ordinary form on tmux is a
// test-setup error: tmux tracks only a Remote Control run.
func newFormWorld(t *testing.T, backend string, form launchForm) *refineWorld {
	t.Helper()
	if form == formOrdinary && backend != "herdr" {
		t.Fatal("test setup: an ordinary launch is tracked on Herdr Core only")
	}
	w := newRefineWorld(t, backend)
	w.form = form
	return w
}

// sessionFor is the Remote Control session name of ownerRepo's run of issue, ""
// for an ordinary launch.
func (w *refineWorld) sessionFor(ownerRepo string, issue int) string {
	if w.form == formOrdinary {
		return ""
	}
	name := fmt.Sprintf("%s #%d", ownerRepo, issue)
	if w.workflow == "implement" {
		name += " implement"
	}
	return name
}

// requestedBy is the requestedBy value of the world's form.
func (w *refineWorld) requestedBy() string {
	if w.form == formOrdinary {
		return "none"
	}
	return "flag"
}

// shownName is the name the human form prints for a run: its session name, else its
// terminal's.
func shownName(res refineResult) string {
	if res.SessionName != "" {
		return res.SessionName
	}
	return res.Terminal.Name
}

func newRefineWorld(t *testing.T, backend string) *refineWorld {
	t.Helper()
	root := t.TempDir()
	w := &refineWorld{
		t: t, backend: backend, workflow: "refine",
		binDir: filepath.Join(root, "bin"), ctlDir: filepath.Join(root, "ctl"), fakeDir: filepath.Join(root, "fake"),
		stateHome: filepath.Join(root, "state"),
		tmuxLog:   filepath.Join(root, "tmux.log"), coreLog: filepath.Join(root, "core.log"), ghLog: filepath.Join(root, "gh.log"),
	}
	for _, d := range []string{w.binDir, w.ctlDir, filepath.Join(w.fakeDir, "procs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(w.stateHome, 0o700); err != nil {
		t.Fatal(err)
	}
	w.install("tmux", refineFakeTmux, w.tmuxLog)
	w.install("herdr-core", refineFakeHerdrCore, w.coreLog)
	w.install("gh", refineFakeGh, w.ghLog)
	w.install("docker", refineFakeRuntime, "")
	w.install("podman", refineFakeRuntime, "")
	if backend == "herdr" {
		w.cenciBin = filepath.Join(w.binDir, "cenci")
		exectest.WriteExecutable(t, w.cenciBin, "#!/bin/sh\nexit 0\n")
	}
	env, home, socketDir := openTestEnv(t, w.binDir, writeAssetFixture(t))
	w.home, w.socketDir = home, socketDir
	// Nothing ambient reaches the child: its own state directory, no inherited
	// pane, attended pin, Herdr terminal or gh credential.
	w.env = append(env,
		"XDG_STATE_HOME="+w.stateHome,
		"CENCI_ATTENDED=", "CENCI_ATTENDED_ORIGIN=", "HC_TERMINAL_ID=", "HC_TERMINAL_SOCKET=",
		// The pid the fake herdr-core reports for every terminal: this test process,
		// a real live process whose start and parent the host evidence reads.
		"FAKE_TERMINAL_PID="+strconv.Itoa(os.Getpid()),
		"GH_TOKEN=", "GITHUB_TOKEN=", "GH_ENTERPRISE_TOKEN=", "GITHUB_ENTERPRISE_TOKEN=", "GH_HOST=",
		"GH_CONFIG_DIR="+filepath.Join(home, "gh"),
	)
	if backend == "herdr" {
		w.env = append(w.env, "TMUX=", "TMUX_PANE=")
	}
	return w
}

func (w *refineWorld) install(name, script, log string) {
	w.t.Helper()
	body := strings.NewReplacer("@FAKE@", exectest.ShellQuote(w.fakeDir), "@CTL@", exectest.ShellQuote(w.ctlDir), "@LOG@", exectest.ShellQuote(log)).Replace(script)
	exectest.WriteExecutable(w.t, filepath.Join(w.binDir, name), body)
}

// repo creates a git checkout named name whose origin is github.com/<ownerRepo>
// and lists its sandbox container as running.
func (w *refineWorld) repo(name, ownerRepo string) string {
	w.t.Helper()
	dir := remoteControlRepo(w.t, name, "https://github.com/"+ownerRepo+".git")
	w.containers = append(w.containers, launcher.ComputeScope("claude", "", dir, w.home).ContainerName)
	w.writeCtl("containers", strings.Join(w.containers, "\n")+"\n")
	return dir
}

func (w *refineWorld) writeCtl(name, content string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.ctlDir, name), []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *refineWorld) ctl(name string) { w.t.Helper(); w.writeCtl(name, "") }

func (w *refineWorld) clearCtl(name string) {
	w.t.Helper()
	if err := os.Remove(filepath.Join(w.ctlDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
}

// setIssueState is what the fake gh reports the ticket as: OPEN or CLOSED.
func (w *refineWorld) setIssueState(state string) { w.t.Helper(); w.writeCtl("issue-state", state) }

// cenciRun is one finished `cenci` process.
type cenciRun struct {
	stdout, stderr string
	code           int
}

// execCenci runs the built binary with env. It never calls t.Fatal, so
// goroutines may use it.
func execCenci(t *testing.T, env []string, args ...string) cenciRun {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = env
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	res := cenciRun{}
	var exitErr *exec.ExitError
	switch err := cmd.Run(); {
	case err == nil:
	case errors.As(err, &exitErr):
		res.code = exitErr.ExitCode()
	default:
		t.Errorf("running cenci %v: %v", args, err)
		res.code = -1
	}
	res.stdout, res.stderr = out.String(), errBuf.String()
	return res
}

// refineArgs is `cenci run <workflow> <issue> --remote-control --dir <repo>` (refine
// unless the world launches implement; no --remote-control for an ordinary form)
// aimed at the world's backend, plus extra flags.
func (w *refineWorld) refineArgs(repo, issue string, extra ...string) []string {
	args := w.configArgs(repo, issue, extra...)
	if w.form == formRemoteControl {
		args = slices.Insert(args, 3, "--remote-control")
	}
	return args
}

// refine runs one Remote Control call and checks that no URL leaked (P6).
func (w *refineWorld) refine(repo, issue string, extra ...string) cenciRun {
	w.t.Helper()
	res := execCenci(w.t, w.env, w.refineArgs(repo, issue, extra...)...)
	w.requireNoURL(res)
	return res
}

// refineJSON is refine --json with the one-object result decoded and shape-checked.
func (w *refineWorld) refineJSON(repo, issue string, extra ...string) (refineResult, cenciRun) {
	w.t.Helper()
	res := w.refine(repo, issue, append([]string{"--json"}, extra...)...)
	return decodeRefineResult(w.t, res), res
}

type refineTerminal struct {
	Backend  string `json:"backend"`
	Name     string `json:"name"`
	Socket   string `json:"socket"`
	Session  string `json:"session"`
	WindowID string `json:"windowId"`
	PaneID   string `json:"paneId"`
	Address  string `json:"address"`
}

type refineResult struct {
	State         string         `json:"state"`
	Previous      string         `json:"previous"`
	Runner        string         `json:"runner"`
	Repo          string         `json:"repo"`
	Issue         int            `json:"issue"`
	Workflow      string         `json:"workflow"`
	SessionName   string         `json:"sessionName"`
	Terminal      refineTerminal `json:"terminal"`
	TicketState   *string        `json:"ticketState"`
	Reopen        *string        `json:"reopen"`
	Recovery      *string        `json:"recovery"`
	NativeURL     *string        `json:"nativeUrl"`
	NativeURLNote string         `json:"nativeUrlNote"`
	LaunchID      string         `json:"launchId"`
	RequestedBy   string         `json:"requestedBy"`
	Verdict       string         `json:"verdict"`
}

var (
	refineTopKeys      = []string{"state", "previous", "runner", "repo", "issue", "workflow", "sessionName", "terminal", "ticketState", "reopen", "recovery", "nativeUrl", "nativeUrlNote", "launchId", "requestedBy", "verdict"}
	refineTerminalKeys = []string{"backend", "name", "socket", "session", "windowId", "paneId", "address"}
	launchIDPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// decodeRefineResult asserts P1's shape: stdout is exactly one JSON object on one
// line, with exactly the fixed top-level keys and the fixed seven-key terminal,
// and nativeUrl null.
func decodeRefineResult(t *testing.T, run cenciRun) refineResult {
	t.Helper()
	if strings.Count(run.stdout, "\n") != 1 || !strings.HasSuffix(run.stdout, "\n") {
		t.Fatalf("stdout = %q, want exactly one JSON line\nstderr: %q", run.stdout, run.stderr)
	}
	keysOf := func(raw []byte) (map[string]json.RawMessage, []string) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("not a JSON object: %v\n%s", err, raw)
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return m, keys
	}
	top, gotTop := keysOf([]byte(run.stdout))
	if want := slices.Sorted(slices.Values(refineTopKeys)); !slices.Equal(gotTop, want) {
		t.Fatalf("top-level keys = %q, want exactly %q", gotTop, want)
	}
	_, gotTerm := keysOf(top["terminal"])
	if want := slices.Sorted(slices.Values(refineTerminalKeys)); !slices.Equal(gotTerm, want) {
		t.Fatalf("terminal keys = %q, want exactly %q", gotTerm, want)
	}
	if string(top["nativeUrl"]) != "null" {
		t.Errorf("nativeUrl = %s, want null", top["nativeUrl"])
	}
	var res refineResult
	if err := json.Unmarshal([]byte(run.stdout), &res); err != nil {
		t.Fatal(err)
	}
	switch {
	case res.SessionName == "" && res.NativeURLNote != "":
		t.Errorf("nativeUrlNote = %q, want the empty string for a run with no Remote Control session", res.NativeURLNote)
	case res.SessionName != "" && (!strings.Contains(res.NativeURLNote, "in-app name") || !strings.Contains(res.NativeURLNote, "terminal handle")):
		t.Errorf("nativeUrlNote = %q, want the in-app name and terminal handle statement", res.NativeURLNote)
	}
	if !slices.Contains([]string{"pending", "verified", "exited", "unknown"}, res.Verdict) {
		t.Errorf("verdict = %q, want one of pending, verified, exited and unknown", res.Verdict)
	}
	return res
}

// requireNoURL is P6: no https:// URL in stdout, stderr or any record file.
func (w *refineWorld) requireNoURL(run cenciRun) {
	w.t.Helper()
	for what, text := range map[string]string{"stdout": run.stdout, "stderr": run.stderr, "a record file": w.recordsText()} {
		if strings.Contains(text, refineURLScheme) {
			w.t.Errorf("%s carries a URL: %q", what, text)
		}
	}
}

func (w *refineWorld) recordDir() string { return filepath.Join(w.stateHome, "cenci", "refine-runs") }

// records are the record files the store holds.
func (w *refineWorld) records() []string {
	w.t.Helper()
	entries, err := os.ReadDir(w.recordDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	return names
}

// recordsText is every record file's content, in name order.
func (w *refineWorld) recordsText() string {
	w.t.Helper()
	var b strings.Builder
	for _, name := range w.records() {
		data, err := os.ReadFile(filepath.Join(w.recordDir(), name))
		if err != nil {
			w.t.Fatal(err)
		}
		b.WriteString(name + "\n" + string(data))
	}
	return b.String()
}

// backendCalls is every call the fake backend (tmux or herdr-core) received, in
// order, without tmux's leading -S pair.
func (w *refineWorld) backendCalls() [][]string {
	w.t.Helper()
	log := w.tmuxLog
	if w.backend == "herdr" {
		log = w.coreLog
	}
	var calls [][]string
	for _, c := range adapterLaunchCalls(w.t, log) {
		calls = append(calls, withoutTmuxSocket(c))
	}
	return calls
}

// launches counts the calls that create a terminal: tmux new-window, or
// herdr-core run.
func (w *refineWorld) launches() int {
	w.t.Helper()
	n := 0
	for _, c := range w.backendCalls() {
		switch {
		case w.backend == "tmux" && len(c) > 0 && c[0] == "new-window":
			n++
		case w.backend == "herdr" && len(c) > 1 && c[0] == "--json" && c[1] == "run":
			n++
		}
	}
	return n
}

// newWindowCalls are the recorded tmux new-window calls.
func (w *refineWorld) newWindowCalls() [][]string {
	w.t.Helper()
	var out [][]string
	for _, c := range adapterLaunchCalls(w.t, w.tmuxLog) {
		if c = withoutTmuxSocket(c); len(c) > 0 && c[0] == "new-window" {
			out = append(out, c)
		}
	}
	return out
}

// requireReadOnlySince asserts every backend call after the first `before` was a
// read (tmux display-message or list-panes, herdr-core get).
func (w *refineWorld) requireReadOnlySince(before int) {
	w.t.Helper()
	reads := map[string][]string{"tmux": {"display-message", "list-panes"}, "herdr": {"get"}}[w.backend]
	for _, c := range w.backendCalls()[before:] {
		if len(c) == 0 || !slices.Contains(reads, c[0]) {
			w.t.Errorf("a repeat call made the write call %q", c)
		}
	}
}

// refineHandle is the terminal a launch ID is actually carried by.
type refineHandle struct{ windowID, paneID, address string }

// carriers lists the live tmux panes or Herdr terminals whose recorded launch ID
// is launchID, as the fakes kept it from the command the binary issued.
func (w *refineWorld) carriers(launchID string) []refineHandle {
	w.t.Helper()
	prefix := "win."
	if w.backend == "herdr" {
		prefix = "term."
	}
	entries, err := os.ReadDir(w.fakeDir)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []refineHandle
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		dir := filepath.Join(w.fakeDir, e.Name())
		data, _ := os.ReadFile(filepath.Join(dir, "launch"))
		if _, err := os.Stat(filepath.Join(dir, "gone")); err == nil || string(data) != launchID {
			continue
		}
		n := strings.TrimPrefix(e.Name(), prefix)
		if w.backend == "herdr" {
			out = append(out, refineHandle{address: "t" + n})
		} else {
			out = append(out, refineHandle{windowID: "@" + n, paneID: "%" + n})
		}
	}
	return out
}

// requireHandleCarriesLaunchID is P26: the terminal handle a result returns is the
// pane (tmux) or address (Herdr) that actually carries the result's launch ID.
func (w *refineWorld) requireHandleCarriesLaunchID(res refineResult) {
	w.t.Helper()
	if !launchIDPattern.MatchString(res.LaunchID) {
		w.t.Fatalf("launchId = %q, want 32 lowercase hex", res.LaunchID)
	}
	got := w.carriers(res.LaunchID)
	if len(got) != 1 {
		w.t.Fatalf("terminals carrying launch ID %s = %v, want exactly one", res.LaunchID, got)
	}
	want := refineHandle{res.Terminal.WindowID, res.Terminal.PaneID, res.Terminal.Address}
	if got[0] != want {
		w.t.Errorf("terminal handle = %+v, want the one carrying the launch ID: %+v", want, got[0])
	}
}

// wantReopen is the `reopen` line of a result: the Claude app session of a Remote
// Control run, then on Herdr Core the terminal to open in Herdr Mobile (#1743), and
// the attach command once the terminal's handle is known.
func (w *refineWorld) wantReopen(res refineResult) string {
	var parts []string
	if res.SessionName != "" {
		parts = append(parts, fmt.Sprintf("open %q in the Claude app", res.SessionName))
	}
	switch t := res.Terminal; {
	case w.backend == "herdr" && t.Address != "":
		parts = append(parts, fmt.Sprintf("open the terminal %q at %s in Herdr Mobile (Inbox or Search)", t.Name, t.Address),
			"attach the terminal: herdr-core attach "+t.Address)
	case w.backend == "herdr":
		parts = append(parts, fmt.Sprintf("open the terminal %q in Herdr Mobile (Inbox or Search)", t.Name))
	case t.WindowID != "":
		parts = append(parts, "attach the terminal: tmux -S "+t.Socket+" attach -t ="+t.Session+":"+t.WindowID)
	}
	return strings.Join(parts, ", or ")
}

// terminalName is the name of acme/widgets' terminal for the issue: bare on tmux,
// repo-scoped on Herdr Core (#1800), where --name must be unique across repositories.
func (w *refineWorld) terminalName(issue int) string {
	key := refinerun.Key{Repo: "acme/widgets", Issue: issue, Workflow: w.workflow}
	if w.backend == "herdr" {
		return key.TerminalName()
	}
	return strconv.Itoa(issue) + "-" + w.workflow
}

// pendingTerminal is the handle a call knows before the terminal has an id.
func (w *refineWorld) pendingTerminal(issue int) refineTerminal {
	if w.backend == "herdr" {
		return refineTerminal{Backend: "herdr", Name: w.terminalName(issue)}
	}
	return refineTerminal{Backend: "tmux", Name: w.terminalName(issue), Socket: refineSocket, Session: refineSession}
}

func (w *refineWorld) terminalDir(res refineResult) string {
	w.t.Helper()
	if w.backend == "herdr" {
		return filepath.Join(w.fakeDir, "term."+strings.TrimPrefix(res.Terminal.Address, "t"))
	}
	return filepath.Join(w.fakeDir, "win."+strings.TrimPrefix(res.Terminal.WindowID, "@"))
}

func (w *refineWorld) processFile(launchID string) string {
	return filepath.Join(w.fakeDir, "procs", launchID)
}

// startAgent is the agent process starting in the container: it now carries the ID.
func (w *refineWorld) startAgent(launchID string) {
	w.t.Helper()
	if err := os.WriteFile(w.processFile(launchID), []byte("4999\t77\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// agentExits removes the process that carries the launch ID.
func (w *refineWorld) agentExits(launchID string) {
	w.t.Helper()
	if err := os.Remove(w.processFile(launchID)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *refineWorld) processCarries(launchID string) bool {
	_, err := os.Stat(w.processFile(launchID))
	return err == nil
}

// finish ends the run: its agent exits and its window or terminal is gone.
func (w *refineWorld) finish(res refineResult) {
	w.t.Helper()
	w.agentExits(res.LaunchID)
	w.writeTerminalFile(res, "gone", "")
}

// backendDown makes the backend unreadable: tmux list-panes fails, or Herdr Core
// does not answer.
func (w *refineWorld) backendDown() {
	if w.backend == "herdr" {
		w.ctl("core-down")
		return
	}
	w.ctl("tmux-down")
}

// disagree makes the terminal and the launch-ID evidence contradict each other: a
// tmux pane now carries another launch ID while a process still carries the
// run's; a Herdr address still resolves while no process carries the ID.
func (w *refineWorld) disagree(res refineResult) {
	w.t.Helper()
	if w.backend == "herdr" {
		w.agentExits(res.LaunchID)
		return
	}
	w.setPaneLaunchID(res, strings.Repeat("a", 32))
}

// setPaneLaunchID is a tmux pane that now carries another launch ID (a reused pane).
func (w *refineWorld) setPaneLaunchID(res refineResult, id string) {
	w.writeTerminalFile(res, "launch", id)
}

// restartDaemon replaces the listener on the events socket, as a restarted daemon
// would: the new one is a different listener on the same socket directory.
func (w *refineWorld) restartDaemon() {
	w.t.Helper()
	sock := filepath.Join(w.socketDir, "cenci-events.sock")
	if err := os.Remove(sock); err != nil {
		w.t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = l.Close() })
}

func requireRefine(t *testing.T, res refineResult, run cenciRun, state string, code int) {
	t.Helper()
	if res.State != state || run.code != code {
		t.Fatalf("state %q, exit %d; want %q, exit %d\nstdout: %s\nstderr: %s", res.State, run.code, state, code, run.stdout, run.stderr)
	}
}

// launchRefine makes a launch that must succeed: launched, previous none, with the
// handle P26 pins.
func (w *refineWorld) launchRefine(repo, issue string) refineResult {
	w.t.Helper()
	res, run := w.refineJSON(repo, issue)
	requireRefine(w.t, res, run, "launched", 0)
	if res.Previous != "none" {
		w.t.Errorf("previous = %q, want none", res.Previous)
	}
	w.requireHandleCarriesLaunchID(res)
	return res
}

// --- shared scenarios: every one runs on tmux (here) and on Herdr (run_herdr_test.go) ---

// P1, P6, P26: a first call launches, and reports the run in the fixed shape.
func scenarioLaunchReportsTheRun(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "launched", 0)
	if res.Previous != "none" || res.Runner != "refine" || res.Repo != "acme/widgets" || res.Issue != 42 ||
		res.Workflow != "refine" || res.SessionName != w.sessionFor("acme/widgets", 42) {
		t.Errorf("identity = %+v", res)
	}
	if res.RequestedBy != w.requestedBy() || res.Verdict != "pending" {
		t.Errorf("requestedBy = %q, verdict = %q, want %s and pending", res.RequestedBy, res.Verdict, w.requestedBy())
	}
	if res.TicketState != nil || res.Recovery != nil {
		t.Errorf("ticketState %v and recovery %v, want both null for a first launch", res.TicketState, res.Recovery)
	}
	if res.Reopen == nil || *res.Reopen != w.wantReopen(res) {
		t.Errorf("reopen = %v, want %q", res.Reopen, w.wantReopen(res))
	}
	if res.Terminal.Backend != backend || res.Terminal.Name != w.terminalName(42) {
		t.Errorf("terminal = %+v, want backend %s named %s", res.Terminal, backend, w.terminalName(42))
	}
	w.requireHandleCarriesLaunchID(res)
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1", n)
	}
	if n := len(w.records()); n != 1 {
		t.Errorf("records = %d, want 1", n)
	}
}

// P4, P26: a repeat call while the run is active launches nothing and returns the
// run's name, handle, launch ID and the reopen line; the human form prints them.
func scenarioRepeatWhileActiveReopens(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")
	calls := len(w.backendCalls())

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "active", 0)
	if res.Previous != "none" || res.Runner != "refine" || res.SessionName != first.SessionName ||
		res.Terminal != first.Terminal || res.LaunchID != first.LaunchID || res.RequestedBy != w.requestedBy() {
		t.Errorf("repeat = %+v, want the first run's name, handle and launch ID %+v", res, first)
	}
	// Only a Herdr run is verified; a tmux Active is never more than unknown evidence.
	if want := map[string]string{"herdr": "verified", "tmux": "unknown"}[backend]; res.Verdict != want {
		t.Errorf("verdict = %q, want %q", res.Verdict, want)
	}
	if res.Reopen == nil || *res.Reopen != w.wantReopen(first) {
		t.Errorf("reopen = %v, want %q", res.Reopen, w.wantReopen(first))
	}
	if res.Recovery != nil {
		t.Errorf("recovery = %q, want null", *res.Recovery)
	}
	w.requireHandleCarriesLaunchID(res)
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d after a repeat call, want still 1", n)
	}
	w.requireReadOnlySince(calls)

	human := w.refine(repo, "42")
	if want := "active: " + shownName(first) + "\nreopen: " + w.wantReopen(first) + "\n"; human.code != 0 || human.stdout != want || human.stderr != "" {
		t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr empty", human.code, human.stdout, human.stderr, want)
	}
}

// P3: callers started at the same time for one repository and issue make exactly
// one tmux new-window or herdr-core run; the rest return starting or active with
// the launching call's session name and launch ID, and the ticket is never labeled.
func scenarioConcurrentCallersLaunchOnce(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	const callers = 4
	runs := make([]cenciRun, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			runs[i] = execCenci(t, w.env, w.refineArgs(repo, "42", "--json")...)
		}()
	}
	close(start)
	wg.Wait()

	var launched []refineResult
	var states []string
	for _, run := range runs {
		w.requireNoURL(run)
		res := decodeRefineResult(t, run)
		states = append(states, res.State)
		if run.code != 0 {
			t.Errorf("a concurrent caller exited %d: %+v", run.code, res)
		}
		switch res.State {
		case "launched":
			launched = append(launched, res)
		case "starting", "active":
		default:
			t.Errorf("a concurrent caller reported %q, want launched, starting or active", res.State)
		}
		if res.SessionName != w.sessionFor("acme/widgets", 42) || res.RequestedBy != w.requestedBy() {
			t.Errorf("sessionName = %q, requestedBy = %q", res.SessionName, res.RequestedBy)
		}
	}
	t.Logf("concurrent callers reported %v", states)
	if len(launched) != 1 {
		t.Fatalf("%d callers launched, want exactly 1", len(launched))
	}
	for _, run := range runs {
		if res := decodeRefineResult(t, run); res.LaunchID != launched[0].LaunchID {
			t.Errorf("launchId = %q, want the launching call's %q", res.LaunchID, launched[0].LaunchID)
		}
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want exactly 1", n)
	}
	if n := len(w.records()); n != 1 {
		t.Errorf("records = %d, want 1", n)
	}
	if calls := adapterLaunchCalls(t, w.ghLog); len(calls) != 0 {
		t.Errorf("gh calls = %q, want none: nothing labels the ticket Working", calls)
	}
	w.requireHandleCarriesLaunchID(launched[0])
	if again, run := w.refineJSON(repo, "42"); again.State != "active" || run.code != 0 || again.Terminal != launched[0].Terminal {
		t.Errorf("repeat = %+v exit %d, want active on the launching call's handle %+v", again, run.code, launched[0].Terminal)
	}
}

// P3 without a race: while the first call is inside the backend's create call, a
// second call returns starting with the same name and launch ID and creates nothing.
func scenarioCallerDuringLaunchIsStarting(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("hold-launch")
	t.Cleanup(func() { w.clearCtl("hold-launch") })
	done := make(chan cenciRun, 1)
	go func() { done <- execCenci(t, w.env, w.refineArgs(repo, "42", "--json")...) }()
	waitForFile(t, filepath.Join(w.ctlDir, "launch-entered"), 15*time.Second)

	second, run := w.refineJSON(repo, "42")

	requireRefine(t, second, run, "starting", 0)
	if second.SessionName != w.sessionFor("acme/widgets", 42) || second.Terminal != w.pendingTerminal(42) ||
		!launchIDPattern.MatchString(second.LaunchID) || second.Verdict != "pending" || second.RequestedBy != w.requestedBy() {
		t.Errorf("starting result = %+v, want the pending handle %+v, a launch ID and verdict pending", second, w.pendingTerminal(42))
	}
	// No address yet: the Claude app session of a Remote Control run and, on Herdr
	// Core, the terminal name to open in Herdr Mobile; never an attach command.
	if second.Reopen == nil || *second.Reopen != w.wantReopen(second) || strings.Contains(*second.Reopen, "attach") {
		t.Errorf("reopen = %v, want %q", second.Reopen, w.wantReopen(second))
	}
	w.clearCtl("hold-launch")
	var first refineResult
	select {
	case r := <-done:
		w.requireNoURL(r)
		first = decodeRefineResult(t, r)
		requireRefine(t, first, r, "launched", 0)
	case <-time.After(30 * time.Second):
		t.Fatal("the launching call never finished")
	}
	if first.LaunchID != second.LaunchID {
		t.Errorf("launch IDs differ: launching %q, waiting %q", first.LaunchID, second.LaunchID)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want exactly 1", n)
	}
	if calls := adapterLaunchCalls(t, w.ghLog); len(calls) != 0 {
		t.Errorf("gh calls = %q, want none: nothing labels the ticket Working", calls)
	}
	w.requireHandleCarriesLaunchID(first)
	if again, run := w.refineJSON(repo, "42"); again.State != "active" || run.code != 0 || again.Terminal != first.Terminal {
		t.Errorf("repeat = %+v exit %d, want active on %+v", again, run.code, first.Terminal)
	}
}

// The human form of a call that arrives while the first launch is still starting
// prints `starting: <name>` and the reopen line on stdout, exits 0, creates
// nothing and prints no URL.
func scenarioCallerDuringLaunchHumanFormIsStarting(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("hold-launch")
	t.Cleanup(func() { w.clearCtl("hold-launch") })
	done := make(chan cenciRun, 1)
	go func() { done <- execCenci(t, w.env, w.refineArgs(repo, "42", "--json")...) }()
	waitForFile(t, filepath.Join(w.ctlDir, "launch-entered"), 15*time.Second)

	second := w.refine(repo, "42")

	pending := refineResult{SessionName: w.sessionFor("acme/widgets", 42), Terminal: w.pendingTerminal(42)}
	want := "starting: " + shownName(pending) + "\nreopen: " + w.wantReopen(pending) + "\n"
	if second.code != 0 || second.stdout != want || second.stderr != "" {
		t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr empty", second.code, second.stdout, second.stderr, want)
	}
	w.clearCtl("hold-launch")
	select {
	case r := <-done:
		w.requireNoURL(r)
		requireRefine(t, decodeRefineResult(t, r), r, "launched", 0)
	case <-time.After(30 * time.Second):
		t.Fatal("the launching call never finished")
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want exactly 1: the starting call created nothing", n)
	}
}

// P7: when the evidence cannot be trusted nothing launches, the record is kept
// and the call is unknown (exit 1) with a recovery line.
func scenarioUnprovableStateIsUnknown(t *testing.T, backend string, form launchForm) {
	for _, tc := range []struct {
		name    string
		perturb func(w *refineWorld, first refineResult)
	}{
		{"backend unreadable", func(w *refineWorld, _ refineResult) { w.backendDown() }},
		{"container probe fails", func(w *refineWorld, _ refineResult) { w.ctl("probe-fails") }},
		{"terminal and launch-ID evidence disagree", func(w *refineWorld, first refineResult) { w.disagree(first) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, backend, form)
			repo := w.repo("widgets", "acme/widgets")
			first := w.launchRefine(repo, "42")
			recordBefore := w.recordsText()
			tc.perturb(w, first)

			res, run := w.refineJSON(repo, "42")

			requireRefine(t, res, run, "unknown", 1)
			if res.Previous != "none" || res.Runner != "refine" || res.LaunchID != first.LaunchID || res.Terminal != first.Terminal ||
				res.Verdict != "unknown" || res.RequestedBy != w.requestedBy() {
				t.Errorf("unknown result = %+v, want the kept record's launch ID and handle %+v", res, first)
			}
			if res.Reopen != nil {
				t.Errorf("reopen = %q, want null for an unknown state", *res.Reopen)
			}
			named := fmt.Sprintf("close the terminal named %q", w.terminalName(42))
			if res.Recovery == nil || !strings.Contains(*res.Recovery, named) ||
				!strings.Contains(*res.Recovery, "wait for the backend") || !strings.Contains(*res.Recovery, "run this command again") {
				t.Errorf("recovery = %v, want: close the named terminal or wait for the backend, then run again", res.Recovery)
			}
			if n := w.launches(); n != 1 {
				t.Errorf("launches = %d, want 1: nothing launches on unknown", n)
			}
			if got := w.recordsText(); got != recordBefore {
				t.Errorf("the record changed:\n%s\nwas:\n%s", got, recordBefore)
			}

			human := w.refine(repo, "42")
			if human.code != 1 || human.stdout != "" || !strings.HasPrefix(human.stderr, "cenci run: unknown: ") ||
				!strings.Contains(human.stderr, "\nrecovery: "+named) {
				t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 1 with the unknown reason and the recovery line on stderr", human.code, human.stdout, human.stderr)
			}
			if n := w.launches(); n != 1 {
				t.Errorf("launches = %d after the human call, want 1", n)
			}
		})
	}
}

// P9: after the launching `cenci run` exited, and again after the daemon's
// listener was replaced, a repeat call returns the same name, handle and launch ID.
func scenarioRepeatSurvivesLauncherExitAndDaemonRestart(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")

	for _, step := range []string{"launcher exited", "daemon restarted"} {
		if step == "daemon restarted" {
			w.restartDaemon()
		}
		res, run := w.refineJSON(repo, "42")
		requireRefine(t, res, run, "active", 0)
		if res.SessionName != first.SessionName || res.Terminal != first.Terminal || res.LaunchID != first.LaunchID {
			t.Errorf("after %s: %+v, want the first run's name, handle and launch ID %+v", step, res, first)
		}
		w.requireHandleCarriesLaunchID(res)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1", n)
	}
}

// P8 at the binary: after the run's exit is confirmed a retry deletes the record,
// re-reads the ticket's open/closed state and launches a fresh run.
func scenarioRetryAfterConfirmedExitRelaunches(t *testing.T, backend string, form launchForm) {
	for _, tc := range []struct{ gh, want string }{{"OPEN", "open"}, {"CLOSED", "closed"}} {
		t.Run(tc.want, func(t *testing.T) {
			w := newFormWorld(t, backend, form)
			repo := w.repo("widgets", "acme/widgets")
			first := w.launchRefine(repo, "42")
			w.finish(first)
			w.setIssueState(tc.gh)

			res, run := w.refineJSON(repo, "42")

			requireRefine(t, res, run, "launched", 0)
			if res.Previous != "finished" || res.TicketState == nil || *res.TicketState != tc.want {
				t.Errorf("previous %q, ticketState %v; want finished and %q", res.Previous, res.TicketState, tc.want)
			}
			if res.LaunchID == first.LaunchID {
				t.Errorf("the retry reused launch ID %s, want a new one", res.LaunchID)
			}
			w.requireHandleCarriesLaunchID(res)
			if n := w.launches(); n != 2 {
				t.Errorf("launches = %d, want 2", n)
			}
			if got := w.recordsText(); strings.Contains(got, first.LaunchID) || !strings.Contains(got, res.LaunchID) {
				t.Errorf("records:\n%s\nwant only the new launch ID %s", got, res.LaunchID)
			}
		})
	}
}

// P20 at the binary: a ticket state that cannot be read after a confirmed exit is
// unknown and nothing launches.
func scenarioUnreadableTicketStateAfterExitIsUnknown(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")
	w.finish(first)

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "unknown", 1)
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1: nothing launches while the ticket state is unreadable", n)
	}
}

// P11: the same issue number in two repositories launches twice and keeps two
// records.
func scenarioSameNumberInTwoRepositories(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	widgets := w.repo("widgets", "acme/widgets")
	gadgets := w.repo("gadgets", "acme/gadgets")

	a := w.launchRefine(widgets, "42")
	b := w.launchRefine(gadgets, "42")

	if a.SessionName != w.sessionFor("acme/widgets", 42) || b.SessionName != w.sessionFor("acme/gadgets", 42) ||
		a.Repo != "acme/widgets" || b.Repo != "acme/gadgets" {
		t.Errorf("session names %q and %q, repos %q and %q", a.SessionName, b.SessionName, a.Repo, b.Repo)
	}
	if a.LaunchID == b.LaunchID || a.Terminal == b.Terminal {
		t.Errorf("the two runs share an identity: %+v and %+v", a, b)
	}
	if n := w.launches(); n != 2 {
		t.Errorf("launches = %d, want 2", n)
	}
	if n := len(w.records()); n != 2 {
		t.Errorf("records = %d, want 2", n)
	}
	for _, first := range []struct {
		repo string
		run  refineResult
	}{{widgets, a}, {gadgets, b}} {
		res, run := w.refineJSON(first.repo, "42")
		requireRefine(t, res, run, "active", 0)
		if res.Terminal != first.run.Terminal || res.LaunchID != first.run.LaunchID {
			t.Errorf("repeat = %+v, want its own repository's run %+v", res, first.run)
		}
	}
}

// P12: a different issue in the same repository launches while #42 is active.
func scenarioDifferentIssueLaunches(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")

	second := w.launchRefine(repo, "43")

	if second.SessionName != w.sessionFor("acme/widgets", 43) || second.Issue != 43 || second.Terminal.Name != w.terminalName(43) {
		t.Errorf("second run = %+v", second)
	}
	if second.LaunchID == first.LaunchID || second.Terminal == first.Terminal {
		t.Errorf("the two issues share an identity: %+v and %+v", first, second)
	}
	if n := w.launches(); n != 2 {
		t.Errorf("launches = %d, want 2", n)
	}
	if res, run := w.refineJSON(repo, "42"); res.State != "active" || run.code != 0 || res.Terminal != first.Terminal {
		t.Errorf("#42 = %+v exit %d, want it still active on %+v", res, run.code, first.Terminal)
	}
}

// P24: a phone disconnect or lost Remote Control connection changes nothing cenci
// can observe: the run's terminal is live and a process carries its launch ID, so
// a call reports it active, and only reads.
func scenarioPhoneDisconnectStaysActive(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")
	if !w.processCarries(first.LaunchID) {
		t.Fatal("precondition: a process must carry the launch ID")
	}
	calls := len(w.backendCalls())

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "active", 0)
	if res.Terminal != first.Terminal || res.LaunchID != first.LaunchID {
		t.Errorf("after the disconnect: %+v, want the run %+v", res, first)
	}
	w.requireReadOnlySince(calls)
}

func TestRunRemoteControlLaunchReportsTheRun(t *testing.T) {
	scenarioLaunchReportsTheRun(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlRepeatWhileActiveReopens(t *testing.T) {
	scenarioRepeatWhileActiveReopens(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlConcurrentCallersLaunchOnce(t *testing.T) {
	scenarioConcurrentCallersLaunchOnce(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlCallerDuringLaunchIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchIsStarting(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlCallerDuringLaunchHumanFormIsStarting(t *testing.T) {
	scenarioCallerDuringLaunchHumanFormIsStarting(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlUnprovableStateIsUnknown(t *testing.T) {
	scenarioUnprovableStateIsUnknown(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlRepeatSurvivesLauncherExitAndDaemonRestart(t *testing.T) {
	scenarioRepeatSurvivesLauncherExitAndDaemonRestart(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlRetryAfterConfirmedExitRelaunches(t *testing.T) {
	scenarioRetryAfterConfirmedExitRelaunches(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlUnreadableTicketStateAfterExitIsUnknown(t *testing.T) {
	scenarioUnreadableTicketStateAfterExitIsUnknown(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlSameNumberInTwoRepositories(t *testing.T) {
	scenarioSameNumberInTwoRepositories(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlDifferentIssueLaunches(t *testing.T) {
	scenarioDifferentIssueLaunches(t, "tmux", formRemoteControl)
}
func TestRunRemoteControlPhoneDisconnectStaysActive(t *testing.T) {
	scenarioPhoneDisconnectStaysActive(t, "tmux", formRemoteControl)
}

// --- #1743: ordinary launches on Herdr Core, --json for every tracked run ---

// writeTerminalFile sets one file of the fake terminal a result names: name (the
// terminal Core now reports at the address), gone (the terminal ended), finished (its
// program ended and Herdr Core still lists it) or launch (the launch ID a tmux pane
// now carries).
func (w *refineWorld) writeTerminalFile(res refineResult, file, content string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.terminalDir(res), file), []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// reparentableProcess starts a sleep whose parent is a shell the returned func
// kills: the sleep keeps its pid and start time but gets a new parent, so the Core
// instance its evidence recorded no longer matches. The Core instance is read from
// /proc, so this is Linux only.
func reparentableProcess(t *testing.T) (pid int, killParent func()) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the Core instance is read from /proc: Linux only")
	}
	cmd := exec.Command("/bin/sh", "-c", "sleep 600 >/dev/null 2>&1 & echo $!; wait")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(out).ReadString('\n')
	if pid, err = strconv.Atoi(strings.TrimSpace(line)); err != nil {
		t.Fatalf("reading the sleep's pid: %q: %v (read: %v)", line, err, readErr)
	}
	killParent = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL); killParent() })
	return pid, killParent
}

// requireUnknownWithoutSpawning is the fail-closed half of the unknown scenarios: a
// --json repeat reports unknown (exit 1) with a recovery line and verdict unknown,
// the human form names the fixed reason, and neither call creates a terminal.
func (w *refineWorld) requireUnknownWithoutSpawning(repo, reason string, extra ...string) {
	w.t.Helper()
	res, run := w.refineJSON(repo, "42", extra...)
	requireRefine(w.t, res, run, "unknown", 1)
	if res.Recovery == nil || res.Reopen != nil || res.Verdict != "unknown" || res.RequestedBy != w.requestedBy() {
		w.t.Errorf("unknown result = %+v, want a recovery line, no reopen, verdict unknown and requestedBy %s", res, w.requestedBy())
	}
	human := w.refine(repo, "42", extra...)
	if human.code != 1 || human.stdout != "" || !strings.HasPrefix(human.stderr, "cenci run: unknown: "+reason+"\nrecovery: ") {
		w.t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 1 and the reason %q", human.code, human.stdout, human.stderr, reason)
	}
	if n := w.launches(); n != 1 {
		w.t.Errorf("launches = %d, want 1: nothing spawns on unknown", n)
	}
}

// #1743: each of these leaves a Herdr run unprovable, so a repeat is unknown, exits
// 1 and spawns nothing. The run is proven active and verified first, so the reason
// each case ends with is its own and not, say, a confirm that recorded no evidence.
func scenarioHerdrUnknownWithoutSpawning(t *testing.T, form launchForm) {
	const replaced = "a process carries the run's launch ID but its Herdr terminal is gone or replaced"
	for _, tc := range []struct {
		name, reason string
		// arm runs before the first launch and returns the perturbation.
		arm func(w *refineWorld) func(first refineResult)
	}{
		{"unreachable Core", "the run's Herdr terminal cannot be read", func(w *refineWorld) func(refineResult) {
			return func(refineResult) { w.backendDown() }
		}},
		{"address names another terminal while the launch process is alive", replaced, func(w *refineWorld) func(refineResult) {
			return func(first refineResult) { w.writeTerminalFile(first, "name", "9-refine-0badc0de") }
		}},
		{"terminal gone while the launch process is alive", replaced, func(w *refineWorld) func(refineResult) {
			return func(first refineResult) { w.writeTerminalFile(first, "gone", "") }
		}},
		{"recorded Core instance no longer matches", "the run's Herdr terminal does not match the evidence recorded for it", func(w *refineWorld) func(refineResult) {
			pid, killParent := reparentableProcess(w.t)
			w.writeCtl("terminal-pid", strconv.Itoa(pid))
			return func(refineResult) { killParent() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", form)
			repo := w.repo("widgets", "acme/widgets")
			perturb := tc.arm(w)
			first := w.launchRefine(repo, "42")
			if before, run := w.refineJSON(repo, "42"); before.State != "active" || before.Verdict != "verified" || run.code != 0 {
				t.Fatalf("before the perturbation: %+v exit %d, want active and verified", before, run.code)
			}

			perturb(first)

			w.requireUnknownWithoutSpawning(repo, tc.reason)
		})
	}
	// A partial start: the launcher died after Core created the terminal and before it
	// confirmed, while the terminal and its launch process are alive.
	t.Run("partial start: launcher died after the spawn", func(t *testing.T) {
		w := newFormWorld(t, "herdr", form)
		repo := w.repo("widgets", "acme/widgets")
		w.ctl("hold-launch")
		t.Cleanup(func() { w.clearCtl("hold-launch") })
		launcher := exec.Command(binaryPath, w.refineArgs(repo, "42", "--json")...)
		launcher.Env = w.env
		if err := launcher.Start(); err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(w.ctlDir, "launch-entered"), 15*time.Second)
		before, run := w.refineJSON(repo, "42")
		requireRefine(t, before, run, "starting", 0)
		if before.Verdict != "pending" {
			t.Fatalf("verdict = %q while the launcher lives, want pending", before.Verdict)
		}

		_ = launcher.Process.Kill()
		_ = launcher.Wait()
		w.clearCtl("hold-launch") // the orphaned create call now makes the terminal
		deadline := time.Now().Add(15 * time.Second)
		for len(w.carriers(before.LaunchID)) != 1 || !w.processCarries(before.LaunchID) {
			if time.Now().After(deadline) {
				t.Fatal("the orphaned create call never made the terminal")
			}
			time.Sleep(20 * time.Millisecond)
		}

		w.requireUnknownWithoutSpawning(repo, "the reserving launcher died and a Herdr terminal of this run may exist")
	})
}

// A host launch whose Confirm could not read its terminal process records no
// evidence, which never proves an exit: whether the terminal is still there or gone,
// a repeat is unknown and spawns nothing (#1743).
func TestRunHerdrHostLaunchWithEmptyEvidenceNeverProvesAnExit(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		gone         bool
	}{
		{"terminal present", "the run recorded no terminal evidence to verify, so it cannot be told from a kept shell", false},
		{"terminal gone", "the run's Herdr terminal is gone or replaced but its launch processes cannot be proven gone", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			exectest.WriteExecutable(t, filepath.Join(w.binDir, "claude"), "#!/bin/sh\nexit 0\n")
			gone := exec.Command("true")
			if err := gone.Run(); err != nil {
				t.Fatal(err)
			}
			w.writeCtl("terminal-pid", strconv.Itoa(gone.Process.Pid)) // a reaped pid: unreadable at Confirm
			repo := w.repo("widgets", "acme/widgets")
			first, run := w.refineJSON(repo, "42", "--no-sandbox")
			requireRefine(t, first, run, "launched", 0)
			if tc.gone {
				w.writeTerminalFile(first, "gone", "")
			}

			w.requireUnknownWithoutSpawning(repo, tc.reason, "--no-sandbox")
		})
	}
}

// --json reports every tracked Herdr Core refine or implement launch, Remote Control
// or not: one object with requestedBy none, exit 0 for launched and active (starting:
// TestRunHerdrOrdinaryCallerDuringLaunchIsStarting) and 1 for unknown.
// --no-remote-control and a config request the launch declines (agent codex,
// --unattended, which tmux refuses with exit 2) launch the same way.
func TestRunHerdrJSONWithoutRemoteControl(t *testing.T) {
	t.Run("launched, active, unknown", func(t *testing.T) {
		w := newFormWorld(t, "herdr", formOrdinary)
		repo := w.repo("widgets", "acme/widgets")
		for _, step := range []struct {
			state, verdict string
			code           int
		}{{"launched", "pending", 0}, {"active", "verified", 0}, {"unknown", "unknown", 1}} {
			if step.state == "unknown" {
				w.backendDown()
			}
			res, run := w.refineJSON(repo, "42")
			requireRefine(t, res, run, step.state, step.code)
			if res.RequestedBy != "none" || res.Verdict != step.verdict || res.SessionName != "" || res.NativeURLNote != "" || run.stderr != "" {
				t.Errorf("%s = %+v, stderr %q; want requestedBy none, verdict %s, empty session name and note", step.state, res, run.stderr, step.verdict)
			}
		}
	})
	for _, tc := range []struct {
		name   string
		args   []string
		stderr string
	}{
		{"--no-remote-control with the key on", []string{"--no-remote-control"}, ""},
		{"config request declined for agent codex", []string{"--agent", "codex"}, `remote-control: off: not supported with agent "codex" (Claude only)` + "\n"},
		{"config request declined for --unattended", []string{"--unattended"}, "remote-control: off: not supported with --unattended\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newFormWorld(t, "herdr", formOrdinary)
			boardActionConfig(t, w, hostKeyOn)
			repo := w.repo("widgets", "acme/widgets")

			res, run := w.refineJSON(repo, "42", tc.args...)

			requireRefine(t, res, run, "launched", 0)
			if res.RequestedBy != "none" || res.SessionName != "" || run.stderr != tc.stderr {
				t.Errorf("result = %+v, stderr %q; want requestedBy none, no session and stderr %q", res, run.stderr, tc.stderr)
			}
			if strings.Contains(w.launchedArgv(), "--remote-control") {
				t.Errorf("launch argv = %q, want no Remote Control element", w.launchedArgv())
			}
		})
	}
}

// --json needs a tracked run: an untracked launch (tmux without Remote Control, a
// free-text Herdr launch) and any dry run are usage errors (exit 2, one stderr line,
// nothing on stdout) before anything is spawned or reserved.
func TestRunJSONNeedsATrackedRun(t *testing.T) {
	for _, tc := range []struct {
		name, backend string
		args          []string
		hint          string
	}{
		{"tmux launch without Remote Control", "tmux", []string{"run", "refine", "42", "--json", "--session", refineSession}, "--json needs a tracked run"},
		{"Herdr ordinary launch with --dry-run", "herdr", []string{"run", "refine", "42", "--json", "--dry-run"}, "--dry-run"},
		{"Herdr untracked free-text launch", "herdr", []string{"run", "refine", "tidy", "the", "readme", "--json"}, "--json needs a tracked run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, tc.backend)
			repo := w.repo("widgets", "acme/widgets")

			res := execCenci(t, w.env, append(tc.args, "--dir", repo)...)

			requireOneLineUsageError(t, res.stderr, res.code, w.backendCalls(), tc.hint)
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused call touched the state directory: %v", err)
			}
		})
	}
}

// A human-form result that cannot be written to stdout (a full disk) is a failure,
// not a silent exit 0: exit 1 and one path-free stderr line.
func TestRunRemoteControlFailedStdoutWriteExitsOne(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no /dev/full on this host: %v", err)
	}
	t.Cleanup(func() { _ = full.Close() })
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	w.launchRefine(repo, "42")
	cmd := exec.Command(binaryPath, w.refineArgs(repo, "42")...)
	cmd.Env = w.env
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = full, &stderr

	err = cmd.Run()

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("exit = %v, want exit code 1 for an active result that could not be written", err)
	}
	if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "cenci run: ") || strings.Contains(got, "/dev/") {
		t.Errorf("stderr = %q, want exactly one path-free `cenci run:` line", got)
	}
}

// Delayed registration: the window exists and carries the launch ID but no process
// does yet, so the run is starting; once the agent starts it is active.
func TestRunRemoteControlDelayedRegistrationIsStarting(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("delay-agent")
	first := w.launchRefine(repo, "42")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "starting", 0)
	if res.Terminal != first.Terminal || res.LaunchID != first.LaunchID {
		t.Errorf("starting result = %+v, want the launched run %+v", res, first)
	}
	w.requireHandleCarriesLaunchID(res)
	w.startAgent(first.LaunchID)
	res, run = w.refineJSON(repo, "42")
	requireRefine(t, res, run, "active", 0)
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1", n)
	}
}

// P17: the window exists but a post-spawn step fails (exit 3): the record is kept
// and the next call returns starting or unknown with no second new-window.
func TestRunRemoteControlPartialLaunchKeepsTheRecord(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	w.ctl("fail-automatic-rename")
	w.ctl("delay-agent")

	failed := w.refine(repo, "42", "--json")

	if failed.code != 3 || failed.stdout != "" || !strings.Contains(failed.stderr, "automatic-rename") {
		t.Fatalf("partial launch = exit %d, stdout %q, stderr %q; want exit 3, no JSON, the failed step named", failed.code, failed.stdout, failed.stderr)
	}
	if n := w.launches(); n != 1 || len(w.records()) != 1 {
		t.Fatalf("launches %d, records %d; want 1 window and the record kept", n, len(w.records()))
	}
	w.clearCtl("fail-automatic-rename")

	res, run := w.refineJSON(repo, "42")

	if res.State != "starting" && res.State != "unknown" {
		t.Errorf("next call = %q, want starting or unknown", res.State)
	}
	if wantCode := map[string]int{"starting": 0, "unknown": 1}[res.State]; run.code != wantCode {
		t.Errorf("exit = %d for %q, want %d", run.code, res.State, wantCode)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d after the next call, want still 1", n)
	}
	w.requireHandleCarriesLaunchID(res)
}

// A pane carrying a different launch ID is not the run's (a reused pane id): with
// no process carrying the recorded ID the run is gone, and a retry launches anew.
func TestRunRemoteControlReusedPaneIsNotTheRun(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	first := w.launchRefine(repo, "42")
	w.setPaneLaunchID(first, strings.Repeat("b", 32))
	w.agentExits(first.LaunchID)
	w.setIssueState("OPEN")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "launched", 0)
	if res.Previous != "finished" || res.LaunchID == first.LaunchID || res.Terminal == first.Terminal {
		t.Errorf("retry = %+v, want a new run replacing the first %+v", res, first)
	}
	w.requireHandleCarriesLaunchID(res)
}

// P22: --json without --remote-control is a usage error before anything spawns,
// and so is --json with --dry-run (a dry run has no state to report).
func TestRunJSONNeedsARealRemoteControlRun(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	for _, tc := range []struct {
		name string
		args []string
		hint string
	}{
		{"without --remote-control", []string{"run", "refine", "42", "--json", "--session", refineSession, "--dir", repo}, "--remote-control"},
		{"with --dry-run", []string{"run", "refine", "42", "--remote-control", "--json", "--dry-run", "--session", refineSession, "--dir", repo}, "--dry-run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := execCenci(t, w.env, tc.args...)
			requireOneLineUsageError(t, res.stderr, res.code, adapterLaunchCalls(t, w.tmuxLog), tc.hint)
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused call touched the state directory: %v", err)
			}
		})
	}
}

// --- #1703: remoteControl.refine in the host run config ---

const (
	// hostKeyOn and hostKeyOff are the host run config ($XDG_CONFIG_HOME/cenci/config.json).
	hostKeyOn  = `{"remoteControl":{"refine":true}}`
	hostKeyOff = `{"remoteControl":{"refine":false}}`

	// remoteControlSessionArg is the element Claude's native flag is given.
	remoteControlSessionArg = "--remote-control=acme/widgets #42"
)

// configArgs is `cenci run refine <issue> --dir <repo>` aimed at the world's
// backend, with no Remote Control flag: the request, if any, comes from the host
// run config.
func (w *refineWorld) configArgs(repo, issue string, extra ...string) []string {
	args := []string{"run", w.workflow, issue, "--dir", repo}
	if w.backend == "herdr" {
		args = append(args, "--backend", "herdr")
	} else {
		args = append(args, "--session", refineSession)
	}
	return append(args, extra...)
}

// byConfig runs `cenci run refine <issue>` without a Remote Control flag and checks
// that no URL leaked (P10).
func (w *refineWorld) byConfig(repo, issue string, extra ...string) cenciRun {
	w.t.Helper()
	res := execCenci(w.t, w.env, w.configArgs(repo, issue, extra...)...)
	w.requireNoURL(res)
	return res
}

// byConfigJSON is byConfig --json with the one-object result decoded.
func (w *refineWorld) byConfigJSON(repo, issue string, extra ...string) (refineResult, cenciRun) {
	w.t.Helper()
	res := w.byConfig(repo, issue, append([]string{"--json"}, extra...)...)
	return decodeRefineResult(w.t, res), res
}

// launchedArgv is the argv of the one terminal-creating call, joined for a search.
func (w *refineWorld) launchedArgv() string {
	w.t.Helper()
	calls := w.backendCalls()
	var launches []string
	for _, c := range calls {
		tmux := w.backend == "tmux" && len(c) > 0 && c[0] == "new-window"
		herdr := w.backend == "herdr" && len(c) > 1 && c[0] == "--json" && c[1] == "run"
		if tmux || herdr {
			launches = append(launches, strings.Join(c, "\x00"))
		}
	}
	if len(launches) != 1 {
		w.t.Fatalf("terminal-creating calls = %q, want exactly one", launches)
	}
	return launches[0]
}

// launchStdout is what a successful human-form launch prints on stdout: nothing on
// tmux, the terminal address on Herdr.
func (w *refineWorld) launchStdout() string {
	if w.backend == "herdr" {
		return "t1\n"
	}
	return ""
}

// requireNoRecords asserts the refusal or the plain run left no refine-run state.
func (w *refineWorld) requireNoRecords() {
	w.t.Helper()
	if n := len(w.records()); n != 0 {
		w.t.Errorf("records = %d (%s), want none", n, w.recordsText())
	}
}

// requirePlainRecords asserts what a launch with no Remote Control left: on Herdr
// Core a numbered refine or implement whose repository has a GitHub origin is
// tracked like any other run (#1800) and keeps its one record; every other launch,
// and tmux, keeps none.
func (w *refineWorld) requirePlainRecords(tracked bool) {
	w.t.Helper()
	if tracked && w.backend == "herdr" {
		if n := len(w.records()); n != 1 {
			w.t.Errorf("records = %d (%s), want the one tracked run", n, w.recordsText())
		}
		return
	}
	w.requireNoRecords()
}

// P1, P5, P7, P10: with the key on, a flag-free refine requests Remote Control: one
// run is reserved and launched with the session name, the requested note is the
// only stderr line, and --json says the config asked.
func scenarioConfigRequestLaunches(t *testing.T, backend string) {
	t.Run("human", func(t *testing.T) {
		w := newRefineWorld(t, backend)
		boardActionConfig(t, w, hostKeyOn)
		repo := w.repo("widgets", "acme/widgets")

		res := w.byConfig(repo, "42")

		if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != remoteControlNote+"\n" {
			t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr %q", res.code, res.stdout, res.stderr, w.launchStdout(), remoteControlNote+"\n")
		}
		if argv := w.launchedArgv(); !strings.Contains(argv, remoteControlSessionArg) {
			t.Errorf("launch argv = %q, want it to carry %q", argv, remoteControlSessionArg)
		}
		if n := len(w.records()); n != 1 {
			t.Errorf("records = %d, want 1 reserved run", n)
		}
	})
	t.Run("json", func(t *testing.T) {
		w := newRefineWorld(t, backend)
		boardActionConfig(t, w, hostKeyOn)
		repo := w.repo("widgets", "acme/widgets")

		res, run := w.byConfigJSON(repo, "42")

		requireRefine(t, res, run, "launched", 0)
		if res.RequestedBy != "config" {
			t.Errorf("requestedBy = %q, want config", res.RequestedBy)
		}
		if run.stderr != remoteControlNote+"\n" {
			t.Errorf("stderr = %q, want only the requested note", run.stderr)
		}
		w.requireHandleCarriesLaunchID(res)
		if !strings.Contains(w.launchedArgv(), remoteControlSessionArg) {
			t.Errorf("launch argv lacks %q", remoteControlSessionArg)
		}
	})
}

// P2, P5, P10: a config request the launch cannot honor still launches, with one
// off line naming the reason, exit 0, no session name and no record.
func scenarioConfigIneligibleRunsWithoutIt(t *testing.T, backend string) {
	for _, tc := range []struct {
		name   string
		args   []string
		origin bool // the repository has a GitHub origin
		reason string
	}{
		{"no GitHub origin", nil, false, "no GitHub origin remote (owner/repo) to name the session"},
		{"agent codex", []string{"--agent", "codex"}, true, `not supported with agent "codex" (Claude only)`},
		{"unattended", []string{"--unattended"}, true, "not supported with --unattended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, backend)
			boardActionConfig(t, w, hostKeyOn)
			repo := remoteControlRepo(t, "widgets", "")
			if tc.origin {
				repo = w.repo("widgets", "acme/widgets")
			}

			res := w.byConfig(repo, "42", tc.args...)

			wantStderr := "remote-control: off: " + tc.reason + "\n"
			if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != wantStderr {
				t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr %q", res.code, res.stdout, res.stderr, w.launchStdout(), wantStderr)
			}
			if argv := w.launchedArgv(); strings.Contains(argv, "--remote-control") {
				t.Errorf("launch argv = %q, want no Remote Control element", argv)
			}
			w.requirePlainRecords(tc.origin)
		})
	}
}

// P4, P25, P5: --no-remote-control launches plain and prints nothing, whether the
// key is on or off, and reserves nothing.
func scenarioNoRemoteControlLaunchesPlain(t *testing.T, backend string) {
	for _, tc := range []struct{ name, config string }{
		{"key on", hostKeyOn},
		{"key off", hostKeyOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, backend)
			boardActionConfig(t, w, tc.config)
			repo := w.repo("widgets", "acme/widgets")

			res := w.byConfig(repo, "42", "--no-remote-control")

			if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != "" {
				t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, no stderr", res.code, res.stdout, res.stderr, w.launchStdout())
			}
			if argv := w.launchedArgv(); strings.Contains(argv, "--remote-control") {
				t.Errorf("launch argv = %q, want no Remote Control element", argv)
			}
			w.requirePlainRecords(true)
		})
	}
}

// P6: with the key on, a second flag-free call for a run that is active or still
// starting prints state and reopen line, starts nothing and exits 0. A Herdr
// address that resolves with no process behind it is unknown, not starting
// (TestRunHerdrRemoteControlAddressWithoutProcessIsNotActive), so only tmux has
// the starting case here.
func scenarioConfigRepeatReopens(t *testing.T, backend string) {
	states := []string{"active"}
	if backend == "tmux" {
		states = append(states, "starting")
	}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			w := newRefineWorld(t, backend)
			boardActionConfig(t, w, hostKeyOn)
			repo := w.repo("widgets", "acme/widgets")
			if state == "starting" {
				w.ctl("delay-agent")
			}
			first, run := w.byConfigJSON(repo, "42")
			requireRefine(t, first, run, "launched", 0)
			calls := len(w.backendCalls())

			human := w.byConfig(repo, "42")

			want := state + ": acme/widgets #42\nreopen: " + w.wantReopen(first) + "\n"
			if human.code != 0 || human.stdout != want || human.stderr != "" {
				t.Errorf("repeat = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, no stderr", human.code, human.stdout, human.stderr, want)
			}
			if n := w.launches(); n != 1 {
				t.Errorf("launches = %d after the repeat call, want still 1", n)
			}
			w.requireReadOnlySince(calls)
		})
	}
}

func TestRunConfigRemoteControlRequestsItForRefine(t *testing.T) {
	scenarioConfigRequestLaunches(t, "tmux")
}
func TestRunConfigRemoteControlIneligibleLaunchRunsWithoutIt(t *testing.T) {
	scenarioConfigIneligibleRunsWithoutIt(t, "tmux")
}
func TestRunNoRemoteControlLaunchesPlain(t *testing.T) {
	scenarioNoRemoteControlLaunchesPlain(t, "tmux")
}
func TestRunConfigRemoteControlRepeatReopens(t *testing.T) {
	scenarioConfigRepeatReopens(t, "tmux")
}

// P3: an explicit --remote-control keeps today's strict behavior with the key on:
// an unsupported combination exits 2 and a missing GitHub origin exits 1, each
// with the existing one-line message and before anything is spawned.
func TestRunRemoteControlFlagStaysStrictWithTheKeyOn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		origin bool // the repository has a GitHub origin
		args   []string
		code   int
		want   string
	}{
		{"unattended", true, []string{"--unattended"}, 2, "cenci run: --remote-control is not supported with --unattended\n"},
		{"agent codex", true, []string{"--agent", "codex"}, 2, "cenci run: --remote-control is not supported with agent \"codex\" (Claude only)\n"},
		{"no GitHub origin", false, nil, 1, "cenci run: --remote-control needs the repository's GitHub origin remote (owner/repo) to name the session\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "tmux")
			boardActionConfig(t, w, hostKeyOn)
			repo := remoteControlRepo(t, "widgets", "")
			if tc.origin {
				repo = w.repo("widgets", "acme/widgets")
			}

			res := w.refine(repo, "42", tc.args...)

			if res.code != tc.code || res.stdout != "" || res.stderr != tc.want {
				t.Errorf("run = exit %d, stdout %q, stderr %q; want exit %d, no stdout, stderr %q", res.code, res.stdout, res.stderr, tc.code, tc.want)
			}
			if n := w.launches(); n != 0 {
				t.Errorf("launches = %d, want none: the refusal precedes the spawn", n)
			}
			w.requireNoRecords()
		})
	}
}

// P4: --remote-control with --no-remote-control is a usage error: exit 2, one
// `cenci run:` line naming both flags, and nothing is spawned, reserved or read.
func TestRunRemoteControlWithNoRemoteControlExitsTwo(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	boardActionConfig(t, w, hostKeyOn)
	repo := w.repo("widgets", "acme/widgets")

	res := execCenci(t, w.env, w.refineArgs(repo, "42", "--no-remote-control")...)

	const want = "cenci run: --remote-control conflicts with --no-remote-control\n"
	if res.code != 2 || res.stdout != "" || res.stderr != want {
		t.Errorf("run = exit %d, stdout %q, stderr %q; want exit 2, no stdout, stderr %q", res.code, res.stdout, res.stderr, want)
	}
	if calls := adapterLaunchCalls(t, w.tmuxLog); len(calls) != 0 {
		t.Errorf("tmux calls = %q, want none", calls)
	}
	if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused call touched the state directory: %v", err)
	}
}

// P19: a bool where the key's object belongs fails like a malformed "sandbox":
// the existing `parsing config <path>` error, exit 1, and nothing launched.
func TestRunMalformedRemoteControlKeyFailsWithTheParsingError(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	boardActionConfig(t, w, `{"remoteControl":true}`)
	repo := w.repo("widgets", "acme/widgets")
	configPath := filepath.Join(w.home, ".config", "cenci", "config.json")

	res := w.byConfig(repo, "42")

	if res.code != 1 || res.stdout != "" || !strings.HasPrefix(res.stderr, "cenci run: parsing config "+configPath+": ") || strings.Count(res.stderr, "\n") != 1 {
		t.Errorf("run = exit %d, stdout %q, stderr %q; want exit 1 and one `cenci run: parsing config %s` line", res.code, res.stdout, res.stderr, configPath)
	}
	if n := w.launches(); n != 0 {
		t.Errorf("launches = %d, want none", n)
	}
	w.requireNoRecords()
}

// holdIssueAsWorker puts a live dispatch worker for the issue into the capacity
// ledger, the way `cenci dispatch` records one.
func (w *refineWorld) holdIssueAsWorker(ownerRepo string, issue int) {
	w.t.Helper()
	now := time.Now().UTC()
	data, err := json.Marshal(map[string]any{
		"schema": 3,
		"entries": []capacity.Entry{{
			HolderID: "worker-1", Kind: capacity.KindImplement, Repo: ownerRepo, Ticket: issue,
			LauncherPID: os.Getpid(), Window: "42-implement", State: capacity.StateConfirmed,
			CreatedAt: now, UpdatedAt: now,
		}},
		"waits":    []capacity.Wait{},
		"quota":    capacity.LedgerQuota{},
		"handoffs": []capacity.Handoff{},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	dir := filepath.Join(w.stateHome, "cenci", "capacity")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), append(data, '\n'), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// P20: with the key on, a live dispatch worker for the same repository and issue
// yields the existing worker result and starts nothing.
func TestRunConfigRemoteControlYieldsToADispatchWorker(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	boardActionConfig(t, w, hostKeyOn)
	repo := w.repo("widgets", "acme/widgets")
	w.holdIssueAsWorker("acme/widgets", 42)

	res, run := w.byConfigJSON(repo, "42")

	requireRefine(t, res, run, "active", 0)
	if res.Runner != "worker" || res.RequestedBy != "config" {
		t.Errorf("result = %+v, want runner worker and requestedBy config", res)
	}
	if n := w.launches(); n != 0 {
		t.Errorf("launches = %d, want none: the worker holds the issue", n)
	}
	w.requireNoRecords()
}

// P21: with the key on and an eligible launch, an unreadable refine-run record is
// unknown: the reason and the recovery line on stderr, exit 1, nothing launched.
func TestRunConfigRemoteControlUnreadableRecordIsUnknown(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	boardActionConfig(t, w, hostKeyOn)
	repo := w.repo("widgets", "acme/widgets")
	if first := w.byConfig(repo, "42"); first.code != 0 {
		t.Fatalf("first launch = exit %d, stderr %q", first.code, first.stderr)
	}
	names := w.records()
	if len(names) != 1 {
		t.Fatalf("records = %v, want the one the launch wrote", names)
	}
	if err := os.WriteFile(filepath.Join(w.recordDir(), names[0]), []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := w.byConfig(repo, "42")

	if res.code != 1 || res.stdout != "" || !strings.HasPrefix(res.stderr, "cenci run: unknown: ") || !strings.Contains(res.stderr, "\nrecovery: ") {
		t.Errorf("run = exit %d, stdout %q, stderr %q; want exit 1 with the unknown reason and the recovery line on stderr", res.code, res.stdout, res.stderr)
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want still 1", n)
	}
}

// P7 and P22: a dry run says where the request came from on its own line after the
// unchanged requested line, and reserves nothing and touches no backend.
func TestRunDryRunNamesTheSourceOfTheRemoteControlRequest(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		args         []string
		wantTail     string
	}{
		{"config", hostKeyOn, nil, remoteControlNote + "\nremote-control source: config\n"},
		{"flag", hostKeyOff, []string{"--remote-control"}, remoteControlNote + "\nremote-control source: flag\n"},
		{"flag with the key on", hostKeyOn, []string{"--remote-control"}, remoteControlNote + "\nremote-control source: flag\n"},
		{"key absent", `{}`, nil, "template: built-in\nremote-control source: off\n"},
		{"key off", hostKeyOff, nil, "template: built-in\nremote-control source: off\n"},
		{"--no-remote-control", hostKeyOn, []string{"--no-remote-control"}, "template: built-in\nremote-control source: off\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "tmux")
			boardActionConfig(t, w, tc.config)
			repo := w.repo("widgets", "acme/widgets")

			res := execCenci(t, w.env, append([]string{"run", "refine", "42", "--dry-run", "--session", refineSession, "--dir", repo}, tc.args...)...)

			if res.code != 0 || res.stderr != "" || !strings.HasSuffix(res.stdout, tc.wantTail) {
				t.Errorf("dry run = exit %d, stdout %q, stderr %q; want exit 0, no stderr, stdout ending %q", res.code, res.stdout, res.stderr, tc.wantTail)
			}
			if strings.Count(res.stdout, "remote-control source:") != 1 || strings.Contains(res.stdout, "CENCI_RUN_LAUNCH_ID") || strings.Contains(res.stdout, "http") {
				t.Errorf("dry-run stdout = %q, want one source line, no launch ID and no URL", res.stdout)
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the dry run touched the state directory: %v", err)
			}
			if calls := adapterLaunchCalls(t, w.tmuxLog); len(calls) != 0 {
				t.Errorf("tmux calls = %q, want none", calls)
			}
		})
	}
}

// P7: --json needs a Remote Control run, whichever way it is requested: the flag
// or the key. Nothing requesting one, or a config request the launch cannot
// honor, is a usage error (exit 2, one line) before anything is spawned or
// reserved; with --dry-run it still is.
func TestRunJSONNeedsARemoteControlRequestFromTheFlagOrTheKey(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		origin       bool // the repository has a GitHub origin
		args         []string
		hint         string
	}{
		{"key absent", `{}`, true, nil, "--remote-control"},
		{"key off", hostKeyOff, true, nil, "--remote-control"},
		{"--no-remote-control with the key on", hostKeyOn, true, []string{"--no-remote-control"}, "--no-remote-control"},
		{"config request, no GitHub origin", hostKeyOn, false, nil, "no GitHub origin remote"},
		{"config request, agent codex", hostKeyOn, true, []string{"--agent", "codex"}, `agent "codex"`},
		{"config request, unattended", hostKeyOn, true, []string{"--unattended"}, "--unattended"},
		{"key on with --dry-run", hostKeyOn, true, []string{"--dry-run"}, "--dry-run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRefineWorld(t, "tmux")
			boardActionConfig(t, w, tc.config)
			repo := remoteControlRepo(t, "widgets", "")
			if tc.origin {
				repo = w.repo("widgets", "acme/widgets")
			}

			res := execCenci(t, w.env, w.configArgs(repo, "42", append([]string{"--json"}, tc.args...)...)...)

			requireOneLineUsageError(t, res.stderr, res.code, adapterLaunchCalls(t, w.tmuxLog), tc.hint)
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused call touched the state directory: %v", err)
			}
		})
	}
}

// P24: the key has no effect on other workflows: a review run prints no
// remote-control line, in a real run or a dry run, and reserves nothing. Claude has
// no review template, so the run is a Codex one.
func TestRunConfigRemoteControlHasNoEffectOnReview(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	boardActionConfig(t, w, hostKeyOn)
	repo := w.repo("widgets", "acme/widgets")
	args := []string{"run", "review", "42", "--agent", "codex", "--session", refineSession, "--dir", repo}

	for name, extra := range map[string][]string{"real": nil, "dry-run": {"--dry-run"}} {
		res := execCenci(t, w.env, append(slices.Clone(args), extra...)...)

		if res.code != 0 || strings.Contains(res.stdout+res.stderr, "remote-control") {
			t.Errorf("%s review = exit %d, stdout %q, stderr %q; want exit 0 and no remote-control text", name, res.code, res.stdout, res.stderr)
		}
	}
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want the one real review launch", n)
	}
	w.requireNoRecords()
}

// P21: a --remote-control dry run reserves nothing: no launch ID, no store.
func TestRunRemoteControlDryRunReservesNothing(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")

	res := execCenci(t, w.env, "run", "refine", "42", "--remote-control", "--dry-run", "--session", refineSession, "--dir", repo)

	if res.code != 0 || strings.Contains(res.stdout, "CENCI_RUN_LAUNCH_ID") || !strings.Contains(res.stdout, "cenci open -- '--remote-control=acme/widgets #42' '/cenci:refine 42'") {
		t.Errorf("dry run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(w.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dry run touched the state directory: %v", err)
	}
	if calls := adapterLaunchCalls(t, w.tmuxLog); len(calls) != 0 {
		t.Errorf("tmux calls = %q, want none", calls)
	}
}

// P23: a plain `cenci run refine 42` is not blocked by an existing record, writes
// none of its own, and launches exactly as before (no launch ID, no -P).
func TestRunWithoutRemoteControlIsNotBlockedByARecord(t *testing.T) {
	w := newRefineWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")
	w.launchRefine(repo, "42")
	recordBefore := w.recordsText()

	plain := execCenci(t, w.env, "run", "refine", "42", "--session", refineSession, "--dir", repo)

	if plain.code != 0 || plain.stdout != "" || plain.stderr != "" {
		t.Fatalf("plain run = exit %d, stdout %q, stderr %q", plain.code, plain.stdout, plain.stderr)
	}
	windows := w.newWindowCalls()
	if len(windows) != 2 {
		t.Fatalf("new-window calls = %q, want the Remote Control run's and the plain run's", windows)
	}
	wantPlain := []string{"new-window", "-d", "-t", "=work:", "-n", "42-refine", "cd " + repo + " && cenci open -- '/cenci:refine 42'"}
	if !slices.Equal(windows[1], wantPlain) {
		t.Errorf("plain new-window = %q, want %q", windows[1], wantPlain)
	}
	if got := w.recordsText(); got != recordBefore {
		t.Errorf("the plain run changed the records:\n%s\nwas:\n%s", got, recordBefore)
	}

	fresh := newRefineWorld(t, "tmux")
	freshRepo := fresh.repo("widgets", "acme/widgets")
	if res := execCenci(t, fresh.env, "run", "refine", "42", "--session", refineSession, "--dir", freshRepo); res.code != 0 {
		t.Fatalf("plain run in a fresh world = exit %d, stderr %q", res.code, res.stderr)
	}
	if _, err := os.Stat(filepath.Join(fresh.stateHome, "cenci")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a plain run created refine-run state: %v", err)
	}
}

// --- #1704: Remote Control on an attended `cenci run implement <n>` ---

const (
	implementNote       = `remote-control: requested as "acme/widgets #42 implement" (not a confirmed mobile connection)`
	implementSessionArg = "--remote-control=acme/widgets #42 implement"
	implementSession    = "acme/widgets #42 implement"
	hostImplementKeyOn  = `{"remoteControl":{"implement":true}}`
	hostImplementKeyOff = `{"remoteControl":{"implement":false}}`
)

// newImplementWorld is a refineWorld whose helpers launch `cenci run implement`.
func newImplementWorld(t *testing.T, backend string) *refineWorld {
	t.Helper()
	w := newRefineWorld(t, backend)
	w.workflow = "implement"
	return w
}

// attendedPin is the CENCI_ATTENDED value the one launch call hands the agent: on
// tmux the `CENCI_ATTENDED=<v>` assignment in the window command ("" when there is
// none), on Herdr the launcher script's first positional after cenci-run.
func (w *refineWorld) attendedPin() string {
	w.t.Helper()
	argv := strings.Split(w.launchedArgv(), "\x00")
	if w.backend == "herdr" {
		at := slices.Index(argv, "cenci-run")
		if at < 0 || len(argv) < at+2 {
			w.t.Fatalf("Herdr launch argv = %q, want the cenci-run launcher script", argv)
		}
		return argv[at+1]
	}
	cmd := argv[len(argv)-1]
	if n := strings.Count(cmd, "CENCI_ATTENDED"); n > 1 {
		w.t.Fatalf("window command = %q holds %d CENCI_ATTENDED, want at most one", cmd, n)
	}
	_, rest, ok := strings.Cut(cmd, "CENCI_ATTENDED=")
	if !ok {
		return ""
	}
	pin, _, _ := strings.Cut(rest, " ")
	return pin
}

// requireAttendedPin pins P13 on the world's backend.
func (w *refineWorld) requireAttendedPin(want string) {
	w.t.Helper()
	if got := w.attendedPin(); got != want {
		w.t.Errorf("CENCI_ATTENDED pin = %q, want %q", got, want)
	}
}

// AC1: the dry run prints the implement launch: the named element before the
// prompt, the attended pin as a command prefix, the session name in the requested
// line, the flag as the source, and no URL.
func TestRunRemoteControlImplementDryRunPrintsNamedLaunch(t *testing.T) {
	isolateRemoteControlDryRun(t)
	repo := remoteControlRepo(t, "repo", remoteControlOrigin)
	noCfg := filepath.Join(t.TempDir(), "none.json")

	stdout, stderr, code := runDryRun(t, "implement", "42", "--remote-control", "--session", "demo", "--dir", repo, "--config", noCfg)

	if code != 0 || stderr != "" {
		t.Fatalf("dry-run = %d, stderr %q, stdout:\n%s", code, stderr, stdout)
	}
	line := exectest.DryRunCommand(t, stdout)
	wantLine := "cd " + repo + " && CENCI_ATTENDED=1 cenci open -- '--remote-control=acme/widgets #42 implement' '/cenci:implement 42'"
	if line != wantLine {
		t.Errorf("command = %q, want %q", line, wantLine)
	}
	lines := strings.Split(stdout, "\n")
	if !slices.Contains(lines, "window:  42-implement") || !slices.Contains(lines, implementNote) || !slices.Contains(lines, "remote-control source: flag") {
		t.Errorf("stdout lacks the 42-implement window, the requested line or the flag source:\n%s", stdout)
	}
	if strings.Contains(stdout+stderr, "http") {
		t.Errorf("output leaks a URL:\n%s%s", stdout, stderr)
	}
	// Element boundaries: the name and the prompt are one argument each.
	want := []string{"cenci", "open", "--", implementSessionArg, "/cenci:implement 42"}
	if got := exectest.ShellArgv(t, line, "cenci"); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// AC2: exactly one new-window named 42-implement runs the sandbox argv after a
// quoted cd, the launch ID and the CENCI_ATTENDED=1 prefix, in that order, with
// the requested note on stderr only.
func TestRunRemoteControlImplementSpawnsOneNamedWindowAndPinsAttended(t *testing.T) {
	w := newImplementWorld(t, "tmux")
	repo := w.repo("my repo", "acme/widgets")

	res := w.refine(repo, "42")

	if res.code != 0 {
		t.Fatalf("exit = %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	newWindows := w.newWindowCalls()
	if len(newWindows) != 1 {
		t.Fatalf("new-window calls = %q, want exactly one", newWindows)
	}
	wantHead := []string{"new-window", "-d", "-P", "-F", "#{window_id} #{pane_id}", "-t", "=work:", "-n", "42-implement"}
	call := newWindows[0]
	if len(call) != len(wantHead)+1 || !slices.Equal(call[:len(wantHead)], wantHead) {
		t.Fatalf("new-window call = %q, want %q then the command", call, wantHead)
	}
	wantCmd := regexp.MustCompile("^" + regexp.QuoteMeta("cd '"+repo+"' && CENCI_RUN_LAUNCH_ID=") + "([0-9a-f]{32})" +
		regexp.QuoteMeta(" CENCI_ATTENDED=1 cenci open -- '--remote-control=acme/widgets #42 implement' '/cenci:implement 42'") + "$")
	m := wantCmd.FindStringSubmatch(call[len(wantHead)])
	if m == nil {
		t.Fatalf("new-window command = %q, want the quoted cd, the launch-ID assignment, the attended pin, then the sandbox argv", call[len(wantHead)])
	}
	if !strings.Contains(w.recordsText(), m[1]) {
		t.Errorf("the launch ID %s the window carries is not in the run record", m[1])
	}
	if res.stdout != "" || res.stderr != implementNote+"\n" {
		t.Errorf("stdout = %q, stderr = %q, want nothing and the requested note %q", res.stdout, res.stderr, implementNote)
	}
}

// P11, P13, P18: a first call launches, reports the implement run in the fixed
// shape, forwards the attended pin and keeps one record.
func scenarioImplementLaunchReportsTheRun(t *testing.T, backend string) {
	w := newImplementWorld(t, backend)
	repo := w.repo("widgets", "acme/widgets")

	res, run := w.refineJSON(repo, "42")

	requireRefine(t, res, run, "launched", 0)
	if res.Previous != "none" || res.Runner != "implement" || res.Repo != "acme/widgets" || res.Issue != 42 ||
		res.Workflow != "implement" || res.SessionName != implementSession {
		t.Errorf("identity = %+v", res)
	}
	if res.RequestedBy != "flag" {
		t.Errorf("requestedBy = %q, want flag for a --remote-control launch", res.RequestedBy)
	}
	if res.Reopen == nil || *res.Reopen != w.wantReopen(res) {
		t.Errorf("reopen = %v, want %q", res.Reopen, w.wantReopen(res))
	}
	if res.Terminal.Backend != backend || res.Terminal.Name != w.terminalName(42) {
		t.Errorf("terminal = %+v, want backend %s named %s", res.Terminal, backend, w.terminalName(42))
	}
	w.requireHandleCarriesLaunchID(res)
	if run.stderr != implementNote+"\n" {
		t.Errorf("stderr = %q, want only the requested note", run.stderr)
	}
	if argv := w.launchedArgv(); !strings.Contains(argv, implementSessionArg) {
		t.Errorf("launch argv = %q, want it to carry %q", argv, implementSessionArg)
	}
	w.requireAttendedPin("1")
	if n := w.launches(); n != 1 {
		t.Errorf("launches = %d, want 1", n)
	}
	if n := len(w.records()); n != 1 {
		t.Errorf("records = %d, want 1", n)
	}
}

// P14: a repeat call while the implement run is active or still starting launches
// nothing and returns the run's name, handle and reopen line, in both forms.
func scenarioImplementRepeatReopens(t *testing.T, backend string) {
	states := []string{"active"}
	if backend == "tmux" {
		states = append(states, "starting") // a Herdr address with no process is unknown, not starting
	}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			w := newImplementWorld(t, backend)
			repo := w.repo("widgets", "acme/widgets")
			if state == "starting" {
				w.ctl("delay-agent")
			}
			first := w.launchRefine(repo, "42")
			calls := len(w.backendCalls())

			res, run := w.refineJSON(repo, "42")

			requireRefine(t, res, run, state, 0)
			if res.Previous != "none" || res.Runner != "implement" || res.Workflow != "implement" || res.SessionName != implementSession ||
				res.Terminal != first.Terminal || res.LaunchID != first.LaunchID {
				t.Errorf("repeat = %+v, want the first run's name, handle and launch ID %+v", res, first)
			}
			if res.Reopen == nil || *res.Reopen != w.wantReopen(first) {
				t.Errorf("reopen = %v, want %q", res.Reopen, w.wantReopen(first))
			}

			human := w.refine(repo, "42")

			want := state + ": " + implementSession + "\nreopen: " + w.wantReopen(first) + "\n"
			if human.code != 0 || human.stdout != want || human.stderr != "" {
				t.Errorf("human output = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr empty", human.code, human.stdout, human.stderr, want)
			}
			if n := w.launches(); n != 1 {
				t.Errorf("launches = %d after the repeat calls, want still 1", n)
			}
			w.requireReadOnlySince(calls)
		})
	}
}

// P14: a refine run and an implement run of one ticket both launch, write two
// record files, and each repeat call reports its own run and never the other.
func scenarioRefineAndImplementAreSeparateRuns(t *testing.T, backend string, form launchForm) {
	w := newFormWorld(t, backend, form)
	repo := w.repo("widgets", "acme/widgets")
	refineRun := w.launchRefine(repo, "42")
	refineName, refineSessionName := w.terminalName(42), w.sessionFor("acme/widgets", 42)
	w.workflow = "implement"

	implementRun := w.launchRefine(repo, "42")

	if implementRun.SessionName != w.sessionFor("acme/widgets", 42) || refineRun.SessionName != refineSessionName ||
		implementRun.Terminal.Name != w.terminalName(42) || refineRun.Terminal.Name != refineName ||
		implementRun.LaunchID == refineRun.LaunchID {
		t.Errorf("implement run = %+v, refine run = %+v, want different session names, terminal names and launch IDs", implementRun, refineRun)
	}
	if n := w.launches(); n != 2 {
		t.Errorf("launches = %d, want one per workflow", n)
	}
	if n := len(w.records()); n != 2 {
		t.Errorf("records = %d, want one file per workflow", n)
	}

	for _, tc := range []struct {
		workflow string
		want     refineResult
	}{{"refine", refineRun}, {"implement", implementRun}} {
		w.workflow = tc.workflow
		res, run := w.refineJSON(repo, "42")
		requireRefine(t, res, run, "active", 0)
		if res.Runner != tc.workflow || res.Workflow != tc.workflow || res.SessionName != tc.want.SessionName ||
			res.Terminal != tc.want.Terminal || res.LaunchID != tc.want.LaunchID {
			t.Errorf("repeat %s = %+v, want that workflow's own run %+v", tc.workflow, res, tc.want)
		}
	}
	if n := w.launches(); n != 2 {
		t.Errorf("launches = %d after the repeat calls, want still 2", n)
	}
}

// P15: remoteControl.implement requests Remote Control for a flag-free implement
// run, with the pin; the refine key alone requests nothing for implement.
func scenarioImplementConfigRequest(t *testing.T, backend string) {
	t.Run("human", func(t *testing.T) {
		w := newImplementWorld(t, backend)
		boardActionConfig(t, w, hostImplementKeyOn)
		repo := w.repo("widgets", "acme/widgets")

		res := w.byConfig(repo, "42")

		if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != implementNote+"\n" {
			t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr %q", res.code, res.stdout, res.stderr, w.launchStdout(), implementNote+"\n")
		}
		if argv := w.launchedArgv(); !strings.Contains(argv, implementSessionArg) {
			t.Errorf("launch argv = %q, want it to carry %q", argv, implementSessionArg)
		}
		w.requireAttendedPin("1")
		if n := len(w.records()); n != 1 {
			t.Errorf("records = %d, want 1 reserved run", n)
		}
	})
	t.Run("json", func(t *testing.T) {
		w := newImplementWorld(t, backend)
		boardActionConfig(t, w, hostImplementKeyOn)
		repo := w.repo("widgets", "acme/widgets")

		res, run := w.byConfigJSON(repo, "42")

		requireRefine(t, res, run, "launched", 0)
		if res.RequestedBy != "config" || res.Runner != "implement" || res.Workflow != "implement" {
			t.Errorf("result = %+v, want a config-requested implement run", res)
		}
		w.requireHandleCarriesLaunchID(res)
		w.requireAttendedPin("1")
	})
	t.Run("the refine key alone requests nothing", func(t *testing.T) {
		w := newImplementWorld(t, backend)
		boardActionConfig(t, w, hostKeyOn)
		repo := w.repo("widgets", "acme/widgets")

		res := w.byConfig(repo, "42")

		if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != "" {
			t.Fatalf("launch = exit %d, stdout %q, stderr %q; want a plain launch with no stderr", res.code, res.stdout, res.stderr)
		}
		if argv := w.launchedArgv(); strings.Contains(argv, "--remote-control") {
			t.Errorf("launch argv = %q, want no Remote Control element", argv)
		}
		w.requireAttendedPin("")
		w.requirePlainRecords(true)
	})
}

// P12/P15: an implement config request the launch cannot honor still launches with
// one off line, no record and no Remote Control pin (an --unattended launch keeps
// its CENCI_ATTENDED=0), and the template refusal names the implement template.
func scenarioImplementConfigIneligibleRunsWithoutIt(t *testing.T, backend string) {
	overridden := `{"remoteControl":{"implement":true},"agents":{"claude":{"workflows":{"implement":{"args":["--","/mine {ticket}"],"sandboxArgs":["--","/mine {ticket}"]}}}}}`
	for _, tc := range []struct {
		name, config string
		args         []string
		reason       string
		wantPin      string
	}{
		{"unattended", hostImplementKeyOn, []string{"--unattended"}, "not supported with --unattended", "0"},
		{"implement template override", overridden, nil,
			"not supported with a config file that overrides agents.claude.workflows.implement or agents.claude.sandboxCommand", ""},
		{"agent codex", hostImplementKeyOn, []string{"--agent", "codex"}, `not supported with agent "codex" (Claude only)`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newImplementWorld(t, backend)
			boardActionConfig(t, w, tc.config)
			repo := w.repo("widgets", "acme/widgets")

			res := w.byConfig(repo, "42", tc.args...)

			wantStderr := "remote-control: off: " + tc.reason + "\n"
			if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != wantStderr {
				t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, stderr %q", res.code, res.stdout, res.stderr, w.launchStdout(), wantStderr)
			}
			if argv := w.launchedArgv(); strings.Contains(argv, "--remote-control") {
				t.Errorf("launch argv = %q, want no Remote Control element", argv)
			}
			w.requireAttendedPin(tc.wantPin)
			w.requirePlainRecords(true)
		})
	}
}

// P15: --no-remote-control launches an implement run plain and prints nothing,
// whether the key is on or off, with no pin and no record.
func scenarioImplementNoRemoteControlLaunchesPlain(t *testing.T, backend string) {
	for _, tc := range []struct{ name, config string }{
		{"key on", hostImplementKeyOn},
		{"key off", hostImplementKeyOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newImplementWorld(t, backend)
			boardActionConfig(t, w, tc.config)
			repo := w.repo("widgets", "acme/widgets")

			res := w.byConfig(repo, "42", "--no-remote-control")

			if res.code != 0 || res.stdout != w.launchStdout() || res.stderr != "" {
				t.Fatalf("launch = exit %d, stdout %q, stderr %q; want exit 0, stdout %q, no stderr", res.code, res.stdout, res.stderr, w.launchStdout())
			}
			if argv := w.launchedArgv(); strings.Contains(argv, "--remote-control") {
				t.Errorf("launch argv = %q, want no Remote Control element", argv)
			}
			w.requireAttendedPin("")
			w.requirePlainRecords(true)
		})
	}
}

func TestRunRemoteControlImplementLaunchReportsTheRun(t *testing.T) {
	scenarioImplementLaunchReportsTheRun(t, "tmux")
}
func TestRunRemoteControlImplementRepeatReopens(t *testing.T) {
	scenarioImplementRepeatReopens(t, "tmux")
}
func TestRunRemoteControlRefineAndImplementAreSeparateRuns(t *testing.T) {
	scenarioRefineAndImplementAreSeparateRuns(t, "tmux", formRemoteControl)
}
func TestRunConfigRemoteControlRequestsItForImplement(t *testing.T) {
	scenarioImplementConfigRequest(t, "tmux")
}
func TestRunConfigRemoteControlIneligibleImplementRunsWithoutIt(t *testing.T) {
	scenarioImplementConfigIneligibleRunsWithoutIt(t, "tmux")
}
func TestRunNoRemoteControlLaunchesImplementPlain(t *testing.T) {
	scenarioImplementNoRemoteControlLaunchesPlain(t, "tmux")
}

// P16: a plain `cenci run implement` (no flag, no key) is not a Remote Control
// run: no pin, no launch ID, no record, no result lines.
func TestRunImplementWithoutRemoteControlLaunchesPlain(t *testing.T) {
	w := newImplementWorld(t, "tmux")
	repo := w.repo("widgets", "acme/widgets")

	res := execCenci(t, w.env, "run", "implement", "42", "--session", refineSession, "--dir", repo)

	if res.code != 0 || res.stdout != "" || res.stderr != "" {
		t.Fatalf("plain run = exit %d, stdout %q, stderr %q", res.code, res.stdout, res.stderr)
	}
	want := []string{"new-window", "-d", "-t", "=work:", "-n", "42-implement", "cd " + repo + " && cenci open -- '/cenci:implement 42'"}
	if windows := w.newWindowCalls(); len(windows) != 1 || !slices.Equal(windows[0], want) {
		t.Errorf("new-window calls = %q, want exactly %q", windows, want)
	}
	w.requireNoRecords()
}
