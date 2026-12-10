package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
)

// coreRun is one finished herdr-core call.
type coreRun struct {
	stdout, stderr string
	code           int
}

// #1669: the real herdr-core is asked for the same --name twice, with the exact
// argv a Remote Control launch builds. Core documents --name as "unique among live
// terminals"; this records what the pinned binary does, and what herdr.Probe
// reports for a live, a missing and a finished terminal.
//
// CI supplies the pinned Core executable (the Herdr step of watch-ci.yml). Without
// CENCI_TEST_HERDR_CORE the test skips, exactly like TestHerdrContainer.
func TestHerdrCoreDuplicateRefineName(t *testing.T) {
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	// Linux Unix sockets have a short path limit, so the isolated Core lives under
	// /tmp, not t.TempDir().
	dir, err := os.MkdirTemp("/tmp", "cenci-hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	// herdr.Probe resolves "herdr-core" on PATH and inherits this process's
	// environment, so the isolated Core is reached through the process environment.
	// That is why this test never runs in parallel.
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(core, filepath.Join(bin, "herdr-core")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for k, v := range map[string]string{
		"HOME": dir, "XDG_DATA_HOME": dir + "/data", "XDG_STATE_HOME": dir + "/state",
		"XDG_CONFIG_HOME": dir + "/config", "XDG_RUNTIME_DIR": dir, "XDG_CACHE_HOME": dir + "/cache",
		"HC_SESSION": "test", "HC_TEST_ISOLATED": "1", "SHELL": "/bin/sh", "TERM": "xterm-256color",
		"HC_TERMINAL_ID": "", "HC_TERMINAL_SOCKET": "", "TMUX": "", "TMUX_PANE": "",
	} {
		t.Setenv(k, v)
	}
	run := func(args ...string) coreRun {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "herdr-core"), args...)
		var stdout, stderr bytes.Buffer
		cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = dir, &stdout, &stderr, time.Second
		var res coreRun
		var exitErr *exec.ExitError
		switch err := cmd.Run(); {
		case err == nil:
		case errors.As(err, &exitErr):
			res.code = exitErr.ExitCode()
		default:
			t.Fatalf("herdr-core %s: %v", args[0], err)
		}
		res.stdout, res.stderr = strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
		return res
	}
	mustRun := func(args ...string) string {
		t.Helper()
		res := run(args...)
		if res.code != 0 {
			t.Fatalf("herdr-core %s = exit %d, stderr %q", args[0], res.code, res.stderr)
		}
		return res.stdout
	}
	t.Logf("herdr-core --version: %s", mustRun("--version"))
	mustRun("server", "start")
	t.Cleanup(func() { run("server", "stop") })

	const name = "42-refine"
	launch := func(launchID string) coreRun {
		t.Helper()
		return run(herdrArgs(dir, name, "", "", launchID, []string{"sleep", "600"})...)
	}

	first := launch("0123456789abcdef0123456789abcdef")
	if first.code != 0 {
		t.Fatalf("first run = exit %d, stderr %q; want exit 0", first.code, first.stderr)
	}
	var receipt struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal([]byte(first.stdout), &receipt); err != nil || !herdrLocalAddress.MatchString(receipt.Address) {
		t.Fatalf("first run receipt = %q, want a JSON object with a terminal address", first.stdout)
	}

	// Core documents --name as unique among live terminals, so a second run for the
	// same name is expected to be refused. The exact stderr text is deliberately not
	// pinned: launchHerdr never matches it (herdr.Probe finds the cause), and the
	// observed text is logged here so CI's -v output records it for the docs.
	second := launch("fedcba9876543210fedcba9876543210")
	t.Logf("second run with the same name: exit %d, stdout %q, stderr %q", second.code, second.stdout, second.stderr)
	// A positive exit is what launchHerdr treats as a refusal; a timeout or a signal
	// kill (code -1) is not proof that Core refused the name.
	if second.code <= 0 {
		t.Fatalf("second run = exit %d, stdout %q; want a positive exit from Core refusing a name a live terminal holds", second.code, second.stdout)
	}

	if got := herdr.Probe(context.Background(), name); got != herdr.Present {
		t.Errorf("Probe(%q) = %v with a live terminal holding it, want present", name, got)
	}
	if got := herdr.Probe(context.Background(), "41-refine"); got != herdr.Absent {
		t.Errorf("Probe(41-refine) = %v, want absent", got)
	}

	mustRun("kill", receipt.Address)
	deadline := time.Now().Add(10 * time.Second)
	for {
		res := run("get", receipt.Address, "--json")
		var term struct {
			State string `json:"state"`
		}
		// Done only on the two outcomes the repository already relies on: the
		// terminal reads "finished" (TestHerdrContainer) or Core reports it gone
		// (exit 3, the not_found contract herdr.Probe uses). Any other reply, an
		// unreachable Core (exit 9) included, keeps polling and ends at the deadline.
		if res.code == 3 || (res.code == 0 && json.Unmarshal([]byte(res.stdout), &term) == nil && term.State == "finished") {
			t.Logf("after kill: get %s = exit %d, stdout %q", receipt.Address, res.code, res.stdout)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("terminal %s is still live 10s after kill: %s", receipt.Address, res.stdout)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// What Probe says about a finished, unremoved terminal is not asserted: it is
	// unknown until CI's output shows it, and the dead-reserver classifier in
	// internal/refinerun treats anything other than absent as unknown.
	t.Logf("Probe(%q) for the finished terminal = %v", name, herdr.Probe(context.Background(), name))

	third := launch("00112233445566778899aabbccddeeff")
	if third.code != 0 {
		t.Errorf("third run = exit %d, stderr %q; want exit 0 once the first terminal is no longer live", third.code, third.stderr)
	}
}
