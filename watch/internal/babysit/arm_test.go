package babysit

// Tickets #1094 and #1390: the in-container client side of the forwards to the
// host daemon -- armOnHost's outcome mapping (ack/nack/no-response -> armed/not
// armed/arm status unknown), Run's CENCI_SANDBOX arm gate, and the Stop/Status
// forwards (stopOnHost, statusOnHost) with their own three outcomes.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// tempArmSocket returns a bind-safe Unix socket path, mirroring internal/ipc's
// own tempSocket helper -- a short os.MkdirTemp-backed dir keeps the path
// under macOS's 104-byte sun_path cap.
func tempArmSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bsarm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir + "/s.sock"
}

// captureStdout redirects os.Stdout into a pipe for the duration of the
// call, returning a function that restores the original os.Stdout and
// returns everything written meanwhile -- mirroring launch_test.go's inline
// os.Stderr-swap pattern in TestArmOutsideTmuxWarnsAndRecordsEmptySession,
// adapted for stdout.
func captureStdout(t *testing.T) func() string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	return func() string {
		os.Stdout = orig
		_ = w.Close()
		buf := make([]byte, 4096)
		n, _ := r.Read(buf)
		_ = r.Close()
		return string(buf[:n])
	}
}

// startSilentArmListener starts a raw (non-ipc.EventReceiver) Unix listener
// that accepts one connection, reads whatever line arrives, and closes
// without ever writing a response -- exactly the pre-#1094 daemon's
// observable behavior for an unrecognized "kind" (drop to Events(), close).
// Used to drive armOnHost's "arm status unknown" outcome (AC4).
func startSilentArmListener(t *testing.T) string {
	t.Helper()
	path := tempArmSocket(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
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
	return path
}

// -- AC1: forwarding writes no local state and never spawns a supervisor ----

// TestRun_ForwardsArmRequestWhenSandboxed drives babysit.Run itself (not
// armOnHost directly) through the CENCI_SANDBOX forward gate: it must send
// exactly one arm request carrying pr/repo/agent/interval/tmux_pane, must
// never invoke startSupervisor, and must leave --state-dir empty (AC1).
func TestRun_ForwardsArmRequestWhenSandboxed(t *testing.T) {
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	setFixtureIdentity(t)
	dir := t.TempDir()

	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var received []ipc.ArmRequest
	recv.SetArmHandler(func(req ipc.ArmRequest) ipc.ArmResponse {
		mu.Lock()
		received = append(received, req)
		mu.Unlock()
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}
	})
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)

	originalArmSocketPath := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalArmSocketPath })

	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	t.Cleanup(func() { execGh = originalExecGh })

	originalStartSupervisor := startSupervisor
	startSupervisor = func(cmd *exec.Cmd) error {
		t.Error("startSupervisor must never be invoked when forwarding to the host")
		return nil
	}
	t.Cleanup(func() { startSupervisor = originalStartSupervisor })

	if err := Run(Options{PR: "42", Agent: "claude", StateDir: dir, Interval: 15 * time.Minute}); err != nil {
		t.Fatalf("Run (forward): %v", err)
	}

	mu.Lock()
	gotReceived := append([]ipc.ArmRequest{}, received...)
	mu.Unlock()
	if len(gotReceived) != 1 {
		t.Fatalf("arm requests received = %d, want exactly 1", len(gotReceived))
	}
	got := gotReceived[0]
	want := ipc.ArmRequest{PR: "42", Repo: "o/r", Agent: "claude", Interval: 15 * time.Minute, TmuxPane: fixturePane, TmuxSocket: fixtureSocket, LaunchID: fixtureLaunchID}
	if got != want {
		t.Errorf("arm request = %+v, want %+v", got, want)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("state dir has %d entries, want 0 -- the forward path must write no container-side state/lock", len(entries))
	}
}

// forwardedArmLine drives babysit.Run through the CENCI_SANDBOX forward gate
// with CENCI_TMUX_SOCKET set to socket (the sandbox launcher exports it from the
// pane's $TMUX; "" is unset) and returns the raw request line a real listener
// received, plus the decoded request from a real ipc.EventReceiver round trip
// of the same Run.
func forwardedArmLine(t *testing.T, socket string) (raw string, decoded ipc.ArmRequest) {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("CENCI_TMUX_SOCKET", socket)

	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", nil
	}
	originalStartSupervisor := startSupervisor
	startSupervisor = func(*exec.Cmd) error {
		t.Error("startSupervisor must never be invoked when forwarding to the host")
		return nil
	}
	originalArmSocketPath := armSocketPath
	t.Cleanup(func() {
		execGh, startSupervisor, armSocketPath = originalExecGh, originalStartSupervisor, originalArmSocketPath
	})

	// Raw line, as written on the wire.
	rawPath := tempArmSocket(t)
	ln, err := net.Listen("unix", rawPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lines := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		lines <- line
		_, _ = conn.Write([]byte(`{"ok":true,"outcome":"confirmed","generation":1}` + "\n"))
	}()
	armSocketPath = func() string { return rawPath }
	done := captureStdout(t)
	err = Run(Options{PR: "42", Agent: "claude", StateDir: t.TempDir(), Interval: 15 * time.Minute})
	_ = done()
	if err != nil {
		t.Fatalf("Run (forward, raw listener): %v", err)
	}
	select {
	case raw = <-lines:
	case <-time.After(5 * time.Second):
		t.Fatal("the raw listener never received the arm request")
	}

	// Decoded request, through the real receiver.
	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = recv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	received := make(chan ipc.ArmRequest, 1)
	recv.SetArmHandler(func(req ipc.ArmRequest) ipc.ArmResponse {
		received <- req
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}
	})
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)
	armSocketPath = func() string { return path }
	done = captureStdout(t)
	err = Run(Options{PR: "42", Agent: "claude", StateDir: t.TempDir(), Interval: 15 * time.Minute})
	_ = done()
	if err != nil {
		t.Fatalf("Run (forward, receiver): %v", err)
	}
	select {
	case decoded = <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("the receiver never delivered the arm request")
	}
	return raw, decoded
}

