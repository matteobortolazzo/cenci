package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeProbeLog installs shims that record every call to the remote and
// container tools a readiness probe would run, and returns the log's path.
func writeProbeLog(t *testing.T, bin string, tools ...string) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "probe.log")
	for _, tool := range tools {
		script := "#!/bin/sh\necho \"" + tool + " $*\" >> '" + log + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return log
}

func assertNoProbe(t *testing.T, log string) {
	t.Helper()
	data, err := os.ReadFile(log)
	if err == nil {
		t.Fatalf("startup summary ran a remote or container probe:\n%s", data)
	}
	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// statusRepo makes a git checkout with a GitHub remote and a private user
// config holding the given JSON, and points the environment at both.
func statusRepo(t *testing.T, config func(dir string) string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "https://github.com/test/repo.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	xdg := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(xdg, "cenci"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "cenci", "config.json"), []byte(config(dir)), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeConfig writes data as the private user config the `cenci up` run reads,
// beside the environment's tmux config.
func (e *cenciUpEnv) writeConfig(t *testing.T, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.confPath), "config.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

const unverifiedMode = "not checked (pr-only configured; run cenci autonomy status)"

func TestDispatchStatusModeLineRunsNoRemoteProbe(t *testing.T) {
	useTempSocketDir(t)
	dir := statusRepo(t, func(dir string) string {
		return `{"dispatch":{"repos":[{"repo":"test/repo","dir":"` + dir + `","mode":"pr-only","agent":"claude","session":"example"}]}}`
	})
	bin := t.TempDir()
	log := writeProbeLog(t, bin, "gh")
	t.Setenv("PATH", bin+":"+noContainerRuntimesPath(t))
	cmd := exec.Command(binaryPath, "dispatch", "status")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dispatch status: %v %s", err, out)
	}
	assertNoProbe(t, log)
	if !strings.Contains(string(out), "test/repo mode: "+unverifiedMode) {
		t.Fatalf("mode line claims more than was checked: %s", out)
	}
}

func TestCenciUpModeLinesRunNoRemoteProbe(t *testing.T) {
	e := newCenciUpEnv(t, true, false)
	log := writeProbeLog(t, e.fakeDir, "gh", "docker", "podman")
	e.writeConfig(t, `{"dispatch":{"repos":[{"repo":"a/one","dir":"`+t.TempDir()+`","mode":"pr-only","agent":"claude","session":"cenci"}]}}`)
	stdout, stderr, code := e.run(t, "")
	if code != 0 {
		t.Fatalf("up exit %d: %s %s", code, stdout, stderr)
	}
	assertNoProbe(t, log)
	if !strings.Contains(stdout, "a/one mode: "+unverifiedMode) {
		t.Fatalf("mode line claims more than was checked: %s", stdout)
	}
}

func TestStartupModeLinesBlameTheConfigNotAutomerge(t *testing.T) {
	const bad = `{"dispatch":{"memoryHeadroom":500,"repos":[{"repo":"test/repo","mode":"pr-only"}]}}`

	t.Run("up", func(t *testing.T) {
		e := newCenciUpEnv(t, true, false)
		e.writeConfig(t, bad)
		stdout, stderr, _ := e.run(t, "")
		if !strings.Contains(stderr, "mode: not ready (config unreadable") || strings.Contains(stdout+stderr, "fleet automerge") {
			t.Errorf("up: %s %s", stdout, stderr)
		}
	})

	t.Run("dispatch status", func(t *testing.T) {
		dir := statusRepo(t, func(string) string { return bad })
		cmd := exec.Command(binaryPath, "dispatch", "status")
		cmd.Dir = dir
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err == nil {
			t.Fatal("dispatch status accepted an invalid config")
		}
		if !strings.Contains(stdout.String(), "mode: not ready (config unreadable)") || strings.Contains(stdout.String()+stderr.String(), "fleet automerge") {
			t.Errorf("dispatch status: %s %s", &stdout, &stderr)
		}
	})
}

func TestAutonomyStatusRefusesInsideTheSandbox(t *testing.T) {
	bin := t.TempDir()
	log := writeProbeLog(t, bin, "gh")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	repo := statusRepo(t, func(string) string { return `{}` })
	t.Setenv("CENCI_SANDBOX", "1")
	for _, args := range [][]string{{"autonomy", "status"}, {"autonomy", "status", "--json"}} {
		cmd := exec.Command(binaryPath, args...)
		cmd.Dir = repo
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "On the host, from the repository checkout, run:\ncenci autonomy status") {
			t.Errorf("%v: %v %s", args, err, out)
		}
	}
	assertNoProbe(t, log)
}
