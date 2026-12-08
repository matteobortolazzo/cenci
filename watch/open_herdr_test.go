package main_test

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestOpenHerdrLaunchIdentity(t *testing.T) {
	dir := t.TempDir()
	log := writeScriptedRuntimes(t, dir)
	env, _, socketDir := openTestEnv(t, dir, writeAssetFixture(t))
	env = append(env, "TMUX=", "TMUX_PANE=", "HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=/private/core.sock")
	cwd := t.TempDir()
	open := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binaryPath, append([]string{"open", "ch"}, args...)...)
		cmd.Env, cmd.Dir = env, cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("open %v: %v\n%s", args, err, out)
		}
		return string(out)
	}

	if preview := open("--dry-run"); strings.Count(preview, "CENCI_LAUNCH_ID=<generated-per-launch>") != 1 {
		t.Errorf("missing per-attach placeholder in dry run:\n%s", preview)
	}
	const container = "claude-cenci-default"
	open()
	// Core started inside tmux can retain that pane on a new direct terminal.
	env = append(env, "TMUX=/tmp/old.sock,23,0", "TMUX_PANE=%77", "TERM_PROGRAM=ghostty",
		"FAKE_PS="+container+"\n", "FAKE_INSPECT_LABEL=detached",
		"FAKE_AGENT_MOUNTS=cenci-agent-cli-claude|/opt/cenci-agent|false\n",
		"FAKE_INSPECT_MOUNTS=/workspace::/workspace\n/home/dev::/home/dev\n"+socketDir+"::/run/user/1000/cenci\n")
	open()

	identity := regexp.MustCompile(` -e CENCI_LAUNCH_ID=([0-9a-f]{32}) `)
	ids := map[string]bool{}
	for _, line := range callLogLines(t, log) {
		if !strings.HasPrefix(line, "exec -it ") {
			if strings.Contains(line, " -e CENCI_LAUNCH_ID=") {
				t.Fatalf("launch ID outside the agent attach: %s", line)
			}
			continue
		}
		match := identity.FindStringSubmatch(line)
		if match == nil || !strings.Contains(line, " -e CENCI_SANDBOX_CONTAINER="+container+" ") ||
			!regexp.MustCompile(` -e CENCI_SANDBOX_RUNTIME=(podman|docker) `).MatchString(line) {
			t.Fatalf("incomplete sandbox launch identity: %s", line)
		}
		ids[match[1]] = true
		if !strings.Contains(line, " -e TMUX_PANE= ") || !strings.Contains(line, " -e CENCI_TMUX_SOCKET= ") {
			t.Errorf("direct Core attach carried tmux identity: %s", line)
		}
		if strings.Contains(line, "HC_TERMINAL_") || strings.Contains(line, "/private/core.sock") {
			t.Fatalf("Herdr control environment crossed the sandbox boundary: %s", line)
		}
	}
	if len(ids) != 2 {
		t.Errorf("got %d distinct launch IDs for two attaches", len(ids))
	}
	if calls := callLogLines(t, fakeTmuxLogPath(dir)); len(calls) != 0 {
		t.Errorf("tmux calls from Herdr: %v", calls)
	}
}
