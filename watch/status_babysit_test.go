package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// --- babysit section, widget count and the read-only rule (#1713) -------------

const (
	fixtureNextCheck = "2026-12-13T12:00:00Z"
	// The needs-input fixture's recorded wait, in the words recordNeedsInput stores.
	fixtureWaitReason   = "merge-repair attempts exhausted"
	fixtureClearCommand = "cenci babysit reset 4242"
)

// babysitWorld is one isolated run environment for the babysit-reading
// commands: its own home, config, state and socket directories, and a counting
// `gh` shim first on PATH, so a command that reaches GitHub is caught.
type babysitWorld struct {
	t         *testing.T
	root      string
	stateHome string
	stateDir  string
	ghLog     string
	// extraEnv is appended to the child environment, so a later entry wins over an earlier
	// one of the same name.
	extraEnv []string
}

func newBabysitWorld(t *testing.T) *babysitWorld {
	t.Helper()
	root, err := os.MkdirTemp("", "cenci") // shallow: it also holds unix sockets
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	w := &babysitWorld{t: t, root: root, stateHome: filepath.Join(root, "state"), ghLog: filepath.Join(root, "gh-calls")}
	w.stateDir = filepath.Join(w.stateHome, "cenci", "babysit")
	for _, dir := range []string{w.stateDir, filepath.Join(root, "run"), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shim := "#!/bin/sh\necho \"$@\" >> '" + w.ghLog + "'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(root, "bin", "gh"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	return w
}

// env is the child environment: ambient gh credentials are neutralized as well,
// so a gh that escaped the shim could not authenticate (test-isolation.md).
func (w *babysitWorld) env(sandbox string) []string {
	return append([]string{
		"PATH=" + filepath.Join(w.root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + filepath.Join(w.root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(w.root, "config"),
		"XDG_STATE_HOME=" + w.stateHome,
		"CENCI_SOCKET_DIR=" + filepath.Join(w.root, "run"),
		"CENCI_SANDBOX=" + sandbox,
		"GH_TOKEN=", "GITHUB_TOKEN=", "GH_ENTERPRISE_TOKEN=", "GITHUB_ENTERPRISE_TOKEN=", "GH_HOST=",
		"GH_CONFIG_DIR=" + filepath.Join(w.root, "ghconfig"),
	}, w.extraEnv...)
}

type worldRun struct {
	stdout, stderr string
	code           int
}

func (w *babysitWorld) run(sandbox string, args ...string) worldRun {
	w.t.Helper()
	cmd := exec.Command(binaryPath, args...)
	cmd.Env = w.env(sandbox)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			w.t.Fatalf("run %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return worldRun{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// statusArgs reads no daemon: both sockets are nobody's.
func (w *babysitWorld) statusArgs() []string {
	return []string{"status", "-socket", filepath.Join(w.root, "nope.sock"), "-event-socket", filepath.Join(w.root, "nope-events.sock")}
}

func (w *babysitWorld) writeState(repo, pr, body string) {
	w.t.Helper()
	sum := sha256.Sum256([]byte(repo))
	path := filepath.Join(w.stateDir, hex.EncodeToString(sum[:6])+"-"+pr+".json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *babysitWorld) writeRaw(name, body string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.stateDir, name), []byte(body), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// startSupervisor starts a throwaway process whose command line is `babysit <pr>`, the PR
// as the token right after babysit, which is what the supervisor ownership check reads
// (#1987), and returns it. The test owns the process and reaps it; its pid is never the
// test runner's own. sleep adds the trailing 300 to the PR as seconds.
func (w *babysitWorld) startSupervisor(pr string) *exec.Cmd {
	w.t.Helper()
	cmd := exec.Command("sleep", "300")
	cmd.Args = []string{"babysit", pr, "300"}
	if err := cmd.Start(); err != nil {
		w.t.Fatalf("start fake supervisor: %v", err)
	}
	w.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// writeNeedsInput records a needs-input supervisor for o/r PR pr owned by proc.
func (w *babysitWorld) writeNeedsInput(pr string, proc *exec.Cmd) {
	w.t.Helper()
	w.writeState("o/r", pr, fmt.Sprintf(
		`{"schemaVersion":2,"pr":%q,"repo":"o/r","agent":"claude","pid":%d,"status":"needs-input","updatedAt":%q,`+
			`"currentDelaySeconds":900,"nextCheckAt":%q,"waitReasonSupport":true,"waitReason":%q,"clearCommand":%q}`,
		pr, proc.Process.Pid, time.Now().UTC().Format(time.RFC3339), fixtureNextCheck, fixtureWaitReason, "cenci babysit reset "+pr))
}

// breakStateDir replaces the state directory with a file, so listing it fails.
func (w *babysitWorld) breakStateDir() {
	w.t.Helper()
	if err := os.RemoveAll(w.stateDir); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(w.stateDir, []byte("not a directory"), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

const stoppedFixture = `{"schemaVersion":2,"pr":"7","repo":"o/r","agent":"claude","status":"stopped","updatedAt":"2026-12-01T10:00:00Z"}`

func (w *babysitWorld) ghCalls() int {
	data, err := os.ReadFile(w.ghLog)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

// broadcast serves snap on a throwaway socket and returns its path.
func (w *babysitWorld) broadcast(snap ipc.StateSnapshot) string {
	w.t.Helper()
	socket := filepath.Join(w.root, "w.sock")
	srv, err := ipc.NewServer(socket)
	if err != nil {
		w.t.Fatalf("NewServer: %v", err)
	}
	w.t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	w.t.Cleanup(cancel)
	go srv.Accept(ctx)
	time.Sleep(20 * time.Millisecond)
	srv.Broadcast(snap)
	time.Sleep(20 * time.Millisecond)
	return socket
}

var runningSnapshot = ipc.StateSnapshot{
	Windows: []ipc.WindowState{{Session: "sess-a", WindowIndex: "0", WindowName: "77-implement", Status: "running"}},
	Summary: ipc.StatusSummary{Total: 1, Running: 1},
}

// P6: `cenci status` prints a `babysit:` section with one compact line per row.
func TestStatusBabysitSectionPrintsOneLinePerRow(t *testing.T) {
	w := newBabysitWorld(t)
	w.writeState("o/r", "7", stoppedFixture)
	w.writeNeedsInput("4242", w.startSupervisor("4242"))
	w.writeRaw("deadbeef0000-9.json", "{not json")

	got := w.run("", w.statusArgs()...)

	if got.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr = %q", got.code, got.stderr)
	}
	// Rows sort by repo then PR; an unreadable file has no repo, so it comes first.
	want := "babysit:\n" +
		"  #9 ? state unreadable; next: -\n" +
		"  #7 o/r not running; next: -\n" +
		"  #4242 o/r needs-input; hold: " + fixtureWaitReason + "; next: " + fixtureNextCheck + "\n"
	if !strings.HasSuffix(got.stdout, want) {
		t.Errorf("output does not end with the babysit section.\nwant suffix:\n%s\ngot:\n%s", want, got.stdout)
	}
}

// Nothing armed, an unlistable directory and a sandbox each have their own
// one-line section, and none of them fails the command.
func TestStatusBabysitSectionOneLineStates(t *testing.T) {
	t.Run("none armed", func(t *testing.T) {
		w := newBabysitWorld(t)
		got := w.run("", w.statusArgs()...)
		if got.code != 0 || !strings.HasSuffix(got.stdout, "babysit: none\n") {
			t.Errorf("code %d, output:\n%s\nwant exit 0 and a final `babysit: none` line", got.code, got.stdout)
		}
	})

	t.Run("directory cannot be listed", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.breakStateDir()
		got := w.run("", w.statusArgs()...)
		lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
		last := lines[len(lines)-1]
		if got.code != 0 || !strings.HasPrefix(last, "babysit: unavailable (") || !strings.HasSuffix(last, ")") {
			t.Errorf("code %d, last line %q, want exit 0 and `babysit: unavailable (<reason>)`", got.code, last)
		}
	})

	t.Run("sandbox", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.writeState("o/r", "7", stoppedFixture)
		got := w.run("1", w.statusArgs()...)
		if got.code != 0 || !strings.HasSuffix(got.stdout, "babysit: host only\n") {
			t.Errorf("code %d, output:\n%s\nwant exit 0 and a final `babysit: host only` line", got.code, got.stdout)
		}
		if strings.Contains(got.stdout, "#7") {
			t.Errorf("a sandbox printed a babysit row:\n%s", got.stdout)
		}
	})
}

// statusAgainst runs `cenci status` in w's world, reading the daemon socket ("" reads none).
func (w *babysitWorld) statusAgainst(sandbox, socket string) worldRun {
	w.t.Helper()
	if socket == "" {
		return w.run(sandbox, w.statusArgs()...)
	}
	return w.run(sandbox, "status", "-socket", socket, "-event-socket", filepath.Join(w.root, "nope-events.sock"))
}

// serveCorrupt serves a snapshot that never decodes, and returns its socket path.
func (w *babysitWorld) serveCorrupt() string {
	w.t.Helper()
	socket := filepath.Join(w.root, "c.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		w.t.Fatalf("listen: %v", err)
	}
	w.t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = conn.Write([]byte("{this is not valid json"))
			}()
		}
	}()
	return socket
}

// recoveryHostFile is the name of the host-private summary file the daemon writes in
// <state>/cenci/babysit-recovery (#1937), holding {"schema":1,"summary":<the object>}. It
// is the same shape internal/daemon's babysitrecoverfile_test.go pins.
const recoveryHostFile = "summary.json"

func (w *babysitWorld) recoveryDir() string {
	return filepath.Join(w.stateHome, "cenci", "babysit-recovery")
}

// writeRecoveryFile writes raw as the host summary file, as the daemon would (0600 in a 0700
// directory).
func (w *babysitWorld) writeRecoveryFile(raw string) {
	w.t.Helper()
	if err := os.MkdirAll(w.recoveryDir(), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.recoveryDir(), recoveryHostFile), []byte(raw), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// recoveryFile is a valid host summary file body for r.
func recoveryFile(t *testing.T, r *watch.BabysitRecovery) string {
	t.Helper()
	body, err := json.Marshal(struct {
		Schema  int                    `json:"schema"`
		Summary *watch.BabysitRecovery `json:"summary"`
	}{1, r})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// socketCounts is what the broadcast carries of r: the counts and the stale marker, and
// entries always the empty array.
func socketCounts(r *watch.BabysitRecovery) *watch.BabysitRecovery {
	return &watch.BabysitRecovery{Pending: r.Pending, Recovered: r.Recovered, Blocked: r.Blocked, Stale: r.Stale, Entries: []watch.BabysitRecoveryEntry{}}
}

// P16 (#1937): the recovery summary is printed right before the `babysit:` section: the
// counts from the snapshot, and one line per blocked PR from the host summary file, since the
// socket carries no entries. Every state that is not a summary says why in one `unknown`
// line, and a sandbox prints no recovery line at all (the scan runs on the host).
func TestStatusBabysitRecoveryLines(t *testing.T) {
	summary := func(r *watch.BabysitRecovery) func(w *babysitWorld) string {
		return func(w *babysitWorld) string { return w.broadcast(ipc.StateSnapshot{BabysitRecovery: r}) }
	}
	populated := &watch.BabysitRecovery{Pending: 1, Recovered: 2, Blocked: 2, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "o/r", PR: "41", Outcome: "pending", Reason: "arm in progress", NextAction: "wait; the next recovery scan retries on its own"},
		{Repo: "o/r", PR: "42", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 42"},
		{Repo: "a/z", PR: "7", Outcome: "blocked", Reason: "supervisor liveness unknown", NextAction: "wait; the next recovery scan retries on its own"},
	}}
	stale := &watch.BabysitRecovery{Stale: true, Entries: []watch.BabysitRecoveryEntry{}}
	cases := []struct {
		name    string
		sandbox string
		file    *watch.BabysitRecovery // the host file, nil for none
		serve   func(w *babysitWorld) string
		want    string // the exact end of the output
	}{
		{"the counts and one line per blocked PR from the file", "", populated, summary(socketCounts(populated)),
			"babysit recovery: 1 pending, 2 recovered, 2 blocked\n" +
				"  o/r#42 blocked: launch target missing; next: cenci babysit reset 42\n" +
				"  a/z#7 blocked: supervisor liveness unknown; next: wait; the next recovery scan retries on its own\n" +
				"babysit: none\n"},
		{"a stale summary says so", "", stale, summary(socketCounts(stale)),
			"babysit recovery: 0 pending, 0 recovered, 0 blocked (stale)\nbabysit: none\n"},
		{"a snapshot with no summary", "", populated, summary(nil),
			"babysit recovery: unknown (not reported)\nbabysit: none\n"},
		{"no daemon", "", populated, func(*babysitWorld) string { return "" },
			"babysit recovery: unknown (daemon not running)\nbabysit: none\n"},
		{"a snapshot that cannot be read", "", populated, (*babysitWorld).serveCorrupt,
			"babysit recovery: unknown (snapshot unreadable)\nbabysit: none\n"},
		{"inside a sandbox there is no recovery line", "1", populated, summary(socketCounts(populated)), "babysit: host only\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newBabysitWorld(t)
			if tc.file != nil {
				w.writeRecoveryFile(recoveryFile(t, tc.file))
			}
			got := w.statusAgainst(tc.sandbox, tc.serve(w))
			if got.code != 0 || !strings.HasSuffix(got.stdout, tc.want) {
				t.Errorf("code %d, output:\n%s\nwant exit 0 and the output to end with:\n%s", got.code, got.stdout, tc.want)
			}
			if tc.sandbox != "" && strings.Contains(got.stdout, "babysit recovery") {
				t.Errorf("a sandbox printed a recovery line:\n%s", got.stdout)
			}
			if strings.Contains(got.stdout, "host summary") {
				t.Errorf("a note was printed where the file vouches for the counts, or there is no summary to vouch for:\n%s", got.stdout)
			}
		})
	}
}

// The blocked lines come from the host file alone: entries a snapshot still carries (an
// older daemon, or anything else on the socket) are ignored, and the file's entries are
// printed even when the snapshot's differ.
func TestStatusBabysitRecoveryPrintsTheFileNotTheSnapshotEntries(t *testing.T) {
	w := newBabysitWorld(t)
	onFile := &watch.BabysitRecovery{Blocked: 1, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "file/repo", PR: "11", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 11"}}}
	w.writeRecoveryFile(recoveryFile(t, onFile))
	onSocket := &watch.BabysitRecovery{Blocked: 1, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "socket/repo", PR: "99", Outcome: "blocked", Reason: "from the socket", NextAction: "from the socket"}}}

	got := w.statusAgainst("", w.broadcast(ipc.StateSnapshot{BabysitRecovery: onSocket}))

	want := "babysit recovery: 0 pending, 0 recovered, 1 blocked\n" +
		"  file/repo#11 blocked: launch target missing; next: cenci babysit reset 11\n" +
		"babysit: none\n"
	if got.code != 0 || !strings.HasSuffix(got.stdout, want) || strings.Contains(got.stdout, "socket/repo") {
		t.Errorf("code %d, output:\n%s\nwant exit 0, the file's line and none of the snapshot's, ending with:\n%s", got.code, got.stdout, want)
	}
}

// When the host file cannot vouch for the counts, the section is never empty or absent: the
// counts line prints first, then exactly one closed-set note line, then the babysit section,
// and no PR line comes from a file that did not match. Whatever the counts are, all zeros
// included.
func TestStatusBabysitRecoveryNoteMatrix(t *testing.T) {
	blockedFile := &watch.BabysitRecovery{Blocked: 2, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "o/r", PR: "42", Outcome: "blocked", Reason: "launch target missing", NextAction: "cenci babysit reset 42"},
		{Repo: "a/z", PR: "7", Outcome: "blocked", Reason: "supervisor liveness unknown", NextAction: "wait"}}}
	zeros := &watch.BabysitRecovery{Entries: []watch.BabysitRecoveryEntry{}}
	staleBlocked := &watch.BabysitRecovery{Blocked: 2, Stale: true, Entries: blockedFile.Entries}
	blockedBody := recoveryFile(t, blockedFile)
	staleBody := recoveryFile(t, staleBlocked)
	otherCountsBody := recoveryFile(t, &watch.BabysitRecovery{Pending: 1, Blocked: 2, Entries: blockedFile.Entries})
	// The counts and the stale flag match the snapshot, but the entries do not list every
	// blocked PR the counts claim: a file that cannot vouch for them.
	shortBody := recoveryFile(t, &watch.BabysitRecovery{Blocked: 2, Entries: blockedFile.Entries[:1]})
	pendingOnlyBody := recoveryFile(t, &watch.BabysitRecovery{Blocked: 2, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "o/r", PR: "41", Outcome: "pending", Reason: "arm in progress", NextAction: "wait"}}})
	cases := []struct {
		name   string
		snap   *watch.BabysitRecovery // what the socket carries
		setup  func(w *babysitWorld)  // what is (not) on disk
		counts string
		note   string
	}{
		{"a missing file with all-zero counts", zeros, func(*babysitWorld) {},
			"babysit recovery: 0 pending, 0 recovered, 0 blocked", "missing"},
		{"a missing file with blocked PRs", blockedFile, func(*babysitWorld) {},
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "missing"},
		{"an empty directory", blockedFile, func(w *babysitWorld) {
			if err := os.MkdirAll(w.recoveryDir(), 0o700); err != nil {
				w.t.Fatal(err)
			}
		}, "babysit recovery: 0 pending, 0 recovered, 2 blocked", "missing"},
		{"a corrupt file", blockedFile, func(w *babysitWorld) { w.writeRecoveryFile("{not json") },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "unreadable"},
		{"an unknown schema", blockedFile, func(w *babysitWorld) {
			w.writeRecoveryFile(strings.Replace(blockedBody, `"schema":1`, `"schema":2`, 1))
		}, "babysit recovery: 0 pending, 0 recovered, 2 blocked", "unreadable"},
		{"a symlinked file", blockedFile, func(w *babysitWorld) {
			target := filepath.Join(w.root, "elsewhere.json")
			if err := os.WriteFile(target, []byte(blockedBody), 0o600); err != nil {
				w.t.Fatal(err)
			}
			if err := os.MkdirAll(w.recoveryDir(), 0o700); err != nil {
				w.t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(w.recoveryDir(), recoveryHostFile)); err != nil {
				w.t.Fatal(err)
			}
		}, "babysit recovery: 0 pending, 0 recovered, 2 blocked", "unreadable"},
		{"an unresolved state directory", blockedFile, func(w *babysitWorld) {
			w.extraEnv = []string{"XDG_STATE_HOME=", "HOME="}
		}, "babysit recovery: 0 pending, 0 recovered, 2 blocked", "unreadable"},
		{"a file with other counts", blockedFile, func(w *babysitWorld) { w.writeRecoveryFile(otherCountsBody) },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "out of date"},
		{"a stale snapshot over a file that is not stale", staleBlocked, func(w *babysitWorld) { w.writeRecoveryFile(blockedBody) },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked (stale)", "out of date"},
		{"a stale file under a fresh snapshot", blockedFile, func(w *babysitWorld) { w.writeRecoveryFile(staleBody) },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "out of date"},
		{"matching counts but fewer blocked entries than blocked", blockedFile, func(w *babysitWorld) { w.writeRecoveryFile(shortBody) },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "out of date"},
		{"matching counts but no blocked entry at all", blockedFile, func(w *babysitWorld) { w.writeRecoveryFile(pendingOnlyBody) },
			"babysit recovery: 0 pending, 0 recovered, 2 blocked", "out of date"},
		{"an older file under all-zero counts", zeros, func(w *babysitWorld) { w.writeRecoveryFile(blockedBody) },
			"babysit recovery: 0 pending, 0 recovered, 0 blocked", "out of date"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newBabysitWorld(t)
			tc.setup(w)

			got := w.statusAgainst("", w.broadcast(ipc.StateSnapshot{BabysitRecovery: socketCounts(tc.snap)}))

			if got.code != 0 {
				t.Fatalf("code %d, stderr %q, want exit 0", got.code, got.stderr)
			}
			lines := strings.Split(got.stdout, "\n")
			at := slices.Index(lines, tc.counts)
			if at < 0 || at+2 >= len(lines) {
				t.Fatalf("no %q line with lines after it in:\n%s", tc.counts, got.stdout)
			}
			note := "  host summary: unavailable (" + tc.note + ")"
			if lines[at+1] != note {
				t.Errorf("the line after the counts = %q, want %q\n%s", lines[at+1], note, got.stdout)
			}
			if !strings.HasPrefix(lines[at+2], "babysit: ") {
				t.Errorf("the line after the note = %q, want the babysit section\n%s", lines[at+2], got.stdout)
			}
			if n := strings.Count(got.stdout, "host summary"); n != 1 {
				t.Errorf("%d host summary lines, want exactly 1\n%s", n, got.stdout)
			}
			if strings.Contains(got.stdout, "#42") || strings.Contains(got.stdout, "#7 ") {
				t.Errorf("a PR line came from a file that did not match:\n%s", got.stdout)
			}
		})
	}
}

