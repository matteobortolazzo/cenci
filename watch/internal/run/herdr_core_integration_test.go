package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

// coreRun is one finished herdr-core call.
type coreRun struct {
	stdout, stderr string
	code           int
}

// isolatedCore is the pinned herdr-core running in its own throwaway home, reached
// through the process environment (herdr.Probe and herdr.SpaceOf resolve
// "herdr-core" on PATH), which is why a test that uses one never runs in parallel.
type isolatedCore struct {
	t        *testing.T
	dir, bin string
}

// startIsolatedCore starts the Core named by CENCI_TEST_HERDR_CORE, or skips. CI
// supplies the pinned Core executable (the Herdr step of watch-ci.yml), exactly
// like TestHerdrContainer.
func startIsolatedCore(t *testing.T) *isolatedCore {
	t.Helper()
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	// Linux Unix sockets have a short path limit, so the isolated Core lives under
	// /tmp, not t.TempDir().
	dir, err := os.MkdirTemp("/tmp", "cenci-hc-")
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
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for k, v := range map[string]string{
		"HOME": dir, "XDG_DATA_HOME": dir + "/data", "XDG_STATE_HOME": dir + "/state",
		"XDG_CONFIG_HOME": dir + "/config", "XDG_RUNTIME_DIR": dir, "XDG_CACHE_HOME": dir + "/cache",
		// An inherited socket takes precedence over the isolated session,
		// including for restart and the cleanup stop.
		"HC_SOCKET": "", "HC_SESSION": "test", "HC_TEST_ISOLATED": "1", "SHELL": "/bin/sh", "TERM": "xterm-256color",
		"HC_TERMINAL_ID": "", "HC_TERMINAL_SOCKET": "", "TMUX": "", "TMUX_PANE": "",
	} {
		t.Setenv(k, v)
	}
	c := &isolatedCore{t: t, dir: dir, bin: bin}
	t.Logf("herdr-core --version: %s", c.mustRun("--version"))
	c.mustRun("server", "start")
	t.Cleanup(func() { c.run("server", "stop") })
	return c
}

func (c *isolatedCore) run(args ...string) coreRun {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(c.bin, "herdr-core"), args...)
	var stdout, stderr bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = c.dir, &stdout, &stderr, time.Second
	var res coreRun
	var exitErr *exec.ExitError
	switch err := cmd.Run(); {
	case err == nil:
	case errors.As(err, &exitErr):
		res.code = exitErr.ExitCode()
	default:
		c.t.Fatalf("herdr-core %s: %v", args[0], err)
	}
	res.stdout, res.stderr = strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
	return res
}

func (c *isolatedCore) mustRun(args ...string) string {
	c.t.Helper()
	res := c.run(args...)
	if res.code != 0 {
		c.t.Fatalf("herdr-core %s = exit %d, stderr %q", args[0], res.code, res.stderr)
	}
	return res.stdout
}

