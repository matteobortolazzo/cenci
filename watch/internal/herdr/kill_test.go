package herdr

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// The timed-out kill case: the caller's deadline, the least the call may take (a
// fake that fails instantly must not pass) and the most (the fake sleeps for
// killFakeSleepSecs, so a call that ignored the deadline would overshoot).
const (
	killDeadline      = 100 * time.Millisecond
	killTimeoutFloor  = 80 * time.Millisecond
	killTimeoutBound  = 2 * time.Second
	killFakeSleepSecs = "5"
)

// socketBody is a fake Core body that records the HC_SOCKET it ran with in file,
// quoted whole so a temp directory with spaces is safe.
func socketBody(file string) string {
	return `printf '%s' "$HC_SOCKET" > ` + exectest.ShellQuote(file)
}

func TestKill_RunsKillOnTheAddressAgainstThatCoresSocket(t *testing.T) {
	socketFile := filepath.Join(t.TempDir(), "socket")
	argvLog := fakeCore(t, socketBody(socketFile))

	if err := Kill(context.Background(), testCoreSocket, "t7"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if got, want := readLines(t, argvLog), []string{"kill", "t7"}; !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	if got := readLines(t, socketFile); got[0] != testCoreSocket {
		t.Fatalf("HC_SOCKET = %q, want %q", got[0], testCoreSocket)
	}
}

func TestKill_RefusesInvalidInputBeforeRunningAnything(t *testing.T) {
	cases := []struct{ name, socket, address string }{
		{"address is a name", testCoreSocket, "12-refine"},
		{"scoped name", testCoreSocket, "12-refine-0123abcd"},
		{"remote address", testCoreSocket, "box/t3"},
		{"oversize address", testCoreSocket, "t12345678901234"},
		{"empty address", testCoreSocket, ""},
		{"address read as a flag", testCoreSocket, "--help"},
		{"relative socket", "core.sock", "t7"},
		{"empty socket", "", "t7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, `exit 0`)
			if err := Kill(context.Background(), tc.socket, tc.address); err == nil {
				t.Fatal("Kill = nil, want an error")
			}
			if _, err := os.Stat(argvLog); err == nil {
				t.Fatal("herdr-core ran for an invalid input")
			}
		})
	}
}

func TestKill_AnyNonZeroExitIsAnError(t *testing.T) {
	cases := []struct {
		name, body string
	}{
		{"core refuses", `exit 5`},
		{"terminal not found", `exit 3`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, tc.body)
			if err := Kill(context.Background(), testCoreSocket, "t7"); err == nil {
				t.Fatal("Kill = nil, want an error")
			}
			if _, err := os.Stat(argvLog); err != nil {
				t.Fatalf("the fake herdr-core never ran: %v", err)
			}
		})
	}
}

func TestKill_MissingBinaryIsAnError(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := Kill(context.Background(), testCoreSocket, "t7"); err == nil {
		t.Fatal("Kill = nil, want an error")
	}
}

func TestKill_TimedOutKillReturnsATimeoutErrorWithinTheBound(t *testing.T) {
	// exec replaces the shell, so the kill on timeout leaves no grandchild behind.
	fakeCore(t, "exec sleep "+killFakeSleepSecs)
	ctx, cancel := context.WithTimeout(context.Background(), killDeadline)
	defer cancel()

	start := time.Now()
	err := Kill(ctx, testCoreSocket, "t7")
	elapsed := time.Since(start)

	if err == nil || !strings.Contains(err.Error(), "timed out after") {
		t.Fatalf("Kill = %v, want the timeout error", err)
	}
	if elapsed < killTimeoutFloor || elapsed > killTimeoutBound {
		t.Fatalf("Kill took %s, want it to run until the caller's deadline (%s): between %s and %s", elapsed, killDeadline, killTimeoutFloor, killTimeoutBound)
	}
}

// terminalReply is a complete, live `get --json` reply for address.
func terminalReply(address string) string {
	return `printf '%s' '{"address":"` + address + `","name":"7-refine","pid":4242,"created_ms":1700000000000,"state":"live"}'`
}

func TestInspectAt_RunsGetOnTheAddressAgainstThatCoresSocket(t *testing.T) {
	socketFile := filepath.Join(t.TempDir(), "socket")
	argvLog := fakeCore(t, socketBody(socketFile)+"\n"+terminalReply("t7"))

	term, res := InspectAt(context.Background(), testCoreSocket, "t7")
	if res != Present {
		t.Fatalf("InspectAt result = %v, want Present", res)
	}
	want := Terminal{Address: "t7", Name: "7-refine", Pid: 4242, CreatedMs: 1700000000000, State: "live"}
	if term != want {
		t.Fatalf("terminal = %+v, want %+v", term, want)
	}
	if got, wantArgv := readLines(t, argvLog), []string{"get", "t7", "--json"}; !slices.Equal(got, wantArgv) {
		t.Fatalf("argv = %q, want %q", got, wantArgv)
	}
	if got := readLines(t, socketFile); got[0] != testCoreSocket {
		t.Fatalf("HC_SOCKET = %q, want %q", got[0], testCoreSocket)
	}
}

func TestInspectAt_RefusesInvalidInputBeforeRunningAnything(t *testing.T) {
	cases := []struct{ name, socket, address string }{
		{"address is a name", testCoreSocket, "12-refine"},
		{"remote address", testCoreSocket, "box/t3"},
		{"oversize address", testCoreSocket, "t12345678901234"},
		{"empty address", testCoreSocket, ""},
		{"relative socket", "core.sock", "t7"},
		{"empty socket", "", "t7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, terminalReply("t7"))
			term, res := InspectAt(context.Background(), tc.socket, tc.address)
			if res != Unreachable || term != (Terminal{}) {
				t.Fatalf("InspectAt = (%+v, %v), want a zero Terminal and Unreachable", term, res)
			}
			if _, err := os.Stat(argvLog); err == nil {
				t.Fatal("herdr-core ran for an invalid input")
			}
		})
	}
}

func TestInspectAt_ClassifiesLikeInspect(t *testing.T) {
	cases := []struct {
		name, body string
		res        Result
	}{
		{"absent", `exit 3`, Absent},
		{"core fails", `exit 5`, Unreachable},
		{"reply for another address", terminalReply("t9"), Unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, tc.body)
			term, res := InspectAt(context.Background(), testCoreSocket, "t7")
			if res != tc.res || term != (Terminal{}) {
				t.Fatalf("InspectAt = (%+v, %v), want a zero Terminal and %v", term, res, tc.res)
			}
		})
	}
}

func TestInspect_KeepsTheAmbientEnvironment(t *testing.T) {
	socketFile := filepath.Join(t.TempDir(), "socket")
	fakeCore(t, socketBody(socketFile)+"\n"+terminalReply("t7"))
	t.Setenv("HC_SOCKET", "/ambient/core.sock")

	if _, res := Inspect(context.Background(), "t7"); res != Present {
		t.Fatalf("Inspect result = %v, want Present", res)
	}
	if got := readLines(t, socketFile); got[0] != "/ambient/core.sock" {
		t.Fatalf("HC_SOCKET = %q, want the ambient value untouched", got[0])
	}
}
