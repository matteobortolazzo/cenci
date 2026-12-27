package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	res.code = exitCodeOf(c.t, "herdr-core "+args[0], cmd.Run())
	res.stdout, res.stderr = strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
	return res
}

// exitCodeOf is the exit code of the command what whose Run returned err. Any
// other failure ends the test.
func exitCodeOf(t *testing.T, what string, err error) int {
	t.Helper()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	case err != nil:
		t.Fatalf("%s: %v", what, err)
	}
	return 0
}

// buildCenci builds the cenci binary into a temporary directory.
func buildCenci(t *testing.T) string {
	t.Helper()
	cenci := filepath.Join(t.TempDir(), "cenci")
	if out, err := exec.Command("go", "build", "-o", cenci, "github.com/matteobortolazzo/cenci/watch/v2").CombinedOutput(); err != nil {
		t.Fatalf("building cenci: %v\n%s", err, out)
	}
	return cenci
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
	desktop := func(address string) {
		c.desktopDoc("doc.set", map[string]any{"name": "herdr-app", "version": 0,
			"value": json.RawMessage(strings.ReplaceAll(tabLayout, "t1a2", address))})
	}
	// Confirm reads through the endpoint the launch recorded, so both reads are
	// wrapped.
	opts.Refine.Store = refinerun.New(refinerun.Dir(), refinerun.Options{Seams: refinerun.Seams{
		Terminal: func(ctx context.Context, address string) (herdr.Terminal, herdr.Result) {
			desktop(address)
			return herdr.Inspect(ctx, address)
		},
		TerminalAt: func(ctx context.Context, socket, address string) (herdr.Terminal, herdr.Result) {
			desktop(address)
			return herdr.InspectAt(ctx, socket, address)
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
	Name      string         `json:"name"`
	Pid       int            `json:"pid"`
	State     string         `json:"state"`
	CreatedMs int64          `json:"created_ms"`
	Status    map[string]any `json:"status"` // nil when Core holds none
}

// terminal is Core's view of address; ok is false for any reply that is not one.
func (c *isolatedCore) terminal(address string) (got coreTerminal, ok bool) {
	c.t.Helper()
	res := c.run("get", address, "--json")
	ok = res.code == 0 && json.Unmarshal([]byte(res.stdout), &got) == nil
	return got, ok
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
		if got, ok := c.terminal(term.Address); ok && got.Name == name && got.State == "live" {
			n++
		}
	}
	return n
}

// #1743: against the pinned real Core, an ordinary host refine launch (no Remote
// Control; the agent is a fake `claude` that waits) is found by a repeat call, which
// reports it active on the same address. Once that terminal is killed, and again once
// the next run's program exits by itself, a repeat launches a new run although Core
// still lists the finished one (#2028). After a Core restart at most one live terminal
// carries the run's name, and no call reports launched while the latest launch's
// process is alive. The restart part only checks these invariants, which hold whether
// or not Core's terminals survive it.
func TestHerdrCoreReopenOrdinaryRefine(t *testing.T) {
	c := startIsolatedCore(t)
	// The fake agent exits by itself once exitNow appears, and consumes it so the
	// next launch waits again. It also ends when the test directory is removed.
	exitNow := filepath.Join(c.dir, "exit-now")
	exectest.WriteExecutable(t, filepath.Join(c.bin, "claude"),
		"#!/bin/sh\nwhile [ -d '"+c.dir+"' ] && [ ! -e '"+exitNow+"' ]; do sleep 0.1; done\nrm -f '"+exitNow+"'\n")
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
			t.Fatalf("a call launched %+v while the previous launch's process %d is alive", res, term.Pid)
		}
	}

	again := poll(neverRelaunchedWhileAlive, func(res RemoteResult) bool { return res.State == StateActive })
	requireState(t, again, StateActive)
	if again.Terminal.Address != first.Terminal.Address || again.LaunchID != first.LaunchID || again.Verdict.String() != "verified" {
		t.Errorf("repeat = %+v, want the first run's address %s and launch ID, verified", again, first.Terminal.Address)
	}

	// #2028: a finished terminal stays listed, and the next run needs no
	// `herdr-core rm`. relaunch ends the previous run with end, expects a new run
	// and then follows that run's process.
	relaunch := func(previous RemoteResult, end func()) RemoteResult {
		t.Helper()
		end()
		next := poll(neverRelaunchedWhileAlive, func(res RemoteResult) bool { return res.State == StateLaunched })
		reply := c.mustRun("get", previous.Terminal.Address, "--json")
		t.Logf("get %s --json after its run ended = %s", previous.Terminal.Address, reply)
		requireState(t, next, StateLaunched)
		if next.Previous != PreviousFinished || next.LaunchID == previous.LaunchID {
			t.Errorf("relaunch = %+v, want previous finished and a new launch ID", next)
		}
		var kept coreTerminal
		if err := json.Unmarshal([]byte(reply), &kept); err != nil || kept.State != "finished" || kept.Pid != term.Pid {
			t.Errorf("get %s: state %q, pid %d (err %v), want it still listed as finished with pid %d", previous.Terminal.Address, kept.State, kept.Pid, err, term.Pid)
		}
		if err := json.Unmarshal([]byte(c.mustRun("get", next.Terminal.Address, "--json")), &term); err != nil || term.Pid <= 0 {
			t.Fatalf("get %s: pid %d (err %v), want the launch process", next.Terminal.Address, term.Pid, err)
		}
		if start, alive = capacity.ProbeProcess(term.Pid); !alive {
			t.Fatalf("the launch process %d is not alive", term.Pid)
		}
		return next
	}
	second := relaunch(first, func() { c.mustRun("kill", first.Terminal.Address) })
	// The second run's program exits by itself. The restart and the cleanup follow
	// the third run's process.
	relaunch(second, func() {
		if err := os.WriteFile(exitNow, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	})

	c.mustRun("server", "stop")
	c.mustRun("server", "start")
	after := poll(neverRelaunchedWhileAlive, func(res RemoteResult) bool { return res.State != StateUnknown })
	t.Logf("after the restart: state %v (%s), verdict %v, latest launch process alive: %v", after.State, after.Reason, after.Verdict, stillAlive())
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n > 1 {
		t.Errorf("live terminals named %s = %d after the restart, want at most one", rcHerdrRefineTerminal, n)
	}
	if stillAlive() {
		_ = syscall.Kill(term.Pid, syscall.SIGKILL)
	}
}

// --- #1802: `cenci run` on Core with no tmux ----------------------------------
//
// These tests run the built binary with no --backend, so the default, the legacy
// check and the real controller all take part, as they do for a user.

// agentReady is what the fake agent prints once it runs.
const agentReady = "cenci-agent-ready"

// coreOnly is an isolated pinned Core and a checkout whose issue 42 a host
// `cenci run refine` launches on it. The agent is a fake `claude` that runs until
// the file exit appears.
type coreOnly struct {
	*isolatedCore
	cenci, repo, exit string
}

// coreOnlyResult is what these tests read of the `--json` object.
type coreOnlyResult struct {
	State    string  `json:"state"`
	Previous string  `json:"previous"`
	LaunchID string  `json:"launchId"`
	Verdict  string  `json:"verdict"`
	Recovery *string `json:"recovery"`
	Terminal struct {
		Backend string `json:"backend"`
		Name    string `json:"name"`
		Address string `json:"address"`
	} `json:"terminal"`
}

// newCoreOnly skips without CENCI_TEST_HERDR_CORE. CENCI_TEST_REQUIRE_NO_TMUX=1,
// which CI sets, turns that skip and a tmux on PATH into failures.
func newCoreOnly(t *testing.T) *coreOnly {
	t.Helper()
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if os.Getenv("CENCI_TEST_REQUIRE_NO_TMUX") == "1" {
		if core == "" {
			t.Fatal("CENCI_TEST_REQUIRE_NO_TMUX=1 needs CENCI_TEST_HERDR_CORE")
		}
		if path, err := exec.LookPath("tmux"); err == nil {
			t.Fatalf("CENCI_TEST_REQUIRE_NO_TMUX=1 but tmux is on PATH at %s", path)
		}
	}
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	// Built before the Core moves HOME, so the Go build cache is still found.
	cenci := buildCenci(t)
	// The Core server, and so every program it starts, inherits these.
	for _, name := range []string{
		"CENCI_ATTENDED", "CENCI_ATTENDED_ORIGIN", "CENCI_LAUNCH_ID", "CENCI_RUN_LAUNCH_ID", "CENCI_TMUX_SOCKET",
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST",
	} {
		t.Setenv(name, "")
	}
	// No daemon is started for the launch.
	t.Setenv("CENCI_SANDBOX", "1")
	c := &coreOnly{isolatedCore: startIsolatedCore(t), cenci: cenci}
	t.Setenv("GH_CONFIG_DIR", filepath.Join(c.dir, "gh"))
	sockets := filepath.Join(c.dir, "sock")
	if err := os.Mkdir(sockets, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CENCI_SOCKET_DIR", sockets)
	c.exit = filepath.Join(c.dir, "agent-exit")
	exectest.WriteExecutable(t, filepath.Join(c.bin, "claude"),
		"#!/bin/sh\necho "+agentReady+"\nwhile [ ! -e '"+c.exit+"' ]; do sleep 0.1; done\n")
	// The one gh call: issue 42 is still open after its run finished.
	exectest.WriteExecutable(t, filepath.Join(c.bin, "gh"), "#!/bin/sh\n"+
		`echo '{"data":{"repository":{"defaultBranchRef":{"name":"main"},"n42":{"__typename":"Issue","state":"OPEN",`+
		`"timelineItems":{"nodes":[]},"closedByPullRequestsReferences":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}'`+"\n")
	c.repo = rcRepo(t, "checkout", "git@github.com:Acme/Widgets.git")
	return c
}

// call is one `cenci run refine 42` on the host.
func (c *coreOnly) call() coreOnlyResult {
	c.t.Helper()
	return c.callRun("refine", "42")
}

// callRun is one `cenci run <workflow> <number> [flags]` on the host. It exits 1
// exactly when the state is unknown.
func (c *coreOnly) callRun(workflow, number string, flags ...string) coreOnlyResult {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.cenci, append([]string{"run", workflow, number, "--no-sandbox", "--json"}, flags...)...)
	var stdout, stderr bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = c.repo, &stdout, &stderr, time.Second
	code := exitCodeOf(c.t, "cenci run", cmd.Run())
	var res coreOnlyResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		c.t.Fatalf("cenci run = exit %d, stdout %q (%v), stderr %q; want one JSON result", code, stdout.String(), err, stderr.String())
	}
	want := 0
	if res.State == "unknown" {
		want = 1
	}
	if code != want {
		c.t.Fatalf("cenci run = exit %d with state %q, stderr %q; want exit %d", code, res.State, stderr.String(), want)
	}
	return res
}

// waitFor polls done for up to 30s.
func (c *coreOnly) waitFor(what string, done func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// launch starts the run and waits until a repeat call reports it active. It
// returns the first result, Core's view of its terminal and a probe for whether
// the launched process is gone.
func (c *coreOnly) launch() (first coreOnlyResult, term coreTerminal, gone func() bool) {
	c.t.Helper()
	first = c.call()
	if first.State != "launched" || first.Previous != PreviousNone || first.Terminal.Backend != "herdr" ||
		first.Terminal.Name != rcHerdrRefineTerminal || !herdrLocalAddress.MatchString(first.Terminal.Address) {
		c.t.Fatalf("first call = %+v, want a launched Herdr terminal named %s", first, rcHerdrRefineTerminal)
	}
	term, ok := c.terminal(first.Terminal.Address)
	if !ok || term.Pid <= 0 || term.State != "live" {
		c.t.Fatalf("get %s = %+v (ok %v), want the live launch process", first.Terminal.Address, term, ok)
	}
	start, alive := capacity.ProbeProcess(term.Pid)
	if !alive {
		c.t.Fatalf("the launch process %d is not alive", term.Pid)
	}
	gone = func() bool { return capacity.ProcessGone(capacity.ProbeProcess, term.Pid, start) }
	// A repeat right after the launch can read unknown until the launcher shell
	// has exec'd the agent with the launch ID in its environment.
	var again coreOnlyResult
	c.waitFor("the run to read active", func() bool {
		again = c.call()
		if again.State == "launched" {
			c.t.Fatalf("a repeat call launched %+v beside the live run", again)
		}
		return again.State == "active"
	})
	c.requireRun(again, first, "active")
	if again.Verdict != "verified" {
		c.t.Fatalf("repeat = %+v, want it verified", again)
	}
	return first, term, gone
}

// requireRun asserts that res reports first's run in state.
func (c *coreOnly) requireRun(res, first coreOnlyResult, state string) {
	c.t.Helper()
	if res.State != state || res.Terminal.Address != first.Terminal.Address || res.LaunchID != first.LaunchID {
		c.t.Fatalf("result = %+v, want state %s of the run at %s with launch ID %s", res, state, first.Terminal.Address, first.LaunchID)
	}
}

// record is the content of the one run record.
func (c *coreOnly) record() string {
	c.t.Helper()
	paths, err := filepath.Glob(filepath.Join(refinerun.Dir(), "*.json"))
	if err != nil || len(paths) != 1 {
		c.t.Fatalf("run records = %v (err %v), want one", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		c.t.Fatal(err)
	}
	return string(data)
}

// requireRelaunch asserts that res launched a new run after first's finished one,
// and that it is the only live terminal of that name.
func (c *coreOnly) requireRelaunch(res, first coreOnlyResult) {
	c.t.Helper()
	if res.State != "launched" || res.Previous != PreviousFinished || res.LaunchID == first.LaunchID {
		c.t.Fatalf("result = %+v, want a new run launched after a finished one", res)
	}
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n != 1 {
		c.t.Errorf("live terminals named %s = %d, want the one relaunch", rcHerdrRefineTerminal, n)
	}
}

// A run whose program exited is never active. Core still lists its finished
// terminal, and with its process gone that proves the exit: the next call launches
// again without a `herdr-core rm` (#2028).
func TestHerdrCoreOnlyProcessExit(t *testing.T) {
	c := newCoreOnly(t)
	first, _, gone := c.launch()
	address := first.Terminal.Address

	if err := os.WriteFile(c.exit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.waitFor("the program to exit and Core to see it", func() bool {
		term, ok := c.terminal(address)
		return gone() && (!ok || term.State != "live")
	})
	if err := os.Remove(c.exit); err != nil {
		t.Fatal(err)
	}
	term, ok := c.terminal(address)
	t.Logf("after the exit: get %s = %+v (ok %v)", address, term, ok)

	c.requireRelaunch(c.call(), first)
}

// A Core that does not answer proves nothing: the run is unknown and its record
// stays, and it is active again once Core answers. `server stop` cannot simulate
// this, because `herdr-core get` restarts a stopped Core. The run is read through
// the endpoint its record stores (#2124), so it is that socket which has to go,
// and another ambient HC_SOCKET changes nothing.
func TestHerdrCoreOnlyUnreachableCore(t *testing.T) {
	c := newCoreOnly(t)
	first, _, _ := c.launch()
	before := c.record()
	var rec struct{ Socket string }
	if err := json.Unmarshal([]byte(before), &rec); err != nil || !strings.HasPrefix(rec.Socket, c.dir+"/") {
		t.Fatalf("record = %s (err %v), want it to store the disposable Core's socket", before, err)
	}
	t.Setenv("HC_SOCKET", filepath.Join(c.dir, "other.sock"))
	c.requireRun(c.call(), first, "active")

	aside := rec.Socket + ".aside"
	if err := os.Rename(rec.Socket, aside); err != nil {
		t.Fatal(err)
	}
	// The server is stopped through its socket, so put it back on every path.
	restored := false
	t.Cleanup(func() {
		if !restored {
			_ = os.Rename(aside, rec.Socket)
		}
	})
	t.Setenv("HC_SOCKET", rec.Socket)
	// 3 is Core's not_found: that would be an answer, not an unreachable Core.
	if got := c.run("get", first.Terminal.Address, "--json"); got.code == 0 || got.code == 3 {
		t.Fatalf("get with a missing socket = exit %d, stdout %q; want Core unreachable", got.code, got.stdout)
	} else {
		t.Logf("get with a missing socket: exit %d, stderr %q", got.code, got.stderr)
	}
	res := c.call()
	c.requireRun(res, first, "unknown")
	if res.Recovery == nil || !strings.Contains(*res.Recovery, rcHerdrRefineTerminal) {
		t.Errorf("recovery = %v, want a line naming the terminal", res.Recovery)
	}
	if c.record() != before {
		t.Error("the run record changed while Core was unreachable")
	}

	if err := os.Rename(aside, rec.Socket); err != nil {
		t.Fatal(err)
	}
	restored = true
	t.Setenv("HC_SOCKET", "")
	c.requireRun(c.call(), first, "active")
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n != 1 {
		t.Errorf("live terminals named %s = %d, want one", rcHerdrRefineTerminal, n)
	}
}

// A tracked launch pins herdr-core to the endpoint it records (#2124). A pinned
// `run` starts a stopped Core, such as after a reboot, so the launch needs no
// `server start`: it runs, keeps its record and reads active on that endpoint.
func TestHerdrCoreOnlyStoppedCore(t *testing.T) {
	c := newCoreOnly(t)
	c.mustRun("server", "stop")
	endpoint := herdr.Endpoint()
	c.waitFor("the server to stop listening", func() bool {
		conn, err := net.DialTimeout("unix", endpoint, time.Second)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})

	c.launch()
	var rec struct{ Socket string }
	if err := json.Unmarshal([]byte(c.record()), &rec); err != nil || rec.Socket != endpoint {
		t.Errorf("record socket = %q (err %v), want the endpoint %q the launch was pinned to", rec.Socket, err, endpoint)
	}
}

// A stopped server leaves a terminal without `keep` finished, and the next get
// restarts Core. When Core still reports the run's pid, that is a proven exit and
// the next call launches again (#2028). Without it nothing is proven: unknown, with
// the record unchanged.
func TestHerdrCoreOnlyServerStop(t *testing.T) {
	c := newCoreOnly(t)
	first, before, gone := c.launch()
	record := c.record()

	c.mustRun("server", "stop")
	var after coreTerminal
	c.waitFor("the terminal to read finished", func() bool {
		var ok bool
		after, ok = c.terminal(first.Terminal.Address)
		return ok && after.State == "finished" && gone()
	})
	res := c.call()
	t.Logf("after the server stop: terminal %+v (was %+v), state %s, previous %s", after, before, res.State, res.Previous)
	if after.Pid == before.Pid {
		c.requireRelaunch(res, first)
		return
	}
	c.requireRun(res, first, "unknown")
	if c.record() != record {
		t.Error("the run record changed after the server stop")
	}
}

// serverAt is the pid of this rig's pinned Core server listening on socket: the
// socket's peer. It fails the test rather than return anything else, because the
// caller SIGKILLs the result. The launched program's parent also runs the pinned
// Core, but it is the terminal's holder (`hold`), not the server (`serve`).
func (c *isolatedCore) serverAt(socket string) int {
	c.t.Helper()
	pid := peerPid(c.t, socket)
	c.requireRigCore(pid)
	return pid
}

// requireRigCore fails the test unless pid runs the pinned Core with the rig's
// HOME. A test checks it before it SIGKILLs a Core process.
func (c *isolatedCore) requireRigCore(pid int) {
	c.t.Helper()
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	exe, exeErr := os.Stat(filepath.Join(proc, "exe"))
	pinned, pinnedErr := os.Stat(os.Getenv("CENCI_TEST_HERDR_CORE"))
	env, envErr := os.ReadFile(filepath.Join(proc, "environ"))
	if err := errors.Join(exeErr, pinnedErr, envErr); err != nil || !os.SameFile(exe, pinned) ||
		!slices.Contains(strings.Split(string(env), "\x00"), "HOME="+c.dir) {
		c.t.Fatalf("process %d is not this rig's pinned Core (err %v)", pid, err)
	}
}

// #2140: a SIGKILLed Core server leaves its terminals' programs running, under
// their holder processes. So a non-zero herdr-core exit never proves that nothing
// runs, and dispatch keeps the slot.
func TestHerdrCoreOnlyServerKilledLeavesTheProgramRunning(t *testing.T) {
	c := newCoreOnly(t)
	first, term, gone := c.launch()
	var rec struct{ Socket, CoreInstance string }
	if err := json.Unmarshal([]byte(c.record()), &rec); err != nil || !strings.HasPrefix(rec.Socket, c.dir+"/") {
		t.Fatalf("record socket = %q (err %v), want the disposable Core's", rec.Socket, err)
	}
	// The recorded Core instance is the holder. It and its program may outlive
	// every server, so the test ends them itself.
	parent, _, _ := strings.Cut(rec.CoreInstance, ":")
	holder, err := strconv.Atoi(parent)
	if err != nil || holder <= 1 {
		t.Fatalf("record coreInstance = %q (err %v), want the parent of the launched process", rec.CoreInstance, err)
	}
	holderStart, alive := capacity.ProbeProcess(holder)
	if !alive {
		t.Fatalf("the holder %d is not alive", holder)
	}
	c.requireRigCore(holder)
	t.Cleanup(func() {
		if !gone() {
			_ = syscall.Kill(term.Pid, syscall.SIGKILL)
		}
		if !capacity.ProcessGone(capacity.ProbeProcess, holder, holderStart) {
			_ = syscall.Kill(holder, syscall.SIGKILL)
		}
	})
	server := c.serverAt(rec.Socket)
	if server == holder {
		t.Fatalf("the server and the terminal's holder are both process %d", server)
	}

	if err := syscall.Kill(server, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// Nothing calls herdr-core before the verdict, because `get` restarts Core.
	c.waitFor("the killed server to refuse a dial", func() bool {
		conn, err := net.DialTimeout("unix", rec.Socket, time.Second)
		if err == nil {
			_ = conn.Close()
		}
		return errors.Is(err, syscall.ECONNREFUSED)
	})
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if gone() {
			t.Fatalf("the launched process %d ended after its Core server was killed", term.Pid)
		}
	}
	t.Logf("server %d killed; program %d (holder %d) still running 30s later", server, term.Pid, holder)

	// The get starts a new server, which takes the holder's terminal back.
	get := c.run("get", first.Terminal.Address, "--json")
	t.Logf("after the kill: get = exit %d, stdout %q, stderr %q", get.code, get.stdout, get.stderr)
	var after coreTerminal
	c.waitFor("the new server to list the same live program", func() bool {
		var ok bool
		after, ok = c.terminal(first.Terminal.Address)
		return ok && after.State == "live" && after.Pid == term.Pid
	})
	res := c.call()
	t.Logf("after the kill: a repeat cenci run = state %s, verdict %s, address %s", res.State, res.Verdict, res.Terminal.Address)
	c.requireRun(res, first, "active")
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n != 1 || gone() {
		t.Errorf("live terminals named %s = %d, program gone %v; want the one surviving run", rcHerdrRefineTerminal, n, gone())
	}
}

// A kept terminal comes back from a Core restart with the same address, name and
// creation time but another program. That is not the run, and it is not proof the
// run's terminal is gone: unknown, and nothing else is launched.
func TestHerdrCoreOnlyKeptTerminalRestart(t *testing.T) {
	c := newCoreOnly(t)
	first, before, gone := c.launch()
	address := first.Terminal.Address
	record := c.record()

	c.mustRun("keep", address)
	c.mustRun("server", "stop")
	c.mustRun("server", "start")
	// Right after the start Core lists the terminal as live with a null pid, until
	// the replacement program runs.
	var after coreTerminal
	c.waitFor("the kept terminal to come back", func() bool {
		var ok bool
		after, ok = c.terminal(address)
		return ok && after.State == "live" && after.Pid > 0 && after.Pid != before.Pid && gone()
	})
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(after.Pid), "cmdline"))
	if err != nil {
		t.Fatal(err)
	}
	program := strings.TrimSpace(strings.ReplaceAll(string(cmdline), "\x00", " "))
	t.Logf("kept terminal after the restart: %+v running %q (was %+v)", after, program, before)
	if after.Name != before.Name || after.CreatedMs != before.CreatedMs || program != "/bin/sh" {
		t.Errorf("kept terminal = %+v running %q, want the name and creation time of %+v running /bin/sh", after, program, before)
	}

	c.requireRun(c.call(), first, "unknown")
	c.requireRun(c.call(), first, "unknown")
	if n := c.liveTerminalsNamed(rcHerdrRefineTerminal); n != 1 {
		t.Errorf("live terminals named %s = %d, want only the kept one", rcHerdrRefineTerminal, n)
	}
	if c.record() != record {
		t.Error("the run record changed after the restart")
	}
}

// requireStatus waits until Core holds state for address and asserts that the
// status carries the client name and nothing else.
func (c *coreOnly) requireStatus(address, app, state string) {
	c.t.Helper()
	var got coreTerminal
	c.waitFor("the terminal at "+address+" to show "+state, func() bool {
		got, _ = c.terminal(address)
		return got.Status["state"] == state
	})
	if want := map[string]any{"app": app, "state": state}; !maps.Equal(got.Status, want) {
		c.t.Errorf("status of %s = %v, want %v", address, got.Status, want)
	}
}

// requireBatchStatus launches ci-repair for PR 43, whose fake agent ends its turn
// well, and 44, whose turn fails, and requires working and then the outcome. The
// fake agent waits for the gate named after the PR before it ends its turn.
func (c *coreOnly) requireBatchStatus(app string, flags ...string) {
	c.t.Helper()
	for _, tc := range []struct{ pr, outcome string }{{"43", "done"}, {"44", "error"}} {
		res := c.callRun("ci-repair", tc.pr, flags...)
		if res.State != "launched" || res.Terminal.Backend != "herdr" || !herdrLocalAddress.MatchString(res.Terminal.Address) {
			c.t.Fatalf("cenci run ci-repair %s = %+v, want a launched Herdr terminal", tc.pr, res)
		}
		address := res.Terminal.Address
		c.requireStatus(address, app, "working")
		if err := os.WriteFile(filepath.Join(c.dir, "gate-"+tc.pr), nil, 0o600); err != nil {
			c.t.Fatal(err)
		}
		c.requireStatus(address, app, tc.outcome)
	}
}

// #2100: a tracked batch run has no status hooks, and `cenci format-stream`
// alone reports working and then the outcome of Claude's own result line. Core
// clears the status when the terminal ends, so both are read while it is live.
func TestHerdrCoreOnlyClaudeBatchStatus(t *testing.T) {
	c := newCoreOnly(t)
	// The launch command starts with `cenci format-stream`.
	if err := os.Symlink(c.cenci, filepath.Join(c.bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	// The fake agent prints its init line, waits for the gate named after the PR
	// in its prompt, prints that PR's result and lingers.
	exectest.WriteExecutable(t, filepath.Join(c.bin, "claude"), `#!/bin/sh
dir=`+exectest.ShellQuote(c.dir)+`
for prompt; do :; done
pr=${prompt##* }
printf '%s\n' '{"type":"system","subtype":"init","session_id":"s","model":"m"}'
while [ -d "$dir" ] && [ ! -e "$dir/gate-$pr" ]; do sleep 0.1; done
case $pr in
43) printf '%s\n' '{"type":"result","subtype":"success","is_error":false}' ;;
*) printf '%s\n' '{"type":"result","subtype":"error_during_execution","is_error":true}' ;;
esac
exec sleep 60
`)

	c.requireBatchStatus("claude-code")
}

// #2101: the same for Codex, from the events of `codex exec --json`.
func TestHerdrCoreOnlyCodexBatchStatus(t *testing.T) {
	c := newCoreOnly(t)
	if err := os.Symlink(c.cenci, filepath.Join(c.bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	// The host launch probes the installed plugin for the ci-repair adapter.
	home := filepath.Join(c.dir, "codex-home")
	adapter := filepath.Join(home, "plugins", "cache", "cenci", "cenci", "1", "skills", "ci-repair", "codex.md")
	if err := os.MkdirAll(filepath.Dir(adapter), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapter, []byte("procedure"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	// The fake agent starts its turn, waits for the gate named after the PR in
	// its prompt, ends that PR's turn and lingers.
	exectest.WriteExecutable(t, filepath.Join(c.bin, "codex"), `#!/bin/sh
if [ "$1" = plugin ]; then echo '{"installed":[{"pluginId":"cenci@cenci","version":"1","installed":true,"enabled":true}]}'; exit 0; fi
dir=`+exectest.ShellQuote(c.dir)+`
for prompt; do :; done
pr=${prompt##* }
printf '%s\n' '{"type":"thread.started","thread_id":"t"}' '{"type":"turn.started"}'
while [ -d "$dir" ] && [ ! -e "$dir/gate-$pr" ]; do sleep 0.1; done
case $pr in
43) printf '%s\n' '{"type":"turn.completed"}' ;;
*) printf '%s\n' '{"type":"turn.failed","error":{"message":"refused"}}' ;;
esac
exec sleep 60
`)

	c.requireBatchStatus("codex", "--agent", "codex")
}

// hangupScript attaches to a terminal on its own pty, waits for the terminal's
// output, then closes the pty the way a lost operator connection does.
const hangupScript = `
import fcntl, os, pty, select, signal, struct, sys, termios, time
core, address, marker = sys.argv[1], sys.argv[2], sys.argv[3].encode()
pid, fd = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
    os.execv(core, [core, "attach", address])
seen, deadline = b"", time.monotonic() + 20
while marker not in seen and time.monotonic() < deadline:
    if select.select([fd], [], [], 0.2)[0]:
        try:
            chunk = os.read(fd, 4096)
        except OSError:
            break
        if not chunk:
            break
        seen += chunk
attached = marker in seen and os.waitpid(pid, os.WNOHANG)[0] == 0
os.close(fd)
deadline = time.monotonic() + 10
while attached:
    done, status = os.waitpid(pid, os.WNOHANG)
    if done:
        print("client ended with status", status)
        sys.exit(0)
    if time.monotonic() > deadline:
        break
    time.sleep(0.05)
os.kill(pid, signal.SIGKILL)
sys.exit("attached=%s, output %r" % (attached, seen[-500:]))
`

// An operator who attaches and then loses the connection leaves the run working.
func TestHerdrCoreOnlyOperatorDisconnect(t *testing.T) {
	c := newCoreOnly(t)
	first, before, gone := c.launch()
	address := first.Terminal.Address

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "python3", "-I", "-c", hangupScript,
		filepath.Join(c.bin, "herdr-core"), address, agentReady).CombinedOutput()
	if err != nil {
		t.Fatalf("attach and hang up: %v\n%s", err, out)
	}
	t.Logf("attach and hang up: %s", strings.TrimSpace(string(out)))
	// Whatever a hang-up did to the program would happen after the client ended.
	time.Sleep(500 * time.Millisecond)

	after, ok := c.terminal(address)
	if !ok || after.State != "live" || after.Pid != before.Pid || gone() {
		t.Fatalf("after the hang-up get %s = %+v (ok %v), want the same live process %d", address, after, ok, before.Pid)
	}
	res := c.call()
	c.requireRun(res, first, "active")
	if res.Verdict != "verified" {
		t.Errorf("after the hang-up = %+v, want it verified", res)
	}
}