// #1669: the real herdr-core is asked for the same --name twice, with the exact
// argv a Remote Control launch builds. Core documents --name as "unique among live
// terminals"; this records what the pinned binary does, and what herdr.Probe
// reports for a live, a missing and a finished terminal.
func TestHerdrCoreDuplicateRefineName(t *testing.T) {
	c := startIsolatedCore(t)
	dir, run, mustRun := c.dir, c.run, c.mustRun

	const name = "42-refine"
	launch := func(launchID string) coreRun {
		t.Helper()
		return run(herdrArgs(dir, name, "", "", launchID, herdrLabels{}, []string{"sleep", "600"})...)
	}

	first := launch("0123456789abcdef0123456789abcdef")
	if first.code != 0 {
		t.Fatalf("first run = exit %d, stderr %q; want exit 0", first.code, first.stderr)
	}
	var receipt struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal([]byte(first.stdout), &receipt); err != nil || !herdrLocalAddress.MatchString(receipt.Address) {
		t.Fatalf("first run receipt = %q, want a JSON object with a terminal address", first.stdout)
	}

	// Core documents --name as unique among live terminals, so a second run for the
	// same name is expected to be refused. The exact stderr text is deliberately not
	// pinned: launchHerdr never matches it (herdr.Probe finds the cause), and the
	// observed text is logged here so CI's -v output records it for the docs.
	second := launch("fedcba9876543210fedcba9876543210")
	t.Logf("second run with the same name: exit %d, stdout %q, stderr %q", second.code, second.stdout, second.stderr)
	// A positive exit is what launchHerdr treats as a refusal; a timeout or a signal
	// kill (code -1) is not proof that Core refused the name.
	if second.code <= 0 {
		t.Fatalf("second run = exit %d, stdout %q; want a positive exit from Core refusing a name a live terminal holds", second.code, second.stdout)
	}

	if got := herdr.Probe(context.Background(), name); got != herdr.Present {
		t.Errorf("Probe(%q) = %v with a live terminal holding it, want present", name, got)
	}
	if got := herdr.Probe(context.Background(), "41-refine"); got != herdr.Absent {
		t.Errorf("Probe(41-refine) = %v, want absent", got)
	}

	mustRun("kill", receipt.Address)
	deadline := time.Now().Add(10 * time.Second)
	for {
		res := run("get", receipt.Address, "--json")
		var term struct {
			State string `json:"state"`
		}
		// Done only on the two outcomes the repository already relies on: the
		// terminal reads "finished" (TestHerdrContainer) or Core reports it gone
		// (exit 3, the not_found contract herdr.Probe uses). Any other reply, an
		// unreachable Core (exit 9) included, keeps polling and ends at the deadline.
		if res.code == 3 || (res.code == 0 && json.Unmarshal([]byte(res.stdout), &term) == nil && term.State == "finished") {
			t.Logf("after kill: get %s = exit %d, stdout %q", receipt.Address, res.code, res.stdout)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("terminal %s is still live 10s after kill: %s", receipt.Address, res.stdout)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// What Probe says about a finished, unremoved terminal is not asserted: it is
	// unknown until CI's output shows it, and the dead-reserver classifier in
	// internal/refinerun treats anything other than absent as unknown.
	t.Logf("Probe(%q) for the finished terminal = %v", name, herdr.Probe(context.Background(), name))

	third := launch("00112233445566778899aabbccddeeff")
	if third.code != 0 {
		t.Errorf("third run = exit %d, stderr %q; want exit 0 once the first terminal is no longer live", third.code, third.stderr)
	}
}

// #1778: against the real pinned herdr-core, a terminal started with the exact
// argv a launch from an app terminal builds (--label herdr.space=<id>) is read back
// by the lookup `cenci run` makes, and the resolved launch carries that id. This
// also records the `get --json` shape the lookup parses: `labels` is an object of
// string values.
func TestHerdrCoreSpaceLabel(t *testing.T) {
	c := startIsolatedCore(t)
	const space = "s3"

	// The terminal an app would own: labelled with its space and tab.
	app := c.mustRun("--json", "run", "--bg", "--no-parent", "--cwd", c.dir,
		"--label", "herdr.space="+space, "--label", "herdr.tab=tab4", "--", "sleep", "600")
	var appReceipt struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal([]byte(app), &appReceipt); err != nil || !herdrLocalAddress.MatchString(appReceipt.Address) {
		t.Fatalf("app terminal receipt = %q, want a JSON object with a terminal address", app)
	}
	got := c.mustRun("get", appReceipt.Address, "--json")
	t.Logf("get %s --json = %s", appReceipt.Address, got)
	var record struct {
		Labels map[string]string `json:"labels"`
	}
	if err := json.Unmarshal([]byte(got), &record); err != nil || record.Labels["herdr.space"] != space {
		t.Fatalf("get reply labels = %v (err %v), want the object form carrying herdr.space=%s", record.Labels, err, space)
	}

	if id, ok := herdr.SpaceOf(context.Background(), appReceipt.Address); !ok || id != space {
		t.Fatalf("SpaceOf(%s) = (%q, %v), want (%q, true)", appReceipt.Address, id, ok, space)
	}

	// A terminal without the label has no space.
	plain := c.mustRun("--json", "run", "--bg", "--no-parent", "--cwd", c.dir, "--label", "cenci=7-refine", "--", "sleep", "600")
	var plainReceipt struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal([]byte(plain), &plainReceipt); err != nil {
		t.Fatalf("plain terminal receipt = %q: %v", plain, err)
	}
	if id, ok := herdr.SpaceOf(context.Background(), plainReceipt.Address); ok {
		t.Errorf("SpaceOf(%s) = (%q, true) for a terminal without the label, want no space", plainReceipt.Address, id)
	}

	// A numbered run carries both the app space and the launch directory's
	// repository digest. Keep a harmless client running while Core is queried.
	socket := herdr.Endpoint()
	if !strings.HasPrefix(socket, c.dir+"/") {
		t.Fatalf("expected the disposable Core socket, got %q", socket)
	}
	t.Setenv("HC_SOCKET", socket)
	t.Setenv("HC_TERMINAL_SOCKET", socket)
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("HC_TERMINAL_ID", appReceipt.Address)
	exectest.WriteExecutable(t, filepath.Join(c.bin, "cenci"), "#!/bin/sh\nexec sleep 600\n")
	repo := rcRepo(t, "checkout", "git@github.com:Acme/Widgets.git")
	const digest = "d782c874402305a00adcd10a58001c70"
	var out bytes.Buffer
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Backend, opts.Dir, opts.DryRun, opts.Out = "refine", "42", "herdr", repo, true, &out
	if err := Run(opts, &mockCtrl{session: "work"}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if want := "--label cenci=" + rcHerdrRefineTerminal + " --label herdr.space=" + space + " --label cenci.repo=" + digest + " --label cenci.agent=claude --"; !strings.Contains(out.String(), want) {
		t.Errorf("dry run = %q, want it to contain %q", out.String(), want)
	}

	// A numbered built-in launch is tracked (#1800): it needs a sandbox placement
	// resolver, and its ledger and run record go to a test-owned state directory.
	// The placement is a valid but fictional container: the launch only records it.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	opts.Refine.Placement = func(string, string) (string, string, error) { return rcContainer, "docker", nil }
	// Stand in for Desktop at the point where the launch has an address.
	// Core itself owns the layout document, version checks and live terminal.
	opts.Refine.Store = refinerun.New(refinerun.Dir(), refinerun.Options{Seams: refinerun.Seams{
		Terminal: func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
			c.desktopDoc("doc.set", map[string]any{"name": "herdr-app", "version": 0,
				"value": json.RawMessage(strings.ReplaceAll(tabLayout, "t1a2", address))})
			return herdr.Inspect(ctx, address)
		},
	}})

	out.Reset()
	opts.DryRun = false
	if err := Run(opts, &mockCtrl{session: "work"}); err != nil {
		t.Fatalf("launch: %v", err)
	}
	address := strings.TrimSpace(out.String())
	if !herdrLocalAddress.MatchString(address) {
		t.Fatalf("launch output = %q, want a terminal address", address)
	}
	if id, ok := herdr.SpaceOf(context.Background(), address); !ok || id != space {
		t.Errorf("SpaceOf(%s) of the launched terminal = (%q, %v), want (%q, true)", address, id, ok, space)
	}
	got = c.mustRun("get", address, "--json")
	record.Labels = nil
	if err := json.Unmarshal([]byte(got), &record); err != nil || record.Labels["cenci"] != rcHerdrRefineTerminal ||
		record.Labels["cenci.repo"] != digest || record.Labels["cenci.agent"] != "claude" {
		t.Errorf("launched terminal labels = %v (err %v), want the repo-scoped terminal name %s, repository and agent", record.Labels, err, rcHerdrRefineTerminal)
	}
	layout := c.desktopDoc("doc.get", map[string]any{"name": "herdr-app"})
	want := strings.ReplaceAll(tabLayout, "t1a2", address)
	checkTabLayout(t, layout, strings.Replace(want, `"name":""`, `"name":"42-refine"`, 1))
}

func (c *isolatedCore) desktopDoc(method string, params map[string]any) string {
	c.t.Helper()
	conn, err := net.DialTimeout("unix", herdr.Endpoint(), time.Second)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		c.t.Fatal(err)
	}
	enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
	for id, call := range []string{"hello", method} {
		args := params
		if call == "hello" {
			args = map[string]any{"generation": 1}
		}
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": call, "params": args}); err != nil {
			c.t.Fatal(err)
		}
		var reply struct {
			Result struct{ Value json.RawMessage }
			Error  json.RawMessage
		}
		if err := dec.Decode(&reply); err != nil || reply.Error != nil {
			c.t.Fatalf("%s: %v, RPC error %s", call, err, reply.Error)
		}
		if call == method {
			return string(reply.Result.Value)
		}
	}
	return ""
}

