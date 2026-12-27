package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	statusview "github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/status"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// TestHerdrCoreWatchCLI exercises the released wire protocol all the way to
// the two read-only CLI surfaces. Two local Core sessions communicate over
// pipes. Neither reporter sends a hook or runs in a tmux pane.
func TestHerdrCoreWatchCLI(t *testing.T) {
	hc := os.Getenv("CENCI_TEST_HERDR_CORE")
	if hc == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(hc) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	// Keep every Unix socket comfortably below Linux's path limit.
	dir, err := os.MkdirTemp("/tmp", "cenci-view-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("CENCI_SOCKET_DIR", dir)
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hc, filepath.Join(bin, "herdr-core")); err != nil {
		t.Fatal(err)
	}
	// No inherited credentials, terminal IDs, sockets or real dispatch
	// configuration. Watch itself cannot invoke Core, tmux or a runtime.
	command := func(ctx context.Context, exe, session string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir, cmd.WaitDelay = dir, time.Second
		path := dir + "/empty"
		if exe == hc {
			path = bin + ":/usr/bin:/bin"
		}
		cmd.Env = []string{
			"PATH=" + path, "HOME=" + dir, "CENCI_SOCKET_DIR=" + dir, "SHELL=/bin/sh", "TERM=xterm-256color",
			"XDG_DATA_HOME=" + dir + "/data", "XDG_STATE_HOME=" + dir + "/state",
			"XDG_CONFIG_HOME=" + dir + "/config", "XDG_RUNTIME_DIR=" + dir, "XDG_CACHE_HOME=" + dir + "/cache",
			"HC_SESSION=" + session, "HC_TEST_ISOLATED=1",
		}
		return cmd
	}
	run := func(exe, session string, args ...string) string {
		t.Helper()
		// Cleanup commands still need a live context after the test ends.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := command(ctx, exe, session, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("%s %s: %v, %s", filepath.Base(exe), args[0], err, stderr.String())
		}
		return string(out)
	}
	run(hc, "test", "server", "start")
	t.Cleanup(func() { run(hc, "test", "server", "stop") })
	run(hc, "test", "machine", "add", "--name", "box", "--session", "peer", "--via", "sh -c")
	t.Cleanup(func() {
		run(hc, "test", "machine", "rm", "box")
		run(hc, "peer", "server", "stop")
	})
	const local = `printf '\033]7501;state=working:app=claude-code\007'; exec sleep 60`
	const remote = `printf '\033]7501;state=working:app=codex:msg=c2VjcmV0\007'
printf '\033]7501;state=blocked:id=secret-child:kind=question:app=codex\007'
i=0
while [ ! -e "$1" ] && [ "$i" -lt 600 ]; do
  i=$((i + 1))
  sleep 0.05
done
printf '\033]7501;state=clear:id=secret-child\007'
printf '\033]7501;state=done:app=codex\007'
exec sleep 60`
	const repo = "9878039a5961a553f8a3ead67c246caa" // acme/repo
	gate := filepath.Join(dir, "release")
	run(hc, "test", "run", "--bg", "--no-parent", "--", "/bin/sh", "-c", local)
	run(hc, "test", "run", "--on", "box", "--bg", "--no-parent",
		"--label", "cenci=42-implement-9878039a", "--label", "cenci.repo="+repo, "--label", "cenci.agent=codex",
		"--label", "extra=secret", "--", "/bin/sh", "-c", remote, "secret-command", gate)
	t.Cleanup(func() {
		run(hc, "test", "kill", "box/t1")
		run(hc, "test", "kill", "t1")
	})
	if t.Failed() {
		t.FailNow()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	daemon := command(ctx, binaryPath, "test", "daemon", "start", "-reap-interval=0",
		"-window-cleanup-interval=0", "-worktree-cleanup-interval=0")
	var logs bytes.Buffer
	daemon.Stderr = &logs
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = daemon.Process.Signal(syscall.SIGTERM)
		if err := daemon.Wait(); err != nil {
			t.Errorf("daemon shutdown: %v, %s", err, logs.String())
		}
	})
	waitForFile(t, watch.DefaultPIDPath(), 5*time.Second)
	conn, err := net.DialTimeout("unix", watch.DefaultSocketPath(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	scanner := bufio.NewScanner(conn)
	safe := func(out string) {
		t.Helper()
		for _, private := range []string{"secret", "c2VjcmV0", dir, "printf", "sleep 60", "sh -c"} {
			if strings.Contains(out, private) {
				t.Fatalf("private Core field %q reached a consumer", private)
			}
		}
	}
	await := func(status string, attention, rows int) watch.HerdrAgent {
		t.Helper()
		if err := conn.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var last string
		for scanner.Scan() {
			last = scanner.Text()
			safe(last)
			var s watch.StateSnapshot
			if err := json.Unmarshal(scanner.Bytes(), &s); err != nil {
				t.Fatal(err)
			}
			if len(s.Windows) != 0 || s.Summary != (watch.StatusSummary{}) {
				t.Fatalf("Core evidence entered local workflow state: %s", last)
			}
			h := s.Herdr
			if h == nil || h.Stale || h.Total != 2 || h.Attention != attention || len(h.Machines) != 2 {
				continue
			}
			a, b := h.Machines[0], h.Machines[1]
			if len(a.Agents) != 1 || len(b.Agents) != rows || b.Agents[0].Status != status {
				continue
			}
			root := b.Agents[0]
			if !a.Local || a.Agents[0].Terminal != "t1" || a.Agents[0].Agent != "claude-code" ||
				b.Local || b.Name != "box" || root.Terminal != "box/t1" || root.Name != "42-implement-9878039a" ||
				root.Helper || root.Agent != "codex" || root.RepoKey != repo || root.ID == a.Agents[0].ID {
				t.Fatalf("qualified terminal identity: %s", last)
			}
			return root
		}
		t.Fatalf("waiting for box/t1 %s: %v, last %s", status, scanner.Err(), last)
		return watch.HerdrAgent{}
	}
	first := await("working", 1, 2)
	// Verify Core really holds the private fields excluded by safe.
	raw := run(hc, "test", "get", "box/t1", "--json")
	var source struct {
		Status  struct{ Msg string }
		Labels  map[string]string
		Records map[string]struct{ State string }
	}
	if err := json.Unmarshal([]byte(raw), &source); err != nil || source.Labels["extra"] != "secret" ||
		source.Status.Msg != "secret" || source.Records["secret-child"].State != "blocked" {
		t.Fatalf("private evidence missing from the source fixture: %v", err)
	}
	widget := func() watch.HerdrView {
		t.Helper()
		out := run(binaryPath, "test", "widget-json")
		safe(out)
		var got struct {
			Herdr        watch.HerdrView
			Tooltip      string
			SessionCount int `json:"session_count"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || strings.Contains(out, repo) ||
			got.SessionCount != 2 || got.Herdr.Total != 2 || len(got.Herdr.Machines) != 2 ||
			!strings.Contains(got.Tooltip, "Herdr t1 ") || !strings.Contains(got.Tooltip, "Herdr box/t1 ") {
			t.Fatalf("widget: %v, %s", err, out)
		}
		return got.Herdr
	}
	blocked := widget()
	agents := blocked.Machines[1].Agents
	if blocked.Attention != 1 || len(agents) != 2 || agents[0].ID != first.ID || !agents[1].Helper || agents[1].Status != "blocked" {
		t.Fatalf("helper missing or counted twice: %+v", blocked)
	}
	human := run(binaryPath, "test", "status")
	safe(human)
	for _, want := range []string{"2 total, 1 needing attention", "Herdr t1 ", "Herdr box/t1 - 42-implement-9878039a", "helper (need-input)"} {
		if !strings.Contains(human, want) {
			t.Errorf("missing %q in status:\n%s", want, human)
		}
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	final := await("done", 0, 1)
	done := widget()
	agents = done.Machines[1].Agents
	if final.ID != first.ID || done.Attention != 0 || len(agents) != 1 || agents[0].ID != first.ID || agents[0].Status != "done" {
		t.Fatalf("turn lost identity or kept a cleared helper: %+v", done)
	}
}

// ownedWait bounds every wait for a state. It is a failure deadline, not a
// pause: a quiet missed event alone takes a heartbeat (about 15s) to notice.
const ownedWait = 90 * time.Second

// ownedContainer is the container `cenci open` would name for the fixture's
// checkout, the only one the fake runtime answers for.
const ownedContainer = "claude-cenci-repo"

// ownedRelay sits between the daemon (and the user's own commands) and the real
// Core, so a test can lose one event or the whole connection. Core's protocol is
// newline delimited JSON-RPC.
type ownedRelay struct {
	listener net.Listener
	core     string
	wg       sync.WaitGroup

	mu         sync.Mutex
	severed    bool
	conns      map[net.Conn]bool
	subscribes int
	// drop is the terminal whose next blocked status event is lost.
	drop    string
	dropped int
	// subscribesAtDrop is the count when that event was lost, so a later
	// subscription is one the loss caused.
	subscribesAtDrop int
}

func newOwnedRelay(t *testing.T, path, core string) *ownedRelay {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	r := &ownedRelay{listener: l, core: core, conns: make(map[net.Conn]bool)}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			r.serve(client)
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		r.sever(true)
		r.wg.Wait()
	})
	return r
}

// serve connects one client to Core, which is dialed again for each client so the
// relay survives a Core restart. A severed relay accepts and hangs up.
func (r *ownedRelay) serve(client net.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.severed {
		_ = client.Close()
		return
	}
	server, err := net.DialTimeout("unix", r.core, 2*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	r.conns[client], r.conns[server] = true, true
	r.wg.Add(2)
	go r.forward(server, client, r.countSubscribe)
	go r.forward(client, server, r.passEvent)
}

// forward copies from one side to the other line by line, dropping the lines pass
// refuses, and hangs up both sides when either ends.
func (r *ownedRelay) forward(to, from net.Conn, pass func([]byte) bool) {
	defer r.wg.Done()
	defer func() {
		r.mu.Lock()
		delete(r.conns, to)
		delete(r.conns, from)
		r.mu.Unlock()
		_ = to.Close()
		_ = from.Close()
	}()
	lines := bufio.NewReader(from)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 && pass(line) {
			if _, werr := to.Write(line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *ownedRelay) countSubscribe(line []byte) bool {
	var m struct{ Method string }
	if json.Unmarshal(line, &m) == nil && m.Method == "events.subscribe" {
		r.mu.Lock()
		r.subscribes++
		r.mu.Unlock()
	}
	return true
}

// passEvent passes everything from Core but the one status event a test drops.
func (r *ownedRelay) passEvent(line []byte) bool {
	var m struct {
		Method string
		Params struct {
			Type, Terminal string
			Data           struct{ Status *struct{ State string } }
		}
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "event" || m.Params.Type != "status" {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drop == "" || m.Params.Terminal != r.drop || m.Params.Data.Status == nil || m.Params.Data.Status.State != "blocked" {
		return true
	}
	r.drop, r.dropped, r.subscribesAtDrop = "", r.dropped+1, r.subscribes
	return false
}

func (r *ownedRelay) sever(severed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.severed = severed
	if severed {
		for c := range r.conns {
			_ = c.Close()
		}
	}
}

func (r *ownedRelay) dropBlocked(terminal string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop = terminal
}

func (r *ownedRelay) counts() (subscribes, dropped, subscribesAtDrop int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.subscribes, r.dropped, r.subscribesAtDrop
}

// ownedRunRef is one tracked launch: its terminal's address and name.
type ownedRunRef struct {
	number        int
	address, name string
}

// ownedReport is what the test reads of `cenci status --json`.
type ownedReport struct {
	Sessions  []json.RawMessage     `json:"sessions"`
	OwnedRuns []statusview.OwnedRun `json:"owned_runs"`
	Herdr     *watch.HerdrView      `json:"herdr"`
}

// rows are the owned runs at the run's terminal or carrying its name.
func (s ownedReport) rows(run ownedRunRef) []statusview.OwnedRun {
	var rows []statusview.OwnedRun
	for _, row := range s.OwnedRuns {
		if row.Terminal == run.address || row.Name == run.name {
			rows = append(rows, row)
		}
	}
	return rows
}

// is says the run has exactly one row, at its own terminal, in that state.
func (s ownedReport) is(run ownedRunRef, ownedStatus, status string) bool {
	rows := s.rows(run)
	return len(rows) == 1 && rows[0].Terminal == run.address && rows[0].Name == run.name &&
		rows[0].OwnedStatus == ownedStatus && rows[0].Status == status
}

// agents are the Core view's local root programs at address, or its helpers.
func (s ownedReport) agents(address string, helper bool) []watch.HerdrAgent {
	var agents []watch.HerdrAgent
	if s.Herdr != nil {
		for _, m := range s.Herdr.Machines {
			for _, a := range m.Agents {
				if m.Local && a.Terminal == address && a.Helper == helper {
					agents = append(agents, a)
				}
			}
		}
	}
	return agents
}

// ownedWorld is one isolated Core, daemon and git checkout with fake agent and
// container runtime.
type ownedWorld struct {
	*wtWorld
	core, terms, getLog, hintSocket string
	coreEnv, userEnv                []string
	relay                           *ownedRelay
	reports                         map[string]int
}

// command runs exe from the checkout with a bounded context. It never fails the
// test itself, so cleanup and goroutines can use it.
func (f *ownedWorld) command(env []string, stdin, exe string, args ...string) (string, error) {
	return runBounded(ownedWait, f.root, env, stdin, exe, args...)
}

// runBounded runs exe from dir and returns its stdout, with its stderr in the
// error.
func runBounded(timeout time.Duration, dir string, env []string, stdin, exe string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, time.Second
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%s %s: %w: %s", filepath.Base(exe), args[0], err, stderr.String())
	}
	return string(out), err
}

// hc runs the real Core client against the real socket, never through the relay.
func (f *ownedWorld) hc(args ...string) string {
	f.t.Helper()
	out, err := f.command(f.coreEnv, "", f.core, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// terminal is Core's own record of a terminal.
func (f *ownedWorld) terminal(address string) (got struct {
	State  string
	Pid    int
	Status struct{ State string }
}) {
	f.t.Helper()
	if err := json.Unmarshal([]byte(f.hc("get", address, "--json")), &got); err != nil {
		f.t.Fatalf("get %s: %v", address, err)
	}
	return got
}

// cenci runs the built binary as the user would, and wants exit 0.
func (f *ownedWorld) cenci(args ...string) string {
	f.t.Helper()
	out, err := f.command(f.userEnv, "", binaryPath, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *ownedWorld) status(t *testing.T) ownedReport {
	t.Helper()
	var got ownedReport
	if err := json.Unmarshal([]byte(f.cenci("status", "--json")), &got); err != nil {
		t.Fatalf("status --json: %v", err)
	}
	return got
}

// await polls `cenci status --json` until ready, and returns that report.
func (f *ownedWorld) await(t *testing.T, what string, ready func(ownedReport) bool) ownedReport {
	t.Helper()
	var got ownedReport
	defer func() {
		if t.Failed() {
			encoded, _ := json.Marshal(got)
			t.Logf("last status while waiting for %s: %s", what, encoded)
		}
	}()
	waitWithin(t, ownedWait, what, func() bool {
		got = f.status(t)
		return ready(got)
	})
	return got
}

// snapshot is the daemon's current broadcast, for the summary counts.
func (f *ownedWorld) snapshot(t *testing.T) *watch.StateSnapshot {
	t.Helper()
	s, err := worktreeclean.ReadSnapshotWithin(watch.DefaultSocketPath(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// gets counts the `herdr-core get` calls made so far: the daemon's own, and all
// of them, the user's commands included.
func (f *ownedWorld) gets() (daemon, all int) {
	f.t.Helper()
	data, err := os.ReadFile(f.getLog)
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return strings.Count(string(data), "daemon\n"), strings.Count(string(data), "\n")
}

func (f *ownedWorld) daemonGets() int {
	f.t.Helper()
	daemon, _ := f.gets()
	return daemon
}

// report has the fake agent in the run's terminal print one batch of OSC 7501
// program reports.
func (f *ownedWorld) report(run ownedRunRef, payloads ...string) {
	f.t.Helper()
	var b strings.Builder
	for _, p := range payloads {
		b.WriteString("\x1b]7501;" + p + "\x07")
	}
	f.reports[run.address]++
	path := filepath.Join(f.terms, run.address, "report."+strconv.Itoa(f.reports[run.address]))
	f.write(path+".tmp", b.String())
	if err := os.Rename(path+".tmp", path); err != nil {
		f.t.Fatal(err)
	}
}

// launch starts a tracked, unattended worker and waits for its fake agent.
func (f *ownedWorld) launch(number int) ownedRunRef {
	f.t.Helper()
	var got struct {
		State    string
		Terminal struct{ Address string }
	}
	out := f.cenci("run", "implement", strconv.Itoa(number), "--unattended", "--json")
	// The output carries the launch ID, so a failure prints neither.
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.State != "launched" || !herdr.ValidAddress(got.Terminal.Address) {
		f.t.Fatalf("launch of #%d: state %q, address %q, %v", number, got.State, got.Terminal.Address, err)
	}
	key := refinerun.Key{Repo: "acme/widgets", Issue: number, Workflow: refinerun.WorkflowImplement}
	run := ownedRunRef{number: number, address: got.Terminal.Address, name: key.TerminalName()}
	waitForFile(f.t, filepath.Join(f.terms, run.address, "standin"), 30*time.Second)
	return run
}

// standin is the process standing in for the run's container process.
func (f *ownedWorld) standin(run ownedRunRef) int {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.terms, run.address, "standin"))
	if err != nil {
		f.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		f.t.Fatalf("invalid stand-in pid %q", data)
	}
	return pid
}

// runState is the run's state as `cenci runs ls` reads it from the store.
func (f *ownedWorld) runState(run ownedRunRef) string {
	f.t.Helper()
	var states []string
	for _, row := range decodeRows(f.t, f.cenci("runs", "ls", "--json")) {
		if row.Number == run.number {
			states = append(states, row.State)
		}
	}
	return strings.Join(states, ",")
}

func (f *ownedWorld) prune() string {
	f.t.Helper()
	return f.cenci("worktrees", "prune")
}

// wantKept is the prune line that says the run holds its ticket's worktree.
func (f *ownedWorld) wantKept(t *testing.T, out string, number int) {
	t.Helper()
	wantLine(t, out, fmt.Sprintf(`kept %d-work: in use \(implement run on #%d; see cenci runs ls\)`, number, number))
	if !f.exists(".worktrees", fmt.Sprintf("%d-work", number)) {
		t.Errorf("%d-work was deleted under a run not proven exited", number)
	}
}

// notify delivers one Claude hook event from the client in the run's terminal.
func (f *ownedWorld) notify(run ownedRunRef, payload string) {
	f.t.Helper()
	env := append(append([]string{}, f.userEnv...), "HC_TERMINAL_ID="+run.address, "HC_TERMINAL_SOCKET="+f.hintSocket, "TERM_PROGRAM=")
	if _, err := f.command(env, payload, binaryPath, "notify", "-agent", "claude"); err != nil {
		f.t.Fatal(err)
	}
}

func newOwnedWorld(t *testing.T, core string) *ownedWorld {
	t.Helper()
	w := newRunWorld(t)
	// Keep every Unix socket comfortably below Linux's path limit.
	dir, err := os.MkdirTemp("/tmp", "cenci-own-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("CENCI_SOCKET_DIR", w.sockDir)
	f := &ownedWorld{
		wtWorld: w, core: core, terms: filepath.Join(dir, "terms"), getLog: filepath.Join(dir, "gets"),
		hintSocket: filepath.Join(dir, "relay.sock"), reports: make(map[string]int),
	}
	if err := os.Mkdir(f.terms, 0o700); err != nil {
		t.Fatal(err)
	}
	q := exectest.ShellQuote
	// Core imports a login shell's PATH: without this a real cenci or container
	// runtime on the host could answer inside a terminal.
	w.write(filepath.Join(w.home, ".profile"), "export PATH="+q(w.binDir+":/usr/bin:/bin")+"\n")
	// Counts who asks Core about one terminal, then runs the real client.
	w.script("herdr-core", `[ "$1" != get ] || printf '%s\n' "${CENCI_TEST_CALLER:-cli}" >> `+q(f.getLog)+"\nexec "+q(core)+" \"$@\"\n")
	// Only the sandbox boundary is simulated. `open` leaves a detached process
	// standing in for the container's, then prints what the test tells it to.
	w.script("cenci", `[ "$1" = open ] || exec `+q(binaryPath)+` "$@"
dir=`+q(f.terms)+`/$HC_TERMINAL_ID
mkdir -p "$dir"
printf '%s\n' "$CENCI_RUN_LAUNCH_ID" > "$dir/id"
setsid sleep 600 </dev/null >/dev/null 2>&1 &
printf '%s\n' "$!" > "$dir/standin.tmp"
mv "$dir/standin.tmp" "$dir/standin"
n=1
while :; do
  if [ -e "$dir/report.$n" ]; then cat "$dir/report.$n"; n=$((n+1)); else sleep 0.05; fi
done
`)
	for _, name := range []string{"docker", "podman"} {
		w.script(name, `[ "$1" != ps ] || { echo `+ownedContainer+`; exit 0; }
[ "$1 $2 $3 $4" = "exec -u dev `+ownedContainer+`" ] || exit 1
for dir in `+q(f.terms)+`/*; do
  [ "$(cat "$dir/id" 2>/dev/null)" = "$9" ] || continue
  read -r pid < "$dir/standin" || exit 1
  if read -r line 2>/dev/null < "/proc/$pid/stat"; then
    case "${line##*) }" in Z*|X*) ;; *) printf '%s\t1\n' "$pid" ;; esac
  fi
done
`)
	}
	// Registered before the Core and daemon cleanups, so it runs after them:
	// no stand-in may outlive the test.
	t.Cleanup(func() {
		files, err := filepath.Glob(filepath.Join(f.terms, "*", "standin"))
		if err != nil {
			t.Error(err)
		}
		for _, file := range files {
			data, err := os.ReadFile(file)
			pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil || perr != nil || pid <= 1 {
				t.Errorf("reading %s: %v, %v", file, err, perr)
				continue
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	isolated := []string{
		"HC_SESSION=test", "HC_TEST_ISOLATED=1", "XDG_RUNTIME_DIR=" + dir, "XDG_DATA_HOME=" + dir + "/data",
		"XDG_CACHE_HOME=" + dir + "/cache", "SHELL=/bin/sh", "TERM=xterm-256color",
	}
	f.coreEnv = w.env(append(isolated, "HC_SOCKET=")...)
	f.userEnv = w.env(append(isolated, "HC_SOCKET="+f.hintSocket)...)

	startIsolatedCore(t, func(args ...string) (string, error) { return f.command(f.coreEnv, "", core, args...) })
	f.relay = newOwnedRelay(t, f.hintSocket, filepath.Join(dir, "herdr-core", "test.sock"))
	startTestDaemon(t, f.root, append(append([]string{}, f.userEnv...), "CENCI_TEST_CALLER=daemon"))
	return f
}

// startIsolatedCore starts the test-owned Core that command reaches, and
// registers the cleanup that ends every terminal and stops it.
func startIsolatedCore(t *testing.T, command func(args ...string) (string, error)) {
	t.Helper()
	if _, err := command("server", "start"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A kept terminal would be resumed by a later start: end each one first.
		var list struct {
			Terminals *[]struct{ Address string }
		}
		out, err := command("ls", "--json")
		if err == nil {
			err = json.Unmarshal([]byte(out), &list)
		}
		if err == nil && list.Terminals == nil {
			err = errors.New("the reply has no terminals list")
		}
		if err != nil {
			t.Errorf("listing Core terminals: %v", err)
			list.Terminals = &[]struct{ Address string }{}
		}
		for _, term := range *list.Terminals {
			_, _ = command("keep", term.Address, "--off")
			// Exit 3 is Core's not_found: the terminal went since the listing.
			var exit *exec.ExitError
			if _, err := command("kill", term.Address); err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) {
				t.Error(err)
			}
		}
		if _, err := command("server", "stop"); err != nil {
			t.Error(err)
		}
	})
}

// startTestDaemon starts the built daemon from dir with env, waits for it and
// registers its shutdown. The caller has set CENCI_SOCKET_DIR for this process.
func startTestDaemon(t *testing.T, dir string, env []string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	daemon := exec.CommandContext(ctx, binaryPath, "daemon", "start", "-reap-interval=0",
		"-window-cleanup-interval=0", "-worktree-cleanup-interval=0")
	daemon.Dir, daemon.WaitDelay = dir, time.Second
	daemon.Env = env
	var logs bytes.Buffer
	daemon.Stderr = &logs
	if err := daemon.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer cancel()
		_ = daemon.Process.Signal(syscall.SIGTERM)
		stop := time.AfterFunc(10*time.Second, cancel)
		defer stop.Stop()
		if err := daemon.Wait(); err != nil {
			t.Errorf("daemon shutdown: %v", err)
		}
		if t.Failed() {
			t.Logf("daemon log:\n%s", logs.String())
		}
	})
	waitForFile(t, watch.DefaultPIDPath(), 30*time.Second)
}

// TestHerdrCoreOwnedRuns drives tracked `cenci run` launches that publish no
// status hooks through a real Core, the built daemon and the user's own
// commands (#1910). The agents and the container runtime are fakes, so this
// proves what Watch does with Core's reports, not what a native client reports.
// The subtests share one world and run in order; measurements are logged only.
func TestHerdrCoreOwnedRuns(t *testing.T) {
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	f := newOwnedWorld(t, core)
	step := func(name string, body func(t *testing.T)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) {
			// Fixture failures must stop the subtest that caused them.
			outer := f.t
			f.t = t
			defer func() { f.t = outer }()
			body(t)
		}) {
			t.FailNow()
		}
	}
	var first, second ownedRunRef
	const (
		working = "state=working:app=claude-code"
		blocked = "state=blocked:kind=question:app=claude-code"
		done    = "state=done:app=claude-code"
		idle    = "state=idle:app=claude-code"
	)

	step("unattended worker", func(t *testing.T) {
		first = f.launch(42)
		at := time.Now()
		f.report(first, working)
		got := f.await(t, "a working run", func(s ownedReport) bool { return s.is(first, "working", "running") })
		t.Logf("view latency, report written to status --json: %s", time.Since(at))
		want := statusview.OwnedRun{Terminal: first.address, Name: first.name, Agent: "claude",
			Status: "running", Owned: watch.OwnedHerdr, OwnedStatus: "working", Workflow: "implement"}
		if len(got.OwnedRuns) != 1 || got.OwnedRuns[0] != want {
			t.Fatalf("owned runs = %+v, want only %+v", got.OwnedRuns, want)
		}
		if len(got.Sessions) != 0 {
			t.Fatalf("a hookless run added %d sessions", len(got.Sessions))
		}
	})

	step("pending child", func(t *testing.T) {
		f.report(first, "state=blocked:id=one:kind=question:app=claude-code")
		f.await(t, "a blocked child", func(s ownedReport) bool { return s.is(first, "waiting for input", "need-input") })
		f.report(first, "state=working:id=one:app=claude-code")
		f.await(t, "a working child", func(s ownedReport) bool { return s.is(first, "working", "running") })
		f.report(first, done)
		f.await(t, "Core to list a done parent", func(s ownedReport) bool {
			root := s.agents(first.address, false)
			return len(root) == 1 && root[0].Status == "done"
		})
		// A second child is a later change: once the daemon lists it, the done
		// parent has been through a whole derivation and start check.
		f.report(first, "state=working:id=two:app=claude-code")
		got := f.await(t, "both children", func(s ownedReport) bool { return len(s.agents(first.address, true)) == 2 })
		if !got.is(first, "working", "running") {
			t.Fatalf("a done parent with working children = %+v, want working", got.rows(first))
		}
		f.report(first, "state=clear:id=one", "state=clear:id=two")
		f.await(t, "a complete turn", func(s ownedReport) bool { return s.is(first, "turn complete", "done") })
	})

	step("malformed metadata", func(t *testing.T) {
		f.report(first, working)
		f.await(t, "a working run", func(s ownedReport) bool { return s.is(first, "working", "running") })
		// The marker child is a later report in the same write: once the daemon
		// lists it, Core has read the unrecognized state before it.
		f.report(first, "state=bogus:app=claude-code", "state=working:id=marker:app=claude-code")
		got := f.await(t, "Core to list the marker child", func(s ownedReport) bool { return len(s.agents(first.address, true)) == 1 })
		// Core 0.1.23 drops a state it does not know and keeps the earlier one.
		if state := f.terminal(first.address).Status.State; state != "working" {
			t.Fatalf("Core stores %q after an unrecognized report state, want the earlier working", state)
		}
		if !got.is(first, "working", "running") {
			t.Fatalf("an unrecognized report state changed the run: %+v", got.rows(first))
		}
		f.report(first, "state=clear:id=marker")
		got = f.await(t, "the marker to go", func(s ownedReport) bool { return len(s.agents(first.address, true)) == 0 })
		if !got.is(first, "working", "running") {
			t.Fatalf("run after the unrecognized report state: %+v", got.rows(first))
		}

		// The repository key of the Core row comes from the labels alone, so
		// losing it shows the daemon has seen the invalid ones.
		repoKey := func() string {
			root := ownedReport{Herdr: f.snapshot(t).Herdr}.agents(first.address, false)
			if len(root) != 1 {
				t.Fatalf("Core row of %s is gone", first.address)
			}
			return root[0].RepoKey
		}
		if got := repoKey(); got != herdr.RepoKey("acme/widgets") {
			t.Fatalf("repo key before = %q", got)
		}
		before := got.rows(first)[0]
		f.hc("label", first.address, "cenci=Not A Run!", "cenci.repo=not-a-digest", "cenci.agent=someone")
		waitWithin(t, ownedWait, "the daemon to drop the invalid labels", func() bool { return repoKey() == "" })
		// One more ordered change, so a derivation has run on the invalid labels.
		f.report(first, "state=working:id=marker:app=claude-code")
		got = f.await(t, "the second marker child", func(s ownedReport) bool { return len(s.agents(first.address, true)) == 1 })
		if rows := got.rows(first); len(rows) != 1 || rows[0] != before {
			t.Fatalf("invalid labels changed the run: %+v, want %+v", rows, before)
		}
		f.report(first, "state=clear:id=marker")
		f.await(t, "the marker to go", func(s ownedReport) bool { return len(s.agents(first.address, true)) == 0 })
	})

	// dispatch is the exact line a dry run prints for one eligible ticket.
	// The ticket is Planned with a plan and an assignee, so it passes every gate
	// ahead of the need-input pause.
	fixture := newDispatchCLIFixture(t, `[{"number":7,"title":"Eligible ticket","body":"","labels":[{"name":"Planned"}],"assignees":[{"login":"tester"}],"milestone":null}]`)
	fixture.env = append(fixture.env, "CENCI_SOCKET_DIR="+f.sockDir)
	repo := filepath.Join(filepath.Dir(fixture.configPath), "repo")
	f.write(filepath.Join(repo, ".plans", "7-x.md"), "---\nticketId: 7\nstatus: planned\n---\nbody\n")
	if _, err := f.command(fixture.env, "", binaryPath, "dispatch", "approve", "7", "--repo", repo); err != nil {
		t.Fatal(err)
	}
	// Runtimes that list nothing, so no later gate holds for want of a probe.
	for _, name := range []string{"docker", "podman"} {
		exectest.WriteExecutable(t, filepath.Join(filepath.Dir(fixture.configPath), "bin", name), "#!/bin/sh\nexit 0\n")
	}
	config, err := os.ReadFile(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	atTwo := fixture.configPath + ".two"
	f.write(atTwo, strings.Replace(string(config), `{"dispatch":{`, `{"dispatch":{"needInputThreshold":2,`, 1))
	dispatch := func(t *testing.T, path string) string {
		t.Helper()
		fixture.t = t
		stdout, stderr, code := fixture.runWithConfig(path, "--dry-run", "--once")
		if code != 0 {
			t.Fatalf("dispatch dry run: exit %d, %s", code, stderr)
		}
		return wantLine(t, stdout, `.*#`+strconv.Itoa(dispatchCLITicket)+`\b.*`)
	}

	step("threshold", func(t *testing.T) {
		f.report(first, blocked)
		f.await(t, "a waiting run", func(s ownedReport) bool { return s.is(first, "waiting for input", "need-input") })
		if got := f.snapshot(t).Summary.NeedInput; got != 1 {
			t.Fatalf("summary.need_input = %d, want 1", got)
		}
		const (
			paused = dispatchCLIRepo + "#7 skip: need-input pause"
			picked = dispatchCLIRepo + `#7 dispatch (claude, 7-x.md, session "` + dispatchCLISession + `"): dispatch; session not probed (dry-run)`
		)
		decides := func(path, want string) {
			t.Helper()
			if got := dispatch(t, path); got != want {
				t.Fatalf("dispatch decided %q, want %q", got, want)
			}
		}
		// The default threshold is 1.
		decides(fixture.configPath, paused)
		decides(atTwo, picked)
		f.report(first, working)
		f.await(t, "the answered run", func(s ownedReport) bool { return s.is(first, "working", "running") })
		decides(fixture.configPath, picked)
		decides(atTwo, picked)
	})

	step("read cost", func(t *testing.T) {
		// A forced new epoch first: an unchanged count below means nothing
		// unless this one is seen to move.
		before := f.daemonGets()
		f.relay.sever(true)
		f.await(t, "a stale view", func(s ownedReport) bool { return s.Herdr != nil && s.Herdr.Stale && len(s.OwnedRuns) == 0 })
		f.relay.sever(false)
		f.await(t, "the run to return", func(s ownedReport) bool { return s.is(first, "working", "running") })
		settled, all := f.gets()
		if before == 0 || settled <= before {
			t.Fatalf("daemon get count %d then %d: the wrapper does not count the daemon's reads", before, settled)
		}
		// The launch's own reads show the user's commands are counted too.
		if all <= settled {
			t.Fatalf("get counts %d of %d: the wrapper does not count the user's commands", settled, all)
		}
		for range 5 {
			if got := f.status(t); !got.is(first, "working", "running") {
				t.Fatalf("status read = %+v", got.rows(first))
			}
			if out := f.cenci("widget-json"); !strings.Contains(out, first.address) {
				t.Fatalf("widget does not show %s: %s", first.address, out)
			}
		}
		if daemon, total := f.gets(); daemon != settled || total != all {
			t.Fatalf("10 status and widget reads changed the get counts from %d (daemon) of %d to %d of %d", settled, all, daemon, total)
		}
		t.Logf("daemon gets: %d before the forced epoch, %d after it, %d after 10 reads", before, settled, settled)
	})

	step("missed event", func(t *testing.T) {
		gets := f.daemonGets()
		f.relay.dropBlocked(first.address)
		at := time.Now()
		f.report(first, blocked)
		f.await(t, "the waiting run", func(s ownedReport) bool { return s.is(first, "waiting for input", "need-input") })
		elapsed := time.Since(at)
		subscribes, dropped, atDrop := f.relay.counts()
		if dropped != 1 {
			t.Fatalf("the relay dropped %d blocked events, want 1", dropped)
		}
		if subscribes <= atDrop {
			t.Fatalf("subscriptions %d, %d at the drop: the event was not recovered by a new subscription", subscribes, atDrop)
		}
		t.Logf("missed event recovered in %s, %d daemon gets", elapsed, f.daemonGets()-gets)
	})

	step("core restart", func(t *testing.T) {
		subscribes, _, _ := f.relay.counts()
		restarted, exited := make(chan error, 1), make(chan struct{})
		at := time.Now()
		go func() {
			defer close(exited)
			_, err := f.command(f.coreEnv, "", f.core, "server", "restart")
			restarted <- err
		}()
		// A failed step must not reach the cleanups while the restart still runs:
		// it could leave a Core behind the one they stop.
		defer func() { <-exited }()
		var complete, without bool
		f.await(t, "the run to wait again", func(s ownedReport) bool {
			select {
			case err := <-restarted:
				if err != nil {
					t.Fatal(err)
				}
				complete = true
			default:
			}
			rows := s.rows(first)
			without = without || len(rows) == 0
			for _, row := range rows {
				if row.Terminal != first.address || row.Name != first.name ||
					row.OwnedStatus != "waiting for input" && row.OwnedStatus != "unknown" {
					t.Fatalf("row during the restart = %+v", row)
				}
			}
			now, _, _ := f.relay.counts()
			return complete && now > subscribes && s.is(first, "waiting for input", "need-input")
		})
		t.Logf("Core restart recovered in %s (row absent meanwhile: %t)", time.Since(at), without)
	})

	step("no report", func(t *testing.T) {
		second = f.launch(43)
		if got := f.terminal(second.address); got.State != "live" || got.Status.State != "" {
			t.Fatalf("Core lists %s as %+v, want a live terminal with no report", second.address, got)
		}
		// One ordered stream: once this later change shows, the daemon has
		// applied the new terminal too.
		f.report(first, working)
		got := f.await(t, "the answered run", func(s ownedReport) bool { return s.is(first, "working", "running") })
		if rows := got.rows(second); len(rows) != 0 {
			t.Fatalf("a silent run has a status before a new epoch: %+v", rows)
		}
	})

	step("lost connection", func(t *testing.T) {
		// #43's client sends no report: no read may ever show it working or done.
		silent := func(s ownedReport) {
			t.Helper()
			for _, row := range s.rows(second) {
				if row.OwnedStatus != "unknown" || row.Status != "unknown" {
					t.Fatalf("the silent run shows %q (%s)", row.OwnedStatus, row.Status)
				}
			}
		}
		f.relay.sever(true)
		f.await(t, "a stale view with no owned row", func(s ownedReport) bool {
			silent(s)
			return s.Herdr != nil && s.Herdr.Stale && len(s.OwnedRuns) == 0
		})
		for _, run := range []ownedRunRef{first, second} {
			if got := f.runState(run); got != "unknown" {
				t.Fatalf("runs ls reads #%d as %q with Core lost, want unknown", run.number, got)
			}
		}
		out := f.prune()
		f.wantKept(t, out, 42)
		f.wantKept(t, out, 43)
		at := time.Now()
		f.relay.sever(false)
		// The new epoch also verifies the silent run, which only now shows.
		f.await(t, "both rows", func(s ownedReport) bool {
			silent(s)
			return s.is(first, "working", "running") && s.is(second, "unknown", "unknown")
		})
		t.Logf("lost connection recovered in %s", time.Since(at))
		out = f.prune()
		f.wantKept(t, out, 42)
		f.wantKept(t, out, 43)
		silent(f.status(t))
	})

	step("mixed clients", func(t *testing.T) {
		attention := func(want int) {
			t.Helper()
			if got := f.snapshot(t).Summary.NeedInput; got != want {
				t.Fatalf("summary.need_input = %d, want %d", got, want)
			}
		}
		shows := func(ownedStatus, status string) {
			t.Helper()
			got := f.await(t, "#43 "+ownedStatus, func(s ownedReport) bool { return s.is(second, ownedStatus, status) })
			if len(got.OwnedRuns) != 2 || len(got.Sessions) != 0 || !got.is(first, "working", "running") {
				t.Fatalf("want one row per run and no session: %+v, %d sessions", got.OwnedRuns, len(got.Sessions))
			}
		}
		f.notify(second, `{"hook_event_name":"UserPromptSubmit","session_id":"old-client"}`)
		shows("working", "running")
		f.notify(second, `{"hook_event_name":"Notification","session_id":"old-client","notification":{"type":"permission_prompt"}}`)
		shows("waiting for input", "need-input")
		attention(1)
		f.notify(second, `{"hook_event_name":"SessionEnd","session_id":"old-client","reason":"other"}`)
		shows("unknown", "unknown")
		attention(0)
		f.report(second, blocked)
		shows("waiting for input", "need-input")
		attention(1)

		// Both sources at once: the client's question is answered but its
		// follow-up event is lost, so Core's newer work clears the wait (#2099).
		f.report(second, done)
		shows("turn complete", "done")
		f.notify(second, `{"hook_event_name":"Notification","session_id":"older-client","notification":{"type":"permission_prompt"}}`)
		shows("waiting for input", "need-input")
		attention(1)
		f.report(second, working)
		shows("working", "running")
		attention(0)
		f.report(second, idle)
		// Its client still runs at its prompt, so the row never reads stopped.
		shows("interrupted", "unknown")
		attention(0)

		// The later steps expect a waiting run and no hook session.
		f.notify(second, `{"hook_event_name":"SessionEnd","session_id":"older-client","reason":"other"}`)
		f.report(second, blocked)
		shows("waiting for input", "need-input")
		attention(1)
	})

	step("lost terminal, surviving process", func(t *testing.T) {
		pid := f.standin(first)
		f.hc("kill", first.address)
		f.await(t, "an interrupted run", func(s ownedReport) bool { return s.is(first, "interrupted", "stopped") })
		if _, alive := capacity.ProbeProcess(pid); !alive {
			t.Fatal("the stand-in process did not survive the terminal")
		}
		if got := f.runState(first); got != "unknown" {
			t.Fatalf("runs ls reads the lost terminal as %q, want unknown", got)
		}
		out := f.prune()
		f.wantKept(t, out, 42)
		f.wantKept(t, out, 43)
	})

	step("control", func(t *testing.T) {
		if err := syscall.Kill(f.standin(first), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitWithin(t, ownedWait, "runs ls to read #42 as exited", func() bool { return f.runState(first) == "exited" })
		// The proven exit ends the run's hold, though Core still lists the ended
		// terminal and the daemon still publishes its row.
		if got := f.status(t); !got.is(first, "interrupted", "stopped") {
			t.Fatalf("the ended run's row before prune: %+v", got.rows(first))
		}
		out := f.prune()
		wantLine(t, out, `removed 42-work: stale, .*`)
		f.wantKept(t, out, 43)
		if f.exists(".worktrees", "42-work") {
			t.Error("42-work survived its run's proven exit")
		}
		f.hc("rm", first.address)
		// #43's row shows the view is live: a stale one has no owned row at all.
		f.await(t, "the removed terminal's row to go", func(s ownedReport) bool {
			return len(s.rows(first)) == 0 && s.is(second, "waiting for input", "need-input")
		})
	})

	step("kept shell", func(t *testing.T) {
		// The run has a row going in, so having none below is a change.
		if got := f.status(t); !got.is(second, "waiting for input", "need-input") {
			t.Fatalf("run before its shell is kept: %+v", got.rows(second))
		}
		pid := f.terminal(second.address).Pid
		f.hc("keep", second.address)
		subscribes, _, _ := f.relay.counts()
		f.hc("server", "stop")
		f.await(t, "a stale view", func(s ownedReport) bool { return s.Herdr != nil && s.Herdr.Stale && len(s.rows(second)) == 0 })
		gets := f.daemonGets()
		f.hc("server", "start")
		got := f.await(t, "a fresh epoch that looked at the terminals", func(s ownedReport) bool {
			now, _, _ := f.relay.counts()
			return s.Herdr != nil && !s.Herdr.Stale && now > subscribes && f.daemonGets() > gets
		})
		if after := f.terminal(second.address); after.State != "live" || after.Pid == pid {
			t.Fatalf("Core did not reopen a shell at %s: %+v, earlier pid %d", second.address, after, pid)
		}
		if rows := got.rows(second); len(rows) != 0 {
			t.Fatalf("a kept shell has a row: %+v", rows)
		}
		// The new epoch's verification may not be applied yet. The daemon runs one
		// pass at a time and an epoch's first looks at every terminal, so once a
		// run launched now has a row, #43 has been judged too.
		third := f.launch(44)
		f.report(third, working)
		got = f.await(t, "a run launched after the restart", func(s ownedReport) bool { return s.is(third, "working", "running") })
		if rows := got.rows(second); len(rows) != 0 {
			t.Fatalf("a kept shell has a row once verified: %+v", rows)
		}
		f.wantKept(t, f.prune(), 43)
		if rows := f.status(t).rows(second); len(rows) != 0 {
			t.Fatalf("a kept shell has a row: %+v", rows)
		}
	})
}
