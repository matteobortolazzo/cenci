package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// Values that must never reach an output of `cenci runs`: a secret-shaped value
// in the environments, the launch IDs, the host-private generations and the
// container name of the seeded records.
const (
	runsSecret        = "ghp_Zx9Qw3Er7Ty1Ui5Op2As4Df6Gh8Jk0Lm3Nb5"
	runsLaunchID      = "fedcba9876543210fedcba9876543210"
	runsGen           = "0123456789abcdef0123456789abcdef"
	runsTmuxLaunch    = "00112233445566778899aabbccddeeff"
	runsTmuxGen       = "89abcdef0123456789abcdef01234567"
	runsContainer     = "claude-cenci-zorkbox"
	runsAddress       = "t1a"
	runsCreatedMs     = 1700000000000
	runsUnknownHandle = "0123456789abcdef"
)

var runKeys = []string{"address", "attach", "handle", "number", "reason", "repository", "state", "subject", "terminal", "workflow"}

type runRow struct {
	Handle                                                 *string
	Repository, Subject, Workflow, State, Reason, Terminal string
	Number                                                 int
	Address, Attach                                        *string
}

// runsFixture is a per-test host: its own state directory, a PATH of stub
// herdr-core/tmux/docker/podman, a temp HC_SOCKET (so nothing can reach a real
// Core) and a helper process standing in for the Herdr terminal process. Every
// herdr-core, docker and podman call is logged, the herdr-core one with the
// HC_SOCKET it ran under.
type runsFixture struct {
	t                          *testing.T
	state, dir, bin, log, sock string
	helperPid                  int
}

type cliResult struct {
	stdout, stderr string
	code           int
}

