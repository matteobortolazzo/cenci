package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestNotifyHerdrDisplayHint(t *testing.T) {
	const socket = "/private/desktop.sock"
	hash := sha256.Sum256([]byte(socket))
	scope := hex.EncodeToString(hash[:16])
	base := []string{
		"XDG_STATE_HOME=" + t.TempDir(), "TERM_PROGRAM=ghostty", "HC_SESSION=work",
		"HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=" + socket, "HC_SOCKET=/private/other.sock",
		"CENCI_HERDR_TERMINAL=", "CENCI_HERDR_SCOPE=",
	}
	for _, tt := range []struct {
		name string
		env  []string
		want string
	}{
		{"direct", nil, "t7"},
		{"longest", []string{"HC_TERMINAL_ID=t123456789abcz"}, "t123456789abcz"},
		{"nested tmux", []string{"TERM_PROGRAM=tmux", "TMUX=/x,42,0", "TMUX_PANE=%1"}, ""},
		{"inherited tmux", []string{"TMUX=/x,42,0", "TMUX_PANE=%1"}, "t7"},
		{"remote", []string{"HC_TERMINAL_ID=box/t7"}, ""},
		{"bad", []string{"HC_TERMINAL_ID=t7\nunsafe"}, ""},
		{"too long", []string{"HC_TERMINAL_ID=t123456789abcd0"}, ""},
		{"no endpoint", []string{"HC_TERMINAL_SOCKET="}, ""},
		{"ambiguous endpoint", []string{"HC_TERMINAL_SOCKET=/private/link/../desktop.sock"}, ""},
		{"sandbox", []string{"CENCI_SANDBOX=1", "HC_TERMINAL_ID=", "HC_TERMINAL_SOCKET=", "CENCI_HERDR_TERMINAL=t9", "CENCI_HERDR_SCOPE=" + scope}, "t9"},
		{"sandbox nested", []string{"CENCI_SANDBOX=1", "TERM_PROGRAM=tmux", "TMUX_PANE=%2", "CENCI_HERDR_TERMINAL=t9", "CENCI_HERDR_SCOPE=" + scope}, ""},
		{"sandbox mixed", []string{"CENCI_SANDBOX=1", "HC_TERMINAL_ID=", "HC_TERMINAL_SOCKET=", "CENCI_TMUX_SOCKET=/tmp/other.sock", "CENCI_HERDR_TERMINAL=t9", "CENCI_HERDR_SCOPE=" + scope}, ""},
		{"sandbox invalid scope", []string{"CENCI_SANDBOX=1", "CENCI_HERDR_TERMINAL=t9", "CENCI_HERDR_SCOPE=/private/desktop.sock"}, ""},
		{"sandbox without hint", []string{"CENCI_SANDBOX=1"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			line, out := runNotifyRawOutput(t, rawNotify{
				agent: "claude", payload: rawNotifyPayload, env: append(base, tt.env...),
			})
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatal(err)
			}
			if out != "" || strings.Contains(line, "/private/") || strings.Contains(line, "unsafe") {
				t.Fatalf("private or invalid hint reached IPC or logs: %s %q", line, out)
			}
			if fields["session_id"] != "sock-session" || fields["event_type"] != "Stop" {
				t.Fatalf("lost hook payload: %s", line)
			}
			if tt.want == "" {
				if strings.Contains(line, "herdr_") {
					t.Fatalf("unexpected hint: %s", line)
				}
			} else if fields["herdr_terminal"] != tt.want || fields["herdr_scope"] != scope {
				t.Fatalf("wrong terminal or scope: %s", line)
			}
		})
	}
}

func TestNotifyHerdrHintFitsHookEnvelope(t *testing.T) {
	run := rawNotify{agent: "codex", payload: rawNotifyPayload, env: []string{
		"XDG_STATE_HOME=" + t.TempDir(), "TERM_PROGRAM=ghostty", "HC_TERMINAL_ID=t7", "HC_TERMINAL_SOCKET=/private/main.sock",
	}}
	if line := runNotifyRaw(t, run); !strings.Contains(line, `"herdr_terminal":"t7"`) {
		t.Fatalf("ordinary hook lost its display hint: %s", line)
	}
	const eventBytes = 4096
	tool := strings.Repeat("x", 3930)
	run.payload = `{"hook_event_name":"PreToolUse","session_id":"sess","tool_name":"` + tool + `"}`
	line := runNotifyRaw(t, run)
	var event map[string]any
	if len(line) > eventBytes || strings.Contains(line, "herdr_") || json.Unmarshal([]byte(line), &event) != nil || event["tool_name"] != tool {
		t.Fatalf("optional hint displaced hook data, got %d bytes", len(line))
	}
}
