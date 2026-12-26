package main_test

import (
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// #1884: Core hangs up a closed terminal's program and SIGKILLs it within
// about a second. The launch watchdog runs in its own session, so it survives
// that, then probes (and kills) that launch only.

var attachLaunchID = regexp.MustCompile(` -e CENCI_LAUNCH_ID=([0-9a-f]{32}) `)

// attachIDs returns the launch IDs of every agent attach in the call log.
func attachIDs(t *testing.T, log string) []string {
	t.Helper()
	var ids []string
	for _, line := range callLogLines(t, log) {
		if m := attachLaunchID.FindStringSubmatch(line); m != nil && strings.HasPrefix(line, "exec -it ") {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// launchProbed reports whether the runtime was asked to list launch id's
// processes (the in-container probe ends its argv with "_ <id>").
func launchProbed(t *testing.T, log, id string) bool {
	t.Helper()
	return slices.ContainsFunc(callLogLines(t, log), func(l string) bool { return strings.HasSuffix(l, " _ "+id) })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitWithin(t, 15*time.Second, what, cond)
}

// waitWithin polls cond until it holds, failing the test after timeout.
func waitWithin(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestOpenHerdrWatchdogSurvivesTheKilledClient(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			log := writeScriptedRuntimes(t, dir)
			env, _, _ := openTestEnv(t, dir, writeAssetFixture(t))
			// FAKE_ATTACH_BLOCK: the fake `exec -it` blocks like a real client.
			env = append(env, "TMUX=", "TMUX_PANE=", "TERM_PROGRAM=ghostty", "HC_TERMINAL_ID=t7",
				"HC_TERMINAL_SOCKET=/private/core.sock", "FAKE_ATTACH_BLOCK=1", "CENCI_SANDBOX_REAP_GRACE_SECS=0")
			start := func() (*exec.Cmd, string) {
				before := len(attachIDs(t, log))
				cmd := exec.Command(binaryPath, "open", "ch")
				cmd.Env, cmd.Dir = env, t.TempDir()
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
				waitFor(t, "the attach", func() bool { return len(attachIDs(t, log)) > before })
				ids := attachIDs(t, log)
				return cmd, ids[len(ids)-1]
			}
			a, idA := start()
			_, idB := start() // a second launch, live in the same container

			// The whole process group, as Core treats a terminal's program.
			if err := syscall.Kill(-a.Process.Pid, sig); err != nil {
				t.Fatal(err)
			}
			_ = a.Wait()

			waitFor(t, "the watchdog's kill probe for the ended launch", func() bool { return launchProbed(t, log, idA) })
			if launchProbed(t, log, idB) {
				t.Fatalf("the live launch %s in the same container was probed", idB)
			}
		})
	}
}

// The watchdog ignores the hangup of the terminal it came from, and a SIGTERM
// while the launch is still running stops it without killing anything.
func TestSandboxWatchLaunchIgnoresHangupAndStopsOnTerm(t *testing.T) {
	dir := t.TempDir()
	log := writeScriptedRuntimes(t, dir)
	env, _, _ := openTestEnv(t, dir, writeAssetFixture(t))
	owner := exec.Command("/bin/sleep", "60")
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Process.Kill(); _ = owner.Wait() })
	const id = "abababababababababababababababab"
	watch := exec.Command(binaryPath, "sandbox", "watch-launch", "--runtime", "docker", "--container", "claude-cenci-default",
		"--launch-id", id, "--pid", strconv.Itoa(owner.Process.Pid))
	watch.Env = env
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- watch.Wait() }()
	time.Sleep(300 * time.Millisecond) // let it install its signal handling

	_ = watch.Process.Signal(syscall.SIGHUP)
	select {
	case err := <-done:
		t.Fatalf("watch-launch exited on SIGHUP: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	_ = watch.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-done:
		t.Logf("watch-launch stopped: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("watch-launch did not stop on SIGTERM")
	}
	if launchProbed(t, log, id) {
		t.Fatal("a watchdog stopped while its launch was running killed it")
	}
}
