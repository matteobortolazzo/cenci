package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

func probeRequest() Request {
	return Request{Version: 1, Action: "probe", ID: strings.Repeat("a", 32),
		Job: Job{Repo: "acme/widgets", Ticket: 42, Workflow: "implement", Agent: "codex"}}
}

const readyJSON = `{"version":1,"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"ready","limit":3,"busy":[],"other":0}`

func fakeExec(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HC_SOCKET", filepath.Join(dir, "test.sock"))
	t.Setenv("CAPTURE", dir)
	exectest.WriteExecutable(t, filepath.Join(dir, "herdr-core"), `#!/bin/sh
set -eu
printf '%s\000' "$@" > "$CAPTURE/argv"
/bin/cat > "$CAPTURE/request"
echo "private worker details" >&2
`+body+"\n")
	return dir
}

func TestExecSendsWorkerRequestWithLiteralArguments(t *testing.T) {
	dir := fakeExec(t, `[ "$HC_SOCKET" = "$CAPTURE/herdr-core/demo.sock" ]
printf '%s\n' '`+readyJSON+`'`)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("HC_SESSION", "demo")
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	const repo = "/repo path/quote'\"$name"
	req := probeRequest()
	got, err := Exec(t.Context(), "build-1", repo, req)
	if err != nil || got.State != "ready" || got.ID != req.ID || got.Limit != 3 {
		t.Fatalf("worker reply = %+v, %v", got, err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "argv"))
	want := []string{"exec", "--on", "build-1", "--cwd", repo, "-i", "--", "cenci", "fleet", "worker"}
	if err != nil || string(args) != strings.Join(want, "\x00")+"\x00" {
		t.Fatalf("argv = %q, %v", args, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "request"))
	var sent Request
	if err != nil || json.Unmarshal(raw, &sent) != nil || !reflect.DeepEqual(sent, req) {
		t.Fatalf("request = %q, %v", raw, err)
	}
}

// #2135: `herdr-core exec` can start a stopped Core, which keeps its caller's
// environment, so a worker's repository pin never reaches that child.
func TestExecGivesCoreNoRepositoryPin(t *testing.T) {
	dir := fakeExec(t, `printf '%s %s %s' "${CENCI_RUN_REPO-unset}" "${GH_REPO-unset}" "${HC_SOCKET-unset}" > "$CAPTURE/env"
printf '%s\n' '`+readyJSON+`'`)
	t.Setenv("CENCI_RUN_REPO", "acme/widgets")
	t.Setenv("GH_REPO", "acme/widgets")

	if _, err := Exec(t.Context(), "box", "/repo", probeRequest()); err != nil {
		t.Fatalf("Exec: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "env"))
	if want := "unset unset " + filepath.Join(dir, "test.sock"); err != nil || string(got) != want {
		t.Errorf("the child saw CENCI_RUN_REPO, GH_REPO and HC_SOCKET as %q, %v; want %q", got, err, want)
	}
}

func TestExecInvalidInputsNeverReachCore(t *testing.T) {
	dir := fakeExec(t, "exit 1")
	for _, arg := range []struct {
		name, path string
		req        Request
	}{
		{"--all", "/repo", probeRequest()},
		{"box", "../repo", probeRequest()},
		{"box", "/repo", Request{}},
	} {
		if _, err := Exec(t.Context(), arg.name, arg.path, arg.req); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("invalid input %+v: %v", arg, err)
		}
	}
	t.Setenv("HC_SOCKET", "not-an-absolute-path")
	if _, err := Exec(t.Context(), "box", "/repo", probeRequest()); err == nil || !strings.Contains(err.Error(), "socket") {
		t.Fatalf("invalid socket: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "argv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Core was called or call log is unreadable: %v", err)
	}
}

func TestExecRejectsUntrustedReplies(t *testing.T) {
	for _, tc := range []struct{ name, reply, after, reason string }{
		{"wrong identity", strings.ReplaceAll(readyJSON, "aaaa", "bbbb"), "", "invalid"},
		{"wrong state", strings.Replace(readyJSON, "ready", "private", 1), "", "invalid"},
		{"extra field", strings.Replace(readyJSON, "{", `{"private":23,`, 1), "", "invalid"},
		{"ambiguous state", strings.Replace(readyJSON, "{", `{"State":"unknown",`, 1), "", "invalid"},
		{"trailing data", readyJSON + "{}", "", "invalid"},
		{"truncated", readyJSON[:len(readyJSON)-1], "", "invalid"},
		{"too large", readyJSON, "printf '%131072s' ''", "too large"},
		{"nonzero exit", readyJSON, "exit 10", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeExec(t, "echo '"+tc.reply+"'\n"+tc.after)
			got, err := Exec(t.Context(), "box", "/private", probeRequest())
			if err == nil || !strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "private") || !reflect.DeepEqual(got, Report{}) {
				t.Fatalf("report %+v, error %v", got, err)
			}
		})
	}
}

func TestExecCancellation(t *testing.T) {
	dir := fakeExec(t, "exec /bin/sleep 20")
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Exec(ctx, "box", "/repo", probeRequest()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("deadline ignored: %v after %v", err, time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(dir, "argv")); err != nil {
		t.Fatalf("worker command never started: %v", err)
	}
}
