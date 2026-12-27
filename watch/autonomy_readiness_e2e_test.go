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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr/herdrtest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/statushooks"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

const (
	// autonomyE2ELeanPolicy is the committed `.cenci/config.json` the fixture
	// starts with: lean planning and no automerge block.
	autonomyE2ELeanPolicy = `{"planning":{"autonomy":"lean"}}`
	// autonomyE2EMergePolicy adds the automerge block that makes a policy mergeable.
	autonomyE2EMergePolicy = `{"planning":{"autonomy":"lean"},"automerge":{"maxChangedFiles":4,"maxDiffLines":100}}`
)

// autonomyE2E is the shared black-box fixture for `cenci autonomy status` and
// `cenci autonomy setup` runs against the real binary (binaryPath). Build it with
// newAutonomyE2E(t): it isolates HOME, XDG_*, TMUX_TMPDIR and the gh credential
// variables for the test, serves a daemon snapshot on CENCI_SOCKET_DIR, and puts a
// bin directory first on PATH holding logging fakes for git, gh, tmux, claude and a
// `cenci` symlink to binaryPath.
//
// Fields:
//   - dir: checkout of test/repo on branch `trunk`, with origin/trunk pointing at the
//     commit that holds the lean-only policy (the default branch the remote reports).
//   - private: HOME, and the parent of the XDG state and config directories.
//   - bin: the fake-binary directory (first on PATH).
//   - config: the user config path, $XDG_CONFIG_HOME/cenci/config.json (absent until configure).
//   - policyDir: dir/.cenci.
//   - logDir: one `<name>.log` per fake, one line of "$*" appended before the fake acts.
//   - realGit: absolute path of the real git, for assertions that must not be logged.
//
// Methods: write, fake, entry, configure, configureTop, writePolicy, commit,
// commitLocal, readLog, truncateLogs, status, report and readyEligible.
type autonomyE2E struct {
	t                                                      *testing.T
	dir, private, bin, config, policyDir, logDir, realGit string
}

// statusReport is the subset of `cenci autonomy status --json` the tests read.
type statusReport struct {
	Mode, ModeSource, LocalMode, PlanAgent, ImplementAgent string
	ProbeError                                             bool
	Checks                                                 []struct{ Name, State, Source, Detail string }
}

func (r statusReport) check(name string) (state, detail string, ok bool) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c.State, c.Detail, true
		}
	}
	return "", "", false
}

