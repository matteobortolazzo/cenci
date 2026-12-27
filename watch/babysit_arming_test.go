package main_test

// Ticket #1094 AC7: an integration test spawning the real binary, asserting
// the arm-request wire format parses into the daemon's typed ipc.ArmRequest
// and the response line parses back into the client's own outcome, per
// watch/docs/hook-events.md's "test JSON parsing via the real entry point"
// rule. Depends on ipc.ArmRequest/ArmResponse/NewEventReceiver.SetArmHandler
// and babysit's CENCI_SANDBOX forward gate, none of which exist yet; this
// file is expected to fail to compile until Phase 4 lands.
//
// Named "babysit_arming_test.go" rather than the plan's literal
// "babysit_arm_test.go": Go's filename-based build-constraint rules treat a
// trailing "_arm" (after stripping "_test") as an implicit GOARCH=arm
// constraint, which silently excludes the file from every non-arm build
// (confirmed via `go list -json .`'s IgnoredGoFiles on this amd64 dev
// machine). Renamed to avoid the collision; contents/package/purpose are
// otherwise exactly what the plan specifies for this file.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// writeArmTestGhShim writes a `gh` PATH shim that unconditionally answers
// any invocation (in particular `gh repo view --json nameWithOwner --jq
// .nameWithOwner`, the only gh call babysit's arming path makes before
// forwarding) with "owner/repo" -- mirroring
// internal/dispatch/chainfake_test.go's installChainGH PATH-shim pattern.
// Returns the shim directory, to prepend (never replace) PATH.
func writeArmTestGhShim(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho owner/repo\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// armChildEnv builds the child `cenci babysit` process's environment: the gh
// shim prepended to PATH, the six gh-credential env vars neutralized
// (watch/docs/test-isolation.md), CENCI_SANDBOX=1 (the forward-branch gate),
// and a fixed TMUX_PANE, CENCI_TMUX_SOCKET and CENCI_LAUNCH_ID so the identity
// triple every forwarded request carries is deterministic. They come after
// os.Environ() so an ambient launch (a cenci-launched agent session exports all
// three) never leaks into a request. XDG_CONFIG_HOME is an empty directory so a
// host-mode child never reads the developer's enrollment (#2112).
func armChildEnv(t *testing.T, ghShimDir string) []string {
	t.Helper()
	return append(os.Environ(),
		"PATH="+ghShimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GH_TOKEN=",
		"GITHUB_TOKEN=",
		"GH_CONFIG_DIR="+t.TempDir(),
		"XDG_CONFIG_HOME="+t.TempDir(),
		"GH_ENTERPRISE_TOKEN=",
		"GITHUB_ENTERPRISE_TOKEN=",
		"GH_HOST=",
		"CENCI_SANDBOX=1",
		"CENCI_BABYSIT_SUPERVISOR=",
		"TMUX_PANE=%3",
		"CENCI_TMUX_SOCKET="+armTestTmuxSocket,
		sandbox.LaunchIDEnvName+"="+armTestLaunchID,
	)
}

// The identity triple armChildEnv exports to the child. TMUX_PANE keeps its
// historical literal %3, which the arm assertions below spell out.
const (
	armTestTmuxSocket = "/tmp/tmux-1000/cenci-arming-test"
	armTestLaunchID   = "0123456789abcdef0123456789abcdef"
)

// armTestSocketPath isolates CENCI_SOCKET_DIR to a temp dir (so both this
// test process's ipc.NewEventReceiver and the child's own
// ipc.DefaultEventSocketPath() resolve to the identical socket path) and
// XDG_STATE_HOME to an empty temp dir (watch/docs/test-isolation.md), then
// returns the resolved event-socket path.
func armTestSocketPath(t *testing.T) string {
	t.Helper()
	t.Setenv("CENCI_SOCKET_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	return ipc.DefaultEventSocketPath()
}

// TestBabysitArmWireFormat_Ack covers AC7's ack sub-case: the real `cenci
// babysit <pr> --agent <agent>` binary, run with CENCI_SANDBOX=1, sends an
// arm request that parses into the daemon's typed ipc.ArmRequest, and the
// ack response line parses back into the child's own success outcome (exit
// 0, stdout reporting the supervisor runs on the host).
func TestBabysitArmWireFormat_Ack(t *testing.T) {
	socket := armTestSocketPath(t)
	recv, err := ipc.NewEventReceiver(socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var got ipc.ArmRequest
	var calls int
	recv.SetArmHandler(func(req ipc.ArmRequest) ipc.ArmResponse {
		mu.Lock()
		got = req
		calls++
		mu.Unlock()
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}
	})
	go recv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	ghDir := writeArmTestGhShim(t)
	cmd := exec.Command(binaryPath, "babysit", "42", "--agent", "claude")
	cmd.Env = armChildEnv(t, ghDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci babysit (ack): %v: %s", err, output)
	}
	if !strings.Contains(string(output), "runs on the host") {
		t.Errorf("stdout = %q, want a message that the supervisor runs on the host", output)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("arm handler invocations = %d, want exactly 1", calls)
	}
	if got.PR != "42" || got.Repo != "owner/repo" || got.Agent != "claude" || got.TmuxPane != "%3" {
		t.Errorf("parsed arm request = %+v, want PR=42 Repo=owner/repo Agent=claude TmuxPane=%%3", got)
	}
	if got.Interval != 15*time.Minute {
		t.Errorf("parsed arm request Interval = %v, want the default 15m0s", got.Interval)
	}
	if got.TmuxSocket != armTestTmuxSocket || got.LaunchID != armTestLaunchID {
		t.Errorf("parsed arm request identity = (socket %q, launch %q), want (%q, %q)", got.TmuxSocket, got.LaunchID, armTestTmuxSocket, armTestLaunchID)
	}
}

// TestBabysitArmWireFormat_BareAckFromAnOldDaemonIsNotWatched covers the
// old-daemon shape (#1786): a daemon that acks with no outcome never gets the
// watched line. The client reports it as pending: exit 1, the status command,
// no claim that the supervisor runs on the host.
func TestBabysitArmWireFormat_BareAckFromAnOldDaemonIsNotWatched(t *testing.T) {
	socket := armTestSocketPath(t)
	recv, err := ipc.NewEventReceiver(socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse { return ipc.ArmResponse{OK: true} })
	go recv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "42", "--agent", "claude")

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stdout %q stderr %q)", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "runs on the host") {
		t.Errorf("output %q / %q claims the supervisor runs on the host", stdout, stderr)
	}
	if !strings.Contains(stderr, "arm status unknown") || !strings.Contains(stderr, "cenci babysit status 42") {
		t.Errorf("stderr = %q, want arm status unknown and the status command", stderr)
	}
}

// TestBabysitArmWireFormat_Nack covers AC7's nack sub-case: the daemon's
// response line parses back into a non-zero exit with the reason relayed
// verbatim to stderr, even though the reason is one this client binary never
// itself defines (the "relay, never re-derive" contract).
func TestBabysitArmWireFormat_Nack(t *testing.T) {
	socket := armTestSocketPath(t)
	recv, err := ipc.NewEventReceiver(socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	const reason = "a reason ticket 2 defines, not this client binary"
	recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse {
		return ipc.ArmResponse{OK: false, Reason: reason}
	})
	go recv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	ghDir := writeArmTestGhShim(t)
	cmd := exec.Command(binaryPath, "babysit", "42", "--agent", "claude")
	cmd.Env = armChildEnv(t, ghDir)
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError on a nack, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit code = %d, want 1", exitErr.ExitCode())
	}
	if !strings.Contains(string(output), reason) {
		t.Errorf("output = %q, want the daemon's reason %q relayed verbatim", output, reason)
	}
}

// TestBabysitArmWireFormat_NoResponse covers AC7's third sub-case (AC4): a
// raw listener that accepts the connection, reads the arm-request line, and
// closes without ever writing a response -- exactly the pre-#1094 daemon's
// observable behavior for an unrecognized "kind" (drop to Events(), close).
// The client must report the third outcome, "arm status unknown", textually
// distinct from a nack, and exit non-zero.
func TestBabysitArmWireFormat_NoResponse(t *testing.T) {
	startSilentListener(t, armTestSocketPath(t))

	ghDir := writeArmTestGhShim(t)
	cmd := exec.Command(binaryPath, "babysit", "42", "--agent", "claude")
	cmd.Env = armChildEnv(t, ghDir)
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError when the daemon never responds, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit code = %d, want 1", exitErr.ExitCode())
	}
	if !strings.Contains(string(output), "arm status unknown") {
		t.Errorf("output = %q, want the \"arm status unknown\" outcome", output)
	}
}

// -- #1390: forwarded `babysit stop` / `babysit status` ----------------------

