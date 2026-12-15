package herdr

import (
	"context"
	"os"
	"strings"
	"testing"
)

const (
	testLaunchID   = "0123456789abcdef0123456789abcdef"
	testCoreSocket = "/run/user/1000/herdr-core/test.sock"
)

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the fake herdr-core never ran: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestLabelLaunch_WritesTheLaunchLabelOnTheTerminalOfThatCore(t *testing.T) {
	dir := t.TempDir()
	argvLog := fakeCore(t, `printf '%s' "$HC_SOCKET" > `+dir+`/socket`)

	if err := LabelLaunch(context.Background(), testCoreSocket, "t7", testLaunchID); err != nil {
		t.Fatalf("LabelLaunch: %v", err)
	}
	want := []string{"label", "t7", LaunchLabel + "=" + testLaunchID}
	if got := readLines(t, argvLog); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	if got := readLines(t, dir+"/socket"); got[0] != testCoreSocket {
		t.Fatalf("HC_SOCKET = %q, want %q", got[0], testCoreSocket)
	}
}

func TestLabelLaunch_RefusesOrReportsFailure(t *testing.T) {
	cases := []struct {
		name, socket, address, id, body string
		ran                             bool
	}{
		{"core refuses", testCoreSocket, "t7", testLaunchID, `exit 5`, true},
		{"address is a name", testCoreSocket, "12-refine", testLaunchID, `exit 0`, false},
		{"remote address", testCoreSocket, "box/t3", testLaunchID, `exit 0`, false},
		{"oversize address", testCoreSocket, "t12345678901234", testLaunchID, `exit 0`, false},
		{"malformed launch id", testCoreSocket, "t7", "XYZ", `exit 0`, false},
		{"relative socket", "core.sock", "t7", testLaunchID, `exit 0`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, tc.body)
			if err := LabelLaunch(context.Background(), tc.socket, tc.address, tc.id); err == nil {
				t.Fatal("LabelLaunch = nil, want an error")
			}
			if _, err := os.Stat(argvLog); (err == nil) != tc.ran {
				t.Fatalf("herdr-core ran = %v, want %v", err == nil, tc.ran)
			}
		})
	}
}

func TestLaunchLive_ClassifiesTheLabelListing(t *testing.T) {
	cases := []struct {
		name, body string
		want       Result
	}{
		{"a live terminal carries the label", `printf '{"hidden_finished":0,"terminals":[{"address":"t7","state":"live"}]}'`, Present},
		{"no live terminal carries it", `printf '{"hidden_finished":3,"terminals":[]}'`, Absent},
		{"core unavailable", `printf '{"error":{"kind":"unavailable"}}'; exit 5`, Unreachable},
		{"malformed JSON", `printf 'nope'`, Unreachable},
		{"terminals missing", `printf '{"hidden_finished":0}'`, Unreachable},
		{"terminals null", `printf '{"terminals":null}'`, Unreachable},
		{"terminals not a list", `printf '{"terminals":{}}'`, Unreachable},
		{"killed by a signal", `kill -9 $$`, Unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, tc.body)
			if got := LaunchLive(context.Background(), testCoreSocket, testLaunchID); got != tc.want {
				t.Fatalf("LaunchLive = %v, want %v", got, tc.want)
			}
			want := []string{"ls", "--json", "--label", LaunchLabel + "=" + testLaunchID}
			if got := readLines(t, argvLog); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Fatalf("argv = %q, want %q", got, want)
			}
		})
	}
}

func TestLaunchLive_InvalidInputRunsNothing(t *testing.T) {
	for _, tc := range []struct{ name, socket, id string }{
		{"malformed id", testCoreSocket, "nothex"},
		{"no socket", "", testLaunchID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argvLog := fakeCore(t, `printf '{"terminals":[{"address":"t7"}]}'`)
			if got := LaunchLive(context.Background(), tc.socket, tc.id); got != Unreachable {
				t.Fatalf("LaunchLive = %v, want Unreachable", got)
			}
			if _, err := os.Stat(argvLog); err == nil {
				t.Fatal("herdr-core ran for invalid input")
			}
		})
	}
}