func newAutonomyE2E(t *testing.T) *autonomyE2E {
	t.Helper()
	dir := initGitRemote(t, "https://github.com/test/repo.git")
	private := t.TempDir()
	t.Setenv("CENCI_SANDBOX", "")
	t.Setenv("HOME", private)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(private, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(private, "config"))
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST"} {
		t.Setenv(name, "")
	}
	t.Setenv("GH_CONFIG_DIR", filepath.Join(private, "gh"))
	serveDaemonSnapshot(t, watch.StateSnapshot{LocalModeSupport: true, StageAgentSupport: true, Dispatch: &watch.DispatchState{DaemonRunning: true, Enabled: true, Interval: "5m"}})
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Fatal(err)
	}
	e := &autonomyE2E{
		t: t, dir: dir, private: private, bin: t.TempDir(),
		config:    filepath.Join(private, "config", "cenci", "config.json"),
		policyDir: filepath.Join(dir, ".cenci"),
		logDir:    t.TempDir(),
		realGit:   realGit,
	}
	e.fake("git", fmt.Sprintf(`if [ "$3" = ls-remote ]; then %q -C "$2" rev-parse refs/remotes/origin/trunk | %q '{print $0 "\trefs/heads/trunk"}';exit;fi
exec %q "$@"`, realGit, awk, realGit))
	e.fake("tmux", "exit 0")
	// A running Core at the tested version, so no test reaches the host's own.
	e.fake("herdr-core", "echo 'herdr-core 0.1.23'")
	serveCoreHello(t, "0.1.23")
	e.fake("gh", `case "$1" in
 auth) exit 0;;
 api) echo '{"default_branch":"trunk"}';;
 issue) printf '%s\n' "${TEST_WORKING:-[]}";;
 *) exit 2;;
esac`)
	if err := os.Symlink(binaryPath, filepath.Join(e.bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", e.bin+":"+noContainerRuntimesPath(t))
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX_TMPDIR", private)
	e.write(filepath.Join(private, ".claude.json"), fmt.Sprintf(`{"projects":{%q:{"hasTrustDialogAccepted":true}}}`, dir), 0600)
	flow := filepath.Join(private, "flow")
	plugin := filepath.Join(private, "watch")
	for _, file := range []string{"skills/implement/SKILL.md", "skills/ci-repair/SKILL.md", "skills/merge-repair/SKILL.md", "skills/address-review/SKILL.md", "skills/babysit-attention/SKILL.md", "hooks/hooks.json", "hooks/scripts/check-sensitive-files.sh", "hooks/scripts/guard-main-worktree.sh"} {
		e.write(filepath.Join(flow, file), "fixture", 0700)
	}
	for _, file := range []string{"hooks/hooks.json", "hooks/notify.sh", "hooks/bootstrap.sh"} {
		e.write(filepath.Join(plugin, file), "fixture", 0700)
	}
	e.fake("claude", fmt.Sprintf("printf '%%s\\n' '%s'", fmt.Sprintf(`[{"id":"cenci@cenci","scope":"user","enabled":true,"installPath":%q},{"id":"cenci-watch@cenci","scope":"user","enabled":true,"installPath":%q}]`, flow, plugin)))
	for _, item := range []struct{ path, dest string }{{"../flow/hooks/hooks.json", flow}, {"plugin/hooks/hooks.json", plugin}} {
		data, err := os.ReadFile(item.path)
		if err != nil {
			t.Fatal(err)
		}
		e.write(filepath.Join(item.dest, "hooks/hooks.json"), string(data), 0600)
	}
	runGit(t, dir, "checkout", "-b", "trunk")
	e.writePolicy(autonomyE2ELeanPolicy)
	e.commit()
	return e
}

// serveCoreHello answers each connection's first request as a running Core at
// version does, on a short HC_SOCKET path (unix socket limit) it sets.
func serveCoreHello(t *testing.T, version string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "hc.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("HC_SOCKET", socket)
	t.Setenv("HC_SESSION", "")
	herdrtest.Serve(t, ln, herdrtest.HelloReply(strconv.Quote(version)))
}

// write creates path (and its parents) with data and perm.
func (e *autonomyE2E) write(path, data string, perm os.FileMode) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), perm); err != nil {
		e.t.Fatal(err)
	}
}

// fake installs bin/<name> as a shell script that appends its arguments to
// logDir/<name>.log and then runs body. Calling it again replaces the fake.
func (e *autonomyE2E) fake(name, body string) {
	e.t.Helper()
	e.write(filepath.Join(e.bin, name), fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\n%s\n", filepath.Join(e.logDir, name+".log"), body), 0700)
}

// entry is one dispatch.repos[] element for test/repo. An empty mode omits the
// `mode` key (a legacy enrollment); extra is raw JSON members with a leading comma.
func (e *autonomyE2E) entry(mode, agent, extra string) string {
	modeKey := ""
	if mode != "" {
		modeKey = fmt.Sprintf(`"mode":%q,`, mode)
	}
	return fmt.Sprintf(`{"repo":"test/repo","dir":%q,%s"agent":%q,"session":"cenci"%s}`, e.dir, modeKey, agent, extra)
}

// configure writes the user config with entryJSON as the only enrolled repo.
func (e *autonomyE2E) configure(entryJSON string, fleet bool) {
	e.t.Helper()
	e.configureTop(entryJSON, fleet, "")
}

// configureTop is configure plus top, raw top-level members with a leading comma.
func (e *autonomyE2E) configureTop(entryJSON string, fleet bool, top string) {
	e.t.Helper()
	e.configureMembers(entryJSON, fleet, "", top)
}

// configureMembers is the shared core of configureTop and #1714's reserve cases:
// dispatchMembers is raw dispatch-block members with a leading comma (for example
// `,"concurrencyCap":3,"repairReserve":1`), added next to the enrolled repo, and
// top is raw top-level members with a leading comma.
func (e *autonomyE2E) configureMembers(entryJSON string, fleet bool, dispatchMembers, top string) {
	e.t.Helper()
	e.write(e.config, fmt.Sprintf(`{"sandbox":false,"automerge":{"enabled":%t},"dispatch":{"daemonInterval":"5m","loopEnabled":true,"planRefined":true%s,"repos":[%s]}%s}`, fleet, dispatchMembers, entryJSON, top), 0600)
}

// writePolicy writes the working-tree `.cenci/config.json` without committing it.
func (e *autonomyE2E) writePolicy(data string) {
	e.t.Helper()
	e.write(filepath.Join(e.policyDir, "config.json"), data, 0600)
}

// commitLocal commits the working-tree policy on the current branch and leaves
// origin/trunk where it is.
func (e *autonomyE2E) commitLocal() {
	e.t.Helper()
	runGit(e.t, e.dir, "add", ".cenci/config.json")
	runGit(e.t, e.dir, "-c", "user.name=Tester", "-c", "user.email=test@example.com", "commit", "-m", "fixture")
}

// commit is commitLocal followed by moving origin/trunk to HEAD, which is what
// the remote-confirmed default branch reports.
func (e *autonomyE2E) commit() {
	e.t.Helper()
	e.commitLocal()
	runGit(e.t, e.dir, "update-ref", "refs/remotes/origin/trunk", "HEAD")
}

// readLog returns what the named fake logged, or "" before its first call.
func (e *autonomyE2E) readLog(name string) string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.logDir, name+".log"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

// truncateLogs empties every fake's log. The fixture's own runGit calls go through
// the logging git fake, so a test that asserts on a log truncates it first.
func (e *autonomyE2E) truncateLogs() {
	e.t.Helper()
	entries, err := os.ReadDir(e.logDir)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Truncate(filepath.Join(e.logDir, entry.Name()), 0); err != nil {
			e.t.Fatal(err)
		}
	}
}