// runBabysitCLI runs the real binary with env and returns its separate stdout and
// stderr plus the exit code (-1 when the process did not exit normally).
func runBabysitCLI(t *testing.T, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = env
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	switch e := err.(type) {
	case nil:
		code = 0
	case *exec.ExitError:
		code = e.ExitCode()
	default:
		t.Fatalf("run cenci %v: %v", args, err)
	}
	return outBuf.String(), errBuf.String(), code
}

// startSilentListener accepts one connection, reads the request line and
// closes without replying -- the observable behavior of a daemon that
// predates the kind.
func startSilentListener(t *testing.T, socket string) {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf)
		_ = conn.Close()
	}()
}

func startControlReceiver(t *testing.T, socket string, stop func(ipc.BabysitStopRequest) ipc.BabysitStopResponse, status func(ipc.BabysitStatusRequest) ipc.BabysitStatusResponse) {
	t.Helper()
	recv, err := ipc.NewEventReceiver(socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = recv.Close() })
	if stop != nil {
		recv.SetBabysitStopHandler(stop)
	}
	if status != nil {
		recv.SetBabysitStatusHandler(status)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go recv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)
}

func TestBabysitStopWireFormat(t *testing.T) {
	t.Run("ack", func(t *testing.T) {
		socket := armTestSocketPath(t)
		var mu sync.Mutex
		var got ipc.BabysitStopRequest
		var calls int
		startControlReceiver(t, socket, func(req ipc.BabysitStopRequest) ipc.BabysitStopResponse {
			mu.Lock()
			defer mu.Unlock()
			got, calls = req, calls+1
			return ipc.BabysitStopResponse{OK: true}
		}, nil)

		stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "stop", "42")

		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
		}
		if stdout != "Stopped babysitting PR #42 on the host.\n" {
			t.Errorf("stdout = %q, want %q", stdout, "Stopped babysitting PR #42 on the host.\n")
		}
		mu.Lock()
		defer mu.Unlock()
		if calls != 1 || got.PR != "42" || got.Repo != "owner/repo" {
			t.Errorf("handler calls=%d request=%+v, want one request for PR 42 owner/repo", calls, got)
		}
		wantIdentity := ipc.BabysitStopRequest{PR: "42", Repo: "owner/repo", TmuxPane: "%3", TmuxSocket: armTestTmuxSocket, LaunchID: armTestLaunchID}
		if got != wantIdentity {
			t.Errorf("stop request = %+v, want the exported identity triple too: %+v", got, wantIdentity)
		}
	})

	t.Run("nack relays the reason with the host command", func(t *testing.T) {
		socket := armTestSocketPath(t)
		const reason = "no supervisor found for PR #42"
		startControlReceiver(t, socket, func(ipc.BabysitStopRequest) ipc.BabysitStopResponse {
			return ipc.BabysitStopResponse{OK: false, Reason: reason}
		}, nil)

		stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "stop", "42")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "not stopped: "+reason) || !strings.Contains(stderr, "cenci babysit stop 42") {
			t.Errorf("stderr = %q, want %q and the host command", stderr, "not stopped: "+reason)
		}
		if strings.Contains(stdout+stderr, "Stopped babysitting") {
			t.Errorf("output %q / %q must not claim a stop", stdout, stderr)
		}
	})

	t.Run("no reply reports stop status unknown", func(t *testing.T) {
		socket := armTestSocketPath(t)
		startSilentListener(t, socket)

		stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "stop", "42")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "stop status unknown") || !strings.Contains(stderr, "cenci babysit stop 42") {
			t.Errorf("stderr = %q, want %q and the host command", stderr, "stop status unknown")
		}
		if strings.Contains(stdout, "Stopped babysitting") {
			t.Errorf("stdout = %q must not claim a stop", stdout)
		}
	})
}

func TestBabysitStatusWireFormat(t *testing.T) {
	t.Run("ack prints one JSON line", func(t *testing.T) {
		socket := armTestSocketPath(t)
		var mu sync.Mutex
		var got ipc.BabysitStatusRequest
		startControlReceiver(t, socket, nil, func(req ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
			mu.Lock()
			defer mu.Unlock()
			got = req
			return ipc.BabysitStatusResponse{OK: true, Status: &ipc.BabysitStatus{PR: 42, Repo: "owner/repo", Status: "needs-input", CIFixAttempts: 3, FixCap: 3, Activity: "needs-input"}}
		})

		stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "status", "42")

		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
		}
		const want = `{"pr":42,"repo":"owner/repo","status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":false,"activity":"needs-input"}` + "\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		mu.Lock()
		defer mu.Unlock()
		if got.PR != "42" || got.Repo != "owner/repo" {
			t.Errorf("handler saw %+v, want PR 42 owner/repo", got)
		}
		wantIdentity := ipc.BabysitStatusRequest{PR: "42", Repo: "owner/repo", TmuxPane: "%3", TmuxSocket: armTestTmuxSocket, LaunchID: armTestLaunchID}
		if got != wantIdentity {
			t.Errorf("status request = %+v, want the exported identity triple too: %+v", got, wantIdentity)
		}
	})

	t.Run("nack prints the host command and exits 1", func(t *testing.T) {
		socket := armTestSocketPath(t)
		startControlReceiver(t, socket, nil, func(ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
			return ipc.BabysitStatusResponse{OK: false, Reason: "no supervisor found for PR #42"}
		})

		stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "status", "42")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "no supervisor found for PR #42") || !strings.Contains(stderr, "cenci babysit status 42") {
			t.Errorf("stderr = %q, want the reason and the host command", stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want nothing", stdout)
		}
	})

	t.Run("no reply prints the host command and exits 1", func(t *testing.T) {
		socket := armTestSocketPath(t)
		startSilentListener(t, socket)

		_, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "status", "42")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "cenci babysit status 42") {
			t.Errorf("stderr = %q, want the host command", stderr)
		}
	})
}

// hostChildEnv is armChildEnv without the sandbox gate: the host-mode child.
func hostChildEnv(t *testing.T) []string {
	t.Helper()
	return append(armChildEnv(t, writeArmTestGhShim(t)), "CENCI_SANDBOX=")
}

