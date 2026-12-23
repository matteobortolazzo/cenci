package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var binaryPath string

func TestMain(m *testing.M) {
	// Each CLI fixture supplies its own terminal identity, including when
	// developers run the suite from a real Core terminal.
	for _, k := range []string{"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SOCKET", "CENCI_HERDR_TERMINAL", "CENCI_HERDR_SCOPE"} {
		if err := os.Unsetenv(k); err != nil {
			panic(err)
		}
	}
	tmp, err := os.MkdirTemp("", "cenci-test-*")
	if err != nil {
		panic("failed to create temp dir: " + err.Error())
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// A daemon started by unrelated fixtures must never subscribe to the
	// developer's Desktop session. Live Core tests set their own environment.
	if err := os.Setenv("HC_SESSION", filepath.Base(tmp)); err != nil {
		panic(err)
	}

	binaryPath = filepath.Join(tmp, "cenci")

	// Build the binary from the current module root.
	// Host execution policy is anchored to the OS account, independently of
	// fixture HOME/XDG overrides. Isolate that account for this test binary.
	anchor := filepath.Join(tmp, "account")
	build := exec.Command("go", "build", "-ldflags", "-X 'github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher.versionAccountHomeOverride="+anchor+"'", "-o", binaryPath, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		panic("failed to build binary: " + err.Error())
	}

	// Hook-health diagnostics (#1239) live under $XDG_STATE_HOME/cenci; keep every
	// binary this suite runs away from the developer's real store
	// (watch/docs/test-isolation.md).
	if err := os.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state")); err != nil {
		panic("failed to set XDG_STATE_HOME: " + err.Error())
	}

	os.Exit(m.Run())
}

func TestUnknownSubcommand_ExitCode2(t *testing.T) {
	cmd := exec.Command(binaryPath, "garbage")
	output, err := cmd.CombinedOutput()

	// Expect a non-zero exit.
	if err == nil {
		t.Fatal("expected non-zero exit code for unknown subcommand, got 0")
	}

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v", err, err)
	}

	if exitErr.ExitCode() != 2 {
		t.Errorf("expected exit code 2, got %d", exitErr.ExitCode())
	}

	if !strings.Contains(string(output), `unknown subcommand "garbage"`) {
		t.Errorf("expected stderr to contain %q, got:\n%s",
			`unknown subcommand "garbage"`, output)
	}
}

func TestUnknownSubcommand_ErrorMessageFormat(t *testing.T) {
	cmd := exec.Command(binaryPath, "frobnicate")
	output, err := cmd.CombinedOutput()

	if err == nil {
		t.Fatal("expected non-zero exit for unknown subcommand, got 0")
	}

	if !strings.Contains(string(output), `cenci: unknown subcommand "frobnicate"`) {
		t.Errorf("expected stderr to contain %q, got:\n%s",
			`cenci: unknown subcommand "frobnicate"`, output)
	}
}

// TestFlagRouting_DashV_NoLongerRoutesToDaemon locks in the BREAKING change:
// a bare top-level flag like -v used to fall through to running the daemon
// in the foreground. It no longer does — it's an unrecognized top-level
// argument like any other, so it exits 2 immediately (no daemon spawn, no
// need for a context timeout).
func TestFlagRouting_DashV_NoLongerRoutesToDaemon(t *testing.T) {
	cmd := exec.Command(binaryPath, "-v")
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
	if strings.Contains(string(output), "cenci starting") {
		t.Errorf("-v must not route to the daemon anymore, got:\n%s", output)
	}
}

// TestBareInvocation_PrintsUsageAndExits2 locks in the BREAKING change: bare
// `cenci` used to run the daemon in the foreground. It now prints usage
// and exits 2 instead — the daemon only starts via the explicit `daemon`
// subcommand group.
func TestBareInvocation_PrintsUsageAndExits2(t *testing.T) {
	cmd := exec.Command(binaryPath)
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
	if !strings.Contains(string(output), "Usage:") {
		t.Errorf("expected usage text in output, got:\n%s", output)
	}
	if strings.Contains(string(output), "cenci starting") {
		t.Errorf("bare invocation must not route to the daemon anymore, got:\n%s", output)
	}
}

