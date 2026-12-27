package herdr

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr/herdrtest"
)

// fakeCore installs a fake herdr-core first on PATH (the real PATH stays behind
// it, so the script can use sleep and friends). The script logs its argv one
// element per line to the returned path before running body.
func fakeCore(t *testing.T, body string) (argvLog string) {
	t.Helper()
	dir := t.TempDir()
	argvLog = filepath.Join(dir, "argv.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + exectest.ShellQuote(argvLog) + "\n" + body + "\n"
	exectest.WriteExecutable(t, filepath.Join(dir, "herdr-core"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argvLog
}

// ambientCoreSocket is the HC_SOCKET of the environment in the tests that pin
// another endpoint.
const ambientCoreSocket = "/run/user/1000/herdr-core/ambient.sock"

func TestProbeAt_SendsTheNameProbeToThatEndpointOnly(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       Result
	}{
		{"a terminal of that name", `printf '{"address":"t9z"}'`, Present},
		{"no terminal of that name", `exit 3`, Absent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socketFile := filepath.Join(t.TempDir(), "socket")
			argvLog := fakeCore(t, socketBody(socketFile)+"\n"+tc.body)
			t.Setenv("HC_SOCKET", ambientCoreSocket)

			if got := ProbeAt(context.Background(), testCoreSocket, "7-ci-repair-0a1b2c3d"); got != tc.want {
				t.Fatalf("ProbeAt = %v, want %v", got, tc.want)
			}
			if got, want := readLines(t, argvLog), []string{"get", "7-ci-repair-0a1b2c3d", "--json"}; !reflect.DeepEqual(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
			if got := readLines(t, socketFile); got[0] != testCoreSocket {
				t.Errorf("HC_SOCKET = %q, want %q", got[0], testCoreSocket)
			}
		})
	}
}

func TestProbeAt_AnUncleanOrRelativeSocketRunsNothing(t *testing.T) {
	argvLog := fakeCore(t, `exit 3`)
	for _, socket := range []string{"", "core.sock", "/run/user/../core.sock", "/run//core.sock", "/run/core.sock/"} {
		if got := ProbeAt(context.Background(), socket, "t1a2b"); got != Unreachable {
			t.Errorf("ProbeAt(%q) = %v, want Unreachable", socket, got)
		}
	}
	if _, err := os.Stat(argvLog); !os.IsNotExist(err) {
		t.Fatalf("herdr-core ran for an unusable socket (stat err = %v)", err)
	}
}

// unsetVar marks, in setOrUnset and in what a fake herdr-core records, a
// variable that is not in the environment at all, as opposed to an empty one.
const unsetVar = "unset"

// setOrUnset gives key the value for this test, or removes it for unsetVar.
func setOrUnset(t *testing.T, key, value string) {
	t.Helper()
	t.Setenv(key, value) // registers the restore
	if value == unsetVar {
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
	}
}

// pinEnvBody is a fake herdr-core fragment that records the two repository pin
// variables and HC_SOCKET of the child it runs as.
func pinEnvBody(file string) string {
	return `printf '%s %s %s' "${CENCI_RUN_REPO-unset}" "${GH_REPO-unset}" "${HC_SOCKET-unset}" > ` + exectest.ShellQuote(file)
}

// A worker's repository pin never reaches a herdr-core get child, which may
// start a long-lived Core (#2135). Any other GH_REPO is the user's and stays.
func TestProbe_TheCoreChildGetsNoRepositoryPin(t *testing.T) {
	probes := []struct {
		name, socket string
		probe        func() Result
	}{
		{"pinned socket", testCoreSocket, func() Result { return ProbeAt(context.Background(), testCoreSocket, "t1a2b") }},
		{"ambient Core", ambientCoreSocket, func() Result { return Probe(context.Background(), "t1a2b") }},
	}
	for _, tc := range []struct{ name, runRepo, ghRepo, want string }{
		{"both name the same repository", "acme/widgets", "acme/widgets", "unset unset"},
		{"GH_REPO names another repository", "acme/widgets", "team/other", "unset team/other"},
		{"only GH_REPO", unsetVar, "acme/widgets", "unset acme/widgets"},
		{"CENCI_RUN_REPO is empty", "", "acme/widgets", "unset acme/widgets"},
	} {
		for _, p := range probes {
			t.Run(tc.name+"/"+p.name, func(t *testing.T) {
				seen := filepath.Join(t.TempDir(), "child-env")
				fakeCore(t, pinEnvBody(seen)+"\nprintf '%s' '{\"address\":\"t1a2b\"}'")
				t.Setenv("HC_SOCKET", ambientCoreSocket)
				setOrUnset(t, "CENCI_RUN_REPO", tc.runRepo)
				setOrUnset(t, "GH_REPO", tc.ghRepo)

				if got := p.probe(); got != Present {
					t.Fatalf("probe = %v, want Present", got)
				}
				if got, want := readLines(t, seen)[0], tc.want+" "+p.socket; got != want {
					t.Errorf("the child saw CENCI_RUN_REPO, GH_REPO and HC_SOCKET as %q, want %q", got, want)
				}
			})
		}
	}
}

// serveCore is a Core on its own short socket path that answers each hello with
// reply.
func serveCore(t *testing.T, reply string) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "given.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	herdrtest.Serve(t, ln, reply)
	return path
}

// shortDir is a temp directory short enough for a unix socket path.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestCheckCoreAt_ContactsOnlyTheGivenEndpoint(t *testing.T) {
	reply := herdrtest.HelloReply(`"` + TestedCoreVersion + `"`)
	tested := func(t *testing.T) string { return serveCore(t, reply) }
	cases := []struct {
		name   string
		socket func(t *testing.T) string
		state  CoreState
		allows bool
		next   string
	}{
		{"a Core serves there", tested, CoreReady, true, wantNothing},
		{"nothing listens there", func(t *testing.T) string { return filepath.Join(shortDir(t), "none.sock") }, CoreUnavailable, false, wantStart},
		{"an unclean path to a serving Core", func(t *testing.T) string {
			path := tested(t)
			return filepath.Dir(path) + "//" + filepath.Base(path)
		}, CoreUnavailable, false, wantStatus},
		{"a relative path", func(*testing.T) string { return "hc.sock" }, CoreUnavailable, false, wantStatus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newCoreHost(t)
			h.installVersion("herdr-core " + TestedCoreVersion)
			ambient := h.listen() // the Core HC_SOCKET names

			got := CheckCoreAt(context.Background(), tc.socket(t))

			assertReadiness(t, got, tc.state, tc.allows, tc.next)
			// A connection made to the ambient Core would be waiting in its backlog.
			if err := ambient.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if conn, err := ambient.Accept(); err == nil {
				_ = conn.Close()
				t.Error("the ambient Core was contacted")
			}
		})
	}
	t.Run("an empty endpoint is the ambient Core", func(t *testing.T) {
		h := newCoreHost(t)
		h.installVersion("herdr-core " + TestedCoreVersion)
		h.serve(reply)

		assertReadiness(t, CheckCoreAt(context.Background(), ""), CoreReady, true, wantNothing)
	})
}