// TestBabysitStatusHostMode covers P4 (state file to one JSON line, no path)
// and P5 (no state exits 1) on the host.
func TestBabysitStatusHostMode(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME
	stateHome := os.Getenv("XDG_STATE_HOME")
	sum := sha256.Sum256([]byte("owner/repo"))
	stateDir := filepath.Join(stateHome, "cenci", "babysit")

	t.Run("prints the state as one JSON line without a path", func(t *testing.T) {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(stateDir, hex.EncodeToString(sum[:6])+"-42.json")
		body := `{"schemaVersion":2,"pr":"42","repo":"owner/repo","status":"needs-input","ciFixAttempts":2,"conflictFixAttempts":1}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "status", "42")

		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
		}
		const want = `{"pr":42,"repo":"owner/repo","status":"needs-input","ciFixAttempts":2,"conflictFixAttempts":1,"fixCap":3,"supervisorLive":false,"activity":"needs-input"}` + "\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if strings.Contains(stdout, stateHome) {
			t.Errorf("stdout %q contains the state home path", stdout)
		}
	})

	// #1469: the activity key follows needs-input > repairing > waiting-for-capacity
	// > monitoring, from the persisted state alone, and every other key keeps its
	// value. Each row is one state file decoded back from the real CLI's one line.
	t.Run("activity follows the persisted state", func(t *testing.T) {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(stateDir, hex.EncodeToString(sum[:6])+"-44.json")
		fresh := time.Now().UTC().Format(time.RFC3339Nano)
		wait := `"capacityWait":{"reason":"concurrency cap reached","since":"` + fresh + `","refreshedAt":"` + fresh + `"}`
		for _, tc := range []struct{ name, extra, status, want string }{
			{"monitoring", ``, "running", "monitoring"},
			{"repairing", `"repairWorkerLive":true`, "running", "repairing"},
			{"waiting-for-capacity", wait, "running", "waiting-for-capacity"},
			{"repairing beats waiting", `"repairWorkerLive":true,` + wait, "running", "repairing"},
			{"needs-input beats both", `"repairWorkerLive":true,` + wait, "needs-input", "needs-input"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := `{"schemaVersion":2,"pr":"44","repo":"owner/repo","status":"` + tc.status + `","intervalSeconds":60,"ciFixAttempts":1,"conflictFixAttempts":2`
				if tc.extra != "" {
					body += "," + tc.extra
				}
				body += "}"
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}

				stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "status", "44")

				if code != 0 {
					t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
				}
				var got map[string]any
				if err := json.Unmarshal([]byte(stdout), &got); err != nil {
					t.Fatalf("stdout %q is not one JSON object: %v", stdout, err)
				}
				want := map[string]any{"pr": 44.0, "repo": "owner/repo", "status": tc.status, "ciFixAttempts": 1.0, "conflictFixAttempts": 2.0, "fixCap": 3.0, "supervisorLive": false, "activity": tc.want}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("status object = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("no state exits 1", func(t *testing.T) {
		_, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "status", "43")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "no supervisor found for PR #43") {
			t.Errorf("stderr = %q, want %q", stderr, "no supervisor found for PR #43")
		}
	})
}

// Ordinary status must reserve its no-supervisor diagnostic for confirmed
// absence, including when an arm lost its state file.
func TestBabysitStatusHostRequiresEvidenceOfAbsence(t *testing.T) {
	const repo, pr = "owner/repo", "42"
	for _, tc := range []struct {
		name, want string
	}{
		{"confirmed", "confirmed"},
		{"unreadable", "supervision record"},
		{"lock only", "lock"},
		{"stopped with lock", "lock"},
		{"stopped state with lock", "lock"},
		{"stopped", "no supervisor found for PR #42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			armTestSocketPath(t)
			dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "cenci", "babysit")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			record := babysit.SupervisionRecordPathForTest(repo, pr)
			path := filepath.Join(dir, filepath.Base(record))
			if tc.name != "lock only" {
				arm, err := babysit.RequestForwarded(repo, pr, armTestLaunchID)
				if err != nil {
					t.Fatal(err)
				}
				if err := babysit.ConfirmSupervisionForTest(repo, pr, arm.Generation); err != nil {
					t.Fatal(err)
				}
				if strings.HasPrefix(tc.name, "stopped") {
					if err := babysit.StopSupervisionForTest(repo, pr, arm.Generation); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.name == "unreadable" {
				if err := os.WriteFile(record, []byte("{broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "stopped state with lock" {
				if err := os.WriteFile(path, []byte(`{"schemaVersion":2,"pr":"42","repo":"owner/repo","status":"stopped"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(tc.name, "lock") {
				if err := os.WriteFile(path+".lock", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "status", pr, "--json")
			if code != 1 || stdout != "" || !strings.Contains(stderr, tc.want) ||
				strings.Contains(stderr, "no supervisor found") != (tc.name == "stopped") {
				t.Errorf("status exit %d, stdout %q, stderr %q, want exit 1 and %q", code, stdout, stderr, tc.want)
			}
		})
	}
}

func TestBabysitStatusRequireIdle(t *testing.T) {
	const stopped = `{"schemaVersion":2,"pr":"42","repo":"owner/repo","status":"stopped"}`
	for _, tc := range []struct {
		name, supervision, state, want string
	}{
		{"empty store", "", "", "absent"},
		{"explicit stop without state", "stopped", "", "stopped"},
		{"explicit stop with state", "stopped", stopped, "stopped"},
		{"host stop command", "requested", strings.Replace(stopped, "stopped", "running", 1), "stopped"},
		{"requested", "requested", "", ""},
		{"pending", "pending", "", ""},
		{"refused", "refused", "", ""},
		{"stale", "stale", "", ""},
		{"confirmed without state", "confirmed", "", ""},
		{"confirmed with stopped state", "confirmed", stopped, ""},
		{"lock without records", "lock", "", ""},
		{"lock after stop", "locked stop", stopped, ""},
		{"bad supervision", "broken", stopped, ""},
		{"ambiguous supervision", "duplicate", stopped, ""},
		{"stopped state alone", "", stopped, ""},
		{"running", "stopped", strings.Replace(stopped, "stopped", "running", 1), ""},
		{"wrong owner", "stopped", strings.Replace(stopped, "owner/", "other/", 1), ""},
		{"wrong PR", "stopped", strings.Replace(stopped, "42", "41", 1), ""},
		{"wrong schema", "stopped", strings.Replace(stopped, ":2", ":9", 1), ""},
		{"pid after stop", "stopped", `{"pid":123,` + stopped[1:], ""},
		{"repair after stop", "stopped", `{"repairWorkerLive":true,` + stopped[1:], ""},
		{"repair pending", "stopped", `{"ciRepairPending":true,` + stopped[1:], ""},
		{"unknown state field", "stopped", `{"supervisorLive":true,` + stopped[1:], ""},
		{"null pid", "stopped", `{"pid":null,` + stopped[1:], ""},
		{"ambiguous state", "stopped", `{"status":"running",` + stopped[1:], ""},
		{"trailing state", "stopped", stopped + "{}", ""},
		{"bad state", "stopped", "{broken", ""},
		{"dangling state", "", "link", ""},
		{"sandbox", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			armTestSocketPath(t)
			if tc.supervision != "" && tc.supervision != "lock" {
				writeIdleTestRecord(t, tc.supervision)
			}
			if tc.supervision == "lock" || tc.supervision == "locked stop" {
				if err := os.WriteFile(hostResetStatePath(t, "42")+".lock", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state == "link" {
				if err := os.Symlink("missing", hostResetStatePath(t, "42")); err != nil {
					t.Fatal(err)
				}
			} else if tc.state != "" {
				if err := os.WriteFile(hostResetStatePath(t, "42"), []byte(tc.state), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := hostChildEnv(t)
			if tc.name == "sandbox" {
				env = armChildEnv(t, writeArmTestGhShim(t))
			}
			if tc.name == "host stop command" {
				if _, stderr, code := runBabysitCLI(t, env, "babysit", "stop", "42"); code != 0 {
					t.Fatalf("stop exited %d: %s", code, stderr)
				}
			}
			stdout, stderr, code := runBabysitCLI(t, env, "babysit", "status", "42", "--require-idle", "--json")
			if tc.want == "" {
				if code != 1 || stdout != "" || stderr == "" || strings.Contains(stderr, "no supervisor found") {
					t.Fatalf("want refusal without idle evidence, got exit %d, stdout %q, stderr %q", code, stdout, stderr)
				}
				if tc.name == "sandbox" && !strings.Contains(stderr, "host only") {
					t.Fatalf("expected host-only refusal, got %q", stderr)
				}
				return
			}
			want := map[string]any{"pr": 42.0, "repo": "owner/repo", "status": tc.want, "supervisorLive": false}
			var got map[string]any
			if code != 0 || stderr != "" || json.Unmarshal([]byte(stdout), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("want %v, got exit %d, stdout %q, stderr %q", want, code, stdout, stderr)
			}
		})
	}
}

func writeIdleTestRecord(t *testing.T, state string) {
	t.Helper()
	const repo, pr = "owner/repo", "42"
	arm, err := babysit.RequestForwarded(repo, pr, armTestLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	switch state {
	case "requested":
	case "confirmed":
		err = babysit.ConfirmSupervisionForTest(repo, pr, arm.Generation)
	case "stopped", "locked stop":
		err = babysit.StopSupervisionForTest(repo, pr, arm.Generation)
	case "refused":
		err = babysit.RefuseForwarded(arm, "capacity unavailable")
	case "broken":
		err = os.WriteFile(hostRecordPath(t, pr), []byte("{broken"), 0o600)
	case "pending", "stale", "duplicate":
		if state == "pending" {
			if err := babysit.ForwardedSpawned(arm, os.Getpid()); err != nil {
				t.Fatal(err)
			}
		}
		path := hostRecordPath(t, pr)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		record := strings.Replace(string(data), `"requested"`, `"pending"`, 1)
		if state == "duplicate" {
			record = strings.Replace(record, `"state":"pending"`, `"state":"pending","state":"stopped"`, 1)
		}
		err = os.WriteFile(path, []byte(record), 0o600)
	default:
		t.Fatalf("unknown supervision fixture %q", state)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestBabysitStatusUsageErrorsExitTwo(t *testing.T) {
	armTestSocketPath(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no pr", []string{"babysit", "status"}},
		{"extra argument", []string{"babysit", "status", "42", "extra"}},
		{"non-numeric pr", []string{"babysit", "status", "abc"}},
		{"idle without json", []string{"babysit", "status", "42", "--require-idle"}},
		{"idle with state override", []string{"babysit", "status", "42", "--require-idle", "--json", "--state-dir", t.TempDir()}},
		{"idle with empty override", []string{"babysit", "status", "42", "--state-dir=", "--require-idle", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code := runBabysitCLI(t, hostChildEnv(t), tc.args...)
			if code != 2 {
				t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, "cenci babysit status") {
				t.Errorf("stderr = %q, want a usage line naming the command", stderr)
			}
		})
	}
}

// -- #1391: host-only `babysit reset` ---------------------------------------

// TestBabysitResetRefusesInSandboxWithoutSocketTraffic covers P8: inside a
// sandbox the reset exits 1, says the supervisor runs on the host, names the
// host command, and never touches the event socket (a reset lifts the repair
// cap, so no socket kind carries it). A positive control proves the listener
// would have seen a connection.
func TestBabysitResetRefusesInSandboxWithoutSocketTraffic(t *testing.T) {
	socket := armTestSocketPath(t)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	unixLn := ln.(*net.UnixListener)

	stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "reset", "42")

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stderr, "runs on the host") || !strings.Contains(stderr, "cenci babysit reset 42") {
		t.Errorf("stderr = %q, want it to say the supervisor runs on the host and name `cenci babysit reset 42`", stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}

	_ = unixLn.SetDeadline(time.Now().Add(300 * time.Millisecond))
	conn, err := unixLn.Accept()
	if err == nil {
		_ = conn.Close()
		t.Fatal("the reset opened a connection to the event socket")
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("Accept err = %v, want a timeout (no connection)", err)
	}

	go func() {
		if c, dialErr := net.Dial("unix", socket); dialErr == nil {
			_ = c.Close()
		}
	}()
	_ = unixLn.SetDeadline(time.Now().Add(5 * time.Second))
	control, err := unixLn.Accept()
	if err != nil {
		t.Fatalf("control: a dial was not observed by the listener: %v", err)
	}
	_ = control.Close()
}

// hostResetStatePath returns the host state-file path for owner/repo PR pr
// under the isolated XDG_STATE_HOME that armTestSocketPath set.
func hostResetStatePath(t *testing.T, pr string) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "cenci", "babysit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("owner/repo"))
	return filepath.Join(dir, hex.EncodeToString(sum[:6])+"-"+pr+".json")
}

// TestBabysitResetHostModeExitCodes covers the host-side refusals through the
// real binary: P13 (no state), P14 (undecodable state), P17 (lock without a
// pid) and P19 (refused agent, exit 2). Every refusal leaves the files alone.
func TestBabysitResetHostModeExitCodes(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME

	t.Run("no state", func(t *testing.T) {
		_, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "43")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "no supervisor found for PR #43") {
			t.Errorf("stderr = %q, want %q", stderr, "no supervisor found for PR #43")
		}
	})

	t.Run("undecodable state", func(t *testing.T) {
		path := hostResetStatePath(t, "44")
		const garbage = "{not json"
		if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "44")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "decode babysit state") {
			t.Errorf("stderr = %q, want the strict decode error", stderr)
		}
		if got, _ := os.ReadFile(path); string(got) != garbage {
			t.Errorf("state file = %q, want it unchanged", got)
		}
	})

	t.Run("lock without a pid", func(t *testing.T) {
		path := hostResetStatePath(t, "45")
		body := `{"schemaVersion":2,"pr":"45","repo":"owner/repo","agent":"claude","status":"needs-input","ciFixAttempts":3}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".lock", []byte("99999\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "45")

		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr, "supervisor already running for PR #45") {
			t.Errorf("stderr = %q, want the already-running refusal", stderr)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("state file = %q, want it unchanged", got)
		}
		if _, err := os.Stat(path + ".lock"); err != nil {
			t.Errorf("lock was removed: %v", err)
		}
	})

	t.Run("refused agent exits 2 before any change", func(t *testing.T) {
		path := hostResetStatePath(t, "46")
		body := `{"schemaVersion":2,"pr":"46","repo":"owner/repo","agent":"opencode","status":"needs-input","ciFixAttempts":3}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "46")

		if code != 2 {
			t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
		}
		if reason := sandbox.AgentDisabledReason("opencode"); !strings.Contains(stderr, reason) {
			t.Errorf("stderr = %q, want the refusal %q", stderr, reason)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("state file = %q, want it unchanged", got)
		}
	})
}

// TestBabysitResetReArmFailureExitsOne covers Q7 through the real binary: the
// budget is zeroed and saved, then the re-arm fails (the supervisor log path
// is a directory, so it cannot be opened and no supervisor is spawned). The
// command exits 1 with the "budget reset ... but not re-armed" message naming
// the manual re-arm, and the zeroed budget stays on disk.
func TestBabysitResetReArmFailureExitsOne(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME
	path := hostResetStatePath(t, "47")
	body := `{"schemaVersion":2,"pr":"47","repo":"owner/repo","agent":"claude","intervalSeconds":300,"status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":3}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := strings.TrimSuffix(path, ".json") + ".log"
	if err := os.Mkdir(logPath, 0o700); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "47")

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stderr %q)", code, stderr)
	}
	for _, want := range []string{"budget reset for PR #47 but not re-armed:", "re-arm with cenci babysit 47 --agent claude"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
	if !strings.Contains(stdout, "Reset the retry budget for PR #47.") {
		t.Errorf("stdout = %q, want the reset line (the budget was reset before the re-arm failed)", stdout)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		PR                  string `json:"pr"`
		Repo                string `json:"repo"`
		CIFixAttempts       int    `json:"ciFixAttempts"`
		ConflictFixAttempts int    `json:"conflictFixAttempts"`
	}
	if err := json.Unmarshal(saved, &got); err != nil {
		t.Fatalf("state = %s, want valid JSON: %v", saved, err)
	}
	if got.PR != "47" || got.Repo != "owner/repo" {
		t.Errorf("state identity = pr %q repo %q, want pr \"47\" repo \"owner/repo\" (state %s)", got.PR, got.Repo, saved)
	}
	if got.CIFixAttempts != 0 || got.ConflictFixAttempts != 0 {
		t.Errorf("state budget = ci %d conflict %d, want both left zeroed (state %s)", got.CIFixAttempts, got.ConflictFixAttempts, saved)
	}
}

func TestBabysitResetUsageErrorsExitTwo(t *testing.T) {
	armTestSocketPath(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no pr", []string{"babysit", "reset"}},
		{"extra argument", []string{"babysit", "reset", "42", "extra"}},
		{"non-numeric pr", []string{"babysit", "reset", "abc"}},
		{"non-positive pr", []string{"babysit", "reset", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code := runBabysitCLI(t, hostChildEnv(t), tc.args...)
			if code != 2 {
				t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, "cenci babysit reset") {
				t.Errorf("stderr = %q, want a usage line naming the command", stderr)
			}
		})
	}
}

// -- #1472: host-only, attended-only `babysit resolve` ------------------------

// resolveChildEnv is the host-mode child with an attended session: the ambient
// CENCI_ATTENDED (the dev sandbox sets it to 0) and its origin marker are cleared
// (watch/docs/test-isolation.md), so each case sets the gates it exercises.
func resolveChildEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	return append(hostChildEnv(t), append([]string{"CENCI_ATTENDED=", "CENCI_ATTENDED_ORIGIN="}, extra...)...)
}

// resolveStateBody is a stopped supervisor state for owner/repo PR pr holding
// two pending discussion keys and one addressed key.
func resolveStateBody(pr string) string {
	rev := strings.Repeat("b", 64)
	return `{"schemaVersion":2,"pr":"` + pr + `","repo":"owner/repo","status":"stopped",` +
		`"addressedCommentKeys":["discussion:9"],"pendingCommentKeys":["comment:2","discussion:11","discussion:12"],` +
		`"launchedFeedbackKeys":["discussion:11"],"discussionRevisions":{"discussion:11":"` + rev + `","discussion:12":"` + rev + `"}}`
}

// TestBabysitResolveExitCodes covers AC 80 through the real binary: exit 0 on a
// host with an attended environment (the resolution recorded as a human-cli
// receipt; a stopped state is not re-armed), exit 1 for every refusal with the
// state file byte-identical, and exit 2 for usage errors.
func TestBabysitResolveExitCodes(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME

	t.Run("a pending discussion key on an attended host exits 0", func(t *testing.T) {
		path := hostResetStatePath(t, "50")
		if err := os.WriteFile(path, []byte(resolveStateBody("50")), 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "50", "discussion:11")

		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "Resolved discussion:11 for PR #50") {
			t.Errorf("stdout = %q, want the resolved line", stdout)
		}
		saved, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Status   string                    `json:"status"`
			Pending  []string                  `json:"pendingCommentKeys"`
			Resolved []string                  `json:"addressedCommentKeys"`
			Launched []string                  `json:"launchedFeedbackKeys"`
			Receipts map[string]map[string]any `json:"discussionReceipts"`
		}
		if err := json.Unmarshal(saved, &got); err != nil {
			t.Fatalf("state = %s, want valid JSON: %v", saved, err)
		}
		if got.Status != "stopped" {
			t.Errorf("status = %q, want the stopped state kept (not re-armed)", got.Status)
		}
		if strings.Join(got.Pending, ",") != "comment:2,discussion:12" || strings.Join(got.Resolved, ",") != "discussion:9,discussion:11" || len(got.Launched) != 0 {
			t.Errorf("pending %v addressed %v launched %v, want discussion:11 moved to addressed", got.Pending, got.Resolved, got.Launched)
		}
		if src := got.Receipts["discussion:11"]["source"]; src != "human-cli" {
			t.Errorf("receipt source = %v, want human-cli (state %s)", src, saved)
		}
	})

	refusals := []struct {
		name   string
		pr     string
		key    string
		env    []string
		stderr string
	}{
		{"CENCI_SANDBOX=1 exits 1", "51", "discussion:11", []string{"CENCI_SANDBOX=1"}, "runs on the host"},
		{"CENCI_ATTENDED=0 exits 1", "52", "discussion:11", []string{"CENCI_ATTENDED=0"}, "CENCI_ATTENDED=0"},
		{"CENCI_ATTENDED=0 with the host-config origin still exits 1", "53", "discussion:11", []string{"CENCI_ATTENDED=0", "CENCI_ATTENDED_ORIGIN=host-config"}, "CENCI_ATTENDED=0"},
		{"a babysit supervisor environment exits 1", "54", "discussion:11", []string{"CENCI_BABYSIT_SUPERVISOR=1"}, "inside a babysit supervisor"},
		{"a comment key exits 1 naming GitHub", "55", "comment:2", nil, "resolve it on GitHub"},
		{"a review key exits 1 naming GitHub", "56", "review:7", nil, "resolve it on GitHub"},
		{"an addressed key exits 1", "57", "discussion:9", nil, "is not pending"},
		{"an unknown key exits 1", "58", "discussion:99", nil, "is not pending"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			path := hostResetStatePath(t, tc.pr)
			body := resolveStateBody(tc.pr)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			stdout, stderr, code := runBabysitCLI(t, resolveChildEnv(t, tc.env...), "babysit", "resolve", tc.pr, tc.key)

			if code != 1 {
				t.Errorf("exit code = %d, want 1 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, tc.stderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Errorf("state file = %q, want it byte-identical", got)
			}
		})
	}

	t.Run("an unreadable state exits 1 naming the path and keeps the file", func(t *testing.T) {
		path := hostResetStatePath(t, "59")
		const garbage = `{"schemaVersion":2,"pr":"59","pendingCommentKeys":["discussion:11"`
		if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "59", "discussion:11")

		if code != 1 {
			t.Errorf("exit code = %d, want 1 (stderr %q)", code, stderr)
		}
		if !strings.Contains(stderr, "babysit state unreadable: "+path+": ") {
			t.Errorf("stderr = %q, want the unreadable reason naming %s", stderr, path)
		}
		if got, _ := os.ReadFile(path); string(got) != garbage {
			t.Errorf("state file = %q, want it byte-identical", got)
		}
	})

	t.Run("no state exits 1", func(t *testing.T) {
		_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "60", "discussion:11")

		if code != 1 || !strings.Contains(stderr, "no supervisor found for PR #60") {
			t.Errorf("exit code = %d stderr = %q, want 1 and the no-supervisor message", code, stderr)
		}
	})

	t.Run("a refused agent exits 2 before any change", func(t *testing.T) {
		path := hostResetStatePath(t, "61")
		body := `{"schemaVersion":2,"pr":"61","repo":"owner/repo","agent":"opencode","status":"needs-input","pendingCommentKeys":["discussion:11"],"discussionRevisions":{"discussion:11":"` + strings.Repeat("b", 64) + `"}}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "61", "discussion:11")

		if code != 2 {
			t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
		}
		if reason := sandbox.AgentDisabledReason("opencode"); !strings.Contains(stderr, reason) {
			t.Errorf("stderr = %q, want the refusal %q", stderr, reason)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("state file = %q, want it byte-identical", got)
		}
	})
}