// The host file is a file a stray writer could have changed, so every recovery value read
// from it is sanitized again at render: no escape or control character reaches the
// terminal, a newline in a value cannot start a forged line, and a value of any length
// stays bounded.
func TestStatusBabysitRecoveryResanitizesTheHostFile(t *testing.T) {
	w := newBabysitWorld(t)
	long := strings.Repeat("x", 5000)
	onFile := &watch.BabysitRecovery{Blocked: 2, Entries: []watch.BabysitRecoveryEntry{
		{Repo: "o/r\x1b[31m", PR: "42", Outcome: "blocked", Reason: "bad\x1b]0;title\x07reason\nbabysit: forged", NextAction: "run\r\nthis"},
		{Repo: "o/r", PR: "43", Outcome: "blocked", Reason: long, NextAction: long},
	}}
	w.writeRecoveryFile(recoveryFile(t, onFile))
	socket := w.broadcast(ipc.StateSnapshot{BabysitRecovery: socketCounts(onFile)})

	got := w.statusAgainst("", socket)

	if got.code != 0 || strings.ContainsAny(got.stdout, "\x1b\x07\r") {
		t.Fatalf("code %d, raw file bytes reached the terminal: %q", got.code, got.stdout)
	}
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	start := slices.Index(lines, "babysit recovery: 0 pending, 0 recovered, 2 blocked")
	if start < 0 || len(lines) != start+4 || lines[start+3] != "babysit: none" {
		t.Fatalf("want the summary, exactly two entry lines and the babysit section at the end, got:\n%s", got.stdout)
	}
	for _, line := range lines[start+1 : start+3] {
		if !strings.HasPrefix(line, "  o/r") || len(line) > 1000 {
			t.Errorf("entry line %q (%d bytes), want one bounded line", line[:min(len(line), 80)], len(line))
		}
	}
}

