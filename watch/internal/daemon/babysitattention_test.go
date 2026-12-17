package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	tmuxfe "github.com/matteobortolazzo/cenci/watch/v2/internal/frontend/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// The babysit attention scan (#1711) turns each supervisor in the `launch target
// missing` hold into one synthetic `failed` entry, read from the babysit state
// files off the loop. These tests drive it through the daemon and
// buildSnapshot against real state files under a temp XDG_STATE_HOME.

const holdReason = "launch target missing"

// holdBody is a state file in the launch-target hold.
func holdBody(repo, pr, session, socket string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"pr":%q,"repo":%q,"status":"needs-input","holdReason":%q,`+
		`"holdDetail":"session %s on %s is gone","launchSession":%q,"launchSocket":%q}`,
		pr, repo, holdReason, session, socket, session, socket)
}

// runningBody is a supervisor state file with no hold.
func runningBody(repo, pr string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"pr":%q,"repo":%q,"status":"running"}`, pr, repo)
}

// writeBabysitState writes body as the host state file of (repo, pr).
func writeBabysitState(t *testing.T, stateHome, repo, pr, body string) string {
	t.Helper()
	path := hostStateFile(stateHome, repo, pr)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// newAttentionDaemon is a daemon with the real babysit.TargetHolds scanner wired
// over a temp state home and the synchronous off-loop runner.
func newAttentionDaemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	d := newTestDaemon(&tmuxtest.MockClient{})
	d.babysitHolds = babysit.TargetHolds
	return d, stateHome
}

// scan runs one scan to completion: the off-loop read, then the apply on the loop.
func scan(d *Daemon) {
	d.startBabysitAttention()
	d.applyBabysitAttention(<-d.babysitResults)
}

// attentionNames is the window name of every snapshot entry, in order.
func attentionNames(d *Daemon) []string {
	snap := d.buildSnapshot()
	names := make([]string, 0, len(snap.Windows))
	for _, w := range snap.Windows {
		names = append(names, w.WindowName)
	}
	return names
}

func requireNames(t *testing.T, d *Daemon, want ...string) {
	t.Helper()
	got := attentionNames(d)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("snapshot windows = %q, want %q", got, want)
	}
}

// P11, P18: a supervisor in the hold shows up as one failed entry, counted in the
// summary, and the entry is gone once the supervisor leaves the hold or its state.
func TestBabysitAttention_EntryAppearsAndClears(t *testing.T) {
	d, stateHome := newAttentionDaemon(t)
	path := writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/run/cenci/cenci"))

	scan(d)

	snap := d.buildSnapshot()
	if len(snap.Windows) != 1 {
		t.Fatalf("windows = %+v, want exactly one entry", snap.Windows)
	}
	w := snap.Windows[0]
	if w.WindowName != "o/r#42 babysit target missing" || w.Status != "failed" {
		t.Errorf("entry = {%q, %q}, want {%q, failed}", w.WindowName, w.Status, "o/r#42 babysit target missing")
	}
	if snap.Summary.Total != 1 || snap.Summary.Failed != 1 {
		t.Errorf("summary = %+v, want Total 1 and Failed 1", snap.Summary)
	}

	// The supervisor leaves the hold: the state stays, the entry goes.
	writeBabysitState(t, stateHome, "o/r", "42", runningBody("o/r", "42"))
	scan(d)
	requireNames(t, d)
	if snap := d.buildSnapshot(); snap.Summary.Total != 0 || snap.Summary.Failed != 0 {
		t.Errorf("summary = %+v after the hold cleared, want zero", snap.Summary)
	}

	// Back in the hold, then the state is removed (stop): the entry goes again.
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/run/cenci/cenci"))
	scan(d)
	requireNames(t, d, "o/r#42 babysit target missing")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	scan(d)
	requireNames(t, d)
}

// The overlay is appended after the dispatch attention entries and counted
// through the same status rule, so the two stay independent.
func TestBabysitAttention_AppendedAfterDispatchAttention(t *testing.T) {
	d, stateHome := newAttentionDaemon(t)
	d.attention = []ipc.WindowState{{WindowName: "7-implement", Status: "failed"}}
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))

	scan(d)

	requireNames(t, d, "7-implement", "o/r#42 babysit target missing")
	if snap := d.buildSnapshot(); snap.Summary.Total != 2 || snap.Summary.Failed != 2 {
		t.Errorf("summary = %+v, want Total 2 and Failed 2", snap.Summary)
	}
	// A dispatch overlay update replaces only its own list.
	d.attention = nil
	requireNames(t, d, "o/r#42 babysit target missing")
}