// resolveActorStateBody is a stopped supervisor state for owner/repo PR pr holding an
// inline comment key (resolved on GitHub by the automation login) and a review key
// (dismissed by an unknown actor), both held for their resolution actor (#862).
func resolveActorStateBody(pr string) string {
	return `{"schemaVersion":2,"pr":"` + pr + `","repo":"owner/repo","status":"stopped",` +
		`"addressedCommentKeys":["comment:1"],"pendingCommentKeys":["comment:2","review:7"],` +
		`"launchedFeedbackKeys":["comment:2","review:7"],"heldUntrustedKeys":["comment:2","review:7"],` +
		`"actorHeldKeys":{"comment:2":"cenci-automation","review:7":""}}`
}

// TestBabysitResolveActorHeldKeysExitCodes covers #862 AC 35-37 through the real
// binary: a held comment:/review: key on an attended host exits 0 and records an
// attestation (the key stays pending, GitHub decides), a key that is not held exits 1
// naming GitHub, and every existing environment refusal still exits 1 -- each leaving
// the state file byte-identical.
func TestBabysitResolveActorHeldKeysExitCodes(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME

	for _, tc := range []struct{ pr, key, actor, other string }{
		{"70", "comment:2", "cenci-automation", "review:7"},
		{"71", "review:7", "", "comment:2"},
	} {
		t.Run("a held "+tc.key+" on an attended host exits 0 and records an attestation", func(t *testing.T) {
			path := hostResetStatePath(t, tc.pr)
			if err := os.WriteFile(path, []byte(resolveActorStateBody(tc.pr)), 0o600); err != nil {
				t.Fatal(err)
			}

			stdout, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", tc.pr, tc.key)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
			}
			if want := "Resolved " + tc.key + " for PR #" + tc.pr; !strings.Contains(stdout, want) {
				t.Errorf("stdout = %q, want %q", stdout, want)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Status       string            `json:"status"`
				Pending      []string          `json:"pendingCommentKeys"`
				Addressed    []string          `json:"addressedCommentKeys"`
				Held         map[string]string `json:"actorHeldKeys"`
				Untrusted    []string          `json:"heldUntrustedKeys"`
				Attestations map[string]struct {
					Actor      string `json:"actor"`
					AttestedAt string `json:"attestedAt"`
					Source     string `json:"source"`
				} `json:"actorAttestations"`
			}
			if err := json.Unmarshal(saved, &got); err != nil {
				t.Fatalf("state = %s, want valid JSON: %v", saved, err)
			}
			if got.Status != "stopped" {
				t.Errorf("status = %q, want the stopped state kept (not re-armed)", got.Status)
			}
			if strings.Join(got.Pending, ",") != "comment:2,review:7" || strings.Join(got.Addressed, ",") != "comment:1" {
				t.Errorf("pending %v addressed %v, want both untouched: the key is attested, not addressed", got.Pending, got.Addressed)
			}
			if len(got.Held) != 1 || got.Held[tc.other] != map[string]string{"comment:2": "cenci-automation", "review:7": ""}[tc.other] {
				t.Errorf("actorHeldKeys = %v, want only %s still held", got.Held, tc.other)
			}
			if strings.Join(got.Untrusted, ",") != tc.other {
				t.Errorf("heldUntrustedKeys = %v, want only %s still held", got.Untrusted, tc.other)
			}
			att, ok := got.Attestations[tc.key]
			if !ok || len(got.Attestations) != 1 || att.Actor != tc.actor || att.Source != "human-cli" || att.AttestedAt == "" {
				t.Errorf("actorAttestations = %+v, want one human-cli attestation for %s by %q (state %s)", got.Attestations, tc.key, tc.actor, saved)
			}
		})
	}

	refusals := []struct {
		name   string
		pr     string
		key    string
		env    []string
		stderr string
	}{
		{"a comment key that is not held exits 1 naming GitHub", "72", "comment:99", nil, "resolve it on GitHub"},
		{"a review key that is not held exits 1 naming GitHub", "73", "review:99", nil, "resolve it on GitHub"},
		{"an addressed comment key exits 1 naming GitHub", "74", "comment:1", nil, "resolve it on GitHub"},
		{"a held comment key with CENCI_SANDBOX=1 exits 1", "75", "comment:2", []string{"CENCI_SANDBOX=1"}, "runs on the host"},
		{"a held review key with CENCI_SANDBOX=1 exits 1", "76", "review:7", []string{"CENCI_SANDBOX=1"}, "runs on the host"},
		{"a held comment key with CENCI_ATTENDED=0 exits 1", "77", "comment:2", []string{"CENCI_ATTENDED=0"}, "CENCI_ATTENDED=0"},
		{"a held review key with CENCI_ATTENDED=0 exits 1", "78", "review:7", []string{"CENCI_ATTENDED=0"}, "CENCI_ATTENDED=0"},
		{"a held comment key inside a supervisor exits 1", "79", "comment:2", []string{"CENCI_BABYSIT_SUPERVISOR=1"}, "inside a babysit supervisor"},
		{"a held review key inside a supervisor exits 1", "80", "review:7", []string{"CENCI_BABYSIT_SUPERVISOR=1"}, "inside a babysit supervisor"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			path := hostResetStatePath(t, tc.pr)
			body := resolveActorStateBody(tc.pr)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			stdout, stderr, code := runBabysitCLI(t, resolveChildEnv(t, tc.env...), "babysit", "resolve", tc.pr, tc.key)

			if code != 1 {
				t.Errorf("exit code = %d, want 1 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, tc.stderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tc.stderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Errorf("state file = %q, want it byte-identical", got)
			}
		})
	}
}

