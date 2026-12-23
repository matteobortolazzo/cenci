package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

func TestOpenHerdrLaunchIdentity(t *testing.T) {
	dir := t.TempDir()
	log := writeScriptedRuntimes(t, dir)
	env, _, socketDir := openTestEnv(t, dir, writeAssetFixture(t))
	env = append(env, "TMUX=", "TMUX_PANE=", "TERM_PROGRAM=ghostty", "HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=/private/core.sock")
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
	hash := sha256.Sum256([]byte("/private/core.sock"))
	scope := hex.EncodeToString(hash[:16])
	ids := map[string]bool{}
	// #1884: each launch starts a detached watchdog that kills it once the
	// launcher (by then the runtime client) is gone; let both finish first.
	awaitLaunchWatchdogs(t)
	for _, line := range callLogLines(t, log) {
		if !strings.HasPrefix(line, "exec -it ") {
			if strings.Contains(line, "CENCI_HERDR_") {
				t.Fatalf("Herdr hint outside the agent attach: %s", line)
			}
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
		if !strings.Contains(line, " -e CENCI_HERDR_TERMINAL=t7 ") || !strings.Contains(line, " -e CENCI_HERDR_SCOPE="+scope+" ") {
			t.Errorf("missing scoped display hint: %s", line)
		}
		// The terminal label was written, so the attach carries the marker the
		// orphan reaper judges Herdr launches by.
		if !strings.Contains(line, " -e CENCI_SANDBOX_HERDR_SCOPE="+scope+" ") {
			t.Errorf("missing Herdr reap marker: %s", line)
		}
	}
	if len(ids) != 2 {
		t.Errorf("got %d distinct launch IDs for two attaches", len(ids))
	}
	// Each launch labelled its own terminal with its own ID before attaching,
	// and its watchdog probed exactly that launch in the container once the
	// client had exited.
	labels := callLogLines(t, fakeHerdrCoreLogPath(dir))
	calls := callLogLines(t, log)
	for id := range ids {
		if !slices.Contains(labels, "label t7 cenci.launch."+id+"=1") {
			t.Errorf("terminal t7 was not labelled with launch %s: %q", id, labels)
		}
		if !slices.ContainsFunc(calls, func(l string) bool { return strings.HasSuffix(l, " _ "+id) }) {
			t.Errorf("no watchdog kill probe for launch %s after the client exited", id)
		}
	}
	if len(labels) != 2 {
		t.Errorf("herdr-core calls = %q, want one label per launch", labels)
	}
	if calls := callLogLines(t, fakeTmuxLogPath(dir)); len(calls) != 0 {
		t.Errorf("tmux calls from Herdr: %v", calls)
	}
}

func TestOpenTrackedHerdrRequiresRepositoryScope(t *testing.T) {
	repo := configuredRepoEnv(t, "{}")
	dir := t.TempDir()
	log := writeScriptedRuntimes(t, dir)
	// Git worked at admission time but is unavailable in the new terminal.
	exectest.WriteExecutable(t, filepath.Join(dir, "git"), "#!/bin/sh\nexit 1\n")
	env, _, _ := openTestEnv(t, dir, writeAssetFixture(t))
	cmd := exec.CommandContext(t.Context(), binaryPath, "open", "--", "/cenci:implement 42")
	cmd.Dir = repo
	cmd.Env = append(env, "TMUX=", "TMUX_PANE=", "HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=/private/core.sock",
		runLaunchIDEnv+"="+suppliedRunLaunchID)
	out, err := cmd.CombinedOutput()
	awaitLaunchWatchdogs(t)
	if err == nil || !strings.Contains(string(out), "repository") {
		t.Errorf("missing checkout was not refused: %v, %s", err, out)
	}
	for _, line := range callLogLines(t, log) {
		if strings.HasPrefix(line, "run ") || strings.HasPrefix(line, "exec -it ") || strings.HasPrefix(line, "build ") {
			t.Fatalf("used a fallback workspace: %s", line)
		}
	}
}

func TestOpenTrackedHerdrReuseRequiresTheRequestedCheckout(t *testing.T) {
	for _, matching := range []bool{false, true} {
		repo := configuredRepoEnv(t, "{}")
		source := repo
		if !matching {
			source = mkdirAll(t, t.TempDir(), filepath.Base(repo))
		}
		dir := t.TempDir()
		log := writeScriptedRuntimes(t, dir)
		env, _, socketDir := openTestEnv(t, dir, writeAssetFixture(t))
		env = withRunningContainer(env, "claude", containerNameFor(repo), socketDir)
		env = append(env, "TMUX=", "TMUX_PANE=", "HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=/private/core.sock",
			runLaunchIDEnv+"="+suppliedRunLaunchID, "FAKE_REUSE_POSTURE=off|runc|0\n"+source+"::/workspace\n\n")
		cmd := exec.CommandContext(t.Context(), binaryPath, "open", "--", "/cenci:implement 42")
		cmd.Env, cmd.Dir = env, repo
		out, err := cmd.CombinedOutput()
		awaitLaunchWatchdogs(t)
		_, attached := findLineWithPrefix(callLogLines(t, log), "exec -it ")
		if matching {
			if err != nil || !attached {
				t.Fatalf("matching checkout did not attach: %v, %s", err, out)
			}
		} else if err == nil || !strings.Contains(string(out), "workspace") || attached {
			t.Fatalf("wrong checkout was not refused before attach: %v, %s", err, out)
		}
	}
}

func TestOpenHerdrHintExcluded(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"nested tmux", []string{"TERM_PROGRAM=tmux", "HC_TERMINAL_ID=t1"}},
		{"remote", []string{"TERM_PROGRAM=ghostty", "HC_TERMINAL_ID=box/t3"}},
		{"oversize", []string{"TERM_PROGRAM=ghostty", "HC_TERMINAL_ID=t12345678901234"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := writeScriptedRuntimes(t, dir)
			env, _, _ := openTestEnv(t, dir, writeAssetFixture(t))
			env = append(env, "HC_TERMINAL_SOCKET=/private/core.sock", "CENCI_HERDR_TERMINAL=t9")
			cmd := exec.Command(binaryPath, "open", "ch")
			cmd.Env, cmd.Dir = append(env, tc.env...), t.TempDir()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("open: %v\n%s", err, out)
			}
			if line := attachLine(t, callLogLines(t, log)); strings.Contains(line, "CENCI_HERDR_") || strings.Contains(line, "/private/core.sock") {
				t.Fatalf("unexpected hint or path: %s", line)
			}
		})
	}
}
