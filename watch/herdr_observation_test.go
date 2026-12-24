package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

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