func newRunsFixture(t *testing.T, seed bool) *runsFixture {
	t.Helper()
	if seed && runtime.GOOS != "linux" {
		t.Skip("the seeded terminal process is read through /proc, which only Linux has")
	}
	root := t.TempDir()
	f := &runsFixture{t: t, state: filepath.Join(root, "state"), bin: filepath.Join(root, "bin"), log: filepath.Join(root, "core.log"), sock: filepath.Join(root, "core.sock")}
	f.dir = filepath.Join(f.state, "cenci", "refine-runs")
	for _, d := range []string{f.state, f.bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.script("tmux", "exit 1")
	for _, name := range []string{"docker", "podman"} {
		f.script(name, `echo "`+name+` $*" >> `+exectest.ShellQuote(f.log)+"\nexit 1")
	}
	f.core("exit 1")
	if seed {
		f.seed()
	}
	return f
}

func (f *runsFixture) script(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

// core installs a herdr-core stub that logs every call with its HC_SOCKET, then
// runs body.
func (f *runsFixture) core(body string) {
	f.script("herdr-core", `echo "HC_SOCKET=$HC_SOCKET $*" >> `+exectest.ShellQuote(f.log)+"\n"+body)
}

func (f *runsFixture) probed() string {
	data, _ := os.ReadFile(f.log)
	return string(data)
}

// logLines are the logged calls that contain substr.
func (f *runsFixture) logLines(substr string) []string {
	var out []string
	for _, l := range logLines(f.probed()) {
		if strings.Contains(l, substr) {
			out = append(out, l)
		}
	}
	return out
}

// records are the store's record files by name.
func (f *runsFixture) records() map[string]string {
	f.t.Helper()
	files, err := filepath.Glob(filepath.Join(f.dir, "*.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			f.t.Fatal(err)
		}
		out[filepath.Base(p)] = string(data)
	}
	return out
}

// assertUntouched fails unless the records are those of before, no container
// runtime was called, no capacity ledger exists and the terminal process the
// stub never signals is still alive.
func (f *runsFixture) assertUntouched(before map[string]string) {
	f.t.Helper()
	if got := f.records(); !reflect.DeepEqual(got, before) {
		f.t.Errorf("the records changed:\n%v\nwant\n%v", got, before)
	}
	if got := append(f.logLines("docker "), f.logLines("podman ")...); len(got) != 0 {
		f.t.Errorf("a container runtime was called: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(f.state, "cenci", "capacity", "ledger.json")); !os.IsNotExist(err) {
		f.t.Errorf("a capacity ledger exists (%v)", err)
	}
	if err := syscall.Kill(f.helperPid, 0); err != nil {
		f.t.Errorf("the terminal process is gone: %v", err)
	}
}

// rewriteGeneration gives the Herdr run a new generation, so its old handle no
// longer names a run.
func (f *runsFixture) rewriteGeneration() {
	f.t.Helper()
	re := regexp.MustCompile(`("generation"\s*:\s*")` + runsGen + `"`)
	n := 0
	for name, body := range f.records() {
		if re.MatchString(body) {
			n++
			if err := os.WriteFile(filepath.Join(f.dir, name), []byte(re.ReplaceAllString(body, "${1}"+strings.Repeat("ab", 16)+`"`)), 0o600); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	if n != 1 {
		f.t.Fatalf("rewrote %d records, want 1", n)
	}
}

// seed stores one confirmed Herdr host run (key refine #42) whose terminal
// process is a real child carrying the launch ID and the secret in its own
// environment, and one confirmed tmux run (implement #43) with a container.
func (f *runsFixture) seed() {
	t := f.t
	helper := exec.Command("sleep", "300")
	helper.Env = []string{"CENCI_RUN_LAUNCH_ID=" + runsLaunchID, "GH_TOKEN=" + runsSecret, "CENCI_CUSTOM_VALUE=" + runsSecret}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill(); _ = helper.Wait() })
	pid := helper.Process.Pid
	f.helperPid = pid
	f.core(fmt.Sprintf(`case "$1" in
get) printf '%%s' '{"address":%q,"name":"42-refine","pid":%d,"created_ms":%d,"state":"live","title":%q,"status":%q,"labels":{"cenci":%q}}';;
kill) exit 0;;
*) exit 1;;
esac`, runsAddress, pid, runsCreatedMs, runsSecret, runsSecret, runsSecret))
	gens := []string{runsGen, runsTmuxGen}
	s := refinerun.New(f.dir, refinerun.Options{Seams: refinerun.Seams{
		NewGeneration: func() (string, error) { g := gens[0]; gens = gens[1:]; return g, nil },
		Terminal: func(_ context.Context, addr string) (herdr.Terminal, herdr.Result) {
			return herdr.Terminal{Address: addr, Name: "42-refine", CreatedMs: runsCreatedMs, Pid: pid, State: "live"}, herdr.Present
		},
	}})
	start, _ := capacity.ProbeProcess(os.Getpid())
	place := func(k refinerun.Key, l refinerun.Launch, p refinerun.Placement) {
		l.LauncherPID, l.LauncherStart = os.Getpid(), start
		res, err := s.Reserve(context.Background(), k, l)
		if err != nil || res.State != refinerun.Fresh {
			t.Fatalf("Reserve %+v: %v %v", k, res, err)
		}
		if err := s.Confirm(k, l.LaunchID, res.Record.Generation, p); err != nil {
			t.Fatalf("Confirm: %v", err)
		}
	}
	place(refinerun.Key{Repo: "acme/widgets", Issue: 42, Workflow: "refine"},
		refinerun.Launch{Backend: refinerun.BackendHerdr, LaunchID: runsLaunchID}, refinerun.Placement{Address: runsAddress})
	place(refinerun.Key{Repo: "acme/widgets", Issue: 43, Workflow: "implement"},
		refinerun.Launch{Backend: refinerun.BackendTmux, Socket: "/tmp/cenci-runs-test.sock", Session: "work", LaunchID: runsTmuxLaunch},
		refinerun.Placement{WindowID: "@1", PaneID: "%1", Container: runsContainer, Runtime: "docker"})
}

// command is the built binary under the fixture's environment; env entries win.
func (f *runsFixture) command(env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+f.state, "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GH_TOKEN="+runsSecret, "CENCI_CUSTOM_VALUE="+runsSecret, "CENCI_SANDBOX=", "HC_SOCKET="+f.sock)
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

// cenci runs the built binary under the fixture's environment; env entries win.
func (f *runsFixture) cenci(env []string, args ...string) cliResult {
	f.t.Helper()
	return f.result(f.command(env, args...))
}

// result runs cmd and returns its output and exit code.
func (f *runsFixture) result(cmd *exec.Cmd) cliResult {
	f.t.Helper()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return cliResult{out.String(), errb.String(), exit.ExitCode()}
	case err != nil:
		f.t.Fatal(err)
	}
	return cliResult{out.String(), errb.String(), 0}
}

func (f *runsFixture) runs(args ...string) cliResult {
	f.t.Helper()
	return f.cenci(nil, append([]string{"runs"}, args...)...)
}

// handle is the Herdr run's handle as `ls --json` prints it; the log is cleared
// afterwards so a test can assert what its own command probed.
func (f *runsFixture) handle() string { return f.handleOf("refine") }

func (f *runsFixture) handleOf(workflow string) string {
	f.t.Helper()
	for _, r := range decodeRows(f.t, f.runs("ls", "--json").stdout) {
		if r.Workflow == workflow && r.Handle != nil {
			_ = os.Remove(f.log)
			return *r.Handle
		}
	}
	f.t.Fatalf("no %s row with a handle", workflow)
	return ""
}

func decodeRows(t *testing.T, s string) []runRow {
	t.Helper()
	var rows []runRow
	if err := json.Unmarshal([]byte(s), &rows); err != nil {
		t.Fatalf("ls --json is not an array: %v\n%s", err, s)
	}
	return rows
}

func keysOf(t *testing.T, s string) []string {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		t.Fatalf("not an object: %v\n%s", err, s)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func assertFail(t *testing.T, res cliResult, code int) {
	t.Helper()
	if res.code != code {
		t.Errorf("exit = %d, want %d (stdout %q, stderr %q)", res.code, code, res.stdout, res.stderr)
	}
	if res.stdout != "" || strings.Count(res.stderr, "\n") != 1 || !strings.HasSuffix(res.stderr, "\n") {
		t.Errorf("want empty stdout and exactly one stderr line, got stdout %q stderr %q", res.stdout, res.stderr)
	}
}

func rowOf(t *testing.T, rows []runRow, workflow string) runRow {
	t.Helper()
	for _, r := range rows {
		if r.Workflow == workflow {
			return r
		}
	}
	t.Fatalf("no %s row in %+v", workflow, rows)
	return runRow{}
}

// A secret-shaped value in the cenci environment, in the recorded terminal
// process's own environment (the only environment the classifier reads) and in
// Core's title, status and labels, and the store's internals, appear in no
// output form or error text.
func TestRuns_NeverRenderSecretsOrStoreInternals(t *testing.T) {
	f := newRunsFixture(t, true)
	h := f.handle()
	forbidden := []string{runsSecret, runsLaunchID, runsGen, runsTmuxLaunch, runsTmuxGen, runsContainer, f.dir, f.state}
	for _, args := range [][]string{
		{"ls"}, {"ls", "--json"}, {"inspect", h}, {"inspect", h, "--json"}, {"probe", h}, {"probe", h, "--json"},
		{"inspect", runsUnknownHandle}, {"probe", "XYZ"}, {"ls", "--bogus"}, {"inspect"}, {"bogus"},
	} {
		res := f.runs(args...)
		for _, v := range forbidden {
			if strings.Contains(res.stdout, v) || strings.Contains(res.stderr, v) {
				t.Errorf("runs %v rendered %q:\nstdout %q\nstderr %q", args, v, res.stdout, res.stderr)
			}
		}
	}
	if !strings.Contains(f.probed(), "get "+runsAddress+" --json") {
		t.Errorf("Core was never asked about the terminal, so the absence proves nothing: %q", f.probed())
	}
}

func TestRuns_JSONAndTextShapes(t *testing.T) {
	f := newRunsFixture(t, true)
	ls := f.runs("ls", "--json")
	if ls.code != 0 || ls.stderr != "" {
		t.Fatalf("ls --json: %+v", ls)
	}
	var elems []json.RawMessage
	if err := json.Unmarshal([]byte(ls.stdout), &elems); err != nil || len(elems) != 2 {
		t.Fatalf("ls --json: %v\n%s", err, ls.stdout)
	}
	for _, e := range elems {
		if got := keysOf(t, string(e)); !slices.Equal(got, runKeys) {
			t.Errorf("ls element keys = %v, want %v", got, runKeys)
		}
	}
	rows := decodeRows(t, ls.stdout)
	herdrRow, tmuxRow := rowOf(t, rows, "refine"), rowOf(t, rows, "implement")
	attach := run.HerdrAttachCommand(runsAddress)
	if herdrRow.Handle == nil || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(*herdrRow.Handle) ||
		herdrRow.Repository != "acme/widgets" || herdrRow.Subject != "issue" || herdrRow.Number != 42 || herdrRow.State != "active" ||
		herdrRow.Reason == "" || herdrRow.Terminal != "42-refine" || herdrRow.Address == nil || *herdrRow.Address != runsAddress ||
		herdrRow.Attach == nil || *herdrRow.Attach != attach {
		t.Errorf("herdr row = %+v", herdrRow)
	}
	if tmuxRow.State != "unknown" || tmuxRow.Number != 43 || tmuxRow.Address != nil || tmuxRow.Attach != nil {
		t.Errorf("tmux row = %+v, want unknown with no address or attach hint", tmuxRow)
	}
	h := *herdrRow.Handle
	insp := f.runs("inspect", h, "--json")
	if got := keysOf(t, insp.stdout); insp.code != 0 || !slices.Equal(got, runKeys) {
		t.Errorf("inspect --json: exit %d keys %v", insp.code, got)
	}
	var one runRow
	if err := json.Unmarshal([]byte(insp.stdout), &one); err != nil || !reflect.DeepEqual(one, herdrRow) {
		t.Errorf("inspect row = %+v (%v), want the ls row %+v", one, err, herdrRow)
	}
	probe := f.runs("probe", h, "--json")
	if got := keysOf(t, probe.stdout); probe.code != 0 || !slices.Equal(got, []string{"handle", "reason", "state"}) || !strings.Contains(probe.stdout, `"state":"active"`) {
		t.Errorf("probe --json: exit %d keys %v\n%s", probe.code, got, probe.stdout)
	}
	if text := f.runs("probe", h); text.code != 0 || !strings.HasPrefix(text.stdout, "active: ") {
		t.Errorf("probe text = %+v", text)
	}
	if text := f.runs("inspect", h); text.code != 0 || !strings.Contains(text.stdout, "attach: "+attach+"\n") || !strings.Contains(text.stdout, "handle: "+h+"\n") {
		t.Errorf("inspect text = %+v", text)
	}
	if text := f.runs("ls"); text.code != 0 || !strings.Contains(text.stdout, h) || !strings.Contains(text.stdout, "acme/widgets") {
		t.Errorf("ls text = %+v", text)
	}
	if got := run.HerdrAttachCommand("t9z"); got != "herdr-core attach t9z" {
		t.Errorf("HerdrAttachCommand = %q", got)
	}
}

func TestRuns_AbsentAndEmptyStoreAreEmptyAndCreateNothing(t *testing.T) {
	f := newRunsFixture(t, false)
	for _, empty := range []bool{false, true} {
		if empty {
			if err := os.MkdirAll(f.dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if res := f.runs("ls", "--json"); res.code != 0 || res.stdout != "[]\n" || res.stderr != "" {
			t.Errorf("empty=%v ls --json = %+v, want [] exit 0", empty, res)
		}
		if res := f.runs("ls"); res.code != 0 || res.stdout != "" || res.stderr != "" {
			t.Errorf("empty=%v ls = %+v, want nothing, exit 0", empty, res)
		}
		for _, verb := range []string{"inspect", "probe"} {
			assertFail(t, f.runs(verb, runsUnknownHandle), 1)
		}
		if _, err := os.Lstat(f.dir); (err == nil) != empty {
			t.Errorf("empty=%v: store dir existence changed (%v)", empty, err)
		}
	}
	if f.probed() != "" {
		t.Errorf("an empty store probed Core: %q", f.probed())
	}
}

func TestRuns_UsageErrorsExitTwoWithOneLineAndProbeNothing(t *testing.T) {
	f := newRunsFixture(t, true)
	h := runsUnknownHandle
	for name, args := range map[string][]string{
		"missing verb": {}, "unknown verb": {"bogus"}, "ls unknown flag": {"ls", "--bogus"}, "ls extra argument": {"ls", h},
		"inspect no handle": {"inspect"}, "probe no handle": {"probe", "--json"},
		"inspect extra": {"inspect", h, "extra"}, "probe extra": {"probe", h, h}, "inspect unknown flag": {"inspect", "--bogus", h},
		"short handle": {"inspect", "0123"}, "prefix handle": {"probe", h[:15]}, "uppercase handle": {"inspect", "0123456789abcdeF"},
		"all uppercase handle": {"probe", "0123456789ABCDEF"}, "long handle": {"probe", h + "0"}, "non hex handle": {"inspect", "0123456789abcdeg"},
	} {
		t.Run(name, func(t *testing.T) {
			assertFail(t, f.runs(args...), 2)
			if f.probed() != "" {
				t.Errorf("probed %q", f.probed())
			}
		})
	}
}

func TestRuns_UnknownHandleExitsOneWithOneLine(t *testing.T) {
	f := newRunsFixture(t, true)
	for _, verb := range []string{"inspect", "probe"} {
		assertFail(t, f.runs(verb, runsUnknownHandle), 1)
		assertFail(t, f.runs(verb, runsUnknownHandle, "--json"), 1)
	}
	if f.probed() != "" {
		t.Errorf("an unknown handle probed %q", f.probed())
	}
}

func TestRuns_AreHostOnly(t *testing.T) {
	f := newRunsFixture(t, true)
	for _, args := range [][]string{{"ls"}, {"inspect", runsUnknownHandle}, {"probe", runsUnknownHandle}} {
		assertFail(t, f.cenci([]string{"CENCI_SANDBOX=1"}, append([]string{"runs"}, args...)...), 1)
	}
	if f.probed() != "" {
		t.Errorf("a sandbox refusal probed %q", f.probed())
	}
}

func TestRuns_CoreUnreachableIsUnknownNeverActive(t *testing.T) {
	f := newRunsFixture(t, true)
	h := f.handle()
	f.core("exit 1")
	probe := f.runs("probe", h)
	if probe.code != 1 || !strings.HasPrefix(probe.stdout, "unknown: ") || strings.Contains(probe.stdout, "active") || probe.stderr != "" {
		t.Errorf("probe with Core down = %+v, want unknown on stdout and exit 1", probe)
	}
	if pj := f.runs("probe", h, "--json"); pj.code != 1 || !strings.Contains(pj.stdout, `"state":"unknown"`) {
		t.Errorf("probe --json with Core down = %+v", pj)
	}
	if insp := f.runs("inspect", h); insp.code != 0 || !strings.Contains(insp.stdout, "state: unknown\n") {
		t.Errorf("inspect with Core down = %+v, want unknown and exit 0", insp)
	}
	ls := f.runs("ls", "--json")
	rows := decodeRows(t, ls.stdout)
	if ls.code != 0 || len(rows) != 2 || rows[0].State != "unknown" || rows[1].State != "unknown" {
		t.Errorf("ls with Core down = %+v, want two unknown rows and exit 0", ls)
	}
}

func TestRuns_UnreadableRecordIsListedUnknownAndFailsTheListing(t *testing.T) {
	f := newRunsFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.dir, strings.Repeat("a", 64)+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ls", "--json"}, {"ls"}} {
		res := f.runs(args...)
		if res.code != 1 || strings.Count(res.stderr, "\n") != 1 {
			t.Errorf("runs %v = %+v, want exit 1 and one stderr line", args, res)
		}
	}
	rows := decodeRows(t, f.runs("ls", "--json").stdout)
	var blank runRow
	for _, r := range rows {
		if r.Repository == "" {
			blank = r
		}
	}
	if len(rows) != 3 || blank.State != "unknown" || blank.Reason == "" || blank.Handle != nil || blank.Number != 0 {
		t.Errorf("rows = %+v, want the two runs and one unknown row with empty fields", rows)
	}
	assertFail(t, f.runs("inspect", f.handle()), 1)
}

func TestRuns_StoreFailuresFailClosedBeforeProbing(t *testing.T) {
	scenarios := map[string]func(t *testing.T, f *runsFixture) []string{
		"unresolvable state directory": func(*testing.T, *runsFixture) []string { return []string{"XDG_STATE_HOME=", "HOME="} },
		"group and other writable store": func(t *testing.T, f *runsFixture) []string {
			if err := os.Chmod(f.dir, 0o777); err != nil {
				t.Fatal(err)
			}
			return nil
		},
		"symlinked store": func(t *testing.T, f *runsFixture) []string {
			if err := os.Rename(f.dir, f.dir+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.dir+".real", f.dir); err != nil {
				t.Fatal(err)
			}
			return nil
		},
		"lock held by another process": func(t *testing.T, f *runsFixture) []string {
			lock, err := os.OpenFile(filepath.Join(f.dir, ".lock"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			return nil
		},
	}
	for name, setup := range scenarios {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunsFixture(t, true)
			h := f.handle()
			env := setup(t, f)
			for _, args := range [][]string{{"ls", "--json"}, {"inspect", h}, {"probe", h, "--json"}} {
				assertFail(t, f.cenci(env, append([]string{"runs"}, args...)...), 1)
			}
			if f.probed() != "" {
				t.Errorf("a failed store probed %q", f.probed())
			}
		})
	}
}

func TestRuns_HelpPrintsToStdoutAndExitsZero(t *testing.T) {
	f := newRunsFixture(t, false)
	for _, args := range [][]string{{"-h"}, {"--help"}, {"ls", "-h"}, {"ls", "--help"}, {"inspect", "--help"}, {"probe", "-h"}, {"stop", "-h"}} {
		res := f.runs(args...)
		if res.code != 0 || !strings.Contains(res.stdout, "usage") || res.stderr != "" {
			t.Errorf("runs %v = %+v, want usage on stdout, exit 0", args, res)
		}
	}
}

// Inside a sandbox `stop` refuses a handle that would otherwise be verified and
// stopped: only the host gate can explain exit 1, so the run is the seeded live
// Herdr run and its handle comes from `ls`. Nothing is probed or killed.
func TestRuns_StopIsHostOnlyEvenForAVerifiedRun(t *testing.T) {
	f := newRunsFixture(t, true)
	h := f.handle()
	before := f.records()
	for _, args := range [][]string{{"stop", h}, {"stop", h, "--json"}} {
		res := f.cenci([]string{"CENCI_SANDBOX=1"}, append([]string{"runs"}, args...)...)
		assertFail(t, res, 1)
		if !strings.Contains(res.stderr, "cenci runs is host-only") {
			t.Errorf("runs %v stderr = %q, want the host-only reason", args, res.stderr)
		}
	}
	if f.probed() != "" {
		t.Errorf("a sandbox refusal probed or killed: %q", f.probed())
	}
	f.assertUntouched(before)
	if res := f.runs("stop", h); res.code != 0 || len(f.logLines(" kill ")) != 1 {
		t.Errorf("the same handle on the host = %+v, kill calls %q; want a verified stop, so the refusal above was the gate", res, f.logLines(" kill "))
	}
}

// A handle that no longer names a run (its generation was rewritten after the
// listing) is refused with one stderr line before anything is probed, and
// nothing is killed or closed.
func TestRuns_StopRefusesAHandleWhoseGenerationChangedAfterListing(t *testing.T) {
	f := newRunsFixture(t, true)
	h := f.handle()
	f.rewriteGeneration()
	before := f.records()
	assertFail(t, f.runs("stop", h), 1)
	assertFail(t, f.runs("stop", h, "--json"), 1)
	if f.probed() != "" {
		t.Errorf("a stale handle probed or killed: %q", f.probed())
	}
	f.assertUntouched(before)
}

func TestRuns_StopUsageErrorsExitTwoWithOneLineAndProbeNothing(t *testing.T) {
	f := newRunsFixture(t, true)
	h := runsUnknownHandle
	for name, args := range map[string][]string{
		"unknown flag": {"stop", "--bogus", h}, "no handle": {"stop"}, "json only": {"stop", "--json"}, "extra argument": {"stop", h, h},
		"malformed handle": {"stop", "XYZ"}, "uppercase handle": {"stop", "0123456789ABCDEF"}, "short handle": {"stop", "0123"},
	} {
		t.Run(name, func(t *testing.T) {
			assertFail(t, f.runs(args...), 2)
			if f.probed() != "" {
				t.Errorf("probed %q", f.probed())
			}
		})
	}
}

// A verified run gets exactly one kill, on the Core every read used, and its
// record, the ledger and the container runtimes are left alone.
func TestRuns_StopKillsAVerifiedRunOnceOnTheVerifiedSocket(t *testing.T) {
	f := newRunsFixture(t, true)
	h := f.handle()
	before := f.records()
	res := f.runs("stop", h)
	if res.code != 0 || res.stderr != "" || !strings.HasPrefix(res.stdout, "stopped: ") || strings.Count(res.stdout, "\n") != 1 {
		t.Errorf("stop = %+v, want one stopped line and exit 0", res)
	}
	if got, want := f.logLines(" kill "), []string{"HC_SOCKET=" + f.sock + " kill " + runsAddress}; !slices.Equal(got, want) {
		t.Errorf("kill calls = %q, want %q", got, want)
	}
	gets := f.logLines(" get ")
	if len(gets) == 0 {
		t.Error("Core was never asked about the terminal before the kill")
	}
	for _, g := range gets {
		if !strings.HasPrefix(g, "HC_SOCKET="+f.sock+" get "+runsAddress+" ") {
			t.Errorf("read %q was not pinned to the socket the kill used", g)
		}
	}
	f.assertUntouched(before)
}

// The built binary's stdout is /dev/full, so every write fails. The exit stays 1
// (the caller got no output), and the one stderr line says whether the run was
// stopped anyway, because a caller must not retry or assume a stop that happened.
func TestRuns_StopOutputWriteFailureSaysWhetherTheRunWasStopped(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no /dev/full to write to: %v", err)
	}
	defer func() { _ = full.Close() }()
	f := newRunsFixture(t, true)
	hHerdr, hTmux := f.handle(), f.handleOf("implement")
	for _, tc := range []struct{ name, handle, want string }{
		{"stopped", hHerdr, "cenci runs stop: the run was stopped but the output could not be written\n"},
		{"refused", hTmux, "cenci runs stop: the output could not be written\n"},
	} {
		for _, mode := range []string{"text", "--json"} {
			t.Run(tc.name+" "+mode, func(t *testing.T) {
				args := []string{"runs", "stop", tc.handle}
				if mode == "--json" {
					args = append(args, mode)
				}
				cmd := f.command(nil, args...)
				var errb bytes.Buffer
				cmd.Stdout, cmd.Stderr = full, &errb
				var exit *exec.ExitError
				if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 || errb.String() != tc.want {
					t.Errorf("stop with a failing stdout = %v, stderr %q; want exit 1 and stderr %q", err, errb.String(), tc.want)
				}
			})
		}
	}
}

// Every outcome renders the same three keys and no secret, store internal or
// socket; only a verified run is stopped, and only it exits 0.
func TestRuns_StopOutcomesAndJSONKeys(t *testing.T) {
	f := newRunsFixture(t, true)
	hHerdr, hTmux := f.handle(), f.handleOf("implement")
	before := f.records()
	forbidden := []string{runsSecret, runsLaunchID, runsGen, runsTmuxLaunch, runsTmuxGen, runsContainer, f.dir, f.state, f.sock}
	check := func(h, outcome string, code int) {
		t.Helper()
		res := f.runs("stop", h, "--json")
		var out map[string]string
		if err := json.Unmarshal([]byte(res.stdout), &out); err != nil || res.code != code || res.stderr != "" ||
			!slices.Equal(keysOf(t, res.stdout), []string{"handle", "outcome", "reason"}) || out["handle"] != h || out["outcome"] != outcome || out["reason"] == "" {
			t.Errorf("stop --json = %+v, want exit %d, outcome %q and keys handle, outcome, reason", res, code, outcome)
		}
		for _, v := range forbidden {
			if strings.Contains(res.stdout, v) || strings.Contains(res.stderr, v) {
				t.Errorf("stop rendered %q:\nstdout %q\nstderr %q", v, res.stdout, res.stderr)
			}
		}
	}
	check(hHerdr, "stopped", 0)
	check(hTmux, "refused", 1)
	f.core("exit 1")
	check(hHerdr, "unknown", 1)
	if got := f.logLines(" kill "); len(got) != 1 {
		t.Errorf("kill calls = %q, want exactly the verified run's", got)
	}
	f.assertUntouched(before)
}