// #1431: the container's CENCI_TMUX_SOCKET rides the arm request as tmux_socket
// so the host daemon resolves %<pane> on the right server; when it is unset the
// wire line is exactly today's, with no tmux_socket key.
func TestRun_ForwardsCENCITmuxSocketAsTheArmRequestSocket(t *testing.T) {
	raw, req := forwardedArmLine(t, "/tmp/tmux-1000/cenci")
	if req.TmuxSocket != "/tmp/tmux-1000/cenci" || req.TmuxPane != "%7" {
		t.Errorf("arm request = %+v, want TmuxSocket /tmp/tmux-1000/cenci and TmuxPane %%7", req)
	}
	if !strings.Contains(raw, `"tmux_socket":"/tmp/tmux-1000/cenci"`) {
		t.Errorf("wire line %q, want the tmux_socket key", raw)
	}
}

func TestRun_ArmRequestOmitsTheSocketKeyWhenUnset(t *testing.T) {
	raw, req := forwardedArmLine(t, "")
	if req.TmuxSocket != "" || req.TmuxPane != "%7" {
		t.Errorf("arm request = %+v, want an empty TmuxSocket and TmuxPane %%7", req)
	}
	if strings.Contains(raw, "tmux_socket") {
		t.Errorf("wire line %q carries a tmux_socket key, want none when the socket is unset", raw)
	}
	if !strings.Contains(raw, `"tmux_pane":"%7"`) {
		t.Errorf("wire line %q lost the tmux_pane key", raw)
	}
}

// #1135: the container's CENCI_LAUNCH_ID rides the arm request as launch_id, the
// identity the daemon binds the request to. The raw wire line carries the key and
// value, and the real receiver decodes the same value back.
func TestRun_ForwardsCENCILaunchIDAsTheArmRequestLaunchID(t *testing.T) {
	const launchID = "0123456789abcdef0123456789abcdef"
	t.Setenv(sandbox.LaunchIDEnvName, launchID)

	raw, req := forwardedArmLine(t, "")
	if req.LaunchID != launchID {
		t.Errorf("decoded arm request LaunchID = %q, want %q", req.LaunchID, launchID)
	}
	if !strings.Contains(raw, `"launch_id":"`+launchID+`"`) {
		t.Errorf("wire line %q, want the launch_id key carrying %q", raw, launchID)
	}
}

// Outside a launched sandbox there is no ID to send: the key is omitted (the
// daemon refuses such a request), never sent as an empty string.
func TestRun_ArmRequestOmitsTheLaunchIDKeyWhenUnset(t *testing.T) {
	t.Setenv(sandbox.LaunchIDEnvName, "")

	raw, req := forwardedArmLine(t, "")
	if req.LaunchID != "" {
		t.Errorf("decoded arm request LaunchID = %q, want empty", req.LaunchID)
	}
	if strings.Contains(raw, "launch_id") {
		t.Errorf("wire line %q carries a launch_id key, want none when CENCI_LAUNCH_ID is unset", raw)
	}
}

// -- outcome mapping: ack / nack / no-response -------------------------------

// TestArmOnHost_AckPrintsHostSupervisionMessage covers AC3's ack outcome:
// armOnHost returns nil and prints that the supervisor now runs on the host.
func TestArmOnHost_AckPrintsHostSupervisionMessage(t *testing.T) {
	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse {
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}
	})
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)

	originalArmSocketPath := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalArmSocketPath })

	stop := captureStdout(t)
	err = armOnHost(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
	out := stop()

	if err != nil {
		t.Fatalf("armOnHost (ack): %v", err)
	}
	if !strings.Contains(out, "runs on the host") {
		t.Errorf("stdout = %q, want a message that the supervisor runs on the host", out)
	}
}

// TestArmOnHost_NackRelaysReasonVerbatim covers AC3's nack outcome and the
// "relay, never re-derive" rule: the reason is one this client package never
// itself defines, proving armOnHost passes it through unchanged.
func TestArmOnHost_NackRelaysReasonVerbatim(t *testing.T) {
	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const reason = "a reason ticket 2 defines, not this client package"
	recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse {
		return ipc.ArmResponse{OK: false, Reason: reason}
	})
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)

	originalArmSocketPath := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalArmSocketPath })

	err = armOnHost(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
	if err == nil {
		t.Fatal("armOnHost: want a non-nil error on a nack")
	}
	if !strings.Contains(err.Error(), reason) {
		t.Errorf("armOnHost err = %q, want it to contain the daemon's reason %q verbatim", err.Error(), reason)
	}
}