func TestProbe_PresentRunsGetJsonOnTheAddress(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b","label":"7-refine"}'`)

	if got := Probe(context.Background(), "t1a2b"); got != Present {
		t.Fatalf("Probe = %v, want Present", got)
	}
	data, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("the fake herdr-core never ran: %v", err)
	}
	want := []string{"get", "t1a2b", "--json"}
	if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestProbe_NameTargetResolvesToAnAddress(t *testing.T) {
	fakeCore(t, `printf '{"address":"t9z"}'`)

	if got := Probe(context.Background(), "12-refine"); got != Present {
		t.Fatalf("Probe = %v, want Present", got)
	}
}

func TestProbe_ExitThreeIsAbsent(t *testing.T) {
	fakeCore(t, `printf '{"error":{"code":"not_found"}}' >&2; exit 3`)

	if got := Probe(context.Background(), "t1a2b"); got != Absent {
		t.Fatalf("Probe = %v, want Absent", got)
	}
}

func TestProbe_AnythingElseIsUnreachable(t *testing.T) {
	cases := []struct{ name, body string }{
		{"other exit status", `exit 1`},
		{"exit two", `exit 2`},
		{"killed by a signal", `kill -9 $$`},
		{"malformed JSON", `printf 'not json'`},
		{"empty output", `exit 0`},
		{"no address field", `printf '{"label":"7-refine"}'`},
		{"null address", `printf '{"address":null}'`},
		{"address of the wrong shape", `printf '{"address":"../etc"}'`},
		{"address is not a string", `printf '{"address":7}'`},
		{"address of another terminal", `printf '{"address":"t9z"}'`},
		{"oversize stdout", `i=0; while [ $i -lt 3000 ]; do printf '%080d' 0; i=$((i+1)); done`},
		{"oversize stdout then not_found", `i=0; while [ $i -lt 3000 ]; do printf '%080d' 0; i=$((i+1)); done; exit 3`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, tc.body)
			if got := Probe(context.Background(), "t1a2b"); got != Unreachable {
				t.Fatalf("Probe = %v, want Unreachable", got)
			}
		})
	}
}