// P30: supervisors of one repo on different sockets are surfaced independently,
// in repo then numeric PR order.
func TestBabysitAttention_TwoSocketsInOneRepoGiveTwoEntries(t *testing.T) {
	d, stateHome := newAttentionDaemon(t)
	writeBabysitState(t, stateHome, "o/r", "10", holdBody("o/r", "10", "main", "/run/b/cenci"))
	writeBabysitState(t, stateHome, "o/r", "9", holdBody("o/r", "9", "main", "/run/a/cenci"))
	writeBabysitState(t, stateHome, "a/z", "3", holdBody("a/z", "3", "s", "/run/c/cenci"))
	writeBabysitState(t, stateHome, "o/r", "11", runningBody("o/r", "11"))

	scan(d)

	requireNames(t, d, "a/z#3 babysit target missing", "o/r#9 babysit target missing", "o/r#10 babysit target missing")

	// One of the two leaves the hold; the other stays.
	writeBabysitState(t, stateHome, "o/r", "9", runningBody("o/r", "9"))
	scan(d)
	requireNames(t, d, "a/z#3 babysit target missing", "o/r#10 babysit target missing")
}

// logLinesAbout counts the log lines that name the file.
func logLinesAbout(buf interface{ String() string }, file string) int {
	n := 0
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, filepath.Base(file)) {
			n++
		}
	}
	return n
}

// P31: a state file that cannot be read is skipped with one log line, adds no
// entry and does not fail the scan; it is logged again only after having been
// readable or gone.
func TestBabysitAttention_UnreadableFileIsLoggedOnceAndSkipped(t *testing.T) {
	buf := captureLog(t)
	d, stateHome := newAttentionDaemon(t)
	bad := writeBabysitState(t, stateHome, "o/r", "5", `{not json`)
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))

	scan(d)
	scan(d)
	scan(d)

	requireNames(t, d, "o/r#42 babysit target missing")
	if n := logLinesAbout(buf, bad); n != 1 {
		t.Fatalf("log lines naming %s = %d after 3 scans, want exactly 1\nlog:\n%s", filepath.Base(bad), n, buf.String())
	}

	// Readable again, then unreadable again: logged a second time.
	writeBabysitState(t, stateHome, "o/r", "5", runningBody("o/r", "5"))
	scan(d)
	if n := logLinesAbout(buf, bad); n != 1 {
		t.Fatalf("log lines naming %s after it became readable = %d, want still 1", filepath.Base(bad), n)
	}
	writeBabysitState(t, stateHome, "o/r", "5", `{not json`)
	scan(d)
	scan(d)
	if n := logLinesAbout(buf, bad); n != 2 {
		t.Fatalf("log lines naming %s after it broke again = %d, want 2\nlog:\n%s", filepath.Base(bad), n, buf.String())
	}

	// Gone, then back unreadable: logged a third time.
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	scan(d)
	writeBabysitState(t, stateHome, "o/r", "5", `{not json`)
	scan(d)
	if n := logLinesAbout(buf, bad); n != 3 {
		t.Fatalf("log lines naming %s after it vanished and returned = %d, want 3", filepath.Base(bad), n)
	}
	requireNames(t, d, "o/r#42 babysit target missing")
}

// A scan that cannot list the state directory keeps what the previous scan found,
// and the next good scan replaces it.
func TestBabysitAttention_ListingErrorKeepsPreviousEntries(t *testing.T) {
	buf := captureLog(t)
	d, stateHome := newAttentionDaemon(t)
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))
	scan(d)
	requireNames(t, d, "o/r#42 babysit target missing")

	failing := true
	d.babysitHolds = func(dir string) ([]babysit.TargetHold, []string, error) {
		if failing {
			return nil, nil, errors.New("list babysit state directory: input/output error")
		}
		return babysit.TargetHolds(dir)
	}
	scan(d)

	requireNames(t, d, "o/r#42 babysit target missing")
	if !strings.Contains(buf.String(), "input/output error") {
		t.Errorf("log = %q, want the listing error reported", buf.String())
	}

	failing = false
	writeBabysitState(t, stateHome, "o/r", "42", runningBody("o/r", "42"))
	scan(d)
	requireNames(t, d)
}

// A scan that panics is a failed scan (#1939): the holds the daemon already applied
// stay (a zero result would wipe them), the failure is logged once with the panic
// value, and the next good scan replaces the entries as usual.
func TestBabysitAttention_APanickingScanKeepsThePreviousEntries(t *testing.T) {
	buf := captureLog(t)
	d, stateHome := newAttentionDaemon(t)
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))
	scan(d)
	requireNames(t, d, "o/r#42 babysit target missing")

	d.babysitHolds = func(string) ([]babysit.TargetHold, []string, error) {
		panic("corrupt state file\nforged: line https://user:secret@example.com/x")
	}
	scan(d)
	scan(d)

	requireNames(t, d, "o/r#42 babysit target missing")
	if n := strings.Count(buf.String(), "babysit-attention: scan failed"); n != 1 {
		t.Errorf("log = %q, want one scan-failed line", buf.String())
	}
	const want = "babysit-attention: scan failed, keeping the previous entries: panic: corrupt state file forged: line <url>"
	if !hasLine(buf.String(), want) {
		t.Errorf("log has no sanitized %q line; log:\n%s", want, buf)
	}
	if strings.Contains(buf.String(), "secret") || strings.Contains(buf.String(), "\nforged") {
		t.Errorf("the panic text reached the log unsanitized:\n%s", buf)
	}

	d.babysitHolds = babysit.TargetHolds
	writeBabysitState(t, stateHome, "o/r", "42", runningBody("o/r", "42"))
	scan(d)
	requireNames(t, d)
}