// TestArmOnHost_DialFailureReportsNotArmedDistinctFromUnknown covers
// auto-adopted answer #8: a dial failure (no socket, no daemon) is "not
// armed" with a client-derived reason, textually distinct from the
// "arm status unknown" outcome (nothing was written, so nothing can have
// spawned).
func TestArmOnHost_DialFailureReportsNotArmedDistinctFromUnknown(t *testing.T) {
	path := tempArmSocket(t) // nothing listens on this path

	originalArmSocketPath := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalArmSocketPath })

	err := armOnHost(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
	if err == nil {
		t.Fatal("armOnHost: want a non-nil error when nothing is listening")
	}
	if strings.Contains(err.Error(), "arm status unknown") {
		t.Errorf("armOnHost err = %q, want a dial failure reported as a distinct outcome from arm status unknown", err.Error())
	}
}

// TestArmOnHost_NoResponseReportsArmStatusUnknownWithStatusCommand covers
// AC4: a daemon that reads the request and closes without responding
// (wire-compatible with a pre-#1094 daemon dropping the line to Events())
// must report the third outcome, "arm status unknown", and name the status
// command that reads the record (#1786: the old "verify or re-arm" retry
// instruction is gone, because re-arming an arm of unknown status is not the
// way to find out).
func TestArmOnHost_NoResponseReportsArmStatusUnknownWithStatusCommand(t *testing.T) {
	path := startSilentArmListener(t)

	originalArmSocketPath := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalArmSocketPath })

	stop := captureStdout(t)
	err := armOnHost(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
	out := stop()
	combined := out
	if err != nil {
		combined += err.Error()
	}

	if err == nil {
		t.Fatal("armOnHost: want a non-nil error when the daemon closes without responding")
	}
	if !strings.Contains(combined, "arm status unknown") {
		t.Errorf("armOnHost output = %q, want the \"arm status unknown\" outcome", combined)
	}
	if !strings.Contains(combined, "cenci babysit status 42") {
		t.Errorf("armOnHost output = %q, want the status command", combined)
	}
	if strings.Contains(combined, "verify or re-arm") || strings.Contains(combined, "cenci babysit 42 --agent") {
		t.Errorf("armOnHost output = %q, want no retry instruction", combined)
	}
}

// forwardCase is one transport result and the outcome forwardArm must map it to.
type forwardCase struct {
	name       string
	resp       ipc.ArmResponse
	err        error
	outcome    string
	generation int64
	reason     string // "" means any non-empty reason
	errHas     string // a literal the returned error must contain, "" when nil
}

func forwardCases() []forwardCase {
	const daemonReason = "a reason the daemon defines"
	return []forwardCase{
		{name: "dial failure", err: fmt.Errorf("%w: dial", ipc.ErrArmUndelivered), outcome: OutcomeRefused, errHas: "not armed: "},
		{name: "silence", err: fmt.Errorf("%w: read response: EOF", ipc.ErrArmNoResponse), outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "write failure", err: fmt.Errorf("%w: write request: broken pipe", ipc.ErrArmNoResponse), outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "garbage", err: fmt.Errorf("%w: unmarshal response: invalid character", ipc.ErrArmNoResponse), outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "an error with no known class", err: errors.New("something else"), outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "nack with a reason and no outcome", resp: ipc.ArmResponse{Reason: daemonReason}, outcome: OutcomeRefused, reason: daemonReason, errHas: "not armed: " + daemonReason},
		{name: "nack with outcome refused", resp: ipc.ArmResponse{Outcome: ipc.ArmOutcomeRefused, Generation: 6, Reason: daemonReason}, outcome: OutcomeRefused, generation: 6, reason: daemonReason, errHas: "not armed: " + daemonReason},
		{name: "pending", resp: ipc.ArmResponse{Outcome: ipc.ArmOutcomePending, Generation: 3, Reason: daemonReason}, outcome: OutcomePending, generation: 3, reason: daemonReason, errHas: "arm status unknown: " + daemonReason},
		{name: "bare ack from an old daemon", resp: ipc.ArmResponse{OK: true}, outcome: OutcomePending, errHas: "arm status unknown: "},
		{name: "confirmed", resp: ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 4}, outcome: OutcomeConfirmed, generation: 4},
		{name: "duplicate", resp: ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeDuplicate, Generation: 2}, outcome: OutcomeDuplicate, generation: 2, errHas: "supervisor already running for PR #42"},
		{name: "ok with outcome refused", resp: ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeRefused, Reason: daemonReason}, outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "ok with outcome pending", resp: ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomePending, Generation: 3}, outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "nack with outcome confirmed", resp: ipc.ArmResponse{Outcome: ipc.ArmOutcomeConfirmed, Generation: 4}, outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "nack with outcome duplicate", resp: ipc.ArmResponse{Outcome: ipc.ArmOutcomeDuplicate, Generation: 2}, outcome: OutcomeUnknown, errHas: "arm status unknown: "},
		{name: "an outcome nobody defined", resp: ipc.ArmResponse{OK: true, Outcome: "armed", Generation: 1}, outcome: OutcomeUnknown, errHas: "arm status unknown: "},
	}
}

