package main

// White-box tests for parseBabysitArgs, the pure argument-parsing/validation
// helper extracted from runBabysit (ticket #771). runBabysit itself cannot
// be exercised directly without side effects: a valid invocation calls
// babysit.Run (spawns the supervisor / real agent commands) and an invalid
// one calls os.Exit(2), which would kill the test binary. parseBabysitArgs
// isolates just the parsing/validation logic so both outcomes can be
// asserted without a subprocess or os.Exit.
//
// Ticket #771: `cenci babysit <pr> --agent opencode` was rejected by a stale
// two-agent whitelist even though every other surface (usage string,
// flow/README.md, install-skills.sh) accepted opencode. These tests pin the
// three names the parser accepts and the two usage-error paths so the guard
// cannot silently regress back to claude/codex only. Parsing only validates
// the name: runBabysit refuses a disabled agent after parsing.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// TestParseBabysitArgs_ValidAgents_OK covers the three agent names the
// parser accepts (claude|codex|opencode): each must parse successfully with
// the given PR carried through unchanged. The disabled-agent refusal for
// opencode happens after parsing, in runBabysit.
func TestParseBabysitArgs_ValidAgents_OK(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "opencode"} {
		t.Run(agent, func(t *testing.T) {
			opts, ok := parseBabysitArgs([]string{"123", "--agent", agent})
			if !ok {
				t.Fatalf("parseBabysitArgs(pr=123, agent=%s) ok = false, want true", agent)
			}
			if opts.PR != "123" {
				t.Errorf("PR = %q, want %q", opts.PR, "123")
			}
			if opts.Agent != agent {
				t.Errorf("Agent = %q, want %q", opts.Agent, agent)
			}
		})
	}
}

// TestParseBabysitArgs_UnknownAgent_Rejected covers the closed-set guard:
// an agent outside claude/codex/opencode must be rejected (usage error),
// proving the whitelist doesn't degrade into an open set.
func TestParseBabysitArgs_UnknownAgent_Rejected(t *testing.T) {
	_, ok := parseBabysitArgs([]string{"123", "--agent", "cursor"})
	if ok {
		t.Fatal("parseBabysitArgs(pr=123, agent=cursor) ok = true, want false (cursor is not a supported agent)")
	}
}

// TestParseBabysitArgs_MissingPR_Rejected covers the other usage-error path:
// no positional <pr> argument at all.
func TestParseBabysitArgs_MissingPR_Rejected(t *testing.T) {
	_, ok := parseBabysitArgs([]string{"--agent", "claude"})
	if ok {
		t.Fatal("parseBabysitArgs(no pr) ok = true, want false (missing <pr>)")
	}
}

// TestParseBabysitArgs_ExtraTrailingArg_Rejected locks in the existing
// rejectExtra-style behavior (unexpected trailing positional after flags)
// so the extraction didn't silently drop it.
func TestParseBabysitArgs_ExtraTrailingArg_Rejected(t *testing.T) {
	_, ok := parseBabysitArgs([]string{"123", "--agent", "claude", "unexpected"})
	if ok {
		t.Fatal("parseBabysitArgs(trailing extra arg) ok = true, want false")
	}
}

// TestParseBabysitArgs_OptionsCarryIntervalOnceStateDir is a sanity check
// that the remaining flags still flow through the extraction unchanged.
func TestParseBabysitArgs_OptionsCarryIntervalOnceStateDir(t *testing.T) {
	opts, ok := parseBabysitArgs([]string{"123", "--agent", "claude", "--interval", "5m", "--once", "--state-dir", "/tmp/x"})
	if !ok {
		t.Fatal("parseBabysitArgs ok = false, want true")
	}
	if opts.Interval != 5*time.Minute {
		t.Errorf("Interval = %v, want 5m", opts.Interval)
	}
	if !opts.Once {
		t.Error("Once = false, want true")
	}
	if opts.StateDir != "/tmp/x" {
		t.Errorf("StateDir = %q, want %q", opts.StateDir, "/tmp/x")
	}
}

