package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	claudeManifest = "../../../plugin/hooks/hooks.json"
	codexManifest  = "../../../plugin/codex/hooks.json"
)

func TestReleaseCommand(t *testing.T) {
	if os.Getenv("CENCI_TEST_MANIFEST_COMMAND") == "1" {
		i := slices.Index(os.Args, "--")
		if i < 0 {
			t.Fatal("missing test argument separator")
		}
		os.Args = os.Args[i:]
		main()
		os.Exit(0)
	}
	for _, tc := range []struct {
		name string
		args []string
		path string
		exit int
	}{
		{"claude", []string{"claude"}, claudeManifest, 0},
		{"codex", []string{"codex"}, codexManifest, 0},
		{"no flags or switches", []string{"codex", "--core"}, "", 2},
		{"no client", nil, "", 2},
		{"unknown client", []string{"opencode"}, "", 2},
		{"bad input", []string{"claude"}, "", 1},
		{"pilot without a client", []string{"--pilot"}, "", 2},
		{"pilot unknown client", []string{"--pilot", "opencode"}, "", 2},
		{"pilot after the client", []string{"claude", "--pilot"}, "", 2},
		{"pilot extra argument", []string{"--pilot", "claude", "extra"}, "", 2},
		{"pilot bad input", []string{"--pilot", "claude"}, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			if tc.path != "" {
				data = readManifest(t, tc.path)
			}
			exit, out, diagnostic := runRelease(t, data, tc.args...)
			if exit != tc.exit || !bytes.Equal(data, out) || (diagnostic == "") != (tc.exit == 0) {
				t.Fatalf("exit %d, %d output bytes, stderr %q", exit, len(out), diagnostic)
			}
		})
	}
}

func TestReleaseCommandUsageNamesPilotMode(t *testing.T) {
	exit, _, diagnostic := runRelease(t, nil)
	if exit != 2 || !strings.Contains(diagnostic, "--pilot") {
		t.Fatalf("exit %d, stderr %q, want exit 2 and a usage line naming --pilot", exit, diagnostic)
	}
}

// Pilot mode prints a manifest without routine status events. Bootstrap stays,
// and for Claude so do the model switch receipt and the register.js module.
func TestReleaseCommandPilot(t *testing.T) {
	for _, tc := range []struct {
		client, path string
		events       []string
		modules      any
	}{
		{"claude", claudeManifest, []string{"PostModelSwitch", "SessionStart"}, []any{"./register.js"}},
		{"codex", codexManifest, []string{"SessionStart"}, nil},
	} {
		t.Run(tc.client, func(t *testing.T) {
			data := readManifest(t, tc.path)
			exit, out, diagnostic := runRelease(t, data, "--pilot", tc.client)
			if exit != 0 || diagnostic != "" {
				t.Fatalf("exit %d, stderr %q, want a clean pilot manifest", exit, diagnostic)
			}
			got, shipped := decodeManifest(t, out), decodeManifest(t, data)
			hooks := got["hooks"].(map[string]any)
			if events := slices.Sorted(maps.Keys(hooks)); !slices.Equal(events, tc.events) {
				t.Fatalf("events = %v, want %v", events, tc.events)
			}
			if !reflect.DeepEqual(got["modules"], tc.modules) {
				t.Errorf("modules = %v, want %v", got["modules"], tc.modules)
			}
			if tc.client == "claude" &&
				!reflect.DeepEqual(hooks["PostModelSwitch"], shipped["hooks"].(map[string]any)["PostModelSwitch"]) {
				t.Errorf("PostModelSwitch changed: %v", hooks["PostModelSwitch"])
			}
			groups := hooks["SessionStart"].([]any)
			handlers := groups[0].(map[string]any)["hooks"].([]any)
			if len(groups) != 1 || len(handlers) != 1 {
				t.Fatalf("SessionStart = %v, want one bootstrap handler", groups)
			}
			command := handlers[0].(map[string]any)["command"].(string)
			if !strings.Contains(command, "bootstrap.sh") || strings.Contains(command, "notify.sh") {
				t.Errorf("SessionStart command = %q, want bootstrap without the status hook", command)
			}
		})
	}
}

// A customized Watch handler is ambiguous: pilot mode stops and prints nothing.
func TestReleaseCommandPilotRejectsACustomizedWatchHandler(t *testing.T) {
	for client, path := range map[string]string{"claude": claudeManifest, "codex": codexManifest} {
		for name, customize := range map[string]func(group map[string]any){
			"timeout": func(group map[string]any) {
				group["hooks"].([]any)[0].(map[string]any)["timeout"] = 9
			},
			"matcher": func(group map[string]any) { group["matcher"] = "Bash" },
		} {
			t.Run(client+"/"+name, func(t *testing.T) {
				manifest := decodeManifest(t, readManifest(t, path))
				customize(manifest["hooks"].(map[string]any)["Stop"].([]any)[0].(map[string]any))
				data, err := json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				exit, out, diagnostic := runRelease(t, data, "--pilot", client)
				if exit != 1 || len(out) != 0 || !strings.Contains(diagnostic, "ambiguous Stop") {
					t.Fatalf("exit %d, %d output bytes, stderr %q, want exit 1, no output and the ambiguous Stop reason", exit, len(out), diagnostic)
				}
			})
		}
	}
}

func readManifest(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodeManifest(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// runRelease runs the command in a subprocess of this test binary, through
// TestReleaseCommand's entry point, and returns its exit code, stdout and
// stderr.
func runRelease(t *testing.T, input []byte, args ...string) (int, []byte, string) {
	t.Helper()
	testbin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testbin, append([]string{"-test.run=^TestReleaseCommand$", "--"}, args...)...)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"CENCI_TEST_MANIFEST_COMMAND=1", "HOME=" + t.TempDir(), "GOCOVERDIR=" + t.TempDir()}
	var out, diagnostic bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &out, &diagnostic
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.Bytes(), diagnostic.String()
}