// P10: every transport result maps to one structured outcome with where=forwarded,
// and only a confirmed one prints the watched line. No retry instruction is left.
func TestForwardArm_MapsEveryTransportResultToOutcome(t *testing.T) {
	for _, tc := range forwardCases() {
		t.Run(tc.name, func(t *testing.T) {
			original := sendArmRequest
			sendArmRequest = func(string, ipc.ArmRequest) (ipc.ArmResponse, error) { return tc.resp, tc.err }
			t.Cleanup(func() { sendArmRequest = original })

			o := Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}
			stop := captureStdout(t)
			res, err := forwardArm(o, "o/r")
			if tc.outcome == OutcomeConfirmed || tc.outcome == OutcomeDuplicate {
				// announce is what Run does after a nil error.
				if err == nil {
					announce(res)
				}
			}
			out := stop()

			if res.Outcome != tc.outcome || res.Where != WhereForwarded || res.Generation != tc.generation || res.PR != 42 || res.Repo != "o/r" {
				t.Errorf("result = %+v, want a forwarded %s of o/r#42 with generation %d", res, tc.outcome, tc.generation)
			}
			if tc.reason != "" && res.Reason != tc.reason {
				t.Errorf("reason = %q, want %q verbatim", res.Reason, tc.reason)
			}
			if tc.outcome != OutcomeConfirmed && tc.outcome != OutcomeDuplicate && res.Reason == "" {
				t.Error("reason is empty, want an explanation for an outcome that is not a success")
			}
			if tc.outcome == OutcomeConfirmed && res.Reason != "" {
				t.Errorf("reason = %q, want none for confirmed", res.Reason)
			}
			switch {
			case tc.errHas == "" && err != nil:
				t.Errorf("err = %v, want nil", err)
			case tc.errHas != "" && (err == nil || !strings.Contains(err.Error(), tc.errHas)):
				t.Errorf("err = %v, want it to contain %q", err, tc.errHas)
			}
			wantLine := tc.outcome == OutcomeConfirmed
			if got := strings.Contains(out, "the supervisor now runs on the host"); got != wantLine {
				t.Errorf("stdout %q: watched line printed = %v, want %v", out, got, wantLine)
			}
			if err != nil && strings.Contains(err.Error(), "verify or re-arm") {
				t.Errorf("err = %q, want no retry instruction", err)
			}
		})
	}
}

// The human error of a forwarded duplicate keeps the `supervisor already running
// for PR #` literal, and a pending or unknown one tells the reader how to find
// out: the status command.
func TestForwardArm_HumanTextKeepsTheContractLiterals(t *testing.T) {
	for _, tc := range forwardCases() {
		if tc.outcome == OutcomeConfirmed {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			original := sendArmRequest
			sendArmRequest = func(string, ipc.ArmRequest) (ipc.ArmResponse, error) { return tc.resp, tc.err }
			t.Cleanup(func() { sendArmRequest = original })

			_, err := forwardArm(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
			if err == nil {
				t.Fatal("err = nil, want the human error")
			}
			if (tc.outcome == OutcomePending || tc.outcome == OutcomeUnknown) && !strings.Contains(err.Error(), "cenci babysit status 42") {
				t.Errorf("err = %q, want it to name `cenci babysit status 42`", err)
			}
			if tc.outcome == OutcomeRefused && !strings.HasPrefix(err.Error(), "not armed: ") {
				t.Errorf("err = %q, want the `not armed: ` prefix", err)
			}
		})
	}
}

// P26: a daemon that reads the request and closes before replying is unknown, not
// refused and not pending, with no generation to report.
func TestForwardArm_DaemonClosesAfterReadingIsUnknown(t *testing.T) {
	path := startSilentArmListener(t)
	original := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = original })

	res, err := forwardArm(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")

	if err == nil || !strings.Contains(err.Error(), "arm status unknown") {
		t.Fatalf("err = %v, want arm status unknown", err)
	}
	if res.Outcome != OutcomeUnknown || res.Where != WhereForwarded || res.Generation != 0 || res.Reason == "" {
		t.Errorf("result = %+v, want a forwarded unknown with generation 0 and a reason", res)
	}
}

// An old daemon's bare ack is never read as success: it is pending, so a sandbox
// that talks to a daemon that predates the outcome never prints the watched line.
func TestRun_BareAckFromAnOldDaemonIsPendingNotWatched(t *testing.T) {
	t.Setenv("CENCI_SANDBOX", "1")
	t.Setenv("CENCI_BABYSIT_SUPERVISOR", "")
	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = recv.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.SetArmHandler(func(ipc.ArmRequest) ipc.ArmResponse { return ipc.ArmResponse{OK: true} })
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)

	originalSocket, originalGh := armSocketPath, execGh
	armSocketPath = func() string { return path }
	execGh = func(args ...string) (string, string, error) { return "o/r\n", "", nil }
	t.Cleanup(func() { armSocketPath, execGh = originalSocket, originalGh })

	stop := captureStdout(t)
	runErr := Run(Options{PR: "42", Agent: "claude", StateDir: t.TempDir(), Interval: 15 * time.Minute})
	out := stop()

	if runErr == nil || !strings.Contains(runErr.Error(), "arm status unknown") {
		t.Fatalf("Run err = %v, want arm status unknown", runErr)
	}
	if strings.Contains(out, "runs on the host") {
		t.Errorf("stdout = %q, want no watched line for a bare ack", out)
	}
}

// -- #1390: Stop and Status forwarded from the sandbox -----------------------

// The launch identity the control fixtures export (#1835). Every test that
// forwards sets the three variables explicitly, so a cenci-launched agent
// session's ambient TMUX_PANE, CENCI_TMUX_SOCKET and CENCI_LAUNCH_ID never reach
// a request.
const (
	fixturePane     = "%7"
	fixtureSocket   = "/tmp/tmux-1000/cenci"
	fixtureLaunchID = "0123456789abcdef0123456789abcdef"
)

