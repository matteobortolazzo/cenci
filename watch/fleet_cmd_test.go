package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

func fleetCLI(t *testing.T, home string, sandbox bool, code int, input string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, append([]string{"fleet"}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_STATE_HOME=" + home + "/state", "XDG_CONFIG_HOME=" + home + "/config",
		"CENCI_SOCKET_DIR=" + home, "HC_SOCKET=" + home + "/core.sock",
		"PATH=" + home + ":/bin:/usr/bin", "GIT_CONFIG_NOSYSTEM=1", "CENCI_SANDBOX=" + map[bool]string{true: "1"}[sandbox],
	}
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || (err == nil) != (code == 0) {
		t.Fatalf("%v = %v, stdout %q, stderr %q; want exit %d", args, err, out, stderr.String(), code)
	}
	if code != 0 {
		return stderr.String()
	}
	return string(out)
}

func TestFleetCLIRejectsInvalidOrSandboxedCalls(t *testing.T) {
	dir := t.TempDir()
	if help := fleetCLI(t, dir, false, 0, "", "--help"); !strings.Contains(help, "fleet run") {
		t.Fatal(help)
	}
	for _, args := range [][]string{
		{}, {"unknown"}, {"run", "implement", "42", "--no-sandbox"},
		{"run", "implement", "42", "another"}, {"run", "other", "1"},
		{"run", "refine", "-2"}, {"run", "implement", "1", "--repo", "../other"},
		{"run", "refine", "42", "--agent=unknown"}, {"run", "refine", "42", "--on=--"},
		{"status", "--on", "box"}, {"worker", "--dry-run"}, {"release", "42", "--dry-run"},
	} {
		if got := fleetCLI(t, dir, false, 2, "", args...); !strings.Contains(got, "cenci fleet") || strings.Count(got, "\n") != 1 {
			t.Errorf("%v usage = %q", args, got)
		}
	}
	for _, args := range [][]string{{"run", "implement", "42"}, {"worker"}, {"machines"}, {"status"}, {"release", "42"}} {
		if got := fleetCLI(t, dir, true, 1, "", args...); !strings.Contains(got, "host") {
			t.Errorf("%v sandbox message = %s", args, got)
		}
	}
	for _, data := range []string{"{}", `{"action":"launch","command":"sh"}`, strings.Repeat("x", 8192)} {
		if got := fleetCLI(t, dir, false, 1, data, "worker"); !strings.Contains(got, "invalid worker request") {
			t.Errorf("worker accepted malformed input: %s", got)
		}
	}
}

// Serve Core's actual one-shot JSON-RPC handshakes. The worker executable
// records the launch only after checking the on-disk reservation.
func TestFleetCLIPlacesAndReconcilesAcrossProcesses(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "fleet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	sock, err := net.Listen("unix", home+"/core.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sock.Close() }()
	go func() {
		for {
			conn, err := sock.Accept()
			if err != nil {
				return
			}
			d := json.NewDecoder(conn)
			var msg struct{ Method string }
			if d.Decode(&msg) == nil && msg.Method == "hello" {
				_, _ = fmt.Fprintln(conn, `{"jsonrpc":"2.0","id":1,"result":{"generation":1,"core":{"id":"11111111111111111111111111111111"}}}`)
				if d.Decode(&msg) == nil && msg.Method == "machine.list" {
					_, _ = fmt.Fprintln(conn, `{"jsonrpc":"2.0","id":2,"result":{"machines":[{"name":"box","state":"connected","id":"22222222222222222222222222222222"}]}}`)
				}
			}
			_ = conn.Close()
		}
	}()
	path := filepath.Join(home, "config", "cenci", "fleet.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const cfg = `{"workers":[{"name":"box","id":"22222222222222222222222222222222","slots":2,"agents":["codex"],"repos":{"acme/widgets":"/srv/worker repo"}}]}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	exectest.WriteExecutable(t, filepath.Join(home, "herdr-core"), `#!/bin/sh
set -eu
[ "$1" = exec ] && [ "$3" = box ] && [ "$5" = "/srv/worker repo" ] || exit 5
read -r request
id=22222222222222222222222222222222
token=$(printf '%s' "$request" | sed -n 's/.*"launchId":"\([a-f0-9]*\)".*/\1/p')
case "$request" in
  *'"action":"probe"'*) printf '{"version":1,"id":"%s","state":"ready","limit":1,"busy":[],"other":0}\n' "$id" ;;
  *'"action":"launch"'*)
    [ -n "$token" ] && grep -q "$token" "$HOME/state/cenci/fleet/assignments.json" || exit 6
    printf '%s\n' "$token" >> "$HOME/launches"
    printf '{"version":1,"id":"%s","launchId":"%s","state":"active","address":"t7"}\n' "$id" "$token" ;;
  *'"action":"inspect"'*)
    if [ -e "$HOME/done" ]; then state='"state":"idle"'; else state='"state":"active","address":"t7"'; fi
    printf '{"version":1,"id":"%s","launchId":"%s",%s}\n' "$id" "$token" "$state" ;;
  *) exit 7 ;;
esac
`)
	args := []string{"run", "implement", "42", "--agent", "codex", "--repo", "Acme/Widgets"}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "config.json"), []byte(`{"defaultAgent":"codex"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := fleetCLI(t, home, false, 0, "", "run", "implement", "42", "--repo", "acme/widgets", "--dry-run"); !strings.Contains(out, "codex") {
		t.Fatalf("did not use the controller's default agent: %s", out)
	}
	if out := fleetCLI(t, home, false, 0, "", append(args, "--dry-run")...); !strings.Contains(out, "planned") {
		t.Fatal(out)
	}
	if _, err := os.Stat(home + "/state/cenci/fleet"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run wrote state: %v", err)
	}
	for range 2 {
		var got struct{ Worker, State, Terminal string }
		raw := fleetCLI(t, home, false, 0, "", append(args, "--json")...)
		if json.Unmarshal([]byte(raw), &got) != nil || got.State != "active" || got.Worker != "box" || got.Terminal != "box/t7" {
			t.Fatalf("launch: %s", raw)
		}
	}
	if data, err := os.ReadFile(home + "/launches"); err != nil || len(data) != 33 {
		t.Fatalf("duplicate/missing launch: %q, %v", data, err)
	}
	if got := fleetCLI(t, home, false, 0, "", "status"); !strings.Contains(got, "1/1") || !strings.Contains(got, "box/t7") {
		t.Fatal(got)
	}
	if err := os.WriteFile(home+"/done", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fleetCLI(t, home, false, 0, "", "reconcile"); !strings.Contains(got, "idle") || !strings.Contains(got, "0/1") {
		t.Fatal(got)
	}
	fleetCLI(t, home, false, 0, "", "release", "42", "--repo=acme/widgets")
	if got := fleetCLI(t, home, false, 0, "", "status", "--json"); !strings.Contains(got, `"assignments":[]`) || strings.Contains(got, "/srv/") {
		t.Fatal(got)
	}
}
