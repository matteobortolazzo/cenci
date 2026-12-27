package herdr

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	testLaunchID   = "0123456789abcdef0123456789abcdef"
	testLaunchID2  = "fedcba9876543210fedcba9876543210"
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

func TestLabelLaunch_WritesAPerLaunchKeyOnTheTerminalOfThatCore(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "child-env")
	argvLog := fakeCore(t, pinEnvBody(seen))
	t.Setenv("HC_SOCKET", ambientCoreSocket)
	// The pin of a worker the launcher runs in (#2135).
	t.Setenv("CENCI_RUN_REPO", "acme/widgets")
	t.Setenv("GH_REPO", "acme/widgets")

	if err := LabelLaunch(context.Background(), testCoreSocket, "t7", testLaunchID); err != nil {
		t.Fatalf("LabelLaunch: %v", err)
	}
	want := []string{"label", "t7", LaunchLabelKey(testLaunchID) + "=1"}
	if got := readLines(t, argvLog); !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	if got, want := readLines(t, seen)[0], "unset unset "+testCoreSocket; got != want {
		t.Errorf("the child saw CENCI_RUN_REPO, GH_REPO and HC_SOCKET as %q, want %q", got, want)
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

// snapshotCore is a fake Core body: `ls --json` prints ls, and `get <t> --json`
// prints gets[t] (a missing terminal exits 3, not_found). Every call is
// appended to a call log in dir.
func snapshotCore(dir, ls string, gets map[string]string) string {
	body := `printf '%s\n' "$*" >> ` + dir + `/calls
case "$1" in
ls) printf '%s' '` + ls + `' ;;
get)
  case "$2" in
`
	for t, reply := range gets {
		body += "  " + t + ") printf '%s' '" + reply + "' ;;\n"
	}
	return body + "  *) exit 3 ;;\n  esac ;;\nesac\n"
}

func liveTerm(address, labels string) string {
	return `{"address":"` + address + `","state":"live","labels":` + labels + `}`
}

func TestLiveLaunches_OneSnapshotOfCoresOwnTerminals(t *testing.T) {
	key1, key2 := LaunchLabelKey(testLaunchID), LaunchLabelKey(testLaunchID2)
	cases := []struct {
		name string
		ls   string
		gets map[string]string
		want []string
		res  Result
	}{
		{"two launches labelled on one terminal are both live",
			`{"terminals":[{"address":"t7"}]}`,
			map[string]string{"t7": liveTerm("t7", `{"`+key1+`":"1","`+key2+`":"1","herdr.space":"s1"}`)},
			[]string{testLaunchID, testLaunchID2}, Present},
		{"a terminal gone between ls and get is skipped",
			`{"terminals":[{"address":"t7"},{"address":"t8"}]}`,
			map[string]string{"t8": liveTerm("t8", `{"`+key1+`":"1"}`)},
			[]string{testLaunchID}, Present},
		{"a finished terminal keeps nothing alive",
			`{"terminals":[{"address":"t7"}]}`,
			map[string]string{"t7": `{"address":"t7","state":"finished","labels":{"` + key1 + `":"1"}}`},
			nil, Present},
		{"other labels and malformed launch keys are ignored",
			`{"terminals":[{"address":"t7"}]}`,
			map[string]string{"t7": liveTerm("t7", `{"cenci.launch.XYZ":"1","cenci.launch":"`+testLaunchID+`","cenci":"7-refine"}`)},
			nil, Present},
		{"no terminals", `{"hidden_finished":2,"terminals":[]}`, nil, nil, Present},
		{"ls fails", `x`, nil, nil, Unreachable},
		{"terminals missing", `{"hidden_finished":0}`, nil, nil, Unreachable},
		{"an address of the wrong shape", `{"terminals":[{"address":"../x"}]}`, nil, nil, Unreachable},
		{"a get reply for another address",
			`{"terminals":[{"address":"t7"}]}`, map[string]string{"t7": liveTerm("t9", `{}`)}, nil, Unreachable},
		{"labels that are not an object",
			`{"terminals":[{"address":"t7"}]}`, map[string]string{"t7": liveTerm("t7", `["x"]`)}, nil, Unreachable},
		{"a get that fails",
			`{"terminals":[{"address":"t7"}]}`, map[string]string{"t7": `nope`}, nil, Unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fakeCore(t, snapshotCore(dir, tc.ls, tc.gets))
			got, res := LiveLaunches(context.Background(), testCoreSocket)
			if res != tc.res {
				t.Fatalf("LiveLaunches result = %v, want %v", res, tc.res)
			}
			if ids := slices.Sorted(maps.Keys(got)); !slices.Equal(ids, tc.want) && (len(ids) != 0 || len(tc.want) != 0) {
				t.Fatalf("live launches = %v, want %v", ids, tc.want)
			}
			if tc.res == Unreachable && len(got) != 0 {
				t.Fatalf("an unreachable snapshot returned launches %v", got)
			}
		})
	}
}

func TestLiveLaunches_InvalidSocketRunsNothing(t *testing.T) {
	argvLog := fakeCore(t, `exit 0`)
	if _, res := LiveLaunches(context.Background(), "relative.sock"); res != Unreachable {
		t.Fatalf("result = %v, want Unreachable", res)
	}
	if _, err := os.Stat(argvLog); err == nil {
		t.Fatal("herdr-core ran for an invalid socket")
	}
}
