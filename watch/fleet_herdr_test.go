package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// One controller and two real Core workers communicate over local pipes.
// Each worker has its own checkout and Cenci state. The controller runs
// outside either repository.
func TestHerdrCoreFleetCLI(t *testing.T) {
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	// Keep the Core sockets below Linux's path limit.
	dir, err := os.MkdirTemp("/tmp", "cenci-fleet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(core, filepath.Join(bin, "herdr-core")); err != nil {
		t.Fatal(err)
	}
	// Core 0.1.23 imports a login shell's PATH. Without this profile a
	// system cenci can receive the worker request, or a real container
	// runtime can receive the launch probe even when the fake agent ran.
	path := bin + ":/usr/bin:/bin"
	profile := "export PATH=" + exectest.ShellQuote(path) + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	// Answer the launcher's daemon liveness dial without starting a daemon.
	events, err := net.Listen("unix", filepath.Join(dir, watch.EventSocketBasename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	// Only the sandbox boundary is simulated. The worker, run reservations,
	// terminal, host process and controller all use their production paths.
	exectest.WriteExecutable(t, filepath.Join(bin, "cenci"), `#!/bin/sh
set -eu
export XDG_STATE_HOME="$PWD/.git"
[ "$1" = open ] || exec `+exectest.ShellQuote(binaryPath)+` "$@"
printf '%s\n' "$CENCI_RUN_LAUNCH_ID" "$HC_TERMINAL_ID" "$PWD" "$@" >> "$PWD/.git/starts"
# Publish the PID only once the runtime probe can read the entire line.
printf '%s\n' "$$" > "$PWD/.git/agent-pid.tmp"
mv "$PWD/.git/agent-pid.tmp" "$PWD/.git/agent-pid"
exec /bin/sleep 120
`)
	for _, name := range []string{"docker", "podman"} {
		exectest.WriteExecutable(t, filepath.Join(bin, name), `#!/bin/sh
set -eu
[ "$1 $2 $3 $4" = "exec -u dev codex-cenci-worker-checkout" ] || exit 1
[ ! -e "$PWD/.git/runtime-offline" ] || exit 1
read -r id < "$PWD/.git/starts"
read -r pid < "$PWD/.git/agent-pid"
[ "$9" = "$id" ] || exit 1
if [ -d "/proc/$pid" ]; then printf '%s\t1\n' "$pid"; fi
`)
	}
	run := func(code int, session, exe string, args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir, cmd.WaitDelay = dir, time.Second
		cmd.Env = []string{
			"PATH=" + path, "HOME=" + dir, "SHELL=/bin/sh", "TERM=xterm-256color",
			"XDG_DATA_HOME=" + dir + "/data", "XDG_STATE_HOME=" + dir + "/state",
			"XDG_CONFIG_HOME=" + dir + "/config", "XDG_RUNTIME_DIR=" + dir, "XDG_CACHE_HOME=" + dir + "/cache",
			"HC_SESSION=" + session, "HC_TEST_ISOLATED=1", "CENCI_SOCKET_DIR=" + dir, "GIT_CONFIG_NOSYSTEM=1",
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || (err == nil) != (code == 0) {
			t.Errorf("%s %v expected exit %d: %v, stderr %s, stdout %s", filepath.Base(exe), args, code, err, stderr.Bytes(), out)
		}
		return out
	}
	// #1745 P20: the pinned real Core is the version cenci says it is tested on.
	reported := run(0, "test", core, "--version")
	if version, ok := herdr.ParseCoreVersion(reported); !ok || version != herdr.TestedCoreVersion {
		t.Fatalf("herdr-core --version = %q (parsed %q, %v), want %s", reported, version, ok, herdr.TestedCoreVersion)
	}
	run(0, "test", core, "server", "start")
	t.Cleanup(func() { run(0, "test", core, "server", "stop") })
	// The readiness probe accepts that Core's real hello.
	t.Run("readiness", func(t *testing.T) {
		for key, value := range map[string]string{
			"PATH": path, "HOME": dir, "HC_SESSION": "test", "HC_SOCKET": "",
			"XDG_STATE_HOME": dir + "/state", "XDG_RUNTIME_DIR": dir,
		} {
			t.Setenv(key, value)
		}
		if got := herdr.CheckCore(context.Background()); got.State != herdr.CoreReady || !got.Allows {
			t.Errorf("CheckCore = %v, allows %v: %s", got.State, got.Allows, got.Reason)
		}
	})
	repos := map[string]string{}
	for _, name := range []string{"box", "spare"} {
		repos[name] = filepath.Join(dir, name, "worker checkout")
		run(0, "test", "git", "init", repos[name])
		run(0, "test", "git", "-C", repos[name], "remote", "add", "origin", "https://github.com/acme/widgets.git")
		run(0, "test", core, "machine", "add", "--name", name, "--session", name, "--via", "sh -c")
		t.Cleanup(func() {
			run(0, "test", core, "machine", "rm", name)
			run(0, name, core, "server", "stop")
		})
	}
	var peers []herdr.Machine
	for deadline := time.Now().Add(5 * time.Second); ; {
		raw := run(0, "test", binaryPath, "fleet", "machines", "--json")
		if json.Unmarshal(raw, &peers) != nil || len(peers) != 2 || peers[0].Name != "box" || peers[1].Name != "spare" {
			t.Fatalf("unexpected machines: %s", raw)
		}
		if peers[0].State == "connected" && peers[1].State == "connected" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("peer did not connect: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Check the worker's own environment over the real connection before
	// running any command by name. The controller's PATH proves nothing here.
	for _, peer := range peers {
		out := run(0, "test", core, "exec", "--on", peer.Name, "--cwd", repos[peer.Name],
			"--", "/bin/sh", "-ec", "command -v cenci; command -v herdr-core; command -v podman; command -v docker")
		if string(out) != bin+"/cenci\n"+bin+"/herdr-core\n"+bin+"/podman\n"+bin+"/docker\n" {
			t.Fatalf("worker %s did not resolve the isolated executables: %q", peer.Name, out)
		}
	}
	cfg := filepath.Join(dir, "config", "cenci", "fleet.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	repo := repos["box"]
	data := fmt.Sprintf(`{"workers":[
		{"name":"box","id":%q,"slots":1,"agents":["codex"],"repos":{"acme/widgets":%q}},
		{"name":"spare","id":%q,"slots":1,"agents":["codex"],"repos":{"acme/widgets":%q}}
	]}`, peers[0].ID, repo, peers[1].ID, repos["spare"])
	if err := os.WriteFile(cfg, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"fleet", "run", "implement", "42", "--repo", "acme/widgets", "--agent", "codex", "--json"}
	var plan struct{ Worker, State string }
	raw := run(0, "test", binaryPath, append(args, "--dry-run")...)
	if json.Unmarshal(raw, &plan) != nil || plan.Worker != "box" || plan.State != "planned" {
		t.Fatalf("unexpected plan: %s", raw)
	}
	// A choice based only on the controller's config would still succeed.
	run(0, "test", "git", "-C", repo, "remote", "set-url", "origin", "https://github.com/acme/other.git")
	run(1, "test", binaryPath, append(args, "--dry-run", "--on=box")...)
	if raw := run(0, "test", binaryPath, append(args, "--dry-run")...); json.Unmarshal(raw, &plan) != nil || plan.Worker != "spare" {
		t.Fatalf("unexpected placement when box had a different origin: %s", raw)
	}
	if _, err := os.Lstat(filepath.Join(dir, "state", "cenci", "fleet", "assignments.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run wrote an assignment or its absence could not be verified: %v", err)
	}
	run(0, "test", "git", "-C", repo, "remote", "set-url", "origin", "https://github.com/acme/widgets.git")
	type ticket struct{ Worker, State, Terminal string }
	var first, second ticket
	raw = run(0, "test", binaryPath, args...)
	if json.Unmarshal(raw, &first) != nil || first.Worker != "box" || (first.State != "active" && first.State != "pending") {
		t.Fatalf("expected a remote launch: %s", raw)
	}
	waitForFleetAgent(t, repo)
	raw = run(0, "test", binaryPath, args...)
	if json.Unmarshal(raw, &second) != nil || second.Worker != "box" || second.State != "active" ||
		!herdr.ValidLocator("box", false, second.Terminal) || (first.State == "active" && second != first) {
		t.Fatalf("repeat did not find the original launch: %s", raw)
	}
	address := strings.TrimPrefix(second.Terminal, "box/")
	t.Cleanup(func() { run(0, "box", core, "kill", address) })
	// A live Core terminal alone cannot substitute for launch-process
	// evidence. Lose just that probe, then recover the original assignment.
	offline := filepath.Join(repo, ".git", "runtime-offline")
	if err := os.WriteFile(offline, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var unknown ticket
	raw = run(1, "test", binaryPath, args...)
	if json.Unmarshal(raw, &unknown) != nil || unknown.Worker != "box" || unknown.State != "unknown" || unknown.Terminal != "" {
		t.Fatalf("unavailable runtime should retain the claim without a terminal: %s", raw)
	}
	if err := os.Remove(offline); err != nil {
		t.Fatal(err)
	}
	args[3] = "43"
	var third ticket
	raw = run(0, "test", binaryPath, args...)
	if json.Unmarshal(raw, &third) != nil || third.Worker != "spare" || (third.State != "active" && third.State != "pending") {
		t.Fatalf("new ticket did not use the free worker: %s", raw)
	}
	waitForFleetAgent(t, repos["spare"])
	var status struct {
		Assignments []ticket
		Workers     []struct{ Used int }
	}
	raw = run(0, "test", binaryPath, "fleet", "status", "--json")
	if json.Unmarshal(raw, &status) != nil || len(status.Assignments) != 2 || status.Assignments[0] != second ||
		status.Assignments[1].State != "active" || !herdr.ValidLocator("spare", false, status.Assignments[1].Terminal) ||
		len(status.Workers) != 2 || status.Workers[0].Used != 1 || status.Workers[1].Used != 1 {
		t.Fatalf("status did not verify one active ticket per worker: %s", raw)
	}
	spareTerminal := status.Assignments[1].Terminal
	t.Cleanup(func() {
		if spareTerminal != "" {
			run(0, "test", core, "kill", spareTerminal)
		}
	})
	args[3] = "44"
	run(1, "test", binaryPath, args...)
	release := []string{"fleet", "release", "43", "--repo", "acme/widgets"}
	run(1, "test", binaryPath, release...)
	run(0, "test", core, "kill", spareTerminal)
	spareTerminal = ""
	for deadline := time.Now().Add(5 * time.Second); ; {
		raw = run(0, "test", binaryPath, "fleet", "reconcile", "--json")
		if json.Unmarshal(raw, &status) != nil || len(status.Assignments) != 2 || status.Assignments[0] != second || len(status.Workers) != 2 {
			t.Fatalf("reconcile lost a ticket: %s", raw)
		}
		if status.Assignments[1].State == "idle" && status.Workers[1].Used == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exited worker still held a slot: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	run(0, "test", binaryPath, release...)
	if raw := run(0, "test", binaryPath, append(args, "--dry-run")...); json.Unmarshal(raw, &plan) != nil || plan.Worker != "spare" {
		t.Fatalf("could not reuse the free worker: %s", raw)
	}
	starts, err := os.ReadFile(filepath.Join(repo, ".git", "starts"))
	id, argv, _ := strings.Cut(string(starts), "\n")
	if err != nil || len(id) != 32 || argv != address+"\n"+repo+"\nopen\n--agent\ncodex\n--\n$cenci:implement 42\n" {
		t.Fatalf("expected one sandbox start with a launch ID on the requested checkout: %v, %q", err, starts)
	}
}

// Wait only for the test agent to finish exec. The repeat request and the
// worker's production identity checks must succeed on their first attempt.
func waitForFleetAgent(t *testing.T, repo string) {
	t.Helper()
	path := filepath.Join(repo, ".git", "agent-pid")
	waitForFile(t, path, 5*time.Second)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSuffix(string(data), "\n"))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid agent PID in %s: %q", path, data)
	}
	want, err := os.Stat("/bin/sleep")
	if err != nil {
		t.Fatal(err)
	}
	exe := fmt.Sprintf("/proc/%d/exe", pid)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if got, err := os.Stat(exe); err == nil && os.SameFile(got, want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("test agent %d did not exec /bin/sleep", pid)
}
