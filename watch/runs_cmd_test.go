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
// herdr-core/tmux/docker/podman, and a helper process standing in for the Herdr
// terminal process.
type runsFixture struct {
	t                    *testing.T
	state, dir, bin, log string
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
	f := &runsFixture{t: t, state: filepath.Join(root, "state"), bin: filepath.Join(root, "bin"), log: filepath.Join(root, "core.log")}
	f.dir = filepath.Join(f.state, "cenci", "refine-runs")
	for _, d := range []string{f.state, f.bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"tmux", "docker", "podman"} {
		f.script(name, "exit 1")
	}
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

// core installs a herdr-core stub that logs every call, then runs body.
func (f *runsFixture) core(body string) { f.script("herdr-core", `echo "$*" >> '`+f.log+"'\n"+body) }

func (f *runsFixture) probed() string {
	data, _ := os.ReadFile(f.log)
	return string(data)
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
	f.core(fmt.Sprintf(`printf '%%s' '{"address":%q,"name":"42-refine","pid":%d,"created_ms":%d,"state":"live","title":%q,"status":%q,"labels":{"cenci":%q}}'`,
		runsAddress, pid, runsCreatedMs, runsSecret, runsSecret, runsSecret))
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

// cenci runs the built binary under the fixture's environment; env entries win.
func (f *runsFixture) cenci(env []string, args ...string) cliResult {
	f.t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = append(os.Environ(), "XDG_STATE_HOME="+f.state, "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GH_TOKEN="+runsSecret, "CENCI_CUSTOM_VALUE="+runsSecret, "CENCI_SANDBOX=")
	cmd.Env = append(cmd.Env, env...)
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
func (f *runsFixture) handle() string {
	f.t.Helper()
	for _, r := range decodeRows(f.t, f.runs("ls", "--json").stdout) {
		if r.Workflow == "refine" && r.Handle != nil {
			_ = os.Remove(f.log)
			return *r.Handle
		}
	}
	f.t.Fatal("no refine row with a handle")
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
	for _, args := range [][]string{{"-h"}, {"--help"}, {"ls", "-h"}, {"ls", "--help"}, {"inspect", "--help"}, {"probe", "-h"}} {
		res := f.runs(args...)
		if res.code != 0 || !strings.Contains(res.stdout, "usage") || res.stderr != "" {
			t.Errorf("runs %v = %+v, want usage on stdout, exit 0", args, res)
		}
	}
}
