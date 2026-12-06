package readiness

import "testing"

func TestWorktreePluginRequiresConsistentEnabledInstallation(t *testing.T) {
	const id = "cenci@cenci"
	global := pluginEntry{ID: id, Scope: "user", Enabled: true, InstallPath: "/cache/v1"}
	project := pluginEntry{ID: id, Scope: "local", Enabled: true, InstallPath: "/cache/v2", ProjectPath: "/workspace"}
	other := project
	other.ProjectPath = "/unrelated"
	same := project
	same.InstallPath = global.InstallPath
	for _, tc := range []struct {
		name string
		rows []pluginEntry
		want string
	}{
		{"user only", []pluginEntry{global}, global.InstallPath},
		{"other checkout", []pluginEntry{global, other}, global.InstallPath},
		{"worktree differs from base", []pluginEntry{global, project}, ""},
		{"base only", []pluginEntry{project}, ""},
		{"identical across scopes", []pluginEntry{global, same}, global.InstallPath},
		{"ambiguous", []pluginEntry{global, global}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := installedPlugin(tc.rows, id, "/workspace"); got != tc.want {
				t.Errorf("install root %q, want %q", got, tc.want)
			}
		})
	}
}