// coreTerminal is the part of a `get --json` reply these tests read.
type coreTerminal struct {
	Name  string `json:"name"`
	Pid   int    `json:"pid"`
	State string `json:"state"`
}

// liveTerminalsNamed counts the live terminals Core lists under name: `ls --json`,
// then one `get` per listed address.
func (c *isolatedCore) liveTerminalsNamed(name string) int {
	c.t.Helper()
	var list struct {
		Terminals []struct {
			Address string `json:"address"`
		} `json:"terminals"`
	}
	if err := json.Unmarshal([]byte(c.mustRun("ls", "--json")), &list); err != nil {
		c.t.Fatalf("ls --json: %v", err)
	}
	n := 0
	for _, term := range list.Terminals {
		var got coreTerminal
		if res := c.run("get", term.Address, "--json"); res.code == 0 && json.Unmarshal([]byte(res.stdout), &got) == nil && got.Name == name && got.State == "live" {
			n++
		}
	}
	return n
}

// #1743: against the pinned real Core, an ordinary host refine launch (no Remote
// Control; the agent is a fake `claude` that sleeps) is found by a repeat call, which
// reports it active on the same address. After a Core restart at most one live
// terminal carries the run's name, and no call reports launched while the first
// launch's process is alive. The test only checks these invariants, which hold
// whether or not Core's terminals survive its restart.
func TestHerdrCoreReopenOrdinaryRefine(t *testing.T) {
	c := startIsolatedCore(t)
	exectest.WriteExecutable(t, filepath.Join(c.bin, "claude"), "#!/bin/sh\nexec sleep 600\n")
	repo := rcRepo(t, "checkout", "git@github.com:Acme/Widgets.git")
	opts := noConfigOpts(t)
	opts.Workflow, opts.Ticket, opts.Backend, opts.Dir, opts.Out = "refine", "42", "herdr", repo, io.Discard
	opts.SandboxSet, opts.Sandbox = true, false
	// A test-owned store and ledger, and a relaunch after a restart never asks gh.
	opts.Refine.Store = refinerun.New(filepath.Join(t.TempDir(), "cenci", "refine-runs"), refinerun.Options{})
	opts.Refine.Ledger = &fakeLedger{}
	opts.Refine.Outcomes = func(context.Context, ticketstate.Repo, int) ticketstate.OutcomeResult {
		return ticketstate.OutcomeResult{Outcome: ticketstate.OutcomeOpen}
	}
	call := func() RemoteResult {
		t.Helper()
		res, err := RunResult(opts, &mockCtrl{session: "work"})
		if err != nil {
			t.Fatalf("RunResult: %v", err)
		}
		return res
	}
	// poll repeats a call until done accepts its result or 30s pass. A repeat right
	// after the launch can read unknown until the launcher shell has exec'd the agent
	// with the launch ID in its environment, and Core can take a moment after a
	// restart, so neither is read once.
	poll := func(check func(RemoteResult), done func(RemoteResult) bool) RemoteResult {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			res := call()
			check(res)
			if done(res) || time.Now().After(deadline) {
				return res
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	first := call()
	requireState(t, first, StateLaunched)
	if !herdrLocalAddress.MatchString(first.Terminal.Address) || first.RequestedBy != RequestedByNone {
		t.Fatalf("first launch = %+v, want a terminal address and requestedBy none", first)
	}
	var term coreTerminal
	if err := json.Unmarshal([]byte(c.mustRun("get", first.Terminal.Address, "--json")), &term); err != nil || term.Pid <= 0 {
		t.Fatalf("get %s: pid %d (err %v), want the launch process", first.Terminal.Address, term.Pid, err)
	}
	start, alive := capacity.ProbeProcess(term.Pid)
	if !alive {
		t.Fatalf("the launch process %d is not alive", term.Pid)
	}
	stillAlive := func() bool { return !capacity.ProcessGone(capacity.ProbeProcess, term.Pid, start) }
	neverRelaunchedWhileAlive := func(res RemoteResult) {
		t.Helper()
		if res.State == StateLaunched && stillAlive() {
			t.Fatalf("a call launched %+v while the first launch's process %d is alive", res, term.Pid)
		}
	}

	again := poll(neverRelaunchedWhileAlive, func(res RemoteResult) bool { return res.State == StateActive })
	requireState(t, again, StateActive)
	if again.Terminal.Address != first.Terminal.Address || again.LaunchID != first.LaunchID || again.Verdict.String() != "verified" {
		t.Errorf("repeat = %+v, want the first run's address %s and launch ID, verified", again, first.Terminal.Address)
	}

	c.mustRun("server", "stop")
	c.mustRun("server", "start")
	after := poll(neverRelaunchedWhileAlive, func(res RemoteResult) bool { return res.State != StateUnknown })
	t.Logf("after the restart: state %v (%s), verdict %v, first launch process alive: %v", after.State, after.Reason, after.Verdict, stillAlive())
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n > 1 {
		t.Errorf("live terminals named %s = %d after the restart, want at most one", rcHerdrRefineTerminal, n)
	}
	if stillAlive() {
		_ = syscall.Kill(term.Pid, syscall.SIGKILL)
	}
}
