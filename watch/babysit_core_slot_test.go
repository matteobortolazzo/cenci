package main_test

// Ticket #2125 (P184): the capacity slot of a Core repair on a real Herdr Core. A
// built `cenci babysit --once --backend herdr` launches a sandboxed ci-repair into
// the world of TestHerdrCoreOwnedRuns (its Core, daemon, checkout and stand-in
// container process), and `cenci dispatch status` and the admission ledger are
// read for the slot. Only `gh` and the sandbox boundary are faked. The third step
// puts a wrapper in front of `herdr-core` that holds `run` back, so the
// supervisor and `cenci run` can be killed while the terminal is still being
// spawned. The launch grace itself is covered by internal/refinerun's slot tests.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
)

const (
	slotPR   = 42
	slotRepo = "acme/widgets"
)

// slotWorld is an ownedWorld with one supervised pull request and a `herdr-core`
// that can hold a spawn back.
type slotWorld struct {
	*ownedWorld
	checks, stateDir, runLog, delay, config, name string
}

func newSlotWorld(t *testing.T, core string) *slotWorld {
	t.Helper()
	f := newOwnedWorld(t, core)
	dir := t.TempDir()
	w := &slotWorld{ownedWorld: f,
		checks: filepath.Join(dir, "checks.json"), stateDir: filepath.Join(dir, "babysit"),
		runLog: filepath.Join(dir, "runs"), delay: filepath.Join(dir, "delay"), config: filepath.Join(dir, "config.json"),
		name: refinerun.Key{Repo: slotRepo, Issue: slotPR, Workflow: refinerun.WorkflowCIRepair}.TerminalName()}
	q := exectest.ShellQuote
	if err := os.Mkdir(w.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}

	pr := filepath.Join(dir, "pr.json")
	f.write(pr, `{"number":42,"title":"Change","state":"OPEN","headRefName":"fix/slot","headRefOid":"0123456789abcdef0123456789abcdef01234567",`+
		`"url":"https://github.com/acme/widgets/pull/42","closingIssuesReferences":[],"isCrossRepository":false,"baseRefName":"main"}`)
	f.script("gh", `case "$1 $2" in
  "repo view") echo `+slotRepo+` ;;
  "pr view") cat `+q(pr)+` ;;
  "pr checks") cat `+q(w.checks)+` ;;
  api\ repos/*/comments*|api\ repos/*/reviews*) echo '[]' ;;
  "api graphql") echo '{"data":{"repository":{"defaultBranchRef":{"name":"main"},"n42":{"__typename":"PullRequest","state":"OPEN","merged":false}}}}' ;;
  *) exit 1 ;;
esac
`)
	// Every `run` records this wrapper and `cenci run`, its parent. While the
	// delay file exists it waits, for two minutes at most, before reaching Core.
	f.script("herdr-core", `if [ "$1" = --json ] && [ "$2" = run ]; then
  printf '%s %s\n' "$$" "$PPID" >> `+q(w.runLog)+`
  n=0
  while [ -e `+q(w.delay)+` ]; do
    n=$((n+1)); [ "$n" -lt 2400 ] || exit 1
    sleep 0.05
  done
fi
exec `+q(core)+` "$@"
`)
	// The fake runtime of newOwnedWorld walks every terminal directory, and fails
	// an orphan scan while there is none: this one matches no launch.
	f.write(filepath.Join(f.terms, "none", "id"), "none\n")
	f.write(w.config, `{"dispatch":{"concurrencyCap":3,"repos":[{"repo":"`+slotRepo+`","dir":`+strconv.Quote(f.root)+`,"session":"work"}]}}`)

	// A wrapper still held back when the test ends must not spawn a terminal
	// while Core is being stopped. Registered last, so it runs first.
	t.Cleanup(func() {
		if _, err := os.Stat(w.delay); err != nil {
			return
		}
		for _, run := range w.runs(t) {
			_ = syscall.Kill(run.wrapper, syscall.SIGKILL)
		}
	})
	return w
}

// setChecks sets the pull request's one check: "fail" asks for a repair, "pass"
// asks for none.
func (w *slotWorld) setChecks(bucket, state string) {
	w.t.Helper()
	w.write(w.checks, `[{"bucket":"`+bucket+`","name":"test","state":"`+state+`"}]`)
}

func (w *slotWorld) babysitArgs() []string {
	return []string{"babysit", strconv.Itoa(slotPR), "--agent", "claude", "--once", "--backend", "herdr",
		"--state-dir", w.stateDir, "--dir", w.root}
}

// tick is one finished supervisor process.
func (w *slotWorld) tick() {
	w.t.Helper()
	w.cenci(w.babysitArgs()...)
}