// setFixtureIdentity exports the fixture's identity triple.
func setFixtureIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("TMUX_PANE", fixturePane)
	t.Setenv("CENCI_TMUX_SOCKET", fixtureSocket)
	t.Setenv(sandbox.LaunchIDEnvName, fixtureLaunchID)
}

// sandboxControlFixture puts the process in forwarding mode: CENCI_SANDBOX=1,
// the identity triple exported, the gh repo lookup answered with "o/r", and
// armSocketPath pointed at path.
func sandboxControlFixture(t *testing.T, path string) {
	t.Helper()
	t.Setenv("CENCI_SANDBOX", "1")
	setFixtureIdentity(t)
	originalSocket := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalSocket })
	originalExecGh := execGh
	execGh = func(args ...string) (string, string, error) {
		if len(args) > 0 && args[0] == "repo" {
			return "o/r\n", "", nil
		}
		return "", "", fmt.Errorf("unexpected gh call: %v", args)
	}
	t.Cleanup(func() { execGh = originalExecGh })
}

// startControlReceiver runs an ipc receiver with the given handlers (either
// may be nil) and returns its socket path.
func startControlReceiver(t *testing.T, stop func(ipc.BabysitStopRequest) ipc.BabysitStopResponse, status func(ipc.BabysitStatusRequest) ipc.BabysitStatusResponse) string {
	t.Helper()
	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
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
	time.Sleep(10 * time.Millisecond)
	return path
}

func stopWith(resp ipc.BabysitStopResponse, got *ipc.BabysitStopRequest) func(ipc.BabysitStopRequest) ipc.BabysitStopResponse {
	return func(req ipc.BabysitStopRequest) ipc.BabysitStopResponse {
		if got != nil {
			*got = req
		}
		return resp
	}
}

func statusWith(resp ipc.BabysitStatusResponse) func(ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
	return func(ipc.BabysitStatusRequest) ipc.BabysitStatusResponse { return resp }
}

// TestStop_SandboxAckPrintsHostMessageAndWritesNoLocalState covers P1: the
// forwarded stop sends the repo and canonical PR, prints the host-stop line,
// and (state dir accepted and ignored) touches no container-side state.
func TestStop_SandboxAckPrintsHostMessageAndWritesNoLocalState(t *testing.T) {
	var got ipc.BabysitStopRequest
	path := startControlReceiver(t, stopWith(ipc.BabysitStopResponse{OK: true}, &got), nil)
	sandboxControlFixture(t, path)
	dir := t.TempDir()

	done := captureStdout(t)
	err := Stop("#42", dir)
	out := done()

	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if out != "Stopped babysitting PR #42 on the host.\n" {
		t.Errorf("stdout = %q, want %q", out, "Stopped babysitting PR #42 on the host.\n")
	}
	want := ipc.BabysitStopRequest{PR: "42", Repo: "o/r", TmuxPane: fixturePane, TmuxSocket: fixtureSocket, LaunchID: fixtureLaunchID}
	if got != want {
		t.Errorf("stop request = %+v, want PR, Repo and the identity triple: %+v", got, want)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("state dir has %d entries, want 0", len(entries))
	}
}

// TestStop_SandboxNackRelaysReasonWithHostCommand covers P2/P20: the daemon's
// reason is relayed verbatim after "not stopped: ", the host command is
// printed, and the success line is not.
func TestStop_SandboxNackRelaysReasonWithHostCommand(t *testing.T) {
	const reason = "no supervisor found for PR #42"
	path := startControlReceiver(t, stopWith(ipc.BabysitStopResponse{OK: false, Reason: reason}, nil), nil)
	sandboxControlFixture(t, path)

	done := captureStdout(t)
	err := Stop("42", "")
	out := done()

	if err == nil {
		t.Fatal("Stop: want an error on a nack")
	}
	if !strings.Contains(err.Error(), "not stopped: "+reason) {
		t.Errorf("err = %q, want it to contain %q", err.Error(), "not stopped: "+reason)
	}
	if !strings.Contains(err.Error(), "cenci babysit stop 42") {
		t.Errorf("err = %q, want the host command", err.Error())
	}
	if strings.Contains(out+err.Error(), "Stopped babysitting") {
		t.Errorf("output %q / err %q must not claim the supervisor was stopped", out, err.Error())
	}
}

// TestStop_SandboxNoReplyReportsStopStatusUnknown covers P2/P25 for a daemon
// that reads the line and closes without replying (a pre-#1390 daemon
// routes the unknown kind to its hook-event path and drops the connection).
func TestStop_SandboxNoReplyReportsStopStatusUnknown(t *testing.T) {
	sandboxControlFixture(t, startSilentArmListener(t))

	done := captureStdout(t)
	err := Stop("42", "")
	out := done()

	if err == nil {
		t.Fatal("Stop: want an error when the daemon never replies")
	}
	if !strings.Contains(err.Error(), "stop status unknown") {
		t.Errorf("err = %q, want %q", err.Error(), "stop status unknown")
	}
	if !strings.Contains(err.Error(), "cenci babysit stop 42") {
		t.Errorf("err = %q, want the host command", err.Error())
	}
	if strings.Contains(err.Error(), "not stopped") {
		t.Errorf("err = %q: an unknown outcome must not read as a definite not-stopped", err.Error())
	}
	if strings.Contains(out, "Stopped babysitting") {
		t.Errorf("stdout = %q, must not claim the supervisor was stopped", out)
	}
}

