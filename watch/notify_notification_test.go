package main_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

// fixtureIdentifiers matches what a sanitized capture must not hold.
var fixtureIdentifiers = regexp.MustCompile(`/home/|/Users/|/tmp/|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// notifyAndReceive runs the real `cenci notify -agent claude` binary with
// payload and returns the event its socket received.
func notifyAndReceive(t *testing.T, payload string) ipc.HookEvent {
	t.Helper()
	writeFleetConfig(t, "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	socket, receiver := hookHealthSocketLive(t)

	notifyRun(t, socket, "claude", payload)

	select {
	case event := <-receiver.Events():
		return event
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the notify event")
		return ipc.HookEvent{}
	}
}

func TestNotifyForwardsNotificationType(t *testing.T) {
	event := notifyAndReceive(t, `{"hook_event_name":"Notification","session_id":"n1","notification_type":"permission_prompt"}`)

	if event.NotificationType != "permission_prompt" {
		t.Errorf("notification type = %q, want permission_prompt", event.NotificationType)
	}
}

// TestNotifyRealClientNotificationFixture feeds the sanitized capture of a real
// Claude Code Notification (watch/docs/status-hook-evidence.md) to the binary.
func TestNotifyRealClientNotificationFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "claude-notification.json"))
	if err != nil {
		t.Fatal(err)
	}
	if found := fixtureIdentifiers.Find(data); found != nil {
		t.Errorf("fixture holds an identifying value: %q", found)
	}
	var fields map[string]string
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"session_id":        "SESSION_ID_PLACEHOLDER",
		"transcript_path":   "TRANSCRIPT_PATH_PLACEHOLDER",
		"cwd":               "CWD_PLACEHOLDER",
		"prompt_id":         "PROMPT_ID_PLACEHOLDER",
		"hook_event_name":   "Notification",
		"message":           "MESSAGE_PLACEHOLDER",
		"notification_type": "permission_prompt",
	}
	if !maps.Equal(fields, want) {
		t.Errorf("fixture = %v, want %v", fields, want)
	}

	event := notifyAndReceive(t, string(data))

	if event.EventType != "Notification" || event.SessionID != "SESSION_ID_PLACEHOLDER" || event.NotificationType != "permission_prompt" {
		t.Errorf("event = %q session %q type %q, want the fixture's Notification permission_prompt",
			event.EventType, event.SessionID, event.NotificationType)
	}
}
