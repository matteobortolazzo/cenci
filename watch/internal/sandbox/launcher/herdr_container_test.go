package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// CI supplies the pinned Core executable and a preloaded Ubuntu image. The
// two fixture clients stay silent until asked, so initial registration can
// only come from the production attach command crossing the Docker PTY.
func TestHerdrContainer(t *testing.T) {
	core := os.Getenv("CENCI_TEST_HERDR_CORE")
	if core == "" {
		t.Skip("set CENCI_TEST_HERDR_CORE to run the Docker + Core integration")
	}
	if runtime.GOOS != "linux" || !filepath.IsAbs(core) {
		t.Fatal("CENCI_TEST_HERDR_CORE requires Linux and an absolute executable path")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	// Linux Unix sockets have a short path limit. MkdirTemp creates this
	// private XDG runtime directory with mode 0700, independent of RUNNER_TEMP.
	dir, err := os.MkdirTemp("/tmp", "cenci-hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_DATA_HOME=" + dir + "/data",
		"XDG_STATE_HOME=" + dir + "/state", "XDG_CONFIG_HOME=" + dir + "/config", "XDG_RUNTIME_DIR=" + dir,
		"XDG_CACHE_HOME=" + dir + "/cache", "HC_SESSION=test", "HC_TEST_ISOLATED=1", "SHELL=/bin/sh", "TERM=xterm-256color"}
	run := func(bin string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		var stderr bytes.Buffer
		cmd.Env, cmd.Dir, cmd.Stderr, cmd.WaitDelay = env, dir, &stderr, time.Second
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", bin, args[0], err, stderr.String())
		}
		return strings.TrimSpace(string(data))
	}
	run(core, "--version")
	id := run(docker, "run", "--pull=never", "--detach", "--network", "none", "ubuntu:24.04", "sleep", "600")
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("docker run returned invalid container ID %q", id)
	}
	t.Cleanup(func() { run(docker, "rm", "--force", id) })
	const fixture = `#!/bin/sh
[ -t 0 ] && [ -t 1 ] || exit 81
IFS= read -r line && [ "$line" = "ask" ] || exit 82
case "$0" in */claude) app=claude-code ;; */codex) app=codex ;; *) exit 83 ;; esac
printf '\033]7501;state=blocked:kind=question:app=%s\007' "$app"
IFS= read -r line && [ "$line" = "yes" ] || exit 84
`
	const clients = "/opt/cenci-agent/current/node_modules/.bin"
	run(docker, "exec", id, "/bin/sh", "-ec",
		`mkdir -p "$1"; printf '%s' "$2" > "$1/claude"; chmod 755 "$1/claude"; ln "$1/claude" "$1/codex"`,
		"fixture", clients, fixture)
	run(core, "server", "start")
	t.Cleanup(func() { run(core, "server", "stop") })

	t.Setenv("HC_TERMINAL_ID", "t1")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	launch := func(agent string) string {
		t.Helper()
		args := buildAgentExecArgv(id, agent, buildAgentCmdArgs(agent, ""), []string{"-u", "nobody"}, Options{Agent: agent})
		out := run(core, append([]string{"--json", "run", "--bg", "--no-parent", "--", docker}, args...)...)
		var receipt struct{ Address string }
		if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.Address == "" {
			t.Fatalf("invalid Core receipt: %q", out)
		}
		return receipt.Address
	}
	// A finished terminal retains its exit code and its historical reported
	// flag. Core clears the live status object when its foreground exits.
	wait := func(address, app, state string, exit int, reported bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			out := run(core, "get", address, "--json")
			var term struct {
				State    string
				Status   *struct{ App, State string }
				Reported bool
				ExitCode *int `json:"exit_code"`
			}
			if err := json.Unmarshal([]byte(out), &term); err != nil {
				t.Fatal(err)
			}
			if term.State == "finished" {
				if exit >= 0 && term.ExitCode != nil && *term.ExitCode == exit && term.Status == nil && term.Reported == reported {
					return
				}
				t.Fatalf("unexpected exit waiting for %s %s: %s", app, state, out)
			}
			if exit < 0 && term.Reported && term.Status != nil && term.Status.App == app && term.Status.State == state {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s %s (exit %d): %s", app, state, exit, out)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	for _, tt := range []struct{ agent, app string }{{"claude", "claude-code"}, {"codex", "codex"}} {
		address := launch(tt.agent)
		wait(address, tt.app, "idle", -1, true)
		run(core, "keys", address, "a", "s", "k", "enter")
		wait(address, tt.app, "blocked", -1, true)
		run(core, "send", "--force", address, "yes")
		wait(address, tt.app, "finished", 0, true)
	}
	run(docker, "exec", id, "rm", clients+"/codex")
	wait(launch("codex"), "codex", "finished", 127, false)
}
