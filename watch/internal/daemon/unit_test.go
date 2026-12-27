package daemon

import (
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
)

func TestDaemon_MapEventToStatus(t *testing.T) {
	d := &Daemon{cfg: testConfig()}

	tests := []struct {
		name  string
		event ipc.HookEvent
		want  detect.Status
	}{
		{"SessionStart", ipc.HookEvent{EventType: "SessionStart"}, detect.StatusIdle},
		{"UserPromptSubmit", ipc.HookEvent{EventType: "UserPromptSubmit"}, detect.StatusRunning},
		{"Notification permission", ipc.HookEvent{EventType: "Notification", NotificationType: "permission_prompt"}, detect.StatusNeedInput},
		{"Notification agent_needs_input", ipc.HookEvent{EventType: "Notification", NotificationType: "agent_needs_input"}, detect.StatusNeedInput},
		{"Notification elicitation_dialog", ipc.HookEvent{EventType: "Notification", NotificationType: "elicitation_dialog"}, detect.StatusNeedInput},
		{"Notification agent_completed", ipc.HookEvent{EventType: "Notification", NotificationType: "agent_completed"}, detect.StatusDone},
		{"Notification elicitation_url_dialog", ipc.HookEvent{EventType: "Notification", NotificationType: "elicitation_url_dialog"}, detect.StatusNeedInput},
		{"Notification quota_auto_resume_stale", ipc.HookEvent{EventType: "Notification", NotificationType: "quota_auto_resume_stale"}, detect.StatusNeedInput},
		{"Notification idle_prompt", ipc.HookEvent{EventType: "Notification", NotificationType: "idle_prompt"}, detect.StatusUnknown},
		{"Notification auth_success", ipc.HookEvent{EventType: "Notification", NotificationType: "auth_success"}, detect.StatusUnknown},
		{"Notification auth_storage_failure", ipc.HookEvent{EventType: "Notification", NotificationType: "auth_storage_failure"}, detect.StatusUnknown},
		{"Notification elicitation_complete", ipc.HookEvent{EventType: "Notification", NotificationType: "elicitation_complete"}, detect.StatusUnknown},
		{"Notification elicitation_response", ipc.HookEvent{EventType: "Notification", NotificationType: "elicitation_response"}, detect.StatusUnknown},
		{"Notification quota_auto_resume_fired", ipc.HookEvent{EventType: "Notification", NotificationType: "quota_auto_resume_fired"}, detect.StatusUnknown},
		{"Notification quota_auto_resume_disabled", ipc.HookEvent{EventType: "Notification", NotificationType: "quota_auto_resume_disabled"}, detect.StatusUnknown},
		{"Notification plugin_notification", ipc.HookEvent{EventType: "Notification", NotificationType: "plugin_notification"}, detect.StatusUnknown},
		{"Notification other", ipc.HookEvent{EventType: "Notification", NotificationType: "other"}, detect.StatusUnknown},
		{"PreToolUse AskUserQuestion", ipc.HookEvent{EventType: "PreToolUse", ToolName: "AskUserQuestion"}, detect.StatusNeedInput},
		{"PreToolUse request_user_input", ipc.HookEvent{EventType: "PreToolUse", ToolName: "request_user_input"}, detect.StatusNeedInput},
		{"PreToolUse EnterPlanMode", ipc.HookEvent{EventType: "PreToolUse", ToolName: "EnterPlanMode"}, detect.StatusNeedInput},
		{"PreToolUse ExitPlanMode", ipc.HookEvent{EventType: "PreToolUse", ToolName: "ExitPlanMode"}, detect.StatusNeedInput},
		{"PreToolUse generic tool", ipc.HookEvent{EventType: "PreToolUse"}, detect.StatusRunning},
		{"PermissionRequest", ipc.HookEvent{EventType: "PermissionRequest"}, detect.StatusNeedInput},
		{"PermissionDenied", ipc.HookEvent{EventType: "PermissionDenied"}, detect.StatusRunning},
		{"PostToolUse", ipc.HookEvent{EventType: "PostToolUse"}, detect.StatusRunning},
		{"PostToolUseFailure interrupt", ipc.HookEvent{EventType: "PostToolUseFailure", IsInterrupt: true}, detect.StatusStopped},
		{"PostToolUseFailure no interrupt", ipc.HookEvent{EventType: "PostToolUseFailure", IsInterrupt: false}, detect.StatusRunning},
		{"Stop", ipc.HookEvent{EventType: "Stop"}, detect.StatusDone},
		{"StopFailure", ipc.HookEvent{EventType: "StopFailure"}, detect.StatusStopped},
		{"Unknown event", ipc.HookEvent{EventType: "Unknown"}, detect.StatusUnknown},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := d.mapEventToStatus(tc.event)
			if got != tc.want {
				t.Errorf("mapEventToStatus(%q) = %v, want %v", tc.event.EventType, got, tc.want)
			}
		})
	}
}

func TestAttentionSourceClassification(t *testing.T) {
	cases := []struct {
		event ipc.HookEvent
		want  string
	}{
		{ipc.HookEvent{EventType: "PermissionRequest"}, "permission-request"},
		{ipc.HookEvent{EventType: "PermissionRequest", ToolName: "Bash"}, "permission-request"},
		{ipc.HookEvent{EventType: "PermissionRequest", ToolName: "AskUserQuestion"}, "input-tool:AskUserQuestion"},
		{ipc.HookEvent{EventType: "PermissionRequest", ToolName: "request_user_input"}, "input-tool:request_user_input"},
		{ipc.HookEvent{EventType: "PermissionRequest", ToolName: "EnterPlanMode"}, "input-tool:EnterPlanMode"},
		{ipc.HookEvent{EventType: "PermissionRequest", ToolName: "ExitPlanMode"}, "input-tool:ExitPlanMode"},
		{ipc.HookEvent{EventType: "PreToolUse", ToolName: "request_user_input"}, "input-tool:request_user_input"},
		{ipc.HookEvent{EventType: "Notification", NotificationType: "permission_prompt"}, "notification:permission_prompt"},
	}
	for _, tc := range cases {
		if got := attentionSource(tc.event); got != tc.want {
			t.Errorf("%#v = %q, want %q", tc.event, got, tc.want)
		}
	}
}