// resolveUsageLine is the usage line #862 AC 38 pins: every target the command accepts.
const resolveUsageLine = "cenci babysit resolve <pr> discussion:<id>|comment:<id>|review:<id>|head:<sha> [--state-dir <dir>]"

// TestBabysitResolveMalformedCommentOrReviewKeyExitsTwoWithTheFullUsageLine covers
// #862 AC 38: a malformed comment:/review: id exits 2 with the usage line naming every
// target, and leaves the state file byte-identical.
func TestBabysitResolveMalformedCommentOrReviewKeyExitsTwoWithTheFullUsageLine(t *testing.T) {
	armTestSocketPath(t)
	for _, key := range []string{"comment:", "review:", "comment:abc", "review:abc", "comment:0", "review:0", "comment:-3", "review:007", "foo"} {
		t.Run(key, func(t *testing.T) {
			path := hostResetStatePath(t, "81")
			body := resolveActorStateBody("81")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "81", key)

			if code != 2 {
				t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, resolveUsageLine) {
				t.Errorf("stderr = %q, want the usage line %q", stderr, resolveUsageLine)
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Errorf("state file = %q, want it byte-identical", got)
			}
		})
	}
}

func TestBabysitResolveUsageErrorsExitTwo(t *testing.T) {
	armTestSocketPath(t)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no pr", []string{"babysit", "resolve"}},
		{"no key", []string{"babysit", "resolve", "42"}},
		{"extra argument", []string{"babysit", "resolve", "42", "discussion:11", "extra"}},
		{"non-numeric pr", []string{"babysit", "resolve", "abc", "discussion:11"}},
		{"non-positive pr", []string{"babysit", "resolve", "0", "discussion:11"}},
		{"malformed key", []string{"babysit", "resolve", "42", "foo"}},
		{"discussion key without an id", []string{"babysit", "resolve", "42", "discussion:"}},
		{"discussion key with a non-numeric id", []string{"babysit", "resolve", "42", "discussion:abc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), tc.args...)
			if code != 2 {
				t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, "cenci babysit resolve") {
				t.Errorf("stderr = %q, want a usage line naming the command", stderr)
			}
		})
	}
}