// rearm arms a new supervisor the way a user does after one died, which clears
// the dead one's lock (--once does not), waits for its first tick to find the
// repair's slot held, and stops it.
func (w *slotWorld) rearm(t *testing.T) {
	t.Helper()
	out := w.cenci("babysit", strconv.Itoa(slotPR), "--agent", "claude", "--backend", "herdr", "--interval", "1h",
		"--state-dir", w.stateDir, "--dir", w.root)
	defer w.cenci("babysit", "stop", strconv.Itoa(slotPR), "--state-dir", w.stateDir)
	_, path, ok := strings.Cut(strings.TrimSpace(out), "Supervisor log: ")
	if !ok {
		t.Fatalf("arm printed %q, want the supervisor log", out)
	}
	var log []byte
	defer func() {
		if t.Failed() {
			t.Logf("new supervisor:\n%s", log)
		}
		// The next arm's log starts empty.
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	}()
	waitWithin(t, ownedWait, "the new supervisor to find the slot held", func() bool {
		var err error
		if log, err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(log), "still holds this PR's ci-repair worker, no new window opened")
	})
}

// spawn is one recorded `herdr-core run`: the wrapper and its `cenci run`.
type spawn struct{ wrapper, cenciRun int }

func (w *slotWorld) runs(t *testing.T) []spawn {
	t.Helper()
	data, err := os.ReadFile(w.runLog)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var runs []spawn
	for _, line := range strings.Split(string(data), "\n") {
		var s spawn
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		s.wrapper, _ = strconv.Atoi(fields[0])
		s.cenciRun, _ = strconv.Atoi(fields[1])
		if s.wrapper > 1 && s.cenciRun > 1 {
			runs = append(runs, s)
		}
	}
	return runs
}

// live are the addresses of Core's live terminals carrying the repair's name.
func (w *slotWorld) live() []string {
	w.t.Helper()
	var list struct {
		Terminals []struct{ Address, Name, State string }
	}
	if err := json.Unmarshal([]byte(w.hc("ls", "--json")), &list); err != nil {
		w.t.Fatal(err)
	}
	var addresses []string
	for _, term := range list.Terminals {
		if term.Name == w.name && term.State == "live" {
			addresses = append(addresses, term.Address)
		}
	}
	return addresses
}

// onlyWorker waits for the repair's one live terminal and its stand-in process.
func (w *slotWorld) onlyWorker() ownedRunRef {
	w.t.Helper()
	var addresses []string
	waitWithin(w.t, ownedWait, "the repair's terminal", func() bool {
		addresses = w.live()
		return len(addresses) > 0
	})
	if len(addresses) != 1 {
		w.t.Fatalf("live repair terminals = %q, want one", addresses)
	}
	run := ownedRunRef{number: slotPR, address: addresses[0], name: w.name}
	waitForFile(w.t, filepath.Join(w.terms, run.address, "standin"), 30*time.Second)
	return run
}

// slot is the admission ledger's one entry for the repository, or nil.
func (w *slotWorld) slot() *capacity.Entry {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.stateHome, "cenci", "capacity", "ledger.json"))
	if err != nil {
		w.t.Fatal(err)
	}
	var ledger struct{ Entries []capacity.Entry }
	if err := json.Unmarshal(data, &ledger); err != nil {
		w.t.Fatal(err)
	}
	if len(ledger.Entries) > 1 {
		w.t.Fatalf("ledger entries = %+v, want one at most", ledger.Entries)
	}
	if len(ledger.Entries) == 0 {
		return nil
	}
	e := ledger.Entries[0]
	if e.Kind != capacity.KindCIRepair || e.Ticket != slotPR || e.Repo != slotRepo || !e.Core() {
		w.t.Fatalf("ledger entry = %+v, want the Core ci-repair of #%d", e, slotPR)
	}
	return &e
}

// wantUsed reads the slot count the user sees.
func (w *slotWorld) wantUsed(t *testing.T, used int) {
	t.Helper()
	wantLine(t, w.cenci("dispatch", "status", "--dir", w.root, "--config", w.config), `capacity: `+strconv.Itoa(used)+`/3 slots`)
}

// wantHeld asserts the slot is still the one of holder and nothing else spawned.
func (w *slotWorld) wantHeld(t *testing.T, holder string, spawns int) {
	t.Helper()
	if e := w.slot(); e == nil || e.HolderID != holder {
		t.Fatalf("ledger entry = %+v, want the slot of %s still held", e, holder)
	}
	if got := w.runs(t); len(got) != spawns {
		t.Fatalf("herdr-core run calls = %d, want %d: no second writer", len(got), spawns)
	}
	w.wantUsed(t, 1)
}

