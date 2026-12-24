package main_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutonomyCommandsReportDisabledRepoAndPreserveDispatchJSON(t *testing.T) {
	useTempSocketDir(t)
	var data []byte
	dir := statusRepo(t, func(dir string) string {
		cfg := map[string]any{"dispatch": map[string]any{"repos": []map[string]any{{"repo": "test/repo", "dir": dir, "mode": "off", "agent": "claude", "session": "example"}}}, "onboarding": map[string]string{"test/repo": "declined"}}
		var err error
		data, err = json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	})
	path := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "cenci", "config.json")
	// All probes use stand-ins or a private home (statusRepo pins HOME and the XDG
	// directories); this case requires no credentials or runtime.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Full readiness still lists containers when the local mode is off.
	t.Setenv("PATH", bin+":"+noContainerRuntimesPath(t))
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binaryPath, args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil && (len(args) < 2 || args[0] != "autonomy") {
			t.Fatalf("%v %v %s", args, err, out)
		}
		return string(out)
	}
	if got := run("dispatch", "status"); !strings.Contains(got, "test/repo mode: not ready (local mode off)") || !strings.Contains(got, "held: local mode off") {
		t.Fatalf("dispatch status: %s", got)
	}
	if got := run("dispatch", "status", "--json"); strings.Contains(got, "localMode") {
		t.Fatalf("dispatch JSON changed: %s", got)
	}
	var status struct {
		Mode, Onboarding, Session string
		Enrolled                  bool
	}
	if got := run("autonomy", "status", "--json"); json.Unmarshal([]byte(got), &status) != nil || status.Mode != "not ready (local mode off)" || !status.Enrolled || status.Onboarding != "declined" || status.Session != "example" {
		t.Fatalf("autonomy status: %s", got)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(data) {
		t.Fatal("status changed config")
	}
}

func TestCenciUpPrintsEveryEnrolledModeBeforeAttach(t *testing.T) {
	e := newCenciUpEnv(t, true, false)
	e.writeConfig(t, `{"dispatch":{"repos":[{"repo":"a/one","mode":"off"},{"repo":"a/two","mode":"broken"}]}}`)
	stdout, stderr, code := e.run(t, "")
	if code != 0 || !strings.Contains(stdout, "a/one mode: not ready (local mode off)") || !strings.Contains(stdout, `a/two mode: not ready (invalid local mode "broken")`) {
		t.Fatalf("up exit %d: %s %s", code, stdout, stderr)
	}
}

// (#2042, P57) core prints the shared probe's verdict as four keyed lines and
// exits 0 in every state. `cenci doctor` matches these lines, and the fake in
// sandbox/tests/lib/installer-clients-lib.sh repeats them. It needs no checkout,
// runs no tmux, gh or git, writes no config and agrees with status.
func TestAutonomyCorePrintsVerdictWithoutCheckoutOrTmux(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	config, err := os.ReadFile(e.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir()) // not a checkout
	assert := func(state, reason, holds, next string) {
		t.Helper()
		if err := os.Remove(e.config); err != nil {
			t.Fatal(err)
		}
		e.truncateLogs()
		stdout, stderr, code := runServiceCmd(t, "autonomy", "core")
		want := fmt.Sprintf("core: %s\nreason: %s\nholds work: %s\nnext: %s\n", state, reason, holds, next)
		if code != 0 || stdout != want || stderr != "" {
			t.Errorf("exit %d, stderr %q, stdout\n%s\nwant exit 0 and\n%s", code, stderr, stdout, want)
		}
		for _, name := range []string{"tmux", "gh", "git"} {
			if log := e.readLog(name); log != "" {
				t.Errorf("%s: core ran %s: %q", state, name, log)
			}
		}
		for _, line := range strings.Split(strings.TrimSuffix(e.readLog("herdr-core"), "\n"), "\n") {
			if line != "" && line != "--version" {
				t.Errorf("core ran herdr-core %q; want only --version", line)
			}
		}
		if _, err := os.Stat(e.config); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: core created a config file (stat: %v)", state, err)
		}

		e.write(e.config, string(config), 0600)
		r, _ := e.report()
		if gotState, detail, ok := r.check("core"); !ok || gotState != state || detail != reason+"; next: "+next {
			t.Errorf("status core check = %q, %q, %v; core reported %q, %q, %q", gotState, detail, ok, state, reason, next)
		}
	}

	assert("ready", "Herdr Core 0.1.23 is the tested version", "no", "no action needed")

	serveCoreHello(t, "0.1.24")
	e.fake("herdr-core", "echo 'herdr-core 0.1.24'")
	assert("unverified", "Herdr Core 0.1.24 is newer than the tested 0.1.23", "no", "no action needed")

	e.fake("herdr-core", "echo 'herdr-core 0.1.22'")
	assert("unverified", "Herdr Core 0.1.22 is older than the tested 0.1.23", "yes", "herdr-core update --version 0.1.23")

	t.Setenv("HC_SOCKET", filepath.Join(filepath.Dir(os.Getenv("HC_SOCKET")), "no.sock"))
	assert("unavailable", "no Herdr Core is running", "yes", "herdr-core server start")
}

func TestAutonomyCoreUsage(t *testing.T) {
	e := newAutonomyE2E(t)
	t.Chdir(t.TempDir())
	e.truncateLogs()
	for _, arg := range []string{"extra", "--json"} {
		stdout, stderr, code := runServiceCmd(t, "autonomy", "core", arg)
		if code != 2 || stdout != "" || strings.Count(stderr, "\n") != 1 {
			t.Errorf("core %s: exit %d, stdout %q, stderr %q; want exit 2 and one stderr line", arg, code, stdout, stderr)
		}
	}
	for _, arg := range []string{"-h", "--help"} {
		stdout, stderr, code := runServiceCmd(t, "autonomy", "core", arg)
		if code != 0 || !strings.Contains(stdout, "cenci autonomy core\n") || stderr != "" {
			t.Errorf("core %s: exit %d, stdout %q, stderr %q; want usage and exit 0", arg, code, stdout, stderr)
		}
	}
	if log := e.readLog("herdr-core"); log != "" {
		t.Errorf("a usage run probed Core: %q", log)
	}
}

// (#2042) a sandbox's Core is not the host's, so core probes nothing there.
func TestAutonomyCoreRefusesInSandbox(t *testing.T) {
	e := newAutonomyE2E(t)
	t.Setenv("CENCI_SANDBOX", "1")
	e.truncateLogs()
	t.Chdir(t.TempDir())
	stdout, _, code := runServiceCmd(t, "autonomy", "core")
	const want = "On the host, run:\ncenci autonomy core\nresult: not checked (run on the host)\n"
	if code != 1 || stdout != want {
		t.Errorf("exit %d, stdout\n%s\nwant exit 1 and\n%s", code, stdout, want)
	}
	if log := e.readLog("herdr-core"); log != "" {
		t.Errorf("core probed inside the sandbox: %q", log)
	}
}

func TestAutonomyCoreFailsWhenStdoutCannotBeWritten(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("no /dev/full on this platform")
	}
	defer func() { _ = full.Close() }()
	e := newAutonomyE2E(t)
	cmd := exec.Command(binaryPath, "autonomy", "core")
	cmd.Dir = e.private
	cmd.Stdout = full
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("unwritable stdout: %v, want exit 1", err)
	}
}