// TestBabysitResolveMalformedHeadExitsTwoWithTheHeadUsageLine covers #1539 AC 55
// through the real binary: a `head:` value that is not 40 or 64 lowercase hex
// characters exits 2 with the updated usage line (which names `head:<sha>`), and
// a state file holding a head-move hold stays byte-identical.
func TestBabysitResolveMalformedHeadExitsTwoWithTheHeadUsageLine(t *testing.T) {
	armTestSocketPath(t)
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"empty", "head:"},
		{"too short", "head:abc123"},
		{"wrong length", "head:" + strings.Repeat("a", 41)},
		{"uppercase hex", "head:" + strings.Repeat("A", 40)},
		{"non-hex", "head:" + strings.Repeat("z", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := hostResetStatePath(t, "63")
			body := `{"schemaVersion":2,"pr":"63","repo":"owner/repo","status":"stopped","headMoveHold":{"headSha":"` + strings.Repeat("d", 40) + `","nonce":"n","raisedAt":"2026-11-18T09:00:00Z"}}`
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			_, stderr, code := runBabysitCLI(t, resolveChildEnv(t), "babysit", "resolve", "63", tc.key)

			if code != 2 {
				t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
			}
			if !strings.Contains(stderr, resolveUsageLine) {
				t.Errorf("stderr = %q, want the usage line %q", stderr, resolveUsageLine)
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Errorf("state file = %q, want it byte-identical", got)
			}
		})
	}
}

// TestBabysitArmRefusesAnUnreadableStateAtArm covers AC 91 through the real
// binary: an arm over an undecodable state file exits 1 naming the reason and the
// path, leaves the file byte-identical and starts no supervisor (no lock, no log).
func TestBabysitArmRefusesAnUnreadableStateAtArm(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME
	path := hostResetStatePath(t, "62")
	const garbage = `{"schemaVersion":2,"pr":"62","repo":"owner/repo","pendingCommentKeys":["discussion:11"`
	if err := os.WriteFile(path, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "62", "--agent", "claude")

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (stdout %q stderr %q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "babysit state unreadable") || !strings.Contains(stderr, path) {
		t.Errorf("stderr = %q, want the unreadable reason naming %s", stderr, path)
	}
	if got, _ := os.ReadFile(path); string(got) != garbage {
		t.Errorf("state file = %q, want it byte-identical", got)
	}
	for _, leftover := range []string{path + ".lock", strings.TrimSuffix(path, ".json") + ".log"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Errorf("%s exists (stat err = %v), want no supervisor started", leftover, err)
		}
	}
}

// -- #1739: `cenci babysit <pr> --json` through the real binary ---------------

// armJSON is the one object `cenci babysit <pr> --json` prints.
type armJSON struct {
	Outcome    string
	PR         int
	Repo       string
	Generation int64
	Where      string
	Reason     string
}

// decodeArmJSON requires stdout to be exactly one JSON line with exactly the six
// documented keys.
func decodeArmJSON(t *testing.T, stdout string) armJSON {
	t.Helper()
	if strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("stdout = %q, want exactly one JSON line", stdout)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &keys); err != nil {
		t.Fatalf("stdout %q is not one JSON object: %v", stdout, err)
	}
	for _, want := range []string{"outcome", "pr", "repo", "generation", "where", "reason"} {
		if _, ok := keys[want]; !ok {
			t.Errorf("object %q lacks the %q key", stdout, want)
		}
	}
	var out armJSON
	dec := json.NewDecoder(strings.NewReader(stdout))
	dec.DisallowUnknownFields() // with the six keys required above: exactly those keys
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	return out
}

// hostRecordPath is the supervision record file for owner/repo PR pr under the
// isolated XDG_STATE_HOME.
func hostRecordPath(t *testing.T, pr string) string {
	t.Helper()
	state := hostResetStatePath(t, pr)
	if err := os.Chmod(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(state), "supervision")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, filepath.Base(state))
}

// writeConfirmedRecord seeds a confirmed generation-1 record for owner/repo PR 42
// owned by this test process, the way a live detached supervisor would leave it.
func writeConfirmedRecord(t *testing.T, path string) {
	t.Helper()
	pid := os.Getpid()
	start, alive := capacity.ProbeProcess(pid)
	if !alive {
		t.Fatal("the test process is not live")
	}
	proc := `{"pid":` + strconv.Itoa(pid) + `,"start":"` + start + `"}`
	body := `{"schema":1,"repo":"owner/repo","pr":42,"generation":1,"state":"confirmed","origin":"process:` +
		strconv.Itoa(pid) + `:` + start + `","requester":` + proc + `,"child":{"pid":0,"start":""},"owner":` + proc +
		`,"reason":"","updatedAt":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// P5 host: a duplicate (a confirmed record owned by a live process) prints one
// object and exits 0, and starts nothing.
func TestBabysitArmJSONDuplicateExitsZero(t *testing.T) {
	armTestSocketPath(t)
	record := hostRecordPath(t, "42")
	writeConfirmedRecord(t, record)

	stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "42", "--agent", "claude", "--json")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout %q stderr %q)", code, stdout, stderr)
	}
	got := decodeArmJSON(t, stdout)
	if got.Outcome != "duplicate" || got.PR != 42 || got.Repo != "owner/repo" || got.Generation != 1 || got.Where != "host" {
		t.Errorf("object = %+v, want a host duplicate of owner/repo#42 generation 1", got)
	}
	log := strings.TrimSuffix(hostResetStatePath(t, "42"), ".json") + ".log"
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("a supervisor log exists (stat err %v): a duplicate must start nothing", err)
	}
}

// P5 host: a confirmed arm through a real detached child. The gh shim answers the
// PR as closed, so the child confirms its record, meets the terminal PR, stops the
// record and exits by itself (nothing is left running); the parent reports
// confirmed with one object and exit 0 whether it polled the record before or after
// that stop.
func TestBabysitArmJSONConfirmedExitsZero(t *testing.T) {
	armTestSocketPath(t)
	ghDir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"pr view\" ]; then\n  echo '{\"number\":42,\"title\":\"t\",\"state\":\"CLOSED\"}'\nelse\n  echo owner/repo\nfi\n"
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runBabysitCLI(t, append(armChildEnv(t, ghDir), "CENCI_SANDBOX="), "babysit", "42", "--agent", "claude", "--json")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout %q stderr %q)", code, stdout, stderr)
	}
	got := decodeArmJSON(t, stdout)
	if got.Outcome != "confirmed" || got.PR != 42 || got.Repo != "owner/repo" || got.Generation != 1 || got.Where != "host" || got.Reason != "" {
		t.Errorf("object = %+v, want a host confirmed owner/repo#42 generation 1 with no reason", got)
	}
	waitForDetachedChildDone(t, "42")
}

// #1682 P61, P63: a host arm with no tmux records Herdr Core, confirms even with
// no Core listening, and its supervisor stays live after the arming command ends.
func TestBabysitHostArmOutsideTmuxRecordsHerdrCore(t *testing.T) {
	armTestSocketPath(t)
	ghDir := t.TempDir()
	script := "#!/bin/sh\ncase \"$1 $2\" in\n\"pr view\") echo '{\"number\":42,\"state\":\"OPEN\"}' ;;\n\"repo view\") echo owner/repo ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	core := filepath.Join(t.TempDir(), "no-core.sock")
	env := append(armChildEnv(t, ghDir), "CENCI_SANDBOX=", "TMUX=", "TMUX_PANE=", "HOME="+t.TempDir(), "HC_SOCKET="+core)

	stdout, stderr, code := runBabysitCLI(t, env, "babysit", "42", "--agent", "claude", "--json")
	t.Cleanup(func() { runBabysitCLI(t, env, "babysit", "stop", "42") })

	if code != 0 || decodeArmJSON(t, stdout).Outcome != "confirmed" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want a confirmed arm", code, stdout, stderr)
	}
	body, err := os.ReadFile(hostResetStatePath(t, "42"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"launchBackend": "herdr"`, `"launchEndpoint": "` + core + `"`, `"launchDir": "`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("state %s lacks %s", body, want)
		}
	}
	if strings.Contains(string(body), `"launchSession"`) {
		t.Errorf("state %s records a tmux session", body)
	}
	status, stderr, code := runBabysitCLI(t, env, "babysit", "status", "42")
	if code != 0 || !strings.Contains(status, `"supervisorLive":true`) {
		t.Errorf("status exit %d, stdout %q, stderr %q; want a live supervisor", code, status, stderr)
	}
}

