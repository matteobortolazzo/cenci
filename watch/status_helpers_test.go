package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/measurement"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// broadcastModelSwitchSnapshot serves one snapshot whose first window carries
// two model switches and an overflow count, and returns the socket path.
func broadcastModelSwitchSnapshot(t *testing.T) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "ms.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	srv.Broadcast(ipc.StateSnapshot{
		Windows: []ipc.WindowState{
			{
				Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", TaskName: "implement thing", Agent: "claude", Status: "running",
				ModelSwitches: []watch.ModelSwitch{
					{FromModel: "claude-sonnet-5-5", ToModel: "claude-opus-5-5", Source: "auto", Fallback: true},
					{FromModel: "claude-opus-5-5", ToModel: "claude-sonnet-5-5", Source: "sdk", Subagent: true, AgentType: "cenci:reviewer"},
				},
				ModelSwitchesMore: 4,
			},
			{Session: "sess-a", WindowIndex: "1", WindowName: "78-plan", TaskName: "plan thing", Agent: "claude", Status: "idle"},
		},
		Summary: ipc.StatusSummary{Total: 2, Running: 1, Idle: 1},
	})
	time.Sleep(20 * time.Millisecond)
	return socket
}

const (
	nativeSuffixFresh = "source: claude session.measure, measured 3m ago"
	nativeQuotaLabel  = "    plan quota (native, session-scoped): "
	nativeContextLead = "    context: "

	// nativeDispatchText is what the Dispatch section prints for
	// nativeDispatchState, so a golden output never reads the ambient config.
	nativeDispatchText = "Dispatch loop: enabled\n  daemon:   running\n  interval: 5m\n  pass_running: false\n  last_dispatched: 0\n  last_skipped: 0\n"

	// nativeBabysitText is what follows the Dispatch section of a run with an empty
	// state directory (#1713): the recovery line of a daemon whose snapshot reports no
	// recovery scan (#1850), then the babysit section.
	nativeBabysitText = "babysit recovery: unknown (not reported)\nbabysit: none\n"

	nativeHeadroomLine = "budget headroom (configured estimate): claude 73%  codex 15%"
)

func ptrTo[T any](v T) *T { return &v }

// runNativeStatus serves snap on a throwaway broadcast socket and returns the
// stdout of `cenci status` against it. The run is isolated from the developer's
// real config, state and daemon socket (watch/docs/test-isolation.md): its own
// XDG_CONFIG_HOME, XDG_STATE_HOME and CENCI_SOCKET_DIR, and an event socket
// nobody listens on, so "daemon: not running" is deterministic. The directory is
// shallow (os.MkdirTemp) to stay under the unix socket path limit.
func runNativeStatus(t *testing.T, snap ipc.StateSnapshot) string {
	t.Helper()
	base, err := os.MkdirTemp("", "cenci")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	socketDir := filepath.Join(base, "run")
	if err := os.Mkdir(socketDir, 0o700); err != nil {
		t.Fatalf("mkdir socket dir: %v", err)
	}

	socket := filepath.Join(base, "ms.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)

	snap.Dispatch = &watch.DispatchState{Enabled: true, DaemonRunning: true, Interval: "5m"}
	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)

	cmd := exec.Command(binaryPath, "status",
		"-socket", socket,
		"-event-socket", filepath.Join(base, "nope-events.sock"))
	cmd.Env = append(os.Environ(),
		"XDG_CONFIG_HOME="+filepath.Join(base, "config"),
		"XDG_STATE_HOME="+filepath.Join(base, "state"),
		"CENCI_SOCKET_DIR="+socketDir,
		"CENCI_SANDBOX=", // an ambient sandbox flag would print `babysit: host only` (#1713)
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("status: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// nativeBody is the body shape `cenci notify -measurement` sends: the session,
// the sample time, the constant source, plus the fields a test adds.
func nativeBody(measuredAt time.Time, fields map[string]any) map[string]any {
	body := map[string]any{
		"session_id":  "sess-a",
		"measured_at": isoTime(measuredAt),
		"source":      "session.measure",
	}
	for k, v := range fields {
		body[k] = v
	}
	return body
}

// parseNative runs the real validator over body, as the daemon does, and
// returns the stored snapshot a status reader would see.
func parseNative(t *testing.T, now time.Time, body map[string]any) *watch.NativeMeasurement {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	sample, err := measurement.Parse(raw, now)
	if err != nil {
		t.Fatalf("measurement.Parse: %v", err)
	}
	return &sample.Snapshot
}

func nativeWindow(index, task string, m *watch.NativeMeasurement) watch.WindowState {
	return watch.WindowState{
		Session: "sess-a", WindowIndex: index, WindowName: index + "-implement", TaskName: task,
		Agent: "claude", Status: "running", NativeMeasurement: m,
	}
}

func isoTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// assertContiguousLines requires want to appear as consecutive whole lines.
func assertContiguousLines(t *testing.T, output string, want ...string) {
	t.Helper()
	if !strings.Contains("\n"+output, "\n"+strings.Join(want, "\n")+"\n") {
		t.Errorf("expected these consecutive lines:\n%s\ngot:\n%s", strings.Join(want, "\n"), output)
	}
}

// nativeLines returns every native context and quota line in output.
func nativeLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, nativeContextLead) || strings.HasPrefix(line, nativeQuotaLabel) {
			lines = append(lines, line)
		}
	}
	return lines
}

// isolateBabysitState points the babysit state directory at an empty temp
// directory and clears the sandbox flag for every binary the test runs, so a
// widget or status run never reads the developer's real supervisors
// (watch/docs/test-isolation.md).
func isolateBabysitState(t *testing.T) {
	t.Helper()
	// A short directory, not t.TempDir(): the daemon's state-tier socket lives
	// under $XDG_STATE_HOME/cenci/run, and a long per-test path pushes it past
	// the Unix socket limit, which prints a warning into the command output.
	dir, err := os.MkdirTemp("", "bs")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("CENCI_SANDBOX", "")
}