// startHeldOpenListener starts a raw Unix listener that reads the request line
// and then holds the connection open without ever replying, so the client can
// only give up at its response deadline.
func startHeldOpenListener(t *testing.T) string {
	t.Helper()
	path := tempArmSocket(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 4096)
		_, _ = conn.Read(buf)
		<-release
	}()
	return path
}

// TestStop_SandboxHeldOpenConnectionReportsStopStatusUnknownAtTheDeadline is
// the P25 deadline half at the client level: a daemon that reads the request
// but neither replies nor closes yields "stop status unknown" plus the host
// command once the (shortened) response deadline passes.
func TestStop_SandboxHeldOpenConnectionReportsStopStatusUnknownAtTheDeadline(t *testing.T) {
	t.Cleanup(ipc.SetControlResponseDeadlineForTest(150 * time.Millisecond))
	sandboxControlFixture(t, startHeldOpenListener(t))

	done := captureStdout(t)
	start := time.Now()
	err := Stop("42", "")
	elapsed := time.Since(start)
	out := done()

	if err == nil {
		t.Fatal("Stop: want an error when the daemon never replies")
	}
	if !strings.Contains(err.Error(), "stop status unknown") {
		t.Errorf("err = %q, want %q", err.Error(), "stop status unknown")
	}
	if !strings.Contains(err.Error(), "cenci babysit stop 42") {
		t.Errorf("err = %q, want the host command", err.Error())
	}
	if strings.Contains(out+err.Error(), "Stopped babysitting") {
		t.Errorf("stdout %q / err %q must not claim the supervisor was stopped", out, err.Error())
	}
	if elapsed > 2*time.Second {
		t.Errorf("Stop took %v, want the shortened deadline to bound the wait", elapsed)
	}
}

// TestStop_SandboxDialFailureReportsNotStopped mirrors armOnHost's
// "not armed" branch: nothing was written, so the stop definitely did not
// happen.
func TestStop_SandboxDialFailureReportsNotStopped(t *testing.T) {
	sandboxControlFixture(t, tempArmSocket(t)) // nothing listens

	err := Stop("42", "")
	if err == nil {
		t.Fatal("Stop: want an error when no daemon is reachable")
	}
	if !strings.Contains(err.Error(), "not stopped: no cenci daemon reachable on the host event socket") {
		t.Errorf("err = %q", err.Error())
	}
	if !strings.Contains(err.Error(), "cenci babysit stop 42") {
		t.Errorf("err = %q, want the host command", err.Error())
	}
	if strings.Contains(err.Error(), "stop status unknown") {
		t.Errorf("err = %q: a dial failure is distinct from an unknown outcome", err.Error())
	}
}

// TestStatus_SandboxAckPrintsExactlyOneJSONLine covers P4's sandbox half.
func TestStatus_SandboxAckPrintsExactlyOneJSONLine(t *testing.T) {
	want := ipc.BabysitStatus{PR: 42, Repo: "o/r", Status: "needs-input", CIFixAttempts: 3, ConflictFixAttempts: 0, FixCap: 3, SupervisorLive: false, Activity: "needs-input"}
	path := startControlReceiver(t, nil, statusWith(ipc.BabysitStatusResponse{OK: true, Status: &want}))
	sandboxControlFixture(t, path)

	done := captureStdout(t)
	err := Status("42", "")
	out := done()

	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout = %q, want exactly one newline-terminated line", out)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout %q is not one JSON object: %v", out, err)
	}
	for _, key := range []string{"pr", "repo", "status", "ciFixAttempts", "conflictFixAttempts", "fixCap", "supervisorLive", "activity"} {
		if _, ok := got[key]; !ok {
			t.Errorf("status JSON %q lacks key %q", out, key)
		}
	}
	if len(got) != 8 {
		t.Errorf("status JSON has %d keys, want exactly 8: %q", len(got), out)
	}
	if got["activity"] != "needs-input" {
		t.Errorf("activity = %#v, want the daemon's needs-input", got["activity"])
	}
	if got["pr"] != float64(42) {
		t.Errorf("pr = %#v, want the integer 42", got["pr"])
	}
	if got["supervisorLive"] != false || got["status"] != "needs-input" || got["ciFixAttempts"] != float64(3) {
		t.Errorf("status JSON = %q, want the daemon's values", out)
	}
}

// TestStatus_SandboxStateDirIsAcceptedAndIgnored covers the forwarded half of
// the ignored --state-dir: the ack JSON is printed, the supplied directory is
// left empty, and the request carries only the validated PR and repo.
func TestStatus_SandboxStateDirIsAcceptedAndIgnored(t *testing.T) {
	want := ipc.BabysitStatus{PR: 42, Repo: "o/r", Status: "watching", FixCap: 3}
	var got ipc.BabysitStatusRequest
	path := startControlReceiver(t, nil, func(req ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
		got = req
		return ipc.BabysitStatusResponse{OK: true, Status: &want}
	})
	sandboxControlFixture(t, path)
	dir := t.TempDir()

	done := captureStdout(t)
	err := Status("#42", dir)
	out := done()

	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	var decoded ipc.BabysitStatus
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("stdout %q is not the status JSON: %v", out, err)
	}
	if decoded != want {
		t.Errorf("status = %+v, want %+v", decoded, want)
	}
	if want := (ipc.BabysitStatusRequest{PR: "42", Repo: "o/r", TmuxPane: fixturePane, TmuxSocket: fixtureSocket, LaunchID: fixtureLaunchID}); got != want {
		t.Errorf("status request = %+v, want only PR, Repo and the identity triple: %+v", got, want)
	}
	if strings.Contains(fmt.Sprintf("%+v", got), dir) {
		t.Errorf("status request %+v leaked the local state dir %q", got, dir)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("state dir has %d entries, want 0", len(entries))
	}
}