// #2111: the real binary, started the way the daemon starts its arming child for
// owner/repo, supervises owner/repo only, although `gh repo view` in that checkout
// names another repository (as it does with an `upstream` remote or a `gh repo
// set-default`). The test plays the daemon through the babysit package.
func TestBabysitArmingChildSupervisesOnlyTheDaemonsRepository(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME
	const verified, other, pr = "owner/repo", "other/project", "42"
	ghDir, ghLog := t.TempDir(), filepath.Join(t.TempDir(), "gh.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + ghLog + "'\ncase \"$1 $2\" in\n\"pr view\") echo '{\"number\":42,\"state\":\"OPEN\"}' ;;\n\"repo view\") echo " + other + " ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The daemon's own environment, pointed away from any real tmux server or Core.
	daemonEnv := append(armChildEnv(t, ghDir), "TMUX=", "TMUX_PANE=", "HOME="+t.TempDir(), "HC_SOCKET="+filepath.Join(t.TempDir(), "no-core.sock"))

	arm, err := babysit.RequestForwarded(verified, pr, armTestLaunchID)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	child := exec.Command(binaryPath, "babysit", pr, "--agent", "claude", "--backend", "herdr", "--dir", dir)
	child.Dir = dir
	child.Env = append(babysit.ScrubSupervisorEnv(daemonEnv), arm.ChildEnv()...)
	var output strings.Builder
	child.Stdout, child.Stderr = &output, &output

	// Registered before anything is started or asserted, so no supervisor outlives
	// the test. Stop resolves the repository with `gh repo view`, so it gets a shim
	// that names the verified one.
	stopEnv := append(babysit.ScrubSupervisorEnv(daemonEnv), "PATH="+writeArmTestGhShim(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() { stopSupervisorAndWait(t, stopEnv, pr) })

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = child.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-exited
	})
	if err := babysit.ForwardedSpawned(arm, child.Process.Pid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, stored := babysit.AwaitForwarded(ctx, arm, exited)
	<-exited

	if result != babysit.ForwardedConfirmed || exitErr != nil {
		t.Fatalf("wait = %v (%q), child exit = %v: %s", result, stored, exitErr, output.String())
	}
	wantState := hostResetStatePath(t, pr) // owner/repo's state file
	for _, recordsDir := range []string{filepath.Dir(wantState), filepath.Join(filepath.Dir(wantState), "supervision")} {
		got, err := filepath.Glob(filepath.Join(recordsDir, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{filepath.Join(recordsDir, filepath.Base(wantState))}; !reflect.DeepEqual(got, want) {
			t.Errorf("files of %s = %q, want only %s's %q (none of %s)", recordsDir, got, verified, want, other)
		}
	}
	calls, err := os.ReadFile(ghLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "pr view") || strings.Contains(string(calls), "repo view") {
		t.Errorf("gh calls = %q, want a `pr view` and no `repo view`", calls)
	}
}

// stopSupervisorAndWait stops the host supervisor of owner/repo PR pr and waits for
// its process to be gone. It does nothing when no state names one.
func stopSupervisorAndWait(t *testing.T, env []string, pr string) {
	t.Helper()
	body, err := os.ReadFile(hostResetStatePath(t, pr))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var state struct {
		PID int `json:"pid"`
	}
	if err != nil || json.Unmarshal(body, &state) != nil || state.PID <= 0 {
		t.Errorf("state = %q (%v), want the supervisor's pid to stop it by", body, err)
	}
	if _, stderr, code := runBabysitCLI(t, env, "babysit", "stop", pr); code != 0 {
		t.Errorf("stop exited %d: %s", code, stderr)
		return
	}
	for deadline := time.Now().Add(10 * time.Second); state.PID > 0; time.Sleep(20 * time.Millisecond) {
		if _, alive := capacity.ProbeProcess(state.PID); !alive {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("supervisor %d of PR #%s is still running", state.PID, pr)
			return
		}
	}
}

// waitForDetachedChildDone waits for the detached child of a confirmed arm to
// finish its terminal tick: it stops its supervision record, then removes its
// lock as its last write to the state directory. The child outlives the CLI, so
// without this wait it can still be writing when t.TempDir's cleanup removes the
// directory.
func waitForDetachedChildDone(t *testing.T, pr string) {
	t.Helper()
	state := hostResetStatePath(t, pr)
	record := filepath.Join(filepath.Dir(state), "supervision", filepath.Base(state))
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		body, _ := os.ReadFile(record)
		_, lockErr := os.Stat(state + ".lock")
		if strings.Contains(string(body), `"state":"stopped"`) && os.IsNotExist(lockErr) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the detached child for PR #%s did not stop its record and release its lock within 10s", pr)
}

// P5 host: an unreadable record refuses the arm (exit 1) with a path-free reason
// and leaves the file byte-identical.
func TestBabysitArmJSONUnreadableRecordIsRefused(t *testing.T) {
	armTestSocketPath(t)
	record := hostRecordPath(t, "42")
	const garbage = `{"schema":1,"repo":`
	if err := os.WriteFile(record, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "42", "--agent", "claude", "--json")

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout %q stderr %q)", code, stdout, stderr)
	}
	got := decodeArmJSON(t, stdout)
	if got.Outcome != "refused" || got.Reason == "" || strings.Contains(got.Reason, record) || got.Where != "host" {
		t.Errorf("object = %+v, want a host refusal with a non-empty, path-free reason", got)
	}
	if after, _ := os.ReadFile(record); string(after) != garbage {
		t.Errorf("record = %q, want it byte-identical", after)
	}
}

// P5: --json with --once, and every malformed call, is a usage error: exit 2,
// nothing on stdout.
func TestBabysitArmJSONUsageErrorsExitTwo(t *testing.T) {
	armTestSocketPath(t)
	for name, args := range map[string][]string{
		"with --once":       {"babysit", "42", "--agent", "claude", "--json", "--once"},
		"without a PR":      {"babysit", "--json"},
		"without an agent":  {"babysit", "42", "--json"},
		"an unknown flag":   {"babysit", "42", "--agent", "claude", "--json", "--nope"},
		"an extra argument": {"babysit", "42", "--agent", "claude", "--json", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, "usage") {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no stdout and a usage line", code, stdout, stderr)
			}
		})
	}
}

