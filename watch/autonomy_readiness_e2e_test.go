package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func TestAutonomyStatusChecksActualDefaultAndLocalClaims(t *testing.T) {
	dir := initGitRemote(t, "https://github.com/test/repo.git")
	write := func(path, data string, perm os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), perm); err != nil {
			t.Fatal(err)
		}
	}
	private := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("HOME", private)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(private, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(private, "config"))
	serveDaemonSnapshot(t, watch.StateSnapshot{LocalModeSupport: true, StageAgentSupport: true, Dispatch: &watch.DispatchState{DaemonRunning: true, Enabled: true, Interval: "5m"}})
	bin := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(bin, "git"), fmt.Sprintf(`#!/bin/sh
if [ "$3" = ls-remote ]; then %q -C "$2" rev-parse refs/remotes/origin/trunk | awk '{print $0 "\trefs/heads/trunk"}';exit;fi
exec %q "$@"
`, realGit, realGit), 0700)
	write(filepath.Join(bin, "tmux"), "#!/bin/sh\nexit 0\n", 0700)
	write(filepath.Join(bin, "gh"), `#!/bin/sh
case "$1" in
 auth) exit 0;;
 api) echo '{"default_branch":"trunk"}';;
 issue) printf '%s\n' "${TEST_WORKING:-[]}";;
 *) exit 2;;
esac
`, 0700)
	if err := os.Symlink(binaryPath, filepath.Join(bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+noContainerRuntimesPath(t))
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", private)
	write(filepath.Join(private, ".claude.json"), fmt.Sprintf(`{"projects":{%q:{"hasTrustDialogAccepted":true}}}`, dir), 0600)
	flow := filepath.Join(private, "flow")
	plugin := filepath.Join(private, "watch")
	for _, file := range []string{"skills/implement/SKILL.md", "skills/ci-repair/SKILL.md", "skills/merge-repair/SKILL.md", "skills/address-review/SKILL.md", "skills/babysit-attention/SKILL.md", "hooks/hooks.json", "hooks/scripts/check-sensitive-files.sh", "hooks/scripts/guard-main-worktree.sh"} {
		write(filepath.Join(flow, file), "fixture", 0700)
	}
	for _, file := range []string{"hooks/hooks.json", "hooks/notify.sh", "hooks/bootstrap.sh"} {
		write(filepath.Join(plugin, file), "fixture", 0700)
	}
	write(filepath.Join(bin, "claude"), fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '%s'\n", fmt.Sprintf(`[{"id":"cenci@cenci","scope":"user","enabled":true,"installPath":%q},{"id":"cenci-watch@cenci","scope":"user","enabled":true,"installPath":%q}]`, flow, plugin)), 0700)
	for _, item := range []struct{ path, dest string }{{"../flow/hooks/hooks.json", flow}, {"plugin/hooks/hooks.json", plugin}} {
		data, err := os.ReadFile(item.path)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(item.dest, "hooks/hooks.json"), string(data), 0600)
	}
	runGit(t, dir, "checkout", "-b", "trunk")
	policyDir := filepath.Join(dir, ".cenci")
	write(filepath.Join(policyDir, "config.json"), `{"planning":{"autonomy":"lean"}}`, 0600)
	commit := func() {
		t.Helper()
		runGit(t, dir, "add", ".cenci/config.json")
		runGit(t, dir, "-c", "user.name=Tester", "-c", "user.email=test@example.com", "commit", "-m", "fixture")
		runGit(t, dir, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	}
	commit()
	config := filepath.Join(private, "config", "cenci", "config.json")
	stageFields := ""
	configure := func(mode string, fleet bool) {
		write(config, fmt.Sprintf(`{"sandbox":false,"automerge":{"enabled":%t},"dispatch":{"daemonInterval":"5m","loopEnabled":true,"planRefined":true,"repos":[{"repo":"test/repo","dir":%q,"mode":%q,"agent":"claude","session":"cenci"%s}]}}`, fleet, dir, mode, stageFields), 0600)
	}
	wantPlanner := "claude"
	assert := func(want string) {
		t.Helper()
		cmd := exec.Command(binaryPath, "autonomy", "status", "--json")
		cmd.Dir = dir
		out, err := cmd.Output()
		var report struct{ Mode, PlanAgent, ImplementAgent string }
		if json.Unmarshal(out, &report) != nil || report.Mode != want || report.PlanAgent != wantPlanner || report.ImplementAgent != "claude" || err != nil {
			t.Fatalf("status: %v, want %s: %s", err, want, out)
		}
	}
	configure("pr-only", false)
	assert("PR-only")
	write(filepath.Join(policyDir, "config.json"), `{"planning":{"autonomy":"lean"},"automerge":{"maxChangedFiles":4,"maxDiffLines":100}}`, 0600)
	configure("eligible-automerge", true)
	assert("PR-only")
	commit()
	assert("eligible-automerge")
	write(filepath.Join(bin, "codex"), "#!/bin/sh\nexit 0\n", 0700)
	stageFields = `,"planAgent":"codex","implementAgent":"claude"`
	wantPlanner = "codex"
	configure("eligible-automerge", true)
	assert("eligible-automerge")
	configure("pr-only", true)
	assert("PR-only")
	stageFields = ""
	wantPlanner = "claude"
	configure("eligible-automerge", true)
	t.Setenv("TEST_WORKING", `[{"number":42}]`)
	assert("not ready (another runner appears active)")
	write(filepath.Join(policyDir, "pipeline", "42.json"), `{"id":"42","schemaVersion":2,"stage":"prepared","labels":["Working"]}`, 0600)
	assert("eligible-automerge")
	write(filepath.Join(dir, ".claude", "settings.local.json"), `{"allowManagedHooksOnly":true}`, 0600)
	assert("not ready (hook settings or workspace trust unverified)")
	write(filepath.Join(dir, ".claude", "settings.local.json"), "{}", 0600)
	write(filepath.Join(private, ".claude.json"), "{}", 0600)
	assert("not ready (hook settings or workspace trust unverified)")
	write(filepath.Join(private, ".claude.json"), fmt.Sprintf(`{"projects":{%q:{"hasTrustDialogAccepted":true}}}`, dir), 0600)
	write(filepath.Join(flow, "skills/ci-repair/SKILL.md"), "", 0600)
	assert("not ready (adapter unavailable (skills/ci-repair/SKILL.md))")
	write(filepath.Join(flow, "skills/ci-repair/SKILL.md"), "fixture", 0600)
	write(filepath.Join(bin, "tmux"), "#!/bin/sh\nexit 1\n", 0700)
	assert("not ready (session cenci not found)")
	write(filepath.Join(bin, "tmux"), "#!/bin/sh\nexit 0\n", 0700)
	if err := os.Remove(filepath.Join(bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(bin, "cenci"), "#!/bin/sh\nexit 2\n", 0700)
	assert("not ready (worker cenci lacks verified plan authorization)")
	write(filepath.Join(bin, "gh"), "#!/bin/sh\nexit 1\n", 0700)
	assert("not ready (gh auth)")
	write(config, "{", 0600)
	cmd := exec.Command(binaryPath, "autonomy", "status", "--json")
	cmd.Dir = dir
	out, err := cmd.Output()
	var bad struct {
		Mode       string
		ProbeError bool
	}
	if err == nil || json.Unmarshal(out, &bad) != nil || !bad.ProbeError || bad.Mode != "not ready (config unreadable)" {
		t.Fatalf("bad config verdict: %v %s", err, out)
	}
}