// P6: widget-json carries babysit_needs_input, the count of needs-input rows.
func TestWidgetJSONBabysitNeedsInputCount(t *testing.T) {
	decode := func(t *testing.T, out string) map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("decode widget-json output: %v\n%s", err, out)
		}
		return m
	}

	t.Run("counts needs-input rows only", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.writeNeedsInput("4242", w.startSupervisor("4242"))
		w.writeNeedsInput("4243", w.startSupervisor("4243"))
		w.writeState("o/r", "7", stoppedFixture)
		got := w.run("", "widget-json", "-socket", w.broadcast(runningSnapshot))
		if got.code != 0 {
			t.Fatalf("exit code = %d; stderr = %q", got.code, got.stderr)
		}
		if n := decode(t, got.stdout)["babysit_needs_input"]; string(n) != "2" {
			t.Errorf("babysit_needs_input = %q, want 2 in %s", n, got.stdout)
		}
	})

	t.Run("zero is present", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.writeState("o/r", "7", stoppedFixture)
		got := w.run("", "widget-json", "-socket", w.broadcast(runningSnapshot))
		if n, ok := decode(t, got.stdout)["babysit_needs_input"]; !ok || string(n) != "0" {
			t.Errorf("babysit_needs_input = %q (present %v), want 0 in %s", n, ok, got.stdout)
		}
	})

	t.Run("absent when the directory cannot be listed", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.breakStateDir()
		got := w.run("", "widget-json", "-socket", w.broadcast(runningSnapshot))
		if got.code != 0 {
			t.Fatalf("exit code = %d; stderr = %q", got.code, got.stderr)
		}
		if _, ok := decode(t, got.stdout)["babysit_needs_input"]; ok {
			t.Errorf("babysit_needs_input present although the babysit state could not be read: %s", got.stdout)
		}
	})

	// An unreadable state file may be a needs-input supervisor: the count would be
	// a definite number that can under-count, so the key is omitted (unknown).
	t.Run("absent when a state file is unreadable", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.writeNeedsInput("4242", w.startSupervisor("4242"))
		w.writeRaw("deadbeef0000-9.json", "{not json")
		got := w.run("", "widget-json", "-socket", w.broadcast(runningSnapshot))
		if got.code != 0 {
			t.Fatalf("exit code = %d; stderr = %q", got.code, got.stderr)
		}
		if n, ok := decode(t, got.stdout)["babysit_needs_input"]; ok {
			t.Errorf("babysit_needs_input = %s although a state file is unreadable, want the key omitted: %s", n, got.stdout)
		}
	})

	t.Run("omitted in a sandbox", func(t *testing.T) {
		w := newBabysitWorld(t)
		w.writeNeedsInput("4242", w.startSupervisor("4242"))
		got := w.run("1", "widget-json", "-socket", w.broadcast(runningSnapshot))
		if got.code != 0 {
			t.Fatalf("exit code = %d; stderr = %q", got.code, got.stderr)
		}
		if _, ok := decode(t, got.stdout)["babysit_needs_input"]; ok {
			t.Errorf("babysit_needs_input present inside a sandbox: %s", got.stdout)
		}
	})
}