// status runs `cenci autonomy status [--json]` in the checkout and returns stdout
// and the exit code.
func (e *autonomyE2E) status(asJSON bool) (string, int) {
	e.t.Helper()
	args := []string{"autonomy", "status"}
	if asJSON {
		args = append(args, "--json")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Dir = e.dir
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	default:
		e.t.Fatalf("status %v: %v", args, err)
		return "", -1
	}
}

// report runs status --json, requires stdout to be one JSON object and returns it
// with the exit code.
func (e *autonomyE2E) report() (statusReport, int) {
	e.t.Helper()
	out, code := e.status(true)
	var r statusReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		e.t.Fatalf("status --json is not one JSON object: %v\n%s", err, out)
	}
	return r, code
}

// readyEligible makes the repo ready for eligible-automerge: the automerge block
// is committed on the confirmed default branch, the repo is enrolled with the
// eligible-automerge mode and fleet automerge is on.
func (e *autonomyE2E) readyEligible() {
	e.t.Helper()
	e.writePolicy(autonomyE2EMergePolicy)
	e.commit()
	e.configure(e.entry("eligible-automerge", "claude", ""), true)
}

func TestAutonomyStatusChecksActualDefaultAndLocalClaims(t *testing.T) {
	e := newAutonomyE2E(t)
	stageFields := ""
	wantPlanner := "claude"
	assert := func(want string) {
		t.Helper()
		r, code := e.report()
		if code != 0 || r.Mode != want || r.PlanAgent != wantPlanner || r.ImplementAgent != "claude" {
			t.Fatalf("status exit %d, mode %q, planner %q, want %s", code, r.Mode, r.PlanAgent, want)
		}
	}
	e.configure(e.entry("pr-only", "claude", stageFields), false)
	assert("PR-only")
	runGit(t, e.dir, "checkout", "-b", "feature")
	e.writePolicy(autonomyE2EMergePolicy)
	e.commitLocal()
	runGit(t, e.dir, "checkout", "trunk")
	e.configure(e.entry("eligible-automerge", "claude", stageFields), true)
	assert("not ready (policy not on default branch)")
	e.writePolicy(autonomyE2EMergePolicy)
	e.commit()
	assert("eligible-automerge")
	e.fake("codex", "exit 0")
	stageFields = `,"planAgent":"codex","implementAgent":"claude"`
	wantPlanner = "codex"
	e.configure(e.entry("eligible-automerge", "claude", stageFields), true)
	assert("eligible-automerge")
	e.configure(e.entry("pr-only", "claude", stageFields), true)
	assert("PR-only")
	stageFields = ""
	wantPlanner = "claude"
	e.configure(e.entry("eligible-automerge", "claude", stageFields), true)
	t.Setenv("TEST_WORKING", `[{"number":42}]`)
	assert("not ready (another runner appears active)")
	e.write(filepath.Join(e.policyDir, "pipeline", "42.json"), `{"id":"42","schemaVersion":2,"stage":"prepared","labels":["Working"]}`, 0600)
	assert("eligible-automerge")
	e.write(filepath.Join(e.dir, ".claude", "settings.local.json"), `{"allowManagedHooksOnly":true}`, 0600)
	assert("not ready (hook settings or workspace trust unverified)")
	e.write(filepath.Join(e.dir, ".claude", "settings.local.json"), "{}", 0600)
	claudeJSON := filepath.Join(e.private, ".claude.json")
	e.write(claudeJSON, "{}", 0600)
	assert("not ready (hook settings or workspace trust unverified)")
	e.write(claudeJSON, fmt.Sprintf(`{"projects":{%q:{"hasTrustDialogAccepted":true}}}`, e.dir), 0600)
	ciRepair := filepath.Join(e.private, "flow", "skills/ci-repair/SKILL.md")
	e.write(ciRepair, "", 0600)
	assert("not ready (adapter unavailable (skills/ci-repair/SKILL.md))")
	e.write(ciRepair, "fixture", 0600)
	e.fake("tmux", "exit 1")
	assert("not ready (session cenci not found)")
	e.fake("tmux", "exit 0")
	if err := os.Remove(filepath.Join(e.bin, "cenci")); err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.bin, "cenci"), "#!/bin/sh\nexit 2\n", 0700)
	assert("not ready (worker cenci lacks verified plan authorization)")
	e.fake("gh", "exit 1")
	assert("not ready (gh auth)")
	e.write(e.config, "{", 0600)
	r, code := e.report()
	if code == 0 || !r.ProbeError || r.Mode != "not ready (config unreadable)" {
		t.Fatalf("bad config verdict: exit %d, probeError %v, mode %q", code, r.ProbeError, r.Mode)
	}
}