func TestProbe_TimeoutIsUnreachable(t *testing.T) {
	fakeCore(t, `exec sleep 30`)

	start := time.Now()
	got := probe(context.Background(), "t1a2b", 200*time.Millisecond)
	if got != Unreachable {
		t.Fatalf("probe = %v, want Unreachable", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("probe took %v, want it bounded by the timeout", elapsed)
	}
}

func TestProbe_CancelledContextIsUnreachable(t *testing.T) {
	fakeCore(t, `printf '{"address":"t1a2b"}'`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if got := Probe(ctx, "t1a2b"); got != Unreachable {
		t.Fatalf("Probe = %v, want Unreachable", got)
	}
}

func TestProbe_PipeHoldingGrandchildIsBoundedAndUnreachable(t *testing.T) {
	// A grandchild that inherits stdout keeps the pipe open after herdr-core
	// exits 0; WaitDelay must bound the wait and the result must not be Present.
	fakeCore(t, `sleep 4 &
printf '{"address":"t1a2b"}'`)

	start := time.Now()
	got := probe(context.Background(), "t1a2b", 200*time.Millisecond)
	if got != Unreachable {
		t.Fatalf("probe = %v, want Unreachable", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("probe took %v, want it bounded by the wait delay", elapsed)
	}
}

func TestProbe_MissingBinaryIsUnreachable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if got := Probe(context.Background(), "t1a2b"); got != Unreachable {
		t.Fatalf("Probe = %v, want Unreachable", got)
	}
}

func TestProbe_InvalidTargetMakesNoExec(t *testing.T) {
	argvLog := fakeCore(t, `printf '{"address":"t1a2b"}'`)

	for _, target := range []string{
		"", "-x", "--json", "t1a2b ", " t1a2b", "T1A2B", "t", "../t1", "t1/../x", "abc", "7-refine-x", "-7-refine", "7-plan", "-refine", "t1;rm", "t1\n", "7-refine\n",
		"42-review", "implement", "42-implement-x", "-42-implement", "42-implement\n", "42-Implement",
	} {
		if got := Probe(context.Background(), target); got != Unreachable {
			t.Errorf("Probe(%q) = %v, want Unreachable", target, got)
		}
		if ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = true, want false", target)
		}
	}
	if _, err := os.Stat(argvLog); !os.IsNotExist(err) {
		t.Fatalf("herdr-core ran for an invalid target (stat err = %v)", err)
	}
}

func TestValidTarget_AcceptsAddressesAndRunNames(t *testing.T) {
	for _, target := range []string{"t1", "t1a2b", "tabc123", "7-refine", "1658-refine", "42-implement"} {
		if !ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = false, want true", target)
		}
	}
}

func TestValidTarget_AcceptsTheRepoScopedNameOfEachWorkflow(t *testing.T) {
	for _, workflow := range []string{"refine", "implement", "ci-repair", "merge-repair", "babysit-review"} {
		target := "42-" + workflow + "-0a1b2c3d"
		if !ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = false, want true", target)
		}
	}
}