// P1/P5 through the binary: a live supervisor's needs-input row shows the recorded
// reason, the command that clears it and the next check; once the process is gone
// the same file reads `not running`.
func TestBabysitListShowsNeedsInputRowAndNotRunningOnceTheProcessIsGone(t *testing.T) {
	w := newBabysitWorld(t)
	proc := w.startSupervisor("4242")
	w.writeNeedsInput("4242", proc)

	live := w.run("", "babysit", "list")
	want := "o/r #4242 | needs-input | hold: " + fixtureWaitReason + " | clear: " + fixtureClearCommand + " | automerge: - | last tick: "
	if live.code != 0 || !strings.HasPrefix(live.stdout, want) || !strings.Contains(live.stdout, "| next check: "+fixtureNextCheck+"\n") {
		t.Errorf("live row, code %d:\n%s\nwant it to start with %q and end with `next check: %s`", live.code, live.stdout, want, fixtureNextCheck)
	}

	_ = proc.Process.Kill()
	_ = proc.Wait()
	gone := w.run("", "babysit", "list", "--json")
	var rows []struct {
		Status      string `json:"status"`
		NextCheckAt string `json:"nextCheckAt"`
	}
	if err := json.Unmarshal([]byte(gone.stdout), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("decode %q: %v (%d rows)", gone.stdout, err, len(rows))
	}
	if rows[0].Status != "not running" || rows[0].NextCheckAt != "" {
		t.Errorf("after the process exited: status %q next check %q, want `not running` and none", rows[0].Status, rows[0].NextCheckAt)
	}
}

