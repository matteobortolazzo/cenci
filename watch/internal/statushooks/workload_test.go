package statushooks

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMarketplaceHookWorkload is a simulated ordinary turn, not a Core or
// client run. Count actual shell launches separately from wrapper and external
// binary calls. The real notify wrappers exec a logging binary. Provisioning is
// a logged stub to keep the run offline and away from the developer's daemon.
func TestMarketplaceHookWorkload(t *testing.T) {
	// Logging wrappers must not resolve or interpolate tools from a
	// developer's PATH into the shell commands under test.
	t.Setenv("PATH", "")
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			raw := marketplace(t, client)
			for _, phase := range []string{"released", "candidate"} {
				t.Run(phase, func(t *testing.T) {
					r := release{}
					wantCommands, wantNotifies := 6, 6
					if phase == "candidate" {
						r = simulatedRelease(client)
						wantCommands, wantNotifies = 1, 0
					}
					got := replay(t, client, render(t, r, client, raw))
					t.Logf("simulated %s %s commands=%d wrappers=%d notify=%d bootstrap=%d resolver=%d elapsed_us=%d",
						client, phase, got.commands, got.wrapperProcesses, got.notifyCalls, got.bootstrapProcesses, got.resolverCalls, got.elapsed.Microseconds())
					if got.commands != wantCommands || got.wrapperProcesses != wantNotifies ||
						got.notifyCalls != wantNotifies || got.bootstrapProcesses != 1 {
						t.Fatalf("unexpected registrations or subprocesses: %+v", got)
					}
					if client == "codex" && got.resolverCalls != wantNotifies {
						t.Fatalf("want just one version lookup per Codex notification: %+v", got)
					}
				})
			}
		})
	}
}

type workload struct {
	commands, wrapperProcesses, notifyCalls, bootstrapProcesses, resolverCalls int
	elapsed                                                                    time.Duration
}

func replay(t *testing.T, client string, manifest []byte) workload {
	t.Helper()
	root, data := t.TempDir(), t.TempDir()
	logfile := filepath.Join(data, "calls")
	put := func(dest, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	copyPlugin := func(name string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("../../plugin", name))
		if err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(root, name), string(b))
	}
	dir, rootKey, binary := "hooks", "CLAUDE_PLUGIN_ROOT", filepath.Join(root, "bin/cenci")
	if client == "codex" {
		dir, rootKey = "codex", "PLUGIN_ROOT"
		copyPlugin("lib/codex-bin-dir.sh")
		copyPlugin(".codex-plugin/plugin.json")
		b, err := os.ReadFile(filepath.Join(root, ".codex-plugin/plugin.json"))
		if err != nil {
			t.Fatal(err)
		}
		binary = filepath.Join(data, decode(t, b)["version"].(string), "bin/cenci")
	}
	copyPlugin(dir + "/notify.sh")
	wrapper := filepath.Join(root, dir, "notify.sh")
	if err := os.Rename(wrapper, wrapper+".real"); err != nil {
		t.Fatal(err)
	}
	put(wrapper, "#!/bin/sh\necho wrapper $$ >> \"$CALLS\"\nexec \"$0.real\"\n")
	put(binary, "#!/bin/sh\necho \"$* $$\" >> \"$CALLS\"\n")
	put(filepath.Join(root, dir, "bootstrap.sh"), "#!/bin/sh\necho bootstrap $$ >> \"$CALLS\"\n")
	path := filepath.Join(data, "path")
	for _, name := range []string{"dirname", "sed", "head"} {
		put(filepath.Join(path, name), "#!/bin/sh\necho resolver $$ >> \"$CALLS\"\nPATH=/usr/bin:/bin exec "+name+" \"$@\"\n")
	}
	groups := decode(t, manifest)["hooks"].(map[string]any)
	got := workload{}
	for _, event := range strings.Fields("SessionStart UserPromptSubmit PreToolUse PostToolUse Stop SessionEnd") {
		entries, _ := groups[event].([]any)
		for _, entry := range entries {
			for _, h := range entry.(map[string]any)["hooks"].([]any) {
				// Wait for the detached bootstrap stub before inspecting counters.
				command := h.(map[string]any)["command"].(string)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command+"\nwait")
				cmd.WaitDelay = time.Second
				cmd.Env = []string{"HOME=" + data, "PATH=" + path + ":/usr/bin:/bin", rootKey + "=" + root, "PLUGIN_DATA=" + data, "CALLS=" + logfile}
				cmd.Stdin = bytes.NewReader(encode(t, map[string]string{"hook_event_name": event, "session_id": "test"}))
				start := time.Now()
				out, err := cmd.CombinedOutput()
				got.elapsed += time.Since(start)
				cancel()
				if err != nil {
					t.Fatalf("%s: %v: %s", event, err, out)
				}
				got.commands++
			}
		}
	}
	log, err := os.ReadFile(logfile)
	if err != nil {
		t.Fatal(err)
	}
	wrappers := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(log)), "\n") {
		i := strings.LastIndex(line, " ")
		if i < 1 {
			t.Fatalf("invalid subprocess record: %q", line)
		}
		name, pid := line[:i], line[i+1:]
		switch name {
		case "wrapper":
			got.wrapperProcesses++
			wrappers[pid] = true
		case "notify -agent " + client:
			if !wrappers[pid] {
				t.Fatalf("notify did not exec from its wrapper: %s", line)
			}
			got.notifyCalls++
		case "bootstrap":
			got.bootstrapProcesses++
		case "resolver":
			got.resolverCalls++
		default:
			t.Fatalf("unexpected subprocess: %q", line)
		}
	}
	return got
}