// TestParseBabysitArgs_SessionAndDirCarryThrough is ticket #975's AC 2/3:
// `cenci babysit <pr> --agent <agent> --session <name> --dir <path>` must
// parse successfully and carry both new flags through into
// babysit.Options.Session/Dir unchanged -- the exact flags parent ticket
// #966 specifies for the daemon-spawn path (#977), landed here.
func TestParseBabysitArgs_SessionAndDirCarryThrough(t *testing.T) {
	opts, ok := parseBabysitArgs([]string{"123", "--agent", "claude", "--session", "work", "--dir", "/repo/root"})
	if !ok {
		t.Fatal("parseBabysitArgs ok = false, want true")
	}
	if opts.Session != "work" {
		t.Errorf("Session = %q, want %q", opts.Session, "work")
	}
	if opts.Dir != "/repo/root" {
		t.Errorf("Dir = %q, want %q", opts.Dir, "/repo/root")
	}
}

// TestBabysitAgentRefusal pins the gate runBabysit applies after parsing: a
// disabled agent keeps its own disabled text, a non-disabled agent lacking an
// arm-time workflow is refused naming it, and claude/codex pass with the real
// built-in query (#1215).
func TestBabysitAgentRefusal(t *testing.T) {
	t.Run("opencode keeps the disabled text", func(t *testing.T) {
		got := babysitAgentRefusal("opencode", run.BuiltinCapability)
		if !strings.Contains(got, "OpenCode is temporarily disabled") {
			t.Fatalf("babysitAgentRefusal(opencode) = %q, want the OpenCode disabled text", got)
		}
	})

	t.Run("a denying predicate refuses a non-disabled agent naming ci-repair", func(t *testing.T) {
		denyCIRepair := func(agent, workflow string) bool { return workflow != "ci-repair" }
		got := babysitAgentRefusal("claude", denyCIRepair)
		if got == "" || !strings.Contains(got, "ci-repair") {
			t.Fatalf("babysitAgentRefusal = %q, want a reason naming ci-repair", got)
		}
	})

	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent+" passes with the built-in capability query", func(t *testing.T) {
			if got := babysitAgentRefusal(agent, run.BuiltinCapability); got != "" {
				t.Fatalf("babysitAgentRefusal(%q) = %q, want empty", agent, got)
			}
		})
	}
}

