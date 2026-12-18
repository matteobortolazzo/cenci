package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Run the actual container-side attach command in a controlling PTY. The
// stand-in client reports its own state, blocks SIGINT/SIGTERM and collects a
// real terminal Ctrl-C or a directed TERM with sigwait, so none is lost.
func TestHerdrAgentStatusAtAttach(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t9")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	client := filepath.Join(dir, "client")
	if err := os.WriteFile(client, []byte(`#!`+python+`
import os, signal, sys
if not os.isatty(0) or os.tcgetpgrp(0) != os.getpgrp():
    sys.exit(90)
print("argv-last[" + sys.argv[-1] + "]")
signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
signal.signal(signal.SIGINT, signal.SIG_DFL)
signal.signal(signal.SIGTERM, signal.SIG_DFL)
print("\x1b]7501;state=blocked:kind=question\x07ready-for-interrupt", flush=True)
sig = signal.sigwait({signal.SIGINT, signal.SIGTERM})
sys.exit(47 if sig == signal.SIGINT else 48)
`), 0700); err != nil {
		t.Fatal(err)
	}
	const ptyDriver = `
import os, pty, signal, sys
seen = b""
def read(fd):
    global seen
    data = os.read(fd, 4096)
    if b"ready-for-interrupt" in seen + data:
        if sys.argv[1] == "term":
            # The original exec-session leader is the foreground group leader.
            os.kill(os.tcgetpgrp(fd), signal.SIGTERM)
        else:
            os.write(fd, b"\x03")
        seen = b""
    else:
        seen = (seen + data)[-18:]
    return data
status = os.waitstatus_to_exitcode(pty.spawn(sys.argv[2:], master_read=read))
sys.exit(status if status >= 0 else 128 - status)
`
	const prompt = "$(echo unexpected) ; 'double quote\" & a second word"
	for _, tt := range []struct {
		name, agent, app, client, signal string
		args                             []string
		exit                             int
	}{
		{"Claude prompt and Ctrl-C", "claude", "claude-code", client, "ctrl-c", []string{prompt}, 47},
		{"Codex without prompt and directed TERM", "codex", "codex", client, "term", nil, 48},
		{"Claude resume picker", "claude", "claude-code", client, "ctrl-c", []string{"--resume"}, 47},
		{"Claude named session", "claude", "claude-code", client, "ctrl-c", []string{"-r", "named session"}, 47},
		{"Claude Remote Control refine", "claude", "claude-code", client, "ctrl-c", []string{"--remote-control=acme/widgets #42", "/cenci:refine 42"}, 47},
		{"Claude continue", "claude", "claude-code", client, "ctrl-c", []string{"--continue"}, 47},
		{"Codex resume picker", "codex", "codex", client, "term", []string{"resume"}, 48},
		{"Codex latest session", "codex", "codex", client, "term", []string{"resume", "--last"}, 48},
		{"Codex named session", "codex", "codex", client, "term", []string{"resume", "named session"}, 48},
		{"failed client start", "claude", "claude-code", filepath.Join(dir, "absent"), "", nil, 127},
	} {
		t.Run(tt.name, func(t *testing.T) {
			argv := buildAgentExecArgv("container", tt.agent, buildAgentCmdArgs(tt.agent, ""), nil, Options{AgentArgs: tt.args})
			argv = argv[slices.Index(argv, "container")+1:]
			argv[slices.Index(argv, AgentCLIPath(tt.agent))] = tt.client
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, python, append([]string{"-c", ptyDriver, tt.signal}, argv...)...)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tt.exit {
				t.Fatalf("exit %v, want %d, output %q", err, tt.exit, out)
			}
			// Compare only status frames, preserving their order. The client owns
			// the blocked state until it collects the signal with sigwait and exits.
			var frames []string
			for _, part := range strings.Split(string(out), "\x1b]7501;")[1:] {
				frame, _, _ := strings.Cut(part, "\a")
				frames = append(frames, frame)
			}
			var want []string
			if tt.client == client {
				want = []string{"state=idle:app=" + tt.app, "state=blocked:kind=question"}
			}
			if !slices.Equal(frames, want) {
				t.Errorf("status frames %q, want %q", frames, want)
			}
			if len(tt.args) > 0 && !strings.Contains(string(out), "argv-last["+tt.args[len(tt.args)-1]+"]") {
				t.Errorf("client received different arguments: %q", out)
			}
		})
	}
}