// P5 forwarded: a daemon ack with no outcome is pending (exit 1), a nack is
// refused with the daemon's reason verbatim (exit 1), silence is unknown and a
// request nothing was listening for is refused (exit 1); every object says where:
// forwarded. The generation is the one the daemon reported, 0 when it reported
// none (#1786); confirmed and duplicate exit 0.
func TestBabysitArmJSONForwarded(t *testing.T) {
	const reason = "a reason the daemon defines"
	for _, tc := range []struct {
		name        string
		resp        *ipc.ArmResponse
		undelivered bool
		outcome     string
		generation  int64
		reason      string
		exit        int
	}{
		{"bare ack from an old daemon", &ipc.ArmResponse{OK: true}, false, "pending", 0, "", 1},
		{"nack", &ipc.ArmResponse{OK: false, Reason: reason}, false, "refused", 0, reason, 1},
		{"refused with a generation", &ipc.ArmResponse{Outcome: ipc.ArmOutcomeRefused, Generation: 6, Reason: reason}, false, "refused", 6, reason, 1},
		{"pending", &ipc.ArmResponse{Outcome: ipc.ArmOutcomePending, Generation: 3, Reason: reason}, false, "pending", 3, reason, 1},
		{"confirmed", &ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 4}, false, "confirmed", 4, "", 0},
		{"duplicate", &ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeDuplicate, Generation: 2}, false, "duplicate", 2, "", 0},
		{"an inconsistent reply", &ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeRefused, Generation: 2, Reason: reason}, false, "unknown", 0, "", 1},
		{"silence", nil, false, "unknown", 0, "", 1},
		{"undelivered", nil, true, "refused", 0, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := armTestSocketPath(t)
			switch {
			case tc.undelivered:
			case tc.resp == nil:
				startSilentListener(t, socket)
			default:
				recv, err := ipc.NewEventReceiver(socket)
				if err != nil {
					t.Fatalf("listen: %v", err)
				}
				defer func() { _ = recv.Close() }()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse { return *tc.resp })
				go recv.Accept(ctx)
				time.Sleep(20 * time.Millisecond)
			}

			stdout, stderr, code := runBabysitCLI(t, armChildEnv(t, writeArmTestGhShim(t)), "babysit", "42", "--agent", "claude", "--json")

			if code != tc.exit {
				t.Fatalf("exit code = %d, want %d (stdout %q stderr %q)", code, tc.exit, stdout, stderr)
			}
			got := decodeArmJSON(t, stdout)
			if got.Outcome != tc.outcome || got.Where != "forwarded" || got.Generation != tc.generation || got.PR != 42 || got.Repo != "owner/repo" {
				t.Errorf("object = %+v, want a forwarded %s with generation %d", got, tc.outcome, tc.generation)
			}
			if tc.reason != "" && got.Reason != tc.reason {
				t.Errorf("reason = %q, want the daemon's %q verbatim", got.Reason, tc.reason)
			}
			if tc.reason == "" && tc.exit != 0 && got.Reason == "" {
				t.Error("reason is empty, want an explanation")
			}
		})
	}
}

// -- #1711: the launch-target hold through the real binary ------------------

// TestBabysitStatusHostHoldLine covers P12 on the host: a state that records a
// hold prints `hold: <reason> — <detail>` on stderr and adds holdReason and
// holdDetail to the one stdout JSON object; --json gives the same stdout and no
// stderr line, and a state with no hold keeps the pinned stdout byte for byte.
func TestBabysitStatusHostHoldLine(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME
	const detail = `session "work" on /s/a is gone; recreating it resumes the supervisor by itself, or run cenci babysit reset 50 --session <name> --tmux-socket <path>`
	path := hostResetStatePath(t, "50")
	body := `{"schemaVersion":2,"pr":"50","repo":"owner/repo","status":"needs-input","holdReason":"launch target missing","holdDetail":` + strconv.Quote(detail) + `}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{"default", []string{"babysit", "status", "50"}, "hold: launch target missing — " + detail + "\n"},
		{"--json", []string{"babysit", "status", "50", "--json"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), tc.args...)

			if code != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr %q)", code, stderr)
			}
			if strings.Count(stdout, "\n") != 1 {
				t.Fatalf("stdout %q is not exactly one line", stdout)
			}
			var got ipc.BabysitStatus
			if err := json.Unmarshal([]byte(stdout), &got); err != nil {
				t.Fatalf("stdout %q is not one JSON object: %v", stdout, err)
			}
			if got.HoldReason != "launch target missing" || got.HoldDetail != detail || got.Status != "needs-input" || got.PR != 50 {
				t.Errorf("status = %+v, want PR 50 needs-input with the hold reason and detail", got)
			}
			if stderr != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.wantStderr)
			}
		})
	}

	t.Run("no hold keeps the pinned stdout and prints no line", func(t *testing.T) {
		noHold := hostResetStatePath(t, "51")
		if err := os.WriteFile(noHold, []byte(`{"schemaVersion":2,"pr":"51","repo":"owner/repo","status":"needs-input","ciFixAttempts":2,"conflictFixAttempts":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		const want = `{"pr":51,"repo":"owner/repo","status":"needs-input","ciFixAttempts":2,"conflictFixAttempts":1,"fixCap":3,"supervisorLive":false,"activity":"needs-input"}` + "\n"
		for _, args := range [][]string{{"babysit", "status", "51"}, {"babysit", "status", "51", "--json"}} {
			stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), args...)
			if code != 0 || stdout != want || stderr != "" {
				t.Errorf("%v: exit %d stdout %q stderr %q, want 0, %q and nothing", args, code, stdout, stderr, want)
			}
		}
	})
}

// TestBabysitResetFlagsThroughTheRealBinary covers P13 and P29: --tmux-socket
// with a relative path exits 2 and changes nothing; both flags reach the reset,
// which prints the target line, clears the hold on disk and (here the re-arm is
// made to fail, as in TestBabysitResetReArmFailureExitsOne) leaves the new target
// recorded.
func TestBabysitResetFlagsThroughTheRealBinary(t *testing.T) {
	armTestSocketPath(t) // isolates CENCI_SOCKET_DIR and XDG_STATE_HOME

	t.Run("a relative socket exits 2 and changes nothing", func(t *testing.T) {
		path := hostResetStatePath(t, "52")
		body := `{"schemaVersion":2,"pr":"52","repo":"owner/repo","agent":"claude","intervalSeconds":300,"status":"needs-input","launchSession":"work","launchSocket":"/s/a","targetGoneTicks":3,"holdReason":"launch target missing","holdDetail":"gone"}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "52", "--tmux-socket", "tmux-1000/sock")

		if code != 2 {
			t.Errorf("exit code = %d, want 2 (stderr %q)", code, stderr)
		}
		if !strings.Contains(stderr, "--tmux-socket") || !strings.Contains(stderr, "cenci babysit reset") {
			t.Errorf("stderr = %q, want a usage error naming --tmux-socket", stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want nothing", stdout)
		}
		if got, _ := os.ReadFile(path); string(got) != body {
			t.Errorf("state file = %q, want it byte-identical", got)
		}
		for _, leftover := range []string{path + ".lock", strings.TrimSuffix(path, ".json") + ".log"} {
			if _, err := os.Stat(leftover); !os.IsNotExist(err) {
				t.Errorf("%s exists (stat err = %v), want nothing started", leftover, err)
			}
		}
	})

	t.Run("both flags are taken as the new target and clear the hold", func(t *testing.T) {
		path := hostResetStatePath(t, "53")
		body := `{"schemaVersion":2,"pr":"53","repo":"owner/repo","agent":"claude","intervalSeconds":300,"status":"needs-input","launchSession":"work","launchSocket":"/s/a","targetGoneTicks":3,"holdReason":"launch target missing","holdDetail":"gone"}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		// A directory where the supervisor log goes makes the re-arm fail after the
		// reset has been saved, so no real supervisor is spawned.
		if err := os.Mkdir(strings.TrimSuffix(path, ".json")+".log", 0o700); err != nil {
			t.Fatal(err)
		}

		stdout, stderr, code := runBabysitCLI(t, hostChildEnv(t), "babysit", "reset", "53", "--session", "new", "--tmux-socket", "/s/n")

		if code != 1 {
			t.Errorf("exit code = %d, want 1 (the re-arm fails here; stderr %q)", code, stderr)
		}
		if want := `launch target: session "new" on /s/n (from flags)`; !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want it to contain %q", stdout, want)
		}
		saved, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			LaunchSession   string `json:"launchSession"`
			LaunchSocket    string `json:"launchSocket"`
			TargetGoneTicks int    `json:"targetGoneTicks"`
			HoldReason      string `json:"holdReason"`
			HoldDetail      string `json:"holdDetail"`
		}
		if err := json.Unmarshal(saved, &got); err != nil {
			t.Fatalf("state = %s, want valid JSON: %v", saved, err)
		}
		if got.LaunchSession != "new" || got.LaunchSocket != "/s/n" {
			t.Errorf("saved target = %q on %q, want new on /s/n (state %s)", got.LaunchSession, got.LaunchSocket, saved)
		}
		if got.TargetGoneTicks != 0 || got.HoldReason != "" || got.HoldDetail != "" {
			t.Errorf("saved hold = %d %q %q, want it cleared (state %s)", got.TargetGoneTicks, got.HoldReason, got.HoldDetail, saved)
		}
	})
}