// P8: `cenci babysit list`, `cenci status` and `widget-json` over fixture state
// files invoke no gh and create, modify or remove nothing in the state directory.
func TestBabysitListStatusAndWidgetNeverCallGhOrTouchState(t *testing.T) {
	w := newBabysitWorld(t)
	w.writeNeedsInput("4242", w.startSupervisor("4242"))
	w.writeState("o/r", "7", stoppedFixture)
	w.writeState("o/old", "8", `{"schemaVersion":2,"pr":"8","repo":"o/old","agent":"claude","status":"stopped","updatedAt":"2026-11-01T10:00:00Z"}`)
	socket := w.broadcast(runningSnapshot)

	// The widget count is omitted while any state file is unreadable, so it runs
	// first, over the readable fixture, and must reach the needs-input row.
	beforeWidget := dirSnapshot(t, w.stateHome)
	widget := w.run("", "widget-json", "-socket", socket)
	if !strings.Contains(widget.stdout, `"babysit_needs_input":1`) {
		t.Errorf("widget-json did not reach the fixture state (code %d):\nstdout: %s\nstderr: %s", widget.code, widget.stdout, widget.stderr)
	}
	if after := dirSnapshot(t, w.stateHome); after != beforeWidget {
		t.Errorf("widget-json changed the state directory.\nbefore:\n%s\nafter:\n%s", beforeWidget, after)
	}

	w.writeRaw("deadbeef0000-9.json", "{not json")
	before := dirSnapshot(t, w.stateHome)
	if strings.Count(before, "bytes=") < 4 {
		t.Fatalf("fixture too small to prove anything:\n%s", before)
	}

	runs := map[string][]string{
		"babysit list":        {"babysit", "list"},
		"babysit list --json": {"babysit", "list", "--json"},
		"status":              w.statusArgs(),
	}
	for name, args := range runs {
		got := w.run("", args...)
		// The command must have reached the fixture rows, not short-circuited.
		if !strings.Contains(got.stdout, "needs-input") {
			t.Errorf("%s did not reach the fixture state (code %d):\nstdout: %s\nstderr: %s", name, got.code, got.stdout, got.stderr)
		}
	}

	if n := w.ghCalls(); n != 0 {
		t.Errorf("gh was invoked %d times, want 0", n)
	}
	// dirSnapshot (hookhealth_test.go) lists every entry with its mode, owner, size,
	// mtime and bytes.
	if after := dirSnapshot(t, w.stateHome); after != before {
		t.Errorf("the state directory changed.\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Positive controls: the counter sees a gh call and the snapshot sees a change.
	if err := exec.Command(filepath.Join(w.root, "bin", "gh"), "pr", "view").Run(); err == nil {
		t.Fatalf("the counting gh shim should exit non-zero")
	}
	if n := w.ghCalls(); n != 1 {
		t.Errorf("positive control: the gh shim recorded %d calls, want 1", n)
	}
	w.writeRaw("added.json", "{}")
	if dirSnapshot(t, w.stateHome) == before {
		t.Errorf("positive control: the snapshot did not notice a created file")
	}
}