// TestHelpFlag_PrintsUsageAndExits0 covers the `help`/`-h`/`--help`
// convenience added alongside the bare-invocation BREAKING change above.
func TestHelpFlag_PrintsUsageAndExits0(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		cmd := exec.Command(binaryPath, arg)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", arg, err, output)
		}
		if !strings.Contains(string(output), "Usage:") {
			t.Errorf("%s: expected usage text, got:\n%s", arg, output)
		}
	}
}

func TestVersionSubcommandPrintsVersion(t *testing.T) {
	cmd := exec.Command(binaryPath, "version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("version: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "cenci dev") {
		t.Errorf("version output = %q, want to contain %q", output, "cenci dev")
	}
}

func TestVersionFlagsRouteToVersion(t *testing.T) {
	for _, flagArg := range []string{"--version", "-version"} {
		cmd := exec.Command(binaryPath, flagArg)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", flagArg, err, output)
		}
		if !strings.Contains(string(output), "cenci dev") {
			t.Errorf("%s output = %q, want to contain %q", flagArg, output, "cenci dev")
		}
		if strings.Contains(string(output), "unknown subcommand") {
			t.Errorf("%s output = %q, want NOT to contain %q", flagArg, output, "unknown subcommand")
		}
	}

	// Bare -v is now just an unrecognized top-level argument (see
	// TestFlagRouting_DashV_NoLongerRoutesToDaemon) — it must not print the
	// version banner either.
	cmd := exec.Command(binaryPath, "-v")
	output, _ := cmd.CombinedOutput()
	if strings.Contains(string(output), "cenci dev") {
		t.Errorf("-v output = %q, want NOT to contain %q", output, "cenci dev")
	}
}

func TestVersionStampedViaLdflags(t *testing.T) {
	stampedPath := filepath.Join(t.TempDir(), "cenci-stamped")
	build := exec.Command("go", "build", "-ldflags", "-X main.version=9.9.9-test", "-o", stampedPath, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build stamped binary: %v", err)
	}

	cmd := exec.Command(stampedPath, "version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("version: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "9.9.9-test") {
		t.Errorf("version output = %q, want to contain %q (catches a typo'd -X path)", output, "9.9.9-test")
	}
}

// TestSocketDirSubcommandPrintsResolvedDir covers the new `cenci
// socket-dir` CLI command (#217): it must print the resolved SocketDir() path
// to stdout and exit 0, so shell consumers (widget scripts, tests) don't
// reimplement the XDG-vs-fallback logic themselves.
func TestSocketDirSubcommandPrintsResolvedDir(t *testing.T) {
	socketDir := t.TempDir()
	// t.TempDir() alone is created 0755 (masked by the process umask, not
	// 0700 — see testing.common.TempDir), which is looser than
	// CENCI_SOCKET_DIR's tier-1 leaf hardening tolerates without a warning
	// (#1142's verbatim override means socketDir IS the leaf); chmod it
	// explicitly so the exact-output assertion below isn't polluted by a
	// spurious loose-permissions warning on stderr.
	if err := os.Chmod(socketDir, 0700); err != nil {
		t.Fatalf("hardening CENCI_SOCKET_DIR %q: %v", socketDir, err)
	}
	cmd := exec.Command(binaryPath, "socket-dir")
	cmd.Env = append(os.Environ(), "CENCI_SOCKET_DIR="+socketDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("socket-dir: %v\n%s", err, output)
	}

	// Verbatim override semantics (#1142): the resolved dir is the override
	// value itself, with no appended "cenci/" segment.
	want := socketDir
	got := strings.TrimSpace(string(output))
	if got != want {
		t.Errorf("socket-dir output = %q, want %q", got, want)
	}
}

// TestSocketDirSubcommandRoutes locks in that "socket-dir" is recognized as a
// real subcommand (never falls through to the "unknown subcommand" error
// path), independent of what directory it resolves to.
func TestSocketDirSubcommandRoutes(t *testing.T) {
	cmd := exec.Command(binaryPath, "socket-dir")
	output, _ := cmd.CombinedOutput()
	if strings.Contains(string(output), "unknown subcommand") {
		t.Errorf("socket-dir must route to its own handler, got:\n%s", output)
	}
}