func TestHerdrAgentStatusExcludesOtherLaunches(t *testing.T) {
	for _, tt := range []struct {
		name, agent, terminal, tmux, pane string
		shell                             bool
		args                              []string
	}{
		{"ordinary terminal", "claude", "", "", "", false, nil},
		{"nested tmux", "claude", "t2", "/tmp/tmux,2,0", "%1", false, nil},
		{"shell", "claude", "t2", "", "", true, nil},
		{"print", "claude", "t2", "", "", false, []string{"--print", "/cenci:refine 5"}},
		{"Remote Control print", "claude", "t2", "", "", false, []string{"--remote-control=acme/widgets #42", "--print", "/cenci:refine 42"}},
		{"Claude subcommand", "claude", "t2", "", "", false, []string{"doctor"}},
		{"exec", "codex", "t2", "", "", false, []string{"exec", "$cenci:implement 5"}},
		{"Codex server", "codex", "t2", "", "", false, []string{"app-server"}},
		{"Claude resumed print", "claude", "t2", "", "", false, []string{"--resume", "-p"}},
		{"Codex resume help", "codex", "t2", "", "", false, []string{"resume", "--help"}},
		{"Codex batch resume", "codex", "t2", "", "", false, []string{"exec", "resume", "--last"}},
		{"other client", "opencode", "t2", "", "", false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HC_TERMINAL_ID", tt.terminal)
			t.Setenv("TMUX", tt.tmux)
			t.Setenv("TMUX_PANE", tt.pane)
			argv := buildAgentExecArgv("container", tt.agent, nil, nil, Options{AgentArgs: tt.args, Shell: tt.shell})
			want := AgentCLIPath(tt.agent)
			if tt.shell {
				want = "/bin/bash"
			}
			if first := argv[slices.Index(argv, "container")+1]; first != want {
				t.Fatalf("launch %q, want direct %q", argv, want)
			}
		})
	}
}

// The Remote Control refine launch is interactive; every other shape that
// carries the flag is not, and it never widens to another agent.
func TestHerdrInteractiveArgsRemoteControl(t *testing.T) {
	const name = "--remote-control=acme/widgets #42"
	const prompt = "/cenci:refine 42"
	for _, tt := range []struct {
		label, agent string
		args         []string
		want         bool
	}{
		{"name and prompt", "claude", []string{name, prompt}, true},
		{"print after the name", "claude", []string{name, "--print", prompt}, false},
		{"name alone", "claude", []string{name}, false},
		{"name and two prompts", "claude", []string{name, prompt, "second prompt"}, false},
		{"empty name", "claude", []string{"--remote-control=", prompt}, false},
		{"separate name element", "claude", []string{"--remote-control", prompt}, false},
		{"name and a flag", "claude", []string{name, "--print"}, false},
		{"codex", "codex", []string{name, prompt}, false},
	} {
		t.Run(tt.label, func(t *testing.T) {
			if got := herdrInteractiveArgs(tt.agent, tt.args); got != tt.want {
				t.Errorf("herdrInteractiveArgs(%q, %q) = %v, want %v", tt.agent, tt.args, got, tt.want)
			}
		})
	}
}

func TestHerdrNonTTYAttachProducesOnlyClientOutput(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t9")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	argv := buildAgentExecArgv("container", "codex", nil, nil, Options{AgentArgs: []string{"a test prompt"}})
	argv = argv[slices.Index(argv, "container")+1:]
	argv[slices.Index(argv, AgentCLIPath("codex"))] = "/bin/echo"
	out, err := exec.Command(argv[0], argv[1:]...).Output()
	if err != nil || string(out) != "a test prompt\n" {
		t.Fatalf("piped client output %q, err %v", out, err)
	}
}