// TestBabysitCapabilityRefusal_UsesBuiltinCapabilityQuery pins the real query
// runBabysit hands to babysit.CapabilityRefusal (#1215): claude and codex have
// built-in babysit-attention, babysit-review and ci-repair; opencode (disabled,
// no workflows) and a custom agent do not. A config.json that defines
// fakeagent's workflows must not change the answer, because unattended arming
// accepts only built-in pairs.
func TestBabysitCapabilityRefusal_UsesBuiltinCapabilityQuery(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run("accepts "+agent, func(t *testing.T) {
			if got := babysit.CapabilityRefusal(agent, run.BuiltinCapability); got != "" {
				t.Fatalf("CapabilityRefusal(%q) = %q, want empty", agent, got)
			}
		})
	}
	for _, agent := range []string{"opencode", "fakeagent"} {
		t.Run("refuses "+agent, func(t *testing.T) {
			if got := babysit.CapabilityRefusal(agent, run.BuiltinCapability); got == "" {
				t.Fatalf("CapabilityRefusal(%q) = empty, want a refusal", agent)
			}
		})
	}

	t.Run("a user-defined fakeagent config is still refused", func(t *testing.T) {
		xdg := t.TempDir()
		if err := os.MkdirAll(filepath.Join(xdg, "cenci"), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := `{"agents":{"fakeagent":{"command":"fakeagent","sandboxCommand":"cenci open","workflows":{` +
			`"babysit-attention":{"args":["x"]},"babysit-review":{"args":["x"]},"ci-repair":{"args":["x"]}}}}}`
		if err := os.WriteFile(filepath.Join(xdg, "cenci", "config.json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_CONFIG_HOME", xdg)
		fc, err := run.Load("")
		if err != nil {
			t.Fatal(err)
		}
		for _, wf := range babysit.ArmWorkflows {
			if _, ok := fc.Agents["fakeagent"].Workflows[wf]; !ok {
				t.Fatalf("fixture config does not define fakeagent %s", wf)
			}
		}
		if got := babysit.CapabilityRefusal("fakeagent", run.BuiltinCapability); got == "" {
			t.Fatal("a config.json-defined agent passed the arm-time capability gate")
		}
	})
}

// TestInstallBabysitCapability_ReportsClaudeMergeRepairAvailable pins the
// predicate runBabysit wires into the supervisor (#1738): with the real
// run.BuiltinCapability, (claude, merge-repair) is available. Nothing is
// installed before, so the supervisor would hold every conflicting PR.
func TestInstallBabysitCapability_ReportsClaudeMergeRepairAvailable(t *testing.T) {
	restoreSeam := babysit.SetWorkflowCapability(nil)
	defer restoreSeam()
	if got := babysit.InstalledMergeRepairRefusal(); got == "" {
		t.Fatal("precondition: with no predicate installed the refusal must be non-empty")
	}

	restore := installBabysitCapability()
	defer restore()

	if got := babysit.InstalledMergeRepairRefusal(); got != "" {
		t.Fatalf("InstalledMergeRepairRefusal() = %q, want empty with the real run.BuiltinCapability", got)
	}
}

// #1431: `--tmux-socket <path>` names the server the recorded --session lives
// on. A value that fails the tmux.ValidSocket shape check is a usage error (the
// caller prints babysitUsage and exits 2), never a silent fallback.
func TestParseBabysitArgs_TmuxSocketFlag(t *testing.T) {
	opts, ok := parseBabysitArgs([]string{"123", "--agent", "claude", "--session", "work", "--tmux-socket", "/tmp/tmux-1000/cenci"})
	if !ok {
		t.Fatal("parseBabysitArgs with an absolute --tmux-socket ok = false, want true")
	}
	if opts.TmuxSocket != "/tmp/tmux-1000/cenci" || opts.Session != "work" {
		t.Errorf("opts = %+v, want TmuxSocket /tmp/tmux-1000/cenci and Session work", opts)
	}

	for _, bad := range []string{"relative/tmux.sock", "/tmp/tmux-1000/a\tb", "/tmp/tmux-1000/a\nb"} {
		if _, ok := parseBabysitArgs([]string{"123", "--agent", "claude", "--tmux-socket", bad}); ok {
			t.Errorf("parseBabysitArgs(--tmux-socket %q) ok = true, want false (shape check)", bad)
		}
	}

	opts, ok = parseBabysitArgs([]string{"123", "--agent", "claude"})
	if !ok || opts.TmuxSocket != "" {
		t.Errorf("without the flag opts = %+v, ok = %v, want an empty TmuxSocket", opts, ok)
	}
}

// The usage line documents the new flag.
func TestBabysitUsageNamesTmuxSocket(t *testing.T) {
	if !strings.Contains(babysitUsage, "--tmux-socket") {
		t.Errorf("babysitUsage = %q, want it to name --tmux-socket", babysitUsage)
	}
}

// `cenci babysit <pr> --agent claude --tmux-socket <bad>` through a real binary
// exits 2 with exactly the one-line babysit usage on stderr, before any
// supervisor state, gh call or daemon contact: a shape-invalid socket is a usage
// error, never a silent fallback to the ambient server (#1431). This file is
// package main, where main_test.go's shared binaryPath is not visible, so the test
// builds its own binary, as TestVersionStampedViaLdflags does.
func TestBabysitBadTmuxSocketExitsUsageErrorBeforeAnyState(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cenci")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build binary: %v", err)
	}

	for _, tc := range []struct{ name, socket string }{
		{"relative path", "tmux-1000/sock"},
		{"contains a tab", "/tmp/tmux-1000/a\tb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			stateDir := filepath.Join(root, "state")
			ghBin := filepath.Join(root, "bin")
			ghLog := filepath.Join(root, "gh.log")
			if err := os.MkdirAll(ghBin, 0o755); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + ghLog + "\"\nexit 1\n"
			if err := os.WriteFile(filepath.Join(ghBin, "gh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			socketDir := filepath.Join(root, "run")

			cmd := exec.Command(bin, "babysit", "123", "--agent", "claude", "--session", "work", "--tmux-socket", tc.socket, "--state-dir", stateDir)
			cmd.Env = []string{
				"PATH=" + ghBin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"HOME=" + home,
				"XDG_CONFIG_HOME=" + home,
				"XDG_STATE_HOME=" + home,
				"CENCI_SOCKET_DIR=" + socketDir,
			}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr

			err := cmd.Run()

			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
				t.Fatalf("err = %v, want exit code 2; stderr = %q", err, stderr.String())
			}
			if got := stderr.String(); got != babysitUsage+"\n" {
				t.Errorf("stderr = %q, want exactly the one-line babysit usage %q", got, babysitUsage)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			for _, side := range []string{stateDir, socketDir, home} {
				if _, statErr := os.Stat(side); !os.IsNotExist(statErr) {
					t.Errorf("a usage error left %s behind: %v", side, statErr)
				}
			}
			if data, readErr := os.ReadFile(ghLog); readErr == nil {
				t.Errorf("a usage error reached gh: %q", data)
			} else if !os.IsNotExist(readErr) {
				t.Errorf("reading gh log: %v", readErr)
			}
		})
	}
}