// TestAutonomyStatusReadyEligibleOutput reads the ready eligible-automerge fixture
// once in both output formats and checks the text against the JSON.
func TestAutonomyStatusReadyEligibleOutput(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	e.truncateLogs()
	text, textCode := e.status(false)
	r, jsonCode := e.report()
	if textCode != 0 || jsonCode != 0 || r.Mode != "eligible-automerge" {
		t.Fatalf("fixture is not ready: text exit %d, json exit %d, mode %q\n%s", textCode, jsonCode, r.Mode, text)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")

	t.Run("status is read-only", func(t *testing.T) {
		for name, mutating := range map[string][]string{
			"gh":  {"create", "merge", "edit", "label", "-X", "--method"},
			"git": {"commit", "push", "merge", "checkout", "reset", "add"},
		} {
			for _, line := range strings.Split(e.readLog(name), "\n") {
				for _, field := range strings.Fields(line) {
					for _, word := range mutating {
						if field == word {
							t.Errorf("status made a mutating %s call: %s", name, line)
						}
					}
				}
			}
		}
	})

	t.Run("text has one line per JSON check", func(t *testing.T) {
		for _, c := range r.Checks {
			want := fmt.Sprintf("%s: %s (%s) [%s]", c.Name, c.State, c.Detail, c.Source)
			n := 0
			for _, line := range lines {
				if line == want {
					n++
				}
			}
			if n != 1 {
				t.Errorf("text has %d lines %q, want exactly 1", n, want)
			}
		}
		const header = 8 // repo, checkout, mode, mode source, local mode, agent, planning agent, implementation agent
		if got := len(lines) - header; got != len(r.Checks) {
			t.Errorf("text has %d check lines, JSON has %d checks\n%s", got, len(r.Checks), text)
		}
	})

	t.Run("every required check is present with a closed state", func(t *testing.T) {
		for _, name := range []string{"base sync", "authentication", "runtime", "client", "adapters", "hooks", "core", "session", "tmux runs", "filters", "dispatch loop", "dispatch pickup", "approval holds", "capacity", "worker admission", "local mode", "committed policy", "merge policy", "supervisor"} {
			if _, _, ok := r.check(name); !ok {
				t.Errorf("no %q check in %+v", name, r.Checks)
			}
		}
		closed := map[string]bool{"configured": true, "ready": true, "unsupported": true, "unverified": true, "failed": true, "unavailable": true}
		for _, c := range r.Checks {
			if !closed[c.State] {
				t.Errorf("check %q has state %q outside the closed set", c.Name, c.State)
			}
		}
	})

	t.Run("merge policy line", func(t *testing.T) {
		const want = "merge policy: configured (per-ticket automerge:ok and PR-specific CI, feedback and policy checks required) [confirmed default branch]"
		if !containsLine(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	})

	t.Run("mode source for a repo with a mode key", func(t *testing.T) {
		if !containsLine(lines, "mode source: dispatch.repos[].mode") {
			t.Errorf("no mode source line in\n%s", text)
		}
	})
}

// (#1714, P23) `cenci autonomy status` adds `, <K> reserved for repairs` to the
// capacity detail when dispatch.repairReserve is above 0, in the one check format
// every line shares, and prints today's text at 0. The text line and the JSON
// check agree.
func TestAutonomyStatusCapacityLineShowsTheRepairReserve(t *testing.T) {
	const source = "worker admission ledger / daemon"
	for _, tc := range []struct {
		name, members, repoExtra, wantDetail string
	}{
		{"reserve 1 of the default cap", `,"concurrencyCap":3,"repairReserve":1`, "", "0/3 slots, 1 reserved for repairs"},
		{"reserve 2 of a cap of 4", `,"concurrencyCap":4,"repairReserve":2`, "", "0/4 slots, 2 reserved for repairs"},
		{"reserve against the default cap", `,"repairReserve":1`, "", "0/3 slots, 1 reserved for repairs"},
		{"a repo cap still shows the reserve that binds its launches", `,"concurrencyCap":3,"repairReserve":1`, `,"concurrencyCap":1`, "0/1 slots, 1 reserved for repairs"},
		{"reserve 0 is today's text", `,"concurrencyCap":3,"repairReserve":0`, "", "0/3 slots"},
		{"no reserve key is today's text", `,"concurrencyCap":3`, "", "0/3 slots"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAutonomyE2E(t)
			e.readyEligible()
			e.configureMembers(e.entry("eligible-automerge", "claude", tc.repoExtra), true, tc.members, "")
			text, textCode := e.status(false)
			r, jsonCode := e.report()
			if textCode != 0 || jsonCode != 0 || r.Mode != "eligible-automerge" {
				t.Fatalf("fixture is not ready: text exit %d, json exit %d, mode %q\n%s", textCode, jsonCode, r.Mode, text)
			}

			want := fmt.Sprintf("capacity: configured (%s) [%s]", tc.wantDetail, source)
			if lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n"); !containsLine(lines, want) {
				t.Errorf("no line %q in\n%s", want, text)
			}
			state, detail, ok := r.check("capacity")
			if !ok || state != "configured" || detail != tc.wantDetail {
				t.Errorf("capacity check = %q, %q, %v; want configured with detail %q", state, detail, ok, tc.wantDetail)
			}
		})
	}
}