// TestHerdrCoreBabysitSlots proves that a Core repair counts once, frees its slot
// once after its exit, and keeps it when the launch is killed during the spawn.
// The steps share one world and run in order.
func TestHerdrCoreBabysitSlots(t *testing.T) {
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Herdr Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	w := newSlotWorld(t, core)
	step := func(name string, body func(t *testing.T)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) {
			// Fixture failures must stop the subtest that caused them.
			outer := w.t
			w.t = t
			defer func() { w.t = outer }()
			body(t)
		}) {
			t.FailNow()
		}
	}
	var first ownedRunRef

	step("a running repair counts once", func(t *testing.T) {
		w.setChecks("fail", "FAILURE")
		w.tick()
		first = w.onlyWorker()
		entry := w.slot()
		if entry == nil {
			t.Fatal("no slot is held for the launched repair")
		}
		// The daemon publishes the run too: it must not be counted a second time.
		w.await(t, "the running repair", func(s ownedReport) bool { return s.is(first, "working", "running") })
		w.wantHeld(t, entry.HolderID, 1)
		w.tick()
		w.wantHeld(t, entry.HolderID, 1)
	})

	step("its exit frees the slot once", func(t *testing.T) {
		pid := w.standin(first)
		w.hc("kill", first.address)
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitWithin(t, ownedWait, "runs ls to read the repair as exited", func() bool { return w.runState(first) == "exited" })
		// The repair pushed: the next tick has nothing left to launch.
		w.setChecks("pass", "SUCCESS")
		w.tick()
		if e := w.slot(); e != nil {
			t.Fatalf("ledger entry = %+v after the exit, want the slot freed", e)
		}
		w.wantUsed(t, 0)
		w.tick()
		if e := w.slot(); e != nil {
			t.Fatalf("ledger entry = %+v after a second tick, want none", e)
		}
		if got := w.runs(t); len(got) != 1 {
			t.Fatalf("herdr-core run calls = %d, want 1", len(got))
		}
		w.wantUsed(t, 0)
	})

	step("a launch killed during the spawn keeps its slot", func(t *testing.T) {
		w.setChecks("fail", "FAILURE")
		w.write(w.delay, "")

		log, err := os.Create(filepath.Join(t.TempDir(), "supervisor.log"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if t.Failed() {
				data, _ := os.ReadFile(log.Name())
				t.Logf("killed supervisor:\n%s", data)
			}
			_ = log.Close()
		}()
		supervisor := exec.Command(binaryPath, w.babysitArgs()...)
		supervisor.Dir, supervisor.Env = w.root, w.userEnv
		supervisor.Stdout, supervisor.Stderr = log, log
		if err := supervisor.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- supervisor.Wait() }()
		defer func() { _ = supervisor.Process.Kill() }()

		waitWithin(t, ownedWait, "the spawn to be held back", func() bool { return len(w.runs(t)) == 2 })
		held := w.runs(t)[1]
		status, err := os.ReadFile("/proc/" + strconv.Itoa(held.cenciRun) + "/status")
		if err != nil || !strings.Contains(string(status), "\nPPid:\t"+strconv.Itoa(supervisor.Process.Pid)+"\n") {
			t.Fatalf("process %d is not the supervisor's `cenci run`: %v", held.cenciRun, err)
		}
		if err := supervisor.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(held.cenciRun, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if err := <-exited; err == nil {
			t.Fatal("the supervisor ended on its own, not by the kill")
		}
		waitWithin(t, ownedWait, "`cenci run` to die", func() bool {
			_, alive := capacity.ProbeProcess(held.cenciRun) // a zombie is not alive
			return !alive
		})

		if got := w.live(); len(got) != 0 {
			t.Fatalf("live repair terminals = %q while the spawn is held back, want none", got)
		}
		entry := w.slot()
		if entry == nil {
			t.Fatal("the killed launch left no slot")
		}
		w.wantHeld(t, entry.HolderID, 2)
		// A new supervisor reconciles the ledger before the terminal exists.
		w.rearm(t)
		w.wantHeld(t, entry.HolderID, 2)

		if err := os.Remove(w.delay); err != nil {
			t.Fatal(err)
		}
		second := w.onlyWorker()
		if second.address == first.address {
			t.Fatalf("the delayed terminal reuses %s", first.address)
		}
		w.wantHeld(t, entry.HolderID, 2)
		w.rearm(t)
		w.wantHeld(t, entry.HolderID, 2)
		if got := w.live(); len(got) != 1 || got[0] != second.address {
			t.Fatalf("live repair terminals = %q, want only %s", got, second.address)
		}
	})
}