// TestStop_StopStatusAndArmSendTheSameLaunchIdentity pins that a forwarded stop
// and status carry exactly the identity triple forwardArm sends for the same
// environment (#1835): one reader of TMUX_PANE, CENCI_TMUX_SOCKET and
// CENCI_LAUNCH_ID, so the three kinds can never bind to different launches. The
// values differ from the fixture's so a client that hard-coded them would fail.
func TestStop_StopStatusAndArmSendTheSameLaunchIdentity(t *testing.T) {
	const (
		pane     = "%12"
		socket   = "/tmp/tmux-1000/other"
		launchID = "fedcba9876543210fedcba9876543210"
	)
	t.Setenv("TMUX_PANE", pane)
	t.Setenv("CENCI_TMUX_SOCKET", socket)
	t.Setenv(sandbox.LaunchIDEnvName, launchID)

	path := tempArmSocket(t)
	recv, err := ipc.NewEventReceiver(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = recv.Close() })
	var arm ipc.ArmRequest
	var stop ipc.BabysitStopRequest
	var status ipc.BabysitStatusRequest
	recv.SetArmHandler(func(req ipc.ArmRequest) ipc.ArmResponse {
		arm = req
		return ipc.ArmResponse{OK: true, Outcome: ipc.ArmOutcomeConfirmed, Generation: 1}
	})
	recv.SetBabysitStopHandler(stopWith(ipc.BabysitStopResponse{OK: true}, &stop))
	recv.SetBabysitStatusHandler(func(req ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
		status = req
		return ipc.BabysitStatusResponse{OK: true, Status: &ipc.BabysitStatus{PR: 42, Repo: "o/r"}}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go recv.Accept(ctx)
	time.Sleep(10 * time.Millisecond)
	originalSocket := armSocketPath
	armSocketPath = func() string { return path }
	t.Cleanup(func() { armSocketPath = originalSocket })

	done := captureStdout(t)
	_, armErr := forwardArm(Options{PR: "42", Agent: "claude", Interval: 15 * time.Minute}, "o/r")
	stopErr := stopOnHost("o/r", "42")
	statusErr := statusOnHost("o/r", "42", true)
	_ = done()
	for name, err := range map[string]error{"forwardArm": armErr, "stopOnHost": stopErr, "statusOnHost": statusErr} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	wantArm := [3]string{arm.TmuxPane, arm.TmuxSocket, arm.LaunchID}
	if wantArm != [3]string{pane, socket, launchID} {
		t.Fatalf("forwardArm identity = %v, want the exported triple (%q, %q, %q)", wantArm, pane, socket, launchID)
	}
	if got := [3]string{stop.TmuxPane, stop.TmuxSocket, stop.LaunchID}; got != wantArm {
		t.Errorf("stop identity = %v, want forwardArm's %v", got, wantArm)
	}
	if got := [3]string{status.TmuxPane, status.TmuxSocket, status.LaunchID}; got != wantArm {
		t.Errorf("status identity = %v, want forwardArm's %v", got, wantArm)
	}
}

// TestStatus_SandboxFailuresPrintTheHostCommand covers P5's sandbox half for
// a nack, a missing reply, and an unreachable daemon.
func TestStatus_SandboxFailuresPrintTheHostCommand(t *testing.T) {
	const reason = "no supervisor found for PR #42"
	for _, tc := range []struct {
		name string
		path func(t *testing.T) string
		want string
	}{
		{"nack", func(t *testing.T) string {
			return startControlReceiver(t, nil, statusWith(ipc.BabysitStatusResponse{OK: false, Reason: reason}))
		}, "status unavailable: " + reason},
		{"no reply", startSilentArmListener, "status unavailable: no response from the host daemon"},
		{"dial failure", tempArmSocket, "status unavailable: no cenci daemon reachable on the host event socket"},
		{"ack without a status object", func(t *testing.T) string {
			return startControlReceiver(t, nil, statusWith(ipc.BabysitStatusResponse{OK: true}))
		}, "status unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandboxControlFixture(t, tc.path(t))

			done := captureStdout(t)
			err := Status("42", "")
			out := done()

			if err == nil {
				t.Fatal("Status: want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want it to contain %q", err.Error(), tc.want)
			}
			if !strings.Contains(err.Error(), "cenci babysit status 42") {
				t.Errorf("err = %q, want the host command", err.Error())
			}
			if out != "" {
				t.Errorf("stdout = %q, want nothing on a failure", out)
			}
		})
	}
}