func TestValidTarget_RejectsBareAndMalformedScopedNames(t *testing.T) {
	for _, target := range []string{
		"42-bogus", "42-ci-repair", "42-merge-repair", "42-babysit-review",
		"42-bogus-0a1b2c3d", "42-ci-repair-0A1B2C3D", "42-ci-repair-0a1b2c3",
		"42-ci-repair-0a1b2c3d4", "42-ci-repair-0a1b2c3g", "42-ci-repair-0a1b2c3d\n",
		"-42-ci-repair-0a1b2c3d", "ci-repair-0a1b2c3d", "42-ci-repair-0a1b2c3d-x",
		"42-refine-0a1b2c3", "42-refine-0a1b2c3d4", "42-implement-0A1B2C3D", "42--0a1b2c3d",
	} {
		if ValidTarget(target) {
			t.Errorf("ValidTarget(%q) = true, want false", target)
		}
	}
}

const (
	reportedAddress = "t1a2b"
	reportedName    = "42-refine-0a1b2c3d"
	reportedPid     = 4242
	reportedCreated = int64(1700000000123)
	coreReply       = `{"address":"t1a2b","name":"42-refine-0a1b2c3d","pid":4242,"created_ms":1700000000123,"state":"live"}`
)

func reportedTerminal() Terminal {
	return Terminal{Address: reportedAddress, Name: reportedName, CreatedMs: reportedCreated, Pid: reportedPid, State: "live"}
}

// replyBody is a fake herdr-core body that prints reply verbatim.
func replyBody(reply string) string { return "printf '%s' " + exectest.ShellQuote(reply) }

func TestInspect_ReadsTheCoreOwnedFieldsWithOneGet(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "gets.log")
	argvLog := fakeCore(t, "echo get >> "+exectest.ShellQuote(counter)+"\n"+replyBody(coreReply))

	got, res := Inspect(context.Background(), reportedAddress)
	if res != Present {
		t.Fatalf("Inspect = %v, want Present", res)
	}
	if got != reportedTerminal() {
		t.Fatalf("Terminal = %+v, want %+v", got, reportedTerminal())
	}
	data, err := os.ReadFile(counter)
	if err != nil {
		t.Fatalf("the fake herdr-core never ran: %v", err)
	}
	if n := strings.Count(string(data), "get\n"); n != 1 {
		t.Fatalf("herdr-core ran %d times for one Inspect, want exactly 1", n)
	}
	argv, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"get", reportedAddress, "--json"}
	if got := strings.Split(strings.TrimSuffix(string(argv), "\n"), "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestInspect_NameTargetReadsTheSameFields(t *testing.T) {
	fakeCore(t, replyBody(coreReply))

	got, res := Inspect(context.Background(), "42-refine-0a1b2c3d")
	if res != Present || got != reportedTerminal() {
		t.Fatalf("Inspect = (%+v, %v), want (%+v, Present)", got, res, reportedTerminal())
	}
}

func TestInspect_AbsentAndUnreachableCarryNoTerminal(t *testing.T) {
	cases := []struct {
		name, body string
		want       Result
	}{
		{"not found", `exit 3`, Absent},
		{"other exit status", `exit 1`, Unreachable},
		{"malformed JSON", `printf 'not json'`, Unreachable},
		{"address of another terminal", replyBody(`{"address":"t9z","name":"n","pid":1,"created_ms":1,"state":"live"}`), Unreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, tc.body)
			got, res := Inspect(context.Background(), reportedAddress)
			if res != tc.want || got != (Terminal{}) {
				t.Fatalf("Inspect = (%+v, %v), want (zero Terminal, %v)", got, res, tc.want)
			}
		})
	}
}

