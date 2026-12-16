package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutonomyCommandsReportDisabledRepoAndPreserveDispatchJSON(t *testing.T) {
	useTempSocketDir(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "https://github.com/test/repo.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	xdg := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	if err := os.MkdirAll(filepath.Join(xdg, "cenci"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"dispatch": map[string]any{"repos": []map[string]any{{"repo": "test/repo", "dir": dir, "mode": "off", "agent": "claude", "session": "example"}}}, "onboarding": map[string]string{"test/repo": "declined"}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(xdg, "cenci", "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)
	// All probes use stand-ins or a private home; this case requires no credentials or runtime.
	t.Setenv("HOME", t.TempDir())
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
	cfg := filepath.Join(filepath.Dir(e.confPath), "config.json")
	data := []byte(`{"dispatch":{"repos":[{"repo":"a/one","mode":"off"},{"repo":"a/two","mode":"broken"}]}}`)
	if err := os.WriteFile(cfg, data, 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := e.run(t, "")
	if code != 0 || !strings.Contains(stdout, "a/one mode: not ready (local mode off)") || !strings.Contains(stdout, `a/two mode: not ready (invalid local mode "broken")`) {
		t.Fatalf("up exit %d: %s %s", code, stdout, stderr)
	}
}