// #1711 P12: a status relayed from the host daemon into a sandbox carries the
// hold reason but never the detail (it names host paths), so the stderr line is
// the bare `hold: <reason>`; --json keeps stdout identical and prints no line.
func TestStatus_SandboxRelayedHoldPrintsTheReasonWithoutADetail(t *testing.T) {
	relayed := ipc.BabysitStatus{PR: 42, Repo: "o/r", Status: "needs-input", FixCap: 3, Activity: "needs-input", HoldReason: "launch target missing"}
	for _, tc := range []struct {
		name       string
		jsonOnly   bool
		wantStderr string
	}{
		{"default", false, "hold: launch target missing\n"},
		{"--json", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := startControlReceiver(t, nil, statusWith(ipc.BabysitStatusResponse{OK: true, Status: &relayed}))
			sandboxControlFixture(t, path)

			doneOut, doneErr := captureStdout(t), captureStderr(t)
			err := StatusWith("42", "", tc.jsonOnly)
			errOut, out := doneErr(), doneOut()

			if err != nil {
				t.Fatalf("StatusWith: %v", err)
			}
			const wantOut = `{"pr":42,"repo":"o/r","status":"needs-input","ciFixAttempts":0,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":false,"activity":"needs-input","holdReason":"launch target missing"}` + "\n"
			if out != wantOut {
				t.Errorf("stdout = %q, want %q", out, wantOut)
			}
			if strings.Contains(out, "holdDetail") {
				t.Errorf("stdout %q carries a holdDetail", out)
			}
			if errOut != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", errOut, tc.wantStderr)
			}
		})
	}
}

// #1711 P12 on the host: the state's hold prints as `hold: <reason> — <detail>` on
// stderr, stdout stays one JSON object carrying holdReason and holdDetail, and
// --json (StatusWith's jsonOnly) leaves stdout identical with no stderr line.
func TestStatus_HostPrintsTheHoldLineOnStderrAndTheFieldsOnStdout(t *testing.T) {
	const detail = `session "work" on /s/a is gone; recreating it resumes the supervisor by itself, or run cenci babysit reset 42 --session <name> --tmux-socket <path>`
	for _, tc := range []struct {
		name       string
		jsonOnly   bool
		wantStderr string
	}{
		{"default", false, "hold: launch target missing — " + detail + "\n"},
		{"--json", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, path := hostStopFixture(t, "o/r", "42")
			stubProcessOwned(t, false)
			writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "needs-input", HoldReason: reasonLaunchTargetMissing, HoldDetail: detail})

			doneOut, doneErr := captureStdout(t), captureStderr(t)
			err := StatusWith("42", dir, tc.jsonOnly)
			errOut, out := doneErr(), doneOut()

			if err != nil {
				t.Fatalf("StatusWith: %v", err)
			}
			var got ipc.BabysitStatus
			if err := json.Unmarshal([]byte(out), &got); err != nil || strings.Count(out, "\n") != 1 {
				t.Fatalf("stdout %q is not exactly one JSON line: %v", out, err)
			}
			if got.HoldReason != "launch target missing" || got.HoldDetail != detail {
				t.Errorf("stdout hold = %q / %q, want the state's reason and detail", got.HoldReason, got.HoldDetail)
			}
			if errOut != tc.wantStderr {
				t.Errorf("stderr = %q, want %q", errOut, tc.wantStderr)
			}
		})
	}
}

// TestStatus_HostReadsTheStateFile covers P4's host half and P5's no-state
// case: JSON from the state file, and "no supervisor found" when absent.
func TestStatus_HostReadsTheStateFile(t *testing.T) {
	t.Run("prints one JSON line", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		stubProcessOwned(t, true)
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", Status: "needs-input", FixAttempts: 3})

		done := captureStdout(t)
		err := Status("42", dir)
		out := done()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		const want = `{"pr":42,"repo":"o/r","status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":false,"activity":"needs-input"}` + "\n"
		if out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
		if strings.Contains(out, dir) {
			t.Errorf("stdout %q leaks the state directory", out)
		}
	})

	// #1456 AC 9: a CI-paused supervisor keeps its live pid, so it reports
	// supervisorLive true; an old PID-0 needs-input state (written before the
	// pause kept the process) stays false until it is armed again.
	t.Run("a live CI-paused supervisor reports supervisorLive true", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		stubProcessOwned(t, true)
		writeStateFile(t, path, State{PR: "42", Repo: "o/r", PID: 4242, Status: "needs-input", FixAttempts: 3, CIRepairPaused: true, CICapNotified: true})

		done := captureStdout(t)
		err := Status("42", dir)
		out := done()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		const want = `{"pr":42,"repo":"o/r","status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":true,"activity":"needs-input"}` + "\n"
		if out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
	})

	t.Run("an old PID-0 needs-input state reports supervisorLive false", func(t *testing.T) {
		dir, path := hostStopFixture(t, "o/r", "42")
		stubProcessOwned(t, true)
		writeLegacyCIPausedState(t, path)

		done := captureStdout(t)
		err := Status("42", dir)
		out := done()
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		const want = `{"pr":42,"repo":"o/r","status":"needs-input","ciFixAttempts":3,"conflictFixAttempts":0,"fixCap":3,"supervisorLive":false,"activity":"needs-input"}` + "\n"
		if out != want {
			t.Errorf("stdout = %q, want %q", out, want)
		}
	})

	t.Run("no state is no supervisor found", func(t *testing.T) {
		dir, _ := hostStopFixture(t, "o/r", "42")
		err := Status("42", dir)
		if err == nil || err.Error() != "no supervisor found for PR #42" {
			t.Fatalf("Status err = %v, want exactly %q", err, "no supervisor found for PR #42")
		}
	})
}