// (#1745, P21, P23) status prints one `core:` line with the state, reason and
// next action, the JSON check agrees, and a Core hold names the mode line
// without failing status.
func TestAutonomyStatusReportsHerdrCore(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	assert := func(state, detail, mode string) {
		t.Helper()
		text, textCode := e.status(false)
		r, jsonCode := e.report()
		if textCode != 0 || jsonCode != 0 || r.ProbeError {
			t.Fatalf("exit %d and %d, probe error %v; want a clean status\n%s", textCode, jsonCode, r.ProbeError, text)
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		for _, want := range []string{fmt.Sprintf("core: %s (%s) [herdr-core]", state, detail), "mode: " + mode} {
			if !containsLine(lines, want) {
				t.Errorf("no line %q in\n%s", want, text)
			}
		}
		if n := strings.Count("\n"+text, "\ncore: "); n != 1 {
			t.Errorf("%d core lines, want 1\n%s", n, text)
		}
		if gotState, gotDetail, ok := r.check("core"); !ok || gotState != state || gotDetail != detail {
			t.Errorf("JSON core check = %q, %q, %v; want %q, %q", gotState, gotDetail, ok, state, detail)
		}
	}

	assert("ready", "Herdr Core 0.1.23 is the tested version; next: no action needed", "eligible-automerge")

	serveCoreHello(t, "0.1.24")
	e.fake("herdr-core", "echo 'herdr-core 0.1.24'")
	assert("unverified", "Herdr Core 0.1.24 is newer than the tested 0.1.23; next: no action needed", "eligible-automerge")

	e.fake("herdr-core", "echo 'herdr-core 0.1.22'")
	const older = "Herdr Core 0.1.22 is older than the tested 0.1.23; next: herdr-core update --version 0.1.23"
	assert("unverified", older, "not ready ("+older+")")

	// No Core is running and the tmux session is gone too: Core holds first.
	t.Setenv("HC_SOCKET", filepath.Join(e.private, "no.sock"))
	e.fake("tmux", "exit 1")
	const stopped = "no Herdr Core is running; next: herdr-core server start"
	assert("unavailable", stopped, "not ready ("+stopped+")")

	for _, line := range strings.Split(strings.TrimSuffix(e.readLog("herdr-core"), "\n"), "\n") {
		if line != "--version" {
			t.Errorf("status ran herdr-core %q; want only --version", line)
		}
	}
}

// (#1745, P22) one status shows every input of the automation decision.
func TestAutonomyStatusShowsEveryAutomationInput(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	e.configureMembers(e.entry("eligible-automerge", "claude", `,"filters":{"milestones":[4],"labelsNone":["blocked"]}`), true, `,"concurrencyCap":2`, "")
	text, code := e.status(false)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for _, want := range []string{
		"repo: test/repo",
		"planning agent: claude",
		"implementation agent: claude",
		"runtime: ready (host) [run config]",
		"supervisor: ready (local modes supported) [daemon and active babysit supervisors]",
		"capacity: configured (0/2 slots) [worker admission ledger / daemon]",
		`filters: configured (milestones: 4; labelsNone: "blocked") [dispatch.repos[].filters]`,
		"committed policy: ready (planning.autonomy is lean) [confirmed default branch]",
		"merge policy: configured (per-ticket automerge:ok and PR-specific CI, feedback and policy checks required) [confirmed default branch]",
		"fleet automerge: configured (on) [automerge.enabled]",
		"dispatch pickup: configured (refined pickup on) [dispatch.planRefined]",
		"dispatch loop: configured (loop enabled) [daemon / dispatch.loopEnabled]",
		"tmux runs: configured (unfinished runs recorded on tmux: 0; they keep their original identity) [run records and capacity ledger]",
	} {
		if !containsLine(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	}
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
}

// (#1745, P26) a sandbox with nested Docker off, the ordinary macOS fallback,
// is a ready runtime and nothing asks for Docker-in-Docker.
func TestAutonomyStatusReadySandboxNeedsNoNestedDocker(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	data, err := os.ReadFile(e.config)
	if err != nil {
		t.Fatal(err)
	}
	e.write(e.config, strings.Replace(string(data), `"sandbox":false,`, "", 1), 0600)
	// The fake runtime lists this repo's sandbox, mounts the checkout at
	// /workspace and runs a readiness exec (`--user ...`) on the host with that
	// path mapped back, so the probes never read a real /workspace. Every other
	// exec is the orphan scan, which finds nothing.
	runtime := fmt.Sprintf(`case "$1" in
 ps) echo claude-cenci-%s;;
 inspect) printf '%%s::/workspace::true\n---\n' %q;;
 exec) [ "$2" = --user ] || exit 0; shift 6; for a; do shift; [ "$a" = /workspace ] && a=%q; set -- "$@" "$a"; done; exec "$@";;
 *) exit 2;;
esac`, sandbox.Slugify(filepath.Base(e.dir)), e.dir, e.dir)
	e.fake("podman", runtime)
	e.fake("docker", runtime)

	text, code := e.status(false)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for _, want := range []string{"runtime: ready (sandbox) [run config]", "mode: eligible-automerge"} {
		if !containsLine(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	}
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	for _, word := range []string{"dind", "docker-in-docker", "nested docker"} {
		if strings.Contains(strings.ToLower(text), word) {
			t.Errorf("status asks about %q:\n%s", word, text)
		}
	}
}

// (#2097) a Watch manifest without status hooks (a pilot or retired bundle,
// which the same transform produces) passes the Claude hook check, and the
// check says the hooks are off. A missing bootstrap registration, a partly
// stripped manifest and a missing Flow guard still hold.
func TestAutonomyStatusWatchManifestWithoutStatusHooks(t *testing.T) {
	full := []byte(mustRead(t, "plugin/hooks/hooks.json"))
	flow := []byte(mustRead(t, "../flow/hooks/hooks.json"))
	var out bytes.Buffer
	if err := statushooks.GeneratePilot("claude", bytes.NewReader(full), &out); err != nil {
		t.Fatal(err)
	}
	pilot := out.Bytes()

	edit := func(raw []byte, change func(hooks map[string]any)) []byte {
		t.Helper()
		var manifest map[string]any
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
		change(manifest["hooks"].(map[string]any))
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	without := func(raw []byte, event string) []byte {
		return edit(raw, func(hooks map[string]any) {
			if _, ok := hooks[event]; !ok {
				t.Fatalf("fixture has no %s to remove", event)
			}
			delete(hooks, event)
		})
	}
	withoutGuard := func(script string) []byte {
		return edit(flow, func(hooks map[string]any) {
			removed := 0
			for _, value := range hooks["PreToolUse"].([]any) {
				group := value.(map[string]any)
				kept := []any{}
				for _, handler := range group["hooks"].([]any) {
					if strings.Contains(handler.(map[string]any)["command"].(string), script) {
						removed++
						continue
					}
					kept = append(kept, handler)
				}
				group["hooks"] = kept
			}
			if removed == 0 {
				t.Fatalf("fixture has no %s guard to remove", script)
			}
		})
	}
	customStart := edit(pilot, func(hooks map[string]any) {
		hooks["SessionStart"] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "./personal/start.sh"}}}}
	})

	const (
		hooksOff = "status hooks off"
		held     = "hook settings or workspace trust unverified"
	)
	for _, tc := range []struct {
		name        string
		watch, flow []byte
		ready, off  bool
	}{
		{"full manifest", full, flow, true, false},
		{"pilot or retired manifest", pilot, flow, true, true},
		{"pilot without SessionStart", without(pilot, "SessionStart"), flow, false, false},
		{"pilot with another SessionStart hook instead of bootstrap", customStart, flow, false, false},
		{"full without SessionStart", without(full, "SessionStart"), flow, false, false},
		{"full missing only UserPromptSubmit", without(full, "UserPromptSubmit"), flow, false, false},
		{"pilot without the worktree guard", pilot, withoutGuard("guard-main-worktree.sh"), false, false},
		{"pilot without the sensitive file guard", pilot, withoutGuard("check-sensitive-files.sh"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAutonomyE2E(t)
			e.readyEligible()
			e.write(filepath.Join(e.private, "watch", "hooks", "hooks.json"), string(tc.watch), 0600)
			e.write(filepath.Join(e.private, "flow", "hooks", "hooks.json"), string(tc.flow), 0600)

			r, code := e.report()
			state, detail, _ := r.check("hooks")

			if !tc.ready {
				if code != 0 || state != "unverified" || detail != held || r.Mode != "not ready ("+held+")" {
					t.Fatalf("exit %d, mode %q, hooks %q (%q), want the hook hold", code, r.Mode, state, detail)
				}
				return
			}
			if code != 0 || state != "configured" || r.Mode != "eligible-automerge" {
				t.Fatalf("exit %d, mode %q, hooks %q (%q), want a ready hook check", code, r.Mode, state, detail)
			}
			if got := strings.Contains(detail, hooksOff); got != tc.off {
				t.Errorf("hooks detail %q mentions %q = %v, want %v", detail, hooksOff, got, tc.off)
			}
		})
	}
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func TestAutonomyStatusLegacyEnrollmentReportsItsSourceAndKeepsTheDowngrade(t *testing.T) {
	e := newAutonomyE2E(t)
	e.configure(e.entry("", "claude", ""), true)
	text, code := e.status(false)
	lines := strings.Split(text, "\n")
	if code != 0 || !containsLine(lines, "mode source: legacy (no local mode)") || !containsLine(lines, "mode: PR-only") {
		t.Fatalf("legacy enrollment with fleet automerge on and no automerge block: exit %d\n%s", code, text)
	}
}

func TestAutonomyStatusUnreadableOfferRecordHoldsAndLeavesTheFileAlone(t *testing.T) {
	e := newAutonomyE2E(t)
	e.configureTop(e.entry("eligible-automerge", "claude", ""), true, `,"onboarding":{"test/repo":42}`)
	before, err := os.ReadFile(e.config)
	if err != nil {
		t.Fatal(err)
	}
	text, code := e.status(false)
	lines := strings.Split(text, "\n")
	for _, want := range []string{"onboarding: unverified (offer record unreadable) [onboarding]", "mode: not ready (offer record unreadable)"} {
		if !containsLine(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	}
	if code != 1 {
		t.Errorf("exit %d, want 1: an offer record that cannot be read is a failed probe", code)
	}
	after, err := os.ReadFile(e.config)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("offer record changed:\nbefore %s\nafter  %s", before, after)
	}
}

func TestAutonomyStatusHoldsEligibleAutomergeUntilPolicyIsMerged(t *testing.T) {
	e := newAutonomyE2E(t)
	runGit(t, e.dir, "checkout", "-b", "feature")
	e.writePolicy(autonomyE2EMergePolicy)
	e.commitLocal()
	runGit(t, e.dir, "checkout", "trunk")
	e.configure(e.entry("eligible-automerge", "claude", ""), true)

	r, code := e.report()
	state, detail, _ := r.check("merge policy")
	if code != 0 || r.Mode != "not ready (policy not on default branch)" || state != "failed" || detail != "policy not on default branch" {
		t.Fatalf("policy only on an unmerged branch: exit %d, mode %q, merge policy %q (%q)", code, r.Mode, state, detail)
	}

	e.writePolicy(autonomyE2EMergePolicy)
	e.commit()
	r, code = e.report()
	if code != 0 || r.Mode != "eligible-automerge" {
		t.Fatalf("policy merged to the default branch: exit %d, mode %q", code, r.Mode)
	}
}

// TestAutonomyStatusReportsBabysitReasonForARejectedMergedPolicy pins that a
// block merged to the default branch which babysit rejects is reported with
// babysit's own reason, while the same block on an unmerged branch is still
// reported as not on the default branch.
func TestAutonomyStatusReportsBabysitReasonForARejectedMergedPolicy(t *testing.T) {
	const (
		// overBound has no maxSize, which means S: 10 files and 400 lines.
		overBound  = `{"planning":{"autonomy":"lean"},"automerge":{"maxChangedFiles":25,"maxDiffLines":800}}`
		capsReason = "automerge policy caps exceed the maxSize bound (see flow/docs/ticket-sizing.md)"
	)
	e := newAutonomyE2E(t)
	runGit(t, e.dir, "checkout", "-b", "feature")
	e.writePolicy(overBound)
	e.commitLocal()
	runGit(t, e.dir, "checkout", "trunk")
	e.configure(e.entry("eligible-automerge", "claude", ""), true)

	r, code := e.report()
	state, detail, _ := r.check("merge policy")
	if code != 0 || r.Mode != "not ready (policy not on default branch)" || state != "failed" || detail != "policy not on default branch" {
		t.Fatalf("rejected policy only on an unmerged branch: exit %d, mode %q, merge policy %q (%q)", code, r.Mode, state, detail)
	}

	e.writePolicy(overBound)
	e.commit()
	r, code = e.report()
	state, detail, _ = r.check("merge policy")
	if code != 0 || r.ProbeError || r.Mode != "not ready ("+capsReason+")" || state != "failed" || detail != capsReason {
		t.Fatalf("rejected policy on the default branch: exit %d, probe error %v, mode %q, merge policy %q (%q)", code, r.ProbeError, r.Mode, state, detail)
	}
}

func TestAutonomyStatusPROnlyNeedsNoMergePolicy(t *testing.T) {
	e := newAutonomyE2E(t)
	e.configure(e.entry("pr-only", "claude", ""), true)
	text, code := e.status(false)
	lines := strings.Split(text, "\n")
	for _, want := range []string{"mode: PR-only", "merge policy: unverified (policy not on default branch) [confirmed default branch]"} {
		if !containsLine(lines, want) {
			t.Errorf("no line %q in\n%s", want, text)
		}
	}
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
}

func TestAutonomyStatusReportsTheAuthHoldBeforeThePolicyHold(t *testing.T) {
	e := newAutonomyE2E(t)
	e.configure(e.entry("eligible-automerge", "claude", ""), true)
	e.fake("gh", "case \"$1\" in\n auth) exit 1;;\n *) exit 2;;\nesac")
	r, code := e.report()
	if code != 0 || r.Mode != "not ready (gh auth)" {
		t.Fatalf("unauthenticated gh: exit %d, mode %q, want not ready (gh auth)", code, r.Mode)
	}
}

func TestAutonomyStatusCodexMissingFromSealedPath(t *testing.T) {
	e := newAutonomyE2E(t)
	e.readyEligible()
	e.configure(e.entry("eligible-automerge", "codex", ""), true)
	t.Setenv("PATH", e.bin)
	text, _ := e.status(false)
	if !strings.Contains(text, "client: unsupported (codex not found)") {
		t.Errorf("no codex-not-found client line in\n%s", text)
	}
}