// #1711 P13: `cenci babysit reset <pr>` takes --session and --tmux-socket with
// the arm flags' names; either may be given alone, a leading # on the PR is
// dropped, and with no flag the target is empty (keep what is recorded).
func TestParseBabysitResetArgs_Valid(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want babysitResetArgs
	}{
		{"pr only", []string{"42"}, babysitResetArgs{PR: "42"}},
		{"pr with a hash", []string{"#42"}, babysitResetArgs{PR: "42"}},
		{"state dir only", []string{"42", "--state-dir", "/tmp/x"}, babysitResetArgs{PR: "42", StateDir: "/tmp/x"}},
		{"session alone", []string{"42", "--session", "work"}, babysitResetArgs{PR: "42", Target: babysit.ResetTarget{Session: "work"}}},
		{"socket alone", []string{"42", "--tmux-socket", "/tmp/tmux-1000/cenci"}, babysitResetArgs{PR: "42", Target: babysit.ResetTarget{TmuxSocket: "/tmp/tmux-1000/cenci"}}},
		{"both", []string{"42", "--session", " work ", "--tmux-socket", "/s/a", "--state-dir", "/d"}, babysitResetArgs{PR: "42", StateDir: "/d", Target: babysit.ResetTarget{Session: "work", TmuxSocket: "/s/a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBabysitResetArgs(tc.args)
			if err != nil {
				t.Fatalf("parseBabysitResetArgs(%q): %v", tc.args, err)
			}
			if got != tc.want {
				t.Errorf("parseBabysitResetArgs(%q) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

// Every malformed reset invocation is an error (exit 2 at the CLI) before
// anything runs: no PR, a bad PR, an extra argument, an unknown flag, a flag
// given with an empty value, and a socket that fails the arm flag's shape check.
func TestParseBabysitResetArgs_Invalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, "missing <pr>"},
		{"flag first", []string{"--session", "work"}, "missing <pr>"},
		{"non-numeric pr", []string{"abc"}, "PR must be a positive integer"},
		{"non-positive pr", []string{"0"}, "PR must be a positive integer"},
		{"extra argument", []string{"42", "extra"}, "unexpected argument"},
		{"unknown flag", []string{"42", "--bogus"}, "bogus"},
		{"empty session", []string{"42", "--session", ""}, "--session"},
		{"blank session", []string{"42", "--session", "   "}, "--session"},
		{"empty socket", []string{"42", "--tmux-socket", ""}, "--tmux-socket"},
		{"relative socket", []string{"42", "--tmux-socket", "tmux-1000/sock"}, "--tmux-socket"},
		{"socket with a tab", []string{"42", "--tmux-socket", "/tmp/tmux-1000/a\tb"}, "--tmux-socket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseBabysitResetArgs(tc.args)
			if err == nil {
				t.Fatalf("parseBabysitResetArgs(%q): err = nil, want a usage error", tc.args)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

// #1712 P14: `cenci babysit wake <pr>` through a real binary, with a fake gh
// that only answers `repo view`. A malformed invocation exits 2 with the usage
// line; every runtime refusal (inside a sandbox, no supervisor, one that is not
// running) exits 1 and writes no marker.
func TestBabysitWakeExitCodes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cenci")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build binary: %v", err)
	}
	sum := sha256.Sum256([]byte("o/r"))
	stateName := hex.EncodeToString(sum[:6]) + "-42.json"

	for _, tc := range []struct {
		name       string
		args       []string
		noStateDir bool // run without --state-dir, so args stay exactly as listed
		sandbox    string
		state      string // "" writes no state file
		wantCode   int
		wantErr    string
	}{
		{name: "no PR", args: []string{"babysit", "wake"}, noStateDir: true, wantCode: 2, wantErr: babysitWakeUsage},
		{name: "PR not a number", args: []string{"babysit", "wake", "abc"}, wantCode: 2, wantErr: babysitWakeUsage},
		{name: "extra argument", args: []string{"babysit", "wake", "42", "extra"}, wantCode: 2, wantErr: babysitWakeUsage},
		{name: "unknown flag", args: []string{"babysit", "wake", "42", "--bogus"}, wantCode: 2, wantErr: babysitWakeUsage},
		{
			name: "inside a sandbox", args: []string{"babysit", "wake", "42"}, sandbox: "1",
			state:    `{"schemaVersion":2,"pr":"42","repo":"o/r","agent":"claude","pid":1,"status":"running","wakeSupport":true}`,
			wantCode: 1, wantErr: "cenci babysit wake <pr> is host-only",
		},
		{name: "no supervisor", args: []string{"babysit", "wake", "42"}, wantCode: 1, wantErr: "no supervisor found for PR #42"},
		{
			name: "not running", args: []string{"babysit", "wake", "#42"},
			state:    `{"schemaVersion":2,"pr":"42","repo":"o/r","agent":"claude","status":"stopped","wakeSupport":true}`,
			wantCode: 1, wantErr: "not woken: the supervisor for PR #42 is not running",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			stateDir := filepath.Join(root, "state")
			ghBin := filepath.Join(root, "bin")
			if err := os.MkdirAll(ghBin, 0o755); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\ncase \"$1\" in repo) echo o/r ;; *) exit 1 ;; esac\n"
			if err := os.WriteFile(filepath.Join(ghBin, "gh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(stateDir, stateName)
			if tc.state != "" {
				if err := os.MkdirAll(stateDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(statePath, []byte(tc.state), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			args := tc.args
			if !tc.noStateDir {
				args = append(args, "--state-dir", stateDir)
			}
			cmd := exec.Command(bin, args...)
			cmd.Env = []string{
				"PATH=" + ghBin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"HOME=" + home,
				"XDG_CONFIG_HOME=" + home,
				"XDG_STATE_HOME=" + home,
				"CENCI_SOCKET_DIR=" + filepath.Join(root, "run"),
				"CENCI_SANDBOX=" + tc.sandbox,
			}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr

			err := cmd.Run()

			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.wantCode {
				t.Fatalf("err = %v, want exit code %d; stderr = %q", err, tc.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
			if _, statErr := os.Lstat(statePath + ".wake"); !os.IsNotExist(statErr) {
				t.Errorf("a refused wake left a marker (lstat err = %v)", statErr)
			}
		})
	}
}

// #1682: --backend picks the launch target on arm and reset. A tmux flag with
// --backend herdr, and any other backend, are usage errors on both commands.
func TestBabysitBackendFlag(t *testing.T) {
	for _, tc := range []struct {
		flags []string
		ok    bool
	}{
		{[]string{"--backend", "herdr"}, true},
		{[]string{"--backend", "tmux"}, true},
		{[]string{"--backend", "tmux", "--session", "work"}, true},
		{[]string{"--backend", "herdr", "--session", "work"}, false},
		{[]string{"--backend", "herdr", "--tmux-socket", "/s/a"}, false},
		{[]string{"--backend", "screen"}, false},
		{[]string{"--backend", ""}, false},
	} {
		arm, armOK := parseBabysitArgs(append([]string{"42", "--agent", "claude"}, tc.flags...))
		reset, err := parseBabysitResetArgs(append([]string{"42"}, tc.flags...))
		if armOK != tc.ok || (err == nil) != tc.ok {
			t.Errorf("%q: arm ok = %v, reset err = %v, want ok %v", tc.flags, armOK, err, tc.ok)
		}
		if tc.ok && (arm.Backend != tc.flags[1] || reset.Target.Backend != tc.flags[1]) {
			t.Errorf("%q: backend = %q and %q", tc.flags, arm.Backend, reset.Target.Backend)
		}
	}
	for _, usage := range []string{babysitUsage, babysitResetUsage} {
		if !strings.Contains(usage, "--backend herdr|tmux") {
			t.Errorf("usage %q lacks --backend", usage)
		}
	}
	bin := buildBabysitListBinary(t)
	for _, args := range [][]string{{"babysit", "42", "--agent", "claude"}, {"babysit", "reset", "42"}} {
		args = append(args, "--backend", "herdr", "--session", "work")
		if got := runBabysitListCLI(t, bin, t.TempDir(), "", args...); got.code != 2 || got.stdout != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 2", args, got.code, got.stdout, got.stderr)
		}
	}
}

// The usage lines name the new flags, so a user finds them from the error.
func TestBabysitUsageLinesNameTheLaunchTargetFlags(t *testing.T) {
	for _, want := range []string{"--session <name>", "--tmux-socket <path>", "--state-dir <dir>"} {
		if !strings.Contains(babysitResetUsage, want) {
			t.Errorf("reset usage %q lacks %q", babysitResetUsage, want)
		}
	}
	if !strings.Contains(babysitStatusUsage, "--json") {
		t.Errorf("status usage %q lacks --json", babysitStatusUsage)
	}
}

// --- cenci babysit list (#1713) ----------------------------------------------

// listCLI is one run of the real binary: its streams and exit code.
type listCLI struct {
	stdout, stderr string
	code           int
}

// buildBabysitListBinary builds the cenci binary once per test. This file is
// package main, so it cannot see main_test.go's binaryPath.
func buildBabysitListBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "cenci")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build binary: %v", err)
	}
	return bin
}

// runBabysitListCLI runs bin with an isolated home, state and socket directory
// (watch/docs/test-isolation.md), so a run never reads the developer's real
// babysit directory. stateHome is XDG_STATE_HOME and sandbox is CENCI_SANDBOX.
func runBabysitListCLI(t *testing.T, bin, stateHome, sandbox string, args ...string) listCLI {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"XDG_STATE_HOME=" + stateHome,
		"CENCI_SOCKET_DIR=" + filepath.Join(root, "run"),
		"CENCI_SANDBOX=" + sandbox,
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return listCLI{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// writeListState writes a state file under dir the way a supervisor names it.
func writeListState(t *testing.T, dir, repo, pr, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(repo))
	path := filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stoppedState(repo, pr, extra string) string {
	return `{"schemaVersion":2,"pr":"` + pr + `","repo":"` + repo + `","agent":"claude","status":"stopped","updatedAt":"2026-12-01T10:00:00Z"` + extra + `}`
}

// preHoldReasonState is a state a supervisor that predates hold reasons wrote: not
// stopped, no pid and no waitReasonSupport flag.
func preHoldReasonState(repo, pr string) string {
	return `{"schemaVersion":2,"pr":"` + pr + `","repo":"` + repo + `","agent":"claude","status":"running","updatedAt":"2026-12-01T10:00:00Z"}`
}

// P27: a missing or empty state directory prints the no-supervisors line (text)
// or `[]` (--json), exits 0 and writes nothing to stderr.
func TestBabysitListEmptyOrMissingDirectory(t *testing.T) {
	bin := buildBabysitListBinary(t)
	for _, tc := range []struct {
		name    string
		prepare func(dir string)
	}{
		{"missing directory", func(string) {}},
		{"empty directory", func(dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"only non-state files", func(dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, jsonOut := range []bool{false, true} {
			name := tc.name + " text"
			want := "No armed babysit supervisors.\n"
			args := []string{"babysit", "list"}
			if jsonOut {
				name, want = tc.name+" json", "[]\n"
				args = append(args, "--json")
			}
			t.Run(name+" via --state-dir", func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "state")
				tc.prepare(dir)
				got := runBabysitListCLI(t, bin, t.TempDir(), "", append(args, "--state-dir", dir)...)
				if got.code != 0 || got.stdout != want || got.stderr != "" {
					t.Errorf("got code %d stdout %q stderr %q, want code 0 stdout %q and no stderr", got.code, got.stdout, got.stderr, want)
				}
			})
			t.Run(name+" via XDG_STATE_HOME", func(t *testing.T) {
				home := t.TempDir()
				tc.prepare(filepath.Join(home, "cenci", "babysit"))
				got := runBabysitListCLI(t, bin, home, "", args...)
				if got.code != 0 || got.stdout != want || got.stderr != "" {
					t.Errorf("got code %d stdout %q stderr %q, want code 0 stdout %q and no stderr", got.code, got.stdout, got.stderr, want)
				}
			})
		}
	}
}

// A malformed invocation exits 2 with the usage line and prints nothing on
// stdout (docs/cli-conventions.md).
func TestBabysitListUsageErrorsExitTwo(t *testing.T) {
	bin := buildBabysitListBinary(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"extra argument", []string{"babysit", "list", "extra"}},
		{"unknown flag", []string{"babysit", "list", "--bogus"}},
		{"state-dir without a value", []string{"babysit", "list", "--state-dir"}},
		{"json with a non-boolean value", []string{"babysit", "list", "--json=maybe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runBabysitListCLI(t, bin, t.TempDir(), "", tc.args...)
			if got.code != 2 {
				t.Errorf("exit code = %d, want 2; stderr = %q", got.code, got.stderr)
			}
			if !strings.Contains(got.stderr, "cenci babysit list: usage: cenci babysit list [--json] [--state-dir <dir>]") {
				t.Errorf("stderr = %q, want the list usage line", got.stderr)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want empty", got.stdout)
			}
		})
	}
}

// P31: inside a sandbox the verb exits 1 with one line saying it is host-only,
// and prints no row even when the directory holds state.
func TestBabysitListRefusedInsideASandbox(t *testing.T) {
	bin := buildBabysitListBinary(t)
	for _, extra := range [][]string{nil, {"--json"}} {
		t.Run(strings.Join(append([]string{"list"}, extra...), " "), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			writeListState(t, dir, "o/r", "7", stoppedState("o/r", "7", ""))
			args := append([]string{"babysit", "list", "--state-dir", dir}, extra...)

			got := runBabysitListCLI(t, bin, t.TempDir(), "1", args...)

			if got.code != 1 {
				t.Errorf("exit code = %d, want 1; stderr = %q", got.code, got.stderr)
			}
			if got.stdout != "" {
				t.Errorf("stdout = %q, want empty", got.stdout)
			}
			line := strings.TrimSuffix(got.stderr, "\n")
			if line == "" || strings.Contains(line, "\n") || !strings.Contains(line, "host-only") {
				t.Errorf("stderr = %q, want exactly one line saying the verb is host-only", got.stderr)
			}
		})
	}
}

// P1: one text row per state file, sorted by repo then PR, carrying the repo, PR,
// status and hold reason; files that are not *.json are not state.
func TestBabysitListPrintsOneRowPerStateFile(t *testing.T) {
	bin := buildBabysitListBinary(t)
	dir := filepath.Join(t.TempDir(), "state")
	writeListState(t, dir, "o/b", "7", preHoldReasonState("o/b", "7"))
	writeListState(t, dir, "o/a", "12", stoppedState("o/a", "12", `,"waitReasonSupport":true,"waitReason":"workflow launch failed","waitDetail":"merge-repair attempts: 1/3"`))
	writeListState(t, dir, "o/a", "3", stoppedState("o/a", "3", `,"waitReasonSupport":true`))
	writeListState(t, dir, "o/c", "9", stoppedState("o/c", "9", ""))
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not state"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := runBabysitListCLI(t, bin, t.TempDir(), "", "babysit", "list", "--state-dir", dir)

	if got.code != 0 || got.stderr != "" {
		t.Fatalf("code %d stderr %q, want 0 and none", got.code, got.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4:\n%s", len(lines), got.stdout)
	}
	for i, prefix := range []string{
		"o/a #3 | not running | hold: -",
		"o/a #12 | not running | hold: workflow launch failed — merge-repair attempts: 1/3",
		"o/b #7 | not running | hold: not recorded",
		// The state `cenci babysit stop` leaves was written by the current binary:
		// it has no hold, so it is not an old state.
		"o/c #9 | not running | hold: -",
	} {
		if !strings.HasPrefix(lines[i], prefix) {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], prefix)
		}
	}
}

// P2: --json is one array of objects under the fixed keys, all always present.
func TestBabysitListJSONCarriesTheFixedKeys(t *testing.T) {
	bin := buildBabysitListBinary(t)
	dir := filepath.Join(t.TempDir(), "state")
	writeListState(t, dir, "o/r", "7", preHoldReasonState("o/r", "7"))

	got := runBabysitListCLI(t, bin, t.TempDir(), "", "babysit", "list", "--json", "--state-dir", dir)

	if got.code != 0 {
		t.Fatalf("exit code = %d; stderr = %q", got.code, got.stderr)
	}
	if strings.Count(got.stdout, "\n") != 1 {
		t.Errorf("stdout = %q, want one line", got.stdout)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(got.stdout), &rows); err != nil {
		t.Fatalf("stdout is not a JSON array: %v\n%s", err, got.stdout)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	for _, key := range []string{
		"repo", "pr", "status", "holdReason", "holdDetail", "clearCommand", "automergeDecision",
		"automergeStage", "automergeReason", "lastTickAt", "nextCheckAt", "probeIntervalSeconds",
	} {
		if _, ok := rows[0][key]; !ok {
			t.Errorf("key %q is missing from %v", key, rows[0])
		}
	}
	if len(rows[0]) != 12 {
		t.Errorf("row has %d keys, want exactly the 12 fixed ones: %v", len(rows[0]), rows[0])
	}
	if rows[0]["pr"] != "7" || rows[0]["repo"] != "o/r" || rows[0]["status"] != "not running" || rows[0]["holdReason"] != "not recorded" {
		t.Errorf("row = %v", rows[0])
	}
}

// P28: an unreadable or malformed state file is a `state unreadable` row (its PR
// from the file name, else `?`), the other rows still print and the verb exits 1.
func TestBabysitListUnreadableStateExitsOneAndKeepsOtherRows(t *testing.T) {
	bin := buildBabysitListBinary(t)
	dir := filepath.Join(t.TempDir(), "state")
	writeListState(t, dir, "o/r", "7", stoppedState("o/r", "7", ""))
	for name, body := range map[string]string{"deadbeef0000-9.json": "{not json", "garbage.json": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	text := runBabysitListCLI(t, bin, t.TempDir(), "", "babysit", "list", "--state-dir", dir)
	if text.code != 1 {
		t.Errorf("text: exit code = %d, want 1; stderr = %q", text.code, text.stderr)
	}
	if !strings.Contains(text.stderr, "unreadable") {
		t.Errorf("text: stderr = %q, want it to say a state file is unreadable", text.stderr)
	}
	var sawGood, sawNine, sawUnknown bool
	for _, line := range strings.Split(text.stdout, "\n") {
		switch {
		case strings.HasPrefix(line, "o/r #7 | not running"):
			sawGood = true
		case strings.Contains(line, "#9 | state unreadable"):
			sawNine = true
		case strings.Contains(line, "#? | state unreadable"):
			sawUnknown = true
		}
	}
	if !sawGood || !sawNine || !sawUnknown {
		t.Errorf("text rows: good=%v pr9=%v pr?=%v in:\n%s", sawGood, sawNine, sawUnknown, text.stdout)
	}

	asJSON := runBabysitListCLI(t, bin, t.TempDir(), "", "babysit", "list", "--json", "--state-dir", dir)
	if asJSON.code != 1 {
		t.Errorf("json: exit code = %d, want 1; stderr = %q", asJSON.code, asJSON.stderr)
	}
	var rows []struct {
		PR     string `json:"pr"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(asJSON.stdout), &rows); err != nil {
		t.Fatalf("stdout is not a JSON array: %v\n%s", err, asJSON.stdout)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.PR] = r.Status
	}
	want := map[string]string{"7": "not running", "9": "state unreadable", "?": "state unreadable"}
	if len(rows) != 3 || got["7"] != want["7"] || got["9"] != want["9"] || got["?"] != want["?"] {
		t.Errorf("json rows = %+v, want PR->status %v", rows, want)
	}
}

// A directory that cannot be listed is a runtime failure (exit 1, a stderr
// reason), never an empty list.
func TestBabysitListUnlistableDirectoryExitsOne(t *testing.T) {
	bin := buildBabysitListBinary(t)
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := runBabysitListCLI(t, bin, t.TempDir(), "", "babysit", "list", "--state-dir", notADir)

	if got.code != 1 || !strings.Contains(got.stderr, "cenci babysit list:") || got.stdout != "" {
		t.Errorf("code %d stdout %q stderr %q, want exit 1, a `cenci babysit list:` reason and no stdout", got.code, got.stdout, got.stderr)
	}
}