// A scan in flight is never doubled: a second start while the first has not been
// applied neither runs the seam again nor queues a second result.
func TestBabysitAttention_AtMostOneScanInFlight(t *testing.T) {
	d, _ := newAttentionDaemon(t)
	var calls atomic.Int32
	d.babysitHolds = func(string) ([]babysit.TargetHold, []string, error) {
		calls.Add(1)
		return nil, nil, nil
	}

	d.startBabysitAttention()
	d.startBabysitAttention()
	if got := calls.Load(); got != 1 {
		t.Fatalf("seam calls = %d with a scan unapplied, want 1", got)
	}
	d.applyBabysitAttention(<-d.babysitResults)

	d.startBabysitAttention()
	if got := calls.Load(); got != 2 {
		t.Fatalf("seam calls = %d after the first was applied, want 2", got)
	}
	d.applyBabysitAttention(<-d.babysitResults)
}

// installHostSeams wires the real scanner: the production daemon reads babysit
// state files, without any test seam.
func TestInstallHostSeams_InstallsTheRealBabysitHoldScanner(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))

	d := newTestDaemon(&tmuxtest.MockClient{})
	d.installHostSeams(func(string, string) bool { return true })
	scan(d)

	requireNames(t, d, "o/r#42 babysit target missing")
}

// newDaemon leaves the scanner inert, so a newDaemon-based daemon (every test, and
// Run before installHostSeams) never reads the state directory. The control runs
// the same loop with the scanner wired and sees the entry, so the empty snapshot
// is the seam's doing and not a fixture that cannot produce one.
func TestBabysitAttention_NewDaemonNeverScans(t *testing.T) {
	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))
	orig := babysitAttentionInterval
	babysitAttentionInterval = 10 * time.Millisecond
	t.Cleanup(func() { babysitAttentionInterval = orig })

	build := func() *Daemon {
		cfg := testConfig()
		return newDaemon(cfg, tmuxfe.New(cfg, &tmuxtest.MockClient{}), make(chan ipc.HookEvent, 1), &mockReaper{})
	}

	inert := build()
	runLoop(t, inert, nil, 200*time.Millisecond)
	requireNames(t, inert)

	var scans atomic.Int32
	wired := build()
	wired.babysitHolds = func(dir string) ([]babysit.TargetHold, []string, error) {
		scans.Add(1)
		return babysit.TargetHolds(dir)
	}
	// Three scans: the one at loop start and at least two ticks of the interval.
	runLoop(t, wired, func() bool { return scans.Load() >= 3 }, 5*time.Second)
	if scans.Load() < 3 {
		t.Fatalf("scans = %d, want the startup scan and the interval ticks", scans.Load())
	}
	requireNames(t, wired, "o/r#42 babysit target missing")
}

// Only a change is broadcast: an unchanged scan sends nothing, and a change sends
// the new snapshot. The client connects after the first broadcast, so it reads that
// snapshot from the server's cache and is registered for the ones that follow.
func TestBabysitAttention_BroadcastsOnlyOnChange(t *testing.T) {
	dir, err := os.MkdirTemp("", "cenci")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	srv, err := ipc.NewServer(filepath.Join(dir, "b.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Accept(ctx)

	d, stateHome := newAttentionDaemon(t)
	d.ipc = srv
	writeBabysitState(t, stateHome, "o/r", "42", holdBody("o/r", "42", "main", "/s"))
	scan(d) // changed: broadcast #1

	client, err := watch.Dial(filepath.Join(dir, "b.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	time.AfterFunc(5*time.Second, func() { _ = client.Close() })
	first, err := client.ReadSnapshot()
	if err != nil || len(first.Windows) != 1 {
		t.Fatalf("first snapshot = %+v, err %v, want the one entry", first, err)
	}

	scan(d) // unchanged: nothing sent
	writeBabysitState(t, stateHome, "o/r", "42", runningBody("o/r", "42"))
	scan(d) // changed: broadcast #2

	second, err := client.ReadSnapshot()
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if len(second.Windows) != 0 {
		t.Fatalf("second snapshot = %+v, want the cleared state: the unchanged scan must not have broadcast", second.Windows)
	}
}