func TestInspect_AnyBadNewFieldIsUnreachableNeverAPartialTerminal(t *testing.T) {
	cases := []struct{ name, reply string }{
		{"pid is a string", `{"address":"t1a2b","name":"n","pid":"x","created_ms":1,"state":"live"}`},
		{"pid is a float", `{"address":"t1a2b","name":"n","pid":1.5,"created_ms":1,"state":"live"}`},
		{"pid is zero", `{"address":"t1a2b","name":"n","pid":0,"created_ms":1,"state":"live"}`},
		{"pid is negative", `{"address":"t1a2b","name":"n","pid":-4,"created_ms":1,"state":"live"}`},
		{"pid is missing", `{"address":"t1a2b","name":"n","created_ms":1,"state":"live"}`},
		{"created_ms is a string", `{"address":"t1a2b","name":"n","pid":1,"created_ms":"1","state":"live"}`},
		{"created_ms is zero", `{"address":"t1a2b","name":"n","pid":1,"created_ms":0,"state":"live"}`},
		{"created_ms is missing", `{"address":"t1a2b","name":"n","pid":1,"state":"live"}`},
		{"name is a number", `{"address":"t1a2b","name":7,"pid":1,"created_ms":1,"state":"live"}`},
		{"name is null", `{"address":"t1a2b","name":null,"pid":1,"created_ms":1,"state":"live"}`},
		{"name is empty", `{"address":"t1a2b","name":"","pid":1,"created_ms":1,"state":"live"}`},
		{"name is missing", `{"address":"t1a2b","pid":1,"created_ms":1,"state":"live"}`},
		{"state is an object", `{"address":"t1a2b","name":"n","pid":1,"created_ms":1,"state":{}}`},
		{"state is empty", `{"address":"t1a2b","name":"n","pid":1,"created_ms":1,"state":""}`},
		{"state is missing", `{"address":"t1a2b","name":"n","pid":1,"created_ms":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeCore(t, replyBody(tc.reply))
			got, res := Inspect(context.Background(), reportedAddress)
			if res != Unreachable || got != (Terminal{}) {
				t.Fatalf("Inspect = (%+v, %v), want (zero Terminal, Unreachable)", got, res)
			}
		})
	}
}

func TestInspect_InvalidTargetMakesNoExec(t *testing.T) {
	argvLog := fakeCore(t, replyBody(coreReply))

	got, res := Inspect(context.Background(), "42-bogus")
	if res != Unreachable || got != (Terminal{}) {
		t.Fatalf("Inspect = (%+v, %v), want (zero Terminal, Unreachable)", got, res)
	}
	if _, err := os.Stat(argvLog); !os.IsNotExist(err) {
		t.Fatalf("herdr-core ran for an invalid target (stat err = %v)", err)
	}
}

func TestProbeAndSpaceOf_IgnoreWronglyTypedEvidenceFields(t *testing.T) {
	// The evidence fields are parsed only by Inspect, so a Core reply that types
	// them wrongly must not turn the existing readers into Unreachable.
	fakeCore(t, replyBody(`{"address":"t1a2b","labels":{"herdr.space":"s3"},"name":7,"pid":"x","created_ms":[],"state":{}}`))

	if got := Probe(context.Background(), reportedAddress); got != Present {
		t.Fatalf("Probe = %v, want Present", got)
	}
	if id, ok := SpaceOf(context.Background(), reportedAddress); !ok || id != "s3" {
		t.Fatalf("SpaceOf = (%q, %v), want (\"s3\", true)", id, ok)
	}
	if got, res := Inspect(context.Background(), reportedAddress); res != Unreachable || got != (Terminal{}) {
		t.Fatalf("Inspect = (%+v, %v), want (zero Terminal, Unreachable)", got, res)
	}
}

func TestInspect_LabelsTitleAndOtherMetadataAreNeverEvidence(t *testing.T) {
	forged := `{"address":"t1a2b","name":"42-refine-0a1b2c3d","pid":4242,"created_ms":1700000000123,"state":"live",` +
		`"labels":{"cenci":"owner/repo#42","herdr.space":"s9"},"title":"42-refine-0a1b2c3d","status":"working","identity":"x","cwd":"/work","argv":["claude"]}`
	fakeCore(t, replyBody(forged))

	got, res := Inspect(context.Background(), reportedAddress)
	if res != Present || got != reportedTerminal() {
		t.Fatalf("Inspect = (%+v, %v), want the same Terminal as without the metadata", got, res)
	}

	// The same forged labels and title on a terminal whose Core-owned fields
	// differ (another incarnation, a recycled pid) never verify.
	fakeCore(t, replyBody(`{"address":"t1a2b","name":"42-refine-0a1b2c3d","pid":9999,"created_ms":1700000000123,"state":"live",`+
		`"labels":{"cenci":"owner/repo#42"},"title":"42-refine-0a1b2c3d","cwd":"/work","argv":["claude"]}`))
	other, res := Inspect(context.Background(), reportedAddress)
	if res != Present {
		t.Fatalf("Inspect = %v, want Present", res)
	}
	if v := Match(recordedIdentity(), other, "core-1"); v == VerifyVerified {
		t.Fatal("forged labels and title verified a terminal whose pid differs")
	}
}

func TestInspect_OnlyADoneOrIdleReportIsIdle(t *testing.T) {
	for tail, want := range map[string]bool{
		`"status":{"state":"done"}`:                                     true,
		`"status":{"state":"idle"},"records":{"a":{"state":"done"}}`:    true,
		`"status":{"state":"working"}`:                                  false,
		`"status":{"state":"blocked"}`:                                  false,
		`"status":null`:                                                 false,
		`"title":"no status"`:                                           false,
		`"status":"done"`:                                               false,
		`"status":{"state":"bogus"}`:                                    false,
		`"status":{"state":"done"},"records":{"a":{"state":"bogus"}}`:   false,
		`"status":{"state":"done"},"records":{"a":{"state":"working"}}`: false,
		`"status":{"state":"done"},"records":"unreadable"`:              false,
	} {
		fakeCore(t, replyBody(`{"address":"t1a2b","name":"42-refine-0a1b2c3d","pid":4242,"created_ms":1,"state":"live",`+tail+`}`))
		got, res := Inspect(context.Background(), reportedAddress)
		if rests := got.AtRest("done", "idle"); res != Present || rests != want {
			t.Errorf("%s: at rest = %v (%v), want %v", tail, rests, res, want)
		}
	}
}

func recordedIdentity() Identity {
	return Identity{Address: reportedAddress, Name: reportedName, CreatedMs: reportedCreated, Pid: reportedPid, Instance: "core-1"}
}

func TestVerification_ZeroValueIsUnknown(t *testing.T) {
	var v Verification
	if v != VerifyUnknown {
		t.Fatalf("zero Verification = %v, want VerifyUnknown (fail closed)", v)
	}
}

func TestMatch_VerifiedOnlyWhenEveryPieceOfEvidenceMatches(t *testing.T) {
	if got := Match(recordedIdentity(), reportedTerminal(), "core-1"); got != VerifyVerified {
		t.Fatalf("Match = %v, want VerifyVerified", got)
	}
}

func TestMatch_Outcomes(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Identity, *Terminal, *string)
		want     Verification
		verified bool
	}{
		{"core instance differs", func(_ *Identity, _ *Terminal, i *string) { *i = "core-2" }, VerifyMismatch, false},
		{"observed instance is empty", func(_ *Identity, _ *Terminal, i *string) { *i = "" }, VerifyUnknown, false},
		{"address differs", func(_ *Identity, o *Terminal, _ *string) { o.Address = "t9z" }, VerifyMismatch, false},
		{"name differs", func(_ *Identity, o *Terminal, _ *string) { o.Name = "42-refine-ffffffff" }, VerifyOther, false},
		{"created_ms differs", func(_ *Identity, o *Terminal, _ *string) { o.CreatedMs++ }, VerifyOther, false},
		{"name and created_ms differ", func(_ *Identity, o *Terminal, _ *string) { o.Name, o.CreatedMs = "x", 1 }, VerifyOther, false},
		{"pid differs", func(_ *Identity, o *Terminal, _ *string) { o.Pid++ }, VerifyMismatch, false},
		{"terminal is not live", func(_ *Identity, o *Terminal, _ *string) { o.State = "exited" }, VerifyMismatch, false},
		{"state is uppercase", func(_ *Identity, o *Terminal, _ *string) { o.State = "LIVE" }, VerifyMismatch, false},
		{"address differs and name differs", func(_ *Identity, o *Terminal, _ *string) { o.Address, o.Name = "t9z", "x" }, VerifyMismatch, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, obs, instance := recordedIdentity(), reportedTerminal(), "core-1"
			tc.mutate(&rec, &obs, &instance)
			got := Match(rec, obs, instance)
			if got != tc.want {
				t.Fatalf("Match = %v, want %v", got, tc.want)
			}
			if got == VerifyVerified {
				t.Fatal("Match verified despite a differing piece of evidence")
			}
		})
	}
}

func TestMatch_ZeroValuesNeverCompareEqual(t *testing.T) {
	for _, instance := range []string{"", "core-1"} {
		if got := Match(Identity{}, Terminal{}, instance); got == VerifyVerified {
			t.Errorf("Match(empty, empty, %q) = VerifyVerified, want a non-verified result", instance)
		}
	}
	if got := Match(Identity{}, Terminal{}, ""); got != VerifyUnknown {
		t.Errorf("Match(empty, empty, \"\") = %v, want VerifyUnknown", got)
	}

	recordedZeroed := map[string]func(*Identity){
		"address":    func(r *Identity) { r.Address = "" },
		"name":       func(r *Identity) { r.Name = "" },
		"created_ms": func(r *Identity) { r.CreatedMs = 0 },
		"pid":        func(r *Identity) { r.Pid = 0 },
		"instance":   func(r *Identity) { r.Instance = "" },
	}
	for field, zero := range recordedZeroed {
		rec, obs, instance := recordedIdentity(), reportedTerminal(), "core-1"
		zero(&rec)
		// Match the observed side to the zeroed recorded field so that equal
		// zero values are the only thing that could verify.
		switch field {
		case "address":
			obs.Address = ""
		case "name":
			obs.Name = ""
		case "created_ms":
			obs.CreatedMs = 0
		case "pid":
			obs.Pid = 0
		case "instance":
			instance = ""
		}
		if got := Match(rec, obs, instance); got != VerifyUnknown {
			t.Errorf("recorded %s zeroed (observed equal): Match = %v, want VerifyUnknown", field, got)
		}
		// And against a fully populated observation.
		rec2 := recordedIdentity()
		zero(&rec2)
		if got := Match(rec2, reportedTerminal(), "core-1"); got != VerifyUnknown {
			t.Errorf("recorded %s zeroed: Match = %v, want VerifyUnknown", field, got)
		}
	}

	observedZeroed := map[string]func(*Terminal){
		"address":    func(o *Terminal) { o.Address = "" },
		"name":       func(o *Terminal) { o.Name = "" },
		"created_ms": func(o *Terminal) { o.CreatedMs = 0 },
		"pid":        func(o *Terminal) { o.Pid = 0 },
		"state":      func(o *Terminal) { o.State = "" },
	}
	for field, zero := range observedZeroed {
		obs := reportedTerminal()
		zero(&obs)
		if got := Match(recordedIdentity(), obs, "core-1"); got != VerifyUnknown {
			t.Errorf("observed %s zeroed: Match = %v, want VerifyUnknown", field, got)
		}
	}
}

func TestVerification_StringsAreFixedAndPathFree(t *testing.T) {
	want := map[Verification]string{
		VerifyUnknown: "unknown", VerifyVerified: "verified", VerifyOther: "other", VerifyMismatch: "mismatch",
		Verification(99): "unknown",
	}
	for v, s := range want {
		if got := v.String(); got != s {
			t.Errorf("Verification(%d).String() = %q, want %q", int(v), got, s)
		}
	}
}

func TestResult_ZeroValueIsUnreachable(t *testing.T) {
	var r Result
	if r != Unreachable {
		t.Fatalf("zero Result = %v, want Unreachable (fail closed)", r)
	}
}
